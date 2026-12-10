package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestExternalViewerRunLastLookWithOwnCreditsAndIsolation(t *testing.T) {
	ctx := context.Background()
	srv, err := New(Config{
		Token:                testToken,
		MediaKey:             testMediaKey,
		Storage:              "local",
		LocalDir:             t.TempDir(),
		OwnerEmail:           testOwner,
		SessionCompleteQuiet: 10 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	// Create Reviewer in a completely separate organization (Org B) with zero plugin subscriptions.
	reviewerEmail := "gh-reviewer@external-org.example"
	reviewerP, err := srv.accounts.EnsureUserOrg(ctx, reviewerEmail)
	if err != nil {
		t.Fatalf("EnsureUserOrg reviewer: %v", err)
	}
	authorOrgID := tenant.SeedOrgID
	if reviewerP.OrgID == authorOrgID {
		t.Fatalf("expected distinct reviewer org, got same org %q", reviewerP.OrgID)
	}

	// Author (Org A) records a 2-run session:
	//   - Run 1 is PUBLIC (posted on GitHub PR)
	//   - Run 2 is PRIVATE (secret internal follow-up in Org A — MUST NEVER LEAK to Org B!)
	r1Res := authed(t, ts, http.MethodPost, "/runs", `{
		"screen_w": 800,
		"screen_h": 600,
		"scale": 1,
		"session_id": "sess-ext-lastlook-iso",
		"session_title": "PR #42: Refactor token verifier",
		"git_repo": "acme/open-lib",
		"git_branch": "feat/token-verifier",
		"prompt": "Refactor the public JWT token verifier and add unit tests"
	}`)
	var run1 contract.CreateRunResponse
	if err := decodeJSON(t, r1Res, &run1); err != nil {
		t.Fatal(err)
	}
	up1 := postFrame(t, ts, run1.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: "2026-12-02T10:00:00Z",
		X: 40, Y: 50, WindowTitle: "Verifier UI", App: "Chrome", URL: "http://127.0.0.1/verifier", Button: intPtr(1),
	}, false)
	putPNG(t, up1.UploadURL, tinyPNG(t))
	authed(t, ts, http.MethodPost, "/runs/"+run1.RunID+"/commands", `{"command":"go test ./pkg/verifier","exit_code":0,"duration_ms":120,"ts":"2026-12-02T10:00:01Z"}`).Body.Close()
	authed(t, ts, http.MethodPost, "/runs/"+run1.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	s1Res := authed(t, ts, http.MethodPost, "/runs/"+run1.RunID+"/share", `{}`)
	var share1 contract.ShareResponse
	if err := decodeJSON(t, s1Res, &share1); err != nil {
		t.Fatal(err)
	}

	// Run 2 in the SAME session remains PRIVATE and contains sensitive text that must never appear in Org B's LastLook!
	r2Res := authed(t, ts, http.MethodPost, "/runs", `{
		"screen_w": 800,
		"screen_h": 600,
		"scale": 1,
		"session_id": "sess-ext-lastlook-iso",
		"previous_step": "`+run1.RunID+`",
		"prompt": "SECRET_INTERNAL_ORG_A_PROMPT_DO_NOT_LEAK"
	}`)
	var run2 contract.CreateRunResponse
	if err := decodeJSON(t, r2Res, &run2); err != nil {
		t.Fatal(err)
	}
	authed(t, ts, http.MethodPost, "/runs/"+run2.RunID+"/commands", `{"command":"echo SECRET_INTERNAL_ORG_A_CMD","exit_code":0,"duration_ms":10,"ts":"2026-12-02T10:01:01Z"}`).Body.Close()
	authed(t, ts, http.MethodPost, "/runs/"+run2.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	doReq := func(email, method, path, body string) (*http.Response, []byte) {
		t.Helper()
		var rdr io.Reader
		if body != "" {
			rdr = strings.NewReader(body)
		}
		req, err := http.NewRequest(method, ts.URL+path, rdr)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Accept", "application/json")
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if email != "" {
			req.AddCookie(stepCookie(email))
		}
		if method != http.MethodGet && method != http.MethodHead {
			req.Header.Set("Origin", ts.URL)
		}
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp, raw
	}

	// 1. While Run 1 is still private, Reviewer (Org B) MUST NOT be allowed to query or run LastLook on it.
	resp, _ := doReq(reviewerEmail, http.MethodPost, "/s/"+share1.ShareID+"/plugins/lastlook/request", `{}`)
	if resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 403/404 for private step external plugin request, got %d", resp.StatusCode)
	}

	// 2. Author makes ONLY Run 1 public (Run 2 stays private).
	patchRes, _ := doReq(testOwner, http.MethodPatch, "/s/"+share1.ShareID, `{"visibility":"public"}`)
	if patchRes.StatusCode != http.StatusOK {
		t.Fatalf("make share1 public status=%d", patchRes.StatusCode)
	}

	// 3. Verify signed-in external Reviewer viewing /s/{share1}.json sees Run 1's commands (eventOrg fix!)
	//    AND sees lastlook_subscribed=true, lastlook_enabled=true, lastlook_session_id="ext:<share1>".
	stepResp, stepRaw := doReq(reviewerEmail, http.MethodGet, "/s/"+share1.ShareID+".json", "")
	if stepResp.StatusCode != http.StatusOK {
		t.Fatalf("reviewer GET /s/%s.json status=%d body=%s", share1.ShareID, stepResp.StatusCode, string(stepRaw))
	}
	var stepDoc contract.StepDocument
	if err := json.Unmarshal(stepRaw, &stepDoc); err != nil {
		t.Fatal(err)
	}
	if len(stepDoc.Commands) == 0 || !strings.Contains(stepDoc.Commands[0].Command, "go test ./pkg/verifier") {
		t.Fatalf("expected external signed-in reviewer to see author's public run commands, got %+v", stepDoc.Commands)
	}
	expectedExtSID := tenant.ExternalSessionID(share1.ShareID)
	if !stepDoc.LastLookSubscribed || !stepDoc.LastLookEnabled || stepDoc.LastLookSessionID != expectedExtSID {
		t.Fatalf("expected external LastLook controls enabled on public step, got subscribed=%v enabled=%v sid=%q want=%q",
			stepDoc.LastLookSubscribed, stepDoc.LastLookEnabled, stepDoc.LastLookSessionID, expectedExtSID)
	}

	// 4. Anonymous visitor on /s/{share1}/plugins sees sign_in_url and gets 401 on POST.
	anonGet, anonRaw := doReq("", http.MethodGet, "/s/"+share1.ShareID+"/plugins", "")
	if anonGet.StatusCode != http.StatusOK {
		t.Fatalf("anon GET /s/%s/plugins status=%d", share1.ShareID, anonGet.StatusCode)
	}
	var anonState stepPluginsBootstrap
	if err := json.Unmarshal(anonRaw, &anonState); err != nil {
		t.Fatal(err)
	}
	if anonState.SignedIn || !anonState.IsExternal || anonState.SignInURL == "" || len(anonState.Plugins) == 0 {
		t.Fatalf("unexpected anon plugins state: %+v", anonState)
	}
	anonPost, _ := doReq("", http.MethodPost, "/s/"+share1.ShareID+"/plugins/lastlook/request", `{}`)
	if anonPost.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for anonymous plugin request, got %d", anonPost.StatusCode)
	}

	// 5. Record Org A & Org B credits before external LastLook run.
	now := time.Now().UTC()
	authorOrgBefore, err := srv.accounts.Org(ctx, authorOrgID)
	if err != nil {
		t.Fatal(err)
	}
	reviewerOrgBefore, err := srv.accounts.Org(ctx, reviewerP.OrgID)
	if err != nil {
		t.Fatal(err)
	}

	// 6. Reviewer (Org B, with ZERO subscriptions!) triggers LastLook on Org A's public step.
	reqResp, reqRaw := doReq(reviewerEmail, http.MethodPost, "/s/"+share1.ShareID+"/plugins/lastlook/request", `{}`)
	if reqResp.StatusCode != http.StatusAccepted {
		t.Fatalf("expected 202 Accepted for external LastLook request, got %d body=%s", reqResp.StatusCode, string(reqRaw))
	}
	var reqOut struct {
		OK        bool   `json:"ok"`
		SessionID string `json:"session_id"`
		URL       string `json:"url"`
		External  bool   `json:"external"`
	}
	if err := json.Unmarshal(reqRaw, &reqOut); err != nil {
		t.Fatal(err)
	}
	if !reqOut.OK || !reqOut.External || reqOut.SessionID != expectedExtSID {
		t.Fatalf("unexpected external LastLook request response: %+v", reqOut)
	}

	// Poll GET /s/{share1}/plugins until Reviewer's LastLook report reaches ready.
	deadline := time.Now().Add(8 * time.Second)
	var readyState stepPluginsBootstrap
	ready := false
	for time.Now().Before(deadline) {
		pResp, pRaw := doReq(reviewerEmail, http.MethodGet, "/s/"+share1.ShareID+"/plugins", "")
		if pResp.StatusCode == http.StatusOK && json.Unmarshal(pRaw, &readyState) == nil {
			for _, pl := range readyState.Plugins {
				if pl.ID == tenant.PluginLastLook && pl.Status == tenant.LastLookStatusReady && pl.Source == "own" {
					ready = true
					break
				}
			}
		}
		if ready {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !ready {
		t.Fatalf("external LastLook document did not become ready in time; last state=%+v", readyState)
	}

	// 7. Verify credit accounting: Org B debited by 1 credit; Org A debited by ZERO!
	authorOrgAfter, _ := srv.accounts.Org(ctx, authorOrgID)
	reviewerOrgAfter, _ := srv.accounts.Org(ctx, reviewerP.OrgID)
	if got, want := authorOrgAfter.EffectiveAICreditsUsed(now), authorOrgBefore.EffectiveAICreditsUsed(now); got != want {
		t.Fatalf("author org credits must NOT change on external LastLook run: before=%d after=%d", want, got)
	}
	if got, want := reviewerOrgAfter.EffectiveAICreditsUsed(now), reviewerOrgBefore.EffectiveAICreditsUsed(now)+1; got != want {
		t.Fatalf("expected reviewer org credits used=%d, got=%d", want, got)
	}

	// 8. Reviewer opens their generated LastLook report WITHOUT subscribing to LastLook in Org B!
	docResp, docRaw := doReq(reviewerEmail, http.MethodGet, "/app/marketplace/lastlook/"+expectedExtSID, "")
	if docResp.StatusCode != http.StatusOK {
		t.Fatalf("reviewer GET external LastLook doc status=%d body=%s", docResp.StatusCode, string(docRaw))
	}
	var docPayload struct {
		Document  tenant.LastLookDocument `json:"document"`
		ShareURL  string               `json:"share_url"`
		CanManage bool                 `json:"can_manage"`
	}
	if err := json.Unmarshal(docRaw, &docPayload); err != nil {
		t.Fatal(err)
	}
	if docPayload.Document.OrgID != reviewerP.OrgID || !strings.EqualFold(docPayload.Document.OwnerEmail, reviewerEmail) {
		t.Fatalf("expected LastLook doc owned by reviewer in Org B, got org=%q owner=%q", docPayload.Document.OrgID, docPayload.Document.OwnerEmail)
	}
	if docPayload.Document.Visibility != contract.VisPrivate {
		t.Fatalf("expected external LastLook doc to start private, got %q", docPayload.Document.Visibility)
	}
	if !docPayload.CanManage {
		t.Fatalf("expected reviewer to have can_manage=true on their external LastLook doc")
	}

	// CRITICAL SECURITY ASSERTION: Private sibling Run 2 MUST NOT leak into Org B's LastLook report!
	fullDocText := docPayload.Document.Markdown + "\n" + docPayload.Document.SectionsJSON + "\n" + docPayload.Document.TLDR
	if strings.Contains(fullDocText, "SECRET_INTERNAL_ORG_A") {
		t.Fatalf("SECURITY BREACH: private sibling run leaked into external LastLook document!")
	}
	if !strings.Contains(fullDocText, "go test ./pkg/verifier") {
		t.Fatalf("expected public Run 1 command evidence in external LastLook report, got markdown:\n%s", docPayload.Document.Markdown)
	}

	// Author (Org A) MUST NOT see Reviewer's private external LastLook doc!
	authorPeek, _ := doReq(testOwner, http.MethodGet, "/app/marketplace/lastlook/"+expectedExtSID, "")
	if authorPeek.StatusCode == http.StatusOK {
		t.Fatalf("author org must not be able to read reviewer's private external LastLook doc")
	}

	// Single-SVG CodeStamp (/s/{share1}/codestamp.svg) requires a paid Cloud plan (Pro/Team/Enterprise) on Cloud,
	// while remaining enabled directly on self-hosted OSS.
	if srv.codeStampRequiresPaidPlan() {
		csFreeResp, _ := doReq("", http.MethodGet, "/s/"+share1.ShareID+"/codestamp.svg", "")
		if csFreeResp.StatusCode != http.StatusPaymentRequired {
			t.Fatalf("expected 402 Payment Required for Free Cloud org on /s/%s/codestamp.svg, got %d", share1.ShareID, csFreeResp.StatusCode)
		}
		if err := srv.accounts.SetPlan(ctx, tenant.SeedOrgID, "pro", "active", "cus_author_pro", "sub_author_pro"); err != nil {
			t.Fatalf("upgrade author org to pro: %v", err)
		}
	}
	csResp, csRaw := doReq("", http.MethodGet, "/s/"+share1.ShareID+"/codestamp.svg", "")
	if csResp.StatusCode != http.StatusOK || !strings.Contains(csResp.Header.Get("Content-Type"), "image/svg+xml") {
		t.Fatalf("expected 200 image/svg+xml for /s/%s/codestamp.svg, got %d ct=%q", share1.ShareID, csResp.StatusCode, csResp.Header.Get("Content-Type"))
	}
	csSVG := string(csRaw)
	if !strings.Contains(csSVG, "23step CodeStamp") || !strings.Contains(csSVG, "Replay Ready") {
		t.Fatalf("expected compact Replay Ready CodeStamp SVG when author has not run LastLook, got:\n%s", csSVG)
	}
	if strings.Contains(csSVG, "SECRET_INTERNAL_ORG_A") || strings.Contains(csSVG, reviewerEmail) {
		t.Fatalf("CodeStamp SVG leaked private sibling or external reviewer data:\n%s", csSVG)
	}
	// Once stamped as a CodeStamp share, viewing /s/{share1} requires a signed-in 23step account (even while visibility=public),
	// whereas signed-in external reviewer (Org B) still has full read access!
	anonStampedResp, _ := doReq("", http.MethodGet, "/s/"+share1.ShareID+".json", "")
	if anonStampedResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for anonymous GET /s/%s.json after CodeStamp stamping, got %d", share1.ShareID, anonStampedResp.StatusCode)
	}
	signedStampedResp, _ := doReq(reviewerEmail, http.MethodGet, "/s/"+share1.ShareID+".json", "")
	if signedStampedResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for signed-in external reviewer on CodeStamp /s/%s.json, got %d", share1.ShareID, signedStampedResp.StatusCode)
	}

	// Verify /app/sessions/ext:<share1> redirects cleanly to /s/<share1>.
	noRedirClient := &http.Client{
		CheckRedirect: func(req *http.Request, via []*http.Request) error { return http.ErrUseLastResponse },
	}
	sessReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/sessions/"+expectedExtSID, nil)
	sessReq.AddCookie(stepCookie(reviewerEmail))
	sessResp, err := noRedirClient.Do(sessReq)
	if err != nil {
		t.Fatal(err)
	}
	sessResp.Body.Close()
	if sessResp.StatusCode != http.StatusFound || sessResp.Header.Get("Location") != "/s/"+share1.ShareID {
		t.Fatalf("expected redirect /app/sessions/%s -> /s/%s, got status=%d loc=%q",
			expectedExtSID, share1.ShareID, sessResp.StatusCode, sessResp.Header.Get("Location"))
	}

	// 9. Visual proof thumbnail loads while Run 1 is public.
	thumbResp, _ := doReq(reviewerEmail, http.MethodGet, "/app/marketplace/lastlook/"+expectedExtSID+"/thumb/"+run1.RunID+"/1", "")
	if thumbResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for external LastLook thumb while source run is public, got %d", thumbResp.StatusCode)
	}

	// 10. Reviewer can re-run their external LastLook report via POST /app/marketplace/lastlook/ext:<share1>/generate (Deep mode = 2 credits)!
	regenResp, regenRaw := doReq(reviewerEmail, http.MethodPost, "/app/marketplace/lastlook/"+expectedExtSID+"/generate", `{"analysis_depth":"deep"}`)
	if regenResp.StatusCode != http.StatusAccepted {
		t.Fatalf("expected 202 for external LastLook deep re-run, got %d body=%s", regenResp.StatusCode, string(regenRaw))
	}
	time.Sleep(350 * time.Millisecond)
	reviewerOrgAfterDeep, _ := srv.accounts.Org(ctx, reviewerP.OrgID)
	if got, want := reviewerOrgAfterDeep.EffectiveAICreditsUsed(now), reviewerOrgBefore.EffectiveAICreditsUsed(now)+3; got != want {
		t.Fatalf("expected reviewer org credits used=%d (1 std + 2 deep), got=%d", want, got)
	}

	// 11. Reviewer can share their LastLook report publicly and paste /c/<share_id> back on GitHub!
	patchLastLook, patchLastLookRaw := doReq(reviewerEmail, http.MethodPatch, "/app/marketplace/lastlook/"+expectedExtSID, `{"visibility":"public"}`)
	if patchLastLook.StatusCode != http.StatusOK {
		t.Fatalf("reviewer PATCH visibility=public failed: %d %s", patchLastLook.StatusCode, string(patchLastLookRaw))
	}
	var patchOut struct {
		ShareID string `json:"share_id"`
	}
	_ = json.Unmarshal(patchLastLookRaw, &patchOut)
	if patchOut.ShareID == "" {
		t.Fatalf("expected non-empty share_id on reviewer LastLook doc")
	}
	pubLastLookResp, _ := doReq("", http.MethodGet, "/c/"+patchOut.ShareID+".json", "")
	if pubLastLookResp.StatusCode != http.StatusOK {
		t.Fatalf("expected anonymous GitHub reader to open reviewer's public /c/%s, got %d", patchOut.ShareID, pubLastLookResp.StatusCode)
	}

	// 12. Out-of-credits check on Reviewer's org (Free plan = 20 credits): exhaust remaining 17 credits and verify 402 on Cloud (BYOK OSS skips Cloud credit caps).
	if _, _, _, err := srv.accounts.RecordOrgAICreditUsage(ctx, reviewerP.OrgID, 17, now); err != nil {
		t.Fatalf("exhaust reviewer credits: %v", err)
	}
	oocResp, oocRaw := doReq(reviewerEmail, http.MethodPost, "/s/"+share1.ShareID+"/plugins/lastlook/request", `{}`)
	if srv.edition == "oss" {
		if oocResp.StatusCode != http.StatusAccepted {
			t.Fatalf("expected 202 in OSS BYOK mode even when Cloud credits hit 20, got %d body=%s", oocResp.StatusCode, string(oocRaw))
		}
	} else if oocResp.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("expected 402 when reviewer org is out of credits, got %d body=%s", oocResp.StatusCode, string(oocRaw))
	}

	// 13. Admin governance check: if Reviewer's org admin explicitly pauses LastLook (enabled=false), external runs are blocked (403)!
	_, err = srv.accounts.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
		OrgID: reviewerP.OrgID, PluginID: tenant.PluginLastLook, Status: "active", Enabled: false, EnabledSet: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	pausedResp, _ := doReq(reviewerEmail, http.MethodPost, "/s/"+share1.ShareID+"/plugins/lastlook/request", `{}`)
	if pausedResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 when reviewer org admin paused LastLook, got %d", pausedResp.StatusCode)
	}
	_, _ = srv.accounts.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
		OrgID: reviewerP.OrgID, PluginID: tenant.PluginLastLook, Status: "active", Enabled: true, EnabledSet: true,
	})

	// 14. Live revocation check: Author switches Run 1 back to private -> Reviewer's thumb & re-generate are immediately blocked!
	unpubRes, _ := doReq(testOwner, http.MethodPatch, "/s/"+share1.ShareID, `{"visibility":"private"}`)
	if unpubRes.StatusCode != http.StatusOK {
		t.Fatalf("unpublish share1 status=%d", unpubRes.StatusCode)
	}
	revokedThumb, _ := doReq(reviewerEmail, http.MethodGet, "/app/marketplace/lastlook/"+expectedExtSID+"/thumb/"+run1.RunID+"/1", "")
	if revokedThumb.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for external LastLook thumb after author revoked public visibility, got %d", revokedThumb.StatusCode)
	}
	revokedGen, _ := doReq(reviewerEmail, http.MethodPost, "/app/marketplace/lastlook/"+expectedExtSID+"/generate", `{}`)
	if revokedGen.StatusCode != http.StatusForbidden && revokedGen.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 403/404 for external LastLook re-run after author revoked public visibility, got %d", revokedGen.StatusCode)
	}
}

