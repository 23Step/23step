//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise

package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/server/ee/auditplugins"
	"github.com/23Step/23step/server/internal/lastlook"
	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/ee/debtradar"
	"github.com/23Step/23step/server/ee/guidecraft"
	"github.com/23Step/23step/server/ee/polygraph"
	"github.com/23Step/23step/server/ee/schemawatch"
	"github.com/23Step/23step/server/ee/stride"
	"github.com/23Step/23step/server/internal/tenant"
	"github.com/23Step/23step/server/ee/testforge"
)

func TestPRSyncFreeActivationAgentNotifierAndSettingsToggles(t *testing.T) {
	ctx := context.Background()
	s := newPRSyncTestServer(t, "prod") // Verify Free plugin activates even in prod without Stripe!
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	email := testOwner
	pOwner, err := s.accounts.PrincipalForEmail(ctx, email)
	if err != nil {
		t.Fatalf("PrincipalForEmail: %v", err)
	}
	rawKey, _, err := s.accounts.CreateKey(ctx, tenant.Principal{
		OrgID:   pOwner.OrgID,
		Email:   email,
		Session: true,
		Scopes:  map[string]bool{tenant.ScopeRead: true, tenant.ScopeWrite: true},
	}, "agent-key", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatalf("CreateKey: %v", err)
	}

	// Create one foreground run and one background run in a session.
	fgRunID := createRunViaAPI(t, ts.URL, rawKey, `{"run_name":"Implement PR Sync","session_id":"sess_prsync_1","prompt":"Ship PR Sync","git_repo":"23Step/23Step.com","git_branch":"feat/pr-sync","screen_w":1280,"screen_h":800,"scale":1}`)
	bgRunID := createRunViaAPI(t, ts.URL, rawKey, `{"run_name":"Background helper","session_id":"sess_prsync_1-bg-task-1","is_background":true,"background_kind":"subagent","screen_w":1280,"screen_h":800,"scale":1}`)

	// 1. Before enabling PR Sync: feedback_seq = 0, X-Step23-PR-Sync = off, and no feedback items.
	fb0, seq0, prHdr0 := fetchRunFeedbackWithHeaders(t, ts.URL, rawKey, fgRunID, "")
	if seq0 != "0" || prHdr0 != "off" || len(fb0.Items) != 0 || fb0.PRSync != nil {
		t.Fatalf("expected seq=0 pr=off and 0 items before PR Sync enabled, got seq=%q pr=%q items=%+v pr_sync=%+v", seq0, prHdr0, fb0.Items, fb0.PRSync)
	}

	// 2. Cloud Free plan cannot enable CodeStamp (402 Payment Required); upgrading to Pro unlocks 1-click enable without per-plugin Stripe checkout!
	freeSubResp := prSyncSessionJSONReq(t, http.MethodPost, ts.URL+"/app/marketplace/plugins/codestamp/subscribe", "", email)
	freeSubBody, _ := io.ReadAll(freeSubResp.Body)
	freeSubResp.Body.Close()
	if freeSubResp.StatusCode != http.StatusPaymentRequired || !strings.Contains(string(freeSubBody), "/app/billing?plan=pro") {
		t.Fatalf("expected 402 with upgrade_url on Free Cloud plan, got status=%d body=%s", freeSubResp.StatusCode, string(freeSubBody))
	}
	if err := s.accounts.SetPlan(ctx, pOwner.OrgID, "pro", "active", "cus_prsync_pro", "sub_prsync_pro"); err != nil {
		t.Fatalf("upgrade to pro: %v", err)
	}
	subResp := prSyncSessionJSONReq(t, http.MethodPost, ts.URL+"/app/marketplace/plugins/codestamp/subscribe", "", email)
	defer subResp.Body.Close()
	if subResp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(subResp.Body)
		t.Fatalf("subscribe codestamp status=%d body=%s", subResp.StatusCode, string(b))
	}
	var subBody map[string]any
	_ = json.NewDecoder(subResp.Body).Decode(&subBody)
	if subBody["mode"] != "included" {
		t.Fatalf("expected mode=included, got %+v", subBody)
	}

	// 3. With CodeStamp enabled (LastLook not yet active): seq=1, X-Step23-PR-Sync=cs:1110,
	//    single commit trailer (23step: /s/<id>) and single PR CodeStamp SVG (/s/<id>/codestamp.svg).
	fb1, seq1, prHdr1 := fetchRunFeedbackWithHeaders(t, ts.URL, rawKey, fgRunID, "")
	if seq1 != "1" || prHdr1 != "cs:1110" {
		t.Fatalf("expected X-Step23-Feedback-Seq=1 and X-Step23-PR-Sync=cs:1110, got seq=%q pr=%q", seq1, prHdr1)
	}
	if fb1.PRSync == nil || !fb1.PRSync.Enabled || fb1.PRSync.State != "cs:1110" || !fb1.PRSync.IncludeCommits || !fb1.PRSync.IncludePRs || !fb1.PRSync.IncludeStepLink || fb1.PRSync.IncludeLastLookBadge || fb1.PRSync.IncludePRPreviews || !strings.HasSuffix(fb1.PRSync.StepBadgeURL, "/codestamp.svg") || len(fb1.PRSync.PluginBadges) != 0 || len(fb1.PRSync.PluginPreviews) != 0 {
		t.Fatalf("unexpected structured single-SVG pr_sync payload without LastLook: %+v", fb1.PRSync)
	}
	if len(fb1.Items) != 1 {
		t.Fatalf("expected 1 CodeStamp instruction item, got %+v", fb1.Items)
	}
	it1 := fb1.Items[0]
	if it1.Kind != "plugin_instruction" || it1.FrameKind != tenant.PluginPRSync || it1.Author != "23step CodeStamp" {
		t.Fatalf("unexpected item kind/frame_kind/author: %+v", it1)
	}
	if !strings.Contains(it1.Comment, "23step: ") || !strings.Contains(it1.Comment, "[![23step CodeStamp](") || !strings.Contains(it1.Comment, "/codestamp.svg") {
		t.Fatalf("expected single commit trailer & single PR CodeStamp SVG, got: %s", it1.Comment)
	}
	if strings.Contains(it1.Comment, "23step-LastLook:") || strings.Contains(it1.Comment, "/badge.svg") || strings.Contains(it1.Comment, "/preview.svg") || strings.Contains(it1.Comment, "/badge/replay.svg") {
		t.Fatalf("did not expect legacy multi-badge/preview URLs in single-SVG CodeStamp comment: %s", it1.Comment)
	}

	// Background runs must NEVER receive CodeStamp instructions.
	fbBg, seqBg, prHdrBg := fetchRunFeedbackWithHeaders(t, ts.URL, rawKey, bgRunID, "")
	if seqBg != "0" || prHdrBg != "off" || len(fbBg.Items) != 0 {
		t.Fatalf("background run should not receive CodeStamp, got seq=%q pr=%q items=%+v", seqBg, prHdrBg, fbBg.Items)
	}

	// 4. Enable LastLook for the org: state token updates (cs:1110:lastlook), while PR output STILL stays ONE single CodeStamp SVG and ONE single commit trailer!
	if _, err := s.accounts.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
		OrgID:               pOwner.OrgID,
		PluginID:            tenant.PluginLastLook,
		Status:              "active",
		Enabled:             true,
		EnabledSet:          true,
		TriggerMode:         tenant.TriggerModeSmartAuto,
		IncludedMonthlyDocs: 150,
	}); err != nil {
		t.Fatalf("enable lastlook sub: %v", err)
	}
	fb2, _, prHdr2 := fetchRunFeedbackWithHeaders(t, ts.URL, rawKey, fgRunID, "since_seq=1&pr_sync_state=cs:1110")
	if prHdr2 != "cs:1110:lastlook" {
		t.Fatalf("expected X-Step23-PR-Sync=cs:1110:lastlook after LastLook enabled, got %q", prHdr2)
	}
	if len(fb2.Items) != 1 || fb2.PRSync == nil || !strings.HasSuffix(fb2.PRSync.StepBadgeURL, "/codestamp.svg") || len(fb2.PRSync.PluginBadges) != 0 || len(fb2.PRSync.PluginPreviews) != 0 {
		t.Fatalf("expected single-SVG PRSync payload with LastLook enabled, got items=%+v pr_sync=%+v", fb2.Items, fb2.PRSync)
	}
	it2 := fb2.Items[0]
	if it2.ID == it1.ID {
		t.Fatalf("expected item ID fingerprint to change when LastLook becomes active: %q", it2.ID)
	}
	if !strings.Contains(it2.Comment, "[![23step CodeStamp](") || !strings.Contains(it2.Comment, "/s/"+fb2.ShareID+"/codestamp.svg") || strings.Contains(it2.Comment, "23step-LastLook:") || strings.Contains(it2.Comment, "/c/") {
		t.Fatalf("expected single CodeStamp SVG + single 23step commit trailer even when LastLook is active:\n%s", it2.Comment)
	}

	// Unchanged since_seq + pr_sync_state must still return 304 Not Modified.
	nmReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/runs/"+fgRunID+"/feedback?include_session=1&since_seq=1&pr_sync_state=cs:1110:lastlook", nil)
	nmReq.Header.Set("Authorization", "Bearer "+rawKey)
	nmResp, err := http.DefaultClient.Do(nmReq)
	if err != nil {
		t.Fatalf("GET 304 feedback: %v", err)
	}
	nmResp.Body.Close()
	if nmResp.StatusCode != http.StatusNotModified || nmResp.Header.Get("X-Step23-PR-Sync") != "cs:1110:lastlook" {
		t.Fatalf("expected 304 with X-Step23-PR-Sync=cs:1110:lastlook, got status=%d hdr=%q", nmResp.StatusCode, nmResp.Header.Get("X-Step23-PR-Sync"))
	}

	// 5. Toggle commits off via plugin settings (action=prsync_config): commit trailer disappears, single PR CodeStamp remains.
	cfgResp := prSyncSessionJSONReq(t, http.MethodPost, ts.URL+"/app/marketplace/plugins/codestamp/settings",
		`{"action":"prsync_config","include_commits":false,"include_prs":true,"include_step_link":true,"include_lastlook_badge":true}`, email)
	if cfgResp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(cfgResp.Body)
		t.Fatalf("save prsync_config: status=%d body=%s", cfgResp.StatusCode, string(b))
	}
	cfgResp.Body.Close()

	fb3, _, prHdr3 := fetchRunFeedbackWithHeaders(t, ts.URL, rawKey, fgRunID, "since_seq=1&pr_sync_state=cs:1110:lastlook")
	if prHdr3 != "cs:0110:lastlook" || fb3.PRSync == nil || fb3.PRSync.IncludeCommits || !fb3.PRSync.IncludePRs {
		t.Fatalf("expected updated pr_sync cs:0110:lastlook after disabling commits, got hdr=%q pr_sync=%+v", prHdr3, fb3.PRSync)
	}
	if len(fb3.Items) != 1 {
		t.Fatalf("expected 1 item after disabling commits, got %+v", fb3.Items)
	}
	if strings.Contains(fb3.Items[0].Comment, "git commit") || !strings.Contains(fb3.Items[0].Comment, "/codestamp.svg") {
		t.Fatalf("expected PR footer without commit trailer, got:\n%s", fb3.Items[0].Comment)
	}

	// 6. Personal mute via /app/settings (action=prsync_personal, enabled=false) suppresses notifier for owner!
	csrfTok := s.csrfToken(email)
	muteResp := prSyncSessionJSONReq(t, http.MethodPost, ts.URL+"/app/settings",
		`{"action":"prsync_personal","enabled":false,"csrf":"`+csrfTok+`"}`, email)
	if muteResp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(muteResp.Body)
		t.Fatalf("mute prsync personal: status=%d body=%s", muteResp.StatusCode, string(b))
	}
	muteResp.Body.Close()

	fbMuted, seqMuted, prHdrMuted := fetchRunFeedbackWithHeaders(t, ts.URL, rawKey, fgRunID, "")
	if seqMuted != "0" || prHdrMuted != "off" || len(fbMuted.Items) != 0 {
		t.Fatalf("expected seq=0 pr=off and 0 items when personally muted, got seq=%q pr=%q items=%+v", seqMuted, prHdrMuted, fbMuted.Items)
	}

	// Verify /app/marketplace/codestamp renders HTML cleanly, shows muted badge,
	// and does not expose implementation details in user-facing copy.
	pageResp := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/codestamp", "", email)
	pageBytes := readBody(t, pageResp)
	if pageResp.StatusCode != http.StatusOK || !strings.Contains(pageBytes, "CodeStamp") || !strings.Contains(pageBytes, "Muted in your personal Settings") {
		t.Fatalf("expected CodeStamp page with muted status, got status=%d", pageResp.StatusCode)
	}
	for _, forbidden := range []string{"agent notifier", "OAuth", "Deterministic", "badge.svg", "codestamp.svg", "gh pr", "glab mr", "commit trailers", "revalidate", "queues synthesis", "SVG badge"} {
		if strings.Contains(strings.ToLower(pageBytes), strings.ToLower(forbidden)) {
			t.Fatalf("CodeStamp page should not explain implementation detail %q", forbidden)
		}
	}

	// Verify legacy /app/marketplace/cr-badges and /app/marketplace/pr-sync routes are REMOVED (404 Not Found).
	for _, legacyPath := range []string{
		"/app/marketplace/cr-badges",
		"/app/marketplace/cr-badges/settings",
		"/app/marketplace/pr-sync",
		"/app/marketplace/pr-sync/settings",
	} {
		legResp := sessionReq(t, http.MethodGet, ts.URL+legacyPath, "", email)
		legResp.Body.Close()
		if legResp.StatusCode != http.StatusNotFound {
			t.Fatalf("expected removed legacy route %s to return 404, got %d", legacyPath, legResp.StatusCode)
		}
	}

	// Verify /app/settings CodeStamp section avoids implementation details too.
	settingsResp := sessionReq(t, http.MethodGet, ts.URL+"/app/settings", "", email)
	settingsBytes := readBody(t, settingsResp)
	if settingsResp.StatusCode != http.StatusOK || !strings.Contains(settingsBytes, "<h2>CodeStamp</h2>") {
		t.Fatalf("expected settings page with CodeStamp section, got status=%d", settingsResp.StatusCode)
	}
	if idx := strings.Index(settingsBytes, "<h2>CodeStamp</h2>"); idx >= 0 {
		section := settingsBytes[idx:]
		if end := strings.Index(section, "</section>"); end > 0 {
			section = section[:end]
		}
		for _, forbidden := range []string{"Agent Notifier", "agent notifier", "agent notifications", "SVG badge", "commit trailers"} {
			if strings.Contains(section, forbidden) {
				t.Fatalf("/app/settings CodeStamp section should not expose implementation detail %q", forbidden)
			}
		}
	}

	// Verify /app/marketplace/catalog CodeStamp detail card avoids implementation details too.
	catResp := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/catalog", "", email)
	catBytes := readBody(t, catResp)
	if catResp.StatusCode != http.StatusOK || !strings.Contains(catBytes, `id="plugin-codestamp"`) {
		t.Fatalf("expected catalog page with plugin-codestamp detail, got status=%d", catResp.StatusCode)
	}
	if idx := strings.Index(catBytes, `id="plugin-codestamp"`); idx >= 0 {
		section := catBytes[idx:]
		if end := strings.Index(section, "</section>"); end > 0 {
			section = section[:end]
		}
		for _, forbidden := range []string{"agent notifier", "23step notifier", "OAuth", "webhook", "badge.svg", "deterministic", "commit trailers", "SVG badge"} {
			if strings.Contains(strings.ToLower(section), strings.ToLower(forbidden)) {
				t.Fatalf("catalog #plugin-codestamp should not expose implementation detail %q", forbidden)
			}
		}
	}

	// 7. Unsubscribe via codestamp slug removes free plugin immediately (status=canceled).
	unsubResp := prSyncSessionJSONReq(t, http.MethodPost, ts.URL+"/app/marketplace/plugins/codestamp/unsubscribe", "", email)
	if unsubResp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(unsubResp.Body)
		t.Fatalf("unsubscribe pr-sync failed: status=%d body=%s", unsubResp.StatusCode, string(b))
	}
	unsubResp.Body.Close()
	subAfter, err := s.accounts.GetPluginSubscription(ctx, pOwner.OrgID, tenant.PluginPRSync)
	if err != nil || subAfter.Active(time.Now().UTC()) {
		t.Fatalf("expected free plugin to deactivate immediately, got %+v err=%v", subAfter, err)
	}
}

