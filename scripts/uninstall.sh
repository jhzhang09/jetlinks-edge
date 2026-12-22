#!/bin/bash
# 卸载 JetLinks Edge：停服务、删软链与文件、删用户。
# 数据目录和配置默认会被删除（除非指定 --keep-data）。
set -euo pipefail

PREFIX=/opt/jetlinks-edge
USER=jetlinks
SERVICE_NAME=jetlinks-edge
KEEP_DATA=0

while [[ $# -gt 0 ]]; do
  case "$1" in
    --prefix)    PREFIX="$2"; shift 2 ;;
    --user)      USER="$2"; shift 2 ;;
    --keep-data) KEEP_DATA=1; shift ;;
    -h|--help)
      sed -n '2,3p' "$0"; exit 0 ;;
    *) echo "ERROR: unknown option: $1" >&2; exit 1 ;;
  esac
done

if [[ $EUID -ne 0 ]]; then
  echo "ERROR: please run as root" >&2
  exit 1
fi

if command -v systemctl >/dev/null 2>&1; then
  echo "[1/3] stopping service ..."
  systemctl stop "${SERVICE_NAME}" 2>/dev/null || true
  systemctl disable "${SERVICE_NAME}" 2>/dev/null || true
  rm -f "/etc/systemd/system/${SERVICE_NAME}.service"
  systemctl daemon-reload
fi

if [[ -L /usr/local/bin/jetlinks-edge ]]; then
  LINK_TARGET=$(readlink -f /usr/local/bin/jetlinks-edge 2>/dev/null || true)
  if [[ "$LINK_TARGET" == "${PREFIX}/jetlinks-edge" ]]; then
    rm -f /usr/local/bin/jetlinks-edge
  fi
fi

if [[ $KEEP_DATA -eq 0 ]]; then
  echo "[2/3] removing $PREFIX (with data & config) ..."
  rm -rf "$PREFIX"
else
  echo "[2/3] removing binaries/plugins/scripts from $PREFIX (keeping data/ & config.yaml) ..."
  rm -f "$PREFIX/jetlinks-edge" "$PREFIX/jetlinks-edge.prev"
  rm -rf "$PREFIX/plugins" "$PREFIX/scripts" "$PREFIX/web"
fi

if id "$USER" >/dev/null 2>&1; then
  echo "[3/3] removing user $USER ..."
  # 绝不使用 userdel -r，避免误删 --keep-data 保留的 $PREFIX/data 与 config.yaml。
  userdel "$USER" 2>/dev/null || true
fi

echo "=== uninstall complete ==="
