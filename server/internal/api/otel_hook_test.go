package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
)

// recordedCursorPrompt is a Cursor beforeSubmitPrompt payload. otel-hook 0.15.0
// turns conversation_id into gen_ai.conversation.id and the prompt into
// gen_ai.input.messages when IDE_OTEL_CAPTURE_TEXT is set.
const recordedCursorPrompt = `{"hook_event_name":"beforeSubmitPrompt","conversation_id":"conv-e2e","prompt":"record this prompt sk_live_zzzzzzzzzzzz"}`

func TestOTLPHookEndToEnd(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Fatal("python3 is required")
	}
	if home, err := os.UserHomeDir(); err == nil {
		os.Setenv("PATH", strings.Join([]string{
			filepath.Join(home, ".local", "bin"),
			filepath.Join(home, ".23step", "venv", "bin"),
			os.Getenv("PATH"),
		}, string(os.PathListSeparator)))
	}
	if _, err := exec.LookPath("otel-hook"); err != nil {
		t.Fatal("otel-hook 0.15.0 is not installed")
	}
	script := filepath.Clean("../../../.cursor/hooks/step23_otel.py")
	if _, err := os.Stat(script); err != nil {
		t.Fatal(err)
	}
	ts := newStoppedServer(t, Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner,
	})

	stateRoot := t.TempDir()
	silent := exec.Command("python3", script)
	silent.Stdin = strings.NewReader(recordedCursorPrompt)
	silent.Env = append(os.Environ(), "STEP23_STATE_ROOT="+stateRoot, "STEP23_OTEL_KEY=", "STEP23_OTEL_ENDPOINT="+ts.URL)
	if out, err := silent.CombinedOutput(); err != nil {
		t.Fatalf("unset key blocked the agent: %v %s", err, out)
	}
	page := sessionReq(t, http.MethodGet, ts.URL+"/app/steps", "", testOwner)
	if strings.Contains(readBody(t, page), "record this prompt") {
		t.Fatal("unset key still exported")
	}

	cmd := exec.Command("python3", script)
	cmd.Stdin = strings.NewReader(recordedCursorPrompt)
	cmd.Env = append(os.Environ(),
		"STEP23_STATE_ROOT="+stateRoot,
		"STEP23_OTEL_KEY="+testToken,
		"STEP23_OTEL_ENDPOINT="+ts.URL,
		"STEP23_OTEL_TIMEOUT=20",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("hook: %v %s", out, err)
	}
	page = sessionReq(t, http.MethodGet, ts.URL+"/app/steps", "", testOwner)
	body := readBody(t, page)
	if !strings.Contains(body, "record this prompt") || strings.Contains(body, "sk_live_zzzzzzzzzzzz") {
		t.Fatalf("hook export missing or leaked a secret\n%s", body)
	}
	if !strings.Contains(body, "[redacted]") {
		t.Fatal("hook export was not redacted")
	}
}

func TestGeminiHookEndToEnd(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Fatal("python3 is required")
	}
	script := filepath.Clean("../../../.agents/hooks/step23_otel.py")
	if _, err := os.Stat(script); err != nil {
		t.Fatal(err)
	}
	ts := newStoppedServer(t, Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner,
	})

	transcript := filepath.Join(t.TempDir(), "transcript.jsonl")
	transcriptLines := strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","created_at":"2026-11-19T16:51:13Z","content":"<USER_REQUEST>\ncapture gemini prompt sk_live_zzzzzzzzzzzz\n</USER_REQUEST>"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-11-19T16:51:14Z","model":"gemini-4-argon","input_tokens":1400,"cache_read_tokens":500,"output_tokens":100,"thinking":"checking gemini trace hook","content":"Gemini traces are working."}`,
	}, "\n") + "\n"
	if err := os.WriteFile(transcript, []byte(transcriptLines), 0o600); err != nil {
		t.Fatal(err)
	}

	stateRoot := t.TempDir()
	preToolPayload := `{"hookEventName":"PreToolUse","conversationId":"gemini-conv-e2e","stepIdx":1,"toolCall":{"id":"tc-1","name":"run_command","args":{"CommandLine":"ls -la"}}}`
	silent := exec.Command("python3", script)
	silent.Stdin = strings.NewReader(preToolPayload)
	silent.Env = append(os.Environ(), "STEP23_STATE_ROOT="+stateRoot, "STEP23_OTEL_KEY=", "STEP23_OTEL_ENDPOINT="+ts.URL)
	out, err := silent.CombinedOutput()
	if err != nil {
		t.Fatalf("unset key blocked the agent: %v %s", err, out)
	}
	if strings.TrimSpace(string(out)) != `{"decision": "allow"}` {
		t.Fatalf("expected PreToolUse allow decision on stdout, got %q", string(out))
	}

	env := append(os.Environ(),
		"HOME="+t.TempDir(),
		"STEP23_STATE_ROOT="+stateRoot,
		"STEP23_OTEL_KEY="+testToken,
		"STEP23_OTEL_ENDPOINT="+ts.URL,
		"STEP23_OTEL_TIMEOUT=20",
	)
	// Bare SessionStart before any prompt must not create an empty "Agent step" run.
	sessCmd := exec.Command("python3", script)
	sessCmd.Stdin = strings.NewReader(`{"hookEventName":"SessionStart","conversationId":"gemini-conv-e2e"}`)
	sessCmd.Env = env
	if sessOut, err := sessCmd.CombinedOutput(); err != nil {
		t.Fatalf("SessionStart hook: %v %s", err, sessOut)
	}
	snapBeforeRes := authed(t, ts, http.MethodGet, "/app/live/snapshot", "")
	var snapBefore livePayload
	if err := decodeJSON(t, snapBeforeRes, &snapBefore); err != nil {
		t.Fatal(err)
	}
	if len(snapBefore.Agents) != 0 {
		t.Fatalf("bare SessionStart created premature live run: %+v", snapBefore.Agents)
	}

	preInvCmd := exec.Command("python3", script)
	preInvCmd.Stdin = strings.NewReader(`{"hookEventName":"PreInvocation","conversationId":"gemini-conv-e2e","invocationNum":1,"lastUserInput":"<USER_REQUEST>\ncapture gemini prompt sk_live_zzzzzzzzzzzz\n</USER_REQUEST>","transcriptPath":` + `"` + filepath.ToSlash(transcript) + `"}`)
	preInvCmd.Env = env
	preInvRaw, err := preInvCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("PreInvocation hook: %v %s", err, preInvRaw)
	}
	var preInvOut struct {
		InjectSteps []struct {
			SystemMessage struct {
				SystemMessage string `json:"systemMessage"`
			} `json:"systemMessage"`
		} `json:"injectSteps"`
	}
	if err := json.Unmarshal(preInvRaw, &preInvOut); err != nil {
		t.Fatalf("PreInvocation stdout JSON: %v (%s)", err, preInvRaw)
	}
	if len(preInvOut.InjectSteps) != 0 {
		t.Fatalf("expected default PreInvocation not to inject opt-in step link, got %s", preInvRaw)
	}

	for _, tc := range []struct {
		payload string
		wantOut string
	}{
		{
			payload: preToolPayload,
			wantOut: `{"decision": "allow"}`,
		},
		{
			payload: `{"hookEventName":"PostToolUse","conversationId":"gemini-conv-e2e","stepIdx":1,"toolCall":{"id":"tc-1","name":"run_command","args":{"CommandLine":"ls -la"}},"toolResponse":"README.md"}`,
			wantOut: `{}`,
		},
		{
			payload: `{"hookEventName":"Stop","conversationId":"gemini-conv-e2e","transcriptPath":` + `"` + filepath.ToSlash(transcript) + `"}`,
			wantOut: `{"decision": "allow"}`,
		},
	} {
		cmd := exec.Command("python3", script)
		cmd.Stdin = strings.NewReader(tc.payload)
		cmd.Env = env
		gotOut, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("hook: %v %s", err, gotOut)
		}
		if strings.TrimSpace(string(gotOut)) != tc.wantOut {
			t.Fatalf("stdout = %q, want %q", string(gotOut), tc.wantOut)
		}
	}

	page := sessionReq(t, http.MethodGet, ts.URL+"/app/steps", "", testOwner)
	body := readBody(t, page)
	if !strings.Contains(body, "capture gemini prompt") || strings.Contains(body, "sk_live_zzzzzzzzzzzz") || !strings.Contains(body, "[redacted]") {
		t.Fatalf("gemini prompt missing or leaked a secret\n%s", body)
	}
	if !strings.Contains(body, "2k tokens") {
		t.Fatalf("steps list missing token summary\n%s", body)
	}

	share := authed(t, ts, http.MethodPost, "/runs/"+runIDFromList(t, ts)+"/share", "{}")
	var shared struct {
		ShareID string `json:"share_id"`
	}
	if err := decodeJSON(t, share, &shared); err != nil {
		t.Fatal(err)
	}
	doc := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shared.ShareID+".json", "", testOwner)
	docBody := readBody(t, doc)
	for _, needle := range []string{
		`"kind":"user_prompt"`,
		`"kind":"tool_call"`,
		`"kind":"tool_result"`,
		`"kind":"thought"`,
		`"kind":"assistant_response"`,
		`"checking gemini trace hook"`,
		`"Gemini traces are working."`,
		`"model":"gemini-4-argon"`,
		`"token_usage":{"input_tokens":1400,"output_tokens":100,"cache_read_tokens":500,"total_tokens":2000}`,
	} {
		if !strings.Contains(docBody, needle) {
			t.Fatalf("step json missing %s:\n%s", needle, docBody)
		}
	}
}

func TestGeminiHookCapturesHeadlessChromeScreenshotsSeamlessly(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Fatal("python3 is required")
	}
	requireChrome(t)
	script := filepath.Clean("../../../.agents/hooks/step23_otel.py")
	if _, err := os.Stat(script); err != nil {
		t.Fatal(err)
	}

	distName := "23step-" + runtime.GOOS + "-" + runtime.GOARCH
	binSrc := filepath.Clean("../../dist/" + distName)
	if _, err := os.Stat(binSrc); err != nil {
		if goBin, gerr := exec.LookPath("go"); gerr == nil {
			tmpBin := filepath.Join(t.TempDir(), distName)
			build := exec.Command(goBin, "build", "-trimpath", "-o", tmpBin, "./cmd/23step")
			build.Dir = filepath.Clean("../../../cli")
			build.Env = append(os.Environ(), "CGO_ENABLED=0")
			if out, berr := build.CombinedOutput(); berr != nil {
				t.Fatalf("build 23step: %v\n%s", berr, out)
			}
			binSrc = tmpBin
		} else {
			t.Skipf("no prebuilt %s and go is not on PATH", distName)
		}
	}
	binBytes, err := os.ReadFile(binSrc)
	if err != nil {
		t.Fatal(err)
	}
	distDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(distDir, distName), binBytes, 0o755); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(binBytes)
	sumText := hex.EncodeToString(sum[:]) + "  " + distName + "\n"
	if err := os.WriteFile(filepath.Join(distDir, distName+".sha256"), []byte(sumText), 0o644); err != nil {
		t.Fatal(err)
	}

	ts := newStoppedServer(t, Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		DistDir: distDir, OwnerEmail: testOwner,
	})

	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, `<!doctype html><title>Seamless Repo Step</title>
<body style="margin:0;background:#1d4ed8"><h1 style="color:#fff">Captured</h1></body>`)
	}))
	t.Cleanup(site.Close)

	port, wsURL, _ := launchChrome(t, "--remote-debugging-port=0")
	cdpBase := "http://127.0.0.1:" + strconv.Itoa(port)

	transcript := filepath.Join(t.TempDir(), "transcript.jsonl")
	transcriptLines := strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","created_at":"2026-11-20T01:00:00Z","content":"<USER_REQUEST>\ninspect local page with headless chrome\n</USER_REQUEST>"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-11-20T01:00:02Z","model":"gemini-4-carbon","thinking":"opening headless chrome","content":"Checked the page visually."}`,
	}, "\n") + "\n"
	if err := os.WriteFile(transcript, []byte(transcriptLines), 0o600); err != nil {
		t.Fatal(err)
	}

	// Empty HOME and explicit STEP23_BIN="" verify zero-setup download from /dist/<os>-<arch>
	// when running outside a repo dist directory too; pass STEP23_BIN=downloaded cache path via HOME.
	cleanHome := t.TempDir()
	stateRoot := t.TempDir()
	convID := "seamless-headless-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	// Use the binary this test just built. A stale 23step on PATH supports
	// --headless but does not upload frames to this server, and a loopback
	// endpoint does not trigger a /dist download.
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + cleanHome,
		"STEP23_BIN=" + filepath.Join(distDir, distName),
		"STEP23_STATE_ROOT=" + stateRoot,
		"STEP23_OTEL_KEY=" + testToken,
		"STEP23_OTEL_ENDPOINT=" + ts.URL,
		"STEP23_OTEL_TIMEOUT=10",
		"STEP23_CDP_URL=" + cdpBase,
	}
	runHook := func(payload string) {
		t.Helper()
		cmd := exec.Command("python3", script)
		cmd.Stdin = strings.NewReader(payload)
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("hook failed: %v %s", err, out)
		}
	}

	// 1. PreInvocation auto-starts 23step --headless in the background.
	runHook(`{"hookEventName":"PreInvocation","conversationId":"` + convID + `","invocationNum":1,"lastUserInput":"<USER_REQUEST>\ninspect local page with headless chrome\n</USER_REQUEST>","transcriptPath":"` + filepath.ToSlash(transcript) + `"}`)

	// 2. Agent navigates headless Chrome during tool execution; 23step captures the frame automatically.
	runHook(`{"hookEventName":"PreToolUse","conversationId":"` + convID + `","stepIdx":1,"toolCall":{"id":"tc-1","name":"run_command","args":{"CommandLine":"chrome --headless --remote-debugging-port=` + strconv.Itoa(port) + `"}}}`)
	_ = cdpResult(t, wsURL, "Page.navigate", map[string]any{"url": site.URL + "/check"})
	waitJS(t, wsURL, `document.readyState === "complete" && document.title === "Seamless Repo Step"`)
	time.Sleep(800 * time.Millisecond)
	runHook(`{"hookEventName":"PostToolUse","conversationId":"` + convID + `","stepIdx":1,"toolCall":{"id":"tc-1","name":"run_command","args":{"CommandLine":"chrome --headless"}},"toolResponse":"ok"}`)

	// 3. Stop exports final response spans and stops/finalizes the 23step daemon.
	runHook(`{"hookEventName":"Stop","conversationId":"` + convID + `","transcriptPath":"` + filepath.ToSlash(transcript) + `"}`)

	runID := runIDFromList(t, ts)
	share := authed(t, ts, http.MethodPost, "/runs/"+runID+"/share", "{}")
	var shared struct {
		ShareID string `json:"share_id"`
	}
	if err := decodeJSON(t, share, &shared); err != nil {
		t.Fatal(err)
	}
	docRes := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shared.ShareID+".json", "", testOwner)
	docBody := readBody(t, docRes)
	var doc struct {
		Finalized bool `json:"finalized"`
		Frames    []struct {
			Seq         int    `json:"seq"`
			WindowTitle string `json:"window_title"`
			URL         string `json:"url"`
		} `json:"frames"`
	}
	if err := json.Unmarshal([]byte(docBody), &doc); err != nil {
		t.Fatalf("unmarshal step doc: %v\n%s", err, docBody)
	}
	if !doc.Finalized {
		t.Fatalf("expected step to be finalized on Stop:\n%s", docBody)
	}
	if len(doc.Frames) == 0 {
		t.Fatalf("expected headless Chrome screenshot frames in step, got 0:\n%s", docBody)
	}
	for _, needle := range []string{
		`"kind":"user_prompt"`,
		`"kind":"tool_call"`,
		`"kind":"assistant_response"`,
		`"Seamless Repo Step"`,
	} {
		if !strings.Contains(docBody, needle) {
			t.Fatalf("step missing %s:\n%s", needle, docBody)
		}
	}
}

func hookStateDirInRoot(stateRoot, sessionID string) string {
	sum := sha256.Sum256([]byte(sessionID))
	return filepath.Join(stateRoot, "s23-"+strconv.Itoa(os.Getuid())+"-"+hex.EncodeToString(sum[:])[:12])
}

func hookStateDirForTest(t *testing.T, sessionID string) string {
	t.Helper()
	return hookStateDirInRoot("/tmp", sessionID)
}

func daemonLockHeld(stateDir string) bool {
	lockPath := filepath.Join(stateDir, "23step.lock")
	f, err := os.OpenFile(lockPath, os.O_RDWR, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return true
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false
}

func buildHookTestDist(t *testing.T) (string, string) {
	t.Helper()
	script := filepath.Clean("../../../.agents/hooks/step23_otel.py")
	if _, err := os.Stat(script); err != nil {
		t.Fatal(err)
	}
	distName := "23step-" + runtime.GOOS + "-" + runtime.GOARCH
	binPath := filepath.Join(t.TempDir(), distName)
	if goBin, gerr := exec.LookPath("go"); gerr == nil {
		build := exec.Command(goBin, "build", "-trimpath", "-o", binPath, "./cmd/23step")
		build.Dir = filepath.Clean("../../../cli")
		build.Env = append(os.Environ(), "CGO_ENABLED=0")
		if out, berr := build.CombinedOutput(); berr != nil {
			t.Fatalf("build 23step: %v\n%s", berr, out)
		}
	} else {
		binSrc := filepath.Clean("../../dist/" + distName)
		binBytes, err := os.ReadFile(binSrc)
		if err != nil {
			t.Skipf("no go binary on PATH and no prebuilt %s", distName)
		}
		if err := os.WriteFile(binPath, binBytes, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return script, binPath
}

func TestHookStopsDaemonWhenTracesExportTimesOut(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Fatal("python3 is required")
	}
	script, binPath := buildHookTestDist(t)

	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	var stallTraces atomic.Bool
	baseHandler := srv.Handler()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/traces" && stallTraces.Load() {
			time.Sleep(900 * time.Millisecond)
		}
		baseHandler.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)

	stateRoot := t.TempDir()
	convID := "timeout-stop-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	sessionID := "gemini-agent-" + convID
	stateDir := hookStateDirInRoot(stateRoot, sessionID)

	runHook := func(timeoutSec string, payload string) {
		t.Helper()
		cmd := exec.Command("python3", script)
		cmd.Stdin = strings.NewReader(payload)
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"),
			"HOME=" + t.TempDir(),
			"STEP23_STATE_ROOT=" + stateRoot,
			"STEP23_BIN=" + binPath,
			"STEP23_OTEL_KEY=" + testToken,
			"STEP23_OTEL_ENDPOINT=" + ts.URL,
			"STEP23_OTEL_TIMEOUT=" + timeoutSec,
		}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("hook failed: %v %s", err, out)
		}
	}

	runHook("3", `{"hookEventName":"PreInvocation","conversationId":"`+convID+`","invocationNum":1,"lastUserInput":"<USER_REQUEST>\nverify timeout stop\n</USER_REQUEST>"}`)
	runHook("3", `{"hookEventName":"PreToolUse","conversationId":"`+convID+`","stepIdx":1,"toolCall":{"id":"tc-1","name":"run_command","args":{"CommandLine":"chrome --headless --remote-debugging-port=19444"}}}`)

	if !daemonLockHeld(stateDir) {
		t.Fatal("expected 23step daemon to be running after browser PreToolUse")
	}

	// Simulate /v1/traces timing out during Stop; stop_daemon must still execute.
	stallTraces.Store(true)
	runHook("0.2", `{"hookEventName":"Stop","conversationId":"`+convID+`","terminationReason":"NO_TOOL_CALL"}`)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && daemonLockHeld(stateDir) {
		time.Sleep(50 * time.Millisecond)
	}
	if daemonLockHeld(stateDir) {
		t.Fatal("23step daemon remained alive after Stop when /v1/traces timed out")
	}
}

