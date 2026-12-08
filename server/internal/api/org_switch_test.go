package api

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/server/internal/tenant"
)

func postFormCookies(t *testing.T, ts *httptest.Server, path string, form url.Values, accept string, cookies ...*http.Cookie) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, ts.URL+path, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", ts.URL)
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	for _, c := range cookies {
		if c != nil {
			req.AddCookie(c)
		}
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func getWithCookies(t *testing.T, ts *httptest.Server, path, accept string, cookies ...*http.Cookie) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, ts.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	for _, c := range cookies {
		if c != nil {
			req.AddCookie(c)
		}
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestOrgCreateInviteSwitchAndLeaveHTTPFlow(t *testing.T) {
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner, GoogleClient: "test-client.apps.googleusercontent.com",
		GitHubClient: "gh-id", GitHubSecret: "gh-secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })
	ctx := context.Background()

	// 1. Personal Outlook user gets a personal org named after their email.
	ownerEmail := "konrad@outlook.com"
	personalP, _, err := srv.accounts.EnsureIdentityOrg(ctx, tenant.IdentityLogin{Email: ownerEmail})
	if err != nil {
		t.Fatal(err)
	}
	ownerSess := stepCookie(ownerEmail)
	ownerCSRF := srv.csrfToken(ownerEmail)

	// 2. User creates a real OSS organization self-serve via POST /app/orgs.
	createRes := postFormCookies(t, ts, "/app/orgs", url.Values{
		"csrf": {ownerCSRF},
		"name": {"OpenUI Collective"},
	}, "application/json", ownerSess)
	createBody := readBody(t, createRes)
	if createRes.StatusCode != http.StatusCreated {
		t.Fatalf("POST /app/orgs = %d %s", createRes.StatusCode, createBody)
	}
	var created struct {
		OK       bool   `json:"ok"`
		OrgID    string `json:"org_id"`
		OrgName  string `json:"org_name"`
		Redirect string `json:"redirect"`
	}
	if err := json.Unmarshal([]byte(createBody), &created); err != nil || !created.OK || created.OrgID == "" || created.OrgName != "OpenUI Collective" {
		t.Fatalf("unexpected create response: %s", createBody)
	}
	ownerOrgCookie := findCookie(createRes.Cookies(), activeOrgCookie)
	if ownerOrgCookie == nil || ownerOrgCookie.Value == "" {
		t.Fatal("POST /app/orgs did not set active org cookie")
	}

	// /auth/me and /app/orgs reflect the active newly created org.
	meRes := getWithCookies(t, ts, "/auth/me", "application/json", ownerSess, ownerOrgCookie)
	meBody := readBody(t, meRes)
	if meRes.StatusCode != http.StatusOK || !strings.Contains(meBody, created.OrgID) || !strings.Contains(meBody, "OpenUI Collective") {
		t.Fatalf("GET /auth/me after create = %d %s", meRes.StatusCode, meBody)
	}
	listRes := getWithCookies(t, ts, "/app/orgs", "application/json", ownerSess, ownerOrgCookie)
	listBody := readBody(t, listRes)
	if listRes.StatusCode != http.StatusOK || !strings.Contains(listBody, personalP.OrgID) || !strings.Contains(listBody, created.OrgID) {
		t.Fatalf("GET /app/orgs = %d %s", listRes.StatusCode, listBody)
	}

	// 3. Owner creates a shareable invite link for OpenUI Collective (still on Free, 1 seat).
	invRes := postFormCookies(t, ts, "/app/orgs/invites", url.Values{
		"csrf":       {ownerCSRF},
		"label":      {"GitHub contributors"},
		"role":       {"member"},
		"expires_in": {"7d"},
		"max_uses":   {"5"},
	}, "application/json", ownerSess, ownerOrgCookie)
	invBody := readBody(t, invRes)
	if invRes.StatusCode != http.StatusCreated {
		t.Fatalf("POST /app/orgs/invites = %d %s", invRes.StatusCode, invBody)
	}
	var invOut struct {
		OK        bool             `json:"ok"`
		Invite    tenant.OrgInvite `json:"invite"`
		InviteURL string           `json:"invite_url"`
	}
	if err := json.Unmarshal([]byte(invBody), &invOut); err != nil || !invOut.OK || !tenant.ValidOrgInviteToken(invOut.Invite.Token) {
		t.Fatalf("unexpected invite create response: %s", invBody)
	}
	if !strings.HasSuffix(invOut.InviteURL, "/invite/"+invOut.Invite.Token) {
		t.Fatalf("unexpected invite_url %q", invOut.InviteURL)
	}

	// Verify safeNext allows /invite/<token> for OAuth roundtrip after sign-in.
	if checked, ok := safeNext("/invite/" + invOut.Invite.Token); !ok || checked != "/invite/"+invOut.Invite.Token {
		t.Fatalf("safeNext rejected valid invite path: (%q, %v)", checked, ok)
	}
	if _, ok := safeNext("/invite/not-a-valid-token"); ok {
		t.Fatal("safeNext should reject invalid invite path")
	}

	// 4. Signed-out visitor sees invite landing page with Referrer-Policy: no-referrer and OAuth links preserving next.
	pubInv := getWithCookies(t, ts, "/invite/"+invOut.Invite.Token, "text/html")
	pubBody := readBody(t, pubInv)
	if pubInv.StatusCode != http.StatusOK {
		t.Fatalf("GET /invite signed-out = %d %s", pubInv.StatusCode, pubBody)
	}
	if pubInv.Header.Get("Referrer-Policy") != "no-referrer" || pubInv.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("missing privacy headers on invite page: referrer=%q cc=%q", pubInv.Header.Get("Referrer-Policy"), pubInv.Header.Get("Cache-Control"))
	}
	if !strings.Contains(pubBody, "Join OpenUI Collective") || !strings.Contains(pubBody, "Continue with GitHub") || !strings.Contains(pubBody, url.QueryEscape("/invite/"+invOut.Invite.Token)) {
		t.Fatalf("invite page missing expected CTA/next: %s", pubBody)
	}

	// 5. Contributor tries to join while org is still Free (1 seat) -> blocked with 403 seat limit.
	contribEmail := "contrib@gmail.com"
	contribPersonal, _, err := srv.accounts.EnsureIdentityOrg(ctx, tenant.IdentityLogin{Email: contribEmail})
	if err != nil {
		t.Fatal(err)
	}
	contribSess := stepCookie(contribEmail)
	contribCSRF := srv.csrfToken(contribEmail)
	blockedJoin := postFormCookies(t, ts, "/invite/"+invOut.Invite.Token, url.Values{"csrf": {contribCSRF}}, "application/json", contribSess)
	blockedBody := readBody(t, blockedJoin)
	if blockedJoin.StatusCode != http.StatusForbidden || !strings.Contains(strings.ToLower(blockedBody), "seat limit") {
		t.Fatalf("expected 403 seat limit on Free org, got %d %s", blockedJoin.StatusCode, blockedBody)
	}

	// 6. Upgrade OpenUI Collective to Team (8 seats) -> contributor joins cleanly and switches active org!
	if err := srv.accounts.SetPlan(ctx, created.OrgID, "team", "active", "cus_oss_1", "sub_oss_1"); err != nil {
		t.Fatal(err)
	}
	joinRes := postFormCookies(t, ts, "/invite/"+invOut.Invite.Token, url.Values{"csrf": {contribCSRF}}, "application/json", contribSess)
	joinBody := readBody(t, joinRes)
	if joinRes.StatusCode != http.StatusOK {
		t.Fatalf("POST /invite join = %d %s", joinRes.StatusCode, joinBody)
	}
	contribOSSCookie := findCookie(joinRes.Cookies(), activeOrgCookie)
	if contribOSSCookie == nil {
		t.Fatal("POST /invite did not set active org cookie")
	}
	contribMe := readBody(t, getWithCookies(t, ts, "/auth/me", "application/json", contribSess, contribOSSCookie))
	if !strings.Contains(contribMe, created.OrgID) {
		t.Fatalf("contrib /auth/me = %s, want %s", contribMe, created.OrgID)
	}

	// 7. Security: tampered or cross-email step23_org cookie is ignored; switching to unauthorized org returns 403.
	stolenCookie := &http.Cookie{Name: activeOrgCookie, Value: ownerOrgCookie.Value}
	outsiderEmail := "outsider@gmail.com"
	outsiderP, _, err := srv.accounts.EnsureIdentityOrg(ctx, tenant.IdentityLogin{Email: outsiderEmail})
	if err != nil {
		t.Fatal(err)
	}
	outsiderMe := readBody(t, getWithCookies(t, ts, "/auth/me", "application/json", stepCookie(outsiderEmail), stolenCookie))
	if !strings.Contains(outsiderMe, outsiderP.OrgID) || strings.Contains(outsiderMe, created.OrgID) {
		t.Fatalf("cross-email org cookie was accepted! me=%s", outsiderMe)
	}
	unauthSwitch := postFormCookies(t, ts, "/app/orgs/switch", url.Values{
		"csrf":   {srv.csrfToken(outsiderEmail)},
		"org_id": {created.OrgID},
	}, "application/json", stepCookie(outsiderEmail))
	if unauthSwitch.StatusCode != http.StatusForbidden {
		t.Fatalf("unauthorized org switch = %d, want 403", unauthSwitch.StatusCode)
	}
	unauthSwitch.Body.Close()

	// 8. Contributor switches back to personal org and verifies safe next clamping.
	swRes := postFormCookies(t, ts, "/app/orgs/switch", url.Values{
		"csrf":   {contribCSRF},
		"org_id": {contribPersonal.OrgID},
		"next":   {"/s/some-org-specific-step"},
	}, "application/json", contribSess, contribOSSCookie)
	swBody := readBody(t, swRes)
	if swRes.StatusCode != http.StatusOK || !strings.Contains(swBody, contribPersonal.OrgID) || !strings.Contains(swBody, `"/app/dashboard"`) {
		t.Fatalf("POST /app/orgs/switch = %d %s", swRes.StatusCode, swBody)
	}
	contribPersonalCookie := findCookie(swRes.Cookies(), activeOrgCookie)
	contribMeAfterSw := readBody(t, getWithCookies(t, ts, "/auth/me", "application/json", contribSess, contribPersonalCookie))
	if !strings.Contains(contribMeAfterSw, contribPersonal.OrgID) {
		t.Fatalf("contrib /auth/me after switch = %s, want %s", contribMeAfterSw, contribPersonal.OrgID)
	}

	// 9. Multi-org OAuth 2.1 consent page lists both orgs and binds code to the selected org.
	verifier := "abcdefghijklmnopqrstuvwxyz0123456789_ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	chSum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(chSum[:])
	authQ := url.Values{
		"client_id":             {"23step-cli"},
		"redirect_uri":          {"http://127.0.0.1:43210/callback"},
		"response_type":         {"code"},
		"scope":                 {"runs:read runs:write"},
		"state":                 {"st1"},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
	}
	consentRes := getWithCookies(t, ts, "/oauth/authorize?"+authQ.Encode(), "text/html", contribSess, contribPersonalCookie)
	consentBody := readBody(t, consentRes)
	if consentRes.StatusCode != http.StatusOK || !strings.Contains(consentBody, `name="org_id"`) || !strings.Contains(consentBody, "OpenUI Collective") {
		t.Fatalf("OAuth consent missing multi-org selector: %d %s", consentRes.StatusCode, consentBody)
	}
	// Approve specifically for OpenUI Collective even though browser active org is personal.
	approveForm := url.Values{
		"csrf":                  {contribCSRF},
		"decision":              {"approve"},
		"org_id":                {created.OrgID},
		"client_id":             {"23step-cli"},
		"redirect_uri":          {"http://127.0.0.1:43210/callback"},
		"scope":                 {"runs:read runs:write"},
		"state":                 {"st1"},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
	}
	approveRes := postFormCookies(t, ts, "/oauth/authorize", approveForm, "text/html", contribSess, contribPersonalCookie)
	approveRes.Body.Close()
	if approveRes.StatusCode != http.StatusFound {
		t.Fatalf("POST /oauth/authorize = %d", approveRes.StatusCode)
	}
	cbURL, _ := url.Parse(approveRes.Header.Get("Location"))
	authCode := cbURL.Query().Get("code")
	if authCode == "" {
		t.Fatalf("missing auth code in redirect %q", approveRes.Header.Get("Location"))
	}
	tokRes := postFormCookies(t, ts, "/oauth/token", url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {authCode},
		"redirect_uri":  {"http://127.0.0.1:43210/callback"},
		"client_id":     {"23step-cli"},
		"code_verifier": {verifier},
	}, "application/json")
	tokBody := readBody(t, tokRes)
	if tokRes.StatusCode != http.StatusOK {
		t.Fatalf("POST /oauth/token = %d %s", tokRes.StatusCode, tokBody)
	}
	var tokOut struct {
		AccessToken string `json:"access_token"`
	}
	_ = json.Unmarshal([]byte(tokBody), &tokOut)
	// Verify the OAuth access token resolves to OpenUI Collective!
	meOAuthReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/auth/me", nil)
	meOAuthReq.Header.Set("Authorization", "Bearer "+tokOut.AccessToken)
	meOAuthRes, err := http.DefaultClient.Do(meOAuthReq)
	if err != nil {
		t.Fatal(err)
	}
	meOAuthBody := readBody(t, meOAuthRes)
	if meOAuthRes.StatusCode != http.StatusOK || !strings.Contains(meOAuthBody, created.OrgID) {
		t.Fatalf("OAuth /auth/me = %d %s, want %s", meOAuthRes.StatusCode, meOAuthBody, created.OrgID)
	}

	// 10. Revoking the invite link blocks future visitors with 410 Gone.
	revRes := postFormCookies(t, ts, "/app/orgs/invites/"+invOut.Invite.ID+"/revoke", url.Values{
		"csrf": {ownerCSRF},
	}, "application/json", ownerSess, ownerOrgCookie)
	revRes.Body.Close()
	if revRes.StatusCode != http.StatusOK {
		t.Fatalf("revoke invite = %d", revRes.StatusCode)
	}
	goneRes := getWithCookies(t, ts, "/invite/"+invOut.Invite.Token, "text/html")
	goneBody := readBody(t, goneRes)
	if goneRes.StatusCode != http.StatusGone || !strings.Contains(goneBody, "Invite link revoked") {
		t.Fatalf("revoked invite GET = %d %s", goneRes.StatusCode, goneBody)
	}

	// 11. Contributor leaves OpenUI Collective -> switches cleanly back to personal org and OAuth token stops working.
	leaveRes := postFormCookies(t, ts, "/app/orgs/leave", url.Values{
		"csrf":   {contribCSRF},
		"org_id": {created.OrgID},
	}, "application/json", contribSess, contribOSSCookie)
	leaveBody := readBody(t, leaveRes)
	if leaveRes.StatusCode != http.StatusOK || !strings.Contains(leaveBody, contribPersonal.OrgID) {
		t.Fatalf("POST /app/orgs/leave = %d %s", leaveRes.StatusCode, leaveBody)
	}
	meOAuthAfterLeaveReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/auth/me", nil)
	meOAuthAfterLeaveReq.Header.Set("Authorization", "Bearer "+tokOut.AccessToken)
	meOAuthAfterLeaveRes, err := http.DefaultClient.Do(meOAuthAfterLeaveReq)
	if err != nil {
		t.Fatal(err)
	}
	meOAuthAfterLeaveRes.Body.Close()
	if meOAuthAfterLeaveRes.StatusCode != http.StatusUnauthorized {
		t.Fatalf("OAuth token should fail after leaving org, got %d", meOAuthAfterLeaveRes.StatusCode)
	}

	// 12. Owner cannot leave directly until transferring ownership to another enabled member.
	if _, err := srv.accounts.AddOrgMembers(ctx, tenant.Principal{OrgID: created.OrgID, Email: ownerEmail}, "co-maintainer@gmail.com", true); err != nil {
		t.Fatal(err)
	}
	ownerLeaveFail := postFormCookies(t, ts, "/app/orgs/leave", url.Values{
		"csrf":   {ownerCSRF},
		"org_id": {created.OrgID},
	}, "application/json", ownerSess, ownerOrgCookie)
	if ownerLeaveFail.StatusCode != http.StatusBadRequest {
		t.Fatalf("owner leave before transfer = %d, want 400", ownerLeaveFail.StatusCode)
	}
	ownerLeaveFail.Body.Close()

	// Transfer ownership via Settings action -> now former owner can leave cleanly!
	txRes := postFormCookies(t, ts, "/app/settings", url.Values{
		"csrf":   {ownerCSRF},
		"action": {"org_transfer_owner"},
		"email":  {"co-maintainer@gmail.com"},
	}, "application/json", ownerSess, ownerOrgCookie)
	txRes.Body.Close()
	if txRes.StatusCode != http.StatusOK && txRes.StatusCode != http.StatusSeeOther {
		t.Fatalf("transfer ownership = %d", txRes.StatusCode)
	}
	ownerLeaveOK := postFormCookies(t, ts, "/app/orgs/leave", url.Values{
		"csrf":   {ownerCSRF},
		"org_id": {created.OrgID},
	}, "application/json", ownerSess, ownerOrgCookie)
	ownerLeaveBody := readBody(t, ownerLeaveOK)
	if ownerLeaveOK.StatusCode != http.StatusOK || !strings.Contains(ownerLeaveBody, personalP.OrgID) {
		t.Fatalf("former owner leave after transfer = %d %s", ownerLeaveOK.StatusCode, ownerLeaveBody)
	}

	// 13. A member with NO personal org who leaves their only org gets a fresh personal org automatically.
	soleMember := "onlyoss@gmail.com"
	if _, err := srv.accounts.AddOrgMembers(ctx, tenant.Principal{OrgID: created.OrgID, Email: "co-maintainer@gmail.com"}, soleMember, true); err != nil {
		t.Fatal(err)
	}
	soleLeave := postFormCookies(t, ts, "/app/orgs/leave", url.Values{
		"csrf":   {srv.csrfToken(soleMember)},
		"org_id": {created.OrgID},
	}, "application/json", stepCookie(soleMember))
	soleBody := readBody(t, soleLeave)
	if soleLeave.StatusCode != http.StatusOK {
		t.Fatalf("sole member leave = %d %s", soleLeave.StatusCode, soleBody)
	}
	var soleOut struct {
		NextOrgID string `json:"next_org_id"`
	}
	_ = json.Unmarshal([]byte(soleBody), &soleOut)
	if soleOut.NextOrgID == "" || soleOut.NextOrgID == created.OrgID {
		t.Fatalf("expected fresh fallback org after leaving only org, got %s", soleBody)
	}
}

