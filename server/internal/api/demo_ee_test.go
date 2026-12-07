//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise

package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/server/internal/tenant"
)

func TestPublicDemoPageSubmitDBAndAdminTriage(t *testing.T) {
	srv, err := New(Config{
		Token:         testToken,
		MediaKey:      testMediaKey,
		Storage:       "local",
		LocalDir:      t.TempDir(),
		OwnerEmail:    "konrad@23step.com",
		SessionSecret: "demo-test-secret",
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
	noRedirect := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	// 1. Unauthenticated GET /demo works with zero cookies/auth, embeds Google Calendar,
	// includes all Google Form questions, and allows calendar.google.com in frame-src CSP.
	res, err := noRedirect.Get(ts.URL + "/demo")
	if err != nil {
		t.Fatal(err)
	}
	bodyBytes, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("anon GET /demo = %d, want 200; body=%s", res.StatusCode, string(bodyBytes))
	}
	html := string(bodyBytes)
	csp := res.Header.Get("Content-Security-Policy")
	if !strings.Contains(csp, "frame-src https://calendar.google.com https://calendar.app.google") {
		t.Fatalf("GET /demo CSP missing Google Calendar frame-src: %q", csp)
	}
	if strings.Contains(html, "docs.google.com/forms") {
		t.Fatal("GET /demo must not link to a Google Form")
	}
	for _, want := range []string{
		"Book a 23step demo",
		demoCalendarShortURL,
		demoCalendarEmbedURL,
		`name="contact_name"`,
		`name="work_email"`,
		`name="company_name"`,
		`name="features"`,
		`name="features_other"`,
		`name="agents"`,
		`name="agents_other"`,
		`name="use_cases"`,
		`name="use_cases_other"`,
		`name="team_size"`,
		`name="notes"`,
		"Visual replay &amp; shareable step links",
		"AI Session Plugins — Code Review &amp; QA",
		"Claude Code",
		"Reviewing AI PRs, verifying tests &amp; debugging faster",
		"2–10 engineers (Team)",
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("GET /demo HTML missing %q", want)
		}
	}

	// Extract stateless form_token from HTML.
	tokMatch := regexp.MustCompile(`name="form_token" value="([^"]+)"`).FindStringSubmatch(html)
	if len(tokMatch) != 2 || tokMatch[1] == "" {
		t.Fatal("GET /demo HTML missing form_token")
	}
	formToken := tokMatch[1]

	// 2. Redirect aliases & robots.txt.
	for _, alias := range []string{"/demo/", "/request-demo", "/book-demo"} {
		r, err := noRedirect.Get(ts.URL + alias)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		if r.StatusCode != http.StatusFound || r.Header.Get("Location") != "/demo" {
			t.Fatalf("GET %s = %d loc=%q, want 302 -> /demo", alias, r.StatusCode, r.Header.Get("Location"))
		}
	}
	robRes, err := noRedirect.Get(ts.URL + "/robots.txt")
	if err != nil {
		t.Fatal(err)
	}
	robRaw, _ := io.ReadAll(robRes.Body)
	robRes.Body.Close()
	if !strings.Contains(string(robRaw), "Allow: /demo\n") {
		t.Fatalf("/robots.txt missing Allow: /demo:\n%s", string(robRaw))
	}

	// 3. Cross-site POST, invalid form token, and honeypot are rejected without DB writes.
	crossReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/demo", strings.NewReader(url.Values{
		"form_token":   {formToken},
		"contact_name": {"Mallory"},
		"work_email":   {"mallory@evil.test"},
		"features":     {"visual_replay"},
		"use_cases":    {"pr_review"},
	}.Encode()))
	crossReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	crossReq.Header.Set("Origin", "https://evil.example")
	crossRes, err := noRedirect.Do(crossReq)
	if err != nil {
		t.Fatal(err)
	}
	crossRes.Body.Close()
	if crossRes.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-site POST /demo = %d, want 403", crossRes.StatusCode)
	}

	badTokRes, err := noRedirect.PostForm(ts.URL+"/demo", url.Values{
		"form_token":   {"bogus.token"},
		"contact_name": {"Alex Rivera"},
		"work_email":   {"alex@acme.dev"},
		"features":     {"visual_replay"},
		"use_cases":    {"pr_review"},
	})
	if err != nil {
		t.Fatal(err)
	}
	badTokRes.Body.Close()
	if badTokRes.StatusCode != http.StatusForbidden {
		t.Fatalf("bad token POST /demo = %d, want 403", badTokRes.StatusCode)
	}

	honeyRes, err := noRedirect.PostForm(ts.URL+"/demo", url.Values{
		"form_token":   {formToken},
		"website":      {"https://spam.invalid"},
		"contact_name": {"Spam Bot"},
		"work_email":   {"bot@spam.invalid"},
		"features":     {"visual_replay"},
		"use_cases":    {"pr_review"},
	})
	if err != nil {
		t.Fatal(err)
	}
	honeyRes.Body.Close()
	if honeyRes.StatusCode != http.StatusBadRequest {
		t.Fatalf("honeypot POST /demo = %d, want 400", honeyRes.StatusCode)
	}

	// 4. Missing required choices returns 400 inline validation error and preserves fields.
	invalidRes, err := noRedirect.PostForm(ts.URL+"/demo", url.Values{
		"form_token":   {formToken},
		"contact_name": {"Alex Rivera"},
		"work_email":   {"alex@acme.dev"},
		"company_name": {"Acme Robotics"},
	})
	if err != nil {
		t.Fatal(err)
	}
	invalidRaw, _ := io.ReadAll(invalidRes.Body)
	invalidRes.Body.Close()
	if invalidRes.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid POST /demo = %d, want 400", invalidRes.StatusCode)
	}
	if !strings.Contains(string(invalidRaw), "Acme Robotics") {
		t.Fatal("400 validation response did not preserve entered company_name")
	}

	// 5. Valid unauthenticated HTML POST publishes row to demo_requests DB table & redirects with signed receipt.
	submitForm := url.Values{
		"form_token":     {formToken},
		"contact_name":   {"Alex Rivera"},
		"work_email":     {"alex@acme.dev"},
		"company_name":   {"Acme Robotics"},
		"features":       {"visual_replay", "plugins_security", "mcp_server"},
		"features_other": {"Custom webhook export"},
		"agents":         {"claude_code", "cursor"},
		"use_cases":      {"pr_review", "security_audit"},
		"team_size":      {"mid_11_50"},
		"notes":          {"Walk through LastLook + Aegis on GitHub PRs."},
	}
	submitRes, err := noRedirect.PostForm(ts.URL+"/demo", submitForm)
	if err != nil {
		t.Fatal(err)
	}
	submitRes.Body.Close()
	loc := submitRes.Header.Get("Location")
	if submitRes.StatusCode != http.StatusSeeOther || !strings.HasPrefix(loc, "/demo?sent=demo_") || !strings.Contains(loc, "&sig=") {
		t.Fatalf("valid POST /demo = %d loc=%q, want 303 to /demo?sent=demo_...&sig=...", submitRes.StatusCode, loc)
	}
	u, err := url.Parse(loc)
	if err != nil {
		t.Fatal(err)
	}
	demoID := u.Query().Get("sent")

	// Following signed receipt renders confirmation summary with embedded calendar still present.
	confRes, err := noRedirect.Get(ts.URL + loc)
	if err != nil {
		t.Fatal(err)
	}
	confRaw, _ := io.ReadAll(confRes.Body)
	confRes.Body.Close()
	if confRes.StatusCode != http.StatusOK {
		t.Fatalf("GET signed receipt = %d, want 200", confRes.StatusCode)
	}
	confHTML := string(confRaw)
	for _, want := range []string{
		demoID,
		"Alex Rivera",
		"alex@acme.dev",
		"Acme Robotics",
		"Custom webhook export",
		"11–50 engineers",
		demoCalendarEmbedURL,
	} {
		if !strings.Contains(confHTML, want) {
			t.Fatalf("confirmation page missing %q", want)
		}
	}

	// Tampering with or omitting sig must NOT leak the stored demo request!
	forgedRes, err := noRedirect.Get(ts.URL + "/demo?sent=" + url.QueryEscape(demoID) + "&sig=forged")
	if err != nil {
		t.Fatal(err)
	}
	forgedRaw, _ := io.ReadAll(forgedRes.Body)
	forgedRes.Body.Close()
	if strings.Contains(string(forgedRaw), "alex@acme.dev") || strings.Contains(string(forgedRaw), "Acme Robotics") {
		t.Fatal("forged sig leaked stored demo_requests PII")
	}

	// Verify DB row directly.
	stored, err := srv.accounts.AdminGetDemoRequest(ctx, demoID)
	if err != nil {
		t.Fatalf("AdminGetDemoRequest: %v", err)
	}
	if stored.WorkEmail != "alex@acme.dev" || stored.CompanyName != "Acme Robotics" || stored.TeamSize != "mid_11_50" {
		t.Fatalf("DB row mismatch: %+v", stored)
	}

	// 6. Unauthenticated JSON POST /demo works from another IP (avoiding rate limit from earlier error tests).
	jsonReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/demo", strings.NewReader(`{
		"form_token": "`+formToken+`",
		"contact_name": "Jordan Park",
		"work_email": "jordan@beta.example",
		"company_name": "Beta Labs",
		"features": ["finops_analytics"],
		"use_cases": ["finops_spend"],
		"team_size": "enterprise_50_plus"
	}`))
	jsonReq.Header.Set("Content-Type", "application/json")
	jsonReq.Header.Set("Accept", "application/json")
	jsonReq.Header.Set("X-Forwarded-For", "198.51.100.42")
	jsonRes, err := noRedirect.Do(jsonReq)
	if err != nil {
		t.Fatal(err)
	}
	var jsonOut struct {
		OK          bool               `json:"ok"`
		DemoRequest tenant.DemoRequest `json:"demo_request"`
		CalendarURL string             `json:"calendar_url"`
	}
	if err := json.NewDecoder(jsonRes.Body).Decode(&jsonOut); err != nil {
		t.Fatalf("decode JSON POST /demo: %v", err)
	}
	jsonRes.Body.Close()
	if jsonRes.StatusCode != http.StatusCreated || !jsonOut.OK || jsonOut.DemoRequest.WorkEmail != "jordan@beta.example" || jsonOut.CalendarURL != demoCalendarShortURL {
		t.Fatalf("JSON POST /demo = %d %+v", jsonRes.StatusCode, jsonOut)
	}

	// 7. Signed-in GET /demo prefills account info and POST /demo attaches org_id.
	janeP, _, err := srv.accounts.EnsureIdentityOrg(ctx, tenant.OktaIdentityLogin("jane@acme.io", "https://acme.okta.com", "acme.io"))
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.RenameOrg(ctx, janeP, "Acme Cloud"); err != nil {
		t.Fatal(err)
	}
	janeJar, _ := cookiejar.New(nil)
	tsURL, _ := url.Parse(ts.URL)
	janeCookie := signSessionProfile(srv.sessionKey(), "jane@acme.io", "", "Jane Founder", time.Now().Add(time.Hour))
	janeJar.SetCookies(tsURL, []*http.Cookie{{Name: sessionCookie, Value: janeCookie, Path: "/"}})
	janeClient := &http.Client{
		Jar: janeJar,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	janeGetReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/demo", nil)
	janeGetReq.Header.Set("Accept", "application/json")
	janeGetRes, err := janeClient.Do(janeGetReq)
	if err != nil {
		t.Fatal(err)
	}
	var janePrefill struct {
		FormToken string         `json:"form_token"`
		Prefill   demoFormValues `json:"prefill"`
	}
	if err := json.NewDecoder(janeGetRes.Body).Decode(&janePrefill); err != nil {
		t.Fatal(err)
	}
	janeGetRes.Body.Close()
	if janePrefill.Prefill.WorkEmail != "jane@acme.io" || janePrefill.Prefill.CompanyName != "Acme Cloud" || janePrefill.Prefill.ContactName != "Jane Founder" {
		t.Fatalf("signed-in prefill mismatch: %+v", janePrefill.Prefill)
	}

	// 8. Admin billing tab displays demo requests and supports demo_request_status triage.
	adminJar, _ := cookiejar.New(nil)
	adminCookie := signSessionProfile(srv.sessionKey(), "konrad@23step.com", "", "Konrad Admin", time.Now().Add(time.Hour))
	adminJar.SetCookies(tsURL, []*http.Cookie{{Name: sessionCookie, Value: adminCookie, Path: "/"}})
	adminClient := &http.Client{
		Jar: adminJar,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	adminRes, err := adminClient.Get(ts.URL + "/app/admin?tab=billing")
	if err != nil {
		t.Fatal(err)
	}
	adminRaw, _ := io.ReadAll(adminRes.Body)
	adminRes.Body.Close()
	if adminRes.StatusCode != http.StatusOK {
		t.Fatalf("GET /app/admin?tab=billing = %d", adminRes.StatusCode)
	}
	adminHTML := string(adminRaw)
	if !strings.Contains(adminHTML, "Demo Requests (2)") || !strings.Contains(adminHTML, demoID) || !strings.Contains(adminHTML, "alex@acme.dev") {
		t.Fatal("admin billing tab missing submitted demo requests")
	}

	adminCSRF := srv.csrfToken("konrad@23step.com")
	triageRes, err := adminClient.PostForm(ts.URL+"/app/admin", url.Values{
		"csrf":            {adminCSRF},
		"action":          {"demo_request_status"},
		"return_tab":      {"billing"},
		"demo_request_id": {demoID},
		"status":          {"scheduled"},
		"admin_notes":     {"Booked 30m slot on Google Calendar"},
	})
	if err != nil {
		t.Fatal(err)
	}
	triageRes.Body.Close()
	if triageRes.StatusCode != http.StatusSeeOther {
		t.Fatalf("admin triage POST = %d, want 303", triageRes.StatusCode)
	}
	updated, err := srv.accounts.AdminGetDemoRequest(ctx, demoID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Status != "scheduled" || updated.AdminNotes != "Booked 30m slot on Google Calendar" {
		t.Fatalf("triage update did not persist: %+v", updated)
	}

	// 9. Per-IP rate limiter returns 429 after burst.
	hit429 := false
	for i := 0; i < demoPerIPBurst+3; i++ {
		r, _ := http.NewRequest(http.MethodPost, ts.URL+"/demo", strings.NewReader(`{"form_token":"`+formToken+`","contact_name":"Rate Test","work_email":"rate@example.com","features":["visual_replay"],"use_cases":["pr_review"]}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Forwarded-For", "203.0.113.99")
		resp, err := noRedirect.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode == http.StatusTooManyRequests {
			hit429 = true
			break
		}
	}
	if !hit429 {
		t.Fatal("expected per-IP rate limit 429 on POST /demo burst")
	}
}

