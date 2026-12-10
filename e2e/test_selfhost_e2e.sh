#!/usr/bin/env bash
# Suite 3: Self-Hosted Docker (`23Step/23step` AGPL-3.0 OSS + Enterprise SSO) Full Onboarding E2E.
#
# Builds `23step:e2e` (pure AGPL-3.0) and `23step-ee:e2e` (Enterprise) directly from
# this repository (zero external repo clones or private registry auth needed):
#   3A. 1-Container Embedded SQLite (zero-env-var auto-secrets, restart persistence,
#       non-interactive admin bootstrap, CLI hooks, CDP screenshot, authenticated MCP)
#   3B. Postgres 16 + Forced Row-Level Security (`postgres-init.sql`, `/migrate`,
#       unprivileged `step23_runtime`, pg_class `relforcerowsecurity` verification)
#   3C. Generic OIDC (RS256 + PKCE S256 + allowed domains) & Trusted Auth Proxy
#       (fail-closed boot without CIDRs, untrusted spoof blocked, trusted CIDR allowed)
#   3D. LastLook BYOK (in-process OpenAI-compatible mock LLM) + Enterprise Cloud Badge Relay
#       (verify Free gets 402, upgrade org to Enterprise, mint sr_ key, sandboxed SVG + ETag/304,
#       302 enterprise redirect, base_url update, open-redirect defense, key revocation)
set -euo pipefail

SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
REPO_ROOT=$(CDPATH= cd -- "${SCRIPT_DIR}/.." && pwd)

SERVER_DIR="${STEP23_SERVER_DIR:-${REPO_ROOT}}"
SERVER_IMG="${STEP23_SERVER_IMAGE:-23step:e2e}"
SERVER_EE_IMG="${STEP23_SERVER_EE_IMAGE:-23step-ee:e2e}"
SANDBOX_IMG="${STEP23_SANDBOX_IMAGE:-23step-e2e-sandbox:local}"
SKIP_BUILD="${STEP23_E2E_SKIP_BUILD:-0}"

WORK_DIR=$(mktemp -d "${TMPDIR:-/tmp}/23step-e2e-sh.XXXXXX")
NET_NAME="step23-e2e-sh-$$"
VOL_SQLITE="step23-e2e-sh-sqlite-$$"
VOL_PG="step23-e2e-sh-pg-$$"
VOL_CLOUD_RELAY="step23-e2e-sh-relay-$$"

CONTAINERS=(
  "sh-sqlite-$$"
  "sh-bootstrap-$$"
  "sh-postgres-$$"
  "sh-pg-$$"
  "sh-proxy-untrusted-$$"
  "sh-proxy-trusted-$$"
  "sh-cloud-relay-$$"
  "sh-mock-services-$$"
  "sh-oidc-$$"
  "sh-enterprise-$$"
)

FAILED=1
cleanup() {
  if [[ "${FAILED}" == "1" ]]; then
    echo "--- Dumping self-host E2E container logs on failure ---" >&2
    for c in "${CONTAINERS[@]}"; do
      if docker ps -a --format '{{.Names}}' | grep -qx "${c}"; then
        echo "=== logs: ${c} ===" >&2
        docker logs --tail 60 "${c}" >&2 || true
      fi
    done
  fi
  for c in "${CONTAINERS[@]}"; do
    docker rm -f "${c}" >/dev/null 2>&1 || true
  done
  docker volume rm -f "${VOL_SQLITE}" "${VOL_PG}" "${VOL_CLOUD_RELAY}" >/dev/null 2>&1 || true
  docker network rm "${NET_NAME}" >/dev/null 2>&1 || true
  if [[ -d "${WORK_DIR}" ]]; then
    if ! rm -rf "${WORK_DIR}" 2>/dev/null; then
      docker run --rm -v "${WORK_DIR}:/cleanup" alpine:3.21 sh -c 'rm -rf /cleanup/* /cleanup/.[!.]* /cleanup/..?*' >/dev/null 2>&1 || true
      rm -rf "${WORK_DIR}" 2>/dev/null || true
    fi
  fi
}
trap cleanup EXIT

