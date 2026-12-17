// Package mcpserver exposes bapsearch to MCP clients (Claude Code, other
// agents) over Streamable HTTP: search the web and get ranked passages,
// read a page, find the passages of a page that answer a question, get a
// cited answer, or research a question in depth.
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

	"github.com/lesquoyb/bapsearch/internal/agent"
	"github.com/lesquoyb/bapsearch/internal/engine"
	"github.com/lesquoyb/bapsearch/internal/events"
	"github.com/lesquoyb/bapsearch/internal/fetch"
	"github.com/lesquoyb/bapsearch/internal/passages"
	"github.com/lesquoyb/bapsearch/internal/research"
	"github.com/lesquoyb/bapsearch/internal/runs"
	"github.com/lesquoyb/bapsearch/internal/search"
)

// Deps is what the tools need.
type Deps struct {
	Engine  func() *engine.Engine
	Fetcher *fetch.Fetcher
	// Start starts a search run and returns its id; Bus delivers its events.
	Start func(ctx context.Context, in engine.SearchInput) (string, error)
	// Research starts an advanced-mode run (nil: no deep_research tool).
	Research func(ctx context.Context, in research.Input) (string, error)
	Bus      *events.Bus
	// Cancel cancels a run (when the client gives up); Conclude asks it to
	// answer with what it found (deep_research's minutes).
	Cancel   func(runID string) bool
	Conclude func(runID string) bool
	// Sources is how many pages a search reads (read.sources): the default
	// number of results and, without a refining model, of passages returned.
	Sources int
}

