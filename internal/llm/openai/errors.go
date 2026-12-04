package openai

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/lesquoyb/bapsearch/internal/llm"
)

// errModelLoading marks a 503 "Loading model" answer, retried with backoff.
var errModelLoading = errors.New("model is loading")

type apiError struct {
	Message string `json:"message"`
	Type    string `json:"type"`
	Code    any    `json:"code"`
	// llama.cpp adds these to exceed_context_size_error.
	PromptTokens  int `json:"n_prompt_tokens"`
	ContextTokens int `json:"n_ctx"`
}

var (
	// vLLM / OpenAI: "maximum context length is 4096 tokens ... you requested 5000 tokens"
	maxContextPattern = regexp.MustCompile(`(?i)maximum context length is (\d+)`)
	requestedPattern  = regexp.MustCompile(`(?i)(?:requested|resulted in) (\d+) tokens`)
	// llama.cpp embeddings/rerank: the whole input must fit one physical
	// batch (-ub), which is often far below the context window.
	physicalBatchPattern = regexp.MustCompile(`(?i)input \((\d+) tokens\) is too large to process.*?batch size: (\d+)`)
	// Hugging Face TEI: "must have less than 512 tokens. Given: 610".
	lessThanPattern = regexp.MustCompile(`(?i)must have less than (\d+) tokens\. Given: (\d+)`)
)

// parseError turns an error answer into a typed error.
func parseError(status int, body []byte) error {
	var envelope struct {
		Error json.RawMessage `json:"error"`
	}
	var detail apiError
	if json.Unmarshal(body, &envelope) == nil && len(envelope.Error) > 0 {
		if json.Unmarshal(envelope.Error, &detail) != nil {
			// Some servers send "error": "message".
			var message string
			if json.Unmarshal(envelope.Error, &message) == nil {
				detail.Message = message
			}
		}
	}
	message := detail.Message
	if message == "" {
		message = strings.TrimSpace(string(body))
	}
	lower := strings.ToLower(message)

	if status == http.StatusServiceUnavailable && strings.Contains(lower, "loading") {
		return errModelLoading
	}
	if match := physicalBatchPattern.FindStringSubmatch(message); match != nil {
		prompt, _ := strconv.Atoi(match[1])
		limit, _ := strconv.Atoi(match[2])
		return &llm.ContextExceededError{PromptTokens: prompt, ContextTokens: limit, Message: message}
	}
	if match := lessThanPattern.FindStringSubmatch(message); match != nil {
		limit, _ := strconv.Atoi(match[1])
		prompt, _ := strconv.Atoi(match[2])
		// "less than N": N-1 tokens is the most that fits.
		return &llm.ContextExceededError{PromptTokens: prompt, ContextTokens: limit - 1, Message: message}
	}
	if detail.Type == "exceed_context_size_error" ||
		strings.Contains(lower, "context size") ||
		strings.Contains(lower, "context length") ||
		strings.Contains(lower, "context window") {
		exceeded := &llm.ContextExceededError{
			PromptTokens:  detail.PromptTokens,
			ContextTokens: detail.ContextTokens,
			Message:       message,
		}
		if exceeded.ContextTokens == 0 {
			if match := maxContextPattern.FindStringSubmatch(message); match != nil {
				exceeded.ContextTokens, _ = strconv.Atoi(match[1])
			}
		}
		if exceeded.PromptTokens == 0 {
			if match := requestedPattern.FindStringSubmatch(message); match != nil {
				exceeded.PromptTokens, _ = strconv.Atoi(match[1])
			}
		}
		return exceeded
	}
	return &llm.HTTPError{Status: status, Body: message}
}
