package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

func pkceS256(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func TestMCPOAuth21FullFlowDCRAndRefreshReuse(t *testing.T) {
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

	// 1. Unauthenticated POST /mcp returns 401 with WWW-Authenticate resource_metadata.
	unauthReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`))
	unauthReq.Header.Set("Content-Type", "application/json")
	unauthResp, err := http.DefaultClient.Do(unauthReq)
	if err != nil {
		t.Fatalf("unauth POST /mcp: %v", err)
	}
	unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauth POST /mcp status = %d, want 401", unauthResp.StatusCode)
	}
	wwwAuth := unauthResp.Header.Get("WWW-Authenticate")
	if !strings.Contains(wwwAuth, `resource_metadata="`+ts.URL+`/.well-known/oauth-protected-resource/mcp"`) {
		t.Fatalf("unexpected WWW-Authenticate: %q", wwwAuth)
	}

	// 2. Protected Resource Metadata (RFC 9728) at root and /mcp suffix.
	for _, tc := range []struct {
		path         string
		wantResource string
	}{
		{"/.well-known/oauth-protected-resource", ts.URL},
		{"/.well-known/oauth-protected-resource/mcp", ts.URL + "/mcp"},
	} {
		resp, err := http.Get(ts.URL + tc.path)
		if err != nil {
			t.Fatalf("GET %s: %v", tc.path, err)
		}
		var prm struct {
			Resource             string   `json:"resource"`
			AuthorizationServers []string `json:"authorization_servers"`
			ScopesSupported      []string `json:"scopes_supported"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&prm); err != nil {
			resp.Body.Close()
			t.Fatalf("decode %s: %v", tc.path, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status = %d", tc.path, resp.StatusCode)
		}
		if prm.Resource != tc.wantResource {
			t.Fatalf("GET %s resource = %q, want %q", tc.path, prm.Resource, tc.wantResource)
		}
		if len(prm.AuthorizationServers) != 1 || prm.AuthorizationServers[0] != ts.URL {
			t.Fatalf("GET %s authorization_servers = %v, want [%s]", tc.path, prm.AuthorizationServers, ts.URL)
		}
	}

	// Verify static Antigravity clients allow both local (/oauth-callback) and Remote Agents (/oauth/callback) URIs.
	for _, clientID := range []string{"antigravity", "23step-antigravity"} {
		c, err := srv.resolveOAuthClient(context.Background(), clientID)
		if err != nil {
			t.Fatalf("resolveOAuthClient(%q): %v", clientID, err)
		}
		for _, uri := range []string{
			"https://antigravity.google/oauth-callback",
			"https://antigravity.google/oauth/callback",
			"https://antigravity.google.com/oauth/callback",
		} {
			if !clientAllowsRedirectURI(c, uri) {
				t.Fatalf("static client %q rejected redirect URI %q", clientID, uri)
			}
		}
	}

	// 3. Authorization Server Metadata (RFC 8414).
	asResp, err := http.Get(ts.URL + "/.well-known/oauth-authorization-server")
	if err != nil {
		t.Fatalf("GET AS metadata: %v", err)
	}
	var asMeta map[string]any
	_ = json.NewDecoder(asResp.Body).Decode(&asMeta)
	asResp.Body.Close()
	if asMeta["issuer"] != ts.URL || asMeta["token_endpoint"] != ts.URL+"/oauth/token" || asMeta["client_id_metadata_document_supported"] != true {
		t.Fatalf("unexpected AS metadata: %+v", asMeta)
	}

	// 4. Constrained DCR: reject evil external redirect URI, allow loopback + Antigravity callbacks.
	badDCR, _ := http.Post(ts.URL+"/oauth/register", "application/json", strings.NewReader(`{"client_name":"Evil","redirect_uris":["https://evil.example/cb"]}`))
	badDCR.Body.Close()
	if badDCR.StatusCode != http.StatusBadRequest {
		t.Fatalf("evil DCR status = %d, want 400", badDCR.StatusCode)
	}

	dcrResp, err := http.Post(ts.URL+"/oauth/register", "application/json", strings.NewReader(`{
		"client_name": "Antigravity Test",
		"redirect_uris": ["http://127.0.0.1:43123/callback", "https://antigravity.google/oauth-callback", "https://antigravity.google.com/oauth/callback"]
	}`))
	if err != nil {
		t.Fatalf("DCR: %v", err)
	}
	var reg struct {
		ClientID string `json:"client_id"`
	}
	_ = json.NewDecoder(dcrResp.Body).Decode(&reg)
	dcrResp.Body.Close()
	if dcrResp.StatusCode != http.StatusCreated || !strings.HasPrefix(reg.ClientID, "stcli_") {
		t.Fatalf("DCR failed: status=%d client_id=%q", dcrResp.StatusCode, reg.ClientID)
	}

	// 5. Authorize flow with signed-in browser session cookie + PKCE S256.
	verifier := "abcdefghijklmnopqrstuvwxyz0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	challenge := pkceS256(verifier)
	redirectURI := "http://127.0.0.1:43123/callback"
	authQ := url.Values{
		"response_type":         {"code"},
		"client_id":             {reg.ClientID},
		"redirect_uri":          {redirectURI},
		"scope":                 {"runs:read plugins:read"},
		"resource":              {ts.URL + "/mcp"},
		"state":                 {"xyz-state-123"},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
	}

	// Sign in owner@example.com via session cookie helper.
	srv.googleVerify = func(_ context.Context, raw string) (string, error) {
		return "owner@example.com", nil
	}
	sessCookie := &http.Cookie{Name: sessionCookie, Value: signSession(srv.sessionKey(), "owner@example.com", time.Now().Add(time.Hour))}

	noRedirectClient := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	getAuthReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/oauth/authorize?"+authQ.Encode(), nil)
	getAuthReq.AddCookie(sessCookie)
	consentResp, err := noRedirectClient.Do(getAuthReq)
	if err != nil {
		t.Fatalf("GET /oauth/authorize: %v", err)
	}
	consentHTMLBytes, _ := io.ReadAll(consentResp.Body)
	consentResp.Body.Close()
	if consentResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /oauth/authorize status=%d body=%s", consentResp.StatusCode, string(consentHTMLBytes))
	}
	csrfRe := regexp.MustCompile(`name="csrf" value="([^"]+)"`)
	m := csrfRe.FindSubmatch(consentHTMLBytes)
	if len(m) != 2 {
		t.Fatalf("csrf token not found in consent HTML")
	}

	form := url.Values{
		"csrf":                  {string(m[1])},
		"client_id":             {reg.ClientID},
		"redirect_uri":          {redirectURI},
		"state":                 {"xyz-state-123"},
		"scope":                 {"runs:read plugins:read"},
		"resource":              {ts.URL + "/mcp"},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"decision":              {"approve"},
	}
	postAuthReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/oauth/authorize", strings.NewReader(form.Encode()))
	postAuthReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	postAuthReq.Header.Set("Origin", ts.URL)
	postAuthReq.AddCookie(sessCookie)
	approveResp, err := noRedirectClient.Do(postAuthReq)
	if err != nil {
		t.Fatalf("POST /oauth/authorize: %v", err)
	}
	approveResp.Body.Close()
	if approveResp.StatusCode != http.StatusFound {
		t.Fatalf("POST /oauth/authorize status=%d, want 302", approveResp.StatusCode)
	}
	cbURL, err := url.Parse(approveResp.Header.Get("Location"))
	if err != nil {
		t.Fatalf("parse callback Location: %v", err)
	}
	code := cbURL.Query().Get("code")
	if !strings.HasPrefix(code, "stoc_") || cbURL.Query().Get("state") != "xyz-state-123" || cbURL.Query().Get("iss") != ts.URL {
		t.Fatalf("unexpected callback params: %v", cbURL.Query())
	}

	// 6. Token exchange rejects bad PKCE verifier, succeeds with right verifier.
	tokForm := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {redirectURI},
		"client_id":     {reg.ClientID},
		"code_verifier": {verifier},
		"resource":      {ts.URL + "/mcp"},
	}
	tokResp, err := http.PostForm(ts.URL+"/oauth/token", tokForm)
	if err != nil {
		t.Fatalf("POST /oauth/token: %v", err)
	}
	var tokOut struct {
		AccessToken  string `json:"access_token"`
		TokenType    string `json:"token_type"`
		ExpiresIn    int    `json:"expires_in"`
		RefreshToken string `json:"refresh_token"`
		Scope        string `json:"scope"`
	}
	_ = json.NewDecoder(tokResp.Body).Decode(&tokOut)
	tokResp.Body.Close()
	if tokResp.StatusCode != http.StatusOK || !strings.HasPrefix(tokOut.AccessToken, "sto_") || !strings.HasPrefix(tokOut.RefreshToken, "stor_") {
		t.Fatalf("token exchange failed: status=%d out=%+v", tokResp.StatusCode, tokOut)
	}

	// Reusing the same authorization code must fail.
	reuseCodeResp, _ := http.PostForm(ts.URL+"/oauth/token", tokForm)
	reuseCodeResp.Body.Close()
	if reuseCodeResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("code replay status=%d, want 400", reuseCodeResp.StatusCode)
	}

	// 7. Call POST /mcp with the OAuth 2.1 Bearer access token!
	callMCP := func(bearer string, payload map[string]any) (int, map[string]any) {
		b, _ := json.Marshal(payload)
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/mcp", bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+bearer)
		req.Header.Set("MCP-Protocol-Version", "2025-11-25")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("MCP call: %v", err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}

	stInit, initOut := callMCP(tokOut.AccessToken, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{}})
	if stInit != http.StatusOK || initOut["result"] == nil {
		t.Fatalf("MCP initialize with OAuth token failed: status=%d body=%+v", stInit, initOut)
	}
	stList, listOut := callMCP(tokOut.AccessToken, map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/list"})
	if stList != http.StatusOK || listOut["result"] == nil {
		t.Fatalf("MCP tools/list with OAuth token failed: status=%d body=%+v", stList, listOut)
	}

	// 8. Refresh token rotation + reuse detection revokes entire token family.
	refResp, err := http.PostForm(ts.URL+"/oauth/token", url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {tokOut.RefreshToken},
		"client_id":     {reg.ClientID},
	})
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	var refOut struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	_ = json.NewDecoder(refResp.Body).Decode(&refOut)
	refResp.Body.Close()
	if refResp.StatusCode != http.StatusOK || refOut.AccessToken == "" || refOut.AccessToken == tokOut.AccessToken {
		t.Fatalf("refresh failed: status=%d out=%+v", refResp.StatusCode, refOut)
	}

	// Presenting the OLD refresh token again triggers reuse detection -> revokes the rotated token too!
	reuseRefResp, _ := http.PostForm(ts.URL+"/oauth/token", url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {tokOut.RefreshToken},
		"client_id":     {reg.ClientID},
	})
	reuseRefResp.Body.Close()
	if reuseRefResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("refresh reuse status=%d, want 400", reuseRefResp.StatusCode)
	}
	stAfterReuse, _ := callMCP(refOut.AccessToken, map[string]any{"jsonrpc": "2.0", "id": 3, "method": "tools/list"})
	if stAfterReuse != http.StatusUnauthorized {
		t.Fatalf("rotated access token should be revoked after refresh reuse, got %d", stAfterReuse)
	}
}

