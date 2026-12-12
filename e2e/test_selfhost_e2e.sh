#!/usr/bin/env bash
# Suite 3: Self-Hosted Docker (`23Step/23step` AGPL-3.0 OSS + Enterprise) Full Onboarding E2E.
#
# Builds `23step:e2e` (pure AGPL-3.0) and `23step-ee:e2e` (Enterprise) directly from
# this repository (zero external repo clones or private registry auth needed):
#   3A. 1-Container Embedded SQLite (zero-env-var auto-secrets, clean seed owner handoff,
#       multi-user local auth via invite links / admin creation / password rotation / disable,
#       visibility & scope isolation, OTLP ingest, Live SSE, steering pins, interactive questions,
#       OAuth 2.1 MCP + RFC 8628 Device Login, CLI hooks, CDP screenshot, Remote Launch, Watchtower,
#       run deletion, custom retention + `/api retain` purge, graceful SIGTERM restart persistence)
#   3A-BYOK. Pure AGPL-3.0 OSS BYOK LastLook + direct `/s/{id}/codestamp.svg` (zero license, zero Stripe)
#   3B. Postgres 16 + Forced Row-Level Security (`postgres-init.sql`, `/migrate`, unprivileged
#       `step23_runtime`, negative superuser/BYPASSRLS/unmigrated boot checks, `relforcerowsecurity`
#       audit, multi-user local auth, cross-tenant Org A vs Org B RLS isolation, Postgres LISTEN/NOTIFY
#       Live SSE, OAuth 2.1 MCP, Remote Launch, Watchtower, custom retention + `/api retain` purge)
#   3C. Enterprise SSO (Generic OIDC RS256 + PKCE S256 + allowed domains, Trusted Auth Proxy
#       fail-closed/untrusted/trusted) + Reverse-Proxy TLS (`X-Forwarded-Proto`) + Split-Host mode
#       + fail-closed `STEP23_MEDIA_KEY` / `STEP23_EDITION` boot validation
#   3D. Enterprise Offline Ed25519 License Matrix (unlicensed, tampered, expired, grace-period,
#       feature-scoped `STEP23_LICENSE_KEY_FILE`) + LastLook BYOK + Enterprise Cloud Badge Relay
#   3E. Real `docker compose` smoke E2E against the checked-in `docker-compose.yml` (SQLite) and
#       `docker-compose.yml + docker-compose.postgres.yml` (Postgres 16 + `/migrate` + `23step`)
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
VOL_PG_DATA="step23-e2e-sh-pgdata-$$"
VOL_CLOUD_RELAY="step23-e2e-sh-relay-$$"
COMPOSE_SQLITE_PROJ="step23-e2e-cmpsql-$$"
COMPOSE_PG_PROJ="step23-e2e-cmppg-$$"

CONTAINERS=(
  "sh-sqlite-$$"
  "sh-bootstrap-$$"
  "sh-oss-byok-$$"
  "sh-split-api-$$"
  "sh-postgres-$$"
  "sh-pg-$$"
  "sh-proxy-untrusted-$$"
  "sh-proxy-trusted-$$"
  "sh-ee-unlicensed-$$"
  "sh-ee-tampered-$$"
  "sh-ee-expired-$$"
  "sh-ee-grace-$$"
  "sh-ee-file-sso-$$"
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
  if [[ -f "${WORK_DIR}/compose-override.yml" ]]; then
    docker compose -p "${COMPOSE_SQLITE_PROJ}" -f "${SERVER_DIR}/docker-compose.yml" -f "${WORK_DIR}/compose-override.yml" down -v --remove-orphans >/dev/null 2>&1 || true
    docker compose -p "${COMPOSE_PG_PROJ}" -f "${SERVER_DIR}/docker-compose.yml" -f "${SERVER_DIR}/docker-compose.postgres.yml" -f "${WORK_DIR}/compose-pg-override.yml" down -v --remove-orphans >/dev/null 2>&1 || true
  fi
  for c in "${CONTAINERS[@]}"; do
    docker rm -f "${c}" >/dev/null 2>&1 || true
  done
  docker volume rm -f "${VOL_SQLITE}" "${VOL_PG}" "${VOL_PG_DATA}" "${VOL_CLOUD_RELAY}" >/dev/null 2>&1 || true
  docker network rm "${NET_NAME}" >/dev/null 2>&1 || true
  if [[ -d "${WORK_DIR}" ]]; then
    if ! rm -rf "${WORK_DIR}" 2>/dev/null; then
      docker run --rm -v "${WORK_DIR}:/cleanup" alpine:3.21 sh -c 'rm -rf /cleanup/* /cleanup/.[!.]* /cleanup/..?*' >/dev/null 2>&1 || true
      rm -rf "${WORK_DIR}" 2>/dev/null || true
    fi
  fi
}
trap cleanup EXIT

