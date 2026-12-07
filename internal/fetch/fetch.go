// Package fetch downloads web pages for reading.
//
// There is no per-page timeout: the caller gives one deadline for the whole
// batch (its context), and every page that is not in by then is reported as
// such. Pages are converted to UTF-8 here, from the HTTP header or the
// document's own declaration, so that extraction never guesses.
package fetch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/net/html/charset"
)

// Kind classifies a failure.
type Kind string

// Failure kinds.
const (
	KindBlocked     Kind = "blocked"     // 401, 403, 429, 503: the site refuses automated reads
	KindHTTP        Kind = "http"        // any other non-2xx status
	KindUnsupported Kind = "unsupported" // not an HTML or text document
	KindTooLarge    Kind = "too_large"   // see MaxBody
	KindDeadline    Kind = "deadline"    // the batch deadline passed or the run was cancelled
	KindNetwork     Kind = "network"     // DNS, TLS, connection
	KindPrivate     Kind = "private"     // the machine itself or a private network: see New
	KindInvalid     Kind = "invalid"     // unusable URL
)

// Error is a classified fetch failure.
type Error struct {
	Kind   Kind
	Status int // HTTP status when relevant
	Err    error
}

func (e *Error) Error() string {
	if e.Status != 0 {
		return fmt.Sprintf("%s (HTTP %d): %v", e.Kind, e.Status, e.Err)
	}
	return fmt.Sprintf("%s: %v", e.Kind, e.Err)
}

func (e *Error) Unwrap() error { return e.Err }

// MaxBody protects memory, not the content budget: it is far above any real
// article (a long Wikipedia page is ~2 MB of HTML) and a page above it fails
// loudly as too_large instead of being truncated.
const MaxBody = 32 << 20

// Page is a fetched document, as UTF-8.
type Page struct {
	URL         string // as requested
	FinalURL    string // after redirects
	Status      int
	ContentType string // media type, without parameters
	Body        []byte // UTF-8
	Duration    time.Duration
}

// IsHTML reports whether the page is an HTML document.
func (p *Page) IsHTML() bool {
	return p.ContentType == "text/html" || p.ContentType == "application/xhtml+xml"
}

// Fetcher holds the shared transport. Use one Session per conversation.
type Fetcher struct {
	transport    http.RoundTripper
	userAgent    string
	allowPrivate bool
	images       *http.Client
}

// UserAgent is a current desktop browser's: sites answer generic clients
// with 403s and stubs (the prototype's "bap-search/0.1" was refused often).
const UserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/142.0.0.0 Safari/537.36"

// New returns a Fetcher. The URLs it is given come from search results, web
// pages and browsers, so unless allowPrivate it refuses the machine itself
// and private networks (the services next to bapsearch: its models, its
// authentication, a cloud's metadata address): on the address dialed with
// the default transport (nil), and on the URL and each redirect in any case.
// allowPrivate is for reading an intranet.
func New(transport http.RoundTripper, allowPrivate bool) *Fetcher {
	if transport == nil {
		transport = guardedTransport(allowPrivate, http.ProxyFromEnvironment)
	}
	f := &Fetcher{transport: transport, userAgent: UserAgent, allowPrivate: allowPrivate}
	f.images = &http.Client{Transport: transport, CheckRedirect: f.checkRedirect}
	return f
}

// Session fetches pages for one conversation: each URL is downloaded once
// (concurrent requests for it share the download) and kept for relaunches
// and follow-ups. Cookies set by a site (consent redirects) are kept too.
type Session struct {
	fetcher *Fetcher
	client  *http.Client
	mu      sync.Mutex
	entries map[string]*entry
}

type entry struct {
	done chan struct{}
	page *Page
	err  error
}

// NewSession starts a session.
func (f *Fetcher) NewSession() *Session {
	jar, _ := cookiejar.New(nil)
	return &Session{
		fetcher: f,
		client:  &http.Client{Transport: f.transport, Jar: jar, CheckRedirect: f.checkRedirect},
		entries: map[string]*entry{},
	}
}

// Fetch returns the page at rawURL. language ("fr", "en"…) shapes the
// Accept-Language header; it may be empty.
func (s *Session) Fetch(ctx context.Context, rawURL, language string) (*Page, error) {
	for {
		s.mu.Lock()
		e, ok := s.entries[rawURL]
		if !ok {
			e = &entry{done: make(chan struct{})}
			s.entries[rawURL] = e
			s.mu.Unlock()
			e.page, e.err = s.download(ctx, rawURL, language)
			if isDeadline(e.err) {
				// Not a property of the page: let the next caller try again.
				s.mu.Lock()
				delete(s.entries, rawURL)
				s.mu.Unlock()
			}
			close(e.done)
			return e.page, e.err
		}
		s.mu.Unlock()
		select {
		case <-e.done:
			if isDeadline(e.err) && ctx.Err() == nil {
				continue // the other caller gave up; we still have time
			}
			return e.page, e.err
		case <-ctx.Done():
			return nil, &Error{Kind: KindDeadline, Err: ctx.Err()}
		}
	}
}

