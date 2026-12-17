// Package research is the advanced mode (docs/refonte.md § 8): the question
// is broken into sub-questions, each is searched, the ones the pages found do
// not answer are searched again with new words, and the answer is written
// from the best passages of every sub-question.
//
// A sub-question that needs the answer to an earlier one ("the father of the
// author of Germinal" needs the author) waits for it: once the earlier one is
// answered, the generator rewrites it from the passage that answers ("the
// father of Émile Zola"), so that its search and the decision model's
// judgement are about the right thing.
//
// Whether a sub-question is answered is the decision model's call (a passage
// it judges relevant), which costs no generator call; the generator plans,
// rewrites the dependent sub-questions and the queries that failed, and
// writes the synthesis. Nothing bounds the search by default: it goes on
// until every sub-question is answered or no new query is left, unless the
// user asks it to conclude (runs.Gathering) or the configuration sets a
// number of searches or a time. The reason it stopped is published.
package research

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/lesquoyb/bapsearch/internal/engine"
	"github.com/lesquoyb/bapsearch/internal/fetch"
	"github.com/lesquoyb/bapsearch/internal/llm"
	"github.com/lesquoyb/bapsearch/internal/runs"
)

// Event types.
const (
	EventPlan        = "plan.subquestions"    // the sub-questions and their first queries
	EventSubquestion = "subquestion.updated"  // a sub-question's state changed
	EventResolved    = "subquestion.resolved" // a dependent sub-question rewritten with earlier answers
	EventRound       = "research.round"       // a search round ended
	EventDone        = "research.done"        // searching is over; the synthesis follows
	// A sub-search's own events are published as "sub.<type>" with a
	// SubEvent payload, so the journal keeps every trace without mixing
	// them with the run's own.
	SubPrefix = "sub."
)

// Sub-question states.
const (
	StatePending    = "pending"
	StateWaiting    = "waiting" // for the answers of the sub-questions in After
	StateSearching  = "searching"
	StateAnswered   = "answered"   // a passage was judged relevant
	StatePartly     = "partly"     // passages were read, none could be judged
	StateUnanswered = "unanswered" // nothing relevant was found
	StateFailed     = "failed"
)

// Why the search stopped.
const (
	StopCovered = "covered"      // every sub-question is answered (or cannot be judged)
	StopRounds  = "rounds"       // a sub-question left unanswered was searched research.rounds times
	StopTime    = "deadline"     // research.deadline was reached
	StopAsked   = "asked"        // the user asked to conclude with what was found
	StopNoQuery = "no new query" // the generator found no query not tried yet
)

// Input is what POST /api/research and the deep_research tool take.
type Input struct {
	Query    string `json:"query"`
	Language string `json:"language,omitempty"`
	Model    string `json:"model,omitempty"` // generator for planning and synthesis
	// From is the search run that led here, for the traces.
	From string `json:"from,omitempty"`
}

// Config bounds the search.
type Config struct {
	// Rounds is the most searches of one sub-question: its first query,
	// then new ones while it is not answered (0: no bound). A sub-question
	// waiting for another's answer is searched after it, so a research
	// takes as many rounds as its longest chain needs.
	Rounds int
	// Deadline bounds planning and searching (0: no bound; the synthesis
	// has its own bound, in the Answerer).
	Deadline time.Duration
	// Parallel is how many sub-questions are searched at once (0: as many as
	// the refining model scores at once, since ranking is the bottleneck).
	Parallel int
}

// Searcher runs one search (the engine).
type Searcher interface {
	Search(ctx context.Context, run engine.Emitter, in engine.SearchInput, session *fetch.Session) (engine.Found, error)
}

// Answerer writes a cited answer from ranked passages (the agent).
type Answerer interface {
	Answer(ctx context.Context, run engine.Emitter, question string, found engine.Found) error
}

// Researcher runs the advanced mode.
type Researcher struct {
	gen      llm.Generator
	search   Searcher
	answer   Answerer
	sessions func() *fetch.Session
	// parallel tells the refining model's parallelism, for Parallel 0.
	parallel func() int
	cfg      Config
}

