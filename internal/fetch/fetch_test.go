package fetch

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func fetchErr(t *testing.T, err error) *Error {
	t.Helper()
	var e *Error
	if !errors.As(err, &e) {
		t.Fatalf("want a *fetch.Error, got %T: %v", err, err)
	}
	return e
}

func TestFetchHTMLWithHeaders(t *testing.T) {
	var gotUA, gotLang string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/old" {
			http.Redirect(w, r, "/new", http.StatusMovedPermanently)
			return
		}
		gotUA, gotLang = r.Header.Get("User-Agent"), r.Header.Get("Accept-Language")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte("<html><body><p>Bonjour</p></body></html>"))
	}))
	defer server.Close()

	page, err := New(nil, true).NewSession().Fetch(context.Background(), server.URL+"/old", "fr")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(page.FinalURL, "/new") || page.URL != server.URL+"/old" || !page.IsHTML() {
		t.Fatalf("page = %+v", page)
	}
	if !strings.Contains(gotUA, "Mozilla/5.0") || !strings.HasPrefix(gotLang, "fr,fr-FR") {
		t.Fatalf("headers: UA %q, Accept-Language %q", gotUA, gotLang)
	}
	if string(page.Body) != "<html><body><p>Bonjour</p></body></html>" {
		t.Fatalf("body = %q", page.Body)
	}
}

func TestCharsets(t *testing.T) {
	latin1 := []byte("<html><head><meta charset=\"iso-8859-1\"></head><body>caf\xe9 d\xe9j\xe0</body></html>")
	cases := map[string]struct {
		contentType string
		body        []byte
	}{
		"meta declaration": {"text/html", latin1},
		"http header":      {"text/html; charset=ISO-8859-1", []byte("<p>caf\xe9 d\xe9j\xe0</p>")},
		"no declaration":   {"text/html", []byte("<p>café déjà</p>")},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", c.contentType)
				w.Write(c.body)
			}))
			defer server.Close()
			page, err := New(nil, true).NewSession().Fetch(context.Background(), server.URL, "")
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(page.Body), "café déjà") {
				t.Fatalf("not decoded to UTF-8: %q", page.Body)
			}
		})
	}
}

func TestFailuresAreClassified(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/forbidden":
			w.WriteHeader(http.StatusForbidden)
		case "/missing":
			w.WriteHeader(http.StatusNotFound)
		case "/pdf":
			w.Header().Set("Content-Type", "application/pdf")
			w.Write([]byte("%PDF-1.7"))
		}
	}))
	defer server.Close()
	session := New(nil, true).NewSession()
	for path, want := range map[string]Kind{"/forbidden": KindBlocked, "/missing": KindHTTP, "/pdf": KindUnsupported} {
		_, err := session.Fetch(context.Background(), server.URL+path, "")
		if e := fetchErr(t, err); e.Kind != want {
			t.Errorf("%s: kind %s, want %s (%v)", path, e.Kind, want, err)
		}
	}
	_, err := session.Fetch(context.Background(), "ftp://example.com/x", "")
	if e := fetchErr(t, err); e.Kind != KindInvalid {
		t.Errorf("ftp: kind %s", e.Kind)
	}
	_, err = session.Fetch(context.Background(), "http://127.0.0.1:1/", "")
	if e := fetchErr(t, err); e.Kind != KindNetwork {
		t.Errorf("closed port: kind %s", e.Kind)
	}
}

func TestDeadlineIsGlobalNotPerPage(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte("<p>ok</p>"))
	}))
	defer server.Close()
	// Releasing closes the channel: every /slow handler still waiting goes
	// on, including the first one if the server has not yet seen its client
	// leave (under load it may not have: a single send could then be taken
	// by that abandoned handler, and the retry below would wait forever).
	var once sync.Once
	releaseAll := func() { once.Do(func() { close(release) }) }
	defer releaseAll()

	session := New(nil, true).NewSession()
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	var wg sync.WaitGroup
	results := map[string]error{}
	var mu sync.Mutex
	for _, path := range []string{"/fast", "/slow"} {
		wg.Add(1)
		go func(path string) {
			defer wg.Done()
			_, err := session.Fetch(ctx, server.URL+path, "")
			mu.Lock()
			results[path] = err
			mu.Unlock()
		}(path)
	}
	wg.Wait()
	if results["/fast"] != nil {
		t.Fatalf("fast page: %v", results["/fast"])
	}
	if e := fetchErr(t, results["/slow"]); e.Kind != KindDeadline {
		t.Fatalf("slow page: %v", results["/slow"])
	}

	// A deadline is not remembered as the page's fate: a later run with
	// time left gets it.
	releaseAll()
	retryCtx, cancelRetry := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancelRetry()
	page, err := session.Fetch(retryCtx, server.URL+"/slow", "")
	if err != nil || string(page.Body) != "<p>ok</p>" {
		t.Fatalf("retry after deadline: %v", err)
	}
}

func TestSessionDownloadsOnce(t *testing.T) {
	var hits atomic.Int32
	gate := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		<-gate
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte("<p>once</p>"))
	}))
	defer server.Close()

	session := New(nil, true).NewSession()
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := session.Fetch(context.Background(), server.URL, ""); err != nil {
				t.Error(err)
			}
		}()
	}
	time.Sleep(50 * time.Millisecond) // let every caller join the same download
	close(gate)
	wg.Wait()
	if _, err := session.Fetch(context.Background(), server.URL, ""); err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 1 {
		t.Fatalf("%d downloads, want 1", hits.Load())
	}
	// Another session (another conversation) does not share the cache.
	if _, err := New(nil, true).NewSession().Fetch(context.Background(), server.URL, ""); err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 2 {
		t.Fatalf("%d downloads, want 2", hits.Load())
	}
}

func TestTooLargeFailsLoudly(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		chunk := []byte(strings.Repeat("x", 1<<20))
		for i := 0; i <= MaxBody>>20; i++ {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	}))
	defer server.Close()
	_, err := New(nil, true).NewSession().Fetch(context.Background(), server.URL, "")
	if e := fetchErr(t, err); e.Kind != KindTooLarge {
		t.Fatalf("kind %s", e.Kind)
	}
}
