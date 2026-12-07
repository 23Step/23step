package billing

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestCreditPackCatalog(t *testing.T) {
	cat := NewCreditPackCatalog(CreditPackPrices{
		Pack100:  "price_cr_100",
		Pack300:  "price_cr_300",
		Pack1000: "price_cr_1000",
	})
	ordered := cat.Ordered()
	if len(ordered) != 3 {
		t.Fatalf("expected 3 credit packs, got %d", len(ordered))
	}
	if ordered[0].ID != CreditPack100ID || ordered[0].Credits != 100 || ordered[0].PriceUSD != 15 || ordered[0].AmountCents != 1500 {
		t.Fatalf("unexpected pack 0: %+v", ordered[0])
	}
	if ordered[1].ID != CreditPack300ID || ordered[1].Credits != 300 || ordered[1].PriceUSD != 40 || ordered[1].AmountCents != 4000 {
		t.Fatalf("unexpected pack 1: %+v", ordered[1])
	}
	if ordered[2].ID != CreditPack1000ID || ordered[2].Credits != 1000 || ordered[2].PriceUSD != 120 || ordered[2].AmountCents != 12000 {
		t.Fatalf("unexpected pack 2: %+v", ordered[2])
	}

	if p, ok := cat.Get("300"); !ok || p.ID != CreditPack300ID {
		t.Fatalf("expected alias 300 -> credits_300, got %+v ok=%v", p, ok)
	}
	if p, ok := cat.PackForPrice("price_cr_1000"); !ok || p.ID != CreditPack1000ID {
		t.Fatalf("expected PackForPrice price_cr_1000 -> credits_1000, got %+v ok=%v", p, ok)
	}
	if _, ok := cat.Get("credits_999"); ok {
		t.Fatal("expected unknown pack to return false")
	}
}

