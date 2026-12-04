package engine

import (
	"context"
	"errors"
	"strings"

	"github.com/lesquoyb/bapsearch/internal/extract"
	"github.com/lesquoyb/bapsearch/internal/fetch"
	"github.com/lesquoyb/bapsearch/internal/passages"
)

// ReadPage fetches and extracts one page (no deadline but ctx's: the caller
// asked for this page).
func (e *Engine) ReadPage(ctx context.Context, session *fetch.Session, url, language string) (*extract.Document, error) {
	page, err := session.Fetch(ctx, url, fetchLanguage(language))
	if err != nil {
		return nil, err
	}
	doc, err := e.extractor.Extract(page.FinalURL, page.Body)
	if err != nil {
		return nil, err
	}
	doc.URL = url
	return doc, nil
}

// RankedPassage is a passage and the score that placed it.
type RankedPassage struct {
	passages.Passage
	Score float64 `json:"score"`
	By    string  `json:"by"`
}

// RankPage splits a document into passages and ranks them for a need, with
// the same two stages as a search (the refining model gets RefineDeadline).
func (e *Engine) RankPage(ctx context.Context, doc *extract.Document, need string) ([]RankedPassage, PassagesRanked, error) {
	if strings.TrimSpace(need) == "" {
		return nil, PassagesRanked{}, errors.New("empty query")
	}
	if e.sizer == nil {
		return nil, PassagesRanked{}, errors.New("no passage sizer: neither a scorer nor a generator to size passages for")
	}
	budget, err := e.sizer.PassageBudget(ctx, e.cfg.Instruction, need)
	if err != nil {
		return nil, PassagesRanked{}, err
	}
	split, err := passages.Split(ctx, doc, budget.Tokens, e.sizer)
	if err != nil {
		return nil, PassagesRanked{}, err
	}
	r := newRanker(ctx, e.cfg, need, discard{})
	defer r.cancel()
	r.add(ctx, split)
	final := r.finish()
	byIndex := make(map[int]passages.Passage, len(split))
	for _, p := range split {
		byIndex[p.Index] = p
	}
	out := make([]RankedPassage, 0, len(final.Ranking))
	for _, ref := range final.Ranking {
		out = append(out, RankedPassage{Passage: byIndex[ref.Index], Score: ref.Score, By: ref.By})
	}
	return out, final, ctx.Err()
}

// discard is an Emitter that publishes nothing.
type discard struct{}

func (discard) Emit(string, any) error { return nil }
