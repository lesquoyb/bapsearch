package openai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lesquoyb/bapsearch/internal/config"
	"github.com/lesquoyb/bapsearch/internal/llm"
)

// fakeServer records the last request body per path and serves handlers.
type fakeServer struct {
	*httptest.Server
	mu     sync.Mutex
	bodies map[string]map[string]any
	auth   string
}

func newFake(t *testing.T, routes map[string]http.HandlerFunc) *fakeServer {
	t.Helper()
	fake := &fakeServer{bodies: map[string]map[string]any{}}
	mux := http.NewServeMux()
	for pattern, handler := range routes {
		handler := handler
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			var body map[string]any
			json.Unmarshal(raw, &body)
			fake.mu.Lock()
			fake.bodies[r.URL.Path] = body
			fake.auth = r.Header.Get("Authorization")
			fake.mu.Unlock()
			r.Body = io.NopCloser(strings.NewReader(string(raw)))
			handler(w, r)
		})
	}
	fake.Server = httptest.NewServer(mux)
	t.Cleanup(fake.Close)
	return fake
}

func (f *fakeServer) body(path string) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.bodies[path]
}

func sse(w http.ResponseWriter, chunks ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	for _, chunk := range chunks {
		fmt.Fprintf(w, "data: %s\n\n", chunk)
		w.(http.Flusher).Flush()
	}
}

func contentChunk(text string) string {
	encoded, _ := json.Marshal(text)
	return `{"choices":[{"delta":{"content":` + string(encoded) + `}}]}`
}

func endpoint(url string) config.Endpoint {
	temperature := 0.15
	return config.Endpoint{
		Provider:    "openai",
		BaseURL:     url + "/v1",
		Model:       "test-model",
		APIKey:      "secret",
		Temperature: &temperature,
		ExtraBody:   map[string]any{"chat_template_kwargs": map[string]any{"enable_thinking": false}, "model": "overridden"},
		QueryFormat: "{instruction}\n{query}",
	}
}

func TestStreamContentReasoningUsage(t *testing.T) {
	fake := newFake(t, map[string]http.HandlerFunc{
		"POST /v1/chat/completions": func(w http.ResponseWriter, r *http.Request) {
			sse(w,
				`{"choices":[{"delta":{"reasoning_content":"let me think"}}]}`,
				contentChunk("Hello"),
				contentChunk(", world"),
				`{"choices":[{"delta":{},"finish_reason":"stop"}]}`,
				`{"choices":[],"usage":{"prompt_tokens":40,"completion_tokens":3}}`,
				"[DONE]",
			)
		},
	})
	gen := NewGenerator(endpoint(fake.URL), nil)
	var deltas []llm.Delta
	result, err := gen.Stream(context.Background(), llm.ChatRequest{
		Messages: []llm.Message{{Role: "user", Content: strings.Repeat("x", 100)}},
	}, func(d llm.Delta) { deltas = append(deltas, d) })
	if err != nil {
		t.Fatal(err)
	}
	if result.Content != "Hello, world" || result.Reasoning != "let me think" || result.FinishReason != "stop" {
		t.Fatalf("result = %+v", result)
	}
	if result.Usage == nil || result.Usage.PromptTokens != 40 {
		t.Fatalf("usage = %+v", result.Usage)
	}
	if len(deltas) != 3 || deltas[0].Reasoning != "let me think" || deltas[1].Content != "Hello" {
		t.Fatalf("deltas = %+v", deltas)
	}
	if result.FirstToken <= 0 || result.Duration < result.FirstToken {
		t.Fatalf("timings: first %v total %v", result.FirstToken, result.Duration)
	}

	body := fake.body("/v1/chat/completions")
	if body["model"] != "test-model" {
		t.Fatalf("configured model must win over extra_body: %v", body["model"])
	}
	if kwargs, _ := body["chat_template_kwargs"].(map[string]any); kwargs["enable_thinking"] != false {
		t.Fatalf("extra_body not sent: %v", body)
	}
	if body["temperature"] != 0.15 || body["stream"] != true {
		t.Fatalf("body = %v", body)
	}
	if _, capped := body["max_tokens"]; capped {
		t.Fatal("no max_tokens must be sent when the request sets none")
	}
	if fake.auth != "Bearer secret" {
		t.Fatalf("auth = %q", fake.auth)
	}
	// The usage calibrated the estimator: 40 tokens / 100 chars.
	if estimate, ok := gen.calibrator.Estimate(1000); !ok || estimate != 400 {
		t.Fatalf("estimate = %d, %v", estimate, ok)
	}
}

