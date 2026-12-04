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
	"github.com/lesquoyb/bapsearch/internal/search"
)

func runEval(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: bapsearch eval engines [flags]")
	}
	switch args[0] {
	case "engines":
		return evalEngines(args[1:])
	default:
		return errors.New("unknown eval " + args[0] + " (want: engines)")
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

func configDefault() string {
	if path := os.Getenv("BAPSEARCH_CONFIG"); path != "" {
		return path
	}
	return "bapsearch.toml"
}
