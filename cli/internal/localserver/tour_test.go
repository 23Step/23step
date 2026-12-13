package localserver

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/coder/websocket"
)

func TestLocalProductTourAssetsAndHeaders(t *testing.T) {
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

	// Seed a run so /app/sessions/{id} and /s/{id} render real pages.
	runResp, err := http.Post(ts.URL+"/runs", "application/json", strings.NewReader(`{"session_id":"sess-tour-1","session_title":"Tour fixture session","prompt":"Inspect local tour","hostname":"mac-dev","git_repo":"23step","git_branch":"main","screen_w":1280,"screen_h":720,"scale":1}`))
	if err != nil || runResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /runs err=%v status=%v", err, runResp)
	}
	var created contract.CreateRunResponse
	_ = json.NewDecoder(runResp.Body).Decode(&created)
	runResp.Body.Close()

	// 1. Every local page includes the Product tour trigger, local-tour host, auto-start flag, and hashed assets.
	pages := []string{
		"/",
		"/app",
		"/app/dashboard",
		"/app/sessions",
		"/app/sessions/sess-tour-1",
		"/app/runs",
		"/app/steps",
		"/app/launch",
		"/app/watchtower",
		"/app/plugins",
		"/app/settings",
		"/s/" + created.RunID,
	}
	for _, p := range pages {
		resp, err := http.Get(ts.URL + p)
		if err != nil {
			t.Fatalf("GET %s: %v", p, err)
		}
		html := string(readAllClose(t, resp.Body))
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status=%d", p, resp.StatusCode)
		}
		for _, want := range []string{
			`data-local-tour="1"`,
			`data-tour-auto="1"`,
			`data-start-tour`,
			`>Product tour</button>`,
			localAssetURL("product_tour.css"),
			localAssetURL("product_tour.js"),
		} {
			if !strings.Contains(html, want) {
				t.Errorf("GET %s missing %q", p, want)
			}
		}
	}

	// Settings exposes #local-server-mcp target anchor for the final tour step.
	settingsResp, err := http.Get(ts.URL + "/app/settings")
	if err != nil {
		t.Fatalf("GET /app/settings: %v", err)
	}
	settingsHTML := string(readAllClose(t, settingsResp.Body))
	if !strings.Contains(settingsHTML, `id="local-server-mcp"`) {
		t.Fatalf("GET /app/settings missing id=\"local-server-mcp\"")
	}

	// 2. Hashed product_tour.css and product_tour.js serve 200, immutable cache, ETag 304, and zero Cloud-only leaks.
	forbidden := []string{
		"/app/marketplace",
		"/app/billing",
		"/app/brain",
		"/app/admin",
		"onboarding_wizard",
		"smartlook",
		"support_chat",
	}
	for _, name := range []string{"product_tour.css", "product_tour.js"} {
		assetPath := localAssetURL(name)
		resp, err := http.Get(ts.URL + assetPath)
		if err != nil {
			t.Fatalf("GET %s: %v", assetPath, err)
		}
		body := string(readAllClose(t, resp.Body))
		if resp.StatusCode != http.StatusOK || len(body) == 0 {
			t.Fatalf("GET %s status=%d len=%d", assetPath, resp.StatusCode, len(body))
		}
		if cc := resp.Header.Get("Cache-Control"); !strings.Contains(cc, "immutable") {
			t.Errorf("GET %s Cache-Control=%q, want immutable", assetPath, cc)
		}
		etag := resp.Header.Get("ETag")
		if etag == "" {
			t.Fatalf("GET %s missing ETag", assetPath)
		}
		req304, _ := http.NewRequest(http.MethodGet, ts.URL+assetPath, nil)
		req304.Header.Set("If-None-Match", etag)
		r304, err := http.DefaultClient.Do(req304)
		if err != nil {
			t.Fatalf("GET %s 304 check: %v", assetPath, err)
		}
		_ = readAllClose(t, r304.Body)
		if r304.StatusCode != http.StatusNotModified {
			t.Errorf("GET %s If-None-Match=%s got %d, want 304", assetPath, etag, r304.StatusCode)
		}

		low := strings.ToLower(body)
		for _, bad := range forbidden {
			if strings.Contains(low, bad) {
				t.Errorf("%s leaked Cloud-only token %q", name, bad)
			}
		}
	}
}

