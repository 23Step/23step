package reconcile_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/23Step/23step/server/internal/api"
	"github.com/23Step/23step/cli/pkg/client"
	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/cli/pkg/reconcile"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestGrokReconcileDedupesOTelReplyAndRepairsMisfiledRun(t *testing.T) {
	ctx := context.Background()
	localStoreDir := t.TempDir()
	srv, err := api.New(api.Config{
		Token:           recTestToken,
		MediaKey:        recTestMediaKey,
		Storage:         "local",
		LocalDir:        localStoreDir,
		OwnerEmail:      recTestOwner,
		SessionSecret:   "reconcile-session-secret-0123456789",
		StaleRunTimeout: -1,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	accountsDB, err := tenant.Open("sqlite", filepath.Join(localStoreDir, "meta.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = accountsDB.Close() })
	pAdmin := tenant.Principal{
		UserID:  "owner",
		OrgID:   tenant.SeedOrgID,
		Email:   recTestOwner,
		Session: true,
		Scopes:  map[string]bool{tenant.ScopeRead: true, tenant.ScopeWrite: true},
	}
	writeKey, _, err := accountsDB.CreateKey(ctx, pAdmin, "grok-reconcile", []string{tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	cl := client.New(ts.URL, writeKey)

	t.Run("otel reply is not stored twice", func(t *testing.T) {
		conv := "dedupe-conv"
		sessID := "grok-agent-" + conv
		prompt := "Check the deploy"
		reply := "The tree is clean."
		created, err := cl.CreateRun(ctx, contract.CreateRunRequest{
			RunName: "otel", ScreenW: 1, ScreenH: 1, Scale: 1, Source: "otel",
			Prompt: prompt, SessionID: sessID, ConversationID: conv, Hostname: "grok-box",
		})
		if err != nil {
			t.Fatal(err)
		}
		tsReply := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano)
		if err := accountsDB.InsertTraceEvents(ctx, pAdmin, []tenant.TraceEvent{{
			ID: "te-dedupe-reply", OrgID: pAdmin.OrgID, RunID: created.RunID,
			Kind: "assistant_response", Ts: tsReply, TsUnix: time.Now().Add(-time.Minute).UnixNano(),
			Text: reply, Harness: "grok-bot",
		}}); err != nil {
			t.Fatal(err)
		}
		dir := writeGrokConversation(t, conv, prompt, []map[string]any{
			{"id": "r", "kind": "message", "seq": 2, "timestampMs": time.Now().Add(-time.Minute).UnixMilli(),
				"role": "assistant", "content": reply},
		})
		if _, err := reconcile.RunOnce(ctx, grokOpt(ts.URL, writeKey, dir)); err != nil {
			t.Fatal(err)
		}
		runs, err := accountsDB.RunsForSessionOrConv(ctx, pAdmin.OrgID, recTestOwner, sessID, conv)
		if err != nil {
			t.Fatal(err)
		}
		if len(runs) != 1 || runs[0].ID != created.RunID {
			t.Fatalf("runs = %+v", runs)
		}
		events, err := accountsDB.ListTraceEvents(ctx, pAdmin.OrgID, created.RunID)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, ev := range events {
			if ev.Kind == "assistant_response" && ev.Text == reply {
				n++
			}
		}
		if n != 1 {
			t.Fatalf("assistant_response %q stored %d times: %+v", reply, n, events)
		}
	})

	t.Run("misfiled agent run is folded once", func(t *testing.T) {
		conv := "repair-conv"
		sessID := "grok-agent-" + conv
		prompt := "Fix the flaky checkout test"
		reply := "The suite is green now."
		promptRun, err := cl.CreateRun(ctx, contract.CreateRunRequest{
			RunName: "prompt", ScreenW: 1, ScreenH: 1, Scale: 1, Source: "otel",
			Prompt: prompt, SessionID: sessID, ConversationID: conv, Hostname: "grok-box",
		})
		if err != nil {
			t.Fatal(err)
		}
		misfiled, err := cl.CreateRun(ctx, contract.CreateRunRequest{
			RunName: "misfiled", ScreenW: 1, ScreenH: 1, Scale: 1, Source: "otel",
			Prompt: reply, SessionID: sessID, ConversationID: conv, Hostname: "grok-box",
		})
		if err != nil {
			t.Fatal(err)
		}
		dir := writeGrokConversation(t, conv, prompt, []map[string]any{
			{"id": "t0s0", "kind": "send-message", "seq": 2, "timestampMs": time.Now().Add(-90 * time.Second).UnixMilli(),
				"requestId": "req-" + conv, "message": map[string]any{"type": "text", "content": "Looking at the spec."}},
			{"id": "t0s1", "kind": "send-message", "seq": 3, "timestampMs": time.Now().Add(-80 * time.Second).UnixMilli(),
				"requestId": "req-followup", "message": map[string]any{"type": "text", "content": reply}},
		})
		opt := grokOpt(ts.URL, writeKey, dir)
		if _, err := reconcile.RunOnce(ctx, opt); err != nil {
			t.Fatal(err)
		}
		runs, err := accountsDB.RunsForSessionOrConv(ctx, pAdmin.OrgID, recTestOwner, sessID, conv)
		if err != nil {
			t.Fatal(err)
		}
		if len(runs) != 1 || runs[0].ID != promptRun.RunID {
			t.Fatalf("after repair runs = %+v, misfiled %s", runs, misfiled.RunID)
		}
		events, err := accountsDB.ListTraceEvents(ctx, pAdmin.OrgID, promptRun.RunID)
		if err != nil {
			t.Fatal(err)
		}
		var replies []string
		for _, ev := range events {
			if ev.Kind == "assistant_response" {
				replies = append(replies, ev.Text)
			}
		}
		if len(replies) != 2 || replies[0] == replies[1] {
			t.Fatalf("folded replies = %#v", replies)
		}
		opt.StateDir = t.TempDir()
		stats, err := reconcile.RunOnce(ctx, opt)
		if err != nil {
			t.Fatal(err)
		}
		if stats.RunsCreated != 0 || stats.StepsInserted != 0 {
			t.Fatalf("second reconcile was not idempotent: %+v", stats)
		}
		again, err := accountsDB.RunsForSessionOrConv(ctx, pAdmin.OrgID, recTestOwner, sessID, conv)
		if err != nil {
			t.Fatal(err)
		}
		if len(again) != 1 {
			t.Fatalf("runs after second pass = %+v", again)
		}
		events, err = accountsDB.ListTraceEvents(ctx, pAdmin.OrgID, promptRun.RunID)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, ev := range events {
			if ev.Kind == "assistant_response" {
				n++
			}
		}
		if n != 2 {
			t.Fatalf("second pass duplicated replies: %+v", events)
		}
	})
}

func grokOpt(apiURL, token, dir string) reconcile.Options {
	return reconcile.Options{
		API:        apiURL,
		Token:      token,
		Hostname:   "grok-box",
		StateDir:   dir + "-state",
		Lookback:   30 * time.Minute,
		Hermetic:   true,
		GrokBotDir: dir,
	}
}

func writeGrokConversation(t *testing.T, conv, prompt string, rest []map[string]any) string {
	t.Helper()
	dir := t.TempDir()
	entries := []map[string]any{{
		"id": "t0u", "kind": "message", "role": "user", "seq": 1,
		"timestampMs": time.Now().Add(-2 * time.Minute).UnixMilli(),
		"clientNonce": "nonce-" + conv,
		"requestId":   "req-" + conv,
		"content":     prompt,
	}}
	entries = append(entries, rest...)
	blob := map[string]any{"schemaVersion": 1, "value": map[string]any{"entries": entries}}
	raw, err := json.Marshal(blob)
	if err != nil {
		t.Fatal(err)
	}
	name := grokBlobFilename("sand.client.slice.account.acct1.transcript.replicas." + conv)
	if err := os.WriteFile(filepath.Join(dir, name), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}
