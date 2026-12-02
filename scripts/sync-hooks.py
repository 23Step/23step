#!/usr/bin/env python3
"""Sync coding-agent hook sources into Go embed assets, tarballs, or standalone bundles.

Usage:
  python3 -B scripts/sync-hooks.py
      Sync `.agents/hooks/step23_otel.py`, `.agents/hooks/step23/**/*.py`,
      `.cursor/hooks/step23_otel.py`, and `integrations/grokbot/23step-grokbot-turn`
      into `cli/internal/hooksinstall/embedded/` (removing stale files).

  python3 -B scripts/sync-hooks.py --check
      Verify `cli/internal/hooksinstall/embedded/` matches repo sources with zero drift.

  python3 -B scripts/sync-hooks.py --tar-out dist/step23-hooks.tar.gz
      Write a deterministic tar.gz archive containing `step23_otel.py` and `step23/`.

  python3 -B scripts/sync-hooks.py --bundle-out dist/step23_otel.py
      Write a deterministic, zero-dependency single-file UTF-8 Python bundle of
      `step23_otel.py` + `step23/` (for single-file fallback distribution).
"""
import argparse
import gzip
import io
import json
import os
from pathlib import Path
import shutil
import stat
import sys
import tarfile

sys.dont_write_bytecode = True

REPO_ROOT = Path(__file__).resolve().parent.parent
AGENTS_HOOKS_DIR = REPO_ROOT / ".agents" / "hooks"
AGENTS_ENTRY = AGENTS_HOOKS_DIR / "step23_otel.py"
STEP23_PKG_DIR = AGENTS_HOOKS_DIR / "step23"
CURSOR_ENTRY = REPO_ROOT / ".cursor" / "hooks" / "step23_otel.py"
GROKBOT_ENTRY = REPO_ROOT / "integrations" / "grokbot" / "23step-grokbot-turn"
EMBEDDED_DIR = REPO_ROOT / "cli" / "internal" / "hooksinstall" / "embedded"


def collect_step23_package_files() -> list:
    """Return sorted (posix_rel_path, abs_path) for every .py file under .agents/hooks/step23/."""
    if not STEP23_PKG_DIR.is_dir():
        raise FileNotFoundError(f"missing modular package directory: {STEP23_PKG_DIR}")
    files = []
    for root, dirs, filenames in os.walk(STEP23_PKG_DIR):
        dirs[:] = sorted(d for d in dirs if d != "__pycache__" and not d.startswith("."))
        for name in sorted(filenames):
            if name.startswith(".") or not name.endswith(".py"):
                continue
            abs_path = Path(root) / name
            rel_posix = abs_path.relative_to(STEP23_PKG_DIR).as_posix()
            files.append((rel_posix, abs_path))
    files.sort(key=lambda item: item[0])
    if not files:
        raise RuntimeError(f"no Python modules found under {STEP23_PKG_DIR}")
    return files


def desired_embedded_map() -> dict:
    """Return mapping of posix relative path under embedded/ -> raw bytes."""
    mapping = {
        "step23_otel.py": AGENTS_ENTRY.read_bytes(),
        "cursor_step23_otel.py": CURSOR_ENTRY.read_bytes(),
        "23step-grokbot-turn": GROKBOT_ENTRY.read_bytes(),
    }
    for rel_posix, abs_path in collect_step23_package_files():
        mapping[f"step23/{rel_posix}"] = abs_path.read_bytes()
    return mapping


def existing_embedded_map() -> dict:
    """Return mapping of posix relative path currently under embedded/ -> raw bytes."""
    mapping = {}
    if not EMBEDDED_DIR.is_dir():
        return mapping
    for root, dirs, filenames in os.walk(EMBEDDED_DIR):
        dirs[:] = sorted(dirs)
        for name in sorted(filenames):
            abs_path = Path(root) / name
            rel_posix = abs_path.relative_to(EMBEDDED_DIR).as_posix()
            mapping[rel_posix] = abs_path.read_bytes()
    return mapping


