package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/selfupdate"
)

func TestSanitizeServeArgsRedactsToken(t *testing.T) {
	args, hasTok := sanitizeServeArgs([]string{"--addr", "127.0.0.1:8787", "--token", "super-secret", "--retain", "14d"})
	if !hasTok {
		t.Fatalf("expected hasToken=true")
	}
	got := strings.Join(args, " ")
	if strings.Contains(got, "super-secret") || strings.Contains(got, "--token") {
		t.Fatalf("token leaked in sanitized args: %q", got)
	}
	if got != "--addr 127.0.0.1:8787 --retain 14d" {
		t.Fatalf("unexpected sanitized args: %q", got)
	}

	args2, hasTok2 := sanitizeServeArgs([]string{"--addr=127.0.0.1:8787", "-token=abc123"})
	if !hasTok2 {
		t.Fatalf("expected hasToken=true for -token=")
	}
	if strings.Join(args2, " ") != "--addr=127.0.0.1:8787" {
		t.Fatalf("unexpected sanitized args2: %v", args2)
	}
}

func TestWriteAndCleanupServeState(t *testing.T) {
	dir := t.TempDir()
	path := writeServeState(dir, "127.0.0.1:8787", []string{"--addr", "127.0.0.1:8787", "--token", "secret"})
	if path == "" {
		t.Fatalf("writeServeState returned empty path")
	}
	st, ok := readServeStateFile(path)
	if !ok {
		t.Fatalf("readServeStateFile failed")
	}
	if st.PID != os.Getpid() || st.Addr != "127.0.0.1:8787" || !st.HasTokenArg {
		t.Fatalf("unexpected serve state: %+v", st)
	}
	if strings.Contains(strings.Join(st.Args, " "), "secret") {
		t.Fatalf("token leaked into serve.json args: %v", st.Args)
	}

	// Cleanup with a different PID must leave serve.json intact.
	cleanupServeState(path, os.Getpid()+99999)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("serve.json removed for mismatched pid: %v", err)
	}

	// Cleanup with the matching PID removes serve.json.
	cleanupServeState(path, os.Getpid())
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("serve.json still present after matching cleanup: %v", err)
	}
}

func TestParseProcessTable(t *testing.T) {
	sample := strings.Join([]string{
		" 8782     1 SN   /Users/me/.local/bin/23step serve --addr 127.0.0.1:8787",
		" 9001  5555 S+   23step serve --addr 127.0.0.1:8788 --retain 14d",
		"40412     1 Ss   /Users/me/.local/bin/23step reconcile --api http://127.0.0.1:8787 --watch --idle-exit 15m",
		"40499     1 S    /Users/me/.local/bin/23step reconcile --api http://127.0.0.1:8787",
		"25929     1 Ss   /Users/me/.local/bin/23step start --headless --state-dir /tmp/s23-abc",
		"66288     1 Ss   /opt/homebrew/bin/python3 /tmp/fake-23step start --api http://127.0.0.1:8787",
		"33186     1 S    /Applications/23step Overlay.app/Contents/MacOS/23step Overlay --relaunching",
		"18210     1 S    /Users/me/.local/bin/step23-local-ci --addr 127.0.0.1:2399",
		"99999     1 S    /Users/me/.local/bin/23step update",
	}, "\n")

	svcs := parseProcessTable(sample, 99999)
	if len(svcs) != 4 {
		t.Fatalf("expected 4 services (2 serve, 1 reconcile --watch, 1 start), got %d: %+v", len(svcs), svcs)
	}
	if svcs[0].Kind != "serve" || svcs[0].PID != 8782 || svcs[0].Addr != "127.0.0.1:8787" || svcs[0].Foreground {
		t.Fatalf("unexpected svcs[0]: %+v", svcs[0])
	}
	if svcs[1].Kind != "serve" || svcs[1].PID != 9001 || svcs[1].Addr != "127.0.0.1:8788" || !svcs[1].Foreground {
		t.Fatalf("unexpected svcs[1]: %+v", svcs[1])
	}
	if svcs[2].Kind != "reconcile" || svcs[2].PID != 40412 {
		t.Fatalf("unexpected svcs[2]: %+v", svcs[2])
	}
	if svcs[3].Kind != "start" || svcs[3].PID != 25929 || svcs[3].StateDir != "/tmp/s23-abc" {
		t.Fatalf("unexpected svcs[3]: %+v", svcs[3])
	}
	if !sameBinaryPath(svcs[0].Binary, "/Users/me/.local/bin/23step") {
		t.Fatalf("expected sameBinaryPath to match identical binary path")
	}
	if sameBinaryPath(svcs[0].Binary, "/tmp/other/23step") {
		t.Fatalf("expected sameBinaryPath to reject a different binary prefix")
	}
}

