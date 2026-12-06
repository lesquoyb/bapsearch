// Package dataset turns the event journal and the users' feedback into
// training data for a decision model of our own (docs/refonte.md § 10): one
// JSON line per (need, passage) read, with every signal the run left on it.
//
// Nothing leaves the machine: the export is a file, made on demand.
package dataset

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/lesquoyb/bapsearch/internal/agent"
	"github.com/lesquoyb/bapsearch/internal/engine"
	"github.com/lesquoyb/bapsearch/internal/events"
	"github.com/lesquoyb/bapsearch/internal/passages"
	"github.com/lesquoyb/bapsearch/internal/research"
	"github.com/lesquoyb/bapsearch/internal/store"
)

// Record is one passage read for one need.
type Record struct {
	RunID string    `json:"run_id"`
	Kind  string    `json:"kind"`
	User  string    `json:"user,omitempty"`
	At    time.Time `json:"at"`
	// Question is what the user asked; Need what the passage was ranked
	// for: the question, or one of its sub-questions in the advanced mode.
	Question string   `json:"question"`
	Need     string   `json:"need"`
	URL      string   `json:"url"`
	Index    int      `json:"index"`
	Title    string   `json:"title"`
	Section  []string `json:"section,omitempty"`
	Text     string   `json:"text"`
	Tokens   int      `json:"tokens"`

	// Rank is the passage's place in the final ranking for its need (1:
	// best), by the ranker RankedBy.
	Rank     int    `json:"rank,omitempty"`
	RankedBy string `json:"ranked_by,omitempty"`
	// Scores per ranker that scored it (the decision model, a judge), and
	// the decision model's verdict.
	Scores   map[string]float64 `json:"scores,omitempty"`
	Relevant *bool              `json:"relevant,omitempty"`
	// Source is its number when it was given to the generator; Cited, when
	// the answer cites it.
	Source int  `json:"source,omitempty"`
	Cited  bool `json:"cited,omitempty"`
	// Implicit and explicit signals: the page was opened; feedback on the
	// passage, its page and the answer (1, -1; 0: none or withdrawn); the
	// answer's coverage check.
	Opened         bool   `json:"opened,omitempty"`
	Feedback       int    `json:"feedback,omitempty"`
	PageFeedback   int    `json:"page_feedback,omitempty"`
	AnswerFeedback int    `json:"answer_feedback,omitempty"`
	Coverage       string `json:"coverage,omitempty"`
	// Label is the user's word on the passage (1 useful, 0 not); null when
	// they said nothing.
	Label *int `json:"label"`
}

// Journal is what the export reads.
type Journal interface {
	AllRuns(ctx context.Context) ([]store.Run, error)
	Events(ctx context.Context, runID string, afterSeq int64) ([]events.Event, bool, error)
	RunFeedback(ctx context.Context, runID string) ([]store.Feedback, error)
}

// Options choose what is exported.
type Options struct {
	// Labeled keeps only the passages the user labeled.
	Labeled bool
}

// Stats sums up an export.
type Stats struct {
	Runs, Records, Labeled, Positive, Given, Cited int
}

// Export writes the records of every run to w, as JSON lines.
func Export(ctx context.Context, j Journal, w io.Writer, opts Options) (Stats, error) {
	var stats Stats
	runs, err := j.AllRuns(ctx)
	if err != nil {
		return stats, err
	}
	encoder := json.NewEncoder(w)
	encoder.SetEscapeHTML(false)
	for _, run := range runs {
		list, _, err := j.Events(ctx, run.ID, 0)
		if err != nil {
			return stats, fmt.Errorf("run %s: %w", run.ID, err)
		}
		feedback, err := j.RunFeedback(ctx, run.ID)
		if err != nil {
			return stats, fmt.Errorf("run %s feedback: %w", run.ID, err)
		}
		records := Records(run, list, feedback)
		if len(records) > 0 {
			stats.Runs++
		}
		for _, r := range records {
			if opts.Labeled && r.Label == nil {
				continue
			}
			if err := encoder.Encode(r); err != nil {
				return stats, err
			}
			stats.Records++
			if r.Label != nil {
				stats.Labeled++
				if *r.Label == 1 {
					stats.Positive++
				}
			}
			if r.Source > 0 {
				stats.Given++
			}
			if r.Cited {
				stats.Cited++
			}
		}
	}
	return stats, nil
}

type key struct {
	need  int // 0: the run's own search; else the sub-question id
	url   string
	index int
}