// New builds a researcher. sessions gives each research its page cache
// (nil: none); parallel, the refining model's parallelism (nil: 1).
func New(gen llm.Generator, search Searcher, answer Answerer, sessions func() *fetch.Session, parallel func() int, cfg Config) *Researcher {
	return &Researcher{gen: gen, search: search, answer: answer, sessions: sessions, parallel: parallel, cfg: cfg}
}

// Payloads.
type (
	Subquestion struct {
		ID       int    `json:"id"`
		Question string `json:"question"`
		// Query is the query searched last; Queries every query tried.
		Query   string   `json:"query"`
		Queries []string `json:"queries"`
		State   string   `json:"state"`
		Round   int      `json:"round"`
		// Passages read and judged relevant for it, every round together.
		Passages int    `json:"passages"`
		Relevant int    `json:"relevant"`
		Error    string `json:"error,omitempty"`
		// After lists the sub-questions whose answers this one needs: it
		// waits for them, then is rewritten with their answers (Planned
		// keeps the question as the plan wrote it).
		After   []int  `json:"after,omitempty"`
		Planned string `json:"planned,omitempty"`

		// stuck: the generator found no new query for it.
		stuck bool
	}
	Resolution struct {
		ID int `json:"id"`
		// Planned is the sub-question as the plan wrote it; Question and
		// Query, as it is searched: rewritten with the answers of the
		// sub-questions in After, or unchanged (Error says why).
		Planned  string `json:"planned"`
		Question string `json:"question"`
		Query    string `json:"query"`
		// Read is the passage of each sub-question in After that the
		// generator read; Known, what it says they answer.
		Read       []ReadPassage `json:"read,omitempty"`
		Known      string        `json:"known,omitempty"`
		Error      string        `json:"error,omitempty"`
		DurationMS int64         `json:"duration_ms"`
	}
	ReadPassage struct {
		Sub   int    `json:"sub"`
		URL   string `json:"url"`
		Index int    `json:"index"`
	}
	Plan struct {
		Subquestions []Subquestion `json:"subquestions"`
		// By is "generator", or "question" when the plan could not be made
		// and the question is searched as it is (Reason says why).
		By         string `json:"by"`
		Reason     string `json:"reason,omitempty"`
		DurationMS int64  `json:"duration_ms"`
	}
	Round struct {
		Round      int   `json:"round"`
		Searched   []int `json:"searched"`
		DurationMS int64 `json:"duration_ms"`
	}
	Done struct {
		Rounds     int    `json:"rounds"`
		Answered   int    `json:"answered"`
		Partly     int    `json:"partly"`
		Unanswered int    `json:"unanswered"`
		Stopped    string `json:"stopped"`
		// Passages is how many distinct passages go to the synthesis.
		Passages int `json:"passages"`
		// Kept is how many of them the answer reads whatever its time bound:
		// the best of each sub-question.
		Kept       int   `json:"kept"`
		DurationMS int64 `json:"duration_ms"`
	}
	SubEvent struct {
		Sub  int `json:"sub"`
		Data any `json:"data"`
	}
)

// subEmitter publishes a sub-search's events under the "sub." prefix.
type subEmitter struct {
	run engine.Emitter
	id  int
}

func (s subEmitter) Emit(eventType string, data any) error {
	return s.run.Emit(SubPrefix+eventType, SubEvent{Sub: s.id, Data: data})
}

// state is one research in progress.
type state struct {
	mu    sync.Mutex
	subs  []*Subquestion
	pools []map[engine.PassageKey]*pooled
	seq   int // order of first sight, to keep unjudged passages in rank order
}

type pooled struct {
	p     engine.RankedPassage
	first int
}

