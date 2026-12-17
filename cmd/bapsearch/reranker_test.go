package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/lesquoyb/bapsearch/internal/api"
	"github.com/lesquoyb/bapsearch/internal/config"
)

func TestRerankerAdminChangesModelsAtRuntime(t *testing.T) {
	const alternate = "example/good:Q4_K_M"
	const broken = "example/invalid:Q4_K_M"
	seenDownload := make(chan string, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input struct{ Model string }
		if r.Method == http.MethodPost {
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				t.Error(err)
			}
		}
		switch {
		case r.URL.Path == "/models" && r.Method == http.MethodGet:
			io.WriteString(w, `{"data":[{"id":"`+alternate+`","status":{"value":"unloaded"}},{"id":"`+broken+`","status":{"value":"unloaded"}},{"id":"example/pending:Q4_K_M","status":{"value":"downloading","progress":{"private-source":{"done":20,"total":40}}}}]}`)
		case r.URL.Path == "/models" && r.Method == http.MethodPost:
			seenDownload <- input.Model
			io.WriteString(w, `{"success":true}`)
		case r.URL.Path == "/models/load":
			io.WriteString(w, `{"success":true}`)
		case r.URL.Path == "/v1/rerank" && input.Model == broken:
			http.Error(w, "unsupported model", http.StatusBadRequest)
		case r.URL.Path == "/v1/rerank" && input.Model == alternate:
			io.WriteString(w, `{"results":[{"index":0,"relevance_score":0.9}]}`)
		case r.URL.Path == "/props" && r.URL.Query().Get("model") == alternate:
			io.WriteString(w, `{"default_generation_settings":{"n_ctx":1024}}`)
		case r.URL.Path == "/tokenize" && input.Model == alternate:
			io.WriteString(w, `{"tokens":[1,2]}`)
		case r.URL.Path == "/v1/models":
			io.WriteString(w, `{"data":[{"id":"another-generator"},{"id":"`+alternate+`"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	cfg := config.Defaults()
	cfg.Server.DataDir = t.TempDir()
	cfg.Models.Generator.BaseURL, cfg.Models.Generator.Model = upstream.URL+"/v1", "deployment-generator"
	cfg.Models.Scorer.BaseURL, cfg.Models.Scorer.Model = upstream.URL+"/v1", "original-reranker"
	a, err := buildApp(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defaults, err := loadGenerationDefaults(cfg.Server.DataDir, cfg.Models.Generator, a)
	if err != nil {
		t.Fatal(err)
	}
	a.defaultApp = defaults.currentApp
	if err := defaults.update(context.Background(), api.GenerationSettings{Model: "another-generator"}); err != nil {
		t.Fatal(err)
	}
	reranker := newRuntimeReranker(cfg)
	server := api.New(nil, nil, nil)
	server.EnableGenerationAdmin(api.GenerationAdmin{Users: []string{"alice"}})
	server.EnableRerankerAdmin(reranker.router, func() string { return a.currentDefault().scorerModel }, func(ctx context.Context, id string) error {
		return reranker.activate(ctx, defaults, id)
	})
	handler := api.Auth{UserHeader: "Remote-User", Trusted: []netip.Prefix{netip.MustParsePrefix("192.0.2.1/32")}}.Wrap(server.Handler())
	request := func(method, path, user, model string, status int) string {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest(method, "/api/admin/reranker"+path, strings.NewReader(`{"model":"`+model+`"}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Remote-User", user)
		handler.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s returned %d, want %d: %s", method, path, w.Code, status, w.Body)
		}
		return w.Body.String()
	}
	request("POST", "/download", "bob", alternate, http.StatusForbidden)
	request("POST", "/download", "alice", "https://example.com/file", http.StatusBadRequest)
	request("POST", "/download", "alice", alternate, http.StatusAccepted)
	if got := <-seenDownload; got != alternate {
		t.Fatalf("router received model %q", got)
	}
	catalog := request("GET", "", "alice", "", http.StatusOK)
	if !strings.Contains(catalog, `"done":20,"total":40`) || strings.Contains(catalog, "private-source") {
		t.Fatalf("unexpected catalog: %s", catalog)
	}
	request("POST", "/activate", "alice", "example/pending:Q4_K_M", http.StatusConflict)
	request("POST", "/activate", "alice", alternate, http.StatusNoContent)
	if current := a.currentDefault(); current.scorerModel != alternate || current.model != "another-generator" {
		t.Fatalf("unexpected active selection: %q, %q", current.model, current.scorerModel)
	}
	explicit, err := a.forModel(context.Background(), "deployment-generator")
	if err != nil || explicit.scorerModel != alternate {
		t.Fatalf("explicit generation model did not use active reranker: %v", err)
	}
	request("POST", "/activate", "alice", broken, http.StatusUnprocessableEntity)
	if got, err := newRuntimeReranker(cfg).restore(); err != nil || got != alternate || a.currentDefault().scorerModel != alternate {
		t.Fatalf("active selection changed after failed activation: %q, %v", got, err)
	}
}
