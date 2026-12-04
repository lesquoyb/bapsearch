# bapsearch

Self-hosted search engine with sourced answers, built for modest hardware:
results first, then a short answer written from the pages that were read,
with citations. One Go binary; the models run in a separate
OpenAI-compatible server (llama.cpp, vLLM, Ollama…).

> **Rewrite in progress.** The design is in [docs/refonte.md](docs/refonte.md)
> and is delivered block by block, each one validated against real servers
> before the next. Status: **block 0 (foundations) done**: event journal,
> live streaming with resume, model adapters, `bapsearch check`. Search
> itself arrives with block 1.

## Requirements

- Go 1.26+
- A model server with an OpenAI-compatible API for the generator, for
  example llama.cpp's `llama-server`. Thinking must be off (see
  [bapsearch.example.toml](bapsearch.example.toml)).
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
| `bapsearch timeline <run-id>` | Time each step of a past run from its event journal. |
| `bapsearch eval engines` | Measure each SearXNG engine from your network on the evaluation set. |
| `bapsearch version` | Print the version. |

All commands take `-config path` (default: `$BAPSEARCH_CONFIG`, else
`bapsearch.toml`). Environment overrides: `BAPSEARCH_ADDR`,
`BAPSEARCH_DATA_DIR`, `BAPSEARCH_SEARXNG_URL`, `BAPSEARCH_GENERATOR_URL|MODEL|API_KEY`,
`BAPSEARCH_SCORER_URL|MODEL|API_KEY`.

## HTTP API (block 0)

| Route | |
|---|---|
| `GET /healthz` | Liveness. |
| `GET /api/runs/{id}/events` | Server-sent events of a run. Resumes after `Last-Event-ID` (or `?after=N`) without loss or duplicates; answers `204` once the run is over and fully delivered. |
| `POST /api/runs/{id}/cancel` | Cancel a running run (`202`, or `409` if it is not running). |

Every run ends with exactly one of `run.done`, `run.failed` or
`run.cancelled`. Nothing polls: clients and internal steps are woken by
events.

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
| `internal/check`, `internal/timeline`, `internal/eval` | Setup verification, run timing, evaluation questions. |
| `eval/questions.jsonl` | Fixed FR/EN question set used to measure each block. |
| `contrib/chat-templates` | Chat templates with a working thinking switch. |
| `contrib/searxng` | SearXNG settings for bapsearch (JSON on, one request per engine). |
| `bench/` | Fetch and extraction benchmarks. |

## License

MIT, see [LICENSE](LICENSE).
