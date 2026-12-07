package api

import (
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
)

func TestStepListSheetPaginationDurationAndStatusesInChrome(t *testing.T) {
	t.Parallel()
	requireChrome(t)
	dir := t.TempDir()
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: dir, OwnerEmail: testOwner,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	// 1. Completed step with 9 frames (3 sheets) spanning 42s.
	doneRes := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1600,"screen_h":1000,"scale":1,"run_name":"Completed checkout flow","prompt":"Verify the three-page checkout flow and receipt"}`)
	var doneRun contract.CreateRunResponse
	if err := decodeJSON(t, doneRes, &doneRun); err != nil {
		t.Fatal(err)
	}
	baseDone := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	for seq := 1; seq <= 9; seq++ {
		tsStr := baseDone.Add(time.Duration(seq-1) * 5250 * time.Millisecond).Format(time.RFC3339Nano)
		up := postFrame(t, ts, doneRun.RunID, contract.Frame{
			Seq: seq, Trigger: contract.TriggerClick, Ts: tsStr,
			X: 240 + seq*40, Y: 220 + seq*20, WindowTitle: "Checkout step " + strconv.Itoa(seq), App: "Chrome",
		}, false)
		putPNG(t, up.UploadURL, gridLabeled(t, "Done frame "+strconv.Itoa(seq), 240+seq*30, 240))
	}
	finalizeRun(t, ts, doneRun.RunID)
	doneShareRes := authed(t, ts, http.MethodPost, "/runs/"+doneRun.RunID+"/share", "{}")
	var doneShare contract.ShareResponse
	if err := decodeJSON(t, doneShareRes, &doneShare); err != nil {
		t.Fatal(err)
	}

	// 2. Out-of-quota step spanning 1m 18s, finalized with MAX_TOKEN_BUDGET_EXCEEDED.
	time.Sleep(20 * time.Millisecond)
	quotaRes := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1600,"screen_h":1000,"scale":1,"run_name":"Batch audit hit quota","prompt":"Audit all service endpoints and summarize regressions"}`)
	var quotaRun contract.CreateRunResponse
	if err := decodeJSON(t, quotaRes, &quotaRun); err != nil {
		t.Fatal(err)
	}
	baseQuota := time.Date(2026, 6, 15, 13, 0, 0, 0, time.UTC)
	for seq := 1; seq <= 2; seq++ {
		tsStr := baseQuota.Add(time.Duration(seq-1) * 78 * time.Second).Format(time.RFC3339Nano)
		up := postFrame(t, ts, quotaRun.RunID, contract.Frame{
			Seq: seq, Trigger: contract.TriggerClick, Ts: tsStr,
			X: 320, Y: 260, WindowTitle: "Audit report", App: "Chrome",
		}, false)
		putPNG(t, up.UploadURL, gridLabeled(t, "Quota frame "+strconv.Itoa(seq), 320, 260))
	}
	qFin := authed(t, ts, http.MethodPost, "/runs/"+quotaRun.RunID+"/finalize", `{"status":"MAX_TOKEN_BUDGET_EXCEEDED","reason":"Monthly model quota exhausted (HTTP 429)"}`)
	if qFin.StatusCode != http.StatusOK {
		t.Fatalf("quota finalize status %d", qFin.StatusCode)
	}
	_ = qFin.Body.Close()
	quotaShareRes := authed(t, ts, http.MethodPost, "/runs/"+quotaRun.RunID+"/share", "{}")
	var quotaShare contract.ShareResponse
	if err := decodeJSON(t, quotaShareRes, &quotaShare); err != nil {
		t.Fatal(err)
	}

	// 3. Stopped-by-user step spanning 19s, finalized with USER_CANCELED, followed by a
	// second empty daemon finalize {} to verify double-finalize preserves the outcome.
	time.Sleep(20 * time.Millisecond)
	stopRes := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1600,"screen_h":1000,"scale":1,"run_name":"Stopped staging deploy","prompt":"Deploy preview build to staging cluster"}`)
	var stopRun contract.CreateRunResponse
	if err := decodeJSON(t, stopRes, &stopRun); err != nil {
		t.Fatal(err)
	}
	baseStop := time.Date(2026, 6, 15, 14, 0, 0, 0, time.UTC)
	for seq := 1; seq <= 2; seq++ {
		tsStr := baseStop.Add(time.Duration(seq-1) * 19 * time.Second).Format(time.RFC3339Nano)
		up := postFrame(t, ts, stopRun.RunID, contract.Frame{
			Seq: seq, Trigger: contract.TriggerClick, Ts: tsStr,
			X: 280, Y: 240, WindowTitle: "Staging deploy", App: "Chrome",
		}, false)
		putPNG(t, up.UploadURL, gridLabeled(t, "Stopped frame "+strconv.Itoa(seq), 280, 240))
	}
	sFin := authed(t, ts, http.MethodPost, "/runs/"+stopRun.RunID+"/finalize", `{"status":"USER_CANCELED","reason":"Interrupted by user in IDE"}`)
	if sFin.StatusCode != http.StatusOK {
		t.Fatalf("stop finalize status %d", sFin.StatusCode)
	}
	_ = sFin.Body.Close()
	finalizeRun(t, ts, stopRun.RunID)
	stopShareRes := authed(t, ts, http.MethodPost, "/runs/"+stopRun.RunID+"/share", "{}")
	var stopShare contract.ShareResponse
	if err := decodeJSON(t, stopShareRes, &stopShare); err != nil {
		t.Fatal(err)
	}

	// 4. Still-running step (!Finalized) with 5 frames (2 sheets).
	time.Sleep(20 * time.Millisecond)
	liveRes := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1600,"screen_h":1000,"scale":1,"run_name":"Live migration run","prompt":"Run database migration and monitor dashboard"}`)
	var liveRun contract.CreateRunResponse
	if err := decodeJSON(t, liveRes, &liveRun); err != nil {
		t.Fatal(err)
	}
	liveStart := time.Now().UTC().Add(-14 * time.Second)
	for seq := 1; seq <= 5; seq++ {
		tsStr := liveStart.Add(time.Duration(seq-1) * 2 * time.Second).Format(time.RFC3339Nano)
		up := postFrame(t, ts, liveRun.RunID, contract.Frame{
			Seq: seq, Trigger: contract.TriggerClick, Ts: tsStr,
			X: 300 + seq*50, Y: 260, WindowTitle: "Migration dashboard", App: "Chrome",
		}, false)
		putPNG(t, up.UploadURL, gridLabeled(t, "Live frame "+strconv.Itoa(seq), 280, 260))
	}
	liveShareRes := authed(t, ts, http.MethodPost, "/runs/"+liveRun.RunID+"/share", "{}")
	var liveShare contract.ShareResponse
	if err := decodeJSON(t, liveShareRes, &liveShare); err != nil {
		t.Fatal(err)
	}

	var extraArgs []string
	if ln, lerr := net.Listen("tcp", "127.0.0.1:9222"); lerr == nil {
		_ = ln.Close()
		extraArgs = append(extraArgs, "--remote-debugging-address=127.0.0.1", "--remote-debugging-port=9222")
	}
	port, ws, logBuf := launchChrome(t, extraArgs...)
	setChromeWindow(t, port, ws, 1280, 960)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})

	// Inspect /app/steps: order is newest first -> [0]=live, [1]=stopped_by_user, [2]=quota_exceeded, [3]=completed.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/steps"})
	time.Sleep(600 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.querySelectorAll("li.step-card").length === 4 && (function(){
		var imgs = document.querySelectorAll("li.step-card .sheet-card.preview-card img");
		if (imgs.length !== 4) return false;
		for (var i = 0; i < imgs.length; i++) {
			if (!imgs[i].complete || imgs[i].naturalWidth <= 0) return false;
		}
		return true;
	})()`)

	listStateRaw := evalJS(t, ws, `(function(){
		var cards = document.querySelectorAll("li.step-card");
		function cardInfo(c) {
			var chip = c.querySelector(".chip-duration");
			var dot = c.querySelector(".run-dot");
			var cnt = c.querySelector(".sheet-count");
			var img = c.querySelector(".sheet-card.preview-card img");
			return {
				cardRunning: c.classList.contains("is-running"),
				chipClass: chip ? chip.className : "",
				status: chip ? chip.getAttribute("data-step-status") : "",
				label: chip && chip.querySelector("[data-step-status-label]") ? chip.querySelector("[data-step-status-label]").textContent.trim() : "",
				dur: chip && chip.querySelector("[data-step-duration]") ? chip.querySelector("[data-step-duration]").textContent.trim() : "",
				title: chip ? chip.getAttribute("title") : "",
				dotAnim: dot ? getComputedStyle(dot).animationName : "none",
				count: cnt ? cnt.textContent.trim() : "",
				src: img ? img.getAttribute("src") : ""
			};
		}
		return JSON.stringify({
			live: cardInfo(cards[0]),
			stopped: cardInfo(cards[1]),
			quota: cardInfo(cards[2]),
			done: cardInfo(cards[3])
		});
	})()`)
	type badgeSummary struct {
		CardRunning bool   `json:"cardRunning"`
		ChipClass   string `json:"chipClass"`
		Status      string `json:"status"`
		Label       string `json:"label"`
		Dur         string `json:"dur"`
		Title       string `json:"title"`
		DotAnim     string `json:"dotAnim"`
		Count       string `json:"count"`
		Src         string `json:"src"`
	}
	var listState struct {
		Live    badgeSummary `json:"live"`
		Stopped badgeSummary `json:"stopped"`
		Quota   badgeSummary `json:"quota"`
		Done    badgeSummary `json:"done"`
	}
	if err := json.Unmarshal([]byte(listStateRaw), &listState); err != nil {
		t.Fatalf("list state %v: %s", err, listStateRaw)
	}
	if !listState.Live.CardRunning || listState.Live.Status != "running" || listState.Live.Label != "Running" || listState.Live.DotAnim == "" || listState.Live.DotAnim == "none" || listState.Live.Count != "5 steps" || !strings.Contains(listState.Live.Src, "/thumb/") {
		t.Fatalf("running card state unexpected: %+v", listState.Live)
	}
	if listState.Stopped.CardRunning || listState.Stopped.Status != "stopped_by_user" || listState.Stopped.Label != "Stopped by user" || listState.Stopped.Dur != "19s" || !strings.Contains(listState.Stopped.ChipClass, "is-stopped") || !strings.Contains(listState.Stopped.Title, "Interrupted by user") {
		t.Fatalf("stopped card state unexpected: %+v", listState.Stopped)
	}
	if listState.Quota.CardRunning || listState.Quota.Status != "quota_exceeded" || listState.Quota.Label != "Out of quota" || listState.Quota.Dur != "1m 18s" || !strings.Contains(listState.Quota.ChipClass, "is-quota") || !strings.Contains(listState.Quota.Title, "HTTP 429") {
		t.Fatalf("quota card state unexpected: %+v", listState.Quota)
	}
	if listState.Done.CardRunning || listState.Done.Status != "completed" || listState.Done.Label != "Completed" || listState.Done.Dur != "42s" || !strings.Contains(listState.Done.ChipClass, "is-completed") || listState.Done.DotAnim != "none" || listState.Done.Count != "9 steps" || !strings.Contains(listState.Done.Src, "/thumb/") {
		t.Fatalf("completed card state unexpected: %+v", listState.Done)
	}
	doneColorCheck := evalJS(t, ws, `(function(){
		var chip = document.querySelectorAll("li.step-card")[3].querySelector(".chip-duration.is-completed");
		var icon = chip ? chip.querySelector(".chip-icon") : null;
		if (!chip || !icon) return "missing";
		var c = getComputedStyle(chip);
		var ic = getComputedStyle(icon);
		return JSON.stringify({ color: c.color, border: c.borderTopColor, icon: ic.color });
	})()`)
	if doneColorCheck != `{"color":"rgb(186, 230, 253)","border":"rgba(56, 189, 248, 0.36)","icon":"rgb(56, 189, 248)"}` {
		t.Fatalf("expected completed run chip to use sky blue #38bdf8 palette, got %s", doneColorCheck)
	}
	if shotDir := os.Getenv("STEP23_VERIFY_SHOTS_DIR"); shotDir != "" {
		saveVerifyShot(t, ws, filepath.Join(shotDir, "steps-list-statuses.png"))
	}
	time.Sleep(900 * time.Millisecond)

	// Clicking the preview-card link opens step view in default Context view with "Completed · 42s".
	evalJS(t, ws, `location.href = document.querySelectorAll("li.step-card")[3].querySelector("a.sheet-card").href`)
	time.Sleep(600 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `window.__step && window.__step.view === "context" && !document.getElementById("stage").hidden && !document.getElementById("contextview").hidden`)

	assertViewerStatus := func(wantStatus, wantClass, wantLabel, wantDur, shotName string) {
		t.Helper()
		raw := evalJS(t, ws, `(function(){
			var st = document.getElementById("stepstatus");
			var vs = document.getElementById("viewstatus");
			return JSON.stringify({
				status: st ? st.getAttribute("data-step-status") : "",
				viewStatus: vs ? vs.getAttribute("data-step-status") : "",
				cls: st ? st.className : "",
				viewCls: vs ? vs.className : "",
				label: st && st.querySelector("[data-step-status-label]") ? st.querySelector("[data-step-status-label]").textContent.trim() : "",
				dur: st && st.querySelector("[data-step-duration]") ? st.querySelector("[data-step-duration]").textContent.trim() : "",
				viewText: vs ? vs.textContent.trim() : "",
				title: st ? st.title : ""
			});
		})()`)
		var got struct {
			Status     string `json:"status"`
			ViewStatus string `json:"viewStatus"`
			Cls        string `json:"cls"`
			ViewCls    string `json:"viewCls"`
			Label      string `json:"label"`
			Dur        string `json:"dur"`
			ViewText   string `json:"viewText"`
			Title      string `json:"title"`
		}
		if err := json.Unmarshal([]byte(raw), &got); err != nil {
			t.Fatal(err)
		}
		if got.Status != wantStatus || got.ViewStatus != wantStatus || !strings.Contains(got.Cls, wantClass) || !strings.Contains(got.ViewCls, wantClass) || got.Label != wantLabel || got.Dur != wantDur || !strings.Contains(got.ViewText, wantLabel) {
			t.Fatalf("viewer status mismatch (want %s/%s/%s): %+v", wantStatus, wantLabel, wantDur, got)
		}
		if shotDir := os.Getenv("STEP23_VERIFY_SHOTS_DIR"); shotDir != "" && shotName != "" {
			saveVerifyShot(t, ws, filepath.Join(shotDir, shotName))
		}
	}

	assertViewerStatus("completed", "is-completed", "Completed", "42s", "step-view-completed.png")
	viewerDoneColor := evalJS(t, ws, `(function(){
		var chip = document.getElementById("stepstatus");
		var icon = chip ? chip.querySelector(".chip-icon") : null;
		if (!chip || !icon) return "missing";
		return getComputedStyle(icon).color + "|" + getComputedStyle(chip).color;
	})()`)
	if viewerDoneColor != "rgb(56, 189, 248)|rgb(186, 230, 253)" {
		t.Fatalf("expected completed step viewer chip to use #38bdf8/#bae6fd blue, got %s", viewerDoneColor)
	}

	// Verify Out of quota step view + markdown + JSON contract.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + quotaShare.ShareID})
	time.Sleep(500 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!window.__step && !!document.getElementById("stepstatus")`)
	assertViewerStatus("quota_exceeded", "is-quota", "Out of quota", "1m 18s", "step-view-quota.png")

	mdRes := sessionReq(t, http.MethodGet, ts.URL+"/s/"+quotaShare.ShareID+".md", "", testOwner)
	mdBody := readBody(t, mdRes)
	if !strings.Contains(mdBody, "- status: Out of quota (Monthly model quota exhausted (HTTP 429))") {
		t.Fatalf("markdown missing quota status:\n%s", mdBody)
	}

	// Verify Stopped by user step view.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + stopShare.ShareID})
	time.Sleep(500 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!window.__step && !!document.getElementById("stepstatus")`)
	assertViewerStatus("stopped_by_user", "is-stopped", "Stopped by user", "19s", "step-view-stopped.png")

	// Open the live running step in step view and verify running animation + live duration tick.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + liveShare.ShareID})
	time.Sleep(500 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!window.__step && !!document.getElementById("stepstatus")`)

	beforeTick := evalJS(t, ws, `document.getElementById("stepduration") ? document.getElementById("stepduration").textContent.trim() : ""`)
	liveViewerRaw := evalJS(t, ws, `(function(){
		var st = document.getElementById("stepstatus");
		var vs = document.getElementById("viewstatus");
		var dot = st ? st.querySelector(".run-dot") : null;
		return JSON.stringify({
			status: st ? st.getAttribute("data-step-status") : "",
			running: !!(st && st.classList.contains("is-running") && vs && vs.classList.contains("is-running")),
			text: st ? st.textContent.trim() : "",
			anim: dot ? getComputedStyle(dot).animationName : "none"
		});
	})()`)
	var liveViewer struct {
		Status  string `json:"status"`
		Running bool   `json:"running"`
		Text    string `json:"text"`
		Anim    string `json:"anim"`
	}
	if err := json.Unmarshal([]byte(liveViewerRaw), &liveViewer); err != nil {
		t.Fatal(err)
	}
	if liveViewer.Status != "running" || !liveViewer.Running || !strings.Contains(liveViewer.Text, "Running") || liveViewer.Anim == "" || liveViewer.Anim == "none" {
		t.Fatalf("live viewer status unexpected: %+v", liveViewer)
	}
	waitJS(t, ws, `document.getElementById("stepduration").textContent.trim() !== `+strconv.Quote(beforeTick))
	if shotDir := os.Getenv("STEP23_VERIFY_SHOTS_DIR"); shotDir != "" {
		saveVerifyShot(t, ws, filepath.Join(shotDir, "step-view-running.png"))
	}
	time.Sleep(1000 * time.Millisecond)
	_ = doneShare
}

