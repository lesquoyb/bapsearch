package openai

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"

	"github.com/lesquoyb/bapsearch/internal/llm"
)

// Info implements llm.Generator and llm.Scorer: the model's real context
// window, in this order of trust:
//
//  1. context_tokens from the configuration (explicit override);
//  2. llama.cpp GET /props — the context the server was started with;
//  3. GET /v1/models "max_model_len" (vLLM and compatible);
//  4. Ollama GET /api/ps "context_length" of the loaded model, then
//     POST /api/show "num_ctx" parameter.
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
	for _, model := range ps.Models {
		if model.ContextLength > 0 && (model.Name == c.cfg.Model || model.Model == c.cfg.Model) {
			return model.ContextLength, nil
		}
	}
	return 0, errors.New("model not loaded")
}

var numCtxPattern = regexp.MustCompile(`(?m)^\s*num_ctx\s+(\d+)`)

func (c *client) ollamaShow(ctx context.Context) (int, error) {
	if c.cfg.Model == "" {
		return 0, errors.New("no model name")
	}
	var show struct {
		Parameters string `json:"parameters"`
	}
	if err := c.doJSON(ctx, http.MethodPost, c.root+"/api/show", map[string]any{"model": c.cfg.Model}, &show); err != nil {
		return 0, err
	}
	if match := numCtxPattern.FindStringSubmatch(show.Parameters); match != nil {
		return strconv.Atoi(match[1])
	}
	return 0, errors.New("no num_ctx parameter")
}
