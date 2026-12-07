package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lesquoyb/bapsearch/internal/extract"
	"github.com/lesquoyb/bapsearch/internal/fetch"
	"github.com/lesquoyb/bapsearch/internal/llm"
	"github.com/lesquoyb/bapsearch/internal/search"
)

type recorded struct {
	kind string
	data any
	at   time.Time
}

type recorder struct {
	mu     sync.Mutex
	events []recorded
}

func (r *recorder) Emit(kind string, data any) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, recorded{kind: kind, data: data, at: time.Now()})
	return nil
}

func (r *recorder) all(kind string) []recorded {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []recorded
	for _, e := range r.events {
		if e.kind == kind {
			out = append(out, e)
		}
	}
	return out
}

func (r *recorder) index(kind string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, e := range r.events {
		if e.kind == kind {
			return i
		}
	}
	return -1
}

// fakeProvider answers with one engine at once and another after a delay.
type fakeProvider struct {
	first, second []string
	delay         time.Duration
}

func (f fakeProvider) Search(ctx context.Context, q search.Query, onUpdate func(search.Update)) (search.Outcome, error) {
	toResults := func(urls []string) []search.Result {
		var out []search.Result
		for _, u := range urls {
			out = append(out, search.Result{URL: u, Title: u})
		}
		return out
	}
	onUpdate(search.Update{Engine: search.EngineReport{Engine: "fast", Results: len(f.first)}, Results: toResults(f.first)})
	select {
	case <-time.After(f.delay):
	case <-ctx.Done():
	}
	all := toResults(append(append([]string{}, f.first...), f.second...))
	onUpdate(search.Update{Engine: search.EngineReport{Engine: "slow", Results: len(f.second)}, Results: all})
	return search.Outcome{Results: all, Engines: []search.EngineReport{{Engine: "fast"}, {Engine: "slow"}}}, nil
}

type wordScorer struct{}

func (wordScorer) Score(ctx context.Context, req llm.ScoreRequest) ([]float64, error) {
	return make([]float64, len(req.Documents)), nil
}
func (wordScorer) Info(ctx context.Context) (llm.ModelInfo, error) {
	return llm.ModelInfo{ContextTokens: 512}, nil
}
func (wordScorer) CountTokens(ctx context.Context, text string) (llm.TokenCount, error) {
	return llm.TokenCount{Tokens: len(strings.Fields(text)) + strings.Count(text, "\n"), Exact: true}, nil
}
func (wordScorer) PassageBudget(ctx context.Context, instruction, query string) (llm.TokenCount, error) {
	return llm.TokenCount{Tokens: 60, Exact: true}, nil
}

const article = `<html><head><title>%s</title></head><body><nav>Menu Accueil Contact</nav><article><h1>%s</h1>
<p>La tour Eiffel mesure 330 mètres depuis l'ajout de nouvelles antennes. Elle a été construite pour l'Exposition universelle de 1889.</p>
<h2>Histoire</h2><p>Gustave Eiffel et ses ingénieurs ont conçu la structure en fer puddlé, assemblée en deux ans, deux mois et cinq jours.</p>
</article><footer>Mentions légales</footer></body></html>`

