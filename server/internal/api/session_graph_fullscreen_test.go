package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/23Step/23step/cli/pkg/contract"
)

func TestSessionRunsGraphMaxHeightAndFullscreen(t *testing.T) {
	t.Parallel()
	requireChrome(t)
	srv, err := New(Config{
		Token:        testToken,
		MediaKey:     testMediaKey,
		Storage:      "local",
		LocalDir:     t.TempDir(),
		OwnerEmail:   testOwner,
		Team:         testMember,
		GoogleClient: "test-client.apps.googleusercontent.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	const sessionID = "sess-graph-fs-1"
	t0 := time.Now().Add(-2 * time.Minute).UTC()

	var rootRun contract.CreateRunResponse
	if err := decodeJSON(t, authed(t, ts, http.MethodPost, "/runs", fmt.Sprintf(`{"screen_w":1280,"screen_h":800,"scale":1,"session_id":%q,"prompt":"Coordinate 13 parallel subagents to audit the platform"}`, sessionID)), &rootRun); err != nil {
		t.Fatal(err)
	}
	up := postFrame(t, ts, rootRun.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: t0.Format(time.RFC3339Nano),
		X: 200, Y: 160, App: "Chrome", WindowTitle: "Dashboard", URL: "http://127.0.0.1/dashboard",
	}, false)
	putPNG(t, up.UploadURL, gridLabeled(t, "Dashboard", 200, 160))

	// Create 13 parallel background subagents branching from rootRun so natural graph height > 900px.
	for i := 1; i <= 13; i++ {
		var sub contract.CreateRunResponse
		body := fmt.Sprintf(`{"screen_w":1280,"screen_h":800,"scale":1,"session_id":%q,"previous_step_id":%q,"is_background":true,"background_kind":"subagent","agent_name":"worker-%d","prompt":"Audit shard %d"}`, sessionID, rootRun.RunID, i, i)
		if err := decodeJSON(t, authed(t, ts, http.MethodPost, "/runs", body), &sub); err != nil {
			t.Fatal(err)
		}
		if i < 13 {
			fin := authed(t, ts, http.MethodPost, "/runs/"+sub.RunID+"/finalize", `{}`)
			readBody(t, fin)
		}
	}

	var rootShare contract.ShareResponse
	if err := decodeJSON(t, authed(t, ts, http.MethodPost, "/runs/"+rootRun.RunID+"/share", `{}`), &rootShare); err != nil {
		t.Fatal(err)
	}

	port, ws, logBuf := launchChrome(t, "--force-device-scale-factor=1")
	setChromeWindow(t, port, ws, 1280, 800)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + rootShare.ShareID})
	time.Sleep(400 * time.Millisecond)
	ws = waitPage(t, port, logBuf)

	waitJS(t, ws, `!!window.__step && document.getElementById("sessiongraph") && !document.getElementById("sessiongraph").hidden && document.querySelectorAll("#sessiongraph a.sg-node").length === 14`)

	// 1. Inline runs graph is capped by max-height so the player (#stage) remains visible on an 800px-tall screen,
	// and the dedicated #step-plugin-bar stays compact flush below the topbar (no stray .wrap vertical margins).
	inlineRaw := evalJS(t, ws, `(function(){
		var g = document.getElementById("sessiongraph");
		var gr = g.getBoundingClientRect();
		var st = document.getElementById("stage").getBoundingClientRect();
		var btn = document.getElementById("sessiongraph-fullscreen");
		var br = btn.getBoundingClientRect();
		var bar = document.getElementById("step-plugin-bar");
		var hdr = document.querySelector("header.topbar");
		var barR = (bar && !bar.hidden) ? bar.getBoundingClientRect() : null;
		var hdrR = hdr ? hdr.getBoundingClientRect() : null;
		return JSON.stringify({
			graphHeight: Math.round(gr.height),
			graphScrollHeight: g.scrollHeight,
			stageTop: Math.round(st.top),
			stageVisiblePx: Math.round(Math.min(800, st.bottom) - st.top),
			fsBtnVisible: !btn.hidden && br.width > 40 && br.height >= 20,
			pluginBarHeight: barR ? Math.round(barR.height) : 0,
			pluginBarGapAbove: (barR && hdrR) ? Math.round(barR.top - hdrR.bottom) : 0
		});
	})()`)
	var inline struct {
		GraphHeight       int  `json:"graphHeight"`
		GraphScrollHeight int  `json:"graphScrollHeight"`
		StageTop          int  `json:"stageTop"`
		StageVisiblePx    int  `json:"stageVisiblePx"`
		FsBtnVisible      bool `json:"fsBtnVisible"`
		PluginBarHeight   int  `json:"pluginBarHeight"`
		PluginBarGapAbove int  `json:"pluginBarGapAbove"`
	}
	if err := json.Unmarshal([]byte(inlineRaw), &inline); err != nil {
		t.Fatal(err)
	}
	if inline.GraphHeight > 200 || inline.GraphScrollHeight < 800 {
		t.Fatalf("expected inline #sessiongraph capped <= 200px with >800px scrollHeight, got %+v", inline)
	}
	if inline.PluginBarHeight > 60 || inline.PluginBarGapAbove > 2 {
		t.Fatalf("expected #step-plugin-bar compact <= 60px and flush under topbar, got %+v", inline)
	}
	if inline.StageTop >= 650 || inline.StageVisiblePx < 150 {
		t.Fatalf("expected #stage player to remain clearly visible on 1280x800 viewport, got %+v", inline)
	}
	if !inline.FsBtnVisible {
		t.Fatalf("expected #sessiongraph-fullscreen button visible, got %+v", inline)
	}

	// 2. Open fullscreen modal -> renders graph nodes, zoom controls, and minimap.
	evalJS(t, ws, `document.getElementById("sessiongraph-fullscreen").click(); "ok"`)
	waitJS(t, ws, `!document.getElementById("sessiongraph-modal").hidden && document.querySelectorAll("#sg-fs-sizer a.sg-node").length === 14 && document.querySelectorAll("#sg-fs-minimap-svg .sg-mm-node").length === 14 && !!document.querySelector("#sg-fs-minimap-svg .sg-mm-viewport")`)

	// 3. Scrolling around updates minimap viewport, and clicking minimap pans the fullscreen viewport.
	evalJS(t, ws, `document.getElementById("sg-fs-viewport").scrollTop = 0; "ok"`)
	waitJS(t, ws, `Number(document.querySelector("#sg-fs-minimap-svg .sg-mm-viewport").getAttribute("y")) === 0`)
	evalJS(t, ws, `(function(){
		var svg = document.getElementById("sg-fs-minimap-svg");
		var r = svg.getBoundingClientRect();
		svg.dispatchEvent(new MouseEvent("mousedown", {button: 0, clientX: r.left + r.width * 0.5, clientY: r.top + r.height * 0.9, bubbles: true}));
		window.dispatchEvent(new MouseEvent("mouseup", {button: 0, bubbles: true}));
		return "ok";
	})()`)
	waitJS(t, ws, `document.getElementById("sg-fs-viewport").scrollTop > 120 && Number(document.querySelector("#sg-fs-minimap-svg .sg-mm-viewport").getAttribute("y")) > 80`)

	// 4. Zoom out ("-" button) and Fit ("Fit" button) shrink scale and fit the full 14-node graph in viewport.
	evalJS(t, ws, `document.getElementById("sg-zoom-out").click(); document.getElementById("sg-zoom-out").click(); "ok"`)
	waitJS(t, ws, `document.getElementById("sg-zoom-reset").textContent === "70%"`)
	if zoomedOK := evalJS(t, ws, `String(Math.round(document.querySelector("#sg-fs-sizer a.sg-node").getBoundingClientRect().width) < 180)`); zoomedOK != "true" {
		t.Fatalf("expected zoomed-out node width < 180, got %s", evalJS(t, ws, `String(document.querySelector("#sg-fs-sizer a.sg-node").getBoundingClientRect().width)`))
	}

	evalJS(t, ws, `document.getElementById("sg-zoom-fit").click(); "ok"`)
	waitJS(t, ws, `(function(){
		var vp = document.getElementById("sg-fs-viewport");
		return vp.scrollHeight <= vp.clientHeight + 2 && vp.scrollWidth <= vp.clientWidth + 2;
	})()`)

	// 4b. Unmodified mouse wheel zooms in and out smoothly around the pointer instead of scrolling.
	evalJS(t, ws, `document.getElementById("sg-zoom-reset").click(); "ok"`)
	waitJS(t, ws, `document.getElementById("sg-zoom-reset").textContent === "100%"`)
	evalJS(t, ws, `document.getElementById("sg-fs-viewport").scrollTop = 100; "ok"`)

	// Real browser mouseWheel event (no Ctrl/Meta modifier) scrolling down zooms out.
	cdpCall(t, ws, "Input.dispatchMouseEvent", map[string]any{
		"type":   "mouseWheel",
		"x":      640,
		"y":      420,
		"deltaX": 0,
		"deltaY": 120,
	})
	waitJS(t, ws, `parseInt(document.getElementById("sg-zoom-reset").textContent, 10) < 95`)
	zoomAfterWheelOut := evalJS(t, ws, `document.getElementById("sg-zoom-reset").textContent`)
	if zoomAfterWheelOut != "84%" {
		t.Fatalf("expected wheel-down zoom to reach 84%%, got %s", zoomAfterWheelOut)
	}

	// Real browser mouseWheel scrolling up zooms back in, and another notch zooms above 100%.
	cdpCall(t, ws, "Input.dispatchMouseEvent", map[string]any{
		"type":   "mouseWheel",
		"x":      640,
		"y":      420,
		"deltaX": 0,
		"deltaY": -120,
	})
	waitJS(t, ws, `document.getElementById("sg-zoom-reset").textContent === "100%"`)
	cdpCall(t, ws, "Input.dispatchMouseEvent", map[string]any{
		"type":   "mouseWheel",
		"x":      640,
		"y":      420,
		"deltaX": 0,
		"deltaY": -120,
	})
	waitJS(t, ws, `parseInt(document.getElementById("sg-zoom-reset").textContent, 10) > 110`)

	// Small trackpad-style wheel increments accumulate smoothly without rounding back to the same percent,
	// and horizontal-only wheel events do not change zoom.
	smallWheelRes := evalJS(t, ws, `(function(){
		var vp = document.getElementById("sg-fs-viewport");
		var r = vp.getBoundingClientRect();
		document.getElementById("sg-zoom-reset").click();
		for (var i = 0; i < 10; i++) {
			vp.dispatchEvent(new WheelEvent("wheel", {deltaY: -6, clientX: r.left + 300, clientY: r.top + 200, bubbles: true, cancelable: true}));
		}
		var afterSmall = document.getElementById("sg-zoom-reset").textContent;
		var horizEv = new WheelEvent("wheel", {deltaX: 80, deltaY: 0, clientX: r.left + 300, clientY: r.top + 200, bubbles: true, cancelable: true});
		vp.dispatchEvent(horizEv);
		var afterHoriz = document.getElementById("sg-zoom-reset").textContent;
		return JSON.stringify({afterSmall: afterSmall, afterHoriz: afterHoriz, horizPrevented: horizEv.defaultPrevented});
	})()`)
	var smallWheel struct {
		AfterSmall     string `json:"afterSmall"`
		AfterHoriz     string `json:"afterHoriz"`
		HorizPrevented bool   `json:"horizPrevented"`
	}
	if err := json.Unmarshal([]byte(smallWheelRes), &smallWheel); err != nil {
		t.Fatal(err)
	}
	if smallWheel.AfterSmall != "109%" || smallWheel.AfterHoriz != "109%" || smallWheel.HorizPrevented {
		t.Fatalf("unexpected small/horizontal wheel behavior: %+v", smallWheel)
	}

	// 5. Escape closes fullscreen cleanly without leaving duplicate .sg-node elements.
	evalJS(t, ws, `document.dispatchEvent(new KeyboardEvent("keydown", {key: "Escape", bubbles: true, cancelable: true})); "ok"`)
	waitJS(t, ws, `document.getElementById("sessiongraph-modal").hidden === true && !document.body.classList.contains("is-sg-fullscreen") && document.querySelectorAll("a.sg-node").length === 14`)
}