func TestLocalProductTourStateAPI(t *testing.T) {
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

	getState := func() (done, pending bool) {
		t.Helper()
		resp, err := http.Get(ts.URL + "/app/tour")
		if err != nil {
			t.Fatalf("GET /app/tour: %v", err)
		}
		raw := readAllClose(t, resp.Body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /app/tour status=%d body=%s", resp.StatusCode, string(raw))
		}
		var out struct {
			OK          bool `json:"ok"`
			TourDone    bool `json:"tour_done"`
			TourPending bool `json:"tour_pending"`
		}
		if err := json.Unmarshal(raw, &out); err != nil || !out.OK {
			t.Fatalf("GET /app/tour invalid json=%s err=%v", string(raw), err)
		}
		return out.TourDone, out.TourPending
	}

	postTour := func(body string, headers map[string]string) (*http.Response, string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, ts.URL+"/app/tour", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", ts.URL)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp, string(readAllClose(t, resp.Body))
	}

	// 1. Fresh server starts with tour pending.
	if done, pending := getState(); done || !pending {
		t.Fatalf("initial tour state done=%v pending=%v, want false/true", done, pending)
	}

	// 2. Cross-origin POST is rejected with 403.
	xResp, _ := postTour(`{"action":"complete"}`, map[string]string{"Origin": "https://evil.example"})
	if xResp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin Origin POST /app/tour got %d, want 403", xResp.StatusCode)
	}
	sfsResp, _ := postTour(`{"action":"complete"}`, map[string]string{"Sec-Fetch-Site": "cross-site"})
	if sfsResp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-site Sec-Fetch-Site POST /app/tour got %d, want 403", sfsResp.StatusCode)
	}

	// 3. Invalid action returns 400.
	badResp, _ := postTour(`{"action":"bogus"}`, nil)
	if badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid action got %d, want 400", badResp.StatusCode)
	}

	// 4. Complete clears data-tour-auto="1" across pages.
	okResp, okBody := postTour(`{"action":"complete"}`, nil)
	if okResp.StatusCode != http.StatusOK || !strings.Contains(okBody, `"tour_done":true`) {
		t.Fatalf("POST complete status=%d body=%s", okResp.StatusCode, okBody)
	}
	if done, pending := getState(); !done || pending {
		t.Fatalf("after complete done=%v pending=%v, want true/false", done, pending)
	}
	dashResp, _ := http.Get(ts.URL + "/app/dashboard")
	dashHTML := string(readAllClose(t, dashResp.Body))
	if strings.Contains(dashHTML, `data-tour-auto="1"`) {
		t.Fatalf("expected data-tour-auto removed after complete")
	}

	// 5. Reset re-arms data-tour-auto="1".
	rstResp, rstBody := postTour(`{"action":"reset"}`, nil)
	if rstResp.StatusCode != http.StatusOK || !strings.Contains(rstBody, `"tour_pending":true`) {
		t.Fatalf("POST reset status=%d body=%s", rstResp.StatusCode, rstBody)
	}
	dashResp2, _ := http.Get(ts.URL + "/app/dashboard")
	dashHTML2 := string(readAllClose(t, dashResp2.Body))
	if !strings.Contains(dashHTML2, `data-tour-auto="1"`) {
		t.Fatalf("expected data-tour-auto re-armed after reset")
	}

	// 6. Skip persists done=true.
	skipResp, skipBody := postTour(`{"action":"skip"}`, nil)
	if skipResp.StatusCode != http.StatusOK || !strings.Contains(skipBody, `"tour_done":true`) {
		t.Fatalf("POST skip status=%d body=%s", skipResp.StatusCode, skipBody)
	}

	// 7. Auth token enforcement when Token is set.
	authedSrv, err := New(Config{
		DataDir: t.TempDir(),
		Token:   "tour-secret-token",
		Version: "test-local",
	})
	if err != nil {
		t.Fatalf("New authed: %v", err)
	}
	t.Cleanup(func() { _ = authedSrv.Close() })
	authedTS := httptest.NewServer(authedSrv.Handler())
	t.Cleanup(authedTS.Close)

	unauthGet, err := http.Get(authedTS.URL + "/app/tour")
	if err != nil {
		t.Fatal(err)
	}
	_ = readAllClose(t, unauthGet.Body)
	if unauthGet.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauth GET /app/tour got %d, want 401", unauthGet.StatusCode)
	}

	authReq, _ := http.NewRequest(http.MethodPost, authedTS.URL+"/app/tour", strings.NewReader(`{"action":"complete"}`))
	authReq.Header.Set("Authorization", "Bearer tour-secret-token")
	authReq.Header.Set("Origin", authedTS.URL)
	authReq.Header.Set("Content-Type", "application/json")
	authResp, err := http.DefaultClient.Do(authReq)
	if err != nil {
		t.Fatal(err)
	}
	authBody := string(readAllClose(t, authResp.Body))
	if authResp.StatusCode != http.StatusOK || !strings.Contains(authBody, `"tour_done":true`) {
		t.Fatalf("authed POST /app/tour status=%d body=%s", authResp.StatusCode, authBody)
	}
}

