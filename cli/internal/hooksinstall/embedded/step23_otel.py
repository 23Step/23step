#!/usr/bin/env python3
"""23step OTLP lifecycle hook entrypoint for Antigravity, Gemini CLI, Claude Code, Codex, and Cline.

Thin executable shim over the modular `step23` package located beside this file:
  - step23/core/       shared auth, crypto, OTLP export, transcript, daemon/CDP, artifacts, feedback, PR sync, watchers
  - step23/cli/        CLI router, background workers, turn lifecycle, and post-export actions
  - step23/harnesses/  per-harness adapters (gemini/, claude/, codex/, cursor/, cline/)

Fails open: if unauthenticated, suppressed, or the exporter is slow/unreachable,
the process emits the required hook JSON on stdout and exits 0 without blocking
the coding agent.
"""
import os
import sys

# Avoid writing __pycache__/*.pyc files into user repositories that commit hooks.
sys.dont_write_bytecode = True

_HERE = os.path.dirname(os.path.abspath(__file__))
if _HERE not in sys.path:
    sys.path.insert(0, _HERE)

import step23 as _step23  # noqa: E402
from step23.core.paths import set_entrypoint_script_path as _set_entrypoint_script_path  # noqa: E402

_set_entrypoint_script_path(__file__)

_DYNAMIC_ATTRS = frozenset({"_ACTIVE_API_BASE"})

# Re-export public symbols so callers using `import step23_otel` or
# `importlib.util.spec_from_file_location(..., "step23_otel.py")` keep working.
for _name in dir(_step23):
    if not _name.startswith("__") and _name not in _DYNAMIC_ATTRS:
        globals()[_name] = getattr(_step23, _name)


def __getattr__(name: str):
    if hasattr(_step23, name):
        return getattr(_step23, name)
    raise AttributeError(f"module {__name__!r} has no attribute {name!r}")


if __name__ == "__main__":
    try:
        raise SystemExit(_step23.main())
    except Exception:
        try:
            sys.stdout.write('{"decision": "allow"}\n')
            sys.stdout.flush()
        except Exception:
            pass
        raise SystemExit(0)
