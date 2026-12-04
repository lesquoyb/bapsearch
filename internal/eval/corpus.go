package eval

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/lesquoyb/bapsearch/internal/fetch"
	"github.com/lesquoyb/bapsearch/internal/search"
)

// CorpusPage is one fetched search result, recorded in the corpus manifest.
type CorpusPage struct {
	Question string   `json:"question"`
	Rank     int      `json:"rank"`
	URL      string   `json:"url"`
	FinalURL string   `json:"final_url,omitempty"`
	Title    string   `json:"title"`
	Snippet  string   `json:"snippet"`
	Engines  []string `json:"engines"`
	// File is the HTML file in the corpus directory, when fetched.
	File       string `json:"file,omitempty"`
	Kind       string `json:"kind,omitempty"` // fetch failure kind
	Error      string `json:"error,omitempty"`
	Status     int    `json:"status,omitempty"`
	DurationMS int64  `json:"duration_ms"`
	Bytes      int    `json:"bytes,omitempty"`
	// SearchMS is how long the search took for this question (same for all
	// its pages).
	SearchMS int64 `json:"search_ms"`
}

// ManifestName is the corpus manifest file.
const ManifestName = "manifest.jsonl"

// ResultsName holds every question's full fused result list.
const ResultsName = "results.jsonl"

// CorpusResults is one question's full result list, in search order.
type CorpusResults struct {
	Question string          `json:"question"`
	Results  []search.Result `json:"results"`
}

// BuildCorpus searches every question, fetches its top results in parallel
// under one deadline, and stores the pages and a manifest in dir. The
// deadline should be generous: the manifest records each page's duration,
// so the success rate of any shorter deadline can be computed afterwards.
func BuildCorpus(ctx context.Context, provider search.Provider, fetcher *fetch.Fetcher, questions []Question,
	top int, deadline, pause time.Duration, dir string, progress io.Writer) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	manifest, err := os.Create(filepath.Join(dir, ManifestName))
	if err != nil {
		return err
	}
	defer manifest.Close()
	encoder := json.NewEncoder(manifest)
	resultsFile, err := os.Create(filepath.Join(dir, ResultsName))
	if err != nil {
		return err
	}
	defer resultsFile.Close()
	resultsEncoder := json.NewEncoder(resultsFile)

	for index, q := range questions {
		if index > 0 && pause > 0 {
			select {
			case <-time.After(pause):
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		start := time.Now()
		outcome, err := provider.Search(ctx, search.Query{Text: q.Question, Language: q.Lang}, nil)
		searchTime := time.Since(start)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			fmt.Fprintf(progress, "%-28s search failed: %v\n", q.ID, err)
			continue
		}
		if err := resultsEncoder.Encode(CorpusResults{Question: q.ID, Results: outcome.Results}); err != nil {
			return err
		}
		results := outcome.Results
		if len(results) > top {
			results = results[:top]
		}
		pages := make([]CorpusPage, len(results))
		session := fetcher.NewSession()
		fetchCtx, cancel := context.WithTimeout(ctx, deadline)
		var wg sync.WaitGroup
		for rank, result := range results {
			wg.Add(1)
			go func(rank int, result search.Result) {
				defer wg.Done()
				page := CorpusPage{
					Question: q.ID, Rank: rank + 1, URL: result.URL, Title: result.Title,
					Snippet: result.Snippet, Engines: result.Engines, SearchMS: searchTime.Milliseconds(),
				}
				began := time.Now()
				fetched, err := session.Fetch(fetchCtx, result.URL, q.Lang)
				page.DurationMS = time.Since(began).Milliseconds()
				var fetchErr *fetch.Error
				switch {
				case errors.As(err, &fetchErr):
					page.Kind, page.Error, page.Status = string(fetchErr.Kind), fetchErr.Error(), fetchErr.Status
				case err != nil:
					page.Kind, page.Error = "other", err.Error()
				default:
					page.FinalURL, page.Status, page.Bytes = fetched.FinalURL, fetched.Status, len(fetched.Body)
					page.File = fmt.Sprintf("%s-%02d.html", q.ID, rank+1)
					if err := os.WriteFile(filepath.Join(dir, page.File), fetched.Body, 0o644); err != nil {
						page.Kind, page.Error, page.File = "write", err.Error(), ""
					}
				}
				pages[rank] = page
			}(rank, result)
		}
		wg.Wait()
		cancel()
		ok := 0
		for _, page := range pages {
			if page.File != "" {
				ok++
			}
			if err := encoder.Encode(page); err != nil {
				return err
			}
		}
		fmt.Fprintf(progress, "%2d/%d %-28s search %-6s fetched %d/%d\n", index+1, len(questions), q.ID,
			searchTime.Round(10*time.Millisecond), ok, len(pages))
	}
	return nil
}

// LoadResults reads every question's full result list (corpora built since
// results.jsonl exists).
func LoadResults(dir string) (map[string][]search.Result, error) {
	file, err := os.Open(filepath.Join(dir, ResultsName))
	if err != nil {
		return nil, err
	}
	defer file.Close()
	out := map[string][]search.Result{}
	reader := bufio.NewReader(file)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			var entry CorpusResults
			if err := json.Unmarshal(line, &entry); err != nil {
				return nil, fmt.Errorf("%s: %w", ResultsName, err)
			}
			out[entry.Question] = entry.Results
		}
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
	}
}

// LoadCorpus reads a corpus manifest.
func LoadCorpus(dir string) ([]CorpusPage, error) {
	file, err := os.Open(filepath.Join(dir, ManifestName))
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var pages []CorpusPage
	scanner := bufio.NewReader(file)
	for {
		line, err := scanner.ReadBytes('\n')
		if len(line) > 0 {
			var page CorpusPage
			if err := json.Unmarshal(line, &page); err != nil {
				return nil, fmt.Errorf("%s: %w", ManifestName, err)
			}
			pages = append(pages, page)
		}
		if err == io.EOF {
			return pages, nil
		}
		if err != nil {
			return nil, err
		}
	}
}

// FetchReport summarises fetching from a manifest, and what shorter
// deadlines would have kept.
func FetchReport(pages []CorpusPage, deadlines []time.Duration, w io.Writer) {
	kinds := map[string]int{}
	var durations []time.Duration
	ok := 0
	for _, page := range pages {
		if page.File != "" {
			ok++
			durations = append(durations, time.Duration(page.DurationMS)*time.Millisecond)
		} else {
			kinds[page.Kind]++
		}
	}
	fmt.Fprintf(w, "pages: %d, fetched: %d (%.0f%%)\n", len(pages), ok, pct(ok, len(pages)))
	for kind, count := range kinds {
		fmt.Fprintf(w, "  failed %-12s %d\n", kind, count)
	}
	fmt.Fprintf(w, "fetch time of fetched pages: p50 %s, p90 %s, max %s\n",
		roundMS(Percentile(durations, 50)), roundMS(Percentile(durations, 90)), roundMS(Percentile(durations, 100)))
	for _, deadline := range deadlines {
		kept := 0
		for _, d := range durations {
			if d <= deadline {
				kept++
			}
		}
		fmt.Fprintf(w, "  deadline %-5s would keep %d/%d pages (%.0f%%)\n", deadline, kept, len(pages), pct(kept, len(pages)))
	}
}
