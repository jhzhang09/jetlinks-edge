#!/bin/bash
# 在 Linux 服务器上安装或无损升级 JetLinks Edge。
# 需 root 权限（创建用户、目录、软链、systemd 单元）。
#
# 用法：
#   sudo ./install.sh                               # 默认安装到 /opt/jetlinks-edge（若已存在配置则自动进入升级模式）
#   sudo ./install.sh --prefix /srv/jetlinks-edge   # 自定义路径
#   sudo ./install.sh --port 8080                   # 首次安装指定 Web 端口
#   sudo ./install.sh --upgrade                     # 显式升级模式（保留现有 config.yaml 与 data/）
#   sudo ./install.sh --force-config                # 强制重新生成 config.yaml（覆盖前自动备份）
#   sudo ./install.sh --no-systemd                  # 只装文件，不注册服务
set -euo pipefail

PREFIX=/opt/jetlinks-edge
USER=jetlinks
SERVICE_NAME=jetlinks-edge
ENABLE_SYSTEMD=1
WEB_PORT=7001
FORCE_CONFIG=0
EXPLICIT_UPGRADE=0

while [[ $# -gt 0 ]]; do
  case "$1" in
    --prefix)       PREFIX="$2"; shift 2 ;;
    --user)         USER="$2"; shift 2 ;;
    --port)         WEB_PORT="$2"; shift 2 ;;
    --no-systemd)   ENABLE_SYSTEMD=0; shift ;;
    --upgrade)      EXPLICIT_UPGRADE=1; shift ;;
    --force-config) FORCE_CONFIG=1; shift ;;
    -h|--help)
      sed -n '2,11p' "$0"; exit 0 ;;
    *) echo "ERROR: unknown option: $1" >&2; exit 1 ;;
  esac
done

# 0. 检查 root
if [[ $EUID -ne 0 ]]; then
  echo "ERROR: please run as root (sudo $0)" >&2
  exit 1
fi

SCRIPT_DIR=$(cd "$(dirname "$0")" && pwd)
# install.sh 位于 edge-bundle-xxx/scripts/，BUNDLE_ROOT 是 bundle 包根目录
BUNDLE_ROOT=$(cd "$SCRIPT_DIR/.." && pwd)

IS_UPGRADE=0
if [[ $EXPLICIT_UPGRADE -eq 1 ]] || { [[ -f "${PREFIX}/config.yaml" ]] && [[ $FORCE_CONFIG -eq 0 ]]; }; then
  IS_UPGRADE=1
fi

echo "=== JetLinks Edge Installer ==="
echo "  mode:   $([[ $IS_UPGRADE -eq 1 ]] && echo 'upgrade (preserving config & data)' || echo 'fresh install')"
echo "  prefix: $PREFIX"
echo "  user:   $USER"
echo "  port:   $WEB_PORT"

# 1. 创建用户（不存在时）并检测串口组（用于 Modbus RTU）
SERIAL_GROUP=""
if grep -q '^dialout:' /etc/group 2>/dev/null; then
  SERIAL_GROUP="dialout"
elif grep -q '^uucp:' /etc/group 2>/dev/null; then
  SERIAL_GROUP="uucp"
fi

if ! id "$USER" >/dev/null 2>&1; then
  echo "[1/5] creating system user $USER ..."
  useradd -r -s /bin/false -d "$PREFIX" "$USER"
else
  echo "[1/5] user $USER already exists"
fi

if [[ -n "$SERIAL_GROUP" ]] && command -v usermod >/dev/null 2>&1; then
  usermod -aG "$SERIAL_GROUP" "$USER" 2>/dev/null || true
fi

# 2. 若服务正在运行则先优雅停止，避免覆盖二进制报 Text file busy
if [[ $ENABLE_SYSTEMD -eq 1 ]] && command -v systemctl >/dev/null 2>&1; then
  if systemctl is-active --quiet "${SERVICE_NAME}" 2>/dev/null; then
    echo "[2/5] stopping running service ${SERVICE_NAME} before replacing binaries ..."
    systemctl stop "${SERVICE_NAME}"
  fi
fi

