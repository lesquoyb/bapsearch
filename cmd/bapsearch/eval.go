package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"time"

	"github.com/lesquoyb/bapsearch/internal/agent"
	"github.com/lesquoyb/bapsearch/internal/config"
	"github.com/lesquoyb/bapsearch/internal/eval"
	"github.com/lesquoyb/bapsearch/internal/extract"
	"github.com/lesquoyb/bapsearch/internal/fetch"
	"github.com/lesquoyb/bapsearch/internal/llm/openai"
	"github.com/lesquoyb/bapsearch/internal/passages"
	"github.com/lesquoyb/bapsearch/internal/rank"
	"github.com/lesquoyb/bapsearch/internal/search"
)

func runEval(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: bapsearch eval engines [flags]")
	}
	switch args[0] {
	case "engines":
		return evalEngines(args[1:])
	case "corpus":
		return evalCorpus(args[1:])
	case "extract":
		return evalExtract(args[1:])
	case "passages":
		return evalPassages(args[1:])
	case "rank":
		return evalRank(args[1:])
	case "results":
		return evalResults(args[1:])
	case "reformulate":
		return evalReformulate(args[1:])
	case "answer":
		return evalAnswer(args[1:])
	default:
		return errors.New("unknown eval " + args[0] + " (want: engines, corpus, extract, passages, rank, results, answer, reformulate)")
	}
}

func evalEngines(args []string) error {
	flags := flag.NewFlagSet("eval engines", flag.ContinueOnError)
	configPath := flags.String("config", configDefault(), "configuration file")
	engines := flags.String("engines", "", "comma-separated engines to measure (default: search.engines)")
	questionsPath := flags.String("questions", "eval/questions.jsonl", "evaluation set")
	pause := flags.Duration("pause", time.Second, "pause between questions")
	if err := flags.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load(*configPath)
	if err != nil {
		return err
	}
	list := cfg.Search.Engines
	if *engines != "" {
		list = strings.Split(*engines, ",")
	}
	questions, err := eval.Load(*questionsPath)
	if err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	provider := search.NewSearXNG(cfg.Search.SearXNGURL, list, nil)
	study, err := eval.MeasureEngines(ctx, provider, questions, *pause, os.Stdout)
	study.Print(os.Stdout)
	return err
}

func evalCorpus(args []string) error {
	flags := flag.NewFlagSet("eval corpus", flag.ContinueOnError)
	configPath := flags.String("config", configDefault(), "configuration file")
	questionsPath := flags.String("questions", "eval/questions.jsonl", "evaluation set")
	dir := flags.String("dir", "data/eval-corpus", "corpus directory (pages + manifest.jsonl)")
	top := flags.Int("top", 8, "results fetched per question")
	deadline := flags.Duration("deadline", 15*time.Second, "fetch deadline per question (generous: shorter ones are computed from the manifest)")
	pause := flags.Duration("pause", 3*time.Second, "pause between questions")
	reportOnly := flags.Bool("report", false, "only report on an existing corpus")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if !*reportOnly {
		cfg, err := config.Load(*configPath)
		if err != nil {
			return err
		}
		questions, err := eval.Load(*questionsPath)
		if err != nil {
			return err
		}
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
		defer cancel()
		provider := search.NewSearXNG(cfg.Search.SearXNGURL, cfg.Search.Engines, nil)
		if err := eval.BuildCorpus(ctx, provider, fetch.New(nil, cfg.Read.AllowPrivate), questions, *top, *deadline, *pause, *dir, os.Stdout); err != nil {
			return err
		}
	}
	pages, err := eval.LoadCorpus(*dir)
	if err != nil {
		return err
	}
	eval.FetchReport(pages, []time.Duration{time.Second, 2 * time.Second, 3 * time.Second, 5 * time.Second, 10 * time.Second}, os.Stdout)
	return nil
}

