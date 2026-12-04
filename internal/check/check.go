// Package check verifies, against the real model servers, everything
// bapsearch relies on: streaming, reasoning switched off, the real context
// window, token counting, and a scorer that ranks sensibly. Silent
// misconfigurations (a chat model used for ranking, thinking left on, an
// unknown context size) are exactly what made the prototype fail in hidden
// ways; this makes them loud.
package check

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/lesquoyb/bapsearch/internal/config"
	"github.com/lesquoyb/bapsearch/internal/llm"
	"github.com/lesquoyb/bapsearch/internal/rank"
)

// Level of a check line.
type Level string

// Levels.
const (
	OK   Level = "OK"
	Warn Level = "WARN"
	Fail Level = "FAIL"
	Info Level = "INFO"
)

// Line is one reported result.
type Line struct {
	Level  Level
	Name   string
	Detail string
}

// Report collects lines.
type Report struct {
	Lines []Line
}

func (r *Report) add(level Level, name, format string, args ...any) {
	r.Lines = append(r.Lines, Line{Level: level, Name: name, Detail: fmt.Sprintf(format, args...)})
}

// Failed reports whether any check failed.
func (r *Report) Failed() bool {
	for _, line := range r.Lines {
		if line.Level == Fail {
			return true
		}
	}
	return false
}

// Print writes the report.
func (r *Report) Print(w io.Writer) {
	for _, line := range r.Lines {
		fmt.Fprintf(w, "[%-4s] %-22s %s\n", line.Level, line.Name, line.Detail)
	}
}

// Run executes every check. scorer may be nil (no scorer configured).
func Run(ctx context.Context, cfg config.Config, generator llm.Generator, scorer llm.Scorer) *Report {
	report := &Report{}
	report.add(Info, "generator", "%s model=%q", cfg.Models.Generator.BaseURL, cfg.Models.Generator.Model)
	checkGenerator(ctx, report, generator)
	if scorer == nil {
		report.add(Info, "scorer", "none configured: ranking will use BM25 (no model)")
	} else {
		report.add(Info, "scorer", "%s model=%q", cfg.Models.Scorer.BaseURL, cfg.Models.Scorer.Model)
		checkScorer(ctx, report, scorer)
	}
	refine := cfg.Rank.RefineModel(cfg.Models.Scorer)
	report.add(Info, "ranking", "%s, refined by %s within %s of the last page", cfg.Rank.Cheap, refine, cfg.Rank.Deadline.Duration)
	if refine == "judge" {
		judge, ok := generator.(llm.Judge)
		if !ok {
			report.add(Fail, "judge", "this generator cannot judge (no yes/no support)")
		} else {
			checkJudge(ctx, report, judge)
		}
	}
	return report
}

// checkJudge asks the generator the scorer cases as yes/no questions.
func checkJudge(ctx context.Context, report *Report, judge llm.Judge) {
	for index, c := range scorerCases {
		name := fmt.Sprintf("judge #%d", index+1)
		start := time.Now()
		var yes [2]llm.Judgement
		failed := false
		for i, doc := range []string{c.irrelevant, c.relevant} {
			judgement, err := judge.Judge(ctx, []llm.Message{
				{Role: "system", Content: rank.JudgePrompt},
				{Role: "user", Content: rank.JudgeQuestion(c.query, doc)},
			})
			if err != nil {
				report.add(Fail, name, "%v", err)
				failed = true
				break
			}
			yes[i] = judgement
		}
		if failed {
			continue
		}
		if !yes[0].FromLogprobs || !yes[1].FromLogprobs {
			report.add(Warn, name, "the server gives no token probabilities (logprobs): judgements are all-or-nothing (answers %q, %q)",
				yes[0].Answer, yes[1].Answer)
		}
		if yes[1].Yes <= yes[0].Yes {
			report.add(Fail, name, "P(yes) relevant %.3f <= irrelevant %.3f: this model cannot judge relevance", yes[1].Yes, yes[0].Yes)
			continue
		}
		report.add(OK, name, "P(yes) relevant %.3f > irrelevant %.3f in %s", yes[1].Yes, yes[0].Yes, round(time.Since(start)))
	}
}

// thinkingHint is the remedy shown whenever the generator reasons.
const thinkingHint = "Set chat_template_kwargs = { enable_thinking = false } under [models.generator.extra_body]; " +
	"if it is already set, the model's chat template ignores it (some GGUF templates always open <think>): " +
	"serve the model with a template that honors it, see bapsearch.example.toml."

