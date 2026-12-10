package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestStepPlayerInChrome(t *testing.T) {
	requireChrome(t)
	dir := t.TempDir()
	srv, err := New(Config{Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: dir, OwnerEmail: testOwner, Team: testMember, GoogleClient: "test-client.apps.googleusercontent.com"})
	if err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	srv.beforeAnnotation = func() {
		once.Do(func() { time.Sleep(400 * time.Millisecond) })
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })
	run := createRun(t, ts, 200, 100, 1)
	png := tinyPNG(t)
	for i, trig := range []string{contract.TriggerClick, contract.TriggerKey} {
		seq := i + 1
		up := postFrame(t, ts, run.RunID, contract.Frame{
			Seq: seq, Trigger: trig, Ts: time.Now().Add(time.Duration(i) * 200 * time.Millisecond).UTC().Format(time.RFC3339Nano),
			X: 40, Y: 30, WindowTitle: "Alpha", App: "Google-chrome/chrome",
			URL: "http://127.0.0.1/page", Button: intPtr(1),
		}, false)
		putPNG(t, up.UploadURL, png)
	}
	res := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/share", "{}")
	var share contract.ShareResponse
	if err := json.NewDecoder(res.Body).Decode(&share); err != nil {
		t.Fatal(err)
	}
	res.Body.Close()

	sparse := createRun(t, ts, 200, 100, 1)
	for i, trig := range []string{contract.TriggerKey, contract.TriggerClick, contract.TriggerKey} {
		seq := i + 1
		f := contract.Frame{
			Seq: seq, Trigger: trig, Ts: time.Now().Add(time.Duration(i) * time.Second).UTC().Format(time.RFC3339Nano),
			X: 8, Y: 8, WindowTitle: "Sparse", App: "app",
		}
		if trig == contract.TriggerClick {
			f.URL = "http://127.0.0.1/clicked"
			f.Button = intPtr(1)
		}
		up := postFrame(t, ts, sparse.RunID, f, false)
		putPNG(t, up.UploadURL, png)
	}
	sparseRes := authed(t, ts, http.MethodPost, "/runs/"+sparse.RunID+"/share", "{}")
	var sparseShare contract.ShareResponse
	if err := json.NewDecoder(sparseRes.Body).Decode(&sparseShare); err != nil {
		t.Fatal(err)
	}
	sparseRes.Body.Close()

	port, ws, logBuf := launchChrome(t)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + share.ShareID})
	time.Sleep(300 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.getElementById('play') !== null`)
	masked := evalJS(t, ws, `(function(){
      function sl(id){ var el = document.getElementById(id); return el ? (el.getAttribute('data-sl') || '') : ''; }
      return JSON.stringify({
        stage: document.querySelector('.stage').getAttribute('data-sl') || '',
        frame: sl('frame'), ink: sl('ink'), meta: sl('meta'),
        agentNote: sl('agent-note-card'), thread: sl('thread'), pinlist: sl('pinlist'),
        threadtext: sl('threadtext'), steplink: sl('steplink'), scrub: sl('scrub'),
        pintext: sl('composer-text'),
        identified: window.__step23SmartlookIdentified || '',
        hasTextTool: !!document.querySelector('[data-tool="text"]') || !!document.getElementById('notetext'),
        snippet: document.documentElement.innerHTML.indexOf('web-sdk.smartlook.com/recorder.js') > -1
      });
    })()`)
	var mask struct {
		Stage, Frame, Ink, Meta, AgentNote, Thread, Pinlist string
		Threadtext, Steplink, Scrub, Pintext, Identified    string
		HasTextTool, Snippet                                bool
	}
	if err := json.Unmarshal([]byte(masked), &mask); err != nil {
		t.Fatalf("mask attrs %s", masked)
	}
	if mask.Stage != "" || mask.Frame != "" || mask.Ink != "" || mask.Meta != "" || !mask.Snippet || mask.HasTextTool || mask.Identified != testOwner {
		t.Fatalf("smartlook player state %+v", mask)
	}
	for _, got := range []string{mask.AgentNote, mask.Thread, mask.Pinlist, mask.Threadtext, mask.Steplink, mask.Scrub, mask.Pintext} {
		if got != "" {
			t.Fatalf("unexpected data-sl PII masking %+v", mask)
		}
	}
	waitJS(t, ws, `window.smartlook && window.smartlook.isRecorderScriptLoaded === true`)
	urlRow := evalJS(t, ws, `(function(){
      var chips = document.getElementById('chips');
      var btn = chips.querySelector('button.link');
      return JSON.stringify({
        text: chips.innerText.indexOf('http://127.0.0.1/page') >= 0,
        button: !!btn && !btn.hasAttribute('data-sl') && btn.getAttribute('data-url') === 'http://127.0.0.1/page',
        anchor: !!chips.querySelector('a[href]')
      });
    })()`)
	var urlMeta struct {
		Text, Button, Anchor bool
	}
	if err := json.Unmarshal([]byte(urlRow), &urlMeta); err != nil || !urlMeta.Text || !urlMeta.Button || urlMeta.Anchor {
		t.Fatalf("metadata url control %s", urlRow)
	}
	setChromeWindow(t, port, ws, 390, 844)
	cdpCall(t, ws, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 390, "height": 844, "deviceScaleFactor": 1, "mobile": true,
		"screenWidth": 390, "screenHeight": 844,
	})
	evalJS(t, ws, `window.dispatchEvent(new Event('resize'))`)
	time.Sleep(150 * time.Millisecond)
	layout := evalJS(t, ws, `(function(){
      var meta = document.querySelector('meta[name=viewport]');
      var stageEl = document.querySelector('.stage');
      var stage = stageEl.getBoundingClientRect();
      var parent = stageEl.parentElement.getBoundingClientRect();
      var panel = document.getElementById('meta').getBoundingClientRect();
      return JSON.stringify({
        viewport: meta ? meta.content : '',
        stageW: Math.round(stage.width),
        parentW: Math.round(parent.width),
        metaBelow: panel.top >= stage.bottom - 1
      });
    })()`)
	var box struct {
		Viewport  string `json:"viewport"`
		StageW    int    `json:"stageW"`
		ParentW   int    `json:"parentW"`
		MetaBelow bool   `json:"metaBelow"`
	}
	if err := json.Unmarshal([]byte(layout), &box); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(box.Viewport, "width=device-width") || box.StageW < 300 || abs(box.StageW-box.ParentW) > 2 || !box.MetaBelow {
		t.Fatalf("layout at 390px %+v", box)
	}
	cdpCall(t, ws, "Emulation.clearDeviceMetricsOverride", map[string]any{})
	waitJS(t, ws, `window.__step && window.__step.opening === 1 && window.__step.index === 1 && window.__step.live === true && document.getElementById('play') && document.getElementById('play').textContent === 'Live'`)
	evalJS(t, ws, `window.__step.show(0);`)
	waitJS(t, ws, `document.getElementById('play') && document.getElementById('play').disabled === false && document.getElementById('play').textContent === 'Play'`)
	evalJS(t, ws, `document.getElementById('speed').value='4'; document.getElementById('play').click();`)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if evalJS(t, ws, `String(window.__step.index)`) == "1" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if evalJS(t, ws, `String(window.__step.index)`) != "1" {
		t.Fatalf("player did not advance: %s\n%s", evalJS(t, ws, `document.body.innerText.slice(0,200)`), logBuf.String())
	}
	evalJS(t, ws, `document.querySelector('[data-tool=pen]').click(); window.__step.pause(); window.__step.show(0);`)
	n := evalJS(t, ws, `(function(){
      var ink = document.getElementById('ink');
      var r = ink.getBoundingClientRect();
      function ev(type, x, y) {
        ink.dispatchEvent(new PointerEvent(type, {bubbles:true, clientX:x, clientY:y, pointerId:1, buttons: type==='pointerup'?0:1, pointerType:'mouse'}));
      }
      ev('pointerdown', r.left+8, r.top+8);
      ev('pointermove', r.left+40, r.top+24);
      ev('pointerup', r.left+40, r.top+24);
      return 'armed';
    })()`)
	if n != "armed" {
		t.Fatalf("draw setup %s", n)
	}
	waitJS(t, ws, `window.__step.strokes.length === 1`)
	if got := evalJS(t, ws, `(async function(){ await window.__step.saved; return 'saved'; })()`); got != "saved" {
		t.Fatalf("annotation save %s", got)
	}
	emptyNoteCheck := evalJS(t, ws, `JSON.stringify((function(){
      var card = document.getElementById('agent-note-card');
      var wasCollapsed = card && !card.open;
      var hasEditable = !!document.querySelector('#agent-note-card textarea, #agent-note-card input');
      document.getElementById('agent-note-summary').click();
      var emptyEl = document.getElementById('agent-note-empty');
      var emptyVis = !!(card.open && emptyEl && !emptyEl.hidden && getComputedStyle(emptyEl).display !== 'none');
      return {wasCollapsed: wasCollapsed, hasEditable: hasEditable, emptyVis: emptyVis, text: emptyEl ? emptyEl.innerText : ''};
    })())`)
	if !strings.Contains(emptyNoteCheck, `"wasCollapsed":true`) ||
		!strings.Contains(emptyNoteCheck, `"hasEditable":false`) ||
		!strings.Contains(emptyNoteCheck, `"emptyVis":true`) ||
		!strings.Contains(emptyNoteCheck, "daemon") ||
		!strings.Contains(emptyNoteCheck, "MCP") {
		t.Fatalf("expected collapsed read-only agent note box with daemon/MCP default text after expand, got %s", emptyNoteCheck)
	}
	noteRes := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/frames/1/note", `{"text":"verified checkout flow","origin":"daemon"}`)
	noteRes.Body.Close()
	if noteRes.StatusCode != http.StatusOK {
		t.Fatalf("post daemon note: %d", noteRes.StatusCode)
	}
	evalJS(t, ws, `location.reload()`)
	time.Sleep(300 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `window.__step && window.__step.strokes && window.__step.strokes.length === 1 && document.getElementById('agent-note-card').open && document.getElementById('agent-note-text').innerText === 'verified checkout flow'`)
	evalJS(t, ws, `window.__step.show(1)`)
	waitJS(t, ws, `!document.getElementById('agent-note-card').open`)
	evalJS(t, ws, `window.__step.show(0)`)
	waitJS(t, ws, `document.getElementById('agent-note-card').open`)

	setChromeWindow(t, port, ws, 1100, 800)
	time.Sleep(100 * time.Millisecond)
	edited := evalJS(t, ws, `(function(){
      var ink = document.getElementById('ink');
      function ev(type, x, y) {
        ink.dispatchEvent(new PointerEvent(type, {bubbles:true, clientX:x, clientY:y, pointerId:1, buttons: type==='pointerup'?0:1, pointerType:'mouse'}));
      }
      document.querySelector('[data-tool=rect]').click();
      var r = ink.getBoundingClientRect();
      ev('pointerdown', r.left + r.width*0.2, r.top + r.height*0.25);
      ev('pointermove', r.left + r.width*0.55, r.top + r.height*0.6);
      ev('pointerup', r.left + r.width*0.55, r.top + r.height*0.6);
      return 'drawn';
    })()`)
	if edited != "drawn" {
		t.Fatalf("rect %s", edited)
	}
	if got := evalJS(t, ws, `(async function(){ await window.__step.saved; return 'saved'; })()`); got != "saved" {
		t.Fatal(got)
	}
	moved := evalJS(t, ws, `(function(){
      document.querySelector('[data-tool=select]').click();
      var ink = document.getElementById('ink');
      var r = ink.getBoundingClientRect();
      var box = window.__step.box(1);
      var before = box.x;
      function ev(type, x, y) {
        ink.dispatchEvent(new PointerEvent(type, {bubbles:true, clientX:x, clientY:y, pointerId:1, buttons: type==='pointerup'?0:1, pointerType:'mouse'}));
      }
      var cx = r.left + (box.x + box.w/2) * r.width;
      var cy = r.top + (box.y + box.h/2) * r.height;
      ev('pointerdown', cx, cy);
      ev('pointermove', cx + r.width*0.12, cy + r.height*0.05);
      ev('pointerup', cx + r.width*0.12, cy + r.height*0.05);
      var after = window.__step.box(1);
      var hx = r.left + (after.x + after.w) * r.width;
      var hy = r.top + (after.y + after.h) * r.height;
      var w0 = after.w;
      ev('pointerdown', hx, hy);
      ev('pointermove', hx + r.width*0.08, hy + r.height*0.08);
      ev('pointerup', hx + r.width*0.08, hy + r.height*0.08);
      var sized = window.__step.box(1);
      return JSON.stringify({before: before, x: sized.x, w0: w0, w: sized.w});
    })()`)
	var geom struct {
		Before float64 `json:"before"`
		X      float64 `json:"x"`
		W0     float64 `json:"w0"`
		W      float64 `json:"w"`
	}
	if err := json.Unmarshal([]byte(moved), &geom); err != nil {
		t.Fatalf("geom %s", moved)
	}
	if geom.X <= geom.Before+0.05 || geom.W <= geom.W0+0.02 {
		t.Fatalf("drag/resize did not stick: %+v", geom)
	}
	if got := evalJS(t, ws, `(async function(){ await window.__step.saved; return 'saved'; })()`); got != "saved" {
		t.Fatal(got)
	}
	saveShot(t, ws, "step-selected.png")
	evalJS(t, ws, `(function(){
      document.querySelector('[data-tool=select]').click();
      var ink = document.getElementById('ink');
      var r = ink.getBoundingClientRect();
      ink.dispatchEvent(new PointerEvent('pointerdown', {bubbles:true, clientX:r.left+r.width*0.92, clientY:r.top+r.height*0.88, pointerId:1, buttons:1, pointerType:'mouse'}));
      var box = document.getElementById('composer-text');
      box.value = 'pinned note';
      box.dispatchEvent(new KeyboardEvent('keydown', {key:'Enter', bubbles:true}));
      document.getElementById('threadtext').value = 'step thread';
      document.getElementById('threadadd').click();
      return 'noted';
    })()`)
	waitJS(t, ws, `window.__step.pins.length === 1`)
	waitJS(t, ws, `(document.getElementById('thread').innerText || '').indexOf('step thread') >= 0`)
	if got := evalJS(t, ws, `(async function(){ await window.__step.saved; return 'saved'; })()`); got != "saved" {
		t.Fatal(got)
	}
	saveShot(t, ws, "step-pin.png")
	evalJS(t, ws, `location.reload()`)
	time.Sleep(300 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `window.__step && window.__step.pins && window.__step.pins.length === 1 && window.__step.pins[0].text === 'pinned note' && window.__step.pins[0].author === '`+testOwner+`' && window.__step.strokes.length === 2`)
	waitJS(t, ws, `(document.getElementById('thread').innerText || '').indexOf('step thread') >= 0`)
	evalJS(t, ws, `document.querySelector('[data-tool=select]').click(); window.__step.show(0);`)
	deleted := evalJS(t, ws, `(function(){
      var ink = document.getElementById('ink');
      var r = ink.getBoundingClientRect();
      var box = window.__step.box(window.__step.strokes.length - 1);
      var cx = r.left + (box.x + box.w/2) * r.width;
      var cy = r.top + (box.y + box.h/2) * r.height;
      ink.dispatchEvent(new PointerEvent('pointerdown', {bubbles:true, clientX:cx, clientY:cy, pointerId:1, buttons:1, pointerType:'mouse'}));
      ink.dispatchEvent(new PointerEvent('pointerup', {bubbles:true, clientX:cx, clientY:cy, pointerId:1, buttons:0, pointerType:'mouse'}));
      document.getElementById('delete').click();
      return String(window.__step.strokes.length);
    })()`)
	if deleted != "1" {
		t.Fatalf("delete left %s strokes", deleted)
	}
	if got := evalJS(t, ws, `(async function(){ await window.__step.saved; return 'saved'; })()`); got != "saved" {
		t.Fatal(got)
	}
	evalJS(t, ws, `location.reload()`)
	time.Sleep(300 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `window.__step && window.__step.strokes.length === 1 && window.__step.pins.length === 1`)

	evalJS(t, ws, `location.href = `+strconv.Quote(ts.URL+"/s/"+sparseShare.ShareID))
	time.Sleep(300 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `window.__step && window.__step.opening === 2 && window.__step.index === 2`)
	evalJS(t, ws, `window.__step.show(0)`)
	waitJS(t, ws, `window.__step.index === 0`)
}

func saveShot(t *testing.T, wsURL, name string) {
	t.Helper()
	if os.Getenv("STEP23_ARTIFACT_DIR") == "" && isCIEnv() {
		return
	}
	raw := cdpResult(t, wsURL, "Page.captureScreenshot", map[string]any{"format": "png"})
	var shot struct {
		Data string `json:"data"`
	}
	if err := json.Unmarshal(raw, &shot); err != nil || shot.Data == "" {
		t.Fatalf("screenshot %s: %s", name, raw)
	}
	buf, err := base64.StdEncoding.DecodeString(shot.Data)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(artifactPath(t, name), buf, 0o644); err != nil {
		t.Fatal(err)
	}
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

func setChromeWindow(t *testing.T, port int, pageWS string, width, height int) {
	t.Helper()
	resp, err := http.Get("http://127.0.0.1:" + strconv.Itoa(port) + "/json/version")
	if err != nil {
		t.Fatal(err)
	}
	var ver struct {
		WS string `json:"webSocketDebuggerUrl"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&ver); err != nil {
		resp.Body.Close()
		t.Fatal(err)
	}
	resp.Body.Close()
	targetID := pageWS[strings.LastIndex(pageWS, "/")+1:]
	raw := cdpResult(t, ver.WS, "Browser.getWindowForTarget", map[string]any{"targetId": targetID})
	var got struct {
		WindowID int `json:"windowId"`
	}
	if err := json.Unmarshal(raw, &got); err != nil || got.WindowID == 0 {
		t.Fatalf("window id: %s", raw)
	}
	cdpCall(t, ver.WS, "Browser.setWindowBounds", map[string]any{
		"windowId": got.WindowID,
		"bounds":   map[string]any{"width": width, "height": height, "windowState": "normal"},
	})
}

