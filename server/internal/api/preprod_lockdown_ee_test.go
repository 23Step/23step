//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise

package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestPreprodRobotsNoIndexBannerAndSmartlookStripped(t *testing.T) {
	for _, tc := range []struct {
		env    string
		appURL string
		tag    string
	}{
		{env: "dev", appURL: "https://dev.23step.com", tag: "DEV"},
		{env: "staging", appURL: "https://staging.23step.com", tag: "STAGING"},
	} {
		t.Run(tc.env, func(t *testing.T) {
			srv, err := New(Config{
				Token:        testToken,
				MediaKey:     testMediaKey,
				Storage:      "local",
				LocalDir:     t.TempDir(),
				OwnerEmail:   "konradjanica@23step.com",
				GoogleClient: "test-client.apps.googleusercontent.com",
				GitHubClient: "test-gh-client",
				GitHubSecret: "test-gh-secret",
				ServeApp:     "1",
				ServeMCP:     "1",
				Environment:  tc.env,
				AppURL:       tc.appURL,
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

			// 1. /robots.txt disallows all crawling on preprod and sets X-Robots-Tag.
			robRes, err := ts.Client().Get(ts.URL + "/robots.txt")
			if err != nil {
				t.Fatal(err)
			}
			robBody := readBody(t, robRes)
			if robRes.StatusCode != http.StatusOK {
				t.Fatalf("GET /robots.txt = %d", robRes.StatusCode)
			}
			if robBody != "User-agent: *\nDisallow: /\n" {
				t.Fatalf("preprod /robots.txt = %q, want Disallow: /", robBody)
			}
			if got := robRes.Header.Get("X-Robots-Tag"); got != "noindex, nofollow" {
				t.Fatalf("/robots.txt X-Robots-Tag = %q, want noindex, nofollow", got)
			}

			// 2. Seed a public share to verify even public shares cannot be indexed on preprod.
			createRes := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1280,"screen_h":800,"scale":1,"run_name":"preprod-seo-check"}`)
			var created contract.CreateRunResponse
			if err := decodeJSON(t, createRes, &created); err != nil {
				t.Fatal(err)
			}
			shareRes := authed(t, ts, http.MethodPost, "/runs/"+created.RunID+"/share", "{}")
			var shared contract.ShareResponse
			if err := decodeJSON(t, shareRes, &shared); err != nil {
				t.Fatal(err)
			}
			shareID := shared.ShareID
			patchRes := sessionReq(t, http.MethodPatch, ts.URL+"/s/"+shareID, `{"visibility":"public"}`, "konradjanica@23step.com")
			patchRes.Body.Close()
			if patchRes.StatusCode != http.StatusOK {
				t.Fatalf("PATCH public = %d", patchRes.StatusCode)
			}

			// 2b. Redirecting routes like GET /app also send X-Robots-Tag: noindex, nofollow.
			appReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/app", nil)
			appReq.Header.Set("Accept", "text/html,application/xhtml+xml")
			appRes, err := ts.Client().Do(appReq)
			if err != nil {
				t.Fatal(err)
			}
			appRes.Body.Close()
			if got := appRes.Header.Get("X-Robots-Tag"); got != "noindex, nofollow" {
				t.Errorf("GET /app X-Robots-Tag = %q, want noindex, nofollow", got)
			}

			routes := []string{"/", "/auth/start", "/status", "/s/" + shareID}
			if BuildEdition != "oss" {
				routes = append(routes, "/demo")
			}
			for _, route := range routes {
				req, err := http.NewRequest(http.MethodGet, ts.URL+route, nil)
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Accept", "text/html,application/xhtml+xml")
				res, err := ts.Client().Do(req)
				if err != nil {
					t.Fatal(err)
				}
				body := readBody(t, res)
				if res.StatusCode != http.StatusOK {
					t.Fatalf("GET %s = %d, want 200", route, res.StatusCode)
				}
				if got := res.Header.Get("X-Robots-Tag"); got != "noindex, nofollow" {
					t.Errorf("GET %s X-Robots-Tag = %q, want noindex, nofollow", route, got)
				}
				if !strings.Contains(body, `<meta name="robots" content="noindex, nofollow">`) {
					t.Errorf("GET %s missing robots noindex meta tag", route)
				}
				if strings.Contains(body, `rel="canonical"`) {
					t.Errorf("GET %s should not emit self-canonical link on %s", route, tc.env)
				}
				if strings.Contains(body, "web-sdk.smartlook.com") || strings.Contains(body, "85e640d51e65bfa257ac06ca8556708456a9d8f4") {
					t.Errorf("GET %s should strip Smartlook on %s", route, tc.env)
				}
				if !strings.Contains(body, `class="preprod-banner"`) ||
					!strings.Contains(body, `<span class="preprod-tag">`+tc.tag+`</span>`) ||
					!strings.Contains(body, `href="https://app.23step.com"`) {
					t.Errorf("GET %s missing preprod banner with production link", route)
				}
			}
		})
	}
}

func TestProdKeepsSmartlookRobotsAndNoPreprodBanner(t *testing.T) {
	srv, err := New(Config{
		Token:        testToken,
		MediaKey:     testMediaKey,
		Storage:      "local",
		LocalDir:     t.TempDir(),
		OwnerEmail:   "konradjanica@23step.com",
		GoogleClient: "test-client.apps.googleusercontent.com",
		ServeApp:     "1",
		Environment:  "prod",
		AppURL:       "https://app.23step.com",
		PublicBase:   "https://app.23step.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.googleIdentityVerify = func(_ context.Context, raw string) (verifiedIdentity, error) {
		return verifiedIdentity{Email: raw}, nil
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	// 1. Prod /robots.txt allows public routes and has no global X-Robots-Tag.
	robRes, err := http.Get(ts.URL + "/robots.txt")
	if err != nil {
		t.Fatal(err)
	}
	robBody := readBody(t, robRes)
	if !strings.Contains(robBody, "Allow: /demo") || !strings.Contains(robBody, "Allow: /status") {
		t.Fatalf("prod /robots.txt missing public allows:\n%s", robBody)
	}
	if got := robRes.Header.Get("X-Robots-Tag"); got != "" {
		t.Fatalf("prod /robots.txt X-Robots-Tag = %q, want empty", got)
	}

	// 2. Prod /status (and /demo on cloud) keeps Smartlook, canonical link, and omits preprod banner.
	pubRoute := "/status"
	if BuildEdition != "oss" {
		pubRoute = "/demo"
	}
	pubRes, err := http.Get(ts.URL + pubRoute)
	if err != nil {
		t.Fatal(err)
	}
	pubBody := readBody(t, pubRes)
	if got := pubRes.Header.Get("X-Robots-Tag"); got != "" {
		t.Fatalf("prod %s X-Robots-Tag = %q, want empty", pubRoute, got)
	}
	if BuildEdition != "oss" {
		assertSmartlookPage(t, pubBody, pubRes.Header.Get("Content-Security-Policy"))
	}
	if !strings.Contains(pubBody, `<link rel="canonical" href="`) {
		t.Fatalf("prod %s missing canonical link", pubRoute)
	}
	if strings.Contains(pubBody, `class="preprod-banner"`) {
		t.Fatalf("prod %s should not show preprod banner", pubRoute)
	}

	// 3. Prod still permits open consumer Gmail signups.
	res, err := http.Post(ts.URL+"/auth/google", "application/json", strings.NewReader(`{"id_token":"mageomni@gmail.com"}`))
	if err != nil {
		t.Fatal(err)
	}
	body := readBody(t, res)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("prod POST /auth/google = %d %s, want 200", res.StatusCode, body)
	}
}

func TestPreprodSignInRestrictionAcrossProvidersAndSessions(t *testing.T) {
	srv, err := New(Config{
		Token:                testToken,
		MediaKey:             testMediaKey,
		Storage:              "local",
		LocalDir:             t.TempDir(),
		OwnerEmail:           "konradjanica@23step.com",
		GoogleClient:         "test-google-client.apps.googleusercontent.com",
		GitHubClient:         "test-gh-client",
		GitHubSecret:         "test-gh-secret",
		MicrosoftClient:      "test-ms-client",
		MicrosoftSecret:      "test-ms-secret",
		MicrosoftTenant:      "common",
		ServeApp:             "1",
		ServeMCP:             "1",
		Environment:          "staging",
		AppURL:               "https://staging.23step.com",
		PreprodAllowedEmails: "pentester@external.io, @partner.dev",
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.googleIdentityVerify = func(_ context.Context, raw string) (verifiedIdentity, error) {
		return verifiedIdentity{Email: raw}, nil
	}
	srv.githubIdentityVerify = func(_ context.Context, code, _ string) (verifiedIdentity, error) {
		return verifiedIdentity{Email: code}, nil
	}
	srv.microsoftIdentityVerify = func(_ context.Context, code, _, _ string) (verifiedIdentity, error) {
		return verifiedIdentity{Email: code}, nil
	}

	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })
	noRedirect := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	// 1. Google sign-in with external Gmail is rejected with 403 and creates zero DB records.
	gRes, err := noRedirect.Post(ts.URL+"/auth/google", "application/json", strings.NewReader(`{"id_token":"mageomni@gmail.com"}`))
	if err != nil {
		t.Fatal(err)
	}
	gBody := readBody(t, gRes)
	if gRes.StatusCode != http.StatusForbidden {
		t.Fatalf("staging Google external = %d %s, want 403", gRes.StatusCode, gBody)
	}
	var gPayload map[string]any
	if err := json.Unmarshal([]byte(gBody), &gPayload); err != nil {
		t.Fatalf("unmarshal 403 body: %v", err)
	}
	if gPayload["code"] != "preprod_restricted" || gPayload["prod_url"] != prodAppAuthURL || gPayload["env"] != "staging" {
		t.Fatalf("unexpected 403 payload: %+v", gPayload)
	}
	for _, c := range gRes.Cookies() {
		if c.Name == sessionCookie && c.Value != "" {
			t.Fatalf("rejected external login should not set session cookie")
		}
	}
	if _, perr := srv.accounts.PrincipalForEmail(context.Background(), "mageomni@gmail.com"); !errors.Is(perr, tenant.ErrNotFound) {
		t.Fatalf("rejected external user should not be provisioned in DB, err=%v", perr)
	}

	// 2. Google sign-in succeeds for @23step.com and STEP23_PREPROD_ALLOWED_EMAILS entries.
	for _, allowed := range []string{"alice@23step.com", "pentester@external.io", "qa@partner.dev"} {
		res, err := noRedirect.Post(ts.URL+"/auth/google", "application/json", strings.NewReader(`{"id_token":"`+allowed+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		b := readBody(t, res)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("staging Google allowed %s = %d %s, want 200", allowed, res.StatusCode, b)
		}
	}

	// 3. GitHub callback rejects external Gmail with 403 HTML pointing to app.23step.com and creates no org.
	ghStartRes, err := noRedirect.Get(ts.URL + "/auth/github/start?next=%2Fapp%2Fdashboard")
	if err != nil {
		t.Fatal(err)
	}
	ghStartRes.Body.Close()
	ghLoc := ghStartRes.Header.Get("Location")
	ghState := queryParam(t, ghLoc, "state")
	ghCbReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/auth/github/callback?code=outsider@gmail.com&state="+ghState, nil)
	for _, c := range ghStartRes.Cookies() {
		ghCbReq.AddCookie(c)
	}
	ghCbRes, err := noRedirect.Do(ghCbReq)
	if err != nil {
		t.Fatal(err)
	}
	ghCbBody := readBody(t, ghCbRes)
	if ghCbRes.StatusCode != http.StatusForbidden {
		t.Fatalf("staging GitHub external = %d, want 403", ghCbRes.StatusCode)
	}
	if !strings.Contains(ghCbBody, "Pre-production environment") || !strings.Contains(ghCbBody, prodAppAuthURL) {
		t.Fatalf("staging GitHub 403 missing production link:\n%s", ghCbBody)
	}
	if _, perr := srv.accounts.PrincipalForEmail(context.Background(), "outsider@gmail.com"); !errors.Is(perr, tenant.ErrNotFound) {
		t.Fatalf("rejected GitHub user should not be provisioned in DB, err=%v", perr)
	}

	// 4. Microsoft callback rejects external email with 403 HTML pointing to app.23step.com.
	msStartRes, err := noRedirect.Get(ts.URL + "/auth/microsoft/start?next=%2Fapp%2Fdashboard")
	if err != nil {
		t.Fatal(err)
	}
	msStartRes.Body.Close()
	msLoc := msStartRes.Header.Get("Location")
	msState := queryParam(t, msLoc, "state")
	msCbReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/auth/microsoft/callback?code=outsider@outlook.com&state="+msState, nil)
	for _, c := range msStartRes.Cookies() {
		msCbReq.AddCookie(c)
	}
	msCbRes, err := noRedirect.Do(msCbReq)
	if err != nil {
		t.Fatal(err)
	}
	msCbBody := readBody(t, msCbRes)
	if msCbRes.StatusCode != http.StatusForbidden {
		t.Fatalf("staging Microsoft external = %d, want 403", msCbRes.StatusCode)
	}
	if !strings.Contains(msCbBody, "Pre-production environment") || !strings.Contains(msCbBody, prodAppAuthURL) {
		t.Fatalf("staging Microsoft 403 missing production link:\n%s", msCbBody)
	}

	// 5. Existing pre-lockdown browser session cookie for a disallowed external email is cleared & rejected.
	sum := sha256.Sum256([]byte("step23-session:" + testToken))
	staleCookie := &http.Cookie{
		Name:  sessionCookie,
		Value: signSession(sum[:], "mageomni@gmail.com", time.Now().Add(time.Hour)),
	}
	dashReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/dashboard", nil)
	dashReq.Header.Set("Accept", "text/html")
	dashReq.AddCookie(staleCookie)
	dashRes, err := noRedirect.Do(dashReq)
	if err != nil {
		t.Fatal(err)
	}
	dashBody := readBody(t, dashRes)
	if dashRes.StatusCode != http.StatusForbidden {
		t.Fatalf("stale external session /app/dashboard = %d, want 403", dashRes.StatusCode)
	}
	if !strings.Contains(dashBody, prodAppAuthURL) {
		t.Fatalf("stale external session 403 missing prod redirect CTA")
	}
	cleared := false
	for _, c := range dashRes.Cookies() {
		if c.Name == sessionCookie && c.MaxAge < 0 {
			cleared = true
		}
	}
	if !cleared {
		t.Fatalf("stale external session cookie should be cleared on 403")
	}

	// /auth/me ignores stale disallowed cookie and returns 401.
	meReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/auth/me", nil)
	meReq.AddCookie(staleCookie)
	meRes, err := noRedirect.Do(meReq)
	if err != nil {
		t.Fatal(err)
	}
	meRes.Body.Close()
	if meRes.StatusCode != http.StatusUnauthorized {
		t.Fatalf("stale external session /auth/me = %d, want 401", meRes.StatusCode)
	}

	// 6. @23step.com admin using Perspective mode to inspect an external user on staging still works.
	extP, _, err := srv.accounts.EnsureIdentityOrg(context.Background(), tenant.IdentityLogin{Email: "seeded-customer@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	adminCookie := &http.Cookie{
		Name:  sessionCookie,
		Value: signSession(sum[:], "konradjanica@23step.com", time.Now().Add(time.Hour)),
	}
	perspCookie := &http.Cookie{
		Name:  perspectiveCookie,
		Value: signPerspective(sum[:], "konradjanica@23step.com", "seeded-customer@example.com", extP.OrgID, time.Now().Add(time.Hour)),
	}
	pReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/dashboard", nil)
	pReq.Header.Set("Accept", "text/html")
	pReq.AddCookie(adminCookie)
	pReq.AddCookie(perspCookie)
	pRes, err := noRedirect.Do(pReq)
	if err != nil {
		t.Fatal(err)
	}
	pBody := readBody(t, pRes)
	if pRes.StatusCode != http.StatusOK {
		t.Fatalf("admin perspective on staging = %d, want 200\n%s", pRes.StatusCode, pBody)
	}
	if !strings.Contains(pBody, "seeded-customer@example.com") {
		t.Fatalf("admin perspective did not render target user view")
	}
}

func TestSelfHostedEditionsStripSmartlook(t *testing.T) {
	for _, tc := range []struct {
		name          string
		edition       string
		wantSmartlook bool
	}{
		{name: "enterprise_vpc", edition: "enterprise", wantSmartlook: false},
		{name: "oss_selfhost", edition: "oss", wantSmartlook: false},
		{name: "cloud_prod", edition: "cloud", wantSmartlook: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, err := New(Config{
				Token:      testToken,
				MediaKey:   testMediaKey,
				Storage:    "local",
				LocalDir:   t.TempDir(),
				OwnerEmail: "admin@acme.internal",
				LocalAuth:  "1",
				ServeApp:   "1",
				Edition:    tc.edition,
				AppURL:     "https://23step.acme.internal",
			})
			if err != nil {
				t.Fatal(err)
			}
			ts := httptest.NewServer(srv.Handler())
			t.Cleanup(ts.Close)
			t.Cleanup(func() { _ = srv.Close() })

			for _, route := range []string{"/auth/local", "/status"} {
				req, err := http.NewRequest(http.MethodGet, ts.URL+route, nil)
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Accept", "text/html,application/xhtml+xml")
				res, err := ts.Client().Do(req)
				if err != nil {
					t.Fatal(err)
				}
				body := readBody(t, res)
				if res.StatusCode != http.StatusOK {
					t.Fatalf("GET %s = %d, want 200", route, res.StatusCode)
				}
				hasSmartlook := strings.Contains(body, "smartlook.com/recorder.js")
				if hasSmartlook != tc.wantSmartlook {
					t.Errorf("edition=%s GET %s hasSmartlook=%v, want %v", tc.edition, route, hasSmartlook, tc.wantSmartlook)
				}
			}
		})
	}
}

func queryParam(t *testing.T, rawURL, key string) string {
	t.Helper()
	idx := strings.Index(rawURL, "?")
	if idx < 0 {
		t.Fatalf("URL %q has no query string", rawURL)
	}
	for _, part := range strings.Split(rawURL[idx+1:], "&") {
		k, v, ok := strings.Cut(part, "=")
		if ok && k == key {
			return v
		}
	}
	t.Fatalf("URL %q missing query param %q", rawURL, key)
	return ""
}
