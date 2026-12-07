//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/server/internal/lastlook"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestBadgeRelayEnterpriseGatingPushSVGAndDowngrade(t *testing.T) {
	ctx := context.Background()

	// 1. Start a Cloud 23step server with a Free-tier user account.
	cloudSrv, err := New(Config{
		Storage:      "local",
		LocalDir:     t.TempDir(),
		MediaKey:     "0123456789abcdef0123456789abcdef",
		GoogleClient: "cloud-google-client",
		ServeApp:     "1",
		Edition:      "cloud",
	})
	if err != nil {
		t.Fatalf("New cloud server: %v", err)
	}
	defer cloudSrv.Close()

	cloudHTTP := httptest.NewServer(cloudSrv.Handler())
	defer cloudHTTP.Close()
	cloudSrv.publicBase = cloudHTTP.URL
	cloudSrv.appURL = cloudHTTP.URL

	userEmail := "ops@acme.example"
	org, err := cloudSrv.accounts.EnsureUserOrg(ctx, userEmail)
	if err != nil {
		t.Fatalf("EnsureUserOrg: %v", err)
	}
	cookieVal := signSession(cloudSrv.sessionKey(), userEmail, time.Now().Add(time.Hour))

	// Free account sees the Enterprise upgrade CTA on /app/account, NOT the mint form.
	accReq := httptest.NewRequest(http.MethodGet, cloudHTTP.URL+"/app/account", nil)
	accReq.AddCookie(&http.Cookie{Name: sessionCookie, Value: cookieVal})
	accRec := httptest.NewRecorder()
	cloudSrv.Handler().ServeHTTP(accRec, accReq)
	if accRec.Code != http.StatusOK || !strings.Contains(accRec.Body.String(), "Self-hosted badge relay") {
		t.Fatalf("GET /app/account = %d (missing badge relay card)", accRec.Code)
	}
	if strings.Contains(accRec.Body.String(), `action="/app/relay-keys"`) {
		t.Fatalf("Free account should not see relay key creation form")
	}

	// Free, Pro, and Team accounts are all blocked with 402 Payment Required on POST /app/relay-keys.
	mintBody := `{"name":"Acme Internal VPC","base_url":"https://23step.internal.corp"}`
	for _, tc := range []struct {
		plan, status string
	}{
		{"free", "active"},
		{"pro", "active"},
		{"team", "active"},
		{"enterprise", "canceled"},
	} {
		if err := cloudSrv.accounts.SetPlan(ctx, org.OrgID, tc.plan, tc.status, "", ""); err != nil {
			t.Fatalf("SetPlan(%s,%s): %v", tc.plan, tc.status, err)
		}
		req := httptest.NewRequest(http.MethodPost, cloudHTTP.URL+"/app/relay-keys", strings.NewReader(mintBody))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: cookieVal})
		rec := httptest.NewRecorder()
		cloudSrv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusPaymentRequired {
			t.Fatalf("POST /app/relay-keys for plan=%s/%s = %d, want 402 (body=%s)", tc.plan, tc.status, rec.Code, rec.Body.String())
		}
	}

	// 2. Upgrade the org to an active Enterprise plan -> mint form renders & POST succeeds (201).
	if err := cloudSrv.accounts.SetPlan(ctx, org.OrgID, "enterprise", "active", "", ""); err != nil {
		t.Fatalf("SetPlan(enterprise): %v", err)
	}
	accRec2 := httptest.NewRecorder()
	cloudSrv.Handler().ServeHTTP(accRec2, accReq)
	if accRec2.Code != http.StatusOK || !strings.Contains(accRec2.Body.String(), `action="/app/relay-keys"`) {
		t.Fatalf("Enterprise account should see relay key creation form")
	}

	mintReq := httptest.NewRequest(http.MethodPost, cloudHTTP.URL+"/app/relay-keys", strings.NewReader(mintBody))
	mintReq.Header.Set("Content-Type", "application/json")
	mintReq.Header.Set("Accept", "application/json")
	mintReq.AddCookie(&http.Cookie{Name: sessionCookie, Value: cookieVal})
	mintRec := httptest.NewRecorder()
	cloudSrv.Handler().ServeHTTP(mintRec, mintReq)
	if mintRec.Code != http.StatusCreated {
		t.Fatalf("POST /app/relay-keys = %d body=%s", mintRec.Code, mintRec.Body.String())
	}
	var minted struct {
		ID      string `json:"id"`
		Key     string `json:"key"`
		BaseURL string `json:"base_url"`
	}
	if err := json.Unmarshal(mintRec.Body.Bytes(), &minted); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(minted.Key, tenant.RelayKeyPrefixTag) || minted.BaseURL != "https://23step.internal.corp" {
		t.Fatalf("unexpected minted relay key: %+v", minted)
	}

	// 3. Start a Self-Hosted Enterprise 23step server wired to that Cloud Badge Relay.
	entSrv, err := New(Config{
		Storage:       "local",
		LocalDir:      t.TempDir(),
		MediaKey:      "fedcba9876543210fedcba9876543210",
		PublicBase:    "https://23step.internal.corp",
		AppURL:        "https://23step.internal.corp",
		ServeApp:      "1",
		Edition:       "enterprise",
		BadgeRelayURL: cloudHTTP.URL,
		BadgeRelayKey: minted.Key,
	})
	if err != nil {
		t.Fatalf("New enterprise server: %v", err)
	}
	defer entSrv.Close()
	entSrv.badgeRelayHTTP = cloudHTTP.Client()

	// Seed a LastLook document + link on the self-hosted Enterprise server.
	sessionID := "sess-selfhost-1"
	shareID, err := entSrv.accounts.EnsurePluginLink(ctx, tenant.SeedOrgID, tenant.PluginLastLook, sessionID)
	if err != nil {
		t.Fatalf("EnsurePluginLink: %v", err)
	}
	secJSON, _ := json.Marshal(lastlook.StructuredLastLook{
		Score:   94,
		Verdict: lastlook.VerdictSafeToMerge,
	})
	if err := entSrv.accounts.UpsertLastLookDocument(ctx, tenant.LastLookDocument{
		OrgID:           tenant.SeedOrgID,
		SessionID:       sessionID,
		SessionRevision: 1,
		Status:          tenant.LastLookStatusReady,
		Title:           "Self-hosted LastLook test",
		OwnerEmail:      entSrv.ownerEmail,
		Visibility:      "private",
		Discoverability: "hidden",
		Verdict:         lastlook.VerdictSafeToMerge,
		SectionsJSON:    string(secJSON),
	}); err != nil {
		t.Fatalf("UpsertLastLookDocument: %v", err)
	}

	// Self-hosted Enterprise server pushes LastLook badge state to Cloud relay.
	rel, ok := entSrv.ensureRelayedLastLookBadge(ctx, tenant.SeedOrgID, sessionID, shareID)
	if !ok || rel.ID == "" {
		t.Fatalf("expected ensureRelayedLastLookBadge to succeed, got %+v ok=%v", rel, ok)
	}
	if !strings.HasPrefix(rel.BadgeURL, cloudHTTP.URL+"/x/") || !strings.HasSuffix(rel.BadgeURL, "/badge.svg") {
		t.Fatalf("unexpected relayed badge URL: %q", rel.BadgeURL)
	}
	if rel.RedirectURL != cloudHTTP.URL+"/x/"+rel.ID {
		t.Fatalf("unexpected redirect URL: %q", rel.RedirectURL)
	}

	// 4. GitHub Camo (public unauthenticated GET) fetches the SVG from Cloud.
	svgResp, err := cloudHTTP.Client().Get(rel.BadgeURL)
	if err != nil {
		t.Fatal(err)
	}
	svgResp.Body.Close()
	if svgResp.StatusCode != http.StatusOK {
		t.Fatalf("GET relayed badge.svg = %d", svgResp.StatusCode)
	}
	if ct := svgResp.Header.Get("Content-Type"); !strings.Contains(ct, "image/svg+xml") {
		t.Fatalf("unexpected Content-Type: %q", ct)
	}
	if csp := svgResp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "sandbox") {
		t.Fatalf("expected sandboxed CSP on relayed SVG, got %q", csp)
	}
	etag := svgResp.Header.Get("ETag")
	if etag == "" {
		t.Fatalf("expected ETag header on relayed SVG")
	}

	// Conditional ETag check returns 304 Not Modified.
	condReq, _ := http.NewRequest(http.MethodGet, rel.BadgeURL, nil)
	condReq.Header.Set("If-None-Match", etag)
	condResp, err := cloudHTTP.Client().Do(condReq)
	if err != nil {
		t.Fatal(err)
	}
	condResp.Body.Close()
	if condResp.StatusCode != http.StatusNotModified {
		t.Fatalf("conditional GET relayed badge.svg = %d, want 304", condResp.StatusCode)
	}

	// 5. Clicking the badge redirects (302) from 23step Cloud -> enterprise site.
	noFollow := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	redResp, err := noFollow.Get(rel.RedirectURL)
	if err != nil {
		t.Fatal(err)
	}
	redResp.Body.Close()
	wantLoc := "https://23step.internal.corp/c/" + shareID
	if redResp.StatusCode != http.StatusFound || redResp.Header.Get("Location") != wantLoc {
		t.Fatalf("GET /x/%s = %d loc=%q, want 302 -> %q", rel.ID, redResp.StatusCode, redResp.Header.Get("Location"), wantLoc)
	}
	if redResp.Header.Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("expected Referrer-Policy: no-referrer, got %q", redResp.Header.Get("Referrer-Policy"))
	}

	// 6. Updating enterprise base_url automatically updates historical PR redirects.
	updReq := httptest.NewRequest(http.MethodPost, cloudHTTP.URL+"/app/relay-keys/"+minted.ID+"/base-url", strings.NewReader(`{"base_url":"https://23step-v2.acme.corp"}`))
	updReq.Header.Set("Content-Type", "application/json")
	updReq.AddCookie(&http.Cookie{Name: sessionCookie, Value: cookieVal})
	updRec := httptest.NewRecorder()
	cloudSrv.Handler().ServeHTTP(updRec, updReq)
	if updRec.Code != http.StatusOK {
		t.Fatalf("POST base-url update = %d body=%s", updRec.Code, updRec.Body.String())
	}
	redResp2, err := noFollow.Get(rel.RedirectURL)
	if err != nil {
		t.Fatal(err)
	}
	redResp2.Body.Close()
	if redResp2.StatusCode != http.StatusFound || redResp2.Header.Get("Location") != "https://23step-v2.acme.corp/c/"+shareID {
		t.Fatalf("after base_url update: got %d loc=%q", redResp2.StatusCode, redResp2.Header.Get("Location"))
	}

	// 7. Open-redirect defense: arbitrary external target_path is rejected with 400.
	badPushReq, _ := http.NewRequest(http.MethodPut, cloudHTTP.URL+"/v1/relay/badges", strings.NewReader(`{"kind":"lastlook","external_share_id":"evil1","target_path":"https://evil.example/phish","status":"ready"}`))
	badPushReq.Header.Set("Authorization", "Bearer "+minted.Key)
	badPushReq.Header.Set("Content-Type", "application/json")
	badPushResp, err := cloudHTTP.Client().Do(badPushReq)
	if err != nil {
		t.Fatal(err)
	}
	badPushResp.Body.Close()
	if badPushResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("evil target_path push = %d, want 400", badPushResp.StatusCode)
	}

	// 8. Downgrading to Free blocks NEW badge pushes (402) & base_url updates (402),
	//    while keeping historical PR SVGs & redirects alive and allowing key revocation.
	if err := cloudSrv.accounts.SetPlan(ctx, org.OrgID, "free", "active", "", ""); err != nil {
		t.Fatalf("SetPlan(free): %v", err)
	}
	lapsedPush, _ := http.NewRequest(http.MethodPut, cloudHTTP.URL+"/v1/relay/badges", strings.NewReader(`{"kind":"lastlook","external_share_id":"new1","target_path":"/c/new1","status":"ready"}`))
	lapsedPush.Header.Set("Authorization", "Bearer "+minted.Key)
	lapsedPush.Header.Set("Content-Type", "application/json")
	lapsedResp, err := cloudHTTP.Client().Do(lapsedPush)
	if err != nil {
		t.Fatal(err)
	}
	lapsedResp.Body.Close()
	if lapsedResp.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("downgraded PUT /v1/relay/badges = %d, want 402", lapsedResp.StatusCode)
	}
	lapsedUpd := httptest.NewRequest(http.MethodPost, cloudHTTP.URL+"/app/relay-keys/"+minted.ID+"/base-url", strings.NewReader(`{"base_url":"https://23step-v3.internal.corp"}`))
	lapsedUpd.Header.Set("Content-Type", "application/json")
	lapsedUpd.Header.Set("Accept", "application/json")
	lapsedUpd.AddCookie(&http.Cookie{Name: sessionCookie, Value: cookieVal})
	lapsedUpdRec := httptest.NewRecorder()
	cloudSrv.Handler().ServeHTTP(lapsedUpdRec, lapsedUpd)
	if lapsedUpdRec.Code != http.StatusPaymentRequired {
		t.Fatalf("downgraded POST base-url = %d, want 402 (body=%s)", lapsedUpdRec.Code, lapsedUpdRec.Body.String())
	}
	listReq := httptest.NewRequest(http.MethodGet, cloudHTTP.URL+"/app/relay-keys", nil)
	listReq.Header.Set("Accept", "application/json")
	listReq.AddCookie(&http.Cookie{Name: sessionCookie, Value: cookieVal})
	listRec := httptest.NewRecorder()
	cloudSrv.Handler().ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusOK || !strings.Contains(listRec.Body.String(), minted.ID) {
		t.Fatalf("downgraded GET /app/relay-keys = %d, want 200 containing %s (body=%s)", listRec.Code, minted.ID, listRec.Body.String())
	}

	// Existing relayed PR badge SVG & redirect remain healthy so merged PRs don't break.
	histSVG, err := cloudHTTP.Client().Get(rel.BadgeURL)
	if err != nil {
		t.Fatal(err)
	}
	histSVG.Body.Close()
	if histSVG.StatusCode != http.StatusOK {
		t.Fatalf("historical badge.svg after downgrade = %d, want 200", histSVG.StatusCode)
	}
	histRed, err := noFollow.Get(rel.RedirectURL)
	if err != nil {
		t.Fatal(err)
	}
	histRed.Body.Close()
	if histRed.StatusCode != http.StatusFound {
		t.Fatalf("historical redirect after downgrade = %d, want 302", histRed.StatusCode)
	}

	// 9. Revoking the relay key still works after downgrade and immediately disables SVG/redirect (404).
	revReq := httptest.NewRequest(http.MethodPost, cloudHTTP.URL+"/app/relay-keys/"+minted.ID+"/revoke", nil)
	revReq.Header.Set("Accept", "application/json")
	revReq.AddCookie(&http.Cookie{Name: sessionCookie, Value: cookieVal})
	revRec := httptest.NewRecorder()
	cloudSrv.Handler().ServeHTTP(revRec, revReq)
	if revRec.Code != http.StatusOK {
		t.Fatalf("POST revoke relay key after downgrade = %d body=%s", revRec.Code, revRec.Body.String())
	}
	goneResp, err := noFollow.Get(rel.RedirectURL)
	if err != nil {
		t.Fatal(err)
	}
	goneResp.Body.Close()
	if goneResp.StatusCode != http.StatusNotFound {
		t.Fatalf("revoked redirect = %d, want 404", goneResp.StatusCode)
	}
}
