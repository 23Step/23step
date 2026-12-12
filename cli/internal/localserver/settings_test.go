package localserver

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestLocalSettingsPageAndLivePreferencesRoundTrip(t *testing.T) {
	srv, err := New(Config{
		DataDir:   t.TempDir(),
		RedactPII: true,
		Version:   "test-local",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	// 1. Default GET /app/settings renders live notifications + live widget tuning controls with zero Cloud-only elements.
	resp, err := http.Get(ts.URL + "/app/settings")
	if err != nil {
		t.Fatalf("GET /app/settings: %v", err)
	}
	bodyBytes := readAllClose(t, resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /app/settings status=%d body=%s", resp.StatusCode, bodyBytes)
	}
	html := string(bodyBytes)
	for _, want := range []string{
		`href="/app/settings" aria-current="page"`,
		`id="live-notif-form"`,
		`data-notif-endpoint="/app/live/preferences"`,
		`id="pref-notify-background"`,
		`id="live-overlay-settings"`,
		`data-ui-endpoint="/app/live/preferences"`,
		`id="web-overlay-toggle"`,
		`id="pref-show-logo"`,
		`id="pref-show-progress"`,
		`id="pref-ask-in-23step"`,
		`id="pref-panel-width"`,
		`id="pref-dock-locked"`,
		`id="btn-reset-dock-pos"`,
		`data-dock-edge-btn="top"`,
		`id="pref-blur-radius"`,
		`id="pref-shot-sec"`,
		`id="pref-done-sec"`,
		`data-overlay-tab="display"`,
		`data-overlay-tab="notifications"`,
		`data-overlay-tab="animations"`,
		`id="pref-notify-private"`,
		`id="pref-start-popups"`,
		`id="pref-question-popups"`,
		`id="pref-done-popups"`,
		`id="pref-screenshot-popups"`,
		`id="notif-preset-summary"`,
		`data-notif-preset="all"`,
		`data-notif-preset="question_shot"`,
		`data-notif-preset="quiet"`,
		`data-test="shot"`,
		`id="btn-reset-blink"`,
		ts.URL + `/mcp`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("GET /app/settings missing %q", want)
		}
	}
	for _, forbidden := range []string{
		`data-overlay-tab="popups"`,
		`data-overlay-panel="popups"`,
		`id="pref-notify-start"`,
		`id="pref-notify-question"`,
		`id="pref-notify-done"`,
		`id="pref-notify-screenshots"`,
		`data-notif-preset="question"`,
		`data-notif-preset="done"`,
		`data-notif-preset="shot"`,
		`data-notif-preset="question_done"`,
		"pref-notify-squads",
		"pref-notify-teams",
		"pref-notify-plugins",
		"/app/billing",
		"/app/marketplace",
	} {
		if strings.Contains(html, forbidden) {
			t.Errorf("GET /app/settings leaked Cloud-only or removed element %q", forbidden)
		}
	}

	// Default notify_background should be false, and merged notification + popup controls should live inside #overlay-panel-notifications.
	if strings.Contains(html, `id="pref-notify-background" type="checkbox" name="notify_background" value="1" checked`) {
		t.Errorf("expected notify_background unchecked by default")
	}
	notifTabIdx := strings.Index(html, `id="overlay-panel-notifications"`)
	animTabIdx := strings.Index(html, `id="overlay-panel-animations"`)
	for _, needle := range []string{`id="live-notif-form"`, `id="pref-shot-popup"`, `id="pref-done-sec"`, `id="pref-bg-shot-popup"`, `id="notif-preset-summary"`} {
		idx := strings.Index(html, needle)
		if notifTabIdx < 0 || animTabIdx < 0 || idx <= notifTabIdx || idx >= animTabIdx {
			t.Errorf("expected %s inside #overlay-panel-notifications (notif=%d idx=%d anim=%d)", needle, notifTabIdx, idx, animTabIdx)
		}
	}

	// 2. POST /app/live/preferences saves ui_prefs + notify_background + show_progress_bar.
	postResp, err := http.Post(ts.URL+"/app/live/preferences", "application/json", strings.NewReader(`{
		"notify_background": true,
		"ui_prefs": {
			"showLogo": false,
			"showProgressBar": true,
			"dockEdge": "bottom",
			"dockOffsetPct": 35,
			"dockLocked": true,
			"notifyPrivate": false,
			"blurRadiusPx": 12,
			"flashCount": 5,
			"backgroundShotPopupEnabled": false
		}
	}`))
	if err != nil {
		t.Fatalf("POST /app/live/preferences: %v", err)
	}
	postBody := readAllClose(t, postResp.Body)
	if postResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /app/live/preferences status=%d body=%s", postResp.StatusCode, postBody)
	}
	var prefOut struct {
		OK               bool           `json:"ok"`
		NotifyBackground bool           `json:"notify_background"`
		ShowProgressBar  bool           `json:"show_progress_bar"`
		UIPrefs          map[string]any `json:"ui_prefs"`
	}
	if err := json.Unmarshal(postBody, &prefOut); err != nil {
		t.Fatalf("decode POST response: %v (%s)", err, postBody)
	}
	if !prefOut.OK || !prefOut.NotifyBackground || !prefOut.ShowProgressBar {
		t.Fatalf("unexpected POST /app/live/preferences output: %+v", prefOut)
	}
	if got := prefOut.UIPrefs["blurRadiusPx"]; got != float64(12) {
		t.Fatalf("blurRadiusPx = %v, want 12", got)
	}

	// 3. GET /app/live/snapshot reflects saved notify_background, show_progress_bar, and ui_prefs.
	snapResp, err := http.Get(ts.URL + "/app/live/snapshot")
	if err != nil {
		t.Fatalf("GET /app/live/snapshot: %v", err)
	}
	var snap LiveSnapshot
	if err := json.Unmarshal(readAllClose(t, snapResp.Body), &snap); err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}
	if snap.NotifyBackground == nil || !*snap.NotifyBackground {
		t.Fatalf("expected snapshot notify_background=true, got %v", snap.NotifyBackground)
	}
	if snap.ShowProgressBar == nil || !*snap.ShowProgressBar {
		t.Fatalf("expected snapshot show_progress_bar=true, got %v", snap.ShowProgressBar)
	}
	if snap.UIPrefs["blurRadiusPx"] != float64(12) {
		t.Fatalf("expected snapshot ui_prefs.blurRadiusPx=12, got %v", snap.UIPrefs["blurRadiusPx"])
	}
	if snap.UIPrefs["dockEdge"] != "bottom" || snap.UIPrefs["dockOffsetPct"] != float64(35) || snap.UIPrefs["dockLocked"] != true {
		t.Fatalf("expected snapshot dock prefs bottom/35/true, got %+v", snap.UIPrefs)
	}
	if snap.UIPrefs["notifyPrivate"] != false {
		t.Fatalf("expected snapshot notifyPrivate=false, got %v", snap.UIPrefs["notifyPrivate"])
	}

	// 4. Reload GET /app/settings hydrates data-server-ui-prefs and checked notify_background.
	resp2, err := http.Get(ts.URL + "/app/settings")
	if err != nil {
		t.Fatalf("reload GET /app/settings: %v", err)
	}
	html2 := string(readAllClose(t, resp2.Body))
	if !strings.Contains(html2, `id="pref-notify-background" type="checkbox" name="notify_background" value="1" checked`) {
		t.Errorf("expected reloaded /app/settings to check #pref-notify-background")
	}
	if !strings.Contains(html2, `&#34;blurRadiusPx&#34;:12`) {
		t.Errorf("expected reloaded /app/settings to embed persisted blurRadiusPx=12 in data-server-ui-prefs")
	}

	// 5. Non-JS form POST /app/settings toggles notify_background back off and redirects to /app/settings.
	noRedirectClient := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	formResp, err := noRedirectClient.PostForm(ts.URL+"/app/settings", url.Values{
		"action": {"notifications"},
	})
	if err != nil {
		t.Fatalf("POST /app/settings form: %v", err)
	}
	_ = readAllClose(t, formResp.Body)
	if formResp.StatusCode != http.StatusSeeOther || formResp.Header.Get("Location") != "/app/settings" {
		t.Fatalf("expected 303 -> /app/settings, got %d %q", formResp.StatusCode, formResp.Header.Get("Location"))
	}
	getPrefResp, err := http.Get(ts.URL + "/app/live/preferences")
	if err != nil {
		t.Fatalf("GET /app/live/preferences: %v", err)
	}
	var afterForm struct {
		NotifyBackground bool `json:"notify_background"`
	}
	if err := json.Unmarshal(readAllClose(t, getPrefResp.Body), &afterForm); err != nil {
		t.Fatalf("decode GET prefs: %v", err)
	}
	if afterForm.NotifyBackground {
		t.Fatalf("expected notify_background=false after form submit without checkbox")
	}
}

