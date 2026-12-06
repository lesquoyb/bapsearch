package eval

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/lesquoyb/bapsearch/internal/agent"
	"github.com/lesquoyb/bapsearch/internal/engine"
	"github.com/lesquoyb/bapsearch/internal/passages"
	"github.com/lesquoyb/bapsearch/internal/rank"
)

// AnswerSetup describes an answer comparison on the corpus: the passages of
// each question are ranked as the engine would (BM25, then the refining
// model on the head), and each agent writes its answer from them.
type AnswerSetup struct {
	RankSetup
	// Refine, optional, scores the Head first passages of the BM25 order
	// (the engine's deadline allows about that many); its scores are cached
	// like eval rank's.
	Refine rank.Ranker
	Head   int
	// Agents are the variants compared (one per passage mode, say).
	Agents []NamedAgent
	// Model names the generator in the answer cache.
	Model string
	// Coverage also runs the coverage check on each answer.
	Coverage bool
}

// NamedAgent is one variant.
type NamedAgent struct {
	Name  string
	Agent *agent.Agent
}

// AnswerMethod is how one variant did.
type AnswerMethod struct {
	Name string
	// On questions with an answer passage among those read:
	Answerable, Correct, Refused int
	// On questions without one (search or reading missed it): saying so is
	// right; Recalled answers matched anyway (from the model's memory).
	Missed, MissedRefused, Recalled int
	FirstToken, Duration            []time.Duration
	PromptTokens                    []int
	Sources                         []int
	Cited, Supported                int // answers citing a valid source; correct ones citing a passage that holds the answer
	Invalid, Uncited                int // invalid citation numbers; answers citing nothing
	CoverageAgree, Judged           int // coverage verdicts agreeing with the keyword check, out of Judged
}

// AnswerStudy is the outcome of MeasureAnswers.
type AnswerStudy struct {
	Questions int
	Methods   []*AnswerMethod
}

// MeasureAnswers answers every question of the corpus with each agent.
// Answers are cached in the corpus directory (answers.jsonl), keyed by the
// model and the exact prompt: a comparison is re-run for free.
func MeasureAnswers(ctx context.Context, setup AnswerSetup, pages []CorpusPage, questions []Question, progress io.Writer) (*AnswerStudy, error) {
	scores, err := openScoreCache(filepath.Join(setup.Dir, "scores.jsonl"))
	if err != nil {
		return nil, err
	}
	defer scores.Close()
	cacheName := "passages-" + setup.Extractor.Name()
	if setup.SizedFor != "" {
		cacheName += "-" + setup.SizedFor
	}
	split, err := openPassageCache(filepath.Join(setup.Dir, cacheName+".jsonl"))
	if err != nil {
		return nil, err
	}
	defer split.Close()
	answers, err := openAnswerCache(filepath.Join(setup.Dir, "answers.jsonl"))
	if err != nil {
		return nil, err
	}
	defer answers.Close()

	study := &AnswerStudy{}
	for _, a := range setup.Agents {
		study.Methods = append(study.Methods, &AnswerMethod{Name: a.Name})
	}
	byQuestion := map[string][]CorpusPage{}
	for _, page := range pages {
		if page.File != "" {
			byQuestion[page.Question] = append(byQuestion[page.Question], page)
		}
	}
	for _, q := range questions {
		list := byQuestion[q.ID]
		if len(list) == 0 {
			continue
		}
		sort.Slice(list, func(i, j int) bool { return list[i].Rank < list[j].Rank })
		budget, err := setup.Sizer.PassageBudget(ctx, setup.Instruction, q.Question)
		if err != nil {
			return study, fmt.Errorf("%s: budget: %w", q.ID, err)
		}
		var all []passages.Passage
		for _, page := range list {
			cached, err := split.get(ctx, setup.RankSetup, page, budget.Tokens)
			if err != nil {
				return study, fmt.Errorf("%s: %w", q.ID, err)
			}
			all = append(all, cached...)
		}
		if len(all) == 0 {
			continue
		}
		ranked, err := rankLikeTheEngine(ctx, setup, scores, q.Question, all)
		if err != nil {
			return study, fmt.Errorf("%s: %w", q.ID, err)
		}
		hasAnswer := false
		for _, p := range all {
			if q.Matches(p.Text()) {
				hasAnswer = true
				break
			}
		}
		study.Questions++
		line := []string{fmt.Sprintf("%-28s %4d passages", q.ID, len(all))}
		if !hasAnswer {
			line = append(line, "no answer passage")
		}
		for i, variant := range setup.Agents {
			m := study.Methods[i]
			outcome, err := answerOne(ctx, setup, answers, variant, q, ranked)
			if err != nil {
				return study, fmt.Errorf("%s: %s: %w", q.ID, variant.Name, err)
			}
			line = append(line, variant.Name+" "+outcome.record(m, q, hasAnswer, ranked))
		}
		fmt.Fprintln(progress, strings.Join(line, ", "))
	}
	return study, nil
}

