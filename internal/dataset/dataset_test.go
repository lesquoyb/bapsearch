package dataset

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/lesquoyb/bapsearch/internal/agent"
	"github.com/lesquoyb/bapsearch/internal/engine"
	"github.com/lesquoyb/bapsearch/internal/events"
	"github.com/lesquoyb/bapsearch/internal/passages"
	"github.com/lesquoyb/bapsearch/internal/research"
	"github.com/lesquoyb/bapsearch/internal/store"
)

func event(t *testing.T, eventType string, data any) events.Event {
	t.Helper()
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	return events.Event{Type: eventType, Data: raw}
}

type journal struct {
	runs     []store.Run
	events   map[string][]events.Event
	feedback map[string][]store.Feedback
}

func (j journal) AllRuns(context.Context) ([]store.Run, error) { return j.runs, nil }
func (j journal) Events(_ context.Context, id string, _ int64) ([]events.Event, bool, error) {
	return j.events[id], true, nil
}
func (j journal) RunFeedback(_ context.Context, id string) ([]store.Feedback, error) {
	return j.feedback[id], nil
}

func TestSearchRunRecords(t *testing.T) {
	yes, no := true, false
	two := 1
	run := store.Run{ID: "r1", Kind: "search", User: "alice", Input: json.RawMessage(`{"query":"tour eiffel hauteur","answer":true}`), CreatedAt: time.Now()}
	list := []events.Event{
		event(t, engine.EventPassagesReady, engine.PassagesReady{URL: "https://a", Passages: []passages.Passage{
			{URL: "https://a", Index: 0, Title: "A", Body: "330 m", Tokens: 3}, {URL: "https://a", Index: 1, Title: "A", Body: "menu", Tokens: 1}}}),
		event(t, engine.EventPassagesReady, engine.PassagesReady{URL: "https://b", Passages: []passages.Passage{{URL: "https://b", Index: 0, Title: "B", Body: "1889"}}}),
		event(t, engine.EventPassagesScored, engine.PassagesScored{Ranker: "rerank", Scores: []engine.PassageRef{{URL: "https://a", Index: 0, Score: 4.2, Relevant: &yes}}}),
		event(t, engine.EventPassagesScored, engine.PassagesScored{Ranker: "rerank", Scores: []engine.PassageRef{{URL: "https://a", Index: 1, Score: -3, Relevant: &no}}}),
		event(t, engine.EventPassagesRanked, engine.PassagesRanked{Final: true, Ranking: []engine.PassageRef{
			{URL: "https://a", Index: 0, By: "rerank"}, {URL: "https://b", Index: 0, By: "bm25"}, {URL: "https://a", Index: 1, By: "rerank"}}}),
		event(t, agent.EventBudget, agent.Budget{Sources: []agent.Source{{N: 1, URL: "https://a", Index: 0}, {N: 2, URL: "https://b", Index: 0}}}),
		event(t, agent.EventAnswerDone, agent.AnswerDone{Text: "330 m [1].", Cited: []int{1}}),
		event(t, agent.EventCoverageChecked, agent.CoverageChecked{Answered: "yes"}),
	}
	feedback := []store.Feedback{
		{Target: store.FeedbackAnswer, Value: 1},
		{Target: store.FeedbackPassage, URL: "https://a", Index: &two, Value: 1},
		{Target: store.FeedbackPassage, URL: "https://a", Index: &two, Value: -1}, // changed their mind
		{Target: store.FeedbackSource, URL: "https://b", Value: -1},
		{Target: store.FeedbackOpen, URL: "https://a"},
	}
	records := Records(run, list, feedback)
	if len(records) != 3 {
		t.Fatalf("%d records", len(records))
	}
	a0, a1, b0 := records[0], records[1], records[2]
	if a0.Need != "tour eiffel hauteur" || a0.Question != a0.Need || a0.User != "alice" || a0.Text != "330 m" || a0.Tokens != 3 {
		t.Fatalf("a0 = %+v", a0)
	}
	if a0.Rank != 1 || a0.RankedBy != "rerank" || a0.Scores["rerank"] != 4.2 || a0.Relevant == nil || !*a0.Relevant {
		t.Fatalf("a0 ranking = %+v", a0)
	}
	if a0.Source != 1 || !a0.Cited || !a0.Opened || a0.AnswerFeedback != 1 || a0.Coverage != "yes" || a0.Label != nil {
		t.Fatalf("a0 signals = %+v", a0)
	}
	if a1.Rank != 3 || a1.Source != 0 || a1.Feedback != -1 || a1.Label == nil || *a1.Label != 0 {
		t.Fatalf("a1 = %+v (the last feedback wins)", a1)
	}
	if b0.Source != 2 || b0.Cited || b0.PageFeedback != -1 || b0.Opened || b0.Scores != nil {
		t.Fatalf("b0 = %+v", b0)
	}
}

