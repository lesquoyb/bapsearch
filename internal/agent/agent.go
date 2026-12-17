// Package agent turns a search's ranked passages into a cited answer
// (docs/refonte.md § 6–8). It chooses the passages the generator reads
// within its real context window and says what it left out (budget),
// streams the answer, links each [n] to its passage as it appears, and
// checks afterwards whether the question was answered.
//
// No size is configured: the room for passages is the generator's context
// minus the prompt and a reserve for the answer equal to one page's share
// of the context (context ÷ read.sources, as at level 0); the answer may
// use whatever the prompt leaves.
package agent

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lesquoyb/bapsearch/internal/engine"
	"github.com/lesquoyb/bapsearch/internal/llm"
	"github.com/lesquoyb/bapsearch/internal/passages"
)

// Event types published while answering.
const (
	EventBudget          = "budget"           // the passages given to the generator, and those left out
	EventAnswerNone      = "answer.none"      // no passage was judged relevant: no answer is written
	EventAnswerStatus    = "answer.status"    // the generator's server is loading the model
	EventAnswerReasoning = "answer.reasoning" // reasoning, when the model thinks despite being asked not to
	EventAnswerDelta     = "answer.delta"     // a piece of the answer
	EventAnswerCitation  = "answer.citation"  // a source number cited for the first time
	EventAnswerDone      = "answer.done"      // the whole answer and its citations
	EventCoverageChecked = "coverage.checked" // was the question answered?
	EventCoverageFailed  = "coverage.failed"  // the check could not run (the answer stands)
)

// Which ranked passages the generator reads.
const (
	// PassagesRelevant: only the passages the decision model judged
	// relevant, best first. When it judged passages but none relevant, no
	// answer is written (answer.none): better said than guessed (§ 8).
	PassagesRelevant = "relevant"
	// PassagesUnrejected: every passage but those it judged irrelevant, in
	// ranking order, as long as they fit.
	PassagesUnrejected = "unrejected"
	// PassagesAll: every passage in ranking order, as long as they fit.
	PassagesAll = "all"
)

// Coverage checks.
const (
	CoverageGenerator = "generator" // the generator says, in JSON, whether the answer answers
	CoverageOff       = "off"
)

// Config holds the agent's choices.
type Config struct {
	// Passages is PassagesRelevant, PassagesUnrejected or PassagesAll.
	Passages string
	// Sources is read.sources: the answer's reserve is one page's share of
	// the context.
	Sources int
	// Coverage is CoverageGenerator or CoverageOff.
	Coverage string
	// Deadline bounds the time the generator may spend reading the prompt
	// (the wait for the first token once passages are ranked): passages go
	// in only as long as their reading fits, at the speed measured on the
	// server's previous requests. The best passage always goes in, and the
	// ones the search asks to keep (engine.Found.Keep). 0: only the context
	// bounds the prompt.
	Deadline time.Duration
}

// Agent writes cited answers.
type Agent struct {
	gen  llm.Generator
	text passages.Counter // the generator's tokenizer for bare text
	cfg  Config
	// speed is shared with the agents WithDeadline makes: one generator,
	// one speed.
	speed *speed
}

// speed is what is measured of the generator's prompt reading.
type speed struct {
	mu sync.Mutex
	// rate is the reading speed (tokens/s, 0: not measured yet); prefix
	// the size of the fixed start of every prompt (instructions and
	// examples), which the server keeps cached.
	rate   float64
	prefix int
}

// New creates an agent. text counts bare text with the generator's
// tokenizer (openai.Generator.TextCounter).
func New(gen llm.Generator, text passages.Counter, cfg Config) *Agent {
	return &Agent{gen: gen, text: text, cfg: cfg, speed: &speed{}}
}

// WithDeadline is the same agent with another reading-time bound (0: only
// the context bounds the prompt), sharing what was measured of the
// generator's speed.
func (a *Agent) WithDeadline(d time.Duration) *Agent {
	c := *a
	c.cfg.Deadline = d
	return &c
}

