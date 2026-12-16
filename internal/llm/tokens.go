package llm

import (
	"math"
	"sync"
	"unicode/utf8"
)

// Calibrator estimates token counts from character counts when the server
// cannot tokenize. It learns from every reply's reported usage and keeps the
// highest tokens-per-character ratio observed, so estimates err on the high
// side by exactly as much as reality has shown — no fixed safety margin.
type Calibrator struct {
	mu    sync.Mutex
	ratio float64 // max observed prompt tokens / prompt characters
}

// Observe records that a prompt of chars characters cost tokens tokens.
func (c *Calibrator) Observe(chars, tokens int) {
	if chars <= 0 || tokens <= 0 {
		return
	}
	ratio := float64(tokens) / float64(chars)
	c.mu.Lock()
	if ratio > c.ratio {
		c.ratio = ratio
	}
	c.mu.Unlock()
}

// Estimate returns the estimated tokens for chars characters, or false
// before any observation.
func (c *Calibrator) Estimate(chars int) (int, bool) {
	c.mu.Lock()
	ratio := c.ratio
	c.mu.Unlock()
	if ratio == 0 {
		return 0, false
	}
	return int(math.Ceil(float64(chars) * ratio)), true
}

// Calibrated reports whether at least one observation was made.
func (c *Calibrator) Calibrated() bool {
	_, ok := c.Estimate(1)
	return ok
}

// MessageChars counts the characters of a prompt (message contents only;
// template overhead is absorbed by the observed ratio).
func MessageChars(messages []Message) int {
	total := 0
	for _, message := range messages {
		total += utf8.RuneCountInString(message.Content)
	}
	return total
}
