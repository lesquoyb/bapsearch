package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/lesquoyb/bapsearch/internal/runs"
	"github.com/lesquoyb/bapsearch/internal/store"
)

// HistoryStore is what the history and feedback routes read and write.
type HistoryStore interface {
	ListRuns(ctx context.Context, user, after string, count int) ([]store.Run, bool, error)
	AddFeedback(ctx context.Context, f store.Feedback) error
	RunFeedback(ctx context.Context, runID string) ([]store.Feedback, error)
}

// defaultPage is how many runs a history page holds when the client does not
// say: a screenful, nothing to do with any model.
const defaultPage = 30

// RunsPage is the answer of GET /api/runs.
type RunsPage struct {
	Runs []store.Run `json:"runs"`
	// After is the "after" of the next (older) page, empty when there is
	// none.
	After string `json:"after,omitempty"`
}

// EnableHistory registers the history and feedback routes:
//
//	GET  /api/runs?after=<id>&count=<n>      runs, newest first
//	GET  /api/runs/{id}/feedback              a run's feedback
//	POST /api/runs/{id}/feedback              record feedback
func (s *Server) EnableHistory(st HistoryStore) {
	s.mux.HandleFunc("GET /api/runs", func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		after := strings.TrimSpace(query.Get("after"))
		count := defaultPage
		if raw := strings.TrimSpace(query.Get("count")); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil || n <= 0 {
				writeJSONError(w, http.StatusBadRequest, "count must be a positive integer")
				return
			}
			count = n
		}
		list, more, err := st.ListRuns(r.Context(), runs.User(r.Context()), after, count)
		if errors.Is(err, store.ErrNotFound) {
			writeJSONError(w, http.StatusBadRequest, "after is not a run id")
			return
		}
		if err != nil {
			s.logger.Error("list_runs", "error", err)
			writeJSONError(w, http.StatusInternalServerError, "cannot list runs")
			return
		}
		page := RunsPage{Runs: list}
		if page.Runs == nil {
			page.Runs = []store.Run{}
		}
		if more {
			page.After = list[len(list)-1].ID
		}
		writeJSON(w, http.StatusOK, page)
	})

	s.mux.HandleFunc("GET /api/runs/{id}/feedback", func(w http.ResponseWriter, r *http.Request) {
		list, err := st.RunFeedback(r.Context(), r.PathValue("id"))
		if err != nil {
			s.logger.Error("run_feedback", "error", err)
			writeJSONError(w, http.StatusInternalServerError, "cannot read feedback")
			return
		}
		if list == nil {
			list = []store.Feedback{}
		}
		writeJSON(w, http.StatusOK, list)
	})

	s.mux.HandleFunc("POST /api/runs/{id}/feedback", func(w http.ResponseWriter, r *http.Request) {
		var f store.Feedback
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&f); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
			return
		}
		f.RunID = r.PathValue("id")
		f.At = time.Now()
		if msg := checkFeedback(f); msg != "" {
			writeJSONError(w, http.StatusBadRequest, msg)
			return
		}
		err := st.AddFeedback(r.Context(), f)
		if errors.Is(err, store.ErrNotFound) {
			writeJSONError(w, http.StatusNotFound, "unknown run")
			return
		}
		if err != nil {
			s.logger.Error("add_feedback", "error", err)
			writeJSONError(w, http.StatusInternalServerError, "cannot record feedback")
			return
		}
		w.WriteHeader(http.StatusCreated)
	})
}

func checkFeedback(f store.Feedback) string {
	switch f.Target {
	case store.FeedbackAnswer:
	case store.FeedbackSource, store.FeedbackOpen:
		if f.URL == "" {
			return "url is required for target " + f.Target
		}
	case store.FeedbackPassage:
		if f.URL == "" || f.Index == nil {
			return "url and index are required for target passage"
		}
	default:
		return "target must be answer, source, passage or open"
	}
	if f.Value < -1 || f.Value > 1 {
		return "value must be -1, 0 or 1"
	}
	return ""
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}
