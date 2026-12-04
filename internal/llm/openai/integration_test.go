package openai

// Integration tests against a real model server. They are skipped unless
// BAPSEARCH_TEST_GENERATOR_URL (and, for the scorer, BAPSEARCH_TEST_SCORER_URL)
// points at an OpenAI-compatible base URL, for instance:
//
//	BAPSEARCH_TEST_GENERATOR_URL=http://127.0.0.1:8081/v1 go test ./internal/llm/openai -run Real -v
//
// The fake-server tests pin the parsing; these prove the parsing matches what
// real servers actually send (context errors, usage, tokenizer, schemas).

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/lesquoyb/bapsearch/internal/config"
	"github.com/lesquoyb/bapsearch/internal/llm"
)

func realEndpoint(t *testing.T, prefix string) config.Endpoint {
	t.Helper()
	url := os.Getenv(prefix + "_URL")
	if url == "" {
		t.Skipf("%s_URL not set: no real server to test against", prefix)
	}
	temperature := 0.15
	return config.Endpoint{
		Provider:    "openai",
		BaseURL:     url,
		Model:       os.Getenv(prefix + "_MODEL"),
		APIKey:      os.Getenv(prefix + "_API_KEY"),
		Temperature: &temperature,
		// bapsearch always runs with thinking off.
		ExtraBody:   map[string]any{"chat_template_kwargs": map[string]any{"enable_thinking": false}},
		QueryFormat: config.Defaults().Models.Scorer.QueryFormat,
	}
}

