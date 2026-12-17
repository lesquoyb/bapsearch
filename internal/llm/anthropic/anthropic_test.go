package anthropic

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
	"testing"

	"github.com/lesquoyb/bapsearch/internal/config"
	"github.com/lesquoyb/bapsearch/internal/llm"
)

// fake is a Messages API with one model: 1000 tokens of context, 64 of
// output.
type fake struct {
	mu       sync.Mutex
	bodies   map[string][]map[string]any
	keys     []string
	counts   int
	stream   string // SSE answer to /v1/messages
	failWith string // error message of a 400 answer to /v1/messages
}

func TestListModelsFollowsClaudePagination(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" || r.Header.Get("Authorization") != "Bearer test-key" {
			t.Errorf("unexpected catalog request: %s %s", r.Method, r.URL)
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Query().Get("after_id") {
		case "":
			io.WriteString(w, `{"data":[{"id":"claude-a","display_name":"Claude A"}],"last_id":"claude-a","has_more":true}`)
		case "claude-a":
			io.WriteString(w, `{"data":[{"id":"claude-b","display_name":"Claude B"}],"last_id":"claude-b","has_more":false}`)
		default:
			t.Error("unexpected pagination cursor")
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()
	models, err := NewGenerator(config.Endpoint{BaseURL: server.URL, APIKey: "test-key"}, nil).ListModels(context.Background())
	if err != nil || len(models) != 2 || models[1].ID != "claude-b" || models[1].Name != "Claude B" {
		t.Fatalf("models = %+v, %v", models, err)
	}
}

func newFake(t *testing.T) (*fake, *httptest.Server) {
	f := &fake{bodies: map[string][]map[string]any{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/models/{id}", func(w http.ResponseWriter, r *http.Request) {
		f.record(r, "models", nil)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"type":"model","id":%q,"display_name":"Test","max_input_tokens":1000,"max_tokens":64}`, r.PathValue("id"))
	})
	mux.HandleFunc("POST /v1/messages/count_tokens", func(w http.ResponseWriter, r *http.Request) {
		body := f.record(r, "count", r.Body)
		f.mu.Lock()
		f.counts++
		f.mu.Unlock()
		// One token per 4 bytes of text, at least one per message.
		total := 0
		for _, m := range body["messages"].([]any) {
			for _, block := range m.(map[string]any)["content"].([]any) {
				total += 1 + len(block.(map[string]any)["text"].(string))/4
			}
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"input_tokens":%d}`, total)
	})
	mux.HandleFunc("POST /v1/messages", func(w http.ResponseWriter, r *http.Request) {
		f.record(r, "messages", r.Body)
		if f.failWith != "" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprintf(w, `{"type":"error","error":{"type":"invalid_request_error","message":%q}}`, f.failWith)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, f.stream)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return f, server
}

func (f *fake) record(r *http.Request, name string, body io.Reader) map[string]any {
	var decoded map[string]any
	if body != nil {
		raw, _ := io.ReadAll(body)
		json.Unmarshal(raw, &decoded)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bodies[name] = append(f.bodies[name], decoded)
	f.keys = append(f.keys, r.Header.Get("Authorization"))
	return decoded
}

func (f *fake) last(name string) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	list := f.bodies[name]
	if len(list) == 0 {
		return nil
	}
	return list[len(list)-1]
}

func sse(events ...string) string {
	var b strings.Builder
	for _, e := range events {
		var head struct {
			Type string `json:"type"`
		}
		json.Unmarshal([]byte(e), &head)
		fmt.Fprintf(&b, "event: %s\ndata: %s\n\n", head.Type, e)
	}
	return b.String()
}

func answer(stopReason string, texts ...string) string {
	events := []string{
		`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-test","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":20,"cache_read_input_tokens":5,"output_tokens":1}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"hmm"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`,
	}
	for _, text := range texts {
		events = append(events, fmt.Sprintf(`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":%q}}`, text))
	}
	details := "null"
	if stopReason == "refusal" {
		details = `{"type":"refusal","category":"cyber","explanation":"declined"}`
	}
	events = append(events,
		`{"type":"content_block_stop","index":1}`,
		fmt.Sprintf(`{"type":"message_delta","delta":{"stop_reason":%q,"stop_sequence":null,"stop_details":%s},"usage":{"output_tokens":7}}`, stopReason, details),
		`{"type":"message_stop"}`)
	return sse(events...)
}

