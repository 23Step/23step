//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise

package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/ee/skilled"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestSkilledOnDemandMultiSessionHarnessesExportsAndBrowserE2E(t *testing.T) {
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
	pOwner, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	pMember, err := srv.accounts.PrincipalForEmail(ctx, testMember)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.SetPlan(ctx, pOwner.OrgID, "pro", "active", "cus_skilled_1", "sub_pro_skilled"); err != nil {
		t.Fatal(err)
	}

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

	// Seed an initial completed session BEFORE enabling Skilled to prove subscribing never backfills Skilled.
	seedSession := func(sessionID, title, harness, repo, branch, prompt1, correction, failCmd, passCmd string) {
		t.Helper()
		cRes := mpBearerReq(t, http.MethodPost, ts.URL+"/runs",
			fmt.Sprintf(`{"run_name":%q,"session_id":%q,"prompt":%q,"git_repo":%q,"git_branch":%q,"screen_w":1280,"screen_h":800,"scale":1}`,
				title, sessionID, prompt1, repo, branch))
		var created contract.CreateRunResponse
		_ = json.NewDecoder(cRes.Body).Decode(&created)
		cRes.Body.Close()
		if created.RunID == "" {
			t.Fatalf("failed to create run for %s", sessionID)
		}
		now := time.Now().UTC()
		_ = srv.accounts.InsertTraceEvents(ctx, pOwner, []tenant.TraceEvent{
			{
				ID: "tr_" + sessionID + "_1", RunID: created.RunID, Kind: "user_prompt",
				Ts: now.Format(time.RFC3339Nano), TsUnix: now.UnixNano(),
				Harness: harness, Model: "claude-sonnet-4-5", Text: prompt1,
			},
			{
				ID: "tr_" + sessionID + "_2", RunID: created.RunID, Kind: "user_prompt",
				Ts: now.Add(time.Second).Format(time.RFC3339Nano), TsUnix: now.Add(time.Second).UnixNano(),
				Harness: harness, Model: "claude-sonnet-4-5", Text: correction,
			},
			{
				ID: "tr_" + sessionID + "_3", RunID: created.RunID, Kind: "tool_call",
				Ts: now.Add(2 * time.Second).Format(time.RFC3339Nano), TsUnix: now.Add(2 * time.Second).UnixNano(),
				Harness: harness, ToolName: "edit_file",
				Args: `{"Path":"web-app/internal/tenant/schema.go","Target":"// old","Replacement":"// updated in /Users/alice/dev/repo"}`,
			},
		})
		mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/commands",
			fmt.Sprintf(`{"seq":1,"command":%q,"exit_code":1,"started_at":"2026-11-28T10:00:00Z","duration_ms":300}`, failCmd)).Body.Close()
		mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/commands",
			fmt.Sprintf(`{"seq":2,"command":%q,"exit_code":0,"started_at":"2026-11-28T10:01:00Z","duration_ms":650}`, passCmd)).Body.Close()
		mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()
	}

	seedSession(
		"sess_skilled_1",
		"Add Postgres RLS table migration",
		"claude-code",
		"23Step/23Step.com",
		"feat/rls-v50",
		"Add a new tenant table with Postgres RLS policies and migration v50",
		"Wait, never drop existing columns in place; always use additive ALTER TABLE and FORCE ROW LEVEL SECURITY",
		"go test ./internal/tenant -run TestMigrate",
		"go test ./internal/tenant/...",
	)

	// 1. Verify Catalog displays Skilled with 2 AI credits / skill and On-demand badge.
	catRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/catalog", "", testOwner)
	catHTML := readBody(t, catRes)
	if catRes.StatusCode != http.StatusOK {
		t.Fatalf("catalog status %d", catRes.StatusCode)
	}
	for _, want := range []string{
		`data-plugin-tile="skilled"`,
		"Skilled",
		"2 AI credits / skill",
	} {
		if !strings.Contains(catHTML, want) {
			t.Fatalf("catalog HTML missing %q", want)
		}
	}

	// 2. Enable Skilled -> trigger_mode is strictly on_demand and NO backfill runs for sess_skilled_1.
	if code, out := callJSON(testOwner, http.MethodPost, "/app/marketplace/plugins/skilled/subscribe", ""); code != http.StatusOK {
		t.Fatalf("subscribe skilled failed: %d %+v", code, out)
	}
	sub, err := srv.accounts.GetPluginSubscription(ctx, pOwner.OrgID, tenant.PluginSkilled)
	if err != nil || !sub.Active(time.Now().UTC()) || sub.TriggerMode != tenant.TriggerModeOnDemand {
		t.Fatalf("expected active on_demand skilled sub, got %+v err=%v", sub, err)
	}
	time.Sleep(100 * time.Millisecond)
	if docs, _ := srv.accounts.ListSkilledDocuments(ctx, pOwner, tenant.SkilledFilter{View: "mine", Limit: 10}); len(docs) != 0 {
		t.Fatalf("expected zero historical backfill skills on subscribe, got %d", len(docs))
	}

	// Attempting to switch Skilled trigger mode to smart_auto or all_sessions MUST fail (400).
	for _, badMode := range []string{tenant.TriggerModeSmartAuto, tenant.TriggerModeAllSessions} {
		code, _ := callJSON(testOwner, http.MethodPost, "/app/marketplace/plugins/skilled/settings",
			fmt.Sprintf(`{"action":"trigger_mode","trigger_mode":%q}`, badMode))
		if code != http.StatusBadRequest {
			t.Fatalf("expected 400 rejecting trigger_mode=%q on Skilled, got %d", badMode, code)
		}
	}
	codeSet, setJSON := callJSON(testOwner, http.MethodGet, "/app/marketplace/skilled/settings", "")
	if codeSet != http.StatusOK || setJSON["plugin_id"] != tenant.PluginSkilled || setJSON["on_demand_only"] != true || setJSON["trigger_mode"] != tenant.TriggerModeOnDemand {
		t.Fatalf("unexpected skilled settings JSON: %d %+v", codeSet, setJSON)
	}

	// 3. Complete a second session while Skilled is enabled -> must NOT auto-run Skilled!
	seedSession(
		"sess_skilled_2",
		"Add tenant unit tests for RLS isolation",
		"cursor",
		"23Step/23Step.com",
		"feat/rls-v50",
		"Write tenant isolation tests verifying cross-org queries return not found",
		"Instead of mutating shared fixtures, create a fresh SQLite DB in t.TempDir() for every test",
		"go test ./internal/api -run TestIsolation",
		"go test ./internal/api -run TestSkilled",
	)
	time.Sleep(120 * time.Millisecond)
	if docs, _ := srv.accounts.ListSkilledDocuments(ctx, pOwner, tenant.SkilledFilter{View: "mine", Limit: 10}); len(docs) != 0 {
		t.Fatalf("expected Skilled NOT to auto-run on session completion, got %d docs", len(docs))
	}

	// Seed a private session owned by testMember so we can verify multi-session authorization isolation.
	if err := srv.accounts.InsertRun(ctx, pMember, tenant.RunMeta{
		ID: "run_member_priv_1", SessionID: "sess_member_private", OwnerEmail: testMember,
		Name: "Private member session", Visibility: contract.VisPrivate, Discoverability: contract.DiscHidden,
		CreatedAt: time.Now().UTC().Format(time.RFC3339Nano), Finalized: true, Outcome: "completed",
	}); err != nil {
		t.Fatal(err)
	}
	if code, _ := callJSON(testOwner, http.MethodPost, "/app/marketplace/skilled/request",
		`{"session_ids":["sess_skilled_1","sess_member_private"]}`); code != http.StatusNotFound && code != http.StatusForbidden {
		t.Fatalf("expected 404/403 when combining inaccessible private session, got %d", code)
	}

	// 4. Multi-session on-demand request combining sess_skilled_1 + sess_skilled_2 -> charges 2 credits (Standard).
	creditsUsed := func() int {
		o, oerr := srv.accounts.Org(ctx, pOwner.OrgID)
		if oerr != nil {
			t.Fatal(oerr)
		}
		return o.EffectiveAICreditsUsed(time.Now().UTC())
	}
	waitCreditsDelta := func(before, want int, label string) int {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		var cur int
		for {
			cur = creditsUsed()
			if cur-before == want || time.Now().After(deadline) {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
		if delta := cur - before; delta != want {
			t.Fatalf("expected %s Skilled synthesis to debit %d AI credits, delta=%d", label, want, delta)
		}
		return cur
	}
	usedBefore := creditsUsed()
	codeReq, reqOut := callJSON(testOwner, http.MethodPost, "/app/marketplace/skilled/request",
		`{"session_ids":["sess_skilled_1","sess_skilled_2"],"focus":"Safe Postgres RLS migration and isolation testing"}`)
	if codeReq != http.StatusAccepted {
		t.Fatalf("multi-session skilled request failed: %d %+v", codeReq, reqOut)
	}
	multiDocID, _ := reqOut["session_id"].(string)
	if !strings.HasPrefix(multiDocID, "skill_") {
		t.Fatalf("expected multi-session doc ID prefixed skill_, got %q", multiDocID)
	}
	usedAfterStd := waitCreditsDelta(usedBefore, 2, "Standard")

	// Inspect JSON + HTML reader + Markdown + Download attachment headers.
	codeDoc, docJSON := callJSON(testOwner, http.MethodGet, "/app/marketplace/skilled/"+multiDocID, "")
	if codeDoc != http.StatusOK {
		t.Fatalf("GET skilled doc JSON failed: %d %+v", codeDoc, docJSON)
	}
	rawMD, _ := docJSON["markdown"].(string)
	if !strings.HasPrefix(rawMD, "---\nname: ") || !strings.Contains(rawMD, "description: ") {
		t.Fatalf("invalid SKILL.md YAML frontmatter:\n%s", rawMD)
	}
	if strings.Contains(rawMD, "/Users/alice") {
		t.Fatalf("expected local user home path scrubbed from SKILL.md:\n%s", rawMD)
	}

	// Verify HTML reader contains all 8 harness install guides, Copy SKILL.md, Download SKILL.md, and both source sessions.
	docRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/skilled/"+multiDocID, "", testOwner)
	docHTML := readBody(t, docRes)
	if docRes.StatusCode != http.StatusOK {
		t.Fatalf("GET skilled doc HTML status=%d", docRes.StatusCode)
	}
	for _, want := range []string{
		"1. How to Install in Each Harness",
		`data-harness-tab="claude-code"`,
		`data-harness-tab="cursor"`,
		`data-harness-tab="antigravity"`,
		`data-harness-tab="codex"`,
		`data-harness-tab="gemini-cli"`,
		`data-harness-tab="cline"`,
		`data-harness-tab="windsurf-copilot"`,
		`data-harness-tab="shared-repo"`,
		".claude/skills/",
		".cursor/skills/",
		".agents/skills/",
		"$CODEX_HOME/skills/",
		".gemini/skills/",
		".cline/skills/",
		".windsurf/skills/",
		"Copy SKILL.md",
		"Download SKILL.md",
		"2 sessions combined",
		"sess_skilled_1",
		"sess_skilled_2",
	} {
		if !strings.Contains(docHTML, want) {
			t.Fatalf("skilled reader HTML missing %q", want)
		}
	}

	// Verify .md and .md?download=1 (+ filename=slug) headers.
	mdRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/skilled/"+multiDocID+".md", "", testOwner)
	mdBody := readBody(t, mdRes)
	if mdRes.StatusCode != http.StatusOK || !strings.Contains(mdRes.Header.Get("Content-Type"), "text/markdown") || !strings.HasPrefix(mdBody, "---\nname: ") {
		t.Fatalf("unexpected .md response: status=%d ct=%q", mdRes.StatusCode, mdRes.Header.Get("Content-Type"))
	}
	dlRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/skilled/"+multiDocID+".md?download=1", "", testOwner)
	_ = readBody(t, dlRes)
	if cd := dlRes.Header.Get("Content-Disposition"); cd != `attachment; filename="SKILL.md"` {
		t.Fatalf("expected attachment SKILL.md Content-Disposition, got %q", cd)
	}
	dlSlugRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/skilled/"+multiDocID+".md?download=1&filename=slug", "", testOwner)
	_ = readBody(t, dlSlugRes)
	if cd := dlSlugRes.Header.Get("Content-Disposition"); !strings.HasPrefix(cd, `attachment; filename="`) || !strings.HasSuffix(cd, `-SKILL.md"`) {
		t.Fatalf("expected slug-SKILL.md Content-Disposition, got %q", cd)
	}

	// 5. Re-synthesize in Deep mode -> debits 4 AI credits (2×).
	codeDeep, deepOut := callJSON(testOwner, http.MethodPost, "/app/marketplace/skilled/"+multiDocID+"/generate", `{"analysis_depth":"deep"}`)
	if codeDeep != http.StatusAccepted || deepOut["credit_cost"] != float64(4) {
		t.Fatalf("deep re-synthesize failed: %d %+v", codeDeep, deepOut)
	}
	_ = waitCreditsDelta(usedAfterStd, 4, "Deep")

	// 6. Publish skill as public -> unauthenticated /k/{share_id}, /k/{share_id}.md, and curl one-liners work!
	codePatch, patchOut := callJSON(testOwner, http.MethodPatch, "/app/marketplace/skilled/"+multiDocID, `{"visibility":"public","discoverability":"org"}`)
	if codePatch != http.StatusOK || patchOut["visibility"] != "public" {
		t.Fatalf("patch public failed: %d %+v", codePatch, patchOut)
	}
	shareID, _ := patchOut["share_id"].(string)
	if shareID == "" {
		t.Fatalf("expected non-empty share_id after PATCH")
	}
	pubRes, err := http.Get(ts.URL + "/k/" + shareID)
	if err != nil {
		t.Fatal(err)
	}
	pubHTML := readBody(t, pubRes)
	if pubRes.StatusCode != http.StatusOK || !strings.Contains(pubHTML, "curl -fsSL") || !strings.Contains(pubHTML, "/k/"+shareID+".md") {
		t.Fatalf("expected unauthenticated /k/%s to render public skill with curl one-liner (status=%d)", shareID, pubRes.StatusCode)
	}
	pubMDRes, err := http.Get(ts.URL + "/k/" + shareID + ".md?download=1")
	if err != nil {
		t.Fatal(err)
	}
	pubMDBody := readBody(t, pubMDRes)
	if pubMDRes.StatusCode != http.StatusOK || !strings.HasPrefix(pubMDBody, "---\nname: ") || pubMDRes.Header.Get("Content-Disposition") != `attachment; filename="SKILL.md"` {
		t.Fatalf("unexpected public /k/%s.md download: status=%d cd=%q", shareID, pubMDRes.StatusCode, pubMDRes.Header.Get("Content-Disposition"))
	}
	pubSumRes, err := http.Get(ts.URL + "/k/" + shareID + ".md.sha256")
	if err != nil {
		t.Fatal(err)
	}
	pubSumBody := strings.TrimSpace(readBody(t, pubSumRes))
	wantSum := sha256.Sum256([]byte(pubMDBody))
	if pubSumRes.StatusCode != http.StatusOK || !strings.HasPrefix(pubSumBody, hex.EncodeToString(wantSum[:])+" ") {
		t.Fatalf("unexpected public /k/%s.md.sha256: status=%d body=%q want=%s", shareID, pubSumRes.StatusCode, pubSumBody, hex.EncodeToString(wantSum[:]))
	}
	// Execute the generated verified curl one-liner end-to-end against the test server.
	guides := skilled.HarnessInstallGuides("demo-skill", "claude-code", ts.URL+"/k/"+shareID+".md")
	curlDir := t.TempDir()
	cmd := exec.Command("sh", "-c", guides[0].CurlProjectCmd)
	cmd.Dir = curlDir
	if out, cerr := cmd.CombinedOutput(); cerr != nil {
		t.Fatalf("verified skilled curl one-liner failed: %v\n%s", cerr, string(out))
	}
	installedSkill, err := os.ReadFile(filepath.Join(curlDir, ".claude/skills/demo-skill/SKILL.md"))
	if err != nil || string(installedSkill) != pubMDBody {
		t.Fatalf("expected verified curl one-liner to install SKILL.md matching /k/%s.md: err=%v", shareID, err)
	}

	// 7. Single-session request + Sessions list & detail badge.
	codeSingle, _ := callJSON(testOwner, http.MethodPost, "/app/marketplace/skilled/request", `{"session_id":"sess_skilled_1"}`)
	if codeSingle != http.StatusAccepted {
		t.Fatalf("single-session skilled request failed: %d", codeSingle)
	}
	for _, sessPath := range []string{"/app/sessions", "/app/sessions/sess_skilled_1"} {
		sr := sessionReq(t, http.MethodGet, ts.URL+sessPath, "", testOwner)
		sh := readBody(t, sr)
		if !strings.Contains(sh, `href="/app/marketplace/skilled/sess_skilled_1"`) || !strings.Contains(sh, "🛠 Skilled ·") {
			t.Fatalf("%s missing ready Skilled badge", sessPath)
		}
	}

	// 8. Delete access control: non-owner member forbidden, owner succeeds.
	if codeDel, _ := callJSON(testMember, http.MethodDelete, "/app/marketplace/skilled/sess_skilled_1", ""); codeDel != http.StatusForbidden {
		t.Fatalf("expected 403 deleting owner's skill as member, got %d", codeDel)
	}
	if codeDel, _ := callJSON(testOwner, http.MethodDelete, "/app/marketplace/skilled/sess_skilled_1", ""); codeDel != http.StatusOK {
		t.Fatalf("expected 200 deleting own skill, got %d", codeDel)
	}

	// 9. Headless Chrome Browser E2E (loopback CDP per AGENTS.md).
	t.Run("browser", func(t *testing.T) {
		requireChrome(t)
		port, _, logBuf := launchChrome(t)
		ws := waitPage(t, port, logBuf)
		cdpCall(t, ws, "Network.setCookie", map[string]any{
			"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
		})
		setChromeWindow(t, port, ws, 1440, 960)
		cdpCall(t, ws, "Emulation.setDeviceMetricsOverride", map[string]any{
			"width": 1440, "height": 960, "deviceScaleFactor": 1, "mobile": false,
		})

		// Visit /app/marketplace/skilled: check locked On-demand badge, zero overflow, multi-session picker interaction!
		cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/marketplace/skilled"})
		time.Sleep(1100 * time.Millisecond)
		ws = waitPage(t, port, logBuf)
		waitJS(t, ws, `document.querySelectorAll('[data-skilled-pick-row]').length >= 2 && !document.querySelector('select[name="trigger_mode"]') && document.querySelector('.mp-subbar-actions').textContent.indexOf('On-demand only') >= 0`)

		if ov := evalJS(t, ws, `String(document.documentElement.scrollWidth <= window.innerWidth)`); ov != "true" {
			t.Fatalf("horizontal overflow on /app/marketplace/skilled desktop")
		}

		// Filter picker search, verify filtering works, then clear search.
		evalJS(t, ws, `(function(){
			var inp = document.querySelector('[data-skilled-picker-search]');
			inp.value = 'cursor';
			inp.dispatchEvent(new Event('input', {bubbles: true}));
		})()`)
		waitJS(t, ws, `Array.from(document.querySelectorAll('[data-skilled-pick-row]')).filter(function(r){ return !r.hidden; }).length === 1`)
		evalJS(t, ws, `(function(){
			var inp = document.querySelector('[data-skilled-picker-search]');
			inp.value = '';
			inp.dispatchEvent(new Event('input', {bubbles: true}));
		})()`)
		waitJS(t, ws, `Array.from(document.querySelectorAll('[data-skilled-pick-row]')).filter(function(r){ return !r.hidden; }).length >= 2`)

		// Select 2 sessions via checkboxes, verify count + credit label update for Standard (2 cr) and Deep (4 cr).
		evalJS(t, ws, `(function(){
			var cbs = document.querySelectorAll('input[type="checkbox"][name="session_ids"]');
			cbs[0].click();
			cbs[1].click();
		})()`)
		waitJS(t, ws, `document.querySelector('[data-skilled-selected-count]').textContent.indexOf('2 sessions selected') >= 0 && document.querySelector('[data-skilled-submit]').textContent.indexOf('Create Skill from 2 sessions (2 cr)') >= 0 && !document.querySelector('[data-skilled-submit]').disabled`)

		evalJS(t, ws, `document.querySelector('input[name="analysis_depth"][value="deep"]').click()`)
		waitJS(t, ws, `document.querySelector('[data-skilled-submit]').textContent.indexOf('4 cr') >= 0`)
		evalJS(t, ws, `document.querySelector('input[name="analysis_depth"][value="standard"]').click()`)
		waitJS(t, ws, `document.querySelector('[data-skilled-submit]').textContent.indexOf('2 cr') >= 0`)

		// Submit multi-session builder form and wait for navigation to the generated skill reader page.
		evalJS(t, ws, `(function(){
			document.querySelector('input[name="focus"]').value = 'Browser E2E combined RLS workflow';
			document.querySelector('[data-skilled-submit]').click();
		})()`)
		time.Sleep(1100 * time.Millisecond)
		ws = waitPage(t, port, logBuf)
		waitJS(t, ws, `window.location.pathname.indexOf('/app/marketplace/skilled/skill_') === 0 && document.querySelectorAll('[data-harness-tab]').length === 8`)

		// Verify switching harness tabs + switching Project vs Global scope.
		evalJS(t, ws, `document.querySelector('[data-harness-tab="cursor"]').click()`)
		waitJS(t, ws, `!document.querySelector('[data-harness-panel="cursor"]').hidden && document.querySelector('[data-harness-panel="cursor"]').textContent.indexOf('.cursor/skills/') >= 0`)

		evalJS(t, ws, `document.querySelector('[data-harness-panel="cursor"] [data-install-scope="global"]').click()`)
		waitJS(t, ws, `!document.querySelector('[data-harness-panel="cursor"] [data-scope-pane="global"]').hidden && document.querySelector('[data-harness-panel="cursor"] [data-scope-pane="global"]').textContent.indexOf('~/.cursor/skills/') >= 0`)

		evalJS(t, ws, `document.querySelector('[data-harness-tab="antigravity"]').click()`)
		waitJS(t, ws, `!document.querySelector('[data-harness-panel="antigravity"]').hidden && document.querySelector('[data-harness-panel="antigravity"]').textContent.indexOf('.agents/skills/') >= 0`)

		// Verify Copy SKILL.md button feedback and Download SKILL.md link attributes.
		evalJS(t, ws, `document.querySelector('.lastlook-hero .js-copy-skilled-md').click()`)
		waitJS(t, ws, `document.querySelector('.lastlook-hero .js-copy-skilled-md').textContent.indexOf('Copied') >= 0`)
		if dlOK := evalJS(t, ws, `String(!!document.querySelector('a[download="SKILL.md"][href*="download=1"]'))`); dlOK != "true" {
			t.Fatalf("expected Download SKILL.md link with download=SKILL.md and download=1 query")
		}

		// Check zero horizontal overflow at desktop (1440px) AND mobile (390px).
		if ov := evalJS(t, ws, `String(document.documentElement.scrollWidth <= window.innerWidth)`); ov != "true" {
			t.Fatalf("horizontal overflow on skilled reader desktop")
		}
		setChromeWindow(t, port, ws, 390, 844)
		cdpCall(t, ws, "Emulation.setDeviceMetricsOverride", map[string]any{
			"width": 390, "height": 844, "deviceScaleFactor": 2, "mobile": true,
		})
		time.Sleep(400 * time.Millisecond)
		if ov := evalJS(t, ws, `String(document.documentElement.scrollWidth <= window.innerWidth)`); ov != "true" {
			t.Fatalf("horizontal overflow on skilled reader mobile (390px): scrollWidth=%s innerWidth=%s",
				evalJS(t, ws, `String(document.documentElement.scrollWidth)`),
				evalJS(t, ws, `String(window.innerWidth)`))
		}
	})
}
