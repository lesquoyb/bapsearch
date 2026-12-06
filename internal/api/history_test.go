package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lesquoyb/bapsearch/internal/events"
	"github.com/lesquoyb/bapsearch/internal/runs"
	"github.com/lesquoyb/bapsearch/internal/store"
)

func TestHistoryAndFeedback(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	bus := events.NewBus(st, nil)
	manager := runs.NewManager(bus, st, nil)
	defer manager.Shutdown(context.Background())
	api := New(bus, manager, nil)
	api.EnableHistory(st)
	server := httptest.NewServer(api.Handler())
	defer server.Close()

	var ids []string
	for range 3 {
		id, err := manager.Start(context.Background(), "search", map[string]string{"query": "q"}, func(context.Context, *runs.Run) error { return nil })
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
		time.Sleep(2 * time.Millisecond) // distinct creation times, hence a known order
	}

	get := func(path string, into any) int {
		t.Helper()
		resp, err := http.Get(server.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if into != nil && resp.StatusCode == http.StatusOK {
			if err := json.NewDecoder(resp.Body).Decode(into); err != nil {
				t.Fatal(err)
			}
		}
		return resp.StatusCode
	}
	var page RunsPage
	if code := get("/api/runs?count=2", &page); code != http.StatusOK || len(page.Runs) != 2 || page.Runs[0].ID != ids[2] || page.After != ids[1] {
		t.Fatalf("first page: %d %+v", code, page)
	}
	page = RunsPage{}
	if code := get("/api/runs?count=2&after="+ids[1], &page); code != http.StatusOK || len(page.Runs) != 1 || page.Runs[0].ID != ids[0] || page.After != "" {
		t.Fatalf("second page: %d %+v", code, page)
	}
	if code := get("/api/runs?after=nope", nil); code != http.StatusBadRequest {
		t.Fatalf("unknown cursor: %d", code)
	}

	post := func(id, body string) int {
		t.Helper()
		resp, err := http.Post(server.URL+"/api/runs/"+id+"/feedback", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	for body, want := range map[string]int{
		`{"target":"answer","value":1}`:                               http.StatusCreated,
		`{"target":"passage","url":"https://a","index":0,"value":-1}`: http.StatusCreated,
		`{"target":"passage","url":"https://a","value":-1}`:           http.StatusBadRequest,
		`{"target":"source","value":1}`:                               http.StatusBadRequest,
		`{"target":"answer","value":5}`:                               http.StatusBadRequest,
		`{"target":"nope","value":1}`:                                 http.StatusBadRequest,
		`{"target":"answer","value":1,"run_id":"other"}`:              http.StatusCreated,
	} {
		if code := post(ids[0], body); code != want {
			t.Errorf("%s: %d, want %d", body, code, want)
		}
	}
	if code := post("nope", `{"target":"answer","value":1}`); code != http.StatusNotFound {
		t.Fatalf("unknown run: %d", code)
	}
	var list []store.Feedback
	if code := get("/api/runs/"+ids[0]+"/feedback", &list); code != http.StatusOK || len(list) != 3 {
		t.Fatalf("feedback: %d %+v", code, list)
	}
	for _, f := range list {
		if f.RunID != ids[0] {
			t.Fatalf("the path decides the run, not the body: %+v", f)
		}
	}
}
