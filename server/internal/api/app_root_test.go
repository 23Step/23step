package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAppRootRedirectsAndSignInIsPublic(t *testing.T) {
	apiSrv := newStoppedServer(t, Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner, AppURL: "https://app.23step.com", ServeApp: "0",
	})
	appSrv := newStoppedServer(t, Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner, AppURL: "https://app.23step.com", ServeApp: "1",
		GoogleClient: "test-client.apps.googleusercontent.com",
	})

	apiRoot := doHost(t, apiSrv, http.MethodGet, "/", "api.23step.com", "")
	if apiRoot.code != http.StatusUnauthorized || !strings.Contains(apiRoot.body, `"error":"unauthorized"`) {
		t.Fatalf("api GET / = %d %s", apiRoot.code, apiRoot.body)
	}
	apiHead := doHost(t, apiSrv, http.MethodHead, "/", "api.23step.com", "")
	if apiHead.code != http.StatusUnauthorized {
		t.Fatalf("api HEAD / = %d", apiHead.code)
	}

	for _, method := range []string{http.MethodGet, http.MethodHead} {
		got := doHost(t, appSrv, method, "/", "app.23step.com", "")
		if got.code != http.StatusFound || got.header.Get("Location") != "/app" {
			t.Fatalf("app %s / = %d location %q", method, got.code, got.header.Get("Location"))
		}
	}
	byHost := doHost(t, apiSrv, http.MethodGet, "/", "app.23step.com", "")
	if byHost.code != http.StatusFound || byHost.header.Get("Location") != "/app" {
		t.Fatalf("app host without the flag = %d location %q", byHost.code, byHost.header.Get("Location"))
	}

	postRoot := doHost(t, appSrv, http.MethodPost, "/", "app.23step.com", "")
	if postRoot.code != http.StatusUnauthorized || !strings.Contains(postRoot.body, `"error":"unauthorized"`) {
		t.Fatalf("app POST / = %d %s", postRoot.code, postRoot.body)
	}
	runs := doHost(t, appSrv, http.MethodGet, "/runs", "app.23step.com", "")
	if runs.code != http.StatusUnauthorized || !strings.Contains(runs.body, `"error":"unauthorized"`) {
		t.Fatalf("app GET /runs = %d %s", runs.code, runs.body)
	}
	me := doHost(t, appSrv, http.MethodGet, "/auth/me", "app.23step.com", "")
	if me.code != http.StatusUnauthorized || !strings.Contains(me.body, `"error":"unauthorized"`) {
		t.Fatalf("app GET /auth/me = %d %s", me.code, me.body)
	}
	empty := doHost(t, appSrv, http.MethodGet, "/", "app.23step.com", "Bearer")
	if empty.code != http.StatusUnauthorized || !strings.Contains(empty.body, `"error":"unauthorized"`) {
		t.Fatalf("empty bearer GET / = %d %s", empty.code, empty.body)
	}

	signIn := doHost(t, appSrv, http.MethodGet, "/app", "app.23step.com", "")
	if signIn.code != http.StatusOK || !strings.Contains(signIn.header.Get("Content-Type"), "text/html") || !strings.Contains(signIn.body, "Sign in to open 23step") || strings.Contains(signIn.body, `"error"`) {
		t.Fatalf("sign-in page = %d %s %s", signIn.code, signIn.header.Get("Content-Type"), signIn.body)
	}
	steps := doHost(t, appSrv, http.MethodGet, "/app/steps", "app.23step.com", "")
	if steps.code != http.StatusUnauthorized || !strings.Contains(steps.body, "Sign in to see runs") {
		t.Fatalf("steps gate = %d %s", steps.code, steps.body)
	}

	signed := doCookie(t, appSrv, http.MethodGet, "/app", "app.23step.com", "text/html", stepCookie(testOwner))
	if signed.code != http.StatusFound || signed.header.Get("Location") != "/app/dashboard" || strings.Contains(signed.body, "Sign in to open 23step") {
		t.Fatalf("signed-in /app = %d %q", signed.code, signed.header.Get("Location"))
	}
	head := doCookie(t, appSrv, http.MethodHead, "/app?view=team&q=hello&billing=ok", "app.23step.com", "text/html", stepCookie(testOwner))
	if head.code != http.StatusFound || head.header.Get("Location") != "/app/runs?q=hello&view=team" {
		t.Fatalf("signed-in /app query = %d %q", head.code, head.header.Get("Location"))
	}
	dashQuery := doCookie(t, appSrv, http.MethodHead, "/app?scope=team&range=7d&billing=ok", "app.23step.com", "text/html", stepCookie(testOwner))
	if dashQuery.code != http.StatusFound || dashQuery.header.Get("Location") != "/app/dashboard?range=7d&scope=team" {
		t.Fatalf("signed-in /app dashboard query = %d %q", dashQuery.code, dashQuery.header.Get("Location"))
	}
	asJSON := doCookie(t, appSrv, http.MethodGet, "/app", "app.23step.com", "application/json", stepCookie(testOwner))
	if asJSON.code != http.StatusOK || asJSON.header.Get("Location") != "" || !strings.Contains(asJSON.body, "API keys") {
		t.Fatalf("signed-in JSON /app = %d %q", asJSON.code, asJSON.header.Get("Location"))
	}
	bearer := doHost(t, appSrv, http.MethodGet, "/app", "app.23step.com", "Bearer "+testToken)
	if bearer.code != http.StatusOK || bearer.header.Get("Location") != "" || !strings.Contains(bearer.body, "API keys") {
		t.Fatalf("bearer /app = %d %q", bearer.code, bearer.header.Get("Location"))
	}
	accountOut := doAccept(t, appSrv, http.MethodGet, "/app/account", "app.23step.com", "text/html", "")
	if accountOut.code != http.StatusFound || accountOut.header.Get("Location") != "/auth/start?next=%2Fapp%2Faccount" {
		t.Fatalf("signed-out /app/account = %d %q", accountOut.code, accountOut.header.Get("Location"))
	}
	account := doCookie(t, appSrv, http.MethodGet, "/app/account", "app.23step.com", "text/html", stepCookie(testOwner))
	if account.code != http.StatusOK || !strings.Contains(account.body, "API keys") || strings.Contains(account.body, `action="/billing/checkout"`) || !strings.Contains(account.body, `href="/app/dashboard"`) || strings.Contains(account.body, `href="/app"`) {
		t.Fatalf("signed-in /app/account = %d", account.code)
	}
	billingOut := doAccept(t, appSrv, http.MethodGet, "/app/billing", "app.23step.com", "text/html", "")
	if billingOut.code != http.StatusFound || billingOut.header.Get("Location") != "/auth/start?next=%2Fapp%2Fbilling" {
		t.Fatalf("signed-out /app/billing = %d %q", billingOut.code, billingOut.header.Get("Location"))
	}
	billingPage := doCookie(t, appSrv, http.MethodGet, "/app/billing", "app.23step.com", "text/html", stepCookie(testOwner))
	if billingPage.code != http.StatusOK || !strings.Contains(billingPage.body, "<h1>Billing</h1>") || !strings.Contains(billingPage.body, `action="/billing/checkout"`) || !strings.Contains(billingPage.body, `href="/app/dashboard"`) {
		t.Fatalf("signed-in /app/billing = %d", billingPage.code)
	}
}

type hostResponse struct {
	code    int
	header  http.Header
	body    string
	cookies []*http.Cookie
}

func newStoppedServer(t *testing.T, cfg Config) *httptest.Server {
	t.Helper()
	srv, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })
	ts.Client().CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return ts
}

func doHost(t *testing.T, ts *httptest.Server, method, path, host, authorization string) hostResponse {
	t.Helper()
	req, err := http.NewRequest(method, ts.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = host
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	res, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return hostResponse{code: res.StatusCode, header: res.Header.Clone(), body: string(body)}
}
