package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/lesquoyb/bapsearch/internal/config"
	"github.com/lesquoyb/bapsearch/internal/engine"
	"github.com/lesquoyb/bapsearch/internal/events"
	"github.com/lesquoyb/bapsearch/internal/extract"
	"github.com/lesquoyb/bapsearch/internal/fetch"
	"github.com/lesquoyb/bapsearch/internal/llm"
	"github.com/lesquoyb/bapsearch/internal/llm/openai"
	"github.com/lesquoyb/bapsearch/internal/passages"
	"github.com/lesquoyb/bapsearch/internal/rank"
	"github.com/lesquoyb/bapsearch/internal/runs"
	"github.com/lesquoyb/bapsearch/internal/search"
	"github.com/lesquoyb/bapsearch/internal/store"
	"github.com/lesquoyb/bapsearch/internal/timeline"
)

// buildEngine assembles the search engine from the configuration.
func buildEngine(cfg config.Config) (*engine.Engine, *fetch.Fetcher, error) {
	extractor, err := extract.ByName(cfg.Read.Extractor)
	if err != nil {
		return nil, nil, err
	}
	generator := openai.NewGenerator(cfg.Models.Generator, nil)
	var scorer llm.Scorer
	// Passages are sized for the model that reads them: the scorer, or
	// without one the generator (each page read gets an equal share of its
	// context).
	var sizer passages.Sizer = passages.ContextShare{Generator: generator, Text: generator.TextCounter(), Pages: cfg.Read.Sources}
	if cfg.Models.Scorer.Enabled() {
		scorer = openai.NewScorer(cfg.Models.Scorer, nil)
		sizer = scorer
	}
	cheap, err := rank.Cheap(cfg.Rank.Cheap)
	if err != nil {
		return nil, nil, fmt.Errorf("rank.cheap: %w", err)
	}
	var refine rank.Ranker
	switch cfg.Rank.RefineModel(cfg.Models.Scorer) {
	case "rerank":
		refine = rank.Rerank{Scorer: scorer, Instruction: cfg.Rank.Instruction}
	case "judge":
		refine = rank.Judge{Model: generator}
	}
	fetcher := fetch.New(nil)
	provider := search.NewSearXNG(cfg.Search.SearXNGURL, cfg.Search.Engines, nil).WithWeights(cfg.Search.Weights)
	e := engine.New(provider, fetcher, extractor, sizer, engine.Config{
		Sources:        cfg.Read.Sources,
		FetchDeadline:  cfg.Read.Deadline.Duration,
		ReadStart:      cfg.Read.Start,
		Engines:        cfg.Search.Engines,
		EngineWeights:  cfg.Search.Weights,
		Instruction:    cfg.Rank.Instruction,
		Cheap:          cheap,
		Refine:         refine,
		RefineDeadline: cfg.Rank.Deadline.Duration,
	})
	return e, fetcher, nil
}

// searchStarter starts search runs. Each run gets its own page cache until
// conversations exist (block 4): then the cache belongs to the conversation.
func searchStarter(manager *runs.Manager, e *engine.Engine, fetcher *fetch.Fetcher, language string) func(context.Context, engine.SearchInput) (string, error) {
	return func(ctx context.Context, in engine.SearchInput) (string, error) {
		if in.Language == "" {
			in.Language = language
		}
		return manager.Start(ctx, "search", in, func(ctx context.Context, run *runs.Run) error {
			_, err := e.Search(ctx, run, in, fetcher.NewSession())
			return err
		})
	}
}

