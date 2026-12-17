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
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/lesquoyb/bapsearch/internal/agent"
	"github.com/lesquoyb/bapsearch/internal/config"
	"github.com/lesquoyb/bapsearch/internal/engine"
	"github.com/lesquoyb/bapsearch/internal/events"
	"github.com/lesquoyb/bapsearch/internal/extract"
	"github.com/lesquoyb/bapsearch/internal/fetch"
	"github.com/lesquoyb/bapsearch/internal/llm"
	"github.com/lesquoyb/bapsearch/internal/llm/openai"
	"github.com/lesquoyb/bapsearch/internal/passages"
	"github.com/lesquoyb/bapsearch/internal/rank"
	"github.com/lesquoyb/bapsearch/internal/research"
	"github.com/lesquoyb/bapsearch/internal/runs"
	"github.com/lesquoyb/bapsearch/internal/search"
	"github.com/lesquoyb/bapsearch/internal/store"
	"github.com/lesquoyb/bapsearch/internal/timeline"
)

// app is what searches, answers and researches run on.
type app struct {
	engine      *engine.Engine
	fetcher     *fetch.Fetcher
	answerer    *agent.Agent
	researcher  *research.Researcher
	language    string
	model       string
	scorerModel string
	base        *app
	listModels  func(context.Context) ([]llm.ModelOption, error)
	variant     func(string, string) *app
	defaultApp  func() *app
	// reformulator writes other queries when a search leaves nothing to
	// answer from (search.reformulate = "fallback"); nil: off.
	reformulator engine.Reformulator
}

