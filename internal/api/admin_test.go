package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
)

func TestGenerationAdminAuthorization(t *testing.T) {
	server := New(nil, nil, nil)
	var writes int
	server.EnableGenerationAdmin(GenerationAdmin{
		Users:   []string{" alice "},
		Current: func() GenerationSettings { return GenerationSettings{} },
		Update: func(context.Context, GenerationSettings) error {
			writes++
			return nil
		},
	})
	auth := Auth{UserHeader: "Remote-User", Trusted: []netip.Prefix{netip.MustParsePrefix("192.0.2.1/32")}}
	cases := []struct {
		name        string
		method      string
		user        string
		remote      string
		fetchSite   string
		contentType string
		body        string
		status      int
		writes      int
	}{
		{"ordinary user cannot read", "GET", "bob", "192.0.2.1:1234", "", "", "", 403, 0},
		{"ordinary user cannot write", "PUT", "bob", "192.0.2.1:1234", "same-origin", "application/json", "{}", 403, 0},
		{"header requires trusted proxy", "GET", "alice", "192.0.2.2:1234", "", "", "", 401, 0},
		{"admin can read", "GET", "alice", "192.0.2.1:1234", "same-origin", "", "", 200, 0},
		{"cross-site write refused", "PUT", "alice", "192.0.2.1:1234", "cross-site", "application/json", "{}", 403, 0},
		{"non-JSON write refused", "PUT", "alice", "192.0.2.1:1234", "same-origin", "text/plain", "{}", 415, 0},
		{"malformed write refused", "PUT", "alice", "192.0.2.1:1234", "same-origin", "application/json", "{} {}", 400, 0},
		{"admin can write", "PUT", "alice", "192.0.2.1:1234", "same-origin", "application/json", "{}", 200, 1},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			writes = 0
			r := httptest.NewRequest(test.method, "/api/admin/generation", strings.NewReader(test.body))
			r.RemoteAddr = test.remote
			r.Header.Set("Remote-User", test.user)
			r.Header.Set("Content-Type", test.contentType)
			r.Header.Set("Sec-Fetch-Site", test.fetchSite)
			w := httptest.NewRecorder()
			auth.Wrap(server.Handler()).ServeHTTP(w, r)
			if w.Code != test.status || writes != test.writes {
				t.Fatalf("got status %d and %d writes, want %d and %d", w.Code, writes, test.status, test.writes)
			}
		})
	}

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/api/admin/generation", nil)
	r.Header.Set("Remote-User", "alice")
	Auth{}.Wrap(server.Handler()).ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("authentication disabled: got %d, want forbidden", w.Code)
	}
}