echo "==> [1/9] Using unified 23step checkout at ${SERVER_DIR}"

if [[ "${SKIP_BUILD}" != "1" ]]; then
  echo "==> [2/9] Building ${SERVER_IMG} (AGPL-3.0 OSS), ${SERVER_EE_IMG} (Enterprise), and ${SANDBOX_IMG} images..."
  docker build --target oss -f "${SERVER_DIR}/Dockerfile" -t "${SERVER_IMG}" "${SERVER_DIR}"
  docker build --target ee -f "${SERVER_DIR}/Dockerfile" -t "${SERVER_EE_IMG}" "${SERVER_DIR}"
  docker build -f "${REPO_ROOT}/e2e/Dockerfile.sandbox" -t "${SANDBOX_IMG}" "${REPO_ROOT}"
else
  echo "==> [2/9] Reusing prebuilt images (${SERVER_IMG}, ${SERVER_EE_IMG}, ${SANDBOX_IMG})"
fi

echo "==> [3/9] Creating isolated Docker network, minting Ed25519 test licenses & verifying fail-closed boots..."
docker network create "${NET_NAME}" >/dev/null

# Mint ephemeral Ed25519 test license keypair + valid/tampered/expired/grace/sso-only tokens.
EE_LIC_JSON=$(docker run --rm -i "${SANDBOX_IMG}" python3 - <<'PY'
import base64, datetime, json, subprocess, tempfile, os

with tempfile.TemporaryDirectory() as td:
    priv = os.path.join(td, "priv.pem")
    pub_der = os.path.join(td, "pub.der")
    subprocess.check_call(["openssl", "genpkey", "-algorithm", "ED25519", "-out", priv], stderr=subprocess.DEVNULL)
    subprocess.check_call(["openssl", "pkey", "-in", priv, "-pubout", "-outform", "DER", "-out", pub_der], stderr=subprocess.DEVNULL)
    raw_pub = open(pub_der, "rb").read()[-32:]
    now = datetime.datetime.now(datetime.timezone.utc)

    def sign(claims):
        payload = base64.urlsafe_b64encode(json.dumps(claims, separators=(",", ":")).encode()).rstrip(b"=").decode()
        msg = os.path.join(td, "msg.bin")
        sig = os.path.join(td, "sig.bin")
        open(msg, "wb").write(("st23lic_v1." + payload).encode())
        subprocess.check_call(["openssl", "pkeyutl", "-sign", "-inkey", priv, "-rawin", "-in", msg, "-out", sig])
        sig_b64 = base64.urlsafe_b64encode(open(sig, "rb").read()).rstrip(b"=").decode()
        return f"st23lic_v1.{payload}.{sig_b64}"

    valid_key = sign({
        "id": "lic_e2e_selfhost",
        "customer": "23step E2E",
        "tier": "enterprise",
        "features": ["sso", "badge_relay"],
        "issued_at": (now - datetime.timedelta(minutes=2)).strftime("%Y-%m-%dT%H:%M:%SZ"),
        "expires_at": (now + datetime.timedelta(days=7)).strftime("%Y-%m-%dT%H:%M:%SZ"),
        "grace_days": 1,
    })
    # Flip a character in the middle of the Ed25519 signature (avoids ignored trailing base64 padding bits).
    parts = valid_key.split(".")
    sig_chars = list(parts[2])
    sig_chars[10] = "A" if sig_chars[10] != "A" else "B"
    tampered_key = f"{parts[0]}.{parts[1]}.{''.join(sig_chars)}"
    expired_key = sign({
        "id": "lic_e2e_expired",
        "customer": "23step E2E Expired",
        "tier": "enterprise",
        "features": ["*"],
        "issued_at": (now - datetime.timedelta(days=30)).strftime("%Y-%m-%dT%H:%M:%SZ"),
        "expires_at": (now - datetime.timedelta(days=10)).strftime("%Y-%m-%dT%H:%M:%SZ"),
        "grace_days": 1,
    })
    grace_key = sign({
        "id": "lic_e2e_grace",
        "customer": "23step E2E Grace",
        "tier": "enterprise",
        "features": ["sso"],
        "issued_at": (now - datetime.timedelta(days=10)).strftime("%Y-%m-%dT%H:%M:%SZ"),
        "expires_at": (now - datetime.timedelta(hours=2)).strftime("%Y-%m-%dT%H:%M:%SZ"),
        "grace_days": 7,
    })
    sso_only_key = sign({
        "id": "lic_e2e_sso_file",
        "customer": "23step E2E SSO File",
        "tier": "enterprise",
        "features": ["sso"],
        "issued_at": (now - datetime.timedelta(minutes=2)).strftime("%Y-%m-%dT%H:%M:%SZ"),
        "expires_at": (now + datetime.timedelta(days=7)).strftime("%Y-%m-%dT%H:%M:%SZ"),
        "grace_days": 1,
    })
    print(json.dumps({
        "pub": raw_pub.hex(),
        "key": valid_key,
        "tampered": tampered_key,
        "expired": expired_key,
        "grace": grace_key,
        "sso_only": sso_only_key,
    }))
PY
)
EE_TEST_PUB=$(python3 -c 'import json,sys; print(json.loads(sys.argv[1])["pub"])' "${EE_LIC_JSON}")
EE_TEST_KEY=$(python3 -c 'import json,sys; print(json.loads(sys.argv[1])["key"])' "${EE_LIC_JSON}")
EE_TAMPERED_KEY=$(python3 -c 'import json,sys; print(json.loads(sys.argv[1])["tampered"])' "${EE_LIC_JSON}")
EE_EXPIRED_KEY=$(python3 -c 'import json,sys; print(json.loads(sys.argv[1])["expired"])' "${EE_LIC_JSON}")
EE_GRACE_KEY=$(python3 -c 'import json,sys; print(json.loads(sys.argv[1])["grace"])' "${EE_LIC_JSON}")
EE_SSO_ONLY_KEY=$(python3 -c 'import json,sys; print(json.loads(sys.argv[1])["sso_only"])' "${EE_LIC_JSON}")

