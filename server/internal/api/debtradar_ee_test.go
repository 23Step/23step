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

func TestMarketplaceDebtRadarCheckoutSynthesisSharingAndIsolation(t *testing.T) {
	stripeMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/checkout/sessions":
			if r.Form.Get("metadata[kind]") != "plugin" || r.Form.Get("metadata[plugin_id]") != "debtradar" {
				t.Errorf("expected debtradar plugin metadata on checkout, got %v", r.Form)
			}
			_, _ = w.Write([]byte(`{"url":"https://checkout.stripe.com/c/pay/cs_debtradar_123"}`))
		case "/v1/subscriptions/sub_debtradar_addon":
			cae := r.Form.Get("cancel_at_period_end") == "true"
			_, _ = fmt.Fprintf(w, `{"id":"sub_debtradar_addon","status":"active","cancel_at_period_end":%v,"current_period_end":1893456000}`, cae)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer stripeMock.Close()

	webhookSecret := "whsec_test_debtradar_mp"
	srv, err := New(Config{
		Token:                testToken,
		MediaKey:             testMediaKey,
		Storage:              "local",
		LocalDir:             t.TempDir(),
		OwnerEmail:           testOwner,
		Team:                 testMember,
		StripeSecret:         "sk_test_debtradar",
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
	if err := srv.accounts.SetPlan(ctx, pOwner.OrgID, "pro", "active", "cus_debtradar_org", "sub_base_pro"); err != nil {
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
		"0–100 Review Score",
		"Breaking &amp; Shortcut Guard",
	} {
		if !strings.Contains(catHTML, want) {
			t.Fatalf("catalog HTML missing %q", want)
		}
	}
	for _, leak := range []string{"Vertex AI", "Kafka", "Temporal", "step23.plugin.debtradar.v1", "step23-marketplace-v1"} {
		if strings.Contains(catHTML, leak) {
			t.Fatalf("catalog HTML leaked %q", leak)
		}
	}

	// 2. Unsubscribed org hitting /app/marketplace/debtradar redirects to catalog.
	noRedir := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	reqUnsub, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/marketplace/debtradar", nil)
	reqUnsub.AddCookie(stepCookie(testOwner))
	resUnsub, err := noRedir.Do(reqUnsub)
	if err != nil {
		t.Fatal(err)
	}
	resUnsub.Body.Close()
	if resUnsub.StatusCode != http.StatusFound || resUnsub.Header.Get("Location") != "/app/marketplace/catalog" {
		t.Fatalf("expected redirect to catalog when unsubscribed, got %d %s", resUnsub.StatusCode, resUnsub.Header.Get("Location"))
	}

	// 3. Enable DebtRadar in 1 click (included in plan via shared AI credits).
	reqSub, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/marketplace/plugins/debtradar/subscribe", nil)
	reqSub.AddCookie(stepCookie(testOwner))
	reqSub.Header.Set("Origin", ts.URL)
	resSub, err := noRedir.Do(reqSub)
	if err != nil {
		t.Fatal(err)
	}
	resSub.Body.Close()
	if resSub.StatusCode != http.StatusSeeOther || resSub.Header.Get("Location") != "/app/marketplace/debtradar?sub=enabled" {
		t.Fatalf("expected 303 to /app/marketplace/debtradar?sub=enabled, got %d %s", resSub.StatusCode, resSub.Header.Get("Location"))
	}

	// 5. Create & finalize a session containing an unlogged reasoning shortcut, linter suppression, swallowed error, and skipped test after failure.
	cRes := mpBearerReq(t, http.MethodPost, ts.URL+"/runs",
		`{"run_name":"Hotfix payment retry handler","session_id":"sess_debtradar_e2e","prompt":"Fix flaky payment webhook verification","git_repo":"23Step.com","git_branch":"fix/payment-webhook","screen_w":1280,"screen_h":800,"scale":1}`)
	var created contract.CreateRunResponse
	_ = json.NewDecoder(cRes.Body).Decode(&created)
	cRes.Body.Close()

	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	_ = srv.accounts.InsertTraceEvents(ctx, pOwner, []tenant.TraceEvent{
		{ID: "dr_1", RunID: created.RunID, Kind: "thought", Ts: nowStr, Text: "For now let's hardcode a temporary workaround that skips empty signature checks so we unblock staging."},
		{ID: "dr_2", RunID: created.RunID, Kind: "tool_call", Ts: nowStr, ToolName: "edit_file", Args: `{"Path":"internal/billing/webhook.go","Target":"if sig == \"\" {\n\treturn ErrBadSig\n}","Replacement":"//nolint:errcheck\nif sig == \"\" {\n\t_ = auditSink.Close()\n\treturn nil\n}"}`},
		{ID: "dr_3", RunID: created.RunID, Kind: "tool_call", Ts: nowStr, ToolName: "run_command", Args: `{"CommandLine":"go test ./internal/billing/..."}`},
		{ID: "dr_4", RunID: created.RunID, Kind: "tool_result", Ts: nowStr, ToolName: "run_command", Status: "error", Result: "FAIL TestEmptySigRejected (exited with code 1)"},
		{ID: "dr_5", RunID: created.RunID, Kind: "thought", Ts: nowStr, Text: "I'll skip the test for now to get the suite passing."},
		{ID: "dr_6", RunID: created.RunID, Kind: "tool_call", Ts: nowStr, ToolName: "edit_file", Args: `{"Path":"internal/billing/webhook_test.go","Target":"if err == nil {\n\tt.Fatal(\"expected error\")\n}","Replacement":"t.Skip(\"skipping temporarily\")"}`},
	})
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/commands",
		`{"seq":1,"command":"go test ./internal/billing/...","exit_code":1,"started_at":"2026-11-25T01:00:00Z","duration_ms":640}`).Body.Close()
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/commands",
		`{"seq":2,"command":"go test ./internal/billing/...","exit_code":0,"started_at":"2026-11-25T01:00:15Z","duration_ms":510}`).Body.Close()
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	// Trigger DebtRadar scan via POST /app/marketplace/debtradar/sess_debtradar_e2e/generate.
	genReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/marketplace/debtradar/sess_debtradar_e2e/generate", nil)
	genReq.AddCookie(stepCookie(testOwner))
	genReq.Header.Set("Origin", ts.URL)
	genRes, err := noRedir.Do(genReq)
	if err != nil {
		t.Fatal(err)
	}
	genRes.Body.Close()
	if genRes.StatusCode != http.StatusSeeOther {
		t.Fatalf("expected 303 on debtradar generate, got %d", genRes.StatusCode)
	}

	// 6. Verify DebtRadar feed ("1 credit / scan"), settings page, and 8-section interactive reader!
	feedRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/debtradar", "", testOwner)
	feedHTML := readBody(t, feedRes)
	if feedRes.StatusCode != http.StatusOK || !strings.Contains(feedHTML, "1 credit / scan") || !strings.Contains(feedHTML, "Hotfix payment retry handler") {
		t.Fatalf("unexpected DebtRadar feed response (%d)", feedRes.StatusCode)
	}

	setRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/debtradar/settings", "", testOwner)
	setHTML := readBody(t, setRes)
	if setRes.StatusCode != http.StatusOK || !strings.Contains(setHTML, "DebtRadar Plugin Settings") {
		t.Fatalf("unexpected DebtRadar settings page (%d)", setRes.StatusCode)
	}

	docRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/debtradar/sess_debtradar_e2e", "", testOwner)
	docHTML := readBody(t, docRes)
	if docRes.StatusCode != http.StatusOK {
		t.Fatalf("debtradar doc status %d", docRes.StatusCode)
	}
	for _, want := range []string{
		"1. Integrity Score, Pillars &amp; Pre-Merge Paydown Simulator",
		"Interactive Pre-Merge Debt Paydown Simulator",
		"2. Confessed Shortcuts &amp; Reasoning-vs-Diff Divergences",
		"SILENT — NO TODO IN CODE",
		"3. Test &amp; Assertion Integrity Guard",
		"Skipped Test",
		"4. Linter, Type &amp; Error-Handling Audit",
		"Swallowed Error",
		"5. Reasoning-to-Diff Shortcut Origin Map",
		`class="debtradar-diagram-svg"`,
		"6. Triaged Code Diffs &amp; Debt Hotspots",
		"internal/billing/webhook.go",
		"7. Pre-Merge Shortcut Checklist &amp; Follow-Up Tickets",
		"8. Run-by-Run Debt &amp; Verification Matrix",
	} {
		if !strings.Contains(docHTML, want) {
			t.Fatalf("DebtRadar reader HTML missing %q", want)
		}
	}

	// Verify /app/sessions and /app/runs render inline DebtRadar badges!
	sessRes := sessionReq(t, http.MethodGet, ts.URL+"/app/sessions", "", testOwner)
	sessHTML := readBody(t, sessRes)
	if !strings.Contains(sessHTML, `/app/marketplace/debtradar/sess_debtradar_e2e`) || !strings.Contains(sessHTML, "🎯 DebtRadar") {
		t.Fatalf("expected inline DebtRadar badge on /app/sessions")
	}
	runsRes := sessionReq(t, http.MethodGet, ts.URL+"/app/runs", "", testOwner)
	runsHTML := readBody(t, runsRes)
	if !strings.Contains(runsHTML, `/app/marketplace/debtradar/sess_debtradar_e2e`) || !strings.Contains(runsHTML, "🎯 DebtRadar") {
		t.Fatalf("expected inline DebtRadar badge on /app/runs")
	}

	// 7. Verify private access isolation & public /d/{share_id} sharing!
	memRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/debtradar/sess_debtradar_e2e", "", testMember)
	memRes.Body.Close()
	if memRes.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for private DebtRadar scan accessed by teammate, got %d", memRes.StatusCode)
	}

	patchReq, _ := http.NewRequest(http.MethodPatch, ts.URL+"/app/marketplace/debtradar/sess_debtradar_e2e", strings.NewReader(`{"visibility":"public","discoverability":"org"}`))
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
	if patchRes.StatusCode != http.StatusOK || patchOut.ShareID == "" || !strings.Contains(patchOut.ShareURL, "/d/") {
		t.Fatalf("expected /d/{share_id} on PATCH public, got status=%d out=%+v", patchRes.StatusCode, patchOut)
	}

	anonRes, err := http.Get(ts.URL + "/d/" + patchOut.ShareID)
	if err != nil {
		t.Fatal(err)
	}
	anonBody := readBody(t, anonRes)
	if anonRes.StatusCode != http.StatusOK || !strings.Contains(anonBody, "23step DebtRadar Scan") {
		t.Fatalf("expected 200 on public /d/{share_id}, got %d", anonRes.StatusCode)
	}
	mdRes, err := http.Get(ts.URL + "/d/" + patchOut.ShareID + ".md")
	if err != nil {
		t.Fatal(err)
	}
	mdBody := readBody(t, mdRes)
	if mdRes.StatusCode != http.StatusOK || !strings.Contains(mdBody, "# DebtRadar Pre-Merge Scan:") {
		t.Fatalf("expected Markdown export on /d/{share_id}.md, got %d", mdRes.StatusCode)
	}

	// 8. Disable DebtRadar -> base Pro plan remains untouched!
	unsubReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/marketplace/plugins/debtradar/unsubscribe", nil)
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