func TestLastLookDeterministicLinkSVGVerdictBadgeAndLazyQueue(t *testing.T) {
	ctx := context.Background()
	s, err := New(Config{
		Token:                         testToken,
		MediaKey:                      testMediaKey,
		Storage:                       "local",
		LocalDir:                      t.TempDir(),
		OwnerEmail:                    testOwner,
		Team:                          testMember,
		Environment:                   "dev",
		SessionCompleteQuiet:          50 * time.Millisecond,
		DisableEmbeddedTemporalWorker: "1",
	})
	if err != nil {
		t.Fatalf("api.New: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	email := testOwner
	pOwner, err := s.accounts.PrincipalForEmail(ctx, email)
	if err != nil {
		t.Fatalf("PrincipalForEmail: %v", err)
	}
	rawKey, _, err := s.accounts.CreateKey(ctx, tenant.Principal{
		OrgID:   pOwner.OrgID,
		Email:   email,
		Session: true,
		Scopes:  map[string]bool{tenant.ScopeRead: true, tenant.ScopeWrite: true},
	}, "bob-key", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatalf("CreateKey: %v", err)
	}

	if _, err := s.accounts.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
		OrgID:               pOwner.OrgID,
		PluginID:            tenant.PluginLastLook,
		Status:              "active",
		Enabled:             true,
		EnabledSet:          true,
		TriggerMode:         tenant.TriggerModeOnDemand,
		IncludedMonthlyDocs: 150,
	}); err != nil {
		t.Fatalf("enable lastlook sub: %v", err)
	}

	_ = createRunViaAPI(t, ts.URL, rawKey, `{"run_name":"Fix login redirect","session_id":"sess_badge_live","prompt":"Fix open redirect in auth.go","git_repo":"acme/secret-repo","git_branch":"fix/auth","screen_w":1280,"screen_h":800,"scale":1}`)

	// Reserve deterministic LastLook link before LastLook has run.
	shareID, err := s.accounts.EnsureLastLookLink(ctx, pOwner.OrgID, "sess_badge_live")
	if err != nil || !contract.ValidShareID(shareID) {
		t.Fatalf("EnsureLastLookLink: shareID=%q err=%v", shareID, err)
	}
	if again, _ := s.accounts.EnsureLastLookLink(ctx, pOwner.OrgID, "sess_badge_live"); again != shareID {
		t.Fatalf("expected deterministic shareID %q, got %q", shareID, again)
	}

	// 1. Unauthenticated GitHub camo fetch of /c/<id>/badge.svg BEFORE LastLook exists (trigger_mode=on_demand)
	//    -> clearly shows "On demand · Run" (NOT misleading "Analyzing...") with no-cache + ETag headers!
	b1, err := http.Get(ts.URL + "/c/" + shareID + "/badge.svg")
	if err != nil {
		t.Fatalf("GET badge.svg: %v", err)
	}
	body1, _ := io.ReadAll(b1.Body)
	b1.Body.Close()
	if b1.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for reserved badge.svg, got %d", b1.StatusCode)
	}
	if !strings.Contains(b1.Header.Get("Content-Type"), "image/svg+xml") {
		t.Fatalf("expected image/svg+xml, got %q", b1.Header.Get("Content-Type"))
	}
	if !strings.Contains(b1.Header.Get("Cache-Control"), "no-cache") {
		t.Fatalf("expected no-cache Cache-Control for GitHub camo, got %q", b1.Header.Get("Cache-Control"))
	}
	etag1 := b1.Header.Get("ETag")
	if etag1 == "" || !strings.Contains(string(body1), "On demand · Run") || strings.Contains(string(body1), "Analyzing...") {
		t.Fatalf("expected On demand · Run SVG + ETag when trigger_mode=on_demand, got etag=%q svg=%s", etag1, string(body1))
	}

	// If-None-Match returns 304 Not Modified.
	nmReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/c/"+shareID+"/badge.svg", nil)
	nmReq.Header.Set("If-None-Match", etag1)
	nmResp, err := http.DefaultClient.Do(nmReq)
	if err != nil || nmResp.StatusCode != http.StatusNotModified {
		t.Fatalf("expected 304 Not Modified for matching ETag, got resp=%v err=%v", nmResp, err)
	}
	nmResp.Body.Close()

	// 2. Clicking /c/<shareID> BEFORE LastLook exists auto-queues LastLook instead of returning 404,
	//    and the badge immediately transitions from "On demand · Run" to "Analyzing..." with a new ETag!
	cResp := prSyncSessionJSONReq(t, http.MethodGet, ts.URL+"/c/"+shareID, "", email)
	cBody, _ := io.ReadAll(cResp.Body)
	cResp.Body.Close()
	if cResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 lazy-queued LastLook doc, got %d body=%s", cResp.StatusCode, string(cBody))
	}
	bQueued, err := http.Get(ts.URL + "/c/" + shareID + "/badge.svg")
	if err != nil {
		t.Fatalf("GET queued badge.svg: %v", err)
	}
	bodyQueued, _ := io.ReadAll(bQueued.Body)
	bQueued.Body.Close()
	if bQueued.StatusCode != http.StatusOK || bQueued.Header.Get("ETag") == etag1 || strings.Contains(string(bodyQueued), "On demand · Run") {
		t.Fatalf("expected badge to transition away from On demand after click-to-run, got etag=%q svg=%s", bQueued.Header.Get("ETag"), string(bodyQueued))
	}

	// 3. Persist a ready LastLook with sensitive filename/email/repo and verify badge updates live WITHOUT leaking PII!
	sc := lastlook.StructuredLastLook{
		Verdict: lastlook.VerdictNeedsVerification,
		DiffTriage: []lastlook.DiffTriageItem{
			{Tier: lastlook.TierMustRead, File: "internal/secret/auth_handler.go"},
		},
		WhatLastLookCaught: []lastlook.FindingItem{
			{Severity: "high", Title: "Missing redirect allowlist in internal/secret/auth_handler.go"},
			{Severity: "verified", Title: "Unit tests passed"},
		},
	}
	scRaw, _ := json.Marshal(sc)
	if err := s.accounts.UpsertLastLookDocument(ctx, tenant.LastLookDocument{
		OrgID:           pOwner.OrgID,
		SessionID:       "sess_badge_live",
		SessionRevision: 2,
		Status:          tenant.LastLookStatusReady,
		Title:           "Fix open redirect",
		OwnerEmail:      email,
		GitRepo:         "acme/secret-repo",
		Verdict:         lastlook.VerdictNeedsVerification,
		SectionsJSON:    string(scRaw),
	}); err != nil {
		t.Fatalf("UpsertLastLookDocument: %v", err)
	}

	b2, err := http.Get(ts.URL + "/c/" + shareID + "/badge.svg")
	if err != nil {
		t.Fatalf("GET ready badge.svg: %v", err)
	}
	body2, _ := io.ReadAll(b2.Body)
	b2.Body.Close()
	svg2 := string(body2)
	if b2.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for ready badge.svg, got %d", b2.StatusCode)
	}
	if b2.Header.Get("ETag") == etag1 {
		t.Fatalf("expected ETag to change after LastLook finished: %q", etag1)
	}
	if !strings.Contains(svg2, "Needs verification") || !strings.Contains(svg2, "1 risk") || !strings.Contains(svg2, `height="24"`) {
		t.Fatalf("expected 24px Needs verification · 1 risk SVG, got: %s", svg2)
	}
	for _, secret := range []string{"secret-repo", "auth_handler.go", email, "open redirect"} {
		if strings.Contains(svg2, secret) {
			t.Fatalf("badge SVG must never leak %q: %s", secret, svg2)
		}
	}

	// 4. Unauthenticated fetch of static companion /badge/replay.svg matches 24px height + supports ETag 304.
	r1, err := http.Get(ts.URL + "/badge/replay.svg")
	if err != nil {
		t.Fatalf("GET /badge/replay.svg: %v", err)
	}
	rBody, _ := io.ReadAll(r1.Body)
	r1.Body.Close()
	if r1.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for /badge/replay.svg, got %d", r1.StatusCode)
	}
	if !strings.Contains(r1.Header.Get("Content-Type"), "image/svg+xml") {
		t.Fatalf("expected image/svg+xml for replay badge, got %q", r1.Header.Get("Content-Type"))
	}
	rETag := r1.Header.Get("ETag")
	if rETag == "" || !strings.Contains(string(rBody), `height="24"`) || !strings.Contains(string(rBody), "23step replay") {
		t.Fatalf("unexpected replay badge response: etag=%q body=%s", rETag, string(rBody))
	}
	r304Req, _ := http.NewRequest(http.MethodGet, ts.URL+"/badge/replay.svg", nil)
	r304Req.Header.Set("If-None-Match", rETag)
	r304Resp, err := http.DefaultClient.Do(r304Req)
	if err != nil || r304Resp.StatusCode != http.StatusNotModified {
		t.Fatalf("expected 304 Not Modified for /badge/replay.svg matching ETag, got resp=%v err=%v", r304Resp, err)
	}
	r304Resp.Body.Close()
}

