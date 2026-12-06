package api

import (
	"crypto/subtle"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"

	"github.com/lesquoyb/bapsearch/internal/runs"
)

// Auth is who may use the server (docs/refonte.md § 12). bapsearch keeps no
// passwords: sign-in is the proxy's job (Caddy + Authelia), and the backend
// only believes the user header from the proxy's own addresses. MCP clients
// cannot go through a login page; they present a bearer token instead.
type Auth struct {
	// UserHeader names the header the proxy sets to the signed-in user
	// ("Remote-User" for Authelia). Empty: no users, every request is
	// served (a personal server reached over Tailscale or WireGuard).
	UserHeader string
	// Trusted are the proxy's addresses: the only ones the user header is
	// accepted from.
	Trusted []netip.Prefix
	// MCPToken authenticates MCP clients. Empty: MCP answers only clients on
	// this machine.
	MCPToken string
}

// ParsePrefixes reads addresses and CIDR ranges ("172.16.0.0/12",
// "10.0.0.7").
func ParsePrefixes(list []string) ([]netip.Prefix, error) {
	var prefixes []netip.Prefix
	for _, item := range list {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if strings.Contains(item, "/") {
			prefix, err := netip.ParsePrefix(item)
			if err != nil {
				return nil, fmt.Errorf("trusted proxy %q: %w", item, err)
			}
			prefixes = append(prefixes, prefix.Masked())
			continue
		}
		addr, err := netip.ParseAddr(item)
		if err != nil {
			return nil, fmt.Errorf("trusted proxy %q: %w", item, err)
		}
		prefixes = append(prefixes, netip.PrefixFrom(addr.Unmap(), addr.Unmap().BitLen()))
	}
	return prefixes, nil
}

// Wrap guards next. /healthz is always open (health checks), /mcp needs the
// token, everything else the proxy's user when users are on.
func (a Auth) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/healthz":
		case r.URL.Path == "/mcp" || strings.HasPrefix(r.URL.Path, "/mcp/"):
			if !a.mcpAllowed(w, r) {
				return
			}
		case a.UserHeader != "":
			user := strings.TrimSpace(r.Header.Get(a.UserHeader))
			if !a.fromProxy(r) || user == "" {
				// Not the proxy, or the proxy let an anonymous request
				// through: either way, no access.
				writeJSONError(w, http.StatusUnauthorized, "sign in through the proxy")
				return
			}
			r = r.WithContext(runs.WithUser(r.Context(), user))
		}
		next.ServeHTTP(w, r)
	})
}

func (a Auth) mcpAllowed(w http.ResponseWriter, r *http.Request) bool {
	if a.MCPToken == "" {
		if remoteAddr(r).IsLoopback() {
			return true
		}
		writeJSONError(w, http.StatusForbidden, "MCP is only open to this machine: set server.mcp_token to reach it from elsewhere")
		return false
	}
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || subtle.ConstantTimeCompare([]byte(strings.TrimSpace(token)), []byte(a.MCPToken)) != 1 {
		w.Header().Set("WWW-Authenticate", `Bearer realm="bapsearch"`)
		writeJSONError(w, http.StatusUnauthorized, "missing or wrong bearer token")
		return false
	}
	return true
}

func (a Auth) fromProxy(r *http.Request) bool {
	addr := remoteAddr(r)
	for _, prefix := range a.Trusted {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

// remoteAddr is the address of the peer itself: forwarding headers are not
// read, since anyone can write them.
func remoteAddr(r *http.Request) netip.Addr {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}
	}
	return addr.Unmap()
}