func TestInlineThinkBlockIsSplitAcrossChunks(t *testing.T) {
	fake := newFake(t, map[string]http.HandlerFunc{
		"POST /v1/chat/completions": func(w http.ResponseWriter, r *http.Request) {
			sse(w, contentChunk("\n<thi"), contentChunk("nk>step 1, "), contentChunk("step 2</th"), contentChunk("ink>\n\nThe answer"), contentChunk(" is 42."), "[DONE]")
		},
	})
	result, err := NewGenerator(endpoint(fake.URL), nil).Stream(context.Background(), llm.ChatRequest{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Reasoning != "step 1, step 2" || result.Content != "The answer is 42." {
		t.Fatalf("reasoning %q content %q", result.Reasoning, result.Content)
	}
}

func TestThinkSplitter(t *testing.T) {
	cases := []struct {
		chunks             []string
		reasoning, content string
	}{
		{[]string{"plain answer"}, "", "plain answer"},
		{[]string{"<", "b>bold</b>"}, "", "<b>bold</b>"},
		{[]string{"<think>never closed"}, "never closed", ""},
		{[]string{"<think></think>", "answer"}, "", "answer"},
		{[]string{"answer mentioning <think> later"}, "", "answer mentioning <think> later"},
		{[]string{"  "}, "", "  "},
	}
	for _, c := range cases {
		var s thinkSplitter
		var reasoning, content strings.Builder
		for _, chunk := range c.chunks {
			r, out := s.push(chunk)
			reasoning.WriteString(r)
			content.WriteString(out)
		}
		r, out := s.flush()
		reasoning.WriteString(r)
		content.WriteString(out)
		if reasoning.String() != c.reasoning || content.String() != c.content {
			t.Errorf("%q: reasoning %q content %q", c.chunks, reasoning.String(), content.String())
		}
	}
}

func TestLoadingModelIsRetriedAndReportedOnce(t *testing.T) {
	var calls atomic.Int32
	fake := newFake(t, map[string]http.HandlerFunc{
		"POST /v1/chat/completions": func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) <= 2 {
				w.WriteHeader(http.StatusServiceUnavailable)
				io.WriteString(w, `{"error":{"code":503,"message":"Loading model","type":"unavailable_error"}}`)
				return
			}
			sse(w, contentChunk("ok"), "[DONE]")
		},
	})
	var statuses []string
	result, err := NewGenerator(endpoint(fake.URL), nil).Stream(context.Background(), llm.ChatRequest{}, func(d llm.Delta) {
		if d.Status != "" {
			statuses = append(statuses, d.Status)
		}
	})
	if err != nil || result.Content != "ok" {
		t.Fatalf("result %+v err %v", result, err)
	}
	if len(statuses) != 1 || statuses[0] != llm.StatusLoading {
		t.Fatalf("statuses = %v", statuses)
	}
}

func TestContextExceededLlamaCpp(t *testing.T) {
	fake := newFake(t, map[string]http.HandlerFunc{
		"POST /v1/chat/completions": func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, `{"error":{"code":400,"message":"the request exceeds the available context size, try increasing it","type":"exceed_context_size_error","n_prompt_tokens":9000,"n_ctx":8192}}`)
		},
	})
	gen := NewGenerator(endpoint(fake.URL), nil)
	_, err := gen.Stream(context.Background(), llm.ChatRequest{}, nil)
	var exceeded *llm.ContextExceededError
	if !errors.As(err, &exceeded) || exceeded.PromptTokens != 9000 || exceeded.ContextTokens != 8192 {
		t.Fatalf("err = %v", err)
	}
	// The server told us its context: Info now knows it without probing.
	info, err := gen.Info(context.Background())
	if err != nil || info.ContextTokens != 8192 || info.ContextSource != "server error message" {
		t.Fatalf("info = %+v err = %v", info, err)
	}
}

