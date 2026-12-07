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

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestExtraCreditPurchaseFlowWebhooksReturnSyncAndAdmin(t *testing.T) {
	var checkoutCalls []url.Values
	sessionsByID := map[string]string{}
	stripeMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, _, ok := r.BasicAuth()
		if !ok || user != "sk_test_credits" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/checkout/sessions":
			_ = r.ParseForm()
			checkoutCalls = append(checkoutCalls, r.PostForm)
			_, _ = w.Write([]byte(`{"url":"https://checkout.stripe.com/c/pay/cs_credits_mock"}`))
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/checkout/sessions/"):
			sid := strings.TrimPrefix(r.URL.Path, "/v1/checkout/sessions/")
			if body, ok := sessionsByID[sid]; ok {
				_, _ = w.Write([]byte(body))
				return
			}
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	defer stripeMock.Close()

	srv, err := New(Config{
		Token:                  testToken,
		MediaKey:               testMediaKey,
		Storage:                "local",
		LocalDir:               t.TempDir(),
		OwnerEmail:             "konrad@23step.com",
		GoogleClient:           "test-google-client",
		StripeSecret:           "sk_test_credits",
		StripeWebhook:          "whsec_credits_test",
		StripePrice:            "price_pro_20",
		StripePriceTeam:        "price_team_80",
		StripePriceCredits100:  "price_cr_100",
		StripePriceCredits300:  "price_cr_300",
		StripePriceCredits1000: "", // exercise inline price_data fallback on 1000-pack
		StripeAutoTax:          "1",
		StripeAPI:              stripeMock.URL,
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
	aliceClient := loginAs("alice@acme.io")
	bobClient := loginAs("bob@other.io")
	adminClient := loginAs("konrad@23step.com")
	adminCSRF := srv.csrfToken("konrad@23step.com")

	aliceP, err := srv.accounts.PrincipalForEmail(ctx, "alice@acme.io")
	if err != nil {
		t.Fatal(err)
	}
	bobP, err := srv.accounts.PrincipalForEmail(ctx, "bob@other.io")
	if err != nil {
		t.Fatal(err)
	}

	// 1. Auth & validation checks on POST /billing/credits/checkout.
	anonRes, err := http.PostForm(ts.URL+"/billing/credits/checkout", url.Values{"pack": {"credits_100"}})
	if err != nil {
		t.Fatal(err)
	}
	anonRes.Body.Close()
	if anonRes.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 unauthenticated, got %d", anonRes.StatusCode)
	}

	// Bearer API key (non-session) must be rejected with 403.
	aliceKey, _, err := srv.accounts.CreateKey(ctx, aliceP, "alice-cli", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	keyReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/billing/credits/checkout", strings.NewReader(`{"pack":"credits_100"}`))
	keyReq.Header.Set("Authorization", "Bearer "+aliceKey)
	keyReq.Header.Set("Content-Type", "application/json")
	keyRes, err := http.DefaultClient.Do(keyReq)
	if err != nil {
		t.Fatal(err)
	}
	keyRes.Body.Close()
	if keyRes.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for API key on credits checkout, got %d", keyRes.StatusCode)
	}

	badPackRes, err := aliceClient.PostForm(ts.URL+"/billing/credits/checkout", url.Values{"pack": {"credits_999"}})
	if err != nil {
		t.Fatal(err)
	}
	badPackRes.Body.Close()
	if badPackRes.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid pack, got %d", badPackRes.StatusCode)
	}

	// 2. Free-tier org can purchase credits_100 (configured Price ID) and credits_1000 (inline price_data).
	chk100Res, err := aliceClient.PostForm(ts.URL+"/billing/credits/checkout", url.Values{"pack": {"credits_100"}, "next": {"/app/marketplace"}})
	if err != nil {
		t.Fatal(err)
	}
	chk100Res.Body.Close()
	if chk100Res.StatusCode != http.StatusSeeOther || chk100Res.Header.Get("Location") != "https://checkout.stripe.com/c/pay/cs_credits_mock" {
		t.Fatalf("expected 303 Stripe checkout redirect, got %d loc=%q", chk100Res.StatusCode, chk100Res.Header.Get("Location"))
	}
	if len(checkoutCalls) != 1 {
		t.Fatalf("expected 1 checkout call, got %d", len(checkoutCalls))
	}
	c1 := checkoutCalls[0]
	if c1.Get("mode") != "payment" || c1.Get("line_items[0][price]") != "price_cr_100" || c1.Get("metadata[kind]") != "credit_pack" || c1.Get("metadata[org_id]") != aliceP.OrgID || c1.Get("metadata[pack_id]") != "credits_100" || c1.Get("customer_creation") != "always" || !strings.Contains(c1.Get("success_url"), "billing=credits_ok") || !strings.Contains(c1.Get("success_url"), "next=%2Fapp%2Fmarketplace") {
		t.Fatalf("unexpected credits_100 checkout form: %+v", c1)
	}

	// JSON checkout for credits_1000 exercises inline price_data fallback.
	req1000, _ := http.NewRequest(http.MethodPost, ts.URL+"/billing/credits/checkout", strings.NewReader(`{"pack":"credits_1000"}`))
	req1000.Header.Set("Content-Type", "application/json")
	req1000.Header.Set("Accept", "application/json")
	res1000, err := aliceClient.Do(req1000)
	if err != nil {
		t.Fatal(err)
	}
	var out1000 map[string]any
	_ = json.NewDecoder(res1000.Body).Decode(&out1000)
	res1000.Body.Close()
	if res1000.StatusCode != http.StatusOK || out1000["pack"] != "credits_1000" || out1000["credits"] != float64(1000) || out1000["price_usd"] != float64(120) {
		t.Fatalf("unexpected JSON credits_1000 checkout: status=%d out=%+v", res1000.StatusCode, out1000)
	}
	if checkoutCalls[1].Get("line_items[0][price_data][unit_amount]") != "12000" {
		t.Fatalf("expected inline price_data 12000 cents fallback, got %+v", checkoutCalls[1])
	}

	// 3. Exhaust Alice's 20/20 Free monthly credits and verify LastLook PR link returns 402 with Buy extra credits CTA.
	if _, _, _, err := srv.accounts.RecordOrgAICreditUsage(ctx, aliceP.OrgID, 20, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.accounts.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
		OrgID: aliceP.OrgID, PluginID: tenant.PluginLastLook, Status: "active", Enabled: true, EnabledSet: true,
		TriggerMode: tenant.TriggerModeOnDemand, IncludedMonthlyDocs: 20, SubscribedByEmail: "alice@acme.io",
	}); err != nil {
		t.Fatal(err)
	}
	createRunReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/runs", strings.NewReader(`{"run_name":"Fix checkout race","session_id":"sess_alice_credits","prompt":"Fix race","screen_w":800,"screen_h":600,"scale":1}`))
	createRunReq.Header.Set("Authorization", "Bearer "+aliceKey)
	createRunReq.Header.Set("Content-Type", "application/json")
	crRes, err := http.DefaultClient.Do(createRunReq)
	if err != nil {
		t.Fatal(err)
	}
	var cr contract.CreateRunResponse
	_ = json.NewDecoder(crRes.Body).Decode(&cr)
	crRes.Body.Close()
	finReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/runs/"+cr.RunID+"/finalize", strings.NewReader(`{"outcome":"completed"}`))
	finReq.Header.Set("Authorization", "Bearer "+aliceKey)
	finReq.Header.Set("Content-Type", "application/json")
	if fres, ferr := http.DefaultClient.Do(finReq); ferr == nil {
		fres.Body.Close()
	}
	lastlookShareID, err := srv.accounts.EnsureLastLookLink(ctx, aliceP.OrgID, "sess_alice_credits")
	if err != nil {
		t.Fatal(err)
	}

	wallReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/c/"+lastlookShareID, nil)
	wallReq.Header.Set("Accept", "text/html")
	wallRes, err := aliceClient.Do(wallReq)
	if err != nil {
		t.Fatal(err)
	}
	wallBytes, _ := io.ReadAll(wallRes.Body)
	wallRes.Body.Close()
	if wallRes.StatusCode != http.StatusPaymentRequired || !strings.Contains(string(wallBytes), "Buy extra credits →") || !strings.Contains(string(wallBytes), "#extra-credits") {
		t.Fatalf("expected 402 wall with Buy extra credits CTA, got status=%d", wallRes.StatusCode)
	}

	// 4. Signed webhook delivery:
	sendWebhook := func(payload string) (int, map[string]any) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/billing/webhook", strings.NewReader(payload))
		req.Header.Set("Stripe-Signature", signStripeWebhookTest("whsec_credits_test", payload, time.Now().Unix()))
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(res.Body).Decode(&out)
		return res.StatusCode, out
	}

	// (a) Unpaid checkout.session.completed must NOT grant credits.
	code, out := sendWebhook(`{"id":"evt_cp_unpaid","type":"checkout.session.completed","data":{"object":{"id":"cs_async_100","mode":"payment","payment_status":"unpaid","customer":"cus_alice_cr","metadata":{"kind":"credit_pack","org_id":"` + aliceP.OrgID + `","pack_id":"credits_100","purchased_by":"alice@acme.io"}}}}`)
	if code != http.StatusOK || out["credits_added"] != float64(0) {
		t.Fatalf("unpaid webhook must not add credits: code=%d out=%+v", code, out)
	}
	aliceOrg, _ := srv.accounts.Org(ctx, aliceP.OrgID)
	if aliceOrg.ExtraAICredits() != 0 {
		t.Fatalf("expected 0 extra credits after unpaid webhook, got %d", aliceOrg.ExtraAICredits())
	}

	// (b) checkout.session.async_payment_succeeded grants +100 credits, links customer, keeps Free plan intact!
	code, out = sendWebhook(`{"id":"evt_cp_async_paid","type":"checkout.session.async_payment_succeeded","data":{"object":{"id":"cs_async_100","mode":"payment","payment_status":"paid","payment_intent":"pi_100","amount_total":1500,"currency":"usd","customer":"cus_alice_cr","metadata":{"kind":"credit_pack","org_id":"` + aliceP.OrgID + `","pack_id":"credits_100","purchased_by":"alice@acme.io"}}}}`)
	if code != http.StatusOK || out["credit_pack"] != true || out["credits_added"] != float64(100) || out["extra_credits"] != float64(100) {
		t.Fatalf("expected +100 credits from async_payment_succeeded, got code=%d out=%+v", code, out)
	}
	aliceOrg, _ = srv.accounts.Org(ctx, aliceP.OrgID)
	if aliceOrg.ExtraAICredits() != 100 || aliceOrg.Plan != "free" || aliceOrg.StripeCustomer != "cus_alice_cr" || aliceOrg.StripeSub != "" {
		t.Fatalf("expected 100 extra credits on Free plan with linked customer, got %+v", aliceOrg)
	}

	// (c) Duplicate webhook with a DIFFERENT event ID but the SAME stripe_session_id must be idempotent!
	code, out = sendWebhook(`{"id":"evt_cp_replay_diff_id","type":"checkout.session.completed","data":{"object":{"id":"cs_async_100","mode":"payment","payment_status":"paid","amount_total":1500,"currency":"usd","customer":"cus_alice_cr","metadata":{"kind":"credit_pack","org_id":"` + aliceP.OrgID + `","pack_id":"credits_100"}}}}`)
	if code != http.StatusOK || out["credits_added"] != float64(0) || out["extra_credits"] != float64(100) {
		t.Fatalf("expected idempotent no-op for duplicate stripe_session_id, got code=%d out=%+v", code, out)
	}

	// 5. Marketplace JSON now shows ai_credits_extra=100 and ai_credits_remaining=100 (unblocked despite 20/20 monthly!).
	mpReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/marketplace", nil)
	mpReq.Header.Set("Accept", "application/json")
	mpRes, err := aliceClient.Do(mpReq)
	if err != nil {
		t.Fatal(err)
	}
	var mpOut map[string]any
	_ = json.NewDecoder(mpRes.Body).Decode(&mpOut)
	mpRes.Body.Close()
	if mpRes.StatusCode != http.StatusOK || mpOut["ai_credits_extra"] != float64(100) || mpOut["ai_credits_remaining"] != float64(100) {
		t.Fatalf("expected marketplace JSON to reflect 100 extra/remaining credits, got status=%d out=%+v", mpRes.StatusCode, mpOut)
	}

	// 6. Instant fulfillment on return redirect GET /app/billing?billing=credits_ok&pack=credits_300&session_id=cs_instant_300.
	sessionsByID["cs_instant_300"] = `{"id":"cs_instant_300","mode":"payment","payment_status":"paid","payment_intent":"pi_300","amount_total":4000,"currency":"usd","customer":"cus_alice_cr","metadata":{"kind":"credit_pack","org_id":"` + aliceP.OrgID + `","pack_id":"credits_300","purchased_by":"alice@acme.io"}}`
	// Cross-tenant spoofing check: Bob tries to claim Alice's session_id on /app/billing — MUST be ignored!
	bobRetRes, err := bobClient.Get(ts.URL + "/app/billing?billing=credits_ok&pack=credits_300&session_id=cs_instant_300")
	if err != nil {
		t.Fatal(err)
	}
	bobRetRes.Body.Close()
	bobOrgAfter, _ := srv.accounts.Org(ctx, bobP.OrgID)
	if bobOrgAfter.ExtraAICredits() != 0 {
		t.Fatalf("cross-org return session sync leaked credits to Bob: %d", bobOrgAfter.ExtraAICredits())
	}

	// Now Alice opens her return URL: immediately gets +300 -> 400 extra credits!
	retRes, err := aliceClient.Get(ts.URL + "/app/billing?billing=credits_ok&pack=credits_300&session_id=cs_instant_300&next=/app/marketplace")
	if err != nil {
		t.Fatal(err)
	}
	retBodyBytes, _ := io.ReadAll(retRes.Body)
	retRes.Body.Close()
	retHTML := string(retBodyBytes)
	if retRes.StatusCode != http.StatusOK || !strings.Contains(retHTML, "Added 300 extra AI credits!") || !strings.Contains(retHTML, "400 extra credits") || !strings.Contains(retHTML, "300 AI Credits") || !strings.Contains(retHTML, `href="/app/marketplace">Continue →</a>`) {
		t.Fatalf("expected return billing page to confirm +300 credits (400 total) and history, got status=%d", retRes.StatusCode)
	}
	aliceOrg, _ = srv.accounts.Org(ctx, aliceP.OrgID)
	if aliceOrg.ExtraAICredits() != 400 {
		t.Fatalf("expected 400 extra credits after return sync, got %d", aliceOrg.ExtraAICredits())
	}

	// 7. Enterprise org (unlimited credits) is rejected from buying extra credit packs.
	if err := srv.accounts.SetPlan(ctx, bobP.OrgID, "enterprise", "active", "cus_ent", "sub_ent"); err != nil {
		t.Fatal(err)
	}
	entReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/billing/credits/checkout", strings.NewReader(`{"pack":"credits_100"}`))
	entReq.Header.Set("Content-Type", "application/json")
	entReq.Header.Set("Accept", "application/json")
	entRes, err := bobClient.Do(entReq)
	if err != nil {
		t.Fatal(err)
	}
	entRes.Body.Close()
	if entRes.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for Enterprise org buying extra credits, got %d", entRes.StatusCode)
	}

	// 8. Admin adjusts Alice's extra credits (+50) and inspects Billing tab.
	adjRes, err := adminClient.PostForm(ts.URL+"/app/admin", url.Values{
		"csrf":    {adminCSRF},
		"action":  {"adjust_credits"},
		"org_id":  {aliceP.OrgID},
		"credits": {"50"},
		"note":    {"Support comp"},
	})
	if err != nil {
		t.Fatal(err)
	}
	adjRes.Body.Close()
	if adjRes.StatusCode != http.StatusSeeOther {
		t.Fatalf("expected 303 after admin adjust_credits, got %d", adjRes.StatusCode)
	}
	aliceOrg, _ = srv.accounts.Org(ctx, aliceP.OrgID)
	if aliceOrg.ExtraAICredits() != 450 {
		t.Fatalf("expected 450 extra credits after admin +50, got %d", aliceOrg.ExtraAICredits())
	}

	adminBillRes, err := adminClient.Get(ts.URL + "/app/admin?tab=billing")
	if err != nil {
		t.Fatal(err)
	}
	adminBillBytes, _ := io.ReadAll(adminBillRes.Body)
	adminBillRes.Body.Close()
	for _, want := range []string{"Extra AI Credit Packs", "credits_100", "price_cr_100", "credits_300", "price_cr_300", "credits_1000", "inline price_data"} {
		if !strings.Contains(string(adminBillBytes), want) {
			t.Fatalf("expected %q in admin billing tab", want)
		}
	}
}

