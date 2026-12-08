#!/usr/bin/env bash
# Assemble hosted APT and RPM/DNF repositories from a directory of .deb and .rpm packages.
# Optionally signs APT Release (Release.gpg + InRelease) and RPM repomd.xml (repomd.xml.asc)
# and exports 23step.gpg / 23step.gpg.asc when STEP23_GPG_PRIVATE_KEY_BASE64 is configured.
#
# Usage:
#   packaging/build-linux-repos.sh --pkg-dir <dir> --site-dir <dir> [--base-url https://open.23step.com]
set -euo pipefail

PKG_DIR=""
SITE_DIR=""
BASE_URL="https://open.23step.com"

while [[ $# -gt 0 ]]; do
  case "$1" in
    --pkg-dir) PKG_DIR="$2"; shift 2 ;;
    --site-dir) SITE_DIR="$2"; shift 2 ;;
    --base-url) BASE_URL="${2%/}"; shift 2 ;;
    *) echo "Unknown argument: $1" >&2; exit 2 ;;
  esac
done

if [[ -z "${PKG_DIR}" || -z "${SITE_DIR}" ]]; then
  echo "Usage: $0 --pkg-dir <dir> --site-dir <dir> [--base-url <url>]" >&2
  exit 2
fi

mkdir -p "${SITE_DIR}"

TMP_WORK=$(mktemp -d "${TMPDIR:-/tmp}/23step-repos.XXXXXX")
trap 'rm -rf "${TMP_WORK}"' EXIT

GPG_SIGNED=0
GPG_FPR=""
if [[ -n "${STEP23_GPG_PRIVATE_KEY_BASE64:-}" ]]; then
  export GNUPGHOME="${TMP_WORK}/gnupg"
  mkdir -p "${GNUPGHOME}"
  chmod 700 "${GNUPGHOME}"
  key_file="${TMP_WORK}/priv.asc"
  (umask 077 && printf '%s' "${STEP23_GPG_PRIVATE_KEY_BASE64}" | base64 --decode > "${key_file}")
  printf '%s' "${STEP23_GPG_PASSPHRASE:-}" | gpg --batch --pinentry-mode loopback --passphrase-fd 0 --import "${key_file}"
  GPG_FPR=$(gpg --list-secret-keys --with-colons | awk -F: '$1 == "fpr" { print $10; exit }')
  if [[ -z "${GPG_FPR}" ]]; then
    echo "ERROR: failed to import GPG signing key from STEP23_GPG_PRIVATE_KEY_BASE64" >&2
    exit 1
  fi
  gpg --batch --yes --export "${GPG_FPR}" > "${SITE_DIR}/23step.gpg"
  gpg --batch --yes --armor --export "${GPG_FPR}" > "${SITE_DIR}/23step.gpg.asc"
  GPG_SIGNED=1
  echo "Loaded GPG release signing key: ${GPG_FPR}"
fi

