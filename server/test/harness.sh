#!/usr/bin/env bash
# End-to-end check under Xvfb: XTEST input, ordered uploads, and a 401 without a key.
set -euo pipefail

ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
TMP=$(mktemp -d)
BIN="${TMP}/bin"
mkdir -p "${BIN}"
SUMMARY="${TMP}/summary.txt"
: > "${SUMMARY}"

cleanup() {
  local status=$?
	if [[ -n "${FILL_PID:-}" ]]; then kill "${FILL_PID}" 2>/dev/null || true; fi
	if [[ -n "${DAEMON_PID:-}" ]]; then kill "${DAEMON_PID}" 2>/dev/null || true; fi
  if [[ -n "${DAEMON2_PID:-}" ]]; then kill "${DAEMON2_PID}" 2>/dev/null || true; fi
  if [[ -n "${CHROME_PID:-}" ]]; then kill "${CHROME_PID}" 2>/dev/null || true; fi
  if [[ -n "${SITE_PID:-}" ]]; then kill "${SITE_PID}" 2>/dev/null || true; fi
  if [[ -n "${API_PID:-}" ]]; then kill "${API_PID}" 2>/dev/null || true; fi
  if [[ -n "${HTTP_PID:-}" ]]; then kill "${HTTP_PID}" 2>/dev/null || true; fi
  if [[ -n "${XVFB_PID:-}" ]]; then kill "${XVFB_PID}" 2>/dev/null || true; fi
  if [[ "${status}" -ne 0 ]]; then
    echo "harness failed; logs are in ${TMP}" >&2
    [[ -f "${TMP}/api.log" ]] && tail -n 40 "${TMP}/api.log" >&2 || true
    [[ -f "${TMP}/daemon.log" ]] && tail -n 40 "${TMP}/daemon.log" >&2 || true
  fi
}
trap cleanup EXIT

note() { echo "$1" | tee -a "${SUMMARY}"; }

if [[ "${STEP23_HARNESS_SKIP_UNIT:-0}" == "1" ]]; then
  note "unit_tests: skipped (STEP23_HARNESS_SKIP_UNIT=1)"
else
  note "unit_tests: running"
  (cd "${ROOT}" && go test ./...)
fi

TOKEN=$(openssl rand -base64 32 | tr -d '\n')
MEDIA_KEY=$(openssl rand -base64 32 | tr -d '\n')

(cd "${ROOT}" && CGO_ENABLED=0 go build -o "${BIN}/api" ./cmd/api)
(cd "${ROOT}/../cli" && CGO_ENABLED=0 go build -o "${BIN}/23step" ./cmd/23step)
(cd "${ROOT}" && CGO_ENABLED=0 go build -o "${BIN}/fillwin" ./test/fillwin)
if file "${BIN}/23step" | grep -q 'dynamically linked'; then
  echo "daemon is dynamically linked" >&2
  exit 1
fi
# Go's flag help prints -prompt, and the binary also accepts --prompt and --session.
flag_out=$("${BIN}/23step" start --prompt hello --session conv --api http://127.0.0.1:1 2>&1 || true)
case "${flag_out}" in
  *"flag provided but not defined"*)
    echo "daemon binary is missing --prompt or --session; the dist build is stale" >&2
    printf '%s\n' "${flag_out}" >&2
    exit 1
    ;;
esac
case "${flag_out}" in
  *STEP23_TOKEN*|*token*) ;;
  *) echo "daemon did not accept --prompt and --session" >&2; printf '%s\n' "${flag_out}" >&2; exit 1 ;;
esac
note "daemon_binary: $(file -b "${BIN}/23step")"

# A short token still refuses to start. An empty token is allowed so production
# can boot with only minted st_ keys. Writes without a key stay 401.
set +e
env STEP23_TOKEN=short STEP23_MEDIA_KEY="${MEDIA_KEY}" STEP23_STORAGE=local STEP23_LOCAL_DIR="${TMP}/short" \
  "${BIN}/api" --addr 127.0.0.1:9 >"${TMP}/short.out" 2>"${TMP}/short.err"
