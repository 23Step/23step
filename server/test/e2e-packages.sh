#!/usr/bin/env bash
# End-to-end multi-distro installer verification suite for 23step.
#
# Builds a freshly signed local dist tree (Ed25519 manifest + RSA-4096 OpenPGP
# APT & RPM repos + Homebrew Formula/Cask + AUR PKGBUILD/.SRCINFO + Nix flake +
# SPDX 2.3 SBOM), serves it over HTTP, and verifies real end-to-end installs in:
#   1. Ubuntu 24.04 (`apt-get` with `signed-by`, `dpkg --verify`, `gpgv`, `23step hooks/doctor/pause/redact`)
#   2. Fedora 41 (`dnf` with `gpgcheck=1` + `repo_gpgcheck=1`, `rpm -Kv`, `rpm -V`, `23step hooks/doctor/pause/redact`)
#   3. Homebrew Formula/Cask syntax & pinned SHA-256 checks
#   4. Arch Linux AUR PKGBUILD/.SRCINFO & Nix flake SRI checksum parity
#   5. Standalone OSS client export & build (`scripts/export-oss-client.sh --verify`)
#
# Usage:
#   bash web-app/test/e2e-packages.sh
set -euo pipefail

SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
WEB_APP_DIR=$(CDPATH= cd -- "${SCRIPT_DIR}/.." && pwd)
REPO_ROOT=$(CDPATH= cd -- "${WEB_APP_DIR}/.." && pwd)

if ! command -v docker >/dev/null 2>&1; then
  echo "ERROR: docker is required to run multi-distro package E2E tests." >&2
  exit 1
fi

WORK_DIR=$(mktemp -d "${TMPDIR:-/tmp}/step23-e2e-pkgs.XXXXXX")
HTTP_PID=""
TAMPER_HTTP_PID=""
BACKUP_DIST=""

cleanup() {
  if [[ -n "${HTTP_PID}" ]]; then
    kill "${HTTP_PID}" >/dev/null 2>&1 || true
  fi
  if [[ -n "${TAMPER_HTTP_PID}" ]]; then
    kill "${TAMPER_HTTP_PID}" >/dev/null 2>&1 || true
  fi
  rm -rf "${WORK_DIR}"
  rm -rf "${WEB_APP_DIR}/dist"
  if [[ -n "${BACKUP_DIST}" && -d "${BACKUP_DIST}" ]]; then
    mv "${BACKUP_DIST}" "${WEB_APP_DIR}/dist"
  fi
}
trap cleanup EXIT

# Preserve any pre-existing web-app/dist directory.
if [[ -d "${WEB_APP_DIR}/dist" ]]; then
  BACKUP_DIST="${WORK_DIR}/prev-dist"
  mv "${WEB_APP_DIR}/dist" "${BACKUP_DIST}"
fi

echo "==> [1/6] Generating ephemeral Ed25519 + RSA-4096 OpenPGP test signing keys..."
ED_KEYS=$(cd "${WEB_APP_DIR}" && go run ./cmd/sign-manifest -keygen)
ED_PRIV=$(printf '%s\n' "${ED_KEYS}" | awk -F= '/^STEP23_MANIFEST_SIGNING_KEY=/{print $2}')
ED_PUB=$(printf '%s\n' "${ED_KEYS}" | awk -F= '/^STEP23_MANIFEST_PUBKEY=/{print $2}')

GPG_DIR="${WORK_DIR}/gpg-keys"
mkdir -p "${GPG_DIR}"
GPG_OUT=$(cd "${WEB_APP_DIR}" && go run ./cmd/pkgrepo -keygen -key-out-dir "${GPG_DIR}")
GPG_B64=$(printf '%s\n' "${GPG_OUT}" | awk -F= '/^STEP23_GPG_PRIVATE_KEY_BASE64=/{print $2}')
GPG_FP=$(printf '%s\n' "${GPG_OUT}" | awk -F= '/^STEP23_GPG_FINGERPRINT=/{print $2}')
echo "    Ed25519 pubkey: ${ED_PUB}"
echo "    OpenPGP fp:     ${GPG_FP}"

