package extract

import (
	"bytes"
	"strconv"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// Blocks converts extracted HTML content into blocks. Inline content that
// sits directly in a container (text in a <div>) becomes a paragraph.
func Blocks(root *html.Node) []Block {
	if root == nil {
		return nil
	}
	c := &collector{}
	c.walk(root)
	c.flushInline()
	return c.blocks
}

type collector struct {
	blocks []Block
	inline strings.Builder // pending inline content of the current container
}

func (c *collector) emit(kind BlockKind, level int, text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	c.blocks = append(c.blocks, Block{Kind: kind, Level: level, Text: text})
}

func (c *collector) flushInline() {
	text := normalizeLines(c.inline.String())
	c.inline.Reset()
	c.emit(Paragraph, 0, text)
}

// skipped elements never carry readable content.
var skipped = map[atom.Atom]bool{
	atom.Script: true, atom.Style: true, atom.Noscript: true, atom.Template: true,
	atom.Svg: true, atom.Math: true, atom.Iframe: true, atom.Object: true,
	atom.Form: true, atom.Button: true, atom.Select: true, atom.Input: true, atom.Textarea: true,
	atom.Head: true, atom.Img: true, atom.Picture: true, atom.Video: true, atom.Audio: true,
}

func (c *collector) walk(n *html.Node) {
	switch n.Type {
	case html.TextNode:
		c.inline.WriteString(n.Data)
		return
	case html.ElementNode:
	default:
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			c.walk(child)
		}
		return
	}
	if skipped[tag(n)] {
		return
	}
	switch tag(n) {
	case atom.H1, atom.H2, atom.H3, atom.H4, atom.H5, atom.H6:
		c.flushInline()
		level, _ := strconv.Atoi(strings.ToLower(n.Data)[1:])
		c.emit(Heading, level, inlineText(n))
	case atom.P, atom.Figcaption, atom.Caption, atom.Summary:
		c.flushInline()
		c.emit(Paragraph, 0, inlineText(n))
	case atom.Ul, atom.Ol, atom.Dl:
		c.flushInline()
		var b strings.Builder
		listText(&b, n, 0)
		c.emit(List, 0, strings.TrimRight(b.String(), "\n"))
	case atom.Table:
		c.flushInline()
		c.emit(Table, 0, tableText(n))
	case atom.Pre:
		c.flushInline()
		c.emit(Code, 0, rawText(n))
	case atom.Code:
		if isBlockContext(n) {
			c.flushInline()
			c.emit(Code, 0, rawText(n))
			return
		}
		c.inline.WriteString(rawText(n))
	case atom.Blockquote:
		c.flushInline()
		c.emit(Quote, 0, normalizeLines(collectText(n)))
	case atom.Br:
		c.inline.WriteString("\n")
	case atom.Hr:
		c.flushInline()
	default:
		if isBlockElement(tag(n)) {
			c.flushInline()
			for child := n.FirstChild; child != nil; child = child.NextSibling {
				c.walk(child)
			}
			c.flushInline()
			return
		}
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			c.walk(child)
		}
	}
}

// tag returns the element's atom. Extractors build some nodes by name only
// (DataAtom left at zero), so look the name up when needed.
func tag(n *html.Node) atom.Atom {
	if n.DataAtom != 0 || n.Type != html.ElementNode {
		return n.DataAtom
	}
	return atom.Lookup([]byte(strings.ToLower(n.Data)))
}

// isBlockContext reports whether a <code> stands on its own (trafilatura
// renders <pre> as <code>), not inside a sentence.
func isBlockContext(n *html.Node) bool {
	parent := n.Parent
	if parent == nil {
		return true
	}
	if tag(parent) == atom.Code || tag(parent) == atom.Pre {
		return true
	}
	return isBlockElement(tag(parent)) && tag(parent) != atom.P && tag(parent) != atom.Li &&
		tag(parent) != atom.Td && tag(parent) != atom.Th
}

