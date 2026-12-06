# agy-acp-proxy

[中文](README.md) | English

[![License: GPL v3](https://img.shields.io/badge/License-GPLv3-blue.svg)](LICENSE)

A lightweight gateway and WebUI dashboard bridging a locally installed and authenticated **`agy` (Antigravity CLI)** via **ACP (Agent Client Protocol, `agy acp`)** into a **standard OpenAI-compatible API** — written purely with the Go 1.19+ standard library and zero third-party Go dependencies.

---

## Key Features

- **Zero external Go dependencies**: Talks directly to your local `agy` binary (`--agy-bin`, `AGY_BIN`, `$PATH`, `~/.local/bin/agy`, `/root/.local/bin/agy`, `/home/*/.local/bin/agy`).
- **Automatic Prefix-Hash Caching & Lossless Session Resume**:
  - Computes canonical SHA-256 chain hashes over OpenAI `messages` (ignoring historical `reasoning_content` and leading `<think>...</think>` blocks) so standard clients reuse sessions automatically without code changes.
  - Reuses the same `agy` `sessionId` on `HIT` and sends **only delta messages**.
  - Supports explicit session affinity keys (`prompt_cache_key`, `X-Session-Id`, `metadata.session_id`).
  - Persists fingerprints and token telemetry in `sessions.json` and restores closed sessions transparently via `session/resume`.
- **Automatic Multi-Turn Chunked Prompt Ingestion (Bypasses `agy`'s 192 KB Per-Turn Limit)**:
  - Whenever a single `session/prompt` UTF-8 text payload exceeds `prompt_chunk_max_bytes` (default `153600` ≈ `150 KB`; `0` disables), it splits cleanly on paragraph, newline, sentence punctuation, and UTF-8 rune boundaries into multiple ingestion turns followed by the final request turn.
- **SSE Keepalive Heartbeat & HTTP/2 Streaming Compatibility**:
  - Emits `: keepalive\n\n` comments every `sse_heartbeat_seconds` (default `15s`; `0` disables) during long reasoning pauses or chunked ingestion to prevent proxy/NAT idle disconnects.
- **Dual Modes (`gateway` / `agent`) & OpenAI Tool-Call Bridge**:
  - `gateway` (default): Stateless LLM API endpoint using an isolated empty workspace and strict rejection of built-in `agy` tools, while supporting external OpenAI `tools` / `tool_choice` via a streaming XML-JSON parser.
  - `agent`: Enables `agy` native workspace/tool execution via `default_mode`, `X-AGY-Mode: agent`, or the `:agent` model suffix.
- **Embedded WebUI Dashboard (default `http://127.0.0.1:8318/ui/`)**:
  - Displays account tier and a compact vertical quota view (**Gemini Weekly / Gemini 5h / Claude Weekly / Claude 5h**) via `/api/quota`.
  - Tracks global, per-model, and per-session tokens, cache hit ratios, recent requests, available models/aliases, and hot-reloadable `config.json` editing.
  - Supports mandatory API key authentication (HttpOnly HMAC session cookie + Bearer token).

---

## Prerequisites

1. Local Antigravity CLI (`agy`) installed and signed in (`agy models` works).
2. Go 1.19+ (for building from source into a single self-contained binary).

---

## Quick Start

```bash
# 1. Copy the example configuration
cp config.example.json config.json
chmod 600 config.json

# 2. Generate a strong random API key and set it as "api_key" in config.json
python3 -c 'import secrets; print("sk-agy-" + secrets.token_hex(24))'

# 3. Build and run
make build        # or: go build -trimpath -o agy-acp-proxy ./cmd/agy-acp-proxy
./agy-acp-proxy
```

On startup, `agy-acp-proxy` automatically searches for `config.json` in the current directory or alongside the binary (or override with `--config` / `AGY_CONFIG`).

Default endpoints:
- **OpenAI Base URL**: `http://127.0.0.1:8318/v1`
- **WebUI Console**: `http://127.0.0.1:8318/ui/`

---

## Configuration Reference (`config.json`)

See [config.example.json](config.example.json) for a full template. JSONC comments (`//` and `/* ... */`) are supported across all 25 fields:

| JSON Key | CLI Flag | Env Var | Default | Description |
| :--- | :--- | :--- | :--- | :--- |
| `listen_addr` | `--listen` | `AGY_LISTEN` | `"127.0.0.1:8080"` | HTTP bind address (`127.0.0.1:8318` in `config.example.json`) |
| `api_key` | `--api-key` | `AGY_API_KEY` | `""` | Optional Bearer API key (strongly recommended for public deployments) |
| `cors_allow_origin` | — | `AGY_CORS_ORIGIN` | `"*"` | CORS `Access-Control-Allow-Origin` value |
| `webui_enabled` | `--webui` | `AGY_WEBUI` | `true` | Enable embedded WebUI dashboard |
| `webui_base_path` | `--webui-path` | `AGY_WEBUI_PATH` | `"/ui"` | WebUI URL prefix |
| `webui_require_api_key` | `--webui-require-key` | `AGY_WEBUI_REQUIRE_KEY` | `true` | Require API key login for WebUI when `api_key` is set |
| `agy_bin` | `--agy-bin` | `AGY_BIN` | `""` | Explicit path to `agy` binary (empty = auto-discover) |
| `agy_extra_args` | — | — | `[]` | Extra CLI arguments passed to `agy acp` |
| `default_mode` | `--mode` | `AGY_MODE` | `"gateway"` | Default execution mode: `gateway` or `agent` |
| `thinking_format` | `--thinking-format` | `AGY_THINKING_FORMAT` | `"reasoning_content"` | Reasoning output format: `reasoning_content`, `think_tags`, or `none` |
| `default_model` | `--default-model` | `AGY_DEFAULT_MODEL` | `""` | Fallback model ID when omitted by client |
| `model_aliases` | — | — | `{...}` | Model ID aliases (e.g. `gpt-4o` → `gemini-4-neon-high`) |
| `stream_include_usage_by_default` | — | — | `true` | Include trailing `usage` chunk in SSE even without `stream_options` |
| `workspace_dir` | `--workspace` | `AGY_WORKSPACE` | `""` | Default working directory for `agent` mode |
| `gateway_workspace_dir` | — | `AGY_GATEWAY_WORKSPACE` | `"/tmp/agy-acp-gateway-workspace"` | Isolated empty workspace directory for `gateway` mode |
| `session_store_path` | `--session-store` | `AGY_SESSION_STORE` | `"./sessions.json"` | Session fingerprint & token stats persistence file |
| `max_open_sessions` | `--max-open-sessions` | — | `64` | Maximum concurrent open ACP sessions in memory |
| `idle_close_ttl_seconds` | `--idle-close-ttl` | — | `1800` | Idle TTL before calling `session/close` |
| `session_persist_ttl_seconds` | `--session-persist-ttl` | — | `86400` | Retention TTL for persisted resumable session metadata |
| `janitor_interval_seconds` | — | — | `60` | Background session cleanup interval (seconds) |
| `recent_requests_limit` | — | — | `100` | Maximum recent request log entries kept for WebUI |
| `request_timeout_seconds` | `--request-timeout` | — | `600` | Per-request execution timeout (seconds) |
| `prompt_chunk_max_bytes` | `--prompt-chunk-max-bytes` | `AGY_PROMPT_CHUNK_MAX_BYTES` | `153600` | Max UTF-8 bytes per `session/prompt` turn before multi-turn chunking (`0` disables) |
| `sse_heartbeat_seconds` | `--sse-heartbeat-seconds` | `AGY_SSE_HEARTBEAT_SECONDS` | `15` | Interval in seconds for SSE `: keepalive\n\n` heartbeats (`0` disables) |
| `quota_cache_ttl_seconds` | `--quota-cache-ttl` | `AGY_QUOTA_CACHE_TTL_SECONDS` | `60` | Backend cache TTL in seconds for `/api/quota` (minimum `5`) |
| `debug` | `--debug` | `AGY_DEBUG` | `false` | Log verbose ACP JSON-RPC frames |

---

## HTTP Endpoints & Diagnostic Headers

### OpenAI-Compatible Endpoints
- `GET /v1/models` (`/models`): List local `agy` models and configured aliases.
- `POST /v1/chat/completions` (`/chat/completions`): Standard Chat Completions (`stream: true` SSE, `tools`, `reasoning_effort`, Base64 `image_url`).
- `GET /v1/sessions` / `DELETE /v1/sessions` (`?id=<session_id>`): Inspect or clear tracked sessions.

Diagnostic response headers returned on `/v1/chat/completions`:
- `X-AGY-Session-Id`: Underlying ACP session ID
- `X-AGY-Cache-Status`: `HIT`, `RESUMED`, or `MISS`
- `X-AGY-Cached-Messages`: `<matched>/<total>`
- `X-AGY-Mode`: Effective mode (`gateway` / `agent`)
- `X-AGY-Prompt-Chunks`: Number of sequential `session/prompt` turns used (`1` for normal requests)

### WebUI & Management Endpoints
- `GET /ui/` (configurable via `webui_base_path`): WebUI dashboard.
- `GET /ui/login` / `POST /api/auth/login` / `POST /api/auth/logout`: API key cookie login & logout.
- `GET /api/dashboard`: Aggregated health, token telemetry, model stats, sessions, recent turns, and model catalog.
- `GET /api/quota`: Account tier and quota snapshot (OAuth tokens stripped; supports `?refresh=1`).
- `POST /api/sessions/close`: Evict an open session from ACP memory while keeping its resume index.
- `POST /api/stats/reset`: Reset counters while keeping prefix cache.
- `GET /api/config` / `PUT /api/config`: Read and hot-reload `config.json`.
- `GET /healthz`: Health check endpoint.

---

## Docker Deployment (`slim` and `full` Images)

Multi-arch (`linux/amd64`, `linux/arm64`) Docker images are published to GHCR with two variants:

| Image Tag | Description | Best For |
|---|---|---|
| `ghcr.io/stargazer114/agy-acp-proxy:latest` / `:slim` | **Slim image (without `agy`)** — gateway binary only | Host already has `agy` installed and authenticated |
| `ghcr.io/stargazer114/agy-acp-proxy:full` | **Full image (with bundled `agy` CLI)** | Pure containerized deployment without installing `agy` on the host |

### Option 1: Slim Image (Mount Host `agy`, Recommended)

```bash
docker compose up -d
```

Or run directly:

```bash
docker run -d --name agy-acp-proxy --restart unless-stopped \
  -p 127.0.0.1:8318:8318 \
  -v "$(pwd)/data:/data" \
  -v /root/.local/bin/agy:/usr/local/bin/agy:ro \
  -v /root/.gemini:/root/.gemini \
  ghcr.io/stargazer114/agy-acp-proxy:latest
```

### Option 2: Full Image (Bundled `agy` Environment)

```bash
# Start the bundled-agy container via the `full` Compose profile
docker compose --profile full up -d agy-acp-proxy-full

# Authenticate agy once inside the container (persisted in the Docker volume)
docker exec -it agy-acp-proxy-full agy
```

To build locally:

```bash
docker build --target slim -t agy-acp-proxy:slim .
docker build --target full -t agy-acp-proxy:full .
```

---

## Production Deployment (systemd + Nginx / OpenResty)

See the templates in `deploy/`:
1. **systemd**: Adapt [deploy/agy-acp-proxy.service.example](deploy/agy-acp-proxy.service.example) for the user running `agy` and install it as `/etc/systemd/system/agy-acp-proxy.service`.
2. **Nginx / OpenResty Reverse Proxy**: Streaming SSE, long reasoning turns, and context-compaction requests require disabling proxy buffering and raising timeouts (e.g., `600s` instead of the default `60s`). See [deploy/nginx-sse.conf.example](deploy/nginx-sse.conf.example).

---

## Security & Disclaimer

- **Security**:
  - Always set a strong `api_key`, keep `listen_addr` bound to `127.0.0.1` behind HTTPS, and keep `webui_require_api_key: true`.
  - Never commit `config.json`, `sessions.json`, or your local OAuth credential file (`~/.gemini/antigravity-cli/antigravity-oauth-token`).
  - `/api/quota` intentionally excludes `access_token` and `refresh_token` fields from responses and logs.
- **Disclaimer**:
  - This project is an independent, unofficial bridge tool and is not affiliated with or endorsed by Google.
  - Ensure your usage complies with Google Antigravity terms of service and applicable quota policies.

---

## License

Licensed under the **[GNU General Public License v3.0](LICENSE)**.