// Run researches question and writes the answer into run.
func (r *Researcher) Run(ctx context.Context, run engine.Emitter, in Input) error {
	start := time.Now()
	rounds := r.cfg.Rounds
	// Searching ends early when the user asks to conclude.
	searchCtx := runs.Gathering(ctx)
	if r.cfg.Deadline > 0 {
		var cancel context.CancelFunc
		searchCtx, cancel = context.WithTimeout(ctx, r.cfg.Deadline)
		defer cancel()
	}
	var session *fetch.Session
	if r.sessions != nil {
		session = r.sessions()
	}

	plan := r.plan(searchCtx, in.Query)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	run.Emit(EventPlan, plan)
	st := &state{}
	for i := range plan.Subquestions {
		s := plan.Subquestions[i]
		st.subs = append(st.subs, &s)
		st.pools = append(st.pools, map[engine.PassageKey]*pooled{})
	}

	done := Done{}
	for round := 0; ; {
		if todo := st.pending(); len(todo) > 0 {
			if searchCtx.Err() != nil {
				done.Stopped = stopCause(searchCtx)
				break
			}
			round++
			roundStart := time.Now()
			r.searchRound(searchCtx, run, in, session, st, todo, round)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			ids := make([]int, len(todo))
			for i, j := range todo {
				ids[i] = st.subs[j].ID
			}
			run.Emit(EventRound, Round{Round: round, Searched: ids, DurationMS: time.Since(roundStart).Milliseconds()})
			done.Rounds = round
		}
		resolve, rewrite := st.next(rounds)
		if len(resolve) == 0 && len(rewrite) == 0 {
			done.Stopped = st.stopped(rounds)
			break
		}
		if searchCtx.Err() != nil {
			done.Stopped = stopCause(searchCtx)
			break
		}
		if len(resolve) > 0 {
			r.resolve(searchCtx, run, st, resolve)
		}
		if len(rewrite) > 0 {
			r.rewrite(searchCtx, run, st, rewrite)
		}
	}

	found := engine.Found{}
	found.Passages, found.Keep = st.merge()
	done.Kept = found.Keep
	for _, s := range st.subs {
		switch s.State {
		case StateAnswered:
			done.Answered++
		case StatePartly:
			done.Partly++
		default:
			done.Unanswered++
		}
	}
	done.Passages = len(found.Passages)
	done.DurationMS = time.Since(start).Milliseconds()
	run.Emit(EventDone, done)
	return r.answer.Answer(ctx, run, synthesisQuestion(in.Query, st.subs), found)
}

// stopCause says why searchCtx ended: the user's request or the deadline.
func stopCause(searchCtx context.Context) string {
	if errors.Is(context.Cause(searchCtx), runs.ErrConcluded) {
		return StopAsked
	}
	return StopTime
}

// synthesisQuestion is the question the answer is written for: the user's,
// with the points the plan found when there are several.
func synthesisQuestion(question string, subs []*Subquestion) string {
	if len(subs) < 2 {
		return question
	}
	var b strings.Builder
	b.WriteString(question)
	b.WriteString("\n\nPoints to cover:")
	for _, s := range subs {
		b.WriteString("\n- ")
		b.WriteString(s.Question)
	}
	return b.String()
}

// searchRound searches the sub-questions in todo, Parallel at a time.
func (r *Researcher) searchRound(ctx context.Context, run engine.Emitter, in Input, session *fetch.Session, st *state, todo []int, round int) {
	parallel := r.cfg.Parallel
	if parallel <= 0 && r.parallel != nil {
		parallel = r.parallel()
	}
	if parallel <= 0 {
		parallel = 1
	}
	slots := make(chan struct{}, parallel)
	var wg sync.WaitGroup
	for _, i := range todo {
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case slots <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-slots }()
			if ctx.Err() != nil {
				return // stopped while waiting for a slot: not searched
			}
			r.searchOne(ctx, run, in, session, st, i, round)
		}()
	}
	wg.Wait()
}