func TestOrgSwitcherInviteAndLeaveBrowserE2E(t *testing.T) {
	t.Parallel()
	requireChrome(t)
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner, GoogleClient: "test-client.apps.googleusercontent.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })
	ctx := context.Background()

	ownerEmail := "founder@outlook.com"
	if _, _, err := srv.accounts.EnsureIdentityOrg(ctx, tenant.IdentityLogin{Email: ownerEmail}); err != nil {
		t.Fatal(err)
	}
	contribEmail := "contributor@gmail.com"
	if _, _, err := srv.accounts.EnsureIdentityOrg(ctx, tenant.IdentityLogin{Email: contribEmail}); err != nil {
		t.Fatal(err)
	}

	port, _, logBuf := launchChrome(t)
	ws := waitPage(t, port, logBuf)
	cdpCall(t, ws, "Emulation.clearDeviceMetricsOverride", map[string]any{})
	setChromeWindow(t, port, ws, 1280, 900)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(ownerEmail).Value, "url": ts.URL,
	})

	// 1. Founder opens Dashboard, opens org switcher, clicks "+ Create organization", creates "Hyperion OSS".
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/dashboard"})
	time.Sleep(350 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.querySelector('[data-org-switcher] .org-switch-btn') && window.__step23OrgSwitcherReady === true`)
	evalJS(t, ws, `document.querySelector('[data-org-switcher] .org-switch-btn').click()`)
	waitJS(t, ws, `document.querySelector('[data-org-menu]').hidden === false`)
	evalJS(t, ws, `document.querySelector('[data-org-create-open]').click()`)
	waitJS(t, ws, `!!document.querySelector('[data-org-create-dialog]') && (document.querySelector('[data-org-create-dialog]').open || document.querySelector('[data-org-create-dialog]').hasAttribute('open'))`)
	evalJS(t, ws, `(function(){
		var inp = document.querySelector('[data-org-create-input]');
		inp.value = 'Hyperion OSS';
		var btn = document.querySelector('[data-org-create-form] button[type="submit"]');
		btn.click();
	})()`)
	waitJS(t, ws, `location.pathname === '/app/organization' && document.querySelector('[data-org-switcher] .org-switch-name').textContent.trim() === 'Hyperion OSS'`)

	// Upgrade Hyperion OSS to Team so contributor can join.
	createdOrgID := evalJS(t, ws, `document.querySelector('[data-org-switcher]').getAttribute('data-org-id')`)
	if err := srv.accounts.SetPlan(ctx, createdOrgID, "team", "active", "cus_hyp", "sub_hyp"); err != nil {
		t.Fatal(err)
	}

	// 2. Founder creates a shareable invite link in Settings UI and sees the copyable URL.
	evalJS(t, ws, `(function(){
		var f = document.querySelector('.org-invite-create-form');
		f.querySelector('input[name="label"]').value = 'Open source contributors';
		f.querySelector('button[type="submit"]').click();
	})()`)
	waitJS(t, ws, `!!document.querySelector('[data-invite-url]') && document.querySelector('[data-invite-url]').textContent.indexOf('/invite/stinv_') >= 0`)
	inviteURL := evalJS(t, ws, `document.querySelector('[data-invite-url]').textContent.trim()`)
	saveShot(t, ws, "org-settings-invite-links.png")

	// 3. Switch browser cookies to contributor, open the invite link, and join Hyperion OSS.
	cdpCall(t, ws, "Network.clearBrowserCookies", map[string]any{})
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(contribEmail).Value, "url": ts.URL,
	})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": inviteURL})
	time.Sleep(350 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.body.textContent.indexOf('Join Hyperion OSS') >= 0 && !!document.querySelector('form[action^="/invite/"] button[type="submit"]')`)
	saveShot(t, ws, "org-invite-accept.png")
	evalJS(t, ws, `document.querySelector('form[action^="/invite/"] button[type="submit"]').click()`)
	waitJS(t, ws, `location.pathname === '/app/dashboard' && document.querySelector('[data-org-switcher] .org-switch-name').textContent.trim() === 'Hyperion OSS'`)

	// 4. Verify contributor sees both orgs in switcher, switches to personal org, then back to Hyperion OSS.
	evalJS(t, ws, `document.querySelector('[data-org-switcher] .org-switch-btn').click()`)
	waitJS(t, ws, `document.querySelectorAll('[data-org-menu] .org-switch-item').length === 2`)
	saveShot(t, ws, "org-switcher-open.png")
	evalJS(t, ws, `(function(){
		var btns = document.querySelectorAll('[data-org-menu] .org-switch-item');
		for (var i = 0; i < btns.length; i++) {
			if (btns[i].textContent.indexOf('contributor@gmail.com') >= 0) { btns[i].click(); return; }
		}
	})()`)
	waitJS(t, ws, `document.querySelector('[data-org-switcher] .org-switch-name').textContent.trim() === 'contributor@gmail.com'`)

	// Switch back to Hyperion OSS and check mobile zero horizontal overflow.
	evalJS(t, ws, `document.querySelector('[data-org-switcher] .org-switch-btn').click()`)
	waitJS(t, ws, `document.querySelector('[data-org-menu]').hidden === false`)
	evalJS(t, ws, `(function(){
		var btns = document.querySelectorAll('[data-org-menu] .org-switch-item');
		for (var i = 0; i < btns.length; i++) {
			if (btns[i].textContent.indexOf('Hyperion OSS') >= 0) { btns[i].click(); return; }
		}
	})()`)
	waitJS(t, ws, `document.querySelector('[data-org-switcher] .org-switch-name').textContent.trim() === 'Hyperion OSS'`)

	// 5. Contributor navigates to Organization and leaves Hyperion OSS via the confirmation modal.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/organization"})
	time.Sleep(350 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.querySelector('form[data-confirm-leave] button[type="submit"]')`)
	evalJS(t, ws, `document.querySelector('form[data-confirm-leave] button[type="submit"]').click()`)
	waitJS(t, ws, `!!document.getElementById('org-leave-dialog') && (document.getElementById('org-leave-dialog').open || document.getElementById('org-leave-dialog').hasAttribute('open'))`)
	evalJS(t, ws, `document.querySelector('[data-org-leave-accept]').click()`)
	waitJS(t, ws, `location.pathname === '/app/dashboard' && document.querySelector('[data-org-switcher] .org-switch-name').textContent.trim() === 'contributor@gmail.com'`)

	// 6. Check mobile viewport (390x844) has zero horizontal overflow with org switcher in topbar.
	setChromeWindow(t, port, ws, 390, 844)
	cdpCall(t, ws, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 390, "height": 844, "deviceScaleFactor": 1, "mobile": true,
		"screenWidth": 390, "screenHeight": 844,
	})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/dashboard"})
	time.Sleep(350 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.querySelector('[data-org-switcher]')`)
	if ov := evalJS(t, ws, `(document.documentElement.scrollWidth <= window.innerWidth) ? "ok" : ("overflow:" + document.documentElement.scrollWidth + ">" + window.innerWidth)`); ov != "ok" {
		t.Fatalf("mobile viewport overflow with org switcher: %s", ov)
	}
}
