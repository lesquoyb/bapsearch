// Package api exposes bapsearch over HTTP: actions are POST requests, and
// everything a run produces is streamed as Server-Sent Events. There is no
// polling endpoint by design.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/lesquoyb/bapsearch/internal/events"
	"github.com/lesquoyb/bapsearch/internal/runs"
)

// keepaliveEvery is the interval of SSE comment lines on an idle stream. It
// only keeps proxies and NATs from closing a quiet connection; it carries no
// data and nobody waits on it.
const keepaliveEvery = 15 * time.Second

// Server holds the HTTP handlers.
type Server struct {
	bus        *events.Bus
	runs       *runs.Manager
	logger     *slog.Logger
	mux        *http.ServeMux
	adminUsers map[string]bool
}

// New creates the API server.
func New(bus *events.Bus, manager *runs.Manager, logger *slog.Logger) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	s := &Server{bus: bus, runs: manager, logger: logger, mux: http.NewServeMux()}
	s.mux.HandleFunc("GET /healthz", s.handleHealth)
	s.mux.HandleFunc("GET /api/runs/{id}/events", s.handleRunEvents)
	s.mux.HandleFunc("POST /api/runs/{id}/cancel", s.handleRunCancel)
	s.mux.HandleFunc("POST /api/runs/{id}/conclude", s.handleRunConclude)
	return s
}

// Handler returns the root handler.
func (s *Server) Handler() http.Handler { return s.mux }

// Mux lets later blocks register more routes.
func (s *Server) Mux() *http.ServeMux { return s.mux }

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	io.WriteString(w, "ok\n")
}

func (s *Server) handleRunCancel(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.runs.Cancel(id) {
		writeJSONError(w, http.StatusConflict, "run is not running")
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

// handleRunConclude asks a run to stop gathering and answer with what it
// found (the advanced mode stops searching and writes its synthesis).
func (s *Server) handleRunConclude(w http.ResponseWriter, r *http.Request) {
	if !s.runs.Conclude(r.PathValue("id")) {
		writeJSONError(w, http.StatusConflict, "run is not running")
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

// handleRunEvents streams a run's events. A client resumes after a
// disconnection with the standard Last-Event-ID header (sent automatically by
// EventSource) or the "after" query parameter. When the run is finished and
// the client has everything, the answer is 204, which tells EventSource to
// stop reconnecting.
func (s *Server) handleRunEvents(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	after, err := resumePoint(r)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSONError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}

	ctx := r.Context()
	cursor, err := s.bus.Subscribe(ctx, id, after)
	if errors.Is(err, events.ErrUnknownRun) {
		writeJSONError(w, http.StatusNotFound, "unknown run")
		return
	}
	if err != nil {
		s.logger.Error("subscribe_failed", "run_id", id, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "cannot read run")
		return
	}

	// Read what is already there without waiting, to answer 204 to a client
	// that is fully caught up on a finished run.
	peek, cancelPeek := context.WithCancel(ctx)
	cancelPeek()
	batch, err := cursor.Next(peek)
	if errors.Is(err, io.EOF) {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	header := w.Header()
	header.Set("Content-Type", "text/event-stream")
	header.Set("Cache-Control", "no-cache")
	header.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	for {
		if len(batch) > 0 {
			if err := writeEvents(w, batch); err != nil {
				return
			}
		}
		flusher.Flush()

		wait, cancel := context.WithTimeout(ctx, keepaliveEvery)
		batch, err = cursor.Next(wait)
		cancel()
		switch {
		case err == nil:
		case errors.Is(err, io.EOF):
			return
		case ctx.Err() != nil:
			return // client gone
		case errors.Is(err, context.DeadlineExceeded):
			if _, err := io.WriteString(w, ": keepalive\n\n"); err != nil {
				return
			}
		default:
			s.logger.Error("stream_failed", "run_id", id, "error", err)
			return
		}
	}
}

func resumePoint(r *http.Request) (int64, error) {
	raw := strings.TrimSpace(r.Header.Get("Last-Event-ID"))
	if raw == "" {
		raw = strings.TrimSpace(r.URL.Query().Get("after"))
	}
	if raw == "" {
		return 0, nil
	}
	seq, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || seq < 0 {
		return 0, fmt.Errorf("invalid resume point %q", raw)
	}
	return seq, nil
}

func writeEvents(w io.Writer, batch []events.Event) error {
	for _, ev := range batch {
		payload, err := json.Marshal(ev)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", ev.Seq, ev.Type, payload); err != nil {
			return err
		}
	}
	return nil
}

func writeJSONError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"error": message})
}