func TestIsRunningVersionStale(t *testing.T) {
	if !isRunningVersionStale("v0.3.3-2-g6f8fc7f", "0.3.7") {
		t.Fatalf("expected v0.3.3-2-g6f8fc7f vs 0.3.7 to be stale")
	}
	if isRunningVersionStale("v0.3.7", "0.3.7") {
		t.Fatalf("expected v0.3.7 vs 0.3.7 not to be stale")
	}
	if isRunningVersionStale("0.3.7+0684d8d", "0.3.7") {
		t.Fatalf("expected 0.3.7+0684d8d vs 0.3.7 not to be stale")
	}
	if isRunningVersionStale("dev", "0.3.7") || isRunningVersionStale("", "0.3.7") {
		t.Fatalf("expected dev/empty versions not to be treated as stale")
	}
}

func TestRestartDiscoveredServices(t *testing.T) {
	var terminated []int
	var spawned []string
	healthCalls := map[string]int{}
	ops := serviceRestartOps{
		terminate: func(pid int) error {
			terminated = append(terminated, pid)
			return nil
		},
		waitExit: func(pid int, timeout time.Duration) bool {
			return true
		},
		probeHealth: func(ctx context.Context, addr string) (bool, string) {
			healthCalls[addr]++
			if addr == "127.0.0.1:8789" {
				// Simulate launchd/systemd supervisor immediately respawning serve.
				return true, "0.3.8"
			}
			// Normal serve: first probe (supervisor check) is down; second probe (after spawn) is up.
			if healthCalls[addr] >= 2 {
				return true, "0.3.8"
			}
			return false, ""
		},
		spawn: func(binPath, subcmd string, args []string, logPath string) (int, error) {
			spawned = append(spawned, subcmd+" "+strings.Join(args, " "))
			return 77000 + len(spawned), nil
		},
	}

	services := []runningService{
		{Kind: "serve", PID: 1001, Addr: "127.0.0.1:8787", Args: []string{"--addr", "127.0.0.1:8787"}},
		{Kind: "serve", PID: 1002, Addr: "127.0.0.1:8788", Args: []string{"--addr", "127.0.0.1:8788"}, Foreground: true},
		{Kind: "serve", PID: 1003, Addr: "127.0.0.1:8789", Args: []string{"--addr", "127.0.0.1:8789"}},
		{Kind: "serve", PID: 1004, Addr: "127.0.0.1:8790", HasTokenArg: true},
		{Kind: "reconcile", PID: 2001, Args: []string{"--api", "http://127.0.0.1:8787", "--watch"}},
		{Kind: "start", PID: 3001, StateDir: "/tmp/s23-session"},
	}

	res := restartDiscoveredServices(services, "/usr/local/bin/23step", false, false, ops)
	if len(res) != 6 {
		t.Fatalf("expected 6 results, got %d", len(res))
	}
	if res[0].Action != "restarted" || res[0].NewPID != 77001 || res[0].NewVersion != "0.3.8" {
		t.Fatalf("unexpected bg serve result: %+v", res[0])
	}
	if res[1].Action != "manual" || !strings.Contains(res[1].Detail, "foreground") {
		t.Fatalf("expected foreground serve to require manual/explicit restart, got: %+v", res[1])
	}
	if res[2].Action != "restarted_by_supervisor" || res[2].NewVersion != "0.3.8" {
		t.Fatalf("expected supervisor-restarted serve, got: %+v", res[2])
	}
	if res[3].Action != "manual" || !strings.Contains(res[3].Detail, "--token") {
		t.Fatalf("expected --token serve to stay manual, got: %+v", res[3])
	}
	if res[4].Action != "restarted" || res[4].NewPID != 77002 {
		t.Fatalf("expected reconcile restarted, got: %+v", res[4])
	}
	if res[5].Action != "active_capture" || !strings.Contains(res[5].RestartCommand, "--state-dir /tmp/s23-session") {
		t.Fatalf("expected active start left running with stop hint, got: %+v", res[5])
	}
	if len(spawned) != 2 {
		t.Fatalf("expected 2 detached spawns (serve + reconcile), got %v", spawned)
	}

	// Verify --no-restart never terminates or spawns anything.
	terminated = nil
	spawned = nil
	noRes := restartDiscoveredServices(services[:1], "/usr/local/bin/23step", false, true, ops)
	if len(terminated) != 0 || len(spawned) != 0 || noRes[0].Action != "manual" {
		t.Fatalf("--no-restart should only produce manual hint: term=%v spawn=%v res=%+v", terminated, spawned, noRes)
	}

	// Verify foreground serve with SupportsExecReload reloads in-place without terminate/spawn.
	var reloaded []int
	terminated = nil
	spawned = nil
	reloadOps := ops
	reloadOps.reload = func(pid int) error {
		reloaded = append(reloaded, pid)
		return nil
	}
	reloadOps.probeHealth = func(ctx context.Context, addr string) (bool, string) {
		return true, "0.4.26"
	}
	fgReloadRes := restartDiscoveredServices([]runningService{
		{
			Kind:               "serve",
			PID:                4242,
			Addr:               "127.0.0.1:8787",
			Version:            "0.4.25",
			Foreground:         true,
			SupportsExecReload: true,
		},
	}, "/usr/local/bin/23step", false, false, reloadOps)
	if len(fgReloadRes) != 1 || fgReloadRes[0].Action != "reloaded" || fgReloadRes[0].NewPID != 4242 || fgReloadRes[0].NewVersion != "0.4.26" {
		t.Fatalf("expected in-place foreground reload, got %+v", fgReloadRes)
	}
	if len(reloaded) != 1 || reloaded[0] != 4242 || len(terminated) != 0 || len(spawned) != 0 {
		t.Fatalf("unexpected ops during in-place reload: reloaded=%v term=%v spawn=%v", reloaded, terminated, spawned)
	}
}