func cdpResult(t *testing.T, wsURL, method string, params any) json.RawMessage {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "")
	conn.SetReadLimit(16 << 20)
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

func cdpCall(t *testing.T, wsURL, method string, params any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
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
			ID    int             `json:"id"`
			Error json.RawMessage `json:"error"`
		}
		if json.Unmarshal(data, &msg) != nil || msg.ID != 1 {
			continue
		}
		if len(msg.Error) > 0 && string(msg.Error) != "null" {
			t.Fatalf("%s: %s", method, msg.Error)
		}
		return
	}
}

func TestCommandCardInChrome(t *testing.T) {
	requireChrome(t)
	dir := t.TempDir()
	srv, err := New(Config{Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: dir, OwnerEmail: testOwner, Team: testMember})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })
	run := createRun(t, ts, 200, 100, 1)
	up := postFrame(t, ts, run.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: "2026-06-01T00:00:00Z",
		X: 10, Y: 10, WindowTitle: "Alpha", App: "Terminal",
	}, false)
	putPNG(t, up.UploadURL, tinyPNG(t))
	caller, err := srv.accounts.ResolveKey(context.Background(), testToken)
	if err != nil {
		t.Fatal(err)
	}
	exitCode := 0
	duration := 1250
	if _, err := srv.accounts.RecordCommand(context.Background(), caller, tenant.CommandInput{
		RunID: run.RunID, Command: "go test ./internal/api", Cwd: "/src/23step", Shell: "bash",
		ExitCode: &exitCode, StartedAt: "2026-06-01T00:00:02Z", DurationMS: &duration,
	}); err != nil {
		t.Fatal(err)
	}
	res := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/share", `{"visibility":"public"}`)
	var share contract.ShareResponse
	if err := json.NewDecoder(res.Body).Decode(&share); err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if share.Visibility != "" && share.Visibility != contract.VisPublic && share.Visibility != contract.VisPrivate {
		t.Fatalf("share visibility %s", share.Visibility)
	}
	pub := sessionReq(t, http.MethodPatch, ts.URL+"/s/"+share.ShareID, `{"visibility":"public"}`, testOwner)
	pubBody, _ := io.ReadAll(pub.Body)
	pub.Body.Close()
	if pub.StatusCode != http.StatusOK {
		t.Fatalf("make public %d %s", pub.StatusCode, pubBody)
	}
	anon, err := http.Get(ts.URL + "/s/" + share.ShareID)
	if err != nil {
		t.Fatal(err)
	}
	anonBody, _ := io.ReadAll(anon.Body)
	anon.Body.Close()
	if anon.StatusCode != http.StatusOK || !strings.Contains(string(anonBody), `id="command"`) || !strings.Contains(string(anonBody), "go test ./internal/api") {
		n := len(anonBody)
		if n > 400 {
			n = 400
		}
		t.Fatalf("anonymous page %d %s", anon.StatusCode, anonBody[:n])
	}

	port, ws, logBuf := launchChrome(t)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + share.ShareID})
	time.Sleep(400 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!(window.__step && document.getElementById('command'))`)
	evalJS(t, ws, `window.__step.show(1)`)
	waitJS(t, ws, `(function(){ var el = document.getElementById('command'); var t = (el && el.textContent) || ''; return !el.hidden && t.indexOf('go test ./internal/api') >= 0 && t.indexOf('exit 0') >= 0; })()`)
	pen := evalJS(t, ws, `String(document.querySelector('[data-tool=pen]').disabled)`)
	if pen != "false" {
		t.Fatalf("expected pen to be enabled on a command card: %s", pen)
	}
	setChromeWindow(t, port, ws, 1280, 800)
	time.Sleep(150 * time.Millisecond)
	evalJS(t, ws, `(function(){
      document.querySelector('[data-tool=rect]').click();
      var ink = document.getElementById('ink');
      var r = ink.getBoundingClientRect();
      function ev(type, x, y) {
        ink.dispatchEvent(new PointerEvent(type, {bubbles:true, clientX:x, clientY:y, pointerId:1, buttons:type==='pointerup'?0:1, pointerType:'mouse'}));
      }
      ev('pointerdown', r.left + r.width*0.1, r.top + r.height*0.12);
      ev('pointermove', r.left + r.width*0.45, r.top + r.height*0.35);
      ev('pointerup', r.left + r.width*0.45, r.top + r.height*0.35);
      document.querySelector('[data-tool=pin]').click();
      ev('pointerdown', r.left + r.width*0.55, r.top + r.height*0.22);
      if (window.__step.pins.length !== 0 || !document.getElementById('composer').hidden) {
        throw new Error('unexpected coordinate pin composer on text frame');
      }
      var cmdSpan = document.querySelector('#command [data-trace-field="command"]') || document.getElementById('command');
      var range = document.createRange();
      range.selectNodeContents(cmdSpan);
      var sel = window.getSelection();
      sel.removeAllRanges();
      sel.addRange(range);
      cmdSpan.dispatchEvent(new MouseEvent('mouseup', {bubbles:true}));
      return 'selected';
    })()`)
	waitJS(t, ws, `!document.getElementById('text-sel-pop').hidden && !document.getElementById('text-sel-form').hidden`)
	evalJS(t, ws, `(function(){
      var box = document.getElementById('text-sel-input');
      box.value = 'check command exit status';
      box.dispatchEvent(new KeyboardEvent('keydown', {key:'Enter', bubbles:true}));
      return 'annotated';
    })()`)
	waitJS(t, ws, `window.__step.strokes.length === 1 && window.__step.pins.length === 1 && window.__step.pins[0].selected_text === 'go test ./internal/api' && document.querySelectorAll('#pinlist li[data-ann-kind]').length === 2`)
	if got := evalJS(t, ws, `(async function(){ await window.__step.saved; return 'saved'; })()`); got != "saved" {
		t.Fatal(got)
	}
	saveShot(t, ws, "command-desktop.png")
	setChromeWindow(t, port, ws, 390, 844)
	cdpCall(t, ws, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 390, "height": 844, "deviceScaleFactor": 1, "mobile": true,
		"screenWidth": 390, "screenHeight": 844,
	})
	time.Sleep(150 * time.Millisecond)
	saveShot(t, ws, "command-mobile.png")
	evalJS(t, ws, `location.reload()`)
	time.Sleep(300 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!window.__step`)
	evalJS(t, ws, `window.__step.show(1)`)
	waitJS(t, ws, `window.__step.strokes.length === 1 && window.__step.pins.length === 1 && window.__step.pins[0].text === 'check command exit status'`)
}