// New builds the MCP server and its tools.
func New(d Deps, version string) *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: "bapsearch", Title: "bapsearch web search", Version: version}, nil)
	server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if extra := req.GetExtra(); extra != nil && extra.TokenInfo != nil {
				if user, ok := extra.TokenInfo.Extra["account"].(string); ok {
					ctx = runs.WithUser(ctx, user)
				}
			}
			return next(ctx, method, req)
		}
	})
	t := tools{d}
	mcp.AddTool(server, &mcp.Tool{
		Name: "search",
		Description: "Search the web and read the top pages. Returns the results read and the passages of those pages " +
			"that best answer the query, ranked (each with its URL, so it can be cited). Use read_page for a whole page, " +
			"find_passages to dig into one page. Every page is waited for: minutes returns what was found after that long.",
	}, t.search)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "read_page",
		Description: "Fetch a web page and return its main content as Markdown-like text (headings, lists, tables), without menus or ads.",
	}, t.readPage)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "find_passages",
		Description: "Fetch a web page and return its passages ranked by how well they answer the query.",
	}, t.findPassages)
	mcp.AddTool(server, &mcp.Tool{
		Name: "answer",
		Description: "Search the web and answer the question from the pages read, citing them as [n] (the sources are listed). " +
			"Says so when no page answers. Slower than search: a local model writes the answer. Every page is waited for: " +
			"minutes answers from what was found after that long.",
	}, t.answer)
	if d.Research != nil {
		mcp.AddTool(server, &mcp.Tool{
			Name: "deep_research",
			Description: "Research a question in depth: it is broken into sub-questions, each is searched (again with new words " +
				"when the pages found do not answer it), then one answer citing the sources is written. It goes on until every " +
				"part is answered, which can take long: minutes stops the searching after that long and writes the answer " +
				"from what was found. Use it for questions with several parts, or when answer says the pages do not answer.",
		}, t.deepResearch)
	}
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
	Query    string  `json:"query" jsonschema:"the question or keywords"`
	Language string  `json:"language,omitempty" jsonschema:"search language such as fr or en-US (default: the server's)"`
	Limit    int     `json:"limit,omitempty" jsonschema:"how many passages to return (default: those the decision model verified, else one per page read)"`
	Minutes  float64 `json:"minutes,omitempty" jsonschema:"stop reading and ranking after this many minutes and return what was found (default: no bound, every page is waited for)"`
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
	if in.Minutes < 0 {
		return nil, SearchOutput{}, errors.New("minutes must not be negative")
	}
	runID, err := t.d.Start(ctx, engine.SearchInput{Query: in.Query, Language: in.Language})
	if err != nil {
		return nil, SearchOutput{}, err
	}
	defer t.concludeAfter(runID, in.Minutes)()
	out := SearchOutput{RunID: runID}
	byKey := map[string]passages.Passage{}
	// The simple mode's fallback searches a second time with other words
	// (engine.EventReformulated): each search's results and final ranking
	// count, the latest first (the earlier ones were not worth answering
	// from).
	var results []search.Result
	var finals []engine.PassagesRanked
	searches := 0
	err = t.follow(ctx, nil, runID, func(event events.Event) {
		switch event.Type {
		case engine.EventResultsDone:
			var p engine.ResultsDone
			if json.Unmarshal(event.Data, &p) == nil {
				searches++
				results = mergeResults(p.Results, results)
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
				finals = append([]engine.PassagesRanked{p}, finals...)
			}
		}
	})
	if err != nil {
		return nil, out, err
	}
	for i, r := range results {
		if i == t.d.Sources*max(searches, 1) {
			break
		}
		out.Results = append(out.Results, Result{Title: r.Title, URL: r.URL, Snippet: r.Snippet, Engines: r.Engines})
	}
	if len(finals) == 0 {
		return nil, out, nil
	}
	final := &engine.PassagesRanked{Final: true}
	for _, ranked := range finals {
		final.Ranking = append(final.Ranking, ranked.Ranking...)
		final.Refined += ranked.Refined
		final.Unrefined += ranked.Unrefined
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

// mergeResults keeps first's results, then those of then not in first.
func mergeResults(first, then []search.Result) []search.Result {
	out := append([]search.Result{}, first...)
	seen := map[string]bool{}
	for _, r := range first {
		seen[search.Key(r.URL)] = true
	}
	for _, r := range then {
		if k := search.Key(r.URL); !seen[k] {
			seen[k] = true
			out = append(out, r)
		}
	}
	return out
}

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
	doc, err := t.d.Engine().ReadPage(ctx, t.d.Fetcher.NewSession(), in.URL, in.Language)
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
	e := t.d.Engine()
	doc, err := e.ReadPage(ctx, t.d.Fetcher.NewSession(), in.URL, in.Language)
	if err != nil {
		return nil, FindPassagesOutput{}, err
	}
	ranked, final, err := e.RankPage(ctx, doc, in.Query)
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

// follow reads a run's events until it ends, passing each to onEvent and,
// when the client asked for progress, telling it what the run is doing. It
// cancels the run if the client gives up, and returns the run's failure.
func (t tools) follow(ctx context.Context, req *mcp.CallToolRequest, runID string, onEvent func(events.Event)) error {
	cursor, err := t.d.Bus.Subscribe(ctx, runID, 0)
	if err != nil {
		return err
	}
	var token any
	if req != nil && req.Params != nil {
		token = req.Params.GetProgressToken()
	}
	progress := 0.0
	var runErr string
	for {
		batch, err := cursor.Next(ctx)
		for _, event := range batch {
			onEvent(event)
			switch event.Type {
			case events.RunFailed, events.RunCancelled:
				var p struct {
					Error string `json:"error"`
				}
				json.Unmarshal(event.Data, &p)
				runErr = event.Type + ": " + p.Error
			}
			if token != nil {
				if message := progressMessage(event); message != "" {
					progress++
					req.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{ProgressToken: token, Message: message, Progress: progress})
				}
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			// The client gave up: so does the run.
			t.d.Cancel(runID)
			return err
		}
	}
	if runErr != "" {
		return errors.New(runErr)
	}
	return nil
}

// progressMessage says in a few words what an event means for the client
// waiting on the run ("" for events not worth a notification).
func progressMessage(event events.Event) string {
	switch event.Type {
	case engine.EventResultsDone:
		return "search results in, reading the top pages"
	case engine.EventPagesDone:
		return "pages read, ranking passages"
	case engine.EventReformulating:
		return "nothing to answer from with the question as typed, writing other queries"
	case engine.EventReformulated:
		var p engine.Reformulated
		json.Unmarshal(event.Data, &p)
		if p.Error != "" {
			return "no other query: " + p.Error
		}
		return fmt.Sprintf("searching %q", p.Queries)
	case agent.EventBudget:
		return "the model is reading the sources"
	case agent.EventAnswerDone:
		return "answer written"
	case research.EventPlan:
		var p research.Plan
		json.Unmarshal(event.Data, &p)
		return fmt.Sprintf("%d sub-question(s) to search", len(p.Subquestions))
	case research.EventSubquestion:
		var p research.Subquestion
		json.Unmarshal(event.Data, &p)
		if p.State == research.StatePending {
			return ""
		}
		return fmt.Sprintf("sub-question %d %s: %s", p.ID, p.State, p.Question)
	case research.EventDone:
		return "searching done, writing the answer"
	}
	return ""
}

type AnswerInput struct {
	Query    string  `json:"query" jsonschema:"the question"`
	Language string  `json:"language,omitempty" jsonschema:"search language such as fr or en-US (default: the server's)"`
	Minutes  float64 `json:"minutes,omitempty" jsonschema:"stop reading and ranking after this many minutes and answer from what was found (default: no bound, every page is waited for)"`
}

// Source is a passage the answer could cite as [N].
type Source struct {
	N       int      `json:"n"`
	URL     string   `json:"url"`
	Title   string   `json:"title"`
	Section []string `json:"section,omitempty"`
	Cited   bool     `json:"cited"`
}

type Subquestion struct {
	Question string   `json:"question"`
	State    string   `json:"state"`
	Queries  []string `json:"queries"`
}

type AnswerOutput struct {
	RunID string `json:"run_id"`
	// Answer cites Sources as [n]; empty when NoAnswer says why there is
	// none.
	Answer   string   `json:"answer,omitempty"`
	Sources  []Source `json:"sources,omitempty"`
	NoAnswer string   `json:"no_answer,omitempty"`
	// Coverage is the check of the answer: "yes", "partly" or "no" (empty:
	// not checked), and what is Missing.
	Coverage string `json:"coverage,omitempty"`
	Missing  string `json:"missing,omitempty"`
	// Sub-questions and why the search stopped (deep_research).
	Subquestions []Subquestion `json:"subquestions,omitempty"`
	Stopped      string        `json:"stopped,omitempty"`
}

func (t tools) answer(ctx context.Context, req *mcp.CallToolRequest, in AnswerInput) (*mcp.CallToolResult, AnswerOutput, error) {
	if in.Minutes < 0 {
		return nil, AnswerOutput{}, errors.New("minutes must not be negative")
	}
	runID, err := t.d.Start(ctx, engine.SearchInput{Query: in.Query, Language: in.Language, Answer: true})
	if err != nil {
		return nil, AnswerOutput{}, err
	}
	defer t.concludeAfter(runID, in.Minutes)()
	out, err := t.collectAnswer(ctx, req, runID)
	return nil, out, err
}

// ResearchInput is deep_research's input.
type ResearchInput struct {
	Query    string  `json:"query" jsonschema:"the question"`
	Language string  `json:"language,omitempty" jsonschema:"search language such as fr or en-US (default: the server's)"`
	Minutes  float64 `json:"minutes,omitempty" jsonschema:"stop searching after this many minutes and answer from what was found (default: no bound, the search goes to the end)"`
}

func (t tools) deepResearch(ctx context.Context, req *mcp.CallToolRequest, in ResearchInput) (*mcp.CallToolResult, AnswerOutput, error) {
	if in.Minutes < 0 {
		return nil, AnswerOutput{}, errors.New("minutes must not be negative")
	}
	runID, err := t.d.Research(ctx, research.Input{Query: in.Query, Language: in.Language})
	if err != nil {
		return nil, AnswerOutput{}, err
	}
	defer t.concludeAfter(runID, in.Minutes)()
	out, err := t.collectAnswer(ctx, req, runID)
	return nil, out, err
}

// concludeAfter asks the run to answer with what it found once minutes
// have passed (0: never): an MCP client has no button. Call the returned
// function when the run is followed to its end.
func (t tools) concludeAfter(runID string, minutes float64) func() {
	if minutes <= 0 || t.d.Conclude == nil {
		return func() {}
	}
	timer := time.AfterFunc(time.Duration(minutes*float64(time.Minute)), func() { t.d.Conclude(runID) })
	return func() { timer.Stop() }
}

// collectAnswer follows a run to its end and gathers its answer.
func (t tools) collectAnswer(ctx context.Context, req *mcp.CallToolRequest, runID string) (AnswerOutput, error) {
	out := AnswerOutput{RunID: runID}
	var subs []research.Subquestion
	var cited []int
	err := t.follow(ctx, req, runID, func(event events.Event) {
		switch event.Type {
		case agent.EventBudget:
			var p agent.Budget
			if json.Unmarshal(event.Data, &p) == nil {
				out.Sources = out.Sources[:0]
				for _, s := range p.Sources {
					out.Sources = append(out.Sources, Source{N: s.N, URL: s.URL, Title: s.Title, Section: s.Section})
				}
			}
		case agent.EventAnswerDone:
			var p agent.AnswerDone
			if json.Unmarshal(event.Data, &p) == nil {
				out.Answer, cited = p.Text, p.Cited
			}
		case agent.EventAnswerNone:
			var p agent.AnswerNone
			if json.Unmarshal(event.Data, &p) == nil {
				out.NoAnswer = p.Reason
			}
		case agent.EventCoverageChecked:
			var p agent.CoverageChecked
			if json.Unmarshal(event.Data, &p) == nil {
				out.Coverage, out.Missing = p.Answered, p.Missing
			}
		case research.EventPlan:
			var p research.Plan
			if json.Unmarshal(event.Data, &p) == nil {
				subs = p.Subquestions
			}
		case research.EventSubquestion:
			var p research.Subquestion
			if json.Unmarshal(event.Data, &p) == nil {
				for i := range subs {
					if subs[i].ID == p.ID {
						subs[i] = p
					}
				}
			}
		case research.EventDone:
			var p research.Done
			if json.Unmarshal(event.Data, &p) == nil {
				out.Stopped = p.Stopped
			}
		}
	})
	for _, n := range cited {
		for i := range out.Sources {
			if out.Sources[i].N == n {
				out.Sources[i].Cited = true
			}
		}
	}
	for _, s := range subs {
		out.Subquestions = append(out.Subquestions, Subquestion{Question: s.Question, State: s.State, Queries: s.Queries})
	}
	return out, err
}