func TestRenderUpdateCLIOutputFormatsRestartAndStaleHints(t *testing.T) {
	var buf bytes.Buffer
	renderUpdateCLIOutput(&buf, selfupdate.CheckResult{
		CurrentVersion: "0.3.7",
		CurrentSHA256:  "abcdef1234567890",
		Updated:        false,
	}, false, false, []serviceActionResult{
		{
			Kind:           "serve",
			PID:            8782,
			Addr:           "127.0.0.1:8787",
			OldVersion:     "v0.3.3-2-g6f8fc7f",
			Action:         "stale",
			RestartCommand: "kill 8782 && nohup 23step serve --addr 127.0.0.1:8787 >> ~/.local/share/23step/serve.log 2>&1 &",
		},
	}, "")
	out := buf.String()
	for _, want := range []string{
		"23step is already up to date (0.3.7",
		"running 23step serve (pid 8782, http://127.0.0.1:8787) is still on v0.3.3-2-g6f8fc7f",
		"23step update --restart",
		"kill 8782 && nohup 23step serve --addr 127.0.0.1:8787",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in output:\n%s", want, out)
		}
	}

	buf.Reset()
	renderUpdateCLIOutput(&buf, selfupdate.CheckResult{
		UpdateAvailable: true,
		ManagedBy:       "homebrew",
		UpgradeCommand:  "brew update && brew upgrade 23step",
	}, false, false, []serviceActionResult{
		{Kind: "serve", PID: 8782, Addr: "127.0.0.1:8787", Action: "manual"},
	}, "")
	if !strings.Contains(buf.String(), "23step update --restart") {
		t.Fatalf("expected restart note after package-manager hint, got:\n%s", buf.String())
	}
}

