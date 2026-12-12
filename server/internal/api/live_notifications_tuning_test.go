package api

import (
	"bytes"
	"context"
	"encoding/json"
	"html"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	colltrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/23Step/23step/cli/pkg/contract"
)

func TestLiveNotificationPrefsAPI(t *testing.T) {
	srv, err := New(Config{
		Token:      testToken,
		MediaKey:   testMediaKey,
		Storage:    "local",
		LocalDir:   t.TempDir(),
		OwnerEmail: testOwner,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	// 1. POST /app/live/preferences with partial ui_prefs merges and sanitizes per-stage notification prefs.
	res := authed(t, ts, http.MethodPost, "/app/live/preferences", `{
		"show_progress_bar": true,
		"ui_prefs": {
			"startPopupsEnabled": false,
			"startFlashEnabled": false,
			"questionPopupsEnabled": true,
			"questionFlashEnabled": true,
			"donePopupsEnabled": false,
			"doneFlashEnabled": false,
			"screenshotPopupsEnabled": false,
			"shotBlinkEnabled": false,
			"prSyncEnabled": true
		}
	}`)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("POST /app/live/preferences status = %d", res.StatusCode)
	}
	var got struct {
		OK              bool       `json:"ok"`
		ShowProgressBar bool       `json:"show_progress_bar"`
		UIPrefs         webUIPrefs `json:"ui_prefs"`
	}
	if err := decodeJSON(t, res, &got); err != nil {
		t.Fatal(err)
	}
	if !got.OK || !got.ShowProgressBar {
		t.Fatalf("unexpected response: %+v", got)
	}
	if got.UIPrefs.StartPopupsEnabled || got.UIPrefs.StartFlashEnabled ||
		!got.UIPrefs.QuestionPopupsEnabled || !got.UIPrefs.QuestionFlashEnabled ||
		got.UIPrefs.QuestionSurfaceFlashEnabled ||
		got.UIPrefs.DonePopupsEnabled || got.UIPrefs.DoneFlashEnabled ||
		got.UIPrefs.ScreenshotPopupsEnabled || got.UIPrefs.ShotBlinkEnabled {
		t.Fatalf("questions-only ui_prefs not persisted accurately: %+v", got.UIPrefs)
	}
	if got.UIPrefs.PRSyncEnabled == nil || !*got.UIPrefs.PRSyncEnabled {
		t.Fatalf("expected prSyncEnabled=true to be persisted, got %+v", got.UIPrefs.PRSyncEnabled)
	}

	// 2. Subsequent partial update via POST /app/live/preferences preserves untouched fields (including showProgressBar & prSyncEnabled)
	// and persists opt-in questionSurfaceFlashEnabled.
	res2 := authed(t, ts, http.MethodPost, "/app/live/preferences", `{
		"ui_prefs": {
			"donePopupsEnabled": true,
			"doneFlashEnabled": true,
			"questionSurfaceFlashEnabled": true,
			"dockEdge": "top",
			"dockOffsetPct": 22.5,
			"dockLocked": true
		}
	}`)
	if res2.StatusCode != http.StatusOK {
		t.Fatalf("second POST /app/live/preferences status = %d", res2.StatusCode)
	}
	var got2 struct {
		OK      bool       `json:"ok"`
		UIPrefs webUIPrefs `json:"ui_prefs"`
	}
	if err := decodeJSON(t, res2, &got2); err != nil {
		t.Fatal(err)
	}
	if !got2.UIPrefs.ShowProgressBar || !got2.UIPrefs.QuestionPopupsEnabled || !got2.UIPrefs.QuestionSurfaceFlashEnabled || !got2.UIPrefs.DonePopupsEnabled || got2.UIPrefs.StartPopupsEnabled || got2.UIPrefs.ScreenshotPopupsEnabled {
		t.Fatalf("merged ui_prefs lost existing fields: %+v", got2.UIPrefs)
	}
	if got2.UIPrefs.DockEdge != "top" || got2.UIPrefs.DockOffsetPct != 22.5 || !got2.UIPrefs.DockLocked {
		t.Fatalf("merged ui_prefs dropped dock position/lock fields: %+v", got2.UIPrefs)
	}
	if got2.UIPrefs.PRSyncEnabled == nil || !*got2.UIPrefs.PRSyncEnabled {
		t.Fatalf("merged ui_prefs dropped prSyncEnabled: %+v", got2.UIPrefs.PRSyncEnabled)
	}

	// 3. GET /app/settings renders the new controls, presets, and hydrated data-server-ui-prefs JSON.
	settingsHTML := html.UnescapeString(readBody(t, sessionReq(t, http.MethodGet, ts.URL+"/app/settings", "", testOwner)))
	for _, want := range []string{
		`id="pref-question-flash"`,
		`id="pref-question-surface-flash"`,
		`id="pref-start-popups"`,
		`id="pref-question-popups"`,
		`id="pref-done-popups"`,
		`id="pref-dock-locked"`,
		`id="btn-reset-dock-pos"`,
		`data-dock-edge-btn="right"`,
		`data-dock-edge-btn="left"`,
		`data-dock-edge-btn="top"`,
		`data-dock-edge-btn="bottom"`,
		`id="notif-preset-summary"`,
		`data-notif-preset="all"`,
		`data-notif-preset="question_shot"`,
		`data-notif-preset="quiet"`,
		`data-test="question"`,
		`"questionPopupsEnabled":true`,
		`"questionSurfaceFlashEnabled":true`,
		`"startPopupsEnabled":false`,
		`"dockEdge":"top"`,
		`"dockOffsetPct":22.5`,
		`"dockLocked":true`,
	} {
		if !strings.Contains(settingsHTML, want) {
			t.Fatalf("/app/settings HTML missing %q", want)
		}
	}
	for _, forbidden := range []string{
		`id="pref-notify-start"`,
		`id="pref-notify-question"`,
		`id="pref-notify-done"`,
		`id="pref-notify-screenshots"`,
		`data-notif-preset="question"`,
		`data-notif-preset="done"`,
		`data-notif-preset="shot"`,
		`data-notif-preset="question_done"`,
	} {
		if strings.Contains(settingsHTML, forbidden) {
			t.Fatalf("/app/settings HTML should omit removed control %q", forbidden)
		}
	}
}

func TestDesktopLiveWidgetNotificationTuningBrowser(t *testing.T) {
	requireChrome(t)
	desktopDir, err := filepath.Abs("../../../desktop")
	if err != nil {
		t.Fatal(err)
	}
	const mockBridgeJS = `
		window.__mockPrefs = {
			hideOverlay: false, showLogo: true, notifyBackground: false, notifyPlugins: false, notifySquads: true, notifyTeams: true,
			stagePulseEnabled: true, stagePulseDurationSec: 2.3, blurRadiusPx: 6,
			startFlashEnabled: true, questionFlashEnabled: true, questionSurfaceFlashEnabled: false, doneFlashEnabled: true, flashCount: 3, flashSpeedMs: 560,
			shotBlinkEnabled: true, shotPopupEnabled: true,
			startPopupsEnabled: true, questionPopupsEnabled: true, donePopupsEnabled: true,
			screenshotPopupsEnabled: true, backgroundShotPopupEnabled: true, shotPopupSec: 4.8
		};
		window.__payloadListeners = [];
		window.__settingsListeners = [];
		window.__previewCalls = [];
		window.step23Desktop = {
			getSettings: function() { return Promise.resolve({ state: "live", apiUrl: "https://api.23step.com", appUrl: "https://app.23step.com", hasToken: true, tokenPreview: "st_ab…1234", preferences: window.__mockPrefs }); },
			updateSettings: function(p) {
				window.__mockPrefs = Object.assign({}, window.__mockPrefs, p);
				var snap = { state: "live", apiUrl: "https://api.23step.com", appUrl: "https://app.23step.com", hasToken: true, tokenPreview: "st_ab…1234", preferences: window.__mockPrefs };
				window.__settingsListeners.forEach(function(fn){ fn(window.__mockPrefs); });
				return Promise.resolve(snap);
			},
			resetBlinkSettings: function() {
				window.__mockPrefs = Object.assign({}, window.__mockPrefs, {
					stagePulseEnabled: true, stagePulseDurationSec: 2.3, blurRadiusPx: 6,
					startFlashEnabled: true, questionFlashEnabled: true, doneFlashEnabled: true, flashCount: 3, flashSpeedMs: 560,
					shotBlinkEnabled: true, shotPopupEnabled: true,
					startPopupsEnabled: true, questionPopupsEnabled: true, donePopupsEnabled: true,
					screenshotPopupsEnabled: true, backgroundShotPopupEnabled: true, shotPopupSec: 4.8
				});
				window.__settingsListeners.forEach(function(fn){ fn(window.__mockPrefs); });
				return Promise.resolve({ preferences: window.__mockPrefs });
			},
			saveConnection: function() { return Promise.resolve({ preferences: window.__mockPrefs }); },
			openSettingsWindow: function() {},
			previewEffect: function(kind) { window.__previewCalls.push(kind); },
			openExternal: function() {},
			setInteractive: function() {},
			setLayoutState: function() {},
			onPayload: function(fn) { window.__payloadListeners.push(fn); },
			onSettingsUpdated: function(fn) { window.__settingsListeners.push(fn); },
			onPreviewEffect: function() {},
			onConnectionState: function() {},
			onToggleExpand: function() {}
		};
	`
	staticFS := http.FileServer(http.Dir(desktopDir))
	fileServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/mock-bridge.js" {
			w.Header().Set("Content-Type", "application/javascript")
			_, _ = w.Write([]byte(mockBridgeJS))
			return
		}
		if r.URL.Path == "/settings.html" || r.URL.Path == "/index.html" {
			raw, err := os.ReadFile(filepath.Join(desktopDir, strings.TrimPrefix(r.URL.Path, "/")))
			if err != nil {
				http.NotFound(w, r)
				return
			}
			html := strings.Replace(string(raw), "</head>", `<script src="./mock-bridge.js"></script></head>`, 1)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(html))
			return
		}
		staticFS.ServeHTTP(w, r)
	}))
	t.Cleanup(fileServer.Close)

	chromeArgs := []string{"--force-device-scale-factor=1", "--remote-debugging-address=127.0.0.1"}
	if ln, err := net.Listen("tcp", "127.0.0.1:9222"); err == nil {
		_ = ln.Close()
		chromeArgs = append(chromeArgs, "--remote-debugging-port=9222")
	}
	port, ws, logBuf := launchChrome(t, chromeArgs...)
	setChromeWindow(t, port, ws, 540, 780)

	// 1. Verify desktop/settings.html quick presets (All, Questions & Screenshots, Quiet), Pop-up switches, and Test Question dot preview.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": fileServer.URL + "/settings.html"})
	time.Sleep(500 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.getElementById("notif-preset-summary").textContent === "All" && document.querySelectorAll("[data-notif-preset]").length === 3 && document.getElementById("pref-notify-start") === null && document.getElementById("pref-question-popups").checked === true && document.getElementById("pref-question-flash").checked === true`)

	evalJS(t, ws, `document.querySelector('[data-notif-preset="question_shot"]').click()`)
	waitJS(t, ws, `document.getElementById("notif-preset-summary").textContent === "Questions & Screenshots" && document.getElementById("pref-question-popups").checked === true && document.getElementById("pref-question-flash").checked === true && document.getElementById("pref-screenshot-popups").checked === true && document.getElementById("pref-shot-blink").checked === true && document.getElementById("pref-start-popups").checked === false && document.getElementById("pref-start-flash").checked === false && document.getElementById("pref-done-popups").checked === false && document.getElementById("pref-done-flash").checked === false`)

	evalJS(t, ws, `document.querySelector('[data-test="question"]').click()`)
	waitJS(t, ws, `document.getElementById("preview-dot").classList.contains("is-red") && window.__previewCalls.indexOf("question") >= 0`)
	time.Sleep(500 * time.Millisecond)

	// 2. Open desktop/index.html and test live event filtering directly via the inline bell notification drawer!
	setChromeWindow(t, port, ws, 420, 760)
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": fileServer.URL + "/index.html"})
	time.Sleep(500 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!window.__desktopOverlay`)

	// Expand panel, open inline notification drawer, verify only 3 presets exist, and select "Questions & Screenshots".
	evalJS(t, ws, `window.__desktopOverlay.expand(); document.querySelector("[data-notif-toggle]").click();`)
	waitJS(t, ws, `!document.querySelector("[data-notif-drawer]").hidden && document.querySelectorAll('[data-notif-drawer] [data-notif-preset]').length === 3`)
	evalJS(t, ws, `document.querySelector('[data-notif-drawer] [data-notif-preset="question_shot"]').click()`)
	waitJS(t, ws, `(function(){
		var btn = document.querySelector("[data-notif-toggle]");
		return window.__desktopOverlay.getNotifPreset() === "question_shot" &&
			!document.querySelector("[data-notif-badge]") &&
			!btn.classList.contains("is-filtered") &&
			btn.title === "Tune live notifications (Questions & Screenshots)" &&
			getComputedStyle(btn).color === "rgb(255, 255, 255)" &&
			document.querySelector("[data-notif-summary]").textContent === "Questions & Screenshots";
	})()`)
	// Verify bell returns to the same neutral muted color as adjacent header icon buttons when closed.
	evalJS(t, ws, `document.querySelector("[data-notif-toggle]").click()`)
	waitJS(t, ws, `(function(){
		var btn = document.querySelector("[data-notif-toggle]");
		var settingsBtn = document.querySelector("[data-open-settings]");
		return document.querySelector("[data-notif-drawer]").hidden &&
			getComputedStyle(btn).color === getComputedStyle(settingsBtn).color;
	})()`)
	evalJS(t, ws, `document.querySelector("[data-notif-toggle]").click()`)
	waitJS(t, ws, `!document.querySelector("[data-notif-drawer]").hidden`)
	time.Sleep(500 * time.Millisecond)

	// Initial empty snapshot marks renderer initialized.
	evalJS(t, ws, `window.__payloadListeners.forEach(function(fn){ fn({ reason: "snapshot", agents: [] }); })`)
	waitJS(t, ws, `document.querySelector("[data-shot-pop]").hidden === true`)

	// Emit helper for mock payloads.
	emit := func(payloadJS string) {
		t.Helper()
		evalJS(t, ws, `window.__payloadListeners.forEach(function(fn){ fn(`+payloadJS+`); })`)
	}

	// (a) Under "Questions & Screenshots": run_started MUST NOT pop up or blink, while screenshot DOES pop up!
	emit(`{ reason: "run_started", run_id: "r1", agents: [{ run_id: "r1", label: "Deploy API", prompt: "Deploy API to staging", visibility: "private", is_mine: true, running: true, finalized: false, stage: "thinking", stage_label: "Thinking", stage_color: "#a78bfa", activity: "Planning rollout", token_summary: "1.2k tokens", duration_label: "2s" }] }`)
	waitJS(t, ws, `document.querySelectorAll('[data-rail-dots] [data-run-id="r1"]').length === 1`)
	if evalJS(t, ws, `String(document.querySelector("[data-shot-pop]").hidden)`) != "true" {
		t.Fatalf("Questions & Screenshots preset must suppress start popup")
	}
	if evalJS(t, ws, `String(document.querySelector('[data-rail-dots] [data-run-id="r1"] .agent-dot').classList.contains("is-flash-yellow"))`) != "false" {
		t.Fatalf("Questions & Screenshots preset must suppress yellow start blink")
	}

	emit(`{ reason: "screenshot", run_id: "r1", agents: [{ run_id: "r1", label: "Deploy API", prompt: "Deploy API to staging", visibility: "private", is_mine: true, running: true, finalized: false, stage: "capturing", stage_label: "Capturing screen", stage_color: "#60a5fa", activity: "Checking UI", token_summary: "1.5k tokens", duration_label: "4s", latest_shot: { seq: 1, thumb_url: "data:image/svg+xml;charset=utf-8,%3Csvg%20xmlns%3D'http%3A//www.w3.org/2000/svg'%20width%3D'120'%20height%3D'80'%3E%3Crect%20width%3D'120'%20height%3D'80'%20fill%3D'%231d4ed8'/%3E%3C/svg%3E", caption: "Dashboard" } }] }`)
	waitJS(t, ws, `!document.querySelector("[data-shot-pop]").hidden && document.querySelector("[data-shot-pop]").getAttribute("data-flash-kind") === "shot" && !document.querySelector("[data-shot-thumb-wrap]").hidden`)

	// Unchecking Screenshots stage suppresses screenshot popup immediately and marks custom "Questions" summary.
	evalJS(t, ws, `var sChk = document.querySelector('[data-notif-drawer] [data-notif-stage="shot"]'); sChk.checked = false; sChk.dispatchEvent(new Event("change"));`)
	waitJS(t, ws, `window.__desktopOverlay.getNotifPreset() === "custom" && document.querySelector("[data-notif-summary]").textContent === "Questions" && document.querySelector("[data-shot-pop]").hidden === true`)
	emit(`{ reason: "screenshot", run_id: "r1", agents: [{ run_id: "r1", label: "Deploy API", prompt: "Deploy API to staging", visibility: "private", is_mine: true, running: true, finalized: false, stage: "capturing", stage_label: "Capturing screen", stage_color: "#60a5fa", activity: "Checking UI again", token_summary: "1.6k tokens", duration_label: "5s", latest_shot: { seq: 2, thumb_url: "data:image/svg+xml;charset=utf-8,%3Csvg%20xmlns%3D'http%3A//www.w3.org/2000/svg'%20width%3D'120'%20height%3D'80'%3E%3Crect%20width%3D'120'%20height%3D'80'%20fill%3D'%231d4ed8'/%3E%3C/svg%3E", caption: "Dashboard 2" } }] }`)
	if evalJS(t, ws, `String(document.querySelector("[data-shot-pop]").hidden)`) != "true" {
		t.Fatalf("Unchecked Screenshots stage must suppress screenshot popup")
	}
	if evalJS(t, ws, `String(document.querySelector('[data-rail-dots] [data-run-id="r1"] .agent-dot').classList.contains("is-shot-blink"))`) != "false" {
		t.Fatalf("Unchecked Screenshots stage must suppress screenshot shutter blink")
	}

	// (b) Agent asks a question (with askIn23step off by default) -> MUST open "question" popup with "View →" + continuous red dot blink,
	// while keeping the rail, card, and popup surfaces calm by default (questionSurfaceFlashEnabled=false).
	emit(`{ reason: "run_updated", run_id: "r1", agents: [{ run_id: "r1", label: "Deploy API", prompt: "Deploy API to staging", visibility: "private", is_mine: true, running: true, finalized: false, status: "waiting_for_user", stage: "waiting_for_user", stage_label: "Waiting for user", stage_color: "#f59e0b", activity: "Which cloud region?", token_summary: "1.8k tokens", duration_label: "6s", latest_shot: { seq: 1, thumb_url: "data:image/svg+xml;charset=utf-8,%3Csvg%20xmlns%3D'http%3A//www.w3.org/2000/svg'%20width%3D'120'%20height%3D'80'%3E%3Crect%20width%3D'120'%20height%3D'80'%20fill%3D'%231d4ed8'/%3E%3C/svg%3E", caption: "Dashboard" } }] }`)
	waitJS(t, ws, `!document.querySelector("[data-shot-pop]").hidden && document.querySelector("[data-shot-pop]").getAttribute("data-flash-kind") === "question" && document.querySelector("[data-shot-dot]").classList.contains("is-flash-red") && !document.querySelector("[data-shot-pop]").classList.contains("is-flash-red") && document.querySelector("[data-shot-link]").textContent.indexOf("View") === 0 && document.querySelector("[data-shot-thumb-wrap]").hidden === true && document.querySelector('[data-rail-dots] [data-run-id="r1"] .agent-dot').classList.contains("is-flash-red") && !document.querySelector('[data-dock-rail]').classList.contains("is-flash-red") && !document.querySelector('[data-agent-row="r1"]').classList.contains("is-flash-red")`)
	// Red dot blink MUST persist continuously (beyond the old ~1.8s 3-blink timer) until clicked or resumed!
	time.Sleep(2200 * time.Millisecond)
	if evalJS(t, ws, `String(document.querySelector('[data-rail-dots] [data-run-id="r1"] .agent-dot').classList.contains("is-flash-red") && !document.querySelector('[data-dock-rail]').classList.contains("is-flash-red") && !document.querySelector('[data-agent-row="r1"]').classList.contains("is-flash-red"))`) != "true" {
		t.Fatalf("red waiting dot blink expired prematurely or unexpectedly flashed surface by default")
	}
	// Opt-in toggle in bell drawer enables whole-widget red flash immediately.
	evalJS(t, ws, `var sf = document.querySelector('[data-notif-option="question_surface_flash"]'); sf.checked = true; sf.dispatchEvent(new Event("change"));`)
	waitJS(t, ws, `document.querySelector('[data-dock-rail]').classList.contains("is-flash-red") && document.querySelector('[data-agent-row="r1"]').classList.contains("is-flash-red") && document.querySelector("[data-shot-pop]").classList.contains("is-flash-red")`)
	// Clicking anywhere on the overlay (e.g. panel title, not the waiting item) stops blinking/flashing immediately while keeping the light steady red.
	evalJS(t, ws, `document.querySelector(".agent-panel-title").click()`)
	waitJS(t, ws, `!document.querySelector('[data-rail-dots] [data-run-id="r1"] .agent-dot').classList.contains("is-flash-red") && document.querySelector('[data-rail-dots] [data-run-id="r1"] .agent-dot').classList.contains("is-waiting") && !document.querySelector('[data-dock-rail]').classList.contains("is-flash-red") && !document.querySelector('[data-agent-row="r1"]').classList.contains("is-flash-red") && !document.querySelector('[data-shot-dot]').classList.contains("is-flash-red") && !document.querySelector('[data-shot-pop]').classList.contains("is-flash-red")`)
	desktopSteadyRed := evalJS(t, ws, `(function(){
		var rDot = document.querySelector('[data-rail-dots] [data-run-id="r1"] .agent-dot');
		var sDot = document.querySelector('[data-shot-dot]');
		var cs = getComputedStyle(rDot);
		var csBefore = getComputedStyle(rDot, "::before");
		var csAfter = getComputedStyle(rDot, "::after");
		var aMask = csAfter.maskImage || csAfter.webkitMaskImage || "none";
		return JSON.stringify({
			railBg: cs.backgroundColor,
			railAnim: cs.animationName,
			railBeforeAnim: csBefore.animationName,
			railAfterAnim: csAfter.animationName,
			railAfterBg: csAfter.backgroundColor,
			railAfterImg: csAfter.backgroundImage,
			railAfterMask: aMask,
			railAfterBorder: csAfter.borderTopWidth,
			railIcon: rDot.getAttribute("data-dot-icon") || "",
			railSvg: !!rDot.querySelector("svg.dot-status-icon circle"),
			shotIcon: sDot.getAttribute("data-dot-icon") || "",
			shotBg: getComputedStyle(sDot).backgroundColor
		});
	})()`)
	wantSteadyRed := `{"railBg":"rgb(239, 68, 68)","railAnim":"none","railBeforeAnim":"none","railAfterAnim":"none","railAfterBg":"rgb(239, 68, 68)","railAfterImg":"none","railAfterMask":"none","railAfterBorder":"0px","railIcon":"waiting","railSvg":true,"shotIcon":"waiting","shotBg":"rgb(239, 68, 68)"}`
	if desktopSteadyRed != wantSteadyRed {
		t.Fatalf("desktop waiting light after overlay click must stay steady red filled disc with ? icon:\ngot:  %s\nwant: %s", desktopSteadyRed, wantSteadyRed)
	}
	saveShot(t, ws, "desktop-waiting-steady-red-after-click.png")

	// (c) User answers question -> popup MUST hide immediately (must NOT morph into "start" popup) and waiting icon clears.
	emit(`{ reason: "run_updated", run_id: "r1", agents: [{ run_id: "r1", label: "Deploy API", prompt: "Deploy API to staging", visibility: "private", is_mine: true, running: true, finalized: false, status: "running", stage: "thinking", stage_label: "Thinking", stage_color: "#a78bfa", activity: "Applying config", token_summary: "2.1k tokens", duration_label: "9s" }] }`)
	waitJS(t, ws, `document.querySelector("[data-shot-pop]").hidden === true && !document.querySelector('[data-rail-dots] [data-run-id="r1"] .agent-dot').classList.contains("is-waiting") && !document.querySelector('[data-rail-dots] [data-run-id="r1"] .agent-dot').hasAttribute("data-dot-icon") && !document.querySelector('[data-rail-dots] [data-run-id="r1"] .agent-dot svg.dot-status-icon')`)

	// Turning whole-widget flash back OFF returns to light-only blink on the next waiting episode, and resuming clears it immediately.
	evalJS(t, ws, `var sf = document.querySelector('[data-notif-option="question_surface_flash"]'); sf.checked = false; sf.dispatchEvent(new Event("change"));`)
	emit(`{ reason: "run_updated", run_id: "r1", agents: [{ run_id: "r1", label: "Deploy API", prompt: "Deploy API to staging", visibility: "private", is_mine: true, running: true, finalized: false, status: "waiting_for_user", stage: "waiting_for_user", stage_label: "Waiting for user", stage_color: "#f59e0b", activity: "Confirm canary traffic?", token_summary: "2.2k tokens", duration_label: "10s" }] }`)
	waitJS(t, ws, `document.querySelector('[data-rail-dots] [data-run-id="r1"] .agent-dot').classList.contains("is-flash-red") && !document.querySelector('[data-dock-rail]').classList.contains("is-flash-red")`)
	emit(`{ reason: "run_updated", run_id: "r1", agents: [{ run_id: "r1", label: "Deploy API", prompt: "Deploy API to staging", visibility: "private", is_mine: true, running: true, finalized: false, status: "running", stage: "thinking", stage_label: "Thinking", stage_color: "#a78bfa", activity: "Rolling out canary", token_summary: "2.3k tokens", duration_label: "11s" }] }`)
	waitJS(t, ws, `!document.querySelector('[data-rail-dots] [data-run-id="r1"] .agent-dot').classList.contains("is-flash-red") && !document.querySelector('[data-rail-dots] [data-run-id="r1"] .agent-dot').classList.contains("is-waiting") && !document.querySelector('[data-dock-rail]').classList.contains("is-flash-red") && document.querySelector("[data-shot-pop]").hidden === true`)

	// (d) Run completes under "Questions only" -> MUST NOT open done popup or flash blue!
	emit(`{ reason: "run_completed", run_id: "r1", agents: [{ run_id: "r1", label: "Deploy API", prompt: "Deploy API to staging", visibility: "private", is_mine: true, running: false, finalized: true, status: "completed", status_label: "Completed", stage: "completed", stage_label: "Completed", stage_color: "#38bdf8", token_summary: "2.5k tokens", duration_label: "12s" }] }`)
	if evalJS(t, ws, `String(document.querySelector("[data-shot-pop]").hidden)`) != "true" {
		t.Fatalf("Questions-only mode must suppress completion popup")
	}

	// (e) Switch inline drawer to Quiet then enable only Completed stage: start + question suppressed, completion fires blue popup + blink!
	evalJS(t, ws, `document.querySelector('[data-notif-drawer] [data-notif-preset="quiet"]').click()`)
	waitJS(t, ws, `window.__desktopOverlay.getNotifPreset() === "quiet" && document.querySelector("[data-notif-summary]").textContent === "Quiet"`)
	evalJS(t, ws, `var dChk = document.querySelector('[data-notif-drawer] [data-notif-stage="done"]'); dChk.checked = true; dChk.dispatchEvent(new Event("change"));`)
	waitJS(t, ws, `window.__desktopOverlay.getNotifPreset() === "custom" && document.querySelector("[data-notif-summary]").textContent === "Done"`)
	emit(`{ reason: "run_started", run_id: "r2", agents: [{ run_id: "r2", label: "Run Migrations", prompt: "Run DB migrations", visibility: "private", is_mine: true, running: true, finalized: false, stage: "thinking", stage_label: "Thinking", stage_color: "#34d399", activity: "Checking schema", token_summary: "800 tokens", duration_label: "1s" }] }`)
	emit(`{ reason: "run_updated", run_id: "r2", agents: [{ run_id: "r2", label: "Run Migrations", prompt: "Run DB migrations", visibility: "private", is_mine: true, running: true, finalized: false, status: "waiting_for_user", stage: "waiting_for_user", stage_label: "Waiting for user", stage_color: "#ef4444", activity: "Confirm drop column?", token_summary: "1.0k tokens", duration_label: "3s" }] }`)
	if evalJS(t, ws, `String(document.querySelector("[data-shot-pop]").hidden)`) != "true" {
		t.Fatalf("Completed-only custom mode must suppress start & question popups")
	}
	if evalJS(t, ws, `String(document.querySelector('[data-rail-dots] [data-run-id="r2"] .agent-dot').classList.contains("is-flash-red"))`) != "false" {
		t.Fatalf("Completed-only custom mode must suppress red waiting flash")
	}
	emit(`{ reason: "run_completed", run_id: "r2", agents: [{ run_id: "r2", label: "Run Migrations", prompt: "Run DB migrations", visibility: "private", is_mine: true, running: false, finalized: true, status: "completed", status_label: "Completed", stage: "completed", stage_label: "Completed", stage_color: "#38bdf8", token_summary: "1.4k tokens", duration_label: "5s" }] }`)
	waitJS(t, ws, `!document.querySelector("[data-shot-pop]").hidden && document.querySelector("[data-shot-pop]").getAttribute("data-flash-kind") === "done" && document.querySelector('[data-rail-dots] [data-run-id="r2"] .agent-dot').classList.contains("is-flash-blue")`)

	// (f) Live reconciliation: switching preset to "Questions & Screenshots" immediately hides open "done" popup!
	evalJS(t, ws, `document.querySelector('[data-notif-drawer] [data-notif-preset="question_shot"]').click()`)
	waitJS(t, ws, `window.__desktopOverlay.getNotifPreset() === "question_shot" && document.querySelector("[data-notif-summary]").textContent === "Questions & Screenshots" && document.querySelector("[data-shot-pop]").hidden === true`)

	// Under "Questions & Screenshots" preset: start is suppressed, screenshot opens shot popup, and question opens question popup.
	emit(`{ reason: "run_started", run_id: "r3", agents: [{ run_id: "r3", label: "Browser Check", prompt: "Check login page", visibility: "private", is_mine: true, running: true, finalized: false, stage: "thinking", stage_label: "Thinking", stage_color: "#a78bfa", activity: "Opening page", token_summary: "500 tokens", duration_label: "1s" }] }`)
	if evalJS(t, ws, `String(document.querySelector("[data-shot-pop]").hidden)`) != "true" {
		t.Fatalf("Questions & Screenshots preset must suppress start popup")
	}
	emit(`{ reason: "screenshot", run_id: "r3", agents: [{ run_id: "r3", label: "Browser Check", prompt: "Check login page", visibility: "private", is_mine: true, running: true, finalized: false, stage: "capturing", stage_label: "Capturing screen", stage_color: "#60a5fa", activity: "Login page", token_summary: "900 tokens", duration_label: "3s", latest_shot: { seq: 1, thumb_url: "data:image/svg+xml;charset=utf-8,%3Csvg%20xmlns%3D'http%3A//www.w3.org/2000/svg'%20width%3D'120'%20height%3D'80'%3E%3Crect%20width%3D'120'%20height%3D'80'%20fill%3D'%230f766e'/%3E%3C/svg%3E", caption: "Login screen" } }] }`)
	waitJS(t, ws, `!document.querySelector("[data-shot-pop]").hidden && document.querySelector("[data-shot-pop]").getAttribute("data-flash-kind") === "shot" && !document.querySelector("[data-shot-thumb-wrap]").hidden`)

	emit(`{ reason: "run_updated", run_id: "r3", agents: [{ run_id: "r3", label: "Browser Check", prompt: "Check login page", visibility: "private", is_mine: true, running: true, finalized: false, status: "waiting_for_user", stage: "waiting_for_user", stage_label: "Waiting for user", stage_color: "#f59e0b", activity: "Use OAuth or password?", token_summary: "1.1k tokens", duration_label: "5s" }] }`)
	waitJS(t, ws, `!document.querySelector("[data-shot-pop]").hidden && document.querySelector("[data-shot-pop]").getAttribute("data-flash-kind") === "question"`)

	// (g) Custom mix: toggle "Completed" checkbox ON alongside Questions & Screenshots -> custom combo reports cleanly.
	evalJS(t, ws, `var dMix = document.querySelector('[data-notif-drawer] [data-notif-stage="done"]'); dMix.checked = true; dMix.dispatchEvent(new Event("change"));`)
	waitJS(t, ws, `window.__desktopOverlay.getNotifPreset() === "custom" && document.querySelector("[data-notif-summary]").textContent === "Questions, Done, Shots"`)

	// Blinks-only mode: shotPopupEnabled=false hides open popup, and completion still blinks blue without popup.
	evalJS(t, ws, `window.step23Desktop.updateSettings({ shotPopupEnabled: false, doneFlashEnabled: true })`)
	waitJS(t, ws, `document.querySelector("[data-shot-pop]").hidden === true && document.querySelector("[data-notif-summary]").textContent === "Blinks only"`)
	emit(`{ reason: "run_completed", run_id: "r3", agents: [{ run_id: "r3", label: "Browser Check", prompt: "Check login page", visibility: "private", is_mine: true, running: false, finalized: true, status: "completed", status_label: "Completed", stage: "completed", stage_label: "Completed", stage_color: "#38bdf8", token_summary: "1.5k tokens", duration_label: "8s" }] }`)
	waitJS(t, ws, `document.querySelector('[data-rail-dots] [data-run-id="r3"] .agent-dot').classList.contains("is-flash-blue") && document.querySelector("[data-shot-pop]").hidden === true`)
	time.Sleep(400 * time.Millisecond)
}