func isRegularFile(path string) bool {
	if path == "" {
		return false
	}
	st, err := os.Stat(path)
	if err != nil || st.IsDir() {
		return false
	}
	if st.Size() > 0 && st.Size() <= 4096 {
		if raw, rerr := os.ReadFile(path); rerr == nil && strings.HasPrefix(string(raw), "#!") {
			for _, line := range strings.Split(string(raw), "\n") {
				trimmed := strings.TrimSpace(line)
				if !strings.HasPrefix(trimmed, "exec ") {
					continue
				}
				rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "exec "))
				var target string
				if strings.HasPrefix(rest, `"`) {
					if end := strings.Index(rest[1:], `"`); end >= 0 {
						target = rest[1 : 1+end]
					}
				} else if strings.HasPrefix(rest, `'`) {
					if end := strings.Index(rest[1:], `'`); end >= 0 {
						target = rest[1 : 1+end]
					}
				} else if fields := strings.Fields(rest); len(fields) > 0 {
					target = fields[0]
				}
				if filepath.IsAbs(target) {
					tst, terr := os.Stat(target)
					if terr != nil || tst.IsDir() {
						return false
					}
				}
			}
		}
	}
	return true
}

func isHeadlessShellBin(bin string) bool {
	check := func(p string) bool {
		base := strings.ToLower(strings.TrimSuffix(filepath.Base(p), ".exe"))
		return base == "chrome-headless-shell" || base == "headless_shell"
	}
	if check(bin) {
		return true
	}
	if resolved, err := filepath.EvalSymlinks(bin); err == nil {
		return check(resolved)
	}
	return false
}