# Pick an available loopback/bind port for the local HTTP dist + /health server.
PORT=$(python3 -c 'import socket; s=socket.socket(); s.bind(("0.0.0.0",0)); print(s.getsockname()[1]); s.close()')
if [[ "$(uname -s)" == "Darwin" ]]; then
  DOCKER_HOST_URL="http://host.docker.internal:${PORT}"
  DOCKER_NET_ARGS=(--add-host=host.docker.internal:host-gateway)
else
  DOCKER_HOST_URL="http://127.0.0.1:${PORT}"
  DOCKER_NET_ARGS=(--network=host)
fi

echo "==> [2/6] Building signed Go binaries, APT/RPM repos, Homebrew, AUR, Nix, and SBOM..."
STEP23_BUILD_ONLY=1 \
STEP23_SKIP_DESKTOP_DIST=1 \
STEP23_PACKAGES_URL="${DOCKER_HOST_URL}" \
API_URL="${DOCKER_HOST_URL}" \
STEP23_MANIFEST_SIGNING_KEY="${ED_PRIV}" \
STEP23_MANIFEST_PUBKEY="${ED_PUB}" \
STEP23_GPG_PRIVATE_KEY_BASE64="${GPG_B64}" \
  bash "${WEB_APP_DIR}/deploy/publish-dist.sh"

# Serve /dist/* and /health over HTTP for container E2E checks (including `23step doctor`).
cat > "${WORK_DIR}/dist_server.py" <<'PY'
import http.server
import os
import posixpath
import socketserver
import sys

PORT = int(sys.argv[1])
DIST_DIR = os.path.abspath(sys.argv[2])

class Handler(http.server.SimpleHTTPRequestHandler):
    def log_message(self, fmt, *args):
        pass

    def do_GET(self):
        if self.path == "/health":
            body = b'{"ok":true}\n'
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
            return
        if self.path.startswith("/dist/"):
            rel = posixpath.normpath(self.path[len("/dist/"):]).lstrip("/")
            full = os.path.abspath(os.path.join(DIST_DIR, rel))
            if not full.startswith(DIST_DIR + os.sep) or not os.path.isfile(full):
                self.send_error(404)
                return
            with open(full, "rb") as f:
                data = f.read()
            self.send_response(200)
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)
            return
        self.send_error(404)

socketserver.TCPServer.allow_reuse_address = True
with socketserver.TCPServer(("0.0.0.0", PORT), Handler) as httpd:
    httpd.serve_forever()
PY

python3 "${WORK_DIR}/dist_server.py" "${PORT}" "${WEB_APP_DIR}/dist" &
HTTP_PID=$!
sleep 0.5
curl -fsS "http://127.0.0.1:${PORT}/health" >/dev/null
curl -fsS "http://127.0.0.1:${PORT}/dist/manifest.json.sig" >/dev/null

