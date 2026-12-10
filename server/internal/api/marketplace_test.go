package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/server/internal/billing"
	"github.com/23Step/23step/server/internal/lastlook"
	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/marketplace"
	"github.com/23Step/23step/server/internal/tenant"
)

func mpBearerReq(t *testing.T, method, targetURL, body string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, targetURL, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestMarketplaceSubscribeWebhookIsolationAndLastLookFlow(t *testing.T) {
	stripeMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/checkout/sessions":
			if r.Form.Get("metadata[kind]") != "plugin" || r.Form.Get("metadata[plugin_id]") != "acme_paid" {
				t.Errorf("expected plugin metadata on checkout, got %v", r.Form)
			}
			_, _ = w.Write([]byte(`{"url":"https://checkout.stripe.com/c/pay/cs_acme_123"}`))
		case "/v1/subscriptions/sub_acme_addon":
			cae := r.Form.Get("cancel_at_period_end") == "true"
			_, _ = fmt.Fprintf(w, `{"id":"sub_acme_addon","status":"active","cancel_at_period_end":%v,"current_period_end":1893456000}`, cae)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer stripeMock.Close()

	vertexMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sc := lastlook.StructuredLastLook{
			Verdict:       lastlook.VerdictSafeToMerge,
			VerdictReason: "Tests passed (exit 0) and diff is isolated to marketplace Temporal workflow.",
			TLDR:          "Implemented Temporal workflow orchestration and verified end-to-end LastLook generation.",
			WhatLastLookCaught: []lastlook.FindingItem{
				{Severity: "verified", Category: "Verification", Title: "Unit suite passed", Evidence: "`go test ./...` exited 0."},
				{Severity: "verified", Category: "Test Integrity", Title: "No existing assertions removed", Evidence: "Only additive test cases recorded."},
			},
			Diagram: lastlook.DiagramSection{
				Title:   "Temporal Marketplace Dispatch",
				Caption: "Session Lifecycle Workflow -> Plugin Child Workflow -> LastLook Activity",
				Mermaid: "flowchart LR\n  Session[\"Session Lifecycle\"] -->|Dispatch| LastLookWF[\"LastLook Child Workflow\"]\n  LastLookWF -->|Vertex AI| Brief[\"8-Section Brief\"]",
			},
			Background: "Customer requested Temporal workflow orchestration + Vertex AI LastLook plugin.",
			Decisions: []lastlook.DecisionItem{
				{Decision: "Separate Stripe subscription per plugin", AlternativeConsidered: "Multi-item base subscription", WhyChosen: "Prevents plugin unsubscribe from touching base plan."},
			},
		}
		scRaw, _ := json.Marshal(sc)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"candidates":[{"content":{"parts":[{"text":%q}]}}],"usageMetadata":{"promptTokenCount":900,"candidatesTokenCount":320}}`, string(scRaw))
	}))
	defer vertexMock.Close()

	webhookSecret := "whsec_test_marketplace"
	srv, err := New(Config{
		Token:                   testToken,
		MediaKey:                testMediaKey,
		Storage:                 "local",
		LocalDir:                t.TempDir(),
		OwnerEmail:              testOwner,
		Team:                    testMember,
		StripeSecret:            "sk_test_mp",
		StripeWebhook:           webhookSecret,
		StripePrice:             "price_pro",
		StripePriceTeam:         "price_team",
		StripeAPI:               stripeMock.URL,
		SessionCompleteQuiet:    20 * time.Millisecond,
		VertexProject:           "step23-test",
		VertexEndpoint:          vertexMock.URL,
		VertexAPIKey:            "vertex-test-key",
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.stripeClient = stripeMock.Client()
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(func() {
		time.Sleep(250 * time.Millisecond)
		_ = srv.Close()
	})
	t.Cleanup(ts.Close)

	ctx := context.Background()
	pOwner, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	// Put org on Team base plan ($80/mo) so we can prove plugin cancel/delete NEVER touches base plan!
	if err := srv.accounts.SetPlan(ctx, pOwner.OrgID, "team", "active", "cus_org_1", "sub_base_team"); err != nil {
		t.Fatal(err)
	}

	// 1. Unsubscribed org hitting /app/marketplace sees unified AI credits catalog & credits guide; /app/marketplace/lastlook redirects to catalog.
	resEntry := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace", "", testOwner)
	bodyEntry := readBody(t, resEntry)
	if resEntry.StatusCode != http.StatusOK || !strings.Contains(bodyEntry, "How AI credits work") || !strings.Contains(bodyEntry, "1 AI credit / review") {
		t.Fatalf("expected unified AI credits catalog with credits guide for Team org, got %d", resEntry.StatusCode)
	}
	for _, wantCatalog := range []string{
		"Built by 23step",
		"Enable all AI plugins",
		"How AI credits work",
		"One shared monthly pool",
		"Use cases",
		"Pull request &amp; merge triage",
		"Hidden risk &amp; regression checks",
		"Build your own plugin",
		"0 / 600 AI credits",
	} {
		if !strings.Contains(bodyEntry, wantCatalog) {
			t.Fatalf("marketplace catalog HTML missing %q", wantCatalog)
		}
	}
	for _, unwantedLeak := range []string{
		"Vertex AI",
		"Kafka",
		"Temporal",
		"Single Message Transform",
		"step23.plugin.lastlook.v1",
		"step23-marketplace-v1",
	} {
		if strings.Contains(bodyEntry, unwantedLeak) {
			t.Fatalf("marketplace catalog HTML leaked internal detail %q", unwantedLeak)
		}
	}

	noRedirClient := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	reqLastLookUnsub, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/marketplace/lastlook", nil)
	reqLastLookUnsub.AddCookie(stepCookie(testOwner))
	resLastLookUnsub, err := noRedirClient.Do(reqLastLookUnsub)
	if err != nil {
		t.Fatal(err)
	}
	resLastLookUnsub.Body.Close()
	if resLastLookUnsub.StatusCode != http.StatusFound || resLastLookUnsub.Header.Get("Location") != "/app/marketplace/catalog" {
		t.Fatalf("expected redirect to catalog when unsubscribed, got %d %s", resLastLookUnsub.StatusCode, resLastLookUnsub.Header.Get("Location"))
	}

	// 2. Enable 1st-party LastLook in 1 click via POST /app/marketplace/plugins/lastlook/subscribe -> zero Stripe Checkout wall!
	reqSub, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/marketplace/plugins/lastlook/subscribe", nil)
	reqSub.AddCookie(stepCookie(testOwner))
	reqSub.Header.Set("Origin", ts.URL)
	resSub, err := noRedirClient.Do(reqSub)
	if err != nil {
		t.Fatal(err)
	}
	resSub.Body.Close()
	if resSub.StatusCode != http.StatusSeeOther || resSub.Header.Get("Location") != "/app/marketplace/lastlook?sub=enabled" {
		t.Fatalf("expected 303 direct 1-click enable to /app/marketplace/lastlook?sub=enabled, got %d %s", resSub.StatusCode, resSub.Header.Get("Location"))
	}

	// 3. Also prove isolated Stripe Checkout + webhook lifecycle still works cleanly for 3rd-party paid plugins
	//    without touching the org's base Team subscription.
	srv.plugins.Plugins["acme_paid"] = billing.PluginSpec{
		ID:                  "acme_paid",
		Name:                "Acme Paid Analyzer",
		Available:           true,
		IncludedInPlan:      false,
		MonthlyUSD:          39,
		IncludedMonthlyDocs: 200,
		UnitLabel:           "report",
		StripePriceID:       "price_acme_paid_starter",
		Tiers: []billing.PluginTier{
			{ID: billing.PluginTierStarter, Name: "Starter", MonthlyUSD: 39, IncludedMonthlyDocs: 200, StripePriceID: "price_acme_paid_starter"},
		},
	}
	req3P, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/marketplace/plugins/acme_paid/subscribe", nil)
	req3P.AddCookie(stepCookie(testOwner))
	req3P.Header.Set("Origin", ts.URL)
	res3P, err := noRedirClient.Do(req3P)
	if err != nil {
		t.Fatal(err)
	}
	res3P.Body.Close()
	if res3P.StatusCode != http.StatusSeeOther || !strings.HasPrefix(res3P.Header.Get("Location"), "https://checkout.stripe.com/") {
		t.Fatalf("expected 3rd-party paid plugin 303 to Stripe Checkout, got %d %s", res3P.StatusCode, res3P.Header.Get("Location"))
	}

	whActivate, _ := json.Marshal(map[string]any{
		"id":   "evt_acme_activate_1",
		"type": "checkout.session.completed",
		"data": map[string]any{
			"object": map[string]any{
				"id":           "cs_acme_123",
				"mode":         "subscription",
				"customer":     "cus_org_1",
				"subscription": "sub_acme_addon",
				"metadata": map[string]any{
					"kind":      "plugin",
					"org_id":    pOwner.OrgID,
					"plugin_id": "acme_paid",
				},
			},
		},
	})
	whReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/billing/webhook", bytes.NewReader(whActivate))
	whReq.Header.Set("Stripe-Signature", signStripeWebhookTest(webhookSecret, string(whActivate), time.Now().Unix()))
	whRes, err := http.DefaultClient.Do(whReq)
	if err != nil {
		t.Fatal(err)
	}
	whRes.Body.Close()
	if whRes.StatusCode != http.StatusOK {
		t.Fatalf("webhook activate status %d", whRes.StatusCode)
	}

	// Verify GET /app/plugins redirects directly to /app/marketplace/lastlook, while GET /app/marketplace stays on the Marketplace!
	reqPlugins, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/plugins", nil)
	reqPlugins.AddCookie(stepCookie(testOwner))
	resPlugins, err := noRedirClient.Do(reqPlugins)
	if err != nil {
		t.Fatal(err)
	}
	resPlugins.Body.Close()
	if resPlugins.StatusCode != http.StatusFound || resPlugins.Header.Get("Location") != "/app/marketplace/lastlook" {
		t.Fatalf("expected /app/plugins redirect to /app/marketplace/lastlook, got %d %s", resPlugins.StatusCode, resPlugins.Header.Get("Location"))
	}
	reqAfterSub, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/marketplace", nil)
	reqAfterSub.AddCookie(stepCookie(testOwner))
	resAfterSub, err := noRedirClient.Do(reqAfterSub)
	if err != nil {
		t.Fatal(err)
	}
	afterSubHTML := readBody(t, resAfterSub)
	if resAfterSub.StatusCode != http.StatusOK || !strings.Contains(afterSubHTML, `href="/app/marketplace" aria-current="page"`) || !strings.Contains(afterSubHTML, `Open Plugins (`) {
		t.Fatalf("expected /app/marketplace to stay on Marketplace (200) with Marketplace highlighted, got %d", resAfterSub.StatusCode)
	}

	// 4. Create & finalize a session with code edit trace + command, then trigger LastLook synthesis.
	createBody := `{"run_name":"Build Temporal marketplace router","session_id":"sess_lastlook_e2e","prompt":"Implement SessionDispatchWorkflow","git_repo":"23Step.com","git_branch":"feat/marketplace","screen_w":1280,"screen_h":800,"scale":1}`
	cRes := mpBearerReq(t, http.MethodPost, ts.URL+"/runs", createBody)
	var created contract.CreateRunResponse
	_ = json.NewDecoder(cRes.Body).Decode(&created)
	cRes.Body.Close()
	if created.RunID == "" {
		t.Fatal("missing run_id")
	}
	_ = srv.accounts.InsertTraceEvents(ctx, pOwner, []tenant.TraceEvent{
		{
			ID: "te_edit_1", RunID: created.RunID, Kind: "tool_call", Ts: time.Now().UTC().Format(time.RFC3339Nano),
			ToolName: "edit_file", Model: "gemini-2.5-pro", InputTokens: 1200, OutputTokens: 400,
			Args: `{"Path":"web-app/internal/marketplace/workflows.go","Target":"return nil, nil","Replacement":"return results, firstErr"}`,
		},
	})
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/commands",
		`{"seq":1,"command":"go test ./internal/marketplace","exit_code":0,"started_at":"2026-11-24T20:00:00Z","duration_ms":420}`).Body.Close()
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	// Trigger on-demand LastLook generation via POST /app/marketplace/lastlook/sess_lastlook_e2e/generate.
	genReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/marketplace/lastlook/sess_lastlook_e2e/generate", nil)
	genReq.AddCookie(stepCookie(testOwner))
	genReq.Header.Set("Origin", ts.URL)
	genRes, err := noRedirClient.Do(genReq)
	if err != nil {
		t.Fatal(err)
	}
	genRes.Body.Close()
	if genRes.StatusCode != http.StatusSeeOther {
		t.Fatalf("generate expected 303, got %d", genRes.StatusCode)
	}

	// Render LastLook reader and verify all 9 sections + order + inline SVG diagram + diff hunk.
	docRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/lastlook/sess_lastlook_e2e", "", testOwner)
	docHTML := readBody(t, docRes)
	if docRes.StatusCode != http.StatusOK {
		t.Fatalf("lastlook doc status %d: %s", docRes.StatusCode, docHTML)
	}
	if strings.Contains(docHTML, "Diagram or Change Diagram") || strings.Contains(docHTML, "What LastLook Caught") || strings.Contains(docHTML, "Background &amp; Decisions") {
		t.Fatal("LastLook reader must not use legacy section titles")
	}
	orderedSections := []string{
		"<h2>1. TLDR</h2>",
		"<h2>2. What LastLook Flagged</h2>",
		"<h2>3. Decisions</h2>",
		"<h2>4. Visual Proof</h2>",
		"<h2>5. Diagram</h2>",
		"<h2>6. Code Changes</h2>",
		"<h2>7. Background</h2>",
		"<h2>8. Data Table</h2>",
		"<h2>9. Appendix</h2>",
	}
	prevPos := -1
	for _, want := range orderedSections {
		pos := strings.Index(docHTML, want)
		if pos < 0 {
			t.Fatalf("LastLook reader HTML missing %q", want)
		}
		if pos <= prevPos {
			t.Fatalf("LastLook reader section %q appeared out of order", want)
		}
		prevPos = pos
	}
	for _, want := range []string{
		"Safe to merge",
		"/ 100",
		`class="lastlook-diagram-svg"`,
		"workflows.go",
		`id="sec-decisions"`,
		`id="sec-background"`,
	} {
		if !strings.Contains(docHTML, want) {
			t.Fatalf("LastLook reader HTML missing %q", want)
		}
	}

	// Verify /app/sessions displays the cross-link "✦ LastLook →" badge!
	sessPageRes := sessionReq(t, http.MethodGet, ts.URL+"/app/sessions", "", testOwner)
	sessPageHTML := readBody(t, sessPageRes)
	if !strings.Contains(sessPageHTML, `/app/marketplace/lastlook/sess_lastlook_e2e`) || !strings.Contains(sessPageHTML, "✦ LastLook →") {
		t.Fatalf("expected LastLook cross-link on /app/sessions")
	}

	// Verify visibility isolation: private session LastLook brief is forbidden to testMember!
	memberRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/lastlook/sess_lastlook_e2e", "", testMember)
	memberRes.Body.Close()
	if memberRes.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for private LastLook brief accessed by teammate, got %d", memberRes.StatusCode)
	}

	// 5. Disable 1st-party LastLook immediately AND cancel 3rd-party Stripe plugin + deliver customer.subscription.deleted,
	//    proving orgs.plan is STILL "team" (active)!
	unsubReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/marketplace/plugins/lastlook/unsubscribe", nil)
	unsubReq.AddCookie(stepCookie(testOwner))
	unsubReq.Header.Set("Origin", ts.URL)
	unsubRes, err := noRedirClient.Do(unsubReq)
	if err != nil {
		t.Fatal(err)
	}
	unsubRes.Body.Close()
	if unsubRes.StatusCode != http.StatusSeeOther || unsubRes.Header.Get("Location") != "/app/marketplace/catalog?sub=removed" {
		t.Fatalf("included plugin disable expected 303 to ?sub=removed, got %d %s", unsubRes.StatusCode, unsubRes.Header.Get("Location"))
	}
	subLastLookAfter, err := srv.accounts.GetPluginSubscription(ctx, pOwner.OrgID, tenant.PluginLastLook)
	if err != nil || subLastLookAfter.Active(time.Now().UTC()) || subLastLookAfter.Status != "canceled" {
		t.Fatalf("expected included LastLook plugin immediately canceled on disable: %+v err=%v", subLastLookAfter, err)
	}

	unsub3P, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/marketplace/plugins/acme_paid/unsubscribe", nil)
	unsub3P.AddCookie(stepCookie(testOwner))
	unsub3P.Header.Set("Origin", ts.URL)
	unsub3PRes, err := noRedirClient.Do(unsub3P)
	if err != nil {
		t.Fatal(err)
	}
	unsub3PRes.Body.Close()
	if unsub3PRes.StatusCode != http.StatusSeeOther {
		t.Fatalf("3rd-party unsubscribe status %d", unsub3PRes.StatusCode)
	}
	sub3PAfterCancel, err := srv.accounts.GetPluginSubscription(ctx, pOwner.OrgID, "acme_paid")
	if err != nil || !sub3PAfterCancel.CancelAtPeriodEnd || !sub3PAfterCancel.Active(time.Now().UTC()) {
		t.Fatalf("expected 3rd-party Stripe sub active-until-period-end after unsubscribe: %+v err=%v", sub3PAfterCancel, err)
	}

	// Period ends -> Stripe sends customer.subscription.deleted for sub_acme_addon (even WITHOUT metadata!).
	whDeleted, _ := json.Marshal(map[string]any{
		"id":   "evt_acme_deleted_1",
		"type": "customer.subscription.deleted",
		"data": map[string]any{
			"object": map[string]any{
				"id":       "sub_acme_addon",
				"customer": "cus_org_1",
				"status":   "canceled",
			},
		},
	})
	whDelReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/billing/webhook", bytes.NewReader(whDeleted))
	whDelReq.Header.Set("Stripe-Signature", signStripeWebhookTest(webhookSecret, string(whDeleted), time.Now().Unix()))
	whDelRes, err := http.DefaultClient.Do(whDelReq)
	if err != nil {
		t.Fatal(err)
	}
	whDelRes.Body.Close()

	orgAfter, err := srv.accounts.Org(ctx, pOwner.OrgID)
	if err != nil {
		t.Fatal(err)
	}
	if orgAfter.Plan != "team" || orgAfter.PlanStatus != "active" || orgAfter.StripeSub != "sub_base_team" {
		t.Fatalf("CRITICAL: plugin deletion corrupted base plan! got %+v", orgAfter)
	}
	subFinal, _ := srv.accounts.GetPluginSubscription(ctx, pOwner.OrgID, "acme_paid")
	if subFinal.Active(time.Now().UTC()) || subFinal.Status != "canceled" {
		t.Fatalf("expected 3rd-party plugin subscription canceled after period end, got %+v", subFinal)
	}
}

func TestFreeAutoRunLastLookTrialOnFirstFivePushOrPRSessions(t *testing.T) {
	vertexMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sc := lastlook.StructuredLastLook{
			Verdict:       lastlook.VerdictSafeToMerge,
			VerdictReason: "Pushed branch with green unit tests.",
			TLDR:          "Auto-run LastLook brief on first pushed session.",
		}
		scRaw, _ := json.Marshal(sc)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"candidates":[{"content":{"parts":[{"text":%q}]}}],"usageMetadata":{"promptTokenCount":500,"candidatesTokenCount":150}}`, string(scRaw))
	}))
	defer vertexMock.Close()

	srv, err := New(Config{
		Token:                testToken,
		MediaKey:             testMediaKey,
		Storage:              "local",
		LocalDir:             t.TempDir(),
		OwnerEmail:           testOwner,
		Team:                 testMember,
		SessionCompleteQuiet: 10 * time.Minute,
		VertexProject:        "step23-test",
		VertexEndpoint:       vertexMock.URL,
		VertexAPIKey:         "vertex-test-key",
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

	// Org is on Free plan with ZERO plugin subscriptions.
	// 1. ResolveEntitledPlugins should automatically include "lastlook" for the first 5 pushed/PR sessions.
	acts := marketplace.NewActivities(srv.accounts, serverObjectReader{srv: srv}, marketplace.NewEntitlementCache(), nil, nil)
	entitled, err := acts.ResolveEntitledPlugins(ctx, marketplace.ResolveEntitlementsInput{OrgID: pOwner.OrgID})
	if err != nil || len(entitled) != 1 || entitled[0] != tenant.PluginLastLook {
		t.Fatalf("expected auto-trial lastlook entitlement on fresh Free org, got %v err=%v", entitled, err)
	}

	// 2. Non-push/PR session MUST be skipped by free auto-trial (no brief, no credit or auto-lastlook debit).
	cNoPush := mpBearerReq(t, http.MethodPost, ts.URL+"/runs",
		`{"run_name":"Local experiment","session_id":"sess_no_push","prompt":"Run local check","git_repo":"23Step.com","git_branch":"main","screen_w":1280,"screen_h":800,"scale":1}`)
	var rNoPush contract.CreateRunResponse
	_ = json.NewDecoder(cNoPush.Body).Decode(&rNoPush)
	cNoPush.Body.Close()
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+rNoPush.RunID+"/commands",
		`{"seq":1,"command":"go test ./...","exit_code":0,"started_at":"2026-11-26T10:00:00Z","duration_ms":250}`).Body.Close()
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+rNoPush.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	envNoPush, err := acts.AssembleSessionSnapshot(ctx, marketplace.AssembleSessionInput{
		OrgID:         pOwner.OrgID,
		SessionID:     "sess_no_push",
		TriggerSource: marketplace.TriggerAutoCompleted,
	})
	if err != nil {
		t.Fatalf("assemble non-push snapshot: %v", err)
	}
	if _, err := srv.lastlookWorker.HandleSession(ctx, envNoPush); err != nil {
		t.Fatalf("handle non-push session: %v", err)
	}
	if _, gerr := srv.accounts.GetLastLookDocument(ctx, pOwner, "sess_no_push"); gerr == nil {
		t.Fatal("non-push session must not trigger free auto-run LastLook")
	}
	orgAfterNoPush, _ := srv.accounts.Org(ctx, pOwner.OrgID)
	if orgAfterNoPush.AutoLastLookCount != 0 || orgAfterNoPush.EffectiveAICreditsUsed(time.Now().UTC()) != 0 {
		t.Fatalf("non-push session debited counts: auto=%d credits=%d", orgAfterNoPush.AutoLastLookCount, orgAfterNoPush.EffectiveAICreditsUsed(time.Now().UTC()))
	}

	// 3. Pushed/PR session MUST auto-run LastLook, create a ready brief, increment auto_lastlook_count=1 and ai_credits_used=1!
	cPush := mpBearerReq(t, http.MethodPost, ts.URL+"/runs",
		`{"run_name":"Ship OAuth 2.1","session_id":"sess_auto_push_1","prompt":"Implement MCP OAuth 2.1 and push","git_repo":"23Step.com","git_branch":"feat/oauth","screen_w":1280,"screen_h":800,"scale":1}`)
	var rPush contract.CreateRunResponse
	_ = json.NewDecoder(cPush.Body).Decode(&rPush)
	cPush.Body.Close()
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+rPush.RunID+"/commands",
		`{"seq":1,"command":"git push -u origin feat/oauth","exit_code":0,"started_at":"2026-11-26T10:05:00Z","duration_ms":410}`).Body.Close()
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+rPush.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	envPush, err := acts.AssembleSessionSnapshot(ctx, marketplace.AssembleSessionInput{
		OrgID:         pOwner.OrgID,
		SessionID:     "sess_auto_push_1",
		TriggerSource: marketplace.TriggerAutoCompleted,
	})
	if err != nil {
		t.Fatalf("assemble pushed snapshot: %v", err)
	}
	resPush, err := srv.lastlookWorker.HandleSession(ctx, envPush)
	if err != nil || !resPush.Processed {
		t.Fatalf("expected auto-run LastLook generation on pushed session, got res=%+v err=%v", resPush, err)
	}
	doc, err := srv.accounts.GetLastLookDocument(ctx, pOwner, "sess_auto_push_1")
	if err != nil || doc.Status != tenant.LastLookStatusReady {
		t.Fatalf("expected ready auto-run LastLook doc, got %+v err=%v", doc, err)
	}
	orgAfterPush, _ := srv.accounts.Org(ctx, pOwner.OrgID)
	if orgAfterPush.AutoLastLookCount != 1 || orgAfterPush.EffectiveAICreditsUsed(time.Now().UTC()) != 1 {
		t.Fatalf("expected auto_lastlook_count=1 and ai_credits_used=1, got auto=%d credits=%d", orgAfterPush.AutoLastLookCount, orgAfterPush.EffectiveAICreditsUsed(time.Now().UTC()))
	}

	// 4. After 5 free auto-LastLook reviews, ResolveEntitledPlugins stops auto-including LastLook.
	for i := 1; i < lastlook.FreeAutoLastLookLimit; i++ {
		if _, err := srv.accounts.IncrementOrgAutoLastLookCount(ctx, pOwner.OrgID); err != nil {
			t.Fatal(err)
		}
	}
	entitledAfter5, err := acts.ResolveEntitledPlugins(ctx, marketplace.ResolveEntitlementsInput{OrgID: pOwner.OrgID})
	if err != nil || len(entitledAfter5) != 0 {
		t.Fatalf("expected auto-trial lastlook disabled after 5 auto-runs, got %v err=%v", entitledAfter5, err)
	}

	// 5. Explicit user opt-out (subscribing then disabling -> canceled row) prevents auto-run even when count < 5!
	otherOwner, err := srv.accounts.EnsureUserOrg(ctx, "optout-lastlook@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.accounts.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
		OrgID: otherOwner.OrgID, PluginID: tenant.PluginLastLook, Status: "canceled",
	}); err != nil {
		t.Fatal(err)
	}
	entitledOptOut, err := acts.ResolveEntitledPlugins(ctx, marketplace.ResolveEntitlementsInput{OrgID: otherOwner.OrgID})
	if err != nil || len(entitledOptOut) != 0 {
		t.Fatalf("expected explicit opt-out org to skip auto-trial lastlook, got %v err=%v", entitledOptOut, err)
	}
}

