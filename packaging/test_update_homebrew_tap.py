#!/usr/bin/env python3
"""Behaviour tests for packaging/update-homebrew-tap.sh.

Git remotes are local bare repositories. GitHub API calls go to a fake `gh`
on PATH, so the tests never touch 23Step/homebrew-tap or a real token.
"""

from __future__ import annotations

import json
import os
import stat
import subprocess
import tempfile
import unittest
from pathlib import Path

PACKAGING_DIR = Path(__file__).resolve().parent
SCRIPT = PACKAGING_DIR / "update-homebrew-tap.sh"
RELEASE_WORKFLOW = PACKAGING_DIR.parent / ".github" / "workflows" / "release.yml"

TAP_REPO = "23Step/homebrew-tap"
HTTPS_REMOTE = f"https://github.com/{TAP_REPO}.git"
SSH_REMOTE = f"git@github.com:{TAP_REPO}.git"
FAKE_TOKEN = "ghp_testtokenvalueSHOULDNOTappear"
FAKE_SSH_KEY = "ssh-ed25519 AAAAC3TESTKEYONLY homebrew-tap-test"


FAKE_GH = r'''#!/usr/bin/env python3
import json, os, sys
args = sys.argv[1:]
record = {"args": args}
if "--input" in args:
    idx = args.index("--input")
    with open(args[idx + 1], encoding="utf-8") as fh:
        record["input"] = fh.read()
calls = os.environ.get("GH_CALLS_FILE", "")
if calls:
    with open(calls, "a", encoding="utf-8") as fh:
        fh.write(json.dumps(record) + "\n")

if args[:1] == ["auth"]:
    sys.stdin.read()
    sys.exit(0)
if args[:1] != ["api"]:
    sys.stderr.write("unexpected gh invocation\n")
    sys.exit(2)

method = None
has_params = False
positionals = []
it = iter(args[1:])
for arg in it:
    if arg in ("--method", "-X"):
        method = next(it)
    elif arg in ("--input", "-f", "--raw-field", "-F", "--field"):
        has_params = True
        next(it)
    elif arg.startswith("-"):
        continue
    else:
        positionals.append(arg)
if method is None:
    method = "POST" if has_params else "GET"
path = positionals[0] if positionals else ""

def emit(status, body="", err=""):
    if body:
        sys.stdout.write(body)
    if err:
        sys.stderr.write(err)
    sys.exit(status)

if method == "POST" and path.endswith("/pulls"):
    mode = os.environ.get("GH_FAKE_CREATE", "created")
    if mode == "exists":
        emit(1, "", '{"message":"Validation Failed","errors":[{"message":"A pull request already exists for 23Step:homebrew-update-v0.4.15."}]}\n')
    if mode == "forbidden":
        emit(1, "", '{"message":"Resource not accessible by integration"}\n')
    emit(0, '{"number":7,"html_url":"https://github.com/23Step/homebrew-tap/pull/7"}\n')

if method == "GET" and "/pulls" in path:
    if os.environ.get("GH_FAKE_CREATE") == "exists":
        emit(0, '[{"number":9,"html_url":"https://github.com/23Step/homebrew-tap/pull/9"}]\n')
    emit(0, "[]\n")

if method == "PUT" and path.endswith("/merge"):
    payload = {}
    if "--input" in args:
        idx = args.index("--input")
        with open(args[idx + 1], encoding="utf-8") as fh:
            payload = json.load(fh)
    merge_method = payload.get("merge_method", "")
    rejected = [item for item in os.environ.get("GH_FAKE_REJECT_METHODS", "").split(",") if item]
    if merge_method in rejected:
        label = merge_method[:1].upper() + merge_method[1:]
        emit(1, "", f"{label} merges are not allowed on this repository.\n")
    if os.environ.get("GH_FAKE_MERGE") == "review":
        emit(1, "", '{"message":"At least 1 approving review is required by reviewers with write access."}\n')
    transient_file = os.environ.get("GH_FAKE_TRANSIENT_FILE", "")
    if transient_file and os.path.exists(transient_file):
        with open(transient_file, encoding="utf-8") as fh:
            remaining = [line for line in fh.read().splitlines() if line]
        if remaining:
            msg = remaining.pop(0)
            with open(transient_file, "w", encoding="utf-8") as fh:
                fh.write("\n".join(remaining) + ("\n" if remaining else ""))
            emit(1, "", json.dumps({"message": msg}) + "\n")
    emit(0, '{"sha":"abc","merged":true,"message":"Pull Request successfully merged"}\n')

if method == "DELETE":
    if os.environ.get("GH_FAKE_DELETE") == "fail":
        emit(1, "", "delete failed\n")
    emit(0, "")

emit(1, "", f"unhandled gh api {method} {path}\n")
'''


