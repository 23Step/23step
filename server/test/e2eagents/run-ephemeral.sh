#!/usr/bin/env bash
# Runs one E2E target (`preflight`, `claude`, `codex`, `cursor`, `antigravity`,
# `antigravity-app`, `live-widget`, or `all`) inside a completely fresh ephemeral
# container (`step23-agent-e2e:latest` for CLI targets, `step23-agent-e2e-gui:latest`
# for `antigravity-app`, and `step23-live-widget-e2e:latest` for the Electron live
# widget GUI suite).
#
# Uses `docker create` + `docker cp` + `docker start -a` (rather than host bind-mounts)
# so it works identically both on the Mac host and inside the Dockerized
# `step23-gh-runner-e2e` container via `/var/run/docker.sock`, with zero filesystem
# or state sharing across agent runs.
set -euo pipefail

HERE=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
REPO_ROOT=$(CDPATH= cd -- "${HERE}/../../.." && pwd)
AGENT="${1:-${STEP23_E2E_AGENT:-preflight}}"
SUITE="${2:-${STEP23_E2E_SUITE:-all}}"

IS_GUI_TARGET=0
IS_LIVE_WIDGET_TARGET=0
if [[ "${AGENT}" == "live-widget" ]]; then
  IS_LIVE_WIDGET_TARGET=1
  IMAGE="${STEP23_E2E_LIVE_WIDGET_IMAGE:-step23-live-widget-e2e:latest}"
elif [[ "${AGENT}" == "antigravity-app" || "${STEP23_E2E_GUI:-0}" == "1" ]]; then
  IS_GUI_TARGET=1
  IMAGE="${STEP23_E2E_GUI_IMAGE:-step23-agent-e2e-gui:latest}"
else
  IMAGE="${STEP23_E2E_IMAGE:-step23-agent-e2e:latest}"
fi

is_truthy() {
  case "$(printf '%s' "${1:-}" | tr '[:upper:]' '[:lower:]')" in
    ""|0|false|no|off) return 1 ;;
    *) return 0 ;;
  esac
}

VNC_HOLD_ENABLED=0
if is_truthy "${STEP23_E2E_VNC_HOLD:-}"; then
  VNC_HOLD_ENABLED=1
fi
VNC_ENABLED="${VNC_HOLD_ENABLED}"
if is_truthy "${STEP23_E2E_VNC:-}"; then
  VNC_ENABLED=1
fi
VNC_PORT="${STEP23_E2E_VNC_PORT:-5900}"
VNC_PASSWORD="${STEP23_E2E_VNC_PASSWORD-23step}"
VNC_OPEN=0
if is_truthy "${STEP23_E2E_VNC_OPEN:-}"; then
  VNC_OPEN=1
fi
if [[ "${VNC_ENABLED}" == "1" && "${IS_GUI_TARGET}" != "1" && "${IS_LIVE_WIDGET_TARGET}" != "1" ]]; then
  echo "Warning: STEP23_E2E_VNC / STEP23_E2E_VNC_HOLD only applies to GUI targets (live-widget, antigravity-app); ignoring for agent=${AGENT}." >&2
  VNC_ENABLED=0
  VNC_HOLD_ENABLED=0
  VNC_OPEN=0
fi

if ! docker image inspect "${IMAGE}" >/dev/null 2>&1; then
  echo "Building ${IMAGE}..."
  if [[ "${IS_LIVE_WIDGET_TARGET}" == "1" ]]; then
    "${HERE}/docker/build-images.sh" live-widget
  elif [[ "${IS_GUI_TARGET}" == "1" ]]; then
    "${HERE}/docker/build-images.sh" gui
  else
    "${HERE}/docker/build-images.sh" e2e
  fi
fi

# Ensure web/dist is built before copying into the ephemeral container so /getting-started/*.md
# and /install/hooks.sh reflect the current checkout without rebuilding Astro in every leg.
if [[ "${IS_LIVE_WIDGET_TARGET}" != "1" && -d "${REPO_ROOT}/../web" && ! -f "${REPO_ROOT}/../web/dist/install/hooks.sh" ]]; then
  (cd "${REPO_ROOT}/../web" && npm ci --prefer-offline && npm run build)
fi

