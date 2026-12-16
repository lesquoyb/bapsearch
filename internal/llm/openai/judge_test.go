package openai

import (
	"context"
	"io"
	"math"
	"net/http"
	"testing"

	"github.com/lesquoyb/bapsearch/internal/llm"
)

func TestJudgeFromLogprobs(t *testing.T) {
	// ln(0.6), ln(0.2), ln(0.1): yes 0.6 + Yes 0.1 against no 0.2.
	fake := newFake(t, map[string]http.HandlerFunc{
		"POST /v1/chat/completions": func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, `{"choices":[{"message":{"content":"yes"},"logprobs":{"content":[{"token":"yes","logprob":-0.5108,
				"top_logprobs":[{"token":"yes","logprob":-0.5108},{"token":"no","logprob":-1.6094},{"token":" Yes","logprob":-2.3026},{"token":"The","logprob":-3}]}]}}],
				"usage":{"prompt_tokens":42,"completion_tokens":1}}`)
		},
		"GET /props": func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, `{"total_slots":4,"default_generation_settings":{"n_ctx":8192}}`)
		},
	})
	generator := NewGenerator(endpoint(fake.URL), nil)
	judgement, err := generator.Judge(context.Background(), []llm.Message{{Role: "user", Content: "q"}})
	if err != nil {
		t.Fatal(err)
	}
	if !judgement.FromLogprobs || math.Abs(judgement.Yes-0.7/0.9) > 1e-3 || judgement.PromptTokens != 42 {
		t.Fatalf("judgement = %+v", judgement)
	}
	body := fake.body("/v1/chat/completions")
	if body["max_tokens"] != float64(1) || body["temperature"] != float64(0) || body["logprobs"] != true || body["top_logprobs"] != float64(20) {
		t.Fatalf("body = %v", body)
	}
	if body["chat_template_kwargs"] == nil {
		t.Fatal("extra_body (thinking switch) must be sent with judgements")
	}
	if slots := generator.Slots(context.Background()); slots != 4 {
		t.Fatalf("slots = %d", slots)
	}
}

func TestJudgeWithoutLogprobs(t *testing.T) {
	for answer, want := range map[string]float64{"Non.": 0, "Oui": 1, "Maybe": 0.5} {
		fake := newFake(t, map[string]http.HandlerFunc{
			"POST /v1/chat/completions": func(w http.ResponseWriter, r *http.Request) {
				io.WriteString(w, `{"choices":[{"message":{"content":"`+answer+`"}}]}`)
			},
		})
		judgement, err := NewGenerator(endpoint(fake.URL), nil).Judge(context.Background(), []llm.Message{{Role: "user", Content: "q"}})
		if err != nil {
			t.Fatal(err)
		}
		if judgement.FromLogprobs || judgement.Yes != want {
			t.Fatalf("%q: judgement = %+v, want yes = %v", answer, judgement, want)
		}
	}
}
