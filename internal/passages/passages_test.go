package passages

import (
	"context"
	"strings"
	"testing"

	"github.com/lesquoyb/bapsearch/internal/extract"
	"github.com/lesquoyb/bapsearch/internal/llm"
)

// wordCounter counts one token per word, plus one per line break, like a
// real tokenizer would count the newline.
type wordCounter struct{ calls int }

func (c *wordCounter) CountTokens(ctx context.Context, text string) (llm.TokenCount, error) {
	c.calls++
	return llm.TokenCount{Tokens: len(strings.Fields(text)) + strings.Count(text, "\n"), Exact: true}, nil
}

func words(n int, word string) string {
	return strings.TrimSpace(strings.Repeat(word+" ", n))
}

func doc(blocks ...extract.Block) *extract.Document {
	return &extract.Document{URL: "https://example.com/p", Title: "Page", Blocks: blocks}
}

func h(level int, text string) extract.Block {
	return extract.Block{Kind: extract.Heading, Level: level, Text: text}
}

func p(text string) extract.Block { return extract.Block{Kind: extract.Paragraph, Text: text} }

func allText(passages []Passage) string {
	var bodies []string
	for _, passage := range passages {
		bodies = append(bodies, passage.Body)
	}
	return strings.Join(strings.Fields(strings.Join(bodies, " ")), " ")
}

func TestSectionsAreBoundariesAndSmallBlocksMerge(t *testing.T) {
	d := doc(
		h(1, "Tour Eiffel"),
		p("Elle mesure 330 mètres."),
		p("Elle a été inaugurée en 1889."),
		h(2, "Construction"),
		p("Gustave Eiffel en a dirigé la construction."),
		h(2, "Visites"),
		p("Elle reçoit sept millions de visiteurs par an."),
	)
	passages, err := Split(context.Background(), d, 100, &wordCounter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(passages) != 3 {
		t.Fatalf("want one passage per section, got %d: %+v", len(passages), passages)
	}
	if passages[0].Body != "Elle mesure 330 mètres.\nElle a été inaugurée en 1889." {
		t.Fatalf("small blocks of a section must merge: %q", passages[0].Body)
	}
	if got := strings.Join(passages[1].Section, " > "); got != "Tour Eiffel > Construction" {
		t.Fatalf("section path = %q", got)
	}
	if passages[2].Text() != "Page > Tour Eiffel > Visites\nElle reçoit sept millions de visiteurs par an." {
		t.Fatalf("text = %q", passages[2].Text())
	}
	for i, passage := range passages {
		if passage.Index != i || passage.URL != d.URL || !passage.Exact {
			t.Fatalf("passage %d = %+v", i, passage)
		}
	}
}

func TestEveryPassageFitsAndNothingIsLost(t *testing.T) {
	long := []string{}
	for i := 0; i < 30; i++ {
		long = append(long, words(9, "mot")+".")
	}
	list := extract.Block{Kind: extract.List, Text: strings.Repeat("- "+words(6, "item")+"\n", 25)}
	blob := extract.Block{Kind: extract.Code, Text: strings.Repeat("x", 50)} // one huge "word"
	d := doc(h(1, "Titre"), p(strings.Join(long, " ")), list, p(words(3, "fin")), blob)

	for _, budget := range []int{12, 40, 97, 1000} {
		counter := &wordCounter{}
		passages, err := Split(context.Background(), d, budget, counter)
		if err != nil {
			t.Fatalf("budget %d: %v", budget, err)
		}
		for _, passage := range passages {
			real, _ := counter.CountTokens(context.Background(), passage.Text())
			if real.Tokens > budget || passage.Tokens != real.Tokens {
				t.Fatalf("budget %d: passage of %d tokens (recorded %d): %q", budget, real.Tokens, passage.Tokens, passage.Text())
			}
		}
		var source []string
		for _, block := range d.Blocks[1:] {
			source = append(source, block.Text)
		}
		if got, want := allText(passages), strings.Join(strings.Fields(strings.Join(source, " ")), " "); got != want {
			t.Fatalf("budget %d: text lost or reordered:\ngot  %q\nwant %q", budget, got, want)
		}
	}
}

func TestOversizedBlockSplitsAtSentencesFirst(t *testing.T) {
	d := doc(p("Première phrase assez courte. Deuxième phrase, elle aussi courte ! Troisième ? Quatrième et dernière phrase du paragraphe."))
	passages, err := Split(context.Background(), d, 12, &wordCounter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, passage := range passages {
		if !strings.HasSuffix(passage.Body, ".") && !strings.HasSuffix(passage.Body, "!") && !strings.HasSuffix(passage.Body, "?") {
			t.Fatalf("passage cut mid-sentence: %q (all: %+v)", passage.Body, passages)
		}
	}
	if len(passages) < 2 {
		t.Fatalf("expected a split, got %+v", passages)
	}
}

func TestImpossibleBudget(t *testing.T) {
	if _, err := Split(context.Background(), doc(p("x")), 0, &wordCounter{}); err == nil {
		t.Fatal("a zero budget must be an error")
	}
	if _, err := Split(context.Background(), &extract.Document{Title: words(20, "titre"), Blocks: []extract.Block{p("x")}}, 5, &wordCounter{}); err == nil {
		t.Fatal("a title over the budget must be an error, not a silent cut")
	}
}

func TestCountsAreCached(t *testing.T) {
	counter := &wordCounter{}
	d := doc(p("même texte"), h(2, "A"), p("même texte"), h(2, "B"), p("même texte"))
	if _, err := Split(context.Background(), d, 100, counter); err != nil {
		t.Fatal(err)
	}
	// 3 headers + 1 distinct block + 3 merged passages, at most.
	if counter.calls > 7 {
		t.Fatalf("%d counts for 3 identical blocks", counter.calls)
	}
}

type fakeGenerator struct{ context int }

func (f fakeGenerator) Stream(context.Context, llm.ChatRequest, func(llm.Delta)) (llm.Result, error) {
	return llm.Result{}, nil
}
func (f fakeGenerator) Info(context.Context) (llm.ModelInfo, error) {
	return llm.ModelInfo{ContextTokens: f.context}, nil
}
func (f fakeGenerator) CountTokens(context.Context, []llm.Message) (llm.TokenCount, error) {
	return llm.TokenCount{}, nil
}

func TestContextShare(t *testing.T) {
	sizer := ContextShare{Generator: fakeGenerator{context: 8192}, Text: &wordCounter{}, Pages: 8}
	budget, err := sizer.PassageBudget(context.Background(), "", "q")
	if err != nil || budget.Tokens != 1024 {
		t.Fatalf("budget = %+v, %v; want 8192 / 8", budget, err)
	}
	if _, err := (ContextShare{Generator: fakeGenerator{context: 8192}, Text: &wordCounter{}}).PassageBudget(context.Background(), "", "q"); err == nil {
		t.Fatal("zero pages must be an error")
	}
}