echo "==> [1/8] Using unified 23step checkout at ${SERVER_DIR}"

if [[ "${SKIP_BUILD}" != "1" ]]; then
  echo "==> [2/8] Building ${SERVER_IMG} (AGPL-3.0 OSS), ${SERVER_EE_IMG} (Enterprise), and ${SANDBOX_IMG} images..."
  docker build --target oss -f "${SERVER_DIR}/Dockerfile" -t "${SERVER_IMG}" "${SERVER_DIR}"
  docker build --target ee -f "${SERVER_DIR}/Dockerfile" -t "${SERVER_EE_IMG}" "${SERVER_DIR}"
  docker build -f "${REPO_ROOT}/e2e/Dockerfile.sandbox" -t "${SANDBOX_IMG}" "${REPO_ROOT}"
else
  echo "==> [2/8] Reusing prebuilt images (${SERVER_IMG}, ${SERVER_EE_IMG}, ${SANDBOX_IMG})"
fi

echo "==> [3/8] Creating isolated Docker network & verifying fail-closed Auth Proxy boot..."
docker network create "${NET_NAME}" >/dev/null

# Mint an ephemeral Ed25519 test license keypair + SSO & Badge Relay token for Path 3C/3D Enterprise containers.
EE_LIC_JSON=$(docker run --rm -i "${SANDBOX_IMG}" python3 - <<'PY'
import base64, datetime, json, subprocess, tempfile, os
with tempfile.TemporaryDirectory() as td:
    priv = os.path.join(td, "priv.pem")
    pub_der = os.path.join(td, "pub.der")
    msg = os.path.join(td, "msg.bin")
    sig = os.path.join(td, "sig.bin")
    subprocess.check_call(["openssl", "genpkey", "-algorithm", "ED25519", "-out", priv], stderr=subprocess.DEVNULL)
    subprocess.check_call(["openssl", "pkey", "-in", priv, "-pubout", "-outform", "DER", "-out", pub_der], stderr=subprocess.DEVNULL)
    # SPKI DER for Ed25519 ends with the raw 32-byte public key.
    raw_pub = open(pub_der, "rb").read()[-32:]
    now = datetime.datetime.now(datetime.timezone.utc)
    claims = {
        "id": "lic_e2e_selfhost",
        "customer": "23step E2E",
        "tier": "enterprise",
        "features": ["sso", "badge_relay"],
        "issued_at": (now - datetime.timedelta(minutes=2)).strftime("%Y-%m-%dT%H:%M:%SZ"),
        "expires_at": (now + datetime.timedelta(days=7)).strftime("%Y-%m-%dT%H:%M:%SZ"),
        "grace_days": 1,
    }
    payload = base64.urlsafe_b64encode(json.dumps(claims, separators=(",", ":")).encode()).rstrip(b"=").decode()
    signing_input = ("st23lic_v1." + payload).encode()
    open(msg, "wb").write(signing_input)
    subprocess.check_call(["openssl", "pkeyutl", "-sign", "-inkey", priv, "-rawin", "-in", msg, "-out", sig])
    sig_b64 = base64.urlsafe_b64encode(open(sig, "rb").read()).rstrip(b"=").decode()
    print(json.dumps({"pub": raw_pub.hex(), "key": f"st23lic_v1.{payload}.{sig_b64}"}))
PY
)
EE_TEST_PUB=$(python3 -c 'import json,sys; print(json.loads(sys.argv[1])["pub"])' "${EE_LIC_JSON}")
EE_TEST_KEY=$(python3 -c 'import json,sys; print(json.loads(sys.argv[1])["key"])' "${EE_LIC_JSON}")

# Fail-closed boot check (both OSS and EE): STEP23_AUTH_PROXY_HEADER without TRUSTED_CIDRS MUST exit non-zero!
for check_img in "${SERVER_IMG}" "${SERVER_EE_IMG}"; do
  if docker run --rm \
    -e STEP23_STORAGE=local \
    -e STEP23_LOCAL_DIR=/data \
    -e STEP23_AUTH_PROXY_HEADER=X-Auth-Request-Email \
    "${check_img}" >"${WORK_DIR}/fail-closed.log" 2>&1; then
    echo "ERROR: ${check_img} booted with STEP23_AUTH_PROXY_HEADER and empty TRUSTED_CIDRS!" >&2
    cat "${WORK_DIR}/fail-closed.log" >&2
    exit 1
  fi
  grep -qi "STEP23_AUTH_PROXY_TRUSTED_CIDRS" "${WORK_DIR}/fail-closed.log"
