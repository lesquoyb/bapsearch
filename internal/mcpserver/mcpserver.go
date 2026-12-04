// Package mcpserver exposes bapsearch to MCP clients (Claude Code, other
// agents) over Streamable HTTP: search the web and get ranked passages,
// read a page, find the passages of a page that answer a question.
//
// A search goes through the same run as the UI's, so it is journaled and
// traced like any other (docs/refonte.md § 10).
package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/lesquoyb/bapsearch/internal/engine"
	"github.com/lesquoyb/bapsearch/internal/events"
	"github.com/lesquoyb/bapsearch/internal/fetch"
	"github.com/lesquoyb/bapsearch/internal/passages"
	"github.com/lesquoyb/bapsearch/internal/search"
)

// Deps is what the tools need.
type Deps struct {
	Engine  *engine.Engine
	Fetcher *fetch.Fetcher
	// Start starts a search run and returns its id; Bus delivers its events.
	Start func(ctx context.Context, in engine.SearchInput) (string, error)
	Bus   *events.Bus
	// Cancel cancels a run (when the client gives up).
	Cancel func(runID string) bool
	// Sources is how many pages a search reads (read.sources): the default
	// number of results and, without a refining model, of passages returned.
	Sources int
}

// New builds the MCP server and its tools.
func New(d Deps, version string) *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: "bapsearch", Title: "bapsearch web search", Version: version}, nil)
	t := tools{d}
	mcp.AddTool(server, &mcp.Tool{
		Name: "search",
		Description: "Search the web and read the top pages. Returns the results read and the passages of those pages " +
			"that best answer the query, ranked (each with its URL, so it can be cited). Use read_page for a whole page, " +
			"find_passages to dig into one page.",
	}, t.search)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "read_page",
		Description: "Fetch a web page and return its main content as Markdown-like text (headings, lists, tables), without menus or ads.",
	}, t.readPage)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "find_passages",
		Description: "Fetch a web page and return its passages ranked by how well they answer the query.",
	}, t.findPassages)
	return server
}

// Handler serves the MCP server over Streamable HTTP.
func Handler(server *mcp.Server) http.Handler {
	return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
}

type tools struct{ d Deps }

// Passage is a ranked passage as returned to clients.
type Passage struct {
	URL     string   `json:"url"`
	Title   string   `json:"title"`
	Section []string `json:"section,omitempty"`
	Text    string   `json:"text"`
	Score   float64  `json:"score"`
	// RankedBy names the ranker whose score placed the passage (the decision
	// model for the refined head, BM25 for the rest).
	RankedBy string `json:"ranked_by"`
}

// Result is a search result.
type Result struct {
	Title   string   `json:"title"`
	URL     string   `json:"url"`
	Snippet string   `json:"snippet,omitempty"`
	Engines []string `json:"engines"`
}

type SearchInput struct {
	Query    string `json:"query" jsonschema:"the question or keywords"`
	Language string `json:"language,omitempty" jsonschema:"search language such as fr or en-US (default: the server's)"`
	Limit    int    `json:"limit,omitempty" jsonschema:"how many passages to return (default: those the decision model verified, else one per page read)"`
}

type SearchOutput struct {
	RunID     string    `json:"run_id"`
	Results   []Result  `json:"results"`
	Passages  []Passage `json:"passages"`
	PagesRead int       `json:"pages_read"`
	// PagesFailed lists pages that could not be read, with why.
	PagesFailed []string `json:"pages_failed,omitempty"`
	// MorePassages is how many ranked passages were not returned (raise
	// limit, or use find_passages on a page).
	MorePassages int `json:"more_passages"`
	// Unrefined passages were only ranked by BM25 (no time left for the
	// decision model).
	Unrefined int `json:"unrefined"`
}

