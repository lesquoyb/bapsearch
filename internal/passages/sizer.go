package passages

import (
	"context"
	"fmt"

	"github.com/lesquoyb/bapsearch/internal/llm"
)

// Sizer decides how large passages may be and counts them with the model
// they are sized for. llm.Scorer is one: passages fit its input limit.
type Sizer interface {
	Counter
	PassageBudget(ctx context.Context, instruction, query string) (llm.TokenCount, error)
}

// ContextShare sizes passages for the generator when there is no scorer
// (ranking by BM25 alone): each of the pages read gets an equal share of the
// generator's real context, so the answer can draw on all of them.
type ContextShare struct {
	Generator llm.Generator
	// Text counts bare text with the generator's tokenizer.
	Text Counter
	// Pages is how many pages are read per search.
	Pages int
}

// PassageBudget implements Sizer: context ÷ pages read.
func (s ContextShare) PassageBudget(ctx context.Context, _, _ string) (llm.TokenCount, error) {
	if s.Pages <= 0 {
		return llm.TokenCount{}, fmt.Errorf("context share: pages read must be positive, got %d", s.Pages)
	}
	info, err := s.Generator.Info(ctx)
	if err != nil {
		return llm.TokenCount{}, err
	}
	return llm.TokenCount{Tokens: info.ContextTokens / s.Pages, Exact: true}, nil
}

// CountTokens implements Counter.
func (s ContextShare) CountTokens(ctx context.Context, text string) (llm.TokenCount, error) {
	return s.Text.CountTokens(ctx, text)
}