func TestResearchRunRecordsUseTheSubQuestion(t *testing.T) {
	run := store.Run{ID: "r2", Kind: "research", Input: json.RawMessage(`{"query":"Q1 et Q2"}`)}
	sub := func(id int, eventType string, data any) events.Event {
		return event(t, research.SubPrefix+eventType, research.SubEvent{Sub: id, Data: data})
	}
	list := []events.Event{
		event(t, research.EventPlan, research.Plan{Subquestions: []research.Subquestion{{ID: 1, Question: "Q1 ?"}, {ID: 2, Question: "Q2 ?"}}}),
		sub(1, engine.EventPassagesReady, engine.PassagesReady{URL: "https://a", Passages: []passages.Passage{{URL: "https://a", Index: 0}}}),
		sub(2, engine.EventPassagesReady, engine.PassagesReady{URL: "https://a", Passages: []passages.Passage{{URL: "https://a", Index: 0}}}),
		sub(2, engine.EventPassagesScored, engine.PassagesScored{Ranker: "rerank", Scores: []engine.PassageRef{{URL: "https://a", Index: 0, Score: 2}}}),
		event(t, agent.EventBudget, agent.Budget{Sources: []agent.Source{{N: 1, URL: "https://a", Index: 0}}}),
		event(t, agent.EventAnswerDone, agent.AnswerDone{Cited: []int{1}}),
	}
	records := Records(run, list, nil)
	if len(records) != 2 || records[0].Need != "Q1 ?" || records[1].Need != "Q2 ?" || records[0].Question != "Q1 et Q2" {
		t.Fatalf("records = %+v", records)
	}
	if records[0].Scores != nil || records[1].Scores["rerank"] != 2 {
		t.Fatal("a score belongs to the sub-question it was given for")
	}
	if !records[0].Cited || !records[1].Cited {
		t.Fatal("a passage given to the synthesis is marked for every sub-question that read it")
	}
}

func TestExportLabeled(t *testing.T) {
	idx := 0
	j := journal{
		runs: []store.Run{{ID: "r1", Kind: "search", Input: json.RawMessage(`{"query":"q"}`)}, {ID: "empty", Kind: "search"}},
		events: map[string][]events.Event{"r1": {event(t, engine.EventPassagesReady, engine.PassagesReady{URL: "https://a",
			Passages: []passages.Passage{{URL: "https://a", Index: 0}, {URL: "https://a", Index: 1}}})}},
		feedback: map[string][]store.Feedback{"r1": {{Target: store.FeedbackPassage, URL: "https://a", Index: &idx, Value: 1}}},
	}
	var all, labeled bytes.Buffer
	stats, err := Export(context.Background(), j, &all, Options{})
	if err != nil || stats.Runs != 1 || stats.Records != 2 || stats.Labeled != 1 || stats.Positive != 1 {
		t.Fatalf("stats = %+v, %v", stats, err)
	}
	if lines := strings.Count(all.String(), "\n"); lines != 2 || !strings.Contains(all.String(), `"label":null`) {
		t.Fatalf("export:\n%s", all.String())
	}
	stats, _ = Export(context.Background(), j, &labeled, Options{Labeled: true})
	if stats.Records != 1 || !strings.Contains(labeled.String(), `"label":1`) {
		t.Fatalf("labeled export:\n%s", labeled.String())
	}
}
