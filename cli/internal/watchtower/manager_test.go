package watchtower

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/client"
	wt "github.com/23Step/23step/cli/pkg/watchtower"
)

type fakeWatchtowerAPI struct {
	mu            sync.Mutex
	bundle        wt.ConfigBundle
	configErr     error
	configCalls   int
	lastIfNone    string
	createErr     error
	getErr        error
	createdAlerts []client.CreateWatchtowerAlertRequest
	alertSeq      int
	alerts        map[string]wt.AlertRecord
	pollStatuses  []string
	pollIdx       int
	inventory     []wt.InventoryReportItem
}

func newFakeAPI() *fakeWatchtowerAPI {
	return &fakeWatchtowerAPI{
		alerts: make(map[string]wt.AlertRecord),
	}
}

func (f *fakeWatchtowerAPI) GetWatchtowerConfig(_ context.Context, ifNoneMatch string) (wt.ConfigBundle, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.configCalls++
	f.lastIfNone = ifNoneMatch
	if f.configErr != nil {
		return wt.ConfigBundle{}, false, f.configErr
	}
	if ifNoneMatch != "" && ifNoneMatch == f.bundle.ETag {
		return wt.ConfigBundle{}, true, nil
	}
	return f.bundle, false, nil
}

func (f *fakeWatchtowerAPI) PostWatchtowerInventory(_ context.Context, items []wt.InventoryReportItem) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.inventory = append(f.inventory, items...)
	return nil
}

func (f *fakeWatchtowerAPI) CreateWatchtowerAlert(_ context.Context, req client.CreateWatchtowerAlertRequest) (wt.AlertRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.createErr != nil {
		return wt.AlertRecord{}, f.createErr
	}
	f.alertSeq++
	id := "alt_" + string(rune('0'+f.alertSeq))
	status := wt.StatusPending
	if req.Action == wt.ActionDeny {
		status = wt.StatusDenied
	} else if req.Action == wt.ActionAlert {
		status = wt.StatusAlertOnly
	}
	rec := wt.AlertRecord{
		ID:      id,
		RuleID:  req.RuleID,
		Action:  req.Action,
		Status:  status,
		RunID:   req.RunID,
		StepURL: "https://23step.com/s/test-step",
	}
	f.createdAlerts = append(f.createdAlerts, req)
	f.alerts[id] = rec
	return rec, nil
}

func (f *fakeWatchtowerAPI) GetWatchtowerAlert(_ context.Context, id string) (wt.AlertRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.getErr != nil {
		return wt.AlertRecord{}, f.getErr
	}
	rec := f.alerts[id]
	if f.pollIdx < len(f.pollStatuses) {
		rec.Status = f.pollStatuses[f.pollIdx]
		f.pollIdx++
		f.alerts[id] = rec
	}
	return rec, nil
}

func (f *fakeWatchtowerAPI) ResolveWatchtowerAlert(_ context.Context, id, decision string) (wt.AlertRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rec := f.alerts[id]
	rec.Status = decision
	f.alerts[id] = rec
	return rec, nil
}

