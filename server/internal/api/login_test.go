package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
)

func TestBrowserLoginSkipsTheButtonAndKeepsAPIClientsOnJSON(t *testing.T) {
	apiTS, appTS, app := newLoginServers(t)
	_, apiShare := seedStep(t, apiTS)
	_, shareID := seedStep(t, appTS)

	htmlRoot := doAccept(t, apiTS, http.MethodGet, "/", "api.23step.com", "text/html", "")
	if htmlRoot.code != http.StatusFound || htmlRoot.header.Get("Location") != "https://app.23step.com/auth/start?next=%2Fapp%2Fdashboard" {
		t.Fatalf("api HTML / = %d %q", htmlRoot.code, htmlRoot.header.Get("Location"))
	}
	if htmlRoot.header.Get("Set-Cookie") != "" {
		t.Fatalf("api host set a cookie: %s", htmlRoot.header.Get("Set-Cookie"))
	}
	htmlHead := doAccept(t, apiTS, http.MethodHead, "/", "api.23step.com", "text/html,application/xhtml+xml", "")
	if htmlHead.code != http.StatusFound || htmlHead.header.Get("Location") != "https://app.23step.com/auth/start?next=%2Fapp%2Fdashboard" {
		t.Fatalf("api HTML HEAD / = %d %q", htmlHead.code, htmlHead.header.Get("Location"))
	}

	for _, accept := range []string{"", "application/json", "application/json, text/html", "application/json, text/event-stream"} {
		got := doAccept(t, apiTS, http.MethodGet, "/", "api.23step.com", accept, "")
		if got.code != http.StatusUnauthorized || !strings.Contains(got.body, `"error":"unauthorized"`) || got.header.Get("Location") != "" {
			t.Fatalf("api accept %q = %d location %q body %s", accept, got.code, got.header.Get("Location"), got.body)
		}
	}
	browserish := doAccept(t, apiTS, http.MethodGet, "/", "api.23step.com", "text/html,application/json;q=0.9", "")
	if browserish.code != http.StatusFound {
		t.Fatalf("html-first accept = %d", browserish.code)
	}
	bearer := doAccept(t, apiTS, http.MethodGet, "/", "api.23step.com", "text/html", "Bearer st_test")
	if bearer.code != http.StatusUnauthorized || bearer.header.Get("Location") != "" {
		t.Fatalf("bearer HTML / = %d %q", bearer.code, bearer.header.Get("Location"))
	}
	empty := doAccept(t, apiTS, http.MethodGet, "/", "api.23step.com", "text/html", "Bearer")
	if empty.code != http.StatusUnauthorized || empty.header.Get("Location") != "" {
		t.Fatalf("empty bearer = %d %q", empty.code, empty.header.Get("Location"))
	}
	runs := doAccept(t, apiTS, http.MethodGet, "/runs", "api.23step.com", "text/html", "")
	if runs.code != http.StatusUnauthorized || runs.header.Get("Location") != "" || !strings.Contains(runs.body, `"error"`) {
		t.Fatalf("HTML /runs = %d %q %s", runs.code, runs.header.Get("Location"), runs.body)
	}
	mcp := doAccept(t, apiTS, http.MethodPost, "/mcp", "api.23step.com", "application/json, text/event-stream", "")
	if mcp.code != http.StatusUnauthorized || mcp.header.Get("Location") != "" || !strings.Contains(mcp.header.Get("Content-Type"), "application/json") {
		t.Fatalf("mcp = %d %s %s", mcp.code, mcp.header.Get("Content-Type"), mcp.body)
	}

	appJSON := doAccept(t, appTS, http.MethodGet, "/", "app.23step.com", "application/json", "")
	if appJSON.code != http.StatusUnauthorized || appJSON.header.Get("Location") != "" {
		t.Fatalf("app JSON / = %d %q", appJSON.code, appJSON.header.Get("Location"))
	}
	appHTML := doAccept(t, appTS, http.MethodGet, "/", "app.23step.com", "text/html", "")
	if appHTML.code != http.StatusOK || !strings.Contains(appHTML.body, `if (err) { showError(); return; }`) || strings.Contains(appHTML.body, "renderButton") {
		t.Fatalf("app HTML / = %d", appHTML.code)
	}
	errAt := strings.Index(appHTML.body, `if (err) { showError(); return; }`)
	replaceAt := strings.Index(appHTML.body, `location.replace("/auth/start`)
	if errAt < 0 || replaceAt < 0 || errAt > replaceAt {
		t.Fatal("oauth error path does not return before another redirect")
	}
	appHead := doAccept(t, appTS, http.MethodHead, "/", "app.23step.com", "text/html", "")
	if appHead.code != http.StatusFound || appHead.header.Get("Location") != "/auth/start?next=%2Fapp%2Fdashboard" {
		t.Fatalf("app HTML HEAD / = %d %q", appHead.code, appHead.header.Get("Location"))
	}

	denied := doAccept(t, appTS, http.MethodGet, "/?error=access_denied", "app.23step.com", "text/html", "")
	if denied.code != http.StatusUnauthorized || strings.Contains(denied.body, "location.replace") || !strings.Contains(denied.body, "Try again") || !strings.Contains(denied.body, `href="/auth/start?next=%2Fapp%2Fdashboard"`) || denied.header.Get("Location") != "" {
		t.Fatalf("denied oauth = %d location %q", denied.code, denied.header.Get("Location"))
	}
	if strings.Contains(denied.body, "accounts.google.com") || strings.Contains(denied.body, `http-equiv="refresh"`) {
		t.Fatal("denied page starts another oauth redirect")
	}

	accountJSON := doAccept(t, appTS, http.MethodGet, "/app", "app.23step.com", "application/json", "")
	if accountJSON.code != http.StatusUnauthorized || accountJSON.header.Get("Location") != "" || !strings.Contains(accountJSON.body, `"error"`) {
		t.Fatalf("JSON /app = %d %q %s", accountJSON.code, accountJSON.header.Get("Location"), accountJSON.body)
	}
	account := doAccept(t, appTS, http.MethodGet, "/app", "app.23step.com", "text/html", "")
	if account.code != http.StatusFound || account.header.Get("Location") != "/auth/start?next=%2Fapp%2Fdashboard" {
		t.Fatalf("HTML /app = %d %q", account.code, account.header.Get("Location"))
	}
	steps := doAccept(t, appTS, http.MethodGet, "/app/steps?view=team&q=hello", "app.23step.com", "text/html", "")
	if steps.code != http.StatusFound {
		t.Fatalf("HTML steps = %d", steps.code)
	}
	stepsNextURL, err := url.Parse(steps.header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := url.QueryUnescape(stepsNextURL.Query().Get("next")); got != "/app/steps?view=team&q=hello" {
		t.Fatalf("steps next = %q", got)
	}
	apiApp := doAccept(t, apiTS, http.MethodGet, "/app", "api.23step.com", "text/html", "")
	if apiApp.code != http.StatusFound || apiApp.header.Get("Location") != "https://app.23step.com/auth/start?next=%2Fapp%2Fdashboard" || apiApp.header.Get("Set-Cookie") != "" {
		t.Fatalf("api HTML /app = %d %q", apiApp.code, apiApp.header.Get("Location"))
	}
	apiSteps := doAccept(t, apiTS, http.MethodGet, "/app/steps", "api.23step.com", "text/html", "")
	if apiSteps.code != http.StatusFound || apiSteps.header.Get("Location") != "https://app.23step.com/auth/start?next=%2Fapp%2Fsteps" {
		t.Fatalf("api HTML /app/steps = %d %q", apiSteps.code, apiSteps.header.Get("Location"))
	}
	apiStep := doAccept(t, apiTS, http.MethodGet, "/s/"+apiShare, "api.23step.com", "text/html", "")
	if apiStep.code != http.StatusFound || apiStep.header.Get("Location") != "https://app.23step.com/auth/start?next="+url.QueryEscape("/s/"+apiShare) {
		t.Fatalf("api step = %d %q", apiStep.code, apiStep.header.Get("Location"))
	}
	appStep := doAccept(t, appTS, http.MethodGet, "/s/"+shareID, "app.23step.com", "text/html", "")
	if appStep.code != http.StatusFound || appStep.header.Get("Location") != "/auth/start?next="+url.QueryEscape("/s/"+shareID) {
		t.Fatalf("app step = %d %q", appStep.code, appStep.header.Get("Location"))
	}
	stepJSON := doAccept(t, appTS, http.MethodGet, "/s/"+shareID, "app.23step.com", "application/json", "")
	if stepJSON.code != http.StatusUnauthorized || stepJSON.header.Get("Location") != "" || !strings.Contains(stepJSON.header.Get("Content-Type"), "json") {
		t.Fatalf("step JSON = %d %q %s", stepJSON.code, stepJSON.header.Get("Location"), stepJSON.body)
	}
	stepFile := doAccept(t, appTS, http.MethodGet, "/s/"+shareID+".json", "app.23step.com", "text/html", "")
	if stepFile.code != http.StatusUnauthorized || stepFile.header.Get("Location") != "" {
		t.Fatalf("step .json with HTML accept = %d %q", stepFile.code, stepFile.header.Get("Location"))
	}

	start := doAccept(t, appTS, http.MethodGet, "/auth/start?next="+url.QueryEscape("/s/"+shareID), "app.23step.com", "text/html", "")
	google, err := url.Parse(start.header.Get("Location"))
	if err != nil || start.code != http.StatusFound {
		t.Fatalf("start = %d %q", start.code, start.header.Get("Location"))
	}
	if google.Scheme != "https" || google.Host != "accounts.google.com" || google.Path != "/o/oauth2/v2/auth" {
		t.Fatalf("google url %s", google)
	}
	gq := google.Query()
	if gq.Get("client_id") != "test-client.apps.googleusercontent.com" || gq.Get("redirect_uri") != "https://app.23step.com" || gq.Get("response_type") != "id_token" || gq.Get("response_mode") != "fragment" || gq.Get("prompt") != "select_account" || gq.Get("client_secret") != "" {
		t.Fatalf("google query %#v", gq)
	}
	if !strings.Contains(gq.Get("scope"), "openid") || !strings.Contains(gq.Get("scope"), "email") {
		t.Fatalf("scope %q", gq.Get("scope"))
	}
	var oauth *http.Cookie
	for _, c := range start.cookies {
		if c.Name == oauthCookie {
			oauth = c
		}
	}
	if oauth == nil || !oauth.HttpOnly || oauth.SameSite != http.SameSiteLaxMode || !oauth.Secure {
		t.Fatalf("oauth cookie %#v", oauth)
	}
	pending, ok := openOAuth(app.sessionKey(), oauth.Value, time.Now())
	if !ok || pending.State != gq.Get("state") || pending.Nonce != gq.Get("nonce") || pending.Next != "/s/"+shareID {
		t.Fatalf("pending %+v ok %v", pending, ok)
	}

	apiStart := doAccept(t, apiTS, http.MethodGet, "/auth/start?next=%2Fs%2F"+shareID, "api.23step.com", "text/html", "")
	if apiStart.code != http.StatusFound || apiStart.header.Get("Location") != "https://app.23step.com/auth/start?next=%2Fs%2F"+shareID || apiStart.header.Get("Set-Cookie") != "" {
		t.Fatalf("api start = %d %q cookie %q", apiStart.code, apiStart.header.Get("Location"), apiStart.header.Get("Set-Cookie"))
	}
	jsonStart := doAccept(t, appTS, http.MethodGet, "/auth/start", "app.23step.com", "application/json", "")
	if jsonStart.code != http.StatusUnauthorized || jsonStart.header.Get("Location") != "" {
		t.Fatalf("json start = %d %q", jsonStart.code, jsonStart.header.Get("Location"))
	}

	badState := postGoogle(t, appTS, `{"id_token":"good-token","state":"not-the-state"}`, oauth)
	if badState.code != http.StatusUnauthorized || strings.Contains(badState.body, `"next"`) || strings.Contains(badState.header.Get("Set-Cookie"), sessionCookie) {
		t.Fatalf("bad state = %d %s", badState.code, badState.body)
	}
	done := postGoogle(t, appTS, `{"id_token":"good-token","state":"`+pending.State+`","next":"https://evil.example/phish"}`, oauth)
	if done.code != http.StatusOK || !strings.Contains(done.body, `"next":"/s/`+shareID+`"`) || strings.Contains(done.body, "evil.example") {
		t.Fatalf("login = %d %s", done.code, done.body)
	}
	loginCookies := strings.Join(done.header.Values("Set-Cookie"), "\n")
	if !strings.Contains(loginCookies, sessionCookie+"=") || !strings.Contains(loginCookies, oauthCookie+"=") {
		t.Fatalf("login cookies %s", loginCookies)
	}
	signedHome := doCookie(t, appTS, http.MethodGet, "/", "app.23step.com", "text/html", stepCookie(testOwner))
	if signedHome.code != http.StatusFound || signedHome.header.Get("Location") != "/app/dashboard" {
		t.Fatalf("signed-in / = %d %q", signedHome.code, signedHome.header.Get("Location"))
	}
	list := doCookie(t, appTS, http.MethodGet, "/app/steps", "app.23step.com", "text/html", stepCookie(testOwner))
	if list.code != http.StatusOK || !strings.Contains(list.body, "/s/"+shareID+"/thumb/1") || !strings.Contains(list.body, `class="sheet-card preview-card`) || !strings.Contains(list.body, `href="/s/`) {
		t.Fatalf("landing list = %d", list.code)
	}
	if strings.Contains(list.body, "hover: hover") || strings.Contains(list.body, ".thumb:hover") || strings.Contains(list.body, ":focus-within") || strings.Contains(list.body, "pv-check") || strings.Contains(list.body, "showModal") {
		t.Fatal("thumbnail still enlarges on hover or opens a single image")
	}

	outsider := doCookie(t, appTS, http.MethodGet, "/s/"+shareID, "app.23step.com", "text/html", stepCookie("outsider@nope.test"))
	if outsider.code != http.StatusForbidden || outsider.header.Get("Location") != "" || !strings.Contains(outsider.body, "not shared") {
		t.Fatalf("outsider = %d %q", outsider.code, outsider.header.Get("Location"))
	}

	pub := sessionReq(t, http.MethodPatch, appTS.URL+"/s/"+shareID, `{"visibility":"`+contract.VisPublic+`"}`, testOwner)
	pub.Body.Close()
	if pub.StatusCode != http.StatusOK {
		t.Fatalf("publish %d", pub.StatusCode)
	}
	publicPage := doAccept(t, appTS, http.MethodGet, "/s/"+shareID, "app.23step.com", "text/html", "")
	if publicPage.code != http.StatusOK || publicPage.header.Get("Location") != "" {
		t.Fatalf("public step = %d %q", publicPage.code, publicPage.header.Get("Location"))
	}
}

func TestBrowserLoginPagesMatchCleanReturnPath(t *testing.T) {
	_, appTS, _ := newLoginServers(t)
	_, shareID := seedStep(t, appTS)
	// Every page that calls beginBrowserLogin, and the next value it passes.
	cases := []struct{ path, next string }{
		{"/app", "/app/dashboard"},
		{"/app/account", "/app/account"},
		{"/app/account?create=1&scopes=runs%3Awrite&name=claude-code", "/app/account?create=1&scopes=runs%3Awrite&name=claude-code"},
		{"/app/billing", "/app/billing"},
		{"/app/billing?billing=ok", "/app/billing?billing=ok"},
		{"/app/keys/new", "/app/keys/new"},
		{"/app/keys/new?scopes=runs%3Aread+runs%3Awrite&name=23step-overlay", "/app/keys/new?scopes=runs%3Aread+runs%3Awrite&name=23step-overlay"},
		{"/app/sessions", "/app/sessions"},
		{"/app/runs", "/app/runs"},
		{"/app/runs?view=team&q=hello", "/app/runs?view=team&q=hello"},
		{"/app/steps", "/app/steps"},
		{"/app/steps?view=team&q=hello", "/app/steps?view=team&q=hello"},
		{"/app/dashboard", "/app/dashboard"},
		{"/app/dashboard?scope=team&range=7d", "/app/dashboard?scope=team&range=7d"},
		{"/app/brain", "/app/brain"},
		{"/app/brain?q=oauth&mode=hybrid", "/app/brain?q=oauth&mode=hybrid"},
		{"/app/organization", "/app/organization"},
		{"/app/settings", "/app/settings"},
		{"/s/" + shareID, "/s/" + shareID},
	}
	for _, c := range cases {
		u, err := url.Parse(c.next)
		if err != nil || !cleanReturnPath(u) {
			t.Fatalf("cleanReturnPath rejects %q, which beginBrowserLogin sends", c.next)
		}
		res := doAccept(t, appTS, http.MethodGet, c.path, "app.23step.com", "text/html", "")
		want := "/auth/start?next=" + url.QueryEscape(c.next)
		if res.code != http.StatusFound || res.header.Get("Location") != want || strings.Contains(res.body, "not allowed") {
			t.Fatalf("%s = %d %q", c.path, res.code, res.header.Get("Location"))
		}
	}
}

func TestReturnURLValidation(t *testing.T) {
	_, appTS, app := newLoginServers(t)
	valid := []string{
		"",
		"/app/sessions",
		"/app/runs",
		"/app/runs?view=team&q=hello",
		"/app/steps",
		"/app/steps?view=team&q=hello",
		"/app",
		"/app/account",
		"/app/organization",
		"/app/billing",
		"/app/brain",
		"/app/brain?q=oauth",
		"/app/settings",
		"/s/" + strings.Repeat("ab", 16),
		"/s/" + strings.Repeat("ab", 16) + "?path=main,side",
		"/oauth/authorize?response_type=code&client_id=23step-cli&redirect_uri=http://127.0.0.1:43210/callback&resource=https://dev.23step.com/mcp",
	}
	for _, next := range valid {
		want := next
		if want == "" {
			want = "/app/dashboard"
		}
		got, ok := safeNext(next)
		if !ok || got != want {
			t.Fatalf("safeNext %q = %q %v", next, got, ok)
		}
	}
	rejected := []string{
		"https://evil.example/app/steps",
		"http://app.23step.com/app/steps",
		"/https://evil.example/app/steps",
		"/app/steps://evil.example",
		"//evil.example",
		"//evil.example/app/steps",
		"/\\evil.example",
		`/\evil`,
		"/s/../app/steps",
		"/app/steps/../../etc/passwd",
		"/s/%2e%2e/app",
		"/%2f%2fevil.example",
		"/auth/start",
		"/app/keys",
		"javascript:alert(1)",
		"/app/steps\r\nLocation: https://evil.example",
		"/s/",
		"/s/../../app",
	}
	for _, next := range rejected {
		if got, ok := safeNext(next); ok {
			t.Fatalf("accepted %q as %q", next, got)
		}
		res := doAccept(t, appTS, http.MethodGet, "/auth/start?next="+url.QueryEscape(next), "app.23step.com", "text/html", "")
		if res.code != http.StatusBadRequest || res.header.Get("Location") != "" || strings.Contains(res.body, "evil.example") || strings.Contains(res.header.Get("Location"), "evil") {
			t.Fatalf("start %q = %d location %q", next, res.code, res.header.Get("Location"))
		}
		if !strings.Contains(res.body, "Try again") || !strings.Contains(res.body, `href="/auth/start?next=%2Fapp%2Fdashboard"`) || strings.Contains(res.body, "location.replace") {
			t.Fatal("invalid next did not stay on the error page")
		}
	}

	raw := signOAuth(app.sessionKey(), "state-value", "nonce-value", "https://evil.example", time.Now().Add(time.Minute))
	if _, ok := openOAuth(app.sessionKey(), raw, time.Now()); ok {
		t.Fatal("signed an open redirect")
	}
	expired := signOAuth(app.sessionKey(), "state-value", "nonce-value", "/app/steps", time.Now().Add(-time.Minute))
	if _, ok := openOAuth(app.sessionKey(), expired, time.Now()); ok {
		t.Fatal("accepted an expired oauth cookie")
	}
	if nonceMatches("", "x") || nonceMatches("abc", "abd") || !nonceMatches("same", "same") {
		t.Fatal("nonce compare")
	}

	home := doAccept(t, appTS, http.MethodGet, "/?next="+url.QueryEscape("https://evil.example"), "app.23step.com", "text/html", "")
	if home.code != http.StatusBadRequest || strings.Contains(home.body, "evil.example") || home.header.Get("Location") != "" {
		t.Fatalf("home next = %d %q", home.code, home.header.Get("Location"))
	}
}

func TestMarketplaceAndLastLookReturnPathsAllowed(t *testing.T) {
	allowed := []string{
		"/app/marketplace",
		"/app/marketplace/catalog",
		"/app/marketplace/lastlook",
		"/app/marketplace/lastlook/gemini-agent-48103c93-7473-4e09-80c2-ca00821a7b94",
		"/app/marketplace/lastlook/settings?tab=general",
		"/app/plugins",
		"/app/plugins/lastlook",
		"/c/5705e93c881356e9780ef56e1c5a48a8",
	}
	for _, p := range allowed {
		got, ok := safeNext(p)
		if !ok || got != p {
			t.Fatalf("safeNext(%q) = (%q, %v), want allowed", p, got, ok)
		}
	}

	rejected := []string{
		"/c/",
		"/app/marketplace/",
		"/app/plugins/",
		"/app/marketplace/../admin",
		"/app/marketplace/%2e%2e/admin",
		"/c/abc\\def",
		"//evil.example/c/123",
		"https://evil.example/app/marketplace/lastlook/123",
	}
	for _, p := range rejected {
		if got, ok := safeNext(p); ok {
			t.Fatalf("safeNext(%q) unexpectedly allowed as %q", p, got)
		}
	}

	_, appTS, _ := newLoginServers(t)
	for _, target := range []string{
		"/app/marketplace/lastlook/gemini-agent-48103c93-7473-4e09-80c2-ca00821a7b94",
		"/c/5705e93c881356e9780ef56e1c5a48a8",
		"/app/marketplace",
		"/app/plugins",
	} {
		res := doAccept(t, appTS, http.MethodGet, target, "app.23step.com", "text/html", "")
		if res.code != http.StatusFound {
			t.Fatalf("signed-out GET %s = %d (body=%s), want 302 login redirect", target, res.code, res.body)
		}
		loc, err := url.Parse(res.header.Get("Location"))
		if err != nil {
			t.Fatalf("invalid redirect Location for %s: %v", target, err)
		}
		if loc.Path != "/auth/start" {
			t.Fatalf("signed-out GET %s redirected to %q, want /auth/start", target, res.header.Get("Location"))
		}
		if gotNext := loc.Query().Get("next"); gotNext != target {
			t.Fatalf("signed-out GET %s next = %q, want %q", target, gotNext, target)
		}
	}
}

func TestSignInErrorPageDoesNotLoopWhenOAuthIsOff(t *testing.T) {
	bare := newStoppedServer(t, Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner, AppURL: "https://app.23step.com", ServeApp: "1",
	})
	got := doAccept(t, bare, http.MethodGet, "/", "app.23step.com", "text/html", "")
	if got.code != http.StatusServiceUnavailable || got.header.Get("Location") != "" || strings.Contains(got.body, "accounts.google.com") || strings.Contains(got.body, "location.replace") {
		t.Fatalf("unconfigured = %d %q", got.code, got.header.Get("Location"))
	}
	if !strings.Contains(got.body, "Try again") || !strings.Contains(got.body, `href="/auth/start?next=%2Fapp%2Fdashboard"`) {
		t.Fatal("unconfigured page has no retry")
	}
}