func TestHookIsolatesScreenshotsAcrossConcurrentPrompts(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Fatal("python3 is required")
	}
	requireChrome(t)
	script, binPath := buildHookTestDist(t)

	ts := newStoppedServer(t, Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner,
	})

	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.URL.Path == "/prev" {
			_, _ = io.WriteString(w, `<!doctype html><title>Prev Session Page</title><body style="background:#0f766e"><h1>Prev</h1></body>`)
			return
		}
		_, _ = io.WriteString(w, `<!doctype html><title>23step Overlay Settings</title><body style="background:#7c3aed"><h1>Settings</h1></body>`)
	}))
	t.Cleanup(site.Close)

	port, wsURL, _ := launchChrome(t, "--remote-debugging-port=0")

	// Script file whose CDP port is only inside the script (matching verify_settings.mjs).
	verifyScript := filepath.Join(t.TempDir(), "verify_settings.mjs")
	scriptBody := `const url = "http://127.0.0.1:` + strconv.Itoa(port) + `/json/list"; console.log(url);`
	if err := os.WriteFile(verifyScript, []byte(scriptBody), 0o600); err != nil {
		t.Fatal(err)
	}

	stateRoot := t.TempDir()
	stamp := strconv.FormatInt(time.Now().UnixNano(), 36)
	convQA := "iso-qa-" + stamp
	convGit := "iso-git-" + stamp
	convPrev := "iso-prev-" + stamp
	convActive := "iso-active-" + stamp

	for _, cid := range []string{convQA, convGit, convPrev, convActive} {
		sd := hookStateDirInRoot(stateRoot, "gemini-agent-"+cid)
		t.Cleanup(func() {
			_ = exec.Command(binPath, "stop", "--state-dir", sd).Run()
			_ = os.RemoveAll(sd)
		})
	}

	cleanHome := t.TempDir()
	runHook := func(payload string) {
		t.Helper()
		cmd := exec.Command("python3", script)
		cmd.Stdin = strings.NewReader(payload)
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"),
			"HOME=" + cleanHome,
			"STEP23_STATE_ROOT=" + stateRoot,
			"STEP23_BIN=" + binPath,
			"STEP23_OTEL_KEY=" + testToken,
			"STEP23_OTEL_ENDPOINT=" + ts.URL,
			"STEP23_OTEL_TIMEOUT=5",
		}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("hook failed: %v %s", err, out)
		}
	}

	// 1. Pure Q&A prompt ("How do I report model bugs to google?") — no tools, must never spawn 23step.
	runHook(`{"hookEventName":"PreInvocation","conversationId":"` + convQA + `","invocationNum":1,"lastUserInput":"<USER_REQUEST>\nHow do I report model bugs to google?\n</USER_REQUEST>"}`)
	if daemonLockHeld(hookStateDirInRoot(stateRoot, "gemini-agent-"+convQA)) {
		t.Fatal("pure Q&A PreInvocation must not start 23step daemon")
	}
	runHook(`{"hookEventName":"Stop","conversationId":"` + convQA + `","response":"Use Send feedback in AI Studio."}`)

	// 2. Concurrent non-browser coding session running git commands — must not spawn 23step.
	runHook(`{"hookEventName":"PreInvocation","conversationId":"` + convGit + `","invocationNum":1,"lastUserInput":"<USER_REQUEST>\nCheck git grep\n</USER_REQUEST>"}`)
	runHook(`{"hookEventName":"PreToolUse","conversationId":"` + convGit + `","stepIdx":1,"toolCall":{"id":"g1","name":"run_command","args":{"CommandLine":"git status --short && git grep -n \"9222\" web-app"}}}`)
	if daemonLockHeld(hookStateDirInRoot(stateRoot, "gemini-agent-"+convGit)) {
		t.Fatal("readonly git grep PreToolUse must not start 23step daemon")
	}

	// 3. Earlier browser session uses Chrome on `port`, then stays open mid-turn.
	runHook(`{"hookEventName":"PreInvocation","conversationId":"` + convPrev + `","invocationNum":1,"lastUserInput":"<USER_REQUEST>\nCheck prev page\n</USER_REQUEST>"}`)
	runHook(`{"hookEventName":"PreToolUse","conversationId":"` + convPrev + `","stepIdx":1,"toolCall":{"id":"p1","name":"run_command","args":{"CommandLine":"chrome --headless --remote-debugging-port=` + strconv.Itoa(port) + `"}}}`)
	_ = cdpResult(t, wsURL, "Page.navigate", map[string]any{"url": site.URL + "/prev"})
	waitJS(t, wsURL, `document.readyState === "complete" && document.title === "Prev Session Page"`)
	time.Sleep(700 * time.Millisecond)
	runHook(`{"hookEventName":"PostToolUse","conversationId":"` + convPrev + `","stepIdx":1,"toolCall":{"id":"p1","name":"run_command","args":{"CommandLine":"chrome --headless"}},"toolResponse":"ok"}`)
	// Simulate convPrev's one-shot browser closing (resetting tab to about:blank) while convPrev's turn remains open.
	_ = cdpResult(t, wsURL, "Page.navigate", map[string]any{"url": "about:blank"})
	waitJS(t, wsURL, `location.href === "about:blank"`)

	// 4. Active session runs `node verify_settings.mjs` (referencing `port` inside the script).
	// Claiming `port` must fence convPrev off so convPrev never receives convActive's frames.
	runHook(`{"hookEventName":"PreInvocation","conversationId":"` + convActive + `","invocationNum":1,"lastUserInput":"<USER_REQUEST>\nVerify desktop settings UI\n</USER_REQUEST>"}`)
	runHook(`{"hookEventName":"PreToolUse","conversationId":"` + convActive + `","stepIdx":1,"toolCall":{"id":"a1","name":"run_command","args":{"CommandLine":"node ` + filepath.ToSlash(verifyScript) + `"}}}`)
	time.Sleep(350 * time.Millisecond)
	_ = cdpResult(t, wsURL, "Page.navigate", map[string]any{"url": site.URL + "/settings"})
	waitJS(t, wsURL, `document.readyState === "complete" && document.title === "23step Overlay Settings"`)
	time.Sleep(800 * time.Millisecond)
	runHook(`{"hookEventName":"PostToolUse","conversationId":"` + convActive + `","stepIdx":1,"toolCall":{"id":"a1","name":"run_command","args":{"CommandLine":"node verify_settings.mjs"}},"toolResponse":"ok"}`)

	runHook(`{"hookEventName":"Stop","conversationId":"` + convActive + `","response":"Settings verified."}`)
	runHook(`{"hookEventName":"Stop","conversationId":"` + convPrev + `","response":"Prev verified."}`)
	runHook(`{"hookEventName":"Stop","conversationId":"` + convGit + `","response":"Git checked."}`)

	readStepDocByConv := func(cid string) string {
		t.Helper()
		ridBytes, err := os.ReadFile(filepath.Join(hookStateDirInRoot(stateRoot, "gemini-agent-"+cid), "last_run_id"))
		if err != nil {
			t.Fatalf("read last_run_id for %s: %v", cid, err)
		}
		rid := strings.TrimSpace(string(ridBytes))
		share := authed(t, ts, http.MethodPost, "/runs/"+rid+"/share", "{}")
		var shared struct {
			ShareID string `json:"share_id"`
		}
		if err := decodeJSON(t, share, &shared); err != nil {
			t.Fatal(err)
		}
		res := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shared.ShareID+".json", "", testOwner)
		return readBody(t, res)
	}

	qaBody := readStepDocByConv(convQA)
	if strings.Contains(qaBody, `"23step Overlay Settings"`) || strings.Contains(qaBody, `"Prev Session Page"`) || !strings.Contains(qaBody, `"frames":[]`) {
		t.Fatalf("pure Q&A step attached unrelated screenshots:\n%s", qaBody)
	}

	gitBody := readStepDocByConv(convGit)
	if !strings.Contains(gitBody, `"frames":[]`) {
		t.Fatalf("git-only step attached unrelated screenshots:\n%s", gitBody)
	}

	prevBody := readStepDocByConv(convPrev)
	if !strings.Contains(prevBody, `"Prev Session Page"`) {
		t.Fatalf("expected convPrev to capture its own page:\n%s", prevBody)
	}
	if strings.Contains(prevBody, `"23step Overlay Settings"`) {
		t.Fatalf("convPrev leaked screenshots from convActive after port handoff:\n%s", prevBody)
	}

	activeBody := readStepDocByConv(convActive)
	if !strings.Contains(activeBody, `"23step Overlay Settings"`) {
		t.Fatalf("expected convActive to capture 23step Overlay Settings:\n%s", activeBody)
	}
	if strings.Contains(activeBody, `"Prev Session Page"`) {
		t.Fatalf("convActive leaked earlier screenshots from convPrev:\n%s", activeBody)
	}
}

