package research

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lesquoyb/bapsearch/internal/engine"
	"github.com/lesquoyb/bapsearch/internal/fetch"
	"github.com/lesquoyb/bapsearch/internal/llm"
	"github.com/lesquoyb/bapsearch/internal/passages"
	"github.com/lesquoyb/bapsearch/internal/runs"
)

// planner answers the planning and rewriting prompts from fixed replies.
type planner struct {
	mu       sync.Mutex
	plan     string
	rewrites []string
	resolves []string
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
	case ResolvePrompt:
		g.calls = append(g.calls, "resolve:"+req.Messages[1].Content)
		if len(g.resolves) == 0 {
			return llm.Result{}, errors.New("server down")
		}
		reply := g.resolves[0]
		g.resolves = g.resolves[1:]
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
	// slow: a query containing it waits until its search is stopped.
	slow string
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
	if s.slow != "" && strings.Contains(in.Query, s.slow) {
		<-ctx.Done()
		return engine.Found{}, ctx.Err()
	}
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

func TestDependentSubquestionsWaitAndAreRewritten(t *testing.T) {
	gen := &planner{
		// The third needs the first two (3 itself, 9 and the duplicate's
		// own number are not earlier sub-questions: dropped).
		plan: `{"subquestions":[
			{"question":"Qui a écrit X ?","query":"good author","after":[]},
			{"question":"Qui est le père de l'auteur de X ?","query":"bad father of the author","after":[1]},
			{"question":"Qui a écrit X ?","query":"dup","after":[]},
			{"question":"Quel était le métier du père de l'auteur de X ?","query":"bad job","after":[2,3,9,4]}]}`,
		resolves: []string{
			`{"subquestions":[{"id":2,"known":"Zola","question":"Qui est le père de Zola ?","query":"good father zola"}]}`,
			`{"subquestions":[{"id":3,"known":"François Zola","question":"Quel était le métier de François Zola ?","query":"good job francois"}]}`,
		},
	}
	s := &searcher{}
	a := &answerer{}
	rec := &recorder{}
	if err := New(gen, s, a, nil, nil, Config{Rounds: 1}).Run(context.Background(), rec, Input{Query: "Métier du père de l'auteur de X ?"}); err != nil {
		t.Fatal(err)
	}
	plan := rec.last(EventPlan).(Plan)
	if len(plan.Subquestions) != 3 || plan.Subquestions[0].State != StatePending ||
		plan.Subquestions[1].State != StateWaiting || !slices.Equal(plan.Subquestions[1].After, []int{1}) ||
		!slices.Equal(plan.Subquestions[2].After, []int{1, 2}) {
		t.Fatalf("plan = %+v", plan.Subquestions)
	}
	var queries []string
	for _, in := range s.searched {
		queries = append(queries, in.Query+"|"+in.Need)
	}
	want := []string{"good author|Qui a écrit X ?", "good father zola|Qui est le père de Zola ?", "good job francois|Quel était le métier de François Zola ?"}
	if !slices.Equal(queries, want) {
		t.Fatalf("searched (query|need):\n got %q\nwant %q", queries, want)
	}
	if len(gen.calls) != 3 || !strings.Contains(gen.calls[1], `"passage": "Qui a écrit X ?"`) ||
		!strings.Contains(gen.calls[2], `"passage": "Qui est le père de Zola ?"`) || !strings.Contains(gen.calls[2], `"id": 3`) {
		t.Fatalf("generator calls = %q", gen.calls)
	}
	resolved := rec.data[EventResolved]
	if len(resolved) != 2 {
		t.Fatalf("%d resolutions", len(resolved))
	}
	second := resolved[1].(Resolution)
	if second.ID != 3 || second.Planned != "Quel était le métier du père de l'auteur de X ?" || second.Question != "Quel était le métier de François Zola ?" ||
		len(second.Read) != 2 || second.Known != "François Zola" || second.Read[0].Sub != 1 || second.Read[1].URL != "https://good-father-zola" || second.Error != "" {
		t.Fatalf("resolution = %+v", second)
	}
	done := rec.last(EventDone).(Done)
	if done.Rounds != 3 || done.Answered != 3 || done.Stopped != StopCovered || done.Kept != 3 {
		t.Fatalf("done = %+v: one round per link of the chain, each answered", done)
	}
	if !strings.Contains(a.question, "- Quel était le métier de François Zola ?") || a.found.Keep != 3 {
		t.Fatalf("synthesis: question %q, keep %d", a.question, a.found.Keep)
	}
	last := rec.last(EventSubquestion).(Subquestion)
	if last.ID != 3 || last.Planned == "" || last.State != StateAnswered {
		t.Fatalf("last update = %+v", last)
	}
}

func TestDependentSubquestionSearchedAsPlanned(t *testing.T) {
	// What it needs finds nothing: no rewrite is asked, it is searched as
	// the plan wrote it.
	gen := &planner{plan: `{"subquestions":[{"question":"A ?","query":"none a","after":[]},{"question":"B de A ?","query":"good b","after":[1]}]}`}
	s := &searcher{}
	rec := &recorder{}
	New(gen, s, &answerer{}, nil, nil, Config{Rounds: 1}).Run(context.Background(), rec, Input{Query: "B de A ?"})
	if len(gen.calls) != 1 || len(s.searched) != 2 || s.searched[1].Query != "good b" {
		t.Fatalf("calls %q, searched %+v", gen.calls, s.searched)
	}
	r := rec.last(EventResolved).(Resolution)
	if r.ID != 2 || r.Error == "" || r.Question != "B de A ?" || len(r.Read) != 0 {
		t.Fatalf("resolution = %+v", r)
	}
	if done := rec.last(EventDone).(Done); done.Stopped != StopRounds || done.Answered != 1 || done.Unanswered != 1 {
		t.Fatalf("done = %+v", done)
	}

	// The generator fails: searched as planned too, the error said.
	gen = &planner{plan: `{"subquestions":[{"question":"A ?","query":"good a","after":[]},{"question":"B de A ?","query":"good b","after":[1]}]}`}
	s = &searcher{}
	rec = &recorder{}
	New(gen, s, &answerer{}, nil, nil, Config{Rounds: 1}).Run(context.Background(), rec, Input{Query: "B de A ?"})
	if r := rec.last(EventResolved).(Resolution); !strings.Contains(r.Error, "server down") || len(s.searched) != 2 || s.searched[1].Query != "good b" {
		t.Fatalf("resolution = %+v, searched %+v", r, s.searched)
	}
}

func TestWaitingSubquestionOutOfTime(t *testing.T) {
	gen := &planner{plan: `{"subquestions":[{"question":"A ?","query":"good a","after":[]},{"question":"B de A ?","query":"good b","after":[1]}]}`}
	s := &searcher{delay: time.Second}
	rec := &recorder{}
	a := &answerer{}
	New(gen, s, a, nil, nil, Config{Rounds: 3, Deadline: 50 * time.Millisecond}).Run(context.Background(), rec, Input{Query: "B de A ?"})
	done := rec.last(EventDone).(Done)
	if done.Stopped != StopTime || len(s.searched) != 1 || rec.data[EventResolved] != nil {
		t.Fatalf("done = %+v, searched %d: out of time, the waiting one is not searched", done, len(s.searched))
	}
}

func TestConcludeWithWhatWasFound(t *testing.T) {
	// One sub-question answers at once, the other would search forever:
	// the user asks to conclude, and the synthesis uses what was found.
	gen := &planner{plan: `{"subquestions":[{"question":"A ?","query":"good a","after":[]},{"question":"B ?","query":"slow b","after":[]}]}`}
	s := &searcher{slow: "slow"}
	a := &answerer{}
	rec := &recorder{}
	ctx, conclude := runs.WithGathering(context.Background())
	time.AfterFunc(100*time.Millisecond, conclude)
	if err := New(gen, s, a, nil, nil, Config{Parallel: 2}).Run(ctx, rec, Input{Query: "A et B ?"}); err != nil {
		t.Fatal(err)
	}
	done := rec.last(EventDone).(Done)
	if done.Stopped != StopAsked || done.Answered != 1 || done.Unanswered != 1 {
		t.Fatalf("done = %+v", done)
	}
	if len(a.found.Passages) != 1 || a.found.Passages[0].URL != "https://good-a" {
		t.Fatalf("the synthesis gets what was found: %+v", a.found.Passages)
	}
}

func TestNoBoundByDefault(t *testing.T) {
	// Without rounds, a sub-question is searched again for as long as the
	// generator finds new queries.
	gen := &planner{plan: `{"subquestions":[{"question":"Q ?","query":"bad 1","after":[]}]}`}
	for i := 2; i <= 6; i++ {
		gen.rewrites = append(gen.rewrites, fmt.Sprintf(`{"queries":[{"id":1,"query":"bad %d"}]}`, i))
	}
	s := &searcher{}
	rec := &recorder{}
	New(gen, s, &answerer{}, nil, nil, Config{}).Run(context.Background(), rec, Input{Query: "Q ?"})
	if done := rec.last(EventDone).(Done); done.Stopped != StopNoQuery || done.Rounds != 6 || len(s.searched) != 6 {
		t.Fatalf("done = %+v, searched %d", done, len(s.searched))
	}
}
