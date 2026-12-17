package openai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/lesquoyb/bapsearch/internal/llm"
)

// ListModels reads the server's OpenAI-compatible catalog. This API has no
// portable capability field that identifies which models can generate text.
func (g *Generator) ListModels(ctx context.Context) ([]llm.ModelOption, error) {
	var result struct {
		Data []llm.ModelOption `json:"data"`
	}
	if err := g.doJSON(ctx, http.MethodGet, g.base+"/models", nil, &result); err != nil {
		return nil, err
	}
	return result.Data, nil
}

// Info implements llm.Generator and llm.Scorer: the model's real context
// window, in this order of trust:
//
//  1. context_tokens from the configuration (explicit override);
//  2. llama.cpp GET /props — the context the server was started with;
//  3. GET /v1/models "max_model_len" (vLLM and compatible);
//  4. Ollama GET /api/ps "context_length" of the loaded model, then
//     POST /api/show "num_ctx" parameter. A cold Ollama model without
//     num_ctx is loaded without a prompt so /api/ps can report its context.
//
// Nothing is guessed: when no source answers, ErrContextUnknown is returned.
// A successful answer is cached; a context-exceeded error from the server
// updates it.
func (c *client) Info(ctx context.Context) (llm.ModelInfo, error) {
	c.infoMu.Lock()
	cached := c.info
	c.infoMu.Unlock()
	if cached != nil {
		return *cached, nil
	}

	info := llm.ModelInfo{Model: c.cfg.Model}
	switch {
	case c.cfg.ContextTokens > 0:
		info.ContextTokens, info.ContextSource = c.cfg.ContextTokens, "config"
	default:
		for _, probe := range []struct {
			source string
			fetch  func(context.Context) (int, error)
		}{
			{"llama.cpp /props", c.llamaProps},
			{"/v1/models max_model_len", c.modelsMaxLen},
			{"ollama /api/ps", c.ollamaPS},
			{"ollama /api/show num_ctx", c.ollamaShow},
		} {
			tokens, err := probe.fetch(ctx)
			if errors.Is(err, errOllamaColdModel) {
				tokens, err := c.loadOllamaModel(ctx)
				if err != nil {
					return info, err
				}
				info.ContextTokens, info.ContextSource = tokens, "ollama /api/ps after loading"
				break
			}
			if ctx.Err() != nil {
				return llm.ModelInfo{}, ctx.Err()
			}
			if err == nil && tokens > 0 {
				info.ContextTokens, info.ContextSource = tokens, probe.source
				break
			}
		}
	}
	if info.ContextTokens == 0 {
		return info, llm.ErrContextUnknown
	}
	c.infoMu.Lock()
	c.info = &info
	c.infoMu.Unlock()
	return info, nil
}

// learnContext records a context size reported by the server itself (e.g. in
// a context-exceeded error), unless the configuration pins it.
func (c *client) learnContext(tokens int, source string) {
	if c.cfg.ContextTokens > 0 || tokens <= 0 {
		return
	}
	c.infoMu.Lock()
	c.info = &llm.ModelInfo{Model: c.cfg.Model, ContextTokens: tokens, ContextSource: source}
	c.infoMu.Unlock()
}

// Slots is how many requests the server runs at once: llama.cpp reports its
// parallel slots in /props; other servers do not say (0).
func (c *client) Slots(ctx context.Context) int {
	target := c.root + "/props"
	if c.cfg.Model != "" {
		target += "?model=" + url.QueryEscape(c.cfg.Model)
	}
	var props struct {
		TotalSlots int `json:"total_slots"`
	}
	if err := c.doJSON(ctx, http.MethodGet, target, nil, &props); err != nil {
		return 0
	}
	return props.TotalSlots
}

func (c *client) llamaProps(ctx context.Context) (int, error) {
	target := c.root + "/props"
	if c.cfg.Model != "" {
		// Router mode serves several models; single-model mode ignores this.
		target += "?model=" + url.QueryEscape(c.cfg.Model)
	}
	var props struct {
		NCtx     int `json:"n_ctx"`
		Settings struct {
			NCtx int `json:"n_ctx"`
		} `json:"default_generation_settings"`
	}
	if err := c.doJSON(ctx, http.MethodGet, target, nil, &props); err != nil {
		return 0, err
	}
	if props.Settings.NCtx > 0 {
		return props.Settings.NCtx, nil
	}
	return props.NCtx, nil
}

func (c *client) modelsMaxLen(ctx context.Context) (int, error) {
	var list struct {
		Data []struct {
			ID          string `json:"id"`
			MaxModelLen int    `json:"max_model_len"`
		} `json:"data"`
	}
	if err := c.doJSON(ctx, http.MethodGet, c.base+"/models", nil, &list); err != nil {
		return 0, err
	}
	for _, model := range list.Data {
		if model.MaxModelLen > 0 && (c.cfg.Model == "" || model.ID == c.cfg.Model || len(list.Data) == 1) {
			return model.MaxModelLen, nil
		}
	}
	return 0, errors.New("no max_model_len")
}

func (c *client) ollamaPS(ctx context.Context) (int, error) {
	var ps struct {
		Models []struct {
			Name          string `json:"name"`
			Model         string `json:"model"`
			ContextLength int    `json:"context_length"`
		} `json:"models"`
	}
	if err := c.doJSON(ctx, http.MethodGet, c.root+"/api/ps", nil, &ps); err != nil {
		return 0, err
	}
	id := ollamaTaggedName(c.cfg.Model)
	for _, model := range ps.Models {
		if id != "" && model.ContextLength > 0 && (ollamaTaggedName(model.Name) == id || ollamaTaggedName(model.Model) == id) {
			return model.ContextLength, nil
		}
	}
	return 0, errors.New("model not loaded")
}

func ollamaTaggedName(name string) string {
	if name != "" && strings.LastIndex(name, ":") <= strings.LastIndex(name, "/") {
		return name + ":latest"
	}
	return name
}

var numCtxPattern = regexp.MustCompile(`(?m)^\s*num_ctx\s+(\d+)`)

var errOllamaColdModel = errors.New("ollama model must be loaded to discover its context")

func (c *client) ollamaShow(ctx context.Context) (int, error) {
	if c.cfg.Model == "" {
		return 0, errors.New("no model name")
	}
	var show struct {
		Parameters   string          `json:"parameters"`
		ModelInfo    json.RawMessage `json:"model_info"`
		Capabilities []string        `json:"capabilities"`
	}
	if err := c.doJSON(ctx, http.MethodPost, c.root+"/api/show", map[string]any{"model": c.cfg.Model}, &show); err != nil {
		return 0, err
	}
	if match := numCtxPattern.FindStringSubmatch(show.Parameters); match != nil {
		return strconv.Atoi(match[1])
	}
	if len(show.ModelInfo) > 0 || len(show.Capabilities) > 0 {
		return 0, errOllamaColdModel
	}
	return 0, errors.New("no num_ctx parameter")
}

func (c *client) loadOllamaModel(ctx context.Context) (int, error) {
	// An empty native request loads the installed model without generating a reply.
	if err := c.doJSON(ctx, http.MethodPost, c.root+"/api/generate", map[string]any{"model": c.cfg.Model, "stream": false}, nil); err != nil {
		return 0, fmt.Errorf("loading Ollama model %q: %w", c.cfg.Model, err)
	}
	tokens, err := c.ollamaPS(ctx)
	if err != nil {
		return 0, fmt.Errorf("reading Ollama model %q context after loading: %w", c.cfg.Model, err)
	}
	return tokens, nil
}