func TestWebLiveWidgetNotificationTuningBrowser(t *testing.T) {
	requireChrome(t)
	srv, err := New(Config{
		Token:      testToken,
		MediaKey:   testMediaKey,
		Storage:    "local",
		LocalDir:   t.TempDir(),
		OwnerEmail: testOwner,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })
	seedStep(t, ts)

	chromeArgs := []string{"--force-device-scale-factor=1", "--remote-debugging-address=127.0.0.1"}
	if ln, err := net.Listen("tcp", "127.0.0.1:9222"); err == nil {
		_ = ln.Close()
		chromeArgs = append(chromeArgs, "--remote-debugging-port=9222")
	}
	port, ws, logBuf := launchChrome(t, chromeArgs...)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	setChromeWindow(t, port, ws, 1280, 820)

	// 1. Navigate to /app/runs, open the live widget's inline bell drawer, and select "Questions" only!
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/runs"})
	time.Sleep(500 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!(window.__agentDock && document.querySelector("[data-notif-toggle]"))`)

	evalJS(t, ws, `window.__agentDock.expand(); document.querySelector("[data-notif-toggle]").click();`)
	waitJS(t, ws, `!document.querySelector("[data-notif-drawer]").hidden && document.querySelectorAll('[data-notif-drawer] [data-notif-preset]').length === 3`)
	evalJS(t, ws, `document.querySelector('[data-notif-drawer] [data-notif-preset="question_shot"]').click()`)
	waitJS(t, ws, `(function(){
		var btn = document.querySelector("[data-notif-toggle]");
		return window.__agentDock.getNotifPreset() === "question_shot" &&
			!document.querySelector("[data-notif-badge]") &&
			!btn.classList.contains("is-filtered") &&
			btn.title === "Tune live notifications (Questions & Screenshots)" &&
			getComputedStyle(btn).color === "rgb(255, 255, 255)" &&
			document.querySelector("[data-notif-summary]").textContent === "Questions & Screenshots";
	})()`)
	// Verify bell stays neutral (matching adjacent icon button color) when the drawer is closed.
	evalJS(t, ws, `document.querySelector("[data-notif-toggle]").click()`)
	waitJS(t, ws, `(function(){
		var btn = document.querySelector("[data-notif-toggle]");
		var settingsBtn = document.querySelector("[data-open-settings]");
		return document.querySelector("[data-notif-drawer]").hidden &&
			getComputedStyle(btn).color === getComputedStyle(settingsBtn).color;
	})()`)
	evalJS(t, ws, `document.querySelector("[data-notif-toggle]").click()`)
	waitJS(t, ws, `!document.querySelector("[data-notif-drawer]").hidden`)
	// Wait briefly for POST /app/live/preferences to finish writing to DB.
	time.Sleep(400 * time.Millisecond)

	// Verify DB persisted the tuned notification prefs from the live widget on /app/runs!
	rawUIPrefs, err := srv.accounts.MemberUIPrefs(context.Background(), "org_23step", testOwner)
	if err != nil {
		t.Fatal(err)
	}
	var savedPrefs webUIPrefs
	if err := json.Unmarshal([]byte(rawUIPrefs), &savedPrefs); err != nil {
		t.Fatalf("expected valid ui_prefs JSON in DB, got %q: %v", rawUIPrefs, err)
	}
	if !savedPrefs.QuestionPopupsEnabled || !savedPrefs.QuestionFlashEnabled || !savedPrefs.ScreenshotPopupsEnabled || !savedPrefs.ShotBlinkEnabled || savedPrefs.StartPopupsEnabled || savedPrefs.DonePopupsEnabled {
		t.Fatalf("unexpected persisted ui_prefs after widget Questions & Screenshots click: %+v", savedPrefs)
	}

	// 2. Drive a real live run: start -> screenshot -> AskUserQuestion -> answer -> finalize.
	createRes := authed(t, ts, http.MethodPost, "/runs", `{
		"screen_w": 1280,
		"screen_h": 720,
		"scale": 1,
		"session_id": "web-tune-sess-1",
		"prompt": "Configure staging database failover"
	}`)
	var created contract.CreateRunResponse
	if err := decodeJSON(t, createRes, &created); err != nil {
		t.Fatal(err)
	}
	evalJS(t, ws, `window.__step23Live && window.__step23Live.refresh && window.__step23Live.refresh()`)
	waitJS(t, ws, `document.querySelectorAll('[data-rail-dots] [data-run-id="`+created.RunID+`"]').length === 1`)
	if evalJS(t, ws, `String(document.querySelector("[data-shot-pop]").hidden)`) != "true" {
		t.Fatalf("web live widget in Questions & Screenshots mode must suppress start popup")
	}

	// Upload screenshot -> opens shot popup under Questions & Screenshots!
	up := postFrame(t, ts, created.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: time.Now().UTC().Format(time.RFC3339Nano),
		X: 120, Y: 120, WindowTitle: "Cloud Console", App: "Chrome",
	}, false)
	putPNG(t, up.UploadURL, tinyPNG(t))
	evalJS(t, ws, `window.__step23Live && window.__step23Live.refresh && window.__step23Live.refresh()`)
	waitJS(t, ws, `!document.querySelector("[data-shot-pop]").hidden && document.querySelector("[data-shot-pop]").getAttribute("data-flash-kind") === "shot"`)

	// Emit AskUserQuestion (with askIn23step off by default) -> MUST pop open "question" card with "View →" (linking to the question step) and continuous red flash!
	sendAskSpan := func(spanByte byte, hookEvent, toolName, argsJSON, resultText string) {
		t.Helper()
		nowNano := time.Now().UnixNano()
		attrs := []*commonpb.KeyValue{
			{Key: "step23.session_id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "web-tune-sess-1"}}},
			{Key: "gen_ai.client.hook.event", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: hookEvent}}},
			{Key: "gen_ai.client.name", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "claude-code"}}},
			{Key: "gen_ai.tool.name", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: toolName}}},
		}
		if argsJSON != "" {
			attrs = append(attrs, &commonpb.KeyValue{Key: "gen_ai.tool.call.arguments", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: argsJSON}}})
		}
		if resultText != "" {
			attrs = append(attrs, &commonpb.KeyValue{Key: "gen_ai.tool.call.result", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: resultText}}})
		}
		req := &colltrace.ExportTraceServiceRequest{
			ResourceSpans: []*tracepb.ResourceSpans{{
				Resource: &resourcepb.Resource{
					Attributes: []*commonpb.KeyValue{
						{Key: "step23.run_id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: created.RunID}}},
					},
				},
				ScopeSpans: []*tracepb.ScopeSpans{{
					Spans: []*tracepb.Span{{
						TraceId:           bytes.Repeat([]byte{0x55}, 16),
						SpanId:            bytes.Repeat([]byte{spanByte}, 8),
						Name:              "gen_ai.client.hook." + hookEvent,
						StartTimeUnixNano: uint64(nowNano),
						EndTimeUnixNano:   uint64(nowNano + int64(25*time.Millisecond)),
						Attributes:        attrs,
					}},
				}},
			}},
		}
		raw, merr := protojson.Marshal(req)
		if merr != nil {
			t.Fatal(merr)
		}
		res := authed(t, ts, http.MethodPost, "/v1/traces", string(raw))
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("OTLP post status = %d", res.StatusCode)
		}
	}

	sendAskSpan(0x11, "PreToolUse", "AskUserQuestion", `{"questions":[{"question":"Failover to us-east1 or eu-west1?"}]}`, "")
	evalJS(t, ws, `window.__step23Live && window.__step23Live.refresh && window.__step23Live.refresh()`)
	waitJS(t, ws, `!document.querySelector("[data-shot-pop]").hidden && document.querySelector("[data-shot-pop]").getAttribute("data-flash-kind") === "question" && document.querySelector("[data-shot-dot]").classList.contains("is-flash-red") && !document.querySelector("[data-shot-pop]").classList.contains("is-flash-red") && document.querySelector("[data-shot-link]").textContent.indexOf("View") === 0 && document.querySelector("[data-shot-link]").getAttribute("href").indexOf("focus=question") >= 0 && document.querySelector("[data-shot-caption]").textContent.indexOf("Failover to us-east1 or eu-west1?") >= 0 && document.querySelector('[data-rail-dots] [data-run-id="`+created.RunID+`"] .agent-dot').classList.contains("is-flash-red") && !document.querySelector('[data-dock-rail]').classList.contains("is-flash-red") && !document.querySelector('[data-agent-row="`+created.RunID+`"]').classList.contains("is-flash-red")`)
	// Red dot blink stays active past 2.2s until clicked or resumed, while surfaces stay calm by default.
	time.Sleep(2200 * time.Millisecond)
	if evalJS(t, ws, `String(document.querySelector('[data-rail-dots] [data-run-id="`+created.RunID+`"] .agent-dot').classList.contains("is-flash-red") && !document.querySelector('[data-dock-rail]').classList.contains("is-flash-red"))`) != "true" {
		t.Fatalf("web live widget red waiting dot blink expired before click or resume, or unexpectedly flashed rail by default")
	}
	// Opt-in whole-widget flash toggle immediately lights up the rail, row, and question popup.
	evalJS(t, ws, `var sf = document.querySelector('[data-notif-option="question_surface_flash"]'); sf.checked = true; sf.dispatchEvent(new Event("change"));`)
	waitJS(t, ws, `document.querySelector('[data-dock-rail]').classList.contains("is-flash-red") && document.querySelector('[data-agent-row="`+created.RunID+`"]').classList.contains("is-flash-red") && document.querySelector("[data-shot-pop]").classList.contains("is-flash-red")`)
	// Clicking anywhere on the overlay (e.g. panel title, not the waiting row) clears the red flash immediately while keeping the light steady red.
	evalJS(t, ws, `document.querySelector(".agent-panel-title").click()`)
	waitJS(t, ws, `!document.querySelector('[data-rail-dots] [data-run-id="`+created.RunID+`"] .agent-dot').classList.contains("is-flash-red") && document.querySelector('[data-rail-dots] [data-run-id="`+created.RunID+`"] .agent-dot').classList.contains("is-waiting") && !document.querySelector('[data-dock-rail]').classList.contains("is-flash-red") && !document.querySelector('[data-shot-dot]').classList.contains("is-flash-red") && !document.querySelector('[data-shot-pop]').classList.contains("is-flash-red")`)
	webSteadyRed := evalJS(t, ws, `(function(){
		var rDot = document.querySelector('[data-rail-dots] [data-run-id="`+created.RunID+`"] .agent-dot');
		var sDot = document.querySelector('[data-shot-dot]');
		var cs = getComputedStyle(rDot);
		var csBefore = getComputedStyle(rDot, "::before");
		var csAfter = getComputedStyle(rDot, "::after");
		return JSON.stringify({
			railBg: cs.backgroundColor,
			railAnim: cs.animationName,
			railBeforeAnim: csBefore.animationName,
			railAfterAnim: csAfter.animationName,
			shotBg: getComputedStyle(sDot).backgroundColor
		});
	})()`)
	wantWebSteadyRed := `{"railBg":"rgb(239, 68, 68)","railAnim":"none","railBeforeAnim":"none","railAfterAnim":"none","shotBg":"rgb(239, 68, 68)"}`
	if webSteadyRed != wantWebSteadyRed {
		t.Fatalf("web waiting light after overlay click must stay steady red without blinking:\ngot:  %s\nwant: %s", webSteadyRed, wantWebSteadyRed)
	}
	saveShot(t, ws, "web-waiting-steady-red-after-click.png")

	// Answer the question -> popup dismisses cleanly instead of morphing into "start".
	sendAskSpan(0x12, "PostToolUse", "AskUserQuestion", "", "eu-west1")
	evalJS(t, ws, `window.__step23Live && window.__step23Live.refresh && window.__step23Live.refresh()`)
	waitJS(t, ws, `document.querySelector("[data-shot-pop]").hidden === true && !document.querySelector('[data-rail-dots] [data-run-id="`+created.RunID+`"] .agent-dot').classList.contains("is-waiting")`)

	// Second question re-triggers whole-widget red flash (since opt-in is enabled), and answering WITHOUT clicking clears both flash and waiting.
	sendAskSpan(0x13, "PreToolUse", "AskUserQuestion", `{"questions":[{"question":"Also drain read replicas?"}]}`, "")
	evalJS(t, ws, `window.__step23Live && window.__step23Live.refresh && window.__step23Live.refresh()`)
	waitJS(t, ws, `document.querySelector('[data-rail-dots] [data-run-id="`+created.RunID+`"] .agent-dot').classList.contains("is-flash-red") && document.querySelector('[data-dock-rail]').classList.contains("is-flash-red")`)
	sendAskSpan(0x14, "PostToolUse", "AskUserQuestion", "", "Yes")
	evalJS(t, ws, `window.__step23Live && window.__step23Live.refresh && window.__step23Live.refresh()`)
	waitJS(t, ws, `document.querySelector("[data-shot-pop]").hidden === true && !document.querySelector('[data-rail-dots] [data-run-id="`+created.RunID+`"] .agent-dot').classList.contains("is-flash-red") && !document.querySelector('[data-rail-dots] [data-run-id="`+created.RunID+`"] .agent-dot').classList.contains("is-waiting") && !document.querySelector('[data-dock-rail]').classList.contains("is-flash-red")`)

	// Finalize -> remains silent under Questions-only.
	authed(t, ts, http.MethodPost, "/runs/"+created.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()
	evalJS(t, ws, `window.__step23Live && window.__step23Live.refresh && window.__step23Live.refresh()`)
	time.Sleep(350 * time.Millisecond)
	if evalJS(t, ws, `String(document.querySelector("[data-shot-pop]").hidden)`) != "true" {
		t.Fatalf("web live widget in Questions-only mode must suppress completion popup")
	}

	// 3. Clear localStorage and open /app/settings -> hydrates "Questions & Screenshots" + whole-widget opt-in from server DB, then test Quiet + Reset defaults.
	evalJS(t, ws, `localStorage.removeItem("step23_web_ui_prefs_v1")`)
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/settings#live-overlay-settings"})
	time.Sleep(500 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.getElementById("notif-preset-summary").textContent === "Questions & Screenshots" && document.getElementById("pref-question-popups").checked === true && document.getElementById("pref-question-surface-flash").checked === true && document.getElementById("pref-screenshot-popups").checked === true && document.getElementById("pref-start-popups").checked === false && document.getElementById("pref-done-popups").checked === false`)

	evalJS(t, ws, `document.querySelector('#live-overlay-settings [data-notif-preset="quiet"]').click()`)
	waitJS(t, ws, `document.getElementById("notif-preset-summary").textContent === "Quiet" && document.getElementById("pref-shot-popup").checked === false && document.getElementById("pref-done-popups").checked === false && document.getElementById("pref-question-popups").checked === false && document.getElementById("pref-screenshot-popups").checked === false && document.getElementById("pref-question-surface-flash").checked === true`)

	evalJS(t, ws, `document.getElementById("btn-reset-blink").click()`)
	waitJS(t, ws, `document.getElementById("notif-preset-summary").textContent === "Default" && document.getElementById("pref-start-popups").checked === false && document.getElementById("pref-question-popups").checked === true && document.getElementById("pref-question-surface-flash").checked === false && document.getElementById("pref-done-popups").checked === false && document.getElementById("pref-screenshot-popups").checked === true && document.getElementById("pref-start-flash").checked === true && document.getElementById("pref-question-flash").checked === true && document.getElementById("pref-done-flash").checked === true && document.getElementById("pref-shot-blink").checked === true`)
	time.Sleep(500 * time.Millisecond)
}