mkdir -p "${WORK_DIR}/secrets"
printf '%s\n' "${EE_SSO_ONLY_KEY}" > "${WORK_DIR}/secrets/license.key"
chmod 0644 "${WORK_DIR}/secrets/license.key"

# Fail-closed boot check 1 (OSS + EE): STEP23_AUTH_PROXY_HEADER without TRUSTED_CIDRS MUST exit non-zero!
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

# Fail-closed boot check 2: short STEP23_MEDIA_KEY (< 32 bytes) with STEP23_AUTO_SECRETS=0 MUST exit non-zero!
if docker run --rm \
  -e STEP23_STORAGE=local \
  -e STEP23_LOCAL_DIR=/data \
  -e STEP23_AUTO_SECRETS=0 \
  -e STEP23_MEDIA_KEY=too-short \
  "${SERVER_IMG}" >"${WORK_DIR}/fail-media.log" 2>&1; then
  echo "ERROR: ${SERVER_IMG} booted with short STEP23_MEDIA_KEY!" >&2
  cat "${WORK_DIR}/fail-media.log" >&2
  exit 1
fi
if ! grep -qi "STEP23_MEDIA_KEY" "${WORK_DIR}/fail-media.log"; then
  echo "ERROR: unexpected short-media-key output:" >&2
  cat "${WORK_DIR}/fail-media.log" >&2
  exit 1
fi

# Fail-closed boot check 3: invalid STEP23_EDITION MUST exit non-zero!
if docker run --rm \
  -e STEP23_STORAGE=local \
  -e STEP23_LOCAL_DIR=/data \
  -e STEP23_MEDIA_KEY=0123456789abcdef0123456789abcdef \
  -e STEP23_EDITION=bogus-edition \
  "${SERVER_IMG}" >"${WORK_DIR}/fail-edition.log" 2>&1; then
  echo "ERROR: ${SERVER_IMG} booted with invalid STEP23_EDITION!" >&2
  cat "${WORK_DIR}/fail-edition.log" >&2
  exit 1
fi
if ! grep -qi "STEP23_EDITION" "${WORK_DIR}/fail-edition.log"; then
  echo "ERROR: unexpected invalid-edition output:" >&2
  cat "${WORK_DIR}/fail-edition.log" >&2
  exit 1
fi
echo "  Verified fail-closed boot checks (Auth Proxy CIDRs, short STEP23_MEDIA_KEY, invalid STEP23_EDITION)."

echo "==> [4/9] Starting Path 3A (SQLite, Bootstrap, OSS BYOK, Split-Host), Path 3B (Postgres 16 + RLS Hygiene), Path 3C/3D (SSO, License Matrix & Cloud Relay)..."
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

# 3A-3: Pure AGPL-3.0 OSS container with BYOK LastLook LLM (zero EE code, zero license key!).
docker run -d --name "sh-oss-byok-$$" \
  --network "${NET_NAME}" \
  --network-alias sh-oss-byok \
  -e STEP23_PUBLIC_URL=http://sh-oss-byok:8080 \
  -e STEP23_APP_URL=http://sh-oss-byok:8080 \
  -e STEP23_LLM_PROVIDER=openai_compatible \
  -e STEP23_LLM_BASE_URL=http://mock-services:18080/v1 \
  -e STEP23_LLM_API_KEY=oss-byok-key \
  -e STEP23_LLM_MODEL=oss-mock-model \
  "${SERVER_IMG}" >/dev/null

