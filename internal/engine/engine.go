// Package engine runs a search end to end without any LLM: web results,
// page reading, extraction and passages, each step publishing its events as
// soon as it has something (docs/refonte.md § 6). Nothing waits for a step
// it does not need: pages are fetched while other engines still answer,
// each page is extracted and split as soon as it arrives.
package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/lesquoyb/bapsearch/internal/extract"
	"github.com/lesquoyb/bapsearch/internal/fetch"
	"github.com/lesquoyb/bapsearch/internal/passages"
	"github.com/lesquoyb/bapsearch/internal/rank"
	"github.com/lesquoyb/bapsearch/internal/search"
)

// Event types published by a search run.
const (
	EventResultsRaw     = "results.raw"     // an engine answered: fused results so far
	EventResultsDone    = "results.done"    // every engine answered or gave up
	EventPageFetched    = "page.fetched"    // a page was downloaded
	EventPageFailed     = "page.failed"     // a page could not be downloaded
	EventPageExtracted  = "page.extracted"  // its main content was extracted
	EventPageUnreadable = "page.unreadable" // it has no readable content
	EventPassagesReady  = "passages.ready"  // its passages, sized for the scorer
	EventPassagesFailed = "passages.failed" // passages could not be built
	EventPagesDone      = "pages.done"      // every page is settled
)

// Emitter publishes run events (runs.Run implements it).
type Emitter interface {
	Emit(eventType string, data any) error
}

// Config holds the few remaining knobs; every size is derived elsewhere.
type Config struct {
	// Sources is how many top results are read.
	Sources int
	// FetchDeadline bounds the whole reading batch, from its first fetch.
	FetchDeadline time.Duration
	// ReadStart is when reading starts: ReadMajority (default), ReadFirst
	// or ReadAll. Once started, the newcomers of each later answer are read
	// too, as engines reorder the list.
	ReadStart string
	// Engines and EngineWeights (unlisted: 1) are the engines searched and
	// their weight in the fusion, for ReadMajority.
	Engines       []string
	EngineWeights map[string]float64
	// Instruction is the scoring instruction passages are sized for
	// (empty: the query alone).
	Instruction string
	// Cheap orders every passage as pages arrive (default BM25).
	Cheap rank.Ranker
	// Refine, optional, rescores the head of the cheap order: the decision
	// model or the generator as judge. RefineParallel passages go per call
	// (0: as many as the ranker's server runs at once); refining stops
	// RefineDeadline after the last page is settled.
	Refine         rank.Ranker
	RefineParallel int
	RefineDeadline time.Duration
}

// Engine runs searches.
type Engine struct {
	search    search.Provider
	fetcher   *fetch.Fetcher
	extractor extract.Extractor
	sizer     passages.Sizer // nil: pages are read but not split
	cfg       Config
}

// New creates an engine. sizer sizes passages for the model they go to:
// the scorer (llm.Scorer is a Sizer), or the generator without one
// (passages.ContextShare). nil: pages are read but not split.
func New(provider search.Provider, fetcher *fetch.Fetcher, extractor extract.Extractor, sizer passages.Sizer, cfg Config) *Engine {
	return &Engine{search: provider, fetcher: fetcher, extractor: extractor, sizer: sizer, cfg: cfg}
}

// SearchInput is a search request.
type SearchInput struct {
	Query    string `json:"query"`
	Language string `json:"language,omitempty"`
	// Answer asks for a cited answer once the passages are ranked (the
	// agent's part of the run; the engine itself ignores it).
	Answer bool `json:"answer,omitempty"`
}

// Found is what a search found: the fused results and every passage read,
// in the final ranking's order.
type Found struct {
	Results  []search.Result
	Passages []RankedPassage
	Ranked   PassagesRanked
}

