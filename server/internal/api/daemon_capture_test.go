package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestDaemonPromptTitleAndGrokSession(t *testing.T) {
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(), OwnerEmail: testOwner,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })
	ctx := context.Background()
	owner, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}

	res := postJSON(t, ts, http.MethodPost, "/runs", `{"screen_w":1920,"screen_h":1200,"scale":1,"prompt":"Send the notes to myself\nkeep going","session_id":"grok-agent-conv42"}`, testToken)
	raw := readBody(t, res)
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("create %d %s", res.StatusCode, raw)
	}
	var created contract.CreateRunResponse
	if err := json.Unmarshal([]byte(raw), &created); err != nil {
		t.Fatal(err)
	}
	stored, err := srv.accounts.GetRun(ctx, owner, created.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Name != "Send the notes to myself" {
		t.Fatalf("name = %q", stored.Name)
	}
	if stored.SessionID != "grok-agent-conv42" {
		t.Fatalf("session = %q", stored.SessionID)
	}
	run, err := srv.store.GetRun(ctx, created.RunID)
	if err != nil || run.RunName != "Send the notes to myself" {
		t.Fatalf("run.json name %+v %v", run, err)
	}

	named := postJSON(t, ts, http.MethodPost, "/runs", `{"screen_w":1920,"screen_h":1200,"scale":1,"run_name":"Custom label","prompt":"ignored title","session_id":"grok-agent-conv42"}`, testToken)
	namedRaw := readBody(t, named)
	if named.StatusCode != http.StatusCreated {
		t.Fatalf("named %d %s", named.StatusCode, namedRaw)
	}
	var second contract.CreateRunResponse
	if err := json.Unmarshal([]byte(namedRaw), &second); err != nil {
		t.Fatal(err)
	}
	got, err := srv.accounts.GetRun(ctx, owner, second.RunID)
	if err != nil || got.Name != "Custom label" || got.SessionID != "grok-agent-conv42" || got.PreviousRunID != created.RunID {
		t.Fatalf("second run %+v %v", got, err)
	}
}

func TestDaemonOnlyAutoFinalizeIsInactiveTimeout(t *testing.T) {
	man := contract.Manifest{Frames: []contract.StoredFrame{{
		Frame: contract.Frame{Seq: 1, Trigger: contract.TriggerTimer},
	}}}
	outcome, status, reason := inferAutoFinalizeOutcome(tenant.RunMeta{}, man, nil, "INACTIVE_TIMEOUT", "Inactive timeout")
	if outcome != contract.StepStatusInactive || status != "INACTIVE_TIMEOUT" || reason != "Inactive timeout" {
		t.Fatalf("daemon-only outcome=%q status=%q reason=%q", outcome, status, reason)
	}
	killed, _, _ := inferAutoFinalizeOutcome(tenant.RunMeta{Killed: true}, man, nil, "INACTIVE_TIMEOUT", "Inactive timeout")
	if killed != contract.StepStatusStoppedByUser {
		t.Fatalf("killed daemon outcome=%q", killed)
	}
	outcome, _, _ = inferAutoFinalizeOutcome(tenant.RunMeta{}, man, []tenant.TraceEvent{{
		Kind: "tool_call", Text: "still working",
	}}, "INACTIVE_TIMEOUT", "Inactive timeout")
	if outcome != contract.StepStatusStoppedByUser {
		t.Fatalf("hook run outcome=%q", outcome)
	}
	outcome, _, _ = inferAutoFinalizeOutcome(tenant.RunMeta{}, contract.Manifest{}, nil, "INACTIVE_TIMEOUT", "Inactive timeout")
	if outcome != contract.StepStatusStoppedByUser {
		t.Fatalf("empty run outcome=%q", outcome)
	}
}

func TestFinalizedRunRejectsLaterFrames(t *testing.T) {
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(), OwnerEmail: testOwner,
		StaleRunTimeout: 30 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })
	ctx := context.Background()

	res := postJSON(t, ts, http.MethodPost, "/runs", `{"screen_w":800,"screen_h":600,"scale":1,"prompt":"watch the desktop","session_id":"grok-agent-conv9"}`, testToken)
	raw := readBody(t, res)
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("create %d %s", res.StatusCode, raw)
	}
	var created contract.CreateRunResponse
	if err := json.Unmarshal([]byte(raw), &created); err != nil {
		t.Fatal(err)
	}
	frame := `{"seq":1,"trigger":"timer","ts":"2026-11-20T18:10:01Z","x":0,"y":0}`
	up := postJSON(t, ts, http.MethodPost, "/runs/"+created.RunID+"/frames", frame, testToken)
	if up.StatusCode/100 != 2 {
		t.Fatalf("frame %d %s", up.StatusCode, readBody(t, up))
	}
	beat := postJSON(t, ts, http.MethodPost, "/runs/"+created.RunID+"/heartbeat", `{}`, testToken)
	if beat.StatusCode != http.StatusOK {
		t.Fatalf("heartbeat %d %s", beat.StatusCode, readBody(t, beat))
	}
	fin := postJSON(t, ts, http.MethodPost, "/runs/"+created.RunID+"/finalize", `{"outcome":"completed"}`, testToken)
	if fin.StatusCode/100 != 2 {
		t.Fatalf("finalize %d %s", fin.StatusCode, readBody(t, fin))
	}
	again := postJSON(t, ts, http.MethodPost, "/runs/"+created.RunID+"/frames", `{"seq":2,"trigger":"click","ts":"2026-11-20T18:10:02Z","x":1,"y":1,"button":1}`, testToken)
	if again.StatusCode != http.StatusConflict {
		t.Fatalf("frame after finalize %d %s", again.StatusCode, readBody(t, again))
	}
	late := postJSON(t, ts, http.MethodPost, "/runs/"+created.RunID+"/heartbeat", `{}`, testToken)
	if late.StatusCode != http.StatusConflict {
		t.Fatalf("heartbeat after finalize %d %s", late.StatusCode, readBody(t, late))
	}

	owner, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().UTC().Add(-2 * time.Hour)
	const idleID = "11111111-2222-4333-8444-5555555555aa"
	if err := srv.store.CreateRun(ctx, contract.Run{
		RunID: idleID, RunName: "idle daemon", OrgID: owner.OrgID, Scale: 1,
		CreatedAt: old.Format(time.RFC3339Nano), Source: "daemon",
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertRun(ctx, owner, tenant.RunMeta{
		ID: idleID, OwnerEmail: testOwner, Name: "idle daemon", Source: "daemon",
		Visibility: "private", CreatedAt: old.Format(time.RFC3339Nano),
	}); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]string{"at": time.Now().UTC().Format(time.RFC3339Nano)})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.store.PutBytes(ctx, contract.HeartbeatKey(idleID), body); err != nil {
		t.Fatal(err)
	}
	meta, err := srv.accounts.GetRun(ctx, owner, idleID)
	if err != nil {
		t.Fatal(err)
	}
	if _, reaped := srv.reapCandidateRun(ctx, meta, time.Now().UTC()); reaped {
		t.Fatal("a fresh heartbeat was reaped")
	}
}
