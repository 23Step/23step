#!/usr/bin/env python3
"""Tests for the verbatim 23step-grokbot-turn adapter."""
import hashlib
import importlib.machinery
import importlib.util
import json
import os
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
SCRIPT = Path(__file__).resolve().parent / "23step-grokbot-turn"
HELPER = ROOT / ".agents" / "hooks" / "step23_otel.py"
EXAMPLE = Path(__file__).resolve().parent / "grokbot-turn.example.json"


def load(name, path):
    loader = importlib.machinery.SourceFileLoader(name, str(path))
    spec = importlib.util.spec_from_loader(name, loader)
    mod = importlib.util.module_from_spec(spec)
    loader.exec_module(mod)
    return mod


class TurnTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.mod = load("grokbot_turn", SCRIPT)
        cls.helper = load("step23_helper", HELPER)

    def test_defaults_point_to_prod(self):
        self.assertEqual(self.mod.DEFAULT_ENDPOINT, "https://api.23step.com")
        self.assertEqual(self.mod.DEFAULT_KEY_FILE, "~/.config/23step/otel-key")

    def test_redacts_known_shapes_and_the_keys_own_value(self):
        key = "super-secret-otel-value-99"
        fake_pem_hdr = "-----BEGIN " + "PRIVATE KEY-----"
        fake_pem_ftr = "-----END " + "PRIVATE KEY-----"
        fake_stripe = "sk_test_" + "notarealkey0123456789"
        fake_openai = "sk-" + "notarealopenaikey0123456789"
        fake_google = "AIzaSy" + "A1234567890abcdefghijklmnopqrstu"
        fake_ghp = "ghp_" + "a" * 36
        fake_gh_pat = "github_pat_" + "b" * 22
        fake_slack = "xoxb-" + "1234567890-abcdefghij"
        self.mod._EXTRA_SECRETS.append(key)
        try:
            sample = "\n".join([
                f"pem {fake_pem_hdr}\nSECRET\n{fake_pem_ftr} end",
                "Authorization: Bearer st_live_notarealkey0123456789",
                fake_stripe,
                fake_openai,
                fake_google,
                fake_ghp,
                fake_gh_pat,
                fake_slack,
                f"note {key} note",
            ])
            out = self.mod.redact(sample)
        finally:
            self.mod._EXTRA_SECRETS.remove(key)
        for secret in (
            "SECRET",
            "st_live_notarealkey0123456789",
            fake_stripe,
            fake_openai,
            fake_google,
            fake_ghp,
            fake_gh_pat,
            fake_slack,
            key,
        ):
            self.assertNotIn(secret, out)
        self.assertIn("[REDACTED", out)

    def test_truncates_with_head_and_tail(self):
        limit = 100
        text = "H" * 70 + "M" * 500 + "T" * 40
        out = self.mod.truncate(text, limit)
        self.assertLess(len(text), 10000)
        self.assertTrue(out.startswith("H" * int(limit * 0.7)))
        self.assertTrue(out.endswith("T" * (limit - int(limit * 0.7))))
        self.assertIn("truncated", out)
        self.assertNotIn("M" * 40, out)

    def test_timestamp_order_and_tool_pairing(self):
        turn = {
            "prompt": "pair tools",
            "started_at": "2026-11-22T12:00:00.000Z",
            "events": [
                {"kind": "thought", "text": "first"},
                {"kind": "tool_call", "ts": "2026-11-22T11:00:00Z", "tool": "Read", "input": "a.go", "id": "r1"},
                {"kind": "tool_call", "tool": "Shell", "input": {"command": "ls"}},
                {"kind": "tool_call", "tool": "Shell", "input": {"command": "pwd"}},
                {"kind": "tool_result", "tool": "Shell", "ok": True, "output": "here"},
                {"kind": "tool_result", "tool": "Read", "id": "r1", "ok": False, "output": "missing"},
            ],
        }
        events = self.mod.build_payloads(turn, 16000)
        names = [e[0] for e in events]
        self.assertEqual(names[0], "beforeSubmitPrompt")
        self.assertEqual(names[-1], "stop")
        start = events[0][2]
        # Missing ts is previous + 1 ms. The thought has no ts.
        self.assertEqual(events[1][2], start + 1_000_000)
        # The Read call's ts is before the thought, so it is nudged forward 1 ms.
        self.assertEqual(events[2][2], events[1][2] + 1_000_000)
        shell_results = [e for e in events if e[0] == "postToolUse" and e[1]["tool_name"] == "Shell"]
        self.assertEqual(len(shell_results), 1)
        # Latest unanswered Shell call, not the earlier one and not Read.
        self.assertEqual(shell_results[0][1]["tool_input"], {"command": "pwd"})
        self.assertGreaterEqual(shell_results[0][1]["duration_ms"], 0)
        failed = [e for e in events if e[0] == "postToolUseFailure"]
        self.assertEqual(len(failed), 1)
        self.assertEqual(failed[0][1]["tool_use_id"], "r1")

    def test_span_ids_are_stable_for_one_turn_and_differ_across_turns(self):
        env = os.environ.copy()
        env.update({
            "STEP23_HELPER": str(HELPER),
            "STEP23_OTEL_KEY": "super-secret-otel-value-99",
            "STEP23_OTEL_ENDPOINT": "http://127.0.0.1:9",
            "STEP23_HOSTNAME": "test-host",
        })
        first = self._dry(env, EXAMPLE)
        second = self._dry(env, EXAMPLE)
        self.assertEqual(self._span_ids(first), self._span_ids(second))
        self.assertGreaterEqual(len(self._span_ids(first)), 4)
        raw = json.loads(EXAMPLE.read_text())
        raw["started_at"] = "2026-11-22T18:00:00.000Z"
        with tempfile.NamedTemporaryFile("w", suffix=".json", delete=False) as fh:
            json.dump(raw, fh)
            other = Path(fh.name)
        try:
            third = self._dry(env, other)
        finally:
            other.unlink()
        self.assertNotEqual(self._span_ids(first), self._span_ids(third))
        blob = json.dumps(first)
        self.assertNotIn("st_abcdefabcdefabcdef0123456789", blob)
        self.assertNotIn("AIzaSy" + "A1234567890abcdefghijklmnopqrstu", blob)
        self.assertNotIn("super-secret-otel-value-99", blob)
        for block in first:
            for sp in block["spans"]:
                attrs = {a["key"]: a["value"]["stringValue"] for a in sp.get("attributes") or []}
                self.assertEqual(attrs.get("gen_ai.system"), "grok-bot")
                self.assertEqual(attrs.get("gen_ai.provider.name"), "grok-bot")
                self.assertEqual(attrs.get("gen_ai.client.name"), "grok-bot")

    def test_dry_run_sends_nothing(self):
        hits = []

        def serve(sock):
            try:
                conn, _ = sock.accept()
            except OSError:
                return
            hits.append(conn.recv(64))
            conn.close()

        sock = socket.socket()
        sock.bind(("127.0.0.1", 0))
        sock.listen(1)
        port = sock.getsockname()[1]
        thread = threading.Thread(target=serve, args=(sock,), daemon=True)
        thread.start()
        env = os.environ.copy()
        env.update({
            "STEP23_HELPER": str(HELPER),
            "STEP23_OTEL_KEY": "super-secret-otel-value-99",
            "STEP23_OTEL_ENDPOINT": f"http://127.0.0.1:{port}",
            "HOME": tempfile.mkdtemp(),
        })
        proc = subprocess.run(
            [sys.executable, str(SCRIPT), "--dry-run", str(EXAMPLE)],
            env=env, capture_output=True, text=True, timeout=30,
        )
        sock.close()
        thread.join(timeout=2)
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertIn("beforeSubmitPrompt", proc.stdout)
        self.assertEqual(hits, [])
        self.assertNotIn("super-secret-otel-value-99", proc.stdout + proc.stderr)

    def test_live_mode_begin_event_end(self):
        home = tempfile.mkdtemp()
        stub_path = Path(home) / "stub_helper.py"
        stub_path.write_text(STUB)
        env = os.environ.copy()
        env.update({
            "HOME": home,
            "STEP23_HELPER": str(stub_path),
            "STEP23_OTEL_KEY": "super-secret-otel-value-99",
            "STEP23_OTEL_ENDPOINT": "http://127.0.0.1:9",
            "STEP23_SESSION": "live-session",
        })
        begin = {"session_id": "grok-agent-live-session", "prompt": "Check status", "started_at": "2026-11-22T17:40:01.123Z"}
        event1 = {"session_id": "grok-agent-live-session", "prompt": "Check status", "started_at": "2026-11-22T17:40:01.123Z",
                  "events": [{"kind": "tool_call", "tool": "Shell", "input": "ls"}]}
        event2 = {"session_id": "grok-agent-live-session", "prompt": "Check status", "started_at": "2026-11-22T17:40:01.123Z",
                  "events": [{"kind": "tool_result", "tool": "Shell", "ok": True, "output": "a.txt"},
                             {"kind": "tool_call", "tool": "Shell", "input": "pwd"}]}
        end = {"session_id": "grok-agent-live-session", "prompt": "Check status", "started_at": "2026-11-22T17:40:01.123Z",
               "status": "completed", "events": [{"kind": "response", "text": "done"}]}
        env["STEP23_SESSION"] = "grok-agent-live-session"
        state = Path(home) / ".cache" / "23step" / "grokbot-live-grok-agent-live-session.json"
        out = self._run(env, ["--begin", "-"], begin)
        self.assertEqual(out["mode"], "live")
        self.assertEqual(out["run_id"], "run-live-1")
        saved = json.loads(state.read_text())
        self.assertEqual(saved["run_id"], "run-live-1")
        self.assertEqual(saved["idx"], 1)
        out = self._run(env, ["--event", "-"], event1)
        self.assertEqual(out["run_id"], "run-live-1")
        saved = json.loads(state.read_text())
        self.assertEqual(saved["idx"], 2)
        self.assertEqual(saved["n_calls"], 1)
        self.assertEqual(len(saved["open_calls"]), 1)
        out = self._run(env, ["--event", "-"], event2)
        self.assertEqual(out["run_id"], "run-live-1")
        saved = json.loads(state.read_text())
        self.assertEqual(saved["n_calls"], 2)
        # First Shell call was paired and popped; second Shell call got gb-2 (not colliding with gb-1).
        self.assertEqual([c["id"] for c in saved["open_calls"]], ["gb-2"])
        log = Path(home) / "calls.json"
        calls = json.loads(log.read_text())
        post_tool = [c for c in calls if c[0] == "build" and c[1] == "postToolUse"]
        self.assertEqual(len(post_tool), 1)
        self.assertEqual(post_tool[0][2]["tool_use_id"], "gb-1")
        self.assertEqual(post_tool[0][2]["tool_input"], "ls")
        out = self._run(env, ["--end", "-"], end)
        self.assertNotIn("mode", out)
        self.assertFalse(state.exists())
        calls = json.loads(log.read_text())
        # Each invocation is a fresh process, so the log is the --end call only.
        self.assertTrue(any(c[0] == "export" for c in calls))
        self.assertTrue(any(c[0] == "finalize" for c in calls))

    def test_idle_window_session_and_current_json_without_explicit_session_id(self):
        home = tempfile.mkdtemp()
        stub_path = Path(home) / "stub_helper.py"
        stub_path.write_text(STUB)
        key_dir = Path(home) / ".config" / "23step"
        key_dir.mkdir(parents=True, exist_ok=True)
        key_file = key_dir / "otel-key"
        key_file.write_text("super-secret-otel-value-99\n")
        os.chmod(key_file, 0o600)

        env = os.environ.copy()
        for k in ("STEP23_SESSION", "STEP23_OTEL_KEY", "STEP23_STATE_DIR", "STEP23_CURRENT_FILE", "XDG_DATA_HOME"):
            env.pop(k, None)
        env.update({
            "HOME": home,
            "STEP23_HELPER": str(stub_path),
            "STEP23_OTEL_KEY_FILE": str(key_file),
            "STEP23_OTEL_ENDPOINT": "https://dev.23step.com",
            "STEP23_BOT": "Atlas",
            "STEP23_RUN_STUB": "11111111-2222-4333-8444-555555555551",
        })
        cur_path = Path(home) / ".local" / "share" / "23step" / "current.json"

        # Turn 1: omit session_id everywhere; --event and --end also omit prompt and started_at.
        b1 = self._run(env, ["--begin", "-"], {"prompt": "Open dashboard", "started_at": "2026-11-24T12:00:00Z"})
        self.assertTrue(b1["session_id"].startswith("grokbot-atlas-2026-11-24-1"), b1)
        self.assertEqual(b1["run_id"], "11111111-2222-4333-8444-555555555551")
        cur = json.loads(cur_path.read_text())
        self.assertTrue(cur["open"])
        self.assertEqual(cur["run_id"], "11111111-2222-4333-8444-555555555551")
        self.assertEqual(cur["session_id"], b1["session_id"])
        self.assertEqual(cur["api"], "https://dev.23step.com")
        self.assertEqual(cur["key_file"], str(key_file))

        ev_out = self._run(env, ["--event", "-"], {
            "events": [
                {"kind": "tool_call", "tool": "Shell", "input": "echo hi"},
                {"kind": "tool_result", "tool": "Shell", "ok": True, "output": "hi"},
            ],
        })
        self.assertEqual(ev_out["session_id"], b1["session_id"])
        self.assertEqual(ev_out["run_id"], "11111111-2222-4333-8444-555555555551")

        end_out = self._run(env, ["--end", "-"], {"reply": "All set."})
        self.assertEqual(end_out["session_id"], b1["session_id"])
        self.assertEqual(end_out["run_id"], "11111111-2222-4333-8444-555555555551")
        cur_after = json.loads(cur_path.read_text())
        self.assertFalse(cur_after["open"])
        self.assertEqual(cur_after["run_id"], "")
        self.assertEqual(cur_after["last_run_id"], "11111111-2222-4333-8444-555555555551")

        # Turn 2 (< 30 min after Turn 1 ended): reuses session_id and chains previous_run_id.
        cur_after["ended_at"] = "2026-11-24T12:10:00Z"
        cur_after["updated_at"] = "2026-11-24T12:10:00Z"
        cur_path.write_text(json.dumps(cur_after))
        env["STEP23_RUN_STUB"] = "11111111-2222-4333-8444-555555555552"
        b2 = self._run(env, ["--begin", "-"], {"prompt": "Follow up", "started_at": "2026-11-24T12:25:00Z"})
        self.assertEqual(b2["session_id"], b1["session_id"])
        calls = json.loads((Path(home) / "calls.json").read_text())
        exports = [c for c in calls if c[0] == "export"]
        self.assertEqual(exports[0][4], "11111111-2222-4333-8444-555555555551")
        self._run(env, ["--end", "-"], {"reply": "Done 2"})

        # Turn 3 (> 30 min idle): starts grokbot-atlas-2026-11-24-2.
        cur3 = json.loads(cur_path.read_text())
        cur3["ended_at"] = "2026-11-24T12:26:00Z"
        cur3["updated_at"] = "2026-11-24T12:26:00Z"
        cur_path.write_text(json.dumps(cur3))
        env["STEP23_RUN_STUB"] = "11111111-2222-4333-8444-555555555553"
        b3 = self._run(env, ["--begin", "-"], {"prompt": "New topic", "started_at": "2026-11-24T13:05:00Z"})
        self.assertEqual(b3["session_id"], "grokbot-atlas-2026-11-24-2")

    def test_begin_record_and_end_stop_recorder(self):
        home = tempfile.mkdtemp()
        share_dir = Path(home) / ".local" / "share" / "23step"

        def _cleanup_fake_recorder():
            status_path = share_dir / "status.json"
            if status_path.exists():
                try:
                    pid = int(json.loads(status_path.read_text()).get("pid") or 0)
                except Exception:
                    pid = 0
                if pid > 1:
                    for sig in (signal.SIGTERM, signal.SIGKILL):
                        try:
                            os.kill(pid, sig)
                        except OSError:
                            break
                        if sig == signal.SIGTERM:
                            end = time.monotonic() + 1.0
                            while time.monotonic() < end:
                                try:
                                    os.kill(pid, 0)
                                    time.sleep(0.02)
                                except OSError:
                                    break
            shutil.rmtree(home, ignore_errors=True)

        self.addCleanup(_cleanup_fake_recorder)
        stub_path = Path(home) / "stub_helper.py"
        stub_path.write_text(STUB)
        fake_bin = Path(home) / "fake-23step"
        fake_bin.write_text(
            "#!/usr/bin/env python3\n"
            "import json, os, signal, sys, time\n"
            "args = sys.argv[1:]\n"
            "sdir = args[args.index('--state-dir') + 1]\n"
            "logf = os.path.join(os.environ['HOME'], 'recorder_invocations.jsonl')\n"
            "with open(logf, 'a', encoding='utf-8') as fh:\n"
            "    fh.write(json.dumps({'cmd': args, 'has_token': bool(os.environ.get('STEP23_TOKEN'))}) + '\\n')\n"
            "if args[0] == 'stop':\n"
            "    st = json.load(open(os.path.join(sdir, 'status.json'), encoding='utf-8'))\n"
            "    try:\n"
            "        os.kill(st['pid'], signal.SIGTERM)\n"
            "    except OSError:\n"
            "        pass\n"
            "    sys.exit(0)\n"
            "cur = json.load(open(os.path.join(sdir, 'current.json'), encoding='utf-8'))\n"
            "alive = True\n"
            "def _stop(*_a):\n"
            "    global alive\n"
            "    alive = False\n"
            "signal.signal(signal.SIGTERM, _stop)\n"
            "signal.signal(signal.SIGINT, _stop)\n"
            "with open(os.path.join(sdir, 'status.json'), 'w', encoding='utf-8') as fh:\n"
            "    json.dump({'state': 'running', 'pid': os.getpid(), 'run_id': cur['run_id']}, fh)\n"
            "max_life = time.monotonic() + 60.0\n"
            "while alive and time.monotonic() < max_life:\n"
            "    time.sleep(0.05)\n"
            "with open(os.path.join(sdir, 'status.json'), 'w', encoding='utf-8') as fh:\n"
            "    json.dump({'state': 'stopped', 'pid': os.getpid(), 'run_id': ''}, fh)\n"
        )
        os.chmod(fake_bin, 0o755)
        env = os.environ.copy()
        for k in ("STEP23_SESSION", "STEP23_STATE_DIR", "STEP23_CURRENT_FILE", "XDG_DATA_HOME"):
            env.pop(k, None)
        env.update({
            "HOME": home,
            "STEP23_HELPER": str(stub_path),
            "STEP23_OTEL_KEY": "super-secret-otel-value-99",
            "STEP23_OTEL_ENDPOINT": "https://dev.23step.com",
            "STEP23_BIN": str(fake_bin),
            "STEP23_RUN_STUB": "22222222-3333-4444-8555-666666666666",
        })
        out = self._run(env, ["--begin", "--record", "--cdp", "http://127.0.0.1:9222", "-"], {"prompt": "Check browser"})
        st = json.loads((share_dir / "status.json").read_text())
        self.assertEqual(st["state"], "running")
        self.assertEqual(st["run_id"], out["run_id"])
        rec_pid = st["pid"]

        self._run(env, ["--end", "-"], {"reply": "Checked."})
        deadline = time.time() + 3.0
        while time.time() < deadline:
            try:
                os.kill(rec_pid, 0)
                time.sleep(0.05)
            except OSError:
                break
        inv = [json.loads(ln) for ln in (Path(home) / "recorder_invocations.jsonl").read_text().splitlines()]
        self.assertEqual(inv[0]["cmd"][0], "start")
        self.assertIn("--join-session", inv[0]["cmd"])
        self.assertTrue(inv[0]["has_token"])
        self.assertTrue(any(i["cmd"][0] == "stop" for i in inv))

    def _dry(self, env, path):
        proc = subprocess.run(
            [sys.executable, str(SCRIPT), "--dry-run", str(path)],
            env=env, capture_output=True, text=True, timeout=30,
        )
        self.assertEqual(proc.returncode, 0, proc.stderr)
        blocks = []
        buf = []
        for line in proc.stdout.splitlines():
            buf.append(line)
            if line == "}":
                try:
                    blocks.append(json.loads("\n".join(buf)))
                    buf = []
                except json.JSONDecodeError:
                    pass
        self.assertTrue(blocks, proc.stdout[:500])
        return blocks

    def _span_ids(self, blocks):
        return [sp["spanId"] for block in blocks for sp in block["spans"]]

    def _run(self, env, args, payload):
        proc = subprocess.run(
            [sys.executable, str(SCRIPT), *args],
            env=env, input=json.dumps(payload), capture_output=True, text=True, timeout=30,
        )
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertNotIn("super-secret-otel-value-99", proc.stdout + proc.stderr)
        return json.loads(proc.stdout)


