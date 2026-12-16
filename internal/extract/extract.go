// Package extract turns a web page into a structured document: its main
// content as a list of blocks (headings, paragraphs, lists, tables, code,
// quotes), without menus, footers or ads. The structure is what lets
// passages follow the page's own sections.
//
// Several extractors are available so they can be measured on the same
// corpus (bapsearch eval extract); they all share the same conversion from
// extracted HTML to blocks, so only their content choice differs.
package extract

import (
	"bytes"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	readability "codeberg.org/readeck/go-readability/v2"
	trafilatura "github.com/markusmobius/go-trafilatura"
	"golang.org/x/net/html"
)

// BlockKind is the role of a block.
type BlockKind string

// Block kinds.
const (
	Heading   BlockKind = "heading"
	Paragraph BlockKind = "paragraph"
	List      BlockKind = "list"
	Table     BlockKind = "table"
	Code      BlockKind = "code"
	Quote     BlockKind = "quote"
)

// Block is one unit of content.
type Block struct {
	Kind BlockKind `json:"kind"`
	// Level is the heading level (1–6); 0 for other kinds.
	Level int `json:"level,omitempty"`
	// Text is plain text. Lists have one "- item" line per item (nested
	// items indented), tables one "cell | cell" line per row.
	Text string `json:"text"`
}

// Document is the readable content of a page.
type Document struct {
	URL       string     `json:"url"`
	Title     string     `json:"title"`
	Language  string     `json:"language,omitempty"`
	Published *time.Time `json:"published,omitempty"`
	Image     string     `json:"image,omitempty"`
	Blocks    []Block    `json:"blocks"`
	Extractor string     `json:"extractor"`
}

// Text returns the document as plain text, one block per paragraph.
func (d *Document) Text() string {
	var b strings.Builder
	for i, block := range d.Blocks {
		if i > 0 {
			b.WriteString("\n\n")
		}
		if block.Kind == Heading {
			b.WriteString(strings.Repeat("#", block.Level) + " ")
		}
		b.WriteString(block.Text)
	}
	return b.String()
}

// ErrNoContent means the page has no readable main content (an empty shell
// filled by JavaScript, a consent wall, a challenge page…).
var ErrNoContent = errors.New("no readable content")

// Extractor extracts a page's main content. body must be UTF-8 (package
// fetch converts it).
type Extractor interface {
	Name() string
	Extract(pageURL string, body []byte) (*Document, error)
}

// ByName returns an extractor: "trafilatura", "trafilatura-fallback",
// "trafilatura-recall" or "readability".
func ByName(name string) (Extractor, error) {
	switch name {
	case "trafilatura":
		return trafilaturaExtractor{name: name}, nil
	case "trafilatura-fallback":
		return trafilaturaExtractor{name: name, fallback: true}, nil
	case "trafilatura-recall":
		return trafilaturaExtractor{name: name, focus: trafilatura.FavorRecall}, nil
	case "readability":
		return readabilityExtractor{}, nil
	}
	return nil, fmt.Errorf("unknown extractor %q", name)
}

// Names lists the available extractors.
func Names() []string {
	return []string{"trafilatura", "trafilatura-fallback", "trafilatura-recall", "readability"}
}

type trafilaturaExtractor struct {
	name     string
	fallback bool
	focus    trafilatura.ExtractionFocus
}

func (e trafilaturaExtractor) Name() string { return e.name }

func (e trafilaturaExtractor) Extract(pageURL string, body []byte) (*Document, error) {
	root, err := html.Parse(bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("parsing HTML: %w", err)
	}
	u, _ := url.Parse(pageURL)
	result, err := trafilatura.ExtractDocument(root, trafilatura.Options{
		OriginalURL:    u,
		EnableFallback: e.fallback,
		Focus:          e.focus,
		ExcludeTables:  false,
		// Dates from metadata only: scanning the whole page for one is slow
		// and the date is a hint, not content.
		HtmlDateMode: trafilatura.Disabled,
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrNoContent, err)
	}
	doc := &Document{
		URL:       pageURL,
		Title:     strings.TrimSpace(result.Metadata.Title),
		Language:  result.Metadata.Language,
		Image:     absoluteImage(pageURL, result.Metadata.Image),
		Blocks:    Blocks(result.ContentNode),
		Extractor: e.name,
	}
	if !result.Metadata.Date.IsZero() {
		date := result.Metadata.Date
		doc.Published = &date
	}
	return finish(doc)
}

type readabilityExtractor struct{}

func (readabilityExtractor) Name() string { return "readability" }

func (readabilityExtractor) Extract(pageURL string, body []byte) (*Document, error) {
	root, err := html.Parse(bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("parsing HTML: %w", err)
	}
	u, err := url.Parse(pageURL)
	if err != nil {
		return nil, err
	}
	article, err := readability.FromDocument(root, u)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrNoContent, err)
	}
	doc := &Document{
		URL:       pageURL,
		Title:     strings.TrimSpace(article.Title()),
		Language:  article.Language(),
		Image:     absoluteImage(pageURL, article.ImageURL()),
		Blocks:    Blocks(article.Node),
		Extractor: "readability",
	}
	if published, err := article.PublishedTime(); err == nil && !published.IsZero() {
		doc.Published = &published
	}
	return finish(doc)
}

// finish rejects documents without content of their own: only headings, or
// only the page title echoed back (trafilatura's answer for an empty shell).
func finish(doc *Document) (*Document, error) {
	title := strings.ToLower(strings.Join(strings.Fields(doc.Title), " "))
	for _, block := range doc.Blocks {
		if block.Kind == Heading {
			continue
		}
		if strings.ToLower(strings.Join(strings.Fields(block.Text), " ")) != title {
			return doc, nil
		}
	}
	return nil, ErrNoContent
}

// absoluteImage resolves a page's image (often a relative og:image) against
// the page; anything but http(s) is dropped, since it ends up in an img tag.
func absoluteImage(pageURL, image string) string {
	image = strings.TrimSpace(image)
	if image == "" {
		return ""
	}
	base, err := url.Parse(pageURL)
	if err != nil {
		return ""
	}
	ref, err := url.Parse(image)
	if err != nil {
		return ""
	}
	abs := base.ResolveReference(ref)
	if abs.Scheme != "http" && abs.Scheme != "https" {
		return ""
	}
	return abs.String()
}
