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
	"sync"
	"testing"
	"time"

	"github.com/23Step/23step/server/internal/tenant"
)

func TestOAuthDeviceAuthorizationGrantEndToEnd(t *testing.T) {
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

	var clockMu sync.Mutex
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	srv.oauthClock = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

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

	// 1. Discovery metadata advertises device_authorization_endpoint and device_code grant.
	metaResp, err := http.Get(ts.URL + "/.well-known/oauth-authorization-server")
	if err != nil {
		t.Fatalf("GET metadata: %v", err)
	}
	var meta struct {
		DeviceAuthEndpoint  string   `json:"device_authorization_endpoint"`
		GrantTypesSupported []string `json:"grant_types_supported"`
	}
	_ = json.NewDecoder(metaResp.Body).Decode(&meta)
	metaResp.Body.Close()
	if meta.DeviceAuthEndpoint != ts.URL+"/oauth/device_authorization" {
		t.Fatalf("unexpected device_authorization_endpoint: %q", meta.DeviceAuthEndpoint)
	}
	foundGrant := false
	for _, g := range meta.GrantTypesSupported {
		if g == tenant.OAuthDeviceGrantType {
			foundGrant = true
		}
	}
	if !foundGrant {
		t.Fatalf("grant_types_supported missing device_code grant: %v", meta.GrantTypesSupported)
	}

	// 2. Non-first-party client is rejected by /oauth/device_authorization.
	badClientResp, err := http.PostForm(ts.URL+"/oauth/device_authorization", url.Values{
		"client_id": {"claude-code"},
	})
	if err != nil {
		t.Fatalf("POST /oauth/device_authorization bad client: %v", err)
	}
	var badClientErr struct {
		Error string `json:"error"`
	}
	_ = json.NewDecoder(badClientResp.Body).Decode(&badClientErr)
	badClientResp.Body.Close()
	if badClientResp.StatusCode != http.StatusBadRequest || badClientErr.Error != "unauthorized_client" {
		t.Fatalf("expected 400 unauthorized_client, got %d %+v", badClientResp.StatusCode, badClientErr)
	}

	// 3. First-party CLI starts device flow (JSON body).
	startPayload, _ := json.Marshal(map[string]string{
		"client_id": "23step-cli",
		"scope":     "runs:write runs:read",
		"resource":  ts.URL,
		"label":     "23step-cli (remote-devbox)",
	})
	startResp, err := http.Post(ts.URL+"/oauth/device_authorization", "application/json", bytes.NewReader(startPayload))
	if err != nil {
		t.Fatalf("POST /oauth/device_authorization: %v", err)
	}
	var devStart struct {
		DeviceCode              string `json:"device_code"`
		UserCode                string `json:"user_code"`
		VerificationURI         string `json:"verification_uri"`
		VerificationURIComplete string `json:"verification_uri_complete"`
		ExpiresIn               int    `json:"expires_in"`
		Interval                int    `json:"interval"`
	}
	_ = json.NewDecoder(startResp.Body).Decode(&devStart)
	startResp.Body.Close()
	if startResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /oauth/device_authorization status=%d", startResp.StatusCode)
	}
	if !strings.HasPrefix(devStart.DeviceCode, "stod_") || len(devStart.UserCode) != 9 || devStart.UserCode[4] != '-' {
		t.Fatalf("unexpected device start response: %+v", devStart)
	}
	if devStart.VerificationURI != ts.URL+"/oauth/device" || !strings.Contains(devStart.VerificationURIComplete, devStart.UserCode) {
		t.Fatalf("unexpected verification URIs: %+v", devStart)
	}
	if devStart.ExpiresIn != 600 || devStart.Interval != 5 {
		t.Fatalf("unexpected expires_in/interval: %+v", devStart)
	}

	pollDevice := func(deviceCode, clientID string) (int, map[string]any) {
		t.Helper()
		resp, err := http.PostForm(ts.URL+"/oauth/token", url.Values{
			"grant_type":  {tenant.OAuthDeviceGrantType},
			"device_code": {deviceCode},
			"client_id":   {clientID},
			"resource":    {ts.URL},
		})
		if err != nil {
			t.Fatalf("POST /oauth/token device_code: %v", err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}

	// 4. Polling before user approval -> authorization_pending; polling too fast -> slow_down.
	advance(2 * time.Second)
	status, out := pollDevice(devStart.DeviceCode, "23step-cli")
	if status != http.StatusBadRequest || out["error"] != "authorization_pending" {
		t.Fatalf("expected 400 authorization_pending, got %d %+v", status, out)
	}
	advance(2 * time.Second)
	status, out = pollDevice(devStart.DeviceCode, "23step-cli")
	if status != http.StatusBadRequest || out["error"] != "slow_down" {
		t.Fatalf("expected 400 slow_down, got %d %+v", status, out)
	}

	// 5. Unauthenticated GET /oauth/device?user_code=... redirects to /auth/start preserving next.
	anonReq, _ := http.NewRequest(http.MethodGet, devStart.VerificationURIComplete, nil)
	anonResp, err := noRedirectClient.Do(anonReq)
	if err != nil {
		t.Fatalf("unauthenticated GET /oauth/device: %v", err)
	}
	anonResp.Body.Close()
	loc := anonResp.Header.Get("Location")
	if anonResp.StatusCode != http.StatusFound || !strings.HasPrefix(loc, "/auth/start?next=") || !strings.Contains(loc, "user_code") {
		t.Fatalf("expected redirect to /auth/start with user_code next, got %d Location=%q", anonResp.StatusCode, loc)
	}

	// 6. Signed-in GET /oauth/device (no code) renders code-entry page; invalid code returns 400.
	entryReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/oauth/device", nil)
	entryReq.AddCookie(sessCookie)
	entryResp, err := noRedirectClient.Do(entryReq)
	if err != nil {
		t.Fatalf("GET /oauth/device: %v", err)
	}
	entryHTML, _ := io.ReadAll(entryResp.Body)
	entryResp.Body.Close()
	if entryResp.StatusCode != http.StatusOK || !strings.Contains(string(entryHTML), "Connect a device") {
		t.Fatalf("unexpected entry page: status=%d body=%s", entryResp.StatusCode, string(entryHTML))
	}

	badCodeReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/oauth/device?user_code=ZZZZ-ZZZZ", nil)
	badCodeReq.AddCookie(sessCookie)
	badCodeResp, _ := noRedirectClient.Do(badCodeReq)
	badCodeResp.Body.Close()
	if badCodeResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for unknown user_code, got %d", badCodeResp.StatusCode)
	}

	// 7. Signed-in GET /oauth/device?user_code=... renders confirmation screen with code & CSRF.
	confirmReq, _ := http.NewRequest(http.MethodGet, devStart.VerificationURIComplete, nil)
	confirmReq.AddCookie(sessCookie)
	confirmResp, err := noRedirectClient.Do(confirmReq)
	if err != nil {
		t.Fatalf("GET /oauth/device?user_code: %v", err)
	}
	confirmHTML, _ := io.ReadAll(confirmResp.Body)
	confirmResp.Body.Close()
	if confirmResp.StatusCode != http.StatusOK ||
		!strings.Contains(string(confirmHTML), devStart.UserCode) ||
		!strings.Contains(string(confirmHTML), "23step-cli (remote-devbox)") ||
		!strings.Contains(string(confirmHTML), "Only approve if you started this sign-in yourself") {
		t.Fatalf("unexpected confirm HTML: status=%d body=%s", confirmResp.StatusCode, string(confirmHTML))
	}
	m := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindSubmatch(confirmHTML)
	if len(m) != 2 {
		t.Fatalf("missing csrf token in confirm HTML")
	}
	csrfTok := string(m[1])

	// Bad CSRF on POST /oauth/device is rejected with 403.
	badCSRFReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/oauth/device", strings.NewReader(url.Values{
		"csrf":      {"bogus"},
		"user_code": {devStart.UserCode},
		"decision":  {"approve"},
	}.Encode()))
	badCSRFReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	badCSRFReq.Header.Set("Origin", ts.URL)
	badCSRFReq.AddCookie(sessCookie)
	badCSRFResp, _ := noRedirectClient.Do(badCSRFReq)
	badCSRFResp.Body.Close()
	if badCSRFResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on bad CSRF, got %d", badCSRFResp.StatusCode)
	}

	// 8. Approve the device code.
	approveReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/oauth/device", strings.NewReader(url.Values{
		"csrf":      {csrfTok},
		"user_code": {devStart.UserCode},
		"decision":  {"approve"},
	}.Encode()))
	approveReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	approveReq.Header.Set("Origin", ts.URL)
	approveReq.AddCookie(sessCookie)
	approveResp, err := noRedirectClient.Do(approveReq)
	if err != nil {
		t.Fatalf("POST /oauth/device approve: %v", err)
	}
	approveHTML, _ := io.ReadAll(approveResp.Body)
	approveResp.Body.Close()
	if approveResp.StatusCode != http.StatusOK || !strings.Contains(string(approveHTML), "Device authorized") {
		t.Fatalf("unexpected approve response: status=%d body=%s", approveResp.StatusCode, string(approveHTML))
	}

	// 9. Next poll mints sto_ access token + stor_ refresh token.
	advance(15 * time.Second)
	status, tokOut := pollDevice(devStart.DeviceCode, "23step-cli")
	accessTok, _ := tokOut["access_token"].(string)
	refreshTok, _ := tokOut["refresh_token"].(string)
	orgID, _ := tokOut["org_id"].(string)
	if status != http.StatusOK || !strings.HasPrefix(accessTok, "sto_") || !strings.HasPrefix(refreshTok, "stor_") {
		t.Fatalf("expected 200 with sto_/stor_ tokens, got %d %+v", status, tokOut)
	}
	if tokOut["email"] != "owner@example.com" || tokOut["session_id"] == "" {
		t.Fatalf("unexpected token metadata: %+v", tokOut)
	}

	// Replaying the consumed device_code fails.
	status, replayOut := pollDevice(devStart.DeviceCode, "23step-cli")
	if status != http.StatusBadRequest || replayOut["error"] != "invalid_grant" {
		t.Fatalf("expected 400 invalid_grant on replay, got %d %+v", status, replayOut)
	}

	// 10. Even when org disables static API keys, the device-flow OAuth token works for /v1/traces,
	// rotates via refresh_token, and appears in Account › Connected sessions.
	if err := srv.accounts.SetAPIKeysDisabled(context.Background(), tenant.Principal{
		OrgID:   orgID,
		Email:   "owner@example.com",
		Session: true,
	}, true); err != nil {
		t.Fatalf("SetAPIKeysDisabled: %v", err)
	}
	traceReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/traces", strings.NewReader(`{"resourceSpans":[]}`))
	traceReq.Header.Set("Content-Type", "application/json")
	traceReq.Header.Set("Authorization", "Bearer "+accessTok)
	traceResp, err := http.DefaultClient.Do(traceReq)
	if err != nil {
		t.Fatalf("POST /v1/traces: %v", err)
	}
	traceResp.Body.Close()
	if traceResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /v1/traces with device OAuth token status=%d, want 200", traceResp.StatusCode)
	}

	refResp, err := http.PostForm(ts.URL+"/oauth/token", url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshTok},
		"client_id":     {"23step-cli"},
		"resource":      {ts.URL},
	})
	if err != nil {
		t.Fatalf("POST /oauth/token refresh: %v", err)
	}
	var refOut map[string]any
	_ = json.NewDecoder(refResp.Body).Decode(&refOut)
	refResp.Body.Close()
	if refResp.StatusCode != http.StatusOK || !strings.HasPrefix(refOut["access_token"].(string), "sto_") {
		t.Fatalf("refresh failed: %d %+v", refResp.StatusCode, refOut)
	}

	acctReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/account", nil)
	acctReq.AddCookie(sessCookie)
	acctResp, err := http.DefaultClient.Do(acctReq)
	if err != nil {
		t.Fatalf("GET /app/account: %v", err)
	}
	acctHTML, _ := io.ReadAll(acctResp.Body)
	acctResp.Body.Close()
	if acctResp.StatusCode != http.StatusOK || !strings.Contains(string(acctHTML), "23step-cli (remote-devbox)") {
		t.Fatalf("expected device session label on /app/account, status=%d", acctResp.StatusCode)
	}

	// 11. Deny flow returns access_denied.
	denyStartResp, err := http.PostForm(ts.URL+"/oauth/device_authorization", url.Values{
		"client_id": {"23step-recorder"},
		"resource":  {ts.URL},
	})
	if err != nil {
		t.Fatalf("POST /oauth/device_authorization deny case: %v", err)
	}
	var denyStart struct {
		DeviceCode string `json:"device_code"`
		UserCode   string `json:"user_code"`
	}
	_ = json.NewDecoder(denyStartResp.Body).Decode(&denyStart)
	denyStartResp.Body.Close()

	denyReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/oauth/device", strings.NewReader(url.Values{
		"csrf":      {csrfTok},
		"user_code": {denyStart.UserCode},
		"decision":  {"deny"},
	}.Encode()))
	denyReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	denyReq.Header.Set("Origin", ts.URL)
	denyReq.AddCookie(sessCookie)
	denyResp, err := noRedirectClient.Do(denyReq)
	if err != nil {
		t.Fatalf("POST /oauth/device deny: %v", err)
	}
	denyResp.Body.Close()
	if denyResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /oauth/device deny status=%d, want 200", denyResp.StatusCode)
	}
	status, denyPoll := pollDevice(denyStart.DeviceCode, "23step-recorder")
	if status != http.StatusBadRequest || denyPoll["error"] != "access_denied" {
		t.Fatalf("expected 400 access_denied, got %d %+v", status, denyPoll)
	}

	// 12. Expiry flow returns expired_token.
	expStartResp, err := http.PostForm(ts.URL+"/oauth/device_authorization", url.Values{
		"client_id": {"23step-cli"},
		"resource":  {ts.URL},
	})
	if err != nil {
		t.Fatalf("POST /oauth/device_authorization exp case: %v", err)
	}
	var expStart struct {
		DeviceCode string `json:"device_code"`
		UserCode   string `json:"user_code"`
	}
	_ = json.NewDecoder(expStartResp.Body).Decode(&expStart)
	expStartResp.Body.Close()

	advance(tenant.OAuthDeviceCodeTTL + time.Second)
	status, expPoll := pollDevice(expStart.DeviceCode, "23step-cli")
	if status != http.StatusBadRequest || expPoll["error"] != "expired_token" {
		t.Fatalf("expected 400 expired_token, got %d %+v", status, expPoll)
	}

	// 13. Rate limiter returns 429 after burst.
	srv.oauthDeviceLimit = newAnnLimiter(2, time.Hour)
	for i := 0; i < 2; i++ {
		r, _ := http.PostForm(ts.URL+"/oauth/device_authorization", url.Values{"client_id": {"23step-cli"}})
		r.Body.Close()
		if r.StatusCode != http.StatusOK {
			t.Fatalf("burst request %d status=%d, want 200", i, r.StatusCode)
		}
	}
	r429, _ := http.PostForm(ts.URL+"/oauth/device_authorization", url.Values{"client_id": {"23step-cli"}})
	r429.Body.Close()
	if r429.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected 429 after burst, got %d", r429.StatusCode)
	}
}