func TestBillingExtraCreditsBrowserE2E(t *testing.T) {
	requireChrome(t)
	srv, err := New(Config{
		Token:                  testToken,
		MediaKey:               testMediaKey,
		Storage:                "local",
		LocalDir:               t.TempDir(),
		OwnerEmail:             testOwner,
		Team:                   testMember,
		GoogleClient:           "test-client.apps.googleusercontent.com",
		StripeSecret:           "sk_test_browser",
		StripePrice:            "price_pro_20",
		StripePriceTeam:        "price_team_80",
		StripePriceCredits100:  "price_cr_100",
		StripePriceCredits300:  "price_cr_300",
		StripePriceCredits1000: "price_cr_1000",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	ctx := context.Background()
	pOwner, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.SetPlan(ctx, pOwner.OrgID, "pro", "active", "cus_owner_pro", "sub_owner_pro"); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := srv.accounts.RecordOrgAICreditUsage(ctx, pOwner.OrgID, 150, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := srv.accounts.AddOrgExtraCredits(ctx, tenant.CreditPurchase{
		OrgID:           pOwner.OrgID,
		PackID:          "credits_300",
		Credits:         300,
		AmountCents:     4000,
		Currency:        "usd",
		Source:          "stripe",
		StripeSessionID: "cs_browser_demo_300",
		PurchasedBy:     testOwner,
		Note:            "Purchased 300 AI Credits",
	}); err != nil {
		t.Fatal(err)
	}

	port, ws, logBuf := launchChrome(t)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})

	// 1. Desktop view of /app/billing shows all 3 extra credit packs, balance, and purchase history.
	cdpCall(t, ws, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 1280, "height": 900, "deviceScaleFactor": 1, "mobile": false,
	})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/billing#extra-credits"})
	time.Sleep(1100 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.querySelectorAll('[data-credit-pack]').length === 3`)

	packsSummary := evalJS(t, ws, `Array.from(document.querySelectorAll('[data-credit-pack]')).map(el => el.getAttribute('data-credit-pack')).join(',')`)
	if packsSummary != "credits_100,credits_300,credits_1000" {
		t.Fatalf("unexpected rendered packs: %q", packsSummary)
	}
	sectionTop := evalJS(t, ws, `String(Math.round(document.querySelector('#extra-credits').getBoundingClientRect().top))`)
	if sectionTop == "" || strings.HasPrefix(sectionTop, "-") {
		t.Fatalf("expected #extra-credits heading visible below sticky topbar, got top=%q", sectionTop)
	}
	hasOverflow := evalJS(t, ws, `String(document.documentElement.scrollWidth > window.innerWidth + 1)`)
	if hasOverflow != "false" {
		t.Fatalf("unexpected horizontal overflow on desktop /app/billing")
	}
	saveShot(t, ws, "billing-extra-credits-desktop.png")

	// 2. Mobile viewport (390x844) stacks cleanly without horizontal overflow.
	cdpCall(t, ws, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 390, "height": 844, "deviceScaleFactor": 2, "mobile": true,
	})
	time.Sleep(350 * time.Millisecond)
	mobileOverflow := evalJS(t, ws, `String(document.documentElement.scrollWidth > window.innerWidth + 1)`)
	if mobileOverflow != "false" {
		t.Fatalf("unexpected horizontal overflow on mobile /app/billing")
	}
	saveShot(t, ws, "billing-extra-credits-mobile.png")

	// 3. Marketplace page shows +300 extra credits in the credits card and links to /app/billing#extra-credits.
	cdpCall(t, ws, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 1280, "height": 900, "deviceScaleFactor": 1, "mobile": false,
	})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/marketplace"})
	time.Sleep(1100 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.body.textContent.indexOf('+300 extra') >= 0 && !!document.querySelector('a[href="/app/billing#extra-credits"]')`)
	saveShot(t, ws, "marketplace-with-extra-credits.png")
}
