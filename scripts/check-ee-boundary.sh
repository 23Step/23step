#!/usr/bin/env bash
# Verifies the AGPL-3.0 vs. Enterprise (server/ee) open-core license boundary:
#   1. Default server builds (./cmd/api, ./cmd/migrate) MUST NOT import server/ee/*.
#   2. Every .go file under server/ee/ MUST carry `//go:build ee` and the Enterprise SPDX header.
#   3. Every *_ee.go / *_ee_test.go file outside server/ee/ MUST carry `//go:build ee` and SPDX header.
set -euo pipefail

REPO_ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
SERVER_DIR="${REPO_ROOT}/server"
SPDX="SPDX-License-Identifier: LicenseRef-23step-Enterprise"

echo "==> Checking default OSS Go dependency closure..."
LEAKS=$(
  cd "${SERVER_DIR}"
  go list -f '{{range .Deps}}{{println .}}{{end}}' ./cmd/api ./cmd/migrate \
    | grep '^github\.com/23Step/23step/server/ee/' || true
)
if [[ -n "${LEAKS}" ]]; then
  echo "ERROR: default AGPL-3.0 build imports proprietary server/ee packages:" >&2
  echo "${LEAKS}" >&2
  exit 1
fi

echo "==> Checking build tags & SPDX headers on Enterprise files..."
python3 - "${SERVER_DIR}" "${SPDX}" <<'PY'
import os, sys

server_dir, spdx = sys.argv[1], sys.argv[2]
errors = []

for root, _, files in os.walk(server_dir):
    for name in sorted(files):
        if not name.endswith(".go"):
            continue
        p = os.path.join(root, name)
        rel = os.path.relpath(p, server_dir)
        in_ee = rel.startswith("ee" + os.sep)
        is_ee_suffix = name.endswith("_ee.go") or name.endswith("_ee_test.go")
        with open(p, "r", encoding="utf-8") as f:
            head = [f.readline() for _ in range(6)]
        first = head[0].strip() if head else ""
        has_spdx = any(spdx in line for line in head)
        if in_ee or is_ee_suffix:
            if first != "//go:build ee":
                errors.append(f"{rel}: expected line 1 '//go:build ee', got {first!r}")
            if not has_spdx:
                errors.append(f"{rel}: missing '{spdx}' header in top 6 lines")
        else:
            if first == "//go:build ee":
                errors.append(f"{rel}: tagged '//go:build ee' but not under server/ee/ or named *_ee.go")
            if first in ("//go:build oss", "//go:build !oss"):
                errors.append(f"{rel}: legacy build tag {first!r} (use '//go:build !ee' or '//go:build ee')")

if errors:
    for e in errors:
        print(f"ERROR: {e}", file=sys.stderr)
    sys.exit(1)
print("OK: Enterprise license & build-tag boundary verified.")
PY
