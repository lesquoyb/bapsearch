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
	"sync"
	"time"

	"github.com/lesquoyb/bapsearch/internal/extract"
	"github.com/lesquoyb/bapsearch/internal/llm"
	"github.com/lesquoyb/bapsearch/internal/passages"
	"github.com/lesquoyb/bapsearch/internal/rank"
)

// RankSetup describes a ranking comparison on the corpus.
type RankSetup struct {
	Dir       string
	Extractor extract.Extractor
	// Sizer sizes passages: its PassageBudget for each question and its
	// tokenizer, so every ranker sees the same passages, all of which fit it
	// (the scorer, or the generator's context share at level 0).
	Sizer passages.Sizer
	// SizedFor names the sizer's model ("" for the scorer), keeping each
	// tokenizer's splits apart in the cache.
	SizedFor    string
	Instruction string // the instruction passages are sized for
	// Cheap rankers score every passage (BM25 variants).
	Cheap []rank.Ranker
	// Costly rankers (absolute: rerank, judge) score the head of each cheap
	// order, for every size in Heads.
	Costly []Costly
	Heads  []int
}

// Costly is a costly ranker; with Full it also scores every passage.
type Costly struct {
	Ranker rank.Ranker
	Full   bool
}

// RankMethod is one way of ordering passages, and how it did.
type RankMethod struct {
	Name    string
	Ranks   []int // rank of the first answer passage, per answerable question that has one
	Missing int
	Times   []time.Duration // scoring time per question
	// Estimated is true when Times is derived from cached per-passage costs
	// rather than measured as one call.
	Estimated bool
}

// RankStudy is the outcome of MeasureRanking.
type RankStudy struct {
	Questions, Passages, SizeErrors int
	// NoAnswer counts answerable questions none of whose passages holds the
	// answer (search or reading missed it): no ordering can help them, they
	// are left out of the methods' figures.
	NoAnswer int
	Methods  []*RankMethod
}

// MeasureRanking orders every answerable question's passages with each
// method and records where the first passage holding the answer lands.
// Costly scores are cached in the corpus directory (scores.jsonl), so a
// comparison can be re-run or extended without paying for them again.
func MeasureRanking(ctx context.Context, setup RankSetup, pages []CorpusPage, questions []Question, progress io.Writer) (*RankStudy, error) {
	cache, err := openScoreCache(filepath.Join(setup.Dir, "scores.jsonl"))
	if err != nil {
		return nil, err
	}
	defer cache.Close()
	cacheName := "passages-" + setup.Extractor.Name()
	if setup.SizedFor != "" {
		cacheName += "-" + setup.SizedFor
	}
	split, err := openPassageCache(filepath.Join(setup.Dir, cacheName+".jsonl"))
	if err != nil {
		return nil, err
	}
	defer split.Close()

	study := &RankStudy{}
	methods := map[string]*RankMethod{}
	method := func(name string, estimated bool) *RankMethod {
		if m, ok := methods[name]; ok {
			return m
		}
		m := &RankMethod{Name: name, Estimated: estimated}
		methods[name] = m
		study.Methods = append(study.Methods, m)
		return m
	}
	byQuestion := map[string][]CorpusPage{}
	for _, page := range pages {
		if page.File != "" {
			byQuestion[page.Question] = append(byQuestion[page.Question], page)
		}
	}
	for _, q := range questions {
		list := byQuestion[q.ID]
		if q.Unanswerable || len(list) == 0 {
			continue
		}
		sort.Slice(list, func(i, j int) bool { return list[i].Rank < list[j].Rank })
		budget, err := setup.Sizer.PassageBudget(ctx, setup.Instruction, q.Question)
		if err != nil {
			return study, fmt.Errorf("%s: budget: %w", q.ID, err)
		}
		var texts []string
		for _, page := range list {
			cached, err := split.get(ctx, setup, page, budget.Tokens)
			if err != nil {
				return study, fmt.Errorf("%s: %w", q.ID, err)
			}
			for _, p := range cached {
				texts = append(texts, p.Text())
			}
		}
		if len(texts) == 0 {
			continue
		}
		study.Questions++
		study.Passages += len(texts)
		answer := func(order []int) int {
			for position, index := range order {
				if q.Matches(texts[index]) {
					return position + 1
				}
			}
			return 0
		}
		record := func(m *RankMethod, order []int, took time.Duration) int {
			r := answer(order)
			if r == 0 {
				m.Missing++
			} else {
				m.Ranks = append(m.Ranks, r)
			}
			m.Times = append(m.Times, took)
			return r
		}
		line := []string{fmt.Sprintf("%-28s %4d passages", q.ID, len(texts))}
		identity := make([]int, len(texts))
		for i := range identity {
			identity[i] = i
		}
		if answer(identity) == 0 {
			study.NoAnswer++
			fmt.Fprintln(progress, strings.Join(append(line, "no answer passage"), ", "))
			continue
		}
		line = append(line, fmt.Sprintf("search %d", record(method("search order", false), identity, 0)))

		cheapOrders := map[string][]int{}
		var cheapTime = map[string]time.Duration{}
		for _, ranker := range setup.Cheap {
			start := time.Now()
			scores, err := ranker.Score(ctx, q.Question, texts)
			if err != nil {
				return study, fmt.Errorf("%s: %s: %w", q.ID, ranker.Name(), err)
			}
			took := time.Since(start)
			order := rank.Order(scores)
			cheapOrders[ranker.Name()], cheapTime[ranker.Name()] = order, took
			line = append(line, fmt.Sprintf("%s %d", ranker.Name(), record(method(ranker.Name(), false), order, took)))
		}
		maxHead := 0
		for _, head := range setup.Heads {
			maxHead = max(maxHead, head)
		}
		for _, c := range setup.Costly {
			costly := c.Ranker
			// Which passages this ranker must score: all of them, or the
			// union of the cheap heads.
			wanted := map[int]bool{}
			if c.Full {
				for i := range texts {
					wanted[i] = true
				}
			} else {
				for _, order := range cheapOrders {
					for _, index := range order[:min(maxHead, len(order))] {
						wanted[index] = true
					}
				}
			}
			scores, costs, err := cache.score(ctx, costly, q.Question, texts, wanted)
			var exceeded *llm.ContextExceededError
			if errors.As(err, &exceeded) {
				study.SizeErrors++
				line = append(line, costly.Name()+" SIZE ERROR")
				continue
			}
			if err != nil {
				return study, fmt.Errorf("%s: %s: %w", q.ID, costly.Name(), err)
			}
			if c.Full {
				var total time.Duration
				for _, cost := range costs {
					total += cost
				}
				order := rank.Order(scores)
				line = append(line, fmt.Sprintf("%s %d", costly.Name(), record(method(costly.Name(), true), order, total)))
				for _, cheap := range setup.Cheap {
					fused := rank.Order(rank.RRF(len(texts), cheapOrders[cheap.Name()], order))
					record(method("rrf("+cheap.Name()+", "+costly.Name()+")", true), fused, total+cheapTime[cheap.Name()])
				}
			}
			for _, cheap := range setup.Cheap {
				for _, head := range setup.Heads {
					order, took := stage(cheapOrders[cheap.Name()], scores, costs, head)
					name := fmt.Sprintf("%s -> %s@%d", cheap.Name(), costly.Name(), head)
					r := record(method(name, true), order, took+cheapTime[cheap.Name()])
					if head == maxHead {
						line = append(line, fmt.Sprintf("%s %d", name, r))
					}
				}
			}
		}
		fmt.Fprintln(progress, strings.Join(line, ", "))
	}
	return study, nil
}

