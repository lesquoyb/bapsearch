// Package search gets web results for a query, progressively: every source
// (one SearXNG engine) publishes its results as soon as it answers, fused
// with what is already there by reciprocal rank fusion. A slow or failing
// engine never holds back the others.
package search

import (
	"context"
	"time"
)

// Query is what is searched.
type Query struct {
	Text string
	// Language is a SearXNG language code ("fr", "en-US") or "auto".
	Language string
}

// Result is one fused web result.
type Result struct {
	URL     string `json:"url"`
	Title   string `json:"title"`
	Snippet string `json:"snippet"`
	// Engines that returned the result, in the order they answered.
	Engines []string `json:"engines"`
	// Ranks is the 1-based position of the result in each engine's list.
	Ranks map[string]int `json:"ranks"`
	// Score is the reciprocal rank fusion score (higher is better).
	Score float64 `json:"score"`
	// Published is the publication date when an engine reports it.
	Published *time.Time `json:"published,omitempty"`
	// Image is a thumbnail URL when an engine reports one.
	Image string `json:"image,omitempty"`
}

// EngineReport tells how one engine did for one query.
type EngineReport struct {
	Engine   string        `json:"engine"`
	Results  int           `json:"results"`
	Duration time.Duration `json:"duration_ns"`
	// Error is empty on success, else a short reason ("timeout", "access
	// denied", "captcha", "HTTP 502"...).
	Error string `json:"error,omitempty"`
}

// OK reports whether the engine answered with results.
func (r EngineReport) OK() bool { return r.Error == "" && r.Results > 0 }

// Update is published each time an engine answers.
type Update struct {
	Engine EngineReport
	// Results is the fused list after this engine, best first. It is a fresh
	// slice the receiver may keep.
	Results []Result
}

// Outcome is the final state of a search.
type Outcome struct {
	Results []Result
	Engines []EngineReport
}

// Provider is a source of web results.
type Provider interface {
	// Search queries every source and calls onUpdate, from a single
	// goroutine, each time one answers (including failures, with an empty
	// result change). It returns when all sources are done or ctx ends; an
	// error means no source produced anything.
	Search(ctx context.Context, q Query, onUpdate func(Update)) (Outcome, error)
}
