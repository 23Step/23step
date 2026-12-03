package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestBuiltDaemonAdvertisesPromptAndSession(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "23step")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	cmd := exec.Command("go", "build", "-trimpath", "-o", bin, ".")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	out, _ := exec.Command(bin, "start", "--prompt", "hello", "--session", "conv", "--hostname", "devbox-42.local", "--headless", "--api", "http://127.0.0.1:1").CombinedOutput()
	text := string(out)
	if strings.Contains(text, "flag provided but not defined") {
		t.Fatalf("built daemon rejected --prompt, --session, --hostname, or --headless:\n%s", text)
	}
	if !strings.Contains(text, "STEP23_TOKEN") && !strings.Contains(text, "token") {
		t.Fatalf("flags were accepted but startup did not reach token loading:\n%s", text)
	}
}

func TestBuiltDaemonSelfUpdateAndDetachedAutoUpdate(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("unsupported OS for dist asset")
	}
	dir := t.TempDir()
	binV1 := filepath.Join(dir, "23step")
	binV2Src := filepath.Join(dir, "23step-v2-src")

	buildWithVer := func(outPath, ver, commit string) {
		t.Helper()
		ldflags := "-s -w -X github.com/23Step/23step/cli/pkg/selfupdate.Version=" + ver +
			" -X github.com/23Step/23step/cli/pkg/selfupdate.Commit=" + commit
		cmd := exec.Command("go", "build", "-trimpath", "-ldflags="+ldflags, "-o", outPath, ".")
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", ver, err, out)
		}
	}

	buildWithVer(binV1, "0.1.0", "1111111")
	buildWithVer(binV2Src, "0.2.0", "2222222")

	v2Bytes, err := os.ReadFile(binV2Src)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(v2Bytes)
	v2SHA := hex.EncodeToString(sum[:])
	asset := "23step-" + runtime.GOOS + "-" + runtime.GOARCH

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dist/manifest.json":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"version": "0.2.0",
				"commit":  "2222222",
				"assets": map[string]any{
					asset: map[string]any{
						"sha256":  v2SHA,
						"size":    len(v2Bytes),
						"version": "0.2.0",
						"commit":  "2222222",
						"url":     "/dist/" + asset,
					},
				},
			})
		case "/dist/" + asset + ".sha256":
			_, _ = w.Write([]byte(v2SHA + "  " + asset + "\n"))
		case "/dist/" + asset:
			_, _ = w.Write(v2Bytes)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)

	// 1. Verify initial version output.
	verOut, err := exec.Command(binV1, "version").CombinedOutput()
	if err != nil {
		t.Fatalf("version v1: %v\n%s", err, verOut)
	}
	if !strings.Contains(string(verOut), "23step 0.1.0 (1111111)") {
		t.Fatalf("unexpected v1 version output: %s", verOut)
	}

	// 2. Verify `23step update --check` detects v2 without replacing v1 yet.
	chkOut, err := exec.Command(binV1, "update", "--check", "--url", ts.URL).CombinedOutput()
	if err != nil {
		t.Fatalf("update --check: %v\n%s", err, chkOut)
	}
	if !strings.Contains(string(chkOut), "update available") {
		t.Fatalf("expected update available, got: %s", chkOut)
	}

	// 3. Trigger automatic detached background update via `23step status`.
	// STEP23_UPDATE_URL controls the update feed independently of STEP23_API
	// and the running daemon's telemetry endpoint (e.g. local 127.0.0.1:8787).
	stateDir := t.TempDir()
	daemonDir := t.TempDir()
	statusRaw, err := json.Marshal(map[string]any{"state": "running", "api": "http://127.0.0.1:8787", "pid": 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(daemonDir, "status.json"), statusRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	statusCmd := exec.Command(binV1, "status", "--state-dir", daemonDir)
	statusCmd.Env = append(os.Environ(),
		"STEP23_API=http://127.0.0.1:8787",
		"STEP23_UPDATE_URL="+ts.URL,
		"STEP23_UPDATE_STATE_DIR="+stateDir,
		"STEP23_UPDATE_CHECK_INTERVAL=0s",
	)
	_ = statusCmd.Run()

	deadline := time.Now().Add(5 * time.Second)
	updated := false
	for time.Now().Before(deadline) {
		out, err := exec.Command(binV1, "version").CombinedOutput()
		if err == nil && strings.Contains(string(out), "23step 0.2.0 (2222222)") {
			updated = true
			break
		}
		time.Sleep(80 * time.Millisecond)
	}
	if !updated {
		out, _ := exec.Command(binV1, "version").CombinedOutput()
		t.Fatalf("detached auto-update did not upgrade binary within timeout; current version: %s", out)
	}
}