func TestRealGenerator(t *testing.T) {
	gen := NewGenerator(realEndpoint(t, "BAPSEARCH_TEST_GENERATOR"), &http.Client{})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	t.Run("stream", func(t *testing.T) {
		deltas := 0
		result, err := gen.Stream(ctx, llm.ChatRequest{
			Messages:  []llm.Message{{Role: "user", Content: "Reply with the single word OK."}},
			MaxTokens: 32, // guard only: a sane setup answers in a few tokens
		}, func(d llm.Delta) {
			if d.Content != "" {
				deltas++
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		if strings.TrimSpace(result.Content) == "" || result.Reasoning != "" {
			t.Fatalf("content=%q reasoning=%q finish=%q: thinking must be off", result.Content, result.Reasoning, result.FinishReason)
		}
		if deltas == 0 || result.FirstToken <= 0 || result.Usage == nil {
			t.Fatalf("deltas=%d first=%s usage=%v", deltas, result.FirstToken, result.Usage)
		}
		t.Logf("reply %q, first token %s, total %s", result.Content, result.FirstToken, result.Duration)
	})

	t.Run("info", func(t *testing.T) {
		info, err := gen.Info(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if info.ContextTokens <= 0 || info.ContextSource == "" {
			t.Fatalf("info = %+v", info)
		}
		t.Logf("context %d tokens from %s", info.ContextTokens, info.ContextSource)
	})

	t.Run("count matches usage", func(t *testing.T) {
		messages := []llm.Message{
			{Role: "system", Content: "You answer from the given sources and cite them as [1], [2]."},
			{Role: "user", Content: "Sources:\n[1] Canberra est la capitale fédérale de l'Australie.\n\nQuestion : quelle est la capitale de l'Australie ?"},
		}
		count, err := gen.CountTokens(ctx, messages)
		if err != nil {
			t.Fatal(err)
		}
		result, err := gen.Stream(ctx, llm.ChatRequest{Messages: messages, MaxTokens: 1}, func(llm.Delta) {})
		if err != nil {
			t.Fatal(err)
		}
		if result.Usage == nil {
			t.Skip("the server reports no usage: nothing to compare with")
		}
		if !count.Exact {
			t.Logf("calibrated estimate %d vs real %d", count.Tokens, result.Usage.PromptTokens)
			if count.Tokens < result.Usage.PromptTokens {
				t.Fatalf("the estimate %d must not be below the real count %d", count.Tokens, result.Usage.PromptTokens)
			}
			return
		}
		if count.Tokens != result.Usage.PromptTokens {
			t.Fatalf("exact count %d != prompt_tokens %d reported by the server", count.Tokens, result.Usage.PromptTokens)
		}
	})

	t.Run("context exceeded", func(t *testing.T) {
		info, err := gen.Info(ctx)
		if err != nil {
			t.Skip("context unknown:", err)
		}
		// Every word is at least one token: twice the window cannot fit.
		huge := strings.Repeat("bonjour ", 2*info.ContextTokens)
		_, err = gen.Stream(ctx, llm.ChatRequest{Messages: []llm.Message{{Role: "user", Content: huge}}, MaxTokens: 1}, func(llm.Delta) {})
		var exceeded *llm.ContextExceededError
		if !errors.As(err, &exceeded) {
			t.Fatalf("want a ContextExceededError, got %T: %v", err, err)
		}
		if exceeded.ContextTokens != 0 && exceeded.ContextTokens != info.ContextTokens {
			t.Errorf("server says context %d, Info said %d", exceeded.ContextTokens, info.ContextTokens)
		}
		if exceeded.PromptTokens != 0 && exceeded.PromptTokens <= info.ContextTokens {
			t.Errorf("prompt %d should exceed context %d", exceeded.PromptTokens, info.ContextTokens)
		}
		t.Logf("%v", exceeded)
	})

	t.Run("json schema", func(t *testing.T) {
		schema := json.RawMessage(`{"type":"object","properties":{"sum":{"type":"integer"}},"required":["sum"],"additionalProperties":false}`)
		result, err := gen.Stream(ctx, llm.ChatRequest{
			Messages:   []llm.Message{{Role: "user", Content: "What is 2 + 3? Answer in JSON."}},
			JSONSchema: schema,
			MaxTokens:  64, // guard only
		}, func(llm.Delta) {})
		if err != nil {
			t.Fatal(err)
		}
		var out struct {
			Sum *int `json:"sum"`
		}
		if err := json.Unmarshal([]byte(result.Content), &out); err != nil || out.Sum == nil {
			t.Fatalf("content %q does not follow the schema: %v", result.Content, err)
		}
		t.Logf("schema reply %s", result.Content)
	})
}

func TestRealScorer(t *testing.T) {
	scorer := NewScorer(realEndpoint(t, "BAPSEARCH_TEST_SCORER"), &http.Client{})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	scores, err := scorer.Score(ctx, llm.ScoreRequest{
		Instruction: "Does this passage contain part of the answer to the user's question?",
		Query:       "Quelle est la capitale de l'Australie ?",
		Documents: []string{
			"Pour réussir une pâte à crêpes, mélangez la farine et les œufs.",
			"Canberra est la capitale fédérale de l'Australie.",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(scores) != 2 || scores[1] <= scores[0] {
		t.Fatalf("scores = %v: the relevant passage must rank first", scores)
	}

	info, err := scorer.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("input limit %d tokens (%s)", info.ContextTokens, info.ContextSource)
	_, err = scorer.Score(ctx, llm.ScoreRequest{Query: "q", Documents: []string{strings.Repeat(" x", 2*info.ContextTokens)}})
	var exceeded *llm.ContextExceededError
	if !errors.As(err, &exceeded) {
		t.Fatalf("an oversized pair must give a typed size error, got %T: %v", err, err)
	}
	if exceeded.ContextTokens != info.ContextTokens {
		t.Fatalf("refusal says %d tokens, Info said %d", exceeded.ContextTokens, info.ContextTokens)
	}

	// The passage budget is exact at the boundary: a document of exactly
	// the budget is scored, one token more is refused.
	const instruction = "Does this passage contain part of the answer to the user's question?"
	const query = "Quelle est la capitale de l'Australie ?"
	budget, err := scorer.PassageBudget(ctx, instruction, query)
	if err != nil {
		t.Fatal(err)
	}
	if !budget.Exact {
		t.Skip("no tokenizer endpoint: the budget is an estimate")
	}
	fits := strings.Repeat(" x", budget.Tokens)
	if count, err := scorer.CountTokens(ctx, fits); err != nil || count.Tokens != budget.Tokens {
		t.Fatalf("test document has %d tokens, want %d (%v)", count.Tokens, budget.Tokens, err)
	}
	if _, err := scorer.Score(ctx, llm.ScoreRequest{Instruction: instruction, Query: query, Documents: []string{fits}}); err != nil {
		t.Fatalf("a document of exactly the budget (%d tokens) must be scored: %v", budget.Tokens, err)
	}
	if _, err := scorer.Score(ctx, llm.ScoreRequest{Instruction: instruction, Query: query, Documents: []string{fits + " x"}}); !errors.As(err, &exceeded) {
		t.Fatalf("one token over the budget must be refused, got %v", err)
	}
	t.Logf("passage budget %d tokens for this query", budget.Tokens)
}