# 3. 建目录并安装主程序、官方插件、管理脚本与 CLI 软链
echo "[2/5] installing files to $PREFIX ..."
mkdir -p "$PREFIX" "$PREFIX/data" "$PREFIX/data/queue" "$PREFIX/data/backups" "$PREFIX/plugins" "$PREFIX/scripts"

if [[ -f "$PREFIX/jetlinks-edge" ]]; then
  cp -f "$PREFIX/jetlinks-edge" "$PREFIX/jetlinks-edge.prev"
fi
cp -f "$BUNDLE_ROOT/bin/jetlinks-edge" "$PREFIX/jetlinks-edge"
chmod 0755 "$PREFIX/jetlinks-edge"

mkdir -p /usr/local/bin
ln -sfn "${PREFIX}/jetlinks-edge" /usr/local/bin/jetlinks-edge

# 拷贝随包内置的官方 v2 插件（保留用户额外安装的第三方插件）
PLUGIN_COUNT=0
if [[ -d "$BUNDLE_ROOT/plugins" ]]; then
  for item in "$BUNDLE_ROOT/plugins/"*; do
    [[ -e "$item" ]] || continue
    [[ -f "$item" ]] || continue
    base=$(basename "$item")
    cp -f "$item" "$PREFIX/plugins/$base"
    case "$base" in
      *.json|*.md|*.txt) chmod 0644 "$PREFIX/plugins/$base" ;;
      *) chmod 0755 "$PREFIX/plugins/$base"; PLUGIN_COUNT=$((PLUGIN_COUNT + 1)) ;;
    esac
  done
  echo "  installed ${PLUGIN_COUNT} bundled plugin binary(ies) to $PREFIX/plugins/"
fi

if [[ -f "$SCRIPT_DIR/uninstall.sh" ]]; then
  cp -f "$SCRIPT_DIR/uninstall.sh" "$PREFIX/scripts/uninstall.sh"
  chmod 0755 "$PREFIX/scripts/uninstall.sh"
fi
if [[ -f "$SCRIPT_DIR/install.sh" ]]; then
  cp -f "$SCRIPT_DIR/install.sh" "$PREFIX/scripts/install.sh"
  chmod 0755 "$PREFIX/scripts/install.sh"
fi

# 4. 生成或保留 config.yaml（绝对路径，避免 cwd 问题）
ADMIN_PASSWORD=""
if [[ $IS_UPGRADE -eq 1 ]] && [[ $FORCE_CONFIG -eq 0 ]]; then
  echo "  keeping existing config: $PREFIX/config.yaml"
else
  if [[ -f "$PREFIX/config.yaml" ]]; then
    cp -f "$PREFIX/config.yaml" "$PREFIX/config.yaml.bak.$(date +%Y%m%d%H%M%S)"
  fi
  JWT_SECRET=$(od -An -N32 -tx1 /dev/urandom | tr -d ' \n')
  ADMIN_PASSWORD=$(od -An -N18 -tx1 /dev/urandom | tr -d ' \n')
  cat > "$PREFIX/config.yaml" <<EOF
# 由 install.sh 自动生成。生产模式禁止默认凭据。
web:
  addr: "0.0.0.0:${WEB_PORT}"
  production: true
  jwt_secret: "${JWT_SECRET}"
  token_ttl: 24h
  default_user: admin
  default_password: "${ADMIN_PASSWORD}"
  # 默认使用内嵌前端静态文件。若需使用外置资源调试，可填写目录路径（如 "${PREFIX}/web/dist"）
  static_dir: ""
  trusted_proxies: []
  # /metrics 访问：open / localhost / private / auth
  metrics_mode: localhost

log:
  level: info
  output: stdout

storage:
  driver: sqlite
  dsn: "${PREFIX}/data/jetlinks-edge.db"
  queue_dir: "${PREFIX}/data/queue"
  max_queue_bytes: 67108864
  backup_interval: 24h
  backup_max_keep: 10

collector:
  max_concurrency: 100
  read_timeout: 3s
  write_timeout: 3s
  reconnect_delay: 5s

plugins:
  enabled: true
  directory: "${PREFIX}/plugins"
EOF
  chmod 0600 "$PREFIX/config.yaml"
fi

# 数据目录与属主权限
chown -R "$USER":"$USER" "$PREFIX"
chmod 0700 "$PREFIX/data"

