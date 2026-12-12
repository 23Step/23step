#!/bin/sh
# Installs 23step (and 23step-mcp when published) into ~/.local/bin.
# Pass --overlay (or STEP23_INSTALL_OVERLAY=1) to also install 23step Overlay.
# Installed binaries automatically self-update from <API_BASE>/dist.
# This script does not handle the bearer token.
# The API rewrites the baked-in base URL when it serves this file.
# Override with STEP23_API.
set -eu

install_mcp="${STEP23_INSTALL_MCP:-auto}"
install_overlay="${STEP23_INSTALL_OVERLAY:-0}"
install_cli="${STEP23_INSTALL_CLI:-1}"
step_link="${STEP23_STEP_LINK:-}"
progress_bar="${STEP23_PROGRESS_BAR:-}"
ask_in_23step="${STEP23_ASK_IN_23STEP:-}"
install_grokbot=0
grok_dev=0

for arg in "$@"; do
  case "$arg" in
    --overlay)
      install_overlay="1"
      ;;
    --no-overlay)
      install_overlay="0"
      ;;
    --step-link)
      step_link="1"
      ;;
    --no-step-link)
      step_link="0"
      ;;
    --progress-bar)
      progress_bar="1"
      ;;
    --no-progress-bar)
      progress_bar="0"
      ;;
    --ask-in-23step)
      ask_in_23step="1"
      ;;
    --no-ask-in-23step)
      ask_in_23step="0"
      ;;
    --mcp)
      install_mcp="1"
      ;;
    --no-mcp)
      install_mcp="0"
      ;;
    --no-cli)
      install_cli="0"
      ;;
    --grokbot)
      install_grokbot=1
      ;;
    --dev)
      grok_dev=1
      ;;
    -h|--help)
      echo "Usage: install.sh [--overlay] [--step-link|--no-step-link] [--progress-bar|--no-progress-bar] [--ask-in-23step|--no-ask-in-23step] [--mcp|--no-mcp] [--grokbot] [--no-cli] [--dev]"
      echo "  --overlay          also install the 23step Overlay Electron app (macOS & Linux)"
      echo "  --step-link        opt in to posting the active step link at the end of agent responses (off by default)"
      echo "  --no-step-link     keep posting the step link at the end of responses off (default)"
      echo "  --progress-bar     opt in to accurate agent-estimated progress bars (uses extra tokens & slows turns)"
      echo "  --no-progress-bar  use rough progress bar estimates (default)"
      echo "  --ask-in-23step    opt in to answering agent questions in the 23step UI / Overlay via MCP (off by default)"
      echo "  --no-ask-in-23step keep native IDE/CLI question prompts (default)"
      echo "  --grokbot          also install the Grok Bot turn adapter and save ~/.config/23step/otel-key"
      echo "  --no-cli           with --grokbot, install only the turn adapter without 23step binaries"
      echo "  --dev              with --grokbot, point traces and CLI downloads at https://dev.23step.com"
      exit 0
      ;;
    *)
      echo "unknown option: $arg" >&2
      exit 2
      ;;
  esac
done

save_progress_bar_pref() {
  pref_prog_bool=""
  pref_link_bool=""
  pref_ask_bool=""
  case "${progress_bar}" in
    1|true|yes|on) pref_prog_bool="true" ;;
    0|false|no|off) pref_prog_bool="false" ;;
  esac
  case "${step_link}" in
    1|true|yes|on) pref_link_bool="true" ;;
    0|false|no|off) pref_link_bool="false" ;;
  esac
  case "${ask_in_23step}" in
    1|true|yes|on) pref_ask_bool="true" ;;
    0|false|no|off) pref_ask_bool="false" ;;
  esac
  if [ -z "${pref_prog_bool}" ] && [ -z "${pref_link_bool}" ] && [ -z "${pref_ask_bool}" ]; then
    return 0
  fi
  if [ -z "${HOME:-}" ]; then
    return 0
  fi
  cfg_dir="${HOME}/.config/23step"
  prefs_file="${cfg_dir}/preferences.json"
  mkdir -p "${cfg_dir}" 2>/dev/null || return 0
  chmod 700 "${cfg_dir}" 2>/dev/null || true
  if command -v python3 >/dev/null 2>&1; then
    STEP23_PREF_BOOL="${pref_prog_bool}" STEP23_LINK_BOOL="${pref_link_bool}" STEP23_ASK_BOOL="${pref_ask_bool}" STEP23_PREFS_PATH="${prefs_file}" python3 - <<'PY' 2>/dev/null || true
