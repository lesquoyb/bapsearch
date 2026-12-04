// Package eval loads the evaluation set (eval/questions.jsonl): questions
// with stable answers, checked by keywords. It measures each block of the
// refonte on the same ground: are the right passages found (bloc 2), does
// the answer contain the fact (bloc 4), is an unanswerable question
// recognised as such (blocs 4 and 6).
package eval

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

// Kinds of questions.
var Kinds = map[string]bool{
	"fact": true, "explain": true, "howto": true, "tech": true,
	"compare": true, "multi_hop": true, "unanswerable": true,
}

// Question is one evaluation item.
type Question struct {
	ID       string `json:"id"`
	Lang     string `json:"lang"`
	Kind     string `json:"kind"`
	Question string `json:"question"`
	// ExpectAny: at least one must appear; ExpectAll: every one must appear.
	// Matching ignores case.
	ExpectAny []string `json:"expect_any"`
	ExpectAll []string `json:"expect_all"`
	// Unanswerable questions must be recognised as not answered.
	Unanswerable bool   `json:"expect_unanswerable"`
	Notes        string `json:"notes"`
}

// Matches reports whether text contains the expected answer.
func (q Question) Matches(text string) bool {
	text = strings.ToLower(text)
	for _, want := range q.ExpectAll {
		if !strings.Contains(text, strings.ToLower(want)) {
			return false
		}
	}
	if len(q.ExpectAny) == 0 {
		return len(q.ExpectAll) > 0
	}
	for _, want := range q.ExpectAny {
		if strings.Contains(text, strings.ToLower(want)) {
			return true
		}
	}
	return false
}

// Load reads and validates a JSONL evaluation file.
func Load(path string) ([]Question, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	var questions []Question
	seen := map[string]bool{}
	reader := bufio.NewReader(file)
	for line := 1; ; line++ {
		raw, readErr := reader.ReadString('\n')
		raw = strings.TrimSpace(raw)
		if raw != "" {
			var q Question
			decoder := json.NewDecoder(strings.NewReader(raw))
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&q); err != nil {
				return nil, fmt.Errorf("%s:%d: %w", path, line, err)
			}
			if err := q.validate(); err != nil {
				return nil, fmt.Errorf("%s:%d: %w", path, line, err)
			}
			if seen[q.ID] {
				return nil, fmt.Errorf("%s:%d: duplicate id %q", path, line, q.ID)
			}
			seen[q.ID] = true
			questions = append(questions, q)
		}
		if readErr != nil {
			break
		}
	}
	return questions, nil
}

func (q Question) validate() error {
	switch {
	case q.ID == "":
		return fmt.Errorf("missing id")
	case q.Lang != "fr" && q.Lang != "en":
		return fmt.Errorf("%s: lang must be fr or en", q.ID)
	case !Kinds[q.Kind]:
		return fmt.Errorf("%s: unknown kind %q", q.ID, q.Kind)
	case strings.TrimSpace(q.Question) == "":
		return fmt.Errorf("%s: empty question", q.ID)
	case q.Unanswerable != (q.Kind == "unanswerable"):
		return fmt.Errorf("%s: expect_unanswerable must match kind unanswerable", q.ID)
	case !q.Unanswerable && len(q.ExpectAny) == 0 && len(q.ExpectAll) == 0:
		return fmt.Errorf("%s: no expected keywords", q.ID)
	}
	return nil
}
