package engine

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/lesquoyb/bapsearch/internal/passages"
	"github.com/lesquoyb/bapsearch/internal/rank"
)

// Ranking events.
const (
	// EventPassagesRanked is the order of every passage so far: after each
	// page by the cheap ranker, and once at the end (Final) with the refined
	// head first.
	EventPassagesRanked = "passages.ranked"
	// EventPassagesScored carries the refining ranker's scores for a batch.
	EventPassagesScored = "passages.scored"
	// EventRankFailed: the refining ranker failed; the cheap order stands.
	EventRankFailed = "rank.failed"
)

// Ranking payloads.
type (
	PassageRef struct {
		URL   string  `json:"url"`
		Index int     `json:"index"`
		Score float64 `json:"score"`
		// By names the ranker whose score places the passage here.
		By string `json:"by"`
		// Relevant is that ranker's yes/no decision, when it makes one (the
		// decision model, the judge; not BM25).
		Relevant *bool `json:"relevant,omitempty"`
	}
	PassagesRanked struct {
		Ranking []PassageRef `json:"ranking"`
		// Refined passages were scored by the refining ranker; they come
		// first in a final ranking.
		Refined int  `json:"refined"`
		Final   bool `json:"final"`
		// Unrefined is how many passages the refining ranker had no time
		// for (final ranking only).
		Unrefined int `json:"unrefined,omitempty"`
	}
	PassagesScored struct {
		Ranker     string       `json:"ranker"`
		Scores     []PassageRef `json:"scores"`
		DurationMS int64        `json:"duration_ms"`
	}
	RankFailed struct {
		Ranker string `json:"ranker"`
		Error  string `json:"error"`
	}
)

// ranker orders a run's passages as they arrive. The cheap ranker orders
// every passage at once; the refining ranker then scores passages head
// first, as long as there are unscored passages and time: refining stops
// RefineDeadline after the last page is settled, and the passages it did
// not reach keep the cheap order.
type ranker struct {
	cheap, refine rank.Ranker
	parallel      int
	deadline      time.Duration
	need          string
	run           Emitter

	mu       sync.Mutex
	passages []passages.Passage
	texts    []string
	order    []int // cheap order
	scores   []float64
	refined  map[int]float64
	taken    map[int]bool
	settled  bool
	wake     chan struct{}

	ctx      context.Context
	cancel   context.CancelFunc
	finished chan struct{}
}

func newRanker(ctx context.Context, cfg Config, need string, run Emitter) *ranker {
	r := &ranker{cheap: cfg.Cheap, refine: cfg.Refine, parallel: cfg.RefineParallel, deadline: cfg.RefineDeadline,
		need: need, run: run, refined: map[int]float64{}, taken: map[int]bool{}, wake: make(chan struct{}, 1),
		finished: make(chan struct{})}
	if r.cheap == nil {
		r.cheap = rank.BM25{}
	}
	r.ctx, r.cancel = context.WithCancel(ctx)
	if r.refine != nil {
		go r.refineLoop()
	} else {
		close(r.finished)
	}
	return r
}

// add ranks a page's passages with all the others.
func (r *ranker) add(ctx context.Context, split []passages.Passage) {
	if len(split) == 0 {
		return
	}
	r.mu.Lock()
	r.passages = append(r.passages, split...)
	for _, p := range split {
		r.texts = append(r.texts, p.Text())
	}
	scores, err := r.cheap.Score(ctx, r.need, r.texts)
	if err != nil {
		r.mu.Unlock()
		r.run.Emit(EventRankFailed, RankFailed{Ranker: r.cheap.Name(), Error: err.Error()})
		return
	}
	r.scores, r.order = scores, rank.Order(scores)
	ranked := r.snapshot(false)
	r.mu.Unlock()
	r.run.Emit(EventPassagesRanked, ranked)
	r.signal()
}