// Event payloads.
type (
	ResultsRaw struct {
		Engine  search.EngineReport `json:"engine"`
		Results []search.Result     `json:"results"`
	}
	ResultsDone struct {
		Engines []search.EngineReport `json:"engines"`
		Results []search.Result       `json:"results"`
	}
	PageFetched struct {
		URL        string `json:"url"`
		Rank       int    `json:"rank"`
		FinalURL   string `json:"final_url"`
		Status     int    `json:"status"`
		Bytes      int    `json:"bytes"`
		DurationMS int64  `json:"duration_ms"`
	}
	PageFailed struct {
		URL        string `json:"url"`
		Rank       int    `json:"rank"`
		Kind       string `json:"kind"`
		Status     int    `json:"status,omitempty"`
		Error      string `json:"error"`
		DurationMS int64  `json:"duration_ms"`
	}
	PageExtracted struct {
		URL       string     `json:"url"`
		Title     string     `json:"title"`
		Language  string     `json:"language,omitempty"`
		Published *time.Time `json:"published,omitempty"`
		Image     string     `json:"image,omitempty"`
		Blocks    int        `json:"blocks"`
		Chars     int        `json:"chars"`
		Extractor string     `json:"extractor"`
		// DurationMS is the extraction time alone.
		DurationMS int64 `json:"duration_ms"`
	}
	PageUnreadable struct {
		URL   string `json:"url"`
		Error string `json:"error"`
	}
	PassagesReady struct {
		URL      string             `json:"url"`
		Budget   int                `json:"budget"`
		Passages []passages.Passage `json:"passages"`
		// DurationMS is the splitting time alone (token counts included).
		DurationMS int64 `json:"duration_ms"`
	}
	PassagesFailed struct {
		URL   string `json:"url"`
		Error string `json:"error"`
	}
	PagesDone struct {
		Read      int `json:"read"`
		Failed    int `json:"failed"`
		Readable  int `json:"readable"`
		Passages  int `json:"passages"`
		Abandoned int `json:"abandoned"` // still downloading at the deadline
	}
)

// Search runs one search. session carries the conversation's page cache.
func (e *Engine) Search(ctx context.Context, run Emitter, in SearchInput, session *fetch.Session) (Found, error) {
	if strings.TrimSpace(in.Query) == "" {
		return Found{}, errors.New("empty query")
	}
	sources := e.cfg.Sources
	if sources <= 0 {
		return Found{}, fmt.Errorf("engine: sources must be positive, got %d", sources)
	}
	budget := e.startBudget(ctx, in.Query)
	ranking := newRanker(ctx, e.cfg, in.Query, run)
	defer ranking.cancel()
	r := &reader{engine: e, run: run, session: session, language: fetchLanguage(in.Language), budget: budget,
		ranking: ranking, started: map[string]bool{}}
	defer r.stopFetching()

	gate := newStartGate(e.cfg.ReadStart, e.cfg.Engines, e.cfg.EngineWeights)
	outcome, err := e.search.Search(ctx, search.Query{Text: in.Query, Language: in.Language}, func(u search.Update) {
		run.Emit(EventResultsRaw, ResultsRaw{Engine: u.Engine, Results: u.Results})
		if gate.answer(u.Engine) {
			r.readTop(ctx, u.Results, sources)
		}
	})
	run.Emit(EventResultsDone, ResultsDone{Engines: outcome.Engines, Results: outcome.Results})
	found := Found{Results: outcome.Results}
	if err != nil {
		return found, err
	}
	r.readTop(ctx, outcome.Results, sources)
	r.wg.Wait()
	run.Emit(EventPagesDone, r.summary())
	found.Ranked, found.Passages = ranking.finish()
	return found, ctx.Err()
}

// budgetResult is the passage budget, computed once per search in the
// background while the search runs.
type budgetResult struct {
	done   chan struct{}
	tokens int
	err    error
}

func (e *Engine) startBudget(ctx context.Context, query string) *budgetResult {
	b := &budgetResult{done: make(chan struct{})}
	if e.sizer == nil {
		b.err = errors.New("no passage sizer: neither a scorer nor a generator to size passages for")
		close(b.done)
		return b
	}
	go func() {
		defer close(b.done)
		count, err := e.sizer.PassageBudget(ctx, e.cfg.Instruction, query)
		b.tokens, b.err = count.Tokens, err
	}()
	return b
}

// reader fetches, extracts and splits pages as they are chosen.
type reader struct {
	engine   *Engine
	run      Emitter
	session  *fetch.Session
	language string
	budget   *budgetResult
	ranking  *ranker

	mu          sync.Mutex
	started     map[string]bool
	fetchCtx    context.Context
	cancelFetch func()
	wg          sync.WaitGroup
	stats       PagesDone
}