func TestMarketplaceLastLookBrowserE2E(t *testing.T) {
	t.Parallel()
	requireChrome(t)
	srv, err := New(Config{
		Token:                testToken,
		MediaKey:             testMediaKey,
		Storage:              "local",
		LocalDir:             t.TempDir(),
		OwnerEmail:           testOwner,
		Team:                 testMember,
		GoogleClient:         "test-client.apps.googleusercontent.com",
		SessionCompleteQuiet: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	// Seed a multi-step completed session with a PNG screenshot + file edit + passing test command.
	ctx := context.Background()
	pOwner, _ := srv.accounts.PrincipalForEmail(ctx, testOwner)
	cRes := mpBearerReq(t, http.MethodPost, ts.URL+"/runs",
		`{"run_name":"Polish live progress bar","session_id":"sess_browser_lastlook","prompt":"Smooth progress bar jumps and add unit tests","git_repo":"23Step.com","git_branch":"main","screen_w":1280,"screen_h":800,"scale":1}`)
	var created contract.CreateRunResponse
	_ = json.NewDecoder(cRes.Body).Decode(&created)
	cRes.Body.Close()

	// Upload a visual frame so Section "3. Visual Proof" renders a real keyframe thumbnail!
	img := image.NewNRGBA(image.Rect(0, 0, 640, 360))
	for y := 0; y < 360; y++ {
		for x := 0; x < 640; x++ {
			c := color.NRGBA{R: 15, G: 23, B: 42, A: 255}
			if y > 40 && y < 52 && x > 40 && x < 520 {
				c = color.NRGBA{R: 52, G: 211, B: 153, A: 255}
			}
			img.SetNRGBA(x, y, c)
		}
	}
	var pngBuf bytes.Buffer
	_ = png.Encode(&pngBuf, img)
	img2 := image.NewNRGBA(image.Rect(0, 0, 640, 360))
	for y := 0; y < 360; y++ {
		for x := 0; x < 640; x++ {
			c := color.NRGBA{R: 12, G: 19, B: 36, A: 255}
			if y > 40 && y < 56 && x > 40 && x < 600 {
				c = color.NRGBA{R: 56, G: 189, B: 248, A: 255}
			}
			img2.SetNRGBA(x, y, c)
		}
	}
	var pngBuf2 bytes.Buffer
	_ = png.Encode(&pngBuf2, img2)

	fRes := mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/frames",
		`{"frames":[`+
			`{"seq":1,"trigger":"click","ts":"2026-11-24T20:09:30Z","x":80,"y":46,"window_title":"23step Live Dock (Before)","app":"Chrome","url":"http://127.0.0.1:8080/app/dashboard","description":"Initial jumpy progress bar at 45%"},`+
			`{"seq":2,"trigger":"click","ts":"2026-11-24T20:10:00Z","x":120,"y":46,"window_title":"23step Live Dock (After)","app":"Chrome","url":"http://127.0.0.1:8080/app/dashboard","description":"Verified monotonic progress bar at 94%"}`+
			`]}`)
	var fOut contract.BatchFrameResponse
	_ = json.NewDecoder(fRes.Body).Decode(&fOut)
	fRes.Body.Close()
	for idx, fr := range fOut.Frames {
		payloadBytes := pngBuf.Bytes()
		if idx == 1 {
			payloadBytes = pngBuf2.Bytes()
		}
		putReq, _ := http.NewRequest(http.MethodPut, fr.UploadURL, bytes.NewReader(payloadBytes))
		putReq.Header.Set("Content-Type", "image/png")
		putReq.Header.Set(contract.GenerationMatchHeader, contract.GenerationMatchValue)
		putRes, perr := http.DefaultClient.Do(putReq)
		if perr == nil {
			putRes.Body.Close()
		}
	}

	_ = srv.accounts.InsertTraceEvents(ctx, pOwner, []tenant.TraceEvent{
		{
			ID: "te_ui_1", RunID: created.RunID, Kind: "tool_call", Ts: "2026-11-24T20:09:00Z",
			ToolName: "edit_file", Model: "gemini-2.5-pro", InputTokens: 3400, OutputTokens: 890, TotalTokens: 4290,
			Args: `{"Path":"web-app/internal/api/assets/nav.js","Target":"bar.style.width = pct + '%';","Replacement":"bar.style.width = Math.max(prevPct, pct) + '%';"}`,
		},
	})
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/commands",
		`{"seq":1,"command":"go test ./internal/api -run TestProgress","exit_code":0,"started_at":"2026-11-24T20:11:00Z","duration_ms":610}`).Body.Close()
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	// Launch headless Chrome over loopback CDP (per AGENTS.md so background 23step captures live frames).
	port, _, logBuf := launchChrome(t)
	ws := waitPage(t, port, logBuf)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	setChromeWindow(t, port, ws, 1360, 920)

	// Step A: Visit /app/marketplace -> Simplified Marketplace renders with How AI credits work, uniform tiles, and expandable detail modal.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/marketplace"})
	time.Sleep(1100 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.querySelector('[data-plugin-tile="lastlook"]') && !!document.getElementById('how-credits-work')`)
	if cur := evalJS(t, ws, `document.querySelector('#account-menu a[aria-current="page"]').textContent`); cur != "Marketplace" {
		t.Fatalf("expected Marketplace active in profile menu, got %q", cur)
	}
	if uniform := evalJS(t, ws, `(function(){
		var cards = document.querySelectorAll('[data-plugin-tile]');
		if (cards.length < 2) return "false";
		var w0 = Math.round(cards[0].getBoundingClientRect().width);
		var w1 = Math.round(cards[1].getBoundingClientRect().width);
		var inlineUC = cards[0].querySelector('.mp-usecases');
		return String(w0 === w1 && !inlineUC);
	})()`); uniform != "true" {
		t.Fatalf("expected uniform plugin tile widths without inline use-cases, got %q", uniform)
	}
	evalJS(t, ws, `document.querySelector('[data-plugin-tile="lastlook"] [data-open-plugin-detail="lastlook"]').click()`)
	waitJS(t, ws, `document.getElementById('plugin-lastlook').classList.contains('is-open') && document.getElementById('plugin-lastlook').offsetHeight > 0`)
	saveShot(t, ws, "marketplace-catalog.png")

	// Step B: Click "Enable LastLook" inside modal -> toggles in place without page reload, then click "Open LastLook →"!
	evalJS(t, ws, `window.__lastlookModalNoReload = "stay"; document.querySelector('#plugin-lastlook form button[type="submit"]').click()`)
	waitJS(t, ws, `document.getElementById('plugin-lastlook').classList.contains('is-open') && !!document.querySelector('#plugin-lastlook a[href="/app/marketplace/lastlook"]') && !!document.querySelector('[data-plugin-tile="lastlook"].is-subscribed form[action*="/unsubscribe"] button')`)
	if stayed := evalJS(t, ws, `window.__lastlookModalNoReload`); stayed != "stay" {
		t.Fatalf("expected enabling LastLook from modal not to reload page, sentinel=%q", stayed)
	}
	evalJS(t, ws, `document.querySelector('#plugin-lastlook a[href="/app/marketplace/lastlook"]').click()`)
	waitJS(t, ws, `window.location.pathname.indexOf("/app/marketplace/lastlook") === 0 && document.querySelector('.site-nav a[aria-current="page"]').textContent === 'Plugins'`)
	saveShot(t, ws, "marketplace-lastlook-feed.png")

	// Step C: Navigate to /app/marketplace/lastlook/sess_browser_lastlook (triggering synthesis if not yet ready).
	if hasCard := evalJS(t, ws, `!!document.querySelector('a[href="/app/marketplace/lastlook/sess_browser_lastlook"]')`); hasCard != "true" {
		evalJS(t, ws, `(function(){ var btn = document.querySelector('.lastlook-trigger-btn'); if (btn) btn.click(); })()`)
		time.Sleep(1200 * time.Millisecond)
		ws = waitPage(t, port, logBuf)
	} else {
		cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/marketplace/lastlook/sess_browser_lastlook"})
		time.Sleep(1100 * time.Millisecond)
		ws = waitPage(t, port, logBuf)
	}
	waitJS(t, ws, `!!document.querySelector('#sec-diagram .lastlook-diagram-svg') && !!document.querySelector('#sec-code-changes') && !!document.querySelector('#sec-decisions') && !!document.querySelector('#sec-background')`)
	if secOrder := evalJS(t, ws, `Array.from(document.querySelectorAll('.lastlook-sections > section[data-lastlook-sec]')).map(function(s){ return s.id; }).join(',')`); !strings.HasPrefix(secOrder, "sec-tldr,sec-findings,sec-decisions,sec-visual,sec-diagram,sec-code-changes,sec-background,sec-datatable,sec-appendix") {
		t.Fatalf("unexpected LastLook section DOM order: %q", secOrder)
	}
	if diagHeading := evalJS(t, ws, `document.querySelector('#sec-diagram h2').textContent`); diagHeading != "5. Diagram" {
		t.Fatalf("expected '5. Diagram' heading, got %q", diagHeading)
	}

	// Verify interactive Visual Proof slider (1 / 2 -> Next -> 2 / 2), Before/After compare curtain, and section collapse/expand!
	waitJS(t, ws, `document.querySelector('[data-slide-counter]').textContent.trim() === '1 / 2'`)
	evalJS(t, ws, `document.querySelector('[data-slide-next]').click()`)
	waitJS(t, ws, `document.querySelector('[data-slide-counter]').textContent.trim() === '2 / 2'`)
	evalJS(t, ws, `document.querySelector('[data-visual-mode="compare"]').click()`)
	waitJS(t, ws, `!document.querySelector('[data-visual-pane="compare"]').hidden`)
	evalJS(t, ws, `(function(){
		var r = document.querySelector('[data-compare-range]');
		r.value = '35';
		r.dispatchEvent(new Event('input', {bubbles: true}));
	})()`)
	time.Sleep(800 * time.Millisecond)
	saveShot(t, ws, "marketplace-lastlook-compare.png")

	// Verify collapsible sections & per-file diff toggle + Expand All.
	evalJS(t, ws, `document.querySelector('#sec-tldr [data-sec-toggle]').click()`)
	waitJS(t, ws, `document.getElementById('sec-tldr').classList.contains('is-collapsed')`)
	evalJS(t, ws, `document.getElementById('lastlook-expand-all').click()`)
	waitJS(t, ws, `!document.getElementById('sec-tldr').classList.contains('is-collapsed') && !document.getElementById('sec-appendix').classList.contains('is-collapsed')`)
	evalJS(t, ws, `document.querySelector('[data-visual-mode="slider"]').click()`)
	time.Sleep(800 * time.Millisecond)
	saveShot(t, ws, "marketplace-lastlook-reader.png")

	// Step D: Verify LastLook plugin workspace has NO billing/unsubscribe clutter, and Marketplace cleanly turns off LastLook!
	if hasBillingClutter := evalJS(t, ws, `String(!!document.querySelector('[data-open-unsub-modal]') || !!document.querySelector('.mp-quota-pill'))`); hasBillingClutter != "false" {
		t.Fatalf("expected included LastLook plugin workspace to stay free of billing/unsubscribe clutter, got %s", hasBillingClutter)
	}
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/marketplace"})
	time.Sleep(1000 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.querySelector('[data-plugin-tile="lastlook"].is-subscribed form[action*="/unsubscribe"] button')`)
	saveShot(t, ws, "marketplace-enabled-state.png")
}

