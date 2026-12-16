package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/lesquoyb/bapsearch/internal/runs"
)

func TestAuth(t *testing.T) {
	proxies, err := ParsePrefixes([]string{"172.16.0.0/12", "10.0.0.7"})
	if err != nil {
		t.Fatal(err)
	}
	var seenUser string
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenUser = runs.User(r.Context())
		w.WriteHeader(http.StatusTeapot)
	})
	withUsers := Auth{UserHeader: "Remote-User", Trusted: proxies, MCPToken: "s3cret"}.Wrap(next)
	noUsers := Auth{}.Wrap(next)

	cases := []struct {
		name    string
		handler http.Handler
		path    string
		remote  string
		headers map[string]string
		code    int
		user    string
	}{
		{"health is open", withUsers, "/healthz", "203.0.113.9:1", nil, http.StatusTeapot, ""},
		{"user from the proxy", withUsers, "/api/runs", "172.18.0.3:5000", map[string]string{"Remote-User": "alice"}, http.StatusTeapot, "alice"},
		{"single trusted address", withUsers, "/", "10.0.0.7:5000", map[string]string{"Remote-User": "bob"}, http.StatusTeapot, "bob"},
		{"header from elsewhere", withUsers, "/api/runs", "203.0.113.9:1", map[string]string{"Remote-User": "alice"}, http.StatusUnauthorized, ""},
		{"proxy without a user", withUsers, "/", "172.18.0.3:5000", nil, http.StatusUnauthorized, ""},
		{"forwarded-for is not believed", withUsers, "/", "203.0.113.9:1", map[string]string{"Remote-User": "alice", "X-Forwarded-For": "172.18.0.3"}, http.StatusUnauthorized, ""},
		{"mcp with the token", withUsers, "/mcp", "203.0.113.9:1", map[string]string{"Authorization": "Bearer s3cret"}, http.StatusTeapot, ""},
		{"mcp with a wrong token", withUsers, "/mcp", "172.18.0.3:5000", map[string]string{"Authorization": "Bearer nope", "Remote-User": "alice"}, http.StatusUnauthorized, ""},
		{"mcp without a token", withUsers, "/mcp", "127.0.0.1:1", nil, http.StatusUnauthorized, ""},
		{"no users: open", noUsers, "/api/runs", "203.0.113.9:1", nil, http.StatusTeapot, ""},
		{"no users: header ignored", noUsers, "/api/runs", "203.0.113.9:1", map[string]string{"Remote-User": "mallory"}, http.StatusTeapot, ""},
		{"no token: local mcp", noUsers, "/mcp", "127.0.0.1:1", nil, http.StatusTeapot, ""},
		{"no token: local mcp over IPv6", noUsers, "/mcp", "[::1]:1", nil, http.StatusTeapot, ""},
		{"no token: remote mcp refused", noUsers, "/mcp", "192.168.1.20:1", nil, http.StatusForbidden, ""},
	}
	for _, c := range cases {
		seenUser = ""
		req := httptest.NewRequest(http.MethodGet, c.path, nil)
		req.RemoteAddr = c.remote
		for k, v := range c.headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		c.handler.ServeHTTP(rec, req)
		if rec.Code != c.code || seenUser != c.user {
			t.Errorf("%s: %d user %q, want %d user %q", c.name, rec.Code, seenUser, c.code, c.user)
		}
	}
	if _, err := ParsePrefixes([]string{"not-an-ip"}); err == nil {
		t.Fatal("a bad address must be refused")
	}
}
