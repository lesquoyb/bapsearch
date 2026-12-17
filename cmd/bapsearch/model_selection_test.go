package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lesquoyb/bapsearch/internal/agent"
	"github.com/lesquoyb/bapsearch/internal/api"
	"github.com/lesquoyb/bapsearch/internal/config"
	"github.com/lesquoyb/bapsearch/internal/events"
	"github.com/lesquoyb/bapsearch/internal/runs"
	"github.com/lesquoyb/bapsearch/internal/store"
)

func TestSearchSelectsGeneratorWithoutChangingReranker(t *testing.T) {
	var reranks atomic.Int32
	var catalogOffline atomic.Bool
	var ollamaLoads atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/search":
			json.NewEncoder(w).Encode(map[string]any{"results": []map[string]string{{
				"url": "http://" + r.Host + "/guide", "title": "Backup guide", "content": "How to verify a backup",
			}}})
		case "/guide":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			io.WriteString(w, `<html><head><title>Backup guide</title></head><body><article><h1>Backup guide</h1><p>`+
				strings.Repeat("Test your backups by restoring them in a separate directory and comparing the restored files. ", 6)+`</p></article></body></html>`)
		case "/v1/models":
			if catalogOffline.Load() {
				http.Error(w, "catalog offline", http.StatusServiceUnavailable)
				return
			}
			io.WriteString(w, `{"data":[{"id":"alternate"},{"id":"default"}]}`)
		case "/api/ps":
			if ollamaLoads.Load() > 0 {
				io.WriteString(w, `{"models":[{"name":"alternate:latest","context_length":8192}]}`)
			} else {
				io.WriteString(w, `{"models":[]}`)
			}
		case "/api/show":
			io.WriteString(w, `{"capabilities":["completion"]}`)
		case "/api/generate":
			var input struct{ Model, Prompt string }
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil || input.Model != "alternate" || input.Prompt != "" {
				t.Errorf("unexpected Ollama preload: %+v, %v", input, err)
			}
			ollamaLoads.Add(1)
			io.WriteString(w, `{"done":true,"done_reason":"load"}`)
		case "/apply-template":
			io.WriteString(w, `{"prompt":"prompt"}`)
		case "/tokenize":
			io.WriteString(w, `{"tokens":[1,2,3]}`)
		case "/v1/rerank":
			var input struct {
				Model     string   `json:"model"`
				Documents []string `json:"documents"`
			}
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil || input.Model != "scorer" {
				t.Errorf("unexpected reranker input: %+v, %v", input, err)
			}
			reranks.Add(1)
			results := make([]map[string]any, len(input.Documents))
			for i := range input.Documents {
				results[i] = map[string]any{"index": i, "relevance_score": 0.99}
			}
			json.NewEncoder(w).Encode(map[string]any{"results": results})
		case "/v1/chat/completions":
			var input struct {
				Model  string `json:"model"`
				Effort string `json:"reasoning_effort"`
			}
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				t.Errorf("decode generator request: %v", err)
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n", strings.TrimSpace(input.Model+" [1] "+input.Effort))
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	cfg := config.Defaults()
	cfg.Search.SearXNGURL = upstream.URL
	cfg.Search.Engines = []string{"test"}
	cfg.Search.Reformulate = "off"
	cfg.Read.AllowPrivate = true
	cfg.Read.Extractor = "readability"
	cfg.Answer.Coverage = "off"
	cfg.Models.Generator.BaseURL, cfg.Models.Generator.Model = upstream.URL+"/v1", "default"
	cfg.Models.Generator.ContextTokens = 4096
	cfg.Models.Scorer.BaseURL, cfg.Models.Scorer.Model = upstream.URL+"/v1", "scorer"
	cfg.Models.Scorer.ContextTokens = 1024
	a, err := buildApp(cfg)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	bus := events.NewBus(st, nil)
	manager := runs.NewManager(bus, st, nil)
	defer manager.Shutdown(context.Background())
	server := api.New(bus, manager, nil)
	defaults, err := loadGenerationDefaults(dir, cfg.Models.Generator, a)
	if err != nil {
		t.Fatal(err)
	}
	a.defaultApp = defaults.currentApp
	server.EnableGenerationAdmin(api.GenerationAdmin{
		Users: []string{"alice"}, ConfiguredModel: a.model, Efforts: defaults.efforts,
		Current: defaults.currentSettings, Update: defaults.update,
	})
	server.EnableSearch(a.searchStarter(manager))
	server.EnableModels(func() string { return a.currentDefault().model }, a.models)
	auth := api.Auth{UserHeader: "Remote-User", Trusted: []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}}
	handler := auth.Wrap(server.Handler())
	request := func(method, path, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Remote-User", "alice")
		r.Header.Set("Content-Type", "application/json")
		handler.ServeHTTP(w, r)
		return w
	}
	if w := request(http.MethodGet, "/api/models", ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"default":"default","models":[{"id":"alternate"},{"id":"default"}],"available":true`) {
		t.Fatalf("catalog: %d %s", w.Code, w.Body)
	}
	if w := request(http.MethodPost, "/api/search", `{"query":"backup","model":"removed"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("removed model: %d %s", w.Code, w.Body)
	}

	start := func(body string) string {
		t.Helper()
		w := request(http.MethodPost, "/api/search", body)
		var response struct {
			ID string `json:"run_id"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || w.Code != http.StatusAccepted || response.ID == "" {
			t.Fatalf("starting search: %d %s", w.Code, w.Body)
		}
		return response.ID
	}
	verify := func(id, model, effort string, contextTokens int) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		cursor, err := bus.Subscribe(ctx, id, 0)
		if err != nil {
			t.Fatal(err)
		}
		var started, answer bool
		for {
			batch, err := cursor.Next(ctx)
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, ev := range batch {
				switch ev.Type {
				case "run.started":
					started = strings.Contains(string(ev.Data), fmt.Sprintf(`"model":%q`, model))
				case "budget":
					if !strings.Contains(string(ev.Data), fmt.Sprintf(`"context_tokens":%d`, contextTokens)) {
						t.Errorf("wrong context for %s: %s", model, ev.Data)
					}
				case "answer.done":
					var done agent.AnswerDone
					if err := json.Unmarshal(ev.Data, &done); err != nil {
						t.Fatal(err)
					}
					answer = done.Text == strings.TrimSpace(model+" [1] "+effort)
				case "run.failed":
					t.Fatalf("run failed: %s", ev.Data)
				}
			}
		}
		if !started || !answer {
			t.Fatalf("model %q: started with model=%v, answered with model=%v", model, started, answer)
		}
	}
	chosen := start(`{"query":"backup","answer":true,"model":"alternate"}`)
	defaultRun := start(`{"query":"backup","answer":true}`)
	verify(chosen, "alternate", "", 8192)
	verify(defaultRun, "default", "", 4096)
	if reranks.Load() < 2 {
		t.Fatalf("expected both runs to use the scorer, got %d calls", reranks.Load())
	}
	if ollamaLoads.Load() != 1 {
		t.Fatalf("expected one promptless preload of the cold model, got %d", ollamaLoads.Load())
	}
	put := func(body string) *httptest.ResponseRecorder {
		return request(http.MethodPut, "/api/admin/generation", body)
	}
	if w := put(`{"model":"removed","reasoning_effort":"low"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("unknown default: %d %s", w.Code, w.Body)
	}
	if w := put(`{"model":"alternate","reasoning_effort":"invalid"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("invalid effort: %d %s", w.Code, w.Body)
	}
	if w := put(`{"model":"alternate","reasoning_effort":"low"}`); w.Code != http.StatusOK {
		t.Fatalf("save defaults: %d %s", w.Code, w.Body)
	}
	catalogOffline.Store(true)
	if w := request(http.MethodGet, "/api/models", ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"default":"alternate","models":[],"available":false,"can_admin":true`) {
		t.Fatalf("unavailable catalog: %d %s", w.Code, w.Body)
	}
	verify(start(`{"query":"backup","answer":true}`), "alternate", "low", 8192)
	verify(start(`{"query":"backup","answer":true,"model":"default"}`), "default", "", 4096)

	reloaded, err := loadGenerationDefaults(dir, cfg.Models.Generator, a)
	if err != nil || reloaded.currentApp().model != "alternate" || reloaded.currentSettings().ReasoningEffort != "low" {
		t.Fatalf("read persisted defaults: %v", err)
	}
	if w := put(`{"model":"","reasoning_effort":""}`); w.Code != http.StatusOK {
		t.Fatalf("reset defaults: %d %s", w.Code, w.Body)
	}
	verify(start(`{"query":"backup","answer":true}`), "default", "", 4096)
}