func TestLastLookSettingsRBACAndOnDemandLiveWidgetsBrowserE2E(t *testing.T) {
	t.Parallel()
	requireChrome(t)
	srv, err := New(Config{
		Token:                testToken,
		MediaKey:             testMediaKey,
		Storage:              "local",
		LocalDir:             t.TempDir(),
		OwnerEmail:           testOwner,
		Team:                 testMember,
		GoogleClient:         "test-client.apps.googleusercontent.com",
		SessionCompleteQuiet: 10 * time.Minute,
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
	if err := srv.accounts.SetPlan(ctx, pOwner.OrgID, "team", "active", "", ""); err != nil {
		t.Fatal(err)
	}
	teamAdminEmail := "teamadmin@example.com"
	squadDevEmail := "squaddev@example.com"
	if _, err := srv.accounts.AddOrgMembers(ctx, pOwner, teamAdminEmail+","+squadDevEmail, true); err != nil {
		t.Fatal(err)
	}
	teamA, err := srv.accounts.CreateTeam(ctx, pOwner, "Core Platform")
	if err != nil {
		t.Fatal(err)
	}
	teamB, err := srv.accounts.CreateTeam(ctx, pOwner, "Mobile")
	if err != nil {
		t.Fatal(err)
	}
	_ = srv.accounts.AddTeamMember(ctx, pOwner, teamA.ID, teamAdminEmail)
	_ = srv.accounts.AddTeamMember(ctx, pOwner, teamA.ID, squadDevEmail)
	squadA, err := srv.accounts.CreateSquad(ctx, pOwner, teamA.ID, "Checkout Squad")
	if err != nil {
		t.Fatal(err)
	}
	squadB, err := srv.accounts.CreateSquad(ctx, pOwner, teamB.ID, "iOS Squad")
	if err != nil {
		t.Fatal(err)
	}
	_ = srv.accounts.AddSquadMember(ctx, pOwner, squadA.ID, squadDevEmail)

	// Subscribe org to LastLook in local mode and configure TriggerMode = on_demand.
	subJSON := func(email, method, path, payload string) (int, map[string]any) {
		var bodyReader *strings.Reader
		if payload != "" {
			bodyReader = strings.NewReader(payload)
		} else {
			bodyReader = strings.NewReader("")
		}
		req, nerr := http.NewRequest(method, ts.URL+path, bodyReader)
		if nerr != nil {
			t.Fatal(nerr)
		}
		req.AddCookie(stepCookie(email))
		req.Header.Set("Origin", ts.URL)
		req.Header.Set("Accept", "application/json")
		if payload != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		res, derr := http.DefaultClient.Do(req)
		if derr != nil {
			t.Fatal(derr)
		}
		defer res.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(res.Body).Decode(&out)
		return res.StatusCode, out
	}

	if code, _ := subJSON(testOwner, http.MethodPost, "/app/marketplace/plugins/lastlook/subscribe", ""); code != http.StatusOK {
		t.Fatalf("subscribe status = %d", code)
	}
	if code, out := subJSON(testOwner, http.MethodPost, "/app/marketplace/plugins/lastlook/settings", `{"trigger_mode":"push_or_pr"}`); code != http.StatusOK || out["trigger_mode"] != "push_or_pr" {
		t.Fatalf("set push_or_pr failed: %d %+v", code, out)
	}
	if code, out := subJSON(testOwner, http.MethodPost, "/app/marketplace/plugins/lastlook/settings", `{"trigger_mode":"on_demand"}`); code != http.StatusOK || out["trigger_mode"] != "on_demand" {
		t.Fatalf("set on_demand failed: %d %+v", code, out)
	}

	// Org Admin promotes teamAdminEmail to Team Admin on Core Platform.
	if code, _ := subJSON(testOwner, http.MethodPost, "/app/marketplace/plugins/lastlook/settings",
		fmt.Sprintf(`{"action":"team_admin","team_id":%q,"email":%q,"role":"admin"}`, teamA.ID, teamAdminEmail)); code != http.StatusOK {
		t.Fatalf("promote team admin failed: %d", code)
	}

	// Team Admin RBAC checks: CAN disable Checkout Squad; CANNOT disable iOS Squad, Core Platform team, Org, or TriggerMode!
	if code, _ := subJSON(teamAdminEmail, http.MethodPost, "/app/marketplace/plugins/lastlook/settings",
		fmt.Sprintf(`{"action":"squad_toggle","squad_id":%q,"enabled":false}`, squadA.ID)); code != http.StatusOK {
		t.Fatalf("team admin disabling own squad expected 200, got %d", code)
	}
	if code, _ := subJSON(teamAdminEmail, http.MethodPost, "/app/marketplace/plugins/lastlook/settings",
		fmt.Sprintf(`{"action":"squad_toggle","squad_id":%q,"enabled":false}`, squadB.ID)); code != http.StatusForbidden {
		t.Fatalf("team admin toggling other team squad expected 403, got %d", code)
	}
	if code, _ := subJSON(teamAdminEmail, http.MethodPost, "/app/marketplace/plugins/lastlook/settings",
		fmt.Sprintf(`{"action":"team_toggle","team_id":%q,"enabled":false}`, teamA.ID)); code != http.StatusForbidden {
		t.Fatalf("team admin toggling team expected 403, got %d", code)
	}
	if code, _ := subJSON(teamAdminEmail, http.MethodPost, "/app/marketplace/plugins/lastlook/settings",
		`{"action":"org_toggle","enabled":false}`); code != http.StatusForbidden {
		t.Fatalf("team admin toggling org expected 403, got %d", code)
	}
	if code, _ := subJSON(teamAdminEmail, http.MethodPost, "/app/marketplace/plugins/lastlook/settings",
		`{"trigger_mode":"all_sessions"}`); code != http.StatusForbidden {
		t.Fatalf("team admin changing trigger_mode expected 403, got %d", code)
	}

	// Seed a run for squadDevEmail while Checkout Squad is disabled -> on-demand LastLook request must be 403!
	pSquadDev, _ := srv.accounts.PrincipalForEmail(ctx, squadDevEmail)
	if err := srv.accounts.InsertRun(ctx, pSquadDev, tenant.RunMeta{
		ID: "run_sq_blocked", OrgID: pOwner.OrgID, OwnerEmail: squadDevEmail, ShareID: "shrsqblk", Name: "Blocked squad run", SessionID: "sess_sq_blocked",
		Visibility: contract.VisSquad, Discoverability: tenant.DiscSquad, CreatedAt: time.Now().UTC().Format(time.RFC3339), CreatedUnix: time.Now().Unix(), Finalized: true,
	}); err != nil {
		t.Fatal(err)
	}
	if code, out := subJSON(squadDevEmail, http.MethodPost, "/app/marketplace/lastlook/request", `{"session_id":"sess_sq_blocked"}`); code != http.StatusForbidden {
		t.Fatalf("expected 403 for disabled squad member requesting LastLook, got %d %+v", code, out)
	}

	// Seed two completed runs for testOwner (one with session_id for /app/runs, one standalone run for /s/{id}).
	c1 := mpBearerReq(t, http.MethodPost, ts.URL+"/runs",
		`{"run_name":"Add push_or_pr trigger mode","session_id":"sess_ondemand_runs","prompt":"Implement push_or_pr trigger mode for LastLook","git_repo":"23Step.com","git_branch":"feat/lastlook-settings","screen_w":1280,"screen_h":800,"scale":1}`)
	var r1 contract.CreateRunResponse
	_ = json.NewDecoder(c1.Body).Decode(&r1)
	c1.Body.Close()
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+r1.RunID+"/commands",
		`{"seq":1,"command":"git push -u origin feat/lastlook-settings","exit_code":0,"started_at":"2026-11-24T22:00:00Z","duration_ms":350}`).Body.Close()
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+r1.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	c2 := mpBearerReq(t, http.MethodPost, ts.URL+"/runs",
		`{"run_name":"Standalone run LastLook test","prompt":"Verify on-demand LastLook button inside /s/ viewer","git_repo":"23Step.com","git_branch":"main","screen_w":1280,"screen_h":800,"scale":1}`)
	var r2 contract.CreateRunResponse
	_ = json.NewDecoder(c2.Body).Decode(&r2)
	c2.Body.Close()
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+r2.RunID+"/commands",
		`{"seq":1,"command":"go test ./...","exit_code":0,"started_at":"2026-11-24T22:02:00Z","duration_ms":410}`).Body.Close()
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+r2.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	// Launch headless Chrome over loopback CDP (per AGENTS.md).
	port, _, logBuf := launchChrome(t)
	ws := waitPage(t, port, logBuf)
	setChromeWindow(t, port, ws, 1380, 920)

	// 1. Sign in as Team Admin and verify /app/marketplace/lastlook/settings shows Checkout Squad disabled and NOT Mobile's iOS Squad!
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(teamAdminEmail).Value, "url": ts.URL,
	})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/marketplace/lastlook/settings"})
	time.Sleep(1100 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, fmt.Sprintf(`!!document.querySelector('[data-lastlook-squad-row=%q]')`, squadA.ID))
	if hasOtherSquad := evalJS(t, ws, fmt.Sprintf(`!!document.querySelector('[data-lastlook-squad-row=%q]')`, squadB.ID)); hasOtherSquad != "false" {
		t.Fatalf("team admin must not see unmanaged team's squad in LastLook settings")
	}
	saveShot(t, ws, "lastlook-settings-team-admin.png")

	// 2. Sign in as Org Owner, open /app/runs, click "✦ LastLook" on r1, verify immediate "Ready soon" message AND live widget + button transition to "✦ LastLook Brief →"!
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/runs"})
	time.Sleep(1100 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.querySelector('[data-lastlook-box="sess_ondemand_runs"] .js-lastlook-request-form button')`)
	evalJS(t, ws, `window.__agentDock && window.__agentDock.expand()`)
	evalJS(t, ws, `document.querySelector('[data-dock-tab="plugins"]').click()`)
	evalJS(t, ws, `document.querySelector('[data-lastlook-box="sess_ondemand_runs"] .js-lastlook-request-form button').click()`)

	// Immediately after click, button shows "⟳ Ready soon…" and inline note mentions "ready soon".
	waitJS(t, ws, `(function(){
		var box = document.querySelector('[data-lastlook-box="sess_ondemand_runs"]');
		if (!box) return false;
		var txt = box.textContent.toLowerCase();
		return txt.indexOf("ready soon") >= 0;
	})()`)

	// Wait for async synthesis + live snapshot poll to update BOTH the Live Agent Dock Plugins tab AND the in-page button to Ready!
	waitJS(t, ws, `(function(){
		var link = document.querySelector('[data-lastlook-box="sess_ondemand_runs"] [data-lastlook-link]');
		var dockPill = document.querySelector('[data-dock-plugin="lastlook:sess_ondemand_runs"][data-plugin-status="ready"]');
		return !!link && !!dockPill && window.__agentDock.getTab() === "plugins";
	})()`)
	time.Sleep(1000 * time.Millisecond)
	saveShot(t, ws, "lastlook-ondemand-runs-live-dock.png")

	// 3. Open the standalone run replay viewer /s/{share_id} for r2 (via /app/runs/{id}) and trigger on-demand LastLook right from the dedicated plugin selector bar!
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/runs/" + r2.RunID})
	time.Sleep(1100 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!document.getElementById('step-plugin-bar').hidden && !!document.getElementById('step-plugins-btn')`)
	evalJS(t, ws, `document.getElementById('step-plugins-btn').click()`)
	waitJS(t, ws, `!document.getElementById('step-plugins-pop').hidden && !!document.querySelector('[data-run-plugin="lastlook"]')`)
	evalJS(t, ws, `document.querySelector('[data-run-plugin="lastlook"]').click()`)
	waitJS(t, ws, `!document.getElementById('step-plugin-status-note').hidden && document.getElementById('step-plugin-status-note').textContent.toLowerCase().indexOf('ready soon') >= 0`)
	waitJS(t, ws, `!!document.querySelector('[data-step-plugin-pill="lastlook"][data-plugin-status="ready"]')`)
	time.Sleep(1000 * time.Millisecond)
	saveShot(t, ws, "lastlook-ondemand-step-viewer.png")
}