ENV_FILE=$(mktemp)
chmod 600 "${ENV_FILE}"
ADC_STAGE_DIR=""
PROVISION_STAGE_FILE=""
AUTO_PROV_TMP=""
VNC_OPEN_PID=""
CID=""

cleanup() {
  if [[ -n "${VNC_OPEN_PID}" ]]; then
    kill "${VNC_OPEN_PID}" >/dev/null 2>&1 || true
  fi
  rm -f "${ENV_FILE}"
  if [[ -n "${ADC_STAGE_DIR}" ]]; then
    rm -rf "${ADC_STAGE_DIR}"
  fi
  if [[ -n "${PROVISION_STAGE_FILE}" ]]; then
    rm -f "${PROVISION_STAGE_FILE}"
  fi
  if [[ -n "${AUTO_PROV_TMP}" ]]; then
    rm -f "${AUTO_PROV_TMP}"
  fi
  if [[ -n "${CID}" ]]; then
    docker rm -f "${CID}" >/dev/null 2>&1 || true
  fi
}
trap cleanup EXIT

AUTO_PROVISION=1
if [[ -n "${GITHUB_ACTIONS:-}" || "${STEP23_E2E_AUTO_PROVISION:-1}" == "0" ]]; then
  AUTO_PROVISION=0
fi

# Preflight GCP Application Default Credentials before auto-provisioning or starting a GUI container
# so expired local ADC fails fast (<2s) instead of burning minutes timing out on the sign-in screen.
if [[ "${IS_GUI_TARGET}" == "1" && "${STEP23_E2E_SKIP_ADC_CHECK:-0}" != "1" ]]; then
  PRE_ADC="${GOOGLE_APPLICATION_CREDENTIALS:-}"
  if [[ -z "${PRE_ADC}" || ! -f "${PRE_ADC}" ]]; then
    if [[ -f "${HOME}/.config/gcloud/application_default_credentials.json" ]]; then
      PRE_ADC="${HOME}/.config/gcloud/application_default_credentials.json"
    fi
  fi
  if [[ -n "${PRE_ADC}" && -f "${PRE_ADC}" ]]; then
    python3 - "${PRE_ADC}" <<'PYEOF' || {
import json, sys, urllib.error, urllib.parse, urllib.request
doc = json.load(open(sys.argv[1], "r", encoding="utf-8"))
if doc.get("type") != "authorized_user":
    sys.exit(0)
body = urllib.parse.urlencode({
    "client_id": doc.get("client_id", ""),
    "client_secret": doc.get("client_secret", ""),
    "refresh_token": doc.get("refresh_token", ""),
    "grant_type": "refresh_token",
}).encode()
try:
    with urllib.request.urlopen("https://oauth2.googleapis.com/token", data=body, timeout=15) as r:
        tok = json.loads(r.read().decode("utf-8"))
        if not tok.get("access_token"):
            sys.stderr.write("ADC token response missing access_token\n")
            sys.exit(1)
except urllib.error.HTTPError as e:
    msg = e.read().decode("utf-8", "replace")
    sys.stderr.write(f"GCP ADC refresh failed (HTTP {e.code}): {msg}\n")
    sys.exit(1)
except Exception as e:
    sys.stderr.write(f"GCP ADC check failed: {e}\n")
    sys.exit(1)
PYEOF
      echo "ERROR: Local GCP Application Default Credentials (${PRE_ADC}) cannot refresh an access token." >&2
      echo "Run: gcloud auth application-default login --project ${STEP23_DEV_PROJECT_ID:-}" >&2
      exit 1
    }
  fi
fi