func TestContextExceededVLLMMessage(t *testing.T) {
	err := parseError(400, []byte(`{"object":"error","message":"This model's maximum context length is 4096 tokens. However, you requested 5000 tokens in the messages.","type":"BadRequestError"}`))
	var exceeded *llm.ContextExceededError
	// vLLM puts the message at top level, not under "error".
	if !errors.As(err, &exceeded) || exceeded.ContextTokens != 4096 || exceeded.PromptTokens != 5000 {
		t.Fatalf("err = %#v", err)
	}
}

func TestMidStreamError(t *testing.T) {
	fake := newFake(t, map[string]http.HandlerFunc{
		"POST /v1/chat/completions": func(w http.ResponseWriter, r *http.Request) {
			sse(w, contentChunk("partial"), `{"error":{"message":"boom","type":"server_error"}}`)
		},
	})
	result, err := NewGenerator(endpoint(fake.URL), nil).Stream(context.Background(), llm.ChatRequest{}, nil)
	var httpErr *llm.HTTPError
	if !errors.As(err, &httpErr) || !strings.Contains(httpErr.Body, "boom") {
		t.Fatalf("err = %v", err)
	}
	if result.Content != "partial" {
		t.Fatalf("partial content lost: %q", result.Content)
	}
}

func TestStreamCutWithoutFinishIsAnError(t *testing.T) {
	fake := newFake(t, map[string]http.HandlerFunc{
		"POST /v1/chat/completions": func(w http.ResponseWriter, r *http.Request) {
			sse(w, contentChunk("cut"))
		},
	})
	_, err := NewGenerator(endpoint(fake.URL), nil).Stream(context.Background(), llm.ChatRequest{}, nil)
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("err = %v", err)
	}
}

