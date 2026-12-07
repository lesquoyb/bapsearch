package eval

import (
	"context"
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
	"github.com/lesquoyb/bapsearch/internal/fetch"
	"github.com/lesquoyb/bapsearch/internal/llm"
	"github.com/lesquoyb/bapsearch/internal/search"
)

// ReformulatePrompt asks the generator for the need and search queries of
// a question (docs/refonte.md § 6), the reformulation measured here before
// it goes on the simple mode's path.
const ReformulatePrompt = `You prepare a web search for the user's question. Say in one sentence what the user needs to know, in the language of the question. Then give 1 to 3 web search queries, in the language of the question: the few words a search engine needs to find pages that answer it, each worded differently. Give the language of the question as a code such as fr or en.`

var reformulateSchema = json.RawMessage(`{"type":"object","properties":{"need":{"type":"string"},"queries":{"type":"array","minItems":1,"maxItems":3,"items":{"type":"string"}},"language":{"type":"string"}},"required":["need","queries","language"],"additionalProperties":false}`)

// Reformulation variants: which result list the pages read come from.
const (
	VariantRaw          = "raw"              // the question as typed
	VariantReformulated = "reformulated"     // the generator's queries, fused
	VariantBoth         = "raw+reformulated" // all of them, fused
	// VariantUnion reads the raw pages and, besides, the reformulated
	// ones it did not have: more pages read.
	VariantUnion = "raw ∪ reformulated"
	// VariantRawMore reads as many raw pages as VariantUnion reads pages:
	// the control that tells reformulation from reading more.
	VariantRawMore = "raw, as many pages"
)

// Variants in report order.
var Variants = []string{VariantRaw, VariantReformulated, VariantBoth, VariantUnion, VariantRawMore}

// ReformulateSetup is what MeasureReformulation needs.
type ReformulateSetup struct {
	Search    search.Provider
	Fetcher   *fetch.Fetcher
	Extractor extract.Extractor
	Generator llm.Generator
	// Sources is how many pages each variant reads.
	Sources int
	// Deadline bounds each question's page fetching (a measurement must
	// end); Pause separates questions (engines limit bursts).
	Deadline, Pause time.Duration
}

// ReformulationRow is one question's measure.
type ReformulationRow struct {
	Question string   `json:"question"`
	Kind     string   `json:"kind"`
	Need     string   `json:"need,omitempty"`
	Queries  []string `json:"queries,omitempty"`
	// GenerateMS is the reformulation (generator) time, RawMS the raw
	// search's, QueriesMS the longest of the reformulated queries' searches
	// (sent one after the other here: sent together, they made every engine
	// time out): sent together, the reformulated results would come about
	// GenerateMS+QueriesMS after the question, the raw ones RawMS after it.
	GenerateMS int64 `json:"generate_ms"`
	RawMS      int64 `json:"raw_ms"`
	QueriesMS  int64 `json:"queries_ms"`
	// Per variant: answer pages among the Sources read, pages that could
	// not be read (relevance unknown), and the URLs.
	Answer  map[string]int      `json:"answer"`
	Unknown map[string]int      `json:"unknown"`
	URLs    map[string][]string `json:"urls"`
	Error   string              `json:"error,omitempty"`
}

// ReformulationStudy is the outcome of MeasureReformulation.
type ReformulationStudy struct {
	Sources int
	Rows    []ReformulationRow
}

// MeasureReformulation searches each question as typed and with the
// generator's queries (the raw search while the generator writes), reads the
// first Sources pages of each variant and counts those holding the expected
// answer. Rows are appended to dir/reformulation.jsonl as they come.
func MeasureReformulation(ctx context.Context, setup ReformulateSetup, questions []Question, dir string, progress io.Writer) (*ReformulationStudy, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	file, err := os.Create(filepath.Join(dir, "reformulation.jsonl"))
	if err != nil {
		return nil, err
	}
	defer file.Close()
	encoder := json.NewEncoder(file)
	study := &ReformulationStudy{Sources: setup.Sources}
	for index, q := range questions {
		if index > 0 && setup.Pause > 0 {
			select {
			case <-time.After(setup.Pause):
			case <-ctx.Done():
				return study, ctx.Err()
			}
		}
		row := measureOne(ctx, setup, q)
		if ctx.Err() != nil {
			return study, ctx.Err()
		}
		study.Rows = append(study.Rows, row)
		if err := encoder.Encode(row); err != nil {
			return study, err
		}
		fmt.Fprintf(progress, "%2d/%d %-28s raw %d  reformulated %d  both %d  union %d/%d  raw-more %d/%d  (generator %.1fs, queries %q)%s\n",
			index+1, len(questions), q.ID, row.Answer[VariantRaw], row.Answer[VariantReformulated], row.Answer[VariantBoth],
			row.Answer[VariantUnion], len(row.URLs[VariantUnion]), row.Answer[VariantRawMore], len(row.URLs[VariantRawMore]),
			float64(row.GenerateMS)/1000, row.Queries, errorSuffix(row.Error))
	}
	return study, nil
}

