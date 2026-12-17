// Package store persists bapsearch's state in SQLite.
//
// SQLite runs in WAL mode so readers never wait for the writer. All writes go
// through a single goroutine that commits whatever is queued in one
// transaction: callers never block on each other, and bursts of events are
// batched naturally, without timers or buffer sizes to tune.
package store

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

// ErrClosed is returned by writes attempted after Close.
var ErrClosed = errors.New("store closed")

// Store is the SQLite-backed persistence layer.
type Store struct {
	write *sql.DB // exactly one connection: SQLite has a single writer
	read  *sql.DB // pool of read-only connections

	mu     sync.Mutex
	queue  []writeOp
	closed bool
	signal chan struct{}
	done   chan struct{}
}

type writeOp struct {
	fn   func(*sql.Tx) error
	done func(error) // may be nil
}

// Open opens the database in dir, creating it with the current schema if needed.
func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("creating data dir: %w", err)
	}
	path := filepath.Join(dir, "bapsearch.db")

	write, err := sql.Open("sqlite", dsn(path, false))
	if err != nil {
		return nil, err
	}
	write.SetMaxOpenConns(1)
	write.SetConnMaxLifetime(0)
	if err := ensureSchema(write, path); err != nil {
		write.Close()
		return nil, err
	}
	if _, err := write.Exec(mcpTokenSchema); err != nil {
		write.Close()
		return nil, fmt.Errorf("creating MCP token storage: %w", err)
	}

	read, err := sql.Open("sqlite", dsn(path, true))
	if err != nil {
		write.Close()
		return nil, err
	}

	s := &Store{
		write:  write,
		read:   read,
		signal: make(chan struct{}, 1),
		done:   make(chan struct{}),
	}
	go s.writer()
	return s, nil
}

func dsn(path string, readOnly bool) string {
	params := url.Values{}
	params.Add("_pragma", "journal_mode(WAL)")
	params.Add("_pragma", "synchronous(NORMAL)")
	params.Add("_pragma", "foreign_keys(1)")
	// Lock waits only happen around WAL checkpoints; never fail on them.
	params.Add("_pragma", "busy_timeout(10000)")
	if readOnly {
		params.Add("_pragma", "query_only(1)")
	}
	return "file:" + filepath.ToSlash(path) + "?" + params.Encode()
}

// schemaVersion identifies schema.sql. Bump it whenever schema.sql changes.
// There are no migrations: a database written by another version is refused
// with a clear message, never silently upgraded or misread.
const schemaVersion = 3

//go:embed schema.sql
var schema string

// ensureSchema creates the schema in a new database and refuses any database
// whose schema is not exactly this build's.
func ensureSchema(db *sql.DB, path string) error {
	var version, objects int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if err := db.QueryRow("SELECT count(*) FROM sqlite_schema").Scan(&objects); err != nil {
		return err
	}
	switch {
	case version == schemaVersion:
		return nil
	case version == 0 && objects == 0:
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err := tx.Exec(schema); err != nil {
			return fmt.Errorf("creating schema: %w", err)
		}
		if _, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", schemaVersion)); err != nil {
			return err
		}
		return tx.Commit()
	default:
		return fmt.Errorf("%s has schema version %d but this build uses version %d and does not migrate: "+
			"move or delete that file (or choose another data_dir) to start with an empty database", path, version, schemaVersion)
	}
}

// enqueue adds a write to the queue without ever blocking the caller.
func (s *Store) enqueue(op writeOp) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return ErrClosed
	}
	s.queue = append(s.queue, op)
	s.mu.Unlock()
	select {
	case s.signal <- struct{}{}:
	default:
	}
	return nil
}

// Write runs fn in a write transaction and waits for its commit.
func (s *Store) Write(ctx context.Context, fn func(*sql.Tx) error) error {
	result := make(chan error, 1)
	if err := s.enqueue(writeOp{fn: fn, done: func(err error) { result <- err }}); err != nil {
		return err
	}
	select {
	case err := <-result:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// WriteAsync queues fn; done (optional) is called once it is committed.
func (s *Store) WriteAsync(fn func(*sql.Tx) error, done func(error)) error {
	return s.enqueue(writeOp{fn: fn, done: done})
}

func (s *Store) writer() {
	defer close(s.done)
	for {
		<-s.signal
		for {
			s.mu.Lock()
			batch := s.queue
			s.queue = nil
			closed := s.closed
			s.mu.Unlock()
			if len(batch) == 0 {
				if closed {
					return
				}
				break
			}
			s.commit(batch)
		}
	}
}

// commit applies a batch in one transaction. If anything fails, each op is
// retried in its own transaction so one bad write cannot sink the others.
func (s *Store) commit(batch []writeOp) {
	if err := s.runTx(func(tx *sql.Tx) error {
		for _, op := range batch {
			if err := op.fn(tx); err != nil {
				return err
			}
		}
		return nil
	}); err == nil {
		for _, op := range batch {
			if op.done != nil {
				op.done(nil)
			}
		}
		return
	}
	for _, op := range batch {
		err := s.runTx(op.fn)
		if op.done != nil {
			op.done(err)
		}
	}
}

func (s *Store) runTx(fn func(*sql.Tx) error) error {
	tx, err := s.write.Begin()
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}

// Close flushes every queued write, then closes the database.
func (s *Store) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.mu.Unlock()
	select {
	case s.signal <- struct{}{}:
	default:
	}
	<-s.done
	return errors.Join(s.read.Close(), s.write.Close())
}

// Read exposes the read-only pool for queries.
func (s *Store) Read() *sql.DB { return s.read }

func unixMillis(t time.Time) int64 { return t.UnixMilli() }

func fromMillis(ms int64) time.Time { return time.UnixMilli(ms).UTC() }
