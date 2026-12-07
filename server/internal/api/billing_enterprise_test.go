package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/server/internal/tenant"
)

func TestBillingEnterpriseFormPrefillSubmitAndAdminInbox(t *testing.T) {
	srv, err := New(Config{
		Token:         testToken,
		MediaKey:      testMediaKey,
		Storage:       "local",
		LocalDir:      t.TempDir(),
		OwnerEmail:    "konrad@23step.com",
		SessionSecret: "enterprise-test-secret",
		GoogleClient:  "google-client-id.apps.googleusercontent.com",
		ServeApp:      "1",
		AppURL:        "https://app.23step.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	ctx := context.Background()

	// Seed a realistic corporate customer org on Team plan with Okta SSO, multiple
	// members/teams, active plugins, recent Claude Code + Cursor runs, and AI credits at cap.
	janeP, _, err := srv.accounts.EnsureIdentityOrg(ctx, tenant.OktaIdentityLogin("jane@acme.io", "https://acme.okta.com", "acme.io"))
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.RenameOrg(ctx, janeP, "Acme Engineering"); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.SetPlan(ctx, janeP.OrgID, "team", "active", "cus_acme_1", "sub_acme_1"); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.accounts.AddOrgMembers(ctx, janeP, "dev1@acme.io,dev2@acme.io,sec@acme.io", true); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.accounts.CreateTeam(ctx, janeP, "Platform"); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.accounts.CreateTeam(ctx, janeP, "Security"); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for _, pid := range []string{"lastlook", "aegis"} {
		if _, err := srv.accounts.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
			OrgID:             janeP.OrgID,
			PluginID:          pid,
			Status:            "active",
			SubscribedByEmail: "jane@acme.io",
		}); err != nil {
			t.Fatal(err)
		}
	}
	// Record 2 runs with different harnesses and exhaust Team's 600 AI credits so prefill signals fire.
	for _, tc := range []struct {
		id      string
		harness string
	}{
		{"run_ent_1", "claude-code"},
		{"run_ent_2", "cursor"},
	} {
		if err := srv.accounts.InsertRun(ctx, janeP, tenant.RunMeta{
			ID:        tc.id,
			OrgID:     janeP.OrgID,
			Name:      tc.id,
			Harness:   tc.harness,
			CreatedAt: now.Format(time.RFC3339),
		}); err != nil {
			t.Fatal(err)
		}
		if err := srv.accounts.InsertTraceEvents(ctx, janeP, []tenant.TraceEvent{{
			ID:       "ev_" + tc.id,
			RunID:    tc.id,
			Kind:     "tool",
			ToolName: "bash",
			Harness:  tc.harness,
			Ts:       now.Format(time.RFC3339),
		}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, _, err := srv.accounts.RecordOrgAICreditUsage(ctx, janeP.OrgID, 600, now); err != nil {
		t.Fatal(err)
	}

	makeClient := func(email, displayName string) *http.Client {
		jar, _ := cookiejar.New(nil)
		u, _ := url.Parse(ts.URL)
		jar.SetCookies(u, []*http.Cookie{{
			Name:  sessionCookie,
			Value: signSessionProfile(srv.sessionKey(), email, "", displayName, time.Now().Add(time.Hour)),
			Path:  "/",
		}})
		return &http.Client{
			Jar: jar,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}

	// 1. Unauthenticated access: HTML redirects to Google login with return path, JSON gets 401.
	anonClient := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	anonHTMLReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/billing/enterprise", nil)
	anonHTMLReq.Header.Set("Accept", "text/html")
	anonHTMLRes, err := anonClient.Do(anonHTMLReq)
	if err != nil {
		t.Fatal(err)
	}
	anonHTMLRes.Body.Close()
	if anonHTMLRes.StatusCode != http.StatusFound || !strings.Contains(anonHTMLRes.Header.Get("Location"), "/auth/start?next=%2Fapp%2Fbilling%2Fenterprise") {
		t.Fatalf("anon HTML /app/billing/enterprise = %d %q", anonHTMLRes.StatusCode, anonHTMLRes.Header.Get("Location"))
	}

	anonJSONReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/billing/enterprise", nil)
	anonJSONReq.Header.Set("Accept", "application/json")
	anonJSONRes, err := anonClient.Do(anonJSONReq)
	if err != nil {
		t.Fatal(err)
	}
	anonJSONRes.Body.Close()
	if anonJSONRes.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anon JSON /app/billing/enterprise = %d, want 401", anonJSONRes.StatusCode)
	}

	// 2. /app/billing replaces the external Google Form with the native /app/billing/enterprise route.
	janeClient := makeClient("jane@acme.io", "Jane Founder")
	billRes, err := janeClient.Get(ts.URL + "/app/billing")
	if err != nil {
		t.Fatal(err)
	}
	billHTML := readBody(t, billRes)
	if billRes.StatusCode != http.StatusOK {
		t.Fatalf("/app/billing status = %d", billRes.StatusCode)
	}
	if strings.Contains(billHTML, "docs.google.com/forms") {
		t.Fatalf("/app/billing should no longer link to external Google Form")
	}
	for _, want := range []string{`href="/app/billing/enterprise"`, "Enterprise (from $12K/yr)"} {
		if !strings.Contains(billHTML, want) {
			t.Fatalf("/app/billing missing %q", want)
		}
	}

	// 3. GET /app/billing/enterprise (JSON) verifies accurate server-side customer prefill + workspace snapshot.
	jsonReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/billing/enterprise", nil)
	jsonReq.Header.Set("Accept", "application/json")
	jsonRes, err := janeClient.Do(jsonReq)
	if err != nil {
		t.Fatal(err)
	}
	var prefillResp struct {
		CSRF     string                             `json:"csrf"`
		Prefill  enterpriseFormValues               `json:"prefill"`
		Snapshot tenant.EnterpriseWorkspaceSnapshot `json:"snapshot"`
	}
	if err := json.NewDecoder(jsonRes.Body).Decode(&prefillResp); err != nil {
		t.Fatal(err)
	}
	jsonRes.Body.Close()
	if jsonRes.StatusCode != http.StatusOK {
		t.Fatalf("JSON /app/billing/enterprise status = %d", jsonRes.StatusCode)
	}
	if prefillResp.Prefill.ContactName != "Jane Founder" ||
		prefillResp.Prefill.WorkEmail != "jane@acme.io" ||
		prefillResp.Prefill.CompanyName != "Acme Engineering" ||
		prefillResp.Prefill.SSOProvider != "okta" ||
		prefillResp.Prefill.SeatsNeeded != "10-25" {
		t.Fatalf("unexpected prefill values: %+v", prefillResp.Prefill)
	}
	if !prefillResp.Prefill.hasAgent("claude_code") || !prefillResp.Prefill.hasAgent("cursor") {
		t.Fatalf("expected detected agents claude_code and cursor, got %v", prefillResp.Prefill.CodingAgents)
	}
	if !prefillResp.Prefill.hasCapability("unlimited_credits") || !prefillResp.Prefill.hasCapability("sso_rbac") {
		t.Fatalf("expected pre-selected capabilities unlimited_credits and sso_rbac, got %v", prefillResp.Prefill.Capabilities)
	}
	if prefillResp.Snapshot.OrgID != janeP.OrgID ||
		prefillResp.Snapshot.Plan != "team" ||
		prefillResp.Snapshot.EnabledMembers != 4 ||
		prefillResp.Snapshot.TeamCount != 2 ||
		prefillResp.Snapshot.RunsLast31d != 2 ||
		prefillResp.Snapshot.AICreditsUsed != 600 ||
		len(prefillResp.Snapshot.ActivePlugins) != 2 {
		t.Fatalf("unexpected workspace snapshot: %+v", prefillResp.Snapshot)
	}

	// 4. GET /app/billing/enterprise (HTML) renders prefilled inputs and workspace snapshot.
	htmlRes, err := janeClient.Get(ts.URL + "/app/billing/enterprise")
	if err != nil {
		t.Fatal(err)
	}
	formHTML := readBody(t, htmlRes)
	if htmlRes.StatusCode != http.StatusOK {
		t.Fatalf("HTML /app/billing/enterprise status = %d", htmlRes.StatusCode)
	}
	for _, want := range []string{
		"Talk to us about Enterprise",
		"Prefilled from your workspace",
		`value="Jane Founder"`,
		`value="jane@acme.io"`,
		`value="Acme Engineering"`,
		"Detected from your runs",
		"Enterprise Governance Suite &amp; Attest",
		janeP.OrgID,
	} {
		if !strings.Contains(formHTML, want) {
			t.Fatalf("enterprise form HTML missing %q", want)
		}
	}

	// 5. CSRF and cross-site protections reject invalid POSTs.
	badCSRFRes, err := janeClient.PostForm(ts.URL+"/app/billing/enterprise", url.Values{
		"csrf":         {"bogus"},
		"contact_name": {"Jane Founder"},
		"work_email":   {"jane@acme.io"},
		"company_name": {"Acme Engineering"},
		"seats_needed": {"25-100"},
		"timeline":     {"immediate"},
	})
	if err != nil {
		t.Fatal(err)
	}
	badCSRFRes.Body.Close()
	if badCSRFRes.StatusCode != http.StatusForbidden {
		t.Fatalf("invalid csrf status = %d, want 403", badCSRFRes.StatusCode)
	}

	crossSiteReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/billing/enterprise", strings.NewReader(url.Values{
		"csrf":         {prefillResp.CSRF},
		"contact_name": {"Jane Founder"},
		"work_email":   {"jane@acme.io"},
		"company_name": {"Acme Engineering"},
		"seats_needed": {"25-100"},
		"timeline":     {"immediate"},
	}.Encode()))
	crossSiteReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	crossSiteReq.Header.Set("Origin", "https://evil.example")
	crossSiteRes, err := janeClient.Do(crossSiteReq)
	if err != nil {
		t.Fatal(err)
	}
	crossSiteRes.Body.Close()
	if crossSiteRes.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-site origin status = %d, want 403", crossSiteRes.StatusCode)
	}

	// 6. Validation failure re-renders 400 HTML with error alert and preserves user input.
	invalidRes, err := janeClient.PostForm(ts.URL+"/app/billing/enterprise", url.Values{
		"csrf":         {prefillResp.CSRF},
		"contact_name": {""},
		"work_email":   {"jane@acme.io"},
		"company_name": {"Acme Engineering"},
		"seats_needed": {"25-100"},
		"timeline":     {"immediate"},
		"notes":        {"Preserve this note please"},
	})
	if err != nil {
		t.Fatal(err)
	}
	invalidHTML := readBody(t, invalidRes)
	if invalidRes.StatusCode != http.StatusBadRequest {
		t.Fatalf("validation error status = %d, want 400", invalidRes.StatusCode)
	}
	if !strings.Contains(invalidHTML, "full name is required") || !strings.Contains(invalidHTML, "Preserve this note please") {
		t.Fatalf("expected inline validation error and preserved note in:\n%s", invalidHTML)
	}

	// 7. Valid form POST redirects to confirmation view and persists the inquiry.
	submitForm := url.Values{
		"csrf":               {prefillResp.CSRF},
		"contact_name":       {"Jane Founder"},
		"work_email":         {"jane@acme.io"},
		"company_name":       {"Acme Engineering"},
		"role_title":         {"VP of Engineering"},
		"seats_needed":       {"25-100"},
		"monthly_volume":     {"25k_100k"},
		"coding_agents":      {"claude_code", "cursor", "antigravity"},
		"capabilities":       {"unlimited_credits", "attest_governance", "sso_rbac", "custom_retention"},
		"retention_needs":    {"forever"},
		"sso_provider":       {"okta"},
		"deployment_model":   {"cloud_residency"},
		"timeline":           {"immediate"},
		"billing_preference": {"annual_invoice"},
		"notes":              {"Rolling out Attest and unlimited AI credits across 60 engineers in Q4."},
	}
	submitRes, err := janeClient.PostForm(ts.URL+"/app/billing/enterprise", submitForm)
	if err != nil {
		t.Fatal(err)
	}
	submitRes.Body.Close()
	loc := submitRes.Header.Get("Location")
	if submitRes.StatusCode != http.StatusSeeOther || !strings.HasPrefix(loc, "/app/billing/enterprise?sent=ent_") {
		t.Fatalf("submit redirect = %d %q", submitRes.StatusCode, loc)
	}
	inquiryID := strings.TrimPrefix(loc, "/app/billing/enterprise?sent=")

	confRes, err := janeClient.Get(ts.URL + loc)
	if err != nil {
		t.Fatal(err)
	}
	confHTML := readBody(t, confRes)
	if confRes.StatusCode != http.StatusOK {
		t.Fatalf("confirmation status = %d", confRes.StatusCode)
	}
	for _, want := range []string{
		"Thanks, Jane Founder",
		inquiryID,
		"25–100 seats",
		"Enterprise Governance Suite &amp; Attest",
		"Keep forever / legal hold",
		"Rolling out Attest and unlimited AI credits across 60 engineers in Q4.",
		"mailto:konradjanica@23step.com",
	} {
		if !strings.Contains(confHTML, want) {
			t.Fatalf("confirmation HTML missing %q", want)
		}
	}

	// 8. /app/billing now surfaces the submitted Enterprise inquiry status banner.
	billAfterRes, err := janeClient.Get(ts.URL + "/app/billing")
	if err != nil {
		t.Fatal(err)
	}
	billAfterHTML := readBody(t, billAfterRes)
	if !strings.Contains(billAfterHTML, "Enterprise request on file") || !strings.Contains(billAfterHTML, inquiryID) {
		t.Fatalf("expected Enterprise status banner on /app/billing, got:\n%s", billAfterHTML)
	}

	// 9. Admin /app/admin?tab=billing shows the Enterprise inquiry and allows status updates.
	adminClient := makeClient("konrad@23step.com", "Konrad")
	adminBillRes, err := adminClient.Get(ts.URL + "/app/admin?tab=billing")
	if err != nil {
		t.Fatal(err)
	}
	adminBillHTML := readBody(t, adminBillRes)
	if adminBillRes.StatusCode != http.StatusOK {
		t.Fatalf("/app/admin?tab=billing status = %d", adminBillRes.StatusCode)
	}
	for _, want := range []string{
		"Enterprise Inquiries (1)",
		"Jane Founder",
		"jane@acme.io",
		"Acme Engineering",
		inquiryID,
		"25–100 seats",
		"Rolling out Attest and unlimited AI credits",
	} {
		if !strings.Contains(adminBillHTML, want) {
			t.Fatalf("/app/admin?tab=billing missing %q", want)
		}
	}

	adminCSRF := srv.csrfToken("konrad@23step.com")
	triageReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/admin", strings.NewReader(url.Values{
		"csrf":        {adminCSRF},
		"action":      {"enterprise_inquiry_status"},
		"return_tab":  {"billing"},
		"inquiry_id":  {inquiryID},
		"status":      {"qualified"},
		"admin_notes": {"Call booked for Thursday"},
	}.Encode()))
	triageReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	triageReq.Header.Set("Accept", "application/json")
	triageRes, err := adminClient.Do(triageReq)
	if err != nil {
		t.Fatal(err)
	}
	triageBody, _ := io.ReadAll(triageRes.Body)
	triageRes.Body.Close()
	if triageRes.StatusCode != http.StatusOK || !strings.Contains(string(triageBody), `"qualified"`) {
		t.Fatalf("admin inquiry triage = %d %s", triageRes.StatusCode, string(triageBody))
	}
}