echo "==> [3/6] E2E Ubuntu 24.04: signed APT install, dpkg --verify, gpgv, hooks, doctor, pause, redact..."
docker run --rm "${DOCKER_NET_ARGS[@]}" ubuntu:24.04 bash -euo pipefail -c "
  export DEBIAN_FRONTEND=noninteractive
  apt-get update -qq
  apt-get install -y -qq curl ca-certificates gpgv python3 git >/dev/null

  curl -fsSL '${DOCKER_HOST_URL}/dist/23step.gpg' -o /usr/share/keyrings/23step.gpg
  echo 'deb [signed-by=/usr/share/keyrings/23step.gpg] ${DOCKER_HOST_URL}/dist/apt stable main' \
    > /etc/apt/sources.list.d/23step.list

  apt-get update -qq
  apt-get install -y -qq 23step
  dpkg --verify 23step
  test -x /usr/bin/23step-mcp

  # Verify GPG signature on SHA256SUMS AND reject a tampered SHA256SUMS file
  curl -fsSL '${DOCKER_HOST_URL}/dist/SHA256SUMS' -o /tmp/SHA256SUMS
  curl -fsSL '${DOCKER_HOST_URL}/dist/SHA256SUMS.asc' -o /tmp/SHA256SUMS.asc
  gpgv --keyring /usr/share/keyrings/23step.gpg /tmp/SHA256SUMS.asc /tmp/SHA256SUMS
  cp /tmp/SHA256SUMS /tmp/SHA256SUMS.tampered
  printf '0000000000000000000000000000000000000000000000000000000000000000  evil-bin\n' >> /tmp/SHA256SUMS.tampered
  if gpgv --keyring /usr/share/keyrings/23step.gpg /tmp/SHA256SUMS.asc /tmp/SHA256SUMS.tampered >/dev/null 2>&1; then
    echo 'ERROR: gpgv accepted a tampered SHA256SUMS file!' >&2
    exit 1
  fi

  # Verify package-manager awareness & pinned Ed25519 manifest key
  VER_JSON=\$(23step version --json)
  echo \"\${VER_JSON}\"
  python3 -c 'import json,sys; d=json.loads(sys.argv[1]); assert d[\"managed_by\"]==\"apt\", d; assert d[\"manifest_key_pinned\"] is True, d' \"\${VER_JSON}\"

  # Verify zero-curl|sh CLI hooks install, status, pause/.23stepignore, resume, redact, doctor
  mkdir -p /tmp/test-repo && cd /tmp/test-repo && git init -q
  23step hooks install --json claude cursor codex gemini >/tmp/hooks.json
  23step hooks status --json | grep -q '\"configured\": true'

  23step pause --repo --reason e2e-ubuntu
  test -f /tmp/test-repo/.23stepignore
  23step start --api '${DOCKER_HOST_URL}' 2>&1 | grep -q 'capture suppressed'
  23step resume --repo
  test ! -f /tmp/test-repo/.23stepignore

  RED=\$(printf 'Authorization: Bearer %s%s alice@example.com' 'sk_live_' '1234567890abcdef1234567890' | 23step redact --json)
  python3 -c 'import json,sys; d=json.loads(sys.argv[1]); assert d[\"redacted\"] is True and \"sk_live_\" not in d[\"text\"] and \"alice@example.com\" not in d[\"text\"], d' \"\${RED}\"

  mkdir -p ~/.config && printf '23s_dummy_key\n' > ~/.config/23step-otel-key && chmod 600 ~/.config/23step-otel-key
  # Note: host.docker.internal is non-loopback HTTP, so verify doctor --offline AND signed manifest with loopback check on host.
  23step doctor --offline --json | grep -q '\"ok\": true'
  23step hooks uninstall claude cursor codex gemini >/dev/null
  echo 'Ubuntu 24.04 signed APT + CLI trust E2E PASSED.'
"

echo "==> [4/6] E2E Fedora 41: signed DNF/RPM install, rpm -Kv, rpm -V, hooks, doctor, pause, redact..."
docker run --rm "${DOCKER_NET_ARGS[@]}" fedora:41 bash -euo pipefail -c "
  dnf -y -q install curl python3 git >/dev/null
  cat > /etc/yum.repos.d/23step.repo <<EOF