done
echo "  Verified fail-closed Auth Proxy boot check (OSS + EE)."

echo "==> [4/8] Starting Path 3A (SQLite + Bootstrap), Path 3B (Postgres 16 + /migrate + Forced RLS), Path 3C (Proxy + Mock OIDC), and Cloud Relay..."
# 3A-1: Zero-env-var 1-container SQLite with persistent named volume /data.
docker volume create "${VOL_SQLITE}" >/dev/null
docker run -d --name "sh-sqlite-$$" \
  --network "${NET_NAME}" \
  --network-alias sh-sqlite \
  -v "${VOL_SQLITE}:/data" \
  "${SERVER_IMG}" >/dev/null

# 3A-2: Non-interactive local admin bootstrap container.
docker run -d --name "sh-bootstrap-$$" \
  --network "${NET_NAME}" \
  --network-alias sh-bootstrap \
  -e STEP23_LOCAL_ADMIN_EMAIL=ops@acme.internal \
  -e STEP23_LOCAL_ADMIN_PASSWORD=bootstrap-secret-pass \
  -e STEP23_LOCAL_ADMIN_NAME="Ops Admin" \
  "${SERVER_IMG}" >/dev/null

# 3B: Postgres 16 + real postgres-init.sql -> /migrate -> unprivileged step23_runtime server.
docker volume create "${VOL_PG}" >/dev/null
docker run -d --name "sh-postgres-$$" \
  --network "${NET_NAME}" \
  --network-alias postgres \
  -e POSTGRES_DB=step23 \
  -e POSTGRES_USER=postgres \
  -e POSTGRES_PASSWORD=postgres_change_me \
  -v "${VOL_PG}:/var/lib/postgresql/data" \
  -v "${SERVER_DIR}/server/postgres-init.sql:/docker-entrypoint-initdb.d/01-roles.sql:ro" \
  postgres:16-alpine >/dev/null

echo "  Waiting for Postgres 16 TCP + 01-roles.sql initialization..."
PG_READY=0
for i in $(seq 1 60); do
  if docker exec -e PGPASSWORD=step23_migrator_change_me "sh-postgres-$$" \
    psql -h 127.0.0.1 -U step23_migrator -d step23 -tAc "SELECT 1" >/dev/null 2>&1; then
    PG_READY=1
    break
  fi
  sleep 0.5
done
if [[ "${PG_READY}" != "1" ]]; then
  echo "ERROR: Postgres 16 did not become ready with step23_migrator role" >&2
  exit 1
fi

echo "  Running real /migrate init container against Postgres 16..."
docker run --rm \
  --network "${NET_NAME}" \
  --entrypoint /migrate \
  -e STEP23_MIGRATE_URL="postgres://step23_migrator:step23_migrator_change_me@postgres:5432/step23?sslmode=disable" \
  -e STEP23_DB_RUNTIME_ROLE=step23_runtime \
  "${SERVER_IMG}"

# Audit forced Row-Level Security directly in Postgres pg_class catalog!
RLS_AUDIT=$(docker exec "sh-postgres-$$" psql -U postgres -d step23 -tAc \
  "SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='public' AND c.relname IN ('runs','members','local_users','relay_instances','relay_badges','user_host_harnesses','user_host_daemons','session_launch_requests') AND c.relrowsecurity AND c.relforcerowsecurity;")
if [[ "${RLS_AUDIT}" != "8" ]]; then
  echo "ERROR: Expected all 8 tenant tables (including Launch tables) to have FORCE ROW LEVEL SECURITY enabled, got ${RLS_AUDIT}" >&2
  exit 1
fi
echo "  Verified Postgres 16 FORCE ROW LEVEL SECURITY enabled on core, V58, and Launch tables (8/8)."

