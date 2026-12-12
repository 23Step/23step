package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/23Step/23step/server/internal/tenant"
)

func findCookie(cookies []*http.Cookie, name string) *http.Cookie {
	for _, c := range cookies {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func TestSelfHostLocalFirstRunSetupAndLogin(t *testing.T) {
	srv, err := New(Config{
		Storage:  "local",
		LocalDir: t.TempDir(),
		MediaKey: "0123456789abcdef0123456789abcdef",
		ServeApp: "1",
		Edition:  "oss",
	})
	if err != nil {
		t.Fatalf("New oss server: %v", err)
	}
	defer srv.Close()

	// OSS mode with no external OAuth automatically enables local auth.
	if !srv.hasLocalAuth() {
		t.Fatalf("expected OSS server with no external auth to enable local auth")
	}

	// Visiting / redirects to /auth/local.
	req := httptest.NewRequest(http.MethodGet, "http://app.local/", nil)
	req.Header.Set("Accept", "text/html")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusFound || !strings.HasPrefix(rec.Header().Get("Location"), "/auth/local") {
		t.Fatalf("GET / = %d loc=%q, want redirect to /auth/local", rec.Code, rec.Header().Get("Location"))
	}

	// GET /auth/local shows first-run admin setup form.
	req = httptest.NewRequest(http.MethodGet, "http://app.local/auth/local", nil)
	req.Header.Set("Accept", "text/html")
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "/auth/local/setup") {
		t.Fatalf("GET /auth/local = %d body=%s", rec.Code, rec.Body.String())
	}

	// POST /auth/local/setup creates the first admin and issues a real session cookie.
	setupBody := `{"email":"founder@acme.internal","password":"correct-horse-battery","display_name":"Founder"}`
	req = httptest.NewRequest(http.MethodPost, "http://app.local/auth/local/setup", strings.NewReader(setupBody))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /auth/local/setup = %d body=%s", rec.Code, rec.Body.String())
	}
	cookies := rec.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatalf("expected session cookie after setup")
	}

	// Second setup attempt must fail closed with 403.
	req = httptest.NewRequest(http.MethodPost, "http://app.local/auth/local/setup", strings.NewReader(`{"email":"attacker@evil.test","password":"attacker-password"}`))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("second POST /auth/local/setup = %d, want 403", rec.Code)
	}

	// Wrong password is rejected.
	req = httptest.NewRequest(http.MethodPost, "http://app.local/auth/local", strings.NewReader(`{"email":"founder@acme.internal","password":"wrong-password"}`))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad password POST /auth/local = %d, want 401", rec.Code)
	}

	// Valid credentials succeed and can call /auth/me as a real human session.
	req = httptest.NewRequest(http.MethodPost, "http://app.local/auth/local", strings.NewReader(`{"email":"founder@acme.internal","password":"correct-horse-battery"}`))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /auth/local = %d body=%s", rec.Code, rec.Body.String())
	}
	var sessionCookieVal *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookie {
			sessionCookieVal = c
		}
	}
	if sessionCookieVal == nil {
		t.Fatalf("missing %s cookie", sessionCookie)
	}
	req = httptest.NewRequest(http.MethodGet, "http://app.local/auth/me", nil)
	req.AddCookie(sessionCookieVal)
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "founder@acme.internal") {
		t.Fatalf("GET /auth/me = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestSelfHostCleanSeedOwnerAndUnlimitedPlan(t *testing.T) {
	srv, err := New(Config{
		Storage:  "local",
		LocalDir: t.TempDir(),
		MediaKey: "0123456789abcdef0123456789abcdef",
		ServeApp: "1",
		ServeMCP: "1",
		Edition:  "oss",
	})
	if err != nil {
		t.Fatalf("New oss server: %v", err)
	}
	defer srv.Close()

	// Fresh OSS server must NEVER leak founder personal email into SeedOrgID.
	if srv.ownerEmail == "konradjanica@23step.com" {
		t.Fatalf("OSS server leaked founder email into ownerEmail")
	}
	preOrg, err := srv.accounts.Org(context.Background(), tenant.SeedOrgID)
	if err != nil {
		t.Fatalf("Org pre-setup: %v", err)
	}
	if strings.Contains(preOrg.OwnerEmail, "konradjanica") {
		t.Fatalf("OSS org leaked founder email: %+v", preOrg)
	}
	if !preOrg.Paid() || preOrg.PlanSeatLimit() != 0 || preOrg.PlanRunsLimit() != 0 {
		t.Fatalf("expected OSS self-host org to have unlimited seats/runs and custom retention: %+v", preOrg)
	}

	// First-run setup claims SeedOrgID ownership cleanly and removes placeholder admin@localhost.
	setupReq := httptest.NewRequest(http.MethodPost, "http://app.local/auth/local/setup",
		strings.NewReader(`{"email":"founder@acme.internal","password":"correct-horse-battery","display_name":"Founder"}`))
	setupReq.Header.Set("Content-Type", "application/json")
	setupRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(setupRec, setupReq)
	if setupRec.Code != http.StatusCreated {
		t.Fatalf("POST /auth/local/setup = %d body=%s", setupRec.Code, setupRec.Body.String())
	}
	adminCookie := findCookie(setupRec.Result().Cookies(), sessionCookie)
	if adminCookie == nil {
		t.Fatalf("missing session cookie")
	}

	postOrg, err := srv.accounts.Org(context.Background(), tenant.SeedOrgID)
	if err != nil {
		t.Fatalf("Org post-setup: %v", err)
	}
	if postOrg.OwnerEmail != "founder@acme.internal" {
		t.Fatalf("post-setup owner_email = %q, want founder@acme.internal", postOrg.OwnerEmail)
	}
	members, err := srv.accounts.ListOrgMembers(context.Background(), tenant.SeedOrgID)
	if err != nil {
		t.Fatalf("ListOrgMembers: %v", err)
	}
	if len(members) != 1 || members[0].Email != "founder@acme.internal" {
		t.Fatalf("expected only founder@acme.internal in members, got %+v", members)
	}

	// /app/organization renders Self-Hosted and unlimited seats without Stripe Free warnings.
	orgReq := httptest.NewRequest(http.MethodGet, "http://app.local/app/organization", nil)
	orgReq.AddCookie(adminCookie)
	orgRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(orgRec, orgReq)
	if orgRec.Code != http.StatusOK {
		t.Fatalf("GET /app/organization = %d", orgRec.Code)
	}
	orgHTML := orgRec.Body.String()
	if strings.Contains(orgHTML, "konradjanica@23step.com") || strings.Contains(orgHTML, "admin@localhost") {
		t.Fatalf("placeholder/founder email leaked into /app/organization")
	}
	if !strings.Contains(orgHTML, "Self-Hosted") || !strings.Contains(orgHTML, "unlimited seats") {
		t.Fatalf("expected Self-Hosted & unlimited seats in /app/organization")
	}

	// Self-hosted admin can customize retention (both finite days and Keep Forever).
	csrf := srv.csrfToken("founder@acme.internal")
	for _, body := range []string{
		`{"csrf":"` + csrf + `","days":14,"confirm":true}`,
		`{"csrf":"` + csrf + `","forever":true,"confirm":true}`,
	} {
		retReq := httptest.NewRequest(http.MethodPost, "http://app.local/app/settings", strings.NewReader(body))
		retReq.Header.Set("Content-Type", "application/json")
		retReq.Header.Set("Sec-Fetch-Site", "same-origin")
		retReq.AddCookie(adminCookie)
		retRec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(retRec, retReq)
		if retRec.Code != http.StatusOK {
			t.Fatalf("POST /app/settings (%s) = %d body=%s", body, retRec.Code, retRec.Body.String())
		}
	}

	// withinPlan never enforces Cloud Free 300-run cap on self-hosted OSS.
	if err := srv.withinPlan(context.Background(), tenant.SeedOrgID); err != nil {
		t.Fatalf("withinPlan on self-hosted OSS returned error: %v", err)
	}
}

func TestSelfHostMultiUserInviteRegisterPasswordChangeAndAdminCreate(t *testing.T) {
	srv, err := New(Config{
		Storage:  "local",
		LocalDir: t.TempDir(),
		MediaKey: "0123456789abcdef0123456789abcdef",
		ServeApp: "1",
		ServeMCP: "1",
		Edition:  "oss",
	})
	if err != nil {
		t.Fatalf("New oss server: %v", err)
	}
	defer srv.Close()

	// Disable tight rate limiter for deterministic multi-user test sequence.
	srv.localAuthLimit = nil

	postJSON := func(path, body string, cookie *http.Cookie) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "http://app.local"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		if cookie != nil {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	// 1. Setup initial owner.
	rec := postJSON("/auth/local/setup", `{"email":"owner@acme.internal","password":"owner-password-1","display_name":"Owner"}`, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("setup = %d %s", rec.Code, rec.Body.String())
	}
	ownerCookie := findCookie(rec.Result().Cookies(), sessionCookie)
	ownerCSRF := srv.csrfToken("owner@acme.internal")

	// 2. Owner creates a max_uses=2 invite link.
	invRec := postJSON("/app/orgs/invites", `{"csrf":"`+ownerCSRF+`","label":"Core devs","role":"member","max_uses":2,"expires_in":"7d"}`, ownerCookie)
	if invRec.Code != http.StatusCreated {
		t.Fatalf("create invite = %d %s", invRec.Code, invRec.Body.String())
	}
	var invResp struct {
		Invite struct {
			ID    string `json:"id"`
			Token string `json:"token"`
		} `json:"invite"`
	}
	if err := json.Unmarshal(invRec.Body.Bytes(), &invResp); err != nil || invResp.Invite.Token == "" {
		t.Fatalf("decode invite: err=%v body=%s", err, invRec.Body.String())
	}
	tok := invResp.Invite.Token

	// 3. GET /invite/{token} renders local registration form for unauthenticated visitors.
	pageReq := httptest.NewRequest(http.MethodGet, "http://app.local/invite/"+tok, nil)
	pageRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(pageRec, pageReq)
	if pageRec.Code != http.StatusOK || !strings.Contains(pageRec.Body.String(), "/invite/"+tok+"/register") {
		t.Fatalf("GET /invite/{token} missing local registration form: code=%d", pageRec.Code)
	}

	// 4. Attempting to register with an existing email returns 409 and does NOT hijack password or burn an invite use!
	dupRec := postJSON("/invite/"+tok+"/register", `{"email":"owner@acme.internal","password":"attacker-new-pass","display_name":"Attacker"}`, nil)
	if dupRec.Code != http.StatusConflict {
		t.Fatalf("duplicate email invite register = %d, want 409 (body=%s)", dupRec.Code, dupRec.Body.String())
	}
	if _, err := srv.accounts.VerifyLocalUser(context.Background(), "owner@acme.internal", "owner-password-1"); err != nil {
		t.Fatalf("owner password was altered by duplicate invite register: %v", err)
	}

	// 5. Bob and Carol register via the same max_uses=2 invite link (proving unlimited local users & invite accounting).
	bobRec := postJSON("/invite/"+tok+"/register", `{"email":"bob@acme.internal","password":"bob-password-1","display_name":"Bob"}`, nil)
	if bobRec.Code != http.StatusCreated {
		t.Fatalf("bob register = %d %s", bobRec.Code, bobRec.Body.String())
	}
	bobCookie := findCookie(bobRec.Result().Cookies(), sessionCookie)
	if bobCookie == nil {
		t.Fatalf("missing bob session cookie")
	}

	carolRec := postJSON("/invite/"+tok+"/register", `{"email":"carol@acme.internal","password":"carol-password-1","display_name":"Carol"}`, nil)
	if carolRec.Code != http.StatusCreated {
		t.Fatalf("carol register = %d %s", carolRec.Code, carolRec.Body.String())
	}

	// 6. 3rd registration on max_uses=2 invite fails with 410 Gone (exhausted).
	extraRec := postJSON("/invite/"+tok+"/register", `{"email":"eve@acme.internal","password":"eve-password-1","display_name":"Eve"}`, nil)
	if extraRec.Code != http.StatusGone {
		t.Fatalf("exhausted invite register = %d, want 410 (body=%s)", extraRec.Code, extraRec.Body.String())
	}

	// 7. Admin creates Dave directly as an admin via POST /app/organization/local-users.
	daveRec := postJSON("/app/organization/local-users", `{"csrf":"`+ownerCSRF+`","email":"dave@acme.internal","display_name":"Dave Admin","password":"dave-password-1","role":"admin"}`, ownerCookie)
	if daveRec.Code != http.StatusCreated {
		t.Fatalf("admin create dave = %d %s", daveRec.Code, daveRec.Body.String())
	}

	// Dave logs in as admin, but MUST NOT be able to reset owner@acme.internal's password (403).
	daveLogin := postJSON("/auth/local", `{"email":"dave@acme.internal","password":"dave-password-1"}`, nil)
	if daveLogin.Code != http.StatusOK {
		t.Fatalf("dave login = %d %s", daveLogin.Code, daveLogin.Body.String())
	}
	daveCookie := findCookie(daveLogin.Result().Cookies(), sessionCookie)
	daveCSRF := srv.csrfToken("dave@acme.internal")
	hijackOwner := postJSON("/app/organization/local-users", `{"csrf":"`+daveCSRF+`","email":"owner@acme.internal","password":"dave-hijack-pass","role":"member"}`, daveCookie)
	if hijackOwner.Code != http.StatusForbidden {
		t.Fatalf("non-owner admin resetting owner password = %d, want 403", hijackOwner.Code)
	}

	// 8. Bob changes his own password; wrong current password is 401, valid change rotates cleanly.
	bobCSRF := srv.csrfToken("bob@acme.internal")
	badPwd := postJSON("/auth/local/password", `{"csrf":"`+bobCSRF+`","current_password":"wrong-password","new_password":"bob-password-2"}`, bobCookie)
	if badPwd.Code != http.StatusUnauthorized {
		t.Fatalf("wrong current password = %d, want 401", badPwd.Code)
	}
	okPwd := postJSON("/auth/local/password", `{"csrf":"`+bobCSRF+`","current_password":"bob-password-1","new_password":"bob-password-2"}`, bobCookie)
	if okPwd.Code != http.StatusOK {
		t.Fatalf("password change = %d %s", okPwd.Code, okPwd.Body.String())
	}
	if rec := postJSON("/auth/local", `{"email":"bob@acme.internal","password":"bob-password-1"}`, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("old password still accepted: %d", rec.Code)
	}
	if rec := postJSON("/auth/local", `{"email":"bob@acme.internal","password":"bob-password-2"}`, nil); rec.Code != http.StatusOK {
		t.Fatalf("new password rejected: %d %s", rec.Code, rec.Body.String())
	}

	// 9. Owner disables Bob -> Bob login returns 403; re-enable restores login.
	disRec := postJSON("/app/organization", `{"csrf":"`+ownerCSRF+`","action":"org_set_member_enabled","email":"bob@acme.internal","enabled":false}`, ownerCookie)
	if disRec.Code != http.StatusOK {
		t.Fatalf("disable bob = %d %s", disRec.Code, disRec.Body.String())
	}
	if rec := postJSON("/auth/local", `{"email":"bob@acme.internal","password":"bob-password-2"}`, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("disabled bob login = %d, want 403", rec.Code)
	}
	enRec := postJSON("/app/organization", `{"csrf":"`+ownerCSRF+`","action":"org_set_member_enabled","email":"bob@acme.internal","enabled":true}`, ownerCookie)
	if enRec.Code != http.StatusOK {
		t.Fatalf("re-enable bob = %d %s", enRec.Code, enRec.Body.String())
	}
	if rec := postJSON("/auth/local", `{"email":"bob@acme.internal","password":"bob-password-2"}`, nil); rec.Code != http.StatusOK {
		t.Fatalf("re-enabled bob login = %d %s", rec.Code, rec.Body.String())
	}
}

func TestSelfHostReverseProxySplitHostAndAllowedHosts(t *testing.T) {
	// 1. Reverse proxy X-Forwarded-Proto: https sets Secure cookie & emits https:// OAuth metadata.
	srv, err := New(Config{
		Storage:      "local",
		LocalDir:     t.TempDir(),
		MediaKey:     "0123456789abcdef0123456789abcdef",
		ServeApp:     "1",
		ServeMCP:     "1",
		Edition:      "oss",
		AllowedHosts: "23step.internal.corp",
	})
	if err != nil {
		t.Fatalf("New oss server: %v", err)
	}
	defer srv.Close()

	req := httptest.NewRequest(http.MethodPost, "http://23step.internal.corp/auth/local/setup",
		strings.NewReader(`{"email":"proxy@acme.internal","password":"proxy-secret-pass","display_name":"Proxy Admin"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("setup behind TLS proxy = %d %s", rec.Code, rec.Body.String())
	}
	ck := findCookie(rec.Result().Cookies(), sessionCookie)
	if ck == nil || !ck.Secure {
		t.Fatalf("expected Secure session cookie behind X-Forwarded-Proto: https, got %+v", ck)
	}

	metaReq := httptest.NewRequest(http.MethodGet, "http://23step.internal.corp/.well-known/oauth-authorization-server", nil)
	metaReq.Header.Set("X-Forwarded-Proto", "https")
	metaRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(metaRec, metaReq)
	if metaRec.Code != http.StatusOK || !strings.Contains(metaRec.Body.String(), `"issuer":"https://23step.internal.corp"`) {
		t.Fatalf("OAuth metadata behind TLS proxy = %d body=%s", metaRec.Code, metaRec.Body.String())
	}

	// Mint a valid API key and verify AllowedHosts blocks untrusted Host headers on /mcp (DNS rebinding defense)
	// while accepting the allowlisted host.
	keyReq := httptest.NewRequest(http.MethodPost, "http://23step.internal.corp/app/keys",
		strings.NewReader(`{"name":"mcp-host-test","scopes":["runs:read","runs:write"]}`))
	keyReq.Header.Set("Content-Type", "application/json")
	keyReq.Header.Set("Sec-Fetch-Site", "same-origin")
	keyReq.AddCookie(ck)
	keyRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(keyRec, keyReq)
	if keyRec.Code != http.StatusCreated {
		t.Fatalf("POST /app/keys = %d %s", keyRec.Code, keyRec.Body.String())
	}
	var keyResp struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(keyRec.Body.Bytes(), &keyResp); err != nil || keyResp.Token == "" {
		t.Fatalf("decode key response: err=%v body=%s", err, keyRec.Body.String())
	}

	mcpInit := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`
	badOriginReq := httptest.NewRequest(http.MethodPost, "http://23step.internal.corp/mcp", strings.NewReader(mcpInit))
	badOriginReq.Header.Set("Content-Type", "application/json")
	badOriginReq.Header.Set("Authorization", "Bearer "+keyResp.Token)
	badOriginReq.Header.Set("Origin", "https://evil.attacker.test")
	badOriginRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(badOriginRec, badOriginReq)
	if badOriginRec.Code != http.StatusForbidden {
		t.Fatalf("untrusted Origin on /mcp = %d, want 403 (body=%s)", badOriginRec.Code, badOriginRec.Body.String())
	}
	goodOriginReq := httptest.NewRequest(http.MethodPost, "http://23step.internal.corp/mcp", strings.NewReader(mcpInit))
	goodOriginReq.Header.Set("Content-Type", "application/json")
	goodOriginReq.Header.Set("Authorization", "Bearer "+keyResp.Token)
	goodOriginReq.Header.Set("Origin", "https://23step.internal.corp")
	goodOriginRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(goodOriginRec, goodOriginReq)
	if goodOriginRec.Code != http.StatusOK {
		t.Fatalf("allowlisted Origin on /mcp = %d, want 200 (body=%s)", goodOriginRec.Code, goodOriginRec.Body.String())
	}

	// 2. Split-host API-only server (ServeApp=0, ServeMCP=0) disables /mcp while /health works.
	apiOnly, err := New(Config{
		Storage:  "local",
		LocalDir: t.TempDir(),
		MediaKey: "0123456789abcdef0123456789abcdef",
		ServeApp: "0",
		ServeMCP: "0",
		Edition:  "oss",
	})
	if err != nil {
		t.Fatalf("New api-only server: %v", err)
	}
	defer apiOnly.Close()

	hRec := httptest.NewRecorder()
	apiOnly.Handler().ServeHTTP(hRec, httptest.NewRequest(http.MethodGet, "http://api.local/health", nil))
	if hRec.Code != http.StatusOK {
		t.Fatalf("api-only /health = %d, want 200", hRec.Code)
	}
	mRec := httptest.NewRecorder()
	apiOnly.Handler().ServeHTTP(mRec, httptest.NewRequest(http.MethodPost, "http://api.local/mcp", strings.NewReader(`{}`)))
	if mRec.Code != http.StatusNotFound {
		t.Fatalf("api-only /mcp = %d, want 404", mRec.Code)
	}

	// 3. Referrer-Policy adapts cleanly so self-hosted LAN/Docker plain-HTTP HTML forms
	// send a verified same-origin Origin header (instead of Origin: null without Sec-Fetch-Site)
	// while HTTPS and loopback keep strict no-referrer.
	lanReq := httptest.NewRequest(http.MethodGet, "http://192.168.1.50:8080/auth/local", nil)
	lanRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(lanRec, lanReq)
	if got := lanRec.Header().Get("Referrer-Policy"); got != "same-origin" {
		t.Fatalf("plain-HTTP LAN Referrer-Policy = %q, want same-origin", got)
	}
	httpsReq := httptest.NewRequest(http.MethodGet, "http://192.168.1.50:8080/auth/local", nil)
	httpsReq.Header.Set("X-Forwarded-Proto", "https")
	httpsRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(httpsRec, httpsReq)
	if got := httpsRec.Header().Get("Referrer-Policy"); got != "no-referrer" {
		t.Fatalf("HTTPS proxy Referrer-Policy = %q, want no-referrer", got)
	}
	lbReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/auth/local", nil)
	lbRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(lbRec, lbReq)
	if got := lbRec.Header().Get("Referrer-Policy"); got != "no-referrer" {
		t.Fatalf("loopback Referrer-Policy = %q, want no-referrer", got)
	}
}