func TestLocalProductTourBrowserE2E(t *testing.T) {
	chrome := findTourTestChrome()
	if chrome == "" {
		t.Skip("Chrome / chrome-headless-shell not installed")
	}

	srv, err := New(Config{
		DataDir:   t.TempDir(),
		RedactPII: true,
		Version:   "test-local-e2e",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	// Seed a real session & run so Sessions, Runs, Dashboard, and Step Viewer all have content.
	runResp, err := http.Post(ts.URL+"/runs", "application/json", strings.NewReader(`{"session_id":"sess-e2e-tour","session_title":"Fix checkout latency","prompt":"Profile slow query and verify dashboard","hostname":"mac-dev","git_repo":"23step","git_branch":"main","screen_w":1280,"screen_h":720,"scale":1}`))
	if err != nil || runResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /runs err=%v status=%v", err, runResp)
	}
	var created contract.CreateRunResponse
	_ = json.NewDecoder(runResp.Body).Decode(&created)
	runResp.Body.Close()

	ws := startAndConnectTourChrome(t, chrome, ts.URL+"/")
	defer ws.Close(websocket.StatusNormalClosure, "")

	shotDir := strings.TrimSpace(os.Getenv("STEP23_TOUR_SHOT_DIR"))
	dumpShot := func(name string) {
		if shotDir == "" {
			return
		}
		_ = os.MkdirAll(shotDir, 0o755)
		res := tourCDPCall(t, ws, "Page.captureScreenshot", map[string]any{"format": "png"})
		var out struct {
			Data string `json:"data"`
		}
		if json.Unmarshal(res, &out) == nil && out.Data != "" {
			if raw, err := base64.StdEncoding.DecodeString(out.Data); err == nil {
				_ = os.WriteFile(filepath.Join(shotDir, name), raw, 0o644)
			}
		}
	}

	// 1. First visit to "/" auto-opens the product tour on Step 1 (Dashboard).
	waitTourJS(t, ws, `!!window.__step23Wizard && window.__step23Wizard.state().active === true && window.__step23Wizard.state().stepId === "dashboard"`)

	auditStep := func(wantID, wantPath, wantNavText string) {
		t.Helper()
		res := evalTourJS(t, ws, fmt.Sprintf(`(function(){
			var st = window.__step23Wizard.state();
			if (!st.active) return "inactive";
			if (st.stepId !== %q) return "stepId:" + st.stepId;
			var p = window.location.pathname;
			if (%q === "/app/dashboard" ? (p !== "/" && p !== "/app" && p !== "/app/dashboard") : (p !== %q)) {
				return "path:" + p;
			}
			var nav = document.querySelector('.site-nav a[aria-current="page"]');
			var navTxt = nav ? nav.textContent.trim() : "";
			if (navTxt !== %q) return "nav:" + navTxt;
			if (!st.targetFound) return "target_not_found";
			if (document.documentElement.scrollWidth > window.innerWidth + 1) {
				return "overflow:" + document.documentElement.scrollWidth + ">" + window.innerWidth;
			}
			var tip = document.querySelector("[data-wizard-tooltip]");
			if (!tip) return "missing_tip";
			var r = tip.getBoundingClientRect();
			if (r.left < -1 || r.right > window.innerWidth + 1 || r.top < -1 || r.bottom > window.innerHeight + 1) {
				return "tip_oob:" + JSON.stringify({r:r, vw:window.innerWidth, vh:window.innerHeight});
			}
			return "ok";
		})()`, wantID, wantPath, wantPath, wantNavText))
		if res != "ok" {
			t.Fatalf("step %s audit failed: %s", wantID, res)
		}
	}

	auditStep("dashboard", "/app/dashboard", "Dashboard")
	dumpShot("local-tour-1-dashboard.png")

	clickNext := func(wantID, wantPath, wantNav string) {
		t.Helper()
		evalTourJS(t, ws, `document.querySelector("[data-wizard-next]").click(); "ok"`)
		waitTourJS(t, ws, fmt.Sprintf(`!!window.__step23Wizard && window.__step23Wizard.state().active === true && window.__step23Wizard.state().stepId === %q && window.location.pathname === %q`, wantID, wantPath))
		time.Sleep(260 * time.Millisecond)
		auditStep(wantID, wantPath, wantNav)
	}

	// 2. Dashboard -> Sessions
	clickNext("sessions", "/app/sessions", "Sessions")
	dumpShot("local-tour-2-sessions.png")

	// 3. Sessions -> Runs
	clickNext("runs", "/app/runs", "Runs")
	dumpShot("local-tour-3-runs.png")

	// 4. Runs -> Launch (full-page nav resumed from sessionStorage)
	clickNext("launch", "/app/launch", "Launch")
	launchCheck := evalTourJS(t, ws, `(function(){
		var top = document.querySelector(".launch-top");
		var comp = document.querySelector('section.launch-composer[aria-label="Session launch composer"]');
		var arrow = document.querySelector(".wizard-arrow");
		var txt = (document.querySelector("[data-wizard-tooltip]") || {}).textContent || "";
		if (!top || !comp) return "missing_el";
		var pl = arrow ? arrow.getAttribute("data-placement") : "";
		if (pl !== "bottom") return "launch_arrow_placement:" + pl;
		if (txt.indexOf("--enable-launches") < 0) return "missing_enable_launches_tip";
		if (txt.indexOf("Allowlisted exec") < 0) return "missing_allowlisted_badge";
		return "ok";
	})()`)
	if launchCheck != "ok" {
		t.Fatalf("launch step check failed: %s", launchCheck)
	}
	dumpShot("local-tour-4-launch.png")

	// 5. Launch -> Watchtower (full-page nav resumed from sessionStorage)
	clickNext("watchtower", "/app/watchtower", "Watchtower")
	wtCheck := evalTourJS(t, ws, `(function(){
		var head = document.querySelector(".wt-hero-head");
		var spot = document.querySelector("[data-wizard-spotlight]");
		var arrow = document.querySelector(".wizard-arrow");
		var txt = (document.querySelector("[data-wizard-tooltip]") || {}).textContent || "";
		if (!head || !spot) return "missing_el";
		var pl = arrow ? arrow.getAttribute("data-placement") : "";
		if (pl !== "bottom") return "arrow_placement:" + pl;
		if (txt.indexOf("Watchtower") < 0) return "missing_title";
		if (txt.indexOf("Inventory & Policy File") < 0 || txt.indexOf("23step watchtower proxy") < 0) return "missing_howto";
		return "ok";
	})()`)
	if wtCheck != "ok" {
		t.Fatalf("watchtower step check failed: %s", wtCheck)
	}
	dumpShot("local-tour-5-watchtower.png")

	// 6. Watchtower -> Plugins
	clickNext("plugins", "/app/plugins", "Plugins")
	dumpShot("local-tour-6-plugins.png")

	// 7. Plugins -> Settings (Live Agent Dock & Overlay)
	clickNext("live-dock", "/app/settings", "Settings")
	dockCheck := evalTourJS(t, ws, `(function(){
		var rail = document.querySelector("[data-dock-rail]");
		var arrow = document.querySelector(".wizard-arrow");
		if (!rail) return "missing_rail";
		var pl = arrow ? arrow.getAttribute("data-placement") : "";
		if (pl !== "left") return "arrow_placement:" + pl;
		var txt = (document.querySelector("[data-wizard-tooltip]") || {}).textContent || "";
		if (txt.indexOf("Notifications") < 0) return "missing_notifications_tab";
		if (txt.indexOf("Popups") >= 0) return "stale_popups_tab";
		return "ok";
	})()`)
	if dockCheck != "ok" {
		t.Fatalf("live-dock step spotlight check failed: %s", dockCheck)
	}
	dumpShot("local-tour-7-live-dock.png")

	// 8. Live Overlay -> Settings (Local MCP & Privacy)
	clickNext("settings-mcp", "/app/settings", "Settings")
	if lastBtn := evalTourJS(t, ws, `document.querySelector("[data-wizard-next]").textContent.trim()`); !strings.Contains(lastBtn, "Finish tour") {
		t.Fatalf("expected Finish tour label on final step, got %q", lastBtn)
	}
	dumpShot("local-tour-8-settings-mcp.png")

	// 9. Verify Previous across same-tab (settings-mcp -> live-dock), cross-tab (live-dock -> plugins), and full-page nav (plugins -> watchtower -> launch).
	evalTourJS(t, ws, `document.querySelector("[data-wizard-prev]").click(); "ok"`)
	waitTourJS(t, ws, `window.__step23Wizard.state().stepId === "live-dock" && window.location.pathname === "/app/settings"`)
	evalTourJS(t, ws, `document.querySelector("[data-wizard-prev]").click(); "ok"`)
	waitTourJS(t, ws, `window.__step23Wizard.state().stepId === "plugins" && window.location.pathname === "/app/plugins"`)
	evalTourJS(t, ws, `document.querySelector("[data-wizard-prev]").click(); "ok"`)
	waitTourJS(t, ws, `!!window.__step23Wizard && window.__step23Wizard.state().stepId === "watchtower" && window.location.pathname === "/app/watchtower"`)
	evalTourJS(t, ws, `document.querySelector("[data-wizard-prev]").click(); "ok"`)
	waitTourJS(t, ws, `!!window.__step23Wizard && window.__step23Wizard.state().stepId === "launch" && window.location.pathname === "/app/launch"`)
	clickNext("watchtower", "/app/watchtower", "Watchtower")
	clickNext("plugins", "/app/plugins", "Plugins")
	clickNext("live-dock", "/app/settings", "Settings")
	clickNext("settings-mcp", "/app/settings", "Settings")

	// 8. Click Finish tour -> closes tour and persists server-side.
	evalTourJS(t, ws, `document.querySelector("[data-wizard-next]").click(); "ok"`)
	waitTourJS(t, ws, `window.__step23Wizard.state().active === false && document.querySelector("[data-local-tour-overlay]").hidden === true`)
	time.Sleep(350 * time.Millisecond)

	tourResp, err := http.Get(ts.URL + "/app/tour")
	if err != nil {
		t.Fatal(err)
	}
	tourBody := string(readAllClose(t, tourResp.Body))
	if !strings.Contains(tourBody, `"tour_done":true`) {
		t.Fatalf("expected server tour_done=true after Finish tour, got %s", tourBody)
	}

	// 9. Reload "/" -> tour stays closed.
	tourCDPCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/"})
	time.Sleep(500 * time.Millisecond)
	waitTourJS(t, ws, `!!window.__step23Wizard && !!document.querySelector("[data-start-tour]")`)
	if activeAfterReload := evalTourJS(t, ws, `String(window.__step23Wizard.state().active)`); activeAfterReload != "false" {
		t.Fatalf("expected tour closed after reload once completed, active=%s", activeAfterReload)
	}

	// 10. Navigating to /s/{id} and clicking Product tour replays cleanly from Step 1 (Dashboard).
	tourCDPCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + created.RunID})
	time.Sleep(500 * time.Millisecond)
	waitTourJS(t, ws, `!!window.__step23Wizard && !!document.querySelector("[data-start-tour]")`)
	if activeOnStep := evalTourJS(t, ws, `String(window.__step23Wizard.state().active)`); activeOnStep != "false" {
		t.Fatalf("expected tour closed on /s/{id}, active=%s", activeOnStep)
	}
	evalTourJS(t, ws, `document.querySelector("[data-start-tour]").click(); "ok"`)
	waitTourJS(t, ws, `window.__step23Wizard.state().active === true && window.__step23Wizard.state().stepId === "dashboard" && window.location.pathname === "/app/dashboard"`)

	// 11. Escape key closes the active tour.
	tourCDPCall(t, ws, "Input.dispatchKeyEvent", map[string]any{"type": "keyDown", "key": "Escape", "code": "Escape"})
	waitTourJS(t, ws, `window.__step23Wizard.state().active === false`)

	// 12. Explicit ?tour=1 query param opens the tour and strips ?tour=1 from URL.
	tourCDPCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/sessions?tour=1"})
	time.Sleep(500 * time.Millisecond)
	waitTourJS(t, ws, `window.__step23Wizard.state().active === true && window.__step23Wizard.state().stepId === "dashboard"`)
	if searchStr := evalTourJS(t, ws, `window.location.search`); strings.Contains(searchStr, "tour=1") {
		t.Fatalf("expected ?tour=1 stripped from URL, got search=%q", searchStr)
	}

	// 13. Mobile viewport (390x844): topbar + active tooltip stay in bounds with zero horizontal overflow.
	tourCDPCall(t, ws, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 390, "height": 844, "deviceScaleFactor": 2, "mobile": true,
	})
	time.Sleep(350 * time.Millisecond)
	mobileAudit := evalTourJS(t, ws, `(function(){
		if (document.documentElement.scrollWidth > window.innerWidth + 1) {
			return "overflow:" + document.documentElement.scrollWidth + ">" + window.innerWidth;
		}
		var tip = document.querySelector("[data-wizard-tooltip]");
		if (!tip) return "missing_tip";
		var r = tip.getBoundingClientRect();
		if (r.left < -1 || r.right > window.innerWidth + 1 || r.top < -1 || r.bottom > window.innerHeight + 1) {
			return "tip_oob:" + JSON.stringify({r:r, vw:window.innerWidth, vh:window.innerHeight});
		}
		return "ok";
	})()`)
	if mobileAudit != "ok" {
		t.Fatalf("mobile viewport audit failed: %s", mobileAudit)
	}
	dumpShot("local-tour-mobile.png")
}

