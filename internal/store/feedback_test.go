package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestFeedback(t *testing.T) {
	st, _ := openTemp(t)
	defer st.Close()
	ctx := context.Background()
	if err := st.CreateRun(ctx, newRun("r1")); err != nil {
		t.Fatal(err)
	}
	two := 2
	now := time.Now().Truncate(time.Millisecond)
	for _, f := range []Feedback{
		{RunID: "r1", At: now, Target: FeedbackAnswer, Value: 1},
		{RunID: "r1", At: now, Target: FeedbackPassage, URL: "https://a", Index: &two, Value: -1, Note: "hors sujet"},
	} {
		if err := st.AddFeedback(ctx, f); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.AddFeedback(ctx, Feedback{RunID: "nope", At: now, Target: FeedbackAnswer, Value: 1}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("feedback on an unknown run: %v", err)
	}
	list, err := st.RunFeedback(ctx, "r1")
	if err != nil || len(list) != 2 {
		t.Fatalf("list = %+v, %v", list, err)
	}
	if p := list[1]; p.Index == nil || *p.Index != 2 || p.Note != "hors sujet" || p.Value != -1 || !p.At.Equal(now) || list[0].Index != nil {
		t.Fatalf("passage feedback = %+v", list)
	}
}

func TestListRuns(t *testing.T) {
	st, _ := openTemp(t)
	defer st.Close()
	ctx := context.Background()
	base := time.Now().Add(-time.Hour).Truncate(time.Millisecond)
	// b and c share their creation time: a page boundary between them
	// must lose neither.
	for i, id := range []string{"a", "b", "c"} {
		run := newRun(id)
		run.CreatedAt = base.Add(time.Duration(min(i, 1)) * time.Minute)
		if err := st.CreateRun(ctx, run); err != nil {
			t.Fatal(err)
		}
	}
	page, more, err := st.ListRuns(ctx, "", "", 2)
	if err != nil || !more || len(page) != 2 || page[0].ID != "c" || page[1].ID != "b" {
		t.Fatalf("first page = %+v, more %v, %v", page, more, err)
	}
	page, more, err = st.ListRuns(ctx, "", page[1].ID, 2)
	if err != nil || more || len(page) != 1 || page[0].ID != "a" {
		t.Fatalf("second page = %+v, more %v, %v", page, more, err)
	}
	page, _, err = st.ListRuns(ctx, "", "c", 1)
	if err != nil || len(page) != 1 || page[0].ID != "b" {
		t.Fatalf("after c = %+v, %v (same creation time)", page, err)
	}
}

func TestListRunsIsPerUser(t *testing.T) {
	st, _ := openTemp(t)
	defer st.Close()
	ctx := context.Background()
	for _, user := range []string{"", "alice", "bob"} {
		run := newRun("run-" + user)
		run.User = user
		if err := st.CreateRun(ctx, run); err != nil {
			t.Fatal(err)
		}
	}
	for _, user := range []string{"", "alice", "bob"} {
		page, _, err := st.ListRuns(ctx, user, "", 10)
		if err != nil || len(page) != 1 || page[0].ID != "run-"+user || page[0].User != user {
			t.Fatalf("%q sees %+v, %v", user, page, err)
		}
	}
	if run, err := st.GetRun(ctx, "run-alice"); err != nil || run.User != "alice" {
		t.Fatalf("GetRun = %+v, %v", run, err)
	}
}
