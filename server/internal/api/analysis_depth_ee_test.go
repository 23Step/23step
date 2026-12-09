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
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/23Step/23step/server/ee/auditplugins"
	"github.com/23Step/23step/server/internal/lastlook"
	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/ee/debtradar"
	"github.com/23Step/23step/server/ee/lore"
	"github.com/23Step/23step/server/internal/marketplace"
	"github.com/23Step/23step/server/ee/schemawatch"
	"github.com/23Step/23step/server/ee/stride"
	"github.com/23Step/23step/server/internal/tenant"
	"github.com/23Step/23step/server/ee/testforge"
)

type recordedVertexCall struct {
	Path            string
	MaxOutputTokens float64
	MediaResolution string
	HasImages       bool
}

func assertNoModelExposure(t *testing.T, label, body string) {
	t.Helper()
	lower := strings.ToLower(body)
	for _, forbidden := range []string{"gemini-4-hydrogen", "gemini-4-neon", "gemini-4", "hydrogen", "neon", "vertex_model"} {
		if strings.Contains(lower, forbidden) {
			t.Fatalf("%s must not expose model identifier %q", label, forbidden)
		}
	}
}

func TestAnalysisDepthToggleRoutingCreditsAndModelHiding(t *testing.T) {
	var mu sync.Mutex
	var vertexCalls []recordedVertexCall

	vertexMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawBody, _ := io.ReadAll(r.Body)
		var reqObj struct {
			Contents []struct {
				Parts []map[string]any `json:"parts"`
			} `json:"contents"`
			GenerationConfig map[string]any `json:"generationConfig"`
		}
		_ = json.Unmarshal(rawBody, &reqObj)
		maxOut, _ := reqObj.GenerationConfig["maxOutputTokens"].(float64)
		mediaRes, _ := reqObj.GenerationConfig["mediaResolution"].(string)
		hasImg := false
		for _, c := range reqObj.Contents {
			for _, pt := range c.Parts {
				if _, ok := pt["inlineData"]; ok {
					hasImg = true
				}
			}
		}
		mu.Lock()
		vertexCalls = append(vertexCalls, recordedVertexCall{
			Path:            r.URL.Path,
			MaxOutputTokens: maxOut,
			MediaResolution: mediaRes,
			HasImages:       hasImg,
		})
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		bodyStr := string(rawBody)
		var outJSON string
		switch {
		case strings.Contains(bodyStr, "You are LastLook"):
			sc := lastlook.StructuredLastLook{
				Verdict:       lastlook.VerdictSafeToMerge,
				VerdictReason: "All verification tests passed cleanly.",
				TLDR:          "Updated billing flow and verified with automated tests.",
			}
			b, _ := json.Marshal(sc)
			outJSON = string(b)
		case strings.Contains(bodyStr, "You are TestForge"):
			tf := testforge.StructuredTestForge{
				Score:         88,
				Verdict:       "Strong coverage",
				VerdictReason: "Generated clean Playwright and Go unit tests.",
				TLDR:          "Synthesized end-to-end and unit regression tests.",
			}
			b, _ := json.Marshal(tf)
			outJSON = string(b)
		case strings.Contains(bodyStr, "You are 23step ADR"):
			ls := lore.StructuredLoreSync{
				Summary: "Added configurable Standard and Deep analysis depth per plugin.",
				ADR: &lore.ADRRecord{
					Slug:     "analysis-depth",
					Title:    "Support Standard and Deep analysis depth per plugin",
					Status:   lore.ADRStatusAccepted,
					TLDR:     "Expose an org-level and per-run Standard vs Deep depth switch costing 1× or 2× credits.",
					Context:  "Teams wanted fast default runs while keeping deeper reasoning available on demand.",
					Decision: "Store default analysis_depth per plugin subscription with per-request override.",
				},
			}
			b, _ := json.Marshal(ls)
			outJSON = string(b)
		case strings.Contains(bodyStr, "Aegis"):
			outJSON = `{"score":92,"verdict":"Clean","verdict_reason":"Zero live secrets or authz issues found.","summary":"Security audit passed."}`
		default:
			outJSON = `{"score":85,"verdict":"Clean","verdict_reason":"Baseline refined.","tldr":"Refined digest."}`
		}
		_, _ = fmt.Fprintf(w, `{"candidates":[{"content":{"parts":[{"text":%q}]}}],"usageMetadata":{"promptTokenCount":1200,"candidatesTokenCount":400,"thoughtsTokenCount":200}}`, outJSON)
	}))
	defer vertexMock.Close()

	srv, err := New(Config{
		Token:                testToken,
		MediaKey:             testMediaKey,
		Storage:              "local",
		LocalDir:             t.TempDir(),
		OwnerEmail:           testOwner,
		Team:                 testMember,
		SessionCompleteQuiet: 20 * time.Millisecond,
		VertexProject:        "step23-test",
		VertexLocation:       "global",
		VertexEndpoint:       vertexMock.URL,
		VertexAPIKey:         "test-vertex-key",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(func() {
		time.Sleep(150 * time.Millisecond)
		_ = srv.Close()
	})
	t.Cleanup(ts.Close)

	ctx := context.Background()
	pOwner, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	// Put org on Pro plan (150 AI credits/mo).
	if err := srv.accounts.SetPlan(ctx, pOwner.OrgID, "pro", "active", "cus_depth", "sub_depth"); err != nil {
		t.Fatal(err)
	}

	// Enable LastLook, Aegis, Lore, TestForge, and ShipLog (non-deep plugin).
	for _, pid := range []string{tenant.PluginLastLook, tenant.PluginAegis, tenant.PluginLore, tenant.PluginTestForge, tenant.PluginShipLog} {
		if _, err := srv.accounts.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
			OrgID:       pOwner.OrgID,
			PluginID:    pid,
			Status:      "active",
			Enabled:     true,
			EnabledSet:  true,
			TriggerMode: tenant.TriggerModeOnDemand,
		}); err != nil {
			t.Fatal(err)
		}
	}
	_ = srv.mpEngine.SyncOrgEntitlement(ctx, pOwner.OrgID)

	// Create and finalize a session with an edit trace, passing command, and JPEG thumbnail keyframe.
	sessionID := "sess-depth-e2e"
	cRes := mpBearerReq(t, http.MethodPost, ts.URL+"/runs", `{"run_name":"Implement feature and verify tests","session_id":"`+sessionID+`","prompt":"Add analysis depth toggle","git_repo":"23Step/23Step.com","git_branch":"feat/depth","screen_w":1280,"screen_h":800,"scale":1}`)
	var created contract.CreateRunResponse
	_ = json.NewDecoder(cRes.Body).Decode(&created)
	cRes.Body.Close()
	if created.RunID == "" {
		t.Fatal("missing run_id")
	}
	runID := created.RunID
	nowStr := time.Now().UTC().Format(time.RFC3339)

	if err := srv.accounts.InsertTraceEvents(ctx, pOwner, []tenant.TraceEvent{
		{
			ID:       "tr-edit-1",
			RunID:    runID,
			Kind:     "tool_call",
			Ts:       nowStr,
			ToolName: "edit_file",
			Args:     `{"file_path":"web-app/internal/api/handler.go","old_string":"old()","new_string":"new()"}`,
			Result:   "ok",
		},
	}); err != nil {
		t.Fatal(err)
	}
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+runID+"/commands",
		`{"seq":1,"command":"go test ./...","exit_code":0,"started_at":"`+nowStr+`","duration_ms":300}`).Body.Close()

	// Persist a real JPEG thumbnail + manifest frame so LastLook & Aegis attach inlineData keyframes.
	img := image.NewRGBA(image.Rect(0, 0, 64, 40))
	for y := 0; y < 40; y++ {
		for x := 0; x < 64; x++ {
			img.Set(x, y, color.RGBA{R: 30, G: 120, B: 200, A: 255})
		}
	}
	var pngBuf bytes.Buffer
	_ = png.Encode(&pngBuf, img)
	thumbBytes, err := contract.EncodeThumbnail(pngBuf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.store.SaveThumb(ctx, runID, "", 1, thumbBytes, false); err != nil {
		t.Fatal(err)
	}
	sidecarBytes, _ := json.Marshal(contract.StoredFrame{
		Frame: contract.Frame{
			Seq:         1,
			Ts:          nowStr,
			Trigger:     contract.TriggerClick,
			App:         "Chrome",
			URL:         "http://localhost:3000/app",
			Description: "Verified settings",
		},
		ReceivedAt: nowStr,
	})
	if _, err := srv.store.PutFrameSidecar(ctx, runID, "", 1, sidecarBytes); err != nil {
		t.Fatal(err)
	}
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+runID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	doAuthed := func(method, path string, form url.Values, accept string) *http.Response {
		t.Helper()
		var body io.Reader
		if form != nil {
			body = strings.NewReader(form.Encode())
		}
		req, err := http.NewRequest(method, ts.URL+path, body)
		if err != nil {
			t.Fatal(err)
		}
		req.AddCookie(stepCookie(testOwner))
		req.Header.Set("Origin", ts.URL)
		if form != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		client := &http.Client{
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}

	// 1. Standard LastLook generation: routes to gemini-4-hydrogen, uses MEDIA_RESOLUTION_MEDIUM, debits 1 credit.
	res := doAuthed(http.MethodPost, "/app/marketplace/lastlook/"+sessionID+"/generate", nil, "application/json")
	raw, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("standard lastlook generate: want 202, got %d (%s)", res.StatusCode, string(raw))
	}
	assertNoModelExposure(t, "lastlook generate JSON", string(raw))

	org, _ := srv.accounts.Org(ctx, pOwner.OrgID)
	if got := org.EffectiveAICreditsUsed(time.Now().UTC()); got != 1 {
		t.Fatalf("expected 1 AI credit used after standard LastLook, got %d", got)
	}
	mu.Lock()
	if len(vertexCalls) != 1 {
		mu.Unlock()
		t.Fatalf("expected 1 vertex call, got %d", len(vertexCalls))
	}
	firstCall := vertexCalls[0]
	mu.Unlock()
	if !strings.Contains(firstCall.Path, "/models/gemini-4-hydrogen:generateContent") {
		t.Fatalf("expected standard LastLook to call gemini-4-hydrogen, got %s", firstCall.Path)
	}
	if !firstCall.HasImages || firstCall.MediaResolution != "MEDIA_RESOLUTION_MEDIUM" {
		t.Fatalf("expected multimodal LastLook to set MEDIA_RESOLUTION_MEDIUM, got hasImages=%v mediaResolution=%q", firstCall.HasImages, firstCall.MediaResolution)
	}
	if firstCall.MaxOutputTokens != 6144 {
		t.Fatalf("expected LastLook maxOutputTokens=6144, got %v", firstCall.MaxOutputTokens)
	}

	// 2. One-off Deep LastLook re-run: routes to gemini-4-neon, debits 2 credits (total 3).
	res = doAuthed(http.MethodPost, "/app/marketplace/lastlook/"+sessionID+"/generate", url.Values{"analysis_depth": {"deep"}}, "application/json")
	raw, _ = io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("deep lastlook generate: want 202, got %d (%s)", res.StatusCode, string(raw))
	}
	assertNoModelExposure(t, "deep lastlook generate JSON", string(raw))

	org, _ = srv.accounts.Org(ctx, pOwner.OrgID)
	if got := org.EffectiveAICreditsUsed(time.Now().UTC()); got != 3 {
		t.Fatalf("expected 3 AI credits used after standard(1) + deep(2) LastLook, got %d", got)
	}
	mu.Lock()
	secondCall := vertexCalls[len(vertexCalls)-1]
	mu.Unlock()
	if !strings.Contains(secondCall.Path, "/models/gemini-4-neon:generateContent") {
		t.Fatalf("expected deep LastLook to call gemini-4-neon, got %s", secondCall.Path)
	}

	// 3. Switch org default for LastLook to Deep via settings endpoint; verify ShipLog rejects Deep.
	res = doAuthed(http.MethodPost, "/app/marketplace/plugins/lastlook/settings", url.Values{
		"action":         {"analysis_depth"},
		"analysis_depth": {"deep"},
	}, "application/json")
	raw, _ = io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("set lastlook deep mode: want 200, got %d (%s)", res.StatusCode, string(raw))
	}
	assertNoModelExposure(t, "lastlook settings JSON", string(raw))
	if !strings.Contains(string(raw), `"analysis_depth":"deep"`) || !strings.Contains(string(raw), `"credit_cost":2`) {
		t.Fatalf("unexpected settings response: %s", string(raw))
	}

	res = doAuthed(http.MethodPost, "/app/marketplace/plugins/shiplog/settings", url.Values{
		"action":         {"analysis_depth"},
		"analysis_depth": {"deep"},
	}, "application/json")
	res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 when setting deep mode on non-deep plugin shiplog, got %d", res.StatusCode)
	}

	// 4. Verify LastLook doc HTML & settings HTML show Deep controls & badge, and NEVER expose model names.
	for _, tc := range []struct {
		name     string
		path     string
		mustHave []string
	}{
		{"lastlook doc HTML", "/app/marketplace/lastlook/" + sessionID, []string{"✦ Deep", "Standard re-run (1 cr)", "Depth", "Deep · 2 credits / review"}},
		{"lastlook settings HTML", "/app/marketplace/lastlook/settings", []string{"Analysis Depth", "Current: Deep", "Deep (2 credits / review"}},
		{"aegis settings HTML", "/app/marketplace/aegis/settings", []string{"Analysis Depth", "Deep (4 credits"}},
		{"adr settings HTML", "/app/marketplace/adr/settings", []string{"Analysis Depth", "On-demand only", "Deep (2 credits / record"}},
		{"lore settings alias HTML", "/app/marketplace/lore/settings", []string{"Analysis Depth", "Deep (2 credits / record"}},
		{"testforge settings HTML", "/app/marketplace/testforge/settings", []string{"Analysis Depth", "Deep (4 credits / suite"}},
		{"catalog HTML", "/app/marketplace/catalog", []string{"Optional Deep analysis mode"}},
	} {
		resp := doAuthed(http.MethodGet, tc.path, nil, "text/html")
		bodyBytes, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: want 200, got %d", tc.name, resp.StatusCode)
		}
		html := string(bodyBytes)
		assertNoModelExposure(t, tc.name, html)
		for _, want := range tc.mustHave {
			if !strings.Contains(html, want) {
				t.Fatalf("%s missing expected text %q", tc.name, want)
			}
		}
	}

	// 5. Deep TestForge run: routes to gemini-4-neon, caps maxOutputTokens=6144, debits 4 credits (3 -> 7).
	res = doAuthed(http.MethodPost, "/app/marketplace/testforge/"+sessionID+"/generate", url.Values{"analysis_depth": {"deep"}}, "application/json")
	raw, _ = io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("deep testforge generate: want 202, got %d (%s)", res.StatusCode, string(raw))
	}
	assertNoModelExposure(t, "deep testforge generate JSON", string(raw))

	org, _ = srv.accounts.Org(ctx, pOwner.OrgID)
	if got := org.EffectiveAICreditsUsed(time.Now().UTC()); got != 7 {
		t.Fatalf("expected 7 AI credits used after deep TestForge (+4), got %d", got)
	}
	mu.Lock()
	tfCall := vertexCalls[len(vertexCalls)-1]
	mu.Unlock()
	if !strings.Contains(tfCall.Path, "/models/gemini-4-neon:generateContent") {
		t.Fatalf("expected deep TestForge to call gemini-4-neon, got %s", tfCall.Path)
	}
	if tfCall.MaxOutputTokens != 6144 {
		t.Fatalf("expected TestForge maxOutputTokens=6144, got %v", tfCall.MaxOutputTokens)
	}

	// 6. Deep Aegis run: routes to gemini-4-neon, sets MEDIA_RESOLUTION_MEDIUM, debits 4 credits (7 -> 11).
	res = doAuthed(http.MethodPost, "/app/marketplace/aegis/"+sessionID+"/generate", url.Values{"analysis_depth": {"deep"}}, "application/json")
	raw, _ = io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("deep aegis generate: want 202, got %d (%s)", res.StatusCode, string(raw))
	}
	assertNoModelExposure(t, "deep aegis generate JSON", string(raw))
	org, _ = srv.accounts.Org(ctx, pOwner.OrgID)
	if got := org.EffectiveAICreditsUsed(time.Now().UTC()); got != 11 {
		t.Fatalf("expected 11 AI credits used after deep Aegis (+4), got %d", got)
	}
	mu.Lock()
	aegisCall := vertexCalls[len(vertexCalls)-1]
	mu.Unlock()
	if !strings.Contains(aegisCall.Path, "/models/gemini-4-neon:generateContent") {
		t.Fatalf("expected deep Aegis to call gemini-4-neon, got %s", aegisCall.Path)
	}
	if aegisCall.MediaResolution != "MEDIA_RESOLUTION_MEDIUM" {
		t.Fatalf("expected Aegis multimodal mediaResolution=MEDIA_RESOLUTION_MEDIUM, got %q", aegisCall.MediaResolution)
	}

	// 7. Deep ADR run: routes to gemini-4-neon, debits 2 credits (11 -> 13).
	res = doAuthed(http.MethodPost, "/app/marketplace/adr/"+sessionID+"/generate", url.Values{"analysis_depth": {"deep"}}, "application/json")
	raw, _ = io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("deep adr generate: want 200, got %d (%s)", res.StatusCode, string(raw))
	}
	assertNoModelExposure(t, "deep adr generate JSON", string(raw))
	org, _ = srv.accounts.Org(ctx, pOwner.OrgID)
	if got := org.EffectiveAICreditsUsed(time.Now().UTC()); got != 13 {
		t.Fatalf("expected 13 AI credits used after deep ADR (+2), got %d", got)
	}
	mu.Lock()
	loreCall := vertexCalls[len(vertexCalls)-1]
	mu.Unlock()
	if !strings.Contains(loreCall.Path, "/models/gemini-4-neon:generateContent") {
		t.Fatalf("expected deep ADR to call gemini-4-neon, got %s", loreCall.Path)
	}

	// 8. Quota boundary: exhaust org to 149/150 credits; Deep LastLook (2 cr) must be rejected (402),
	// while Standard LastLook (1 cr) succeeds!
	_, _, _, _ = srv.accounts.RecordOrgAICreditUsage(ctx, pOwner.OrgID, 136, time.Now().UTC()) // 13 + 136 = 149
	res = doAuthed(http.MethodPost, "/app/marketplace/lastlook/"+sessionID+"/generate", url.Values{"analysis_depth": {"deep"}}, "application/json")
	res.Body.Close()
	if res.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("expected 402 when 1 credit remains and deep LastLook needs 2, got %d", res.StatusCode)
	}
	res = doAuthed(http.MethodPost, "/app/marketplace/lastlook/"+sessionID+"/generate", url.Values{"analysis_depth": {"standard"}}, "application/json")
	res.Body.Close()
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("expected 202 when 1 credit remains and standard LastLook needs 1, got %d", res.StatusCode)
	}

	// 9. Verify previously uncapped plugins (DebtRadar, SchemaWatch, Stride) enforce maxOutputTokens=4096.
	snap := marketplace.SessionSnapshotV1{
		OrgID:     pOwner.OrgID,
		SessionID: sessionID,
		Title:     "Cap check",
		Runs: []marketplace.SnapshotRun{
			{
				RunID:  runID,
				Prompt: "Verify caps",
				Traces: []marketplace.SnapshotTrace{
					{ID: "t1", Kind: "tool_call", ToolName: "edit_file", Args: `{"file_path":"a.go","old_string":"x","new_string":"y"}`},
				},
			},
		},
	}
	if _, err := debtradar.NewGenerator(debtradar.VertexConfig{ProjectID: "p", Location: "global", Endpoint: vertexMock.URL, APIKey: "k"}).Generate(ctx, snap); err != nil {
		t.Fatal(err)
	}
	if _, err := schemawatch.NewGenerator(schemawatch.VertexConfig{ProjectID: "p", Location: "global", Endpoint: vertexMock.URL, APIKey: "k"}).Generate(ctx, snap); err != nil {
		t.Fatal(err)
	}
	if _, err := stride.NewGenerator(stride.VertexConfig{ProjectID: "p", Location: "global", Endpoint: vertexMock.URL, APIKey: "k"}).Generate(ctx, snap); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	tail := vertexCalls[len(vertexCalls)-3:]
	mu.Unlock()
	for i, c := range tail {
		if c.MaxOutputTokens != 4096 {
			t.Fatalf("uncapped plugin #%d expected maxOutputTokens=4096, got %v", i, c.MaxOutputTokens)
		}
	}

	if auditplugins.DefaultDeepVertexModel != "gemini-4-neon" {
		t.Fatalf("unexpected auditplugins deep model constant: %s", auditplugins.DefaultDeepVertexModel)
	}
}
