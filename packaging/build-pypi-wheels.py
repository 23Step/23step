#!/usr/bin/env python3
"""Build PEP 427 binary Python wheels for the 23step Go CLI across Linux, macOS, and Windows.

Each platform wheel embeds the native static `23step` (or `23step.exe`) binary in
`<dist>.data/scripts/` so `pip install 23step`, `pipx install 23step`,
`uv tool install 23step`, and `uvx 23step` expose the native binary with zero
Python wrapper overhead, plus a tiny `step23` importable helper package so
`python -m step23` and `step23.find_23step_bin()` also work.
"""

from __future__ import annotations

import argparse
import base64
import csv
import hashlib
import io
import os
import re
import sys
import zipfile
from pathlib import Path

DIST_NAME = "23step"
PACKAGE_NAME = "step23"
FIXED_ZIP_TIME = (2026, 1, 1, 0, 0, 0)

# Maps "<goos>_<goarch>" -> (wheel_platform_tag_string, binary_filename)
TARGET_MAP: dict[str, tuple[str, str]] = {
    "linux_amd64": (
        "manylinux_2_17_x86_64.manylinux2014_x86_64.musllinux_1_1_x86_64",
        "23step",
    ),
    "linux_arm64": (
        "manylinux_2_17_aarch64.manylinux2014_aarch64.musllinux_1_1_aarch64",
        "23step",
    ),
    "darwin_amd64": ("macosx_10_12_x86_64", "23step"),
    "darwin_arm64": ("macosx_11_0_arm64", "23step"),
    "windows_amd64": ("win_amd64", "23step.exe"),
    "windows_arm64": ("win_arm64", "23step.exe"),
}

_SEMVER_RE = re.compile(
    r"^v?(?P<core>\d+\.\d+\.\d+)"
    r"(?:[-.]?(?P<pre_label>alpha|beta|rc|a|b|dev)[-.]?(?P<pre_num>\d+))?"
    r"(?:\+.*)?$",
    re.IGNORECASE,
)


def normalize_pep440_version(raw: str) -> str:
    """Convert a git tag / semver version (e.g. v0.3.0, v0.3.0-rc.1) to PEP 440."""
    s = raw.strip()
    m = _SEMVER_RE.match(s)
    if not m:
        raise ValueError(f"unsupported release version for PyPI: {raw!r}")
    core = m.group("core")
    label = (m.group("pre_label") or "").lower()
    num = m.group("pre_num")
    if not label:
        return core
    mapped = {
        "alpha": "a",
        "a": "a",
        "beta": "b",
        "b": "b",
        "rc": "rc",
        "dev": ".dev",
    }[label]
    return f"{core}{mapped}{num}"


def _render_init_py(version: str, bin_name: str) -> bytes:
    return f'''"""23step CLI wrapper package (bundles the native `{bin_name}` binary)."""

from __future__ import annotations

import os
import shutil
import sys
import sysconfig

__version__ = {version!r}
_BIN_NAME = {bin_name!r}


def find_23step_bin() -> str:
    """Return the absolute path to the bundled `23step` executable."""
    candidates: list[str] = []

    scripts_dir = sysconfig.get_path("scripts")
    if scripts_dir:
        candidates.append(os.path.join(scripts_dir, _BIN_NAME))

    for base in (sys.prefix, sys.base_prefix):
        if not base:
            continue
        for sub in ("bin", "Scripts"):
            candidates.append(os.path.join(base, sub, _BIN_NAME))

    exe_dir = os.path.dirname(os.path.abspath(sys.executable))
    candidates.append(os.path.join(exe_dir, _BIN_NAME))

    seen: set[str] = set()
    for path in candidates:
        norm = os.path.normpath(path)
        if norm in seen:
            continue
        seen.add(norm)
        if os.path.isfile(norm):
            return norm

    on_path = shutil.which(_BIN_NAME) or shutil.which("23step")
    if on_path:
        return on_path

    raise FileNotFoundError(
        f"Could not locate the bundled {{_BIN_NAME!r}} binary. "
        f"Searched: {{', '.join(candidates)}}"
    )
'''.encode("utf-8")


