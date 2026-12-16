package runs

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/lesquoyb/bapsearch/internal/events"
	"github.com/lesquoyb/bapsearch/internal/store"
)

func setup(t *testing.T) (*Manager, *events.Bus, *store.Store) {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bus := events.NewBus(st, nil)
	manager := NewManager(bus, st, nil)
	t.Cleanup(func() {
		manager.Shutdown(context.Background())
		st.Close()
	})
	return manager, bus, st
}

func eventsOf(t *testing.T, bus *events.Bus, id string) []events.Event {
	t.Helper()
	cursor, err := bus.Subscribe(context.Background(), id, 0)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var all []events.Event
	for {
		batch, err := cursor.Next(ctx)
		if errors.Is(err, io.EOF) {
			return all
		}
		if err != nil {
			t.Fatalf("reading run: %v", err)
		}
		all = append(all, batch...)
	}
}

func types(list []events.Event) []string {
	out := make([]string, len(list))
	for i, ev := range list {
		out[i] = ev.Type
	}
	return out
}

func waitStatus(t *testing.T, st *store.Store, id, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		run, err := st.GetRun(context.Background(), id)
		if err == nil && run.Status == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("run %s status = %q, want %q", id, run.Status, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestRunDone(t *testing.T) {
	manager, bus, st := setup(t)
	id, err := manager.Start(context.Background(), "test", map[string]string{"q": "hello"}, func(ctx context.Context, run *Run) error {
		return run.Emit("step", map[string]int{"n": 1})
	})
	if err != nil {
		t.Fatal(err)
	}
	got := eventsOf(t, bus, id)
	if want := []string{events.RunStarted, "step", events.RunDone}; len(got) != 3 || types(got)[0] != want[0] || types(got)[1] != want[1] || types(got)[2] != want[2] {
		t.Fatalf("events = %v", types(got))
	}
	var started struct {
		Kind  string          `json:"kind"`
		Input json.RawMessage `json:"input"`
	}
	json.Unmarshal(got[0].Data, &started)
	if started.Kind != "test" || string(started.Input) != `{"q":"hello"}` {
		t.Fatalf("run.started data = %s", got[0].Data)
	}
	waitStatus(t, st, id, store.StatusDone)
}

func TestRunFailed(t *testing.T) {
	manager, bus, st := setup(t)
	id, _ := manager.Start(context.Background(), "test", nil, func(ctx context.Context, run *Run) error {
		return errors.New("boom")
	})
	got := eventsOf(t, bus, id)
	last := got[len(got)-1]
	if last.Type != events.RunFailed || string(last.Data) != `{"error":"boom"}` {
		t.Fatalf("last = %s %s", last.Type, last.Data)
	}
	waitStatus(t, st, id, store.StatusFailed)
}

func TestRunPanicBecomesFailure(t *testing.T) {
	manager, bus, _ := setup(t)
	id, _ := manager.Start(context.Background(), "test", nil, func(ctx context.Context, run *Run) error {
		panic("oops")
	})
	got := eventsOf(t, bus, id)
	if got[len(got)-1].Type != events.RunFailed {
		t.Fatalf("events = %v", types(got))
	}
}

func TestRunCancel(t *testing.T) {
	manager, bus, st := setup(t)
	started := make(chan struct{})
	id, _ := manager.Start(context.Background(), "test", nil, func(ctx context.Context, run *Run) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	})
	<-started
	if !manager.Cancel(id) {
		t.Fatal("cancel reported the run as not live")
	}
	got := eventsOf(t, bus, id)
	if got[len(got)-1].Type != events.RunCancelled {
		t.Fatalf("events = %v", types(got))
	}
	waitStatus(t, st, id, store.StatusCancelled)
	if manager.Cancel(id) {
		t.Fatal("a finished run cannot be cancelled")
	}
}

func TestShutdownCancelsLiveRuns(t *testing.T) {
	manager, bus, _ := setup(t)
	started := make(chan struct{})
	id, _ := manager.Start(context.Background(), "test", nil, func(ctx context.Context, run *Run) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	})
	<-started
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := manager.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	got := eventsOf(t, bus, id)
	if got[len(got)-1].Type != events.RunCancelled {
		t.Fatalf("events = %v", types(got))
	}
}

func TestRunConclude(t *testing.T) {
	manager, bus, st := setup(t)
	started := make(chan struct{})
	id, _ := manager.Start(context.Background(), "test", nil, func(ctx context.Context, run *Run) error {
		close(started)
		gathering := Gathering(ctx)
		<-gathering.Done()
		if !errors.Is(context.Cause(gathering), ErrConcluded) || ctx.Err() != nil {
			return errors.New("gathering ended for another reason")
		}
		// The run goes on: it answers with what it found.
		return run.Emit("answer.done", map[string]string{"text": "ok"})
	})
	<-started
	if !manager.Conclude(id) || !manager.Conclude(id) {
		t.Fatal("conclude reported the run as not live")
	}
	got := types(eventsOf(t, bus, id))
	want := []string{events.RunStarted, events.RunConcluding, "answer.done", events.RunDone}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("events = %v, want %v (run.concluding once)", got, want)
	}
	waitStatus(t, st, id, store.StatusDone)
	if manager.Conclude(id) {
		t.Fatal("a finished run cannot conclude")
	}
	if Gathering(context.Background()) != context.Background() {
		t.Fatal("outside a run, Gathering is the context itself")
	}
}