# 3C-split: Split-host API-only container (STEP23_SERVE_APP=0, STEP23_SERVE_MCP=0, STEP23_ALLOWED_HOSTS).
docker run -d --name "sh-split-api-$$" \
  --network "${NET_NAME}" \
  --network-alias sh-split-api \
  -e STEP23_SERVE_APP=0 \
  -e STEP23_SERVE_MCP=0 \
  -e STEP23_ALLOWED_HOSTS=23step.internal.corp \
  "${SERVER_IMG}" >/dev/null

# 3B: Postgres 16 + real postgres-init.sql -> negative hygiene checks -> /migrate -> unprivileged step23_runtime server.
docker volume create "${VOL_PG}" >/dev/null
docker volume create "${VOL_PG_DATA}" >/dev/null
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

# Negative Postgres boot check 1: Runtime server MUST refuse superuser `postgres` role!
if docker run --rm --network "${NET_NAME}" \
  -e STEP23_EDITION=oss \
  -e STEP23_STORAGE=local \
  -e STEP23_LOCAL_DIR=/data \
  -e STEP23_AUTO_SECRETS=1 \
  -e DATABASE_URL="postgres://postgres:postgres_change_me@postgres:5432/step23?sslmode=disable" \
  "${SERVER_IMG}" >"${WORK_DIR}/pg-super.log" 2>&1; then
  echo "ERROR: Server booted with Postgres superuser role!" >&2
  cat "${WORK_DIR}/pg-super.log" >&2
  exit 1
fi
grep -Eqi "superuser|bypassrls" "${WORK_DIR}/pg-super.log"

# Negative Postgres boot check 2: Runtime server MUST refuse non-superuser role with BYPASSRLS!
docker exec "sh-postgres-$$" psql -U postgres -d step23 -c \
  "CREATE ROLE step23_bad_bypass LOGIN PASSWORD 'bad_pass' NOSUPERUSER BYPASSRLS; GRANT CONNECT ON DATABASE step23 TO step23_bad_bypass;" >/dev/null
if docker run --rm --network "${NET_NAME}" \
  -e STEP23_EDITION=oss \
  -e STEP23_STORAGE=local \
  -e STEP23_LOCAL_DIR=/data \
  -e STEP23_AUTO_SECRETS=1 \
  -e DATABASE_URL="postgres://step23_bad_bypass:bad_pass@postgres:5432/step23?sslmode=disable" \
  "${SERVER_IMG}" >"${WORK_DIR}/pg-bypass.log" 2>&1; then
  echo "ERROR: Server booted with Postgres BYPASSRLS role!" >&2
  cat "${WORK_DIR}/pg-bypass.log" >&2
  exit 1
fi
grep -Eqi "superuser|bypassrls" "${WORK_DIR}/pg-bypass.log"
docker exec "sh-postgres-$$" psql -U postgres -d step23 -c \
  "REVOKE ALL ON DATABASE step23 FROM step23_bad_bypass; DROP ROLE step23_bad_bypass;" >/dev/null

# Negative Postgres boot check 3: Runtime server MUST refuse unmigrated DB before /migrate!
if docker run --rm --network "${NET_NAME}" \
  -e STEP23_EDITION=oss \
  -e STEP23_STORAGE=local \
  -e STEP23_LOCAL_DIR=/data \
  -e STEP23_AUTO_SECRETS=1 \
  -e DATABASE_URL="postgres://step23_runtime:step23_runtime_change_me@postgres:5432/step23?sslmode=disable" \
  "${SERVER_IMG}" >"${WORK_DIR}/pg-unmigrated.log" 2>&1; then
  echo "ERROR: Server booted against unmigrated Postgres DB before /migrate!" >&2
  cat "${WORK_DIR}/pg-unmigrated.log" >&2
  exit 1
fi
grep -Eqi "schema|migrate" "${WORK_DIR}/pg-unmigrated.log"
echo "  Verified Postgres 16 fail-closed boot checks (superuser, BYPASSRLS, unmigrated schema rejected)."

echo "  Running real /migrate init container against Postgres 16..."
docker run --rm \
  --network "${NET_NAME}" \
  --entrypoint /migrate \
  -e STEP23_MIGRATE_URL="postgres://step23_migrator:step23_migrator_change_me@postgres:5432/step23?sslmode=disable" \
  -e STEP23_DB_RUNTIME_ROLE=step23_runtime \
  "${SERVER_IMG}"

# Audit forced Row-Level Security directly in Postgres pg_class catalog!
RLS_AUDIT=$(docker exec "sh-postgres-$$" psql -U postgres -d step23 -tAc \
  "SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='public' AND c.relname IN ('runs','members','local_users','relay_instances','relay_badges','user_host_harnesses','user_host_daemons','session_launch_requests','org_invites','user_questions') AND c.relrowsecurity AND c.relforcerowsecurity;")
