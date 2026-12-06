#!/usr/bin/env bash
# Suite 3: Self-Hosted Docker (`23Step/23step-backend` AGPLv3) Full Onboarding E2E.
#
# Builds `23step-backend:e2e` directly from public `23Step/23step-backend` (zero
# private GHCR registry auth needed) and verifies all self-hosted onboarding paths:
#   3A. 1-Container Embedded SQLite (zero-env-var auto-secrets, restart persistence,
#       non-interactive admin bootstrap, CLI hooks, CDP screenshot, authenticated MCP)
#   3B. Postgres 16 + Forced Row-Level Security (`postgres-init.sql`, `/migrate`,
#       unprivileged `step23_runtime`, pg_class `relforcerowsecurity` verification)
#   3C. Generic OIDC (RS256 + PKCE S256 + allowed domains) & Trusted Auth Proxy
#       (fail-closed boot without CIDRs, untrusted spoof blocked, trusted CIDR allowed)
#   3D. LastLook BYOK (in-process OpenAI-compatible mock LLM) + Free Cloud Badge Relay
#       (mint sr_ key, sandboxed SVG + ETag/304, 302 enterprise redirect, base_url update,
#       open-redirect defense, key revocation)
set -euo pipefail

SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
REPO_ROOT=$(CDPATH= cd -- "${SCRIPT_DIR}/.." && pwd)

SERVER_DIR="${STEP23_SERVER_DIR:-}"
SERVER_IMG="${STEP23_SERVER_IMAGE:-23step-backend:e2e}"
SANDBOX_IMG="${STEP23_SANDBOX_IMAGE:-23step-e2e-sandbox:local}"
SKIP_BUILD="${STEP23_E2E_SKIP_BUILD:-0}"

WORK_DIR=$(mktemp -d "${TMPDIR:-/tmp}/23step-e2e-sh.XXXXXX")
NET_NAME="step23-e2e-sh-$$"
VOL_SQLITE="step23-e2e-sh-sqlite-$$"
VOL_PG="step23-e2e-sh-pg-$$"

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
  docker volume rm -f "${VOL_SQLITE}" "${VOL_PG}" >/dev/null 2>&1 || true
  docker network rm "${NET_NAME}" >/dev/null 2>&1 || true
  if [[ -d "${WORK_DIR}" ]]; then
    if ! rm -rf "${WORK_DIR}" 2>/dev/null; then
      docker run --rm -v "${WORK_DIR}:/cleanup" alpine:3.21 sh -c 'rm -rf /cleanup/* /cleanup/.[!.]* /cleanup/..?*' >/dev/null 2>&1 || true
      rm -rf "${WORK_DIR}" 2>/dev/null || true
    fi
  fi
}
trap cleanup EXIT

if [[ -z "${SERVER_DIR}" ]]; then
  echo "==> [1/8] Cloning public 23Step/23step-backend..."
  SERVER_DIR="${WORK_DIR}/23step-backend"
  git clone --depth 1 https://github.com/23Step/23step-backend.git "${SERVER_DIR}"
else
  echo "==> [1/8] Using 23step-backend checkout at ${SERVER_DIR}"
fi

if [[ "${SKIP_BUILD}" != "1" ]]; then
  echo "==> [2/8] Building 23step-backend:e2e and 23step-e2e-sandbox images..."
  if [[ -f "${SERVER_DIR}/Dockerfile.oss" ]]; then docker build -f "${SERVER_DIR}/Dockerfile.oss" -t "${SERVER_IMG}" "${SERVER_DIR}"; else docker build -t "${SERVER_IMG}" "${SERVER_DIR}"; fi
  docker build -f "${REPO_ROOT}/e2e/Dockerfile.sandbox" -t "${SANDBOX_IMG}" "${REPO_ROOT}"
else
  echo "==> [2/8] Reusing prebuilt images (${SERVER_IMG}, ${SANDBOX_IMG})"
fi

echo "==> [3/8] Creating isolated Docker network & verifying fail-closed Auth Proxy boot..."
docker network create "${NET_NAME}" >/dev/null

# Fail-closed boot check: STEP23_AUTH_PROXY_HEADER without STEP23_AUTH_PROXY_TRUSTED_CIDRS MUST exit non-zero!
if docker run --rm \
  -e STEP23_EDITION=oss \
  -e STEP23_STORAGE=local \
  -e STEP23_LOCAL_DIR=/data \
  -e STEP23_AUTH_PROXY_HEADER=X-Auth-Request-Email \
  "${SERVER_IMG}" >"${WORK_DIR}/fail-closed.log" 2>&1; then
  echo "ERROR: 23step-backend booted with STEP23_AUTH_PROXY_HEADER and empty TRUSTED_CIDRS!" >&2
  cat "${WORK_DIR}/fail-closed.log" >&2
  exit 1
fi
grep -qi "STEP23_AUTH_PROXY_TRUSTED_CIDRS" "${WORK_DIR}/fail-closed.log"
echo "  Verified fail-closed Auth Proxy boot check."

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
  -v "${SERVER_DIR}/postgres-init.sql:/docker-entrypoint-initdb.d/01-roles.sql:ro" \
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
  "SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='public' AND c.relname IN ('runs','members','local_users','relay_instances','relay_badges') AND c.relrowsecurity AND c.relforcerowsecurity;")
if [[ "${RLS_AUDIT}" != "5" ]]; then
  echo "ERROR: Expected all 5 tenant tables to have FORCE ROW LEVEL SECURITY enabled, got ${RLS_AUDIT}" >&2
  exit 1
fi
echo "  Verified Postgres 16 FORCE ROW LEVEL SECURITY enabled on core + V58 tables (5/5)."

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

