// Command bapsearch is a self-hosted search engine that answers with cited
// sources.
//
//	bapsearch [serve] [-config bapsearch.toml]   run the server
//	bapsearch check   [-config bapsearch.toml]   verify the model servers
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/lesquoyb/bapsearch/internal/api"
	"github.com/lesquoyb/bapsearch/internal/check"
	"github.com/lesquoyb/bapsearch/internal/config"
	"github.com/lesquoyb/bapsearch/internal/dataset"
	"github.com/lesquoyb/bapsearch/internal/engine"
	"github.com/lesquoyb/bapsearch/internal/events"
	"github.com/lesquoyb/bapsearch/internal/llm"
	"github.com/lesquoyb/bapsearch/internal/llm/openai"
	"github.com/lesquoyb/bapsearch/internal/mcpserver"
	"github.com/lesquoyb/bapsearch/internal/runs"
	"github.com/lesquoyb/bapsearch/internal/store"
	"github.com/lesquoyb/bapsearch/internal/timeline"
	"github.com/lesquoyb/bapsearch/internal/ui"
)

// version is set at build time with -ldflags "-X main.version=…".
var version = "dev"

func main() {
	args := os.Args[1:]
	command := "serve"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		command, args = args[0], args[1:]
	}

	var err error
	switch command {
	case "serve":
		logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
			ReplaceAttr: func(groups []string, attr slog.Attr) slog.Attr {
				if len(groups) == 0 && attr.Key == slog.TimeKey && attr.Value.Kind() == slog.KindTime {
					return slog.Time(slog.TimeKey, attr.Value.Time().UTC())
				}
				return attr
			},
		}))
		slog.SetDefault(logger)
		if err := serve(args, logger); err != nil {
			logger.Error("server_failed", "error", err)
			os.Exit(1)
		}
	case "check":
		err = runCheck(args)
	case "timeline":
		err = runTimeline(args)
	case "eval":
		err = runEval(args)
	case "search", "ask", "research":
		err = runSearch(args, command)
	case "export-dataset":
		err = runExportDataset(args)
	case "health":
		err = runHealth(args)
	case "revoke-mcp-token":
		err = runRevokeMCPToken(args)
	case "version":
		fmt.Println(version)
	case "help", "-h", "--help":
		usage()
	default:
		usage()
		err = fmt.Errorf("unknown command %q", command)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "bapsearch:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintf(os.Stderr, `usage:
  bapsearch [serve] [-config path]   run the server
  bapsearch check   [-config path]   verify the model servers
  bapsearch timeline [-config path] <run-id>   latency of each step of a run
  bapsearch search [-config path] [-json] [-answer] "query"   run one search, print its events and timeline
  bapsearch ask [-config path] [-json] "question"   search -answer: a cited answer
  bapsearch research [-config path] [-json] "question"   advanced mode: sub-questions searched, then a cited answer
  bapsearch eval engines|corpus|extract|passages|rank|results|answer [flags]   measurements on the evaluation set
  bapsearch export-dataset [-config path] [-labeled] [-o file]   training data (JSONL) from the journal and feedback
  bapsearch health [url]   exit 0 if the server answers (container health checks; default http://127.0.0.1:8080/healthz)
  bapsearch revoke-mcp-token [-config path] <username>   revoke an account's MCP token
  bapsearch version

The configuration file defaults to bapsearch.toml (or $BAPSEARCH_CONFIG).
Environment overrides: %s
`, strings.Join(config.EnvVars(), ", "))
}

func loadConfig(name string, args []string) (config.Config, error) {
	cfg, _, err := loadConfigArgs(name, args)
	return cfg, err
}

// loadConfigArgs parses the -config flag and returns the remaining arguments.
func loadConfigArgs(name string, args []string) (config.Config, []string, error) {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	defaultPath := os.Getenv("BAPSEARCH_CONFIG")
	if defaultPath == "" {
		defaultPath = "bapsearch.toml"
	}
	path := flags.String("config", defaultPath, "configuration file")
	if err := flags.Parse(args); err != nil {
		return config.Config{}, nil, err
	}
	cfg, err := config.Load(*path)
	return cfg, flags.Args(), err
}

func runTimeline(args []string) error {
	cfg, rest, err := loadConfigArgs("timeline", args)
	if err != nil {
		return err
	}
	if len(rest) != 1 {
		return errors.New("usage: bapsearch timeline [-config path] <run-id>")
	}
	st, err := store.Open(cfg.Server.DataDir)
	if err != nil {
		return err
	}
	defer st.Close()
	list, found, err := st.Events(context.Background(), rest[0], 0)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("unknown run %q", rest[0])
	}
	timeline.Build(list).Print(os.Stdout)
	return nil
}

func runRevokeMCPToken(args []string) error {
	cfg, rest, err := loadConfigArgs("revoke-mcp-token", args)
	if err != nil {
		return err
	}
	if len(rest) != 1 || strings.TrimSpace(rest[0]) == "" {
		return errors.New("usage: bapsearch revoke-mcp-token [-config path] <username>")
	}
	st, err := store.Open(cfg.Server.DataDir)
	if err != nil {
		return err
	}
	defer st.Close()
	return st.RevokeMCPToken(context.Background(), rest[0])
}

func serve(args []string, logger *slog.Logger) error {
	cfg, err := loadConfig("serve", args)
	if err != nil {
		return err
	}

	st, err := store.Open(cfg.Server.DataDir)
	if err != nil {
		return err
	}
	defer st.Close()
	if count, err := st.InterruptRunning(context.Background(), time.Now()); err != nil {
		return err
	} else if count > 0 {
		logger.Warn("interrupted_runs_closed", "count", count)
	}

	bus := events.NewBus(st, logger)
	manager := runs.NewManager(bus, st, logger)
	server := api.New(bus, manager, logger)
	var reranker *runtimeReranker
	if cfg.Server.RerankerRouter {
		if cfg.Rank.RefineModel(cfg.Models.Scorer) != "rerank" || !cfg.Models.Scorer.Enabled() {
			return errors.New("server.reranker_router requires a configured reranker")
		}
		reranker = newRuntimeReranker(cfg)
		model, err := reranker.restore()
		if err != nil {
			logger.Warn("reranker_default_load_failed", "error", err)
		}
		if model != "" && model != cfg.Models.Scorer.Model {
			cfg.Models.Scorer.Model = model
			cfg.Models.Scorer.ContextTokens = 0
		}
	}
	a, err := buildApp(cfg)
	if err != nil {
		return err
	}
	defaults, err := loadGenerationDefaults(cfg.Server.DataDir, cfg.Models.Generator, a)
	if err != nil {
		logger.Warn("generation_defaults_load_failed", "error", err)
	}
	a.defaultApp = defaults.currentApp
	initial := a.currentDefault()
	searchEngine, answerer := initial.engine, initial.answerer
	start := a.searchStarter(manager)
	startResearch := a.researchStarter(manager)
	server.EnableSearch(start)
	server.EnableResearch(startResearch)
	server.EnableModels(func() string { return a.currentDefault().model }, a.models)
	server.EnableGenerationAdmin(api.GenerationAdmin{
		Users: cfg.Server.AdminUsers, ConfiguredModel: a.model,
		ConfiguredEffort: configuredReasoningEffort(cfg.Models.Generator),
		Efforts:          defaults.efforts,
		Current:          defaults.currentSettings,
		Update:           defaults.update,
	})
	if reranker != nil {
		server.EnableRerankerAdmin(reranker.router, func() string { return a.currentDefault().scorerModel },
			func(ctx context.Context, model string) error { return reranker.activate(ctx, defaults, model) })
	}
	server.EnableHistory(st)
	server.EnableMCPTokens(st)
	// The pictures of the results, relayed: the browser contacts no other site.
	server.EnableImages(a.fetcher, cfg.Read.Deadline.Duration)
	// The web interface, embedded: everything not routed above.
	server.Mux().Handle("/", ui.Handler())
	// MCP clients (Claude Code: claude mcp add --transport http bapsearch
	// http://host:port/mcp) get the same searches, journaled like the UI's.
	server.Mux().Handle("/mcp", mcpserver.Handler(mcpserver.New(mcpserver.Deps{
		Engine:  func() *engine.Engine { return a.currentDefault().engine },
		Fetcher: a.fetcher, Start: start, Research: startResearch, Bus: bus, Cancel: manager.Cancel, Conclude: manager.Conclude, Sources: cfg.Read.Sources,
	}, version)))

	// Cancelling baseCtx ends every request context, which closes open SSE
	// streams at shutdown instead of waiting for them.
	baseCtx, cancelBase := context.WithCancel(context.Background())
	defer cancelBase()
	go func() {
		start := time.Now()
		report, err := searchEngine.Warm(baseCtx)
		if err != nil {
			logger.Warn("warm_up_failed", "error", err.Error(), "hint", "run bapsearch check")
			return
		}
		attrs := []any{"duration_ms", time.Since(start).Milliseconds(), "passage_tokens", report.PassageTokens}
		if r := report.Refine; r != nil {
			attrs = append(attrs, "refine_slots", r.Slots, "refine_one_ms", r.One.Milliseconds(),
				"refine_together_ms", r.Together.Milliseconds(), "refine_parallel", r.Chosen)
		}
		// The reading speed announces the wait for each answer (and bounds
		// it with answer.deadline). Only a local server reports it (llama.cpp
		// timings); a hosted API would be paid a request to measure nothing.
		if cfg.Models.Generator.Provider == "openai" {
			rate, err := answerer.Warm(baseCtx)
			if err != nil {
				logger.Warn("generator_warm_up_failed", "error", err.Error(), "hint", "run bapsearch check")
			} else {
				attrs = append(attrs, "generator_read_tokens_per_s", int(rate))
			}
		}
		logger.Info("warmed_up", attrs...)
	}()
	proxies, proxyNames, err := api.ParseTrustedProxies(cfg.Server.TrustedProxies)
	if err != nil {
		return err
	}
	auth := api.Auth{
		UserHeader: cfg.Server.UserHeader, Trusted: proxies, TrustedNames: proxyNames,
		MCPToken: cfg.Server.MCPToken, MCPAccounts: st.LookupMCPToken,
	}
	if auth.UserHeader == "" {
		logger.Warn("no_users", "hint", "every request to "+cfg.Server.Addr+" is served: keep it private (localhost, Tailscale, WireGuard) or set server.user_header behind an authenticating proxy")
		if auth.MCPToken == "" {
			logger.Info("mcp_local_only", "hint", "set server.mcp_token to reach /mcp from another machine")
		}
	} else if auth.MCPToken != "" {
		logger.Warn("mcp_shared_token_ignored", "hint", "with proxy sign-in users create their own MCP token in the interface")
	}
	httpServer := &http.Server{
		Addr:              cfg.Server.Addr,
		Handler:           auth.Wrap(server.Handler()),
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return baseCtx },
	}

	stop, cancelStop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancelStop()
	serveErr := make(chan error, 1)
	go func() {
		logger.Info("listening", "addr", cfg.Server.Addr, "version", version,
			"generator", cfg.Models.Generator.BaseURL, "scorer", cfg.Models.Scorer.BaseURL)
		serveErr <- httpServer.ListenAndServe()
	}()

	select {
	case err := <-serveErr:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-stop.Done():
		logger.Info("shutting_down")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := manager.Shutdown(shutdownCtx); err != nil {
		logger.Error("runs_shutdown", "error", err)
	}
	cancelBase()
	return httpServer.Shutdown(shutdownCtx)
}

func runCheck(args []string) error {
	cfg, err := loadConfig("check", args)
	if err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	// Generous: the server may have to load the model first.
	ctx, cancelTimeout := context.WithTimeout(ctx, 5*time.Minute)
	defer cancelTimeout()

	generator := newGenerator(cfg.Models.Generator)
	var scorer llm.Scorer
	if cfg.Models.Scorer.Enabled() {
		scorer = openai.NewScorer(cfg.Models.Scorer, nil)
	}
	// The adapter itself: check asks it whether it can judge.
	report := check.Run(ctx, cfg, generator.Generator, scorer)
	report.Print(os.Stdout)
	if report.Failed() {
		return errors.New("some checks failed")
	}
	return nil
}

// runHealth asks a running server for /healthz: the health check of images
// that have no curl.
func runHealth(args []string) error {
	url := "http://127.0.0.1:8080/healthz"
	if len(args) > 0 {
		url = args[0]
	}
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: HTTP %d", url, resp.StatusCode)
	}
	return nil
}

// runExportDataset writes the training data of every run: one JSON line per
// passage read for a need, with its signals and the user's label.
func runExportDataset(args []string) error {
	flags := flag.NewFlagSet("export-dataset", flag.ContinueOnError)
	configPath := flags.String("config", configDefault(), "configuration file")
	labeled := flags.Bool("labeled", false, "only the passages a user labeled useful or not")
	output := flags.String("o", "", "output file (default: standard output)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load(*configPath)
	if err != nil {
		return err
	}
	st, err := store.Open(cfg.Server.DataDir)
	if err != nil {
		return err
	}
	defer st.Close()
	w := io.Writer(os.Stdout)
	if *output != "" {
		f, err := os.Create(*output)
		if err != nil {
			return err
		}
		defer f.Close()
		w = f
	}
	buffered := bufio.NewWriter(w)
	stats, err := dataset.Export(context.Background(), st, buffered, dataset.Options{Labeled: *labeled})
	if err != nil {
		return err
	}
	if err := buffered.Flush(); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "%d runs, %d passages: %d labeled (%d useful), %d given to the generator, %d cited\n",
		stats.Runs, stats.Records, stats.Labeled, stats.Positive, stats.Given, stats.Cited)
	return nil
}