if [[ "${RLS_AUDIT}" != "10" ]]; then
  echo "ERROR: Expected all 10 tenant tables (core, V58, Launch, invites, questions) to have FORCE ROW LEVEL SECURITY enabled, got ${RLS_AUDIT}" >&2
  exit 1
fi
echo "  Verified Postgres 16 FORCE ROW LEVEL SECURITY enabled on core, V58, Launch, invites & questions tables (10/10)."

docker run -d --name "sh-pg-$$" \
  --network "${NET_NAME}" \
  --network-alias sh-pg \
  -v "${VOL_PG_DATA}:/data" \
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

# 3D-license matrix: Real 23step-ee containers exercising unlicensed, tampered, expired, grace, and key-file modes!
docker run -d --name "sh-ee-unlicensed-$$" \
  --network "${NET_NAME}" \
  --network-alias sh-ee-unlicensed \
  -e STEP23_EDITION=enterprise \
  -e STEP23_LICENSE_PUBKEY="${EE_TEST_PUB}" \
  -e STEP23_AUTH_PROXY_HEADER=X-Auth-Request-Email \
  -e STEP23_AUTH_PROXY_TRUSTED_CIDRS=10.0.0.0/8,172.16.0.0/12,192.168.0.0/16,127.0.0.1/32 \
  "${SERVER_EE_IMG}" >/dev/null

docker run -d --name "sh-ee-tampered-$$" \
  --network "${NET_NAME}" \
  --network-alias sh-ee-tampered \
  -e STEP23_EDITION=enterprise \
  -e STEP23_LICENSE_PUBKEY="${EE_TEST_PUB}" \
  -e STEP23_LICENSE_KEY="${EE_TAMPERED_KEY}" \
  -e STEP23_AUTH_PROXY_HEADER=X-Auth-Request-Email \
  -e STEP23_AUTH_PROXY_TRUSTED_CIDRS=10.0.0.0/8,172.16.0.0/12,192.168.0.0/16,127.0.0.1/32 \
  "${SERVER_EE_IMG}" >/dev/null

docker run -d --name "sh-ee-expired-$$" \
  --network "${NET_NAME}" \
  --network-alias sh-ee-expired \
  -e STEP23_EDITION=enterprise \
  -e STEP23_LICENSE_PUBKEY="${EE_TEST_PUB}" \
  -e STEP23_LICENSE_KEY="${EE_EXPIRED_KEY}" \
  -e STEP23_AUTH_PROXY_HEADER=X-Auth-Request-Email \
  -e STEP23_AUTH_PROXY_TRUSTED_CIDRS=10.0.0.0/8,172.16.0.0/12,192.168.0.0/16,127.0.0.1/32 \
  "${SERVER_EE_IMG}" >/dev/null

docker run -d --name "sh-ee-grace-$$" \
  --network "${NET_NAME}" \
  --network-alias sh-ee-grace \
  -e STEP23_EDITION=enterprise \
  -e STEP23_LICENSE_PUBKEY="${EE_TEST_PUB}" \
  -e STEP23_LICENSE_KEY="${EE_GRACE_KEY}" \
  -e STEP23_AUTH_PROXY_HEADER=X-Auth-Request-Email \
  -e STEP23_AUTH_PROXY_TRUSTED_CIDRS=10.0.0.0/8,172.16.0.0/12,192.168.0.0/16,127.0.0.1/32 \
  "${SERVER_EE_IMG}" >/dev/null

