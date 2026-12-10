package billing

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestConsolidatedCatalogTiersAndCheckout(t *testing.T) {
	var lastForm url.Values
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/checkout/sessions":
			raw, _ := io.ReadAll(r.Body)
			lastForm, _ = url.ParseQuery(string(raw))
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"cs_test_123","url":"https://checkout.stripe.com/c/pay/cs_test_123"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/subscriptions/sub_plug_1":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"sub_plug_1","items":{"data":[{"id":"si_item_1"}]}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/subscriptions/sub_plug_1":
			raw, _ := io.ReadAll(r.Body)
			lastForm, _ = url.ParseQuery(string(raw))
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"sub_plug_1","status":"active","cancel_at_period_end":false,"current_period_end":1800000000}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	cat := NewPluginCatalog(PluginPrices{})

	// All 1st-party plugins use shared monthly AI credits (or Free / Enterprise Governance)
	// with zero separate Stripe prices, monthly subscription fees, or tiers.
	bundleSpec, ok := cat.Get(PluginBundle)
	if !ok || !bundleSpec.Available || !bundleSpec.IsBundle || !bundleSpec.IncludedInPlan || !bundleSpec.IsFirstParty() || bundleSpec.CreditCost != 1 || bundleSpec.MonthlyUSD != 0 || len(bundleSpec.Tiers) != 0 || bundleSpec.StripePriceID != "" || len(bundleSpec.BundledPlugins) != 3 {
		t.Fatalf("unexpected bundle spec: %+v", bundleSpec)
	}
	lastlookSpec, ok := cat.Get(PluginLastLook)
	if !ok || !lastlookSpec.Available || !lastlookSpec.IncludedInPlan || !lastlookSpec.IsFirstParty() || lastlookSpec.CreditCost != 1 || lastlookSpec.MonthlyUSD != 0 || len(lastlookSpec.Tiers) != 0 || lastlookSpec.StripePriceID != "" {
		t.Fatalf("unexpected lastlook spec: %+v", lastlookSpec)
	}
	aegisSpec, ok := cat.Get(PluginAegis)
	if !ok || !aegisSpec.Available || !aegisSpec.IncludedInPlan || !aegisSpec.IsFirstParty() || aegisSpec.CreditCost != 2 || aegisSpec.MonthlyUSD != 0 || len(aegisSpec.Tiers) != 0 || aegisSpec.StripePriceID != "" || !strings.Contains(aegisSpec.Description, "SOC 2 Type II") || !strings.Contains(aegisSpec.Description, "OWASP ASVS") {
		t.Fatalf("unexpected aegis spec: %+v", aegisSpec)
	}
	shipSpec, ok := cat.Get(PluginShipLog)
	if !ok || !shipSpec.Available || !shipSpec.IncludedInPlan || !shipSpec.IsFirstParty() || shipSpec.CreditCost != 1 || shipSpec.MonthlyUSD != 0 || len(shipSpec.Tiers) != 0 || shipSpec.StripePriceID != "" {
		t.Fatalf("unexpected shiplog spec: %+v", shipSpec)
	}
	prSyncSpec, ok := cat.Get(PluginPRSync)
	if !ok || prSyncSpec.Name != "CodeStamp" || !prSyncSpec.Available || prSyncSpec.Free || !prSyncSpec.PaidPlanOnly || !prSyncSpec.IsFirstParty() || prSyncSpec.MonthlyUSD != 0 || prSyncSpec.Badge != "Paid plans" {
		t.Fatalf("unexpected codestamp spec: %+v", prSyncSpec)
	}
	if aliasSpec, ok := cat.Resolve(PluginCodeStampSlug); !ok || aliasSpec.ID != PluginPRSync || aliasSpec.Name != "CodeStamp" {
		t.Fatalf("expected codestamp slug to resolve to PluginPRSync, got ok=%v spec=%+v", ok, aliasSpec)
	}
	if _, legacyOK := cat.Resolve("cr-badges"); legacyOK {
		t.Fatalf("legacy cr-badges slug should no longer resolve")
	}
	if PluginSlug(PluginPRSync) != PluginCodeStampSlug || CanonicalPluginID(PluginCodeStampSlug) != PluginPRSync {
		t.Fatalf("unexpected slug/canonical mapping: slug=%q canonical=%q", PluginSlug(PluginPRSync), CanonicalPluginID(PluginCodeStampSlug))
	}
	all := cat.AllPlugins()
	if len(all) < 2 || all[0].ID != PluginPRSync || all[1].ID != PluginLastLook {
		t.Fatalf("expected AllPlugins() to place CodeStamp first and LastLook second, got first two=%+v", all[:min(2, len(all))])
	}
	// Coming-soon placeholders archived in docs/marketplace-roadmap.md should not be in the live catalog
	for _, archived := range []string{"drift", "costlens"} {
		if _, exists := cat.Resolve(archived); exists {
			t.Fatalf("archived placeholder %q should not be in live catalog", archived)
		}
	}
	// Attest is Enterprise Governance only (still 1st-party, zero per-plugin Stripe subscription); other folded plugins are included in plan
	if attestSpec, ok := cat.Resolve(PluginAttest); !ok || !attestSpec.EnterpriseOnly || attestSpec.IncludedInPlan || !attestSpec.IsFirstParty() || attestSpec.CreditCost != 2 || attestSpec.MonthlyUSD != 0 || len(attestSpec.Tiers) != 0 || attestSpec.StripePriceID != "" {
		t.Fatalf("expected Attest to be EnterpriseOnly 1st-party (2 cr, no Stripe price), got %+v", attestSpec)
	}
	if skilledSpec, ok := cat.Resolve(PluginSkilled); !ok || !skilledSpec.Available || !skilledSpec.IncludedInPlan || !skilledSpec.IsFirstParty() || !skilledSpec.OnDemandOnly || skilledSpec.CreditCost != 2 || skilledSpec.MonthlyUSD != 0 || skilledSpec.ParentSuiteID != PluginShipLog {
		t.Fatalf("expected Skilled to be on-demand-only 1st-party plugin (2 cr, parent shiplog), got ok=%v spec=%+v", ok, skilledSpec)
	}
	if adrSpec, ok := cat.Resolve(PluginADRSlug); !ok || adrSpec.ID != PluginLore || adrSpec.Name != "ADR" || !adrSpec.Available || !adrSpec.IncludedInPlan || !adrSpec.IsFirstParty() || !adrSpec.OnDemandOnly || adrSpec.CreditCost != 1 || adrSpec.ParentSuiteID != PluginShipLog {
		t.Fatalf("expected ADR slug to resolve to on-demand-only PluginLore (1 cr, parent shiplog), got ok=%v spec=%+v", ok, adrSpec)
	}
	if PluginSlug(PluginLore) != PluginADRSlug || CanonicalPluginID(PluginADRSlug) != PluginLore {
		t.Fatalf("unexpected adr slug/canonical mapping: slug=%q canonical=%q", PluginSlug(PluginLore), CanonicalPluginID(PluginADRSlug))
	}
	// Retired standalone duplicates should no longer appear in the top-level catalog
	for _, retired := range []string{PluginAttest, PluginDebtRadar, PluginPolygraph, PluginSchemaWatch, PluginStride, PluginTestForge, PluginGuideCraft, PluginLore, PluginTechRadar, PluginSkilled} {
		if _, exists := cat.Get(retired); exists {
			t.Fatalf("retired standalone plugin %q should be consolidated out of catalog", retired)
		}
	}
	if pgSpec, ok := cat.Resolve(PluginPolygraph); !ok || !pgSpec.Available || !pgSpec.IncludedInPlan || !pgSpec.IsFirstParty() || pgSpec.CreditCost != 1 || pgSpec.ParentSuiteID != PluginAegis {
		t.Fatalf("expected Polygraph to be IncludedInPlan 1st-party (1 cr under Aegis), got %+v", pgSpec)
	}
	if _, ok := cat.Resolve("robocop"); ok {
		t.Fatalf("removed plugin robocop should not resolve in catalog")
	}

	// Register a 3rd-party paid plugin to verify Stripe flat-tier checkout, upgrade, and webhook parsing still work.
	cat.Plugins["acme_paid"] = PluginSpec{
		ID:                  "acme_paid",
		Name:                "Acme Paid Analyzer",
		Available:           true,
		MonthlyUSD:          29,
		IncludedMonthlyDocs: StarterMonthlyDocs,
		UnitLabel:           "report",
		StripePriceID:       "price_acme_starter",
		Tiers: []PluginTier{
			{ID: PluginTierStarter, Name: "Starter", MonthlyUSD: 29, IncludedMonthlyDocs: StarterMonthlyDocs, StripePriceID: "price_acme_starter"},
			{ID: PluginTierGrowth, Name: "Growth", MonthlyUSD: 79, IncludedMonthlyDocs: GrowthMonthlyDocs, StripePriceID: "price_acme_growth"},
			{ID: PluginTierScale, Name: "Scale", MonthlyUSD: 199, IncludedMonthlyDocs: ScaleMonthlyDocs, StripePriceID: "price_acme_scale"},
		},
	}
	cat.order = append(cat.order, "acme_paid")
	acmeSpec, _ := cat.Get("acme_paid")
	if acmeSpec.IsFirstParty() {
		t.Fatalf("3rd-party plugin must not be marked IsFirstParty")
	}

	// Checkout attaches flat tier price only (zero metered line items)
	growthTier, _ := acmeSpec.Tier(PluginTierGrowth)
	chkURL, err := PluginCheckoutSession(ts.Client(), PluginCheckoutParams{
		Secret:     "sk_test_123",
		APIBase:    ts.URL,
		PluginID:   "acme_paid",
		TierID:     PluginTierGrowth,
		PriceID:    growthTier.StripePriceID,
		OrgID:      "org_abc",
		CustomerID: "cus_123",
		SuccessURL: "https://app.23step.com/app/marketplace/acme_paid?sub=ok",
		CancelURL:  "https://app.23step.com/app/marketplace/catalog?sub=cancel",
	})
	if err != nil || !strings.HasPrefix(chkURL, "https://checkout.stripe.com/") {
		t.Fatalf("checkout err=%v url=%q", err, chkURL)
	}
	if lastForm.Get("line_items[1][price]") != "" {
		t.Fatalf("flat-tier checkout must not attach metered overage line item: %v", lastForm)
	}
	if lastForm.Get("metadata[tier]") != "growth" || lastForm.Get("subscription_data[metadata][tier]") != "growth" {
		t.Fatalf("missing tier metadata: %v", lastForm)
	}

	// Prorated tier upgrade swaps price ID cleanly
	upRes, err := UpdatePluginSubscriptionPrice(ts.Client(), "sk_test_123", ts.URL, "sub_plug_1", "price_acme_scale", PluginTierScale)
	if err != nil || upRes.Status != "active" || lastForm.Get("items[0][price]") != "price_acme_scale" {
		t.Fatalf("upgrade failed: err=%v res=%+v form=%v", err, upRes, lastForm)
	}

	// Webhook resolves tier + included docs from price item
	evBytes, _ := json.Marshal(map[string]any{
		"type": "customer.subscription.updated",
		"data": map[string]any{
			"object": map[string]any{
				"id":       "sub_plug_1",
				"status":   "active",
				"customer": "cus_123",
				"metadata": map[string]any{"kind": "plugin", "org_id": "org_abc", "plugin_id": "acme_paid"},
				"items": map[string]any{
					"data": []any{
						map[string]any{"id": "si_1", "price": map[string]any{"id": "price_acme_scale"}},
					},
				},
			},
		},
	})
	chg, isPlug, err := ApplyPluginEvent(evBytes, cat, "", "")
	if err != nil || !isPlug || chg.PluginID != "acme_paid" || chg.TierID != PluginTierScale || chg.IncludedMonthlyDocs != 1500 {
		t.Fatalf("unexpected webhook parse: isPlug=%v err=%v chg=%+v", isPlug, err, chg)
	}
}
