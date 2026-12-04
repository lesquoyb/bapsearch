package openai

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/lesquoyb/bapsearch/internal/config"
	"github.com/lesquoyb/bapsearch/internal/llm"
)

// Scorer implements llm.Scorer over the /rerank endpoint (Jina/Cohere
// format), served by llama.cpp (--rerank), vLLM, TEI, Infinity and others.
type Scorer struct {
	*client
}

// NewScorer creates a scorer for a rerank endpoint.
func NewScorer(cfg config.Endpoint, httpClient *http.Client) *Scorer {
	return &Scorer{client: newClient(cfg, httpClient)}
}

var _ llm.Scorer = (*Scorer)(nil)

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
	query := req.Query
	if strings.TrimSpace(req.Instruction) != "" {
		query = strings.NewReplacer("{instruction}", req.Instruction, "{query}", req.Query).Replace(s.cfg.QueryFormat)
	}
	payload := s.body(map[string]any{
		"query":     query,
		"documents": req.Documents,
		"top_n":     len(req.Documents),
	})
	var reply struct {
		Results []rerankItem `json:"results"`
		Data    []rerankItem `json:"data"`
	}
	if err := s.doJSON(ctx, http.MethodPost, s.base+"/rerank", payload, &reply); err != nil {
		return nil, err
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