def _render_main_py() -> bytes:
    return b'''"""Entry point for `python -m step23`."""

from __future__ import annotations

import os
import subprocess
import sys

from . import find_23step_bin


def main() -> None:
    binary = find_23step_bin()
    if os.name == "nt":
        raise SystemExit(subprocess.call([binary, *sys.argv[1:]]))
    os.execv(binary, [binary, *sys.argv[1:]])


if __name__ == "__main__":
    main()
'''


def _render_metadata(version: str, readme_text: str) -> bytes:
    headers = [
        "Metadata-Version: 2.1",
        f"Name: {DIST_NAME}",
        f"Version: {version}",
        "Summary: Open-source local replay server, CLI capture daemon, and OpenTelemetry hooks for AI coding agents",
        "Home-page: https://open.23step.com",
        "Author: 23step",
        "Author-email: hello@23step.com",
        "License: AGPL-3.0-only",
        "Project-URL: Homepage, https://open.23step.com",
        "Project-URL: Repository, https://github.com/23Step/23step",
        "Project-URL: Releases, https://github.com/23Step/23step/releases",
        "Project-URL: Issues, https://github.com/23Step/23step/issues",
        "Keywords: ai,agents,replay,opentelemetry,claude,cursor,codex,gemini,cli",
        "Classifier: Development Status :: 4 - Beta",
        "Classifier: Environment :: Console",
        "Classifier: Intended Audience :: Developers",
        "Classifier: License :: OSI Approved :: GNU Affero General Public License v3 (AGPLv3)",
        "Classifier: Operating System :: MacOS",
        "Classifier: Operating System :: Microsoft :: Windows",
        "Classifier: Operating System :: POSIX :: Linux",
        "Classifier: Programming Language :: Go",
        "Classifier: Programming Language :: Python :: 3",
        "Classifier: Topic :: Software Development :: Debuggers",
        "Classifier: Topic :: Software Development :: Testing",
        "Requires-Python: >=3.8",
        "Description-Content-Type: text/markdown",
    ]
    body = readme_text.strip() + "\n"
    return ("\n".join(headers) + "\n\n" + body).encode("utf-8")


def _render_wheel_file(platform_tag: str) -> bytes:
    lines = [
        "Wheel-Version: 1.0",
        "Generator: 23step-build-pypi-wheels",
        "Root-Is-Purelib: false",
    ]
    for single_plat in platform_tag.split("."):
        lines.append(f"Tag: py3-none-{single_plat}")
    return ("\n".join(lines) + "\n").encode("utf-8")


def _record_hash(data: bytes) -> str:
    digest = hashlib.sha256(data).digest()
    encoded = base64.urlsafe_b64encode(digest).rstrip(b"=").decode("ascii")
    return f"sha256={encoded}"


