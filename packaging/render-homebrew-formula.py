#!/usr/bin/env python3
"""Render Homebrew Formula/step23.rb (aliased via Aliases/23step) for 23Step/homebrew-tap."""

from __future__ import annotations

import argparse
import hashlib
import os
import re
import sys
from pathlib import Path

REQUIRED_TARGETS = ("darwin_arm64", "darwin_amd64", "linux_arm64", "linux_amd64")


def parse_checksums(path: Path) -> dict[str, str]:
    out: dict[str, str] = {}
    for line in path.read_text(encoding="utf-8").splitlines():
        line = line.strip()
        if not line or line.startswith("#"):
            continue
        parts = line.split()
        if len(parts) < 2:
            continue
        digest = parts[0].lower()
        name = Path(parts[1].lstrip("*")).name
        if re.fullmatch(r"[0-9a-f]{64}", digest):
            out[name] = digest
    return out


def sha256_file(path: Path) -> str:
    h = hashlib.sha256()
    with path.open("rb") as f:
        for chunk in iter(lambda: f.read(1 << 20), b""):
            h.update(chunk)
    return h.hexdigest()


def render_formula(*, version: str, tag: str, repo: str, sha_by_target: dict[str, str]) -> str:
    clean_ver = version.lstrip("v")
    missing = [t for t in REQUIRED_TARGETS if not sha_by_target.get(t)]
    if missing:
        raise ValueError(f"missing sha256 for Homebrew targets: {', '.join(missing)}")

    base = f"https://github.com/{repo}/releases/download/{tag}"

    def archive_url(target: str) -> str:
        return f"{base}/23step_{clean_ver}_{target}.tar.gz"

    return (
        'class Step23 < Formula\n'
        '  desc "Local replay server, capture daemon, and hooks for AI coding agents"\n'
        '  homepage "https://open.23step.com"\n'
        '  license "Apache-2.0"\n\n'
        '  on_macos do\n'
        '    if Hardware::CPU.arm?\n'
        f'      url "{archive_url("darwin_arm64")}"\n'
        f'      sha256 "{sha_by_target["darwin_arm64"]}"\n'
        '    end\n'
        '    if Hardware::CPU.intel?\n'
        f'      url "{archive_url("darwin_amd64")}"\n'
        f'      sha256 "{sha_by_target["darwin_amd64"]}"\n'
        '    end\n'
        '  end\n\n'
        '  on_linux do\n'
        '    if Hardware::CPU.arm? && Hardware::CPU.is_64_bit?\n'
        f'      url "{archive_url("linux_arm64")}"\n'
        f'      sha256 "{sha_by_target["linux_arm64"]}"\n'
        '    end\n'
        '    if Hardware::CPU.intel? && Hardware::CPU.is_64_bit?\n'
        f'      url "{archive_url("linux_amd64")}"\n'
        f'      sha256 "{sha_by_target["linux_amd64"]}"\n'
        '    end\n'
        '  end\n\n'
        '  def install\n'
        '    bin.install "23step"\n'
        '  end\n\n'
        '  test do\n'
        '    assert_match version.to_s, shell_output("#{bin}/23step --version")\n'
        '  end\n'
        'end\n'
    )


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="Render Homebrew Formula/step23.rb + Aliases/23step")
    parser.add_argument("--version", required=True, help="Release semver version (e.g. 0.3.0)")
    parser.add_argument("--tag", help="GitHub release tag (default: v<version>)")
    parser.add_argument("--repo", default="23Step/23step", help="GitHub repository slug")
    parser.add_argument("--checksums", type=Path, help="Path to SHA256SUMS file")
    parser.add_argument("--dist-dir", type=Path, help="Directory containing release tarballs (fallback if no SHA256SUMS)")
    parser.add_argument("--out-dir", required=True, type=Path, help="Output root directory (writes Formula/step23.rb and Aliases/23step)")
    args = parser.parse_args(argv)

    clean_ver = args.version.lstrip("v")
    tag = args.tag or f"v{clean_ver}"

    checksums: dict[str, str] = {}
    if args.checksums and args.checksums.is_file():
        checksums.update(parse_checksums(args.checksums))

    sha_by_target: dict[str, str] = {}
    for target in REQUIRED_TARGETS:
        filename = f"23step_{clean_ver}_{target}.tar.gz"
        if filename in checksums:
            sha_by_target[target] = checksums[filename]
        elif args.dist_dir and (args.dist_dir / filename).is_file():
            sha_by_target[target] = sha256_file(args.dist_dir / filename)

    formula = render_formula(
        version=clean_ver,
        tag=tag,
        repo=args.repo,
        sha_by_target=sha_by_target,
    )

    formula_path = args.out_dir / "Formula" / "step23.rb"
    alias_path = args.out_dir / "Aliases" / "23step"
    formula_path.parent.mkdir(parents=True, exist_ok=True)
    alias_path.parent.mkdir(parents=True, exist_ok=True)
    formula_path.write_text(formula, encoding="utf-8")
    if alias_path.exists() or alias_path.is_symlink():
        alias_path.unlink()
    os.symlink("../Formula/step23.rb", alias_path)

    print(f"Wrote {formula_path} and symlink {alias_path} -> ../Formula/step23.rb")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