func TestLastLookSharingLevelsAndDiscoverabilityBrowserE2E(t *testing.T) {
	t.Parallel()
	requireChrome(t)
	srv, err := New(Config{
		Token:                testToken,
		MediaKey:             testMediaKey,
		Storage:              "local",
		LocalDir:             t.TempDir(),
		OwnerEmail:           testOwner,
		Team:                 testMember,
		GoogleClient:         "test-client.apps.googleusercontent.com",
		SessionCompleteQuiet: 10 * time.Minute,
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
	if err := srv.accounts.SetPlan(ctx, pOwner.OrgID, "team", "active", "", ""); err != nil {
		t.Fatal(err)
	}

	squadmateEmail := "squadmate@example.com"
	teammateEmail := "teammate@example.com"
	orgmateEmail := "orgmate@example.com"
	if _, err := srv.accounts.AddOrgMembers(ctx, pOwner, squadmateEmail+","+teammateEmail+","+orgmateEmail, true); err != nil {
		t.Fatal(err)
	}
	teamAlpha, err := srv.accounts.CreateTeam(ctx, pOwner, "Alpha Team")
	if err != nil {
		t.Fatal(err)
	}
	teamBeta, err := srv.accounts.CreateTeam(ctx, pOwner, "Beta Team")
	if err != nil {
		t.Fatal(err)
	}
	_ = srv.accounts.AddTeamMember(ctx, pOwner, teamAlpha.ID, testOwner)
	_ = srv.accounts.AddTeamMember(ctx, pOwner, teamAlpha.ID, squadmateEmail)
	_ = srv.accounts.AddTeamMember(ctx, pOwner, teamAlpha.ID, teammateEmail)
	_ = srv.accounts.AddTeamMember(ctx, pOwner, teamBeta.ID, orgmateEmail)

	squadAlpha, err := srv.accounts.CreateSquad(ctx, pOwner, teamAlpha.ID, "Alpha Squad")
	if err != nil {
		t.Fatal(err)
	}
	_ = srv.accounts.AddSquadMember(ctx, pOwner, squadAlpha.ID, testOwner)
	_ = srv.accounts.AddSquadMember(ctx, pOwner, squadAlpha.ID, squadmateEmail)

	callJSON := func(email, method, path, payload string) (int, map[string]any) {
		t.Helper()
		req, nerr := http.NewRequest(method, ts.URL+path, strings.NewReader(payload))
		if nerr != nil {
			t.Fatal(nerr)
		}
		if email != "" {
			req.AddCookie(stepCookie(email))
			req.Header.Set("Origin", ts.URL)
		}
		req.Header.Set("Accept", "application/json")
		if payload != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		res, derr := http.DefaultClient.Do(req)
		if derr != nil {
			t.Fatal(derr)
		}
		defer res.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(res.Body).Decode(&out)
		return res.StatusCode, out
	}

	if code, _ := callJSON(testOwner, http.MethodPost, "/app/marketplace/plugins/lastlook/subscribe", ""); code != http.StatusOK {
		t.Fatalf("subscribe status = %d", code)
	}

	// Create a private session with a visual frame + code edit, then generate its LastLook brief.
	cRes := mpBearerReq(t, http.MethodPost, ts.URL+"/runs",
		`{"run_name":"Add LastLook sharing matrix","session_id":"sess_lastlook_share","prompt":"Implement org/team/squad/public sharing for LastLook","git_repo":"23Step.com","git_branch":"feat/lastlook-share","screen_w":1280,"screen_h":800,"scale":1}`)
	var created contract.CreateRunResponse
	_ = json.NewDecoder(cRes.Body).Decode(&created)
	cRes.Body.Close()

	img := image.NewNRGBA(image.Rect(0, 0, 320, 180))
	for y := 0; y < 180; y++ {
		for x := 0; x < 320; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: 20, G: 120, B: 90, A: 255})
		}
	}
	var pngBuf bytes.Buffer
	_ = png.Encode(&pngBuf, img)
	fRes := mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/frames",
		`{"frames":[{"seq":1,"trigger":"click","ts":"2026-11-24T23:00:00Z","x":40,"y":40,"window_title":"LastLook Share UI","app":"Chrome","url":"http://127.0.0.1:8080/app/marketplace/lastlook","description":"LastLook visibility controls"}]}`)
	var fOut contract.BatchFrameResponse
	_ = json.NewDecoder(fRes.Body).Decode(&fOut)
	fRes.Body.Close()
	if len(fOut.Frames) == 1 {
		putReq, _ := http.NewRequest(http.MethodPut, fOut.Frames[0].UploadURL, bytes.NewReader(pngBuf.Bytes()))
		putReq.Header.Set("Content-Type", "image/png")
		putReq.Header.Set(contract.GenerationMatchHeader, contract.GenerationMatchValue)
		if putRes, perr := http.DefaultClient.Do(putReq); perr == nil {
			putRes.Body.Close()
		}
	}
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/commands",
		`{"seq":1,"command":"go test ./internal/api -run TestLastLookSharing","exit_code":0,"started_at":"2026-11-24T23:01:00Z","duration_ms":300}`).Body.Close()
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	if code, _ := callJSON(testOwner, http.MethodPost, "/app/marketplace/lastlook/sess_lastlook_share/generate", ""); code != http.StatusAccepted {
		t.Fatalf("generate status = %d", code)
	}

	// 1. Default private + hidden: blocked for squadmate, teammate, orgmate, and unauthenticated callers; non-owner cannot PATCH.
	for _, viewer := range []string{squadmateEmail, teammateEmail, orgmateEmail} {
		if code, _ := callJSON(viewer, http.MethodGet, "/app/marketplace/lastlook/sess_lastlook_share", ""); code != http.StatusForbidden {
			t.Fatalf("expected 403 for %s on private LastLook brief, got %d", viewer, code)
		}
	}
	if code, _ := callJSON("", http.MethodGet, "/app/marketplace/lastlook/sess_lastlook_share", ""); code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated caller on private LastLook brief, got %d", code)
	}
	if code, _ := callJSON(squadmateEmail, http.MethodPatch, "/app/marketplace/lastlook/sess_lastlook_share", `{"visibility":"org"}`); code != http.StatusForbidden {
		t.Fatalf("expected 403 when non-owner patches LastLook access, got %d", code)
	}
	if code, _ := callJSON(testOwner, http.MethodPatch, "/app/marketplace/lastlook/sess_lastlook_share", `{"discoverability":"squad"}`); code != http.StatusBadRequest {
		t.Fatalf("expected 400 when discoverability > private visibility, got %d", code)
	}

	// 2. Squad visibility: hidden (unlisted direct link) vs squad discoverability (listed in ?view=squad).
	code, patchResp := callJSON(testOwner, http.MethodPatch, "/app/marketplace/lastlook/sess_lastlook_share", `{"visibility":"squad","discoverability":"hidden"}`)
	if code != http.StatusOK || patchResp["visibility"] != "squad" || patchResp["discoverability"] != "hidden" {
		t.Fatalf("patch squad/hidden failed: %d %+v", code, patchResp)
	}
	shareID, _ := patchResp["share_id"].(string)
	if shareID == "" {
		t.Fatalf("expected non-empty share_id on LastLook brief: %+v", patchResp)
	}
	if code, _ := callJSON(squadmateEmail, http.MethodGet, "/app/marketplace/lastlook/sess_lastlook_share", ""); code != http.StatusOK {
		t.Fatalf("squadmate should read squad-visible LastLook brief, got %d", code)
	}
	if code, _ := callJSON(teammateEmail, http.MethodGet, "/app/marketplace/lastlook/sess_lastlook_share", ""); code != http.StatusForbidden {
		t.Fatalf("non-squad teammate must get 403 on squad-only LastLook brief, got %d", code)
	}
	// Unlisted (hidden) must not appear in squad feed yet.
	if _, feed := callJSON(squadmateEmail, http.MethodGet, "/app/marketplace/lastlook?view=squad", ""); len(feedSlice(feed["documents"])) != 0 {
		t.Fatalf("expected 0 listed docs when discoverability=hidden, got %+v", feed["documents"])
	}
	// Enable squad discoverability -> appears in squadmate's ?view=squad feed, while raw run remains private!
	if code, _ := callJSON(testOwner, http.MethodPatch, "/app/marketplace/lastlook/sess_lastlook_share", `{"discoverability":"squad"}`); code != http.StatusOK {
		t.Fatalf("patch discoverability=squad failed: %d", code)
	}
	if _, feed := callJSON(squadmateEmail, http.MethodGet, "/app/marketplace/lastlook?view=squad", ""); len(feedSlice(feed["documents"])) != 1 {
		t.Fatalf("expected 1 doc in squad feed for squadmate, got %+v", feed["documents"])
	}
	// Squadmate can load curated Visual Proof thumbnail via LastLook media route even though underlying run is still private!
	sqThumbReq, _ := http.NewRequest(http.MethodGet, fmt.Sprintf("%s/c/%s/thumb/%s/1", ts.URL, shareID, created.RunID), nil)
	sqThumbReq.AddCookie(stepCookie(squadmateEmail))
	sqThumbRes, err := http.DefaultClient.Do(sqThumbReq)
	if err != nil {
		t.Fatal(err)
	}
	sqThumbRes.Body.Close()
	if sqThumbRes.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for curated Visual Proof thumb to squadmate, got %d", sqThumbRes.StatusCode)
	}

	// 3. Team visibility + team discoverability, plus clamping when lowered back to squad.
	if code, _ := callJSON(testOwner, http.MethodPatch, "/app/marketplace/lastlook/sess_lastlook_share", `{"visibility":"team","discoverability":"team"}`); code != http.StatusOK {
		t.Fatalf("patch team/team failed: %d", code)
	}
	if code, _ := callJSON(teammateEmail, http.MethodGet, "/app/marketplace/lastlook/sess_lastlook_share", ""); code != http.StatusOK {
		t.Fatalf("teammate should read team-visible LastLook brief, got %d", code)
	}
	if _, feed := callJSON(teammateEmail, http.MethodGet, "/app/marketplace/lastlook?view=team", ""); len(feedSlice(feed["documents"])) != 1 {
		t.Fatalf("expected 1 doc in team feed for teammate, got %+v", feed["documents"])
	}
	if code, _ := callJSON(orgmateEmail, http.MethodGet, "/app/marketplace/lastlook/sess_lastlook_share", ""); code != http.StatusForbidden {
		t.Fatalf("other-team orgmate must get 403 on team-only LastLook brief, got %d", code)
	}
	// Lowering visibility from team -> squad automatically clamps discoverability from team -> squad.
	if code, clamped := callJSON(testOwner, http.MethodPatch, "/app/marketplace/lastlook/sess_lastlook_share", `{"visibility":"squad"}`); code != http.StatusOK || clamped["discoverability"] != "squad" {
		t.Fatalf("expected clamping to squad, got %d %+v", code, clamped)
	}

	// 4. Org visibility + org discoverability.
	if code, _ := callJSON(testOwner, http.MethodPatch, "/app/marketplace/lastlook/sess_lastlook_share", `{"visibility":"org","discoverability":"org"}`); code != http.StatusOK {
		t.Fatalf("patch org/org failed: %d", code)
	}
	if code, _ := callJSON(orgmateEmail, http.MethodGet, "/app/marketplace/lastlook/sess_lastlook_share", ""); code != http.StatusOK {
		t.Fatalf("orgmate should read org-visible LastLook brief, got %d", code)
	}
	if _, feed := callJSON(orgmateEmail, http.MethodGet, "/app/marketplace/lastlook?view=org", ""); len(feedSlice(feed["documents"])) != 1 {
		t.Fatalf("expected 1 doc in org feed for orgmate, got %+v", feed["documents"])
	}
	if code, _ := callJSON("", http.MethodGet, "/c/"+shareID, ""); code != http.StatusUnauthorized {
		t.Fatalf("org-only LastLook brief must still reject unauthenticated /c/ access with 401, got %d", code)
	}

	// 5. Browser E2E: Owner switches LastLook to Public via #lastlook-visibility in Chrome, regenerates (verifying sharing persists),
	//    and an unauthenticated visitor opens /c/{share_id} and loads the LastLook brief + Visual Proof image!
	port, _, logBuf := launchChrome(t)
	ws := waitPage(t, port, logBuf)
	setChromeWindow(t, port, ws, 1380, 920)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/marketplace/lastlook/sess_lastlook_share"})
	time.Sleep(1100 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.getElementById('lastlook-visibility') && !!document.getElementById('lastlook-discoverability')`)

	evalJS(t, ws, `(function(){
		var v = document.getElementById('lastlook-visibility');
		v.value = 'public';
		v.dispatchEvent(new Event('change', {bubbles: true}));
	})()`)
	waitJS(t, ws, `document.querySelector('[data-lastlook-vis-chip]').textContent.trim() === 'public'`)

	// Regenerating must preserve explicit LastLook public/org sharing (access_set = 1).
	if code, _ := callJSON(testOwner, http.MethodPost, "/app/marketplace/lastlook/sess_lastlook_share/generate", ""); code != http.StatusAccepted {
		t.Fatalf("regenerate status = %d", code)
	}
	// Markdown export works unauthenticated when public.
	mdRes, err := http.Get(ts.URL + "/c/" + shareID + ".md")
	if err != nil {
		t.Fatal(err)
	}
	mdBody := readBody(t, mdRes)
	if mdRes.StatusCode != http.StatusOK || !strings.Contains(mdBody, "## 2. What LastLook Flagged") {
		t.Fatalf("expected public .md export with What LastLook Flagged, got %d: %s", mdRes.StatusCode, mdBody)
	}

	// Clear cookies and open /c/{share_id} as an anonymous public visitor in Chrome!
	cdpCall(t, ws, "Network.clearBrowserCookies", map[string]any{})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/c/" + shareID})
	time.Sleep(1100 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.body.textContent.indexOf("2. What LastLook Flagged") >= 0 && !document.getElementById('lastlook-visibility')`)
	waitJS(t, ws, `(function(){
		var img = document.querySelector('#sec-visual img');
		return !!img && img.complete && img.naturalWidth > 0;
	})()`)
	time.Sleep(1000 * time.Millisecond)
	saveShot(t, ws, "lastlook-public-share-reader.png")
}

func feedSlice(v any) []any {
	if s, ok := v.([]any); ok {
		return s
	}
	return nil
}