def sync_embedded() -> int:
    desired = desired_embedded_map()
    existing = existing_embedded_map()

    written = 0
    removed = 0
    for rel_posix, content in sorted(desired.items()):
        dest = EMBEDDED_DIR / Path(*rel_posix.split("/"))
        if existing.get(rel_posix) != content:
            dest.parent.mkdir(parents=True, exist_ok=True)
            dest.write_bytes(content)
            written += 1

    for rel_posix in sorted(set(existing) - set(desired)):
        stale = EMBEDDED_DIR / Path(*rel_posix.split("/"))
        stale.unlink(missing_ok=True)
        removed += 1

    # Prune empty directories under embedded/step23/ (and any leftover __pycache__).
    if EMBEDDED_DIR.is_dir():
        for root, dirs, filenames in os.walk(EMBEDDED_DIR, topdown=False):
            p = Path(root)
            if p == EMBEDDED_DIR:
                continue
            if p.name == "__pycache__":
                shutil.rmtree(p, ignore_errors=True)
                continue
            try:
                if not any(p.iterdir()):
                    p.rmdir()
            except OSError:
                pass

    print(
        f"Synced {len(desired)} embedded hook files "
        f"({written} updated, {removed} removed) in {EMBEDDED_DIR.relative_to(REPO_ROOT)}"
    )
    return 0


def check_embedded() -> int:
    desired = desired_embedded_map()
    existing = existing_embedded_map()

    missing = sorted(set(desired) - set(existing))
    extra = sorted(set(existing) - set(desired))
    changed = sorted(k for k in set(desired) & set(existing) if desired[k] != existing[k])

    if not missing and not extra and not changed:
        print(f"OK: {len(desired)} embedded hook files match repo sources.")
        return 0

    if missing:
        print("Missing embedded files:", file=sys.stderr)
        for k in missing:
            print(f"  + {k}", file=sys.stderr)
    if extra:
        print("Stale embedded files:", file=sys.stderr)
        for k in extra:
            print(f"  - {k}", file=sys.stderr)
    if changed:
        print("Drifted embedded files:", file=sys.stderr)
        for k in changed:
            print(f"  ~ {k}", file=sys.stderr)
    print("Run `make sync-hooks` to update cli/internal/hooksinstall/embedded/.", file=sys.stderr)
    return 1


def write_deterministic_tar(out_path: Path) -> int:
    out_path.parent.mkdir(parents=True, exist_ok=True)
    entries = [("step23_otel.py", AGENTS_ENTRY.read_bytes(), 0o755)]
    for rel_posix, abs_path in collect_step23_package_files():
        entries.append((f"step23/{rel_posix}", abs_path.read_bytes(), 0o644))

    buf = io.BytesIO()
    with gzip.GzipFile(filename="", mode="wb", fileobj=buf, mtime=0) as gz:
        with tarfile.open(fileobj=gz, mode="w", format=tarfile.PAX_FORMAT) as tf:
            for arcname, data, mode in entries:
                info = tarfile.TarInfo(name=arcname)
                info.size = len(data)
                info.mtime = 0
                info.mode = mode
                info.uid = 0
                info.gid = 0
                info.uname = ""
                info.gname = ""
                tf.addfile(info, io.BytesIO(data))

    out_path.write_bytes(buf.getvalue())
    print(f"Wrote deterministic hook archive ({len(entries)} files, {out_path.stat().st_size} bytes) to {out_path}")
    return 0


def _module_name_for_rel(rel_posix: str) -> tuple:
    """Convert `core/auth.py` -> ('step23.core.auth', False), `core/__init__.py` -> ('step23.core', True)."""
    parts = rel_posix[:-3].split("/")
    if parts[-1] == "__init__":
        mod_parts = parts[:-1]
        return ("step23" if not mod_parts else "step23." + ".".join(mod_parts)), True
    return "step23." + ".".join(parts), False