// stage reorders the first head passages of a cheap order by the costly
// scores; the rest keep the cheap order. took is the costly scoring time of
// that head.
func stage(cheap []int, scores []float64, costs []time.Duration, head int) ([]int, time.Duration) {
	head = min(head, len(cheap))
	top := append([]int(nil), cheap[:head]...)
	sort.SliceStable(top, func(a, b int) bool { return scores[top[a]] > scores[top[b]] })
	var took time.Duration
	for _, index := range top {
		took += costs[index]
	}
	return append(top, cheap[head:]...), took
}

// Print writes the comparison table.
func (s *RankStudy) Print(w io.Writer) {
	fmt.Fprintf(w, "\nquestions %d (answerable, with passages), passages %d, SIZE ERRORS %d\n", s.Questions, s.Passages, s.SizeErrors)
	fmt.Fprintf(w, "no passage holds the answer (search or reading missed it; left out below): %d\n\n", s.NoAnswer)
	fmt.Fprintf(w, "%-40s %6s %6s %6s %6s %5s %4s %9s %9s\n", "method", "hit@1", "hit@3", "hit@5", "hit@10", "MRR", "miss", "time p50", "time p90")
	for _, m := range s.Methods {
		total := len(m.Ranks) + m.Missing
		hits := func(k int) string {
			n := 0
			for _, r := range m.Ranks {
				if r <= k {
					n++
				}
			}
			return fmt.Sprintf("%d/%d", n, total)
		}
		mrr := 0.0
		for _, r := range m.Ranks {
			mrr += 1 / float64(r)
		}
		if total > 0 {
			mrr /= float64(total)
		}
		mark := ""
		if m.Estimated {
			mark = "~"
		}
		fmt.Fprintf(w, "%-40s %6s %6s %6s %6s %5.2f %4d %9s %9s\n", m.Name, hits(1), hits(3), hits(5), hits(10), mrr, m.Missing,
			mark+roundMS(Percentile(m.Times, 50)).String(), mark+roundMS(Percentile(m.Times, 90)).String())
	}
	fmt.Fprintln(w, "\nmiss: the method lost the answer passage (size error).")
	fmt.Fprintln(w, "~: scoring time summed from cached per-passage costs (a batch's time is shared by passage length).")
}

