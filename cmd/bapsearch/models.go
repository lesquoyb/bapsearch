package main

import (
	"context"
	"maps"

	"github.com/lesquoyb/bapsearch/internal/config"
	"github.com/lesquoyb/bapsearch/internal/llm"
	"github.com/lesquoyb/bapsearch/internal/llm/anthropic"
	"github.com/lesquoyb/bapsearch/internal/llm/gemini"
	"github.com/lesquoyb/bapsearch/internal/llm/openai"
	"github.com/lesquoyb/bapsearch/internal/passages"
)

func reasoningEfforts(provider string) []string {
	switch provider {
	case "anthropic":
		return []string{"low", "medium", "high", "xhigh", "max"}
	case "gemini":
		return []string{"none", "low", "medium", "high"}
	default:
		return []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}
	}
}

func configuredReasoningEffort(endpoint config.Endpoint) string {
	if endpoint.Provider == "anthropic" {
		output, _ := endpoint.ExtraBody["output_config"].(map[string]any)
		effort, _ := output["effort"].(string)
		return effort
	}
	effort, _ := endpoint.ExtraBody["reasoning_effort"].(string)
	return effort
}

func setReasoningEffort(endpoint *config.Endpoint, effort string) {
	extra := make(map[string]any, len(endpoint.ExtraBody)+1)
	maps.Copy(extra, endpoint.ExtraBody)
	if endpoint.Provider == "anthropic" {
		base, _ := extra["output_config"].(map[string]any)
		output := make(map[string]any, len(base)+1)
		maps.Copy(output, base)
		output["effort"] = effort
		extra["output_config"] = output
	} else {
		extra["reasoning_effort"] = effort
	}
	endpoint.ExtraBody = extra
}

// generatorModel is the configured generator, as each part uses it.
type generatorModel struct {
	llm.Generator
	ListModels func(context.Context) ([]llm.ModelOption, error)
	// Text counts bare text with the generator's tokenizer.
	Text passages.Counter
	// Judge is nil when the provider cannot answer yes/no with
	// probabilities (anthropic).
	Judge llm.Judge
}

// newGenerator builds the adapter of the generator's provider.
func newGenerator(endpoint config.Endpoint) generatorModel {
	switch endpoint.Provider {
	case "anthropic":
		g := anthropic.NewGenerator(endpoint, nil)
		return generatorModel{Generator: g, ListModels: g.ListModels, Text: g.TextCounter()}
	case "gemini":
		g := gemini.NewGenerator(endpoint, nil)
		return generatorModel{Generator: g, ListModels: g.ListModels, Text: g.TextCounter(), Judge: g}
	}
	g := openai.NewGenerator(endpoint, nil)
	return generatorModel{Generator: g, ListModels: g.ListModels, Text: g.TextCounter(), Judge: g}
}
