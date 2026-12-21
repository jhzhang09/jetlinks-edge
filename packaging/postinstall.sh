#!/bin/bash
set -euo pipefail

PREFIX=/opt/jetlinks-edge
USER=jetlinks
SERVICE_NAME=jetlinks-edge

if ! id "$USER" >/dev/null 2>&1; then
  useradd -r -s /bin/false -d "$PREFIX" "$USER"
fi

SERIAL_GROUP=""
if grep -q '^dialout:' /etc/group 2>/dev/null; then
  SERIAL_GROUP="dialout"
elif grep -q '^uucp:' /etc/group 2>/dev/null; then
  SERIAL_GROUP="uucp"
fi
if [[ -n "$SERIAL_GROUP" ]] && command -v usermod >/dev/null 2>&1; then
  usermod -aG "$SERIAL_GROUP" "$USER" 2>/dev/null || true
  mkdir -p "/etc/systemd/system/${SERVICE_NAME}.service.d"
  cat > "/etc/systemd/system/${SERVICE_NAME}.service.d/serial-group.conf" <<EOF
[Service]
SupplementaryGroups=${SERIAL_GROUP}
EOF
fi

mkdir -p "$PREFIX/data/queue" "$PREFIX/data/backups" "$PREFIX/plugins"

ADMIN_PASSWORD=""
if [[ -f "$PREFIX/config.yaml" ]]; then
  if grep -q '__JWT_SECRET__' "$PREFIX/config.yaml"; then
    JWT_SECRET=$(od -An -N32 -tx1 /dev/urandom | tr -d ' \n')
    sed -i "s|__JWT_SECRET__|${JWT_SECRET}|g" "$PREFIX/config.yaml"
  fi
  if grep -q '__ADMIN_PASSWORD__' "$PREFIX/config.yaml"; then
    ADMIN_PASSWORD=$(od -An -N18 -tx1 /dev/urandom | tr -d ' \n')
    sed -i "s|__ADMIN_PASSWORD__|${ADMIN_PASSWORD}|g" "$PREFIX/config.yaml"
  fi
  chmod 0600 "$PREFIX/config.yaml"
fi

chown -R "$USER":"$USER" "$PREFIX"
chmod 0700 "$PREFIX/data"
chmod 0755 "$PREFIX/plugins"

if command -v systemctl >/dev/null 2>&1 && [[ -d /run/systemd/system ]]; then
  systemctl daemon-reload
  systemctl enable "${SERVICE_NAME}" >/dev/null 2>&1 || true
  systemctl restart "${SERVICE_NAME}" || true
fi

if [[ -n "$ADMIN_PASSWORD" ]]; then
  echo "JetLinks Edge installed."
  echo "  URL:   http://<server-ip>:7001"
  echo "  login: admin / ${ADMIN_PASSWORD}"
  echo "  IMPORTANT: save this password now and change it after first login."
fi
