#!/usr/bin/env python3
"""Record a Cursor hook payload on the active 23step and manage the daemon. Fail open.

Thin entrypoint that locates the sibling `.agents/hooks/step23` package (or a
standalone `.agents/hooks/step23_otel.py` bundle) and delegates to
`step23.harnesses.cursor.events`.
"""
import importlib.util
import os
import sys

# Avoid writing __pycache__/*.pyc files into user repositories that commit hooks.
sys.dont_write_bytecode = True

_SCRIPT_PATH = os.path.abspath(__file__)


def _ensure_step23_package():
    """Ensure `step23` is importable from the sibling `.agents/hooks` directory."""
    if "step23" in sys.modules:
        return sys.modules["step23"]

    here = os.path.dirname(_SCRIPT_PATH)
    self_real = os.path.realpath(_SCRIPT_PATH)
    candidate_dirs = [
        os.path.abspath(os.path.join(here, "..", "..", ".agents", "hooks")),
        here,
    ]
    for cdir in candidate_dirs:
        if os.path.isdir(os.path.join(cdir, "step23")):
            if cdir not in sys.path:
                sys.path.insert(0, cdir)
            import step23 as mod

            entry = os.path.join(cdir, "step23_otel.py")
            if os.path.isfile(entry):
                mod.set_entrypoint_script_path(entry)
            return mod

    # Fallback: load standalone single-file `.agents/hooks/step23_otel.py` bundle.
    for cdir in candidate_dirs:
        candidate = os.path.join(cdir, "step23_otel.py")
        if not os.path.isfile(candidate) or os.path.realpath(candidate) == self_real:
            continue
        spec = importlib.util.spec_from_file_location("step23_agent_hook", candidate)
        if spec is None or spec.loader is None:
            continue
        mod = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(mod)
        return mod
    return None


def load_agent_hook():
    return _ensure_step23_package()


_HELPER = None
try:
    _HELPER = _ensure_step23_package()
except Exception:
    _HELPER = None

if _HELPER is not None:
    try:
        from step23.harnesses.cursor import auth as _cursor_auth
        from step23.harnesses.cursor import events as _cursor_events
        from step23.harnesses.cursor import queue as _cursor_queue
    except Exception:
        _cursor_auth = None
        _cursor_events = None
        _cursor_queue = None
else:
    _cursor_auth = None
    _cursor_events = None
    _cursor_queue = None


def otel_hook_bin() -> str:
    return _cursor_events.otel_hook_bin() if _cursor_events is not None else "otel-hook"


def parse_cli_flags(argv: list) -> tuple:
    return _cursor_events.parse_cli_flags(argv) if _cursor_events is not None else (False, "")


def resolve_endpoint_and_key(helper, dev_default: bool = False, cli_api: str = "") -> tuple:
    if _cursor_events is not None:
        return _cursor_events.resolve_endpoint_and_key(helper, dev_default=dev_default, cli_api=cli_api)
    return ("https://dev.23step.com" if dev_default else "https://api.23step.com"), ""


def resolve_key(helper) -> str:
    return _cursor_events.resolve_key(helper) if _cursor_events is not None else ""


def resolve_otel_hostname(helper, payload: dict) -> str:
    return _cursor_events.resolve_otel_hostname(helper, payload) if _cursor_events is not None else ""


def prepare_otel_hook_input(raw: bytes) -> bytes:
    return _cursor_events.prepare_otel_hook_input(raw) if _cursor_events is not None else raw


def _cursor_queue_dir(helper, session_id: str, api_base: str = "") -> str:
    if _cursor_queue is not None:
        return _cursor_queue.cursor_queue_dir(helper, session_id, api_base=api_base)
    return ""


def _try_flock_nb(fh) -> bool:
    return _cursor_queue.try_flock_nb(fh) if _cursor_queue is not None else True


def _flock_blocking(fh) -> bool:
    return _cursor_queue.flock_blocking(fh) if _cursor_queue is not None else True


def _funlock(fh) -> None:
    if _cursor_queue is not None:
        _cursor_queue.funlock(fh)


def _drain_locked_queue_items(queue_dir: str, process_fn=None) -> int:
    if _cursor_queue is not None:
        return _cursor_queue.drain_locked_queue_items(
            queue_dir,
            process_fn=process_fn
            or (lambda raw, argv: process_hook_event(raw, argv, emit_stdout=False, script_path=_SCRIPT_PATH)),
        )
    return 0


def _spawn_cursor_drainer_if_needed(queue_dir: str, script_path: str = "") -> None:
    if _cursor_queue is not None:
        _cursor_queue.spawn_cursor_drainer_if_needed(queue_dir, script_path=script_path or _SCRIPT_PATH)


def _enqueue_cursor_event(queue_dir: str, raw: bytes, argv: list, script_path: str = "") -> bool:
    if _cursor_queue is not None:
        return _cursor_queue.enqueue_cursor_event(queue_dir, raw, argv, script_path=script_path or _SCRIPT_PATH)
    return False


def _emit_default_cursor_json(event_name: str) -> None:
    if _cursor_auth is not None:
        _cursor_auth.emit_default_cursor_json(event_name)


def drain_cursor_queue(queue_dir: str, blocking: bool = False) -> int:
    if _cursor_events is not None:
        return _cursor_events.drain_cursor_queue(queue_dir, blocking=blocking, script_path=_SCRIPT_PATH)
    return 0


def process_hook_event(
    raw: bytes,
    argv: list,
    emit_stdout: bool = True,
    preloaded_helper=None,
    script_path: str = "",
) -> bool:
    if _cursor_events is not None:
        return _cursor_events.process_hook_event(
            raw,
            argv,
            emit_stdout=emit_stdout,
            preloaded_helper=preloaded_helper if preloaded_helper is not None else _HELPER,
            script_path=script_path or _SCRIPT_PATH,
        )
    return False


def main() -> int:
    if _cursor_events is not None:
        return _cursor_events.run_cursor_main(
            argv=sys.argv[1:],
            script_path=_SCRIPT_PATH,
            preloaded_helper=_HELPER,
        )
    return 0


if __name__ == "__main__":
    try:
        raise SystemExit(main())
    except Exception:
        raise SystemExit(0)
