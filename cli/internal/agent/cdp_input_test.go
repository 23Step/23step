package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
	"github.com/jezek/xgb/xtest"

	"github.com/23Step/23step-client/cli/internal/api"
	"github.com/23Step/23step-client/cli/internal/contract"
)

func TestCDPInputProducesFramesWithoutXEvents(t *testing.T) {
	if _, err := exec.LookPath("Xvfb"); err != nil {
		t.Skip("Xvfb is not installed")
	}
	chrome := findChrome()
	if chrome == "" {
		t.Skip("Chrome is not installed")
	}
	display, stopDisplay := startAgentXvfb(t)
	defer stopDisplay()
	t.Setenv("DISPLAY", display)

	var logs syncBuffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	dir := t.TempDir()
	token := "cdp-test-token-0123456789abcdef"
	media := "0123456789abcdef0123456789abcdef"
	srv, err := api.New(api.Config{Token: token, MediaKey: media, Storage: "local", LocalDir: dir, OwnerEmail: "owner@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, `<!doctype html><title>CDP Inbox</title><body style="margin:40px">
<button id="go" aria-label="Send message">Send</button>
<input id="pw" type="password" value="s3cret-value">
</body>`)
	}))
	t.Cleanup(site.Close)

	base, chromeLog := startTestChrome(t, chrome, []string{"DISPLAY=" + display},
		"--no-sandbox", "--disable-gpu", "--disable-dev-shm-usage",
		"--no-first-run", "--no-default-browser-check", "--disable-extensions",
		"--window-position=20,20", "--window-size=1000,700",
		"--force-device-scale-factor=1",
		site.URL,
	)

	state := t.TempDir()
	errc := make(chan error, 1)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		errc <- StartContext(ctx, Options{
			API: ts.URL, Token: token, StateDir: state,
			Debounce: 200 * time.Millisecond, Settle: 0, Scale: 1,
			CDP: base, RunName: "cdp",
		})
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-errc:
		case <-time.After(8 * time.Second):
		}
	})
	runID := waitStatusRun(t, state)
	waitLog(t, &logs, "cdp input: armed")

	ws := pageSocket(t, base)
	waitPageArmed(t, ws)
	clickAt(t, ws, "go")
	frames := waitFrames(t, ts.URL, token, runID, func(frames []contract.Frame) bool {
		return len(onlyClicks(frames)) > 0
	}, &logs, chromeLog)
	clicks := onlyClicks(frames)
	if len(clicks) != 1 {
		t.Fatalf("cdp-only clicks = %d %#v\n%s", len(clicks), frames, logs.String())
	}
	got := clicks[0]
	if !strings.HasPrefix(got.URL, site.URL) || got.WindowTitle != "CDP Inbox" {
		t.Fatalf("url %q title %q", got.URL, got.WindowTitle)
	}
	if got.Element == nil || got.Element.Tag != "button" || got.Element.Name != "Send message" {
		t.Fatalf("element %+v", got.Element)
	}
	if bytes.Contains(mustJSON(t, frames), []byte("s3cret-value")) {
		t.Fatal("password value was stored")
	}

	pressKey(t, ws)
	frames = waitFrames(t, ts.URL, token, runID, func(frames []contract.Frame) bool {
		return categoryCount(frames, contract.KeyEscape) > 0
	}, &logs, chromeLog)
	if categoryCount(frames, contract.KeyEscape) != 1 {
		t.Fatalf("escape frames %#v", frames)
	}
	before := len(onlyClicks(frames))
	rootClick(t, display, 80, 80)
	time.Sleep(800 * time.Millisecond)
	frames = fetchFrames(t, ts.URL, token, runID)
	if n := len(onlyClicks(frames)); n != before+1 {
		t.Fatalf("x click plus the DOM event produced %d click frames, want %d\n%s", n, before+1, logs.String())
	}
}

func onlyClicks(frames []contract.Frame) []contract.Frame {
	var out []contract.Frame
	for _, f := range frames {
		if f.Trigger == contract.TriggerClick {
			out = append(out, f)
		}
	}
	return out
}

func categoryCount(frames []contract.Frame, cat string) int {
	n := 0
	for _, f := range frames {
		if f.KeyCategory == cat {
			n++
		}
	}
	return n
}

func waitFrames(t *testing.T, base, token, runID string, done func([]contract.Frame) bool, logs *syncBuffer, chrome *syncBuffer) []contract.Frame {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	var frames []contract.Frame
	for time.Now().Before(deadline) {
		frames = fetchFrames(t, base, token, runID)
		if done(frames) {
			return frames
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("frames not ready %#v\nlog:\n%s\nchrome:\n%s", frames, logs.String(), chrome.String())
	return nil
}

func fetchFrames(t *testing.T, base, token, runID string) []contract.Frame {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, base+"/runs/"+runID, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("manifest %d %s", resp.StatusCode, body)
	}
	var man struct {
		Frames []contract.Frame `json:"frames"`
	}
	if err := json.Unmarshal(body, &man); err != nil {
		t.Fatal(err)
	}
	return man.Frames
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// startTestChrome launches Chrome with --remote-debugging-port=0 and waits for
// DevToolsActivePort (or the stderr listening line) and /json/version, avoiding
// freeTCP TOCTOU port collisions and short cold-start timeouts in CI.
func startTestChrome(t *testing.T, chrome string, extraEnv []string, extraArgs ...string) (string, *syncBuffer) {
	t.Helper()
	chromeDir, err := os.MkdirTemp("/tmp", "s23c-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(chromeDir) })

	args := []string{
		"--remote-debugging-port=0",
		"--remote-debugging-address=127.0.0.1",
		"--remote-allow-origins=*",
		"--user-data-dir=" + chromeDir,
	}
	args = append(args, extraArgs...)

	chromeLog := &syncBuffer{}
	cmd := exec.Command(chrome, args...)
	if len(extraEnv) > 0 {
		cmd.Env = append(os.Environ(), extraEnv...)
	}
	cmd.Stdout = io.Discard
	cmd.Stderr = chromeLog
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start chrome: %v", err)
	}
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			_, _ = cmd.Process.Wait()
		}
	})

	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if port := readDevToolsPort(chromeDir, chromeLog.String()); port > 0 {
			base := "http://127.0.0.1:" + strconv.Itoa(port)
			resp, err := http.Get(base + "/json/version")
			if err == nil {
				resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					return base, chromeLog
				}
			}
		}
		if cmd.Process == nil || cmd.Process.Signal(syscall.Signal(0)) != nil {
			t.Fatalf("chrome exited before DevTools opened:\n%s", chromeLog.String())
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("chrome DevTools did not open within 30s:\n%s", chromeLog.String())
	return "", nil
}

func readDevToolsPort(dir, stderr string) int {
	if b, err := os.ReadFile(filepath.Join(dir, "DevToolsActivePort")); err == nil {
		line := strings.TrimSpace(strings.SplitN(string(b), "\n", 2)[0])
		if n, err := strconv.Atoi(line); err == nil && n > 0 && n < 65536 {
			return n
		}
	}
	const mark = "DevTools listening on "
	if i := strings.LastIndex(stderr, mark); i >= 0 {
		rest := strings.TrimSpace(stderr[i+len(mark):])
		if fields := strings.Fields(rest); len(fields) > 0 {
			raw := fields[0]
			if j := strings.Index(raw, "://"); j >= 0 {
				raw = raw[j+3:]
			}
			host := strings.SplitN(raw, "/", 2)[0]
			if k := strings.LastIndex(host, ":"); k >= 0 {
				if n, err := strconv.Atoi(host[k+1:]); err == nil && n > 0 && n < 65536 {
					return n
				}
			}
		}
	}
	return 0
}

func waitLog(t *testing.T, logs *syncBuffer, needle string) {
	t.Helper()
	deadline := time.Now().Add(12 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(logs.String(), needle) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("log missing %q\n%s", needle, logs.String())
}

func waitStatusRun(t *testing.T, dir string) string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		st, err := ReadStatus(dir)
		if err == nil && st.RunID != "" {
			return st.RunID
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("daemon did not publish a run id")
	return ""
}

func pageSocket(t *testing.T, base string) string {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get(base + "/json")
		if err != nil {
			time.Sleep(100 * time.Millisecond)
			continue
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		var pages []struct {
			Type string `json:"type"`
			URL  string `json:"url"`
			WS   string `json:"webSocketDebuggerUrl"`
		}
		if json.Unmarshal(body, &pages) == nil {
			for _, p := range pages {
				if p.Type == "page" && strings.HasPrefix(p.URL, "http") && p.WS != "" {
					return p.WS
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("no page target")
	return ""
}

func cdpEval(t *testing.T, ws, expr string) json.RawMessage {
	t.Helper()
	return cdpMethod(t, ws, "Runtime.evaluate", map[string]any{
		"expression": expr, "returnByValue": true,
	})
}

func waitPageArmed(t *testing.T, ws string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		raw := cdpEval(t, ws, `Boolean(document.readyState === "complete" && window.__step23Input && typeof window.step23Input === "function" && document.getElementById("go"))`)
		if strings.Contains(string(raw), `"value":true`) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("page was not armed with step23Input before click")
}

func clickAt(t *testing.T, ws, id string) {
	t.Helper()
	raw := cdpEval(t, ws, `(() => { const r = document.getElementById("`+id+`").getBoundingClientRect(); return {x: r.x + r.width/2, y: r.y + r.height/2}; })()`)
	var result struct {
		Result struct {
			Value struct {
				X float64 `json:"x"`
				Y float64 `json:"y"`
			} `json:"value"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	x, y := result.Result.Value.X, result.Result.Value.Y
	cdpMethod(t, ws, "Input.dispatchMouseEvent", map[string]any{
		"type": "mousePressed", "x": x, "y": y, "button": "left", "clickCount": 1,
	})
	cdpMethod(t, ws, "Input.dispatchMouseEvent", map[string]any{
		"type": "mouseReleased", "x": x, "y": y, "button": "left", "clickCount": 1,
	})
}

func pressKey(t *testing.T, ws string) {
	t.Helper()
	cdpMethod(t, ws, "Input.dispatchKeyEvent", map[string]any{
		"type": "keyDown", "key": "Escape", "code": "Escape", "windowsVirtualKeyCode": 27,
	})
	cdpMethod(t, ws, "Input.dispatchKeyEvent", map[string]any{
		"type": "keyUp", "key": "Escape", "code": "Escape", "windowsVirtualKeyCode": 27,
	})
}

func cdpMethod(t *testing.T, ws, method string, params any) json.RawMessage {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, ws, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "")
	payload, _ := json.Marshal(map[string]any{"id": 1, "method": method, "params": params})
	if err := conn.Write(ctx, websocket.MessageText, payload); err != nil {
		t.Fatal(err)
	}
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var msg struct {
			ID     int             `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  json.RawMessage `json:"error"`
		}
		if json.Unmarshal(data, &msg) != nil || msg.ID != 1 {
			continue
		}
		if len(msg.Error) > 0 && string(msg.Error) != "null" {
			t.Fatalf("%s: %s", method, msg.Error)
		}
		return msg.Result
	}
}

func rootClick(t *testing.T, display string, x, y int) {
	t.Helper()
	conn, err := xgb.NewConnDisplay(display)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := xtest.Init(conn); err != nil {
		t.Fatal(err)
	}
	root := xproto.Setup(conn).DefaultScreen(conn).Root
	_ = xtest.FakeInput(conn, xproto.MotionNotify, 0, 0, root, int16(x), int16(y), 0)
	_ = xtest.FakeInput(conn, xproto.ButtonPress, 1, 0, root, int16(x), int16(y), 0)
	_ = xtest.FakeInput(conn, xproto.ButtonRelease, 1, 0, root, int16(x), int16(y), 0)
}

func startAgentXvfb(t *testing.T) (string, func()) {
	t.Helper()
	for n := 70; n < 79; n++ {
		if displayBusy(n) {
			continue
		}
		display := fmt.Sprintf(":%d", n)
		cmd := exec.Command("Xvfb", display, "-screen", "0", "1280x720x24", "+extension", "RANDR")
		var errb bytes.Buffer
		cmd.Stderr = &errb
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		stop := func() {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
			_ = os.Remove(fmt.Sprintf("/tmp/.X11-unix/X%d", n))
			_ = os.Remove(fmt.Sprintf("/tmp/.X%d-lock", n))
		}
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(fmt.Sprintf("/tmp/.X11-unix/X%d", n)); err == nil {
				return display, stop
			}
			time.Sleep(30 * time.Millisecond)
		}
		stop()
		t.Fatalf("Xvfb %s: %s", display, errb.String())
	}
	t.Fatal("no free X display")
	return "", func() {}
}

func displayBusy(n int) bool {
	sock := fmt.Sprintf("/tmp/.X11-unix/X%d", n)
	lock := fmt.Sprintf("/tmp/.X%d-lock", n)
	b, err := os.ReadFile(lock)
	if err != nil {
		if _, statErr := os.Stat(sock); statErr == nil {
			return true
		}
		return false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || syscall.Kill(pid, 0) == nil {
		return true
	}
	_ = os.Remove(sock)
	_ = os.Remove(lock)
	return false
}

func findChrome() string {
	for _, name := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser"} {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
	}
	for _, macPath := range []string{
		"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
		"/Applications/Chromium.app/Contents/MacOS/Chromium",
	} {
		if st, err := os.Stat(macPath); err == nil && !st.IsDir() {
			return macPath
		}
	}
	return ""
}