docker run -d --name "sh-ee-file-sso-$$" \
  --network "${NET_NAME}" \
  --network-alias sh-ee-file-sso \
  -v "${WORK_DIR}/secrets/license.key:/run/secrets/23step_license:ro" \
  -e STEP23_EDITION=enterprise \
  -e STEP23_LICENSE_PUBKEY="${EE_TEST_PUB}" \
  -e STEP23_LICENSE_KEY_FILE=/run/secrets/23step_license \
  -e STEP23_AUTH_PROXY_HEADER=X-Auth-Request-Email \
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
echo "==> [5/9] Waiting for services and verifying OSS & Enterprise Cloud Badge Relay gating..."
docker run --rm -i --network "${NET_NAME}" "${SANDBOX_IMG}" python3 - <<'PY'
import time, urllib.request
targets = [
    "http://mock-services:18080/health",
    "http://mock-services:18090/health",
    "http://sh-sqlite:8080/health",
    "http://sh-bootstrap:8080/health",
    "http://sh-oss-byok:8080/health",
    "http://sh-split-api:8080/health",
    "http://sh-pg:8080/health",
    "http://sh-proxy-untrusted:8080/health",
    "http://sh-proxy-trusted:8080/health",
    "http://sh-ee-unlicensed:8080/health",
    "http://sh-ee-tampered:8080/health",
    "http://sh-ee-expired:8080/health",
    "http://sh-ee-grace:8080/health",
    "http://sh-ee-file-sso:8080/health",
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

# Verify grace-period license emitted warning log on startup!
if ! docker logs "sh-ee-grace-$$" 2>&1 | grep -qi "grace"; then
  echo "ERROR: Expected grace-period warning in sh-ee-grace logs" >&2
  docker logs "sh-ee-grace-$$" >&2
  exit 1
fi
echo "  Verified grace-period license logs warning on boot."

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

echo "==> [6/9] Executing Self-Hosted Onboarding E2E suite (Paths 3A, 3A-BYOK, 3B, 3C, 3D)..."
mkdir -p "${WORK_DIR}/state"
chmod 0777 "${WORK_DIR}/state"

docker run --rm \
  --network "${NET_NAME}" \
  -v "${REPO_ROOT}/e2e:/opt/e2e:ro" \
  -v "${WORK_DIR}/state:/state" \
  -e SH_SQLITE_URL=http://sh-sqlite:8080 \
  -e SH_BOOTSTRAP_URL=http://sh-bootstrap:8080 \
  -e SH_OSS_BYOK_URL=http://sh-oss-byok:8080 \
  -e SH_SPLIT_API_URL=http://sh-split-api:8080 \
  -e SH_PG_URL=http://sh-pg:8080 \
  -e SH_OIDC_URL=http://sh-oidc:8080 \
  -e SH_PROXY_UNTRUSTED_URL=http://sh-proxy-untrusted:8080 \
  -e SH_PROXY_TRUSTED_URL=http://sh-proxy-trusted:8080 \
  -e SH_EE_UNLICENSED_URL=http://sh-ee-unlicensed:8080 \
  -e SH_EE_TAMPERED_URL=http://sh-ee-tampered:8080 \
  -e SH_EE_EXPIRED_URL=http://sh-ee-expired:8080 \
  -e SH_EE_GRACE_URL=http://sh-ee-grace:8080 \
  -e SH_EE_FILE_SSO_URL=http://sh-ee-file-sso:8080 \
  -e SH_CLOUD_RELAY_URL=http://sh-cloud-relay:8080 \
  -e SH_ENTERPRISE_URL=http://sh-enterprise:8080 \
  -e SH_MOCK_LLM_URL=http://mock-services:18080 \
  -e SH_RELAY_COOKIE="${RELAY_COOKIE}" \
  -e SH_RELAY_KEY_ID="${RELAY_KEY_ID}" \
  -e SH_RELAY_KEY="${RELAY_KEY}" \
  -e SH_PERSIST_OUT=/state/persist.json \
  "${SANDBOX_IMG}" \
  python3 /opt/e2e/test_selfhost_e2e.py

echo "==> [7/9] Verifying graceful SIGTERM shutdown, /api retain purge (SQLite + Postgres 16), and restart persistence..."
# Graceful SIGTERM stop on sh-sqlite-$$ (must exit cleanly with code 0!).
docker stop -t 10 "sh-sqlite-$$" >/dev/null
SQLITE_EXIT=$(docker inspect -f '{{.State.ExitCode}}' "sh-sqlite-$$")
if [[ "${SQLITE_EXIT}" != "0" ]]; then
  echo "ERROR: Expected graceful SIGTERM exit code 0 on sh-sqlite, got ${SQLITE_EXIT}" >&2
  exit 1
fi
echo "  Verified distroless container handles SIGTERM cleanly (exit 0)."

# Backdate expired SQLite retention test run by 30 days (org retention was configured to 7 days) and run /api retain!
SQLITE_EXP_RUN=$(python3 -c 'import json,sys; print(json.loads(open(sys.argv[1]).read())["sqlite_expired_run_id"])' "${WORK_DIR}/state/persist.json")
PG_EXP_RUN=$(python3 -c 'import json,sys; print(json.loads(open(sys.argv[1]).read())["pg_expired_run_id"])' "${WORK_DIR}/state/persist.json")

docker run --rm -i --user 0:0 -v "${VOL_SQLITE}:/data" -e EXP_RUN="${SQLITE_EXP_RUN}" "${SANDBOX_IMG}" python3 - <<'PY'
import glob, os, sqlite3, time
db_path = "/data/meta.db"
st = os.stat(db_path)
old_ns = int((time.time() - 30 * 86400) * 1e9)
conn = sqlite3.connect(db_path, timeout=15)
conn.execute("PRAGMA busy_timeout=5000")
cur = conn.execute("UPDATE runs SET created_unix = ? WHERE id = ?", (old_ns, os.environ["EXP_RUN"]))
assert cur.rowcount == 1, f"Expected 1 SQLite run backdated, got {cur.rowcount}"
conn.commit()
conn.close()
for p in glob.glob("/data/meta.db*"):
    os.chown(p, st.st_uid, st.st_gid)
PY

docker run --rm \
  -v "${VOL_SQLITE}:/data" \
  -e STEP23_EDITION=oss \
  -e STEP23_STORAGE=local \
  -e STEP23_LOCAL_DIR=/data \
  -e STEP23_MODE=retain \
  "${SERVER_IMG}" retain

# Start sh-sqlite back up on the same /data volume.
docker start "sh-sqlite-$$" >/dev/null

# Backdate expired Postgres retention test run by 30 days and run /api retain against Postgres 16 Forced RLS!
OLD_PG_NS=$(python3 -c 'import time; print(int((time.time() - 30 * 86400) * 1e9))')
PG_UPD=$(docker exec "sh-postgres-$$" psql -U postgres -d step23 -qtAc \
  "UPDATE runs SET created_unix = ${OLD_PG_NS} WHERE id = '${PG_EXP_RUN}' RETURNING id;" | head -n 1 | tr -d '[:space:]')
if [[ "${PG_UPD}" != "${PG_EXP_RUN}" ]]; then
  echo "ERROR: Expected Postgres run ${PG_EXP_RUN} to be backdated, got '${PG_UPD}'" >&2
  exit 1
fi

docker run --rm \
  --network "${NET_NAME}" \
  -v "${VOL_PG_DATA}:/data" \
  -e STEP23_EDITION=oss \
  -e STEP23_STORAGE=local \
  -e STEP23_LOCAL_DIR=/data \
  -e STEP23_AUTO_SECRETS=1 \
  -e STEP23_MODE=retain \
  -e DATABASE_URL="postgres://step23_runtime:step23_runtime_change_me@postgres:5432/step23?sslmode=disable" \
  "${SERVER_IMG}" retain

docker run --rm -i \
  --network "${NET_NAME}" \
  -v "${WORK_DIR}/state:/state:ro" \
  "${SANDBOX_IMG}" python3 - <<'PY'
import json, time, urllib.error, urllib.request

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
    raise SystemExit("sh-sqlite did not recover after graceful SIGTERM restart")

# Session cookie minted BEFORE restart must still validate (proves /data/.secrets.json persisted)!
req = urllib.request.Request(f"{base}/auth/me", headers={"Cookie": saved["cookie"]})
with urllib.request.urlopen(req, timeout=5.0) as r:
    body = r.read().decode()
    assert r.status == 200 and saved["email"] in body, f"Session failed after restart: {r.status} {body}"

def mcp_summary(url, key, run_id):
    rq = urllib.request.Request(
        f"{url}/mcp",
        data=json.dumps({
            "jsonrpc": "2.0",
            "id": 1,
            "method": "tools/call",
            "params": {"name": "get_run_summary", "arguments": {"run_id": run_id}},
        }).encode(),
        headers={"Content-Type": "application/json", "Authorization": f"Bearer {key}"},
        method="POST",
    )
    with urllib.request.urlopen(rq, timeout=5.0) as resp:
        return json.loads(resp.read().decode())["result"]

# Recorded run & fresh retention run survive restart + /api retain; expired run & frame are purged!
assert mcp_summary(base, saved["api_key"], saved["run_id"]).get("isError") is not True
assert mcp_summary(base, saved["api_key"], saved["sqlite_fresh_run_id"]).get("isError") is not True
assert mcp_summary(base, saved["api_key"], saved["sqlite_expired_run_id"]).get("isError") is True, "Expired SQLite run was NOT purged by /api retain!"

try:
    urllib.request.urlopen(
        urllib.request.Request(f"{base}/runs/{saved['sqlite_expired_run_id']}/frames/1", headers={"Authorization": f"Bearer {saved['api_key']}"}),
        timeout=5.0,
    )
    raise SystemExit("Expected 404 for purged SQLite run frame")
except urllib.error.HTTPError as e:
    assert e.code == 404, f"Expected 404 for purged SQLite frame, got {e.code}"

# Postgres 16 Forced RLS retention purge check: expired run + frame purged, fresh run intact!
pg_base = "http://sh-pg:8080"
assert mcp_summary(pg_base, saved["pg_api_key"], saved["pg_fresh_run_id"]).get("isError") is not True
assert mcp_summary(pg_base, saved["pg_api_key"], saved["pg_expired_run_id"]).get("isError") is True, "Expired Postgres run was NOT purged by /api retain!"
try:
    urllib.request.urlopen(
        urllib.request.Request(f"{pg_base}/runs/{saved['pg_expired_run_id']}/frames/1", headers={"Authorization": f"Bearer {saved['pg_api_key']}"}),
        timeout=5.0,
    )
    raise SystemExit("Expected 404 for purged Postgres run frame")
except urllib.error.HTTPError as e:
    assert e.code == 404, f"Expected 404 for purged Postgres frame, got {e.code}"

print("  PASS: Graceful SIGTERM restart, /data/.secrets.json persistence, and /api retain purge (SQLite + Postgres 16) verified.")
PY

echo "==> [8/9] Path 3E: Verifying real checked-in docker-compose.yml (SQLite) & docker-compose.postgres.yml (Postgres 16 RLS)..."
CMP_PORT_SQLITE=$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1]); s.close()')
CMP_PORT_PG=$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1]); s.close()')

