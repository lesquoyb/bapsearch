package timeline

import (
	"strings"
	"testing"
	"time"

	"github.com/lesquoyb/bapsearch/internal/events"
)

func TestBuild(t *testing.T) {
	start := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	at := func(ms int) time.Time { return start.Add(time.Duration(ms) * time.Millisecond) }
	list := []events.Event{
		{RunID: "r", Seq: 1, Type: events.RunStarted, At: at(0)},
		{RunID: "r", Seq: 2, Type: "results.raw", At: at(800)},
		{RunID: "r", Seq: 3, Type: "answer.delta", At: at(1500)},
		{RunID: "r", Seq: 4, Type: "results.raw", At: at(1700)},
		{RunID: "r", Seq: 5, Type: "answer.delta", At: at(2900)},
		{RunID: "r", Seq: 6, Type: events.RunDone, At: at(3000)},
	}
	tl := Build(list)
	if tl.Total != 3*time.Second || len(tl.Steps) != 4 {
		t.Fatalf("timeline = %+v", tl)
	}
	raw := tl.Steps[1]
	if raw.Type != "results.raw" || raw.First != 800*time.Millisecond || raw.Last != 1700*time.Millisecond || raw.Count != 2 {
		t.Fatalf("results.raw = %+v", raw)
	}
	var out strings.Builder
	tl.Print(&out)
	if !strings.Contains(out.String(), "answer.delta") || !strings.Contains(out.String(), "1500 ms") {
		t.Fatalf("print = %s", out.String())
	}
	if empty := Build(nil); empty.RunID != "" || len(empty.Steps) != 0 || empty.Total != 0 {
		t.Fatal("empty journal must give an empty timeline")
	}
}