CONTAINER_PROVISION_PATH=""
if [[ "${IS_LIVE_WIDGET_TARGET}" == "1" ]]; then
  if [[ -z "${STEP23_E2E_PROVISION_FILE:-}" || ! -f "${STEP23_E2E_PROVISION_FILE}" ]]; then
    if [[ "${AUTO_PROVISION}" == "1" ]]; then
      if [[ -n "${STEP23_E2E_PROVISION_FILE:-}" ]]; then
        AUTO_PROV_TARGET="${STEP23_E2E_PROVISION_FILE}"
        mkdir -p "$(dirname "${AUTO_PROV_TARGET}")"
      else
        AUTO_PROV_TMP=$(mktemp)
        chmod 600 "${AUTO_PROV_TMP}"
        AUTO_PROV_TARGET="${AUTO_PROV_TMP}"
      fi
      echo "=== Auto-provisioning \"23step E2E Live Widget\" on dev.23step.com... ==="
      "${STEP23_PROVISION_SCRIPT:-${REPO_ROOT}/../web-app/deploy/provision-dev-e2e.sh}" \
        --mint-keys \
        --owner-email e2e-live-widget-owner@23step.com \
        --org-name "23step E2E Live Widget" \
        --topology live-widget \
        --out-file "${AUTO_PROV_TARGET}"
      STEP23_E2E_PROVISION_FILE="${AUTO_PROV_TARGET}"
    fi
  fi
fi

if [[ -n "${STEP23_E2E_PROVISION_FILE:-}" && -f "${STEP23_E2E_PROVISION_FILE}" ]]; then
  PROVISION_STAGE_FILE=$(mktemp)
  install -m 600 "${STEP23_E2E_PROVISION_FILE}" "${PROVISION_STAGE_FILE}"
  CONTAINER_PROVISION_PATH="/tmp/e2e-provision.json"
  if [[ "${IS_LIVE_WIDGET_TARGET}" != "1" ]]; then
    # Hydrate standard single-org env vars from the caller-provided provision file so we do not double-provision.
    eval "$(python3 - "${STEP23_E2E_PROVISION_FILE}" <<'PYEOF'
import json, os, shlex, sys
doc = json.load(open(sys.argv[1], "r", encoding="utf-8"))
mapping = {
    "STEP23_DEV_E2E_ORG_ID": doc.get("org_id", ""),
    "STEP23_DEV_E2E_WRITE_KEY": doc.get("write_key", ""),
    "STEP23_DEV_E2E_READ_KEY": doc.get("read_key", ""),
    "STEP23_DEV_E2E_RW_KEY": doc.get("rw_key") or doc.get("rw_ui_key", ""),
    "STEP23_DEV_E2E_SESSION_COOKIE": doc.get("session_cookie", ""),
}
for k, v in mapping.items():
    if isinstance(v, str) and v and not os.environ.get(k):
        print(f"{k}={shlex.quote(v)}")
PYEOF
    )"
  fi
fi

# Auto-load local Ed25519 manifest public key when available so installer E2E runs full cryptographic verification.
if [[ -z "${STEP23_MANIFEST_PUBKEY:-}" ]]; then
  LOCAL_PUB="${STEP23_RELEASE_SIGN_DIR:-${HOME}/.config/23step/release-signing}/manifest-ed25519.pub"
  if [[ -f "${LOCAL_PUB}" ]]; then
    STEP23_MANIFEST_PUBKEY=$(tr -d '[:space:]' < "${LOCAL_PUB}")
    export STEP23_MANIFEST_PUBKEY
  fi
fi

if [[ "${IS_LIVE_WIDGET_TARGET}" != "1" && "${AUTO_PROVISION}" == "1" ]]; then
  if [[ -z "${STEP23_DEV_E2E_WRITE_KEY:-}" || -z "${STEP23_DEV_E2E_READ_KEY:-}" || -z "${STEP23_DEV_E2E_RW_KEY:-}" ]]; then
    AUTO_PROV_TMP=$(mktemp)
    chmod 600 "${AUTO_PROV_TMP}"
    if [[ "${IS_GUI_TARGET}" == "1" ]]; then
      echo "=== Auto-provisioning \"23step E2E GUI\" on dev.23step.com... ==="
      "${STEP23_PROVISION_SCRIPT:-${REPO_ROOT}/../web-app/deploy/provision-dev-e2e.sh}" \
        --mint-keys \
        --owner-email e2e-gui-bot@23step.com \
        --org-name "23step E2E GUI" \
        --out-file "${AUTO_PROV_TMP}"
    else
      echo "=== Auto-provisioning \"23step E2E\" on dev.23step.com... ==="
      "${STEP23_PROVISION_SCRIPT:-${REPO_ROOT}/../web-app/deploy/provision-dev-e2e.sh}" \
        --mint-keys \
        --out-file "${AUTO_PROV_TMP}"
    fi
    eval "$(python3 - "${AUTO_PROV_TMP}" <<'PYEOF'
