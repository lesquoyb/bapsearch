// Package openai adapts any OpenAI-compatible server (llama.cpp, Ollama,
// vLLM, LM Studio, hosted APIs) to bapsearch's llm interfaces. Standard
// endpoints are used first; server-specific ones (llama.cpp /props and
// /tokenize, Ollama /api/ps) only refine what the standard API cannot tell,
// such as the real context window.
package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"strings"
	"sync"

	"github.com/lesquoyb/bapsearch/internal/config"
	"github.com/lesquoyb/bapsearch/internal/llm"
)

// client holds what generator and scorer share: endpoints, credentials and
// the cached model info.
type client struct {
	cfg  config.Endpoint
	base string // OpenAI API base, e.g. http://host:8080/v1
	root string // server root, e.g. http://host:8080 (for non-OpenAI endpoints)
	http *http.Client

	infoMu sync.Mutex
	info   *llm.ModelInfo
}

func newClient(cfg config.Endpoint, httpClient *http.Client) *client {
	if httpClient == nil {
		// No global timeout: streams are bounded by the caller's context.
		httpClient = &http.Client{}
	}
	base := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	return &client{
		cfg:  cfg,
		base: base,
		root: strings.TrimSuffix(base, "/v1"),
		http: httpClient,
	}
}

// body builds a request body: the configured extra_body first, then the
// fields bapsearch controls (which win).
func (c *client) body(fields map[string]any) map[string]any {
	out := make(map[string]any, len(c.cfg.ExtraBody)+len(fields))
	maps.Copy(out, c.cfg.ExtraBody)
	maps.Copy(out, fields)
	if c.cfg.Model != "" {
		out["model"] = c.cfg.Model
	}
	return out
}

func (c *client) newRequest(ctx context.Context, method, url string, payload any) (*http.Request, error) {
	var reader io.Reader
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, reader)
	if err != nil {
		return nil, err
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	if c.cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.cfg.APIKey)
	}
	return req, nil
}

// doJSON sends a request and decodes a JSON answer. Non-2xx answers become
// typed errors (see parseError).
func (c *client) doJSON(ctx context.Context, method, url string, payload, out any) error {
	req, err := c.newRequest(ctx, method, url, payload)
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return parseError(resp.StatusCode, body)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("decoding %s: %w", url, err)
	}
	return nil
}
