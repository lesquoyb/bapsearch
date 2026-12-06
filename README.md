# bapsearch

Self-hosted search engine with sourced answers, built for modest hardware:
results first, then a short answer written from the pages that were read,
with citations. One Go binary; the models run in a separate
OpenAI-compatible server (llama.cpp, vLLM, Ollama…).

> **Rewrite in progress.** The design is in [docs/refonte.md](docs/refonte.md)
> and is delivered block by block, each one validated against real servers
> before the next. Status: **blocks 0–1 done** (event journal, model
> adapters, progressive search, page reading, extraction, passages sized to
> the models); **block 2** (ranking) measured, **block 3** (API, MCP) and
> **block 4** (cited answers) delivered and being measured. The new UI is
> block 5.

## Requirements

- Go 1.26+
- A model server with an OpenAI-compatible API for the generator, for
  example llama.cpp's `llama-server`. Thinking must be off (see
  [bapsearch.example.toml](bapsearch.example.toml)).
- A SearXNG instance with the JSON format on: see
  [contrib/searxng/settings.yml](contrib/searxng/settings.yml) and the
  `docker run` line in [bapsearch.example.toml](bapsearch.example.toml).
- Optional: a reranker served the same way (`llama-server --rerank`). Without
  one, ranking uses BM25.

## Quick start

```sh
cp bapsearch.example.toml bapsearch.toml      # point it at your model server
llama-server -m model.gguf --port 8081        # in another terminal
go run ./cmd/bapsearch check                  # verify the model servers
go run ./cmd/bapsearch serve                  # start the server (:8080)
```

`check` fails loudly on anything that would break answers silently: thinking
left on, unknown context size, a "reranker" that does not rank, etc.

There are no size settings (tokens, characters, messages): every size is
derived from the context window the model server reports.

## Commands

| Command | What it does |
|---|---|
| `bapsearch serve` | Run the HTTP server (default command). |
| `bapsearch check` | Probe the configured model servers and report. |
| `bapsearch search "query"` | Run one search and print its events live, then its timeline. |
| `bapsearch ask "question"` | Search, then write a cited answer, streamed (`search -answer`). |
| `bapsearch timeline <run-id>` | Time each step of a past run from its event journal. |
| `bapsearch eval engines` | Measure each SearXNG engine from your network on the evaluation set. |
| `bapsearch eval corpus` | Search every question and store its top pages and full result list (`data/eval-corpus`). |
| `bapsearch eval extract` | Compare extractors on the corpus: answer kept, noise, time. |
| `bapsearch eval passages` | Split the corpus for the scorer and score every passage: size errors, answer rank. |
| `bapsearch eval rank` | Compare passage rankers (BM25 variants, rerank, judge, cascades): hit@k, MRR, time. |
| `bapsearch eval results` | Compare which pages to read (orders of titles and snippets). |
| `bapsearch eval answer` | Answer the corpus questions per passage mode: correct, refused, time to first token, citations. |
| `bapsearch version` | Print the version. |

All commands take `-config path` (default: `$BAPSEARCH_CONFIG`, else
`bapsearch.toml`). Environment overrides: `BAPSEARCH_ADDR`,
`BAPSEARCH_DATA_DIR`, `BAPSEARCH_SEARXNG_URL`, `BAPSEARCH_GENERATOR_URL|MODEL|API_KEY`,
`BAPSEARCH_SCORER_URL|MODEL|API_KEY`.

## HTTP API

| Route | |
|---|---|
| `GET /healthz` | Liveness. |
| `POST /api/search` | Start a search (`{"query": "…", "language": "fr", "answer": true}`); answers `202` with the run id and its event stream. `answer` goes on to a cited answer. |
| `/mcp` | MCP server (Streamable HTTP): tools `search` (ranked passages of the pages read, with URLs), `read_page` (a page's main content) and `find_passages` (a page's passages ranked for a question). |
| `GET /api/runs/{id}/events` | Server-sent events of a run. Resumes after `Last-Event-ID` (or `?after=N`) without loss or duplicates; answers `204` once the run is over and fully delivered. |
| `POST /api/runs/{id}/cancel` | Cancel a running run (`202`, or `409` if it is not running). |

Every run ends with exactly one of `run.done`, `run.failed` or
`run.cancelled`. Nothing polls: clients and internal steps are woken by
events.

A search run publishes, as each step has something: `results.raw` (an
engine answered) and `results.done`; per page `page.fetched` or
`page.failed`, `page.extracted` or `page.unreadable`, `passages.ready`;
`pages.done`; then the passage ranking: `passages.ranked` (BM25, after each
page), `passages.scored` (the decision model's scores, head first) and a
final `passages.ranked`. Asked to answer, it goes on with `budget` (the
sources given to the generator and those left out, and why), then
`answer.delta` as the answer streams, `answer.citation` as each source is
first cited, `answer.done` and `coverage.checked`; or `answer.none` when
the decision model judged no passage relevant.

## Use from Claude Code (MCP)

```sh
claude mcp add --transport http bapsearch http://localhost:8080/mcp
```

`search` runs a full search (journaled like any other run: `bapsearch
timeline <run_id>`) and returns the passages the decision model verified,
best first, or one per page read without one; `limit` asks for more.

## Development

```sh
go test ./...          # unit and transport tests
go test -race ./...
go vet ./...
```

Integration tests run against real servers when pointed at them:

```sh
BAPSEARCH_TEST_GENERATOR_URL=http://127.0.0.1:8081/v1 \
BAPSEARCH_TEST_SCORER_URL=http://127.0.0.1:8082/v1 \
go test ./internal/llm/openai -run Real -v
```

The database is SQLite (WAL) in `data_dir`. Its schema is versioned and never
migrated: a database from another version is refused with a clear message.

## Layout

| Path | |
|---|---|
| `cmd/bapsearch` | The binary. |
| `internal/events`, `internal/runs`, `internal/store`, `internal/api` | Event bus and journal, run lifecycle, SQLite, HTTP. |
| `internal/llm` | Provider interfaces; `openai/` is the OpenAI-compatible adapter. |
| `internal/search`, `internal/fetch`, `internal/extract`, `internal/passages` | Progressive SearXNG search, page fetching, content extraction, passages sized to the models. |
| `internal/rank` | Rankers: BM25 in memory, the decision model (rerank), the generator as yes/no judge. |
| `internal/engine` | A search end to end: results, reading, passages, two-stage ranking, as events. |
| `internal/agent` | The cited answer: passages within the generator's context, streaming, citations, coverage check. |
| `internal/mcpserver` | MCP tools `search`, `read_page`, `find_passages`. |
| `internal/check`, `internal/timeline`, `internal/eval` | Setup verification, run timing, evaluation set and measurements. |
| `eval/questions.jsonl` | Fixed FR/EN question set used to measure each block. |
| `contrib/chat-templates` | Chat templates with a working thinking switch. |
| `contrib/searxng` | SearXNG settings for bapsearch (JSON on, one request per engine). |
| `bench/` | Fetch and extraction benchmarks. |

## License

MIT, see [LICENSE](LICENSE).