import json, os
path = os.environ["STEP23_PREFS_PATH"]
prog_raw = os.environ.get("STEP23_PREF_BOOL", "")
link_raw = os.environ.get("STEP23_LINK_BOOL", "")
ask_raw = os.environ.get("STEP23_ASK_BOOL", "")
data = {}
if os.path.isfile(path):
    try:
        with open(path, "r", encoding="utf-8") as f:
            loaded = json.load(f)
        if isinstance(loaded, dict):
            data = loaded
    except Exception:
        data = {}
if prog_raw in ("true", "false"):
    data["showProgressBar"] = prog_raw == "true"
if link_raw in ("true", "false"):
    data["postStepLink"] = link_raw == "true"
if ask_raw in ("true", "false"):
    data["askIn23step"] = ask_raw == "true"
tmp = f"{path}.tmp.{os.getpid()}"
with open(tmp, "w", encoding="utf-8") as f:
    json.dump(data, f, indent=2)
    f.write("\n")
os.chmod(tmp, 0o600)
os.replace(tmp, path)
PY
  fi
}

save_progress_bar_pref

# install_grokbot copies the verbatim turn adapter and the OTel helper, writes
# a 0600 key file, and installs a wrapper that sets the endpoint through the
# environment (prod unless --dev). Failures are reported and do not fail the
# shell that piped this script. Re-running overwrites the scripts and keeps an
# existing key unless STEP23_KEY is set. The key is never taken from argv.
install_grokbot() {
  endpoint="https://api.23step.com"
  if [ "${grok_dev}" = "1" ]; then
    endpoint="https://dev.23step.com"
  fi
  bin_dir="${HOME}/.local/bin"
  share_dir="${HOME}/.local/share/23step"
  hook_dir="${share_dir}/hooks"
  cfg_dir="${HOME}/.config/23step"
  if ! mkdir -p "${bin_dir}" "${hook_dir}" "${cfg_dir}"; then
    echo "23step: could not create install directories" >&2
    return 1
  fi
  chmod 700 "${cfg_dir}" 2>/dev/null || true

  script_src=""
  helper_src=""
  if [ -n "${STEP23_GROKBOT_SRC:-}" ] && [ -f "${STEP23_GROKBOT_SRC}/23step-grokbot-turn" ]; then
    script_src="${STEP23_GROKBOT_SRC}/23step-grokbot-turn"
  fi
  if [ -n "${STEP23_HELPER_SRC:-}" ] && [ -f "${STEP23_HELPER_SRC}" ]; then
    helper_src="${STEP23_HELPER_SRC}"
  elif [ -n "${STEP23_GROKBOT_SRC:-}" ] && [ -f "${STEP23_GROKBOT_SRC}/step23_otel.py" ]; then
    helper_src="${STEP23_GROKBOT_SRC}/step23_otel.py"
  fi
  if [ -z "${script_src}" ] && [ -f "$0" ]; then
    here=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
    for cand in \
      "${here}/../../../integrations/grokbot/23step-grokbot-turn" \
      "${here}/../../../../integrations/grokbot/23step-grokbot-turn" \
      "${here}/../../../integrations/grokbot/23step-grokbot-turn" \
      "${here}/../../integrations/grokbot/23step-grokbot-turn"
    do
      if [ -f "${cand}" ]; then
        script_src="${cand}"
        break
      fi
    done
    if [ -z "${helper_src}" ]; then
      for cand in \
        "${here}/../../.agents/hooks/step23_otel.py" \
        "${here}/../../../.agents/hooks/step23_otel.py" \
        "${here}/../../../../.agents/hooks/step23_otel.py"
      do
        if [ -f "${cand}" ]; then
          helper_src="${cand}"
          break
        fi
      done
    fi
  fi

  tmp=$(mktemp -d 2>/dev/null || echo "")
  site="${STEP23_SITE:-https://23step.com}"
  site="${site%/}"
  case "${site}" in
    https://*) ;;
    http://127.0.0.1|http://127.0.0.1:*|http://127.0.0.1/*|http://localhost|http://localhost:*|http://localhost/*|http://\[::1\]|http://\[::1\]:*|http://\[::1\]/*) ;;
    *)
      echo "23step: refusing insecure non-HTTPS STEP23_SITE URL (${site})" >&2
      [ -n "${tmp}" ] && rm -rf "${tmp}"
      return 1
      ;;
  esac
  verify_downloaded_sha256() {
    url="$1"
    file="$2"
    sum_tmp="${tmp}/$(basename "$file").sha256"
    if ! curl -fsSL "${url}.sha256" -o "${sum_tmp}" 2>/dev/null; then
      echo "23step: could not download checksum ${url}.sha256" >&2
      return 1
    fi
    exp=$(awk 'NR==1 { print $1 }' "${sum_tmp}")
    if command -v sha256sum >/dev/null 2>&1; then
      act=$(sha256sum "${file}" | awk '{ print $1 }')
    elif command -v shasum >/dev/null 2>&1; then
      act=$(shasum -a 256 "${file}" | awk '{ print $1 }')
    else
      echo "23step: sha256sum or shasum is required to verify ${url}" >&2
      return 1
    fi
    if [ -z "${exp}" ] || [ "${exp}" != "${act}" ]; then
      echo "23step: checksum mismatch for ${url}" >&2
      return 1
    fi
    return 0
  }
  if [ -z "${script_src}" ]; then
    if [ -z "${tmp}" ] || ! curl -fsSL "${site}/install/23step-grokbot-turn" -o "${tmp}/23step-grokbot-turn" || ! verify_downloaded_sha256 "${site}/install/23step-grokbot-turn" "${tmp}/23step-grokbot-turn"; then
      echo "23step: could not download and verify 23step-grokbot-turn; capture stays off until it is installed" >&2
      [ -n "${tmp}" ] && rm -rf "${tmp}"
      return 1
    fi
    script_src="${tmp}/23step-grokbot-turn"
  fi
  if [ -z "${helper_src}" ]; then
    if [ -z "${tmp}" ] || ! curl -fsSL "${site}/install/step23_otel.py" -o "${tmp}/step23_otel.py" || ! verify_downloaded_sha256 "${site}/install/step23_otel.py" "${tmp}/step23_otel.py"; then
      echo "23step: could not download and verify step23_otel.py" >&2
      [ -n "${tmp}" ] && rm -rf "${tmp}"
      return 1
    fi
    helper_src="${tmp}/step23_otel.py"
  fi

  cp "${script_src}" "${share_dir}/23step-grokbot-turn"
  chmod 755 "${share_dir}/23step-grokbot-turn"
  cp "${helper_src}" "${hook_dir}/step23_otel.py"
  chmod 644 "${hook_dir}/step23_otel.py"
  helper_dir=$(CDPATH= cd -- "$(dirname -- "${helper_src}")" && pwd)
  if [ -d "${helper_dir}/step23" ]; then
    rm -rf "${hook_dir}/step23"
    cp -R "${helper_dir}/step23" "${hook_dir}/step23"
  fi
  cat > "${bin_dir}/23step-grokbot-turn" << EOF