func TestHookFormatsPluginInstructionAndSkipsOnStop(t *testing.T) {
	hookPath := filepath.Join("..", "..", "..", ".agents", "hooks", "step23_otel.py")
	if _, err := os.Stat(hookPath); err != nil {
		t.Skipf("hook script not found at %s", hookPath)
	}
	pyCode := `
import importlib.util, sys, tempfile
spec = importlib.util.spec_from_file_location("step23_otel", sys.argv[1])
mod = importlib.util.module_from_spec(spec)
spec.loader.exec_module(mod)

item = {
    "id": "prsync:sess_1:1111:1",
    "kind": "plugin_instruction",
    "frame_kind": "pr-sync",
    "author": "23step CR Badges",
    "comment": "CR Badges is enabled.\n- Git commits: 23step: https://app.23step.com/s/abc",
}
formatted = mod.format_feedback_for_agent([item])
assert "[23step CR Badges]" in formatted, formatted
assert "A reviewer added feedback" not in formatted, formatted
assert "https://app.23step.com/s/abc" in formatted, formatted

with tempfile.TemporaryDirectory() as d:
    # On Stop, plugin_instruction must be skipped and NOT marked seen.
    on_stop = mod.consume_unseen_feedback_body(d, {"items": [item]}, skip_plugin_instructions=True)
    assert on_stop == [], f"expected empty on stop, got {on_stop}"
    # On next active turn, it is delivered once and then deduped.
    on_turn = mod.consume_unseen_feedback_body(d, {"items": [item]}, skip_plugin_instructions=False)
    assert len(on_turn) == 1, f"expected 1 on active turn, got {on_turn}"
    on_dup = mod.consume_unseen_feedback_body(d, {"items": [item]}, skip_plugin_instructions=False)
    assert on_dup == [], f"expected deduped on second turn, got {on_dup}"
print("OK")
`
	cmd := exec.Command("python3", "-c", pyCode, hookPath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("python hook verification failed: %v\n%s", err, string(out))
	}
}