func errorSuffix(err string) string {
	if err == "" {
		return ""
	}
	return " — " + err
}

func measureOne(ctx context.Context, setup ReformulateSetup, q Question) ReformulationRow {
	row := ReformulationRow{Question: q.ID, Kind: q.Kind, Answer: map[string]int{}, Unknown: map[string]int{}, URLs: map[string][]string{}}
	query := func(text string) ([]search.Result, time.Duration, error) {
		start := time.Now()
		outcome, err := setup.Search.Search(ctx, search.Query{Text: text, Language: q.Lang}, nil)
		return outcome.Results, time.Since(start), err
	}

	// The raw search and the reformulation start together; the
	// reformulated queries go out together once the generator answers.
	var raw []search.Result
	var rawErr error
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		var took time.Duration
		raw, took, rawErr = query(q.Question)
		row.RawMS = took.Milliseconds()
	}()
	start := time.Now()
	result, err := setup.Generator.Stream(ctx, llm.ChatRequest{
		Messages:   []llm.Message{{Role: "system", Content: ReformulatePrompt}, {Role: "user", Content: q.Question}},
		JSONSchema: reformulateSchema,
	}, nil)
	row.GenerateMS = time.Since(start).Milliseconds()
	var lists [][]search.Result
	if err != nil {
		row.Error = "reformulation: " + err.Error()
	} else {
		var out struct {
			Need    string   `json:"need"`
			Queries []string `json:"queries"`
		}
		if err := json.Unmarshal([]byte(result.Content), &out); err != nil {
			row.Error = "reformulation is not the JSON asked for: " + err.Error()
		}
		row.Need = strings.TrimSpace(out.Need)
		seen := map[string]bool{}
		for _, text := range out.Queries {
			text = strings.TrimSpace(text)
			if text != "" && !seen[strings.ToLower(text)] {
				seen[strings.ToLower(text)] = true
				row.Queries = append(row.Queries, text)
			}
		}
		for _, text := range row.Queries {
			results, took, err := query(text)
			lists = append(lists, results)
			if ms := took.Milliseconds(); ms > row.QueriesMS {
				row.QueriesMS = ms
			}
			if err != nil && row.Error == "" {
				row.Error = fmt.Sprintf("query %q: %v", text, err)
			}
		}
	}
	wg.Wait()
	if rawErr != nil && row.Error == "" {
		row.Error = "raw search: " + rawErr.Error()
	}

	row.URLs[VariantRaw] = top(raw, setup.Sources)
	row.URLs[VariantReformulated] = top(fuseLists(lists), setup.Sources)
	row.URLs[VariantBoth] = top(fuseLists(append([][]search.Result{raw}, lists...)), setup.Sources)
	row.URLs[VariantUnion] = append([]string{}, row.URLs[VariantRaw]...)
	inRaw := map[string]bool{}
	for _, url := range row.URLs[VariantRaw] {
		inRaw[search.Key(url)] = true
	}
	for _, url := range row.URLs[VariantReformulated] {
		if !inRaw[search.Key(url)] {
			row.URLs[VariantUnion] = append(row.URLs[VariantUnion], url)
		}
	}
	row.URLs[VariantRawMore] = top(raw, len(row.URLs[VariantUnion]))

	// Every page read by some variant, fetched once.
	answer := map[string]bool{}
	unknown := map[string]bool{}
	var all []string
	seen := map[string]bool{}
	for _, variant := range Variants {
		for _, url := range row.URLs[variant] {
			if !seen[url] {
				seen[url] = true
				all = append(all, url)
			}
		}
	}
	session := setup.Fetcher.NewSession()
	fetchCtx, cancel := context.WithTimeout(ctx, setup.Deadline)
	defer cancel()
	var mu sync.Mutex
	var pages sync.WaitGroup
	for _, url := range all {
		pages.Add(1)
		go func() {
			defer pages.Done()
			page, err := session.Fetch(fetchCtx, url, q.Lang)
			holds, known := false, err == nil
			if err == nil {
				if doc, err := setup.Extractor.Extract(page.FinalURL, page.Body); err == nil {
					holds = q.Matches(doc.Text())
				} else if !errors.Is(err, extract.ErrNoContent) {
					known = false
				}
			}
			mu.Lock()
			answer[url], unknown[url] = holds, !known
			mu.Unlock()
		}()
	}
	pages.Wait()
	for _, variant := range Variants {
		for _, url := range row.URLs[variant] {
			if answer[url] {
				row.Answer[variant]++
			}
			if unknown[url] {
				row.Unknown[variant]++
			}
		}
	}
	return row
}

