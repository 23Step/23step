#!/usr/bin/env bash
# Build native Linux packages (.deb, .rpm) for 23step-overlay (amd64 & arm64) via nfpm.
#
# Usage:
#   packaging/build-overlay-linux-packages.sh --version <ver> --overlay-dir <dir> --out-dir <dir>
set -euo pipefail

VERSION=""
OVERLAY_DIR=""
OUT_DIR=""

while [[ $# -gt 0 ]]; do
  case "$1" in
    --version) VERSION="$2"; shift 2 ;;
    --overlay-dir) OVERLAY_DIR="$2"; shift 2 ;;
    --out-dir) OUT_DIR="$2"; shift 2 ;;
    *) echo "Unknown argument: $1" >&2; exit 2 ;;
  esac
done

if [[ -z "${VERSION}" || -z "${OVERLAY_DIR}" || -z "${OUT_DIR}" ]]; then
  echo "Usage: $0 --version <ver> --overlay-dir <dir> --out-dir <dir>" >&2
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

TMP_WORK=$(mktemp -d "${TMPDIR:-/tmp}/23step-overlay-nfpm.XXXXXX")
trap 'rm -rf "${TMP_WORK}"' EXIT

GPG_KEY_FILE=""
if [[ -n "${STEP23_GPG_PRIVATE_KEY_BASE64:-}" ]]; then
  GPG_KEY_FILE="${TMP_WORK}/release-signing.gpg.asc"
  (umask 077 && printf '%s' "${STEP23_GPG_PRIVATE_KEY_BASE64}" | base64 --decode > "${GPG_KEY_FILE}")
fi

DESKTOP_ENTRY="${TMP_WORK}/23step-overlay.desktop"
cat > "${DESKTOP_ENTRY}" <<'EOF'
[Desktop Entry]
Name=23step Overlay
Comment=Floating desktop HUD for live 23step cloud and local AI coding agents
Exec=/usr/bin/23step-overlay %U
Icon=23step-overlay
Terminal=false
Type=Application
Categories=Development;Utility;
StartupWMClass=23step Overlay
EOF

# (packager, extension, package-manager marker written to /opt/23step-overlay/.23step-package-manager)
FORMATS=(
  "deb:deb:apt"
  "rpm:rpm:rpm"
)

for goarch in amd64 arm64; do
  tar_path="${OVERLAY_DIR}/23step-overlay_${CLEAN_VER}_linux_${goarch}.tar.gz"
  if [[ ! -f "${tar_path}" ]]; then
    tar_path="${OVERLAY_DIR}/23step-overlay-linux-${goarch}.tar.gz"
  fi
  if [[ ! -f "${tar_path}" ]]; then
    echo "ERROR: missing Linux overlay tarball for ${goarch} in ${OVERLAY_DIR}" >&2
    exit 1
  fi

  extract_dir="${TMP_WORK}/extract-${goarch}"
  mkdir -p "${extract_dir}"
  tar -xzf "${tar_path}" -C "${extract_dir}"

  bundle_dir="${extract_dir}/23step-overlay"
  if [[ ! -f "${bundle_dir}/23step-overlay" ]]; then
    echo "ERROR: extracted tarball ${tar_path} is missing 23step-overlay/23step-overlay" >&2
    exit 1
  fi
  chmod 0755 "${bundle_dir}/23step-overlay"

  icon_path="${bundle_dir}/icon.png"
  if [[ ! -f "${icon_path}" ]]; then
    icon_path="${REPO_ROOT}/desktop/assets/icon.png"
  fi

  for spec in "${FORMATS[@]}"; do
    IFS=':' read -r packager ext marker <<< "${spec}"
    marker_file="${TMP_WORK}/marker-${marker}"
    printf '%s\n' "${marker}" > "${marker_file}"

    cfg="${TMP_WORK}/nfpm-overlay-${packager}-${goarch}.yaml"
    cat > "${cfg}" <<EOF
name: "23step-overlay"
arch: "${goarch}"
platform: "linux"
version: "${CLEAN_VER}"
release: "1"
section: "devel"
priority: "optional"
maintainer: "23step <hello@23step.com>"
description: |
  Floating desktop overlay HUD for live 23step cloud and local AI coding agents.
  Hardened Electron desktop HUD that streams live coding-agent steps over SSE
  with OS keyring token encryption.
vendor: "23step"
homepage: "https://open.23step.com"
license: "AGPL-3.0-only"
contents:
  - src: "${bundle_dir}/"
    dst: "/opt/23step-overlay"
    type: tree
  - src: "/opt/23step-overlay/23step-overlay"
    dst: "/usr/bin/23step-overlay"
    type: symlink
  - src: "${DESKTOP_ENTRY}"
    dst: "/usr/share/applications/23step-overlay.desktop"
    file_info:
      mode: 0644
  - src: "${marker_file}"
    dst: "/opt/23step-overlay/.23step-package-manager"
    file_info:
      mode: 0644
  - src: "${REPO_ROOT}/LICENSE"
    dst: "/usr/share/licenses/23step-overlay/LICENSE"
    file_info:
      mode: 0644
EOF

    if [[ -f "${icon_path}" ]]; then
      cat >> "${cfg}" <<EOF
  - src: "${icon_path}"
    dst: "/usr/share/icons/hicolor/512x512/apps/23step-overlay.png"
    file_info:
      mode: 0644
EOF
    fi

    if [[ "${packager}" == "deb" ]]; then
      cat >> "${cfg}" <<'EOF'
depends:
  - "libgtk-3-0 | libgtk-3-0t64"
  - "libnss3"
  - "libasound2 | libasound2t64"
  - "libgbm1"
  - "libxss1"
  - "libxtst6"
  - "libatk-bridge2.0-0 | libatk-bridge2.0-0t64"
  - "libdrm2"
  - "libsecret-1-0"
EOF
    elif [[ "${packager}" == "rpm" ]]; then
      cat >> "${cfg}" <<'EOF'
depends:
  - "gtk3"
  - "nss"
  - "libXScrnSaver"
  - "alsa-lib"
  - "libsecret"
EOF
      if [[ -n "${GPG_KEY_FILE}" ]]; then
        cat >> "${cfg}" <<EOF
rpm:
  signature:
    key_file: "${GPG_KEY_FILE}"
EOF
      fi
    fi

    target_file="${OUT_DIR}/23step-overlay_${CLEAN_VER}_linux_${goarch}.${ext}"
    nfpm package --config "${cfg}" --packager "${packager}" --target "${target_file}"
    echo "Built ${target_file}"
  done
done
