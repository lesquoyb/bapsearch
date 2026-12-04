package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lesquoyb/bapsearch/internal/engine"
	"github.com/lesquoyb/bapsearch/internal/events"
	"github.com/lesquoyb/bapsearch/internal/runs"
	"github.com/lesquoyb/bapsearch/internal/store"
)

func TestSearchEndpointStartsARun(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	bus := events.NewBus(st, nil)
	manager := runs.NewManager(bus, st, nil)
	defer manager.Shutdown(context.Background())
	api := New(bus, manager, nil)
	var got engine.SearchInput
	api.EnableSearch(func(ctx context.Context, in engine.SearchInput) (string, error) {
		got = in
		return manager.Start(ctx, "search", in, func(ctx context.Context, run *runs.Run) error {
			return run.Emit("results.raw", map[string]int{"n": 1})
		})
	})
	server := httptest.NewServer(api.Handler())
	defer server.Close()

	resp, err := http.Post(server.URL+"/api/search", "application/json", strings.NewReader(`{"query":"tour eiffel","language":"fr"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var body map[string]string
	json.NewDecoder(resp.Body).Decode(&body)
	if resp.StatusCode != http.StatusAccepted || body["run_id"] == "" || resp.Header.Get("Location") != body["events"] {
		t.Fatalf("status %d body %v", resp.StatusCode, body)
	}
	if got.Query != "tour eiffel" || got.Language != "fr" {
		t.Fatalf("input = %+v", got)
	}
	stream := openStream(t, server.URL+body["events"], 0)
	defer stream.close()
	var types []string
	for {
		event, ok := stream.next(t)
		if !ok {
			break
		}
		types = append(types, event.name)
		if events.IsTerminal(event.name) {
			break
		}
	}
	if strings.Join(types, ",") != "run.started,results.raw,run.done" {
		t.Fatalf("events = %v", types)
	}

	for _, bad := range []string{`{"query":"  "}`, `{"q":"x"}`, `not json`} {
		resp, err := http.Post(server.URL+"/api/search", "application/json", strings.NewReader(bad))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s: status %d", bad, resp.StatusCode)
		}
	}
}