class UpdateHomebrewTapTest(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.root = Path(self.tmp.name)
        self.bin = self.root / "bin"
        self.bin.mkdir()
        gh = self.bin / "gh"
        gh.write_text(FAKE_GH, encoding="utf-8")
        gh.chmod(gh.stat().st_mode | stat.S_IEXEC)
        self.calls = self.root / "gh-calls.jsonl"
        self.runner_temp = self.root / "runner"
        self.runner_temp.mkdir()

    def tearDown(self) -> None:
        self.tmp.cleanup()

    def _git(self, *args: str, cwd: Path | None = None) -> str:
        proc = subprocess.run(
            ["git", *args],
            cwd=cwd,
            check=True,
            text=True,
            capture_output=True,
        )
        return proc.stdout

    def _seed_tap(self, formula: str, cask: str | None = None) -> tuple[Path, str]:
        src = self.root / "src"
        (src / "Formula").mkdir(parents=True)
        (src / "Formula" / "step23.rb").write_text(formula, encoding="utf-8")
        (src / "Aliases").mkdir()
        os.symlink("../Formula/step23.rb", src / "Aliases" / "23step")
        if cask is not None:
            (src / "Casks").mkdir()
            (src / "Casks" / "23step-overlay.rb").write_text(cask, encoding="utf-8")
        self._git("init", "-b", "main", cwd=src)
        self._git("config", "user.name", "seed", cwd=src)
        self._git("config", "user.email", "seed@example.com", cwd=src)
        self._git("add", ".", cwd=src)
        self._git("commit", "-m", "seed tap", cwd=src)
        bare = self.root / "tap.git"
        self._git("clone", "--bare", str(src), str(bare))
        main_sha = self._git("rev-parse", "HEAD", cwd=src).strip()
        return bare, main_sha

    def _gitconfig(self, bare: Path) -> Path:
        cfg = self.root / "gitconfig"
        bare_url = bare.resolve().as_posix()
        subprocess.run(
            ["git", "config", "--file", str(cfg), f"url.{bare_url}.insteadOf", HTTPS_REMOTE],
            check=True,
        )
        subprocess.run(
            ["git", "config", "--file", str(cfg), "--add", f"url.{bare_url}.insteadOf", SSH_REMOTE],
            check=True,
        )
        subprocess.run(
            ["git", "config", "--file", str(cfg), "protocol.file.allow", "always"],
            check=True,
        )
        return cfg

    def _rendered(self, formula: str, cask: str | None = None) -> Path:
        out = self.root / "rendered-tap"
        (out / "Formula").mkdir(parents=True)
        (out / "Formula" / "step23.rb").write_text(formula, encoding="utf-8")
        (out / "Aliases").mkdir()
        alias = out / "Aliases" / "23step"
        if alias.exists() or alias.is_symlink():
            alias.unlink()
        os.symlink("../Formula/step23.rb", alias)
        if cask is not None:
            (out / "Casks").mkdir()
            (out / "Casks" / "23step-overlay.rb").write_text(cask, encoding="utf-8")
        return out

    def _env(self, bare: Path | None, **extra: str) -> dict[str, str]:
        env = {
            "PATH": f"{self.bin}{os.pathsep}/usr/bin{os.pathsep}/bin",
            "HOME": str(self.root / "home"),
            "RUNNER_TEMP": str(self.runner_temp),
            "GH_CALLS_FILE": str(self.calls),
            "GIT_CONFIG_SYSTEM": "/dev/null",
            "GIT_TERMINAL_PROMPT": "0",
            "TAP_REPO": TAP_REPO,
            "TAG": "v0.4.15",
        }
        (self.root / "home").mkdir(exist_ok=True)
        if bare is not None:
            env["GIT_CONFIG_GLOBAL"] = str(self._gitconfig(bare))
        else:
            env["GIT_CONFIG_GLOBAL"] = str(self.root / "empty-gitconfig")
            Path(env["GIT_CONFIG_GLOBAL"]).write_text("", encoding="utf-8")
        env.update(extra)
        return env

    def _run(self, env: dict[str, str]) -> subprocess.CompletedProcess[str]:
        return subprocess.run(
            ["bash", str(SCRIPT)],
            env=env,
            text=True,
            capture_output=True,
            cwd=self.root,
        )

    def _calls(self) -> list[dict]:
        if not self.calls.exists():
            return []
        lines = [line for line in self.calls.read_text(encoding="utf-8").splitlines() if line.strip()]
        return [json.loads(line) for line in lines]

    def _api_calls(self) -> list[dict]:
        return [call for call in self._calls() if call["args"][:1] == ["api"]]

    def _assert_secret_free(self, proc: subprocess.CompletedProcess[str]) -> None:
        combined = proc.stdout + proc.stderr
        self.assertNotIn(FAKE_TOKEN, combined)
        self.assertNotIn(FAKE_SSH_KEY, combined)
        self.assertNotIn("x-access-token", combined)
        for call in self._calls():
            blob = json.dumps(call)
            self.assertNotIn(FAKE_TOKEN, blob)
            self.assertNotIn(FAKE_SSH_KEY, blob)

    def _refs(self, bare: Path) -> dict[str, str]:
        out = self._git("ls-remote", "--heads", str(bare))
        refs: dict[str, str] = {}
        for line in out.splitlines():
            sha, ref = line.split()
            refs[ref] = sha
        return refs

    def test_missing_credentials_fail_before_clone(self) -> None:
        proc = self._run(self._env(None, RENDERED_DIR=str(self._rendered("same\n"))))
        self.assertNotEqual(proc.returncode, 0, proc.stderr)
        self.assertIn(
            "Neither HOMEBREW_TAP_TOKEN nor HOMEBREW_TAP_SSH_KEY is configured; refusing to silently skip 23Step/homebrew-tap update for v0.4.15.",
            proc.stdout + proc.stderr,
        )
        self.assertFalse((self.runner_temp / "homebrew-tap").exists())
        self._assert_secret_free(proc)

    def test_token_noop_when_tap_matches(self) -> None:
        formula = "class Step23 < Formula\n  url \"v0.4.15\"\nend\n"
        bare, main_sha = self._seed_tap(formula)
        proc = self._run(self._env(
            bare,
            TAP_TOKEN=FAKE_TOKEN,
            RENDERED_DIR=str(self._rendered(formula)),
        ))
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertIn("Homebrew tap 23Step/homebrew-tap is already up to date for v0.4.15.", proc.stdout)
        self.assertEqual(self._api_calls(), [])
        refs = self._refs(bare)
        self.assertEqual(refs["refs/heads/main"], main_sha)
        self.assertNotIn("refs/heads/homebrew-update-v0.4.15", refs)
        self._assert_secret_free(proc)
        config = (self.runner_temp / "homebrew-tap" / ".git" / "config").read_text(encoding="utf-8")
        self.assertNotIn(FAKE_TOKEN, config)
        self.assertNotIn("x-access-token", config)
        self.assertIn(HTTPS_REMOTE, config)

    def test_ssh_noop_when_tap_matches(self) -> None:
        formula = "class Step23 < Formula\nend\n"
        bare, main_sha = self._seed_tap(formula)
        proc = self._run(self._env(
            bare,
            TAP_SSH_KEY=FAKE_SSH_KEY,
            RENDERED_DIR=str(self._rendered(formula)),
        ))
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertIn("already up to date", proc.stdout)
        self.assertEqual(self._refs(bare)["refs/heads/main"], main_sha)
        self._assert_secret_free(proc)

    def test_ssh_with_changes_does_not_push(self) -> None:
        bare, main_sha = self._seed_tap("old\n")
        proc = self._run(self._env(
            bare,
            TAP_SSH_KEY=FAKE_SSH_KEY,
            RENDERED_DIR=str(self._rendered("new\n")),
        ))
        self.assertNotEqual(proc.returncode, 0, proc.stdout)
        combined = proc.stdout + proc.stderr
        self.assertIn("HOMEBREW_TAP_TOKEN", combined)
        self.assertIn("pull request", combined.lower())
        refs = self._refs(bare)
        self.assertEqual(refs["refs/heads/main"], main_sha)
        self.assertNotIn("refs/heads/homebrew-update-v0.4.15", refs)
        self.assertEqual(self._api_calls(), [])
        self._assert_secret_free(proc)

    def test_token_opens_pr_and_rebase_merges_without_pushing_main(self) -> None:
        bare, main_sha = self._seed_tap("old\n", cask="old-cask\n")
        proc = self._run(self._env(
            bare,
            TAP_TOKEN=FAKE_TOKEN,
            OVERLAY_MACOS_SIGNED="true",
            RENDERED_DIR=str(self._rendered("new\n", cask="new-cask\n")),
        ))
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertIn("https://github.com/23Step/homebrew-tap/pull/7", proc.stdout)
        refs = self._refs(bare)
        self.assertEqual(refs["refs/heads/main"], main_sha)
        branch = "refs/heads/homebrew-update-v0.4.15"
        self.assertIn(branch, refs)
        self.assertNotEqual(refs[branch], main_sha)
        subject = self._git("log", "-1", "--format=%s", refs[branch], cwd=bare).strip()
        author = self._git("log", "-1", "--format=%an <%ae>", refs[branch], cwd=bare).strip()
        self.assertEqual(subject, "chore(release): bump 23step & 23step-overlay to v0.4.15")
        self.assertEqual(author, "23step-release-bot <release-bot@23step.com>")
        tree = self._git("ls-tree", "-r", "--name-only", refs[branch], cwd=bare)
        self.assertIn("Casks/23step-overlay.rb", tree)
        parent = self._git("rev-parse", f"{refs[branch]}^", cwd=bare).strip()
        self.assertEqual(parent, main_sha)

        api = self._api_calls()
        methods = []
        for call in api:
            args = call["args"]
            method = "GET"
            if "--method" in args:
                method = args[args.index("--method") + 1]
            path = next(arg for arg in args if arg.startswith("repos/"))
            methods.append((method, path))
            if method == "PUT":
                payload = json.loads(call["input"])
                self.assertEqual(payload["merge_method"], "rebase")
                self.assertNotIn("commit_title", payload)
                self.assertEqual(payload["sha"], refs[branch])
        self.assertIn(("POST", f"repos/{TAP_REPO}/pulls"), methods)
        self.assertIn(("PUT", f"repos/{TAP_REPO}/pulls/7/merge"), methods)
        self.assertIn(("DELETE", f"repos/{TAP_REPO}/git/refs/heads/homebrew-update-v0.4.15"), methods)
        self._assert_secret_free(proc)

    def test_unsigned_overlay_does_not_stage_cask(self) -> None:
        bare, _main_sha = self._seed_tap("old\n")
        proc = self._run(self._env(
            bare,
            TAP_TOKEN=FAKE_TOKEN,
            OVERLAY_MACOS_SIGNED="false",
            RENDERED_DIR=str(self._rendered("new\n", cask="should-not-land\n")),
        ))
        self.assertEqual(proc.returncode, 0, proc.stderr)
        refs = self._refs(bare)
        branch = refs["refs/heads/homebrew-update-v0.4.15"]
        subject = self._git("log", "-1", "--format=%s", branch, cwd=bare).strip()
        self.assertEqual(subject, "chore(release): bump 23step to v0.4.15")
        tree = self._git("ls-tree", "-r", "--name-only", branch, cwd=bare)
        self.assertNotIn("23step-overlay.rb", tree)

    def test_existing_pr_is_reused(self) -> None:
        bare, main_sha = self._seed_tap("old\n")
        proc = self._run(self._env(
            bare,
            TAP_TOKEN=FAKE_TOKEN,
            GH_FAKE_CREATE="exists",
            RENDERED_DIR=str(self._rendered("new\n")),
        ))
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertIn("https://github.com/23Step/homebrew-tap/pull/9", proc.stdout)
        paths = []
        for call in self._api_calls():
            args = call["args"]
            has_params = any(flag in args for flag in ("--input", "-f", "--raw-field", "-F", "--field"))
            if "--method" in args:
                method = args[args.index("--method") + 1]
            elif "-X" in args:
                method = args[args.index("-X") + 1]
            else:
                method = "POST" if has_params else "GET"
            path = next(arg for arg in args if arg.startswith("repos/"))
            paths.append((method, path))
        self.assertIn(("GET", f"repos/{TAP_REPO}/pulls"), paths)
        self.assertIn(("PUT", f"repos/{TAP_REPO}/pulls/9/merge"), paths)
        self.assertEqual(self._refs(bare)["refs/heads/main"], main_sha)

    def test_retries_transient_merge_errors_after_pr_create_or_push(self) -> None:
        bare, main_sha = self._seed_tap("old\n")
        transient = self.root / "transient-errors.txt"
        transient.write_text(
            "Pull Request is not mergeable\nHead branch was modified. Review and try the merge again.\n",
            encoding="utf-8",
        )
        proc = self._run(self._env(
            bare,
            TAP_TOKEN=FAKE_TOKEN,
            GH_FAKE_TRANSIENT_FILE=str(transient),
            MERGE_RETRY_DELAY_SECONDS="0",
            RENDERED_DIR=str(self._rendered("new\n")),
        ))
        self.assertEqual(proc.returncode, 0, proc.stderr)
        put_calls = [
            call for call in self._api_calls()
            if "--method" in call["args"] and call["args"][call["args"].index("--method") + 1] == "PUT"
        ]
        self.assertEqual(len(put_calls), 3)
        self.assertEqual(
            [json.loads(call["input"])["merge_method"] for call in put_calls],
            ["rebase", "rebase", "rebase"],
        )
        self.assertEqual(self._refs(bare)["refs/heads/main"], main_sha)
        self._assert_secret_free(proc)

    def test_rebase_disabled_falls_back_to_squash(self) -> None:
        bare, _main_sha = self._seed_tap("old\n")
        proc = self._run(self._env(
            bare,
            TAP_TOKEN=FAKE_TOKEN,
            GH_FAKE_REJECT_METHODS="rebase",
            RENDERED_DIR=str(self._rendered("new\n")),
        ))
        self.assertEqual(proc.returncode, 0, proc.stderr)
        merge_methods = []
        for call in self._api_calls():
            if "--method" in call["args"] and call["args"][call["args"].index("--method") + 1] == "PUT":
                merge_methods.append(json.loads(call["input"])["merge_method"])
        self.assertEqual(merge_methods, ["rebase", "squash"])
        squash = next(call for call in self._api_calls() if '"squash"' in call.get("input", ""))
        self.assertEqual(
            json.loads(squash["input"])["commit_title"],
            "chore(release): bump 23step to v0.4.15",
        )

    def test_review_requirement_fails_without_pushing_main(self) -> None:
        bare, main_sha = self._seed_tap("old\n")
        proc = self._run(self._env(
            bare,
            TAP_TOKEN=FAKE_TOKEN,
            GH_FAKE_MERGE="review",
            RENDERED_DIR=str(self._rendered("new\n")),
        ))
        self.assertNotEqual(proc.returncode, 0, proc.stdout)
        combined = proc.stdout + proc.stderr
        self.assertIn("https://github.com/23Step/homebrew-tap/pull/7", combined)
        self.assertIn("approving review", combined)
        self.assertIn("organization admin", combined.lower())
        self.assertIn("For pull requests only", combined)
        self.assertNotIn("HEAD:main", combined)
        self.assertEqual(self._refs(bare)["refs/heads/main"], main_sha)
        merge_methods = [
            json.loads(call["input"])["merge_method"]
            for call in self._api_calls()
            if call["args"][1:3] == ["--method", "PUT"] or (
                "--method" in call["args"] and call["args"][call["args"].index("--method") + 1] == "PUT"
            )
        ]
        self.assertEqual(merge_methods, ["rebase"])
        self._assert_secret_free(proc)

    def test_delete_branch_failure_still_counts_as_merged(self) -> None:
        bare, _main_sha = self._seed_tap("old\n")
        proc = self._run(self._env(
            bare,
            TAP_TOKEN=FAKE_TOKEN,
            GH_FAKE_DELETE="fail",
            RENDERED_DIR=str(self._rendered("new\n")),
        ))
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertIn("still on", proc.stdout)

    def test_missing_pull_request_permission_is_loud(self) -> None:
        bare, main_sha = self._seed_tap("old\n")
        proc = self._run(self._env(
            bare,
            TAP_TOKEN=FAKE_TOKEN,
            GH_FAKE_CREATE="forbidden",
            RENDERED_DIR=str(self._rendered("new\n")),
        ))
        self.assertNotEqual(proc.returncode, 0)
        self.assertIn("Could not open a pull request", proc.stdout + proc.stderr)
        self.assertEqual(self._refs(bare)["refs/heads/main"], main_sha)
        self._assert_secret_free(proc)

    def test_rejects_tag_that_would_escape_the_branch_name(self) -> None:
        proc = self._run(self._env(None, TAP_TOKEN=FAKE_TOKEN, TAG="v1;main", RENDERED_DIR=str(self._rendered("x\n"))))
        self.assertNotEqual(proc.returncode, 0)
        self.assertIn("Refusing to publish tag", proc.stdout + proc.stderr)
        self.assertFalse((self.runner_temp / "homebrew-tap").exists())

    def test_release_workflow_keeps_guards_and_stops_pushing_main(self) -> None:
        text = RELEASE_WORKFLOW.read_text(encoding="utf-8")
        self.assertIn("bash packaging/update-homebrew-tap.sh", text)
        self.assertIn("secrets.HOMEBREW_TAP_TOKEN", text)
        self.assertIn("secrets.HOMEBREW_TAP_SSH_KEY", text)
        self.assertIn("needs.prepare.outputs.dry_run != 'true'", text)
        self.assertIn("needs.prepare.outputs.is_prerelease != 'true'", text)
        publish = text.split("publish-homebrew:", 1)[1].split("publish-pypi:", 1)[0]
        self.assertNotIn("HEAD:main", publish)
        self.assertNotIn("x-access-token", publish)
        script = SCRIPT.read_text(encoding="utf-8")
        self.assertNotIn("HEAD:main", script)
        self.assertNotIn("x-access-token", script)
        self.assertIn('merge_method": method', script)


if __name__ == "__main__":
    unittest.main()
