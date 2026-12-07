package mcpserver

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/lesquoyb/bapsearch/internal/agent"
	"github.com/lesquoyb/bapsearch/internal/engine"
	"github.com/lesquoyb/bapsearch/internal/events"
	"github.com/lesquoyb/bapsearch/internal/research"
	"github.com/lesquoyb/bapsearch/internal/runs"
	"github.com/lesquoyb/bapsearch/internal/store"
)

// answerSetup serves the answer tools on runs that replay fixed events.
func answerSetup(t *testing.T, onProgress func(*mcp.ProgressNotificationClientRequest)) *mcp.ClientSession {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	bus := events.NewBus(st, nil)
	manager := runs.NewManager(bus, st, nil)
	t.Cleanup(func() { manager.Shutdown(context.Background()) })
	answerEvents := func(run *runs.Run) error {
		run.Emit(engine.EventResultsDone, engine.ResultsDone{})
		run.Emit(agent.EventBudget, agent.Budget{Sources: []agent.Source{
			{N: 1, URL: "https://a", Title: "A"}, {N: 2, URL: "https://b", Title: "B", Section: []string{"S"}}}})
		run.Emit(agent.EventAnswerDone, agent.AnswerDone{Text: "Réponse [2].", Cited: []int{2}})
		return run.Emit(agent.EventCoverageChecked, agent.CoverageChecked{Answered: "partly", Missing: "la date"})
	}
	start := func(ctx context.Context, in engine.SearchInput) (string, error) {
		if !in.Answer {
			t.Error("the answer tool must ask for an answer")
		}
		return manager.Start(ctx, "search", in, func(ctx context.Context, run *runs.Run) error {
			if strings.Contains(in.Query, "rien") {
				return run.Emit(agent.EventAnswerNone, agent.AnswerNone{Reason: "no passage was read"})
			}
			return answerEvents(run)
		})
	}
	startResearch := func(ctx context.Context, in research.Input) (string, error) {
		return manager.Start(ctx, "research", in, func(ctx context.Context, run *runs.Run) error {
			run.Emit(research.EventPlan, research.Plan{By: "generator", Subquestions: []research.Subquestion{
				{ID: 1, Question: "Q1", Queries: []string{"q1"}, State: research.StatePending},
				{ID: 2, Question: "Q2", Queries: []string{"q2"}, State: research.StatePending}}})
			run.Emit(research.EventSubquestion, research.Subquestion{ID: 2, Question: "Q2", Queries: []string{"q2", "q2 bis"}, State: research.StateAnswered})
			run.Emit(research.EventDone, research.Done{Stopped: research.StopRounds})
			return answerEvents(run)
		})
	}
	server := New(Deps{Start: start, Research: startResearch, Bus: bus, Cancel: manager.Cancel, Conclude: manager.Conclude, Sources: 3}, "test")
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	ctx := context.Background()
	if _, err := server.Connect(ctx, serverTransport, nil); err != nil {
		t.Fatal(err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, &mcp.ClientOptions{
		ProgressNotificationHandler: func(_ context.Context, req *mcp.ProgressNotificationClientRequest) {
			if onProgress != nil {
				onProgress(req)
			}
		},
	})
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })
	return session
}

func TestAnswerTool(t *testing.T) {
	session := answerSetup(t, nil)
	out, result := call[AnswerOutput](t, session, "answer", map[string]any{"query": "une question"})
	if result.IsError {
		t.Fatalf("answer failed: %+v", result.Content)
	}
	if out.Answer != "Réponse [2]." || len(out.Sources) != 2 || out.Sources[0].Cited || !out.Sources[1].Cited || out.Sources[1].Section[0] != "S" {
		t.Fatalf("out = %+v", out)
	}
	if out.Coverage != "partly" || out.Missing != "la date" || out.Subquestions != nil {
		t.Fatalf("coverage = %+v", out)
	}
	none, _ := call[AnswerOutput](t, session, "answer", map[string]any{"query": "rien"})
	if none.Answer != "" || none.NoAnswer == "" {
		t.Fatalf("no answer = %+v", none)
	}
}

func TestDeepResearchToolReportsProgress(t *testing.T) {
	var mu sync.Mutex
	var messages []string
	session := answerSetup(t, func(req *mcp.ProgressNotificationClientRequest) {
		mu.Lock()
		messages = append(messages, req.Params.Message)
		mu.Unlock()
	})
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "deep_research", Arguments: map[string]any{"query": "Q1 et Q2"},
		Meta: mcp.Meta{"progressToken": "p1"},
	})
	if err != nil || result.IsError {
		t.Fatalf("deep_research: %v %+v", err, result)
	}
	out, _ := call[AnswerOutput](t, session, "deep_research", map[string]any{"query": "Q1 et Q2"})
	if len(out.Subquestions) != 2 || out.Subquestions[1].State != research.StateAnswered || len(out.Subquestions[1].Queries) != 2 || out.Stopped != research.StopRounds {
		t.Fatalf("out = %+v", out)
	}
	if out.Answer == "" || !out.Sources[1].Cited {
		t.Fatalf("answer = %+v", out)
	}
	mu.Lock()
	defer mu.Unlock()
	joined := strings.Join(messages, " | ")
	for _, want := range []string{"2 sub-question(s)", "sub-question 2 answered", "writing the answer", "answer written"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("progress %q lacks %q", joined, want)
		}
	}
}
