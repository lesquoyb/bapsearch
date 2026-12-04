package events

import (
	"context"
	"errors"
	"io"
	"sync"
	"testing"
	"time"
)

// memJournal is an in-memory Journal; commits can be held to test eviction.
type memJournal struct {
	mu     sync.Mutex
	events map[string][]Event
	hold   chan struct{} // when non-nil, terminal commits wait for it
}

func newMemJournal() *memJournal { return &memJournal{events: map[string][]Event{}} }

func (j *memJournal) AppendEvent(ev Event, done func(error)) error {
	commit := func() {
		j.mu.Lock()
		j.events[ev.RunID] = append(j.events[ev.RunID], ev)
		j.mu.Unlock()
		if done != nil {
			done(nil)
		}
	}
	if j.hold != nil && IsTerminal(ev.Type) {
		go func() { <-j.hold; commit() }()
		return nil
	}
	commit()
	return nil
}

func (j *memJournal) Events(_ context.Context, runID string, after int64) ([]Event, bool, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	list, ok := j.events[runID]
	if !ok {
		return nil, false, nil
	}
	var out []Event
	for _, ev := range list {
		if ev.Seq > after {
			out = append(out, ev)
		}
	}
	return out, true, nil
}

func readAll(c *Cursor) ([]Event, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var all []Event
	for {
		batch, err := c.Next(ctx)
		if errors.Is(err, io.EOF) {
			return all, nil
		}
		if err != nil {
			return all, err
		}
		all = append(all, batch...)
	}
}

func collect(t *testing.T, c *Cursor) []Event {
	t.Helper()
	all, err := readAll(c)
	if err != nil {
		t.Fatalf("cursor: %v", err)
	}
	return all
}

func TestPublishAndReadInOrder(t *testing.T) {
	bus := NewBus(newMemJournal(), nil)
	bus.Start("r")
	cursor, err := bus.Subscribe(context.Background(), "r", 0)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for i := 0; i < 100; i++ {
			bus.Publish("r", "step", map[string]int{"i": i})
		}
		bus.Publish("r", RunDone, nil)
	}()
	all := collect(t, cursor)
	if len(all) != 101 {
		t.Fatalf("got %d events", len(all))
	}
	for i, ev := range all {
		if ev.Seq != int64(i+1) {
			t.Fatalf("event %d has seq %d", i, ev.Seq)
		}
	}
	if all[100].Type != RunDone {
		t.Fatalf("last = %s", all[100].Type)
	}
}

func TestManyConcurrentReadersSeeEverything(t *testing.T) {
	bus := NewBus(newMemJournal(), nil)
	bus.Start("r")
	const readers, count = 8, 500
	var wg sync.WaitGroup
	results := make([][]Event, readers)
	errs := make([]error, readers)
	for r := 0; r < readers; r++ {
		cursor, _ := bus.Subscribe(context.Background(), "r", 0)
		wg.Add(1)
		go func(r int) {
			defer wg.Done()
			results[r], errs[r] = readAll(cursor)
		}(r)
	}
	for i := 0; i < count; i++ {
		bus.Publish("r", "step", nil)
	}
	bus.Publish("r", RunDone, nil)
	wg.Wait()
	for r, got := range results {
		if errs[r] != nil {
			t.Fatalf("reader %d: %v", r, errs[r])
		}
		if len(got) != count+1 {
			t.Fatalf("reader %d got %d events", r, len(got))
		}
	}
}

func TestResumeAfterSeq(t *testing.T) {
	bus := NewBus(newMemJournal(), nil)
	bus.Start("r")
	for i := 0; i < 5; i++ {
		bus.Publish("r", "step", nil)
	}
	bus.Publish("r", RunDone, nil)
	cursor, err := bus.Subscribe(context.Background(), "r", 3)
	if err != nil {
		t.Fatal(err)
	}
	got := collect(t, cursor)
	if len(got) != 3 || got[0].Seq != 4 {
		t.Fatalf("got %+v", got)
	}
}

func TestFinishedRunIsEvictedAfterPersistenceThenReplayed(t *testing.T) {
	journal := newMemJournal()
	journal.hold = make(chan struct{})
	bus := NewBus(journal, nil)
	bus.Start("r")
	bus.Publish("r", "step", nil)
	bus.Publish("r", RunDone, nil)

	// Terminal event not committed yet: the run must stay in memory.
	bus.mu.Lock()
	_, inMemory := bus.runs["r"]
	bus.mu.Unlock()
	if !inMemory {
		t.Fatal("run evicted before its terminal event was persisted")
	}

	close(journal.hold)
	deadline := time.Now().Add(2 * time.Second)
	for {
		bus.mu.Lock()
		_, inMemory = bus.runs["r"]
		bus.mu.Unlock()
		if !inMemory {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("run never evicted")
		}
		time.Sleep(5 * time.Millisecond)
	}

	cursor, err := bus.Subscribe(context.Background(), "r", 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := collect(t, cursor); len(got) != 2 || got[1].Type != RunDone {
		t.Fatalf("replay = %+v", got)
	}
}

func TestPublishAfterFinishFails(t *testing.T) {
	bus := NewBus(newMemJournal(), nil)
	bus.Start("r")
	bus.Publish("r", RunFailed, map[string]string{"error": "x"})
	if _, err := bus.Publish("r", "step", nil); !errors.Is(err, ErrRunFinished) && !errors.Is(err, ErrUnknownRun) {
		t.Fatalf("err = %v", err)
	}
}

func TestUnknownRun(t *testing.T) {
	bus := NewBus(newMemJournal(), nil)
	if _, err := bus.Subscribe(context.Background(), "nope", 0); !errors.Is(err, ErrUnknownRun) {
		t.Fatalf("err = %v", err)
	}
	if _, err := bus.Publish("nope", "x", nil); !errors.Is(err, ErrUnknownRun) {
		t.Fatalf("err = %v", err)
	}
}

func TestNextReturnsAvailableEventsEvenWithDoneContext(t *testing.T) {
	bus := NewBus(newMemJournal(), nil)
	bus.Start("r")
	bus.Publish("r", "step", nil)
	cursor, _ := bus.Subscribe(context.Background(), "r", 0)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	batch, err := cursor.Next(ctx)
	if err != nil || len(batch) != 1 {
		t.Fatalf("batch=%v err=%v", batch, err)
	}
	if _, err := cursor.Next(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}
