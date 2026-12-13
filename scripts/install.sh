#!/usr/bin/env bash
set -euo pipefail

REPO_URL="${SERVERPULSE_REPO_URL:-https://github.com/Secret-Forest-Production/ServerPulse}"
VERSION=""
BIN_DIR="/usr/local/bin"
AGENT_MODE=0
AGENT_ARGS=()

usage() {
  cat <<'EOF'
ServerPulse installer (downloads verified release binary from GitHub)

Usage:
  install.sh [options] [-- agent install flags...]

Options:
  --version <tag>   Install a specific version (e.g. v0.4.0). Default: latest
  --bin-dir <dir>   Install directory for CLI binary (default: /usr/local/bin)
  --agent           Run "serverpulse agent install" after downloading binary
                    (all other flags like --node-id, --mode, --yes are passed through)
  -h, --help        Show this help

Examples:
  # Install CLI only (Linux / macOS)
  curl -fsSL https://raw.githubusercontent.com/Secret-Forest-Production/ServerPulse/main/scripts/install.sh | bash

  # Install Armbian STB 1 as master
  curl -fsSL https://raw.githubusercontent.com/Secret-Forest-Production/ServerPulse/main/scripts/install.sh | \
    sudo bash -s -- --agent --node-id stb-1 --mode master

  # Install VPS / worker
  curl -fsSL https://raw.githubusercontent.com/Secret-Forest-Production/ServerPulse/main/scripts/install.sh | \
    sudo bash -s -- --agent --node-id vps --mode worker --token-hash <sha256> --yes
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --version)
      [[ $# -ge 2 ]] || { echo "error: --version requires a value" >&2; exit 2; }
      VERSION="$2"
      shift 2
      ;;
    --bin-dir)
      [[ $# -ge 2 ]] || { echo "error: --bin-dir requires a value" >&2; exit 2; }
      BIN_DIR="$2"
      shift 2
      ;;
    --agent)
      AGENT_MODE=1
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    --)
      shift
      AGENT_ARGS+=("$@")
      break
      ;;
    *)
      AGENT_ARGS+=("$1")
      shift
      ;;
  esac
done

if [[ $AGENT_MODE -eq 0 && ${#AGENT_ARGS[@]} -gt 0 ]]; then
  echo "error: unexpected arguments without --agent: ${AGENT_ARGS[*]}" >&2
  usage >&2
  exit 2
fi

detect_os() {
  case "$(uname -s)" in
    Linux) echo "linux" ;;
    Darwin) echo "darwin" ;;
    *)
      echo "error: unsupported OS: $(uname -s)" >&2
      exit 1
      ;;
  esac
}

detect_arch() {
  case "$(uname -m)" in
    x86_64|amd64) echo "amd64" ;;
    aarch64|arm64) echo "arm64" ;;
    *)
      echo "error: unsupported architecture: $(uname -m)" >&2
      exit 1
      ;;
  esac
}

require_cmd() {
  command -v "$1" >/dev/null 2>&1 || {
    echo "error: required command not found: $1" >&2
    exit 1
  }
}

sha256_file() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$1" | awk '{print $1}'
  else
    echo "error: neither sha256sum nor shasum found" >&2
    exit 1
  fi
}

resolve_latest_version() {
  local final_url
  final_url="$(curl -fsSLI -o /dev/null -w '%{url_effective}' "${REPO_URL}/releases/latest")"
  local tag="${final_url##*/}"
  if [[ -z "$tag" || "$tag" == "latest" ]]; then
    echo "error: could not resolve latest release tag from ${REPO_URL}/releases/latest" >&2
    exit 1
  fi
  echo "$tag"
}

require_cmd curl
require_cmd tar

OS="$(detect_os)"
ARCH="$(detect_arch)"

if [[ -z "$VERSION" ]]; then
  echo "==> Checking latest ServerPulse release..."
  VERSION="$(resolve_latest_version)"
fi
[[ "$VERSION" == v* ]] || VERSION="v${VERSION}"
VER_NUM="${VERSION#v}"

ASSET="serverpulse_${VER_NUM}_${OS}_${ARCH}.tar.gz"
BASE_URL="${REPO_URL}/releases/download/${VERSION}"

TMP_DIR="$(mktemp -d)"
trap 'rm -rf "$TMP_DIR"' EXIT

echo "==> Downloading ${ASSET} (${VERSION})..."
curl -fsSL "${BASE_URL}/${ASSET}" -o "${TMP_DIR}/${ASSET}"
curl -fsSL "${BASE_URL}/checksums.txt" -o "${TMP_DIR}/checksums.txt"

EXPECTED_SHA="$(awk -v f="$ASSET" '$2 == f || $2 == ("*" f) {print $1; exit}' "${TMP_DIR}/checksums.txt")"
if [[ -z "$EXPECTED_SHA" ]]; then
  echo "error: checksum for ${ASSET} not found in checksums.txt" >&2
  exit 1
fi

ACTUAL_SHA="$(sha256_file "${TMP_DIR}/${ASSET}")"
if [[ "$ACTUAL_SHA" != "$EXPECTED_SHA" ]]; then
  echo "error: checksum mismatch for ${ASSET} (got ${ACTUAL_SHA}, want ${EXPECTED_SHA})" >&2
  exit 1
fi
echo "==> Checksum verified (${ACTUAL_SHA})"

tar -xzf "${TMP_DIR}/${ASSET}" -C "${TMP_DIR}"
[[ -f "${TMP_DIR}/serverpulse" ]] || {
  echo "error: binary 'serverpulse' not found in ${ASSET}" >&2
  exit 1
}
chmod +x "${TMP_DIR}/serverpulse"

if [[ $AGENT_MODE -eq 1 ]]; then
  has_yes=0
  for arg in "${AGENT_ARGS[@]+"${AGENT_ARGS[@]}"}"; do
    if [[ "$arg" == "--yes" || "$arg" == "-y" ]]; then
      has_yes=1
      break
    fi
  done

  cmd=("${TMP_DIR}/serverpulse" agent install)
  if [[ ${#AGENT_ARGS[@]} -gt 0 ]]; then
    cmd+=("${AGENT_ARGS[@]}")
  fi

  if [[ $(id -u) -ne 0 ]]; then
    require_cmd sudo
    cmd=(sudo "${cmd[@]}")
  fi

  if [[ $has_yes -eq 0 && ! -t 0 && -r /dev/tty ]]; then
    exec "${cmd[@]}" </dev/tty
  else
    exec "${cmd[@]}"
  fi
fi

TARGET="${BIN_DIR}/serverpulse"
if [[ -w "$BIN_DIR" ]] || [[ ! -e "$BIN_DIR" && -w "$(dirname "$BIN_DIR")" ]]; then
  mkdir -p "$BIN_DIR"
  install -m 0755 "${TMP_DIR}/serverpulse" "$TARGET"
else
  require_cmd sudo
  sudo mkdir -p "$BIN_DIR"
  sudo install -m 0755 "${TMP_DIR}/serverpulse" "$TARGET"
fi

echo "==> Installed $("${TARGET}" --version)"
echo "Run 'serverpulse config init' to configure your endpoints, or 'serverpulse upgrade' later to update."