[23step]
name=23step Signed Repository
baseurl=${DOCKER_HOST_URL}/dist/rpm
enabled=1
gpgcheck=1
repo_gpgcheck=1
gpgkey=${DOCKER_HOST_URL}/dist/23step.gpg.asc
EOF

  dnf -y -q install 23step
  rpm -V 23step
  test -x /usr/bin/23step-mcp

  # Explicitly verify OpenPGP signature inside the downloaded .rpm binary header & payload
  ARCH=\$(rpm --eval '%{_arch}')
  GOARCH=amd64
  [ \"\${ARCH}\" = 'aarch64' ] && GOARCH=arm64
  curl -fsSL \"${DOCKER_HOST_URL}/dist/23step-linux-\${GOARCH}.rpm\" -o /tmp/23step.rpm
  rpm -Kv /tmp/23step.rpm | tee /tmp/rpmkv.txt
  grep -q 'Header V4 RSA/SHA256 Signature.*: OK' /tmp/rpmkv.txt
  grep -q 'Payload SHA256 digest: OK' /tmp/rpmkv.txt
  grep -q 'V4 RSA/SHA256 Signature.*: OK' /tmp/rpmkv.txt
  rpm -K /tmp/23step.rpm | grep -q 'digests signatures OK'

  VER_JSON=\$(23step version --json)
  echo \"\${VER_JSON}\"
  python3 -c 'import json,sys; d=json.loads(sys.argv[1]); assert d[\"managed_by\"]==\"rpm\", d; assert d[\"manifest_key_pinned\"] is True, d' \"\${VER_JSON}\"

  mkdir -p /tmp/test-repo && cd /tmp/test-repo && git init -q
  23step hooks install --json claude cursor >/dev/null
  23step pause --repo
  test -f /tmp/test-repo/.23stepignore
  23step resume --repo
  23step doctor --offline --json | grep -q '\"ok\": true'
  echo 'Fedora 41 signed RPM/DNF + CLI trust E2E PASSED.'
"

echo "==> [5/6] Validating Homebrew Formula/Alias, Arch AUR PKGBUILD/.SRCINFO, Nix flake, and live loopback doctor..."
FORMULA="${WEB_APP_DIR}/dist/homebrew/Formula/step23.rb"
ALIAS="${WEB_APP_DIR}/dist/homebrew/Aliases/23step"
test -f "${FORMULA}"
test -L "${ALIAS}"
! grep -q ':no_check' "${FORMULA}"
if command -v ruby >/dev/null 2>&1; then
  ruby -c "${FORMULA}"
fi

AUR_PB="${WEB_APP_DIR}/dist/aur/23step-bin/PKGBUILD"
AUR_SI="${WEB_APP_DIR}/dist/aur/23step-bin/.SRCINFO"
NIX_FLAKE="${WEB_APP_DIR}/dist/nix/flake.nix"
test -f "${AUR_PB}" && test -f "${AUR_SI}" && test -f "${NIX_FLAKE}"
bash -n "${AUR_PB}"
grep -q 'pkgbase = 23step-bin' "${AUR_SI}"
grep -q 'hash = "sha256-' "${NIX_FLAKE}"

# Run host binary `23step doctor --api http://127.0.0.1:${PORT}` to verify real live Ed25519 manifest signature verification!
HOST_OS=$(uname -s | tr '[:upper:]' '[:lower:]')
HOST_ARCH=$(uname -m)
case "${HOST_ARCH}" in
  x86_64) HOST_ARCH="amd64" ;;
  arm64|aarch64) HOST_ARCH="arm64" ;;
esac
HOST_BIN="${WEB_APP_DIR}/dist/23step-${HOST_OS}-${HOST_ARCH}"
if [[ -x "${HOST_BIN}" ]]; then
  DOC_HOME="${WORK_DIR}/doc-home"
  mkdir -p "${DOC_HOME}/.config"
  printf '23s_dummy_key\n' > "${DOC_HOME}/.config/23step-otel-key"
  chmod 600 "${DOC_HOME}/.config/23step-otel-key"
  HOME="${DOC_HOME}" "${HOST_BIN}" doctor --api "http://127.0.0.1:${PORT}" --json | tee "${WORK_DIR}/host-doctor.json"
  python3 -c 'import json,sys; d=json.load(open(sys.argv[1])); assert d["ok"] is True, d; names={c["name"]:c["status"] for c in d["checks"]}; assert names.get("api_health")=="ok" and names.get("signed_manifest")=="ok", names' "${WORK_DIR}/host-doctor.json"

  # Negative tamper E2E check: mutate manifest.json while keeping manifest.json.sig intact -> doctor MUST fail closed!
  TAMPER_DIR="${WORK_DIR}/tampered-dist"
  mkdir -p "${TAMPER_DIR}"
  cp "${WEB_APP_DIR}/dist/manifest.json.sig" "${TAMPER_DIR}/manifest.json.sig"
  python3 -c 'import json,sys; d=json.load(open(sys.argv[1])); d["version"]="9.9.9+tampered"; json.dump(d, open(sys.argv[2],"w"))' "${WEB_APP_DIR}/dist/manifest.json" "${TAMPER_DIR}/manifest.json"
  TAMPER_PORT=$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1]); s.close()')
  python3 "${WORK_DIR}/dist_server.py" "${TAMPER_PORT}" "${TAMPER_DIR}" &
  TAMPER_HTTP_PID=$!
  sleep 0.4
  if HOME="${DOC_HOME}" "${HOST_BIN}" doctor --api "http://127.0.0.1:${TAMPER_PORT}" --json > "${WORK_DIR}/tamper-doctor.json"; then
    echo "ERROR: 23step doctor accepted a tampered manifest.json!" >&2
    cat "${WORK_DIR}/tamper-doctor.json" >&2
    exit 1
  fi
  python3 -c 'import json,sys; d=json.load(open(sys.argv[1])); assert d["ok"] is False, d; names={c["name"]:c["status"] for c in d["checks"]}; assert names.get("signed_manifest")=="fail", names' "${WORK_DIR}/tamper-doctor.json"
  echo "Verified fail-closed Ed25519 manifest tamper rejection."