func TestHookPRSyncSessionCacheIntentRefreshWebToggleAndAutoAttach(t *testing.T) {
	hookPath := filepath.Join("..", "..", "..", ".agents", "hooks", "step23_otel.py")
	if _, err := os.Stat(hookPath); err != nil {
		t.Skipf("hook script not found at %s", hookPath)
	}

	ctx := context.Background()
	s := newPRSyncTestServer(t, "dev")
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	email := testOwner
	pOwner, err := s.accounts.PrincipalForEmail(ctx, email)
	if err != nil {
		t.Fatalf("PrincipalForEmail: %v", err)
	}
	rawKey, _, err := s.accounts.CreateKey(ctx, tenant.Principal{
		OrgID:   pOwner.OrgID,
		Email:   email,
		Session: true,
		Scopes:  map[string]bool{tenant.ScopeRead: true, tenant.ScopeWrite: true},
	}, "hook-prsync-key", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatalf("CreateKey: %v", err)
	}

	// Upgrade org to Pro so CodeStamp is unlocked on Cloud, then enable both CodeStamp and LastLook.
	if err := s.accounts.SetPlan(ctx, pOwner.OrgID, "pro", "active", "cus_hook_pro", "sub_hook_pro"); err != nil {
		t.Fatalf("SetPlan pro: %v", err)
	}
	subResp := prSyncSessionJSONReq(t, http.MethodPost, ts.URL+"/app/marketplace/plugins/codestamp/subscribe", "", email)
	subResp.Body.Close()
	if subResp.StatusCode != http.StatusOK {
		t.Fatalf("subscribe codestamp status=%d", subResp.StatusCode)
	}
	if _, err := s.accounts.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
		OrgID:               pOwner.OrgID,
		PluginID:            tenant.PluginLastLook,
		Status:              "active",
		Enabled:             true,
		EnabledSet:          true,
		TriggerMode:         tenant.TriggerModeSmartAuto,
		IncludedMonthlyDocs: 150,
	}); err != nil {
		t.Fatalf("enable lastlook: %v", err)
	}

	tmpDir := t.TempDir()
	prBodyFile := filepath.Join(tmpDir, "pr_body.txt")
	editCountFile := filepath.Join(tmpDir, "edit_count.txt")
	if err := os.WriteFile(prBodyFile, []byte("Summary of cleanup.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(editCountFile, []byte("0"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Mock gh CLI that supports `gh pr view <url> --json body -q .body` and `gh pr edit <url> --body-file -`.
	mockGH := filepath.Join(tmpDir, "gh")
	ghScript := `#!/usr/bin/env python3
import os, sys
body_file = os.environ["MOCK_PR_BODY_FILE"]
cnt_file = os.environ["MOCK_EDIT_COUNT_FILE"]
args = sys.argv[1:]
if len(args) >= 2 and args[0] == "pr" and args[1] == "view":
    with open(body_file, "r", encoding="utf-8") as f:
        sys.stdout.write(f.read())
    sys.exit(0)
if len(args) >= 2 and args[0] == "pr" and args[1] == "edit":
    new_body = sys.stdin.read()
    with open(body_file, "w", encoding="utf-8") as f:
        f.write(new_body)
    with open(cnt_file, "r", encoding="utf-8") as f:
        c = int((f.read() or "0").strip())
    with open(cnt_file, "w", encoding="utf-8") as f:
        f.write(str(c + 1))
    sys.exit(0)
sys.exit(1)
`
	if err := os.WriteFile(mockGH, []byte(ghScript), 0o755); err != nil {
		t.Fatal(err)
	}

	stateRoot := filepath.Join(tmpDir, "state")
	convID := "conv-prsync-e2e-1"

	runHook := func(payload string) map[string]any {
		t.Helper()
		cmd := exec.Command("python3", hookPath, "--step-link")
		cmd.Stdin = strings.NewReader(payload)
		cmd.Env = append(os.Environ(),
			"STEP23_API="+ts.URL,
			"STEP23_OTEL_ENDPOINT="+ts.URL,
			"STEP23_OTEL_KEY="+rawKey,
			"STEP23_STATE_ROOT="+stateRoot,
			"STEP23_NO_DAEMON=1",
			"STEP23_SYNC_EXPORT=1",
			"STEP23_GH_BIN="+mockGH,
			"MOCK_PR_BODY_FILE="+prBodyFile,
			"MOCK_EDIT_COUNT_FILE="+editCountFile,
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("hook failed: %v\n%s", err, string(out))
		}
		trimmed := strings.TrimSpace(string(out))
		var parsed map[string]any
		if trimmed != "" {
			lines := strings.Split(trimmed, "\n")
			if err := json.Unmarshal([]byte(lines[len(lines)-1]), &parsed); err != nil {
				t.Fatalf("invalid hook JSON %q: %v", trimmed, err)
			}
		}
		return parsed
	}
	injectedText := func(res map[string]any) string {
		steps, _ := res["injectSteps"].([]any)
		var parts []string
		for _, st := range steps {
			m, _ := st.(map[string]any)
			sm, _ := m["systemMessage"].(map[string]any)
			if txt, _ := sm["systemMessage"].(string); txt != "" {
				parts = append(parts, txt)
			}
		}
		return strings.Join(parts, "\n")
	}

	// Turn 1: normal task -> delivers single-SVG CodeStamp instruction once and caches prsync.json.
	t1 := runHook(`{"hookEventName":"PreInvocation","conversationId":"` + convID + `","invocationNum":1,"lastUserInput":"<USER_REQUEST>\nFix button alignment\n</USER_REQUEST>"}`)
	t1Text := injectedText(t1)
	if !strings.Contains(t1Text, "[23step CodeStamp]") || !strings.Contains(t1Text, "/codestamp.svg") {
		t.Fatalf("expected Turn 1 to inject [23step CodeStamp] instruction with /codestamp.svg, got:\n%s", t1Text)
	}
	// Turn 1 second invocation -> must NOT duplicate [23step CodeStamp].
	t1b := runHook(`{"hookEventName":"PreInvocation","conversationId":"` + convID + `","invocationNum":2,"lastUserInput":"<USER_REQUEST>\nFix button alignment\n</USER_REQUEST>"}`)
	if strings.Contains(injectedText(t1b), "[23step CodeStamp]") || strings.Contains(injectedText(t1b), "[23step CR Badges]") {
		t.Fatalf("did not expect duplicate CodeStamp on Turn 1 invocation 2: %s", injectedText(t1b))
	}
	runHook(`{"hookEventName":"Stop","conversationId":"` + convID + `","terminationReason":"NO_TOOL_CALL"}`)

	// Turn 2: non-git follow-up -> 0 CodeStamp prompt bloat!
	t2 := runHook(`{"hookEventName":"PreInvocation","conversationId":"` + convID + `","invocationNum":1,"lastUserInput":"<USER_REQUEST>\nAlso adjust padding\n</USER_REQUEST>"}`)
	t2Text := injectedText(t2)
	if !strings.Contains(t2Text, "[23step Active Step]") {
		t.Fatalf("expected Turn 2 active step link, got:\n%s", t2Text)
	}
	if strings.Contains(t2Text, "[23step CodeStamp]") || strings.Contains(t2Text, "[23step CR Badges]") {
		t.Fatalf("did not expect CodeStamp injection on non-git Turn 2:\n%s", t2Text)
	}
	runHook(`{"hookEventName":"Stop","conversationId":"` + convID + `","terminationReason":"NO_TOOL_CALL"}`)

	// Turn 3: follow-up "push and merge" -> intent-triggered local refresh injects single-SVG CodeStamp with Turn 3 step link + /codestamp.svg!
	t3 := runHook(`{"hookEventName":"PreInvocation","conversationId":"` + convID + `","invocationNum":1,"lastUserInput":"<USER_REQUEST>\npush and merge\n</USER_REQUEST>"}`)
	t3Text := injectedText(t3)
	if (!strings.Contains(t3Text, "[23step CodeStamp]") && !strings.Contains(t3Text, "[23step CR Badges]")) || !strings.Contains(t3Text, "/codestamp.svg") || !strings.Contains(t3Text, "23step: ") || strings.Contains(t3Text, "23step-LastLook:") {
		t.Fatalf("expected intent-triggered single-SVG CodeStamp on Turn 3 'push and merge', got:\n%s", t3Text)
	}
	// Turn 3 second invocation -> deduped within Turn 3.
	t3b := runHook(`{"hookEventName":"PreInvocation","conversationId":"` + convID + `","invocationNum":2,"lastUserInput":"<USER_REQUEST>\npush and merge\n</USER_REQUEST>"}`)
	if strings.Contains(injectedText(t3b), "[23step CodeStamp]") || strings.Contains(injectedText(t3b), "[23step CR Badges]") {
		t.Fatalf("did not expect duplicate intent injection on Turn 3 invocation 2:\n%s", injectedText(t3b))
	}

	// Turn 3 PostToolUse: gh pr create finished without CodeStamp footer -> hook auto-attaches ONE single codestamp.svg via mock gh pr edit!
	postPR := `{"hookEventName":"PostToolUse","conversationId":"` + convID + `","stepIdx":5,"toolCall":{"id":"tc-pr-1","name":"run_command","args":{"CommandLine":"gh pr create --title test --body hi"}},"toolResponse":"https://github.com/23Step/23Step.com/pull/91\n"}`
	runHook(postPR)
	editedBodyBytes, _ := os.ReadFile(prBodyFile)
	editedBody := string(editedBodyBytes)
	if !strings.Contains(editedBody, "/codestamp.svg") || strings.Contains(editedBody, "/badge.svg") || strings.Contains(editedBody, "/preview.svg") || strings.Contains(editedBody, "[![23step LastLook](") {
		t.Fatalf("expected PostToolUse auto-attach to append single /codestamp.svg image cleanly, got:\n%s", editedBody)
	}
	cnt1, _ := os.ReadFile(editCountFile)
	if strings.TrimSpace(string(cnt1)) != "1" {
		t.Fatalf("expected exactly 1 gh pr edit call, got %q", string(cnt1))
	}
	// Repeat same PostToolUse -> idempotent (no second edit).
	runHook(postPR)
	cnt2, _ := os.ReadFile(editCountFile)
	if strings.TrimSpace(string(cnt2)) != "1" {
		t.Fatalf("expected idempotent PostToolUse auto-attach (still 1 edit), got %q", string(cnt2))
	}
	runHook(`{"hookEventName":"Stop","conversationId":"` + convID + `","terminationReason":"NO_TOOL_CALL"}`)

	// Turn 4: Mute PR Sync personally in 23step web -> neither intent prompt NOR PostToolUse auto-attach fires!
	csrfTok := s.csrfToken(email)
	muteResp := prSyncSessionJSONReq(t, http.MethodPost, ts.URL+"/app/settings",
		`{"action":"prsync_personal","enabled":false,"csrf":"`+csrfTok+`"}`, email)
	muteResp.Body.Close()
	if muteResp.StatusCode != http.StatusOK {
		t.Fatalf("mute prsync personal status=%d", muteResp.StatusCode)
	}
	t4 := runHook(`{"hookEventName":"PreInvocation","conversationId":"` + convID + `","invocationNum":1,"lastUserInput":"<USER_REQUEST>\npush and merge\n</USER_REQUEST>"}`)
	if strings.Contains(injectedText(t4), "[23step CR Badges]") || strings.Contains(injectedText(t4), "[23step PR Sync]") {
		t.Fatalf("expected web personal mute to suppress Turn 4 intent refresh, got:\n%s", injectedText(t4))
	}
	if err := os.WriteFile(prBodyFile, []byte("Plain PR without badge.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	postPRMuted := `{"hookEventName":"PostToolUse","conversationId":"` + convID + `","stepIdx":9,"toolCall":{"id":"tc-pr-2","name":"run_command","args":{"CommandLine":"gh pr create --title muted --body hi"}},"toolResponse":"https://github.com/23Step/23Step.com/pull/92\n"}`
	runHook(postPRMuted)
	cnt3, _ := os.ReadFile(editCountFile)
	if strings.TrimSpace(string(cnt3)) != "1" {
		t.Fatalf("expected web personal mute to block PostToolUse gh pr edit, got edit_count=%q", string(cnt3))
	}
	runHook(`{"hookEventName":"Stop","conversationId":"` + convID + `","terminationReason":"NO_TOOL_CALL"}`)

	// Turn 5: Re-enable personal PR Sync, but turn OFF Pull & merge requests in 23step web -> PostToolUse must NOT edit PR!
	unmuteResp := prSyncSessionJSONReq(t, http.MethodPost, ts.URL+"/app/settings",
		`{"action":"prsync_personal","enabled":true,"csrf":"`+csrfTok+`"}`, email)
	unmuteResp.Body.Close()
	noPRsResp := prSyncSessionJSONReq(t, http.MethodPost, ts.URL+"/app/marketplace/plugins/codestamp/settings",
		`{"action":"prsync_config","include_commits":true,"include_prs":false,"include_step_link":true,"include_lastlook_badge":true}`, email)
	noPRsResp.Body.Close()
	if noPRsResp.StatusCode != http.StatusOK {
		t.Fatalf("disable include_prs status=%d", noPRsResp.StatusCode)
	}
	runHook(`{"hookEventName":"PreInvocation","conversationId":"` + convID + `","invocationNum":1,"lastUserInput":"<USER_REQUEST>\ncommit changes\n</USER_REQUEST>"}`)
	postPRDisabled := `{"hookEventName":"PostToolUse","conversationId":"` + convID + `","stepIdx":12,"toolCall":{"id":"tc-pr-3","name":"run_command","args":{"CommandLine":"gh pr create --title noprs --body hi"}},"toolResponse":"https://github.com/23Step/23Step.com/pull/93\n"}`
	runHook(postPRDisabled)
	cnt4, _ := os.ReadFile(editCountFile)
	if strings.TrimSpace(string(cnt4)) != "1" {
		t.Fatalf("expected include_prs=false in 23step web to block PostToolUse gh pr edit, got edit_count=%q", string(cnt4))
	}
}

func TestPRSyncAllPluginsLiveSVGBadgesLazyQueueAndSettings(t *testing.T) {
	ctx := context.Background()
	s := newPRSyncTestServer(t, "dev")
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	email := testOwner
	pOwner, err := s.accounts.PrincipalForEmail(ctx, email)
	if err != nil {
		t.Fatalf("PrincipalForEmail: %v", err)
	}
	if err := s.accounts.SetPlan(ctx, pOwner.OrgID, "enterprise", "active", "", ""); err != nil {
		t.Fatalf("SetPlan enterprise: %v", err)
	}
	rawKey, _, err := s.accounts.CreateKey(ctx, tenant.Principal{
		OrgID:   pOwner.OrgID,
		Email:   email,
		Session: true,
		Scopes:  map[string]bool{tenant.ScopeRead: true, tenant.ScopeWrite: true},
	}, "all-plugins-key", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatalf("CreateKey: %v", err)
	}

	// Enable CodeStamp + primary smart_auto plugins (LastLook, Aegis, ShipLog) + on_demand sub-tools.
	subResp := prSyncSessionJSONReq(t, http.MethodPost, ts.URL+"/app/marketplace/plugins/codestamp/subscribe", "", email)
	subResp.Body.Close()
	if subResp.StatusCode != http.StatusOK {
		t.Fatalf("subscribe codestamp status=%d", subResp.StatusCode)
	}
	for _, sp := range tenant.AllPRSyncPlugins() {
		trig := tenant.TriggerModeOnDemand
		if sp.DefaultAuto {
			trig = tenant.TriggerModeSmartAuto
		}
		if _, err := s.accounts.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
			OrgID:               pOwner.OrgID,
			PluginID:            sp.ID,
			Status:              "active",
			Enabled:             true,
			EnabledSet:          true,
			TriggerMode:         trig,
			IncludedMonthlyDocs: 150,
		}); err != nil {
			t.Fatalf("enable %s: %v", sp.ID, err)
		}
	}

	sessID := "sess_all_plugins_prsync"
	runID := createRunViaAPI(t, ts.URL, rawKey, `{"run_name":"Multi-plugin CodeStamp","session_id":"`+sessID+`","prompt":"Ship unified CodeStamp","git_repo":"acme/secret-repo","git_branch":"feat/all-badges","screen_w":1280,"screen_h":800,"scale":1}`)

	// 1. Default feedback emits ONE single CodeStamp SVG (/s/<share>/codestamp.svg) and ONE single commit trailer (23step: /s/<share>),
	//    while the state token tracks active auto plugins (lastlook, aegis, shiplog) shown inside the single SVG.
	fb1, _, prHdr1 := fetchRunFeedbackWithHeaders(t, ts.URL, rawKey, runID, "")
	if prHdr1 != "cs:1110:lastlook,aegis,shiplog" {
		t.Fatalf("expected X-Step23-PR-Sync=cs:1110:lastlook,aegis,shiplog, got %q", prHdr1)
	}
	if fb1.PRSync == nil || !strings.HasSuffix(fb1.PRSync.StepBadgeURL, "/s/"+fb1.ShareID+"/codestamp.svg") || len(fb1.PRSync.PluginBadges) != 0 || len(fb1.PRSync.PluginPreviews) != 0 {
		t.Fatalf("expected single-SVG PRSync payload, got %+v", fb1.PRSync)
	}
	if len(fb1.Items) != 1 {
		t.Fatalf("expected 1 CodeStamp item, got %+v", fb1.Items)
	}
	if !strings.Contains(fb1.Items[0].Comment, "23step: ") || !strings.Contains(fb1.Items[0].Comment, "[![23step CodeStamp](") || !strings.Contains(fb1.Items[0].Comment, "/s/"+fb1.ShareID+"/codestamp.svg") {
		t.Fatalf("expected single CodeStamp SVG & commit trailer in comment:\n%s", fb1.Items[0].Comment)
	}
	for _, forbidden := range []string{"23step-LastLook:", "23step-Aegis:", "23step-ShipLog:", "/badge.svg", "/preview.svg"} {
		if strings.Contains(fb1.Items[0].Comment, forbidden) {
			t.Fatalf("did not expect legacy multi-badge token %q in CodeStamp comment:\n%s", forbidden, fb1.Items[0].Comment)
		}
	}

	// 1b. Verify live single-SVG GET /s/{shareID}/codestamp.svg BEFORE plugins finish -> Analyzing compact card + ETag 304!
	csPendingResp, err := http.Get(ts.URL + "/s/" + fb1.ShareID + "/codestamp.svg")
	if err != nil {
		t.Fatalf("GET pending codestamp.svg: %v", err)
	}
	csPendingBody, _ := io.ReadAll(csPendingResp.Body)
	csPendingResp.Body.Close()
	if csPendingResp.StatusCode != http.StatusOK || !strings.Contains(csPendingResp.Header.Get("Content-Type"), "image/svg+xml") || !strings.Contains(csPendingResp.Header.Get("Content-Security-Policy"), "sandbox") {
		t.Fatalf("unexpected pending codestamp.svg headers: status=%d ct=%q csp=%q", csPendingResp.StatusCode, csPendingResp.Header.Get("Content-Type"), csPendingResp.Header.Get("Content-Security-Policy"))
	}
	if !strings.Contains(string(csPendingBody), "23step CodeStamp") || !strings.Contains(string(csPendingBody), "Analyzing 3 plugins") {
		t.Fatalf("expected pending CodeStamp SVG analyzing 3 plugins, got:\n%s", string(csPendingBody))
	}
	csPendingETag := csPendingResp.Header.Get("ETag")
	csCondReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/s/"+fb1.ShareID+"/codestamp.svg", nil)
	csCondReq.Header.Set("If-None-Match", csPendingETag)
	csCondResp, err := http.DefaultClient.Do(csCondReq)
	if err != nil || csCondResp.StatusCode != http.StatusNotModified {
		t.Fatalf("expected 304 for matching CodeStamp ETag, got resp=%v err=%v", csCondResp, err)
	}
	csCondResp.Body.Close()

	// 2. Clicking a reserved deterministic Aegis link (/a/<shareID>) BEFORE Aegis runs lazy-queues it (200 OK instead of 404)!
	aegisShareID, _ := s.accounts.EnsurePluginLink(ctx, pOwner.OrgID, tenant.PluginAegis, sessID)
	aResp := prSyncSessionJSONReq(t, http.MethodGet, ts.URL+"/a/"+aegisShareID, "", email)
	aBody, _ := io.ReadAll(aResp.Body)
	aResp.Body.Close()
	if aResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 lazy-queued Aegis doc at /a/%s, got %d body=%s", aegisShareID, aResp.StatusCode, string(aBody))
	}

	// 3. Explicitly enable DebtRadar & disable ShipLog in CodeStamp settings -> state token updates immediately.
	cfgResp := prSyncSessionJSONReq(t, http.MethodPost, ts.URL+"/app/marketplace/plugins/codestamp/settings",
		`{"action":"prsync_config","include_commits":true,"include_prs":true,"include_step_link":true,"include_lastlook_badge":true,"include_pr_previews":true,"plugin_badges":{"debtradar":true,"shiplog":false}}`, email)
	cfgResp.Body.Close()
	if cfgResp.StatusCode != http.StatusOK {
		t.Fatalf("save codestamp plugin_badges status=%d", cfgResp.StatusCode)
	}
	fb2, _, prHdr2 := fetchRunFeedbackWithHeaders(t, ts.URL, rawKey, runID, "since_seq=1&pr_sync_state="+prHdr1)
	if prHdr2 != "cs:1110:lastlook,debtradar,aegis" {
		t.Fatalf("expected updated X-Step23-PR-Sync=cs:1110:lastlook,debtradar,aegis, got %q", prHdr2)
	}
	if !strings.Contains(fb2.Items[0].Comment, "/s/"+fb1.ShareID+"/codestamp.svg") {
		t.Fatalf("expected single codestamp.svg link in updated comment:\n%s", fb2.Items[0].Comment)
	}

	// 3b. Persist ready LastLook, DebtRadar, and Aegis docs on sessID -> /s/{shareID}/codestamp.svg updates live into ONE rich unified SVG!
	csLastLookSec, _ := json.Marshal(lastlook.StructuredLastLook{
		Score:   91,
		Verdict: lastlook.VerdictSafeToMerge,
		DiffTriage: []lastlook.DiffTriageItem{
			{Tier: lastlook.TierMustRead, File: "secret/billing.go"},
		},
	})
	_ = s.accounts.UpsertLastLookDocument(ctx, tenant.LastLookDocument{
		OrgID: pOwner.OrgID, SessionID: sessID, Status: tenant.LastLookStatusReady,
		Title: "Secret LastLook Title", OwnerEmail: email, GitRepo: "acme/secret-repo",
		Verdict: lastlook.VerdictSafeToMerge, SectionsJSON: string(csLastLookSec),
	})
	_ = s.accounts.UpsertDebtRadarDocument(ctx, tenant.DebtRadarDocument{
		OrgID: pOwner.OrgID, SessionID: sessID, Status: tenant.DebtRadarStatusReady,
		Title: "Secret Debt Title", OwnerEmail: email, GitRepo: "acme/secret-repo",
		Score: 72, ShortcutCount: 3, Verdict: debtradar.VerdictTriage,
	})
	_ = s.accounts.UpsertAuditDocument(ctx, tenant.AuditDocument{
		OrgID: pOwner.OrgID, PluginID: tenant.PluginAegis, SessionID: sessID, Status: tenant.LastLookStatusReady,
		Title: "Secret Aegis Title", OwnerEmail: email, GitRepo: "acme/secret-repo",
		Score: 96, Verdict: auditplugins.VerdictPass,
	})
	csReadyResp, err := http.Get(ts.URL + "/s/" + fb1.ShareID + "/codestamp.svg")
	if err != nil {
		t.Fatalf("GET ready codestamp.svg: %v", err)
	}
	csReadyRaw, _ := io.ReadAll(csReadyResp.Body)
	csReadyResp.Body.Close()
	csReadySVG := string(csReadyRaw)
	if csReadyResp.StatusCode != http.StatusOK || csReadyResp.Header.Get("ETag") == csPendingETag {
		t.Fatalf("expected ready codestamp.svg with fresh ETag, status=%d", csReadyResp.StatusCode)
	}
	for _, want := range []string{
		"23step CodeStamp",
		"91/100 · Safe to merge",
		"LastLook · 91/100 · Safe to merge",
		"DebtRadar · 72/100 · 3 shortcuts",
		"Aegis · 96/100 · Pass",
		"secret/billing.go",
		"Sign in to open step replay &amp; select any plugin",
	} {
		if !strings.Contains(csReadySVG, want) {
			t.Fatalf("ready codestamp.svg missing %q:\n%s", want, csReadySVG)
		}
	}
	if strings.Contains(csReadySVG, "ShipLog") || strings.Contains(csReadySVG, email) {
		t.Fatalf("ready codestamp.svg must exclude disabled ShipLog and owner email:\n%s", csReadySVG)
	}

	// 4. Verify EVERY single one of the 11 plugins' /<short>/{id}/badge.svg endpoints:
	//    pending SVG before doc exists -> live scored/status SVG once ready, with 24px height & zero PII!
	sessBadges := "sess_all_11_svg_badges"
	for _, sp := range tenant.AllPRSyncPlugins() {
		shareID, lerr := s.accounts.EnsurePluginLink(ctx, pOwner.OrgID, sp.ID, sessBadges)
		if lerr != nil || shareID == "" {
			t.Fatalf("EnsurePluginLink(%s): shareID=%q err=%v", sp.ID, shareID, lerr)
		}
		bPending, err := http.Get(ts.URL + sp.ShortPrefix + shareID + "/badge.svg")
		if err != nil {
			t.Fatalf("GET pending %s badge: %v", sp.ID, err)
		}
		pBytes, _ := io.ReadAll(bPending.Body)
		bPending.Body.Close()
		if bPending.StatusCode != http.StatusOK || !strings.Contains(string(pBytes), `height="24"`) || !strings.Contains(string(pBytes), sp.Label) {
			t.Fatalf("unexpected pending badge for %s: status=%d svg=%s", sp.ID, bPending.StatusCode, string(pBytes))
		}
		if sp.DefaultAuto && strings.Contains(string(pBytes), "On demand · Run") {
			t.Fatalf("smart_auto plugin %s should show active pending state, not On demand: %s", sp.ID, string(pBytes))
		}
		if !sp.DefaultAuto && !strings.Contains(string(pBytes), "On demand · Run") {
			t.Fatalf("on_demand plugin %s should show On demand · Run before queued: %s", sp.ID, string(pBytes))
		}
		etagPending := bPending.Header.Get("ETag")
		nmReq, _ := http.NewRequest(http.MethodGet, ts.URL+sp.ShortPrefix+shareID+"/badge.svg", nil)
		nmReq.Header.Set("If-None-Match", etagPending)
		nmResp, err := http.DefaultClient.Do(nmReq)
		if err != nil || nmResp.StatusCode != http.StatusNotModified {
			t.Fatalf("expected 304 for %s pending badge, got resp=%v err=%v", sp.ID, nmResp, err)
		}
		nmResp.Body.Close()
	}

	// Persist ready documents with realistic scores/status/counts AND sensitive titles/repos (must NEVER leak in SVG!).
	lastlookSec, _ := json.Marshal(lastlook.StructuredLastLook{
		Score:   91,
		Verdict: lastlook.VerdictSafeToMerge,
		DiffTriage: []lastlook.DiffTriageItem{
			{Tier: lastlook.TierMustRead, File: "secret/billing.go"},
		},
	})
	_ = s.accounts.UpsertLastLookDocument(ctx, tenant.LastLookDocument{
		OrgID: pOwner.OrgID, SessionID: sessBadges, Status: tenant.LastLookStatusReady,
		Title: "Secret LastLook Title", OwnerEmail: email, GitRepo: "acme/secret-repo",
		Verdict: lastlook.VerdictSafeToMerge, SectionsJSON: string(lastlookSec),
	})
	_ = s.accounts.UpsertDebtRadarDocument(ctx, tenant.DebtRadarDocument{
		OrgID: pOwner.OrgID, SessionID: sessBadges, Status: tenant.DebtRadarStatusReady,
		Title: "Secret Debt Title", OwnerEmail: email, GitRepo: "acme/secret-repo",
		Score: 72, ShortcutCount: 3, Verdict: debtradar.VerdictTriage,
	})
	_ = s.accounts.UpsertPolygraphDocument(ctx, tenant.PolygraphDocument{
		OrgID: pOwner.OrgID, SessionID: sessBadges, Status: tenant.PolygraphStatusReady,
		Title: "Secret Polygraph Title", OwnerEmail: email, GitRepo: "acme/secret-repo",
		Score: 97, AnomalyCount: 0, Verdict: polygraph.VerdictFaithful,
	})
	_ = s.accounts.UpsertSchemaWatchDocument(ctx, tenant.SchemaWatchDocument{
		OrgID: pOwner.OrgID, SessionID: sessBadges, Status: tenant.SchemaWatchStatusReady,
		Title: "Secret Schema Title", OwnerEmail: email, GitRepo: "acme/secret-repo",
		Score: 45, BreakingCount: 2, Verdict: schemawatch.VerdictBreakingChange,
	})
	_ = s.accounts.UpsertStrideDocument(ctx, tenant.StrideDocument{
		OrgID: pOwner.OrgID, SessionID: sessBadges, Status: tenant.StrideStatusReady,
		Title: "Secret Stride Title", OwnerEmail: email, GitRepo: "acme/secret-repo",
		Score: 91, Verdict: stride.VerdictPeakStride,
	})
	_ = s.accounts.UpsertTestForgeDocument(ctx, tenant.TestForgeDocument{
		OrgID: pOwner.OrgID, SessionID: sessBadges, Status: tenant.TestForgeStatusReady,
		Title: "Secret Test Title", OwnerEmail: email, GitRepo: "acme/secret-repo",
		Score: 90, E2ECount: 3, UnitCount: 4, RegressionCount: 1, Verdict: testforge.VerdictReadyToCommit,
	})
	_ = s.accounts.UpsertAuditDocument(ctx, tenant.AuditDocument{
		OrgID: pOwner.OrgID, PluginID: tenant.PluginAegis, SessionID: sessBadges, Status: tenant.LastLookStatusReady,
		Title: "Secret Aegis Title", OwnerEmail: email, GitRepo: "acme/secret-repo",
		Score: 96, Verdict: auditplugins.VerdictPass,
	})
	_ = s.accounts.UpsertAuditDocument(ctx, tenant.AuditDocument{
		OrgID: pOwner.OrgID, PluginID: tenant.PluginAttest, SessionID: sessBadges, Status: tenant.LastLookStatusReady,
		Title: "Secret Attest Title", OwnerEmail: email, GitRepo: "acme/secret-repo",
		Score: 95, Verdict: auditplugins.VerdictCompliant,
	})
	_ = s.accounts.UpsertShipLogDocument(ctx, tenant.ShipLogDocument{
		OrgID: pOwner.OrgID, SessionID: sessBadges, Status: tenant.ShipLogStatusReady,
		Title: "Secret ShipLog Title", OwnerEmail: email, GitRepo: "acme/secret-repo",
		HighlightCount: 4, BreakingCount: 1,
	})
	_ = s.accounts.UpsertGuideCraftDocument(ctx, tenant.GuideCraftDocument{
		OrgID: pOwner.OrgID, SessionID: sessBadges, Status: tenant.GuideCraftStatusReady,
		Title: "Secret Guide Title", OwnerEmail: email, GitRepo: "acme/secret-repo",
		ReadinessScore: 92, GuideStepCount: 6, Verdict: guidecraft.VerdictPublishReady,
	})
	_ = s.accounts.UpsertLoreSync(ctx, tenant.LoreSync{
		OrgID: pOwner.OrgID, SessionID: sessBadges, Status: tenant.LastLookStatusReady,
		Title: "Secret Lore Title", OwnerEmail: email, GitRepo: "acme/secret-repo",
		PagesCreated: 2, PagesUpdated: 3,
	})
	_ = s.accounts.UpsertTechRadarSweep(ctx, tenant.TechRadarSweep{
		OrgID: pOwner.OrgID, SessionID: sessBadges, Status: tenant.LastLookStatusReady,
		Title: "Secret Radar Title", OwnerEmail: email, GitRepo: "acme/secret-repo",
		BlipsCreated: 3, BlipsUpdated: 1, MigrationsCount: 1,
	})

	wantRight := map[string]string{
		tenant.PluginLastLook:       "91/100 · Safe to merge · 1 must-read",
		tenant.PluginDebtRadar:   "72/100 · 3 shortcuts",
		tenant.PluginPolygraph:   "97/100 · Faithful",
		tenant.PluginSchemaWatch: "45/100 · 2 breaking",
		tenant.PluginStride:      "91/100 · Peak Stride",
		tenant.PluginTestForge:   "90/100 · 8 tests",
		tenant.PluginAegis:       "96/100 · Pass",
		tenant.PluginAttest:      "95/100 · Compliant",
		tenant.PluginShipLog:     "4 highlights · 1 breaking",
		tenant.PluginGuideCraft:  "92/100 · 6 steps",
		tenant.PluginLore:        "ADR ready",
		tenant.PluginTechRadar:   "4 blips · 1 migration",
	}
	for _, sp := range tenant.AllPRSyncPlugins() {
		shareID := s.accounts.DeterministicPluginShareID(pOwner.OrgID, sp.ID, sessBadges)
		resp, err := http.Get(ts.URL + sp.ShortPrefix + shareID + "/badge.svg")
		if err != nil {
			t.Fatalf("GET ready %s badge: %v", sp.ID, err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		svg := string(raw)
		if resp.StatusCode != http.StatusOK || !strings.Contains(svg, wantRight[sp.ID]) || !strings.Contains(svg, `height="24"`) {
			t.Fatalf("%s ready badge mismatch: want %q in svg=%s", sp.ID, wantRight[sp.ID], svg)
		}
		for _, secret := range []string{"secret-repo", "Secret ", email, "billing.go"} {
			if strings.Contains(svg, secret) {
				t.Fatalf("%s badge leaked %q: %s", sp.ID, secret, svg)
			}
		}
	}

	// 5. Verify /app/marketplace/codestamp renders single-SVG CodeStamp controls & sample preview cleanly without leaking internals.
	pageResp := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/codestamp", "", email)
	pageHTML := readBody(t, pageResp)
	if pageResp.StatusCode != http.StatusOK || !strings.Contains(pageHTML, "Plugins Shown in CodeStamp") || !strings.Contains(pageHTML, "Rich summary highlights") || !strings.Contains(pageHTML, "23step CodeStamp") || !strings.Contains(pageHTML, "DebtRadar") || !strings.Contains(pageHTML, "Aegis") {
		t.Fatalf("expected CodeStamp page with single-SVG controls & preview, status=%d", pageResp.StatusCode)
	}
	if strings.Contains(strings.ToLower(pageHTML), "robocop") {
		t.Fatalf("CodeStamp page must not expose removed plugin RoboCop")
	}
	// Non-admin Enterprise member must also not see RoboCop on CodeStamp page.
	memberPageResp := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/codestamp", "", testMember)
	memberPageHTML := readBody(t, memberPageResp)
	if memberPageResp.StatusCode != http.StatusOK || strings.Contains(strings.ToLower(memberPageHTML), "robocop") {
		t.Fatalf("non-admin Enterprise member CodeStamp page must not expose RoboCop (status=%d)", memberPageResp.StatusCode)
	}
	for _, forbidden := range []string{"agent notifier", "OAuth", "Deterministic", "badge.svg", "preview.svg", "codestamp.svg", "gh pr", "glab mr", "commit trailers", "revalidate", "queues synthesis", "SVG badge"} {
		if strings.Contains(strings.ToLower(pageHTML), strings.ToLower(forbidden)) {
			t.Fatalf("CodeStamp page leaked implementation detail %q", forbidden)
		}
	}

	// 6. Verify EVERY one of the 12 plugins' /<short>/{id}/preview.svg endpoints: rich card, ETag 304, and preview_hide_paths enforcement!
	for _, sp := range tenant.AllPRSyncPlugins() {
		shareID := s.accounts.DeterministicPluginShareID(pOwner.OrgID, sp.ID, sessBadges)
		resp, err := http.Get(ts.URL + sp.ShortPrefix + shareID + "/preview.svg")
		if err != nil {
			t.Fatalf("GET ready %s preview.svg: %v", sp.ID, err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		svg := string(raw)
		if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Header.Get("Content-Type"), "image/svg+xml") || !strings.Contains(resp.Header.Get("Cache-Control"), "no-cache") {
			t.Fatalf("%s preview.svg unexpected headers: status=%d ct=%q cc=%q", sp.ID, resp.StatusCode, resp.Header.Get("Content-Type"), resp.Header.Get("Cache-Control"))
		}
		if !strings.Contains(svg, `width="820"`) || !strings.Contains(svg, sp.Label) {
			t.Fatalf("%s preview.svg missing card frame/label: %s", sp.ID, svg)
		}
		if strings.Contains(svg, email) {
			t.Fatalf("%s preview.svg must never leak owner email %q", sp.ID, email)
		}
		etag := resp.Header.Get("ETag")
		if etag == "" {
			t.Fatalf("%s preview.svg missing ETag", sp.ID)
		}
		nmReq, _ := http.NewRequest(http.MethodGet, ts.URL+sp.ShortPrefix+shareID+"/preview.svg", nil)
		nmReq.Header.Set("If-None-Match", etag)
		nmResp, err := http.DefaultClient.Do(nmReq)
		if err != nil || nmResp.StatusCode != http.StatusNotModified {
			t.Fatalf("%s preview.svg expected 304 for matching ETag, got resp=%v err=%v", sp.ID, nmResp, err)
		}
		nmResp.Body.Close()
	}

	// Verify LastLook preview.svg includes file triage by default, then hides paths when preview_hide_paths=true.
	lastlookShareID := s.accounts.DeterministicPluginShareID(pOwner.OrgID, tenant.PluginLastLook, sessBadges)
	cFullResp, err := http.Get(ts.URL + "/c/" + lastlookShareID + "/preview.svg")
	if err != nil {
		t.Fatalf("GET full lastlook preview.svg: %v", err)
	}
	cFullBody, _ := io.ReadAll(cFullResp.Body)
	cFullResp.Body.Close()
	cFullETag := cFullResp.Header.Get("ETag")
	if !strings.Contains(string(cFullBody), "secret/billing.go") {
		t.Fatalf("expected LastLook preview.svg to show triaged file path by default: %s", string(cFullBody))
	}

	hideResp := prSyncSessionJSONReq(t, http.MethodPost, ts.URL+"/app/marketplace/plugins/codestamp/settings",
		`{"action":"prsync_config","include_commits":true,"include_prs":true,"include_step_link":true,"include_lastlook_badge":true,"include_pr_previews":true,"preview_hide_paths":true,"plugin_badges":{"debtradar":true,"shiplog":false}}`, email)
	hideResp.Body.Close()
	if hideResp.StatusCode != http.StatusOK {
		t.Fatalf("enable preview_hide_paths status=%d", hideResp.StatusCode)
	}
	// Verify /s/{shareID}/codestamp.svg also enforces preview_hide_paths!
	csHideResp, err := http.Get(ts.URL + "/s/" + fb1.ShareID + "/codestamp.svg")
	if err != nil {
		t.Fatalf("GET hidden-paths codestamp.svg: %v", err)
	}
	csHideBody, _ := io.ReadAll(csHideResp.Body)
	csHideResp.Body.Close()
	if strings.Contains(string(csHideBody), "secret/billing.go") || strings.Contains(string(csHideBody), "Secret LastLook Title") {
		t.Fatalf("expected preview_hide_paths=true to redact filenames & title from codestamp.svg:\n%s", string(csHideBody))
	}
	if !strings.Contains(string(csHideBody), "91/100") || !strings.Contains(string(csHideBody), "DebtRadar · 72/100") {
		t.Fatalf("expected scores preserved in redacted codestamp.svg:\n%s", string(csHideBody))
	}

	cHideResp, err := http.Get(ts.URL + "/c/" + lastlookShareID + "/preview.svg")
	if err != nil {
		t.Fatalf("GET hidden-paths lastlook preview.svg: %v", err)
	}
	cHideBody, _ := io.ReadAll(cHideResp.Body)
	cHideResp.Body.Close()
	if cHideResp.Header.Get("ETag") == cFullETag {
		t.Fatalf("expected ETag to change when preview_hide_paths toggles on")
	}
	if strings.Contains(string(cHideBody), "secret/billing.go") || strings.Contains(string(cHideBody), "Secret LastLook Title") {
		t.Fatalf("expected preview_hide_paths=true to redact filenames and title from LastLook preview.svg: %s", string(cHideBody))
	}
	if !strings.Contains(string(cHideBody), "91/100") || !strings.Contains(string(cHideBody), "Paths Hidden") {
		t.Fatalf("expected score & redacted triage summary when preview_hide_paths=true: %s", string(cHideBody))
	}

	// Disabling include_pr_previews collapses /s/{shareID}/codestamp.svg into compact banner mode while keeping the single CodeStamp link.
	offPrevResp := prSyncSessionJSONReq(t, http.MethodPost, ts.URL+"/app/marketplace/plugins/codestamp/settings",
		`{"action":"prsync_config","include_commits":true,"include_prs":true,"include_step_link":true,"include_lastlook_badge":true,"include_pr_previews":false,"preview_hide_paths":false,"plugin_badges":{"debtradar":true,"shiplog":false}}`, email)
	offPrevResp.Body.Close()
	if offPrevResp.StatusCode != http.StatusOK {
		t.Fatalf("disable include_pr_previews status=%d", offPrevResp.StatusCode)
	}
	fbNoPrev, _, prHdrNoPrev := fetchRunFeedbackWithHeaders(t, ts.URL, rawKey, runID, "since_seq=1&pr_sync_state="+prHdr2)
	if prHdrNoPrev != "cs:1100:lastlook,debtradar,aegis" || fbNoPrev.PRSync == nil || !strings.HasSuffix(fbNoPrev.PRSync.StepBadgeURL, "/codestamp.svg") {
		t.Fatalf("expected compact single-SVG state cs:1100:lastlook,debtradar,aegis, got hdr=%q pr_sync=%+v", prHdrNoPrev, fbNoPrev.PRSync)
	}
	csCompactResp, err := http.Get(ts.URL + "/s/" + fb1.ShareID + "/codestamp.svg")
	if err != nil {
		t.Fatalf("GET compact codestamp.svg: %v", err)
	}
	csCompactBody, _ := io.ReadAll(csCompactResp.Body)
	csCompactResp.Body.Close()
	if !strings.Contains(string(csCompactBody), "Sign in · Replay &amp; select plugin") || !strings.Contains(string(csCompactBody), "LastLook · 91/100") || strings.Contains(string(csCompactBody), "secret/billing.go") {
		t.Fatalf("expected compact banner codestamp.svg when include_pr_previews=false:\n%s", string(csCompactBody))
	}
}

func TestCodeStampPreviewShowsTurnedOnPluginsInBrowser(t *testing.T) {
	requireChrome(t)
	ctx := context.Background()
	s := newPRSyncTestServer(t, "dev")
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	email := testOwner
	pOwner, err := s.accounts.PrincipalForEmail(ctx, email)
	if err != nil {
		t.Fatalf("PrincipalForEmail: %v", err)
	}
	if err := s.accounts.SetPlan(ctx, pOwner.OrgID, "pro", "active", "cus_prev_pro", "sub_prev_pro"); err != nil {
		t.Fatalf("SetPlan pro: %v", err)
	}
	// Enable ONLY CodeStamp (no other plugins subscribed in Marketplace yet!).
	subResp := prSyncSessionJSONReq(t, http.MethodPost, ts.URL+"/app/marketplace/plugins/codestamp/subscribe", "", email)
	subResp.Body.Close()
	if subResp.StatusCode != http.StatusOK {
		t.Fatalf("subscribe codestamp status=%d", subResp.StatusCode)
	}

	// Verify /app/marketplace/codestamp/preview JSON API gates auth & enterprise-only plugins cleanly.
	unauthReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/marketplace/codestamp/preview?plugins=lastlook,debtradar", nil)
	unauthReq.Header.Set("Accept", "application/json")
	unauthRes, err := http.DefaultClient.Do(unauthReq)
	if err != nil {
		t.Fatalf("unauth preview req: %v", err)
	}
	unauthRes.Body.Close()
	if unauthRes.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated preview API, got %d", unauthRes.StatusCode)
	}

	apiRes := prSyncSessionJSONReq(t, http.MethodGet, ts.URL+"/app/marketplace/codestamp/preview?plugins=debtradar,attest,polygraph&primary=polygraph&highlights=1&hide_paths=0", "", email)
	apiBody, _ := io.ReadAll(apiRes.Body)
	apiRes.Body.Close()
	if apiRes.StatusCode != http.StatusOK {
		t.Fatalf("preview API status=%d body=%s", apiRes.StatusCode, string(apiBody))
	}
	var apiPayload struct {
		OK      bool     `json:"ok"`
		Plugins []string `json:"plugins"`
		Primary string   `json:"primary"`
		SVG     string   `json:"svg"`
	}
	if err := json.Unmarshal(apiBody, &apiPayload); err != nil || !apiPayload.OK {
		t.Fatalf("decode preview API: err=%v body=%s", err, string(apiBody))
	}
	// Non-Enterprise org should exclude enterprise-only Attest while keeping canonical order [debtradar, polygraph].
	if strings.Join(apiPayload.Plugins, ",") != "debtradar,polygraph" || apiPayload.Primary != "polygraph" {
		t.Fatalf("unexpected preview API plugins/primary: %+v", apiPayload)
	}
	if !strings.Contains(apiPayload.SVG, "DebtRadar · 75/100") || !strings.Contains(apiPayload.SVG, "POLYGRAPH CHANNEL TRACE") {
		t.Fatalf("expected DebtRadar chip + Polygraph trace in preview API SVG:\n%s", apiPayload.SVG)
	}

	// Launch headless Chrome on a free loopback DevTools port so 23step can attach cleanly.
	_, wsURL, _ := launchChrome(t, "--force-device-scale-factor=1", "--remote-debugging-address=127.0.0.1", "--remote-debugging-port=0")
	cdp := dialCDP(t, wsURL)
	cdp.call("Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(email).Value, "url": ts.URL,
	})
	cdp.call("Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 1280, "height": 960, "deviceScaleFactor": 1, "mobile": false,
		"screenWidth": 1280, "screenHeight": 960,
	})

	cdp.call("Page.navigate", map[string]any{"url": ts.URL + "/app/marketplace/codestamp"})
	cdp.waitJS(`document.readyState === "complete" && !!document.querySelector('[data-codestamp-preview] [data-codestamp-svg-host] svg')`)

	// 1. Initial load: LastLook is ON by default (even before enabling LastLook in Marketplace), so preview shows LastLook's example!
	initState := cdp.eval(`(function(){
		var host = document.querySelector('[data-codestamp-svg-host] svg');
		var txt = host ? (host.textContent || "") : "";
		var note = document.querySelector('[data-codestamp-inactive-note]');
		return JSON.stringify({
			hasLastLookChip: txt.indexOf("LastLook · 30/100 · Blocked") >= 0,
			hasLastLookHighlights: txt.indexOf("What LastLook Flagged") >= 0,
			noteVisible: !!(note && !note.hidden),
			noteText: note ? (note.textContent || "") : ""
		});
	})()`)
	if !strings.Contains(initState, `"hasLastLookChip":true`) || !strings.Contains(initState, `"hasLastLookHighlights":true`) || !strings.Contains(initState, `"noteVisible":true`) {
		t.Fatalf("expected initial CodeStamp preview to display LastLook example when LastLook is turned on, got %s", initState)
	}

	// 2. Toggle DebtRadar ON (without saving yet!) -> live preview adds DebtRadar chip, focuses DebtRadar highlights, and shows tabs!
	cdp.eval(`(function(){
		var inp = document.querySelector('input[data-codestamp-plugin="debtradar"]');
		if (inp && !inp.checked) inp.click();
	})()`)
	cdp.waitJS(`(function(){
		var host = document.querySelector('[data-codestamp-svg-host] svg');
		var txt = host ? (host.textContent || "") : "";
		return txt.indexOf("DebtRadar · 75/100") >= 0 && txt.indexOf("Integrity Pillars") >= 0 && txt.indexOf("LastLook · 30/100 · Blocked") >= 0;
	})()`)

	// 3. Toggle Polygraph ON -> live preview adds Polygraph chip and immediately renders Polygraph's 4-channel seismograph!
	cdp.eval(`(function(){
		var inp = document.querySelector('input[data-codestamp-plugin="polygraph"]');
		if (inp && !inp.checked) inp.click();
	})()`)
	cdp.waitJS(`(function(){
		var host = document.querySelector('[data-codestamp-svg-host] svg');
		var txt = host ? (host.textContent || "") : "";
		return !!host && host.querySelectorAll("polyline").length === 4 && txt.indexOf("POLYGRAPH CHANNEL TRACE") >= 0 && txt.indexOf("DebtRadar · 75/100") >= 0 && txt.indexOf("LastLook · 30/100 · Blocked") >= 0;
	})()`)
	cdp.saveFull("codestamp-preview-multi-plugins-desktop.png")

	// 4. Clicking the LastLook highlight tab switches the featured highlights back to LastLook while keeping all 3 chips.
	cdp.eval(`(function(){
		var btn = document.querySelector('button[data-codestamp-focus-plugin="lastlook"]');
		if (btn) btn.click();
	})()`)
	cdp.waitJS(`(function(){
		var host = document.querySelector('[data-codestamp-svg-host] svg');
		var txt = host ? (host.textContent || "") : "";
		return txt.indexOf("What LastLook Flagged") >= 0 && txt.indexOf("DebtRadar · 75/100") >= 0 && txt.indexOf("Polygraph · 97/100") >= 0;
	})()`)

	// 5. Toggling Hide file paths ON redacts file paths live in the preview.
	cdp.eval(`(function(){
		var inp = document.querySelector('input[name="preview_hide_paths"]');
		if (inp && !inp.checked) inp.click();
	})()`)
	cdp.waitJS(`(function(){
		var host = document.querySelector('[data-codestamp-svg-host] svg');
		var txt = host ? (host.textContent || "") : "";
		return txt.indexOf("Paths Hidden") >= 0 && txt.indexOf("app.css") < 0;
	})()`)

	// 6. Toggling Rich summary highlights OFF switches live to the compact single-row banner with inline scores & hides tabs.
	cdp.eval(`(function(){
		var inp = document.querySelector('input[name="include_pr_previews"]');
		if (inp && inp.checked) inp.click();
	})()`)
	cdp.waitJS(`(function(){
		var host = document.querySelector('[data-codestamp-svg-host] svg');
		var tabs = document.querySelector('[data-codestamp-preview-tabs]');
		var txt = host ? (host.textContent || "") : "";
		return !!tabs && tabs.hidden && txt.indexOf("Replay & select plugin") >= 0 && txt.indexOf("DebtRadar · 75/100") >= 0;
	})()`)

	// 7. Re-enable highlights, disable Hide paths, and Save CodeStamp settings -> reload preserves all 3 turned-on plugins in SSR preview!
	cdp.eval(`(function(){
		var hl = document.querySelector('input[name="include_pr_previews"]');
		if (hl && !hl.checked) hl.click();
		var hp = document.querySelector('input[name="preview_hide_paths"]');
		if (hp && hp.checked) hp.click();
	})()`)
	cdp.waitJS(`(function(){
		var host = document.querySelector('[data-codestamp-svg-host] svg');
		var txt = host ? (host.textContent || "") : "";
		return txt.indexOf("What LastLook Flagged") >= 0 && txt.indexOf("app.css") >= 0;
	})()`)
	cdp.eval(`document.querySelector('form[data-codestamp-config-form] button[type="submit"]').click()`)
	cdp.waitJS(`window.location.search.indexOf("sub=prsync_saved") >= 0 && !!document.querySelector('[data-codestamp-svg-host] svg')`)

	savedState := cdp.eval(`(function(){
		var host = document.querySelector('[data-codestamp-svg-host] svg');
		var txt = host ? (host.textContent || "") : "";
		var tabIds = Array.from(document.querySelectorAll('button[data-codestamp-focus-plugin]')).map(function(b){ return b.getAttribute("data-codestamp-focus-plugin"); });
		return JSON.stringify({
			hasLastLook: txt.indexOf("LastLook · 30/100 · Blocked") >= 0,
			hasDebt: txt.indexOf("DebtRadar · 75/100") >= 0,
			hasPoly: txt.indexOf("Polygraph · 97/100") >= 0,
			tabs: tabIds
		});
	})()`)
	if !strings.Contains(savedState, `"hasLastLook":true`) || !strings.Contains(savedState, `"hasDebt":true`) || !strings.Contains(savedState, `"hasPoly":true`) || !strings.Contains(savedState, `"tabs":["lastlook","debtradar","polygraph"]`) {
		t.Fatalf("expected saved server-rendered CodeStamp preview to include all 3 turned-on plugins, got %s", savedState)
	}

	// 8. Check mobile 360px layout has zero horizontal overflow with the new preview highlight tabs & note.
	cdp.call("Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 360, "height": 800, "deviceScaleFactor": 1, "mobile": true,
		"screenWidth": 360, "screenHeight": 800,
	})
	time.Sleep(150 * time.Millisecond)
	cdp.saveFull("codestamp-preview-multi-plugins-360.png")
	overflow := cdp.eval(`String(document.documentElement.scrollWidth - document.documentElement.clientWidth)`)
	if overflow != "0" {
		t.Fatalf("expected 0px horizontal overflow on 360px mobile CodeStamp page, got %spx", overflow)
	}

	// 9. Turning ALL plugin switches OFF falls back live to the Replay Ready compact card.
	cdp.eval(`(function(){
		document.querySelectorAll('input[data-codestamp-plugin]').forEach(function(inp){
			if (inp.checked) inp.click();
		});
	})()`)
	cdp.waitJS(`(function(){
		var host = document.querySelector('[data-codestamp-svg-host] svg');
		var tabs = document.querySelector('[data-codestamp-preview-tabs]');
		var note = document.querySelector('[data-codestamp-inactive-note]');
		var txt = host ? (host.textContent || "") : "";
		return !!tabs && tabs.hidden && !!note && note.hidden && txt.indexOf("Replay Ready") >= 0;
	})()`)

	_ = ctx
}

