"""Unit and subprocess tests for the GitHub Copilot CLI hook adapter."""
import gzip
import http.server
import json
import os
import pathlib
import subprocess
import sys
import tempfile
import threading
import unittest

REPO_ROOT = pathlib.Path(__file__).resolve().parents[2]
HOOKS_DIR = REPO_ROOT / ".agents" / "hooks"
ENTRYPOINT = HOOKS_DIR / "step23_otel.py"

if str(HOOKS_DIR) not in sys.path:
    sys.path.insert(0, str(HOOKS_DIR))

from step23.cli.main import _extract_event_flag, _last_positional_arg
from step23.core.spans import build_spans
from step23.harnesses import (
    can_inject_feedback,
    can_inject_step_link,
    detect_harness,
    stdout_for_event,
)
from step23.harnesses.copilot import (
    is_copilot_payload,
    normalize_copilot_event_and_payload,
)
from step23.harnesses.gemini import is_gemini_cli_payload


class CopilotAdapterTest(unittest.TestCase):
    def test_detection_and_gemini_exclusion(self):
        for flag in ("--copilot", "--github-copilot", "--copilot-cli"):
            self.assertEqual(detect_harness({}, [flag]), "copilot")
            self.assertFalse(is_gemini_cli_payload({"hook_event_name": "SessionStart"}, [flag]))
        self.assertEqual(
            detect_harness({"transcriptPath": "/home/dev/.copilot/sessions/abc.jsonl"}, []),
            "copilot",
        )
        self.assertEqual(detect_harness({"source": "copilot-cli"}, []), "copilot")
        self.assertEqual(detect_harness({"hookEventName": "userPromptSubmitted"}, []), "copilot")
        self.assertTrue(is_copilot_payload("agentStop", {}, []))
        self.assertTrue(is_copilot_payload("errorOccurred", {}, []))

    def test_event_flag_and_positional_parsing(self):
        self.assertEqual(_extract_event_flag(["--copilot", "--event", "preToolUse"]), "preToolUse")
        self.assertEqual(_extract_event_flag(["--copilot", "--event=postToolUse"]), "postToolUse")
        self.assertEqual(
            _last_positional_arg(["--copilot", "--api", "https://api.23step.com"]),
            "",
        )
        self.assertEqual(
            _last_positional_arg(["--copilot", "--api", "https://api.23step.com", "agentStop"]),
            "agentStop",
        )

    def test_normalize_tool_args_and_result(self):
        ev, norm = normalize_copilot_event_and_payload(
            "preToolUse",
            {
                "sessionId": "sess-1",
                "timestamp": 1765000000000,
                "toolName": "bash",
                "toolArgs": '{"command": "npm test"}',
            },
        )
        self.assertEqual(ev, "PreToolUse")
        self.assertEqual(norm["hookEventName"], "PreToolUse")
        self.assertEqual(norm["tool_input"], {"command": "npm test"})
        self.assertTrue(norm["timestamp"].endswith("Z"))

        # Malformed JSON string falls back safely to raw string.
        _, bad = normalize_copilot_event_and_payload("preToolUse", {"toolArgs": "{not-json"})
        self.assertEqual(bad["tool_input"], "{not-json")

        # Structured toolResult object (success vs failure).
        ev_ok, ok = normalize_copilot_event_and_payload(
            "postToolUse",
            {
                "toolName": "bash",
                "toolResult": {"resultType": "success", "textResultForLlm": "12 passed"},
            },
        )
        self.assertEqual(ev_ok, "PostToolUse")
        self.assertEqual(ok["toolResponse"], "12 passed")
        self.assertNotIn("error", ok)

        _, fail = normalize_copilot_event_and_payload(
            "postToolUse",
            {
                "toolName": "bash",
                "toolResult": {"resultType": "failure", "textResultForLlm": "exit 1"},
            },
        )
        self.assertEqual(fail["toolResponse"], "exit 1")
        self.assertEqual(fail["error"], "exit 1")

        # Plain string toolResult.
        _, plain = normalize_copilot_event_and_payload("postToolUse", {"toolResult": "done"})
        self.assertEqual(plain["toolResponse"], "done")

    def test_normalize_error_and_session_end(self):
        ev, err_pl = normalize_copilot_event_and_payload(
            "errorOccurred",
            {"error": {"name": "RateLimitError", "message": "429 too many requests"}},
        )
        self.assertEqual(ev, "ErrorOccurred")
        self.assertEqual(err_pl["error"], "RateLimitError: 429 too many requests")

        spans = build_spans(
            err_pl,
            "ErrorOccurred",
            "copilot-agent-s1",
            "s1",
            "run-1",
            default_harness="copilot",
        )
        self.assertEqual(len(spans), 1)
        attrs = {kv["key"]: kv["value"]["stringValue"] for kv in spans[0]["attributes"]}
        self.assertEqual(attrs["gen_ai.client.name"], "copilot")
        self.assertEqual(attrs["gen_ai.client.hook.event"], "ErrorOccurred")
        self.assertEqual(attrs["gen_ai.client.status"], "error")
        self.assertEqual(attrs["gen_ai.client.error"], "RateLimitError: 429 too many requests")

        _, end_ok = normalize_copilot_event_and_payload("sessionEnd", {"reason": "complete"})
        self.assertNotIn("status", end_ok)
        _, end_abort = normalize_copilot_event_and_payload("sessionEnd", {"reason": "abort"})
        self.assertEqual(end_abort["status"], "USER_CANCELED")
        _, end_err = normalize_copilot_event_and_payload("sessionEnd", {"reason": "timeout"})
        self.assertEqual(end_err["status"], "error")

    def test_stdout_and_injection_contract(self):
        self.assertTrue(can_inject_step_link("UserPromptSubmit", {}, harness="copilot", argv=["--copilot", "--step-link"]))
        self.assertTrue(can_inject_feedback("UserPromptSubmit", {}, harness="copilot", argv=["--copilot"]))
        self.assertTrue(can_inject_feedback("PostToolUse", {}, harness="copilot", argv=["--copilot"]))
        self.assertFalse(can_inject_feedback("PreToolUse", {}, harness="copilot", argv=["--copilot"]))

        self.assertEqual(
            json.loads(stdout_for_event("PostToolUse", {}, ["--copilot"], "Please run lint", harness="copilot")),
            {"additionalContext": "Please run lint"},
        )
        # preToolUse never injects additionalContext (permission gate stays safe).
        self.assertEqual(
            json.loads(stdout_for_event("PreToolUse", {}, ["--copilot"], "ignored", harness="copilot")),
            {},
        )
        self.assertEqual(
            json.loads(stdout_for_event("SessionStart", {}, ["--copilot"], "", harness="copilot")),
            {},
        )

    def test_end_to_end_lifecycle_and_feedback(self):
        received_traces = []
        finalized = []
        feedback_seq = {"val": 0}

        class Handler(http.server.BaseHTTPRequestHandler):
            def log_message(self, format, *args):
                return

            def do_POST(self):
                length = int(self.headers.get("Content-Length") or "0")
                raw = self.rfile.read(length)
                if "gzip" in (self.headers.get("Content-Encoding") or "").lower() or raw[:2] == b"\x1f\x8b":
                    raw = gzip.decompress(raw)
                body = json.loads(raw.decode("utf-8") or "{}")
                if self.path == "/v1/traces":
                    received_traces.append(body)
                    self.send_response(200)
                    self.send_header("Content-Type", "application/json")
                    self.send_header("X-Step23-Run-Id", "run-copilot-1")
                    self.send_header("X-Step23-Feedback-Seq", str(feedback_seq["val"]))
                    self.end_headers()
                    self.wfile.write(b'{"partialSuccess":{}}')
                    return
                if self.path.endswith("/finalize"):
                    finalized.append(body)
                    self.send_response(200)
                    self.send_header("Content-Type", "application/json")
                    self.end_headers()
                    self.wfile.write(b'{"ok":true}')
                    return
                self.send_response(200)
                self.end_headers()
                self.wfile.write(b"{}")

            def do_GET(self):
                if "/feedback" in self.path:
                    self.send_response(200)
                    self.send_header("Content-Type", "application/json")
                    self.end_headers()
                    resp = {
                        "feedback_seq": feedback_seq["val"],
                        "items": [
                            {"id": "fb-1", "author": "reviewer", "comment": "Add a unit test"}
                        ]
                        if feedback_seq["val"] > 0
                        else [],
                    }
                    self.wfile.write(json.dumps(resp).encode("utf-8"))
                    return
                self.send_response(404)
                self.end_headers()

        srv = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        port = srv.server_address[1]
        t = threading.Thread(target=srv.serve_forever, daemon=True)
        t.start()
        try:
            with tempfile.TemporaryDirectory() as tmp:
                env = os.environ.copy()
                env["HOME"] = tmp
                env["TMPDIR"] = tmp
                env["STEP23_OTEL_KEY"] = "st_test_copilot_key_1234567890"
                env["STEP23_OTEL_ENDPOINT"] = f"http://127.0.0.1:{port}"
                env["STEP23_API"] = f"http://127.0.0.1:{port}"
                env["STEP23_DISABLE_DAEMON"] = "1"
                env["STEP23_NO_WATCHER"] = "1"
                env["STEP23_FEEDBACK_SEQ_FRESH_SEC"] = "0"

                def run_hook(ev_flag, payload):
                    proc = subprocess.run(
                        [sys.executable, "-B", str(ENTRYPOINT), "--copilot", "--event", ev_flag, "--no-step-link"],
                        input=json.dumps(payload).encode("utf-8"),
                        capture_output=True,
                        env=env,
                        timeout=10,
                        check=False,
                    )
                    self.assertEqual(proc.returncode, 0, msg=proc.stderr.decode("utf-8", errors="replace"))
                    return json.loads(proc.stdout.decode("utf-8").strip() or "{}")

                # Note: stdin deliberately omits hookEventName to verify --event fallback.
                run_hook("sessionStart", {"sessionId": "cp-42", "cwd": tmp, "timestamp": "2026-12-06T22:00:00Z"})
                run_hook("userPromptSubmitted", {"sessionId": "cp-42", "cwd": tmp, "prompt": "Fix the bug", "timestamp": "2026-12-06T22:00:01Z"})
                out_pre = run_hook(
                    "preToolUse",
                    {
                        "sessionId": "cp-42",
                        "cwd": tmp,
                        "toolName": "bash",
                        "toolArgs": '{"command": "pytest -q"}',
                        "timestamp": "2026-12-06T22:00:02Z",
                    },
                )
                self.assertEqual(out_pre, {})

                feedback_seq["val"] = 1
                out_post = run_hook(
                    "postToolUse",
                    {
                        "sessionId": "cp-42",
                        "cwd": tmp,
                        "toolName": "bash",
                        "toolArgs": '{"command": "pytest -q"}',
                        "toolResult": {"resultType": "failure", "textResultForLlm": "1 failed"},
                        "timestamp": "2026-12-06T22:00:03Z",
                    },
                )
                self.assertIn("Add a unit test", out_post.get("additionalContext", ""))

                run_hook(
                    "errorOccurred",
                    {"sessionId": "cp-42", "cwd": tmp, "error": {"message": "tool timeout"}, "timestamp": "2026-12-06T22:00:04Z"},
                )
                run_hook("agentStop", {"sessionId": "cp-42", "cwd": tmp, "stopReason": "complete", "timestamp": "2026-12-06T22:00:05Z"})

                all_spans = []
                for req in received_traces:
                    for rs in req.get("resourceSpans", []):
                        for ss in rs.get("scopeSpans", []):
                            all_spans.extend(ss.get("spans", []))
                span_events = []
                post_attrs = None
                err_attrs = None
                for sp in all_spans:
                    attrs = {kv["key"]: kv["value"].get("stringValue", "") for kv in sp.get("attributes", [])}
                    self.assertEqual(attrs.get("gen_ai.client.name"), "copilot")
                    ev_name = attrs.get("gen_ai.client.hook.event", "")
                    span_events.append(ev_name)
                    if ev_name == "PostToolUse":
                        post_attrs = attrs
                    if ev_name == "ErrorOccurred":
                        err_attrs = attrs

                self.assertIn("UserPromptSubmit", span_events)
                self.assertIn("PreToolUse", span_events)
                self.assertIn("PostToolUse", span_events)
                self.assertIn("ErrorOccurred", span_events)
                self.assertIsNotNone(post_attrs)
                self.assertEqual(post_attrs.get("gen_ai.client.status"), "error")
                self.assertIn("1 failed", post_attrs.get("gen_ai.tool.call.result", ""))
                self.assertIsNotNone(err_attrs)
                self.assertEqual(err_attrs.get("gen_ai.client.status"), "error")
                self.assertEqual(err_attrs.get("gen_ai.client.error"), "tool timeout")
        finally:
            srv.shutdown()
            srv.server_close()


if __name__ == "__main__":
    unittest.main()
