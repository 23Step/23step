package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestRunFeedbackEndpointAndTextPinValidation(t *testing.T) {
	dir := t.TempDir()
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: dir,
		OwnerEmail: testOwner,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	owner := mustPrincipal(t, srv)
	writeOnlyKey, _, err := srv.accounts.CreateKey(context.Background(), owner, "daemon-write", []string{tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	readOnlyKey, _, err := srv.accounts.CreateKey(context.Background(), owner, "reader", []string{tenant.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}

	createReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/runs", strings.NewReader(`{"screen_w":1200,"screen_h":800,"scale":2,"prompt":"Audit login handler and dashboard UI","session_id":"sess-fb-1"}`))
	createReq.Header.Set("Authorization", "Bearer "+writeOnlyKey)
	createReq.Header.Set("Content-Type", "application/json")
	createRes, err := http.DefaultClient.Do(createReq)
	if err != nil {
		t.Fatal(err)
	}
	var run contract.CreateRunResponse
	if err := decode(t, createRes, &run); err != nil {
		t.Fatal(err)
	}

	// Upload an image frame, a shell command, and an OTLP telemetry event.
	upReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/runs/"+run.RunID+"/frames", strings.NewReader(`{"seq":1,"trigger":"click","ts":"2026-11-20T18:00:02Z","x":300,"y":200,"button":1,"app":"Chrome","window_title":"Login Page","url":"http://127.0.0.1:3000/login"}`))
	upReq.Header.Set("Authorization", "Bearer "+writeOnlyKey)
	upReq.Header.Set("Content-Type", "application/json")
	upRes, err := http.DefaultClient.Do(upReq)
	if err != nil {
		t.Fatal(err)
	}
	var up struct {
		UploadURL string `json:"upload_url"`
	}
	if err := decode(t, upRes, &up); err != nil {
		t.Fatal(err)
	}
	putPNG(t, up.UploadURL, tinyPNG(t))

	cmdReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/runs/"+run.RunID+"/commands", strings.NewReader(`{"seq":1,"started_at":"2026-11-20T18:00:05Z","command":"go test ./internal/auth -count=1","cwd":"/repo","shell":"zsh","exit_code":1,"duration_ms":420}`))
	cmdReq.Header.Set("Authorization", "Bearer "+writeOnlyKey)
	cmdReq.Header.Set("Content-Type", "application/json")
	cmdRes, err := http.DefaultClient.Do(cmdReq)
	if err != nil {
		t.Fatal(err)
	}
	cmdRes.Body.Close()
	if cmdRes.StatusCode != http.StatusCreated {
		t.Fatalf("post command: %d", cmdRes.StatusCode)
	}

	otlpBody := `{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"claude-code"}}]},"scopeSpans":[{"spans":[{"traceId":"0102030405060708090a0b0c0d0e0f10","spanId":"0102030405060708","name":"gen_ai.tool.call","startTimeUnixNano":"1795197608000000000","endTimeUnixNano":"1795197608500000000","attributes":[{"key":"step23.run_id","value":{"stringValue":"` + run.RunID + `"}},{"key":"step23.session_id","value":{"stringValue":"sess-fb-1"}},{"key":"gen_ai.operation.name","value":{"stringValue":"execute_tool"}},{"key":"gen_ai.tool.name","value":{"stringValue":"edit_file"}},{"key":"gen_ai.tool.call.arguments","value":{"stringValue":"{\"path\":\"auth/login.go\",\"timeout\":30}"}},{"key":"gen_ai.request.model","value":{"stringValue":"claude-sonnet-4-5"}}]}]}]}]}`
	otlpReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/traces", strings.NewReader(otlpBody))
	otlpReq.Header.Set("Authorization", "Bearer "+writeOnlyKey)
	otlpReq.Header.Set("Content-Type", "application/json")
	otlpRes, err := http.DefaultClient.Do(otlpReq)
	if err != nil {
		t.Fatal(err)
	}
	otlpRes.Body.Close()
	if otlpRes.StatusCode != http.StatusOK {
		t.Fatalf("post otlp: %d", otlpRes.StatusCode)
	}

	shareReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/runs/"+run.RunID+"/share", strings.NewReader(`{}`))
	shareReq.Header.Set("Authorization", "Bearer "+writeOnlyKey)
	shareReq.Header.Set("Content-Type", "application/json")
	shareRes, err := http.DefaultClient.Do(shareReq)
	if err != nil {
		t.Fatal(err)
	}
	var share contract.ShareResponse
	if err := decode(t, shareRes, &share); err != nil {
		t.Fatal(err)
	}

	docRes := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID+".json", "", testOwner)
	var doc contract.StepDocument
	if err := decode(t, docRes, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Events) != 1 {
		t.Fatalf("expected 1 telemetry event, got %d", len(doc.Events))
	}
	evID := doc.Events[0].ID

	putStepJSON := func(path, ifMatch, body string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(http.MethodPut, ts.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("If-Match", ifMatch)
		req.AddCookie(stepCookie(testOwner))
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}

	// Text frame endpoints MUST reject pins without selected_text.
	for _, tc := range []struct {
		name string
		path string
		seq  int
	}{
		{"command", "/s/" + share.ShareID + "/commands/1/annotations", 1},
		{"event", "/s/" + share.ShareID + "/events/" + evID + "/annotations", 0},
		{"prompt", "/s/" + share.ShareID + "/prompt/annotations", 0},
	} {
		bad := putStepJSON(tc.path, "0", `{"seq":`+strconv.Itoa(tc.seq)+`,"strokes":[],"notes":[{"text":"no selection","x":0.5,"y":0.5}]}`)
		bad.Body.Close()
		if bad.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s pin without selected_text: got %d, want 400", tc.name, bad.StatusCode)
		}
	}

	// Text frame endpoints accept pins anchored to selected_text.
	okCmd := putStepJSON("/s/"+share.ShareID+"/commands/1/annotations", "0",
		`{"seq":1,"strokes":[],"notes":[{"text":"Add -race flag here","selected_text":"go test ./internal/auth","selection_start":0,"selection_end":23,"field":"command","x":0.3,"y":0.4}]}`)
	okCmd.Body.Close()
	if okCmd.StatusCode != http.StatusOK {
		t.Fatalf("command text pin: %d", okCmd.StatusCode)
	}

	okEv := putStepJSON("/s/"+share.ShareID+"/events/"+evID+"/annotations", "0",
		`{"seq":0,"strokes":[],"notes":[{"text":"Lower timeout to 5s","selected_text":"\"timeout\":30","selection_start":24,"selection_end":36,"field":"args","x":0.5,"y":0.5}]}`)
	okEv.Body.Close()
	if okEv.StatusCode != http.StatusOK {
		t.Fatalf("event text pin: %d", okEv.StatusCode)
	}

	okPrompt := putStepJSON("/s/"+share.ShareID+"/prompt/annotations", "0",
		`{"seq":0,"strokes":[],"notes":[{"text":"Focus on token expiry too","selected_text":"login handler","selection_start":6,"selection_end":19,"field":"prompt","x":0.2,"y":0.2}]}`)
	okPrompt.Body.Close()
	if okPrompt.StatusCode != http.StatusOK {
		t.Fatalf("prompt text pin: %d", okPrompt.StatusCode)
	}

	// Image frame endpoint keeps coordinate pins (x, y) as-is without selected_text.
	okImg := putStepJSON("/s/"+share.ShareID+"/frames/1/annotations", "0",
		`{"seq":1,"strokes":[],"notes":[{"text":"Align submit button with email input","x":0.75,"y":0.25}]}`)
	okImg.Body.Close()
	if okImg.StatusCode != http.StatusOK {
		t.Fatalf("image coordinate pin: %d", okImg.StatusCode)
	}

	// Both write-only daemon keys and read-only keys can fetch /runs/{id}/feedback.
	for _, key := range []string{writeOnlyKey, readOnlyKey} {
		fbReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/runs/"+run.RunID+"/feedback?include_session=1", nil)
		fbReq.Header.Set("Authorization", "Bearer "+key)
		fbRes, err := http.DefaultClient.Do(fbReq)
		if err != nil {
			t.Fatal(err)
		}
		var fb contract.FeedbackResponse
		if err := decode(t, fbRes, &fb); err != nil {
			t.Fatal(err)
		}
		if len(fb.Items) != 4 {
			t.Fatalf("expected 4 feedback items, got %d: %+v", len(fb.Items), fb.Items)
		}

		byKind := map[string]contract.FeedbackItem{}
		for _, it := range fb.Items {
			byKind[it.Kind+":"+it.FrameKind] = it
		}

		imgIt, ok := byKind["image_pin:frame"]
		if !ok {
			t.Fatalf("missing image_pin:frame in %+v", fb.Items)
		}
		if imgIt.Comment != "Align submit button with email input" || imgIt.Seq != 1 || imgIt.TimelineSeq != 1 || imgIt.X == nil || *imgIt.X != 0.75 || imgIt.Y == nil || *imgIt.Y != 0.25 || imgIt.Region != "top-right" || imgIt.URL != "http://127.0.0.1:3000/login" {
			t.Fatalf("unexpected image_pin metadata: %+v", imgIt)
		}

		cmdIt, ok := byKind["text_pin:command"]
		if !ok {
			t.Fatalf("missing text_pin:command in %+v", fb.Items)
		}
		if cmdIt.SelectedText != "go test ./internal/auth" || cmdIt.Comment != "Add -race flag here" || cmdIt.Seq != 1 || cmdIt.TimelineSeq < 1 || cmdIt.Field != "command" || cmdIt.Cwd != "/repo" {
			t.Fatalf("unexpected command text_pin metadata: %+v", cmdIt)
		}

		evIt, ok := byKind["text_pin:telemetry"]
		if !ok {
			t.Fatalf("missing text_pin:telemetry in %+v", fb.Items)
		}
		if evIt.SelectedText != `"timeout":30` || evIt.Comment != "Lower timeout to 5s" || evIt.ToolName != "edit_file" || evIt.EventKind != "tool_call" || evIt.Field != "args" || evIt.Seq < 1 || evIt.TimelineSeq < 1 {
			t.Fatalf("unexpected telemetry text_pin metadata: %+v", evIt)
		}

		prIt, ok := byKind["text_pin:prompt"]
		if !ok {
			t.Fatalf("missing text_pin:prompt in %+v", fb.Items)
		}
		if prIt.SelectedText != "login handler" || prIt.Comment != "Focus on token expiry too" || prIt.Field != "prompt" {
			t.Fatalf("unexpected prompt text_pin metadata: %+v", prIt)
		}
	}
}

func devToolsLoopbackArgs() []string {
	if isCIEnv() {
		return nil
	}
	for attempt := 0; attempt < 4; attempt++ {
		ln, err := net.Listen("tcp", "127.0.0.1:9222")
		if err == nil {
			_ = ln.Close()
			return []string{"--remote-debugging-address=127.0.0.1", "--remote-debugging-port=9222"}
		}
		if attempt < 3 {
			time.Sleep(25 * time.Millisecond)
		}
	}
	return nil
}

func TestLiveStepFeedbackUIAndDaemonHooksInChrome(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	agentsHook := filepath.Join(repoRoot, ".agents", "hooks", "step23_otel.py")
	cursorHook := filepath.Join(repoRoot, ".cursor", "hooks", "step23_otel.py")
	if _, err := os.Stat(agentsHook); err != nil {
		t.Fatalf("missing agents hook: %v", err)
	}
	if _, err := os.Stat(cursorHook); err != nil {
		t.Fatalf("missing cursor hook: %v", err)
	}

	// Build a fresh isolated 23step binary with daemon FeedbackTracker + socket support.
	binPath := filepath.Join(t.TempDir(), "23step")
	goBin, err := exec.LookPath("go")
	if err != nil {
		if _, stErr := os.Stat("/tmp/go-tc/go/bin/go"); stErr == nil {
			goBin = "/tmp/go-tc/go/bin/go"
		} else {
			t.Fatalf("go binary not found: %v", err)
		}
	}
	buildCmd := exec.Command(goBin, "build", "-o", binPath, "./cmd/23step")
	buildCmd.Dir = filepath.Join(repoRoot, "cli")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("build 23step: %v\n%s", err, out)
	}

	dir := t.TempDir()
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: dir,
		OwnerEmail: testOwner,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	owner := mustPrincipal(t, srv)
	daemonWriteKey, _, err := srv.accounts.CreateKey(context.Background(), owner, "daemon-otel", []string{tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}

	// Start a real 23step headless daemon for the session (using a free local CDP port so it doesn't touch 9222).
	shortTmp, err := os.MkdirTemp("/tmp", "s23e2e-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(shortTmp) })

	sessionID := "live-fb-session-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	daemonStateDir := filepath.Join(shortTmp, "d0")
	startTestDaemon := func(stateDir string, join bool, prompt string) (string, string) {
		t.Helper()
		args := []string{
			"start",
			"--headless",
			"--api", ts.URL,
			"--session", sessionID,
			"--cdp", "http://127.0.0.1:19",
			"--state-dir", stateDir,
		}
		if join {
			args = append(args, "--join-session")
		}
		if prompt != "" {
			args = append(args, "--prompt", prompt)
		}
		dc := exec.Command(binPath, args...)
		dc.Env = append(os.Environ(), "STEP23_TOKEN="+daemonWriteKey)
		if err := dc.Start(); err != nil {
			t.Fatalf("start headless daemon (%s): %v", stateDir, err)
		}
		t.Cleanup(func() {
			stopCmd := exec.Command(binPath, "stop", "--state-dir", stateDir)
			stopCmd.Env = append(os.Environ(), "STEP23_TOKEN="+daemonWriteKey)
			_ = stopCmd.Run()
			if dc.Process != nil {
				_ = dc.Process.Kill()
				_, _ = dc.Process.Wait()
			}
		})
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if raw, err := os.ReadFile(filepath.Join(stateDir, "status.json")); err == nil {
				var info struct {
					State   string `json:"state"`
					RunID   string `json:"run_id"`
					StepURL string `json:"step_url"`
				}
				if json.Unmarshal(raw, &info) == nil && info.State == "running" && info.RunID != "" && strings.Contains(info.StepURL, "/s/") {
					if _, sErr := os.Stat(filepath.Join(stateDir, "23step.sock")); sErr == nil {
						parts := strings.Split(strings.TrimRight(info.StepURL, "/"), "/s/")
						return info.RunID, parts[len(parts)-1]
					}
				}
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatalf("daemon in %s did not become ready within 5s", stateDir)
		return "", ""
	}

	runID, shareID := startTestDaemon(daemonStateDir, false, "Implement rate limiter and login button layout")
	var st struct {
		RunID   string
		ShareID string
	}
	st.RunID, st.ShareID = runID, shareID

	// Populate the active run with an image frame (seq 1) and a text command frame (seq 1).
	upReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/runs/"+st.RunID+"/frames", strings.NewReader(`{"seq":1,"trigger":"timer","ts":"2026-11-20T18:10:01Z","x":0,"y":0,"app":"Chrome","window_title":"App Preview","url":"http://127.0.0.1:5173/app"}`))
	upReq.Header.Set("Authorization", "Bearer "+daemonWriteKey)
	upReq.Header.Set("Content-Type", "application/json")
	upRes, err := http.DefaultClient.Do(upReq)
	if err != nil {
		t.Fatal(err)
	}
	var up struct {
		UploadURL string `json:"upload_url"`
	}
	if err := decode(t, upRes, &up); err != nil {
		t.Fatal(err)
	}
	putPNG(t, up.UploadURL, tinyPNG(t))

	cmdReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/runs/"+st.RunID+"/commands", strings.NewReader(`{"seq":1,"ts":"2026-11-20T18:10:04Z","command":"pytest tests/test_limiter.py --maxfail=1","cwd":"/workspace","shell":"zsh","exit_code":0,"duration_ms":310}`))
	cmdReq.Header.Set("Authorization", "Bearer "+daemonWriteKey)
	cmdReq.Header.Set("Content-Type", "application/json")
	cmdRes, err := http.DefaultClient.Do(cmdReq)
	if err != nil {
		t.Fatal(err)
	}
	cmdRes.Body.Close()

	// Open the live step in Chrome and add:
	// 1. An image pin at normalized coordinates on moment 0 (image frame)
	// 2. A selected-text pin on moment 1 (command text frame), after verifying unanchored clicks cannot create pins
	port, ws, logBuf := launchChrome(t, devToolsLoopbackArgs()...)
	setChromeWindow(t, port, ws, 1280, 840)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + st.ShareID})
	time.Sleep(400 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!(window.__step && document.getElementById('ink') && document.getElementById('command'))`)

	// Image frame (moment 0): place a coordinate pin as-is.
	evalJS(t, ws, `(function(){
      window.__step.show(0);
      document.querySelector('[data-tool=pin]').click();
      var ink = document.getElementById('ink');
      var r = ink.getBoundingClientRect();
      ink.dispatchEvent(new PointerEvent('pointerdown', {bubbles:true, clientX: r.left + r.width * 0.25, clientY: r.top + r.height * 0.75, pointerId: 1, buttons: 1, pointerType: 'mouse'}));
      var box = document.getElementById('composer-text');
      if (!box || document.getElementById('composer').hidden) throw new Error('expected coordinate composer on image frame');
      box.value = 'Move primary CTA higher into viewport';
      box.dispatchEvent(new KeyboardEvent('keydown', {key:'Enter', bubbles:true}));
      return 'img-pinned';
    })()`)
	waitJS(t, ws, `window.__step.pins.length === 1 && Math.abs(window.__step.pins[0].x - 0.25) < 0.05`)
	if got := evalJS(t, ws, `(async function(){ await window.__step.saved; return 'saved'; })()`); got != "saved" {
		t.Fatal(got)
	}

	// Text frame (moment 1): verify clicking without selection does NOT create a pin, then select text to pin.
	evalJS(t, ws, `(function(){
      window.__step.show(1);
      document.querySelector('[data-tool=pin]').click();
      var ink = document.getElementById('ink');
      var r = ink.getBoundingClientRect();
      ink.dispatchEvent(new PointerEvent('pointerdown', {bubbles:true, clientX: r.left + r.width * 0.5, clientY: r.top + r.height * 0.3, pointerId: 1, buttons: 1, pointerType: 'mouse'}));
      if (!document.getElementById('composer').hidden || window.__step.pins.length !== 0) {
        throw new Error('text frame allowed coordinate pin without selected text');
      }
      var cmdEl = document.querySelector('#command [data-trace-field="command"]');
      var target = '--maxfail=1';
      var walker = document.createTreeWalker(cmdEl, NodeFilter.SHOW_TEXT);
      var textNode = null, start = -1, curNode;
      while ((curNode = walker.nextNode())) {
        var idx = (curNode.nodeValue || '').indexOf(target);
        if (idx >= 0) { textNode = curNode; start = idx; break; }
      }
      if (!textNode || start < 0) throw new Error('missing target substring in command: ' + cmdEl.textContent);
      var range = document.createRange();
      range.setStart(textNode, start);
      range.setEnd(textNode, start + target.length);
      var sel = window.getSelection();
      sel.removeAllRanges();
      sel.addRange(range);
      cmdEl.dispatchEvent(new MouseEvent('mouseup', {bubbles:true}));
      return 'text-selected';
    })()`)
	waitJS(t, ws, `!document.getElementById('text-sel-pop').hidden && !document.getElementById('text-sel-form').hidden && document.getElementById('text-sel-quote').textContent.indexOf('--maxfail=1') >= 0`)
	evalJS(t, ws, `(function(){
      var input = document.getElementById('text-sel-input');
      input.value = 'Drop --maxfail=1 so we see all failing cases';
      document.getElementById('text-sel-save').click();
      return 'text-pinned';
    })()`)
	waitJS(t, ws, `window.__step.pins.length === 1 && window.__step.pins[0].selected_text === '--maxfail=1' && !!document.querySelector('#command mark.pin-quote-mark')`)
	if got := evalJS(t, ws, `(async function(){ await window.__step.saved; return 'saved'; })()`); got != "saved" {
		t.Fatal(got)
	}
	// Keep page open ~1s so any attached CDP screenshotter finishes capturing the rendered UI.
	time.Sleep(1000 * time.Millisecond)

	// Verify 23step feedback CLI reads directly from the live daemon socket in --peek mode without consuming.
	peekCmd := exec.Command(binPath, "feedback", "--state-dir", daemonStateDir, "--peek", "--json")
	peekOut, err := peekCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("23step feedback --peek: %v\n%s", err, peekOut)
	}
	if !bytes.Contains(peekOut, []byte(`"--maxfail=1"`)) || !bytes.Contains(peekOut, []byte(`Move primary CTA higher into viewport`)) {
		t.Fatalf("unexpected daemon peek output: %s", peekOut)
	}

	// Verify every supported agent harness receives the formatted text-pin + image-pin feedback
	// through the live 23step daemon socket on its before-hook, and deduplicates on the second call!
	runBeforeHook := func(script string, args []string, stdinJSON string, hookSession string) map[string]any {
		t.Helper()
		cmd := exec.Command("python3", append([]string{script}, args...)...)
		cmd.Stdin = strings.NewReader(stdinJSON)
		cmd.Env = append(os.Environ(),
			"STEP23_OTEL_KEY="+daemonWriteKey,
			"STEP23_OTEL_ENDPOINT="+ts.URL,
			"STEP23_SESSION="+hookSession,
			"STEP23_RUN_ID="+st.RunID,
			"STEP23_BIN="+binPath,
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("hook %s %v failed: %v\n%s", filepath.Base(script), args, err, out)
		}
		trimmed := bytes.TrimSpace(out)
		if len(trimmed) == 0 {
			return map[string]any{}
		}
		var parsed map[string]any
		if err := json.Unmarshal(trimmed, &parsed); err != nil {
			t.Fatalf("invalid hook JSON %q: %v", string(out), err)
		}
		return parsed
	}

	assertFeedbackPayload := func(label, text string) {
		t.Helper()
		for _, want := range []string{
			"[23step Live Step Feedback]",
			"Image Frame Pin (frame) · seq=1",
			"Position: (0.25",
			"region=bottom-left",
			`Comment: "Move primary CTA higher into viewport"`,
			"http://127.0.0.1:5173/app",
			"Text Frame Pin (command) · seq=1",
			`Selected text: "--maxfail=1"`,
			`Comment: "Drop --maxfail=1 so we see all failing cases"`,
			`field="command"`,
			"pytest tests/test_limiter.py --maxfail=1",
		} {
			if !strings.Contains(text, want) {
				t.Fatalf("%s missing %q in:\n%s", label, want, text)
			}
		}
	}

	// 1. First harness (Antigravity PreInvocation) consumes directly from our live daemon's 23step.sock!
	// Symlink the daemon's state dir to the deterministic /tmp/s23-<uid>-<hash> dir expected by the hook.
	antigravSession := sessionID
	uid := os.Getuid()
	hashCmd := exec.Command("python3", "-c", `import hashlib,sys; print(hashlib.sha256(sys.argv[1].encode()).hexdigest()[:12])`, antigravSession)
	hashOut, err := hashCmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	expectedHookStateDir := filepath.Join("/tmp", "s23-"+strconv.Itoa(uid)+"-"+strings.TrimSpace(string(hashOut)))
	_ = os.RemoveAll(expectedHookStateDir)
	if err := os.Symlink(daemonStateDir, expectedHookStateDir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(expectedHookStateDir) })

	ag1 := runBeforeHook(agentsHook, nil, `{"hookEventName":"PreInvocation","conversationId":"conv-ag","invocationNum":2}`, antigravSession)
	stepsArr, _ := ag1["injectSteps"].([]any)
	if len(stepsArr) != 1 {
		t.Fatalf("Antigravity PreInvocation expected injectSteps, got: %+v", ag1)
	}
	sysMsg := stepsArr[0].(map[string]any)["systemMessage"].(map[string]any)["systemMessage"].(string)
	assertFeedbackPayload("Antigravity PreInvocation (via daemon socket)", sysMsg)

	// Second call on the same daemon socket must NOT re-emit already-consumed feedback.
	ag2 := runBeforeHook(agentsHook, nil, `{"hookEventName":"PreInvocation","conversationId":"conv-ag","invocationNum":3}`, antigravSession)
	if _, hasInject := ag2["injectSteps"]; hasInject {
		t.Fatalf("expected second Antigravity PreInvocation to deduplicate feedback, got: %+v", ag2)
	}

	// 2. Test remaining agent harnesses (Gemini CLI, Claude Code, Codex, Cline/OpenRouter, Cursor),
	// resetting feedback_seen.json before each harness so each one receives the unseen items from the daemon socket!
	harnessCases := []struct {
		name    string
		script  string
		args    []string
		payload string
		extract func(map[string]any) string
	}{
		{
			name:    "Gemini CLI BeforeTool",
			script:  agentsHook,
			args:    []string{"--gemini-cli", "BeforeTool"},
			payload: `{"hook_event_name":"BeforeTool","session_id":"gem-1","tool_name":"run_shell_command"}`,
			extract: func(m map[string]any) string {
				if m["decision"] != "allow" {
					t.Fatalf("Gemini BeforeTool decision=%v", m["decision"])
				}
				hso, _ := m["hookSpecificOutput"].(map[string]any)
				s, _ := hso["additionalContext"].(string)
				return s
			},
		},
		{
			name:    "Claude Code PreToolUse",
			script:  agentsHook,
			args:    []string{"--claude", "PreToolUse"},
			payload: `{"hook_event_name":"PreToolUse","session_id":"claude-1","tool_name":"Bash"}`,
			extract: func(m map[string]any) string {
				hso, _ := m["hookSpecificOutput"].(map[string]any)
				if hso["permissionDecision"] != "allow" {
					t.Fatalf("Claude PreToolUse permissionDecision=%v", hso["permissionDecision"])
				}
				s, _ := hso["additionalContext"].(string)
				return s
			},
		},
		{
			name:    "OpenAI Codex UserPromptSubmit",
			script:  agentsHook,
			args:    []string{"--codex", "UserPromptSubmit"},
			payload: `{"hook_event_name":"UserPromptSubmit","session_id":"codex-1","prompt":"continue"}`,
			extract: func(m map[string]any) string {
				hso, _ := m["hookSpecificOutput"].(map[string]any)
				s, _ := hso["additionalContext"].(string)
				return s
			},
		},
		{
			name:    "Cline / OpenRouter PreToolUse",
			script:  agentsHook,
			args:    []string{"--cline", "PreToolUse"},
			payload: `{"event":"PreToolUse","taskId":"cline-1","clineVersion":"3.8.0","tool":"execute_command"}`,
			extract: func(m map[string]any) string {
				if m["cancel"] != false {
					t.Fatalf("Cline PreToolUse cancel=%v", m["cancel"])
				}
				s, _ := m["contextModification"].(string)
				return s
			},
		},
		{
			name:    "Cursor preToolUse",
			script:  cursorHook,
			args:    []string{"preToolUse"},
			payload: `{"hook_event_name":"preToolUse","conversation_id":"cur-1","tool_name":"Shell","cursor_version":"0.48.0"}`,
			extract: func(m map[string]any) string {
				if m["permission"] != "allow" {
					t.Fatalf("Cursor preToolUse permission=%v", m["permission"])
				}
				s, _ := m["agent_message"].(string)
				return s
			},
		},
	}

	for idx, hc := range harnessCases {
		// Clear seen list and restart a fresh daemon for this harness so the daemon socket serves unseen items cleanly.
		_ = os.Remove(filepath.Join(daemonStateDir, "feedback_seen.json"))
		// Replace daemon with fresh state dir symlinked to expectedHookStateDir.
		hStateDir := filepath.Join(shortTmp, "dh"+strconv.Itoa(idx))
		startTestDaemon(hStateDir, true, "")
		_ = os.Remove(expectedHookStateDir)
		if err := os.Symlink(hStateDir, expectedHookStateDir); err != nil {
			t.Fatal(err)
		}

		res := runBeforeHook(hc.script, hc.args, hc.payload, antigravSession)
		extracted := hc.extract(res)
		assertFeedbackPayload(hc.name, extracted)

		// Second call must deduplicate.
		res2 := runBeforeHook(hc.script, hc.args, hc.payload, antigravSession)
		if strings.Contains(stringifyMap(res2), "[23step Live Step Feedback]") {
			t.Fatalf("%s did not deduplicate feedback on second before-hook: %+v", hc.name, res2)
		}

		stopC := exec.Command(binPath, "stop", "--state-dir", hStateDir)
		stopC.Env = append(os.Environ(), "STEP23_TOKEN="+daemonWriteKey)
		_ = stopC.Run()
	}
}

func stringifyMap(m map[string]any) string {
	b, _ := json.Marshal(m)
	return string(b)
}

type annotationCountingStore struct {
	store
	annGetBytes    atomic.Int64
	listRunAnnCall atomic.Int64
}

func (a *annotationCountingStore) GetBytes(ctx context.Context, key string) ([]byte, error) {
	if strings.Contains(key, "/annotations/") ||
		strings.Contains(key, "/command-annotations/") ||
		strings.Contains(key, "/event-annotations/") ||
		strings.HasSuffix(key, "/prompt-annotations.json") ||
		strings.HasSuffix(key, "/comments.json") ||
		strings.HasSuffix(key, ".annotations.json") {
		a.annGetBytes.Add(1)
	}
	return a.store.GetBytes(ctx, key)
}

func (a *annotationCountingStore) ListRunAnnotations(ctx context.Context, id string) (map[string][]byte, error) {
	a.listRunAnnCall.Add(1)
	return a.store.ListRunAnnotations(ctx, id)
}

func TestRunFeedbackBulkAnnotationsAvoidsNPlusOne(t *testing.T) {
	dir := t.TempDir()
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: dir,
		OwnerEmail: testOwner,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	owner := mustPrincipal(t, srv)
	writeKey, _, err := srv.accounts.CreateKey(context.Background(), owner, "bulk-write", []string{tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}

	// Create an unannotated earlier run in the same session, plus an active run with many events/commands/frames.
	mkRun := func(prompt string) contract.CreateRunResponse {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/runs", strings.NewReader(`{"screen_w":1200,"screen_h":800,"scale":2,"prompt":"`+prompt+`","session_id":"sess-bulk-fb"}`))
		req.Header.Set("Authorization", "Bearer "+writeKey)
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var out contract.CreateRunResponse
		if err := decode(t, res, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	_ = mkRun("Earlier turn without any comments")
	active := mkRun("Active turn with many telemetry spans and commands")

	// Upload 3 frames; write a legacy frame annotation on frame 1 to verify legacy fallback in ListRunAnnotations.
	for seq := 1; seq <= 3; seq++ {
		upReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/runs/"+active.RunID+"/frames", strings.NewReader(fmt.Sprintf(`{"seq":%d,"trigger":"click","ts":"2026-11-21T15:00:%02dZ","x":100,"y":100,"button":1}`, seq, seq)))
		upReq.Header.Set("Authorization", "Bearer "+writeKey)
		upReq.Header.Set("Content-Type", "application/json")
		upRes, err := http.DefaultClient.Do(upReq)
		if err != nil {
			t.Fatal(err)
		}
		var up struct {
			UploadURL string `json:"upload_url"`
		}
		if err := decode(t, upRes, &up); err != nil {
			t.Fatal(err)
		}
		putPNG(t, up.UploadURL, tinyPNG(t))
	}
	legacyRaw := []byte(`{"version":1,"seq":1,"comment":"","strokes":[],"notes":[{"id":"legpin01","x":0.5,"y":0.5,"text":"Legacy pin check","author":"konrad@example.com","created_at":"2026-11-21T15:01:00Z"}]}`)
	legacyPath := filepath.Join(dir, filepath.FromSlash(contract.LegacyAnnotationKey(active.RunID, 1)))
	if err := os.WriteFile(legacyPath, legacyRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	cs := &annotationCountingStore{store: srv.store}
	srv.store = cs

	// Add 10 commands and 30 OTLP spans on the active run.
	for seq := 1; seq <= 10; seq++ {
		cmdReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/runs/"+active.RunID+"/commands", strings.NewReader(fmt.Sprintf(`{"seq":%d,"started_at":"2026-11-21T15:00:%02dZ","command":"echo %d","cwd":"/repo","shell":"zsh","exit_code":0,"duration_ms":10}`, seq, 10+seq, seq)))
		cmdReq.Header.Set("Authorization", "Bearer "+writeKey)
		cmdReq.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(cmdReq)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
	}
	var spanJSON []string
	for i := 1; i <= 30; i++ {
		spanJSON = append(spanJSON, fmt.Sprintf(`{"traceId":"0102030405060708090a0b0c0d0e0f10","spanId":"%016x","name":"gen_ai.tool.call","startTimeUnixNano":"%d","endTimeUnixNano":"%d","attributes":[{"key":"step23.run_id","value":{"stringValue":%q}},{"key":"step23.session_id","value":{"stringValue":"sess-bulk-fb"}},{"key":"gen_ai.operation.name","value":{"stringValue":"execute_tool"}},{"key":"gen_ai.tool.name","value":{"stringValue":"read_file"}},{"key":"gen_ai.tool.call.arguments","value":{"stringValue":"{\"path\":\"virtualization.go\"}"}}]}`, i, 1795273200000000000+int64(i)*1000000000, 1795273200500000000+int64(i)*1000000000, active.RunID))
	}
	otlpBody := `{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"gemini"}}]},"scopeSpans":[{"spans":[` + strings.Join(spanJSON, ",") + `]}]}]}`
	otlpReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/traces", strings.NewReader(otlpBody))
	otlpReq.Header.Set("Authorization", "Bearer "+writeKey)
	otlpReq.Header.Set("Content-Type", "application/json")
	otlpRes, err := http.DefaultClient.Do(otlpReq)
	if err != nil {
		t.Fatal(err)
	}
	otlpRes.Body.Close()

	shareReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/runs/"+active.RunID+"/share", strings.NewReader(`{}`))
	shareReq.Header.Set("Authorization", "Bearer "+writeKey)
	shareReq.Header.Set("Content-Type", "application/json")
	shareRes, err := http.DefaultClient.Do(shareReq)
	if err != nil {
		t.Fatal(err)
	}
	var share contract.ShareResponse
	if err := decode(t, shareRes, &share); err != nil {
		t.Fatal(err)
	}

	// Fetch step doc to get an event ID and verify 0 per-item GetBytes calls on /s/{id}.json.
	cs.annGetBytes.Store(0)
	docRes := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID+".json", "", testOwner)
	var doc contract.StepDocument
	if err := decode(t, docRes, &doc); err != nil {
		t.Fatal(err)
	}
	if got := cs.annGetBytes.Load(); got != 0 {
		t.Fatalf("expected 0 per-item annotation GetBytes calls on stepDocument, got %d", got)
	}
	if len(doc.Events) == 0 {
		t.Fatal("expected OTLP events on doc")
	}
	evID := doc.Events[len(doc.Events)-1].ID

	// Add a telemetry text-pin on the last event.
	pinReq, _ := http.NewRequest(http.MethodPut, ts.URL+"/s/"+share.ShareID+"/events/"+evID+"/annotations", strings.NewReader(`{"version":0,"seq":0,"comment":"","strokes":[],"notes":[{"id":"evpinbulk1","x":0,"y":0,"text":"Stop if not UI only","field":"args","selected_text":"virtualization.go","selection_start":9,"selection_end":26}]}`))
	pinReq.Header.Set("Content-Type", "application/json")
	pinReq.Header.Set("If-Match", "0")
	pinReq.AddCookie(stepCookie(testOwner))
	pinRes, err := http.DefaultClient.Do(pinReq)
	if err != nil {
		t.Fatal(err)
	}
	pinRes.Body.Close()
	if pinRes.StatusCode != http.StatusOK {
		t.Fatalf("put event pin: %d", pinRes.StatusCode)
	}

	// Reset counters and poll GET /runs/{id}/feedback?include_session=1.
	cs.annGetBytes.Store(0)
	cs.listRunAnnCall.Store(0)

	fbReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/runs/"+active.RunID+"/feedback?include_session=1", nil)
	fbReq.Header.Set("Authorization", "Bearer "+writeKey)
	fbRes, err := http.DefaultClient.Do(fbReq)
	if err != nil {
		t.Fatal(err)
	}
	var fb contract.FeedbackResponse
	if err := decode(t, fbRes, &fb); err != nil {
		t.Fatal(err)
	}
	if got := cs.annGetBytes.Load(); got != 0 {
		t.Fatalf("expected 0 per-item annotation GetBytes calls during /feedback, got %d", got)
	}
	if got := cs.listRunAnnCall.Load(); got != 2 {
		t.Fatalf("expected ListRunAnnotations called once per run in 2-run chain, got %d", got)
	}
	if len(fb.Items) != 2 {
		t.Fatalf("expected 2 feedback items (legacy image_pin + event text_pin), got %d: %+v", len(fb.Items), fb.Items)
	}
}

func TestHookDirectFeedbackSlowServerAndLateStopReaction(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not installed")
	}

	dir := t.TempDir()
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: dir,
		OwnerEmail: testOwner,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	var feedbackDelayMS atomic.Int64
	feedbackDelayMS.Store(3200) // Exceeds the 2.5s synchronous hook cap!

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/feedback") {
			if d := feedbackDelayMS.Load(); d > 0 {
				select {
				case <-time.After(time.Duration(d) * time.Millisecond):
				case <-r.Context().Done():
					return
				}
			}
		}
		srv.Handler().ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)

	owner := mustPrincipal(t, srv)
	hookKey, _, err := srv.accounts.CreateKey(context.Background(), owner, "hook-key", []string{tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}

	convID := fmt.Sprintf("conv-slow-fb-%d", time.Now().UnixNano())
	agentsHook, err := filepath.Abs(filepath.Join("..", "..", "..", ".agents", "hooks", "step23_otel.py"))
	if err != nil {
		t.Fatal(err)
	}

	sessionID := "gemini-agent-" + convID
	stateRoot := t.TempDir()
	sessSum := sha256.Sum256([]byte(sessionID))
	stateDir := filepath.Join(stateRoot, fmt.Sprintf("s23-%d-%s", os.Getuid(), hex.EncodeToString(sessSum[:])[:12]))
	// step23_otel.py isolates per-endpoint hook state (feedback_cache.json, feedback_fetch.json,
	// feedback_seq.json, etc.) under <stateDir>/ep/<sha256(norm_api_base)[:12]>.
	apiNorm := strings.ToLower(strings.TrimRight(strings.TrimSpace(ts.URL), "/"))
	epSum := sha256.Sum256([]byte(apiNorm))
	epStateDir := filepath.Join(stateDir, "ep", hex.EncodeToString(epSum[:])[:12])
	cachePath := filepath.Join(epStateDir, "feedback_cache.json")
	fetchSpecPath := filepath.Join(epStateDir, "feedback_fetch.json")

	runHookJSON := func(timeoutSec, payload string) (map[string]any, time.Duration) {
		t.Helper()
		start := time.Now()
		cmd := exec.Command("python3", agentsHook)
		cmd.Stdin = strings.NewReader(payload)
		cmd.Env = append(os.Environ(),
			"STEP23_OTEL_KEY="+hookKey,
			"STEP23_OTEL_ENDPOINT="+ts.URL,
			"STEP23_OTEL_TIMEOUT="+timeoutSec,
			"STEP23_EAGER_DAEMON=0",
			"STEP23_STATE_ROOT="+stateRoot,
			"STEP23_FEEDBACK_SEQ_FRESH_SEC=0",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("hook failed: %v\n%s", err, out)
		}
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		var parsed map[string]any
		if err := json.Unmarshal([]byte(lines[len(lines)-1]), &parsed); err != nil {
			t.Fatalf("invalid hook JSON %q: %v", out, err)
		}
		return parsed, time.Since(start)
	}

	// 1. Initial PreInvocation creates the OTLP run.
	_, _ = runHookJSON("1.0", `{"hookEventName":"PreInvocation","conversationId":"`+convID+`","invocationNum":1,"lastUserInput":"<USER_REQUEST>\nimprove context view virtualization\n</USER_REQUEST>"}`)

	runIDBytes, err := os.ReadFile(filepath.Join(stateDir, "last_run_id"))
	if err != nil {
		t.Fatalf("expected last_run_id in %s: %v", stateDir, err)
	}
	runID := strings.TrimSpace(string(runIDBytes))

	shareReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/runs/"+runID+"/share", strings.NewReader(`{}`))
	shareReq.Header.Set("Authorization", "Bearer "+hookKey)
	shareReq.Header.Set("Content-Type", "application/json")
	shareRes, err := http.DefaultClient.Do(shareReq)
	if err != nil {
		t.Fatal(err)
	}
	var share contract.ShareResponse
	if err := decode(t, shareRes, &share); err != nil {
		t.Fatal(err)
	}

	// If Step 1 spawned an initial empty bg fetch, wait for it to settle and clear its cache
	// before posting a live reviewer comment while /feedback is STILL slow (3.2s).
	if _, err := os.Stat(fetchSpecPath); err == nil {
		deadline := time.Now().Add(6 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(cachePath); err == nil {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	_ = os.Remove(cachePath)

	cmtRes := sessionReq(t, http.MethodPost, ts.URL+"/s/"+share.ShareID+"/comments", `{"text":"If not UI-only, stop and explain why."}`, testOwner)
	cmtRes.Body.Close()
	if cmtRes.StatusCode != http.StatusOK {
		t.Fatalf("post comment: %d", cmtRes.StatusCode)
	}

	// 2. Next PreInvocation hits the 3.2s slow endpoint: must return promptly (<2.5s) and spawn background prefetch.
	resSlow, elapsedSlow := runHookJSON("0.8", `{"hookEventName":"PreInvocation","conversationId":"`+convID+`","invocationNum":2}`)
	if elapsedSlow > 2800*time.Millisecond {
		t.Fatalf("expected slow-endpoint PreInvocation to return without blocking 3.2s, took %v", elapsedSlow)
	}
	if _, has := resSlow["injectSteps"]; has {
		t.Fatalf("unexpected sync inject on timed-out poll: %+v", resSlow)
	}

	// Wait for the detached --fetch-feedback worker to populate feedback_cache.json.
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(cachePath); err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if _, err := os.Stat(cachePath); err != nil {
		t.Fatalf("expected background --fetch-feedback worker to create %s: %v", cachePath, err)
	}

	// 3. Subsequent PreInvocation reads feedback_cache.json immediately (<500ms) even though /feedback is still 3.2s slow!
	resInjected, elapsedCached := runHookJSON("0.8", `{"hookEventName":"PreInvocation","conversationId":"`+convID+`","invocationNum":3}`)
	if elapsedCached > 1500*time.Millisecond {
		t.Fatalf("expected cached feedback injection to be fast, took %v", elapsedCached)
	}
	stepsArr, _ := resInjected["injectSteps"].([]any)
	if len(stepsArr) != 1 || !strings.Contains(stringifyMap(resInjected), "If not UI-only, stop and explain why.") {
		t.Fatalf("expected cached feedback in injectSteps, got: %+v", resInjected)
	}

	// Deduplicated next PreInvocation also stays non-blocking in slow mode.
	resDedup, elapsedDedup := runHookJSON("0.8", `{"hookEventName":"PreInvocation","conversationId":"`+convID+`","invocationNum":4}`)
	if elapsedDedup > 1500*time.Millisecond {
		t.Fatalf("expected slow-mode deduplicated PreInvocation not to stall, took %v", elapsedDedup)
	}
	if _, has := resDedup["injectSteps"]; has {
		t.Fatalf("expected deduplicated PreInvocation, got: %+v", resDedup)
	}

	// 4. Switch server back to fast mode and post a late comment right before Antigravity Stop (NO_TOOL_CALL).
	feedbackDelayMS.Store(0)
	_ = os.Remove(cachePath)
	// Wait for any in-flight slow worker to exit.
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(fetchSpecPath); os.IsNotExist(err) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	_ = os.Remove(cachePath)

	lateRes := sessionReq(t, http.MethodPost, ts.URL+"/s/"+share.ShareID+"/comments", `{"text":"Late comment right before Stop"}`, testOwner)
	lateRes.Body.Close()

	stopContinue, _ := runHookJSON("2.0", `{"hookEventName":"Stop","conversationId":"`+convID+`","terminationReason":"NO_TOOL_CALL","executionNum":0}`)
	if stopContinue["decision"] != "continue" || !strings.Contains(fmt.Sprint(stopContinue["reason"]), "Late comment right before Stop") {
		t.Fatalf("expected Stop hook to block stop with continue+reason on unseen feedback, got: %+v", stopContinue)
	}
	docAfterContinue := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID+".json", "", testOwner)
	var docLive contract.StepDocument
	if err := decode(t, docAfterContinue, &docLive); err != nil {
		t.Fatal(err)
	}
	if docLive.Finalized {
		t.Fatal("expected run to remain unfinalized when Stop returned decision=continue")
	}

	// Second Stop (after agent reacted and no new unseen comments remain) allows stop and finalizes run.
	stopAllow, _ := runHookJSON("2.0", `{"hookEventName":"Stop","conversationId":"`+convID+`","terminationReason":"NO_TOOL_CALL","executionNum":1}`)
	if stopAllow["decision"] != "allow" {
		t.Fatalf("expected second Stop hook to return decision=allow, got: %+v", stopAllow)
	}
	docAfterAllow := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID+".json", "", testOwner)
	var docDone contract.StepDocument
	if err := decode(t, docAfterAllow, &docDone); err != nil {
		t.Fatal(err)
	}
	if !docDone.Finalized {
		t.Fatal("expected run to be finalized after Stop returned decision=allow")
	}
}
