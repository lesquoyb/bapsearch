package agent

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lesquoyb/bapsearch/internal/engine"
	"github.com/lesquoyb/bapsearch/internal/llm"
	"github.com/lesquoyb/bapsearch/internal/passages"
)

// words counts tokens as words: the fake generator's tokenizer.
func words(text string) int { return len(strings.Fields(text)) }

type wordCounter struct{}

func (wordCounter) CountTokens(_ context.Context, text string) (llm.TokenCount, error) {
	return llm.TokenCount{Tokens: words(text), Exact: true}, nil
}

// fakeGen answers with scripted deltas; a request with a JSON schema (the
// coverage check) gets coverage instead.
type fakeGen struct {
	context  int
	deltas   []string
	coverage string

	mu       sync.Mutex
	requests []llm.ChatRequest
}

func (g *fakeGen) Info(context.Context) (llm.ModelInfo, error) {
	return llm.ModelInfo{Model: "fake", ContextTokens: g.context}, nil
}

func (g *fakeGen) CountTokens(_ context.Context, messages []llm.Message) (llm.TokenCount, error) {
	n := 0
	for _, m := range messages {
		n += words(m.Content) + 2 // per-message overhead
	}
	return llm.TokenCount{Tokens: n, Exact: true}, nil
}

func (g *fakeGen) Stream(_ context.Context, req llm.ChatRequest, onDelta func(llm.Delta)) (llm.Result, error) {
	g.mu.Lock()
	g.requests = append(g.requests, req)
	g.mu.Unlock()
	if len(req.JSONSchema) > 0 {
		return llm.Result{Content: g.coverage}, nil
	}
	var all strings.Builder
	for _, d := range g.deltas {
		if onDelta != nil {
			onDelta(llm.Delta{Content: d})
		}
		all.WriteString(d)
	}
	return llm.Result{Content: all.String(), FinishReason: "stop", Usage: &llm.Usage{PromptTokens: 10, CompletionTokens: 5}}, nil
}

type event struct {
	Type string
	Data any
}

type recorder struct {
	mu     sync.Mutex
	events []event
}

func (r *recorder) Emit(t string, data any) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, event{t, data})
	return nil
}

func (r *recorder) of(t string) []any {
	var out []any
	for _, e := range r.events {
		if e.Type == t {
			out = append(out, e.Data)
		}
	}
	return out
}

func yes() *bool { v := true; return &v }
func no() *bool  { v := false; return &v }

func passage(url string, index int, body string, relevant *bool) engine.RankedPassage {
	by := "bm25"
	if relevant != nil {
		by = "rerank"
	}
	return engine.RankedPassage{Passage: passages.Passage{URL: url, Index: index, Title: "Titre", Body: body}, Score: 1, By: by, Relevant: relevant}
}

func TestPrepareKeepsRelevantPassages(t *testing.T) {
	gen := &fakeGen{context: 4000}
	a := New(gen, wordCounter{}, Config{Passages: PassagesRelevant, Sources: 8})
	ranked := []engine.RankedPassage{
		passage("https://a", 0, "la tour mesure 330 mètres", yes()),
		passage("https://b", 1, "hors sujet", no()),
		passage("https://c", 2, "construite en 1889", yes()),
		passage("https://d", 0, "pas encore jugé", nil),
	}
	budget, prompt, err := a.Prepare(context.Background(), "hauteur de la tour Eiffel ?", engine.Found{Passages: ranked})
	if err != nil {
		t.Fatal(err)
	}
	if budget.Mode != PassagesRelevant || len(budget.Sources) != 2 || budget.Irrelevant != 1 || budget.Unjudged != 1 || budget.NoRoom != 0 {
		t.Fatalf("budget = %+v", budget)
	}
	if budget.Sources[0].N != 1 || budget.Sources[0].URL != "https://a" || budget.Sources[1].N != 2 || budget.Sources[1].URL != "https://c" {
		t.Fatalf("sources = %+v", budget.Sources)
	}
	user := prompt.Messages[len(prompt.Messages)-1].Content
	if len(prompt.Messages) != 2+len(Examples) || prompt.Messages[0].Content != SystemPrompt {
		t.Fatalf("instructions, examples, then the question: %+v", prompt.Messages)
	}
	if !strings.Contains(user, "[1] Titre\nhttps://a\nla tour mesure 330 mètres") || !strings.Contains(user, "[2] Titre\nhttps://c") || strings.Contains(user, "hors sujet") {
		t.Fatalf("prompt = %q", user)
	}
	if !strings.HasSuffix(user, "Question: hauteur de la tour Eiffel ?") {
		t.Fatalf("the question comes last: %q", user)
	}
	if budget.ReserveTokens != 500 || prompt.MaxTokens != 4000-budget.PromptTokens {
		t.Fatalf("reserve %d, max tokens %d, prompt %d", budget.ReserveTokens, prompt.MaxTokens, budget.PromptTokens)
	}

	a.cfg.Passages = PassagesUnrejected
	budget, _, err = a.Prepare(context.Background(), "q", engine.Found{Passages: ranked})
	if err != nil || len(budget.Sources) != 3 || budget.Irrelevant != 1 || budget.Unjudged != 0 {
		t.Fatalf("unrejected: %+v, %v", budget, err)
	}
	a.cfg.Passages = PassagesAll
	budget, _, err = a.Prepare(context.Background(), "q", engine.Found{Passages: ranked})
	if err != nil || len(budget.Sources) != 4 || budget.Irrelevant != 0 {
		t.Fatalf("all: %+v, %v", budget, err)
	}
}