func TestBuiltDaemonUpdateRestartsLocalServer(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("unix-only end-to-end restart test")
	}
	dir := t.TempDir()
	localDataDir := filepath.Join(dir, "local-data")
	binPath := filepath.Join(dir, "23step")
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

	buildWithVer(binPath, "0.1.0", "1111111")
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

	// Pick a free loopback port for the test server.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	// Launch v1 `23step serve` detached so it runs cleanly in the background.
	srvCmd := exec.Command(binPath, "serve", "--addr", addr, "--data", localDataDir)
	srvCmd.Env = append(os.Environ(),
		"HOME="+dir,
		"XDG_DATA_HOME="+filepath.Join(dir, "xdg-data"),
		"STEP23_LOCAL_DIR="+localDataDir,
	)
	detachServiceCmd(srvCmd)
	if err := srvCmd.Start(); err != nil {
		t.Fatalf("start v1 serve: %v", err)
	}
	registerDetachedServeCleanup(t, srvCmd, dir, localDataDir, addr)

	// Wait for v1 /health to respond with 0.1.0.
	readyV1 := false
	for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); time.Sleep(60 * time.Millisecond) {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		ok, ver := probeLocalServerHealth(ctx, addr)
		cancel()
		if ok && ver == "0.1.0" {
			readyV1 = true
			break
		}
	}
	if !readyV1 {
		t.Fatalf("v1 23step serve did not become healthy on %s", addr)
	}

	// Run `23step update --url <ts.URL>` — should upgrade binary to 0.2.0 AND restart serve.
	updCmd := exec.Command(binPath, "update", "--url", ts.URL)
	updCmd.Env = append(os.Environ(),
		"HOME="+dir,
		"XDG_DATA_HOME="+filepath.Join(dir, "xdg-data"),
		"STEP23_LOCAL_DIR="+localDataDir,
		"STEP23_UPDATE_STATE_DIR="+filepath.Join(dir, "upd-state"),
	)
	out, err := updCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("23step update failed: %v\n%s", err, out)
	}
	outStr := string(out)
	if !strings.Contains(outStr, "updated ") || !strings.Contains(outStr, "restarted 23step serve") || !strings.Contains(outStr, addr) {
		t.Fatalf("expected update + serve restart output for %s, got:\n%s", addr, outStr)
	}
	if strings.Contains(outStr, "127.0.0.1:8787") {
		t.Fatalf("test update unexpectedly touched another installation on 127.0.0.1:8787:\n%s", outStr)
	}

	// Confirm the restarted server is now serving v0.2.0!
	gotV2 := false
	var lastVer string
	for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); time.Sleep(80 * time.Millisecond) {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		ok, ver := probeLocalServerHealth(ctx, addr)
		cancel()
		if ok {
			lastVer = ver
			if ver == "0.2.0" {
				gotV2 = true
				break
			}
		}
	}
	if !gotV2 {
		t.Fatalf("expected restarted serve /health version 0.2.0, got %q (update output:\n%s)", lastVer, outStr)
	}
}

