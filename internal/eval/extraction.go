package eval

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/lesquoyb/bapsearch/internal/extract"
)

// boilerplateMarkers are phrases that almost only appear in page chrome
// (cookie banners, footers, newsletter boxes, sharing widgets). Their
// presence in extracted text is a noise signal.
var boilerplateMarkers = []string{
	"cookie", "newsletter", "all rights reserved", "tous droits réservés", "privacy policy",
	"politique de confidentialité", "mentions légales", "terms of service", "conditions générales",
	"subscribe", "abonnez-vous", "s'abonner", "share on", "partager sur", "sign in", "se connecter",
	"log in", "connexion", "accept all", "tout accepter", "follow us", "suivez-nous",
}

// ExtractorStats aggregates one extractor over a corpus.
type ExtractorStats struct {
	Name      string
	Pages     int
	Extracted int
	NoContent int
	Errors    int
	// AnswerInPage counts pages whose visible text has the expected answer;
	// AnswerKept those where the extracted text still has it (recall).
	AnswerInPage int
	AnswerKept   int
	Durations    []time.Duration
	// Chars of extracted text over chars of visible text (lower = leaner).
	Ratios []float64
	// Markers counts boilerplate markers found in extracted text.
	Markers int
	Blocks  map[extract.BlockKind]int
}

// MeasureExtractors runs every extractor on every fetched corpus page.
func MeasureExtractors(dir string, pages []CorpusPage, questions []Question, extractors []extract.Extractor) ([]*ExtractorStats, error) {
	byID := map[string]Question{}
	for _, q := range questions {
		byID[q.ID] = q
	}
	stats := make([]*ExtractorStats, len(extractors))
	for i, e := range extractors {
		stats[i] = &ExtractorStats{Name: e.Name(), Blocks: map[extract.BlockKind]int{}}
	}
	for _, page := range pages {
		if page.File == "" {
			continue
		}
		body, err := os.ReadFile(filepath.Join(dir, page.File))
		if err != nil {
			return nil, err
		}
		visible, err := extract.VisibleText(body)
		if err != nil {
			continue
		}
		q, known := byID[page.Question]
		answerable := known && !q.Unanswerable && q.Matches(visible)
		url := page.FinalURL
		if url == "" {
			url = page.URL
		}
		for i, e := range extractors {
			s := stats[i]
			s.Pages++
			start := time.Now()
			doc, err := e.Extract(url, body)
			s.Durations = append(s.Durations, time.Since(start))
			if answerable {
				s.AnswerInPage++
			}
			switch {
			case err == nil:
			case strings.Contains(err.Error(), extract.ErrNoContent.Error()):
				s.NoContent++
				continue
			default:
				s.Errors++
				continue
			}
			s.Extracted++
			text := doc.Title + "\n" + doc.Text()
			if answerable && q.Matches(text) {
				s.AnswerKept++
			}
			if len(visible) > 0 {
				s.Ratios = append(s.Ratios, float64(len(doc.Text()))/float64(len(visible)))
			}
			lower := strings.ToLower(doc.Text())
			for _, marker := range boilerplateMarkers {
				s.Markers += strings.Count(lower, marker)
			}
			for _, block := range doc.Blocks {
				s.Blocks[block.Kind]++
			}
		}
	}
	return stats, nil
}

// PrintExtractors writes the comparison table.
func PrintExtractors(stats []*ExtractorStats, w io.Writer) {
	fmt.Fprintf(w, "\n%-22s %6s %8s %7s %8s %7s %7s %7s %8s  %s\n",
		"extractor", "pages", "content%", "recall%", "kept/in", "p50", "p90", "ratio", "markers", "blocks (heading/paragraph/list/table/code/quote)")
	for _, s := range stats {
		ratios := append([]float64(nil), s.Ratios...)
		sort.Float64s(ratios)
		median := 0.0
		if len(ratios) > 0 {
			median = ratios[len(ratios)/2]
		}
		fmt.Fprintf(w, "%-22s %6d %8.0f %7.1f %8s %7s %7s %7.2f %8d  %d/%d/%d/%d/%d/%d\n",
			s.Name, s.Pages, pct(s.Extracted, s.Pages), pct(s.AnswerKept, s.AnswerInPage),
			fmt.Sprintf("%d/%d", s.AnswerKept, s.AnswerInPage),
			Percentile(s.Durations, 50).Round(100*time.Microsecond), Percentile(s.Durations, 90).Round(100*time.Microsecond),
			median, s.Markers,
			s.Blocks[extract.Heading], s.Blocks[extract.Paragraph], s.Blocks[extract.List],
			s.Blocks[extract.Table], s.Blocks[extract.Code], s.Blocks[extract.Quote])
	}
	fmt.Fprintln(w, "\ncontent%: pages with readable content; recall%: expected answer kept when the page has it;")
	fmt.Fprintln(w, "ratio: median extracted/visible characters; markers: boilerplate phrases in extracted text (lower is better).")
}
