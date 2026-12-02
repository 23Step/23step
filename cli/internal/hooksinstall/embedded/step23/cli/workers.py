"""Detached background worker mode dispatch (--watch-*, --fetch-feedback, --flush-otel-batch)."""
from step23.core.feedback import run_feedback_fetch_worker
from step23.core.otlp import run_otel_batch_flusher
from step23.core.subagents import watch_bg_loop
from step23.core.watcher import watch_turn_loop


def _dispatch_worker_mode(argv: list):
    """Run detached background worker modes (--watch-*, --fetch-feedback, --flush-otel-batch)."""
    if len(argv) >= 2 and argv[0] in ("--watch-bg-task", "--watch-subagent"):
        return watch_bg_loop(argv[0], argv[1])
    if len(argv) >= 2 and argv[0] == "--watch-turn":
        return watch_turn_loop(argv[1])
    if len(argv) >= 2 and argv[0] == "--fetch-feedback":
        return run_feedback_fetch_worker(argv[1])
    if len(argv) >= 2 and argv[0] == "--flush-otel-batch":
        return run_otel_batch_flusher(argv[1])
    return None
