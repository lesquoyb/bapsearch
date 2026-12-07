package fetch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

// Image is a picture being relayed. Close it.
type Image struct {
	ContentType string // sniffed from the content
	Length      int64  // -1 when unknown
	io.Reader
	close func() error
}

// Close ends the download.
func (im *Image) Close() error { return im.close() }

// errWait marks a picture whose first bytes did not come in time.
var errWait = errors.New("no answer in time")

// OpenImage starts downloading the picture at rawURL for a browser that
// shows it. Its type is sniffed from the content, not taken from the
// headers, and only raster formats are accepted: an SVG carries scripts.
// wait bounds the wait for the answer and its first bytes (0: none); the
// rest streams for as long as ctx lasts, with no size limit, as a picture
// the browser loaded itself.
func (f *Fetcher) OpenImage(ctx context.Context, rawURL string, wait time.Duration) (*Image, error) {
	u, err := f.parse(rawURL)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancelCause(ctx)
	var timer *time.Timer
	if wait > 0 {
		timer = time.AfterFunc(wait, func() { cancel(errWait) })
	}
	fail := func(err *Error) (*Image, error) {
		if timer != nil {
			timer.Stop()
		}
		cancel(nil)
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return fail(&Error{Kind: KindInvalid, Err: err})
	}
	req.Header.Set("User-Agent", f.userAgent)
	req.Header.Set("Accept", "image/avif,image/webp,image/png,image/*;q=0.8")

	resp, err := f.images.Do(req)
	if err != nil {
		return fail(imageError(ctx, requestError(ctx, err)))
	}
	if err := statusError(resp.StatusCode); err != nil {
		resp.Body.Close()
		return fail(err)
	}
	// Read until the type is known (12 bytes at least, so a prefix does not
	// pass for another format), at most the 512 sniffing looks at.
	head := make([]byte, 512)
	n, contentType := 0, ""
	for n < len(head) && (n < 12 || contentType == "") {
		read, err := resp.Body.Read(head[n:])
		n += read
		contentType = imageType(head[:n])
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			resp.Body.Close()
			return fail(imageError(ctx, requestError(ctx, err)))
		}
	}
	if timer != nil && !timer.Stop() {
		resp.Body.Close()
		return fail(&Error{Kind: KindDeadline, Err: errWait})
	}
	head = head[:n]
	if contentType == "" {
		resp.Body.Close()
		return fail(&Error{Kind: KindUnsupported, Status: resp.StatusCode,
			Err: fmt.Errorf("not a picture (declared %q)", resp.Header.Get("Content-Type"))})
	}
	return &Image{
		ContentType: contentType,
		Length:      resp.ContentLength,
		Reader:      io.MultiReader(bytes.NewReader(head), resp.Body),
		close: func() error {
			err := resp.Body.Close()
			cancel(nil)
			return err
		},
	}, nil
}

// imageError tells a wait that ran out from the browser leaving.
func imageError(ctx context.Context, err *Error) *Error {
	if err.Kind == KindDeadline && errors.Is(context.Cause(ctx), errWait) {
		err.Err = errWait
	}
	return err
}

// imageType is the media type of a raster picture from its first bytes,
// empty for anything else.
func imageType(head []byte) string {
	if len(head) >= 12 && string(head[4:8]) == "ftyp" {
		// AVIF, which http.DetectContentType does not know.
		if brand := string(head[8:12]); brand == "avif" || brand == "avis" {
			return "image/avif"
		}
	}
	switch t := http.DetectContentType(head); t {
	case "image/png", "image/jpeg", "image/gif", "image/webp", "image/bmp", "image/x-icon":
		return t
	}
	return ""
}
