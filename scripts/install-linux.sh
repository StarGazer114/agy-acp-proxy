#!/usr/bin/env bash
set -euo pipefail

# ==============================================================================
# agy-acp-proxy Linux 一键安装 / 升级脚本
#
# 功能：
#   1. 自动识别系统架构 (amd64 / arm64)
#   2. 从 GitHub Releases 下载对应发行版并校验 SHA-256
#   3. 检测系统是否已安装 agy，未安装则自动调用官方脚本安装
#   4. 交互式设置 WebUI 连接密码 / API Key（支持留空自动生成强随机密钥）
#   5. 自动配置 systemd 常驻服务（无 systemd 时生成本地管理脚本）并输出管理命令
#
# 可选环境变量：
#   AGY_PROXY_VERSION         指定版本 tag（默认 latest）
#   AGY_PROXY_DIR             安装目录（root 默认 /opt/agy-acp-proxy，普通用户默认 ~/.local/share/agy-acp-proxy）
#   AGY_PROXY_LISTEN          监听地址（默认 0.0.0.0:8318）
#   AGY_PROXY_API_KEY         直接指定 WebUI 密码 / API Key（跳过交互输入）
#   AGY_PROXY_NON_INTERACTIVE 设为 1 跳过所有交互提示
# ==============================================================================

REPO="${AGY_PROXY_REPO:-StarGazer114/agy-acp-proxy}"
VERSION="${AGY_PROXY_VERSION:-latest}"
SERVICE_NAME="agy-acp-proxy"
NON_INTERACTIVE="${AGY_PROXY_NON_INTERACTIVE:-0}"

if [ -t 1 ]; then
  C_RESET='\033[0m'
  C_BOLD='\033[1m'
  C_GREEN='\033[0;32m'
  C_YELLOW='\033[0;33m'
  C_RED='\033[0;31m'
  C_CYAN='\033[0;36m'
else
  C_RESET='' C_BOLD='' C_GREEN='' C_YELLOW='' C_RED='' C_CYAN=''
fi

info()  { printf "${C_CYAN}[INFO]${C_RESET} %s\n" "$*"; }
ok()    { printf "${C_GREEN}[ OK ]${C_RESET} %s\n" "$*"; }
warn()  { printf "${C_YELLOW}[WARN]${C_RESET} %s\n" "$*"; }
err()   { printf "${C_RED}[ERR ]${C_RESET} %s\n" "$*" >&2; }
die()   { err "$*"; exit 1; }

TMP_DIR="$(mktemp -d)"
cleanup() { rm -rf "$TMP_DIR"; }
trap cleanup EXIT

has_tty() {
  [ "$NON_INTERACTIVE" != "1" ] && [ -r /dev/tty ]
}

prompt_read() {
  local prompt_msg="$1"
  local default_val="${2:-}"
  local reply=""
  if has_tty; then
    printf "%s" "$prompt_msg" >/dev/tty
    IFS= read -r reply </dev/tty || true
  fi
  if [ -z "$reply" ]; then
    reply="$default_val"
  fi
  printf '%s' "$reply"
}

json_escape() {
  local s="$1"
  s="${s//\\/\\\\}"
  s="${s//\"/\\\"}"
  s="${s//$'\n'/\\n}"
  s="${s//$'\r'/\\r}"
  s="${s//$'\t'/\\t}"
  printf '%s' "$s"
}

generate_api_key() {
  local hex=""
  if command -v openssl >/dev/null 2>&1; then
    hex="$(openssl rand -hex 24 2>/dev/null || true)"
  fi
  if [ -z "$hex" ] && [ -r /dev/urandom ]; then
    hex="$(od -An -tx1 -N24 /dev/urandom | tr -d ' \n' || true)"
  fi
  if [ -z "$hex" ] && command -v python3 >/dev/null 2>&1; then
    hex="$(python3 -c 'import secrets; print(secrets.token_hex(24))' 2>/dev/null || true)"
  fi
  if [ -z "$hex" ]; then
    hex="$(date +%s%N)$(hostname | cksum | awk '{print $1}')"
  fi
  printf 'sk-agy-%s' "$hex"
}

# ------------------------------------------------------------------------------
# 1. 检测操作系统、权限与架构
# ------------------------------------------------------------------------------
OS_NAME="$(uname -s)"
if [ "$OS_NAME" != "Linux" ]; then
  die "当前脚本仅适用于 Linux，检测到系统为: ${OS_NAME}"
