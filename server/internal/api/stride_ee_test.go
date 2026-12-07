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

func TestMarketplaceStrideCheckoutSynthesisSharingAndIsolation(t *testing.T) {
	stripeMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/checkout/sessions":
			if r.Form.Get("metadata[kind]") != "plugin" || r.Form.Get("metadata[plugin_id]") != "stride" {
				t.Errorf("expected stride plugin metadata on checkout, got %v", r.Form)
			}
			_, _ = w.Write([]byte(`{"url":"https://checkout.stripe.com/c/pay/cs_stride_123"}`))
		case "/v1/subscriptions/sub_stride_addon":
			cae := r.Form.Get("cancel_at_period_end") == "true"
			_, _ = fmt.Fprintf(w, `{"id":"sub_stride_addon","status":"active","cancel_at_period_end":%v,"current_period_end":1893456000}`, cae)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer stripeMock.Close()

	webhookSecret := "whsec_test_stride_mp"
	srv, err := New(Config{
		Token:                testToken,
		MediaKey:             testMediaKey,
		Storage:              "local",
		LocalDir:             t.TempDir(),
		OwnerEmail:           testOwner,
		Team:                 testMember,
		StripeSecret:         "sk_test_stride",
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
	if err := srv.accounts.SetPlan(ctx, pOwner.OrgID, "pro", "active", "cus_stride_org", "sub_base_pro"); err != nil {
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
	for _, leak := range []string{"Vertex AI", "Kafka", "Temporal", "step23.plugin.stride.v1", "step23-marketplace-v1"} {
		if strings.Contains(catHTML, leak) {
			t.Fatalf("catalog HTML leaked %q", leak)
		}
	}

	// 2. Unsubscribed org hitting /app/marketplace/stride redirects to catalog.
	noRedir := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	reqUnsub, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/marketplace/stride", nil)
	reqUnsub.AddCookie(stepCookie(testOwner))
	resUnsub, err := noRedir.Do(reqUnsub)
	if err != nil {
		t.Fatal(err)
	}
	resUnsub.Body.Close()
	if resUnsub.StatusCode != http.StatusFound || resUnsub.Header.Get("Location") != "/app/marketplace/catalog" {
		t.Fatalf("expected redirect to catalog when unsubscribed, got %d %s", resUnsub.StatusCode, resUnsub.Header.Get("Location"))
	}

	// 3. Enable Stride in 1 click (included in plan via shared AI credits).
	reqSub, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/marketplace/plugins/stride/subscribe", nil)
	reqSub.AddCookie(stepCookie(testOwner))
	reqSub.Header.Set("Origin", ts.URL)
	resSub, err := noRedir.Do(reqSub)
	if err != nil {
		t.Fatal(err)
	}
	resSub.Body.Close()
	if resSub.StatusCode != http.StatusSeeOther || resSub.Header.Get("Location") != "/app/marketplace/stride?sub=enabled" {
		t.Fatalf("expected 303 to /app/marketplace/stride?sub=enabled, got %d %s", resSub.StatusCode, resSub.Header.Get("Location"))
	}

	// 5. Create & finalize a multi-step session with piecewise reads, micro-edits, and exit 127 error.
	cRes := mpBearerReq(t, http.MethodPost, ts.URL+"/runs",
		`{"run_name":"Optimize widget toggle","session_id":"sess_stride_e2e","prompt":"Add progress bar opt-in toggle","git_repo":"23Step.com","git_branch":"main","screen_w":1280,"screen_h":800,"scale":1}`)
	var created contract.CreateRunResponse
	_ = json.NewDecoder(cRes.Body).Decode(&created)
	cRes.Body.Close()

	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	_ = srv.accounts.InsertTraceEvents(ctx, pOwner, []tenant.TraceEvent{
		{ID: "st_1", RunID: created.RunID, Kind: "tool_call", Ts: nowStr, ToolName: "run_command", Args: `{"CommandLine":"rg showProgressBar desktop/"}`},
		{ID: "st_2", RunID: created.RunID, Kind: "tool_result", Ts: nowStr, ToolName: "run_command", Status: "error", Result: "command not found: rg (exited with code 127)", DurationMS: 900},
		{ID: "st_3", RunID: created.RunID, Kind: "tool_call", Ts: nowStr, ToolName: "read_file", Args: `{"Path":"desktop/src/overlay-preload.ts","StartLine":1,"EndLine":100}`},
		{ID: "st_4", RunID: created.RunID, Kind: "tool_call", Ts: nowStr, ToolName: "read_file", Args: `{"Path":"desktop/src/overlay-preload.ts","StartLine":101,"EndLine":200}`},
		{ID: "st_5", RunID: created.RunID, Kind: "tool_call", Ts: nowStr, ToolName: "read_file", Args: `{"Path":"desktop/src/overlay-preload.ts","StartLine":201,"EndLine":300}`},
		{ID: "st_6", RunID: created.RunID, Kind: "tool_call", Ts: nowStr, ToolName: "edit_file", Args: `{"Path":"desktop/src/overlay-preload.ts","Target":"a","Replacement":"b"}`},
		{ID: "st_7", RunID: created.RunID, Kind: "tool_call", Ts: nowStr, ToolName: "edit_file", Args: `{"Path":"desktop/src/overlay-preload.ts","Target":"b","Replacement":"c"}`},
		{ID: "st_8", RunID: created.RunID, Kind: "tool_call", Ts: nowStr, ToolName: "edit_file", Args: `{"Path":"desktop/src/overlay-preload.ts","Target":"c","Replacement":"d"}`},
	})
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/commands",
		`{"seq":1,"command":"rg showProgressBar desktop/","exit_code":127,"started_at":"2026-11-25T01:00:00Z","duration_ms":900}`).Body.Close()
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	// Trigger Stride audit via POST /app/marketplace/stride/sess_stride_e2e/generate.
	genReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/marketplace/stride/sess_stride_e2e/generate", nil)
	genReq.AddCookie(stepCookie(testOwner))
	genReq.Header.Set("Origin", ts.URL)
	genRes, err := noRedir.Do(genReq)
	if err != nil {
		t.Fatal(err)
	}
	genRes.Body.Close()
	if genRes.StatusCode != http.StatusSeeOther {
		t.Fatalf("expected 303 on stride generate, got %d", genRes.StatusCode)
	}

	// 6. Verify Stride feed, subbar ("1 credit / audit"), settings page, and 8-section interactive reader!
	feedRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/stride", "", testOwner)
	feedHTML := readBody(t, feedRes)
	if feedRes.StatusCode != http.StatusOK || !strings.Contains(feedHTML, "1 credit / audit") || !strings.Contains(feedHTML, "Optimize widget toggle") {
		t.Fatalf("unexpected Stride feed response (%d)", feedRes.StatusCode)
	}

	setRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/stride/settings", "", testOwner)
	setHTML := readBody(t, setRes)
	if setRes.StatusCode != http.StatusOK || !strings.Contains(setHTML, "Stride Plugin Settings") {
		t.Fatalf("unexpected Stride settings page (%d)", setRes.StatusCode)
	}

	docRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/stride/sess_stride_e2e", "", testOwner)
	docHTML := readBody(t, docRes)
	if docRes.StatusCode != http.StatusOK {
		t.Fatalf("stride doc status %d", docRes.StatusCode)
	}
	for _, want := range []string{
		"1. Score, Time Budget &amp; What-If Simulator",
		"Interactive What-If Shorter-Path Simulator",
		"2. Anti-Patterns &amp; Avoidable Loops",
		"3. File Churn Heatmap",
		"desktop/src/overlay-preload.ts",
		"4. Trajectory vs Shorter Path",
		`class="stride-diagram-svg"`,
		"5. Error &amp; Truncation Forensic Audit",
		"6. Copy-Ready AGENTS.md Rules",
		"7. Single-Pass Prompt Playbook",
		"8. Run Efficiency Matrix",
	} {
		if !strings.Contains(docHTML, want) {
			t.Fatalf("Stride reader HTML missing %q", want)
		}
	}

	// Verify /app/sessions renders the inline Stride score badge!
	sessRes := sessionReq(t, http.MethodGet, ts.URL+"/app/sessions", "", testOwner)
	sessHTML := readBody(t, sessRes)
	if !strings.Contains(sessHTML, `/app/marketplace/stride/sess_stride_e2e`) || !strings.Contains(sessHTML, "⚡ Stride") {
		t.Fatalf("expected inline Stride badge on /app/sessions")
	}

	// 7. Verify private access isolation & public /e/{share_id} sharing!
	memRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/stride/sess_stride_e2e", "", testMember)
	memRes.Body.Close()
	if memRes.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for private Stride audit accessed by teammate, got %d", memRes.StatusCode)
	}

	patchReq, _ := http.NewRequest(http.MethodPatch, ts.URL+"/app/marketplace/stride/sess_stride_e2e", strings.NewReader(`{"visibility":"public","discoverability":"org"}`))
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
	if patchRes.StatusCode != http.StatusOK || patchOut.ShareID == "" || !strings.Contains(patchOut.ShareURL, "/e/") {
		t.Fatalf("expected /e/{share_id} on PATCH public, got status=%d out=%+v", patchRes.StatusCode, patchOut)
	}

	// Anonymous viewer can open /e/{share_id} and /e/{share_id}.md!
	anonRes, err := http.Get(ts.URL + "/e/" + patchOut.ShareID)
	if err != nil {
		t.Fatal(err)
	}
	anonBody := readBody(t, anonRes)
	if anonRes.StatusCode != http.StatusOK || !strings.Contains(anonBody, "23step Stride Audit") {
		t.Fatalf("expected 200 on public /e/{share_id}, got %d", anonRes.StatusCode)
	}
	mdRes, err := http.Get(ts.URL + "/e/" + patchOut.ShareID + ".md")
	if err != nil {
		t.Fatal(err)
	}
	mdBody := readBody(t, mdRes)
	if mdRes.StatusCode != http.StatusOK || !strings.Contains(mdBody, "# Stride Efficiency Audit:") {
		t.Fatalf("expected Markdown export on /e/{share_id}.md, got %d", mdRes.StatusCode)
	}

	// 8. Disable Stride -> base Pro plan remains untouched!
	unsubReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/marketplace/plugins/stride/unsubscribe", nil)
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

func TestMarketplaceStrideBrowserE2E(t *testing.T) {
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

	// Seed a realistic 2-run session with piecewise file reads, micro-edits, and an rg exit 127 error.
	r1Res := mpBearerReq(t, http.MethodPost, ts.URL+"/runs",
		`{"run_name":"Live Widget Progress Bar Opt-In","session_id":"sess_browser_stride","prompt":"Make the live widget progress bar opt-in in desktop and web settings","git_repo":"23Step.com","git_branch":"main","screen_w":1280,"screen_h":800,"scale":1}`)
	var r1 contract.CreateRunResponse
	_ = json.NewDecoder(r1Res.Body).Decode(&r1)
	r1Res.Body.Close()

	_ = srv.accounts.InsertTraceEvents(ctx, pOwner, []tenant.TraceEvent{
		{ID: "bs_1", RunID: r1.RunID, Kind: "tool_call", Ts: "2026-11-25T01:00:02Z", ToolName: "run_command", Args: `{"CommandLine":"rg showProgressBar desktop/"}`},
		{ID: "bs_2", RunID: r1.RunID, Kind: "tool_result", Ts: "2026-11-25T01:00:03Z", ToolName: "run_command", Status: "error", Result: "zsh:1: command not found: rg (exited with code 127)", DurationMS: 1100},
		{ID: "bs_3", RunID: r1.RunID, Kind: "tool_call", Ts: "2026-11-25T01:00:10Z", ToolName: "read_file", Args: `{"Path":"desktop/src/overlay-preload.ts","StartLine":1,"EndLine":120}`},
		{ID: "bs_4", RunID: r1.RunID, Kind: "tool_call", Ts: "2026-11-25T01:00:15Z", ToolName: "read_file", Args: `{"Path":"desktop/src/overlay-preload.ts","StartLine":121,"EndLine":240}`},
		{ID: "bs_5", RunID: r1.RunID, Kind: "tool_call", Ts: "2026-11-25T01:00:20Z", ToolName: "read_file", Args: `{"Path":"desktop/src/overlay-preload.ts","StartLine":241,"EndLine":360}`},
		{ID: "bs_6", RunID: r1.RunID, Kind: "tool_call", Ts: "2026-11-25T01:00:25Z", ToolName: "read_file", Args: `{"Path":"desktop/src/overlay-preload.ts","StartLine":361,"EndLine":480}`},
		{ID: "bs_7", RunID: r1.RunID, Kind: "tool_call", Ts: "2026-11-25T01:00:40Z", ToolName: "edit_file", Args: `{"Path":"desktop/src/overlay-preload.ts","Target":"showProgressBar: true","Replacement":"showProgressBar: false"}`},
		{ID: "bs_8", RunID: r1.RunID, Kind: "tool_call", Ts: "2026-11-25T01:00:55Z", ToolName: "edit_file", Args: `{"Path":"desktop/src/overlay-preload.ts","Target":"bar.hidden = false","Replacement":"bar.hidden = !prefs.showProgressBar"}`},
		{ID: "bs_9", RunID: r1.RunID, Kind: "tool_call", Ts: "2026-11-25T01:01:10Z", ToolName: "edit_file", Args: `{"Path":"desktop/src/overlay-preload.ts","Target":"sync()","Replacement":"syncProgressVisibility()"}`},
	})
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+r1.RunID+"/commands",
		`{"seq":1,"command":"rg showProgressBar desktop/","exit_code":127,"started_at":"2026-11-25T01:00:02Z","duration_ms":1100}`).Body.Close()
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+r1.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	r2Res := mpBearerReq(t, http.MethodPost, ts.URL+"/runs",
		`{"run_name":"Hide progress bar in compact pill","session_id":"sess_browser_stride","previous_run_id":"`+r1.RunID+`","prompt":"Also hide the progress bar when the compact dock pill is collapsed","git_repo":"23Step.com","git_branch":"main","screen_w":1280,"screen_h":800,"scale":1}`)
	var r2 contract.CreateRunResponse
	_ = json.NewDecoder(r2Res.Body).Decode(&r2)
	r2Res.Body.Close()
	_ = srv.accounts.InsertTraceEvents(ctx, pOwner, []tenant.TraceEvent{
		{ID: "bs_10", RunID: r2.RunID, Kind: "tool_call", Ts: "2026-11-25T01:03:10Z", ToolName: "edit_file", Args: `{"Path":"desktop/src/overlay-preload.ts","Target":"syncProgressVisibility()","Replacement":"syncProgressVisibility(collapsed)"}`},
	})
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+r2.RunID+"/commands",
		`{"seq":1,"command":"npm test","exit_code":0,"started_at":"2026-11-25T01:04:00Z","duration_ms":1800}`).Body.Close()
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
	waitJS(t, ws, `!!document.querySelector('[data-plugin-tile="stride"]')`)
	evalJS(t, ws, `document.querySelector('[data-plugin-tile="stride"] [data-open-plugin-detail="stride"]').click()`)
	waitJS(t, ws, `document.getElementById('plugin-stride').classList.contains('is-open')`)
	time.Sleep(900 * time.Millisecond)
	saveShot(t, ws, "marketplace-stride-catalog.png")

	// 2. Activate Stride deep view -> lands on /app/marketplace/stride.
	_, _ = srv.accounts.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
		OrgID: pOwner.OrgID, PluginID: tenant.PluginStride, Status: "active", Enabled: true,
		TriggerMode: tenant.TriggerModeSmartAuto, IncludedMonthlyDocs: 150, SubscribedByEmail: testOwner,
	})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/marketplace/stride"})
	time.Sleep(1100 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `window.location.pathname.indexOf("/app/marketplace/stride") === 0`)
	saveShot(t, ws, "marketplace-stride-feed.png")

	// 3. Open or trigger the Stride audit for sess_browser_stride.
	if hasAudit := evalJS(t, ws, `!!document.querySelector('a[href="/app/marketplace/stride/sess_browser_stride"]')`); hasAudit != "true" {
		evalJS(t, ws, `(function(){ var btn = document.querySelector('.stride-trigger-btn'); if (btn) btn.click(); })()`)
		time.Sleep(1200 * time.Millisecond)
		ws = waitPage(t, port, logBuf)
	} else {
		cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/marketplace/stride/sess_browser_stride"})
		time.Sleep(1100 * time.Millisecond)
		ws = waitPage(t, port, logBuf)
	}
	waitJS(t, ws, `!!document.querySelector('[data-stride-sim]') && !!document.querySelector('#sec-diagram .stride-diagram-svg')`)

	// Verify live What-If Simulator recalculates projected score when toggling checkboxes!
	initialScoreText := evalJS(t, ws, `document.querySelector('[data-sim-proj-score]').textContent.trim()`)
	evalJS(t, ws, `(function(){
		document.querySelectorAll('[data-sim-check]').forEach(function(cb){
			cb.checked = false;
			cb.dispatchEvent(new Event('change', {bubbles: true}));
		});
	})()`)
	uncheckedScoreText := evalJS(t, ws, `document.querySelector('[data-sim-proj-score]').textContent.trim()`)
	if initialScoreText == uncheckedScoreText {
		t.Fatalf("expected What-If Simulator projected score to change when toggling optimizations (%q vs %q)", initialScoreText, uncheckedScoreText)
	}
	// Re-enable all simulator toggles including single-pass prompt!
	evalJS(t, ws, `(function(){
		document.querySelectorAll('[data-sim-check]').forEach(function(cb){
			cb.checked = true;
			cb.dispatchEvent(new Event('change', {bubbles: true}));
		});
	})()`)
	time.Sleep(900 * time.Millisecond)
	saveShot(t, ws, "marketplace-stride-reader.png")

	// Click High-Churn Hotspot pill to smooth-scroll & highlight Section 3 row.
	evalJS(t, ws, `(function(){ var p = document.querySelector('[data-jump-churn-file]'); if (p) p.click(); })()`)
	waitJS(t, ws, `!!document.querySelector('.stride-churn-table tr.is-highlighted')`)
	time.Sleep(900 * time.Millisecond)
	saveShot(t, ws, "marketplace-stride-churn.png")

	// 4. Visit /app/sessions and verify inline Stride score badge renders alongside session!
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/sessions"})
	time.Sleep(1100 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.querySelector('[data-stride-box="sess_browser_stride"] [data-stride-link]')`)
	saveShot(t, ws, "sessions-stride-badge.png")
}