cat >"${WORK_DIR}/compose-override.yml" <<EOF
services:
  23step:
    image: ${SERVER_IMG}
    ports: !override
      - "127.0.0.1:${CMP_PORT_SQLITE}:8080"
EOF

cat >"${WORK_DIR}/compose-pg-override.yml" <<EOF
services:
  migrate:
    image: ${SERVER_IMG}
  23step:
    image: ${SERVER_IMG}
    ports: !override
      - "127.0.0.1:${CMP_PORT_PG}:8080"
EOF

# 3E-1: Real docker-compose.yml (SQLite)
docker compose -p "${COMPOSE_SQLITE_PROJ}" \
  -f "${SERVER_DIR}/docker-compose.yml" \
  -f "${WORK_DIR}/compose-override.yml" \
  up -d --no-build >/dev/null

python3 - "${CMP_PORT_SQLITE}" <<'PY'
import json, sys, time, urllib.request
base = f"http://127.0.0.1:{sys.argv[1]}"
deadline = time.time() + 30.0
while time.time() < deadline:
    try:
        with urllib.request.urlopen(f"{base}/health", timeout=2.0) as r:
            if r.status == 200:
                break
    except Exception:
        time.sleep(0.25)
else:
    raise SystemExit("Compose SQLite stack did not become healthy")