// scoreCache keeps costly scores on disk, keyed by ranker, need and text.
type scoreCache struct {
	mu      sync.Mutex
	file    *os.File
	entries map[string]cachedScore
}

type cachedScore struct {
	Ranker string  `json:"ranker"`
	Key    string  `json:"key"`
	Score  float64 `json:"score"`
	MS     float64 `json:"ms"`
}

func openScoreCache(path string) (*scoreCache, error) {
	cache := &scoreCache{entries: map[string]cachedScore{}}
	if file, err := os.Open(path); err == nil {
		scanner := bufio.NewScanner(file)
		scanner.Buffer(make([]byte, 1<<16), 1<<20)
		for scanner.Scan() {
			var entry cachedScore
			if json.Unmarshal(scanner.Bytes(), &entry) == nil {
				cache.entries[entry.Ranker+"\x00"+entry.Key] = entry
			}
		}
		file.Close()
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	cache.file = file
	return cache, nil
}

func (c *scoreCache) Close() error { return c.file.Close() }

func scoreKey(need, text string) string {
	sum := sha256.Sum256([]byte(need + "\x00" + text))
	return hex.EncodeToString(sum[:])
}

// score returns scores and per-passage costs for the wanted passages,
// scoring the missing ones in one call (its time shared by length).
func (c *scoreCache) score(ctx context.Context, ranker rank.Ranker, need string, texts []string, wanted map[int]bool) ([]float64, []time.Duration, error) {
	scores := make([]float64, len(texts))
	costs := make([]time.Duration, len(texts))
	var missing []int
	for index := range wanted {
		entry, ok := c.entries[ranker.Name()+"\x00"+scoreKey(need, texts[index])]
		if ok {
			scores[index], costs[index] = entry.Score, time.Duration(entry.MS*float64(time.Millisecond))
		} else {
			missing = append(missing, index)
		}
	}
	if len(missing) == 0 {
		return scores, costs, nil
	}
	sort.Ints(missing)
	docs := make([]string, len(missing))
	chars := 0
	for i, index := range missing {
		docs[i] = texts[index]
		chars += len(texts[index])
	}
	start := time.Now()
	fresh, err := ranker.Score(ctx, need, docs)
	if err != nil {
		return nil, nil, err
	}
	took := time.Since(start)
	c.mu.Lock()
	defer c.mu.Unlock()
	encoder := json.NewEncoder(c.file)
	for i, index := range missing {
		share := took * time.Duration(len(docs[i])) / time.Duration(max(chars, 1))
		scores[index], costs[index] = fresh[i], share
		entry := cachedScore{Ranker: ranker.Name(), Key: scoreKey(need, docs[i]), Score: fresh[i], MS: float64(share) / float64(time.Millisecond)}
		c.entries[entry.Ranker+"\x00"+entry.Key] = entry
		if err := encoder.Encode(entry); err != nil {
			return nil, nil, err
		}
	}
	return scores, costs, nil
}

// passageCache keeps split pages on disk: splitting asks the scorer's
// tokenizer many times.
type passageCache struct {
	file    *os.File
	entries map[string][]passages.Passage
}

type cachedSplit struct {
	Key      string             `json:"key"`
	Passages []passages.Passage `json:"passages"`
}

func openPassageCache(path string) (*passageCache, error) {
	cache := &passageCache{entries: map[string][]passages.Passage{}}
	if file, err := os.Open(path); err == nil {
		reader := bufio.NewReader(file)
		for {
			line, err := reader.ReadBytes('\n')
			var entry cachedSplit
			if len(line) > 0 && json.Unmarshal(line, &entry) == nil {
				cache.entries[entry.Key] = entry.Passages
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
	cache.file = file
	return cache, nil
}

func (c *passageCache) Close() error { return c.file.Close() }

// get returns a page's passages for this budget; an unreadable page has none.
func (c *passageCache) get(ctx context.Context, setup RankSetup, page CorpusPage, budget int) ([]passages.Passage, error) {
	body, err := os.ReadFile(filepath.Join(setup.Dir, page.File))
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(body)
	key := fmt.Sprintf("%s|%x|%d", page.File, sum[:8], budget)
	if cached, ok := c.entries[key]; ok {
		return cached, nil
	}
	url := page.FinalURL
	if url == "" {
		url = page.URL
	}
	var split []passages.Passage
	doc, err := setup.Extractor.Extract(url, body)
	if err == nil {
		split, err = passages.Split(ctx, doc, budget, setup.Sizer)
		if err != nil {
			return nil, fmt.Errorf("splitting %s: %w", url, err)
		}
	}
	c.entries[key] = split
	return split, json.NewEncoder(c.file).Encode(cachedSplit{Key: key, Passages: split})
}
