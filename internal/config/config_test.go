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
	if cfg.Server.Addr != ":8080" || cfg.Server.DataDir != "data" {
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
