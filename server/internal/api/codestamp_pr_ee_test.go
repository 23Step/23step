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
	"github.com/23Step/23step/server/ee/auditplugins"
	"github.com/23Step/23step/server/ee/debtradar"
	"github.com/23Step/23step/server/ee/shiplog"
	"github.com/23Step/23step/server/internal/lastlook"
	"github.com/23Step/23step/server/internal/tenant"
)

// TestCodeStampCatalogActivationAndSettingsChromeE2E exercises the complete
// browser UX for discovering, activating, configuring, and scoping CodeStamp:
//   - Activate CodeStamp (Free) straight from the Marketplace Catalog detail modal.
//   - Verify live single-SVG CodeStamp preview + collapsible compact banner + single commit trailer.
//   - Toggle Rich summary highlights, Hide file paths, per-plugin checkboxes,
//     Commit messages, Personal override switch, Org master switch, and Team/Squad
//     switches in real Chrome and verify live effects on `GET /s/{id}/codestamp.svg`
//     and `/runs/{id}/feedback`.
//   - Verify non-admin member view (read-only org config, working personal switch).
//   - Verify removed legacy `/app/marketplace/cr-badges*` and `/app/marketplace/pr-sync*`
//     routes return 404.
//   - Verify zero horizontal overflow across 1380px, 390px, and 360px viewports.
func TestCodeStampCatalogActivationAndSettingsChromeE2E(t *testing.T) {
	t.Parallel()
	requireChrome(t)

	ctx := context.Background()
	srv := newPRSyncTestServer(t, "dev")
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	ownerP, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatalf("PrincipalForEmail owner: %v", err)
	}
	if err := srv.accounts.SetPlan(ctx, ownerP.OrgID, "enterprise", "active", "cus_cs_e2e", "sub_cs_e2e"); err != nil {
		t.Fatalf("SetPlan enterprise: %v", err)
	}
	teamAlpha, err := srv.accounts.CreateTeam(ctx, ownerP, "Core Platform")
	if err != nil {
		t.Fatalf("CreateTeam: %v", err)
	}
	if _, err := srv.accounts.CreateSquad(ctx, ownerP, teamAlpha.ID, "Review Experience"); err != nil {
		t.Fatalf("CreateSquad: %v", err)
	}

	rawKey, _, err := srv.accounts.CreateKey(ctx, tenant.Principal{
		OrgID:   ownerP.OrgID,
		Email:   testOwner,
		Session: true,
		Scopes:  map[string]bool{tenant.ScopeRead: true, tenant.ScopeWrite: true},
	}, "codestamp-settings-e2e", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatalf("CreateKey: %v", err)
	}

	// Enable LastLook, DebtRadar, Aegis, and ShipLog on the workspace.
	for _, tc := range []struct {
		id   string
		trig string
	}{
		{tenant.PluginLastLook, tenant.TriggerModeSmartAuto},
		{tenant.PluginDebtRadar, tenant.TriggerModeOnDemand},
		{tenant.PluginAegis, tenant.TriggerModeSmartAuto},
		{tenant.PluginShipLog, tenant.TriggerModeSmartAuto},
	} {
		if _, err := srv.accounts.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
			OrgID:               ownerP.OrgID,
			PluginID:            tc.id,
			Status:              "active",
			Enabled:             true,
			EnabledSet:          true,
			TriggerMode:         tc.trig,
			IncludedMonthlyDocs: 200,
		}); err != nil {
			t.Fatalf("enable %s: %v", tc.id, err)
		}
	}

	// Seed a finalized public step with ready LastLook (including file path), DebtRadar, Aegis, and ShipLog.
	const sessID = "sess-codestamp-settings-live"
	runID := createRunViaAPI(t, ts.URL, rawKey, `{
		"run_name": "Refactor ledger settlement",
		"session_id": "`+sessID+`",
		"prompt": "Refactor ledger settlement locking",
		"git_repo": "acme/ledger",
		"git_branch": "feat/ledger-lock",
		"screen_w": 1280,
		"screen_h": 800,
		"scale": 1
	}`)
	authed(t, ts, http.MethodPost, "/runs/"+runID+"/finalize", `{"outcome":"completed"}`).Body.Close()
	shRes := authed(t, ts, http.MethodPost, "/runs/"+runID+"/share", `{}`)
	var share contract.ShareResponse
	if err := decodeJSON(t, shRes, &share); err != nil {
		t.Fatal(err)
	}
	llSec, _ := json.Marshal(lastlook.StructuredLastLook{
		Score:   89,
		Verdict: lastlook.VerdictSafeToMerge,
		DiffTriage: []lastlook.DiffTriageItem{
			{Tier: lastlook.TierMustRead, File: "internal/billing/ledger.go"},
		},
		WhatLastLookCaught: []lastlook.FindingItem{
			{Severity: "verified", Title: "Row lock ordering verified"},
		},
	})
	_ = srv.accounts.UpsertLastLookDocument(ctx, tenant.LastLookDocument{
		OrgID: ownerP.OrgID, SessionID: sessID, Status: tenant.LastLookStatusReady,
		Title: "Refactor ledger settlement", OwnerEmail: testOwner, GitRepo: "acme/ledger",
		Verdict: lastlook.VerdictSafeToMerge, SectionsJSON: string(llSec),
	})
	_ = srv.accounts.UpsertDebtRadarDocument(ctx, tenant.DebtRadarDocument{
		OrgID: ownerP.OrgID, SessionID: sessID, Status: tenant.DebtRadarStatusReady,
		Title: "Refactor ledger settlement", OwnerEmail: testOwner, GitRepo: "acme/ledger",
		Score: 76, ShortcutCount: 2, Verdict: debtradar.VerdictTriage,
	})
	_ = srv.accounts.UpsertAuditDocument(ctx, tenant.AuditDocument{
		OrgID: ownerP.OrgID, PluginID: tenant.PluginAegis, SessionID: sessID, Status: tenant.LastLookStatusReady,
		Title: "Refactor ledger settlement", OwnerEmail: testOwner, GitRepo: "acme/ledger",
		Score: 95, Verdict: auditplugins.VerdictPass,
	})
	_ = srv.accounts.UpsertShipLogDocument(ctx, tenant.ShipLogDocument{
		OrgID: ownerP.OrgID, SessionID: sessID, Status: tenant.ShipLogStatusReady,
		Title: "Refactor ledger settlement", OwnerEmail: testOwner, GitRepo: "acme/ledger",
		HighlightCount: 3, BreakingCount: 0, SectionsJSON: `{"release_headline":"Ledger locking upgrade"}`,
	})
	_ = shiplog.StructuredShipLog{}

	_, wsURL, _ := launchChrome(t, "--force-device-scale-factor=1")
	cdp := dialCDP(t, wsURL)
	codeStampSetViewport(t, cdp, 1380, 900)
	codeStampSetSession(t, cdp, ts.URL, testOwner)

	// 1. Open /app/marketplace/catalog, open CodeStamp detail modal, enable Free, and open CodeStamp!
	cdp.call("Page.navigate", map[string]any{"url": ts.URL + "/app/marketplace/catalog"})
	codeStampWaitJS(t, cdp, 10*time.Second, `document.readyState === 'complete' && !!document.querySelector('[data-plugin-tile="codestamp"]')`)
	cdp.eval(`document.querySelector('[data-plugin-tile="codestamp"] [data-open-plugin-detail="codestamp"]').click()`)
	codeStampWaitJS(t, cdp, 8*time.Second, `document.getElementById('plugin-codestamp').classList.contains('is-open')`)
	cdp.eval(`document.querySelector('#plugin-codestamp form[data-plugin-toggle-form="codestamp"] button[type="submit"]').click()`)
	codeStampWaitJS(t, cdp, 10*time.Second, `!!document.querySelector('#plugin-codestamp a[href="/app/marketplace/codestamp"]')`)
	cdp.eval(`document.querySelector('#plugin-codestamp a[href="/app/marketplace/codestamp"]').click()`)
	codeStampWaitJS(t, cdp, 10*time.Second, `location.pathname === '/app/marketplace/codestamp' && !!document.querySelector('#prsync-preview .prsync-preview-card-wrap svg')`)

	// 2. Verify live preview SVG, single commit preview, and collapsible compact banner geometry in Chrome.
	previewGeom := cdp.eval(`(function(){
		var rich = document.querySelector('#prsync-preview .prsync-preview-card-wrap svg').getBoundingClientRect();
		var det = document.querySelector('details.prsync-all-previews');
		det.open = true;
		var comp = det.querySelector('svg').getBoundingClientRect();
		var commitTxt = (document.querySelector('#prsync-preview pre code') || {}).textContent || '';
		return JSON.stringify({
			richW: Math.round(rich.width), richH: Math.round(rich.height),
			compW: Math.round(comp.width), compH: Math.round(comp.height),
			commit: commitTxt.trim()
		});
	})()`)
	var pg struct {
		RichW  int    `json:"richW"`
		RichH  int    `json:"richH"`
		CompW  int    `json:"compW"`
		CompH  int    `json:"compH"`
		Commit string `json:"commit"`
	}
	if err := json.Unmarshal([]byte(previewGeom), &pg); err != nil {
		t.Fatalf("parse preview geometry %q: %v", previewGeom, err)
	}
	if pg.RichW < 200 || pg.RichH < 80 || pg.CompW < 200 || pg.CompH < 40 || pg.RichH <= pg.CompH {
		t.Fatalf("unexpected CodeStamp preview SVG geometry: %+v", pg)
	}
	if !strings.HasPrefix(pg.Commit, "23step: ") || strings.Contains(pg.Commit, "\n") {
		t.Fatalf("expected single-line 23step commit preview, got %q", pg.Commit)
	}

	// 3. Uncheck "Rich summary highlights" and submit -> verify live /s/{id}/codestamp.svg switches to compact mode!
	svgURL := ts.URL + "/s/" + share.ShareID + "/codestamp.svg"
	beforeCompactResp, beforeCompactSVG := fetchCodeStampSVG(t, svgURL, "")
	if beforeCompactResp.StatusCode != http.StatusOK || !strings.Contains(beforeCompactSVG, "internal/billing/ledger.go") {
		t.Fatalf("expected rich CodeStamp SVG with file path before toggle, status=%d", beforeCompactResp.StatusCode)
	}

	cdp.eval(`(function(){
		var chk = document.querySelector('#prsync-content-settings input[name="include_pr_previews"]');
		chk.checked = false;
		document.querySelector('#prsync-content-settings form button[type="submit"]').click();
	})()`)
	codeStampWaitJS(t, cdp, 10*time.Second, `location.pathname === '/app/marketplace/codestamp' && location.search.indexOf('sub=prsync_saved') >= 0 && !document.querySelector('#prsync-content-settings input[name="include_pr_previews"]').checked`)

	compactResp, compactSVG := fetchCodeStampSVG(t, svgURL, "")
	if compactResp.StatusCode != http.StatusOK || compactResp.Header.Get("ETag") == beforeCompactResp.Header.Get("ETag") {
		t.Fatalf("expected compact CodeStamp SVG with fresh ETag, status=%d", compactResp.StatusCode)
	}
	if !strings.Contains(compactSVG, "Replay &amp; select plugin") || strings.Contains(compactSVG, "internal/billing/ledger.go") {
		t.Fatalf("expected compact banner CodeStamp SVG after disabling Rich summary highlights:\n%s", compactSVG)
	}

	// 4. Re-enable Rich summary highlights, check Hide file paths, enable DebtRadar, disable ShipLog, and disable Commit messages!
	cdp.eval(`(function(){
		var form = document.querySelector('#prsync-content-settings form');
		form.querySelector('input[name="include_pr_previews"]').checked = true;
		form.querySelector('input[name="preview_hide_paths"]').checked = true;
		form.querySelector('input[name="include_commits"]').checked = false;
		form.querySelector('input[name="include_plugin_debtradar"]').checked = true;
		form.querySelector('input[name="include_plugin_shiplog"]').checked = false;
		form.querySelector('button[type="submit"]').click();
	})()`)
	codeStampWaitJS(t, cdp, 10*time.Second, `(function(){
		var form = document.querySelector('#prsync-content-settings form');
		var commitWrap = document.querySelector('#prsync-preview [data-codestamp-commit-wrap]');
		return !!form &&
			form.querySelector('input[name="include_pr_previews"]').checked &&
			form.querySelector('input[name="preview_hide_paths"]').checked &&
			!form.querySelector('input[name="include_commits"]').checked &&
			form.querySelector('input[name="include_plugin_debtradar"]').checked &&
			!form.querySelector('input[name="include_plugin_shiplog"]').checked &&
			(!commitWrap || commitWrap.hidden);
	})()`)

	// Verify live /s/{id}/codestamp.svg reflects ALL saved toggles!
	redactedResp, redactedSVG := fetchCodeStampSVG(t, svgURL, "")
	if redactedResp.StatusCode != http.StatusOK {
		t.Fatalf("GET redacted codestamp.svg status=%d", redactedResp.StatusCode)
	}
	for _, want := range []string{"LastLook · 89/100 · Safe to merge", "DebtRadar · 76/100 · 2 shortcuts", "Aegis · 95/100 · Pass"} {
		if !strings.Contains(redactedSVG, want) {
			t.Fatalf("expected %q in updated codestamp.svg:\n%s", want, redactedSVG)
		}
	}
	for _, forbidden := range []string{"ShipLog", "internal/billing/ledger.go", testOwner} {
		if strings.Contains(redactedSVG, forbidden) {
			t.Fatalf("updated codestamp.svg must NOT contain %q:\n%s", forbidden, redactedSVG)
		}
	}

	// Verify /runs/{id}/feedback omits commit trailer while keeping single CodeStamp PR SVG!
	fbNoCommit, _, hdrNoCommit := fetchRunFeedbackWithHeaders(t, ts.URL, rawKey, runID, "")
	if hdrNoCommit != "cs:0111:lastlook,debtradar,aegis" || len(fbNoCommit.Items) != 1 || strings.Contains(fbNoCommit.Items[0].Comment, "git commit") || !strings.Contains(fbNoCommit.Items[0].Comment, "/codestamp.svg") {
		t.Fatalf("unexpected feedback after disabling commits + hiding paths + toggling plugins: hdr=%q items=%+v", hdrNoCommit, fbNoCommit.Items)
	}

	// 5. Toggle Personal Setting switch OFF in Chrome -> feedback suppresses immediately -> toggle back ON!
	cdp.eval(`document.querySelector('[data-prsync-personal-toggle] button[role="switch"]').click()`)
	codeStampWaitJS(t, cdp, 8*time.Second, `document.querySelector('[data-prsync-personal-toggle] button[role="switch"]').getAttribute('aria-checked') === 'false'`)
	_, seqMuted, hdrMuted := fetchRunFeedbackWithHeaders(t, ts.URL, rawKey, runID, "")
	if seqMuted != "0" || hdrMuted != "off" {
		t.Fatalf("expected personal mute to suppress feedback, got seq=%q hdr=%q", seqMuted, hdrMuted)
	}
	cdp.eval(`document.querySelector('[data-prsync-personal-toggle] button[role="switch"]').click()`)
	codeStampWaitJS(t, cdp, 8*time.Second, `document.querySelector('[data-prsync-personal-toggle] button[role="switch"]').getAttribute('aria-checked') === 'true'`)

	// 6. Toggle Organization master switch OFF -> feedback turns off -> toggle back ON!
	cdp.eval(`document.querySelector('[data-prsync-org-toggle] button[role="switch"]').click()`)
	codeStampWaitJS(t, cdp, 8*time.Second, `document.querySelector('[data-prsync-org-toggle] button[role="switch"]').getAttribute('aria-checked') === 'false'`)
	_, seqOrgOff, hdrOrgOff := fetchRunFeedbackWithHeaders(t, ts.URL, rawKey, runID, "")
	if seqOrgOff != "0" || hdrOrgOff != "off" {
		t.Fatalf("expected org master switch off to suppress feedback, got seq=%q hdr=%q", seqOrgOff, hdrOrgOff)
	}
	cdp.eval(`document.querySelector('[data-prsync-org-toggle] button[role="switch"]').click()`)
	codeStampWaitJS(t, cdp, 8*time.Second, `document.querySelector('[data-prsync-org-toggle] button[role="switch"]').getAttribute('aria-checked') === 'true'`)

	// 7. Verify desktop, 390px, and 360px viewports maintain zero horizontal overflow.
	for _, w := range []int{1380, 390, 360} {
		codeStampSetViewport(t, cdp, w, 844)
		time.Sleep(150 * time.Millisecond)
		codeStampAssertNoOverflow(t, cdp, fmt.Sprintf("codestamp-settings-%d", w), w)
	}
	codeStampSetViewport(t, cdp, 1380, 900)

	// 8. Verify non-admin member view: read-only org config, working personal override toggle.
	codeStampSetSession(t, cdp, ts.URL, testMember)
	cdp.call("Page.navigate", map[string]any{"url": ts.URL + "/app/marketplace/codestamp"})
	codeStampWaitJS(t, cdp, 10*time.Second, `location.pathname === '/app/marketplace/codestamp' && !!document.querySelector('[data-prsync-personal-toggle] button[role="switch"]')`)
	memberCheck := cdp.eval(`JSON.stringify({
		hasConfigForm: !!document.querySelector('#prsync-content-settings form button[type="submit"]'),
		hasOrgToggle: !!document.querySelector('[data-prsync-org-toggle]'),
		hasRoboCop: (document.body.innerText || '').indexOf('RoboCop') >= 0
	})`)
	var mc struct {
		HasConfigForm bool `json:"hasConfigForm"`
		HasOrgToggle  bool `json:"hasOrgToggle"`
		HasRoboCop    bool `json:"hasRoboCop"`
	}
	if err := json.Unmarshal([]byte(memberCheck), &mc); err != nil || mc.HasConfigForm || mc.HasOrgToggle || mc.HasRoboCop {
		t.Fatalf("unexpected non-admin member permissions on /app/marketplace/codestamp: %s", memberCheck)
	}
	cdp.eval(`document.querySelector('[data-prsync-personal-toggle] button[role="switch"]').click()`)
	codeStampWaitJS(t, cdp, 8*time.Second, `document.querySelector('[data-prsync-personal-toggle] button[role="switch"]').getAttribute('aria-checked') === 'false'`)

	// 9. Verify removed legacy routes return HTTP 404.
	for _, legacy := range []string{
		"/app/marketplace/cr-badges",
		"/app/marketplace/cr-badges/settings",
		"/app/marketplace/pr-sync",
		"/app/marketplace/pr-sync/settings",
	} {
		resp := sessionReq(t, http.MethodGet, ts.URL+legacy, "", testOwner)
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("expected removed legacy route %s to return 404, got %d", legacy, resp.StatusCode)
		}
	}
}

