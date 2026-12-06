package ui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestServesTheBuiltInterface(t *testing.T) {
	h := Handler()
	get := func(path, etag string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if etag != "" {
			req.Header.Set("If-None-Match", etag)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	index := get("/", "")
	if index.Code != http.StatusOK || !strings.Contains(index.Body.String(), "assets/app.js") {
		t.Fatalf("index: %d %q", index.Code, index.Body.String())
	}
	if csp := index.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self'") {
		t.Fatalf("no CSP on the page: %q", csp)
	}
	script := get("/assets/app.js", "")
	if script.Code != http.StatusOK || !strings.HasPrefix(script.Header().Get("Content-Type"), "text/javascript") {
		t.Fatalf("script: %d %s", script.Code, script.Header().Get("Content-Type"))
	}
	if again := get("/assets/app.js", script.Header().Get("ETag")); again.Code != http.StatusNotModified {
		t.Fatalf("revalidation: %d, want 304", again.Code)
	}
	if missing := get("/nope", ""); missing.Code != http.StatusNotFound {
		t.Fatalf("missing file: %d", missing.Code)
	}
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST: %d", rec.Code)
	}
}