func TestBillingEnterpriseFormInChrome(t *testing.T) {
	requireChrome(t)
	srv, err := New(Config{
		Token:         testToken,
		MediaKey:      testMediaKey,
		Storage:       "local",
		LocalDir:      t.TempDir(),
		OwnerEmail:    "konrad@23step.com",
		SessionSecret: "enterprise-chrome-secret",
		GoogleClient:  "google-client-id.apps.googleusercontent.com",
		ServeApp:      "1",
		AppURL:        "https://app.23step.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	ctx := context.Background()
	janeP, _, err := srv.accounts.EnsureIdentityOrg(ctx, tenant.OktaIdentityLogin("jane@acme.io", "https://acme.okta.com", "acme.io"))
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.RenameOrg(ctx, janeP, "Acme Engineering"); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.SetPlan(ctx, janeP.OrgID, "team", "active", "cus_acme_chrome", "sub_acme_chrome"); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.accounts.AddOrgMembers(ctx, janeP, "dev1@acme.io,dev2@acme.io,sec@acme.io,lead@acme.io,qa@acme.io", true); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.accounts.CreateTeam(ctx, janeP, "Core Platform"); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.accounts.CreateTeam(ctx, janeP, "AppSec"); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for _, pid := range []string{"lastlook", "aegis", "stride"} {
		if _, err := srv.accounts.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
			OrgID:             janeP.OrgID,
			PluginID:          pid,
			Status:            "active",
			SubscribedByEmail: "jane@acme.io",
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct{ id, harness string }{
		{"run_chr_1", "claude-code"},
		{"run_chr_2", "cursor"},
	} {
		if err := srv.accounts.InsertRun(ctx, janeP, tenant.RunMeta{
			ID:        tc.id,
			OrgID:     janeP.OrgID,
			Name:      tc.id,
			Harness:   tc.harness,
			CreatedAt: now.Format(time.RFC3339),
		}); err != nil {
			t.Fatal(err)
		}
		if err := srv.accounts.InsertTraceEvents(ctx, janeP, []tenant.TraceEvent{{
			ID:       "ev_" + tc.id,
			RunID:    tc.id,
			Kind:     "tool",
			ToolName: "bash",
			Harness:  tc.harness,
			Ts:       now.Format(time.RFC3339),
		}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, _, err := srv.accounts.RecordOrgAICreditUsage(ctx, janeP.OrgID, 600, now); err != nil {
		t.Fatal(err)
	}

	shotDir := strings.TrimSpace(os.Getenv("STEP23_ENTERPRISE_SHOT_DIR"))
	captureShot := func(wsURL, filename string) {
		t.Helper()
		if shotDir == "" {
			return
		}
		if err := os.MkdirAll(shotDir, 0o755); err != nil {
			t.Fatal(err)
		}
		raw := cdpResult(t, wsURL, "Page.captureScreenshot", map[string]any{
			"format":                "png",
			"captureBeyondViewport": true,
		})
		var res struct {
			Data string `json:"data"`
		}
		if err := json.Unmarshal(raw, &res); err != nil {
			t.Fatalf("screenshot unmarshal: %v", err)
		}
		pngBytes, err := base64.StdEncoding.DecodeString(res.Data)
		if err != nil {
			t.Fatalf("screenshot base64: %v", err)
		}
		if err := os.WriteFile(filepath.Join(shotDir, filename), pngBytes, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	port, ws, logBuf := launchChrome(t)
	setChromeWindow(t, port, ws, 1360, 960)
	janeCookie := signSessionProfile(srv.sessionKey(), "jane@acme.io", "", "Jane Founder", time.Now().Add(time.Hour))
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": janeCookie, "url": ts.URL,
	})

	// 1. Open /app/billing and click the Enterprise CTA.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/billing"})
	time.Sleep(350 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.querySelector('a[href="/app/billing/enterprise"]') !== null`)
	captureShot(ws, "01_billing_page.png")

	// 2. Navigate via clicking the Enterprise CTA and verify prefilled values in Chrome DOM.
	evalJS(t, ws, `document.querySelector('a[href="/app/billing/enterprise"]').click(); "ok"`)
	waitJS(t, ws, `location.pathname === '/app/billing/enterprise' && document.querySelector('input[name="contact_name"]') !== null`)
	time.Sleep(350 * time.Millisecond)

	domState := evalJS(t, ws, `(function(){
      var q = function(s){ var el = document.querySelector(s); return el ? el.value : ''; };
      var checked = function(name){
        return Array.from(document.querySelectorAll('input[name="'+name+'"]:checked')).map(function(i){ return i.value; });
      };
      return JSON.stringify({
        contactName: q('input[name="contact_name"]'),
        workEmail: q('input[name="work_email"]'),
        companyName: q('input[name="company_name"]'),
        sso: q('select[name="sso_provider"]'),
        seats: q('select[name="seats_needed"]'),
        agents: checked('coding_agents'),
        capabilities: checked('capabilities')
      });
    })()`)
	var got struct {
		ContactName  string   `json:"contactName"`
		WorkEmail    string   `json:"workEmail"`
		CompanyName  string   `json:"companyName"`
		SSO          string   `json:"sso"`
		Seats        string   `json:"seats"`
		Agents       []string `json:"agents"`
		Capabilities []string `json:"capabilities"`
	}
	if err := json.Unmarshal([]byte(domState), &got); err != nil {
		t.Fatalf("parse domState %s: %v", domState, err)
	}
	if got.ContactName != "Jane Founder" || got.WorkEmail != "jane@acme.io" || got.CompanyName != "Acme Engineering" || got.SSO != "okta" {
		t.Fatalf("unexpected Chrome prefill state: %+v", got)
	}
	captureShot(ws, "02_enterprise_form_prefilled.png")

	// 3. Complete remaining questions and submit the form in Chrome.
	evalJS(t, ws, `(function(){
      document.querySelector('input[name="role_title"]').value = 'VP of Engineering';
      document.querySelector('select[name="seats_needed"]').value = '25-100';
      document.querySelector('select[name="monthly_volume"]').value = '25k_100k';
      var attest = document.querySelector('input[name="capabilities"][value="attest_governance"]');
      if (attest && !attest.checked) attest.click();
      var retCap = document.querySelector('input[name="capabilities"][value="custom_retention"]');
      if (retCap && !retCap.checked) retCap.click();
      document.querySelector('select[name="retention_needs"]').value = 'forever';
      document.querySelector('select[name="deployment_model"]').value = 'cloud_residency';
      document.querySelector('select[name="timeline"]').value = 'immediate';
      document.querySelector('textarea[name="notes"]').value = 'Need Attest SOC 2 reports, EU residency, and unlimited AI credits for 60 engineers.';
      document.querySelector('form[action="/app/billing/enterprise"] button[type="submit"]').click();
      return 'submitted';
    })()`)
	waitJS(t, ws, `location.search.indexOf('sent=ent_') !== -1 && document.querySelector('.ent-confirm') !== null`)
	time.Sleep(350 * time.Millisecond)
	confText := evalJS(t, ws, `document.querySelector('.ent-confirm').innerText`)
	if !strings.Contains(confText, "Thanks, Jane Founder") || !strings.Contains(confText, "25–100 seats") {
		t.Fatalf("unexpected confirmation text: %s", confText)
	}
	captureShot(ws, "03_enterprise_form_confirmed.png")

	// 4. Open /app/admin?tab=billing as @23step admin and verify the submitted inquiry renders cleanly.
	adminCookie := signSessionProfile(srv.sessionKey(), "konrad@23step.com", "", "Konrad", time.Now().Add(time.Hour))
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": adminCookie, "url": ts.URL,
	})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/admin?tab=billing"})
	time.Sleep(450 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.body.innerText.indexOf('Enterprise Inquiries (1)') !== -1 && document.body.innerText.indexOf('Jane Founder') !== -1`)
	captureShot(ws, "04_admin_billing_inquiries.png")
}
