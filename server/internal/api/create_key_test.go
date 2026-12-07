package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/server/internal/tenant"
)

func TestCreateKeyPagePrefillAndLoginRedirect(t *testing.T) {
	_, appTS, srv := newLoginServers(t)

	// 1. Unsigned browser visiting /app/account?create=1&... or /app/keys/new?... preserves query params through /auth/start.
	for _, target := range []string{
		"/app/account?create=1&scopes=runs%3Aread+runs%3Awrite&name=claude-code",
		"/app/keys/new?scopes=runs%3Awrite&name=cursor",
	} {
		res := doAccept(t, appTS, http.MethodGet, target, "app.23step.com", "text/html", "")
		want := "/auth/start?next=" + url.QueryEscape(target)
		if res.code != http.StatusFound || res.header.Get("Location") != want {
			t.Fatalf("unsigned GET %s = %d loc=%q, want 302 %q", target, res.code, res.header.Get("Location"), want)
		}
	}

	// 2. Signed-in user visiting /app/account?create=1&scopes=runs:read+runs:write&name=claude-code gets focused pre-filled form.
	createBoth := doCookie(t, appTS, http.MethodGet, "/app/account?create=1&scopes=runs%3Aread+runs%3Awrite&name=claude-code", "app.23step.com", "text/html", stepCookie(testOwner))
	if createBoth.code != http.StatusOK {
		t.Fatalf("create=1 status = %d", createBoth.code)
	}
	for _, want := range []string{
		`<h1>Create an API key</h1>`,
		`id="create-key-name" name="name" value="claude-code"`,
		`value="runs:read runs:write"`,
		`data-hint="Uploads agent runs and powers 23step Overlay &amp; MCP with a single key." selected`,
		`id="create-key-progress"`,
		`id="create-key-submit"`,
	} {
		if !strings.Contains(createBoth.body, want) {
			t.Fatalf("create=1 page missing %q\nbody:\n%s", want, createBoth.body)
		}
	}
	if strings.Contains(createBoth.body, `id="create-key-progress" type="checkbox" name="progress_bar" value="1" checked`) {
		t.Fatal("expected create-key progress bar checkbox to be unchecked (opt-in) by default")
	}
	if strings.Contains(createBoth.body, `<h2>Billing</h2>`) {
		t.Fatal("focused create-key page should not render billing clutter")
	}

	// 2b. Passing &progress=1 pre-checks the opt-in live widget progress bar checkbox.
	createWithProg := doCookie(t, appTS, http.MethodGet, "/app/account?create=1&scopes=runs%3Awrite&name=claude-code&progress=1", "app.23step.com", "text/html", stepCookie(testOwner))
	if createWithProg.code != http.StatusOK || !strings.Contains(createWithProg.body, `id="create-key-progress" type="checkbox" name="progress_bar" value="1" checked`) {
		t.Fatalf("expected &progress=1 to pre-check #create-key-progress:\n%s", createWithProg.body)
	}

	// 3. /app/keys/new defaults to runs:write + 23step-agent, and ?scopes=runs:read defaults to 23step-mcp.
	newDefault := doCookie(t, appTS, http.MethodGet, "/app/keys/new", "app.23step.com", "text/html", stepCookie(testOwner))
	if newDefault.code != http.StatusOK {
		t.Fatalf("/app/keys/new status = %d", newDefault.code)
	}
	if !strings.Contains(newDefault.body, `value="23step-agent"`) || !strings.Contains(newDefault.body, `value="runs:write" data-hint="Uploads agent turns, tool calls, commands, and browser frames." selected`) {
		t.Fatalf("/app/keys/new unexpected defaults:\n%s", newDefault.body)
	}

	newRead := doCookie(t, appTS, http.MethodGet, "/app/keys/new?scopes=runs%3Aread", "app.23step.com", "text/html", stepCookie(testOwner))
	if newRead.code != http.StatusOK || !strings.Contains(newRead.body, `value="23step-mcp"`) {
		t.Fatalf("/app/keys/new?scopes=runs:read unexpected body:\n%s", newRead.body)
	}

	// 4. Plain /app/account renders Account & API keys (without Billing controls) while honoring ?scopes= and ?name= when supplied.
	plainAcc := doCookie(t, appTS, http.MethodGet, "/app/account?scopes=runs%3Awrite&name=my-laptop", "app.23step.com", "text/html", stepCookie(testOwner))
	if plainAcc.code != http.StatusOK || strings.Contains(plainAcc.body, `action="/billing/checkout"`) || !strings.Contains(plainAcc.body, `<h2>API keys</h2>`) || !strings.Contains(plainAcc.body, `value="my-laptop"`) || !strings.Contains(plainAcc.body, `<option value="runs:write" selected>`) {
		t.Fatalf("plain /app/account prefill failed:\n%s", plainAcc.body)
	}

	// 5. UI token cookie visiting /app/keys/new gets 403 with a Continue with Google link that starts OAuth instead of looping.
	ctx := context.Background()
	ownerP, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	_, uiInfo, err := srv.accounts.CreateKey(ctx, ownerP, "ui-only", []string{tenant.ScopeUI})
	if err != nil {
		t.Fatal(err)
	}
	tokCookie := &http.Cookie{
		Name:  tokenSessionCookie,
		Value: signTokenSession(srv.sessionKey(), uiInfo.ID, time.Now().Add(time.Hour)),
	}
	deniedNew := doCookie(t, appTS, http.MethodGet, "/app/keys/new?scopes=runs%3Awrite", "app.23step.com", "text/html", tokCookie)
	if deniedNew.code != http.StatusForbidden || !strings.Contains(deniedNew.body, `/auth/start?next=%2Fapp%2Fkeys%2Fnew%3Fscopes%3Druns%253Awrite`) {
		t.Fatalf("token cookie /app/keys/new = %d body=%s", deniedNew.code, deniedNew.body)
	}
	oauthStart := doCookie(t, appTS, http.MethodGet, "/auth/start?next=%2Fapp%2Fkeys%2Fnew%3Fscopes%3Druns%253Awrite", "app.23step.com", "text/html", tokCookie)
	if oauthStart.code != http.StatusFound || !strings.HasPrefix(oauthStart.header.Get("Location"), "https://accounts.google.com/") {
		t.Fatalf("token cookie /auth/start = %d loc=%q, want Google OAuth redirect", oauthStart.code, oauthStart.header.Get("Location"))
	}

	// 6. HTML POST /app/keys renders reveal view with terminal save command for both write and read-only keys.
	for _, tc := range []struct {
		scopes     string
		wantTarget string
	}{
		{"runs:read runs:write", "~/.config/23step-otel-key"},
		{"runs:read", "~/.config/23step/token"},
	} {
		form := url.Values{"name": {"cli-key"}, "scopes": {tc.scopes}}.Encode()
		req, _ := http.NewRequest(http.MethodPost, appTS.URL+"/app/keys", strings.NewReader(form))
		req.Host = "app.23step.com"
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Accept", "text/html")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.AddCookie(stepCookie(testOwner))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		html := readBody(t, resp)
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("POST /app/keys (%s) = %d", tc.scopes, resp.StatusCode)
		}
		for _, want := range []string{`id="api-key-token"`, `id="copy-key-btn"`, `id="api-key-save-cmd"`, tc.wantTarget} {
			if !strings.Contains(html, want) {
				t.Fatalf("reveal HTML (%s) missing %q\n%s", tc.scopes, want, html)
			}
		}
	}

	// 7. Submitting POST /app/keys with progress_bar=1 persists showProgressBar=true, and POST /app/live/preferences toggles it.
	formOptIn := url.Values{
		"name":                 {"prog-key"},
		"scopes":               {"runs:write"},
		"progress_bar_present": {"1"},
		"progress_bar":         {"1"},
	}.Encode()
	optReq, _ := http.NewRequest(http.MethodPost, appTS.URL+"/app/keys", strings.NewReader(formOptIn))
	optReq.Host = "app.23step.com"
	optReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	optReq.Header.Set("Accept", "text/html")
	optReq.Header.Set("Sec-Fetch-Site", "same-origin")
	optReq.AddCookie(stepCookie(testOwner))
	optResp, err := http.DefaultClient.Do(optReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = readBody(t, optResp)
	if optResp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /app/keys with progress_bar=1 status = %d", optResp.StatusCode)
	}
	notifAfterOptIn, err := srv.accounts.MemberNotifications(ctx, ownerP.OrgID, ownerP.Email)
	if err != nil || !notifAfterOptIn.HasShowProgressBar || !notifAfterOptIn.ShowProgressBar {
		t.Fatalf("expected ShowProgressBar=true after key creation opt-in, got %+v (err=%v)", notifAfterOptIn, err)
	}

	plainWrite, _, err := srv.accounts.CreateKey(ctx, ownerP, "pref-toggle", []string{tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	offReq, _ := http.NewRequest(http.MethodPost, appTS.URL+"/app/live/preferences", strings.NewReader(`{"show_progress_bar":false}`))
	offReq.Host = "app.23step.com"
	offReq.Header.Set("Authorization", "Bearer "+plainWrite)
	offReq.Header.Set("Content-Type", "application/json")
	offResp, err := http.DefaultClient.Do(offReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = readBody(t, offResp)
	if offResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /app/live/preferences status = %d", offResp.StatusCode)
	}
	notifAfterOff, err := srv.accounts.MemberNotifications(ctx, ownerP.OrgID, ownerP.Email)
	if err != nil || !notifAfterOff.HasShowProgressBar || notifAfterOff.ShowProgressBar {
		t.Fatalf("expected ShowProgressBar=false after POST /app/live/preferences, got %+v (err=%v)", notifAfterOff, err)
	}
}

func TestCreateKeyBrowserFlow(t *testing.T) {
	t.Parallel()
	requireChrome(t)
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner, Team: testMember,
		GoogleClient: "test-client.apps.googleusercontent.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	chromeArgs := []string{"--force-device-scale-factor=1"}
	if ln, lerr := net.Listen("tcp", "127.0.0.1:9222"); lerr == nil {
		_ = ln.Close()
		chromeArgs = append(chromeArgs, "--remote-debugging-address=127.0.0.1", "--remote-debugging-port=9222")
	} else if ln2, lerr2 := net.Listen("tcp", "127.0.0.1:0"); lerr2 == nil {
		freePort := ln2.Addr().(*net.TCPAddr).Port
		_ = ln2.Close()
		chromeArgs = append(chromeArgs, "--remote-debugging-address=127.0.0.1", "--remote-debugging-port="+strconv.Itoa(freePort))
	}
	port, _, logBuf := launchChrome(t, chromeArgs...)
	ws := waitPage(t, port, logBuf)
	setChromeWindow(t, port, ws, 1280, 900)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})

	cdpCall(t, ws, "Page.navigate", map[string]any{
		"url": ts.URL + "/app/account?create=1&scopes=runs%3Aread+runs%3Awrite&name=claude-code",
	})
	time.Sleep(500 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.getElementById("create-key-submit")`)

	if gotName := evalJS(t, ws, `document.getElementById("create-key-name").value`); gotName != "claude-code" {
		t.Fatalf("key name = %q, want claude-code", gotName)
	}
	if gotScope := evalJS(t, ws, `document.getElementById("create-key-scopes").value`); gotScope != "runs:read runs:write" {
		t.Fatalf("scope = %q, want runs:read runs:write", gotScope)
	}
	if gotProg := evalJS(t, ws, `String(document.getElementById("create-key-progress").checked)`); gotProg != "false" {
		t.Fatalf("create-key-progress default checked = %q, want false", gotProg)
	}
	evalJS(t, ws, `(function(){ var s = document.getElementById("create-key-scopes"); s.value = "runs:read"; s.dispatchEvent(new Event("change")); return ""; })()`)
	if hint := evalJS(t, ws, `document.getElementById("create-key-hint").textContent`); !strings.Contains(hint, "MCP") {
		t.Fatalf("updated scope hint = %q", hint)
	}
	evalJS(t, ws, `(function(){ var s = document.getElementById("create-key-scopes"); s.value = "runs:read runs:write"; s.dispatchEvent(new Event("change")); return ""; })()`)
	time.Sleep(1100 * time.Millisecond)

	evalJS(t, ws, `document.getElementById("create-key-submit").click()`)
	time.Sleep(600 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.getElementById("api-key-token")`)

	tok := evalJS(t, ws, `document.getElementById("api-key-token").value`)
	if !strings.HasPrefix(tok, "st_") {
		t.Fatalf("minted token = %q, want st_ prefix", tok)
	}
	evalJS(t, ws, `document.querySelector(".key-save-details").open = true`)
	time.Sleep(1100 * time.Millisecond)

	webDist := filepath.Join("..", "..", "web", "dist")
	if st, err := os.Stat(filepath.Join(webDist, "getting-started", "index.html")); err == nil && !st.IsDir() {
		webTS := httptest.NewServer(http.FileServer(http.Dir(webDist)))
		defer webTS.Close()
		cdpCall(t, ws, "Page.navigate", map[string]any{"url": webTS.URL + "/getting-started/"})
		time.Sleep(1100 * time.Millisecond)
	}
}

