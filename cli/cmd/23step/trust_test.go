package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func buildTestCLI(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "23step")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	cmd := exec.Command("go", "build", "-o", bin, ".")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build 23step CLI: %v\n%s", err, string(out))
	}
	return bin
}

func runCLI(t *testing.T, bin, dir, home string, stdin string, extraEnv []string, args ...string) (string, string, int) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Dir = dir
	env := make([]string, 0, len(os.Environ())+len(extraEnv)+2)
	for _, kv := range os.Environ() {
		upper := strings.ToUpper(kv)
		if strings.HasPrefix(upper, "HOME=") || strings.HasPrefix(upper, "USERPROFILE=") || strings.HasPrefix(kv, "STEP23_PAUSED=") || strings.HasPrefix(kv, "STEP23_OTEL_KEY=") || strings.HasPrefix(kv, "STEP23_TOKEN=") {
			continue
		}
		env = append(env, kv)
	}
	env = append(env, "HOME="+home, "USERPROFILE="+home)
	env = append(env, extraEnv...)
	cmd.Env = env
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := 0
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			code = exitErr.ExitCode()
		} else {
			t.Fatalf("exec %v: %v", args, err)
		}
	}
	return stdout.String(), stderr.String(), code
}

func TestCLIHooksDoctorPauseResumeAndRedact(t *testing.T) {
	bin := buildTestCLI(t)
	home := t.TempDir()
	repo := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. 23step hooks install (repo scope, no curl|sh)
	stdout, stderr, code := runCLI(t, bin, repo, home, "", nil, "hooks", "install", "--json", "claude", "cursor")
	if code != 0 {
		t.Fatalf("hooks install exited %d: stderr=%s stdout=%s", code, stderr, stdout)
	}
	var installRes struct {
		Scope   string   `json:"scope"`
		Agents  []string `json:"agents"`
		Written []string `json:"written_files"`
	}
	if err := json.Unmarshal([]byte(stdout), &installRes); err != nil {
		t.Fatalf("parse hooks install json: %v\n%s", err, stdout)
	}
	if installRes.Scope != "repo" || len(installRes.Agents) != 2 {
		t.Fatalf("unexpected hooks install result: %+v", installRes)
	}

	// 2. 23step hooks status --json
	stdout, stderr, code = runCLI(t, bin, repo, home, "", nil, "hooks", "status", "--json")
	if code != 0 {
		t.Fatalf("hooks status exited %d: stderr=%s", code, stderr)
	}
	var statusRes struct {
		Suppressed bool `json:"suppressed"`
		Agents     []struct {
			Agent      string `json:"agent"`
			Configured bool   `json:"configured"`
		} `json:"agents"`
	}
	if err := json.Unmarshal([]byte(stdout), &statusRes); err != nil {
		t.Fatalf("parse hooks status json: %v\n%s", err, stdout)
	}
	if statusRes.Suppressed {
		t.Fatalf("expected capture not suppressed initially")
	}
	configured := map[string]bool{}
	for _, a := range statusRes.Agents {
		if a.Configured {
			configured[a.Agent] = true
		}
	}
	if !configured["claude"] || !configured["cursor"] {
		t.Fatalf("expected claude and cursor configured, got %+v", configured)
	}

	// 3. 23step pause --repo creates .23stepignore and suppresses `23step start`
	_, stderr, code = runCLI(t, bin, repo, home, "", nil, "pause", "--repo", "--reason", "secrets-work")
	if code != 0 {
		t.Fatalf("pause --repo exited %d: %s", code, stderr)
	}
	if _, err := os.Stat(filepath.Join(repo, ".23stepignore")); err != nil {
		t.Fatalf("expected .23stepignore: %v", err)
	}
	_, startStderr, startCode := runCLI(t, bin, repo, home, "", nil, "start", "--api", "http://127.0.0.1:1")
	if startCode != 0 {
		t.Fatalf("expected paused `23step start` to exit 0 quietly, got %d: %s", startCode, startStderr)
	}
	if !strings.Contains(startStderr, "capture suppressed") {
		t.Fatalf("expected suppression notice on stderr, got: %s", startStderr)
	}

	// 4. 23step doctor --offline --json reports capture_guardrails + hooks + outbound endpoints
	keyPath := filepath.Join(home, ".config", "23step-otel-key")
	if err := os.MkdirAll(filepath.Dir(keyPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, []byte("23s_test_secret_token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, code = runCLI(t, bin, repo, home, "", nil, "doctor", "--offline", "--json")
	if code != 0 {
		t.Fatalf("doctor --offline exited %d: stderr=%s stdout=%s", code, stderr, stdout)
	}
	var docRes struct {
		OK                bool     `json:"ok"`
		OutboundEndpoints []string `json:"outbound_endpoints"`
		Checks            []struct {
			Name   string `json:"name"`
			Status string `json:"status"`
			Detail string `json:"detail"`
		} `json:"checks"`
	}
	if err := json.Unmarshal([]byte(stdout), &docRes); err != nil {
		t.Fatalf("parse doctor json: %v\n%s", err, stdout)
	}
	if !docRes.OK || len(docRes.OutboundEndpoints) == 0 {
		t.Fatalf("unexpected doctor report: %+v", docRes)
	}
	foundGuardrail := false
	foundKeyOK := false
	for _, c := range docRes.Checks {
		if c.Name == "capture_guardrails" && strings.Contains(c.Detail, "paused/ignored") {
			foundGuardrail = true
		}
		if c.Name == "api_key_file" && c.Status == "ok" {
			foundKeyOK = true
		}
		if runtime.GOOS == "darwin" && c.Name == "macos_cli_codesign" && c.Status == "ok" {
			t.Fatalf("ad-hoc go build binary must not pass Developer ID codesign check as ok: %+v", c)
		}
	}
	if !foundGuardrail || !foundKeyOK {
		t.Fatalf("expected capture_guardrails paused and api_key_file ok in doctor checks: %+v", docRes.Checks)
	}

	// 5. 23step resume --repo removes .23stepignore
	_, stderr, code = runCLI(t, bin, repo, home, "", nil, "resume", "--repo")
	if code != 0 {
		t.Fatalf("resume --repo exited %d: %s", code, stderr)
	}
	if _, err := os.Stat(filepath.Join(repo, ".23stepignore")); !os.IsNotExist(err) {
		t.Fatalf("expected .23stepignore removed, err=%v", err)
	}

	// 6. 23step redact --json scrubs secrets and emails via stdin.
	// Assemble fake credentials at runtime so GitHub Push Protection and static
	// secret scanners do not flag test fixtures in this public repository.
	fakeStripe := strings.Join([]string{"sk", "live", "1234567890abcdef1234567890"}, "_")
	fakeGitHub := strings.Join([]string{"ghp", "abcdefghijklmnopqrstuvwxyz0123456789"}, "_")
	sample := "Authorization: Bearer " + fakeStripe + " email=alice@example.com " + fakeGitHub
	stdout, stderr, code = runCLI(t, bin, repo, home, sample, nil, "redact", "--json")
	if code != 0 {
		t.Fatalf("redact exited %d: %s", code, stderr)
	}
	var redRes struct {
		Text     string `json:"text"`
		Redacted bool   `json:"redacted"`
	}
	if err := json.Unmarshal([]byte(stdout), &redRes); err != nil {
		t.Fatalf("parse redact json: %v\n%s", err, stdout)
	}
	if !redRes.Redacted {
		t.Fatalf("expected redacted=true, got %+v", redRes)
	}
	if strings.Contains(redRes.Text, fakeStripe[:18]) || strings.Contains(redRes.Text, "alice@example.com") || strings.Contains(redRes.Text, fakeGitHub[:12]) {
		t.Fatalf("sensitive material leaked in redact output: %q", redRes.Text)
	}

	// 7. 23step hooks uninstall cleans up cleanly
	_, stderr, code = runCLI(t, bin, repo, home, "", nil, "hooks", "uninstall", "claude", "cursor")
	if code != 0 {
		t.Fatalf("hooks uninstall exited %d: %s", code, stderr)
	}
}
