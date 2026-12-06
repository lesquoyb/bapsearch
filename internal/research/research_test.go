package research

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lesquoyb/bapsearch/internal/engine"
	"github.com/lesquoyb/bapsearch/internal/fetch"
	"github.com/lesquoyb/bapsearch/internal/llm"
	"github.com/lesquoyb/bapsearch/internal/passages"
)

// planner answers the planning and rewriting prompts from fixed replies.
type planner struct {
	mu       sync.Mutex
	plan     string
	rewrites []string
	calls    []string
}

func (g *planner) Stream(_ context.Context, req llm.ChatRequest, _ func(llm.Delta)) (llm.Result, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	system := req.Messages[0].Content
	switch system {
	case PlanPrompt:
		g.calls = append(g.calls, "plan")
		if g.plan == "" {
			return llm.Result{}, errors.New("server down")
		}
		return llm.Result{Content: g.plan}, nil
	case RewritePrompt:
		g.calls = append(g.calls, "rewrite:"+req.Messages[1].Content)
		if len(g.rewrites) == 0 {
			return llm.Result{Content: `{"queries":[]}`}, nil
		}
		reply := g.rewrites[0]
		g.rewrites = g.rewrites[1:]
		return llm.Result{Content: reply}, nil
	}
	return llm.Result{}, errors.New("unexpected prompt")
}
func (g *planner) Info(context.Context) (llm.ModelInfo, error) { return llm.ModelInfo{}, nil }
func (g *planner) CountTokens(context.Context, []llm.Message) (llm.TokenCount, error) {
	return llm.TokenCount{}, nil
}

// searcher returns, per query, passages judged as told: a query containing
// "good" finds a relevant passage, "bad" an irrelevant one, "raw" an
// unjudged one, "none" nothing.
type searcher struct {
	mu       sync.Mutex
	searched []engine.SearchInput
	running  int
	most     int
	delay    time.Duration
}

func (s *searcher) Search(ctx context.Context, run engine.Emitter, in engine.SearchInput, _ *fetch.Session) (engine.Found, error) {
	s.mu.Lock()
	s.searched = append(s.searched, in)
	s.running++
	s.most = max(s.most, s.running)
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.running--
		s.mu.Unlock()
	}()
	if s.delay > 0 {
		select {
		case <-time.After(s.delay):
		case <-ctx.Done():
			return engine.Found{}, ctx.Err()
		}
	}
	run.Emit(engine.EventResultsDone, engine.ResultsDone{})
	yes, no := true, false
	p := engine.RankedPassage{Passage: passages.Passage{URL: "https://" + strings.ReplaceAll(in.Query, " ", "-"), Index: 0, Body: in.Need}, Score: 1, By: "rerank"}
	switch {
	case strings.Contains(in.Query, "good"):
		p.Relevant = &yes
	case strings.Contains(in.Query, "bad"):
		p.Relevant = &no
		p.Score = -2
	case strings.Contains(in.Query, "raw"):
		p.By = "bm25"
	default:
		return engine.Found{}, nil
	}
	return engine.Found{Passages: []engine.RankedPassage{p}}, nil
}

type answerer struct {
	question string
	found    engine.Found
}

func (a *answerer) Answer(_ context.Context, run engine.Emitter, question string, found engine.Found) error {
	a.question, a.found = question, found
	return run.Emit("answer.done", map[string]string{"text": "ok"})
}

type recorder struct {
	mu     sync.Mutex
	events []string
	data   map[string][]any
}

func (r *recorder) Emit(eventType string, data any) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, eventType)
	if r.data == nil {
		r.data = map[string][]any{}
	}
	r.data[eventType] = append(r.data[eventType], data)
	return nil
}

func (r *recorder) last(eventType string) any {
	r.mu.Lock()
	defer r.mu.Unlock()
	list := r.data[eventType]
	if len(list) == 0 {
		return nil
	}
	return list[len(list)-1]
}

