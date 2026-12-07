//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestMarketplaceTestForgeCheckoutSynthesisSharingAndIsolation(t *testing.T) {
	stripeMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/checkout/sessions":
			if r.Form.Get("metadata[kind]") != "plugin" || r.Form.Get("metadata[plugin_id]") != "testforge" {
				t.Errorf("expected testforge plugin metadata on checkout, got %v", r.Form)
			}
			_, _ = w.Write([]byte(`{"url":"https://checkout.stripe.com/c/pay/cs_testforge_123"}`))
		case "/v1/subscriptions/sub_testforge_addon":
			cae := r.Form.Get("cancel_at_period_end") == "true"
			_, _ = fmt.Fprintf(w, `{"id":"sub_testforge_addon","status":"active","cancel_at_period_end":%v,"current_period_end":1893456000}`, cae)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer stripeMock.Close()

	webhookSecret := "whsec_test_testforge_mp"
	srv, err := New(Config{
		Token:                testToken,
		MediaKey:             testMediaKey,
		Storage:              "local",
		LocalDir:             t.TempDir(),
		OwnerEmail:           testOwner,
		Team:                 testMember,
		StripeSecret:         "sk_test_testforge",
		StripeWebhook:        webhookSecret,
		StripePrice:          "price_pro",
		StripePriceTeam:      "price_team",
		StripeAPI:            stripeMock.URL,
		SessionCompleteQuiet: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.stripeClient = stripeMock.Client()
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	ctx := context.Background()
	pOwner, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.SetPlan(ctx, pOwner.OrgID, "pro", "active", "cus_testforge_org", "sub_base_pro"); err != nil {
		t.Fatal(err)
	}

	// 1. Catalog displays consolidated LastLook Review Suite ($29/mo, 5 Free / mo, zero overages) without leaking internal details.
	catRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/catalog", "", testOwner)
	catHTML := readBody(t, catRes)
	if catRes.StatusCode != http.StatusOK {
		t.Fatalf("catalog status %d", catRes.StatusCode)
	}
	for _, want := range []string{
		"LastLook",
		"How AI credits work",
		"1 AI credit / review",
		"Zero overages",
	} {
		if !strings.Contains(catHTML, want) {
			t.Fatalf("catalog HTML missing %q", want)
		}
	}
	for _, leak := range []string{"Vertex AI", "Kafka", "Temporal", "step23.plugin.testforge.v1", "step23-marketplace-v1"} {
		if strings.Contains(catHTML, leak) {
			t.Fatalf("catalog HTML leaked %q", leak)
		}
	}

	// 2. Unsubscribed org hitting /app/marketplace/testforge redirects to catalog.
	noRedir := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	reqUnsub, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/marketplace/testforge", nil)
	reqUnsub.AddCookie(stepCookie(testOwner))
	resUnsub, err := noRedir.Do(reqUnsub)
	if err != nil {
		t.Fatal(err)
	}
	resUnsub.Body.Close()
	if resUnsub.StatusCode != http.StatusFound || resUnsub.Header.Get("Location") != "/app/marketplace/catalog" {
		t.Fatalf("expected redirect to catalog when unsubscribed, got %d %s", resUnsub.StatusCode, resUnsub.Header.Get("Location"))
	}

	// 3. Enable TestForge in 1 click (included in plan via shared AI credits).
	reqSub, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/marketplace/plugins/testforge/subscribe", nil)
	reqSub.AddCookie(stepCookie(testOwner))
	reqSub.Header.Set("Origin", ts.URL)
	resSub, err := noRedir.Do(reqSub)
	if err != nil {
		t.Fatal(err)
	}
	resSub.Body.Close()
	if resSub.StatusCode != http.StatusSeeOther || resSub.Header.Get("Location") != "/app/marketplace/testforge?sub=enabled" {
		t.Fatalf("expected 303 to /app/marketplace/testforge?sub=enabled, got %d %s", resSub.StatusCode, resSub.Header.Get("Location"))
	}

	// 5. Record & finalize a bug-fix and verification session with Go edits, mid-session exit 1, curl probe, and green go test.
	cRes := mpBearerReq(t, http.MethodPost, ts.URL+"/runs",
		`{"run_name":"Fix ParseFilter nil panic and verify /app/sessions","session_id":"sess_testforge_e2e","prompt":"Fix nil panic in ParseFilter and verify /app/sessions?q=billing","git_repo":"23Step.com","git_branch":"fix/filter-panic","screen_w":1280,"screen_h":800,"scale":1}`)
	var created contract.CreateRunResponse
	_ = json.NewDecoder(cRes.Body).Decode(&created)
	cRes.Body.Close()

	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	_ = srv.accounts.InsertTraceEvents(ctx, pOwner, []tenant.TraceEvent{
		{ID: "tf_1", RunID: created.RunID, Kind: "tool_call", Ts: nowStr, ToolName: "edit_file", Args: `{"Path":"web-app/internal/api/filter_parser.go","Target":"func ParseFilter(raw string)","Replacement":"func ParseFilter(raw string) { if raw == \"\" { return } }"}`},
		{ID: "tf_2", RunID: created.RunID, Kind: "tool_result", Ts: nowStr, ToolName: "edit_file", Status: "ok", Result: "edited filter_parser.go", DurationMS: 180},
		{ID: "tf_3", RunID: created.RunID, Kind: "tool_call", Ts: nowStr, ToolName: "run_command", Args: `{"CommandLine":"go test ./internal/api/... -run TestParseFilter"}`},
		{ID: "tf_4", RunID: created.RunID, Kind: "tool_result", Ts: nowStr, ToolName: "run_command", Status: "error", Result: "FAIL: panic: index out of range [0] (exited with code 1)", DurationMS: 950},
	})
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/commands",
		`{"seq":1,"command":"go test ./internal/api/... -run TestParseFilter","exit_code":1,"started_at":"2026-11-25T02:00:00Z","duration_ms":950}`).Body.Close()
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/commands",
		`{"seq":2,"command":"curl -s http://127.0.0.1:8080/app/sessions?q=billing","exit_code":0,"started_at":"2026-11-25T02:00:05Z","duration_ms":210}`).Body.Close()
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/commands",
		`{"seq":3,"command":"go test ./internal/api/... -run TestParseFilter","exit_code":0,"started_at":"2026-11-25T02:00:12Z","duration_ms":1400}`).Body.Close()
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	// Trigger TestForge suite synthesis via POST /app/marketplace/testforge/sess_testforge_e2e/generate.
	genReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/marketplace/testforge/sess_testforge_e2e/generate", nil)
	genReq.AddCookie(stepCookie(testOwner))
	genReq.Header.Set("Origin", ts.URL)
	genRes, err := noRedir.Do(genReq)
	if err != nil {
		t.Fatal(err)
	}
	genRes.Body.Close()
	if genRes.StatusCode != http.StatusSeeOther {
		t.Fatalf("expected 303 on testforge generate, got %d", genRes.StatusCode)
	}

	// 6. Verify TestForge feed, subbar ("2 credits / suite"), settings page, raw spec downloads, and 8-section reader!
	feedRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/testforge", "", testOwner)
	feedHTML := readBody(t, feedRes)
	if feedRes.StatusCode != http.StatusOK || !strings.Contains(feedHTML, "2 credits / suite") || !strings.Contains(feedHTML, "Fix ParseFilter nil panic") {
		t.Fatalf("unexpected TestForge feed response (%d)", feedRes.StatusCode)
	}

	setRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/testforge/settings", "", testOwner)
	setHTML := readBody(t, setRes)
	if setRes.StatusCode != http.StatusOK || !strings.Contains(setHTML, "TestForge Plugin Settings") {
		t.Fatalf("unexpected TestForge settings page (%d)", setRes.StatusCode)
	}

	docRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/testforge/sess_testforge_e2e", "", testOwner)
	docHTML := readBody(t, docRes)
	if docRes.StatusCode != http.StatusOK {
		t.Fatalf("testforge doc status %d", docRes.StatusCode)
	}
	for _, want := range []string{
		"1. Coverage Readiness, Pillars &amp; Suite Simulator",
		"Interactive Suite Commit Simulator",
		"2. Runnable E2E Suite (Playwright &amp; Cypress)",
		"@playwright/test",
		"cy.visit(",
		"3. Targeted Unit &amp; Edge-Case Suite",
		"filter_parser",
		"4. Mid-Session Failures → Regression Matrix",
		"5. Visual UI State Flows &amp; Derived Assertions",
		"6. Session-to-Suite Synthesis Diagram",
		`class="testforge-diagram-svg"`,
		"7. Verification Command Audit",
		"8. Mutated File &amp; Run Coverage Matrix",
	} {
		if !strings.Contains(docHTML, want) {
			t.Fatalf("TestForge reader HTML missing %q", want)
		}
	}

	pwRawRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/testforge/sess_testforge_e2e.spec.ts", "", testOwner)
	pwRaw := readBody(t, pwRawRes)
	if pwRawRes.StatusCode != http.StatusOK || !strings.Contains(pwRaw, "@playwright/test") {
		t.Fatalf("expected raw Playwright spec download, got %d", pwRawRes.StatusCode)
	}

	cyRawRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/testforge/sess_testforge_e2e.cy.ts", "", testOwner)
	cyRaw := readBody(t, cyRawRes)
	if cyRawRes.StatusCode != http.StatusOK || !strings.Contains(cyRaw, "cy.visit(") {
		t.Fatalf("expected raw Cypress spec download, got %d", cyRawRes.StatusCode)
	}

	// Verify /app/sessions and /app/runs render inline TestForge score badges!
	sessRes := sessionReq(t, http.MethodGet, ts.URL+"/app/sessions", "", testOwner)
	sessHTML := readBody(t, sessRes)
	if !strings.Contains(sessHTML, `/app/marketplace/testforge/sess_testforge_e2e`) || !strings.Contains(sessHTML, "🧪 TestForge") {
		t.Fatalf("expected inline TestForge badge on /app/sessions")
	}

	runsRes := sessionReq(t, http.MethodGet, ts.URL+"/app/runs", "", testOwner)
	runsHTML := readBody(t, runsRes)
	if !strings.Contains(runsHTML, `/app/marketplace/testforge/sess_testforge_e2e`) || !strings.Contains(runsHTML, "🧪 TestForge") {
		t.Fatalf("expected inline TestForge badge on /app/runs")
	}

	// 7. Verify private access isolation & public /f/{share_id} sharing!
	memRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/testforge/sess_testforge_e2e", "", testMember)
	memRes.Body.Close()
	if memRes.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for private TestForge suite accessed by teammate, got %d", memRes.StatusCode)
	}

	patchReq, _ := http.NewRequest(http.MethodPatch, ts.URL+"/app/marketplace/testforge/sess_testforge_e2e", strings.NewReader(`{"visibility":"public","discoverability":"org"}`))
	patchReq.AddCookie(stepCookie(testOwner))
	patchReq.Header.Set("Origin", ts.URL)
	patchReq.Header.Set("Content-Type", "application/json")
	patchRes, err := http.DefaultClient.Do(patchReq)
	if err != nil {
		t.Fatal(err)
	}
	var patchOut struct {
		ShareID  string `json:"share_id"`
		ShareURL string `json:"share_url"`
	}
	_ = json.NewDecoder(patchRes.Body).Decode(&patchOut)
	patchRes.Body.Close()
	if patchRes.StatusCode != http.StatusOK || patchOut.ShareID == "" || !strings.Contains(patchOut.ShareURL, "/f/") {
		t.Fatalf("expected /f/{share_id} on PATCH public, got status=%d out=%+v", patchRes.StatusCode, patchOut)
	}

	// Anonymous viewer can open /f/{share_id}, /f/{share_id}.md, and /f/{share_id}.json!
	anonRes, err := http.Get(ts.URL + "/f/" + patchOut.ShareID)
	if err != nil {
		t.Fatal(err)
	}
	anonBody := readBody(t, anonRes)
	if anonRes.StatusCode != http.StatusOK || !strings.Contains(anonBody, "23step TestForge Suite") {
		t.Fatalf("expected 200 on public /f/{share_id}, got %d", anonRes.StatusCode)
	}
	mdRes, err := http.Get(ts.URL + "/f/" + patchOut.ShareID + ".md")
	if err != nil {
		t.Fatal(err)
	}
	mdBody := readBody(t, mdRes)
	if mdRes.StatusCode != http.StatusOK || !strings.Contains(mdBody, "# TestForge Test Suite:") {
		t.Fatalf("expected Markdown export on /f/{share_id}.md, got %d", mdRes.StatusCode)
	}

	// 8. Disable TestForge -> base Pro plan remains untouched!
	unsubReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/marketplace/plugins/testforge/unsubscribe", nil)
	unsubReq.AddCookie(stepCookie(testOwner))
	unsubReq.Header.Set("Origin", ts.URL)
	unsubRes, err := noRedir.Do(unsubReq)
	if err != nil {
		t.Fatal(err)
	}
	unsubRes.Body.Close()

	orgAfter, _ := srv.accounts.Org(ctx, pOwner.OrgID)
	if orgAfter.Plan != "pro" || orgAfter.PlanStatus != "active" || orgAfter.StripeSub != "sub_base_pro" {
		t.Fatalf("plugin disable corrupted base Pro plan: %+v", orgAfter)
	}
}

