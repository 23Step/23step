package api

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestStatusPagePublicUnifiedAndSignedIn(t *testing.T) {
	srv, err := New(Config{
		Token:        testToken,
		MediaKey:     testMediaKey,
		Storage:      "local",
		LocalDir:     t.TempDir(),
		OwnerEmail:   testOwner,
		GoogleClient: "test-client.apps.googleusercontent.com",
		ServeApp:     "1",
		ServeMCP:     "1",
		AppURL:       "https://dev.23step.com",
		Environment:  "dev",
		AppVersion:   "0.2.0+abc1234",
		AppCommit:    "abc1234",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })
	ts.Client().CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}

	// 1. Public GET /status renders HTML without login; on preprod (dev) it enforces noindex,
	// omits canonical/Smartlook, and shows the preprod banner + dev footer badge.
	res, err := ts.Client().Get(ts.URL + "/status")
	if err != nil {
		t.Fatal(err)
	}
	htmlBody := readBody(t, res)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET /status = %d\n%s", res.StatusCode, htmlBody)
	}
	if ct := res.Header.Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Fatalf("GET /status Content-Type = %q", ct)
	}
	if got := res.Header.Get("X-Robots-Tag"); got != "noindex, nofollow" {
		t.Fatalf("GET /status (dev) X-Robots-Tag = %q, want noindex, nofollow", got)
	}
	if strings.Contains(htmlBody, "web-sdk.smartlook.com") {
		t.Fatal("dev /status should strip Smartlook")
	}
	if strings.Contains(htmlBody, `rel="canonical"`) {
		t.Fatal("dev /status should omit canonical link")
	}
	if strings.Contains(htmlBody, `data-sl-email=`) {
		t.Fatal("anonymous /status should not emit data-sl-email")
	}
	for _, want := range []string{
		"<title>Status · 23step</title>",
		`<meta name="robots" content="noindex, nofollow">`,
		`class="preprod-banner"`,
		"All systems operational",
		`data-component-id="web-app"`,
		`data-component-id="api"`,
		`data-component-id="mcp"`,
		`data-component-id="database"`,
		`data-component-id="storage"`,
		`data-component-id="marketplace"`,
		`href="/app">Sign in</a>`,
		`class="site-footer"`,
		`href="/status">Status</a>`,
		`href="mailto:support@23step.com">support@23step.com</a>`,
		`href="mailto:support@23step.com">Report an issue (support@23step.com)</a>`,
		`<span class="badge site-footer-env">dev</span>`,
	} {
		if !strings.Contains(htmlBody, want) {
			t.Errorf("GET /status HTML missing %q", want)
		}
	}

	// 2. HEAD /status and HEAD /status.json succeed with 200 and empty body.
	for _, p := range []string{"/status", "/status.json"} {
		req, err := http.NewRequest(http.MethodHead, ts.URL+p, nil)
		if err != nil {
			t.Fatal(err)
		}
		hres, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		hb := readBody(t, hres)
		if hres.StatusCode != http.StatusOK || hb != "" {
			t.Fatalf("HEAD %s = %d body=%q", p, hres.StatusCode, hb)
		}
	}

	// 3. JSON via /status.json, ?format=json, and Accept: application/json.
	for _, tc := range []struct {
		name   string
		path   string
		accept string
	}{
		{"status.json", "/status.json", ""},
		{"format=json", "/status?format=json", "text/html"},
		{"accept-json", "/status", "application/json"},
	} {
		req, err := http.NewRequest(http.MethodGet, ts.URL+tc.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if tc.accept != "" {
			req.Header.Set("Accept", tc.accept)
		}
		jres, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw := readBody(t, jres)
		if jres.StatusCode != http.StatusOK {
			t.Fatalf("%s status = %d body=%s", tc.name, jres.StatusCode, raw)
		}
		if ct := jres.Header.Get("Content-Type"); !strings.Contains(ct, "application/json") {
			t.Fatalf("%s Content-Type = %q", tc.name, ct)
		}
		if cors := jres.Header.Get("Access-Control-Allow-Origin"); cors != "*" {
			t.Fatalf("%s Access-Control-Allow-Origin = %q", tc.name, cors)
		}
		var snap statusSnapshot
		if err := json.Unmarshal([]byte(raw), &snap); err != nil {
			t.Fatalf("%s invalid json: %v\n%s", tc.name, err, raw)
		}
		if !snap.OK || snap.Status != statusOperational {
			t.Fatalf("%s snap = %+v", tc.name, snap)
		}
		if snap.Topology != "unified" || snap.Environment != "dev" {
			t.Fatalf("%s topology=%q env=%q", tc.name, snap.Topology, snap.Environment)
		}
		if snap.HealthyCount != snap.TotalCount || snap.TotalCount != 6 {
			t.Fatalf("%s counts = %d/%d, want 6/6", tc.name, snap.HealthyCount, snap.TotalCount)
		}
		if len(snap.RecentChecks) == 0 {
			t.Fatalf("%s missing recent_checks", tc.name)
		}
	}

	// 4. /app/status, /app/status/, and /status/ redirect publicly to /status preserving query string.
	for _, p := range []string{"/app/status?format=json", "/app/status/?format=json", "/status/?format=json"} {
		redir, err := ts.Client().Get(ts.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		redir.Body.Close()
		if redir.StatusCode != http.StatusFound || redir.Header.Get("Location") != "/status?format=json" {
			t.Fatalf("GET %s = %d Location=%q", p, redir.StatusCode, redir.Header.Get("Location"))
		}
	}

	// 4b. CORS OPTIONS preflights and invalid/stale credentials never return 401 on /status or /status.json.
	for _, p := range []string{"/status", "/status.json"} {
		optReq, err := http.NewRequest(http.MethodOptions, ts.URL+p, nil)
		if err != nil {
			t.Fatal(err)
		}
		optRes, err := ts.Client().Do(optReq)
		if err != nil {
			t.Fatal(err)
		}
		optRes.Body.Close()
		if optRes.StatusCode != http.StatusNoContent || optRes.Header.Get("Access-Control-Allow-Origin") != "*" {
			t.Fatalf("OPTIONS %s = %d ACAO=%q", p, optRes.StatusCode, optRes.Header.Get("Access-Control-Allow-Origin"))
		}

		badCredReq, err := http.NewRequest(http.MethodGet, ts.URL+p, nil)
		if err != nil {
			t.Fatal(err)
		}
		badCredReq.Header.Set("Authorization", "Bearer st_invalid_expired_token")
		badCredReq.AddCookie(&http.Cookie{Name: sessionCookie, Value: "invalid.cookie"})
		badRes, err := ts.Client().Do(badCredReq)
		if err != nil {
			t.Fatal(err)
		}
		badRes.Body.Close()
		if badRes.StatusCode != http.StatusOK {
			t.Fatalf("GET %s with stale credentials = %d, want 200", p, badRes.StatusCode)
		}
	}

	// 5. On preprod (dev), robots.txt disallows all crawling to prevent search indexing.
	rob, err := ts.Client().Get(ts.URL + "/robots.txt")
	if err != nil {
		t.Fatal(err)
	}
	robBody := readBody(t, rob)
	if robBody != "User-agent: *\nDisallow: /\n" {
		t.Fatalf("dev /robots.txt = %q, want Disallow: /", robBody)
	}

	// 6. Signed-in user receives the authenticated workspace topbar with profile menu & Smartlook identify.
	signed := sessionReq(t, http.MethodGet, ts.URL+"/status", "", testOwner)
	signedBody := readBody(t, signed)
	if signed.StatusCode != http.StatusOK {
		t.Fatalf("signed-in GET /status = %d", signed.StatusCode)
	}
	assertSmartlookIdentified(t, "signed-in /status", signedBody, testOwner)
	if !strings.Contains(signedBody, `data-profile`) || !strings.Contains(signedBody, `href="/app/dashboard"`) {
		t.Fatal("signed-in /status missing workspace header/profile menu")
	}
}

func TestStatusPageSplitTopologyProbesAndSeverity(t *testing.T) {
	var apiHealthy atomic.Bool
	var mcpHealthy atomic.Bool
	var siteHealthy atomic.Bool
	apiHealthy.Store(true)
	mcpHealthy.Store(true)
	siteHealthy.Store(true)

	apiMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			http.NotFound(w, r)
			return
		}
		if !apiHealthy.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"ok":false}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"version":"v0.2.0"}`))
	}))
	t.Cleanup(apiMock.Close)

	mcpMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			http.NotFound(w, r)
			return
		}
		if !mcpHealthy.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(mcpMock.Close)

	siteMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !siteHealthy.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("<!doctype html><title>23step</title>"))
	}))
	t.Cleanup(siteMock.Close)

	localDir := t.TempDir()
	srv, err := New(Config{
		Token:         testToken,
		MediaKey:      testMediaKey,
		Storage:       "local",
		LocalDir:      localDir,
		OwnerEmail:    testOwner,
		ServeApp:      "1",
		ServeMCP:      "0",
		Environment:   "prod",
		AppURL:        "https://app.23step.com",
		StatusAPIURL:  apiMock.URL,
		StatusMCPURL:  mcpMock.URL,
		StatusSiteURL: siteMock.URL,
		AppVersion:    "0.2.0+prod123",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	fetchSnap := func() statusSnapshot {
		t.Helper()
		res, err := http.Get(ts.URL + "/status.json")
		if err != nil {
			t.Fatal(err)
		}
		raw := readBody(t, res)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("GET /status.json = %d %s", res.StatusCode, raw)
		}
		// Never leak internal filesystem paths, tokens, or loopback IPs in host fields.
		if strings.Contains(raw, localDir) || strings.Contains(raw, testToken) || strings.Contains(raw, "127.0.0.1") {
			t.Fatalf("status.json leaked internal detail:\n%s", raw)
		}
		var snap statusSnapshot
		if err := json.Unmarshal([]byte(raw), &snap); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		return snap
	}

	// 1. All healthy -> operational with 7 components.
	snap := fetchSnap()
	if !snap.OK || snap.Status != statusOperational || snap.Topology != "split" {
		t.Fatalf("all healthy snap = %+v", snap)
	}
	if snap.TotalCount != 7 || snap.HealthyCount != 7 {
		t.Fatalf("counts = %d/%d, want 7/7", snap.HealthyCount, snap.TotalCount)
	}

	// 2. Non-critical outage (MCP down) -> degraded overall.
	mcpHealthy.Store(false)
	srv.statusCache.reset()
	snap = fetchSnap()
	if snap.OK || snap.Status != statusDegraded {
		t.Fatalf("mcp down snap status=%q ok=%v, want degraded/false", snap.Status, snap.OK)
	}
	if snap.Headline != "Partial system degradation" {
		t.Fatalf("mcp down headline = %q", snap.Headline)
	}

	// 3. Critical outage (API down) -> outage overall, HTML page still returns 200.
	mcpHealthy.Store(true)
	apiHealthy.Store(false)
	srv.statusCache.reset()
	snap = fetchSnap()
	if snap.OK || snap.Status != statusOutage {
		t.Fatalf("api down snap status=%q ok=%v, want outage/false", snap.Status, snap.OK)
	}
	htmlRes, err := http.Get(ts.URL + "/status")
	if err != nil {
		t.Fatal(err)
	}
	htmlBody := readBody(t, htmlRes)
	if htmlRes.StatusCode != http.StatusOK {
		t.Fatalf("outage HTML status = %d, want 200", htmlRes.StatusCode)
	}
	if got := htmlRes.Header.Get("X-Robots-Tag"); got != "" {
		t.Fatalf("prod /status X-Robots-Tag = %q, want empty", got)
	}
	assertSmartlookPage(t, htmlBody, htmlRes.Header.Get("Content-Security-Policy"))
	for _, want := range []string{
		`<meta property="og:title" content="Status · 23step">`,
		`<link rel="canonical" href="`,
		"Service disruption detected",
		`data-overall-status="outage"`,
	} {
		if !strings.Contains(htmlBody, want) {
			t.Fatalf("prod /status HTML missing %q", want)
		}
	}
	if strings.Contains(htmlBody, `class="preprod-banner"`) {
		t.Fatalf("prod /status should not show preprod banner")
	}
	robRes, err := http.Get(ts.URL + "/robots.txt")
	if err != nil {
		t.Fatal(err)
	}
	robBody := readBody(t, robRes)
	if !strings.Contains(robBody, "Allow: /status\n") {
		t.Fatalf("prod /robots.txt missing Allow: /status:\n%s", robBody)
	}
}