// Event payloads.
type (
	// Source is a passage given to the generator as [N].
	Source struct {
		N        int      `json:"n"`
		URL      string   `json:"url"`
		Index    int      `json:"index"`
		Title    string   `json:"title"`
		Section  []string `json:"section,omitempty"`
		Score    float64  `json:"score"`
		By       string   `json:"by"`
		Relevant *bool    `json:"relevant,omitempty"`
		Tokens   int      `json:"tokens"`
	}
	Budget struct {
		// Mode is the passage choice applied; ModeReason says why it is not
		// the configured one.
		Mode          string `json:"mode"`
		ModeReason    string `json:"mode_reason,omitempty"`
		ContextTokens int    `json:"context_tokens"`
		// ReserveTokens is kept for the answer; the answer may use all that
		// the prompt leaves (ContextTokens − PromptTokens).
		ReserveTokens int      `json:"reserve_tokens"`
		PromptTokens  int      `json:"prompt_tokens"`
		Exact         bool     `json:"exact"`
		Sources       []Source `json:"sources"`
		Ranked        int      `json:"ranked"`
		// Left out: judged irrelevant, not reached by the decision model
		// (relevant mode), no room left in the context, or no time left to
		// read them (Deadline).
		Irrelevant int `json:"irrelevant"`
		Unjudged   int `json:"unjudged"`
		NoRoom     int `json:"no_room"`
		NoTime     int `json:"no_time"`
		// OverTime passages were given although their reading passes the
		// time bound: the best one, and those the search asked to keep
		// (engine.Found.Keep: the best of each sub-question).
		OverTime int `json:"over_time,omitempty"`
		// ReadTokensPerS is the generator's measured reading speed (0: not
		// known yet), which the time bound uses if there is one; ReadTokens
		// the tokens the server is expected to read (the prompt minus its
		// cached start). Together they announce the wait for the answer.
		ReadTokensPerS float64 `json:"read_tokens_per_s,omitempty"`
		ReadTokens     int     `json:"read_tokens,omitempty"`
	}
	AnswerNone struct {
		Reason string `json:"reason"`
		Judged int    `json:"judged"`
		// Best is the passage the decision model found closest.
		Best *Source `json:"best,omitempty"`
	}
	AnswerStatus struct {
		Status string `json:"status"`
	}
	AnswerDelta struct {
		Text string `json:"text"`
	}
	Citation struct {
		N   int    `json:"n"`
		URL string `json:"url,omitempty"`
		// Valid is false when N names no source given to the generator.
		Valid bool `json:"valid"`
	}
	AnswerDone struct {
		Text string `json:"text"`
		// Cited lists the valid source numbers cited, in order of first
		// citation; Invalid the numbers that name no source.
		Cited            []int  `json:"cited"`
		Invalid          []int  `json:"invalid,omitempty"`
		FinishReason     string `json:"finish_reason,omitempty"`
		PromptTokens     int    `json:"prompt_tokens,omitempty"`
		CompletionTokens int    `json:"completion_tokens,omitempty"`
		FirstTokenMS     int64  `json:"first_token_ms"`
		DurationMS       int64  `json:"duration_ms"`
	}
	CoverageChecked struct {
		// Answered is "yes", "partly" or "no".
		Answered   string `json:"answered"`
		Missing    string `json:"missing,omitempty"`
		By         string `json:"by"`
		DurationMS int64  `json:"duration_ms"`
	}
	CoverageFailed struct {
		Error string `json:"error"`
	}
)