import json, shlex, sys
doc = json.load(open(sys.argv[1], "r", encoding="utf-8"))
mapping = {
    "STEP23_DEV_E2E_ORG_ID": doc.get("org_id", ""),
    "STEP23_DEV_E2E_WRITE_KEY": doc.get("write_key", ""),
    "STEP23_DEV_E2E_READ_KEY": doc.get("read_key", ""),
    "STEP23_DEV_E2E_RW_KEY": doc.get("rw_key") or doc.get("rw_ui_key", ""),
    "STEP23_DEV_E2E_SESSION_COOKIE": doc.get("session_cookie", ""),
}
for k, v in mapping.items():
    if isinstance(v, str) and v:
        print(f"{k}={shlex.quote(v)}")
PYEOF
    )"
    rm -f "${AUTO_PROV_TMP}"
    AUTO_PROV_TMP=""
  fi
fi

# For native GUI targets that authenticate via GCP Application Default Credentials
# (e.g. Antigravity App), stage a sanitized container-local copy of ADC (plus any
# referenced WIF external_account token file) so `docker cp` works from both macOS
# host and Docker-in-Docker self-hosted runners.
CONTAINER_ADC_PATH=""
if [[ "${IS_GUI_TARGET}" == "1" ]]; then
  SRC_ADC="${GOOGLE_APPLICATION_CREDENTIALS:-}"
  if [[ -z "${SRC_ADC}" || ! -f "${SRC_ADC}" ]]; then
    if [[ -f "${HOME}/.config/gcloud/application_default_credentials.json" ]]; then
      SRC_ADC="${HOME}/.config/gcloud/application_default_credentials.json"
    fi
  fi
  if [[ -n "${SRC_ADC}" && -f "${SRC_ADC}" ]]; then
    ADC_STAGE_DIR=$(mktemp -d)
    chmod 700 "${ADC_STAGE_DIR}"
    python3 - "${SRC_ADC}" "${ADC_STAGE_DIR}" "${STEP23_DEV_PROJECT_ID:-}" "${STEP23_AGY_GCP_LOCATION:-global}" <<'PYEOF'
import json, os, shutil, sys
src_adc, stage_dir, default_proj, default_loc = sys.argv[1:5]
with open(src_adc, "r", encoding="utf-8") as f:
    doc = json.load(f)
if not doc.get("quota_project_id") and default_proj:
    doc["quota_project_id"] = default_proj
if not doc.get("location") and default_loc:
    doc["location"] = default_loc
# Support WIF external_account credentials referencing a local OIDC token file.
cred_src = doc.get("credential_source")
if isinstance(cred_src, dict):
    tok_file = cred_src.get("file")
    if isinstance(tok_file, str) and tok_file and os.path.isfile(tok_file):
        dst_tok = os.path.join(stage_dir, "wif-token")
        shutil.copy2(tok_file, dst_tok)
        os.chmod(dst_tok, 0o600)
        cred_src["file"] = "/tmp/e2e-adc/wif-token"
dst_adc = os.path.join(stage_dir, "adc.json")
with open(dst_adc, "w", encoding="utf-8") as f:
    json.dump(doc, f)
os.chmod(dst_adc, 0o600)
PYEOF
    CONTAINER_ADC_PATH="/tmp/e2e-adc/adc.json"
  fi
fi

CONTAINER_NAME="step23-e2e-${AGENT}-$$"