func TestSanitizeWebUIPrefsWidthAndDoneTiming(t *testing.T) {
	def, _ := sanitizeWebUIPrefs(nil)
	if def.PanelWidthPx != 400 {
		t.Fatalf("default PanelWidthPx = %d, want 400", def.PanelWidthPx)
	}
	if def.DonePopupSec != 12.0 {
		t.Fatalf("default DonePopupSec = %v, want 12.0", def.DonePopupSec)
	}
	if def.DockEdge != "right" || def.DockOffsetPct != 50 || def.DockLocked {
		t.Fatalf("default dock prefs = (%q, %v, %v), want (right, 50, false)", def.DockEdge, def.DockOffsetPct, def.DockLocked)
	}
	if !def.NotifyPrivate {
		t.Fatalf("default NotifyPrivate = %v, want true", def.NotifyPrivate)
	}
	if !def.ShotPopupEnabled || def.StartPopupsEnabled || !def.QuestionPopupsEnabled || def.DonePopupsEnabled || !def.ScreenshotPopupsEnabled || !def.BackgroundShotPopupEnabled {
		t.Fatalf("unexpected default popup flags: %+v", def)
	}
	if !def.StartFlashEnabled || !def.QuestionFlashEnabled || !def.DoneFlashEnabled || !def.ShotBlinkEnabled {
		t.Fatalf("unexpected default blink flags: %+v", def)
	}

	low, _ := sanitizeWebUIPrefs(json.RawMessage(`{"panelWidthPx":120,"donePopupSec":0.2,"dockEdge":"invalid","dockOffsetPct":-20}`))
	if low.PanelWidthPx != 320 || low.DonePopupSec != 2.0 || low.DockEdge != "right" || low.DockOffsetPct != 0 {
		t.Fatalf("clamped low = (%d, %v, %q, %v), want (320, 2.0, right, 0)", low.PanelWidthPx, low.DonePopupSec, low.DockEdge, low.DockOffsetPct)
	}

	high, _ := sanitizeWebUIPrefs(json.RawMessage(`{"panelWidthPx":980,"donePopupSec":180.5,"dockEdge":" LEFT ","dockOffsetPct":145.6,"dockLocked":true}`))
	if high.PanelWidthPx != 640 || high.DonePopupSec != 60.0 || high.DockEdge != "left" || high.DockOffsetPct != 100 || !high.DockLocked {
		t.Fatalf("clamped high = (%d, %v, %q, %v, %v), want (640, 60.0, left, 100, true)", high.PanelWidthPx, high.DonePopupSec, high.DockEdge, high.DockOffsetPct, high.DockLocked)
	}

	mid, raw := sanitizeWebUIPrefs(json.RawMessage(`{"panelWidthPx":528,"donePopupSec":22.5,"dockEdge":"bottom","dockOffsetPct":37.46,"dockLocked":false,"notifyPrivate":false}`))
	if mid.PanelWidthPx != 528 || mid.DonePopupSec != 22.5 || mid.DockEdge != "bottom" || mid.DockOffsetPct != 37.5 || mid.DockLocked || mid.NotifyPrivate {
		t.Fatalf("mid = (%d, %v, %q, %v, %v, %v), want (528, 22.5, bottom, 37.5, false, false)", mid.PanelWidthPx, mid.DonePopupSec, mid.DockEdge, mid.DockOffsetPct, mid.DockLocked, mid.NotifyPrivate)
	}
	if !strings.Contains(raw, `"panelWidthPx":528`) || !strings.Contains(raw, `"donePopupSec":22.5`) || !strings.Contains(raw, `"dockEdge":"bottom"`) || !strings.Contains(raw, `"dockOffsetPct":37.5`) || !strings.Contains(raw, `"dockLocked":false`) || !strings.Contains(raw, `"notifyPrivate":false`) {
		t.Fatalf("encoded prefs missing new fields: %s", raw)
	}
	merged, _ := mergeRawUIPrefs(raw, json.RawMessage(`{"donePopupsEnabled":true}`))
	if merged.NotifyPrivate || !merged.DonePopupsEnabled || !merged.ScreenshotPopupsEnabled || merged.StartPopupsEnabled {
		t.Fatalf("partial merge failed to preserve notifyPrivate=false or update donePopupsEnabled: %+v", merged)
	}
}

