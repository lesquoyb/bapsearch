package eval

import (
	"context"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/lesquoyb/bapsearch/internal/search"
)

// EngineStats aggregates one engine's behaviour over the evaluation set.
type EngineStats struct {
	Engine    string
	Queries   int
	OK        int            // answered with at least one result
	Empty     int            // answered without results
	Errors    map[string]int // failure reason → count
	Durations []time.Duration
	Results   int // total results returned
	// AnswerHits counts questions where one of the engine's results has the
	// expected answer in its title or snippet (a cheap relevance proxy; the
	// pages themselves are judged later in the pipeline).
	AnswerHits int
	Answerable int
	// TopShare counts results of this engine that made the fused top 10.
	TopShare int
	// Unique counts fused top-10 results that only this engine returned.
	Unique int
}

// QueryTiming is how one question went for the whole search.
type QueryTiming struct {
	ID string
	// FirstResults is when the first engine with results answered.
	FirstResults time.Duration
	// AllDone is when the last engine answered.
	AllDone time.Duration
	Results int
	Failed  bool
}

// EngineStudy is the result of MeasureEngines.
type EngineStudy struct {
	Engines []*EngineStats
	Queries []QueryTiming
}

// MeasureEngines runs every question through the provider (all engines in
// parallel, as in production) and aggregates per-engine statistics. pause
// spaces questions to stay polite with the upstream engines.
func MeasureEngines(ctx context.Context, provider *search.SearXNG, questions []Question, pause time.Duration, progress io.Writer) (EngineStudy, error) {
	stats := map[string]*EngineStats{}
	var study EngineStudy
	for _, name := range provider.Engines() {
		s := &EngineStats{Engine: name, Errors: map[string]int{}}
		stats[name] = s
		study.Engines = append(study.Engines, s)
	}
	for index, q := range questions {
		if index > 0 && pause > 0 {
			select {
			case <-time.After(pause):
			case <-ctx.Done():
				return study, ctx.Err()
			}
		}
		start := time.Now()
		timing := QueryTiming{ID: q.ID}
		outcome, err := provider.Search(ctx, search.Query{Text: q.Question, Language: q.Lang}, func(u search.Update) {
			if u.Engine.OK() && timing.FirstResults == 0 {
				timing.FirstResults = time.Since(start)
			}
		})
		timing.AllDone = time.Since(start)
		timing.Results = len(outcome.Results)
		timing.Failed = err != nil
		study.Queries = append(study.Queries, timing)
		if ctx.Err() != nil {
			return study, ctx.Err()
		}

		for _, report := range outcome.Engines {
			s := stats[report.Engine]
			s.Queries++
			s.Durations = append(s.Durations, report.Duration)
			s.Results += report.Results
			switch {
			case report.Error != "":
				s.Errors[report.Error]++
			case report.Results == 0:
				s.Empty++
			default:
				s.OK++
			}
		}
		answerable := len(q.ExpectAny) > 0 || len(q.ExpectAll) > 0
		hit := map[string]bool{}
		for rank, result := range outcome.Results {
			if answerable && q.Matches(result.Title+" "+result.Snippet) {
				for _, engine := range result.Engines {
					hit[engine] = true
				}
			}
			if rank < 10 {
				for _, engine := range result.Engines {
					stats[engine].TopShare++
				}
				if len(result.Engines) == 1 {
					stats[result.Engines[0]].Unique++
				}
			}
		}
		if answerable {
			for _, s := range study.Engines {
				s.Answerable++
				if hit[s.Engine] {
					s.AnswerHits++
				}
			}
		}
		if progress != nil {
			fmt.Fprintf(progress, "%2d/%d %-28s first %-6s all %-6s %3d results\n", index+1, len(questions), q.ID,
				roundMS(timing.FirstResults), roundMS(timing.AllDone), timing.Results)
		}
	}
	return study, nil
}

// Percentile returns the p-th percentile (0–100) of durations.
func Percentile(durations []time.Duration, p float64) time.Duration {
	if len(durations) == 0 {
		return 0
	}
	sorted := append([]time.Duration(nil), durations...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	index := int(float64(len(sorted)-1) * p / 100)
	return sorted[index]
}

// Print writes the per-engine table and the overall timings.
func (s EngineStudy) Print(w io.Writer) {
	fmt.Fprintf(w, "\n%-12s %5s %5s %6s %6s %6s %7s %7s %6s %6s  %s\n",
		"engine", "ok%", "empty", "p50", "p90", "max", "res/q", "answer%", "top10", "unique", "errors")
	engines := append([]*EngineStats(nil), s.Engines...)
	sort.SliceStable(engines, func(i, j int) bool { return engines[i].OK > engines[j].OK })
	for _, e := range engines {
		var errs []string
		for reason, count := range e.Errors {
			errs = append(errs, fmt.Sprintf("%s×%d", reason, count))
		}
		sort.Strings(errs)
		fmt.Fprintf(w, "%-12s %5.0f %5d %6s %6s %6s %7.1f %7.0f %6d %6d  %s\n",
			e.Engine, pct(e.OK, e.Queries), e.Empty,
			roundMS(Percentile(e.Durations, 50)), roundMS(Percentile(e.Durations, 90)), roundMS(Percentile(e.Durations, 100)),
			float64(e.Results)/float64(max(e.Queries, 1)), pct(e.AnswerHits, e.Answerable), e.TopShare, e.Unique,
			strings.Join(errs, ", "))
	}
	var first, all []time.Duration
	failed := 0
	for _, q := range s.Queries {
		if q.Failed || q.FirstResults == 0 {
			failed++
		} else {
			first = append(first, q.FirstResults)
		}
		all = append(all, q.AllDone)
	}
	fmt.Fprintf(w, "\nqueries: %d, without any result: %d\n", len(s.Queries), failed)
	fmt.Fprintf(w, "first results: p50 %s, p90 %s, max %s\n",
		roundMS(Percentile(first, 50)), roundMS(Percentile(first, 90)), roundMS(Percentile(first, 100)))
	fmt.Fprintf(w, "all engines done: p50 %s, p90 %s, max %s\n",
		roundMS(Percentile(all, 50)), roundMS(Percentile(all, 90)), roundMS(Percentile(all, 100)))
}

func pct(part, total int) float64 {
	if total == 0 {
		return 0
	}
	return 100 * float64(part) / float64(total)
}

func roundMS(d time.Duration) time.Duration { return d.Round(10 * time.Millisecond) }
