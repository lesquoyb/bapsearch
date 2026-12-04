package main

import (
	"context"
	"errors"
	"flag"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/lesquoyb/bapsearch/internal/config"
	"github.com/lesquoyb/bapsearch/internal/eval"
	"github.com/lesquoyb/bapsearch/internal/extract"
	"github.com/lesquoyb/bapsearch/internal/fetch"
	"github.com/lesquoyb/bapsearch/internal/llm/openai"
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
	default:
		return errors.New("unknown eval " + args[0] + " (want: engines, corpus, extract, passages)")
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
		if err := eval.BuildCorpus(ctx, provider, fetch.New(nil), questions, *top, *deadline, *pause, *dir, os.Stdout); err != nil {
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

func configDefault() string {
	if path := os.Getenv("BAPSEARCH_CONFIG"); path != "" {
		return path
	}
	return "bapsearch.toml"
}