func TestLiveWidgetsDragOrientationAndLockBrowser(t *testing.T) {
	requireChrome(t)

	srv, err := New(Config{
		Token:      testToken,
		MediaKey:   testMediaKey,
		Storage:    "local",
		LocalDir:   t.TempDir(),
		OwnerEmail: testOwner,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	// Create an active run so rail dots, popovers, and expanded drawer cards render realistically.
	var created contract.CreateRunResponse
	res := authed(t, ts, http.MethodPost, "/runs", `{
		"screen_w": 1280,
		"screen_h": 720,
		"scale": 1,
		"session_id": "dock-drag-sess-1",
		"prompt": "Moveable live dock run",
		"harness": "cursor",
		"workspace": "/Users/alice/repo",
		"hostname": "alice-macbook"
	}`)
	if res.StatusCode != http.StatusCreated && res.StatusCode != http.StatusOK {
		t.Fatalf("POST /runs status = %d", res.StatusCode)
	}
	if err := decodeJSON(t, res, &created); err != nil {
		t.Fatal(err)
	}

	chromeArgs := []string{"--force-device-scale-factor=1", "--remote-debugging-address=127.0.0.1"}
	if ln, err := net.Listen("tcp", "127.0.0.1:9222"); err == nil {
		_ = ln.Close()
		chromeArgs = append(chromeArgs, "--remote-debugging-port=9222")
	}
	port, ws, logBuf := launchChrome(t, chromeArgs...)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name":  sessionCookie,
		"value": stepCookie(testOwner).Value,
		"url":   ts.URL,
	})
	setChromeWindow(t, port, ws, 1280, 860)

	// 1. Test Web Live Widget: drag up/down on right edge, snap to top/left/bottom, hover popover, expand drawer, and lock in Settings.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/steps"})
	time.Sleep(450 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.querySelector("[data-agent-dock]") && !!document.querySelector("[data-dock-drag]") && document.querySelectorAll("[data-rail-dots] .agent-dot-btn").length >= 1`)

	const dragHelperJS = `
		window.__simDockDrag = function(el, toX, toY) {
			var r = el.getBoundingClientRect();
			var startX = Math.round(r.left + r.width / 2);
			var startY = Math.round(r.top + r.height / 2);
			var steps = [
				[startX + Math.round((toX - startX) * 0.25), startY + Math.round((toY - startY) * 0.25)],
				[startX + Math.round((toX - startX) * 0.65), startY + Math.round((toY - startY) * 0.65)],
				[toX, toY]
			];
			el.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, cancelable: true, button: 0, pointerId: 1, clientX: startX, clientY: startY }));
			for (var i = 0; i < steps.length; i++) {
				window.dispatchEvent(new PointerEvent("pointermove", { bubbles: true, cancelable: true, button: 0, pointerId: 1, clientX: steps[i][0], clientY: steps[i][1] }));
			}
			window.dispatchEvent(new PointerEvent("pointerup", { bubbles: true, cancelable: true, button: 0, pointerId: 1, clientX: toX, clientY: toY }));
		};
	`
	evalJS(t, ws, dragHelperJS+`"ok"`)

	// Drag up along the right edge (stays on right, offset moves near top).
	evalJS(t, ws, `window.__simDockDrag(document.querySelector("[data-dock-drag]"), window.innerWidth - 16, Math.round(window.innerHeight * 0.16)); "ok"`)
	waitJS(t, ws, `document.querySelector("[data-agent-dock]").getAttribute("data-dock-edge") === "right" && window.__agentDock.getPrefs().dockOffsetPct < 25`)
	webRightUpY := evalJS(t, ws, `String(Math.round(document.querySelector("[data-dock-rail]").getBoundingClientRect().top))`)

	// Drag down along the right edge (stays on right, rail moves lower).
	evalJS(t, ws, `window.__simDockDrag(document.querySelector("[data-dock-drag]"), window.innerWidth - 16, Math.round(window.innerHeight * 0.82)); "ok"`)
	waitJS(t, ws, `document.querySelector("[data-agent-dock]").getAttribute("data-dock-edge") === "right" && window.__agentDock.getPrefs().dockOffsetPct > 70`)
	webRightDownCheck := evalJS(t, ws, `String(Math.round(document.querySelector("[data-dock-rail]").getBoundingClientRect().top) > `+webRightUpY+` + 200)`)
	if webRightDownCheck != "true" {
		t.Fatalf("expected web rail to move downward along right edge (upY=%s)", webRightUpY)
	}

	// Drag to top edge -> horizontal rail flush at top, expanded drawer opens below without overflow.
	evalJS(t, ws, `window.__simDockDrag(document.querySelector("[data-dock-drag]"), Math.round(window.innerWidth * 0.52), 20); "ok"`)
	waitJS(t, ws, `document.querySelector("[data-agent-dock]").getAttribute("data-dock-edge") === "top"`)
	evalJS(t, ws, `window.__agentDock.expand(); "ok"`)
	waitJS(t, ws, `document.querySelector("[data-agent-dock]").getAttribute("data-expanded") === "true"`)
	topGeo := evalJS(t, ws, `(function(){
		var rail = document.querySelector("[data-dock-rail]").getBoundingClientRect();
		var panel = document.querySelector("[data-dock-panel]").getBoundingClientRect();
		return JSON.stringify({
			railHorizontal: rail.width > rail.height,
			railAtTop: rail.top <= 4,
			panelBelowRail: panel.top >= rail.bottom - 1,
			panelInViewport: panel.left >= 0 && panel.right <= window.innerWidth + 1 && panel.bottom <= window.innerHeight + 1
		});
	})()`)
	if topGeo != `{"railHorizontal":true,"railAtTop":true,"panelBelowRail":true,"panelInViewport":true}` {
		t.Fatalf("unexpected web top-edge layout: %s", topGeo)
	}
	saveShot(t, ws, "web-dock-top-expanded.png")

	// Drag to left edge -> vertical rail flush at left, drawer opens to the right of rail.
	evalJS(t, ws, `window.__simDockDrag(document.querySelector("[data-dock-drag]"), 20, Math.round(window.innerHeight * 0.35)); "ok"`)
	waitJS(t, ws, `document.querySelector("[data-agent-dock]").getAttribute("data-dock-edge") === "left"`)
	leftGeo := evalJS(t, ws, `(function(){
		var rail = document.querySelector("[data-dock-rail]").getBoundingClientRect();
		var panel = document.querySelector("[data-dock-panel]").getBoundingClientRect();
		return JSON.stringify({
			railVertical: rail.height > rail.width,
			railAtLeft: rail.left <= 4,
			panelRightOfRail: panel.left >= rail.right - 1,
			panelInViewport: panel.right <= window.innerWidth + 1 && panel.bottom <= window.innerHeight + 1
		});
	})()`)
	if leftGeo != `{"railVertical":true,"railAtLeft":true,"panelRightOfRail":true,"panelInViewport":true}` {
		t.Fatalf("unexpected web left-edge layout: %s", leftGeo)
	}
	saveShot(t, ws, "web-dock-left-expanded.png")

	// Collapse and drag to bottom edge -> horizontal rail flush at bottom, hover dot opens popover ABOVE rail.
	evalJS(t, ws, `window.__agentDock.collapse(); "ok"`)
	evalJS(t, ws, `window.__simDockDrag(document.querySelector("[data-dock-drag]"), Math.round(window.innerWidth * 0.48), window.innerHeight - 18); "ok"`)
	waitJS(t, ws, `document.querySelector("[data-agent-dock]").getAttribute("data-dock-edge") === "bottom"`)
	evalJS(t, ws, `window.__agentDock.hoverDot("`+created.RunID+`"); "ok"`)
	waitJS(t, ws, `!document.querySelector("[data-dot-popover]").hidden`)
	bottomGeo := evalJS(t, ws, `(function(){
		var rail = document.querySelector("[data-dock-rail]").getBoundingClientRect();
		var pop = document.querySelector("[data-dot-popover]").getBoundingClientRect();
		return JSON.stringify({
			railHorizontal: rail.width > rail.height,
			railAtBottom: rail.bottom >= window.innerHeight - 4,
			popAboveRail: pop.bottom <= rail.top + 1,
			popInViewport: pop.left >= 0 && pop.right <= window.innerWidth + 1 && pop.top >= 0
		});
	})()`)
	if bottomGeo != `{"railHorizontal":true,"railAtBottom":true,"popAboveRail":true,"popInViewport":true}` {
		t.Fatalf("unexpected web bottom-edge popover layout: %s", bottomGeo)
	}
	saveShot(t, ws, "web-dock-bottom-popover.png")

	// Wait for the debounced (120ms) POST /app/live/preferences save from the bottom-edge drag to land
	// on the server before navigating away (otherwise Page.navigate can abort the in-flight save under CI load).
	saveDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(saveDeadline) {
		sr := sessionReq(t, http.MethodGet, ts.URL+"/app/settings", "", testOwner)
		sb := readBody(t, sr)
		if strings.Contains(sb, `"dockEdge":"bottom"`) || strings.Contains(sb, `&#34;dockEdge&#34;:&#34;bottom&#34;`) || strings.Contains(sb, `\"dockEdge\":\"bottom\"`) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	// Open /app/settings -> verify Bottom edge button active, lock widget position, verify drag is blocked, then reset & unlock.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/settings#live-overlay-settings"})
	time.Sleep(450 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.getElementById("pref-dock-locked") && document.getElementById("live-overlay-settings").getAttribute("data-dock-bound") === "1"`)
	evalJS(t, ws, dragHelperJS+`"ok"`)
	waitJS(t, ws, `document.querySelector('[data-dock-edge-btn="bottom"]').classList.contains("is-active") && document.getElementById("pref-dock-locked").checked === false`)
	saveShot(t, ws, "web-settings-dock-position.png")

	// Toggle lock ON -> grip hides and drag attempts do not move widget.
	evalJS(t, ws, `var l = document.getElementById("pref-dock-locked"); l.checked = true; l.dispatchEvent(new Event("change", { bubbles: true })); "ok"`)
	waitJS(t, ws, `document.querySelector("[data-agent-dock]").getAttribute("data-dock-locked") === "true" && document.querySelector("[data-dock-drag]").getBoundingClientRect().width === 0`)
	evalJS(t, ws, `window.__simDockDrag(document.querySelector("[data-dock-rail]"), 24, 24); "ok"`)
	time.Sleep(150 * time.Millisecond)
	if got := evalJS(t, ws, `document.querySelector("[data-agent-dock]").getAttribute("data-dock-edge")`); got != "bottom" {
		t.Fatalf("locked web live widget should ignore drag, edge changed to %q", got)
	}

	// Settings edge selector & Reset button still work explicitly, and unlocking restores drag handle.
	evalJS(t, ws, `document.querySelector('[data-dock-edge-btn="left"]').click(); "ok"`)
	waitJS(t, ws, `document.querySelector("[data-agent-dock]").getAttribute("data-dock-edge") === "left"`)
	evalJS(t, ws, `document.getElementById("btn-reset-dock-pos").click(); "ok"`)
	waitJS(t, ws, `document.querySelector("[data-agent-dock]").getAttribute("data-dock-edge") === "right" && window.__agentDock.getPrefs().dockOffsetPct === 50`)
	evalJS(t, ws, `var l = document.getElementById("pref-dock-locked"); l.checked = false; l.dispatchEvent(new Event("change", { bubbles: true })); "ok"`)
	waitJS(t, ws, `document.querySelector("[data-agent-dock]").getAttribute("data-dock-locked") === "false" && document.querySelector("[data-dock-drag]").getBoundingClientRect().width > 0`)

	// 2. Test Desktop Overlay Live Widget & Desktop Settings in headless Chrome.
	desktopDir, err := filepath.Abs("../../../desktop")
	if err != nil {
		t.Fatal(err)
	}
	const desktopMockBridge = `
		window.__mockPrefs = {
			hideOverlay: false, showLogo: true, showProgressBar: false, panelWidthPx: 400,
			dockEdge: "right", dockOffsetPct: 50, dockLocked: false,
			notifyBackground: false, notifyPlugins: false, notifySquads: true, notifyTeams: true,
			stagePulseEnabled: true, stagePulseDurationSec: 2.3, blurRadiusPx: 6,
			startFlashEnabled: true, questionFlashEnabled: true, questionSurfaceFlashEnabled: false, doneFlashEnabled: true, flashCount: 3, flashSpeedMs: 560,
			shotBlinkEnabled: true, shotPopupEnabled: true, startPopupsEnabled: true, questionPopupsEnabled: true, donePopupsEnabled: true, screenshotPopupsEnabled: true, backgroundShotPopupEnabled: true,
			shotPopupSec: 4.8, donePopupSec: 12.0, autoUpdate: true
		};
		window.__payloadListeners = [];
		window.__settingsListeners = [];
		window.__layoutHistory = [];
		window.__updatedPatches = [];
		window.step23Desktop = {
			getSettings: function() {
				return Promise.resolve({
					apiUrl: "https://api.23step.com",
					appUrl: "https://app.23step.com",
					state: "live",
					hostname: "alice-macbook",
					hasToken: true,
					preferences: Object.assign({}, window.__mockPrefs)
				});
			},
			updateSettings: function(patch) {
				window.__updatedPatches.push(Object.assign({}, patch));
				Object.assign(window.__mockPrefs, patch);
				window.__settingsListeners.forEach(function(fn) {
					fn(Object.assign({}, window.__mockPrefs));
				});
				return Promise.resolve(Object.assign({}, window.__mockPrefs));
			},
			resetBlinkSettings: function() { return window.step23Desktop.getSettings(); },
			setInteractive: function() {},
			setLayoutState: function(st) { window.__layoutHistory.push(Object.assign({}, st)); },
			openExternal: function() {},
			openHarness: function() { return Promise.resolve({ ok: true, method: "uri" }); },
			openSettings: function() {},
			previewEffect: function() {},
			onPayload: function(fn) { window.__payloadListeners.push(fn); },
			onSettingsUpdated: function(fn) { window.__settingsListeners.push(fn); },
			onPreviewEffect: function() {},
			onConnectionState: function() {},
			onToggleExpand: function() {},
			onUpdateState: function() {}
		};
	`
	desktopSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/")
		if p == "" {
			p = "index.html"
		}
		if p == "mock-bridge.js" {
			w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
			_, _ = w.Write([]byte(desktopMockBridge))
			return
		}
		if p == "index.html" || p == "settings.html" {
			raw, readErr := os.ReadFile(filepath.Join(desktopDir, p))
			if readErr != nil {
				http.NotFound(w, r)
				return
			}
			body := strings.Replace(string(raw), "</head>", `<script src="./mock-bridge.js"></script></head>`, 1)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(body))
			return
		}
		http.FileServer(http.Dir(desktopDir)).ServeHTTP(w, r)
	}))
	t.Cleanup(desktopSrv.Close)

	setChromeWindow(t, port, ws, 1280, 860)
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": desktopSrv.URL + "/index.html"})
	time.Sleep(400 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!window.__desktopOverlay && !!document.querySelector("[data-dock-drag]")`)
	evalJS(t, ws, dragHelperJS+`
		window.__payloadListeners.forEach(function(fn) {
			fn({
				agents: [{
					run_id: "desk-run-1",
					session_id: "desk-sess-1",
					session_title: "Refactor auth middleware",
					label: "Update token refresh tests",
					prompt: "Update token refresh tests",
					run_url: "/app/runs/desk-run-1",
					visibility: "private",
					is_mine: true,
					hostname: "alice-macbook",
					harness: "cursor",
					harness_id: "cursor",
					harness_label: "Cursor",
					harness_url: "cursor://file/Users/alice/repo",
					harness_scope: "local",
					running: true,
					finalized: false,
					stage: "coding",
					stage_label: "Coding",
					stage_color: "#38bdf8",
					activity: "Editing auth_test.go",
					token_summary: "4.2k tokens",
					duration_label: "14s"
				}]
			});
		});
		"ok";
	`)
	waitJS(t, ws, `document.querySelectorAll("[data-rail-dots] .agent-dot-btn").length === 1`)

	// Drag desktop grip up along right edge -> reports dragging:true then dragging:false, persists offset.
	evalJS(t, ws, `window.__simDockDrag(document.querySelector("[data-dock-drag]"), window.innerWidth - 16, Math.round(window.innerHeight * 0.18)); "ok"`)
	waitJS(t, ws, `window.__desktopOverlay.getPrefs().dockEdge === "right" && window.__desktopOverlay.getPrefs().dockOffsetPct < 25 && window.__layoutHistory.some(function(s){ return s.dragging === true; }) && window.__layoutHistory[window.__layoutHistory.length - 1].dragging === false`)

	// Drag to top edge, expand, and capture screenshot.
	evalJS(t, ws, `window.__simDockDrag(document.querySelector("[data-dock-drag]"), Math.round(window.innerWidth * 0.5), 18); "ok"`)
	waitJS(t, ws, `document.querySelector("[data-agent-dock]").getAttribute("data-dock-edge") === "top"`)
	evalJS(t, ws, `window.__desktopOverlay.expand(); "ok"`)
	waitJS(t, ws, `document.querySelector("[data-agent-dock]").getAttribute("data-expanded") === "true"`)
	deskTopGeo := evalJS(t, ws, `(function(){
		var rail = document.querySelector("[data-dock-rail]").getBoundingClientRect();
		var panel = document.querySelector("[data-dock-panel]").getBoundingClientRect();
		return JSON.stringify({
			railHorizontal: rail.width > rail.height,
			railAtTop: rail.top <= 4,
			panelBelowRail: panel.top >= rail.bottom - 1,
			panelInViewport: panel.left >= 0 && panel.right <= window.innerWidth + 1 && panel.bottom <= window.innerHeight + 1
		});
	})()`)
	if deskTopGeo != `{"railHorizontal":true,"railAtTop":true,"panelBelowRail":true,"panelInViewport":true}` {
		t.Fatalf("unexpected desktop top-edge layout: %s", deskTopGeo)
	}
	saveShot(t, ws, "desktop-dock-top-expanded.png")

	// Drag to left edge and capture screenshot.
	evalJS(t, ws, `window.__simDockDrag(document.querySelector("[data-dock-drag]"), 18, Math.round(window.innerHeight * 0.42)); "ok"`)
	waitJS(t, ws, `document.querySelector("[data-agent-dock]").getAttribute("data-dock-edge") === "left"`)
	saveShot(t, ws, "desktop-dock-left-expanded.png")

	// Collapse, drag to bottom edge, hover dot -> popover above rail.
	evalJS(t, ws, `window.__desktopOverlay.collapse(); "ok"`)
	evalJS(t, ws, `window.__simDockDrag(document.querySelector("[data-dock-drag]"), Math.round(window.innerWidth * 0.52), window.innerHeight - 18); "ok"`)
	waitJS(t, ws, `document.querySelector("[data-agent-dock]").getAttribute("data-dock-edge") === "bottom"`)
	evalJS(t, ws, `window.__desktopOverlay.hoverDot("desk-run-1"); "ok"`)
	waitJS(t, ws, `!document.querySelector("[data-dot-popover]").hidden`)
	deskBottomGeo := evalJS(t, ws, `(function(){
		var rail = document.querySelector("[data-dock-rail]").getBoundingClientRect();
		var pop = document.querySelector("[data-dot-popover]").getBoundingClientRect();
		return JSON.stringify({
			railHorizontal: rail.width > rail.height,
			railAtBottom: rail.bottom >= window.innerHeight - 4,
			popAboveRail: pop.bottom <= rail.top + 1
		});
	})()`)
	if deskBottomGeo != `{"railHorizontal":true,"railAtBottom":true,"popAboveRail":true}` {
		t.Fatalf("unexpected desktop bottom-edge popover layout: %s", deskBottomGeo)
	}
	saveShot(t, ws, "desktop-dock-bottom-popover.png")

	// Lock desktop widget -> grip hidden, drag ignored.
	evalJS(t, ws, `window.step23Desktop.updateSettings({ dockLocked: true }); "ok"`)
	waitJS(t, ws, `document.querySelector("[data-agent-dock]").getAttribute("data-dock-locked") === "true" && document.querySelector("[data-dock-drag]").getBoundingClientRect().width === 0`)
	evalJS(t, ws, `window.__simDockDrag(document.querySelector("[data-dock-rail]"), 18, 18); "ok"`)
	time.Sleep(150 * time.Millisecond)
	if got := evalJS(t, ws, `document.querySelector("[data-agent-dock]").getAttribute("data-dock-edge")`); got != "bottom" {
		t.Fatalf("locked desktop overlay should ignore drag, edge changed to %q", got)
	}

	// Open Desktop Settings -> verify General tab position/lock controls & screenshot.
	setChromeWindow(t, port, ws, 548, 760)
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": desktopSrv.URL + "/settings.html"})
	time.Sleep(400 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.getElementById("pref-dock-locked") && !!document.getElementById("btn-reset-dock-pos") && document.querySelector('[data-dock-edge-btn="right"]').classList.contains("is-active")`)
	saveShot(t, ws, "desktop-settings-dock-position.png")
	evalJS(t, ws, `document.querySelector('[data-dock-edge-btn="top"]').click(); "ok"`)
	waitJS(t, ws, `window.__mockPrefs.dockEdge === "top" && document.querySelector('[data-dock-edge-btn="top"]').classList.contains("is-active")`)
	evalJS(t, ws, `var l = document.getElementById("pref-dock-locked"); l.checked = true; l.dispatchEvent(new Event("change", { bubbles: true })); "ok"`)
	waitJS(t, ws, `window.__mockPrefs.dockLocked === true`)
	evalJS(t, ws, `document.getElementById("btn-reset-dock-pos").click(); "ok"`)
	waitJS(t, ws, `window.__mockPrefs.dockEdge === "right" && window.__mockPrefs.dockOffsetPct === 50 && document.querySelector('[data-dock-edge-btn="right"]').classList.contains("is-active")`)
}

func TestDesktopLiveWidgetMonitorSettingBrowser(t *testing.T) {
	requireChrome(t)

	desktopDir, err := filepath.Abs("../../../desktop")
	if err != nil {
		t.Fatal(err)
	}

	const multiMonitorMockBridge = `
		window.__mockDisplays = [
			{
				id: "2077751267",
				index: 1,
				name: "DELL U2723QE",
				shortLabel: "Display 1 · DELL U2723QE",
				label: "Display 1 · DELL U2723QE (Left · 2560×1440)",
				resolution: "2560×1440",
				positionHint: "Left",
				isPrimary: false,
				bounds: { x: -2560, y: 0, width: 2560, height: 1440 },
				workArea: { x: -2560, y: 25, width: 2560, height: 1415 },
				scaleFactor: 1
			},
			{
				id: "1",
				index: 2,
				name: "Built-in Retina Display",
				shortLabel: "Display 2 · Built-in Retina Display",
				label: "Display 2 · Built-in Retina Display (Right · 1512×982 · Primary)",
				resolution: "1512×982",
				positionHint: "Right",
				isPrimary: true,
				bounds: { x: 0, y: 200, width: 1512, height: 982 },
				workArea: { x: 0, y: 238, width: 1512, height: 944 },
				scaleFactor: 2
			}
		];
		window.__mockPrefs = {
			hideOverlay: false, showLogo: true, showProgressBar: false, panelWidthPx: 400,
			dockEdge: "right", dockOffsetPct: 50, dockLocked: false, dockDisplayId: "",
			notifyBackground: false, notifyPlugins: false, notifySquads: true, notifyTeams: true,
			stagePulseEnabled: true, stagePulseDurationSec: 2.3, blurRadiusPx: 6,
			startFlashEnabled: true, questionFlashEnabled: true, questionSurfaceFlashEnabled: false, doneFlashEnabled: true, flashCount: 3, flashSpeedMs: 560,
			shotBlinkEnabled: true, shotPopupEnabled: true, startPopupsEnabled: true, questionPopupsEnabled: true, donePopupsEnabled: true, screenshotPopupsEnabled: true, backgroundShotPopupEnabled: true,
			shotPopupSec: 4.8, donePopupSec: 12.0, autoUpdate: true, skippedUpdateVersion: ""
		};
		window.__settingsListeners = [];
		window.__connListeners = [];
		window.__updatedPatches = [];
		window.__buildSnapshot = function() {
			var displays = window.__mockDisplays.slice();
			var primary = displays.find(function(d){ return d.isPrimary; }) || displays[0];
			var sel = window.__mockPrefs.dockDisplayId || "";
			var matched = sel ? displays.find(function(d){ return d.id === sel; }) : null;
			var active = matched || primary;
			var disconnected = !!sel && !matched;
			return {
				apiUrl: "https://api.23step.com",
				appUrl: "https://app.23step.com",
				state: "live",
				hostname: "alice-macbook",
				hasToken: true,
				workArea: active ? Object.assign({}, active.workArea) : { x: 0, y: 0, width: 1280, height: 800 },
				displays: displays,
				primaryDisplayId: primary ? primary.id : "",
				activeDisplayId: active ? active.id : "",
				isSelectedDisplayDisconnected: disconnected,
				preferences: Object.assign({}, window.__mockPrefs)
			};
		};
		window.step23Desktop = {
			getSettings: function() { return Promise.resolve(window.__buildSnapshot()); },
			updateSettings: function(patch) {
				window.__updatedPatches.push(Object.assign({}, patch));
				Object.assign(window.__mockPrefs, patch);
				var snap = window.__buildSnapshot();
				window.__settingsListeners.forEach(function(fn) {
					if (document.getElementById("pref-dock-display")) {
						fn(snap);
					} else {
						fn(Object.assign({}, snap.preferences, {
							workArea: snap.workArea,
							displays: snap.displays,
							activeDisplayId: snap.activeDisplayId
						}));
					}
				});
				return Promise.resolve(snap);
			},
			resetBlinkSettings: function() { return Promise.resolve(window.__buildSnapshot()); },
			setInteractive: function() {},
			setLayoutState: function() {},
			openExternal: function() {},
			openHarness: function() { return Promise.resolve({ ok: true, method: "uri" }); },
			openSettingsWindow: function() {},
			previewEffect: function() {},
			onPayload: function() {},
			onSettingsUpdated: function(fn) { window.__settingsListeners.push(fn); },
			onPreviewEffect: function() {},
			onConnectionState: function(fn) { window.__connListeners.push(fn); },
			onToggleExpand: function() {},
			onUpdateState: function() {}
		};
	`

	desktopSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/")
		if p == "" {
			p = "settings.html"
		}
		if p == "mock-bridge.js" {
			w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
			_, _ = w.Write([]byte(multiMonitorMockBridge))
			return
		}
		if p == "index.html" || p == "settings.html" {
			raw, readErr := os.ReadFile(filepath.Join(desktopDir, p))
			if readErr != nil {
				http.NotFound(w, r)
				return
			}
			body := strings.Replace(string(raw), "</head>", `<script src="./mock-bridge.js"></script></head>`, 1)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(body))
			return
		}
		http.FileServer(http.Dir(desktopDir)).ServeHTTP(w, r)
	}))
	t.Cleanup(desktopSrv.Close)

	chromeArgs := []string{"--force-device-scale-factor=1", "--remote-debugging-address=127.0.0.1"}
	if ln, err := net.Listen("tcp", "127.0.0.1:9222"); err == nil {
		_ = ln.Close()
		chromeArgs = append(chromeArgs, "--remote-debugging-port=9222")
	}
	port, ws, logBuf := launchChrome(t, chromeArgs...)

	// 1. Desktop Settings with 2 monitors: dropdown, visual arrangement map, Next monitor, and disconnected fallback.
	setChromeWindow(t, port, ws, 548, 820)
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": desktopSrv.URL + "/settings.html"})
	time.Sleep(400 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.getElementById("pref-dock-display") && document.querySelectorAll('#display-map [data-display-tile-id]').length === 2 && !document.getElementById("btn-next-display").hidden`)

	// Primary display tile ("1") starts active with dock bar on the right edge.
	waitJS(t, ws, `document.querySelector('[data-display-tile-id="1"]').classList.contains("is-active") && !!document.querySelector('[data-display-tile-id="1"] .display-tile-dock-bar[data-edge="right"]')`)

	// Click the Left external monitor tile -> dockDisplayId updates, tile & dropdown sync.
	evalJS(t, ws, `document.querySelector('[data-display-tile-id="2077751267"]').click(); "ok"`)
	waitJS(t, ws, `window.__mockPrefs.dockDisplayId === "2077751267" && document.getElementById("pref-dock-display").value === "2077751267" && document.querySelector('[data-display-tile-id="2077751267"]').classList.contains("is-active")`)

	// Changing dock orientation updates the live edge indicator on the active monitor tile.
	evalJS(t, ws, `document.querySelector('[data-dock-edge-btn="left"]').click(); "ok"`)
	waitJS(t, ws, `document.querySelector('[data-dock-edge-btn="left"]').classList.contains("is-active") && !!document.querySelector('[data-display-tile-id="2077751267"] .display-tile-dock-bar[data-edge="left"]')`)
	time.Sleep(180 * time.Millisecond)
	saveShot(t, ws, "desktop-settings-monitor-picker.png")

	// Next monitor button cycles back to Built-in Retina Display ("1").
	evalJS(t, ws, `document.getElementById("btn-next-display").click(); "ok"`)
	waitJS(t, ws, `window.__mockPrefs.dockDisplayId === "1" && document.querySelector('[data-display-tile-id="1"]').classList.contains("is-active")`)

	// Dropdown selection can switch back to external monitor and then to Primary (Auto).
	evalJS(t, ws, `var sel = document.getElementById("pref-dock-display"); sel.value = "2077751267"; sel.dispatchEvent(new Event("change", { bubbles: true })); "ok"`)
	waitJS(t, ws, `window.__mockPrefs.dockDisplayId === "2077751267"`)

	// Simulate unplugging the external monitor: saved preference is preserved & clearly marked disconnected.
	evalJS(t, ws, `
		window.__mockDisplays = window.__mockDisplays.filter(function(d){ return d.id === "1"; });
		var snap = window.__buildSnapshot();
		window.__settingsListeners.forEach(function(fn){ fn(snap); });
		"ok";
	`)
	waitJS(t, ws, `document.getElementById("display-map").hidden && document.getElementById("btn-next-display").hidden && document.getElementById("pref-dock-display").value === "2077751267" && /disconnected/i.test(document.getElementById("dock-display-desc").textContent)`)

	// Toggling another setting while saved monitor is unplugged must NOT wipe dockDisplayId.
	evalJS(t, ws, `var sl = document.getElementById("pref-show-logo"); sl.checked = false; sl.dispatchEvent(new Event("change", { bubbles: true })); "ok"`)
	waitJS(t, ws, `window.__mockPrefs.showLogo === false && window.__mockPrefs.dockDisplayId === "2077751267"`)

	// 2. Desktop Overlay Live Widget with 2 monitors: panel header quick-move button & negative-X workArea drag.
	setChromeWindow(t, port, ws, 520, 760)
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": desktopSrv.URL + "/index.html"})
	time.Sleep(400 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!window.__desktopOverlay && !!document.querySelector("[data-next-display]") && !document.querySelector("[data-next-display]").hidden`)
	evalJS(t, ws, `window.__desktopOverlay.expand(); "ok"`)
	waitJS(t, ws, `document.querySelector("[data-agent-dock]").getAttribute("data-expanded") === "true"`)
	saveShot(t, ws, "desktop-dock-monitor-btn.png")

	// Clicking panel header quick-move button switches from Primary ("1") to Left external ("2077751267").
	evalJS(t, ws, `document.querySelector("[data-next-display]").click(); "ok"`)
	waitJS(t, ws, `window.__mockPrefs.dockDisplayId === "2077751267" && window.__desktopOverlay.getPrefs().dockDisplayId === "2077751267"`)

	// Dragging on the negative-X external monitor (workArea.x = -2560, width = 2560) snaps to left edge when screenX = -2540.
	evalJS(t, ws, `(function(){
		var grip = document.querySelector("[data-dock-drag]");
		var r = grip.getBoundingClientRect();
		var sx = Math.round(r.left + r.width / 2);
		var sy = Math.round(r.top + r.height / 2);
		grip.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, cancelable: true, button: 0, pointerId: 1, clientX: sx, clientY: sy, screenX: -40, screenY: 600 }));
		window.dispatchEvent(new PointerEvent("pointermove", { bubbles: true, cancelable: true, button: 0, pointerId: 1, clientX: sx - 40, clientY: sy, screenX: -1200, screenY: 600 }));
		window.dispatchEvent(new PointerEvent("pointermove", { bubbles: true, cancelable: true, button: 0, pointerId: 1, clientX: 20, clientY: sy, screenX: -2540, screenY: 600 }));
		window.dispatchEvent(new PointerEvent("pointerup", { bubbles: true, cancelable: true, button: 0, pointerId: 1, clientX: 20, clientY: sy, screenX: -2540, screenY: 600 }));
		return "ok";
	})()`)
	waitJS(t, ws, `document.querySelector("[data-agent-dock]").getAttribute("data-dock-edge") === "left"`)

	// Unplugging back to 1 monitor hides the panel header quick-move button.
	evalJS(t, ws, `
		window.__mockDisplays = window.__mockDisplays.filter(function(d){ return d.id === "1"; });
		var snap = window.__buildSnapshot();
		window.__connListeners.forEach(function(fn){
			fn({ state: "live", detail: "", hostname: "alice-macbook", workArea: snap.workArea, displays: snap.displays, activeDisplayId: snap.activeDisplayId });
		});
		"ok";
	`)
	waitJS(t, ws, `document.querySelector("[data-next-display]").hidden === true`)
}

func TestDesktopLiveWidgetNotificationsTabBrowser(t *testing.T) {
	requireChrome(t)
	desktopDir, err := filepath.Abs("../../../desktop")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(desktopDir, "settings.html")); err != nil {
		t.Skipf("client/desktop not initialized: %v", err)
	}

	const mockBridgeJS = `
		window.__mockPrefs = {
			hideOverlay: false, showLogo: true, showProgressBar: false, panelWidthPx: 400,
			dockEdge: "right", dockOffsetPct: 50, dockLocked: false, dockDisplayId: "",
			notifyPrivate: true, notifyBackground: false, notifyPlugins: false, notifySquads: true, notifyTeams: true,
			stagePulseEnabled: true, stagePulseDurationSec: 2.3, blurRadiusPx: 6,
			startFlashEnabled: true, questionFlashEnabled: true, questionSurfaceFlashEnabled: false, doneFlashEnabled: true, flashCount: 3, flashSpeedMs: 560,
			shotBlinkEnabled: true, shotPopupEnabled: true,
			startPopupsEnabled: false, questionPopupsEnabled: true, donePopupsEnabled: false,
			screenshotPopupsEnabled: true, backgroundShotPopupEnabled: true, shotPopupSec: 4.8, donePopupSec: 12.0,
			autoUpdate: true, skippedUpdateVersion: ""
		};
		window.__payloadListeners = [];
		window.__settingsListeners = [];
		window.__selectTabListeners = [];
		window.__openSettingsCalls = [];
		window.__buildSnap = function() {
			return {
				state: "live", apiUrl: "https://api.23step.com", appUrl: "https://app.23step.com",
				hasToken: true, tokenPreview: "st_ab…1234", preferences: Object.assign({}, window.__mockPrefs)
			};
		};
		window.step23Desktop = {
			getSettings: function() { return Promise.resolve(window.__buildSnap()); },
			updateSettings: function(p) {
				window.__mockPrefs = Object.assign({}, window.__mockPrefs, p);
				var snap = window.__buildSnap();
				window.__settingsListeners.forEach(function(fn) {
					if (document.getElementById("panel-notifications")) fn(snap);
					else fn(Object.assign({}, window.__mockPrefs));
				});
				return Promise.resolve(snap);
			},
			resetBlinkSettings: function() {
				window.__mockPrefs = Object.assign({}, window.__mockPrefs, {
					stagePulseEnabled: true, stagePulseDurationSec: 2.3, blurRadiusPx: 6,
					startFlashEnabled: true, questionFlashEnabled: true, questionSurfaceFlashEnabled: false, doneFlashEnabled: true, flashCount: 3, flashSpeedMs: 560,
					shotBlinkEnabled: true, shotPopupEnabled: true,
					startPopupsEnabled: false, questionPopupsEnabled: true, donePopupsEnabled: false,
					screenshotPopupsEnabled: true, backgroundShotPopupEnabled: true, shotPopupSec: 4.8, donePopupSec: 12.0
				});
				var snap = window.__buildSnap();
				window.__settingsListeners.forEach(function(fn) {
					if (document.getElementById("panel-notifications")) fn(snap);
					else fn(Object.assign({}, window.__mockPrefs));
				});
				return Promise.resolve(snap);
			},
			saveConnection: function() { return Promise.resolve(window.__buildSnap()); },
			openSettingsWindow: function(tab) { window.__openSettingsCalls.push(tab || ""); },
			previewEffect: function() {},
			openExternal: function() {},
			setInteractive: function() {},
			setLayoutState: function() {},
			onPayload: function(fn) { window.__payloadListeners.push(fn); },
			onSettingsUpdated: function(fn) { window.__settingsListeners.push(fn); },
			onSelectTab: function(fn) { window.__selectTabListeners.push(fn); },
			onPreviewEffect: function() {},
			onConnectionState: function() {},
			onToggleExpand: function() {}
		};
	`

	staticFS := http.FileServer(http.Dir(desktopDir))
	fileServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/mock-bridge.js" {
			w.Header().Set("Content-Type", "application/javascript")
			_, _ = w.Write([]byte(mockBridgeJS))
			return
		}
		if r.URL.Path == "/settings.html" || r.URL.Path == "/index.html" {
			raw, err := os.ReadFile(filepath.Join(desktopDir, strings.TrimPrefix(r.URL.Path, "/")))
			if err != nil {
				http.NotFound(w, r)
				return
			}
			html := strings.Replace(string(raw), "</head>", `<script src="./mock-bridge.js"></script></head>`, 1)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(html))
			return
		}
		staticFS.ServeHTTP(w, r)
	}))
	t.Cleanup(fileServer.Close)

	chromeArgs := []string{"--force-device-scale-factor=1", "--remote-debugging-address=127.0.0.1"}
	if ln, err := net.Listen("tcp", "127.0.0.1:9222"); err == nil {
		_ = ln.Close()
		chromeArgs = append(chromeArgs, "--remote-debugging-port=9222")
	}
	port, ws, logBuf := launchChrome(t, chromeArgs...)
	setChromeWindow(t, port, ws, 588, 740)

	// 1. Open settings.html and verify Notifications tab exists, fits on one row, and switches cleanly.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": fileServer.URL + "/settings.html"})
	time.Sleep(450 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.getElementById("tab-notifications") && document.getElementById("panel-notifications").hidden === true`)

	tabLayout := evalJS(t, ws, `(function(){
		var nav = document.querySelector(".settings-tabs");
		var tabs = Array.from(document.querySelectorAll("[data-settings-tab]"));
		var top0 = tabs[0].getBoundingClientRect().top;
		var allOneRow = tabs.every(function(b){ return Math.abs(b.getBoundingClientRect().top - top0) < 2; });
		return JSON.stringify({ count: tabs.length, oneRow: allOneRow, overflows: nav.scrollWidth > nav.clientWidth + 1 });
	})()`)
	if tabLayout != `{"count":5,"oneRow":true,"overflows":false}` {
		t.Fatalf("unexpected settings tab layout: %s", tabLayout)
	}

	evalJS(t, ws, `document.querySelector('[data-settings-tab="notifications"]').click(); "ok"`)
	waitJS(t, ws, `document.getElementById("panel-notifications").hidden === false && document.getElementById("panel-general").hidden === true && document.getElementById("tab-popups") === null && document.getElementById("pref-notify-start") === null && document.getElementById("pref-notify-question") === null && document.getElementById("pref-notify-done") === null && document.getElementById("pref-notify-screenshots") === null && document.querySelectorAll("#panel-notifications [data-notif-preset]").length === 3 && document.getElementById("notif-preset-summary").textContent === "Default" && document.getElementById("pref-notify-private").checked === true && document.getElementById("pref-start-popups").checked === false && document.getElementById("pref-question-popups").checked === true && document.getElementById("pref-done-popups").checked === false && document.getElementById("pref-screenshot-popups").checked === true && document.getElementById("mode-notify-start").textContent === "Blinks only" && document.getElementById("mode-notify-question").textContent === "Popups & blinks" && document.getElementById("mode-notify-done").textContent === "Blinks only" && document.getElementById("mode-notify-screenshots").textContent === "Popups & blinks" && document.getElementById("pref-shot-popup").checked === true`)
	time.Sleep(180 * time.Millisecond)
	saveShot(t, ws, "desktop-settings-notifications-tab-top.png")
	evalJS(t, ws, `var m = document.querySelector(".settings-main"); m.scrollTop = m.scrollHeight; "ok"`)
	time.Sleep(100 * time.Millisecond)
	saveShot(t, ws, "desktop-settings-notifications-tab-bottom.png")
	evalJS(t, ws, `document.querySelector(".settings-main").scrollTop = 0; "ok"`)

	// Disable Private notifications separately.
	evalJS(t, ws, `document.getElementById("pref-notify-private").click(); "ok"`)
	waitJS(t, ws, `window.__mockPrefs.notifyPrivate === false && window.__mockPrefs.donePopupsEnabled === false && window.__mockPrefs.screenshotPopupsEnabled === true && window.__mockPrefs.notifySquads === true`)

	// Enable Completed pop-up separately (transitions from "Blinks only" to "Popups & blinks", without affecting Screenshots).
	evalJS(t, ws, `document.getElementById("pref-done-popups").click(); "ok"`)
	waitJS(t, ws, `window.__mockPrefs.donePopupsEnabled === true && window.__mockPrefs.doneFlashEnabled === true && document.getElementById("mode-notify-done").textContent === "Popups & blinks" && window.__mockPrefs.screenshotPopupsEnabled === true && window.__mockPrefs.shotBlinkEnabled === true && !document.getElementById("bg-shot-subrow").classList.contains("is-popups-muted")`)

	// Disable Screenshots pop-up separately while Completed pop-up stays enabled -> #bg-shot-subrow dims accurately.
	evalJS(t, ws, `document.getElementById("pref-screenshot-popups").click(); "ok"`)
	waitJS(t, ws, `window.__mockPrefs.screenshotPopupsEnabled === false && window.__mockPrefs.shotBlinkEnabled === true && document.getElementById("mode-notify-screenshots").textContent === "Blinks only" && document.getElementById("bg-shot-subrow").classList.contains("is-popups-muted") && window.__mockPrefs.donePopupsEnabled === true && document.getElementById("mode-notify-done").textContent === "Popups & blinks"`)

	// Quiet preset mutes pop-ups & blinks; toggling one Pop-up switch ON automatically re-enables master pop-ups.
	evalJS(t, ws, `document.querySelector('#panel-notifications [data-notif-preset="quiet"]').click(); "ok"`)
	waitJS(t, ws, `window.__mockPrefs.shotPopupEnabled === false && document.getElementById("notif-preset-summary").textContent === "Quiet" && document.querySelector("#panel-notifications [data-popup-dependent]").classList.contains("is-popups-muted")`)
	evalJS(t, ws, `document.getElementById("pref-question-popups").click(); "ok"`)
	waitJS(t, ws, `window.__mockPrefs.shotPopupEnabled === true && window.__mockPrefs.questionPopupsEnabled === true && window.__mockPrefs.startPopupsEnabled === false && document.getElementById("mode-notify-question").textContent === "Popups only" && !document.querySelector("#panel-notifications [data-popup-dependent]").classList.contains("is-popups-muted")`)

	// Master pop-up switch dims popup-dependent cells without flipping stored per-event booleans.
	evalJS(t, ws, `document.getElementById("pref-shot-popup").click(); "ok"`)
	waitJS(t, ws, `document.querySelector("#panel-notifications [data-popup-dependent]").classList.contains("is-popups-muted")`)

	// Inline jump link switches cleanly to Animations tab, then back to Notifications.
	evalJS(t, ws, `document.querySelector('[data-jump-tab="animations"]').click(); "ok"`)
	waitJS(t, ws, `document.getElementById("panel-animations").hidden === false && document.getElementById("panel-notifications").hidden === true`)
	evalJS(t, ws, `document.querySelector('[data-settings-tab="notifications"]').click(); "ok"`)

	// Reset defaults restores default event toggles (start/done pop-ups off, questions/screenshots on) while preserving notifyPrivate=false.
	evalJS(t, ws, `document.getElementById("btn-reset-notifs").click(); "ok"`)
	waitJS(t, ws, `window.__mockPrefs.notifyPrivate === false && window.__mockPrefs.shotPopupEnabled === true && window.__mockPrefs.startPopupsEnabled === false && window.__mockPrefs.questionPopupsEnabled === true && window.__mockPrefs.donePopupsEnabled === false && window.__mockPrefs.screenshotPopupsEnabled === true && document.getElementById("notif-preset-summary").textContent === "Default" && document.getElementById("mode-notify-done").textContent === "Blinks only" && document.getElementById("mode-notify-screenshots").textContent === "Popups & blinks" && !document.querySelector("#panel-notifications [data-popup-dependent]").classList.contains("is-popups-muted")`)

	// Hash deep-link #notifications and legacy #popups both activate the Notifications tab on load.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": fileServer.URL + "/settings.html#popups"})
	time.Sleep(400 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.getElementById("panel-notifications").hidden === false && document.getElementById("tab-notifications").classList.contains("is-active")`)

	// 2. Open index.html and verify notifyPrivate suppresses pop-ups only (keeping rail dots, blinks, and Live tab) while Completed & Screenshots toggle independently.
	setChromeWindow(t, port, ws, 460, 760)
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": fileServer.URL + "/index.html"})
	time.Sleep(450 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!window.__desktopOverlay`)

	// Bell drawer Settings button requests the notifications tab.
	evalJS(t, ws, `window.__desktopOverlay.expand(); document.querySelector("[data-notif-toggle]").click(); document.querySelector("[data-notif-open-settings]").click(); "ok"`)
	waitJS(t, ws, `window.__openSettingsCalls[0] === "notifications"`)
	evalJS(t, ws, `document.querySelector("[data-notif-toggle]").click(); "ok"`)

	emit := func(payloadJS string) {
		t.Helper()
		evalJS(t, ws, `window.__payloadListeners.forEach(function(fn){ fn(`+payloadJS+`); }); "ok"`)
	}
	updatePrefs := func(patchJS string) {
		t.Helper()
		evalJS(t, ws, `window.step23Desktop.updateSettings(`+patchJS+`); "ok"`)
	}
	const svgThumb = `data:image/svg+xml;charset=utf-8,%3Csvg%20xmlns%3D'http%3A//www.w3.org/2000/svg'%20width%3D'120'%20height%3D'80'%3E%3Crect%20width%3D'120'%20height%3D'80'%20fill%3D'%231d4ed8'/%3E%3C/svg%3E`

	emit(`{ reason: "snapshot", agents: [] }`)
	updatePrefs(`{ notifyPrivate: false }`)

	// Private foreground run starts -> NO popup, rail dot visible, yellow blink active, stays in Live tab (not Muted).
	emit(`{ reason: "run_started", run_id: "priv1", agents: [{ run_id: "priv1", label: "Private Refactor", prompt: "Private Refactor", visibility: "private", is_mine: true, running: true, finalized: false, stage: "thinking", stage_label: "Thinking", stage_color: "#34d399", activity: "Editing files", token_summary: "1.1k tokens", duration_label: "2s" }] }`)
	waitJS(t, ws, `document.querySelector('[data-rail-dots] [data-run-id="priv1"]') !== null && document.querySelector('[data-rail-dots] [data-run-id="priv1"] .agent-dot').classList.contains("is-flash-yellow") && document.querySelector("[data-tab-live-count]").textContent === "1" && document.querySelector('[data-dock-tab="muted"]').hidden === true && document.querySelector("[data-shot-pop]").hidden === true`)

	// Private screenshot -> NO popup, shutter blink IS active on rail dot.
	emit(`{ reason: "screenshot", run_id: "priv1", agents: [{ run_id: "priv1", label: "Private Refactor", prompt: "Private Refactor", visibility: "private", is_mine: true, running: true, finalized: false, stage: "capturing", stage_label: "Capturing screen", stage_color: "#3b82f6", activity: "Viewing page", token_summary: "1.4k tokens", duration_label: "4s", latest_shot: { seq: 1, thumb_url: "` + svgThumb + `", caption: "Private Shot" } }] }`)
	waitJS(t, ws, `document.querySelector('[data-rail-dots] [data-run-id="priv1"] .agent-dot').classList.contains("is-shot-blink") && document.querySelector("[data-shot-pop]").hidden === true`)

	// Private background screenshot -> NO popup even with backgroundShotPopupEnabled=true.
	emit(`{ reason: "screenshot", run_id: "privbg1", agents: [
		{ run_id: "priv1", label: "Private Refactor", prompt: "Private Refactor", visibility: "private", is_mine: true, running: true, finalized: false, stage: "thinking", stage_label: "Thinking", stage_color: "#3b82f6", activity: "Working", token_summary: "1.4k tokens", duration_label: "5s", latest_shot: { seq: 1, thumb_url: "` + svgThumb + `", caption: "Private Shot" } },
		{ run_id: "privbg1", label: "Private Subagent", prompt: "Private Subagent", visibility: "private", is_mine: true, is_background: true, background_kind: "subagent", running: true, finalized: false, stage: "capturing", stage_label: "Capturing screen", stage_color: "#3b82f6", token_summary: "400 tokens", duration_label: "2s", latest_shot: { seq: 1, thumb_url: "` + svgThumb + `", caption: "Bg Private Shot" } }
	] }`)
	time.Sleep(150 * time.Millisecond)
	if got := evalJS(t, ws, `String(document.querySelector("[data-shot-pop]").hidden)`); got != "true" {
		t.Fatalf("expected private background screenshot popup to remain hidden when notifyPrivate=false")
	}

	// Private waiting question -> NO popup, red blink IS active.
	emit(`{ reason: "run_updated", run_id: "priv1", agents: [{ run_id: "priv1", label: "Private Refactor", prompt: "Private Refactor", visibility: "private", is_mine: true, running: true, finalized: false, status: "waiting_for_user", stage: "waiting_for_user", stage_label: "Waiting for user", stage_color: "#ef4444", activity: "Proceed?", token_summary: "1.6k tokens", duration_label: "6s" }] }`)
	waitJS(t, ws, `document.querySelector('[data-rail-dots] [data-run-id="priv1"] .agent-dot').classList.contains("is-flash-red") && document.querySelector("[data-shot-pop]").hidden === true`)

	// Private completion -> NO popup, blue blink IS active, stays in Live tab (not Muted).
	emit(`{ reason: "run_completed", run_id: "priv1", agents: [{ run_id: "priv1", label: "Private Refactor", prompt: "Private Refactor", visibility: "private", is_mine: true, running: false, finalized: true, status: "completed", status_label: "Completed", stage: "completed", stage_label: "Completed", stage_color: "#38bdf8", token_summary: "2.0k tokens", duration_label: "9s" }] }`)
	waitJS(t, ws, `document.querySelector('[data-rail-dots] [data-run-id="priv1"] .agent-dot').classList.contains("is-flash-blue") && document.querySelector('[data-dock-tab="muted"]').hidden === true && document.querySelector("[data-shot-pop]").hidden === true`)

	// Shared squad screenshot STILL shows pop-ups while notifyPrivate=false (start/done pop-ups stay off by default).
	emit(`{ reason: "run_started", run_id: "sq1", agents: [{ run_id: "sq1", label: "Squad Deploy", prompt: "Squad Deploy", visibility: "squad", is_mine: false, running: true, finalized: false, stage: "thinking", stage_label: "Thinking", stage_color: "#34d399", activity: "Deploying", token_summary: "900 tokens", duration_label: "1s" }] }`)
	waitJS(t, ws, `document.querySelector('[data-rail-dots] [data-run-id="sq1"] .agent-dot').classList.contains("is-flash-yellow") && document.querySelector("[data-shot-pop]").hidden === true`)
	emit(`{ reason: "screenshot", run_id: "sq1", agents: [{ run_id: "sq1", label: "Squad Deploy", prompt: "Squad Deploy", visibility: "squad", is_mine: false, running: true, finalized: false, stage: "capturing", stage_label: "Capturing screen", stage_color: "#34d399", activity: "Deploying", token_summary: "900 tokens", duration_label: "2s", latest_shot: { seq: 1, thumb_url: "` + svgThumb + `", caption: "Squad Shot" } }] }`)
	waitJS(t, ws, `!document.querySelector("[data-shot-pop]").hidden && document.querySelector("[data-shot-title]").textContent.indexOf("Squad Deploy") >= 0`)

	// Re-enable notifyPrivate -> private start/done still do NOT pop up by default, while private screenshot DOES pop up; turning notifyPrivate off closes open private popup immediately.
	updatePrefs(`{ notifyPrivate: true }`)
	emit(`{ reason: "run_started", run_id: "priv2", agents: [{ run_id: "priv2", label: "Private Live", prompt: "Private Live", visibility: "private", is_mine: true, running: true, finalized: false, stage: "thinking", stage_label: "Thinking", stage_color: "#34d399", activity: "Booting", token_summary: "500 tokens", duration_label: "1s" }] }`)
	evalJS(t, ws, `document.querySelector("[data-shot-close]").click(); "ok"`)
	emit(`{ reason: "screenshot", run_id: "priv2", agents: [{ run_id: "priv2", label: "Private Live", prompt: "Private Live", visibility: "private", is_mine: true, running: true, finalized: false, stage: "capturing", stage_label: "Capturing screen", stage_color: "#34d399", activity: "Viewing", token_summary: "600 tokens", duration_label: "2s", latest_shot: { seq: 1, thumb_url: "` + svgThumb + `", caption: "Private Live Shot" } }] }`)
	waitJS(t, ws, `!document.querySelector("[data-shot-pop]").hidden && document.querySelector("[data-shot-title]").textContent.indexOf("Private Live") >= 0`)
	updatePrefs(`{ notifyPrivate: false }`)
	waitJS(t, ws, `document.querySelector("[data-shot-pop]").hidden === true`)

	// Disable Completed only -> screenshot pops up & blinks, completion neither pops up nor blinks blue.
	updatePrefs(`{ notifyPrivate: true, donePopupsEnabled: false, doneFlashEnabled: false, screenshotPopupsEnabled: true, shotBlinkEnabled: true }`)
	emit(`{ reason: "screenshot", run_id: "priv2", agents: [{ run_id: "priv2", label: "Private Live", prompt: "Private Live", visibility: "private", is_mine: true, running: true, finalized: false, stage: "capturing", stage_label: "Capturing screen", stage_color: "#34d399", token_summary: "700 tokens", duration_label: "3s", latest_shot: { seq: 2, thumb_url: "` + svgThumb + `", caption: "Live Shot" } }] }`)
	waitJS(t, ws, `!document.querySelector("[data-shot-pop]").hidden && document.querySelector("[data-shot-pop]").getAttribute("data-flash-kind") === "shot" && document.querySelector('[data-rail-dots] [data-run-id="priv2"] .agent-dot').classList.contains("is-shot-blink")`)
	evalJS(t, ws, `document.querySelector("[data-shot-close]").click(); "ok"`)
	emit(`{ reason: "run_completed", run_id: "priv2", agents: [{ run_id: "priv2", label: "Private Live", prompt: "Private Live", visibility: "private", is_mine: true, running: false, finalized: true, status: "completed", status_label: "Completed", stage: "completed", stage_label: "Completed", stage_color: "#38bdf8", token_summary: "1.0k tokens", duration_label: "5s" }] }`)
	time.Sleep(150 * time.Millisecond)
	if got := evalJS(t, ws, `JSON.stringify({ hidden: document.querySelector("[data-shot-pop]").hidden, hasBlue: !!document.querySelector('[data-rail-dots] [data-run-id="priv2"] .agent-dot.is-flash-blue') })`); got != `{"hidden":true,"hasBlue":false}` {
		t.Fatalf("expected Completed disabled to block both popup and blue blink, got %s", got)
	}

	// Disable Screenshots only while enabling Start & Completed -> screenshot neither pops up nor blinks, completion still pops up (without thumbnail) and blinks blue.
	updatePrefs(`{ notifyPrivate: true, startPopupsEnabled: true, donePopupsEnabled: true, doneFlashEnabled: true, screenshotPopupsEnabled: false, shotBlinkEnabled: false }`)
	emit(`{ reason: "run_started", run_id: "priv3", agents: [{ run_id: "priv3", label: "Private Done Only", prompt: "Private Done Only", visibility: "private", is_mine: true, running: true, finalized: false, stage: "thinking", stage_label: "Thinking", stage_color: "#34d399", activity: "Working", token_summary: "300 tokens", duration_label: "1s" }] }`)
	waitJS(t, ws, `!document.querySelector("[data-shot-pop]").hidden`)
	evalJS(t, ws, `document.querySelector("[data-shot-close]").click(); "ok"`)
	emit(`{ reason: "screenshot", run_id: "priv3", agents: [{ run_id: "priv3", label: "Private Done Only", prompt: "Private Done Only", visibility: "private", is_mine: true, running: true, finalized: false, stage: "capturing", stage_label: "Capturing screen", stage_color: "#34d399", token_summary: "500 tokens", duration_label: "2s", latest_shot: { seq: 1, thumb_url: "` + svgThumb + `", caption: "Blocked Shot" } }] }`)
	time.Sleep(150 * time.Millisecond)
	if got := evalJS(t, ws, `JSON.stringify({ hidden: document.querySelector("[data-shot-pop]").hidden, hasShotBlink: !!document.querySelector('[data-rail-dots] [data-run-id="priv3"] .agent-dot.is-shot-blink') })`); got != `{"hidden":true,"hasShotBlink":false}` {
		t.Fatalf("expected Screenshots disabled to block both popup and shutter blink, got %s", got)
	}
	emit(`{ reason: "run_completed", run_id: "priv3", agents: [{ run_id: "priv3", label: "Private Done Only", prompt: "Private Done Only", visibility: "private", is_mine: true, running: false, finalized: true, status: "completed", status_label: "Completed", stage: "completed", stage_label: "Completed", stage_color: "#38bdf8", token_summary: "900 tokens", duration_label: "4s", latest_shot: { seq: 1, thumb_url: "` + svgThumb + `", caption: "Blocked Shot" } }] }`)
	waitJS(t, ws, `!document.querySelector("[data-shot-pop]").hidden && document.querySelector("[data-shot-pop]").getAttribute("data-flash-kind") === "done" && document.querySelector("[data-shot-thumb-wrap]").hidden === true && document.querySelector('[data-rail-dots] [data-run-id="priv3"] .agent-dot').classList.contains("is-flash-blue")`)
}

