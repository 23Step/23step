package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	wtinternal "github.com/23Step/23step/cli/internal/watchtower"
	"github.com/23Step/23step/cli/pkg/client"
	wt "github.com/23Step/23step/cli/pkg/watchtower"
)

// WatchtowerSyncResponse is returned by the daemon's watchtower_sync Unix socket action.
type WatchtowerSyncResponse struct {
	OK            bool   `json:"ok"`
	Error         string `json:"error,omitempty"`
	Version       int64  `json:"version"`
	ETag          string `json:"etag"`
	PolicyPreset  string `json:"policy_preset"`
	NetworkPreset string `json:"network_preset"`
	Changed       bool   `json:"changed"`
}

func proxyDisabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("STEP23_DISABLE_PROXY"))) {
	case "1", "true", "yes":
		return true
	default:
		return false
	}
}

func proxyAllowMITM() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("STEP23_ALLOW_MITM"))) {
	case "1", "true", "yes":
		return true
	default:
		return false
	}
}

type watchtowerProxyController struct {
	parentCtx    context.Context
	mgr          *wtinternal.Manager
	stateDir     string
	currentRunFn func() (string, string)
	disabled     bool
	allowMITM    bool

	mu         sync.Mutex
	proxy      *wtinternal.ForwardProxy
	cancel     context.CancelFunc
	configAddr string
}

func (pc *watchtowerProxyController) reconcile() {
	if pc.disabled || pc.parentCtx.Err() != nil {
		pc.stop()
		return
	}
	dom := pc.mgr.Engine().DomainsSnapshot()
	if !dom.Enabled {
		pc.stop()
		return
	}
	listen := strings.TrimSpace(dom.Listen)
	if listen == "" {
		listen = wt.DefaultListenAddr
	}

	pc.mu.Lock()
	if pc.proxy != nil && pc.proxy.Running() && pc.configAddr == listen {
		pc.mu.Unlock()
		return
	}
	oldProxy := pc.proxy
	oldCancel := pc.cancel
	pc.proxy = nil
	pc.cancel = nil
	pc.configAddr = ""
	pc.mu.Unlock()

	if oldCancel != nil {
		oldCancel()
	}
	if oldProxy != nil {
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = oldProxy.Close(shutCtx)
		cancel()
	}

	p, err := wtinternal.NewForwardProxy(wtinternal.ProxyOptions{
		Listen:       listen,
		AllowMITM:    pc.allowMITM,
		StateDir:     pc.stateDir,
		Manager:      pc.mgr,
		CurrentRunFn: pc.currentRunFn,
	})
	if err != nil {
		log.Printf("watchtower proxy skipped (%s): %v", listen, err)
		return
	}
	pctx, pcancel := context.WithCancel(pc.parentCtx)
	if err := p.Start(pctx); err != nil {
		pcancel()
		log.Printf("watchtower proxy listen %s failed: %v", listen, err)
		return
	}

	pc.mu.Lock()
	if pc.parentCtx.Err() != nil {
		pc.mu.Unlock()
		pcancel()
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = p.Close(shutCtx)
		cancel()
		return
	}
	pc.proxy = p
	pc.cancel = pcancel
	pc.configAddr = listen
	pc.mu.Unlock()
	log.Printf("watchtower proxy listening on %s", p.Addr())
}

func (pc *watchtowerProxyController) status() (running bool, listen string) {
	pc.mu.Lock()
	p := pc.proxy
	pc.mu.Unlock()
	if p == nil {
		return false, ""
	}
	if !p.Running() {
		return false, ""
	}
	return true, p.Addr()
}

func (pc *watchtowerProxyController) stop() {
	pc.mu.Lock()
	oldProxy := pc.proxy
	oldCancel := pc.cancel
	pc.proxy = nil
	pc.cancel = nil
	pc.configAddr = ""
	pc.mu.Unlock()

	if oldCancel != nil {
		oldCancel()
	}
	if oldProxy != nil {
		shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = oldProxy.Close(shutCtx)
		cancel()
	}
}

func isLoopbackAPIURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	host := strings.Trim(strings.ToLower(u.Hostname()), "[]")
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func startWatchtower(ctx context.Context, cl *client.Client, opt Options, host string, currentRunFn func() (string, string)) (*wtinternal.Manager, func()) {
	var apiClient wtinternal.APIClient
	if cl != nil && strings.TrimSpace(opt.API) != "" {
		apiClient = cl
	}
	mgr := wtinternal.NewManager(wtinternal.ManagerOptions{
		Client:       apiClient,
		StateDir:     opt.StateDir,
		Hostname:     host,
		SyncInterval: wtinternal.DefaultSyncInterval,
		PollInterval: wtinternal.DefaultPollInterval,
		CurrentRunFn: currentRunFn,
	})
	pc := &watchtowerProxyController{
		parentCtx:    ctx,
		mgr:          mgr,
		stateDir:     opt.StateDir,
		currentRunFn: currentRunFn,
		disabled:     proxyDisabled(),
		allowMITM:    proxyAllowMITM(),
	}
	mgr.SetProxyStatusFn(pc.status)
	mgr.SetOnConfigChange(func(_ wt.ConfigBundle) {
		pc.reconcile()
	})
	// Reconcile immediately from cached config in case domains.yaml is already enabled.
	pc.reconcile()

	canSync := apiClient != nil && (opt.TokenSource != nil || strings.TrimSpace(opt.Token) != "" || isLoopbackAPIURL(opt.API))
	if canSync {
		// Perform one bounded initial sync synchronously before exposing the daemon socket /
		// status.json so the very first tool call in a fresh session evaluates the live policy.
		initCtx, initCancel := context.WithTimeout(ctx, 1500*time.Millisecond)
		if _, _, err := mgr.Sync(initCtx); err != nil && ctx.Err() == nil && !client.IsUnsupportedStatus(err) {
			log.Printf("watchtower: initial sync error (using cached config): %v", err)
		}
		initCancel()
		go mgr.RunSyncLoop(ctx, wtinternal.DefaultSyncInterval)
	}

	stopFn := func() {
		pc.stop()
		fctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = mgr.Flush(fctx)
	}
	return mgr, stopFn
}

