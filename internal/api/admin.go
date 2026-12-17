package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/lesquoyb/bapsearch/internal/llm"
	"github.com/lesquoyb/bapsearch/internal/runs"
)

var ErrInvalidReasoningEffort = errors.New("invalid reasoning effort")

// GenerationSettings overrides the deployment defaults. Empty values inherit
// the corresponding deployment setting.
type GenerationSettings struct {
	Model           string `json:"model"`
	ReasoningEffort string `json:"reasoning_effort"`
}

type GenerationAdmin struct {
	Users            []string
	ConfiguredModel  string
	ConfiguredEffort string
	Efforts          []string
	Current          func() GenerationSettings
	Update           func(context.Context, GenerationSettings) error
}

func (s *Server) isAdmin(ctx context.Context) bool {
	return s.adminUsers[runs.User(ctx)]
}

// EnableGenerationAdmin registers the default settings editor for users
// authenticated by the proxy and named in the deployment configuration.
func (s *Server) EnableGenerationAdmin(admin GenerationAdmin) {
	s.adminUsers = make(map[string]bool, len(admin.Users))
	for _, name := range admin.Users {
		if name = strings.TrimSpace(name); name != "" {
			s.adminUsers[name] = true
		}
	}
	respond := func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(struct {
			GenerationSettings
			ConfiguredModel  string   `json:"configured_model"`
			ConfiguredEffort string   `json:"configured_effort"`
			Efforts          []string `json:"efforts"`
		}{admin.Current(), admin.ConfiguredModel, admin.ConfiguredEffort, admin.Efforts})
	}
	restrict := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			if !s.isAdmin(r.Context()) {
				writeJSONError(w, http.StatusForbidden, "administrator access required")
				return
			}
			next(w, r)
		}
	}
	s.mux.HandleFunc("GET /api/admin/generation", restrict(func(w http.ResponseWriter, _ *http.Request) {
		respond(w)
	}))
	protection := http.NewCrossOriginProtection()
	s.mux.HandleFunc("PUT /api/admin/generation", restrict(func(w http.ResponseWriter, r *http.Request) {
		if err := protection.Check(r); err != nil {
			writeJSONError(w, http.StatusForbidden, "same-origin request required")
			return
		}
		mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || mediaType != "application/json" {
			writeJSONError(w, http.StatusUnsupportedMediaType, "application/json required")
			return
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		decoder.DisallowUnknownFields()
		var next *GenerationSettings
		if err := decoder.Decode(&next); err != nil || next == nil || decoder.Decode(new(any)) != io.EOF {
			writeJSONError(w, http.StatusBadRequest, "invalid generation settings")
			return
		}
		err = admin.Update(r.Context(), *next)
		switch {
		case err == nil:
			respond(w)
		case errors.Is(err, llm.ErrUnknownModel), errors.Is(err, ErrInvalidReasoningEffort):
			writeJSONError(w, http.StatusBadRequest, "model or reasoning effort unavailable")
		case errors.Is(err, llm.ErrModelListUnavailable):
			writeJSONError(w, http.StatusBadGateway, "could not verify the selected model")
		default:
			s.logger.Error("generation_defaults_update_failed", "error", err, "user", runs.User(r.Context()))
			writeJSONError(w, http.StatusInternalServerError, "could not save generation settings")
		}
	}))
}