func TestMarketplaceDebtRadarBrowserE2E(t *testing.T) {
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

	r1Res := mpBearerReq(t, http.MethodPost, ts.URL+"/runs",
		`{"run_name":"Harden webhook idempotency","session_id":"sess_browser_debtradar","prompt":"Add webhook replay protection and unit tests","git_repo":"23Step.com","git_branch":"feat/webhook-guard","screen_w":1280,"screen_h":800,"scale":1}`)
	var r1 contract.CreateRunResponse
	_ = json.NewDecoder(r1Res.Body).Decode(&r1)
	r1Res.Body.Close()

	_ = srv.accounts.InsertTraceEvents(ctx, pOwner, []tenant.TraceEvent{
		{ID: "bdr_1", RunID: r1.RunID, Kind: "thought", Ts: "2026-11-25T02:00:02Z", Text: "For now let's hardcode a temporary workaround in replay_store.go without full TTL eviction so we finish quickly."},
		{ID: "bdr_2", RunID: r1.RunID, Kind: "tool_call", Ts: "2026-11-25T02:00:10Z", ToolName: "edit_file", Args: `{"Path":"internal/webhook/replay_store.go","Target":"return store.Check(id)","Replacement":"//nolint:errcheck\n_ = store.Flush()\nreturn nil"}`},
		{ID: "bdr_3", RunID: r1.RunID, Kind: "tool_call", Ts: "2026-11-25T02:00:25Z", ToolName: "edit_file", Args: `{"Path":"internal/webhook/replay_store_test.go","Target":"if err == nil {\n\tt.Fatal(\"want duplicate error\")\n}","Replacement":"t.Skip(\"skip duplicate replay test temporarily\")"}`},
	})
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+r1.RunID+"/commands",
		`{"seq":1,"command":"go test ./internal/webhook/...","exit_code":0,"started_at":"2026-11-25T02:00:40Z","duration_ms":520}`).Body.Close()
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+r1.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	// Launch headless Chrome over loopback CDP (per AGENTS.md so background 23step captures live frames).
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
	waitJS(t, ws, `!!document.querySelector('[data-plugin-tile="debtradar"]')`)
	evalJS(t, ws, `document.querySelector('[data-plugin-tile="debtradar"] [data-open-plugin-detail="debtradar"]').click()`)
	waitJS(t, ws, `document.getElementById('plugin-debtradar').classList.contains('is-open')`)
	time.Sleep(900 * time.Millisecond)
	saveShot(t, ws, "marketplace-debtradar-catalog.png")

	// 2. Activate DebtRadar deep view and navigate to /app/marketplace/debtradar.
	_, _ = srv.accounts.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
		OrgID: pOwner.OrgID, PluginID: tenant.PluginDebtRadar, Status: "active", Enabled: true,
		TriggerMode: tenant.TriggerModeSmartAuto, IncludedMonthlyDocs: 150, SubscribedByEmail: testOwner,
	})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/marketplace/debtradar"})
	time.Sleep(1100 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `window.location.pathname.indexOf("/app/marketplace/debtradar") === 0`)
	saveShot(t, ws, "marketplace-debtradar-feed.png")

	// 3. Open or trigger the DebtRadar scan for sess_browser_debtradar.
	if hasScan := evalJS(t, ws, `!!document.querySelector('a[href="/app/marketplace/debtradar/sess_browser_debtradar"]')`); hasScan != "true" {
		evalJS(t, ws, `(function(){ var btn = document.querySelector('.debtradar-trigger-btn'); if (btn) btn.click(); })()`)
		time.Sleep(1200 * time.Millisecond)
		ws = waitPage(t, port, logBuf)
	} else {
		cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/marketplace/debtradar/sess_browser_debtradar"})
		time.Sleep(1100 * time.Millisecond)
		ws = waitPage(t, port, logBuf)
	}
	waitJS(t, ws, `!!document.querySelector('[data-debtradar-sim]') && !!document.querySelector('#sec-diagram .debtradar-diagram-svg')`)

	// Verify live Pre-Merge Debt Paydown Simulator updates projected score when toggling checkboxes!
	initialScoreText := evalJS(t, ws, `document.querySelector('[data-dr-proj-score]').textContent.trim()`)
	evalJS(t, ws, `(function(){
		document.querySelectorAll('[data-dr-sim-check]').forEach(function(cb){
			cb.checked = false;
			cb.dispatchEvent(new Event('change', {bubbles: true}));
		});
	})()`)
	uncheckedScoreText := evalJS(t, ws, `document.querySelector('[data-dr-proj-score]').textContent.trim()`)
	if initialScoreText == uncheckedScoreText {
		t.Fatalf("expected Paydown Simulator projected score to change when toggling shortcuts (%q vs %q)", initialScoreText, uncheckedScoreText)
	}
	evalJS(t, ws, `(function(){
		document.querySelectorAll('[data-dr-sim-check]').forEach(function(cb){
			cb.checked = true;
			cb.dispatchEvent(new Event('change', {bubbles: true}));
		});
	})()`)
	time.Sleep(900 * time.Millisecond)
	saveShot(t, ws, "marketplace-debtradar-reader.png")

	// Click Debt Hotspot pill to smooth-scroll & highlight Section 6 row.
	evalJS(t, ws, `(function(){ var p = document.querySelector('[data-jump-debt-file]'); if (p) p.click(); })()`)
	waitJS(t, ws, `!!document.querySelector('#sec-hotspots tr.is-highlighted')`)
	time.Sleep(900 * time.Millisecond)
	saveShot(t, ws, "marketplace-debtradar-hotspots.png")

	// 4. Visit /app/sessions and verify inline DebtRadar score badge renders alongside session!
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/sessions"})
	time.Sleep(1100 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.querySelector('[data-debtradar-box="sess_browser_debtradar"] [data-debtradar-link]')`)
	saveShot(t, ws, "sessions-debtradar-badge.png")
}

func TestMarketplaceAllPluginFeedsFastLoadAndProjection(t *testing.T) {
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
	t.Cleanup(func() {
		time.Sleep(150 * time.Millisecond)
		_ = srv.Close()
	})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	ctx := context.Background()
	pOwner, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.SetPlan(ctx, pOwner.OrgID, "pro", "active", "cus_perf_org", "sub_perf_pro"); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.accounts.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
		OrgID:               pOwner.OrgID,
		PluginID:            tenant.PluginBundle,
		Status:              "active",
		Enabled:             true,
		TriggerMode:         tenant.TriggerModeSmartAuto,
		IncludedMonthlyDocs: 500,
		SubscribedByEmail:   testOwner,
	}); err != nil {
		t.Fatal(err)
	}

	bigPrompt := "Refactor marketplace query pipeline\n" + strings.Repeat("context line for large prompt payload\n", 600)
	for i := 0; i < 20; i++ {
		sid := fmt.Sprintf("sess_perf_cand_%02d", i)
		title := fmt.Sprintf("Candidate Perf Session %02d", i)
		body := fmt.Sprintf(`{"run_name":%q,"session_id":%q,"session_title":%q,"prompt":%q,"git_repo":"23Step.com","git_branch":"main","screen_w":1280,"screen_h":800,"scale":1}`,
			title, sid, title, bigPrompt)
		cRes := mpBearerReq(t, http.MethodPost, ts.URL+"/runs", body)
		var created contract.CreateRunResponse
		_ = json.NewDecoder(cRes.Body).Decode(&created)
		cRes.Body.Close()
		mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/commands",
			`{"seq":1,"command":"go test ./...","exit_code":0,"started_at":"2026-11-25T01:00:00Z","duration_ms":120}`).Body.Close()
		mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()
	}
	// Leave one active unfinalized background run (summary_synced = 0) to verify GET feeds do not trigger write-side summary syncs.
	bgRes := mpBearerReq(t, http.MethodPost, ts.URL+"/runs",
		`{"run_name":"Live background watcher","session_id":"sess_perf_live_bg","is_background":true,"prompt":"background watcher","screen_w":1280,"screen_h":800,"scale":1}`)
	bgRes.Body.Close()

	if err := srv.accounts.UpsertDebtRadarDocument(ctx, tenant.DebtRadarDocument{
		OrgID:           pOwner.OrgID,
		SessionID:       "sess_perf_dr_ready",
		SessionRevision: 1,
		Status:          tenant.DebtRadarStatusReady,
		Title:           "Fast DebtRadar Feed Verification",
		OwnerEmail:      testOwner,
		Visibility:      "org",
		Discoverability: "org",
		AccessSet:       true,
		GitRepo:         "23Step.com",
		GitBranch:       "perf/marketplace-fast-load",
		RunCount:        2,
		StepCount:       14,
		Score:           91,
		ShortcutCount:   1,
		PaydownMinutes:  10,
		Verdict:         "Clean to merge",
		HotspotsJSON:    `[{"file":"internal/api/debtradar_http.go","tier":"must-fix","shortcut_count":1,"summary":"removed sync scan"}]`,
		TLDR:            "Eliminated blocking multi-org scans on feed GET.",
		Markdown:        strings.Repeat("## Section\nDetailed body text.\n", 400) + "\nneedle_in_markdown_9941\n",
		ChecklistMD:     strings.Repeat("- [ ] Verify query plan\n", 200),
	}); err != nil {
		t.Fatal(err)
	}

	// Verify SummaryOnly omits large TOAST markdown/checklist columns while preserving feed metadata.
	sumDocs, err := srv.accounts.ListDebtRadarDocuments(ctx, pOwner, tenant.DebtRadarFilter{
		View:        "mine",
		SummaryOnly: true,
	})
	if err != nil || len(sumDocs) != 1 {
		t.Fatalf("SummaryOnly ListDebtRadarDocuments: len=%d err=%v", len(sumDocs), err)
	}
	if sumDocs[0].Markdown != "" || sumDocs[0].ChecklistMD != "" {
		t.Fatalf("expected SummaryOnly to omit Markdown and ChecklistMD blobs, got len(md)=%d len(cl)=%d", len(sumDocs[0].Markdown), len(sumDocs[0].ChecklistMD))
	}
	if sumDocs[0].Score != 91 || !strings.Contains(sumDocs[0].HotspotsJSON, "must-fix") {
		t.Fatalf("unexpected SummaryOnly metadata: %+v", sumDocs[0])
	}

	authors, err := srv.accounts.ListPluginDocumentAuthors(ctx, pOwner, tenant.PluginDebtRadar)
	if err != nil || len(authors) != 1 || authors[0] != strings.ToLower(testOwner) {
		t.Fatalf("ListPluginDocumentAuthors = %v, err=%v", authors, err)
	}

	// Verify full-text search still matches omitted Markdown column in SQL WHERE while returning fast HTML.
	qRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/debtradar?q=needle_in_markdown_9941", "", testOwner)
	qHTML := readBody(t, qRes)
	if qRes.StatusCode != http.StatusOK || !strings.Contains(qHTML, "Fast DebtRadar Feed Verification") {
		t.Fatalf("expected markdown search match on DebtRadar HTML feed, status=%d", qRes.StatusCode)
	}

	// Verify JSON API still returns full unprojected Markdown payload.
	jReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/marketplace/debtradar", nil)
	jReq.AddCookie(stepCookie(testOwner))
	jReq.Header.Set("Accept", "application/json")
	jRes, err := http.DefaultClient.Do(jReq)
	if err != nil {
		t.Fatal(err)
	}
	jBody := readBody(t, jRes)
	if jRes.StatusCode != http.StatusOK || !strings.Contains(jBody, "needle_in_markdown_9941") {
		t.Fatalf("expected JSON DebtRadar feed to include full markdown, status=%d", jRes.StatusCode)
	}

	// Verify all 11 Marketplace plugin workspaces + tabs render 200 OK with fast warm latency.
	feedPaths := []string{
		"/app/marketplace/catalog",
		"/app/marketplace/lastlook",
		"/app/marketplace/debtradar",
		"/app/marketplace/debtradar?view=org",
		"/app/marketplace/schemawatch",
		"/app/marketplace/stride",
		"/app/marketplace/testforge",
		"/app/marketplace/aegis",
		"/app/marketplace/attest",
		"/app/marketplace/shiplog",
		"/app/marketplace/shiplog?tab=window",
		"/app/marketplace/guidecraft",
		"/app/marketplace/lore",
		"/app/marketplace/lore?tab=syncs",
		"/app/marketplace/techradar",
		"/app/marketplace/techradar?tab=sweeps",
	}
	start := time.Now()
	for _, path := range feedPaths {
		res := sessionReq(t, http.MethodGet, ts.URL+path, "", testOwner)
		html := readBody(t, res)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("GET %s returned %d", path, res.StatusCode)
		}
		if path == "/app/marketplace/debtradar" {
			for _, want := range []string{"Fast DebtRadar Feed Verification", "Candidate Perf Session 19"} {
				if !strings.Contains(html, want) {
					t.Fatalf("GET %s missing %q", path, want)
				}
			}
		}
	}
	avg := time.Since(start) / time.Duration(len(feedPaths))
	if avg > 100*time.Millisecond {
		t.Fatalf("expected fast average plugin feed render (<100ms), got %s across %d routes", avg, len(feedPaths))
	}
}
