// Package gemini adapts Google's Gemini API. Generation goes through its
// OpenAI-compatible endpoint (the openai adapter: streaming, JSON schema,
// yes/no judging); the native API tells what that endpoint cannot: the
// model's context window and output limit (models.get) and exact prompt
// token counts (countTokens).
//
// base_url is the OpenAI-compatible one, e.g.
// https://generativelanguage.googleapis.com/v1beta/openai; the native API
// is its parent.
package gemini

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/lesquoyb/bapsearch/internal/config"
	"github.com/lesquoyb/bapsearch/internal/llm"
	"github.com/lesquoyb/bapsearch/internal/llm/openai"
)

// Generator is the OpenAI-compatible generator with Gemini's own sizes.
type Generator struct {
	*openai.Generator
	cfg        config.Endpoint
	native     string
	http       *http.Client
	calibrator llm.Calibrator

	infoMu    sync.Mutex
	info      *llm.ModelInfo
	maxOutput int // outputTokenLimit; 0 while unknown

	// countSupported caches whether native countTokens works: 0 unknown,
	// 1 yes, -1 no (then the openai adapter's estimate is used).
	countSupported atomic.Int32
}

var (
	_ llm.Generator = (*Generator)(nil)
	_ llm.Judge     = (*Generator)(nil)
)

// NewGenerator creates a generator for Gemini.
func NewGenerator(cfg config.Endpoint, httpClient *http.Client) *Generator {
	if httpClient == nil {
		httpClient = &http.Client{}
	}
	return &Generator{
		Generator: openai.NewGenerator(cfg, httpClient),
		cfg:       cfg,
		native:    NativeBase(cfg.BaseURL),
		http:      httpClient,
	}
}

// NativeBase is the native API base for an OpenAI-compatible base_url.
func NativeBase(base string) string {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	return strings.TrimSuffix(base, "/openai")
}

func (g *Generator) modelURL() string {
	return g.native + "/models/" + strings.TrimPrefix(g.cfg.Model, "models/")
}

// ListModels uses Gemini's native catalog to select models that expose
// generateContent.
func (g *Generator) ListModels(ctx context.Context) ([]llm.ModelOption, error) {
	var models []llm.ModelOption
	query := url.Values{"pageSize": {"100"}}
	for {
		var page struct {
			Models []struct {
				Name        string   `json:"name"`
				DisplayName string   `json:"displayName"`
				Methods     []string `json:"supportedGenerationMethods"`
			} `json:"models"`
			Next string `json:"nextPageToken"`
		}
		if err := g.call(ctx, http.MethodGet, g.native+"/models?"+query.Encode(), nil, &page); err != nil {
			return nil, err
		}
		for _, model := range page.Models {
			if slices.Contains(model.Methods, "generateContent") {
				models = append(models, llm.ModelOption{ID: strings.TrimPrefix(model.Name, "models/"), Name: model.DisplayName})
			}
		}
		if page.Next == "" {
			return models, nil
		}
		if page.Next == query.Get("pageToken") {
			return nil, fmt.Errorf("gemini: repeated model catalog page token")
		}
		query.Set("pageToken", page.Next)
	}
}

// Info implements llm.Generator: inputTokenLimit from models.get, unless
// context_tokens is configured. The output limit is read too, to keep
// reply caps within it.
func (g *Generator) Info(ctx context.Context) (llm.ModelInfo, error) {
	g.infoMu.Lock()
	cached := g.info
	g.infoMu.Unlock()
	if cached != nil {
		return *cached, nil
	}
	var model struct {
		InputTokenLimit  int `json:"inputTokenLimit"`
		OutputTokenLimit int `json:"outputTokenLimit"`
	}
	err := g.call(ctx, http.MethodGet, g.modelURL(), nil, &model)
	info := llm.ModelInfo{Model: g.cfg.Model}
	if err == nil && model.InputTokenLimit > 0 {
		info.ContextTokens, info.ContextSource = model.InputTokenLimit, "gemini models.get"
	}
	if g.cfg.ContextTokens > 0 {
		info.ContextTokens, info.ContextSource = g.cfg.ContextTokens, "config"
	}
	if info.ContextTokens == 0 {
		if err != nil {
			return info, fmt.Errorf("gemini: reading model %q: %w", g.cfg.Model, err)
		}
		return info, llm.ErrContextUnknown
	}
	g.infoMu.Lock()
	g.info = &info
	g.maxOutput = model.OutputTokenLimit
	g.infoMu.Unlock()
	return info, nil
}

