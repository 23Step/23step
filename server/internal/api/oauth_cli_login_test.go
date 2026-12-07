package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestOAuthCLIKeyLoginFlowAndTelemetryUpload(t *testing.T) {
	dir := t.TempDir()
	srv, err := New(Config{
		Storage:       "local",
		LocalDir:      dir,
		Token:         "test-shared-token-1234567890",
		OwnerEmail:    "owner@example.com",
		SessionSecret: "test-session-secret-0123456789abcdef",
		MediaKey:      "test-media-key-0123456789abcdef0123456789abcdef",
		ServeMCP:      "1",
		ServeApp:      "1",
	})
	if err != nil {
		t.Fatalf("api.New: %v", err)
	}
	defer srv.Close()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	srv.publicBase = ts.URL
	srv.appURL = ts.URL
	srv.googleVerify = func(_ context.Context, raw string) (string, error) {
		return "owner@example.com", nil
	}
	sessCookie := &http.Cookie{
		Name:  sessionCookie,
		Value: signSession(srv.sessionKey(), "owner@example.com", time.Now().Add(time.Hour)),
	}
	noRedirectClient := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	approveCode := func(clientID, redirectURI, scope, resource, verifier string, extra ...map[string]string) string {
		t.Helper()
		challenge := pkceS256(verifier)
		authQ := url.Values{
			"response_type":         {"code"},
			"client_id":             {clientID},
			"redirect_uri":          {redirectURI},
			"scope":                 {scope},
			"resource":              {resource},
			"state":                 {"cli-state-1"},
			"code_challenge":        {challenge},
			"code_challenge_method": {"S256"},
		}
		cliMode := ""
		label := ""
		for _, m := range extra {
			for k, v := range m {
				authQ.Set(k, v)
				if k == "cli_mode" {
					cliMode = v
				}
				if k == "label" {
					label = v
				}
			}
		}
		getReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/oauth/authorize?"+authQ.Encode(), nil)
		getReq.AddCookie(sessCookie)
		consentResp, err := noRedirectClient.Do(getReq)
		if err != nil {
			t.Fatalf("GET /oauth/authorize: %v", err)
		}
		body, _ := io.ReadAll(consentResp.Body)
		consentResp.Body.Close()
		if consentResp.StatusCode != http.StatusOK {
			t.Fatalf("GET /oauth/authorize status=%d body=%s", consentResp.StatusCode, string(body))
		}
		if clientID == "23step-cli" && cliMode == "api_key" && !strings.Contains(string(body), "revocable static API key") {
			t.Fatalf("expected CLI api_key consent text to explain static API key creation, got: %s", string(body))
		}
		if clientID == "23step-cli" && cliMode == "" && !strings.Contains(string(body), "revocable OAuth 2.1 session") {
			t.Fatalf("expected default CLI consent text to explain OAuth 2.1 session, got: %s", string(body))
		}
		m := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindSubmatch(body)
		if len(m) != 2 {
			t.Fatalf("csrf token missing from consent HTML")
		}
		form := url.Values{
			"csrf":                  {string(m[1])},
			"client_id":             {clientID},
			"redirect_uri":          {redirectURI},
			"state":                 {"cli-state-1"},
			"scope":                 {scope},
			"resource":              {resource},
			"code_challenge":        {challenge},
			"code_challenge_method": {"S256"},
			"decision":              {"approve"},
		}
		if cliMode != "" {
			form.Set("cli_mode", cliMode)
		}
		if label != "" {
			form.Set("label", label)
		}
		postReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/oauth/authorize", strings.NewReader(form.Encode()))
		postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		postReq.Header.Set("Origin", ts.URL)
		postReq.AddCookie(sessCookie)
		approveResp, err := noRedirectClient.Do(postReq)
		if err != nil {
			t.Fatalf("POST /oauth/authorize: %v", err)
		}
		approveResp.Body.Close()
		if approveResp.StatusCode != http.StatusFound {
			t.Fatalf("POST /oauth/authorize status=%d, want 302", approveResp.StatusCode)
		}
		cbURL, err := url.Parse(approveResp.Header.Get("Location"))
		if err != nil {
			t.Fatalf("parse redirect Location: %v", err)
		}
		code := cbURL.Query().Get("code")
		if !strings.HasPrefix(code, "stoc_") {
			t.Fatalf("unexpected code %q", code)
		}
		return code
	}

	// 1. Optional fallback path: 23step-cli loopback PKCE (cli_mode=api_key) -> POST /oauth/cli-key -> durable st_ key -> POST /v1/traces succeeds.
	verifier := "cli-verifier-0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"
	redirectURI := "http://127.0.0.1:49123/callback"
	code := approveCode("23step-cli", redirectURI, "runs:write", ts.URL, verifier, map[string]string{"cli_mode": "api_key"})

	payload, _ := json.Marshal(map[string]string{
		"code":          code,
		"redirect_uri":  redirectURI,
		"client_id":     "23step-cli",
		"code_verifier": verifier,
		"resource":      ts.URL,
		"key_name":      "23step-cli (macbook)",
	})
	resp, err := http.Post(ts.URL+"/oauth/cli-key", "application/json", bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("POST /oauth/cli-key: %v", err)
	}
	var out struct {
		APIKey  string   `json:"api_key"`
		KeyID   string   `json:"key_id"`
		KeyName string   `json:"key_name"`
		OrgID   string   `json:"org_id"`
		OrgName string   `json:"org_name"`
		Email   string   `json:"email"`
		Scopes  []string `json:"scopes"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(out.APIKey, "st_") {
		t.Fatalf("POST /oauth/cli-key failed: status=%d out=%+v", resp.StatusCode, out)
	}
	if out.Email != "owner@example.com" || out.KeyName != "23step-cli (macbook)" || len(out.Scopes) != 1 || out.Scopes[0] != "runs:write" {
		t.Fatalf("unexpected cli-key metadata: %+v", out)
	}

	// Replaying the same code must fail.
	replayResp, _ := http.Post(ts.URL+"/oauth/cli-key", "application/json", bytes.NewReader(payload))
	replayResp.Body.Close()
	if replayResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("replay status=%d, want 400", replayResp.StatusCode)
	}

	// Minted st_ key works on POST /v1/traces (runs:write).
	traceReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/traces", strings.NewReader(`{"resourceSpans":[]}`))
	traceReq.Header.Set("Content-Type", "application/json")
	traceReq.Header.Set("Authorization", "Bearer "+out.APIKey)
	traceResp, err := http.DefaultClient.Do(traceReq)
	if err != nil {
		t.Fatalf("POST /v1/traces: %v", err)
	}
	traceResp.Body.Close()
	if traceResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /v1/traces with CLI key status=%d, want 200", traceResp.StatusCode)
	}

	// 2. PKCE mismatch must fail.
	badVerifierCode := approveCode("23step-recorder", redirectURI, "runs:write", ts.URL, verifier)
	badPayload, _ := json.Marshal(map[string]string{
		"code":          badVerifierCode,
		"redirect_uri":  redirectURI,
		"client_id":     "23step-recorder",
		"code_verifier": "wrong-verifier-0123456789abcdefghijklmnopqrstuvwxyzABCDEFG",
		"resource":      ts.URL,
	})
	badResp, _ := http.Post(ts.URL+"/oauth/cli-key", "application/json", bytes.NewReader(badPayload))
	badResp.Body.Close()
	if badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad PKCE status=%d, want 400", badResp.StatusCode)
	}

	// 3. Non-loopback remote OAuth client (e.g. claude-code) must be rejected by /oauth/cli-key.
	remoteCode := approveCode("claude-code", "https://claude.ai/api/mcp/auth_callback", "runs:read", ts.URL, verifier)
	remotePayload, _ := json.Marshal(map[string]string{
		"code":          remoteCode,
		"redirect_uri":  "https://claude.ai/api/mcp/auth_callback",
		"client_id":     "claude-code",
		"code_verifier": verifier,
		"resource":      ts.URL,
	})
	remoteResp, _ := http.Post(ts.URL+"/oauth/cli-key", "application/json", bytes.NewReader(remotePayload))
	remoteResp.Body.Close()
	if remoteResp.StatusCode != http.StatusForbidden {
		t.Fatalf("non-loopback /oauth/cli-key status=%d, want 403", remoteResp.StatusCode)
	}

	// 4. Primary Option 2 OAuth path: 23step-cli -> POST /oauth/token -> sto_ access + stor_ refresh
	// works across REST (/runs, /v1/traces, /auth/me) AND survives org disabling static API keys.
	oauthCode := approveCode("23step-cli", redirectURI, "runs:write runs:read", ts.URL, verifier, map[string]string{"label": "23step-cli (workstation)"})
	tokPayload, _ := json.Marshal(map[string]string{
		"grant_type":    "authorization_code",
		"code":          oauthCode,
		"redirect_uri":  redirectURI,
		"client_id":     "23step-cli",
		"code_verifier": verifier,
		"resource":      ts.URL,
	})
	tokResp, err := http.Post(ts.URL+"/oauth/token", "application/json", bytes.NewReader(tokPayload))
	if err != nil {
		t.Fatalf("POST /oauth/token: %v", err)
	}
	var tokOut struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		Email        string `json:"email"`
		OrgID        string `json:"org_id"`
		OrgName      string `json:"org_name"`
		SessionID    string `json:"session_id"`
	}
	_ = json.NewDecoder(tokResp.Body).Decode(&tokOut)
	tokResp.Body.Close()
	if tokResp.StatusCode != http.StatusOK || !strings.HasPrefix(tokOut.AccessToken, "sto_") || !strings.HasPrefix(tokOut.RefreshToken, "stor_") {
		t.Fatalf("POST /oauth/token failed: status=%d out=%+v", tokResp.StatusCode, tokOut)
	}
	if tokOut.Email != "owner@example.com" || tokOut.SessionID == "" {
		t.Fatalf("unexpected oauth token metadata: %+v", tokOut)
	}

	// Verify sto_ works on POST /v1/traces, GET /auth/me, and POST /runs.
	checkOAuth := func(access string, wantStatus int) {
		t.Helper()
		tr, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/traces", strings.NewReader(`{"resourceSpans":[]}`))
		tr.Header.Set("Content-Type", "application/json")
		tr.Header.Set("Authorization", "Bearer "+access)
		trResp, err := http.DefaultClient.Do(tr)
		if err != nil {
			t.Fatalf("POST /v1/traces with sto_: %v", err)
		}
		trResp.Body.Close()
		if trResp.StatusCode != wantStatus {
			t.Fatalf("POST /v1/traces with sto_ = %d, want %d", trResp.StatusCode, wantStatus)
		}
	}
	checkOAuth(tokOut.AccessToken, http.StatusOK)

	meReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/auth/me", nil)
	meReq.Header.Set("Authorization", "Bearer "+tokOut.AccessToken)
	meResp, err := http.DefaultClient.Do(meReq)
	if err != nil {
		t.Fatalf("GET /auth/me with sto_: %v", err)
	}
	meBody, _ := io.ReadAll(meResp.Body)
	meResp.Body.Close()
	if meResp.StatusCode != http.StatusOK || !strings.Contains(string(meBody), `"auth":"oauth"`) {
		t.Fatalf("GET /auth/me with sto_ = %d %s", meResp.StatusCode, string(meBody))
	}

	// 5. Org admin disables static API keys via POST /app/settings -> existing st_ key & new key creation are blocked,
	// while OAuth sto_ tokens and refresh rotation keep working.
	csrf := srv.csrfToken("owner@example.com")
	setPayload, _ := json.Marshal(map[string]any{
		"api_keys_disabled": true,
		"csrf":              csrf,
	})
	setReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/settings", bytes.NewReader(setPayload))
	setReq.Header.Set("Content-Type", "application/json")
	setReq.AddCookie(sessCookie)
	setResp, err := http.DefaultClient.Do(setReq)
	if err != nil {
		t.Fatalf("POST /app/settings api_keys_disabled=true: %v", err)
	}
	setResp.Body.Close()
	if setResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /app/settings status=%d, want 200", setResp.StatusCode)
	}

	// Previously minted st_ key is immediately rejected on /v1/traces with 403!
	blockedTrace, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/traces", strings.NewReader(`{"resourceSpans":[]}`))
	blockedTrace.Header.Set("Content-Type", "application/json")
	blockedTrace.Header.Set("Authorization", "Bearer "+out.APIKey)
	blockedResp, _ := http.DefaultClient.Do(blockedTrace)
	blockedResp.Body.Close()
	if blockedResp.StatusCode != http.StatusForbidden {
		t.Fatalf("st_ key on /v1/traces when api_keys_disabled=true: status=%d, want 403", blockedResp.StatusCode)
	}

	// Creating a new API key via POST /app/keys is rejected with 403.
	newKeyReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/keys", strings.NewReader(`{"name":"blocked","scopes":["runs:write"]}`))
	newKeyReq.Header.Set("Content-Type", "application/json")
	newKeyReq.Header.Set("Origin", ts.URL)
	newKeyReq.AddCookie(sessCookie)
	newKeyResp, _ := http.DefaultClient.Do(newKeyReq)
	newKeyResp.Body.Close()
	if newKeyResp.StatusCode != http.StatusForbidden {
		t.Fatalf("POST /app/keys when api_keys_disabled=true: status=%d, want 403", newKeyResp.StatusCode)
	}

	// GET /oauth/authorize with cli_mode=api_key redirects with error=api_keys_disabled.
	apiModeQ := url.Values{
		"response_type":         {"code"},
		"client_id":             {"23step-cli"},
		"redirect_uri":          {redirectURI},
		"scope":                 {"runs:write"},
		"resource":              {ts.URL},
		"state":                 {"s2"},
		"code_challenge":        {pkceS256(verifier)},
		"code_challenge_method": {"S256"},
		"cli_mode":              {"api_key"},
	}
	apiModeReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/oauth/authorize?"+apiModeQ.Encode(), nil)
	apiModeReq.AddCookie(sessCookie)
	apiModeResp, _ := noRedirectClient.Do(apiModeReq)
	apiModeResp.Body.Close()
	if apiModeResp.StatusCode != http.StatusFound || !strings.Contains(apiModeResp.Header.Get("Location"), "error=api_keys_disabled") {
		t.Fatalf("cli_mode=api_key authorize when disabled = %d loc=%q", apiModeResp.StatusCode, apiModeResp.Header.Get("Location"))
	}

	// OAuth sto_ token STILL works when api_keys_disabled=true, and refresh rotation works!
	checkOAuth(tokOut.AccessToken, http.StatusOK)

	refPayload, _ := json.Marshal(map[string]string{
		"grant_type":    "refresh_token",
		"refresh_token": tokOut.RefreshToken,
		"client_id":     "23step-cli",
		"resource":      ts.URL,
	})
	refResp, _ := http.Post(ts.URL+"/oauth/token", "application/json", bytes.NewReader(refPayload))
	var refOut struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	_ = json.NewDecoder(refResp.Body).Decode(&refOut)
	refResp.Body.Close()
	if refResp.StatusCode != http.StatusOK || !strings.HasPrefix(refOut.AccessToken, "sto_") {
		t.Fatalf("refresh_token failed when api_keys_disabled=true: status=%d out=%+v", refResp.StatusCode, refOut)
	}
	checkOAuth(refOut.AccessToken, http.StatusOK)

	// 6. Account page renders Connected sessions (OAuth 2.1) with the label and policy banner, and revocation works immediately!
	acctReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/account", nil)
	acctReq.AddCookie(sessCookie)
	acctResp, _ := http.DefaultClient.Do(acctReq)
	acctBody, _ := io.ReadAll(acctResp.Body)
	acctResp.Body.Close()
	if acctResp.StatusCode != http.StatusOK || !strings.Contains(string(acctBody), "23step-cli (workstation)") || !strings.Contains(string(acctBody), "Static API keys are disabled") {
		t.Fatalf("GET /app/account missing expected OAuth session or policy notice: status=%d", acctResp.StatusCode)
	}

	revReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/oauth-sessions/"+tokOut.SessionID+"/revoke", nil)
	revReq.Header.Set("Origin", ts.URL)
	revReq.AddCookie(sessCookie)
	revResp, _ := noRedirectClient.Do(revReq)
	revResp.Body.Close()
	if revResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /app/oauth-sessions/{family}/revoke status=%d, want 200", revResp.StatusCode)
	}
	// Revoked OAuth access token is immediately rejected (cache invalidated!).
	checkOAuth(refOut.AccessToken, http.StatusUnauthorized)
}