func isBlockElement(a atom.Atom) bool {
	switch a {
	case atom.Html, atom.Body, atom.Div, atom.Section, atom.Article, atom.Main, atom.Aside,
		atom.Header, atom.Footer, atom.Nav, atom.Figure, atom.Details, atom.Address,
		atom.Center, atom.Fieldset, atom.Li, atom.Td, atom.Th, atom.P, atom.Dd, atom.Dt:
		return true
	}
	return false
}

// inlineText is the text of an element whose content is inline.
func inlineText(n *html.Node) string {
	return normalizeLines(collectText(n))
}

// collectText concatenates text, turning <br> and block boundaries into
// newlines and skipping non-content elements.
func collectText(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		switch n.Type {
		case html.TextNode:
			b.WriteString(n.Data)
			return
		case html.ElementNode:
			if skipped[tag(n)] {
				return
			}
			if tag(n) == atom.Br {
				b.WriteString("\n")
				return
			}
		}
		block := n.Type == html.ElementNode && (isBlockElement(tag(n)) || tag(n) == atom.Ul || tag(n) == atom.Ol)
		if block {
			b.WriteString("\n")
		}
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
		if block {
			b.WriteString("\n")
		}
	}
	walk(n)
	return b.String()
}

// rawText keeps the whitespace of preformatted text.
func rawText(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
		}
		if n.Type == html.ElementNode && tag(n) == atom.Br {
			b.WriteString("\n")
		}
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(n)
	return strings.Trim(b.String(), "\n")
}

func listText(b *strings.Builder, list *html.Node, depth int) {
	number := 0
	indent := strings.Repeat("  ", depth)
	for item := list.FirstChild; item != nil; item = item.NextSibling {
		if item.Type != html.ElementNode {
			continue
		}
		switch tag(item) {
		case atom.Li, atom.Dt, atom.Dd:
		default:
			continue
		}
		// The item's own text, without its nested lists.
		var own strings.Builder
		var nested []*html.Node
		for child := item.FirstChild; child != nil; child = child.NextSibling {
			if child.Type == html.ElementNode && (tag(child) == atom.Ul || tag(child) == atom.Ol || tag(child) == atom.Dl) {
				nested = append(nested, child)
				continue
			}
			own.WriteString(collectText(child))
		}
		text := strings.Join(strings.Fields(own.String()), " ")
		marker := "- "
		switch {
		case tag(list) == atom.Ol:
			number++
			marker = strconv.Itoa(number) + ". "
		case tag(item) == atom.Dd:
			marker = "  "
		case tag(item) == atom.Dt:
			marker = ""
		}
		if text != "" {
			b.WriteString(indent + marker + text + "\n")
		}
		for _, sub := range nested {
			listText(b, sub, depth+1)
		}
	}
}

func tableText(table *html.Node) string {
	var lines []string
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && tag(n) == atom.Tr {
			var cells []string
			for cell := n.FirstChild; cell != nil; cell = cell.NextSibling {
				if cell.Type == html.ElementNode && (tag(cell) == atom.Td || tag(cell) == atom.Th) {
					cells = append(cells, strings.Join(strings.Fields(collectText(cell)), " "))
				}
			}
			if strings.TrimSpace(strings.Join(cells, "")) != "" {
				lines = append(lines, strings.Join(cells, " | "))
			}
			return
		}
		if n.Type == html.ElementNode && tag(n) == atom.Table && n != table {
			return // nested layout tables are rare in content; skip them
		}
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(table)
	return strings.Join(lines, "\n")
}

// normalizeLines collapses runs of whitespace inside lines and drops empty
// lines.
func normalizeLines(text string) string {
	var lines []string
	for _, line := range strings.Split(text, "\n") {
		if line = strings.Join(strings.Fields(line), " "); line != "" {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "\n")
}

// VisibleText is all the text a reader could see on the page, menus and
// footers included: the reference against which extraction recall is
// measured.
func VisibleText(body []byte) (string, error) {
	root, err := html.Parse(bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	return normalizeLines(collectText(root)), nil
}
