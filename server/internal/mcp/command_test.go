package mcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/server/internal/billing"
	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestRecordCommandAuthAttachmentAndRedaction(t *testing.T) {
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
	both, _, err := db.CreateKey(ctx, owner, "agent", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	readOnly, _, err := db.CreateKey(ctx, owner, "read", []string{tenant.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	outsider, _, err := db.CreateKey(ctx, other, "other", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	key, err := db.ResolveKey(ctx, both)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.InsertRun(ctx, key, tenant.RunMeta{
		ID: "run-live", Name: "live", CreatedAt: "2026-05-01T00:00:00Z", Visibility: "private", Source: "daemon",
	}); err != nil {
		t.Fatal(err)
	}
	srv := &Server{DB: db, Frames: memFrames{man: map[string]contract.Manifest{
		"run-live": {RunID: "run-live"},
	}}, Plans: billing.DefaultCatalog(""), PublicURL: "https://mcp.23step.com"}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	none := call(t, ts.URL+"/mcp", "", "tools/call", map[string]any{"name": "record_command", "arguments": map[string]any{"command": "ls"}})
	if none.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no key %d", none.StatusCode)
	}
	read := rpc(t, ts.URL+"/mcp", readOnly, "tools/call", map[string]any{"name": "record_command", "arguments": map[string]any{"command": "ls"}})
	if !read.IsError || !strings.Contains(textOf(read), "runs:write") {
		t.Fatalf("read key %+v", textOf(read))
	}
	wrong := rpc(t, ts.URL+"/mcp", outsider, "tools/call", map[string]any{"name": "record_command", "arguments": map[string]any{"command": "ls", "run_id": "run-live"}})
	if !wrong.IsError || !strings.Contains(textOf(wrong), "not found") {
		t.Fatalf("wrong org %+v", textOf(wrong))
	}
	missing := rpc(t, ts.URL+"/mcp", outsider, "tools/call", map[string]any{"name": "record_command", "arguments": map[string]any{"command": "ls"}})
	if !missing.IsError || !strings.Contains(textOf(missing), "no active run") {
		t.Fatalf("outsider active %+v", textOf(missing))
	}
	got := rpc(t, ts.URL+"/mcp", both, "tools/call", map[string]any{"name": "record_command", "arguments": map[string]any{
		"command":   `curl -H "Authorization: Bearer st_live_7f3a91c0example" https://api.example`,
		"cwd":       "/work",
		"shell":     "bash",
		"exit_code": 0,
	}})
	if got.IsError || !strings.Contains(textOf(got), "[redacted]") || strings.Contains(textOf(got), "st_live") {
		t.Fatalf("recorded %s", textOf(got))
	}
	cmds, err := db.ListCommands(ctx, key.OrgID, "run-live")
	if err != nil || len(cmds) != 1 || !cmds[0].Redacted || cmds[0].Cwd != "/work" {
		t.Fatalf("stored %+v %v", cmds, err)
	}
	frame := rpc(t, ts.URL+"/mcp", both, "tools/call", map[string]any{"name": "get_frame", "arguments": map[string]any{"id": "run-live", "seq": cmds[0].Seq, "kind": "command"}})
	if frame.IsError || !strings.Contains(textOf(frame), "[redacted]") {
		t.Fatalf("get_frame command %s", textOf(frame))
	}
	step := rpc(t, ts.URL+"/mcp", both, "tools/call", map[string]any{"name": "get_step", "arguments": map[string]any{"id": "run-live"}})
	if step.IsError || !strings.Contains(textOf(step), "[redacted]") {
		t.Fatalf("get_step %s", textOf(step))
	}
}

func TestMCPHostnameCaptureAndDisplay(t *testing.T) {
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
	nowTS := time.Now().UTC().Format(time.RFC3339)
	if err := db.InsertRun(ctx, key, tenant.RunMeta{
		ID: "run-host", OwnerEmail: key.Email, Name: "host-test", CreatedAt: nowTS, Visibility: "private", Source: "daemon",
	}); err != nil {
		t.Fatal(err)
	}
	srv := &Server{
		DB: db,
		Frames: memFrames{man: map[string]contract.Manifest{
			"run-host": {
				RunID:    "run-host",
				Hostname: "mcp-devbox.local",
				Frames: []contract.StoredFrame{{
					Frame: contract.Frame{
						Seq:         1,
						Trigger:     contract.TriggerClick,
						Ts:          "2026-05-02T00:00:02Z",
						App:         "Chrome",
						WindowTitle: "Dashboard",
						Hostname:    "mcp-devbox.local",
					},
				}},
			},
		}},
		Plans:     billing.DefaultCatalog(""),
		PublicURL: "https://mcp.23step.com",
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	setPromptRaw := call(t, ts.URL+"/mcp", both, "tools/call", map[string]any{
		"name": "set_step_prompt",
		"arguments": map[string]any{
			"id":       "run-host",
			"prompt":   "Inspect host telemetry",
			"hostname": "  mcp-devbox.local. ",
		},
	})
	if setPromptRaw.StatusCode != http.StatusOK || !strings.Contains(string(setPromptRaw.Body), `"hostname":"mcp-devbox.local"`) {
		t.Fatalf("set_step_prompt hostname missing: %s", setPromptRaw.Body)
	}

	recCmdRaw := call(t, ts.URL+"/mcp", both, "tools/call", map[string]any{
		"name": "record_command",
		"arguments": map[string]any{
			"run_id":    "run-host",
			"command":   "hostname -f",
			"hostname":  "mcp-cmd-runner.local.",
			"exit_code": 0,
		},
	})
	if recCmdRaw.StatusCode != http.StatusOK || !strings.Contains(string(recCmdRaw.Body), `"hostname":"mcp-cmd-runner.local"`) {
		t.Fatalf("record_command hostname missing: %s", recCmdRaw.Body)
	}

	summary := rpc(t, ts.URL+"/mcp", both, "tools/call", map[string]any{
		"name":      "get_step_summary",
		"arguments": map[string]any{"id": "run-host"},
	})
	if summary.IsError || !strings.Contains(textOf(summary), "host: mcp-devbox.local") {
		t.Fatalf("get_step_summary hostname missing: %s", textOf(summary))
	}

	moment := rpc(t, ts.URL+"/mcp", both, "tools/call", map[string]any{
		"name":      "inspect_moment",
		"arguments": map[string]any{"id": "run-host", "moment": 1},
	})
	if moment.IsError || !strings.Contains(textOf(moment), "mcp-devbox.local") {
		t.Fatalf("inspect_moment hostname missing: %s", textOf(moment))
	}

	listRaw := call(t, ts.URL+"/mcp", both, "tools/call", map[string]any{
		"name":      "list_steps",
		"arguments": map[string]any{"query": "mcp-devbox"},
	})
	if listRaw.StatusCode != http.StatusOK || !strings.Contains(string(listRaw.Body), `"hostname":"mcp-devbox.local"`) {
		t.Fatalf("list_steps hostname missing: %s", listRaw.Body)
	}

	fullRaw := call(t, ts.URL+"/mcp", both, "tools/call", map[string]any{
		"name":      "get_step",
		"arguments": map[string]any{"id": "run-host"},
	})
	if fullRaw.StatusCode != http.StatusOK || !strings.Contains(string(fullRaw.Body), `"hostname":"mcp-devbox.local"`) || !strings.Contains(string(fullRaw.Body), `"hostname":"mcp-cmd-runner.local"`) {
		t.Fatalf("get_step hostnames missing: %s", fullRaw.Body)
	}
}
