package search

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type fakeEngine struct {
	delay        time.Duration
	urls         []string
	unresponsive string // reason reported by SearXNG when set
	status       int
}

func fakeSearXNG(t *testing.T, engines map[string]fakeEngine) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/search" || r.URL.Query().Get("format") != "json" {
			http.NotFound(w, r)
			return
		}
		name := r.URL.Query().Get("engines")
		engine, ok := engines[name]
		if !ok {
			t.Errorf("unexpected engine %q", name)
			return
		}
		select {
		case <-time.After(engine.delay):
		case <-r.Context().Done():
			return
		}
		if engine.status != 0 {
			w.WriteHeader(engine.status)
			return
		}
		type item struct {
			URL     string `json:"url"`
			Title   string `json:"title"`
			Content string `json:"content"`
		}
		answer := struct {
			Results      []item     `json:"results"`
			Unresponsive [][]string `json:"unresponsive_engines"`
		}{Results: []item{}, Unresponsive: [][]string{}}
		for _, u := range engine.urls {
			answer.Results = append(answer.Results, item{URL: u, Title: "title " + u, Content: name + " snippet"})
		}
		if engine.unresponsive != "" {
			answer.Unresponsive = append(answer.Unresponsive, []string{name, engine.unresponsive})
		}
		json.NewEncoder(w).Encode(answer)
	}))
}

func TestProgressiveFusion(t *testing.T) {
	server := fakeSearXNG(t, map[string]fakeEngine{
		"fast":    {delay: 0, urls: []string{"https://a.example/1", "https://b.example/2"}},
		"slow":    {delay: 150 * time.Millisecond, urls: []string{"https://c.example/3", "https://www.b.example/2/"}},
		"blocked": {delay: 20 * time.Millisecond, unresponsive: "CAPTCHA"},
	})
	defer server.Close()
	provider := NewSearXNG(server.URL, []string{"fast", "slow", "blocked"}, nil)

	var updates []Update
	outcome, err := provider.Search(context.Background(), Query{Text: "q", Language: "fr"}, func(u Update) {
		updates = append(updates, u)
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(updates) != 3 || updates[0].Engine.Engine != "fast" || updates[2].Engine.Engine != "slow" {
		t.Fatalf("updates must arrive as engines answer, got %v", engineNames(updates))
	}
	if len(updates[0].Results) != 2 {
		t.Fatalf("the fast engine's results must be published at once: %+v", updates[0].Results)
	}
	if updates[1].Engine.Error != "captcha" || updates[1].Engine.OK() {
		t.Fatalf("blocked engine report = %+v", updates[1].Engine)
	}
	// b.example/2 is returned by two engines (www. and trailing slash
	// differ): it is one result and comes first.
	if len(outcome.Results) != 3 {
		t.Fatalf("results = %+v", outcome.Results)
	}
	top := outcome.Results[0]
	if Key(top.URL) != "b.example/2" || len(top.Engines) != 2 || top.Ranks["fast"] != 2 || top.Ranks["slow"] != 2 {
		t.Fatalf("top = %+v", top)
	}
	if len(outcome.Engines) != 3 {
		t.Fatalf("engine reports = %+v", outcome.Engines)
	}
}

func TestDeadlineKeepsWhatArrived(t *testing.T) {
	server := fakeSearXNG(t, map[string]fakeEngine{
		"fast": {urls: []string{"https://a.example/"}},
		"hung": {delay: time.Hour},
	})
	defer server.Close()
	provider := NewSearXNG(server.URL, []string{"fast", "hung"}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	outcome, err := provider.Search(ctx, Query{Text: "q"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("search must return at the deadline")
	}
	if len(outcome.Results) != 1 {
		t.Fatalf("results = %+v", outcome.Results)
	}
	var hung EngineReport
	for _, report := range outcome.Engines {
		if report.Engine == "hung" {
			hung = report
		}
	}
	if !strings.HasPrefix(hung.Error, "cancelled") {
		t.Fatalf("hung engine report = %+v", hung)
	}
}

func TestAllEnginesFailing(t *testing.T) {
	server := fakeSearXNG(t, map[string]fakeEngine{
		"a": {status: http.StatusForbidden},
		"b": {unresponsive: "timeout"},
	})
	defer server.Close()
	_, err := NewSearXNG(server.URL, []string{"a", "b"}, nil).Search(context.Background(), Query{Text: "q"}, nil)
	if err == nil || !strings.Contains(err.Error(), "json format") || !strings.Contains(err.Error(), "timeout") {
		t.Fatalf("want every reason in the error, got %v", err)
	}
}

func TestNoResultsIsNotAFailure(t *testing.T) {
	server := fakeSearXNG(t, map[string]fakeEngine{"a": {}})
	defer server.Close()
	outcome, err := NewSearXNG(server.URL, []string{"a"}, nil).Search(context.Background(), Query{Text: "q"}, nil)
	if err != nil || len(outcome.Results) != 0 || outcome.Engines[0].Error != "" {
		t.Fatalf("outcome=%+v err=%v", outcome, err)
	}
}

func TestKey(t *testing.T) {
	cases := map[string]string{
		"https://www.Example.com/a/?utm_source=x&id=3#top": "example.com/a?id=3",
		"http://example.com/a":                             "example.com/a",
		"https://example.com:8443/":                        "example.com:8443",
		"https://example.com/?fbclid=1":                    "example.com",
		"ftp://example.com/file":                           "",
		"not a url":                                        "",
	}
	for raw, want := range cases {
		if got := Key(raw); got != want {
			t.Errorf("Key(%q) = %q, want %q", raw, got, want)
		}
	}
}

func engineNames(updates []Update) []string {
	names := make([]string, len(updates))
	for i, u := range updates {
		names[i] = u.Engine.Engine
	}
	return names
}

func TestWeightedFusion(t *testing.T) {
	list := func(urls ...string) []Result {
		var out []Result
		for _, u := range urls {
			out = append(out, Result{URL: u, Title: u})
		}
		return out
	}
	// Unweighted, the weak engine's first result ties the strong one's and
	// wins on first-seen order; weighted, the strong engine leads.
	for _, c := range []struct {
		weights map[string]float64
		first   string
	}{
		{nil, "https://junk.example/"},
		{map[string]float64{"weak": 0.2}, "https://good.example/"},
	} {
		f := newFuser(c.weights)
		f.add("weak", list("https://junk.example/"))
		f.add("strong", list("https://good.example/"))
		if got := f.snapshot()[0].URL; got != c.first {
			t.Fatalf("weights %v: first = %s, want %s", c.weights, got, c.first)
		}
	}
}

func TestFuseLists(t *testing.T) {
	r := func(urls ...string) []Result {
		var out []Result
		for _, u := range urls {
			out = append(out, Result{URL: u})
		}
		return out
	}
	var got []string
	for _, result := range FuseLists([][]Result{r("https://a/", "https://b/", "https://c/"), r("https://c/", "https://d/")}) {
		got = append(got, result.URL)
	}
	if want := "https://c/ https://a/ https://b/ https://d/"; strings.Join(got, " ") != want {
		t.Fatalf("fused %v, want %s (c is in both lists, then the first list's order)", got, want)
	}
	if len(FuseLists(nil)) != 0 {
		t.Fatal("no list, no result")
	}
}