req = urllib.request.Request(
    f"{base}/auth/local/setup",
    data=json.dumps({"email": "compose@acme.internal", "password": "compose-secret-pass", "display_name": "Compose Admin"}).encode(),
    headers={"Content-Type": "application/json", "Accept": "application/json"},
    method="POST",
)
with urllib.request.urlopen(req, timeout=10.0) as r:
    assert r.status == 201, r.status
print("  Verified real docker-compose.yml (SQLite) boot & admin setup.")
PY

docker compose -p "${COMPOSE_SQLITE_PROJ}" \
  -f "${SERVER_DIR}/docker-compose.yml" \
  -f "${WORK_DIR}/compose-override.yml" \
  down -v --remove-orphans >/dev/null

# 3E-2: Real docker-compose.yml + docker-compose.postgres.yml (Postgres 16 + /migrate + 23step)
docker compose -p "${COMPOSE_PG_PROJ}" \
  -f "${SERVER_DIR}/docker-compose.yml" \
  -f "${SERVER_DIR}/docker-compose.postgres.yml" \
  -f "${WORK_DIR}/compose-pg-override.yml" \
  up -d --no-build >/dev/null

python3 - "${CMP_PORT_PG}" <<'PY'
import json, sys, time, urllib.request
base = f"http://127.0.0.1:{sys.argv[1]}"
deadline = time.time() + 60.0
while time.time() < deadline:
    try:
        with urllib.request.urlopen(f"{base}/health", timeout=2.0) as r:
            if r.status == 200:
                break
    except Exception:
        time.sleep(0.4)
else:
    raise SystemExit("Compose Postgres stack did not become healthy")
req = urllib.request.Request(
    f"{base}/auth/local/setup",
    data=json.dumps({"email": "composepg@acme.internal", "password": "compose-pg-secret-pass", "display_name": "Compose PG Admin"}).encode(),
    headers={"Content-Type": "application/json", "Accept": "application/json"},
    method="POST",
)
with urllib.request.urlopen(req, timeout=10.0) as r:
    assert r.status == 201, r.status
print("  Verified real docker-compose.yml + docker-compose.postgres.yml (Postgres 16 RLS + /migrate) boot & admin setup.")
PY

docker compose -p "${COMPOSE_PG_PROJ}" \
  -f "${SERVER_DIR}/docker-compose.yml" \
  -f "${SERVER_DIR}/docker-compose.postgres.yml" \
  -f "${WORK_DIR}/compose-pg-override.yml" \
  down -v --remove-orphans >/dev/null

echo "==> [9/9] ALL SELF-HOSTED DOCKER ONBOARDING E2E CHECKS (3A, 3A-BYOK, 3B, 3C, 3D, 3E) PASSED!"
FAILED=0