func TestSharedUpdatePrefsAndSkipLogic(t *testing.T) {
	prefsFile := filepath.Join(t.TempDir(), "preferences.json")
	t.Setenv("STEP23_PREFS_FILE", prefsFile)
	t.Setenv("STEP23_AUTO_UPDATE", "")

	raw := `{"showProgressBar": true, "skipped_update_version": "v0.3.8", "auto_update": true}`
	if err := os.WriteFile(prefsFile, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	prefs := readSharedUpdatePrefs()
	if prefs.SkippedVersion != "0.3.8" {
		t.Fatalf("SkippedVersion = %q, want 0.3.8", prefs.SkippedVersion)
	}
	if !shouldSkipAutoUpdateForPrefs(prefs, "0.3.8") {
		t.Fatalf("expected 0.3.8 to be skipped")
	}
	if !shouldSkipAutoUpdateForPrefs(prefs, "v0.3.8") {
		t.Fatalf("expected v0.3.8 to be skipped")
	}
	if shouldSkipAutoUpdateForPrefs(prefs, "0.3.9") {
		t.Fatalf("expected newer release 0.3.9 NOT to be skipped")
	}

	// Clearing matched skipped version removes skipped_update_version while preserving other keys.
	clearSharedSkippedUpdateVersionIfMatched("0.3.8")
	after := readSharedUpdatePrefs()
	if after.SkippedVersion != "" {
		t.Fatalf("expected SkippedVersion cleared, got %q", after.SkippedVersion)
	}
	afterRaw, err := os.ReadFile(prefsFile)
	if err != nil || !strings.Contains(string(afterRaw), `"showProgressBar": true`) {
		t.Fatalf("expected other preferences preserved, got: %s (%v)", afterRaw, err)
	}

	// auto_update: false disables background auto-update unless STEP23_AUTO_UPDATE is explicitly set.
	if err := os.WriteFile(prefsFile, []byte(`{"auto_update": false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	offPrefs := readSharedUpdatePrefs()
	if !shouldSkipAutoUpdateForPrefs(offPrefs, "0.3.9") {
		t.Fatalf("expected auto_update=false to disable background auto-update")
	}
	t.Setenv("STEP23_AUTO_UPDATE", "1")
	if shouldSkipAutoUpdateForPrefs(offPrefs, "0.3.9") {
		t.Fatalf("expected STEP23_AUTO_UPDATE=1 to override auto_update=false")
	}
}

func TestBuiltServeAutoUpdatesItselfAndRestartsToV2(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("unix-only end-to-end auto-update test")
	}
	dir := t.TempDir()
	localDataDir := filepath.Join(dir, "local-data")
	prefsFile := filepath.Join(dir, "preferences.json")
	binPath := filepath.Join(dir, "23step")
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

	buildWithVer(binPath, "0.1.0", "1111111")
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

	// 1. Verify skipped_update_version in shared preferences prevents background auto-update to 0.2.0.
	if err := os.WriteFile(prefsFile, []byte(`{"skipped_update_version": "0.2.0"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	skipCmd := exec.Command(binPath, selfupdate.InternalAutoUpdateSubcommand, "--url", ts.URL)
	skipCmd.Env = append(os.Environ(),
		"HOME="+dir,
		"STEP23_PREFS_FILE="+prefsFile,
		"STEP23_UPDATE_STATE_DIR="+filepath.Join(dir, "skip-state"),
	)
	if out, err := skipCmd.CombinedOutput(); err != nil {
		t.Fatalf("internal auto-update (skipped): %v\n%s", err, out)
	}
	if vOut, err := exec.Command(binPath, "version").CombinedOutput(); err != nil || !strings.Contains(string(vOut), "23step 0.1.0") {
		t.Fatalf("expected binary to remain 0.1.0 when 0.2.0 is skipped, got: %s (%v)", vOut, err)
	}

	// 2. Clear skip and launch detached v1 `23step serve`: its periodic background
	// auto-update loop must upgrade the CLI binary AND restart `serve` onto 0.2.0 automatically.
	_ = os.Remove(prefsFile)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	srvCmd := exec.Command(binPath, "serve", "--addr", addr, "--data", localDataDir)
	srvCmd.Env = append(os.Environ(),
		"HOME="+dir,
		"XDG_DATA_HOME="+filepath.Join(dir, "xdg-data"),
		"STEP23_LOCAL_DIR="+localDataDir,
		"STEP23_PREFS_FILE="+prefsFile,
		"STEP23_UPDATE_URL="+ts.URL,
		"STEP23_UPDATE_STATE_DIR="+filepath.Join(dir, "auto-state"),
		"STEP23_UPDATE_INITIAL_DELAY=150ms",
		"STEP23_UPDATE_CHECK_INTERVAL=250ms",
	)
	detachServiceCmd(srvCmd)
	if err := srvCmd.Start(); err != nil {
		t.Fatalf("start v1 serve: %v", err)
	}
	registerDetachedServeCleanup(t, srvCmd, dir, localDataDir, addr)

	// Wait for automatic background upgrade + serve restart to reach 0.2.0.
	gotV2 := false
	var lastVer string
	for deadline := time.Now().Add(8 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		ok, ver := probeLocalServerHealth(ctx, addr)
		cancel()
		if ok {
			lastVer = ver
			if ver == "0.2.0" {
				gotV2 = true
				break
			}
		}
	}
	if !gotV2 {
		vOut, _ := exec.Command(binPath, "version").CombinedOutput()
		t.Fatalf("expected serve to auto-update itself to 0.2.0; last /health=%q, disk version=%s", lastVer, vOut)
	}
}

func registerDetachedServeCleanup(t *testing.T, srvCmd *exec.Cmd, dir, localDataDir, addr string) {
	t.Helper()
	oldPID := srvCmd.Process.Pid
	t.Cleanup(func() {
		forceStop := func(pid int) {
			if pid <= 1 {
				return
			}
			_ = terminateProcess(pid)
			if !waitForProcessExit(pid, 2*time.Second) {
				if p, err := os.FindProcess(pid); err == nil {
					_ = p.Kill()
				}
				waitForProcessExit(pid, 2*time.Second)
			}
		}
		evalDir := dir
		if r, err := filepath.EvalSymlinks(dir); err == nil && r != "" {
			evalDir = r
		}
		matchesTestDir := func(p string) bool {
			return p != "" && (strings.Contains(p, dir) || strings.Contains(p, evalDir))
		}
		// Kill any in-flight detached helper (e.g. `__internal-auto-update`)
		// running from this test's TempDir so it cannot respawn `serve` after
		// we stop the active server.
		sweepTempDirProcs := func() {
			if runtime.GOOS == "windows" {
				return
			}
			out, err := exec.Command("ps", "-u", strconv.Itoa(os.Getuid()), "-o", "pid=,args=").Output()
			if err != nil {
				return
			}
			selfPID := os.Getpid()
			for _, line := range strings.Split(string(out), "\n") {
				line = strings.TrimSpace(line)
				if line == "" {
					continue
				}
				pidStr, rest, ok := strings.Cut(line, " ")
				if !ok {
					continue
				}
				pid, err := strconv.Atoi(strings.TrimSpace(pidStr))
				if err != nil || pid <= 1 || pid == selfPID {
					continue
				}
				if matchesTestDir(rest) {
					forceStop(pid)
				}
			}
		}
		sweepTempDirProcs()
		if st, ok := readServeStateFile(filepath.Join(localDataDir, serveStateFileName)); ok && st.PID > 0 {
			forceStop(st.PID)
		}
		forceStop(oldPID)
		_ = srvCmd.Wait()
		// Sweep again to catch any restarted v2 process launched mid-shutdown.
		if st, ok := readServeStateFile(filepath.Join(localDataDir, serveStateFileName)); ok && st.PID > 0 {
			forceStop(st.PID)
		}
		for _, svc := range listUserStep23Processes() {
			if matchesTestDir(svc.Binary) || matchesTestDir(svc.DataDir) || (svc.Kind == "serve" && svc.Addr == addr) {
				forceStop(svc.PID)
			}
		}
		sweepTempDirProcs()
	})
}