{
  echo "STEP23_E2E_API=${STEP23_E2E_API:-https://dev.23step.com}"
  echo "STEP23_E2E_AGENT=${AGENT}"
  echo "STEP23_E2E_SUITE=${SUITE}"
  echo "STEP23_E2E_REQUIRE_LLM=${STEP23_E2E_REQUIRE_LLM:-0}"
  echo "STEP23_E2E_DELETE_AFTER=${STEP23_E2E_DELETE_AFTER:-0}"
  echo "STEP23_E2E_CONTAINER_NAME=${CONTAINER_NAME}"
  if [[ "${VNC_ENABLED}" == "1" ]]; then
    echo "STEP23_E2E_VNC=${STEP23_E2E_VNC:-1}"
    echo "STEP23_E2E_VNC_PORT=${VNC_PORT}"
    echo "STEP23_E2E_VNC_PASSWORD=${VNC_PASSWORD}"
  fi
  if [[ "${VNC_HOLD_ENABLED}" == "1" ]]; then
    echo "STEP23_E2E_VNC_HOLD=${STEP23_E2E_VNC_HOLD}"
    echo "STEP23_E2E_GO_TEST_TIMEOUT=0"
  fi
  if [[ -n "${CONTAINER_ADC_PATH}" ]]; then
    echo "AGY_ADC_AUTH=true"
    echo "GOOGLE_APPLICATION_CREDENTIALS=${CONTAINER_ADC_PATH}"
    echo "GOOGLE_CLOUD_QUOTA_PROJECT=${GOOGLE_CLOUD_QUOTA_PROJECT:-${STEP23_DEV_PROJECT_ID:-}}"
    echo "GOOGLE_CLOUD_LOCATION=${GOOGLE_CLOUD_LOCATION:-${STEP23_AGY_GCP_LOCATION:-global}}"
  fi
  if [[ -n "${CONTAINER_PROVISION_PATH}" ]]; then
    echo "STEP23_E2E_PROVISION_FILE=${CONTAINER_PROVISION_PATH}"
  fi
  for var in \
    STEP23_DEV_E2E_ORG_ID \
    STEP23_DEV_E2E_WRITE_KEY \
    STEP23_DEV_E2E_READ_KEY \
    STEP23_DEV_E2E_RW_KEY \
    STEP23_DEV_E2E_SESSION_COOKIE \
    STEP23_MANIFEST_PUBKEY \
    ANTHROPIC_API_KEY \
    ANTHROPIC_WORKSPACE_ID \
    ANTHROPIC_CUSTOM_HEADERS \
    OPENAI_API_KEY \
    CURSOR_API_KEY \
    GEMINI_API_KEY \
    STEP23_E2E_MODEL_CLAUDE \
    STEP23_E2E_MODEL_CODEX \
    STEP23_E2E_MODEL_CURSOR \
    STEP23_E2E_MODEL_AGY \
    STEP23_E2E_MODEL_AGY_APP \
    STEP23_E2E_LIVE_WIDGET_MAX_LATENCY_SEC \
    STEP23_E2E_LIVE_WIDGET_HOOK_MAX_MS \
    STEP23_E2E_VNC_HOLD_SEC
  do
    val="${!var:-}"
    if [[ -n "${val}" ]]; then
      printf '%s=%s\n' "${var}" "${val}"
    fi
  done
} > "${ENV_FILE}"

DOCKER_EXTRA_ARGS=()
if [[ "${VNC_ENABLED}" == "1" ]]; then
  DOCKER_EXTRA_ARGS+=(-p "127.0.0.1:${VNC_PORT}:5900")
fi