func (r *ranker) signal() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// refineLoop scores the best unscored passages one by one, with up to
// parallel requests in flight. Each score is kept as soon as it arrives:
// at the deadline only the passages still being scored are lost. (One
// request per passage costs the server nothing more than one request for
// several: it splits those into one task per document anyway.)
func (r *ranker) refineLoop() {
	defer close(r.finished)
	if r.parallel <= 0 {
		r.parallel = rank.Parallelism(r.ctx, r.refine)
	}
	// Every request sends exactly one result: with room for all of them,
	// none blocks once the loop has returned.
	results := make(chan refinedScore, r.parallel)
	inFlight := 0
	for {
		r.mu.Lock()
		for inFlight < r.parallel {
			index := r.nextUnscored()
			if index < 0 {
				break
			}
			r.taken[index] = true
			inFlight++
			go r.scoreOne(index, r.texts[index], results)
		}
		settled := r.settled
		r.mu.Unlock()
		if inFlight == 0 && settled {
			return
		}
		select {
		case res := <-results:
			inFlight--
			if r.ctx.Err() != nil {
				return // deadline: the scores still in flight are dropped
			}
			if res.err != nil {
				r.run.Emit(EventRankFailed, RankFailed{Ranker: r.refine.Name(), Error: res.err.Error()})
				return
			}
			r.mu.Lock()
			r.refined[res.index] = res.score
			scored := PassagesScored{Ranker: r.refine.Name(), DurationMS: res.took.Milliseconds(),
				Scores: []PassageRef{r.ref(r.passages[res.index], res.score, r.refine)}}
			r.mu.Unlock()
			r.run.Emit(EventPassagesScored, scored)
		case <-r.wake:
		case <-r.ctx.Done():
			return
		}
	}
}

// refinedScore is the refining ranker's answer for one passage.
type refinedScore struct {
	index int
	score float64
	err   error
	took  time.Duration
}

func (r *ranker) scoreOne(index int, text string, out chan<- refinedScore) {
	start := time.Now()
	scores, err := r.refine.Score(r.ctx, r.need, []string{text})
	res := refinedScore{index: index, err: err, took: time.Since(start)}
	switch {
	case err != nil:
	case len(scores) != 1:
		res.err = fmt.Errorf("%s returned %d scores for 1 passage", r.refine.Name(), len(scores))
	default:
		res.score = scores[0]
	}
	out <- res
}

// nextUnscored is the best passage in cheap order not yet sent to the
// refining ranker (-1: none). Called with r.mu held.
func (r *ranker) nextUnscored() int {
	for _, index := range r.order {
		if !r.taken[index] {
			return index
		}
	}
	return -1
}

// ref describes a passage placed by a ranker's score.
func (r *ranker) ref(p passages.Passage, score float64, by rank.Ranker) PassageRef {
	ref := PassageRef{URL: p.URL, Index: p.Index, Score: score, By: by.Name()}
	if relevant, ok := rank.Relevant(by, score); ok {
		ref.Relevant = &relevant
	}
	return ref
}

// finish waits for the refining ranker (at most the deadline from now, if
// any, and as long as ctx lasts), publishes the final ranking and returns
// it with its passages.
func (r *ranker) finish() (PassagesRanked, []RankedPassage) {
	r.mu.Lock()
	r.settled = true
	r.mu.Unlock()
	r.signal()
	if r.refine != nil {
		if r.deadline > 0 {
			timer := time.AfterFunc(r.deadline, r.cancel)
			defer timer.Stop()
		}
		<-r.finished
	}
	r.cancel()
	r.mu.Lock()
	ranked := r.snapshot(true)
	byKey := make(map[PassageKey]passages.Passage, len(r.passages))
	for _, p := range r.passages {
		byKey[PassageKey{p.URL, p.Index}] = p
	}
	r.mu.Unlock()
	r.run.Emit(EventPassagesRanked, ranked)
	out := make([]RankedPassage, 0, len(ranked.Ranking))
	for _, ref := range ranked.Ranking {
		out = append(out, RankedPassage{Passage: byKey[PassageKey{ref.URL, ref.Index}], Score: ref.Score, By: ref.By, Relevant: ref.Relevant})
	}
	return ranked, out
}

// PassageKey identifies a passage within a run.
type PassageKey struct {
	URL   string
	Index int
}

// snapshot is the current order: refined passages first (by the refining
// score), then the others in cheap order. Called with r.mu held.
func (r *ranker) snapshot(final bool) PassagesRanked {
	head := make([]int, 0, len(r.refined))
	for index := range r.refined {
		head = append(head, index)
	}
	sort.Slice(head, func(a, b int) bool {
		if r.refined[head[a]] != r.refined[head[b]] {
			return r.refined[head[a]] > r.refined[head[b]]
		}
		return head[a] < head[b]
	})
	out := PassagesRanked{Final: final, Refined: len(head), Ranking: make([]PassageRef, 0, len(r.order))}
	for _, index := range head {
		p := r.passages[index]
		out.Ranking = append(out.Ranking, r.ref(p, r.refined[index], r.refine))
	}
	for _, index := range r.order {
		if _, ok := r.refined[index]; ok {
			continue
		}
		p := r.passages[index]
		out.Ranking = append(out.Ranking, r.ref(p, r.scores[index], r.cheap))
	}
	if final && r.refine != nil {
		out.Unrefined = len(r.order) - len(head)
	}
	return out
}