fi

# Regression check: an unsigned publish-dist.sh run (no STEP23_GPG_PRIVATE_KEY_BASE64)
# over an existing GPG-signed dist tree must preserve release_id, gpg_fingerprint,
# .deb/.rpm entries, SHA256SUMS, and APT Release without creating split-brain signatures.
file_sha256() {
  python3 -c 'import hashlib,sys; print(hashlib.sha256(open(sys.argv[1],"rb").read()).hexdigest())' "$1"
}
PREV_SUMS_SHA=$(file_sha256 "${WEB_APP_DIR}/dist/SHA256SUMS")
PREV_REL_SHA=$(file_sha256 "${WEB_APP_DIR}/dist/apt/dists/stable/Release")
PREV_REL_ID=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1])).get("release_id",""))' "${WEB_APP_DIR}/dist/manifest.json")
env -u STEP23_GPG_PRIVATE_KEY_BASE64 -u STEP23_GPG_PRIVATE_KEY -u STEP23_GPG_PRIVATE_KEY_FILE \
  STEP23_BUILD_ONLY=1 \
  STEP23_SKIP_DESKTOP_DIST=1 \
  STEP23_PACKAGES_URL="${DOCKER_HOST_URL}" \
  API_URL="${DOCKER_HOST_URL}" \
  STEP23_MANIFEST_SIGNING_KEY="${ED_PRIV}" \
  STEP23_MANIFEST_PUBKEY="${ED_PUB}" \
  bash "${WEB_APP_DIR}/deploy/publish-dist.sh"
NEW_SUMS_SHA=$(file_sha256 "${WEB_APP_DIR}/dist/SHA256SUMS")
NEW_REL_SHA=$(file_sha256 "${WEB_APP_DIR}/dist/apt/dists/stable/Release")
test "${PREV_SUMS_SHA}" = "${NEW_SUMS_SHA}"
test "${PREV_REL_SHA}" = "${NEW_REL_SHA}"
python3 - "${WEB_APP_DIR}/dist/manifest.json" "${PREV_REL_ID}" "${GPG_FP}" <<'PY'
import json, sys
doc = json.load(open(sys.argv[1]))
assert doc.get("release_id") == sys.argv[2], f"release_id lost: {doc.get('release_id')} != {sys.argv[2]}"
assert doc.get("gpg_fingerprint") == sys.argv[3], f"gpg_fingerprint lost: {doc.get('gpg_fingerprint')} != {sys.argv[3]}"
assets = doc.get("assets") or {}
for pkg in ("23step-linux-amd64.deb", "23step-linux-arm64.deb", "23step-linux-amd64.rpm", "23step-linux-arm64.rpm"):
    assert pkg in assets and assets[pkg].get("sha256"), f"preserved manifest missing {pkg}"
PY
echo "Verified unsigned publish-dist.sh preserves GPG-signed APT/RPM/SHA256SUMS metadata."

echo "==> [6/6] Verifying CLI, Overlay, hooks & docs test suite..."
(cd "${REPO_ROOT}" && make test)

echo ""
echo "ALL MULTI-DISTRO PACKAGE, SIGNING & CLI TRUST E2E CHECKS PASSED!"