func TestMarketplaceTestForgeBrowserE2E(t *testing.T) {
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

	ctx := context.Background()
	pOwner, _ := srv.accounts.PrincipalForEmail(ctx, testOwner)

	// Seed a realistic 2-run bugfix + verification session.
	r1Res := mpBearerReq(t, http.MethodPost, ts.URL+"/runs",
		`{"run_name":"Fix Checkout Coupon Rounding & Verify UI","session_id":"sess_browser_tf","prompt":"Fix off-by-one cent rounding in ApplyCoupon and verify /app/account","git_repo":"23Step.com","git_branch":"fix/coupon-rounding","screen_w":1280,"screen_h":800,"scale":1}`)
	var r1 contract.CreateRunResponse
	_ = json.NewDecoder(r1Res.Body).Decode(&r1)
	r1Res.Body.Close()

	_ = srv.accounts.InsertTraceEvents(ctx, pOwner, []tenant.TraceEvent{
		{ID: "btf_1", RunID: r1.RunID, Kind: "tool_call", Ts: "2026-11-25T03:00:02Z", ToolName: "edit_file", Args: `{"Path":"web-app/internal/billing/coupon.go","Target":"func ApplyCoupon(cents int)","Replacement":"func ApplyCoupon(cents int) int"}`},
		{ID: "btf_2", RunID: r1.RunID, Kind: "tool_call", Ts: "2026-11-25T03:00:10Z", ToolName: "run_command", Args: `{"CommandLine":"go test ./internal/billing/... -run TestApplyCoupon"}`},
		{ID: "btf_3", RunID: r1.RunID, Kind: "tool_result", Ts: "2026-11-25T03:00:11Z", ToolName: "run_command", Status: "error", Result: "FAIL: expected 1999, got 2000 (exited with code 1)", DurationMS: 800},
	})
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+r1.RunID+"/commands",
		`{"seq":1,"command":"go test ./internal/billing/... -run TestApplyCoupon","exit_code":1,"started_at":"2026-11-25T03:00:10Z","duration_ms":800}`).Body.Close()
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+r1.RunID+"/commands",
		`{"seq":2,"command":"curl -s http://127.0.0.1:8080/app/account","exit_code":0,"started_at":"2026-11-25T03:00:20Z","duration_ms":150}`).Body.Close()
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+r1.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	r2Res := mpBearerReq(t, http.MethodPost, ts.URL+"/runs",
		`{"run_name":"Verify rounding boundary tests pass","session_id":"sess_browser_tf","previous_run_id":"`+r1.RunID+`","prompt":"Fix half-up rounding and re-run billing tests","git_repo":"23Step.com","git_branch":"fix/coupon-rounding","screen_w":1280,"screen_h":800,"scale":1}`)
	var r2 contract.CreateRunResponse
	_ = json.NewDecoder(r2Res.Body).Decode(&r2)
	r2Res.Body.Close()
	_ = srv.accounts.InsertTraceEvents(ctx, pOwner, []tenant.TraceEvent{
		{ID: "btf_4", RunID: r2.RunID, Kind: "tool_call", Ts: "2026-11-25T03:01:05Z", ToolName: "edit_file", Args: `{"Path":"web-app/internal/billing/coupon.go","Target":"cents / 100","Replacement":"(cents + 50) / 100"}`},
	})
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+r2.RunID+"/commands",
		`{"seq":1,"command":"go test ./internal/billing/... -run TestApplyCoupon","exit_code":0,"started_at":"2026-11-25T03:01:15Z","duration_ms":1100}`).Body.Close()
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+r2.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	// Launch headless Chrome over loopback CDP (per AGENTS.md so 23step captures live frames).
	port, _, logBuf := launchChrome(t)
	ws := waitPage(t, port, logBuf)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	setChromeWindow(t, port, ws, 1400, 940)

	// 1. Open Marketplace Catalog and expand LastLook consolidated review suite detail panel.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/marketplace/catalog"})
	time.Sleep(1100 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.querySelector('[data-plugin-tile="testforge"]')`)
	evalJS(t, ws, `document.querySelector('[data-plugin-tile="testforge"] [data-open-plugin-detail="testforge"]').click()`)
	waitJS(t, ws, `document.getElementById('plugin-testforge').classList.contains('is-open')`)
	time.Sleep(900 * time.Millisecond)
	saveShot(t, ws, "marketplace-testforge-catalog.png")

	// 2. Activate TestForge deep view -> lands on /app/marketplace/testforge.
	_, _ = srv.accounts.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
		OrgID: pOwner.OrgID, PluginID: tenant.PluginTestForge, Status: "active", Enabled: true,
		TriggerMode: tenant.TriggerModeSmartAuto, IncludedMonthlyDocs: 150, SubscribedByEmail: testOwner,
	})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/marketplace/testforge"})
	time.Sleep(1100 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `window.location.pathname.indexOf("/app/marketplace/testforge") === 0`)
	saveShot(t, ws, "marketplace-testforge-feed.png")

	// 3. Open or trigger the TestForge suite for sess_browser_tf.
	if hasSuite := evalJS(t, ws, `!!document.querySelector('a[href="/app/marketplace/testforge/sess_browser_tf"]')`); hasSuite != "true" {
		evalJS(t, ws, `(function(){ var btn = document.querySelector('.testforge-trigger-btn'); if (btn) btn.click(); })()`)
		time.Sleep(1200 * time.Millisecond)
		ws = waitPage(t, port, logBuf)
	} else {
		cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/marketplace/testforge/sess_browser_tf"})
		time.Sleep(1100 * time.Millisecond)
		ws = waitPage(t, port, logBuf)
	}
	waitJS(t, ws, `!!document.querySelector('[data-tf-sim]') && !!document.querySelector('#sec-diagram .testforge-diagram-svg')`)

	// Verify live Playwright <-> Cypress switcher updates visible spec panes!
	evalJS(t, ws, `document.querySelector('[data-tf-fw-btn="cypress"]').click()`)
	waitJS(t, ws, `!document.querySelector('[data-tf-fw-pane="cypress"]').hidden && document.querySelector('[data-tf-fw-pane="playwright"]').hidden`)
	time.Sleep(900 * time.Millisecond)
	saveShot(t, ws, "marketplace-testforge-cypress.png")

	// Switch back to Playwright and verify Interactive Suite Commit Simulator recalculates score!
	evalJS(t, ws, `document.querySelector('[data-tf-fw-btn="playwright"]').click()`)
	initialScoreText := evalJS(t, ws, `document.querySelector('[data-sim-score]').textContent.trim()`)
	evalJS(t, ws, `(function(){
		document.querySelectorAll('[data-tf-sim-check]').forEach(function(cb){
			cb.checked = false;
			cb.dispatchEvent(new Event('change', {bubbles: true}));
		});
	})()`)
	uncheckedScoreText := evalJS(t, ws, `document.querySelector('[data-sim-score]').textContent.trim()`)
	if initialScoreText == uncheckedScoreText {
		t.Fatalf("expected TestForge Simulator score to change when unchecking suite layers (%q vs %q)", initialScoreText, uncheckedScoreText)
	}
	evalJS(t, ws, `(function(){
		document.querySelectorAll('[data-tf-sim-check]').forEach(function(cb){
			cb.checked = true;
			cb.dispatchEvent(new Event('change', {bubbles: true}));
		});
	})()`)
	time.Sleep(900 * time.Millisecond)
	saveShot(t, ws, "marketplace-testforge-reader.png")

	// 4. Visit /app/sessions and verify inline TestForge score badge renders alongside session!
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/sessions"})
	time.Sleep(1100 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.querySelector('[data-testforge-box="sess_browser_tf"] [data-testforge-link]')`)
	saveShot(t, ws, "sessions-testforge-badge.png")
}
