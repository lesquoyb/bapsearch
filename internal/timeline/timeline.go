// Package timeline turns a run's event journal into a latency report: when
// each kind of event first and last happened, relative to the run's start.
// Since every step of the pipeline publishes events, this is the latency
// harness: no separate instrumentation to keep in sync with the code.
package timeline

import (
	"fmt"
	"io"
	"time"

	"github.com/lesquoyb/bapsearch/internal/events"
)

// Step summarises one event type.
type Step struct {
	Type  string
	First time.Duration // since run start
	Last  time.Duration
	Count int
}

// Timeline is a run's latency report.
type Timeline struct {
	RunID string
	Start time.Time
	Total time.Duration // start to last event
	Steps []Step        // in order of first occurrence
}

// Build computes the timeline of a run's events (in seq order).
func Build(list []events.Event) Timeline {
	if len(list) == 0 {
		return Timeline{}
	}
	t := Timeline{RunID: list[0].RunID, Start: list[0].At}
	index := map[string]int{}
	for _, ev := range list {
		offset := ev.At.Sub(t.Start)
		position, ok := index[ev.Type]
		if !ok {
			index[ev.Type] = len(t.Steps)
			t.Steps = append(t.Steps, Step{Type: ev.Type, First: offset, Last: offset, Count: 1})
			continue
		}
		step := &t.Steps[position]
		step.Last = offset
		step.Count++
	}
	t.Total = list[len(list)-1].At.Sub(t.Start)
	return t
}

// Print writes the timeline as a table.
func (t Timeline) Print(w io.Writer) {
	fmt.Fprintf(w, "run %s — started %s — total %s\n", t.RunID, t.Start.Format(time.RFC3339), t.Total)
	fmt.Fprintf(w, "%-28s %10s %10s %7s\n", "event", "first", "last", "count")
	for _, step := range t.Steps {
		fmt.Fprintf(w, "%-28s %10s %10s %7d\n", step.Type, ms(step.First), ms(step.Last), step.Count)
	}
}

func ms(d time.Duration) string {
	return fmt.Sprintf("%d ms", d.Milliseconds())
}