func (t tools) search(ctx context.Context, _ *mcp.CallToolRequest, in SearchInput) (*mcp.CallToolResult, SearchOutput, error) {
	runID, err := t.d.Start(ctx, engine.SearchInput{Query: in.Query, Language: in.Language})
	if err != nil {
		return nil, SearchOutput{}, err
	}
	out := SearchOutput{RunID: runID}
	cursor, err := t.d.Bus.Subscribe(ctx, runID, 0)
	if err != nil {
		return nil, out, err
	}
	byKey := map[string]passages.Passage{}
	var results []search.Result
	var final *engine.PassagesRanked
	var runErr string
	for {
		batch, err := cursor.Next(ctx)
		for _, event := range batch {
			switch event.Type {
			case engine.EventResultsDone:
				var p engine.ResultsDone
				if json.Unmarshal(event.Data, &p) == nil {
					results = p.Results
				}
			case engine.EventPageFetched:
				out.PagesRead++
			case engine.EventPageFailed:
				var p engine.PageFailed
				if json.Unmarshal(event.Data, &p) == nil {
					out.PagesFailed = append(out.PagesFailed, p.URL+": "+p.Error)
				}
			case engine.EventPassagesReady:
				var p engine.PassagesReady
				if json.Unmarshal(event.Data, &p) == nil {
					for _, passage := range p.Passages {
						byKey[key(p.URL, passage.Index)] = passage
					}
				}
			case engine.EventPassagesRanked:
				var p engine.PassagesRanked
				if json.Unmarshal(event.Data, &p) == nil && p.Final {
					final = &p
				}
			case events.RunFailed, events.RunCancelled:
				var p struct {
					Error string `json:"error"`
				}
				json.Unmarshal(event.Data, &p)
				runErr = event.Type + ": " + p.Error
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			// The client gave up: so does the search.
			t.d.Cancel(runID)
			return nil, out, err
		}
	}
	if runErr != "" {
		return nil, out, errors.New(runErr)
	}
	for i, r := range results {
		if i == t.d.Sources {
			break
		}
		out.Results = append(out.Results, Result{Title: r.Title, URL: r.URL, Snippet: r.Snippet, Engines: r.Engines})
	}
	if final == nil {
		return nil, out, nil
	}
	limit := in.Limit
	if limit <= 0 {
		limit = final.Refined
		if limit == 0 {
			limit = t.d.Sources
		}
	}
	for i, ref := range final.Ranking {
		if i == limit {
			out.MorePassages = len(final.Ranking) - limit
			break
		}
		p := byKey[key(ref.URL, ref.Index)]
		out.Passages = append(out.Passages, Passage{URL: ref.URL, Title: p.Title, Section: p.Section, Text: p.Body, Score: ref.Score, RankedBy: ref.By})
	}
	out.Unrefined = final.Unrefined
	return nil, out, nil
}

func key(url string, index int) string { return fmt.Sprintf("%s#%d", url, index) }

type ReadPageInput struct {
	URL      string `json:"url" jsonschema:"the page to read (http or https)"`
	Language string `json:"language,omitempty" jsonschema:"preferred language of the page, e.g. fr"`
}

type ReadPageOutput struct {
	URL       string     `json:"url"`
	Title     string     `json:"title"`
	Published *time.Time `json:"published,omitempty"`
	Language  string     `json:"language,omitempty"`
	// Text is the main content: "#" headings, "- " list items, "a | b"
	// table rows, blank lines between blocks.
	Text string `json:"text"`
}

func (t tools) readPage(ctx context.Context, _ *mcp.CallToolRequest, in ReadPageInput) (*mcp.CallToolResult, ReadPageOutput, error) {
	doc, err := t.d.Engine.ReadPage(ctx, t.d.Fetcher.NewSession(), in.URL, in.Language)
	if err != nil {
		return nil, ReadPageOutput{}, err
	}
	return nil, ReadPageOutput{URL: doc.URL, Title: doc.Title, Published: doc.Published, Language: doc.Language, Text: doc.Text()}, nil
}

type FindPassagesInput struct {
	URL      string `json:"url" jsonschema:"the page to search in"`
	Query    string `json:"query" jsonschema:"what the passages should answer"`
	Language string `json:"language,omitempty" jsonschema:"preferred language of the page, e.g. fr"`
	Limit    int    `json:"limit,omitempty" jsonschema:"how many passages to return (default: those the decision model verified, else all)"`
}

type FindPassagesOutput struct {
	URL          string    `json:"url"`
	Title        string    `json:"title"`
	Passages     []Passage `json:"passages"`
	MorePassages int       `json:"more_passages"`
	Unrefined    int       `json:"unrefined"`
}

func (t tools) findPassages(ctx context.Context, _ *mcp.CallToolRequest, in FindPassagesInput) (*mcp.CallToolResult, FindPassagesOutput, error) {
	doc, err := t.d.Engine.ReadPage(ctx, t.d.Fetcher.NewSession(), in.URL, in.Language)
	if err != nil {
		return nil, FindPassagesOutput{}, err
	}
	ranked, final, err := t.d.Engine.RankPage(ctx, doc, in.Query)
	if err != nil {
		return nil, FindPassagesOutput{}, err
	}
	out := FindPassagesOutput{URL: doc.URL, Title: doc.Title, Unrefined: final.Unrefined}
	limit := in.Limit
	if limit <= 0 {
		limit = final.Refined
		if limit == 0 {
			limit = len(ranked)
		}
	}
	for i, p := range ranked {
		if i == limit {
			out.MorePassages = len(ranked) - limit
			break
		}
		out.Passages = append(out.Passages, Passage{URL: doc.URL, Title: p.Title, Section: p.Section, Text: p.Body, Score: p.Score, RankedBy: p.By})
	}
	return nil, out, nil
}
