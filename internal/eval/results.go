package eval

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/lesquoyb/bapsearch/internal/extract"
	"github.com/lesquoyb/bapsearch/internal/rank"
	"github.com/lesquoyb/bapsearch/internal/search"
)

// ResultOrder is one way of choosing which results to read, and how it did.
type ResultOrder struct {
	Name string
	// Per question: answer pages among the first Sources results, whether
	// there was at least one, results there whose relevance is unknown (not
	// fetched for the corpus), and the scoring time.
	AnswerPages []int
	Unknown     int
	Times       []time.Duration
	// FirstRanks: rank of the first answer page (0: none in the list).
	FirstRanks []int
}

// ResultStudy is the outcome of MeasureResultOrders.
type ResultStudy struct {
	Sources   int
	Questions int
	// Fetched is how deep the corpus fetched each list (relevance is known
	// only there).
	Fetched int
	Orders  []*ResultOrder
}

// Fusion is a variant of the engines' fusion: reciprocal rank fusion with a
// weight per engine (missing engines weigh 0).
type Fusion struct {
	Name    string
	Weights map[string]float64
}

// fuse orders a fused list again with per-engine weights, from each
// result's rank in each engine.
func (f Fusion) fuse(list []search.Result) []int {
	scores := make([]float64, len(list))
	for i, result := range list {
		for engine, r := range result.Ranks {
			scores[i] += f.Weights[engine] / float64(60+r)
		}
	}
	return rank.Order(scores)
}

// MeasureResultOrders compares orders of each question's full result list
// (title + snippet only, before any page is read): which pages would be read
// with Sources reads. A result is an answer page when its fetched page's
// extracted text holds the expected answer.
func MeasureResultOrders(ctx context.Context, dir string, pages []CorpusPage, results map[string][]search.Result,
	questions []Question, extractor extract.Extractor, rankers []rank.Ranker, fusions []Fusion, sources int, progress io.Writer) (*ResultStudy, error) {
	cache, err := openScoreCache(filepath.Join(dir, "scores.jsonl"))
	if err != nil {
		return nil, err
	}
	defer cache.Close()
	study := &ResultStudy{Sources: sources}
	orders := map[string]*ResultOrder{}
	order := func(name string) *ResultOrder {
		if o, ok := orders[name]; ok {
			return o
		}
		o := &ResultOrder{Name: name}
		orders[name] = o
		study.Orders = append(study.Orders, o)
		return o
	}
	byQuestion := map[string]map[string]CorpusPage{}
	for _, page := range pages {
		if byQuestion[page.Question] == nil {
			byQuestion[page.Question] = map[string]CorpusPage{}
		}
		byQuestion[page.Question][search.Key(page.URL)] = page
		study.Fetched = max(study.Fetched, page.Rank)
	}
	for _, q := range questions {
		list := results[q.ID]
		if q.Unanswerable || len(list) == 0 {
			continue
		}
		study.Questions++
		// Relevance: 1 answer page, 0 not, -1 unknown.
		relevance := make([]int, len(list))
		for i, result := range list {
			page, ok := byQuestion[q.ID][search.Key(result.URL)]
			switch {
			case !ok:
				relevance[i] = -1
			case page.File == "":
				relevance[i] = 0 // could not be read: no use either way
			default:
				body, err := os.ReadFile(filepath.Join(dir, page.File))
				if err != nil {
					return study, err
				}
				if doc, err := extractor.Extract(page.URL, body); err == nil && q.Matches(doc.Text()) {
					relevance[i] = 1
				}
			}
		}
		texts := make([]string, len(list))
		for i, result := range list {
			texts[i] = strings.TrimSpace(result.Title + "\n" + result.Snippet)
		}
		record := func(o *ResultOrder, indexes []int, took time.Duration) string {
			answers, first := 0, 0
			for position, index := range indexes {
				if relevance[index] == 1 && first == 0 {
					first = position + 1
				}
				if position < sources {
					switch relevance[index] {
					case 1:
						answers++
					case -1:
						o.Unknown++
					}
				}
			}
			o.AnswerPages = append(o.AnswerPages, answers)
			o.FirstRanks = append(o.FirstRanks, first)
			o.Times = append(o.Times, took)
			return fmt.Sprintf("%s %d", o.Name, answers)
		}
		identity := make([]int, len(list))
		for i := range identity {
			identity[i] = i
		}
		line := []string{fmt.Sprintf("%-28s %3d results", q.ID, len(list)), record(order("search order"), identity, 0)}
		for _, fusion := range fusions {
			line = append(line, record(order(fusion.Name), fusion.fuse(list), 0))
		}
		for _, ranker := range rankers {
			var scores []float64
			var took time.Duration
			if ranker.Absolute() {
				all := map[int]bool{}
				for i := range texts {
					all[i] = true
				}
				var costs []time.Duration
				scores, costs, err = cache.score(ctx, ranker, q.Question, texts, all)
				for _, cost := range costs {
					took += cost
				}
			} else {
				start := time.Now()
				scores, err = ranker.Score(ctx, q.Question, texts)
				took = time.Since(start)
			}
			if err != nil {
				return study, fmt.Errorf("%s: %s: %w", q.ID, ranker.Name(), err)
			}
			line = append(line, record(order(ranker.Name()), rank.Order(scores), took))
			// Fused with the engines' own order, which already carries
			// their ranking signals.
			fused := rank.Order(rank.RRF(len(list), identity, rank.Order(scores)))
			record(order("rrf(search, "+ranker.Name()+")"), fused, took)
			for _, fusion := range fusions {
				combined := rank.Order(rank.RRF(len(list), fusion.fuse(list), rank.Order(scores)))
				record(order("rrf("+fusion.Name+", "+ranker.Name()+")"), combined, took)
			}
		}
		fmt.Fprintln(progress, strings.Join(line, ", "))
	}
	return study, nil
}

// Print writes the comparison table.
func (s *ResultStudy) Print(w io.Writer) {
	fmt.Fprintf(w, "\nquestions %d (answerable); pages read per question: %d; relevance known for the first %d results of the search order\n\n",
		s.Questions, s.Sources, s.Fetched)
	fmt.Fprintf(w, "%-34s %13s %10s %9s %8s %9s %9s\n", "order", "answer pages", "≥1 answer", "1st rank", "unknown", "time p50", "time p90")
	for _, o := range s.Orders {
		total, atLeastOne := 0, 0
		for _, n := range o.AnswerPages {
			total += n
			if n > 0 {
				atLeastOne++
			}
		}
		mrr := 0.0
		for _, r := range o.FirstRanks {
			if r > 0 {
				mrr += 1 / float64(r)
			}
		}
		if len(o.FirstRanks) > 0 {
			mrr /= float64(len(o.FirstRanks))
		}
		fmt.Fprintf(w, "%-34s %13d %10s %9.2f %8d %9s %9s\n", o.Name, total, fmt.Sprintf("%d/%d", atLeastOne, len(o.AnswerPages)),
			mrr, o.Unknown, roundMS(Percentile(o.Times, 50)), roundMS(Percentile(o.Times, 90)))
	}
	fmt.Fprintln(w, "\nanswer pages: pages holding the answer among those read (summed over questions); 1st rank: MRR of the first answer page;")
	fmt.Fprintln(w, "unknown: results read whose page the corpus did not fetch (counted as no answer).")
}
