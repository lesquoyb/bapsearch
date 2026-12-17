// Package config loads bapsearch's configuration: one TOML file, overridable
// by a short, explicit list of environment variables.
//
// Every default lives in Defaults() and nowhere else. There are deliberately
// no size knobs (tokens, characters, message counts): every size is derived
// at runtime from the real context window reported by the model server.
package config

import (
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

// Config is the whole configuration.
type Config struct {
	Server ServerConfig `toml:"server"`
	Search SearchConfig `toml:"search"`
	Read   ReadConfig   `toml:"read"`
	Rank   RankConfig   `toml:"rank"`
	Answer AnswerConfig `toml:"answer"`
	// Research is the advanced mode.
	Research ResearchConfig `toml:"research"`
	Models   ModelsConfig   `toml:"models"`
}

// ServerConfig covers the HTTP server and local storage.
type ServerConfig struct {
	// Addr is the listen address of the HTTP server.
	Addr string `toml:"addr"`
	// DataDir holds the SQLite database.
	DataDir string `toml:"data_dir"`
	// UserHeader is the header the authenticating proxy sets to the
	// signed-in user ("Remote-User" for Authelia). Empty: no users, every
	// request is served (keep the server private then: localhost, Tailscale,
	// WireGuard).
	UserHeader string `toml:"user_header"`
	// TrustedProxies are the proxy's IPs, CIDRs or dns:hostnames: the user
	// header is believed from them only, and with a user header every other
	// request is refused.
	TrustedProxies []string `toml:"trusted_proxies"`
	// AdminUsers lists authenticated proxy usernames allowed to manage defaults.
	AdminUsers []string `toml:"admin_users"`
	// RerankerRouter enables administration of the configured llama.cpp scorer.
	RerankerRouter bool `toml:"reranker_router"`
	// MCPToken is for servers without accounts. If empty, those servers
	// allow only local MCP clients.
	MCPToken string `toml:"mcp_token"`
}

// SearchConfig is where web results come from.
type SearchConfig struct {
	// SearXNGURL is the base URL of the SearXNG instance (JSON format enabled).
	SearXNGURL string `toml:"searxng_url"`
	// Engines are queried one by one, in parallel; each one's results are
	// shown as soon as it answers.
	Engines []string `toml:"engines"`
	// Language sent to SearXNG: "auto" lets it detect, or a code like "fr".
	Language string `toml:"language"`
	// Weights scale each engine's votes in the fusion (unlisted: 1), e.g.
	// from `bapsearch eval engines`; 0 keeps an engine's results only after
	// every other engine's.
	Weights map[string]float64 `toml:"weights"`
	// Reformulate is when a search tries other queries the generator
	// writes: "fallback" (default: only when the question as typed leaves
	// nothing to answer from — no relevant passage, no page read, no
	// result) or "off".
	Reformulate string `toml:"reformulate"`
}

// ReadConfig is how result pages are read.
type ReadConfig struct {
	// Sources is how many top results are read per search.
	Sources int `toml:"sources"`
	// Deadline bounds the whole reading batch (not each page): pages not in
	// by then are reported as abandoned. 0 (default): every page is waited
	// for, until the user asks the run to answer with what it has. Also the
	// wait for a relayed picture's first bytes.
	Deadline Duration `toml:"deadline"`
	// Extractor picks the content extractor: trafilatura (default),
	// trafilatura-fallback, trafilatura-recall or readability.
	Extractor string `toml:"extractor"`
	// Start is when reading starts: "majority" (default: once the engines
	// that answered weigh at least as much as those still searching), "first"
	// (the first engine's top results at once) or "all" (every engine).
	Start string `toml:"start"`
	// AllowPrivate lets pages and pictures be read from the machine itself
	// and private networks, refused by default: the URLs come from search
	// results, pages and browsers, and the services next to bapsearch (its
	// models, its authentication, a cloud's metadata address) are there. For
	// an intranet.
	AllowPrivate bool `toml:"allow_private"`
}

// RankConfig is how passages are ordered: a model-free ranker orders every
// passage as pages arrive, then a model refines the head of that order for
// as long as the deadline allows.
type RankConfig struct {
	// Cheap is the model-free ranker: "bm25" (default) or "bm25-truncN"
	// (words cut to N letters, a language-agnostic stemmer).
	Cheap string `toml:"cheap"`
	// Refine is the model that rescores the head: "rerank" (the decision
	// model, [models.scorer]), "judge" (the generator answering yes/no) or
	// "none". Empty: rerank when a scorer is configured, else none.
	Refine string `toml:"refine"`
	// Deadline is how long refining may go on once every page is settled;
	// passages it has not reached keep the cheap order. 0 (default): every
	// passage is refined, until the user asks the run to answer.
	Deadline Duration `toml:"deadline"`
	// Instruction is given to the decision model with the question (empty:
	// the question alone).
	Instruction string `toml:"instruction"`
}

// ResearchConfig covers the advanced mode (docs/refonte.md § 8): sub-questions
// searched, those not answered searched again with new queries, then a
// cited synthesis. It goes to the end of the question: no bound by default
// (0 everywhere); the user stops it when they want, and gets the answer
// from what was found.
type ResearchConfig struct {
	// Rounds is the most searches of one sub-question: its first query,
	// then new ones while it is not answered (0: no bound). A sub-question
	// that needs another's answer is searched after it.
	Rounds int `toml:"rounds"`
	// Deadline bounds planning and searching (0: no bound).
	Deadline Duration `toml:"deadline"`
	// AnswerDeadline bounds the time the generator spends reading the
	// synthesis's prompt, as answer.deadline does for a simple search, the
	// best passage of each sub-question read whatever the time (0: only the
	// context bounds the prompt).
	AnswerDeadline Duration `toml:"answer_deadline"`
	// Parallel is how many sub-questions are searched at once; 0: as many
	// as the refining model scores at once (measured at start-up).
	Parallel int `toml:"parallel"`
}

// AnswerConfig covers the cited answer (docs/refonte.md § 7–8).
type AnswerConfig struct {
	// Passages is which ranked passages the generator reads: "relevant"
	// (only those the decision model judged relevant; none: no answer),
	// "unrejected" (all but those it judged irrelevant) or "all". Without a
	// decision model every passage is a candidate. Passages go best first as
	// long as they fit the generator's context.
	Passages string `toml:"passages"`
	// Coverage checks after answering whether the question was answered:
	// "generator" (a short JSON verdict) or "off".
	Coverage string `toml:"coverage"`
	// Deadline bounds the time the generator spends reading the prompt
	// (the wait for the first token once passages are ranked): passages go
	// in as long as their reading fits, at the server's measured speed; the
	// best one always does (in the advanced mode, the best of each
	// sub-question). 0 (default): only the context bounds the prompt.
	Deadline Duration `toml:"deadline"`
}

// RefineModel resolves Refine's default.
func (r RankConfig) RefineModel(scorer Endpoint) string {
	if r.Refine == "" {
		if scorer.Enabled() {
			return "rerank"
		}
		return "none"
	}
	return r.Refine
}

// Duration is a time.Duration written as "4s" in the TOML file.
type Duration struct{ time.Duration }

// UnmarshalText implements encoding.TextUnmarshaler.
func (d *Duration) UnmarshalText(text []byte) error {
	parsed, err := time.ParseDuration(string(text))
	if err != nil {
		return err
	}
	d.Duration = parsed
	return nil
}

// MarshalText implements encoding.TextMarshaler.
func (d Duration) MarshalText() ([]byte, error) { return []byte(d.Duration.String()), nil }

// ModelsConfig lists the model endpoints. Only the generator is required;
// without a scorer, ranking falls back to BM25 (no model at all).
type ModelsConfig struct {
	Generator Endpoint `toml:"generator"`
	Scorer    Endpoint `toml:"scorer"`
}

// Endpoint describes one model behind an API.
type Endpoint struct {
	// Provider selects the adapter: "openai" (any OpenAI-compatible server:
	// llama.cpp, Ollama, vLLM, LM Studio…), and for the generator only
	// "anthropic" (Claude's Messages API) or "gemini" (Gemini's
	// OpenAI-compatible endpoint, sized by its native API). The scorer must
	// rerank: "openai" only.
	Provider string `toml:"provider"`
	// BaseURL is the API base, as for the OpenAI SDK — it includes the
	// version path, e.g. "http://localhost:8080/v1". Empty disables the endpoint.
	BaseURL string `toml:"base_url"`
	// Model is the model name sent with each request (llama.cpp in single-model
	// mode ignores it; Ollama, vLLM and llama.cpp's router mode route on it).
	Model string `toml:"model"`
	// APIKey is sent as a bearer token when set.
	APIKey string `toml:"api_key"`
	// ContextTokens overrides the context window discovered from the server.
	// Leave it at 0 unless the server cannot report it.
	ContextTokens int `toml:"context_tokens"`
	// Temperature for generation. Nil keeps the server's default.
	Temperature *float64 `toml:"temperature"`
	// ExtraBody is merged into every request body, for server-specific options
	// (e.g. chat_template_kwargs = { enable_thinking = false }).
	ExtraBody map[string]any `toml:"extra_body"`
	// QueryFormat shapes the rerank query when an instruction is given.
	// Placeholders: {instruction}, {query}.
	QueryFormat string `toml:"query_format"`
}

// Enabled reports whether the endpoint is configured.
func (e Endpoint) Enabled() bool { return strings.TrimSpace(e.BaseURL) != "" }

// Defaults returns the single source of default values.
func Defaults() Config {
	temperature := 0.15
	return Config{
		Server: ServerConfig{
			Addr:    "127.0.0.1:8080",
			DataDir: "data",
		},
		Search: SearchConfig{
			SearXNGURL:  "http://localhost:8888",
			Engines:     DefaultEngines(),
			Weights:     DefaultWeights(),
			Language:    "auto",
			Reformulate: "fallback",
		},
		// No time bound by default, in either mode: the run goes to the end
		// of the question, and the user asks it to answer with what it has.
		Read: ReadConfig{
			Sources:   8,
			Extractor: "trafilatura",
			Start:     "majority",
		},
		Rank: RankConfig{
			Cheap: "bm25",
		},
		Answer: AnswerConfig{
			Passages: "relevant",
			Coverage: "generator",
		},
		Models: ModelsConfig{
			Generator: Endpoint{
				Provider:    "openai",
				Temperature: &temperature,
			},
			Scorer: Endpoint{
				Provider:    "openai",
				QueryFormat: "{instruction}\n{query}",
			},
		},
	}
}

// DefaultEngines are the engines that answered best in the block 1
// measurement (SearXNG 2026.12.3, docs/refonte.md § 18), yandex left out for
// its privacy policy (add it back in search.engines). Which engines work
// depends on the network: run `bapsearch eval engines`.
func DefaultEngines() []string {
	return []string{"google cse", "mwmbl", "fynd", "bing"}
}

// DefaultWeights hear the default engines that often return off-topic pages
// half as much (google cse had the expected answer in its snippets for
// 97 % of the evaluation questions, the others 33 % at most). Measured on the evaluation corpus (docs/refonte.md § 18): with
// 4 pages read per question, pages holding the answer go from 41 to 65;
// weights taken from the measured rates do no better than this halving.
func DefaultWeights() map[string]float64 {
	return map[string]float64{"mwmbl": 0.5, "fynd": 0.5, "bing": 0.5}
}

// envOverrides is the complete list of environment variables honoured, so
// nothing is read from the environment behind the config file's back.
var envOverrides = map[string]func(*Config, string){
	"BAPSEARCH_ADDR":              func(c *Config, v string) { c.Server.Addr = v },
	"BAPSEARCH_DATA_DIR":          func(c *Config, v string) { c.Server.DataDir = v },
	"BAPSEARCH_USER_HEADER":       func(c *Config, v string) { c.Server.UserHeader = v },
	"BAPSEARCH_TRUSTED_PROXIES":   func(c *Config, v string) { c.Server.TrustedProxies = strings.Split(v, ",") },
	"BAPSEARCH_ADMIN_USERS":       func(c *Config, v string) { c.Server.AdminUsers = strings.Split(v, ",") },
	"BAPSEARCH_RERANKER_ROUTER":   func(c *Config, v string) { c.Server.RerankerRouter = strings.EqualFold(v, "true") },
	"BAPSEARCH_MCP_TOKEN":         func(c *Config, v string) { c.Server.MCPToken = v },
	"BAPSEARCH_SEARXNG_URL":       func(c *Config, v string) { c.Search.SearXNGURL = v },
	"BAPSEARCH_GENERATOR_URL":     func(c *Config, v string) { c.Models.Generator.BaseURL = v },
	"BAPSEARCH_GENERATOR_MODEL":   func(c *Config, v string) { c.Models.Generator.Model = v },
	"BAPSEARCH_GENERATOR_API_KEY": func(c *Config, v string) { c.Models.Generator.APIKey = v },
	"BAPSEARCH_SCORER_URL":        func(c *Config, v string) { c.Models.Scorer.BaseURL = v },
	"BAPSEARCH_SCORER_MODEL":      func(c *Config, v string) { c.Models.Scorer.Model = v },
	"BAPSEARCH_SCORER_API_KEY":    func(c *Config, v string) { c.Models.Scorer.APIKey = v },
}

// EnvVars lists the honoured environment variables (for docs and --help).
func EnvVars() []string {
	names := make([]string, 0, len(envOverrides))
	for name := range envOverrides {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Load reads the TOML file at path (a missing file is fine: defaults and
// environment apply), then the environment overrides, then validates.
func Load(path string) (Config, error) {
	cfg := Defaults()
	// Weights go with the engine list: a file's weights replace the default
	// ones (never merge with them), and a file's own engines weigh 1 unless
	// it weighs them.
	cfg.Search.Weights = nil
	weightsDefined, enginesDefined := false, false
	if path != "" {
		meta, err := toml.DecodeFile(path, &cfg)
		weightsDefined, enginesDefined = meta.IsDefined("search", "weights"), meta.IsDefined("search", "engines")
		switch {
		case errors.Is(err, os.ErrNotExist):
			// No file: defaults + environment only.
		case err != nil:
			return Config{}, fmt.Errorf("reading %s: %w", path, err)
		default:
			// A typo in a key must not be silently ignored.
			if undecoded := meta.Undecoded(); len(undecoded) > 0 {
				keys := make([]string, len(undecoded))
				for i, key := range undecoded {
					keys[i] = key.String()
				}
				// extra_body is free-form by design; anything else is a mistake.
				var unknown []string
				for _, key := range keys {
					if !strings.Contains(key, ".extra_body") {
						unknown = append(unknown, key)
					}
				}
				if len(unknown) > 0 {
					return Config{}, fmt.Errorf("%s: unknown keys: %s", path, strings.Join(unknown, ", "))
				}
			}
		}
	}
	if !weightsDefined && !enginesDefined {
		cfg.Search.Weights = DefaultWeights()
	}
	// An empty variable is unset: compose files pass optional ones empty,
	// which must not wipe what the file says.
	for name, apply := range envOverrides {
		if value := strings.TrimSpace(os.Getenv(name)); value != "" {
			apply(&cfg, value)
		}
	}
	return cfg, cfg.Validate()
}

// Validate reports configuration errors in one message.
func (c Config) Validate() error {
	var problems []string
	if strings.TrimSpace(c.Server.Addr) == "" {
		problems = append(problems, "server.addr is empty")
	}
	if strings.TrimSpace(c.Server.DataDir) == "" {
		problems = append(problems, "server.data_dir is empty")
	}
	if strings.TrimSpace(c.Search.SearXNGURL) == "" {
		problems = append(problems, "search.searxng_url is empty")
	}
	if len(c.Search.Engines) == 0 {
		problems = append(problems, "search.engines is empty")
	}
	seenEngines := map[string]bool{}
	for _, engine := range c.Search.Engines {
		if seenEngines[engine] {
			problems = append(problems, fmt.Sprintf("search.engines lists %q twice", engine))
		}
		seenEngines[engine] = true
	}
	for engine, weight := range c.Search.Weights {
		if !seenEngines[engine] {
			problems = append(problems, fmt.Sprintf("search.weights names %q, which is not in search.engines", engine))
		}
		if weight < 0 {
			problems = append(problems, fmt.Sprintf("search.weights: %q must not be negative", engine))
		}
	}
	if c.Read.Sources <= 0 {
		problems = append(problems, "read.sources must be positive")
	}
	switch c.Read.Start {
	case "majority", "first", "all":
	default:
		problems = append(problems, fmt.Sprintf("read.start %q is not one of majority, first, all", c.Read.Start))
	}
	switch c.Search.Reformulate {
	case "fallback", "off":
	default:
		problems = append(problems, fmt.Sprintf("search.reformulate %q is not one of fallback, off", c.Search.Reformulate))
	}
	if c.Read.Deadline.Duration < 0 {
		problems = append(problems, "read.deadline must not be negative (\"0s\": no time bound)")
	}
	if !c.Models.Generator.Enabled() {
		problems = append(problems, "models.generator.base_url is required (e.g. http://localhost:8080/v1)")
	}
	switch c.Rank.RefineModel(c.Models.Scorer) {
	case "none":
	case "judge":
		if c.Models.Generator.Provider == "anthropic" {
			problems = append(problems, "rank.refine = \"judge\" needs token probabilities, which the anthropic provider does not give")
		}
	case "rerank":
		if !c.Models.Scorer.Enabled() {
			problems = append(problems, "rank.refine = \"rerank\" needs [models.scorer]")
		}
	default:
		problems = append(problems, fmt.Sprintf("rank.refine %q is not one of rerank, judge, none", c.Rank.Refine))
	}
	if c.Rank.Deadline.Duration < 0 {
		problems = append(problems, "rank.deadline must not be negative (\"0s\": no time bound)")
	}
	switch c.Answer.Passages {
	case "relevant", "unrejected", "all":
	default:
		problems = append(problems, fmt.Sprintf("answer.passages %q is not one of relevant, unrejected, all", c.Answer.Passages))
	}
	switch c.Answer.Coverage {
	case "generator", "off":
	default:
		problems = append(problems, fmt.Sprintf("answer.coverage %q is not one of generator, off", c.Answer.Coverage))
	}
	if c.Answer.Deadline.Duration < 0 {
		problems = append(problems, "answer.deadline must not be negative (\"0s\": no time bound)")
	}
	if c.Server.UserHeader != "" && len(c.Server.TrustedProxies) == 0 {
		problems = append(problems, "server.user_header needs server.trusted_proxies: the proxy's addresses or dns:hostnames")
	}
	if c.Research.Rounds < 0 {
		problems = append(problems, "research.rounds must not be negative (0: no bound)")
	}
	if c.Research.Deadline.Duration < 0 || c.Research.AnswerDeadline.Duration < 0 {
		problems = append(problems, "research.deadline and research.answer_deadline must not be negative (0: no bound)")
	}
	if c.Research.Parallel < 0 {
		problems = append(problems, "research.parallel must not be negative (0: measured)")
	}
	for name, endpoint := range map[string]Endpoint{"generator": c.Models.Generator, "scorer": c.Models.Scorer} {
		if !endpoint.Enabled() {
			continue
		}
		switch {
		case endpoint.Provider == "openai":
		case name == "generator" && (endpoint.Provider == "anthropic" || endpoint.Provider == "gemini"):
		case name == "generator":
			problems = append(problems, fmt.Sprintf("models.generator.provider %q is not one of openai, anthropic, gemini", endpoint.Provider))
		default:
			problems = append(problems, fmt.Sprintf("models.scorer.provider %q is not supported: the scorer reranks, only \"openai\" servers (llama.cpp --rerank, vLLM, TEI…) do", endpoint.Provider))
		}
		if endpoint.Provider != "openai" && endpoint.Model == "" {
			problems = append(problems, fmt.Sprintf("models.%s.model is required with provider %q", name, endpoint.Provider))
		}
		if endpoint.ContextTokens < 0 {
			problems = append(problems, fmt.Sprintf("models.%s.context_tokens must be >= 0", name))
		}
	}
	if c.Models.Scorer.Enabled() && !strings.Contains(c.Models.Scorer.QueryFormat, "{query}") {
		problems = append(problems, "models.scorer.query_format must contain {query}")
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		return errors.New("invalid configuration: " + strings.Join(problems, "; "))
	}
	return nil
}