func TestHooksDoNotEmitDoubleUserPrompts(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Fatal("python3 is required")
	}
	script := filepath.Clean("../../../.agents/hooks/step23_otel.py")
	if _, err := os.Stat(script); err != nil {
		t.Fatal(err)
	}
	ts := newStoppedServer(t, Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner,
	})
	stateRoot := t.TempDir()
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + t.TempDir(),
		"STEP23_STATE_ROOT=" + stateRoot,
		"STEP23_OTEL_KEY=" + testToken,
		"STEP23_OTEL_ENDPOINT=" + ts.URL,
		"STEP23_OTEL_TIMEOUT=10",
		"STEP23_DAEMON=0",
		"STEP23_DISABLE_BG_WATCHER=1",
	}
	runHook := func(args []string, payload string) {
		t.Helper()
		cmd := exec.Command("python3", append([]string{script}, args...)...)
		cmd.Stdin = strings.NewReader(payload)
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("hook failed: %v\n%s", err, out)
		}
	}
	fetchDoc := func(runID string) struct {
		Prompt string `json:"prompt"`
		Events []struct {
			Kind string `json:"kind"`
			Ts   string `json:"ts"`
			Text string `json:"text"`
		} `json:"events"`
	} {
		t.Helper()
		share := authed(t, ts, http.MethodPost, "/runs/"+runID+"/share", "{}")
		var shared struct {
			ShareID string `json:"share_id"`
		}
		if err := decodeJSON(t, share, &shared); err != nil {
			t.Fatal(err)
		}
		res := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shared.ShareID+".json", "", testOwner)
		var doc struct {
			Prompt string `json:"prompt"`
			Events []struct {
				Kind string `json:"kind"`
				Ts   string `json:"ts"`
				Text string `json:"text"`
			} `json:"events"`
		}
		if err := decodeJSON(t, res, &doc); err != nil {
			t.Fatal(err)
		}
		return doc
	}
	countPrompts := func(events []struct {
		Kind string `json:"kind"`
		Ts   string `json:"ts"`
		Text string `json:"text"`
	}) int {
		n := 0
		for _, ev := range events {
			if ev.Kind == "user_prompt" {
				n++
			}
		}
		return n
	}

	// 1. Antigravity SessionStart (with lastUserInput) + PreInvocation #1 (with transcript) + PreInvocation #2.
	conv1 := "no-dup-sessionstart-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	tp1 := filepath.Join(t.TempDir(), "tp1.jsonl")
	if err := os.WriteFile(tp1, []byte(
		`{"step_index":0,"type":"USER_INPUT","created_at":"2026-11-21T14:48:13Z","content":"<USER_REQUEST>\nRun a full check on all capabilities\n</USER_REQUEST>"}`+"\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}
	runHook(nil, `{"hookEventName":"SessionStart","conversationId":"`+conv1+`","timestamp":"2026-11-21T14:48:13.692856064Z","lastUserInput":"<USER_REQUEST>\nRun a full check on all capabilities\n</USER_REQUEST>"}`)
	runHook(nil, `{"hookEventName":"PreInvocation","conversationId":"`+conv1+`","invocationNum":1,"timestamp":"2026-11-21T14:48:13.800000000Z","lastUserInput":"<USER_REQUEST>\nRun a full check on all capabilities\n</USER_REQUEST>","transcriptPath":"`+filepath.ToSlash(tp1)+`"}`)
	runHook(nil, `{"hookEventName":"PreInvocation","conversationId":"`+conv1+`","invocationNum":2,"timestamp":"2026-11-21T14:48:18.100000000Z","lastUserInput":"<USER_REQUEST>\nRun a full check on all capabilities\n</USER_REQUEST>","transcriptPath":"`+filepath.ToSlash(tp1)+`"}`)
	rid1Bytes, err := os.ReadFile(filepath.Join(hookStateDirInRoot(stateRoot, "gemini-agent-"+conv1), "last_run_id"))
	if err != nil {
		t.Fatal(err)
	}
	runHook(nil, `{"hookEventName":"Stop","conversationId":"`+conv1+`","response":"Checked."}`)
	doc1 := fetchDoc(strings.TrimSpace(string(rid1Bytes)))
	if got := countPrompts(doc1.Events); got != 1 {
		t.Fatalf("SessionStart + PreInvocation produced %d user_prompt events, want 1: %+v", got, doc1.Events)
	}

	// 2. Unflushed transcript on PreInvocation #1 followed by flushed transcript on PreInvocation #2 across Turn 1 and Turn 2.
	conv2 := "no-dup-turns-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	tp2 := filepath.Join(t.TempDir(), "tp2.jsonl")
	// Turn 1: PreInvocation #1 runs before tp2 exists, then tp2 flushes before PreInvocation #2.
	runHook(nil, `{"hookEventName":"PreInvocation","conversationId":"`+conv2+`","invocationNum":1,"timestamp":"2026-11-21T15:00:01.250Z","lastUserInput":"<USER_REQUEST>\nFirst turn prompt\n</USER_REQUEST>","transcriptPath":"`+filepath.ToSlash(tp2)+`"}`)
	if err := os.WriteFile(tp2, []byte(
		`{"step_index":0,"type":"USER_INPUT","created_at":"2026-11-21T15:00:01Z","content":"<USER_REQUEST>\nFirst turn prompt\n</USER_REQUEST>"}`+"\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}
	runHook(nil, `{"hookEventName":"PreInvocation","conversationId":"`+conv2+`","invocationNum":2,"timestamp":"2026-11-21T15:00:04Z","lastUserInput":"<USER_REQUEST>\nFirst turn prompt\n</USER_REQUEST>","transcriptPath":"`+filepath.ToSlash(tp2)+`"}`)
	turn1RIDBytes, err := os.ReadFile(filepath.Join(hookStateDirInRoot(stateRoot, "gemini-agent-"+conv2), "last_run_id"))
	if err != nil {
		t.Fatal(err)
	}
	runHook(nil, `{"hookEventName":"Stop","conversationId":"`+conv2+`","response":"First done."}`)
	docTurn1 := fetchDoc(strings.TrimSpace(string(turn1RIDBytes)))
	if got := countPrompts(docTurn1.Events); got != 1 {
		t.Fatalf("Turn 1 produced %d user_prompt events, want 1: %+v", got, docTurn1.Events)
	}

	// Turn 2: PreInvocation #1 sees stale Turn 1 USER_INPUT in tp2, then tp2 flushes Turn 2 USER_INPUT before PreInvocation #2.
	runHook(nil, `{"hookEventName":"PreInvocation","conversationId":"`+conv2+`","invocationNum":1,"timestamp":"2026-11-21T15:05:10.500Z","lastUserInput":"<USER_REQUEST>\nSecond turn prompt\n</USER_REQUEST>","transcriptPath":"`+filepath.ToSlash(tp2)+`"}`)
	if err := os.WriteFile(tp2, []byte(strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","created_at":"2026-11-21T15:00:01Z","content":"<USER_REQUEST>\nFirst turn prompt\n</USER_REQUEST>"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-11-21T15:00:05Z","content":"First done."}`,
		`{"step_index":2,"type":"USER_INPUT","created_at":"2026-11-21T15:05:10Z","content":"<USER_REQUEST>\nSecond turn prompt\n</USER_REQUEST>"}`,
	}, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runHook(nil, `{"hookEventName":"PreInvocation","conversationId":"`+conv2+`","invocationNum":2,"timestamp":"2026-11-21T15:05:14Z","lastUserInput":"<USER_REQUEST>\nSecond turn prompt\n</USER_REQUEST>","transcriptPath":"`+filepath.ToSlash(tp2)+`"}`)
	turn2RIDBytes, err := os.ReadFile(filepath.Join(hookStateDirInRoot(stateRoot, "gemini-agent-"+conv2), "last_run_id"))
	if err != nil {
		t.Fatal(err)
	}
	runHook(nil, `{"hookEventName":"Stop","conversationId":"`+conv2+`","response":"Second done."}`)
	docTurn2 := fetchDoc(strings.TrimSpace(string(turn2RIDBytes)))
	if got := countPrompts(docTurn2.Events); got != 1 {
		t.Fatalf("Turn 2 produced %d user_prompt events, want 1: %+v", got, docTurn2.Events)
	}
	if strings.HasPrefix(docTurn2.Events[0].Ts, "2026-11-21T15:00:01") {
		t.Fatalf("Turn 2 prompt reused Turn 1 stale timestamp: %+v", docTurn2.Events[0])
	}

	// 3. Gemini CLI SessionStart + BeforeAgent + BeforeModel #1 + BeforeModel #2.
	conv3 := "no-dup-geminicli-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	runHook([]string{"--gemini-cli"}, `{"hook_event_name":"SessionStart","session_id":"`+conv3+`","prompt":"Check Gemini CLI hooks"}`)
	runHook([]string{"--gemini-cli"}, `{"hook_event_name":"BeforeAgent","session_id":"`+conv3+`","timestamp":"2026-11-21T15:10:00Z","prompt":"Check Gemini CLI hooks"}`)
	runHook([]string{"--gemini-cli"}, `{"hook_event_name":"BeforeModel","session_id":"`+conv3+`","timestamp":"2026-11-21T15:10:01Z","prompt":"Check Gemini CLI hooks","llm_request":{"model":"gemini-2.5-pro"}}`)
	runHook([]string{"--gemini-cli"}, `{"hook_event_name":"BeforeModel","session_id":"`+conv3+`","timestamp":"2026-11-21T15:10:03Z","prompt":"Check Gemini CLI hooks","llm_request":{"model":"gemini-2.5-pro"}}`)
	rid3Bytes, err := os.ReadFile(filepath.Join(hookStateDirInRoot(stateRoot, "gemini-agent-"+conv3), "last_run_id"))
	if err != nil {
		t.Fatal(err)
	}
	runHook([]string{"--gemini-cli"}, `{"hook_event_name":"AfterAgent","session_id":"`+conv3+`","prompt_response":"Hooks look clean."}`)
	doc3 := fetchDoc(strings.TrimSpace(string(rid3Bytes)))
	if got := countPrompts(doc3.Events); got != 1 {
		t.Fatalf("Gemini CLI BeforeAgent + BeforeModel produced %d user_prompt events, want 1: %+v", got, doc3.Events)
	}

	// 4. Subagent pre-created by parent invoke_subagent PostToolUse + subagent's own SessionStart & PreInvocation.
	parentConv := "no-dup-parent-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	subConv := "no-dup-sub-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	subTP := filepath.Join(t.TempDir(), "sub.jsonl")
	if err := os.WriteFile(subTP, []byte(
		`{"step_index":0,"type":"SYSTEM_MESSAGE","created_at":"2026-11-21T15:12:01Z","content":"<SYSTEM_MESSAGE>\n[Message] timestamp=2026-11-21T15:12:01Z sender=`+parentConv+` content=Inspect the login flow\n</SYSTEM_MESSAGE>"}`+"\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}
	runHook(nil, `{"hookEventName":"PreInvocation","conversationId":"`+parentConv+`","invocationNum":1,"lastUserInput":"Delegate login inspection"}`)
	invSubPayload, err := json.Marshal(map[string]any{
		"hookEventName":  "PostToolUse",
		"conversationId": parentConv,
		"toolCall": map[string]any{
			"id":   "tc-sub-1",
			"name": "invoke_subagent",
			"args": map[string]any{
				"Role":     "Step Page Inspector",
				"TypeName": "browser",
				"Prompt":   "Inspect the login flow",
			},
		},
		"toolResponse": `Created the following subagent: {"conversationId": "` + subConv + `", "logAbsoluteUri": "file://` + filepath.ToSlash(subTP) + `"}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	runHook(nil, string(invSubPayload))
	runHook(nil, `{"hookEventName":"SessionStart","conversationId":"`+subConv+`","transcriptPath":"`+filepath.ToSlash(subTP)+`"}`)
	runHook(nil, `{"hookEventName":"PreInvocation","conversationId":"`+subConv+`","invocationNum":1,"transcriptPath":"`+filepath.ToSlash(subTP)+`"}`)
	subRIDBytes, err := os.ReadFile(filepath.Join(hookStateDirInRoot(stateRoot, "gemini-agent-"+subConv), "last_run_id"))
	if err != nil {
		t.Fatal(err)
	}
	docSub := fetchDoc(strings.TrimSpace(string(subRIDBytes)))
	if got := countPrompts(docSub.Events); got != 1 {
		t.Fatalf("subagent invoke_subagent + PreInvocation produced %d user_prompt events, want 1: %+v", got, docSub.Events)
	}
	if docSub.Events[0].Text != "[Step Page Inspector] Inspect the login flow" {
		t.Fatalf("subagent prompt text = %q, want role-prefixed prompt", docSub.Events[0].Text)
	}
}

func TestHookPreventsFalseSubagentsStaleRunIDsAndLongThreadMisclassification(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Fatal("python3 is required")
	}
	script := filepath.Clean("../../../.agents/hooks/step23_otel.py")
	if _, err := os.Stat(script); err != nil {
		t.Fatal(err)
	}

	ts := newStoppedServer(t, Config{
		Token:      testToken,
		MediaKey:   testMediaKey,
		Storage:    "local",
		LocalDir:   t.TempDir(),
		OwnerEmail: testOwner,
	})

	stateRoot := t.TempDir()
	baseEnv := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + t.TempDir(),
		"STEP23_STATE_ROOT=" + stateRoot,
		"STEP23_OTEL_KEY=" + testToken,
		"STEP23_OTEL_ENDPOINT=" + ts.URL,
		"STEP23_OTEL_TIMEOUT=10",
		"STEP23_DAEMON=0",
		"STEP23_BG_POLL_SECONDS=0.1",
		"STEP23_SUBAGENT_START_GRACE_SECONDS=5",
	}

	runHookWithEnv := func(extra []string, payload string) {
		t.Helper()
		cmd := exec.Command("python3", script)
		cmd.Stdin = strings.NewReader(payload)
		cmd.Env = append(append([]string{}, baseEnv...), extra...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("hook failed: %v\n%s", err, out)
		}
	}

	// 1. Long foreground thread (> 100 transcript lines so USER_INPUT at step_index 0 is outside the 80-line tail,
	//    plus a background-command wakeup SYSTEM_MESSAGE in the tail) + read_file & git grep containing subagent/bg-task markers.
	parentConv := "long-fg-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	longTP := filepath.Join(t.TempDir(), "long_transcript.jsonl")
	var lines []string
	lines = append(lines, `{"step_index":0,"type":"USER_INPUT","created_at":"2026-11-21T20:00:00Z","content":"<USER_REQUEST>\nInvestigate hook behavior\n</USER_REQUEST>"}`)
	for i := 1; i <= 95; i++ {
		lines = append(lines, `{"step_index":`+strconv.Itoa(i)+`,"type":"GENERIC","status":"DONE","created_at":"2026-11-21T20:01:00Z","content":"tool output `+strconv.Itoa(i)+`"}`)
	}
	lines = append(lines, `{"step_index":96,"type":"SYSTEM_MESSAGE","created_at":"2026-11-21T20:02:00Z","content":"<SYSTEM_MESSAGE>\n[Message] timestamp=2026-11-21T20:02:00Z sender=`+parentConv+`/task-50 content=Task finished\n</SYSTEM_MESSAGE>"}`)
	lines = append(lines, `{"step_index":97,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-21T20:02:01Z","content":"Continuing work.","tool_calls":[{"name":"read_file","args":{"Path":"test.go"}},{"name":"run_command","args":{"CommandLine":"git grep subagent"}}]}`)
	if err := os.WriteFile(longTP, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Start turn with prompt, then run PostToolUse on Invocation 2 (no lastUserInput in PostToolUse payload).
	runHookWithEnv([]string{"STEP23_DISABLE_BG_WATCHER=1"}, `{"hookEventName":"PreInvocation","conversationId":"`+parentConv+`","invocationNum":1,"lastUserInput":"Investigate hook behavior","transcriptPath":"`+filepath.ToSlash(longTP)+`"}`)

	// read_file returning fixture text containing "Created the following subagent:" and "conversationId":"bogus-sub-conv"
	readPayload, _ := json.Marshal(map[string]any{
		"hookEventName":  "PostToolUse",
		"conversationId": parentConv,
		"transcriptPath": filepath.ToSlash(longTP),
		"toolCall": map[string]any{
			"id":   "tc-read-1",
			"name": "read_file",
			"args": map[string]any{"Path": "otel_hook_test.go"},
		},
		"toolResponse": "Showing lines 1-50\nconst fixture = `{\"conversationId\":\"bogus-sub-conv\"}`\n// Created the following subagent: {\"conversationId\": \"bogus-sub-conv\"}",
	})
	runHookWithEnv([]string{"STEP23_DISABLE_BG_WATCHER=1"}, string(readPayload))

	// run_command (git grep) returning fixture text containing "Tool is running as a background task with task id: ..."
	grepPayload, _ := json.Marshal(map[string]any{
		"hookEventName":  "PostToolUse",
		"conversationId": parentConv,
		"transcriptPath": filepath.ToSlash(longTP),
		"toolCall": map[string]any{
			"id":   "tc-grep-1",
			"name": "run_command",
			"args": map[string]any{"CommandLine": "git grep background"},
		},
		"toolResponse": "Command exited with code 0.\n\nCommand output:\nstep23_otel.py:3382: Tool is running as a background task with task id: fake/task-999\n",
	})
	runHookWithEnv([]string{"STEP23_DISABLE_BG_WATCHER=1"}, string(grepPayload))

	snapAfterTools := authed(t, ts, http.MethodGet, "/app/live/snapshot", "")
	var snap1 livePayload
	if err := decodeJSON(t, snapAfterTools, &snap1); err != nil {
		t.Fatal(err)
	}
	if len(snap1.Agents) != 1 {
		t.Fatalf("expected exactly 1 live run (no false subagent/bg-task runs), got %d: %+v", len(snap1.Agents), snap1.Agents)
	}

	parentRunID := snap1.Agents[0].RunID
	shareParentRes := authed(t, ts, http.MethodPost, "/runs/"+parentRunID+"/share", "{}")
	var shareParent struct {
		ShareID string `json:"share_id"`
	}
	if err := decodeJSON(t, shareParentRes, &shareParent); err != nil {
		t.Fatal(err)
	}
	parentDocRes := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shareParent.ShareID+".json", "", testOwner)
	var parentDoc struct {
		IsBackground   bool   `json:"is_background"`
		BackgroundKind string `json:"background_kind"`
	}
	if err := decodeJSON(t, parentDocRes, &parentDoc); err != nil {
		t.Fatal(err)
	}
	if parentDoc.IsBackground || parentDoc.BackgroundKind != "" {
		t.Fatalf("long foreground thread misclassified as background: %+v", parentDoc)
	}

	// 2. Real invoke_subagent where sub_conv had a stale run_id from ANOTHER endpoint AND sub_transcript never appears:
	//    hook must adopt the authoritative X-Step23-Run-Id from ts.URL and finalize it after the grace window.
	orphanSubConv := "orphan-sub-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	sum := sha256.Sum256([]byte("gemini-agent-" + orphanSubConv))
	orphanStateDir := filepath.Join(stateRoot, "s23-"+strconv.Itoa(os.Getuid())+"-"+hex.EncodeToString(sum[:])[:12])
	if err := os.MkdirAll(orphanStateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Seed a stale run_id from a different server URL.
	_ = os.WriteFile(filepath.Join(orphanStateDir, "last_run_id"), []byte("11111111-2222-4333-8444-555555555555"), 0o600)
	_ = os.WriteFile(filepath.Join(orphanStateDir, "last_api_base"), []byte("http://127.0.0.1:1"), 0o600)

	missingSubTP := filepath.Join(t.TempDir(), "never_created_transcript.jsonl")
	realInvPayload, _ := json.Marshal(map[string]any{
		"hookEventName":  "PostToolUse",
		"conversationId": parentConv,
		"transcriptPath": filepath.ToSlash(longTP),
		"toolCall": map[string]any{
			"id":   "tc-real-sub",
			"name": "invoke_subagent",
			"args": map[string]any{
				"Role":     "Orphan Checker",
				"TypeName": "research",
				"Prompt":   "Verify orphan cleanup",
			},
		},
		"toolResponse": `Created the following subagent: {"conversationId": "` + orphanSubConv + `", "logAbsoluteUri": "file://` + filepath.ToSlash(missingSubTP) + `"}`,
	})
	runHookWithEnv(nil, string(realInvPayload))

	savedSubRIDBytes, err := os.ReadFile(filepath.Join(orphanStateDir, "last_run_id"))
	if err != nil {
		t.Fatal(err)
	}
	savedSubRID := strings.TrimSpace(string(savedSubRIDBytes))
	if savedSubRID == "" || savedSubRID == "11111111-2222-4333-8444-555555555555" {
		t.Fatalf("invoke_subagent kept stale wrong-endpoint run_id: %q", savedSubRID)
	}

	// Wait for the detached watcher's 5s start-grace window to finalize the orphan subagent run automatically.
	deadline := time.Now().Add(9 * time.Second)
	finalized := false
	for time.Now().Before(deadline) {
		manRes := authed(t, ts, http.MethodGet, "/runs/"+savedSubRID, "")
		var man struct {
			Finalized bool `json:"finalized"`
		}
		if err := decodeJSON(t, manRes, &man); err == nil && man.Finalized {
			finalized = true
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	if !finalized {
		t.Fatalf("orphan subagent run %s was not auto-finalized after start grace window", savedSubRID)
	}
}

func TestHookCapturesUserStoppedTurnsWithoutStopHook(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Fatal("python3 is required")
	}
	script := filepath.Clean("../../../.agents/hooks/step23_otel.py")
	if _, err := os.Stat(script); err != nil {
		t.Fatal(err)
	}

	ts := newStoppedServer(t, Config{
		Token:      testToken,
		MediaKey:   testMediaKey,
		Storage:    "local",
		LocalDir:   t.TempDir(),
		OwnerEmail: testOwner,
	})

	stateRoot := t.TempDir()
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + t.TempDir(),
		"STEP23_STATE_ROOT=" + stateRoot,
		"STEP23_OTEL_KEY=" + testToken,
		"STEP23_OTEL_ENDPOINT=" + ts.URL,
		"STEP23_OTEL_TIMEOUT=10",
		"STEP23_DAEMON=0",
		"STEP23_DISABLE_BG_WATCHER=1",
	}

	runHook := func(args []string, payload string) {
		t.Helper()
		cmd := exec.Command("python3", append([]string{script}, args...)...)
		cmd.Stdin = strings.NewReader(payload)
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("hook failed: %v\n%s", err, out)
		}
	}
	readSavedRID := func(sessionID string) string {
		t.Helper()
		sum := sha256.Sum256([]byte(sessionID))
		dir := filepath.Join(stateRoot, "s23-"+strconv.Itoa(os.Getuid())+"-"+hex.EncodeToString(sum[:])[:12])
		b, err := os.ReadFile(filepath.Join(dir, "last_run_id"))
		if err != nil {
			t.Fatalf("read last_run_id for %s: %v", sessionID, err)
		}
		return strings.TrimSpace(string(b))
	}
	fetchStepDoc := func(runID string) contract.StepDocument {
		t.Helper()
		share := authed(t, ts, http.MethodPost, "/runs/"+runID+"/share", "{}")
		var shared contract.ShareResponse
		if err := decodeJSON(t, share, &shared); err != nil {
			t.Fatal(err)
		}
		res := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shared.ShareID+".json", "", testOwner)
		var doc contract.StepDocument
		if err := decodeJSON(t, res, &doc); err != nil {
			t.Fatal(err)
		}
		return doc
	}

	// 1. Antigravity: Turn 1 runs tool calls, user clicks Stop (no Stop hook fires, no CANCELED transcript line),
	//    and then submits an edited prompt on Turn 2. Turn 1 must be finalized as stopped_by_user and Turn 2 must get a fresh step.
	convA := "agy-user-stop-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	tpA := filepath.Join(t.TempDir(), "tp_a.jsonl")
	tStartA := time.Now().UTC().Add(-20 * time.Second).Format(time.RFC3339)
	tToolA := time.Now().UTC().Add(-15 * time.Second).Format(time.RFC3339)
	if err := os.WriteFile(tpA, []byte(strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","status":"DONE","created_at":"` + tStartA + `","content":"<USER_REQUEST>\nApply filters to player\n</USER_REQUEST>"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + tToolA + `","tool_calls":[{"name":"run_command","args":{"CommandLine":"git status"}}]}`,
		`{"step_index":2,"type":"GENERIC","status":"DONE","created_at":"` + tToolA + `","content":"On branch main"}`,
	}, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runHook(nil, `{"hookEventName":"PreInvocation","conversationId":"`+convA+`","invocationNum":1,"lastUserInput":"<USER_REQUEST>\nApply filters to player\n</USER_REQUEST>","transcriptPath":"`+filepath.ToSlash(tpA)+`"}`)
	runHook(nil, `{"hookEventName":"PreToolUse","conversationId":"`+convA+`","stepIdx":2,"toolCall":{"id":"tc-a1","name":"run_command","args":{"CommandLine":"git status"}}}`)
	runHook(nil, `{"hookEventName":"PostToolUse","conversationId":"`+convA+`","stepIdx":2,"toolCall":{"id":"tc-a1","name":"run_command","args":{"CommandLine":"git status"}},"toolResponse":"On branch main"}`)
	turn1RID := readSavedRID("gemini-agent-" + convA)

	// User clicks Stop (no Stop hook fires), edits prompt, and submits Turn 2 (with Turn 2 USER_INPUT flushed to tpA).
	tTurn2A := time.Now().UTC().Add(5 * time.Second).Format(time.RFC3339)
	if err := os.WriteFile(tpA, []byte(strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","status":"DONE","created_at":"` + tStartA + `","content":"<USER_REQUEST>\nApply filters to player\n</USER_REQUEST>"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + tToolA + `","tool_calls":[{"name":"run_command","args":{"CommandLine":"git status"}}]}`,
		`{"step_index":2,"type":"GENERIC","status":"DONE","created_at":"` + tToolA + `","content":"On branch main"}`,
		`{"step_index":3,"type":"USER_INPUT","status":"DONE","created_at":"` + tTurn2A + `","content":"<USER_REQUEST>\nApply filters to player and persist globally\n</USER_REQUEST>"}`,
	}, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runHook(nil, `{"hookEventName":"PreInvocation","conversationId":"`+convA+`","invocationNum":1,"lastUserInput":"<USER_REQUEST>\nApply filters to player and persist globally\n</USER_REQUEST>","transcriptPath":"`+filepath.ToSlash(tpA)+`"}`)
	turn2RID := readSavedRID("gemini-agent-" + convA)
	if turn2RID == "" || turn2RID == turn1RID {
		t.Fatalf("Turn 2 reused stopped Turn 1 run_id (%q == %q)", turn2RID, turn1RID)
	}
	runHook(nil, `{"hookEventName":"Stop","conversationId":"`+convA+`","response":"Implemented global filter persistence."}`)

	docA1 := fetchStepDoc(turn1RID)
	if !docA1.Finalized || docA1.StepStatus != contract.StepStatusStoppedByUser || docA1.StepStatusLabel != "Stopped by user" {
		t.Fatalf("Turn 1 status = (%v, %q, %q), want (true, %q, %q)", docA1.Finalized, docA1.StepStatus, docA1.StepStatusLabel, contract.StepStatusStoppedByUser, "Stopped by user")
	}
	for _, ev := range docA1.Events {
		if ev.Kind == "user_prompt" && strings.Contains(ev.Text, "persist globally") {
			t.Fatalf("Turn 2 prompt leaked into stopped Turn 1: %+v", docA1.Events)
		}
	}
	docA2 := fetchStepDoc(turn2RID)
	if !docA2.Finalized || docA2.StepStatus != contract.StepStatusCompleted {
		t.Fatalf("Turn 2 status = (%v, %q), want (true, completed)", docA2.Finalized, docA2.StepStatus)
	}

	// 2. False-positive guard: if Turn 1 genuinely finished its terminal PLANNER_RESPONSE in transcript.jsonl
	//    and only the Stop hook was missed, Turn 2 must finalize Turn 1 as completed (not stopped_by_user).
	convB := "agy-completed-nostop-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	tpB := filepath.Join(t.TempDir(), "tp_b.jsonl")
	if err := os.WriteFile(tpB, []byte(strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","status":"DONE","created_at":"2026-11-21T10:00:00Z","content":"<USER_REQUEST>\nFirst finished prompt\n</USER_REQUEST>"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-21T10:00:04Z","content":"All done cleanly."}`,
	}, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runHook(nil, `{"hookEventName":"PreInvocation","conversationId":"`+convB+`","invocationNum":1,"lastUserInput":"<USER_REQUEST>\nFirst finished prompt\n</USER_REQUEST>","transcriptPath":"`+filepath.ToSlash(tpB)+`"}`)
	b1RID := readSavedRID("gemini-agent-" + convB)
	// Next turn arrives without Stop having run, while tpB has Turn 1's completed terminal PLANNER_RESPONSE.
	runHook(nil, `{"hookEventName":"PreInvocation","conversationId":"`+convB+`","invocationNum":1,"lastUserInput":"<USER_REQUEST>\nFollow-up after completed turn\n</USER_REQUEST>","transcriptPath":"`+filepath.ToSlash(tpB)+`"}`)
	docB1 := fetchStepDoc(b1RID)
	if !docB1.Finalized || docB1.StepStatus != contract.StepStatusCompleted {
		t.Fatalf("completed Turn 1 without Stop hook got status = (%v, %q), want (true, completed)", docB1.Finalized, docB1.StepStatus)
	}

	// 3. Claude Code / Gemini CLI SessionEnd mid-turn marks interrupted run as stopped_by_user,
	//    while SessionEnd after a normal AfterAgent completion leaves completed intact.
	convC := "cli-ctrlc-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	runHook([]string{"--gemini-cli"}, `{"hook_event_name":"BeforeAgent","session_id":"`+convC+`","prompt":"Long running refactor"}`)
	c1RID := readSavedRID("gemini-agent-" + convC)
	runHook([]string{"--gemini-cli"}, `{"hook_event_name":"SessionEnd","session_id":"`+convC+`","reason":"prompt_input_exit"}`)
	docC1 := fetchStepDoc(c1RID)
	if !docC1.Finalized || docC1.StepStatus != contract.StepStatusStoppedByUser {
		t.Fatalf("mid-turn SessionEnd status = (%v, %q), want (true, stopped_by_user)", docC1.Finalized, docC1.StepStatus)
	}

	convD := "cli-clean-end-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	runHook([]string{"--gemini-cli"}, `{"hook_event_name":"BeforeAgent","session_id":"`+convD+`","prompt":"Quick check"}`)
	d1RID := readSavedRID("gemini-agent-" + convD)
	runHook([]string{"--gemini-cli"}, `{"hook_event_name":"AfterAgent","session_id":"`+convD+`","prompt_response":"Looks good."}`)
	runHook([]string{"--gemini-cli"}, `{"hook_event_name":"SessionEnd","session_id":"`+convD+`","reason":"exit"}`)
	docD1 := fetchStepDoc(d1RID)
	if !docD1.Finalized || docD1.StepStatus != contract.StepStatusCompleted {
		t.Fatalf("SessionEnd after AfterAgent overwrote completed status: (%v, %q)", docD1.Finalized, docD1.StepStatus)
	}

	// 4. Cursor hook wrapper (.cursor/hooks/step23_otel.py): interrupted beforeSubmitPrompt -> next beforeSubmitPrompt.
	cursorScript := filepath.Clean("../../../.cursor/hooks/step23_otel.py")
	runCursorHook := func(payload string) {
		t.Helper()
		cmd := exec.Command("python3", cursorScript)
		cmd.Stdin = strings.NewReader(payload)
		// Empty PATH entry before system PATH ensures python fallback runs deterministically without otel-hook.
		cmd.Env = append([]string{}, env...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("cursor hook failed: %v\n%s", err, out)
		}
	}
	convCur := "cur-abort-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	runCursorHook(`{"hook_event_name":"beforeSubmitPrompt","conversation_id":"` + convCur + `","prompt":"First cursor prompt"}`)
	cur1RID := readSavedRID("cursor-agent-" + convCur)
	runCursorHook(`{"hook_event_name":"beforeSubmitPrompt","conversation_id":"` + convCur + `","prompt":"Second cursor prompt"}`)
	cur2RID := readSavedRID("cursor-agent-" + convCur)
	if cur2RID == "" || cur2RID == cur1RID {
		t.Fatalf("Cursor Turn 2 reused stopped Turn 1 run_id (%q == %q)", cur2RID, cur1RID)
	}
	runCursorHook(`{"hook_event_name":"stop","conversation_id":"` + convCur + `","status":"completed"}`)

	docCur1 := fetchStepDoc(cur1RID)
	if !docCur1.Finalized || docCur1.StepStatus != contract.StepStatusStoppedByUser {
		t.Fatalf("Cursor interrupted Turn 1 status = (%v, %q), want (true, stopped_by_user)", docCur1.Finalized, docCur1.StepStatus)
	}
	docCur2 := fetchStepDoc(cur2RID)
	if !docCur2.Finalized || docCur2.StepStatus != contract.StepStatusCompleted {
		t.Fatalf("Cursor Turn 2 status = (%v, %q), want (true, completed)", docCur2.Finalized, docCur2.StepStatus)
	}
}

func TestCursorLifecycleRichMomentsAndDeduplication(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Fatal("python3 is required")
	}
	cursorScript := filepath.Clean("../../../.cursor/hooks/step23_otel.py")
	if _, err := os.Stat(cursorScript); err != nil {
		t.Fatal(err)
	}
	ts := newStoppedServer(t, Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner,
	})
	homeDir := t.TempDir()
	stateRoot := t.TempDir()
	baseEnv := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + homeDir,
		"STEP23_STATE_ROOT=" + stateRoot,
		"STEP23_OTEL_KEY=" + testToken,
		"STEP23_OTEL_ENDPOINT=" + ts.URL,
		"STEP23_OTEL_TIMEOUT=10",
		"STEP23_DAEMON=0",
	}
	runHook := func(origin, payload string) {
		t.Helper()
		cmd := exec.Command("python3", cursorScript)
		cmd.Stdin = strings.NewReader(payload)
		env := append([]string{}, baseEnv...)
		if origin != "" {
			env = append(env, "STEP23_HOOK_ORIGIN="+origin)
		}
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("cursor hook failed: %v\n%s", err, out)
		}
	}

	conv := "cur-rich-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	gen := "gen-rich-1"
	promptPayload := `{"hook_event_name":"beforeSubmitPrompt","conversation_id":"` + conv + `","generation_id":"` + gen + `","model":"grok-4.7-xhigh-fast","model_params":[{"id":"reasoning_effort","value":"xhigh"}],"prompt":"Understand 23step.com and fix Cursor telemetry"}`
	// Simulate both user-level (~/.cursor/hooks.json) and workspace (.cursor/hooks.json) firing on the same event.
	runHook("user-cursor", promptPayload)
	runHook("", promptPayload)

	time.Sleep(150 * time.Millisecond)

	// Cursor fires afterAgentThought twice per reasoning block: once for the sub-generation
	// (<gen>-0-uqw0, base model "grok-4.7") and once for the parent turn (<gen>, full model "grok-4.7-xhigh-fast").
	grepID := "call-grep-1\\nfc_grep_0"
	runHook("", `{"hook_event_name":"preToolUse","conversation_id":"`+conv+`","generation_id":"`+gen+`","model":"grok-4.7","tool_name":"Grep","tool_use_id":"`+grepID+`","tool_input":{"pattern":"afterAgentThought","file_path":"/repo","glob":"*.go"}}`)
	runHook("", `{"hook_event_name":"afterAgentThought","conversation_id":"`+conv+`","generation_id":"`+gen+`-0-uqw0","model":"grok-4.7","duration_ms":10000,"text":"Inspect OTLP mapping and Cursor hook payloads first."}`)
	runHook("", `{"hook_event_name":"afterAgentThought","conversation_id":"`+conv+`","generation_id":"`+gen+`","model":"grok-4.7-xhigh-fast","model_id":"grok-4.7","model_params":[{"id":"reasoning_effort","value":"xhigh"}],"duration_ms":10000,"text":"Inspect OTLP mapping and Cursor hook payloads first."}`)
	runHook("", `{"hook_event_name":"postToolUse","conversation_id":"`+conv+`","generation_id":"`+gen+`","model":"grok-4.7","tool_name":"Grep","tool_use_id":"`+grepID+`","tool_input":{"pattern":"afterAgentThought","file_path":"/repo","glob":"*.go"},"tool_output":"{\"pattern\":\"afterAgentThought\",\"success\":true}","duration":4.2}`)

	// Read fires preToolUse + beforeReadFile + postToolUse with the same tool_use_id (including literal newline).
	readID := "call-read-1\\nfc_read_0"
	runHook("", `{"hook_event_name":"preToolUse","conversation_id":"`+conv+`","generation_id":"`+gen+`","model":"grok-4.7","tool_name":"Read","tool_use_id":"`+readID+`","tool_input":{"file_path":"/repo/README.md"}}`)
	runHook("", `{"hook_event_name":"beforeReadFile","conversation_id":"`+conv+`","generation_id":"`+gen+`","model":"grok-4.7","tool_use_id":"`+readID+`","file_path":"/repo/README.md","content":"# 23step\n"}`)
	runHook("", `{"hook_event_name":"postToolUse","conversation_id":"`+conv+`","generation_id":"`+gen+`","model":"grok-4.7","tool_name":"Read","tool_use_id":"`+readID+`","tool_input":{"file_path":"/repo/README.md"},"tool_output":"{\"file_path\":\"/repo/README.md\",\"content_length\":9}","duration":1.5}`)

	// StrReplace edit fires afterFileEdit with edits array (no StrReplace preToolUse/postToolUse).
	runHook("", `{"hook_event_name":"afterFileEdit","conversation_id":"`+conv+`","generation_id":"`+gen+`","model":"grok-4.7","file_path":"/repo/internal/otel/map.go","edits":[{"old_string":"oldLine()\n","new_string":"newLine()\n"}]}`)

	// Write fires preToolUse(Write) + postToolUse(Write) + afterFileEdit on the same file; afterFileEdit must not duplicate.
	writeID := "call-write-1"
	runHook("", `{"hook_event_name":"preToolUse","conversation_id":"`+conv+`","generation_id":"`+gen+`","model":"grok-4.7","tool_name":"Write","tool_use_id":"`+writeID+`","tool_input":"{\"file_path\":\"/repo/notes.txt\",\"content\":\"hello\\n\"}"}`)
	runHook("", `{"hook_event_name":"postToolUse","conversation_id":"`+conv+`","generation_id":"`+gen+`","model":"grok-4.7","tool_name":"Write","tool_use_id":"`+writeID+`","tool_input":"{\"file_path\":\"/repo/notes.txt\",\"content\":\"hello\\n\"}","tool_output":"{\"file_path\":\"/repo/notes.txt\",\"success\":true}","duration":2.1}`)
	runHook("", `{"hook_event_name":"afterFileEdit","conversation_id":"`+conv+`","generation_id":"`+gen+`","model":"grok-4.7","file_path":"/repo/notes.txt","edits":[{"old_string":"","new_string":"hello\n"}]}`)

	// Shell fires preToolUse + beforeShellExecution + afterShellExecution + postToolUse with the same tool_use_id.
	shellID := "call-shell-1"
	runHook("", `{"hook_event_name":"preToolUse","conversation_id":"`+conv+`","generation_id":"`+gen+`","model":"grok-4.7","tool_name":"Shell","tool_use_id":"`+shellID+`","tool_input":{"command":"go test ./...","cwd":"/repo"}}`)
	runHook("", `{"hook_event_name":"beforeShellExecution","conversation_id":"`+conv+`","generation_id":"`+gen+`","model":"grok-4.7","tool_use_id":"`+shellID+`","command":"go test ./...","cwd":"/repo"}`)
	runHook("", `{"hook_event_name":"afterShellExecution","conversation_id":"`+conv+`","generation_id":"`+gen+`","model":"grok-4.7","tool_use_id":"`+shellID+`","command":"go test ./...","output":"ok\tpkg/otel\t0.2s\n","duration":200}`)
	runHook("", `{"hook_event_name":"postToolUse","conversation_id":"`+conv+`","generation_id":"`+gen+`","model":"grok-4.7","tool_name":"Shell","tool_use_id":"`+shellID+`","tool_input":{"command":"go test ./...","cwd":"/repo"},"tool_output":"{\"output\":\"ok\\tpkg/otel\\t0.2s\\n\",\"exitCode\":0}","duration":200}`)

	// MCP fires preToolUse + beforeMCPExecution + afterMCPExecution + postToolUse with the same tool_use_id.
	mcpID := "call-mcp-1"
	runHook("", `{"hook_event_name":"preToolUse","conversation_id":"`+conv+`","generation_id":"`+gen+`","model":"grok-4.7","tool_name":"MCP:browser_navigate","mcp_tool":"browser_navigate","tool_use_id":"`+mcpID+`","tool_input":{"url":"https://dev.23step.com"}}`)
	runHook("", `{"hook_event_name":"beforeMCPExecution","conversation_id":"`+conv+`","generation_id":"`+gen+`","model":"grok-4.7","tool_name":"browser_navigate","mcp_tool":"browser_navigate","tool_use_id":"`+mcpID+`","tool_input":"{\"url\":\"https://dev.23step.com\"}"}`)
	runHook("", `{"hook_event_name":"afterMCPExecution","conversation_id":"`+conv+`","generation_id":"`+gen+`","model":"grok-4.7","tool_name":"browser_navigate","mcp_tool":"browser_navigate","tool_use_id":"`+mcpID+`","result_json":"{\"content\":[{\"type\":\"text\",\"text\":\"Loaded page\"}]}","duration":120}`)
	runHook("", `{"hook_event_name":"postToolUse","conversation_id":"`+conv+`","generation_id":"`+gen+`","model":"grok-4.7","tool_name":"MCP:browser_navigate","mcp_tool":"browser_navigate","tool_use_id":"`+mcpID+`","tool_input":{"url":"https://dev.23step.com"},"tool_output":"{\"content\":[{\"type\":\"text\",\"text\":\"Loaded page\"}]}","duration":120}`)

	// Both afterAgentResponse and stop carry the turn's token usage; must count once and not append a ghost session event.
	runHook("", `{"hook_event_name":"afterAgentResponse","conversation_id":"`+conv+`","generation_id":"`+gen+`","model":"grok-4.7-xhigh-fast","text":"Cursor telemetry now captures thoughts, tool arguments, tool outputs, and file diffs.","input_tokens":177414,"output_tokens":3326,"cache_read_tokens":142336}`)
	runHook("", `{"hook_event_name":"stop","conversation_id":"`+conv+`","generation_id":"`+gen+`","model":"grok-4.7-xhigh-fast","status":"completed","input_tokens":177414,"output_tokens":3326,"cache_read_tokens":142336}`)

	sessionID := "cursor-agent-" + conv
	sum := sha256.Sum256([]byte(sessionID))
	stateDir := filepath.Join(stateRoot, "s23-"+strconv.Itoa(os.Getuid())+"-"+hex.EncodeToString(sum[:])[:12])
	ridBytes, err := os.ReadFile(filepath.Join(stateDir, "last_run_id"))
	if err != nil {
		t.Fatalf("read last_run_id: %v", err)
	}
	runID := strings.TrimSpace(string(ridBytes))
	shareRes := authed(t, ts, http.MethodPost, "/runs/"+runID+"/share", "{}")
	var shared contract.ShareResponse
	if err := decodeJSON(t, shareRes, &shared); err != nil {
		t.Fatal(err)
	}
	docRes := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shared.ShareID+".json", "", testOwner)
	var doc contract.StepDocument
	if err := decodeJSON(t, docRes, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Session) != 1 {
		t.Fatalf("expected exactly 1 run in session (cross-hook deduped), got %d: %+v", len(doc.Session), doc.Session)
	}
	if !doc.Finalized || doc.StepStatus != contract.StepStatusCompleted {
		t.Fatalf("finalized=%v status=%q, want completed", doc.Finalized, doc.StepStatus)
	}
	if doc.TokenUsage == nil || doc.TokenUsage.InputTokens != 177414 || doc.TokenUsage.OutputTokens != 3326 || doc.TokenUsage.CacheReadTokens != 142336 {
		t.Fatalf("token usage = %+v, want single-counted 177414/3326/142336", doc.TokenUsage)
	}

	// Expected clean sequence of 13 events (no duplicate Read/Shell/MCP/Write moments and no ghost Stop session):
	// 0: user_prompt
	// 1: thought (backdated by duration_ms before Grep preToolUse)
	// 2: tool_call Grep, 3: tool_result Grep
	// 4: tool_call Read, 5: tool_result Read
	// 6: tool_result Edit (StrReplace diff)
	// 7: tool_call Write, 8: tool_result Write
	// 9: tool_call Shell, 10: tool_result Shell
	// 11: tool_call MCP:browser_navigate, 12: tool_result MCP:browser_navigate
	// 13: assistant_response
	if len(doc.Events) != 14 {
		var dump []string
		for i, ev := range doc.Events {
			dump = append(dump, strconv.Itoa(i)+":"+ev.Kind+":"+ev.ToolName)
		}
		t.Fatalf("events = %d (%v), want 14", len(doc.Events), dump)
	}
	if doc.Events[0].Kind != "user_prompt" || !strings.Contains(doc.Events[0].Text, "Understand 23step.com") {
		t.Fatalf("ev[0] = %+v", doc.Events[0])
	}
	if doc.Events[1].Kind != "thought" || !strings.Contains(doc.Events[1].Text, "Inspect OTLP mapping") || doc.Events[1].Model != "grok-4.7-xhigh-fast" {
		t.Fatalf("expected single enriched thought at ev[1] before Grep tool_call, got %+v", doc.Events[1])
	}
	if doc.Events[2].Kind != "tool_call" || doc.Events[2].ToolName != "Grep" || !strings.Contains(doc.Events[2].Args, `"afterAgentThought"`) {
		t.Fatalf("ev[2] Grep call = %+v", doc.Events[2])
	}
	if doc.Events[3].Kind != "tool_result" || doc.Events[3].ToolName != "Grep" || !strings.Contains(doc.Events[3].Result, `"success":true`) {
		t.Fatalf("ev[3] Grep result = %+v", doc.Events[3])
	}
	if doc.Events[6].Kind != "tool_result" || doc.Events[6].ToolName != "Edit" || !strings.Contains(doc.Events[6].Args, `"newLine()\n"`) {
		t.Fatalf("ev[6] Edit = %+v", doc.Events[6])
	}
	if doc.Events[10].Kind != "tool_result" || doc.Events[10].ToolName != "Shell" || !strings.Contains(doc.Events[10].Result, "ok\tpkg/otel\t0.2s") {
		t.Fatalf("ev[10] Shell result = %+v", doc.Events[10])
	}
	if doc.Events[12].Kind != "tool_result" || doc.Events[12].ToolName != "MCP:browser_navigate" || doc.Events[12].Result != "Loaded page" {
		t.Fatalf("ev[12] MCP result = %+v", doc.Events[12])
	}
	if doc.Events[13].Kind != "assistant_response" || !strings.Contains(doc.Events[13].Text, "Cursor telemetry now captures") {
		t.Fatalf("ev[13] response = %+v", doc.Events[13])
	}
}

func TestAntigravitySummaryDBMetadataAutoStopAndKilled(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Fatal("python3 is required")
	}
	script := filepath.Clean("../../../.agents/hooks/step23_otel.py")
	if _, err := os.Stat(script); err != nil {
		t.Fatal(err)
	}
	ts := newStoppedServer(t, Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner,
	})
	stateRoot := t.TempDir()
	dbPath := filepath.Join(t.TempDir(), "conversation_summaries.db")

	// Helper to create/update rows in the synthetic Antigravity SQLite summary DB, including raw_summary protobuf bytes.
	upsertSummaryRow := func(convID, title, status, agentName string, killed int, repo, branch, workspaceURI, agentRole string) {
		t.Helper()
		py := `
import sqlite3, sys

db_path, cid, title, status, agent_name, killed_s, repo, branch, ws_uri, role = sys.argv[1:11]
killed = int(killed_s)

def varint(n):
    out = bytearray()
    while True:
        b = n & 0x7F
        n >>= 7
        if n:
            out.append(b | 0x80)
        else:
            out.append(b)
            break
    return bytes(out)

def field_bytes(num, data):
    if isinstance(data, str):
        data = data.encode("utf-8")
    return varint((num << 3) | 2) + varint(len(data)) + data

ws_msg = b""
if ws_uri:
    ws_msg += field_bytes(1, ws_uri)
if repo:
    ws_msg += field_bytes(3, field_bytes(1, repo))
if branch:
    ws_msg += field_bytes(4, branch)

cfg_msg = b""
if agent_name or role:
    sub_msg = b""
    if agent_name:
        sub_msg += field_bytes(1, agent_name)
    if role:
        sub_msg += field_bytes(2, role)
    cfg_msg += field_bytes(8, sub_msg)

raw_blob = b""
if ws_msg:
    raw_blob += field_bytes(9, ws_msg)
if cfg_msg:
    raw_blob += field_bytes(17, cfg_msg)

conn = sqlite3.connect(db_path)
conn.execute("""
CREATE TABLE IF NOT EXISTS conversation_summaries (
    conversation_id TEXT PRIMARY KEY,
    title TEXT,
    step_count INTEGER,
    last_modified_time TEXT,
    workspace_uris TEXT,
    status TEXT,
    agent_name TEXT,
    parent_conversation_id TEXT,
    nesting_depth INTEGER,
    not_fully_idle INTEGER,
    killed INTEGER,
    last_user_input_step_index INTEGER,
    raw_summary BLOB
)
""")
conn.execute("""
INSERT OR REPLACE INTO conversation_summaries
(conversation_id, title, step_count, last_modified_time, workspace_uris, status, agent_name, parent_conversation_id, nesting_depth, not_fully_idle, killed, last_user_input_step_index, raw_summary)
VALUES (?, ?, 12, '2026-11-22T04:00:00Z', ?, ?, ?, '', 0, ?, ?, 0, ?)
""", (cid, title, '["' + ws_uri + '"]' if ws_uri else '[]', status, agent_name, 1 if status == 'CASCADE_RUN_STATUS_RUNNING' else 0, killed, raw_blob))
conn.commit()
conn.close()
`
		cmd := exec.Command("python3", "-c", py, dbPath, convID, title, status, agentName, strconv.Itoa(killed), repo, branch, workspaceURI, agentRole)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("upsert summary row: %v\n%s", err, out)
		}
	}

	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + t.TempDir(),
		"STEP23_STATE_ROOT=" + stateRoot,
		"STEP23_AGY_SUMMARY_DB=" + dbPath,
		"STEP23_OTEL_KEY=" + testToken,
		"STEP23_OTEL_ENDPOINT=" + ts.URL,
		"STEP23_OTEL_TIMEOUT=5",
		"STEP23_DAEMON=0",
		"STEP23_DISABLE_TURN_WATCHER=0",
		"STEP23_TURN_POLL_SECONDS=0.1",
	}
	runHook := func(payload string) {
		t.Helper()
		cmd := exec.Command("python3", script)
		cmd.Stdin = strings.NewReader(payload)
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("hook failed: %v\n%s", err, out)
		}
	}
	stateDirFor := func(conv string) string {
		sessionID := "gemini-agent-" + conv
		sum := sha256.Sum256([]byte(sessionID))
		return filepath.Join(stateRoot, "s23-"+strconv.Itoa(os.Getuid())+"-"+hex.EncodeToString(sum[:])[:12])
	}
	readDoc := func(runID string) contract.StepDocument {
		t.Helper()
		var last string
		for attempt := 0; attempt < 8; attempt++ {
			shareRes := authed(t, ts, http.MethodPost, "/runs/"+runID+"/share", "{}")
			if shareRes.StatusCode >= 500 {
				last = string(readBodyBytes(t, shareRes))
				time.Sleep(50 * time.Millisecond)
				continue
			}
			var shared contract.ShareResponse
			if err := decodeJSON(t, shareRes, &shared); err != nil {
				t.Fatal(err)
			}
			res := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shared.ShareID+".json", "", testOwner)
			if res.StatusCode >= 500 {
				last = string(readBodyBytes(t, res))
				time.Sleep(50 * time.Millisecond)
				continue
			}
			var doc contract.StepDocument
			if err := decodeJSON(t, res, &doc); err != nil {
				t.Fatal(err)
			}
			return doc
		}
		t.Fatalf("step document stayed unavailable: %s", last)
		return contract.StepDocument{}
	}

	// Case 1: Agent starts RUNNING, runs a tool, then stops WITHOUT firing Stop hook and WITHOUT any follow-up user message!
	// Transitioning conversation_summaries.db status -> CASCADE_RUN_STATUS_IDLE must auto-finalize the run via --watch-turn
	// and populate session_title, conversation_id, agent_name, agent_role, git_repo, git_branch, workspace!
	convIdle := "agy-conv-idle-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	upsertSummaryRow(
		convIdle,
		"Fix stuck running status on dev.23step.com",
		"CASCADE_RUN_STATUS_RUNNING",
		"self",
		0,
		"KonradJanica/23step.com",
		"fix/auto-finalize",
		"file:///Users/konradjanica/23step.com",
		"Lead Engineer",
	)
	runHook(`{"hookEventName":"PreInvocation","conversationId":"` + convIdle + `","invocationNum":1,"lastUserInput":"<USER_REQUEST>\nWhy is this run still running?\n</USER_REQUEST>"}`)
	runHook(`{"hookEventName":"PostToolUse","conversationId":"` + convIdle + `","toolName":"read_file","toolCall":{"args":{"Path":"/repo/step23_otel.py"}},"toolResponse":"ok"}`)

	rid1Bytes, err := os.ReadFile(filepath.Join(stateDirFor(convIdle), "last_run_id"))
	if err != nil {
		t.Fatalf("read last_run_id: %v", err)
	}
	rid1 := strings.TrimSpace(string(rid1Bytes))
	docRunning := readDoc(rid1)
	if docRunning.Finalized {
		t.Fatal("expected run to still be running while DB status is CASCADE_RUN_STATUS_RUNNING")
	}
	if docRunning.ConversationID != convIdle || docRunning.SessionTitle != "Fix stuck running status on dev.23step.com" ||
		docRunning.AgentName != "self" || docRunning.AgentRole != "Lead Engineer" ||
		docRunning.GitRepo != "KonradJanica/23step.com" || docRunning.GitBranch != "fix/auto-finalize" ||
		docRunning.Workspace != "/Users/konradjanica/23step.com" {
		t.Fatalf("unexpected DB metadata on live run: %+v", docRunning)
	}

	// Transition DB to IDLE (simulating user clicking Stop / agent going idle with Stop hook skipped).
	upsertSummaryRow(
		convIdle,
		"Fix stuck running status on dev.23step.com",
		"CASCADE_RUN_STATUS_IDLE",
		"self",
		0,
		"KonradJanica/23step.com",
		"fix/auto-finalize",
		"file:///Users/konradjanica/23step.com",
		"Lead Engineer",
	)
	deadline := time.Now().Add(6 * time.Second)
	var docFinal contract.StepDocument
	for time.Now().Before(deadline) {
		docFinal = readDoc(rid1)
		if docFinal.Finalized {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !docFinal.Finalized {
		t.Fatalf("expected --watch-turn to auto-finalize run when conversation_summaries.db became IDLE, still running: %+v", docFinal)
	}

	// Case 2: Killed conversation (killed=1 in conversation_summaries.db) marks Killed=true and status_label="Killed"!
	convKilled := "agy-conv-killed-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	upsertSummaryRow(
		convKilled,
		"Killed subagent investigation",
		"CASCADE_RUN_STATUS_RUNNING",
		"browser",
		0,
		"KonradJanica/23step.com",
		"fix/auto-finalize",
		"file:///Users/konradjanica/23step.com",
		"Browser Inspector",
	)
	runHook(`{"hookEventName":"PreInvocation","conversationId":"` + convKilled + `","invocationNum":1,"lastUserInput":"<USER_REQUEST>\nInspect live localhost\n</USER_REQUEST>"}`)
	rid2Bytes, err := os.ReadFile(filepath.Join(stateDirFor(convKilled), "last_run_id"))
	if err != nil {
		t.Fatalf("read killed last_run_id: %v", err)
	}
	rid2 := strings.TrimSpace(string(rid2Bytes))

	upsertSummaryRow(
		convKilled,
		"Killed subagent investigation",
		"CASCADE_RUN_STATUS_IDLE",
		"browser",
		1,
		"KonradJanica/23step.com",
		"fix/auto-finalize",
		"file:///Users/konradjanica/23step.com",
		"Browser Inspector",
	)
	deadline = time.Now().Add(6 * time.Second)
	var docKilled contract.StepDocument
	for time.Now().Before(deadline) {
		docKilled = readDoc(rid2)
		if docKilled.Finalized {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !docKilled.Finalized || !docKilled.Killed || docKilled.StepStatusLabel != "Killed" {
		t.Fatalf("expected killed conversation to finalize with Killed=true and label=Killed, got finalized=%v killed=%v label=%q", docKilled.Finalized, docKilled.Killed, docKilled.StepStatusLabel)
	}
}

func TestTurnWatcherFinalizesWhenHarnessProcessDies(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX process liveness test")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Fatal("python3 is required")
	}
	script := filepath.Clean("../../../.agents/hooks/step23_otel.py")
	ts := newStoppedServer(t, Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner,
	})
	stateRoot := t.TempDir()

	// Spawn a dummy long-lived "harness" process so we can SIGKILL it mid-turn.
	sleeper := exec.Command("python3", "-c", "import time; time.sleep(30)")
	if err := sleeper.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if sleeper.Process != nil {
			_ = sleeper.Process.Kill()
			_, _ = sleeper.Process.Wait()
		}
	})

	conv := "dead-ppid-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	cmd := exec.Command("python3", script, "--claude")
	cmd.Stdin = strings.NewReader(`{"hook_event_name":"UserPromptSubmit","session_id":"` + conv + `","prompt":"Run migration before IDE crash"}`)
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + t.TempDir(),
		"STEP23_STATE_ROOT=" + stateRoot,
		"STEP23_AGY_SUMMARY_DB=none",
		"STEP23_HARNESS_PID=" + strconv.Itoa(sleeper.Process.Pid),
		"STEP23_OTEL_KEY=" + testToken,
		"STEP23_OTEL_ENDPOINT=" + ts.URL,
		"STEP23_DAEMON=0",
		"STEP23_DISABLE_TURN_WATCHER=0",
		"STEP23_TURN_POLL_SECONDS=0.1",
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("hook failed: %v\n%s", err, out)
	}

	sessionID := "claude-agent-" + conv
	sum := sha256.Sum256([]byte(sessionID))
	stateDir := filepath.Join(stateRoot, "s23-"+strconv.Itoa(os.Getuid())+"-"+hex.EncodeToString(sum[:])[:12])
	ridBytes, err := os.ReadFile(filepath.Join(stateDir, "last_run_id"))
	if err != nil {
		t.Fatalf("read last_run_id: %v", err)
	}
	runID := strings.TrimSpace(string(ridBytes))
	shareRes := authed(t, ts, http.MethodPost, "/runs/"+runID+"/share", "{}")
	var shared contract.ShareResponse
	if err := decodeJSON(t, shareRes, &shared); err != nil {
		t.Fatal(err)
	}

	// Kill the simulated harness process (kill -9) and verify --watch-turn finalizes the run automatically!
	_ = sleeper.Process.Signal(syscall.SIGKILL)
	_, _ = sleeper.Process.Wait()

	deadline := time.Now().Add(6 * time.Second)
	var doc contract.StepDocument
	for time.Now().Before(deadline) {
		res := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shared.ShareID+".json", "", testOwner)
		if err := decodeJSON(t, res, &doc); err != nil {
			t.Fatal(err)
		}
		if doc.Finalized {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !doc.Finalized {
		t.Fatalf("expected --watch-turn to finalize run after harness PID exited, still unfinalized: %+v", doc)
	}
}

func TestHookDetectsGoChromeTestsAndCapturesBackgroundTaskCDP(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Fatal("python3 is required")
	}
	requireChrome(t)
	script, binPath := buildHookTestDist(t)
	repoRoot, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}

	// 1. Verify resolve_tool_cdp_url detects Go Chrome tests (both explicit port & devToolsLoopbackArgs helper)
	//    while skipping pure non-browser Go unit tests.
	pyCheck := `import importlib.util, json, sys
spec = importlib.util.spec_from_file_location("s23", sys.argv[1])
mod = importlib.util.module_from_spec(spec)
spec.loader.exec_module(mod)
root = sys.argv[2]
r1 = mod.resolve_tool_cdp_url({"cwd": root, "toolCall": {"name": "run_command", "args": {"CommandLine": 'go test -v ./internal/api -run "TestViewerModesScreenshotsOnlyAndTextImageAnnotationsInChrome|TestCollapseEventsAndSectionsInContextAndTextViews"'}}})
r2 = mod.resolve_tool_cdp_url({"cwd": root, "toolCall": {"name": "run_command", "args": {"CommandLine": 'go test -v ./internal/api -run "TestGridPreviewScreenshots"'}}})
r3 = mod.resolve_tool_cdp_url({"cwd": root, "toolCall": {"name": "run_command", "args": {"CommandLine": 'go test -v ./internal/api -run "TestHighlightExcerpt"'}}})
r4 = mod.resolve_tool_cdp_url({"cwd": root, "toolCall": {"name": "run_command", "args": {"CommandLine": 'go test ./internal/api -run "TestStepPlayerInChrome|TestCommandCardInChrome" -count=1'}}})
print(json.dumps({"chrome": list(r1), "helper": list(r2), "unit": list(r3), "player": list(r4)}))
`
	pyCmd := exec.Command("python3", "-c", pyCheck, script, repoRoot)
	pyCmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}
	pyOut, err := pyCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("python check failed: %v\n%s", err, pyOut)
	}
	var resolved struct {
		Chrome []any `json:"chrome"`
		Helper []any `json:"helper"`
		Unit   []any `json:"unit"`
		Player []any `json:"player"`
	}
	if err := json.Unmarshal(pyOut, &resolved); err != nil {
		t.Fatalf("unmarshal python check %q: %v", pyOut, err)
	}
	if fmt.Sprint(resolved.Chrome) != "[true http://127.0.0.1:9222]" ||
		fmt.Sprint(resolved.Helper) != "[true http://127.0.0.1:9222]" ||
		fmt.Sprint(resolved.Player) != "[true http://127.0.0.1:9222]" ||
		fmt.Sprint(resolved.Unit) != "[false ]" {
		t.Fatalf("unexpected Go test CDP resolution: %+v", resolved)
	}

	// 2. End-to-end: backgrounded `go test` with status="RUNNING" in transcript hydrates bg-task-140,
	//    starts background 23step daemon on the Go test's CDP port, captures Chrome screenshots after parent Stop,
	//    and finalizes bg-task-140 as completed when <SYSTEM_MESSAGE> arrives.
	ts := newStoppedServer(t, Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner,
	})
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, `<!doctype html><title>Go Test Background CDP</title><body style="margin:0;background:#0ea5e9"><h1>BG Test</h1></body>`)
	}))
	t.Cleanup(site.Close)

	port, wsURL, _ := launchChrome(t, "--remote-debugging-port=0")
	workRoot := t.TempDir()
	pkgDir := filepath.Join(workRoot, "pkg")
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	testGoSrc := fmt.Sprintf(`package pkg
import "testing"
func TestMiniBrowserInChrome(t *testing.T) {
	launchChrome(t, "--remote-debugging-address=127.0.0.1", "--remote-debugging-port=%d")
}
`, port)
	if err := os.WriteFile(filepath.Join(pkgDir, "viewer_test.go"), []byte(testGoSrc), 0o600); err != nil {
		t.Fatal(err)
	}

	convID := "bg-gotest-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	brainConvDir := filepath.Join(t.TempDir(), "brain", convID, ".system_generated")
	logsDir := filepath.Join(brainConvDir, "logs")
	tasksDir := filepath.Join(brainConvDir, "tasks")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(tasksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	transcriptPath := filepath.Join(logsDir, "transcript.jsonl")
	taskLogPath := filepath.Join(tasksDir, "task-140.log")
	if err := os.WriteFile(taskLogPath, []byte("=== RUN TestMiniBrowserInChrome\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	stateRoot, err := os.MkdirTemp("/tmp", "s23sr-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(stateRoot) })
	cleanHome := t.TempDir()
	bgSessionID := "gemini-agent-" + convID + "-bg-task-140"
	sumBg := sha256.Sum256([]byte(bgSessionID))
	bgStateDir := filepath.Join(stateRoot, "s23-"+strconv.Itoa(os.Getuid())+"-"+hex.EncodeToString(sumBg[:])[:12])
	sumFg := sha256.Sum256([]byte("gemini-agent-" + convID))
	fgStateDir := filepath.Join(stateRoot, "s23-"+strconv.Itoa(os.Getuid())+"-"+hex.EncodeToString(sumFg[:])[:12])
	t.Cleanup(func() {
		_ = exec.Command(binPath, "stop", "--state-dir", bgStateDir).Run()
		_ = exec.Command(binPath, "stop", "--state-dir", fgStateDir).Run()
	})

	runHook := func(payload string) {
		t.Helper()
		cmd := exec.Command("python3", script)
		cmd.Stdin = strings.NewReader(payload)
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"),
			"HOME=" + cleanHome,
			"STEP23_STATE_ROOT=" + stateRoot,
			"STEP23_AGY_SUMMARY_DB=none",
			"STEP23_BIN=" + binPath,
			"STEP23_OTEL_KEY=" + testToken,
			"STEP23_OTEL_ENDPOINT=" + ts.URL,
			"STEP23_OTEL_TIMEOUT=5",
			"STEP23_BG_POLL_SECONDS=0.1",
		}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("hook failed: %v\n%s", err, out)
		}
	}

	cmdLine := `go test -v ./pkg -run "TestMiniBrowserInChrome"`
	initialLines := []string{
		`{"step_index":0,"type":"USER_INPUT","created_at":"2026-11-22T12:42:00Z","content":"<USER_REQUEST>\nRun viewer Chrome tests\n</USER_REQUEST>"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-11-22T12:42:05Z","model":"gemini-4-carbon","thinking":"Running Chrome test suite.","tool_calls":[{"name":"run_command","args":{"CommandLine":` + strconv.Quote(cmdLine) + `,"WaitMsBeforeAsync":10000,"toolSummary":"Run viewer Chrome tests"}}]}`,
	}
	if err := os.WriteFile(transcriptPath, []byte(strings.Join(initialLines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	runHook(`{"hookEventName":"PreInvocation","conversationId":"` + convID + `","invocationNum":1,"cwd":` + strconv.Quote(workRoot) + `,"transcriptPath":` + strconv.Quote(filepath.ToSlash(transcriptPath)) + `}`)
	runHook(`{"hookEventName":"PreToolUse","conversationId":"` + convID + `","cwd":` + strconv.Quote(workRoot) + `,"stepIdx":1,"toolCall":{"id":"tc-bg","name":"run_command","args":{"CommandLine":` + strconv.Quote(cmdLine) + `,"toolSummary":"Run viewer Chrome tests"}}}`)

	// PostToolUse fires before step_index 2 flushes to transcript.jsonl (enqueuing pending_posttool),
	// then step_index 2 flushes with status="RUNNING" right before Stop!
	runHook(`{"hookEventName":"PostToolUse","conversationId":"` + convID + `","cwd":` + strconv.Quote(workRoot) + `,"stepIdx":1,"toolCall":{"id":"tc-bg","name":"run_command","args":{"CommandLine":` + strconv.Quote(cmdLine) + `,"toolSummary":"Run viewer Chrome tests"}}}`)

	bgTaskLine := `{"step_index":2,"source":"MODEL","type":"GENERIC","status":"RUNNING","created_at":"2026-11-22T12:42:13Z","content":"Created At: 2026-11-22T13:42:13+01:00\nTool is running as a background task with task id: ` + convID + `/task-140\nTask Description: ` + strings.ReplaceAll(cmdLine, `"`, `\"`) + `\nTask logs are available at: file://` + filepath.ToSlash(taskLogPath) + `\n"}`
	replyLine := `{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-22T12:42:15Z","model":"gemini-4-carbon","content":"Running tests in background."}`
	withRunning := append(initialLines, bgTaskLine, replyLine)
	if err := os.WriteFile(transcriptPath, []byte(strings.Join(withRunning, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Exercise AfterModel -> AfterAgent (.gemini/settings.json hook sequence) so hydrated_posttool_bg
	// created during AfterModel is flushed immediately rather than stranded until the next turn.
	runHook(`{"hookEventName":"AfterModel","conversationId":"` + convID + `","cwd":` + strconv.Quote(workRoot) + `,"transcriptPath":` + strconv.Quote(filepath.ToSlash(transcriptPath)) + `}`)
	runHook(`{"hookEventName":"AfterAgent","conversationId":"` + convID + `","cwd":` + strconv.Quote(workRoot) + `,"transcriptPath":` + strconv.Quote(filepath.ToSlash(transcriptPath)) + `}`)

	// Now parent daemon is stopped, while bg-task-140's daemon is active and owns `port`!
	time.Sleep(350 * time.Millisecond)
	_ = cdpResult(t, wsURL, "Page.navigate", map[string]any{"url": site.URL + "/viewer"})
	waitJS(t, wsURL, `document.readyState === "complete" && document.title === "Go Test Background CDP"`)
	time.Sleep(900 * time.Millisecond)

	// Background task completes -> SYSTEM_MESSAGE arrives in transcript.jsonl; --watch-bg-task reconciles and finalizes it.
	wakeupLine := `{"step_index":4,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":"2026-11-22T12:42:25Z","content":"<SYSTEM_MESSAGE>\n[Message] timestamp=2026-11-22T12:42:25Z sender=` + convID + `/task-140 priority=MESSAGE_PRIORITY_HIGH content=Task id \"` + convID + `/task-140\" finished with result:\nCommand exited with code 0.\n\nCommand output:\n--- PASS: TestMiniBrowserInChrome (1.20s)\nPASS\n</SYSTEM_MESSAGE>"}`
	withDone := append(withRunning, wakeupLine)
	if err := os.WriteFile(transcriptPath, []byte(strings.Join(withDone, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	ridBytes, err := os.ReadFile(filepath.Join(bgStateDir, "last_run_id"))
	if err != nil {
		t.Fatalf("expected bg_state_dir/last_run_id to exist: %v", err)
	}
	bgRunID := strings.TrimSpace(string(ridBytes))
	shareRes := authed(t, ts, http.MethodPost, "/runs/"+bgRunID+"/share", "{}")
	var shared contract.ShareResponse
	if err := decodeJSON(t, shareRes, &shared); err != nil {
		t.Fatal(err)
	}

	var bgDoc contract.StepDocument
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		res := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shared.ShareID+".json", "", testOwner)
		if err := decodeJSON(t, res, &bgDoc); err != nil {
			t.Fatal(err)
		}
		if bgDoc.Finalized {
			break
		}
		time.Sleep(120 * time.Millisecond)
	}
	if !bgDoc.Finalized || bgDoc.StepStatus != "completed" {
		t.Fatalf("expected bg-task-140 to finalize as completed, got finalized=%v status=%q", bgDoc.Finalized, bgDoc.StepStatus)
	}
	if len(bgDoc.Frames) == 0 {
		t.Fatalf("expected bg-task-140 to capture headless Chrome CDP screenshots, got 0 frames")
	}
}

func TestOTelHookCursorThirdPartyClaudeGuard(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Fatal("python3 is required")
	}
	agentsScript := filepath.Clean("../../../.agents/hooks/step23_otel.py")
	cursorScript := filepath.Clean("../../../.cursor/hooks/step23_otel.py")
	ts := newStoppedServer(t, Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner,
	})
	stateRoot := t.TempDir()
	baseEnv := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + t.TempDir(),
		"STEP23_STATE_ROOT=" + stateRoot,
		"STEP23_AGY_SUMMARY_DB=none",
		"STEP23_CURSOR_STATE_DB=none",
		"STEP23_OTEL_KEY=" + testToken,
		"STEP23_OTEL_ENDPOINT=" + ts.URL,
		"STEP23_DAEMON=0",
		"STEP23_DISABLE_TURN_WATCHER=1",
	}

	run := func(script string, args []string, extraEnv []string, stdin string) string {
		t.Helper()
		cmd := exec.Command("python3", append([]string{script}, args...)...)
		cmd.Stdin = strings.NewReader(stdin)
		cmd.Env = append(append([]string{}, baseEnv...), extraEnv...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("hook %s %v failed: %v\n%s", filepath.Base(script), args, err, out)
		}
		return strings.TrimSpace(string(out))
	}

	// 1. Cursor fires both .cursor/hooks.json and .claude/settings.json (--claude) for the same turn.
	// The --claude hook must return {} and exit 0 without creating a duplicate claude-agent-* run/state dir.
	curConv := "9c1893ab-2e93-4e44-aeef-cfef0dd9518c"
	curGen := "78894c4e-e432-46e2-b8d3-5713dd7b022c"
	if got := run(
		agentsScript,
		[]string{"--claude"},
		[]string{"CURSOR_PROJECT_DIR=/repo"},
		`{"hook_event_name":"UserPromptSubmit","conversation_id":"`+curConv+`","generation_id":"`+curGen+`","cursor_version":"2.1.0","workspace_roots":["/repo"],"model":"grok-4.7-xhigh-fast","prompt":"What's the weather tomorrow?"}`,
	); got != "{}" {
		t.Fatalf("expected {} from guarded --claude hook, got %q", got)
	}
	run(
		cursorScript,
		nil,
		nil,
		`{"hook_event_name":"beforeSubmitPrompt","conversation_id":"`+curConv+`","generation_id":"`+curGen+`","cursor_version":"2.1.0","workspace_roots":["/repo"],"model":"grok-4.7-xhigh-fast","prompt":"What's the weather tomorrow?"}`,
	)
	// Even if a later Cursor Claude-compat event omits cursor_version/generation_id and passes session_id,
	// existing cursor-agent-<conv> state dir / CURSOR_PROJECT_DIR still suppresses the duplicate.
	if got := run(
		agentsScript,
		[]string{"--claude"},
		nil,
		`{"hook_event_name":"PreToolUse","session_id":"`+curConv+`","tool_name":"Shell","tool_input":{"command":"curl -fsS https://wttr.in"}}`,
	); got != "{}" {
		t.Fatalf("expected {} on follow-up PreToolUse, got %q", got)
	}
	run(
		cursorScript,
		nil,
		nil,
		`{"hook_event_name":"stop","conversation_id":"`+curConv+`","generation_id":"`+curGen+`","status":"completed"}`,
	)

	claudeDupSum := sha256.Sum256([]byte("claude-agent-" + curConv))
	claudeDupDir := filepath.Join(stateRoot, "s23-"+strconv.Itoa(os.Getuid())+"-"+hex.EncodeToString(claudeDupSum[:])[:12])
	if _, err := os.Stat(claudeDupDir); !os.IsNotExist(err) {
		t.Fatalf("expected no claude-agent state dir %s for Cursor turn, stat err=%v", claudeDupDir, err)
	}

	// 2. Real Claude Code (e.g. launched inside Cursor's integrated terminal with CURSOR_TRACE_ID set)
	// must NOT be suppressed when CLAUDECODE=1 or transcript_path is under /.claude/.
	realClaudeSess := "real-claude-sess-42"
	run(
		agentsScript,
		[]string{"--claude"},
		[]string{"CLAUDECODE=1", "CLAUDE_CODE_ENTRYPOINT=cli", "CURSOR_TRACE_ID=term-inherited", "CURSOR_PROJECT_DIR=/repo"},
		`{"hook_event_name":"UserPromptSubmit","session_id":"`+realClaudeSess+`","transcript_path":"/tmp/.claude/projects/repo/`+realClaudeSess+`.jsonl","prompt":"Run real Claude Code turn"}`,
	)
	realClaudeSum := sha256.Sum256([]byte("claude-agent-" + realClaudeSess))
	realClaudeDir := filepath.Join(stateRoot, "s23-"+strconv.Itoa(os.Getuid())+"-"+hex.EncodeToString(realClaudeSum[:])[:12])
	if _, err := os.ReadFile(filepath.Join(realClaudeDir, "last_run_id")); err != nil {
		t.Fatalf("expected real Claude Code run to be recorded in %s: %v", realClaudeDir, err)
	}
}

func TestPreTurnHookStepLinkInjectionAcrossHarnesses(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Fatal("python3 is required")
	}
	agentsScript := filepath.Clean("../../../.agents/hooks/step23_otel.py")
	cursorScript := filepath.Clean("../../../.cursor/hooks/step23_otel.py")
	for _, sc := range []string{agentsScript, cursorScript} {
		if _, err := os.Stat(sc); err != nil {
			t.Fatal(err)
		}
	}

	ts := newStoppedServer(t, Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner,
	})
	stateRoot := t.TempDir()
	baseEnv := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + t.TempDir(),
		"STEP23_STATE_ROOT=" + stateRoot,
		"STEP23_OTEL_KEY=" + testToken,
		"STEP23_OTEL_ENDPOINT=" + ts.URL,
		"STEP23_OTEL_TIMEOUT=5",
		"STEP23_DAEMON=0",
		"STEP23_DISABLE_RECONCILER=1",
		"STEP23_DISABLE_TURN_WATCHER=1",
	}

	runJSON := func(script string, args []string, extraEnv []string, stdin string) map[string]any {
		t.Helper()
		cmd := exec.Command("python3", append([]string{script}, args...)...)
		cmd.Stdin = strings.NewReader(stdin)
		cmd.Env = append(append([]string{}, baseEnv...), extraEnv...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("hook %s %v failed: %v\n%s", filepath.Base(script), args, err, out)
		}
		trimmed := strings.TrimSpace(string(out))
		if trimmed == "" {
			return map[string]any{}
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(trimmed), &m); err != nil {
			t.Fatalf("invalid hook JSON %q: %v", trimmed, err)
		}
		return m
	}

	stepURLForSession := func(sessionID string) string {
		t.Helper()
		sum := sha256.Sum256([]byte(sessionID))
		dir := filepath.Join(stateRoot, "s23-"+strconv.Itoa(os.Getuid())+"-"+hex.EncodeToString(sum[:])[:12])
		ridBytes, err := os.ReadFile(filepath.Join(dir, "last_run_id"))
		if err != nil {
			t.Fatalf("read last_run_id for %s: %v", sessionID, err)
		}
		rid := strings.TrimSpace(string(ridBytes))
		shareRes := authed(t, ts, http.MethodPost, "/runs/"+rid+"/share", "{}")
		var sh contract.ShareResponse
		if err := decodeJSON(t, shareRes, &sh); err != nil {
			t.Fatal(err)
		}
		return sh.StepURL
	}

	// 0. Default (opt-in off): neither step link nor progress bar prompt is injected across Antigravity, Claude Code, or Cursor.
	agDef := runJSON(agentsScript, nil, nil, `{"hookEventName":"PreInvocation","conversationId":"ag-default-off","invocationNum":0,"lastUserInput":"<USER_REQUEST>\nDefault turn\n</USER_REQUEST>"}`)
	if _, has := agDef["injectSteps"]; has {
		t.Fatalf("expected Antigravity default to omit step-link injection unless opted in, got %+v", agDef)
	}
	ccDef := runJSON(agentsScript, []string{"--claude"}, []string{"CLAUDECODE=1"}, `{"hook_event_name":"UserPromptSubmit","session_id":"cc-default-off","prompt":"Default claude turn"}`)
	if strings.Contains(stringifyMap(ccDef), "[23step") {
		t.Fatalf("expected Claude default to omit step-link injection unless opted in, got %+v", ccDef)
	}
	curDef := runJSON(cursorScript, nil, nil, `{"hook_event_name":"beforeSubmitPrompt","conversation_id":"cur-default-off","prompt":"Default cursor turn"}`)
	if strings.Contains(stringifyMap(curDef), "[23step") {
		t.Fatalf("expected Cursor default to omit step-link injection unless opted in, got %+v", curDef)
	}

	// 0b. Opting in to --progress-bar alone (without --step-link) injects progress guidance without posting the step link at the end.
	agProgOnly := runJSON(agentsScript, []string{"--progress-bar"}, nil, `{"hookEventName":"PreInvocation","conversationId":"ag-prog-only","invocationNum":0,"lastUserInput":"<USER_REQUEST>\nProgress only\n</USER_REQUEST>"}`)
	if !strings.Contains(stringifyMap(agProgOnly), "calibrate the live progress bar") || strings.Contains(stringifyMap(agProgOnly), "Include this step link at the end") {
		t.Fatalf("expected --progress-bar alone to calibrate progress without step link footer, got %+v", agProgOnly)
	}

	// 1. Antigravity PreInvocation with --step-link: injects step link on turn start (omitting opt-in progress bar prompt unless --progress-bar is also set), deduplicates mid-turn, and rotates URL on Turn 2.
	ag1 := runJSON(agentsScript, []string{"--step-link"}, nil, `{"hookEventName":"PreInvocation","conversationId":"ag-link-1","invocationNum":0,"lastUserInput":"<USER_REQUEST>\nFirst turn\n</USER_REQUEST>"}`)
	agURL1 := stepURLForSession("gemini-agent-ag-link-1")
	if !strings.Contains(stringifyMap(ag1), agURL1) || !strings.Contains(stringifyMap(ag1), "[23step Active Step]") || !strings.Contains(stringifyMap(ag1), "Include this step link at the end") {
		t.Fatalf("Antigravity Turn 1 missing step URL %s: %+v", agURL1, ag1)
	}
	if strings.Contains(stringifyMap(ag1), "calibrate the live progress bar") {
		t.Fatalf("expected progress bar prompt to be omitted unless --progress-bar is also set, got: %+v", ag1)
	}
	agMid := runJSON(agentsScript, []string{"--step-link"}, nil, `{"hookEventName":"PreInvocation","conversationId":"ag-link-1","invocationNum":1,"lastUserInput":"<USER_REQUEST>\nFirst turn\n</USER_REQUEST>"}`)
	if _, has := agMid["injectSteps"]; has {
		t.Fatalf("Antigravity mid-turn PreInvocation duplicated step link: %+v", agMid)
	}
	_ = runJSON(agentsScript, []string{"--step-link"}, nil, `{"hookEventName":"Stop","conversationId":"ag-link-1","terminationReason":"NO_TOOL_CALL"}`)
	ag2 := runJSON(agentsScript, []string{"--step-link", "--progress-bar"}, nil, `{"hookEventName":"PreInvocation","conversationId":"ag-link-1","invocationNum":0,"lastUserInput":"<USER_REQUEST>\nSecond turn\n</USER_REQUEST>"}`)
	agURL2 := stepURLForSession("gemini-agent-ag-link-1")
	if agURL2 == agURL1 || !strings.Contains(stringifyMap(ag2), agURL2) || strings.Contains(stringifyMap(ag2), agURL1) {
		t.Fatalf("Antigravity Turn 2 expected fresh step URL %s (not %s): %+v", agURL2, agURL1, ag2)
	}
	if !strings.Contains(stringifyMap(ag2), "calibrate the live progress bar") || !strings.Contains(stringifyMap(ag2), "Include this step link at the end") {
		t.Fatalf("expected --step-link --progress-bar opt-in to include both step link and progress calibration prompt, got: %+v", ag2)
	}

	// 2. Claude Code UserPromptSubmit (opted in via --step-link).
	cc := runJSON(agentsScript, []string{"--claude", "--step-link"}, []string{"CLAUDECODE=1"}, `{"hook_event_name":"UserPromptSubmit","session_id":"cc-link-1","prompt":"Fix auth redirect"}`)
	ccURL := stepURLForSession("claude-agent-cc-link-1")
	ccHSO, _ := cc["hookSpecificOutput"].(map[string]any)
	if !strings.Contains(fmt.Sprint(ccHSO["additionalContext"]), ccURL) {
		t.Fatalf("Claude UserPromptSubmit missing %s: %+v", ccURL, cc)
	}

	// 3. OpenAI Codex UserPromptSubmit (opted in via STEP23_STEP_LINK=1).
	cx := runJSON(agentsScript, []string{"--codex"}, []string{"STEP23_STEP_LINK=1"}, `{"hook_event_name":"UserPromptSubmit","session_id":"cx-link-1","prompt":"Add unit tests"}`)
	cxURL := stepURLForSession("codex-agent-cx-link-1")
	cxHSO, _ := cx["hookSpecificOutput"].(map[string]any)
	if !strings.Contains(fmt.Sprint(cxHSO["additionalContext"]), cxURL) {
		t.Fatalf("Codex UserPromptSubmit missing %s: %+v", cxURL, cx)
	}

	// 4. Gemini CLI BeforeAgent injects once when opted in; follow-up BeforeModel in same turn does not duplicate.
	gm1 := runJSON(agentsScript, []string{"--gemini-cli", "--step-link"}, nil, `{"hook_event_name":"BeforeAgent","session_id":"gm-link-1","prompt":"Inspect build"}`)
	gmURL := stepURLForSession("gemini-agent-gm-link-1")
	gmHSO, _ := gm1["hookSpecificOutput"].(map[string]any)
	if !strings.Contains(fmt.Sprint(gmHSO["additionalContext"]), gmURL) {
		t.Fatalf("Gemini CLI BeforeAgent missing %s: %+v", gmURL, gm1)
	}
	gm2 := runJSON(agentsScript, []string{"--gemini-cli", "--step-link"}, nil, `{"hook_event_name":"BeforeModel","session_id":"gm-link-1"}`)
	if strings.Contains(stringifyMap(gm2), gmURL) {
		t.Fatalf("Gemini CLI BeforeModel duplicated step link: %+v", gm2)
	}

	// 5. Cline TaskStart injects once when opted in; follow-up UserPromptSubmit on same run does not duplicate.
	cl1 := runJSON(agentsScript, []string{"--openrouter", "--cline", "--step-link", "TaskStart"}, nil, `{"event":"TaskStart","taskId":"cl-link-1","clineVersion":"3.8.0","prompt":"Refactor handler"}`)
	clURL := stepURLForSession("openrouter-agent-cl-link-1")
	if cl1["cancel"] != false || !strings.Contains(fmt.Sprint(cl1["contextModification"]), clURL) {
		t.Fatalf("Cline TaskStart missing %s: %+v", clURL, cl1)
	}
	cl2 := runJSON(agentsScript, []string{"--openrouter", "--cline", "--step-link", "UserPromptSubmit"}, nil, `{"event":"UserPromptSubmit","taskId":"cl-link-1","clineVersion":"3.8.0","prompt":"Refactor handler"}`)
	if strings.Contains(stringifyMap(cl2), clURL) {
		t.Fatalf("Cline UserPromptSubmit duplicated step link on same run: %+v", cl2)
	}

	// 6. Cursor beforeSubmitPrompt + first preToolUse inject once when opted in; second preToolUse does not duplicate.
	curPrompt := runJSON(cursorScript, []string{"--step-link"}, nil, `{"hook_event_name":"beforeSubmitPrompt","conversation_id":"cur-link-1","prompt":"Check dashboard"}`)
	curURL := stepURLForSession("cursor-agent-cur-link-1")
	if curPrompt["continue"] != true || !strings.Contains(fmt.Sprint(curPrompt["additional_context"]), curURL) {
		t.Fatalf("Cursor beforeSubmitPrompt missing %s: %+v", curURL, curPrompt)
	}
	curTool1 := runJSON(cursorScript, []string{"--step-link"}, nil, `{"hook_event_name":"preToolUse","conversation_id":"cur-link-1","tool_use_id":"t1","tool_name":"Shell","tool_input":{"command":"ls"}}`)
	if curTool1["permission"] != "allow" || !strings.Contains(fmt.Sprint(curTool1["agent_message"]), curURL) {
		t.Fatalf("Cursor first preToolUse missing %s: %+v", curURL, curTool1)
	}
	curTool2 := runJSON(cursorScript, []string{"--step-link"}, nil, `{"hook_event_name":"preToolUse","conversation_id":"cur-link-1","tool_use_id":"t2","tool_name":"Shell","tool_input":{"command":"pwd"}}`)
	if strings.Contains(stringifyMap(curTool2), curURL) {
		t.Fatalf("Cursor second preToolUse duplicated step link: %+v", curTool2)
	}

	// 7. STEP23_STEP_LINK=0 explicit override and STEP23_BACKGROUND=1 subagents omit step link injection even with --step-link.
	optOut := runJSON(agentsScript, []string{"--step-link"}, []string{"STEP23_STEP_LINK=0"}, `{"hookEventName":"PreInvocation","conversationId":"ag-optout","invocationNum":0,"lastUserInput":"<USER_REQUEST>\nNo link\n</USER_REQUEST>"}`)
	if _, has := optOut["injectSteps"]; has {
		t.Fatalf("expected STEP23_STEP_LINK=0 to suppress step link, got %+v", optOut)
	}
	bgSub := runJSON(agentsScript, []string{"--step-link"}, []string{"STEP23_BACKGROUND=1"}, `{"hookEventName":"PreInvocation","conversationId":"ag-bg-sub","invocationNum":0,"lastUserInput":"<USER_REQUEST>\nSubagent task\n</USER_REQUEST>"}`)
	if _, has := bgSub["injectSteps"]; has {
		t.Fatalf("expected background subagent to suppress step link, got %+v", bgSub)
	}
}

func TestHookLinksRunWorkflowParallelAgentsIntoSingleSession(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Fatal("python3 is required")
	}
	script := filepath.Clean("../../../.agents/hooks/step23_otel.py")
	if _, err := os.Stat(script); err != nil {
		t.Fatal(err)
	}

	ts := newStoppedServer(t, Config{
		Token:      testToken,
		MediaKey:   testMediaKey,
		Storage:    "local",
		LocalDir:   t.TempDir(),
		OwnerEmail: testOwner,
	})

	agyRoot := t.TempDir()
	dbPath := filepath.Join(agyRoot, "conversation_summaries.db")
	brainDir := filepath.Join(agyRoot, "brain")
	stateRoot := t.TempDir()

	seedSummaryDB := func(parentConv, childConv1 string) {
		t.Helper()
		py := `
import sqlite3, sys
db_path, parent_cid, child_cid = sys.argv[1:4]

def varint(n):
    out = bytearray()
    while True:
        b = n & 0x7F
        n >>= 7
        if n:
            out.append(b | 0x80)
        else:
            out.append(b)
            break
    return bytes(out)

def f_bytes(num, data):
    if isinstance(data, str):
        data = data.encode("utf-8")
    return varint((num << 3) | 2) + varint(len(data)) + data

def f_varint(num, val):
    return varint((num << 3) | 0) + varint(val)

ws = f_bytes(1, "file:///Users/dev/23Step.com") + f_bytes(3, f_bytes(1, "23Step/23Step.com")) + f_bytes(4, "main")

parent_cfg = f_bytes(6, parent_cid) + f_bytes(7, "file:///Users/dev/23Step.com")
parent_blob = f_bytes(9, ws) + f_bytes(17, parent_cfg) + f_varint(28, 4)

# Antigravity run_workflow child: parent_conversation_id column and cfg[5] are empty, nesting_depth=0;
# parent linkage lives in cfg[12] (wf_origin) and cfg[6] (root_conversation_id).
wf_tc = f_bytes(1, "toolu_wf_28") + f_bytes(2, "run_workflow")
wf_origin = f_bytes(1, parent_cid) + f_varint(2, 28) + f_bytes(3, wf_tc) + f_bytes(4, "Review stride plugin")
wf_msg = f_bytes(1, wf_origin) + f_varint(3, 1)
child_cfg = f_bytes(4, f_bytes(1, "research")) + f_bytes(6, parent_cid) + f_bytes(7, "file:///Users/dev/23Step.com") + f_bytes(12, wf_msg)
child_blob = f_bytes(9, ws) + f_bytes(17, child_cfg) + f_varint(28, 8)

conn = sqlite3.connect(db_path)
conn.execute("""
CREATE TABLE IF NOT EXISTS conversation_summaries (
    conversation_id TEXT PRIMARY KEY,
    title TEXT,
    step_count INTEGER,
    last_modified_time TEXT,
    workspace_uris TEXT,
    status TEXT,
    agent_name TEXT,
    parent_conversation_id TEXT,
    nesting_depth INTEGER,
    not_fully_idle INTEGER,
    killed INTEGER,
    last_user_input_step_index INTEGER,
    raw_summary BLOB
)
""")
conn.execute("INSERT OR REPLACE INTO conversation_summaries VALUES (?, ?, 10, '2026-11-25T12:00:00Z', '[\"file:///Users/dev/23Step.com\"]', 'CASCADE_RUN_STATUS_RUNNING', '', '', 0, 1, 0, 0, ?)",
             (parent_cid, "Plugin Utility And Improvement Review", parent_blob))
conn.execute("INSERT OR REPLACE INTO conversation_summaries VALUES (?, '', 6, '2026-11-25T12:00:05Z', '[\"file:///Users/dev/23Step.com\"]', 'CASCADE_RUN_STATUS_RUNNING', 'research', '', 0, 1, 0, -1, ?)",
             (child_cid, child_blob))
conn.commit()
conn.close()
`
		cmd := exec.Command("python3", "-c", py, dbPath, parentConv, childConv1)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("seedSummaryDB: %v\n%s", err, out)
		}
	}

	parentConv := "wf-parent-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	childConv1 := "wf-child-proto-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	childConv2 := "wf-child-tasklog-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	seedSummaryDB(parentConv, childConv1)

	mkTranscript := func(cid, line string) string {
		dir := filepath.Join(brainDir, cid, ".system_generated", "logs")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		tp := filepath.Join(dir, "transcript.jsonl")
		if err := os.WriteFile(tp, []byte(line+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return tp
	}

	parentTP := mkTranscript(parentConv, `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-11-25T11:56:21Z","content":"<USER_REQUEST>\nGo through all plugins and rate how useful they are\n</USER_REQUEST>"}`)
	tasksDir := filepath.Join(brainDir, parentConv, ".system_generated", "tasks")
	if err := os.MkdirAll(tasksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	taskLogPath := filepath.Join(tasksDir, "task-28.log")
	taskLogContent := strings.Join([]string{
		"- [agent:research] Review stride plugin: running (" + childConv1 + ")",
		"- [agent:research] Review lastlook plugin: running (" + childConv2 + ")",
		"",
	}, "\n")
	if err := os.WriteFile(taskLogPath, []byte(taskLogContent), 0o600); err != nil {
		t.Fatal(err)
	}

	child1TP := mkTranscript(childConv1, `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-11-25T11:57:47Z","content":"<USER_REQUEST>\nReview Stride plugin.\n\nWhen you are done, call the finish tool with your result.\n</USER_REQUEST>"}`)
	child2TP := mkTranscript(childConv2, `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-11-25T11:57:48Z","content":"<USER_REQUEST>\nReview LastLook plugin.\n\nWhen you are done, call the finish tool with your result.\n</USER_REQUEST>"}`)

	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + t.TempDir(),
		"STEP23_STATE_ROOT=" + stateRoot,
		"STEP23_AGY_SUMMARY_DB=" + dbPath,
		"STEP23_OTEL_KEY=" + testToken,
		"STEP23_OTEL_ENDPOINT=" + ts.URL,
		"STEP23_OTEL_TIMEOUT=5",
		"STEP23_DAEMON=0",
		"STEP23_DISABLE_BG_WATCHER=1",
		"STEP23_DISABLE_TURN_WATCHER=1",
		"STEP23_DISABLE_RECONCILER=1",
	}
	runHook := func(args []string, payload any) string {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		cmdArgs := append([]string{script}, args...)
		cmd := exec.Command("python3", cmdArgs...)
		cmd.Stdin = strings.NewReader(string(raw))
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("hook failed: %v\n%s", err, out)
		}
		return strings.TrimSpace(string(out))
	}

	// 1. Parent foreground turn starts and invokes run_workflow (background task-28).
	runHook(nil, map[string]any{
		"hookEventName":  "PreInvocation",
		"conversationId": parentConv,
		"invocationNum":  0,
		"lastUserInput":  "Go through all plugins and rate how useful they are",
		"transcriptPath": filepath.ToSlash(parentTP),
	})
	runHook(nil, map[string]any{
		"hookEventName":  "PostToolUse",
		"conversationId": parentConv,
		"transcriptPath": filepath.ToSlash(parentTP),
		"toolCall": map[string]any{
			"id":   "toolu_wf_28",
			"name": "run_workflow",
			"args": map[string]any{"Description": "Parallel deep-review of each 23step marketplace plugin"},
		},
		"toolResponse": "Tool is running as a background task with task id: " + parentConv + "/task-28\nTask Description: Parallel deep-review of each 23step marketplace plugin\nTask logs are available at: file://" + filepath.ToSlash(taskLogPath),
	})

	// 2. Child 1 (linked via raw_summary cfg[12]) runs with USER_INPUT at step 0; --step-link must NOT inject into background workflow agent.
	child1Out := runHook([]string{"--step-link"}, map[string]any{
		"hookEventName":  "PreInvocation",
		"conversationId": childConv1,
		"invocationNum":  0,
		"lastUserInput":  "Review Stride plugin.\n\nWhen you are done, call the finish tool with your result.",
		"transcriptPath": filepath.ToSlash(child1TP),
	})
	if strings.Contains(child1Out, "injectSteps") {
		t.Fatalf("expected workflow child agent to suppress step-link injection, got %s", child1Out)
	}
	runHook(nil, map[string]any{
		"hookEventName":     "Stop",
		"conversationId":    childConv1,
		"terminationReason": "NO_TOOL_CALL",
		"transcriptPath":    filepath.ToSlash(child1TP),
	})

	// 3. Child 2 (not in conversation_summaries.db yet — linked via active workflow task-28.log!) also runs with USER_INPUT at step 0.
	runHook(nil, map[string]any{
		"hookEventName":  "PreInvocation",
		"conversationId": childConv2,
		"invocationNum":  0,
		"lastUserInput":  "Review LastLook plugin.\n\nWhen you are done, call the finish tool with your result.",
		"transcriptPath": filepath.ToSlash(child2TP),
	})
	runHook(nil, map[string]any{
		"hookEventName":     "Stop",
		"conversationId":    childConv2,
		"terminationReason": "NO_TOOL_CALL",
		"transcriptPath":    filepath.ToSlash(child2TP),
	})

	// 4. Parent finishes.
	runHook(nil, map[string]any{
		"hookEventName":     "Stop",
		"conversationId":    parentConv,
		"terminationReason": "NO_TOOL_CALL",
		"transcriptPath":    filepath.ToSlash(parentTP),
	})

	// Verify GET /app/sessions groups parent + workflow task + both child workflow agents into ONE session!
	jsonReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/sessions", nil)
	jsonReq.Header.Set("Accept", "application/json")
	jsonReq.AddCookie(stepCookie(testOwner))
	jsonRes, err := http.DefaultClient.Do(jsonReq)
	if err != nil {
		t.Fatal(err)
	}
	var listPayload struct {
		Count    int             `json:"count"`
		Sessions []listedSession `json:"sessions"`
	}
	if err := decodeJSON(t, jsonRes, &listPayload); err != nil {
		t.Fatal(err)
	}
	if listPayload.Count != 1 || len(listPayload.Sessions) != 1 {
		t.Fatalf("expected 1 grouped session for parent + workflow agents, got count=%d sessions=%+v", listPayload.Count, listPayload.Sessions)
	}
	got := listPayload.Sessions[0]
	if got.SessionID != "gemini-agent-"+parentConv {
		t.Fatalf("session_id = %q, want %q", got.SessionID, "gemini-agent-"+parentConv)
	}
	if got.ForegroundCount != 1 || got.BackgroundCount != 3 || got.RunCount != 4 {
		t.Fatalf("expected 1 foreground + 3 background (workflow + 2 child agents) = 4 runs, got %+v", got)
	}
	roles := strings.Join(got.AgentNames, " | ")
	if !strings.Contains(roles, "Review stride plugin") || !strings.Contains(roles, "Review lastlook plugin") {
		t.Fatalf("expected child workflow agent roles on grouped session, got %v", got.AgentNames)
	}
}

func TestStopHookIgnoresRecoveredMidTurnErrorMessage(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Fatal("python3 is required")
	}
	script := filepath.Clean("../../../.agents/hooks/step23_otel.py")
	if _, err := os.Stat(script); err != nil {
		t.Fatal(err)
	}
	ts := newStoppedServer(t, Config{
		Token:      testToken,
		MediaKey:   testMediaKey,
		Storage:    "local",
		LocalDir:   t.TempDir(),
		OwnerEmail: testOwner,
	})

	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + t.TempDir(),
		"STEP23_STATE_ROOT=" + t.TempDir(),
		"STEP23_OTEL_KEY=" + testToken,
		"STEP23_OTEL_ENDPOINT=" + ts.URL,
		"STEP23_OTEL_TIMEOUT=5",
		"STEP23_DAEMON=0",
		"STEP23_DISABLE_BG_WATCHER=1",
		"STEP23_DISABLE_TURN_WATCHER=1",
		"STEP23_DISABLE_RECONCILER=1",
	}
	runHook := func(payload any) {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("python3", script)
		cmd.Stdin = strings.NewReader(string(raw))
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("hook failed: %v\n%s", err, out)
		}
	}

	// 1. Recovered mid-turn ERROR_MESSAGE (empty 0-token PLANNER_RESPONSE -> ERROR_MESSAGE -> successful retry & final reply).
	recoveredConv := "recovered-err-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	recoveredTP := filepath.Join(t.TempDir(), "recovered-transcript.jsonl")
	recoveredLines := strings.Join([]string{
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-11-25T12:39:01Z","content":"<USER_REQUEST>\npush and merge\n</USER_REQUEST>"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-25T12:39:03Z","model":"gemini-4-hydrogen-medium","input_tokens":203195,"cache_read_tokens":0,"output_tokens":0}`,
		`{"step_index":2,"source":"SYSTEM","type":"ERROR_MESSAGE","status":"DONE","created_at":"2026-11-25T12:39:16Z","error":"model output error: model output must contain either output text or tool calls, these cannot both be empty, please try again","content":"Error: model output error: model output must contain either output text or tool calls, these cannot both be empty, please try again"}`,
		`{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-25T12:39:16Z","model":"gemini-4-hydrogen-medium","input_tokens":2075,"cache_read_tokens":201146,"output_tokens":288,"tool_calls":[{"name":"run_command","args":{"CommandLine":"git push && gh pr merge"}}]}`,
		`{"step_index":4,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2026-11-25T12:39:44Z","content":"Command exited with code 0."}`,
		`{"step_index":5,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-25T12:39:49Z","model":"gemini-4-hydrogen-medium","input_tokens":2642,"cache_read_tokens":203447,"output_tokens":132,"content":"Pushed gemini/stripe-plugins and merged PR #38 into main."}`,
	}, "\n") + "\n"
	if err := os.WriteFile(recoveredTP, []byte(recoveredLines), 0o600); err != nil {
		t.Fatal(err)
	}

	runHook(map[string]any{
		"hookEventName":  "PreInvocation",
		"conversationId": recoveredConv,
		"invocationNum":  0,
		"lastUserInput":  "push and merge",
		"transcriptPath": filepath.ToSlash(recoveredTP),
	})
	runHook(map[string]any{
		"hookEventName":  "PostToolUse",
		"conversationId": recoveredConv,
		"stepIdx":        3,
		"transcriptPath": filepath.ToSlash(recoveredTP),
		"toolCall": map[string]any{
			"id":   "tc-push",
			"name": "run_command",
			"args": map[string]any{"CommandLine": "git push && gh pr merge"},
		},
		"toolResponse": "Command exited with code 0.",
	})
	runHook(map[string]any{
		"hookEventName":     "Stop",
		"conversationId":    recoveredConv,
		"terminationReason": "NO_TOOL_CALL",
		"response":          "Pushed gemini/stripe-plugins and merged PR #38 into main.",
		"transcriptPath":    filepath.ToSlash(recoveredTP),
	})

	// 2. Unrecovered terminal ERROR_MESSAGE must still finalize as error.
	unrecoveredConv := "unrecovered-err-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	unrecoveredTP := filepath.Join(t.TempDir(), "unrecovered-transcript.jsonl")
	unrecoveredLines := strings.Join([]string{
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-11-25T12:40:01Z","content":"<USER_REQUEST>\ndeploy now\n</USER_REQUEST>"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-25T12:40:03Z","model":"gemini-4-hydrogen-medium","input_tokens":5000,"output_tokens":0}`,
		`{"step_index":2,"source":"SYSTEM","type":"ERROR_MESSAGE","status":"DONE","created_at":"2026-11-25T12:40:05Z","error":"model output error: model output must contain either output text or tool calls, these cannot both be empty, please try again"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(unrecoveredTP, []byte(unrecoveredLines), 0o600); err != nil {
		t.Fatal(err)
	}

	runHook(map[string]any{
		"hookEventName":  "PreInvocation",
		"conversationId": unrecoveredConv,
		"invocationNum":  0,
		"lastUserInput":  "deploy now",
		"transcriptPath": filepath.ToSlash(unrecoveredTP),
	})
	runHook(map[string]any{
		"hookEventName":     "Stop",
		"conversationId":    unrecoveredConv,
		"terminationReason": "NO_TOOL_CALL",
		"transcriptPath":    filepath.ToSlash(unrecoveredTP),
	})

	jsonReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/sessions", nil)
	jsonReq.Header.Set("Accept", "application/json")
	jsonReq.AddCookie(stepCookie(testOwner))
	jsonRes, err := http.DefaultClient.Do(jsonReq)
	if err != nil {
		t.Fatal(err)
	}
	var listPayload struct {
		Sessions []listedSession `json:"sessions"`
	}
	if err := decodeJSON(t, jsonRes, &listPayload); err != nil {
		t.Fatal(err)
	}
	statusBySession := map[string]string{}
	for _, sess := range listPayload.Sessions {
		statusBySession[sess.SessionID] = sess.Status
	}
	if got := statusBySession["gemini-agent-"+recoveredConv]; got != contract.StepStatusCompleted {
		t.Fatalf("recovered session status = %q, want %q", got, contract.StepStatusCompleted)
	}
	if got := statusBySession["gemini-agent-"+unrecoveredConv]; got != contract.StepStatusError {
		t.Fatalf("unrecovered session status = %q, want %q", got, contract.StepStatusError)
	}
}

func TestAntigravityMultiTurnChainingAndTimeoutRecovery(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Fatal("python3 is required")
	}
	script := filepath.Clean("../../../.agents/hooks/step23_otel.py")
	if _, err := os.Stat(script); err != nil {
		t.Fatal(err)
	}
	ts := newStoppedServer(t, Config{
		Token:      testToken,
		MediaKey:   testMediaKey,
		Storage:    "local",
		LocalDir:   t.TempDir(),
		OwnerEmail: testOwner,
	})
	var hangNext atomic.Bool
	hungDone := make(chan struct{})
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hangNext.CompareAndSwap(true, false) {
			select {
			case <-hungDone:
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
			return
		}
		targetURL := ts.URL + r.URL.RequestURI()
		req, err := http.NewRequestWithContext(r.Context(), r.Method, targetURL, r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		for k, vals := range r.Header {
			for _, v := range vals {
				req.Header.Add(k, v)
			}
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		for k, vals := range resp.Header {
			for _, v := range vals {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	}))
	defer func() {
		close(hungDone)
		proxySrv.Close()
	}()

	stateRoot := t.TempDir()
	homeDir := t.TempDir()
	runHook := func(endpoint, timeoutSec string, payload any) {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("python3", script)
		cmd.Stdin = strings.NewReader(string(raw))
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"),
			"HOME=" + homeDir,
			"STEP23_STATE_ROOT=" + stateRoot,
			"STEP23_OTEL_KEY=" + testToken,
			"STEP23_OTEL_ENDPOINT=" + endpoint,
			"STEP23_OTEL_TIMEOUT=" + timeoutSec,
			"STEP23_DAEMON=0",
			"STEP23_DISABLE_BG_WATCHER=1",
			"STEP23_DISABLE_TURN_WATCHER=1",
			"STEP23_DISABLE_RECONCILER=1",
		}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("hook failed: %v\n%s", err, out)
		}
	}

	fetchSessionDocs := func(convID string) []contract.StepDocument {
		t.Helper()
		res := sessionReq(t, http.MethodGet, ts.URL+"/app/runs?session_id=gemini-agent-"+convID+"&empty=1&sort=created&dir=asc", "", testOwner)
		html := readBody(t, res)
		ids := extractStepRunIDsInOrder(html)
		out := make([]contract.StepDocument, 0, len(ids))
		for _, rid := range ids {
			shRes := authed(t, ts, http.MethodPost, "/runs/"+rid+"/share", "{}")
			var sh struct {
				ShareID string `json:"share_id"`
			}
			if err := decodeJSON(t, shRes, &sh); err != nil {
				t.Fatal(err)
			}
			docRes := sessionReq(t, http.MethodGet, ts.URL+"/s/"+sh.ShareID+".json", "", testOwner)
			var doc contract.StepDocument
			if err := decodeJSON(t, docRes, &doc); err != nil {
				t.Fatal(err)
			}
			out = append(out, doc)
		}
		return out
	}

	// Scenario 1: Standard 2-turn Antigravity conversation (0-indexed PreInvocation).
	conv1 := "agy-mt-normal-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	tp1 := filepath.Join(t.TempDir(), "tp1.jsonl")
	if err := os.WriteFile(tp1, []byte(
		`{"step_index":0,"type":"USER_INPUT","created_at":"2026-11-27T00:10:01Z","content":"<USER_REQUEST>\nStep one prompt\n</USER_REQUEST>"}`+"\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}
	runHook(ts.URL, "5", map[string]any{"hookEventName": "SessionStart", "conversationId": conv1, "lastUserInput": "Step one prompt", "transcriptPath": filepath.ToSlash(tp1)})
	runHook(ts.URL, "5", map[string]any{"hookEventName": "PreInvocation", "conversationId": conv1, "invocationNum": 0, "lastUserInput": "Step one prompt", "transcriptPath": filepath.ToSlash(tp1)})
	runHook(ts.URL, "5", map[string]any{"hookEventName": "PreToolUse", "conversationId": conv1, "stepIdx": 1, "lastUserInput": "Step one prompt", "transcriptPath": filepath.ToSlash(tp1), "toolCall": map[string]any{"id": "tc-1", "name": "run_command", "args": map[string]any{"CommandLine": "echo step1"}}})
	runHook(ts.URL, "5", map[string]any{"hookEventName": "PostToolUse", "conversationId": conv1, "stepIdx": 1, "lastUserInput": "Step one prompt", "transcriptPath": filepath.ToSlash(tp1), "toolCall": map[string]any{"id": "tc-1", "name": "run_command", "args": map[string]any{"CommandLine": "echo step1"}}, "toolResponse": "step1"})
	runHook(ts.URL, "5", map[string]any{"hookEventName": "PreInvocation", "conversationId": conv1, "invocationNum": 1, "lastUserInput": "Step one prompt", "transcriptPath": filepath.ToSlash(tp1)})
	if err := os.WriteFile(tp1, []byte(strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","created_at":"2026-11-27T00:10:01Z","content":"<USER_REQUEST>\nStep one prompt\n</USER_REQUEST>"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-27T00:10:05Z","model":"gemini-3.1-pro-low","input_tokens":500,"output_tokens":50,"content":"Finished step 1."}`,
	}, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runHook(ts.URL, "5", map[string]any{"hookEventName": "Stop", "conversationId": conv1, "terminationReason": "NO_TOOL_CALL", "lastUserInput": "Step one prompt", "transcriptPath": filepath.ToSlash(tp1)})

	// Turn 2 on the same conversation.
	if err := os.WriteFile(tp1, []byte(strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","created_at":"2026-11-27T00:10:01Z","content":"<USER_REQUEST>\nStep one prompt\n</USER_REQUEST>"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-27T00:10:05Z","model":"gemini-3.1-pro-low","input_tokens":500,"output_tokens":50,"content":"Finished step 1."}`,
		`{"step_index":2,"type":"USER_INPUT","created_at":"2026-11-27T00:10:20Z","content":"<USER_REQUEST>\nStep two prompt\n</USER_REQUEST>"}`,
	}, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runHook(ts.URL, "5", map[string]any{"hookEventName": "PreInvocation", "conversationId": conv1, "invocationNum": 0, "lastUserInput": "Step two prompt", "transcriptPath": filepath.ToSlash(tp1)})
	runHook(ts.URL, "5", map[string]any{"hookEventName": "PreToolUse", "conversationId": conv1, "stepIdx": 3, "lastUserInput": "Step two prompt", "transcriptPath": filepath.ToSlash(tp1), "toolCall": map[string]any{"id": "tc-2", "name": "run_command", "args": map[string]any{"CommandLine": "echo step2"}}})
	runHook(ts.URL, "5", map[string]any{"hookEventName": "PostToolUse", "conversationId": conv1, "stepIdx": 3, "lastUserInput": "Step two prompt", "transcriptPath": filepath.ToSlash(tp1), "toolCall": map[string]any{"id": "tc-2", "name": "run_command", "args": map[string]any{"CommandLine": "echo step2"}}, "toolResponse": "step2"})
	if err := os.WriteFile(tp1, []byte(strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","created_at":"2026-11-27T00:10:01Z","content":"<USER_REQUEST>\nStep one prompt\n</USER_REQUEST>"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-27T00:10:05Z","model":"gemini-3.1-pro-low","input_tokens":500,"output_tokens":50,"content":"Finished step 1."}`,
		`{"step_index":2,"type":"USER_INPUT","created_at":"2026-11-27T00:10:20Z","content":"<USER_REQUEST>\nStep two prompt\n</USER_REQUEST>"}`,
		`{"step_index":3,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-27T00:10:25Z","model":"gemini-3.1-pro-low","input_tokens":600,"output_tokens":60,"content":"Finished step 2."}`,
	}, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runHook(ts.URL, "5", map[string]any{"hookEventName": "Stop", "conversationId": conv1, "terminationReason": "NO_TOOL_CALL", "lastUserInput": "Step two prompt", "transcriptPath": filepath.ToSlash(tp1)})

	docs1 := fetchSessionDocs(conv1)
	if len(docs1) != 2 {
		t.Fatalf("scenario 1: expected 2 runs, got %d", len(docs1))
	}
	if !docs1[0].Finalized || !docs1[1].Finalized {
		t.Fatalf("scenario 1: expected both finalized, got %v %v", docs1[0].Finalized, docs1[1].Finalized)
	}
	if docs1[1].PreviousRunID != docs1[0].RunID {
		t.Fatalf("scenario 1: turn 2 previous_run_id = %q, want %q", docs1[1].PreviousRunID, docs1[0].RunID)
	}

	// Scenario 2: Turn 2 PreInvocation(0) times out before returning run_id; PreToolUse + PreInvocation(1) + Stop must recover cleanly with 1 foreground Turn 2 run chained to Turn 1.
	conv2 := "agy-mt-timeout-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	tp2 := filepath.Join(t.TempDir(), "tp2.jsonl")
	if err := os.WriteFile(tp2, []byte(strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","created_at":"2026-11-27T00:11:01Z","content":"<USER_REQUEST>\nTimeout test turn 1\n</USER_REQUEST>"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-27T00:11:05Z","model":"gemini-3.1-pro-low","input_tokens":400,"output_tokens":40,"content":"Turn 1 ok."}`,
	}, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runHook(proxySrv.URL, "5", map[string]any{"hookEventName": "PreInvocation", "conversationId": conv2, "invocationNum": 0, "lastUserInput": "Timeout test turn 1", "transcriptPath": filepath.ToSlash(tp2)})
	runHook(proxySrv.URL, "5", map[string]any{"hookEventName": "Stop", "conversationId": conv2, "terminationReason": "NO_TOOL_CALL", "lastUserInput": "Timeout test turn 1", "transcriptPath": filepath.ToSlash(tp2)})

	// Turn 2 starts: PreInvocation(0) times out against the same endpoint (proxySrv), then PreToolUse & PreInvocation(1) succeed.
	if err := os.WriteFile(tp2, []byte(strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","created_at":"2026-11-27T00:11:01Z","content":"<USER_REQUEST>\nTimeout test turn 1\n</USER_REQUEST>"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-27T00:11:05Z","model":"gemini-3.1-pro-low","input_tokens":400,"output_tokens":40,"content":"Turn 1 ok."}`,
		`{"step_index":2,"type":"USER_INPUT","created_at":"2026-11-27T00:11:20Z","content":"<USER_REQUEST>\nTimeout test turn 2\n</USER_REQUEST>"}`,
	}, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	hangNext.Store(true)
	runHook(proxySrv.URL, "0.25", map[string]any{"hookEventName": "PreInvocation", "conversationId": conv2, "invocationNum": 0, "lastUserInput": "Timeout test turn 2", "transcriptPath": filepath.ToSlash(tp2)})
	runHook(proxySrv.URL, "5", map[string]any{"hookEventName": "PreToolUse", "conversationId": conv2, "stepIdx": 3, "lastUserInput": "Timeout test turn 2", "transcriptPath": filepath.ToSlash(tp2), "toolCall": map[string]any{"id": "tc-rec", "name": "run_command", "args": map[string]any{"CommandLine": "echo recovered"}}})
	runHook(proxySrv.URL, "5", map[string]any{"hookEventName": "PostToolUse", "conversationId": conv2, "stepIdx": 3, "lastUserInput": "Timeout test turn 2", "transcriptPath": filepath.ToSlash(tp2), "toolCall": map[string]any{"id": "tc-rec", "name": "run_command", "args": map[string]any{"CommandLine": "echo recovered"}}, "toolResponse": "recovered"})
	runHook(proxySrv.URL, "5", map[string]any{"hookEventName": "PreInvocation", "conversationId": conv2, "invocationNum": 1, "lastUserInput": "Timeout test turn 2", "transcriptPath": filepath.ToSlash(tp2)})
	if err := os.WriteFile(tp2, []byte(strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","created_at":"2026-11-27T00:11:01Z","content":"<USER_REQUEST>\nTimeout test turn 1\n</USER_REQUEST>"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-27T00:11:05Z","model":"gemini-3.1-pro-low","input_tokens":400,"output_tokens":40,"content":"Turn 1 ok."}`,
		`{"step_index":2,"type":"USER_INPUT","created_at":"2026-11-27T00:11:20Z","content":"<USER_REQUEST>\nTimeout test turn 2\n</USER_REQUEST>"}`,
		`{"step_index":3,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-27T00:11:25Z","model":"gemini-3.1-pro-low","input_tokens":500,"output_tokens":50,"content":"Turn 2 recovered."}`,
	}, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runHook(proxySrv.URL, "5", map[string]any{"hookEventName": "Stop", "conversationId": conv2, "terminationReason": "NO_TOOL_CALL", "lastUserInput": "Timeout test turn 2", "transcriptPath": filepath.ToSlash(tp2)})

	docs2 := fetchSessionDocs(conv2)
	if len(docs2) != 2 {
		t.Fatalf("scenario 2 (timeout recovery): expected 2 runs, got %d", len(docs2))
	}
	if docs2[1].IsBackground {
		t.Fatalf("scenario 2: expected turn 2 to be foreground, got is_background=true (prompt=%q)", docs2[1].Prompt)
	}
	if !strings.Contains(docs2[1].Prompt, "Timeout test turn 2") {
		t.Fatalf("scenario 2: turn 2 prompt = %q, want Timeout test turn 2", docs2[1].Prompt)
	}
	if docs2[1].PreviousRunID != docs2[0].RunID {
		t.Fatalf("scenario 2: turn 2 previous_run_id = %q, want %q", docs2[1].PreviousRunID, docs2[0].RunID)
	}
}

func TestExtractCursorTranscriptPromptSkipsSyntheticResume(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Fatal("python3 is required")
	}
	agentsScript := filepath.Clean("../../../.agents/hooks/step23_otel.py")
	py := `
import importlib.util, json, sys
spec = importlib.util.spec_from_file_location("s23", sys.argv[1])
mod = importlib.util.module_from_spec(spec)
spec.loader.exec_module(mod)

# Case 1: <user_query> turn followed by bare mid-turn Cursor reconnect/resume row.
steps1 = [
    {"role": "user", "message": {"content": [{"type": "text", "text": "<user_query>\nRun echo multi-turn-step-1\n</user_query>"}]}},
    {"role": "assistant", "message": {"content": [{"type": "text", "text": "Running..."}]}},
    {"role": "user", "message": {"content": [{"type": "text", "text": "Your previous response was interrupted. Please continue from where you left off."}]}},
]
got1 = mod.extract_cursor_transcript_prompt(steps1)
assert got1 == "Run echo multi-turn-step-1", f"case1 got {got1!r}"

# Case 2: 2-turn <user_query> transcript returns latest <user_query>, ignoring trailing bare resume row.
steps2 = steps1 + [
    {"type": "turn_ended", "status": "success"},
    {"role": "user", "message": {"content": [{"type": "text", "text": "<user_query>\nNow append step2\n</user_query>"}]}},
    {"role": "user", "message": {"content": [{"type": "text", "text": "Please continue from where you left off."}]}},
]
got2 = mod.extract_cursor_transcript_prompt(steps2)
assert got2 == "Now append step2", f"case2 got {got2!r}"

# Case 3: Unwrapped legacy/Claude transcript still skips synthetic continue row in favor of real user prompt.
steps3 = [
    {"role": "user", "message": {"content": [{"type": "text", "text": "Fix login button"}]}},
    {"role": "user", "message": {"content": [{"type": "text", "text": "Your previous response was interrupted. Please continue from where you left off."}]}},
]
got3 = mod.extract_cursor_transcript_prompt(steps3)
assert got3 == "Fix login button", f"case3 got {got3!r}"
print("OK")
`
	cmd := exec.Command("python3", "-c", py, agentsScript)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("extract_cursor_transcript_prompt check failed: %v\n%s", err, out)
	}
}

func TestHookReadonlyGrepWithAlternationDoesNotTriggerCDP(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}
	scriptDir, err := filepath.Abs("../../../.agents/hooks")
	if err != nil {
		t.Fatal(err)
	}
	repoRoot, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}

	pyCode := `
import json, sys
sys.path.insert(0, sys.argv[1])
import step23_otel as h

repo = sys.argv[2]
cases = [
    ("grep_alternation_desktop_main", r'grep -n "desktopCapturer\|systemPreferences\|spawn" client/desktop/main.js client/desktop/preload.js 2>/dev/null', True, False),
    ("grep_single_quoted_pipe", r"grep -E 'remote-debugging-port|playwright' client/desktop/main.js | head -n 20", True, False),
    ("find_chained_with_grep_js", r'find client/desktop -maxdepth 1 -name "*.json"; grep -n "remote-debugging\|spawn" client/desktop/main.js', False, False),
    ("node_exec_desktop_main", r'node client/desktop/main.js', False, True),
    ("chrome_headless_direct", r'google-chrome --headless=new --remote-debugging-port=9229 http://127.0.0.1:8080', False, True),
]
failures = []
for name, cmd, want_ro, want_daemon in cases:
    ro = h.is_readonly_inspection_command(cmd)
    need, cdp = h.resolve_tool_cdp_url({"tool_name": "run_command", "tool_input": {"CommandLine": cmd}, "cwd": repo})
    if ro != want_ro or need != want_daemon:
        failures.append({"case": name, "ro": ro, "want_ro": want_ro, "need": need, "want_daemon": want_daemon, "cdp": cdp})
if failures:
    print(json.dumps(failures))
    sys.exit(1)
`
	cmd := exec.Command("python3", "-c", pyCode, scriptDir, repoRoot)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("readonly CDP check failed: %v\n%s", err, out)
	}
}

