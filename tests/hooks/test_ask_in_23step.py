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

from step23.core.prefs import ask_in_23step_enabled, format_step_link_for_agent  # noqa: E402


class TestAskIn23stepHookOptIn(unittest.TestCase):
    def setUp(self):
        self._orig_env = {
            k: os.environ.get(k)
            for k in ("STEP23_ASK_IN_23STEP", "STEP23_PREFS_FILE")
        }
        self._tmp = tempfile.TemporaryDirectory()
        self.prefs_file = Path(self._tmp.name) / "preferences.json"
        os.environ["STEP23_PREFS_FILE"] = str(self.prefs_file)
        os.environ.pop("STEP23_ASK_IN_23STEP", None)

    def tearDown(self):
        for k, v in self._orig_env.items():
            if v is None:
                os.environ.pop(k, None)
            else:
                os.environ[k] = v
        self._tmp.cleanup()

    def test_opt_in_defaults_to_false(self):
        self.assertFalse(ask_in_23step_enabled([]))
        note = format_step_link_for_agent(
            "http://127.0.0.1:8787/s/abc",
            include_step_link=False,
            include_progress_bar=False,
            run_id="run_123",
        )
        self.assertEqual(note, "")

    def test_opt_in_via_cli_flag_and_opt_out_flag(self):
        self.assertTrue(ask_in_23step_enabled(["--ask-in-23step"]))
        self.assertFalse(ask_in_23step_enabled(["--ask-in-23step", "--no-ask-in-23step"]))

    def test_opt_in_via_env_and_preferences_file(self):
        self.prefs_file.write_text(json.dumps({"askIn23step": True}), encoding="utf-8")
        self.assertTrue(ask_in_23step_enabled([]))

        os.environ["STEP23_ASK_IN_23STEP"] = "0"
        self.assertFalse(ask_in_23step_enabled([]))

        os.environ["STEP23_ASK_IN_23STEP"] = "1"
        self.assertTrue(ask_in_23step_enabled([]))

    def test_format_step_link_injects_interactive_questions_with_run_id(self):
        note = format_step_link_for_agent(
            "http://127.0.0.1:8787/s/share_xyz",
            include_step_link=False,
            include_progress_bar=False,
            include_ask_in_23step=True,
            run_id="run_abc_99",
        )
        self.assertIn("[23step Interactive Questions]", note)
        self.assertIn("ask_user_in_23step", note)
        self.assertIn("run_abc_99", note)
        self.assertIn("fallback_to_harness=true", note)
        self.assertIn("without calling ask_user_in_23step again", note)


if __name__ == "__main__":
    unittest.main()
