package check

import (
	"context"
	"strings"
	"testing"

	"github.com/lesquoyb/bapsearch/internal/config"
	"github.com/lesquoyb/bapsearch/internal/llm"
)

type fakeGenerator struct {
	result llm.Result
	info   llm.ModelInfo
	err    error
}

func (f fakeGenerator) Stream(ctx context.Context, req llm.ChatRequest, onDelta func(llm.Delta)) (llm.Result, error) {
	return f.result, nil
}
func (f fakeGenerator) Info(ctx context.Context) (llm.ModelInfo, error) { return f.info, f.err }
func (f fakeGenerator) CountTokens(ctx context.Context, m []llm.Message) (llm.TokenCount, error) {
	return llm.TokenCount{Tokens: 30, Exact: true}, nil
}

type fakeScorer struct{ inverted bool }

func (f fakeScorer) Score(ctx context.Context, req llm.ScoreRequest) ([]float64, error) {
	if f.inverted {
		return []float64{0.9, 0.1}, nil
	}
	return []float64{0.1, 0.9}, nil
}
func (f fakeScorer) Info(ctx context.Context) (llm.ModelInfo, error) {
	return llm.ModelInfo{ContextTokens: 512, ContextSource: "config"}, nil
}
func (f fakeScorer) CountTokens(ctx context.Context, text string) (llm.TokenCount, error) {
	return llm.TokenCount{Tokens: len(strings.Fields(text)), Exact: true}, nil
}
func (f fakeScorer) PassageBudget(ctx context.Context, instruction, query string) (llm.TokenCount, error) {
	return llm.TokenCount{Tokens: 512 - len(strings.Fields(instruction+" "+query)) - 4, Exact: true}, nil
}

func healthy() fakeGenerator {
	return fakeGenerator{
		result: llm.Result{Content: "OK", Usage: &llm.Usage{PromptTokens: 10, CompletionTokens: 2}},
		info:   llm.ModelInfo{ContextTokens: 8192, ContextSource: "llama.cpp /props"},
	}
}

func TestHealthySetupPasses(t *testing.T) {
	report := Run(context.Background(), config.Defaults(), healthy(), fakeScorer{})
	if report.Failed() {
		var b strings.Builder
		report.Print(&b)
		t.Fatalf("unexpected failure:\n%s", b.String())
	}
}

func TestThinkingIsAWarning(t *testing.T) {
	gen := healthy()
	gen.result.Reasoning = "hmm"
	report := Run(context.Background(), config.Defaults(), gen, nil)
	found := false
	for _, line := range report.Lines {
		if line.Name == "generator thinking" && line.Level == Warn {
			found = true
		}
	}
	if !found {
		t.Fatal("reasoning tokens must raise a warning")
	}
}

// A thinking model that burns the whole probe on reasoning must fail with a
// remedy, not a bare "empty reply".
func TestThinkingThatNeverAnswersFails(t *testing.T) {
	gen := healthy()
	gen.result.Content = ""
	gen.result.Reasoning = "Thinking Process: 1. Analyze the request..."
	gen.result.FinishReason = "length"
	report := Run(context.Background(), config.Defaults(), gen, nil)
	if !report.Failed() {
		t.Fatal("a reply made only of reasoning must fail")
	}
	for _, line := range report.Lines {
		if line.Name == "generator thinking" && line.Level == Fail {
			if !strings.Contains(line.Detail, "enable_thinking") || !strings.Contains(line.Detail, `"length"`) {
				t.Fatalf("the failure must name the cause and the remedy: %s", line.Detail)
			}
			return
		}
	}
	t.Fatal("no generator thinking failure line")
}

func TestUnknownContextFails(t *testing.T) {
	gen := healthy()
	gen.err = llm.ErrContextUnknown
	if !Run(context.Background(), config.Defaults(), gen, nil).Failed() {
		t.Fatal("an unknown context must fail the check")
	}
}

func TestNonRankingScorerFails(t *testing.T) {
	if !Run(context.Background(), config.Defaults(), healthy(), fakeScorer{inverted: true}).Failed() {
		t.Fatal("a scorer ranking the irrelevant document first must fail")
	}
}
