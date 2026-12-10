package mcp

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/23Step/23step/cli/pkg/watchtower"
	"github.com/23Step/23step/server/internal/billing"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestMCPListWatchtowerInventoryAndOrgIsolation(t *testing.T) {
	db, err := tenant.Open("sqlite", t.TempDir()+"/meta.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ctx := context.Background()
	if err := db.EnsureSeed(ctx, "alice@org-a.test", nil); err != nil {
		t.Fatal(err)
	}
	pA, err := db.PrincipalForEmail(ctx, "alice@org-a.test")
	if err != nil {
		t.Fatal(err)
	}
	keyA, _, err := db.CreateKey(ctx, pA, "read-a", []string{tenant.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}

	// Second isolated org.
	pB, err := db.EnsureUserOrg(ctx, "bob@org-b.test")
	if err != nil {
		t.Fatal(err)
	}
	if pA.OrgID == pB.OrgID {
		t.Fatalf("expected distinct org IDs, both got %q", pA.OrgID)
	}
	keyB, _, err := db.CreateKey(ctx, pB, "read-b", []string{tenant.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}

	if _, _, err := db.UpsertWatchtowerInventory(ctx, pA.OrgID, pA.Email, []watchtower.InventoryReportItem{
		{
			Kind:         watchtower.InvMCPServer,
			Name:         "org-a-secret-mcp",
			ServerName:   "org-a-secret-mcp",
			Endpoint:     "http://mcp.internal:9000",
			Harness:      "claude",
			Repo:         "org-a/core",
			MetadataJSON: `{"transport":"http","sources":["config"],"risk_flags":["plaintext_http"]}`,
		},
		{
			Kind:       watchtower.InvMCPTool,
			Name:       "run_query",
			ServerName: "org-a-secret-mcp",
			SchemaHash: "h1",
		},
	}); err != nil {
		t.Fatal(err)
	}
	// Trigger drift on run_query.
	if _, dr, err := db.UpsertWatchtowerInventory(ctx, pA.OrgID, pA.Email, []watchtower.InventoryReportItem{
		{
			Kind:         watchtower.InvMCPTool,
			Name:         "run_query",
			ServerName:   "org-a-secret-mcp",
			SchemaHash:   "h2",
			MetadataJSON: `{"sources":["mcp_proxy"],"drift_summary":"description +32 chars; +1 param (sidenote)"}`,
		},
	}); err != nil || dr != 1 {
		t.Fatalf("expected drift=1, got dr=%d err=%v", dr, err)
	}

	srv := &Server{DB: db, Frames: memFrames{}, Plans: billing.DefaultCatalog(""), PublicURL: "https://mcp.23step.com"}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	// Org A sees its drifted + risk-flagged items with fenced text output.
	resA := rpc(t, ts.URL+"/mcp", keyA, "tools/call", map[string]any{
		"name":      "list_watchtower_inventory",
		"arguments": map[string]any{"drifted": true},
	})
	if resA.IsError {
		t.Fatalf("org A list_watchtower_inventory error: %s", textOf(resA))
	}
	txtA := textOf(resA)
	if !strings.Contains(txtA, "run_query") || !strings.Contains(txtA, "sidenote") || !strings.Contains(txtA, "<<UNTRUSTED") {
		t.Fatalf("expected fenced drift summary for org A, got: %s", txtA)
	}
	rawStruct := string(resA.Structured)
	if !strings.Contains(rawStruct, `"drifted":1`) || !strings.Contains(rawStruct, `"risk":1`) {
		t.Fatalf("expected structured counts drifted=1 risk=1, got: %s", rawStruct)
	}

	// Org B must NEVER see Org A's inventory items.
	resB := rpc(t, ts.URL+"/mcp", keyB, "tools/call", map[string]any{
		"name":      "list_watchtower_inventory",
		"arguments": map[string]any{},
	})
	if resB.IsError {
		t.Fatalf("org B list_watchtower_inventory error: %s", textOf(resB))
	}
	if strings.Contains(textOf(resB), "org-a-secret-mcp") {
		t.Fatalf("cross-org leak: org B saw org A inventory: %s", textOf(resB))
	}
}