// buildApp assembles the search engine, the agent that answers from it and
// the advanced mode.
func buildApp(cfg config.Config) (*app, error) {
	extractor, err := extract.ByName(cfg.Read.Extractor)
	if err != nil {
		return nil, err
	}
	var scorer llm.Scorer
	if cfg.Models.Scorer.Enabled() {
		scorer = openai.NewScorer(cfg.Models.Scorer, nil)
	}
	cheap, err := rank.Cheap(cfg.Rank.Cheap)
	if err != nil {
		return nil, fmt.Errorf("rank.cheap: %w", err)
	}
	refineMode := cfg.Rank.RefineModel(cfg.Models.Scorer)
	generator := newGenerator(cfg.Models.Generator)
	if refineMode == "judge" && generator.Judge == nil {
		return nil, fmt.Errorf("rank.refine = \"judge\": the %s generator cannot answer yes/no with probabilities", cfg.Models.Generator.Provider)
	}
	fetcher := fetch.New(nil, cfg.Read.AllowPrivate)
	provider := search.NewSearXNG(cfg.Search.SearXNGURL, cfg.Search.Engines, nil).WithWeights(cfg.Search.Weights)
	newEngine := func(model generatorModel) *engine.Engine {
		// With a scorer, passage sizes and reranking stay independent of the generator.
		var sizer passages.Sizer = passages.ContextShare{Generator: model, Text: model.Text, Pages: cfg.Read.Sources}
		if scorer != nil {
			sizer = scorer
		}
		var refine rank.Ranker
		switch refineMode {
		case "rerank":
			refine = rank.Rerank{Scorer: scorer, Instruction: cfg.Rank.Instruction}
		case "judge":
			refine = rank.Judge{Model: model.Judge}
		}
		return engine.New(provider, fetcher, extractor, sizer, engine.Config{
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
	}
	newApp := func(id string, model generatorModel, e *engine.Engine) *app {
		answerer := agent.New(model, model.Text, agent.Config{
			Passages: cfg.Answer.Passages,
			Sources:  cfg.Read.Sources,
			Coverage: cfg.Answer.Coverage,
			Deadline: cfg.Answer.Deadline.Duration,
		})
		synthesis := answerer.WithDeadline(cfg.Research.AnswerDeadline.Duration)
		researcher := research.New(model, e, synthesis, fetcher.NewSession, e.RefineParallel, research.Config{
			Rounds:   cfg.Research.Rounds,
			Deadline: cfg.Research.Deadline.Duration,
			Parallel: cfg.Research.Parallel,
		})
		a := &app{engine: e, fetcher: fetcher, answerer: answerer, researcher: researcher, language: cfg.Search.Language, model: id, scorerModel: cfg.Models.Scorer.Model}
		if cfg.Search.Reformulate == "fallback" {
			a.reformulator = answerer
		}
		return a
	}

	e := newEngine(generator)
	a := newApp(cfg.Models.Generator.Model, generator, e)
	a.listModels = generator.ListModels
	a.variant = func(id, effort string) *app {
		endpoint := cfg.Models.Generator
		endpoint.Model = id
		// A manually configured context size belongs to the configured model.
		if id != a.model {
			endpoint.ContextTokens = 0
		}
		if effort != "" {
			setReasoningEffort(&endpoint, effort)
		}
		model := newGenerator(endpoint)
		selectedEngine := e
		if scorer == nil || refineMode == "judge" {
			selectedEngine = newEngine(model)
		}
		selected := newApp(id, model, selectedEngine)
		selected.base = a
		return selected
	}
	return a, nil
}

func (a *app) models(ctx context.Context) ([]llm.ModelOption, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	models, err := a.listModels(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", llm.ErrModelListUnavailable, err)
	}
	valid := make([]llm.ModelOption, 0, len(models))
	seen := make(map[string]bool, len(models))
	for _, model := range models {
		if model.ID == "" || seen[model.ID] {
			continue
		}
		seen[model.ID] = true
		valid = append(valid, model)
	}
	slices.SortFunc(valid, func(a, b llm.ModelOption) int { return strings.Compare(a.ID, b.ID) })
	return valid, nil
}

func (a *app) forModel(ctx context.Context, id string) (*app, error) {
	current := a.currentDefault()
	if id == "" || id == current.model {
		return current, nil
	}
	if current.base != nil {
		current = current.base
	}
	if id == current.model {
		return current, nil
	}
	if err := current.checkModel(ctx, id); err != nil {
		return nil, err
	}
	return current.variant(id, ""), nil
}

func (a *app) currentDefault() *app {
	if a.defaultApp != nil {
		return a.defaultApp()
	}
	return a
}

func (a *app) checkModel(ctx context.Context, id string) error {
	models, err := a.models(ctx)
	if err != nil {
		return err
	}
	for _, model := range models {
		if model.ID == id {
			return nil
		}
	}
	return llm.ErrUnknownModel
}

// searchStarter starts search runs. Each run gets its own page cache.
// A search asked to answer (in.Answer) goes on to the agent once its
// passages are ranked.
func (a *app) searchStarter(manager *runs.Manager) func(context.Context, engine.SearchInput) (string, error) {
	return func(ctx context.Context, in engine.SearchInput) (string, error) {
		selected, err := a.forModel(ctx, in.Model)
		if err != nil {
			return "", err
		}
		in.Model = selected.model
		if in.Language == "" {
			in.Language = a.language
		}
		return manager.Start(ctx, "search", in, func(ctx context.Context, run *runs.Run) error {
			// Reading and ranking end when the user asks for an answer with
			// what was found (runs.Gathering): it is kept and answered from.
			gathering := runs.Gathering(ctx)
			found, err := selected.engine.SearchOrReformulate(gathering, run, in, selected.fetcher.NewSession(), selected.reformulator)
			if err != nil && ctx.Err() == nil && errors.Is(context.Cause(gathering), runs.ErrConcluded) {
				err = nil
			}
			if err != nil || !in.Answer {
				return err
			}
			return selected.answerer.Answer(ctx, run, in.Query, found)
		})
	}
}

// researchStarter starts advanced-mode runs.
func (a *app) researchStarter(manager *runs.Manager) func(context.Context, research.Input) (string, error) {
	return func(ctx context.Context, in research.Input) (string, error) {
		selected, err := a.forModel(ctx, in.Model)
		if err != nil {
			return "", err
		}
		in.Model = selected.model
		if in.Language == "" {
			in.Language = a.language
		}
		return manager.Start(ctx, "research", in, func(ctx context.Context, run *runs.Run) error {
			return selected.researcher.Run(ctx, run, in)
		})
	}
}

// runSearch runs one search (or research, for the advanced mode) from the
// command line, prints its events as they come, then its timeline.
func runSearch(args []string, name string) error {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	configPath := flags.String("config", configDefault(), "configuration file")
	asJSON := flags.Bool("json", false, "print raw events as JSON lines")
	answer := flags.Bool("answer", name != "search", "write a cited answer from the passages")
	language := flags.String("language", "", "search language (default: search.language)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	query := strings.TrimSpace(strings.Join(flags.Args(), " "))
	if query == "" {
		return fmt.Errorf(`usage: bapsearch %s [-config path] [-json] [-answer] "query"`, name)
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
	a, err := buildApp(cfg)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// The first Ctrl+C during a run stops the searching and reading: what
	// was found is kept and the answer is written from it. Before the run,
	// or the second time, it cancels.
	var running atomic.Pointer[string]
	interrupts := make(chan os.Signal, 1)
	signal.Notify(interrupts, os.Interrupt)
	defer signal.Stop(interrupts)
	go func() {
		concluded := false
		for {
			select {
			case <-interrupts:
			case <-ctx.Done():
				return
			}
			if id := running.Load(); id != nil && !concluded {
				concluded = true
				fmt.Fprintln(os.Stderr, "\nstopping the search: what was found is kept (Ctrl+C again to cancel)")
				manager.Conclude(*id)
				continue
			}
			cancel()
			return
		}
	}()
	// As serve does at startup: sizing and the refining ranker's
	// parallelism are measured before the run, outside its timeline.
	if report, err := a.engine.Warm(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "warm-up failed (run bapsearch check):", err)
	} else if r := report.Refine; r != nil && !*asJSON {
		fmt.Printf("refining: %d slot(s), one passage %d ms, %d at once %d ms → %d at a time\n",
			r.Slots, r.One.Milliseconds(), r.Slots, r.Together.Milliseconds(), r.Chosen)
	}
	// The reading speed announces the wait for the answer (and bounds it
	// with answer.deadline); only a local server reports it.
	if *answer && cfg.Models.Generator.Provider == "openai" {
		if rate, err := a.answerer.Warm(ctx); err != nil {
			fmt.Fprintln(os.Stderr, "generator warm-up failed (run bapsearch check):", err)
		} else if !*asJSON && cfg.Answer.Deadline.Duration > 0 {
			fmt.Printf("generator reads %.0f tokens/s: %s of reading is about %.0f tokens\n", rate, cfg.Answer.Deadline.Duration, rate*cfg.Answer.Deadline.Seconds())
		} else if !*asJSON {
			fmt.Printf("generator reads %.0f tokens/s\n", rate)
		}
	}

	var id string
	if name == "research" {
		id, err = a.researchStarter(manager)(ctx, research.Input{Query: query, Language: *language})
	} else {
		id, err = a.searchStarter(manager)(ctx, engine.SearchInput{Query: query, Language: *language, Answer: *answer})
	}
	if err != nil {
		return err
	}
	running.Store(&id)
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
	// streaming is true while answer deltas are being printed inline.
	streaming bool
}

func passageKey(url string, index int) string { return fmt.Sprintf("%s#%d", url, index) }

func (pr *eventPrinter) print(start time.Time, event events.Event) {
	elapsed := event.At.Sub(start).Round(time.Millisecond)
	if event.Type == agent.EventAnswerDelta {
		var p agent.AnswerDelta
		json.Unmarshal(event.Data, &p)
		if !pr.streaming {
			fmt.Printf("%7s  %-16s ", elapsed, "answer")
			pr.streaming = true
		}
		fmt.Print(p.Text)
		return
	}
	if event.Type == agent.EventAnswerCitation {
		return // listed with answer.done
	}
	if pr.streaming {
		fmt.Println()
		pr.streaming = false
	}
	// A sub-search of the advanced mode: its ranking is worth a line, the
	// rest is in the journal.
	if sub, ok := strings.CutPrefix(event.Type, research.SubPrefix); ok {
		var p struct {
			Sub  int             `json:"sub"`
			Data json.RawMessage `json:"data"`
		}
		json.Unmarshal(event.Data, &p)
		switch sub {
		case engine.EventResultsDone, engine.EventPagesDone:
		case engine.EventPassagesRanked:
			var r engine.PassagesRanked
			if json.Unmarshal(p.Data, &r) != nil || !r.Final {
				return
			}
		default:
			return
		}
		data := string(p.Data)
		if len(data) > 120 {
			data = data[:120] + "…"
		}
		fmt.Printf("%7s  %-16s %d: %s\n", elapsed, event.Type, p.Sub, data)
		return
	}
	var summary string
	switch event.Type {
	case research.EventPlan:
		var p research.Plan
		json.Unmarshal(event.Data, &p)
		summary = fmt.Sprintf("%d sub-questions by %s (%d ms)", len(p.Subquestions), p.By, p.DurationMS)
		if p.Reason != "" {
			summary += " — " + p.Reason
		}
		for _, s := range p.Subquestions {
			summary += fmt.Sprintf("\n%26s%d. %s  [%s]", "", s.ID, s.Question, s.Query)
		}
	case research.EventSubquestion:
		var p research.Subquestion
		json.Unmarshal(event.Data, &p)
		summary = fmt.Sprintf("%d %s (round %d, query %q, %d passages, %d relevant)", p.ID, p.State, p.Round, p.Query, p.Passages, p.Relevant)
		if p.Error != "" {
			summary += ": " + p.Error
		}
	case research.EventDone:
		var p research.Done
		json.Unmarshal(event.Data, &p)
		summary = fmt.Sprintf("stopped: %s after %d round(s), %d answered, %d partly, %d not; %d passages for the answer (%d ms)",
			p.Stopped, p.Rounds, p.Answered, p.Partly, p.Unanswered, p.Passages, p.DurationMS)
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
	case engine.EventReformulating:
		var p engine.Reformulating
		json.Unmarshal(event.Data, &p)
		summary = "the question as typed leaves nothing to answer from (" + p.Reason + "): writing other queries"
	case engine.EventReformulated:
		var p engine.Reformulated
		json.Unmarshal(event.Data, &p)
		if p.Error != "" {
			summary = fmt.Sprintf("no other query (%d ms): %s", p.DurationMS, p.Error)
		} else {
			summary = fmt.Sprintf("searching %q (%d ms)", p.Queries, p.DurationMS)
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
	case agent.EventBudget:
		var p agent.Budget
		json.Unmarshal(event.Data, &p)
		summary = fmt.Sprintf("%d sources given (%s), prompt %d of %d tokens, %d kept for the answer; left out: %d irrelevant, %d unjudged, %d no room, %d no time",
			len(p.Sources), p.Mode, p.PromptTokens, p.ContextTokens, p.ReserveTokens, p.Irrelevant, p.Unjudged, p.NoRoom, p.NoTime)
		if p.ReadTokensPerS > 0 {
			summary += fmt.Sprintf(" (%d tokens to read at %.0f/s)", p.ReadTokens, p.ReadTokensPerS)
		}
		if p.ModeReason != "" {
			summary += " (" + p.ModeReason + ")"
		}
		for _, s := range p.Sources {
			summary += fmt.Sprintf("\n%26s[%d] %s#%d (%s %.3f, %d tokens)", "", s.N, s.URL, s.Index, s.By, s.Score, s.Tokens)
		}
	case agent.EventAnswerDone:
		var p agent.AnswerDone
		json.Unmarshal(event.Data, &p)
		summary = fmt.Sprintf("first token %d ms, %d ms, %d+%d tokens, cited %v", p.FirstTokenMS, p.DurationMS, p.PromptTokens, p.CompletionTokens, p.Cited)
		if len(p.Invalid) > 0 {
			summary += fmt.Sprintf(", INVALID %v", p.Invalid)
		}
		if p.FinishReason != "" && p.FinishReason != "stop" {
			summary += ", finish " + p.FinishReason
		}
	default:
		summary = string(event.Data)
		if len(summary) > 160 {
			summary = summary[:160] + "…"
		}
	}
	fmt.Printf("%7s  %-16s %s\n", elapsed, event.Type, summary)
}
