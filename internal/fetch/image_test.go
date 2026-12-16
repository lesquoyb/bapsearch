package fetch

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

var pngHead = []byte("\x89PNG\x0D\x0A\x1A\x0A\x00\x00\x00\x0DIHDR")

func TestOpenImageSniffsTheContent(t *testing.T) {
	body := append(append([]byte{}, pngHead...), bytes.Repeat([]byte{7}, 4096)...)
	avif := []byte("\x00\x00\x00\x1cftypavif\x00\x00\x00\x00avifmif1")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/png": // a wrong declared type: the content decides
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
			w.Write(body)
		case "/avif":
			w.Write(avif)
		case "/svg":
			w.Header().Set("Content-Type", "image/svg+xml")
			io.WriteString(w, `<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)
		case "/gone":
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	f := New(nil, true)

	im, err := f.OpenImage(context.Background(), server.URL+"/png", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(im)
	im.Close()
	if err != nil || !bytes.Equal(got, body) || im.ContentType != "image/png" || im.Length != int64(len(body)) {
		t.Fatalf("png: type %q, length %d, %d bytes (want %d), err %v", im.ContentType, im.Length, len(got), len(body), err)
	}

	im, err = f.OpenImage(context.Background(), server.URL+"/avif", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	im.Close()
	if im.ContentType != "image/avif" {
		t.Fatalf("avif sniffed as %q", im.ContentType)
	}

	if _, err := f.OpenImage(context.Background(), server.URL+"/svg", time.Second); fetchErr(t, err).Kind != KindUnsupported {
		t.Fatalf("svg: want unsupported, got %v", err)
	}
	if _, err := f.OpenImage(context.Background(), server.URL+"/gone", time.Second); fetchErr(t, err).Kind != KindHTTP {
		t.Fatalf("404: want http, got %v", err)
	}
	if _, err := f.OpenImage(context.Background(), "ftp://example.org/a.png", time.Second); fetchErr(t, err).Kind != KindInvalid {
		t.Fatalf("ftp: want invalid, got %v", err)
	}
}

// The wait bounds the answer and its first bytes only: the rest streams.
func TestOpenImageWait(t *testing.T) {
	release, done := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			select {
			case <-done:
			case <-r.Context().Done():
			}
			return
		}
		w.Write(pngHead)
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		w.Write([]byte("rest"))
	}))
	defer server.Close()
	defer close(done)
	f := New(nil, true)

	_, err := f.OpenImage(context.Background(), server.URL+"/slow", 50*time.Millisecond)
	if e := fetchErr(t, err); e.Kind != KindDeadline || !errors.Is(err, errWait) {
		t.Fatalf("slow: kind %s, err %v; want deadline, no answer in time", e.Kind, e.Err)
	}

	im, err := f.OpenImage(context.Background(), server.URL+"/trickle", 50*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	defer im.Close()
	time.Sleep(100 * time.Millisecond) // past the wait: the body still comes
	close(release)
	got, err := io.ReadAll(im)
	if err != nil || !bytes.HasSuffix(got, []byte("rest")) {
		t.Fatalf("trickle: %q, %v", got, err)
	}
}
