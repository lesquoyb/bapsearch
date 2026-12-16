package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/lesquoyb/bapsearch/internal/events"
)

// ErrNotFound is returned when a run does not exist.
var ErrNotFound = errors.New("not found")

// Run statuses.
const (
	StatusRunning   = "running"
	StatusDone      = "done"
	StatusFailed    = "failed"
	StatusCancelled = "cancelled"
)

// Run is the persisted header of a run.
type Run struct {
	ID        string          `json:"id"`
	Kind      string          `json:"kind"`
	Input     json.RawMessage `json:"input"`
	Status    string          `json:"status"`
	CreatedAt time.Time       `json:"created_at"`
	UpdatedAt time.Time       `json:"updated_at"`
	// User started the run (the authenticating proxy's user; empty
	// without users).
	User string `json:"user,omitempty"`
}

// CreateRun inserts a run and waits for the commit, so its events can follow.
func (s *Store) CreateRun(ctx context.Context, run Run) error {
	input := run.Input
	if len(input) == 0 {
		input = json.RawMessage("null")
	}
	return s.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(
			`INSERT INTO runs (id, kind, input, status, created_at, updated_at, user) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			run.ID, run.Kind, string(input), run.Status, unixMillis(run.CreatedAt), unixMillis(run.UpdatedAt), run.User,
		)
		return err
	})
}

// SetRunStatus updates a run's status asynchronously.
func (s *Store) SetRunStatus(id, status string, at time.Time, done func(error)) error {
	return s.WriteAsync(func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE runs SET status = ?, updated_at = ? WHERE id = ?`, status, unixMillis(at), id)
		return err
	}, done)
}

// InterruptRunning closes the runs left "running" by a previous process (a
// crash or a hard stop): each gets a terminal run.failed event and the failed
// status, so no client waits forever on a run nobody will finish. Call it at
// startup, before starting new runs.
func (s *Store) InterruptRunning(ctx context.Context, at time.Time) (int, error) {
	var count int
	err := s.Write(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRow(`SELECT COUNT(*) FROM runs WHERE status = ?`, StatusRunning).Scan(&count); err != nil {
			return err
		}
		if count == 0 {
			return nil
		}
		if _, err := tx.Exec(`
			INSERT INTO events (run_id, seq, type, at, data)
			SELECT id,
			       COALESCE((SELECT MAX(seq) FROM events WHERE events.run_id = runs.id), 0) + 1,
			       ?, ?, ?
			FROM runs WHERE status = ?`,
			events.RunFailed, unixMillis(at), `{"error":"interrupted: the server stopped during this run"}`, StatusRunning,
		); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE runs SET status = ?, updated_at = ? WHERE status = ?`, StatusFailed, unixMillis(at), StatusRunning)
		return err
	})
	return count, err
}

// GetRun returns a run header.
func (s *Store) GetRun(ctx context.Context, id string) (Run, error) {
	var run Run
	var input string
	var created, updated int64
	err := s.read.QueryRowContext(ctx,
		`SELECT id, kind, input, status, created_at, updated_at, user FROM runs WHERE id = ?`, id,
	).Scan(&run.ID, &run.Kind, &input, &run.Status, &created, &updated, &run.User)
	if errors.Is(err, sql.ErrNoRows) {
		return Run{}, ErrNotFound
	}
	if err != nil {
		return Run{}, err
	}
	run.Input = json.RawMessage(input)
	run.CreatedAt = fromMillis(created)
	run.UpdatedAt = fromMillis(updated)
	return run, nil
}

// AppendEvent persists an event asynchronously (it implements events.Journal).
func (s *Store) AppendEvent(ev events.Event, done func(error)) error {
	data := ev.Data
	if len(data) == 0 {
		data = json.RawMessage("null")
	}
	return s.WriteAsync(func(tx *sql.Tx) error {
		_, err := tx.Exec(
			`INSERT INTO events (run_id, seq, type, at, data) VALUES (?, ?, ?, ?, ?)`,
			ev.RunID, ev.Seq, ev.Type, unixMillis(ev.At), string(data),
		)
		return err
	}, done)
}

// Events returns a run's events with seq > afterSeq, in order. found is false
// when the run does not exist (it implements events.Journal).
func (s *Store) Events(ctx context.Context, runID string, afterSeq int64) ([]events.Event, bool, error) {
	if _, err := s.GetRun(ctx, runID); err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, false, nil
		}
		return nil, false, err
	}
	rows, err := s.read.QueryContext(ctx,
		`SELECT seq, type, at, data FROM events WHERE run_id = ? AND seq > ? ORDER BY seq`, runID, afterSeq)
	if err != nil {
		return nil, true, err
	}
	defer rows.Close()
	var list []events.Event
	for rows.Next() {
		ev := events.Event{RunID: runID}
		var at int64
		var data string
		if err := rows.Scan(&ev.Seq, &ev.Type, &at, &data); err != nil {
			return nil, true, err
		}
		ev.At = fromMillis(at)
		if data != "null" {
			ev.Data = json.RawMessage(data)
		}
		list = append(list, ev)
	}
	return list, true, rows.Err()
}
