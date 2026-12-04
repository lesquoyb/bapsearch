package openai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/lesquoyb/bapsearch/internal/config"
	"github.com/lesquoyb/bapsearch/internal/llm"
)

// Scorer implements llm.Scorer over the /rerank endpoint (Jina/Cohere
// format), served by llama.cpp (--rerank), vLLM, TEI, Infinity and others.
type Scorer struct {
	*client
	calibrator llm.Calibrator
	// tokenizeSupported: 0 unknown, 1 yes, -1 no (as for the generator).
	tokenizeSupported atomic.Int32

	probeMu sync.Mutex
	probed  bool
	// overhead is the pair's fixed cost (special tokens) in tokens, learned
	// by the probe; -1 until known.
	overhead int
}

// NewScorer creates a scorer for a rerank endpoint.
func NewScorer(cfg config.Endpoint, httpClient *http.Client) *Scorer {
	return &Scorer{client: newClient(cfg, httpClient), overhead: -1}
}

var _ llm.Scorer = (*Scorer)(nil)

// Info returns the scorer's effective input limit: the most tokens a
// query+document pair may have. It can be far below the context window
// (llama.cpp scores a pair in one physical batch, 512 tokens by default,
// and does not report it), so it is probed once with a pair one token
// longer than the context: the server's refusal states the real limit.
func (s *Scorer) Info(ctx context.Context) (llm.ModelInfo, error) {
	info, err := s.client.Info(ctx)
	if err != nil || s.cfg.ContextTokens > 0 {
		return info, err
	}
	s.probeMu.Lock()
	defer s.probeMu.Unlock()
	if s.probed {
		return s.client.Info(ctx)
	}
	// Each " x" is at least one token in every tokenizer we know.
	const probeQuery = "probe"
	probeDocument := strings.Repeat(" x", info.ContextTokens+1)
	_, err = s.Score(ctx, llm.ScoreRequest{Query: probeQuery, Documents: []string{probeDocument}})
	var exceeded *llm.ContextExceededError
	switch {
	case errors.As(err, &exceeded):
		if exceeded.ContextTokens > 0 {
			s.learnContext(exceeded.ContextTokens, info.ContextSource+", input limit probed")
		}
		// The refusal counts the whole pair: what the query and document
		// do not account for is the pair's fixed overhead.
		if exceeded.PromptTokens > 0 {
			query, errQ := s.exactCount(ctx, probeQuery)
			document, errD := s.exactCount(ctx, probeDocument)
			if errQ == nil && errD == nil && exceeded.PromptTokens >= query+document {
				s.overhead = exceeded.PromptTokens - query - document
			}
			s.calibrator.Observe(len(probeQuery)+len(probeDocument), exceeded.PromptTokens)
		}
	case err != nil:
		return info, fmt.Errorf("probing the scorer's input limit: %w", err)
	}
	s.probed = true
	return s.client.Info(ctx)
}

func (s *Scorer) formatQuery(instruction, query string) string {
	if strings.TrimSpace(instruction) == "" {
		return query
	}
	return strings.NewReplacer("{instruction}", instruction, "{query}", query).Replace(s.cfg.QueryFormat)
}

// CountTokens implements llm.Scorer: exact with the server's tokenizer
// (llama.cpp /tokenize, without special tokens), else an estimate
// calibrated on the token usage the server reported.
func (s *Scorer) CountTokens(ctx context.Context, text string) (llm.TokenCount, error) {
	if s.tokenizeSupported.Load() >= 0 {
		count, err := s.exactCount(ctx, text)
		if err == nil {
			s.tokenizeSupported.Store(1)
			return llm.TokenCount{Tokens: count, Exact: true}, nil
		}
		if ctx.Err() != nil {
			return llm.TokenCount{}, ctx.Err()
		}
		s.tokenizeSupported.CompareAndSwap(0, -1)
	}
	if estimate, ok := s.calibrator.Estimate(len([]rune(text))); ok {
		return llm.TokenCount{Tokens: estimate}, nil
	}
	return llm.TokenCount{}, llm.ErrNotCalibrated
}