// readTop starts reading the top results not started yet.
func (r *reader) readTop(ctx context.Context, results []search.Result, sources int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fetchCtx == nil {
		// The deadline covers the whole batch, from the first fetch.
		r.fetchCtx, r.cancelFetch = context.WithTimeout(ctx, r.engine.cfg.FetchDeadline)
	}
	for rank, result := range results {
		if rank >= sources {
			break
		}
		key := search.Key(result.URL)
		if r.started[key] {
			continue
		}
		r.started[key] = true
		r.wg.Add(1)
		go func(rank int, url string) {
			defer r.wg.Done()
			r.read(ctx, rank+1, url)
		}(rank, result.URL)
	}
}

func (r *reader) read(ctx context.Context, rank int, url string) {
	start := time.Now()
	page, err := r.session.Fetch(r.fetchCtx, url, r.language)
	if err != nil {
		failed := PageFailed{URL: url, Rank: rank, Error: err.Error(), DurationMS: time.Since(start).Milliseconds()}
		var fetchErr *fetch.Error
		if errors.As(err, &fetchErr) {
			failed.Kind, failed.Status = string(fetchErr.Kind), fetchErr.Status
		}
		r.count(func(s *PagesDone) {
			s.Failed++
			if failed.Kind == string(fetch.KindDeadline) {
				s.Abandoned++
			}
		})
		r.run.Emit(EventPageFailed, failed)
		return
	}
	r.count(func(s *PagesDone) { s.Read++ })
	r.run.Emit(EventPageFetched, PageFetched{URL: url, Rank: rank, FinalURL: page.FinalURL, Status: page.Status,
		Bytes: len(page.Body), DurationMS: page.Duration.Milliseconds()})

	start = time.Now()
	doc, err := r.engine.extractor.Extract(page.FinalURL, page.Body)
	if err != nil {
		r.run.Emit(EventPageUnreadable, PageUnreadable{URL: url, Error: err.Error()})
		return
	}
	r.count(func(s *PagesDone) { s.Readable++ })
	doc.URL = url
	r.run.Emit(EventPageExtracted, PageExtracted{URL: url, Title: doc.Title, Language: doc.Language,
		Published: doc.Published, Image: doc.Image, Blocks: len(doc.Blocks), Chars: len(doc.Text()),
		Extractor: doc.Extractor, DurationMS: time.Since(start).Milliseconds()})

	select {
	case <-r.budget.done:
	case <-ctx.Done():
		return
	}
	if r.budget.err != nil {
		r.run.Emit(EventPassagesFailed, PassagesFailed{URL: url, Error: r.budget.err.Error()})
		return
	}
	start = time.Now()
	split, err := passages.Split(ctx, doc, r.budget.tokens, r.engine.sizer)
	if err != nil {
		r.run.Emit(EventPassagesFailed, PassagesFailed{URL: url, Error: err.Error()})
		return
	}
	r.count(func(s *PagesDone) { s.Passages += len(split) })
	r.run.Emit(EventPassagesReady, PassagesReady{URL: url, Budget: r.budget.tokens, Passages: split,
		DurationMS: time.Since(start).Milliseconds()})
	r.ranking.add(ctx, split)
}

func (r *reader) stopFetching() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cancelFetch != nil {
		r.cancelFetch()
	}
}

func (r *reader) count(update func(*PagesDone)) {
	r.mu.Lock()
	update(&r.stats)
	r.mu.Unlock()
}

func (r *reader) summary() PagesDone {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stats
}

// fetchLanguage turns a SearXNG language ("fr-FR", "auto") into a fetch
// Accept-Language hint.
func fetchLanguage(language string) string {
	if language == "auto" || language == "all" {
		return ""
	}
	return language
}

// Warm discovers, ahead of the first search, what passage sizing needs from
// the model servers (context windows, the scorer's input limit, which is
// probed with a real request): the first search then does not pay for it.
func (e *Engine) Warm(ctx context.Context) error {
	if e.sizer == nil {
		return nil
	}
	_, err := e.sizer.PassageBudget(ctx, e.cfg.Instruction, "warm up")
	return err
}
