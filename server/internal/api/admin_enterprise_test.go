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

func TestAdminEnterprisePlanConfigAPIAndEnforcement(t *testing.T) {
	stripeMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/checkout/sessions" {
			_, _ = w.Write([]byte(`{"url":"https://checkout.stripe.com/c/pay/cs_ent_credits_ok"}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer stripeMock.Close()

	srv, err := New(Config{
		Token:                 testToken,
		MediaKey:              testMediaKey,
		Storage:               "local",
		LocalDir:              t.TempDir(),
		OwnerEmail:            "konrad@23step.com",
		GoogleClient:          "test-google-client",
		StripeSecret:          "sk_test_ent_cfg",
		StripePrice:           "price_pro_20",
		StripePriceTeam:       "price_team_80",
		StripePriceCredits100: "price_cr_100",
		StripeAPI:             stripeMock.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.stripeClient = stripeMock.Client()
	srv.googleVerify = func(ctx context.Context, raw string) (string, error) { return raw, nil }
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	loginAs := func(email string) *http.Client {
		t.Helper()
		jar, _ := cookiejar.New(nil)
		cl := &http.Client{
			Jar: jar,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
		res, err := cl.Post(ts.URL+"/auth/google", "application/json", strings.NewReader(`{"id_token":"`+email+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("login %s status %d", email, res.StatusCode)
		}
		return cl
	}

	ctx := context.Background()
	aliceClient := loginAs("alice@bigco.io")
	adminClient := loginAs("konrad@23step.com")
	adminCSRF := srv.csrfToken("konrad@23step.com")

	aliceP, err := srv.accounts.PrincipalForEmail(ctx, "alice@bigco.io")
	if err != nil {
		t.Fatal(err)
	}
	aliceKey, _, err := srv.accounts.CreateKey(ctx, aliceP, "alice-cli", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Non-admin is forbidden from calling set_enterprise_plan.
	forbRes, err := aliceClient.PostForm(ts.URL+"/app/admin", url.Values{
		"csrf":                      {srv.csrfToken("alice@bigco.io")},
		"action":                    {"set_enterprise_plan"},
		"org_id":                    {aliceP.OrgID},
		"enterprise_seats":          {"50"},
		"enterprise_runs_per_month": {"50000"},
		"enterprise_ai_credits":     {"2000"},
	})
	if err != nil {
		t.Fatal(err)
	}
	forbRes.Body.Close()
	if forbRes.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin, got %d", forbRes.StatusCode)
	}

	// 2. Admin configures Enterprise plan via set_enterprise_plan (seats=2, runs=3, monthly_credits=10).
	entReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/admin", strings.NewReader(url.Values{
		"csrf":                      {adminCSRF},
		"action":                    {"set_enterprise_plan"},
		"return_tab":                {"billing"},
		"org_id":                    {aliceP.OrgID},
		"status":                    {"active"},
		"enterprise_seats":          {"2"},
		"enterprise_runs_per_month": {"3"},
		"enterprise_ai_credits":     {"10"},
	}.Encode()))
	entReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	entReq.Header.Set("Accept", "application/json")
	entRes, err := adminClient.Do(entReq)
	if err != nil {
		t.Fatal(err)
	}
	var entOut map[string]any
	_ = json.NewDecoder(entRes.Body).Decode(&entOut)
	entRes.Body.Close()
	if entRes.StatusCode != http.StatusOK || entOut["plan"] != "enterprise" ||
		entOut["enterprise_seats"] != float64(2) || entOut["enterprise_runs_per_month"] != float64(3) || entOut["enterprise_ai_credits"] != float64(10) {
		t.Fatalf("unexpected set_enterprise_plan JSON: status=%d out=%+v", entRes.StatusCode, entOut)
	}

	// 3. Verify run cap (3 runs/31d): first 3 runs succeed, 4th returns 429 plan limit exceeded.
	createRun := func(name string) int {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/runs", strings.NewReader(`{"screen_w":800,"screen_h":600,"scale":1,"run_name":"`+name+`"}`))
		req.Header.Set("Authorization", "Bearer "+aliceKey)
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		return res.StatusCode
	}
	for i := 1; i <= 3; i++ {
		if code := createRun("Ent Run"); code != http.StatusCreated && code != http.StatusOK {
			t.Fatalf("expected run #%d under Enterprise cap=3 to succeed, got %d", i, code)
		}
	}
	if code := createRun("Ent Run Blocked"); code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on 4th run exceeding Enterprise cap=3, got %d", code)
	}

	// 4. Verify seat cap (2 seats): 2nd member succeeds, 3rd member fails with seat limit reached.
	addMember := func(email string) int {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/admin", strings.NewReader(url.Values{
			"csrf":   {adminCSRF},
			"action": {"org_add_member"},
			"org_id": {aliceP.OrgID},
			"email":  {email},
		}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Accept", "application/json")
		res, err := adminClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		return res.StatusCode
	}
	if code := addMember("bob@bigco.io"); code != http.StatusOK {
		t.Fatalf("expected 2nd seat to succeed under Enterprise seats=2, got %d", code)
	}
	if code := addMember("carol@bigco.io"); code != http.StatusBadRequest {
		t.Fatalf("expected 3rd seat to fail under Enterprise seats=2, got %d", code)
	}

	// 5. Verify Billing page, Marketplace JSON, and Credit Pack checkout respect finite Enterprise monthly credits (10).
	billRes, err := aliceClient.Get(ts.URL + "/app/billing")
	if err != nil {
		t.Fatal(err)
	}
	billBytes, _ := io.ReadAll(billRes.Body)
	billRes.Body.Close()
	billHTML := string(billBytes)
	for _, want := range []string{"plan Enterprise", "3 / 3", "0 / 10", `Seats</span><strong class="billing-stat-val">2</strong>`, "data-credit-pack=\"credits_100\""} {
		if !strings.Contains(billHTML, want) {
			t.Fatalf("expected %q in Enterprise /app/billing HTML", want)
		}
	}

	mpReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/marketplace", nil)
	mpReq.Header.Set("Accept", "application/json")
	mpRes, err := aliceClient.Do(mpReq)
	if err != nil {
		t.Fatal(err)
	}
	var mpOut map[string]any
	_ = json.NewDecoder(mpRes.Body).Decode(&mpOut)
	mpRes.Body.Close()
	if mpRes.StatusCode != http.StatusOK || mpOut["ai_credits_limit"] != float64(10) || mpOut["ai_credits_remaining"] != float64(10) {
		t.Fatalf("expected marketplace JSON ai_credits_limit=10, got status=%d out=%+v", mpRes.StatusCode, mpOut)
	}

	// With finite monthly credits (10), Enterprise org IS allowed to buy extra credit packs!
	packReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/billing/credits/checkout", strings.NewReader(`{"pack":"credits_100"}`))
	packReq.Header.Set("Content-Type", "application/json")
	packReq.Header.Set("Accept", "application/json")
	packRes, err := aliceClient.Do(packReq)
	if err != nil {
		t.Fatal(err)
	}
	packRes.Body.Close()
	if packRes.StatusCode != http.StatusOK {
		t.Fatalf("expected Enterprise org with finite credits (10) to allow extra credit pack purchase, got %d", packRes.StatusCode)
	}

	// 6. Verify Admin Org Inspector & Admin Billing tab render configured Enterprise values.
	inspRes, err := adminClient.Get(ts.URL + "/app/admin?tab=orgs&org=" + aliceP.OrgID)
	if err != nil {
		t.Fatal(err)
	}
	inspBytes, _ := io.ReadAll(inspRes.Body)
	inspRes.Body.Close()
	inspHTML := string(inspBytes)
	for _, want := range []string{
		"Enterprise plan limits",
		`name="enterprise_seats"`,
		`name="enterprise_runs_per_month"`,
		`name="enterprise_ai_credits"`,
		"2 / 2",
		"3 / 3",
		"0 / 10",
	} {
		if !strings.Contains(inspHTML, want) {
			t.Fatalf("expected %q in Admin Org Inspector HTML", want)
		}
	}

	adminBillRes, err := adminClient.Get(ts.URL + "/app/admin?tab=billing")
	if err != nil {
		t.Fatal(err)
	}
	adminBillBytes, _ := io.ReadAll(adminBillRes.Body)
	adminBillRes.Body.Close()
	adminBillHTML := string(adminBillBytes)
	for _, want := range []string{
		"Configure Enterprise Plan",
		"Monthly Credits",
		"Enterprise Organization",
		aliceP.OrgID,
	} {
		if !strings.Contains(adminBillHTML, want) {
			t.Fatalf("expected %q in Admin Billing tab HTML", want)
		}
	}

	// 7. Resetting Enterprise limits to 0 via set_plan restores unlimited runs, seats, and credits.
	resetReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/admin", strings.NewReader(url.Values{
		"csrf":                      {adminCSRF},
		"action":                    {"set_plan"},
		"org_id":                    {aliceP.OrgID},
		"plan":                      {"enterprise"},
		"status":                    {"active"},
		"enterprise_seats":          {"0"},
		"enterprise_runs_per_month": {"0"},
		"enterprise_ai_credits":     {"0"},
	}.Encode()))
	resetReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resetReq.Header.Set("Accept", "application/json")
	resetRes, err := adminClient.Do(resetReq)
	if err != nil {
		t.Fatal(err)
	}
	resetRes.Body.Close()
	if resetRes.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 resetting enterprise limits to 0, got %d", resetRes.StatusCode)
	}
	if code := createRun("Ent Run Unlimited"); code != http.StatusCreated && code != http.StatusOK {
		t.Fatalf("expected 4th run to succeed after resetting Enterprise runs to 0 (unlimited), got %d", code)
	}
	if code := addMember("carol@bigco.io"); code != http.StatusOK {
		t.Fatalf("expected 3rd member to succeed after resetting Enterprise seats to 0 (unlimited), got %d", code)
	}
	// Unlimited Enterprise credits once again rejects extra credit pack purchase.
	packUnlimReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/billing/credits/checkout", strings.NewReader(`{"pack":"credits_100"}`))
	packUnlimReq.Header.Set("Content-Type", "application/json")
	packUnlimReq.Header.Set("Accept", "application/json")
	packUnlimRes, err := aliceClient.Do(packUnlimReq)
	if err != nil {
		t.Fatal(err)
	}
	packUnlimRes.Body.Close()
	if packUnlimRes.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 buying credit packs when Enterprise credits are unlimited (0), got %d", packUnlimRes.StatusCode)
	}

	// 8. Admin create_org with plan=enterprise saves custom initial limits atomically.
	createOrgReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/admin", strings.NewReader(url.Values{
		"csrf":                      {adminCSRF},
		"action":                    {"create_org"},
		"org_name":                  {"MegaCorp"},
		"owner_email":               {"cto@megacorp.io"},
		"plan":                      {"enterprise"},
		"enterprise_seats":          {"25"},
		"enterprise_runs_per_month": {"50000"},
		"enterprise_ai_credits":     {"2500"},
	}.Encode()))
	createOrgReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	createOrgReq.Header.Set("Accept", "application/json")
	createOrgRes, err := adminClient.Do(createOrgReq)
	if err != nil {
		t.Fatal(err)
	}
	var createdOut struct {
		Org tenant.Org `json:"org"`
	}
	_ = json.NewDecoder(createOrgRes.Body).Decode(&createdOut)
	createOrgRes.Body.Close()
	if createOrgRes.StatusCode != http.StatusOK || createdOut.Org.Plan != "enterprise" ||
		createdOut.Org.EnterpriseSeats != 25 || createdOut.Org.EnterpriseRunsPerMonth != 50000 || createdOut.Org.EnterpriseAICredits != 2500 {
		t.Fatalf("unexpected create_org enterprise result: status=%d org=%+v", createOrgRes.StatusCode, createdOut.Org)
	}

	// 9. Validation rejects negative and non-integer inputs.
	badNegReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/admin", strings.NewReader(url.Values{
		"csrf":             {adminCSRF},
		"action":           {"set_enterprise_plan"},
		"org_id":           {aliceP.OrgID},
		"enterprise_seats": {"-5"},
	}.Encode()))
	badNegReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	badNegReq.Header.Set("Accept", "application/json")
	badNegRes, err := adminClient.Do(badNegReq)
	if err != nil {
		t.Fatal(err)
	}
	badNegRes.Body.Close()
	if badNegRes.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for negative enterprise_seats, got %d", badNegRes.StatusCode)
	}

	badAlphaReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/admin", strings.NewReader(url.Values{
		"csrf":                  {adminCSRF},
		"action":                {"set_enterprise_plan"},
		"org_id":                {aliceP.OrgID},
		"enterprise_ai_credits": {"abc"},
	}.Encode()))
	badAlphaReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	badAlphaReq.Header.Set("Accept", "application/json")
	badAlphaRes, err := adminClient.Do(badAlphaReq)
	if err != nil {
		t.Fatal(err)
	}
	badAlphaRes.Body.Close()
	if badAlphaRes.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for non-integer enterprise_ai_credits, got %d", badAlphaRes.StatusCode)
	}
}

