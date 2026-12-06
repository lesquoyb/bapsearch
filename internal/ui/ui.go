// Package ui serves the web interface: a Svelte 5 application built by
// `make ui` (web/ → internal/ui/dist) and embedded in the binary, so running
// bapsearch needs no Node. The interface talks to the same JSON API and
// event streams as any other client.
package ui

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"time"
)

//go:embed all:dist
var dist embed.FS

type file struct {
	body        []byte
	etag        string
	contentType string
}

// Handler serves the built interface. File names carry no content hash, so
// every file is revalidated (Cache-Control: no-cache) against its ETag: a
// reload after an upgrade never runs a stale script, and an unchanged file
// costs a 304.
func Handler() http.Handler {
	files := map[string]file{}
	fs.WalkDir(dist, "dist", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		body, err := dist.ReadFile(name)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(body)
		files[strings.TrimPrefix(name, "dist")] = file{
			body:        body,
			etag:        `"` + hex.EncodeToString(sum[:8]) + `"`,
			contentType: contentType(name),
		}
		return nil
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		name := r.URL.Path
		if name == "/" {
			name = "/index.html"
		}
		f, ok := files[name]
		if !ok {
			if _, built := files["/index.html"]; !built && name == "/index.html" {
				http.Error(w, "the web interface is not built: run make ui", http.StatusNotFound)
				return
			}
			http.NotFound(w, r)
			return
		}
		header := w.Header()
		header.Set("ETag", f.etag)
		header.Set("Cache-Control", "no-cache")
		header.Set("Content-Type", f.contentType)
		header.Set("X-Content-Type-Options", "nosniff")
		if name == "/index.html" {
			// Answers are rendered as HTML built by the interface itself
			// from escaped text; the policy is a second line of defence.
			header.Set("Content-Security-Policy", "default-src 'self'; img-src https: http: data:; style-src 'self'; script-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
			header.Set("Referrer-Policy", "no-referrer")
		}
		http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(f.body))
	})
}

func contentType(name string) string {
	switch path.Ext(name) {
	case ".html":
		return "text/html; charset=utf-8"
	case ".js":
		return "text/javascript; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".svg":
		return "image/svg+xml"
	case ".json":
		return "application/json"
	}
	return "application/octet-stream"
}
