//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/server/ee/auditplugins"
	"github.com/23Step/23step/server/internal/lastlook"
	"github.com/23Step/23step/server/ee/debtradar"
	"github.com/23Step/23step/server/ee/guidecraft"
	"github.com/23Step/23step/server/ee/lore"
	"github.com/23Step/23step/server/ee/schemawatch"
	"github.com/23Step/23step/server/ee/shiplog"
	"github.com/23Step/23step/server/ee/stride"
	"github.com/23Step/23step/server/ee/techradar"
	"github.com/23Step/23step/server/internal/tenant"
	"github.com/23Step/23step/server/ee/testforge"
)

func TestHumanAndMCPPluginCollaborationAndSeparateAPIKeys(t *testing.T) {
	srv, err := New(Config{
		Token:        testToken,
		MediaKey:     testMediaKey,
		Storage:      "local",
		LocalDir:     t.TempDir(),
		OwnerEmail:   testOwner,
		Team:         testMember,
		GoogleClient: "test-client.apps.googleusercontent.com",
		ServeMCP:     "1",
		ServeApp:     "1",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	ctx := context.Background()
	ownerP, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	memberP, err := srv.accounts.PrincipalForEmail(ctx, testMember)
	if err != nil {
		t.Fatal(err)
	}

	// Activate all 8 plugins for the org and seed a ready document in each plugin.
	for _, pid := range tenant.AllCollabPluginIDs {
		if _, err := srv.accounts.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
			OrgID: ownerP.OrgID, PluginID: pid, Status: "active", Enabled: true, EnabledSet: true, IncludedMonthlyDocs: 100,
		}); err != nil {
			t.Fatal(err)
		}
	}

	mustJ := func(v any) string {
		b, _ := json.Marshal(v)
		return string(b)
	}

	_ = srv.accounts.UpsertLastLookDocument(ctx, tenant.LastLookDocument{
		OrgID: ownerP.OrgID, SessionID: "s-collab", Status: "ready", Title: "LastLook Collab Session",
		OwnerEmail: ownerP.Email, Visibility: "org", Discoverability: "org", Verdict: lastlook.VerdictReviewCarefully,
		SectionsJSON: mustJ(lastlook.StructuredLastLook{
			WhatLastLookCaught: []lastlook.FindingItem{
				{Severity: "high", Category: "Test Integrity", Title: "Missing race test on session cache", Evidence: "cache.go"},
			},
		}),
	})
	for _, pid := range []string{tenant.PluginAegis, tenant.PluginAttest} {
		_ = srv.accounts.UpsertAuditDocument(ctx, tenant.AuditDocument{
			OrgID: ownerP.OrgID, PluginID: pid, SessionID: "s-collab", Status: "ready", Title: pid + " Audit",
			OwnerEmail: ownerP.Email, Visibility: "org", Discoverability: "org", Score: 80, Verdict: "Conditional",
			SectionsJSON: mustJ(auditplugins.StructuredAudit{
				Findings: []auditplugins.AuditFinding{
					{ID: "A1", Severity: "medium", Title: pid + " cookie attribute review", Evidence: "auth.go", Remediation: "Set HttpOnly"},
				},
			}),
		})
	}
	_ = srv.accounts.UpsertLoreSync(ctx, tenant.LoreSync{
		OrgID: ownerP.OrgID, SessionID: "s-collab", Status: "ready", Title: "Lore Collab Sync",
		OwnerEmail: ownerP.Email, Visibility: "org", Discoverability: "org", RepoKey: "23step/app", PagesCreated: 1,
		SyncJSON: mustJ(lore.StructuredLoreSync{
			RepoKey: "23step/app",
			Pages:   []lore.LorePageDraft{{Slug: "collab-arch", Category: "Overview", Title: "Collab Arch", Operation: "created", Summary: "Shared tasks & comments"}},
		}),
	})
	_, _ = srv.accounts.UpsertLorePage(ctx, tenant.LorePage{
		OrgID: ownerP.OrgID, RepoKey: "23step/app", Slug: "collab-arch", Title: "Collab Arch",
		Summary: "Shared tasks & comments", OwnerEmail: ownerP.Email, Visibility: "org", Discoverability: "org",
		LastSessionID: "s-collab",
		PageJSON: mustJ(lore.StoredPagePayload{
			Sections: []lore.LorePageSection{{ID: "sec1", Heading: "Overview", Body: "Unified MCP and UI.", Callout: "Keep scopes least-privilege."}},
		}),
	})
	_ = srv.accounts.UpsertStrideDocument(ctx, tenant.StrideDocument{
		OrgID: ownerP.OrgID, SessionID: "s-collab", Status: "ready", Title: "Stride Collab",
		OwnerEmail: ownerP.Email, Visibility: "org", Discoverability: "org", Score: 75, Verdict: stride.VerdictTightenGuidance,
		SectionsJSON: mustJ(stride.StructuredStride{
			AgentsMDRules: []stride.AgentsMDRule{{Title: "Parallelize reads", Snippet: "- Batch read_file calls"}},
		}),
	})
	_ = srv.accounts.UpsertSchemaWatchDocument(ctx, tenant.SchemaWatchDocument{
		OrgID: ownerP.OrgID, SessionID: "s-collab", Status: "ready", Title: "SchemaWatch Collab",
		OwnerEmail: ownerP.Email, Visibility: "org", Discoverability: "org", Score: 74, Verdict: schemawatch.VerdictMigrationReview,
		SectionsJSON: mustJ(schemawatch.StructuredSchemaWatch{
			Findings: []schemawatch.ContractFinding{{ID: "SW1", Severity: "medium", Title: "Check index lock", Surface: "plugin_comments", SafeRollout: "Create index"}},
		}),
	})
	_ = srv.accounts.UpsertTestForgeDocument(ctx, tenant.TestForgeDocument{
		OrgID: ownerP.OrgID, SessionID: "s-collab", Status: "ready", Title: "TestForge Collab",
		OwnerEmail: ownerP.Email, Visibility: "org", Discoverability: "org", Score: 88, Verdict: testforge.VerdictReadyToCommit,
		SectionsJSON: mustJ(testforge.StructuredTestForge{
			UnitRunnerCmd: "go test ./...",
			UnitTests:     []testforge.UnitTestCase{{ID: "u1", Title: "TestCollab", TargetTestFile: "collab_test.go", SourceFile: "collab.go", Code: "func TestCollab(t *testing.T){}"}},
		}),
	})
	_ = srv.accounts.UpsertShipLogDocument(ctx, tenant.ShipLogDocument{
		OrgID: ownerP.OrgID, SessionID: "s-collab", Status: "ready", Title: "ShipLog Collab",
		ReleaseHeadline: "Plugin Collab Launch", ChangeKind: "feature",
		OwnerEmail: ownerP.Email, Visibility: "org", Discoverability: "org", RepoKey: "23step/app",
		SectionsJSON: mustJ(shiplog.StructuredShipLog{
			ReleaseHeadline: "Plugin Collab Launch",
			Engineering:     shiplog.TechnicalUpgradeNotes{RolloutChecklist: []string{"Smoke test /mcp/plugins"}},
		}),
	})
	_ = srv.accounts.UpsertDebtRadarDocument(ctx, tenant.DebtRadarDocument{
		OrgID: ownerP.OrgID, SessionID: "s-collab", Status: "ready", Title: "DebtRadar Collab",
		OwnerEmail: ownerP.Email, Visibility: "org", Discoverability: "org", Score: 72, Verdict: debtradar.VerdictTriage,
		SectionsJSON: mustJ(debtradar.StructuredDebtRadar{
			Confessions: []debtradar.ConfessionItem{{ID: "D1", Severity: "high", Category: "Unlogged Workaround", CodeOutcome: "Hardcoded retry", WhyRisky: "Retry storm", Remediation: "Add jitter"}},
		}),
	})
	_ = srv.accounts.UpsertGuideCraftDocument(ctx, tenant.GuideCraftDocument{
		OrgID: ownerP.OrgID, SessionID: "s-collab", Status: "ready", Title: "GuideCraft Collab",
		OwnerEmail: ownerP.Email, Visibility: "org", Discoverability: "org", ReadinessScore: 92, Verdict: guidecraft.VerdictPublishReady,
		SectionsJSON: mustJ(guidecraft.StructuredGuide{
			GuideTitle:      "Plugin MCP Setup",
			Steps:           []guidecraft.GuideStep{{StepNumber: 1, Title: "Open Keys", CustomerInstruction: "Click Create API key", ExpectedResult: "Key minted"}},
			Troubleshooting: []guidecraft.TroubleshootingItem{{Symptom: "403 error", Cause: "Missing scope", Resolution: "Select plugins:read"}},
		}),
	})
	_ = srv.accounts.UpsertTechRadarSweep(ctx, tenant.TechRadarSweep{
		OrgID: ownerP.OrgID, SessionID: "s-collab", Status: "ready", Title: "TechRadar Collab Sweep",
		OwnerEmail: ownerP.Email, Visibility: "org", Discoverability: "org", RepoKey: "23step/app", BlipsCreated: 1,
		SweepJSON: mustJ(techradar.StructuredTechRadarSweep{
			RepoKey: "23step/app",
			Blips:   []techradar.RadarBlipDraft{{TechKey: "temporal", Name: "Temporal", Quadrant: techradar.QuadPlatforms, Ring: techradar.RingPrototyping, Movement: "new", Confidence: 88, Summary: "Workflow engine"}},
		}),
	})
	_, _ = srv.accounts.UpsertTechRadarBlip(ctx, tenant.TechRadarBlip{
		OrgID: ownerP.OrgID, TechKey: "temporal", Name: "Temporal", Quadrant: techradar.QuadPlatforms, Ring: techradar.RingPrototyping,
		Movement: "new", Confidence: 88, Summary: "Workflow engine", OwnerEmail: ownerP.Email, Visibility: "org", Discoverability: "org",
		LastSessionID: "s-collab", LastRepoKey: "23step/app",
	})

	// 1. Verify /app/keys/new pre-fills separate Plugin MCP scopes & mints a working Plugin MCP key via POST /app/keys.
	keyPageReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/keys/new?scopes=plugins%3Aread+plugins%3Acomment+plugins%3Atasks", nil)
	keyPageReq.AddCookie(stepCookie(testOwner))
	keyPageResp, err := http.DefaultClient.Do(keyPageReq)
	if err != nil {
		t.Fatal(err)
	}
	keyPageHTML := readBody(t, keyPageResp)
	if keyPageResp.StatusCode != http.StatusOK || !strings.Contains(keyPageHTML, `value="23step-plugin-mcp"`) || !strings.Contains(keyPageHTML, `value="plugins:read plugins:comment plugins:tasks"`) {
		t.Fatalf("/app/keys/new plugin prefill failed: status=%d\n%s", keyPageResp.StatusCode, keyPageHTML)
	}

	mintBody, _ := json.Marshal(map[string]any{
		"name":   "ci-plugin-mcp",
		"scopes": []string{"plugins:read", "plugins:comment", "plugins:tasks"},
	})
	mintReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/keys", bytes.NewReader(mintBody))
	mintReq.Header.Set("Content-Type", "application/json")
	mintReq.Header.Set("Sec-Fetch-Site", "same-origin")
	mintReq.AddCookie(stepCookie(testOwner))
	mintResp, err := http.DefaultClient.Do(mintReq)
	if err != nil {
		t.Fatal(err)
	}
	var minted struct {
		Token  string   `json:"token"`
		Scopes []string `json:"scopes"`
	}
	if err := json.NewDecoder(mintResp.Body).Decode(&minted); err != nil {
		t.Fatal(err)
	}
	_ = mintResp.Body.Close()
	if mintResp.StatusCode != http.StatusCreated || !strings.HasPrefix(minted.Token, "st_") || len(minted.Scopes) != 3 {
		t.Fatalf("POST /app/keys plugin scopes failed: status=%d minted=%+v", mintResp.StatusCode, minted)
	}

	// 2. Human posts a comment via Web UI HTTP endpoint; MCP agent posts a reply & marks task done over /mcp/plugins/lastlook!
	humanCommentPayload := `{"target_id":"s-collab","task_id":"lastlook-finding-1","text":"Please add -race coverage to this test before merging."}`
	hcReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/marketplace/plugins/lastlook/docs/s-collab/comments", strings.NewReader(humanCommentPayload))
	hcReq.Header.Set("Content-Type", "application/json")
	hcReq.Header.Set("Sec-Fetch-Site", "same-origin")
	hcReq.AddCookie(stepCookie(testMember))
	hcResp, err := http.DefaultClient.Do(hcReq)
	if err != nil {
		t.Fatal(err)
	}
	var hcData struct {
		OK          bool                 `json:"ok"`
		AuthorBadge string               `json:"author_badge"`
		Comment     tenant.PluginComment `json:"comment"`
	}
	_ = json.NewDecoder(hcResp.Body).Decode(&hcData)
	_ = hcResp.Body.Close()
	if hcResp.StatusCode != http.StatusCreated || !hcData.OK || hcData.AuthorBadge != "Human" || hcData.Comment.AuthorKind != "human" {
		t.Fatalf("human comment failed: status=%d data=%+v", hcResp.StatusCode, hcData)
	}

	// Cross-site session comment without same-origin must be blocked!
	csrfReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/marketplace/plugins/lastlook/docs/s-collab/comments", strings.NewReader(humanCommentPayload))
	csrfReq.Header.Set("Content-Type", "application/json")
	csrfReq.Header.Set("Sec-Fetch-Site", "cross-site")
	csrfReq.AddCookie(stepCookie(testMember))
	csrfResp, err := http.DefaultClient.Do(csrfReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = csrfResp.Body.Close()
	if csrfResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected cross-site session comment to return 403, got %d", csrfResp.StatusCode)
	}

	// MCP agent posts a comment and completes lastlook-finding-1 using the minted Plugin MCP key on /mcp/plugins/lastlook!
	for _, rpcCall := range []map[string]any{
		{
			"jsonrpc": "2.0", "id": 1, "method": "tools/call",
			"params": map[string]any{
				"name": "comment_plugin",
				"arguments": map[string]any{
					"id":      "s-collab",
					"task_id": "lastlook-finding-1",
					"text":    "Added TestSessionCacheConcurrent under go test -race.",
				},
			},
		},
		{
			"jsonrpc": "2.0", "id": 2, "method": "tools/call",
			"params": map[string]any{
				"name": "complete_plugin_task",
				"arguments": map[string]any{
					"id":      "s-collab",
					"task_id": "lastlook-finding-1",
					"done":    true,
					"note":    "Verified with go test -race -count=10",
				},
			},
		},
	} {
		rawRPC, _ := json.Marshal(rpcCall)
		mReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/mcp/plugins/lastlook", bytes.NewReader(rawRPC))
		mReq.Header.Set("Authorization", "Bearer "+minted.Token)
		mReq.Header.Set("Content-Type", "application/json")
		mResp, err := http.DefaultClient.Do(mReq)
		if err != nil {
			t.Fatal(err)
		}
		mBody := readBody(t, mResp)
		if mResp.StatusCode != http.StatusOK || strings.Contains(mBody, `"isError":true`) {
			t.Fatalf("MCP plugin call failed: status=%d body=%s", mResp.StatusCode, mBody)
		}
	}

	// 3. Human toggles Stride task done over HTTP UI endpoint.
	htReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/marketplace/plugins/stride/docs/s-collab/tasks/stride-rule-1", strings.NewReader(`{"target_id":"s-collab","done":true,"note":"Merged into AGENTS.md"}`))
	htReq.Header.Set("Content-Type", "application/json")
	htReq.Header.Set("Sec-Fetch-Site", "same-origin")
	htReq.AddCookie(stepCookie(testOwner))
	htResp, err := http.DefaultClient.Do(htReq)
	if err != nil {
		t.Fatal(err)
	}
	htBody := readBody(t, htResp)
	if htResp.StatusCode != http.StatusOK || !strings.Contains(htBody, `"done":true`) {
		t.Fatalf("human task toggle failed: status=%d body=%s", htResp.StatusCode, htBody)
	}

	// 4. Verify HTML reader pages across ALL 8 plugins render the shared Tasks, Ready-Made Prompts & Discussion UI!
	docURLs := []struct {
		plugin string
		path   string
		want   string
	}{
		{"lastlook", "/app/marketplace/lastlook/s-collab", "Added TestSessionCacheConcurrent under go test -race."},
		{"aegis", "/app/marketplace/aegis/s-collab", "aegis-a1"},
		{"attest", "/app/marketplace/attest/s-collab", "attest-a1"},
		{"lore_sync", "/app/marketplace/lore/s-collab", "lore-page-collab-arch"},
		{"lore_wiki", "/app/marketplace/lore?repo=" + url.QueryEscape("23step/app") + "&page=collab-arch", "lore-callout-1"},
		{"stride", "/app/marketplace/stride/s-collab", "stride-rule-1"},
		{"schemawatch", "/app/marketplace/schemawatch/s-collab", "sw-sw1"},
		{"testforge", "/app/marketplace/testforge/s-collab", "tf-unit-u1"},
		{"shiplog", "/app/marketplace/shiplog/s-collab", "shiplog-rollout-1"},
		{"debtradar", "/app/marketplace/debtradar/s-collab", "dr-confession-d1"},
		{"guidecraft", "/app/marketplace/guidecraft/s-collab", "gc-troubleshoot-1"},
		{"techradar_sweep", "/app/marketplace/techradar/s-collab", "tr-blip-temporal"},
		{"techradar_sonar", "/app/marketplace/techradar?blip=temporal", "tr-blip-eval-temporal"},
	}

	for _, check := range docURLs {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+check.path, nil)
		req.Header.Set("Accept", "text/html")
		req.AddCookie(stepCookie(testOwner))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		html := readBody(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s = %d", check.path, resp.StatusCode)
		}
		for _, needle := range []string{`id="sec-plugin-collab"`, `Copy Prompt`, `data-plugin-comment-form`, check.want} {
			if !strings.Contains(html, needle) {
				t.Fatalf("HTML page %s (%s) missing %q", check.plugin, check.path, needle)
			}
		}
	}

	// Verify LastLook HTML specifically shows both Human and MCP pills and 1 / 1 tasks done!
	lastlookReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/marketplace/lastlook/s-collab", nil)
	lastlookReq.Header.Set("Accept", "text/html")
	lastlookReq.AddCookie(stepCookie(testOwner))
	lastlookResp, err := http.DefaultClient.Do(lastlookReq)
	if err != nil {
		t.Fatal(err)
	}
	lastlookHTML := readBody(t, lastlookResp)
	for _, needle := range []string{`1 / 1 tasks done`, `2 comments`, `>Human<`, `>MCP<`} {
		if !strings.Contains(lastlookHTML, needle) {
			t.Fatalf("LastLook collab HTML missing %q", needle)
		}
	}

	// 5. Verify comment deletion permissions: member can delete their own comment; non-owner non-admin cannot delete another user's comment.
	_, _ = srv.accounts.AddPluginComment(ctx, ownerP.OrgID, ownerP, "lastlook", "s-collab", "", "Owner note", false)
	commentsBefore, _ := srv.accounts.ListPluginComments(ctx, ownerP.OrgID, "lastlook", "s-collab")
	var ownerCommentID string
	for _, c := range commentsBefore {
		if c.Text == "Owner note" {
			ownerCommentID = c.ID
		}
	}
	if ownerCommentID == "" {
		t.Fatal("missing owner comment")
	}

	// Member (non-admin) attempting to delete owner's comment gets 403.
	delDeniedReq, _ := http.NewRequest(http.MethodDelete, ts.URL+"/app/marketplace/plugins/lastlook/docs/s-collab/comments/"+ownerCommentID+"?target_id=s-collab", nil)
	delDeniedReq.Header.Set("Sec-Fetch-Site", "same-origin")
	delDeniedReq.AddCookie(stepCookie(memberP.Email))
	delDeniedResp, err := http.DefaultClient.Do(delDeniedReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = delDeniedResp.Body.Close()
	if delDeniedResp.StatusCode != http.StatusForbidden {
		t.Fatalf("member deleting owner comment got %d, want 403", delDeniedResp.StatusCode)
	}

	// Member deleting their own comment succeeds (200).
	delOwnReq, _ := http.NewRequest(http.MethodDelete, ts.URL+"/app/marketplace/plugins/lastlook/docs/s-collab/comments/"+hcData.Comment.ID+"?target_id=s-collab", nil)
	delOwnReq.Header.Set("Sec-Fetch-Site", "same-origin")
	delOwnReq.AddCookie(stepCookie(memberP.Email))
	delOwnResp, err := http.DefaultClient.Do(delOwnReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = delOwnResp.Body.Close()
	if delOwnResp.StatusCode != http.StatusOK {
		t.Fatalf("member deleting own comment got %d, want 200", delOwnResp.StatusCode)
	}
}

func TestPluginCollabBrowserFlow(t *testing.T) {
	t.Parallel()
	requireChrome(t)
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner, Team: testMember,
		GoogleClient: "test-client.apps.googleusercontent.com",
		ServeMCP:     "1", ServeApp: "1",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	ctx := context.Background()
	ownerP, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = srv.accounts.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
		OrgID: ownerP.OrgID, PluginID: tenant.PluginLastLook, Status: "active", Enabled: true, EnabledSet: true, IncludedMonthlyDocs: 100,
	})
	sectionsRaw, _ := json.Marshal(lastlook.StructuredLastLook{
		WhatLastLookCaught: []lastlook.FindingItem{
			{
				Severity: "high",
				Category: "Concurrency",
				Title:    "Guard refresh mutex under concurrent 401 retries",
				Evidence: "internal/auth/refresh.go:88",
			},
		},
	})
	if err := srv.accounts.UpsertLastLookDocument(ctx, tenant.LastLookDocument{
		OrgID: ownerP.OrgID, SessionID: "s-browser-collab", Status: "ready",
		Title: "Token Refresh Audit", OwnerEmail: ownerP.Email,
		Visibility: "org", Discoverability: "org", Verdict: lastlook.VerdictReviewCarefully,
		SectionsJSON: string(sectionsRaw),
	}); err != nil {
		t.Fatal(err)
	}

	chromeArgs := []string{"--force-device-scale-factor=1"}
	if ln, lerr := net.Listen("tcp", "127.0.0.1:9222"); lerr == nil {
		_ = ln.Close()
		chromeArgs = append(chromeArgs, "--remote-debugging-address=127.0.0.1", "--remote-debugging-port=9222")
	} else if ln2, lerr2 := net.Listen("tcp", "127.0.0.1:0"); lerr2 == nil {
		freePort := ln2.Addr().(*net.TCPAddr).Port
		_ = ln2.Close()
		chromeArgs = append(chromeArgs, "--remote-debugging-address=127.0.0.1", "--remote-debugging-port="+strconv.Itoa(freePort))
	}
	port, _, logBuf := launchChrome(t, chromeArgs...)
	ws := waitPage(t, port, logBuf)
	setChromeWindow(t, port, ws, 1360, 960)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})

	cdpCall(t, ws, "Page.navigate", map[string]any{
		"url": ts.URL + "/app/marketplace/lastlook/s-browser-collab",
	})
	time.Sleep(500 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.getElementById("sec-plugin-collab")`)

	evalJS(t, ws, `document.getElementById("sec-plugin-collab").scrollIntoView({behavior:"instant", block:"start"})`)
	evalJS(t, ws, `document.querySelector(".plugin-prompt-details").open = true`)
	time.Sleep(1100 * time.Millisecond)

	// Toggle task done via live browser click.
	evalJS(t, ws, `document.querySelector("[data-task-toggle]").click()`)
	waitJS(t, ws, `document.querySelector("[data-collab-progress]").textContent.indexOf("1 / 1 tasks done") !== -1`)

	// Submit a human comment via live browser form.
	evalJS(t, ws, `(function(){
		var f = document.querySelector("[data-plugin-comment-form]");
		var ta = f.querySelector("textarea[name='text']");
		ta.value = "Confirmed singleflight group wraps token rotation; ready to merge once CI finishes.";
		f.requestSubmit();
		return "";
	})()`)
	waitJS(t, ws, `document.querySelectorAll(".plugin-comment-item").length === 1`)
	time.Sleep(1100 * time.Millisecond)

	if commentTxt := evalJS(t, ws, `document.querySelector(".plugin-comment-body").textContent`); !strings.Contains(commentTxt, "singleflight group") {
		t.Fatalf("browser comment text = %q", commentTxt)
	}

	// Navigate via the Plugin MCP Key link to verify separate Plugin MCP scope setup & reveal snippet.
	cdpCall(t, ws, "Page.navigate", map[string]any{
		"url": ts.URL + "/app/keys/new?scopes=plugins%3Aread+plugins%3Acomment+plugins%3Atasks",
	})
	time.Sleep(500 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.getElementById("create-key-submit")`)
	if gotScope := evalJS(t, ws, `document.getElementById("create-key-scopes").value`); gotScope != "plugins:read plugins:comment plugins:tasks" {
		t.Fatalf("plugin key scope = %q, want plugins:read plugins:comment plugins:tasks", gotScope)
	}
	time.Sleep(1100 * time.Millisecond)

	evalJS(t, ws, `document.getElementById("create-key-submit").click()`)
	time.Sleep(600 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.getElementById("api-key-token")`)
	evalJS(t, ws, `document.querySelector(".key-save-details").open = true`)
	time.Sleep(1100 * time.Millisecond)

	if pageText := evalJS(t, ws, `document.body.textContent`); !strings.Contains(pageText, "/mcp/plugins") {
		t.Fatalf("expected /mcp/plugins setup snippet on minted plugin key page, got: %s", pageText)
	}
}

func makeSampleLastLookPNG(w, h int) []byte {
	im := image.NewRGBA(image.Rect(0, 0, w, h))
	bg := color.RGBA{R: 15, G: 23, B: 42, A: 255}
	bar := color.RGBA{R: 30, G: 41, B: 59, A: 255}
	accent := color.RGBA{R: 16, G: 185, B: 129, A: 255}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := bg
			if y < 44 {
				c = bar
			} else if y > 90 && y < 150 && x > 60 && x < w-60 {
				c = accent
			}
			im.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, im)
	return buf.Bytes()
}

func TestPluginTextAndMediaAnnotationsHTTPAndMCP(t *testing.T) {
	srv, err := New(Config{
		Token:        testToken,
		MediaKey:     testMediaKey,
		Storage:      "local",
		LocalDir:     t.TempDir(),
		OwnerEmail:   testOwner,
		Team:         testMember,
		GoogleClient: "test-client.apps.googleusercontent.com",
		ServeMCP:     "1",
		ServeApp:     "1",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	ctx := context.Background()
	ownerP, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.accounts.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
		OrgID: ownerP.OrgID, PluginID: tenant.PluginLastLook, Status: "active", Enabled: true, EnabledSet: true, IncludedMonthlyDocs: 100,
	}); err != nil {
		t.Fatal(err)
	}

	sc := lastlook.StructuredLastLook{
		Verdict:       lastlook.VerdictReviewCarefully,
		VerdictReason: "Token refresh needs singleflight lock coverage.",
		TLDR:          "Introduces atomic lock rotation around OAuth refresh tokens to prevent concurrent 401 storms.",
		WhatLastLookCaught: []lastlook.FindingItem{
			{Severity: "high", Category: "Concurrency", Title: "Guard refresh mutex", Evidence: "internal/auth/refresh.go:88"},
		},
		VisualProof: []lastlook.VisualProofItem{
			{RunID: "run_vp_01", Seq: 1, Label: "Login modal", Observation: "Rendered login modal after token refresh"},
		},
		Diagram: lastlook.DiagramSection{
			Title:   "Auth Refresh Flow",
			Caption: "Concurrent callers share one refresh flight",
			Nodes: []lastlook.DiagramNode{
				{ID: "client", Label: "Client", Kind: "actor"},
				{ID: "auth", Label: "Refresh Gate", Kind: "changed"},
			},
			Edges: []lastlook.DiagramEdge{
				{From: "client", To: "auth", Label: "401 retry"},
			},
		},
	}
	rawSC, _ := json.Marshal(sc)
	if err := srv.accounts.UpsertLastLookDocument(ctx, tenant.LastLookDocument{
		OrgID: ownerP.OrgID, SessionID: "s-ann-http", Status: "ready",
		Title: "Atomic Lock Rotation", OwnerEmail: ownerP.Email,
		Visibility: "org", Discoverability: "org", Verdict: lastlook.VerdictReviewCarefully,
		SectionsJSON: string(rawSC),
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Post an inline text-selection comment.
	txtPayload := `{
		"target_id":"s-ann-http",
		"anchor_kind":"text",
		"anchor_id":"sec-tldr",
		"anchor_label":"1. TLDR",
		"selected_text":"atomic lock rotation",
		"selection_start":11,
		"selection_end":31,
		"text":"Verify timeout fallback if upstream stalls."
	}`
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/marketplace/plugins/lastlook/docs/s-ann-http/comments", strings.NewReader(txtPayload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.AddCookie(stepCookie(testOwner))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var txtResp struct {
		OK      bool                 `json:"ok"`
		Comment tenant.PluginComment `json:"comment"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&txtResp)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated || !txtResp.OK || txtResp.Comment.AnchorKind != "text" || txtResp.Comment.SelectedText != "atomic lock rotation" || txtResp.Comment.AnchorID != "sec-tldr" {
		t.Fatalf("text anchored comment failed: status=%d resp=%+v", resp.StatusCode, txtResp)
	}

	// Reject malformed anchor payloads (missing selected_text, out-of-range coords).
	for _, bad := range []string{
		`{"target_id":"s-ann-http","anchor_kind":"text","text":"missing quote"}`,
		`{"target_id":"s-ann-http","anchor_kind":"media","anchor_id":"vp:run_vp_01:1","x":1.5,"y":0.5,"text":"bad x"}`,
		`{"target_id":"s-ann-http","anchor_kind":"bogus","text":"bad kind"}`,
	} {
		bReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/marketplace/plugins/lastlook/docs/s-ann-http/comments", strings.NewReader(bad))
		bReq.Header.Set("Content-Type", "application/json")
		bReq.Header.Set("Sec-Fetch-Site", "same-origin")
		bReq.AddCookie(stepCookie(testOwner))
		bResp, err := http.DefaultClient.Do(bReq)
		if err != nil {
			t.Fatal(err)
		}
		_ = bResp.Body.Close()
		if bResp.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected 400 for %s, got %d", bad, bResp.StatusCode)
		}
	}

	// 2. Post an image pin comment.
	pinPayload := `{
		"target_id":"s-ann-http",
		"anchor_kind":"media",
		"anchor_id":"vp:run_vp_01:1",
		"anchor_label":"Login modal",
		"x":0.42,
		"y":0.67,
		"text":"CTA overlaps footer on narrow screens."
	}`
	pReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/marketplace/plugins/lastlook/docs/s-ann-http/comments", strings.NewReader(pinPayload))
	pReq.Header.Set("Content-Type", "application/json")
	pReq.Header.Set("Sec-Fetch-Site", "same-origin")
	pReq.AddCookie(stepCookie(testMember))
	pResp, err := http.DefaultClient.Do(pReq)
	if err != nil {
		t.Fatal(err)
	}
	var pinResp struct {
		OK      bool                 `json:"ok"`
		Comment tenant.PluginComment `json:"comment"`
	}
	_ = json.NewDecoder(pResp.Body).Decode(&pinResp)
	_ = pResp.Body.Close()
	if pResp.StatusCode != http.StatusCreated || !pinResp.OK || pinResp.Comment.AnchorKind != "media" || pinResp.Comment.X != 0.42 || pinResp.Comment.Y != 0.67 {
		t.Fatalf("media pin comment failed: status=%d resp=%+v", pResp.StatusCode, pinResp)
	}

	// 3. Draw strokes on Visual Proof image via PUT .../media-annotations with If-Match concurrency.
	drawBody := `{
		"target_id":"s-ann-http",
		"media_key":"vp:run_vp_01:1",
		"media_label":"Login modal",
		"strokes":[
			{"tool":"arrow","color":"#7eb6ff","x":0.2,"y":0.3,"x2":0.6,"y2":0.7},
			{"tool":"rect","color":"#f0c14a","x":0.1,"y":0.15,"w":0.4,"h":0.25}
		]
	}`
	dReq, _ := http.NewRequest(http.MethodPut, ts.URL+"/app/marketplace/plugins/lastlook/docs/s-ann-http/media-annotations", strings.NewReader(drawBody))
	dReq.Header.Set("Content-Type", "application/json")
	dReq.Header.Set("If-Match", "0")
	dReq.Header.Set("Sec-Fetch-Site", "same-origin")
	dReq.AddCookie(stepCookie(testOwner))
	dResp, err := http.DefaultClient.Do(dReq)
	if err != nil {
		t.Fatal(err)
	}
	var dData struct {
		OK         bool                         `json:"ok"`
		Annotation tenant.PluginMediaAnnotation `json:"annotation"`
	}
	_ = json.NewDecoder(dResp.Body).Decode(&dData)
	_ = dResp.Body.Close()
	if dResp.StatusCode != http.StatusOK || !dData.OK || dData.Annotation.Version != 1 || len(dData.Annotation.Strokes) != 2 {
		t.Fatalf("PUT media-annotations failed: status=%d data=%+v", dResp.StatusCode, dData)
	}

	// Stale If-Match: 0 must return 412 Precondition Failed with current version 1.
	staleReq, _ := http.NewRequest(http.MethodPut, ts.URL+"/app/marketplace/plugins/lastlook/docs/s-ann-http/media-annotations", strings.NewReader(drawBody))
	staleReq.Header.Set("Content-Type", "application/json")
	staleReq.Header.Set("If-Match", "0")
	staleReq.Header.Set("Sec-Fetch-Site", "same-origin")
	staleReq.AddCookie(stepCookie(testOwner))
	staleResp, err := http.DefaultClient.Do(staleReq)
	if err != nil {
		t.Fatal(err)
	}
	var staleCur tenant.PluginMediaAnnotation
	_ = json.NewDecoder(staleResp.Body).Decode(&staleCur)
	_ = staleResp.Body.Close()
	if staleResp.StatusCode != http.StatusPreconditionFailed || staleCur.Version != 1 {
		t.Fatalf("expected 412 with version 1, got status=%d cur=%+v", staleResp.StatusCode, staleCur)
	}

	// Cross-site PUT must be blocked with 403.
	csrfDrawReq, _ := http.NewRequest(http.MethodPut, ts.URL+"/app/marketplace/plugins/lastlook/docs/s-ann-http/media-annotations", strings.NewReader(drawBody))
	csrfDrawReq.Header.Set("Content-Type", "application/json")
	csrfDrawReq.Header.Set("If-Match", "1")
	csrfDrawReq.Header.Set("Sec-Fetch-Site", "cross-site")
	csrfDrawReq.AddCookie(stepCookie(testOwner))
	csrfDrawResp, err := http.DefaultClient.Do(csrfDrawReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = csrfDrawResp.Body.Close()
	if csrfDrawResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-site media annotation PUT, got %d", csrfDrawResp.StatusCode)
	}

	// 4. Verify GET .../annotations, LastLook JSON, and LastLook HTML expose the anchored comments & strokes.
	annReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/marketplace/plugins/lastlook/docs/s-ann-http/annotations", nil)
	annReq.AddCookie(stepCookie(testOwner))
	annResp, err := http.DefaultClient.Do(annReq)
	if err != nil {
		t.Fatal(err)
	}
	annBody := readBody(t, annResp)
	if annResp.StatusCode != http.StatusOK || !strings.Contains(annBody, `"selected_text":"atomic lock rotation"`) || !strings.Contains(annBody, `"media_key":"vp:run_vp_01:1"`) {
		t.Fatalf("GET annotations failed: status=%d body=%s", annResp.StatusCode, annBody)
	}

	htmlReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/marketplace/lastlook/s-ann-http", nil)
	htmlReq.Header.Set("Accept", "text/html")
	htmlReq.AddCookie(stepCookie(testOwner))
	htmlResp, err := http.DefaultClient.Do(htmlReq)
	if err != nil {
		t.Fatal(err)
	}
	html := readBody(t, htmlResp)
	for _, needle := range []string{
		`data-plugin-collab-data`,
		`data-media-key="vp:run_vp_01:1"`,
		`data-media-key="diagram"`,
		`data-lb-tools`,
		`plugin_collab.`,
		`atomic lock rotation`,
		`2 drawings`,
	} {
		if !strings.Contains(html, needle) {
			t.Fatalf("LastLook HTML missing %q", needle)
		}
	}

	// 5. Verify MCP get_plugin_summary, inspect_plugin_doc(comments), and anchored comment_plugin.
	mcpToken, _, err := srv.accounts.CreateKey(ctx, ownerP, "ann-mcp", []string{tenant.ScopePluginsRead, tenant.ScopePluginsComment})
	if err != nil {
		t.Fatal(err)
	}
	callMCP := func(name string, args map[string]any) string {
		rawRPC, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0", "id": 1, "method": "tools/call",
			"params": map[string]any{"name": name, "arguments": args},
		})
		mReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/mcp/plugins/lastlook", bytes.NewReader(rawRPC))
		mReq.Header.Set("Authorization", "Bearer "+mcpToken)
		mReq.Header.Set("Content-Type", "application/json")
		mResp, err := http.DefaultClient.Do(mReq)
		if err != nil {
			t.Fatal(err)
		}
		body := readBody(t, mResp)
		if mResp.StatusCode != http.StatusOK || strings.Contains(body, `"isError":true`) {
			t.Fatalf("MCP %s failed: status=%d body=%s", name, mResp.StatusCode, body)
		}
		return body
	}

	sumBody := callMCP("get_plugin_summary", map[string]any{"id": "s-ann-http"})
	for _, want := range []string{`"selected_text":"atomic lock rotation"`, `"anchor_kind":"media"`, `"stroke_count":2`, `"vp:run_vp_01:1"`} {
		if !strings.Contains(sumBody, want) {
			t.Fatalf("MCP get_plugin_summary missing %s: %s", want, sumBody)
		}
	}

	inspBody := callMCP("inspect_plugin_doc", map[string]any{"id": "s-ann-http", "section": "comments"})
	if !strings.Contains(inspBody, `"media_annotations"`) || !strings.Contains(inspBody, `"#7eb6ff"`) {
		t.Fatalf("MCP inspect_plugin_doc(comments) missing media_annotations strokes: %s", inspBody)
	}

	replyBody := callMCP("comment_plugin", map[string]any{
		"id":            "s-ann-http",
		"anchor_kind":   "text",
		"anchor_id":     "sec-tldr",
		"anchor_label":  "1. TLDR",
		"selected_text": "atomic lock rotation",
		"text":          "Added 5s context timeout to singleflight refresh call.",
	})
	if !strings.Contains(replyBody, `"anchor_kind":"text"`) || !strings.Contains(replyBody, `"author_kind":"mcp"`) {
		t.Fatalf("MCP anchored comment_plugin failed: %s", replyBody)
	}
}