func checkGenerator(ctx context.Context, report *Report, generator llm.Generator) {
	// The probe is the only capped request in bapsearch: it must not run
	// away if the model ignores the instruction.
	probe := llm.ChatRequest{
		Messages:  []llm.Message{{Role: "user", Content: "Reply with the single word OK."}},
		MaxTokens: 32,
	}
	loading := false
	result, err := generator.Stream(ctx, probe, func(delta llm.Delta) {
		if delta.Status == llm.StatusLoading {
			loading = true
		}
	})
	if err != nil {
		report.add(Fail, "generator stream", "%v", err)
		return
	}
	if loading {
		report.add(Info, "generator stream", "the server was loading the model; the request waited for it")
	}
	speed := "n/a"
	if result.Usage != nil && result.Usage.CompletionTokens > 1 && result.Duration > result.FirstToken {
		perSecond := float64(result.Usage.CompletionTokens-1) / (result.Duration - result.FirstToken).Seconds()
		speed = fmt.Sprintf("%.1f tok/s", perSecond)
	}
	content := strings.TrimSpace(result.Content)
	reasoning := strings.TrimSpace(result.Reasoning)
	report.add(OK, "generator stream", "first token %s, total %s, %s, reply %q",
		round(result.FirstToken), round(result.Duration), speed, content)
	switch {
	case content == "" && reasoning != "":
		report.add(Fail, "generator thinking", "the model spent the whole reply thinking (%d characters, finish_reason=%q) "+
			"and never answered: thinking is on. %s", len(reasoning), result.FinishReason, thinkingHint)
	case content == "":
		report.add(Fail, "generator content", "empty reply (finish_reason=%q)", result.FinishReason)
	case reasoning != "":
		report.add(Warn, "generator thinking", "the model produced %d characters of reasoning before answering: "+
			"thinking is on and costs latency. %s", len(reasoning), thinkingHint)
	default:
		report.add(OK, "generator thinking", "off")
	}
	if result.Usage == nil {
		report.add(Warn, "generator usage", "the server reports no token usage: token counts rely on its tokenizer endpoint only")
	}

	info, err := generator.Info(ctx)
	switch {
	case errors.Is(err, llm.ErrContextUnknown):
		report.add(Fail, "generator context", "%v", err)
	case err != nil:
		report.add(Fail, "generator context", "%v", err)
	default:
		report.add(OK, "generator context", "%d tokens (from %s)", info.ContextTokens, info.ContextSource)
	}

	count, err := generator.CountTokens(ctx, []llm.Message{
		{Role: "system", Content: "You answer from the given sources and cite them."},
		{Role: "user", Content: "Quelle est la capitale de l'Australie ? What is the capital of Australia?"},
	})
	switch {
	case err != nil:
		report.add(Fail, "token counting", "%v", err)
	case count.Exact:
		report.add(OK, "token counting", "exact (server tokenizer): sample = %d tokens", count.Tokens)
	default:
		report.add(OK, "token counting", "calibrated estimate (no tokenizer endpoint): sample ≈ %d tokens", count.Tokens)
	}
}

// scorerCases must be ranked first-document-first by any sane scorer, with
// and without an instruction, in French and English.
var scorerCases = []struct {
	instruction string
	query       string
	relevant    string
	irrelevant  string
}{
	{
		query:      "Quelle est la capitale de l'Australie ?",
		relevant:   "Canberra est la capitale fédérale de l'Australie ; la ville a été choisie en 1908 comme compromis entre Sydney et Melbourne.",
		irrelevant: "Pour réussir une pâte à crêpes, mélangez la farine et les œufs, puis ajoutez le lait petit à petit.",
	},
	{
		instruction: "Does this passage contain part of the answer to the user's question?",
		query:       "How do I undo the last git commit but keep my changes?",
		relevant:    "Run git reset --soft HEAD~1: the last commit is removed and its changes stay staged in your working tree.",
		irrelevant:  "Git was created by Linus Torvalds in 2005 for the development of the Linux kernel.",
	},
}

func checkScorer(ctx context.Context, report *Report, scorer llm.Scorer) {
	info, err := scorer.Info(ctx)
	switch {
	case err != nil:
		report.add(Fail, "scorer input limit", "%v (passages are sized from it)", err)
	case strings.Contains(info.ContextSource, "probed"):
		report.add(OK, "scorer input limit", "%d tokens per query+passage (%s); passages are sized to fit. "+
			"With llama.cpp, -ub and -b raise it (up to the model's context)", info.ContextTokens, info.ContextSource)
	default:
		report.add(OK, "scorer input limit", "%d tokens per query+passage (%s)", info.ContextTokens, info.ContextSource)
	}
	for index, c := range scorerCases {
		name := fmt.Sprintf("scorer ranking #%d", index+1)
		start := time.Now()
		scores, err := scorer.Score(ctx, llm.ScoreRequest{
			Instruction: c.instruction,
			Query:       c.query,
			Documents:   []string{c.irrelevant, c.relevant},
		})
		if err != nil {
			report.add(Fail, name, "%v", err)
			continue
		}
		if scores[1] <= scores[0] {
			report.add(Fail, name, "relevant %.4f <= irrelevant %.4f: this model does not rank (is it a reranker?)", scores[1], scores[0])
			continue
		}
		report.add(OK, name, "relevant %.4f > irrelevant %.4f in %s", scores[1], scores[0], round(time.Since(start)))
	}
}

func round(d time.Duration) time.Duration {
	if d > time.Second {
		return d.Round(10 * time.Millisecond)
	}
	return d.Round(time.Millisecond)
}