func TestJSONSchemaAndMaxTokens(t *testing.T) {
	fake := newFake(t, map[string]http.HandlerFunc{
		"POST /v1/chat/completions": func(w http.ResponseWriter, r *http.Request) {
			sse(w, contentChunk(`{"ok":true}`), "[DONE]")
		},
	})
	_, err := NewGenerator(endpoint(fake.URL), nil).Stream(context.Background(), llm.ChatRequest{
		MaxTokens:  12,
		JSONSchema: json.RawMessage(`{"type":"object"}`),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	body := fake.body("/v1/chat/completions")
	if body["max_tokens"] != float64(12) {
		t.Fatalf("max_tokens = %v", body["max_tokens"])
	}
	format, _ := body["response_format"].(map[string]any)
	if format["type"] != "json_schema" {
		t.Fatalf("response_format = %v", body["response_format"])
	}
}

func TestInfoSources(t *testing.T) {
	cases := []struct {
		name   string
		routes map[string]http.HandlerFunc
		tokens int
		source string
	}{
		{"llama.cpp", map[string]http.HandlerFunc{
			"GET /props": func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("model") != "test-model" {
					t.Errorf("props without model: %s", r.URL)
				}
				io.WriteString(w, `{"default_generation_settings":{"n_ctx":8192},"total_slots":1}`)
			},
		}, 8192, "llama.cpp /props"},
		{"vllm", map[string]http.HandlerFunc{
			"GET /v1/models": func(w http.ResponseWriter, r *http.Request) {
				io.WriteString(w, `{"data":[{"id":"other","max_model_len":1},{"id":"test-model","max_model_len":32768}]}`)
			},
		}, 32768, "/v1/models max_model_len"},
		{"ollama ps", map[string]http.HandlerFunc{
			"GET /v1/models": func(w http.ResponseWriter, r *http.Request) {
				io.WriteString(w, `{"data":[{"id":"test-model"}]}`)
			},
			"GET /api/ps": func(w http.ResponseWriter, r *http.Request) {
				io.WriteString(w, `{"models":[{"name":"test-model","model":"test-model","context_length":4096}]}`)
			},
		}, 4096, "ollama /api/ps"},
		{"ollama show", map[string]http.HandlerFunc{
			"GET /api/ps": func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"models":[]}`) },
			"POST /api/show": func(w http.ResponseWriter, r *http.Request) {
				io.WriteString(w, `{"parameters":"stop \"<|im_end|>\"\nnum_ctx                        16384\ntemperature 0.7"}`)
			},
		}, 16384, "ollama /api/show num_ctx"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fake := newFake(t, c.routes)
			info, err := NewGenerator(endpoint(fake.URL), nil).Info(context.Background())
			if err != nil || info.ContextTokens != c.tokens || info.ContextSource != c.source {
				t.Fatalf("info = %+v err = %v", info, err)
			}
		})
	}
}

func TestInfoConfigOverrideAndUnknown(t *testing.T) {
	fake := newFake(t, map[string]http.HandlerFunc{})
	cfg := endpoint(fake.URL)
	if _, err := NewGenerator(cfg, nil).Info(context.Background()); !errors.Is(err, llm.ErrContextUnknown) {
		t.Fatalf("err = %v, want ErrContextUnknown", err)
	}
	cfg.ContextTokens = 2048
	info, err := NewGenerator(cfg, nil).Info(context.Background())
	if err != nil || info.ContextTokens != 2048 || info.ContextSource != "config" {
		t.Fatalf("info = %+v err = %v", info, err)
	}
}

func TestCountTokensExactWithLlamaCpp(t *testing.T) {
	fake := newFake(t, map[string]http.HandlerFunc{
		"POST /apply-template": func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, `{"prompt":"<|im_start|>user\nhello<|im_end|>\n<|im_start|>assistant\n"}`)
		},
		"POST /tokenize": func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, `{"tokens":[1,2,3,4,5,6,7]}`)
		},
	})
	count, err := NewGenerator(endpoint(fake.URL), nil).CountTokens(context.Background(), []llm.Message{{Role: "user", Content: "hello"}})
	if err != nil || count.Tokens != 7 || !count.Exact {
		t.Fatalf("count = %+v err = %v", count, err)
	}
	if fake.body("/tokenize")["content"] == "" {
		t.Fatal("tokenize did not receive the templated prompt")
	}
}

func TestCountTokensCalibratesWithoutTokenizer(t *testing.T) {
	fake := newFake(t, map[string]http.HandlerFunc{
		"POST /v1/chat/completions": func(w http.ResponseWriter, r *http.Request) {
			// Non-streaming calibration call.
			io.WriteString(w, `{"choices":[{"message":{"content":"x"}}],"usage":{"prompt_tokens":150,"completion_tokens":1}}`)
		},
	})
	gen := NewGenerator(endpoint(fake.URL), nil)
	messages := []llm.Message{{Role: "user", Content: strings.Repeat("a", 1000)}}
	count, err := gen.CountTokens(context.Background(), messages)
	if err != nil || count.Exact {
		t.Fatalf("count = %+v err = %v", count, err)
	}
	chars := llm.MessageChars([]llm.Message{{Content: calibrationSample}})
	want := (150*1000 + chars - 1) / chars // ceil(1000 * 150/chars)
	if count.Tokens != want {
		t.Fatalf("tokens = %d, want %d", count.Tokens, want)
	}
	if fake.body("/v1/chat/completions")["max_tokens"] != float64(1) {
		t.Fatal("calibration must not generate")
	}
}

func TestRerank(t *testing.T) {
	fake := newFake(t, map[string]http.HandlerFunc{
		"POST /v1/rerank": func(w http.ResponseWriter, r *http.Request) {
			// Results come back sorted by score, not by index.
			io.WriteString(w, `{"results":[{"index":1,"relevance_score":0.9},{"index":0,"relevance_score":0.1},{"index":2,"relevance_score":0.5}]}`)
		},
	})
	scorer := NewScorer(endpoint(fake.URL), nil)
	scores, err := scorer.Score(context.Background(), llm.ScoreRequest{
		Instruction: "Does it answer?",
		Query:       "capital of Australia",
		Documents:   []string{"a", "b", "c"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(scores) != "[0.1 0.9 0.5]" {
		t.Fatalf("scores = %v", scores)
	}
	body := fake.body("/v1/rerank")
	if body["query"] != "Does it answer?\ncapital of Australia" || body["top_n"] != float64(3) {
		t.Fatalf("body = %v", body)
	}
}

func TestRerankMissingScoreIsAnError(t *testing.T) {
	fake := newFake(t, map[string]http.HandlerFunc{
		"POST /v1/rerank": func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, `{"results":[{"index":0,"relevance_score":0.3}]}`)
		},
	})
	_, err := NewScorer(endpoint(fake.URL), nil).Score(context.Background(), llm.ScoreRequest{Query: "q", Documents: []string{"a", "b"}})
	if err == nil {
		t.Fatal("a document without a score must be an error, not a silent zero")
	}
}

// llama.cpp scores a pair in one physical batch: the real limit is far
// below the context window and only shows up in the refusal.
func TestScorerInputLimitIsProbed(t *testing.T) {
	const batch = 512
	fake := newFake(t, map[string]http.HandlerFunc{
		"GET /props": func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, `{"default_generation_settings":{"n_ctx":8192}}`)
		},
		"POST /v1/rerank": func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				Query     string   `json:"query"`
				Documents []string `json:"documents"`
			}
			json.NewDecoder(r.Body).Decode(&body)
			tokens := len(strings.Fields(body.Query)) + 2
			for _, document := range body.Documents {
				tokens += len(strings.Fields(document))
			}
			if tokens > batch {
				w.WriteHeader(http.StatusInternalServerError)
				fmt.Fprintf(w, `{"error":{"code":500,"message":"input (%d tokens) is too large to process. increase the physical batch size (current batch size: %d)","type":"server_error"}}`, tokens, batch)
				return
			}
			io.WriteString(w, `{"results":[{"index":0,"relevance_score":1.5}]}`)
		},
	})
	cfg := endpoint(fake.URL)
	cfg.Model = ""
	scorer := NewScorer(cfg, nil)
	info, err := scorer.Info(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if info.ContextTokens != batch || !strings.Contains(info.ContextSource, "probed") {
		t.Fatalf("info = %+v, want the 512-token physical batch", info)
	}

	_, err = scorer.Score(context.Background(), llm.ScoreRequest{Query: "q", Documents: []string{strings.Repeat("w ", 600)}})
	var exceeded *llm.ContextExceededError
	if !errors.As(err, &exceeded) || exceeded.PromptTokens != 603 || exceeded.ContextTokens != batch {
		t.Fatalf("want a typed size error, got %v", err)
	}
}

func TestTEIInputLimitMessage(t *testing.T) {
	err := parseError(http.StatusRequestEntityTooLarge, []byte(`{"error":"Input validation error: `+"`inputs`"+` must have less than 512 tokens. Given: 610","error_type":"Validation"}`))
	var exceeded *llm.ContextExceededError
	if !errors.As(err, &exceeded) || exceeded.ContextTokens != 511 || exceeded.PromptTokens != 610 {
		t.Fatalf("got %#v", err)
	}
}

func TestStreamReadsLlamaCppTimings(t *testing.T) {
	fake := newFake(t, map[string]http.HandlerFunc{
		"POST /v1/chat/completions": func(w http.ResponseWriter, r *http.Request) {
			sse(w,
				contentChunk("Hi"),
				`{"choices":[{"delta":{},"finish_reason":"stop"}],"timings":{"prompt_n":512,"prompt_ms":9480.5,"predicted_n":1}}`,
				"[DONE]",
			)
		},
	})
	result, err := NewGenerator(endpoint(fake.URL), nil).Stream(context.Background(), llm.ChatRequest{
		Messages: []llm.Message{{Role: "user", Content: "q"}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.PromptProcessed != 512 || result.PromptDuration != 9480500*time.Microsecond {
		t.Fatalf("prompt read: %d tokens in %v", result.PromptProcessed, result.PromptDuration)
	}
}
