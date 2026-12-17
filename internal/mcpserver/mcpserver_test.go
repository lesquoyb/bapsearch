package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/lesquoyb/bapsearch/internal/engine"
	"github.com/lesquoyb/bapsearch/internal/events"
	"github.com/lesquoyb/bapsearch/internal/extract"
	"github.com/lesquoyb/bapsearch/internal/fetch"
	"github.com/lesquoyb/bapsearch/internal/llm"
	"github.com/lesquoyb/bapsearch/internal/runs"
	"github.com/lesquoyb/bapsearch/internal/search"
	"github.com/lesquoyb/bapsearch/internal/store"
)

const article = `<html><head><title>La tour Eiffel</title></head><body><nav>Menu Accueil Contact</nav><article><h1>La tour Eiffel</h1>
<p>La tour Eiffel mesure 330 mètres depuis l'ajout de nouvelles antennes. Elle a été construite pour l'Exposition universelle de 1889.</p>
<h2>Histoire</h2><p>Gustave Eiffel et ses ingénieurs ont conçu la structure en fer puddlé, assemblée en deux ans, deux mois et cinq jours.</p>
</article><footer>Mentions légales</footer></body></html>`

type provider struct{ urls []string }

func (p provider) Search(ctx context.Context, q search.Query, onUpdate func(search.Update)) (search.Outcome, error) {
	var results []search.Result
	for _, u := range p.urls {
		results = append(results, search.Result{URL: u, Title: u, Engines: []string{"e"}})
	}
	report := search.EngineReport{Engine: "e", Results: len(results)}
	if onUpdate != nil {
		onUpdate(search.Update{Engine: report, Results: results})
	}
	return search.Outcome{Results: results, Engines: []search.EngineReport{report}}, nil
}

// words sizes passages in words.
type words struct{}

func (words) CountTokens(_ context.Context, text string) (llm.TokenCount, error) {
	return llm.TokenCount{Tokens: len(strings.Fields(text)) + strings.Count(text, "\n"), Exact: true}, nil
}
func (words) PassageBudget(context.Context, string, string) (llm.TokenCount, error) {
	return llm.TokenCount{Tokens: 40, Exact: true}, nil
}

func setup(t *testing.T) (*mcp.ClientSession, string) {
	t.Helper()
	pages := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/blocked" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, article)
	}))
	t.Cleanup(pages.Close)

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	bus := events.NewBus(st, nil)
	manager := runs.NewManager(bus, st, nil)
	t.Cleanup(func() { manager.Shutdown(context.Background()) })
	extractor, _ := extract.ByName("trafilatura")
	fetcher := fetch.New(nil, true)
	e := engine.New(provider{urls: []string{pages.URL + "/a", pages.URL + "/blocked"}}, fetcher, extractor, words{},
		engine.Config{Sources: 3, FetchDeadline: 5 * time.Second, ReadStart: engine.ReadFirst})
	start := func(ctx context.Context, in engine.SearchInput) (string, error) {
		return manager.Start(ctx, "search", in, func(ctx context.Context, run *runs.Run) error {
			_, err := e.Search(ctx, run, in, fetcher.NewSession())
			return err
		})
	}
	server := New(Deps{Engine: func() *engine.Engine { return e }, Fetcher: fetcher, Start: start, Bus: bus, Cancel: manager.Cancel, Sources: 3}, "test")

	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	ctx := context.Background()
	if _, err := server.Connect(ctx, serverTransport, nil); err != nil {
		t.Fatal(err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })
	return session, pages.URL
}

func call[T any](t *testing.T, session *mcp.ClientSession, name string, args map[string]any) (T, *mcp.CallToolResult) {
	t.Helper()
	var out T
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		return out, result
	}
	raw, _ := json.Marshal(result.StructuredContent)
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out, result
}

func TestSearchTool(t *testing.T) {
	session, base := setup(t)
	out, result := call[SearchOutput](t, session, "search", map[string]any{"query": "qui a conçu la tour Eiffel"})
	if result.IsError {
		t.Fatalf("search failed: %+v", result.Content)
	}
	if out.RunID == "" || len(out.Results) != 2 || out.PagesRead != 1 || len(out.PagesFailed) != 1 {
		t.Fatalf("out = %+v", out)
	}
	if len(out.Passages) == 0 || out.Passages[0].URL != base+"/a" || !strings.Contains(out.Passages[0].Text, "Gustave") {
		t.Fatalf("passages = %+v", out.Passages)
	}
	if out.Passages[0].RankedBy != "bm25" {
		t.Fatalf("without a refining model, BM25 ranks: %+v", out.Passages[0])
	}
}

func TestReadPageAndFindPassages(t *testing.T) {
	session, base := setup(t)
	page, result := call[ReadPageOutput](t, session, "read_page", map[string]any{"url": base + "/a"})
	if result.IsError || page.Title != "La tour Eiffel" || !strings.Contains(page.Text, "## Histoire") || strings.Contains(page.Text, "Mentions") {
		t.Fatalf("read_page = %+v (%+v)", page, result.Content)
	}
	found, result := call[FindPassagesOutput](t, session, "find_passages", map[string]any{"url": base + "/a", "query": "Gustave Eiffel ingénieurs", "limit": 1})
	if result.IsError || len(found.Passages) != 1 || !strings.Contains(found.Passages[0].Text, "Gustave") || found.MorePassages == 0 {
		t.Fatalf("find_passages = %+v (%+v)", found, result.Content)
	}
	_, result = call[ReadPageOutput](t, session, "read_page", map[string]any{"url": base + "/blocked"})
	if !result.IsError {
		t.Fatal("a blocked page must be a tool error the model can see")
	}
}
