package search

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// SearXNG queries a SearXNG instance once per engine, in parallel.
type SearXNG struct {
	base    string
	engines []string
	weights map[string]float64
	http    *http.Client
}

// NewSearXNG returns a provider for the instance at baseURL querying the
// given engines. httpClient may be nil.
func NewSearXNG(baseURL string, engines []string, httpClient *http.Client) *SearXNG {
	if httpClient == nil {
		httpClient = &http.Client{Transport: &http.Transport{
			Proxy:               http.ProxyFromEnvironment,
			MaxIdleConnsPerHost: 64, // one request per engine at once, keep them all warm
			IdleConnTimeout:     90 * time.Second,
		}}
	}
	return &SearXNG{base: strings.TrimRight(baseURL, "/"), engines: engines, http: httpClient}
}

// WithWeights weighs each engine's votes in the fusion (unlisted engines
// weigh 1): an engine known to return off-topic pages can be heard less
// without being dropped.
func (s *SearXNG) WithWeights(weights map[string]float64) *SearXNG {
	s.weights = weights
	return s
}

// Engines returns the engines queried.
func (s *SearXNG) Engines() []string { return append([]string(nil), s.engines...) }

type engineAnswer struct {
	report  EngineReport
	results []Result
}

// Search implements Provider.
func (s *SearXNG) Search(ctx context.Context, q Query, onUpdate func(Update)) (Outcome, error) {
	if len(s.engines) == 0 {
		return Outcome{}, errors.New("searxng: no engine configured")
	}
	answers := make(chan engineAnswer, len(s.engines))
	for _, engine := range s.engines {
		go func(engine string) {
			start := time.Now()
			results, err := s.queryEngine(ctx, q, engine)
			report := EngineReport{Engine: engine, Results: len(results), Duration: time.Since(start)}
			if err != nil {
				report.Error = err.Error()
			}
			answers <- engineAnswer{report: report, results: results}
		}(engine)
	}

	f := newFuser(s.weights)
	var outcome Outcome
	pending := map[string]bool{}
	for _, engine := range s.engines {
		pending[engine] = true
	}
	for len(pending) > 0 {
		select {
		case answer := <-answers:
			delete(pending, answer.report.Engine)
			f.add(answer.report.Engine, answer.results)
			outcome.Engines = append(outcome.Engines, answer.report)
			if onUpdate != nil {
				onUpdate(Update{Engine: answer.report, Results: f.snapshot()})
			}
		case <-ctx.Done():
			// The goroutines still running end on the same ctx and write into
			// the buffered channel; nobody needs to wait for them.
			for _, engine := range s.engines {
				if pending[engine] {
					outcome.Engines = append(outcome.Engines, EngineReport{Engine: engine, Error: "cancelled: " + ctx.Err().Error()})
				}
			}
			pending = nil
		}
	}
	outcome.Results = f.snapshot()
	if len(outcome.Results) == 0 {
		var reasons []string
		for _, report := range outcome.Engines {
			if report.Error != "" {
				reasons = append(reasons, report.Engine+": "+report.Error)
			}
		}
		if len(reasons) == len(s.engines) {
			return outcome, fmt.Errorf("searxng: every engine failed (%s)", strings.Join(reasons, "; "))
		}
	}
	return outcome, nil
}

// searxngResponse is the subset of SearXNG's JSON output we use.
type searxngResponse struct {
	Results []struct {
		URL           string  `json:"url"`
		Title         string  `json:"title"`
		Content       string  `json:"content"`
		PublishedDate *string `json:"publishedDate"`
		Thumbnail     string  `json:"thumbnail"`
		ImgSrc        string  `json:"img_src"`
	} `json:"results"`
	Unresponsive [][]string `json:"unresponsive_engines"`
}

func (s *SearXNG) queryEngine(ctx context.Context, q Query, engine string) ([]Result, error) {
	params := url.Values{}
	params.Set("q", q.Text)
	params.Set("format", "json")
	params.Set("engines", engine)
	params.Set("pageno", "1")
	params.Set("safesearch", "0")
	if q.Language != "" {
		params.Set("language", q.Language)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.base+"/search?"+params.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := s.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("cancelled: %w", ctx.Err())
		}
		return nil, fmt.Errorf("searxng unreachable: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("reading searxng answer: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		hint := ""
		if resp.StatusCode == http.StatusForbidden {
			hint = " (is the json format enabled in SearXNG's settings.yml?)"
		}
		return nil, fmt.Errorf("searxng HTTP %d%s", resp.StatusCode, hint)
	}
	var decoded searxngResponse
	if err := json.Unmarshal(body, &decoded); err != nil {
		return nil, fmt.Errorf("decoding searxng answer: %w", err)
	}
	results := make([]Result, 0, len(decoded.Results))
	for _, item := range decoded.Results {
		result := Result{
			URL:     item.URL,
			Title:   strings.TrimSpace(item.Title),
			Snippet: strings.TrimSpace(item.Content),
			Image:   item.Thumbnail,
		}
		if result.Image == "" {
			result.Image = item.ImgSrc
		}
		if item.PublishedDate != nil {
			if published, ok := parseDate(*item.PublishedDate); ok {
				result.Published = &published
			}
		}
		results = append(results, result)
	}
	if len(results) == 0 {
		for _, pair := range decoded.Unresponsive {
			if len(pair) >= 2 && pair[0] == engine {
				return nil, errors.New(strings.ToLower(pair[1]))
			}
		}
	}
	return results, nil
}

func parseDate(value string) (time.Time, bool) {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05", "2006-01-02 15:04:05", "2006-01-02"} {
		if t, err := time.Parse(layout, value); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}
