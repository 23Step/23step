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

func TestUITokensRemovedAndStepBearerScopes(t *testing.T) {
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

	runID, shareID := seedStep(t, ts)
	if _, err := srv.accounts.SetStepPrompt(ctx, ownerP, tenant.PromptUpdate{
		RunID:     runID,
		SessionID: "sess-bearer-step",
		Prompt:    "Verify scoped Bearer access after ui token removal",
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Account UI omits the retired ui scope option, and POST /app/keys rejects it.
	accRes := sessionReq(t, http.MethodGet, ts.URL+"/app/account", "", testOwner)
	accBody := readBody(t, accRes)
	if accRes.StatusCode != http.StatusOK || strings.Contains(accBody, `value="ui"`) || strings.Contains(accBody, `runs:read ui`) {
		t.Fatalf("account page unexpectedly exposes retired ui scope: status=%d", accRes.StatusCode)
	}
	for _, body := range []string{
		`{"name":"bad-ui","scopes":["ui"]}`,
		`{"name":"bad-rw-ui","scopes":["runs:read","runs:write","ui"]}`,
		`{"name":"bad-root","scopes":["admin:root"]}`,
	} {
		res := sessionReq(t, http.MethodPost, ts.URL+"/app/keys", body, testOwner)
		res.Body.Close()
		if res.StatusCode != http.StatusBadRequest {
			t.Fatalf("POST /app/keys %s = %d, want 400", body, res.StatusCode)
		}
	}

	readKey, readInfo, err := srv.accounts.CreateKey(ctx, ownerP, "read-only", []string{tenant.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	writeKey, _, err := srv.accounts.CreateKey(ctx, ownerP, "write-only", []string{tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	rwKey, _, err := srv.accounts.CreateKey(ctx, ownerP, "rw-key", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	memberReadKey, _, err := srv.accounts.CreateKey(ctx, memberP, "member-read", []string{tenant.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	memberRWKey, _, err := srv.accounts.CreateKey(ctx, memberP, "member-rw", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	// Pre-existing DB rows written before ui scope removal:
	legacyUIOnlyKey, _, err := srv.accounts.CreateKey(ctx, ownerP, "legacy-ui-only", []string{"ui"})
	if err != nil {
		t.Fatal(err)
	}
	legacyRWUIKey, _, err := srv.accounts.CreateKey(ctx, ownerP, "legacy-rw-ui", []string{tenant.ScopeRead, tenant.ScopeWrite, "ui"})
	if err != nil {
		t.Fatal(err)
	}

	// 2. /auth/token is gone and sign-in pages emit no hidden API token form.
	noRedir := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	getTokRes, err := noRedir.Get(ts.URL + "/auth/token")
	if err != nil {
		t.Fatal(err)
	}
	getTokRes.Body.Close()
	if getTokRes.StatusCode == http.StatusOK {
		t.Fatalf("GET /auth/token = %d, want non-200", getTokRes.StatusCode)
	}
	postTokRes := postJSON(t, ts, http.MethodPost, "/auth/token", `{"token":"`+rwKey+`"}`, "")
	postTokRes.Body.Close()
	if postTokRes.StatusCode == http.StatusOK || postTokRes.Header.Get("Set-Cookie") != "" {
		t.Fatalf("POST /auth/token = %d set-cookie=%q, want rejected with no cookie", postTokRes.StatusCode, postTokRes.Header.Get("Set-Cookie"))
	}

	for _, pageURL := range []string{
		ts.URL + "/?error=access_denied",
		ts.URL + "/s/" + shareID,
	} {
		req, _ := http.NewRequest(http.MethodGet, pageURL, nil)
		req.Header.Set("Accept", "text/html")
		res, err := noRedir.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body := readBody(t, res)
		if strings.Contains(body, "ai-token-auth") || strings.Contains(body, "token-signin-form") || strings.Contains(body, "/auth/token") || strings.Contains(body, `id="api-token"`) {
			t.Fatalf("sign-in page %s still emits removed token form", pageURL)
		}
	}

	// 3. Stale step23_token_session cookie is ignored completely.
	staleCookie := &http.Cookie{Name: "step23_token_session", Value: "forged-or-stale-value"}
	for _, path := range []string{"/app/dashboard", "/s/" + shareID} {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+path, nil)
		req.Host = "app.23step.com"
		req.Header.Set("Accept", "text/html")
		req.Header.Set("X-Forwarded-Proto", "https")
		req.AddCookie(staleCookie)
		res, err := noRedir.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode == http.StatusOK {
			t.Fatalf("stale step23_token_session cookie opened %s with 200", path)
		}
	}

	// 4. Legacy ui-only key is rejected everywhere; legacy rw+ui key retains runs:read + runs:write without ui.
	uiOnlyRes := bearerGet(t, ts, "/auth/me", legacyUIOnlyKey)
	uiOnlyRes.Body.Close()
	if uiOnlyRes.StatusCode != http.StatusUnauthorized {
		t.Fatalf("legacy ui-only key /auth/me = %d, want 401", uiOnlyRes.StatusCode)
	}
	legacyMeRes := bearerGet(t, ts, "/auth/me", legacyRWUIKey)
	legacyMeBody := readBody(t, legacyMeRes)
	if legacyMeRes.StatusCode != http.StatusOK || strings.Contains(legacyMeBody, `"ui"`) {
		t.Fatalf("legacy rw+ui key /auth/me = %d %s", legacyMeRes.StatusCode, legacyMeBody)
	}

	// 5. HTML viewer routes (/s/{shareID}, /app/runs/{id}) remain session-only for private steps.
	for _, tok := range []string{readKey, writeKey, rwKey, legacyRWUIKey} {
		htmlReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/s/"+shareID, nil)
		htmlReq.Header.Set("Accept", "text/html")
		htmlReq.Header.Set("Authorization", "Bearer "+tok)
		htmlRes, err := noRedir.Do(htmlReq)
		if err != nil {
			t.Fatal(err)
		}
		htmlRes.Body.Close()
		if htmlRes.StatusCode == http.StatusOK {
			t.Fatalf("Bearer key opened private HTML /s/%s", shareID)
		}

		openReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/runs/"+runID, nil)
		openReq.Header.Set("Authorization", "Bearer "+tok)
		openRes, err := noRedir.Do(openReq)
		if err != nil {
			t.Fatal(err)
		}
		openRes.Body.Close()
		if openRes.StatusCode != http.StatusForbidden {
			t.Fatalf("Bearer key GET /app/runs/%s = %d, want 403", runID, openRes.StatusCode)
		}
	}

	// 6. Non-HTML /s/{shareID} API routes honor runs:read for reads and runs:write for writes/visibility.
	for _, path := range []string{
		"/s/" + shareID + ".json",
		"/s/" + shareID + ".md",
		"/s/" + shareID + "/frames/1",
		"/s/" + shareID + "/thumb/1",
		"/runs/" + runID + "/thumb/1",
		"/runs/" + runID + "/frames/1",
	} {
		res := bearerGet(t, ts, path, readKey)
		body := readBody(t, res)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("runs:read GET %s = %d: %s", path, res.StatusCode, body)
		}
		wRes := bearerGet(t, ts, path, writeKey)
		wRes.Body.Close()
		if wRes.StatusCode != http.StatusForbidden {
			t.Fatalf("runs:write-only GET %s = %d, want 403", path, wRes.StatusCode)
		}
	}

	// Legacy shared token (no owner email) still cannot open private /s/{shareID}.json.
	legStep := bearerGet(t, ts, "/s/"+shareID+".json", testToken)
	legStep.Body.Close()
	if legStep.StatusCode != http.StatusUnauthorized {
		t.Fatalf("legacy shared token GET private /s/%s.json = %d, want 401", shareID, legStep.StatusCode)
	}

	// runs:read cannot comment, annotate, or patch visibility/retention.
	roComment := postJSON(t, ts, http.MethodPost, "/s/"+shareID+"/comments", `{"text":"denied"}`, readKey)
	roComment.Body.Close()
	if roComment.StatusCode != http.StatusForbidden {
		t.Fatalf("runs:read POST comment = %d, want 403", roComment.StatusCode)
	}
	roPatch := postJSON(t, ts, http.MethodPatch, "/s/"+shareID, `{"visibility":"org"}`, readKey)
	roPatch.Body.Close()
	if roPatch.StatusCode != http.StatusForbidden {
		t.Fatalf("runs:read PATCH visibility = %d, want 403", roPatch.StatusCode)
	}
	roRet := postJSON(t, ts, http.MethodPatch, "/s/"+shareID, `{"retention_mode":"days","retention_days":7}`, readKey)
	roRet.Body.Close()
	if roRet.StatusCode != http.StatusForbidden {
		t.Fatalf("runs:read PATCH retention = %d, want 403", roRet.StatusCode)
	}

	// runs:write CAN comment, annotate, and PATCH own step visibility.
	cmtRes := postJSON(t, ts, http.MethodPost, "/s/"+shareID+"/comments", `{"text":"verified by rw key"}`, writeKey)
	cmtBody := readBody(t, cmtRes)
	if cmtRes.StatusCode != http.StatusOK || !strings.Contains(cmtBody, "verified by rw key") {
		t.Fatalf("runs:write POST comment = %d %s", cmtRes.StatusCode, cmtBody)
	}
	annReq, _ := http.NewRequest(http.MethodPut, ts.URL+"/s/"+shareID+"/frames/1/annotations", strings.NewReader(`{"seq":1,"strokes":[],"notes":[{"id":"pinrw0001","text":"agent pin","x":0.25,"y":0.5}]}`))
	annReq.Header.Set("Authorization", "Bearer "+rwKey)
	annReq.Header.Set("Content-Type", "application/json")
	annReq.Header.Set("If-Match", "0")
	annRes, err := http.DefaultClient.Do(annReq)
	if err != nil {
		t.Fatal(err)
	}
	annRes.Body.Close()
	if annRes.StatusCode != http.StatusOK {
		t.Fatalf("rw key PUT annotation = %d", annRes.StatusCode)
	}

	// 7. Member isolation: another org member cannot read private step or change visibility of org step.
	memPriv := bearerGet(t, ts, "/s/"+shareID+".json", memberReadKey)
	memPriv.Body.Close()
	if memPriv.StatusCode != http.StatusForbidden {
		t.Fatalf("member runs:read on private step = %d, want 403", memPriv.StatusCode)
	}
	memPrivCmt := postJSON(t, ts, http.MethodPost, "/s/"+shareID+"/comments", `{"text":"sneak"}`, memberRWKey)
	memPrivCmt.Body.Close()
	if memPrivCmt.StatusCode != http.StatusForbidden {
		t.Fatalf("member runs:write on private step comment = %d, want 403", memPrivCmt.StatusCode)
	}

	patchOrg := postJSON(t, ts, http.MethodPatch, "/s/"+shareID, `{"visibility":"org","discoverability":"org"}`, rwKey)
	patchOrg.Body.Close()
	if patchOrg.StatusCode != http.StatusOK {
		t.Fatalf("owner rw key PATCH org = %d", patchOrg.StatusCode)
	}
	memOrg := bearerGet(t, ts, "/s/"+shareID+".json", memberReadKey)
	memOrg.Body.Close()
	if memOrg.StatusCode != http.StatusOK {
		t.Fatalf("member runs:read on org step = %d, want 200", memOrg.StatusCode)
	}
	memPatch := postJSON(t, ts, http.MethodPatch, "/s/"+shareID, `{"visibility":"public"}`, memberRWKey)
	memPatch.Body.Close()
	if memPatch.StatusCode != http.StatusForbidden {
		t.Fatalf("member rw key PATCH visibility = %d, want 403", memPatch.StatusCode)
	}

	// 8. Bearer tokens still cannot mint/revoke API keys or create upload tokens (even with human cookie or over MCP).
	humanUploadTokRes := sessionReq(t, http.MethodPost, ts.URL+"/runs/"+runID+"/upload-token", `{"ttl_seconds":60}`, testOwner)
	var humanUploadTok struct {
		Token string `json:"token"`
	}
	if err := decodeJSON(t, humanUploadTokRes, &humanUploadTok); err != nil || !strings.HasPrefix(humanUploadTok.Token, "up_") {
		t.Fatalf("human upload token = %+v, err=%v", humanUploadTok, err)
	}
	for tokLabel, tok := range map[string]string{
		"write-only":    writeKey,
		"read-only":     readKey,
		"rw":            rwKey,
		"legacy-rw-ui":  legacyRWUIKey,
		"legacy-shared": testToken,
		"upload-up":     humanUploadTok.Token,
	} {
		mk := postJSON(t, ts, http.MethodPost, "/app/keys", `{"name":"agent-mint","scopes":["runs:read"]}`, tok)
		mk.Body.Close()
		if mk.StatusCode != http.StatusForbidden {
			t.Fatalf("%s token POST /app/keys = %d, want 403", tokLabel, mk.StatusCode)
		}
		rv := postJSON(t, ts, http.MethodPost, "/app/keys/"+readInfo.ID+"/revoke", `{}`, tok)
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
	for _, path := range []string{"/app/keys", "/runs/" + runID + "/upload-token"} {
		mixedReq, _ := http.NewRequest(http.MethodPost, ts.URL+path, strings.NewReader(`{"name":"mixed","scopes":["runs:read"],"ttl_seconds":60}`))
		mixedReq.Header.Set("Content-Type", "application/json")
		mixedReq.Header.Set("Authorization", "Bearer "+rwKey)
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
	mcpMintReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"create_upload_token","arguments":{"run_id":"`+runID+`"}}}`))
	mcpMintReq.Header.Set("Authorization", "Bearer "+rwKey)
	mcpMintReq.Header.Set("Content-Type", "application/json")
	mcpMintRes, err := http.DefaultClient.Do(mcpMintReq)
	if err != nil {
		t.Fatal(err)
	}
	mcpMintBody := readBody(t, mcpMintRes)
	if mcpMintRes.StatusCode != http.StatusOK || !strings.Contains(mcpMintBody, `"isError":true`) || strings.Contains(mcpMintBody, `"up_`) {
		t.Fatalf("MCP create_upload_token with rw key = %d %s", mcpMintRes.StatusCode, mcpMintBody)
	}
}

func jsonQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
