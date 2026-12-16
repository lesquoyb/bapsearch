package openai

import (
	"context"
	"errors"
	"math"
	"net/http"
	"strings"
	"unicode"

	"github.com/lesquoyb/bapsearch/internal/llm"
)

var _ llm.Judge = (*Generator)(nil)

// topLogprobs is the most alternatives the OpenAI API returns per token.
const topLogprobs = 20

type tokenLogprob struct {
	Token   string  `json:"token"`
	Logprob float64 `json:"logprob"`
}

type judgeResponse struct {
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
		Logprobs *struct {
			Content []struct {
				tokenLogprob
				TopLogprobs []tokenLogprob `json:"top_logprobs"`
			} `json:"content"`
		} `json:"logprobs"`
	} `json:"choices"`
	Usage *llm.Usage `json:"usage"`
}

// Judge implements llm.Judge: one token, temperature 0, and the probability
// mass of "yes" against "no" among the first token's alternatives.
func (g *Generator) Judge(ctx context.Context, messages []llm.Message) (llm.Judgement, error) {
	payload := g.body(map[string]any{
		"messages":     messages,
		"max_tokens":   1,
		"temperature":  0,
		"logprobs":     true,
		"top_logprobs": topLogprobs,
	})
	var resp judgeResponse
	if err := g.doJSON(ctx, http.MethodPost, g.base+"/chat/completions", payload, &resp); err != nil {
		var exceeded *llm.ContextExceededError
		if errors.As(err, &exceeded) && exceeded.ContextTokens > 0 {
			g.learnContext(exceeded.ContextTokens, "server error message")
		}
		return llm.Judgement{}, err
	}
	if len(resp.Choices) == 0 {
		return llm.Judgement{}, errors.New("judge: the server returned no choice")
	}
	choice := resp.Choices[0]
	judgement := llm.Judgement{Answer: choice.Message.Content}
	if resp.Usage != nil {
		judgement.PromptTokens = resp.Usage.PromptTokens
		g.calibrator.Observe(llm.MessageChars(messages), resp.Usage.PromptTokens)
	}
	if choice.Logprobs != nil && len(choice.Logprobs.Content) > 0 {
		first := choice.Logprobs.Content[0]
		alternatives := append([]tokenLogprob{first.tokenLogprob}, first.TopLogprobs...)
		var yes, no float64
		seen := map[string]bool{}
		for _, alt := range alternatives {
			if seen[alt.Token] {
				continue
			}
			seen[alt.Token] = true
			switch answerWord(alt.Token) {
			case "yes":
				yes += math.Exp(alt.Logprob)
			case "no":
				no += math.Exp(alt.Logprob)
			}
		}
		if yes+no > 0 {
			judgement.Yes, judgement.FromLogprobs = yes/(yes+no), true
			return judgement, nil
		}
	}
	switch answerWord(choice.Message.Content) {
	case "yes":
		judgement.Yes = 1
	case "no":
		judgement.Yes = 0
	default:
		judgement.Yes = 0.5
	}
	return judgement, nil
}

// answerWord maps a token to "yes", "no" or "" (English or French, any
// case, surrounding spaces and punctuation ignored).
func answerWord(token string) string {
	word := strings.ToLower(strings.TrimFunc(token, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsPunct(r)
	}))
	switch word {
	case "yes", "oui":
		return "yes"
	case "no", "non":
		return "no"
	}
	return ""
}
