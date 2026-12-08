package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
)

func TestStepPlayerLiveButton(t *testing.T) {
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

	run := createRun(t, ts, 1280, 720, 1)
	t0 := time.Now().Add(-10 * time.Second).UTC()
	up1 := postFrame(t, ts, run.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: t0.Format(time.RFC3339Nano),
		X: 120, Y: 90, App: "Chrome", WindowTitle: "Frame 1", URL: "http://127.0.0.1/one",
	}, false)
	putPNG(t, up1.UploadURL, gridLabeled(t, "Frame 1", 120, 90))

	var share contract.ShareResponse
	if err := decodeJSON(t, authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/share", "{}"), &share); err != nil {
		t.Fatal(err)
	}

	port, ws, logBuf := launchChrome(t, "--force-device-scale-factor=1")
	setChromeWindow(t, port, ws, 1280, 800)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + share.ShareID})
	time.Sleep(400 * time.Millisecond)
	ws = waitPage(t, port, logBuf)

	// 1. Running run at latest frame (01 / 01) shows Live button.
	waitJS(t, ws, `!!window.__step && document.getElementById("play") && !document.getElementById("play").disabled && document.getElementById("play").textContent === "Live" && document.getElementById("play").classList.contains("is-live") && !!document.querySelector("#play .run-dot") && window.__step.live === true`)

	// Clicking Live while already on the latest frame stays Live without rewinding.
	evalJS(t, ws, `document.getElementById("play").click(); "ok"`)
	if got := evalJS(t, ws, `window.__step.index + ":" + window.__step.playing + ":" + window.__step.live + ":" + document.getElementById("play").textContent`); got != "0:false:true:Live" {
		t.Fatalf("clicking Live button changed state: %s", got)
	}

	// 2. New frame arrives while viewing latest frame -> displays next frame and stays Live.
	up2 := postFrame(t, ts, run.RunID, contract.Frame{
		Seq: 2, Trigger: contract.TriggerClick, Ts: t0.Add(2 * time.Second).Format(time.RFC3339Nano),
		X: 340, Y: 220, App: "Chrome", WindowTitle: "Frame 2", URL: "http://127.0.0.1/two",
	}, false)
	putPNG(t, up2.UploadURL, gridLabeled(t, "Frame 2", 340, 220))
	waitJS(t, ws, `window.__step.index === 1 && document.getElementById("framecount").textContent === "02 / 02" && document.getElementById("play").textContent === "Live" && window.__step.live === true`)

	// 3. Viewing an earlier frame turns Live button back into Play.
	evalJS(t, ws, `window.__step.show(0); "ok"`)
	waitJS(t, ws, `window.__step.index === 0 && document.getElementById("play").textContent === "Play" && !document.getElementById("play").classList.contains("is-live") && window.__step.live === false`)

	// 4. Playing from the earlier frame catches up to the latest frame and turns back into Live.
	evalJS(t, ws, `document.getElementById("speed").value = "4"; document.getElementById("play").click(); "ok"`)
	waitJS(t, ws, `!window.__step.playing && window.__step.index === 1 && document.getElementById("play").textContent === "Live" && document.getElementById("play").classList.contains("is-live") && window.__step.live === true`)

	// 5. Finalizing the run turns Live button back into Play and hides Go live.
	finRes := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/finalize", `{}`)
	finBody := readBody(t, finRes)
	if finRes.StatusCode != http.StatusOK {
		t.Fatalf("finalize %d %s", finRes.StatusCode, finBody)
	}
	waitJS(t, ws, `document.getElementById("play").textContent === "Play" && !document.getElementById("play").classList.contains("is-live") && window.__step.live === false && document.getElementById("golive").hidden === true`)
}