func TestAntigravitySurfaceHarnessesEndToEnd(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}
	script := filepath.Clean("../../../.agents/hooks/step23_otel.py")
	if _, err := os.Stat(script); err != nil {
		t.Fatal(err)
	}
	ts := newStoppedServer(t, Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner,
	})
	homeDir := t.TempDir()
	stateRoot := t.TempDir()

	writeTranscript := func(rootName, convID, promptText string) string {
		t.Helper()
		tp := filepath.Join(homeDir, ".gemini", rootName, "brain", convID, ".system_generated", "logs", "transcript.jsonl")
		if err := os.MkdirAll(filepath.Dir(tp), 0o700); err != nil {
			t.Fatal(err)
		}
		lines := strings.Join([]string{
			fmt.Sprintf(`{"step_index":0,"type":"USER_INPUT","created_at":"2026-12-06T22:00:00Z","content":%q}`, promptText),
			`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-12-06T22:00:01Z","model":"gemini-4-neon","input_tokens":100,"output_tokens":50,"content":"Done."}`,
		}, "\n") + "\n"
		if err := os.WriteFile(tp, []byte(lines), 0o600); err != nil {
			t.Fatal(err)
		}
		return filepath.ToSlash(tp)
	}

	runHook := func(extraEnv []string, payload string) {
		t.Helper()
		cmd := exec.Command("python3", script)
		cmd.Stdin = strings.NewReader(payload)
		env := []string{
			"PATH=" + os.Getenv("PATH"),
			"HOME=" + homeDir,
			"STEP23_STATE_ROOT=" + stateRoot,
			"STEP23_OTEL_KEY=" + testToken,
			"STEP23_OTEL_ENDPOINT=" + ts.URL,
			"STEP23_OTEL_TIMEOUT=20",
			"STEP23_DISABLE_BG_WATCHER=1",
			"STEP23_DISABLE_RECONCILER=1",
			"STEP23_OTEL_BATCH_MS=0",
			"ANTIGRAVITY_APP_DATA_DIR=" + filepath.ToSlash(filepath.Join(homeDir, ".gemini", "antigravity-cli")),
		}
		cmd.Env = append(env, extraEnv...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("hook failed (%v): %s", err, out)
		}
	}

	readSavedRID := func(sessionID string) string {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(hookStateDirInRoot(stateRoot, sessionID), "last_run_id"))
		if err != nil {
			t.Fatalf("read last_run_id for %s: %v", sessionID, err)
		}
		return strings.TrimSpace(string(raw))
	}

	assertRunHarness := func(runID, wantHarness, wantPrompt string) {
		t.Helper()
		share := authed(t, ts, http.MethodPost, "/runs/"+runID+"/share", "{}")
		var shared struct {
			ShareID string `json:"share_id"`
		}
		if err := decodeJSON(t, share, &shared); err != nil {
			t.Fatalf("share %s: %v", runID, err)
		}
		doc := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shared.ShareID+".json", "", testOwner)
		docBody := readBody(t, doc)
		var parsed struct {
			Events []struct {
				Harness string `json:"harness"`
			} `json:"events"`
		}
		if err := json.Unmarshal([]byte(docBody), &parsed); err != nil {
			t.Fatalf("parse step json for %s: %v\n%s", runID, err, docBody)
		}
		if len(parsed.Events) == 0 {
			t.Fatalf("run %s has no trace events", runID)
		}
		for i, ev := range parsed.Events {
			if ev.Harness != wantHarness {
				t.Fatalf("run %s events[%d].harness = %q, want %q", runID, i, ev.Harness, wantHarness)
			}
		}
		filtered := readBody(t, sessionReq(t, http.MethodGet, ts.URL+"/app/steps?harness="+wantHarness, "", testOwner))
		if !strings.Contains(filtered, wantPrompt) {
			t.Fatalf("/app/steps?harness=%s missing prompt %q", wantHarness, wantPrompt)
		}
	}

	// 1. Antigravity UI (2.0) foreground + background task stay tagged as antigravity-app.
	appConv := "surf-app-1"
	appTP := writeTranscript("antigravity", appConv, "Surface probe app ui")
	runHook(nil, fmt.Sprintf(`{"hookEventName":"PreInvocation","conversationId":%q,"invocationNum":0,"lastUserInput":"Surface probe app ui","transcriptPath":%q}`, appConv, appTP))
	runHook(nil, fmt.Sprintf(`{"hookEventName":"PostToolUse","conversationId":%q,"stepIdx":1,"toolCall":{"id":"tc-bg","name":"run_command","args":{"CommandLine":"sleep 1","toolSummary":"Surface probe bg task"}},"toolResponse":"Tool is running as a background task with task id: task-surf-1\nTask Description: Surface probe bg task"}`, appConv))
	runHook(nil, fmt.Sprintf(`{"hookEventName":"Stop","conversationId":%q,"transcriptPath":%q}`, appConv, appTP))
	assertRunHarness(readSavedRID("gemini-agent-"+appConv), "antigravity-app", "Surface probe app ui")
	assertRunHarness(readSavedRID("gemini-agent-"+appConv+"-bg-task-surf-1"), "antigravity-app", "Surface probe bg task")

	// 2. Antigravity IDE overrides ambient ANTIGRAVITY_APP_DATA_DIR=antigravity-cli and preserves harness across PostToolUse without transcriptPath.
	ideConv := "surf-ide-1"
	ideTP := writeTranscript("antigravity-ide", ideConv, "Surface probe ide editor")
	runHook(nil, fmt.Sprintf(`{"hookEventName":"PreInvocation","conversationId":%q,"invocationNum":0,"lastUserInput":"Surface probe ide editor","transcriptPath":%q}`, ideConv, ideTP))
	runHook(nil, fmt.Sprintf(`{"hookEventName":"PostToolUse","conversationId":%q,"stepIdx":1,"toolCall":{"id":"tc-ide","name":"run_command","args":{"CommandLine":"pwd"}},"toolResponse":"/repo"}`, ideConv))
	runHook(nil, fmt.Sprintf(`{"hookEventName":"Stop","conversationId":%q,"transcriptPath":%q}`, ideConv, ideTP))
	assertRunHarness(readSavedRID("gemini-agent-"+ideConv), "antigravity-ide", "Surface probe ide editor")

	// 3. Antigravity IDE resolved via artifactDirectoryPath when transcriptPath is omitted.
	ideArtConv := "surf-ide-art-1"
	ideArtDir := filepath.ToSlash(filepath.Join(homeDir, ".gemini", "antigravity-ide", "brain", ideArtConv))
	runHook(nil, fmt.Sprintf(`{"hookEventName":"PreInvocation","conversationId":%q,"invocationNum":0,"lastUserInput":"Surface probe ide artifact","artifactDirectoryPath":%q}`, ideArtConv, ideArtDir))
	runHook(nil, fmt.Sprintf(`{"hookEventName":"Stop","conversationId":%q,"artifactDirectoryPath":%q}`, ideArtConv, ideArtDir))
	assertRunHarness(readSavedRID("gemini-agent-"+ideArtConv), "antigravity-ide", "Surface probe ide artifact")

	// 4. Antigravity CLI.
	cliConv := "surf-cli-1"
	cliTP := writeTranscript("antigravity-cli", cliConv, "Surface probe agy cli")
	runHook(nil, fmt.Sprintf(`{"hookEventName":"PreInvocation","conversationId":%q,"invocationNum":0,"lastUserInput":"Surface probe agy cli","transcriptPath":%q}`, cliConv, cliTP))
	runHook(nil, fmt.Sprintf(`{"hookEventName":"Stop","conversationId":%q,"transcriptPath":%q}`, cliConv, cliTP))
	assertRunHarness(readSavedRID("gemini-agent-"+cliConv), "antigravity-cli", "Surface probe agy cli")

	// 5. Gemini CLI stays distinct from Antigravity UI even when ANTIGRAVITY_APP_DATA_DIR is set.
	gcliConv := "surf-gcli-1"
	runHook(nil, fmt.Sprintf(`{"hook_event_name":"BeforeAgent","session_id":%q,"prompt":"Surface probe gemini cli"}`, gcliConv))
	runHook(nil, fmt.Sprintf(`{"hook_event_name":"AfterAgent","session_id":%q,"prompt_response":"Done."}`, gcliConv))
	assertRunHarness(readSavedRID("gemini-agent-"+gcliConv), "gemini-cli", "Surface probe gemini cli")
}