func TestManagerETagSyncAndCacheFallback(t *testing.T) {
	stateDir := t.TempDir()
	api := newFakeAPI()
	b, err := BuildPresetBundle(wt.PresetBalanced, wt.PresetBalanced)
	if err != nil {
		t.Fatal(err)
	}
	b.Version = 7
	api.bundle = b

	mgr := NewManager(ManagerOptions{
		Client:   api,
		StateDir: stateDir,
		Logger:   func(string, ...any) {},
	})

	// Initial sync downloads bundle and writes 0600 cache.
	got, changed, err := mgr.Sync(context.Background())
	if err != nil || !changed || got.Version != 7 {
		t.Fatalf("first sync: changed=%v version=%d err=%v", changed, got.Version, err)
	}
	cacheFile := filepath.Join(stateDir, "watchtower-config.json")
	fi, err := os.Stat(cacheFile)
	if err != nil {
		t.Fatalf("expected cache file: %v", err)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Fatalf("cache mode = %o, want 0600", fi.Mode().Perm())
	}
	rawCache, err := os.ReadFile(cacheFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawCache), `"mode": "balanced"`) {
		t.Fatalf("expected top-level mode in cached watchtower-config.json, got: %s", rawCache[:min(len(rawCache), 400)])
	}

	// Second sync sends If-None-Match and receives 304 Not Modified.
	_, changed, err = mgr.Sync(context.Background())
	if err != nil || changed {
		t.Fatalf("second sync: expected changed=false err=nil, got changed=%v err=%v", changed, err)
	}
	if api.lastIfNone != b.ETag {
		t.Fatalf("lastIfNone = %q, want %q", api.lastIfNone, b.ETag)
	}

	// New manager started while API is unreachable falls back to disk cache.
	offlineAPI := newFakeAPI()
	offlineAPI.configErr = errors.New("dial tcp: connection refused")
	mgr2 := NewManager(ManagerOptions{
		Client:   offlineAPI,
		StateDir: stateDir,
		Logger:   func(string, ...any) {},
	})
	if st := mgr2.Status(); st.Version != 7 || st.PolicyPreset != wt.PresetBalanced {
		t.Fatalf("expected cached bundle on startup, got %+v", st)
	}
	fb, changed, err := mgr2.Sync(context.Background())
	if err == nil || changed || fb.Version != 7 {
		t.Fatalf("expected error + cached fallback v7, got changed=%v v=%d err=%v", changed, fb.Version, err)
	}

	// Fresh stateDir with unreachable API falls back to DefaultOffBundle.
	mgr3 := NewManager(ManagerOptions{
		Client:   offlineAPI,
		StateDir: t.TempDir(),
		Logger:   func(string, ...any) {},
	})
	fbOff, _, err := mgr3.Sync(context.Background())
	if err == nil || fbOff.PolicyPreset != wt.PresetOff {
		t.Fatalf("expected off fallback, got preset=%q err=%v", fbOff.PolicyPreset, err)
	}
}

