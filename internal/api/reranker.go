package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/lesquoyb/bapsearch/internal/llm/openai"
)

var (
	ErrRerankerBusy        = errors.New("another reranker activation is in progress")
	ErrRerankerUnavailable = errors.New("model is not ready to activate")
	ErrRerankerProbe       = errors.New("the model did not pass the reranking check")
)

func (s *Server) EnableRerankerAdmin(router *openai.Router, current func() string, activate func(context.Context, string) error) {
	const route = "/api/admin/reranker"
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
	s.mux.HandleFunc("GET "+route, restrict(func(w http.ResponseWriter, r *http.Request) {
		models, err := router.Models(r.Context())
		if err != nil {
			s.logger.Warn("reranker_catalog_failed", "error", err)
			writeJSONError(w, http.StatusBadGateway, "could not read the llama.cpp catalog")
			return
		}
		writeJSON(w, http.StatusOK, struct {
			Active string               `json:"active"`
			Models []openai.RouterModel `json:"models"`
		}{current(), models})
	}))
	protection := http.NewCrossOriginProtection()
	action := func(operation func(context.Context, string) error, status int) http.HandlerFunc {
		return restrict(func(w http.ResponseWriter, r *http.Request) {
			if err := protection.Check(r); err != nil {
				writeJSONError(w, http.StatusForbidden, "same-origin request required")
				return
			}
			mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if err != nil || mediaType != "application/json" {
				writeJSONError(w, http.StatusUnsupportedMediaType, "application/json required")
				return
			}
			var in struct {
				Model string `json:"model"`
			}
			d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
			d.DisallowUnknownFields()
			if err := d.Decode(&in); err != nil || strings.TrimSpace(in.Model) == "" || d.Decode(new(any)) != io.EOF {
				writeJSONError(w, http.StatusBadRequest, "a model ID is required")
				return
			}
			err = operation(r.Context(), strings.TrimSpace(in.Model))
			switch {
			case err == nil:
				w.WriteHeader(status)
			case errors.Is(err, openai.ErrRouterModelRef):
				writeJSONError(w, http.StatusBadRequest, err.Error())
			case errors.Is(err, ErrRerankerBusy), errors.Is(err, ErrRerankerUnavailable):
				writeJSONError(w, http.StatusConflict, err.Error())
			case errors.Is(err, ErrRerankerProbe):
				s.logger.Warn("reranker_probe_failed", "error", err)
				writeJSONError(w, http.StatusUnprocessableEntity, ErrRerankerProbe.Error())
			default:
				s.logger.Warn("reranker_operation_failed", "error", err)
				writeJSONError(w, http.StatusBadGateway, "could not complete the reranker operation")
			}
		})
	}
	s.mux.HandleFunc("POST "+route+"/download", action(router.Download, http.StatusAccepted))
	s.mux.HandleFunc("POST "+route+"/activate", action(activate, http.StatusNoContent))
}
