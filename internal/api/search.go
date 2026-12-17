package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/lesquoyb/bapsearch/internal/engine"
	"github.com/lesquoyb/bapsearch/internal/llm"
	"github.com/lesquoyb/bapsearch/internal/research"
)

// SearchStarter starts a search run and returns its id.
type SearchStarter func(ctx context.Context, in engine.SearchInput) (string, error)

// EnableSearch registers POST /api/search: it starts a search run and
// answers at once with the run id; everything else comes as events on
// GET /api/runs/{id}/events.
func (s *Server) EnableSearch(start SearchStarter) {
	s.mux.HandleFunc("POST /api/search", func(w http.ResponseWriter, r *http.Request) {
		var in engine.SearchInput
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&in); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
			return
		}
		if strings.TrimSpace(in.Query) == "" {
			writeJSONError(w, http.StatusBadRequest, "query is empty")
			return
		}
		id, err := start(r.Context(), in)
		if err != nil {
			s.writeStartError(w, "search", err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Location", "/api/runs/"+id+"/events")
		w.WriteHeader(http.StatusAccepted)
		json.NewEncoder(w).Encode(map[string]string{"run_id": id, "events": "/api/runs/" + id + "/events"})
	})
}

// ResearchStarter starts an advanced-mode run and returns its id.
type ResearchStarter func(ctx context.Context, in research.Input) (string, error)

// EnableResearch registers POST /api/research: the advanced mode, answered
// like POST /api/search with the run id; its sub-questions, searches and
// answer come as events.
func (s *Server) EnableResearch(start ResearchStarter) {
	s.mux.HandleFunc("POST /api/research", func(w http.ResponseWriter, r *http.Request) {
		var in research.Input
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&in); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
			return
		}
		if strings.TrimSpace(in.Query) == "" {
			writeJSONError(w, http.StatusBadRequest, "query is empty")
			return
		}
		id, err := start(r.Context(), in)
		if err != nil {
			s.writeStartError(w, "research", err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Location", "/api/runs/"+id+"/events")
		w.WriteHeader(http.StatusAccepted)
		json.NewEncoder(w).Encode(map[string]string{"run_id": id, "events": "/api/runs/" + id + "/events"})
	})
}

func (s *Server) writeStartError(w http.ResponseWriter, kind string, err error) {
	switch {
	case errors.Is(err, llm.ErrUnknownModel):
		writeJSONError(w, http.StatusBadRequest, "This model is no longer available. Choose another model or use the default.")
	case errors.Is(err, llm.ErrModelListUnavailable):
		s.logger.Warn("model_list_failed", "error", err)
		writeJSONError(w, http.StatusBadGateway, "Could not check the selected model. Retry or use the default model.")
	default:
		s.logger.Error(kind+"_start", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not start the "+kind)
	}
}