STUB = r'''
import json, os
calls = []
def sanitize_id(value, limit=128):
    out = []
    for ch in str(value or ""):
        out.append(ch if ch.isalnum() or ch in "_-" else "_")
    return ("".join(out) or "unknown")[:limit]
def api_base_url(endpoint):
    return (endpoint or "").rstrip("/")
def b64_bytes(seed, length):
    import base64, hashlib
    return base64.b64encode(hashlib.sha256(seed.encode()).digest()[:length]).decode()
def extract_stop_outcome(payload, steps):
    return "completed", "", ""
def build_spans(payload, name, session_id, raw_session, run_id, harness, **kwargs):
    calls.append(["build", name, payload])
    _flush()
    return [{"name": "gen_ai.client.hook." + name, "attributes": [], "spanId": "old"}]
def export_spans(endpoint, key, session_id, run_id, spans, timeout, client, **kwargs):
    calls.append(["export", spans[0]["name"], run_id or "", client, kwargs.get("previous_run_id", "")])
    _flush()
    return run_id or os.environ.get("STEP23_RUN_STUB") or "run-live-1"
def finalize_from_hook(*args, **kwargs):
    calls.append(["finalize"])
    _flush()
def _flush():
    path = os.path.join(os.environ["HOME"], "calls.json")
    with open(path, "w", encoding="utf-8") as fh:
        json.dump(calls, fh)
'''


if __name__ == "__main__":
    unittest.main()
