// Package anthropic adapts Claude's Messages API, through Anthropic's Go
// SDK, to bapsearch's llm.Generator: streamed text, replies constrained to a
// JSON schema, exact token counts (count_tokens) and the model's real
// context window and output limit (the Models API).
//
// Anthropic has no reranker nor embeddings: the scorer stays an
// OpenAI-compatible server, so decisions stay local. Nor does the API give
// token probabilities: this generator cannot judge (llm.Judge).
package anthropic

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	sdk "github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"github.com/lesquoyb/bapsearch/internal/config"
	"github.com/lesquoyb/bapsearch/internal/llm"
)

// Generator implements llm.Generator over the Messages API.
type Generator struct {
	cfg        config.Endpoint
	client     sdk.Client
	calibrator llm.Calibrator

	infoMu sync.Mutex
	info   *llm.ModelInfo
	// maxOutput is the model's output limit (Models API max_tokens); 0
	// while unknown.
	maxOutput int
}

var _ llm.Generator = (*Generator)(nil)

// NewGenerator creates a generator for Claude. The API key comes from the
// configuration, else from what the SDK finds (ANTHROPIC_API_KEY, or the
// profile of `ant auth login`).
func NewGenerator(cfg config.Endpoint, httpClient *http.Client) *Generator {
	var opts []option.RequestOption
	if base := BaseURL(cfg.BaseURL); base != "" {
		opts = append(opts, option.WithBaseURL(base))
	}
	if cfg.APIKey != "" {
		opts = append(opts, option.WithAPIKey(cfg.APIKey))
	}
	if httpClient != nil {
		opts = append(opts, option.WithHTTPClient(httpClient))
	}
	return &Generator{cfg: cfg, client: sdk.NewClient(opts...)}
}

// BaseURL is the API root the SDK expects (it adds /v1/…): a base_url
// written OpenAI-style, ending in /v1, works too.
func BaseURL(raw string) string {
	base := strings.TrimRight(strings.TrimSpace(raw), "/")
	return strings.TrimSuffix(base, "/v1")
}

// ListModels returns the models available through this Messages API account.
func (g *Generator) ListModels(ctx context.Context) ([]llm.ModelOption, error) {
	var models []llm.ModelOption
	pages := g.client.Models.ListAutoPaging(ctx, sdk.ModelListParams{})
	for pages.Next() {
		model := pages.Current()
		models = append(models, llm.ModelOption{ID: model.ID, Name: model.DisplayName})
	}
	return models, convertError(pages.Err())
}

// Info implements llm.Generator: the context window (max_input_tokens) and
// the output limit of the configured model, from the Models API. A
// context_tokens setting overrides the window. Nothing is guessed.
func (g *Generator) Info(ctx context.Context) (llm.ModelInfo, error) {
	g.infoMu.Lock()
	cached := g.info
	g.infoMu.Unlock()
	if cached != nil {
		return *cached, nil
	}
	info := llm.ModelInfo{Model: g.cfg.Model}
	model, err := g.client.Models.Get(ctx, g.cfg.Model, sdk.ModelGetParams{})
	if err == nil {
		info.ContextTokens, info.ContextSource = int(model.MaxInputTokens), "anthropic /v1/models"
	}
	if g.cfg.ContextTokens > 0 {
		info.ContextTokens, info.ContextSource = g.cfg.ContextTokens, "config"
	}
	if info.ContextTokens == 0 {
		if err != nil {
			return info, fmt.Errorf("anthropic: reading model %q: %w", g.cfg.Model, convertError(err))
		}
		return info, llm.ErrContextUnknown
	}
	g.infoMu.Lock()
	g.info = &info
	if err == nil {
		g.maxOutput = int(model.MaxTokens)
	}
	g.infoMu.Unlock()
	return info, nil
}

// outputCap is the max_tokens to send: the caller's cap within the model's
// output limit, or the limit itself (the API requires one).
func (g *Generator) outputCap(requested int) (int, error) {
	g.infoMu.Lock()
	limit := g.maxOutput
	g.infoMu.Unlock()
	switch {
	case limit > 0 && requested > 0:
		return min(requested, limit), nil
	case limit > 0:
		return limit, nil
	case requested > 0:
		return requested, nil
	}
	return 0, fmt.Errorf("anthropic: the output limit of %q is unknown (the Models API did not answer) and the request sets none", g.cfg.Model)
}

