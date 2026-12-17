package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lesquoyb/bapsearch/internal/events"
)

func openTemp(t *testing.T) (*Store, string) {
	t.Helper()
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	return s, dir
}

func newRun(id string) Run {
	now := time.Now().UTC()
	return Run{ID: id, Kind: "test", Input: json.RawMessage(`{"q":"x"}`), Status: StatusRunning, CreatedAt: now, UpdatedAt: now}
}

func TestWALEnabled(t *testing.T) {
	s, _ := openTemp(t)
	defer s.Close()
	var mode string
	if err := s.Read().QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if mode != "wal" {
		t.Fatalf("journal_mode = %q, want wal", mode)
	}
}

func TestEventsSurviveCloseAndReopen(t *testing.T) {
	s, dir := openTemp(t)
	ctx := context.Background()
	if err := s.CreateRun(ctx, newRun("r1")); err != nil {
		t.Fatal(err)
	}
	for seq := int64(1); seq <= 50; seq++ {
		ev := events.Event{RunID: "r1", Seq: seq, Type: "step", At: time.Now(), Data: json.RawMessage(fmt.Sprintf(`{"n":%d}`, seq))}
		if err := s.AppendEvent(ev, nil); err != nil {
			t.Fatal(err)
		}
	}
	// Close must flush every queued write.
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	list, found, err := s2.Events(ctx, "r1", 10)
	if err != nil || !found {
		t.Fatalf("found=%v err=%v", found, err)
	}
	if len(list) != 40 || list[0].Seq != 11 || list[39].Seq != 50 {
		t.Fatalf("got %d events, first %d", len(list), list[0].Seq)
	}
	if string(list[0].Data) != `{"n":11}` {
		t.Fatalf("data = %s", list[0].Data)
	}
}

func TestMCPTokenStorageAddedToExistingDatabase(t *testing.T) {
	s, dir := openTemp(t)
	ctx := context.Background()
	if err := s.CreateRun(ctx, newRun("existing-run")); err != nil {
		t.Fatal(err)
	}
	if err := s.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec("DROP TABLE mcp_tokens")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if _, err := reopened.GetRun(ctx, "existing-run"); err != nil {
		t.Fatal(err)
	}
	token, _, err := reopened.CreateMCPToken(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	var digest []byte
	if err := reopened.Read().QueryRow("SELECT digest FROM mcp_tokens WHERE username = 'alice'").Scan(&digest); err != nil {
		t.Fatal(err)
	}
	if len(digest) != 32 || string(digest) == token {
		t.Fatal("SQLite should hold only the token digest")
	}
}

// A database from another schema version, or a foreign SQLite file, is
// refused with an actionable message instead of being misread.
func TestForeignSchemaIsRefused(t *testing.T) {
	for name, setup := range map[string]string{
		"other version": fmt.Sprintf("PRAGMA user_version = %d", schemaVersion+1),
		"foreign file":  "PRAGMA user_version = 0; DROP TABLE events; DROP TABLE runs; CREATE TABLE notes (x TEXT)",
	} {
		t.Run(name, func(t *testing.T) {
			s, dir := openTemp(t)
			if err := s.Write(context.Background(), func(tx *sql.Tx) error {
				_, err := tx.Exec(setup)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			_, err := Open(dir)
			if err == nil || !strings.Contains(err.Error(), "does not migrate") || !strings.Contains(err.Error(), "bapsearch.db") {
				t.Fatalf("want a clear refusal naming the file, got %v", err)
			}
		})
	}
}

func TestUnknownRun(t *testing.T) {
	s, _ := openTemp(t)
	defer s.Close()
	_, found, err := s.Events(context.Background(), "nope", 0)
	if err != nil || found {
		t.Fatalf("found=%v err=%v", found, err)
	}
	if _, err := s.GetRun(context.Background(), "nope"); err != ErrNotFound {
		t.Fatalf("err = %v", err)
	}
}

func TestBadWriteDoesNotSinkTheBatch(t *testing.T) {
	s, _ := openTemp(t)
	defer s.Close()
	ctx := context.Background()
	if err := s.CreateRun(ctx, newRun("r1")); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	results := make([]error, 3)
	wg.Add(3)
	// Seq 1 twice: the duplicate must fail alone, seq 2 must still land.
	for i, seq := range []int64{1, 1, 2} {
		i, seq := i, seq
		s.AppendEvent(events.Event{RunID: "r1", Seq: seq, Type: "t", At: time.Now()}, func(err error) {
			results[i] = err
			wg.Done()
		})
	}
	wg.Wait()
	failures := 0
	for _, err := range results {
		if err != nil {
			failures++
		}
	}
	if failures != 1 {
		t.Fatalf("failures = %d (%v), want exactly 1", failures, results)
	}
	list, _, _ := s.Events(ctx, "r1", 0)
	if len(list) != 2 {
		t.Fatalf("persisted %d events, want 2", len(list))
	}
}

func TestInterruptRunning(t *testing.T) {
	s, _ := openTemp(t)
	defer s.Close()
	ctx := context.Background()
	s.CreateRun(ctx, newRun("live"))
	done := newRun("done")
	done.Status = StatusDone
	s.CreateRun(ctx, done)
	s.AppendEvent(events.Event{RunID: "live", Seq: 1, Type: events.RunStarted, At: time.Now()}, nil)

	count, err := s.InterruptRunning(ctx, time.Now())
	if err != nil || count != 1 {
		t.Fatalf("count=%d err=%v", count, err)
	}
	run, _ := s.GetRun(ctx, "live")
	if run.Status != StatusFailed {
		t.Fatalf("status = %s", run.Status)
	}
	list, _, _ := s.Events(ctx, "live", 0)
	if len(list) != 2 || list[1].Seq != 2 || list[1].Type != events.RunFailed {
		t.Fatalf("events = %+v", list)
	}
	if other, _ := s.GetRun(ctx, "done"); other.Status != StatusDone {
		t.Fatalf("finished run touched: %s", other.Status)
	}
}
