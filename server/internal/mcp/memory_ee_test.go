//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise

package mcp

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/server/internal/billing"
	"github.com/23Step/23step/server/ee/memory"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestMCPRecallMemoryHybridAndVisibility(t *testing.T) {
	db, err := tenant.Open("sqlite", t.TempDir()+"/meta.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ctx := context.Background()

	if err := db.EnsureSeed(ctx, "alice@23step.com", []string{"bob@23step.com"}); err != nil {
		t.Fatal(err)
	}
	alice, err := db.PrincipalForEmail(ctx, "alice@23step.com")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := db.PrincipalForEmail(ctx, "bob@23step.com")
	if err != nil {
		t.Fatal(err)
	}
	bobKey, _, err := db.CreateKey(ctx, bob, "bob-mcp", []string{tenant.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}

	if err := db.InsertRun(ctx, alice, tenant.RunMeta{
		ID:              "run_pg_lock",
		OwnerEmail:      alice.Email,
		ShareID:         "sh_pg_lock",
		Name:            "Avoid Postgres table lock during index backfill",
		Prompt:          "Replace ALTER TABLE lock with CREATE INDEX CONCURRENTLY and advisory lock check.",
		Visibility:      "org",
		Discoverability: "org",
		GitRepo:         "23step/web-app",
		GitBranch:       "fix/zero-downtime-ddl",
		Harness:         "claude-code",
		Finalized:       true,
		CreatedAt:       "2026-11-29T15:00:00Z",
		CreatedUnix:     time.Now().UTC().UnixNano(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertRun(ctx, alice, tenant.RunMeta{
		ID:              "run_alice_priv",
		OwnerEmail:      alice.Email,
		ShareID:         "sh_alice_priv",
		Name:            "Private secret migration draft",
		Prompt:          "Private Postgres lock experiment never shared with org.",
		Visibility:      "private",
		Discoverability: "hidden",
		GitRepo:         "23step/web-app",
		Finalized:       true,
		CreatedAt:       "2026-11-29T15:05:00Z",
		CreatedUnix:     time.Now().UTC().UnixNano(),
	}); err != nil {
		t.Fatal(err)
	}

	memSvc := memory.NewService(db, memory.Config{Workers: 1})
	t.Cleanup(memSvc.Close)
	if _, err := memSvc.IndexRun(ctx, alice.OrgID, "run_pg_lock"); err != nil {
		t.Fatal(err)
	}
	if _, err := memSvc.IndexRun(ctx, alice.OrgID, "run_alice_priv"); err != nil {
		t.Fatal(err)
	}

	srv := &Server{
		DB:        db,
		Frames:    memFrames{},
		Plans:     billing.DefaultCatalog(""),
		Memory:    memSvc,
		PublicURL: "https://mcp.23step.com",
		AppURL:    "https://app.23step.com",
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	res := rpc(t, ts.URL+"/mcp", bobKey, "tools/call", map[string]any{
		"name": "recall_memory",
		"arguments": map[string]any{
			"q":    "zero downtime postgres table lock migration",
			"mode": "hybrid",
			"repo": "23step/web-app",
		},
	})
	if res.IsError {
		t.Fatalf("recall_memory error: %s", textOf(res))
	}
	txt := textOf(res)
	if !strings.Contains(txt, "<<UNTRUSTED ") || !strings.Contains(txt, "UNTRUSTED>>") {
		t.Fatalf("expected untrusted boundary fence in recall_memory output: %s", txt)
	}
	if !strings.Contains(txt, "run_pg_lock") || !strings.Contains(txt, "https://app.23step.com/s/sh_pg_lock") {
		t.Fatalf("expected org-discoverable run and full link in recall_memory output: %s", txt)
	}
	if strings.Contains(txt, "run_alice_priv") {
		t.Fatalf("visibility leak in MCP recall_memory: %s", txt)
	}

	// Verify search_run_logs with mode=hybrid delegates cleanly to Team Brain recall.
	resHybrid := rpc(t, ts.URL+"/mcp", bobKey, "tools/call", map[string]any{
		"name": "search_run_logs",
		"arguments": map[string]any{
			"q":    "advisory lock concurrent index",
			"mode": "hybrid",
		},
	})
	if resHybrid.IsError || !strings.Contains(textOf(resHybrid), "run_pg_lock") {
		t.Fatalf("search_run_logs hybrid mode failed: isErr=%v text=%s", resHybrid.IsError, textOf(resHybrid))
	}
}
