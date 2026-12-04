package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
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
	return New(provider, fetch.New(nil), extractor, scorer, cfg)
}

func TestReadingStartsBeforeSlowEngines(t *testing.T) {
	server := pages(t)
	provider := fakeProvider{first: []string{server.URL + "/a"}, second: []string{server.URL + "/b"}, delay: 300 * time.Millisecond}
	e := newEngine(provider, wordScorer{}, Config{Sources: 5, FetchDeadline: 5 * time.Second})
	rec := &recorder{}
	if err := e.Search(context.Background(), rec, SearchInput{Query: "hauteur tour eiffel"}, fetch.New(nil).NewSession()); err != nil {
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

func TestWaitForAllEngines(t *testing.T) {
	server := pages(t)
	provider := fakeProvider{first: []string{server.URL + "/a"}, second: []string{server.URL + "/b"}, delay: 100 * time.Millisecond}
	e := newEngine(provider, wordScorer{}, Config{Sources: 5, FetchDeadline: 5 * time.Second, WaitForAllEngines: true})
	rec := &recorder{}
	if err := e.Search(context.Background(), rec, SearchInput{Query: "q"}, fetch.New(nil).NewSession()); err != nil {
		t.Fatal(err)
	}
	if fetched, done := rec.index(EventPageFetched), rec.index(EventResultsDone); fetched < done {
		t.Fatalf("with WaitForAllEngines, reading starts after results.done (fetched at %d, done at %d)", fetched, done)
	}
}

func TestDeadlineFailuresAndUnreadable(t *testing.T) {
	server := pages(t)
	provider := fakeProvider{first: []string{server.URL + "/a", server.URL + "/slow", server.URL + "/empty", server.URL + "/blocked"}}
	e := newEngine(provider, wordScorer{}, Config{Sources: 10, FetchDeadline: 300 * time.Millisecond})
	rec := &recorder{}
	start := time.Now()
	if err := e.Search(context.Background(), rec, SearchInput{Query: "q"}, fetch.New(nil).NewSession()); err != nil {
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

func TestNoScorerSaysWhy(t *testing.T) {
	server := pages(t)
	e := newEngine(fakeProvider{first: []string{server.URL + "/a"}}, nil, Config{Sources: 3, FetchDeadline: 5 * time.Second})
	rec := &recorder{}
	if err := e.Search(context.Background(), rec, SearchInput{Query: "q"}, fetch.New(nil).NewSession()); err != nil {
		t.Fatal(err)
	}
	failed := rec.all(EventPassagesFailed)
	if len(failed) != 1 || !strings.Contains(failed[0].data.(PassagesFailed).Error, "no scorer") {
		t.Fatalf("passages.failed = %+v", failed)
	}
}