// Stream implements llm.Generator: a reply cap is kept within the model's
// output limit, and the prompt's reported size calibrates TextCounter.
func (g *Generator) Stream(ctx context.Context, req llm.ChatRequest, onDelta func(llm.Delta)) (llm.Result, error) {
	if req.MaxTokens > 0 {
		if _, err := g.Info(ctx); err != nil {
			return llm.Result{}, err
		}
		g.infoMu.Lock()
		if g.maxOutput > 0 {
			req.MaxTokens = min(req.MaxTokens, g.maxOutput)
		}
		g.infoMu.Unlock()
	}
	result, err := g.Generator.Stream(ctx, req, onDelta)
	if err == nil && result.Usage != nil {
		g.calibrator.Observe(llm.MessageChars(req.Messages), result.Usage.PromptTokens)
	}
	return result, err
}

type content struct {
	Role  string `json:"role"`
	Parts []part `json:"parts"`
}

type part struct {
	Text string `json:"text"`
}

// CountTokens implements llm.Generator: exact through native countTokens.
// System messages are counted as user turns (a few tokens of framing
// apart, the same text). Should the native API refuse, the openai
// adapter's calibrated estimate is used.
func (g *Generator) CountTokens(ctx context.Context, messages []llm.Message) (llm.TokenCount, error) {
	if g.countSupported.Load() >= 0 {
		tokens, err := g.nativeCount(ctx, messages)
		if err == nil {
			g.countSupported.Store(1)
			return llm.TokenCount{Tokens: tokens, Exact: true}, nil
		}
		if ctx.Err() != nil {
			return llm.TokenCount{}, ctx.Err()
		}
		g.countSupported.CompareAndSwap(0, -1)
	}
	return g.Generator.CountTokens(ctx, messages)
}

func (g *Generator) nativeCount(ctx context.Context, messages []llm.Message) (int, error) {
	contents := make([]content, 0, len(messages))
	for _, m := range messages {
		role := "user"
		if m.Role == "assistant" {
			role = "model"
		}
		contents = append(contents, content{Role: role, Parts: []part{{Text: m.Content}}})
	}
	var count struct {
		TotalTokens int `json:"totalTokens"`
	}
	if err := g.call(ctx, http.MethodPost, g.modelURL()+":countTokens", map[string]any{"contents": contents}, &count); err != nil {
		return 0, err
	}
	if count.TotalTokens <= 0 {
		return 0, fmt.Errorf("gemini countTokens: no count in the answer")
	}
	return count.TotalTokens, nil
}

// call sends a request to the native API, the key in x-goog-api-key.
func (g *Generator) call(ctx context.Context, method, url string, payload, out any) error {
	var body io.Reader
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		body = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return err
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if g.cfg.APIKey != "" {
		req.Header.Set("x-goog-api-key", g.cfg.APIKey)
	}
	resp, err := g.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var envelope struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		message := strings.TrimSpace(string(raw))
		if json.Unmarshal(raw, &envelope) == nil && envelope.Error.Message != "" {
			message = envelope.Error.Message
		}
		return &llm.HTTPError{Status: resp.StatusCode, Body: message}
	}
	return json.Unmarshal(raw, out)
}

// calibrationSample mixes French, English, code and digits, like the pages
// bapsearch reads.
const calibrationSample = `La recherche web locale doit répondre vite : on lit des pages, on garde les passages utiles et on cite les sources.
Self-hosted search should answer quickly: read pages, keep the useful passages, cite sources (e.g. https://example.org/page?id=42).
func main() { fmt.Println("hello, 2026") } — 3,14 % ; 1 234,56 € ; naïve café déjà-vu.`

// TextCounter sizes bare text for Gemini: a tokens-per-character ratio
// learned from an exact count of a sample, then from every reply, the
// highest one seen (llm.Calibrator). countTokens is a request per call, too
// slow for every passage.
type TextCounter struct{ g *Generator }

// TextCounter returns the generator's bare-text counter.
func (g *Generator) TextCounter() TextCounter { return TextCounter{g: g} }

// CountTokens estimates text as Gemini's tokenizer would, erring high.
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
