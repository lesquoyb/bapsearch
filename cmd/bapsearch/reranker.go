package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/lesquoyb/bapsearch/internal/api"
	"github.com/lesquoyb/bapsearch/internal/config"
	"github.com/lesquoyb/bapsearch/internal/llm"
	"github.com/lesquoyb/bapsearch/internal/llm/openai"
)

type runtimeReranker struct {
	router     *openai.Router
	activation sync.Mutex
	cfg        config.Config
	path       string
	endpoint   string
}

type savedReranker struct {
	Endpoint string `json:"endpoint"`
	Model    string `json:"model"`
}

func newRuntimeReranker(cfg config.Config) *runtimeReranker {
	return &runtimeReranker{
		router:   openai.NewRouter(cfg.Models.Scorer),
		cfg:      cfg,
		path:     filepath.Join(cfg.Server.DataDir, "reranker-default.json"),
		endpoint: fmt.Sprintf("%x", sha256.Sum256([]byte(cfg.Models.Scorer.BaseURL))),
	}
}

func (r *runtimeReranker) restore() (string, error) {
	data, err := os.ReadFile(r.path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var saved savedReranker
	if err := json.Unmarshal(data, &saved); err != nil {
		return "", err
	}
	if saved.Endpoint == r.endpoint {
		return saved.Model, nil
	}
	return "", nil
}

func (r *runtimeReranker) activate(ctx context.Context, defaults *generationDefaults, id string) error {
	if !r.activation.TryLock() {
		return api.ErrRerankerBusy
	}
	defer r.activation.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	models, err := r.router.Models(ctx)
	if err != nil {
		return err
	}
	index := slices.IndexFunc(models, func(m openai.RouterModel) bool { return m.ID == id })
	if index < 0 {
		return api.ErrRerankerUnavailable
	}
	switch models[index].Status {
	case "loaded", "sleeping":
	case "unloaded", "failed":
		if err := r.router.Load(ctx, id); err != nil {
			return err
		}
	default:
		return api.ErrRerankerUnavailable
	}

	cfg := r.cfg
	cfg.Models.Scorer.Model = id
	// A fixed context belongs to the deployment model.
	if id != r.cfg.Models.Scorer.Model {
		cfg.Models.Scorer.ContextTokens = 0
	}
	scorer := openai.NewScorer(cfg.Models.Scorer, nil)
	if _, err := scorer.Score(ctx, llm.ScoreRequest{Query: "test", Documents: []string{"test"}}); err != nil {
		return fmt.Errorf("%w: %w", api.ErrRerankerProbe, err)
	}
	if _, err := scorer.PassageBudget(ctx, "", "test"); err != nil {
		return fmt.Errorf("%w: %w", api.ErrRerankerProbe, err)
	}
	base, err := buildApp(cfg)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := saveSettings(r.path, savedReranker{Endpoint: r.endpoint, Model: id}); err != nil {
		return err
	}
	defaults.setScorerBase(base)
	return nil
}
