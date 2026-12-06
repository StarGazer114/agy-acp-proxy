# agy-acp-proxy

中文 | [English](README_EN.md)

[![License: GPL v3](https://img.shields.io/badge/License-GPLv3-blue.svg)](LICENSE)

将本机已安装并登录的 **`agy`（Antigravity CLI）** 通过 **ACP（Agent Client Protocol, `agy acp`）** 桥接为 **OpenAI 标准 API** 的轻量网关与可视化控制台（Go 1.19+ 标准库零第三方依赖）。

---

## 核心特性

- **零第三方依赖，直接复用本机 `agy`**：自动在 `--agy-bin`、`AGY_BIN`、`PATH`、`~/.local/bin/agy`、`/root/.local/bin/agy`、`/home/*/.local/bin/agy` 中探测本机 `agy` 二进制。
- **自动前缀哈希缓存与无损会话恢复**：
  - 对 OpenAI `messages` 计算规范化 SHA-256 链式指纹（自动忽略历史 `reasoning_content` 与前导 `<think>...</think>` 差异），无需客户端改动即可自动识别前缀命中。
  - `HIT` 时直接复用同一个 `agy` `sessionId` 并仅发送增量消息。
  - 支持显式会话键（`prompt_cache_key`、`X-Session-Id`、`metadata.session_id`）。
  - 会话指纹与 Token 统计持久化至 `sessions.json`，闲置回收或网关重启后自动调用 `session/resume` 无损恢复。
- **自动多轮分片灌入（绕过 `agy` 单轮 192 KB 硬截断）**：
  - 当单轮 `session/prompt` UTF-8 文本超过 `prompt_chunk_max_bytes`（默认 `153600` ≈ `150 KB`，设为 `0` 可关闭）时，按双换行、单换行、句末标点与合法 UTF-8 字符边界自动拆分成多轮依次灌入，确保超长上下文零丢失。
- **SSE 心跳保活与 HTTP/2 流式兼容**：
  - 在长思考停顿或分片灌入期间，每隔 `sse_heartbeat_seconds`（默认 `15` 秒，设为 `0` 可关闭）自动发送 `: keepalive\n\n` 心跳，降低代理或移动网络断流概率。
- **双模式与 OpenAI `tools` 闭环**：
  - `gateway`（默认）：作为纯大模型 API 网关，隔离空工作区并严格拒绝 `agy` 内置本地工具权限，同时完整支持 OpenAI `tools` / `tool_choice` 流式与非流式函数调用闭环。
  - `agent`：通过 `default_mode`、`X-AGY-Mode: agent` 或模型名 `:agent` 后缀开启 `agy` 原生工具与工作区执行能力。
- **内置 WebUI 控制台（默认 `http://127.0.0.1:8318/ui/`）**：
  - 实时查询并竖向展示当前 `agy` 登录账号的订阅等级与 4 项核心额度：**Gemini 周额度 / Gemini 5h 额度 / Claude 周额度 / Claude 5h 额度**（`/api/quota`）。
  - 展示全局 / 分模型 / 单会话 Token 消耗、Prompt 缓存命中率、最近请求明细、可用模型与别名，支持在线热修改并保存 `config.json`。
  - 支持强制 `api_key` 登录鉴权（HttpOnly HMAC 会话 Cookie + Bearer Token）。

---

## 前置条件

1. 已安装并登录本机 Antigravity CLI（`agy`），可通过 `agy --version` / `agy models` 正常使用。
2. Go 1.19 或更高版本（仅用于从源码编译，编译产物为单文件静态二进制）。

---

## 快速开始

```bash
# 1. 复制示例配置文件
cp config.example.json config.json
chmod 600 config.json

# 2. 生成强随机 API Key 并填入 config.json 的 "api_key"
python3 -c 'import secrets; print("sk-agy-" + secrets.token_hex(24))'

# 3. 编译并启动
make build        # 或: go build -trimpath -o agy-acp-proxy ./cmd/agy-acp-proxy
./agy-acp-proxy
```

程序启动时会自动发现并加载当前目录（或可执行文件同级目录）下的 `config.json`，也可通过 `--config /path/to/config.json` 或环境变量 `AGY_CONFIG` 指定路径。

启动后：
- **OpenAI Base URL**：`http://127.0.0.1:8318/v1`
- **WebUI 控制台**：`http://127.0.0.1:8318/ui/`

---

## 统一配置文件 (`config.json`) 全字段说明

参考模板见 [config.example.json](config.example.json)，共包含以下 25 个可配置项（文件支持 `//` 与 `/* ... */` 注释）：

| JSON 字段 | CLI 参数 | 环境变量 | 默认值 | 说明 |
| :--- | :--- | :--- | :--- | :--- |
| `listen_addr` | `--listen` | `AGY_LISTEN` | `"127.0.0.1:8080"` | HTTP 监听地址（`config.example.json` 中为 `127.0.0.1:8318`） |
| `api_key` | `--api-key` | `AGY_API_KEY` | `""` | Bearer API Key 鉴权密钥（公网暴露时强烈建议必填） |
| `cors_allow_origin` | — | `AGY_CORS_ORIGIN` | `"*"` | HTTP CORS 允许源 |
| `webui_enabled` | `--webui` | `AGY_WEBUI` | `true` | 是否启用内置 WebUI 控制台 |
| `webui_base_path` | `--webui-path` | `AGY_WEBUI_PATH` | `"/ui"` | WebUI 路由前缀 |
| `webui_require_api_key` | `--webui-require-key` | `AGY_WEBUI_REQUIRE_KEY` | `true` | 配置了 `api_key` 时是否强制 WebUI 登录鉴权 |
| `agy_bin` | `--agy-bin` | `AGY_BIN` | `""` | 本地 `agy` 路径（留空自动探测） |
| `agy_extra_args` | — | — | `[]` | 传给 `agy acp` 的额外 CLI 参数数组 |
| `default_mode` | `--mode` | `AGY_MODE` | `"gateway"` | 默认模式：`gateway` 或 `agent` |
| `thinking_format` | `--thinking-format` | `AGY_THINKING_FORMAT` | `"reasoning_content"` | 思考流格式：`reasoning_content` / `think_tags` / `none` |
| `default_model` | `--default-model` | `AGY_DEFAULT_MODEL` | `""` | 请求未指定模型时使用的默认模型 |
| `model_aliases` | — | — | `{...}` | 模型别名映射表（如 `gpt-4o` → `gemini-4-neon-high`） |
| `stream_include_usage_by_default` | — | — | `true` | 流式 SSE 未显式传 `stream_options` 时是否附带 `usage` |
| `workspace_dir` | `--workspace` | `AGY_WORKSPACE` | `""` | `agent` 模式默认工作目录（留空为当前工作目录） |
| `gateway_workspace_dir` | — | `AGY_GATEWAY_WORKSPACE` | `"/tmp/agy-acp-gateway-workspace"` | `gateway` 模式隔离空工作区目录 |
| `session_store_path` | `--session-store` | `AGY_SESSION_STORE` | `"./sessions.json"` | 会话指纹与 Token 统计持久化路径 |
| `max_open_sessions` | `--max-open-sessions` | — | `64` | 内存最大同时保持的 ACP 热会话数 |
| `idle_close_ttl_seconds` | `--idle-close-ttl` | — | `1800` | 空闲多少秒后调用 `session/close` 释放内存 |
| `session_persist_ttl_seconds` | `--session-persist-ttl` | — | `86400` | 持久化索引保留秒数（支持 `session/resume`） |
| `janitor_interval_seconds` | — | — | `60` | 后台会话清理巡检间隔秒数 |
| `recent_requests_limit` | — | — | `100` | WebUI 保留展示的最近请求明细条数 |
| `request_timeout_seconds` | `--request-timeout` | — | `600` | 单次请求超时秒数 |
| `prompt_chunk_max_bytes` | `--prompt-chunk-max-bytes` | `AGY_PROMPT_CHUNK_MAX_BYTES` | `153600` | 单轮 `session/prompt` 最大 UTF-8 字节数，超出自动多轮分片（`0` 关闭） |
| `sse_heartbeat_seconds` | `--sse-heartbeat-seconds` | `AGY_SSE_HEARTBEAT_SECONDS` | `15` | 流式 SSE `: keepalive\n\n` 心跳间隔秒数（`0` 关闭） |
| `quota_cache_ttl_seconds` | `--quota-cache-ttl` | `AGY_QUOTA_CACHE_TTL_SECONDS` | `60` | WebUI 账号额度接口 (`/api/quota`) 的后端缓存秒数（最小 `5`） |
| `debug` | `--debug` | `AGY_DEBUG` | `false` | 是否打印详细 ACP JSON-RPC 调试日志 |

---

## HTTP 接口与诊断头

### OpenAI 兼容接口
- `GET /v1/models`（或 `/models`）：列出本地 `agy` 可用模型及配置的别名。
- `POST /v1/chat/completions`（或 `/chat/completions`）：OpenAI 标准对话接口（支持 `stream: true` SSE、`tools`、`reasoning_effort`、Base64 `image_url`）。
- `GET /v1/sessions` / `DELETE /v1/sessions`（支持 `?id=<session_id>`）：查询或清理缓存会话。

每次 `/v1/chat/completions` 响应都会附带诊断响应头：
- `X-AGY-Session-Id`：实际使用的 `agy` ACP 会话 ID
- `X-AGY-Cache-Status`：`HIT`（热会话命中）、`RESUMED`（`session/resume` 恢复命中）或 `MISS`（新建会话）
- `X-AGY-Cached-Messages`：`已命中前缀消息数/总对话消息数`
- `X-AGY-Mode`：本次生效模式（`gateway` / `agent`）
- `X-AGY-Prompt-Chunks`：本次请求拆分灌入的 `session/prompt` 轮次数（未超阈值时为 `1`）

### WebUI 与管理接口
- `GET /ui/`（可由 `webui_base_path` 配置）：WebUI 控制台页面。
- `GET /ui/login` / `POST /api/auth/login` / `POST /api/auth/logout`：API Key 登录与注销。
- `GET /api/dashboard`：返回运行状态、Token 统计、按模型统计、会话列表、最近请求明细与模型列表。
- `GET /api/quota`：返回当前登录 `agy` 账号的订阅等级与额度状态（已剥离所有 OAuth Token 敏感字段，支持 `?refresh=1` 强制刷新）。
- `POST /api/sessions/close`：释放指定热会话内存（保留恢复索引）。
- `POST /api/stats/reset`：重置统计指标（保留前缀缓存）。
- `GET /api/config` / `PUT /api/config`：读取与热保存配置文件。
- `GET /healthz`：健康检查接口。

---

## Docker 部署（提供 `slim` 与 `full` 两种镜像）

项目提供多架构（`linux/amd64`、`linux/arm64`）Docker 镜像（自动发布至 GHCR）：

| 镜像标签 | 说明 | 适用场景 |
|---|---|---|
| `ghcr.io/stargazer114/agy-acp-proxy:latest` / `:slim` | **轻量镜像（不带 `agy`）**，仅打包网关本体 | 宿主机已安装并登录 `agy`，挂载宿主机二进制与 `~/.gemini` |
| `ghcr.io/stargazer114/agy-acp-proxy:full` | **完整镜像（自带 `agy` 环境）**，镜像内预装 `agy` CLI | 宿主机未安装 `agy`，希望全容器化部署 |

### 方式 1：轻量镜像（挂载宿主机 `agy`，推荐）

```bash
docker compose up -d
```

或手动构建 / 运行：

```bash
docker build --target slim -t agy-acp-proxy:slim .
docker run -d --name agy-acp-proxy --restart unless-stopped \
  -p 127.0.0.1:8318:8318 \
  -v "$(pwd)/data:/data" \
  -v /root/.local/bin/agy:/usr/local/bin/agy:ro \
  -v /root/.gemini:/root/.gemini \
  ghcr.io/stargazer114/agy-acp-proxy:latest
```

### 方式 2：自带 `agy` 环境的完整镜像

```bash
# 启动完整版容器（使用 docker-compose.yml 中的 full profile）
docker compose --profile full up -d agy-acp-proxy-full

# 首次进入容器完成一次 agy 账号登录（登录态持久化在 Docker Volume 中）
docker exec -it agy-acp-proxy-full agy
```

或本地自行构建完整镜像：

```bash
docker build --target full -t agy-acp-proxy:full .
```

> 首次启动时若 `/data/config.json` 不存在，容器入口脚本会自动生成默认配置（监听 `0.0.0.0:8318`、持久化 `/data/sessions.json`）；之后可直接在 WebUI 修改配置并保存。

---

## 生产部署（systemd + Nginx/OpenResty）

仓库的 `deploy/` 目录提供了开箱即用的生产部署模板：

1. **systemd 守护进程**：参考 [deploy/agy-acp-proxy.service.example](deploy/agy-acp-proxy.service.example)，将 `<your-user>` 与路径替换为实际运行 `agy` 登录账号与部署目录后复制至 `/etc/systemd/system/agy-acp-proxy.service` 并启用：
   ```bash
   sudo systemctl daemon-reload
   sudo systemctl enable --now agy-acp-proxy.service
   ```
2. **HTTPS 反向代理（Nginx / OpenResty）**：若通过反代对外提供服务，**必须关闭代理缓冲并加长读写超时**（建议 `600s`），否则长思考与上下文压缩请求会在默认 `60s` 被掐断报 `504`。可直接参考 [deploy/nginx-sse.conf.example](deploy/nginx-sse.conf.example)。

---

## 安全建议与免责声明

- **安全建议**：
  - 如需经反代暴露至公网，**务必**设置高强度 `api_key`，保持 `listen_addr` 仅监听 `127.0.0.1`，并开启 `webui_require_api_key: true`。
  - 切勿将包含真实密钥或会话记录的 `config.json`、`sessions.json`、系统本地的 `~/.gemini/antigravity-cli/antigravity-oauth-token` 提交至代码仓库。
  - `/api/quota` 仅向前端输出脱敏后的账号等级与百分比统计，不返回或记录 `access_token` / `refresh_token`。
- **免责声明**：
  - 本项目为非官方第三方桥接工具，与 Google / Antigravity 官方无任何关联。
  - 本项目不内置也不修改 `agy` 二进制文件，使用前请确认您的使用方式符合 Google Antigravity 相关服务条款与配额限制。

---

## 开源协议

本项目基于 **[GNU General Public License v3.0](LICENSE)** 开源。