func TestManagerAskApprovalOutcomesAndTimeout(t *testing.T) {
	policyYAML := `
version: 1
mode: custom
ask_timeout_seconds: 5
on_timeout: deny
fail_closed: false
rules:
  - id: rule-ask
    name: Confirm push
    enabled: true
    action: ask
    types: [shell_commands]
    pattern: 'git\s+push\s+--force'
    message: Confirm force push
  - id: rule-deny
    name: Block rm
    enabled: true
    action: deny
    types: [shell_commands]
    pattern: 'rm\s+-rf\s+/'
    message: Catastrophic delete
`
	newMgr := func(api *fakeWatchtowerAPI, pol string) *Manager {
		t.Helper()
		m := NewManager(ManagerOptions{
			Client:       api,
			StateDir:     t.TempDir(),
			PollInterval: 10 * time.Millisecond,
			Hostname:     "devbox",
			CurrentRunFn: func() (string, string) { return "run-42", "sess-7" },
			Logger:       func(string, ...any) {},
		})
		if err := m.LoadBundle(wt.ConfigBundle{
			Version:       1,
			PolicyPreset:  wt.PresetCustom,
			PolicyYAML:    pol,
			NetworkPreset: wt.PresetOff,
		}, false); err != nil {
			t.Fatal(err)
		}
		return m
	}

	// Fast allow.
	api := newFakeAPI()
	m := newMgr(api, policyYAML)
	allowOut := m.EvaluateAndEnforce(context.Background(), wt.EvalInput{
		EventType: wt.TypeShellCommands,
		Text:      "git status",
	}, true, true)
	if allowOut.Decision != wt.ActionAllow || len(api.createdAlerts) != 0 {
		t.Fatalf("expected allow with 0 alerts, got %+v (alerts=%d)", allowOut, len(api.createdAlerts))
	}

	// Immediate deny posts alert with backfilled run_id/session_id.
	denyOut := m.EvaluateAndEnforce(context.Background(), wt.EvalInput{
		EventType: wt.TypeShellCommands,
		Text:      "rm -rf /",
	}, true, true)
	if denyOut.Decision != wt.ActionDeny || denyOut.AlertID == "" {
		t.Fatalf("expected deny with alert id, got %+v", denyOut)
	}
	if api.createdAlerts[0].RunID != "run-42" || api.createdAlerts[0].SessionID != "sess-7" {
		t.Fatalf("expected backfilled run/session, got %+v", api.createdAlerts[0])
	}

	// ASK without waiting returns decision="ask" + alert_id.
	noWait := m.EvaluateAndEnforce(context.Background(), wt.EvalInput{
		EventType: wt.TypeShellCommands,
		Text:      "git push --force",
	}, false, true)
	if noWait.Decision != wt.ActionAsk || noWait.AlertID == "" || noWait.Status != wt.StatusPending {
		t.Fatalf("unexpected non-blocking ask: %+v", noWait)
	}

	// ASK approved.
	apiApproved := newFakeAPI()
	apiApproved.pollStatuses = []string{wt.StatusPending, wt.StatusApproved}
	out := newMgr(apiApproved, policyYAML).EvaluateAndEnforce(context.Background(), wt.EvalInput{
		EventType: wt.TypeShellCommands,
		Text:      "git push --force",
	}, true, true)
	if out.Decision != wt.ActionAllow || out.Status != wt.StatusApproved {
		t.Fatalf("expected approved -> allow, got %+v", out)
	}

	// ASK approved_downvoted MUST return decision="allow".
	apiDownvote := newFakeAPI()
	apiDownvote.pollStatuses = []string{wt.StatusApprovedDownvoted}
	out = newMgr(apiDownvote, policyYAML).EvaluateAndEnforce(context.Background(), wt.EvalInput{
		EventType: wt.TypeShellCommands,
		Text:      "git push --force",
	}, true, true)
	if out.Decision != wt.ActionAllow || out.Status != wt.StatusApprovedDownvoted {
		t.Fatalf("expected approved_downvoted -> allow, got %+v", out)
	}

	// ASK denied.
	apiDenied := newFakeAPI()
	apiDenied.pollStatuses = []string{wt.StatusDenied}
	out = newMgr(apiDenied, policyYAML).EvaluateAndEnforce(context.Background(), wt.EvalInput{
		EventType: wt.TypeShellCommands,
		Text:      "git push --force",
	}, true, true)
	if out.Decision != wt.ActionDeny || out.Status != wt.StatusDenied {
		t.Fatalf("expected denied -> deny, got %+v", out)
	}

	// ASK timed_out status from server uses on_timeout (default deny).
	apiTO := newFakeAPI()
	apiTO.pollStatuses = []string{wt.StatusTimedOut}
	out = newMgr(apiTO, policyYAML).EvaluateAndEnforce(context.Background(), wt.EvalInput{
		EventType: wt.TypeShellCommands,
		Text:      "git push --force",
	}, true, true)
	if out.Decision != wt.ActionDeny || out.Status != wt.StatusTimedOut {
		t.Fatalf("expected timed_out -> deny, got %+v", out)
	}

	// Context deadline with on_timeout: allow -> returns allow.
	allowOnTO := strings.Replace(policyYAML, "on_timeout: deny", "on_timeout: allow", 1)
	ctxShort, cancel := context.WithTimeout(context.Background(), 45*time.Millisecond)
	defer cancel()
	out = newMgr(newFakeAPI(), allowOnTO).EvaluateAndEnforce(ctxShort, wt.EvalInput{
		EventType: wt.TypeShellCommands,
		Text:      "git push --force",
	}, true, true)
	if out.Decision != wt.ActionAllow || out.Status != wt.StatusTimedOut {
		t.Fatalf("expected deadline on_timeout=allow -> allow, got %+v", out)
	}

	// API error when fail_closed=false -> fail open ("allow") with warning.
	apiErr := newFakeAPI()
	apiErr.createErr = errors.New("backend 503")
	out = newMgr(apiErr, policyYAML).EvaluateAndEnforce(context.Background(), wt.EvalInput{
		EventType: wt.TypeShellCommands,
		Text:      "git push --force",
	}, true, true)
	if out.Decision != wt.ActionAllow || out.Warning == "" {
		t.Fatalf("expected fail-open allow with warning, got %+v", out)
	}

	// API error when fail_closed=true -> deny with warning.
	failClosedPol := strings.Replace(policyYAML, "fail_closed: false", "fail_closed: true", 1)
	out = newMgr(apiErr, failClosedPol).EvaluateAndEnforce(context.Background(), wt.EvalInput{
		EventType: wt.TypeShellCommands,
		Text:      "git push --force",
	}, true, true)
	if out.Decision != wt.ActionDeny || out.Warning == "" {
		t.Fatalf("expected fail-closed deny with warning, got %+v", out)
	}
}