#!/bin/sh
# Sets the trace endpoint and key file for the verbatim turn adapter.
# Prod is the default. install.sh --grokbot --dev points this at dev.
export PATH="\$HOME/.local/bin:\$PATH"
export STEP23_OTEL_ENDPOINT="\${STEP23_OTEL_ENDPOINT:-${endpoint}}"
export STEP23_OTEL_KEY_FILE="\${STEP23_OTEL_KEY_FILE:-\$HOME/.config/23step/otel-key}"
exec python3 "\$HOME/.local/share/23step/23step-grokbot-turn" "\$@"
EOF
  chmod 755 "${bin_dir}/23step-grokbot-turn"
  [ -n "${tmp}" ] && rm -rf "${tmp}"

  keyfile="${cfg_dir}/otel-key"
  if [ -n "${STEP23_KEY:-}" ]; then
    umask 077
    printf '%s\n' "${STEP23_KEY}" > "${keyfile}"
    chmod 600 "${keyfile}"
  elif [ -s "${keyfile}" ]; then
    chmod 600 "${keyfile}" 2>/dev/null || true
  elif [ "${STEP23_NONINTERACTIVE:-0}" != "1" ] && [ -r /dev/tty ]; then
    printf '23step write key: ' >/dev/tty
    stty -echo </dev/tty 2>/dev/null || true
    IFS= read -r key </dev/tty || key=""
    stty echo </dev/tty 2>/dev/null || true
    printf '\n' >/dev/tty
    if [ -n "${key}" ]; then
      umask 077
      printf '%s\n' "${key}" > "${keyfile}"
      chmod 600 "${keyfile}"
    else
      echo "23step: no key saved; the turn adapter exits quietly until ${keyfile} exists" >&2
    fi
  else
    echo "23step: no key (set STEP23_KEY); the turn adapter exits quietly until ${keyfile} exists" >&2
  fi
  echo "Installed ${bin_dir}/23step-grokbot-turn (${endpoint})"
  return 0
}

