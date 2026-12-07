//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/server/internal/lastlook"
	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/ee/lore"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestLorePluginSubscribeLivingWikiCitationsSharingAndSettings(t *testing.T) {
	var overageEvents []string
	stripeMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/checkout/sessions":
			if r.Form.Get("metadata[kind]") != "plugin" || r.Form.Get("metadata[plugin_id]") != "lore" {
				t.Errorf("expected plugin_id=lore on checkout, got %v", r.Form)
			}
			_, _ = w.Write([]byte(`{"url":"https://checkout.stripe.com/c/pay/cs_lore_456"}`))
		case "/v1/subscriptions/sub_lore_addon":
			cae := r.Form.Get("cancel_at_period_end") == "true"
			_, _ = fmt.Fprintf(w, `{"id":"sub_lore_addon","status":"active","cancel_at_period_end":%v,"current_period_end":1893456000}`, cae)
		case "/v1/billing/meter_events":
			overageEvents = append(overageEvents, r.Form.Encode())
			_, _ = w.Write([]byte(`{"identifier":"evt_lore_1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer stripeMock.Close()

	vertexMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sl := lore.StructuredLoreSync{
			Summary: "Documented opt-in agent add-ons, default-off preferences fix, and migration gap.",
			Pages: []lore.LorePageDraft{
				{
					Slug:      "opt-in-agent-addons",
					Category:  "Features",
					Title:     "Opt-In Agent Add-Ons",
					Operation: "created",
					Summary:   "Progress bar and step-link posting default to off until explicitly enabled.",
					ReadTime:  "2 min read",
					Overview:  "Agent add-ons read ~/.config/23step/preferences.json before injecting any prompt rules or live UI widgets.",
					Diagram: lastlook.DiagramSection{
						Title:   "Preferences Flow",
						Caption: "Hooks read local preferences before injecting optional prompt add-ons.",
						Mermaid: "flowchart LR\n  prefs[\"preferences.json\"] -->|read| hook[\"step23_otel.py\"]\n  hook -->|opt-in only| agent[\"Coding Agent\"]",
						Nodes: []lastlook.DiagramNode{
							{ID: "prefs", Label: "preferences.json", Sublabel: "~/.config/23step", Kind: "service"},
							{ID: "hook", Label: "OTEL Hook", Sublabel: "step23_otel.py", Kind: "changed"},
							{ID: "agent", Label: "Coding Agent", Sublabel: "opt-in add-ons", Kind: "actor"},
						},
						Edges: []lastlook.DiagramEdge{
							{From: "prefs", To: "hook", Label: "read"},
							{From: "hook", To: "agent", Label: "inject when enabled"},
						},
					},
					Fixes: []lore.LoreFix{
						{
							Title:     "Stop injecting prompt add-ons by default",
							RootCause: "showProgressBar defaulted to true when preferences.json was missing.",
							Fix:       "Changed fallback default to false in .agents/hooks/step23_otel.py.",
							Files:     []string{".agents/hooks/step23_otel.py"},
						},
					},
					Decisions: []lore.LoreDecision{
						{
							Decision:    "Default both add-ons to false",
							Rationale:   "Avoids injecting extra prompt tokens unless a developer opts in.",
							Alternative: "Opt-out flag (rejected to keep token overhead at zero by default).",
						},
					},
					Onboarding: &lore.LoreOnboarding{
						EntryPoints:  []string{".agents/hooks/step23_otel.py"},
						SetupAndRun:  []string{"go test ./internal/api"},
						ConfigAndEnv: []string{"~/.config/23step/preferences.json (showProgressBar, postStepLink)"},
						Gotchas:      []string{"Passive telemetry and commit trailers remain enabled regardless of add-on toggles."},
					},
					Gaps: []lore.LoreGap{
						{
							ID:         "legacy-prefs-test",
							Severity:   "medium",
							Title:      "Add test for malformed preferences.json",
							Detail:     "Missing unit test verifying hooks fall back safely when preferences.json contains invalid JSON.",
							NextStep:   "Add a Python unit test in .agents/hooks/ covering invalid JSON fallback.",
							TargetFile: ".agents/hooks/step23_otel.py",
						},
					},
				},
			},
		}
		raw, _ := json.Marshal(sl)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"candidates":[{"content":{"parts":[{"text":%q}]}}],"usageMetadata":{"promptTokenCount":750,"candidatesTokenCount":290}}`, string(raw))
	}))
	defer vertexMock.Close()

	webhookSecret := "whsec_test_lore_mp"
	srv, err := New(Config{
		Token:                testToken,
		MediaKey:             testMediaKey,
		Storage:              "local",
		LocalDir:             t.TempDir(),
		OwnerEmail:           testOwner,
		Team:                 testMember,
		StripeSecret:         "sk_test_lore",
		StripeWebhook:        webhookSecret,
		StripePrice:          "price_pro",
		StripePriceTeam:      "price_team",
		StripeAPI:            stripeMock.URL,
		SessionCompleteQuiet: 20 * time.Millisecond,
		VertexProject:        "step23-test",
		VertexEndpoint:       vertexMock.URL,
		VertexAPIKey:         "vertex-test-key",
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
	if err := srv.accounts.SetPlan(ctx, pOwner.OrgID, "team", "active", "cus_lore_org", "sub_base_team"); err != nil {
		t.Fatal(err)
	}

	// 1. Catalog displays Lore and ShipLog under shared monthly AI credits.
	catRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/catalog", "", testOwner)
	catHTML := readBody(t, catRes)
	if catRes.StatusCode != http.StatusOK {
		t.Fatalf("catalog status %d", catRes.StatusCode)
	}
	for _, want := range []string{
		"ShipLog",
		"Lore",
		"How AI credits work",
		"2 AI credits / sync",
		"Design Diagrams &amp; Decisions",
	} {
		if !strings.Contains(catHTML, want) {
			t.Fatalf("catalog HTML missing %q", want)
		}
	}

	// 2. Enable Lore in 1 click without touching base Team plan.
	noRedir := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	subReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/marketplace/plugins/lore/subscribe", nil)
	subReq.AddCookie(stepCookie(testOwner))
	subReq.Header.Set("Origin", ts.URL)
	subRes, err := noRedir.Do(subReq)
	if err != nil {
		t.Fatal(err)
	}
	subRes.Body.Close()
	if subRes.StatusCode != http.StatusSeeOther || subRes.Header.Get("Location") != "/app/marketplace/lore?sub=enabled" {
		t.Fatalf("expected 303 to /app/marketplace/lore?sub=enabled, got %d %s", subRes.StatusCode, subRes.Header.Get("Location"))
	}

	// 3. Create a finalized session with a real PNG frame, edit trace, and command.
	cRes := mpBearerReq(t, http.MethodPost, ts.URL+"/runs", `{"run_name":"Progress bar opt-in","session_id":"sess_lore_e2e","prompt":"Make live progress bar opt-in","git_repo":"23Step/23Step.com","git_branch":"main","screen_w":1280,"screen_h":720,"scale":1}`)
	var created contract.CreateRunResponse
	_ = json.NewDecoder(cRes.Body).Decode(&created)
	cRes.Body.Close()

	var pngBuf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 64, 48))
	img.Set(2, 2, color.RGBA{R: 52, G: 211, B: 153, A: 255})
	_ = png.Encode(&pngBuf, img)

	fRes := mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/frames",
		`{"frames":[`+
			`{"seq":1,"trigger":"click","ts":"2026-11-25T00:00:01Z","x":80,"y":46,"window_title":"23step Live Drawer (Before)","app":"Chrome","url":"http://127.0.0.1:8080/app/runs","description":"Initial drawer with progress bar enabled"},`+
			`{"seq":2,"trigger":"click","ts":"2026-11-25T00:00:05Z","x":120,"y":46,"window_title":"Create API key · 23step","app":"Chrome","url":"http://127.0.0.1:8080/app/keys","description":"Opt-in preferences verified on API key modal"}`+
			`]}`)
	var fOut contract.BatchFrameResponse
	_ = json.NewDecoder(fRes.Body).Decode(&fOut)
	fRes.Body.Close()
	for _, fr := range fOut.Frames {
		putReq, _ := http.NewRequest(http.MethodPut, fr.UploadURL, bytes.NewReader(pngBuf.Bytes()))
		putReq.Header.Set("Content-Type", "image/png")
		putReq.Header.Set(contract.GenerationMatchHeader, contract.GenerationMatchValue)
		putRes, perr := http.DefaultClient.Do(putReq)
		if perr == nil {
			putRes.Body.Close()
		}
	}

	_ = srv.accounts.InsertTraceEvents(ctx, pOwner, []tenant.TraceEvent{
		{
			ID: "te_lore_1", RunID: created.RunID, Kind: "tool_call", Ts: time.Now().UTC().Format(time.RFC3339Nano),
			ToolName: "edit_file", Model: "gemini-4-hydrogen",
			Args: `{"Path":".agents/hooks/step23_otel.py","Target":"return True","Replacement":"return False"}`,
		},
	})
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/commands",
		`{"seq":1,"command":"go test ./internal/api","exit_code":0,"started_at":"2026-11-25T00:00:02Z","duration_ms":310}`).Body.Close()
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	// 4. Generate Lore docs via POST /app/marketplace/lore/sess_lore_e2e/generate.
	genReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/marketplace/lore/sess_lore_e2e/generate", nil)
	genReq.AddCookie(stepCookie(testOwner))
	genReq.Header.Set("Origin", ts.URL)
	genRes, err := noRedir.Do(genReq)
	if err != nil {
		t.Fatal(err)
	}
	genRes.Body.Close()
	if genRes.StatusCode != http.StatusSeeOther {
		t.Fatalf("expected 303 from lore generate, got %d", genRes.StatusCode)
	}

	// 5. Verify simplified 2-column Lore page renders all 6 handoff pillars without Step Evidence Inspector bloat.
	wikiRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/lore", "", testOwner)
	wikiHTML := readBody(t, wikiRes)
	if wikiRes.StatusCode != http.StatusOK {
		t.Fatalf("lore docs status %d: %s", wikiRes.StatusCode, wikiHTML)
	}
	for _, want := range []string{
		"Opt-In Agent Add-Ons",
		"Preferences Flow",
		"Mermaid source",
		"Fixes Made",
		"Stop injecting prompt add-ons by default",
		"Decisions",
		"Default both add-ons to false",
		"Onboarding &amp; Continuation",
		"Open Gaps &amp; Next Steps",
		"Add test for malformed preferences.json",
		"Copy for Agent",
		"2 credits / sync",
	} {
		if !strings.Contains(wikiHTML, want) {
			t.Fatalf("lore HTML missing %q", want)
		}
	}
	for _, unwanted := range []string{"Step Evidence Inspector", "lore-prov-toggle", "data-lore-cite="} {
		if strings.Contains(wikiHTML, unwanted) {
			t.Fatalf("lore HTML should no longer contain step-provenance clutter %q", unwanted)
		}
	}
	if len(overageEvents) != 0 {
		t.Fatalf("expected zero metered Stripe overage calls, got %v", overageEvents)
	}

	// Verify /app/sessions displays the cross-link "📚 Lore Docs →" badge!
	sessPageRes := sessionReq(t, http.MethodGet, ts.URL+"/app/sessions", "", testOwner)
	sessPageHTML := readBody(t, sessPageRes)
	if !strings.Contains(sessPageHTML, `/app/marketplace/lore/sess_lore_e2e`) || !strings.Contains(sessPageHTML, "Lore Docs") {
		t.Fatalf("expected Lore Docs cross-link on /app/sessions")
	}

	// 6. Verify Settings page, Markdown export, PATCH public sharing, and unauthenticated /l/{share_id} access + frame proxy!
	setRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/lore/settings", "", testOwner)
	setHTML := readBody(t, setRes)
	if setRes.StatusCode != http.StatusOK || !strings.Contains(setHTML, "Lore Plugin Settings") {
		t.Fatalf("lore settings status %d", setRes.StatusCode)
	}

	mdRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/lore/sess_lore_e2e.md", "", testOwner)
	mdBody := readBody(t, mdRes)
	if mdRes.StatusCode != http.StatusOK || !strings.Contains(mdBody, "# Lore —") || !strings.Contains(mdBody, "## Open Gaps & Next Steps") {
		t.Fatalf("expected structured handoff markdown export, got %d: %s", mdRes.StatusCode, mdBody)
	}

	patchReq, _ := http.NewRequest(http.MethodPatch, ts.URL+"/app/marketplace/lore/sess_lore_e2e", strings.NewReader(`{"visibility":"public","discoverability":"org"}`))
	patchReq.AddCookie(stepCookie(testOwner))
	patchReq.Header.Set("Origin", ts.URL)
	patchReq.Header.Set("Content-Type", "application/json")
	patchReq.Header.Set("Accept", "application/json")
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
	if patchRes.StatusCode != http.StatusOK || patchOut.ShareID == "" {
		t.Fatalf("expected 200 and share_id from PATCH lore, got %d %+v", patchRes.StatusCode, patchOut)
	}

	// Unauthenticated visitor can read /l/{share_id} and load curated keyframe image!
	anonRes, err := http.Get(ts.URL + "/l/" + patchOut.ShareID)
	if err != nil {
		t.Fatal(err)
	}
	anonHTML := readBody(t, anonRes)
	if anonRes.StatusCode != http.StatusOK || !strings.Contains(anonHTML, "Opt-In Agent Add-Ons") {
		t.Fatalf("expected public /l/{id} access, got %d", anonRes.StatusCode)
	}

	frameProxyRes, err := http.Get(fmt.Sprintf("%s/l/%s/frames/%s/1", ts.URL, patchOut.ShareID, created.RunID))
	if err != nil {
		t.Fatal(err)
	}
	frameProxyRes.Body.Close()
	if frameProxyRes.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 from public Lore frame proxy, got %d", frameProxyRes.StatusCode)
	}

	// Verify base Team subscription on org is completely untouched after unsubscribing Lore.
	unsubReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/marketplace/plugins/lore/unsubscribe", nil)
	unsubReq.AddCookie(stepCookie(testOwner))
	unsubReq.Header.Set("Origin", ts.URL)
	unsubRes, err := noRedir.Do(unsubReq)
	if err != nil {
		t.Fatal(err)
	}
	unsubRes.Body.Close()
	orgAfter, _ := srv.accounts.Org(ctx, pOwner.OrgID)
	if orgAfter.Plan != "team" || orgAfter.StripeSub != "sub_base_team" {
		t.Fatalf("base plan was altered by Lore unsubscribe: %+v", orgAfter)
	}
}

