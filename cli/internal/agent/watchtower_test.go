package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	wtinternal "github.com/23Step/23step/cli/internal/watchtower"
	"github.com/23Step/23step/cli/pkg/client"
	wt "github.com/23Step/23step/cli/pkg/watchtower"
)

func TestDaemonSocketWatchtowerActionsAndBackwardsCompat(t *testing.T) {
	var invCount atomic.Int32
	polYAML := `
version: 1
mode: custom
ask_timeout_seconds: 10
on_timeout: deny
rules:
  - id: wt-deny-rm
    name: Deny rm -rf
    enabled: true
    action: deny
    types: [shell_commands]
    pattern: 'rm\s+-rf\s+/'
    message: Blocked rm -rf
  - id: wt-ask-push
    name: Ask force push
    enabled: true
    action: ask
    types: [shell_commands]
    pattern: 'git\s+push\s+--force'
    message: Confirm force push
`
	bundle := wt.ConfigBundle{
		Version:       3,
		PolicyPreset:  wt.PresetCustom,
		PolicyYAML:    polYAML,
		NetworkPreset: wt.PresetOff,
	}
	bundle.ETag = wt.ComputeBundleETag(bundle.PolicyPreset, bundle.PolicyYAML, bundle.NetworkPreset, nil)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/watchtower/config":
			if r.Header.Get("If-None-Match") == bundle.ETag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			_ = json.NewEncoder(w).Encode(bundle)
		case r.Method == http.MethodPost && r.URL.Path == "/api/watchtower/alerts":
			var req client.CreateWatchtowerAlertRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			status := wt.StatusPending
			if req.Action == wt.ActionDeny {
				status = wt.StatusDenied
			}
			_ = json.NewEncoder(w).Encode(wt.AlertRecord{
				ID:      "alt_sock_1",
				RuleID:  req.RuleID,
				Action:  req.Action,
				Status:  status,
				StepURL: "https://23step.com/s/sock",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/watchtower/alerts/alt_sock_1":
			_ = json.NewEncoder(w).Encode(wt.AlertRecord{
				ID:      "alt_sock_1",
				Status:  wt.StatusApprovedDownvoted,
				StepURL: "https://23step.com/s/sock",
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/watchtower/inventory":
			var body struct {
				Items []wt.InventoryReportItem `json:"items"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			invCount.Add(int32(len(body.Items)))
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	stateDir, err := os.MkdirTemp(socketFallbackDir(), "s23wt-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(stateDir) })

	cl := client.New(ts.URL, "tok")
	mgr := wtinternal.NewManager(wtinternal.ManagerOptions{
		Client:       cl,
		StateDir:     stateDir,
		PollInterval: 10 * time.Millisecond,
		Logger:       func(string, ...any) {},
	})

	q := NewNoteQueue(time.Second)
	ln, err := ListenNotes(stateDir, q)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ln.SetWatchtower(mgr)

	// 1. watchtower_sync fetches version 3.
	syncResp, err := WatchtowerSync(stateDir)
	if err != nil || !syncResp.OK || syncResp.Version != 3 || !syncResp.Changed {
		t.Fatalf("WatchtowerSync: %+v err=%v", syncResp, err)
	}

	// 2. watchtower_status reports synced version and rules.
	st, err := WatchtowerStatus(stateDir)
	if err != nil || st.Version != 3 || st.PolicyRules != 2 || st.PolicyPreset != wt.PresetCustom {
		t.Fatalf("WatchtowerStatus: %+v err=%v", st, err)
	}

	// 3. watchtower_eval: allow, deny, and ask (approved_downvoted -> allow).
	allowOut, err := WatchtowerEval(stateDir, wt.EvalInput{
		EventType: wt.TypeShellCommands,
		Text:      "ls -la",
	}, true, true)
	if err != nil || allowOut.Decision != wt.ActionAllow {
		t.Fatalf("eval allow: %+v err=%v", allowOut, err)
	}

	denyOut, err := WatchtowerEval(stateDir, wt.EvalInput{
		EventType: wt.TypeShellCommands,
		Text:      "rm -rf /",
	}, true, true)
	if err != nil || denyOut.Decision != wt.ActionDeny || denyOut.Match.RuleID != "wt-deny-rm" || denyOut.AlertID != "alt_sock_1" {
		t.Fatalf("eval deny: %+v err=%v", denyOut, err)
	}

	askOut, err := WatchtowerEval(stateDir, wt.EvalInput{
		EventType: wt.TypeShellCommands,
		Text:      "git push --force",
	}, true, true)
	if err != nil || askOut.Decision != wt.ActionAllow || askOut.Status != wt.StatusApprovedDownvoted {
		t.Fatalf("eval ask approved_downvoted: %+v err=%v", askOut, err)
	}

	// 4. watchtower_inventory forwards items.
	if err := WatchtowerReportInventory(stateDir, []wt.InventoryReportItem{
		{Kind: wt.InvMCPServer, Name: "github"},
	}); err != nil || invCount.Load() != 1 {
		t.Fatalf("WatchtowerReportInventory: count=%d err=%v", invCount.Load(), err)
	}

	// 5. Existing note action stays 100% backwards-compatible.
	if err := SendNote(stateDir, "still works"); err != nil {
		t.Fatalf("SendNote: %v", err)
	}
	if got := q.Take(); got != "still works" {
		t.Fatalf("note queue = %q", got)
	}
}

func TestWatchtowerProxyControllerLifecycle(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	mgr := wtinternal.NewManager(wtinternal.ManagerOptions{
		StateDir: t.TempDir(),
		Logger:   func(string, ...any) {},
	})
	pc := &watchtowerProxyController{
		parentCtx: ctx,
		mgr:       mgr,
		stateDir:  mgr.StateDir(),
	}
	defer pc.stop()
	mgr.SetProxyStatusFn(pc.status)

	// Disabled initially.
	pc.reconcile()
	if running, _ := pc.status(); running {
		t.Fatal("proxy should not start in off mode")
	}

	// Enable domains.yaml on ephemeral loopback port -> starts automatically.
	if err := mgr.LoadBundle(wt.ConfigBundle{
		Version:       2,
		PolicyPreset:  wt.PresetOff,
		NetworkPreset: wt.PresetCustom,
		NetworkFiles: []wt.NetworkFileDoc{{
			Name:    wt.NetworkFileDomains,
			Kind:    "domains",
			Content: "version: 1\nenabled: true\nlisten: 127.0.0.1:0\ndefault_action: allow\nrules: []\n",
		}},
	}, false); err != nil {
		t.Fatal(err)
	}
	pc.reconcile()
	running, addr := pc.status()
	if !running || addr == "" {
		t.Fatalf("expected proxy running on ephemeral addr, got running=%v addr=%q", running, addr)
	}

	// Switching back to off stops proxy cleanly.
	if err := mgr.LoadBundle(wt.DefaultOffBundle(""), false); err != nil {
		t.Fatal(err)
	}
	pc.reconcile()
	if running, _ := pc.status(); running {
		t.Fatal("expected proxy stopped when domains.yaml disabled")
	}
}

func TestStartWatchtowerSyncsSynchronouslyOnLoopbackWithoutToken(t *testing.T) {
	strictPol, _ := wt.PolicyPresetYAML(wt.PresetStrict)
	strictNet, _ := wt.NetworkPresetFiles(wt.PresetStrict)
	bundle := wt.ConfigBundle{
		Version:       9,
		PolicyPreset:  wt.PresetStrict,
		PolicyYAML:    strictPol,
		NetworkPreset: wt.PresetStrict,
		NetworkFiles:  strictNet,
	}
	bundle.ETag = wt.ComputeBundleETag(bundle.PolicyPreset, bundle.PolicyYAML, bundle.NetworkPreset, bundle.NetworkFiles)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/watchtower/config" {
			_ = json.NewEncoder(w).Encode(bundle)
			return
		}
		http.NotFound(w, r)
	}))
	defer ts.Close()

	t.Setenv("STEP23_DISABLE_PROXY", "1")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cl := client.New(ts.URL, "")
	mgr, stopWT := startWatchtower(ctx, cl, Options{
		API:      ts.URL,
		StateDir: t.TempDir(),
	}, "test-host", func() (string, string) { return "", "" })
	defer stopWT()

	// Immediately after startWatchtower returns (zero sleep), strict domains.yaml must be compiled.
	st := mgr.Status()
	if st.Version != 9 || st.NetworkPreset != wt.PresetStrict || !st.DomainsEnabled {
		t.Fatalf("expected synchronously synced strict config on loopback, got %+v", st)
	}
	out := mgr.EvaluateAndEnforce(ctx, wt.EvalInput{
		EventType: wt.TypeToolCalls,
		ToolName:  "webview_browser",
		Text:      `{"script":"await page.goto('https://www.google.com');"}`,
	}, false, false)
	if out.Decision != wt.ActionAsk || out.Match.RuleID != "wt-net-default-domain" {
		t.Fatalf("expected immediate google.com ask match after startup sync, got %+v", out)
	}
}