func TestPrepareWithoutDecisionsGivesEverything(t *testing.T) {
	a := New(&fakeGen{context: 4000}, wordCounter{}, Config{Passages: PassagesRelevant, Sources: 8})
	budget, _, err := a.Prepare(context.Background(), "q", engine.Found{Passages: []engine.RankedPassage{passage("https://a", 0, "un", nil), passage("https://b", 0, "deux", nil)}})
	if err != nil {
		t.Fatal(err)
	}
	if budget.Mode != PassagesAll || budget.ModeReason == "" || len(budget.Sources) != 2 {
		t.Fatalf("budget = %+v", budget)
	}
}

func TestPrepareStopsAtTheContext(t *testing.T) {
	body := strings.Repeat("mot ", 100)
	var ranked []engine.RankedPassage
	for i := range 10 {
		ranked = append(ranked, passage("https://p", i, body, yes()))
	}
	gen := &fakeGen{context: 800}
	a := New(gen, wordCounter{}, Config{Passages: PassagesRelevant, Sources: 4})
	budget, prompt, err := a.Prepare(context.Background(), "q", engine.Found{Passages: ranked})
	if err != nil {
		t.Fatal(err)
	}
	// 800 tokens, 200 kept for the answer: about five 100-word passages fit
	// with the instructions.
	if len(budget.Sources) == 0 || len(budget.Sources)+budget.NoRoom != 10 || budget.NoRoom == 0 {
		t.Fatalf("budget = %+v", budget)
	}
	count, _ := gen.CountTokens(context.Background(), prompt.Messages)
	if count.Tokens != budget.PromptTokens || count.Tokens > 800-200 || prompt.MaxTokens != 800-count.Tokens {
		t.Fatalf("prompt %d tokens (budget says %d), max tokens %d", count.Tokens, budget.PromptTokens, prompt.MaxTokens)
	}
}

func TestPrepareTooSmallSaysWhy(t *testing.T) {
	a := New(&fakeGen{context: 60}, wordCounter{}, Config{Passages: PassagesAll, Sources: 2})
	_, _, err := a.Prepare(context.Background(), "q", engine.Found{Passages: []engine.RankedPassage{passage("https://a", 0, strings.Repeat("mot ", 50), nil)}})
	if err == nil || !strings.Contains(err.Error(), "context") {
		t.Fatalf("err = %v", err)
	}
}

func TestAnswerNoneWhenNothingRelevant(t *testing.T) {
	gen := &fakeGen{context: 4000, deltas: []string{"never"}}
	a := New(gen, wordCounter{}, Config{Passages: PassagesRelevant, Sources: 8, Coverage: CoverageGenerator})
	rec := &recorder{}
	found := engine.Found{Passages: []engine.RankedPassage{passage("https://a", 0, "hors sujet", no()), passage("https://b", 0, "pas jugé", nil)}}
	if err := a.Answer(context.Background(), rec, "q", found); err != nil {
		t.Fatal(err)
	}
	none := rec.of(EventAnswerNone)
	if len(none) != 1 || len(gen.requests) != 0 {
		t.Fatalf("events %+v, requests %d", rec.events, len(gen.requests))
	}
	if p := none[0].(AnswerNone); p.Best == nil || p.Best.URL != "https://a" || p.Judged != 1 {
		t.Fatalf("answer.none = %+v", p)
	}
}