func compareVersionDesc(a, b string) int {
	split := func(s string) []string {
		var parts []string
		for i := 0; i < len(s); {
			j := i + 1
			isDig := s[i] >= '0' && s[i] <= '9'
			for j < len(s) && ((s[j] >= '0' && s[j] <= '9') == isDig) {
				j++
			}
			parts = append(parts, s[i:j])
			i = j
		}
		return parts
	}
	pa, pb := split(a), split(b)
	n := len(pa)
	if len(pb) > n {
		n = len(pb)
	}
	for i := 0; i < n; i++ {
		var sa, sb string
		if i < len(pa) {
			sa = pa[i]
		}
		if i < len(pb) {
			sb = pb[i]
		}
		if sa == sb {
			continue
		}
		na, erra := strconv.Atoi(sa)
		nb, errb := strconv.Atoi(sb)
		if erra == nil && errb == nil {
			if na != nb {
				if nb > na {
					return 1
				}
				return -1
			}
			continue
		}
		if sb > sa {
			return 1
		}
		return -1
	}
	return 0
}

func resolveHeadlessBin(bin string) string {
	// chrome-headless-shell loads icudtl.dat relative to argv[0]; resolve
	// symlinks so symlinked PATH entries invoke the real binary alongside its
	// bundle data files.
	if isHeadlessShellBin(bin) {
		if resolved, err := filepath.EvalSymlinks(bin); err == nil && isRegularFile(resolved) {
			return resolved
		}
	}
	return bin
}