func newLoginServers(t *testing.T) (apiTS, appTS *httptest.Server, app *Server) {
	t.Helper()
	api, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner, AppURL: "https://app.23step.com", ServeApp: "0", ServeMCP: "1",
		GoogleClient: "test-client.apps.googleusercontent.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	app, err = New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner, Team: testMember, AppURL: "https://app.23step.com", ServeApp: "1",
		GoogleClient: "test-client.apps.googleusercontent.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	app.googleVerify = func(_ context.Context, raw string) (string, error) {
		if raw != "good-token" {
			return "", errors.New("nope")
		}
		return testOwner, nil
	}
	apiTS = httptest.NewServer(api.Handler())
	appTS = httptest.NewServer(app.Handler())
	t.Cleanup(apiTS.Close)
	t.Cleanup(appTS.Close)
	t.Cleanup(func() { _ = api.Close(); _ = app.Close() })
	apiTS.Client().CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	appTS.Client().CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return apiTS, appTS, app
}

func doAccept(t *testing.T, ts *httptest.Server, method, path, host, accept, authorization string) hostResponse {
	t.Helper()
	return doCookie(t, ts, method, path, host, accept, nil, authorization)
}

func doCookie(t *testing.T, ts *httptest.Server, method, path, host, accept string, cookie *http.Cookie, authorization ...string) hostResponse {
	t.Helper()
	req, err := http.NewRequest(method, ts.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = host
	req.Header.Set("X-Forwarded-Proto", "https")
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	if len(authorization) > 0 && authorization[0] != "" {
		req.Header.Set("Authorization", authorization[0])
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	res, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return hostResponse{code: res.StatusCode, header: res.Header.Clone(), body: string(body), cookies: res.Cookies()}
}

func postGoogle(t *testing.T, ts *httptest.Server, body string, oauth *http.Cookie) hostResponse {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, ts.URL+"/auth/google", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "app.23step.com"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Forwarded-Proto", "https")
	if oauth != nil {
		req.AddCookie(oauth)
	}
	res, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	return hostResponse{code: res.StatusCode, header: res.Header.Clone(), body: string(raw), cookies: res.Cookies()}
}