func generator(server *httptest.Server, cfg config.Endpoint) *Generator {
	cfg.BaseURL = server.URL + "/v1"
	if cfg.Model == "" {
		cfg.Model = "claude-test"
	}
	cfg.APIKey = "test-key"
	return NewGenerator(cfg, server.Client())
}

func TestStream(t *testing.T) {
	f, server := newFake(t)
	f.stream = answer("end_turn", "Bon", "jour [1].")
	g := generator(server, config.Endpoint{ExtraBody: map[string]any{
		"output_config": map[string]any{"effort": "low", "format": "ignored"},
		"model":         "not-this-one",
		"metadata":      map[string]any{"user_id": "u1"},
	}})
	var deltas []llm.Delta
	result, err := g.Stream(context.Background(), llm.ChatRequest{
		Messages: []llm.Message{
			{Role: "system", Content: "sys"},
			{Role: "user", Content: "example?"},
			{Role: "assistant", Content: "example."},
			{Role: "user", Content: "question?"},
		},
		JSONSchema: json.RawMessage(`{"type":"object","properties":{"a":{"type":"string"}},"required":["a"],"additionalProperties":false}`),
	}, func(d llm.Delta) { deltas = append(deltas, d) })
	if err != nil {
		t.Fatal(err)
	}
	if result.Content != "Bonjour [1]." || result.Reasoning != "hmm" || result.FinishReason != "stop" {
		t.Fatalf("result = %+v", result)
	}
	if len(deltas) != 3 || deltas[0].Reasoning != "hmm" || deltas[1].Content != "Bon" || result.FirstToken <= 0 {
		t.Fatalf("deltas = %+v", deltas)
	}
	if result.Usage == nil || result.Usage.PromptTokens != 25 || result.Usage.CompletionTokens != 7 {
		t.Fatalf("usage = %+v", result.Usage)
	}

	body := f.last("messages")
	if body["model"] != "claude-test" || body["stream"] != true || body["max_tokens"] != float64(64) {
		t.Fatalf("body = %v (no cap asked: the model's output limit)", body)
	}
	system := body["system"].([]any)
	if len(system) != 1 || system[0].(map[string]any)["text"] != "sys" {
		t.Fatalf("system = %v", system)
	}
	messages := body["messages"].([]any)
	if len(messages) != 3 || messages[1].(map[string]any)["role"] != "assistant" {
		t.Fatalf("messages = %v", messages)
	}
	out := body["output_config"].(map[string]any)
	format := out["format"].(map[string]any)
	if out["effort"] != "low" || format["type"] != "json_schema" || format["schema"] == nil {
		t.Fatalf("output_config = %v: extra_body adds to it, the schema stays", out)
	}
	if body["metadata"].(map[string]any)["user_id"] != "u1" {
		t.Fatalf("extra_body metadata missing: %v", body)
	}
	if _, ok := body["temperature"]; ok {
		t.Fatal("temperature is never sent")
	}
	for _, key := range f.keys {
		if key != "Bearer test-key" {
			t.Fatalf("Authorization = %q", key)
		}
	}

	// A cap within the model's limit is kept; a larger one is lowered to it.
	for _, c := range []struct{ asked, sent int }{{10, 10}, {500, 64}} {
		if _, err := g.Stream(context.Background(), llm.ChatRequest{Messages: []llm.Message{{Role: "user", Content: "q"}}, MaxTokens: c.asked}, nil); err != nil {
			t.Fatal(err)
		}
		if got := f.last("messages")["max_tokens"]; got != float64(c.sent) {
			t.Fatalf("asked %d: sent max_tokens %v, want %d", c.asked, got, c.sent)
		}
		if _, ok := f.last("messages")["output_config"].(map[string]any)["format"]; ok {
			t.Fatal("extra_body's output_config.format is not sent")
		}
	}
	if n := len(f.bodies["models"]); n != 1 {
		t.Fatalf("models read %d times, want once (cached)", n)
	}
}