docker run -d --name "sh-pg-$$" \
  --network "${NET_NAME}" \
  --network-alias sh-pg \
  -e STEP23_EDITION=oss \
  -e STEP23_STORAGE=local \
  -e STEP23_LOCAL_DIR=/data \
  -e STEP23_SERVE_APP=1 \
  -e STEP23_SERVE_MCP=1 \
  -e STEP23_AUTO_SECRETS=1 \
  -e DATABASE_URL="postgres://step23_runtime:step23_runtime_change_me@postgres:5432/step23?sslmode=disable" \
  "${SERVER_IMG}" >/dev/null

# 3C: Untrusted vs Trusted Auth Proxy containers (Enterprise edition + ephemeral signed test license).
docker run -d --name "sh-proxy-untrusted-$$" \
  --network "${NET_NAME}" \
  --network-alias sh-proxy-untrusted \
  -e STEP23_EDITION=enterprise \
  -e STEP23_LICENSE_PUBKEY="${EE_TEST_PUB}" \
  -e STEP23_LICENSE_KEY="${EE_TEST_KEY}" \
  -e STEP23_AUTH_PROXY_HEADER=X-Auth-Request-Email \
  -e STEP23_AUTH_PROXY_NAME_HEADER=X-Auth-Request-Name \
  -e STEP23_AUTH_PROXY_TRUSTED_CIDRS=203.0.113.0/24 \
  "${SERVER_EE_IMG}" >/dev/null

docker run -d --name "sh-proxy-trusted-$$" \
  --network "${NET_NAME}" \
  --network-alias sh-proxy-trusted \
  -e STEP23_EDITION=enterprise \
  -e STEP23_LICENSE_PUBKEY="${EE_TEST_PUB}" \
  -e STEP23_LICENSE_KEY="${EE_TEST_KEY}" \
  -e STEP23_AUTH_PROXY_HEADER=X-Auth-Request-Email \
  -e STEP23_AUTH_PROXY_NAME_HEADER=X-Auth-Request-Name \
  -e STEP23_AUTH_PROXY_TRUSTED_CIDRS=10.0.0.0/8,172.16.0.0/12,192.168.0.0/16,127.0.0.1/32 \
  "${SERVER_EE_IMG}" >/dev/null

# Mock services container (OpenAI-compatible BYOK LLM on :18080 + RS256/PKCE OIDC IdP on :18090).
docker run -d --name "sh-mock-services-$$" \
  --network "${NET_NAME}" \
  --network-alias mock-services \
  -v "${REPO_ROOT}/e2e:/opt/e2e:ro" \
  -e MOCK_OIDC_ISSUER=http://mock-services:18090 \
  -e MOCK_OIDC_CLIENT_ID=23step-e2e \
  "${SANDBOX_IMG}" \
  python3 /opt/e2e/mock_services.py >/dev/null

# Cloud Badge Relay server (runs 23step-ee with STEP23_EDITION=cloud + STEP23_LOCAL_AUTH=1).
docker volume create "${VOL_CLOUD_RELAY}" >/dev/null
docker run -d --name "sh-cloud-relay-$$" \
  --network "${NET_NAME}" \
  --network-alias sh-cloud-relay \
  -v "${VOL_CLOUD_RELAY}:/data" \
  -e STEP23_EDITION=cloud \
  -e STEP23_LICENSE_PUBKEY="${EE_TEST_PUB}" \
  -e STEP23_LICENSE_KEY="${EE_TEST_KEY}" \
  -e STEP23_LOCAL_AUTH=1 \
  -e STEP23_STORAGE=local \
  -e STEP23_LOCAL_DIR=/data \
  -e STEP23_SERVE_APP=1 \
  -e STEP23_SERVE_MCP=1 \
  -e STEP23_AUTO_SECRETS=1 \
  -e STEP23_PUBLIC_URL=http://sh-cloud-relay:8080 \
  -e STEP23_APP_URL=http://sh-cloud-relay:8080 \
  "${SERVER_EE_IMG}" >/dev/null

