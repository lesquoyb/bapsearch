package fetch

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
)

func TestPrivateAddresses(t *testing.T) {
	for addr, want := range map[string]bool{
		"127.0.0.1":       true,
		"10.1.2.3":        true,
		"172.20.0.5":      true,
		"192.168.1.1":     true,
		"169.254.169.254": true, // cloud metadata
		"100.100.1.1":     true, // carrier-grade NAT
		"0.0.0.0":         true,
		"::1":             true,
		"fd00::1":         true,
		"fe80::1":         true,
		"::ffff:10.0.0.1": true, // IPv4-mapped
		"8.8.8.8":         false,
		"93.184.215.14":   false,
		"2606:4700::1":    false,
	} {
		if got := private(netip.MustParseAddr(addr)); got != want {
			t.Errorf("private(%s) = %v, want %v", addr, got, want)
		}
	}
}

func TestRefusesPrivateURLs(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "<p>secret</p>")
	}))
	defer server.Close()
	for _, raw := range []string{server.URL, "http://localhost:1/", "http://[::1]/", "http://169.254.169.254/latest/meta-data/"} {
		_, err := New(nil, false).NewSession().Fetch(context.Background(), raw, "")
		if e := fetchErr(t, err); e.Kind != KindPrivate {
			t.Errorf("%s: kind %s, want private", raw, e.Kind)
		}
		if _, err := New(nil, false).OpenImage(context.Background(), raw, 0); fetchErr(t, err).Kind != KindPrivate {
			t.Errorf("image %s: want private, got %v", raw, err)
		}
	}
	if _, err := New(nil, true).NewSession().Fetch(context.Background(), server.URL, ""); err != nil {
		t.Fatalf("allowed: %v", err)
	}
}

// A public name may resolve to a private address: the dialer checks the
// address it connects to.
func TestDialRefusesPrivateAddress(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer server.Close()
	addr := server.Listener.Addr().String()
	_, err := guardedTransport(false, http.ProxyFromEnvironment).DialContext(context.Background(), "tcp", addr)
	if !errors.Is(err, errPrivate) {
		t.Fatalf("dial %s: want errPrivate, got %v", addr, err)
	}
	conn, err := guardedTransport(true, http.ProxyFromEnvironment).DialContext(context.Background(), "tcp", addr)
	if err != nil {
		t.Fatalf("allowed dial: %v", err)
	}
	conn.Close()
}

type redirectToPrivate struct{}

func (redirectToPrivate) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Host != "public.example" {
		return nil, errors.New("the redirect was followed")
	}
	header := http.Header{"Location": {"http://127.0.0.1:9/secret"}}
	return &http.Response{StatusCode: http.StatusFound, Header: header, Body: http.NoBody, Request: req}, nil
}

func TestRefusesRedirectToPrivate(t *testing.T) {
	f := New(redirectToPrivate{}, false)
	_, err := f.NewSession().Fetch(context.Background(), "http://public.example/", "")
	if e := fetchErr(t, err); e.Kind != KindPrivate {
		t.Fatalf("kind %s (%v), want private", e.Kind, e.Err)
	}
	if _, err := f.OpenImage(context.Background(), "http://public.example/a.png", 0); fetchErr(t, err).Kind != KindPrivate {
		t.Fatalf("image: want private, got %v", err)
	}
}

// The proxy chosen by the operator is dialed whatever its address; the
// target's name is the proxy's to resolve.
func TestProxyOnPrivateAddress(t *testing.T) {
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "<p>via the proxy: "+r.URL.Host+"</p>")
	}))
	defer proxy.Close()
	proxyURL, _ := url.Parse(proxy.URL)
	transport := guardedTransport(false, func(*http.Request) (*url.URL, error) { return proxyURL, nil })
	page, err := New(transport, false).NewSession().Fetch(context.Background(), "http://public.example/", "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(page.Body), "public.example") {
		t.Fatalf("body %q", page.Body)
	}
}