func TestExternalViewerAuthorPublicLastLookAndChromeStepPickerE2E(t *testing.T) {
	t.Parallel()
	requireChrome(t)
	ctx := context.Background()
	srv, err := New(Config{
		Token:                testToken,
		MediaKey:             testMediaKey,
		Storage:              "local",
		LocalDir:             t.TempDir(),
		OwnerEmail:           testOwner,
		SessionCompleteQuiet: 10 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	reviewerEmail := "chrome-reviewer@other.example"
	reviewerP, err := srv.accounts.EnsureUserOrg(ctx, reviewerEmail)
	if err != nil {
		t.Fatal(err)
	}

	// Author creates a public step WITHOUT running LastLook.
	rRes := authed(t, ts, http.MethodPost, "/runs", `{
		"screen_w": 900,
		"screen_h": 600,
		"scale": 1,
		"session_id": "sess-chrome-ext-pick",
		"session_title": "Add rate limiter middleware",
		"git_repo": "acme/api",
		"git_branch": "feat/rate-limit",
		"prompt": "Implement sliding window rate limiter middleware with tests"
	}`)
	var run1 contract.CreateRunResponse
	if err := decodeJSON(t, rRes, &run1); err != nil {
		t.Fatal(err)
	}
	authed(t, ts, http.MethodPost, "/runs/"+run1.RunID+"/commands", `{"command":"go test ./internal/ratelimit","exit_code":0,"duration_ms":95,"ts":"2026-12-02T11:00:00Z"}`).Body.Close()
	authed(t, ts, http.MethodPost, "/runs/"+run1.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()
	sRes := authed(t, ts, http.MethodPost, "/runs/"+run1.RunID+"/share", `{}`)
	var sh contract.ShareResponse
	if err := decodeJSON(t, sRes, &sh); err != nil {
		t.Fatal(err)
	}

	patchReq, _ := http.NewRequest(http.MethodPatch, ts.URL+"/s/"+sh.ShareID, strings.NewReader(`{"visibility":"public"}`))
	patchReq.Header.Set("Content-Type", "application/json")
	patchReq.Header.Set("Origin", ts.URL)
	patchReq.AddCookie(stepCookie(testOwner))
	pResp, err := ts.Client().Do(patchReq)
	if err != nil || pResp.StatusCode != http.StatusOK {
		t.Fatalf("make public failed: err=%v resp=%v", err, pResp)
	}
	pResp.Body.Close()

	// Launch headless Chrome over loopback CDP (per AGENTS.md).
	port, _, logBuf := launchChrome(t)
	ws := waitPage(t, port, logBuf)
	setChromeWindow(t, port, ws, 1380, 900)

	// 1. Anonymous GitHub reviewer visits /s/{share_id} -> sees dedicated step plugin bar + Sign-in CTA in selector.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + sh.ShareID})
	time.Sleep(1100 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!document.getElementById('step-plugin-bar').hidden && !document.getElementById('step-plugins-ctrl').hidden`)
	evalJS(t, ws, `document.getElementById('step-plugins-btn').click()`)
	waitJS(t, ws, `!document.getElementById('step-plugins-pop').hidden && !!document.querySelector('.step-plugins-signin-btn')`)

	// 2. Sign in as External Reviewer (Org B) and navigate back to /s/{share_id}?open_plugins=1.
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(reviewerEmail).Value, "url": ts.URL,
	})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + sh.ShareID + "?open_plugins=1"})
	time.Sleep(1100 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!document.getElementById('step-plugin-bar').hidden && !document.getElementById('step-plugins-pop').hidden && document.getElementById('step-plugins-title').textContent.indexOf('your credits') >= 0`)
	waitJS(t, ws, `!!document.querySelector('[data-run-plugin="lastlook"]')`)

	// Click "Run · 1 cr" on LastLook inside the popover and wait for live transition to "Open →"!
	evalJS(t, ws, `document.querySelector('[data-run-plugin="lastlook"]').click()`)
	waitJS(t, ws, `(function(){
		var row = document.querySelector('[data-step-plugin="lastlook"]');
		var a = row && row.querySelector('a.step-plugin-action');
		return !!a && a.textContent.indexOf('Open') >= 0 && a.getAttribute('href').indexOf('/app/marketplace/lastlook/ext:') >= 0;
	})()`)
	// Verify the dedicated header plugin bar ALSO displays the live ready LastLook pill linking to ext:<shareID>!
	waitJS(t, ws, `(function(){
		var pill = document.querySelector('[data-step-plugin-pill="lastlook"][data-plugin-status="ready"]');
		return !!pill && pill.textContent.indexOf('LastLook') >= 0 && pill.getAttribute('href').indexOf('/app/marketplace/lastlook/ext:') >= 0;
	})()`)

	// Verify zero horizontal overflow on mobile viewport (390x844) with dedicated plugin bar & popover open!
	setChromeWindow(t, port, ws, 390, 844)
	time.Sleep(400 * time.Millisecond)
	if overflow := evalJS(t, ws, `document.documentElement.scrollWidth > window.innerWidth + 1`); overflow != "false" {
		t.Fatalf("unexpected horizontal overflow on mobile step viewer with plugin bar & popover open: %s", overflow)
	}

	// Confirm Reviewer's Org B was charged 1 credit and Author's Org A was charged 0.
	now := time.Now().UTC()
	if revOrg, err := srv.accounts.Org(ctx, reviewerP.OrgID); err != nil || revOrg.EffectiveAICreditsUsed(now) != 1 {
		t.Fatalf("expected reviewer org to be charged 1 credit, got err=%v used=%d", err, revOrg.EffectiveAICreditsUsed(now))
	}
	if authOrg, err := srv.accounts.Org(ctx, tenant.SeedOrgID); err != nil || authOrg.EffectiveAICreditsUsed(now) != 0 {
		t.Fatalf("expected author org to be charged 0 credits, got err=%v used=%d", err, authOrg.EffectiveAICreditsUsed(now))
	}
	t.Logf("verified external LastLook E2E for share %s", sh.ShareID)
}