func TestMCPOAuth21CIMDClientDiscovery(t *testing.T) {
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

	// Serve a mock CIMD metadata document over TLS.
	var cimdURL string
	cimdServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"client_id":                  cimdURL,
			"client_name":                "CIMD Harness",
			"redirect_uris":              []string{"https://antigravity.google/oauth/callback"},
			"token_endpoint_auth_method": "none",
		})
	}))
	defer cimdServer.Close()
	cimdURL = cimdServer.URL + "/oauth/client-metadata.json"
	srv.oauthCIMDClient = cimdServer.Client()

	c, err := srv.resolveOAuthClient(context.Background(), cimdURL)
	if err != nil {
		t.Fatalf("resolveOAuthClient CIMD: %v", err)
	}
	if c.ClientName != "CIMD Harness" || c.RegistrationKind != "cimd" {
		t.Fatalf("unexpected CIMD client: %+v", c)
	}
}

func TestMCPOAuth21PathScopedPluginResourcesAndChallenges(t *testing.T) {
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

	// 1. Unauthenticated and empty-Bearer POSTs to /mcp, /mcp/plugins, and /mcp/plugins/lastlook
	// must all return RFC 9728 resource_metadata challenges matching the route.
	challengeCases := []struct {
		path      string
		auth      string
		wantPRM   string
		wantScope string
	}{
		{"/mcp", "", ts.URL + "/.well-known/oauth-protected-resource/mcp", "runs:read plugins:read"},
		{"/mcp", "Bearer", ts.URL + "/.well-known/oauth-protected-resource/mcp", "runs:read plugins:read"},
		{"/mcp", "Bearer   ", ts.URL + "/.well-known/oauth-protected-resource/mcp", "runs:read plugins:read"},
		{"/mcp/plugins", "", ts.URL + "/.well-known/oauth-protected-resource/mcp/plugins", "plugins:read plugins:comment plugins:tasks"},
		{"/mcp/plugins", "Bearer ", ts.URL + "/.well-known/oauth-protected-resource/mcp/plugins", "plugins:read plugins:comment plugins:tasks"},
		{"/mcp/plugins/lastlook", "", ts.URL + "/.well-known/oauth-protected-resource/mcp/plugins/lastlook", "plugins:read plugins:comment plugins:tasks"},
	}
	for _, tc := range challengeCases {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+tc.path, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`))
		req.Header.Set("Content-Type", "application/json")
		if tc.auth != "" {
			req.Header.Set("Authorization", tc.auth)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST %s (auth=%q): %v", tc.path, tc.auth, err)
		}
		resp.Body.Close()
		wwwAuth := resp.Header.Get("WWW-Authenticate")
		if resp.StatusCode != http.StatusUnauthorized ||
			!strings.Contains(wwwAuth, `resource_metadata="`+tc.wantPRM+`"`) ||
			!strings.Contains(wwwAuth, `scope="`+tc.wantScope+`"`) {
			t.Fatalf("POST %s (auth=%q): status=%d WWW-Authenticate=%q, want PRM=%q scope=%q", tc.path, tc.auth, resp.StatusCode, wwwAuth, tc.wantPRM, tc.wantScope)
		}
	}

	// Register one public PKCE client and helper to mint tokens bound to a given resource.
	dcrResp, err := http.Post(ts.URL+"/oauth/register", "application/json", strings.NewReader(`{
		"client_name": "Plugin MCP Client",
		"redirect_uris": ["http://127.0.0.1:43124/callback"]
	}`))
	if err != nil {
		t.Fatalf("DCR: %v", err)
	}
	var reg struct {
		ClientID string `json:"client_id"`
	}
	_ = json.NewDecoder(dcrResp.Body).Decode(&reg)
	dcrResp.Body.Close()

	sessCookie := &http.Cookie{Name: sessionCookie, Value: signSession(srv.sessionKey(), "owner@example.com", time.Now().Add(time.Hour))}
	noRedirectClient := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	mintToken := func(resource, scope string) string {
		t.Helper()
		verifier := "plugin-pkce-verifier-0123456789abcdefghijklmnopqrstuvwxyz"
		challenge := pkceS256(verifier)
		redirectURI := "http://127.0.0.1:43124/callback"
		authQ := url.Values{
			"response_type":         {"code"},
			"client_id":             {reg.ClientID},
			"redirect_uri":          {redirectURI},
			"scope":                 {scope},
			"resource":              {resource},
			"state":                 {"state-plugin"},
			"code_challenge":        {challenge},
			"code_challenge_method": {"S256"},
		}
		getReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/oauth/authorize?"+authQ.Encode(), nil)
		getReq.AddCookie(sessCookie)
		consentResp, err := noRedirectClient.Do(getReq)
		if err != nil {
			t.Fatalf("GET /oauth/authorize (%s): %v", resource, err)
		}
		htmlBytes, _ := io.ReadAll(consentResp.Body)
		consentResp.Body.Close()
		if consentResp.StatusCode != http.StatusOK {
			t.Fatalf("GET /oauth/authorize (%s) status=%d body=%s", resource, consentResp.StatusCode, string(htmlBytes))
		}
		csrfRe := regexp.MustCompile(`name="csrf" value="([^"]+)"`)
		m := csrfRe.FindSubmatch(htmlBytes)
		if len(m) != 2 {
			t.Fatalf("missing csrf token for resource %s", resource)
		}
		form := url.Values{
			"csrf":                  {string(m[1])},
			"client_id":             {reg.ClientID},
			"redirect_uri":          {redirectURI},
			"state":                 {"state-plugin"},
			"scope":                 {scope},
			"resource":              {resource},
			"code_challenge":        {challenge},
			"code_challenge_method": {"S256"},
			"decision":              {"approve"},
		}
		postReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/oauth/authorize", strings.NewReader(form.Encode()))
		postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		postReq.Header.Set("Origin", ts.URL)
		postReq.AddCookie(sessCookie)
		approveResp, err := noRedirectClient.Do(postReq)
		if err != nil {
			t.Fatalf("POST /oauth/authorize (%s): %v", resource, err)
		}
		approveResp.Body.Close()
		cbURL, _ := url.Parse(approveResp.Header.Get("Location"))
		code := cbURL.Query().Get("code")
		if code == "" {
			t.Fatalf("missing code for resource %s (location=%q)", resource, approveResp.Header.Get("Location"))
		}
		tokResp, err := http.PostForm(ts.URL+"/oauth/token", url.Values{
			"grant_type":    {"authorization_code"},
			"code":          {code},
			"redirect_uri":  {redirectURI},
			"client_id":     {reg.ClientID},
			"code_verifier": {verifier},
			"resource":      {resource},
		})
		if err != nil {
			t.Fatalf("POST /oauth/token (%s): %v", resource, err)
		}
		var out struct {
			AccessToken string `json:"access_token"`
		}
		_ = json.NewDecoder(tokResp.Body).Decode(&out)
		tokResp.Body.Close()
		if tokResp.StatusCode != http.StatusOK || out.AccessToken == "" {
			t.Fatalf("token exchange failed for %s: status=%d", resource, tokResp.StatusCode)
		}
		return out.AccessToken
	}

	callInit := func(path, bearer string) int {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+path, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+bearer)
		req.Header.Set("MCP-Protocol-Version", "2025-11-25")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}

	// 2. Token bound to /mcp/plugins accesses /mcp/plugins and /mcp/plugins/lastlook, but not /mcp.
	pluginsTok := mintToken(ts.URL+"/mcp/plugins", "plugins:read")
	if got := callInit("/mcp/plugins", pluginsTok); got != http.StatusOK {
		t.Fatalf("/mcp/plugins with plugins-bound token = %d, want 200", got)
	}
	if got := callInit("/mcp/plugins/lastlook", pluginsTok); got != http.StatusOK {
		t.Fatalf("/mcp/plugins/lastlook with plugins-bound token = %d, want 200", got)
	}
	if got := callInit("/mcp", pluginsTok); got != http.StatusUnauthorized {
		t.Fatalf("/mcp with plugins-bound token = %d, want 401", got)
	}

	// 3. Token bound to /mcp/plugins/lastlook accesses only /mcp/plugins/lastlook.
	lastlookTok := mintToken(ts.URL+"/mcp/plugins/lastlook", "plugins:read")
	if got := callInit("/mcp/plugins/lastlook", lastlookTok); got != http.StatusOK {
		t.Fatalf("/mcp/plugins/lastlook with lastlook-bound token = %d, want 200", got)
	}
	if got := callInit("/mcp/plugins/lore", lastlookTok); got != http.StatusUnauthorized {
		t.Fatalf("/mcp/plugins/lore with lastlook-bound token = %d, want 401", got)
	}
	if got := callInit("/mcp/plugins", lastlookTok); got != http.StatusUnauthorized {
		t.Fatalf("/mcp/plugins with lastlook-bound token = %d, want 401", got)
	}
	if got := callInit("/mcp", lastlookTok); got != http.StatusUnauthorized {
		t.Fatalf("/mcp with lastlook-bound token = %d, want 401", got)
	}

	// 4. Server-level token bound to /mcp still accesses /mcp, /mcp/plugins, and /mcp/plugins/lastlook.
	rootTok := mintToken(ts.URL+"/mcp", "runs:read plugins:read")
	for _, p := range []string{"/mcp", "/mcp/plugins", "/mcp/plugins/lastlook"} {
		if got := callInit(p, rootTok); got != http.StatusOK {
			t.Fatalf("%s with root-bound token = %d, want 200", p, got)
		}
	}
}

