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

func TestCodeStampCloudPaywallDowngradeAndAccountRequiredViewing(t *testing.T) {
	ctx := context.Background()
	srv, err := New(Config{
		Token:                testToken,
		MediaKey:             testMediaKey,
		Storage:              "local",
		LocalDir:             t.TempDir(),
		OwnerEmail:           testOwner,
		Team:                 testMember,
		GoogleClient:         "test-client.apps.googleusercontent.com",
		Environment:          "prod",
		Edition:              "cloud",
		SessionCompleteQuiet: 50 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("api.New: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	pOwner, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatalf("PrincipalForEmail owner: %v", err)
	}
	extEmail := "external-reviewer@other.example"
	if _, err := srv.accounts.EnsureUserOrg(ctx, extEmail); err != nil {
		t.Fatalf("EnsureUserOrg external: %v", err)
	}

	rawKey, _, err := srv.accounts.CreateKey(ctx, tenant.Principal{
		OrgID:   pOwner.OrgID,
		Email:   testOwner,
		Session: true,
		Scopes:  map[string]bool{tenant.ScopeRead: true, tenant.ScopeWrite: true},
	}, "cs-paywall-key", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatalf("CreateKey: %v", err)
	}

	noRedir := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	doReq := func(email, method, path, body, accept string) (*http.Response, string) {
		t.Helper()
		var rdr io.Reader
		if body != "" {
			rdr = strings.NewReader(body)
		}
		req, err := http.NewRequest(method, ts.URL+path, rdr)
		if err != nil {
			t.Fatal(err)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		req.Header.Set("Origin", ts.URL)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		if email != "" {
			req.AddCookie(stepCookie(email))
		}
		resp, err := noRedir.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp, string(raw)
	}
	createRunAndShare := func(sessID string) (string, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/runs", strings.NewReader(`{"run_name":"CodeStamp test","session_id":"`+sessID+`","prompt":"Check CodeStamp gating","screen_w":1280,"screen_h":800,"scale":1}`))
		req.Header.Set("Authorization", "Bearer "+rawKey)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var rOut struct {
			ID    string `json:"id"`
			RunID string `json:"run_id"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&rOut)
		runID := rOut.RunID
		if runID == "" {
			runID = rOut.ID
		}
		if runID == "" {
			t.Fatalf("empty runID from POST /runs (status=%d)", resp.StatusCode)
		}
		// Upload 1 frame so /frames/1 gating is exercised too.
		up := postFrame(t, ts, runID, contract.Frame{Seq: 1, Trigger: contract.TriggerClick, Ts: "2026-12-10T10:00:00Z", X: 100, Y: 120}, false)
		putPNG(t, up.UploadURL, tinyPNG(t))
		authed(t, ts, http.MethodPost, "/runs/"+runID+"/finalize", `{"outcome":"completed"}`).Body.Close()

		shRes := authed(t, ts, http.MethodPost, "/runs/"+runID+"/share", `{}`)
		var sh contract.ShareResponse
		if err := decodeJSON(t, shRes, &sh); err != nil {
			t.Fatalf("decode share: %v", err)
		}
		pRes, pBody := doReq(testOwner, http.MethodPatch, "/s/"+sh.ShareID, `{"visibility":"public"}`, "application/json")
		if pRes.StatusCode != http.StatusOK {
			t.Fatalf("PATCH /s/%s public status=%d body=%s", sh.ShareID, pRes.StatusCode, pBody)
		}
		return runID, sh.ShareID
	}

	plainRunID, plainShareID := createRunAndShare("sess_cs_plain_public")
	_ = plainRunID

	// 1. Free Cloud org is blocked (402 JSON / redirect HTML) on all CodeStamp activation, settings, preview, and SVG routes.
	rSubJSON, bSubJSON := doReq(testOwner, http.MethodPost, "/app/marketplace/plugins/codestamp/subscribe", "", "application/json")
	if rSubJSON.StatusCode != http.StatusPaymentRequired || !strings.Contains(bSubJSON, "/app/billing?plan=pro") {
		t.Fatalf("expected 402 JSON on Free subscribe, got %d body=%s", rSubJSON.StatusCode, bSubJSON)
	}
	rSubHTML, _ := doReq(testOwner, http.MethodPost, "/app/marketplace/plugins/codestamp/subscribe", "", "text/html")
	if rSubHTML.StatusCode != http.StatusSeeOther || !strings.Contains(rSubHTML.Header.Get("Location"), "sub=codestamp_paid_only") {
		t.Fatalf("expected 303 codestamp_paid_only on Free HTML subscribe, got %d loc=%q", rSubHTML.StatusCode, rSubHTML.Header.Get("Location"))
	}
	rPageHTML, _ := doReq(testOwner, http.MethodGet, "/app/marketplace/codestamp", "", "text/html")
	if rPageHTML.StatusCode != http.StatusFound || !strings.Contains(rPageHTML.Header.Get("Location"), "sub=codestamp_paid_only") {
		t.Fatalf("expected 302 codestamp_paid_only on Free GET /app/marketplace/codestamp, got %d loc=%q", rPageHTML.StatusCode, rPageHTML.Header.Get("Location"))
	}
	rPrevJSON, _ := doReq(testOwner, http.MethodGet, "/app/marketplace/codestamp/preview?plugins=lastlook", "", "application/json")
	if rPrevJSON.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("expected 402 on Free GET /app/marketplace/codestamp/preview, got %d", rPrevJSON.StatusCode)
	}
	rCfgJSON, _ := doReq(testOwner, http.MethodPost, "/app/marketplace/plugins/codestamp/settings", `{"action":"prsync_config","include_prs":true}`, "application/json")
	if rCfgJSON.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("expected 402 on Free POST codestamp/settings, got %d", rCfgJSON.StatusCode)
	}
	csrfTok := srv.csrfToken(testOwner)
	rSetJSON, _ := doReq(testOwner, http.MethodPost, "/app/settings", `{"action":"prsync_personal","enabled":true,"csrf":"`+csrfTok+`"}`, "application/json")
	if rSetJSON.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("expected 402 on Free POST /app/settings prsync_personal, got %d", rSetJSON.StatusCode)
	}
	rSVGFree, _ := doReq("", http.MethodGet, "/s/"+plainShareID+"/codestamp.svg", "", "image/svg+xml")
	if rSVGFree.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("expected 402 on Free Cloud GET /s/%s/codestamp.svg, got %d", plainShareID, rSVGFree.StatusCode)
	}

	// Non-CodeStamp public share remains anonymously viewable unless accessed via ?from=codestamp.
	rPlainAnonHTML, _ := doReq("", http.MethodGet, "/s/"+plainShareID, "", "text/html")
	if rPlainAnonHTML.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for anonymous non-CodeStamp public share, got %d", rPlainAnonHTML.StatusCode)
	}
	rPlainAnonJSON, _ := doReq("", http.MethodGet, "/s/"+plainShareID+".json", "", "application/json")
	if rPlainAnonJSON.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for anonymous non-CodeStamp public share JSON, got %d", rPlainAnonJSON.StatusCode)
	}
	rPlainFromCS, _ := doReq("", http.MethodGet, "/s/"+plainShareID+"?from=codestamp", "", "text/html")
	if rPlainFromCS.StatusCode != http.StatusFound || !strings.Contains(rPlainFromCS.Header.Get("Location"), "/auth/start?next=") {
		t.Fatalf("expected 302 redirect to /auth/start for anonymous ?from=codestamp, got %d loc=%q", rPlainFromCS.StatusCode, rPlainFromCS.Header.Get("Location"))
	}
	rPlainFromCSJSON, _ := doReq("", http.MethodGet, "/s/"+plainShareID+".json?from=codestamp", "", "application/json")
	if rPlainFromCSJSON.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for anonymous JSON ?from=codestamp, got %d", rPlainFromCSJSON.StatusCode)
	}

	// 2. Upgrade owner org to Pro -> 1-click CodeStamp activation succeeds (mode=included),
	//    feedback stamps the share (share.CodeStamp=true), and PR SVG renders unauthenticated!
	if err := srv.accounts.SetPlan(ctx, pOwner.OrgID, "pro", "active", "cus_cs_pro", "sub_cs_pro"); err != nil {
		t.Fatalf("SetPlan pro: %v", err)
	}
	rSubPro, bSubPro := doReq(testOwner, http.MethodPost, "/app/marketplace/plugins/codestamp/subscribe", "", "application/json")
	if rSubPro.StatusCode != http.StatusOK || !strings.Contains(bSubPro, `"mode":"included"`) {
		t.Fatalf("expected 200 mode=included on Pro subscribe, got %d body=%s", rSubPro.StatusCode, bSubPro)
	}

	stampedRunID, stampedShareID := createRunAndShare("sess_cs_stamped_public")
	fbReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/runs/"+stampedRunID+"/feedback?include_session=1", nil)
	fbReq.Header.Set("Authorization", "Bearer "+rawKey)
	fbResp, err := http.DefaultClient.Do(fbReq)
	if err != nil {
		t.Fatal(err)
	}
	fbBody, _ := io.ReadAll(fbResp.Body)
	fbResp.Body.Close()
	if fbResp.StatusCode != http.StatusOK || fbResp.Header.Get("X-Step23-PR-Sync") == "off" {
		t.Fatalf("expected active X-Step23-PR-Sync on Pro, got status=%d hdr=%q body=%s", fbResp.StatusCode, fbResp.Header.Get("X-Step23-PR-Sync"), string(fbBody))
	}
	if !strings.Contains(string(fbBody), "sign in with a 23step account") {
		t.Fatalf("expected CodeStamp feedback instructions to mention signing in with a 23step account, got: %s", string(fbBody))
	}

	// Unauthenticated GitHub/GitLab image proxy fetch of /s/{stampedShareID}/codestamp.svg returns 200 SVG.
	rSVGPro, bSVGPro := doReq("", http.MethodGet, "/s/"+stampedShareID+"/codestamp.svg", "", "image/svg+xml")
	if rSVGPro.StatusCode != http.StatusOK || !strings.Contains(rSVGPro.Header.Get("Content-Type"), "image/svg+xml") || !strings.Contains(bSVGPro, "Sign in") {
		t.Fatalf("expected 200 SVG with Sign in CTA for Pro CodeStamp, got %d ct=%q body=%s", rSVGPro.StatusCode, rSVGPro.Header.Get("Content-Type"), bSVGPro)
	}

	// 3. Stamped public share REQUIRES an authenticated 23step account across HTML, JSON, Markdown, plugins, and media —
	//    even when query params are stripped!
	rAnonHTML, _ := doReq("", http.MethodGet, "/s/"+stampedShareID, "", "text/html")
	if rAnonHTML.StatusCode != http.StatusFound || !strings.Contains(rAnonHTML.Header.Get("Location"), "/auth/start?next=") {
		t.Fatalf("expected 302 sign-in redirect for anonymous HTML GET /s/%s, got %d loc=%q", stampedShareID, rAnonHTML.StatusCode, rAnonHTML.Header.Get("Location"))
	}
	for _, p := range []string{
		"/s/" + stampedShareID + ".json",
		"/s/" + stampedShareID + ".md",
		"/s/" + stampedShareID + "/plugins",
		"/s/" + stampedShareID + "/frames/1",
	} {
		rAnonAPI, bAnonAPI := doReq("", http.MethodGet, p, "", "application/json")
		if rAnonAPI.StatusCode != http.StatusUnauthorized {
			t.Fatalf("expected 401 for anonymous GET %s on CodeStamp share, got %d body=%s", p, rAnonAPI.StatusCode, bAnonAPI)
		}
	}

	// Signed-in owner AND signed-in external Free-tier reviewer (Org B) BOTH view the CodeStamp share cleanly,
	// with X-Robots-Tag: noindex, nofollow on the HTML page.
	for _, viewer := range []string{testOwner, extEmail} {
		rSignedHTML, _ := doReq(viewer, http.MethodGet, "/s/"+stampedShareID, "", "text/html")
		if rSignedHTML.StatusCode != http.StatusOK {
			t.Fatalf("expected 200 for signed-in viewer %s on CodeStamp HTML /s/%s, got %d", viewer, stampedShareID, rSignedHTML.StatusCode)
		}
		if robots := rSignedHTML.Header.Get("X-Robots-Tag"); !strings.Contains(robots, "noindex") {
			t.Fatalf("expected X-Robots-Tag noindex on CodeStamp share HTML, got %q", robots)
		}
		rSignedJSON, _ := doReq(viewer, http.MethodGet, "/s/"+stampedShareID+".json", "", "application/json")
		if rSignedJSON.StatusCode != http.StatusOK {
			t.Fatalf("expected 200 for signed-in viewer %s on CodeStamp JSON /s/%s.json, got %d", viewer, stampedShareID, rSignedJSON.StatusCode)
		}
		rSignedFrame, _ := doReq(viewer, http.MethodGet, "/s/"+stampedShareID+"/frames/1", "", "image/png")
		if rSignedFrame.StatusCode != http.StatusOK {
			t.Fatalf("expected 200 for signed-in viewer %s on CodeStamp frame /s/%s/frames/1, got %d", viewer, stampedShareID, rSignedFrame.StatusCode)
		}
	}

	// 4. Downgrade owner org back to Free:
	//    - Feedback immediately stops attaching CodeStamp (X-Step23-PR-Sync: off) even with stale pr-sync DB row
	//    - Previously stamped PR SVG STILL renders (200) so merged PRs never break
	//    - Brand-new unstamped share returns 402 Payment Required on /codestamp.svg (no post-downgrade bypass)
	if err := srv.accounts.SetPlan(ctx, pOwner.OrgID, "free", "canceled", "cus_cs_pro", "sub_cs_pro"); err != nil {
		t.Fatalf("downgrade to free: %v", err)
	}
	fbDownReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/runs/"+stampedRunID+"/feedback?include_session=1", nil)
	fbDownReq.Header.Set("Authorization", "Bearer "+rawKey)
	fbDownResp, err := http.DefaultClient.Do(fbDownReq)
	if err != nil {
		t.Fatal(err)
	}
	fbDownBody, _ := io.ReadAll(fbDownResp.Body)
	fbDownResp.Body.Close()
	if fbDownResp.StatusCode != http.StatusOK || fbDownResp.Header.Get("X-Step23-PR-Sync") != "off" {
		t.Fatalf("expected X-Step23-PR-Sync=off after downgrade to Free, got status=%d hdr=%q body=%s", fbDownResp.StatusCode, fbDownResp.Header.Get("X-Step23-PR-Sync"), string(fbDownBody))
	}

	rSVGHistorical, _ := doReq("", http.MethodGet, "/s/"+stampedShareID+"/codestamp.svg", "", "image/svg+xml")
	if rSVGHistorical.StatusCode != http.StatusOK {
		t.Fatalf("expected previously stamped PR SVG to keep rendering 200 after downgrade, got %d", rSVGHistorical.StatusCode)
	}

	_, newAfterDowngradeShareID := createRunAndShare("sess_cs_after_downgrade")
	rSVGNewAfterDowngrade, _ := doReq("", http.MethodGet, "/s/"+newAfterDowngradeShareID+"/codestamp.svg", "", "image/svg+xml")
	if rSVGNewAfterDowngrade.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("expected 402 for brand-new unstamped share after downgrade to Free, got %d", rSVGNewAfterDowngrade.StatusCode)
	}
}

func TestCodeStampSelfHostedOSSDirectAndAccountRequiredViewing(t *testing.T) {
	ctx := context.Background()
	srv, err := New(Config{
		Token:                testToken,
		MediaKey:             testMediaKey,
		Storage:              "local",
		LocalDir:             t.TempDir(),
		OwnerEmail:           testOwner,
		Team:                 testMember,
		Environment:          "prod",
		Edition:              "oss",
		SessionCompleteQuiet: 50 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("api.New oss: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	noRedir := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	doReq := func(email, method, path, body, accept string) (*http.Response, string) {
		t.Helper()
		var rdr io.Reader
		if body != "" {
			rdr = strings.NewReader(body)
		}
		req, err := http.NewRequest(method, ts.URL+path, rdr)
		if err != nil {
			t.Fatal(err)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		req.Header.Set("Origin", ts.URL)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		if email != "" {
			req.AddCookie(stepCookie(email))
		}
		resp, err := noRedir.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp, string(raw)
	}

	// 1. Self-hosted OSS allows direct 1-click CodeStamp activation without any Cloud Stripe plan!
	rSub, bSub := doReq(testOwner, http.MethodPost, "/app/marketplace/plugins/codestamp/subscribe", "", "application/json")
	if rSub.StatusCode != http.StatusOK || !strings.Contains(bSub, `"mode":"included"`) {
		t.Fatalf("expected self-hosted OSS to allow direct CodeStamp activation, got %d body=%s", rSub.StatusCode, bSub)
	}

	// Create a public run/share on self-hosted OSS.
	rRes := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1280,"screen_h":800,"scale":1,"session_id":"sess_oss_cs","prompt":"Test self-hosted CodeStamp"}`)
	var runOut contract.CreateRunResponse
	if err := decodeJSON(t, rRes, &runOut); err != nil {
		t.Fatal(err)
	}
	authed(t, ts, http.MethodPost, "/runs/"+runOut.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()
	shRes := authed(t, ts, http.MethodPost, "/runs/"+runOut.RunID+"/share", `{}`)
	var sh contract.ShareResponse
	if err := decodeJSON(t, shRes, &sh); err != nil {
		t.Fatal(err)
	}
	pRes, _ := doReq(testOwner, http.MethodPatch, "/s/"+sh.ShareID, `{"visibility":"public"}`, "application/json")
	if pRes.StatusCode != http.StatusOK {
		t.Fatalf("PATCH /s/%s public status=%d", sh.ShareID, pRes.StatusCode)
	}

	// 2. Self-hosted OSS serves /s/{id}/codestamp.svg directly without Cloud billing and stamps share.CodeStamp=true.
	rSVG, bSVG := doReq("", http.MethodGet, "/s/"+sh.ShareID+"/codestamp.svg", "", "image/svg+xml")
	if rSVG.StatusCode != http.StatusOK || !strings.Contains(bSVG, "23step CodeStamp") {
		t.Fatalf("expected 200 SVG on self-hosted OSS, got %d body=%s", rSVG.StatusCode, bSVG)
	}

	// 3. Even on self-hosted OSS with visibility=public, clicking the stamped CodeStamp link requires signing in!
	rAnonHTML, _ := doReq("", http.MethodGet, "/s/"+sh.ShareID, "", "text/html")
	if rAnonHTML.StatusCode != http.StatusFound || !strings.Contains(rAnonHTML.Header.Get("Location"), "/auth/start?next=%2Fs%2F"+sh.ShareID) {
		t.Fatalf("expected 302 redirect to /auth/start for anonymous self-hosted CodeStamp HTML, got %d loc=%q", rAnonHTML.StatusCode, rAnonHTML.Header.Get("Location"))
	}
	rAnonJSON, bAnonJSON := doReq("", http.MethodGet, "/s/"+sh.ShareID+".json", "", "application/json")
	if rAnonJSON.StatusCode != http.StatusUnauthorized || !strings.Contains(bAnonJSON, "CodeStamp") {
		t.Fatalf("expected 401 with CodeStamp message for anonymous self-hosted CodeStamp JSON, got %d body=%s", rAnonJSON.StatusCode, bAnonJSON)
	}

	// Signed-in teammate can view cleanly.
	rMemberHTML, _ := doReq(testMember, http.MethodGet, "/s/"+sh.ShareID, "", "text/html")
	if rMemberHTML.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for signed-in self-hosted member on CodeStamp share, got %d", rMemberHTML.StatusCode)
	}
	_ = ctx
}