if [ "${install_grokbot}" = "1" ]; then
  install_grokbot || exit $?
  if [ "${install_cli}" = "0" ] || [ "${STEP23_NO_CLI:-0}" = "1" ]; then
    exit 0
  fi
  if [ -z "${STEP23_API:-}" ]; then
    baked_base="__API_BASE__"
    if [ -z "${baked_base}" ] || [ "${baked_base}" = "__API""_BASE__" ]; then
      exit 0
    fi
    if [ "${grok_dev}" = "1" ] && [ "${baked_base}" = "https://api.23step.com" ]; then
      STEP23_API="https://dev.23step.com"
    fi
  fi
fi

os_name=$(uname -s)
arch_name=$(uname -m)
case "${os_name}:${arch_name}" in
  Linux:x86_64|Linux:amd64)
    plat="linux-amd64"
    dist_path="/dist/23step-linux-amd64"
    mcp_dist_path="/dist/23step-mcp-linux-amd64"
    overlay_dist_path="/dist/23step-overlay-linux-amd64.tar.gz"
    ;;
  Linux:aarch64|Linux:arm64)
    plat="linux-arm64"
    dist_path="/dist/23step-linux-arm64"
    mcp_dist_path="/dist/23step-mcp-linux-arm64"
    overlay_dist_path="/dist/23step-overlay-linux-arm64.tar.gz"
    ;;
  Darwin:arm64|Darwin:aarch64)
    plat="darwin-arm64"
    dist_path="/dist/23step-darwin-arm64"
    mcp_dist_path="/dist/23step-mcp-darwin-arm64"
    overlay_dist_path="/dist/23step-overlay-darwin-arm64.zip"
    ;;
  Darwin:x86_64|Darwin:amd64)
    plat="darwin-amd64"
    dist_path="/dist/23step-darwin-amd64"
    mcp_dist_path="/dist/23step-mcp-darwin-amd64"
    overlay_dist_path="/dist/23step-overlay-darwin-amd64.zip"
    ;;
  *)
    echo "23step install supports linux/{amd64,arm64} and darwin/{arm64,amd64} (got ${os_name}/${arch_name})" >&2
    exit 1
    ;;
esac

if ! command -v curl >/dev/null 2>&1; then
  echo "curl is required" >&2
  exit 1
fi
if command -v sha256sum >/dev/null 2>&1; then
  hash_cmd="sha256sum"
elif command -v shasum >/dev/null 2>&1; then
  hash_cmd="shasum -a 256"
else
  echo "sha256sum or shasum is required" >&2
  exit 1
fi

