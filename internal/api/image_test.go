package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/lesquoyb/bapsearch/internal/events"
	"github.com/lesquoyb/bapsearch/internal/fetch"
	"github.com/lesquoyb/bapsearch/internal/runs"
	"github.com/lesquoyb/bapsearch/internal/store"
)

func TestImageRelay(t *testing.T) {
	const png = "\x89PNG\x0D\x0A\x1A\x0A\x00\x00\x00\x0DIHDRpixels"
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/a.png" {
			io.WriteString(w, png)
			return
		}
		w.Header().Set("Content-Type", "image/svg+xml")
		io.WriteString(w, `<svg xmlns="http://www.w3.org/2000/svg"/>`)
	}))
	defer site.Close()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	bus := events.NewBus(st, nil)
	manager := runs.NewManager(bus, st, nil)
	defer manager.Shutdown(context.Background())
	relay := func(allowPrivate bool) *httptest.Server {
		api := New(bus, manager, nil)
		api.EnableImages(fetch.New(nil, allowPrivate), time.Second)
		return httptest.NewServer(api.Handler())
	}
	server := relay(true)
	defer server.Close()
	get := func(server *httptest.Server, image string) *http.Response {
		t.Helper()
		resp, err := http.Get(server.URL + "/api/image?url=" + url.QueryEscape(image))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		return resp
	}

	resp := get(server, site.URL+"/a.png")
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || string(body) != png {
		t.Fatalf("png: %d %q", resp.StatusCode, body)
	}
	for header, want := range map[string]string{
		"Content-Type":            "image/png",
		"X-Content-Type-Options":  "nosniff",
		"Content-Security-Policy": "default-src 'none'; sandbox",
	} {
		if got := resp.Header.Get(header); got != want {
			t.Errorf("%s: %q, want %q", header, got, want)
		}
	}

	if resp := get(server, site.URL+"/b.svg"); resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Errorf("svg: %d, want 415", resp.StatusCode)
	}
	if resp := get(server, "javascript:alert(1)"); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("javascript: %d, want 400", resp.StatusCode)
	}
	guarded := relay(false)
	defer guarded.Close()
	if resp := get(guarded, site.URL+"/a.png"); resp.StatusCode != http.StatusForbidden {
		t.Errorf("private: %d, want 403", resp.StatusCode)
	}
}