func TestResearchSearchesAgainWhatIsNotAnswered(t *testing.T) {
	gen := &planner{
		plan:     `{"subquestions":[{"question":"Q1 ?","query":"good one"},{"question":"Q2 ?","query":"bad two"},{"question":"Q2 ?","query":"duplicate"}]}`,
		rewrites: []string{`{"queries":[{"id":2,"query":"good two"}]}`},
	}
	s := &searcher{}
	a := &answerer{}
	rec := &recorder{}
	r := New(gen, s, a, nil, nil, Config{Rounds: 3})
	if err := r.Run(context.Background(), rec, Input{Query: "Q1 et Q2 ?"}); err != nil {
		t.Fatal(err)
	}
	plan := rec.last(EventPlan).(Plan)
	if plan.By != "generator" || len(plan.Subquestions) != 2 {
		t.Fatalf("plan = %+v (the duplicate sub-question is dropped)", plan)
	}
	if len(s.searched) != 3 || s.searched[2].Query != "good two" || s.searched[2].Need != "Q2 ?" {
		t.Fatalf("searched = %+v", s.searched)
	}
	if len(gen.calls) != 2 || !strings.Contains(gen.calls[1], `"tried": [`) || !strings.Contains(gen.calls[1], "bad two") || strings.Contains(gen.calls[1], "good one") {
		t.Fatalf("the rewrite gets only the unanswered sub-question with the queries tried: %q", gen.calls)
	}
	done := rec.last(EventDone).(Done)
	if done.Rounds != 2 || done.Stopped != StopCovered || done.Answered != 2 || done.Unanswered != 0 {
		t.Fatalf("done = %+v", done)
	}
	if !strings.Contains(a.question, "Points to cover:\n- Q1 ?\n- Q2 ?") {
		t.Fatalf("synthesis question = %q", a.question)
	}
	// Relevant passages of each sub-question first, interleaved.
	if len(a.found.Passages) != 3 || a.found.Passages[0].Body != "Q1 ?" || a.found.Passages[1].URL != "https://good-two" || a.found.Passages[2].URL != "https://bad-two" {
		t.Fatalf("merged passages = %+v", a.found.Passages)
	}
	// Sub-searches publish under the sub. prefix.
	sub := 0
	for _, e := range rec.events {
		if e == SubPrefix+engine.EventResultsDone {
			sub++
		}
		if e == engine.EventResultsDone {
			t.Fatal("a sub-search event was published unprefixed")
		}
	}
	if sub != 3 {
		t.Fatalf("%d sub events, want 3", sub)
	}
	if last := rec.events[len(rec.events)-1]; last != "answer.done" {
		t.Fatalf("the synthesis comes last, got %q", last)
	}
}