func pages(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/slow":
			select {
			case <-time.After(time.Hour):
			case <-r.Context().Done():
				return
			}
		case "/empty":
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<html><head><title>App</title></head><body><div id="root"></div></body></html>`)
			return
		case "/blocked":
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, article, r.URL.Path, r.URL.Path)
	}))
	t.Cleanup(server.Close)
	return server
}

func newEngine(provider search.Provider, scorer llm.Scorer, cfg Config) *Engine {
	extractor, _ := extract.ByName("trafilatura")
	return New(provider, fetch.New(nil, true), extractor, scorer, cfg)
}

func TestReadingStartsBeforeSlowEngines(t *testing.T) {
	server := pages(t)
	provider := fakeProvider{first: []string{server.URL + "/a"}, second: []string{server.URL + "/b"}, delay: 300 * time.Millisecond}
	e := newEngine(provider, wordScorer{}, Config{Sources: 5, FetchDeadline: 5 * time.Second, ReadStart: ReadFirst})
	rec := &recorder{}
	if _, err := e.Search(context.Background(), rec, SearchInput{Query: "hauteur tour eiffel"}, fetch.New(nil, true).NewSession()); err != nil {
		t.Fatal(err)
	}
	if fetched, done := rec.index(EventPageFetched), rec.index(EventResultsDone); fetched < 0 || fetched > done {
		t.Fatalf("the first page must be read while the slow engine is still searching (fetched at %d, results.done at %d)", fetched, done)
	}
	ready := rec.all(EventPassagesReady)
	if len(ready) != 2 {
		t.Fatalf("want passages for both pages, got %d", len(ready))
	}
	for _, event := range ready {
		payload := event.data.(PassagesReady)
		if len(payload.Passages) == 0 || payload.Budget != 60 {
			t.Fatalf("passages = %+v", payload)
		}
		for _, passage := range payload.Passages {
			if passage.Tokens > 60 || strings.Contains(passage.Body, "Mentions légales") {
				t.Fatalf("passage = %+v", passage)
			}
		}
	}
	done := rec.all(EventPagesDone)
	if len(done) != 1 || done[0].data.(PagesDone).Read != 2 || done[0].data.(PagesDone).Readable != 2 {
		t.Fatalf("pages.done = %+v", done)
	}
}

func TestReadAll(t *testing.T) {
	server := pages(t)
	provider := fakeProvider{first: []string{server.URL + "/a"}, second: []string{server.URL + "/b"}, delay: 100 * time.Millisecond}
	e := newEngine(provider, wordScorer{}, Config{Sources: 5, FetchDeadline: 5 * time.Second, ReadStart: ReadAll})
	rec := &recorder{}
	if _, err := e.Search(context.Background(), rec, SearchInput{Query: "q"}, fetch.New(nil, true).NewSession()); err != nil {
		t.Fatal(err)
	}
	if fetched, done := rec.index(EventPageFetched), rec.index(EventResultsDone); fetched < done {
		t.Fatalf("with ReadAll, reading starts after results.done (fetched at %d, done at %d)", fetched, done)
	}
}

func TestDeadlineFailuresAndUnreadable(t *testing.T) {
	server := pages(t)
	provider := fakeProvider{first: []string{server.URL + "/a", server.URL + "/slow", server.URL + "/empty", server.URL + "/blocked"}}
	e := newEngine(provider, wordScorer{}, Config{Sources: 10, FetchDeadline: 300 * time.Millisecond})
	rec := &recorder{}
	start := time.Now()
	if _, err := e.Search(context.Background(), rec, SearchInput{Query: "q"}, fetch.New(nil, true).NewSession()); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("the run must end at the fetch deadline, took %s", elapsed)
	}
	kinds := map[string]bool{}
	for _, event := range rec.all(EventPageFailed) {
		kinds[event.data.(PageFailed).Kind] = true
	}
	if !kinds["deadline"] || !kinds["blocked"] {
		t.Fatalf("failures = %v", kinds)
	}
	if len(rec.all(EventPageUnreadable)) != 1 {
		t.Fatal("the empty page must be reported unreadable")
	}
	summary := rec.all(EventPagesDone)[0].data.(PagesDone)
	if summary.Read != 2 || summary.Failed != 2 || summary.Abandoned != 1 || summary.Readable != 1 {
		t.Fatalf("summary = %+v", summary)
	}
	// Payloads must be JSON (they go to the journal).
	for _, event := range rec.events {
		if _, err := json.Marshal(event.data); err != nil {
			t.Fatalf("%s: %v", event.kind, err)
		}
	}
}

func TestNoSizerSaysWhy(t *testing.T) {
	server := pages(t)
	e := newEngine(fakeProvider{first: []string{server.URL + "/a"}}, nil, Config{Sources: 3, FetchDeadline: 5 * time.Second})
	rec := &recorder{}
	if _, err := e.Search(context.Background(), rec, SearchInput{Query: "q"}, fetch.New(nil, true).NewSession()); err != nil {
		t.Fatal(err)
	}
	failed := rec.all(EventPassagesFailed)
	if len(failed) != 1 || !strings.Contains(failed[0].data.(PassagesFailed).Error, "no passage sizer") {
		t.Fatalf("passages.failed = %+v", failed)
	}
}

// slowRanker scores by a fixed per-call delay; passages mentioning
// "Gustave" score high.
type slowRanker struct {
	delay time.Duration
	calls *int32
	mu    *sync.Mutex
}

func (s slowRanker) Name() string   { return "slow" }
func (s slowRanker) Absolute() bool { return true }
func (s slowRanker) Score(ctx context.Context, need string, docs []string) ([]float64, error) {
	s.mu.Lock()
	*s.calls++
	s.mu.Unlock()
	select {
	case <-time.After(s.delay):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	scores := make([]float64, len(docs))
	for i, doc := range docs {
		if strings.Contains(doc, "Gustave") {
			scores[i] = 10
		}
	}
	return scores, nil
}

func finalRanking(t *testing.T, rec *recorder) PassagesRanked {
	t.Helper()
	ranked := rec.all(EventPassagesRanked)
	if len(ranked) == 0 {
		t.Fatal("no passages.ranked event")
	}
	last := ranked[len(ranked)-1].data.(PassagesRanked)
	if !last.Final {
		t.Fatalf("the last ranking must be final: %+v", last)
	}
	for _, event := range ranked[:len(ranked)-1] {
		if event.data.(PassagesRanked).Final {
			t.Fatal("only the last ranking is final")
		}
	}
	rec.mu.Lock()
	lastIndex := -1
	for i, event := range rec.events {
		if event.kind == EventPassagesRanked {
			lastIndex = i
		}
	}
	rec.mu.Unlock()
	if done := rec.index(EventPagesDone); done < 0 || done > lastIndex {
		t.Fatalf("the final ranking follows pages.done (pages.done at %d, final at %d)", done, lastIndex)
	}
	return last
}

func TestRankingRefinesHeadFirst(t *testing.T) {
	server := pages(t)
	provider := fakeProvider{first: []string{server.URL + "/a", server.URL + "/b"}}
	var calls int32
	e := newEngine(provider, wordScorer{}, Config{Sources: 5, FetchDeadline: 5 * time.Second,
		Refine: slowRanker{delay: time.Millisecond, calls: &calls, mu: &sync.Mutex{}}, RefineParallel: 2, RefineDeadline: 5 * time.Second})
	rec := &recorder{}
	if _, err := e.Search(context.Background(), rec, SearchInput{Query: "hauteur tour eiffel"}, fetch.New(nil, true).NewSession()); err != nil {
		t.Fatal(err)
	}
	final := finalRanking(t, rec)
	total := 0
	for _, event := range rec.all(EventPassagesReady) {
		total += len(event.data.(PassagesReady).Passages)
	}
	if len(final.Ranking) != total || final.Refined != total || final.Unrefined != 0 {
		t.Fatalf("with time to spare every passage is refined: %+v (total %d)", final, total)
	}
	if first := final.Ranking[0]; first.By != "slow" || first.Score != 10 {
		t.Fatalf("the refined best passage must lead: %+v", final.Ranking)
	}
	if rec.index(EventPassagesScored) < 0 {
		t.Fatal("no passages.scored event")
	}
	// Each passage's score is published as soon as it arrives.
	for _, event := range rec.all(EventPassagesScored) {
		if n := len(event.data.(PassagesScored).Scores); n != 1 {
			t.Fatalf("passages.scored with %d passages", n)
		}
	}
}

func TestRankingStopsAtDeadline(t *testing.T) {
	server := pages(t)
	provider := fakeProvider{first: []string{server.URL + "/a", server.URL + "/b"}}
	var calls int32
	e := newEngine(provider, wordScorer{}, Config{Sources: 5, FetchDeadline: 5 * time.Second,
		Refine: slowRanker{delay: time.Hour, calls: &calls, mu: &sync.Mutex{}}, RefineParallel: 1, RefineDeadline: 200 * time.Millisecond})
	rec := &recorder{}
	start := time.Now()
	if _, err := e.Search(context.Background(), rec, SearchInput{Query: "hauteur tour eiffel"}, fetch.New(nil, true).NewSession()); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("refining must stop at its deadline, took %s", elapsed)
	}
	final := finalRanking(t, rec)
	if final.Refined != 0 || final.Unrefined != len(final.Ranking) || final.Ranking[0].By != "bm25" {
		t.Fatalf("nothing refined in time: the cheap order stands, got %+v", final)
	}
}

// stallingRanker answers its first answers calls at once, then never.
type stallingRanker struct {
	answers int32
	calls   *atomic.Int32
}

func (s stallingRanker) Name() string   { return "stalling" }
func (s stallingRanker) Absolute() bool { return true }
func (s stallingRanker) Score(ctx context.Context, _ string, docs []string) ([]float64, error) {
	if s.calls.Add(1) > s.answers {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return make([]float64, len(docs)), nil
}

func TestRankingKeepsScoresObtainedBeforeTheDeadline(t *testing.T) {
	server := pages(t)
	provider := fakeProvider{first: []string{server.URL + "/a", server.URL + "/b"}}
	e := newEngine(provider, wordScorer{}, Config{Sources: 5, FetchDeadline: 5 * time.Second,
		Refine: stallingRanker{answers: 2, calls: &atomic.Int32{}}, RefineParallel: 3, RefineDeadline: 200 * time.Millisecond})
	rec := &recorder{}
	if _, err := e.Search(context.Background(), rec, SearchInput{Query: "hauteur tour eiffel"}, fetch.New(nil, true).NewSession()); err != nil {
		t.Fatal(err)
	}
	final := finalRanking(t, rec)
	if final.Refined != 2 || final.Ranking[0].By != "stalling" || final.Ranking[2].By != "bm25" {
		t.Fatalf("the two passages scored in time lead, the rest keep BM25's order: %+v", final)
	}
	if n := len(rec.all(EventPassagesScored)); n != 2 {
		t.Fatalf("%d passages.scored events, want one per scored passage", n)
	}
}

func TestRankingWithoutRefine(t *testing.T) {
	server := pages(t)
	e := newEngine(fakeProvider{first: []string{server.URL + "/a"}}, wordScorer{}, Config{Sources: 3, FetchDeadline: 5 * time.Second})
	rec := &recorder{}
	if _, err := e.Search(context.Background(), rec, SearchInput{Query: "Gustave Eiffel ingénieurs"}, fetch.New(nil, true).NewSession()); err != nil {
		t.Fatal(err)
	}
	final := finalRanking(t, rec)
	if final.Refined != 0 || final.Unrefined != 0 || !strings.Contains(final.Ranking[0].By, "bm25") {
		t.Fatalf("final = %+v", final)
	}
	if rec.index(EventPassagesScored) >= 0 {
		t.Fatal("no refining ranker: no passages.scored")
	}
}

func TestStartGate(t *testing.T) {
	engines := []string{"strong", "other", "weak1", "weak2"}
	weights := map[string]float64{"weak1": 0.5, "weak2": 0.5}
	ok := func(name string) search.EngineReport { return search.EngineReport{Engine: name} }
	failed := func(name string) search.EngineReport { return search.EngineReport{Engine: name, Error: "captcha"} }

	g := newStartGate(ReadMajority, engines, weights)
	if g.answer(ok("weak1")) {
		t.Fatal("a weak engine alone must not start reading (0.5 vs 2.5 waiting)")
	}
	if g.answer(ok("weak2")) {
		t.Fatal("two weak engines (1) still weigh less than the two strong ones (2)")
	}
	if !g.answer(ok("strong")) {
		t.Fatal("2 answered vs 1 waiting: reading starts")
	}
	if !g.answer(failed("other")) {
		t.Fatal("once open, the gate stays open")
	}

	g = newStartGate(ReadMajority, engines, weights)
	g.answer(failed("strong"))
	g.answer(failed("other"))
	if !g.answer(ok("weak1")) {
		t.Fatal("when the strong engines failed, the weak ones decide: 0.5 answered vs 0.5 waiting opens")
	}
}

func TestReadMajorityWaitsForWeightyEngines(t *testing.T) {
	server := pages(t)
	provider := fakeProvider{first: []string{server.URL + "/a"}, second: []string{server.URL + "/b"}, delay: 200 * time.Millisecond}
	e := newEngine(provider, wordScorer{}, Config{Sources: 5, FetchDeadline: 5 * time.Second, ReadStart: ReadMajority,
		Engines: []string{"fast", "slow"}, EngineWeights: map[string]float64{"fast": 0.5}})
	rec := &recorder{}
	if _, err := e.Search(context.Background(), rec, SearchInput{Query: "q"}, fetch.New(nil, true).NewSession()); err != nil {
		t.Fatal(err)
	}
	raws := rec.all(EventResultsRaw)
	fetched := rec.all(EventPageFetched)
	if len(raws) != 2 || len(fetched) == 0 {
		t.Fatalf("raw %d, fetched %d", len(raws), len(fetched))
	}
	if fetched[0].at.Before(raws[1].at) {
		t.Fatal("the light engine alone must not start reading")
	}
}

func TestReadAndRankPage(t *testing.T) {
	server := pages(t)
	var calls int32
	e := newEngine(fakeProvider{}, wordScorer{}, Config{Sources: 3, FetchDeadline: time.Second,
		Refine: slowRanker{delay: time.Millisecond, calls: &calls, mu: &sync.Mutex{}}, RefineDeadline: time.Second})
	doc, err := e.ReadPage(context.Background(), fetch.New(nil, true).NewSession(), server.URL+"/a", "fr")
	if err != nil {
		t.Fatal(err)
	}
	if doc.URL != server.URL+"/a" || !strings.Contains(doc.Text(), "Gustave Eiffel") || strings.Contains(doc.Text(), "Mentions légales") {
		t.Fatalf("doc = %+v", doc)
	}
	ranked, final, err := e.RankPage(context.Background(), doc, "qui a conçu la tour")
	if err != nil {
		t.Fatal(err)
	}
	if len(ranked) == 0 || !strings.Contains(ranked[0].Body, "Gustave") || ranked[0].By != "slow" || !final.Final {
		t.Fatalf("ranked = %+v", ranked)
	}
	if _, err := e.ReadPage(context.Background(), fetch.New(nil, true).NewSession(), server.URL+"/blocked", ""); err == nil {
		t.Fatal("a blocked page must be an error")
	}
}

// cancelOn ends the search's context on an event, as the user asking the
// run to answer with what it found does.
type cancelOn struct {
	*recorder
	kind   string
	cancel func()
}

func (c cancelOn) Emit(kind string, data any) error {
	c.recorder.Emit(kind, data)
	if kind == c.kind {
		c.cancel()
	}
	return nil
}

// With no fetch deadline, a page that never comes holds the search until
// it is stopped; what was read by then is kept, ranked.
func TestStoppedSearchKeepsWhatWasRead(t *testing.T) {
	server := pages(t)
	provider := fakeProvider{first: []string{server.URL + "/a", server.URL + "/slow"}, second: []string{server.URL + "/b"}, delay: time.Hour}
	e := newEngine(provider, wordScorer{}, Config{Sources: 5, ReadStart: ReadFirst})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rec := &recorder{}
	start := time.Now()
	found, err := e.Search(ctx, cancelOn{rec, EventPassagesRanked, cancel}, SearchInput{Query: "hauteur tour eiffel"}, fetch.New(nil, true).NewSession())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("the search must end once stopped, took %s", elapsed)
	}
	if len(found.Passages) == 0 {
		t.Fatal("the passages of the page read before the stop are lost")
	}
	for _, p := range found.Passages {
		if p.URL != server.URL+"/a" {
			t.Fatalf("passage of %s, only /a was read", p.URL)
		}
	}
	done := rec.all(EventPagesDone)
	if len(done) != 1 || done[0].data.(PagesDone).Read != 1 || done[0].data.(PagesDone).Abandoned == 0 {
		t.Fatalf("pages.done = %+v", done)
	}
}

// Without deadlines every passage is refined, however long it takes; a stop
// ends refining and the cheap order stands for the rest.
func TestRankingWithoutDeadline(t *testing.T) {
	server := pages(t)
	provider := fakeProvider{first: []string{server.URL + "/a", server.URL + "/b"}}
	var calls int32
	e := newEngine(provider, wordScorer{}, Config{Sources: 5,
		Refine: slowRanker{delay: 30 * time.Millisecond, calls: &calls, mu: &sync.Mutex{}}, RefineParallel: 1})
	rec := &recorder{}
	if _, err := e.Search(context.Background(), rec, SearchInput{Query: "hauteur tour eiffel"}, fetch.New(nil, true).NewSession()); err != nil {
		t.Fatal(err)
	}
	if final := finalRanking(t, rec); final.Refined != len(final.Ranking) || final.Unrefined != 0 {
		t.Fatalf("every passage must be refined: %+v", final)
	}

	e = newEngine(provider, wordScorer{}, Config{Sources: 5,
		Refine: slowRanker{delay: time.Hour, calls: &calls, mu: &sync.Mutex{}}, RefineParallel: 1})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rec = &recorder{}
	start := time.Now()
	found, err := e.Search(ctx, cancelOn{rec, EventPagesDone, cancel}, SearchInput{Query: "hauteur tour eiffel"}, fetch.New(nil, true).NewSession())
	if !errors.Is(err, context.Canceled) || time.Since(start) > 2*time.Second {
		t.Fatalf("stopped refining: err %v after %s", err, time.Since(start))
	}
	if final := finalRanking(t, rec); final.Refined != 0 || len(found.Passages) != len(final.Ranking) || len(found.Passages) == 0 {
		t.Fatalf("the cheap order must stand: %+v, %d passages", final, len(found.Passages))
	}
}
