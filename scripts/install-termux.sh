#!/usr/bin/env bash
set -euo pipefail

# ==============================================================================
# agy-acp-proxy Android Termux 一键安装 / 升级脚本
#
# 功能：
#   1. 自动识别 Termux 架构 (arm64 / amd64)
#   2. 从 GitHub Releases 下载对应发行版（优先 android-<arch>，自动兼容回退 linux-<arch>）并校验 SHA-256
#   3. 检测系统是否已安装 agy，未安装则自动安装至 ~/.local/bin/agy
#   4. 交互式设置 WebUI 连接密码 / API Key（支持留空自动生成强随机密钥）
#   5. 自动安装并配置 termux-services (runsv / sv) 常驻托管服务，并输出管理命令
#
# 可选环境变量：
#   AGY_PROXY_VERSION         指定版本 tag（默认 latest）
#   AGY_PROXY_DIR             安装目录（默认 $HOME/agy-acp-proxy）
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

# ------------------------------------------------------------------------------
# 1. 检测 Termux 环境、架构与基础依赖
# ------------------------------------------------------------------------------
if [ -z "${PREFIX:-}" ] || [ ! -d "$PREFIX" ]; then
  die "当前脚本仅适用于 Android Termux，请改用 scripts/install-linux.sh"
fi

export TMPDIR="${TMPDIR:-${PREFIX}/tmp}"
mkdir -p "$TMPDIR"

TMP_DIR="$(mktemp -d "${TMPDIR}/agy-install.XXXXXX")"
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
    hex="$(date +%s%N)$$termux"
  fi
  printf 'sk-agy-%s' "$hex"
}

RAW_ARCH="$(uname -m)"
case "$RAW_ARCH" in
  aarch64|arm64) ARCH="arm64" ;;
  x86_64|amd64)  ARCH="amd64" ;;
  *) die "暂不支持的 Termux CPU 架构: ${RAW_ARCH}（支持 arm64 / amd64）" ;;
esac

INSTALL_DIR="${AGY_PROXY_DIR:-${HOME}/agy-acp-proxy}"
info "检测到 Android Termux (${RAW_ARCH} -> ${ARCH})，安装目录: ${INSTALL_DIR}"

# 安装缺失的基础依赖与 termux-services
NEED_PKGS=()
FRESH_TERMUX_SERVICES=0
command -v curl >/dev/null 2>&1    || NEED_PKGS+=("curl")
command -v tar >/dev/null 2>&1     || NEED_PKGS+=("tar")
command -v openssl >/dev/null 2>&1 || NEED_PKGS+=("openssl-tool")
if ! command -v sv >/dev/null 2>&1 || ! command -v runsv >/dev/null 2>&1; then
  NEED_PKGS+=("termux-services")
  FRESH_TERMUX_SERVICES=1
fi

if [ "${#NEED_PKGS[@]}" -gt 0 ]; then
  info "正在通过 pkg 安装依赖: ${NEED_PKGS[*]}..."
  pkg update -y >/dev/null 2>&1 || true
  pkg install -y "${NEED_PKGS[@]}"
  ok "依赖安装完成"
fi

