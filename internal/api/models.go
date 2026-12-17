package api

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/lesquoyb/bapsearch/internal/llm"
)

// EnableModels exposes the configured generator's catalog through the same
// authentication as the search API. Provider URLs and credentials stay server-side.
func (s *Server) EnableModels(defaultModel func() string, list func(context.Context) ([]llm.ModelOption, error)) {
	s.mux.HandleFunc("GET /api/models", func(w http.ResponseWriter, r *http.Request) {
		models, err := list(r.Context())
		w.Header().Set("Cache-Control", "no-store")
		if err != nil {
			s.logger.Warn("model_list_failed", "error", err)
			models = []llm.ModelOption{}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(struct {
			Default   string            `json:"default"`
			Models    []llm.ModelOption `json:"models"`
			Available bool              `json:"available"`
			CanAdmin  bool              `json:"can_admin"`
		}{Default: defaultModel(), Models: models, Available: err == nil, CanAdmin: s.isAdmin(r.Context())})
	})
}