def write_standalone_bundle(out_path: Path) -> int:
    """Build a deterministic single-file UTF-8 Python bundle containing the full `step23` package."""
    out_path.parent.mkdir(parents=True, exist_ok=True)
    modules = {}
    for rel_posix, abs_path in collect_step23_package_files():
        mod_name, is_pkg = _module_name_for_rel(rel_posix)
        source = abs_path.read_text(encoding="utf-8").replace("\r\n", "\n")
        modules[mod_name] = {
            "rel": f"step23/{rel_posix}",
            "pkg": is_pkg,
            "src": source,
        }

    # Plain UTF-8 JSON (no base64/obfuscation) so the standalone script remains directly inspectable.
    payload_json = json.dumps(modules, sort_keys=True, ensure_ascii=False, indent=2)

    bundle = f'''#!/usr/bin/env python3
"""23step OTLP lifecycle hook — standalone single-file bundle generated by scripts/sync-hooks.py.

This bundle embeds the modular `.agents/hooks/step23/` package as inspectable UTF-8
sources using Python's standard `importlib.abc.MetaPathFinder` with zero external
dependencies and zero runtime temp-file extraction.
"""
import importlib.abc
import importlib.machinery
import json
import os
import sys

sys.dont_write_bytecode = True

_BUNDLE_FILE = os.path.abspath(__file__)
_BUNDLE_DIR = os.path.dirname(_BUNDLE_FILE)

_STEP23_MODULES = json.loads({payload_json!r})


class _Step23BundleLoader(importlib.abc.Loader):
    def __init__(self, fullname: str, entry: dict):
        self._fullname = fullname
        self._entry = entry

    def create_module(self, spec):
        return None

    def exec_module(self, module):
        rel = self._entry["rel"]
        virtual_path = os.path.join(_BUNDLE_DIR, *rel.split("/"))
        module.__file__ = virtual_path
        if self._entry["pkg"]:
            module.__path__ = [os.path.dirname(virtual_path)]
            module.__package__ = self._fullname
        else:
            module.__package__ = self._fullname.rpartition(".")[0]
        code = compile(self._entry["src"], virtual_path, "exec")
        exec(code, module.__dict__)


class _Step23BundleFinder(importlib.abc.MetaPathFinder):
    def find_spec(self, fullname: str, path=None, target=None):
        entry = _STEP23_MODULES.get(fullname)
        if entry is None:
            return None
        virtual_path = os.path.join(_BUNDLE_DIR, *entry["rel"].split("/"))
        spec = importlib.machinery.ModuleSpec(
            name=fullname,
            loader=_Step23BundleLoader(fullname, entry),
            origin=virtual_path,
            is_package=bool(entry["pkg"]),
        )
        if entry["pkg"]:
            spec.submodule_search_locations = [os.path.dirname(virtual_path)]
        return spec


if not any(isinstance(f, _Step23BundleFinder) for f in sys.meta_path):
    sys.meta_path.insert(0, _Step23BundleFinder())

import step23 as _step23  # noqa: E402
from step23.core.paths import set_entrypoint_script_path as _set_entrypoint_script_path  # noqa: E402

_set_entrypoint_script_path(_BUNDLE_FILE)

_DYNAMIC_ATTRS = frozenset({{"_ACTIVE_API_BASE"}})

for _name in dir(_step23):
    if not _name.startswith("__") and _name not in _DYNAMIC_ATTRS:
        globals()[_name] = getattr(_step23, _name)


def __getattr__(name: str):
    if hasattr(_step23, name):
        return getattr(_step23, name)
    raise AttributeError(f"module {{__name__!r}} has no attribute {{name!r}}")


if __name__ == "__main__":
    try:
        raise SystemExit(_step23.main())
    except Exception:
        try:
            sys.stdout.write('{{"decision": "allow"}}\\n')
            sys.stdout.flush()
        except Exception:
            pass
        raise SystemExit(0)
'''
    out_path.write_text(bundle, encoding="utf-8", newline="\n")
    out_path.chmod(out_path.stat().st_mode | stat.S_IXUSR | stat.S_IXGRP | stat.S_IXOTH)
    print(f"Wrote standalone hook bundle ({len(modules)} modules, {out_path.stat().st_size} bytes) to {out_path}")
    return 0


def main(argv=None) -> int:
    parser = argparse.ArgumentParser(description="Sync 23step hooks into Go embed assets, tarballs, or bundles.")
    parser.add_argument("--check", action="store_true", help="Verify embedded hook files match repo sources.")
    parser.add_argument("--tar-out", type=Path, help="Write deterministic tar.gz of step23_otel.py + step23/.")
    parser.add_argument("--bundle-out", type=Path, help="Write standalone single-file Python bundle.")
    args = parser.parse_args(argv)

    ran_output_mode = False
    if args.tar_out is not None:
        rc = write_deterministic_tar(args.tar_out)
        if rc != 0:
            return rc
        ran_output_mode = True
    if args.bundle_out is not None:
        rc = write_standalone_bundle(args.bundle_out)
        if rc != 0:
            return rc
        ran_output_mode = True
    if args.check:
        return check_embedded()
    if ran_output_mode:
        return 0
    return sync_embedded()


if __name__ == "__main__":
    raise SystemExit(main())
