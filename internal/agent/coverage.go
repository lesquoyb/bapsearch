package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/lesquoyb/bapsearch/internal/llm"
)

// CoveragePrompt asks whether an answer answers its question (§ 8).
const CoveragePrompt = `You check whether an answer answers a question.
Reply in JSON: "answered" is "yes" if the answer fully answers the question, "partly" if it answers only part of it, "no" if it does not (for instance when it says the sources do not tell); "missing" says briefly what is not answered (empty when answered is "yes").`

var coverageSchema = json.RawMessage(`{"type":"object","properties":{"answered":{"type":"string","enum":["yes","partly","no"]},"missing":{"type":"string"}},"required":["answered","missing"],"additionalProperties":false}`)

// CheckCoverage asks the generator whether answer answers question.
func (a *Agent) CheckCoverage(ctx context.Context, question, answer string) (CoverageChecked, error) {
	start := time.Now()
	messages := []llm.Message{
		{Role: "system", Content: CoveragePrompt},
		{Role: "user", Content: "Question: " + question + "\n\nAnswer:\n" + answer},
	}
	result, err := a.gen.Stream(ctx, llm.ChatRequest{Messages: messages, JSONSchema: coverageSchema}, nil)
	if err != nil {
		return CoverageChecked{}, err
	}
	a.observe(result)
	var out struct {
		Answered string `json:"answered"`
		Missing  string `json:"missing"`
	}
	if err := json.Unmarshal([]byte(result.Content), &out); err != nil {
		return CoverageChecked{}, fmt.Errorf("coverage: reply is not the JSON asked for: %w (%q)", err, result.Content)
	}
	switch out.Answered {
	case "yes", "partly", "no":
	default:
		return CoverageChecked{}, fmt.Errorf("coverage: unexpected answered value %q", out.Answered)
	}
	return CoverageChecked{Answered: out.Answered, Missing: out.Missing, By: "generator", DurationMS: time.Since(start).Milliseconds()}, nil
}