func TestLoreBrowserE2E(t *testing.T) {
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
	cRes := mpBearerReq(t, http.MethodPost, ts.URL+"/runs",
		`{"run_name":"Opt-in live widget preferences","session_id":"sess_browser_lore","prompt":"Make live progress bar and step-link posting opt-in across hooks and CLI","git_repo":"23Step/23Step.com","git_branch":"main","screen_w":1280,"screen_h":800,"scale":1}`)
	var created contract.CreateRunResponse
	_ = json.NewDecoder(cRes.Body).Decode(&created)
	cRes.Body.Close()

	img1 := image.NewNRGBA(image.Rect(0, 0, 640, 360))
	img2 := image.NewNRGBA(image.Rect(0, 0, 640, 360))
	for y := 0; y < 360; y++ {
		for x := 0; x < 640; x++ {
			c1 := color.NRGBA{R: 15, G: 23, B: 42, A: 255}
			c2 := color.NRGBA{R: 12, G: 19, B: 36, A: 255}
			if y > 40 && y < 60 && x > 40 && x < 540 {
				c1 = color.NRGBA{R: 52, G: 211, B: 153, A: 255}
				c2 = color.NRGBA{R: 167, G: 139, B: 250, A: 255}
			}
			img1.SetNRGBA(x, y, c1)
			img2.SetNRGBA(x, y, c2)
		}
	}
	var png1, png2 bytes.Buffer
	_ = png.Encode(&png1, img1)
	_ = png.Encode(&png2, img2)

	fRes := mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/frames",
		`{"frames":[`+
			`{"seq":1,"trigger":"click","ts":"2026-11-25T00:09:30Z","x":80,"y":48,"window_title":"Live Agent Drawer (Opted In)","app":"Chrome","url":"http://127.0.0.1:8080/app/runs","description":"Progress bar visible when showProgressBar=true"},`+
			`{"seq":2,"trigger":"click","ts":"2026-11-25T00:10:00Z","x":140,"y":48,"window_title":"Create API key · Preferences","app":"Chrome","url":"http://127.0.0.1:8080/app/keys","description":"Optional Agent Add-Ons checkboxes unchecked by default"}`+
			`]}`)
	var fOut contract.BatchFrameResponse
	_ = json.NewDecoder(fRes.Body).Decode(&fOut)
	fRes.Body.Close()
	for idx, fr := range fOut.Frames {
		payload := png1.Bytes()
		if idx == 1 {
			payload = png2.Bytes()
		}
		putReq, _ := http.NewRequest(http.MethodPut, fr.UploadURL, bytes.NewReader(payload))
		putReq.Header.Set("Content-Type", "image/png")
		putReq.Header.Set(contract.GenerationMatchHeader, contract.GenerationMatchValue)
		if putRes, perr := http.DefaultClient.Do(putReq); perr == nil {
			putRes.Body.Close()
		}
	}

	_ = srv.accounts.InsertTraceEvents(ctx, pOwner, []tenant.TraceEvent{
		{
			ID: "te_lore_ui_0", RunID: created.RunID, Kind: "thought", Ts: "2026-11-25T00:08:50Z",
			Text: "Default showProgressBar to false so zero extra prompt tokens are injected unless opted in.",
		},
		{
			ID: "te_lore_ui_1", RunID: created.RunID, Kind: "tool_call", Ts: "2026-11-25T00:09:00Z",
			ToolName: "edit_file", Model: "gemini-4-hydrogen", InputTokens: 2800, OutputTokens: 740, TotalTokens: 3540,
			Args: `{"Path":".agents/hooks/step23_otel.py","Target":"return True","Replacement":"// TODO: add fallback for invalid preferences.json\nreturn bool(prefs.get('showProgressBar', False))"}`,
		},
	})
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/commands",
		`{"seq":1,"command":"go test ./internal/api -run TestLore","exit_code":0,"started_at":"2026-11-25T00:11:00Z","duration_ms":520}`).Body.Close()
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	// Launch headless Chrome over loopback CDP (per AGENTS.md so background 23step captures live frames).
	port, _, logBuf := launchChrome(t)
	ws := waitPage(t, port, logBuf)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	setChromeWindow(t, port, ws, 1440, 940)

	// Step A: Catalog shows Lore details with new feature-doc + handoff focus.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/marketplace/catalog"})
	time.Sleep(1100 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.querySelector('[data-plugin-tile="lore"]')`)
	evalJS(t, ws, `document.querySelector('[data-plugin-tile="lore"] [data-open-plugin-detail="lore"]').click()`)
	waitJS(t, ws, `document.getElementById('plugin-lore').classList.contains('is-open') && document.getElementById('plugin-lore').offsetHeight > 0`)
	saveShot(t, ws, "marketplace-lore-catalog.png")

	_, _ = srv.accounts.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
		OrgID: pOwner.OrgID, PluginID: tenant.PluginLore, Status: "active", Enabled: true,
		TriggerMode: tenant.TriggerModeSmartAuto, IncludedMonthlyDocs: 150, SubscribedByEmail: testOwner,
	})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/marketplace/lore"})
	time.Sleep(1200 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `window.location.pathname.indexOf("/app/marketplace/lore") === 0`)

	// Trigger synthesis if backfill hasn't already finished, then wait for simplified 2-column Lore page!
	if hasDocs := evalJS(t, ws, `!!document.getElementById('lore-article-root')`); hasDocs != "true" {
		evalJS(t, ws, `(function(){ var btn = document.querySelector('.mp-candidates-card form button[type="submit"]'); if (btn) btn.click(); })()`)
		time.Sleep(1200 * time.Millisecond)
		ws = waitPage(t, port, logBuf)
		cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/marketplace/lore"})
		time.Sleep(1100 * time.Millisecond)
		ws = waitPage(t, port, logBuf)
	}
	waitJS(t, ws, `!!document.getElementById('lore-article-root') && !!document.getElementById('sec-lore-overview') && !!document.getElementById('sec-lore-diagram') && !!document.getElementById('sec-lore-onboarding') && !!document.getElementById('sec-lore-gaps') && !!document.getElementById('lore-copy-handoff')`)

	// Expand Mermaid source details to verify copyable design diagram source renders cleanly.
	evalJS(t, ws, `(function(){ var d = document.querySelector('.lore-mermaid-details'); if (d) d.open = true; })()`)
	time.Sleep(1100 * time.Millisecond)
	saveShot(t, ws, "marketplace-lore-wiki.png")

	// Switch Visual Reference to Split Slider if rendered
	if hasSplit := evalJS(t, ws, `!!document.querySelector('[data-lore-cmp-mode="split"]')`); hasSplit == "true" {
		evalJS(t, ws, `document.querySelector('[data-lore-cmp-mode="split"]').click()`)
		waitJS(t, ws, `!document.getElementById('lore-visual-split').hidden`)
		time.Sleep(800 * time.Millisecond)
		saveShot(t, ws, "marketplace-lore-visual-split.png")
	}

	// Open Lore Settings page and capture it
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/marketplace/lore/settings"})
	time.Sleep(1100 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.body.textContent.indexOf('Lore Plugin Settings') >= 0`)
	saveShot(t, ws, "marketplace-lore-settings.png")
}
