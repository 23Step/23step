package localserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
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
		`id="pref-panel-width"`,
		`id="pref-dock-locked"`,
		`id="btn-reset-dock-pos"`,
		`data-dock-edge-btn="top"`,
		`id="pref-blur-radius"`,
		`id="pref-shot-sec"`,
		`id="pref-done-sec"`,
		`data-overlay-tab="display"`,
		`data-overlay-tab="popups"`,
		`data-overlay-tab="animations"`,
		`id="notif-preset-summary"`,
		`data-notif-preset="question"`,
		`data-test="shot"`,
		`id="btn-reset-blink"`,
		ts.URL + `/mcp`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("GET /app/settings missing %q", want)
		}
	}
	for _, forbidden := range []string{
		"pref-notify-squads",
		"pref-notify-teams",
		"pref-notify-plugins",
		"/app/billing",
		"/app/marketplace",
	} {
		if strings.Contains(html, forbidden) {
			t.Errorf("GET /app/settings leaked Cloud-only element %q", forbidden)
		}
	}

	// Default notify_background should be false.
	if strings.Contains(html, `id="pref-notify-background" type="checkbox" name="notify_background" value="1" checked`) {
		t.Errorf("expected notify_background unchecked by default")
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