func TestAdminEnterprisePlanConfigBrowserE2E(t *testing.T) {
	requireChrome(t)
	srv, err := New(Config{
		Token:           testToken,
		MediaKey:        testMediaKey,
		Storage:         "local",
		LocalDir:        t.TempDir(),
		OwnerEmail:      testOwner,
		AdminEmails:     testOwner,
		Team:            testMember,
		GoogleClient:    "test-client.apps.googleusercontent.com",
		StripeSecret:    "sk_test_ent_browser",
		StripePrice:     "price_pro_20",
		StripePriceTeam: "price_team_80",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	ctx := context.Background()
	acmeOrg, err := srv.accounts.AdminCreateOrg(ctx, testOwner, "Acme Enterprise", "ceo@acme-ent.io", "free")
	if err != nil {
		t.Fatal(err)
	}

	port, ws, logBuf := launchChrome(t)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})

	// 1. Open Org Inspector on desktop for Acme Enterprise (currently Free).
	cdpCall(t, ws, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 1280, "height": 900, "deviceScaleFactor": 1, "mobile": false,
	})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/admin?tab=orgs&org=" + acmeOrg.ID})
	time.Sleep(1000 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.querySelector('form[data-admin-plan-form] select[data-admin-plan-select]')`)

	// Switching Tier select to "enterprise" dynamically reveals & enables Enterprise limit inputs.
	evalJS(t, ws, `
		(function() {
			var form = document.querySelector('form[data-admin-plan-form]');
			var sel = form.querySelector('select[data-admin-plan-select]');
			sel.value = 'enterprise';
			sel.dispatchEvent(new Event('change', {bubbles: true}));
			return 'ok';
		})()
	`)
	waitJS(t, ws, `!document.querySelector('form[data-admin-plan-form] [data-admin-ent-fields]').hidden && !document.querySelector('form[data-admin-plan-form] input[name="enterprise_seats"]').disabled`)

	// Fill seats=25, runs=50000, monthly credits=2500 and submit Save subscription.
	evalJS(t, ws, `
		(function() {
			var form = document.querySelector('form[data-admin-plan-form]');
			form.querySelector('input[name="enterprise_seats"]').value = '25';
			form.querySelector('input[name="enterprise_runs_per_month"]').value = '50000';
			form.querySelector('input[name="enterprise_ai_credits"]').value = '2500';
			form.querySelector('button[type="submit"]').click();
			return 'submitted';
		})()
	`)
	time.Sleep(900 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.body.textContent.indexOf('seats: 25') >= 0 && document.querySelector('form[data-admin-plan-form] input[name="enterprise_seats"]').value === '25'`)

	hasOverflow := evalJS(t, ws, `String(document.documentElement.scrollWidth > window.innerWidth + 1)`)
	if hasOverflow != "false" {
		t.Fatalf("unexpected horizontal overflow on desktop Admin Org Inspector")
	}
	evalJS(t, ws, `document.querySelector('form[data-admin-plan-form]').closest('section.card').scrollIntoView({block: 'start'}); 'ok'`)
	time.Sleep(200 * time.Millisecond)
	saveShot(t, ws, "admin-enterprise-inspector-desktop.png")

	// 2. Navigate to Stripe & Billing tab -> verify Configure Enterprise Plan panel & table.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/admin?tab=billing&org=" + acmeOrg.ID})
	time.Sleep(1000 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.querySelector('[data-admin-enterprise-panel]') && document.querySelector('input[data-ent-seats]').value === '25' && document.querySelector('input[data-ent-runs]').value === '50000' && document.querySelector('input[data-ent-credits]').value === '2500'`)

	// Update via the Billing tab Enterprise form to 40 seats, 75000 runs, 4000 monthly credits.
	evalJS(t, ws, `
		(function() {
			var form = document.querySelector('form[data-admin-ent-config-form]');
			form.querySelector('input[data-ent-seats]').value = '40';
			form.querySelector('input[data-ent-runs]').value = '75000';
			form.querySelector('input[data-ent-credits]').value = '4000';
			form.querySelector('button[type="submit"]').click();
			return 'submitted';
		})()
	`)
	time.Sleep(900 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.body.textContent.indexOf('seats: 40') >= 0 && document.body.textContent.indexOf('75,000') >= 0 && document.body.textContent.indexOf('4,000') >= 0`)

	billOverflow := evalJS(t, ws, `String(document.documentElement.scrollWidth > window.innerWidth + 1)`)
	if billOverflow != "false" {
		t.Fatalf("unexpected horizontal overflow on desktop Admin Billing tab")
	}
	evalJS(t, ws, `document.querySelector('[data-admin-enterprise-panel]').scrollIntoView({block: 'start'}); 'ok'`)
	time.Sleep(200 * time.Millisecond)
	saveShot(t, ws, "admin-enterprise-billing-desktop.png")

	// Verify DB persisted the browser-submitted Enterprise configuration.
	savedOrg, err := srv.accounts.Org(ctx, acmeOrg.ID)
	if err != nil {
		t.Fatal(err)
	}
	if savedOrg.Plan != "enterprise" || savedOrg.EnterpriseSeats != 40 || savedOrg.EnterpriseRunsPerMonth != 75000 || savedOrg.EnterpriseAICredits != 4000 {
		t.Fatalf("unexpected saved Enterprise org after browser submit: %+v", savedOrg)
	}

	// 3. Mobile viewport (390x844) stacks cleanly without horizontal overflow.
	cdpCall(t, ws, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 390, "height": 844, "deviceScaleFactor": 2, "mobile": true,
	})
	time.Sleep(350 * time.Millisecond)
	evalJS(t, ws, `document.querySelector('[data-admin-enterprise-panel]').scrollIntoView({block: 'start'}); 'ok'`)
	time.Sleep(200 * time.Millisecond)
	mobileOverflow := evalJS(t, ws, `String(document.documentElement.scrollWidth > window.innerWidth + 1)`)
	if mobileOverflow != "false" {
		t.Fatalf("unexpected horizontal overflow on mobile Admin Billing tab")
	}
	saveShot(t, ws, "admin-enterprise-billing-mobile.png")
}
