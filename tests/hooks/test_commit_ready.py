import json
import os
import sys
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
EMBEDDED_DIR = ROOT / "cli" / "internal" / "hooksinstall" / "embedded"
if str(EMBEDDED_DIR) not in sys.path:
    sys.path.insert(0, str(EMBEDDED_DIR))

from step23.core.prefs import commit_ready_enabled, format_step_link_for_agent  # noqa: E402


class TestCommitReadyHookOptIn(unittest.TestCase):
    def setUp(self):
        self._orig_env = {
            k: os.environ.get(k)
            for k in ("STEP23_COMMIT_READY", "STEP23_PREFS_FILE")
        }
        self._tmp = tempfile.TemporaryDirectory()
        self.prefs_file = Path(self._tmp.name) / "preferences.json"
        os.environ["STEP23_PREFS_FILE"] = str(self.prefs_file)
        os.environ.pop("STEP23_COMMIT_READY", None)

    def tearDown(self):
        for k, v in self._orig_env.items():
            if v is None:
                os.environ.pop(k, None)
            else:
                os.environ[k] = v
        self._tmp.cleanup()

    def test_opt_in_defaults_to_false(self):
        self.assertFalse(commit_ready_enabled([]))
        note = format_step_link_for_agent(
            "http://127.0.0.1:8787/s/abc",
            include_step_link=False,
            include_progress_bar=False,
            include_ask_in_23step=False,
            include_commit_ready=False,
            run_id="run_123",
        )
        self.assertEqual(note, "")

    def test_opt_in_via_cli_flag_and_opt_out_flag(self):
        self.assertTrue(commit_ready_enabled(["--commit-ready"]))
        self.assertFalse(commit_ready_enabled(["--commit-ready", "--no-commit-ready"]))

    def test_opt_in_via_env_and_preferences_file(self):
        self.prefs_file.write_text(json.dumps({"commitReady": True}), encoding="utf-8")
        self.assertTrue(commit_ready_enabled([]))

        os.environ["STEP23_COMMIT_READY"] = "0"
        self.assertFalse(commit_ready_enabled([]))

        os.environ["STEP23_COMMIT_READY"] = "1"
        self.assertTrue(commit_ready_enabled([]))

    def test_format_step_link_injects_commit_ready_instructions(self):
        note = format_step_link_for_agent(
            "http://127.0.0.1:8787/s/share_xyz",
            include_step_link=False,
            include_progress_bar=False,
            include_ask_in_23step=False,
            include_commit_ready=True,
            run_id="run_abc_99",
        )
        self.assertIn("[23step Commit Ready]", note)
        self.assertIn("[commit-ready]", note)
        self.assertIn("[commit-ready: branch=<name>]", note)


if __name__ == "__main__":
    unittest.main()
