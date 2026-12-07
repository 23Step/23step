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

func TestTechRadarPluginSubscribeAccumulateMigrationsSonarAndSharing(t *testing.T) {
	stripeMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/checkout/sessions":
			if r.Form.Get("metadata[kind]") != "plugin" || r.Form.Get("metadata[plugin_id]") != "techradar" {
				t.Errorf("expected plugin_id=techradar on checkout, got %v", r.Form)
			}
			_, _ = w.Write([]byte(`{"url":"https://checkout.stripe.com/c/pay/cs_techradar_789"}`))
		case "/v1/subscriptions/sub_techradar_addon":
			cae := r.Form.Get("cancel_at_period_end") == "true"
			_, _ = fmt.Fprintf(w, `{"id":"sub_techradar_addon","status":"active","cancel_at_period_end":%v,"current_period_end":1893456000}`, cae)
		case "/v1/billing/meter_events":
			_, _ = w.Write([]byte(`{"identifier":"evt_tr_1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer stripeMock.Close()

	webhookSecret := "whsec_test_techradar_mp"
	srv, err := New(Config{
		Token:                testToken,
		MediaKey:             testMediaKey,
		Storage:              "local",
		LocalDir:             t.TempDir(),
		OwnerEmail:           testOwner,
		Team:                 testMember,
		StripeSecret:         "sk_test_techradar",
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
	if err := srv.accounts.SetPlan(ctx, pOwner.OrgID, "team", "active", "cus_tr_org", "sub_base_team"); err != nil {
		t.Fatal(err)
	}

	// 1. Catalog displays consolidated All-Access Suite Bundle and core suites.
	catRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/catalog", "", testOwner)
	catHTML := readBody(t, catRes)
	if catRes.StatusCode != http.StatusOK {
		t.Fatalf("catalog status %d", catRes.StatusCode)
	}
	for _, want := range []string{
		"TechRadar",
		"How AI credits work",
		"Enable all AI plugins",
		"Zero overages",
	} {
		if !strings.Contains(catHTML, want) {
			t.Fatalf("catalog HTML missing %q", want)
		}
	}

	// 2. Enable TechRadar in 1 click without touching base Team plan.
	noRedir := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	subReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/marketplace/plugins/techradar/subscribe", nil)
	subReq.AddCookie(stepCookie(testOwner))
	subReq.Header.Set("Origin", ts.URL)
	subRes, err := noRedir.Do(subReq)
	if err != nil {
		t.Fatal(err)
	}
	subRes.Body.Close()
	if subRes.StatusCode != http.StatusSeeOther || subRes.Header.Get("Location") != "/app/marketplace/techradar?sub=enabled" {
		t.Fatalf("expected 303 to /app/marketplace/techradar?sub=enabled, got %d %s", subRes.StatusCode, subRes.Header.Get("Location"))
	}

	// 3. Seed Session 1 (Prototyping Temporal in prototypes/) and Session 2 (Migrating from Apache Kafka to Temporal + Playwright tests).
	cRes1 := mpBearerReq(t, http.MethodPost, ts.URL+"/runs", `{"run_name":"Prototype Temporal","session_id":"sess_tr_proto","prompt":"Build a prototype exploring Temporal workflows","git_repo":"23Step/23Step.com","git_branch":"spike/temporal-poc","screen_w":1280,"screen_h":720,"scale":1}`)
	var created1 contract.CreateRunResponse
	_ = json.NewDecoder(cRes1.Body).Decode(&created1)
	cRes1.Body.Close()
	_ = srv.accounts.InsertTraceEvents(ctx, pOwner, []tenant.TraceEvent{
		{
			ID: "te_tr_1", RunID: created1.RunID, Kind: "tool_call", Ts: time.Now().UTC().Format(time.RFC3339Nano),
			ToolName: "write_file", Model: "gemini-4-carbon",
			Args: `{"Path":"prototypes/temporal-poc/main.go","Content":"package main\nimport \"go.temporal.io/sdk/client\"\nfunc main() {}"}`,
		},
	})
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created1.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	cRes2 := mpBearerReq(t, http.MethodPost, ts.URL+"/runs", `{"run_name":"Migrate Kafka to Temporal","session_id":"sess_tr_mig","prompt":"Migrate the broker from Apache Kafka to Temporal and verify with Playwright and Go tests","git_repo":"23Step/23Step.com","git_branch":"feat/temporal-cutover","screen_w":1280,"screen_h":720,"scale":1}`)
	var created2 contract.CreateRunResponse
	_ = json.NewDecoder(cRes2.Body).Decode(&created2)
	cRes2.Body.Close()
	_ = srv.accounts.InsertTraceEvents(ctx, pOwner, []tenant.TraceEvent{
		{
			ID: "te_tr_2", RunID: created2.RunID, Kind: "tool_call", Ts: time.Now().UTC().Format(time.RFC3339Nano),
			ToolName: "edit_file", Model: "gemini-4-carbon",
			Args: `{"Path":"web-app/go.mod","Target":"require github.com/twmb/franz-go v1.18.0","Replacement":"require go.temporal.io/sdk v1.29.0"}`,
		},
	})
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created2.RunID+"/commands",
		`{"seq":1,"command":"go test ./... && npx playwright test","exit_code":0,"started_at":"2026-11-25T09:00:02Z","duration_ms":420}`).Body.Close()
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created2.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	// Make both sessions Org-discoverable so they populate the shared company radar cleanly.
	_, _ = srv.accounts.SetSessionAccess(ctx, pOwner, "sess_tr_proto", contract.VisOrg, contract.DiscOrg, true, true)
	_, _ = srv.accounts.SetSessionAccess(ctx, pOwner, "sess_tr_mig", contract.VisOrg, contract.DiscOrg, true, true)

	for _, sid := range []string{"sess_tr_proto", "sess_tr_mig"} {
		genReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/marketplace/techradar/"+sid+"/generate", nil)
		genReq.AddCookie(stepCookie(testOwner))
		genReq.Header.Set("Origin", ts.URL)
		genRes, gerr := noRedir.Do(genReq)
		if gerr != nil {
			t.Fatal(gerr)
		}
		genRes.Body.Close()
		if genRes.StatusCode != http.StatusSeeOther {
			t.Fatalf("expected 303 from techradar generate (%s), got %d", sid, genRes.StatusCode)
		}
	}

	// 4. Verify Living Company Sonar Radar (/app/marketplace/techradar) renders 5 rings, blips, migration banner, and quota unit "sweeps".
	radarRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/techradar", "", testOwner)
	radarHTML := readBody(t, radarRes)
	if radarRes.StatusCode != http.StatusOK {
		t.Fatalf("techradar home status %d: %s", radarRes.StatusCode, radarHTML)
	}
	for _, want := range []string{
		`id="tr-sonar-svg"`,
		`ADOPTED`,
		`TESTING`,
		`PROTOTYPING`,
		`MIGRATING`,
		`HOLD`,
		`Temporal`,
		`Apache Kafka`,
		`Playwright`,
		`Active Technology Migrations Detected`,
		`sweeps`,
	} {
		if !strings.Contains(radarHTML, want) {
			t.Fatalf("techradar home HTML missing %q", want)
		}
	}

	// 5. Verify Session Sweeps tab (?tab=sweeps), .md export, PATCH visibility -> public, and anonymous /r/{share_id} access.
	sweepsRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/techradar?tab=sweeps", "", testOwner)
	sweepsHTML := readBody(t, sweepsRes)
	if sweepsRes.StatusCode != http.StatusOK || !strings.Contains(sweepsHTML, "Open Sonar Sweep") {
		t.Fatalf("sweeps tab failed: status=%d", sweepsRes.StatusCode)
	}

	mdRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/techradar/sess_tr_mig.md", "", testOwner)
	mdText := readBody(t, mdRes)
	if mdRes.StatusCode != http.StatusOK || !strings.Contains(mdText, "TechRadar Sonar Sweep") {
		t.Fatalf("markdown export failed: status=%d body=%q", mdRes.StatusCode, mdText)
	}

	patchReq, _ := http.NewRequest(http.MethodPatch, ts.URL+"/app/marketplace/techradar/sess_tr_mig", strings.NewReader(`{"visibility":"public","discoverability":"org"}`))
	patchReq.AddCookie(stepCookie(testOwner))
	patchReq.Header.Set("Content-Type", "application/json")
	patchReq.Header.Set("Accept", "application/json")
	patchReq.Header.Set("Origin", ts.URL)
	patchRes, err := http.DefaultClient.Do(patchReq)
	if err != nil {
		t.Fatal(err)
	}
	var patchData struct {
		ShareID string `json:"share_id"`
	}
	_ = json.NewDecoder(patchRes.Body).Decode(&patchData)
	patchRes.Body.Close()
	if patchRes.StatusCode != http.StatusOK || patchData.ShareID == "" {
		t.Fatalf("patch failed: status=%d share_id=%q", patchRes.StatusCode, patchData.ShareID)
	}

	pubRes, err := noRedir.Get(ts.URL + "/n/" + patchData.ShareID)
	if err != nil {
		t.Fatal(err)
	}
	pubHTML := readBody(t, pubRes)
	if pubRes.StatusCode != http.StatusOK || !strings.Contains(pubHTML, `id="tr-sonar-svg"`) {
		t.Fatalf("public /n/ share failed: status=%d", pubRes.StatusCode)
	}

	// 6. Verify Settings page & Sessions page TechRadar badge.
	setRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/techradar/settings", "", testOwner)
	setHTML := readBody(t, setRes)
	if setRes.StatusCode != http.StatusOK || !strings.Contains(setHTML, "TechRadar Plugin Settings") {
		t.Fatalf("settings page failed: status=%d", setRes.StatusCode)
	}

	sessPageRes := sessionReq(t, http.MethodGet, ts.URL+"/app/sessions", "", testOwner)
	sessPageHTML := readBody(t, sessPageRes)
	if sessPageRes.StatusCode != http.StatusOK || !strings.Contains(sessPageHTML, "TechRadar") {
		t.Fatalf("sessions page missing TechRadar badge: status=%d", sessPageRes.StatusCode)
	}
}

func TestTechRadarBrowserE2E(t *testing.T) {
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

	seedBrowserSession := func(sessID, title, prompt, repo, branch, pathArg, oldStr, newStr, cmd string) {
		cRes := mpBearerReq(t, http.MethodPost, ts.URL+"/runs",
			fmt.Sprintf(`{"run_name":%q,"session_id":%q,"prompt":%q,"git_repo":%q,"git_branch":%q,"screen_w":1440,"screen_h":900,"scale":1}`,
				title, sessID, prompt, repo, branch))
		var created contract.CreateRunResponse
		_ = json.NewDecoder(cRes.Body).Decode(&created)
		cRes.Body.Close()

		toolName := "write_file"
		argsMap := map[string]string{"Path": pathArg, "Content": newStr}
		if oldStr != "" {
			toolName = "edit_file"
			argsMap = map[string]string{"Path": pathArg, "Target": oldStr, "Replacement": newStr}
		}
		argsJSON, _ := json.Marshal(argsMap)
		_ = srv.accounts.InsertTraceEvents(ctx, pOwner, []tenant.TraceEvent{
			{
				ID: "te_" + sessID, RunID: created.RunID, Kind: "tool_call", Ts: "2026-11-25T09:10:00Z",
				ToolName: toolName, Model: "gemini-4-carbon", InputTokens: 2100, OutputTokens: 640, TotalTokens: 2740,
				Args: string(argsJSON),
			},
		})
		if cmd != "" {
			mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/commands",
				fmt.Sprintf(`{"seq":1,"command":%q,"exit_code":0,"started_at":"2026-11-25T09:11:00Z","duration_ms":480}`, cmd)).Body.Close()
		}
		mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()
		_, _ = srv.accounts.SetSessionAccess(ctx, pOwner, sessID, contract.VisOrg, contract.DiscOrg, true, true)
	}

	seedBrowserSession(
		"sess_tr_ui_1",
		"Core PostgreSQL + Cloud Run + Astro stack",
		"Update PostgreSQL RLS policy, Astro frontend, and Cloud Run deploy script with OpenTelemetry",
		"23Step/23Step.com",
		"main",
		"web-app/internal/tenant/schema.go",
		"",
		"package tenant\n// jackc/pgx ROW LEVEL SECURITY go.opentelemetry.io aiplatform.googleapis.com api.stripe.com\n",
		"go test ./... && gcloud run services list && astro build",
	)
	seedBrowserSession(
		"sess_tr_ui_2",
		"Prototype DuckDB analytics spike",
		"Build an exploratory prototype testing DuckDB in prototypes/",
		"23Step/analytics-lab",
		"spike/duckdb-poc",
		"prototypes/duckdb-poc/query.py",
		"",
		"import duckdb\ndef run(): pass\n",
		"",
	)
	seedBrowserSession(
		"sess_tr_ui_3",
		"Migrate broker from Apache Kafka to Temporal",
		"Switch Session Marketplace from Apache Kafka to Temporal and verify with Playwright",
		"23Step/23Step.com",
		"feat/temporal-marketplace",
		"web-app/go.mod",
		"require github.com/twmb/franz-go v1.18.0",
		"require go.temporal.io/sdk v1.29.0",
		"go test ./internal/marketplace/... && npx playwright test",
	)

	// Launch headless Chrome over loopback CDP (per AGENTS.md so background 23step captures live frames).
	port, _, logBuf := launchChrome(t)
	ws := waitPage(t, port, logBuf)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	setChromeWindow(t, port, ws, 1440, 960)

	// Step A: Catalog shows consolidated bundle; open detail modal, then navigate to TechRadar sonar.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/marketplace/catalog"})
	time.Sleep(1100 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.querySelector('[data-plugin-tile="techradar"]')`)
	evalJS(t, ws, `document.querySelector('[data-plugin-tile="techradar"] [data-open-plugin-detail="techradar"]').click()`)
	waitJS(t, ws, `document.getElementById('plugin-techradar').classList.contains('is-open') && document.getElementById('plugin-techradar').offsetHeight > 0`)
	saveShot(t, ws, "marketplace-techradar-catalog.png")

	_, _ = srv.accounts.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
		OrgID: pOwner.OrgID, PluginID: tenant.PluginTechRadar, Status: "active", Enabled: true,
		TriggerMode: tenant.TriggerModeSmartAuto, IncludedMonthlyDocs: 150, SubscribedByEmail: testOwner,
	})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/marketplace/techradar"})
	time.Sleep(1400 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `window.location.pathname.indexOf("/app/marketplace/techradar") === 0`)

	// Ensure all 3 sessions are swept so the Sonar Radar displays rich blips across quadrants & rings
	noRedir := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, sid := range []string{"sess_tr_ui_1", "sess_tr_ui_2", "sess_tr_ui_3"} {
		genReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/marketplace/techradar/"+sid+"/generate", nil)
		genReq.AddCookie(stepCookie(testOwner))
		genReq.Header.Set("Origin", ts.URL)
		if genRes, gerr := noRedir.Do(genReq); gerr == nil {
			genRes.Body.Close()
		}
	}

	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/marketplace/techradar"})
	time.Sleep(1200 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.getElementById('tr-sonar-svg') && document.getElementById('tr-sonar-svg').getBoundingClientRect().width > 300 && document.querySelectorAll('.tr-blip-node').length >= 4`)

	// Click the Temporal blip on the live Sonar SVG and verify the right-rail Sonar Target Dossier updates!
	evalJS(t, ws, `document.getElementById('tr-sonar-stage').scrollIntoView({block:'start'})`)
	evalJS(t, ws, `(function(){ var n = document.querySelector('.tr-blip-node[data-blip-key="temporal"]') || document.querySelector('.tr-blip-node'); if (n) n.dispatchEvent(new MouseEvent('click', {bubbles:true})); })()`)
	waitJS(t, ws, `document.getElementById('tr-dossier-title').textContent.trim().length > 0`)
	time.Sleep(1100 * time.Millisecond)
	saveShot(t, ws, "marketplace-techradar-sonar.png")

	// Open Session Sweeps tab and capture
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/marketplace/techradar?tab=sweeps"})
	time.Sleep(1100 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.body.textContent.indexOf('Open Sonar Sweep') >= 0`)
	saveShot(t, ws, "marketplace-techradar-sweeps.png")

	// Open TechRadar Settings page and capture
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/marketplace/techradar/settings"})
	time.Sleep(1100 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.body.textContent.indexOf('TechRadar Plugin Settings') >= 0`)
	saveShot(t, ws, "marketplace-techradar-settings.png")
}