# ------------------------------------------------------------------------------
# 2. 检测并自动安装 agy CLI
# ------------------------------------------------------------------------------
find_agy_bin() {
  local cand
  if cand="$(command -v agy 2>/dev/null || true)" && [ -n "$cand" ] && [ -x "$cand" ]; then
    printf '%s' "$cand"
    return 0
  fi
  for cand in "${HOME}/.local/bin/agy" "${PREFIX}/bin/agy"; do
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
  warn "未检测到 agy CLI，正在通过官方脚本自动安装至 ${HOME}/.local/bin/agy..."
  mkdir -p "${HOME}/.local/bin"
  export PATH="${HOME}/.local/bin:${PATH}"
  curl -fsSL https://antigravity.google/cli/install.sh | bash -s -- -d "${HOME}/.local/bin"
  AGY_BIN_PATH="$(find_agy_bin || true)"
  if [ -z "$AGY_BIN_PATH" ]; then
    die "agy 自动安装后仍未找到可执行文件，请检查网络或手动安装后重试"
  fi
  AGY_VER="$("$AGY_BIN_PATH" --version 2>/dev/null | head -n 1 || echo "unknown")"
  ok "agy 安装成功: ${AGY_BIN_PATH} (${AGY_VER})"
fi

# ------------------------------------------------------------------------------
# 3. 获取版本并下载对应架构发行版（优先 android-<arch>，回退 linux-<arch>）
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

BASE_URL="https://github.com/${REPO}/releases/download/${TAG}"
ANDROID_ARCHIVE="agy-acp-proxy-${TAG}-android-${ARCH}.tar.gz"
LINUX_ARCHIVE="agy-acp-proxy-${TAG}-linux-${ARCH}.tar.gz"
ARCHIVE_NAME=""
ARCHIVE_PATH=""
TARGET_LABEL=""

info "正在下载 ${ANDROID_ARCHIVE}..."
if curl -fL --progress-bar "${BASE_URL}/${ANDROID_ARCHIVE}" -o "${TMP_DIR}/${ANDROID_ARCHIVE}" 2>/dev/null; then
  ARCHIVE_NAME="$ANDROID_ARCHIVE"
  ARCHIVE_PATH="${TMP_DIR}/${ANDROID_ARCHIVE}"
  TARGET_LABEL="android-${ARCH}"
else
  info "该版本未提供 ${ANDROID_ARCHIVE}，自动回退下载静态构建 ${LINUX_ARCHIVE}..."
  curl -fL --progress-bar "${BASE_URL}/${LINUX_ARCHIVE}" -o "${TMP_DIR}/${LINUX_ARCHIVE}" \
    || die "下载发行版失败: ${BASE_URL}/${LINUX_ARCHIVE}"
  ARCHIVE_NAME="$LINUX_ARCHIVE"
  ARCHIVE_PATH="${TMP_DIR}/${LINUX_ARCHIVE}"
  TARGET_LABEL="linux-${ARCH}"
fi

SUMS_PATH="${TMP_DIR}/SHA256SUMS.txt"
if curl -fsSL "${BASE_URL}/SHA256SUMS.txt" -o "$SUMS_PATH" 2>/dev/null; then
  EXPECTED_SUM="$(awk -v f="$ARCHIVE_NAME" '$2 == f || $2 == ("*" f) {print $1; exit}' "$SUMS_PATH")"
  if [ -n "$EXPECTED_SUM" ] && command -v sha256sum >/dev/null 2>&1; then
    ACTUAL_SUM="$(sha256sum "$ARCHIVE_PATH" | awk '{print $1}')"
    [ "$ACTUAL_SUM" = "$EXPECTED_SUM" ] || die "SHA-256 校验失败！期望 ${EXPECTED_SUM}，实际 ${ACTUAL_SUM}"
    ok "SHA-256 校验通过"
  fi
fi

EXTRACT_DIR="${TMP_DIR}/extract"
mkdir -p "$EXTRACT_DIR"
tar -xzf "$ARCHIVE_PATH" -C "$EXTRACT_DIR"
[ -f "${EXTRACT_DIR}/agy-acp-proxy" ] || die "压缩包内未找到 agy-acp-proxy 二进制文件"

mkdir -p "$INSTALL_DIR" "${INSTALL_DIR}/gateway-workspace"

# 原子替换二进制
cp -f "${EXTRACT_DIR}/agy-acp-proxy" "${INSTALL_DIR}/agy-acp-proxy.new"
chmod 0755 "${INSTALL_DIR}/agy-acp-proxy.new"
mv -f "${INSTALL_DIR}/agy-acp-proxy.new" "${INSTALL_DIR}/agy-acp-proxy"

if [ -f "${EXTRACT_DIR}/config.example.json" ]; then
  cp -f "${EXTRACT_DIR}/config.example.json" "${INSTALL_DIR}/config.example.json"
fi
ok "已安装二进制至 ${INSTALL_DIR}/agy-acp-proxy (${TARGET_LABEL})"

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
import json, os, sys
p, key = sys.argv[1], sys.argv[2]
with open(p, "r", encoding="utf-8") as f:
    data = json.load(f)
data["api_key"] = key
data["webui_require_api_key"] = True
with open(p + ".tmp", "w", encoding="utf-8") as f:
    json.dump(data, f, indent=2, ensure_ascii=False)
    f.write("\n")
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
      warn "未安装 python3，请手动修改 ${CONFIG_PATH} 中的 api_key"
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
        warn "未安装 python3，无法原地修改 JSON，请手动更新 ${CONFIG_PATH} 中的 api_key"
      fi
    fi
  fi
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
    LISTEN_ADDR="$(prompt_read "请设置监听地址（直接回车默认 0.0.0.0:8318 支持局域网访问；仅本机可填 127.0.0.1:8318）: " "0.0.0.0:8318")"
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
  cp -f "${TMP_DIR}/config.json" "$CONFIG_PATH"
  chmod 0600 "$CONFIG_PATH"
  DISPLAY_API_KEY="$FINAL_API_KEY"
  API_KEY_UPDATED=1
  ok "已生成配置文件: ${CONFIG_PATH} (权限 600)"
fi

# ------------------------------------------------------------------------------
# 5. 配置 termux-services (runsv / sv) 常驻托管服务
# ------------------------------------------------------------------------------
SV_ROOT="${PREFIX}/var/service"
SVC_DIR="${SV_ROOT}/${SERVICE_NAME}"
LOG_DIR="${PREFIX}/var/log/sv/${SERVICE_NAME}"

mkdir -p "${SVC_DIR}/log" "$LOG_DIR"

cat > "${SVC_DIR}/run" <<EOF
#!${PREFIX}/bin/sh
exec 2>&1
export HOME="${HOME}"
export PREFIX="${PREFIX}"
export TMPDIR="${PREFIX}/tmp"
export PATH="${HOME}/.local/bin:${PREFIX}/bin:\${PATH}"
cd "${INSTALL_DIR}" || exit 1
exec "${INSTALL_DIR}/agy-acp-proxy" --config "${CONFIG_PATH}"
EOF
chmod 0755 "${SVC_DIR}/run"

cat > "${SVC_DIR}/log/run" <<EOF
#!${PREFIX}/bin/sh
mkdir -p "${LOG_DIR}"
exec svlogd -tt "${LOG_DIR}"
EOF
chmod 0755 "${SVC_DIR}/log/run"

# 启用自启动（移除 down 标记文件）
rm -f "${SVC_DIR}/down"
if command -v sv-enable >/dev/null 2>&1; then
  SVDIR="$SV_ROOT" sv-enable "$SERVICE_NAME" >/dev/null 2>&1 || true
fi

SERVICE_STARTED=0
if pgrep -f "runsvdir" >/dev/null 2>&1; then
  # 等待 runsvdir 扫描到新服务目录（最多等待 6 秒）
  for _ in 1 2 3 4 5 6; do
    if [ -d "${SVC_DIR}/supervise" ]; then
      break
    fi
    sleep 1
  done
  if SVDIR="$SV_ROOT" sv restart "$SERVICE_NAME" >/dev/null 2>&1 || SVDIR="$SV_ROOT" sv up "$SERVICE_NAME" >/dev/null 2>&1; then
    SERVICE_STARTED=1
    ok "termux-services 常驻服务已启动 (${SVC_DIR})"
  else
    warn "已写入服务配置，但 sv 暂未响应，请重启 Termux 后自动拉起"
  fi
else
  warn "已写入 termux-services 服务配置，但当前会话尚未启动 runsvdir（首次安装 termux-services 后需完全退出并重开一次 Termux 才会激活常驻守护）"
fi

# ------------------------------------------------------------------------------
# 6. 输出安装摘要与管理命令
# ------------------------------------------------------------------------------
PORT="${LISTEN_ADDR##*:}"
LAN_IP="$(ip route get 1.1.1.1 2>/dev/null | awk '{for(i=1;i<=NF;i++) if($i=="src") {print $(i+1); exit}}' || true)"

printf "\n"
printf "${C_GREEN}${C_BOLD}======================================================================${C_RESET}\n"
printf "${C_GREEN}${C_BOLD}  agy-acp-proxy (${TAG} / ${TARGET_LABEL}) Termux 安装完成！${C_RESET}\n"
printf "${C_GREEN}${C_BOLD}======================================================================${C_RESET}\n"
printf "  安装目录      : %s\n" "${INSTALL_DIR}"
printf "  配置文件      : %s\n" "${CONFIG_PATH}"
printf "  隔离账号目录  : %s\n" "${INSTALL_DIR}/agy-isolated"
printf "  本机 agy 路径 : %s\n" "${AGY_BIN_PATH}"
printf "  本机 WebUI    : http://127.0.0.1:%s/ui/\n" "${PORT}"
if [ -n "$LAN_IP" ] && [[ "$LISTEN_ADDR" == 0.0.0.0:* || "$LISTEN_ADDR" == :* ]]; then
  printf "  局域网 WebUI  : http://%s:%s/ui/\n" "${LAN_IP}" "${PORT}"
fi
printf "  OpenAI Base   : http://127.0.0.1:%s/v1\n" "${PORT}"
if [ "$API_KEY_UPDATED" -eq 1 ] && [ -n "$DISPLAY_API_KEY" ]; then
  printf "  WebUI 连接密码: ${C_BOLD}%s${C_RESET}  (请妥善保存，同样作为 Bearer API Key)\n" "${DISPLAY_API_KEY}"
else
  printf "  WebUI 连接密码: (沿用原有 config.json 中的 api_key)\n"
fi

if [ "$SERVICE_STARTED" -eq 0 ] || [ "$FRESH_TERMUX_SERVICES" -eq 1 ]; then
  printf "\n${C_YELLOW}[重要] 首次安装 termux-services 请彻底关闭并重新打开 Termux（或执行 exit 后重进），常驻服务会自动拉起。${C_RESET}\n"
fi
printf "\n${C_YELLOW}首次使用提示：${C_RESET}请打开 WebUI ->「账号管理」->「+ 登录新账号」完成隔离 Google OAuth 登录（不影响宿主机 agy）。\n"
printf "\n"
printf "${C_BOLD}Termux 常用管理命令（统一使用 sv 管理）：${C_RESET}\n"
printf "  查看状态 : SVDIR=\"\$PREFIX/var/service\" sv status %s\n" "$SERVICE_NAME"
printf "  启动服务 : SVDIR=\"\$PREFIX/var/service\" sv up %s\n" "$SERVICE_NAME"
printf "  停止服务 : SVDIR=\"\$PREFIX/var/service\" sv down %s\n" "$SERVICE_NAME"
printf "  重启服务 : SVDIR=\"\$PREFIX/var/service\" sv restart %s\n" "$SERVICE_NAME"
printf "  实时日志 : tail -f \"%s/current\"\n" "$LOG_DIR"
printf "  防休眠锁 : termux-wake-lock\n"
printf "  在线升级 : curl -fsSL https://raw.githubusercontent.com/%s/main/scripts/install-termux.sh | bash\n" "$REPO"
printf "  卸载服务 : SVDIR=\"\$PREFIX/var/service\" sv down %s; rm -rf \"%s\" \"%s\" \"%s\"\n" \
  "$SERVICE_NAME" "$SVC_DIR" "$LOG_DIR" "$INSTALL_DIR"
printf "${C_GREEN}${C_BOLD}======================================================================${C_RESET}\n"