// fuseLists merges result lists by reciprocal rank fusion, earlier lists
// first on ties.
func fuseLists(lists [][]search.Result) []search.Result {
	type entry struct {
		result search.Result
		score  float64
		first  int
	}
	byKey := map[string]*entry{}
	n := 0
	for _, list := range lists {
		for rank, result := range list {
			key := search.Key(result.URL)
			e, ok := byKey[key]
			if !ok {
				e = &entry{result: result, first: n}
				byKey[key] = e
				n++
			}
			e.score += 1 / float64(60+rank+1)
		}
	}
	entries := make([]*entry, 0, len(byKey))
	for _, e := range byKey {
		entries = append(entries, e)
	}
	sort.Slice(entries, func(a, b int) bool {
		if entries[a].score != entries[b].score {
			return entries[a].score > entries[b].score
		}
		return entries[a].first < entries[b].first
	})
	out := make([]search.Result, len(entries))
	for i, e := range entries {
		out[i] = e.result
	}
	return out
}

func top(results []search.Result, n int) []string {
	var out []string
	for i, r := range results {
		if i == n {
			break
		}
		out = append(out, r.URL)
	}
	return out
}

// Print reports the variants side by side, then the time the
// reformulation costs.
func (s *ReformulationStudy) Print(w io.Writer) {
	answerable := 0
	for _, row := range s.Rows {
		if row.Kind != "unanswerable" {
			answerable++
		}
	}
	fmt.Fprintf(w, "\n%d questions (%d answerable), %d pages read per variant\n\n", len(s.Rows), answerable, s.Sources)
	fmt.Fprintf(w, "%-20s %10s %13s %18s %11s\n", "variant", "pages read", "answer pages", "questions with ≥1", "unreadable")
	for _, variant := range Variants {
		read, pagesFound, questions, unknown := 0, 0, 0, 0
		for _, row := range s.Rows {
			if row.Kind == "unanswerable" {
				continue
			}
			read += len(row.URLs[variant])
			pagesFound += row.Answer[variant]
			unknown += row.Unknown[variant]
			if row.Answer[variant] > 0 {
				questions++
			}
		}
		fmt.Fprintf(w, "%-20s %10d %13d %15d/%d %11d\n", variant, read, pagesFound, questions, answerable, unknown)
	}
	fmt.Fprintf(w, "\nby kind (answer pages: %s)\n", strings.Join(Variants, " / "))
	kinds := map[string][5]int{}
	var names []string
	for _, row := range s.Rows {
		k, ok := kinds[row.Kind]
		if !ok {
			names = append(names, row.Kind)
		}
		for i, variant := range Variants {
			k[i] += row.Answer[variant]
		}
		kinds[row.Kind] = k
	}
	sort.Strings(names)
	for _, name := range names {
		k := kinds[name]
		fmt.Fprintf(w, "  %-14s %d / %d / %d / %d / %d\n", name, k[0], k[1], k[2], k[3], k[4])
	}
	var generate, raw, ready []time.Duration
	failed := 0
	for _, row := range s.Rows {
		if row.Error != "" {
			failed++
		}
		generate = append(generate, time.Duration(row.GenerateMS)*time.Millisecond)
		raw = append(raw, time.Duration(row.RawMS)*time.Millisecond)
		ready = append(ready, time.Duration(row.GenerateMS+row.QueriesMS)*time.Millisecond)
	}
	fmt.Fprintf(w, "\nreformulation (generator): median %s, p90 %s\n", roundMS(Percentile(generate, 50)), roundMS(Percentile(generate, 90)))
	fmt.Fprintf(w, "raw results after: median %s; reformulated results (queries sent together) after about: median %s, p90 %s\n",
		roundMS(Percentile(raw, 50)), roundMS(Percentile(ready, 50)), roundMS(Percentile(ready, 90)))
	if failed > 0 {
		fmt.Fprintf(w, "%d question(s) with an error (see reformulation.jsonl)\n", failed)
	}
}
