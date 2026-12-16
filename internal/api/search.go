package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/lesquoyb/bapsearch/internal/engine"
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
			s.logger.Error("search_start", "error", err)
			writeJSONError(w, http.StatusInternalServerError, "could not start the search")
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
			s.logger.Error("research_start", "error", err)
			writeJSONError(w, http.StatusInternalServerError, "could not start the research")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Location", "/api/runs/"+id+"/events")
		w.WriteHeader(http.StatusAccepted)
		json.NewEncoder(w).Encode(map[string]string{"run_id": id, "events": "/api/runs/" + id + "/events"})
	})
}
