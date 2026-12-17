package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"testing"

	"github.com/lesquoyb/bapsearch/internal/runs"
	"github.com/lesquoyb/bapsearch/internal/store"
	mcpauth "github.com/modelcontextprotocol/go-sdk/auth"
)

func TestAuth(t *testing.T) {
	proxies, err := ParsePrefixes([]string{"172.16.0.0/12", "10.0.0.7"})
	if err != nil {
		t.Fatal(err)
	}
	var seenUser string
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenUser = runs.User(r.Context())
		if info := mcpauth.TokenInfoFromContext(r.Context()); info != nil {
			seenUser, _ = info.Extra["account"].(string)
		}
		w.WriteHeader(http.StatusTeapot)
	})
	withUsers := Auth{
		UserHeader: "Remote-User", Trusted: proxies, MCPToken: "s3cret",
		MCPAccounts: func(_ context.Context, token string) (string, string, error) {
			if token == "personal" {
				return "bob", "credential", nil
			}
			return "", "", store.ErrNotFound
		},
	}.Wrap(next)
	legacy := Auth{MCPToken: "s3cret"}.Wrap(next)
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
		{"mcp with personal token", withUsers, "/mcp", "203.0.113.9:1", map[string]string{"Authorization": "Bearer personal", "Remote-User": "alice"}, http.StatusTeapot, "bob"},
		{"shared token refused with accounts", withUsers, "/mcp", "203.0.113.9:1", map[string]string{"Authorization": "Bearer s3cret"}, http.StatusUnauthorized, ""},
		{"shared token works without accounts", legacy, "/mcp", "203.0.113.9:1", map[string]string{"Authorization": "Bearer s3cret"}, http.StatusTeapot, ""},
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

func TestParseTrustedProxies(t *testing.T) {
	prefixes, names, err := ParseTrustedProxies([]string{"10.0.0.7", "172.16.0.0/12", " dns:swag_1 "})
	if err != nil {
		t.Fatal(err)
	}
	wantPrefixes := []netip.Prefix{netip.MustParsePrefix("10.0.0.7/32"), netip.MustParsePrefix("172.16.0.0/12")}
	if !slices.Equal(prefixes, wantPrefixes) || !slices.Equal(names, []string{"swag_1"}) {
		t.Fatalf("got prefixes %v and names %v", prefixes, names)
	}
	for _, invalid := range []string{"swag", "dns:", "dns:swag:443", "dns:swag..local", "dns:https://swag"} {
		if _, _, err := ParseTrustedProxies([]string{invalid}); err == nil {
			t.Errorf("accepted invalid trusted proxy %q", invalid)
		}
	}
}

func TestAuthWithTrustedDNSName(t *testing.T) {
	oldIP := netip.MustParseAddr("172.20.0.5")
	newIP := netip.MustParseAddr("172.20.0.8")
	ipv6 := netip.MustParseAddr("fd00::8")
	var ips []netip.Addr
	var lookupErr error
	var requestedFamily, requestedName string
	auth := Auth{
		UserHeader:   "Remote-User",
		TrustedNames: []string{"swag"},
		lookupIP: func(_ context.Context, family, name string) ([]netip.Addr, error) {
			requestedFamily, requestedName = family, name
			return ips, lookupErr
		},
	}.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user := runs.User(r.Context()); user != "alice" {
			t.Errorf("got user %q, want alice", user)
		}
		w.WriteHeader(http.StatusNoContent)
	}))

	cases := []struct {
		name       string
		remote     string
		ips        []netip.Addr
		lookupErr  error
		user       string
		wantFamily string
		wantStatus int
	}{
		{"original address", "172.20.0.5:1234", []netip.Addr{oldIP}, nil, "alice", "ip4", http.StatusNoContent},
		{"new address", "172.20.0.8:1234", []netip.Addr{newIP}, nil, "alice", "ip4", http.StatusNoContent},
		{"old address with forwarded header", "172.20.0.5:1234", []netip.Addr{newIP}, nil, "alice", "ip4", http.StatusUnauthorized},
		{"ambiguous alias", "172.20.0.8:1234", []netip.Addr{newIP, oldIP}, nil, "alice", "ip4", http.StatusUnauthorized},
		{"DNS error", "172.20.0.8:1234", nil, errors.New("name unavailable"), "alice", "ip4", http.StatusUnauthorized},
		{"missing user", "172.20.0.8:1234", []netip.Addr{newIP}, nil, "", "", http.StatusUnauthorized},
		{"IPv6", "[fd00::8]:1234", []netip.Addr{ipv6}, nil, "alice", "ip6", http.StatusNoContent},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ips, lookupErr = c.ips, c.lookupErr
			requestedFamily, requestedName = "", ""
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.RemoteAddr = c.remote
			req.Header.Set("Remote-User", c.user)
			req.Header.Set("X-Forwarded-For", newIP.String())
			rec := httptest.NewRecorder()
			auth.ServeHTTP(rec, req)
			if rec.Code != c.wantStatus {
				t.Errorf("got status %d, want %d", rec.Code, c.wantStatus)
			}
			if requestedFamily != c.wantFamily || (c.wantFamily != "" && requestedName != "swag") {
				t.Errorf("got DNS lookup for %q over %q, want family %q", requestedName, requestedFamily, c.wantFamily)
			}
		})
	}
}
