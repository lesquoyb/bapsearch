package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "bapsearch.toml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadFileAndDefaults(t *testing.T) {
	path := writeFile(t, `
[models.generator]
base_url = "http://localhost:8081/v1"
model = "qwen"
[models.generator.extra_body]
chat_template_kwargs = { enable_thinking = false }
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Addr != "127.0.0.1:8080" || cfg.Server.DataDir != "data" {
		t.Fatalf("server defaults not applied: %+v", cfg.Server)
	}
	if cfg.Models.Generator.Temperature == nil || *cfg.Models.Generator.Temperature != 0.15 {
		t.Fatalf("temperature default not applied")
	}
	kwargs, ok := cfg.Models.Generator.ExtraBody["chat_template_kwargs"].(map[string]any)
	if !ok || kwargs["enable_thinking"] != false {
		t.Fatalf("extra_body not decoded: %#v", cfg.Models.Generator.ExtraBody)
	}
	if cfg.Models.Scorer.Enabled() {
		t.Fatal("scorer should be disabled without base_url")
	}
}

func TestUnknownKeyIsAnError(t *testing.T) {
	path := writeFile(t, `
[models.generator]
base_url = "http://localhost:8081/v1"
max_tokens = 700
`)
	_, err := Load(path)
	if err == nil || !strings.Contains(err.Error(), "max_tokens") {
		t.Fatalf("expected an unknown-key error naming max_tokens, got %v", err)
	}
}

func TestEnvOverridesFile(t *testing.T) {
	path := writeFile(t, `
[models.generator]
base_url = "http://from-file/v1"
`)
	t.Setenv("BAPSEARCH_GENERATOR_URL", "http://from-env/v1")
	t.Setenv("BAPSEARCH_SCORER_URL", "http://scorer/v1")
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Models.Generator.BaseURL != "http://from-env/v1" {
		t.Fatalf("env did not override file: %s", cfg.Models.Generator.BaseURL)
	}
	if !cfg.Models.Scorer.Enabled() {
		t.Fatal("scorer should be enabled from env")
	}
}

func TestMissingFileUsesDefaultsAndEnv(t *testing.T) {
	t.Setenv("BAPSEARCH_GENERATOR_URL", "http://env/v1")
	cfg, err := Load(filepath.Join(t.TempDir(), "absent.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Models.Generator.BaseURL != "http://env/v1" {
		t.Fatalf("got %q", cfg.Models.Generator.BaseURL)
	}
}

func TestGeneratorRequired(t *testing.T) {
	_, err := Load(filepath.Join(t.TempDir(), "absent.toml"))
	if err == nil || !strings.Contains(err.Error(), "generator.base_url") {
		t.Fatalf("expected a missing generator error, got %v", err)
	}
}

func TestReadSection(t *testing.T) {
	path := writeFile(t, `
[read]
sources = 5
deadline = "2500ms"
extractor = "readability"
[search]
engines = ["yandex", "bing"]
[models.generator]
base_url = "http://localhost:8081/v1"
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Read.Sources != 5 || cfg.Read.Deadline.Seconds() != 2.5 || cfg.Read.Extractor != "readability" {
		t.Fatalf("read = %+v", cfg.Read)
	}
	if strings.Join(cfg.Search.Engines, ",") != "yandex,bing" {
		t.Fatalf("engines must be replaced, not appended: %v", cfg.Search.Engines)
	}
	if _, err := Load(writeFile(t, "[read]\ndeadline = \"soon\"\n[models.generator]\nbase_url = \"http://x/v1\"\n")); err == nil {
		t.Fatal("a bad duration must be an error")
	}
}

