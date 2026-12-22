# agy-acp-proxy

中文 | [English](README_EN.md)

[![License: GPL v3](https://img.shields.io/badge/License-GPLv3-blue.svg)](LICENSE)

将本机已安装的 **`agy`（Antigravity CLI）** 通过 **ACP（Agent Client Protocol, `agy acp`）** 桥接为 **OpenAI 标准 API** 的轻量网关与可视化控制台（Go 1.19+ 标准库零第三方依赖，完全与宿主机隔离的多账号运行实例）。

---

## 核心特性

- **完全与宿主隔离的多账号实例与 WebUI 原生登录**：
  - 所有运行时凭证、配置与会话均存放在独立的 `isolated_data_dir`（默认 `./agy-isolated`，`0700` 权限）中，按账号隔离 `HOME` 与 `.gemini/antigravity-cli`，**绝不读写宿主机 `~/.gemini/antigravity-cli`**。
  - WebUI 内置 2 步 Google OAuth 登录（基于官方 `agy login --no-browser`，PC、手机、局域网与无头服务器均可直接扫码/跳转授权并粘贴回调码）。
  - 支持多账号 4 项实时额度并行对比、一键热切号、同邮箱原地续期，切号/删除活跃账号时自动校验在途请求（`409 sessions_in_flight` 二次确认保护）；会话按账号严格隔离，切回原账号可继续 `session/resume` 复用缓存。
  - **可选 429 额度耗尽自动故障转移（`auto_failover`，默认关闭）**：开启后当活跃账号触发 HTTP `429` / `RESOURCE_EXHAUSTED` / 限额错误时，自动标记该账号对应模型族（Gemini / Claude）进入冷却，优先切换至剩余额度最高的备用隔离账号并在新账号上无损重建完整上下文（流式请求在未吐字前亦可无缝切号重试，已吐字后不重复拼接）；未开启或全部账号耗尽时规范返回 HTTP `429`（`quota_exhausted`）。
- **严格基础模型暴露与思考档位路由**：
  - `/v1/models` 仅暴露原名基础模型与自定义 `model_aliases`，隐藏上游思考档位变体。
  - 按请求中的 `reasoning_effort` / `reasoning.effort` 严格映射至对应上游变体；省略或 `auto` 时思考模型默认路由至 `medium`（非思考模型直接路由自身）；直接请求隐藏变体名或不存在的思考档位返回 HTTP `400`。
  - 响应头显式返回 `X-AGY-Routed-Model` 与 `X-AGY-Reasoning-Effort` 便于排障。
- **极简 ACP 系统提示词模式（`minimal_system_prompt`）**：
  - 开启后在网关独立工作区自动生成零工具自定义 Agent（`.agents/agents/agy-pure-gateway/agent.md`），启动 `agy acp` 时附加 `--include-default-customizations=false --agent agy-pure-gateway`，可剥离内置编码工具与默认规则，将隐藏系统提示词输入 Token 从 ~8.6k 降至 ~2.5k（降幅约 70%），且不影响宿主机正常使用 `agy`。
- **自动前缀哈希缓存、检查点与零污染 RP 优化**：
  - 对 OpenAI `messages` 计算规范化 SHA-256 链式指纹（自动去噪动态日期/时钟/计数行、忽略历史 `reasoning_content`、`<think>...</think>` 与 HTML 注释），无需客户端改动即可自动识别前缀命中。
  - `fork_checkpoints`（默认开启）采用「原位推进 + 静默关闭态备份检查点」（默认保留深度 `checkpoint_depth: 5`），在正常续聊保持 90%–97% 上游 Prompt KV Cache 命中的同时，确保重生成与编辑回溯零污染；另提供 3 项默认关闭的激进热缓存开关（`rp_warm_regen`、`rp_tail_edit_continuity`、`rp_system_drift_delta`）。
  - 支持显式会话键（`prompt_cache_key`、`X-Session-Id`、`metadata.session_id`）；会话索引持久化至 `sessions.json`，闲置回收或网关重启后自动 `session/resume` 无损恢复；删除/过期/裁剪会话时同步清理对应隔离账号下的 `agy` 磁盘会话 UUID。
- **自动多轮分片灌入（绕过 `agy` 单轮 192 KB 硬截断）**：
  - 当单轮 `session/prompt` UTF-8 文本超过 `prompt_chunk_max_bytes`（默认 `153600` ≈ `150 KB`，设为 `0` 可关闭）时，按双换行、单换行、句末标点与合法 UTF-8 字符边界自动拆分成多轮依次灌入，确保超长上下文零丢失。
- **SSE 心跳保活与 HTTP/2 流式兼容**：
  - 在长思考停顿或分片灌入期间，每隔 `sse_heartbeat_seconds`（默认 `15` 秒，设为 `0` 可关闭）自动发送 `: keepalive\n\n` 心跳，降低代理或移动网络断流概率。
- **双模式与 OpenAI `tools` 闭环**：
  - `gateway`（默认）：作为纯大模型 API 网关，隔离空工作区并严格拒绝 `agy` 内置本地工具权限，同时完整支持 OpenAI `tools` / `tool_choice` 流式与非流式函数调用闭环。
  - `agent`：通过 `default_mode`、`X-AGY-Mode: agent` 或模型名 `:agent` 后缀开启 `agy` 原生工具与工作区执行能力。
- **Vercel Geist 风格内置 WebUI 控制台（默认 `http://127.0.0.1:8318/ui/`）**：
  - **实时会话监控（SSE）**：位于总览页顶部，通过 `/api/live-sessions?stream=1` 实时显示 `等待首字中` / `思考中` / `生成中` / `已完成` / `已中断`、最新用户提示词、上下文长度、缓存命中率、TTFT 与思考档位（生成结束后保留展示 5 分钟或被新请求覆盖）。
  - **完整 4 项额度与多账号管理**：优先调用 `agy usage --json` 展示 **Gemini 周额度 / Gemini 5h 额度 / Claude 周额度 / Claude 5h 额度**，总览支持快捷切号，独立的「账号管理」页支持全账号额度对比、登录、备注、删除、429 自动故障转移一键开关与冷却状态展示。
  - **可视化遥测与热配置**：内置时间范围筛选、纯内联 SVG Token 趋势图、分模型/单会话统计、检查点分组折叠、可视化模型别名编辑器、自动/深色/浅色主题及移动端底部导航；支持强制 `api_key` 登录鉴权（HttpOnly HMAC Cookie + Bearer Token）。

---

## 前置条件

1. 本机已安装 Antigravity CLI（`agy`），可通过 `agy --version` 运行（**无需**在宿主机预先登录，账号在启动后的 WebUI 内独立登录管理）。
2. Go 1.19 或更高版本（仅用于从源码编译，编译产物为单文件静态二进制）。

---

## 快速开始

### 方式 1：一键安装脚本（推荐）

脚本会自动识别 CPU 架构、从 GitHub Releases 下载并校验对应发行版、检测并自动安装缺失的 `agy`、交互式设置 WebUI 连接密码（`api_key`）、注册常驻服务并输出管理命令：

```bash
# Linux（支持 amd64 / arm64，自动配置 systemd）
curl -fsSL https://raw.githubusercontent.com/StarGazer114/agy-acp-proxy/main/scripts/install-linux.sh | bash

# Android Termux（支持 arm64 / amd64，自动配置 termux-services / sv）
curl -fsSL https://raw.githubusercontent.com/StarGazer114/agy-acp-proxy/main/scripts/install-termux.sh | bash
```

> 支持重复运行实现保留配置与隔离账号的无损升级；也支持通过环境变量非交互安装（如 `AGY_PROXY_API_KEY="your-pass" AGY_PROXY_LISTEN="0.0.0.0:8318"`）。

### 方式 2：从源码手动编译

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
- **WebUI 控制台**：`http://127.0.0.1:8318/ui/`（首次使用请进入「账号管理」点击添加账号，按 2 步引导完成隔离 Google OAuth 登录）
- **OpenAI Base URL**：`http://127.0.0.1:8318/v1`（在未登录任何隔离账号前，`/v1/models` 与 `/v1/chat/completions` 会返回 `503 account_not_logged_in`）

---

## 统一配置文件 (`config.json`) 全字段说明

参考模板见 [config.example.json](config.example.json)，共包含以下 35 个可配置项（文件支持 `//` 与 `/* ... */` 注释）：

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
| `isolated_data_dir` | `--isolated-data-dir` | `AGY_ISOLATED_DATA_DIR` | `"./agy-isolated"` | 隔离运行实例根目录（相对路径基于 `config.json` 所在目录解析） |
| `auto_failover` | `--auto-failover` | `AGY_AUTO_FAILOVER` | `false` | 可选（默认关，热生效）：命中 429 / 额度耗尽时自动切换至同模型族剩余额度最高的备用账号并无损重建上下文 |
| `auto_failover_cooldown_seconds` | `--auto-failover-cooldown` | `AGY_AUTO_FAILOVER_COOLDOWN_SECONDS` | `300` | 账号触发 429 后对该模型族的冷却秒数（最小 `10`） |
| `minimal_system_prompt` | `--minimal-system-prompt` | `AGY_MINIMAL_SYSTEM_PROMPT` | `false` | 开启极简零工具自定义 ACP Agent，削减约 70% 内置系统提示词开销 |
| `default_mode` | `--mode` | `AGY_MODE` | `"gateway"` | 默认模式：`gateway` 或 `agent` |
| `thinking_format` | `--thinking-format` | `AGY_THINKING_FORMAT` | `"reasoning_content"` | 思考流格式：`reasoning_content` / `think_tags` / `none` |
| `default_model` | `--default-model` | `AGY_DEFAULT_MODEL` | `""` | 请求未指定模型时使用的默认模型 |
| `model_aliases` | — | — | `{}` | 模型别名映射表（如 `gpt-4o` → 基础模型或指定思考档位变体） |
| `stream_include_usage_by_default` | — | — | `true` | 流式 SSE 未显式传 `stream_options` 时是否附带 `usage` |
| `workspace_dir` | `--workspace` | `AGY_WORKSPACE` | `""` | `agent` 模式默认工作目录（留空为当前工作目录） |
| `gateway_workspace_dir` | — | `AGY_GATEWAY_WORKSPACE` | `"/tmp/agy-acp-gateway-workspace"` | `gateway` 模式隔离空工作区目录 |
| `session_store_path` | `--session-store` | `AGY_SESSION_STORE` | `"./sessions.json"` | 会话指纹与 Token 统计持久化路径 |
| `fork_checkpoints` | `--fork-checkpoints` | `AGY_FORK_CHECKPOINTS` | `true` | 开启写时复制检查点（原位推进 + 静默备份检查点），支持零污染编辑/重生成命中缓存 |
| `checkpoint_depth` | `--checkpoint-depth` | `AGY_CHECKPOINT_DEPTH` | `5` | 每条会话保留的祖先检查点数量（范围 `1`–`20`） |
| `rp_warm_regen` | `--rp-warm-regen` | `AGY_RP_WARM_REGEN` | `false` | 可选（默认关）：连续重生成最多 3 次直接复用热会话以保 KV Cache（会在服务端历史残留被弃用的废稿） |
| `rp_tail_edit_continuity` | `--rp-tail-edit-continuity` | `AGY_RP_TAIL_EDIT_CONTINUITY` | `false` | 可选（默认关）：微调上一轮助手回复（改动 ≤35%）时向热会话注入修订说明以保缓存 |
| `rp_system_drift_delta` | `--rp-system-drift-delta` | `AGY_RP_SYSTEM_DRIFT_DELTA` | `false` | 可选（默认关）：动态世界书/System Prompt 漂移时发送行级 diff 增量以保缓存 |
| `max_open_sessions` | `--max-open-sessions` | — | `64` | 内存最大同时保持的 ACP 热会话数 |
| `idle_close_ttl_seconds` | `--idle-close-ttl` | — | `1800` | 空闲多少秒后调用 `session/close` 释放内存 |
| `session_persist_ttl_seconds` | `--session-persist-ttl` | — | `86400` | 持久化索引保留秒数（支持 `session/resume`） |
| `janitor_interval_seconds` | — | — | `60` | 后台会话清理巡检间隔秒数 |
| `recent_requests_limit` | — | — | `2000` | WebUI 保留展示的最近请求明细条数 |
| `request_timeout_seconds` | `--request-timeout` | — | `600` | 单次请求超时秒数 |
| `prompt_chunk_max_bytes` | `--prompt-chunk-max-bytes` | `AGY_PROMPT_CHUNK_MAX_BYTES` | `153600` | 单轮 `session/prompt` 最大 UTF-8 字节数，超出自动多轮分片（`0` 关闭） |
| `sse_heartbeat_seconds` | `--sse-heartbeat-seconds` | `AGY_SSE_HEARTBEAT_SECONDS` | `15` | 流式 SSE `: keepalive\n\n` 心跳间隔秒数（`0` 关闭） |
| `quota_cache_ttl_seconds` | `--quota-cache-ttl` | `AGY_QUOTA_CACHE_TTL_SECONDS` | `60` | 账号额度接口 (`/api/quota`、`/api/accounts`) 的后端缓存秒数（最小 `5`） |
| `debug` | `--debug` | `AGY_DEBUG` | `false` | 是否打印详细 ACP JSON-RPC 调试日志 |

---

## HTTP 接口与诊断头

### OpenAI 兼容接口
- `GET /v1/models`（或 `/models`）：仅列出当前活跃隔离账号可用的原名基础模型与自定义 `model_aliases`。
- `POST /v1/chat/completions`（或 `/chat/completions`）：OpenAI 标准对话接口（支持 `stream: true` SSE、`tools`、`reasoning_effort` / `reasoning.effort`、Base64 `image_url`）。
- `GET /v1/sessions` / `DELETE /v1/sessions`（支持 `?id=<session_id>`）：查询或清理缓存会话（同步清理对应隔离账号的 `agy` 磁盘会话）。

每次 `/v1/chat/completions` 响应都会附带诊断响应头：
- `X-AGY-Session-Id`：实际使用的 `agy` ACP 会话 ID
- `X-AGY-Cache-Status`：`HIT`（热会话命中）、`RESUMED`（`session/resume` 恢复命中）、`FORKED`（从检查点分叉命中）或 `MISS`（新建会话）
- `X-AGY-Cached-Messages`：`已命中前缀消息数/总对话消息数`
- `X-AGY-Mode`：本次生效模式（`gateway` / `agent`）
- `X-AGY-Prompt-Chunks`：本次请求拆分灌入的 `session/prompt` 轮次数（未超阈值时为 `1`）
- `X-AGY-Routed-Model`：实际路由到的上游 ACP 模型 ID（含思考档位变体）
- `X-AGY-Reasoning-Effort`：本次生效的思考强度（如 `low` / `medium` / `high` / `xhigh`）
- `X-AGY-Account-Id`：实际处理本次请求的隔离账号 ID
- `X-AGY-Failover-Count`：本次请求触发 429 自动故障转移切换的次数（发生切号时返回）

### WebUI 与管理接口
- `GET /ui/`（可由 `webui_base_path` 配置）：WebUI 控制台页面。
- `GET /ui/login` / `POST /api/auth/login` / `POST /api/auth/logout` / `POST /api/auth/api-key`：API Key 登录、注销与在线修改密钥。
- `GET /api/dashboard`：返回运行状态、Token 统计、按模型统计、会话列表、最近请求明细、模型列表与活跃账号摘要。
- `GET /api/live-sessions`（支持 `?stream=1` 或 `Accept: text/event-stream`）：实时会话状态快照与 SSE 推送流。
- `GET /api/quota`：返回当前活跃隔离账号的订阅等级与 4 项实时额度（支持 `?refresh=1` 强制刷新）。
- `GET /api/accounts`（支持 `?with_quota=1&refresh=1`）：列出所有隔离账号及各自独立额度快照。
- `POST /api/accounts/login/start` / `POST /api/accounts/login/complete` / `POST /api/accounts/login/cancel`：2 步 Google OAuth 登录流程控制。
- `POST /api/accounts/switch` / `POST /api/accounts/update` / `POST /api/accounts/remove`：切换活跃账号、修改备注或删除账号（支持 `force: true` 覆盖在途请求保护）。
- `POST /api/account/reload`：热重载当前隔离账号的 ACP 子进程。
- `POST /api/sessions/close`：释放指定热会话内存（保留恢复索引）。
- `POST /api/stats/reset`：重置统计指标（保留前缀缓存）。
- `GET /api/config` / `PUT /api/config`：读取与热保存配置文件。
- `GET /healthz`：健康检查接口。

---

## Docker 部署（提供 `slim` 与 `full` 两种镜像）

项目提供多架构（`linux/amd64`、`linux/arm64`）Docker 镜像（自动发布至 GHCR）：

| 镜像标签 | 说明 | 适用场景 |
|---|---|---|
| `ghcr.io/stargazer114/agy-acp-proxy:latest` / `:slim` | **轻量镜像（不带 `agy`）**，仅打包网关本体 | 宿主机已安装 `agy`，仅挂载宿主机 `agy` 二进制，账号在容器内 WebUI 独立登录 |
| `ghcr.io/stargazer114/agy-acp-proxy:full` | **完整镜像（自带 `agy` 环境）**，镜像内预装 `agy` CLI | 宿主机未安装 `agy`，希望全容器化部署 |

### 方式 1：轻量镜像（挂载宿主机 `agy` 二进制，推荐）

```bash
docker compose up -d
```

或手动构建 / 运行（隔离账号凭证与配置均持久化在 `./data` 目录内，无需挂载宿主机 `~/.gemini`）：

```bash
docker build --target slim -t agy-acp-proxy:slim .
docker run -d --name agy-acp-proxy --restart unless-stopped \
  -p 127.0.0.1:8318:8318 \
  -v "$(pwd)/data:/data" \
  -v /root/.local/bin/agy:/usr/local/bin/agy:ro \
  ghcr.io/stargazer114/agy-acp-proxy:latest
```

### 方式 2：自带 `agy` 环境的完整镜像

```bash
# 启动完整版容器（使用 docker-compose.yml 中的 full profile）
docker compose --profile full up -d agy-acp-proxy-full
```

启动后直接访问 WebUI（`http://127.0.0.1:8318/ui/`）进入「账号管理」完成 Google OAuth 登录即可，所有隔离账号凭证均持久化在 `./data/agy-isolated`。

本地自行构建完整镜像：

```bash
docker build --target full -t agy-acp-proxy:full .
```

> 首次启动时若 `/data/config.json` 不存在，容器入口脚本会自动生成默认配置（监听 `0.0.0.0:8318`、持久化 `/data/sessions.json` 与 `/data/agy-isolated`）；之后可直接在 WebUI 修改配置并保存。

---

## 生产部署（systemd + Nginx/OpenResty）

仓库的 `deploy/` 目录提供了开箱即用的生产部署模板：

1. **systemd 守护进程**：参考 [deploy/agy-acp-proxy.service.example](deploy/agy-acp-proxy.service.example)，将 `<your-user>` 与路径替换为实际运行用户与部署目录后复制至 `/etc/systemd/system/agy-acp-proxy.service` 并启用：
   ```bash
   sudo systemctl daemon-reload
   sudo systemctl enable --now agy-acp-proxy.service
   ```
2. **HTTPS 反向代理（Nginx / OpenResty）**：若通过反代对外提供服务，**必须关闭代理缓冲并加长读写超时**（建议 `600s`），否则长思考、实时 SSE 与上下文压缩请求会在默认 `60s` 被掐断报 `504`。可直接参考 [deploy/nginx-sse.conf.example](deploy/nginx-sse.conf.example)。

---

## 安全建议与免责声明

- **安全建议**：
  - 如需经反代暴露至公网，**务必**设置高强度 `api_key`，保持 `listen_addr` 仅监听 `127.0.0.1`，并开启 `webui_require_api_key: true`。
  - 切勿将包含真实密钥、会话记录或隔离凭证的 `config.json`、`sessions.json`、`agy-isolated/` 提交至代码仓库。
  - 网关所有隔离账号目录均以 `0700` 权限创建；`accounts.json` 与 `/api/quota`、`/api/accounts` 仅输出脱敏后的账号元数据与额度统计，绝不返回或记录 `access_token` / `refresh_token`。
- **免责声明**：
  - 本项目为非官方第三方桥接工具，与 Google / Antigravity 官方无任何关联。
  - 本项目不内置也不修改 `agy` 二进制文件，使用前请确认您的使用方式符合 Google Antigravity 相关服务条款与配额限制。

---

## 开源协议

本项目基于 **[GNU General Public License v3.0](LICENSE)** 开源。
