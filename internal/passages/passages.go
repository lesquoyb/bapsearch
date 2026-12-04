// Package passages cuts an extracted document into passages: the units that
// are scored and handed to the answer model.
//
// Passages follow the document's own structure: a passage never spans two
// sections, and blocks (paragraphs, lists, tables) are kept whole when they
// fit. The only size is the budget the caller derives from the real model
// limits (llm.Scorer.PassageBudget); every passage fits it, checked with
// the model's own tokenizer, and no text is ever dropped: a block too large
// for the budget is split (sentences, then lines, then words), never cut.
package passages

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"sync"

	"github.com/lesquoyb/bapsearch/internal/extract"
	"github.com/lesquoyb/bapsearch/internal/llm"
)

// Passage is a scored unit of a document.
type Passage struct {
	URL   string `json:"url"`
	Index int    `json:"index"` // position in the document
	Title string `json:"title"` // document title
	// Section is the heading path, outermost first.
	Section []string `json:"section,omitempty"`
	Body    string   `json:"body"`
	// Tokens is the size of Text() for the counter used to split.
	Tokens int  `json:"tokens"`
	Exact  bool `json:"exact"` // Tokens comes from the model's tokenizer
}

// Text is what is scored and quoted: a context line (title and section),
// then the body. The context makes a lone paragraph ("It opened in 1889.")
// meaningful.
func (p Passage) Text() string {
	return header(p.Title, p.Section) + p.Body
}

func header(title string, section []string) string {
	parts := make([]string, 0, len(section)+1)
	if title = strings.TrimSpace(title); title != "" {
		parts = append(parts, title)
	}
	for _, heading := range section {
		if heading != title {
			parts = append(parts, heading)
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, " > ") + "\n"
}

// Counter sizes text with a model's tokenizer (llm.Scorer satisfies it).
type Counter interface {
	CountTokens(ctx context.Context, text string) (llm.TokenCount, error)
}

// Split cuts doc into passages of at most budget tokens each.
func Split(ctx context.Context, doc *extract.Document, budget int, counter Counter) ([]Passage, error) {
	if budget <= 0 {
		return nil, fmt.Errorf("passage budget must be positive, got %d", budget)
	}
	s := &splitter{ctx: ctx, budget: budget, counter: newCachedCounter(counter)}
	var out []Passage
	for _, section := range sections(doc) {
		passages, err := s.section(doc, section)
		if err != nil {
			return nil, err
		}
		for _, p := range passages {
			p.Index = len(out)
			out = append(out, p)
		}
	}
	return out, nil
}

// section is a run of non-heading blocks under one heading path.
type section struct {
	path   []string
	blocks []extract.Block
}

func sections(doc *extract.Document) []section {
	var out []section
	var path []string // headings, indexed by level-1 (sparse levels collapse)
	var levels []int
	current := section{}
	flush := func() {
		if len(current.blocks) > 0 {
			out = append(out, current)
		}
		current = section{path: append([]string(nil), path...)}
	}
	for _, block := range doc.Blocks {
		if block.Kind != extract.Heading {
			current.blocks = append(current.blocks, block)
			continue
		}
		flush()
		for len(levels) > 0 && levels[len(levels)-1] >= block.Level {
			levels = levels[:len(levels)-1]
			path = path[:len(path)-1]
		}
		levels = append(levels, block.Level)
		path = append(path, strings.ReplaceAll(block.Text, "\n", " "))
		current.path = append([]string(nil), path...)
	}
	flush()
	return out
}

type splitter struct {
	ctx     context.Context
	budget  int
	counter *cachedCounter
}

// unit is a piece of a section that fits the budget on its own.
type unit struct {
	text   string
	tokens int
	exact  bool
}

func (s *splitter) section(doc *extract.Document, sec section) ([]Passage, error) {
	head := header(doc.Title, sec.path)
	headCount, err := s.counter.count(s.ctx, head)
	if err != nil {
		return nil, err
	}
	room := s.budget - headCount.Tokens
	if room <= 0 {
		// The headings alone fill the budget: keep only the title.
		sec.path = nil
		head = header(doc.Title, nil)
		if headCount, err = s.counter.count(s.ctx, head); err != nil {
			return nil, err
		}
		room = s.budget - headCount.Tokens
		if room <= 0 {
			return nil, fmt.Errorf("the page title alone is over the %d-token passage budget", s.budget)
		}
	}

	// Blocks that fit stay whole; others are split into units that fit.
	var units []unit
	for _, block := range sec.blocks {
		pieces, err := s.fit(block.Text, room, blockSeparators)
		if err != nil {
			return nil, err
		}
		units = append(units, pieces...)
	}

	// Greedy merge in reading order, then check each passage exactly.
	var out []Passage
	var pending []unit
	used := 0
	emit := func() error {
		if len(pending) == 0 {
			return nil
		}
		passages, err := s.finalize(doc, sec.path, head, pending)
		if err != nil {
			return err
		}
		out = append(out, passages...)
		pending, used = nil, 0
		return nil
	}
	for _, u := range units {
		// +1 for the newline joining it to the previous unit.
		if len(pending) > 0 && used+1+u.tokens > room {
			if err := emit(); err != nil {
				return nil, err
			}
		}
		if len(pending) > 0 {
			used++
		}
		pending = append(pending, u)
		used += u.tokens
	}
	if err := emit(); err != nil {
		return nil, err
	}
	return out, nil
}

// finalize counts the merged passage exactly; if joining changed the count
// (tokenizers merge across boundaries) and it no longer fits, it is split
// in two and checked again.
func (s *splitter) finalize(doc *extract.Document, path []string, head string, units []unit) ([]Passage, error) {
	texts := make([]string, len(units))
	for i, u := range units {
		texts[i] = u.text
	}
	body := strings.Join(texts, "\n")
	count, err := s.counter.count(s.ctx, head+body)
	if err != nil {
		return nil, err
	}
	if count.Tokens <= s.budget {
		return []Passage{{
			URL: doc.URL, Title: doc.Title, Section: path,
			Body: body, Tokens: count.Tokens, Exact: count.Exact,
		}}, nil
	}
	if len(units) == 1 {
		// One unit fitting alone but not with the header: split its text.
		pieces, err := s.fit(units[0].text, units[0].tokens/2, wordSeparators)
		if err != nil {
			return nil, err
		}
		return s.finalizeEach(doc, path, head, pieces)
	}
	half := len(units) / 2
	first, err := s.finalize(doc, path, head, units[:half])
	if err != nil {
		return nil, err
	}
	second, err := s.finalize(doc, path, head, units[half:])
	if err != nil {
		return nil, err
	}
	return append(first, second...), nil
}

func (s *splitter) finalizeEach(doc *extract.Document, path []string, head string, pieces []unit) ([]Passage, error) {
	var out []Passage
	for _, piece := range pieces {
		passages, err := s.finalize(doc, path, head, []unit{piece})
		if err != nil {
			return nil, err
		}
		out = append(out, passages...)
	}
	return out, nil
}

// fit returns text as units of at most room tokens, splitting at the first
// level of separators that produces pieces, recursively.
func (s *splitter) fit(text string, room int, levels []*regexp.Regexp) ([]unit, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, nil
	}
	count, err := s.counter.count(s.ctx, text)
	if err != nil {
		return nil, err
	}
	if count.Tokens <= room {
		return []unit{{text: text, tokens: count.Tokens, exact: count.Exact}}, nil
	}
	for i, separator := range levels {
		parts := splitKeeping(text, separator)
		if len(parts) < 2 {
			continue
		}
		var out []unit
		for _, part := range parts {
			pieces, err := s.fit(part, room, levels[i:])
			if err != nil {
				return nil, err
			}
			out = append(out, pieces...)
		}
		return s.regroup(out, room), nil
	}
	// A single "word" over the budget (a URL, a hash, a base64 blob): split
	// its characters in halves.
	runes := []rune(text)
	if len(runes) < 2 {
		return nil, fmt.Errorf("one character is %d tokens, over the %d-token room", count.Tokens, room)
	}
	left, err := s.fit(string(runes[:len(runes)/2]), room, nil)
	if err != nil {
		return nil, err
	}
	right, err := s.fit(string(runes[len(runes)/2:]), room, nil)
	if err != nil {
		return nil, err
	}
	return append(left, right...), nil
}