// Answer writes the answer to question from what the search found.
func (a *Agent) Answer(ctx context.Context, run engine.Emitter, question string, found engine.Found) error {
	budget, prompt, err := a.Prepare(ctx, question, found)
	if errors.Is(err, ErrNoneRelevant) {
		none := AnswerNone{Reason: "the decision model judged no passage relevant", Judged: budget.Irrelevant}
		for _, p := range found.Passages {
			if p.Relevant != nil {
				s := source(0, p, 0)
				none.Best = &s
				break
			}
		}
		if len(found.Passages) == 0 {
			none.Reason = "no passage was read"
		}
		run.Emit(EventAnswerNone, none)
		return nil
	}
	if err != nil {
		return err
	}
	run.Emit(EventBudget, budget)
	done, err := a.Write(ctx, run, prompt, budget)
	if err != nil {
		return err
	}
	if emptyAnswer(question, done.Text) {
		run.Emit(EventAnswerNone, AnswerNone{Reason: "the model returned no answer"})
		return nil
	}
	run.Emit(EventAnswerDone, done)
	if a.cfg.Coverage == CoverageGenerator {
		coverage, err := a.CheckCoverage(ctx, question, done.Text)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			run.Emit(EventCoverageFailed, CoverageFailed{Error: err.Error()})
			return nil
		}
		run.Emit(EventCoverageChecked, coverage)
	}
	return nil
}

func emptyAnswer(question, answer string) bool {
	normalize := func(text string) string {
		return strings.TrimRight(strings.Join(strings.Fields(text), " "), "?!.,؟")
	}
	query, reply := normalize(question), normalize(answer)
	return reply == "" || strings.Contains(query, " ") && strings.EqualFold(reply, query)
}

// ErrNoneRelevant: in relevant mode, no passage was judged relevant (or
// none was read).
var ErrNoneRelevant = errors.New("no passage judged relevant")

// Prompt is what the generator is asked.
type Prompt struct {
	Messages  []llm.Message
	MaxTokens int
}

// Prepare chooses the passages and builds the prompt. It fails with
// ErrNoneRelevant (budget.Irrelevant says how many were judged irrelevant)
// when there is nothing to give.
func (a *Agent) Prepare(ctx context.Context, question string, found engine.Found) (Budget, Prompt, error) {
	ranked := found.Passages
	budget := Budget{Mode: a.cfg.Passages, Ranked: len(ranked)}
	// Read whatever the time: the best passage, and the first found.Keep.
	keep := map[engine.PassageKey]bool{}
	for _, p := range ranked[:min(max(found.Keep, 0), len(ranked))] {
		keep[engine.PassageKey{URL: p.URL, Index: p.Index}] = true
	}
	if budget.Mode == "" {
		budget.Mode = PassagesRelevant
	}
	judged := 0
	for _, p := range ranked {
		if p.Relevant != nil {
			judged++
		}
	}
	if judged == 0 && budget.Mode != PassagesAll {
		budget.ModeReason = "no passage was judged by a decision model"
		budget.Mode = PassagesAll
	}
	var candidates []engine.RankedPassage
	for _, p := range ranked {
		switch {
		case budget.Mode == PassagesAll:
			candidates = append(candidates, p)
		case p.Relevant != nil && !*p.Relevant:
			budget.Irrelevant++
		case p.Relevant == nil && budget.Mode == PassagesRelevant:
			budget.Unjudged++
		default:
			candidates = append(candidates, p)
		}
	}
	if len(candidates) == 0 {
		return budget, Prompt{}, ErrNoneRelevant
	}

	info, err := a.gen.Info(ctx)
	if err != nil {
		return budget, Prompt{}, fmt.Errorf("answer: generator context: %w", err)
	}
	if a.cfg.Sources <= 0 {
		return budget, Prompt{}, fmt.Errorf("answer: sources must be positive, got %d", a.cfg.Sources)
	}
	budget.ContextTokens = info.ContextTokens
	budget.ReserveTokens = info.ContextTokens / a.cfg.Sources
	limit := info.ContextTokens - budget.ReserveTokens

	base, err := a.gen.CountTokens(ctx, Messages(question, nil))
	if err != nil {
		return budget, Prompt{}, fmt.Errorf("answer: counting the prompt: %w", err)
	}
	room := limit - base.Tokens
	// Time: what the server can read before the deadline, beyond the
	// question (the cached start costs nothing).
	timeRoom := -1
	if rate, prefix := a.readingSpeed(ctx); rate > 0 {
		budget.ReadTokensPerS = rate
		if a.cfg.Deadline > 0 {
			timeRoom = int(rate*a.cfg.Deadline.Seconds()) - (base.Tokens - prefix)
		}
	}
	var given []Source
	var blocks []string
	used := 0
	for _, p := range candidates {
		block := sourceBlock(len(given)+1, p.Passage)
		count, err := a.text.CountTokens(ctx, block+sourceSeparator)
		if err != nil {
			return budget, Prompt{}, fmt.Errorf("answer: counting a passage: %w", err)
		}
		if used+count.Tokens > room {
			budget.NoRoom++
			continue
		}
		if timeRoom >= 0 && used+count.Tokens > timeRoom {
			if len(given) > 0 && !keep[engine.PassageKey{URL: p.URL, Index: p.Index}] {
				budget.NoTime++
				continue
			}
			budget.OverTime++
		}
		used += count.Tokens
		given = append(given, source(len(given)+1, p, count.Tokens))
		blocks = append(blocks, block)
	}
	// The sum of the parts can differ from the whole by a token at each
	// boundary: the exact count of the whole decides.
	for {
		messages := Messages(question, blocks)
		count, err := a.gen.CountTokens(ctx, messages)
		if err != nil {
			return budget, Prompt{}, fmt.Errorf("answer: counting the prompt: %w", err)
		}
		if count.Tokens <= limit || len(blocks) == 0 {
			if count.Tokens > limit {
				return budget, Prompt{}, fmt.Errorf("answer: the question alone (%d tokens) leaves no room in the generator's context (%d tokens, %d kept for the answer)",
					count.Tokens, info.ContextTokens, budget.ReserveTokens)
			}
			if len(given) == 0 {
				return budget, Prompt{}, fmt.Errorf("answer: no passage fits the generator's context (%d tokens, %d kept for the answer, %d for the question)",
					info.ContextTokens, budget.ReserveTokens, base.Tokens)
			}
			budget.Sources, budget.PromptTokens, budget.Exact = given, count.Tokens, count.Exact
			if budget.ReadTokensPerS > 0 {
				_, prefix := a.readingSpeed(ctx)
				budget.ReadTokens = count.Tokens - prefix
			}
			return budget, Prompt{Messages: messages, MaxTokens: info.ContextTokens - count.Tokens}, nil
		}
		blocks, given = blocks[:len(blocks)-1], given[:len(given)-1]
		budget.NoRoom++
	}
}

