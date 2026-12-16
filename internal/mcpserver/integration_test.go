package mcpserver

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestRealServer talks to a running `bapsearch serve` over Streamable HTTP,
// as Claude Code would. Set BAPSEARCH_TEST_MCP_URL (e.g.
// http://127.0.0.1:8080/mcp) to run it.
func TestRealServer(t *testing.T) {
	endpoint := os.Getenv("BAPSEARCH_TEST_MCP_URL")
	if endpoint == "" {
		t.Skip("BAPSEARCH_TEST_MCP_URL not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "bapsearch-test", Version: "0"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: endpoint}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()

	tools, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tool := range tools.Tools {
		names[tool.Name] = true
	}
	for _, want := range []string{"search", "read_page", "find_passages"} {
		if !names[want] {
			t.Fatalf("tool %s missing: %v", want, names)
		}
	}

	query := os.Getenv("BAPSEARCH_TEST_MCP_QUERY")
	if query == "" {
		query = "Quelle est la capitale de l'Australie ?"
	}
	start := time.Now()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "search", Arguments: map[string]any{"query": query}})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("search failed: %+v", result.Content)
	}
	raw, _ := json.Marshal(result.StructuredContent)
	var out SearchOutput
	json.Unmarshal(raw, &out)
	t.Logf("search in %s: run %s, %d results, %d pages read, %d failed, %d passages (+%d more, %d unrefined)",
		time.Since(start).Round(time.Millisecond), out.RunID, len(out.Results), out.PagesRead, len(out.PagesFailed),
		len(out.Passages), out.MorePassages, out.Unrefined)
	for i, p := range out.Passages {
		if i == 3 {
			break
		}
		text := []rune(p.Text)
		if len(text) > 160 {
			text = text[:160]
		}
		t.Logf("  %d. [%s %.3f] %s\n     %s", i+1, p.RankedBy, p.Score, p.URL, string(text))
	}
	if len(out.Passages) == 0 {
		t.Fatal("no passage")
	}

	result, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "find_passages", Arguments: map[string]any{"url": out.Passages[0].URL, "query": query, "limit": 2}})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("find_passages failed: %+v", result.Content)
	}
}
