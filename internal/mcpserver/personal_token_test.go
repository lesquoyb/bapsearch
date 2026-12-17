package mcpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/lesquoyb/bapsearch/internal/api"
	"github.com/lesquoyb/bapsearch/internal/engine"
	"github.com/lesquoyb/bapsearch/internal/events"
	"github.com/lesquoyb/bapsearch/internal/runs"
	"github.com/lesquoyb/bapsearch/internal/store"
)

func TestPersonalMCPTokenLifecycle(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	bus := events.NewBus(st, nil)
	manager := runs.NewManager(bus, st, nil)
	defer manager.Shutdown(ctx)

	server := api.New(bus, manager, nil)
	server.EnableMCPTokens(st)
	server.Mux().Handle("/mcp", Handler(New(Deps{
		Bus: bus, Cancel: manager.Cancel,
		Start: func(ctx context.Context, in engine.SearchInput) (string, error) {
			return manager.Start(ctx, "search", in, func(context.Context, *runs.Run) error { return nil })
		},
	}, "test")))
	auth := api.Auth{
		UserHeader: "Remote-User", Trusted: []netip.Prefix{netip.MustParsePrefix("192.0.2.1/32")},
		MCPAccounts: st.LookupMCPToken, MCPToken: "old-instance-token",
	}.Wrap(server.Handler())

	request := func(method, path, body string, headers map[string]string, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		for key, value := range headers {
			r.Header.Set(key, value)
		}
		w := httptest.NewRecorder()
		auth.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s returned %d, want %d", method, path, w.Code, status)
		}
		return w
	}

	const accountRoute = "/api/account/mcp-token"
	create := func(user string) string {
		t.Helper()
		rec := request("POST", accountRoute, "{}", map[string]string{
			"Remote-User": user, "Content-Type": "application/json", "Sec-Fetch-Site": "same-origin",
		}, http.StatusCreated)
		var issued struct{ Token string }
		if err := json.Unmarshal(rec.Body.Bytes(), &issued); err != nil || issued.Token == "" || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("invalid token creation response: %v", err)
		}
		return issued.Token
	}
	alice := create("alice")
	bob := create("bob")
	metadata := request("GET", accountRoute, "", map[string]string{"Remote-User": "alice"}, http.StatusOK)
	if !strings.Contains(metadata.Body.String(), "issued_at") || strings.Contains(metadata.Body.String(), "bap_mcp_") {
		t.Fatal("account status must expose metadata only")
	}
	request("GET", accountRoute, "", map[string]string{"Authorization": "Bearer " + alice}, http.StatusUnauthorized)
	request("POST", accountRoute, "{}", map[string]string{
		"Remote-User": "alice", "Content-Type": "application/json",
	}, http.StatusConflict)
	request("DELETE", accountRoute, "", map[string]string{
		"Remote-User": "alice", "Sec-Fetch-Site": "cross-site",
	}, http.StatusForbidden)

	mcpRequest := func(method, token, sessionID, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		return request(method, "/mcp", body, map[string]string{
			"Authorization": "Bearer " + token, "Mcp-Session-Id": sessionID, "MCP-Protocol-Version": "2025-11-25",
			"Accept": "application/json, text/event-stream", "Content-Type": "application/json",
		}, status)
	}
	const initialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`
	const initialized = `{"jsonrpc":"2.0","method":"notifications/initialized"}`
	const search = `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"search","arguments":{"query":"test"}}}`
	const tools = `{"jsonrpc":"2.0","id":3,"method":"tools/list"}`
	mcpRequest("POST", "old-instance-token", "", initialize, http.StatusUnauthorized)
	session := mcpRequest("POST", alice, "", initialize, http.StatusOK).Header().Get("Mcp-Session-Id")
	if session == "" {
		t.Fatal("MCP initialize did not return a session")
	}
	mcpRequest("POST", alice, session, initialized, http.StatusAccepted)
	mcpRequest("POST", bob, session, tools, http.StatusForbidden)
	mcpRequest("POST", alice, session, search, http.StatusOK)
	for username, want := range map[string]int{"alice": 1, "bob": 0} {
		history, _, err := st.ListRuns(ctx, username, "", 10)
		if err != nil || len(history) != want {
			t.Fatalf("%s history has %d runs, want %d: %v", username, len(history), want, err)
		}
	}

	reopened, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if owner, _, err := reopened.LookupMCPToken(ctx, alice); err != nil || owner != "alice" {
		t.Fatalf("token did not survive reopening: %q, %v", owner, err)
	}
	request("DELETE", accountRoute, "", map[string]string{"Remote-User": "alice"}, http.StatusNoContent)
	mcpRequest("POST", alice, session, tools, http.StatusUnauthorized)
	replacement := create("alice")
	if replacement == alice {
		t.Fatal("the replacement token repeated an old secret")
	}
	mcpRequest("POST", replacement, session, tools, http.StatusForbidden)
	mcpRequest("POST", bob, "", initialize, http.StatusOK)
	if err := reopened.RevokeMCPToken(ctx, "bob"); err != nil {
		t.Fatal(err)
	}
	mcpRequest("POST", bob, "", initialize, http.StatusUnauthorized)
}