short_status=$?
set -e
if [[ "${short_status}" -eq 0 ]]; then
  echo "API started with a short token" >&2
  exit 1
fi
if ! grep -q "refusing to start" "${TMP}/short.err"; then
  echo "API missing fail-closed message:" >&2
  cat "${TMP}/short.err" >&2
  exit 1
fi
note "api_short_token: exit ${short_status} (refused)"

set +e
env -u STEP23_TOKEN "${BIN}/23step" start --api http://127.0.0.1:1 >"${TMP}/daemon-notoken.out" 2>"${TMP}/daemon-notoken.err"
daemon_status=$?
set -e
if [[ "${daemon_status}" -eq 0 ]]; then
  echo "daemon started without a token" >&2
  exit 1
fi
if ! grep -q "STEP23_TOKEN" "${TMP}/daemon-notoken.err"; then
  echo "daemon missing token error:" >&2
  cat "${TMP}/daemon-notoken.err" >&2
  exit 1
fi
note "daemon_without_token: exit ${daemon_status} (refused)"

# Deploy scripts: syntax, and project IDs only live in env/CI config and docs.
for script in "${ROOT}"/deploy/*.sh; do
  bash -n "${script}"
done
while IFS= read -r hit; do
  case "${hit}" in
    "${ROOT}/deploy/env.sh:"*|"${ROOT}/deploy/envs/"*|"${ROOT}/deploy/local-ci/"*|"${ROOT}/deploy/mac-runner/"*|"${ROOT}/deploy/provision-dev-e2e.sh:"*|"${ROOT}/test/e2eagents/"*|"${ROOT}/README.md:"*|"${ROOT}/docs/"*) ;;
    *) echo "prod project id hardcoded outside env/deploy config and docs: ${hit}" >&2; exit 1 ;;
  esac
done < <(grep -R "${STEP23_FORBIDDEN_PROJECT_ID:-example-internal-project}" "${ROOT}" -n --exclude=harness.sh || true)
# shellcheck disable=SC1091
. "${ROOT}/deploy/lib.sh"
[[ "$(iam_member 'ada@example.com')" == "user:ada@example.com" ]]
[[ "$(iam_member 'poc@example.iam.gserviceaccount.com')" == "serviceAccount:poc@example.iam.gserviceaccount.com" ]]
if grep -R -n -F 'print-identity-token' "${ROOT}/deploy" --exclude-dir=local-ci >/dev/null; then
  echo "deploy scripts must not request an identity token" >&2
  exit 1
fi
if grep -R -n -F -- '--member="user:' "${ROOT}/deploy" >/dev/null; then
  echo "deploy scripts must not hardcode a user: IAM member" >&2
  exit 1
fi
if grep -R -n -F -- '--allow-unauthenticated' "${ROOT}/deploy" >/dev/null; then
  echo "deploy scripts must not grant allUsers via --allow-unauthenticated" >&2
  exit 1
fi
if grep -R -n -F -- '--member=allUsers' "${ROOT}/deploy" >/dev/null; then
  echo "deploy scripts must not bind allUsers" >&2
  exit 1
fi
if ! grep -R -n -F -- '--no-invoker-iam-check' "${ROOT}/deploy" >/dev/null; then
  echo "deploy scripts must disable the invoker IAM check" >&2
  exit 1
fi
note "deploy_scripts: bash -n ok, no allUsers, invoker IAM check disabled"

HOST_ARCH=$(uname -m)
case "${HOST_ARCH}" in
  x86_64|amd64) LINUX_ARCH="amd64" ;;
  aarch64|arm64) LINUX_ARCH="arm64" ;;
  *) echo "unsupported Linux arch ${HOST_ARCH}" >&2; exit 1 ;;
esac
DIST_ASSET="23step-linux-${LINUX_ARCH}"

DIST="${TMP}/distfiles"
mkdir -p "${DIST}"
cp "${BIN}/23step" "${DIST}/${DIST_ASSET}"
(cd "${DIST}" && sha256sum "${DIST_ASSET}" > "${DIST_ASSET}.sha256")

API_PORT=$(python3 -c 'import socket;s=socket.socket();s.bind(("127.0.0.1",0));print(s.getsockname()[1]);s.close()')
BASE="http://127.0.0.1:${API_PORT}"
STEP23_TOKEN="${TOKEN}" STEP23_MEDIA_KEY="${MEDIA_KEY}" STEP23_STORAGE=local STEP23_LOCAL_DIR="${TMP}/data" \
  STEP23_DIST_DIR="${DIST}" \
  "${BIN}/api" --addr "127.0.0.1:${API_PORT}" >"${TMP}/api.log" 2>&1 &
API_PID=$!
for _ in $(seq 1 50); do
  code=$(curl -s -o /dev/null -w '%{http_code}' -H "Authorization: Bearer ${TOKEN}" "${BASE}/health" || true)
  if [[ "${code}" == "200" ]]; then
    break
  fi
  sleep 0.05
done
if [[ "${code}" != "200" ]]; then
  echo "API did not become healthy" >&2
  cat "${TMP}/api.log" >&2
  exit 1
fi

unauth=$(curl -s -o "${TMP}/unauth.json" -w '%{http_code}' -X POST "${BASE}/runs" \
  -H 'Content-Type: application/json' \
  -d '{"screen_w":1280,"screen_h":720,"scale":1}')
if [[ "${unauth}" != "401" ]]; then
  echo "POST /runs without token returned ${unauth}" >&2
  exit 1
fi
wrong=$(curl -s -o /dev/null -w '%{http_code}' -X POST "${BASE}/runs" \
  -H 'Content-Type: application/json' \
  -H 'Authorization: Bearer not-the-real-token' \
  -d '{"screen_w":1280,"screen_h":720,"scale":1}')
if [[ "${wrong}" != "401" ]]; then
  echo "POST /runs with the wrong token returned ${wrong}" >&2
  exit 1
fi
health_open=$(curl -s -o /dev/null -w '%{http_code}' "${BASE}/health")
if [[ "${health_open}" != "200" ]]; then
  echo "GET /health returned ${health_open}" >&2
  exit 1
fi
note "http_401_without_token: POST /runs ${unauth}, wrong bearer ${wrong}, GET /health ${health_open}"

install_code=$(curl -s -o "${TMP}/install.sh" -D "${TMP}/install.hdr" -w '%{http_code}' "${BASE}/install.sh")
if [[ "${install_code}" != "200" ]]; then
  echo "GET /install.sh without token returned ${install_code}" >&2
  exit 1
fi
if ! grep -q "API_BASE=${BASE}" "${TMP}/install.sh" || ! grep -q '/dist/23step-' "${TMP}/install.sh"; then
  echo "served install.sh does not point at this API" >&2
  cat "${TMP}/install.sh" >&2
  exit 1
fi
if ! grep -q 'no-cache' "${TMP}/install.hdr"; then
  echo "install.sh missing Cache-Control: no-cache" >&2
  exit 1
fi
bin_code=$(curl -s -o "${TMP}/got-bin" -D "${TMP}/bin.hdr" -w '%{http_code}' "${BASE}/dist/${DIST_ASSET}")
sum_code=$(curl -s -o /dev/null -w '%{http_code}' "${BASE}/dist/${DIST_ASSET}.sha256")
if [[ "${bin_code}" != "200" || "${sum_code}" != "200" ]]; then
  echo "dist GET without token binary=${bin_code} sha=${sum_code}" >&2
  exit 1
fi
if ! grep -q 'no-cache' "${TMP}/bin.hdr"; then
  echo "binary missing Cache-Control: no-cache" >&2
  exit 1
fi
# Without a signed manifest, install.sh must fail closed unless STEP23_ALLOW_UNSIGNED_CLI=1.
set +e
curl -fsSL "${BASE}/install.sh" | HOME="${TMP}/home-unsigned" sh >"${TMP}/install-unsigned.out" 2>"${TMP}/install-unsigned.err"
unsigned_install=$?
set -e
if [[ "${unsigned_install}" -eq 0 ]]; then
  echo "install.sh accepted an unsigned dist without STEP23_ALLOW_UNSIGNED_CLI=1" >&2
  exit 1
fi
curl -fsSL "${BASE}/install.sh" | HOME="${TMP}/home" STEP23_ALLOW_UNSIGNED_CLI=1 sh >"${TMP}/install.out"
test -x "${TMP}/home/.local/bin/23step"
cmp -s "${BIN}/23step" "${TMP}/home/.local/bin/23step"
echo "0000000000000000000000000000000000000000000000000000000000000000  ${DIST_ASSET}" > "${DIST}/${DIST_ASSET}.sha256"
set +e
curl -fsSL "${BASE}/install.sh" | HOME="${TMP}/home2" STEP23_ALLOW_UNSIGNED_CLI=1 sh >"${TMP}/install-bad.out" 2>"${TMP}/install-bad.err"
bad_install=$?
set -e
if [[ "${bad_install}" -eq 0 ]]; then
  echo "install.sh accepted a bad checksum" >&2
  exit 1
fi
# Restore the checksum so a later reader is not confused. The daemon tests use the built binary.
(cd "${DIST}" && sha256sum "${DIST_ASSET}" > "${DIST_ASSET}.sha256")
note "install_sh: served by the API without a token, checksum verified (${DIST_ASSET})"

# Xvfb. Only xdotool injects input, so every captured press is an XTEST event.
DISPLAY_NUM=97
if [[ -S "/tmp/.X11-unix/X${DISPLAY_NUM}" ]]; then
  DISPLAY_NUM=96
fi
Xvfb ":${DISPLAY_NUM}" -screen 0 1280x720x24 >"${TMP}/xvfb.log" 2>&1 &
XVFB_PID=$!
export DISPLAY=":${DISPLAY_NUM}"
x11_ready() {
  if command -v xdpyinfo >/dev/null 2>&1; then
    xdpyinfo >/dev/null 2>&1
  else
    [[ -S "/tmp/.X11-unix/X${DISPLAY_NUM}" ]] && xdotool getdisplaygeometry >/dev/null 2>&1
  fi
}
for _ in $(seq 1 50); do
  if x11_ready; then
    break
  fi
  sleep 0.05
done
x11_ready
# A mapped window, not xsetroot: Xvfb does not put the root background into GetImage.
"${BIN}/fillwin" >"${TMP}/fillwin.log" 2>&1 &
FILL_PID=$!
sleep 0.3

printf '%s\n' "${TOKEN}" > "${TMP}/token"
chmod 600 "${TMP}/token"
env -u STEP23_TOKEN "${BIN}/23step" start \
  --api "${BASE}" \
  --token-file "${TMP}/token" \
  --state-dir "${TMP}/state" \
  --debounce 250ms \
  --settle 0 \
  --run-name harness \
  >"${TMP}/start.out" 2>"${TMP}/daemon.log" &
DAEMON_PID=$!
for _ in $(seq 1 50); do
  if grep -q '^run_id:' "${TMP}/start.out" 2>/dev/null; then
    break
  fi
  if ! kill -0 "${DAEMON_PID}" 2>/dev/null; then
    echo "daemon exited early" >&2
    cat "${TMP}/daemon.log" >&2
    exit 1
  fi
  sleep 0.05
done
RUN_ID=$(awk '/^run_id: /{print $2}' "${TMP}/start.out")
if [[ -z "${RUN_ID}" ]]; then
  echo "daemon did not print a run id" >&2
  cat "${TMP}/start.out" >&2 || true
  cat "${TMP}/daemon.log" >&2 || true
  exit 1
fi
VIEW_URL="${BASE}/runs/${RUN_ID}/view"
sleep 0.4

CLICK_START=$(date +%s%N)
xdotool mousemove 100 120 click 1
CLICK_END=$(date +%s%N)
sleep 0.4
xdotool mousemove 400 300 click 1
sleep 0.5
xdotool type --delay 30 zqvx
sleep 0.9
xdotool key Return
sleep 0.9
"${BIN}/23step" stop --state-dir "${TMP}/state"
wait "${DAEMON_PID}"
DAEMON_PID=""

man_open=$(curl -s -o /dev/null -w '%{http_code}' "${BASE}/runs/${RUN_ID}")
if [[ "${man_open}" != "401" ]]; then
  echo "GET manifest without token returned ${man_open}" >&2
  exit 1
fi
fin_open=$(curl -s -o /dev/null -w '%{http_code}' -X POST "${BASE}/runs/${RUN_ID}/finalize")
if [[ "${fin_open}" != "401" ]]; then
  echo "POST finalize without token returned ${fin_open}" >&2
  exit 1
fi
view_anon=$(curl -s -o /dev/null -w '%{http_code}' "${VIEW_URL}")
if [[ "${view_anon}" != "401" ]]; then
  echo "GET /view without token returned ${view_anon}" >&2
  exit 1
fi
view_code=$(curl -s -o "${TMP}/view.html" -w '%{http_code}' -H "Authorization: Bearer ${TOKEN}" "${VIEW_URL}")
if [[ "${view_code}" != "200" ]]; then
  echo "GET /view with token returned ${view_code}" >&2
  exit 1
fi
if grep -q "${TOKEN}" "${TMP}/view.html" "${TMP}/daemon.log" "${TMP}/api.log"; then
  echo "bearer token leaked into view HTML or logs" >&2
  exit 1
fi
frame_anon=$(curl -s -o /dev/null -w '%{http_code}' "${BASE}/runs/${RUN_ID}/frames/1")
if [[ "${frame_anon}" != "401" ]]; then
  echo "GET frame without token returned ${frame_anon}" >&2
  exit 1
fi
frame_code=$(curl -s -o "${TMP}/frame1.png" -w '%{http_code}' -H "Authorization: Bearer ${TOKEN}" "${BASE}/runs/${RUN_ID}/frames/1")
if [[ "${frame_code}" != "200" ]]; then
  echo "GET frame with token returned ${frame_code}" >&2
  exit 1
fi
note "run_urls: manifest ${man_open} without token, view anon ${view_anon} authed ${view_code}, frame anon ${frame_anon} authed ${frame_code}"

CLICK_START="${CLICK_START}" CLICK_END="${CLICK_END}" \
MANIFEST_URL="${BASE}/runs/${RUN_ID}" TOKEN="${TOKEN}" \
FRAME_PNG="${TMP}/frame1.png" DAEMON_LOG="${TMP}/daemon.log" \
VIEW_HTML="${TMP}/view.html" SUMMARY="${SUMMARY}" python3 - << 'PY'
import json, os, re, urllib.request
from datetime import datetime

req = urllib.request.Request(
    os.environ["MANIFEST_URL"],
    headers={"Authorization": "Bearer " + os.environ["TOKEN"]},
)
with urllib.request.urlopen(req) as resp:
    man = json.load(resp)
frames = man["frames"]
triggers = [f["trigger"] for f in frames]
text = json.dumps(man)
log = open(os.environ["DAEMON_LOG"], encoding="utf-8", errors="replace").read()
view = open(os.environ["VIEW_HTML"], encoding="utf-8", errors="replace").read()
problems = []
if triggers != ["click", "click", "key", "key"]:
    problems.append("triggers %s" % triggers)
if any(f["seq"] != i + 1 for i, f in enumerate(frames)):
    problems.append("seq not 1..n")
if man.get("gaps"):
    problems.append("gaps %s" % man["gaps"])
if not man.get("finalized"):
    problems.append("not finalized")
if frames[0]["x"] != 100 or frames[0]["y"] != 120:
    problems.append("click1 xy %s,%s" % (frames[0]["x"], frames[0]["y"]))
if frames[1]["x"] != 400 or frames[1]["y"] != 300:
    problems.append("click2 xy %s,%s" % (frames[1]["x"], frames[1]["y"]))
if frames[0].get("button") != 1:
    problems.append("button %s" % frames[0].get("button"))
if frames[2].get("key_category") != "letter" or frames[3].get("key_category") != "enter":
    problems.append("categories %s %s" % (frames[2].get("key_category"), frames[3].get("key_category")))
if "zqvx" in text or "zqvx" in log:
    problems.append("typed text leaked")
if os.environ["TOKEN"] in view or os.environ["TOKEN"] in log:
    problems.append("token leaked")
png = open(os.environ["FRAME_PNG"], "rb").read(8)
if png != b"\x89PNG\r\n\x1a\n":
    problems.append("frame is not a png")
m = re.search(r"capture seq=1 trigger=click event_age_ms=(\d+) capture_ms=(\d+)", log)
if not m:
    problems.append("missing capture log")
    event_age = capture_ms = -1
else:
    event_age = int(m.group(1))
    capture_ms = int(m.group(2))
ts = datetime.fromisoformat(frames[0]["ts"])
start_ns = int(os.environ["CLICK_START"])
latency_ms = (ts.timestamp() * 1e9 - start_ns) / 1e6
lines = [
    "xtest_events_captured: %s" % ("yes" if not problems else "see problems"),
    "triggers: %s" % ",".join(triggers),
    "click1_xy: %s,%s" % (frames[0]["x"], frames[0]["y"]),
    "click2_xy: %s,%s" % (frames[1]["x"], frames[1]["y"]),
    "key_categories: %s,%s" % (frames[2].get("key_category"), frames[3].get("key_category")),
    "click_to_frame_ms: %.1f" % latency_ms,
    "click_event_age_ms: %s" % event_age,
    "click_capture_ms: %s" % capture_ms,
    "frames: %d" % len(frames),
    "screen: %sx%s scale %s" % (man["screen_w"], man["screen_h"], man["scale"]),
]
if problems:
    lines.append("PROBLEMS: " + "; ".join(problems))
open(os.environ["SUMMARY"], "a").write("\n".join(lines) + "\n")
if problems:
    raise SystemExit("; ".join(problems))
PY

read -r W H R G B < <(python3 "${ROOT}/test/pngmean.py" "${TMP}/frame1.png")
note "frame_png: ${W}x${H} center=${R},${G},${B}"
if [[ "${W}" != "1280" || "${H}" != "720" ]]; then
  echo "unexpected screenshot size ${W}x${H}" >&2
  exit 1
fi
if [[ "${R}" -lt 200 || "${G}" -gt 30 || "${B}" -gt 30 ]]; then
  echo "center pixel ${R},${G},${B} is not the red window" >&2
  exit 1
fi
note "screenshot_pixels: match the X framebuffer"

# Post-action frame.
env -u STEP23_TOKEN "${BIN}/23step" start \
  --api "${BASE}" \
  --token-file "${TMP}/token" \
  --state-dir "${TMP}/state2" \
  --debounce 200ms \
  --settle 200ms \
  >"${TMP}/start2.out" 2>"${TMP}/daemon2.log" &
DAEMON2_PID=$!
for _ in $(seq 1 50); do
  if grep -q '^run_id:' "${TMP}/start2.out" 2>/dev/null; then
    break
  fi
  sleep 0.05
done
sleep 0.3
xdotool mousemove 20 30 click 1
sleep 0.8
"${BIN}/23step" stop --state-dir "${TMP}/state2"
wait "${DAEMON2_PID}"
DAEMON2_PID=""
RUN2=$(awk '/^run_id: /{print $2}' "${TMP}/start2.out")
RUN2="${RUN2}" BASE="${BASE}" TOKEN="${TOKEN}" SUMMARY="${SUMMARY}" python3 - << 'PY'
import json, os, urllib.request
req = urllib.request.Request(
    os.environ["BASE"] + "/runs/" + os.environ["RUN2"],
    headers={"Authorization": "Bearer " + os.environ["TOKEN"]},
)
with urllib.request.urlopen(req) as resp:
    man = json.load(resp)
triggers = [f["trigger"] for f in man["frames"]]
if triggers[:2] != ["click", "timer"]:
    raise SystemExit("settle run triggers %s" % triggers)
open(os.environ["SUMMARY"], "a").write("settle_triggers: %s\n" % ",".join(triggers))
PY

# Active Chrome tab URL via the DevTools port. fillwin would keep focus.
if [[ -n "${FILL_PID:-}" ]]; then
  kill "${FILL_PID}" 2>/dev/null || true
  wait "${FILL_PID}" 2>/dev/null || true
  FILL_PID=""
fi
CHROME_BIN=""
for candidate in google-chrome google-chrome-stable chromium chromium-browser; do
  if command -v "${candidate}" >/dev/null 2>&1; then
    CHROME_BIN=$(command -v "${candidate}")
    break
  fi
done
if [[ -z "${CHROME_BIN}" ]]; then
  echo "Chrome or Chromium is not installed and could not be used for the CDP check" >&2
  exit 1
fi
SITE="${TMP}/site"
mkdir -p "${SITE}"
printf '%s\n' '<!doctype html><title>Site Alpha</title><p>alpha</p>' > "${SITE}/a.html"
printf '%s\n' '<!doctype html><title>Site Bravo</title><p>bravo</p>' > "${SITE}/b.html"
SITE_PORT=$(python3 -c 'import socket;s=socket.socket();s.bind(("127.0.0.1",0));print(s.getsockname()[1]);s.close()')
python3 -m http.server --bind 127.0.0.1 "${SITE_PORT}" --directory "${SITE}" >"${TMP}/site.log" 2>&1 &
SITE_PID=$!
CDP_PORT=$(python3 -c 'import socket;s=socket.socket();s.bind(("127.0.0.1",0));print(s.getsockname()[1]);s.close()')
"${CHROME_BIN}" \
  --no-sandbox \
  --disable-dev-shm-usage \
  --disable-gpu \
  --no-first-run \
  --no-default-browser-check \
  --disable-extensions \
  --remote-debugging-port="${CDP_PORT}" \
  --remote-debugging-address=127.0.0.1 \
  --user-data-dir="${TMP}/chrome-profile" \
  --window-size=1280,720 \
  "about:blank" >"${TMP}/chrome.log" 2>&1 &
CHROME_PID=$!
cdp_ready=0
for _ in $(seq 1 80); do
  if curl -fsS "http://127.0.0.1:${CDP_PORT}/json/version" >/dev/null 2>&1; then
    cdp_ready=1
    break
  fi
  if ! kill -0 "${CHROME_PID}" 2>/dev/null; then
    echo "Chrome exited before the debug port opened" >&2
    cat "${TMP}/chrome.log" >&2
    exit 1
  fi
  sleep 0.1
done
if [[ "${cdp_ready}" != 1 ]]; then
  echo "Chrome debug port did not open" >&2
  cat "${TMP}/chrome.log" >&2
  exit 1
fi
env -u STEP23_TOKEN "${BIN}/23step" start \
  --api "${BASE}" \
  --token-file "${TMP}/token" \
  --state-dir "${TMP}/state-chrome" \
  --debounce 200ms \
  --settle 0 \
  --cdp "http://127.0.0.1:${CDP_PORT}" \
  --run-name chrome \
  >"${TMP}/chrome-daemon.out" 2>"${TMP}/chrome-daemon.log" &
DAEMON_PID=$!
for _ in $(seq 1 50); do
  if grep -q '^run_id:' "${TMP}/chrome-daemon.out" 2>/dev/null; then
    break
  fi
  if ! kill -0 "${DAEMON_PID}" 2>/dev/null; then
    echo "daemon exited before the chrome run" >&2
    cat "${TMP}/chrome-daemon.log" >&2
    exit 1
  fi
  sleep 0.05
done
WID=""
for _ in $(seq 1 40); do
  WID=$(xdotool search --onlyvisible --class chrome 2>/dev/null | head -n 1 || true)
  if [[ -z "${WID}" ]]; then
    WID=$(xdotool search --onlyvisible --class chromium 2>/dev/null | head -n 1 || true)
  fi
  if [[ -n "${WID}" ]]; then
    break
  fi
  sleep 0.2
done
if [[ -z "${WID}" ]]; then
  echo "Chrome window was not found" >&2
  cat "${TMP}/chrome.log" >&2
  exit 1
fi
xdotool windowactivate --sync "${WID}" || true
xdotool windowfocus --sync "${WID}" || true
visit() {
  xdotool key --clearmodifiers --window "${WID}" ctrl+l
  sleep 0.3
  xdotool type --window "${WID}" --delay 12 "$1"
  xdotool key --window "${WID}" Return
  sleep 1.4
  xdotool mousemove --window "${WID}" 180 160 click 1
  sleep 0.6
}
visit "http://127.0.0.1:${SITE_PORT}/a.html"
visit "http://127.0.0.1:${SITE_PORT}/b.html"
"${BIN}/23step" stop --state-dir "${TMP}/state-chrome"
wait "${DAEMON_PID}" || true
DAEMON_PID=""
RUNC=$(awk '/^run_id: /{print $2}' "${TMP}/chrome-daemon.out")
SITE_PORT="${SITE_PORT}" RUNC="${RUNC}" BASE="${BASE}" TOKEN="${TOKEN}" SUMMARY="${SUMMARY}" python3 - << 'PY'
import json, os, urllib.request
req = urllib.request.Request(
    os.environ["BASE"] + "/runs/" + os.environ["RUNC"],
    headers={"Authorization": "Bearer " + os.environ["TOKEN"]},
)
with urllib.request.urlopen(req) as resp:
    man = json.load(resp)
port = os.environ["SITE_PORT"]
want_a = "http://127.0.0.1:%s/a.html" % port
want_b = "http://127.0.0.1:%s/b.html" % port
seqs = {want_a: [], want_b: []}
for frame in man["frames"]:
    url = frame.get("url") or ""
    if url in seqs:
        seqs[url].append(frame["seq"])
if not seqs[want_a] or not seqs[want_b]:
    raise SystemExit("chrome urls missing: %s" % [(f.get("seq"), f.get("url"), f.get("trigger")) for f in man["frames"]])
if min(seqs[want_a]) >= min(seqs[want_b]):
    raise SystemExit("a.html seq %s is not before b.html seq %s" % (seqs[want_a], seqs[want_b]))
open(os.environ["SUMMARY"], "a").write("chrome_urls: a=%s b=%s\n" % (min(seqs[want_a]), min(seqs[want_b])))
PY
note "chrome_cdp: focused tab URLs attached"
kill "${CHROME_PID}" 2>/dev/null || true
CHROME_PID=""
kill "${SITE_PID}" 2>/dev/null || true
SITE_PID=""

note "result: pass"
echo
echo "----- harness summary -----"
cat "${SUMMARY}"
cp "${SUMMARY}" "${ROOT}/test/last-summary.txt"
echo "full logs: ${TMP}"