func TestAgentHookStopPropagatesQuotaAndUserCanceledStatuses(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not installed")
	}
	script := filepath.Clean("../../../.agents/hooks/step23_otel.py")
	if _, err := os.Stat(script); err != nil {
		t.Fatal(err)
	}
	ts := newStoppedServer(t, Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(), OwnerEmail: testOwner,
	})

	runTurn := func(convID, stopPayload string) contract.StepDocument {
		t.Helper()
		env := append(os.Environ(),
			"STEP23_DAEMON=0",
			"STEP23_OTEL_KEY="+testToken,
			"STEP23_OTEL_ENDPOINT="+ts.URL,
			"STEP23_OTEL_TIMEOUT=10",
		)
		for _, payload := range []string{
			`{"hookEventName":"PreInvocation","conversationId":"` + convID + `","lastUserInput":"investigate slow query"}`,
			stopPayload,
		} {
			cmd := exec.Command("python3", script)
			cmd.Stdin = strings.NewReader(payload)
			cmd.Env = env
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("hook failed: %v %s", err, out)
			}
		}
		page := sessionReq(t, http.MethodGet, ts.URL+"/app/steps?empty=1", "", testOwner)
		body := readBody(t, page)
		idx := strings.Index(body, `href="/s/`)
		if idx < 0 || len(body) < idx+41 {
			t.Fatalf("share link missing on /app/steps:\n%s", body)
		}
		shareID := body[idx+9 : idx+41]
		docRes := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shareID+".json", "", testOwner)
		var doc contract.StepDocument
		if err := decodeJSON(t, docRes, &doc); err != nil {
			t.Fatal(err)
		}
		return doc
	}

	quotaDoc := runTurn("conv-quota-hook", `{"hookEventName":"Stop","conversationId":"conv-quota-hook","terminationReason":"MAX_TOKEN_BUDGET_EXCEEDED","error":"Token budget exceeded for workspace"}`)
	if !quotaDoc.Finalized || quotaDoc.StepStatus != contract.StepStatusQuotaExceeded || quotaDoc.StepStatusLabel != "Out of quota" {
		t.Fatalf("expected quota_exceeded from Stop hook, got %+v", quotaDoc)
	}

	cancelDoc := runTurn("conv-cancel-hook", `{"hookEventName":"Stop","conversationId":"conv-cancel-hook","terminationReason":"USER_CANCELED"}`)
	if !cancelDoc.Finalized || cancelDoc.StepStatus != contract.StepStatusStoppedByUser || cancelDoc.StepStatusLabel != "Stopped by user" {
		t.Fatalf("expected stopped_by_user from Stop hook, got %+v", cancelDoc)
	}
}

func saveVerifyShot(t *testing.T, wsURL, dest string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		t.Fatal(err)
	}
	raw := cdpResult(t, wsURL, "Page.captureScreenshot", map[string]any{"format": "png", "captureBeyondViewport": true})
	var shot struct {
		Data string `json:"data"`
	}
	if err := json.Unmarshal(raw, &shot); err != nil || shot.Data == "" {
		t.Fatalf("screenshot %s: %s", dest, raw)
	}
	buf, err := base64.StdEncoding.DecodeString(shot.Data)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dest, buf, 0o644); err != nil {
		t.Fatal(err)
	}
}
