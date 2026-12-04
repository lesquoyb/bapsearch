package rank

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/lesquoyb/bapsearch/internal/llm"
)

// Rerank ranks with the decision model (llm.Scorer, a cross-encoder).
type Rerank struct {
	Scorer      llm.Scorer
	Instruction string
	// Label names the variant (default "rerank").
	Label string
}

// Name implements Ranker.
func (r Rerank) Name() string {
	if r.Label != "" {
		return r.Label
	}
	return "rerank"
}

// Absolute implements Ranker.
func (Rerank) Absolute() bool { return true }

// Relevant implements Decider. Cross-encoders served by llama.cpp return
// the raw logit of "relevant" (docs/refonte.md § 18, bloc 0): yes above 0,
// where the probability passes one half.
func (Rerank) Relevant(score float64) bool { return score >= 0 }

// Parallelism implements Parallel: the scorer server's slots.
func (r Rerank) Parallelism(ctx context.Context) int {
	if s, ok := r.Scorer.(interface{ Slots(context.Context) int }); ok {
		return s.Slots(ctx)
	}
	return 1
}

// Score implements Ranker.
func (r Rerank) Score(ctx context.Context, need string, docs []string) ([]float64, error) {
	if len(docs) == 0 {
		return nil, nil
	}
	return r.Scorer.Score(ctx, llm.ScoreRequest{Instruction: r.Instruction, Query: need, Documents: docs})
}

// JudgePrompt is the default yes/no question asked to the generator. It is
// written in English (the language small models follow best); the page and
// the question keep their own language.
const JudgePrompt = `You decide whether a passage helps answer a question.
Answer with one word: "yes" if the passage contains at least part of the answer, "no" otherwise.`

// Judge ranks with the generator answering yes/no for each document; the
// score is the probability of "yes" (llm.Judge).
type Judge struct {
	Model llm.Judge
	// Prompt is the system message (default JudgePrompt).
	Prompt string
	// Parallel is how many documents are judged at once (0: the server's
	// slots, llm.Judge.Slots). The server would queue more anyway.
	Parallel int
	// Label names the variant (default "judge").
	Label string
}

// Name implements Ranker.
func (r Judge) Name() string {
	if r.Label != "" {
		return r.Label
	}
	return "judge"
}

// Absolute implements Ranker.
func (Judge) Absolute() bool { return true }

// Relevant implements Decider: "yes" is at least as likely as "no".
func (Judge) Relevant(score float64) bool { return score >= 0.5 }

// Parallelism implements Parallel.
func (r Judge) Parallelism(ctx context.Context) int {
	if r.Parallel > 0 {
		return r.Parallel
	}
	return r.Model.Slots(ctx)
}

// Score implements Ranker.
func (r Judge) Score(ctx context.Context, need string, docs []string) ([]float64, error) {
	prompt := r.Prompt
	if prompt == "" {
		prompt = JudgePrompt
	}
	parallel := max(r.Parallelism(ctx), 1)
	scores := make([]float64, len(docs))
	errs := make([]error, len(docs))
	slots := make(chan struct{}, parallel)
	var wg sync.WaitGroup
	for i, doc := range docs {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			wg.Wait()
			return nil, ctx.Err()
		}
		wg.Add(1)
		go func(i int, doc string) {
			defer wg.Done()
			defer func() { <-slots }()
			judgement, err := r.Model.Judge(ctx, []llm.Message{
				{Role: "system", Content: prompt},
				{Role: "user", Content: JudgeQuestion(need, doc)},
			})
			scores[i], errs[i] = judgement.Yes, err
		}(i, doc)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			return nil, fmt.Errorf("judging document %d: %w", i, err)
		}
	}
	return scores, nil
}

// JudgeQuestion is the user message asking whether doc answers need.
func JudgeQuestion(need, doc string) string {
	var b strings.Builder
	b.WriteString("Question: ")
	b.WriteString(need)
	b.WriteString("\n\nPassage:\n")
	b.WriteString(doc)
	b.WriteString("\n\nDoes the passage contain at least part of the answer? Answer yes or no.")
	return b.String()
}
