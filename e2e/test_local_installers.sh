#!/usr/bin/env bash
# Suite 1: Local Install Packaging & Multi-Distro Onboarding E2E.
#
# Runs 100% inside isolated Docker containers (GitHub Actions ubuntu-latest AND
# local macOS/Linux Docker) with zero host packager dependencies:
#   1. Static Go cross-compilation (linux/amd64, linux/arm64, darwin/amd64, darwin/arm64)
#   2. Ephemeral RSA-4096 OpenPGP key + real packaging/build-linux-packages.sh +
#      packaging/build-linux-repos.sh + packaging/build-pypi-wheels.py +
#      packaging/render-homebrew-formula.py (ruby -c syntax + SHA-256 check)
#   3. Ubuntu 24.04 container: signed APT repo install, dpkg --verify, gpgv tamper
#      rejection, managed_by=="apt", hooks/mcp/pause/resume/redact/doctor + live serve
#   4. Fedora 41 container: signed RPM/DNF repo install (gpgcheck=1, repo_gpgcheck=1),
#      rpm -V, rpm -Kv RSA/SHA256 signature verification, managed_by=="rpm", hooks/doctor/serve
#   5. Alpine 3.21 container: musl .apk install (zero glibc), managed_by=="apk", redact + serve
#   6. Python 3.12 container: PEP 427 binary wheel pip install in clean venv, `23step`,
#      `python -m step23`, `step23.find_23step_bin()`, hooks/mcp/serve + /mcp tools/list
set -euo pipefail

SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
REPO_ROOT=$(CDPATH= cd -- "${SCRIPT_DIR}/.." && pwd)

TEST_VER="0.0.99"
WORK_DIR=$(mktemp -d "${TMPDIR:-/tmp}/23step-e2e-inst.XXXXXX")
NET_NAME="step23-e2e-pkg-$$"
REPO_CTR="step23-e2e-pkg-http-$$"
PACKAGER_IMG="${STEP23_PACKAGER_IMAGE:-23step-e2e-packager:local}"

cleanup() {
  docker rm -f "${REPO_CTR}" >/dev/null 2>&1 || true
  docker network rm "${NET_NAME}" >/dev/null 2>&1 || true
  if [[ -d "${WORK_DIR}" ]]; then
    if ! rm -rf "${WORK_DIR}" 2>/dev/null; then
      docker run --rm -v "${WORK_DIR}:/cleanup" alpine:3.21 sh -c 'rm -rf /cleanup/* /cleanup/.[!.]* /cleanup/..?*' >/dev/null 2>&1 || true
      rm -rf "${WORK_DIR}" 2>/dev/null || true
    fi
  fi
}
trap cleanup EXIT

mkdir -p "${WORK_DIR}/bins" "${WORK_DIR}/pkgs" "${WORK_DIR}/site" "${WORK_DIR}/wheels" "${WORK_DIR}/tarballs" "${WORK_DIR}/homebrew"

echo "==> [1/6] Building static cross-platform 23step binaries (CGO_ENABLED=0)..."
docker run --rm \
  -v "${REPO_ROOT}:/src:ro" \
  -v "${WORK_DIR}/bins:/out" \
  -v "${WORK_DIR}/tarballs:/tarballs" \
  -w /src/cli \
  golang:1.26-bookworm bash -euo pipefail -c "
    LDFLAGS='-s -w -X github.com/23Step/23step/cli/pkg/selfupdate.Version=${TEST_VER} -X github.com/23Step/23step/cli/pkg/selfupdate.Commit=e2e0001'
    for target in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64; do
      goos=\${target%/*}
      goarch=\${target#*/}
      out_bin=\"/out/23step-\${goos}-\${goarch}\"
      CGO_ENABLED=0 GOOS=\"\${goos}\" GOARCH=\"\${goarch}\" \
        go build -trimpath -buildvcs=false -ldflags=\"\${LDFLAGS}\" \
        -o \"\${out_bin}\" ./cmd/23step
      chmod 0755 \"\${out_bin}\"
      stage=\$(mktemp -d)
      cp \"\${out_bin}\" \"\${stage}/23step\"
      tar -C \"\${stage}\" -czf \"/tarballs/23step_${TEST_VER}_\${goos}_\${goarch}.tar.gz\" 23step
      rm -rf \"\${stage}\"
    done
    # Verify native Linux binary is strictly static (zero dynamic library linkage).
    NATIVE_ARCH=\$(dpkg --print-architecture)
    if ldd \"/out/23step-linux-\${NATIVE_ARCH}\" 2>&1 | grep -E 'libc\.so|=> /'; then
      echo 'ERROR: expected static CGO_ENABLED=0 binary!' >&2
      exit 1
    fi
    \"/out/23step-linux-\${NATIVE_ARCH}\" --version
    \"/out/23step-linux-\${NATIVE_ARCH}\" version --json
  "