// --- Headless Chrome CDP helpers (preferring chrome-headless-shell on macOS) ---

type tourSyncBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *tourSyncBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *tourSyncBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

var tourShellExecTargetRe = regexp.MustCompile(`(?m)^\s*exec\s+("[^"]+"|'[^']+'|\S+)`)

func isTourRegularFile(p string) bool {
	if strings.TrimSpace(p) == "" {
		return false
	}
	st, err := os.Stat(p)
	if err != nil || st.IsDir() {
		return false
	}
	if st.Size() > 0 && st.Size() <= 4096 {
		if raw, rerr := os.ReadFile(p); rerr == nil && bytes.HasPrefix(raw, []byte("#!")) {
			if m := tourShellExecTargetRe.FindSubmatch(raw); len(m) == 2 {
				target := strings.Trim(string(m[1]), `"'`)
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

func isTourHeadlessShell(bin string) bool {
	check := func(p string) bool {
		base := strings.ToLower(filepath.Base(p))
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

func resolveTourHeadlessBin(bin string) string {
	if isTourHeadlessShell(bin) {
		if resolved, err := filepath.EvalSymlinks(bin); err == nil && isTourRegularFile(resolved) {
			return resolved
		}
	}
	return bin
}

func findTourTestChrome() string {
	if envBin := strings.TrimSpace(os.Getenv("CHROME_BIN")); isTourRegularFile(envBin) {
		return resolveTourHeadlessBin(envBin)
	}
	if runtime.GOOS == "darwin" {
		if p, err := exec.LookPath("chrome-headless-shell"); err == nil && isTourRegularFile(p) {
			return resolveTourHeadlessBin(p)
		}
		home, _ := os.UserHomeDir()
		for _, dir := range []string{
			filepath.Join(home, ".local", "bin"),
			"/opt/homebrew/bin",
			"/usr/local/bin",
		} {
			cand := filepath.Join(dir, "chrome-headless-shell")
			if isTourRegularFile(cand) {
				return resolveTourHeadlessBin(cand)
			}
		}
		archOrder := []string{"x64", "arm64"}
		if runtime.GOARCH == "arm64" {
			archOrder = []string{"arm64", "x64"}
		}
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
			sort.Sort(sort.Reverse(sort.StringSlice(dirs)))
			for _, d := range dirs {
				base := filepath.Join(pwRoot, d)
				for _, arch := range archOrder {
					cand := filepath.Join(base, "chrome-headless-shell-mac-"+arch, "chrome-headless-shell")
					if isTourRegularFile(cand) {
						return cand
					}
				}
				legacy := filepath.Join(base, "chrome-mac", "headless_shell")
				if isTourRegularFile(legacy) {
					return legacy
				}
			}
		}
	}
	for _, name := range []string{"chrome-headless-shell", "google-chrome", "google-chrome-stable", "chromium", "chromium-browser"} {
		if p, err := exec.LookPath(name); err == nil && isTourRegularFile(p) {
			return resolveTourHeadlessBin(p)
		}
	}
	if runtime.GOOS == "darwin" {
		for _, macPath := range []string{
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			"/Applications/Chromium.app/Contents/MacOS/Chromium",
		} {
			if isTourRegularFile(macPath) {
				return macPath
			}
		}
	}
	return ""
}

var tourDevToolsWSRe = regexp.MustCompile(`DevTools listening on ws://(?:\[::1\]|127\.0\.0\.1|localhost):(\d+)/`)

func tourDevToolsPort(profileDir, stderrText string) int {
	if raw, err := os.ReadFile(filepath.Join(profileDir, "DevToolsActivePort")); err == nil {
		if line, _, _ := strings.Cut(strings.TrimSpace(string(raw)), "\n"); line != "" {
			if p, perr := strconv.Atoi(strings.TrimSpace(line)); perr == nil && p > 0 {
				return p
			}
		}
	}
	if m := tourDevToolsWSRe.FindStringSubmatch(stderrText); len(m) == 2 {
		if p, perr := strconv.Atoi(m[1]); perr == nil && p > 0 {
			return p
		}
	}
	return 0
}

func tourCleanChromeEnv() []string {
	env := os.Environ()
	if runtime.GOOS != "linux" {
		return env
	}
	out := make([]string, 0, len(env))
	for _, kv := range env {
		// GitHub Actions ubuntu-latest often exports a synthetic/disabled D-Bus address
		// that causes headless Chrome to spam dbus/bus.cc parse errors and stall startup.
		if strings.HasPrefix(kv, "DBUS_SESSION_BUS_ADDRESS=") || strings.HasPrefix(kv, "DBUS_SYSTEM_BUS_ADDRESS=") {
			continue
		}
		out = append(out, kv)
	}
	return out
}

func startAndConnectTourChrome(t *testing.T, chromeBin, initialURL string) *websocket.Conn {
	t.Helper()
	var lastErr error
	var lastLogs string
	for attempt := 0; attempt < 2; attempt++ {
		ws, logs, err := startTourTestChromeOnce(t, chromeBin, initialURL)
		if err == nil {
			return ws
		}
		lastErr = err
		lastLogs = logs
		time.Sleep(300 * time.Millisecond)
	}
	t.Fatalf("headless Chrome CDP target failed after 2 attempts: %v\n%s", lastErr, lastLogs)
	return nil
}

func startTourTestChromeOnce(t *testing.T, chromeBin, initialURL string) (*websocket.Conn, string, error) {
	t.Helper()
	profileDir, err := os.MkdirTemp("", "step23-tour-chrome-*")
	if err != nil {
		return nil, "", err
	}
	removeProfile := func() {
		for i := 0; i < 5; i++ {
			if err := os.RemoveAll(profileDir); err == nil {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	args := []string{
		"--remote-debugging-address=127.0.0.1",
		"--remote-debugging-port=0",
		"--remote-allow-origins=*",
		"--user-data-dir=" + profileDir,
		"--no-sandbox",
		"--disable-gpu",
		"--disable-dev-shm-usage",
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-extensions",
		"--disable-background-networking",
		"--disable-component-update",
		"--disable-default-apps",
		"--disable-sync",
		"--metrics-recording-only",
		"--mute-audio",
		"--password-store=basic",
		"--use-mock-keychain",
		"--disable-features=Translate,BackForwardCache,MediaRouter,OptimizationHints",
		"--window-size=1280,860",
	}
	if !isTourHeadlessShell(chromeBin) {
		args = append(args, "--headless=new")
		if runtime.GOOS == "darwin" {
			args = append(args, "--window-position=-32000,-32000")
		}
	}
	args = append(args, initialURL)

	logBuf := &tourSyncBuf{}
	cmd := exec.Command(chromeBin, args...)
	cmd.Env = tourCleanChromeEnv()
	cmd.Stdout = logBuf
	cmd.Stderr = logBuf
	if err := cmd.Start(); err != nil {
		removeProfile()
		return nil, "", fmt.Errorf("start chrome %s: %w", chromeBin, err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	killProc := func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		select {
		case <-exited:
		case <-time.After(2 * time.Second):
		}
	}

	ws, err := waitTourCDPPage(profileDir, logBuf, exited)
	if err != nil {
		killProc()
		removeProfile()
		return nil, logBuf.String(), err
	}
	// Register directory removal before process kill (LIFO cleanup) so Chrome
	// exits first and trailing helper writes cannot leak temp files.
	t.Cleanup(removeProfile)
	t.Cleanup(killProc)
	return ws, logBuf.String(), nil
}

func waitTourCDPPage(profileDir string, logBuf *tourSyncBuf, exited <-chan error) (*websocket.Conn, error) {
	deadline := time.Now().Add(30 * time.Second)
	client := &http.Client{Timeout: 2 * time.Second}
	var lastErr error
	for time.Now().Before(deadline) {
		select {
		case waitErr := <-exited:
			return nil, fmt.Errorf("chrome exited before CDP was ready: %v", waitErr)
		default:
		}
		port := tourDevToolsPort(profileDir, logBuf.String())
		if port > 0 {
			listURL := fmt.Sprintf("http://127.0.0.1:%d/json/list", port)
			resp, err := client.Get(listURL)
			if err != nil {
				lastErr = err
			} else {
				var targets []struct {
					Type                 string `json:"type"`
					WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
				}
				_ = json.NewDecoder(resp.Body).Decode(&targets)
				resp.Body.Close()
				for _, tgt := range targets {
					if tgt.Type == "page" && tgt.WebSocketDebuggerURL != "" {
						ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
						ws, _, dialErr := websocket.Dial(ctx, tgt.WebSocketDebuggerURL, nil)
						cancel()
						if dialErr == nil {
							ws.SetReadLimit(16 << 20)
							return ws, nil
						}
						lastErr = dialErr
					}
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	if lastErr != nil {
		return nil, fmt.Errorf("CDP page target never appeared: %w", lastErr)
	}
	return nil, fmt.Errorf("CDP page target never appeared (DevToolsActivePort not written)")
}

var tourCDPMsgID int

func tourCDPCallErr(ws *websocket.Conn, method string, params map[string]any) (json.RawMessage, error) {
	tourCDPMsgID++
	id := tourCDPMsgID
	payload, _ := json.Marshal(map[string]any{
		"id":     id,
		"method": method,
		"params": params,
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := ws.Write(ctx, websocket.MessageText, payload); err != nil {
		return nil, fmt.Errorf("CDP write %s: %w", method, err)
	}
	for {
		_, msg, err := ws.Read(ctx)
		if err != nil {
			return nil, fmt.Errorf("CDP read %s: %w", method, err)
		}
		var env struct {
			ID     int             `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(msg, &env) != nil || env.ID != id {
			continue
		}
		if env.Error != nil {
			return nil, fmt.Errorf("CDP %s error: %s", method, env.Error.Message)
		}
		return env.Result, nil
	}
}

func isTransientCDPNavErr(err error) bool {
	if err == nil {
		return false
	}
	s := err.Error()
	return strings.Contains(s, "Inspected target navigated or closed") ||
		strings.Contains(s, "Execution context was destroyed") ||
		strings.Contains(s, "Cannot find context with specified id")
}

func tourCDPCall(t *testing.T, ws *websocket.Conn, method string, params map[string]any) json.RawMessage {
	t.Helper()
	res, err := tourCDPCallErr(ws, method, params)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func evalTourJSErr(ws *websocket.Conn, expr string) (string, error) {
	res, err := tourCDPCallErr(ws, "Runtime.evaluate", map[string]any{
		"expression":    expr,
		"returnByValue": true,
		"awaitPromise":  true,
	})
	if err != nil {
		return "", err
	}
	var parsed struct {
		Result struct {
			Type  string `json:"type"`
			Value any    `json:"value"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text string `json:"text"`
		} `json:"exceptionDetails"`
	}
	if err := json.Unmarshal(res, &parsed); err != nil {
		return "", fmt.Errorf("decode Runtime.evaluate: %w (%s)", err, string(res))
	}
	if parsed.ExceptionDetails != nil {
		return "", fmt.Errorf("JS exception for %q: %s", expr, parsed.ExceptionDetails.Text)
	}
	switch v := parsed.Result.Value.(type) {
	case string:
		return v, nil
	case bool:
		return strconv.FormatBool(v), nil
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64), nil
	case nil:
		return "", nil
	default:
		b, _ := json.Marshal(v)
		return string(b), nil
	}
}

func evalTourJS(t *testing.T, ws *websocket.Conn, expr string) string {
	t.Helper()
	val, err := evalTourJSErr(ws, expr)
	if err != nil {
		t.Fatal(err)
	}
	return val
}

func waitTourJS(t *testing.T, ws *websocket.Conn, condExpr string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		val, err := evalTourJSErr(ws, "Boolean("+condExpr+")")
		if err != nil {
			if isTransientCDPNavErr(err) {
				lastErr = err
				time.Sleep(100 * time.Millisecond)
				continue
			}
			t.Fatal(err)
		}
		if val == "true" {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	state, stateErr := evalTourJSErr(ws, `JSON.stringify({path:location.pathname, search:location.search, wizard:window.__step23Wizard ? window.__step23Wizard.state() : null})`)
	if stateErr != nil {
		t.Fatalf("timed out waiting for %s (lastErr=%v, stateErr=%v)", condExpr, lastErr, stateErr)
	}
	t.Fatalf("timed out waiting for %s (state=%s)", condExpr, state)
}
