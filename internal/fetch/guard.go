package fetch

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"syscall"
	"time"
)

// errPrivate marks a refused address: see New.
var errPrivate = errors.New("loopback or private-network address")

// reserved are the ranges netip has no predicate for: none is the public
// internet.
var reserved = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),     // "this network"
	netip.MustParsePrefix("100.64.0.0/10"), // carrier-grade NAT
	netip.MustParsePrefix("192.0.0.0/24"),  // IETF protocol assignments
	netip.MustParsePrefix("198.18.0.0/15"), // benchmarking
	netip.MustParsePrefix("240.0.0.0/4"),   // reserved, broadcast
	netip.MustParsePrefix("fec0::/10"),     // deprecated site-local
}

// private reports whether ip is the machine itself, a private network, a
// link-local address (cloud metadata services live there) or anything else
// that is not the public internet.
func private(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsInterfaceLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return true
	}
	for _, p := range reserved {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// refuseDial is the dialer's last word: it sees the address actually
// connected to, after DNS, so a public name resolving to a private address
// (or rebinding to one) is refused too.
func refuseDial(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || private(ip) {
		return fmt.Errorf("%w: %s", errPrivate, host)
	}
	return nil
}

// refuseURL refuses, before any request, a URL naming a private address or
// the machine itself. Through a proxy the dialer only sees the proxy, so
// this is what still applies there (names are then the proxy's to resolve).
func (f *Fetcher) refuseURL(u *url.URL) error {
	if f.allowPrivate {
		return nil
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return fmt.Errorf("%w: %s", errPrivate, host)
	}
	if ip, err := netip.ParseAddr(host); err == nil && private(ip) {
		return fmt.Errorf("%w: %s", errPrivate, host)
	}
	return nil
}

// checkRedirect applies refuseURL to every redirect, with the standard
// client's limit of 10.
func (f *Fetcher) checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	return f.refuseURL(req.URL)
}

// guardedTransport is the default transport, its dials refused on private
// addresses unless allowed. The proxy from the environment is dialed
// whatever its address: choosing it is the operator's decision.
func guardedTransport(allowPrivate bool, proxyFor func(*http.Request) (*url.URL, error)) *http.Transport {
	dialer := &net.Dialer{KeepAlive: 30 * time.Second}
	transport := &http.Transport{
		Proxy:                 proxyFor,
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       90 * time.Second,
		ExpectContinueTimeout: time.Second,
	}
	if allowPrivate {
		return transport
	}
	guarded := &net.Dialer{KeepAlive: 30 * time.Second, Control: refuseDial}
	var proxies sync.Map // "host:port" of the proxies in use
	transport.Proxy = func(req *http.Request) (*url.URL, error) {
		proxy, err := proxyFor(req)
		if proxy != nil {
			proxies.Store(proxyAddr(proxy), true)
		}
		return proxy, err
	}
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if _, ok := proxies.Load(address); ok {
			return dialer.DialContext(ctx, network, address)
		}
		return guarded.DialContext(ctx, network, address)
	}
	return transport
}

// proxyAddr is the address the transport dials for proxy (it adds the
// scheme's default port the same way).
func proxyAddr(proxy *url.URL) string {
	port := proxy.Port()
	if port == "" {
		switch proxy.Scheme {
		case "https":
			port = "443"
		case "socks5", "socks5h":
			port = "1080"
		default:
			port = "80"
		}
	}
	return net.JoinHostPort(proxy.Hostname(), port)
}