fi

if [ -n "${TERMUX_VERSION:-}" ] || [ "${PREFIX:-}" = "/data/data/com.termux/files/usr" ]; then
  die "检测到当前运行在 Termux 环境，请改用 scripts/install-termux.sh"
fi

RAW_ARCH="$(uname -m)"
case "$RAW_ARCH" in
  x86_64|amd64)  ARCH="amd64" ;;
  aarch64|arm64) ARCH="arm64" ;;
  *) die "暂不支持的 CPU 架构: ${RAW_ARCH}（支持 amd64 / arm64）" ;;
esac

IS_ROOT=0
SUDO=""
if [ "$(id -u)" -eq 0 ]; then
  IS_ROOT=1
elif command -v sudo >/dev/null 2>&1; then
  SUDO="sudo"
fi

if [ -n "${AGY_PROXY_DIR:-}" ]; then
  INSTALL_DIR="$AGY_PROXY_DIR"
elif [ "$IS_ROOT" -eq 1 ] || [ -n "$SUDO" ]; then
  INSTALL_DIR="/opt/agy-acp-proxy"
else
  INSTALL_DIR="${HOME}/.local/share/agy-acp-proxy"
fi

info "检测到 Linux (${RAW_ARCH} -> ${ARCH})，安装目录: ${INSTALL_DIR}"

for req_cmd in curl tar; do
  if ! command -v "$req_cmd" >/dev/null 2>&1; then
    die "缺少必需命令 '${req_cmd}'，请先安装后重试（例如 apt install -y curl tar）"
  fi
done

# ------------------------------------------------------------------------------
# 2. 检测并自动安装 agy CLI
# ------------------------------------------------------------------------------
find_agy_bin() {
  local cand
  if cand="$(command -v agy 2>/dev/null || true)" && [ -n "$cand" ] && [ -x "$cand" ]; then
    printf '%s' "$cand"
    return 0
  fi
  for cand in "/usr/local/bin/agy" "${HOME}/.local/bin/agy" "/root/.local/bin/agy"; do
    if [ -x "$cand" ]; then
      printf '%s' "$cand"
      return 0
    fi
  done
  return 1
}

AGY_BIN_PATH="$(find_agy_bin || true)"
if [ -n "$AGY_BIN_PATH" ]; then
  AGY_VER="$("$AGY_BIN_PATH" --version 2>/dev/null | head -n 1 || echo "unknown")"
  ok "已检测到本机 agy: ${AGY_BIN_PATH} (${AGY_VER})"
else
  warn "未检测到 agy CLI，正在通过官方安装脚本自动安装..."
  if [ "$IS_ROOT" -eq 1 ]; then
    AGY_TARGET_DIR="/usr/local/bin"
    curl -fsSL https://antigravity.google/cli/install.sh | bash -s -- -d "$AGY_TARGET_DIR"
  elif [ -n "$SUDO" ]; then
    AGY_TARGET_DIR="/usr/local/bin"
    curl -fsSL https://antigravity.google/cli/install.sh | $SUDO bash -s -- -d "$AGY_TARGET_DIR"
  else
    AGY_TARGET_DIR="${HOME}/.local/bin"
    mkdir -p "$AGY_TARGET_DIR"
    curl -fsSL https://antigravity.google/cli/install.sh | bash -s -- -d "$AGY_TARGET_DIR"
  fi
  export PATH="${AGY_TARGET_DIR}:${HOME}/.local/bin:${PATH}"
  AGY_BIN_PATH="$(find_agy_bin || true)"
  if [ -z "$AGY_BIN_PATH" ]; then
    die "agy 自动安装后仍未找到可执行文件，请检查网络或手动安装后重试"
  fi
  AGY_VER="$("$AGY_BIN_PATH" --version 2>/dev/null | head -n 1 || echo "unknown")"
  ok "agy 安装成功: ${AGY_BIN_PATH} (${AGY_VER})"
fi