// TestCodeStampMultiPluginPRSelectionAndOutOfCreditsChromeE2E verifies the
// multi-plugin CodeStamp PR card -> Step View plugin selector bar experience:
//   - Multi-plugin CodeStamp SVG renders LastLook + DebtRadar + Aegis chips in a PR `<img>`.
//   - Teammate sees all 3 ready pills, runs SchemaWatch straight from `#step-plugins-pop`,
//     and opens the newly completed SchemaWatch report.
//   - External reviewer (Org B, 0 subscriptions, 20 free credits) sees ONLY Author's
//     public reports (never Org A's org-only DebtRadar/Aegis!), runs DebtRadar (1 cr)
//     and Aegis (2 cr) with their own credits, sees live credit decrement (20 -> 17),
//     opens their generated Aegis report, and sees the out-of-credits "Buy credits"
//     CTA once credits reach 0.
func TestCodeStampMultiPluginPRSelectionAndOutOfCreditsChromeE2E(t *testing.T) {
	t.Parallel()
	requireChrome(t)

	ctx := context.Background()
	srv := newPRSyncTestServer(t, "")
	appHandler := srv.Handler()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /__mock_pr/{id}", func(w http.ResponseWriter, r *http.Request) {
		sid := r.PathValue("id")
		bust := r.URL.Query().Get("v")
		imgSrc := "/s/" + sid + "/codestamp.svg"
		if bust != "" {
			imgSrc += "?v=" + bust
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!DOCTYPE html><html lang="en"><head><meta charset="utf-8"><title>PR Multi-Plugin CodeStamp</title></head>
<body><a id="pr-codestamp-link" href="/s/%s"><img id="pr-codestamp-img" src="%s" alt="23step CodeStamp"></a></body></html>`, sid, imgSrc)
	})
	mux.Handle("/", appHandler)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	ownerP, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.SetPlan(ctx, ownerP.OrgID, "pro", "active", "cus_multi_cs_pro", "sub_multi_cs_pro"); err != nil {
		t.Fatalf("SetPlan pro: %v", err)
	}
	reviewerEmail := "multi-plugin-reviewer@ext-corp.example"
	reviewerP, err := srv.accounts.EnsureUserOrg(ctx, reviewerEmail)
	if err != nil {
		t.Fatal(err)
	}

	// Enable CodeStamp + LastLook + DebtRadar + Aegis + SchemaWatch on Author's org.
	for _, tc := range []struct {
		id   string
		trig string
	}{
		{tenant.PluginPRSync, tenant.TriggerModeAllSessions},
		{tenant.PluginLastLook, tenant.TriggerModeSmartAuto},
		{tenant.PluginDebtRadar, tenant.TriggerModeSmartAuto},
		{tenant.PluginAegis, tenant.TriggerModeSmartAuto},
		{tenant.PluginSchemaWatch, tenant.TriggerModeOnDemand},
	} {
		if _, err := srv.accounts.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
			OrgID:               ownerP.OrgID,
			PluginID:            tc.id,
			Status:              "active",
			Enabled:             true,
			EnabledSet:          true,
			TriggerMode:         tc.trig,
			IncludedMonthlyDocs: 200,
		}); err != nil {
			t.Fatalf("enable %s: %v", tc.id, err)
		}
	}

	// Create a finalized public step on Author's org.
	const sessID = "sess-codestamp-multi-plugin-e2e"
	rRes := authed(t, ts, http.MethodPost, "/runs", `{
		"screen_w": 960,
		"screen_h": 600,
		"scale": 1,
		"session_id": "`+sessID+`",
		"session_title": "Add billing webhooks v2 migration",
		"git_repo": "acme/billing-api",
		"git_branch": "feat/webhooks-v2",
		"prompt": "Add POST /v2/webhooks endpoint and SQL migration"
	}`)
	var run1 contract.CreateRunResponse
	if err := decodeJSON(t, rRes, &run1); err != nil {
		t.Fatal(err)
	}
	authed(t, ts, http.MethodPost, "/runs/"+run1.RunID+"/commands", `{"command":"go test ./internal/webhooks","exit_code":0,"duration_ms":90,"ts":"2026-12-03T01:10:00Z"}`).Body.Close()
	authed(t, ts, http.MethodPost, "/runs/"+run1.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()
	sRes := authed(t, ts, http.MethodPost, "/runs/"+run1.RunID+"/share", `{}`)
	var share contract.ShareResponse
	if err := decodeJSON(t, sRes, &share); err != nil {
		t.Fatal(err)
	}
	pubReq, _ := http.NewRequest(http.MethodPatch, ts.URL+"/s/"+share.ShareID, strings.NewReader(`{"visibility":"public"}`))
	pubReq.Header.Set("Content-Type", "application/json")
	pubReq.Header.Set("Origin", ts.URL)
	pubReq.AddCookie(stepCookie(testOwner))
	pubResp, err := ts.Client().Do(pubReq)
	if err != nil || pubResp.StatusCode != http.StatusOK {
		t.Fatalf("publish share failed: err=%v resp=%v", err, pubResp)
	}
	pubResp.Body.Close()

	// Seed public LastLook + org-only DebtRadar + org-only Aegis on Author's org.
	llSec, _ := json.Marshal(lastlook.StructuredLastLook{Score: 91, Verdict: lastlook.VerdictSafeToMerge})
	_ = srv.accounts.UpsertLastLookDocument(ctx, tenant.LastLookDocument{
		OrgID: ownerP.OrgID, SessionID: sessID, Status: tenant.LastLookStatusReady,
		Title: "Add billing webhooks v2 migration", OwnerEmail: testOwner,
		Visibility: contract.VisPublic, Verdict: lastlook.VerdictSafeToMerge, SectionsJSON: string(llSec),
	})
	_ = srv.accounts.UpsertDebtRadarDocument(ctx, tenant.DebtRadarDocument{
		OrgID: ownerP.OrgID, SessionID: sessID, Status: tenant.DebtRadarStatusReady,
		Title: "Add billing webhooks v2 migration", OwnerEmail: testOwner,
		Visibility: contract.VisOrg, Score: 84, ShortcutCount: 1, Verdict: debtradar.VerdictClean,
	})
	_ = srv.accounts.UpsertAuditDocument(ctx, tenant.AuditDocument{
		OrgID: ownerP.OrgID, PluginID: tenant.PluginAegis, SessionID: sessID, Status: tenant.LastLookStatusReady,
		Title: "Add billing webhooks v2 migration", OwnerEmail: testOwner,
		Visibility: contract.VisOrg, Score: 96, Verdict: auditplugins.VerdictPass,
	})

	// Verify multi-plugin CodeStamp SVG lists all 3 active plugins cleanly.
	svgResp, svgBody := fetchCodeStampSVG(t, ts.URL+"/s/"+share.ShareID+"/codestamp.svg", "")
	if svgResp.StatusCode != http.StatusOK {
		t.Fatalf("GET multi-plugin codestamp.svg status=%d", svgResp.StatusCode)
	}
	for _, want := range []string{"LastLook · 91/100", "DebtRadar · 84/100", "Aegis · 96/100"} {
		if !strings.Contains(svgBody, want) {
			t.Fatalf("multi-plugin codestamp.svg missing %q:\n%s", want, svgBody)
		}
	}

	_, wsURL, _ := launchChrome(t, "--force-device-scale-factor=1")
	cdp := dialCDP(t, wsURL)
	codeStampSetViewport(t, cdp, 1380, 900)

	// 1. Teammate (Org A) clicks the CodeStamp SVG -> sees all 3 ready pills, runs SchemaWatch, and opens its report!
	codeStampSetSession(t, cdp, ts.URL, testMember)
	cdp.call("Page.navigate", map[string]any{"url": ts.URL + "/__mock_pr/" + share.ShareID})
	codeStampWaitJS(t, cdp, 10*time.Second, `document.getElementById('pr-codestamp-img').complete && document.getElementById('pr-codestamp-img').naturalWidth === 820`)
	cdp.eval(`document.getElementById('pr-codestamp-link').click()`)
	codeStampWaitJS(t, cdp, 10*time.Second, `location.pathname === '/s/`+share.ShareID+`'`)
	codeStampWaitJS(t, cdp, 10*time.Second, `(function(){
		return !!document.querySelector('[data-step-plugin-pill="lastlook"][data-plugin-status="ready"]') &&
			!!document.querySelector('[data-step-plugin-pill="debtradar"][data-plugin-status="ready"]') &&
			!!document.querySelector('[data-step-plugin-pill="aegis"][data-plugin-status="ready"]');
	})()`)
	cdp.eval(`document.getElementById('step-plugins-btn').click()`)
	codeStampWaitJS(t, cdp, 8*time.Second, `!!document.querySelector('button[data-run-plugin="schemawatch"]')`)
	cdp.eval(`document.querySelector('button[data-run-plugin="schemawatch"]').click()`)
	codeStampWaitJS(t, cdp, 15*time.Second, `!!document.querySelector('[data-step-plugin-pill="schemawatch"][data-plugin-status="ready"]')`)
	cdp.eval(`document.querySelector('[data-step-plugin-pill="schemawatch"]').click()`)
	codeStampWaitJS(t, cdp, 10*time.Second, `location.pathname.indexOf('/app/marketplace/schemawatch/') === 0 && document.readyState === 'complete'`)

	// 2. External reviewer (Org B, 0 subscriptions, 20 free credits) clicks the SAME CodeStamp SVG:
	//    must see ONLY Author's public pills (never Org A's org-only DebtRadar/Aegis!),
	//    then runs DebtRadar (1 cr) and Aegis (2 cr) with their own credits!
	codeStampSetSession(t, cdp, ts.URL, reviewerEmail)
	cdp.call("Page.navigate", map[string]any{"url": ts.URL + "/__mock_pr/" + share.ShareID + "?v=rev"})
	codeStampWaitJS(t, cdp, 10*time.Second, `document.getElementById('pr-codestamp-img').complete && document.getElementById('pr-codestamp-img').naturalWidth === 820`)
	cdp.eval(`document.getElementById('pr-codestamp-link').click()`)
	codeStampWaitJS(t, cdp, 10*time.Second, `location.pathname === '/s/`+share.ShareID+`'`)

	codeStampWaitJS(t, cdp, 10*time.Second, `(function(){
		var llPill = document.querySelector('[data-step-plugin-pill="lastlook"][data-plugin-status="ready"]');
		var noPrivateDebt = !document.querySelector('[data-step-plugin-pill="debtradar"]');
		var noPrivateAegis = !document.querySelector('[data-step-plugin-pill="aegis"]');
		return !!llPill && !!llPill.querySelector('.step-plugin-pill-src') && noPrivateDebt && noPrivateAegis;
	})()`)

	// Open selector -> verify 20 credits left -> run DebtRadar (1 cr) + Aegis (2 cr)!
	cdp.eval(`document.getElementById('step-plugins-btn').click()`)
	codeStampWaitJS(t, cdp, 8*time.Second, `(function(){
		var cr = document.getElementById('step-plugins-credits');
		return !!cr && !cr.hidden && cr.textContent.indexOf('20 credits left') >= 0 &&
			!!document.querySelector('button[data-run-plugin="debtradar"]') &&
			!!document.querySelector('button[data-run-plugin="aegis"]');
	})()`)
	cdp.eval(`document.querySelector('button[data-run-plugin="debtradar"]').click()`)
	cdp.eval(`document.querySelector('button[data-run-plugin="aegis"]').click()`)

	codeStampWaitJS(t, cdp, 15*time.Second, `(function(){
		var d = document.querySelector('[data-step-plugin-pill="debtradar"][data-plugin-status="ready"]');
		var a = document.querySelector('[data-step-plugin-pill="aegis"][data-plugin-status="ready"]');
		var cr = document.getElementById('step-plugins-credits');
		return !!d && d.getAttribute('href').indexOf('/app/marketplace/debtradar/ext:`+share.ShareID+`') === 0 &&
			!!a && a.getAttribute('href').indexOf('/app/marketplace/aegis/ext:`+share.ShareID+`') === 0 &&
			!!cr && cr.textContent.indexOf('17 credits left') >= 0;
	})()`)

	// Verify mobile (390px) layout with ready pills has zero horizontal overflow!
	codeStampSetViewport(t, cdp, 390, 844)
	time.Sleep(250 * time.Millisecond)
	codeStampAssertNoOverflow(t, cdp, "step-viewer-multi-pills-mobile-390", 390)
	codeStampSetViewport(t, cdp, 1380, 900)

	// Click ready Aegis pill -> opens reviewer's private external Aegis security audit report!
	cdp.eval(`document.querySelector('[data-step-plugin-pill="aegis"]').click()`)
	codeStampWaitJS(t, cdp, 10*time.Second, `location.pathname.indexOf('/app/marketplace/aegis/ext:`+share.ShareID+`') === 0 && document.readyState === 'complete'`)

	// 3. Exhaust Reviewer's remaining 17 credits (20/20 used) -> verify Out-of-Credits UI in step plugin selector!
	now := time.Now().UTC()
	if _, _, _, err := srv.accounts.RecordOrgAICreditUsage(ctx, reviewerP.OrgID, 17, now); err != nil {
		t.Fatalf("exhaust reviewer credits: %v", err)
	}
	cdp.call("Page.navigate", map[string]any{"url": ts.URL + "/s/" + share.ShareID + "?open_plugins=1"})
	codeStampWaitJS(t, cdp, 10*time.Second, `(function(){
		var cr = document.getElementById('step-plugins-credits');
		var foot = document.getElementById('step-plugins-foot');
		var tfRow = document.querySelector('[data-step-plugin="testforge"]');
		var buyA = tfRow && tfRow.querySelector('a.step-plugin-action');
		return !!cr && cr.classList.contains('is-low') && cr.textContent.indexOf('0 credits left') >= 0 &&
			!!foot && !foot.hidden && foot.textContent.indexOf('Out of AI credits') >= 0 &&
			!!buyA && buyA.textContent.indexOf('Buy credits') >= 0 && buyA.getAttribute('href').indexOf('/app/billing') === 0;
	})()`)
}
