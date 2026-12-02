"""Canonical paths for the 23step hook entrypoint and hooks directory."""
import os

_ENTRYPOINT_SCRIPT_PATH = ""


def set_entrypoint_script_path(path: str) -> None:
    """Register the executable step23_otel.py path for worker self-invocations."""
    global _ENTRYPOINT_SCRIPT_PATH
    if path:
        _ENTRYPOINT_SCRIPT_PATH = os.path.abspath(path)


def entrypoint_script_path() -> str:
    """Return the absolute path to the step23_otel.py entrypoint script."""
    if _ENTRYPOINT_SCRIPT_PATH:
        return _ENTRYPOINT_SCRIPT_PATH
    # Default: <hooks_dir>/step23/core/paths.py -> <hooks_dir>/step23_otel.py
    pkg_parent = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
    return os.path.join(pkg_parent, "step23_otel.py")


def hooks_dir() -> str:
    """Return the directory containing step23_otel.py (typically .agents/hooks)."""
    return os.path.dirname(entrypoint_script_path())


def repo_root_dir() -> str:
    """Return the repository root two levels above .agents/hooks."""
    return os.path.abspath(os.path.join(hooks_dir(), "..", ".."))