func TestLocalSettingsNotificationsTabBrowser(t *testing.T) {
	chrome := findTourTestChrome()
	if chrome == "" {
		t.Skip("Chrome / chrome-headless-shell not installed")
	}

	srv, err := New(Config{
		DataDir:   t.TempDir(),
		RedactPII: true,
		Version:   "test-local-notif-tab",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	_ = srv.store.SetPref(context.Background(), localTourDoneKVKey, "1")
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	ws := startAndConnectTourChrome(t, chrome, ts.URL+"/app/settings")
	defer ws.Close(websocket.StatusNormalClosure, "")

	waitTourJS(t, ws, `!!document.getElementById("overlay-tab-notifications") && !!window.__step23Live`)
	evalTourJS(t, ws, `localStorage.removeItem("step23_web_ui_prefs_v1"); document.getElementById("overlay-tab-notifications").click(); "ok"`)
	waitTourJS(t, ws, `document.getElementById("overlay-panel-notifications").hidden === false && document.getElementById("pref-notify-done") === null && document.getElementById("pref-notify-private").checked === true && document.getElementById("pref-start-popups").checked === false && document.getElementById("pref-question-popups").checked === true && document.getElementById("pref-done-popups").checked === false && document.getElementById("pref-screenshot-popups").checked === true && document.getElementById("mode-notify-start").textContent === "Blinks only" && document.getElementById("mode-notify-question").textContent === "Popups & blinks" && document.getElementById("mode-notify-done").textContent === "Blinks only" && document.getElementById("mode-notify-screenshots").textContent === "Popups & blinks" && document.getElementById("pref-notify-background").checked === false && document.getElementById("notif-preset-summary").textContent === "Default"`)

	if shotDir := strings.TrimSpace(os.Getenv("STEP23_TOUR_SHOT_DIR")); shotDir != "" {
		time.Sleep(200 * time.Millisecond)
		evalTourJS(t, ws, `document.getElementById("live-overlay-settings").scrollIntoView({block:"start"}); "ok"`)
		time.Sleep(120 * time.Millisecond)
		raw := tourCDPCall(t, ws, "Page.captureScreenshot", map[string]any{"format": "png"})
		var shot struct {
			Data string `json:"data"`
		}
		if json.Unmarshal(raw, &shot) == nil && shot.Data != "" {
			if b, derr := base64.StdEncoding.DecodeString(shot.Data); derr == nil {
				_ = os.MkdirAll(shotDir, 0o755)
				_ = os.WriteFile(filepath.Join(shotDir, "local-web-settings-notifications-tab.png"), b, 0o644)
			}
		}
	}

	// Disable Private notifications (pop-ups only) and verify server persistence.
	evalTourJS(t, ws, `document.getElementById("pref-notify-private").click(); "ok"`)
	waitTourJS(t, ws, `document.getElementById("pref-notify-private").checked === false && document.getElementById("ui-prefs-status").textContent === "Saved"`)

	// Start a new local (private) run -> rail dot and yellow blink appear, but popup stays hidden!
	runResp, err := http.Post(ts.URL+"/runs", "application/json", strings.NewReader(`{"session_id":"sess-priv-quiet","session_title":"Private local task","prompt":"Private local task","hostname":"mac-dev","screen_w":1280,"screen_h":720,"scale":1}`))
	if err != nil || runResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /runs err=%v status=%v", err, runResp)
	}
	runResp.Body.Close()
	evalTourJS(t, ws, `window.__step23Live.refresh(); "ok"`)
	waitTourJS(t, ws, `document.querySelectorAll("[data-rail-dots] [data-run-id]").length === 1 && !!document.querySelector("[data-rail-dots] .agent-dot.is-flash-yellow") && document.querySelector("[data-tab-live-count]").textContent === "1"`)
	if got := evalTourJS(t, ws, `String(document.querySelector("[data-shot-pop]").hidden)`); got != "true" {
		t.Fatalf("expected private run popup to stay hidden when notifyPrivate=false, got hidden=%s", got)
	}

	// Toggle Completed and Screenshots pop-ups independently (leaving blinks intact) and verify #bg-shot-subrow dims when screenshot pop-ups are off.
	evalTourJS(t, ws, `document.getElementById("pref-done-popups").click(); "ok"`)
	waitTourJS(t, ws, `document.getElementById("pref-done-popups").checked === true && document.getElementById("pref-done-flash").checked === true && document.getElementById("mode-notify-done").textContent === "Popups & blinks" && document.getElementById("pref-screenshot-popups").checked === true && document.getElementById("pref-shot-blink").checked === true && !document.getElementById("bg-shot-subrow").classList.contains("is-popups-muted")`)

	evalTourJS(t, ws, `document.getElementById("pref-screenshot-popups").click(); document.getElementById("pref-done-popups").click(); "ok"`)
	waitTourJS(t, ws, `document.getElementById("pref-screenshot-popups").checked === false && document.getElementById("pref-shot-blink").checked === true && document.getElementById("mode-notify-screenshots").textContent === "Blinks only" && document.getElementById("bg-shot-subrow").classList.contains("is-popups-muted") && document.getElementById("pref-done-popups").checked === false && document.getElementById("mode-notify-done").textContent === "Blinks only"`)

	// Quick presets only contain All, Questions & Screenshots, and Quiet; turning a single pop-up back on after Quiet auto-re-enables master pop-ups.
	evalTourJS(t, ws, `document.querySelector('#live-overlay-settings [data-notif-preset="question_shot"]').click(); "ok"`)
	waitTourJS(t, ws, `document.getElementById("notif-preset-summary").textContent === "Questions & Screenshots" && document.getElementById("mode-notify-start").textContent === "Off" && document.getElementById("mode-notify-question").textContent === "Popups & blinks" && document.getElementById("mode-notify-done").textContent === "Off" && document.getElementById("mode-notify-screenshots").textContent === "Popups & blinks"`)
	evalTourJS(t, ws, `document.querySelector('#live-overlay-settings [data-notif-preset="quiet"]').click(); "ok"`)
	waitTourJS(t, ws, `document.getElementById("notif-preset-summary").textContent === "Quiet" && document.getElementById("pref-shot-popup").checked === false && document.querySelector("#overlay-panel-notifications [data-popup-dependent]").classList.contains("is-popups-muted")`)
	evalTourJS(t, ws, `document.getElementById("pref-question-popups").click(); "ok"`)
	waitTourJS(t, ws, `document.getElementById("pref-shot-popup").checked === true && document.getElementById("pref-question-popups").checked === true && document.getElementById("mode-notify-question").textContent === "Popups only" && !document.querySelector("#overlay-panel-notifications [data-popup-dependent]").classList.contains("is-popups-muted")`)

	// Master pop-up toggle dims popup-dependent controls, and inline Animations jump link switches tabs.
	evalTourJS(t, ws, `document.getElementById("pref-shot-popup").click(); "ok"`)
	waitTourJS(t, ws, `document.querySelector("#overlay-panel-notifications [data-popup-dependent]").classList.contains("is-popups-muted")`)
	evalTourJS(t, ws, `document.querySelector('[data-overlay-jump-tab="animations"]').click(); "ok"`)
	waitTourJS(t, ws, `document.getElementById("overlay-panel-animations").hidden === false && document.getElementById("overlay-panel-notifications").hidden === true`)

	// Verify notifyPrivate=false persisted on local server snapshot.
	snapResp, err := http.Get(ts.URL + "/app/live/snapshot")
	if err != nil {
		t.Fatalf("GET /app/live/snapshot: %v", err)
	}
	var snap LiveSnapshot
	if err := json.Unmarshal(readAllClose(t, snapResp.Body), &snap); err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}
	if snap.UIPrefs["notifyPrivate"] != false {
		t.Fatalf("expected persisted notifyPrivate=false, got %v", snap.UIPrefs["notifyPrivate"])
	}
}

func readAllClose(t *testing.T, r interface{ Read([]byte) (int, error); Close() error }) []byte {
	t.Helper()
	defer r.Close()
	var buf []byte
	tmp := make([]byte, 4096)
	for {
		n, err := r.Read(tmp)
		if n > 0 {
			buf = append(buf, tmp[:n]...)
		}
		if err != nil {
			break
		}
	}
	return buf
}