func findMacHeadlessShell() string {
	if p, err := exec.LookPath("chrome-headless-shell"); err == nil && isRegularFile(p) {
		return resolveHeadlessBin(p)
	}
	home, _ := os.UserHomeDir()
	for _, dir := range []string{
		filepath.Join(home, ".local", "bin"),
		"/opt/homebrew/bin",
		"/usr/local/bin",
	} {
		cand := filepath.Join(dir, "chrome-headless-shell")
		if isRegularFile(cand) {
			return resolveHeadlessBin(cand)
		}
	}
	if home == "" {
		return ""
	}
	archOrder := []string{"x64", "arm64"}
	if runtime.GOARCH == "arm64" {
		archOrder = []string{"arm64", "x64"}
	}
	// Playwright caches (macOS Library/Caches + XDG ~/.cache).
	for _, pwRoot := range []string{
		filepath.Join(home, "Library", "Caches", "ms-playwright"),
		filepath.Join(home, ".cache", "ms-playwright"),
	} {
		entries, err := os.ReadDir(pwRoot)
		if err != nil {
			continue
		}
		var dirs []string
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), "chromium_headless_shell-") {
				dirs = append(dirs, e.Name())
			}
		}
		sort.Slice(dirs, func(i, j int) bool {
			return compareVersionDesc(dirs[i], dirs[j]) < 0
		})
		for _, d := range dirs {
			base := filepath.Join(pwRoot, d)
			for _, arch := range archOrder {
				cand := filepath.Join(base, "chrome-headless-shell-mac-"+arch, "chrome-headless-shell")
				if isRegularFile(cand) {
					return cand
				}
			}
			legacy := filepath.Join(base, "chrome-mac", "headless_shell")
			if isRegularFile(legacy) {
				return legacy
			}
		}
	}
	// Puppeteer cache (~/.cache/puppeteer/chrome-headless-shell/mac_*).
	pptrRoot := filepath.Join(home, ".cache", "puppeteer", "chrome-headless-shell")
	if entries, err := os.ReadDir(pptrRoot); err == nil {
		var dirs []string
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), "mac") {
				dirs = append(dirs, e.Name())
			}
		}
		wantArm := runtime.GOARCH == "arm64"
		sort.Slice(dirs, func(i, j int) bool {
			ai := strings.Contains(dirs[i], "arm") == wantArm
			aj := strings.Contains(dirs[j], "arm") == wantArm
			if ai != aj {
				return ai
			}
			return compareVersionDesc(dirs[i], dirs[j]) < 0
		})
		for _, d := range dirs {
			base := filepath.Join(pptrRoot, d)
			for _, arch := range archOrder {
				cand := filepath.Join(base, "chrome-headless-shell-mac-"+arch, "chrome-headless-shell")
				if isRegularFile(cand) {
					return cand
				}
			}
		}
	}
	return ""
}

func chromeHeadlessArgs(bin, goos string) []string {
	if isHeadlessShellBin(bin) {
		return nil
	}
	args := []string{"--headless=new"}
	if goos == "darwin" {
		args = append(args, "--window-position=-32000,-32000")
	}
	return args
}

func chromeBin() string {
	if envBin := strings.TrimSpace(os.Getenv("CHROME_BIN")); isRegularFile(envBin) {
		return resolveHeadlessBin(envBin)
	}
	// On macOS, prefer standalone chrome-headless-shell over Google Chrome.app
	// because full Chrome with --headless=new registers with AppKit/Dock and
	// briefly flashes a native window on screen.
	if runtime.GOOS == "darwin" {
		if shell := findMacHeadlessShell(); shell != "" {
			return shell
		}
	}
	for _, name := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser"} {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
	}
	for _, macPath := range []string{
		"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
		"/Applications/Chromium.app/Contents/MacOS/Chromium",
	} {
		if isRegularFile(macPath) {
			return macPath
		}
	}
	return ""
}

func chromeOptional() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("STEP23_CHROME_OPTIONAL"))) {
	case "1", "true", "yes":
		return true
	default:
		return false
	}
}