# 3C: Untrusted vs Trusted Auth Proxy containers.
docker run -d --name "sh-proxy-untrusted-$$" \
  --network "${NET_NAME}" \
  --network-alias sh-proxy-untrusted \
  -e STEP23_AUTH_PROXY_HEADER=X-Auth-Request-Email \
  -e STEP23_AUTH_PROXY_NAME_HEADER=X-Auth-Request-Name \
  -e STEP23_AUTH_PROXY_TRUSTED_CIDRS=203.0.113.0/24 \
  "${SERVER_IMG}" >/dev/null

docker run -d --name "sh-proxy-trusted-$$" \
  --network "${NET_NAME}" \
  --network-alias sh-proxy-trusted \
  -e STEP23_AUTH_PROXY_HEADER=X-Auth-Request-Email \
  -e STEP23_AUTH_PROXY_NAME_HEADER=X-Auth-Request-Name \
  -e STEP23_AUTH_PROXY_TRUSTED_CIDRS=10.0.0.0/8,172.16.0.0/12,192.168.0.0/16,127.0.0.1/32 \
  "${SERVER_IMG}" >/dev/null

# Mock services container (OpenAI-compatible BYOK LLM on :18080 + RS256/PKCE OIDC IdP on :18090).
docker run -d --name "sh-mock-services-$$" \
  --network "${NET_NAME}" \
  --network-alias mock-services \
  -v "${REPO_ROOT}/e2e:/opt/e2e:ro" \
  -e MOCK_OIDC_ISSUER=http://mock-services:18090 \
  -e MOCK_OIDC_CLIENT_ID=23step-e2e \
  "${SANDBOX_IMG}" \
  python3 /opt/e2e/mock_services.py >/dev/null

# Cloud Badge Relay server (runs 23step-backend with STEP23_EDITION=cloud + STEP23_LOCAL_AUTH=1).
docker run -d --name "sh-cloud-relay-$$" \
  --network "${NET_NAME}" \
  --network-alias sh-cloud-relay \
  -e STEP23_EDITION=cloud \
  -e STEP23_LOCAL_AUTH=1 \
  -e STEP23_STORAGE=local \
  -e STEP23_LOCAL_DIR=/data \
  -e STEP23_SERVE_APP=1 \
  -e STEP23_SERVE_MCP=1 \
  -e STEP23_AUTO_SECRETS=1 \
  -e STEP23_PUBLIC_URL=http://sh-cloud-relay:8080 \
  -e STEP23_APP_URL=http://sh-cloud-relay:8080 \
  "${SERVER_IMG}" >/dev/null

# Wait for mock-services & core servers to report healthy before starting OIDC & Enterprise containers.
echo "==> [5/8] Waiting for services and minting Free Cloud Badge Relay key..."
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

# Start OIDC server now that mock-services:18090 is ready for discovery.
docker run -d --name "sh-oidc-$$" \
  --network "${NET_NAME}" \
  --network-alias sh-oidc \
  -e STEP23_PUBLIC_URL=http://sh-oidc:8080 \
  -e STEP23_APP_URL=http://sh-oidc:8080 \
  -e STEP23_OIDC_NAME="E2E Keycloak" \
  -e STEP23_OIDC_ISSUER=http://mock-services:18090 \
  -e STEP23_OIDC_CLIENT_ID=23step-e2e \
  -e STEP23_OIDC_CLIENT_SECRET=e2e-oidc-secret \
  -e STEP23_OIDC_ALLOWED_DOMAINS=@corp.example \
  "${SERVER_IMG}" >/dev/null

# Bootstrap a Free account on sh-cloud-relay and mint an sr_ relay key pinned to https://23step.internal.corp.
RELAY_ENV_JSON=$(docker run --rm -i --network "${NET_NAME}" "${SANDBOX_IMG}" python3 - <<'PY'
import json, urllib.request

base = "http://sh-cloud-relay:8080"
req = urllib.request.Request(
    f"{base}/auth/local/setup",
    data=json.dumps({"email": "freeuser@acme.example", "password": "free-relay-password", "display_name": "Free User"}).encode(),
    headers={"Content-Type": "application/json", "Accept": "application/json"},
    method="POST",
)
with urllib.request.urlopen(req, timeout=10) as r:
    assert r.status == 201, r.status
    cookies = "; ".join(c.split(";", 1)[0] for c in (r.headers.get_all("Set-Cookie") or []))

req2 = urllib.request.Request(
    f"{base}/app/relay-keys",
    data=json.dumps({"name": "Acme Internal VPC", "base_url": "https://23step.internal.corp"}).encode(),
    headers={"Content-Type": "application/json", "Accept": "application/json", "Cookie": cookies, "Sec-Fetch-Site": "same-origin"},
    method="POST",
)
with urllib.request.urlopen(req2, timeout=10) as r:
    assert r.status == 201, r.status
    minted = json.loads(r.read().decode())

print(json.dumps({"cookie": cookies, "id": minted["id"], "key": minted["key"]}))
PY
)

RELAY_COOKIE=$(python3 -c 'import json,sys; print(json.loads(sys.argv[1])["cookie"])' "${RELAY_ENV_JSON}")
RELAY_KEY_ID=$(python3 -c 'import json,sys; print(json.loads(sys.argv[1])["id"])' "${RELAY_ENV_JSON}")
RELAY_KEY=$(python3 -c 'import json,sys; print(json.loads(sys.argv[1])["key"])' "${RELAY_ENV_JSON}")

# Start Path 3D Enterprise self-hosted server wired to mock BYOK LLM + Free Cloud Badge Relay.
docker run -d --name "sh-enterprise-$$" \
  --network "${NET_NAME}" \
  --network-alias sh-enterprise \
  -e STEP23_EDITION=oss \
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
  "${SERVER_IMG}" >/dev/null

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
