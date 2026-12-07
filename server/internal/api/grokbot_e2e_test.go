package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/23Step/23step/server/internal/tenant"
)

func TestGrokbotTurnAndJoinSessionShareOneRun(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 required")
	}
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	adapter := filepath.Join(repoRoot, "client", "integrations", "grokbot", "23step-grokbot-turn")
	helper := filepath.Join(repoRoot, ".agents", "hooks", "step23_otel.py")

	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go binary required")
	}
	shortTmp, err := os.MkdirTemp("/tmp", "s23gb-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(shortTmp) })

	binPath := filepath.Join(shortTmp, "bin", "23step")
	if err := os.MkdirAll(filepath.Dir(binPath), 0o755); err != nil {
		t.Fatal(err)
	}
	buildCmd := exec.Command(goBin, "build", "-o", binPath, "./cmd/23step")
	buildCmd.Dir = filepath.Join(repoRoot, "client", "cli")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("build 23step: %v\n%s", err, out)
	}

	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	owner := mustPrincipal(t, srv)
	writeKey, _, err := srv.accounts.CreateKey(context.Background(), owner, "grokbot-write", []string{tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}

	home := filepath.Join(shortTmp, "h")
	cfgDir := filepath.Join(home, ".config", "23step")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(cfgDir, "otel-key")
	if err := os.WriteFile(keyFile, []byte(writeKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	baseEnv := []string{
		"HOME=" + home,
		"PATH=" + filepath.Dir(binPath) + ":" + os.Getenv("PATH"),
		"STEP23_HELPER=" + helper,
		"STEP23_OTEL_ENDPOINT=" + ts.URL,
		"STEP23_OTEL_KEY_FILE=" + keyFile,
		"STEP23_BOT=grok",
		"STEP23_DISABLE_RECONCILER=1",
	}

	runTurn := func(args []string, stdin string) map[string]any {
		t.Helper()
		cmd := exec.Command("python3", append([]string{adapter}, args...)...)
		cmd.Env = baseEnv
		cmd.Stdin = strings.NewReader(stdin)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("adapter %v failed: %v\n%s", args, err, out)
		}
		var parsed map[string]any
		if err := json.Unmarshal(out, &parsed); err != nil {
			t.Fatalf("adapter %v json: %v\n%s", args, err, out)
		}
		return parsed
	}

	// 1. Start of turn without passing session_id.
	beginOut := runTurn([]string{"--begin", "-"}, `{"prompt":"Verify pricing page","model":"grok-4"}`)
	runID, _ := beginOut["run_id"].(string)
	sessID, _ := beginOut["session_id"].(string)
	if runID == "" || !strings.HasPrefix(sessID, "grokbot-grok-") {
		t.Fatalf("unexpected --begin output: %+v", beginOut)
	}

	// 2. Start `23step start --join-session` with NO --api and NO --session (exact Grok Bot skill invocation).
	recCmd := exec.Command(binPath, "start", "--headless", "--join-session", "--cdp", "http://127.0.0.1:19", "--token-file", keyFile)
	recCmd.Env = []string{
		"HOME=" + home,
		"PATH=" + os.Getenv("PATH"),
		"STEP23_DISABLE_RECONCILER=1",
	}
	if err := recCmd.Start(); err != nil {
		t.Fatalf("start recorder: %v", err)
	}
	t.Cleanup(func() {
		if recCmd.Process != nil {
			_ = recCmd.Process.Kill()
			_, _ = recCmd.Process.Wait()
		}
	})

	statusPath := filepath.Join(home, ".local", "share", "23step", "status.json")
	deadline := time.Now().Add(5 * time.Second)
	attachedRunID := ""
	for time.Now().Before(deadline) {
		if raw, rerr := os.ReadFile(statusPath); rerr == nil {
			var st struct {
				State string `json:"state"`
				RunID string `json:"run_id"`
			}
			if json.Unmarshal(raw, &st) == nil && st.State == "running" && st.RunID != "" {
				attachedRunID = st.RunID
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	if attachedRunID != runID {
		t.Fatalf("recorder attached to run %q, want turn run %q", attachedRunID, runID)
	}

	// 3. Stop recorder mid-turn with SIGINT (as when browser work finishes); run must remain open!
	if err := recCmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatalf("sigint recorder: %v", err)
	}
	if err := recCmd.Wait(); err != nil {
		t.Fatalf("recorder exit: %v", err)
	}
	recCmd.Process = nil

	midMeta, err := srv.accounts.GetRun(context.Background(), owner, runID)
	if err != nil {
		t.Fatalf("GetRun after recorder detach: %v", err)
	}
	if midMeta.Finalized {
		t.Fatal("run was prematurely finalized when mid-turn recorder stopped")
	}

	// 4. Send --event and --end without session_id; run is finalized once with all trace events.
	evOut := runTurn([]string{"--event", "-"}, `{"events":[{"kind":"tool_call","tool":"Shell","id":"c1","input":"curl -I https://example.com"},{"kind":"tool_result","tool":"Shell","id":"c1","ok":true,"output":"200 OK"}]}`)
	if evOut["run_id"] != runID {
		t.Fatalf("--event run_id=%v, want %s", evOut["run_id"], runID)
	}
	endOut := runTurn([]string{"--end", "-"}, `{"status":"completed","events":[{"kind":"response","text":"Pricing page verified."}]}`)
	if endOut["run_id"] != runID {
		t.Fatalf("--end run_id=%v, want %s", endOut["run_id"], runID)
	}

	finalMeta, err := srv.accounts.GetRun(context.Background(), owner, runID)
	if err != nil {
		t.Fatal(err)
	}
	if !finalMeta.Finalized {
		t.Fatal("expected run to be finalized after --end")
	}
	traces, err := srv.accounts.ListTraceEvents(context.Background(), owner.OrgID, runID)
	if err != nil {
		t.Fatal(err)
	}
	if len(traces) < 4 {
		t.Fatalf("expected prompt + tool_call + tool_result + response on single run %s, got %d events", runID, len(traces))
	}
}