// Stream implements llm.Generator.
func (g *Generator) Stream(ctx context.Context, req llm.ChatRequest, onDelta func(llm.Delta)) (llm.Result, error) {
	if onDelta == nil {
		onDelta = func(llm.Delta) {}
	}
	if _, err := g.Info(ctx); err != nil {
		return llm.Result{}, err
	}
	maxTokens, err := g.outputCap(req.MaxTokens)
	if err != nil {
		return llm.Result{}, err
	}
	system, messages := convert(req.Messages)
	params := sdk.MessageNewParams{
		Model:     sdk.Model(g.cfg.Model),
		MaxTokens: int64(maxTokens),
		Messages:  messages,
		System:    system,
	}
	if len(req.JSONSchema) > 0 {
		var schema map[string]any
		if err := json.Unmarshal(req.JSONSchema, &schema); err != nil {
			return llm.Result{}, fmt.Errorf("anthropic: JSON schema: %w", err)
		}
		params.OutputConfig.Format = sdk.JSONOutputFormatParam{Schema: schema}
	}

	var result llm.Result
	var content, reasoning strings.Builder
	emit := func(reasoningPart, contentPart string, start time.Time) {
		if reasoningPart == "" && contentPart == "" {
			return
		}
		if result.FirstToken == 0 {
			result.FirstToken = time.Since(start)
		}
		reasoning.WriteString(reasoningPart)
		content.WriteString(contentPart)
		onDelta(llm.Delta{Reasoning: reasoningPart, Content: contentPart})
	}

	start := time.Now()
	stream := g.client.Messages.NewStreaming(ctx, params, extraBody(g.cfg.ExtraBody)...)
	defer stream.Close()
	var message sdk.Message
	for stream.Next() {
		event := stream.Current()
		if err := message.Accumulate(event); err != nil {
			return g.finish(result, &content, &reasoning, start), fmt.Errorf("anthropic: stream: %w", err)
		}
		if block, ok := event.AsAny().(sdk.ContentBlockDeltaEvent); ok {
			switch delta := block.Delta.AsAny().(type) {
			case sdk.TextDelta:
				emit("", delta.Text, start)
			case sdk.ThinkingDelta:
				emit(delta.Thinking, "", start)
			}
		}
	}
	result = g.finish(result, &content, &reasoning, start)
	if err := stream.Err(); err != nil {
		return result, convertError(err)
	}
	if message.StopReason == "" {
		// The stream ended before the message did.
		return result, io.ErrUnexpectedEOF
	}
	usage := message.Usage
	prompt := int(usage.InputTokens + usage.CacheCreationInputTokens + usage.CacheReadInputTokens)
	result.Usage = &llm.Usage{PromptTokens: prompt, CompletionTokens: int(usage.OutputTokens)}
	g.calibrator.Observe(llm.MessageChars(req.Messages), prompt)
	result.FinishReason = finishReason(message.StopReason)
	if message.StopReason == sdk.StopReasonRefusal {
		return result, fmt.Errorf("anthropic: the model declined to answer (category %q): %s",
			message.StopDetails.Category, message.StopDetails.Explanation)
	}
	return result, nil
}

func (g *Generator) finish(result llm.Result, content, reasoning *strings.Builder, start time.Time) llm.Result {
	result.Content, result.Reasoning = content.String(), reasoning.String()
	result.Duration = time.Since(start)
	return result
}

// finishReason speaks the OpenAI words the rest of bapsearch knows.
func finishReason(reason sdk.StopReason) string {
	switch reason {
	case sdk.StopReasonEndTurn:
		return "stop"
	case sdk.StopReasonMaxTokens:
		return "length"
	}
	return string(reason)
}

// convert splits bapsearch messages into Claude's system prompt and turns.
// System messages, wherever they are, join the system prompt in order.
func convert(messages []llm.Message) ([]sdk.TextBlockParam, []sdk.MessageParam) {
	var system []sdk.TextBlockParam
	var turns []sdk.MessageParam
	for _, m := range messages {
		switch m.Role {
		case "system":
			system = append(system, sdk.TextBlockParam{Text: m.Content})
		case "assistant":
			turns = append(turns, sdk.NewAssistantMessage(sdk.NewTextBlock(m.Content)))
		default:
			turns = append(turns, sdk.NewUserMessage(sdk.NewTextBlock(m.Content)))
		}
	}
	return system, turns
}

// extraBody turns the endpoint's extra_body into body settings of the
// Messages request, e.g. extra_body = { output_config = { effort = "low" } }.
// Nested tables are set key by key, so they add to what bapsearch sends
// instead of replacing it; the fields bapsearch controls (the reply's
// format among them) are not overridden.
func extraBody(extra map[string]any) []option.RequestOption {
	var paths []string
	values := map[string]any{}
	var walk func(prefix string, m map[string]any)
	walk = func(prefix string, m map[string]any) {
		for key, value := range m {
			path := prefix + key
			if nested, ok := value.(map[string]any); ok {
				walk(path+".", nested)
				continue
			}
			paths = append(paths, path)
			values[path] = value
		}
	}
	walk("", extra)
	sort.Strings(paths)
	var opts []option.RequestOption
	for _, path := range paths {
		if controlled(path) {
			continue
		}
		opts = append(opts, option.WithJSONSet(path, values[path]))
	}
	return opts
}

