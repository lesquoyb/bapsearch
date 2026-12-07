package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/lesquoyb/bapsearch/internal/llm"
)

// ReformulatePrompt asks for other search queries for a question the
// search as typed did not answer (docs/refonte.md § 6, measured in bloc 4:
// it helps when the strong engines do not answer, not otherwise).
const ReformulatePrompt = `You help a web search that found no page answering the user's question. Give 1 to 3 web search queries for it, in the language of the question: the few words a search engine needs to find pages that answer it, each worded differently from the question and from each other.`

var reformulateSchema = json.RawMessage(`{"type":"object","properties":{"queries":{"type":"array","minItems":1,"maxItems":3,"items":{"type":"string"}}},"required":["queries"],"additionalProperties":false}`)

// Reformulate asks gen for 1 to 3 search queries for question, without
// duplicates nor the question itself (already searched).
func Reformulate(ctx context.Context, gen llm.Generator, question string) ([]string, error) {
	result, err := gen.Stream(ctx, llm.ChatRequest{
		Messages:   []llm.Message{{Role: "system", Content: ReformulatePrompt}, {Role: "user", Content: question}},
		JSONSchema: reformulateSchema,
	}, nil)
	if err != nil {
		return nil, err
	}
	var out struct {
		Queries []string `json:"queries"`
	}
	if err := json.Unmarshal([]byte(result.Content), &out); err != nil {
		return nil, fmt.Errorf("the queries are not the JSON asked for: %w", err)
	}
	seen := map[string]bool{strings.ToLower(strings.TrimSpace(question)): true}
	var queries []string
	for _, query := range out.Queries {
		query = strings.TrimSpace(query)
		if key := strings.ToLower(query); query != "" && !seen[key] {
			seen[key] = true
			queries = append(queries, query)
		}
	}
	return queries, nil
}

// Reformulate is the agent's generator writing other queries for a
// question (engine.Reformulator); language is the search's, which the
// queries follow from the question itself.
func (a *Agent) Reformulate(ctx context.Context, question, _ string) ([]string, time.Duration, error) {
	start := time.Now()
	queries, err := Reformulate(ctx, a.gen, question)
	return queries, time.Since(start), err
}