# 确定健康检查端口
HEALTH_PORT="$WEB_PORT"
if [[ $IS_UPGRADE -eq 1 ]] && [[ -f "$PREFIX/config.yaml" ]]; then
  PARSED_PORT=$(sed -nE 's/^[[:space:]]*addr:[[:space:]]*"?[^":]*:([0-9]+)"?.*/\1/p' "$PREFIX/config.yaml" | head -n1 || true)
  if [[ -n "$PARSED_PORT" ]]; then
    HEALTH_PORT="$PARSED_PORT"
  fi
fi

# 5. systemd 单元
if [[ $ENABLE_SYSTEMD -eq 1 ]] && command -v systemctl >/dev/null 2>&1; then
  echo "[3/5] installing systemd unit ..."
  SUPP_GROUP_LINE=""
  if [[ -n "$SERIAL_GROUP" ]]; then
    SUPP_GROUP_LINE="SupplementaryGroups=${SERIAL_GROUP}"
  fi
  cat > /etc/systemd/system/${SERVICE_NAME}.service <<EOF
[Unit]
Description=JetLinks Edge Industrial Gateway
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=${USER}
Group=${USER}
${SUPP_GROUP_LINE}
WorkingDirectory=${PREFIX}
ExecStart=${PREFIX}/jetlinks-edge -c ${PREFIX}/config.yaml
Restart=on-failure
RestartSec=5
LimitNOFILE=65536

StandardOutput=journal
StandardError=journal

NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=strict
ProtectHome=true
ReadWritePaths=${PREFIX}/data ${PREFIX}/plugins
ProtectKernelTunables=true
ProtectControlGroups=true
RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6

[Install]
WantedBy=multi-user.target
EOF

  systemctl daemon-reload
  systemctl enable "${SERVICE_NAME}"
  echo "[4/5] starting service ..."
  systemctl restart "${SERVICE_NAME}"

  HEALTH_OK=0
  for _ in 1 2 3 4 5 6 7 8 9 10; do
    if command -v curl >/dev/null 2>&1; then
      if curl -fsS --max-time 2 "http://127.0.0.1:${HEALTH_PORT}/healthz" >/dev/null 2>&1; then
        HEALTH_OK=1
        break
      fi
    elif command -v wget >/dev/null 2>&1; then
      if wget -q -T 2 -O /dev/null "http://127.0.0.1:${HEALTH_PORT}/healthz" >/dev/null 2>&1; then
        HEALTH_OK=1
        break
      fi
    else
      sleep 2
      break
    fi
    sleep 1
  done

  if [[ $HEALTH_OK -eq 1 ]]; then
    echo "  healthz check: OK (http://127.0.0.1:${HEALTH_PORT}/healthz)"
  else
    echo "  WARN: healthz check did not respond yet; inspect logs with: journalctl -u ${SERVICE_NAME} -n 50"
  fi
  systemctl --no-pager --full status "${SERVICE_NAME}" | head -10 || true
  echo
  echo "[5/5] DONE. View logs: journalctl -u ${SERVICE_NAME} -f"
else
  echo "[3/5] systemd unavailable or skipped. Start manually: ${PREFIX}/jetlinks-edge -c ${PREFIX}/config.yaml"
fi

echo
echo "=== $([[ $IS_UPGRADE -eq 1 ]] && echo 'upgrade' || echo 'install') complete ==="
echo "  binary:    ${PREFIX}/jetlinks-edge (symlink: /usr/local/bin/jetlinks-edge)"
echo "  plugins:   ${PREFIX}/plugins/ (writable for Web plugin upload)"
echo "  config:    ${PREFIX}/config.yaml"
echo "  data:      ${PREFIX}/data/"
echo "  uninstall: ${PREFIX}/scripts/uninstall.sh (add --keep-data to preserve data & config)"
echo "  web URL:   http://<server-ip>:${HEALTH_PORT}"
if [[ -n "$ADMIN_PASSWORD" ]]; then
  echo "  login:     admin / ${ADMIN_PASSWORD}"
  echo "  IMPORTANT: save this password now and change it after the first login."
else
  echo "  login:     existing credentials preserved"
fi