func (r *Researcher) searchOne(ctx context.Context, run engine.Emitter, in Input, session *fetch.Session, st *state, i, round int) {
	st.mu.Lock()
	s := st.subs[i]
	s.State, s.Round, s.Error = StateSearching, round, ""
	update := s.copy()
	st.mu.Unlock()
	run.Emit(EventSubquestion, update)

	found, err := r.search.Search(ctx, subEmitter{run: run, id: s.ID},
		engine.SearchInput{Query: update.Query, Language: in.Language, Need: update.Question}, session)

	st.mu.Lock()
	for _, p := range found.Passages {
		key := engine.PassageKey{URL: p.URL, Index: p.Index}
		old, seen := st.pools[i][key]
		switch {
		case !seen:
			st.seq++
			st.pools[i][key] = &pooled{p: p, first: st.seq}
		case p.Relevant != nil && (old.p.Relevant == nil || p.Score > old.p.Score):
			old.p = p
		}
	}
	s.Passages, s.Relevant = 0, 0
	judged := 0
	for _, e := range st.pools[i] {
		s.Passages++
		if e.p.Relevant != nil {
			judged++
			if *e.p.Relevant {
				s.Relevant++
			}
		}
	}
	switch {
	case s.Relevant > 0:
		s.State = StateAnswered
	case err != nil && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) && s.Passages == 0:
		s.State, s.Error = StateFailed, err.Error()
	case judged > 0 || s.Passages == 0:
		s.State = StateUnanswered
	default:
		// Passages, but no decision on any: re-searching would not help.
		s.State = StatePartly
	}
	update = s.copy()
	st.mu.Unlock()
	run.Emit(EventSubquestion, update)
}

// copy is a snapshot of s to publish, sharing nothing with it.
func (s *Subquestion) copy() Subquestion {
	c := *s
	c.Queries = append([]string(nil), s.Queries...)
	c.After = append([]int(nil), s.After...)
	return c
}

// pending lists the sub-questions to search.
func (st *state) pending() []int {
	st.mu.Lock()
	defer st.mu.Unlock()
	var todo []int
	for i, s := range st.subs {
		if s.State == StatePending {
			todo = append(todo, i)
		}
	}
	return todo
}

// next lists the waiting sub-questions whose dependencies are settled (to
// rewrite with their answers) and the unanswered ones that may be searched
// again (to give a new query).
func (st *state) next(rounds int) (resolve, rewrite []int) {
	st.mu.Lock()
	defer st.mu.Unlock()
	for i, s := range st.subs {
		switch s.State {
		case StateUnanswered:
			if st.searchable(s, rounds) {
				rewrite = append(rewrite, i)
			}
		case StateWaiting:
			if st.settled(s.After, rounds) {
				resolve = append(resolve, i)
			}
		}
	}
	return resolve, rewrite
}

// searchable: unanswered, with searches left (rounds 0: no bound) and a
// chance of a new query.
func (st *state) searchable(s *Subquestion, rounds int) bool {
	return s.State == StateUnanswered && (rounds <= 0 || len(s.Queries) < rounds) && !s.stuck
}