# Wait for mock-services & core servers to report healthy before starting OIDC & Enterprise containers.
echo "==> [5/8] Waiting for services and verifying Enterprise Cloud Badge Relay gating..."
docker run --rm -i --network "${NET_NAME}" "${SANDBOX_IMG}" python3 - <<'PY'
import time, urllib.request
targets = [
    "http://mock-services:18080/health",
    "http://mock-services:18090/health",
    "http://sh-sqlite:8080/health",
    "http://sh-bootstrap:8080/health",
    "http://sh-pg:8080/health",
    "http://sh-proxy-untrusted:8080/health",
    "http://sh-proxy-trusted:8080/health",
    "http://sh-cloud-relay:8080/health",
]
deadline = time.time() + 45.0
for url in targets:
    while time.time() < deadline:
        try:
            with urllib.request.urlopen(url, timeout=2.0) as r:
                if r.status == 200:
                    break
        except Exception:
            time.sleep(0.25)
    else:
        raise SystemExit(f"Timed out waiting for {url}")
print("  All base containers healthy.")
PY

# Verify pure AGPL-3.0 OSS image refuses Enterprise SSO, plugin, Team Brain, and Badge Relay routes (HTTP 501).
docker run --rm -i --network "${NET_NAME}" "${SANDBOX_IMG}" python3 - <<'PY'
import urllib.error, urllib.request
for path in ("/auth/oidc/start", "/auth/microsoft/start", "/app/marketplace/lore", "/app/brain", "/app/relay-keys"):
    req = urllib.request.Request(f"http://sh-sqlite:8080{path}", headers={"Accept": "application/json"})
    try:
        with urllib.request.urlopen(req, timeout=5) as r:
            raise SystemExit(f"Expected 501 for OSS {path}, got {r.status}")
    except urllib.error.HTTPError as e:
        if e.code != 501:
            raise SystemExit(f"Expected 501 for OSS {path}, got {e.code}")
print("  Verified OSS image gates Enterprise SSO, plugins, Team Brain, and Badge Relay (501).")
PY

# Start OIDC server (Enterprise edition + ephemeral signed test license) now that mock-services:18090 is ready.
docker run -d --name "sh-oidc-$$" \
  --network "${NET_NAME}" \
  --network-alias sh-oidc \
  -e STEP23_EDITION=enterprise \
  -e STEP23_LICENSE_PUBKEY="${EE_TEST_PUB}" \
  -e STEP23_LICENSE_KEY="${EE_TEST_KEY}" \
  -e STEP23_PUBLIC_URL=http://sh-oidc:8080 \
  -e STEP23_APP_URL=http://sh-oidc:8080 \
  -e STEP23_OIDC_NAME="E2E Keycloak" \
  -e STEP23_OIDC_ISSUER=http://mock-services:18090 \
  -e STEP23_OIDC_CLIENT_ID=23step-e2e \
  -e STEP23_OIDC_CLIENT_SECRET=e2e-oidc-secret \
  -e STEP23_OIDC_ALLOWED_DOMAINS=@corp.example \
  "${SERVER_EE_IMG}" >/dev/null

# Bootstrap an account on sh-cloud-relay, confirm Free plan is blocked (402), upgrade org to Enterprise,
# and mint an sr_ relay key pinned to https://23step.internal.corp.
RELAY_COOKIE=$(docker run --rm -i --network "${NET_NAME}" "${SANDBOX_IMG}" python3 - <<'PY'
import json, urllib.error, urllib.request

base = "http://sh-cloud-relay:8080"
req = urllib.request.Request(
    f"{base}/auth/local/setup",
    data=json.dumps({"email": "relayadmin@acme.example", "password": "enterprise-relay-password", "display_name": "Relay Admin"}).encode(),
    headers={"Content-Type": "application/json", "Accept": "application/json"},
    method="POST",
)
with urllib.request.urlopen(req, timeout=10) as r:
    assert r.status == 201, r.status
    cookies = "; ".join(c.split(";", 1)[0] for c in (r.headers.get_all("Set-Cookie") or []))

# Fresh Free-tier org MUST receive 402 Payment Required on POST /app/relay-keys.
req_free = urllib.request.Request(
    f"{base}/app/relay-keys",
    data=json.dumps({"name": "Acme Internal VPC", "base_url": "https://23step.internal.corp"}).encode(),
    headers={"Content-Type": "application/json", "Accept": "application/json", "Cookie": cookies, "Sec-Fetch-Site": "same-origin"},
    method="POST",
)
try:
    with urllib.request.urlopen(req_free, timeout=10) as r:
        raise SystemExit(f"Expected 402 for Free plan POST /app/relay-keys, got {r.status}")
except urllib.error.HTTPError as e:
    if e.code != 402:
        raise SystemExit(f"Expected 402 for Free plan POST /app/relay-keys, got {e.code}: {e.read()!r}")

print(cookies)
PY
)
echo "  Verified Free Cloud plan receives 402 Payment Required on POST /app/relay-keys."