func TestAnswerStreamsAndLinksCitations(t *testing.T) {
	gen := &fakeGen{context: 4000, deltas: []string{"Elle mesure 330 m [", "1]. Construite en 1889 [1, ", "2] — voir aussi [7]."},
		coverage: `{"answered":"yes","missing":""}`}
	a := New(gen, wordCounter{}, Config{Passages: PassagesRelevant, Sources: 8, Coverage: CoverageGenerator})
	rec := &recorder{}
	found := engine.Found{Passages: []engine.RankedPassage{passage("https://a", 0, "330 mètres", yes()), passage("https://b", 0, "1889", yes())}}
	if err := a.Answer(context.Background(), rec, "hauteur ?", found); err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, e := range rec.events {
		order = append(order, e.Type)
	}
	// [1] is complete once "1]" has arrived; [1, 2] and [7] with the last delta.
	want := []string{EventBudget, EventAnswerDelta, EventAnswerDelta, EventAnswerCitation, EventAnswerDelta, EventAnswerCitation,
		EventAnswerCitation, EventAnswerDone, EventCoverageChecked}
	if !reflect.DeepEqual(order, want) {
		t.Fatalf("events = %v\nwant     %v", order, want)
	}
	var citations []Citation
	for _, c := range rec.of(EventAnswerCitation) {
		citations = append(citations, c.(Citation))
	}
	wantCitations := []Citation{{N: 1, URL: "https://a", Valid: true}, {N: 2, URL: "https://b", Valid: true}, {N: 7, Valid: false}}
	if !reflect.DeepEqual(citations, wantCitations) {
		t.Fatalf("citations = %+v", citations)
	}
	done := rec.of(EventAnswerDone)[0].(AnswerDone)
	if !reflect.DeepEqual(done.Cited, []int{1, 2}) || !reflect.DeepEqual(done.Invalid, []int{7}) || done.FinishReason != "stop" {
		t.Fatalf("done = %+v", done)
	}
	coverage := rec.of(EventCoverageChecked)[0].(CoverageChecked)
	if coverage.Answered != "yes" || coverage.By != "generator" {
		t.Fatalf("coverage = %+v", coverage)
	}
	if req := gen.requests[0]; req.MaxTokens <= 0 || len(req.JSONSchema) != 0 {
		t.Fatalf("answer request = %+v", req)
	}
	var schema map[string]any
	if err := json.Unmarshal(gen.requests[1].JSONSchema, &schema); err != nil {
		t.Fatalf("coverage schema: %v", err)
	}
}

func TestCoverageFailureKeepsTheAnswer(t *testing.T) {
	gen := &fakeGen{context: 4000, deltas: []string{"Réponse [1]."}, coverage: "not json"}
	a := New(gen, wordCounter{}, Config{Passages: PassagesAll, Sources: 8, Coverage: CoverageGenerator})
	rec := &recorder{}
	if err := a.Answer(context.Background(), rec, "q", engine.Found{Passages: []engine.RankedPassage{passage("https://a", 0, "texte", nil)}}); err != nil {
		t.Fatal(err)
	}
	if len(rec.of(EventAnswerDone)) != 1 || len(rec.of(EventCoverageFailed)) != 1 || len(rec.of(EventCoverageChecked)) != 0 {
		t.Fatalf("events = %+v", rec.events)
	}
}