// settled reports whether none of the sub-questions ids will be searched
// again.
func (st *state) settled(ids []int, rounds int) bool {
	for _, id := range ids {
		s := st.subs[id-1]
		switch s.State {
		case StateAnswered, StatePartly, StateFailed:
		case StateUnanswered:
			if st.searchable(s, rounds) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// stopped says why nothing is left to search.
func (st *state) stopped(rounds int) string {
	st.mu.Lock()
	defer st.mu.Unlock()
	reason := StopCovered
	for _, s := range st.subs {
		if s.State != StateUnanswered {
			continue
		}
		if rounds > 0 && len(s.Queries) >= rounds {
			return StopRounds
		}
		reason = StopNoQuery
	}
	return reason
}

// ordered is the pool of sub-question i, best first: judged relevant by
// score, then unjudged in the order they were ranked, then judged
// irrelevant. The caller holds st.mu.
func (st *state) ordered(i int) []engine.RankedPassage {
	entries := make([]*pooled, 0, len(st.pools[i]))
	for _, e := range st.pools[i] {
		entries = append(entries, e)
	}
	sort.SliceStable(entries, func(a, b int) bool {
		ra, rb := rank(entries[a].p), rank(entries[b].p)
		if ra != rb {
			return ra < rb
		}
		if ra == 1 { // unjudged: the order they were ranked in
			return entries[a].first < entries[b].first
		}
		return entries[a].p.Score > entries[b].p.Score
	})
	list := make([]engine.RankedPassage, len(entries))
	for j, e := range entries {
		list[j] = e.p
	}
	return list
}

// merge interleaves the sub-questions' passages, the best of each first, so
// that the synthesis's budget gives every sub-question its best passage
// before any gets a second. keep is how many come first that way: the
// answer reads them whatever its time bound.
func (st *state) merge() (merged []engine.RankedPassage, keep int) {
	st.mu.Lock()
	defer st.mu.Unlock()
	lists := make([][]engine.RankedPassage, len(st.pools))
	for i := range st.pools {
		lists[i] = st.ordered(i)
	}
	taken := map[engine.PassageKey]bool{}
	for depth := 0; ; depth++ {
		more := false
		for _, list := range lists {
			if depth >= len(list) {
				continue
			}
			more = true
			p := list[depth]
			key := engine.PassageKey{URL: p.URL, Index: p.Index}
			if !taken[key] {
				taken[key] = true
				merged = append(merged, p)
			}
		}
		if depth == 0 {
			keep = len(merged)
		}
		if !more {
			return merged, keep
		}
	}
}

// rank orders passages: judged relevant, unjudged, judged irrelevant.
func rank(p engine.RankedPassage) int {
	switch {
	case p.Relevant == nil:
		return 1
	case *p.Relevant:
		return 0
	}
	return 2
}

// PlanPrompt asks for the sub-questions.
const PlanPrompt = `You prepare a web search. Break the user's question into the sub-questions that must be answered to answer it fully, written in the language of the question. A simple question is its own single sub-question: do not add aspects the question does not ask about. For each sub-question, give a web search query: the few words a search engine needs to find pages that answer it. The sub-questions are numbered from 1 in the order you give them. When one needs the answer to an earlier one (which country hosted an event, before the population of that country), put the earlier one's number in its after list and write it with the reference as it stands: it is rewritten with the answer once that is found. Otherwise its after list is empty.`

var planSchema = json.RawMessage(`{"type":"object","properties":{"subquestions":{"type":"array","minItems":1,"items":{"type":"object","properties":{"question":{"type":"string"},"query":{"type":"string"},"after":{"type":"array","items":{"type":"integer"}}},"required":["question","query","after"],"additionalProperties":false}}},"required":["subquestions"],"additionalProperties":false}`)

func (r *Researcher) plan(ctx context.Context, question string) Plan {
	start := time.Now()
	fallback := func(reason string) Plan {
		return Plan{By: "question", Reason: reason, DurationMS: time.Since(start).Milliseconds(),
			Subquestions: []Subquestion{{ID: 1, Question: question, Query: question, Queries: []string{question}, State: StatePending}}}
	}
	result, err := r.gen.Stream(ctx, llm.ChatRequest{
		Messages:   []llm.Message{{Role: "system", Content: PlanPrompt}, {Role: "user", Content: question}},
		JSONSchema: planSchema,
	}, nil)
	if err != nil {
		return fallback("planning failed: " + err.Error())
	}
	var out struct {
		Subquestions []struct {
			Question string `json:"question"`
			Query    string `json:"query"`
			After    []int  `json:"after"`
		} `json:"subquestions"`
	}
	if err := json.Unmarshal([]byte(result.Content), &out); err != nil {
		return fallback(fmt.Sprintf("the plan is not the JSON asked for: %v", err))
	}
	plan := Plan{By: "generator"}
	seen := map[string]int{}
	// ids maps the generator's numbering (from 1) to the kept sub-questions'
	// IDs: a duplicate is the one it repeats, an empty one 0.
	ids := make([]int, len(out.Subquestions))
	for n, s := range out.Subquestions {
		q, query := strings.TrimSpace(s.Question), strings.TrimSpace(s.Query)
		if q == "" {
			continue
		}
		if id, dup := seen[strings.ToLower(q)]; dup {
			ids[n] = id
			continue
		}
		id := len(plan.Subquestions) + 1
		seen[strings.ToLower(q)], ids[n] = id, id
		if query == "" {
			query = q
		}
		// Only earlier sub-questions: no cycle can wait forever.
		var after []int
		for _, a := range s.After {
			if a >= 1 && a <= n && ids[a-1] != 0 && ids[a-1] != id && !slices.Contains(after, ids[a-1]) {
				after = append(after, ids[a-1])
			}
		}
		slices.Sort(after)
		state := StatePending
		if len(after) > 0 {
			state = StateWaiting
		}
		plan.Subquestions = append(plan.Subquestions, Subquestion{ID: id, Question: q, Query: query,
			Queries: []string{query}, State: state, After: after})
	}
	if len(plan.Subquestions) == 0 {
		return fallback("the plan has no sub-question")
	}
	plan.DurationMS = time.Since(start).Milliseconds()
	return plan
}

// RewritePrompt asks for new queries for the sub-questions not answered.
const RewritePrompt = `You improve web searches. The pages found for each sub-question below do not answer it. For each, give one new web search query, different from the queries already tried: other words, synonyms, a more specific or a more general phrasing, or English if the tried queries are in another language.`

var rewriteSchema = json.RawMessage(`{"type":"object","properties":{"queries":{"type":"array","items":{"type":"object","properties":{"id":{"type":"integer"},"query":{"type":"string"}},"required":["id","query"],"additionalProperties":false}}},"required":["queries"],"additionalProperties":false}`)

// rewrite gives the sub-questions in todo new queries. Those it gives no
// query not tried yet are not searched again (unless the time ran out: the
// search stops anyway).
func (r *Researcher) rewrite(ctx context.Context, run engine.Emitter, st *state, todo []int) {
	type item struct {
		ID       int      `json:"id"`
		Question string   `json:"question"`
		Tried    []string `json:"tried"`
	}
	var items []item
	st.mu.Lock()
	for _, i := range todo {
		s := st.subs[i]
		items = append(items, item{ID: s.ID, Question: s.Question, Tried: s.Queries})
	}
	st.mu.Unlock()
	input, _ := json.MarshalIndent(items, "", "  ")
	result, err := r.gen.Stream(ctx, llm.ChatRequest{
		Messages:   []llm.Message{{Role: "system", Content: RewritePrompt}, {Role: "user", Content: string(input)}},
		JSONSchema: rewriteSchema,
	}, nil)
	if ctx.Err() != nil {
		return
	}
	var out struct {
		Queries []struct {
			ID    int    `json:"id"`
			Query string `json:"query"`
		} `json:"queries"`
	}
	if err == nil {
		json.Unmarshal([]byte(result.Content), &out)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	defer func() {
		for _, i := range todo {
			if s := st.subs[i]; s.State == StateUnanswered {
				s.stuck = true
			}
		}
	}()
	for _, q := range out.Queries {
		query := strings.TrimSpace(q.Query)
		for _, i := range todo {
			s := st.subs[i]
			if s.ID != q.ID || query == "" || tried(s.Queries, query) {
				continue
			}
			s.Query = query
			s.Queries = append(s.Queries, query)
			s.State = StatePending
			run.Emit(EventSubquestion, s.copy())
		}
	}
}

// ResolvePrompt asks to rewrite the sub-questions that need earlier answers.
// The answer comes first in the schema: written before the rewrite, it is
// there to be copied into it (a small model asked for the rewrite alone
// kept the reference as it stood).
const ResolvePrompt = `You prepare web searches. Each sub-question below refers to the answers of earlier sub-questions, given with the passage that answers each best. For each sub-question: first, in known, write in a few words what the passages answer to the earlier sub-questions (a name, a place, a date). Then write the sub-question again so that it stands alone, its reference to the earlier answer replaced by what known says, in the language of the sub-question. Last, give its web search query in the same language: the few words a search engine needs. When the passages do not answer, known is empty and the sub-question stays as it is.`

var resolveSchema = json.RawMessage(`{"type":"object","properties":{"subquestions":{"type":"array","items":{"type":"object","properties":{"id":{"type":"integer"},"known":{"type":"string"},"question":{"type":"string"},"query":{"type":"string"}},"required":["id","known","question","query"],"additionalProperties":false}}},"required":["subquestions"],"additionalProperties":false}`)

// resolve rewrites the waiting sub-questions in todo with the answers of the
// sub-questions they need: the generator reads the best passage of each.
// They are then searched, rewritten or as planned (when nothing answered
// what they need, or the generator failed). Out of time, they stay waiting.
func (r *Researcher) resolve(ctx context.Context, run engine.Emitter, st *state, todo []int) {
	start := time.Now()
	type earlier struct {
		Question string `json:"question"`
		Title    string `json:"title,omitempty"`
		Passage  string `json:"passage"`
	}
	type item struct {
		ID       int       `json:"id"`
		Question string    `json:"question"`
		Earlier  []earlier `json:"earlier"`
	}
	var items []item
	read := map[int][]ReadPassage{}
	st.mu.Lock()
	for _, i := range todo {
		s := st.subs[i]
		it := item{ID: s.ID, Question: s.Question}
		for _, id := range s.After {
			list := st.ordered(id - 1)
			if len(list) == 0 || rank(list[0]) == 2 {
				continue // nothing answers it
			}
			best := list[0]
			it.Earlier = append(it.Earlier, earlier{Question: st.subs[id-1].Question, Title: best.Title, Passage: best.Body})
			read[s.ID] = append(read[s.ID], ReadPassage{Sub: id, URL: best.URL, Index: best.Index})
		}
		if len(it.Earlier) > 0 {
			items = append(items, it)
		}
	}
	st.mu.Unlock()

	type rewritten struct{ known, question, query string }
	results := map[int]rewritten{}
	failure := ""
	if len(items) > 0 {
		input, _ := json.MarshalIndent(items, "", "  ")
		result, err := r.gen.Stream(ctx, llm.ChatRequest{
			Messages:   []llm.Message{{Role: "system", Content: ResolvePrompt}, {Role: "user", Content: string(input)}},
			JSONSchema: resolveSchema,
		}, nil)
		var out struct {
			Subquestions []struct {
				ID       int    `json:"id"`
				Known    string `json:"known"`
				Question string `json:"question"`
				Query    string `json:"query"`
			} `json:"subquestions"`
		}
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			failure = "the rewrite failed: " + err.Error()
		default:
			if err := json.Unmarshal([]byte(result.Content), &out); err != nil {
				failure = fmt.Sprintf("the rewrite is not the JSON asked for: %v", err)
			}
		}
		for _, o := range out.Subquestions {
			results[o.ID] = rewritten{strings.TrimSpace(o.Known), strings.TrimSpace(o.Question), strings.TrimSpace(o.Query)}
		}
	}
	duration := time.Since(start).Milliseconds()

	st.mu.Lock()
	defer st.mu.Unlock()
	for _, i := range todo {
		s := st.subs[i]
		event := Resolution{ID: s.ID, Planned: s.Question, Read: read[s.ID], DurationMS: duration}
		o, ok := results[s.ID]
		event.Known = o.known
		switch {
		case len(read[s.ID]) == 0:
			event.Error = "the sub-questions it needs found no answer"
		case failure != "":
			event.Error = failure
		case !ok || o.question == "":
			event.Error = "the generator did not rewrite it"
		default:
			if o.query == "" {
				o.query = o.question
			}
			if o.question != s.Question {
				s.Planned = s.Question
			}
			s.Question, s.Query, s.Queries = o.question, o.query, []string{o.query}
		}
		s.State = StatePending
		event.Question, event.Query = s.Question, s.Query
		run.Emit(EventResolved, event)
		run.Emit(EventSubquestion, s.copy())
	}
}

func tried(queries []string, query string) bool {
	for _, q := range queries {
		if strings.EqualFold(strings.TrimSpace(q), query) {
			return true
		}
	}
	return false
}