func TestConsolidatedMarketplaceFreeAllowanceTiersHardCapAndBundle(t *testing.T) {
	var meterCalls int
	var updatedPrices []string
	stripeMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/v1/billing/meter_events":
			meterCalls++
			w.WriteHeader(http.StatusBadRequest)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/subscriptions/"):
			_, _ = w.Write([]byte(`{"id":"sub_lastlook_tiered","status":"active","items":{"data":[{"id":"si_lastlook_1"}]}}`))
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1/subscriptions/"):
			updatedPrices = append(updatedPrices, r.Form.Get("items[0][price]")+"|"+r.Form.Get("proration_behavior"))
			_, _ = w.Write([]byte(`{"id":"sub_lastlook_tiered","status":"active","cancel_at_period_end":false,"current_period_end":1893456000}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer stripeMock.Close()

	srv, err := New(Config{
		Token:                testToken,
		MediaKey:             testMediaKey,
		Storage:              "local",
		LocalDir:             t.TempDir(),
		OwnerEmail:           testOwner,
		Team:                 testMember,
		StripeSecret:         "sk_test_tiers",
		StripeAPI:            stripeMock.URL,
		SessionCompleteQuiet: 10 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.stripeClient = stripeMock.Client()
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(func() {
		time.Sleep(250 * time.Millisecond)
		_ = srv.Close()
	})
	t.Cleanup(ts.Close)

	ctx := context.Background()
	pOwner, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}

	callJSON := func(method, path, payload string) (int, map[string]any) {
		t.Helper()
		req, nerr := http.NewRequest(method, ts.URL+path, strings.NewReader(payload))
		if nerr != nil {
			t.Fatal(nerr)
		}
		req.AddCookie(stepCookie(testOwner))
		req.Header.Set("Origin", ts.URL)
		req.Header.Set("Accept", "application/json")
		if payload != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		res, derr := http.DefaultClient.Do(req)
		if derr != nil {
			t.Fatal(derr)
		}
		defer res.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(res.Body).Decode(&out)
		return res.StatusCode, out
	}

	// 1. Org on Free base plan sees unified 20 AI credits & How AI credits work; legacy /free-tier endpoint is removed.
	freeCatRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/catalog", "", testOwner)
	freeCatHTML := readBody(t, freeCatRes)
	if !strings.Contains(freeCatHTML, "0 / 20 AI credits") || !strings.Contains(freeCatHTML, "How AI credits work") {
		t.Fatalf("Free base plan must render unified 20 AI credits and How AI credits work guide")
	}
	if code, _ := callJSON(http.MethodPost, "/app/marketplace/plugins/lastlook/free-tier", ""); code != http.StatusNotFound && code != http.StatusMethodNotAllowed {
		t.Fatalf("expected legacy /free-tier route to be removed (404/405), got %d", code)
	}

	// 2. Enable LastLook in 1 click on Free plan (shared 20 monthly AI credits).
	if code, out := callJSON(http.MethodPost, "/app/marketplace/plugins/lastlook/subscribe", ""); code != http.StatusOK || out["mode"] != "included" {
		t.Fatalf("expected 200 enabling LastLook on Free plan, got %d %+v", code, out)
	}

	// 3. Pre-fill 18 of 20 Free AI credits; seed 3 sessions:
	//    - first 2 succeed (19/20, 20/20) with zero meter calls,
	//    - 3rd hits hard shared AI credit cap (402) on both /generate and lazy-queue /c/<shareID>,
	//      never leaving a stuck "queued" row, while nonexistent sessions still 404 and existing docs stay readable!
	if _, _, _, err := srv.accounts.RecordOrgAICreditUsage(ctx, pOwner.OrgID, 18, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 3; i++ {
		sid := fmt.Sprintf("sess_credit_cap_%d", i)
		cr := mpBearerReq(t, http.MethodPost, ts.URL+"/runs",
			fmt.Sprintf(`{"run_name":"Session %d","session_id":%q,"prompt":"Update handler %d","git_repo":"23Step.com","git_branch":"main","screen_w":1280,"screen_h":800,"scale":1}`, i, sid, i))
		var created contract.CreateRunResponse
		_ = json.NewDecoder(cr.Body).Decode(&created)
		cr.Body.Close()
		mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/commands",
			`{"seq":1,"command":"go test ./internal/api","exit_code":0,"started_at":"2026-11-25T12:00:00Z","duration_ms":200}`).Body.Close()
		mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

		if i <= 2 {
			code, out := callJSON(http.MethodPost, "/app/marketplace/lastlook/"+sid+"/generate", "")
			if code != http.StatusAccepted {
				t.Fatalf("credit analysis %d/2 expected 202, got %d (%+v)", i, code, out)
			}
			// Wait for async synthesis to record credit usage before the next check.
			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) {
				if d, gerr := srv.accounts.GetLastLookDocument(ctx, pOwner, sid); gerr == nil && d.Status == tenant.LastLookStatusReady {
					break
				}
				time.Sleep(25 * time.Millisecond)
			}
			continue
		}

		// 3rd session at 20/20 shared AI credits:
		// (a) Lazy-queue via deterministic /c/<shareID> link must return 402 and NOT insert a stuck queued doc!
		lazyShareID, lerr := srv.accounts.EnsureLastLookLink(ctx, pOwner.OrgID, sid)
		if lerr != nil || lazyShareID == "" {
			t.Fatalf("EnsureLastLookLink(%s): %v", sid, lerr)
		}
		if code, out := callJSON(http.MethodGet, "/c/"+lazyShareID, ""); code != http.StatusPaymentRequired {
			t.Fatalf("lazy-queue /c/<shareID> at AI credit cap must return 402, got %d (%+v)", code, out)
		}
		if _, gerr := srv.accounts.GetLastLookDocument(ctx, pOwner, sid); gerr == nil {
			t.Fatalf("lazy-queue at AI credit cap must NOT leave a queued LastLook doc row for %s", sid)
		}
		// (b) Explicit POST /generate must also return 402 without queuing.
		if code, out := callJSON(http.MethodPost, "/app/marketplace/lastlook/"+sid+"/generate", ""); code != http.StatusPaymentRequired {
			t.Fatalf("3rd analysis must hard-stop with 402 at 20/20 AI credit cap, got %d (%+v)", code, out)
		}
		if _, gerr := srv.accounts.GetLastLookDocument(ctx, pOwner, sid); gerr == nil {
			t.Fatalf("/generate at AI credit cap must NOT leave a queued LastLook doc row for %s", sid)
		}
	}
	if meterCalls != 0 {
		t.Fatalf("expected 0 metered Stripe calls under shared AI credit pool, got %d", meterCalls)
	}
	if code, _ := callJSON(http.MethodGet, "/app/marketplace/lastlook/sess_credit_cap_1", ""); code != http.StatusOK {
		t.Fatalf("existing generated report must remain readable at cap, got %d", code)
	}
	if code, _ := callJSON(http.MethodGet, "/app/marketplace/lastlook/sess_does_not_exist_404", ""); code != http.StatusNotFound {
		t.Fatalf("nonexistent session must still return 404 even when AI credits are exhausted, got %d", code)
	}

	// 4. Upgrade org to Pro (150 AI credits) and verify a legacy free_tier subscription row with
	//    exhausted legacy per-plugin counters (5/5) STILL works seamlessly under shared AI credits!
	if err := srv.accounts.SetPlan(ctx, pOwner.OrgID, "pro", "active", "cus_pro_org", "sub_base_pro"); err != nil {
		t.Fatal(err)
	}
	paidCatRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/catalog", "", testOwner)
	paidCatHTML := readBody(t, paidCatRes)
	if !strings.Contains(paidCatHTML, "20 / 150 AI credits") || !strings.Contains(paidCatHTML, "How AI credits work") {
		t.Fatalf("Pro base plan must render 20 / 150 AI credits and How AI credits work guide")
	}
	if _, err := srv.accounts.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
		OrgID:               pOwner.OrgID,
		PluginID:            tenant.PluginLastLook,
		Status:              tenant.PluginStatusFreeTier,
		TriggerMode:         tenant.TriggerModeSmartAuto,
		IncludedMonthlyDocs: 5,
		UsedDocsMonth:       time.Now().UTC().Format("2006-01"),
		UsedDocsCount:       5,
	}); err != nil {
		t.Fatal(err)
	}
	if code, out := callJSON(http.MethodPost, "/app/marketplace/lastlook/sess_credit_cap_3/generate", ""); code != http.StatusAccepted {
		t.Fatalf("legacy free_tier row with full legacy counter must succeed under Pro shared AI credits, got %d (%+v)", code, out)
	}
	if err := srv.accounts.SetPlan(ctx, pOwner.OrgID, "team", "active", "cus_pro_org", "sub_base_team"); err != nil {
		t.Fatal(err)
	}

	// 5. Upgrade a 3rd-party paid plugin from Starter (150) -> Growth (500) -> Scale (1500) with Stripe proration.
	srv.plugins.Plugins["acme_tiered"] = billing.PluginSpec{
		ID:                  "acme_tiered",
		Name:                "Acme Tiered",
		Available:           true,
		MonthlyUSD:          29,
		IncludedMonthlyDocs: billing.StarterMonthlyDocs,
		UnitLabel:           "report",
		StripePriceID:       "price_acme_starter",
		Tiers: []billing.PluginTier{
			{ID: billing.PluginTierStarter, Name: "Starter", MonthlyUSD: 29, IncludedMonthlyDocs: billing.StarterMonthlyDocs, StripePriceID: "price_acme_starter"},
			{ID: billing.PluginTierGrowth, Name: "Growth", MonthlyUSD: 79, IncludedMonthlyDocs: billing.GrowthMonthlyDocs, StripePriceID: "price_acme_growth"},
			{ID: billing.PluginTierScale, Name: "Scale", MonthlyUSD: 199, IncludedMonthlyDocs: billing.ScaleMonthlyDocs, StripePriceID: "price_acme_scale"},
		},
	}
	if _, err := srv.accounts.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
		OrgID:               pOwner.OrgID,
		PluginID:            "acme_tiered",
		Status:              "active",
		CurrentPeriodEnd:    "2030-01-01T00:00:00Z",
		TriggerMode:         tenant.TriggerModeSmartAuto,
		IncludedMonthlyDocs: 150,
		StripeCustomer:      "cus_pro_org",
		StripeSub:           "sub_lastlook_tiered",
		SubscribedByEmail:   testOwner,
	}); err != nil {
		t.Fatal(err)
	}
	if code, out := callJSON(http.MethodPost, "/app/marketplace/plugins/acme_tiered/subscribe", `{"tier":"growth"}`); code != http.StatusOK || out["tier"] != "growth" {
		t.Fatalf("upgrade to growth failed: %d %+v", code, out)
	}
	subGrowth, _ := srv.accounts.GetPluginSubscription(ctx, pOwner.OrgID, "acme_tiered")
	if subGrowth.IncludedMonthlyDocs != 500 {
		t.Fatalf("expected 500/mo on Growth tier, got %d", subGrowth.IncludedMonthlyDocs)
	}
	if code, out := callJSON(http.MethodPost, "/app/marketplace/plugins/acme_tiered/subscribe", `{"tier":"scale"}`); code != http.StatusOK || out["tier"] != "scale" {
		t.Fatalf("upgrade to scale failed: %d %+v", code, out)
	}
	subScale, _ := srv.accounts.GetPluginSubscription(ctx, pOwner.OrgID, "acme_tiered")
	if subScale.IncludedMonthlyDocs != 1500 || len(updatedPrices) != 2 || updatedPrices[0] != "price_acme_growth|create_prorations" || updatedPrices[1] != "price_acme_scale|create_prorations" {
		t.Fatalf("unexpected Scale state (%d) or Stripe proration calls (%v)", subScale.IncludedMonthlyDocs, updatedPrices)
	}

	// 6. Enabling All-Access Suite Bundle in 1 click on Team org fans out to all 11 live self-serve AI plugins
	//    (holding Enterprise-only Attest back until Enterprise Governance), and GET /app/marketplace redirects
	//    cleanly to an active suite workspace (never /app/marketplace/bundle).
	srv.stripeSecret = ""
	if code, out := callJSON(http.MethodPost, "/app/marketplace/plugins/bundle/subscribe", ""); code != http.StatusOK || out["mode"] != "included" {
		t.Fatalf("bundle 1-click enable failed: %d %+v", code, out)
	}
	selfServe12 := []string{
		tenant.PluginLastLook, tenant.PluginDebtRadar, tenant.PluginSchemaWatch, tenant.PluginStride, tenant.PluginTestForge,
		tenant.PluginAegis, tenant.PluginPolygraph,
		tenant.PluginShipLog, tenant.PluginGuideCraft, tenant.PluginLore, tenant.PluginTechRadar, tenant.PluginSkilled,
	}
	for _, pid := range selfServe12 {
		childSub, gerr := srv.accounts.GetPluginSubscription(ctx, pOwner.OrgID, pid)
		if gerr != nil || !childSub.Active(time.Now().UTC()) || childSub.IncludedMonthlyDocs != 600 {
			t.Fatalf("expected bundle to activate %s with 600 Team AI credits, got %+v err=%v", pid, childSub, gerr)
		}
		if (pid == tenant.PluginSkilled || pid == tenant.PluginLore) && childSub.TriggerMode != tenant.TriggerModeOnDemand {
			t.Fatalf("expected on-demand plugin %s to stay on_demand when enabled via bundle, got %q", pid, childSub.TriggerMode)
		}
	}
	if attestSub, gerr := srv.accounts.GetPluginSubscription(ctx, pOwner.OrgID, tenant.PluginAttest); gerr == nil && attestSub.Active(time.Now().UTC()) {
		t.Fatalf("expected Enterprise-only Attest NOT unlocked on Team plan, got %+v", attestSub)
	}
	// Verify all 12 self-serve AI plugins render in the catalog directory and Attest stays hidden on Team.
	bundleCatRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/catalog", "", testOwner)
	bundleCatHTML := readBody(t, bundleCatRes)
	for _, pid := range selfServe12 {
		slug := billing.PluginSlug(pid)
		if !strings.Contains(bundleCatHTML, `data-plugin-tile="`+slug+`"`) {
			t.Fatalf("catalog directory missing plugin tile %q (plugin %q)", slug, pid)
		}
	}
	if strings.Contains(bundleCatHTML, `data-plugin-tile="attest"`) {
		t.Fatalf("Team catalog must hide Enterprise Governance plugin Attest")
	}
	if strings.Contains(bundleCatHTML, `data-plugin-tile="robocop"`) || strings.Contains(bundleCatHTML, "RoboCop") {
		t.Fatalf("catalog must never expose removed plugin RoboCop")
	}
	codePlugins, pluginsOut := callJSON(http.MethodGet, "/app/plugins", "")
	if codePlugins != http.StatusOK || pluginsOut["redirect"] == "/app/marketplace/bundle" || pluginsOut["redirect"] == "" {
		t.Fatalf("expected /app/plugins redirect to an active plugin workspace, got %d %+v", codePlugins, pluginsOut)
	}
	codeMarket, marketOut := callJSON(http.MethodGet, "/app/marketplace", "")
	if codeMarket != http.StatusOK || marketOut["ai_credits_limit"] != float64(600) {
		t.Fatalf("expected /app/marketplace JSON catalog with 600 Team credits, got %d %+v", codeMarket, marketOut)
	}
}

func TestMarketplaceCatalogVisualAuditAndAll11PluginsBrowserE2E(t *testing.T) {
	t.Parallel()
	requireChrome(t)
	srv, err := New(Config{
		Token:                testToken,
		MediaKey:             testMediaKey,
		Storage:              "local",
		LocalDir:             t.TempDir(),
		OwnerEmail:           testOwner,
		Team:                 testMember,
		GoogleClient:         "test-client.apps.googleusercontent.com",
		SessionCompleteQuiet: 10 * time.Minute,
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
	if err := srv.accounts.SetPlan(ctx, pOwner.OrgID, "team", "active", "cus_vis_1", "sub_vis_team"); err != nil {
		t.Fatal(err)
	}

	port, _, logBuf := launchChrome(t)
	ws := waitPage(t, port, logBuf)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	setChromeWindow(t, port, ws, 1440, 960)
	cdpCall(t, ws, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 1440, "height": 960, "deviceScaleFactor": 1, "mobile": false,
	})

	dumpShot := func(name string) {
		dir := strings.TrimSpace(os.Getenv("STEP23_VISUAL_SHOT_DIR"))
		if dir == "" {
			return
		}
		raw := cdpResult(t, ws, "Page.captureScreenshot", map[string]any{"format": "png", "captureBeyondViewport": true})
		var res struct {
			Data string `json:"data"`
		}
		if json.Unmarshal(raw, &res) == nil && res.Data != "" {
			if b, derr := base64.StdEncoding.DecodeString(res.Data); derr == nil {
				_ = os.MkdirAll(dir, 0o755)
				_ = os.WriteFile(filepath.Join(dir, name), b, 0o644)
			}
		}
	}

	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/marketplace"})
	time.Sleep(1100 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.querySelectorAll('[data-plugin-tile]').length === 13 && !!document.getElementById('how-credits-work') && !document.querySelector('.mp-subbar')`)

	// Check zero horizontal overflow AND mathematical pixel alignment at 1440px:
	// - How AI credits work 3 steps align horizontally on the same top edge
	// - Filter bar and search input have the exact same 36px height
	// - Every tile in the unified All Plugins catalog has the exact same pixel height
	if ov := evalJS(t, ws, `String(document.documentElement.scrollWidth <= window.innerWidth)`); ov != "true" {
		t.Fatalf("unexpected horizontal overflow on desktop catalog: scrollWidth > innerWidth")
	}
	pixelAudit := evalJS(t, ws, `(function() {
		var steps = document.querySelectorAll('.mp-credits-step');
		if (steps.length !== 3) return "missing_credit_steps:" + steps.length;
		var s0 = steps[0].getBoundingClientRect();
		var s1 = steps[1].getBoundingClientRect();
		var s2 = steps[2].getBoundingClientRect();
		if (Math.abs(s0.top - s1.top) > 1 || Math.abs(s1.top - s2.top) > 1) {
			return "credit_steps_misaligned:" + [s0.top, s1.top, s2.top].join(",");
		}
		var fb = document.querySelector('.mp-dir-filters').getBoundingClientRect();
		var sb = document.querySelector('.mp-dir-search-box input').getBoundingClientRect();
		if (Math.abs(fb.height - sb.height) > 1 || Math.abs(fb.top - sb.top) > 1) {
			return "dir_toolbar_mismatch:" + fb.height + " vs " + sb.height;
		}
		var tiles = document.querySelectorAll('[data-plugin-tile]');
		var r0 = tiles[0].getBoundingClientRect();
		var r1 = tiles[1].getBoundingClientRect();
		var r2 = tiles[2].getBoundingClientRect();
		if (Math.abs(r0.top - r1.top) > 1 || Math.abs(r1.top - r2.top) > 1) {
			return "tile_row0_top_mismatch:" + [r0.top, r1.top, r2.top].join(",");
		}
		for (var i = 1; i < tiles.length; i++) {
			var hi = tiles[i].getBoundingClientRect().height;
			if (Math.abs(hi - r0.height) > 1.5) return "tile_height_mismatch:" + i + ":" + hi + " vs " + r0.height;
		}
		return "ok";
	})()`)
	if pixelAudit != "ok" {
		t.Fatalf("pixel alignment audit failed: %s", pixelAudit)
	}
	dumpShot("catalog-desktop-team-starter.png")

	// Visit /app/plugins when 0 plugins enabled -> clean Plugins empty state with Plugins highlighted and 4 starters in 1 row (PR Sync first on the left)!
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/plugins"})
	time.Sleep(900 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.querySelector('.site-nav a[aria-current="page"]').textContent === 'Plugins' && document.body.textContent.indexOf('No plugins enabled yet') >= 0`)
	if starterRow := evalJS(t, ws, `(function(){
		var s = document.querySelectorAll('.mp-starters-grid > article');
		if (s.length !== 4) return "len:" + s.length;
		var firstTitle = (s[0].querySelector('h3') || {}).textContent || "";
		if (firstTitle.trim() !== "CodeStamp") return "first_starter:" + firstTitle;
		var top0 = s[0].getBoundingClientRect().top;
		var left0 = s[0].getBoundingClientRect().left;
		for (var i = 1; i < 4; i++) {
			var ri = s[i].getBoundingClientRect();
			if (Math.abs(ri.top - top0) > 1.5) return "wrapped:" + i;
			if (ri.left <= left0) return "not_leftmost:" + i;
		}
		return "ok";
	})()`); starterRow != "ok" {
		t.Fatalf("expected 4 starter plugin cards in one aligned row with PR Sync first on the left on /app/plugins, got %s", starterRow)
	}
	dumpShot("plugins-empty-desktop.png")

	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/marketplace"})
	time.Sleep(900 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.querySelectorAll('[data-plugin-tile]').length === 13`)

	// Click TechRadar in the All Plugins catalog -> centered detail modal opens showing Included (shared AI credits)!
	evalJS(t, ws, `document.querySelector('[data-plugin-tile="techradar"] [data-open-plugin-detail="techradar"]').click()`)
	waitJS(t, ws, `document.getElementById('plugin-techradar').classList.contains('is-open') && document.querySelector('#plugin-techradar [data-modal-aside-price]').textContent.indexOf('Included') >= 0`)
	time.Sleep(400 * time.Millisecond)
	// Capture viewport screenshot for centered modal.
	if dir := strings.TrimSpace(os.Getenv("STEP23_VISUAL_SHOT_DIR")); dir != "" {
		raw := cdpResult(t, ws, "Page.captureScreenshot", map[string]any{"format": "png"})
		var res struct {
			Data string `json:"data"`
		}
		if json.Unmarshal(raw, &res) == nil && res.Data != "" {
			if b, derr := base64.StdEncoding.DecodeString(res.Data); derr == nil {
				_ = os.WriteFile(filepath.Join(dir, "catalog-modal-techradar.png"), b, 0o644)
			}
		}
	}

	// Escape closes modal cleanly.
	evalJS(t, ws, `document.dispatchEvent(new KeyboardEvent('keydown', {key: 'Escape', bubbles: true}))`)
	waitJS(t, ws, `!document.querySelector('[data-plugin-detail-backdrop]').classList.contains('is-open')`)

	// 1-click enable ShipLog individually -> toggles in place without reloading Marketplace and enables ONLY ShipLog!
	evalJS(t, ws, `window.__mpNoReload = "stay-1"; document.querySelector('[data-plugin-tile="shiplog"] form[action*="/subscribe"] button').click()`)
	waitJS(t, ws, `document.querySelectorAll('[data-plugin-tile].is-subscribed').length === 1 && !!document.querySelector('[data-plugin-tile="shiplog"].is-subscribed a[href="/app/marketplace/shiplog"]')`)
	if stayed := evalJS(t, ws, `window.__mpNoReload`); stayed != "stay-1" || evalJS(t, ws, `window.location.pathname`) != "/app/marketplace" {
		t.Fatalf("expected ShipLog enable to stay on /app/marketplace without reload, sentinel=%q path=%q", stayed, evalJS(t, ws, `window.location.pathname`))
	}
	dumpShot("catalog-desktop-subscribed.png")

	// 1-click Enable all AI plugins -> unlocks all 12 live self-serve AI plugins in place without reloading!
	evalJS(t, ws, `document.querySelector('[data-enable-all-btn]').click()`)
	waitJS(t, ws, `document.querySelectorAll('[data-plugin-tile].is-subscribed').length === 12 && !document.querySelector('[data-enable-all-btn]')`)
	if stayed := evalJS(t, ws, `window.__mpNoReload`); stayed != "stay-1" {
		t.Fatalf("expected Enable all AI plugins not to reload page, sentinel=%q", stayed)
	}
	dumpShot("catalog-desktop-bundle-all11.png")

	// Inspect LastLook & TechRadar workspaces under Plugins tab -> clean subbar without billing clutter!
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/marketplace/lastlook"})
	time.Sleep(900 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.querySelector('.site-nav a[aria-current="page"]').textContent === 'Plugins' && !!document.querySelector('.mp-subbar-controls') && !document.querySelector('[data-open-unsub-modal]') && document.documentElement.scrollWidth <= window.innerWidth`)
	dumpShot("workspace-lastlook-all11.png")

	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/marketplace/techradar"})
	time.Sleep(900 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.querySelector('.site-nav a[aria-current="page"]').textContent === 'Plugins' && !!document.querySelector('.mp-subbar-controls') && document.documentElement.scrollWidth <= window.innerWidth`)
	dumpShot("workspace-techradar-all11.png")

	// Enable CodeStamp in place (no reload), then open it and verify CodeStamp is the first (leftmost) tab in Plugins subbar.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/marketplace"})
	time.Sleep(900 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.querySelector('[data-plugin-tile="codestamp"] form[action*="/subscribe"] button')`)
	evalJS(t, ws, `window.__mpNoReload = "stay-2"; document.querySelector('[data-plugin-tile="codestamp"] form[action*="/subscribe"] button').click()`)
	waitJS(t, ws, `!!document.querySelector('[data-plugin-tile="codestamp"].is-subscribed a[href="/app/marketplace/codestamp"]')`)
	if stayed := evalJS(t, ws, `window.__mpNoReload`); stayed != "stay-2" {
		t.Fatalf("expected CodeStamp enable not to reload page, sentinel=%q", stayed)
	}
	evalJS(t, ws, `document.querySelector('[data-plugin-tile="codestamp"] a[href="/app/marketplace/codestamp"]').click()`)
	waitJS(t, ws, `window.location.pathname.indexOf('/app/marketplace/codestamp') === 0 && document.querySelector('.site-nav a[aria-current="page"]').textContent === 'Plugins'`)
	if subbarOrder := evalJS(t, ws, `(function(){
		var tabs = document.querySelectorAll('.mp-subbar-tabs > a.mp-tab');
		if (tabs.length < 2) return "len:" + tabs.length;
		if (tabs[0].getAttribute('href') !== '/app/marketplace/codestamp') return "first_href:" + tabs[0].getAttribute('href');
		if (!tabs[0].classList.contains('is-active')) return "first_not_active";
		var r0 = tabs[0].getBoundingClientRect();
		var r1 = tabs[1].getBoundingClientRect();
		if (r1.left <= r0.left) return "not_leftmost:" + r0.left + " vs " + r1.left;
		return "ok";
	})()`); subbarOrder != "ok" {
		t.Fatalf("expected CodeStamp to be first leftmost tab in Plugins subbar, got %s", subbarOrder)
	}
	dumpShot("workspace-prsync-leftmost.png")

	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/marketplace"})
	time.Sleep(900 * time.Millisecond)
	ws = waitPage(t, port, logBuf)

	// Verify true mobile viewport (390x844) with zero horizontal overflow and capture viewport screenshot.
	setChromeWindow(t, port, ws, 390, 844)
	cdpCall(t, ws, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 390, "height": 844, "deviceScaleFactor": 2, "mobile": true,
	})
	time.Sleep(400 * time.Millisecond)
	if ov := evalJS(t, ws, `String(document.documentElement.scrollWidth <= window.innerWidth)`); ov != "true" {
		t.Fatalf("unexpected horizontal overflow on mobile catalog (390px): scrollWidth=%s innerWidth=%s",
			evalJS(t, ws, `String(document.documentElement.scrollWidth)`),
			evalJS(t, ws, `String(window.innerWidth)`))
	}
	if dir := strings.TrimSpace(os.Getenv("STEP23_VISUAL_SHOT_DIR")); dir != "" {
		raw := cdpResult(t, ws, "Page.captureScreenshot", map[string]any{"format": "png"})
		var res struct {
			Data string `json:"data"`
		}
		if json.Unmarshal(raw, &res) == nil && res.Data != "" {
			if b, derr := base64.StdEncoding.DecodeString(res.Data); derr == nil {
				_ = os.WriteFile(filepath.Join(dir, "catalog-mobile-subscribed.png"), b, 0o644)
			}
		}
	}
}

func TestFirstPartyPluginsNeverShowEndsDateOrSubscriptionUI(t *testing.T) {
	srv, err := New(Config{
		Token:                testToken,
		MediaKey:             testMediaKey,
		Storage:              "local",
		LocalDir:             t.TempDir(),
		OwnerEmail:           testOwner,
		Team:                 testMember,
		SessionCompleteQuiet: 10 * time.Minute,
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
	if err := srv.accounts.SetPlan(ctx, pOwner.OrgID, "team", "active", "cus_team_1", "sub_base_team"); err != nil {
		t.Fatal(err)
	}

	// Simulate stale pre-V2 rows with cancel_at_period_end=1 and current_period_end=2026-12-25 on Aegis & Attest.
	for _, pid := range []string{tenant.PluginAegis, tenant.PluginAttest} {
		if _, err := srv.accounts.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
			OrgID:               pOwner.OrgID,
			PluginID:            pid,
			Status:              "active",
			Enabled:             true,
			EnabledSet:          true,
			CancelAtPeriodEnd:   true,
			CurrentPeriodEnd:    "2026-12-25T06:12:27Z",
			TriggerMode:         tenant.TriggerModeSmartAuto,
			IncludedMonthlyDocs: 150,
			SubscribedByEmail:   testOwner,
		}); err != nil {
			t.Fatal(err)
		}
	}

	// None of the UI pages (Aegis workspace subbar, Attest workspace subbar, Marketplace catalog/modals, or Billing)
	// may render "Ends 25 Dec 2026", "Cancels 25 Dec 2026", "Resume subscription", "$49/mo", or "Separate add-on subscription".
	for _, path := range []string{
		"/app/marketplace",
		"/app/marketplace/aegis",
		"/app/marketplace/attest",
		"/app/billing",
	} {
		res := sessionReq(t, http.MethodGet, ts.URL+path, "", testOwner)
		body := readBody(t, res)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status %d", path, res.StatusCode)
		}
		for _, forbidden := range []string{
			"Ends 25 Dec 2026",
			"Cancels 25 Dec 2026",
			"Cancels at period end",
			"Resume subscription",
			"$49/mo",
			"Separate add-on subscription",
		} {
			if strings.Contains(body, forbidden) {
				t.Fatalf("GET %s unexpectedly rendered %q for 1st-party shared-credit plugin", path, forbidden)
			}
		}
	}

	// Re-enabling Aegis clears stale cancel_at_period_end and current_period_end in DB.
	noRedir := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	reReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/marketplace/plugins/aegis/subscribe", nil)
	reReq.AddCookie(stepCookie(testOwner))
	reReq.Header.Set("Origin", ts.URL)
	reRes, err := noRedir.Do(reReq)
	if err != nil {
		t.Fatal(err)
	}
	reRes.Body.Close()
	aegisAfter, err := srv.accounts.GetPluginSubscription(ctx, pOwner.OrgID, tenant.PluginAegis)
	if err != nil || aegisAfter.CancelAtPeriodEnd || aegisAfter.CurrentPeriodEnd != "" || aegisAfter.StripeSub != "" {
		t.Fatalf("expected re-enabling 1st-party Aegis to clear stale billing fields, got %+v err=%v", aegisAfter, err)
	}

	// Turning off Attest immediately cancels it and clears stale period end.
	offReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/marketplace/plugins/attest/unsubscribe", nil)
	offReq.AddCookie(stepCookie(testOwner))
	offReq.Header.Set("Origin", ts.URL)
	offRes, err := noRedir.Do(offReq)
	if err != nil {
		t.Fatal(err)
	}
	offRes.Body.Close()
	attestAfter, err := srv.accounts.GetPluginSubscription(ctx, pOwner.OrgID, tenant.PluginAttest)
	if err != nil || attestAfter.Status != "canceled" || attestAfter.CancelAtPeriodEnd || attestAfter.CurrentPeriodEnd != "" {
		t.Fatalf("expected turning off Attest to immediately cancel & clear period end, got %+v err=%v", attestAfter, err)
	}
}

func TestPRSyncFirstOnLeftInPlugins(t *testing.T) {
	srv, err := New(Config{
		Token:                testToken,
		MediaKey:             testMediaKey,
		Storage:              "local",
		LocalDir:             t.TempDir(),
		OwnerEmail:           testOwner,
		Team:                 testMember,
		SessionCompleteQuiet: 10 * time.Minute,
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
	if err := srv.accounts.SetPlan(ctx, pOwner.OrgID, "pro", "active", "cus_prsync_left", "sub_prsync_left"); err != nil {
		t.Fatal(err)
	}

	// 1. Empty /app/plugins starter row places PR Sync first on the left (before LastLook, Aegis, ShipLog).
	emptyRes := sessionReq(t, http.MethodGet, ts.URL+"/app/plugins", "", testOwner)
	emptyHTML := readBody(t, emptyRes)
	if emptyRes.StatusCode != http.StatusOK {
		t.Fatalf("GET /app/plugins empty status=%d", emptyRes.StatusCode)
	}
	gridIdx := strings.Index(emptyHTML, `class="mp-dir-grid mp-starters-grid"`)
	if gridIdx < 0 {
		t.Fatalf("missing starters grid in /app/plugins empty HTML")
	}
	gridHTML := emptyHTML[gridIdx:]
	posPR := strings.Index(gridHTML, "<h3>CodeStamp</h3>")
	posLastLook := strings.Index(gridHTML, "<h3>LastLook</h3>")
	posAegis := strings.Index(gridHTML, "<h3>Aegis</h3>")
	posShip := strings.Index(gridHTML, "<h3>ShipLog</h3>")
	if posPR < 0 || posLastLook < 0 || posAegis < 0 || posShip < 0 || !(posPR < posLastLook && posLastLook < posAegis && posAegis < posShip) {
		t.Fatalf("expected CodeStamp first on left in /app/plugins starters, got indices cs=%d lastlook=%d aegis=%d shiplog=%d", posPR, posLastLook, posAegis, posShip)
	}

	// 2. Enable LastLook, Aegis, ShipLog, DebtRadar, and PR Sync -> PR Sync is the first tab on the left in Plugins subbar,
	//    and GET /app/plugins redirects to /app/marketplace/pr-sync.
	for _, pid := range []string{tenant.PluginLastLook, tenant.PluginAegis, tenant.PluginShipLog, tenant.PluginDebtRadar, tenant.PluginPRSync} {
		if _, err := srv.accounts.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
			OrgID:               pOwner.OrgID,
			PluginID:            pid,
			Status:              "active",
			Enabled:             true,
			EnabledSet:          true,
			TriggerMode:         tenant.TriggerModeSmartAuto,
			IncludedMonthlyDocs: 20,
			SubscribedByEmail:   testOwner,
		}); err != nil {
			t.Fatalf("upsert %s: %v", pid, err)
		}
	}

	subbar, _ := srv.buildMarketplaceSubbar(ctx, pOwner, tenant.PluginLastLook)
	wantOrder := []string{tenant.PluginPRSync, tenant.PluginLastLook, tenant.PluginAegis, tenant.PluginShipLog, tenant.PluginDebtRadar}
	if len(subbar.Tabs) != len(wantOrder) {
		t.Fatalf("expected %d subbar tabs, got %d: %+v", len(wantOrder), len(subbar.Tabs), subbar.Tabs)
	}
	for i, wantID := range wantOrder {
		if subbar.Tabs[i].PluginID != wantID {
			t.Fatalf("subbar tab[%d] = %q, want %q", i, subbar.Tabs[i].PluginID, wantID)
		}
	}
	if subbar.Tabs[0].DividerBefore || !subbar.Tabs[4].DividerBefore {
		t.Fatalf("expected divider before first child tab (debtradar) and not before pr-sync: tab0=%+v tab4=%+v", subbar.Tabs[0], subbar.Tabs[4])
	}

	// Verify rendered HTML on /app/marketplace/lastlook has PR Sync tab first inside .mp-subbar-tabs.
	wsRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/lastlook", "", testOwner)
	wsHTML := readBody(t, wsRes)
	if wsRes.StatusCode != http.StatusOK {
		t.Fatalf("GET /app/marketplace/lastlook status=%d", wsRes.StatusCode)
	}
	tabsStart := strings.Index(wsHTML, `class="mp-subbar-tabs"`)
	if tabsStart < 0 {
		t.Fatalf("missing .mp-subbar-tabs in /app/marketplace/lastlook HTML")
	}
	tabsEnd := strings.Index(wsHTML[tabsStart:], `</div>`)
	tabsHTML := wsHTML[tabsStart : tabsStart+tabsEnd]
	tabPR := strings.Index(tabsHTML, `href="/app/marketplace/codestamp"`)
	tabLastLook := strings.Index(tabsHTML, `href="/app/marketplace/lastlook"`)
	tabAegis := strings.Index(tabsHTML, `href="/app/marketplace/aegis"`)
	tabShip := strings.Index(tabsHTML, `href="/app/marketplace/shiplog"`)
	tabDebt := strings.Index(tabsHTML, `href="/app/marketplace/debtradar"`)
	if tabPR < 0 || !(tabPR < tabLastLook && tabLastLook < tabAegis && tabAegis < tabShip && tabShip < tabDebt) {
		t.Fatalf("expected CodeStamp leftmost in .mp-subbar-tabs, got cs=%d lastlook=%d aegis=%d shiplog=%d debtradar=%d", tabPR, tabLastLook, tabAegis, tabShip, tabDebt)
	}

	// Verify GET /app/plugins lands on the first active tab (/app/marketplace/codestamp).
	noRedir := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	reqPlugins, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/plugins", nil)
	reqPlugins.AddCookie(stepCookie(testOwner))
	resPlugins, err := noRedir.Do(reqPlugins)
	if err != nil {
		t.Fatal(err)
	}
	resPlugins.Body.Close()
	if resPlugins.StatusCode != http.StatusFound || resPlugins.Header.Get("Location") != "/app/marketplace/codestamp" {
		t.Fatalf("expected /app/plugins redirect to /app/marketplace/codestamp, got %d %s", resPlugins.StatusCode, resPlugins.Header.Get("Location"))
	}
}

func TestStaleQueuedLastLookDocumentFailsOnReadFeedAndBadge(t *testing.T) {
	srv, err := New(Config{
		Token:                testToken,
		MediaKey:             testMediaKey,
		Storage:              "local",
		LocalDir:             t.TempDir(),
		OwnerEmail:           testOwner,
		SessionCompleteQuiet: 10 * time.Minute,
		ServeApp:             "1",
		AppURL:               "https://app.23step.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.lastlookStaleTimeout = 60 * time.Millisecond
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	ctx := context.Background()
	pOwner, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.accounts.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
		OrgID:      pOwner.OrgID,
		PluginID:   tenant.PluginLastLook,
		Status:     "active",
		Enabled:    true,
		EnabledSet: true,
	}); err != nil {
		t.Fatal(err)
	}

	// Seed stale queued doc (tested via doc read), stale processing doc (tested via badge),
	// stale feed doc (tested via /app/marketplace/lastlook), and a ready doc (must remain ready).
	for _, doc := range []tenant.LastLookDocument{
		{OrgID: pOwner.OrgID, SessionID: "sess_stale_read", Status: tenant.LastLookStatusQueued, Title: "Stale Read", OwnerEmail: testOwner, Visibility: contract.VisPrivate},
		{OrgID: pOwner.OrgID, SessionID: "sess_stale_badge", Status: tenant.LastLookStatusProcessing, Title: "Stale Badge", OwnerEmail: testOwner, Visibility: contract.VisPrivate},
		{OrgID: pOwner.OrgID, SessionID: "sess_stale_feed", Status: tenant.LastLookStatusQueued, Title: "Stale Feed", OwnerEmail: testOwner, Visibility: contract.VisPrivate},
		{OrgID: pOwner.OrgID, SessionID: "sess_ready_keep", Status: tenant.LastLookStatusReady, Title: "Ready Keep", Verdict: lastlook.VerdictSafeToMerge, OwnerEmail: testOwner, Visibility: contract.VisPrivate},
	} {
		if err := srv.accounts.UpsertLastLookDocument(ctx, doc); err != nil {
			t.Fatal(err)
		}
	}

	staleSeededAt := time.Now()
	// Wait past the short test stale timeout for direct read and badge checks.
	time.Sleep(80 * time.Millisecond)
	srv.lastlookStaleTimeout = 50 * time.Millisecond

	// 1. Direct LastLook document read transitions stale queued doc to failed.
	reqRead, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/marketplace/lastlook/sess_stale_read.json", nil)
	reqRead.Header.Set("Authorization", "Bearer "+testToken)
	resRead, err := http.DefaultClient.Do(reqRead)
	if err != nil {
		t.Fatal(err)
	}
	var readPayload struct {
		Document tenant.LastLookDocument `json:"document"`
	}
	_ = json.NewDecoder(resRead.Body).Decode(&readPayload)
	resRead.Body.Close()
	if resRead.StatusCode != http.StatusOK {
		t.Fatalf("GET stale lastlook json status = %d", resRead.StatusCode)
	}
	if readPayload.Document.Status != tenant.LastLookStatusFailed || !strings.Contains(readPayload.Document.ErrorMessage, "timed out") {
		t.Fatalf("expected stale queued doc to transition to failed on read, got %+v", readPayload.Document)
	}

	// 2. Public /badge.svg transitions stale processing doc to failed.
	resBadge, err := http.Get(ts.URL + "/app/marketplace/lastlook/sess_stale_badge/badge.svg")
	if err != nil {
		t.Fatal(err)
	}
	badgeETag := resBadge.Header.Get("ETag")
	resBadge.Body.Close()
	if resBadge.StatusCode != http.StatusOK || !strings.HasPrefix(badgeETag, `"failed:`) {
		t.Fatalf("expected stale badge to transition to failed, got status=%d etag=%s", resBadge.StatusCode, badgeETag)
	}
	docBadge, err := srv.accounts.GetLastLookDocument(ctx, pOwner, "sess_stale_badge")
	if err != nil || docBadge.Status != tenant.LastLookStatusFailed {
		t.Fatalf("expected persisted failed status for stale badge doc, got %+v err=%v", docBadge, err)
	}

	// 3. Feed read transitions stale feed doc while leaving fresh queued and ready docs untouched.
	// Insert sess_fresh_queued immediately before the feed read with >=1.5s separation from
	// sess_stale_feed so slow Postgres CI runners never age out the fresh doc during steps 1-2.
	if rem := 1500*time.Millisecond - time.Since(staleSeededAt); rem > 0 {
		time.Sleep(rem)
	}
	if err := srv.accounts.UpsertLastLookDocument(ctx, tenant.LastLookDocument{
		OrgID:      pOwner.OrgID,
		SessionID:  "sess_fresh_queued",
		Status:     tenant.LastLookStatusQueued,
		Title:      "Fresh Queued",
		OwnerEmail: testOwner,
		Visibility: contract.VisPrivate,
	}); err != nil {
		t.Fatal(err)
	}
	docStaleBefore, err := srv.accounts.GetLastLookDocument(ctx, pOwner, "sess_stale_feed")
	if err != nil {
		t.Fatal(err)
	}
	docFreshBefore, err := srv.accounts.GetLastLookDocument(ctx, pOwner, "sess_fresh_queued")
	if err != nil {
		t.Fatal(err)
	}
	gap := time.Duration(docFreshBefore.UpdatedUnix-docStaleBefore.UpdatedUnix) * time.Nanosecond
	if gap <= 100*time.Millisecond {
		t.Fatalf("expected >=100ms separation between stale and fresh docs, got %s", gap)
	}
	srv.lastlookStaleTimeout = gap - 50*time.Millisecond
	reqFeed, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/marketplace/lastlook?view=mine", nil)
	reqFeed.Header.Set("Authorization", "Bearer "+testToken)
	reqFeed.Header.Set("Accept", "application/json")
	resFeed, err := http.DefaultClient.Do(reqFeed)
	if err != nil {
		t.Fatal(err)
	}
	resFeed.Body.Close()
	if resFeed.StatusCode != http.StatusOK {
		t.Fatalf("GET lastlook feed status = %d", resFeed.StatusCode)
	}
	docFeed, err := srv.accounts.GetLastLookDocument(ctx, pOwner, "sess_stale_feed")
	if err != nil || docFeed.Status != tenant.LastLookStatusFailed {
		t.Fatalf("expected stale feed doc to transition to failed, got %+v err=%v", docFeed, err)
	}
	docFresh, err := srv.accounts.GetLastLookDocument(ctx, pOwner, "sess_fresh_queued")
	if err != nil || docFresh.Status != tenant.LastLookStatusQueued {
		t.Fatalf("expected fresh queued doc to stay queued, got %+v err=%v", docFresh, err)
	}
	docReady, err := srv.accounts.GetLastLookDocument(ctx, pOwner, "sess_ready_keep")
	if err != nil || docReady.Status != tenant.LastLookStatusReady {
		t.Fatalf("expected ready doc to stay ready, got %+v err=%v", docReady, err)
	}
}

func TestLastLookPRLinkOutOfCreditsClearMessaging(t *testing.T) {
	srv, err := New(Config{
		Token:                testToken,
		MediaKey:             testMediaKey,
		Storage:              "local",
		LocalDir:             t.TempDir(),
		OwnerEmail:           testOwner,
		Team:                 testMember,
		GoogleClient:         "test-client.apps.googleusercontent.com",
		SessionCompleteQuiet: 10 * time.Minute,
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
	// Free plan (20 monthly AI credits), LastLook (1 cr) & Aegis (2 cr) enabled.
	if err := srv.accounts.SetPlan(ctx, pOwner.OrgID, "free", "active", "", ""); err != nil {
		t.Fatal(err)
	}
	for _, pid := range []string{tenant.PluginLastLook, tenant.PluginAegis} {
		if _, err := srv.accounts.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
			OrgID:               pOwner.OrgID,
			PluginID:            pid,
			Status:              "active",
			Enabled:             true,
			EnabledSet:          true,
			TriggerMode:         tenant.TriggerModeSmartAuto,
			IncludedMonthlyDocs: 20,
			SubscribedByEmail:   testOwner,
		}); err != nil {
			t.Fatalf("enable %s: %v", pid, err)
		}
	}

	// Seed a completed session and reserve deterministic PR LastLook & Aegis links.
	sid := "sess_pr_out_of_credits"
	cr := mpBearerReq(t, http.MethodPost, ts.URL+"/runs",
		`{"run_name":"Fix OAuth callback","session_id":"`+sid+`","prompt":"Fix callback validation","git_repo":"acme/webapp","git_branch":"fix/oauth","screen_w":1280,"screen_h":800,"scale":1}`)
	var created contract.CreateRunResponse
	_ = json.NewDecoder(cr.Body).Decode(&created)
	cr.Body.Close()
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	lastlookShareID, err := srv.accounts.EnsureLastLookLink(ctx, pOwner.OrgID, sid)
	if err != nil || lastlookShareID == "" {
		t.Fatalf("EnsureLastLookLink: shareID=%q err=%v", lastlookShareID, err)
	}
	aegisShareID, err := srv.accounts.EnsurePluginLink(ctx, pOwner.OrgID, tenant.PluginAegis, sid)
	if err != nil || aegisShareID == "" {
		t.Fatalf("EnsurePluginLink(aegis): shareID=%q err=%v", aegisShareID, err)
	}

	noRedir := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	doHTML := func(method, path, formBody string) (*http.Response, string) {
		t.Helper()
		var req *http.Request
		var rerr error
		if formBody != "" {
			req, rerr = http.NewRequest(method, ts.URL+path, strings.NewReader(formBody))
		} else {
			req, rerr = http.NewRequest(method, ts.URL+path, nil)
		}
		if rerr != nil {
			t.Fatal(rerr)
		}
		req.AddCookie(stepCookie(testOwner))
		req.Header.Set("Accept", "text/html,application/xhtml+xml")
		req.Header.Set("Origin", ts.URL)
		if formBody != "" {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		res, derr := noRedir.Do(req)
		if derr != nil {
			t.Fatal(derr)
		}
		return res, readBody(t, res)
	}

	// 1. At 19/20 credits (1 left), Aegis (requires 2 AI credits) renders 402 HTML right on /a/<shareID> explaining the shortfall.
	if _, _, _, err := srv.accounts.RecordOrgAICreditUsage(ctx, pOwner.OrgID, 19, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	partialRes, partialHTML := doHTML(http.MethodGet, "/a/"+aegisShareID, "")
	if partialRes.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("expected 402 HTML on /a/<shareID> with 1 credit left (needs 2), got %d (Location=%q)", partialRes.StatusCode, partialRes.Header.Get("Location"))
	}
	for _, want := range []string{"Not enough AI credits to run Aegis", "19 / 20", "1 left", "2 AI credits", "/app/billing", "/app/sessions/" + sid} {
		if !strings.Contains(partialHTML, want) {
			t.Fatalf("expected %q in partial-shortfall /a/<shareID> HTML", want)
		}
	}

	// 1b. With LastLook switched to Deep mode (requires 2 AI credits) while 1 credit remains, /c/<shareID>
	//     renders 402 HTML with a one-click "Run in Standard mode (1 cr)" fallback button.
	if _, err := srv.accounts.SetPluginAnalysisDepth(ctx, pOwner, tenant.PluginLastLook, tenant.AnalysisDepthDeep); err != nil {
		t.Fatal(err)
	}
	deepRes, deepHTML := doHTML(http.MethodGet, "/c/"+lastlookShareID, "")
	if deepRes.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("expected 402 HTML on Deep /c/<shareID> with 1 credit left, got %d (Location=%q)", deepRes.StatusCode, deepRes.Header.Get("Location"))
	}
	for _, want := range []string{"Not enough AI credits to run LastLook", "in Deep mode", "19 / 20", "1 left", "2 AI credits", "Run in Standard mode (1 cr)", "/app/billing", "/app/sessions/" + sid} {
		if !strings.Contains(deepHTML, want) {
			t.Fatalf("expected %q in Deep shortfall /c/<shareID> HTML", want)
		}
	}

	// 2. Consume the last credit (20/20 used, 0 left) and switch LastLook back to Standard mode.
	if _, _, _, err := srv.accounts.RecordOrgAICreditUsage(ctx, pOwner.OrgID, 1, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.accounts.SetPluginAnalysisDepth(ctx, pOwner, tenant.PluginLastLook, tenant.AnalysisDepthStandard); err != nil {
		t.Fatal(err)
	}

	// (a) Opening /c/<shareID> in browser MUST render a crystal-clear 402 Out-of-AI-Credits page directly on /c/<shareID>
	//     (NOT redirect to /app/marketplace/catalog#plugin-lastlook modal!).
	lastlookRes, lastlookHTML := doHTML(http.MethodGet, "/c/"+lastlookShareID, "")
	if lastlookRes.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("expected 402 HTML directly on /c/<shareID> at 20/20 credits, got %d (Location=%q)", lastlookRes.StatusCode, lastlookRes.Header.Get("Location"))
	}
	for _, want := range []string{"data-credit-wall", "You're out of AI credits", "Out of AI credits", "20 / 20", "0 left", "Fix OAuth callback", "acme/webapp", "/app/billing", "/app/sessions/" + sid} {
		if !strings.Contains(lastlookHTML, want) {
			t.Fatalf("expected %q in /c/<shareID> out-of-credits HTML", want)
		}
	}
	if _, gerr := srv.accounts.GetLastLookDocument(ctx, pOwner, sid); gerr == nil {
		t.Fatalf("opening /c/<shareID> at 0 credits must not create a stuck queued doc")
	}

	// (b) Opening another PR plugin link (/a/<aegisShareID>) also renders the dedicated 402 Out-of-AI-Credits page.
	aegisRes, aegisHTML := doHTML(http.MethodGet, "/a/"+aegisShareID, "")
	if aegisRes.StatusCode != http.StatusPaymentRequired || !strings.Contains(aegisHTML, "You're out of AI credits") || !strings.Contains(aegisHTML, "Aegis") {
		t.Fatalf("expected 402 out-of-credits HTML on /a/<shareID>, got %d", aegisRes.StatusCode)
	}

	// (c) PR SVG badge & preview card at 0 credits (no doc yet) both show "Out of credits", NOT "Analyzing..."/"Scanning...", and leak no PII.
	badgeRes, err := http.Get(ts.URL + "/c/" + lastlookShareID + "/badge.svg")
	if err != nil {
		t.Fatal(err)
	}
	badgeSVG := readBody(t, badgeRes)
	if badgeRes.StatusCode != http.StatusOK || !strings.Contains(badgeSVG, "Out of credits") || strings.Contains(badgeSVG, "Analyzing...") {
		t.Fatalf("expected Out of credits SVG badge at 0 credits, got status=%d svg=%s", badgeRes.StatusCode, badgeSVG)
	}
	for _, secret := range []string{"Fix OAuth callback", "acme/webapp", testOwner} {
		if strings.Contains(badgeSVG, secret) {
			t.Fatalf("badge SVG leaked %q: %s", secret, badgeSVG)
		}
	}
	for _, tc := range []struct {
		path   string
		forbid string
	}{
		{"/c/" + lastlookShareID + "/preview.svg", "Analyzing"},
		{"/a/" + aegisShareID + "/preview.svg", "Scanning"},
	} {
		prevRes, err := http.Get(ts.URL + tc.path)
		if err != nil {
			t.Fatal(err)
		}
		prevSVG := readBody(t, prevRes)
		if prevRes.StatusCode != http.StatusOK || !strings.Contains(prevSVG, "Out of credits") || strings.Contains(prevSVG, tc.forbid) {
			t.Fatalf("expected Out of credits preview SVG for %s at 0 credits, got status=%d svg=%s", tc.path, prevRes.StatusCode, prevSVG)
		}
		for _, secret := range []string{"Fix OAuth callback", "acme/webapp", testOwner} {
			if strings.Contains(prevSVG, secret) {
				t.Fatalf("preview SVG %s leaked %q: %s", tc.path, secret, prevSVG)
			}
		}
	}

	// (d) HTML POST /app/marketplace/lastlook/<sid>/generate redirects to /app/marketplace/catalog?plugin=lastlook&sub=quota_reached
	//     WITHOUT #plugin-lastlook hash (never popping open the details modal over the credit alert!).
	postRes, _ := doHTML(http.MethodPost, "/app/marketplace/lastlook/"+sid+"/generate", "")
	loc := postRes.Header.Get("Location")
	if postRes.StatusCode != http.StatusSeeOther || !strings.Contains(loc, "sub=quota_reached") || !strings.Contains(loc, "plugin=lastlook") || strings.Contains(loc, "#plugin-") {
		t.Fatalf("expected 303 redirect to catalog quota alert without #plugin- modal hash, got %d Location=%q", postRes.StatusCode, loc)
	}
	catRes, catHTML := doHTML(http.MethodGet, loc, "")
	if catRes.StatusCode != http.StatusOK {
		t.Fatalf("GET %s status=%d", loc, catRes.StatusCode)
	}
	for _, want := range []string{"mp-notice is-credit-alert", "You're out of AI credits", "mp-credits-card is-exhausted", "Out of credits", "Upgrade plan in Billing →", "mp-aside-credit-alert"} {
		if !strings.Contains(catHTML, want) {
			t.Fatalf("expected %q in catalog quota alert HTML", want)
		}
	}

	// (e) If a LastLook document previously failed due to AI credit exhaustion, opening /c/<shareID>, /app/marketplace/lastlook,
	//     and /c/<shareID>/badge.svg all clearly show Out of AI credits instead of generic "Synthesis failed".
	if err := srv.accounts.UpsertLastLookDocument(ctx, tenant.LastLookDocument{
		OrgID:        pOwner.OrgID,
		SessionID:    sid,
		ShareID:      lastlookShareID,
		Status:       tenant.LastLookStatusFailed,
		Title:        "Fix OAuth callback",
		OwnerEmail:   testOwner,
		Visibility:   contract.VisOrg,
		GitRepo:      "acme/webapp",
		GitBranch:    "fix/oauth",
		ErrorMessage: "Monthly AI credit limit reached (20 / 20 credits used) — resets on the 1st of next month or upgrade your plan in Billing.",
	}); err != nil {
		t.Fatal(err)
	}
	failedDocRes, failedDocHTML := doHTML(http.MethodGet, "/c/"+lastlookShareID, "")
	if failedDocRes.StatusCode != http.StatusOK {
		t.Fatalf("GET failed credit-limit LastLook doc status=%d", failedDocRes.StatusCode)
	}
	for _, want := range []string{"Out of AI credits", "You're out of AI credits", "20 / 20", "Upgrade plan in Billing →", "/app/sessions/" + sid} {
		if !strings.Contains(failedDocHTML, want) {
			t.Fatalf("expected %q in credit-failed LastLook doc HTML", want)
		}
	}
	if strings.Contains(failedDocHTML, "<h2>LastLook synthesis failed</h2>") {
		t.Fatalf("credit-failed LastLook doc should not render generic 'LastLook synthesis failed' heading")
	}

	feedRes, feedHTML := doHTML(http.MethodGet, "/app/marketplace/lastlook", "")
	if feedRes.StatusCode != http.StatusOK || !strings.Contains(feedHTML, "mp-notice is-credit-alert") || !strings.Contains(feedHTML, "Out of AI credits") {
		t.Fatalf("expected LastLook feed at 0 credits to display credit alert banner and Out of AI credits pill (status=%d)", feedRes.StatusCode)
	}

	failedBadgeRes, err := http.Get(ts.URL + "/c/" + lastlookShareID + "/badge.svg")
	if err != nil {
		t.Fatal(err)
	}
	failedBadgeSVG := readBody(t, failedBadgeRes)
	if failedBadgeRes.StatusCode != http.StatusOK || !strings.Contains(failedBadgeSVG, "Out of credits") {
		t.Fatalf("expected Out of credits badge for credit-failed LastLook doc, got %d %s", failedBadgeRes.StatusCode, failedBadgeSVG)
	}

	failedPrevRes, err := http.Get(ts.URL + "/c/" + lastlookShareID + "/preview.svg")
	if err != nil {
		t.Fatal(err)
	}
	failedPrevSVG := readBody(t, failedPrevRes)
	if failedPrevRes.StatusCode != http.StatusOK || !strings.Contains(failedPrevSVG, "Out of credits") || strings.Contains(failedPrevSVG, "Analysis failed") {
		t.Fatalf("expected Out of credits preview card for credit-failed LastLook doc, got %d %s", failedPrevRes.StatusCode, failedPrevSVG)
	}
}

func TestLastLookPRLinkOutOfCreditsBrowserE2E(t *testing.T) {
	requireChrome(t)
	srv, err := New(Config{
		Token:                testToken,
		MediaKey:             testMediaKey,
		Storage:              "local",
		LocalDir:             t.TempDir(),
		OwnerEmail:           testOwner,
		Team:                 testMember,
		GoogleClient:         "test-client.apps.googleusercontent.com",
		SessionCompleteQuiet: 10 * time.Minute,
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
	if err := srv.accounts.SetPlan(ctx, pOwner.OrgID, "free", "active", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.accounts.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
		OrgID:               pOwner.OrgID,
		PluginID:            tenant.PluginLastLook,
		Status:              "active",
		Enabled:             true,
		EnabledSet:          true,
		TriggerMode:         tenant.TriggerModeSmartAuto,
		IncludedMonthlyDocs: 20,
		SubscribedByEmail:   testOwner,
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := srv.accounts.RecordOrgAICreditUsage(ctx, pOwner.OrgID, 20, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}

	sid := "sess_browser_out_of_credits"
	cr := mpBearerReq(t, http.MethodPost, ts.URL+"/runs",
		`{"run_name":"Add checkout webhook retries","session_id":"`+sid+`","prompt":"Add retries to Stripe webhook","git_repo":"acme/payments","git_branch":"feat/webhook-retries","screen_w":1280,"screen_h":800,"scale":1}`)
	var created contract.CreateRunResponse
	_ = json.NewDecoder(cr.Body).Decode(&created)
	cr.Body.Close()
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	shareID, err := srv.accounts.EnsureLastLookLink(ctx, pOwner.OrgID, sid)
	if err != nil || shareID == "" {
		t.Fatalf("EnsureLastLookLink: %v", err)
	}

	port, ws, logBuf := launchChrome(t)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})

	// 1. Open PR LastLook link /c/<shareID> directly in browser while at 20/20 credits.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/c/" + shareID})
	time.Sleep(1100 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.querySelector('[data-credit-wall]')`)
	pathAfter := evalJS(t, ws, `window.location.pathname`)
	if pathAfter != "/c/"+shareID {
		t.Fatalf("expected browser to stay on /c/%s showing out-of-credits wall, got %q", shareID, pathAfter)
	}
	heading := evalJS(t, ws, `document.querySelector('[data-credit-wall] h1').textContent.trim()`)
	if heading != "You're out of AI credits" {
		t.Fatalf("expected clear out-of-credits h1, got %q", heading)
	}
	hasModal := evalJS(t, ws, `String(!!document.querySelector('.mp-detail-backdrop.is-open'))`)
	if hasModal != "false" {
		t.Fatalf("expected no modal covering out-of-credits page")
	}

	// 2. Open /app/marketplace/catalog?sub=quota_reached&plugin=lastlook and verify NO modal covers the alert banner.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/marketplace/catalog?sub=quota_reached&plugin=lastlook"})
	time.Sleep(1100 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.querySelector('[data-credit-alert]')`)
	catModalOpen := evalJS(t, ws, `String(!!document.querySelector('.mp-detail-backdrop.is-open'))`)
	if catModalOpen != "false" {
		t.Fatalf("expected catalog quota alert NOT to auto-open plugin details modal")
	}
	hasExhaustedCard := evalJS(t, ws, `String(!!document.querySelector('.mp-credits-card.is-exhausted'))`)
	if hasExhaustedCard != "true" {
		t.Fatalf("expected .mp-credits-card.is-exhausted when 0 credits left")
	}
}

func TestPluginToggleNoReloadWithButtonSpinnerBrowserE2E(t *testing.T) {
	requireChrome(t)
	srv, err := New(Config{
		Token:                testToken,
		MediaKey:             testMediaKey,
		Storage:              "local",
		LocalDir:             t.TempDir(),
		OwnerEmail:           testOwner,
		Team:                 testMember,
		GoogleClient:         "test-client.apps.googleusercontent.com",
		SessionCompleteQuiet: 10 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Wrap handler with a short server-side delay on plugin toggle POSTs so the browser
	// visibly renders and sustains the button spinner long enough to verify CSS + DOM state.
	baseHandler := srv.Handler()
	delayedHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/app/marketplace/plugins/") &&
			(strings.HasSuffix(r.URL.Path, "/subscribe") || strings.HasSuffix(r.URL.Path, "/unsubscribe") || strings.HasSuffix(r.URL.Path, "/settings")) {
			time.Sleep(240 * time.Millisecond)
		}
		baseHandler.ServeHTTP(w, r)
	})
	ts := httptest.NewServer(delayedHandler)
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	ctx := context.Background()
	pOwner, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.SetPlan(ctx, pOwner.OrgID, "team", "active", "cus_toggle_1", "sub_toggle_team"); err != nil {
		t.Fatal(err)
	}
	teamA, err := srv.accounts.CreateTeam(ctx, pOwner, "Core Platform")
	if err != nil {
		t.Fatal(err)
	}
	squadA, err := srv.accounts.CreateSquad(ctx, pOwner, teamA.ID, "Checkout Squad")
	if err != nil {
		t.Fatal(err)
	}

	port, _, logBuf := launchChrome(t)
	ws := waitPage(t, port, logBuf)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	setChromeWindow(t, port, ws, 1360, 900)

	// 1. /app/plugins empty state: enable & turn off a starter plugin without reloading the page.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/plugins"})
	time.Sleep(900 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.querySelector('[data-plugin-tile="lastlook"] form[action*="/subscribe"] button')`)
	evalJS(t, ws, `window.__toggleSentinel = "plugins-empty"; document.querySelector('[data-plugin-tile="lastlook"] form[action*="/subscribe"] button').click()`)
	waitJS(t, ws, `(function(){
		var b = document.querySelector('[data-plugin-tile="lastlook"] form[action*="/subscribe"] button');
		if (!b) return false;
		var after = getComputedStyle(b, "::after");
		return b.getAttribute("aria-busy") === "true" && b.disabled && after.animationName.indexOf("spin") >= 0;
	})()`)
	waitJS(t, ws, `!!document.querySelector('[data-plugin-tile="lastlook"].is-subscribed form[action*="/unsubscribe"] button') && !!document.querySelector('[data-mp-plugins-empty] [data-mp-open-plugins]')`)
	if s := evalJS(t, ws, `window.__toggleSentinel`); s != "plugins-empty" {
		t.Fatalf("expected /app/plugins starter enable not to reload page, sentinel=%q", s)
	}
	evalJS(t, ws, `document.querySelector('[data-plugin-tile="lastlook"] form[action*="/unsubscribe"] button').click()`)
	waitJS(t, ws, `!document.querySelector('[data-plugin-tile="lastlook"]').classList.contains('is-subscribed') && !document.querySelector('[data-mp-plugins-empty] [data-mp-open-plugins]')`)
	if s := evalJS(t, ws, `window.__toggleSentinel`); s != "plugins-empty" {
		t.Fatalf("expected /app/plugins starter disable not to reload page, sentinel=%q", s)
	}

	// 2. /app/marketplace: test tile toggle, search preservation, modal toggle, and Enable all AI plugins — ALL with button spinner & ZERO page reload!
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/marketplace"})
	time.Sleep(900 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.querySelectorAll('[data-plugin-tile]').length === 13`)
	evalJS(t, ws, `window.__toggleSentinel = "marketplace-stay"; (function(){
		var s = document.getElementById("mp-dir-search");
		s.value = "lastlook";
		s.dispatchEvent(new Event("input", {bubbles: true}));
	})()`)

	// Enable LastLook from tile -> observe button spinner + no full-page loader bar, then in-place transition.
	evalJS(t, ws, `document.querySelector('[data-plugin-tile="lastlook"]').scrollIntoView({block:"center"}); document.querySelector('[data-plugin-tile="lastlook"] form[action*="/subscribe"] button').click()`)
	waitJS(t, ws, `(function(){
		var b = document.querySelector('[data-plugin-tile="lastlook"] form[action*="/subscribe"] button');
		if (!b) return false;
		var after = getComputedStyle(b, "::after");
		var pageLoader = document.getElementById("step23-page-loader-bar");
		var pageLoading = pageLoader && pageLoader.getAttribute("data-state") === "loading";
		return b.getAttribute("aria-busy") === "true" && b.disabled && after.animationName.indexOf("spin") >= 0 && !pageLoading;
	})()`)
	saveShot(t, ws, "marketplace-tile-enable-spinner.png")
	waitJS(t, ws, `!!document.querySelector('[data-plugin-tile="lastlook"].is-subscribed form[action*="/unsubscribe"] button') && document.querySelector('[data-mp-open-plugins]').textContent.indexOf('1 active') >= 0 && document.querySelector('[data-mp-active-pill]').textContent.trim() === '1 enabled'`)
	if got := evalJS(t, ws, `window.__toggleSentinel + "|" + document.getElementById("mp-dir-search").value`); got != "marketplace-stay|lastlook" {
		t.Fatalf("expected tile enable to preserve page and search input without reload, got %q", got)
	}

	// Open LastLook detail modal (should already reflect Enabled state!) and Turn off LastLook from inside the modal!
	evalJS(t, ws, `document.querySelector('[data-plugin-tile="lastlook"] [data-open-plugin-detail="lastlook"]').click()`)
	waitJS(t, ws, `document.getElementById('plugin-lastlook').classList.contains('is-open') && !!document.querySelector('#plugin-lastlook form[action*="/unsubscribe"] button')`)
	evalJS(t, ws, `document.querySelector('#plugin-lastlook form[action*="/unsubscribe"] button').click()`)
	waitJS(t, ws, `(function(){
		var b = document.querySelector('#plugin-lastlook form[action*="/unsubscribe"] button');
		return !!b && b.getAttribute("aria-busy") === "true" && b.disabled && getComputedStyle(b, "::after").animationName.indexOf("spin") >= 0;
	})()`)
	waitJS(t, ws, `document.getElementById('plugin-lastlook').classList.contains('is-open') && !!document.querySelector('#plugin-lastlook form[action*="/subscribe"] button') && !document.querySelector('[data-plugin-tile="lastlook"]').classList.contains('is-subscribed') && !document.querySelector('[data-mp-open-plugins]')`)
	if s := evalJS(t, ws, `window.__toggleSentinel`); s != "marketplace-stay" {
		t.Fatalf("expected modal turn-off not to reload page, sentinel=%q", s)
	}
	evalJS(t, ws, `document.dispatchEvent(new KeyboardEvent('keydown', {key: 'Escape', bubbles: true}))`)
	evalJS(t, ws, `(function(){ var s = document.getElementById("mp-dir-search"); s.value = ""; s.dispatchEvent(new Event("input", {bubbles: true})); })()`)

	// Click "Enable all AI plugins" -> button spins, all 12 AI tiles enable in place, button hides!
	evalJS(t, ws, `document.querySelector('[data-enable-all-btn]').click()`)
	waitJS(t, ws, `(function(){
		var b = document.querySelector('[data-enable-all-btn]');
		return !!b && b.getAttribute("aria-busy") === "true" && b.disabled && getComputedStyle(b, "::after").animationName.indexOf("spin") >= 0;
	})()`)
	waitJS(t, ws, `document.querySelectorAll('[data-plugin-tile].is-subscribed').length === 12 && !document.querySelector('[data-enable-all-btn]') && document.querySelector('[data-mp-open-plugins]').textContent.indexOf('12 active') >= 0`)

	// Turn off ShipLog from tile -> spins, updates count to 11, and "Enable all AI plugins" reappears; clicking it re-enables ShipLog!
	evalJS(t, ws, `document.querySelector('[data-plugin-tile="shiplog"] form[action*="/unsubscribe"] button').click()`)
	waitJS(t, ws, `(function(){
		var b = document.querySelector('[data-plugin-tile="shiplog"] form[action*="/unsubscribe"] button');
		return !!b && b.getAttribute("aria-busy") === "true" && b.disabled;
	})()`)
	waitJS(t, ws, `document.querySelectorAll('[data-plugin-tile].is-subscribed').length === 11 && !!document.querySelector('[data-enable-all-btn]') && document.querySelector('[data-mp-open-plugins]').textContent.indexOf('11 active') >= 0`)
	evalJS(t, ws, `document.querySelector('[data-enable-all-btn]').click()`)
	waitJS(t, ws, `document.querySelectorAll('[data-plugin-tile].is-subscribed').length === 12 && !document.querySelector('[data-enable-all-btn]')`)
	if s := evalJS(t, ws, `window.__toggleSentinel`); s != "marketplace-stay" {
		t.Fatalf("expected marketplace toggles never to reload page, sentinel=%q", s)
	}

	// 3. Plugin Settings page (/app/marketplace/lastlook/settings): Org, Team & Squad switches toggle with button spinner & ZERO reload!
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/marketplace/lastlook/settings"})
	time.Sleep(900 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.querySelector('[data-lastlook-org-toggle] button.switch-btn.is-on')`)
	evalJS(t, ws, `window.__settingsSentinel = "lastlook-settings-stay"; document.querySelector('[data-lastlook-org-toggle] button.switch-btn').click()`)
	waitJS(t, ws, `(function(){
		var b = document.querySelector('[data-lastlook-org-toggle] button.switch-btn');
		return !!b && b.getAttribute("aria-busy") === "true" && b.disabled && getComputedStyle(b, "::after").animationName.indexOf("spin") >= 0;
	})()`)
	waitJS(t, ws, `(function(){
		var b = document.querySelector('[data-lastlook-org-toggle] button.switch-btn');
		var pill = document.querySelector('main .lastlook-verdict-pill');
		var tabPill = document.querySelector('.mp-subbar-tabs a[href="/app/marketplace/lastlook"] .mp-tab-pill');
		var teamRow = document.querySelector('[data-lastlook-team-row="` + teamA.ID + `"]');
		return !!b && !b.classList.contains("is-on") && b.getAttribute("aria-checked") === "false" && b.getAttribute("aria-busy") === null &&
			pill && pill.classList.contains("is-warn") &&
			tabPill && tabPill.textContent.trim() === "Off" &&
			teamRow && teamRow.textContent.indexOf("Paused at org level") >= 0;
	})()`)
	if s := evalJS(t, ws, `window.__settingsSentinel`); s != "lastlook-settings-stay" {
		t.Fatalf("expected LastLook org toggle not to reload settings page, sentinel=%q", s)
	}

	// Turn Org back on, then toggle Squad switch off -> spinner, no reload!
	evalJS(t, ws, `document.querySelector('[data-lastlook-org-toggle] button.switch-btn').click()`)
	waitJS(t, ws, `document.querySelector('[data-lastlook-org-toggle] button.switch-btn').classList.contains('is-on') && document.querySelector('main .lastlook-verdict-pill').classList.contains('is-safe')`)
	evalJS(t, ws, `document.querySelector('[data-lastlook-squad-toggle="` + squadA.ID + `"] button.switch-btn').click()`)
	waitJS(t, ws, `(function(){
		var b = document.querySelector('[data-lastlook-squad-toggle="` + squadA.ID + `"] button.switch-btn');
		return !!b && b.getAttribute("aria-busy") === "true" && b.disabled;
	})()`)
	waitJS(t, ws, `(function(){
		var b = document.querySelector('[data-lastlook-squad-toggle="` + squadA.ID + `"] button.switch-btn');
		return !!b && !b.classList.contains("is-on") && b.getAttribute("aria-checked") === "false" && b.textContent.indexOf("Squad Disabled") >= 0;
	})()`)
	if s := evalJS(t, ws, `window.__settingsSentinel`); s != "lastlook-settings-stay" {
		t.Fatalf("expected LastLook squad toggle not to reload settings page, sentinel=%q", s)
	}
	saveShot(t, ws, "lastlook-settings-no-reload-toggles.png")

	// 4. CodeStamp personal toggle (/app/marketplace/codestamp): enable CodeStamp, toggle personal switch without reload!
	if _, err := srv.accounts.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
		OrgID: pOwner.OrgID, PluginID: tenant.PluginPRSync, Status: "active", Enabled: true, EnabledSet: true,
		TriggerMode: tenant.TriggerModeAllSessions, SubscribedByEmail: testOwner,
	}); err != nil {
		t.Fatal(err)
	}
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/marketplace/codestamp"})
	time.Sleep(900 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.querySelector('[data-prsync-personal-toggle] button.switch-btn.is-on')`)
	evalJS(t, ws, `window.__prsyncSentinel = "codestamp-stay"; document.querySelector('[data-prsync-personal-toggle] button.switch-btn').click()`)
	waitJS(t, ws, `(function(){
		var b = document.querySelector('[data-prsync-personal-toggle] button.switch-btn');
		return !!b && b.getAttribute("aria-busy") === "true" && b.disabled;
	})()`)
	waitJS(t, ws, `(function(){
		var b = document.querySelector('[data-prsync-personal-toggle] button.switch-btn');
		var badge = document.querySelector('#prsync-personal .subgroup-head > .badge');
		return !!b && !b.classList.contains("is-on") && b.textContent.indexOf("Paused") >= 0 && badge && badge.textContent.indexOf("Paused for your sessions") >= 0;
	})()`)
	if s := evalJS(t, ws, `window.__prsyncSentinel`); s != "codestamp-stay" {
		t.Fatalf("expected CodeStamp personal toggle not to reload page, sentinel=%q", s)
	}
}

func TestLegacyCatchRouteRedirectsToLastLook(t *testing.T) {
	srv, err := New(Config{
		Token:    testToken,
		MediaKey: testMediaKey,
		Storage:  "local",
		LocalDir: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	noFollow := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	cases := []struct {
		in   string
		want string
	}{
		{"/app/marketplace/catch", "/app/marketplace/lastlook"},
		{"/app/marketplace/catch?view=org", "/app/marketplace/lastlook?view=org"},
		{"/app/marketplace/catch/sess_123", "/app/marketplace/lastlook/sess_123"},
		{"/app/marketplace/catch/sess_123/badge.svg?v=1", "/app/marketplace/lastlook/sess_123/badge.svg?v=1"},
	}
	for _, tc := range cases {
		resp, err := noFollow.Get(ts.URL + tc.in)
		if err != nil {
			t.Fatalf("GET %s: %v", tc.in, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusPermanentRedirect {
			t.Fatalf("GET %s status=%d, want 308", tc.in, resp.StatusCode)
		}
		if got := resp.Header.Get("Location"); got != tc.want {
			t.Fatalf("GET %s Location=%q, want %q", tc.in, got, tc.want)
		}
	}
}