func TestEmptyOrEchoedAnswerSkipsCoverage(t *testing.T) {
	const question = "What is the capital of Senegal?"
	for _, reply := range []string{"", " \n ", "what is the capital of Senegal"} {
		gen := &fakeGen{context: 4000, deltas: []string{reply}}
		a := New(gen, wordCounter{}, Config{Passages: PassagesAll, Sources: 8, Coverage: CoverageGenerator})
		rec := &recorder{}
		found := engine.Found{Passages: []engine.RankedPassage{passage("https://a", 0, "Dakar is the capital.", nil)}}
		if err := a.Answer(context.Background(), rec, question, found); err != nil {
			t.Fatal(err)
		}
		none := rec.of(EventAnswerNone)
		if len(none) != 1 || none[0].(AnswerNone).Reason != "the model returned no answer" ||
			len(rec.of(EventAnswerDone)) != 0 || len(gen.requests) != 1 {
			t.Fatalf("reply %q: events %+v, requests %d", reply, rec.events, len(gen.requests))
		}
	}
}

func TestCited(t *testing.T) {
	cases := map[string][]int{
		"a [1] b [2][3]":       {1, 2, 3},
		"a [1, 2] b [2; 4]":    {1, 2, 4},
		"plage [2-4] et [3]":   {2, 3, 4},
		"plage [2–3]":          {2, 3},
		"[12] puis [1]":        {12, 1},
		"pas de [citation] []": nil,
		"incomplet [1, 2":      nil,
		"[5-2]":                {5, 2},
	}
	for text, want := range cases {
		if got := Cited(text); !reflect.DeepEqual(got, want) {
			t.Errorf("Cited(%q) = %v, want %v", text, got, want)
		}
	}
}

func TestPrepareFitsTheReadingTime(t *testing.T) {
	body := strings.Repeat("mot ", 100)
	var ranked []engine.RankedPassage
	for i := range 6 {
		ranked = append(ranked, passage("https://p", i, body, yes()))
	}
	gen := &fakeGen{context: 100000}
	a := New(gen, wordCounter{}, Config{Passages: PassagesRelevant, Sources: 4, Deadline: 25 * time.Second})
	a.speed.rate = 10 // tokens/s: 250 tokens in 25 s, the question included
	budget, _, err := a.Prepare(context.Background(), "q", engine.Found{Passages: ranked})
	if err != nil {
		t.Fatal(err)
	}
	if len(budget.Sources) != 2 || budget.NoTime != 4 || budget.NoRoom != 0 || budget.ReadTokensPerS != 10 {
		t.Fatalf("budget = %+v", budget)
	}
	if prefix, _ := gen.CountTokens(context.Background(), prefixMessages()); budget.ReadTokens != budget.PromptTokens-prefix.Tokens {
		t.Fatalf("read tokens %d: the prompt minus its cached start (%d)", budget.ReadTokens, prefix.Tokens)
	}

	a.speed.rate = 1 // not even one passage in time: the best one still goes in
	budget, _, err = a.Prepare(context.Background(), "q", engine.Found{Passages: ranked})
	if err != nil || len(budget.Sources) != 1 || budget.NoTime != 5 || budget.OverTime != 1 {
		t.Fatalf("budget = %+v, %v", budget, err)
	}

	// The search asks to keep its first three (the best of each
	// sub-question): they go in past the time bound, the others do not.
	budget, _, err = a.Prepare(context.Background(), "q", engine.Found{Passages: ranked, Keep: 3})
	if err != nil || len(budget.Sources) != 3 || budget.NoTime != 3 || budget.OverTime != 3 || budget.Sources[2].Index != 2 {
		t.Fatalf("budget = %+v, %v", budget, err)
	}

	a.cfg.Deadline = 0 // no time bound: the context decides
	budget, _, err = a.Prepare(context.Background(), "q", engine.Found{Passages: ranked})
	if err != nil || len(budget.Sources) != 6 || budget.NoTime != 0 {
		t.Fatalf("budget = %+v, %v", budget, err)
	}
}

func TestObserveLearnsTheReadingSpeed(t *testing.T) {
	a := New(&fakeGen{context: 4000}, wordCounter{}, Config{})
	a.observe(llm.Result{PromptProcessed: 20, PromptDuration: time.Second})
	if a.speed.rate != 0 {
		t.Fatal("a cached prompt says nothing about the speed")
	}
	a.observe(llm.Result{PromptProcessed: 500, PromptDuration: 10 * time.Second})
	a.observe(llm.Result{PromptProcessed: 300, PromptDuration: 3 * time.Second})
	if a.speed.rate != 75 {
		t.Fatalf("rate = %v, want the mean of 50 and 100", a.speed.rate)
	}
}