// Records rebuilds a run's records from its events and feedback.
func Records(run store.Run, list []events.Event, feedback []store.Feedback) []Record {
	var input struct {
		Query string `json:"query"`
	}
	json.Unmarshal(run.Input, &input)
	needs := map[int]string{0: input.Query}

	byKey := map[key]*Record{}
	var order []key
	record := func(k key, p passages.Passage) {
		if _, ok := byKey[k]; ok {
			return
		}
		byKey[k] = &Record{RunID: run.ID, Kind: run.Kind, User: run.User, At: run.CreatedAt, Question: input.Query,
			URL: p.URL, Index: p.Index, Title: p.Title, Section: p.Section, Text: p.Body, Tokens: p.Tokens}
		order = append(order, k)
	}
	var budget *agent.Budget
	var done *agent.AnswerDone
	coverage := ""

	for _, ev := range list {
		eventType, data, need := ev.Type, ev.Data, 0
		if sub, ok := strings.CutPrefix(ev.Type, research.SubPrefix); ok {
			var wrapped struct {
				Sub  int             `json:"sub"`
				Data json.RawMessage `json:"data"`
			}
			if json.Unmarshal(ev.Data, &wrapped) != nil {
				continue
			}
			eventType, data, need = sub, wrapped.Data, wrapped.Sub
		}
		switch eventType {
		case research.EventPlan:
			var p research.Plan
			if json.Unmarshal(data, &p) == nil {
				for _, s := range p.Subquestions {
					needs[s.ID] = s.Question
				}
			}
		case engine.EventPassagesReady:
			var p engine.PassagesReady
			if json.Unmarshal(data, &p) == nil {
				for _, passage := range p.Passages {
					record(key{need, p.URL, passage.Index}, passage)
				}
			}
		case engine.EventPassagesScored:
			var p engine.PassagesScored
			if json.Unmarshal(data, &p) == nil {
				for _, s := range p.Scores {
					if r := byKey[key{need, s.URL, s.Index}]; r != nil {
						if r.Scores == nil {
							r.Scores = map[string]float64{}
						}
						r.Scores[p.Ranker] = s.Score
						if s.Relevant != nil {
							r.Relevant = s.Relevant
						}
					}
				}
			}
		case engine.EventPassagesRanked:
			var p engine.PassagesRanked
			if json.Unmarshal(data, &p) == nil && p.Final {
				for i, ref := range p.Ranking {
					if r := byKey[key{need, ref.URL, ref.Index}]; r != nil {
						r.Rank, r.RankedBy = i+1, ref.By
					}
				}
			}
		case agent.EventBudget:
			var p agent.Budget
			if json.Unmarshal(data, &p) == nil {
				budget = &p
			}
		case agent.EventAnswerDone:
			var p agent.AnswerDone
			if json.Unmarshal(data, &p) == nil {
				done = &p
			}
		case agent.EventCoverageChecked:
			var p agent.CoverageChecked
			if json.Unmarshal(data, &p) == nil {
				coverage = p.Answered
			}
		}
	}

	// The answer's sources are passages of the run's own search or, in the
	// advanced mode, of any sub-question that read them.
	given := map[[2]any]int{}
	if budget != nil {
		for _, s := range budget.Sources {
			given[[2]any{s.URL, s.Index}] = s.N
		}
	}
	cited := map[int]bool{}
	if done != nil {
		for _, n := range done.Cited {
			cited[n] = true
		}
	}
	// The last feedback given on a target wins (a click again withdraws).
	passageFeedback := map[[2]any]int{}
	pageFeedback := map[string]int{}
	opened := map[string]bool{}
	answerFeedback := 0
	for _, f := range feedback {
		switch f.Target {
		case store.FeedbackAnswer:
			answerFeedback = f.Value
		case store.FeedbackSource:
			pageFeedback[f.URL] = f.Value
		case store.FeedbackOpen:
			opened[f.URL] = true
		case store.FeedbackPassage:
			if f.Index != nil {
				passageFeedback[[2]any{f.URL, *f.Index}] = f.Value
			}
		}
	}

	records := make([]Record, 0, len(order))
	for _, k := range order {
		r := byKey[k]
		r.Need = needs[k.need]
		if r.Need == "" {
			r.Need = input.Query
		}
		id := [2]any{r.URL, r.Index}
		if n, ok := given[id]; ok {
			r.Source, r.Cited = n, cited[n]
		}
		r.Opened = opened[r.URL]
		r.Feedback = passageFeedback[id]
		r.PageFeedback = pageFeedback[r.URL]
		r.AnswerFeedback = answerFeedback
		r.Coverage = coverage
		switch r.Feedback {
		case 1:
			one := 1
			r.Label = &one
		case -1:
			zero := 0
			r.Label = &zero
		}
		records = append(records, *r)
	}
	return records
}