func TestResearchStops(t *testing.T) {
	t.Run("rounds", func(t *testing.T) {
		gen := &planner{plan: `{"subquestions":[{"question":"Q ?","query":"bad 1"}]}`,
			rewrites: []string{`{"queries":[{"id":1,"query":"bad 2"}]}`, `{"queries":[{"id":1,"query":"bad 3"}]}`}}
		rec := &recorder{}
		s := &searcher{}
		New(gen, s, &answerer{}, nil, nil, Config{Rounds: 2}).Run(context.Background(), rec, Input{Query: "Q ?"})
		if done := rec.last(EventDone).(Done); done.Stopped != StopRounds || done.Rounds != 2 || len(s.searched) != 2 || done.Unanswered != 1 {
			t.Fatalf("done = %+v, searched %d", done, len(s.searched))
		}
	})
	t.Run("no new query", func(t *testing.T) {
		gen := &planner{plan: `{"subquestions":[{"question":"Q ?","query":"bad 1"}]}`,
			rewrites: []string{`{"queries":[{"id":1,"query":"BAD 1"}]}`}}
		rec := &recorder{}
		New(gen, &searcher{}, &answerer{}, nil, nil, Config{Rounds: 5}).Run(context.Background(), rec, Input{Query: "Q ?"})
		if done := rec.last(EventDone).(Done); done.Stopped != StopNoQuery || done.Rounds != 1 {
			t.Fatalf("done = %+v", done)
		}
	})
	t.Run("unjudged passages are not searched again", func(t *testing.T) {
		gen := &planner{plan: `{"subquestions":[{"question":"Q ?","query":"raw"}]}`}
		rec := &recorder{}
		New(gen, &searcher{}, &answerer{}, nil, nil, Config{Rounds: 5}).Run(context.Background(), rec, Input{Query: "Q ?"})
		if done := rec.last(EventDone).(Done); done.Stopped != StopCovered || done.Partly != 1 {
			t.Fatalf("done = %+v", done)
		}
	})
	t.Run("deadline", func(t *testing.T) {
		gen := &planner{plan: `{"subquestions":[{"question":"Q ?","query":"bad 1"}]}`,
			rewrites: []string{`{"queries":[{"id":1,"query":"bad 2"}]}`}}
		rec := &recorder{}
		a := &answerer{}
		start := time.Now()
		New(gen, &searcher{delay: time.Second}, a, nil, nil, Config{Rounds: 5, Deadline: 50 * time.Millisecond}).Run(context.Background(), rec, Input{Query: "Q ?"})
		if done := rec.last(EventDone).(Done); done.Stopped != StopTime {
			t.Fatalf("done = %+v", done)
		}
		if time.Since(start) > 900*time.Millisecond {
			t.Fatal("the deadline did not stop the search")
		}
		if a.question != "Q ?" {
			t.Fatal("the synthesis runs after the deadline, with what was found")
		}
	})
}

func TestPlanFallsBackToTheQuestion(t *testing.T) {
	for name, gen := range map[string]*planner{"error": {}, "not JSON": {plan: "Q1, Q2"}, "empty": {plan: `{"subquestions":[{"question":" ","query":""}]}`}} {
		rec := &recorder{}
		s := &searcher{}
		New(gen, s, &answerer{}, nil, nil, Config{Rounds: 1}).Run(context.Background(), rec, Input{Query: "la question good"})
		plan := rec.last(EventPlan).(Plan)
		if plan.By != "question" || plan.Reason == "" || len(plan.Subquestions) != 1 || s.searched[0].Query != "la question good" {
			t.Fatalf("%s: plan = %+v", name, plan)
		}
	}
}

func TestParallelSearches(t *testing.T) {
	gen := &planner{plan: `{"subquestions":[{"question":"A","query":"good a"},{"question":"B","query":"good b"},{"question":"C","query":"good c"}]}`}
	for _, c := range []struct {
		config, measured, want int
	}{{0, 0, 1}, {0, 2, 2}, {3, 1, 3}} {
		s := &searcher{delay: 30 * time.Millisecond}
		measured := c.measured
		New(gen, s, &answerer{}, nil, func() int { return measured }, Config{Rounds: 1, Parallel: c.config}).
			Run(context.Background(), &recorder{}, Input{Query: "A B C"})
		if s.most != c.want {
			t.Fatalf("config %d, measured %d: %d searches at once, want %d", c.config, c.measured, s.most, c.want)
		}
	}
}

func TestSubquestionUpdatesShareNothing(t *testing.T) {
	gen := &planner{plan: `{"subquestions":[{"question":"Q ?","query":"bad 1"}]}`,
		rewrites: []string{`{"queries":[{"id":1,"query":"good 2"}]}`}}
	rec := &recorder{}
	New(gen, &searcher{}, &answerer{}, nil, nil, Config{Rounds: 3}).Run(context.Background(), rec, Input{Query: "Q ?"})
	var states []string
	for _, d := range rec.data[EventSubquestion] {
		s := d.(Subquestion)
		raw, _ := json.Marshal(s.Queries)
		states = append(states, s.State+string(raw))
	}
	want := `searching["bad 1"] unanswered["bad 1"] pending["bad 1","good 2"] searching["bad 1","good 2"] answered["bad 1","good 2"]`
	if got := strings.Join(states, " "); got != want {
		t.Fatalf("updates:\n got %s\nwant %s", got, want)
	}
}
