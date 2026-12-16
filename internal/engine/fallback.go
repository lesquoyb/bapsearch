package engine

import (
	"context"
	"strings"
	"time"

	"github.com/lesquoyb/bapsearch/internal/fetch"
	"github.com/lesquoyb/bapsearch/internal/search"
)

// Events of the simple mode's fallback.
const (
	EventReformulating = "search.reformulating" // nothing to answer from: other queries are being written
	EventReformulated  = "search.reformulated"  // the queries (or why there are none); their search follows
)

// Why a search falls back on other queries.
const (
	FallbackNoRelevant = "no_relevant" // the decision model judged passages and kept none
	FallbackNoPassage  = "no_passage"  // no page could be read
	FallbackFailed     = "failed"      // the search itself failed (every engine)
)

type (
	Reformulating struct {
		Reason string `json:"reason"`
	}
	Reformulated struct {
		Queries    []string `json:"queries,omitempty"`
		Error      string   `json:"error,omitempty"`
		DurationMS int64    `json:"duration_ms"`
	}
)

// Reformulator writes other search queries for a question (agent.Agent).
type Reformulator interface {
	Reformulate(ctx context.Context, question, language string) ([]string, time.Duration, error)
}

// SearchOrReformulate runs Search and, when it leaves nothing to answer
// from (fallbackReason), searches once more with queries the reformulator
// writes for the question: their results fused, only pages not read yet
// read, passages still ranked for the question. Measured (docs/refonte.md,
// bloc 4), other queries help when the engines answer the question badly,
// and cost a generator call and more searches otherwise: hence only then.
// Nothing is tried again once ctx is done (the user asked for the answer
// with what was found, or cancelled). reformulator may be nil (off).
func (e *Engine) SearchOrReformulate(ctx context.Context, run Emitter, in SearchInput, session *fetch.Session, reformulator Reformulator) (Found, error) {
	found, err := e.Search(ctx, run, in, session)
	reason := fallbackReason(found, err)
	if reformulator == nil || reason == "" || ctx.Err() != nil || strings.TrimSpace(in.Query) == "" {
		return found, err
	}
	run.Emit(EventReformulating, Reformulating{Reason: reason})
	queries, took, rerr := reformulator.Reformulate(ctx, in.Query, in.Language)
	done := Reformulated{Queries: queries, DurationMS: took.Milliseconds()}
	if rerr == nil && len(queries) == 0 {
		done.Error = "no query other than the question"
	} else if rerr != nil {
		done.Error = rerr.Error()
	}
	run.Emit(EventReformulated, done)
	if done.Error != "" || ctx.Err() != nil {
		return found, err
	}

	again := in
	again.Queries = queries
	again.Skip = found.Read
	if strings.TrimSpace(again.Need) == "" {
		again.Need = in.Query // the passages must answer the question, not the new words
	}
	more, moreErr := e.Search(ctx, run, again, session)

	// The new passages and results first: the first search's were not
	// worth answering from.
	merged := Found{Ranked: more.Ranked, Read: map[string]bool{}}
	merged.Passages = append(append(merged.Passages, more.Passages...), found.Passages...)
	seen := map[string]bool{}
	for _, list := range [][]search.Result{more.Results, found.Results} {
		for _, result := range list {
			if key := search.Key(result.URL); !seen[key] {
				seen[key] = true
				merged.Results = append(merged.Results, result)
			}
		}
	}
	for _, read := range []map[string]bool{found.Read, more.Read} {
		for key := range read {
			merged.Read[key] = true
		}
	}
	if moreErr != nil && ctx.Err() == nil && len(merged.Passages) == 0 && err != nil {
		return merged, err // neither search found anything: the first failure says why
	}
	return merged, moreErr
}

// fallbackReason says why found leaves nothing to answer from, empty when
// it does or when nothing tells (no decision model: no verdict).
func fallbackReason(found Found, err error) string {
	if err != nil {
		if len(found.Results) == 0 {
			return FallbackFailed
		}
		return ""
	}
	if len(found.Passages) == 0 {
		return FallbackNoPassage
	}
	judged := false
	for _, p := range found.Passages {
		if p.Relevant != nil {
			if *p.Relevant {
				return ""
			}
			judged = true
		}
	}
	if judged {
		return FallbackNoRelevant
	}
	return ""
}
