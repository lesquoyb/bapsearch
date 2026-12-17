# bapsearch

Self-hosted search engine with sourced answers, built for modest hardware:
results first, then a short answer written from the pages that were read,
with citations. One Go binary; the models run in a separate
OpenAI-compatible server (llama.cpp, vLLM, Ollama…), or the writer is a
hosted model (Claude, Gemini) while decisions stay local.

![bapsearch on desktop with search results, a source passage and a cited answer](docs/screenshots/search-desktop.png)

The screenshots show the interface with sample data. See the
[mobile interface](docs/screenshots/search-mobile.png) and learn how to
[search from your browser's address bar](docs/browser-search.md).

The interface defaults to English. Choose **Options → Interface language**
(**Menu** on mobile) to switch to French. **Search language** controls searches
independently.

Open **Options → Generation model** to choose a model for your next search.
The list comes from the configured provider, and **Default** uses the server's
configured model. The selected model follows the run into deep research.
[Providers and reasoning settings](docs/deploy.md#choosing-a-generation-model)

## Installation

### Try bapsearch locally

With Docker Compose installed, run this from the repository root.

```sh
docker compose -f deploy/compose.try.yaml up -d --build
```

Open [http://localhost:8080](http://localhost:8080). The first start downloads
a small CPU model for answers. SearXNG supplies results and bapsearch ranks
them with BM25. This stack listens on the Docker host's loopback interface
and requires no account. [Local trial and troubleshooting](docs/deploy.md#quick-local-trial)

### Choose a deployment

For an instance accessible over the internet, use a reverse proxy with
sign-in. If you already run an identity provider, reuse it through the proxy.
The [complete Docker Compose stack](deploy/compose.yaml) bundles Caddy and
Authelia for installations that need both.

| Installation | Compose file | Setup guide |
|---|---|---|
| Linux server, with Caddy for HTTPS and Authelia for user accounts | [compose.yaml](deploy/compose.yaml) | [Docker Compose deployment](docs/deploy.md#2-exposed-caddy--authelia-deploy) |
| Run from source on your own machine | No containers required for bapsearch itself | [Source installation](#source-installation) |

The Docker stack includes bapsearch, SearXNG, a CPU generator and a CPU
reranker. Authelia manages the accounts you create; each user has their own
search history. Supply the two GGUF model files yourself. Go and Node do not
need to be installed on the Docker host: the Dockerfile builds bapsearch and
embeds the web interface already included in the repository.

### Docker Compose with HTTPS and accounts

Download or clone this repository. From the project directory, prepare the
configuration:

```sh
cd deploy
cp .env.example .env
cp authelia/users.yml.example authelia/users.yml
mkdir -p authelia/secrets models
```

Before starting, complete the [deployment setup](docs/deploy.md#steps):

1. Point the search and login domains at your server and set `BASE_DOMAIN`,
   `BAPSEARCH_DOMAIN` and `AUTH_DOMAIN` in `.env`. Caddy needs access to ports
   80 and 443 on the server.
2. Generate `SEARXNG_SECRET` and the three Authelia secret files (`jwt`,
   `session`, `storage`). Add your accounts and their password hashes in
   `authelia/users.yml`.
3. Put your GGUF files in `deploy/models/` and set `GENERATOR_MODEL` and
   `RERANKER_MODEL` in `.env`, or set `MODELS_DIR` to their directory.

Then, from `deploy/`:

```sh
docker compose config --quiet
docker compose up -d --build
docker compose exec bapsearch /bapsearch check
docker compose logs --tail=100 caddy authelia bapsearch
```

Open `https://` followed by your `BAPSEARCH_DOMAIN`; Authelia presents the
sign-in page. The setup, optional two-factor authentication, external model
servers and hosted generators are covered in [docs/deploy.md](docs/deploy.md).
Data is kept in named Docker volumes. `docker compose down` stops the stack
without deleting those volumes; keep them when updating or restarting.

For NVIDIA acceleration, follow the [GPU setup](docs/deploy.md#nvidia-gpu)
and add [compose.gpu.yaml](deploy/compose.gpu.yaml) to the base stack.

## Source installation

### Requirements

- Go 1.26+
- A model server with an OpenAI-compatible API for the generator, for
  example llama.cpp's `llama-server`. Thinking must be off (see
  [bapsearch.example.toml](bapsearch.example.toml)). Or a hosted generator:
  `provider = "anthropic"` (Claude, through Anthropic's Go SDK; the key from
  `api_key`, `ANTHROPIC_API_KEY` or `ant auth login`) or `provider =
  "gemini"`. Their context window, output limit and token counts are read
  from the provider, as for local servers.
- A SearXNG instance with the JSON format on: see
  [contrib/searxng/settings.yml](contrib/searxng/settings.yml) and the
  `docker run` line in [bapsearch.example.toml](bapsearch.example.toml).
- Optional: a reranker served the same way (`llama-server --rerank`). Without
  one, ranking uses BM25.
- Optional: Wikipedia and Wikidata as engines. Their API policy asks for a
  contact URL: set `SEARXNG_CONTACT_URL` for SearXNG (a page or `mailto:`
  where they can reach you), then add `"wikipedia"`, `"wikidata"` to
  `search.engines`.

### Run locally

```sh
cp bapsearch.example.toml bapsearch.toml      # point it at your model server
llama-server -m model.gguf --port 8081        # in another terminal
go run ./cmd/bapsearch check                  # verify the model servers
go run ./cmd/bapsearch serve                  # start the server (127.0.0.1:8080)
```

Open http://127.0.0.1:8080. `check` fails loudly on anything that would
break answers silently: thinking left on, unknown context size, a
"reranker" that does not rank, etc.

To put it on a server with sign-in (Caddy + Authelia, models and SearXNG in
the same compose file), or to keep it private over Tailscale, see
[docs/deploy.md](docs/deploy.md).

There are no size settings (tokens, characters, messages): every size is
derived from the context window the model server reports.

## Commands

| Command | What it does |
|---|---|
| `bapsearch serve` | Run the HTTP server (default command). |
| `bapsearch check` | Probe the configured model servers and report. |
| `bapsearch search "query"` | Run one search and print its events live, then its timeline. The first Ctrl+C stops gathering and keeps what was found (`search`, `ask`, `research`); the second cancels. |
| `bapsearch ask "question"` | Search, then write a cited answer, streamed (`search -answer`). |
| `bapsearch research "question"` | Advanced mode: sub-questions searched (again with new words when unanswered), then one cited answer. |
| `bapsearch timeline <run-id>` | Time each step of a past run from its event journal. |
| `bapsearch eval engines` | Measure each SearXNG engine from your network on the evaluation set. |
| `bapsearch eval corpus` | Search every question and store its top pages and full result list (`data/eval-corpus`). |
| `bapsearch eval extract` | Compare extractors on the corpus: answer kept, noise, time. |
| `bapsearch eval passages` | Split the corpus for the scorer and score every passage: size errors, answer rank. |
| `bapsearch eval rank` | Compare passage rankers (BM25 variants, rerank, judge, cascades): hit@k, MRR, time. |
| `bapsearch eval results` | Compare which pages to read (orders of titles and snippets). |
| `bapsearch eval answer` | Answer the corpus questions per passage mode: correct, refused, time to first token, citations. |
| `bapsearch eval reformulate` | Search each question as typed and with the generator's 1 to 3 queries (the simple mode's fallback): answer pages among those read (raw, reformulated, fused, both read), and the generator's time. |
| `bapsearch export-dataset [-labeled] [-o file]` | Training data for a decision model of your own: one JSON line per passage read for a question (or sub-question), with its ranks, scores, verdict, whether it was given and cited, pages opened, feedback, and the user's label. |
| `bapsearch health [url]` | Exit 0 if a server answers (container health checks). |
| `bapsearch version` | Print the version. |

All commands take `-config path` (default: `$BAPSEARCH_CONFIG`, else
`bapsearch.toml`). Environment overrides: `BAPSEARCH_ADDR`,
`BAPSEARCH_DATA_DIR`, `BAPSEARCH_USER_HEADER`, `BAPSEARCH_TRUSTED_PROXIES`,
`BAPSEARCH_MCP_TOKEN`, `BAPSEARCH_SEARXNG_URL`,
`BAPSEARCH_GENERATOR_URL|MODEL|API_KEY`, `BAPSEARCH_SCORER_URL|MODEL|API_KEY`
(an empty variable counts as unset).

## HTTP API

| Route | |
|---|---|
| `GET /` | The web interface (embedded). |
| `GET /healthz` | Liveness. |
| `GET /api/models` | List models from the configured generation provider. Returns `default`, `models` (`id` and optional `name`) and `available`. The default remains usable when the catalog is unavailable. |
| `POST /api/search` | Start a search (`{"query": "…", "language": "fr", "answer": true, "model": "model-id"}`). Returns `202` with the run id and event stream. Omit `model` to use the configured default. |
| `POST /api/research` | Start the advanced mode (`{"query": "…", "model": "model-id"}`), answered like a search. `model` is optional. |
| `GET /api/runs?after=<id>` | History, newest first (the signed-in user's own with users on); `after` is the last id of the previous page. |
| `GET`, `POST /api/runs/{id}/feedback` | Feedback on a run: `{"target": "answer"\|"source"\|"passage"\|"open", "url", "index", "value": 1\|-1\|0, "note"}`. |
| `/mcp` | MCP server (Streamable HTTP): tools `search`, `read_page`, `find_passages`, `answer` and `deep_research`. See [MCP access](#use-from-claude-code-mcp) for authentication. |
| `GET /api/runs/{id}/events` | Server-sent events of a run. Resumes after `Last-Event-ID` (or `?after=N`) without loss or duplicates; answers `204` once the run is over and fully delivered. |
| `POST /api/runs/{id}/cancel` | Cancel a running run (`202`, or `409` if it is not running). |
| `GET /api/image?url=` | A result's picture, relayed so that the browser contacts no other site. Raster formats only, recognised from the content (no SVG); `400` bad URL, `403` private address, `415` not a picture, `502` the site failed, `504` no answer within `read.deadline` when it is set. |
| `POST /api/runs/{id}/conclude` | Stop gathering and answer with what was found: a search stops reading and ranking (what was read stays, ranked as far as it went) and goes on to its answer; the advanced mode stops searching and writes its synthesis (`202`, or `409`). Publishes `run.concluding`. |

Every run ends with exactly one of `run.done`, `run.failed` or
`run.cancelled`. Nothing polls: clients and internal steps are woken by
events.

A search run publishes, as each step has something: `results.raw` (an
engine answered) and `results.done`; per page `page.fetched` or
`page.failed`, `page.extracted` or `page.unreadable`, `passages.ready`;
`pages.done`; then the passage ranking: `passages.ranked` (BM25, after each
page), `passages.scored` (the decision model's scores, head first) and a
final `passages.ranked`. When that leaves nothing to answer from (the
decision model kept no passage, no page could be read, or every engine
failed), it searches once more with other words (`search.reformulate =
"fallback"`, the default; `"off"` never does): `search.reformulating` (why),
`search.reformulated` (the generator's 1 to 3 queries, or why none), then
the same events again for pages not read yet, their passages still ranked
for the question. Asked to answer, it goes on with `budget` (the
sources given to the generator and those left out, and why), then
`answer.delta` as the answer streams, `answer.citation` as each source is
first cited, `answer.done` and `coverage.checked`; or `answer.none` when
the decision model judged no passage relevant. Nothing bounds it in time by
default (`read.deadline`, `rank.deadline`, `answer.deadline` are optional):
every page is waited for and every passage refined, until the user asks for
the answer with what was found (`conclude`); `budget` announces the
generator's expected reading time.

The advanced mode publishes `plan.subquestions`, then `subquestion.updated`
as each one is searched and judged, `research.round` after each round and
`research.done` (why it stopped: covered, asked, rounds, deadline, no new
query; nothing bounds it by default, the user asks it to conclude)
before the answer's own events; each sub-search's events are journaled as
`sub.<type>`.

Pages and pictures are fetched from URLs that come from results, pages and
browsers, so bapsearch refuses the machine itself and private networks
(loopback, 10/8, 172.16/12, 192.168/16, link-local including cloud metadata
addresses…), checked on the address actually connected to and on every
redirect: `page.failed` with kind `private`. Set `read.allow_private = true`
to read an intranet. An HTTP proxy from the environment is used whatever its
address.

## Use from Claude Code (MCP)

```sh
claude mcp add --transport http bapsearch http://localhost:8080/mcp
```

`search` runs a full search (journaled like any other run: `bapsearch
timeline <run_id>`) and returns the passages the decision model verified,
best first, or one per page read without one; `limit` asks for more.
`answer` and `deep_research` return the answer with its numbered sources.
`search`, `answer` and `deep_research` take an optional `minutes` after
which they stop gathering and return or answer from what was found (no bound
by default: an MCP client has no button to stop them).
On a server with accounts, generate your token in **Options → MCP access**.
Use the server's HTTPS URL ending in `/mcp` and add
`--header "Authorization: Bearer <token>"`.
On an instance without accounts, set `server.mcp_token` for remote clients.
[Personal MCP tokens](docs/deploy.md#personal-mcp-tokens)

## Development

```sh
go test ./...          # unit and transport tests
go test -race ./...
go vet ./...
make ui                # rebuild the web interface (web/ → internal/ui/dist, needs Node)
make ui-test           # its renderer tests
```

The web interface is Svelte 5 in `web/`; its build is committed in
`internal/ui/dist` and embedded, so building the binary needs no Node.
`cd web && npm run dev` serves it with hot reload against a running
`bapsearch serve`.

To add a UI translation, copy the [English catalog](web/src/lib/locales/en.js)
to `web/src/lib/locales/<code>.js` and register it with its native language name
in [i18n.js](web/src/lib/i18n.js). Keep the message keys and placeholders such
as `{count}`. Missing translations fall back to English.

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
| `internal/llm` | Provider interfaces; adapters `openai/` (OpenAI-compatible), `anthropic/` (Claude's Messages API), `gemini/` (Gemini). |
| `internal/search`, `internal/fetch`, `internal/extract`, `internal/passages` | Progressive SearXNG search, page fetching, content extraction, passages sized to the models. |
| `internal/rank` | Rankers: BM25 in memory, the decision model (rerank), the generator as yes/no judge. |
| `internal/engine` | A search end to end: results, reading, passages, two-stage ranking, as events. |
| `internal/agent` | The cited answer: passages within the generator's context, streaming, citations, coverage check. |
| `internal/research` | The advanced mode: plan, sub-searches, new queries, synthesis. |
| `internal/mcpserver` | MCP tools `search`, `read_page`, `find_passages`, `answer`, `deep_research`. |
| `internal/ui`, `web/` | The web interface: embedded build, Svelte sources. |
| `deploy/`, `Dockerfile` | Compose stack (Caddy, Authelia, SearXNG, llama.cpp) and the image. |
| `internal/dataset` | The training-data export. |
| `internal/check`, `internal/timeline`, `internal/eval` | Setup verification, run timing, evaluation set and measurements. |
| `eval/questions.jsonl` | Fixed FR/EN question set used to measure each block. |
| `contrib/chat-templates` | Chat templates with a working thinking switch. |
| `contrib/searxng` | SearXNG settings for bapsearch (JSON on, one request per engine). |
| `bench/` | Fetch and extraction benchmarks. |

## License

MIT, see [LICENSE](LICENSE).
