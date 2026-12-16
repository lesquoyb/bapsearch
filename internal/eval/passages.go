package eval

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/lesquoyb/bapsearch/internal/extract"
	"github.com/lesquoyb/bapsearch/internal/llm"
	"github.com/lesquoyb/bapsearch/internal/passages"
)

// PassageStudy is the outcome of MeasurePassages.
type PassageStudy struct {
	Questions  int
	Pages      int
	Passages   int
	SizeErrors int // scorer refusals for size: must be 0
	Budgets    []int
	Tokens     []int
	SplitTimes []time.Duration // per page
	ScoreTimes []time.Duration // per question (all its passages)
	// Ranks of the first passage holding the expected answer, per
	// answerable question that has one (1 = top); Missing counts answerable
	// questions with no such passage at all.
	Ranks   []int
	Missing int
	// SearchOrderRanks: same, with passages in search-result then document
	// order (no scoring), as a baseline.
	SearchOrderRanks []int
}

// MeasurePassages splits every fetched corpus page with the scorer's real
// budget for its question and scores all of a question's passages.
func MeasurePassages(ctx context.Context, dir string, pages []CorpusPage, questions []Question,
	extractor extract.Extractor, scorer llm.Scorer, instruction string, progress io.Writer) (PassageStudy, error) {
	var study PassageStudy
	byQuestion := map[string][]CorpusPage{}
	for _, page := range pages {
		if page.File != "" {
			byQuestion[page.Question] = append(byQuestion[page.Question], page)
		}
	}
	for _, q := range questions {
		list := byQuestion[q.ID]
		if len(list) == 0 {
			continue
		}
		sort.Slice(list, func(i, j int) bool { return list[i].Rank < list[j].Rank })
		budget, err := scorer.PassageBudget(ctx, instruction, q.Question)
		if err != nil {
			return study, fmt.Errorf("%s: budget: %w", q.ID, err)
		}
		study.Questions++
		study.Budgets = append(study.Budgets, budget.Tokens)
		var all []passages.Passage
		for _, page := range list {
			body, err := os.ReadFile(filepath.Join(dir, page.File))
			if err != nil {
				return study, err
			}
			url := page.FinalURL
			if url == "" {
				url = page.URL
			}
			doc, err := extractor.Extract(url, body)
			if err != nil {
				continue // no content: reported by eval extract
			}
			study.Pages++
			start := time.Now()
			split, err := passages.Split(ctx, doc, budget.Tokens, scorer)
			study.SplitTimes = append(study.SplitTimes, time.Since(start))
			if err != nil {
				return study, fmt.Errorf("%s: splitting %s: %w", q.ID, url, err)
			}
			for _, passage := range split {
				study.Tokens = append(study.Tokens, passage.Tokens)
			}
			all = append(all, split...)
		}
		if len(all) == 0 {
			continue
		}
		study.Passages += len(all)
		texts := make([]string, len(all))
		for i, passage := range all {
			texts[i] = passage.Text()
		}
		start := time.Now()
		scores, err := scorer.Score(ctx, llm.ScoreRequest{Instruction: instruction, Query: q.Question, Documents: texts})
		study.ScoreTimes = append(study.ScoreTimes, time.Since(start))
		var exceeded *llm.ContextExceededError
		if errors.As(err, &exceeded) {
			study.SizeErrors++
			fmt.Fprintf(progress, "%-28s SIZE ERROR: %v\n", q.ID, err)
			continue
		}
		if err != nil {
			return study, fmt.Errorf("%s: scoring: %w", q.ID, err)
		}
		if q.Unanswerable {
			fmt.Fprintf(progress, "%-28s %4d passages, budget %d, unanswerable (top score %.2f)\n", q.ID, len(all), budget.Tokens, maxFloat(scores))
			continue
		}
		order := make([]int, len(all))
		for i := range order {
			order[i] = i
		}
		sort.SliceStable(order, func(a, b int) bool { return scores[order[a]] > scores[order[b]] })
		rank := 0
		for position, index := range order {
			if q.Matches(texts[index]) {
				rank = position + 1
				break
			}
		}
		baseline := 0
		for index, text := range texts {
			if q.Matches(text) {
				baseline = index + 1
				break
			}
		}
		if rank == 0 {
			study.Missing++
		} else {
			study.Ranks = append(study.Ranks, rank)
			study.SearchOrderRanks = append(study.SearchOrderRanks, baseline)
		}
		fmt.Fprintf(progress, "%-28s %4d passages, budget %d, answer rank %d (search order %d)\n", q.ID, len(all), budget.Tokens, rank, baseline)
	}
	return study, nil
}

func maxFloat(values []float64) float64 {
	best := values[0]
	for _, v := range values[1:] {
		if v > best {
			best = v
		}
	}
	return best
}

// Print writes the summary.
func (s PassageStudy) Print(w io.Writer) {
	fmt.Fprintf(w, "\nquestions %d, pages %d, passages %d, SIZE ERRORS %d\n", s.Questions, s.Pages, s.Passages, s.SizeErrors)
	budgets := append([]int(nil), s.Budgets...)
	tokens := append([]int(nil), s.Tokens...)
	sort.Ints(budgets)
	sort.Ints(tokens)
	if len(budgets) > 0 && len(tokens) > 0 {
		fmt.Fprintf(w, "budget per question: %d–%d tokens; passage size p50 %d, p90 %d, max %d tokens\n",
			budgets[0], budgets[len(budgets)-1], tokens[len(tokens)/2], tokens[len(tokens)*9/10], tokens[len(tokens)-1])
	}
	fmt.Fprintf(w, "split time per page: p50 %s, p90 %s, max %s\n",
		roundMS(Percentile(s.SplitTimes, 50)), roundMS(Percentile(s.SplitTimes, 90)), roundMS(Percentile(s.SplitTimes, 100)))
	fmt.Fprintf(w, "score time per question (all passages): p50 %s, p90 %s, max %s\n",
		roundMS(Percentile(s.ScoreTimes, 50)), roundMS(Percentile(s.ScoreTimes, 90)), roundMS(Percentile(s.ScoreTimes, 100)))
	fmt.Fprintf(w, "answer passage, scorer:       %s\n", rankSummary(s.Ranks, s.Missing))
	fmt.Fprintf(w, "answer passage, search order: %s\n", rankSummary(s.SearchOrderRanks, s.Missing))
}

func rankSummary(ranks []int, missing int) string {
	total := len(ranks) + missing
	hits := func(k int) int {
		n := 0
		for _, r := range ranks {
			if r > 0 && r <= k {
				n++
			}
		}
		return n
	}
	mrr := 0.0
	for _, r := range ranks {
		if r > 0 {
			mrr += 1 / float64(r)
		}
	}
	if total > 0 {
		mrr /= float64(total)
	}
	return fmt.Sprintf("hit@1 %d/%d, hit@3 %d, hit@5 %d, hit@10 %d, MRR %.2f (no passage at all: %d)",
		hits(1), total, hits(3), hits(5), hits(10), mrr, missing)
}
