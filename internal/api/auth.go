package api

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/lesquoyb/bapsearch/internal/runs"
	"github.com/lesquoyb/bapsearch/internal/store"
	mcpauth "github.com/modelcontextprotocol/go-sdk/auth"
)

// Auth is who may use the server. bapsearch keeps no passwords: sign-in is
// the proxy's job, and the backend only accepts the user header from the
// proxy's own addresses. MCP clients present a bearer token instead.
type Auth struct {
	// UserHeader names the header the proxy sets to the signed-in user
	// ("Remote-User" for Authelia). Empty: no users, every request is
	// served (a personal server reached over Tailscale or WireGuard).
	UserHeader string
	// Trusted are the proxy's addresses: the only ones the user header is
	// accepted from.
	Trusted []netip.Prefix
	// TrustedNames are proxy names resolved at request time (for example a
	// named Docker container). DNS must be controlled by the operator.
	TrustedNames []string
	lookupIP     func(context.Context, string, string) ([]netip.Addr, error)
	// MCPToken authenticates MCP clients on instances without user accounts.
	MCPToken string
	// MCPAccounts resolves personal tokens for instances with user accounts.
	MCPAccounts func(context.Context, string) (user, credentialID string, err error)
}

var proxyDNSLabel = regexp.MustCompile(`^[a-zA-Z0-9_](?:[a-zA-Z0-9_-]{0,61}[a-zA-Z0-9_])?$`)

// ParseTrustedProxies reads IPs, CIDRs, and explicit dns:hostname entries.
// The prefix keeps a mistyped IP from being interpreted as a DNS name.
func ParseTrustedProxies(entries []string) ([]netip.Prefix, []string, error) {
	var addresses, names []string
	for _, entry := range entries {
		name, named := strings.CutPrefix(strings.TrimSpace(entry), "dns:")
		if !named {
			addresses = append(addresses, entry)
			continue
		}
		hostname := strings.TrimSuffix(name, ".")
		if len(hostname) > 253 || slices.ContainsFunc(strings.Split(hostname, "."), func(label string) bool {
			return !proxyDNSLabel.MatchString(label)
		}) {
			return nil, nil, fmt.Errorf("invalid trusted proxy DNS name %q", name)
		}
		names = append(names, name)
	}
	prefixes, err := ParsePrefixes(addresses)
	return prefixes, names, err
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
	personalMCP := mcpauth.RequireBearerToken(a.verifyMCPAccount, nil)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Del("WWW-Authenticate")
		next.ServeHTTP(w, r)
	}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/healthz":
		case r.URL.Path == "/mcp":
			if a.UserHeader != "" {
				w.Header().Set("WWW-Authenticate", `Bearer realm="bapsearch"`)
				personalMCP.ServeHTTP(w, r)
				return
			}
			if !a.mcpAllowed(w, r) {
				return
			}
		case a.UserHeader != "":
			user := strings.TrimSpace(r.Header.Get(a.UserHeader))
			if user == "" || !a.fromProxy(r) {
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

func (a Auth) verifyMCPAccount(ctx context.Context, token string, _ *http.Request) (*mcpauth.TokenInfo, error) {
	if a.MCPAccounts == nil {
		return nil, mcpauth.ErrInvalidToken
	}
	user, credentialID, err := a.MCPAccounts(ctx, token)
	if errors.Is(err, store.ErrNotFound) || (err == nil && (user == "" || credentialID == "")) {
		return nil, mcpauth.ErrInvalidToken
	}
	if err != nil {
		slog.Error("mcp_token_lookup_failed", "error", err)
		return nil, errors.New("could not verify MCP credentials")
	}
	return &mcpauth.TokenInfo{
		// The SDK requires an expiry value. Personal credentials are checked
		// against storage on every request and remain valid until revoked.
		Expiration: time.Date(9999, time.December, 31, 0, 0, 0, 0, time.UTC),
		UserID:     credentialID,
		Extra:      map[string]any{"account": user},
	}, nil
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
	if !addr.IsValid() || len(a.TrustedNames) == 0 {
		return false
	}
	family := "ip6"
	if addr.Is4() {
		family = "ip4"
	}
	lookup := a.lookupIP
	if lookup == nil {
		lookup = net.DefaultResolver.LookupNetIP
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Second)
	defer cancel()
	for _, name := range a.TrustedNames {
		ips, err := lookup(ctx, family, name)
		// A shared alias can resolve to several containers. Accept a name
		// only when it uniquely identifies the actual peer in this family.
		if err == nil && len(ips) > 0 && !slices.ContainsFunc(ips, func(ip netip.Addr) bool {
			return ip.Unmap() != addr
		}) {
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
