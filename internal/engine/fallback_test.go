package engine

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lesquoyb/bapsearch/internal/fetch"
	"github.com/lesquoyb/bapsearch/internal/search"
)

// byQuery answers each query with its own pages and records the queries.
type byQuery struct {
	base    string
	results map[string][]string
	mu      sync.Mutex
	asked   []string
}

func (b *byQuery) Search(ctx context.Context, q search.Query, onUpdate func(search.Update)) (search.Outcome, error) {
	b.mu.Lock()
	b.asked = append(b.asked, q.Text)
	b.mu.Unlock()
	paths, ok := b.results[q.Text]
	if !ok {
		return search.Outcome{Engines: []search.EngineReport{{Engine: "fake", Error: "no results"}}}, errors.New("every engine failed")
	}
	var results []search.Result
	for _, path := range paths {
		results = append(results, search.Result{URL: b.base + path, Title: path})
	}
	report := search.EngineReport{Engine: "fake", Results: len(results)}
	if onUpdate != nil {
		onUpdate(search.Update{Engine: report, Results: results})
	}
	return search.Outcome{Results: results, Engines: []search.EngineReport{report}}, nil
}

func (b *byQuery) queries() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string{}, b.asked...)
}

// judgingRanker is a decision model: a passage naming Gustave Eiffel is
// relevant, any other is not. It records the needs it ranks for.
type judgingRanker struct {
	mu    sync.Mutex
	needs map[string]bool
}

func (j *judgingRanker) Name() string                { return "judge" }
func (j *judgingRanker) Absolute() bool              { return true }
func (j *judgingRanker) Relevant(score float64) bool { return score > 0 }
func (j *judgingRanker) Score(ctx context.Context, need string, docs []string) ([]float64, error) {
	j.mu.Lock()
	if j.needs == nil {
		j.needs = map[string]bool{}
	}
	j.needs[need] = true
	j.mu.Unlock()
	scores := make([]float64, len(docs))
	for i, doc := range docs {
		if strings.Contains(doc, "Gustave") {
			scores[i] = 1
		} else {
			scores[i] = -1
		}
	}
	return scores, nil
}

// fakeReformulator answers with queries (or err) and counts its calls.
type fakeReformulator struct {
	queries []string
	err     error
	mu      sync.Mutex
	calls   int
}

func (f *fakeReformulator) Reformulate(ctx context.Context, question, language string) ([]string, time.Duration, error) {
	f.mu.Lock()
	f.calls++
	f.mu.Unlock()
	return f.queries, time.Millisecond, f.err
}

// fallbackPages serves the article: naming Gustave Eiffel under /good*,
// without him elsewhere. It counts the requests per path.
func fallbackPages(t *testing.T) (*httptest.Server, func(path string) int) {
	t.Helper()
	var mu sync.Mutex
	hits := map[string]int{}
	without := strings.ReplaceAll(article, "Gustave Eiffel et ses ingénieurs", "Des ingénieurs")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits[r.URL.Path]++
		mu.Unlock()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		page := without
		if strings.HasPrefix(r.URL.Path, "/good") {
			page = article
		}
		fmt.Fprintf(w, page, r.URL.Path, r.URL.Path)
	}))
	t.Cleanup(server.Close)
	return server, func(path string) int {
		mu.Lock()
		defer mu.Unlock()
		return hits[path]
	}
}

const question = "qui a conçu la tour eiffel"

func TestFallbackWhenNothingIsRelevant(t *testing.T) {
	server, hits := fallbackPages(t)
	provider := &byQuery{base: server.URL, results: map[string][]string{
		question:           {"/a", "/b"},
		"concepteur tour":  {"/a", "/good1"},
		"ingénieur eiffel": {"/good2", "/c"},
	}}
	judge := &judgingRanker{}
	e := newEngine(provider, wordScorer{}, Config{Sources: 2, Refine: judge, RefineParallel: 1})
	reformulator := &fakeReformulator{queries: []string{"concepteur tour", "ingénieur eiffel"}}
	rec := &recorder{}

	found, err := e.SearchOrReformulate(context.Background(), rec, SearchInput{Query: question}, fetch.New(nil, true).NewSession(), reformulator)
	if err != nil {
		t.Fatal(err)
	}
	if got := provider.queries(); strings.Join(got, "|") != question+"|concepteur tour|ingénieur eiffel" {
		t.Fatalf("queries searched: %q", got)
	}
	reformulating := rec.all(EventReformulating)
	if len(reformulating) != 1 || reformulating[0].data.(Reformulating).Reason != FallbackNoRelevant {
		t.Fatalf("search.reformulating = %+v", reformulating)
	}
	reformulated := rec.all(EventReformulated)
	if len(reformulated) != 1 || len(reformulated[0].data.(Reformulated).Queries) != 2 || reformulated[0].data.(Reformulated).Error != "" {
		t.Fatalf("search.reformulated = %+v", reformulated)
	}
	if rec.index(EventReformulating) < rec.index(EventPagesDone) {
		t.Fatal("the fallback must follow the first search's pages")
	}
	// /a was read by the first search: not again. The second reads Sources
	// new pages, the first of the fused results it has not read: /good2 and
	// /good1, not /c.
	if hits("/a") != 1 || hits("/b") != 1 || hits("/good1") != 1 || hits("/good2") != 1 || hits("/c") != 0 {
		t.Fatalf("pages read: /a %d, /b %d, /good1 %d, /good2 %d, /c %d", hits("/a"), hits("/b"), hits("/good1"), hits("/good2"), hits("/c"))
	}
	if len(judge.needs) != 1 || !judge.needs[question] {
		t.Fatalf("the passages are ranked for the question, not the new words: %v", judge.needs)
	}
	if len(found.Passages) == 0 || found.Passages[0].Relevant == nil || !*found.Passages[0].Relevant ||
		!strings.HasPrefix(strings.TrimPrefix(found.Passages[0].URL, server.URL), "/good") {
		t.Fatalf("the new relevant passages must come first: %+v", found.Passages)
	}
	var urls []string
	for _, result := range found.Results {
		urls = append(urls, strings.TrimPrefix(result.URL, server.URL))
	}
	if strings.Join(urls, " ") != "/a /good2 /good1 /c /b" {
		t.Fatalf("results: %v (the new ones, then the first search's, once each)", urls)
	}
	for _, path := range []string{"/a", "/b", "/good1", "/good2"} {
		if !found.Read[search.Key(server.URL+path)] {
			t.Fatalf("%s missing from the pages read: %v", path, found.Read)
		}
	}
	// Each search ends on its final ranking; the second's follows the fallback.
	var finals []int
	for i, event := range rec.events {
		if event.kind == EventPassagesRanked && event.data.(PassagesRanked).Final {
			finals = append(finals, i)
		}
	}
	if len(finals) != 2 || finals[0] > rec.index(EventReformulating) || finals[1] != len(rec.events)-1 {
		t.Fatalf("final rankings at %v of %d events", finals, len(rec.events))
	}
}