func evalExtract(args []string) error {
	flags := flag.NewFlagSet("eval extract", flag.ContinueOnError)
	questionsPath := flags.String("questions", "eval/questions.jsonl", "evaluation set")
	dir := flags.String("dir", "data/eval-corpus", "corpus directory")
	names := flags.String("extractors", strings.Join(extract.Names(), ","), "extractors to compare")
	if err := flags.Parse(args); err != nil {
		return err
	}
	questions, err := eval.Load(*questionsPath)
	if err != nil {
		return err
	}
	pages, err := eval.LoadCorpus(*dir)
	if err != nil {
		return err
	}
	var extractors []extract.Extractor
	for _, name := range strings.Split(*names, ",") {
		e, err := extract.ByName(strings.TrimSpace(name))
		if err != nil {
			return err
		}
		extractors = append(extractors, e)
	}
	stats, err := eval.MeasureExtractors(*dir, pages, questions, extractors)
	if err != nil {
		return err
	}
	eval.PrintExtractors(stats, os.Stdout)
	return nil
}

func evalPassages(args []string) error {
	flags := flag.NewFlagSet("eval passages", flag.ContinueOnError)
	configPath := flags.String("config", configDefault(), "configuration file (the scorer is used)")
	questionsPath := flags.String("questions", "eval/questions.jsonl", "evaluation set")
	dir := flags.String("dir", "data/eval-corpus", "corpus directory")
	extractorName := flags.String("extractor", "trafilatura", "extractor")
	instruction := flags.String("instruction", "", "scoring instruction (empty: the question alone)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load(*configPath)
	if err != nil {
		return err
	}
	if !cfg.Models.Scorer.Enabled() {
		return errors.New("eval passages needs [models.scorer]")
	}
	questions, err := eval.Load(*questionsPath)
	if err != nil {
		return err
	}
	pages, err := eval.LoadCorpus(*dir)
	if err != nil {
		return err
	}
	extractor, err := extract.ByName(*extractorName)
	if err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	scorer := openai.NewScorer(cfg.Models.Scorer, nil)
	study, err := eval.MeasurePassages(ctx, *dir, pages, questions, extractor, scorer, *instruction, os.Stdout)
	study.Print(os.Stdout)
	return err
}

func evalRank(args []string) error {
	flags := flag.NewFlagSet("eval rank", flag.ContinueOnError)
	configPath := flags.String("config", configDefault(), "configuration file ([models.scorer] sizes passages; [models.generator] judges with -judge)")
	questionsPath := flags.String("questions", "eval/questions.jsonl", "evaluation set")
	dir := flags.String("dir", "data/eval-corpus", "corpus directory")
	extractorName := flags.String("extractor", "trafilatura", "extractor")
	instruction := flags.String("instruction", "", "rerank instruction (empty: the question alone)")
	cheapList := flags.String("cheap", "bm25,bm25-trunc5", "cheap rankers: bm25, bm25-truncN")
	heads := flags.String("heads", "5,10,20,40", "head sizes a costly ranker refines")
	rerank := flags.String("rerank", "full", "decision model: full (every passage and heads), heads, off")
	judge := flags.String("judge", "off", "generator yes/no: heads, full, off")
	rerankLabel := flags.String("rerank-label", "rerank", "name of the decision model in the table and the score cache (one per model)")
	sizeFor := flags.String("size-for", "scorer", "size passages for the scorer, or for the generator (level 0: context ÷ read.sources)")
	judgeLabel := flags.String("judge-label", "", "name of the judge in the table and the score cache (default: judge:<served model>)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load(*configPath)
	if err != nil {
		return err
	}
	if *sizeFor == "scorer" && !cfg.Models.Scorer.Enabled() {
		return errors.New("eval rank -size-for scorer needs [models.scorer]")
	}
	questions, err := eval.Load(*questionsPath)
	if err != nil {
		return err
	}
	pages, err := eval.LoadCorpus(*dir)
	if err != nil {
		return err
	}
	extractor, err := extract.ByName(*extractorName)
	if err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	scorer := openai.NewScorer(cfg.Models.Scorer, nil)
	var sizer passages.Sizer = scorer
	sizedFor := ""
	switch *sizeFor {
	case "scorer":
	case "generator":
		generator := newGenerator(cfg.Models.Generator)
		sizer = passages.ContextShare{Generator: generator, Text: generator.Text, Pages: cfg.Read.Sources}
		info, err := generator.Info(ctx)
		if err != nil {
			return err
		}
		sizedFor = "generator-" + strings.NewReplacer("/", "_", "\\", "_", ":", "_").Replace(info.Model)
	default:
		return fmt.Errorf("-size-for %q: want scorer or generator", *sizeFor)
	}
	setup := eval.RankSetup{Dir: *dir, Extractor: extractor, Sizer: sizer, SizedFor: sizedFor, Instruction: *instruction}
	for _, name := range strings.Split(*cheapList, ",") {
		ranker, err := rank.Cheap(strings.TrimSpace(name))
		if err != nil {
			return err
		}
		setup.Cheap = append(setup.Cheap, ranker)
	}
	for _, head := range strings.Split(*heads, ",") {
		n, err := strconv.Atoi(strings.TrimSpace(head))
		if err != nil || n <= 0 {
			return fmt.Errorf("bad head size %q", head)
		}
		setup.Heads = append(setup.Heads, n)
	}
	label := *rerankLabel
	if *instruction != "" {
		label += "+instruction"
	}
	if mode := *rerank; mode != "off" {
		setup.Costly = append(setup.Costly, eval.Costly{Ranker: rank.Rerank{Scorer: scorer, Instruction: *instruction, Label: label}, Full: mode == "full"})
	}
	if mode := *judge; mode != "off" {
		generator := newGenerator(cfg.Models.Generator)
		if generator.Judge == nil {
			return fmt.Errorf("-judge: the %s generator cannot answer yes/no with probabilities", cfg.Models.Generator.Provider)
		}
		info, err := generator.Info(ctx)
		if err != nil {
			return fmt.Errorf("judge: %w", err)
		}
		setup.Costly = append(setup.Costly, eval.Costly{
			Ranker: rank.Judge{Model: generator.Judge, Label: cmp.Or(*judgeLabel, "judge:"+info.Model)},
			Full:   mode == "full",
		})
	}
	study, err := eval.MeasureRanking(ctx, setup, pages, questions, os.Stdout)
	if study != nil {
		study.Print(os.Stdout)
	}
	return err
}

// evalAnswer writes the answer to each corpus question with each passage
// mode, from passages ranked as a search would rank them.
func evalAnswer(args []string) error {
	flags := flag.NewFlagSet("eval answer", flag.ContinueOnError)
	configPath := flags.String("config", configDefault(), "configuration file ([models.generator] answers; [models.scorer] sizes and refines)")
	questionsPath := flags.String("questions", "eval/questions.jsonl", "evaluation set")
	dir := flags.String("dir", "data/eval-corpus", "corpus directory")
	extractorName := flags.String("extractor", "trafilatura", "extractor")
	sizeFor := flags.String("size-for", "scorer", "size passages for the scorer, or for the generator (level 0)")
	refine := flags.String("refine", "rerank", "model refining the BM25 head: rerank, judge, none")
	refineLabel := flags.String("refine-label", "rerank", "name of the refining model in the score cache (as in eval rank)")
	head := flags.Int("head", 10, "passages the refining model scores (what rank.deadline allows)")
	modes := flags.String("passages", "relevant,unrejected,all", "variants compared: a passage mode, optionally @deadline (relevant@10s, all@0s); without one, answer.deadline")
	coverage := flags.Bool("coverage", true, "also check whether each answer answers")
	modelLabel := flags.String("model-label", "", "name of the generator in the answer cache (default: the served model)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load(*configPath)
	if err != nil {
		return err
	}
	questions, err := eval.Load(*questionsPath)
	if err != nil {
		return err
	}
	pages, err := eval.LoadCorpus(*dir)
	if err != nil {
		return err
	}
	extractor, err := extract.ByName(*extractorName)
	if err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	generator := newGenerator(cfg.Models.Generator)
	info, err := generator.Info(ctx)
	if err != nil {
		return err
	}
	setup := eval.AnswerSetup{RankSetup: eval.RankSetup{Dir: *dir, Extractor: extractor, Cheap: []rank.Ranker{rank.BM25{}}},
		Head: *head, Model: cmp.Or(*modelLabel, info.Model), Coverage: *coverage}
	var scorer *openai.Scorer
	if cfg.Models.Scorer.Enabled() {
		scorer = openai.NewScorer(cfg.Models.Scorer, nil)
	}
	switch *sizeFor {
	case "scorer":
		if scorer == nil {
			return errors.New("eval answer -size-for scorer needs [models.scorer]")
		}
		setup.Sizer = scorer
	case "generator":
		setup.Sizer = passages.ContextShare{Generator: generator, Text: generator.Text, Pages: cfg.Read.Sources}
		setup.SizedFor = "generator-" + strings.NewReplacer("/", "_", "\\", "_", ":", "_").Replace(info.Model)
	default:
		return fmt.Errorf("-size-for %q: want scorer or generator", *sizeFor)
	}
	switch *refine {
	case "rerank":
		if scorer == nil {
			return errors.New("eval answer -refine rerank needs [models.scorer]")
		}
		setup.Refine = rank.Rerank{Scorer: scorer, Label: *refineLabel}
	case "judge":
		if generator.Judge == nil {
			return fmt.Errorf("-refine judge: the %s generator cannot answer yes/no with probabilities", cfg.Models.Generator.Provider)
		}
		setup.Refine = rank.Judge{Model: generator.Judge, Label: *refineLabel}
	case "none":
	default:
		return fmt.Errorf("-refine %q: want rerank, judge or none", *refine)
	}
	check := agent.CoverageOff
	if *coverage {
		check = agent.CoverageGenerator
	}
	for _, variant := range strings.Split(*modes, ",") {
		variant = strings.TrimSpace(variant)
		mode, deadlineText, hasDeadline := strings.Cut(variant, "@")
		switch mode {
		case agent.PassagesRelevant, agent.PassagesUnrejected, agent.PassagesAll:
		default:
			return fmt.Errorf("-passages: unknown mode %q", mode)
		}
		deadline := cfg.Answer.Deadline.Duration
		if hasDeadline {
			if deadline, err = time.ParseDuration(deadlineText); err != nil {
				return fmt.Errorf("-passages %q: %w", variant, err)
			}
		}
		name := mode + "@" + deadline.String()
		a := agent.New(generator, generator.Text, agent.Config{Passages: mode, Sources: cfg.Read.Sources, Coverage: check, Deadline: deadline})
		if deadline > 0 {
			rate, err := a.Warm(ctx)
			if err != nil {
				return fmt.Errorf("measuring the generator's reading speed: %w", err)
			}
			fmt.Printf("%s: generator reads %.0f tokens/s\n", name, rate)
		}
		setup.Agents = append(setup.Agents, eval.NamedAgent{Name: name, Agent: a})
	}
	fmt.Printf("generator %s, context %d tokens; refine %s on the BM25 top %d\n", info.Model, info.ContextTokens, *refine, *head)
	study, err := eval.MeasureAnswers(ctx, setup, pages, questions, os.Stdout)
	if study != nil {
		study.Print(os.Stdout)
	}
	return err
}

func evalResults(args []string) error {
	flags := flag.NewFlagSet("eval results", flag.ContinueOnError)
	configPath := flags.String("config", configDefault(), "configuration file ([models.scorer] for -rerank)")
	questionsPath := flags.String("questions", "eval/questions.jsonl", "evaluation set")
	dir := flags.String("dir", "data/eval-corpus", "corpus directory (built with results.jsonl)")
	extractorName := flags.String("extractor", "trafilatura", "extractor (decides which pages hold the answer)")
	cheapList := flags.String("cheap", "bm25,bm25-trunc5", "model-free rankers")
	withRerank := flags.Bool("rerank", true, "also rank titles and snippets with the decision model")
	rerankLabel := flags.String("rerank-label", "rerank", "name of the decision model in the table and the score cache")
	fusionList := flags.String("fusions", "", `engine weightings to compare, e.g. "top2=google cse:1,yandex:1;quality=google cse:0.97,yandex:0.93,mwmbl:0.33"`)
	sources := flags.Int("sources", 0, "pages read per question (default: read.sources)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load(*configPath)
	if err != nil {
		return err
	}
	if *sources <= 0 {
		*sources = cfg.Read.Sources
	}
	questions, err := eval.Load(*questionsPath)
	if err != nil {
		return err
	}
	pages, err := eval.LoadCorpus(*dir)
	if err != nil {
		return err
	}
	results, err := eval.LoadResults(*dir)
	if err != nil {
		return fmt.Errorf("%w (rebuild the corpus: eval corpus records every result list since block 2)", err)
	}
	extractor, err := extract.ByName(*extractorName)
	if err != nil {
		return err
	}
	var rankers []rank.Ranker
	for _, name := range strings.Split(*cheapList, ",") {
		ranker, err := rank.Cheap(strings.TrimSpace(name))
		if err != nil {
			return err
		}
		rankers = append(rankers, ranker)
	}
	if *withRerank && cfg.Models.Scorer.Enabled() {
		rankers = append(rankers, rank.Rerank{Scorer: openai.NewScorer(cfg.Models.Scorer, nil), Instruction: cfg.Rank.Instruction, Label: *rerankLabel})
	}
	var fusions []eval.Fusion
	for _, spec := range strings.Split(*fusionList, ";") {
		if strings.TrimSpace(spec) == "" {
			continue
		}
		name, weights, ok := strings.Cut(spec, "=")
		if !ok {
			return fmt.Errorf("bad fusion %q (want name=engine:weight,...)", spec)
		}
		fusion := eval.Fusion{Name: "fusion " + strings.TrimSpace(name), Weights: map[string]float64{}}
		for _, pair := range strings.Split(weights, ",") {
			engine, weight, ok := strings.Cut(pair, ":")
			value, err := strconv.ParseFloat(strings.TrimSpace(weight), 64)
			if !ok || err != nil {
				return fmt.Errorf("bad engine weight %q", pair)
			}
			fusion.Weights[strings.TrimSpace(engine)] = value
		}
		fusions = append(fusions, fusion)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	study, err := eval.MeasureResultOrders(ctx, *dir, pages, results, questions, extractor, rankers, fusions, *sources, os.Stdout)
	if study != nil {
		study.Print(os.Stdout)
	}
	return err
}

func configDefault() string {
	if path := os.Getenv("BAPSEARCH_CONFIG"); path != "" {
		return path
	}
	return "bapsearch.toml"
}

// evalReformulate measures the simple mode's query reformulation (docs/
// refonte.md § 6) before it goes on the path: answer pages read with the
// question as typed, with the generator's queries, and with both fused,
// and the time the generator takes.
func evalReformulate(args []string) error {
	flags := flag.NewFlagSet("eval reformulate", flag.ContinueOnError)
	configPath := flags.String("config", configDefault(), "configuration file (generator, SearXNG, engines and weights)")
	questionsPath := flags.String("questions", "eval/questions.jsonl", "evaluation set")
	dir := flags.String("dir", "data/eval-reformulate", "where reformulation.jsonl is written")
	extractorName := flags.String("extractor", "trafilatura", "extractor (decides which pages hold the answer)")
	sources := flags.Int("sources", 0, "pages read per variant (default: read.sources)")
	deadline := flags.Duration("deadline", 15*time.Second, "fetch deadline per question (a measurement must end)")
	pause := flags.Duration("pause", 3*time.Second, "pause between questions")
	if err := flags.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load(*configPath)
	if err != nil {
		return err
	}
	if *sources <= 0 {
		*sources = cfg.Read.Sources
	}
	questions, err := eval.Load(*questionsPath)
	if err != nil {
		return err
	}
	extractor, err := extract.ByName(*extractorName)
	if err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	study, err := eval.MeasureReformulation(ctx, eval.ReformulateSetup{
		Search:    search.NewSearXNG(cfg.Search.SearXNGURL, cfg.Search.Engines, nil).WithWeights(cfg.Search.Weights),
		Fetcher:   fetch.New(nil, cfg.Read.AllowPrivate),
		Extractor: extractor,
		Generator: newGenerator(cfg.Models.Generator).Generator,
		Sources:   *sources,
		Deadline:  *deadline,
		Pause:     *pause,
	}, questions, *dir, os.Stdout)
	if study != nil {
		study.Print(os.Stdout)
	}
	return err
}
