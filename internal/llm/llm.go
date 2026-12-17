// Package llm defines how bapsearch talks to models, independently of the
// provider. Two roles only:
//
//   - Generator: writes text (streamed), e.g. the answer or a reformulation.
//   - Scorer: decides "does this document answer this need?" as a score;
//     one small model covers every decision by changing the instruction.
//
// Adapters implement these interfaces: openai/ (any OpenAI-compatible
// server), and for the generator anthropic/ (Claude) and gemini/. Sizes are never configured: they come from the context
// window the server reports (ModelInfo) and from token counts.
package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Message is one chat message.
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// ChatRequest is a generation request.
type ChatRequest struct {
	Messages []Message
	// MaxTokens caps the reply. 0 sends no cap: the server may write until
	// its context is full. Callers derive any cap from the context budget.
	MaxTokens int
	// JSONSchema, when set, constrains the reply to this JSON schema.
	JSONSchema json.RawMessage
}

// StatusLoading is reported (once) while the server is loading the model.
const StatusLoading = "loading"

// Delta is a piece of a streamed reply.
type Delta struct {
	Content   string
	Reasoning string
	// Status reports a transient server state such as StatusLoading.
	Status string
}

// Usage is the token accounting returned by the server.
type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
}

// Result is a complete reply.
type Result struct {
	Content      string
	Reasoning    string
	FinishReason string
	Usage        *Usage // nil when the server does not report it
	// FirstToken is the delay from sending the request to the first token
	// (content or reasoning); Duration is the whole request.
	FirstToken time.Duration
	Duration   time.Duration
	// PromptProcessed is how many prompt tokens the server actually read
	// (those its prompt cache did not have) and PromptDuration how long
	// that took, when the server reports it (llama.cpp timings): the
	// server's real reading speed.
	PromptProcessed int
	PromptDuration  time.Duration
}

// ModelInfo describes a served model.
type ModelInfo struct {
	Model         string
	ContextTokens int
	// ContextSource tells where ContextTokens comes from (a server endpoint
	// or "config"), so a surprising value can be traced.
	ContextSource string
}

// ModelOption identifies a model advertised by the configured provider.
type ModelOption struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

var (
	ErrUnknownModel         = errors.New("unknown generator model")
	ErrModelListUnavailable = errors.New("generator model list unavailable")
)

// TokenCount is the size of a prompt.
type TokenCount struct {
	Tokens int
	// Exact is true when the server tokenized the prompt; false for a
	// calibrated estimate (which errs on the high side).
	Exact bool
}

// Generator writes text.
type Generator interface {
	// Stream sends deltas to onDelta (may be nil) as they arrive and returns
	// the full reply.
	Stream(ctx context.Context, req ChatRequest, onDelta func(Delta)) (Result, error)
	// Info reports the model and its real context window.
	Info(ctx context.Context) (ModelInfo, error)
	// CountTokens sizes a prompt as the server will see it.
	CountTokens(ctx context.Context, messages []Message) (TokenCount, error)
}

// ScoreRequest asks how well each document answers the query.
type ScoreRequest struct {
	// Instruction states the decision, e.g. "Does this passage answer part
	// of the user's question?". Optional.
	Instruction string
	Query       string
	Documents   []string
}

// Scorer turns decisions into scores (higher = more relevant). Scores are
// comparable within one call only.
type Scorer interface {
	Score(ctx context.Context, req ScoreRequest) ([]float64, error)
	// Info reports the effective input limit: the most tokens one
	// query+document pair may have.
	Info(ctx context.Context) (ModelInfo, error)
	// CountTokens sizes a text with the scorer's own tokenizer.
	CountTokens(ctx context.Context, text string) (TokenCount, error)
	// PassageBudget is the most tokens a document may have to be scored
	// against this instruction and query: the input limit minus the query
	// and the pair's fixed overhead (special tokens).
	PassageBudget(ctx context.Context, instruction, query string) (TokenCount, error)
}

// Judgement is a yes/no decision by a generator.
type Judgement struct {
	// Yes is the probability that the answer is yes, in [0, 1].
	Yes float64
	// FromLogprobs is true when Yes comes from the token probabilities; false
	// when the server gave none and Yes is 1 or 0 from the answer text (0.5
	// when the answer was neither).
	FromLogprobs bool
	// Answer is the token the model wrote.
	Answer string
	// PromptTokens as reported by the server (0 when not reported).
	PromptTokens int
}

// Judge asks a generator a yes/no question and reads its first token.
type Judge interface {
	Judge(ctx context.Context, messages []Message) (Judgement, error)
	// Slots is how many requests the server runs at once (0: unknown).
	Slots(ctx context.Context) int
}

// ErrContextUnknown means the server does not report its context window and
// none is configured. Callers must not guess.
var ErrContextUnknown = errors.New("context window unknown: the server does not report it; set context_tokens for this model")

// ErrNotCalibrated means no exact tokenizer is available and no reply has
// reported token usage yet.
var ErrNotCalibrated = errors.New("token count unavailable: no tokenizer endpoint and no usage reported yet")

// ContextExceededError is returned when a prompt does not fit the context.
type ContextExceededError struct {
	PromptTokens  int // 0 when the server did not say
	ContextTokens int // 0 when the server did not say
	Message       string
}

func (e *ContextExceededError) Error() string {
	return fmt.Sprintf("prompt exceeds the context window (prompt %d tokens, context %d): %s", e.PromptTokens, e.ContextTokens, e.Message)
}

// HTTPError is a non-success answer from a model server.
type HTTPError struct {
	Status int
	Body   string
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("model server returned HTTP %d: %s", e.Status, e.Body)
}