func TestNoFallbackWhenSomethingIsRelevant(t *testing.T) {
	server, _ := fallbackPages(t)
	provider := &byQuery{base: server.URL, results: map[string][]string{question: {"/a", "/good"}}}
	e := newEngine(provider, wordScorer{}, Config{Sources: 2, Refine: &judgingRanker{}, RefineParallel: 1})
	reformulator := &fakeReformulator{queries: []string{"autre"}}
	rec := &recorder{}
	if _, err := e.SearchOrReformulate(context.Background(), rec, SearchInput{Query: question}, fetch.New(nil, true).NewSession(), reformulator); err != nil {
		t.Fatal(err)
	}
	if reformulator.calls != 0 || rec.index(EventReformulating) >= 0 {
		t.Fatalf("a relevant passage was found: no fallback (%d calls)", reformulator.calls)
	}

	// Without a decision model nothing says the passages are irrelevant.
	e = newEngine(provider, wordScorer{}, Config{Sources: 2})
	provider.results[question] = []string{"/a"}
	if _, err := e.SearchOrReformulate(context.Background(), rec, SearchInput{Query: question}, fetch.New(nil, true).NewSession(), reformulator); err != nil {
		t.Fatal(err)
	}
	if reformulator.calls != 0 {
		t.Fatal("no verdict, no fallback")
	}
}

func TestFallbackOffStoppedOrFailing(t *testing.T) {
	server, _ := fallbackPages(t)
	provider := &byQuery{base: server.URL, results: map[string][]string{question: {"/a"}, "autre": {"/good"}}}
	e := newEngine(provider, wordScorer{}, Config{Sources: 2, Refine: &judgingRanker{}, RefineParallel: 1})

	// Off: the first search stands.
	rec := &recorder{}
	found, err := e.SearchOrReformulate(context.Background(), rec, SearchInput{Query: question}, fetch.New(nil, true).NewSession(), nil)
	if err != nil || len(found.Passages) == 0 || rec.index(EventReformulating) >= 0 {
		t.Fatalf("off: err %v, %d passages", err, len(found.Passages))
	}

	// Stopped (the user asked for the answer): nothing is tried again.
	reformulator := &fakeReformulator{queries: []string{"autre"}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rec = &recorder{}
	_, err = e.SearchOrReformulate(ctx, cancelOn{rec, EventPagesDone, cancel}, SearchInput{Query: question}, fetch.New(nil, true).NewSession(), reformulator)
	if !errors.Is(err, context.Canceled) || reformulator.calls != 0 {
		t.Fatalf("stopped: err %v, %d calls", err, reformulator.calls)
	}

	// The generator fails: said, and the first search stands.
	failing := &fakeReformulator{err: errors.New("generator down")}
	rec = &recorder{}
	found, err = e.SearchOrReformulate(context.Background(), rec, SearchInput{Query: question}, fetch.New(nil, true).NewSession(), failing)
	if err != nil || len(found.Passages) == 0 {
		t.Fatalf("failing generator: err %v, %d passages", err, len(found.Passages))
	}
	if done := rec.all(EventReformulated); len(done) != 1 || done[0].data.(Reformulated).Error != "generator down" {
		t.Fatalf("search.reformulated = %+v", done)
	}
	if got := provider.queries(); got[len(got)-1] != question {
		t.Fatalf("no query searched after the failure: %q", got)
	}

	// Every engine failed on the question: other words are tried.
	delete(provider.results, question)
	rec = &recorder{}
	found, err = e.SearchOrReformulate(context.Background(), rec, SearchInput{Query: question}, fetch.New(nil, true).NewSession(), reformulator)
	if err != nil {
		t.Fatalf("the reformulated search found pages: err %v", err)
	}
	if r := rec.all(EventReformulating); len(r) != 1 || r[0].data.(Reformulating).Reason != FallbackFailed {
		t.Fatalf("search.reformulating = %+v", r)
	}
	if len(found.Passages) == 0 || !*found.Passages[0].Relevant {
		t.Fatalf("passages: %+v", found.Passages)
	}
}