docker run --rm -i --user 0:0 -v "${VOL_CLOUD_RELAY}:/data" "${SANDBOX_IMG}" python3 - <<'PY'
import glob, os, sqlite3

db_path = "/data/meta.db"
st = os.stat(db_path)
conn = sqlite3.connect(db_path, timeout=15)
conn.execute("PRAGMA busy_timeout=5000")
cur = conn.execute("UPDATE orgs SET plan = 'enterprise', plan_status = 'active'")
assert cur.rowcount >= 1, f"Expected >=1 org row updated, got {cur.rowcount}"
conn.commit()
conn.close()
for p in glob.glob("/data/meta.db*"):
    os.chown(p, st.st_uid, st.st_gid)
PY

RELAY_ENV_JSON=$(docker run --rm -i --network "${NET_NAME}" -e RELAY_COOKIE="${RELAY_COOKIE}" "${SANDBOX_IMG}" python3 - <<'PY'
import json, os, urllib.request

base = "http://sh-cloud-relay:8080"
cookies = os.environ["RELAY_COOKIE"]
req2 = urllib.request.Request(
    f"{base}/app/relay-keys",
    data=json.dumps({"name": "Acme Internal VPC", "base_url": "https://23step.internal.corp"}).encode(),
    headers={"Content-Type": "application/json", "Accept": "application/json", "Cookie": cookies, "Sec-Fetch-Site": "same-origin"},
    method="POST",
)
with urllib.request.urlopen(req2, timeout=10) as r:
    assert r.status == 201, r.status
    minted = json.loads(r.read().decode())

print(json.dumps({"id": minted["id"], "key": minted["key"]}))
PY
)

RELAY_KEY_ID=$(python3 -c 'import json,sys; print(json.loads(sys.argv[1])["id"])' "${RELAY_ENV_JSON}")
RELAY_KEY=$(python3 -c 'import json,sys; print(json.loads(sys.argv[1])["key"])' "${RELAY_ENV_JSON}")

# Start Path 3D Enterprise self-hosted server wired to mock BYOK LLM + Enterprise Cloud Badge Relay.
docker run -d --name "sh-enterprise-$$" \
  --network "${NET_NAME}" \
  --network-alias sh-enterprise \
  -e STEP23_EDITION=enterprise \
  -e STEP23_LICENSE_PUBKEY="${EE_TEST_PUB}" \
  -e STEP23_LICENSE_KEY="${EE_TEST_KEY}" \
  -e STEP23_STORAGE=local \
  -e STEP23_LOCAL_DIR=/data \
  -e STEP23_SERVE_APP=1 \
  -e STEP23_SERVE_MCP=1 \
  -e STEP23_PUBLIC_URL=https://23step.internal.corp \
  -e STEP23_APP_URL=https://23step.internal.corp \
  -e STEP23_LLM_PROVIDER=openai_compatible \
  -e STEP23_LLM_BASE_URL=http://mock-services:18080/v1 \
  -e STEP23_LLM_API_KEY=test-byok-key \
  -e STEP23_LLM_MODEL=e2e-mock-model \
  -e STEP23_BADGE_RELAY_URL=http://sh-cloud-relay:8080 \
  -e STEP23_BADGE_RELAY_KEY="${RELAY_KEY}" \
  "${SERVER_EE_IMG}" >/dev/null