func TestInfo(t *testing.T) {
	_, server := newFake(t)
	info, err := generator(server, config.Endpoint{}).Info(context.Background())
	if err != nil || info.ContextTokens != 1000 || info.ContextSource != "anthropic /v1/models" || info.Model != "claude-test" {
		t.Fatalf("info = %+v, %v", info, err)
	}
	g := generator(server, config.Endpoint{ContextTokens: 500})
	info, err = g.Info(context.Background())
	if err != nil || info.ContextTokens != 500 || info.ContextSource != "config" {
		t.Fatalf("configured info = %+v, %v", info, err)
	}
	if limit, _ := g.outputCap(0); limit != 64 {
		t.Fatalf("output limit = %d, still read from the Models API", limit)
	}
}

func TestCountTokens(t *testing.T) {
	f, server := newFake(t)
	g := generator(server, config.Endpoint{})
	count, err := g.CountTokens(context.Background(), []llm.Message{
		{Role: "system", Content: "You answer."},
		{Role: "user", Content: "12345678"},
		{Role: "assistant", Content: "abcd"},
	})
	if err != nil || !count.Exact || count.Tokens != 3+2+1 {
		t.Fatalf("count = %+v, %v", count, err)
	}
	body := f.last("count")
	messages := body["messages"].([]any)
	if len(messages) != 3 || messages[2].(map[string]any)["role"] != "user" {
		t.Fatalf("a prompt ending on the assistant is counted with a user turn after it: %v", messages)
	}
	if body["system"].([]any)[0].(map[string]any)["text"] != "You answer." || body["model"] != "claude-test" {
		t.Fatalf("count body = %v", body)
	}
}

func TestTextCounterCalibratesOnce(t *testing.T) {
	f, server := newFake(t)
	text := generator(server, config.Endpoint{}).TextCounter()
	first, err := text.CountTokens(context.Background(), strings.Repeat("a", 400))
	if err != nil || first.Exact || first.Tokens < 100 {
		t.Fatalf("first = %+v, %v", first, err)
	}
	if _, err := text.CountTokens(context.Background(), "b"); err != nil {
		t.Fatal(err)
	}
	if f.counts != 1 {
		t.Fatalf("count_tokens called %d times, want 1 (the calibration)", f.counts)
	}
}

func TestErrors(t *testing.T) {
	f, server := newFake(t)
	g := generator(server, config.Endpoint{})
	f.failWith = "prompt is too long: 1200 tokens > 1000 maximum"
	_, err := g.Stream(context.Background(), llm.ChatRequest{Messages: []llm.Message{{Role: "user", Content: "q"}}}, nil)
	var exceeded *llm.ContextExceededError
	if !errors.As(err, &exceeded) || exceeded.PromptTokens != 1200 || exceeded.ContextTokens != 1000 {
		t.Fatalf("err = %v", err)
	}
	f.failWith = "messages: something else"
	_, err = g.Stream(context.Background(), llm.ChatRequest{Messages: []llm.Message{{Role: "user", Content: "q"}}}, nil)
	var httpErr *llm.HTTPError
	if !errors.As(err, &httpErr) || httpErr.Status != 400 || httpErr.Body != "messages: something else" {
		t.Fatalf("err = %v", err)
	}

	f.failWith = ""
	f.stream = answer("refusal", "No")
	result, err := g.Stream(context.Background(), llm.ChatRequest{Messages: []llm.Message{{Role: "user", Content: "q"}}}, nil)
	if err == nil || !strings.Contains(err.Error(), "cyber") || result.FinishReason != "refusal" {
		t.Fatalf("refusal: %+v, %v", result, err)
	}

	// A stream cut before the end of the message is an error.
	full := answer("end_turn", "Bon")
	f.stream = full[:strings.Index(full, "event: message_delta")]
	if _, err := g.Stream(context.Background(), llm.ChatRequest{Messages: []llm.Message{{Role: "user", Content: "q"}}}, nil); err == nil {
		t.Fatal("a truncated stream must fail")
	}
}

func TestBaseURL(t *testing.T) {
	for raw, want := range map[string]string{
		"https://api.anthropic.com":      "https://api.anthropic.com",
		" https://api.anthropic.com/v1/": "https://api.anthropic.com",
		"http://proxy:8080/anthropic":    "http://proxy:8080/anthropic",
	} {
		if got := BaseURL(raw); got != want {
			t.Errorf("BaseURL(%q) = %q, want %q", raw, got, want)
		}
	}
}