func TestAccountPageShowsCreatedAndRevokedDatesAndKeyGuide(t *testing.T) {
	_, appTS, srv := newLoginServers(t)
	ctx := context.Background()
	ownerP, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	_, activeAPIInfo, err := srv.accounts.CreateKey(ctx, ownerP, "claude-code", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	_, pluginInfo, err := srv.accounts.CreateKey(ctx, ownerP, "ci-plugin-bot", []string{tenant.ScopePluginsRead, tenant.ScopePluginsComment, tenant.ScopePluginsTasks})
	if err != nil {
		t.Fatal(err)
	}
	_, revokedInfo, err := srv.accounts.CreateKey(ctx, ownerP, "old-laptop", []string{tenant.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.RevokeKey(ctx, ownerP, revokedInfo.ID); err != nil {
		t.Fatal(err)
	}
	listed, err := srv.accounts.ListKeys(ctx, ownerP)
	if err != nil {
		t.Fatal(err)
	}
	var revokedAt string
	for _, k := range listed {
		if k.ID == revokedInfo.ID {
			revokedAt = k.RevokedAt
		}
	}
	if revokedAt == "" {
		t.Fatal("expected RevokeKey to persist non-empty RevokedAt")
	}

	res := doCookie(t, appTS, http.MethodGet, "/app/account", "app.23step.com", "text/html", stepCookie(testOwner))
	if res.code != http.StatusOK {
		t.Fatalf("GET /app/account = %d", res.code)
	}
	for _, want := range []string{
		`<h2>API keys</h2>`,
		`Standard &amp; custom API keys`,
		`Dedicated Plugin MCP keys`,
		`POST /mcp/plugins`,
		`Create Plugin MCP key`,
		`Create API key`,
		`<span>Created</span>`,
		`<span>Revoked</span>`,
		`datetime="` + activeAPIInfo.CreatedAt + `"`,
		`datetime="` + pluginInfo.CreatedAt + `"`,
		`datetime="` + revokedInfo.CreatedAt + `"`,
		`datetime="` + revokedAt + `"`,
		`class="key-kind-pill is-plugin">Plugin MCP</span>`,
		`data-key-state="active"`,
		`data-key-state="revoked"`,
	} {
		if !strings.Contains(res.body, want) {
			t.Fatalf("/app/account missing %q\nbody:\n%s", want, res.body)
		}
	}
	// Active keys should sort ahead of revoked keys on /app/account.
	activeIdx := strings.Index(res.body, "claude-code")
	revokedIdx := strings.Index(res.body, "old-laptop")
	if activeIdx < 0 || revokedIdx < 0 || activeIdx > revokedIdx {
		t.Fatalf("expected active key before revoked key (active=%d revoked=%d)", activeIdx, revokedIdx)
	}
}

func TestAccountPageBrowserUXAndDates(t *testing.T) {
	t.Parallel()
	requireChrome(t)
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner, Team: testMember,
		GoogleClient: "test-client.apps.googleusercontent.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	ctx := context.Background()
	ownerP, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := srv.accounts.CreateKey(ctx, ownerP, "claude-code", []string{tenant.ScopeRead, tenant.ScopeWrite}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := srv.accounts.CreateKey(ctx, ownerP, "plugin-ci-bot", []string{tenant.ScopePluginsRead, tenant.ScopePluginsComment, tenant.ScopePluginsTasks}); err != nil {
		t.Fatal(err)
	}
	_, viewerKey, err := srv.accounts.CreateKey(ctx, ownerP, "viewer-agent", []string{tenant.ScopeUI})
	if err != nil {
		t.Fatal(err)
	}
	_, oldKey, err := srv.accounts.CreateKey(ctx, ownerP, "old-laptop", []string{tenant.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.RevokeKey(ctx, ownerP, oldKey.ID); err != nil {
		t.Fatal(err)
	}

	chromeArgs := []string{"--force-device-scale-factor=1"}
	if ln, lerr := net.Listen("tcp", "127.0.0.1:9222"); lerr == nil {
		_ = ln.Close()
		chromeArgs = append(chromeArgs, "--remote-debugging-address=127.0.0.1", "--remote-debugging-port=9222")
	} else if ln2, lerr2 := net.Listen("tcp", "127.0.0.1:0"); lerr2 == nil {
		freePort := ln2.Addr().(*net.TCPAddr).Port
		_ = ln2.Close()
		chromeArgs = append(chromeArgs, "--remote-debugging-address=127.0.0.1", "--remote-debugging-port="+strconv.Itoa(freePort))
	}
	port, _, logBuf := launchChrome(t, chromeArgs...)
	ws := waitPage(t, port, logBuf)
	setChromeWindow(t, port, ws, 1280, 960)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})

	shotDir := os.Getenv("STEP23_ACCOUNT_SHOT_DIR")
	captureFull := func(filename string) {
		if shotDir == "" {
			return
		}
		if err := os.MkdirAll(shotDir, 0o755); err != nil {
			t.Fatal(err)
		}
		raw := cdpResult(t, ws, "Page.captureScreenshot", map[string]any{
			"format":                "png",
			"captureBeyondViewport": true,
		})
		var res struct {
			Data string `json:"data"`
		}
		if err := json.Unmarshal(raw, &res); err != nil {
			t.Fatal(err)
		}
		imgBytes, err := base64.StdEncoding.DecodeString(res.Data)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(shotDir, filename), imgBytes, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/account"})
	time.Sleep(500 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.querySelector(".account-key-guide") && document.querySelectorAll(".account-page time.localtime[data-localtime-ready='1']").length >= 4`)

	if overflow := evalJS(t, ws, `String(document.documentElement.scrollWidth > window.innerWidth)`); overflow != "false" {
		t.Fatalf("desktop /app/account has horizontal overflow (scrollWidth=%s innerWidth=%s)",
			evalJS(t, ws, `String(document.documentElement.scrollWidth)`),
			evalJS(t, ws, `String(window.innerWidth)`))
	}

	// Scope selector updates the inline hint dynamically.
	evalJS(t, ws, `(function(){ var s = document.getElementById("account-key-scopes"); s.value = "plugins:read plugins:comment plugins:tasks"; s.dispatchEvent(new Event("change")); return ""; })()`)
	if gotHint := evalJS(t, ws, `document.getElementById("account-scope-hint").textContent`); !strings.Contains(gotHint, "Plugin MCP") {
		t.Fatalf("scope hint did not update on change: %q", gotHint)
	}

	// Filter tabs toggle Active and Revoked key rows cleanly.
	evalJS(t, ws, `document.querySelector('[data-key-filter="revoked"]').click(); ""`)
	if visible := evalJS(t, ws, `String(Array.from(document.querySelectorAll("li.account-key-row")).filter(function(el){ return !el.hidden; }).length)`); visible != "1" {
		t.Fatalf("revoked filter visible count = %s, want 1", visible)
	}
	evalJS(t, ws, `document.querySelector('[data-key-filter="active"]').click(); ""`)
	if visible := evalJS(t, ws, `String(Array.from(document.querySelectorAll("li.account-key-row")).filter(function(el){ return !el.hidden; }).length)`); visible != "4" {
		t.Fatalf("active filter visible count = %s, want 4", visible)
	}
	evalJS(t, ws, `document.querySelector('[data-key-filter="all"]').click(); ""`)
	time.Sleep(1100 * time.Millisecond)
	captureFull("account-desktop.png")

	// Revoking an active key via the page records and renders its revoked timestamp.
	evalJS(t, ws, `document.querySelector('form[action="/app/keys/`+viewerKey.ID+`/revoke"] button').click(); ""`)
	time.Sleep(600 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.querySelectorAll('li.account-key-row[data-key-state="revoked"] time.is-revoked-time[data-localtime-ready="1"]').length === 2`)

	// Verify mobile layout has zero horizontal overflow.
	setChromeWindow(t, port, ws, 390, 844)
	cdpCall(t, ws, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 390, "height": 844, "deviceScaleFactor": 1, "mobile": true,
		"screenWidth": 390, "screenHeight": 844,
	})
	time.Sleep(400 * time.Millisecond)
	if overflow := evalJS(t, ws, `String(document.documentElement.scrollWidth > window.innerWidth)`); overflow != "false" {
		t.Fatalf("mobile /app/account has horizontal overflow (scrollWidth=%s innerWidth=%s)",
			evalJS(t, ws, `String(document.documentElement.scrollWidth)`),
			evalJS(t, ws, `String(window.innerWidth)`))
	}
	time.Sleep(1100 * time.Millisecond)
	captureFull("account-mobile.png")
}