echo "==> [2/6] Assembling signed APT/RPM repos, PyPI wheels & Homebrew formula..."
if [[ "${STEP23_E2E_SKIP_BUILD:-0}" != "1" ]]; then
  docker build -f "${REPO_ROOT}/e2e/Dockerfile.packager" -t "${PACKAGER_IMG}" "${REPO_ROOT}" >/dev/null
fi

docker run --rm \
  -v "${REPO_ROOT}:/src:ro" \
  -v "${WORK_DIR}:/work" \
  "${PACKAGER_IMG}" bash -euo pipefail -c "
    export GNUPGHOME=\$(mktemp -d)
    chmod 700 \"\${GNUPGHOME}\"
    cat > /tmp/gpg-batch <<'EOF'
%no-protection
Key-Type: RSA
Key-Length: 4096
Subkey-Type: RSA
Subkey-Length: 4096
Name-Real: 23step E2E Release Signing
Name-Email: e2e@23step.com
Expire-Date: 0
%commit
EOF
    gpg --batch --gen-key /tmp/gpg-batch >/dev/null 2>&1
    GPG_B64=\$(gpg --batch --yes --armor --export-secret-keys e2e@23step.com | base64 | tr -d '\n')

    # Build .deb, .rpm (GPG-signed), .apk, .pkg.tar.zst for amd64 & arm64 via real packaging script.
    STEP23_GPG_PRIVATE_KEY_BASE64=\"\${GPG_B64}\" \
      bash /src/packaging/build-linux-packages.sh \
        --version '${TEST_VER}' \
        --bin-dir /work/bins \
        --out-dir /work/pkgs

    # Assemble signed APT & RPM repositories via real packaging script.
    STEP23_GPG_PRIVATE_KEY_BASE64=\"\${GPG_B64}\" \
      bash /src/packaging/build-linux-repos.sh \
        --pkg-dir /work/pkgs \
        --site-dir /work/site \
        --base-url http://pkg-repo:8000

    # Build PEP 427 binary PyPI wheels via real packaging script.
    python3 /src/packaging/build-pypi-wheels.py \
      --version 'v${TEST_VER}' \
      --bin-dir /work/bins \
      --out-dir /work/wheels \
      --readme /src/README.md \
      --license /src/LICENSE

    # Render and validate Homebrew Formula/step23.rb + Aliases/23step.
    python3 /src/packaging/render-homebrew-formula.py \
      --version '${TEST_VER}' \
      --dist-dir /work/tarballs \
      --out-dir /work/homebrew
    ruby -c /work/homebrew/Formula/step23.rb
    test -L /work/homebrew/Aliases/23step
    ! grep -q ':no_check' /work/homebrew/Formula/step23.rb
    grep -q 'bin.install \"23step\"' /work/homebrew/Formula/step23.rb
    echo 'Homebrew formula syntax & SHA-256 checks PASSED.'
  "