func requireChrome(t *testing.T) string {
	t.Helper()
	if bin := chromeBin(); bin != "" {
		return bin
	}
	if chromeOptional() {
		t.Skip("google-chrome or chromium is not installed")
	}
	t.Fatal("google-chrome or chromium is not installed; set STEP23_CHROME_OPTIONAL=1 to skip browser tests")
	return ""
}

type chromeLog struct {
	mu sync.Mutex
	b  strings.Builder
}

func (c *chromeLog) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.b.Write(p)
}

func (c *chromeLog) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.b.String()
}

var (
	chromeSemOnce sync.Once
	chromeSem     chan struct{}
	chromeHoldMu  sync.Mutex
	chromeHeldBy  = map[string]bool{}
	activeChromes atomic.Int32
)

func isCIEnv() bool {
	return os.Getenv("CI") != "" || os.Getenv("GITHUB_ACTIONS") != ""
}

func acquireChromeSlot(t *testing.T) {
	t.Helper()
	chromeSemOnce.Do(func() {
		limit := 3
		if v := strings.TrimSpace(os.Getenv("STEP23_CHROME_PARALLEL")); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n >= 1 && n <= 16 {
				limit = n
			}
		}
		chromeSem = make(chan struct{}, limit)
	})
	rootName := strings.SplitN(t.Name(), "/", 2)[0]
	chromeHoldMu.Lock()
	already := chromeHeldBy[rootName]
	chromeHoldMu.Unlock()
	if already {
		return
	}
	chromeSem <- struct{}{}
	chromeHoldMu.Lock()
	chromeHeldBy[rootName] = true
	chromeHoldMu.Unlock()
	activeChromes.Add(1)
	t.Cleanup(func() {
		chromeHoldMu.Lock()
		delete(chromeHeldBy, rootName)
		chromeHoldMu.Unlock()
		activeChromes.Add(-1)
		<-chromeSem
	})
}

func hasExplicitDebugPort(args []string) bool {
	for _, a := range args {
		if a == "--remote-debugging-port" || strings.HasPrefix(a, "--remote-debugging-port=") {
			return true
		}
	}
	return false
}

// stripDefault9222 removes --remote-debugging-port=9222 (and adjacent loopback address)
// so CI and parallel browser tests bind an ephemeral port 0 instead of contending on 9222.
// Explicit non-9222 debug ports (used by CDP-capture tests) are preserved verbatim.
func stripDefault9222(args []string) ([]string, bool) {
	stripped := false
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--remote-debugging-port=9222" {
			stripped = true
			continue
		}
		if a == "--remote-debugging-port" && i+1 < len(args) && args[i+1] == "9222" {
			stripped = true
			i++
			continue
		}
		out = append(out, a)
	}
	return out, stripped
}