func TestCreditPackCheckoutSessionPriceIDAndFallbackAndRetry(t *testing.T) {
	var calls []url.Values
	staleRejected := false
	stripe := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/checkout/sessions" {
			http.NotFound(w, r)
			return
		}
		_ = r.ParseForm()
		calls = append(calls, r.PostForm)
		if r.PostForm.Get("customer") == "cus_stale" && !staleRejected {
			staleRejected = true
			http.Error(w, `{"error":{"message":"No such customer: 'cus_stale'"}}`, http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"url":"https://checkout.stripe.com/c/pay/cs_credits_ok"}`))
	}))
	defer stripe.Close()

	cat := NewCreditPackCatalog(CreditPackPrices{Pack300: "price_cr_300"})
	p300, _ := cat.Get(CreditPack300ID)
	u, err := CreditPackCheckoutSession(stripe.Client(), CreditPackCheckoutParams{
		Secret:        "sk_test_123",
		APIBase:       stripe.URL,
		Pack:          p300,
		OrgID:         "org_1",
		CustomerID:    "cus_stale",
		CustomerEmail: "buyer@acme.io",
		PurchasedBy:   "buyer@acme.io",
		SuccessURL:    "https://app.23step.com/app/billing?billing=credits_ok",
		CancelURL:     "https://app.23step.com/app/billing?billing=credits_cancel",
		AutomaticTax:  true,
	})
	if err != nil || u != "https://checkout.stripe.com/c/pay/cs_credits_ok" {
		t.Fatalf("checkout with price ID failed: url=%q err=%v", u, err)
	}
	if len(calls) != 2 {
		t.Fatalf("expected retry after stale customer (2 calls), got %d", len(calls))
	}
	retry := calls[1]
	if retry.Get("mode") != "payment" || retry.Get("line_items[0][price]") != "price_cr_300" || retry.Get("metadata[kind]") != "credit_pack" || retry.Get("metadata[pack_id]") != "credits_300" || retry.Get("metadata[credits]") != "300" || retry.Get("customer_creation") != "always" || retry.Get("customer_email") != "buyer@acme.io" || retry.Get("invoice_creation[enabled]") != "true" || retry.Get("automatic_tax[enabled]") != "true" {
		t.Fatalf("unexpected retry form payload: %+v", retry)
	}

	// Fallback to inline price_data when StripePriceID is unset.
	p100, _ := cat.Get(CreditPack100ID)
	if _, err := CreditPackCheckoutSession(stripe.Client(), CreditPackCheckoutParams{
		Secret:      "sk_test_123",
		APIBase:     stripe.URL,
		Pack:        p100,
		OrgID:       "org_1",
		CustomerID:  "cus_live_1",
		PurchasedBy: "buyer@acme.io",
		SuccessURL:  "https://app.23step.com/app/billing?billing=credits_ok",
		CancelURL:   "https://app.23step.com/app/billing?billing=credits_cancel",
	}); err != nil {
		t.Fatalf("inline price_data fallback failed: %v", err)
	}
	fallback := calls[2]
	if fallback.Get("line_items[0][price]") != "" || fallback.Get("line_items[0][price_data][unit_amount]") != "1500" || fallback.Get("line_items[0][price_data][currency]") != "usd" || fallback.Get("line_items[0][price_data][product_data][tax_code]") != defaultSaaSTaxCode || fallback.Get("customer") != "cus_live_1" {
		t.Fatalf("unexpected inline price_data form: %+v", fallback)
	}
}

func TestApplyCreditPackEventAndFetchSession(t *testing.T) {
	cat := NewCreditPackCatalog(CreditPackPrices{})

	// 1. Paid checkout.session.completed uses authoritative catalog credits even if metadata credits differed.
	paidRaw := []byte(`{
		"id":"evt_cp_1",
		"type":"checkout.session.completed",
		"data":{"object":{
			"id":"cs_cp_1",
			"mode":"payment",
			"payment_status":"paid",
			"payment_intent":"pi_cp_1",
			"customer":"cus_cp_1",
			"amount_total":4000,
			"currency":"usd",
			"client_reference_id":"org_alpha",
			"metadata":{"kind":"credit_pack","org_id":"org_alpha","pack_id":"credits_300","credits":"999999","purchased_by":"alice@acme.io"}
		}}
	}`)
	ev, isPack, err := ApplyCreditPackEvent(paidRaw, cat)
	if err != nil || !isPack || !ev.Fulfillable {
		t.Fatalf("expected fulfillable credit pack event, got ev=%+v isPack=%v err=%v", ev, isPack, err)
	}
	if ev.Credits != 300 || ev.OrgID != "org_alpha" || ev.SessionID != "cs_cp_1" || ev.CustomerID != "cus_cp_1" {
		t.Fatalf("expected authoritative 300 credits, got %+v", ev)
	}

	// 2. Unpaid checkout.session.completed (async bank transfer) is recognized but NOT fulfillable yet.
	unpaidRaw := []byte(`{
		"id":"evt_cp_unpaid",
		"type":"checkout.session.completed",
		"data":{"object":{
			"id":"cs_cp_async",
			"mode":"payment",
			"payment_status":"unpaid",
			"metadata":{"kind":"credit_pack","org_id":"org_alpha","pack_id":"credits_100"}
		}}
	}`)
	evUnpaid, isPack, err := ApplyCreditPackEvent(unpaidRaw, cat)
	if err != nil || !isPack || evUnpaid.Fulfillable {
		t.Fatalf("expected unpaid credit pack to wait for async payment, got ev=%+v isPack=%v err=%v", evUnpaid, isPack, err)
	}

	// 3. checkout.session.async_payment_succeeded fulfills it.
	asyncRaw := []byte(`{
		"id":"evt_cp_async_ok",
		"type":"checkout.session.async_payment_succeeded",
		"data":{"object":{
			"id":"cs_cp_async",
			"mode":"payment",
			"payment_status":"paid",
			"metadata":{"kind":"credit_pack","org_id":"org_alpha","pack_id":"credits_100"}
		}}
	}`)
	evAsync, isPack, err := ApplyCreditPackEvent(asyncRaw, cat)
	if err != nil || !isPack || !evAsync.Fulfillable || evAsync.Credits != 100 {
		t.Fatalf("expected async_payment_succeeded to fulfill 100 credits, got ev=%+v isPack=%v err=%v", evAsync, isPack, err)
	}

	// 4. Subscription checkout is NOT claimed by ApplyCreditPackEvent.
	subRaw := []byte(`{
		"id":"evt_sub_1",
		"type":"checkout.session.completed",
		"data":{"object":{"id":"cs_sub_1","mode":"subscription","payment_status":"paid","metadata":{"org_id":"org_alpha","plan":"pro"}}}
	}`)
	if _, isPack, err := ApplyCreditPackEvent(subRaw, cat); err != nil || isPack {
		t.Fatalf("subscription event must not match credit pack handler: isPack=%v err=%v", isPack, err)
	}

	// 5. FetchCreditPackCheckoutSession retrieves and parses a paid session.
	stripe := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/checkout/sessions/cs_fetch_1") {
			_, _ = w.Write([]byte(`{"id":"cs_fetch_1","mode":"payment","payment_status":"paid","amount_total":12000,"currency":"usd","customer":"cus_9","metadata":{"kind":"credit_pack","org_id":"org_9","pack_id":"credits_1000"}}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer stripe.Close()
	fetched, ok, err := FetchCreditPackCheckoutSession(stripe.Client(), "sk_test_123", stripe.URL, "cs_fetch_1", cat)
	if err != nil || !ok || !fetched.Fulfillable || fetched.Credits != 1000 || fetched.OrgID != "org_9" {
		t.Fatalf("unexpected FetchCreditPackCheckoutSession: %+v ok=%v err=%v", fetched, ok, err)
	}
}