func source(n int, p engine.RankedPassage, tokens int) Source {
	return Source{N: n, URL: p.URL, Index: p.Index, Title: p.Title, Section: p.Section, Score: p.Score, By: p.By, Relevant: p.Relevant, Tokens: tokens}
}

// SystemPrompt asks for a cited answer from the sources alone. English is
// the language small models follow best; the answer follows the question's.
const SystemPrompt = `You answer the user's question from the numbered sources you are given, and from nothing else.
- After each statement, cite the sources that support it with their numbers in square brackets, like [1] or [2][3].
- If the sources do not answer the question, say so plainly and say what they do cover; never guess.
- Answer in the language of the question. Start with the direct answer, then the useful details.`

// Examples are two worked exchanges, one French, one English, put before
// every question. Measured on Qwen3.5-2B: with the instructions alone a
// small model cites nothing; with one example it cites, but answers an
// English question in the example's language; with one per language it
// cites each statement and keeps the question's language. They are the
// same in every prompt, so the server's prompt cache reads them once.
var Examples = []llm.Message{
	{Role: "user", Content: `Sources:

[1] Tour Eiffel — Wikipédia
https://fr.example.org/tour-eiffel
La tour Eiffel est une tour de fer puddlé de 330 mètres de hauteur située à Paris. Elle a été construite par Gustave Eiffel pour l'Exposition universelle de 1889.

[2] Visiter la tour Eiffel
https://www.example.com/visite
La tour accueille près de sept millions de visiteurs par an. Trois étages sont ouverts au public.

Question: Quand la tour Eiffel a-t-elle été construite et combien mesure-t-elle ?`},
	{Role: "assistant", Content: "La tour Eiffel a été construite pour l'Exposition universelle de 1889 [1]. Elle mesure 330 mètres [1] et reçoit près de sept millions de visiteurs par an [2]."},
	{Role: "user", Content: `Sources:

[1] Great Wall of China — Encyclopedia
https://en.example.org/great-wall
The Great Wall of China is a series of fortifications built across northern China. Its best-known sections were built during the Ming dynasty (1368–1644).

[2] Visiting the Great Wall
https://www.example.com/great-wall
The most visited section, Badaling, lies about 70 km from Beijing.

Question: When was the Great Wall of China built?`},
	{Role: "assistant", Content: "Its best-known sections were built during the Ming dynasty, between 1368 and 1644 [1]. The most visited section, Badaling, is about 70 km from Beijing [2]."},
}