def build_wheel(
    *,
    version: str,
    target: str,
    binary_path: Path,
    out_dir: Path,
    readme_text: str,
    license_bytes: bytes,
) -> Path:
    if target not in TARGET_MAP:
        raise ValueError(f"unsupported target {target!r}; expected one of {sorted(TARGET_MAP)}")
    if not binary_path.is_file():
        raise FileNotFoundError(f"binary not found for {target}: {binary_path}")

    pep_ver = normalize_pep440_version(version)
    plat_tag, bin_name = TARGET_MAP[target]
    wheel_name = f"{DIST_NAME}-{pep_ver}-py3-none-{plat_tag}.whl"
    wheel_path = out_dir / wheel_name
    out_dir.mkdir(parents=True, exist_ok=True)

    dist_info = f"{DIST_NAME}-{pep_ver}.dist-info"
    data_dir = f"{DIST_NAME}-{pep_ver}.data"

    # (archive_path, bytes, unix_mode)
    entries: list[tuple[str, bytes, int]] = [
        (f"{PACKAGE_NAME}/__init__.py", _render_init_py(pep_ver, bin_name), 0o644),
        (f"{PACKAGE_NAME}/__main__.py", _render_main_py(), 0o644),
        (f"{data_dir}/scripts/{bin_name}", binary_path.read_bytes(), 0o755),
        (f"{dist_info}/LICENSE", license_bytes, 0o644),
        (f"{dist_info}/METADATA", _render_metadata(pep_ver, readme_text), 0o644),
        (f"{dist_info}/WHEEL", _render_wheel_file(plat_tag), 0o644),
    ]
    entries.sort(key=lambda item: item[0])

    record_buf = io.StringIO()
    writer = csv.writer(record_buf, lineterminator="\n")
    for arc_name, payload, _ in entries:
        writer.writerow([arc_name, _record_hash(payload), str(len(payload))])
    record_path = f"{dist_info}/RECORD"
    writer.writerow([record_path, "", ""])
    record_bytes = record_buf.getvalue().encode("utf-8")

    with zipfile.ZipFile(wheel_path, "w", compression=zipfile.ZIP_DEFLATED, compresslevel=9) as zf:
        for arc_name, payload, mode in entries:
            zi = zipfile.ZipInfo(arc_name, date_time=FIXED_ZIP_TIME)
            zi.compress_type = zipfile.ZIP_DEFLATED
            zi.external_attr = (0o100000 | mode) << 16
            zf.writestr(zi, payload)
        zi = zipfile.ZipInfo(record_path, date_time=FIXED_ZIP_TIME)
        zi.compress_type = zipfile.ZIP_DEFLATED
        zi.external_attr = (0o100000 | 0o644) << 16
        zf.writestr(zi, record_bytes)

    return wheel_path


def discover_binaries(bin_dir: Path) -> dict[str, Path]:
    found: dict[str, Path] = {}
    for target, (_, bin_name) in TARGET_MAP.items():
        goos, goarch = target.split("_", 1)
        ext = ".exe" if goos == "windows" else ""
        candidates = [
            bin_dir / f"23step-{goos}-{goarch}{ext}",
            bin_dir / f"{goos}_{goarch}" / bin_name,
            bin_dir / f"23step_{goos}_{goarch}" / bin_name,
        ]
        for cand in candidates:
            if cand.is_file():
                found[target] = cand
                break
    return found


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="Build 23step binary PyPI wheels")
    parser.add_argument("--version", required=True, help="Release version or tag (e.g. v0.3.0)")
    parser.add_argument("--bin-dir", required=True, type=Path, help="Directory containing compiled binaries")
    parser.add_argument("--out-dir", required=True, type=Path, help="Output directory for .whl files")
    parser.add_argument("--readme", type=Path, default=Path("README.md"), help="Path to README.md")
    parser.add_argument("--license", type=Path, default=Path("LICENSE"), help="Path to LICENSE")
    parser.add_argument(
        "--targets",
        nargs="*",
        choices=sorted(TARGET_MAP.keys()),
        help="Optional subset of targets to build (default: all discovered)",
    )
    parser.add_argument(
        "--require-all",
        action="store_true",
        help="Fail if any of the 6 standard platform binaries is missing",
    )
    args = parser.parse_args(argv)

    discovered = discover_binaries(args.bin_dir)
    targets = args.targets or sorted(TARGET_MAP.keys()) if args.require_all else (args.targets or sorted(discovered.keys()))
    if not targets:
        print(f"ERROR: no compiled 23step binaries found in {args.bin_dir}", file=sys.stderr)
        return 1

    missing = [t for t in targets if t not in discovered]
    if missing:
        print(f"ERROR: missing compiled binaries for targets: {', '.join(missing)}", file=sys.stderr)
        return 1

    readme_text = args.readme.read_text(encoding="utf-8") if args.readme.is_file() else "# 23step\n"
    license_bytes = args.license.read_bytes() if args.license.is_file() else b"AGPL-3.0-only\n"

    for target in targets:
        whl = build_wheel(
            version=args.version,
            target=target,
            binary_path=discovered[target],
            out_dir=args.out_dir,
            readme_text=readme_text,
            license_bytes=license_bytes,
        )
        print(f"Built {whl} ({whl.stat().st_size:,} bytes)")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