func TestStepPlayerGoLiveButton(t *testing.T) {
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

	run := createRun(t, ts, 1280, 720, 1)
	t0 := time.Now().Add(-30 * time.Second).UTC()
	up1 := postFrame(t, ts, run.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: t0.Format(time.RFC3339Nano),
		X: 120, Y: 90, App: "Chrome", WindowTitle: "Start Frame", URL: "http://127.0.0.1/start",
	}, false)
	putPNG(t, up1.UploadURL, gridLabeled(t, "Start Frame", 120, 90))

	// Seed 90 commands so both Context view (virtualized) and Raw view overflow vertically.
	for i := 1; i <= 90; i++ {
		body := `{"command":"echo step-line-` + time.Duration(i).String() + `\nprintf 'line1\\nline2\\nline3\\nline4\\n'","shell":"zsh"}`
		res := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/commands", body)
		readBody(t, res)
		if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusCreated {
			t.Fatalf("post command %d: status %d", i, res.StatusCode)
		}
	}

	var share contract.ShareResponse
	if err := decodeJSON(t, authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/share", "{}"), &share); err != nil {
		t.Fatal(err)
	}

	port, ws, logBuf := launchChrome(t, "--force-device-scale-factor=1")
	setChromeWindow(t, port, ws, 1280, 800)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + share.ShareID})
	time.Sleep(400 * time.Millisecond)
	ws = waitPage(t, port, logBuf)

	// 1. Running run opens at the last step (index 90), scrolled to bottom, in Live mode (Go live visible below Play, not behind).
	waitJS(t, ws, `(function(){
		var sc = document.getElementById("contextscroll");
		var dist = sc ? (sc.scrollHeight - sc.clientHeight - sc.scrollTop) : 999;
		return !!window.__step && window.__step.view === "context" && window.__step.index === 90 && window.__step.live === true &&
			document.getElementById("play").classList.contains("is-live") &&
			!document.getElementById("golive").hidden && document.getElementById("golive").textContent === "Go live" &&
			!document.getElementById("golive").classList.contains("is-behind") && dist <= 2;
	})()`)
	if posOK := evalJS(t, ws, `(function(){
		var p = document.getElementById("play").getBoundingClientRect();
		var g = document.getElementById("golive").getBoundingClientRect();
		var sc = document.getElementById("contextscroll");
		return (g.top >= p.bottom - 1 && Math.abs(g.left - p.left) <= 4 && sc.scrollHeight > sc.clientHeight + 200) ? "ok" : JSON.stringify({p:p, g:g, sh:sc.scrollHeight, ch:sc.clientHeight});
	})()`); posOK != "ok" {
		t.Fatalf("expected #golive directly below #play and scrollable context view, got %s", posOK)
	}

	// Seeking back to index 0 marks Go live behind.
	evalJS(t, ws, `window.__step.show(0); document.getElementById("contextscroll").scrollTop = 0; "ok"`)
	waitJS(t, ws, `window.__step.index === 0 && window.__step.live === false && document.getElementById("golive").classList.contains("is-behind")`)

	// 2. Clicking Go live in Context view selects the last step (index 90), switches Play to Live, and scrolls #contextscroll to bottom.
	evalJS(t, ws, `document.getElementById("golive").click(); "ok"`)
	waitJS(t, ws, `(function(){
		var sc = document.getElementById("contextscroll");
		var dist = sc.scrollHeight - sc.clientHeight - sc.scrollTop;
		return window.__step.index === 90 && window.__step.live === true && document.getElementById("play").classList.contains("is-live") && dist <= 2 && !document.getElementById("golive").classList.contains("is-behind");
	})()`)

	// Scrolling up in Context view while still on the last step marks Go live behind; clicking Go live scrolls back to bottom.
	evalJS(t, ws, `document.getElementById("contextscroll").scrollTop = 0; "ok"`)
	waitJS(t, ws, `document.getElementById("golive").classList.contains("is-behind")`)
	evalJS(t, ws, `document.getElementById("golive").click(); "ok"`)
	waitJS(t, ws, `(function(){
		var sc = document.getElementById("contextscroll");
		return (sc.scrollHeight - sc.clientHeight - sc.scrollTop) <= 2 && !document.getElementById("golive").classList.contains("is-behind");
	})()`)

	// 3. Switch to Raw view, jump back to step 0 and scroll #textlist to top -> clicking Go live selects last step and scrolls #textlist to bottom.
	evalJS(t, ws, `document.getElementById("mode-text").click(); window.__step.show(0); document.getElementById("textlist").scrollTop = 0; "ok"`)
	waitJS(t, ws, `window.__step.view === "raw" && window.__step.index === 0 && document.getElementById("textlist").scrollHeight > document.getElementById("textlist").clientHeight + 200 && document.getElementById("golive").classList.contains("is-behind")`)
	evalJS(t, ws, `document.getElementById("golive").click(); "ok"`)
	waitJS(t, ws, `(function(){
		var list = document.getElementById("textlist");
		var dist = list.scrollHeight - list.clientHeight - list.scrollTop;
		return window.__step.index === 90 && window.__step.live === true && document.getElementById("play").classList.contains("is-live") && dist <= 2 && !document.getElementById("golive").classList.contains("is-behind");
	})()`)

	// Scrolling up in Raw view while already on the last step -> clicking Go live scrolls #textlist back to bottom.
	evalJS(t, ws, `document.getElementById("textlist").scrollTop = 0; "ok"`)
	waitJS(t, ws, `document.getElementById("golive").classList.contains("is-behind")`)
	evalJS(t, ws, `document.getElementById("golive").click(); "ok"`)
	waitJS(t, ws, `(function(){
		var list = document.getElementById("textlist");
		return (list.scrollHeight - list.clientHeight - list.scrollTop) <= 2 && !document.getElementById("golive").classList.contains("is-behind");
	})()`)

	// 4. Finalizing the run hides Go live.
	finRes := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/finalize", `{}`)
	finBody := readBody(t, finRes)
	if finRes.StatusCode != http.StatusOK {
		t.Fatalf("finalize %d %s", finRes.StatusCode, finBody)
	}
	waitJS(t, ws, `document.getElementById("golive").hidden === true && !document.getElementById("play").classList.contains("is-live")`)
}
