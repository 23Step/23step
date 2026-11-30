#!/bin/sh
# Start the 23step screenshot daemon on the Grok Bot display and attach to the
# active turn in ~/.local/share/23step/current.json (--join-session).
# The key is read from STEP23_TOKEN or --token-file (default ~/.config/23step/otel-key).
# Never pass the key as an argument.
#
#   DISPLAY=:1 start-run.sh
#   start-run.sh --cdp http://127.0.0.1:9222
#   start-run.sh --dev
set -eu

display="${DISPLAY:-:1}"
export DISPLAY="${display}"
api="${STEP23_API:-}"
keyfile="${STEP23_TOKEN_FILE:-}"
dev_mode=0
join_session=1
cdp=""
session=""
headless=0

while [ $# -gt 0 ]; do
  case "$1" in
    --cdp)
      cdp="${2:-}"
      shift 2
      ;;
    --session)
      session="${2:-}"
      shift 2
      ;;
    --join-session)
      join_session=1
      shift
      ;;
    --no-join-session)
      join_session=0
      shift
      ;;
    --headless)
      headless=1
      shift
      ;;
    --dev)
      api="https://dev.23step.com"
      dev_mode=1
      shift
      ;;
    --api)
      api="${2:-}"
      shift 2
      ;;
    --token-file)
      keyfile="${2:-}"
      shift 2
      ;;
    -h|--help)
      echo "Usage: start-run.sh [--cdp http://127.0.0.1:PORT] [--session ID] [--no-join-session] [--headless] [--dev] [--api URL] [--token-file PATH]"
      exit 0
      ;;
    *)
      echo "unknown option: $1" >&2
      exit 2
      ;;
  esac
done

if [ -z "${keyfile}" ] && [ -z "${STEP23_TOKEN:-}" ]; then
  if [ "${dev_mode}" = "1" ] && [ -s "${HOME}/.config/23step/otel-key-dev" ]; then
    keyfile="${HOME}/.config/23step/otel-key-dev"
  else
    keyfile="${HOME}/.config/23step/otel-key"
  fi
fi

case "${cdp}" in
  "")
    ;;
  http://127.0.0.1:*|http://localhost:*|https://127.0.0.1:*|https://localhost:*)
    ;;
  *)
    echo "23step: --cdp must be a loopback DevTools URL" >&2
    exit 2
    ;;
esac

set -- start
if [ "${join_session}" = "1" ]; then
  set -- "$@" --join-session
fi
if [ -n "${api}" ]; then
  set -- "$@" --api "${api}"
elif [ "${join_session}" != "1" ]; then
  set -- "$@" --api "https://api.23step.com"
fi
if [ -n "${keyfile}" ]; then
  set -- "$@" --token-file "${keyfile}"
fi
if [ -n "${session}" ]; then
  set -- "$@" --session "${session}"
fi
if [ "${headless}" = "1" ]; then
  set -- "$@" --headless
fi
if [ -n "${cdp}" ]; then
  set -- "$@" --cdp "${cdp}"
fi

exec 23step "$@"