func TestMCPOAuth21AuthorizePreservesUnencodedURIParamsAcrossGoogleSignIn(t *testing.T) {
	dir := t.TempDir()
	srv, err := New(Config{
		Storage:       "local",
		LocalDir:      dir,
		Token:         "test-shared-token-1234567890",
		OwnerEmail:    "owner@example.com",
		GoogleClient:  "test-client.apps.googleusercontent.com",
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

	noRedirectClient := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	// Intentionally leave :// unencoded in redirect_uri and resource (RFC 3986 allows : and / in queries).
	challenge := pkceS256("unencoded-query-verifier-0123456789abcdefghijklmnopqrstuvwxyz")
	authPath := "/oauth/authorize?response_type=code&client_id=23step-cli&redirect_uri=http://127.0.0.1:43210/callback&resource=" + ts.URL + "/mcp/plugins&code_challenge=" + challenge + "&code_challenge_method=S256&state=keepme"
	resp, err := noRedirectClient.Get(ts.URL + authPath)
	if err != nil {
		t.Fatalf("GET /oauth/authorize: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("GET /oauth/authorize status = %d, want 302", resp.StatusCode)
	}
	loc := resp.Header.Get("Location")
	if !strings.HasPrefix(loc, "/auth/start?next=") {
		t.Fatalf("unexpected redirect Location: %q", loc)
	}
	startURL, err := url.Parse(loc)
	if err != nil {
		t.Fatalf("parse Location: %v", err)
	}
	if gotNext := startURL.Query().Get("next"); gotNext != authPath {
		t.Fatalf("next lost OAuth params: got %q, want %q", gotNext, authPath)
	}

	// Follow /auth/start and verify the signed step23_oauth cookie preserves the exact return path.
	startReq, _ := http.NewRequest(http.MethodGet, ts.URL+loc, nil)
	startReq.Header.Set("Accept", "text/html")
	startResp, err := noRedirectClient.Do(startReq)
	if err != nil {
		t.Fatalf("GET /auth/start: %v", err)
	}
	startResp.Body.Close()
	if startResp.StatusCode != http.StatusFound || !strings.HasPrefix(startResp.Header.Get("Location"), "https://accounts.google.com/") {
		t.Fatalf("GET /auth/start = %d %q", startResp.StatusCode, startResp.Header.Get("Location"))
	}
	var oauthC *http.Cookie
	for _, c := range startResp.Cookies() {
		if c.Name == oauthCookie {
			oauthC = c
		}
	}
	if oauthC == nil {
		t.Fatal("missing step23_oauth cookie")
	}
	pending, ok := openOAuth(srv.sessionKey(), oauthC.Value, time.Now())
	if !ok || pending.Next != authPath {
		t.Fatalf("openOAuth = %+v ok=%v, want Next=%q", pending, ok, authPath)
	}
}

func TestOAuth21ConsentPageBrowserApproveDenyAndMCP(t *testing.T) {
	t.Parallel()
	requireChrome(t)

	srv, err := New(Config{
		Storage:       "local",
		LocalDir:      t.TempDir(),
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
	t.Cleanup(func() { _ = srv.Close() })

	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	srv.publicBase = ts.URL
	srv.appURL = ts.URL

	// Local loopback callback receiver simulating a real CLI / MCP client.
	// Guard with a mutex and match /callback strictly so Chrome's follow-up
	// /favicon.ico fetch cannot overwrite the captured query parameters.
	var (
		cbMu         sync.Mutex
		lastCallback url.Values
	)
	cbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/callback" {
			http.NotFound(w, r)
			return
		}
		cbMu.Lock()
		lastCallback = r.URL.Query()
		cbMu.Unlock()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, `<!doctype html><html><body><p id="cb-done">callback-received</p></body></html>`)
	}))
	t.Cleanup(cbSrv.Close)
	redirectURI := cbSrv.URL + "/callback"
	readCallback := func() url.Values {
		cbMu.Lock()
		defer cbMu.Unlock()
		return lastCallback
	}
	resetCallback := func() {
		cbMu.Lock()
		lastCallback = nil
		cbMu.Unlock()
	}

	verifier := "browser-pkce-verifier-0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	challenge := pkceS256(verifier)
	authQuery := url.Values{
		"response_type":         {"code"},
		"client_id":             {"23step-cli"},
		"redirect_uri":          {redirectURI},
		"scope":                 {"runs:read runs:write"},
		"resource":              {ts.URL + "/mcp"},
		"state":                 {"browser-state-42"},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
	}
	authorizeURL := ts.URL + "/oauth/authorize?" + authQuery.Encode()
	sessVal := signSession(srv.sessionKey(), "owner@example.com", time.Now().Add(time.Hour))

	port, _, logBuf := launchChrome(t)
	ws := waitPage(t, port, logBuf)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": sessVal, "url": ts.URL,
	})
	setChromeWindow(t, port, ws, 1024, 800)

	// 1. Clicking Deny redirects to loopback callback with error=access_denied and preserves state.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": authorizeURL})
	time.Sleep(300 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.querySelector('button[name="decision"][value="deny"]') && !!document.querySelector('button[name="decision"][value="approve"]')`)
	evalJS(t, ws, `document.querySelector('button[name="decision"][value="deny"]').click()`)
	waitJS(t, ws, `!!document.getElementById("cb-done")`)
	denyParams := readCallback()
	if denyParams.Get("error") != "access_denied" || denyParams.Get("state") != "browser-state-42" || denyParams.Get("code") != "" {
		t.Fatalf("unexpected deny callback params: %v", denyParams)
	}

	// 2. Clicking Allow access redirects to loopback callback with stoc_ authorization code + iss + state!
	resetCallback()
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": authorizeURL})
	time.Sleep(300 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.querySelector('button[name="decision"][value="approve"]')`)
	evalJS(t, ws, `document.querySelector('button[name="decision"][value="approve"]').click()`)
	waitJS(t, ws, `!!document.getElementById("cb-done")`)
	approveParams := readCallback()
	code := approveParams.Get("code")
	if !strings.HasPrefix(code, "stoc_") || approveParams.Get("state") != "browser-state-42" || approveParams.Get("iss") != ts.URL {
		t.Fatalf("unexpected approve callback params: %v", approveParams)
	}

	// 3. Exchange browser-approved code via PKCE and invoke POST /mcp tools/list with the sto_ token.
	tokResp, err := http.PostForm(ts.URL+"/oauth/token", url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {redirectURI},
		"client_id":     {"23step-cli"},
		"code_verifier": {verifier},
		"resource":      {ts.URL + "/mcp"},
	})
	if err != nil {
		t.Fatalf("POST /oauth/token: %v", err)
	}
	var tokOut struct {
		AccessToken string `json:"access_token"`
	}
	_ = json.NewDecoder(tokResp.Body).Decode(&tokOut)
	tokResp.Body.Close()
	if tokResp.StatusCode != http.StatusOK || !strings.HasPrefix(tokOut.AccessToken, "sto_") {
		t.Fatalf("token exchange failed: status=%d out=%+v", tokResp.StatusCode, tokOut)
	}

	mcpReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`))
	mcpReq.Header.Set("Content-Type", "application/json")
	mcpReq.Header.Set("Authorization", "Bearer "+tokOut.AccessToken)
	mcpRes, err := http.DefaultClient.Do(mcpReq)
	if err != nil {
		t.Fatalf("POST /mcp: %v", err)
	}
	mcpBody, _ := io.ReadAll(mcpRes.Body)
	mcpRes.Body.Close()
	if mcpRes.StatusCode != http.StatusOK || !strings.Contains(string(mcpBody), "get_run_summary") {
		t.Fatalf("MCP tools/list with browser-approved OAuth token failed: status=%d body=%s", mcpRes.StatusCode, mcpBody)
	}
}
