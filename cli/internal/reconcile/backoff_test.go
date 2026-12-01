package reconcile_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step-client/cli/internal/api"
	"github.com/23Step/23step-client/cli/internal/client"
	"github.com/23Step/23step-client/cli/internal/contract"
	"github.com/23Step/23step-client/cli/internal/reconcile"
	"github.com/23Step/23step-client/cli/internal/tenant"
)

func TestNextIdleIntervalBackoffCurve(t *testing.T) {
	base := 15 * time.Second
	maxInt := 2 * time.Minute

	cur := base
	wantIdle := []time.Duration{30 * time.Second, 60 * time.Second, 120 * time.Second, 120 * time.Second}
	for i, want := range wantIdle {
		cur = reconcile.NextIdleInterval(cur, base, maxInt, false)
		if cur != want {
			t.Fatalf("idle step %d: got %v, want %v", i, cur, want)
		}
	}
	// Any activity snaps immediately back to base.
	if got := reconcile.NextIdleInterval(cur, base, maxInt, true); got != base {
		t.Fatalf("active reset: got %v, want %v", got, base)
	}
}

func TestReconcileSkipsUnchangedOpenSessionUntilIdleOrRefresh(t *testing.T) {
	ctx := context.Background()
	srvDir := t.TempDir()
	srv, err := api.New(api.Config{
		Token:           recTestToken,
		MediaKey:        recTestMediaKey,
		Storage:         "local",
		LocalDir:        srvDir,
		OwnerEmail:      recTestOwner,
		SessionSecret:   "reconcile-backoff-secret-0123456789",
		StaleRunTimeout: -1,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	accountsDB, err := tenant.Open("sqlite", filepath.Join(srvDir, "meta.db"))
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
	writeKey, _, err := accountsDB.CreateKey(ctx, pAdmin, "backoff-rec-key", []string{tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	cl := client.New(ts.URL, writeKey)

	cid := "cursor-open-skip-1"
	sessID := "cursor-agent-" + cid
	created, err := cl.CreateRun(ctx, contract.CreateRunRequest{
		Hostname:  recTestHost,
		ScreenW:   1280,
		ScreenH:   720,
		Scale:     1,
		Prompt:    "Long running active session",
		SessionID: sessID,
		Source:    "otel",
	})
	if err != nil {
		t.Fatal(err)
	}

	projectsDir := t.TempDir()
	tpDir := filepath.Join(projectsDir, "proj-1", "agent-transcripts", cid)
	if err := os.MkdirAll(tpDir, 0o755); err != nil {
		t.Fatal(err)
	}
	tpPath := filepath.Join(tpDir, cid+".jsonl")
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	jsonl := strings.Join([]string{
		`{"role":"user","timestamp":"` + nowStr + `","message":{"content":[{"type":"text","text":"<user_query>\nLong running active session\n</user_query>"}]}}`,
		`{"role":"assistant","timestamp":"` + nowStr + `","message":{"content":[{"type":"tool_use","id":"tu_1","name":"Shell","input":{"command":"sleep 10"}}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(tpPath, []byte(jsonl), 0o644); err != nil {
		t.Fatal(err)
	}

	hookTmp := t.TempDir()
	convFile := filepath.Join(hookTmp, "s23-"+strconv.Itoa(os.Getuid())+"-conv-open1.json")
	writeConv := func(finalized bool, pid int) {
		doc, _ := json.Marshal(map[string]any{
			"run_id":          created.RunID,
			"session_id":      sessID,
			"conversation_id": cid,
			"finalized":       finalized,
			"harness_pid":     pid,
		})
		if err := os.WriteFile(convFile, doc, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeConv(false, os.Getpid())

	opt := reconcile.Options{
		API:                  ts.URL,
		Token:                writeKey,
		Hostname:             recTestHost,
		StateDir:             t.TempDir(),
		Lookback:             15 * time.Minute,
		OpenRefreshInterval:  2 * time.Minute,
		Hermetic:             true,
		CursorTranscriptsDir: projectsDir,
		HookTempDir:          hookTmp,
	}

	// Pass 1: new open session is sent once.
	st1, err := reconcile.RunOnce(ctx, opt)
	if err != nil {
		t.Fatalf("pass 1: %v", err)
	}
	if st1.OpenServerRuns != 1 || st1.SessionsSent != 1 {
		t.Fatalf("pass 1 stats = %+v, want OpenServerRuns=1 SessionsSent=1", st1)
	}

	// Pass 2: exact same open session with zero local changes must NOT be re-posted!
	st2, err := reconcile.RunOnce(ctx, opt)
	if err != nil {
		t.Fatalf("pass 2: %v", err)
	}
	if st2.OpenServerRuns != 1 || st2.SessionsSent != 0 {
		t.Fatalf("pass 2 re-sent unchanged open session: %+v, want SessionsSent=0", st2)
	}

	// Pass 3: when local session finishes (turn_ended + hook finalized), reconciler
	// immediately detects the change and finalizes the open server run!
	if err := os.WriteFile(tpPath, []byte(jsonl+`{"role":"assistant","timestamp":"`+nowStr+`","message":{"content":[{"type":"text","text":"All done."}]}}`+"\n"+`{"type":"turn_ended","status":"success"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeConv(true, os.Getpid())

	st3, err := reconcile.RunOnce(ctx, opt)
	if err != nil {
		t.Fatalf("pass 3: %v", err)
	}
	if st3.SessionsSent != 1 || st3.RunsFinalized != 1 {
		t.Fatalf("pass 3 stats = %+v, want SessionsSent=1 RunsFinalized=1", st3)
	}
}
