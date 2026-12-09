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

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/ee/lore"
	"github.com/23Step/23step/server/internal/lastlook"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestADRPluginSubscribeOnDemandGenerationDownloadStatusPatchDeleteAndAliases(t *testing.T) {
	var overageEvents []string
	stripeMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/billing/meter_events":
			overageEvents = append(overageEvents, r.Form.Encode())
			_, _ = w.Write([]byte(`{"identifier":"evt_adr_1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer stripeMock.Close()

	vertexMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sl := lore.StructuredLoreSync{
			Summary: "Default optional agent add-ons to off instead of opt-out so baseline token overhead stays zero.",
			ADR: &lore.ADRRecord{
				Slug:     "opt-in-agent-addons",
				Title:    "Default optional agent add-ons to opt-in",
				Status:   lore.ADRStatusAccepted,
				TLDR:     "We default progress-bar and step-link hooks to false instead of opt-out so baseline sessions pay zero extra prompt tokens.",
				Context:  "Injecting prompt add-ons by default silently raised token usage on every turn when preferences.json was absent.",
				Drivers:  []string{"Zero silent prompt overhead", "Explicit developer consent per machine"},
				Decision: "Read ~/.config/23step/preferences.json and default both showProgressBar and postStepLink to false when missing.",
				Invariants: []string{
					"Passive telemetry and commit trailers remain active regardless of add-on toggles.",
				},
				Diagram: lastlook.DiagramSection{
					Title:   "Preferences Gate Flow",
					Caption: "Hooks check local opt-in flags before injecting optional prompt add-ons.",
					Mermaid: "flowchart LR\n  prefs[\"preferences.json\"] -->|read| hook[\"step23_otel.py\"]\n  hook -->|opt-in only| agent[\"Coding Agent\"]",
					Nodes: []lastlook.DiagramNode{
						{ID: "prefs", Label: "preferences.json", Sublabel: "~/.config/23step", Kind: "service"},
						{ID: "hook", Label: "OTEL Hook", Sublabel: "step23_otel.py", Kind: "changed"},
						{ID: "agent", Label: "Coding Agent", Sublabel: "opt-in add-ons", Kind: "actor"},
					},
					Edges: []lastlook.DiagramEdge{
						{From: "prefs", To: "hook", Label: "read"},
						{From: "hook", To: "agent", Label: "inject if true"},
					},
				},
				Options: []lore.ADROption{
					{
						Name:    "Default both add-ons to false (opt-in)",
						Chosen:  true,
						Summary: "Missing config keys evaluate to false until enabled in settings.",
						Pros:    []string{"Zero prompt token overhead by default"},
						Cons:    []string{"Users must explicitly enable the live progress bar"},
						CiteIDs: []string{"E1"},
					},
					{
						Name:    "Opt-out environment flag",
						Chosen:  false,
						Summary: "Inject prompt guidance by default unless disabled via env var.",
						Cons:    []string{"Adds surprise prompt tokens to every fresh install"},
						WhyNot:  "Rejected to keep default telemetry purely passive.",
					},
				},
				Consequences: lore.ADRConsequences{
					Positive: []string{"Zero extra tokens on default installs."},
					Negative: []string{"Lower automatic discovery of live progress bars."},
					Risks:    []string{"Malformed preferences.json still needs explicit unit test coverage."},
				},
				AffectedFiles: []lore.ADRAffectedFile{
					{Path: ".agents/hooks/step23_otel.py", Layer: "CLI", Change: "modified", Role: "Default add-on flags to false"},
				},
				VerifyCommands: []string{"go test ./internal/api"},
				OpenQuestions: []lore.ADRQuestion{
					{
						ID:         "legacy-prefs-test",
						Severity:   "medium",
						Title:      "Add test for malformed preferences.json",
						Detail:     "Missing unit test verifying hooks fall back safely on invalid JSON.",
						NextStep:   "Add a Python unit test covering invalid JSON fallback.",
						TargetFile: ".agents/hooks/step23_otel.py",
					},
				},
			},
		}
		raw, _ := json.Marshal(sl)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"candidates":[{"content":{"parts":[{"text":%q}]}}],"usageMetadata":{"promptTokenCount":750,"candidatesTokenCount":290}}`, string(raw))
	}))
	defer vertexMock.Close()

	srv, err := New(Config{
		Token:                testToken,
		MediaKey:             testMediaKey,
		Storage:              "local",
		LocalDir:             t.TempDir(),
		OwnerEmail:           testOwner,
		Team:                 testMember,
		StripeSecret:         "sk_test_adr",
		StripeWebhook:        "whsec_test_adr_mp",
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
	if err := srv.accounts.SetPlan(ctx, pOwner.OrgID, "team", "active", "cus_adr_org", "sub_base_team"); err != nil {
		t.Fatal(err)
	}

	// 1. Catalog shows ADR (1 credit / record, on-demand only).
	catRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/catalog", "", testOwner)
	catHTML := readBody(t, catRes)
	if catRes.StatusCode != http.StatusOK {
		t.Fatalf("catalog status %d", catRes.StatusCode)
	}
	for _, want := range []string{
		"ShipLog",
		"ADR",
		"How AI credits work",
		"1 AI credit / record",
		"Options &amp; Rejected Alternatives",
	} {
		if !strings.Contains(catHTML, want) {
			t.Fatalf("catalog HTML missing %q", want)
		}
	}

	// 2. Enable via /plugins/adr/subscribe (or legacy /plugins/lore/subscribe) -> redirects to /app/marketplace/adr?sub=enabled.
	noRedir := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	subReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/marketplace/plugins/adr/subscribe", nil)
	subReq.AddCookie(stepCookie(testOwner))
	subReq.Header.Set("Origin", ts.URL)
	subRes, err := noRedir.Do(subReq)
	if err != nil {
		t.Fatal(err)
	}
	subRes.Body.Close()
	if subRes.StatusCode != http.StatusSeeOther || subRes.Header.Get("Location") != "/app/marketplace/adr?sub=enabled" {
		t.Fatalf("expected 303 to /app/marketplace/adr?sub=enabled, got %d %s", subRes.StatusCode, subRes.Header.Get("Location"))
	}

	// 3. Record a completed session with frames, edit trace, and passing test command.
	cRes := mpBearerReq(t, http.MethodPost, ts.URL+"/runs", `{"run_name":"Progress bar opt-in","session_id":"sess_adr_e2e","prompt":"Make live progress bar opt-in","git_repo":"23Step/23Step.com","git_branch":"main","screen_w":1280,"screen_h":720,"scale":1}`)
	var created contract.CreateRunResponse
	_ = json.NewDecoder(cRes.Body).Decode(&created)
	cRes.Body.Close()

	var pngBuf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 64, 48))
	img.Set(2, 2, color.RGBA{R: 52, G: 211, B: 153, A: 255})
	_ = png.Encode(&pngBuf, img)

	fRes := mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/frames",
		`{"frames":[`+
			`{"seq":1,"trigger":"click","ts":"2026-12-08T00:00:01Z","x":80,"y":46,"window_title":"Live Drawer (Before)","app":"Chrome","url":"http://127.0.0.1:8080/app/runs","description":"Initial drawer"},`+
			`{"seq":2,"trigger":"click","ts":"2026-12-08T00:00:05Z","x":120,"y":46,"window_title":"API key modal","app":"Chrome","url":"http://127.0.0.1:8080/app/keys","description":"Opt-in preferences unchecked"}`+
			`]}`)
	var fOut contract.BatchFrameResponse
	_ = json.NewDecoder(fRes.Body).Decode(&fOut)
	fRes.Body.Close()
	for _, fr := range fOut.Frames {
		putReq, _ := http.NewRequest(http.MethodPut, fr.UploadURL, bytes.NewReader(pngBuf.Bytes()))
		putReq.Header.Set("Content-Type", "image/png")
		putReq.Header.Set(contract.GenerationMatchHeader, contract.GenerationMatchValue)
		if putRes, perr := http.DefaultClient.Do(putReq); perr == nil {
			putRes.Body.Close()
		}
	}

	_ = srv.accounts.InsertTraceEvents(ctx, pOwner, []tenant.TraceEvent{
		{
			ID: "te_adr_1", RunID: created.RunID, Kind: "tool_call", Ts: time.Now().UTC().Format(time.RFC3339Nano),
			ToolName: "edit_file", Model: "gemini-4-hydrogen",
			Args: `{"Path":".agents/hooks/step23_otel.py","Target":"return True","Replacement":"return False"}`,
		},
	})
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/commands",
		`{"seq":1,"command":"go test ./internal/api","exit_code":0,"started_at":"2026-12-08T00:00:02Z","duration_ms":310}`).Body.Close()
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	// Confirm ADR did NOT auto-run after session finalization.
	time.Sleep(60 * time.Millisecond)
	if _, gerr := srv.accounts.GetLoreSync(ctx, pOwner, "sess_adr_e2e"); gerr == nil {
		t.Fatalf("expected ADR not to auto-run on session completion")
	}

	// 4. Draft ADR explicitly on demand via POST /app/marketplace/adr/sess_adr_e2e/generate.
	genReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/marketplace/adr/sess_adr_e2e/generate", nil)
	genReq.AddCookie(stepCookie(testOwner))
	genReq.Header.Set("Origin", ts.URL)
	genRes, err := noRedir.Do(genReq)
	if err != nil {
		t.Fatal(err)
	}
	genRes.Body.Close()
	if genRes.StatusCode != http.StatusSeeOther || genRes.Header.Get("Location") != "/app/marketplace/adr/sess_adr_e2e" {
		t.Fatalf("expected 303 to /app/marketplace/adr/sess_adr_e2e, got %d %s", genRes.StatusCode, genRes.Header.Get("Location"))
	}

	// Exactly 1 AI credit should be consumed.
	org, _ := srv.accounts.Org(ctx, pOwner.OrgID)
	if used := org.EffectiveAICreditsUsed(time.Now().UTC()); used != 1 {
		t.Fatalf("expected 1 AI credit charged for standard ADR, got %d", used)
	}

	// 5. Verify ADR home workspace & single ADR viewer render concise, illustrative MADR sections.
	homeRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/adr", "", testOwner)
	homeHTML := readBody(t, homeRes)
	if homeRes.StatusCode != http.StatusOK || !strings.Contains(homeHTML, "Default optional agent add-ons to opt-in") || !strings.Contains(homeHTML, "On-demand · 1 cr") {
		t.Fatalf("unexpected ADR home status=%d", homeRes.StatusCode)
	}

	docRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/adr/sess_adr_e2e", "", testOwner)
	docHTML := readBody(t, docRes)
	if docRes.StatusCode != http.StatusOK {
		t.Fatalf("adr doc status %d: %s", docRes.StatusCode, docHTML)
	}
	for _, want := range []string{
		"Default optional agent add-ons to opt-in",
		"Preferences Gate Flow",
		"Copy Mermaid",
		"Mermaid source",
		"Invariants to Preserve",
		"Options Considered",
		"Opt-out environment flag",
		"Why rejected:",
		"Consequences",
		"Open Questions &amp; Follow-ups",
		"Add test for malformed preferences.json",
		"Grounded Session Evidence",
		"Copy Markdown",
		"Copy Handoff",
		"opt-in-agent-addons.md",
	} {
		if !strings.Contains(docHTML, want) {
			t.Fatalf("ADR doc HTML missing %q", want)
		}
	}
	if len(overageEvents) != 0 {
		t.Fatalf("expected zero metered Stripe overage calls, got %v", overageEvents)
	}

	// Verify /app/sessions displays the cross-link "⚖ ADR →" badge pointing to /app/marketplace/adr/sess_adr_e2e.
	sessPageRes := sessionReq(t, http.MethodGet, ts.URL+"/app/sessions", "", testOwner)
	sessPageHTML := readBody(t, sessPageRes)
	if !strings.Contains(sessPageHTML, `/app/marketplace/adr/sess_adr_e2e`) || !strings.Contains(sessPageHTML, "ADR →") {
		t.Fatalf("expected ADR cross-link on /app/sessions")
	}

	// 6. Verify Settings page (on-demand only, no auto-trigger radio buttons), .md download, legacy /lore alias, PATCH status + visibility, public /l/{share_id}, and DELETE.
	setRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/adr/settings", "", testOwner)
	setHTML := readBody(t, setRes)
	if setRes.StatusCode != http.StatusOK || !strings.Contains(setHTML, "ADR Plugin Settings") || !strings.Contains(setHTML, "On-demand only") || strings.Contains(setHTML, `name="trigger_mode"`) {
		t.Fatalf("unexpected ADR settings page status=%d", setRes.StatusCode)
	}

	mdRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/lore/sess_adr_e2e.md", "", testOwner)
	mdBody := readBody(t, mdRes)
	if mdRes.StatusCode != http.StatusOK || !strings.Contains(mdBody, "# ADR: Default optional agent add-ons to opt-in") || !strings.Contains(mdBody, "## Options Considered") {
		t.Fatalf("expected MADR markdown via legacy alias, got %d: %s", mdRes.StatusCode, mdBody)
	}

	dlRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/adr/sess_adr_e2e/download", "", testOwner)
	dlBody := readBody(t, dlRes)
	cd := dlRes.Header.Get("Content-Disposition")
	if dlRes.StatusCode != http.StatusOK || !strings.Contains(cd, "attachment;") || !strings.Contains(cd, "opt-in-agent-addons.md") || !strings.Contains(dlBody, "# ADR:") {
		t.Fatalf("unexpected download response: %d cd=%q", dlRes.StatusCode, cd)
	}

	patchReq, _ := http.NewRequest(http.MethodPatch, ts.URL+"/app/marketplace/adr/sess_adr_e2e", strings.NewReader(`{"visibility":"public","discoverability":"org","adr_status":"Superseded"}`))
	patchReq.AddCookie(stepCookie(testOwner))
	patchReq.Header.Set("Origin", ts.URL)
	patchReq.Header.Set("Content-Type", "application/json")
	patchReq.Header.Set("Accept", "application/json")
	patchRes, err := http.DefaultClient.Do(patchReq)
	if err != nil {
		t.Fatal(err)
	}
	var patchOut struct {
		ShareID   string `json:"share_id"`
		ShareURL  string `json:"share_url"`
		ADRStatus string `json:"adr_status"`
		Markdown  string `json:"markdown"`
	}
	_ = json.NewDecoder(patchRes.Body).Decode(&patchOut)
	patchRes.Body.Close()
	if patchRes.StatusCode != http.StatusOK || patchOut.ShareID == "" || patchOut.ADRStatus != lore.ADRStatusSuperseded || !strings.Contains(patchOut.Markdown, "**Status:** Superseded") {
		t.Fatalf("expected 200 with Superseded status from PATCH, got %d %+v", patchRes.StatusCode, patchOut)
	}

	// Unauthenticated visitor can read /l/{share_id} and load keyframe image.
	anonRes, err := http.Get(ts.URL + "/l/" + patchOut.ShareID)
	if err != nil {
		t.Fatal(err)
	}
	anonHTML := readBody(t, anonRes)
	if anonRes.StatusCode != http.StatusOK || !strings.Contains(anonHTML, "Default optional agent add-ons to opt-in") || !strings.Contains(anonHTML, "Superseded") {
		t.Fatalf("expected public /l/{id} access, got %d", anonRes.StatusCode)
	}

	frameProxyRes, err := http.Get(fmt.Sprintf("%s/l/%s/frames/%s/1", ts.URL, patchOut.ShareID, created.RunID))
	if err != nil {
		t.Fatal(err)
	}
	frameProxyRes.Body.Close()
	if frameProxyRes.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 from public ADR frame proxy, got %d", frameProxyRes.StatusCode)
	}

	// Delete ADR cleanly.
	delReq, _ := http.NewRequest(http.MethodDelete, ts.URL+"/app/marketplace/adr/sess_adr_e2e", nil)
	delReq.AddCookie(stepCookie(testOwner))
	delReq.Header.Set("Origin", ts.URL)
	delReq.Header.Set("Accept", "application/json")
	delRes, err := http.DefaultClient.Do(delReq)
	if err != nil {
		t.Fatal(err)
	}
	delRes.Body.Close()
	if delRes.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 from DELETE ADR, got %d", delRes.StatusCode)
	}
	if _, gerr := srv.accounts.GetLoreSync(ctx, pOwner, "sess_adr_e2e"); gerr == nil {
		t.Fatalf("expected ADR deleted from DB")
	}

	// Verify base Team subscription is untouched after disabling ADR.
	unsubReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/marketplace/plugins/adr/unsubscribe", nil)
	unsubReq.AddCookie(stepCookie(testOwner))
	unsubReq.Header.Set("Origin", ts.URL)
	unsubRes, err := noRedir.Do(unsubReq)
	if err != nil {
		t.Fatal(err)
	}
	unsubRes.Body.Close()
	orgAfter, _ := srv.accounts.Org(ctx, pOwner.OrgID)
	if orgAfter.Plan != "team" || orgAfter.StripeSub != "sub_base_team" {
		t.Fatalf("base plan was altered by ADR unsubscribe: %+v", orgAfter)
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
		`{"run_name":"Default live widget progress bar to opt-in","session_id":"sess_browser_adr","prompt":"Make live progress bar opt-in instead of injecting prompt tokens by default","git_repo":"23Step/23Step.com","git_branch":"feat/opt-in-progress","screen_w":1280,"screen_h":800,"scale":1}`)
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
			`{"seq":1,"trigger":"click","ts":"2026-12-08T00:09:30Z","x":80,"y":48,"window_title":"Live Agent Drawer (Opted In)","app":"Chrome","url":"http://127.0.0.1:8080/app/runs","description":"Progress bar visible when showProgressBar=true"},`+
			`{"seq":2,"trigger":"click","ts":"2026-12-08T00:10:00Z","x":140,"y":48,"window_title":"Create API key · Preferences","app":"Chrome","url":"http://127.0.0.1:8080/app/keys","description":"Optional Agent Add-Ons unchecked by default"}`+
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
			ID: "te_adr_ui_0", RunID: created.RunID, Kind: "thought", Ts: "2026-12-08T00:08:50Z",
			Text: "Default showProgressBar to false instead of opt-out env flags so zero extra prompt tokens are injected unless opted in.",
		},
		{
			ID: "te_adr_ui_1", RunID: created.RunID, Kind: "tool_call", Ts: "2026-12-08T00:09:00Z",
			ToolName: "edit_file", Model: "gemini-4-hydrogen", InputTokens: 2800, OutputTokens: 740, TotalTokens: 3540,
			Args: `{"Path":".agents/hooks/step23_otel.py","Target":"return True","Replacement":"// TODO: add fallback for invalid preferences.json\nreturn bool(prefs.get('showProgressBar', False))"}`,
		},
	})
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/commands",
		`{"seq":1,"command":"go test ./internal/api -run TestADR","exit_code":0,"started_at":"2026-12-08T00:11:00Z","duration_ms":520}`).Body.Close()
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	port, _, logBuf := launchChrome(t)
	ws := waitPage(t, port, logBuf)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	setChromeWindow(t, port, ws, 1440, 940)

	_, _ = srv.accounts.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
		OrgID: pOwner.OrgID, PluginID: tenant.PluginLore, Status: "active", Enabled: true,
		TriggerMode: tenant.TriggerModeOnDemand, IncludedMonthlyDocs: 150, SubscribedByEmail: testOwner,
	})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/marketplace/adr"})
	time.Sleep(1100 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `window.location.pathname === "/app/marketplace/adr" && !!document.querySelector('[data-adr-cand-btn]')`)
	saveShot(t, ws, "marketplace-adr-home.png")

	// Draft ADR on demand by clicking Draft ADR button.
	evalJS(t, ws, `document.querySelector('[data-adr-cand-btn]').click()`)
	time.Sleep(1200 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.getElementById('lore-article-root') && !!document.getElementById('sec-adr-context') && !!document.getElementById('sec-adr-decision') && !!document.getElementById('sec-adr-diagram') && !!document.getElementById('sec-adr-options') && !!document.getElementById('adr-copy-md') && !!document.getElementById('adr-copy-handoff')`)

	evalJS(t, ws, `(function(){ var d = document.querySelector('.adr-evidence-details'); if (d) d.open = true; })()`)
	time.Sleep(800 * time.Millisecond)
	saveShot(t, ws, "marketplace-adr-doc.png")

	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/marketplace/adr/settings"})
	time.Sleep(1000 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.body.textContent.indexOf('ADR Plugin Settings') >= 0 && !document.querySelector('input[name="trigger_mode"]')`)
	saveShot(t, ws, "marketplace-adr-settings.png")
}