const sourceSeparator = "\n\n"

// prefixMessages is the fixed start of every prompt.
func prefixMessages() []llm.Message {
	return append([]llm.Message{{Role: "system", Content: SystemPrompt}}, Examples...)
}

// Messages is the prompt for a question and its source blocks.
func Messages(question string, blocks []string) []llm.Message {
	var b strings.Builder
	if len(blocks) > 0 {
		b.WriteString("Sources:\n\n")
		for _, block := range blocks {
			b.WriteString(block)
			b.WriteString(sourceSeparator)
		}
	}
	b.WriteString("Question: ")
	b.WriteString(question)
	return append(prefixMessages(), llm.Message{Role: "user", Content: b.String()})
}

// readingSpeed is the measured prompt reading speed (0: unknown) and the
// size of the cached prompt start.
func (a *Agent) readingSpeed(ctx context.Context) (float64, int) {
	a.speed.mu.Lock()
	rate, prefix := a.speed.rate, a.speed.prefix
	a.speed.mu.Unlock()
	if prefix == 0 {
		if count, err := a.gen.CountTokens(ctx, prefixMessages()); err == nil {
			prefix = count.Tokens
			a.speed.mu.Lock()
			a.speed.prefix = prefix
			a.speed.mu.Unlock()
		}
	}
	return rate, prefix
}

// observe learns the reading speed from a reply's timings. Small reads
// (a cached prompt) say little about the speed: they are ignored.
func (a *Agent) observe(result llm.Result) {
	if result.PromptProcessed < 64 || result.PromptDuration <= 0 {
		return
	}
	rate := float64(result.PromptProcessed) / result.PromptDuration.Seconds()
	a.speed.mu.Lock()
	defer a.speed.mu.Unlock()
	if a.speed.rate == 0 {
		a.speed.rate = rate
	} else {
		a.speed.rate = (a.speed.rate + rate) / 2
	}
}

// Warm measures the generator's reading speed and puts the fixed prompt
// start in its cache, ahead of the first question. The sample source is
// new each time: a server that already read it (an earlier start, a second
// agent) would answer from its cache and measure nothing.
func (a *Agent) Warm(ctx context.Context) (float64, error) {
	sample := sourceBlock(1, passages.Passage{URL: "https://example.org/warm-up", Title: fmt.Sprintf("Warm-up %x", time.Now().UnixNano()),
		Body: strings.Repeat("The quick brown fox jumps over the lazy dog. Le vif renard brun saute par-dessus le chien paresseux. ", 12)})
	result, err := a.gen.Stream(ctx, llm.ChatRequest{Messages: Messages("Warm-up?", []string{sample}), MaxTokens: 1}, nil)
	if err != nil {
		return 0, err
	}
	a.observe(result)
	rate, _ := a.readingSpeed(ctx)
	return rate, nil
}

// sourceBlock presents passage p as source [n]: title and section, URL,
// text.
func sourceBlock(n int, p passages.Passage) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[%d] %s", n, strings.TrimSpace(p.Title))
	var section []string
	for _, heading := range p.Section {
		if heading != p.Title {
			section = append(section, heading)
		}
	}
	if len(section) > 0 {
		b.WriteString(" — ")
		b.WriteString(strings.Join(section, " › "))
	}
	b.WriteString("\n")
	b.WriteString(p.URL)
	b.WriteString("\n")
	b.WriteString(strings.TrimSpace(p.Body))
	return b.String()
}