func TestStatusPageStorageFailureAndSecurityHeaders(t *testing.T) {
	storageRoot := filepath.Join(t.TempDir(), "store")
	srv, err := New(Config{
		Token:      testToken,
		MediaKey:   testMediaKey,
		Storage:    "local",
		LocalDir:   storageRoot,
		OwnerEmail: testOwner,
		ServeApp:   "1",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	// Remove the storage directory (simulate broken storage mount) while keeping SQLite open in a separate dir.
	badRoot := filepath.Join(t.TempDir(), "missing-storage")
	srv.store = &localStore{root: badRoot}
	srv.statusCache.reset()

	req, err := http.NewRequest(http.MethodGet, ts.URL+"/status.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Forwarded-Proto", "https")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw := readBody(t, res)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status.json = %d", res.StatusCode)
	}
	if got := res.Header.Get("Strict-Transport-Security"); got != "max-age=31536000; includeSubDomains" {
		t.Fatalf("HSTS = %q", got)
	}
	if got := res.Header.Get("X-Frame-Options"); got != "DENY" {
		t.Fatalf("X-Frame-Options = %q", got)
	}
	if strings.Contains(raw, badRoot) {
		t.Fatalf("status.json leaked local storage path %q:\n%s", badRoot, raw)
	}

	var snap statusSnapshot
	if err := json.Unmarshal([]byte(raw), &snap); err != nil {
		t.Fatal(err)
	}
	if snap.OK || snap.Status != statusOutage {
		t.Fatalf("broken storage snap = %+v", snap)
	}
	var storageComp *statusComponent
	for i := range snap.Components {
		if snap.Components[i].ID == "storage" {
			storageComp = &snap.Components[i]
		}
	}
	if storageComp == nil || storageComp.Status != statusOutage {
		t.Fatalf("storage component = %+v, want outage", storageComp)
	}
	_ = os.RemoveAll(storageRoot)
}

func TestStatusPageCachingAndRefreshCooldown(t *testing.T) {
	var hits atomic.Int32
	apiMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(apiMock.Close)

	srv, err := New(Config{
		Token:        testToken,
		MediaKey:     testMediaKey,
		Storage:      "local",
		LocalDir:     t.TempDir(),
		OwnerEmail:   testOwner,
		ServeApp:     "1",
		StatusAPIURL: apiMock.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	// Multiple rapid requests share one probe evaluation.
	for i := 0; i < 4; i++ {
		res, err := http.Get(ts.URL + "/status.json")
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("expected 1 cached probe hit, got %d", got)
	}

	// Immediate ?refresh=1 is throttled by the 5s cooldown.
	res, err := http.Get(ts.URL + "/status.json?refresh=1")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if got := hits.Load(); got != 1 {
		t.Fatalf("expected refresh within cooldown to stay at 1 hit, got %d", got)
	}

	// Once cooldown elapses, ?refresh=1 runs a fresh probe and records a second history point.
	srv.statusCache.mu.Lock()
	srv.statusCache.at = time.Now().UTC().Add(-(statusRefreshMinInterval + time.Second))
	srv.statusCache.mu.Unlock()

	res2, err := http.Get(ts.URL + "/status.json?refresh=1")
	if err != nil {
		t.Fatal(err)
	}
	raw := readBody(t, res2)
	if got := hits.Load(); got != 2 {
		t.Fatalf("expected refresh after cooldown to trigger 2nd hit, got %d", got)
	}
	var snap statusSnapshot
	if err := json.Unmarshal([]byte(raw), &snap); err != nil {
		t.Fatal(err)
	}
	if len(snap.RecentChecks) != 2 {
		t.Fatalf("recent_checks len = %d, want 2", len(snap.RecentChecks))
	}
}

func TestStatusPageBrowserLayoutAndLiveRefresh(t *testing.T) {
	requireChrome(t)

	var mcpHealthy atomic.Bool
	mcpHealthy.Store(true)

	apiMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(apiMock.Close)

	mcpMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !mcpHealthy.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(mcpMock.Close)

	siteMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("<!doctype html><title>23step</title>"))
	}))
	t.Cleanup(siteMock.Close)

	srv, err := New(Config{
		Token:         testToken,
		MediaKey:      testMediaKey,
		Storage:       "local",
		LocalDir:      t.TempDir(),
		OwnerEmail:    testOwner,
		ServeApp:      "1",
		ServeMCP:      "0",
		Environment:   "prod",
		AppURL:        "https://app.23step.com",
		StatusAPIURL:  apiMock.URL,
		StatusMCPURL:  mcpMock.URL,
		StatusSiteURL: siteMock.URL,
		AppVersion:    "0.2.0+status1",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	_, wsURL, _ := launchChrome(t, "--force-device-scale-factor=1", "--remote-debugging-address=127.0.0.1", "--remote-debugging-port=0")
	cdp := dialCDP(t, wsURL)
	cdp.call("Page.enable", nil)

	shotDir := strings.TrimSpace(os.Getenv("STEP23_STATUS_SHOT_DIR"))
	saveShot := func(name string) {
		if shotDir == "" {
			return
		}
		raw := cdp.call("Page.captureScreenshot", map[string]any{
			"format":                "png",
			"captureBeyondViewport": true,
		})
		var shot struct {
			Data string `json:"data"`
		}
		if err := json.Unmarshal(raw, &shot); err != nil || shot.Data == "" {
			t.Fatalf("screenshot %s failed", name)
		}
		buf, err := base64.StdEncoding.DecodeString(shot.Data)
		if err != nil {
			t.Fatal(err)
		}
		_ = os.MkdirAll(shotDir, 0o755)
		if err := os.WriteFile(filepath.Join(shotDir, name), buf, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Desktop viewport check.
	cdp.call("Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 1280, "height": 900, "deviceScaleFactor": 1, "mobile": false,
	})
	cdp.call("Page.navigate", map[string]any{"url": ts.URL + "/status"})
	cdp.waitJS(`document.readyState === "complete" && !!document.querySelector("[data-status-page]")`)

	if got := cdp.eval(`document.documentElement.scrollWidth <= window.innerWidth`); got != "true" {
		t.Fatalf("desktop /status horizontal overflow detected")
	}
	if got := cdp.eval(`document.querySelector("[data-status-headline]").textContent`); got != "All systems operational" {
		t.Fatalf("desktop headline = %q", got)
	}
	if got := cdp.eval(`String(document.querySelectorAll("[data-component-id]").length)`); got != "7" {
		t.Fatalf("component count = %s, want 7", got)
	}
	saveShot("status-desktop-operational.png")

	// Simulate MCP degradation, expire refresh cooldown, click Refresh button in DOM.
	mcpHealthy.Store(false)
	srv.statusCache.mu.Lock()
	srv.statusCache.at = time.Now().UTC().Add(-(statusRefreshMinInterval + time.Second))
	srv.statusCache.mu.Unlock()

	cdp.eval(`document.querySelector("[data-status-refresh]").click()`)
	cdp.waitJS(`document.querySelector("[data-status-page]").getAttribute("data-overall-status") === "degraded"`)
	if got := cdp.eval(`document.querySelector("[data-status-headline]").textContent`); got != "Partial system degradation" {
		t.Fatalf("refreshed headline = %q", got)
	}
	if got := cdp.eval(`String(document.querySelectorAll(".status-bar:not(.is-empty)").length)`); got != "2" {
		t.Fatalf("filled status bars after refresh = %s, want 2", got)
	}
	if got := cdp.eval(`String(document.querySelectorAll(".status-bar").length)`); got != "30" {
		t.Fatalf("total status bar slots = %s, want 30", got)
	}
	saveShot("status-desktop-degraded.png")

	// Mobile viewport check (390px) — zero horizontal overflow.
	cdp.call("Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 390, "height": 844, "deviceScaleFactor": 1, "mobile": true,
	})
	cdp.waitJS(`window.innerWidth === 390`)
	if got := cdp.eval(`document.documentElement.scrollWidth <= window.innerWidth`); got != "true" {
		t.Fatalf("mobile 390px /status horizontal overflow detected")
	}
	saveShot("status-mobile-degraded.png")
}