func newPRSyncTestServer(t *testing.T, env string) *Server {
	t.Helper()
	srv, err := New(Config{
		Token:                testToken,
		MediaKey:             testMediaKey,
		Storage:              "local",
		LocalDir:             t.TempDir(),
		OwnerEmail:           testOwner,
		Team:                 testMember,
		Environment:          env,
		SessionCompleteQuiet: 50 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("api.New: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	return srv
}

func prSyncSessionJSONReq(t *testing.T, method, targetURL, body, email string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, targetURL, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	sum := sha256.Sum256([]byte("step23-session:" + testToken))
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: signSession(sum[:], email, time.Now().Add(time.Hour))})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func createRunViaAPI(t *testing.T, baseURL, rawKey, payload string) string {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, baseURL+"/runs", strings.NewReader(payload))
	req.Header.Set("Authorization", "Bearer "+rawKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /runs: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /runs status=%d body=%s", resp.StatusCode, string(body))
	}
	var out struct {
		ID    string `json:"id"`
		RunID string `json:"run_id"`
	}
	_ = json.Unmarshal(body, &out)
	if out.RunID != "" {
		return out.RunID
	}
	return out.ID
}

func fetchRunFeedbackJSON(t *testing.T, baseURL, rawKey, runID string) (contract.FeedbackResponse, string) {
	t.Helper()
	out, seq, _ := fetchRunFeedbackWithHeaders(t, baseURL, rawKey, runID, "")
	return out, seq
}

func fetchRunFeedbackWithHeaders(t *testing.T, baseURL, rawKey, runID, extraQuery string) (contract.FeedbackResponse, string, string) {
	t.Helper()
	u := baseURL + "/runs/" + runID + "/feedback?include_session=1"
	if extraQuery != "" {
		u += "&" + extraQuery
	}
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+rawKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /runs/%s/feedback: %v", runID, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET feedback status=%d body=%s", resp.StatusCode, string(body))
	}
	var out contract.FeedbackResponse
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode feedback: %v body=%s", err, string(body))
	}
	return out, resp.Header.Get("X-Step23-Feedback-Seq"), resp.Header.Get("X-Step23-PR-Sync")
}
