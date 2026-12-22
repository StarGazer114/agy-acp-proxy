#!/bin/sh
set -eu

DATA_DIR="${AGY_DATA_DIR:-/data}"
CONFIG_PATH="${DATA_DIR}/config.json"

mkdir -p "$DATA_DIR"

if [ ! -f "$CONFIG_PATH" ]; then
  sed \
    -e 's|"listen_addr":[[:space:]]*"127\.0\.0\.1:8318"|"listen_addr": "0.0.0.0:8318"|' \
    -e 's|"session_store_path":[[:space:]]*"\./sessions\.json"|"session_store_path": "/data/sessions.json"|' \
    -e 's|"isolated_data_dir":[[:space:]]*"\./agy-isolated"|"isolated_data_dir": "/data/agy-isolated"|' \
    /app/config.example.json > "$CONFIG_PATH"
fi

exec /usr/local/bin/agy-acp-proxy --config "$CONFIG_PATH" "$@"
