package engine

import "github.com/lesquoyb/bapsearch/internal/search"

// When reading starts (Config.ReadStart).
const (
	// ReadFirst reads the top results of the very first engine to answer.
	ReadFirst = "first"
	// ReadMajority waits until the engines that answered weigh at least as
	// much as those still searching (failed engines count for neither), so
	// a fast engine known to return off-topic pages cannot choose the first
	// pages read on its own.
	ReadMajority = "majority"
	// ReadAll waits for every engine.
	ReadAll = "all"
)

// startGate decides from the engines' answers when reading may start; once
// open it stays open.
type startGate struct {
	mode     string
	weights  map[string]float64
	pending  map[string]bool
	answered float64
	known    int
	open     bool
}

func newStartGate(mode string, engines []string, weights map[string]float64) *startGate {
	g := &startGate{mode: mode, weights: weights, pending: map[string]bool{}}
	for _, engine := range engines {
		g.pending[engine] = true
	}
	g.known = len(g.pending)
	return g
}

func (g *startGate) weight(engine string) float64 {
	if w, ok := g.weights[engine]; ok {
		return w
	}
	return 1
}

// answer records an engine's answer and reports whether reading may start.
func (g *startGate) answer(report search.EngineReport) bool {
	delete(g.pending, report.Engine)
	if report.Error == "" {
		g.answered += g.weight(report.Engine)
	}
	if g.open {
		return true
	}
	if g.known == 0 && g.mode != ReadFirst {
		return false // engines unknown: reading starts once the search ends
	}
	switch g.mode {
	case ReadFirst:
		g.open = true
	case ReadAll:
		g.open = len(g.pending) == 0
	default: // ReadMajority
		var waiting float64
		for engine := range g.pending {
			waiting += g.weight(engine)
		}
		g.open = g.answered > 0 && g.answered >= waiting
	}
	return g.open
}
