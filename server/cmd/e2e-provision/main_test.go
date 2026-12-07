package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/server/internal/api"
)

func TestProvisionIdempotentKeysAndSessionCookie(t *testing.T) {
	ctx := context.Background()
	localDir := t.TempDir()
	sessionSecret := "e2e-provision-test-session-secret-012345"

	srv, err := api.New(api.Config{
		Token:         "fallback-shared-token-0123456789abcdef",
		MediaKey:      "0123456789abcdef0123456789abcdef",
		Storage:       "local",
		LocalDir:      localDir,
		OwnerEmail:    "konradjanica@23step.com",
		SessionSecret: sessionSecret,
	})
	if err != nil {
		t.Fatalf("api.New: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	dbPath := filepath.Join(localDir, "meta.db")
	out1, err := run(ctx, "sqlite", dbPath, "23step E2E", "e2e-bot@23step.com", "konradjanica@23step.com", "team", 7, true, sessionSecret, "", 2*time.Hour)
	if err != nil {
		t.Fatalf("provision pass 1: %v", err)
	}
	if !strings.HasPrefix(out1.OrgID, "org_") || !strings.HasPrefix(out1.WriteKey, "st_") || !strings.HasPrefix(out1.ReadKey, "st_") || !strings.HasPrefix(out1.RWUIKey, "st_") || out1.SessionCookie == "" {
		t.Fatalf("unexpected pass 1 output: %+v", out1)
	}

	// Verify signed browser session cookie opens /app/account?create=1&scopes=runs:write directly as e2e-bot@23step.com.
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/account?create=1&scopes=runs:write&name=claude-code", nil)
	req.AddCookie(&http.Cookie{Name: "step23_session", Value: out1.SessionCookie})
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on /app/account?create=1 with provisioned session cookie, got %d", res.StatusCode)
	}

	// Pass 2 reuses the same org ID and rotates e2e-auto-* keys cleanly.
	out2, err := run(ctx, "sqlite", dbPath, "23step E2E", "e2e-bot@23step.com", "konradjanica@23step.com", "team", 7, true, sessionSecret, "", 2*time.Hour)
	if err != nil {
		t.Fatalf("provision pass 2: %v", err)
	}
	if out2.OrgID != out1.OrgID {
		t.Fatalf("expected idempotent OrgID %s, got %s", out1.OrgID, out2.OrgID)
	}
	// Old write key must now be revoked (401 on POST /runs).
	oldReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/runs", strings.NewReader(`{"screen_w":1280,"screen_h":720,"scale":1}`))
	oldReq.Header.Set("Authorization", "Bearer "+out1.WriteKey)
	oldReq.Header.Set("Content-Type", "application/json")
	oldRes, err := http.DefaultClient.Do(oldReq)
	if err != nil {
		t.Fatal(err)
	}
	oldRes.Body.Close()
	if oldRes.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected rotated-out key to return 401, got %d", oldRes.StatusCode)
	}
}

func TestProvisionLiveWidgetTopologyIdempotent(t *testing.T) {
	ctx := context.Background()
	localDir := t.TempDir()
	sessionSecret := "e2e-live-widget-provision-secret-012345"

	srv, err := api.New(api.Config{
		Token:         "fallback-shared-token-0123456789abcdef",
		MediaKey:      "0123456789abcdef0123456789abcdef",
		Storage:       "local",
		LocalDir:      localDir,
		OwnerEmail:    "konradjanica@23step.com",
		SessionSecret: sessionSecret,
	})
	if err != nil {
		t.Fatalf("api.New: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	dbPath := filepath.Join(localDir, "meta.db")
	opts := provisionOptions{
		Driver:        "sqlite",
		DSN:           dbPath,
		OrgName:       "23step E2E Live Widget",
		OwnerEmail:    "e2e-live-widget-owner@23step.com",
		ActorEmail:    "konradjanica@23step.com",
		Plan:          "team",
		RetentionDays: 7,
		MintKeys:      true,
		SessionSecret: sessionSecret,
		SessionTTL:    2 * time.Hour,
		Topology:      "live-widget",
	}

	out1, err := runWithOptions(ctx, opts)
	if err != nil {
		t.Fatalf("live-widget provision pass 1: %v", err)
	}
	if len(out1.Members) != 4 || len(out1.Teams) != 2 || len(out1.Squads) != 3 {
		t.Fatalf("unexpected topology counts: members=%d teams=%d squads=%d", len(out1.Members), len(out1.Teams), len(out1.Squads))
	}
	for _, role := range []string{"owner", "squadmate", "teammate", "orgonly"} {
		m, ok := out1.Members[role]
		if !ok || m.Email == "" || !strings.HasPrefix(m.WriteKey, "st_") || !strings.HasPrefix(m.ReadKey, "st_") || !strings.HasPrefix(m.RWUIKey, "st_") || m.SessionCookie == "" {
			t.Fatalf("incomplete credentials for role %s: %+v", role, m)
		}
		// Each member's read key must open /app/live/snapshot with 200 OK.
		req, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/live/snapshot", nil)
		req.Header.Set("Authorization", "Bearer "+m.ReadKey)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("snapshot for %s: %v", role, err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("expected 200 on /app/live/snapshot for %s, got %d", role, res.StatusCode)
		}
	}

	// Pass 2 must reuse the same OrgID, team IDs, squad IDs, and rotate member keys cleanly.
	out2, err := runWithOptions(ctx, opts)
	if err != nil {
		t.Fatalf("live-widget provision pass 2: %v", err)
	}
	if out2.OrgID != out1.OrgID {
		t.Fatalf("expected idempotent OrgID %s, got %s", out1.OrgID, out2.OrgID)
	}
	if out2.Teams["Core Engineering"] != out1.Teams["Core Engineering"] || out2.Squads["Checkout"] != out1.Squads["Checkout"] {
		t.Fatalf("expected idempotent team/squad IDs: pass1=%+v/%+v pass2=%+v/%+v", out1.Teams, out1.Squads, out2.Teams, out2.Squads)
	}
	if out2.Members["squadmate"].ReadKey == out1.Members["squadmate"].ReadKey {
		t.Fatal("expected squadmate read key to rotate on pass 2")
	}
	// Rotated-out squadmate write key must now be revoked in DB and rejected (401) by API.
	oldReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/runs", strings.NewReader(`{"screen_w":1280,"screen_h":720,"scale":1}`))
	oldReq.Header.Set("Authorization", "Bearer "+out1.Members["squadmate"].WriteKey)
	oldReq.Header.Set("Content-Type", "application/json")
	oldRes, err := http.DefaultClient.Do(oldReq)
	if err != nil {
		t.Fatal(err)
	}
	oldRes.Body.Close()
	if oldRes.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected rotated-out squadmate key to return 401, got %d", oldRes.StatusCode)
	}
	// Fresh pass 2 squadmate read key succeeds on /app/live/snapshot.
	newReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/live/snapshot", nil)
	newReq.Header.Set("Authorization", "Bearer "+out2.Members["squadmate"].ReadKey)
	newRes, err := http.DefaultClient.Do(newReq)
	if err != nil {
		t.Fatal(err)
	}
	newRes.Body.Close()
	if newRes.StatusCode != http.StatusOK {
		t.Fatalf("expected fresh pass 2 squadmate key to return 200, got %d", newRes.StatusCode)
	}
}