func (s *Scorer) exactCount(ctx context.Context, text string) (int, error) {
	var tokenized struct {
		Tokens []json.RawMessage `json:"tokens"`
	}
	if err := s.doJSON(ctx, http.MethodPost, s.root+"/tokenize", s.body(map[string]any{"content": text, "add_special": false}), &tokenized); err != nil {
		return 0, err
	}
	return len(tokenized.Tokens), nil
}

// PassageBudget implements llm.Scorer.
func (s *Scorer) PassageBudget(ctx context.Context, instruction, query string) (llm.TokenCount, error) {
	info, err := s.Info(ctx)
	if err != nil {
		return llm.TokenCount{}, err
	}
	count, err := s.CountTokens(ctx, s.formatQuery(instruction, query))
	if err != nil {
		return llm.TokenCount{}, err
	}
	s.probeMu.Lock()
	overhead := s.overhead
	s.probeMu.Unlock()
	exact := count.Exact && overhead >= 0
	if overhead < 0 {
		// Unknown (no tokenizer): BOS, separators and EOS of a typical
		// cross-encoder pair; the estimate is conservative anyway.
		overhead = 4
	}
	budget := info.ContextTokens - count.Tokens - overhead
	if budget <= 0 {
		return llm.TokenCount{}, fmt.Errorf("the query alone (%d tokens) fills the scorer's %d-token input", count.Tokens, info.ContextTokens)
	}
	return llm.TokenCount{Tokens: budget, Exact: exact}, nil
}

type rerankItem struct {
	Index          int      `json:"index"`
	RelevanceScore *float64 `json:"relevance_score"`
	Score          *float64 `json:"score"`
}

// Score implements llm.Scorer. Every document gets a score (no top_n cut).
func (s *Scorer) Score(ctx context.Context, req llm.ScoreRequest) ([]float64, error) {
	if len(req.Documents) == 0 {
		return nil, nil
	}
	query := s.formatQuery(req.Instruction, req.Query)
	payload := s.body(map[string]any{
		"query":     query,
		"documents": req.Documents,
		"top_n":     len(req.Documents),
	})
	var reply struct {
		Results []rerankItem `json:"results"`
		Data    []rerankItem `json:"data"`
		Usage   *llm.Usage   `json:"usage"`
	}
	if err := s.doJSON(ctx, http.MethodPost, s.base+"/rerank", payload, &reply); err != nil {
		var exceeded *llm.ContextExceededError
		if errors.As(err, &exceeded) && exceeded.ContextTokens > 0 {
			s.learnContext(exceeded.ContextTokens, "rerank error")
		}
		return nil, err
	}
	if reply.Usage != nil && reply.Usage.PromptTokens > 0 {
		chars := 0
		for _, document := range req.Documents {
			chars += len([]rune(query)) + len([]rune(document))
		}
		s.calibrator.Observe(chars, reply.Usage.PromptTokens)
	}
	items := reply.Results
	if len(items) == 0 {
		items = reply.Data
	}
	scores := make([]float64, len(req.Documents))
	seen := make([]bool, len(req.Documents))
	for _, item := range items {
		if item.Index < 0 || item.Index >= len(scores) {
			return nil, fmt.Errorf("rerank returned index %d for %d documents", item.Index, len(scores))
		}
		switch {
		case item.RelevanceScore != nil:
			scores[item.Index] = *item.RelevanceScore
		case item.Score != nil:
			scores[item.Index] = *item.Score
		default:
			return nil, fmt.Errorf("rerank result %d has no score", item.Index)
		}
		seen[item.Index] = true
	}
	for index, ok := range seen {
		if !ok {
			return nil, fmt.Errorf("rerank returned no score for document %d", index)
		}
	}
	return scores, nil
}