func TestLiveWidgetBlueStartRailSectionsAndDoneLingerBrowser(t *testing.T) {
	requireChrome(t)
	desktopDir, err := filepath.Abs("../../../desktop")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(desktopDir, "index.html")); err != nil {
		t.Skipf("client/desktop not initialized: %v", err)
	}

	const mockBridgeJS = `
		(function(){
			var realNow = Date.now.bind(Date);
			window.__clockOffsetMs = 0;
			Date.now = function() { return realNow() + window.__clockOffsetMs; };
		})();
		window.__mockPrefs = {
			hideOverlay: false, showLogo: true, showProgressBar: false, panelWidthPx: 400,
			dockEdge: "right", dockOffsetPct: 50, dockLocked: false, dockDisplayId: "",
			notifyPrivate: true, notifyBackground: false, notifyPlugins: false, notifySquads: true, notifyTeams: true,
			stagePulseEnabled: true, stagePulseDurationSec: 2.3, blurRadiusPx: 6,
			startFlashEnabled: true, questionFlashEnabled: true, questionSurfaceFlashEnabled: false, doneFlashEnabled: true, flashCount: 3, flashSpeedMs: 560,
			shotBlinkEnabled: true, shotPopupEnabled: true,
			startPopupsEnabled: true, questionPopupsEnabled: true, donePopupsEnabled: true,
			screenshotPopupsEnabled: true, backgroundShotPopupEnabled: true, shotPopupSec: 4.8, donePopupSec: 12.0,
			autoUpdate: true, skippedUpdateVersion: ""
		};
		window.__payloadListeners = [];
		window.__settingsListeners = [];
		window.__buildSnap = function() {
			return {
				state: "live", apiUrl: "https://api.23step.com", appUrl: "https://app.23step.com",
				hasToken: true, tokenPreview: "st_ab…1234", preferences: Object.assign({}, window.__mockPrefs)
			};
		};
		window.step23Desktop = {
			getSettings: function() { return Promise.resolve(window.__buildSnap()); },
			updateSettings: function(p) {
				window.__mockPrefs = Object.assign({}, window.__mockPrefs, p);
				var snap = window.__buildSnap();
				window.__settingsListeners.forEach(function(fn){ fn(snap.preferences); });
				return Promise.resolve(snap);
			},
			resetBlinkSettings: function() { return Promise.resolve(window.__buildSnap()); },
			saveConnection: function() { return Promise.resolve(window.__buildSnap()); },
			openSettingsWindow: function() {},
			previewEffect: function() {},
			openExternal: function() {},
			setInteractive: function() {},
			setLayoutState: function() {},
			onPayload: function(fn) { window.__payloadListeners.push(fn); },
			onSettingsUpdated: function(fn) { window.__settingsListeners.push(fn); },
			onSelectTab: function() {},
			onPreviewEffect: function() {},
			onConnectionState: function() {},
			onToggleExpand: function() {}
		};
	`

	staticFS := http.FileServer(http.Dir(desktopDir))
	fileServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/mock-bridge.js" {
			w.Header().Set("Content-Type", "application/javascript")
			_, _ = w.Write([]byte(mockBridgeJS))
			return
		}
		if r.URL.Path == "/settings.html" || r.URL.Path == "/index.html" {
			raw, err := os.ReadFile(filepath.Join(desktopDir, strings.TrimPrefix(r.URL.Path, "/")))
			if err != nil {
				http.NotFound(w, r)
				return
			}
			html := strings.Replace(string(raw), "</head>", `<script src="./mock-bridge.js"></script></head>`, 1)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(html))
			return
		}
		staticFS.ServeHTTP(w, r)
	}))
	t.Cleanup(fileServer.Close)

	chromeArgs := []string{"--force-device-scale-factor=1", "--remote-debugging-address=127.0.0.1"}
	if ln, err := net.Listen("tcp", "127.0.0.1:9222"); err == nil {
		_ = ln.Close()
		chromeArgs = append(chromeArgs, "--remote-debugging-port=9222")
	}
	port, ws, logBuf := launchChrome(t, chromeArgs...)

	// 1. Desktop Settings preview dot: idle green, yellow start blink (.is-yellow), blue done blink (.is-blue), no green blink copy.
	setChromeWindow(t, port, ws, 588, 740)
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": fileServer.URL + "/settings.html"})
	time.Sleep(450 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.querySelector('[data-settings-tab="animations"]')`)
	evalJS(t, ws, `document.querySelector('[data-settings-tab="animations"]').click(); "ok"`)
	settingsIdleCheck := evalJS(t, ws, `(function(){
		var m = getComputedStyle(document.getElementById("preview-dot")).backgroundColor.match(/\d+/g) || [];
		var r = Number(m[0] || 0), g = Number(m[1] || 0), b = Number(m[2] || 0);
		return JSON.stringify({ isGreen: g > r && g > b, hasGreenBlinkCopy: /green blink/i.test(document.body.textContent) });
	})()`)
	if !strings.Contains(settingsIdleCheck, `"isGreen":true`) || !strings.Contains(settingsIdleCheck, `"hasGreenBlinkCopy":false`) {
		t.Fatalf("desktop settings idle preview should be green with no green blink copy, got %s", settingsIdleCheck)
	}
	evalJS(t, ws, `document.querySelector('[data-test="start"]').click(); "ok"`)
	waitJS(t, ws, `document.getElementById("preview-dot").classList.contains("is-yellow") && document.getElementById("preview-caption").textContent.indexOf("yellow") >= 0`)
	waitJS(t, ws, `(function(){
		var m = getComputedStyle(document.getElementById("preview-dot")).backgroundColor.match(/\d+/g) || [];
		return Number(m[0] || 0) > Number(m[2] || 0) && Number(m[1] || 0) > Number(m[2] || 0);
	})()`)
	evalJS(t, ws, `document.querySelector('[data-test="done"]').click(); "ok"`)
	waitJS(t, ws, `document.getElementById("preview-dot").classList.contains("is-blue") && document.getElementById("preview-caption").textContent.indexOf("blue") >= 0`)
	waitJS(t, ws, `(function(){
		var m = getComputedStyle(document.getElementById("preview-dot")).backgroundColor.match(/\d+/g) || [];
		return Number(m[2] || 0) > Number(m[0] || 0) && Number(m[2] || 0) >= Number(m[1] || 0);
	})()`)

	// 2. Desktop Overlay: yellow start popup/dot -> green running dot -> blue done dot + Private/Team/Org rail sections + 30s finished linger.
	setChromeWindow(t, port, ws, 520, 720)
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": fileServer.URL + "/index.html"})
	time.Sleep(450 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!window.__desktopOverlay`)
	emit := func(payloadJS string) {
		t.Helper()
		evalJS(t, ws, `window.__payloadListeners.forEach(function(fn){ fn(`+payloadJS+`); }); "ok"`)
	}
	updatePrefs := func(patchJS string) {
		t.Helper()
		evalJS(t, ws, `window.step23Desktop.updateSettings(`+patchJS+`); "ok"`)
	}

	emit(`{ reason: "snapshot", agents: [] }`)
	waitJS(t, ws, `document.querySelector("[data-rail-dots]").children.length === 0`)

	// Emit scrambled visibility scopes and trigger a new run popup on priv-1.
	emit(`{ reason: "run_started", run_id: "priv-1", agents: [
		{ run_id: "org-1", label: "Org Audit", prompt: "Audit org SSO", visibility: "org", is_mine: true, running: true, finalized: false, progress: 35, stage: "thinking", stage_label: "Thinking", token_summary: "1.2k tokens", duration_label: "4s" },
		{ run_id: "team-1", label: "Team Deploy", prompt: "Deploy API service", visibility: "team", is_mine: false, running: true, finalized: false, progress: 60, stage: "tool", stage_label: "Running tool", token_summary: "2.4k tokens", duration_label: "8s" },
		{ run_id: "priv-1", label: "Private Refactor", prompt: "Refactor payment webhook", visibility: "private", is_mine: true, running: true, finalized: false, progress: 18, stage: "thinking", stage_label: "Thinking", activity: "Inspecting handler", token_summary: "600 tokens", duration_label: "1s" },
		{ run_id: "pub-1", label: "Public Demo", prompt: "Build public docs", visibility: "public", is_mine: true, running: true, finalized: false, progress: 50, stage: "thinking", stage_label: "Thinking", token_summary: "900 tokens", duration_label: "3s" },
		{ run_id: "sq-1", label: "Squad UI Fix", prompt: "Polish checkout button", visibility: "squad", is_mine: false, running: true, finalized: false, progress: 42, stage: "thinking", stage_label: "Thinking", token_summary: "1.5k tokens", duration_label: "6s" }
	] }`)

	waitJS(t, ws, `!document.querySelector("[data-shot-pop]").hidden && document.querySelector("[data-shot-pop]").getAttribute("data-flash-kind") === "start" && document.querySelector("[data-shot-dot]").classList.contains("is-flash-yellow")`)
	desktopStartState := evalJS(t, ws, `(function(){
		var parseRGB = function(s) {
			var m = String(s || "").match(/\d+/g) || [];
			return { r: Number(m[0] || 0), g: Number(m[1] || 0), b: Number(m[2] || 0) };
		};
		var pop = document.querySelector("[data-shot-pop]");
		var popBorder = parseRGB(getComputedStyle(pop).borderTopColor);
		var shotDot = document.querySelector("[data-shot-dot]");
		var shotBg = parseRGB(getComputedStyle(shotDot).backgroundColor);
		var railDot = document.querySelector('[data-rail-dots] [data-run-id="priv-1"] .agent-dot');
		var railBg = parseRGB(getComputedStyle(railDot).backgroundColor);
		var sections = Array.from(document.querySelectorAll("[data-rail-dots] [data-rail-section]")).map(function(sec){
			var lbl = sec.querySelector(".agent-rail-section-label");
			return {
				key: sec.getAttribute("data-rail-section"),
				hasLabel: !!lbl,
				label: lbl ? lbl.textContent.trim() : "",
				ids: Array.from(sec.querySelectorAll("[data-run-id]")).map(function(el){ return el.getAttribute("data-run-id"); })
			};
		});
		var railWidth = Math.round(document.querySelector("[data-dock-rail]").getBoundingClientRect().width);
		return JSON.stringify({
			popYellow: popBorder.r > popBorder.b && popBorder.g > popBorder.b,
			shotDotYellow: shotDot.classList.contains("is-flash-yellow") && !shotDot.classList.contains("is-flash-blue") && shotBg.r > shotBg.b && shotBg.g > shotBg.b,
			railDotYellow: railDot.classList.contains("is-flash-yellow") && !railDot.classList.contains("is-flash-blue") && railBg.r > railBg.b && railBg.g > railBg.b,
			railWidth: railWidth,
			sections: sections
		});
	})()`)
	wantDesktopSections := `[{"key":"private","hasLabel":false,"label":"","ids":["priv-1"]},{"key":"team","hasLabel":true,"label":"Team","ids":["team-1","sq-1"]},{"key":"org","hasLabel":true,"label":"Org","ids":["org-1","pub-1"]}]`
	if !strings.Contains(desktopStartState, `"popYellow":true`) ||
		!strings.Contains(desktopStartState, `"shotDotYellow":true`) ||
		!strings.Contains(desktopStartState, `"railDotYellow":true`) ||
		!strings.Contains(desktopStartState, `"sections":`+wantDesktopSections) {
		t.Fatalf("unexpected desktop yellow start / rail sections state:\ngot: %s", desktopStartState)
	}
	railWidthStr := evalJS(t, ws, `String(Math.round(document.querySelector("[data-dock-rail]").getBoundingClientRect().width))`)
	if w, err := strconv.Atoi(railWidthStr); err != nil || w > 48 {
		t.Fatalf("collapsed desktop rail width = %spx, want <= 48px to fit RAIL_WIN_WIDTH=50", railWidthStr)
	}
	saveShot(t, ws, "desktop-yellow-start-rail-sections-vertical.png")

	// Advance past the 3x yellow start flash (~1.84s) -> started running dots AND the still-open start popup transition to emerald green (#34d399) in sync.
	evalJS(t, ws, `window.__clockOffsetMs += 2600; "ok"`)
	waitJS(t, ws, `(function(){
		var parseRGB = function(s) {
			var m = String(s || "").match(/\d+/g) || [];
			return { r: Number(m[0] || 0), g: Number(m[1] || 0), b: Number(m[2] || 0) };
		};
		var d = document.querySelector('[data-rail-dots] [data-run-id="priv-1"] .agent-dot');
		var pop = document.querySelector("[data-shot-pop]");
		var sDot = document.querySelector("[data-shot-dot]");
		if (!d || d.classList.contains("is-flash-yellow")) return false;
		if (!pop || pop.hidden || !sDot || sDot.classList.contains("is-flash-yellow")) return false;
		var rBg = parseRGB(getComputedStyle(d).backgroundColor);
		var sBg = parseRGB(getComputedStyle(sDot).backgroundColor);
		var pBorder = parseRGB(getComputedStyle(pop).borderTopColor);
		return pop.getAttribute("data-pop-tone") === "active" &&
			sDot.getAttribute("data-dot-tone") === "active" &&
			d.getAttribute("data-dot-tone") === "active" &&
			rBg.g > rBg.r && rBg.g > rBg.b &&
			sBg.g > sBg.r && sBg.g > sBg.b &&
			pBorder.g > pBorder.r && pBorder.g > pBorder.b;
	})()`)
	saveShot(t, ws, "desktop-green-running-rail-sections.png")

	// Verify horizontal (top edge) rail layout renders the 3 sections side by side with a vertical divider.
	updatePrefs(`{ dockEdge: "top", dockOffsetPct: 50 }`)
	waitJS(t, ws, `document.querySelector("[data-agent-dock]").getAttribute("data-dock-edge") === "top"`)
	horizCheck := evalJS(t, ws, `(function(){
		var p = document.querySelector('[data-rail-section="private"]').getBoundingClientRect();
		var tm = document.querySelector('[data-rail-section="team"]').getBoundingClientRect();
		var o = document.querySelector('[data-rail-section="org"]').getBoundingClientRect();
		var tmBorderLeft = parseFloat(getComputedStyle(document.querySelector('[data-rail-section="team"]')).borderLeftWidth) || 0;
		var railH = Math.round(document.querySelector("[data-dock-rail]").getBoundingClientRect().height);
		return JSON.stringify({ ordered: p.right <= tm.left + 1 && tm.right <= o.left + 1, sameRow: Math.abs(p.top - o.top) <= 2, divider: tmBorderLeft >= 1, railH: railH });
	})()`)
	if !strings.Contains(horizCheck, `"ordered":true`) || !strings.Contains(horizCheck, `"sameRow":true`) || !strings.Contains(horizCheck, `"divider":true`) {
		t.Fatalf("desktop horizontal rail sections geometry invalid: %s", horizCheck)
	}
	// Verify a run with stage="starting" remains steady yellow even after the 3x start flash ends, then turns green once started.
	emit(`{ reason: "run_updated", run_id: "priv-1", agents: [
		{ run_id: "org-1", label: "Org Audit", prompt: "Audit org SSO", visibility: "org", is_mine: true, running: true, finalized: false, progress: 35, stage: "thinking", stage_label: "Thinking", token_summary: "1.2k tokens", duration_label: "4s" },
		{ run_id: "team-1", label: "Team Deploy", prompt: "Deploy API service", visibility: "team", is_mine: false, running: true, finalized: false, progress: 60, stage: "tool", stage_label: "Running tool", token_summary: "2.4k tokens", duration_label: "8s" },
		{ run_id: "priv-1", label: "Private Refactor", prompt: "Refactor payment webhook", visibility: "private", is_mine: true, running: true, finalized: false, progress: 8, stage: "starting", stage_label: "Starting", activity: "Booting agent", token_summary: "0 tokens", duration_label: "3s" },
		{ run_id: "pub-1", label: "Public Demo", prompt: "Build public docs", visibility: "public", is_mine: true, running: true, finalized: false, progress: 50, stage: "thinking", stage_label: "Thinking", token_summary: "900 tokens", duration_label: "3s" },
		{ run_id: "sq-1", label: "Squad UI Fix", prompt: "Polish checkout button", visibility: "squad", is_mine: false, running: true, finalized: false, progress: 42, stage: "thinking", stage_label: "Thinking", token_summary: "1.5k tokens", duration_label: "6s" }
	] }`)
	waitJS(t, ws, `(function(){
		var d = document.querySelector('[data-rail-dots] [data-run-id="priv-1"] .agent-dot');
		if (!d || d.classList.contains("is-flash-yellow")) return false;
		var m = getComputedStyle(d).backgroundColor.match(/\d+/g) || [];
		return Number(m[0] || 0) > Number(m[2] || 0) && Number(m[1] || 0) > Number(m[2] || 0);
	})()`)

	saveShot(t, ws, "desktop-state-colors-rail-sections-horizontal.png")
	updatePrefs(`{ dockEdge: "right", dockOffsetPct: 50 }`)
	waitJS(t, ws, `document.querySelector("[data-agent-dock]").getAttribute("data-dock-edge") === "right"`)

	// Verify visibility change moves priv-1 from private to org and removes the empty private section.
	emit(`{ reason: "visibility_changed", run_id: "priv-1", agents: [
		{ run_id: "priv-1", label: "Private Refactor", prompt: "Refactor payment webhook", visibility: "org", is_mine: true, running: true, finalized: false, progress: 25, stage: "thinking", stage_label: "Thinking", token_summary: "700 tokens", duration_label: "2s" }
	] }`)
	waitJS(t, ws, `!document.querySelector('[data-rail-section="private"]') && !document.querySelector('[data-rail-section="team"]') && !!document.querySelector('[data-rail-section="org"] [data-run-id="priv-1"]') && document.querySelectorAll("[data-rail-dots] [data-run-id]").length === 1`)

	// Reset into 3 fresh active runs, then finish all 3 (completed w/ flash, completed w/o flash, and error) and test 30s rail linger.
	emit(`{ reason: "visibility_changed", agents: [
		{ run_id: "d-priv", label: "Priv Done", prompt: "Finish private PR", visibility: "private", is_mine: true, running: true, finalized: false, progress: 80, stage: "thinking", stage_label: "Thinking", token_summary: "1.1k tokens", duration_label: "9s" },
		{ run_id: "d-team", label: "Team Done", prompt: "Finish team migration", visibility: "team", is_mine: false, running: true, finalized: false, progress: 85, stage: "thinking", stage_label: "Thinking", token_summary: "2.2k tokens", duration_label: "12s" },
		{ run_id: "d-org", label: "Org Error", prompt: "Run org scan", visibility: "org", is_mine: true, running: true, finalized: false, progress: 70, stage: "tool", stage_label: "Scanning", token_summary: "3.3k tokens", duration_label: "15s" }
	] }`)
	waitJS(t, ws, `document.querySelectorAll("[data-rail-dots] [data-run-id]").length === 3`)

	emit(`{ reason: "run_completed", run_id: "d-priv", agents: [
		{ run_id: "d-priv", label: "Priv Done", prompt: "Finish private PR", visibility: "private", is_mine: true, running: false, finalized: true, status: "completed", status_label: "Completed", stage: "completed", stage_label: "Completed", token_summary: "1.4k tokens", duration_label: "11s" },
		{ run_id: "d-team", label: "Team Done", prompt: "Finish team migration", visibility: "team", is_mine: false, running: true, finalized: false, progress: 90, stage: "thinking", stage_label: "Thinking", token_summary: "2.3k tokens", duration_label: "13s" },
		{ run_id: "d-org", label: "Org Error", prompt: "Run org scan", visibility: "org", is_mine: true, running: true, finalized: false, progress: 75, stage: "tool", stage_label: "Scanning", token_summary: "3.4k tokens", duration_label: "15s" }
	] }`)
	waitJS(t, ws, `(function(){
		var parseRGB = function(s) {
			var m = String(s || "").match(/\d+/g) || [];
			return { r: Number(m[0] || 0), g: Number(m[1] || 0), b: Number(m[2] || 0) };
		};
		var pop = document.querySelector("[data-shot-pop]");
		var sDot = document.querySelector("[data-shot-dot]");
		var rDot = document.querySelector('[data-rail-section="private"] [data-run-id="d-priv"] .agent-dot');
		if (!pop || pop.hidden || pop.getAttribute("data-flash-kind") !== "done" || !sDot || !rDot) return false;
		var pBorder = parseRGB(getComputedStyle(pop).borderTopColor);
		var rCS = getComputedStyle(rDot);
		var rBg = parseRGB(rCS.backgroundColor);
		var rAfter = getComputedStyle(rDot, "::after");
		var rAfterBg = parseRGB(rAfter.backgroundColor);
		var rAfterMask = rAfter.maskImage || rAfter.webkitMaskImage || "none";
		return sDot.classList.contains("is-flash-blue") && rDot.classList.contains("is-flash-blue") &&
			sDot.getAttribute("data-dot-icon") === "done" && !!sDot.querySelector("svg.dot-status-icon path") &&
			rDot.getAttribute("data-dot-icon") === "done" && !!rDot.querySelector("svg.dot-status-icon path") &&
			rCS.animationIterationCount === "infinite" &&
			rBg.b > rBg.g && rBg.b > rBg.r &&
			rAfter.backgroundImage === "none" && rAfterMask === "none" && rAfter.borderTopWidth === "0px" &&
			rAfterBg.b > rAfterBg.g && rAfterBg.b > rAfterBg.r &&
			pBorder.b > pBorder.r && pBorder.b > pBorder.g;
	})()`)
	saveShot(t, ws, "desktop-blue-done-popup.png")

	// At +5s (unacknowledged with doneFlashEnabled=true): completed dot keeps blinking blue throughout the 30s rail linger.
	evalJS(t, ws, `window.__clockOffsetMs += 5000; "ok"`)
	time.Sleep(600 * time.Millisecond)
	waitJS(t, ws, `(function(){
		var rDot = document.querySelector('[data-rail-section="private"] [data-run-id="d-priv"] .agent-dot');
		return !!rDot && rDot.classList.contains("is-flash-blue") && getComputedStyle(rDot).animationIterationCount === "infinite";
	})()`)

	updatePrefs(`{ doneFlashEnabled: false }`)
	emit(`{ reason: "run_completed", run_id: "d-team", agents: [
		{ run_id: "d-priv", label: "Priv Done", prompt: "Finish private PR", visibility: "private", is_mine: true, running: false, finalized: true, status: "completed", status_label: "Completed", stage: "completed", stage_label: "Completed", token_summary: "1.4k tokens", duration_label: "11s" },
		{ run_id: "d-team", label: "Team Done", prompt: "Finish team migration", visibility: "team", is_mine: false, running: false, finalized: true, status: "completed", status_label: "Completed", stage: "completed", stage_label: "Completed", token_summary: "2.6k tokens", duration_label: "14s" },
		{ run_id: "d-org", label: "Org Error", prompt: "Run org scan", visibility: "org", is_mine: true, running: false, finalized: true, status: "error", status_label: "Failed", stage: "error", stage_label: "Error", token_summary: "3.5k tokens", duration_label: "16s" }
	] }`)

	// With doneFlashEnabled=false (and popup closed): all 3 finished dots remain in their sections as steady blue .is-done / red .is-error.
	evalJS(t, ws, `document.querySelector("[data-shot-close]").click(); "ok"`)
	waitJS(t, ws, `(function(){
		var parseRGB = function(s) {
			var m = String(s || "").match(/\d+/g) || [];
			return { r: Number(m[0] || 0), g: Number(m[1] || 0), b: Number(m[2] || 0) };
		};
		var p = document.querySelector('[data-rail-section="private"] [data-run-id="d-priv"] .agent-dot');
		var tm = document.querySelector('[data-rail-section="team"] [data-run-id="d-team"] .agent-dot');
		var o = document.querySelector('[data-rail-section="org"] [data-run-id="d-org"] .agent-dot');
		if (!p || !tm || !o) return false;
		var pBg = parseRGB(getComputedStyle(p).backgroundColor);
		var pAfter = getComputedStyle(p, "::after");
		var pAfterBg = parseRGB(pAfter.backgroundColor);
		var pAfterMask = pAfter.maskImage || pAfter.webkitMaskImage || "none";
		var oBg = parseRGB(getComputedStyle(o).backgroundColor);
		var oAfter = getComputedStyle(o, "::after");
		var oAfterBg = parseRGB(oAfter.backgroundColor);
		var oAfterMask = oAfter.maskImage || oAfter.webkitMaskImage || "none";
		return p.classList.contains("is-done") && !p.classList.contains("is-flash-blue") && pBg.b > pBg.r && pBg.b > pBg.g &&
			p.getAttribute("data-dot-icon") === "done" && !!p.querySelector("svg.dot-status-icon path") &&
			pAfter.backgroundImage === "none" && pAfterMask === "none" && pAfterBg.b > pAfterBg.r && pAfterBg.b > pAfterBg.g &&
			tm.classList.contains("is-done") && !tm.classList.contains("is-flash-blue") &&
			tm.getAttribute("data-dot-icon") === "done" &&
			o.classList.contains("is-error") && oBg.r > oBg.g && oBg.r > oBg.b &&
			o.getAttribute("data-dot-icon") === "error" && !!o.querySelector("svg.dot-status-icon path") &&
			oAfter.backgroundImage === "none" && oAfterMask === "none" && oAfter.borderTopWidth === "0px" &&
			oAfterBg.r > oAfterBg.g && oAfterBg.r > oAfterBg.b;
	})()`)
	evalJS(t, ws, `window.__desktopOverlay.hoverDot("d-priv"); "ok"`)
	waitJS(t, ws, `!document.querySelector("[data-dot-popover]").hidden && document.querySelector("[data-pop-title]").textContent.indexOf("Priv Done") >= 0`)
	saveShot(t, ws, "desktop-rail-finished-linger.png")

	// At ~+26s total for d-priv (~+20s for d-team/d-org): still lingering in minimized rail (before 30s cutoff).
	evalJS(t, ws, `window.__clockOffsetMs += 20000; "ok"`)
	time.Sleep(600 * time.Millisecond)
	if got := evalJS(t, ws, `String(document.querySelectorAll("[data-rail-dots] [data-run-id]").length)`); got != "3" {
		t.Fatalf("expected all 3 finished dots to still stay on rail before 30s linger cutoff, got %s", got)
	}

	// At ~+36.5s total (past 30s linger for both d-priv and d-team/d-org): all 3 disappear from minimized rail, railDots is :empty, done count badge shows 3.
	evalJS(t, ws, `window.__clockOffsetMs += 10500; "ok"`)
	waitJS(t, ws, `document.querySelector("[data-rail-dots]").children.length === 0 && !document.querySelector("[data-rail-done-count]").hidden && document.querySelector("[data-rail-done-count]").textContent === "3" && document.querySelector("[data-dot-popover]").hidden`)

	// Duplicate run_completed signal after 30s must NOT re-add expired finished dot.
	emit(`{ reason: "run_completed", run_id: "d-priv", agents: [
		{ run_id: "d-priv", label: "Priv Done", prompt: "Finish private PR", visibility: "private", is_mine: true, running: false, finalized: true, status: "completed", status_label: "Completed", stage: "completed", stage_label: "Completed", token_summary: "1.4k tokens", duration_label: "11s" }
	] }`)
	time.Sleep(150 * time.Millisecond)
	if got := evalJS(t, ws, `String(document.querySelector("[data-rail-dots]").children.length)`); got != "0" {
		t.Fatalf("duplicate run_completed re-added expired dot onto rail (children=%s)", got)
	}

	// Clicking Clear removes a freshly finished lingering dot immediately before 30s.
	updatePrefs(`{ doneFlashEnabled: true }`)
	emit(`{ reason: "run_started", run_id: "d-clear", agents: [
		{ run_id: "d-clear", label: "Clear Me", prompt: "Clear me now", visibility: "private", is_mine: true, running: true, finalized: false, progress: 40, stage: "thinking", stage_label: "Thinking", token_summary: "300 tokens", duration_label: "2s" }
	] }`)
	emit(`{ reason: "run_completed", run_id: "d-clear", agents: [
		{ run_id: "d-clear", label: "Clear Me", prompt: "Clear me now", visibility: "private", is_mine: true, running: false, finalized: true, status: "completed", status_label: "Completed", stage: "completed", stage_label: "Completed", token_summary: "400 tokens", duration_label: "3s" }
	] }`)
	waitJS(t, ws, `!!document.querySelector('[data-rail-section="private"] [data-run-id="d-clear"]')`)
	evalJS(t, ws, `window.__desktopOverlay.expand(); document.querySelector("[data-clear-done]").click(); "ok"`)
	waitJS(t, ws, `document.querySelector("[data-rail-dots]").children.length === 0`)

	// Reopening a prematurely finalized run resets latched 100% progress, clears blue done flash/toast, and restores green.
	evalJS(t, ws, `window.__desktopOverlay.collapse(); "ok"`)
	updatePrefs(`{ doneFlashEnabled: true, popupShowDone: true, showProgressBar: true }`)
	emit(`{ reason: "run_started", run_id: "d-reopen", agents: [
		{ run_id: "d-reopen", label: "Push and merge", prompt: "push and merge", visibility: "private", is_mine: true, running: true, finalized: false, progress: 48, progress_ceiling: 62, stage: "running_tool", stage_label: "Running command", token_summary: "1.2k tokens", duration_label: "90s" }
	] }`)
	evalJS(t, ws, `window.__clockOffsetMs += 2600; "ok"`)
	emit(`{ reason: "run_completed", run_id: "d-reopen", agents: [
		{ run_id: "d-reopen", label: "Push and merge", prompt: "push and merge", visibility: "private", is_mine: true, running: false, finalized: true, progress: 100, status: "completed", status_label: "Completed", stage: "completed", stage_label: "Completed", token_summary: "1.5k tokens", duration_label: "95s" }
	] }`)
	waitJS(t, ws, `!!document.querySelector('[data-rail-section="private"] [data-run-id="d-reopen"] .agent-dot.is-flash-blue')`)
	emit(`{ reason: "run_updated", run_id: "d-reopen", agents: [
		{ run_id: "d-reopen", label: "Push and merge", prompt: "push and merge", visibility: "private", is_mine: true, running: true, finalized: false, progress: 72, progress_ceiling: 84, stage: "running_tool", stage_label: "Running gh run view", token_summary: "2.1k tokens", duration_label: "580s" }
	] }`)
	evalJS(t, ws, `window.__desktopOverlay.expand(); "ok"`)
	waitJS(t, ws, `(function(){
		var rDot = document.querySelector('[data-rail-section="private"] [data-run-id="d-reopen"] .agent-dot');
		var row = document.querySelector('[data-agent-row="d-reopen"]');
		var pctEl = document.querySelector('[data-agent-pct="d-reopen"]');
		var pop = document.querySelector("[data-shot-pop]");
		if (!rDot || !row || !pctEl) return false;
		if (rDot.classList.contains("is-done") || rDot.classList.contains("is-flash-blue")) return false;
		if (rDot.hasAttribute("data-dot-icon") || rDot.querySelector("svg.dot-status-icon")) return false;
		if (row.classList.contains("is-flash-blue")) return false;
		if (!pop.hidden && pop.getAttribute("data-flash-kind") === "done") return false;
		var pct = parseInt(pctEl.textContent, 10);
		if (!(pct >= 72 && pct <= 96)) return false;
		var m = getComputedStyle(rDot).backgroundColor.match(/\d+/g) || [];
		return Number(m[1] || 0) > Number(m[0] || 0) && Number(m[1] || 0) > Number(m[2] || 0);
	})()`)
	evalJS(t, ws, `window.__desktopOverlay.collapse(); "ok"`)
	emit(`{ reason: "run_completed", run_id: "d-reopen", agents: [
		{ run_id: "d-reopen", label: "Push and merge", prompt: "push and merge", visibility: "private", is_mine: true, running: false, finalized: true, status: "completed", status_label: "Completed", status_detail: "Completed manually", stage: "completed", stage_label: "Completed", token_summary: "2.2k tokens", duration_label: "682s" }
	] }`)
	waitJS(t, ws, `document.querySelector("[data-rail-dots]").children.length === 0`)

	// 3. Web Live Widget parity check (viewer.NavJS + viewer.CoreCSS on /app/steps and /app/settings).
	srv, err := New(Config{
		Token:      testToken,
		MediaKey:   testMediaKey,
		Storage:    "local",
		LocalDir:   t.TempDir(),
		OwnerEmail: testOwner,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	setChromeWindow(t, port, ws, 1180, 760)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/steps"})
	time.Sleep(500 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!(window.__agentDock && window.__agentDock.isInitialized && window.__agentDock.isInitialized())`)
	evalJS(t, ws, `window.__agentDock.updatePrefs({ startPopupsEnabled: true, donePopupsEnabled: true }); "ok"`)

	evalJS(t, ws, `(function(){
		var realNow = Date.now.bind(Date);
		window.__webClockOffsetMs = 0;
		Date.now = function() { return realNow() + window.__webClockOffsetMs; };
		window.__agentDock.apply({
			reason: "run_started",
			run_id: "w-priv",
			notify_squads: true,
			notify_teams: true,
			agents: [
				{ run_id: "w-org", label: "Web Org", prompt: "Org rollout", visibility: "org", is_mine: true, running: true, finalized: false, progress: 55, stage: "thinking", stage_label: "Thinking", token_summary: "1.1k tokens", duration_label: "5s", step_url: "/app/runs/w-org" },
				{ run_id: "w-squad", label: "Web Squad", prompt: "Squad pairing", visibility: "squad", is_mine: false, running: true, finalized: false, progress: 45, stage: "thinking", stage_label: "Thinking", token_summary: "800 tokens", duration_label: "3s", step_url: "/app/runs/w-squad" },
				{ run_id: "w-priv", label: "Web Private", prompt: "Implement blue start popup", visibility: "private", is_mine: true, running: true, finalized: false, progress: 15, stage: "thinking", stage_label: "Thinking", activity: "Editing CSS", token_summary: "500 tokens", duration_label: "1s", step_url: "/app/runs/w-priv" }
			]
		});
		return "ok";
	})()`)
	waitJS(t, ws, `!document.querySelector("[data-shot-pop]").hidden && document.querySelector("[data-shot-pop]").getAttribute("data-flash-kind") === "start" && document.querySelector("[data-shot-dot]").classList.contains("is-flash-yellow")`)
	webState := evalJS(t, ws, `(function(){
		var parseRGB = function(s) {
			var m = String(s || "").match(/\d+/g) || [];
			return { r: Number(m[0] || 0), g: Number(m[1] || 0), b: Number(m[2] || 0) };
		};
		var popBorder = parseRGB(getComputedStyle(document.querySelector("[data-shot-pop]")).borderTopColor);
		var dotBg = parseRGB(getComputedStyle(document.querySelector('[data-rail-dots] [data-run-id="w-priv"] .agent-dot')).backgroundColor);
		var sections = Array.from(document.querySelectorAll("[data-rail-dots] [data-rail-section]")).map(function(sec){
			var lbl = sec.querySelector(".agent-rail-section-label");
			return {
				key: sec.getAttribute("data-rail-section"),
				hasLabel: !!lbl,
				label: lbl ? lbl.textContent.trim() : "",
				ids: Array.from(sec.querySelectorAll("[data-run-id]")).map(function(el){ return el.getAttribute("data-run-id"); })
			};
		});
		return JSON.stringify({
			popYellow: popBorder.r > popBorder.b && popBorder.g > popBorder.b,
			dotYellow: dotBg.r > dotBg.b && dotBg.g > dotBg.b,
			sections: sections
		});
	})()`)
	wantWebSections := `[{"key":"private","hasLabel":false,"label":"","ids":["w-priv"]},{"key":"team","hasLabel":true,"label":"Team","ids":["w-squad"]},{"key":"org","hasLabel":true,"label":"Org","ids":["w-org"]}]`
	if !strings.Contains(webState, `"popYellow":true`) || !strings.Contains(webState, `"dotYellow":true`) || !strings.Contains(webState, `"sections":`+wantWebSections) {
		t.Fatalf("unexpected web live widget yellow start / rail sections state:\ngot: %s", webState)
	}
	saveShot(t, ws, "web-yellow-start-rail-sections.png")

	// Advance past yellow start flash -> web active dot AND still-open start popup become emerald green (#34d399) in sync.
	evalJS(t, ws, `window.__webClockOffsetMs += 2600; "ok"`)
	waitJS(t, ws, `(function(){
		var parseRGB = function(s) {
			var m = String(s || "").match(/\d+/g) || [];
			return { r: Number(m[0] || 0), g: Number(m[1] || 0), b: Number(m[2] || 0) };
		};
		var d = document.querySelector('[data-rail-dots] [data-run-id="w-priv"] .agent-dot');
		var pop = document.querySelector("[data-shot-pop]");
		var sDot = document.querySelector("[data-shot-dot]");
		if (!d || d.classList.contains("is-flash-yellow")) return false;
		if (!pop || pop.hidden || !sDot || sDot.classList.contains("is-flash-yellow")) return false;
		var rBg = parseRGB(getComputedStyle(d).backgroundColor);
		var sBg = parseRGB(getComputedStyle(sDot).backgroundColor);
		var pBorder = parseRGB(getComputedStyle(pop).borderTopColor);
		return pop.getAttribute("data-pop-tone") === "active" &&
			sDot.getAttribute("data-dot-tone") === "active" &&
			d.getAttribute("data-dot-tone") === "active" &&
			rBg.g > rBg.r && rBg.g > rBg.b &&
			sBg.g > sBg.r && sBg.g > sBg.b &&
			pBorder.g > pBorder.r && pBorder.g > pBorder.b;
	})()`)

	// Finish w-priv on Web Live Widget -> keeps blinking blue through +28.5s until clicked, then turns steady blue .is-done, gone after +30.5s.
	evalJS(t, ws, `window.__agentDock.apply({
		reason: "run_completed",
		run_id: "w-priv",
		notify_squads: true,
		notify_teams: true,
		agents: [
			{ run_id: "w-priv", label: "Web Private", prompt: "Implement state colors", visibility: "private", is_mine: true, running: false, finalized: true, status: "completed", status_label: "Completed", stage: "completed", stage_label: "Completed", token_summary: "900 tokens", duration_label: "7s", step_url: "/app/runs/w-priv" }
		]
	}); "ok"`)
	waitJS(t, ws, `(function(){
		var d = document.querySelector('[data-rail-section="private"] [data-run-id="w-priv"] .agent-dot.is-flash-blue');
		return !!d && d.getAttribute("data-dot-icon") === "done" && !!d.querySelector("svg.dot-status-icon path") && getComputedStyle(d).animationIterationCount === "infinite";
	})()`)
	evalJS(t, ws, `window.__webClockOffsetMs += 26000; "ok"`)
	time.Sleep(600 * time.Millisecond)
	waitJS(t, ws, `(function(){
		var d = document.querySelector('[data-rail-section="private"] [data-run-id="w-priv"] .agent-dot');
		if (!d || !d.classList.contains("is-flash-blue")) return false;
		var m = getComputedStyle(d).backgroundColor.match(/\d+/g) || [];
		return Number(m[2] || 0) > Number(m[0] || 0) && Number(m[2] || 0) > Number(m[1] || 0);
	})()`)
	// Clicking the rail dot acknowledges the blue blink immediately, switching it to steady blue .is-done while still lingering.
	evalJS(t, ws, `document.querySelector('[data-rail-section="private"] [data-run-id="w-priv"]').click(); "ok"`)
	waitJS(t, ws, `(function(){
		var d = document.querySelector('[data-rail-section="private"] [data-run-id="w-priv"] .agent-dot');
		if (!d || !d.classList.contains("is-done") || d.classList.contains("is-flash-blue")) return false;
		var m = getComputedStyle(d).backgroundColor.match(/\d+/g) || [];
		var after = getComputedStyle(d, "::after");
		var am = after.backgroundColor.match(/\d+/g) || [];
		var aMask = after.maskImage || after.webkitMaskImage || "none";
		return Number(m[2] || 0) > Number(m[0] || 0) && Number(m[2] || 0) > Number(m[1] || 0) &&
			d.getAttribute("data-dot-icon") === "done" && !!d.querySelector("svg.dot-status-icon path") &&
			after.backgroundImage === "none" && aMask === "none" &&
			Number(am[2] || 0) > Number(am[0] || 0) && Number(am[2] || 0) > Number(am[1] || 0);
	})()`)
	evalJS(t, ws, `window.__webClockOffsetMs += 4500; "ok"`)
	waitJS(t, ws, `document.querySelector("[data-rail-dots]").children.length === 0`)

	// Verify /app/settings Animations preview dot uses .is-yellow (start, no icon), .is-red (question, solid filled with ?), and .is-blue (done, solid filled with ✓).
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/settings"})
	time.Sleep(500 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.querySelector('[data-overlay-tab="animations"]')`)
	evalJS(t, ws, `document.querySelector('[data-overlay-tab="animations"]').click(); document.querySelector('#live-overlay-settings [data-test="start"]').click(); "ok"`)
	waitJS(t, ws, `document.getElementById("preview-dot").classList.contains("is-yellow") && !document.getElementById("preview-dot").hasAttribute("data-dot-icon") && document.getElementById("preview-caption").textContent.indexOf("yellow") >= 0`)
	evalJS(t, ws, `document.querySelector('#live-overlay-settings [data-test="question"]').click(); "ok"`)
	waitJS(t, ws, `(function(){
		var pd = document.getElementById("preview-dot");
		if (!pd || !pd.classList.contains("is-red")) return false;
		var after = getComputedStyle(pd, "::after");
		var aMask = after.maskImage || after.webkitMaskImage || "none";
		var am = after.backgroundColor.match(/\d+/g) || [];
		return pd.getAttribute("data-dot-icon") === "waiting" && !!pd.querySelector("svg.dot-status-icon circle") &&
			after.backgroundImage === "none" && aMask === "none" && after.borderTopWidth === "0px" &&
			Number(am[0] || 0) > Number(am[1] || 0) && Number(am[0] || 0) > Number(am[2] || 0);
	})()`)
	evalJS(t, ws, `document.querySelector('#live-overlay-settings [data-test="done"]').click(); "ok"`)
	waitJS(t, ws, `(function(){
		var pd = document.getElementById("preview-dot");
		var pc = document.getElementById("preview-caption");
		if (!pd || !pc || !pd.classList.contains("is-blue") || pc.textContent.indexOf("blue") < 0) return false;
		var after = getComputedStyle(pd, "::after");
		var aMask = after.maskImage || after.webkitMaskImage || "none";
		var am = after.backgroundColor.match(/\d+/g) || [];
		return pd.getAttribute("data-dot-icon") === "done" && !!pd.querySelector("svg.dot-status-icon path") &&
			after.backgroundImage === "none" && aMask === "none" &&
			Number(am[2] || 0) > Number(am[0] || 0) && Number(am[2] || 0) > Number(am[1] || 0);
	})()`)
}

func TestLiveWidgetOpenPopupDotSyncAndTransitionBrowser(t *testing.T) {
	requireChrome(t)
	desktopDir, err := filepath.Abs("../../../desktop")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(desktopDir, "index.html")); err != nil {
		t.Skipf("client/desktop not initialized: %v", err)
	}

	mockBridgeJS := `
		(function(){
			var realNow = Date.now.bind(Date);
			window.__clockOffsetMs = 0;
			Date.now = function() { return realNow() + window.__clockOffsetMs; };
		})();
		window.__mockPrefs = {
			hideOverlay: false, showLogo: true, showProgressBar: false, panelWidthPx: 400,
			dockEdge: "right", dockOffsetPct: 50, dockLocked: false, dockDisplayId: "",
			notifyPrivate: true, notifyBackground: false, notifyPlugins: true, notifySquads: true, notifyTeams: true,
			stagePulseEnabled: true, stagePulseDurationSec: 2.3, blurRadiusPx: 6,
			startFlashEnabled: true, questionFlashEnabled: true, questionSurfaceFlashEnabled: false, doneFlashEnabled: true, flashCount: 3, flashSpeedMs: 560,
			shotBlinkEnabled: true, shotPopupEnabled: true,
			startPopupsEnabled: true, questionPopupsEnabled: true, donePopupsEnabled: true,
			screenshotPopupsEnabled: true, backgroundShotPopupEnabled: true, shotPopupSec: 12.0, donePopupSec: 12.0,
			autoUpdate: true, skippedUpdateVersion: ""
		};
		window.__payloadListeners = [];
		window.__settingsListeners = [];
		window.__buildSnap = function() {
			return {
				state: "live", apiUrl: "https://api.23step.com", appUrl: "https://app.23step.com",
				hasToken: true, tokenPreview: "st_ab…1234", preferences: Object.assign({}, window.__mockPrefs)
			};
		};
		window.step23Desktop = {
			getSettings: function() { return Promise.resolve(window.__buildSnap()); },
			updateSettings: function(p) {
				window.__mockPrefs = Object.assign({}, window.__mockPrefs, p);
				var snap = window.__buildSnap();
				window.__settingsListeners.forEach(function(fn){ fn(snap.preferences); });
				return Promise.resolve(snap);
			},
			resetBlinkSettings: function() { return Promise.resolve(window.__buildSnap()); },
			saveConnection: function() { return Promise.resolve(window.__buildSnap()); },
			openSettingsWindow: function() {},
			previewEffect: function() {},
			openExternal: function() {},
			setInteractive: function() {},
			setLayoutState: function() {},
			onPayload: function(fn) { window.__payloadListeners.push(fn); },
			onSettingsUpdated: function(fn) { window.__settingsListeners.push(fn); },
			onSelectTab: function() {},
			onPreviewEffect: function() {},
			onConnectionState: function() {},
			onToggleExpand: function() {}
		};
	`

	staticFS := http.FileServer(http.Dir(desktopDir))
	fileServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/mock-bridge.js" {
			w.Header().Set("Content-Type", "application/javascript")
			_, _ = w.Write([]byte(mockBridgeJS))
			return
		}
		if r.URL.Path == "/index.html" {
			raw, err := os.ReadFile(filepath.Join(desktopDir, "index.html"))
			if err != nil {
				http.NotFound(w, r)
				return
			}
			html := strings.Replace(string(raw), "</head>", `<script src="./mock-bridge.js"></script></head>`, 1)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(html))
			return
		}
		staticFS.ServeHTTP(w, r)
	}))
	t.Cleanup(fileServer.Close)

	chromeArgs := []string{"--force-device-scale-factor=1", "--remote-debugging-address=127.0.0.1"}
	if ln, err := net.Listen("tcp", "127.0.0.1:9222"); err == nil {
		_ = ln.Close()
		chromeArgs = append(chromeArgs, "--remote-debugging-port=9222")
	}
	port, ws, logBuf := launchChrome(t, chromeArgs...)

	// 1. Desktop Overlay: verify every live dot transition keeps open popup dot & card tone synced with collapsed rail dot.
	setChromeWindow(t, port, ws, 520, 720)
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": fileServer.URL + "/index.html"})
	time.Sleep(450 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!window.__desktopOverlay`)
	emit := func(payloadJS string) {
		t.Helper()
		evalJS(t, ws, `window.__payloadListeners.forEach(function(fn){ fn(`+payloadJS+`); }); "ok"`)
	}
	updatePrefs := func(patchJS string) {
		t.Helper()
		evalJS(t, ws, `window.step23Desktop.updateSettings(`+patchJS+`); "ok"`)
	}

	emit(`{ reason: "snapshot", agents: [] }`)
	waitJS(t, ws, `document.querySelector("[data-rail-dots]").children.length === 0`)

	// Observe data-pop-transition and data-dot-transition mutations so fast CSS animations are deterministically verified.
	evalJS(t, ws, `(function(){
		window.__transitions = [];
		var pop = document.querySelector("[data-shot-pop]");
		var dot = document.querySelector("[data-shot-dot]");
		var obs = new MutationObserver(function(muts){
			muts.forEach(function(m){
				if (m.attributeName === "data-pop-transition" || m.attributeName === "data-dot-transition") {
					var v = m.target.getAttribute(m.attributeName);
					if (v) window.__transitions.push(m.attributeName + ":" + v);
				}
			});
		});
		obs.observe(pop, { attributes: true, attributeFilter: ["data-pop-transition"] });
		obs.observe(dot, { attributes: true, attributeFilter: ["data-dot-transition"] });
		return "ok";
	})()`)

	// A. Start run in stage="starting" -> steady yellow after blink -> stage="thinking" triggers yellow->green transition on BOTH rail dot and popup!
	emit(`{ reason: "run_started", run_id: "sync-1", agents: [
		{ run_id: "sync-1", label: "Sync Popup Dot", prompt: "Sync popup dot with collapsed rail", visibility: "private", is_mine: true, running: true, finalized: false, progress: 12, stage: "starting", stage_label: "Starting", activity: "Booting worker", token_summary: "400 tokens", duration_label: "1s" }
	] }`)
	// Keep popup pinned open via mouseenter so auto-hide doesn't interfere with long sequence.
	evalJS(t, ws, `document.querySelector("[data-shot-pop]").dispatchEvent(new MouseEvent("mouseenter")); "ok"`)
	waitJS(t, ws, `!document.querySelector("[data-shot-pop]").hidden && document.querySelector("[data-shot-pop]").getAttribute("data-pop-tone") === "starting" && document.querySelector("[data-shot-dot]").classList.contains("is-flash-yellow") && document.querySelector('[data-rail-dots] [data-run-id="sync-1"] .agent-dot').classList.contains("is-flash-yellow")`)
	saveShot(t, ws, "popup-sync-desktop-1-yellow-start.png")

	// Expire 3x yellow blink while stage is STILL "starting" -> both dots drop is-flash-yellow and stay steady yellow.
	evalJS(t, ws, `window.__clockOffsetMs += 2600; "ok"`)
	waitJS(t, ws, `(function(){
		var rDot = document.querySelector('[data-rail-dots] [data-run-id="sync-1"] .agent-dot');
		var sDot = document.querySelector("[data-shot-dot]");
		var pop = document.querySelector("[data-shot-pop]");
		if (!rDot || !sDot || !pop || pop.hidden) return false;
		return !rDot.classList.contains("is-flash-yellow") && !sDot.classList.contains("is-flash-yellow") &&
			rDot.getAttribute("data-dot-tone") === "starting" && sDot.getAttribute("data-dot-tone") === "starting" &&
			pop.getAttribute("data-pop-tone") === "starting";
	})()`)

	// Now stage moves from "starting" -> "thinking" -> both dots and popup ignite yellow -> green with starting-to-active animation!
	emit(`{ reason: "run_updated", run_id: "sync-1", agents: [
		{ run_id: "sync-1", label: "Sync Popup Dot", prompt: "Sync popup dot with collapsed rail", visibility: "private", is_mine: true, running: true, finalized: false, progress: 38, stage: "thinking", stage_label: "Thinking", activity: "Analyzing diff", token_summary: "1.6k tokens", duration_label: "4s" }
	] }`)
	waitJS(t, ws, `(function(){
		var parseRGB = function(s) {
			var m = String(s || "").match(/\d+/g) || [];
			return { r: Number(m[0] || 0), g: Number(m[1] || 0), b: Number(m[2] || 0) };
		};
		var rDot = document.querySelector('[data-rail-dots] [data-run-id="sync-1"] .agent-dot');
		var sDot = document.querySelector("[data-shot-dot]");
		var pop = document.querySelector("[data-shot-pop]");
		if (!rDot || !sDot || !pop || pop.hidden) return false;
		var rBg = parseRGB(getComputedStyle(rDot).backgroundColor);
		var sBg = parseRGB(getComputedStyle(sDot).backgroundColor);
		var pBorder = parseRGB(getComputedStyle(pop).borderTopColor);
		return rDot.className === sDot.className &&
			pop.getAttribute("data-pop-tone") === "active" &&
			sDot.getAttribute("data-dot-tone") === "active" &&
			rBg.g > rBg.r && rBg.g > rBg.b &&
			sBg.g > sBg.r && sBg.g > sBg.b &&
			pBorder.g > pBorder.r && pBorder.g > pBorder.b &&
			window.__transitions.indexOf("data-pop-transition:starting-to-active") >= 0 &&
			window.__transitions.indexOf("data-dot-transition:starting-to-active") >= 0;
	})()`)
	saveShot(t, ws, "popup-sync-desktop-2-green-active.png")

	// B. Active run asks a question -> popup + dot sync to blinking red ? -> resolving question returns to GREEN (never falsely yellow!).
	emit(`{ reason: "run_updated", run_id: "sync-1", agents: [
		{ run_id: "sync-1", label: "Sync Popup Dot", prompt: "Sync popup dot with collapsed rail", visibility: "private", is_mine: true, running: true, finalized: false, progress: 52, status: "waiting_for_user", stage: "waiting_for_user", stage_label: "Waiting for user", activity: "Deploy to prod?", token_summary: "2.1k tokens", duration_label: "6s" }
	] }`)
	waitJS(t, ws, `(function(){
		var rDot = document.querySelector('[data-rail-dots] [data-run-id="sync-1"] .agent-dot');
		var sDot = document.querySelector("[data-shot-dot]");
		var pop = document.querySelector("[data-shot-pop]");
		return !!rDot && !!sDot && !!pop && !pop.hidden &&
			rDot.className === sDot.className &&
			sDot.classList.contains("is-waiting") && sDot.classList.contains("is-flash-red") &&
			sDot.getAttribute("data-dot-icon") === "waiting" &&
			pop.getAttribute("data-pop-tone") === "waiting";
	})()`)

	emit(`{ reason: "run_updated", run_id: "sync-1", agents: [
		{ run_id: "sync-1", label: "Sync Popup Dot", prompt: "Sync popup dot with collapsed rail", visibility: "private", is_mine: true, running: true, finalized: false, progress: 64, status: "running", stage: "tool", stage_label: "Running tool", activity: "Deploying", token_summary: "2.9k tokens", duration_label: "9s" }
	] }`)
	waitJS(t, ws, `(function(){
		var parseRGB = function(s) {
			var m = String(s || "").match(/\d+/g) || [];
			return { r: Number(m[0] || 0), g: Number(m[1] || 0), b: Number(m[2] || 0) };
		};
		var rDot = document.querySelector('[data-rail-dots] [data-run-id="sync-1"] .agent-dot');
		var sDot = document.querySelector("[data-shot-dot]");
		var pop = document.querySelector("[data-shot-pop]");
		if (!rDot || !sDot || !pop || pop.hidden) return false;
		var sBg = parseRGB(getComputedStyle(sDot).backgroundColor);
		var pBorder = parseRGB(getComputedStyle(pop).borderTopColor);
		return rDot.className === sDot.className &&
			!sDot.classList.contains("is-waiting") && !sDot.classList.contains("is-flash-yellow") &&
			pop.getAttribute("data-pop-tone") === "active" &&
			sBg.g > sBg.r && sBg.g > sBg.b &&
			pBorder.g > pBorder.r && pBorder.g > pBorder.b &&
			window.__transitions.indexOf("data-pop-transition:to-active") >= 0;
	})()`)

	// C. Even with donePopupsEnabled=false, finishing the run while the start popup is open syncs shotDot & popup border to blinking blue checkmark, and clicking rail acks both!
	updatePrefs(`{ donePopupsEnabled: false }`)
	emit(`{ reason: "run_completed", run_id: "sync-1", agents: [
		{ run_id: "sync-1", label: "Sync Popup Dot", prompt: "Sync popup dot with collapsed rail", visibility: "private", is_mine: true, running: false, finalized: true, progress: 100, status: "completed", status_label: "Completed", stage: "completed", stage_label: "Completed", token_summary: "3.4k tokens", duration_label: "12s" }
	] }`)
	waitJS(t, ws, `(function(){
		var parseRGB = function(s) {
			var m = String(s || "").match(/\d+/g) || [];
			return { r: Number(m[0] || 0), g: Number(m[1] || 0), b: Number(m[2] || 0) };
		};
		var rDot = document.querySelector('[data-rail-dots] [data-run-id="sync-1"] .agent-dot');
		var sDot = document.querySelector("[data-shot-dot]");
		var pop = document.querySelector("[data-shot-pop]");
		if (!rDot || !sDot || !pop || pop.hidden) return false;
		var pBorder = parseRGB(getComputedStyle(pop).borderTopColor);
		return rDot.className === sDot.className &&
			sDot.classList.contains("is-flash-blue") &&
			sDot.getAttribute("data-dot-icon") === "done" &&
			pop.getAttribute("data-pop-tone") === "done" &&
			pBorder.b > pBorder.r && pBorder.b > pBorder.g &&
			window.__transitions.indexOf("data-pop-transition:to-done") >= 0;
	})()`)
	evalJS(t, ws, `document.querySelector('[data-rail-dots] [data-run-id="sync-1"]').click(); "ok"`)
	waitJS(t, ws, `(function(){
		var rDot = document.querySelector('[data-rail-dots] [data-run-id="sync-1"] .agent-dot');
		var sDot = document.querySelector("[data-shot-dot]");
		return !!rDot && !!sDot && rDot.className === sDot.className &&
			sDot.classList.contains("is-done") && !sDot.classList.contains("is-flash-blue") &&
			sDot.getAttribute("data-dot-icon") === "done";
	})()`)
	saveShot(t, ws, "popup-sync-desktop-3-blue-done.png")

	// D. Plugin popup: queued (yellow) -> processing (green transition) -> ready (blue checkmark), synced with collapsed rail!
	updatePrefs(`{ donePopupsEnabled: true }`)
	evalJS(t, ws, `window.__transitions = []; "ok"`)
	emit(`{ reason: "poll", agents: [], plugins: [
		{ id: "lastlook:sess-p1", plugin_id: "lastlook", plugin_name: "LastLook", session_id: "sess-p1", title: "Review PR", status: "queued", stage_label: "Queued", visibility: "private", is_mine: true }
	] }`)
	waitJS(t, ws, `!document.querySelector("[data-shot-pop]").hidden && document.querySelector("[data-shot-pop]").getAttribute("data-pop-tone") === "starting" && document.querySelector("[data-shot-dot]").classList.contains("is-flash-yellow")`)
	evalJS(t, ws, `window.__clockOffsetMs += 2600; "ok"`)
	emit(`{ reason: "poll", agents: [], plugins: [
		{ id: "lastlook:sess-p1", plugin_id: "lastlook", plugin_name: "LastLook", session_id: "sess-p1", title: "Review PR", status: "processing", stage_label: "Synthesizing", visibility: "private", is_mine: true }
	] }`)
	waitJS(t, ws, `(function(){
		var rDot = document.querySelector('[data-rail-dots] [data-run-id="plugin:lastlook:sess-p1"] .agent-dot');
		var sDot = document.querySelector("[data-shot-dot]");
		var pop = document.querySelector("[data-shot-pop]");
		return !!rDot && !!sDot && !!pop && !pop.hidden &&
			rDot.className === sDot.className &&
			pop.getAttribute("data-pop-tone") === "active" &&
			sDot.getAttribute("data-dot-tone") === "active" &&
			window.__transitions.indexOf("data-pop-transition:starting-to-active") >= 0;
	})()`)

	// 2. Web Live Dock parity check (/app/steps): yellow start -> green active transition, question -> green active, and done sync.
	srv, err := New(Config{
		Token:      testToken,
		MediaKey:   testMediaKey,
		Storage:    "local",
		LocalDir:   t.TempDir(),
		OwnerEmail: testOwner,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	setChromeWindow(t, port, ws, 1180, 760)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/steps"})
	time.Sleep(500 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!(window.__agentDock && window.__agentDock.isInitialized && window.__agentDock.isInitialized())`)
	evalJS(t, ws, `window.__agentDock.updatePrefs({ startPopupsEnabled: true, donePopupsEnabled: true }); "ok"`)

	evalJS(t, ws, `(function(){
		var realNow = Date.now.bind(Date);
		window.__webClockOffsetMs = 0;
		Date.now = function() { return realNow() + window.__webClockOffsetMs; };
		window.__webTransitions = [];
		var pop = document.querySelector("[data-shot-pop]");
		var dot = document.querySelector("[data-shot-dot]");
		var obs = new MutationObserver(function(muts){
			muts.forEach(function(m){
				if (m.attributeName === "data-pop-transition" || m.attributeName === "data-dot-transition") {
					var v = m.target.getAttribute(m.attributeName);
					if (v) window.__webTransitions.push(m.attributeName + ":" + v);
				}
			});
		});
		obs.observe(pop, { attributes: true, attributeFilter: ["data-pop-transition"] });
		obs.observe(dot, { attributes: true, attributeFilter: ["data-dot-transition"] });
		window.__agentDock.apply({
			reason: "run_started",
			run_id: "w-sync-1",
			agents: [
				{ run_id: "w-sync-1", label: "Web Sync Run", prompt: "Verify web popup dot sync", visibility: "private", is_mine: true, running: true, finalized: false, progress: 18, stage: "thinking", stage_label: "Thinking", activity: "Editing nav.js", token_summary: "700 tokens", duration_label: "1s", step_url: "/app/runs/w-sync-1" }
			]
		});
		pop.dispatchEvent(new MouseEvent("mouseenter"));
		return "ok";
	})()`)
	waitJS(t, ws, `!document.querySelector("[data-shot-pop]").hidden && document.querySelector("[data-shot-pop]").getAttribute("data-pop-tone") === "starting" && document.querySelector("[data-shot-dot]").classList.contains("is-flash-yellow")`)

	evalJS(t, ws, `window.__webClockOffsetMs += 2600; "ok"`)
	waitJS(t, ws, `(function(){
		var parseRGB = function(s) {
			var m = String(s || "").match(/\d+/g) || [];
			return { r: Number(m[0] || 0), g: Number(m[1] || 0), b: Number(m[2] || 0) };
		};
		var rDot = document.querySelector('[data-rail-dots] [data-run-id="w-sync-1"] .agent-dot');
		var sDot = document.querySelector("[data-shot-dot]");
		var pop = document.querySelector("[data-shot-pop]");
		if (!rDot || !sDot || !pop || pop.hidden) return false;
		var rBg = parseRGB(getComputedStyle(rDot).backgroundColor);
		var sBg = parseRGB(getComputedStyle(sDot).backgroundColor);
		var pBorder = parseRGB(getComputedStyle(pop).borderTopColor);
		return rDot.className === sDot.className &&
			pop.getAttribute("data-pop-tone") === "active" &&
			sDot.getAttribute("data-dot-tone") === "active" &&
			rBg.g > rBg.r && rBg.g > rBg.b &&
			sBg.g > sBg.r && sBg.g > sBg.b &&
			pBorder.g > pBorder.r && pBorder.g > pBorder.b &&
			window.__webTransitions.indexOf("data-pop-transition:starting-to-active") >= 0 &&
			window.__webTransitions.indexOf("data-dot-transition:starting-to-active") >= 0;
	})()`)
	saveShot(t, ws, "popup-sync-web-green-active.png")

	// Web question -> resume active green -> done blue sync.
	evalJS(t, ws, `window.__agentDock.apply({
		reason: "run_updated",
		run_id: "w-sync-1",
		agents: [
			{ run_id: "w-sync-1", label: "Web Sync Run", prompt: "Verify web popup dot sync", visibility: "private", is_mine: true, running: true, finalized: false, progress: 55, status: "waiting_for_user", stage: "waiting_for_user", stage_label: "Waiting for user", activity: "Ship it?", token_summary: "1.4k tokens", duration_label: "5s", step_url: "/app/runs/w-sync-1" }
		]
	}); "ok"`)
	waitJS(t, ws, `document.querySelector("[data-shot-dot]").classList.contains("is-waiting") && document.querySelector("[data-shot-pop]").getAttribute("data-pop-tone") === "waiting"`)

	evalJS(t, ws, `window.__agentDock.apply({
		reason: "run_updated",
		run_id: "w-sync-1",
		agents: [
			{ run_id: "w-sync-1", label: "Web Sync Run", prompt: "Verify web popup dot sync", visibility: "private", is_mine: true, running: true, finalized: false, progress: 72, status: "running", stage: "tool", stage_label: "Running tool", activity: "Testing", token_summary: "1.9k tokens", duration_label: "7s", step_url: "/app/runs/w-sync-1" }
		]
	}); "ok"`)
	waitJS(t, ws, `(function(){
		var rDot = document.querySelector('[data-rail-dots] [data-run-id="w-sync-1"] .agent-dot');
		var sDot = document.querySelector("[data-shot-dot]");
		var pop = document.querySelector("[data-shot-pop]");
		return !!rDot && !!sDot && !!pop && !pop.hidden &&
			rDot.className === sDot.className &&
			pop.getAttribute("data-pop-tone") === "active" &&
			window.__webTransitions.indexOf("data-pop-transition:to-active") >= 0;
	})()`)

	evalJS(t, ws, `window.__agentDock.apply({
		reason: "run_completed",
		run_id: "w-sync-1",
		agents: [
			{ run_id: "w-sync-1", label: "Web Sync Run", prompt: "Verify web popup dot sync", visibility: "private", is_mine: true, running: false, finalized: true, progress: 100, status: "completed", status_label: "Completed", stage: "completed", stage_label: "Completed", token_summary: "2.3k tokens", duration_label: "9s", step_url: "/app/runs/w-sync-1" }
		]
	}); "ok"`)
	waitJS(t, ws, `(function(){
		var rDot = document.querySelector('[data-rail-dots] [data-run-id="w-sync-1"] .agent-dot');
		var sDot = document.querySelector("[data-shot-dot]");
		var pop = document.querySelector("[data-shot-pop]");
		return !!rDot && !!sDot && !!pop && !pop.hidden &&
			rDot.className === sDot.className &&
			sDot.classList.contains("is-flash-blue") &&
			sDot.getAttribute("data-dot-icon") === "done" &&
			pop.getAttribute("data-pop-tone") === "done";
	})()`)
}