// runSearch runs one search from the command line, prints its events as
// they come, then its timeline.
func runSearch(args []string) error {
	flags := flag.NewFlagSet("search", flag.ContinueOnError)
	configPath := flags.String("config", configDefault(), "configuration file")
	asJSON := flags.Bool("json", false, "print raw events as JSON lines")
	language := flags.String("language", "", "search language (default: search.language)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	query := strings.TrimSpace(strings.Join(flags.Args(), " "))
	if query == "" {
		return errors.New(`usage: bapsearch search [-config path] [-json] "query"`)
	}
	cfg, err := config.Load(*configPath)
	if err != nil {
		return err
	}
	if *language == "" {
		*language = cfg.Search.Language
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	st, err := store.Open(cfg.Server.DataDir)
	if err != nil {
		return err
	}
	defer st.Close()
	bus := events.NewBus(st, logger)
	manager := runs.NewManager(bus, st, logger)
	e, fetcher, err := buildEngine(cfg)
	if err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()

	id, err := searchStarter(manager, e, fetcher, *language)(ctx, engine.SearchInput{Query: query, Language: *language})
	if err != nil {
		return err
	}
	cursor, err := bus.Subscribe(ctx, id, 0)
	if err != nil {
		return err
	}
	var all []events.Event
	printer := &eventPrinter{passages: map[string]passages.Passage{}}
	for {
		batch, err := cursor.Next(ctx)
		for _, event := range batch {
			all = append(all, event)
			if *asJSON {
				line, _ := json.Marshal(event)
				fmt.Println(string(line))
			} else {
				printer.print(all[0].At, event)
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			manager.Cancel(id)
			return err
		}
	}
	if err := manager.Shutdown(context.Background()); err != nil {
		return err
	}
	if !*asJSON {
		fmt.Println()
		timeline.Build(all).Print(os.Stdout)
		fmt.Printf("\nrun %s (bapsearch timeline %s)\n", id, id)
	}
	return nil
}

// eventPrinter writes a one-line human summary of each event; it keeps the
// passages to show the text of the best ones.
type eventPrinter struct {
	passages map[string]passages.Passage
}

func passageKey(url string, index int) string { return fmt.Sprintf("%s#%d", url, index) }

func (pr *eventPrinter) print(start time.Time, event events.Event) {
	elapsed := event.At.Sub(start).Round(time.Millisecond)
	var summary string
	switch event.Type {
	case engine.EventResultsRaw:
		var p engine.ResultsRaw
		json.Unmarshal(event.Data, &p)
		status := fmt.Sprintf("%d results", p.Engine.Results)
		if p.Engine.Error != "" {
			status = p.Engine.Error
		}
		summary = fmt.Sprintf("%-10s %s → %d fused", p.Engine.Engine, status, len(p.Results))
	case engine.EventResultsDone:
		var p engine.ResultsDone
		json.Unmarshal(event.Data, &p)
		summary = fmt.Sprintf("%d results", len(p.Results))
		for i, r := range p.Results {
			if i == 5 {
				break
			}
			summary += fmt.Sprintf("\n%26s%d. %s — %s", "", i+1, r.Title, r.URL)
		}
	case engine.EventPageFetched:
		var p engine.PageFetched
		json.Unmarshal(event.Data, &p)
		summary = fmt.Sprintf("#%d %s (%d KB, %d ms)", p.Rank, p.URL, p.Bytes/1024, p.DurationMS)
	case engine.EventPageFailed:
		var p engine.PageFailed
		json.Unmarshal(event.Data, &p)
		summary = fmt.Sprintf("#%d %s: %s", p.Rank, p.URL, p.Error)
	case engine.EventPageExtracted:
		var p engine.PageExtracted
		json.Unmarshal(event.Data, &p)
		summary = fmt.Sprintf("%s: %d blocks, %d chars (%d ms)", p.Title, p.Blocks, p.Chars, p.DurationMS)
	case engine.EventPassagesReady:
		var p engine.PassagesReady
		json.Unmarshal(event.Data, &p)
		summary = fmt.Sprintf("%s: %d passages ≤ %d tokens (%d ms)", p.URL, len(p.Passages), p.Budget, p.DurationMS)
		for _, passage := range p.Passages {
			pr.passages[passageKey(p.URL, passage.Index)] = passage
		}
	case engine.EventPassagesScored:
		var p engine.PassagesScored
		json.Unmarshal(event.Data, &p)
		summary = fmt.Sprintf("%s: %d passages (%d ms)", p.Ranker, len(p.Scores), p.DurationMS)
	case engine.EventPassagesRanked:
		var p engine.PassagesRanked
		json.Unmarshal(event.Data, &p)
		summary = fmt.Sprintf("%d passages, %d refined", len(p.Ranking), p.Refined)
		if !p.Final {
			break
		}
		summary += fmt.Sprintf(", %d not reached (final)", p.Unrefined)
		for i, ref := range p.Ranking {
			if i == 3 {
				break
			}
			text := strings.Join(strings.Fields(pr.passages[passageKey(ref.URL, ref.Index)].Body), " ")
			if runes := []rune(text); len(runes) > 140 {
				text = string(runes[:140]) + "…"
			}
			summary += fmt.Sprintf("\n%26s%d. [%s %.3f] %s#%d\n%29s%s", "", i+1, ref.By, ref.Score, ref.URL, ref.Index, "", text)
		}
	default:
		summary = string(event.Data)
		if len(summary) > 160 {
			summary = summary[:160] + "…"
		}
	}
	fmt.Printf("%7s  %-16s %s\n", elapsed, event.Type, summary)
}
