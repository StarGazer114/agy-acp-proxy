# agy-acp-proxy

[中文](README.md) | English

[![License: GPL v3](https://img.shields.io/badge/License-GPLv3-blue.svg)](LICENSE)

A lightweight gateway and WebUI dashboard bridging a locally installed **`agy` (Antigravity CLI)** via **ACP (Agent Client Protocol, `agy acp`)** into a **standard OpenAI-compatible API** — written purely with the Go 1.19+ standard library, zero third-party Go dependencies, and a fully host-isolated multi-account runtime.

---

## Key Features

- **Host-Isolated Multi-Account Runtime & Native WebUI Google OAuth Login**:
  - Stores all isolated account homes, credentials, and metadata under `isolated_data_dir` (default `./agy-isolated`, `0700` permissions) with per-account `HOME` and `.gemini/antigravity-cli` directories — **never reads or modifies your host `~/.gemini/antigravity-cli`**.
  - Built-in 2-step Google OAuth sign-in inside the WebUI powered by official `agy login --no-browser` (works seamlessly on desktops, mobile devices, LANs, and headless servers).
  - Parallel 4-bucket quota comparison across all signed-in accounts, one-click hot account switching, in-place credential renewal for the same email, and in-flight generation protection (`409 sessions_in_flight`). Sessions are strictly isolated per account and resume cleanly via `session/resume` when switching back.
  - **Opt-In 429 Quota-Exhausted Auto-Failover (`auto_failover`, disabled by default)**: When enabled and the active account hits HTTP `429` / `RESOURCE_EXHAUSTED` / quota exhaustion, automatically puts that `(account, model_family)` pair into cooldown, selects the backup isolated account with the highest remaining quota for that family, and transparently reconstructs the full conversation cleanly (supports pre-output streaming failover without duplicating chunks; returns HTTP `429 quota_exhausted` when disabled or all accounts are exhausted).
- **Strict Base-Model Exposure & Reasoning Effort Routing**:
  - `/v1/models` exposes only canonical base model IDs and configured `model_aliases`, hiding upstream thinking-level variants.
  - Maps `reasoning_effort` / `reasoning.effort` strictly to the matching upstream variant; omitted or `auto` routes thinking models to `medium` (and non-thinking models directly to themselves); direct requests for hidden variant names or unsupported thinking levels return HTTP `400`.
  - Exposes `X-AGY-Routed-Model` and `X-AGY-Reasoning-Effort` diagnostic headers on every completion.
- **Minimal ACP System Prompt Mode (`minimal_system_prompt`)**:
  - Generates a workspace-scoped zero-tool custom agent (`.agents/agents/agy-pure-gateway/agent.md`) inside the isolated gateway workspace and launches `agy acp` with `--include-default-customizations=false --agent agy-pure-gateway`, trimming hidden built-in system prompt tokens from ~8.6k down to ~2.5k (~70% reduction) without affecting normal host `agy` CLI usage.
- **Automatic Prefix-Hash Caching, Fork Checkpoints & Zero-Pollution RP Optimization**:
  - Computes canonical SHA-256 chain hashes over OpenAI `messages` (denoising dynamic timestamps/date/counter lines and ignoring historical `reasoning_content`, `<think>...</think>`, and HTML comments) so standard clients reuse sessions automatically without code changes.
  - `fork_checkpoints` (enabled by default) advances sessions in-place while retaining closed copy-on-write backup checkpoints (`checkpoint_depth`, default `5`), achieving 90%–97% upstream Prompt KV Cache hits while keeping regenerations and edits zero-pollution. Three opt-in aggressive warm-cache toggles (`rp_warm_regen`, `rp_tail_edit_continuity`, `rp_system_drift_delta`) are also available and disabled by default.
  - Supports explicit session affinity keys (`prompt_cache_key`, `X-Session-Id`, `metadata.session_id`), persists fingerprints and telemetry in `sessions.json` with transparent `session/resume`, and synchronously cleans up gateway-owned CLI conversation UUIDs on disk when sessions expire or are deleted.
- **Automatic Multi-Turn Chunked Prompt Ingestion (Bypasses `agy`'s 192 KB Per-Turn Limit)**:
  - Whenever a single `session/prompt` UTF-8 text payload exceeds `prompt_chunk_max_bytes` (default `153600` ≈ `150 KB`; `0` disables), it splits cleanly on paragraph, newline, sentence punctuation, and UTF-8 rune boundaries into multiple ingestion turns followed by the final request turn.
- **SSE Keepalive Heartbeat & HTTP/2 Streaming Compatibility**:
  - Emits `: keepalive\n\n` comments every `sse_heartbeat_seconds` (default `15s`; `0` disables) during long reasoning pauses or chunked ingestion to prevent proxy/NAT idle disconnects.
- **Dual Modes (`gateway` / `agent`) & OpenAI Tool-Call Bridge**:
  - `gateway` (default): Stateless LLM API endpoint using an isolated empty workspace and strict rejection of built-in `agy` tools, while supporting external OpenAI `tools` / `tool_choice` via a streaming XML-JSON parser.
  - `agent`: Enables `agy` native workspace/tool execution via `default_mode`, `X-AGY-Mode: agent`, or the `:agent` model suffix.
- **Vercel Geist Embedded WebUI Dashboard (default `http://127.0.0.1:8318/ui/`)**:
  - **Live Sessions SSE Monitor**: Streams active and recently completed turns via `/api/live-sessions?stream=1` showing real-time phase (`waiting` / `thinking` / `answering` / `completed` / `error`), scrollable latest user prompt, context size, cache hit rate, TTFT, routed model, and reasoning effort (retains finished turn for 5 minutes or until the next request arrives).
  - **4-Bucket Quota Telemetry & Account Manager**: Prefers `agy usage --json` to display **Gemini Weekly / Gemini 5h / Claude Weekly / Claude 5h** quotas, quick account switcher on the overview page, and a dedicated Accounts view for multi-account comparison, sign-in, labeling, removal, 429 Auto-Failover toggle, and cooldown status.
  - **Analytics & Hot Configuration**: Time-range filters, inline SVG token trend charts, per-model/per-session breakdown, collapsible checkpoint groups, visual model-alias editor, automatic/dark/light themes, mobile bottom tab bar, and mandatory API key login (HttpOnly HMAC session cookie + Bearer token).

---

## Prerequisites

1. Local Antigravity CLI (`agy`) installed (`agy --version` works; **no host sign-in required** — accounts are signed in and isolated inside the WebUI).
2. Go 1.19+ (for building from source into a single self-contained binary).

---

## Quick Start

### Option 1: One-Click Install Scripts (Recommended)

The installers auto-detect CPU architecture, download & verify the matching GitHub Release archive, detect and install `agy` if missing, prompt for a WebUI password (`api_key`), register a background service, and print management commands:

```bash
# Linux (amd64 / arm64, configures systemd automatically)
curl -fsSL https://raw.githubusercontent.com/StarGazer114/agy-acp-proxy/main/scripts/install-linux.sh | bash

# Android Termux (arm64 / amd64, configures termux-services / sv automatically)
curl -fsSL https://raw.githubusercontent.com/StarGazer114/agy-acp-proxy/main/scripts/install-termux.sh | bash
```

> Re-running either script upgrades the binary in-place while preserving `config.json`, `sessions.json`, and `agy-isolated/`. Non-interactive installs are supported via environment variables (`AGY_PROXY_API_KEY`, `AGY_PROXY_LISTEN`, `AGY_PROXY_NON_INTERACTIVE=1`).

### Option 2: Build from Source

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
- **WebUI Console**: `http://127.0.0.1:8318/ui/` (open **Accounts** to complete the 2-step isolated Google OAuth sign-in on first launch)
- **OpenAI Base URL**: `http://127.0.0.1:8318/v1` (returns `503 account_not_logged_in` until at least one isolated account is signed in)

---

## Configuration Reference (`config.json`)

See [config.example.json](config.example.json) for a full template. JSONC comments (`//` and `/* ... */`) are supported across all 35 fields:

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
| `isolated_data_dir` | `--isolated-data-dir` | `AGY_ISOLATED_DATA_DIR` | `"./agy-isolated"` | Root directory for isolated `agy` homes and multi-account metadata (relative to `config.json`) |
| `auto_failover` | `--auto-failover` | `AGY_AUTO_FAILOVER` | `false` | Opt-in (default off, hot-reloadable): automatically fail over to the backup account with highest remaining quota on 429 / quota exhaustion |
| `auto_failover_cooldown_seconds` | `--auto-failover-cooldown` | `AGY_AUTO_FAILOVER_COOLDOWN_SECONDS` | `300` | Cooldown seconds per `(account, model_family)` after hitting 429 (minimum `10`) |
| `minimal_system_prompt` | `--minimal-system-prompt` | `AGY_MINIMAL_SYSTEM_PROMPT` | `false` | Use isolated zero-tool custom ACP agent to cut built-in system prompt tokens by ~70% |
| `default_mode` | `--mode` | `AGY_MODE` | `"gateway"` | Default execution mode: `gateway` or `agent` |
| `thinking_format` | `--thinking-format` | `AGY_THINKING_FORMAT` | `"reasoning_content"` | Reasoning output format: `reasoning_content`, `think_tags`, or `none` |
| `default_model` | `--default-model` | `AGY_DEFAULT_MODEL` | `""` | Fallback model ID when omitted by client |
| `model_aliases` | — | — | `{}` | Model ID aliases (e.g. `gpt-4o` → base model or concrete thinking-level variant) |
| `stream_include_usage_by_default` | — | — | `true` | Include trailing `usage` chunk in SSE even without `stream_options` |
| `workspace_dir` | `--workspace` | `AGY_WORKSPACE` | `""` | Default working directory for `agent` mode |
| `gateway_workspace_dir` | — | `AGY_GATEWAY_WORKSPACE` | `"/tmp/agy-acp-gateway-workspace"` | Isolated empty workspace directory for `gateway` mode |
| `session_store_path` | `--session-store` | `AGY_SESSION_STORE` | `"./sessions.json"` | Session fingerprint & token stats persistence file |
| `fork_checkpoints` | `--fork-checkpoints` | `AGY_FORK_CHECKPOINTS` | `true` | Keep closed copy-on-write `session/fork` backup checkpoints for zero-pollution regen/edit cache hits |
| `checkpoint_depth` | `--checkpoint-depth` | `AGY_CHECKPOINT_DEPTH` | `5` | Number of ancestor checkpoints retained per conversation (`1`–`20`) |
| `rp_warm_regen` | `--rp-warm-regen` | `AGY_RP_WARM_REGEN` | `false` | Opt-in (default off): reuse hot session for up to 3 regenerations (keeps KV cache, leaves rejected drafts in server history) |
| `rp_tail_edit_continuity` | `--rp-tail-edit-continuity` | `AGY_RP_TAIL_EDIT_CONTINUITY` | `false` | Opt-in (default off): reuse hot session on minor (≤35%) edits to the last assistant reply via an amendment note |
| `rp_system_drift_delta` | `--rp-system-drift-delta` | `AGY_RP_SYSTEM_DRIFT_DELTA` | `false` | Opt-in (default off): reuse hot session on dynamic Lorebook/system prompt drift via line-level diff delta |
| `max_open_sessions` | `--max-open-sessions` | — | `64` | Maximum concurrent open ACP sessions in memory |
| `idle_close_ttl_seconds` | `--idle-close-ttl` | — | `1800` | Idle TTL before calling `session/close` |
| `session_persist_ttl_seconds` | `--session-persist-ttl` | — | `86400` | Retention TTL for persisted resumable session metadata |
| `janitor_interval_seconds` | — | — | `60` | Background session cleanup interval (seconds) |
| `recent_requests_limit` | — | — | `2000` | Maximum recent request log entries kept for WebUI |
| `request_timeout_seconds` | `--request-timeout` | — | `600` | Per-request execution timeout (seconds) |
| `prompt_chunk_max_bytes` | `--prompt-chunk-max-bytes` | `AGY_PROMPT_CHUNK_MAX_BYTES` | `153600` | Max UTF-8 bytes per `session/prompt` turn before multi-turn chunking (`0` disables) |
| `sse_heartbeat_seconds` | `--sse-heartbeat-seconds` | `AGY_SSE_HEARTBEAT_SECONDS` | `15` | Interval in seconds for SSE `: keepalive\n\n` heartbeats (`0` disables) |
| `quota_cache_ttl_seconds` | `--quota-cache-ttl` | `AGY_QUOTA_CACHE_TTL_SECONDS` | `60` | Backend cache TTL in seconds for `/api/quota` & `/api/accounts` (minimum `5`) |
| `debug` | `--debug` | `AGY_DEBUG` | `false` | Log verbose ACP JSON-RPC frames |

---

## HTTP Endpoints & Diagnostic Headers

### OpenAI-Compatible Endpoints
- `GET /v1/models` (`/models`): List canonical base models available to the active isolated account plus configured `model_aliases`.
- `POST /v1/chat/completions` (`/chat/completions`): Standard Chat Completions (`stream: true` SSE, `tools`, `reasoning_effort` / `reasoning.effort`, Base64 `image_url`).
- `GET /v1/sessions` / `DELETE /v1/sessions` (`?id=<session_id>`): Inspect or clear tracked sessions (also cleans gateway-owned CLI conversation UUIDs on disk).

Diagnostic response headers returned on `/v1/chat/completions`:
- `X-AGY-Session-Id`: Underlying ACP session ID
- `X-AGY-Cache-Status`: `HIT`, `RESUMED`, `FORKED`, or `MISS`
- `X-AGY-Cached-Messages`: `<matched>/<total>`
- `X-AGY-Mode`: Effective mode (`gateway` / `agent`)
- `X-AGY-Prompt-Chunks`: Number of sequential `session/prompt` turns used (`1` for normal requests)
- `X-AGY-Routed-Model`: Resolved upstream ACP model ID (including thinking-level variant)
- `X-AGY-Reasoning-Effort`: Effective reasoning effort level (e.g. `low`, `medium`, `high`, `xhigh`)
- `X-AGY-Account-Id`: Isolated account ID that served the request
- `X-AGY-Failover-Count`: Number of 429 auto-failover switches performed for the request (present when > 0)

### WebUI & Management Endpoints
- `GET /ui/` (configurable via `webui_base_path`): WebUI dashboard.
- `GET /ui/login` / `POST /api/auth/login` / `POST /api/auth/logout` / `POST /api/auth/api-key`: API key cookie login, logout, and key rotation.
- `GET /api/dashboard`: Aggregated health, token telemetry, model stats, sessions, recent turns, model catalog, and active account summary.
- `GET /api/live-sessions` (`?stream=1` or `Accept: text/event-stream`): Snapshot or live SSE stream of active/recently completed generations.
- `GET /api/quota`: Active isolated account tier and 4-bucket quota snapshot (OAuth tokens stripped; supports `?refresh=1`).
- `GET /api/accounts` (`?with_quota=1&refresh=1`): List all isolated accounts with optional parallel quota snapshots.
- `POST /api/accounts/login/start` / `POST /api/accounts/login/complete` / `POST /api/accounts/login/cancel`: 2-step isolated Google OAuth login flow.
- `POST /api/accounts/switch` / `POST /api/accounts/update` / `POST /api/accounts/remove`: Switch active account, update label, or remove account (`force: true` overrides in-flight conflict guard).
- `POST /api/account/reload`: Hot-restart the active isolated `agy acp` subprocess.
- `POST /api/sessions/close`: Evict an open session from ACP memory while keeping its resume index.
- `POST /api/stats/reset`: Reset counters while keeping prefix cache.
- `GET /api/config` / `PUT /api/config`: Read and hot-reload `config.json`.
- `GET /healthz`: Health check endpoint.

---

## Docker Deployment (`slim` and `full` Images)

Multi-arch (`linux/amd64`, `linux/arm64`) Docker images are published to GHCR with two variants:

| Image Tag | Description | Best For |
|---|---|---|
| `ghcr.io/stargazer114/agy-acp-proxy:latest` / `:slim` | **Slim image (without `agy`)** — gateway binary only | Host already has `agy` installed; mount only the `agy` binary and sign in inside the WebUI |
| `ghcr.io/stargazer114/agy-acp-proxy:full` | **Full image (with bundled `agy` CLI)** | Pure containerized deployment without installing `agy` on the host |

### Option 1: Slim Image (Mount Host `agy` Binary, Recommended)

```bash
docker compose up -d
```

Or run directly (all isolated accounts and configs persist inside `./data/agy-isolated`, no host `~/.gemini` mount required):

```bash
docker build --target slim -t agy-acp-proxy:slim .
docker run -d --name agy-acp-proxy --restart unless-stopped \
  -p 127.0.0.1:8318:8318 \
  -v "$(pwd)/data:/data" \
  -v /root/.local/bin/agy:/usr/local/bin/agy:ro \
  ghcr.io/stargazer114/agy-acp-proxy:latest
```

### Option 2: Full Image (Bundled `agy` Environment)

```bash
# Start the bundled-agy container via the `full` Compose profile
docker compose --profile full up -d agy-acp-proxy-full
```

Open the WebUI (`http://127.0.0.1:8318/ui/`), navigate to **Accounts**, and complete Google OAuth sign-in. Isolated account credentials are persisted under `./data/agy-isolated`.

To build locally:

```bash
docker build --target full -t agy-acp-proxy:full .
```

> On first start, if `/data/config.json` does not exist, the container entrypoint generates a default config (`listen_addr: 0.0.0.0:8318`, `/data/sessions.json`, `/data/agy-isolated`).

---

## Production Deployment (systemd + Nginx / OpenResty)

See the templates in `deploy/`:
1. **systemd**: Adapt [deploy/agy-acp-proxy.service.example](deploy/agy-acp-proxy.service.example) for the service user and install it as `/etc/systemd/system/agy-acp-proxy.service`.
2. **Nginx / OpenResty Reverse Proxy**: Streaming SSE, live session monitoring, long reasoning turns, and context-compaction requests require disabling proxy buffering and raising timeouts (e.g., `600s` instead of the default `60s`). See [deploy/nginx-sse.conf.example](deploy/nginx-sse.conf.example).

---

## Security & Disclaimer

- **Security**:
  - Always set a strong `api_key`, keep `listen_addr` bound to `127.0.0.1` behind HTTPS, and keep `webui_require_api_key: true`.
  - Never commit `config.json`, `sessions.json`, or `agy-isolated/` (which stores isolated OAuth tokens under `0700` permissions).
  - `accounts.json`, `/api/quota`, and `/api/accounts` intentionally exclude `access_token` and `refresh_token` fields from responses and logs.
- **Disclaimer**:
  - This project is an independent, unofficial bridge tool and is not affiliated with or endorsed by Google.
  - Ensure your usage complies with Google Antigravity terms of service and applicable quota policies.

---

## License

Licensed under the **[GNU General Public License v3.0](LICENSE)**.