func TestQuestionViewScrollAndEnableUpsellBrowser(t *testing.T) {
	requireChrome(t)
	srv, err := New(Config{
		Token:      testToken,
		MediaKey:   testMediaKey,
		Storage:    "local",
		LocalDir:   t.TempDir(),
		OwnerEmail: testOwner,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })
	seedStep(t, ts)

	// Create a run with a long prompt and several steps before a native AskUserQuestion tool call
	// so the question step starts below the initial fold and must be scrolled into view.
	longPrompt := "Audit deployment failover steps across all regions.\n\n" +
		strings.Repeat("- Verify health checks, DNS TTLs, rollback triggers, and traffic drain rules.\n", 18)
	var created contract.CreateRunResponse
	res := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1280,"screen_h":720,"scale":1,"prompt":`+mustJSONStr(t, longPrompt)+`,"session_id":"upsell-sess-1"}`)
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("create run status = %d", res.StatusCode)
	}
	_ = json.NewDecoder(res.Body).Decode(&created)
	res.Body.Close()

	shareRes := authed(t, ts, http.MethodPost, "/runs/"+created.RunID+"/share", `{}`)
	var shared contract.ShareResponse
	_ = json.NewDecoder(shareRes.Body).Decode(&shared)
	shareRes.Body.Close()
	if pubRes := sessionReq(t, http.MethodPatch, ts.URL+"/s/"+shared.ShareID, `{"visibility":"public"}`, testOwner); pubRes.StatusCode != http.StatusOK {
		t.Fatalf("make public status = %d", pubRes.StatusCode)
	} else {
		pubRes.Body.Close()
	}

	sendSpan := func(spanByte byte, offset time.Duration, hookEvent, toolName, argsJSON, text string) {
		t.Helper()
		nowNano := time.Now().Add(offset).UnixNano()
		attrs := []*commonpb.KeyValue{
			{Key: "step23.session_id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "upsell-sess-1"}}},
			{Key: "gen_ai.client.hook.event", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: hookEvent}}},
			{Key: "gen_ai.client.name", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "claude-code"}}},
		}
		if toolName != "" {
			attrs = append(attrs, &commonpb.KeyValue{Key: "gen_ai.tool.name", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: toolName}}})
		}
		if argsJSON != "" {
			attrs = append(attrs, &commonpb.KeyValue{Key: "gen_ai.tool.call.arguments", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: argsJSON}}})
		}
		if text != "" {
			attrs = append(attrs, &commonpb.KeyValue{Key: "gen_ai.content.thought", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: text}}})
		}
		req := &colltrace.ExportTraceServiceRequest{
			ResourceSpans: []*tracepb.ResourceSpans{{
				Resource: &resourcepb.Resource{
					Attributes: []*commonpb.KeyValue{
						{Key: "step23.run_id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: created.RunID}}},
					},
				},
				ScopeSpans: []*tracepb.ScopeSpans{{
					Spans: []*tracepb.Span{{
						TraceId:           bytes.Repeat([]byte{0x77}, 16),
						SpanId:            bytes.Repeat([]byte{spanByte}, 8),
						Name:              "gen_ai.client.hook." + hookEvent,
						StartTimeUnixNano: uint64(nowNano),
						EndTimeUnixNano:   uint64(nowNano + int64(25*time.Millisecond)),
						Attributes:        attrs,
					}},
				}},
			}},
		}
		raw, merr := protojson.Marshal(req)
		if merr != nil {
			t.Fatal(merr)
		}
		r := authed(t, ts, http.MethodPost, "/v1/traces", string(raw))
		r.Body.Close()
		if r.StatusCode != http.StatusOK {
			t.Fatalf("OTLP post status = %d", r.StatusCode)
		}
	}

	for idx := byte(1); idx <= 6; idx++ {
		sendSpan(idx, time.Duration(idx)*time.Second, "PreToolUse", "Bash", `{"command":"echo step-`+strconv.Itoa(int(idx))+` && ls -la"}`, "")
	}
	sendSpan(0x20, 10*time.Second, "PreToolUse", "AskUserQuestion", `{"questions":[{"question":"Roll out to eu-west1 first?"}]}`, "")

	chromeArgs := []string{"--force-device-scale-factor=1", "--remote-debugging-address=127.0.0.1"}
	if ln, err := net.Listen("tcp", "127.0.0.1:9222"); err == nil {
		_ = ln.Close()
		chromeArgs = append(chromeArgs, "--remote-debugging-port=9222")
	}
	port, ws, logBuf := launchChrome(t, chromeArgs...)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	setChromeWindow(t, port, ws, 1280, 760)

	// 1. Open /app/runs while askIn23step is OFF: live widget popup & row must say "View →" (NOT "Answer →").
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/runs"})
	time.Sleep(450 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!(window.__agentDock && window.__step23Live)`)
	evalJS(t, ws, `window.__agentDock.expand(); window.__step23Live.refresh();`)
	waitJS(t, ws, `(function(){
		var rowLink = document.querySelector('[data-agent-row="`+created.RunID+`"] .agent-step-link');
		if (!rowLink) return false;
		var href = rowLink.getAttribute("href") || "";
		return rowLink.textContent.trim() === "View \u2192" &&
			href.indexOf("/s/`+shared.ShareID+`") === 0 &&
			href.indexOf("focus=question") >= 0 &&
			href.indexOf("event=") >= 0;
	})()`)

	// 2. Click "View →" on the live widget row -> navigates to the step, scrolls the waiting step into viewport,
	// and renders the inline ask-in-23step upsell card inside that step.
	evalJS(t, ws, `document.querySelector('[data-agent-row="`+created.RunID+`"] .agent-step-link').click(); "ok"`)
	waitJS(t, ws, `(function(){
		if (location.pathname !== "/s/`+shared.ShareID+`") return false;
		var card = document.querySelector('.ctx-card.is-active');
		if (!card) return false;
		var upsell = card.querySelector('[data-ask-upsell="1"]');
		var btn = card.querySelector('[data-ask-upsell-enable="1"]');
		if (!upsell || !btn) return false;
		var rect = card.getBoundingClientRect();
		var btnRect = btn.getBoundingClientRect();
		var scrollBox = document.querySelector(".context-scroll");
		var boxRect = scrollBox ? scrollBox.getBoundingClientRect() : null;
		return rect.top >= 0 && rect.top < window.innerHeight &&
			btnRect.top >= 0 && btnRect.bottom <= window.innerHeight &&
			(!boxRect || (btnRect.top >= boxRect.top && btnRect.bottom <= boxRect.bottom + 2));
	})()`)
	saveShot(t, ws, "question-step-view-and-upsell.png")

	// 3. Click "Enable answering in 23step" inside the step upsell -> persists pref, shows Enabled + CLI command,
	// and immediately switches the live widget row link from "View →" to "Answer →".
	evalJS(t, ws, `document.querySelector('[data-ask-upsell-enable="1"]').click(); "ok"`)
	waitJS(t, ws, `(function(){
		var upsell = document.querySelector('[data-ask-upsell="1"].is-enabled');
		var copyBtn = document.querySelector('[data-ask-upsell-copy="1"]');
		var rowLink = document.querySelector('[data-agent-row="`+created.RunID+`"] .agent-step-link');
		return !!upsell && !!copyBtn && !!rowLink && rowLink.textContent.trim() === "Answer \u2192";
	})()`)
	saveShot(t, ws, "question-step-upsell-enabled.png")

	// Verify server persisted askIn23step=true.
	rawUIPrefs, err := srv.accounts.MemberUIPrefs(context.Background(), "org_23step", testOwner)
	if err != nil {
		t.Fatalf("MemberUIPrefs: %v", err)
	}
	parsedPrefs, _ := sanitizeWebUIPrefs(json.RawMessage(rawUIPrefs))
	if !parsedPrefs.AskIn23step {
		t.Fatalf("expected persisted AskIn23step=true, got %q", rawUIPrefs)
	}

	// 4. Anonymous public viewer must NOT see the enable upsell card.
	cdpCall(t, ws, "Network.clearBrowserCookies", map[string]any{})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + shared.ShareID + "?focus=question"})
	time.Sleep(450 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.querySelector('.ctx-card.is-active')`)
	if got := evalJS(t, ws, `String(document.querySelectorAll('[data-ask-upsell="1"]').length)`); got != "0" {
		t.Fatalf("anonymous public viewer should not see ask-in-23step upsell, found %s", got)
	}
}

func mustJSONStr(t *testing.T, s string) string {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