# ------------------------------------------------------------------------------
# 3. 获取版本并下载对应架构发行版
# ------------------------------------------------------------------------------
resolve_latest_tag() {
  local eff_url tag
  eff_url="$(curl -fsSLI -o /dev/null -w '%{url_effective}' "https://github.com/${REPO}/releases/latest" 2>/dev/null || true)"
  tag="${eff_url##*/}"
  if [ -n "$tag" ] && [ "$tag" != "latest" ] && [ "$tag" != "releases" ]; then
    printf '%s' "$tag"
    return 0
  fi
  tag="$(curl -fsSL "https://api.github.com/repos/${REPO}/releases/latest" 2>/dev/null \
    | sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -n 1 || true)"
  if [ -n "$tag" ]; then
    printf '%s' "$tag"
    return 0
  fi
  return 1
}

if [ "$VERSION" = "latest" ]; then
  info "正在查询 ${REPO} 最新发行版本..."
  TAG="$(resolve_latest_tag)" || die "无法获取最新版本号，请检查 GitHub 网络连通性或设置 AGY_PROXY_VERSION=v0.xx"
else
  TAG="$VERSION"
fi
ok "目标版本: ${TAG}"

ARCHIVE_NAME="agy-acp-proxy-${TAG}-linux-${ARCH}.tar.gz"
BASE_URL="https://github.com/${REPO}/releases/download/${TAG}"
ARCHIVE_PATH="${TMP_DIR}/${ARCHIVE_NAME}"
SUMS_PATH="${TMP_DIR}/SHA256SUMS.txt"

info "正在下载 ${ARCHIVE_NAME}..."
curl -fL --progress-bar "${BASE_URL}/${ARCHIVE_NAME}" -o "$ARCHIVE_PATH" \
  || die "下载发行版失败: ${BASE_URL}/${ARCHIVE_NAME}"

if curl -fsSL "${BASE_URL}/SHA256SUMS.txt" -o "$SUMS_PATH" 2>/dev/null; then
  EXPECTED_SUM="$(awk -v f="$ARCHIVE_NAME" '$2 == f || $2 == ("*" f) {print $1; exit}' "$SUMS_PATH")"
  if [ -n "$EXPECTED_SUM" ]; then
    if command -v sha256sum >/dev/null 2>&1; then
      ACTUAL_SUM="$(sha256sum "$ARCHIVE_PATH" | awk '{print $1}')"
    elif command -v shasum >/dev/null 2>&1; then
      ACTUAL_SUM="$(shasum -a 256 "$ARCHIVE_PATH" | awk '{print $1}')"
    else
      ACTUAL_SUM=""
    fi
    if [ -n "$ACTUAL_SUM" ]; then
      [ "$ACTUAL_SUM" = "$EXPECTED_SUM" ] || die "SHA-256 校验失败！期望 ${EXPECTED_SUM}，实际 ${ACTUAL_SUM}"
      ok "SHA-256 校验通过"
    fi
  fi
fi

EXTRACT_DIR="${TMP_DIR}/extract"
mkdir -p "$EXTRACT_DIR"
tar -xzf "$ARCHIVE_PATH" -C "$EXTRACT_DIR"
[ -f "${EXTRACT_DIR}/agy-acp-proxy" ] || die "压缩包内未找到 agy-acp-proxy 二进制文件"