func TestOAuthDeviceAuthorizationMultiOrg(t *testing.T) {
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

	ctx := context.Background()
	secondOrg, err := srv.accounts.AdminCreateOrg(ctx, "owner@example.com", "Second Org", "owner@example.com", "pro")
	if err != nil {
		t.Fatalf("AdminCreateOrg secondOrg: %v", err)
	}
	otherOrg, err := srv.accounts.AdminCreateOrg(ctx, "owner@example.com", "Other Org", "outsider@example.com", "free")
	if err != nil {
		t.Fatalf("AdminCreateOrg otherOrg: %v", err)
	}

	sessCookie := &http.Cookie{
		Name:  sessionCookie,
		Value: signSession(srv.sessionKey(), "owner@example.com", time.Now().Add(time.Hour)),
	}
	noRedirectClient := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	startResp, err := http.PostForm(ts.URL+"/oauth/device_authorization", url.Values{
		"client_id": {"23step-cli"},
		"resource":  {ts.URL},
	})
	if err != nil {
		t.Fatalf("POST /oauth/device_authorization: %v", err)
	}
	var devStart struct {
		DeviceCode              string `json:"device_code"`
		UserCode                string `json:"user_code"`
		VerificationURIComplete string `json:"verification_uri_complete"`
	}
	_ = json.NewDecoder(startResp.Body).Decode(&devStart)
	startResp.Body.Close()

	confirmReq, _ := http.NewRequest(http.MethodGet, devStart.VerificationURIComplete, nil)
	confirmReq.AddCookie(sessCookie)
	confirmResp, err := noRedirectClient.Do(confirmReq)
	if err != nil {
		t.Fatalf("GET /oauth/device: %v", err)
	}
	confirmHTML, _ := io.ReadAll(confirmResp.Body)
	confirmResp.Body.Close()
	if confirmResp.StatusCode != http.StatusOK || !strings.Contains(string(confirmHTML), "Second Org") {
		t.Fatalf("expected org selector with Second Org, status=%d", confirmResp.StatusCode)
	}
	m := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindSubmatch(confirmHTML)
	if len(m) != 2 {
		t.Fatalf("missing csrf token")
	}
	csrfTok := string(m[1])

	// Submitting an org the user does not belong to must fail with 403.
	badOrgReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/oauth/device", strings.NewReader(url.Values{
		"csrf":      {csrfTok},
		"user_code": {devStart.UserCode},
		"org_id":    {otherOrg.ID},
		"decision":  {"approve"},
	}.Encode()))
	badOrgReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	badOrgReq.Header.Set("Origin", ts.URL)
	badOrgReq.AddCookie(sessCookie)
	badOrgResp, _ := noRedirectClient.Do(badOrgReq)
	badOrgResp.Body.Close()
	if badOrgResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for inaccessible org_id, got %d", badOrgResp.StatusCode)
	}

	// Approving with secondOrg binds the resulting token to secondOrg.
	okOrgReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/oauth/device", strings.NewReader(url.Values{
		"csrf":      {csrfTok},
		"user_code": {devStart.UserCode},
		"org_id":    {secondOrg.ID},
		"decision":  {"approve"},
	}.Encode()))
	okOrgReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	okOrgReq.Header.Set("Origin", ts.URL)
	okOrgReq.AddCookie(sessCookie)
	okOrgResp, err := noRedirectClient.Do(okOrgReq)
	if err != nil {
		t.Fatalf("POST /oauth/device secondOrg: %v", err)
	}
	okOrgResp.Body.Close()
	if okOrgResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /oauth/device secondOrg status=%d, want 200", okOrgResp.StatusCode)
	}

	tokResp, err := http.PostForm(ts.URL+"/oauth/token", url.Values{
		"grant_type":  {tenant.OAuthDeviceGrantType},
		"device_code": {devStart.DeviceCode},
		"client_id":   {"23step-cli"},
		"resource":    {ts.URL},
	})
	if err != nil {
		t.Fatalf("POST /oauth/token: %v", err)
	}
	var tokOut map[string]any
	_ = json.NewDecoder(tokResp.Body).Decode(&tokOut)
	tokResp.Body.Close()
	if tokResp.StatusCode != http.StatusOK || tokOut["org_id"] != secondOrg.ID || tokOut["org_name"] != "Second Org" {
		t.Fatalf("expected token bound to Second Org (%s), got %d %+v", secondOrg.ID, tokResp.StatusCode, tokOut)
	}
}