func controlled(path string) bool {
	switch path {
	case "model", "messages", "system", "max_tokens", "stream":
		return true
	}
	return path == "output_config.format" || strings.HasPrefix(path, "output_config.format.")
}

// CountTokens implements llm.Generator: exact, through count_tokens. A
// prompt ending on an assistant turn (a fixed prompt start) is counted
// with one more user turn of a single character, so the count errs high by
// a few tokens rather than being refused as a prefill.
func (g *Generator) CountTokens(ctx context.Context, messages []llm.Message) (llm.TokenCount, error) {
	if n := len(messages); n == 0 || messages[n-1].Role == "assistant" {
		messages = append(messages[:n:n], llm.Message{Role: "user", Content: "."})
	}
	system, turns := convert(messages)
	params := sdk.MessageCountTokensParams{Model: sdk.Model(g.cfg.Model), Messages: turns}
	if len(system) > 0 {
		params.System = sdk.MessageCountTokensParamsSystemUnion{OfTextBlockArray: system}
	}
	count, err := g.client.Messages.CountTokens(ctx, params)
	if err != nil {
		return llm.TokenCount{}, convertError(err)
	}
	return llm.TokenCount{Tokens: int(count.InputTokens), Exact: true}, nil
}

// calibrationSample mixes French, English, code and digits, like the pages
// bapsearch reads.
const calibrationSample = `La recherche web locale doit répondre vite : on lit des pages, on garde les passages utiles et on cite les sources.
Self-hosted search should answer quickly: read pages, keep the useful passages, cite sources (e.g. https://example.org/page?id=42).
func main() { fmt.Println("hello, 2026") } — 3,14 % ; 1 234,56 € ; naïve café déjà-vu.`

// TextCounter sizes bare text for Claude. count_tokens is a request per
// call, too slow for every passage: the tokens-per-character ratio is
// learned from an exact count of a sample, then from every reply, and the
// highest one seen is used (llm.Calibrator).
type TextCounter struct{ g *Generator }

// TextCounter returns the generator's bare-text counter.
func (g *Generator) TextCounter() TextCounter { return TextCounter{g: g} }

// CountTokens estimates text as Claude's tokenizer would, erring high.
func (t TextCounter) CountTokens(ctx context.Context, text string) (llm.TokenCount, error) {
	chars := len([]rune(text))
	if estimate, ok := t.g.calibrator.Estimate(chars); ok {
		return llm.TokenCount{Tokens: estimate}, nil
	}
	sample := []llm.Message{{Role: "user", Content: calibrationSample}}
	count, err := t.g.CountTokens(ctx, sample)
	if err != nil {
		return llm.TokenCount{}, fmt.Errorf("calibrating token counts: %w", err)
	}
	t.g.calibrator.Observe(llm.MessageChars(sample), count.Tokens)
	estimate, _ := t.g.calibrator.Estimate(chars)
	return llm.TokenCount{Tokens: estimate}, nil
}

var (
	// "prompt is too long: 1050000 tokens > 1000000 maximum"
	tooLongPattern = regexp.MustCompile(`(?i)prompt is too long: (\d+) tokens > (\d+)`)
	// "input length and `max_tokens` exceed context limit: 990000 + 64000 > 1000000"
	sumPattern = regexp.MustCompile(`(?i)context limit: (\d+) \+ (\d+) > (\d+)`)
)

// convertError turns API errors into bapsearch's: a prompt over the context
// window becomes llm.ContextExceededError, any other answer llm.HTTPError.
func convertError(err error) error {
	var apiErr *sdk.Error
	if !errors.As(err, &apiErr) {
		return err
	}
	message := apiErr.Message
	if message == "" {
		message = strings.TrimSpace(apiErr.RawJSON())
	}
	if match := tooLongPattern.FindStringSubmatch(message); match != nil {
		prompt, _ := strconv.Atoi(match[1])
		limit, _ := strconv.Atoi(match[2])
		return &llm.ContextExceededError{PromptTokens: prompt, ContextTokens: limit, Message: message}
	}
	if match := sumPattern.FindStringSubmatch(message); match != nil {
		prompt, _ := strconv.Atoi(match[1])
		limit, _ := strconv.Atoi(match[3])
		return &llm.ContextExceededError{PromptTokens: prompt, ContextTokens: limit, Message: message}
	}
	return &llm.HTTPError{Status: apiErr.StatusCode, Body: message}
}