if [ -n "${STEP23_API:-}" ]; then
  API_BASE=${STEP23_API}
else
  API_BASE=__API_BASE__
fi
API_BASE=${API_BASE%/}

# Split so serving the file does not rewrite this comparison.
if [ -z "${API_BASE}" ] || [ "${API_BASE}" = "__API""_BASE__" ]; then
  echo "No API base is baked into this install.sh." >&2
  echo "Set STEP23_API, or run: curl -fsSL <API>/install.sh | sh" >&2
  exit 1
fi

case "${API_BASE}" in
  https://*) ;;
  http://127.0.0.1|http://127.0.0.1:*|http://127.0.0.1/*|http://localhost|http://localhost:*|http://localhost/*|http://\[::1\]|http://\[::1\]:*|http://\[::1\]/*) ;;
  *)
    echo "23step install: refusing insecure non-HTTPS API URL (${API_BASE})" >&2
    exit 1
    ;;
esac

MANIFEST_PUBKEY="${STEP23_MANIFEST_PUBKEY:-d885a87e9ef1cbacd53d8ca25a8745f1462e37ca00f355d9b28708d0cfcb8ee3}"
APPLE_TEAM_ID="${STEP23_APPLE_TEAM_ID:-2879R39WBH}"

dest_dir="${HOME}/.local/bin"
mkdir -p "${dest_dir}"

work_dir=$(mktemp -d)
trap 'rm -rf "$work_dir"' EXIT

manifest_verified=0