func TestPublicDemoPageChromeLayoutAndSubmit(t *testing.T) {
	srv, err := New(Config{
		Token:         testToken,
		MediaKey:      testMediaKey,
		Storage:       "local",
		LocalDir:      t.TempDir(),
		OwnerEmail:    "konrad@23step.com",
		SessionSecret: "demo-chrome-secret",
		ServeApp:      "1",
		AppURL:        "https://app.23step.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	port, ws, logBuf := launchChrome(t)
	setChromeWindow(t, port, ws, 1360, 960)

	// Load /demo completely unauthenticated (no session cookie!).
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/demo"})
	time.Sleep(350 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.querySelector('form[action="/demo"]') !== null && document.querySelector('iframe.demo-calendar-iframe') !== null`)

	// Verify desktop layout has zero horizontal overflow and calendar iframe is visible side-by-side.
	desktopMetrics := evalJS(t, ws, `(function(){
		var iframe = document.querySelector('iframe.demo-calendar-iframe');
		var form = document.querySelector('form[action="/demo"]');
		return JSON.stringify({
			overflow: document.documentElement.scrollWidth > window.innerWidth,
			iframeSrc: iframe ? iframe.getAttribute('src') : '',
			iframeWidth: iframe ? Math.round(iframe.getBoundingClientRect().width) : 0,
			iframeHeight: iframe ? Math.round(iframe.getBoundingClientRect().height) : 0,
			formWidth: form ? Math.round(form.getBoundingClientRect().width) : 0
		});
	})()`)
	var dm struct {
		Overflow     bool   `json:"overflow"`
		IframeSrc    string `json:"iframeSrc"`
		IframeWidth  int    `json:"iframeWidth"`
		IframeHeight int    `json:"iframeHeight"`
		FormWidth    int    `json:"formWidth"`
	}
	if err := json.Unmarshal([]byte(desktopMetrics), &dm); err != nil {
		t.Fatalf("parse desktop metrics: %v (%s)", err, desktopMetrics)
	}
	if dm.Overflow {
		t.Fatalf("desktop /demo overflowed horizontally: %+v", dm)
	}
	if dm.IframeSrc != demoCalendarEmbedURL || dm.IframeWidth < 360 || dm.IframeHeight < 500 {
		t.Fatalf("calendar iframe not properly sized on desktop: %+v", dm)
	}

	// Verify mobile 390px layout has zero horizontal overflow.
	cdpCall(t, ws, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 390, "height": 844, "deviceScaleFactor": 1, "mobile": true,
	})
	time.Sleep(150 * time.Millisecond)
	mobOverflow := evalJS(t, ws, `document.documentElement.scrollWidth > window.innerWidth ? "overflow" : "ok"`)
	if mobOverflow != "ok" {
		t.Fatal("mobile 390px /demo overflowed horizontally")
	}
	cdpCall(t, ws, "Emulation.clearDeviceMetricsOverride", map[string]any{})
	time.Sleep(150 * time.Millisecond)

	// Fill and submit questionnaire interactively in Chrome with zero auth.
	evalJS(t, ws, `(function(){
		document.querySelector('input[name="contact_name"]').value = 'Taylor Brooks';
		document.querySelector('input[name="work_email"]').value = 'taylor@northstar.io';
		document.querySelector('input[name="company_name"]').value = 'Northstar AI';
		document.querySelector('input[name="features"][value="visual_replay"]').checked = true;
		document.querySelector('input[name="agents"][value="claude_code"]').checked = true;
		document.querySelector('input[name="use_cases"][value="pr_review"]').checked = true;
		document.querySelector('select[name="team_size"]').value = 'team_2_10';
		document.querySelector('textarea[name="notes"]').value = 'Interested in live overlay + LastLook PR reviews.';
		document.querySelector('form[action="/demo"] button[type="submit"]').click();
		return 'submitted';
	})()`)
	waitJS(t, ws, `location.search.includes('sent=demo_') && document.querySelector('.ent-confirm') !== null`)

	confirmText := evalJS(t, ws, `document.querySelector('.ent-confirm').innerText`)
	for _, want := range []string{"Taylor Brooks", "taylor@northstar.io", "Northstar AI", "2–10 engineers (Team)"} {
		if !strings.Contains(confirmText, want) {
			t.Fatalf("Chrome confirmation missing %q: %s", want, confirmText)
		}
	}

	// Verify persisted to DB.
	list, err := srv.accounts.AdminListDemoRequests(context.Background(), "all", 10)
	if err != nil || len(list) != 1 || list[0].WorkEmail != "taylor@northstar.io" {
		t.Fatalf("expected 1 persisted demo request from Chrome submit, got %+v err=%v", list, err)
	}
}
