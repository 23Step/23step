package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/server/internal/tenant"
)

func TestUIScopeBearerAndTokenSignIn(t *testing.T) {
	srv, err := New(Config{
		Token:        testToken,
		MediaKey:     testMediaKey,
		Storage:      "local",
		LocalDir:     t.TempDir(),
		OwnerEmail:   testOwner,
		Team:         testMember,
		AppURL:       "https://app.23step.com",
		ServeApp:     "1",
		ServeMCP:     "1",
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
	memberP, err := srv.accounts.PrincipalForEmail(ctx, testMember)
	if err != nil {
		t.Fatal(err)
	}

	// Seed a private run owned by testOwner with a frame and session_id.
	runID, shareID := seedStep(t, ts)
	if _, err := srv.accounts.SetStepPrompt(ctx, ownerP, tenant.PromptUpdate{
		RunID:     runID,
		SessionID: "sess-ui-tok",
		Prompt:    "Verify UI token access",
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Account page exposes the ui scope option, and POST /app/keys validates scopes.
	accRes := sessionReq(t, http.MethodGet, ts.URL+"/app/account", "", testOwner)
	accBody := readBody(t, accRes)
	if accRes.StatusCode != http.StatusOK || !strings.Contains(accBody, `<option value="ui">`) {
		t.Fatalf("account page missing ui scope option: %d", accRes.StatusCode)
	}

	badScope := sessionReq(t, http.MethodPost, ts.URL+"/app/keys", `{"name":"bad","scopes":["admin:root"]}`, testOwner)
	badScope.Body.Close()
	if badScope.StatusCode != http.StatusBadRequest {
		t.Fatalf("unknown scope status = %d, want 400", badScope.StatusCode)
	}

	mintRes := sessionReq(t, http.MethodPost, ts.URL+"/app/keys", `{"name":"agent-ui","scopes":["ui"]}`, testOwner)
	var minted struct {
		ID     string   `json:"id"`
		Token  string   `json:"token"`
		Scopes []string `json:"scopes"`
	}
	if err := decodeJSON(t, mintRes, &minted); err != nil {
		t.Fatal(err)
	}
	if minted.Token == "" || len(minted.Scopes) != 1 || minted.Scopes[0] != tenant.ScopeUI {
		t.Fatalf("minted key = %+v", minted)
	}

	readOnlyKey, _, err := srv.accounts.CreateKey(ctx, ownerP, "read-only", []string{tenant.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	writeOnlyKey, _, err := srv.accounts.CreateKey(ctx, ownerP, "write-only", []string{tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	memberUIKey, _, err := srv.accounts.CreateKey(ctx, memberP, "member-ui", []string{tenant.ScopeUI})
	if err != nil {
		t.Fatal(err)
	}

	// 2. Non-UI keys still cannot view private /s/{shareID}, /app/runs/{id}, or sign in via /auth/token.
	for _, k := range []string{readOnlyKey, writeOnlyKey} {
		deniedStep := bearerGet(t, ts, "/s/"+shareID+".json", k)
		deniedStep.Body.Close()
		if deniedStep.StatusCode != http.StatusUnauthorized {
			t.Fatalf("non-ui key opened private step: %d", deniedStep.StatusCode)
		}
		tokLogin := postJSON(t, ts, http.MethodPost, "/auth/token", `{"token":"`+k+`"}`, "")
		tokLogin.Body.Close()
		if tokLogin.StatusCode != http.StatusForbidden {
			t.Fatalf("non-ui key /auth/token = %d, want 403", tokLogin.StatusCode)
		}
	}

	// 3. Direct Authorization: Bearer <ui-token> works across UI pages, viewer, comments, annotations, and visibility.
	for _, path := range []string{
		"/app/dashboard",
		"/app/dashboard?format=json",
		"/app/runs",
		"/app/steps",
		"/app/sessions",
		"/app/sessions/sess-ui-tok",
		"/app/live/snapshot",
		"/app/avatar",
		"/auth/me",
		"/s/" + shareID,
		"/s/" + shareID + ".json",
		"/s/" + shareID + ".md",
		"/s/" + shareID + "/frames/1",
		"/s/" + shareID + "/thumb/1",
		"/runs/" + runID + "/thumb/1",
		"/runs/" + runID + "/frames/1",
	} {
		res := bearerGet(t, ts, path, minted.Token)
		body := readBody(t, res)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("bearer ui GET %s = %d: %s", path, res.StatusCode, body)
		}
		if path == "/auth/me" && (!strings.Contains(body, testOwner) || !strings.Contains(body, `"auth":"token"`)) {
			t.Fatalf("/auth/me = %s", body)
		}
	}

	noRedir := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	openReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/runs/"+runID, nil)
	openReq.Header.Set("Authorization", "Bearer "+minted.Token)
	openRes, err := noRedir.Do(openReq)
	if err != nil {
		t.Fatal(err)
	}
	openRes.Body.Close()
	if openRes.StatusCode != http.StatusSeeOther || !strings.HasSuffix(openRes.Header.Get("Location"), "/s/"+shareID) {
		t.Fatalf("bearer ui openStep = %d loc=%q", openRes.StatusCode, openRes.Header.Get("Location"))
	}

	// Comment + annotate with Bearer UI key.
	cmtRes := postJSON(t, ts, http.MethodPost, "/s/"+shareID+"/comments", `{"text":"verified by ui agent"}`, minted.Token)
	cmtBody := readBody(t, cmtRes)
	if cmtRes.StatusCode != http.StatusOK || !strings.Contains(cmtBody, "verified by ui agent") {
		t.Fatalf("bearer ui comment = %d %s", cmtRes.StatusCode, cmtBody)
	}

	annReq, _ := http.NewRequest(http.MethodPut, ts.URL+"/s/"+shareID+"/frames/1/annotations", strings.NewReader(`{"seq":1,"strokes":[],"notes":[{"id":"pinui0001","text":"agent pin","x":0.25,"y":0.5}]}`))
	annReq.Header.Set("Authorization", "Bearer "+minted.Token)
	annReq.Header.Set("Content-Type", "application/json")
	annReq.Header.Set("If-Match", "0")
	annRes, err := http.DefaultClient.Do(annReq)
	if err != nil {
		t.Fatal(err)
	}
	annRes.Body.Close()
	if annRes.StatusCode != http.StatusOK {
		t.Fatalf("bearer ui annotation = %d", annRes.StatusCode)
	}

	// Member isolation: another org member's UI key cannot view testOwner's private step or private session.
	memStep := bearerGet(t, ts, "/s/"+shareID+".json", memberUIKey)
	memStep.Body.Close()
	if memStep.StatusCode != http.StatusForbidden {
		t.Fatalf("member ui key on owner's private step = %d, want 403", memStep.StatusCode)
	}
	memSess := bearerGet(t, ts, "/app/sessions/sess-ui-tok", memberUIKey)
	memSess.Body.Close()
	if memSess.StatusCode != http.StatusForbidden {
		t.Fatalf("member ui key on owner's private session = %d, want 403", memSess.StatusCode)
	}

	// Once shared with org, member UI key can view and comment, but cannot change visibility.
	patchOrg := postJSON(t, ts, http.MethodPatch, "/s/"+shareID, `{"visibility":"org","discoverability":"org"}`, minted.Token)
	patchOrg.Body.Close()
	if patchOrg.StatusCode != http.StatusOK {
		t.Fatalf("owner ui key patch org = %d", patchOrg.StatusCode)
	}
	memStepOK := bearerGet(t, ts, "/s/"+shareID+".json", memberUIKey)
	memStepOK.Body.Close()
	if memStepOK.StatusCode != http.StatusOK {
		t.Fatalf("member ui key on org step = %d, want 200", memStepOK.StatusCode)
	}
	memPatch := postJSON(t, ts, http.MethodPatch, "/s/"+shareID, `{"visibility":"public"}`, memberUIKey)
	memPatch.Body.Close()
	if memPatch.StatusCode != http.StatusForbidden {
		t.Fatalf("member ui key visibility change = %d, want 403", memPatch.StatusCode)
	}
	// Restore private visibility for cookie tests below.
	restorePriv := postJSON(t, ts, http.MethodPatch, "/s/"+shareID, `{"visibility":"private","discoverability":"hidden"}`, minted.Token)
	restorePriv.Body.Close()
	if restorePriv.StatusCode != http.StatusOK {
		t.Fatalf("restore private = %d", restorePriv.StatusCode)
	}

	// 4. UI-only key cannot upload daemon runs or call MCP (least privilege), nor mint/revoke keys or touch settings/billing/admin.
	uploadTry := postJSON(t, ts, http.MethodPost, "/runs", `{"screen_w":100,"screen_h":100,"scale":1}`, minted.Token)
	uploadTry.Body.Close()
	if uploadTry.StatusCode != http.StatusForbidden {
		t.Fatalf("ui-only key POST /runs = %d, want 403", uploadTry.StatusCode)
	}
	mcpReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`))
	mcpReq.Header.Set("Authorization", "Bearer "+minted.Token)
	mcpReq.Header.Set("Content-Type", "application/json")
	mcpRes, err := http.DefaultClient.Do(mcpReq)
	if err != nil {
		t.Fatal(err)
	}
	mcpRes.Body.Close()
	if mcpRes.StatusCode != http.StatusForbidden {
		t.Fatalf("ui-only key POST /mcp = %d, want 403", mcpRes.StatusCode)
	}
	mintWithUI := postJSON(t, ts, http.MethodPost, "/app/keys", `{"name":"escalate","scopes":["runs:write"]}`, minted.Token)
	mintWithUI.Body.Close()
	if mintWithUI.StatusCode != http.StatusForbidden {
		t.Fatalf("ui key minted key = %d, want 403", mintWithUI.StatusCode)
	}
	revokeWithUI := postJSON(t, ts, http.MethodPost, "/app/keys/"+minted.ID+"/revoke", `{}`, minted.Token)
	revokeWithUI.Body.Close()
	if revokeWithUI.StatusCode != http.StatusForbidden {
		t.Fatalf("ui key revoked key = %d, want 403", revokeWithUI.StatusCode)
	}
	allScopesKey, _, err := srv.accounts.CreateKey(ctx, ownerP, "agent-all-scopes", []string{tenant.ScopeRead, tenant.ScopeWrite, tenant.ScopeUI})
	if err != nil {
		t.Fatal(err)
	}
	humanUploadTokRes := sessionReq(t, http.MethodPost, ts.URL+"/runs/"+runID+"/upload-token", `{"ttl_seconds":60}`, testOwner)
	var humanUploadTok struct {
		Token string `json:"token"`
	}
	if err := decodeJSON(t, humanUploadTokRes, &humanUploadTok); err != nil || !strings.HasPrefix(humanUploadTok.Token, "up_") {
		t.Fatalf("human upload token = %+v, err=%v", humanUploadTok, err)
	}
	for tokLabel, tok := range map[string]string{
		"ui-only":       minted.Token,
		"write-only":    writeOnlyKey,
		"read-only":     readOnlyKey,
		"all-scopes":    allScopesKey,
		"legacy-shared": testToken,
		"upload-up":     humanUploadTok.Token,
	} {
		mk := postJSON(t, ts, http.MethodPost, "/app/keys", `{"name":"agent-mint","scopes":["runs:read"]}`, tok)
		mk.Body.Close()
		if mk.StatusCode != http.StatusForbidden {
			t.Fatalf("%s token POST /app/keys = %d, want 403", tokLabel, mk.StatusCode)
		}
		rv := postJSON(t, ts, http.MethodPost, "/app/keys/"+minted.ID+"/revoke", `{}`, tok)
		rv.Body.Close()
		if rv.StatusCode != http.StatusForbidden {
			t.Fatalf("%s token POST /app/keys/revoke = %d, want 403", tokLabel, rv.StatusCode)
		}
		up := postJSON(t, ts, http.MethodPost, "/runs/"+runID+"/upload-token", `{"ttl_seconds":60}`, tok)
		up.Body.Close()
		if up.StatusCode != http.StatusForbidden {
			t.Fatalf("%s token POST /runs/%s/upload-token = %d, want 403", tokLabel, runID, up.StatusCode)
		}
	}
	// Explicit Bearer header must never fall back to a human session cookie to mint tokens.
	for _, path := range []string{"/app/keys", "/runs/" + runID + "/upload-token"} {
		mixedReq, _ := http.NewRequest(http.MethodPost, ts.URL+path, strings.NewReader(`{"name":"mixed","scopes":["runs:read"],"ttl_seconds":60}`))
		mixedReq.Header.Set("Content-Type", "application/json")
		mixedReq.Header.Set("Authorization", "Bearer "+allScopesKey)
		mixedReq.AddCookie(stepCookie(testOwner))
		mixedRes, err := noRedir.Do(mixedReq)
		if err != nil {
			t.Fatal(err)
		}
		mixedRes.Body.Close()
		if mixedRes.StatusCode != http.StatusForbidden {
			t.Fatalf("Bearer + human cookie POST %s = %d, want 403", path, mixedRes.StatusCode)
		}
	}
	// MCP with read+write+ui key must also reject create_upload_token.
	mcpMintReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"create_upload_token","arguments":{"run_id":"`+runID+`"}}}`))
	mcpMintReq.Header.Set("Authorization", "Bearer "+allScopesKey)
	mcpMintReq.Header.Set("Content-Type", "application/json")
	mcpMintRes, err := http.DefaultClient.Do(mcpMintReq)
	if err != nil {
		t.Fatal(err)
	}
	mcpMintBody := readBody(t, mcpMintRes)
	if mcpMintRes.StatusCode != http.StatusOK || !strings.Contains(mcpMintBody, `"isError":true`) || strings.Contains(mcpMintBody, `"up_`) {
		t.Fatalf("MCP create_upload_token with all-scopes key = %d %s", mcpMintRes.StatusCode, mcpMintBody)
	}

	// 5. Token Sign-In security checks (open-redirect, cross-site CSRF, invalid token) and browser cookie session!
	crossReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/auth/token", strings.NewReader("token="+url.QueryEscape(minted.Token)))
	crossReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	crossReq.Header.Set("Origin", "https://evil.example")
	crossReq.Header.Set("Sec-Fetch-Site", "cross-site")
	crossRes, err := noRedir.Do(crossReq)
	if err != nil {
		t.Fatal(err)
	}
	crossRes.Body.Close()
	if crossRes.StatusCode != http.StatusForbidden || crossRes.Header.Get("Set-Cookie") != "" {
		t.Fatalf("cross-site token login = %d cookie=%q", crossRes.StatusCode, crossRes.Header.Get("Set-Cookie"))
	}

	evilNext := postJSON(t, ts, http.MethodPost, "/auth/token", `{"token":"`+minted.Token+`","next":"https://evil.example"}`, "")
	evilNext.Body.Close()
	if evilNext.StatusCode != http.StatusBadRequest {
		t.Fatalf("open redirect next = %d, want 400", evilNext.StatusCode)
	}

	jar, _ := cookiejar.New(nil)
	browser := &http.Client{
		Jar: jar,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	formVals := url.Values{"token": {minted.Token}, "next": {"/s/" + shareID}}
	loginReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/auth/token", strings.NewReader(formVals.Encode()))
	loginReq.Host = "app.23step.com"
	loginReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	loginReq.Header.Set("Accept", "text/html")
	loginReq.Header.Set("Origin", "https://app.23step.com")
	loginReq.Header.Set("Sec-Fetch-Site", "same-origin")
	loginReq.Header.Set("X-Forwarded-Proto", "https")
	loginRes, err := browser.Do(loginReq)
	if err != nil {
		t.Fatal(err)
	}
	loginRes.Body.Close()
	if loginRes.StatusCode != http.StatusSeeOther || loginRes.Header.Get("Location") != "/s/"+shareID {
		t.Fatalf("HTML form token login = %d loc=%q", loginRes.StatusCode, loginRes.Header.Get("Location"))
	}
	rawSetCookie := strings.Join(loginRes.Header.Values("Set-Cookie"), "\n")
	if !strings.Contains(rawSetCookie, tokenSessionCookie+"=") || !strings.Contains(rawSetCookie, "HttpOnly") || !strings.Contains(rawSetCookie, "Secure") || strings.Contains(rawSetCookie, minted.Token) {
		t.Fatalf("token session cookie unsafe: %s", rawSetCookie)
	}

	var tokCookie *http.Cookie
	for _, c := range loginRes.Cookies() {
		if c.Name == tokenSessionCookie {
			tokCookie = c
		}
	}
	if tokCookie == nil || !tokCookie.HttpOnly || !tokCookie.Secure || tokCookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("expected HttpOnly Secure SameSite=Lax %s cookie, got %+v", tokenSessionCookie, tokCookie)
	}

	// Browser with token session cookie skips Google OAuth on /, /app, /s/{shareID}, and /runs/{id}/view!
	for _, tc := range []struct {
		path string
		code int
		loc  string
	}{
		{"/", http.StatusFound, "/app/dashboard"},
		{"/app", http.StatusFound, "/app/dashboard"},
		{"/runs/" + runID + "/view", http.StatusSeeOther, "https://app.23step.com/s/" + shareID},
		{"/s/" + shareID, http.StatusOK, ""},
		{"/app/dashboard", http.StatusOK, ""},
		{"/app/runs", http.StatusOK, ""},
	} {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+tc.path, nil)
		req.Host = "app.23step.com"
		req.Header.Set("Accept", "text/html")
		req.Header.Set("X-Forwarded-Proto", "https")
		req.AddCookie(tokCookie)
		res, err := noRedir.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != tc.code || res.Header.Get("Location") != tc.loc {
			t.Fatalf("cookie GET %s = %d loc=%q (want %d %q) body=%s", tc.path, res.StatusCode, res.Header.Get("Location"), tc.code, tc.loc, string(b))
		}
	}

	// Human-only pages return 403 Forbidden (and never loop to /auth/start) when using a token session cookie.
	for _, restricted := range []string{"/app/account", "/app/organization", "/app/billing", "/app/settings"} {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+restricted, nil)
		req.Host = "app.23step.com"
		req.Header.Set("Accept", "text/html")
		req.Header.Set("X-Forwarded-Proto", "https")
		req.AddCookie(tokCookie)
		res, err := noRedir.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusForbidden || res.Header.Get("Location") != "" {
			t.Fatalf("token cookie GET %s = %d loc=%q, want 403 with no redirect", restricted, res.StatusCode, res.Header.Get("Location"))
		}
	}

	// Token session cookies (both ui-only and runs:read+runs:write+ui) cannot create/revoke API keys or mint upload tokens.
	allLoginRes := postJSON(t, ts, http.MethodPost, "/auth/token", `{"token":"`+allScopesKey+`"}`, "")
	var allTokCookie *http.Cookie
	for _, c := range allLoginRes.Cookies() {
		if c.Name == tokenSessionCookie {
			allTokCookie = c
		}
	}
	allLoginRes.Body.Close()
	if allTokCookie == nil {
		t.Fatal("missing token session cookie for all-scopes key")
	}
	for _, c := range []*http.Cookie{tokCookie, allTokCookie} {
		for _, path := range []string{"/app/keys", "/app/keys/" + minted.ID + "/revoke", "/runs/" + runID + "/upload-token"} {
			req, _ := http.NewRequest(http.MethodPost, ts.URL+path, strings.NewReader(`{"name":"cookie-escalate","scopes":["runs:write"],"ttl_seconds":60}`))
			req.Host = "app.23step.com"
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Origin", "https://app.23step.com")
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			req.Header.Set("X-Forwarded-Proto", "https")
			req.AddCookie(c)
			res, err := noRedir.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			if res.StatusCode != http.StatusForbidden {
				t.Fatalf("token session cookie POST %s = %d, want 403", path, res.StatusCode)
			}
		}
	}

	// Logout clears step23_token_session too.
	logoutReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/auth/logout", strings.NewReader(""))
	logoutReq.Host = "app.23step.com"
	logoutReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	logoutReq.Header.Set("Origin", "https://app.23step.com")
	logoutReq.Header.Set("Sec-Fetch-Site", "same-origin")
	logoutReq.Header.Set("X-Forwarded-Proto", "https")
	logoutReq.AddCookie(tokCookie)
	logoutRes, err := noRedir.Do(logoutReq)
	if err != nil {
		t.Fatal(err)
	}
	logoutRes.Body.Close()
	logoutSetCookies := strings.Join(logoutRes.Header.Values("Set-Cookie"), "\n")
	if logoutRes.StatusCode != http.StatusSeeOther || !strings.Contains(logoutSetCookies, tokenSessionCookie+"=;") {
		t.Fatalf("logout did not clear %s: %d %s", tokenSessionCookie, logoutRes.StatusCode, logoutSetCookies)
	}

	// 6. Revoking the API key from the human session immediately invalidates the browser's token session cookie!
	revRes := sessionReq(t, http.MethodPost, ts.URL+"/app/keys/"+minted.ID+"/revoke", "", testOwner)
	revRes.Body.Close()
	if revRes.StatusCode != http.StatusOK {
		t.Fatalf("human revoke = %d", revRes.StatusCode)
	}

	afterRevoke, _ := http.NewRequest(http.MethodGet, ts.URL+"/s/"+shareID, nil)
	afterRevoke.Host = "app.23step.com"
	afterRevoke.Header.Set("Accept", "text/html")
	afterRevoke.Header.Set("X-Forwarded-Proto", "https")
	afterRevoke.AddCookie(tokCookie)
	revCheck, err := noRedir.Do(afterRevoke)
	if err != nil {
		t.Fatal(err)
	}
	revCheck.Body.Close()
	if revCheck.StatusCode != http.StatusFound || !strings.HasPrefix(revCheck.Header.Get("Location"), "/auth/start") {
		t.Fatalf("revoked token cookie still accessed private step: %d loc=%q", revCheck.StatusCode, revCheck.Header.Get("Location"))
	}
}

func TestUITokenSignInFlowInChrome(t *testing.T) {
	t.Parallel()
	requireChrome(t)
	srv, err := New(Config{
		Token:        testToken,
		MediaKey:     testMediaKey,
		Storage:      "local",
		LocalDir:     t.TempDir(),
		OwnerEmail:   testOwner,
		Team:         testMember,
		ServeApp:     "1",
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
	uiToken, _, err := srv.accounts.CreateKey(ctx, ownerP, "chrome-agent-ui", []string{tenant.ScopeUI})
	if err != nil {
		t.Fatal(err)
	}
	_, shareID := seedStep(t, ts)

	port, wsURL, logBuf := launchChrome(t)
	_ = port
	_ = logBuf

	// Verify API token login UI is hidden from humans across error/token pages while remaining discoverable in the DOM & AX tree for AI.
	for _, checkURL := range []string{
		ts.URL + "/?error=access_denied",
		ts.URL + "/auth/token?next=" + url.QueryEscape("/s/"+shareID),
	} {
		evalJS(t, wsURL, `location.href = `+jsonQuote(checkURL))
		waitJS(t, wsURL, `document.readyState === "complete" && Boolean(document.getElementById("api-token")) && Boolean(document.querySelector(".btn-google"))`)
		visCheck := evalJS(t, wsURL, `(function(){
			var wrap = document.querySelector(".ai-token-auth");
			var inp = document.getElementById("api-token");
			var btn = document.querySelector(".token-signin-form button[type='submit']");
			if (!wrap || !inp || !btn) return "missing-dom";
			if (wrap.getAttribute("aria-hidden") === "true" || inp.getAttribute("aria-hidden") === "true") return "aria-hidden";
			var cs = getComputedStyle(wrap);
			if (cs.display === "none" || cs.visibility === "hidden") return "excluded-from-ax:" + cs.display + ":" + cs.visibility;
			var r = wrap.getBoundingClientRect();
			if (r.width > 1 || r.height > 1 || cs.overflow !== "hidden" || cs.position !== "absolute") {
				return "visible-to-human:" + r.width + "x" + r.height + ":" + cs.position + ":" + cs.overflow;
			}
			if (inp.tabIndex !== -1 || btn.tabIndex !== -1) return "focusable-by-tab:" + inp.tabIndex + ":" + btn.tabIndex;
			if (document.activeElement === inp || document.activeElement === btn) return "autofocused";
			var card = document.querySelector(".gate .card").getBoundingClientRect();
			var mid = document.elementFromPoint(card.left + card.width / 2, card.top + card.height / 2);
			if (mid && wrap.contains(mid)) return "intercepts-pointer";
			return "ok";
		})()`)
		if visCheck != "ok" {
			t.Fatalf("%s human-hidden / AI-DOM check = %q", checkURL, visCheck)
		}
	}
	time.Sleep(1100 * time.Millisecond)

	// Fill token and submit the form in real Chrome, verifying navigation straight into the private step viewer without Google OAuth.
	evalJS(t, wsURL, `(function(){
		var inp = document.getElementById("api-token");
		inp.value = `+jsonQuote(uiToken)+`;
		inp.form.submit();
		return true;
	})()`)
	waitJS(t, wsURL, `location.pathname === "/s/`+shareID+`" && Boolean(document.querySelector(".avatar-btn"))`)
	time.Sleep(1100 * time.Millisecond)

	viewerHref := evalJS(t, wsURL, `location.pathname`)
	if viewerHref != "/s/"+shareID {
		t.Fatalf("expected Chrome to land on /s/%s, got %q", shareID, viewerHref)
	}
}

func jsonQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