// Write streams the answer to a prepared prompt, publishing its deltas and
// citations as they appear.
func (a *Agent) Write(ctx context.Context, run engine.Emitter, prompt Prompt, budget Budget) (AnswerDone, error) {
	byN := make(map[int]Source, len(budget.Sources))
	for _, s := range budget.Sources {
		byN[s.N] = s
	}
	var text strings.Builder
	citations := newCitations()
	start := time.Now()
	result, err := a.gen.Stream(ctx, llm.ChatRequest{Messages: prompt.Messages, MaxTokens: prompt.MaxTokens}, func(d llm.Delta) {
		if d.Status != "" {
			run.Emit(EventAnswerStatus, AnswerStatus{Status: d.Status})
		}
		if d.Reasoning != "" {
			run.Emit(EventAnswerReasoning, AnswerDelta{Text: d.Reasoning})
		}
		if d.Content == "" {
			return
		}
		run.Emit(EventAnswerDelta, AnswerDelta{Text: d.Content})
		text.WriteString(d.Content)
		for _, n := range citations.scan(text.String()) {
			s, ok := byN[n]
			run.Emit(EventAnswerCitation, Citation{N: n, URL: s.URL, Valid: ok})
		}
	})
	if err != nil {
		return AnswerDone{}, fmt.Errorf("answer: %w", err)
	}
	a.observe(result)
	done := AnswerDone{Text: result.Content, FinishReason: result.FinishReason,
		FirstTokenMS: result.FirstToken.Milliseconds(), DurationMS: time.Since(start).Milliseconds()}
	if result.Usage != nil {
		done.PromptTokens, done.CompletionTokens = result.Usage.PromptTokens, result.Usage.CompletionTokens
	}
	for _, n := range Cited(result.Content) {
		if _, ok := byN[n]; ok {
			done.Cited = append(done.Cited, n)
		} else {
			done.Invalid = append(done.Invalid, n)
		}
	}
	if done.Cited == nil {
		done.Cited = []int{}
	}
	return done, nil
}

// citationGroup matches [1], [1, 2], [1; 2] and [1-3].
var citationGroup = regexp.MustCompile(`\[(\d+(?:\s*[,;–-]\s*\d+)*)\]`)

// Cited lists the source numbers cited in text, in order of first
// citation. A range [2-4] cites 2, 3 and 4.
func Cited(text string) []int {
	var out []int
	seen := map[int]bool{}
	for _, match := range citationGroup.FindAllStringSubmatch(text, -1) {
		for _, n := range expand(match[1]) {
			if !seen[n] {
				seen[n] = true
				out = append(out, n)
			}
		}
	}
	return out
}

func expand(group string) []int {
	var out []int
	for _, part := range strings.FieldsFunc(group, func(r rune) bool { return r == ',' || r == ';' }) {
		part = strings.TrimSpace(part)
		if lo, hi, ok := strings.Cut(strings.ReplaceAll(part, "–", "-"), "-"); ok {
			a, errA := strconv.Atoi(strings.TrimSpace(lo))
			b, errB := strconv.Atoi(strings.TrimSpace(hi))
			// A range is read as such only when it is short and ascending;
			// anything else is two numbers.
			if errA == nil && errB == nil && a <= b && b-a <= 20 {
				for n := a; n <= b; n++ {
					out = append(out, n)
				}
				continue
			}
			if errA == nil {
				out = append(out, a)
			}
			if errB == nil {
				out = append(out, b)
			}
			continue
		}
		if n, err := strconv.Atoi(part); err == nil {
			out = append(out, n)
		}
	}
	return out
}

// citations finds the numbers cited for the first time as the text grows.
type citations struct{ seen map[int]bool }

func newCitations() *citations { return &citations{seen: map[int]bool{}} }

// scan returns the numbers cited in text not seen before. A group still
// being written ("[1, 2") is not complete, so it is not read yet.
func (c *citations) scan(text string) []int {
	var out []int
	for _, n := range Cited(text) {
		if !c.seen[n] {
			c.seen[n] = true
			out = append(out, n)
		}
	}
	return out
}
