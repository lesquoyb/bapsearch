package api

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lesquoyb/bapsearch/internal/events"
	"github.com/lesquoyb/bapsearch/internal/runs"
	"github.com/lesquoyb/bapsearch/internal/store"
)

type sseEvent struct {
	id   int64
	name string
	data events.Event
}

// sseStream reads events from an open SSE response.
type sseStream struct {
	resp   *http.Response
	reader *bufio.Reader
}

func openStream(t *testing.T, url string, lastID int64) *sseStream {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	if lastID > 0 {
		req.Header.Set("Last-Event-ID", strconv.FormatInt(lastID, 10))
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return &sseStream{resp: resp, reader: bufio.NewReader(resp.Body)}
}

// next returns the next event, skipping keepalive comments; ok is false at
// end of stream.
func (s *sseStream) next(t *testing.T) (sseEvent, bool) {
	t.Helper()
	var ev sseEvent
	for {
		line, err := s.reader.ReadString('\n')
		if err != nil {
			return sseEvent{}, false
		}
		line = strings.TrimRight(line, "\r\n")
		switch {
		case line == "":
			if ev.name != "" {
				return ev, true
			}
		case strings.HasPrefix(line, ":"):
		case strings.HasPrefix(line, "id: "):
			ev.id, _ = strconv.ParseInt(strings.TrimPrefix(line, "id: "), 10, 64)
		case strings.HasPrefix(line, "event: "):
			ev.name = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &ev.data); err != nil {
				t.Fatalf("bad data line %q: %v", line, err)
			}
		}
	}
}

func (s *sseStream) close() { s.resp.Body.Close() }

func setup(t *testing.T) (*httptest.Server, *runs.Manager) {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bus := events.NewBus(st, nil)
	manager := runs.NewManager(bus, st, nil)
	server := httptest.NewServer(New(bus, manager, nil).Handler())
	t.Cleanup(func() {
		server.Close()
		manager.Shutdown(context.Background())
		st.Close()
	})
	return server, manager
}

// TestResumeWithoutLossOrDuplicate is the bloc-0 acceptance test for the
// event transport: a client disconnects mid-run, events keep coming, and on
// reconnection it gets exactly the ones it missed.
func TestResumeWithoutLossOrDuplicate(t *testing.T) {
	server, manager := setup(t)
	step := make(chan struct{})
	id, err := manager.Start(context.Background(), "test", nil, func(ctx context.Context, run *runs.Run) error {
		for i := 1; i <= 10; i++ {
			<-step
			if err := run.Emit("step", map[string]int{"i": i}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	url := server.URL + "/api/runs/" + id + "/events"

	// First connection: run.started + 4 steps, then drop.
	first := openStream(t, url, 0)
	if first.resp.StatusCode != http.StatusOK || !strings.HasPrefix(first.resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("status %d, type %q", first.resp.StatusCode, first.resp.Header.Get("Content-Type"))
	}
	var seen []int64
	for len(seen) < 5 {
		if len(seen) >= 1 {
			step <- struct{}{}
		}
		ev, ok := first.next(t)
		if !ok {
			t.Fatal("stream ended early")
		}
		seen = append(seen, ev.id)
	}
	first.close()

	// While disconnected, three more steps happen.
	for i := 0; i < 3; i++ {
		step <- struct{}{}
	}

	// Reconnect from the last seen id, let the run finish.
	second := openStream(t, url, seen[len(seen)-1])
	defer second.close()
	go func() {
		for i := 0; i < 3; i++ {
			step <- struct{}{}
		}
	}()
	for {
		ev, ok := second.next(t)
		if !ok {
			break
		}
		seen = append(seen, ev.id)
		if ev.data.Seq != ev.id || ev.data.RunID != id {
			t.Fatalf("event payload mismatch: %+v", ev)
		}
		if events.IsTerminal(ev.name) {
			if ev.name != events.RunDone {
				t.Fatalf("terminal = %s", ev.name)
			}
		}
	}
	// run.started + 10 steps + run.done = 12 events, each exactly once.
	if len(seen) != 12 {
		t.Fatalf("saw %d events: %v", len(seen), seen)
	}
	for i, id := range seen {
		if id != int64(i+1) {
			t.Fatalf("sequence broken at %d: %v", i, seen)
		}
	}

	// Fully caught up on a finished run: 204 stops EventSource reconnecting.
	deadline := time.Now().Add(5 * time.Second)
	for {
		resp, err := http.DefaultClient.Do(mustRequest(url, 12))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode == http.StatusNoContent {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("caught-up client got %d, want 204", resp.StatusCode)
		}
		time.Sleep(10 * time.Millisecond)
	}

	// A late client replays the whole finished run from the database.
	replay := openStream(t, url, 0)
	defer replay.close()
	count := 0
	for {
		if _, ok := replay.next(t); !ok {
			break
		}
		count++
	}
	if count != 12 {
		t.Fatalf("replay gave %d events", count)
	}
}

func mustRequest(url string, lastID int64) *http.Request {
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	req.Header.Set("Last-Event-ID", strconv.FormatInt(lastID, 10))
	return req
}

func TestUnknownRunIs404(t *testing.T) {
	server, _ := setup(t)
	resp, err := http.Get(server.URL + "/api/runs/nope/events")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}

func TestCancelEndpoint(t *testing.T) {
	server, manager := setup(t)
	started := make(chan struct{})
	id, _ := manager.Start(context.Background(), "test", nil, func(ctx context.Context, run *runs.Run) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	})
	<-started
	resp, err := http.Post(server.URL+"/api/runs/"+id+"/cancel", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	stream := openStream(t, server.URL+"/api/runs/"+id+"/events", 0)
	defer stream.close()
	var last string
	for {
		ev, ok := stream.next(t)
		if !ok {
			break
		}
		last = ev.name
	}
	if last != events.RunCancelled {
		t.Fatalf("last event = %q", last)
	}
}

func TestConcludeEndpoint(t *testing.T) {
	server, manager := setup(t)
	started := make(chan struct{})
	id, _ := manager.Start(context.Background(), "test", nil, func(ctx context.Context, run *runs.Run) error {
		close(started)
		<-runs.Gathering(ctx).Done()
		return run.Emit("answer.done", nil)
	})
	<-started
	post := func() int {
		resp, err := http.Post(server.URL+"/api/runs/"+id+"/conclude", "", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if status := post(); status != http.StatusAccepted {
		t.Fatalf("status = %d", status)
	}
	stream := openStream(t, server.URL+"/api/runs/"+id+"/events", 0)
	defer stream.close()
	var names []string
	for {
		ev, ok := stream.next(t)
		if !ok {
			break
		}
		names = append(names, ev.name)
	}
	if got := strings.Join(names, " "); got != "run.started run.concluding answer.done run.done" {
		t.Fatalf("events = %s", got)
	}
	if status := post(); status != http.StatusConflict {
		t.Fatalf("a finished run: status = %d", status)
	}
}

func TestBadResumePoint(t *testing.T) {
	server, _ := setup(t)
	resp, err := http.Get(server.URL + "/api/runs/x/events?after=abc")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}