// regroup merges consecutive small pieces (sentences of a long paragraph)
// back into units that still fit, so a split paragraph is not scattered
// into single sentences.
func (s *splitter) regroup(pieces []unit, room int) []unit {
	var out []unit
	for _, piece := range pieces {
		if n := len(out); n > 0 && out[n-1].tokens+1+piece.tokens <= room {
			out[n-1].text += " " + piece.text
			out[n-1].tokens += 1 + piece.tokens
			out[n-1].exact = false // a sum, checked exactly in finalize
			continue
		}
		out = append(out, piece)
	}
	return out
}

var (
	sentenceEnd    = regexp.MustCompile(`([.!?…][)"'»”]?)\s+`)
	lineBreak      = regexp.MustCompile(`\n+`)
	whitespace     = regexp.MustCompile(`\s+`)
	wordSeparators = []*regexp.Regexp{whitespace}
	// blockSeparators: line breaks (list items, table rows, <br>), then
	// sentences, then words.
	blockSeparators = []*regexp.Regexp{lineBreak, sentenceEnd, whitespace}
)

// splitKeeping splits after each separator match, keeping the text of the
// match (punctuation) with the left part.
func splitKeeping(text string, separator *regexp.Regexp) []string {
	var parts []string
	last := 0
	for _, match := range separator.FindAllStringSubmatchIndex(text, -1) {
		end := match[0]
		if len(match) >= 4 && match[3] > 0 {
			end = match[3] // keep the punctuation group, drop the space
		}
		if part := strings.TrimSpace(text[last:end]); part != "" {
			parts = append(parts, part)
		}
		last = match[1]
	}
	if part := strings.TrimSpace(text[last:]); part != "" {
		parts = append(parts, part)
	}
	return parts
}

// cachedCounter counts each distinct text once.
type cachedCounter struct {
	counter Counter
	mu      sync.Mutex
	cache   map[string]llm.TokenCount
}

func newCachedCounter(counter Counter) *cachedCounter {
	return &cachedCounter{counter: counter, cache: map[string]llm.TokenCount{}}
}

func (c *cachedCounter) count(ctx context.Context, text string) (llm.TokenCount, error) {
	if text == "" {
		return llm.TokenCount{Exact: true}, nil
	}
	c.mu.Lock()
	cached, ok := c.cache[text]
	c.mu.Unlock()
	if ok {
		return cached, nil
	}
	count, err := c.counter.CountTokens(ctx, text)
	if err != nil {
		return llm.TokenCount{}, fmt.Errorf("counting tokens: %w", err)
	}
	c.mu.Lock()
	c.cache[text] = count
	c.mu.Unlock()
	return count, nil
}
