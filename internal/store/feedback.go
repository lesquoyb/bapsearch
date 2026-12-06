package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Feedback targets.
const (
	FeedbackAnswer  = "answer"  // the answer as a whole
	FeedbackSource  = "source"  // a page given to the generator
	FeedbackPassage = "passage" // one passage
	FeedbackOpen    = "open"    // implicit: the user opened a source
)

// Feedback is one thing the user said, or did, about a run.
type Feedback struct {
	RunID string    `json:"run_id"`
	At    time.Time `json:"at"`
	// Target is FeedbackAnswer, FeedbackSource, FeedbackPassage or
	// FeedbackOpen.
	Target string `json:"target"`
	URL    string `json:"url,omitempty"`
	// Index is the passage, for FeedbackPassage.
	Index *int `json:"index,omitempty"`
	// Value is 1 (useful), -1 (not useful), 0 (withdrawn, or a signal).
	Value int    `json:"value"`
	Note  string `json:"note,omitempty"`
}

// AddFeedback records feedback on an existing run.
func (s *Store) AddFeedback(ctx context.Context, f Feedback) error {
	if _, err := s.GetRun(ctx, f.RunID); err != nil {
		return err
	}
	var index any
	if f.Index != nil {
		index = *f.Index
	}
	return s.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO feedback (run_id, at, target, url, passage_index, value, note) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			f.RunID, unixMillis(f.At), f.Target, f.URL, index, f.Value, f.Note)
		return err
	})
}

// RunFeedback lists a run's feedback, oldest first.
func (s *Store) RunFeedback(ctx context.Context, runID string) ([]Feedback, error) {
	return s.queryFeedback(ctx, `SELECT run_id, at, target, url, passage_index, value, note FROM feedback WHERE run_id = ? ORDER BY id`, runID)
}

// AllFeedback lists every feedback, oldest first (dataset export).
func (s *Store) AllFeedback(ctx context.Context) ([]Feedback, error) {
	return s.queryFeedback(ctx, `SELECT run_id, at, target, url, passage_index, value, note FROM feedback ORDER BY id`)
}

func (s *Store) queryFeedback(ctx context.Context, query string, args ...any) ([]Feedback, error) {
	rows, err := s.read.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []Feedback
	for rows.Next() {
		var f Feedback
		var at int64
		var index sql.NullInt64
		if err := rows.Scan(&f.RunID, &at, &f.Target, &f.URL, &index, &f.Value, &f.Note); err != nil {
			return nil, err
		}
		f.At = fromMillis(at)
		if index.Valid {
			i := int(index.Int64)
			f.Index = &i
		}
		list = append(list, f)
	}
	return list, rows.Err()
}

// ListRuns lists a user's runs newest first, at most count of them. after
// is the id of the last run of the previous page (empty for the first
// page); more is true when older runs remain.
func (s *Store) ListRuns(ctx context.Context, user, after string, count int) (runs []Run, more bool, err error) {
	if count <= 0 {
		return nil, false, errors.New("list runs: count must be positive")
	}
	where, args := "WHERE user = ?", []any{user}
	if after != "" {
		last, err := s.GetRun(ctx, after)
		if err != nil {
			return nil, false, err
		}
		at := unixMillis(last.CreatedAt)
		where += " AND (created_at < ? OR (created_at = ? AND id < ?))"
		args = append(args, at, at, after)
	}
	rows, err := s.read.QueryContext(ctx,
		`SELECT id, kind, input, status, created_at, updated_at, user FROM runs `+where+` ORDER BY created_at DESC, id DESC LIMIT ?`,
		append(args, count+1)...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var run Run
		var input string
		var created, updated int64
		if err := rows.Scan(&run.ID, &run.Kind, &input, &run.Status, &created, &updated, &run.User); err != nil {
			return nil, false, err
		}
		run.Input = []byte(input)
		run.CreatedAt, run.UpdatedAt = fromMillis(created), fromMillis(updated)
		runs = append(runs, run)
	}
	if len(runs) > count {
		return runs[:count], true, rows.Err()
	}
	return runs, false, rows.Err()
}

// AllRuns lists every run of every user, oldest first (dataset export).
func (s *Store) AllRuns(ctx context.Context) ([]Run, error) {
	rows, err := s.read.QueryContext(ctx,
		`SELECT id, kind, input, status, created_at, updated_at, user FROM runs ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var runs []Run
	for rows.Next() {
		var run Run
		var input string
		var created, updated int64
		if err := rows.Scan(&run.ID, &run.Kind, &input, &run.Status, &created, &updated, &run.User); err != nil {
			return nil, err
		}
		run.Input = []byte(input)
		run.CreatedAt, run.UpdatedAt = fromMillis(created), fromMillis(updated)
		runs = append(runs, run)
	}
	return runs, rows.Err()
}
