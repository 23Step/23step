package billing

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

func sign(secret, body string, ts int64) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(strconv.FormatInt(ts, 10)))
	mac.Write([]byte("."))
	mac.Write([]byte(body))
	return "t=" + strconv.FormatInt(ts, 10) + ",v1=" + hex.EncodeToString(mac.Sum(nil))
}

func TestWebhookSignatureAndIdempotentApply(t *testing.T) {
	body := `{"id":"evt_1","type":"checkout.session.completed","data":{"object":{"customer":"cus_1","subscription":"sub_1","metadata":{"org_id":"org_23step","plan":"pro"}}}}`
	now := time.Unix(1_700_000_000, 0)
	header := sign("whsec_test", body, now.Unix())
	if err := VerifySignature("whsec_test", header, []byte(body), now); err != nil {
		t.Fatal(err)
	}
	if err := VerifySignature("whsec_test", header, []byte(body), now.Add(10*time.Minute)); err == nil {
		t.Fatal("stale signature accepted")
	}
	if err := VerifySignature("whsec_other", header, []byte(body), now); err == nil {
		t.Fatal("bad secret accepted")
	}
	change, ok, err := ApplyEvent([]byte(body))
	if err != nil || !ok || change.Plan != "pro" || change.OrgID != "org_23step" || change.Sub != "sub_1" {
		t.Fatalf("apply %+v %v %v", change, ok, err)
	}
	again, ok, err := ApplyEvent([]byte(body))
	if err != nil || !ok || again.Plan != change.Plan {
		t.Fatal("second delivery changed meaning")
	}
	deleted, ok, err := ApplyEvent([]byte(`{"id":"evt_2","type":"customer.subscription.deleted","data":{"object":{"id":"sub_1","customer":"cus_1","metadata":{"org_id":"org_23step"}}}}`))
	if err != nil || !ok || deleted.Plan != "free" || deleted.Status != "canceled" {
		t.Fatalf("delete %+v", deleted)
	}
}

func TestCatalogPlans(t *testing.T) {
	cat := DefaultCatalog("price_test")
	free := cat.Get("free")
	pro := cat.Get("pro")
	team := cat.Get("team")
	ent := cat.Get("enterprise")
	if pro.StripePriceID != "price_test" || free.RunsPerMonth >= pro.RunsPerMonth {
		t.Fatalf("plans %+v %+v", free, pro)
	}
	if free.RunsPerMonth != 300 || free.Seats != 1 || free.RetentionDays != 30 || free.MediaRetentionDays != 14 || free.AICreditsPerMonth != 20 {
		t.Fatalf("unexpected free plan limits: %+v", free)
	}
	if pro.RunsPerMonth != 3000 || pro.Seats != 1 || pro.RetentionDays != 180 || pro.MediaRetentionDays != 30 || pro.AICreditsPerMonth != 150 {
		t.Fatalf("unexpected pro plan limits: %+v", pro)
	}
	if team.RunsPerMonth != 15000 || team.Seats != 8 || team.RetentionDays != 365 || team.MediaRetentionDays != 90 || team.AICreditsPerMonth != 600 {
		t.Fatalf("unexpected team plan limits: %+v", team)
	}
	if !ent.CustomPricing || !ent.UnlimitedRetention || ent.AnnualMinUSD != 12000 || ent.RunsPerMonth != 0 || ent.Seats != 0 || ent.RetentionDays != 365 || ent.MediaRetentionDays != 365 || ent.AICreditsPerMonth != 0 || ent.StripePriceID != "" {
		t.Fatalf("unexpected custom enterprise plan: %+v", ent)
	}
	if cat.Get("enterprise_custom").ID != "enterprise" {
		t.Fatal("legacy enterprise_custom should normalize to enterprise")
	}
	if cat.Get("missing").ID != "free" {
		t.Fatal("unknown plan should fall back to free")
	}
}