func TestRankSection(t *testing.T) {
	const generator = "[models.generator]\nbase_url = \"http://localhost:8081/v1\"\n"
	cfg, err := Load(writeFile(t, generator))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Rank.Cheap != "bm25" || cfg.Rank.RefineModel(cfg.Models.Scorer) != "none" {
		t.Fatalf("without a scorer, ranking is BM25 alone: %+v", cfg.Rank)
	}
	cfg, err = Load(writeFile(t, generator+"[models.scorer]\nbase_url = \"http://localhost:8082/v1\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Rank.RefineModel(cfg.Models.Scorer) != "rerank" {
		t.Fatalf("with a scorer, it refines by default: %+v", cfg.Rank)
	}
	cfg, err = Load(writeFile(t, generator+"[rank]\nrefine = \"judge\"\ndeadline = \"1500ms\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Rank.RefineModel(cfg.Models.Scorer) != "judge" || cfg.Rank.Deadline.Seconds() != 1.5 {
		t.Fatalf("rank = %+v", cfg.Rank)
	}
	for _, bad := range []string{"[rank]\nrefine = \"rerank\"\n", "[rank]\nrefine = \"embeddings\"\n", "[rank]\ndeadline = \"-1s\"\n"} {
		if _, err := Load(writeFile(t, generator+bad)); err == nil || !strings.Contains(err.Error(), "rank.") {
			t.Fatalf("%q: want a rank error, got %v", bad, err)
		}
	}
}

func TestEngineWeights(t *testing.T) {
	const generator = "[models.generator]\nbase_url = \"http://localhost:8081/v1\"\n"
	cfg, err := Load(writeFile(t, generator))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Search.Weights["mwmbl"] != 0.5 || len(cfg.Search.Weights) != len(DefaultWeights()) {
		t.Fatalf("default engines come with their weights: %v", cfg.Search.Weights)
	}
	cfg, err = Load(writeFile(t, generator+"[search]\nengines = [\"yandex\", \"bing\"]\n"))
	if err != nil {
		t.Fatalf("own engines must not inherit the default weights: %v", err)
	}
	if len(cfg.Search.Weights) != 0 {
		t.Fatalf("own engines weigh 1 unless weighed: %v", cfg.Search.Weights)
	}
	cfg, err = Load(writeFile(t, generator+"[search.weights]\nbing = 0.2\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Search.Weights) != 1 || cfg.Search.Weights["bing"] != 0.2 {
		t.Fatalf("a file's weights replace the defaults: %v", cfg.Search.Weights)
	}
	if _, err := Load(writeFile(t, generator+"[search.weights]\nqwant = 1\n")); err == nil || !strings.Contains(err.Error(), "qwant") {
		t.Fatalf("a weight for an engine not queried is an error, got %v", err)
	}
}

func TestProviders(t *testing.T) {
	for _, ok := range []string{
		"[models.generator]\nprovider = \"anthropic\"\nbase_url = \"https://api.anthropic.com\"\nmodel = \"claude-opus-5-5\"\n",
		"[models.generator]\nprovider = \"gemini\"\nbase_url = \"https://generativelanguage.googleapis.com/v1beta/openai\"\nmodel = \"gemini-2.5-flash\"\n[rank]\nrefine = \"judge\"\n",
	} {
		if _, err := Load(writeFile(t, ok)); err != nil {
			t.Fatalf("%q: %v", ok, err)
		}
	}
	for bad, want := range map[string]string{
		"[models.generator]\nprovider = \"anthropic\"\nbase_url = \"https://api.anthropic.com\"\n":                                                             "models.generator.model is required",
		"[models.generator]\nprovider = \"cohere\"\nbase_url = \"http://x\"\nmodel = \"m\"\n":                                                                  "not one of openai, anthropic, gemini",
		"[models.generator]\nbase_url = \"http://x/v1\"\n[models.scorer]\nprovider = \"anthropic\"\nbase_url = \"https://api.anthropic.com\"\nmodel = \"m\"\n": "the scorer reranks",
		"[models.generator]\nprovider = \"anthropic\"\nbase_url = \"https://api.anthropic.com\"\nmodel = \"m\"\n[rank]\nrefine = \"judge\"\n":                  "token probabilities",
	} {
		if _, err := Load(writeFile(t, bad)); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%q: want %q, got %v", bad, want, err)
		}
	}
}

func TestEmptyEnvDoesNotWipeTheFile(t *testing.T) {
	path := writeFile(t, "[server]\nmcp_token = \"from-file\"\n[models.generator]\nbase_url = \"http://x/v1\"\napi_key = \"key-from-file\"\n")
	t.Setenv("BAPSEARCH_MCP_TOKEN", "")
	t.Setenv("BAPSEARCH_GENERATOR_API_KEY", " ")
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.MCPToken != "from-file" || cfg.Models.Generator.APIKey != "key-from-file" {
		t.Fatalf("empty variables wiped the file: token %q, key %q", cfg.Server.MCPToken, cfg.Models.Generator.APIKey)
	}
}
