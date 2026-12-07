#!/usr/bin/env bash
# Build native Linux packages (.deb, .rpm, .apk, .pkg.tar.zst) for amd64 & arm64 via nfpm.
#
# Usage:
#   packaging/build-linux-packages.sh --version <ver> --bin-dir <dir> --out-dir <dir>
set -euo pipefail

VERSION=""
BIN_DIR=""
OUT_DIR=""

while [[ $# -gt 0 ]]; do
  case "$1" in
    --version) VERSION="$2"; shift 2 ;;
    --bin-dir) BIN_DIR="$2"; shift 2 ;;
    --out-dir) OUT_DIR="$2"; shift 2 ;;
    *) echo "Unknown argument: $1" >&2; exit 2 ;;
  esac
done

if [[ -z "${VERSION}" || -z "${BIN_DIR}" || -z "${OUT_DIR}" ]]; then
  echo "Usage: $0 --version <ver> --bin-dir <dir> --out-dir <dir>" >&2
  exit 2
fi

CLEAN_VER="${VERSION#v}"
SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
REPO_ROOT=$(CDPATH= cd -- "${SCRIPT_DIR}/.." && pwd)
mkdir -p "${OUT_DIR}"

if ! command -v nfpm >/dev/null 2>&1; then
  echo "ERROR: nfpm is required to build Linux packages." >&2
  exit 1
fi

TMP_WORK=$(mktemp -d "${TMPDIR:-/tmp}/23step-nfpm.XXXXXX")
trap 'rm -rf "${TMP_WORK}"' EXIT

GPG_KEY_FILE=""
if [[ -n "${STEP23_GPG_PRIVATE_KEY_BASE64:-}" ]]; then
  GPG_KEY_FILE="${TMP_WORK}/release-signing.gpg.asc"
  (umask 077 && printf '%s' "${STEP23_GPG_PRIVATE_KEY_BASE64}" | base64 --decode > "${GPG_KEY_FILE}")
fi

# (packager, extension, package-manager marker written to /usr/share/23step/.package-manager)
FORMATS=(
  "deb:deb:apt"
  "rpm:rpm:rpm"
  "apk:apk:apk"
  "archlinux:pkg.tar.zst:pacman"
)

for goarch in amd64 arm64; do
  bin_path="${BIN_DIR}/23step-linux-${goarch}"
  if [[ ! -f "${bin_path}" ]]; then
    echo "ERROR: missing Linux binary: ${bin_path}" >&2
    exit 1
  fi

  for spec in "${FORMATS[@]}"; do
    IFS=':' read -r packager ext marker <<< "${spec}"
    marker_file="${TMP_WORK}/marker-${marker}"
    printf '%s\n' "${marker}" > "${marker_file}"

    cfg="${TMP_WORK}/nfpm-${packager}-${goarch}.yaml"
    cat > "${cfg}" <<EOF
name: "23step"
arch: "${goarch}"
platform: "linux"
version: "${CLEAN_VER}"
release: "1"
section: "devel"
priority: "optional"
maintainer: "23step <hello@23step.com>"
description: |
  Open-source local replay server, CLI capture daemon, and OpenTelemetry hooks
  for AI coding agents (Claude Code, Cursor, Codex, Gemini CLI, Antigravity).
vendor: "23step"
homepage: "https://open.23step.com"
license: "AGPL-3.0-only"
contents:
  - src: "${bin_path}"
    dst: "/usr/bin/23step"
    file_info:
      mode: 0755
  - src: "${marker_file}"
    dst: "/usr/share/23step/.package-manager"
    file_info:
      mode: 0644
  - src: "${REPO_ROOT}/LICENSE"
    dst: "/usr/share/licenses/23step/LICENSE"
    file_info:
      mode: 0644
EOF

    if [[ -n "${GPG_KEY_FILE}" && "${packager}" == "rpm" ]]; then
      cat >> "${cfg}" <<EOF
rpm:
  signature:
    key_file: "${GPG_KEY_FILE}"
EOF
    fi

    target_file="${OUT_DIR}/23step_${CLEAN_VER}_linux_${goarch}.${ext}"
    nfpm package --config "${cfg}" --packager "${packager}" --target "${target_file}"
    echo "Built ${target_file}"
  done
done