# ---------------------------------------------------------------------------
# 1. APT repository (<site-dir>/apt)
# ---------------------------------------------------------------------------
shopt -s nullglob
DEBS=("${PKG_DIR}"/*.deb)
if [[ ${#DEBS[@]} -gt 0 ]]; then
  APT_DIR="${SITE_DIR}/apt"
  rm -rf "${APT_DIR}"
  mkdir -p "${APT_DIR}/pool/main/2/23step"
  mkdir -p "${APT_DIR}/dists/stable/main/binary-amd64"
  mkdir -p "${APT_DIR}/dists/stable/main/binary-arm64"

  for deb in "${DEBS[@]}"; do
    cp "${deb}" "${APT_DIR}/pool/main/2/23step/$(basename "${deb}")"
  done

  (
    cd "${APT_DIR}"
    for arch in amd64 arm64; do
      out="dists/stable/main/binary-${arch}/Packages"
      dpkg-scanpackages --multiversion --arch "${arch}" pool/ > "${out}"
      gzip -9nc "${out}" > "${out}.gz"
    done
    apt-ftparchive \
      -o APT::FTPArchive::Release::Origin="23step" \
      -o APT::FTPArchive::Release::Label="23step" \
      -o APT::FTPArchive::Release::Suite="stable" \
      -o APT::FTPArchive::Release::Codename="stable" \
      -o APT::FTPArchive::Release::Architectures="amd64 arm64" \
      -o APT::FTPArchive::Release::Components="main" \
      -o APT::FTPArchive::Release::Description="Official 23step Open APT repository" \
      release dists/stable > "${TMP_WORK}/Release"
    mv "${TMP_WORK}/Release" dists/stable/Release

    if [[ "${GPG_SIGNED}" == "1" ]]; then
      printf '%s' "${STEP23_GPG_PASSPHRASE:-}" | gpg --batch --yes --pinentry-mode loopback --passphrase-fd 0 \
        --local-user "${GPG_FPR}" --armor --detach-sign --output dists/stable/Release.gpg dists/stable/Release
      printf '%s' "${STEP23_GPG_PASSPHRASE:-}" | gpg --batch --yes --pinentry-mode loopback --passphrase-fd 0 \
        --local-user "${GPG_FPR}" --clearsign --output dists/stable/InRelease dists/stable/Release
    fi
  )

  echo "Built APT repository at ${APT_DIR} (${#DEBS[@]} .deb files, signed=${GPG_SIGNED})"
else
  echo "No .deb packages found in ${PKG_DIR}; skipping APT repo build."
fi

# ---------------------------------------------------------------------------
# 2. RPM / DNF repository (<site-dir>/rpm)
# ---------------------------------------------------------------------------
RPMS=("${PKG_DIR}"/*.rpm)
if [[ ${#RPMS[@]} -gt 0 ]]; then
  RPM_DIR="${SITE_DIR}/rpm"
  rm -rf "${RPM_DIR}"
  mkdir -p "${RPM_DIR}/packages"

  for rpm in "${RPMS[@]}"; do
    cp "${rpm}" "${RPM_DIR}/packages/$(basename "${rpm}")"
  done

  createrepo_c --no-database --general-compress-type=gz "${RPM_DIR}"

  if [[ "${GPG_SIGNED}" == "1" ]]; then
    printf '%s' "${STEP23_GPG_PASSPHRASE:-}" | gpg --batch --yes --pinentry-mode loopback --passphrase-fd 0 \
      --local-user "${GPG_FPR}" --armor --detach-sign --output "${RPM_DIR}/repodata/repomd.xml.asc" "${RPM_DIR}/repodata/repomd.xml"
    cat > "${RPM_DIR}/23step.repo" <<EOF
[23step]
name=23step Open RPM Repository
baseurl=${BASE_URL}/rpm
enabled=1
gpgcheck=1
repo_gpgcheck=1
gpgkey=${BASE_URL}/23step.gpg.asc
EOF
  else
    cat > "${RPM_DIR}/23step.repo" <<EOF
[23step]
name=23step Open RPM Repository
baseurl=${BASE_URL}/rpm
enabled=1
gpgcheck=0
EOF
  fi

  echo "Built RPM repository at ${RPM_DIR} (${#RPMS[@]} .rpm files, signed=${GPG_SIGNED})"
else
  echo "No .rpm packages found in ${PKG_DIR}; skipping RPM repo build."
fi

# ---------------------------------------------------------------------------
# 3. Upgrade staged open.23step.com APT instructions when GPG signing is active
# ---------------------------------------------------------------------------
if [[ "${GPG_SIGNED}" == "1" ]]; then
  SITE_DIR="${SITE_DIR}" BASE_URL="${BASE_URL}" python3 - <<'PY'
import os
from pathlib import Path

site_dir = Path(os.environ["SITE_DIR"])
base = os.environ["BASE_URL"].rstrip("/")

index_path = site_dir / "index.html"
if index_path.is_file():
    raw = index_path.read_text(encoding="utf-8")
    old_html = f'echo "deb [arch=$(dpkg --print-architecture) trusted=yes] {base}/apt stable main" | sudo tee /etc/apt/sources.list.d/23step.list &gt;/dev/null'
    new_html = (
        "sudo install -m 0755 -d /usr/share/keyrings\n"
        f"curl -fsSL {base}/23step.gpg | sudo tee /usr/share/keyrings/23step.gpg &gt;/dev/null\n"
        f'echo "deb [arch=$(dpkg --print-architecture) signed-by=/usr/share/keyrings/23step.gpg] {base}/apt stable main" | sudo tee /etc/apt/sources.list.d/23step.list &gt;/dev/null'
    )
    if old_html in raw:
        index_path.write_text(raw.replace(old_html, new_html, 1), encoding="utf-8")
        print("Upgraded staged index.html APT snippet to GPG signed-by.")

old_md = f'echo "deb [arch=$(dpkg --print-architecture) trusted=yes] {base}/apt stable main" | sudo tee /etc/apt/sources.list.d/23step.list >/dev/null'
new_md = (
    "sudo install -m 0755 -d /usr/share/keyrings\n"
    f"curl -fsSL {base}/23step.gpg | sudo tee /usr/share/keyrings/23step.gpg >/dev/null\n"
    f'echo "deb [arch=$(dpkg --print-architecture) signed-by=/usr/share/keyrings/23step.gpg] {base}/apt stable main" | sudo tee /etc/apt/sources.list.d/23step.list >/dev/null'
)
md_paths = [site_dir / "getting-started.md"]
gs_dir = site_dir / "getting-started"
if gs_dir.is_dir():
    md_paths.extend(sorted(gs_dir.glob("*.md")))
for md_path in md_paths:
    if not md_path.is_file():
        continue
    raw = md_path.read_text(encoding="utf-8")
    if old_md in raw:
        md_path.write_text(raw.replace(old_md, new_md), encoding="utf-8")
        print(f"Upgraded staged {md_path.relative_to(site_dir)} APT snippet to GPG signed-by.")
PY
fi