func TestLastLookInlineTextAndImageDrawingBrowserFlow(t *testing.T) {
	t.Parallel()
	requireChrome(t)
	srv, err := New(Config{
		Token:        testToken,
		MediaKey:     testMediaKey,
		Storage:      "local",
		LocalDir:     t.TempDir(),
		OwnerEmail:   testOwner,
		Team:         testMember,
		GoogleClient: "test-client.apps.googleusercontent.com",
		ServeMCP:     "1",
		ServeApp:     "1",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	ctx := context.Background()
	ownerP, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = srv.accounts.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
		OrgID: ownerP.OrgID, PluginID: tenant.PluginLastLook, Status: "active", Enabled: true, EnabledSet: true, IncludedMonthlyDocs: 100,
	})

	// Seed a real 640x360 PNG frame for Visual Proof (thumb auto-encoded on first request).
	pngBytes := makeSampleLastLookPNG(640, 360)
	const runID = "11111111-2222-4333-8444-555555555555"
	if err := srv.store.SaveFrame(ctx, runID, "", 1, bytes.NewReader(pngBytes), false); err != nil {
		t.Fatal(err)
	}

	sc := lastlook.StructuredLastLook{
		Verdict:       lastlook.VerdictReviewCarefully,
		VerdictReason: "Verify mutex timeout and mobile button padding.",
		TLDR:          "Wraps OAuth token refresh in a singleflight group so concurrent 401 retries share one refresh round trip.",
		WhatLastLookCaught: []lastlook.FindingItem{
			{
				Severity: "high",
				Category: "Concurrency",
				Title:    "Guard refresh mutex under concurrent 401 retries",
				Evidence: "internal/auth/refresh.go:88 lacks context timeout",
			},
		},
		VisualProof: []lastlook.VisualProofItem{
			{
				RunID:       runID,
				Seq:         1,
				Label:       "Auth Settings Banner",
				Observation: "Verified green confirmation banner after refresh retry",
			},
		},
		Diagram: lastlook.DiagramSection{
			Title:   "Token Refresh Pipeline",
			Caption: "Concurrent API calls coalesce inside singleflight",
			Nodes: []lastlook.DiagramNode{
				{ID: "req", Label: "API Request", Kind: "actor"},
				{ID: "sf", Label: "Singleflight Gate", Kind: "changed"},
				{ID: "idp", Label: "OAuth Provider", Kind: "service"},
			},
			Edges: []lastlook.DiagramEdge{
				{From: "req", To: "sf", Label: "401"},
				{From: "sf", To: "idp", Label: "refresh"},
			},
		},
		CodeChanges: []lastlook.CodeChangeItem{
			{
				File:     "internal/auth/refresh.go",
				Action:   "modified",
				Tier:     lastlook.TierMustRead,
				Summary:  "Add singleflight coalescing around token refresh",
				DiffHunk: "@@ -82,4 +82,7 @@\n func refreshToken(ctx context.Context) error {\n+  v, err, _ := refreshGroup.Do(\"refresh\", func() (any, error) {\n+    return exchangeRefreshToken(ctx)\n+  })\n   return err\n }",
			},
		},
	}
	rawSC, _ := json.Marshal(sc)
	if err := srv.accounts.UpsertLastLookDocument(ctx, tenant.LastLookDocument{
		OrgID: ownerP.OrgID, SessionID: "s-ann-browser", Status: "ready",
		Title: "Token Refresh Visual & Inline Review", OwnerEmail: ownerP.Email,
		Visibility: "org", Discoverability: "org", Verdict: lastlook.VerdictReviewCarefully,
		ScreenshotCount: 1,
		SectionsJSON:    string(rawSC),
	}); err != nil {
		t.Fatal(err)
	}

	chromeArgs := []string{"--force-device-scale-factor=1"}
	if ln, lerr := net.Listen("tcp", "127.0.0.1:9222"); lerr == nil {
		_ = ln.Close()
		chromeArgs = append(chromeArgs, "--remote-debugging-address=127.0.0.1", "--remote-debugging-port=9222")
	} else if ln2, lerr2 := net.Listen("tcp", "127.0.0.1:0"); lerr2 == nil {
		freePort := ln2.Addr().(*net.TCPAddr).Port
		_ = ln2.Close()
		chromeArgs = append(chromeArgs, "--remote-debugging-address=127.0.0.1", "--remote-debugging-port="+strconv.Itoa(freePort))
	}
	port, _, logBuf := launchChrome(t, chromeArgs...)
	ws := waitPage(t, port, logBuf)
	setChromeWindow(t, port, ws, 1360, 960)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})

	lastlookURL := ts.URL + "/app/marketplace/lastlook/s-ann-browser"
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": lastlookURL})
	time.Sleep(500 * time.Millisecond)
	ws = waitPage(t, port, logBuf)

	// Wait for sticky Annotation Studio toolbar and Visual Proof image to load.
	waitJS(t, ws, `!!document.querySelector(".plugin-ann-bar [data-tool='arrow']")`)
	waitJS(t, ws, `(function(){var im=document.querySelector(".lastlook-slide.is-active .plugin-media-stage img"); return !!(im && im.complete && im.naturalWidth > 0);})()`)

	// 1. Select text inside 1. TLDR and comment via the floating '+ Comment on selection' popover.
	evalJS(t, ws, `(function(){
		var p = document.querySelector("#sec-tldr .lastlook-lead");
		var tn = p.firstChild;
		var idx = tn.nodeValue.indexOf("singleflight group");
		var r = document.createRange();
		r.setStart(tn, idx);
		r.setEnd(tn, idx + "singleflight group".length);
		var sel = window.getSelection();
		sel.removeAllRanges();
		sel.addRange(r);
		document.dispatchEvent(new MouseEvent("mouseup", {bubbles:true}));
		return "";
	})()`)
	waitJS(t, ws, `!document.querySelector(".plugin-text-sel-pop").hidden && !document.querySelector(".plugin-text-sel-pop .text-sel-trigger").hidden`)
	evalJS(t, ws, `document.querySelector(".plugin-text-sel-pop .text-sel-trigger").click()`)
	waitJS(t, ws, `!document.querySelector(".plugin-text-sel-pop .text-sel-form").hidden`)
	evalJS(t, ws, `(function(){
		var ta = document.querySelector(".plugin-text-sel-pop textarea");
		ta.value = "Make sure the singleflight call uses context.WithoutCancel or a bounded timeout.";
		document.querySelector(".plugin-text-sel-pop .inline-pin-actions .btn-xs:not(.ghost)").click();
		return "";
	})()`)
	waitJS(t, ws, `document.querySelectorAll("#sec-tldr mark.pin-quote-mark").length >= 1`)
	if gotMark := evalJS(t, ws, `document.querySelector("#sec-tldr mark.pin-quote-mark").textContent`); gotMark != "singleflight group" {
		t.Fatalf("TLDR highlight text = %q, want singleflight group", gotMark)
	}

	// 2. Select text inside 5. Code Changes diff and comment on it.
	evalJS(t, ws, `(function(){
		var el = document.querySelector("#sec-code-changes .lastlook-diff-pre");
		el.scrollIntoView({behavior:"instant", block:"center"});
		var walker = document.createTreeWalker(el, NodeFilter.SHOW_TEXT, null);
		var node;
		while ((node = walker.nextNode())) {
			var at = node.nodeValue.indexOf("exchangeRefreshToken");
			if (at >= 0) {
				var r = document.createRange();
				r.setStart(node, at);
				r.setEnd(node, at + "exchangeRefreshToken".length);
				var sel = window.getSelection();
				sel.removeAllRanges();
				sel.addRange(r);
				document.dispatchEvent(new MouseEvent("mouseup", {bubbles:true}));
				return "ok";
			}
		}
		return "not-found";
	})()`)
	waitJS(t, ws, `!document.querySelector(".plugin-text-sel-pop").hidden`)
	evalJS(t, ws, `document.querySelector(".plugin-text-sel-pop .text-sel-trigger").click()`)
	waitJS(t, ws, `!document.querySelector(".plugin-text-sel-pop .text-sel-form").hidden`)
	evalJS(t, ws, `(function(){
		var ta = document.querySelector(".plugin-text-sel-pop textarea");
		ta.value = "Propagate trace span into exchangeRefreshToken.";
		document.querySelector(".plugin-text-sel-pop .inline-pin-actions .btn-xs:not(.ghost)").click();
		return "";
	})()`)
	waitJS(t, ws, `document.querySelectorAll("#sec-code-changes mark.pin-quote-mark").length >= 1`)

	// 3. Draw an Arrow directly on the Visual Proof screenshot in the Slider!
	evalJS(t, ws, `(function(){
		document.getElementById("sec-visual").scrollIntoView({behavior:"instant", block:"center"});
		document.querySelector(".plugin-ann-bar [data-tool='arrow']").click();
		document.querySelector(".plugin-ann-bar .swatch[data-color='#7eb6ff']").click();
		var st = document.querySelector(".lastlook-slide.is-active .plugin-media-stage");
		var r = st.getBoundingClientRect();
		st.dispatchEvent(new PointerEvent("pointerdown", {bubbles:true, cancelable:true, pointerId:1, button:0, clientX:r.left + r.width*0.2, clientY:r.top + r.height*0.3}));
		st.dispatchEvent(new PointerEvent("pointermove", {bubbles:true, cancelable:true, pointerId:1, clientX:r.left + r.width*0.65, clientY:r.top + r.height*0.55}));
		st.dispatchEvent(new PointerEvent("pointerup", {bubbles:true, cancelable:true, pointerId:1, clientX:r.left + r.width*0.65, clientY:r.top + r.height*0.55}));
		return "";
	})()`)
	waitJS(t, ws, `document.querySelectorAll(".lastlook-slide.is-active .entry-ink-svg [data-stroke-idx]").length >= 1`)

	// 4. Pin a comment directly on the Visual Proof screenshot!
	evalJS(t, ws, `(function(){
		document.querySelector(".plugin-ann-bar [data-tool='pin']").click();
		var st = document.querySelector(".lastlook-slide.is-active .plugin-media-stage");
		var r = st.getBoundingClientRect();
		st.dispatchEvent(new PointerEvent("pointerdown", {bubbles:true, cancelable:true, pointerId:2, button:0, clientX:r.left + r.width*0.45, clientY:r.top + r.height*0.55}));
		return "";
	})()`)
	waitJS(t, ws, `!!document.querySelector(".lastlook-slide.is-active .inline-pin-pop textarea")`)
	evalJS(t, ws, `(function(){
		var ta = document.querySelector(".lastlook-slide.is-active .inline-pin-pop textarea");
		ta.value = "Banner contrast is great; add close icon here.";
		document.querySelector(".lastlook-slide.is-active .inline-pin-pop [data-inline-pin-save]").click();
		return "";
	})()`)
	waitJS(t, ws, `document.querySelectorAll(".lastlook-slide.is-active .entry-pin-dot").length === 1`)

	// 5. Open fullscreen Lightbox and verify the arrow + pin sync, and clicking pin opens popover inside <dialog open>!
	evalJS(t, ws, `document.querySelector(".plugin-ann-bar [data-tool='select']").click(); document.querySelector("[data-open-lightbox]").click();`)
	waitJS(t, ws, `!!document.querySelector("#lastlook-lightbox[open]")`)
	waitJS(t, ws, `document.querySelectorAll("#lastlook-lightbox .entry-ink-svg [data-stroke-idx]").length >= 1 && document.querySelectorAll("#lastlook-lightbox .entry-pin-dot").length === 1`)
	evalJS(t, ws, `document.querySelector("#lastlook-lightbox .entry-pin-dot").click()`)
	waitJS(t, ws, `!!document.querySelector("#lastlook-lightbox[open] .plugin-ann-popover")`)
	if popTxt := evalJS(t, ws, `document.querySelector("#lastlook-lightbox[open] .plugin-ann-popover").textContent`); !strings.Contains(popTxt, "add close icon here") {
		t.Fatalf("lightbox pin popover missing comment text: %q", popTxt)
	}
	time.Sleep(1100 * time.Millisecond)
	evalJS(t, ws, `document.querySelector("#lastlook-lightbox [data-lb-close]").click()`)

	// 6. Draw a Rectangle directly on the Section 4 Diagram SVG!
	evalJS(t, ws, `(function(){
		document.getElementById("sec-diagram").scrollIntoView({behavior:"instant", block:"center"});
		document.querySelector(".plugin-ann-bar [data-tool='rect']").click();
		document.querySelector(".plugin-ann-bar .swatch[data-color='#f0c14a']").click();
		var st = document.querySelector("#sec-diagram .plugin-media-stage");
		var r = st.getBoundingClientRect();
		st.dispatchEvent(new PointerEvent("pointerdown", {bubbles:true, cancelable:true, pointerId:3, button:0, clientX:r.left + r.width*0.18, clientY:r.top + r.height*0.2}));
		st.dispatchEvent(new PointerEvent("pointermove", {bubbles:true, cancelable:true, pointerId:3, clientX:r.left + r.width*0.58, clientY:r.top + r.height*0.75}));
		st.dispatchEvent(new PointerEvent("pointerup", {bubbles:true, cancelable:true, pointerId:3, clientX:r.left + r.width*0.58, clientY:r.top + r.height*0.75}));
		return "";
	})()`)
	waitJS(t, ws, `document.querySelectorAll("#sec-diagram .entry-ink-svg [data-stroke-idx]").length >= 1`)
	time.Sleep(500 * time.Millisecond)

	// 7. Reload the page from scratch and verify EVERY text highlight, image pin, image drawing, and diagram drawing persists!
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": lastlookURL})
	time.Sleep(500 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.querySelectorAll("#sec-tldr mark.pin-quote-mark").length >= 1`)
	waitJS(t, ws, `document.querySelectorAll("#sec-code-changes mark.pin-quote-mark").length >= 1`)
	waitJS(t, ws, `document.querySelectorAll(".lastlook-slide.is-active .entry-ink-svg [data-stroke-idx]").length >= 1`)
	waitJS(t, ws, `document.querySelectorAll(".lastlook-slide.is-active .entry-pin-dot").length === 1`)
	waitJS(t, ws, `document.querySelectorAll("#sec-diagram .entry-ink-svg [data-stroke-idx]").length >= 1`)

	// Open the toolbar 'Comments & shapes' drawer and verify 3 comments + 2 drawings = 5 items.
	evalJS(t, ws, `document.querySelector("[data-ann-drawer-toggle]").click()`)
	waitJS(t, ws, `document.querySelectorAll(".plugin-ann-drawer-row").length === 5`)
	time.Sleep(1100 * time.Millisecond)

	// Click the TLDR highlight and delete its comment via the inline popover; verify mark unwraps cleanly.
	evalJS(t, ws, `document.querySelector("#sec-tldr mark.pin-quote-mark").click()`)
	waitJS(t, ws, `!!document.querySelector(".plugin-ann-popover .danger-ghost")`)
	evalJS(t, ws, `document.querySelector(".plugin-ann-popover .danger-ghost").click()`)
	waitJS(t, ws, `document.querySelectorAll("#sec-tldr mark.pin-quote-mark").length === 0`)
	waitJS(t, ws, `document.querySelectorAll(".plugin-ann-drawer-row").length === 4`)
}