docker run --rm -i --network "${NET_NAME}" "${SANDBOX_IMG}" python3 - <<'PY'
import time, urllib.request
for url in ("http://sh-oidc:8080/health", "http://sh-enterprise:8080/health"):
    deadline = time.time() + 30.0
    while time.time() < deadline:
        try:
            with urllib.request.urlopen(url, timeout=2.0) as r:
                if r.status == 200:
                    break
        except Exception:
            time.sleep(0.25)
    else:
        raise SystemExit(f"Timed out waiting for {url}")
PY

echo "==> [6/8] Executing Self-Hosted Onboarding E2E suite (Paths 3A, 3B, 3C, 3D)..."
mkdir -p "${WORK_DIR}/state"
chmod 0777 "${WORK_DIR}/state"

docker run --rm \
  --network "${NET_NAME}" \
  -v "${REPO_ROOT}/e2e:/opt/e2e:ro" \
  -v "${WORK_DIR}/state:/state" \
  -e SH_SQLITE_URL=http://sh-sqlite:8080 \
  -e SH_BOOTSTRAP_URL=http://sh-bootstrap:8080 \
  -e SH_PG_URL=http://sh-pg:8080 \
  -e SH_OIDC_URL=http://sh-oidc:8080 \
  -e SH_PROXY_UNTRUSTED_URL=http://sh-proxy-untrusted:8080 \
  -e SH_PROXY_TRUSTED_URL=http://sh-proxy-trusted:8080 \
  -e SH_CLOUD_RELAY_URL=http://sh-cloud-relay:8080 \
  -e SH_ENTERPRISE_URL=http://sh-enterprise:8080 \
  -e SH_MOCK_LLM_URL=http://mock-services:18080 \
  -e SH_RELAY_COOKIE="${RELAY_COOKIE}" \
  -e SH_RELAY_KEY_ID="${RELAY_KEY_ID}" \
  -e SH_RELAY_KEY="${RELAY_KEY}" \
  -e SH_PERSIST_OUT=/state/persist.json \
  "${SANDBOX_IMG}" \
  python3 /opt/e2e/test_selfhost_e2e.py

echo "==> [7/8] Restarting 1-container SQLite server to prove /data/.secrets.json & DB persistence..."
docker restart "sh-sqlite-$$" >/dev/null

docker run --rm -i \
  --network "${NET_NAME}" \
  -v "${WORK_DIR}/state:/state:ro" \
  "${SANDBOX_IMG}" python3 - <<'PY'
import json, time, urllib.request
saved = json.loads(open("/state/persist.json", encoding="utf-8").read())
base = "http://sh-sqlite:8080"
deadline = time.time() + 30.0
while time.time() < deadline:
    try:
        with urllib.request.urlopen(f"{base}/health", timeout=2.0) as r:
            if r.status == 200:
                break
    except Exception:
        time.sleep(0.25)
else:
    raise SystemExit("sh-sqlite did not recover after docker restart")

# Session cookie minted BEFORE restart must still validate (proves /data/.secrets.json persisted)!
req = urllib.request.Request(f"{base}/auth/me", headers={"Cookie": saved["cookie"]})
with urllib.request.urlopen(req, timeout=5.0) as r:
    body = r.read().decode()
    assert r.status == 200 and saved["email"] in body, f"Session failed after restart: {r.status} {body}"

# Recorded run & API key minted BEFORE restart must still work over MCP!
req2 = urllib.request.Request(
    f"{base}/mcp",
    data=json.dumps({
        "jsonrpc": "2.0",
        "id": 1,
        "method": "tools/call",
        "params": {"name": "get_run_summary", "arguments": {"run_id": saved["run_id"]}},
    }).encode(),
    headers={"Content-Type": "application/json", "Authorization": f"Bearer {saved['api_key']}"},
    method="POST",
)
with urllib.request.urlopen(req2, timeout=5.0) as r:
    res = json.loads(r.read().decode())["result"]
    assert res.get("isError") is not True, res
print("  PASS: Session cookie, /data/.secrets.json, API key, and SQLite runs survived container restart.")
PY

echo "==> [8/8] ALL SELF-HOSTED DOCKER ONBOARDING E2E CHECKS PASSED!"
FAILED=0