CID=$(docker create \
  --name "${CONTAINER_NAME}" \
  --init \
  --shm-size=2g \
  --env-file "${ENV_FILE}" \
  ${DOCKER_EXTRA_ARGS[@]+"${DOCKER_EXTRA_ARGS[@]}"} \
  -v "${STEP23_E2E_CACHE_VOL:-step23-e2e-cache}:/cache" \
  "${IMAGE}" \
  bash -lc '
    set -euo pipefail
    sudo chown -R runner:runner /workspace
    if [[ -d /tmp/e2e-adc ]]; then
      sudo chown -R runner:runner /tmp/e2e-adc
      chmod 700 /tmp/e2e-adc
      chmod 600 /tmp/e2e-adc/* 2>/dev/null || true
    fi
    if [[ -f /tmp/e2e-provision.json ]]; then
      sudo chown runner:runner /tmp/e2e-provision.json
      chmod 600 /tmp/e2e-provision.json
    fi
    export GOCACHE=/cache/go-build GOMODCACHE=/cache/go-mod
    cd /workspace/server
    go test -v -count=1 -tags=e2e_agents -timeout="${STEP23_E2E_GO_TEST_TIMEOUT:-25m}" ./test/e2eagents/...
  ')

# Remove the temporary env file immediately now that the container config is created.
rm -f "${ENV_FILE}"

if [[ -n "${ADC_STAGE_DIR}" ]]; then
  docker cp "${ADC_STAGE_DIR}" "${CID}:/tmp/e2e-adc"
  rm -rf "${ADC_STAGE_DIR}"
  ADC_STAGE_DIR=""
fi

if [[ -n "${PROVISION_STAGE_FILE}" ]]; then
  docker cp "${PROVISION_STAGE_FILE}" "${CID}:/tmp/e2e-provision.json"
  rm -f "${PROVISION_STAGE_FILE}"
  PROVISION_STAGE_FILE=""
fi

# Stream a clean archive of the workspace (excluding .git, node_modules, .worktrees) into /workspace.
COPYFILE_DISABLE=1 tar --no-xattrs -C "${REPO_ROOT}" \
  --exclude='.git' \
  --exclude='.worktrees' \
  --exclude='web/node_modules' \
  --exclude='desktop/node_modules' \
  --exclude='desktop/dist' \
  --exclude='docs/*.mp4' \
  -cf - . | docker cp - "${CID}:/workspace"

# When invoked as the 23step/ submodule inside 23Step.com, stage sibling ../web/dist
# into /workspace/web/dist so /install/hooks.sh and /getting-started/*.md are available inside the container.
if [[ "${IS_LIVE_WIDGET_TARGET}" != "1" && ! -d "${REPO_ROOT}/web/dist" && -d "${REPO_ROOT}/../web/dist" ]]; then
  COPYFILE_DISABLE=1 tar --no-xattrs -C "${REPO_ROOT}/.." -cf - web/dist | docker cp - "${CID}:/workspace"
fi

echo "=== Starting isolated ephemeral container ${CONTAINER_NAME} (agent=${AGENT}, suite=${SUITE}, image=${IMAGE}) ==="
VNC_CONNECT_URL="vnc://127.0.0.1:${VNC_PORT}"
if [[ -n "${VNC_PASSWORD}" && "$(printf '%s' "${VNC_PASSWORD}" | tr '[:upper:]' '[:lower:]')" != "none" ]]; then
  VNC_CONNECT_URL="vnc://:${VNC_PASSWORD}@127.0.0.1:${VNC_PORT}"
fi
if [[ "${VNC_ENABLED}" == "1" ]]; then
  echo "=== VNC enabled on host loopback: open \"${VNC_CONNECT_URL}\" (hold=${STEP23_E2E_VNC_HOLD:-0}) ==="
  if [[ "${VNC_OPEN}" == "1" ]] && command -v open >/dev/null 2>&1; then
    (
      for _ in $(seq 1 240); do
        if python3 - "${VNC_PORT}" <<'PYEOF' 2>/dev/null
import socket, sys
s = socket.create_connection(("127.0.0.1", int(sys.argv[1])), timeout=0.5)
banner = s.recv(12)
s.close()
sys.exit(0 if banner.startswith(b"RFB ") else 1)
PYEOF
        then
          open "${VNC_CONNECT_URL}" >/dev/null 2>&1 || true
          exit 0
        fi
        sleep 0.5
      done
    ) &
    VNC_OPEN_PID=$!
  fi
fi

if [[ "${VNC_HOLD_ENABLED}" == "1" ]]; then
  VNC_HOLD_RELEASED=0
  on_vnc_int() {
    if [[ -n "${CID}" ]] && docker exec "${CID}" sh -c 'test -f /tmp/step23-vnc-holding && test ! -f /tmp/step23-vnc-release' >/dev/null 2>&1; then
      VNC_HOLD_RELEASED=1
      echo "" >&2
      echo "=== Releasing VNC hold in ${CONTAINER_NAME} (press Ctrl-C again to force stop)... ===" >&2
      docker exec "${CID}" touch /tmp/step23-vnc-release >/dev/null 2>&1 || true
      return 0
    fi
    exit 130
  }
  trap on_vnc_int INT TERM

  docker start -a "${CID}" &
  START_PID=$!
  START_RC=0
  while true; do
    VNC_HOLD_RELEASED=0
    if wait "${START_PID}"; then
      START_RC=0
      break
    else
      START_RC=$?
      if [[ "${VNC_HOLD_RELEASED}" == "1" ]] && kill -0 "${START_PID}" 2>/dev/null; then
        continue
      fi
      break
    fi
  done
  exit "${START_RC}"
else
  docker start -a "${CID}"
fi
