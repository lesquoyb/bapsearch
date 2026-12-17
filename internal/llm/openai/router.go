package openai

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"time"

	"github.com/lesquoyb/bapsearch/internal/config"
)

var hfModelRef = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,95}/[A-Za-z0-9][A-Za-z0-9_.-]{0,95}:[A-Za-z0-9][A-Za-z0-9_.-]{0,31}$`)
var ErrRouterModelRef = errors.New("expected a Hugging Face model reference in owner/repository:quant format")

type RouterModel struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Done   int64  `json:"done,omitempty"`
	Total  int64  `json:"total,omitempty"`
}

// Router manages the configured llama.cpp scorer. Callers supply model IDs,
// while the endpoint and its credentials come from server configuration.
type Router struct{ client *client }

func NewRouter(endpoint config.Endpoint) *Router {
	return &Router{client: newClient(endpoint, &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	})}
}

func (r *Router) Models(ctx context.Context) ([]RouterModel, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var response struct {
		Data []struct {
			ID     string `json:"id"`
			Status struct {
				Value    string `json:"value"`
				Failed   bool   `json:"failed"`
				Progress map[string]struct {
					Done  int64 `json:"done"`
					Total int64 `json:"total"`
				} `json:"progress"`
			} `json:"status"`
		} `json:"data"`
	}
	if err := r.client.doJSON(ctx, http.MethodGet, r.client.root+"/models?reload=1", nil, &response); err != nil {
		return nil, err
	}
	models := make([]RouterModel, 0, len(response.Data))
	for _, entry := range response.Data {
		if entry.ID == "" || entry.Status.Value == "" {
			continue
		}
		m := RouterModel{ID: entry.ID, Status: entry.Status.Value}
		if entry.Status.Failed {
			m.Status = "failed"
		}
		for _, file := range entry.Status.Progress {
			m.Done += file.Done
			m.Total += file.Total
		}
		models = append(models, m)
	}
	return models, nil
}

func (r *Router) Download(ctx context.Context, model string) error {
	if !hfModelRef.MatchString(model) {
		return ErrRouterModelRef
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	return r.requestModel(ctx, "/models", map[string]any{"model": model, "sidecars": []string{}})
}

func (r *Router) Load(ctx context.Context, model string) error {
	return r.requestModel(ctx, "/models/load", map[string]any{"model": model})
}

func (r *Router) requestModel(ctx context.Context, path string, body map[string]any) error {
	var response struct {
		Success bool `json:"success"`
	}
	if err := r.client.doJSON(ctx, http.MethodPost, r.client.root+path, body, &response); err != nil {
		return err
	}
	if !response.Success {
		return errors.New("llama.cpp did not accept the model operation")
	}
	return nil
}