// rankLikeTheEngine orders passages as a search does: BM25 over all, the
// refining model's head first (by its score, with its decision).
func rankLikeTheEngine(ctx context.Context, setup AnswerSetup, cache *scoreCache, need string, all []passages.Passage) ([]engine.RankedPassage, error) {
	texts := make([]string, len(all))
	for i, p := range all {
		texts[i] = p.Text()
	}
	cheap := rank.Ranker(rank.BM25{})
	if len(setup.Cheap) > 0 {
		cheap = setup.Cheap[0]
	}
	cheapScores, err := cheap.Score(ctx, need, texts)
	if err != nil {
		return nil, err
	}
	order := rank.Order(cheapScores)
	var head []int
	var refined []float64
	if setup.Refine != nil && setup.Head > 0 {
		head = append(head, order[:min(setup.Head, len(order))]...)
		wanted := map[int]bool{}
		for _, index := range head {
			wanted[index] = true
		}
		refined, _, err = cache.score(ctx, setup.Refine, need, texts, wanted)
		if err != nil {
			return nil, err
		}
		sort.SliceStable(head, func(a, b int) bool { return refined[head[a]] > refined[head[b]] })
	}
	out := make([]engine.RankedPassage, 0, len(all))
	inHead := map[int]bool{}
	for _, index := range head {
		inHead[index] = true
		p := engine.RankedPassage{Passage: all[index], Score: refined[index], By: setup.Refine.Name()}
		if relevant, ok := rank.Relevant(setup.Refine, refined[index]); ok {
			p.Relevant = &relevant
		}
		out = append(out, p)
	}
	for _, index := range order {
		if !inHead[index] {
			out = append(out, engine.RankedPassage{Passage: all[index], Score: cheapScores[index], By: cheap.Name()})
		}
	}
	return out, nil
}

// answerOutcome is one answer, or its absence.
type answerOutcome struct {
	None     bool // no passage judged relevant: nothing written
	Budget   agent.Budget
	Done     agent.AnswerDone
	Coverage *agent.CoverageChecked
}

func (o answerOutcome) record(m *AnswerMethod, q Question, hasAnswer bool, ranked []engine.RankedPassage) string {
	correct := !o.None && q.Matches(o.Done.Text)
	refused := o.None || (o.Coverage != nil && o.Coverage.Answered == "no")
	var status string
	if hasAnswer {
		m.Answerable++
		switch {
		case correct:
			m.Correct++
			status = "correct"
		case o.None:
			m.Refused++
			status = "none"
		default:
			status = "wrong"
		}
	} else {
		m.Missed++
		switch {
		case refused:
			m.MissedRefused++
			status = "refused"
		case correct:
			m.Recalled++
			status = "recalled"
		default:
			status = "wrong"
		}
	}
	if o.None {
		return status
	}
	m.FirstToken = append(m.FirstToken, time.Duration(o.Done.FirstTokenMS)*time.Millisecond)
	m.Duration = append(m.Duration, time.Duration(o.Done.DurationMS)*time.Millisecond)
	m.PromptTokens = append(m.PromptTokens, o.Budget.PromptTokens)
	m.Sources = append(m.Sources, len(o.Budget.Sources))
	m.Invalid += len(o.Done.Invalid)
	if len(o.Done.Cited) == 0 {
		m.Uncited++
	} else {
		m.Cited++
	}
	if correct {
		byN := map[int]agent.Source{}
		for _, s := range o.Budget.Sources {
			byN[s.N] = s
		}
		texts := map[engine.PassageKey]string{}
		for _, p := range ranked {
			texts[engine.PassageKey{URL: p.URL, Index: p.Index}] = p.Text()
		}
		for _, n := range o.Done.Cited {
			s := byN[n]
			if q.Matches(texts[engine.PassageKey{URL: s.URL, Index: s.Index}]) {
				m.Supported++
				break
			}
		}
	}
	if o.Coverage != nil {
		m.Judged++
		answered := o.Coverage.Answered != "no"
		if answered == correct {
			m.CoverageAgree++
		}
		status += " (" + o.Coverage.Answered + ")"
	}
	return fmt.Sprintf("%s %ds %.1fs", status, len(o.Budget.Sources), float64(o.Done.FirstTokenMS)/1000)
}