verify_signed_manifest_asset() {
  asset_name="$1"
  expected_sha="$2"
  allow_unsigned="$3"
  if [ "${allow_unsigned}" = "1" ]; then
    return 0
  fi
  man_file="${work_dir}/manifest.json"
  sig_file="${work_dir}/manifest.json.sig"
  if [ "${manifest_verified}" != "1" ]; then
    if ! curl -fsSL "${API_BASE}/dist/manifest.json" -o "${man_file}" 2>/dev/null || ! curl -fsSL "${API_BASE}/dist/manifest.json.sig" -o "${sig_file}" 2>/dev/null; then
      echo "23step install: manifest signature verification failed (missing signed manifest at ${API_BASE}/dist/manifest.json.sig)" >&2
      echo "Install via native signed packages instead: brew install 23step/tap/23step (macOS/Linux) or our signed APT/RPM repos (https://23step.com/getting-started)." >&2
      echo "(For local unsigned dev builds only, set STEP23_ALLOW_UNSIGNED_CLI=1.)" >&2
      exit 1
    fi
  fi
  if ! command -v python3 >/dev/null 2>&1; then
    echo "23step install: python3 is required to verify the Ed25519 manifest signature" >&2
    echo "Install via native signed packages instead: brew install 23step/tap/23step or our signed APT/RPM repos." >&2
    exit 1
  fi
  if ! STEP23_VERIFY_PUBKEY="${MANIFEST_PUBKEY}" STEP23_VERIFY_MAN="${man_file}" STEP23_VERIFY_SIG="${sig_file}" STEP23_VERIFY_ASSET="${asset_name}" STEP23_VERIFY_SHA="${expected_sha}" python3 - <<'PY'
import base64, hashlib, json, os, re, sys

P = (1 << 255) - 19
L = (1 << 252) + 27742317777372353535851937790883648493
D = (-121665 * pow(121666, P - 2, P)) % P
I_CONST = pow(2, (P - 1) // 4, P)
BY = (4 * pow(5, P - 2, P)) % P
BX = 15112221349535400772501151409588531511454012693041857206046113283949847762202
G = (BX % P, BY % P, 1, (BX * BY) % P)

def add(p1, p2):
    x1, y1, z1, t1 = p1
    x2, y2, z2, t2 = p2
    a = ((y1 - x1) * (y2 - x2)) % P
    b = ((y1 + x1) * (y2 + x2)) % P
    c = (2 * t1 * t2 * D) % P
    d = (2 * z1 * z2) % P
    e, f, g, h = (b - a) % P, (d - c) % P, (d + c) % P, (b + a) % P
    return ((e * f) % P, (g * h) % P, (f * g) % P, (e * h) % P)

def mul(s, pt):
    q = (0, 1, 1, 0)
    while s > 0:
        if s & 1:
            q = add(q, pt)
        pt = add(pt, pt)
        s >>= 1
    return q

def dec(b):
    if len(b) != 32:
        return None
    y = int.from_bytes(b, "little")
    sign = (y >> 255) & 1
    y &= (1 << 255) - 1
    if y >= P:
        return None
    y2 = (y * y) % P
    u = (y2 - 1) % P
    v = (D * y2 + 1) % P
    v3 = (v * v * v) % P
    v7 = (v3 * v3 * v) % P
    x = (u * v3 * pow((u * v7) % P, (P - 5) // 8, P)) % P
    if (v * x * x) % P != u:
        x = (x * I_CONST) % P
        if (v * x * x) % P != u:
            return None
    if x == 0 and sign:
        return None
    if (x & 1) != sign:
        x = P - x
    return (x, y, 1, (x * y) % P)

def verify(pub, msg, sig):
    a_pt = dec(pub)
    r_pt = dec(sig[:32])
    s = int.from_bytes(sig[32:], "little")
    if a_pt is None or r_pt is None or s >= L:
        return False
    h = int.from_bytes(hashlib.sha512(sig[:32] + pub + msg).digest(), "little") % L
    lhs = mul(s, G)
    rhs = add(r_pt, mul(h, a_pt))
    return (lhs[0] * rhs[2] - rhs[0] * lhs[2]) % P == 0 and (lhs[1] * rhs[2] - rhs[1] * lhs[2]) % P == 0

def parse_tokens(raw, want_len):
    out = []
    for tok in re.split(r"[\s,;]+", raw.strip()):
        if not tok:
            continue
        if len(tok) == want_len * 2 and re.fullmatch(r"[0-9a-fA-F]+", tok):
            out.append(bytes.fromhex(tok))
            continue
        try:
            b = base64.b64decode(tok, validate=True)
            if len(b) == want_len:
                out.append(b)
        except Exception:
            pass
    return out

man_bytes = open(os.environ["STEP23_VERIFY_MAN"], "rb").read()
sig_text = open(os.environ["STEP23_VERIFY_SIG"], "r", encoding="utf-8", errors="replace").read()
pubs = parse_tokens(os.environ["STEP23_VERIFY_PUBKEY"], 32)
sigs = parse_tokens(sig_text, 64)
if not pubs or not sigs or not any(verify(pk, man_bytes, sg) for pk in pubs for sg in sigs):
    sys.stderr.write("23step install: manifest signature verification failed (invalid Ed25519 signature)\n")
    sys.exit(1)

doc = json.loads(man_bytes.decode("utf-8"))
asset = os.environ["STEP23_VERIFY_ASSET"]
want_sha = os.environ["STEP23_VERIFY_SHA"].strip().lower()
meta = (doc.get("assets") or {}).get(asset)
if not isinstance(meta, dict) or str(meta.get("sha256") or "").strip().lower() != want_sha:
    sys.stderr.write(f"23step install: signed manifest sha256 mismatch for {asset}\n")
    sys.exit(1)
PY
  then
    exit 1
  fi
  manifest_verified=1
}

fetch_verified() {
  remote_path="$1"
  out_file="$2"
  allow_unsigned="${3:-0}"
  sum_file="${work_dir}/check.sha256"
  curl -fsSL "${API_BASE}${remote_path}" -o "${out_file}"
  curl -fsSL "${API_BASE}${remote_path}.sha256" -o "${sum_file}"
  expected=$(awk 'NR==1 { print $1 }' "${sum_file}")
  actual=$(${hash_cmd} "${out_file}" | awk '{ print $1 }')
  if [ -z "${expected}" ] || [ "${expected}" != "${actual}" ]; then
    echo "checksum mismatch for ${remote_path}" >&2
    exit 1
  fi
  verify_signed_manifest_asset "${remote_path#/dist/}" "${expected}" "${allow_unsigned}"
}

verify_macos_codesign_bin() {
  bin_path="$1"
  bin_label="$2"
  case "${plat}" in
    darwin-*) ;;
    *) return 0 ;;
  esac
  if [ "${STEP23_ALLOW_UNSIGNED_CLI:-0}" = "1" ]; then
    return 0
  fi
  is_dev_id_signed=0
  if command -v codesign >/dev/null 2>&1; then
    cs_info=$(codesign -dvv "${bin_path}" 2>&1 || true)
    if printf '%s\n' "${cs_info}" | grep -q '^Authority=Developer ID Application:' && ! printf '%s\n' "${cs_info}" | grep -qi 'Signature=adhoc'; then
      team_ok=1
      if [ -n "${APPLE_TEAM_ID}" ] && ! printf '%s\n' "${cs_info}" | grep -q "^TeamIdentifier=${APPLE_TEAM_ID}\$"; then
        team_ok=0
      fi
      if [ "${team_ok}" = "1" ] && codesign --verify --strict "${bin_path}" >/dev/null 2>&1; then
        is_dev_id_signed=1
      fi
    fi
  fi
  if [ "${is_dev_id_signed}" != "1" ]; then
    echo "23step install: refusing to install unsigned or ad-hoc macOS binary (${bin_label})" >&2
    echo "Install the signed & notarized release via: brew install 23step/tap/23step" >&2
    echo "(For local unsigned dev builds only, set STEP23_ALLOW_UNSIGNED_CLI=1.)" >&2
    exit 1
  fi
}

install_atomic_bin() {
  src_file="$1"
  dest_file="$2"
  staged="${dest_file}.tmp.$$"
  cp "${src_file}" "${staged}"
  chmod 755 "${staged}"
  mv -f "${staged}" "${dest_file}"
}

# 1. Install 23step CLI / capture daemon.
tmp_bin="${work_dir}/23step"
fetch_verified "${dist_path}" "${tmp_bin}" "${STEP23_ALLOW_UNSIGNED_CLI:-0}"
verify_macos_codesign_bin "${tmp_bin}" "23step"
dest="${dest_dir}/23step"
install_atomic_bin "${tmp_bin}" "${dest}"
echo "Installed ${dest}"

# 2. Install 23step-mcp when published (or explicitly requested).
if [ "${install_mcp}" != "0" ]; then
  mcp_sum_probe="${work_dir}/mcp.sha256"
  if curl -fsSL "${API_BASE}${mcp_dist_path}.sha256" -o "${mcp_sum_probe}" 2>/dev/null; then
    tmp_mcp="${work_dir}/23step-mcp"
    fetch_verified "${mcp_dist_path}" "${tmp_mcp}" "${STEP23_ALLOW_UNSIGNED_CLI:-0}"
    verify_macos_codesign_bin "${tmp_mcp}" "23step-mcp"
    mcp_dest="${dest_dir}/23step-mcp"
    install_atomic_bin "${tmp_mcp}" "${mcp_dest}"
    echo "Installed ${mcp_dest}"
  elif [ "${install_mcp}" = "1" ]; then
    echo "23step-mcp is not available at ${API_BASE}${mcp_dist_path}" >&2
    exit 1
  fi
fi

# 3. Optionally install 23step Overlay desktop app (--overlay or STEP23_INSTALL_OVERLAY=1).
if [ "${install_overlay}" = "1" ]; then
  case "${plat}" in
    darwin-*)
      tmp_zip="${work_dir}/overlay.zip"
      fetch_verified "${overlay_dist_path}" "${tmp_zip}" "${STEP23_ALLOW_UNSIGNED_OVERLAY:-0}"
      apps_dir="${STEP23_APPLICATIONS_DIR:-${HOME}/Applications}"
      mkdir -p "${apps_dir}"
      stage_app_dir="${work_dir}/app-stage"
      mkdir -p "${stage_app_dir}"
      if command -v ditto >/dev/null 2>&1; then
        ditto -x -k "${tmp_zip}" "${stage_app_dir}"
      else
        unzip -q "${tmp_zip}" -d "${stage_app_dir}"
      fi
      staged_app="${stage_app_dir}/23step Overlay.app"
      is_dev_id_signed=0
      if command -v codesign >/dev/null 2>&1; then
        cs_info=$(codesign -dvv "${staged_app}" 2>&1 || true)
        if printf '%s\n' "${cs_info}" | grep -q '^Authority=Developer ID Application:' && ! printf '%s\n' "${cs_info}" | grep -qi 'Signature=adhoc'; then
          team_ok=1
          if [ -n "${APPLE_TEAM_ID}" ] && ! printf '%s\n' "${cs_info}" | grep -q "^TeamIdentifier=${APPLE_TEAM_ID}\$"; then
            team_ok=0
          fi
          if [ "${team_ok}" = "1" ] && codesign --verify --deep --strict "${staged_app}" >/dev/null 2>&1; then
            if [ ! -x /usr/sbin/spctl ] || /usr/sbin/spctl --assess --type execute "${staged_app}" >/dev/null 2>&1; then
              is_dev_id_signed=1
            fi
          fi
        fi
      fi
      if [ "${is_dev_id_signed}" != "1" ] && [ "${STEP23_ALLOW_UNSIGNED_OVERLAY:-0}" != "1" ]; then
        echo "23step install: refusing to install unsigned or ad-hoc macOS overlay bundle (${staged_app})" >&2
        echo "Install the signed & notarized release via: brew install --cask 23step/tap/23step-overlay" >&2
        echo "(For local unsigned dev builds only, set STEP23_ALLOW_UNSIGNED_OVERLAY=1.)" >&2
        exit 1
      fi
      app_dest="${apps_dir}/23step Overlay.app"
      if [ "${STEP23_NO_LAUNCH_OVERLAY:-0}" != "1" ] && command -v pgrep >/dev/null 2>&1 && pgrep -x "23step Overlay" >/dev/null 2>&1; then
        pkill -TERM -x "23step Overlay" >/dev/null 2>&1 || true
        i=0
        while [ "${i}" -lt 30 ] && pgrep -x "23step Overlay" >/dev/null 2>&1; do
          sleep 0.1
          i=$((i + 1))
        done
      fi
      rm -rf "${app_dest}.old"
      if [ -d "${app_dest}" ]; then
        mv "${app_dest}" "${app_dest}.old"
      fi
      mv "${staged_app}" "${app_dest}"
      rm -rf "${app_dest}.old"
      echo "Installed ${app_dest}"
      if [ "${STEP23_NO_LAUNCH_OVERLAY:-0}" != "1" ] && command -v open >/dev/null 2>&1; then
        env -u ELECTRON_RUN_AS_NODE open -g "${app_dest}" 2>/dev/null || true
      fi
      ;;
    linux-*)
      tmp_tgz="${work_dir}/overlay.tar.gz"
      fetch_verified "${overlay_dist_path}" "${tmp_tgz}" "${STEP23_ALLOW_UNSIGNED_OVERLAY:-0}"
      opt_root="${HOME}/.local/opt"
      mkdir -p "${opt_root}"
      stage_opt="${work_dir}/opt-stage"
      mkdir -p "${stage_opt}"
      tar -xzf "${tmp_tgz}" -C "${stage_opt}"
      overlay_dir="${opt_root}/23step-overlay"
      rm -rf "${overlay_dir}.old"
      if [ -d "${overlay_dir}" ]; then
        mv "${overlay_dir}" "${overlay_dir}.old"
      fi
      mv "${stage_opt}/23step-overlay" "${overlay_dir}"
      rm -rf "${overlay_dir}.old"
      ln -sf "${overlay_dir}/23step-overlay" "${dest_dir}/23step-overlay"
      echo "Installed ${overlay_dir} (linked ${dest_dir}/23step-overlay)"
      ;;
  esac
fi

echo "Next: export PATH=\"\$HOME/.local/bin:\$PATH\""
echo "Sign in via OAuth 2.1: 23step login"
echo "Verify installation:   23step doctor"
echo "Auto-update is enabled (manual check: 23step update --api ${API_BASE})."
