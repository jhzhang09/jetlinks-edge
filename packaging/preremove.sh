#!/bin/bash
set -euo pipefail

SERVICE_NAME=jetlinks-edge

# deb: $1 == "remove", rpm: $1 == "0"
if [[ "${1:-}" == "remove" ]] || [[ "${1:-}" == "0" ]]; then
  if command -v systemctl >/dev/null 2>&1 && [[ -d /run/systemd/system ]]; then
    systemctl stop "${SERVICE_NAME}" 2>/dev/null || true
    systemctl disable "${SERVICE_NAME}" 2>/dev/null || true
  fi
fi
