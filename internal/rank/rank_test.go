package rank

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lesquoyb/bapsearch/internal/llm"
)

func TestWords(t *testing.T) {
	got := Words("L'Été 1789 : la prise de la Bastille, d'après l'histoire (n°1) — C'est Noël.")
	want := []string{"ete", "1789", "la", "prise", "de", "la", "bastille", "apres", "histoire", "1", "est", "noel"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Words = %q, want %q", got, want)
	}
}

func TestTruncate(t *testing.T) {
	stem := Truncate(5)
	for in, want := range map[string]string{"elections": "elect", "electoral": "elect", "ete": "ete", "17890": "17890", "": ""} {
		if got := stem(in); got != want {
			t.Errorf("Truncate(5)(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestBM25PrefersMatchingDocument(t *testing.T) {
	docs := []string{
		"Le climat de la région est tempéré.",
		"La tour Eiffel a été inaugurée en 1889 pour l'Exposition universelle.",
		"La tour de Pise penche.",
		"",
	}
	scores, err := BM25{}.Score(context.Background(), "quand la tour eiffel a-t-elle été inaugurée", docs)
	if err != nil {
		t.Fatal(err)
	}
	if order := Order(scores); order[0] != 1 {
		t.Fatalf("order = %v (scores %v), want document 1 first", order, scores)
	}
	if scores[3] != 0 {
		t.Fatalf("empty document scored %v", scores[3])
	}
}

func TestBM25Stemming(t *testing.T) {
	docs := []string{"résultats des élections présidentielles", "la météo de demain"}
	plain, _ := BM25{}.Score(context.Background(), "election presidentielle", docs)
	stemmed, _ := BM25{Stem: Truncate(5)}.Score(context.Background(), "election presidentielle", docs)
	if plain[0] != 0 {
		t.Fatalf("plain BM25 matched inflected forms: %v", plain)
	}
	if stemmed[0] <= 0 || stemmed[1] != 0 {
		t.Fatalf("truncated BM25 = %v, want only document 0 to match", stemmed)
	}
}

func TestOrderKeepsInputOrderOnTies(t *testing.T) {
	if got := Order([]float64{1, 3, 1, 3}); !reflect.DeepEqual(got, []int{1, 3, 0, 2}) {
		t.Fatalf("Order = %v", got)
	}
}

func TestRRF(t *testing.T) {
	scores := RRF(3, []int{0, 1, 2}, []int{2, 0, 1})
	if order := Order(scores); order[0] != 0 {
		t.Fatalf("RRF order = %v (scores %v), want 0 first", order, scores)
	}
}

type fakeJudge struct {
	yes map[string]float64
	err error
}

func (f fakeJudge) Judge(_ context.Context, messages []llm.Message) (llm.Judgement, error) {
	if f.err != nil {
		return llm.Judgement{}, f.err
	}
	for doc, yes := range f.yes {
		if strings.Contains(messages[1].Content, doc) {
			return llm.Judgement{Yes: yes, FromLogprobs: true}, nil
		}
	}
	return llm.Judgement{Yes: 0.5}, nil
}

func (fakeJudge) Slots(context.Context) int { return 2 }

func TestJudge(t *testing.T) {
	judge := Judge{Model: fakeJudge{yes: map[string]float64{"alpha": 0.9, "beta": 0.1}}, Parallel: 2}
	scores, err := judge.Score(context.Background(), "q", []string{"beta", "alpha", "gamma"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(scores, []float64{0.1, 0.9, 0.5}) {
		t.Fatalf("scores = %v", scores)
	}
	failing := Judge{Model: fakeJudge{err: errors.New("down")}}
	if _, err := failing.Score(context.Background(), "q", []string{"a"}); err == nil {
		t.Fatal("judge error was swallowed")
	}
}

// timedRanker takes delay per call; serial ones run one call at a time.
type timedRanker struct {
	delay  time.Duration
	slots  int
	serial *sync.Mutex
}

func (t timedRanker) Name() string                    { return "timed" }
func (t timedRanker) Absolute() bool                  { return true }
func (t timedRanker) Parallelism(context.Context) int { return t.slots }
func (t timedRanker) Score(_ context.Context, _ string, docs []string) ([]float64, error) {
	if t.serial != nil {
		t.serial.Lock()
		defer t.serial.Unlock()
	}
	time.Sleep(t.delay)
	return make([]float64, len(docs)), nil
}

func TestMeasureParallelism(t *testing.T) {
	ctx := context.Background()
	parallel, err := MeasureParallelism(ctx, timedRanker{delay: 40 * time.Millisecond, slots: 4}, "q", "doc")
	if err != nil || parallel.Chosen != 4 {
		t.Fatalf("slots that share the work are used: %+v, %v", parallel, err)
	}
	serial, err := MeasureParallelism(ctx, timedRanker{delay: 40 * time.Millisecond, slots: 4, serial: &sync.Mutex{}}, "q", "doc")
	if err != nil || serial.Chosen != 1 {
		t.Fatalf("slots that only queue are not: %+v, %v", serial, err)
	}
	single, err := MeasureParallelism(ctx, timedRanker{slots: 1}, "q", "doc")
	if err != nil || single.Chosen != 1 || single.One != 0 {
		t.Fatalf("one slot needs no measure: %+v, %v", single, err)
	}
}
