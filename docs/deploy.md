# Deploying bapsearch

bapsearch is one binary with its web interface inside. It needs:

- a **SearXNG** instance with the JSON format on (`contrib/searxng/settings.yml`);
- a **generator**: any OpenAI-compatible chat server (llama.cpp, Ollama, vLLM…),
  or a hosted model (Claude, Gemini: see below);
- optionally, a **reranker** (llama.cpp `--rerank`, or any server with a
  `/rerank` endpoint): it ranks passages and decides which answer the
  question. Without one, BM25 ranks and the generator reads the best passages.

bapsearch keeps **no passwords**. There are two ways to run it.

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

`/mcp` skips the sign-in page (an MCP client cannot fill it in); bapsearch
checks its bearer token instead.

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
   speed; Qwen3.5-2B Q8_0 writes good cited answers, the 0.8B is faster (see
   docs/refonte.md § 18 for the numbers). The Qwen3.5 GGUF conversions need
   `contrib/chat-templates/qwen3.5-thinking-switch.jinja` so that thinking can
   be switched off.
5. **MCP** (optional): `BAPSEARCH_MCP_TOKEN=$(openssl rand -hex 32)`.
6. Start: `docker compose up -d --build`, then check the model servers:
   `docker compose exec bapsearch /bapsearch check`.

### GPUs, other model servers

The generator and reranker are plain OpenAI-compatible endpoints: replace the
two llama.cpp services by `ghcr.io/ggml-org/llama.cpp:server-cuda` (with
`deploy.resources.reservations.devices`), Ollama or vLLM, or remove them and
point `deploy/bapsearch.toml` at servers you already run. With several slots
on a GPU, bapsearch measures at start-up whether scoring passages in parallel
pays off and uses it only if it does.

### Hosted generator (Claude, Gemini)

Set `provider = "anthropic"` or `"gemini"` in `[models.generator]` of
`deploy/bapsearch.toml` (examples in `bapsearch.example.toml`), put the key
in `BAPSEARCH_GENERATOR_API_KEY` (the `.env` file), and remove the
`generator` service (and its name from bapsearch's `depends_on`). bapsearch already reaches the Internet (it reads the
pages), so it reaches the provider too; the reranker stays on the internal
`models` network. What leaves the machine: the question, the passages given
to the answer, and in the advanced mode the plan and reformulation prompts.
The decisions (which passage answers) stay local.

### Authentik or another proxy

Any proxy that authenticates and forwards the user in a header works: set
`server.user_header` to that header (Authentik: `X-authentik-username`) and
`server.trusted_proxies` to the proxy's addresses, and make sure the proxy
strips that header from client requests.

## Checks

- `curl -i https://search.example.com/` → a redirect to the sign-in page.
- `curl -i https://search.example.com/mcp` → `401` without the token.
- `docker compose exec bapsearch /bapsearch health` → exit 0.
- No port of bapsearch, SearXNG or the model servers is published:
  `docker compose ps`.
