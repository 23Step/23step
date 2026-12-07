#!/usr/bin/env bash
# Unified entrypoint for 23step E2E container test suites.
#
# Usage:
#   ./e2e/run.sh [all|installers|local|selfhost] [--build] [--server-dir PATH]
set -euo pipefail

SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
REPO_ROOT=$(CDPATH= cd -- "${SCRIPT_DIR}/.." && pwd)

TARGET="all"
FORCE_BUILD=0
SERVER_DIR="${STEP23_SERVER_DIR:-}"
SANDBOX_IMG="${STEP23_SANDBOX_IMAGE:-23step-e2e-sandbox:local}"

while [[ $# -gt 0 ]]; do
  case "$1" in
    all|installers|local|selfhost)
      TARGET="$1"; shift ;;
    --build)
      FORCE_BUILD=1; shift ;;
    --server-dir)
      SERVER_DIR="$2"; shift 2 ;;
    --server-dir=*)
      SERVER_DIR="${1#--server-dir=}"; shift ;;
    -h|--help)
      echo "Usage: $0 [all|installers|local|selfhost] [--build] [--server-dir PATH]"
      exit 0 ;;
    *)
      echo "Unknown argument: $1" >&2
      exit 2 ;;
  esac
done

if ! command -v docker >/dev/null 2>&1; then
  echo "ERROR: docker is required to run E2E container tests." >&2
  exit 1
fi

ensure_sandbox_image() {
  if [[ "${FORCE_BUILD}" == "1" ]] || ! docker image inspect "${SANDBOX_IMG}" >/dev/null 2>&1; then
    echo "==> Building ${SANDBOX_IMG} from e2e/Dockerfile.sandbox..."
    docker build -f "${REPO_ROOT}/e2e/Dockerfile.sandbox" -t "${SANDBOX_IMG}" "${REPO_ROOT}"
  fi
}

run_installers() {
  echo "================================================================"
  echo "  Suite 1: Local Install Packaging & Multi-Distro Onboarding"
  echo "================================================================"
  bash "${SCRIPT_DIR}/test_local_installers.sh"
}

run_local() {
  echo "================================================================"
  echo "  Suite 2: Local 23step Open (23step serve) Full Onboarding E2E"
  echo "================================================================"
  ensure_sandbox_image
  docker run --rm --init -v "${REPO_ROOT}/e2e:/opt/e2e:ro" "${SANDBOX_IMG}" python3 /opt/e2e/test_local_e2e.py
}

run_selfhost() {
  echo "================================================================"
  echo "  Suite 3: Self-Hosted Docker (23step AGPL-3.0 OSS + Enterprise SSO) E2E"
  echo "================================================================"
  ensure_sandbox_image
  STEP23_SERVER_DIR="${SERVER_DIR}" \
  STEP23_SANDBOX_IMAGE="${SANDBOX_IMG}" \
    bash "${SCRIPT_DIR}/test_selfhost_e2e.sh"
}

case "${TARGET}" in
  installers) run_installers ;;
  local)      run_local ;;
  selfhost)   run_selfhost ;;
  all)
    run_installers
    run_local
    run_selfhost
    ;;
esac