# 准备安装目录
run_priv() {
  if [ "$IS_ROOT" -eq 1 ]; then
    "$@"
  elif [ -n "$SUDO" ] && [[ "$INSTALL_DIR" == /opt/* || "$INSTALL_DIR" == /usr/* || "$INSTALL_DIR" == /etc/* ]]; then
    $SUDO "$@"
  else
    "$@"
  fi
}

RUN_USER="${SUDO_USER:-$(id -un)}"
RUN_GROUP="$(id -gn "$RUN_USER" 2>/dev/null || id -gn)"

run_priv mkdir -p "$INSTALL_DIR" "${INSTALL_DIR}/gateway-workspace"
if [ "$IS_ROOT" -eq 0 ] && [ -n "$SUDO" ] && [[ "$INSTALL_DIR" == /opt/* ]]; then
  $SUDO chown -R "${RUN_USER}:${RUN_GROUP}" "$INSTALL_DIR"
fi

# 原子替换二进制，避免覆盖运行中文件触发 Text file busy
install -m 0755 "${EXTRACT_DIR}/agy-acp-proxy" "${INSTALL_DIR}/agy-acp-proxy.new" 2>/dev/null \
  || run_priv install -m 0755 "${EXTRACT_DIR}/agy-acp-proxy" "${INSTALL_DIR}/agy-acp-proxy.new"
mv -f "${INSTALL_DIR}/agy-acp-proxy.new" "${INSTALL_DIR}/agy-acp-proxy" 2>/dev/null \
  || run_priv mv -f "${INSTALL_DIR}/agy-acp-proxy.new" "${INSTALL_DIR}/agy-acp-proxy"

if [ -f "${EXTRACT_DIR}/config.example.json" ]; then
  cp -f "${EXTRACT_DIR}/config.example.json" "${INSTALL_DIR}/config.example.json" 2>/dev/null \
    || run_priv cp -f "${EXTRACT_DIR}/config.example.json" "${INSTALL_DIR}/config.example.json"
fi
ok "已安装二进制至 ${INSTALL_DIR}/agy-acp-proxy"

# ------------------------------------------------------------------------------
# 4. 配置 WebUI 连接密码 (api_key) 与 config.json
# ------------------------------------------------------------------------------
CONFIG_PATH="${INSTALL_DIR}/config.json"
LISTEN_ADDR="${AGY_PROXY_LISTEN:-0.0.0.0:8318}"
DISPLAY_API_KEY=""
API_KEY_UPDATED=0

update_existing_api_key() {
  local cfg_file="$1"
  local new_key="$2"
  if command -v python3 >/dev/null 2>&1; then
    python3 - "$cfg_file" "$new_key" <<'PYEOF'
import json, sys
p, key = sys.argv[1], sys.argv[2]
with open(p, "r", encoding="utf-8") as f:
    data = json.load(f)
data["api_key"] = key
data["webui_require_api_key"] = True
with open(p + ".tmp", "w", encoding="utf-8") as f:
    json.dump(data, f, indent=2, ensure_ascii=False)
    f.write("\n")
import os
os.chmod(p + ".tmp", 0o600)
os.replace(p + ".tmp", p)
PYEOF
    return 0
  fi
  return 1
}

if [ -f "$CONFIG_PATH" ]; then
  ok "检测到已有配置文件: ${CONFIG_PATH}（将保留现有配置与隔离账号数据）"
  if [ -n "${AGY_PROXY_API_KEY:-}" ]; then
    if update_existing_api_key "$CONFIG_PATH" "$AGY_PROXY_API_KEY"; then
      DISPLAY_API_KEY="$AGY_PROXY_API_KEY"
      API_KEY_UPDATED=1
      ok "已按环境变量更新 WebUI 连接密码"
    else
      warn "缺少 python3，请手动修改 ${CONFIG_PATH} 中的 api_key"
    fi
  elif has_tty; then
    RESET_PW="$(prompt_read "是否重新设置 WebUI 连接密码？[y/N]: " "N")"
    if [ "$RESET_PW" = "y" ] || [ "$RESET_PW" = "Y" ]; then
      NEW_KEY="$(prompt_read "请输入新的 WebUI 连接密码 / API Key（留空自动生成强随机密钥）: " "")"
      [ -n "$NEW_KEY" ] || NEW_KEY="$(generate_api_key)"
      if update_existing_api_key "$CONFIG_PATH" "$NEW_KEY"; then
        DISPLAY_API_KEY="$NEW_KEY"
        API_KEY_UPDATED=1
        ok "已更新 WebUI 连接密码"
      else
        warn "缺少 python3，无法原地修改 JSON，请手动更新 ${CONFIG_PATH} 中的 api_key"
      fi
    fi
  fi
  # 读取已有监听地址用于最终提示
  EXISTING_LISTEN="$(sed -n 's/.*"listen_addr"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$CONFIG_PATH" | head -n 1 || true)"
  [ -n "$EXISTING_LISTEN" ] && LISTEN_ADDR="$EXISTING_LISTEN"
else
  if [ -n "${AGY_PROXY_API_KEY:-}" ]; then
    FINAL_API_KEY="$AGY_PROXY_API_KEY"
  else
    printf "\n"
    FINAL_API_KEY="$(prompt_read "请设置 WebUI 连接密码 / API Key（直接回车将自动生成强随机密钥）: " "")"
    if [ -z "$FINAL_API_KEY" ]; then
      FINAL_API_KEY="$(generate_api_key)"
      info "已自动生成随机连接密码"
    fi
  fi

  if [ -z "${AGY_PROXY_LISTEN:-}" ] && has_tty; then
    LISTEN_ADDR="$(prompt_read "请设置监听地址（直接回车默认 0.0.0.0:8318；仅本机反代可填 127.0.0.1:8318）: " "0.0.0.0:8318")"
  fi

  ESC_LISTEN="$(json_escape "$LISTEN_ADDR")"
  ESC_KEY="$(json_escape "$FINAL_API_KEY")"
  ESC_AGY="$(json_escape "$AGY_BIN_PATH")"
  ESC_ISO="$(json_escape "${INSTALL_DIR}/agy-isolated")"
  ESC_GW="$(json_escape "${INSTALL_DIR}/gateway-workspace")"
  ESC_SESS="$(json_escape "${INSTALL_DIR}/sessions.json")"

  cat > "${TMP_DIR}/config.json" <<EOF
{
  "listen_addr": "${ESC_LISTEN}",
  "api_key": "${ESC_KEY}",
  "cors_allow_origin": "*",
  "webui_enabled": true,
  "webui_base_path": "/ui",
  "webui_require_api_key": true,
  "agy_bin": "${ESC_AGY}",
  "agy_extra_args": [],
  "isolated_data_dir": "${ESC_ISO}",
  "auto_failover": false,
  "auto_failover_cooldown_seconds": 300,
  "minimal_system_prompt": false,
  "default_mode": "gateway",
  "thinking_format": "reasoning_content",
  "default_model": "",
  "model_aliases": {},
  "stream_include_usage_by_default": true,
  "workspace_dir": "",
  "gateway_workspace_dir": "${ESC_GW}",
  "session_store_path": "${ESC_SESS}",
  "fork_checkpoints": true,
  "checkpoint_depth": 5,
  "rp_warm_regen": false,
  "rp_tail_edit_continuity": false,
  "rp_system_drift_delta": false,
  "max_open_sessions": 64,
  "idle_close_ttl_seconds": 1800,
  "session_persist_ttl_seconds": 86400,
  "janitor_interval_seconds": 60,
  "recent_requests_limit": 2000,
  "request_timeout_seconds": 600,
  "prompt_chunk_max_bytes": 153600,
  "sse_heartbeat_seconds": 15,
  "quota_cache_ttl_seconds": 60,
  "debug": false
}
EOF
  install -m 0600 "${TMP_DIR}/config.json" "$CONFIG_PATH" 2>/dev/null \
    || run_priv install -m 0600 "${TMP_DIR}/config.json" "$CONFIG_PATH"
  if [ "$IS_ROOT" -eq 0 ] && [ -n "$SUDO" ] && [[ "$INSTALL_DIR" == /opt/* ]]; then
    $SUDO chown "${RUN_USER}:${RUN_GROUP}" "$CONFIG_PATH"
  fi
  DISPLAY_API_KEY="$FINAL_API_KEY"
  API_KEY_UPDATED=1
  ok "已生成配置文件: ${CONFIG_PATH} (权限 600)"
fi

# ------------------------------------------------------------------------------
# 5. 配置常驻服务 (systemd 优先，否则生成 ctl.sh)
# ------------------------------------------------------------------------------
SERVICE_MODE="manual"
SYSTEMD_UNIT="/etc/systemd/system/${SERVICE_NAME}.service"
USER_SYSTEMD_UNIT="${HOME}/.config/systemd/user/${SERVICE_NAME}.service"

if command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ]; then
  if [ "$IS_ROOT" -eq 1 ] || [ -n "$SUDO" ]; then
    SERVICE_MODE="systemd-system"
    SVC_USER="$RUN_USER"
    SVC_HOME="$(eval echo "~${SVC_USER}")"
    cat > "${TMP_DIR}/${SERVICE_NAME}.service" <<EOF
[Unit]
Description=AGY ACP to OpenAI Standard API Gateway
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=${SVC_USER}
WorkingDirectory=${INSTALL_DIR}
Environment=HOME=${SVC_HOME}
Environment=PATH=${SVC_HOME}/.local/bin:/usr/local/bin:/usr/bin:/bin
ExecStart=${INSTALL_DIR}/agy-acp-proxy --config ${CONFIG_PATH}
Restart=always
RestartSec=3

[Install]
WantedBy=multi-user.target
EOF
    if [ "$IS_ROOT" -eq 1 ]; then
      install -m 0644 "${TMP_DIR}/${SERVICE_NAME}.service" "$SYSTEMD_UNIT"
      systemctl daemon-reload
      systemctl enable "$SERVICE_NAME" >/dev/null 2>&1 || true
      systemctl restart "$SERVICE_NAME"
    else
      $SUDO install -m 0644 "${TMP_DIR}/${SERVICE_NAME}.service" "$SYSTEMD_UNIT"
      $SUDO systemctl daemon-reload
      $SUDO systemctl enable "$SERVICE_NAME" >/dev/null 2>&1 || true
      $SUDO systemctl restart "$SERVICE_NAME"
    fi
    ok "systemd 系统服务已注册并启动 (${SYSTEMD_UNIT})"
  else
    SERVICE_MODE="systemd-user"
    mkdir -p "${HOME}/.config/systemd/user"
    cat > "$USER_SYSTEMD_UNIT" <<EOF
[Unit]
Description=AGY ACP to OpenAI Standard API Gateway
After=network-online.target

[Service]
Type=simple
WorkingDirectory=${INSTALL_DIR}
Environment=HOME=${HOME}
Environment=PATH=${HOME}/.local/bin:/usr/local/bin:/usr/bin:/bin
ExecStart=${INSTALL_DIR}/agy-acp-proxy --config ${CONFIG_PATH}
Restart=always
RestartSec=3

[Install]
WantedBy=default.target
EOF
    systemctl --user daemon-reload
    systemctl --user enable "$SERVICE_NAME" >/dev/null 2>&1 || true
    systemctl --user restart "$SERVICE_NAME"
    ok "systemd 用户级服务已注册并启动 (${USER_SYSTEMD_UNIT})"
  fi
else
  SERVICE_MODE="ctl"
  CTL_SCRIPT="${INSTALL_DIR}/ctl.sh"
  cat > "$CTL_SCRIPT" <<EOF
#!/usr/bin/env bash
set -euo pipefail
DIR="${INSTALL_DIR}"
BIN="\${DIR}/agy-acp-proxy"
CFG="\${DIR}/config.json"
PIDFILE="\${DIR}/agy-acp-proxy.pid"
LOGFILE="\${DIR}/agy-acp-proxy.log"

is_running() {
  [ -f "\$PIDFILE" ] && kill -0 "\$(cat "\$PIDFILE")" 2>/dev/null
}

case "\${1:-status}" in
  start)
    if is_running; then
      echo "agy-acp-proxy 已在运行 (PID \$(cat "\$PIDFILE"))"
      exit 0
    fi
    nohup "\$BIN" --config "\$CFG" >>"\$LOGFILE" 2>&1 &
    echo \$! > "\$PIDFILE"
    echo "agy-acp-proxy 已启动 (PID \$(cat "\$PIDFILE"))"
    ;;
  stop)
    if is_running; then
      kill "\$(cat "\$PIDFILE")" || true
      rm -f "\$PIDFILE"
      echo "agy-acp-proxy 已停止"
    else
      rm -f "\$PIDFILE"
      echo "agy-acp-proxy 未运行"
    fi
    ;;
  restart)
    "\$0" stop
    sleep 1
    "\$0" start
    ;;
  status)
    if is_running; then
      echo "running (PID \$(cat "\$PIDFILE"))"
    else
      echo "stopped"
      exit 1
    fi
    ;;
  logs)
    tail -n 100 -f "\$LOGFILE"
    ;;
  *)
    echo "用法: \$0 {start|stop|restart|status|logs}"
    exit 1
    ;;
esac
EOF
  chmod 0755 "$CTL_SCRIPT"
  "$CTL_SCRIPT" restart
  ok "未检测到 systemd，已生成管理脚本并后台启动: ${CTL_SCRIPT}"
fi

# ------------------------------------------------------------------------------
# 6. 输出安装摘要与管理命令
# ------------------------------------------------------------------------------
PORT="${LISTEN_ADDR##*:}"
HOST_IP="$(hostname -I 2>/dev/null | awk '{print $1}' || true)"
[ -n "$HOST_IP" ] || HOST_IP="127.0.0.1"
DISPLAY_HOST="127.0.0.1"
if [[ "$LISTEN_ADDR" == 0.0.0.0:* || "$LISTEN_ADDR" == :* ]]; then
  DISPLAY_HOST="$HOST_IP"
else
  DISPLAY_HOST="${LISTEN_ADDR%:*}"
fi

printf "\n"
printf "${C_GREEN}${C_BOLD}======================================================================${C_RESET}\n"
printf "${C_GREEN}${C_BOLD}  agy-acp-proxy (${TAG} / linux-${ARCH}) 安装完成！${C_RESET}\n"
printf "${C_GREEN}${C_BOLD}======================================================================${C_RESET}\n"
printf "  安装目录      : %s\n" "${INSTALL_DIR}"
printf "  配置文件      : %s\n" "${CONFIG_PATH}"
printf "  隔离账号目录  : %s\n" "${INSTALL_DIR}/agy-isolated"
printf "  本机 agy 路径 : %s\n" "${AGY_BIN_PATH}"
printf "  WebUI 地址    : http://%s:%s/ui/\n" "${DISPLAY_HOST}" "${PORT}"
printf "  OpenAI Base   : http://%s:%s/v1\n" "${DISPLAY_HOST}" "${PORT}"
if [ "$API_KEY_UPDATED" -eq 1 ] && [ -n "$DISPLAY_API_KEY" ]; then
  printf "  WebUI 连接密码: ${C_BOLD}%s${C_RESET}  (请妥善保存，同样作为 Bearer API Key)\n" "${DISPLAY_API_KEY}"
else
  printf "  WebUI 连接密码: (沿用原有 config.json 中的 api_key)\n"
fi
printf "\n"
printf "${C_YELLOW}首次使用提示：${C_RESET}请打开 WebUI ->「账号管理」->「+ 登录新账号」完成隔离 Google OAuth 登录（不影响宿主机 agy）。\n"
printf "\n"
printf "${C_BOLD}常用管理命令：${C_RESET}\n"
case "$SERVICE_MODE" in
  systemd-system)
    P_CMD=""
    [ "$IS_ROOT" -eq 0 ] && P_CMD="sudo "
    printf "  查看状态 : %ssystemctl status %s\n" "$P_CMD" "$SERVICE_NAME"
    printf "  启动服务 : %ssystemctl start %s\n" "$P_CMD" "$SERVICE_NAME"
    printf "  停止服务 : %ssystemctl stop %s\n" "$P_CMD" "$SERVICE_NAME"
    printf "  重启服务 : %ssystemctl restart %s\n" "$P_CMD" "$SERVICE_NAME"
    printf "  实时日志 : %sjournalctl -u %s -f\n" "$P_CMD" "$SERVICE_NAME"
    printf "  卸载服务 : %ssystemctl disable --now %s && %srm -f %s && %srm -rf %s\n" \
      "$P_CMD" "$SERVICE_NAME" "$P_CMD" "$SYSTEMD_UNIT" "$P_CMD" "$INSTALL_DIR"
    ;;
  systemd-user)
    printf "  查看状态 : systemctl --user status %s\n" "$SERVICE_NAME"
    printf "  启动服务 : systemctl --user start %s\n" "$SERVICE_NAME"
    printf "  停止服务 : systemctl --user stop %s\n" "$SERVICE_NAME"
    printf "  重启服务 : systemctl --user restart %s\n" "$SERVICE_NAME"
    printf "  实时日志 : journalctl --user -u %s -f\n" "$SERVICE_NAME"
    printf "  卸载服务 : systemctl --user disable --now %s && rm -f %s && rm -rf %s\n" \
      "$SERVICE_NAME" "$USER_SYSTEMD_UNIT" "$INSTALL_DIR"
    ;;
  ctl)
    printf "  查看状态 : %s/ctl.sh status\n" "$INSTALL_DIR"
    printf "  启动服务 : %s/ctl.sh start\n" "$INSTALL_DIR"
    printf "  停止服务 : %s/ctl.sh stop\n" "$INSTALL_DIR"
    printf "  重启服务 : %s/ctl.sh restart\n" "$INSTALL_DIR"
    printf "  实时日志 : %s/ctl.sh logs\n" "$INSTALL_DIR"
    printf "  卸载服务 : %s/ctl.sh stop && rm -rf %s\n" "$INSTALL_DIR" "$INSTALL_DIR"
    ;;
esac
printf "  在线升级 : curl -fsSL https://raw.githubusercontent.com/%s/main/scripts/install-linux.sh | bash\n" "$REPO"
printf "${C_GREEN}${C_BOLD}======================================================================${C_RESET}\n"
