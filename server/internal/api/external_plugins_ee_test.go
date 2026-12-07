//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise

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

func TestExternalViewerRunMultipleCloudPluginsWithOwnCredits(t *testing.T) {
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

	reviewerEmail := "cloud-reviewer@other-company.example"
	reviewerP, err := srv.accounts.EnsureUserOrg(ctx, reviewerEmail)
	if err != nil {
		t.Fatalf("EnsureUserOrg reviewer: %v", err)
	}

	// Author (Org A) creates a public step touching API + SQL + tests, without enabling any plugins.
	rRes := authed(t, ts, http.MethodPost, "/runs", `{
		"screen_w": 800,
		"screen_h": 600,
		"scale": 1,
		"session_id": "sess-ext-multi-cloud",
		"session_title": "Add payments webhook endpoint",
		"git_repo": "acme/payments",
		"git_branch": "feat/webhook",
		"prompt": "Add POST /v1/webhooks/payments handler and migration"
	}`)
	var run1 contract.CreateRunResponse
	if err := decodeJSON(t, rRes, &run1); err != nil {
		t.Fatal(err)
	}
	authed(t, ts, http.MethodPost, "/runs/"+run1.RunID+"/commands", `{"command":"go test ./internal/webhooks","exit_code":0,"duration_ms":85,"ts":"2026-12-02T12:00:00Z"}`).Body.Close()
	authed(t, ts, http.MethodPost, "/runs/"+run1.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()
	sRes := authed(t, ts, http.MethodPost, "/runs/"+run1.RunID+"/share", `{}`)
	var sh contract.ShareResponse
	if err := decodeJSON(t, sRes, &sh); err != nil {
		t.Fatal(err)
	}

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

	patchRes, _ := doReq(testOwner, http.MethodPatch, "/s/"+sh.ShareID, `{"visibility":"public"}`)
	if patchRes.StatusCode != http.StatusOK {
		t.Fatalf("make public failed: %d", patchRes.StatusCode)
	}

	// 1. RoboCop MUST be rejected for external step review (400).
	rcResp, _ := doReq(reviewerEmail, http.MethodPost, "/s/"+sh.ShareID+"/plugins/robocop/request", `{}`)
	if rcResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for robocop external request, got %d", rcResp.StatusCode)
	}

	// 2. Attest MUST be rejected on Free plan reviewer org (403 Enterprise-only).
	attResp, _ := doReq(reviewerEmail, http.MethodPost, "/s/"+sh.ShareID+"/plugins/attest/request", `{}`)
	if attResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for attest on non-enterprise reviewer org, got %d", attResp.StatusCode)
	}

	// 3. Reviewer runs DebtRadar (1 cr), SchemaWatch (1 cr), Aegis (2 cr), Polygraph (1 cr), and Skilled (2 cr) = 7 credits total!
	pluginsToRun := []struct {
		id   string
		cost int
	}{
		{id: tenant.PluginDebtRadar, cost: 1},
		{id: tenant.PluginSchemaWatch, cost: 1},
		{id: tenant.PluginAegis, cost: 2},
		{id: tenant.PluginPolygraph, cost: 1},
		{id: tenant.PluginSkilled, cost: 2},
	}

	extSID := tenant.ExternalSessionID(sh.ShareID)
	for _, tc := range pluginsToRun {
		resp, raw := doReq(reviewerEmail, http.MethodPost, "/s/"+sh.ShareID+"/plugins/"+tc.id+"/request", `{}`)
		if resp.StatusCode != http.StatusAccepted {
			t.Fatalf("external request %s failed: status=%d body=%s", tc.id, resp.StatusCode, string(raw))
		}
	}

	// Wait for all 5 plugins to reach ready!
	deadline := time.Now().Add(10 * time.Second)
	for {
		pResp, pRaw := doReq(reviewerEmail, http.MethodGet, "/s/"+sh.ShareID+"/plugins", "")
		var st stepPluginsBootstrap
		if pResp.StatusCode == http.StatusOK && json.Unmarshal(pRaw, &st) == nil {
			readyMap := map[string]bool{}
			for _, pl := range st.Plugins {
				if pl.Status == "ready" && pl.Source == "own" {
					readyMap[pl.ID] = true
				}
			}
			allDone := true
			for _, tc := range pluginsToRun {
				if !readyMap[tc.id] {
					allDone = false
					break
				}
			}
			if allDone {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for all 5 external plugins to become ready; last=%s", string(pRaw))
		}
		time.Sleep(60 * time.Millisecond)
	}

	// 4. Reviewer can read EVERY generated report directly WITHOUT subscribing to any of them!
	for _, tc := range pluginsToRun {
		r, raw := doReq(reviewerEmail, http.MethodGet, "/app/marketplace/"+tc.id+"/"+extSID, "")
		if r.StatusCode != http.StatusOK {
			t.Fatalf("reviewer GET /app/marketplace/%s/%s failed: status=%d body=%s", tc.id, extSID, r.StatusCode, string(raw))
		}
	}

	// 5. Verify credit accounting: Org B charged exactly 7 credits (1+1+2+1+2), Org A charged 0!
	now := time.Now().UTC()
	authOrg, _ := srv.accounts.Org(ctx, tenant.SeedOrgID)
	revOrg, _ := srv.accounts.Org(ctx, reviewerP.OrgID)
	if authOrg.EffectiveAICreditsUsed(now) != 0 {
		t.Fatalf("author org must have 0 credits used, got %d", authOrg.EffectiveAICreditsUsed(now))
	}
	if revOrg.EffectiveAICreditsUsed(now) != 7 {
		t.Fatalf("reviewer org expected 7 credits used, got %d", revOrg.EffectiveAICreditsUsed(now))
	}

	// 6. Verify if Author publishes a public DebtRadar doc, a brand-new external viewer sees it as source="author_public"
	//    while still being allowed to run their own copy!
	_, err = srv.accounts.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
		OrgID: tenant.SeedOrgID, PluginID: tenant.PluginDebtRadar, Status: "active", Enabled: true, EnabledSet: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	err = srv.accounts.UpsertDebtRadarDocument(ctx, tenant.DebtRadarDocument{
		OrgID:      tenant.SeedOrgID,
		SessionID:  "sess-ext-multi-cloud",
		Status:     tenant.DebtRadarStatusReady,
		Title:      "Add payments webhook endpoint",
		OwnerEmail: testOwner,
		Visibility: contract.VisPublic,
		Score:      88,
		Verdict:    "Clean",
	})
	if err != nil {
		t.Fatal(err)
	}
	viewer2Email := "reviewer-two@third-org.example"
	if _, err := srv.accounts.EnsureUserOrg(ctx, viewer2Email); err != nil {
		t.Fatal(err)
	}
	pResp, pRaw := doReq(viewer2Email, http.MethodGet, "/s/"+sh.ShareID+"/plugins", "")
	if pResp.StatusCode != http.StatusOK {
		t.Fatalf("viewer2 GET /s/%s/plugins status=%d", sh.ShareID, pResp.StatusCode)
	}
	var st2 stepPluginsBootstrap
	if err := json.Unmarshal(pRaw, &st2); err != nil {
		t.Fatal(err)
	}
	foundAuthorPub := false
	for _, pl := range st2.Plugins {
		if pl.ID == tenant.PluginDebtRadar {
			if pl.Source != "author_public" || pl.Status != "ready" || pl.Score != 88 || !pl.CanRun || pl.AuthorPublicURL == "" {
				t.Fatalf("expected DebtRadar author_public ready + can_run, got %+v", pl)
			}
			foundAuthorPub = true
		}
	}
	if !foundAuthorPub {
		t.Fatalf("DebtRadar missing from viewer2 plugins state")
	}
}