// WatchtowerEval sends a watchtower_eval request to the running daemon over its Unix socket.
func WatchtowerEval(stateDir string, in wt.EvalInput, wait, createAlert bool) (wtinternal.EvalOutcome, error) {
	var out wtinternal.EvalOutcome
	conn, err := net.DialTimeout("unix", SocketPath(stateDir), 1500*time.Millisecond)
	if err != nil {
		return out, fmt.Errorf("23step is not running (%s)", SocketPath(stateDir))
	}
	defer conn.Close()
	deadline := 5 * time.Second
	if wait {
		deadline = 10*time.Minute + 15*time.Second
	}
	_ = conn.SetDeadline(time.Now().Add(deadline))
	req := map[string]any{
		"action":       "watchtower_eval",
		"input":        in,
		"wait":         wait,
		"create_alert": createAlert,
	}
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return out, err
	}
	var resp struct {
		OK       bool         `json:"ok"`
		Error    string       `json:"error"`
		Decision string       `json:"decision"`
		Status   string       `json:"status"`
		Match    wt.EvalMatch `json:"match"`
		AlertID  string       `json:"alert_id"`
		StepURL  string       `json:"step_url"`
		Message  string       `json:"message"`
		Warning  string       `json:"warning"`
	}
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		return out, err
	}
	if !resp.OK {
		if resp.Error == "" {
			resp.Error = "rejected"
		}
		return out, errors.New(resp.Error)
	}
	return wtinternal.EvalOutcome{
		Decision: resp.Decision,
		Status:   resp.Status,
		Match:    resp.Match,
		AlertID:  resp.AlertID,
		StepURL:  resp.StepURL,
		Message:  resp.Message,
		Warning:  resp.Warning,
	}, nil
}

// WatchtowerSync triggers an immediate config sync on the running daemon via Unix socket.
func WatchtowerSync(stateDir string) (WatchtowerSyncResponse, error) {
	var resp WatchtowerSyncResponse
	conn, err := net.DialTimeout("unix", SocketPath(stateDir), 1500*time.Millisecond)
	if err != nil {
		return resp, fmt.Errorf("23step is not running (%s)", SocketPath(stateDir))
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	if err := json.NewEncoder(conn).Encode(map[string]string{"action": "watchtower_sync"}); err != nil {
		return resp, err
	}
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		return resp, err
	}
	if !resp.OK {
		if resp.Error == "" {
			resp.Error = "sync failed"
		}
		return resp, errors.New(resp.Error)
	}
	return resp, nil
}

// WatchtowerStatus queries Watchtower status from the running daemon via Unix socket.
func WatchtowerStatus(stateDir string) (wtinternal.ManagerStatus, error) {
	var out wtinternal.ManagerStatus
	conn, err := net.DialTimeout("unix", SocketPath(stateDir), 1500*time.Millisecond)
	if err != nil {
		return out, fmt.Errorf("23step is not running (%s)", SocketPath(stateDir))
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	if err := json.NewEncoder(conn).Encode(map[string]string{"action": "watchtower_status"}); err != nil {
		return out, err
	}
	var resp struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
		wtinternal.ManagerStatus
	}
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		return out, err
	}
	if !resp.OK {
		if resp.Error == "" {
			resp.Error = "status unavailable"
		}
		return out, errors.New(resp.Error)
	}
	return resp.ManagerStatus, nil
}

// WatchtowerReportInventory submits discovered inventory items through the running daemon socket.
func WatchtowerReportInventory(stateDir string, items []wt.InventoryReportItem) error {
	if len(items) == 0 {
		return nil
	}
	conn, err := net.DialTimeout("unix", SocketPath(stateDir), 1500*time.Millisecond)
	if err != nil {
		return fmt.Errorf("23step is not running (%s)", SocketPath(stateDir))
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	if err := json.NewEncoder(conn).Encode(map[string]any{
		"action": "watchtower_inventory",
		"items":  items,
	}); err != nil {
		return err
	}
	var resp struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		return err
	}
	if !resp.OK {
		if resp.Error == "" {
			resp.Error = "inventory report failed"
		}
		return errors.New(resp.Error)
	}
	return nil
}
