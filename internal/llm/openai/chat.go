package openai

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/lesquoyb/bapsearch/internal/config"
	"github.com/lesquoyb/bapsearch/internal/llm"
)

// Generator implements llm.Generator over /chat/completions.
type Generator struct {
	*client
	calibrator llm.Calibrator

	// tokenizeSupported caches whether the server can tokenize exactly
	// (llama.cpp /apply-template + /tokenize): 0 unknown, 1 yes, -1 no.
	tokenizeSupported atomic.Int32
}

// NewGenerator creates a generator for an OpenAI-compatible endpoint.
func NewGenerator(cfg config.Endpoint, httpClient *http.Client) *Generator {
	return &Generator{client: newClient(cfg, httpClient)}
}

var _ llm.Generator = (*Generator)(nil)

type chatChunk struct {
	Choices []struct {
		Delta struct {
			Content          *string `json:"content"`
			ReasoningContent *string `json:"reasoning_content"` // llama.cpp, vLLM, DeepSeek
			Reasoning        *string `json:"reasoning"`         // Ollama, OpenRouter
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Usage *llm.Usage      `json:"usage"`
	Error json.RawMessage `json:"error"`
	// Timings is llama.cpp's account of the request: how many prompt
	// tokens it processed (those not already in its cache) and how long it
	// took.
	Timings *struct {
		PromptN  int     `json:"prompt_n"`
		PromptMS float64 `json:"prompt_ms"`
	} `json:"timings"`
}

// Stream implements llm.Generator.
func (g *Generator) Stream(ctx context.Context, req llm.ChatRequest, onDelta func(llm.Delta)) (llm.Result, error) {
	if onDelta == nil {
		onDelta = func(llm.Delta) {}
	}
	fields := map[string]any{
		"messages":       req.Messages,
		"stream":         true,
		"stream_options": map[string]any{"include_usage": true},
	}
	if g.cfg.Temperature != nil {
		fields["temperature"] = *g.cfg.Temperature
	}
	if req.MaxTokens > 0 {
		fields["max_tokens"] = req.MaxTokens
	}
	if len(req.JSONSchema) > 0 {
		fields["response_format"] = map[string]any{
			"type": "json_schema",
			"json_schema": map[string]any{
				"name":   "response",
				"strict": true,
				"schema": req.JSONSchema,
			},
		}
	}
	payload := g.body(fields)

	start := time.Now()
	resp, err := g.openStream(ctx, payload, onDelta)
	if err != nil {
		var exceeded *llm.ContextExceededError
		if errors.As(err, &exceeded) && exceeded.ContextTokens > 0 {
			g.learnContext(exceeded.ContextTokens, "server error message")
		}
		return llm.Result{}, err
	}
	defer resp.Body.Close()

	result, err := g.readStream(resp.Body, start, onDelta)
	result.Duration = time.Since(start)
	if err != nil {
		return result, err
	}
	if result.Usage != nil {
		g.calibrator.Observe(llm.MessageChars(req.Messages), result.Usage.PromptTokens)
	}
	return result, nil
}

// openStream posts the request, retrying while the server loads the model.
func (g *Generator) openStream(ctx context.Context, payload map[string]any, onDelta func(llm.Delta)) (*http.Response, error) {
	backoff := 250 * time.Millisecond
	notified := false
	for {
		req, err := g.newRequest(ctx, http.MethodPost, g.base+"/chat/completions", payload)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "text/event-stream")
		resp, err := g.http.Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode >= 200 && resp.StatusCode <= 299 {
			return resp, nil
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		err = parseError(resp.StatusCode, body)
		if !errors.Is(err, errModelLoading) {
			return nil, err
		}
		if !notified && onDelta != nil {
			onDelta(llm.Delta{Status: llm.StatusLoading})
			notified = true
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 4*time.Second)
	}
}

func (g *Generator) readStream(body io.Reader, start time.Time, onDelta func(llm.Delta)) (llm.Result, error) {
	var result llm.Result
	var content, reasoning strings.Builder
	var splitter thinkSplitter
	reader := bufio.NewReader(body)

	emit := func(reasoningPart, contentPart string) {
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

	finish := func() {
		emit(splitter.flush())
		result.Content = content.String()
		result.Reasoning = reasoning.String()
	}

	for {
		// ReadString has no line-length limit, unlike bufio.Scanner.
		line, err := reader.ReadString('\n')
		line = strings.TrimRight(line, "\r\n")
		if data, ok := strings.CutPrefix(line, "data:"); ok {
			data = strings.TrimSpace(data)
			if data == "[DONE]" {
				finish()
				return result, nil
			}
			var chunk chatChunk
			if jsonErr := json.Unmarshal([]byte(data), &chunk); jsonErr != nil {
				finish()
				return result, fmt.Errorf("decoding stream chunk %q: %w", data, jsonErr)
			}
			if len(chunk.Error) > 0 {
				finish()
				return result, parseError(http.StatusInternalServerError, []byte(`{"error":`+string(chunk.Error)+`}`))
			}
			if chunk.Usage != nil {
				result.Usage = chunk.Usage
			}
			if t := chunk.Timings; t != nil && t.PromptN > 0 {
				result.PromptProcessed = t.PromptN
				result.PromptDuration = time.Duration(t.PromptMS * float64(time.Millisecond))
			}
			for _, choice := range chunk.Choices {
				if choice.FinishReason != nil && *choice.FinishReason != "" {
					result.FinishReason = *choice.FinishReason
				}
				var reasoningPart string
				if choice.Delta.ReasoningContent != nil {
					reasoningPart += *choice.Delta.ReasoningContent
				}
				if choice.Delta.Reasoning != nil {
					reasoningPart += *choice.Delta.Reasoning
				}
				emit(reasoningPart, "")
				if choice.Delta.Content != nil {
					emit(splitter.push(*choice.Delta.Content))
				}
			}
		}
		if err != nil {
			finish()
			if errors.Is(err, io.EOF) {
				// Some servers close without [DONE]; a finish reason means the
				// reply is complete.
				if result.FinishReason != "" {
					return result, nil
				}
				return result, io.ErrUnexpectedEOF
			}
			return result, err
		}
	}
}

// CountTokens implements llm.Generator: exact through the server's chat
// template and tokenizer when available (llama.cpp), else a calibrated
// estimate.
func (g *Generator) CountTokens(ctx context.Context, messages []llm.Message) (llm.TokenCount, error) {
	if g.tokenizeSupported.Load() >= 0 {
		count, err := g.exactCount(ctx, messages)
		if err == nil {
			g.tokenizeSupported.Store(1)
			return llm.TokenCount{Tokens: count, Exact: true}, nil
		}
		if ctx.Err() != nil {
			return llm.TokenCount{}, ctx.Err()
		}
		// Never worked: this server has no tokenizer endpoint. A failure after
		// it worked is transient: estimate this time, retry next time.
		g.tokenizeSupported.CompareAndSwap(0, -1)
	}
	if estimate, ok := g.calibrator.Estimate(llm.MessageChars(messages)); ok {
		return llm.TokenCount{Tokens: estimate}, nil
	}
	if err := g.calibrate(ctx); err != nil {
		return llm.TokenCount{}, err
	}
	estimate, _ := g.calibrator.Estimate(llm.MessageChars(messages))
	return llm.TokenCount{Tokens: estimate}, nil
}

func (g *Generator) exactCount(ctx context.Context, messages []llm.Message) (int, error) {
	var templated struct {
		Prompt string `json:"prompt"`
	}
	if err := g.doJSON(ctx, http.MethodPost, g.root+"/apply-template", g.body(map[string]any{"messages": messages}), &templated); err != nil {
		return 0, err
	}
	var tokenized struct {
		Tokens []json.RawMessage `json:"tokens"`
	}
	if err := g.doJSON(ctx, http.MethodPost, g.root+"/tokenize", g.body(map[string]any{"content": templated.Prompt, "add_special": true}), &tokenized); err != nil {
		return 0, err
	}
	return len(tokenized.Tokens), nil
}

// calibrationSample mixes French, English, code and digits, like the pages
// bapsearch reads.
const calibrationSample = `La recherche web locale doit répondre vite : on lit des pages, on garde les passages utiles et on cite les sources.
Self-hosted search should answer quickly: read pages, keep the useful passages, cite sources (e.g. https://example.org/page?id=42).
func main() { fmt.Println("hello, 2026") } — 3,14 % ; 1 234,56 € ; naïve café déjà-vu.`

// calibrate sends one tiny request to learn the tokens-per-character ratio.
func (g *Generator) calibrate(ctx context.Context) error {
	messages := []llm.Message{{Role: "user", Content: calibrationSample}}
	var reply struct {
		Usage *llm.Usage `json:"usage"`
	}
	payload := g.body(map[string]any{"messages": messages, "max_tokens": 1})
	if err := g.doJSON(ctx, http.MethodPost, g.base+"/chat/completions", payload, &reply); err != nil {
		return fmt.Errorf("calibrating token counts: %w", err)
	}
	if reply.Usage == nil || reply.Usage.PromptTokens == 0 {
		return llm.ErrNotCalibrated
	}
	g.calibrator.Observe(llm.MessageChars(messages), reply.Usage.PromptTokens)
	return nil
}

// TextCounter sizes bare text (no chat template) with the generator's own
// tokenizer: exact through llama.cpp /tokenize, else the calibrated
// estimate. It lets passages be sized for the generator when there is no
// scorer.
type TextCounter struct{ g *Generator }

// TextCounter returns the generator's bare-text counter.
func (g *Generator) TextCounter() TextCounter { return TextCounter{g: g} }

// CountTokens counts text as the generator's tokenizer would.
func (t TextCounter) CountTokens(ctx context.Context, text string) (llm.TokenCount, error) {
	g := t.g
	if g.tokenizeSupported.Load() >= 0 {
		var tokenized struct {
			Tokens []json.RawMessage `json:"tokens"`
		}
		err := g.doJSON(ctx, http.MethodPost, g.root+"/tokenize", g.body(map[string]any{"content": text, "add_special": false}), &tokenized)
		if err == nil {
			g.tokenizeSupported.Store(1)
			return llm.TokenCount{Tokens: len(tokenized.Tokens), Exact: true}, nil
		}
		if ctx.Err() != nil {
			return llm.TokenCount{}, ctx.Err()
		}
		g.tokenizeSupported.CompareAndSwap(0, -1)
	}
	chars := len([]rune(text))
	if estimate, ok := g.calibrator.Estimate(chars); ok {
		return llm.TokenCount{Tokens: estimate}, nil
	}
	if err := g.calibrate(ctx); err != nil {
		return llm.TokenCount{}, err
	}
	estimate, _ := g.calibrator.Estimate(chars)
	return llm.TokenCount{Tokens: estimate}, nil
}
