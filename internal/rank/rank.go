// Package rank orders documents (search results, passages) by how well they
// answer a need. Several rankers coexist behind one interface so that they
// can be compared on the evaluation set and combined in stages:
//
//   - BM25, in memory, per run: no model, instant, the level-0 ranking;
//   - Rerank: the decision model (a cross-encoder served at /rerank);
//   - Judge: the generator answering yes/no, read from its token
//     probabilities.
//
// A cheap ranker orders everything first; a costly one then refines the
// head of that order, as far as the time it is given allows (Stages).
package rank

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// Ranker scores documents against a need; higher is more relevant.
type Ranker interface {
	// Name identifies the ranker (and its model) in events and traces.
	Name() string
	// Score returns one score per document.
	Score(ctx context.Context, need string, docs []string) ([]float64, error)
	// Absolute reports whether a document's score depends on that document
	// alone (cross-encoder, judge: scores from separate calls compare, so
	// new documents are scored on their own) or on the whole set (BM25:
	// adding documents changes every score).
	Absolute() bool
}

// Decider is implemented by rankers whose score carries a yes/no decision
// (the decision model, the judge): Relevant says whether a score means
// "this document answers the need".
type Decider interface {
	Relevant(score float64) bool
}

// Relevant asks a ranker for its decision on a score; ok is false when the
// ranker makes none (BM25 only orders).
func Relevant(r Ranker, score float64) (relevant, ok bool) {
	d, ok := r.(Decider)
	if !ok {
		return false, false
	}
	return d.Relevant(score), true
}

// Parallel is implemented by rankers whose server runs several requests at
// once: refining sends that many documents per call.
type Parallel interface {
	Parallelism(ctx context.Context) int
}

// Parallelism asks a ranker how many documents to send per call (1 when it
// does not say).
func Parallelism(ctx context.Context, r Ranker) int {
	if p, ok := r.(Parallel); ok {
		return max(p.Parallelism(ctx), 1)
	}
	return 1
}

// Cheap returns a model-free ranker by name: "bm25" (whole words) or
// "bm25-truncN" (words cut to N letters).
func Cheap(name string) (Ranker, error) {
	if name == "" || name == "bm25" {
		return BM25{}, nil
	}
	if n, ok := strings.CutPrefix(name, "bm25-trunc"); ok {
		if size, err := strconv.Atoi(n); err == nil && size > 0 {
			return BM25{Stem: Truncate(size), Label: name}, nil
		}
	}
	return nil, fmt.Errorf("unknown ranker %q (want bm25 or bm25-truncN, e.g. bm25-trunc5)", name)
}

// Order returns document indexes by decreasing score; ties keep the input
// order (the search order), so equal scores never shuffle results.
func Order(scores []float64) []int {
	order := make([]int, len(scores))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool { return scores[order[a]] > scores[order[b]] })
	return order
}

// RRF fuses several orders by reciprocal rank fusion (k = 60, the usual
// constant: it only flattens the head, it limits nothing). Each order lists
// document indexes, best first; documents missing from an order get nothing
// from it.
func RRF(n int, orders ...[]int) []float64 {
	const k = 60
	scores := make([]float64, n)
	for _, order := range orders {
		for rank, index := range order {
			scores[index] += 1 / float64(k+rank+1)
		}
	}
	return scores
}
