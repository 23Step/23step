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

func TestBadgeRelayFreeAccountMintPushSVGAndEnterpriseRedirect(t *testing.T) {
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

	freeUser := "freeuser@acme.example"
	if _, err := cloudSrv.accounts.EnsureUserOrg(context.Background(), freeUser); err != nil {
		t.Fatalf("EnsureUserOrg: %v", err)
	}
	cookieVal := signSession(cloudSrv.sessionKey(), freeUser, time.Now().Add(time.Hour))

	// Verify /app/account renders the Self-hosted badge relay card for Free accounts.
	accReq := httptest.NewRequest(http.MethodGet, cloudHTTP.URL+"/app/account", nil)
	accReq.AddCookie(&http.Cookie{Name: sessionCookie, Value: cookieVal})
	accRec := httptest.NewRecorder()
	cloudSrv.Handler().ServeHTTP(accRec, accReq)
	if accRec.Code != http.StatusOK || !strings.Contains(accRec.Body.String(), "Self-hosted badge relay") {
		t.Fatalf("GET /app/account = %d (missing badge relay card)", accRec.Code)
	}

	// Mint a free sr_ relay key pinned to the customer's internal enterprise site.
	mintBody := `{"name":"Acme Internal VPC","base_url":"https://23step.internal.corp"}`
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

	// 2. Start a Self-Hosted OSS 23step server wired to that Cloud Badge Relay.
	ossSrv, err := New(Config{
		Storage:       "local",
		LocalDir:      t.TempDir(),
		MediaKey:      "fedcba9876543210fedcba9876543210",
		PublicBase:    "https://23step.internal.corp",
		AppURL:        "https://23step.internal.corp",
		ServeApp:      "1",
		Edition:       "oss",
		BadgeRelayURL: cloudHTTP.URL,
		BadgeRelayKey: minted.Key,
	})
	if err != nil {
		t.Fatalf("New oss server: %v", err)
	}
	defer ossSrv.Close()
	ossSrv.badgeRelayHTTP = cloudHTTP.Client()

	// Seed a LastLook document + link on the self-hosted server.
	ctx := context.Background()
	sessionID := "sess-selfhost-1"
	shareID, err := ossSrv.accounts.EnsurePluginLink(ctx, tenant.SeedOrgID, tenant.PluginLastLook, sessionID)
	if err != nil {
		t.Fatalf("EnsurePluginLink: %v", err)
	}
	secJSON, _ := json.Marshal(lastlook.StructuredLastLook{
		Score:   94,
		Verdict: lastlook.VerdictSafeToMerge,
	})
	if err := ossSrv.accounts.UpsertLastLookDocument(ctx, tenant.LastLookDocument{
		OrgID:           tenant.SeedOrgID,
		SessionID:       sessionID,
		SessionRevision: 1,
		Status:          tenant.LastLookStatusReady,
		Title:           "Self-hosted LastLook test",
		OwnerEmail:      ossSrv.ownerEmail,
		Visibility:      "private",
		Discoverability: "hidden",
		Verdict:         lastlook.VerdictSafeToMerge,
		SectionsJSON:    string(secJSON),
	}); err != nil {
		t.Fatalf("UpsertLastLookDocument: %v", err)
	}

	// Self-hosted server pushes LastLook badge state to Cloud relay.
	rel, ok := ossSrv.ensureRelayedLastLookBadge(ctx, tenant.SeedOrgID, sessionID, shareID)
	if !ok || rel.ID == "" {
		t.Fatalf("expected ensureRelayedLastLookBadge to succeed, got %+v ok=%v", rel, ok)
	}
	if !strings.HasPrefix(rel.BadgeURL, cloudHTTP.URL+"/x/") || !strings.HasSuffix(rel.BadgeURL, "/badge.svg") {
		t.Fatalf("unexpected relayed badge URL: %q", rel.BadgeURL)
	}
	if rel.RedirectURL != cloudHTTP.URL+"/x/"+rel.ID {
		t.Fatalf("unexpected redirect URL: %q", rel.RedirectURL)
	}

	// 3. GitHub Camo (public unauthenticated GET) fetches the SVG from Cloud.
	svgResp, err := cloudHTTP.Client().Get(rel.BadgeURL)
	if err != nil {
		t.Fatal(err)
	}
	defer svgResp.Body.Close()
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

	// 4. Clicking the badge redirects (302) from 23step Cloud -> enterprise site.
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

	// 5. Updating enterprise base_url automatically updates historical PR redirects.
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

	// 6. Open-redirect defense: arbitrary external target_path is rejected with 400.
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

	// 7. Revoking the relay key disables both the SVG and redirect immediately.
	revReq := httptest.NewRequest(http.MethodPost, cloudHTTP.URL+"/app/relay-keys/"+minted.ID+"/revoke", nil)
	revReq.Header.Set("Accept", "application/json")
	revReq.AddCookie(&http.Cookie{Name: sessionCookie, Value: cookieVal})
	revRec := httptest.NewRecorder()
	cloudSrv.Handler().ServeHTTP(revRec, revReq)
	if revRec.Code != http.StatusOK {
		t.Fatalf("POST revoke relay key = %d body=%s", revRec.Code, revRec.Body.String())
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
