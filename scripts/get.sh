#!/usr/bin/env sh
# JetLinks Edge Linux 一行在线安装 / 无损升级脚本。
#
# 用法：
#   curl -fsSL https://raw.githubusercontent.com/jhzhang09/jetlinks-edge/main/scripts/get.sh | sudo sh
#   curl -fsSL https://raw.githubusercontent.com/jhzhang09/jetlinks-edge/main/scripts/get.sh | sudo sh -s -- --version v1.0.0 --port 7001
#
# 选项：
#   --version TAG     指定发布版本（默认 latest，或环境变量 JETLINKS_EDGE_VERSION）
#   --repo OWNER/REPO 指定 GitHub 仓库（默认 jhzhang09/jetlinks-edge，或 JETLINKS_EDGE_REPO）
#   --mirror PREFIX   可选下载加速前缀（拼接在 Release URL 之前，或 JETLINKS_EDGE_MIRROR）
#   --prefix DIR      透传给 install.sh 的安装目录（默认 /opt/jetlinks-edge）
#   --user USER       透传给 install.sh 的运行用户（默认 jetlinks）
#   --port PORT       透传给 install.sh 的 Web 端口（默认 7001）
#   --no-systemd      透传给 install.sh，跳过 systemd 服务注册
#   --upgrade         透传给 install.sh，显式无损升级（保留 config.yaml 与 data/）
#   --force-config    透传给 install.sh，强制重新生成 config.yaml
#   -h, --help        显示帮助并退出
set -eu

VERSION="${JETLINKS_EDGE_VERSION:-latest}"
REPO="${JETLINKS_EDGE_REPO:-jhzhang09/jetlinks-edge}"
MIRROR="${JETLINKS_EDGE_MIRROR:-}"
PASS_ARGS=""

usage() {
  sed -n '2,18p' "$0"
}

while [ $# -gt 0 ]; do
  case "$1" in
    --version)
      VERSION="$2"; shift 2 ;;
    --repo)
      REPO="$2"; shift 2 ;;
    --mirror)
      MIRROR="$2"; shift 2 ;;
    --prefix|--user|--port)
      PASS_ARGS="${PASS_ARGS} $1 $2"; shift 2 ;;
    --no-systemd|--upgrade|--force-config)
      PASS_ARGS="${PASS_ARGS} $1"; shift ;;
    -h|--help)
      usage; exit 0 ;;
    *)
      echo "ERROR: unknown option: $1" >&2
      exit 1 ;;
  esac
done

if [ "$(id -u)" -ne 0 ]; then
  echo "ERROR: please run as root (e.g. curl -fsSL ... | sudo sh)" >&2
  exit 1
fi

OS=$(uname -s | tr '[:upper:]' '[:lower:]')
if [ "$OS" != "linux" ]; then
  echo "ERROR: unsupported OS: ${OS} (this installer supports Linux only)" >&2
  exit 1
fi

RAW_ARCH=$(uname -m)
case "$RAW_ARCH" in
  x86_64|amd64) ARCH="amd64" ;;
  aarch64|arm64) ARCH="arm64" ;;
  *)
    echo "ERROR: unsupported architecture: ${RAW_ARCH} (supported: amd64, arm64)" >&2
    exit 1 ;;
esac

download_to() {
  url="$1"
  out="$2"
  if command -v curl >/dev/null 2>&1; then
    curl -fsSL "$url" -o "$out"
  elif command -v wget >/dev/null 2>&1; then
    wget -qO "$out" "$url"
  else
    echo "ERROR: curl or wget is required" >&2
    exit 1
  fi
}

TMP_DIR=$(mktemp -d)
cleanup() {
  rm -rf "$TMP_DIR"
}
trap cleanup EXIT INT TERM

if [ "$VERSION" = "latest" ]; then
  API_URL="https://api.github.com/repos/${REPO}/releases/latest"
  echo ">>> resolving latest release from ${REPO} ..."
  META_FILE="${TMP_DIR}/release.json"
  download_to "$API_URL" "$META_FILE"
  VERSION=$(sed -nE 's/.*"tag_name"[[:space:]]*:[[:space:]]*"([^"]+)".*/\1/p' "$META_FILE" | head -n1)
  if [ -z "$VERSION" ]; then
    echo "ERROR: could not resolve latest release tag from ${API_URL}" >&2
    exit 1
  fi
fi

ASSET="edge-bundle-linux-${ARCH}.tar.gz"
BASE_URL="https://github.com/${REPO}/releases/download/${VERSION}"
if [ -n "$MIRROR" ]; then
  BASE_URL="${MIRROR%/}/${BASE_URL}"
fi

echo ">>> downloading JetLinks Edge ${VERSION} (${OS}/${ARCH}) ..."
download_to "${BASE_URL}/${ASSET}" "${TMP_DIR}/${ASSET}"
download_to "${BASE_URL}/sha256sums.txt" "${TMP_DIR}/sha256sums.txt"

echo ">>> verifying SHA-256 checksum ..."
EXPECTED=$(awk -v f="$ASSET" '$2 == f || $2 == "*"f {print $1}' "${TMP_DIR}/sha256sums.txt" | head -n1)
if [ -z "$EXPECTED" ]; then
  echo "ERROR: checksum entry for ${ASSET} not found in sha256sums.txt" >&2
  exit 1
fi
if command -v sha256sum >/dev/null 2>&1; then
  ACTUAL=$(sha256sum "${TMP_DIR}/${ASSET}" | awk '{print $1}')
elif command -v shasum >/dev/null 2>&1; then
  ACTUAL=$(shasum -a 256 "${TMP_DIR}/${ASSET}" | awk '{print $1}')
else
  echo "ERROR: sha256sum or shasum is required to verify download integrity" >&2
  exit 1
fi
if [ "$EXPECTED" != "$ACTUAL" ]; then
  echo "ERROR: checksum mismatch for ${ASSET} (expected ${EXPECTED}, got ${ACTUAL})" >&2
  exit 1
fi
echo "  checksum OK"

tar -xzf "${TMP_DIR}/${ASSET}" -C "${TMP_DIR}"
BUNDLE_DIR="${TMP_DIR}/edge-bundle-linux-${ARCH}"
if [ ! -f "${BUNDLE_DIR}/scripts/install.sh" ]; then
  echo "ERROR: extracted bundle is missing scripts/install.sh" >&2
  exit 1
fi

if ! command -v bash >/dev/null 2>&1; then
  echo "ERROR: bash is required to execute install.sh" >&2
  exit 1
fi

# shellcheck disable=SC2086
exec bash "${BUNDLE_DIR}/scripts/install.sh" $PASS_ARGS
