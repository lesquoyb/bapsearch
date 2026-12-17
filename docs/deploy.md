# Deploying bapsearch

bapsearch is one binary with its web interface inside. It needs:

- a **SearXNG** instance with the JSON format on (`contrib/searxng/settings.yml`);
- a **generator**: any OpenAI-compatible chat server (llama.cpp, Ollama, vLLM…),
  or a hosted model (Claude, Gemini: see below);
- optionally, a **reranker** (llama.cpp `--rerank`, or any server with a
  `/rerank` endpoint): it ranks passages and decides which answer the
  question. Without one, BM25 ranks and the generator reads the best passages.

bapsearch keeps **no passwords**. Start with a local trial or use a
reverse proxy with sign-in for an internet-facing instance.

## Quick local trial

From the repository root, run `docker compose -f deploy/compose.try.yaml up -d --build`
and open [http://localhost:8080](http://localhost:8080). The trial builds
bapsearch, starts SearXNG and downloads Qwen2.5 0.5B for CPU generation.
It uses BM25 for ranking and publishes only bapsearch on `127.0.0.1`.

On the first start, allow the model to download before requesting an answer.
Follow its progress with `docker compose -f deploy/compose.try.yaml logs -f generator`.
Stop the trial with `docker compose -f deploy/compose.try.yaml down`. The named
volumes keep search history and the downloaded model.

## Internet access and accounts

For a visitor using a shared instance, the operator provides its URL and an
account or an invitation through the configured identity provider. The
bundled Authelia example uses accounts created by the operator.

If you already operate an authenticating reverse proxy, it can reuse your
existing identity provider and forward the signed-in username in a trusted
header. The bundled Authelia service is for operators who want a separate
identity service with this installation.
[Configure proxy sign-in](#authentik-or-another-proxy)

## 1. Personal: do not expose it

Run it on your machine or a home server, listening on `127.0.0.1` (the
default) or on a private network you already trust, and reach it over
[Tailscale](https://tailscale.com) or WireGuard. Nothing to configure: with
no `server.user_header`, every request is served, so the network is the
lock. The logs say so at start-up (`no_users`).

```sh
go build -o bin/bapsearch ./cmd/bapsearch
cp bapsearch.example.toml bapsearch.toml      # edit the model URLs
./bin/bapsearch check                         # verifies the model servers
./bin/bapsearch serve
```

MCP clients on the same machine need no token
(`claude mcp add --transport http bapsearch http://localhost:8080/mcp`).
From another machine, set `server.mcp_token` (or `BAPSEARCH_MCP_TOKEN`) and
send it: `claude mcp add --transport http bapsearch https://host/mcp --header "Authorization: Bearer <token>"`.

## 2. Exposed: Caddy + Authelia (`deploy/`)

`deploy/compose.yaml` runs the whole stack:

| Service | Role | Network |
|---|---|---|
| caddy | TLS certificates, HTTP/2 and HTTP/3, the only published ports | front |
| authelia | sign-in page, users in a file, optional 2FA/passkeys | front |
| bapsearch | the server, no published port | front, search, models |
| searxng | web results | search |
| generator, reranker | llama.cpp | models (no Internet access) |

Caddy asks Authelia about every request (`forward_auth`) and passes the
signed-in user to bapsearch in `Remote-User`. bapsearch believes that header
**only from Caddy's address** (`server.trusted_proxies`) and refuses any
request without it: the backend cannot be reached around the proxy. Caddy
also removes any `Remote-*` header a client sends. Each user has their own
history.

On `/mcp`, bapsearch authenticates clients using personal bearer tokens that
users generate in their web accounts.

### Steps

```sh
cd deploy
cp .env.example .env
```

1. **Domains.** Point `BAPSEARCH_DOMAIN` and `AUTH_DOMAIN` at the server;
   `BASE_DOMAIN` is their common parent (the session cookie's domain).
2. **Secrets.** `SEARXNG_SECRET=$(openssl rand -hex 32)`, and for Authelia:
   ```sh
   mkdir -p authelia/secrets
   for s in jwt session storage; do openssl rand -hex 64 > authelia/secrets/$s; done
   ```
3. **Users.** Copy `authelia/users.yml.example` to `authelia/users.yml` and
   put each password's hash:
   `docker run --rm authelia/authelia:4.39 authelia crypto hash generate argon2 --password '…'`.
   For a second factor, set `policy: 'two_factor'` in
   `authelia/configuration.yml` (enrolment links are written to
   `notification.txt` in the `authelia-data` volume, or configure SMTP).
4. **Models.** Put the GGUF files in `deploy/models/` (or set `MODELS_DIR`)
   and name them in `.env`. Measured on an 8-core laptop CPU: the reranker
   `bge-reranker-v2-m3` in **Q4_K_M** ranks as well as FP16 at twice the
   speed. Qwen3.5-2B Q8_0 writes cited answers, and the 0.8B model is faster.
   Qwen3.5 GGUF conversions need
   `contrib/chat-templates/qwen3.5-thinking-switch.jinja` so that thinking can
   be switched off.
5. Start: `docker compose up -d --build`, then check the model servers:
   `docker compose exec bapsearch /bapsearch check`.

### Personal MCP tokens

Sign in and open **Options → MCP access**, or **Menu → MCP access** on mobile.
Generate a token and copy it when it appears. Each account can have one active
token. Configure the client to use Streamable HTTP at
`https://search.example.com/mcp` with the header `Authorization: Bearer <token>`.
Searches started over MCP appear in the token owner's history.

Use **Revoke token** to block new requests using that token immediately.
Generate a new one and update the client if needed. Account-enabled deployments
use personal tokens in place of the old `BAPSEARCH_MCP_TOKEN` value.

Revoke the token when removing a user from the identity provider. From the
Docker host, run the following command against the running stack using the
exact username sent by the proxy.

```sh
docker compose exec bapsearch /bapsearch revoke-mcp-token alice
```

For a custom reverse proxy, forward the exact `/mcp` endpoint and preserve its
`Authorization` header so bapsearch can validate the token. Apply the usual
proxy sign-in to the web interface and its account API.

### Updating SearXNG

The stack uses the official `searxng/searxng:latest` image. To pull the current
image and update just the SearXNG service, run this from `deploy/`.
[SearXNG container documentation](https://docs.searxng.org/admin/installation-docker.html)

```sh
docker compose up -d --no-deps --pull always searxng
```

### NVIDIA GPU

Complete the standard setup above on a Linux host with Docker Compose, an
NVIDIA GPU, a compatible driver and the
[NVIDIA Container Toolkit](https://docs.nvidia.com/datacenter/cloud-native/container-toolkit/latest/install-guide.html).
Verify that Docker can see the GPU before deploying:

```sh
docker run --rm --gpus all ubuntu nvidia-smi
```

Run the base stack with the [GPU override](../deploy/compose.gpu.yaml). From
`deploy/`:

```sh
docker compose -f compose.yaml -f compose.gpu.yaml config --quiet
docker compose -f compose.yaml -f compose.gpu.yaml up -d --build
docker compose -f compose.yaml -f compose.gpu.yaml logs --tail=100 generator reranker
docker compose -f compose.yaml -f compose.gpu.yaml exec bapsearch /bapsearch check
```

The override swaps both model services to the CUDA build of llama.cpp. Check
their logs for CUDA device detection and layers offloaded to the GPU. Account
settings, hostnames and persisted data are the same as in the base stack.

Both models can share one card and compete for its memory. Set
`GENERATOR_GPU_LAYERS` or `RERANKER_GPU_LAYERS` in `.env` to limit the layers
loaded into VRAM, for example `RERANKER_GPU_LAYERS=12`. Use `0` to keep that
model's layers on the CPU, or reduce `GENERATOR_CONTEXT` if the context takes
too much memory. On a multi-GPU host, you can replace `count: 1` with
`device_ids: ["0"]` for the first model and `device_ids: ["1"]` for the second.
See [Docker's GPU reservation options](https://docs.docker.com/compose/how-tos/gpu-support/).

### External model servers

You can use model servers you already run, such as Ollama or vLLM. Remove
the corresponding model services and their `depends_on` entries, and set
their URLs in `deploy/bapsearch.toml`. The scorer needs a `/rerank` endpoint.
With several inference slots, bapsearch measures at startup whether scoring
passages in parallel pays off.

### Hosted generator (Claude, Gemini)

Set `provider = "anthropic"` or `"gemini"` in `[models.generator]` of
`deploy/bapsearch.toml` (examples in `bapsearch.example.toml`), put the key
in `BAPSEARCH_GENERATOR_API_KEY` (the `.env` file), and remove the
`generator` service (and its name from bapsearch's `depends_on`). bapsearch already reaches the Internet (it reads the
pages), so it reaches the provider too; the reranker stays on the internal
`models` network. What leaves the machine: the question, the passages given
to the answer, and in the advanced mode the plan and reformulation prompts.
The decisions (which passage answers) stay local.

### Choosing a generation model

The **Generation model** menu refreshes when you open **Options**. On a phone,
open **Menu**. The browser asks bapsearch for the configured provider's catalog.
Each search keeps its chosen model for reformulation, synthesis, coverage and
any deep research started from its results. The configured scorer is shared
by all searches, including when it runs on a separate GPU service. If you use
`rank.refine = "judge"` instead of a scorer, the selected generator also judges
the passages.

| Provider | Where the choices come from | Reasoning setting in `models.generator.extra_body` |
|---|---|---|
| Ollama and other OpenAI-compatible servers | [`GET /v1/models`](https://docs.ollama.com/api/openai-compatibility). The standard list may also include models unsuitable for chat. | `reasoning_effort` when the endpoint and model support it. [Ollama controls](https://docs.ollama.com/capabilities/thinking) |
| Anthropic | [Claude Models API](https://platform.claude.com/docs/en/api/models/list) for the configured account. | `output_config = { effort = "low" }` on models that support it. [Claude effort](https://platform.claude.com/docs/en/build-with-claude/effort) |
| Gemini | [Gemini Models API](https://ai.google.dev/api/models), filtered to models advertising `generateContent`. | `reasoning_effort` through the OpenAI-compatible API. Google maps it to a level or a token budget depending on the model. [Gemini thinking controls](https://ai.google.dev/gemini-api/docs/openai#thinking) |

The model selector uses one configured provider and endpoint. The default comes
from `[models.generator].model` or `BAPSEARCH_GENERATOR_MODEL` when set, unless
an administrator has saved a different default. An Ollama deployment can map
its `OLLAMA_MODEL` environment variable to the deployment default.
If the catalog is unavailable, you can still start a search with the default.
Install or remove models through the provider itself.

The per-search selector picks a model. Bapsearch discovers the selected
model's context separately. A configured `context_tokens` override applies
to the configured model.
If Ollama needs to load a selected model before it can report the context,
bapsearch loads it with an empty request. The first answer can take longer.

### Administration

With proxy sign-in enabled, set `BAPSEARCH_ADMIN_USERS=alice,bob` in the Compose
environment or set `admin_users = ["alice", "bob"]` under `[server]` in the
TOML file used by bapsearch. Use the exact usernames sent by the proxy. The
**Options → Administration** link appears for those accounts.

Administrators can change the default generation model and its reasoning effort.
Changes apply to new searches and research immediately and persist in the data
volume. Select **Use deployment setting** to restore a value from the server
configuration. Reasoning levels depend on the chosen model. Searches with an
explicit alternative model use the deployment's reasoning settings for it.

To manage a llama.cpp reranker from the same page, point `[models.scorer]` at
a private llama.cpp router and set `reranker_router = true` under `[server]`
or pass `BAPSEARCH_RERANKER_ROUTER=true` to bapsearch.
Use a persistent llama.cpp cache and a router build with the `POST /models`
download endpoint. In **Administration → GPU reranker**, enter a public GGUF
reference in `owner/repository:quant` format, wait for the download, then
activate the model. bapsearch tests the new model before using it for new
searches or research. The active model is saved in bapsearch's data directory.
[llama.cpp router documentation](https://github.com/ggml-org/llama.cpp/blob/master/tools/server/README.md#router-mode)

### Authentik or another proxy

Any proxy that authenticates and forwards the user in a header works: set
`server.user_header` to that header (Authentik: `X-authentik-username`) and
`server.trusted_proxies` to the proxy's addresses, and make sure the proxy
strips that header from client requests.

If the proxy has a stable name on a private network, you can use
`server.trusted_proxies = ["dns:reverse-proxy"]` instead of a fixed address.
Use a unique name in DNS you control, such as a proxy container's name on a
shared Docker bridge network. Bapsearch resolves it when checking the
authenticated request and requires a single matching address in the
connection's IP family.

## Checks

- `curl -i https://search.example.com/` → a redirect to the sign-in page.
- `curl -i https://search.example.com/mcp` → `401` without the token.
- `docker compose exec bapsearch /bapsearch health` → exit 0.
- No port of bapsearch, SearXNG or the model servers is published:
  `docker compose ps`.
