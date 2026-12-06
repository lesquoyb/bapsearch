package rank

import (
	"context"
	"sync"
	"time"
)

// ParallelismReport is what MeasureParallelism found.
type ParallelismReport struct {
	// Slots is how many requests the server says it runs at once.
	Slots int
	// One is the time to score one document alone; Together the time to
	// score Slots documents sent at once.
	One, Together time.Duration
	// Chosen is how many documents to keep in flight.
	Chosen int
}

// MeasureParallelism decides how many documents to keep in flight with a
// ranker. A server's slots only help if running them together is faster
// than one after another: on a GPU they share the work; on a CPU the cores
// are shared, four at once make each four times slower and the best
// passage's score arrives four times later. Slots are kept when they at
// least double the throughput; otherwise one document at a time.
func MeasureParallelism(ctx context.Context, r Ranker, need, doc string) (ParallelismReport, error) {
	report := ParallelismReport{Slots: Parallelism(ctx, r), Chosen: 1}
	if report.Slots <= 1 {
		return report, nil
	}
	// The first call may pay for loading the model: it is not timed.
	if _, err := r.Score(ctx, need, []string{doc}); err != nil {
		return report, err
	}
	start := time.Now()
	if _, err := r.Score(ctx, need, []string{doc}); err != nil {
		return report, err
	}
	report.One = time.Since(start)

	start = time.Now()
	errs := make([]error, report.Slots)
	var wg sync.WaitGroup
	for i := range report.Slots {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errs[i] = r.Score(ctx, need, []string{doc})
		}(i)
	}
	wg.Wait()
	report.Together = time.Since(start)
	for _, err := range errs {
		if err != nil {
			return report, err
		}
	}
	if report.Together*2 <= report.One*time.Duration(report.Slots) {
		report.Chosen = report.Slots
	}
	return report, nil
}