func TestSessionRunsGraphFullscreenMobileAndSoftNav(t *testing.T) {
	t.Parallel()
	requireChrome(t)
	srv, err := New(Config{
		Token:        testToken,
		MediaKey:     testMediaKey,
		Storage:      "local",
		LocalDir:     t.TempDir(),
		OwnerEmail:   testOwner,
		Team:         testMember,
		GoogleClient: "test-client.apps.googleusercontent.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	const sessionID = "sess-graph-fs-mobile-1"
	t0 := time.Now().Add(-2 * time.Minute).UTC()

	var rootRun contract.CreateRunResponse
	if err := decodeJSON(t, authed(t, ts, http.MethodPost, "/runs", fmt.Sprintf(`{"screen_w":1280,"screen_h":800,"scale":1,"session_id":%q,"prompt":"Coordinate mobile fullscreen runs graph check"}`, sessionID)), &rootRun); err != nil {
		t.Fatal(err)
	}
	up := postFrame(t, ts, rootRun.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: t0.Format(time.RFC3339Nano),
		X: 200, Y: 160, App: "Chrome", WindowTitle: "Dashboard", URL: "http://127.0.0.1/dashboard",
	}, false)
	putPNG(t, up.UploadURL, gridLabeled(t, "Dashboard", 200, 160))

	var firstSubShare contract.ShareResponse
	for i := 1; i <= 13; i++ {
		var sub contract.CreateRunResponse
		body := fmt.Sprintf(`{"screen_w":1280,"screen_h":800,"scale":1,"session_id":%q,"previous_step_id":%q,"is_background":true,"background_kind":"subagent","agent_name":"worker-%d","prompt":"Mobile audit shard %d"}`, sessionID, rootRun.RunID, i, i)
		if err := decodeJSON(t, authed(t, ts, http.MethodPost, "/runs", body), &sub); err != nil {
			t.Fatal(err)
		}
		if i == 1 {
			if err := decodeJSON(t, authed(t, ts, http.MethodPost, "/runs/"+sub.RunID+"/share", `{}`), &firstSubShare); err != nil {
				t.Fatal(err)
			}
		}
		if i < 13 {
			fin := authed(t, ts, http.MethodPost, "/runs/"+sub.RunID+"/finalize", `{}`)
			readBody(t, fin)
		}
	}

	var rootShare contract.ShareResponse
	if err := decodeJSON(t, authed(t, ts, http.MethodPost, "/runs/"+rootRun.RunID+"/share", `{}`), &rootShare); err != nil {
		t.Fatal(err)
	}

	port, ws, logBuf := launchChrome(t, "--force-device-scale-factor=1")
	setChromeWindow(t, port, ws, 390, 844)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})

	// 1. Start on /app/runs and soft-navigate to /s/<rootShare> (no full page reload).
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/runs"})
	time.Sleep(400 * time.Millisecond)
	ws = waitPage(t, port, logBuf)

	// Keep a single persistent CDP session open so mobile device metrics (390x844)
	// and touch emulation remain active across the entire mobile test.
	mobileCtx, mobileCancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(mobileCancel)
	mobileConn, _, err := websocket.Dial(mobileCtx, ws, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mobileConn.Close(websocket.StatusNormalClosure, "") })
	mobileCmdID := 0
	mobileSend := func(method string, params any) {
		t.Helper()
		mobileCmdID++
		id := mobileCmdID
		payload, _ := json.Marshal(map[string]any{"id": id, "method": method, "params": params})
		if err := mobileConn.Write(mobileCtx, websocket.MessageText, payload); err != nil {
			t.Fatal(err)
		}
		for {
			_, data, err := mobileConn.Read(mobileCtx)
			if err != nil {
				t.Fatal(err)
			}
			var msg struct {
				ID    int             `json:"id"`
				Error json.RawMessage `json:"error"`
			}
			if json.Unmarshal(data, &msg) != nil || msg.ID != id {
				continue
			}
			if len(msg.Error) > 0 && string(msg.Error) != "null" {
				t.Fatalf("%s: %s", method, msg.Error)
			}
			return
		}
	}
	mobileSend("Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 390, "height": 844, "deviceScaleFactor": 2, "mobile": true,
		"screenWidth": 390, "screenHeight": 844,
	})
	mobileSend("Emulation.setTouchEmulationEnabled", map[string]any{
		"enabled": true, "maxTouchPoints": 5,
	})

	sendTouchSeq := func(steps []map[string]any) {
		t.Helper()
		for _, st := range steps {
			mobileSend("Input.dispatchTouchEvent", st)
		}
	}

	tapAt := func(x, y float64) {
		t.Helper()
		sendTouchSeq([]map[string]any{
			{
				"type": "touchStart",
				"touchPoints": []map[string]any{
					{"x": x, "y": y, "id": 1, "radiusX": 4, "radiusY": 4, "force": 1},
				},
			},
			{
				"type":        "touchEnd",
				"touchPoints": []map[string]any{},
			},
		})
	}

	waitJS(t, ws, `location.pathname === "/app/runs" && !!window.__step23SoftNav && !document.getElementById("sessiongraph-modal")`)
	evalJS(t, ws, `window.__mobileSoftMarker = "alive"; window.__step23SoftNav.navigate("/s/`+rootShare.ShareID+`"); "ok"`)
	waitJS(t, ws, `location.pathname === "/s/`+rootShare.ShareID+`" && window.__mobileSoftMarker === "alive" && !!window.__step && !!document.getElementById("sessiongraph-modal") && !document.getElementById("sessiongraph").hidden && document.querySelectorAll("#sessiongraph a.sg-node").length === 14`)

	// 2. Tap #sessiongraph-fullscreen with real touch input -> modal opens and fits cleanly in 390x844 viewport.
	btnCenterRaw := evalJS(t, ws, `(function(){
		var btn = document.getElementById("sessiongraph-fullscreen");
		btn.scrollIntoView({block: "center"});
		var r = btn.getBoundingClientRect();
		return JSON.stringify({x: r.left + r.width / 2, y: r.top + r.height / 2, w: Math.round(r.width), h: Math.round(r.height)});
	})()`)
	var btnCenter struct {
		X float64 `json:"x"`
		Y float64 `json:"y"`
		W int     `json:"w"`
		H int     `json:"h"`
	}
	if err := json.Unmarshal([]byte(btnCenterRaw), &btnCenter); err != nil {
		t.Fatal(err)
	}
	if btnCenter.H < 30 || btnCenter.W < 40 {
		t.Fatalf("expected touch-friendly #sessiongraph-fullscreen on mobile, got %+v", btnCenter)
	}
	tapAt(btnCenter.X, btnCenter.Y)
	waitJS(t, ws, `!document.getElementById("sessiongraph-modal").hidden && document.body.classList.contains("is-sg-fullscreen") && document.documentElement.classList.contains("is-sg-fullscreen") && document.querySelectorAll("#sg-fs-sizer a.sg-node").length === 14`)

	// 3. Verify mobile fullscreen header, controls, and compact minimap fit within 390x844 with zero horizontal overflow.
	layoutRaw := evalJS(t, ws, `(function(){
		var modal = document.getElementById("sessiongraph-modal").getBoundingClientRect();
		var hdr = document.querySelector(".sg-fs-header").getBoundingClientRect();
		var mm = document.getElementById("sg-fs-minimap").getBoundingClientRect();
		var btns = Array.prototype.slice.call(document.querySelectorAll(".sg-fs-header button"));
		var maxBtnRight = 0;
		var minBtnLeft = 9999;
		var minBtnHeight = 9999;
		for (var i = 0; i < btns.length; i++) {
			var br = btns[i].getBoundingClientRect();
			if (br.right > maxBtnRight) maxBtnRight = br.right;
			if (br.left < minBtnLeft) minBtnLeft = br.left;
			if (br.height < minBtnHeight) minBtnHeight = br.height;
		}
		return JSON.stringify({
			modalW: Math.round(modal.width),
			modalH: Math.round(modal.height),
			hdrH: Math.round(hdr.height),
			mmW: Math.round(mm.width),
			mmH: Math.round(mm.height),
			mmRight: Math.round(mm.right),
			mmBottom: Math.round(mm.bottom),
			minBtnLeft: Math.round(minBtnLeft),
			maxBtnRight: Math.round(maxBtnRight),
			minBtnHeight: Math.round(minBtnHeight),
			vpClientH: document.getElementById("sg-fs-viewport").clientHeight
		});
	})()`)
	var layout struct {
		ModalW       int `json:"modalW"`
		ModalH       int `json:"modalH"`
		HdrH         int `json:"hdrH"`
		MmW          int `json:"mmW"`
		MmH          int `json:"mmH"`
		MmRight      int `json:"mmRight"`
		MmBottom     int `json:"mmBottom"`
		MinBtnLeft   int `json:"minBtnLeft"`
		MaxBtnRight  int `json:"maxBtnRight"`
		MinBtnHeight int `json:"minBtnHeight"`
		VpClientH    int `json:"vpClientH"`
	}
	if err := json.Unmarshal([]byte(layoutRaw), &layout); err != nil {
		t.Fatal(err)
	}
	if layout.ModalW != 390 || layout.ModalH != 844 {
		t.Fatalf("expected fullscreen modal to fill 390x844 mobile viewport, got %+v", layout)
	}
	if layout.MinBtnLeft < 0 || layout.MaxBtnRight > 390 || layout.MinBtnHeight < 32 {
		t.Fatalf("expected all mobile fullscreen controls inside 390px width with >=32px touch height, got %+v", layout)
	}
	if layout.MmW > 150 || layout.MmRight > 390 || layout.MmBottom > 844 || layout.VpClientH < 600 {
		t.Fatalf("expected compact mobile minimap inside viewport and generous canvas area, got %+v", layout)
	}
	saveShot(t, ws, "session-graph-fullscreen-mobile.png")

	// 4. Touch-drag on minimap pans the fullscreen viewport on mobile.
	evalJS(t, ws, `document.getElementById("sg-fs-viewport").scrollTop = 0; "ok"`)
	waitJS(t, ws, `Number(document.querySelector("#sg-fs-minimap-svg .sg-mm-viewport").getAttribute("y")) === 0`)
	mmRectRaw := evalJS(t, ws, `(function(){
		var r = document.getElementById("sg-fs-minimap-svg").getBoundingClientRect();
		return JSON.stringify({x: r.left + r.width * 0.5, y1: r.top + r.height * 0.3, y2: r.top + r.height * 0.9});
	})()`)
	var mmRect struct {
		X  float64 `json:"x"`
		Y1 float64 `json:"y1"`
		Y2 float64 `json:"y2"`
	}
	if err := json.Unmarshal([]byte(mmRectRaw), &mmRect); err != nil {
		t.Fatal(err)
	}
	sendTouchSeq([]map[string]any{
		{
			"type": "touchStart",
			"touchPoints": []map[string]any{
				{"x": mmRect.X, "y": mmRect.Y1, "id": 1, "radiusX": 4, "radiusY": 4, "force": 1},
			},
		},
		{
			"type": "touchMove",
			"touchPoints": []map[string]any{
				{"x": mmRect.X, "y": mmRect.Y2, "id": 1, "radiusX": 4, "radiusY": 4, "force": 1},
			},
		},
		{
			"type":        "touchEnd",
			"touchPoints": []map[string]any{},
		},
	})
	waitJS(t, ws, `document.getElementById("sg-fs-viewport").scrollTop > 120 && Number(document.querySelector("#sg-fs-minimap-svg .sg-mm-viewport").getAttribute("y")) > 80`)

	// 5. Two-finger pinch-to-zoom zooms out and back in smoothly on mobile.
	sendTouchSeq([]map[string]any{
		{
			"type": "touchStart",
			"touchPoints": []map[string]any{
				{"x": 95, "y": 420, "id": 1, "radiusX": 4, "radiusY": 4, "force": 1},
				{"x": 295, "y": 420, "id": 2, "radiusX": 4, "radiusY": 4, "force": 1},
			},
		},
		{
			"type": "touchMove",
			"touchPoints": []map[string]any{
				{"x": 145, "y": 420, "id": 1, "radiusX": 4, "radiusY": 4, "force": 1},
				{"x": 245, "y": 420, "id": 2, "radiusX": 4, "radiusY": 4, "force": 1},
			},
		},
		{
			"type":        "touchEnd",
			"touchPoints": []map[string]any{},
		},
	})
	waitJS(t, ws, `parseInt(document.getElementById("sg-zoom-reset").textContent, 10) <= 55`)

	// Pinch out (fingers spread) zooms back up above 100%.
	sendTouchSeq([]map[string]any{
		{
			"type": "touchStart",
			"touchPoints": []map[string]any{
				{"x": 155, "y": 420, "id": 1, "radiusX": 4, "radiusY": 4, "force": 1},
				{"x": 235, "y": 420, "id": 2, "radiusX": 4, "radiusY": 4, "force": 1},
			},
		},
		{
			"type": "touchMove",
			"touchPoints": []map[string]any{
				{"x": 85, "y": 420, "id": 1, "radiusX": 4, "radiusY": 4, "force": 1},
				{"x": 305, "y": 420, "id": 2, "radiusX": 4, "radiusY": 4, "force": 1},
			},
		},
		{
			"type":        "touchEnd",
			"touchPoints": []map[string]any{},
		},
	})
	waitJS(t, ws, `parseInt(document.getElementById("sg-zoom-reset").textContent, 10) > 105`)

	// 6. Tap Fit button -> entire 14-node graph fits inside mobile viewport with zero scroll overflow.
	fitCenterRaw := evalJS(t, ws, `(function(){
		var r = document.getElementById("sg-zoom-fit").getBoundingClientRect();
		return JSON.stringify({x: r.left + r.width / 2, y: r.top + r.height / 2});
	})()`)
	var fitCenter struct {
		X float64 `json:"x"`
		Y float64 `json:"y"`
	}
	if err := json.Unmarshal([]byte(fitCenterRaw), &fitCenter); err != nil {
		t.Fatal(err)
	}
	tapAt(fitCenter.X, fitCenter.Y)
	waitJS(t, ws, `(function(){
		var vp = document.getElementById("sg-fs-viewport");
		return vp.scrollHeight <= vp.clientHeight + 2 && vp.scrollWidth <= vp.clientWidth + 2;
	})()`)
	saveShot(t, ws, "session-graph-fullscreen-mobile-fit.png")

	// 7. Tap another node in fullscreen -> navigates cleanly via soft-nav, and reopening fullscreen on the target run works!
	time.Sleep(150 * time.Millisecond)
	targetNodeRaw := evalJS(t, ws, `(function(){
		var a = document.querySelector('#sg-fs-sizer a.sg-node[href$="/s/`+firstSubShare.ShareID+`"]');
		if (!a) return "";
		var r = a.getBoundingClientRect();
		return JSON.stringify({x: r.left + r.width / 2, y: r.top + r.height / 2});
	})()`)
	if targetNodeRaw == "" {
		t.Fatalf("expected worker-1 node link in fullscreen graph")
	}
	var targetNode struct {
		X float64 `json:"x"`
		Y float64 `json:"y"`
	}
	if err := json.Unmarshal([]byte(targetNodeRaw), &targetNode); err != nil {
		t.Fatal(err)
	}
	tapAt(targetNode.X, targetNode.Y)
	waitJS(t, ws, `location.pathname === "/s/`+firstSubShare.ShareID+`" && window.__mobileSoftMarker === "alive" && !!document.getElementById("sessiongraph-modal") && document.getElementById("sessiongraph-modal").hidden === true && !document.body.classList.contains("is-sg-fullscreen")`)

	// Reopen fullscreen on the soft-navigated worker run and close via touch tap on Exit fullscreen.
	btnCenter2Raw := evalJS(t, ws, `(function(){
		var btn = document.getElementById("sessiongraph-fullscreen");
		btn.scrollIntoView({block: "center"});
		var r = btn.getBoundingClientRect();
		return JSON.stringify({x: r.left + r.width / 2, y: r.top + r.height / 2});
	})()`)
	if err := json.Unmarshal([]byte(btnCenter2Raw), &btnCenter); err != nil {
		t.Fatal(err)
	}
	tapAt(btnCenter.X, btnCenter.Y)
	waitJS(t, ws, `!document.getElementById("sessiongraph-modal").hidden && document.querySelectorAll("#sg-fs-sizer a.sg-node").length === 14`)

	closeCenterRaw := evalJS(t, ws, `(function(){
		var r = document.getElementById("sg-fs-close").getBoundingClientRect();
		return JSON.stringify({x: r.left + r.width / 2, y: r.top + r.height / 2});
	})()`)
	var closeCenter struct {
		X float64 `json:"x"`
		Y float64 `json:"y"`
	}
	if err := json.Unmarshal([]byte(closeCenterRaw), &closeCenter); err != nil {
		t.Fatal(err)
	}
	tapAt(closeCenter.X, closeCenter.Y)
	waitJS(t, ws, `document.getElementById("sessiongraph-modal").hidden === true && !document.body.classList.contains("is-sg-fullscreen") && !document.documentElement.classList.contains("is-sg-fullscreen")`)

	// 8. Soft-navigating back to /app/runs cleans up #sessiongraph-modal from the DOM.
	evalJS(t, ws, `window.__step23SoftNav.navigate("/app/runs"); "ok"`)
	waitJS(t, ws, `location.pathname === "/app/runs" && !document.getElementById("sessiongraph-modal") && !document.body.classList.contains("is-sg-fullscreen")`)
}
