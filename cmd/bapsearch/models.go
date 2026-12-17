package main

import (
	"context"

	"github.com/lesquoyb/bapsearch/internal/config"
	"github.com/lesquoyb/bapsearch/internal/llm"
	"github.com/lesquoyb/bapsearch/internal/llm/anthropic"
	"github.com/lesquoyb/bapsearch/internal/llm/gemini"
	"github.com/lesquoyb/bapsearch/internal/llm/openai"
	"github.com/lesquoyb/bapsearch/internal/passages"
)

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
