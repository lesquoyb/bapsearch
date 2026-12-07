// Package events is bapsearch's event backbone.
//
// Every run (a search, a follow-up, an advanced research) is an append-only
// log of numbered events. Producers publish; consumers (browser SSE streams,
// MCP progress notifications, tests) read the log through a cursor and are
// woken when it grows. Nobody polls: a slow consumer never blocks a producer
// and never loses an event, and a reconnecting client resumes from the last
// sequence number it saw.
//
// Live runs are kept in memory; every event is also persisted through a
// Journal, and a finished run is dropped from memory once its last event is
// on disk. Reading a finished run replays it from the journal.
package events

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"time"
)

// Event is one entry of a run's log.
type Event struct {
	RunID string          `json:"run_id"`
	Seq   int64           `json:"seq"`
	Type  string          `json:"type"`
	At    time.Time       `json:"at"`
	Data  json.RawMessage `json:"data,omitempty"`
}

// Run lifecycle event types. Exactly one terminal event ends every run.
const (
	RunStarted   = "run.started"
	RunDone      = "run.done"
	RunFailed    = "run.failed"
	RunCancelled = "run.cancelled"
	// RunConcluding: the user asked the run to stop gathering and conclude
	// with what it found (not terminal: the answer follows).
	RunConcluding = "run.concluding"
)

// IsTerminal reports whether an event type ends a run.
func IsTerminal(eventType string) bool {
	return eventType == RunDone || eventType == RunFailed || eventType == RunCancelled
}

// Journal persists events. AppendEvent must not block and must commit events
// in the order it receives them.
type Journal interface {
	AppendEvent(ev Event, done func(error)) error
	Events(ctx context.Context, runID string, afterSeq int64) ([]Event, bool, error)
}

var (
	// ErrUnknownRun is returned for a run that is neither live nor journaled.
	ErrUnknownRun = errors.New("unknown run")
	// ErrRunFinished is returned when publishing to a run that has ended.
	ErrRunFinished = errors.New("run already finished")
	// ErrRunExists is returned when starting a run id twice.
	ErrRunExists = errors.New("run already exists")
)

// Bus routes events from producers to consumers.
type Bus struct {
	journal Journal
	logger  *slog.Logger
	now     func() time.Time

	mu   sync.Mutex
	runs map[string]*runLog
}

type runLog struct {
	mu       sync.Mutex
	events   []Event // events[i].Seq == i+1
	finished bool
	// notify is closed (and replaced) on every append: a broadcast that
	// wakes all waiting cursors without per-consumer queues.
	notify chan struct{}
}

// NewBus creates a bus persisting through journal.
func NewBus(journal Journal, logger *slog.Logger) *Bus {
	if logger == nil {
		logger = slog.Default()
	}
	return &Bus{journal: journal, logger: logger, now: time.Now, runs: map[string]*runLog{}}
}

// Start registers a new live run.
func (b *Bus) Start(runID string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.runs[runID]; ok {
		return ErrRunExists
	}
	b.runs[runID] = &runLog{notify: make(chan struct{})}
	return nil
}

// Publish appends an event to a live run. data is marshalled to JSON
// (json.RawMessage is used as is; nil means no payload).
func (b *Bus) Publish(runID, eventType string, data any) (Event, error) {
	payload, err := encode(data)
	if err != nil {
		return Event{}, fmt.Errorf("encoding %s: %w", eventType, err)
	}

	b.mu.Lock()
	log := b.runs[runID]
	b.mu.Unlock()
	if log == nil {
		return Event{}, ErrUnknownRun
	}

	log.mu.Lock()
	defer log.mu.Unlock()
	if log.finished {
		return Event{}, ErrRunFinished
	}
	ev := Event{
		RunID: runID,
		Seq:   int64(len(log.events)) + 1,
		Type:  eventType,
		At:    b.now().UTC(),
		Data:  payload,
	}
	log.events = append(log.events, ev)
	terminal := IsTerminal(eventType)
	if terminal {
		log.finished = true
	}
	close(log.notify)
	log.notify = make(chan struct{})

	// Enqueued under the run lock so the journal receives events in order:
	// when the terminal event is committed, every earlier one is too.
	done := func(err error) {
		if err != nil {
			b.logger.Error("event_persist_failed", "run_id", runID, "seq", ev.Seq, "type", eventType, "error", err)
		}
	}
	if terminal {
		done = func(err error) {
			if err != nil {
				b.logger.Error("event_persist_failed", "run_id", runID, "seq", ev.Seq, "type", eventType, "error", err)
				return // keep the run in memory: it is the only full copy
			}
			b.mu.Lock()
			delete(b.runs, runID)
			b.mu.Unlock()
		}
	}
	if err := b.journal.AppendEvent(ev, done); err != nil {
		b.logger.Error("event_persist_failed", "run_id", runID, "seq", ev.Seq, "type", eventType, "error", err)
	}
	return ev, nil
}

func encode(data any) (json.RawMessage, error) {
	switch value := data.(type) {
	case nil:
		return nil, nil
	case json.RawMessage:
		return value, nil
	default:
		return json.Marshal(value)
	}
}

// Live reports whether a run is currently in memory and not finished.
func (b *Bus) Live(runID string) bool {
	b.mu.Lock()
	log := b.runs[runID]
	b.mu.Unlock()
	if log == nil {
		return false
	}
	log.mu.Lock()
	defer log.mu.Unlock()
	return !log.finished
}

// Subscribe returns a cursor positioned after afterSeq. Live runs are read
// from memory; finished runs are replayed from the journal.
func (b *Bus) Subscribe(ctx context.Context, runID string, afterSeq int64) (*Cursor, error) {
	if afterSeq < 0 {
		afterSeq = 0
	}
	b.mu.Lock()
	log := b.runs[runID]
	b.mu.Unlock()
	if log != nil {
		return &Cursor{log: log, pos: afterSeq}, nil
	}

	list, found, err := b.journal.Events(ctx, runID, 0)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, ErrUnknownRun
	}
	// No producer exists for a run that is not in memory: it is complete.
	replay := &runLog{events: list, finished: true, notify: make(chan struct{})}
	return &Cursor{log: replay, pos: afterSeq}, nil
}

// Cursor reads a run's events in order.
type Cursor struct {
	log *runLog
	pos int64 // sequence number of the last event returned
}

// Next returns the events after the cursor, waiting for at least one. It
// returns io.EOF once the run is finished and everything was read. If ctx
// is already done, Next still returns what is available without waiting.
func (c *Cursor) Next(ctx context.Context) ([]Event, error) {
	for {
		c.log.mu.Lock()
		available := int64(len(c.log.events))
		if c.pos < available {
			batch := c.log.events[c.pos:available:available]
			c.pos = available
			c.log.mu.Unlock()
			return batch, nil
		}
		if c.log.finished {
			c.log.mu.Unlock()
			return nil, io.EOF
		}
		wait := c.log.notify
		c.log.mu.Unlock()

		select {
		case <-wait:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}