func isDeadline(err error) bool {
	var fetchErr *Error
	return errors.As(err, &fetchErr) && fetchErr.Kind == KindDeadline
}

// parse accepts an http(s) URL that refuseURL lets through.
func (f *Fetcher) parse(rawURL string) (*url.URL, error) {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, &Error{Kind: KindInvalid, Err: fmt.Errorf("unusable URL %q", rawURL)}
	}
	if err := f.refuseURL(u); err != nil {
		return nil, &Error{Kind: KindPrivate, Err: err}
	}
	return u, nil
}

// requestError classifies a failed request.
func requestError(ctx context.Context, err error) *Error {
	switch {
	case errors.Is(err, errPrivate):
		return &Error{Kind: KindPrivate, Err: err}
	case ctx.Err() != nil:
		return &Error{Kind: KindDeadline, Err: ctx.Err()}
	}
	return &Error{Kind: KindNetwork, Err: err}
}

// statusError classifies a status that is not a success, nil otherwise.
func statusError(status int) *Error {
	switch {
	case status == 401 || status == 403 || status == 429 || status == 503:
		return &Error{Kind: KindBlocked, Status: status, Err: errors.New(http.StatusText(status))}
	case status < 200 || status > 299:
		return &Error{Kind: KindHTTP, Status: status, Err: errors.New(http.StatusText(status))}
	}
	return nil
}

func (s *Session) download(ctx context.Context, rawURL, language string) (*Page, error) {
	start := time.Now()
	u, err := s.fetcher.parse(rawURL)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, &Error{Kind: KindInvalid, Err: err}
	}
	req.Header.Set("User-Agent", s.fetcher.userAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	req.Header.Set("Accept-Language", acceptLanguage(language))
	req.Header.Set("Upgrade-Insecure-Requests", "1")

	resp, err := s.client.Do(req)
	if err != nil {
		return nil, requestError(ctx, err)
	}
	defer resp.Body.Close()

	page := &Page{URL: rawURL, FinalURL: resp.Request.URL.String(), Status: resp.StatusCode}
	if err := statusError(resp.StatusCode); err != nil {
		return nil, err
	}
	mediaType, params, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	page.ContentType = strings.ToLower(mediaType)
	if page.ContentType == "" {
		page.ContentType = "text/html" // sniffed below from the content if needed
	}
	if !page.IsHTML() && page.ContentType != "text/plain" {
		return nil, &Error{Kind: KindUnsupported, Status: resp.StatusCode, Err: fmt.Errorf("content type %s", page.ContentType)}
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, MaxBody+1))
	if err != nil {
		if ctx.Err() != nil {
			return nil, &Error{Kind: KindDeadline, Err: ctx.Err()}
		}
		return nil, &Error{Kind: KindNetwork, Err: err}
	}
	if len(raw) > MaxBody {
		return nil, &Error{Kind: KindTooLarge, Status: resp.StatusCode, Err: fmt.Errorf("body over %d MiB", MaxBody>>20)}
	}
	if resp.Header.Get("Content-Type") == "" {
		sniffed, _, _ := mime.ParseMediaType(http.DetectContentType(raw))
		page.ContentType = sniffed
		if !page.IsHTML() && page.ContentType != "text/plain" {
			return nil, &Error{Kind: KindUnsupported, Status: resp.StatusCode, Err: fmt.Errorf("content type %s", page.ContentType)}
		}
	}
	page.Body = toUTF8(raw, params["charset"], page.ContentType)
	page.Duration = time.Since(start)
	return page, nil
}

// toUTF8 decodes with the BOM or HTTP charset when present; otherwise valid
// UTF-8 stays as is, and anything else is decoded with the document's <meta>
// declaration (windows-1252 when there is none, as browsers do). Never a
// statistical guess.
func toUTF8(raw []byte, declared, contentType string) []byte {
	label := contentType
	if declared != "" {
		label += "; charset=" + declared
	}
	encoding, name, certain := charset.DetermineEncoding(raw, label)
	if !certain && utf8.Valid(raw) {
		return raw
	}
	if name == "utf-8" || encoding == nil {
		return bytes.ToValidUTF8(raw, []byte("�"))
	}
	decoded, err := encoding.NewDecoder().Bytes(raw)
	if err != nil {
		return bytes.ToValidUTF8(raw, []byte("�"))
	}
	return decoded
}

func acceptLanguage(language string) string {
	language = strings.ToLower(strings.TrimSpace(language))
	if i := strings.IndexAny(language, "-_"); i > 0 {
		language = language[:i]
	}
	switch language {
	case "", "auto", "all", "en":
		return "en-US,en;q=0.9"
	default:
		return language + "," + language + "-" + strings.ToUpper(language) + ";q=0.9,en;q=0.8"
	}
}
