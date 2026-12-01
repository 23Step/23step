package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"image/png"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step-client/cli/internal/api"
	"github.com/23Step/23step-client/cli/internal/contract"
)

func TestHeadlessCDPCapturesScreenshotsWithoutX11(t *testing.T) {
	chrome := findChrome()
	if chrome == "" {
		t.Skip("Chrome is not installed")
	}
	t.Setenv("DISPLAY", "")

	var logs syncBuffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	dir := t.TempDir()
	token := "headless-cdp-token-0123456789abcdef"
	media := "0123456789abcdef0123456789abcdef"
	srv, err := api.New(api.Config{
		Token: token, MediaKey: media, Storage: "local", LocalDir: dir, OwnerEmail: "owner@example.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	var site *httptest.Server
	site = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.URL.Path == "/sent" {
			_, _ = io.WriteString(w, `<!doctype html><title>Message Sent</title>
<body style="margin:0;background:#1040d0"><h1 style="color:#fff">Sent</h1></body>`)
			return
		}
		_, _ = io.WriteString(w, `<!doctype html><title>Headless Inbox</title>
<body style="margin:0;background:#f4f4f4">
<button id="go" aria-label="Send message"
  style="position:fixed;left:100px;top:80px;width:200px;height:100px;background:#e01010;border:none;padding:0"
  onclick="setTimeout(() => { location.href = '/sent'; }, 60)"></button>
<input id="pw" type="password" value="s3cret-value" style="position:fixed;left:100px;top:240px">
</body>`)
	}))
	t.Cleanup(site.Close)

	base, chromeLog := startTestChrome(t, chrome, nil,
		"--headless=new",
		"--no-sandbox", "--disable-gpu", "--disable-dev-shm-usage",
		"--no-first-run", "--no-default-browser-check", "--disable-extensions",
		"--window-size=1000,700",
		"--force-device-scale-factor=2",
		site.URL+"/inbox",
	)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	state, err := os.MkdirTemp("/tmp", "s23-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(state) })
	errc := make(chan error, 1)
	go func() {
		errc <- StartContext(ctx, Options{
			API: ts.URL, Token: token, StateDir: state,
			Debounce: 150 * time.Millisecond, Settle: 0, Scale: 1,
			CDP: base, RunName: "headless-cdp",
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
	waitLogOrErr(t, &logs, "cdp input: armed", errc)

	// 1. Initial page load captures a timer frame automatically without X11 or clicks.
	waitFrames(t, ts.URL, token, runID, func(frames []contract.Frame) bool {
		for _, f := range frames {
			if f.Trigger == contract.TriggerTimer && strings.HasSuffix(f.URL, "/inbox") {
				return true
			}
		}
		return false
	}, &logs, chromeLog)

	// 2. Click the red button; verify Retina 2x screenshot dimensions and exact pixel hit.
	ws := pageSocket(t, base)
	clickAt(t, ws, "go")

	frames := waitFrames(t, ts.URL, token, runID, func(frames []contract.Frame) bool {
		hasClick := len(onlyClicks(frames)) >= 1
		hasSent := false
		for _, f := range frames {
			if strings.HasSuffix(f.URL, "/sent") {
				hasSent = true
			}
		}
		return hasClick && hasSent
	}, &logs, chromeLog)

	clicks := onlyClicks(frames)
	got := clicks[0]
	if !strings.HasSuffix(got.URL, "/inbox") || got.WindowTitle != "Headless Inbox" || got.App != "Chrome" {
		t.Fatalf("click meta url=%q title=%q app=%q", got.URL, got.WindowTitle, got.App)
	}
	if got.Element == nil || got.Element.Tag != "button" || got.Element.Name != "Send message" {
		t.Fatalf("click element %+v", got.Element)
	}
	if got.Monitor == nil || got.Monitor.Name != "CDP" || got.Monitor.W != 2000 {
		t.Fatalf("click monitor %+v", got.Monitor)
	}
	if bytes.Contains(mustJSON(t, frames), []byte("s3cret-value")) {
		t.Fatal("password value was stored")
	}

	rawPNG := fetchFramePNG(t, ts.URL, token, runID, got.Seq)
	img, err := png.Decode(bytes.NewReader(rawPNG))
	if err != nil {
		t.Fatalf("decode uploaded png: %v", err)
	}
	if img.Bounds().Dx() != got.Monitor.W || img.Bounds().Dy() != got.Monitor.H {
		t.Fatalf("png bounds %v vs monitor %+v", img.Bounds(), got.Monitor)
	}
	r, g, b, _ := img.At(got.X, got.Y).RGBA()
	if r>>8 < 180 || g>>8 > 60 || b>>8 > 60 {
		t.Fatalf("click marker (%d,%d) did not land on red button: rgb=(%d,%d,%d)", got.X, got.Y, r>>8, g>>8, b>>8)
	}

	// 3. Key press on /sent and clean finalize on cancel.
	wsSent := pageSocket(t, base)
	pressKey(t, wsSent)
	cancel()
	select {
	case err := <-errc:
		if err != nil {
			t.Fatalf("StartContext returned error: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("StartContext did not exit after cancel")
	}

	finalFrames := fetchFrames(t, ts.URL, token, runID)
	if categoryCount(finalFrames, contract.KeyEscape) != 1 {
		t.Fatalf("expected flushed escape key frame on finalize, got %#v", finalFrames)
	}
}

func fetchFramePNG(t *testing.T, base, token, runID string, seq int) []byte {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, base+"/runs/"+runID+"/frames/"+strconv.Itoa(seq), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET frame %d: %d %s", seq, resp.StatusCode, body)
	}
	return body
}

func waitLogOrErr(t *testing.T, logs *syncBuffer, needle string, errc <-chan error) {
	t.Helper()
	deadline := time.Now().Add(12 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(logs.String(), needle) {
			return
		}
		select {
		case err := <-errc:
			t.Fatalf("daemon exited early while waiting for %q: %v\n%s", needle, err, logs.String())
		default:
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("log missing %q\n%s", needle, logs.String())
}

func TestHelperHeadlessDaemon(t *testing.T) {
	if os.Getenv("STEP23_HELPER_DAEMON") != "1" {
		return
	}
	err := Start(Options{
		API:      os.Getenv("STEP23_HELPER_API"),
		Token:    os.Getenv("STEP23_HELPER_TOKEN"),
		StateDir: os.Getenv("STEP23_HELPER_STATE"),
		CDP:      "http://127.0.0.1:1",
		Headless: true,
		Debounce: 100 * time.Millisecond,
	})
	if err != nil {
		os.Exit(2)
	}
	os.Exit(0)
}

func TestStopSignalsHeadlessSubprocess(t *testing.T) {
	dir := t.TempDir()
	token := "headless-stop-token-0123456789abcdef"
	media := "0123456789abcdef0123456789abcdef"
	srv, err := api.New(api.Config{
		Token: token, MediaKey: media, Storage: "local", LocalDir: dir, OwnerEmail: "owner@example.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	state, err := os.MkdirTemp("/tmp", "s23s-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(state) })

	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperHeadlessDaemon$")
	cmd.Env = append(os.Environ(),
		"STEP23_HELPER_DAEMON=1",
		"STEP23_HELPER_API="+ts.URL,
		"STEP23_HELPER_TOKEN="+token,
		"STEP23_HELPER_STATE="+state,
	)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	})

	runID := waitStatusRun(t, state)
	if err := SendNote(state, "headless note"); err != nil {
		t.Fatalf("SendNote: %v", err)
	}
	if err := Stop(state); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("daemon exit: %v", err)
	}

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/runs/"+runID, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var man contract.Manifest
	if err := json.NewDecoder(resp.Body).Decode(&man); err != nil {
		t.Fatal(err)
	}
	if !man.Finalized {
		t.Fatal("run was not finalized on Stop")
	}
}
