// Package runs starts, tracks and cancels runs. A run function receives a
// context (cancelled on user request or shutdown) and emits events; the
// manager guarantees exactly one terminal event per run, whatever happens
// (return, error, cancellation, panic). A run that gathers for as long as it
// is let (the advanced mode) also watches Gathering(ctx): the user may ask
// it to conclude with what it has found.
package runs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/lesquoyb/bapsearch/internal/events"
	"github.com/lesquoyb/bapsearch/internal/store"
)

// Store is the persistence the manager needs.
type Store interface {
	CreateRun(ctx context.Context, run store.Run) error
	SetRunStatus(id, status string, at time.Time, done func(error)) error
}

type userKey struct{}

// WithUser marks ctx as a request of user: the runs it starts are theirs.
func WithUser(ctx context.Context, user string) context.Context {
	return context.WithValue(ctx, userKey{}, user)
}

// User is the user of a request ("" without users).
func User(ctx context.Context) string {
	user, _ := ctx.Value(userKey{}).(string)
	return user
}

// Func is the body of a run.
type Func func(ctx context.Context, run *Run) error

// ErrConcluded is the cause of a gathering context ended by Manager.Conclude.
var ErrConcluded = errors.New("the user asked to conclude with what was found")

type gatheringKey struct{}

// Gathering is the context a run gathers in: done, with cause ErrConcluded,
// once the user asks the run to conclude (Manager.Conclude), and when the
// run ends. Outside a run, ctx itself.
func Gathering(ctx context.Context) context.Context {
	if g, ok := ctx.Value(gatheringKey{}).(context.Context); ok {
		return g
	}
	return ctx
}

// WithGathering gives ctx a gathering context (see Gathering) and the
// function that ends it with ErrConcluded. Manager.Start does it for every
// run; tests of run bodies do it themselves.
func WithGathering(ctx context.Context) (context.Context, func()) {
	gathering, conclude := context.WithCancelCause(ctx)
	return context.WithValue(ctx, gatheringKey{}, gathering), func() { conclude(ErrConcluded) }
}

// live is a running run's controls.
type live struct {
	cancel    context.CancelFunc
	conclude  func()
	concluded bool
}

// Run is the handle given to a run body.
type Run struct {
	ID  string
	bus *events.Bus
}

// Emit publishes an event of this run.
func (r *Run) Emit(eventType string, data any) error {
	_, err := r.bus.Publish(r.ID, eventType, data)
	return err
}

// Manager owns the live runs.
type Manager struct {
	bus    *events.Bus
	store  Store
	logger *slog.Logger
	now    func() time.Time

	base       context.Context
	cancelBase context.CancelFunc
	wg         sync.WaitGroup

	mu     sync.Mutex
	active map[string]*live
}

// NewManager creates a manager.
func NewManager(bus *events.Bus, st Store, logger *slog.Logger) *Manager {
	if logger == nil {
		logger = slog.Default()
	}
	base, cancel := context.WithCancel(context.Background())
	return &Manager{
		bus:        bus,
		store:      st,
		logger:     logger,
		now:        time.Now,
		base:       base,
		cancelBase: cancel,
		active:     map[string]*live{},
	}
}

// NewID returns a unique, time-ordered run id.
func NewID() string {
	random := make([]byte, 8)
	if _, err := rand.Read(random); err != nil {
		panic(err)
	}
	return strconv.FormatInt(time.Now().UnixMilli(), 36) + "-" + hex.EncodeToString(random)
}

// Start creates a run and executes fn in its own goroutine. It returns once
// the run exists and its run.started event is published, so a client can
// subscribe immediately.
func (m *Manager) Start(ctx context.Context, kind string, input any, fn Func) (string, error) {
	inputJSON, err := json.Marshal(input)
	if err != nil {
		return "", fmt.Errorf("encoding run input: %w", err)
	}
	id := NewID()
	now := m.now().UTC()
	if err := m.store.CreateRun(ctx, store.Run{
		ID: id, Kind: kind, Input: inputJSON, Status: store.StatusRunning, CreatedAt: now, UpdatedAt: now, User: User(ctx),
	}); err != nil {
		return "", fmt.Errorf("creating run: %w", err)
	}
	if err := m.bus.Start(id); err != nil {
		return "", err
	}
	if _, err := m.bus.Publish(id, events.RunStarted, map[string]any{"kind": kind, "input": json.RawMessage(inputJSON)}); err != nil {
		return "", err
	}

	runCtx, cancel := context.WithCancel(m.base)
	runCtx, conclude := WithGathering(runCtx)
	m.mu.Lock()
	m.active[id] = &live{cancel: cancel, conclude: conclude}
	m.mu.Unlock()

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		defer cancel()
		err := m.execute(runCtx, &Run{ID: id, bus: m.bus}, fn)
		m.finish(runCtx, id, err)
	}()
	return id, nil
}

func (m *Manager) execute(ctx context.Context, run *Run, fn Func) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			m.logger.Error("run_panicked", "run_id", run.ID, "panic", recovered)
			err = fmt.Errorf("internal error: %v", recovered)
		}
	}()
	return fn(ctx, run)
}

func (m *Manager) finish(ctx context.Context, id string, err error) {
	m.mu.Lock()
	delete(m.active, id)
	m.mu.Unlock()

	eventType, status := events.RunDone, store.StatusDone
	var data any
	switch {
	case err == nil:
	case ctx.Err() != nil || errors.Is(err, context.Canceled):
		eventType, status = events.RunCancelled, store.StatusCancelled
	default:
		eventType, status = events.RunFailed, store.StatusFailed
		data = map[string]string{"error": err.Error()}
	}
	if _, pubErr := m.bus.Publish(id, eventType, data); pubErr != nil {
		m.logger.Error("run_finish_publish_failed", "run_id", id, "error", pubErr)
	}
	if setErr := m.store.SetRunStatus(id, status, m.now().UTC(), func(e error) {
		if e != nil {
			m.logger.Error("run_status_persist_failed", "run_id", id, "error", e)
		}
	}); setErr != nil {
		m.logger.Error("run_status_persist_failed", "run_id", id, "error", setErr)
	}
	m.logger.Info("run_finished", "run_id", id, "status", status)
}

// Cancel requests the cancellation of a live run. It reports whether the run
// was live.
func (m *Manager) Cancel(id string) bool {
	m.mu.Lock()
	run := m.active[id]
	m.mu.Unlock()
	if run == nil {
		return false
	}
	run.cancel()
	return true
}

// Conclude asks a live run to stop gathering and conclude with what it has
// found (run.concluding is published once). It reports whether the run was
// live.
func (m *Manager) Conclude(id string) bool {
	m.mu.Lock()
	run := m.active[id]
	first := run != nil && !run.concluded
	if first {
		run.concluded = true
	}
	m.mu.Unlock()
	if run == nil {
		return false
	}
	if first {
		if _, err := m.bus.Publish(id, events.RunConcluding, nil); err != nil {
			m.logger.Error("run_concluding_publish_failed", "run_id", id, "error", err)
		}
		run.conclude()
	}
	return true
}

// Shutdown cancels every live run and waits for them to end.
func (m *Manager) Shutdown(ctx context.Context) error {
	m.cancelBase()
	done := make(chan struct{})
	go func() {
		m.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