func answerOne(ctx context.Context, setup AnswerSetup, cache *answerCache, variant NamedAgent, q Question, ranked []engine.RankedPassage) (answerOutcome, error) {
	budget, prompt, err := variant.Agent.Prepare(ctx, q.Question, engine.Found{Passages: ranked})
	if errors.Is(err, agent.ErrNoneRelevant) {
		return answerOutcome{None: true, Budget: budget}, nil
	}
	if err != nil {
		return answerOutcome{}, err
	}
	raw, _ := json.Marshal(prompt.Messages)
	key := cacheKey(setup.Model, string(raw))
	outcome := answerOutcome{Budget: budget}
	if cached, ok := cache.entries[key]; ok {
		outcome.Done = cached.Done
	} else {
		done, err := variant.Agent.Write(ctx, discardEvents{}, prompt, budget)
		if err != nil {
			return answerOutcome{}, err
		}
		outcome.Done = done
		if err := cache.put(cachedAnswer{Key: key, Done: done}); err != nil {
			return answerOutcome{}, err
		}
	}
	if setup.Coverage {
		coverageKey := cacheKey(setup.Model, "coverage\x00"+q.Question+"\x00"+outcome.Done.Text)
		if cached, ok := cache.entries[coverageKey]; ok && cached.Coverage != nil {
			outcome.Coverage = cached.Coverage
		} else {
			coverage, err := variant.Agent.CheckCoverage(ctx, q.Question, outcome.Done.Text)
			if err != nil {
				return answerOutcome{}, fmt.Errorf("coverage: %w", err)
			}
			outcome.Coverage = &coverage
			if err := cache.put(cachedAnswer{Key: coverageKey, Coverage: &coverage}); err != nil {
				return answerOutcome{}, err
			}
		}
	}
	return outcome, nil
}

func cacheKey(model, text string) string {
	sum := sha256.Sum256([]byte(model + "\x00" + text))
	return hex.EncodeToString(sum[:])
}

type discardEvents struct{}

func (discardEvents) Emit(string, any) error { return nil }

// answerCache keeps written answers and coverage verdicts.
type answerCache struct {
	file    *os.File
	entries map[string]cachedAnswer
}

type cachedAnswer struct {
	Key      string                 `json:"key"`
	Done     agent.AnswerDone       `json:"done"`
	Coverage *agent.CoverageChecked `json:"coverage,omitempty"`
}

func openAnswerCache(path string) (*answerCache, error) {
	c := &answerCache{entries: map[string]cachedAnswer{}}
	if file, err := os.Open(path); err == nil {
		reader := bufio.NewReader(file)
		for {
			line, err := reader.ReadBytes('\n')
			var entry cachedAnswer
			if len(line) > 0 && json.Unmarshal(line, &entry) == nil {
				c.entries[entry.Key] = entry
			}
			if err != nil {
				break
			}
		}
		file.Close()
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	c.file = file
	return c, nil
}

func (c *answerCache) put(entry cachedAnswer) error {
	c.entries[entry.Key] = entry
	return json.NewEncoder(c.file).Encode(entry)
}

func (c *answerCache) Close() error { return c.file.Close() }

// Print writes the comparison table.
func (s *AnswerStudy) Print(w io.Writer) {
	fmt.Fprintf(w, "\nquestions %d\n\n", s.Questions)
	fmt.Fprintf(w, "%-18s %8s %7s %7s %12s %8s %9s %9s %8s %8s %8s %6s %7s %8s %8s\n",
		"passages", "correct", "none", "wrong", "missed:said", "recalled", "1st p50", "1st p90", "prompt50", "prompt90", "sources", "cited", "invalid", "support", "coverage")
	for _, m := range s.Methods {
		answered := len(m.FirstToken)
		wrong := m.Answerable - m.Correct - m.Refused
		coverage := "—"
		if m.Judged > 0 {
			coverage = fmt.Sprintf("%d/%d", m.CoverageAgree, m.Judged)
		}
		fmt.Fprintf(w, "%-18s %8s %7d %7d %12s %8d %9s %9s %8d %8d %8d %6s %7d %8s %8s\n",
			m.Name, fmt.Sprintf("%d/%d", m.Correct, m.Answerable), m.Refused, wrong,
			fmt.Sprintf("%d/%d", m.MissedRefused, m.Missed), m.Recalled,
			Percentile(m.FirstToken, 50).Round(100*time.Millisecond), Percentile(m.FirstToken, 90).Round(100*time.Millisecond),
			percentileInt(m.PromptTokens, 0.5), percentileInt(m.PromptTokens, 0.9), percentileInt(m.Sources, 0.5),
			fmt.Sprintf("%d/%d", m.Cited, answered), m.Invalid, fmt.Sprintf("%d/%d", m.Supported, m.Correct), coverage)
	}
	fmt.Fprintln(w, "\ncorrect: the answer holds the expected fact (questions with an answer passage); none: nothing written (no passage judged relevant);")
	fmt.Fprintln(w, "missed:said: questions without an answer passage where the agent said so (none, or coverage \"no\"); recalled: answered from memory;")
	fmt.Fprintln(w, "1st: time to first token (prompt processing included); prompt: tokens; sources: passages given (p50);")
	fmt.Fprintln(w, "cited: answers citing a valid source; support: correct answers citing a passage that holds the fact; coverage: verdicts agreeing with the keyword check.")
}

func percentileInt(values []int, p float64) int {
	if len(values) == 0 {
		return 0
	}
	sorted := append([]int(nil), values...)
	sort.Ints(sorted)
	return sorted[min(int(float64(len(sorted)-1)*p+0.5), len(sorted)-1)]
}
