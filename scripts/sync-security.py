#!/usr/bin/env python3
"""Sync canonical Watchtower OSS presets from security/ into cli/pkg/watchtower/presets/."""
import argparse
import pathlib
import shutil
import sys

ROOT = pathlib.Path(__file__).resolve().parent.parent
SRC_POLICIES = ROOT / "security" / "policies" / "presets"
SRC_NETWORK = ROOT / "security" / "network" / "presets"
DST_POLICIES = ROOT / "cli" / "pkg" / "watchtower" / "presets" / "policies"
DST_NETWORK = ROOT / "cli" / "pkg" / "watchtower" / "presets" / "network"


def _collect_yaml(base: pathlib.Path) -> dict[str, bytes]:
    out: dict[str, bytes] = {}
    if not base.exists():
        return out
    for p in sorted(base.rglob("*.yaml")):
        out[p.relative_to(base).as_posix()] = p.read_bytes()
    return out


def sync_dir(src: pathlib.Path, dst: pathlib.Path) -> None:
    expected = _collect_yaml(src)
    dst.mkdir(parents=True, exist_ok=True)
    for rel, data in expected.items():
        target = dst / rel
        target.parent.mkdir(parents=True, exist_ok=True)
        if not target.exists() or target.read_bytes() != data:
            target.write_bytes(data)
    for existing in list(dst.rglob("*.yaml")):
        rel = existing.relative_to(dst).as_posix()
        if rel not in expected:
            existing.unlink()


def check_dir(src: pathlib.Path, dst: pathlib.Path, label: str) -> list[str]:
    errs: list[str] = []
    expected = _collect_yaml(src)
    actual = _collect_yaml(dst)
    for rel in sorted(set(expected) | set(actual)):
        if rel not in actual:
            errs.append(f"{label}: missing embedded preset {rel}")
        elif rel not in expected:
            errs.append(f"{label}: stale embedded preset {rel}")
        elif expected[rel] != actual[rel]:
            errs.append(f"{label}: drift in {rel} (run: make sync-security)")
    return errs


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--check", action="store_true", help="verify embedded presets match security/")
    args = ap.parse_args()
    if args.check:
        errs = check_dir(SRC_POLICIES, DST_POLICIES, "policies") + check_dir(SRC_NETWORK, DST_NETWORK, "network")
        if errs:
            for e in errs:
                print(e, file=sys.stderr)
            return 1
        print("watchtower security presets in sync")
        return 0
    sync_dir(SRC_POLICIES, DST_POLICIES)
    sync_dir(SRC_NETWORK, DST_NETWORK)
    print("synced security/ presets into cli/pkg/watchtower/presets/")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
