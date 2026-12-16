package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/lesquoyb/bapsearch/internal/fetch"
)

// ImageOpener downloads a picture to relay (fetch.Fetcher).
type ImageOpener interface {
	OpenImage(ctx context.Context, rawURL string, wait time.Duration) (*fetch.Image, error)
}

// EnableImages registers GET /api/image?url=: the pictures of the results
// go through bapsearch, so the browser contacts no other site (the sites do
// not see the user's address, and the interface's policy only allows
// pictures from itself). wait bounds the wait for each picture's first
// bytes, as read.deadline does for a page.
func (s *Server) EnableImages(images ImageOpener, wait time.Duration) {
	s.mux.HandleFunc("GET /api/image", func(w http.ResponseWriter, r *http.Request) {
		image, err := images.OpenImage(r.Context(), r.URL.Query().Get("url"), wait)
		if err != nil {
			status := http.StatusBadGateway
			var fetchErr *fetch.Error
			if errors.As(err, &fetchErr) {
				switch fetchErr.Kind {
				case fetch.KindInvalid:
					status = http.StatusBadRequest
				case fetch.KindPrivate:
					status = http.StatusForbidden
				case fetch.KindUnsupported:
					status = http.StatusUnsupportedMediaType
				case fetch.KindDeadline:
					status = http.StatusGatewayTimeout
				}
			}
			writeJSONError(w, status, err.Error())
			return
		}
		defer image.Close()
		header := w.Header()
		header.Set("Content-Type", image.ContentType)
		if image.Length >= 0 {
			header.Set("Content-Length", strconv.FormatInt(image.Length, 10))
		}
		// The type was sniffed and only raster formats pass; the browser
		// must not guess another, nor run anything if opened directly.
		header.Set("X-Content-Type-Options", "nosniff")
		header.Set("Content-Security-Policy", "default-src 'none'; sandbox")
		header.Set("Cache-Control", "private, max-age=86400")
		header.Set("Referrer-Policy", "no-referrer")
		io.Copy(w, image)
	})
}
