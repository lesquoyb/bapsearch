package rank

import (
	"context"
	"math"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// BM25 ranks with Okapi BM25 over the documents it is given: the term
// statistics are those of this set alone (no persistent index, docs/refonte.md
// § 16). k1 and b are the textbook values; they shape the term-frequency
// curve and length normalisation, they bound nothing.
type BM25 struct {
	// Stem maps a token to its index form; nil keeps words whole.
	Stem func(string) string
	// Label names the variant (default "bm25").
	Label string
}

const (
	bm25K1 = 1.2
	bm25B  = 0.75
)

// Name implements Ranker.
func (r BM25) Name() string {
	if r.Label != "" {
		return r.Label
	}
	return "bm25"
}

// Absolute implements Ranker: BM25 depends on the whole set.
func (BM25) Absolute() bool { return false }

// Score implements Ranker.
func (r BM25) Score(_ context.Context, need string, docs []string) ([]float64, error) {
	query := r.terms(need)
	scores := make([]float64, len(docs))
	if len(query) == 0 || len(docs) == 0 {
		return scores, nil
	}
	frequencies := make([]map[string]int, len(docs))
	lengths := make([]int, len(docs))
	documentFrequency := map[string]int{}
	queryTerms := map[string]bool{}
	for _, term := range query {
		queryTerms[term] = true
	}
	total := 0
	for i, doc := range docs {
		terms := r.terms(doc)
		lengths[i] = len(terms)
		total += len(terms)
		counts := map[string]int{}
		for _, term := range terms {
			if queryTerms[term] {
				counts[term]++
			}
		}
		for term := range counts {
			documentFrequency[term]++
		}
		frequencies[i] = counts
	}
	average := float64(total) / float64(len(docs))
	if average == 0 {
		return scores, nil
	}
	n := float64(len(docs))
	for i := range docs {
		norm := bm25K1 * (1 - bm25B + bm25B*float64(lengths[i])/average)
		for _, term := range query {
			tf := float64(frequencies[i][term])
			if tf == 0 {
				continue
			}
			df := float64(documentFrequency[term])
			idf := math.Log(1 + (n-df+0.5)/(df+0.5))
			scores[i] += idf * tf * (bm25K1 + 1) / (tf + norm)
		}
	}
	return scores, nil
}

func (r BM25) terms(text string) []string {
	words := Words(text)
	if r.Stem == nil {
		return words
	}
	for i, word := range words {
		words[i] = r.Stem(word)
	}
	return words
}

// Words splits text into lower-case, accent-free words of letters and digits.
// Single letters are dropped (French elisions l', d', English 's), single
// digits kept.
func Words(text string) []string {
	folded := fold(text)
	var words []string
	start := -1
	flush := func(end int) {
		if start < 0 {
			return
		}
		word := folded[start:end]
		start = -1
		if r, size := utf8.DecodeRuneInString(word); size == len(word) && !unicode.IsDigit(r) {
			return
		}
		words = append(words, word)
	}
	for i, r := range folded {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if start < 0 {
				start = i
			}
			continue
		}
		flush(i)
	}
	flush(len(folded))
	return words
}

// fold lower-cases and strips diacritics ("Été" → "ete"), so that queries
// typed without accents still match.
func fold(text string) string {
	var b strings.Builder
	b.Grow(len(text))
	for _, r := range norm.NFKD.String(text) {
		if unicode.Is(unicode.Mn, r) {
			continue
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}

// Truncate is a language-agnostic stemmer: words are cut to their first n
// letters ("élections", "électoral" → "elect"), a classic language-agnostic
// baseline in European-language retrieval; numbers are kept whole.
func Truncate(n int) func(string) string {
	return func(word string) string {
		if word == "" || unicode.IsDigit([]rune(word)[0]) {
			return word
		}
		count := 0
		for i := range word {
			if count == n {
				return word[:i]
			}
			count++
		}
		return word
	}
}