# Serve the signed APT/RPM repo on an isolated Docker bridge network.
docker network create "${NET_NAME}" >/dev/null
docker run -d --name "${REPO_CTR}" \
  --network "${NET_NAME}" \
  --network-alias pkg-repo \
  -v "${WORK_DIR}/site:/site:ro" \
  python:3.12-slim \
  python3 -m http.server 8000 --directory /site --bind 0.0.0.0 >/dev/null

# Wait for HTTP server inside Docker network.
docker run --rm --network "${NET_NAME}" curlimages/curl:8.11.1 \
  sh -c 'for i in $(seq 1 20); do curl -fsS http://pkg-repo:8000/23step.gpg >/dev/null && exit 0; sleep 0.25; done; exit 1'

echo "==> [3/6] Ubuntu 24.04: signed APT install, dpkg --verify, gpgv tamper check, hooks/mcp/pause/redact/serve..."
docker run --rm --network "${NET_NAME}" ubuntu:24.04 bash -euo pipefail -c "
  export DEBIAN_FRONTEND=noninteractive
  apt-get update -qq
  apt-get install -y -qq curl ca-certificates gpgv python3 git >/dev/null

  curl -fsSL http://pkg-repo:8000/23step.gpg -o /usr/share/keyrings/23step.gpg
  echo 'deb [signed-by=/usr/share/keyrings/23step.gpg] http://pkg-repo:8000/apt stable main' \
    > /etc/apt/sources.list.d/23step.list

  apt-get update -qq
  apt-get install -y -qq 23step
  dpkg --verify 23step
  test -x /usr/bin/23step

  # OpenPGP signature positive & negative tamper test against APT Release + Release.gpg.
  curl -fsSL http://pkg-repo:8000/apt/dists/stable/Release -o /tmp/Release
  curl -fsSL http://pkg-repo:8000/apt/dists/stable/Release.gpg -o /tmp/Release.gpg
  gpgv --keyring /usr/share/keyrings/23step.gpg /tmp/Release.gpg /tmp/Release
  cp /tmp/Release /tmp/Release.tampered
  printf '\nTampered: yes\n' >> /tmp/Release.tampered
  if gpgv --keyring /usr/share/keyrings/23step.gpg /tmp/Release.gpg /tmp/Release.tampered >/dev/null 2>&1; then
    echo 'ERROR: gpgv accepted a tampered Release file!' >&2
    exit 1
  fi

  # Verify package-manager awareness & version.
  VER_JSON=\$(23step version --json)
  echo \"\${VER_JSON}\"
  python3 -c 'import json,sys; d=json.loads(sys.argv[1]); assert d[\"managed_by\"]==\"apt\", d; assert d[\"version\"]==\"${TEST_VER}\", d' \"\${VER_JSON}\"

  # Full local onboarding smoke check: hooks, MCP, pause/resume, redact, doctor, serve.
  mkdir -p /tmp/test-repo && cd /tmp/test-repo && git init -q
  23step hooks install --global --local-server --json claude cursor codex gemini antigravity >/tmp/hooks.json
  23step hooks status --global --json | python3 -c 'import json,sys; d=json.load(sys.stdin); configured=[a[\"agent\"] for a in d[\"agents\"] if a[\"configured\"]]; assert set([\"claude\",\"cursor\",\"codex\",\"gemini\",\"antigravity\"]).issubset(configured), configured'

  23step mcp install --global --local --json all >/tmp/mcp.json
  23step mcp status --global --json | python3 -c 'import json,sys; d=json.load(sys.stdin); configured=[a[\"agent\"] for a in d[\"agents\"] if a[\"configured\"]]; assert set([\"claude\",\"cursor\",\"codex\",\"gemini\",\"antigravity\"]).issubset(configured), configured'

  23step pause --repo --reason e2e-ubuntu
  test -f /tmp/test-repo/.23stepignore
  23step start --api http://127.0.0.1:18787 2>&1 | grep -q 'capture suppressed'
  23step resume --repo
  test ! -f /tmp/test-repo/.23stepignore

  RED=\$(printf 'Authorization: Bearer %s%s alice@example.com' 'sk_live_' '1234567890abcdef1234567890' | 23step redact --json)
  python3 -c 'import json,sys; d=json.loads(sys.argv[1]); assert d[\"redacted\"] is True and (\"sk_\" + \"live_\") not in d[\"text\"] and \"alice@example.com\" not in d[\"text\"], d' \"\${RED}\"

  23step doctor --offline --json | python3 -c 'import json,sys; d=json.load(sys.stdin); assert d[\"ok\"] is True, d'

  # Live 23step serve smoke check inside Ubuntu 24.04.
  23step serve --addr 127.0.0.1:18787 --data /tmp/step23-data >/tmp/serve.log 2>&1 &
  SRV_PID=\$!
  for i in \$(seq 1 30); do
    if curl -fsS http://127.0.0.1:18787/health >/dev/null 2>&1; then break; fi
    sleep 0.2
  done
  HEALTH=\$(curl -fsS http://127.0.0.1:18787/health)
  printf '%s' \"\${HEALTH}\" | grep -q '\"ok\":true'
  DASH=\$(curl -fsS http://127.0.0.1:18787/app/dashboard)
  printf '%s' \"\${DASH}\" | grep -qi '23step'
  kill \"\${SRV_PID}\" 2>/dev/null || true
  echo 'PASS: Ubuntu 24.04 signed APT + local onboarding verified.'
"

echo "==> [4/6] Fedora 41: signed DNF/RPM install, rpm -V, rpm -Kv, hooks/pause/doctor/serve..."
docker run --rm --network "${NET_NAME}" fedora:41 bash -euo pipefail -c "
  dnf -y -q install curl python3 git >/dev/null
  curl -fsSL http://pkg-repo:8000/rpm/23step.repo -o /etc/yum.repos.d/23step.repo
  dnf -y -q install 23step
  rpm -V 23step
  test -x /usr/bin/23step

  ARCH=\$(rpm --eval '%{_arch}')
  GOARCH=amd64
  [ \"\${ARCH}\" = 'aarch64' ] && GOARCH=arm64
  curl -fsSL \"http://pkg-repo:8000/rpm/packages/23step_${TEST_VER}_linux_\${GOARCH}.rpm\" -o /tmp/23step.rpm
  rpm -Kv /tmp/23step.rpm | tee /tmp/rpmkv.txt
  grep -q 'Header V4 RSA/SHA256 Signature.*: OK' /tmp/rpmkv.txt
  grep -q 'Payload SHA256 digest: OK' /tmp/rpmkv.txt
  rpm -K /tmp/23step.rpm | grep -q 'digests signatures OK'

  VER_JSON=\$(23step version --json)
  echo \"\${VER_JSON}\"
  python3 -c 'import json,sys; d=json.loads(sys.argv[1]); assert d[\"managed_by\"]==\"rpm\", d; assert d[\"version\"]==\"${TEST_VER}\", d' \"\${VER_JSON}\"

  mkdir -p /tmp/test-repo && cd /tmp/test-repo && git init -q
  23step hooks install --repo --local-server --json claude cursor >/dev/null
  23step pause --repo
  test -f /tmp/test-repo/.23stepignore
  23step resume --repo
  23step doctor --offline --json | python3 -c 'import json,sys; d=json.load(sys.stdin); assert d[\"ok\"] is True, d'

  23step serve --addr 127.0.0.1:18787 --data /tmp/step23-data >/tmp/serve.log 2>&1 &
  SRV_PID=\$!
  for i in \$(seq 1 30); do
    if curl -fsS http://127.0.0.1:18787/health >/dev/null 2>&1; then break; fi
    sleep 0.2
  done
  HEALTH=\$(curl -fsS http://127.0.0.1:18787/health)
  printf '%s' \"\${HEALTH}\" | grep -q '\"ok\":true'
  kill \"\${SRV_PID}\" 2>/dev/null || true
  echo 'PASS: Fedora 41 signed RPM/DNF + local onboarding verified.'
"

echo "==> [5/6] Alpine 3.21: musl .apk static install, managed_by==apk, redact, serve..."
docker run --rm \
  -v "${WORK_DIR}/pkgs:/pkgs:ro" \
  alpine:3.21 sh -eu -c "
  apk add --no-cache -q curl
  ARCH=\$(apk --print-arch)
  GOARCH=amd64
  [ \"\${ARCH}\" = 'aarch64' ] && GOARCH=arm64
  apk add --allow-untrusted -q \"/pkgs/23step_${TEST_VER}_linux_\${GOARCH}.apk\"
  test -x /usr/bin/23step
  23step version --json | grep -Eq '\"managed_by\":[[:space:]]*\"apk\"'
  printf '%s%s\n' 'sk_live_' '1234567890abcdef1234567890' | 23step redact --json | grep -Eq '\"redacted\":[[:space:]]*true'
  23step serve --addr 127.0.0.1:18787 --data /tmp/step23-data >/tmp/serve.log 2>&1 &
  SRV_PID=\$!
  i=0
  while [ \$i -lt 30 ]; do
    if curl -fsS http://127.0.0.1:18787/health >/dev/null 2>&1; then break; fi
    sleep 0.2
    i=\$((i + 1))
  done
  HEALTH=\$(curl -fsS http://127.0.0.1:18787/health)
  printf '%s' \"\${HEALTH}\" | grep -q '\"ok\":true'
  kill \"\${SRV_PID}\" 2>/dev/null || true
  echo 'PASS: Alpine 3.21 musl .apk static binary verified.'
"

echo "==> [6/6] Python 3.12: PEP 427 binary PyPI wheel pip install in clean venv..."
docker run --rm \
  -v "${WORK_DIR}/wheels:/wheels:ro" \
  python:3.12-slim bash -euo pipefail -c "
  python3 -m venv /tmp/venv
  /tmp/venv/bin/pip install --no-cache-dir --no-index --find-links /wheels 23step
  export PATH=\"/tmp/venv/bin:\${PATH}\"

  which 23step | grep -q '^/tmp/venv/bin/23step$'
  23step --version | grep -q '${TEST_VER}'
  /tmp/venv/bin/python -m step23 version --json | python3 -c 'import json,sys; d=json.load(sys.stdin); assert d[\"version\"]==\"${TEST_VER}\", d'
  /tmp/venv/bin/python -c 'import step23, os; p=step23.find_23step_bin(); assert os.path.isfile(p) and os.access(p, os.X_OK), p'

  23step hooks install --global --local-server --json claude cursor codex gemini antigravity >/dev/null
  23step mcp install --global --local --json all >/dev/null

  23step serve --addr 127.0.0.1:18787 --data /tmp/step23-data >/tmp/serve.log 2>&1 &
  SRV_PID=\$!
  /tmp/venv/bin/python - <<'PY'
import json, time, urllib.request
for _ in range(40):
    try:
        with urllib.request.urlopen('http://127.0.0.1:18787/health', timeout=2) as r:
            if r.status == 200:
                break
    except Exception:
        time.sleep(0.2)
req = urllib.request.Request(
    'http://127.0.0.1:18787/mcp',
    data=json.dumps({'jsonrpc': '2.0', 'id': 1, 'method': 'tools/list'}).encode(),
    headers={'Content-Type': 'application/json'},
    method='POST',
)
with urllib.request.urlopen(req, timeout=5) as r:
    body = json.loads(r.read().decode())
names = {t['name'] for t in body['result']['tools']}
assert {'get_run_summary', 'inspect_step', 'search_run_logs', 'get_step_image', 'set_run_prompt', 'record_command', 'annotate_run'}.issubset(names), names
PY
  kill \"\${SRV_PID}\" 2>/dev/null || true
  echo 'PASS: Python 3.12 PyPI wheel install + MCP + serve verified.'
"

echo ""
echo "ALL LOCAL INSTALLER & MULTI-DISTRO ONBOARDING E2E CHECKS PASSED!"
