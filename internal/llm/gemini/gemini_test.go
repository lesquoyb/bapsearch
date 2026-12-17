package gemini

import (
	"context"
	"encoding/json"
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

type fake struct {
	mu        sync.Mutex
	noCount   bool // countTokens answers 404
	counts    int
	lastChat  map[string]any
	lastCount map[string]any
	headers   map[string]string // path → the key header it got
}

func TestListModelsUsesGeminiNativeCapabilities(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1beta/models" || r.Header.Get("x-goog-api-key") != "test-key" {
			t.Errorf("unexpected catalog request: %s %s", r.Method, r.URL)
		}
		switch r.URL.Query().Get("pageToken") {
		case "":
			io.WriteString(w, `{"models":[{"name":"models/embed","supportedGenerationMethods":["embedContent"]}],"nextPageToken":"page two"}`)
		case "page two":
			io.WriteString(w, `{"models":[{"name":"models/gemini-chat","displayName":"Gemini Chat","supportedGenerationMethods":["generateContent","countTokens"]}]}`)
		default:
			t.Error("unexpected pagination token")
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()
	models, err := NewGenerator(config.Endpoint{BaseURL: server.URL + "/v1beta/openai", APIKey: "test-key"}, nil).ListModels(context.Background())
	if err != nil || len(models) != 1 || models[0].ID != "gemini-chat" || models[0].Name != "Gemini Chat" {
		t.Fatalf("models = %+v, %v", models, err)
	}
}

func newFake(t *testing.T) (*fake, *httptest.Server) {
	f := &fake{headers: map[string]string{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1beta/models/{model}", func(w http.ResponseWriter, r *http.Request) {
		f.key(r, "models", r.Header.Get("x-goog-api-key"))
		fmt.Fprintf(w, `{"name":"models/%s","inputTokenLimit":2000,"outputTokenLimit":100}`, r.PathValue("model"))
	})
	mux.HandleFunc("POST /v1beta/models/{call}", func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.PathValue("call"), ":countTokens") || f.noCount {
			http.NotFound(w, r)
			return
		}
		f.key(r, "count", r.Header.Get("x-goog-api-key"))
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		total := 0
		for _, c := range body["contents"].([]any) {
			for _, p := range c.(map[string]any)["parts"].([]any) {
				total += 1 + len(p.(map[string]any)["text"].(string))/4
			}
		}
		f.mu.Lock()
		f.counts++
		f.lastCount = body
		f.mu.Unlock()
		fmt.Fprintf(w, `{"totalTokens":%d}`, total)
	})
	mux.HandleFunc("POST /v1beta/openai/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		f.key(r, "chat", r.Header.Get("Authorization"))
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		json.Unmarshal(raw, &body)
		f.mu.Lock()
		f.lastChat = body
		f.mu.Unlock()
		if body["stream"] != true {
			io.WriteString(w, `{"choices":[{"message":{"content":"x"}}],"usage":{"prompt_tokens":90,"completion_tokens":1}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, `data: {"choices":[{"delta":{"content":"Bonjour"}}]}`+"\n\n")
		io.WriteString(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":40,"completion_tokens":2}}`+"\n\n")
		io.WriteString(w, "data: [DONE]\n\n")
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return f, server
}

func (f *fake) key(r *http.Request, name, value string) {
	f.mu.Lock()
	f.headers[name] = value
	f.mu.Unlock()
}

func generator(server *httptest.Server) *Generator {
	return NewGenerator(config.Endpoint{Provider: "gemini", BaseURL: server.URL + "/v1beta/openai/", Model: "gemini-test", APIKey: "k"}, server.Client())
}

func TestInfoAndStream(t *testing.T) {
	f, server := newFake(t)
	g := generator(server)
	info, err := g.Info(context.Background())
	if err != nil || info.ContextTokens != 2000 || info.ContextSource != "gemini models.get" {
		t.Fatalf("info = %+v, %v", info, err)
	}
	result, err := g.Stream(context.Background(), llm.ChatRequest{Messages: []llm.Message{{Role: "user", Content: strings.Repeat("a", 100)}}, MaxTokens: 500}, nil)
	if err != nil || result.Content != "Bonjour" {
		t.Fatalf("stream = %+v, %v", result, err)
	}
	if f.lastChat["max_tokens"] != float64(100) || f.lastChat["model"] != "gemini-test" {
		t.Fatalf("chat body = %v: the cap is kept within the output limit", f.lastChat)
	}
	if f.headers["models"] != "k" || f.headers["chat"] != "Bearer k" {
		t.Fatalf("keys = %v", f.headers)
	}
	// The reply calibrated the text counter: no countTokens needed.
	count, err := g.TextCounter().CountTokens(context.Background(), strings.Repeat("b", 50))
	if err != nil || count.Tokens != 20 || f.counts != 0 {
		t.Fatalf("text count = %+v, %v (countTokens called %d times)", count, err, f.counts)
	}
}

func TestCountTokens(t *testing.T) {
	f, server := newFake(t)
	g := generator(server)
	count, err := g.CountTokens(context.Background(), []llm.Message{
		{Role: "system", Content: "sys."},
		{Role: "user", Content: "12345678"},
		{Role: "assistant", Content: "abcd"},
	})
	if err != nil || !count.Exact || count.Tokens != 2+3+2 {
		t.Fatalf("count = %+v, %v", count, err)
	}
	contents := f.lastCount["contents"].([]any)
	if len(contents) != 3 || contents[2].(map[string]any)["role"] != "model" || f.headers["count"] != "k" {
		t.Fatalf("count body = %v, key %q", f.lastCount, f.headers["count"])
	}
}

func TestCountTokensFallsBack(t *testing.T) {
	f, server := newFake(t)
	f.noCount = true
	g := generator(server)
	count, err := g.CountTokens(context.Background(), []llm.Message{{Role: "user", Content: "hello"}})
	if err != nil || count.Exact || count.Tokens <= 0 {
		t.Fatalf("count = %+v, %v: the calibrated estimate", count, err)
	}
	if g.countSupported.Load() != -1 {
		t.Fatal("native countTokens is not tried again")
	}
}

func TestNativeBase(t *testing.T) {
	for raw, want := range map[string]string{
		"https://generativelanguage.googleapis.com/v1beta/openai/": "https://generativelanguage.googleapis.com/v1beta",
		"https://generativelanguage.googleapis.com/v1beta/openai":  "https://generativelanguage.googleapis.com/v1beta",
	} {
		if got := NativeBase(raw); got != want {
			t.Errorf("NativeBase(%q) = %q, want %q", raw, got, want)
		}
	}
}
