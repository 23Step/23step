#!/usr/bin/env bash
# Builds standalone E2E sandbox images (linux/amd64 or linux/arm64) without requiring
# a local self-hosted runner container.
#
# Usage:
#   test/e2eagents/docker/build-images.sh [base|e2e|live-widget|gui|all]
set -euo pipefail

DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
TARGET="${1:-e2e}"

BASE_IMAGE="${STEP23_E2E_BASE_IMAGE:-step23-e2e-base:latest}"
E2E_IMAGE="${STEP23_E2E_IMAGE:-step23-agent-e2e:latest}"
GUI_IMAGE="${STEP23_E2E_GUI_IMAGE:-step23-agent-e2e-gui:latest}"
LIVE_WIDGET_IMAGE="${STEP23_E2E_LIVE_WIDGET_IMAGE:-step23-live-widget-e2e:latest}"

build_base() {
  docker build -f "${DIR}/Dockerfile.base" -t "${BASE_IMAGE}" "${DIR}"
}

build_e2e() {
  if ! docker image inspect "${BASE_IMAGE}" >/dev/null 2>&1; then
    build_base
  fi
  docker build -f "${DIR}/Dockerfile.e2e" --build-arg "BASE_IMAGE=${BASE_IMAGE}" -t "${E2E_IMAGE}" "${DIR}"
}

build_live_widget() {
  if ! docker image inspect "${E2E_IMAGE}" >/dev/null 2>&1; then
    build_e2e
  fi
  docker build -f "${DIR}/Dockerfile.e2e-live-widget" --build-arg "E2E_IMAGE=${E2E_IMAGE}" -t "${LIVE_WIDGET_IMAGE}" "${DIR}"
}

build_gui() {
  if ! docker image inspect "${E2E_IMAGE}" >/dev/null 2>&1; then
    build_e2e
  fi
  docker build -f "${DIR}/Dockerfile.e2e-gui" --build-arg "E2E_IMAGE=${E2E_IMAGE}" -t "${GUI_IMAGE}" "${DIR}"
}

case "${TARGET}" in
  base) build_base ;;
  e2e) build_e2e ;;
  live-widget) build_live_widget ;;
  gui) build_gui ;;
  all) build_base && build_e2e && build_live_widget && build_gui ;;
  *)
    echo "Usage: $0 [base|e2e|live-widget|gui|all]" >&2
    exit 2
    ;;
esac