func TestMultiTierCatalogPortalAndSync(t *testing.T) {
	cat := NewCatalog(CatalogPrices{
		Pro:  "price_pro_123",
		Team: "price_team_456",
	})
	if len(cat.Ordered()) != 4 {
		t.Fatalf("expected 4 ordered plans, got %d", len(cat.Ordered()))
	}
	if !cat.ValidPlan("enterprise") || !cat.ValidPlan("enterprise_custom") || cat.ValidPlan("unknown") {
		t.Fatal("ValidPlan mismatch")
	}
	if p, ok := cat.PlanForPrice("price_team_456"); !ok || p != "team" {
		t.Fatalf("PlanForPrice got %q %v", p, ok)
	}

	// Subscription upgraded inside Customer Portal updates plan via items.data[0].price.id.
	portalUpgrade := `{"id":"evt_up","type":"customer.subscription.updated","data":{"object":{"id":"sub_9","customer":"cus_9","status":"active","metadata":{"org_id":"org_acme","plan":"pro"},"items":{"data":[{"price":{"id":"price_team_456"}}]}}}}`
	change, ok, err := ApplyEventWithCatalog([]byte(portalUpgrade), cat)
	if err != nil || !ok || change.Plan != "team" || change.OrgID != "org_acme" {
		t.Fatalf("portal upgrade %+v %v %v", change, ok, err)
	}

	// Invoice payment failure marks past_due while keeping customer/sub for lookup.
	failedInv := `{"id":"evt_fail","type":"invoice.payment_failed","data":{"object":{"customer":"cus_9","subscription":"sub_9"}}}`
	invChange, ok, err := ApplyEventWithCatalog([]byte(failedInv), cat)
	if err != nil || !ok || invChange.Status != "past_due" || invChange.Customer != "cus_9" {
		t.Fatalf("invoice failed %+v %v %v", invChange, ok, err)
	}

	// Mock Stripe HTTP server for CheckoutSession, PortalURL, FindCustomerByEmail, FetchSubscriptionState.
	var lastCheckoutForm string
	var lastPortalForm string
	stripeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, _, authOK := r.BasicAuth()
		if !authOK || user != "sk_test_mock" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/checkout/sessions":
			_ = r.ParseForm()
			lastCheckoutForm = r.PostForm.Encode()
			_, _ = w.Write([]byte(`{"url":"https://checkout.stripe.com/c/pay/cs_test_1"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/billing_portal/sessions":
			_ = r.ParseForm()
			lastPortalForm = r.PostForm.Encode()
			_, _ = w.Write([]byte(`{"url":"https://billing.stripe.com/p/session/bps_test_1"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/customers":
			_, _ = w.Write([]byte(`{"data":[{"id":"cus_found"}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/subscriptions/sub_live":
			_, _ = w.Write([]byte(`{"id":"sub_live","customer":"cus_found","status":"active","metadata":{"org_id":"org_acme"},"items":{"data":[{"price":{"id":"price_team_456"}}]}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer stripeSrv.Close()

	checkoutURL, err := CheckoutSession(stripeSrv.Client(), CheckoutParams{
		Secret:        "sk_test_mock",
		APIBase:       stripeSrv.URL,
		PriceID:       "price_team_456",
		Plan:          "team",
		OrgID:         "org_acme",
		CustomerEmail: "founder@acme.com",
		SuccessURL:    "https://app.23step.com/app/account?billing=ok",
		CancelURL:     "https://app.23step.com/app/account?billing=cancel",
	})
	if err != nil || checkoutURL != "https://checkout.stripe.com/c/pay/cs_test_1" {
		t.Fatalf("checkout %q %v", checkoutURL, err)
	}
	if !strings.Contains(lastCheckoutForm, "metadata%5Bplan%5D=team") || !strings.Contains(lastCheckoutForm, "customer_email=founder%40acme.com") {
		t.Fatalf("unexpected checkout form: %s", lastCheckoutForm)
	}

	portalURL, err := PortalURL(stripeSrv.Client(), "sk_test_mock", stripeSrv.URL, "cus_found", "https://app.23step.com/app/account")
	if err != nil || portalURL != "https://billing.stripe.com/p/session/bps_test_1" {
		t.Fatalf("portal %q %v", portalURL, err)
	}
	if !strings.Contains(lastPortalForm, "customer=cus_found") {
		t.Fatalf("unexpected portal form: %s", lastPortalForm)
	}

	cusID, err := FindCustomerByEmail(stripeSrv.Client(), "sk_test_mock", stripeSrv.URL, "founder@acme.com")
	if err != nil || cusID != "cus_found" {
		t.Fatalf("find customer %q %v", cusID, err)
	}

	synced, err := FetchSubscriptionState(stripeSrv.Client(), "sk_test_mock", stripeSrv.URL, "cus_found", "sub_live", cat)
	if err != nil || synced.Plan != "team" || synced.Status != "active" || synced.Customer != "cus_found" {
		t.Fatalf("sync %+v %v", synced, err)
	}
}

func TestProratedSubscriptionUpgradeWebhookAndPortalConfirm(t *testing.T) {
	cat := NewCatalog(CatalogPrices{
		Pro:  "price_pro_20",
		Team: "price_team_80",
	})

	// Immediate proration invoice (always_invoice): lines.data[0] is the negative credit for unused Pro
	// time (-1500) and lines.data[1] is the positive charge for remaining Team time (+6000), while
	// subscription_details.metadata.plan still holds initial checkout metadata ("pro").
	prorationInvoicePaid := `{
		"id": "evt_inv_proration",
		"type": "invoice.paid",
		"data": {
			"object": {
				"customer": "cus_up",
				"subscription": "sub_up",
				"subscription_details": {"metadata": {"org_id": "org_up", "plan": "pro"}},
				"lines": {
					"data": [
						{"amount": -1500, "proration": true, "price": {"id": "price_pro_20"}},
						{"amount": 6000, "proration": true, "price": {"id": "price_team_80"}}
					]
				}
			}
		}
	}`
	change, ok, err := ApplyEventWithCatalog([]byte(prorationInvoicePaid), cat)
	if err != nil || !ok || change.Plan != "team" || change.OrgID != "org_up" || change.Status != "active" {
		t.Fatalf("expected proration invoice to keep upgraded team plan, got %+v ok=%v err=%v", change, ok, err)
	}

	// Pure negative credit invoice should not downgrade org back to stale metadata plan.
	creditOnlyInvoice := `{
		"id": "evt_inv_credit",
		"type": "invoice.paid",
		"data": {
			"object": {
				"customer": "cus_up",
				"subscription": "sub_up",
				"subscription_details": {"metadata": {"org_id": "org_up", "plan": "pro"}},
				"lines": {
					"data": [
						{"amount": -1500, "proration": true, "price": {"id": "price_pro_20"}}
					]
				}
			}
		}
	}`
	creditChange, ok, err := ApplyEventWithCatalog([]byte(creditOnlyInvoice), cat)
	if err != nil || !ok || creditChange.Plan != "" {
		t.Fatalf("expected empty plan on credit-only invoice so existing plan is preserved, got %+v ok=%v err=%v", creditChange, ok, err)
	}

	// Mock Stripe server where subscription_update is initially disabled on the default portal config,
	// verifying self-healing EnsureSubscriptionUpdatePortalConfig + retry of subscription_update_confirm.
	portalUpdateConfigured := false
	var configUpdateForm url.Values
	var portalSessionForms []url.Values
	stripeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, _, authOK := r.BasicAuth()
		if !authOK || user != "sk_test_upgrade" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/subscriptions/sub_active_pro":
			_, _ = w.Write([]byte(`{"id":"sub_active_pro","customer":"cus_up","status":"active","items":{"data":[{"id":"si_pro_1","quantity":1,"price":{"id":"price_pro_20"}}]}}`))
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/prices/"):
			pid := strings.TrimPrefix(r.URL.Path, "/v1/prices/")
			prod := map[string]string{
				"price_pro_20":  "prod_pro",
				"price_team_80": "prod_team",
				"price_ent_300": "prod_ent",
			}[pid]
			if prod == "" {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write([]byte(`{"id":"` + pid + `","product":"` + prod + `"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/billing_portal/configurations":
			_, _ = w.Write([]byte(`{"data":[{"id":"bpc_default_1","is_default":true,"active":true}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/billing_portal/configurations/bpc_default_1":
			_ = r.ParseForm()
			configUpdateForm = r.PostForm
			portalUpdateConfigured = true
			_, _ = w.Write([]byte(`{"id":"bpc_default_1","is_default":true,"active":true}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/billing_portal/sessions":
			_ = r.ParseForm()
			portalSessionForms = append(portalSessionForms, r.PostForm)
			if r.PostForm.Get("flow_data[type]") == "subscription_update_confirm" && !portalUpdateConfigured {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"message":"Cannot create a portal session with subscription_update_confirm when subscription_update is not enabled in the portal configuration."}}`))
				return
			}
			_, _ = w.Write([]byte(`{"url":"https://billing.stripe.com/p/session/bps_upgrade_confirm_1"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer stripeSrv.Close()

	activeSub, found, err := FindActiveSubscription(stripeSrv.Client(), "sk_test_upgrade", stripeSrv.URL, "cus_up", "sub_active_pro")
	if err != nil || !found || activeSub.ItemID != "si_pro_1" || activeSub.CurrentPriceID != "price_pro_20" {
		t.Fatalf("FindActiveSubscription got %+v found=%v err=%v", activeSub, found, err)
	}

	updateURL, err := SubscriptionUpdateSession(stripeSrv.Client(), SubscriptionUpdateParams{
		Secret:           "sk_test_upgrade",
		APIBase:          stripeSrv.URL,
		CustomerID:       activeSub.CustomerID,
		SubscriptionID:   activeSub.SubscriptionID,
		ItemID:           activeSub.ItemID,
		TargetPriceID:    "price_team_80",
		Quantity:         activeSub.Quantity,
		AllowedPriceIDs:  []string{"price_pro_20", "price_team_80"},
		ReturnURL:        "https://app.23step.com/app/account",
		AfterRedirectURL: "https://app.23step.com/app/account?billing=updated",
	})
	if err != nil || updateURL != "https://billing.stripe.com/p/session/bps_upgrade_confirm_1" {
		t.Fatalf("SubscriptionUpdateSession got %q err=%v", updateURL, err)
	}
	if !portalUpdateConfigured || configUpdateForm.Get("features[subscription_update][proration_behavior]") != "always_invoice" {
		t.Fatalf("expected portal configuration auto-update with always_invoice, got %+v", configUpdateForm)
	}
	if configUpdateForm.Get("features[subscription_update][schedule_at_period_end][conditions][0][type]") != "decreasing_item_amount" {
		t.Fatalf("expected decreasing_item_amount downgrade schedule rule, got %+v", configUpdateForm)
	}
	if len(portalSessionForms) != 2 {
		t.Fatalf("expected initial attempt + retry after portal config update, got %d calls", len(portalSessionForms))
	}
	finalForm := portalSessionForms[1]
	if finalForm.Get("flow_data[type]") != "subscription_update_confirm" ||
		finalForm.Get("flow_data[subscription_update_confirm][subscription]") != "sub_active_pro" ||
		finalForm.Get("flow_data[subscription_update_confirm][items][0][id]") != "si_pro_1" ||
		finalForm.Get("flow_data[subscription_update_confirm][items][0][price]") != "price_team_80" ||
		finalForm.Get("flow_data[after_completion][redirect][return_url]") != "https://app.23step.com/app/account?billing=updated" {
		t.Fatalf("unexpected subscription_update_confirm form: %+v", finalForm)
	}
}
