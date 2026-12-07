package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/server/internal/tenant"
)

func signStripeWebhookTest(secret, body string, ts int64) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(strconv.FormatInt(ts, 10)))
	mac.Write([]byte("."))
	mac.Write([]byte(body))
	return "t=" + strconv.FormatInt(ts, 10) + ",v1=" + hex.EncodeToString(mac.Sum(nil))
}

func TestAdminDomainAccessOrgsPerspectiveStepsStorageAndStripe(t *testing.T) {
	// Mock Stripe API server supporting Checkout, Billing Portal, Customer Lookup, and Subscription Sync.
	var checkoutCalls []url.Values
	var portalCalls []url.Values
	stripeMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, _, ok := r.BasicAuth()
		if !ok || user != "sk_test_live_ready" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/checkout/sessions":
			_ = r.ParseForm()
			checkoutCalls = append(checkoutCalls, r.PostForm)
			_, _ = w.Write([]byte(`{"url":"https://checkout.stripe.com/c/pay/cs_test_ok"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/billing_portal/sessions":
			_ = r.ParseForm()
			portalCalls = append(portalCalls, r.PostForm)
			_, _ = w.Write([]byte(`{"url":"https://billing.stripe.com/p/session/bps_test_ok"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/customers":
			if r.URL.Query().Get("email") == "alice@acme.io" {
				_, _ = w.Write([]byte(`{"data":[{"id":"cus_alice_auto"}]}`))
				return
			}
			_, _ = w.Write([]byte(`{"data":[]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/subscriptions":
			if r.URL.Query().Get("customer") == "cus_alice_auto" {
				_, _ = w.Write([]byte(`{"data":[{"id":"sub_alice_sync","customer":"cus_alice_auto","status":"active","items":{"data":[{"price":{"id":"price_team_80"}}]}}]} `))
				return
			}
			_, _ = w.Write([]byte(`{"data":[]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer stripeMock.Close()

	dir := t.TempDir()
	srv, err := New(Config{
		Token:           testToken,
		MediaKey:        testMediaKey,
		Storage:         "local",
		LocalDir:        dir,
		OwnerEmail:      "konrad@23step.com",
		GoogleClient:    "test-google-client",
		StripeSecret:    "sk_test_live_ready",
		StripeWebhook:   "whsec_live_ready",
		StripePrice:     "price_pro_20",
		StripePriceTeam: "price_team_80",
		StripeAPI:       stripeMock.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.stripeClient = stripeMock.Client()
	srv.googleVerify = func(ctx context.Context, raw string) (string, error) {
		return raw, nil
	}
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

	// 1. Domain access checks: non-@23step accounts are forbidden, subdomain & @23step.com automatically get access.
	outsiderClient := loginAs("alice@acme.io")
	for _, spoof := range []string{"evil@not23step.com", "evil@23step.com.attacker.org"} {
		if is23StepAdminDomain(spoof) {
			t.Fatalf("spoofed domain %q accepted as admin", spoof)
		}
	}
	if !is23StepAdminDomain("konrad@23step.com") || !is23StepAdminDomain("ops@staff.23step.com") {
		t.Fatal("expected @23step.com and @*.23step.com to be recognized as admin domains")
	}

	forbiddenRes, err := outsiderClient.Get(ts.URL + "/app/admin")
	if err != nil {
		t.Fatal(err)
	}
	forbiddenRes.Body.Close()
	if forbiddenRes.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for non-@23step user, got %d", forbiddenRes.StatusCode)
	}

	// Teammate on @23step.com automatically gets admin dashboard access without manual config.
	staffClient := loginAs("teammate@23step.com")
	staffRes, err := staffClient.Get(ts.URL + "/app/admin")
	if err != nil {
		t.Fatal(err)
	}
	staffHTML, _ := io.ReadAll(staffRes.Body)
	staffRes.Body.Close()
	if staffRes.StatusCode != http.StatusOK || !strings.Contains(string(staffHTML), "Admin Dashboard") {
		t.Fatalf("expected 200 Admin Dashboard for teammate@23step.com, got %d", staffRes.StatusCode)
	}
	if !strings.Contains(string(staffHTML), `href="/app/admin" aria-current="page"`) {
		t.Fatal("expected Admin nav link highlighted on /app/admin")
	}

	adminClient := loginAs("konrad@23step.com")
	adminCSRF := srv.csrfToken("konrad@23step.com")

	// Seed a private step owned by alice@acme.io in her own org.
	aliceP, err := srv.accounts.PrincipalForEmail(context.Background(), "alice@acme.io")
	if err != nil {
		t.Fatal(err)
	}
	aliceKey, _, err := srv.accounts.CreateKey(context.Background(), aliceP, "alice-cli", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	createRunReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/runs", strings.NewReader(`{"screen_w":800,"screen_h":600,"scale":1,"run_name":"Alice Secret Agent Run","prompt":"Fix private customer bug"}`))
	createRunReq.Header.Set("Authorization", "Bearer "+aliceKey)
	createRunReq.Header.Set("Content-Type", "application/json")
	createRunRes, err := http.DefaultClient.Do(createRunReq)
	if err != nil {
		t.Fatal(err)
	}
	var createdRun struct {
		RunID string `json:"run_id"`
	}
	_ = json.NewDecoder(createRunRes.Body).Decode(&createdRun)
	createRunRes.Body.Close()
	if createdRun.RunID == "" {
		t.Fatal("expected alice run_id")
	}

	// 2. Stripe Checkout (Team tier) & Customer Portal for Alice.
	checkoutForm := url.Values{"plan": {"team"}}
	chkRes, err := outsiderClient.PostForm(ts.URL+"/billing/checkout", checkoutForm)
	if err != nil {
		t.Fatal(err)
	}
	chkRes.Body.Close()
	if chkRes.StatusCode != http.StatusSeeOther || chkRes.Header.Get("Location") != "https://checkout.stripe.com/c/pay/cs_test_ok" {
		t.Fatalf("checkout redirect got %d loc=%q", chkRes.StatusCode, chkRes.Header.Get("Location"))
	}
	if len(checkoutCalls) != 1 || checkoutCalls[0].Get("line_items[0][price]") != "price_team_80" || checkoutCalls[0].Get("metadata[plan]") != "team" {
		t.Fatalf("unexpected stripe checkout payload: %+v", checkoutCalls)
	}

	// Portal automatically discovers cus_alice_auto by email when StripeCustomer was not yet stored!
	portalRes, err := outsiderClient.PostForm(ts.URL+"/billing/portal", nil)
	if err != nil {
		t.Fatal(err)
	}
	portalRes.Body.Close()
	if portalRes.StatusCode != http.StatusSeeOther || portalRes.Header.Get("Location") != "https://billing.stripe.com/p/session/bps_test_ok" {
		t.Fatalf("portal redirect got %d loc=%q", portalRes.StatusCode, portalRes.Header.Get("Location"))
	}
	if len(portalCalls) != 1 || portalCalls[0].Get("customer") != "cus_alice_auto" {
		t.Fatalf("unexpected portal calls: %+v", portalCalls)
	}

	// Webhook invoice.payment_failed without org_id metadata resolves Alice's org via cus_alice_auto!
	failEvent := `{"id":"evt_inv_fail_1","type":"invoice.payment_failed","data":{"object":{"customer":"cus_alice_auto","subscription":"sub_alice_sync"}}}`
	now := time.Now()
	hookReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/billing/webhook", strings.NewReader(failEvent))
	hookReq.Header.Set("Stripe-Signature", signStripeWebhookTest("whsec_live_ready", failEvent, now.Unix()))
	hookRes, err := http.DefaultClient.Do(hookReq)
	if err != nil {
		t.Fatal(err)
	}
	hookRes.Body.Close()
	if hookRes.StatusCode != http.StatusOK {
		t.Fatalf("webhook status %d", hookRes.StatusCode)
	}
	aliceOrgAfterFail, err := srv.accounts.Org(context.Background(), aliceP.OrgID)
	if err != nil || aliceOrgAfterFail.PlanStatus != "past_due" {
		t.Fatalf("expected past_due after invoice failure, got %+v %v", aliceOrgAfterFail, err)
	}

	// Enterprise is custom-priced (from $12K/yr), so self-serve checkout rejects plan=enterprise.
	entChkRes, err := outsiderClient.PostForm(ts.URL+"/billing/checkout", url.Values{"plan": {"enterprise"}})
	if err != nil {
		t.Fatal(err)
	}
	entChkRes.Body.Close()
	if entChkRes.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for self-serve enterprise checkout, got %d", entChkRes.StatusCode)
	}

	// 3. Admin Sync from Stripe updates Alice's org to team (active) via live subscription price lookup.
	syncRes, err := adminClient.PostForm(ts.URL+"/app/admin", url.Values{
		"csrf":   {adminCSRF},
		"action": {"sync_stripe"},
		"org_id": {aliceP.OrgID},
	})
	if err != nil {
		t.Fatal(err)
	}
	syncRes.Body.Close()
	aliceOrgSynced, _ := srv.accounts.Org(context.Background(), aliceP.OrgID)
	if aliceOrgSynced.Plan != "team" || aliceOrgSynced.PlanStatus != "active" {
		t.Fatalf("expected synced plan=team active (http %d loc=%q), got %+v", syncRes.StatusCode, syncRes.Header.Get("Location"), aliceOrgSynced)
	}

	// 4. Admin changes subscription tier directly to custom enterprise (and sets 365+ day retention: 730d).
	setTierRes, err := adminClient.PostForm(ts.URL+"/app/admin", url.Values{
		"csrf":   {adminCSRF},
		"action": {"set_plan"},
		"org_id": {aliceP.OrgID},
		"plan":   {"enterprise"},
		"status": {"active"},
	})
	if err != nil {
		t.Fatal(err)
	}
	setTierRes.Body.Close()
	aliceOrgCustom, _ := srv.accounts.Org(context.Background(), aliceP.OrgID)
	if aliceOrgCustom.Plan != "enterprise" {
		t.Fatalf("expected enterprise, got %q", aliceOrgCustom.Plan)
	}
	setRetRes, err := adminClient.PostForm(ts.URL+"/app/admin", url.Values{
		"csrf":   {adminCSRF},
		"action": {"set_retention"},
		"org_id": {aliceP.OrgID},
		"days":   {"730"},
	})
	if err != nil {
		t.Fatal(err)
	}
	setRetRes.Body.Close()
	aliceOrgAfterRet, _ := srv.accounts.Org(context.Background(), aliceP.OrgID)
	if aliceOrgAfterRet.RetentionDays == nil || *aliceOrgAfterRet.RetentionDays != 730 {
		t.Fatalf("expected enterprise 730d retention override, got %+v", aliceOrgAfterRet.RetentionDays)
	}

	// 5. Admin opens perspective as alice@acme.io and sees her private step + perspective banner!
	perspRes, err := adminClient.PostForm(ts.URL+"/app/admin", url.Values{
		"csrf":   {adminCSRF},
		"action": {"perspective"},
		"email":  {"alice@acme.io"},
		"org_id": {aliceP.OrgID},
		"dest":   {"/app/steps?empty=1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	perspRes.Body.Close()
	if perspRes.StatusCode != http.StatusSeeOther || perspRes.Header.Get("Location") != "/app/steps?empty=1" {
		t.Fatalf("perspective redirect %d %q", perspRes.StatusCode, perspRes.Header.Get("Location"))
	}

	stepsAsAlice, err := adminClient.Get(ts.URL + "/app/steps?empty=1")
	if err != nil {
		t.Fatal(err)
	}
	stepsHTMLBytes, _ := io.ReadAll(stepsAsAlice.Body)
	stepsAsAlice.Body.Close()
	stepsHTML := string(stepsHTMLBytes)
	if !strings.Contains(stepsHTML, "Alice Secret Agent Run") {
		t.Fatalf("expected Alice's private step in perspective mode")
	}
	if !strings.Contains(stepsHTML, "Viewing as") || !strings.Contains(stepsHTML, "alice@acme.io") || !strings.Contains(stepsHTML, "Exit perspective") {
		t.Fatalf("expected perspective banner on /app/steps")
	}

	// Admin dashboard itself still authenticates as konrad@23step.com even while perspective cookie is active!
	adminCheckRes, err := adminClient.Get(ts.URL + "/app/admin")
	if err != nil {
		t.Fatal(err)
	}
	adminCheckRes.Body.Close()
	if adminCheckRes.StatusCode != http.StatusOK {
		t.Fatalf("expected /app/admin 200 while perspective cookie active, got %d", adminCheckRes.StatusCode)
	}

	// Exit perspective restores konrad@23step.com's own view (Alice's private step is no longer visible).
	stopRes, err := adminClient.PostForm(ts.URL+"/app/admin/perspective/stop", url.Values{"csrf": {adminCSRF}})
	if err != nil {
		t.Fatal(err)
	}
	stopRes.Body.Close()
	stepsAsKonrad, err := adminClient.Get(ts.URL + "/app/steps?empty=1")
	if err != nil {
		t.Fatal(err)
	}
	konradStepsBytes, _ := io.ReadAll(stepsAsKonrad.Body)
	stepsAsKonrad.Body.Close()
	if strings.Contains(string(konradStepsBytes), "Alice Secret Agent Run") {
		t.Fatal("Alice's private step leaked after exiting perspective")
	}

	// 6. GCS / Storage object browser & deletion + Orphan cleanup + Step deletion from Admin.
	if err := srv.store.PutBytes(context.Background(), "runs/run_orphan_999/run.json", []byte(`{"orphan":true}`)); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.PutBytes(context.Background(), "config/custom-note.json", []byte(`{"hello":"world"}`)); err != nil {
		t.Fatal(err)
	}

	jsonReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/admin?tab=storage", nil)
	jsonReq.Header.Set("Accept", "application/json")
	jsonRes, err := adminClient.Do(jsonReq)
	if err != nil {
		t.Fatal(err)
	}
	var snap struct {
		Objects ObjectPage `json:"objects"`
	}
	if err := json.NewDecoder(jsonRes.Body).Decode(&snap); err != nil {
		t.Fatal(err)
	}
	jsonRes.Body.Close()
	foundOrphan := false
	for _, o := range snap.Objects.Objects {
		if o.Key == "runs/run_orphan_999/run.json" && o.OrphanRun {
			foundOrphan = true
		}
	}
	if !foundOrphan {
		t.Fatalf("expected orphan object flagged in storage browser: %+v", snap.Objects.Objects)
	}

	// Delete single storage item and delete orphan run objects.
	delObjRes, err := adminClient.PostForm(ts.URL+"/app/admin", url.Values{
		"csrf":   {adminCSRF},
		"action": {"delete_gcs_object"},
		"key":    {"config/custom-note.json"},
	})
	if err != nil {
		t.Fatal(err)
	}
	delObjRes.Body.Close()
	if _, err := srv.store.GetBytes(context.Background(), "config/custom-note.json"); err == nil {
		t.Fatal("expected config/custom-note.json to be deleted")
	}

	delOrphanRes, err := adminClient.PostForm(ts.URL+"/app/admin", url.Values{
		"csrf":   {adminCSRF},
		"action": {"delete_orphan_gcs"},
	})
	if err != nil {
		t.Fatal(err)
	}
	delOrphanRes.Body.Close()
	if _, err := srv.store.GetBytes(context.Background(), "runs/run_orphan_999/run.json"); err == nil {
		t.Fatal("expected orphan run object to be deleted")
	}

	// Delete Alice's step across orgs via Admin Dashboard.
	delStepRes, err := adminClient.PostForm(ts.URL+"/app/admin", url.Values{
		"csrf":    {adminCSRF},
		"action":  {"delete_step"},
		"step_id": {createdRun.RunID},
	})
	if err != nil {
		t.Fatal(err)
	}
	delStepRes.Body.Close()
	if _, err := srv.accounts.AdminGetRunAnyOrg(context.Background(), createdRun.RunID); err == nil {
		t.Fatal("expected Alice's run to be deleted from DB by admin")
	}
	if _, err := srv.store.GetRun(context.Background(), createdRun.RunID); err == nil {
		t.Fatal("expected Alice's run.json to be deleted from storage by admin")
	}
}

func TestPaidSubscriptionUpgradeUsesPortalConfirmNotSecondCheckout(t *testing.T) {
	var checkoutCalls []url.Values
	var portalCalls []url.Values
	currentStripePrice := "price_pro_20"

	stripeMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, _, ok := r.BasicAuth()
		if !ok || user != "sk_test_upgrade_e2e" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/checkout/sessions":
			_ = r.ParseForm()
			checkoutCalls = append(checkoutCalls, r.PostForm)
			_, _ = w.Write([]byte(`{"url":"https://checkout.stripe.com/c/pay/cs_initial_pro"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/subscriptions/sub_bob_1":
			_, _ = w.Write([]byte(`{"id":"sub_bob_1","customer":"cus_bob_1","status":"active","items":{"data":[{"id":"si_bob_1","quantity":1,"price":{"id":"` + currentStripePrice + `"}}]}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/billing_portal/sessions":
			_ = r.ParseForm()
			portalCalls = append(portalCalls, r.PostForm)
			if r.PostForm.Get("flow_data[type]") == "subscription_update_confirm" {
				_, _ = w.Write([]byte(`{"url":"https://billing.stripe.com/p/session/bps_confirm_upgrade"}`))
				return
			}
			_, _ = w.Write([]byte(`{"url":"https://billing.stripe.com/p/session/bps_home"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer stripeMock.Close()

	srv, err := New(Config{
		Token:           testToken,
		MediaKey:        testMediaKey,
		Storage:         "local",
		LocalDir:        t.TempDir(),
		OwnerEmail:      "konrad@23step.com",
		GoogleClient:    "test-google-client",
		StripeSecret:    "sk_test_upgrade_e2e",
		StripeWebhook:   "whsec_upgrade_e2e",
		StripePrice:     "price_pro_20",
		StripePriceTeam: "price_team_80",
		StripeAPI:       stripeMock.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.stripeClient = stripeMock.Client()
	srv.googleVerify = func(ctx context.Context, raw string) (string, error) {
		return raw, nil
	}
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

	bobClient := loginAs("bob@startup.dev")
	bobP, err := srv.accounts.PrincipalForEmail(context.Background(), "bob@startup.dev")
	if err != nil {
		t.Fatal(err)
	}

	// 1. Free org subscribing to Pro creates a new Stripe Checkout Session.
	res1, err := bobClient.PostForm(ts.URL+"/billing/checkout", url.Values{"plan": {"pro"}})
	if err != nil {
		t.Fatal(err)
	}
	res1.Body.Close()
	if res1.StatusCode != http.StatusSeeOther || res1.Header.Get("Location") != "https://checkout.stripe.com/c/pay/cs_initial_pro" {
		t.Fatalf("initial checkout got %d %q", res1.StatusCode, res1.Header.Get("Location"))
	}
	if len(checkoutCalls) != 1 || len(portalCalls) != 0 {
		t.Fatalf("expected 1 checkout call, 0 portal calls; got %d / %d", len(checkoutCalls), len(portalCalls))
	}

	// Deliver checkout.session.completed webhook activating Pro.
	now := time.Now()
	chkEvent := `{"id":"evt_bob_chk","type":"checkout.session.completed","data":{"object":{"mode":"subscription","customer":"cus_bob_1","subscription":"sub_bob_1","metadata":{"org_id":"` + bobP.OrgID + `","plan":"pro"}}}}`
	hookReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/billing/webhook", strings.NewReader(chkEvent))
	hookReq.Header.Set("Stripe-Signature", signStripeWebhookTest("whsec_upgrade_e2e", chkEvent, now.Unix()))
	hookRes, err := http.DefaultClient.Do(hookReq)
	if err != nil {
		t.Fatal(err)
	}
	hookRes.Body.Close()
	if hookRes.StatusCode != http.StatusOK {
		t.Fatalf("checkout webhook status %d", hookRes.StatusCode)
	}

	// 2. Paid Pro org upgrading to Team uses Billing Portal subscription_update_confirm (no second Checkout!).
	res2, err := bobClient.PostForm(ts.URL+"/billing/checkout", url.Values{"plan": {"team"}})
	if err != nil {
		t.Fatal(err)
	}
	res2.Body.Close()
	if res2.StatusCode != http.StatusSeeOther || res2.Header.Get("Location") != "https://billing.stripe.com/p/session/bps_confirm_upgrade" {
		t.Fatalf("upgrade redirect got %d %q", res2.StatusCode, res2.Header.Get("Location"))
	}
	if len(checkoutCalls) != 1 {
		t.Fatalf("expected NO second checkout session on upgrade, got %d checkout calls", len(checkoutCalls))
	}
	if len(portalCalls) != 1 {
		t.Fatalf("expected 1 portal confirm call, got %d", len(portalCalls))
	}
	upForm := portalCalls[0]
	if upForm.Get("flow_data[type]") != "subscription_update_confirm" ||
		upForm.Get("flow_data[subscription_update_confirm][subscription]") != "sub_bob_1" ||
		upForm.Get("flow_data[subscription_update_confirm][items][0][id]") != "si_bob_1" ||
		upForm.Get("flow_data[subscription_update_confirm][items][0][price]") != "price_team_80" ||
		!strings.HasSuffix(upForm.Get("flow_data[after_completion][redirect][return_url]"), "/app/billing?billing=updated") {
		t.Fatalf("unexpected portal upgrade form: %+v", upForm)
	}

	// 3. Clicking the already-active Pro plan routes cleanly to standard Customer Portal without error.
	resSame, err := bobClient.PostForm(ts.URL+"/billing/checkout", url.Values{"plan": {"pro"}})
	if err != nil {
		t.Fatal(err)
	}
	resSame.Body.Close()
	if resSame.StatusCode != http.StatusSeeOther || resSame.Header.Get("Location") != "https://billing.stripe.com/p/session/bps_home" {
		t.Fatalf("same-plan redirect got %d %q", resSame.StatusCode, resSame.Header.Get("Location"))
	}

	// 4. Deliver subscription.updated + proration invoice.paid (negative Pro credit + positive Team proration charge).
	currentStripePrice = "price_team_80"
	subUpEvent := `{"id":"evt_bob_sub_up","type":"customer.subscription.updated","data":{"object":{"id":"sub_bob_1","customer":"cus_bob_1","status":"active","metadata":{"org_id":"` + bobP.OrgID + `","plan":"pro"},"items":{"data":[{"id":"si_bob_1","price":{"id":"price_team_80"}}]}}}}`
	subUpReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/billing/webhook", strings.NewReader(subUpEvent))
	subUpReq.Header.Set("Stripe-Signature", signStripeWebhookTest("whsec_upgrade_e2e", subUpEvent, now.Unix()))
	subUpRes, err := http.DefaultClient.Do(subUpReq)
	if err != nil {
		t.Fatal(err)
	}
	subUpRes.Body.Close()
	if subUpRes.StatusCode != http.StatusOK {
		t.Fatalf("subUp webhook status %d", subUpRes.StatusCode)
	}

	prorationInvEvent := `{"id":"evt_bob_inv_up","type":"invoice.paid","data":{"object":{"customer":"cus_bob_1","subscription":"sub_bob_1","subscription_details":{"metadata":{"org_id":"` + bobP.OrgID + `","plan":"pro"}},"lines":{"data":[{"amount":-1500,"proration":true,"price":{"id":"price_pro_20"}},{"amount":6000,"proration":true,"price":{"id":"price_team_80"}}]}}}}`
	invReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/billing/webhook", strings.NewReader(prorationInvEvent))
	invReq.Header.Set("Stripe-Signature", signStripeWebhookTest("whsec_upgrade_e2e", prorationInvEvent, now.Unix()))
	invRes, err := http.DefaultClient.Do(invReq)
	if err != nil {
		t.Fatal(err)
	}
	invRes.Body.Close()
	if invRes.StatusCode != http.StatusOK {
		t.Fatalf("proration invoice webhook status %d", invRes.StatusCode)
	}

	bobOrg, err := srv.accounts.Org(context.Background(), bobP.OrgID)
	if err != nil || bobOrg.Plan != "team" || bobOrg.PlanStatus != "active" {
		t.Fatalf("expected bob org on team active after proration invoice, got %+v err=%v", bobOrg, err)
	}

	// 5. Verify /app/billing?billing=updated shows updated notice and accurate tier labels,
	// /app/account no longer embeds billing controls, and legacy /app/account?billing=updated redirects to /app/billing.
	billRes, err := bobClient.Get(ts.URL + "/app/billing?billing=updated")
	if err != nil {
		t.Fatal(err)
	}
	billBytes, _ := io.ReadAll(billRes.Body)
	billRes.Body.Close()
	billHTML := string(billBytes)
	if billRes.StatusCode != http.StatusOK {
		t.Fatalf("/app/billing?billing=updated status = %d", billRes.StatusCode)
	}
	for _, want := range []string{
		"<h1>Billing</h1>",
		"Unused time on your previous tier is credited automatically",
		"Downgrade to Pro",
		"Current: Team",
		"Enterprise (from $12K/yr)",
		`action="/billing/checkout"`,
		`action="/billing/portal"`,
		"Marketplace add-ons",
	} {
		if !strings.Contains(billHTML, want) {
			t.Fatalf("expected %q in /app/billing HTML, got:\n%s", want, billHTML)
		}
	}

	acctRes, err := bobClient.Get(ts.URL + "/app/account")
	if err != nil {
		t.Fatal(err)
	}
	acctBytes, _ := io.ReadAll(acctRes.Body)
	acctRes.Body.Close()
	acctHTML := string(acctBytes)
	if acctRes.StatusCode != http.StatusOK {
		t.Fatalf("/app/account status = %d", acctRes.StatusCode)
	}
	for _, forbidden := range []string{`action="/billing/checkout"`, `action="/billing/portal"`, `<h2>Billing</h2>`, `<h2>Marketplace add-ons</h2>`} {
		if strings.Contains(acctHTML, forbidden) {
			t.Fatalf("/app/account should not contain %q:\n%s", forbidden, acctHTML)
		}
	}
	if !strings.Contains(acctHTML, `href="/app/billing"`) {
		t.Fatalf("expected /app/account to link to /app/billing:\n%s", acctHTML)
	}

	legacyRedir, err := bobClient.Get(ts.URL + "/app/account?billing=updated")
	if err != nil {
		t.Fatal(err)
	}
	legacyRedir.Body.Close()
	if legacyRedir.StatusCode != http.StatusFound || legacyRedir.Header.Get("Location") != "/app/billing?billing=updated" {
		t.Fatalf("legacy /app/account?billing=updated = %d %q, want 302 /app/billing?billing=updated", legacyRedir.StatusCode, legacyRedir.Header.Get("Location"))
	}

	// 6. Admin stripe_checkout_link for already-subscribed Bob also produces an in-place update link.
	adminClient := loginAs("konrad@23step.com")
	adminCSRF := srv.csrfToken("konrad@23step.com")
	adminReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/admin", strings.NewReader(url.Values{
		"csrf":   {adminCSRF},
		"action": {"stripe_checkout_link"},
		"org_id": {bobP.OrgID},
		"plan":   {"pro"},
	}.Encode()))
	adminReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	adminReq.Header.Set("Accept", "application/json")
	adminRes, err := adminClient.Do(adminReq)
	if err != nil {
		t.Fatal(err)
	}
	var adminOut struct {
		URL  string `json:"url"`
		Mode string `json:"mode"`
	}
	_ = json.NewDecoder(adminRes.Body).Decode(&adminOut)
	adminRes.Body.Close()
	if adminRes.StatusCode != http.StatusOK || adminOut.Mode != "update" || adminOut.URL != "https://billing.stripe.com/p/session/bps_confirm_upgrade" {
		t.Fatalf("expected admin stripe_checkout_link mode=update, got status=%d %+v", adminRes.StatusCode, adminOut)
	}
}
