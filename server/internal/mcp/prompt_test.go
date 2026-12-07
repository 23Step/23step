package mcp

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/23Step/23step/server/internal/billing"
	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestSetStepPromptChainAndList(t *testing.T) {
	db, err := tenant.Open("sqlite", t.TempDir()+"/meta.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ctx := context.Background()
	if err := db.EnsureSeed(ctx, "konrad@23step.com", nil); err != nil {
		t.Fatal(err)
	}
	owner, err := db.PrincipalForEmail(ctx, "konrad@23step.com")
	if err != nil {
		t.Fatal(err)
	}
	both, _, err := db.CreateKey(ctx, owner, "agent", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	key, err := db.ResolveKey(ctx, both)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []tenant.RunMeta{
		{ID: "run-a", OwnerEmail: key.Email, Name: "", CreatedAt: "2026-05-01T00:00:00Z", Visibility: "private"},
		{ID: "run-b", OwnerEmail: key.Email, Name: "", CreatedAt: "2026-05-01T00:01:00Z", Visibility: "private"},
	} {
		if !contract.ValidRunID(row.ID) {
			// InsertRun accepts any id the tests already use.
		}
		if err := db.InsertRun(ctx, key, row); err != nil {
			t.Fatal(err)
		}
	}
	srv := &Server{DB: db, Frames: memFrames{man: map[string]contract.Manifest{
		"run-a": {RunID: "run-a"}, "run-b": {RunID: "run-b"},
	}}, Plans: billing.DefaultCatalog(""), PublicURL: "https://mcp.23step.com"}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	setA := rpc(t, ts.URL+"/mcp", both, "tools/call", map[string]any{"name": "set_step_prompt", "arguments": map[string]any{
		"run_id": "run-a", "session_id": "conv-9", "prompt": "ask ada@example.com for st_live_7f3a91c0example",
	}})
	if setA.IsError || strings.Contains(string(setA.Structured), "ada@") || strings.Contains(string(setA.Structured), "st_live") || !strings.Contains(string(setA.Structured), "[redacted]") {
		t.Fatalf("set a %s", setA.Structured)
	}
	setB := rpc(t, ts.URL+"/mcp", both, "tools/call", map[string]any{"name": "set_step_prompt", "arguments": map[string]any{
		"run_id": "run-b", "session_id": "conv-9", "prompt": "second prompt",
	}})
	if setB.IsError || !strings.Contains(string(setB.Structured), `"previous_step_id":"run-a"`) {
		t.Fatalf("set b %s", setB.Structured)
	}
	step := rpc(t, ts.URL+"/mcp", both, "tools/call", map[string]any{"name": "get_step", "arguments": map[string]any{"id": "run-b"}})
	structured := string(step.Structured)
	if step.IsError || !strings.Contains(structured, `"previous_step_id":"run-a"`) || !strings.Contains(structured, `"session_id":"conv-9"`) || !strings.Contains(structured, "second prompt") {
		t.Fatalf("get_step %s", structured)
	}
	listed := rpc(t, ts.URL+"/mcp", both, "tools/call", map[string]any{"name": "list_steps", "arguments": map[string]any{"session_id": "conv-9"}})
	listBody := string(listed.Structured)
	if listed.IsError || !strings.Contains(listBody, "run-a") || !strings.Contains(listBody, "run-b") || !strings.Contains(listBody, "[redacted]") {
		t.Fatalf("list %s", listBody)
	}
	found := rpc(t, ts.URL+"/mcp", both, "tools/call", map[string]any{"name": "search_steps", "arguments": map[string]any{"query": "second prompt"}})
	if found.IsError || !strings.Contains(string(found.Structured), "run-b") {
		t.Fatalf("search %s", found.Structured)
	}
}

func TestOrgKeySeesChainWithoutEmail(t *testing.T) {
	db, err := tenant.Open("sqlite", t.TempDir()+"/meta.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ctx := context.Background()
	if err := db.EnsureSeed(ctx, "konrad@23step.com", nil); err != nil {
		t.Fatal(err)
	}
	owner, err := db.PrincipalForEmail(ctx, "konrad@23step.com")
	if err != nil {
		t.Fatal(err)
	}
	other, err := db.EnsureUserOrg(ctx, "other@example.com")
	if err != nil {
		t.Fatal(err)
	}
	plain, info, err := db.CreateKey(ctx, owner, "agent", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.ForgetKeyCreator(ctx, owner.OrgID, info.ID); err != nil {
		t.Fatal(err)
	}
	key, err := db.ResolveKey(ctx, plain)
	if err != nil || key.Email != "" || key.OrgID != owner.OrgID || key.Session {
		t.Fatalf("key principal %+v %v", key, err)
	}
	outPlain, _, err := db.CreateKey(ctx, other, "other", []string{tenant.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	for i, row := range []tenant.RunMeta{
		{ID: "run-one", OwnerEmail: owner.Email, CreatedAt: "2026-06-01T00:00:00Z", Visibility: "private", SessionID: "conv-key", Prompt: "first prompt"},
		{ID: "run-two", OwnerEmail: owner.Email, CreatedAt: "2026-06-01T00:01:00Z", Visibility: "private", SessionID: "conv-key", Prompt: "second prompt"},
		{ID: "run-three", OwnerEmail: owner.Email, CreatedAt: "2026-06-01T00:02:00Z", Visibility: "private", SessionID: "conv-key", Prompt: "third prompt"},
	} {
		if err := db.InsertRun(ctx, key, row); err != nil {
			t.Fatal(i, err)
		}
	}
	mans := map[string]contract.Manifest{}
	for _, id := range []string{"run-one", "run-two", "run-three"} {
		mans[id] = contract.Manifest{RunID: id}
	}
	srv := &Server{DB: db, Frames: memFrames{man: mans}, Plans: billing.DefaultCatalog(""), PublicURL: "https://mcp.23step.com"}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	step := rpc(t, ts.URL+"/mcp", plain, "tools/call", map[string]any{"name": "get_step", "arguments": map[string]any{"id": "run-two"}})
	body := string(step.Structured)
	if step.IsError || !strings.Contains(body, `"previous_step_id":"run-one"`) || !strings.Contains(body, `"next_step_id":"run-three"`) || !strings.Contains(body, "first prompt") || !strings.Contains(body, "second prompt") || !strings.Contains(body, "third prompt") {
		t.Fatalf("same-org key %s", body)
	}
	cross := rpc(t, ts.URL+"/mcp", outPlain, "tools/call", map[string]any{"name": "get_step", "arguments": map[string]any{"id": "run-two"}})
	if !cross.IsError || strings.Contains(string(cross.Structured), "first prompt") || strings.Contains(textOf(cross), "run-one") {
		t.Fatalf("cross-org key %s %s", textOf(cross), cross.Structured)
	}
}
