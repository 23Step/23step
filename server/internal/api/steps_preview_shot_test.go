package api

import (
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestStepsPreviewShots(t *testing.T) {
	t.Parallel()
	requireChrome(t)
	prefix := os.Getenv("STEP23_SHOT_PREFIX")
	if prefix == "" {
		prefix = "after-steps"
	}
	dir := t.TempDir()
	srv, err := New(Config{Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: dir, OwnerEmail: testOwner})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })
	run := createRun(t, ts, 640, 400, 1)
	up := postFrame(t, ts, run.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: "2026-11-01T00:00:00Z",
		X: 10, Y: 10, WindowTitle: "Inbox", App: "Mail",
	}, false)
	putPNG(t, up.UploadURL, previewColorPNG())
	shareRes := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/share", "{}")
	shareRes.Body.Close()

	port, ws, logBuf := launchChrome(t)
	setChromeWindow(t, port, ws, 1280, 900)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/steps"})
	time.Sleep(500 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.querySelector(".sheet-card")`)
	saveShot(t, ws, prefix+"-list.png")
	if evalJS(t, ws, `document.querySelector("dialog.preview, button.thumb, .pv-check, .frame-tile") ? "yes" : "no"`) != "no" {
		t.Fatal("the list still opens a single image or per-frame tiles")
	}
	evalJS(t, ws, `location.href = document.querySelector(".sheet-card").href`)
	time.Sleep(500 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `window.__step && window.__step.index === 0`)
	saveShot(t, ws, prefix+"-preview.png")
	if evalJS(t, ws, `document.querySelector('.steps a[href^="/s/"], a.brand') ? "yes" : "no"`) != "yes" {
		t.Fatal("step title is no longer a link")
	}
}

func previewColorPNG() []byte {
	img := image.NewNRGBA(image.Rect(0, 0, 640, 400))
	for y := 0; y < 400; y++ {
		for x := 0; x < 640; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: uint8(30 + x/8), G: uint8(70 + y/6), B: 140, A: 255})
		}
	}
	var buf bytesBuffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}

func TestMixedStepsCompactPreviewLayout(t *testing.T) {
	t.Parallel()
	requireChrome(t)
	dir := t.TempDir()
	srv, err := New(Config{Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: dir, OwnerEmail: testOwner})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	caller, err := srv.accounts.ResolveKey(context.Background(), testToken)
	if err != nil {
		t.Fatal(err)
	}
	baseTS := time.Date(2026, 11, 20, 18, 0, 0, 0, time.UTC)

	// Card 4 (oldest): screenshot only, no text traces.
	shotOnly := createRun(t, ts, 1280, 800, 1)
	upOnly := postFrame(t, ts, shotOnly.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: baseTS.Format(time.RFC3339),
		X: 100, Y: 120, WindowTitle: "Dashboard", App: "Chrome",
	}, true)
	putPNG(t, upOnly.UploadURL, gridLabeled(t, "Dashboard overview", 100, 120))
	authed(t, ts, http.MethodPost, "/runs/"+shotOnly.RunID+"/share", "{}").Body.Close()
	time.Sleep(15 * time.Millisecond)

	// Card 3: prompt + thought only (2 rows, no screenshot).
	twoRowRes := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1280,"screen_h":800,"scale":1,"prompt":"Should we stream incremental diffs or batch them per turn?"}`)
	var twoRow contract.CreateRunResponse
	if err := decodeJSON(t, twoRowRes, &twoRow); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertTraceEvents(context.Background(), caller, []tenant.TraceEvent{
		{ID: "ev-2r-thought", RunID: twoRow.RunID, Kind: "thought", Ts: baseTS.Add(2 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(2 * time.Second).Unix(), Text: "Comparing latency and payload overhead between per-event SSE frames and batched snapshots."},
	}); err != nil {
		t.Fatal(err)
	}
	authed(t, ts, http.MethodPost, "/runs/"+twoRow.RunID+"/finalize", `{}`).Body.Close()
	authed(t, ts, http.MethodPost, "/runs/"+twoRow.RunID+"/share", "{}").Body.Close()
	time.Sleep(15 * time.Millisecond)

	// Card 2: conversational step with prompt + thought + assistant_response (no screenshot).
	textRes := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1280,"screen_h":800,"scale":1,"prompt":"Ok, that is super cool. For the agent to poll for comments on each before hook, should it receive an image or text with positioning?"}`)
	var textRun contract.CreateRunResponse
	if err := decodeJSON(t, textRes, &textRun); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertTraceEvents(context.Background(), caller, []tenant.TraceEvent{
		{ID: "ev-tx-thought", RunID: textRun.RunID, Kind: "thought", Ts: baseTS.Add(5 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(5 * time.Second).Unix(), Text: "I'm thinking through how to approach this..."},
		{ID: "ev-tx-resp", RunID: textRun.RunID, Kind: "assistant_response", Ts: baseTS.Add(8 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(8 * time.Second).Unix(), Text: "Send structured text with normalized (x, y) coordinates and element context first, and attach a cropped image only when visual disambiguation is needed."},
	}); err != nil {
		t.Fatal(err)
	}
	authed(t, ts, http.MethodPost, "/runs/"+textRun.RunID+"/finalize", `{}`).Body.Close()
	authed(t, ts, http.MethodPost, "/runs/"+textRun.RunID+"/share", "{}").Body.Close()
	time.Sleep(15 * time.Millisecond)

	// Card 1 (newest): step with thought + screenshot + tool result.
	mixedRes := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1280,"screen_h":800,"scale":1,"run_name":"a773afb0-e35a-4b2a-8bf2-64aedbc66bc2"}`)
	var mixedRun contract.CreateRunResponse
	if err := decodeJSON(t, mixedRes, &mixedRun); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertTraceEvents(context.Background(), caller, []tenant.TraceEvent{
		{ID: "ev-mx-thought", RunID: mixedRun.RunID, Kind: "thought", Ts: baseTS.Add(10 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(10 * time.Second).Unix(), Text: "Applying the identified edits to 'step_html.go', incorporating HTML elements, state management, stage annotations, context views, preview modes, and screenshot functionalities within the file."},
		{ID: "ev-mx-tool", RunID: mixedRun.RunID, Kind: "tool_result", Ts: baseTS.Add(14 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(14 * time.Second).Unix(), ToolName: "read_file", Result: "Created At: 2026-11-20T18:10:28+01:00\nCompleted At: 2026-11-20T18:10:35+01:00\nShowing lines 1-120"},
	}); err != nil {
		t.Fatal(err)
	}
	upMixed := postFrame(t, ts, mixedRun.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: baseTS.Add(12 * time.Second).Format(time.RFC3339),
		X: 320, Y: 200, WindowTitle: "Sign in · 23step", App: "Chrome",
	}, true)
	putPNG(t, upMixed.UploadURL, gridLabeled(t, "Steps toolbar preview", 320, 200))
	authed(t, ts, http.MethodPost, "/runs/"+mixedRun.RunID+"/share", "{}").Body.Close()

	var extraArgs []string
	if ln, lerr := net.Listen("tcp", "127.0.0.1:9222"); lerr == nil {
		_ = ln.Close()
		extraArgs = append(extraArgs, "--remote-debugging-address=127.0.0.1", "--remote-debugging-port=9222")
	}
	port, ws, logBuf := launchChrome(t, extraArgs...)
	setChromeWindow(t, port, ws, 1360, 920)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/steps"})
	time.Sleep(500 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.querySelectorAll("li.step-card .preview-card").length === 4 && (function(){
		var imgs = document.querySelectorAll("li.step-card .preview-card img");
		if (imgs.length !== 2) return false;
		for (var i = 0; i < imgs.length; i++) {
			if (!imgs[i].complete || imgs[i].naturalWidth <= 0) return false;
		}
		return true;
	})()`)

	if shotPath := os.Getenv("STEP23_MIXED_SHOT_PATH"); shotPath != "" {
		saveVerifyShot(t, ws, shotPath)
	}
	time.Sleep(1000 * time.Millisecond)

	metricsRaw := evalJS(t, ws, `(function(){
		function pv(id) { return document.querySelector('li.step-card[data-run-id="' + id + '"] .preview-card'); }
		var cMixed = pv("`+mixedRun.RunID+`");
		var cText  = pv("`+textRun.RunID+`");
		var cTwo   = pv("`+twoRow.RunID+`");
		var cShot  = pv("`+shotOnly.RunID+`");
		var rows0 = cMixed.querySelector(".pv-rows").getBoundingClientRect();
		var shot0 = cMixed.querySelector(".pv-shot").getBoundingClientRect();
		var rMixed = cMixed.getBoundingClientRect();
		var rText  = cText.getBoundingClientRect();
		var rTwo   = cTwo.getBoundingClientRect();
		var rShot  = cShot.getBoundingClientRect();
		var shotOnlyRect = cShot.querySelector(".pv-shot").getBoundingClientRect();
		var respBadge = cText.querySelector(".pv-fallback .pv-badge");
		return JSON.stringify({
			sideBySide: shot0.left >= rows0.right - 2 && Math.abs(shot0.top - rows0.top) < 4,
			h0: rMixed.height,
			h1: rText.height,
			h2: rTwo.height,
			h3: rShot.height,
			shotOnlyFullWidth: shotOnlyRect.width >= rShot.width - 24,
			respBadge: respBadge ? respBadge.textContent.trim() : ""
		});
	})()`)
	var m struct {
		SideBySide        bool    `json:"sideBySide"`
		H0                float64 `json:"h0"`
		H1                float64 `json:"h1"`
		H2                float64 `json:"h2"`
		H3                float64 `json:"h3"`
		ShotOnlyFullWidth bool    `json:"shotOnlyFullWidth"`
		RespBadge         string  `json:"respBadge"`
	}
	if err := json.Unmarshal([]byte(metricsRaw), &m); err != nil {
		t.Fatal(err)
	}
	if !m.SideBySide {
		t.Fatalf("expected screenshot thumbnail beside text rows, got %+v", m)
	}
	if math.Abs(m.H0-m.H1) > 48 || math.Abs(m.H2-m.H3) > 48 {
		t.Fatalf("expected matched preview card heights across mixed rows, got %+v", m)
	}
	if !m.ShotOnlyFullWidth {
		t.Fatalf("expected screenshot-only card to span full preview width, got %+v", m)
	}
	if m.RespBadge != "RESPONSE" {
		t.Fatalf("expected RESPONSE fallback badge on conversational step, got %q", m.RespBadge)
	}
}