// launchChrome starts headless Chrome with its own user-data-dir. Outside CI when
// running a single browser test without an explicit --remote-debugging-port flag,
// it exposes 127.0.0.1:9222 whenever free (falling back to port 0 if busy) so the
// background 23step daemon attaches automatically. In CI or concurrent runs, it
// uses an ephemeral port 0 and bounds total simultaneous Chrome processes.
func launchChrome(t *testing.T, extra ...string) (int, string, *chromeLog) {
	t.Helper()
	bin := requireChrome(t)
	acquireChromeSlot(t)
	ci := isCIEnv()
	baseExtra := append([]string(nil), extra...)
	if ci {
		baseExtra, _ = stripDefault9222(baseExtra)
	}
	autoLoopback := false
	effectiveExtra := append([]string(nil), baseExtra...)
	if !ci && activeChromes.Load() == 1 && !hasExplicitDebugPort(effectiveExtra) {
		if lb := devToolsLoopbackArgs(); len(lb) > 0 {
			effectiveExtra = append(effectiveExtra, lb...)
			autoLoopback = true
		}
	}
	startOnce := func(extraArgs []string) (int, string, *chromeLog, error) {
		dir, err := os.MkdirTemp("/tmp", "s23b-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
		logBuf := &chromeLog{}
		args := append(chromeHeadlessArgs(bin, runtime.GOOS),
			"--no-sandbox", "--disable-gpu", "--disable-dev-shm-usage",
			"--remote-debugging-port=0",
			"--remote-allow-origins=*",
			"--window-size=1280,900",
			"--user-data-dir="+dir,
		)
		args = append(args, extraArgs...)
		args = append(args, "about:blank")
		cmd := exec.Command(bin, args...)
		cmd.Stdout = io.Discard
		cmd.Stderr = logBuf
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := cmd.Start(); err != nil {
			return 0, "", logBuf, err
		}
		disarmWatchdog := startChromeParentWatchdog(cmd.Process.Pid, dir)
		stopChrome := sync.OnceFunc(func() {
			disarmWatchdog()
			if cmd.Process == nil {
				return
			}
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			_, _ = cmd.Process.Wait()
		})
		var readyAt time.Time
		var boundPort int
		t.Cleanup(func() {
			if !ci && boundPort == 9222 && !readyAt.IsZero() {
				if wait := 900*time.Millisecond - time.Since(readyAt); wait > 0 {
					time.Sleep(wait)
				}
			}
			stopChrome()
		})
		port, ws, err := awaitDevTools(cmd, dir, logBuf, 30*time.Second)
		if err != nil {
			stopChrome()
			return 0, "", logBuf, err
		}
		boundPort = port
		readyAt = time.Now()
		return port, ws, logBuf, nil
	}
	port, ws, logBuf, err := startOnce(effectiveExtra)
	if err != nil {
		if autoLoopback {
			port, ws, logBuf, err = startOnce(baseExtra)
		} else if stripped, had9222 := stripDefault9222(effectiveExtra); had9222 {
			port, ws, logBuf, err = startOnce(stripped)
		}
	}
	if err != nil {
		chromeStartFailed(t, err, logBuf)
	}
	return port, ws, logBuf
}

// startChromeParentWatchdog spawns a tiny sleeping /bin/sh process reading from
// an anonymous pipe whose write end stays open only inside this test process
// (O_CLOEXEC). If `go test` crashes, receives SIGKILL, or aborts with
// `panic: test timed out` (skipping t.Cleanup), the kernel closes the pipe and
// the watchdog immediately kills the detached Chrome process group (after
// verifying its command line still matches userDataDir to avoid PID-reuse
// hazards) and removes the /tmp/s23b-* profile directory.
func startChromeParentWatchdog(chromePID int, userDataDir string) func() {
	disarm, _, _ := startChromeParentWatchdogWithPipe(chromePID, userDataDir)
	return disarm
}

func startChromeParentWatchdogWithPipe(chromePID int, userDataDir string) (disarm func(), closeWrite func(), watchdogPID int) {
	noop := func() {}
	if runtime.GOOS == "windows" || chromePID <= 1 || userDataDir == "" {
		return noop, noop, 0
	}
	pr, pw, err := os.Pipe()
	if err != nil {
		return noop, noop, 0
	}
	const script = `IFS= read -r _ || true
if ps -o args= -p "$1" 2>/dev/null | grep -Fq -- "$2"; then
  kill -KILL -"$1" "$1" 2>/dev/null || kill -KILL "$1" 2>/dev/null || true
fi
case "$2" in
  /tmp/s23b-*|/private/tmp/s23b-*) rm -rf -- "$2" 2>/dev/null || true ;;
esac`
	w := exec.Command("/bin/sh", "-c", script, "s23-chrome-watchdog", strconv.Itoa(chromePID), userDataDir)
	w.Stdin = pr
	w.Stdout = io.Discard
	w.Stderr = io.Discard
	w.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := w.Start(); err != nil {
		_ = pr.Close()
		_ = pw.Close()
		return noop, noop, 0
	}
	_ = pr.Close()
	wpid := w.Process.Pid
	closeOnce := sync.OnceFunc(func() {
		_ = pw.Close()
	})
	// Stop and reap the watchdog BEFORE closing pw so normal t.Cleanup never
	// races against PID recycling after cmd.Process.Wait().
	disarmOnce := sync.OnceFunc(func() {
		_ = syscall.Kill(-wpid, syscall.SIGKILL)
		_ = w.Wait()
		closeOnce()
	})
	return disarmOnce, closeOnce, wpid
}

func chromeStartFailed(t *testing.T, err error, logBuf *chromeLog) {
	t.Helper()
	msg := fmt.Sprintf("chrome did not start: %v\n%s", err, logBuf.String())
	if chromeOptional() {
		t.Skip(msg)
	}
	t.Fatal(msg)
}

func awaitDevTools(cmd *exec.Cmd, dir string, logBuf *chromeLog, limit time.Duration) (int, string, error) {
	deadline := time.Now().Add(limit)
	delay := 50 * time.Millisecond
	var last error
	for {
		if port := devToolsPort(dir, logBuf.String()); port > 0 {
			ws, err := fetchPage(port)
			if err == nil {
				return port, ws, nil
			}
			last = err
		}
		if cmd.Process == nil || cmd.Process.Signal(syscall.Signal(0)) != nil {
			if last == nil {
				last = errors.New("process exited")
			}
			return 0, "", fmt.Errorf("chrome exited before devtools was ready: %w", last)
		}
		if time.Now().After(deadline) {
			if last == nil {
				last = errors.New("timed out waiting for DevToolsActivePort")
			}
			return 0, "", last
		}
		time.Sleep(delay)
		if delay < time.Second {
			delay *= 2
		}
	}
}

func devToolsPort(dir, log string) int {
	if b, err := os.ReadFile(filepath.Join(dir, "DevToolsActivePort")); err == nil {
		line := strings.TrimSpace(strings.SplitN(string(b), "\n", 2)[0])
		if n, err := strconv.Atoi(line); err == nil && n > 0 && n < 65536 {
			return n
		}
	}
	const mark = "DevTools listening on "
	if i := strings.LastIndex(log, mark); i >= 0 {
		rest := strings.TrimSpace(log[i+len(mark):])
		if field := strings.Fields(rest); len(field) > 0 {
			if n := portFromDevToolsURL(field[0]); n > 0 {
				return n
			}
		}
	}
	return 0
}

func portFromDevToolsURL(raw string) int {
	rest := raw
	if i := strings.Index(rest, "://"); i >= 0 {
		rest = rest[i+3:]
	}
	if strings.HasPrefix(rest, "[") {
		if j := strings.Index(rest, "]:"); j >= 0 {
			n, err := strconv.Atoi(strings.SplitN(rest[j+2:], "/", 2)[0])
			if err == nil && n > 0 && n < 65536 {
				return n
			}
		}
		return 0
	}
	host := strings.SplitN(rest, "/", 2)[0]
	if i := strings.LastIndex(host, ":"); i >= 0 {
		n, err := strconv.Atoi(host[i+1:])
		if err == nil && n > 0 && n < 65536 {
			return n
		}
	}
	return 0
}

func fetchPage(port int) (string, error) {
	resp, err := http.Get("http://127.0.0.1:" + strconv.Itoa(port) + "/json")
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var pages []struct {
		Type                 string `json:"type"`
		WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&pages); err != nil {
		return "", err
	}
	for _, p := range pages {
		if p.Type == "page" && p.WebSocketDebuggerURL != "" {
			return p.WebSocketDebuggerURL, nil
		}
	}
	return "", errors.New("no page target")
}

func waitPage(t *testing.T, port int, logBuf interface{ String() string }) string {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	delay := 50 * time.Millisecond
	var last error
	for time.Now().Before(deadline) {
		ws, err := fetchPage(port)
		if err == nil {
			return ws
		}
		last = err
		time.Sleep(delay)
		if delay < time.Second {
			delay *= 2
		}
	}
	t.Fatalf("chrome page not ready: %v\n%s", last, logBuf.String())
	return ""
}

func waitJS(t *testing.T, wsURL, expr string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	var last string
	for time.Now().Before(deadline) {
		got, err := evalRaw(wsURL, expr)
		if err == nil && got == "true" {
			return
		}
		if err != nil {
			last = err.Error()
		} else {
			last = got
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s, last %s", expr, last)
}

func evalJS(t *testing.T, wsURL, expr string) string {
	t.Helper()
	got, err := evalRaw(wsURL, expr)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func evalRaw(wsURL, expr string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		return "", err
	}
	defer conn.Close(websocket.StatusNormalClosure, "")
	payload, _ := json.Marshal(map[string]any{
		"id": 1, "method": "Runtime.evaluate",
		"params": map[string]any{"expression": expr, "returnByValue": true, "awaitPromise": true},
	})
	if err := conn.Write(ctx, websocket.MessageText, payload); err != nil {
		return "", err
	}
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			return "", err
		}
		var msg struct {
			ID     int `json:"id"`
			Result struct {
				Result struct {
					Value json.RawMessage `json:"value"`
				} `json:"result"`
				ExceptionDetails json.RawMessage `json:"exceptionDetails"`
			} `json:"result"`
		}
		if json.Unmarshal(data, &msg) != nil || msg.ID != 1 {
			continue
		}
		if len(msg.Result.ExceptionDetails) > 0 && string(msg.Result.ExceptionDetails) != "null" {
			return "", errors.New(string(msg.Result.ExceptionDetails))
		}
		var s string
		if err := json.Unmarshal(msg.Result.Result.Value, &s); err == nil {
			return s, nil
		}
		var b bool
		if err := json.Unmarshal(msg.Result.Result.Value, &b); err == nil {
			if b {
				return "true", nil
			}
			return "false", nil
		}
		return strings.TrimSpace(string(msg.Result.Result.Value)), nil
	}
}

func TestChromeHeadlessArgs(t *testing.T) {
	if !isHeadlessShellBin("/tmp/chrome-headless-shell") {
		t.Fatal("expected chrome-headless-shell to be recognized")
	}
	if !isHeadlessShellBin("/tmp/chrome-mac/headless_shell") {
		t.Fatal("expected headless_shell to be recognized")
	}
	if isHeadlessShellBin("/Applications/Google Chrome.app/Contents/MacOS/Google Chrome") {
		t.Fatal("full Google Chrome should not be recognized as headless shell")
	}
	if got := chromeHeadlessArgs("/tmp/chrome-headless-shell", "darwin"); len(got) != 0 {
		t.Fatalf("chrome-headless-shell should not pass --headless=new, got %v", got)
	}
	gotMac := chromeHeadlessArgs("/Applications/Google Chrome.app/Contents/MacOS/Google Chrome", "darwin")
	if len(gotMac) != 2 || gotMac[0] != "--headless=new" || gotMac[1] != "--window-position=-32000,-32000" {
		t.Fatalf("macOS Google Chrome fallback args mismatch: %v", gotMac)
	}
	gotLinux := chromeHeadlessArgs("/usr/bin/google-chrome", "linux")
	if len(gotLinux) != 1 || gotLinux[0] != "--headless=new" {
		t.Fatalf("linux Google Chrome args mismatch: %v", gotLinux)
	}
	if compareVersionDesc("chromium_headless_shell-1228", "chromium_headless_shell-1187") >= 0 {
		t.Fatal("expected 1228 to sort ahead of 1187")
	}
	if compareVersionDesc("mac_arm-139.0.7258.138", "mac_arm-127.0.6533.88") >= 0 {
		t.Fatal("expected 139.x to sort ahead of 127.x")
	}
}

func TestChromeParentWatchdogReapsDetachedGroupOnEOF(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix-only watchdog test")
	}
	waitDead := func(pid int, limit time.Duration) bool {
		deadline := time.Now().Add(limit)
		for time.Now().Before(deadline) {
			if syscall.Kill(pid, 0) == syscall.ESRCH {
				return true
			}
			time.Sleep(25 * time.Millisecond)
		}
		return syscall.Kill(pid, 0) == syscall.ESRCH
	}

	// 1. Disarm stops the watchdog without disturbing the child or profile dir.
	dir1, err := os.MkdirTemp("/tmp", "s23b-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir1) })
	c1 := exec.Command("/bin/sh", "-c", "sleep 30; true", "fake-chrome", "--user-data-dir="+dir1)
	c1.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := c1.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(-c1.Process.Pid, syscall.SIGKILL)
		_ = c1.Wait()
	})
	disarm1, _, wpid1 := startChromeParentWatchdogWithPipe(c1.Process.Pid, dir1)
	if wpid1 <= 1 {
		t.Fatal("expected watchdog pid > 1")
	}
	disarm1()
	if !waitDead(wpid1, 2*time.Second) {
		t.Fatalf("watchdog %d still alive after disarm", wpid1)
	}
	if syscall.Kill(c1.Process.Pid, 0) != nil {
		t.Fatal("disarm unexpectedly killed target process")
	}
	if _, err := os.Stat(dir1); err != nil {
		t.Fatalf("disarm unexpectedly removed %s: %v", dir1, err)
	}

	// 2. Closing the write end (same as kernel EOF on SIGKILL / timeout panic)
	// kills the entire detached target process group and removes /tmp/s23b-*.
	dir2, err := os.MkdirTemp("/tmp", "s23b-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir2) })
	// "; true" prevents /bin/sh from tail-execing sleep and dropping argv,
	// and spawns a child process in the same PGID to exercise group killing.
	c2 := exec.Command("/bin/sh", "-c", "sleep 30; true", "fake-chrome", "--user-data-dir="+dir2)
	c2.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := c2.Start(); err != nil {
		t.Fatal(err)
	}
	c2Done := make(chan struct{})
	go func() {
		_ = c2.Wait()
		close(c2Done)
	}()
	t.Cleanup(func() {
		_ = syscall.Kill(-c2.Process.Pid, syscall.SIGKILL)
		<-c2Done
	})
	disarm2, closeWrite2, _ := startChromeParentWatchdogWithPipe(c2.Process.Pid, dir2)
	t.Cleanup(disarm2)
	time.Sleep(80 * time.Millisecond)
	closeWrite2()

	select {
	case <-c2Done:
	case <-time.After(3 * time.Second):
		t.Fatalf("detached target %d survived watchdog EOF", c2.Process.Pid)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(dir2); os.IsNotExist(err) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if _, err := os.Stat(dir2); !os.IsNotExist(err) {
		t.Fatalf("expected watchdog to remove %s, stat err=%v", dir2, err)
	}

	// 3. Watchdog must NOT kill an unrelated process whose args lack dir3 (PID reuse guard).
	dir3, err := os.MkdirTemp("/tmp", "s23b-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir3) })
	c3 := exec.Command("/bin/sh", "-c", "sleep 30", "unrelated-proc")
	c3.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := c3.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(-c3.Process.Pid, syscall.SIGKILL)
		_ = c3.Wait()
	})
	disarm3, closeWrite3, wpid3 := startChromeParentWatchdogWithPipe(c3.Process.Pid, dir3)
	t.Cleanup(disarm3)
	time.Sleep(80 * time.Millisecond)
	closeWrite3()
	// Wait for watchdog to finish checking and exit (profile dir removed).
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(dir3); os.IsNotExist(err) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	_ = wpid3
	if syscall.Kill(c3.Process.Pid, 0) != nil {
		t.Fatal("watchdog killed unrelated process without matching user-data-dir")
	}
}
