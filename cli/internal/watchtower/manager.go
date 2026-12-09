// Package watchtower implements the daemon-side Watchtower policy sync manager,
// alert approval broker, passive local inventory scanner, explicit HTTP/HTTPS
// forward proxy with opt-in local CA, and MCP JSON-RPC guard & stdio wrapper.
package watchtower

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/23Step/23step/cli/pkg/client"
	wt "github.com/23Step/23step/cli/pkg/watchtower"
)

const (
	// DefaultSyncInterval is the default Watchtower config polling interval.
	DefaultSyncInterval = 15 * time.Second
	// DefaultPollInterval is the default interval for polling pending ASK alerts.
	DefaultPollInterval = 300 * time.Millisecond

	defaultAlertSyncWait     = 250 * time.Millisecond
	defaultAlertPostTimeout  = 4 * time.Second
	defaultCreateAlertWait   = 5 * time.Second
	maxInFlightAsyncPosts    = 16
	maxConsecutivePollErrors = 3
	inventoryBatchSize       = 200
)

// APIClient defines the Watchtower HTTP operations required by Manager.
// *client.Client satisfies this interface directly.
type APIClient interface {
	GetWatchtowerConfig(ctx context.Context, ifNoneMatch string) (wt.ConfigBundle, bool, error)
	PostWatchtowerInventory(ctx context.Context, items []wt.InventoryReportItem) error
	CreateWatchtowerAlert(ctx context.Context, req client.CreateWatchtowerAlertRequest) (wt.AlertRecord, error)
	GetWatchtowerAlert(ctx context.Context, id string) (wt.AlertRecord, error)
	ResolveWatchtowerAlert(ctx context.Context, id, decision string) (wt.AlertRecord, error)
}

// ManagerOptions configures a Watchtower Manager instance.
type ManagerOptions struct {
	Client         APIClient
	StateDir       string
	Hostname       string
	Repo           string
	Harness        string
	PollInterval   time.Duration
	SyncInterval   time.Duration
	OnConfigChange func(bundle wt.ConfigBundle)
	CurrentRunFn   func() (runID, sessionID string)
	Logger         func(format string, args ...any)
}

// EvalOutcome is the result returned by EvaluateAndEnforce and EnforceMatch.
type EvalOutcome struct {
	Decision string       `json:"decision"` // allow | alert | ask | deny
	Status   string       `json:"status,omitempty"`
	Match    wt.EvalMatch `json:"match"`
	AlertID  string       `json:"alert_id,omitempty"`
	StepURL  string       `json:"step_url,omitempty"`
	Message  string       `json:"message,omitempty"`
	Warning  string       `json:"warning,omitempty"`
}

// ManagerStatus summarizes the daemon's active Watchtower state.
type ManagerStatus struct {
	Version        int64  `json:"version"`
	ETag           string `json:"etag"`
	PolicyPreset   string `json:"policy_preset"`
	NetworkPreset  string `json:"network_preset"`
	PolicyMode     string `json:"policy_mode"`
	PolicyRules    int    `json:"policy_rules"`
	DomainsEnabled bool   `json:"domains_enabled"`
	MCPEnabled     bool   `json:"mcp_enabled"`
	DLPEnabled     bool   `json:"dlp_enabled"`
	ProxyRunning   bool   `json:"proxy_running"`
	ProxyListen    string `json:"proxy_listen,omitempty"`
	PinCount       int    `json:"pin_count"`
	LastSyncAt     string `json:"last_sync_at,omitempty"`
	LastSyncError  string `json:"last_sync_error,omitempty"`
	CachePath      string `json:"cache_path,omitempty"`
}

// Manager coordinates policy/network bundle syncing, atomic local caching,
// MCP tool schema pins, alert creation, and ASK approval polling.
type Manager struct {
	client       APIClient
	stateDir     string
	cachePath    string
	hostname     string
	repo         string
	harness      string
	pollInterval time.Duration
	syncInterval time.Duration
	currentRunFn func() (runID, sessionID string)
	logger       func(format string, args ...any)

	engine *wt.Engine
	pins   *wt.PinStore

	mu             sync.RWMutex
	bundle         wt.ConfigBundle
	loaded         bool
	lastSyncAt     time.Time
	lastSyncErr    string
	onConfigChange func(bundle wt.ConfigBundle)
	proxyStatusFn  func() (running bool, listen string)

	asyncSem chan struct{}
	asyncWG  sync.WaitGroup
}

// NewManager creates a Manager, loading cached config (or DefaultOffBundle) into
// its evaluation engine immediately so evaluations work offline from tick zero.
func NewManager(opt ManagerOptions) *Manager {
	poll := opt.PollInterval
	if poll <= 0 {
		poll = DefaultPollInterval
	}
	syncInt := opt.SyncInterval
	if syncInt <= 0 {
		syncInt = DefaultSyncInterval
	}
	logger := opt.Logger
	if logger == nil {
		logger = log.Printf
	}
	var cachePath, pinPath string
	if strings.TrimSpace(opt.StateDir) != "" {
		cachePath = filepath.Join(opt.StateDir, "watchtower-config.json")
		pinPath = filepath.Join(opt.StateDir, "watchtower-pins.json")
	}
	m := &Manager{
		client:         opt.Client,
		stateDir:       opt.StateDir,
		cachePath:      cachePath,
		hostname:       strings.TrimSpace(opt.Hostname),
		repo:           strings.TrimSpace(opt.Repo),
		harness:        strings.TrimSpace(opt.Harness),
		pollInterval:   poll,
		syncInterval:   syncInt,
		currentRunFn:   opt.CurrentRunFn,
		onConfigChange: opt.OnConfigChange,
		logger:         logger,
		engine:         wt.NewEngine(),
		pins:           wt.OpenPinStore(pinPath),
		asyncSem:       make(chan struct{}, maxInFlightAsyncPosts),
	}

	if cached, ok := m.readCache(); ok {
		if err := m.engine.CompileBundle(cached); err == nil {
			m.bundle = cached
			m.loaded = true
			return m
		}
	}
	def := wt.DefaultOffBundle("")
	_ = m.engine.CompileBundle(def)
	m.bundle = def
	return m
}

// Engine returns the compiled Watchtower evaluation engine.
func (m *Manager) Engine() *wt.Engine { return m.engine }

// Pins returns the persistent MCP tool schema PinStore.
func (m *Manager) Pins() *wt.PinStore { return m.pins }

// StateDir returns the manager's configured state directory.
func (m *Manager) StateDir() string { return m.stateDir }

// Bundle returns a copy of the currently active ConfigBundle.
func (m *Manager) Bundle() wt.ConfigBundle {
	m.mu.RLock()
	defer m.mu.RUnlock()
	b := m.bundle
	if len(b.NetworkFiles) > 0 {
		b.NetworkFiles = append([]wt.NetworkFileDoc(nil), b.NetworkFiles...)
	}
	return b
}

// SetOnConfigChange registers a callback invoked whenever a new bundle is compiled.
func (m *Manager) SetOnConfigChange(fn func(wt.ConfigBundle)) {
	m.mu.Lock()
	m.onConfigChange = fn
	m.mu.Unlock()
}

// SetProxyStatusFn attaches a callback reporting forward proxy liveness and listen address.
func (m *Manager) SetProxyStatusFn(fn func() (running bool, listen string)) {
	m.mu.Lock()
	m.proxyStatusFn = fn
	m.mu.Unlock()
}

// CurrentRun returns the active runID and sessionID from CurrentRunFn, if configured.
func (m *Manager) CurrentRun() (runID, sessionID string) {
	if m.currentRunFn == nil {
		return "", ""
	}
	return m.currentRunFn()
}

// LoadBundle compiles b directly into the engine and optionally persists it to cache.
func (m *Manager) LoadBundle(b wt.ConfigBundle, persist bool) error {
	if b.ETag == "" {
		b.ETag = wt.ComputeBundleETag(b.PolicyPreset, b.PolicyYAML, b.NetworkPreset, b.NetworkFiles)
	}
	if err := m.engine.CompileBundle(b); err != nil {
		return err
	}
	if persist && m.cachePath != "" {
		if err := m.writeCache(b); err != nil {
			m.logf("watchtower: write config cache: %v", err)
		}
	}
	m.mu.Lock()
	m.bundle = b
	m.loaded = true
	cb := m.onConfigChange
	m.mu.Unlock()
	if cb != nil {
		cb(b)
	}
	return nil
}

// Sync fetches /api/watchtower/config using the cached ETag, compiles changes into
// Engine, and persists watchtower-config.json atomically with mode 0600.
// If the API is unreachable, it ensures a cached bundle or DefaultOffBundle is active.
func (m *Manager) Sync(ctx context.Context) (wt.ConfigBundle, bool, error) {
	m.mu.RLock()
	curETag := ""
	if m.loaded {
		curETag = m.bundle.ETag
	}
	m.mu.RUnlock()

	if m.client == nil {
		b := m.ensureFallbackLoaded()
		return b, false, errors.New("watchtower API client is not configured")
	}

	b, notModified, err := m.client.GetWatchtowerConfig(ctx, curETag)
	if err != nil {
		fallback := m.ensureFallbackLoaded()
		m.mu.Lock()
		m.lastSyncErr = err.Error()
		m.mu.Unlock()
		return fallback, false, err
	}
	now := time.Now().UTC()
	if notModified {
		m.mu.Lock()
		m.lastSyncAt = now
		m.lastSyncErr = ""
		cur := m.bundle
		m.mu.Unlock()
		return cur, false, nil
	}
	if b.ETag == "" {
		b.ETag = wt.ComputeBundleETag(b.PolicyPreset, b.PolicyYAML, b.NetworkPreset, b.NetworkFiles)
	}
	if b.SyncedAt == "" {
		b.SyncedAt = now.Format(time.RFC3339)
	}
	if err := m.engine.CompileBundle(b); err != nil {
		m.mu.Lock()
		m.lastSyncErr = fmt.Sprintf("compile bundle: %v", err)
		cur := m.bundle
		m.mu.Unlock()
		return cur, false, err
	}
	if m.cachePath != "" {
		if werr := m.writeCache(b); werr != nil {
			m.logf("watchtower: write cache failed: %v", werr)
		}
	}
	m.mu.Lock()
	m.bundle = b
	m.loaded = true
	m.lastSyncAt = now
	m.lastSyncErr = ""
	cb := m.onConfigChange
	m.mu.Unlock()

	if cb != nil {
		cb(b)
	}
	return b, true, nil
}

// RunSyncLoop syncs immediately and then periodically every interval until ctx is cancelled.
func (m *Manager) RunSyncLoop(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = m.syncInterval
	}
	if interval <= 0 {
		interval = DefaultSyncInterval
	}
	var loggedUnsupported bool
	syncOnce := func() {
		sctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if _, _, err := m.Sync(sctx); err != nil {
			if ctx.Err() != nil {
				return
			}
			if client.IsUnsupportedStatus(err) {
				if !loggedUnsupported {
					loggedUnsupported = true
					m.logf("watchtower: server does not advertise /api/watchtower/config (%v); staying in local/cached mode", err)
				}
				return
			}
			m.logf("watchtower: sync error (using cached config): %v", err)
		} else {
			loggedUnsupported = false
		}
	}

	syncOnce()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			syncOnce()
		}
	}
}

// EvaluateAndEnforce evaluates an agent event against policy.yaml and taint rules,
// returning allow in <1ms on no match, posting alerts on deny/alert, and optionally
// blocking on pending ASK decisions until resolved or timed out.
func (m *Manager) EvaluateAndEnforce(ctx context.Context, in wt.EvalInput, wait bool, createAlert bool) EvalOutcome {
	if in.RunID == "" || in.SessionID == "" {
		curRun, curSess := m.CurrentRun()
		if in.RunID == "" {
			in.RunID = curRun
		}
		if in.SessionID == "" {
			in.SessionID = curSess
		}
	}
	if in.Hostname == "" {
		in.Hostname = m.hostname
	}
	if in.Repo == "" {
		in.Repo = m.repo
	}
	if in.Harness == "" {
		in.Harness = m.harness
	}

	match := m.engine.EvaluateEvent(in)
	if !match.Matched || match.Action == wt.ActionAllow {
		return EvalOutcome{
			Decision: wt.ActionAllow,
			Match:    match,
		}
	}
	return m.enforceMatch(ctx, match, in.SessionID, in.RunID, in.Harness, in.Repo, in.Hostname, wait, createAlert)
}

// EnforceMatch posts/resolves a pre-computed EvalMatch (shared by policy hooks,
// the HTTP/HTTPS forward proxy, and the MCP JSON-RPC guard).
func (m *Manager) EnforceMatch(ctx context.Context, match wt.EvalMatch, sessionID, runID, harness, repo, hostname string, wait bool) EvalOutcome {
	return m.enforceMatch(ctx, match, sessionID, runID, harness, repo, hostname, wait, true)
}

func (m *Manager) enforceMatch(ctx context.Context, match wt.EvalMatch, sessionID, runID, harness, repo, hostname string, wait bool, createAlert bool) EvalOutcome {
	if !match.Matched || match.Action == wt.ActionAllow {
		return EvalOutcome{
			Decision: wt.ActionAllow,
			Match:    match,
		}
	}
	if runID == "" || sessionID == "" {
		curRun, curSess := m.CurrentRun()
		if runID == "" {
			runID = curRun
		}
		if sessionID == "" {
			sessionID = curSess
		}
	}
	if hostname == "" {
		hostname = m.hostname
	}
	if repo == "" {
		repo = m.repo
	}
	if harness == "" {
		harness = m.harness
	}

	req := client.CreateWatchtowerAlertRequest{
		RunID:          runID,
		SessionID:      sessionID,
		Source:         firstNonEmpty(match.Source, wt.SourcePolicy),
		ConfigFile:     match.ConfigFile,
		RuleID:         match.RuleID,
		RuleName:       firstNonEmpty(match.RuleName, match.RuleID),
		Action:         match.Action,
		EventType:      match.EventType,
		ToolName:       match.ToolName,
		Target:         match.Target,
		Severity:       match.Severity,
		Category:       match.Category,
		Message:        match.Message,
		MatchPreview:   match.MatchPreview,
		Pattern:        match.Pattern,
		Harness:        harness,
		Repo:           repo,
		Hostname:       hostname,
		TimeoutSeconds: match.TimeoutSeconds,
		TaintTags:      append([]string(nil), match.TaintTags...),
		SchemaHash:     match.SchemaHash,
		PrevSchemaHash: match.PrevSchemaHash,
	}

	switch match.Action {
	case wt.ActionDeny, wt.ActionAlert:
		status := wt.StatusDenied
		if match.Action == wt.ActionAlert {
			status = wt.StatusAlertOnly
		}
		out := EvalOutcome{
			Decision: match.Action,
			Status:   status,
			Match:    match,
			Message:  match.Message,
		}
		if createAlert && m.client != nil {
			if rec, ok := m.postAlertShortWait(ctx, req); ok {
				out.AlertID = rec.ID
				out.StepURL = rec.StepURL
				if rec.Status != "" {
					out.Status = rec.Status
				}
			}
		}
		return out

	case wt.ActionAsk:
		failClosed := m.engine.PolicySnapshot().FailClosed
		if !createAlert {
			return EvalOutcome{
				Decision: wt.ActionAsk,
				Status:   wt.StatusPending,
				Match:    match,
				Message:  match.Message,
			}
		}
		if m.client == nil {
			if !wait {
				return EvalOutcome{
					Decision: wt.ActionAsk,
					Status:   wt.StatusPending,
					Match:    match,
					Message:  match.Message,
				}
			}
			return m.apiErrorOutcome(match, failClosed, errors.New("watchtower API client not configured"))
		}

		cctx, cancel := context.WithTimeout(ctx, defaultCreateAlertWait)
		rec, err := m.client.CreateWatchtowerAlert(cctx, req)
		cancel()
		if err != nil {
			if !wait {
				return EvalOutcome{
					Decision: wt.ActionAsk,
					Status:   wt.StatusPending,
					Match:    match,
					Message:  match.Message,
					Warning:  fmt.Sprintf("failed to post Watchtower alert: %v", err),
				}
			}
			return m.apiErrorOutcome(match, failClosed, err)
		}

		onTimeout := wt.ActionDeny
		if match.OnTimeout == wt.ActionAllow {
			onTimeout = wt.ActionAllow
		}
		if resolved, done := outcomeFromAlertStatus(rec, match, onTimeout); done {
			return resolved
		}
		if !wait {
			return EvalOutcome{
				Decision: wt.ActionAsk,
				Status:   firstNonEmpty(rec.Status, wt.StatusPending),
				Match:    match,
				AlertID:  rec.ID,
				StepURL:  rec.StepURL,
				Message:  match.Message,
			}
		}

		timeoutSec := match.TimeoutSeconds
		if timeoutSec <= 0 {
			timeoutSec = wt.DefaultAskTimeoutSeconds
		}
		if timeoutSec > 600 {
			timeoutSec = 600
		}
		waitCtx, waitCancel := context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
		defer waitCancel()

		ticker := time.NewTicker(m.pollInterval)
		defer ticker.Stop()
		consecutiveErrs := 0

		for {
			select {
			case <-waitCtx.Done():
				msg := firstNonEmpty(match.Message, fmt.Sprintf("Approval timed out after %ds (%s).", timeoutSec, onTimeout))
				out := EvalOutcome{
					Decision: onTimeout,
					Status:   wt.StatusTimedOut,
					Match:    match,
					AlertID:  rec.ID,
					StepURL:  rec.StepURL,
					Message:  msg,
				}
				if errors.Is(waitCtx.Err(), context.Canceled) {
					out.Warning = "approval wait canceled"
				} else {
					out.Warning = fmt.Sprintf("approval timed out after %ds; applied on_timeout=%s", timeoutSec, onTimeout)
				}
				return out

			case <-ticker.C:
				pctx, pcancel := context.WithTimeout(waitCtx, 3*time.Second)
				latest, perr := m.client.GetWatchtowerAlert(pctx, rec.ID)
				pcancel()
				if perr != nil {
					if waitCtx.Err() != nil {
						continue
					}
					consecutiveErrs++
					if client.IsUnsupportedStatus(perr) || consecutiveErrs >= maxConsecutivePollErrors {
						out := m.apiErrorOutcome(match, failClosed, perr)
						out.AlertID = rec.ID
						out.StepURL = rec.StepURL
						return out
					}
					continue
				}
				consecutiveErrs = 0
				if latest.StepURL == "" {
					latest.StepURL = rec.StepURL
				}
				if latest.ID == "" {
					latest.ID = rec.ID
				}
				if resolved, done := outcomeFromAlertStatus(latest, match, onTimeout); done {
					return resolved
				}
			}
		}
	default:
		return EvalOutcome{
			Decision: wt.ActionAllow,
			Match:    match,
		}
	}
}

func outcomeFromAlertStatus(rec wt.AlertRecord, match wt.EvalMatch, onTimeout string) (EvalOutcome, bool) {
	switch rec.Status {
	case wt.StatusApproved, wt.StatusApprovedDownvoted:
		return EvalOutcome{
			Decision: wt.ActionAllow,
			Status:   rec.Status,
			Match:    match,
			AlertID:  rec.ID,
			StepURL:  rec.StepURL,
			Message:  match.Message,
		}, true
	case wt.StatusDenied:
		return EvalOutcome{
			Decision: wt.ActionDeny,
			Status:   wt.StatusDenied,
			Match:    match,
			AlertID:  rec.ID,
			StepURL:  rec.StepURL,
			Message:  firstNonEmpty(match.Message, "Denied in Watchtower live approval."),
		}, true
	case wt.StatusTimedOut:
		return EvalOutcome{
			Decision: onTimeout,
			Status:   wt.StatusTimedOut,
			Match:    match,
			AlertID:  rec.ID,
			StepURL:  rec.StepURL,
			Message:  firstNonEmpty(match.Message, fmt.Sprintf("Approval timed out (%s).", onTimeout)),
		}, true
	default:
		return EvalOutcome{}, false
	}
}

func (m *Manager) apiErrorOutcome(match wt.EvalMatch, failClosed bool, err error) EvalOutcome {
	if failClosed {
		return EvalOutcome{
			Decision: wt.ActionDeny,
			Status:   wt.StatusDenied,
			Match:    match,
			Message:  firstNonEmpty(match.Message, "Denied because Watchtower API is unreachable (fail_closed=true)."),
			Warning:  fmt.Sprintf("watchtower API error (fail_closed=true): %v", err),
		}
	}
	m.logf("watchtower: WARNING failing open for ASK rule %s: %v", match.RuleID, err)
	return EvalOutcome{
		Decision: wt.ActionAllow,
		Status:   "fail_open",
		Match:    match,
		Message:  match.Message,
		Warning:  fmt.Sprintf("watchtower API error; failing open (fail_closed=false): %v", err),
	}
}

func (m *Manager) postAlertShortWait(ctx context.Context, req client.CreateWatchtowerAlertRequest) (wt.AlertRecord, bool) {
	select {
	case m.asyncSem <- struct{}{}:
	default:
		m.logf("watchtower: dropping alert post for %s (async queue full)", req.RuleID)
		return wt.AlertRecord{}, false
	}
	done := make(chan wt.AlertRecord, 1)
	m.asyncWG.Add(1)
	go func() {
		defer m.asyncWG.Done()
		defer func() { <-m.asyncSem }()
		actx, cancel := context.WithTimeout(context.Background(), defaultAlertPostTimeout)
		defer cancel()
		rec, err := m.client.CreateWatchtowerAlert(actx, req)
		if err != nil {
			m.logf("watchtower: post alert (%s): %v", req.RuleID, err)
			return
		}
		done <- rec
	}()

	timer := time.NewTimer(defaultAlertSyncWait)
	defer timer.Stop()
	select {
	case rec := <-done:
		return rec, true
	case <-timer.C:
		return wt.AlertRecord{}, false
	case <-ctx.Done():
		return wt.AlertRecord{}, false
	}
}

// ReportInventory sends passively observed inventory items to the Watchtower API.
func (m *Manager) ReportInventory(ctx context.Context, items []wt.InventoryReportItem) error {
	if len(items) == 0 {
		return nil
	}
	if m.client == nil {
		return errors.New("watchtower API client is not configured")
	}
	nowUnix := time.Now().UTC().Unix()
	curRun, _ := m.CurrentRun()
	normalized := make([]wt.InventoryReportItem, len(items))
	for i, it := range items {
		if it.Hostname == "" {
			it.Hostname = m.hostname
		}
		if it.Repo == "" {
			it.Repo = m.repo
		}
		if it.Harness == "" {
			it.Harness = m.harness
		}
		if it.RunID == "" {
			it.RunID = curRun
		}
		if it.ObservedAtUnix == 0 {
			it.ObservedAtUnix = nowUnix
		}
		normalized[i] = it
	}
	for start := 0; start < len(normalized); start += inventoryBatchSize {
		end := start + inventoryBatchSize
		if end > len(normalized) {
			end = len(normalized)
		}
		if err := m.client.PostWatchtowerInventory(ctx, normalized[start:end]); err != nil {
			return err
		}
	}
	return nil
}

// ReportInventoryAsync queues inventory reporting on a bounded background goroutine.
func (m *Manager) ReportInventoryAsync(items []wt.InventoryReportItem) {
	if len(items) == 0 || m.client == nil {
		return
	}
	cloned := append([]wt.InventoryReportItem(nil), items...)
	select {
	case m.asyncSem <- struct{}{}:
	default:
		return
	}
	m.asyncWG.Add(1)
	go func() {
		defer m.asyncWG.Done()
		defer func() { <-m.asyncSem }()
		ictx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := m.ReportInventory(ictx, cloned); err != nil && !client.IsUnsupportedStatus(err) {
			m.logf("watchtower: report inventory: %v", err)
		}
	}()
}

// Flush waits for in-flight async alert/inventory posts until ctx finishes.
func (m *Manager) Flush(ctx context.Context) error {
	done := make(chan struct{})
	go func() {
		m.asyncWG.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Status returns a snapshot of the active config version, presets, proxy status, and pins.
func (m *Manager) Status() ManagerStatus {
	m.mu.RLock()
	b := m.bundle
	lastSync := m.lastSyncAt
	lastErr := m.lastSyncErr
	pfn := m.proxyStatusFn
	m.mu.RUnlock()

	pol := m.engine.PolicySnapshot()
	dom := m.engine.DomainsSnapshot()
	mcpCfg := m.engine.MCPSnapshot()
	dlpCfg := m.engine.DLPSnapshot()

	enabledRules := 0
	for _, r := range pol.Rules {
		if r.Enabled {
			enabledRules++
		}
	}
	st := ManagerStatus{
		Version:        b.Version,
		ETag:           b.ETag,
		PolicyPreset:   b.PolicyPreset,
		NetworkPreset:  b.NetworkPreset,
		PolicyMode:     pol.Mode,
		PolicyRules:    enabledRules,
		DomainsEnabled: dom.Enabled,
		MCPEnabled:     mcpCfg.Enabled,
		DLPEnabled:     dlpCfg.Enabled,
		PinCount:       len(m.pins.List()),
		LastSyncError:  lastErr,
		CachePath:      m.cachePath,
	}
	if !lastSync.IsZero() {
		st.LastSyncAt = lastSync.UTC().Format(time.RFC3339)
	}
	if pfn != nil {
		st.ProxyRunning, st.ProxyListen = pfn()
	}
	return st
}

func (m *Manager) ensureFallbackLoaded() wt.ConfigBundle {
	m.mu.RLock()
	loaded := m.loaded
	cur := m.bundle
	m.mu.RUnlock()
	if loaded {
		return cur
	}
	if cached, ok := m.readCache(); ok {
		if err := m.engine.CompileBundle(cached); err == nil {
			m.mu.Lock()
			m.bundle = cached
			m.loaded = true
			m.mu.Unlock()
			return cached
		}
	}
	def := wt.DefaultOffBundle("")
	_ = m.engine.CompileBundle(def)
	m.mu.Lock()
	m.bundle = def
	m.mu.Unlock()
	return def
}

func (m *Manager) readCache() (wt.ConfigBundle, bool) {
	if m.cachePath == "" {
		return wt.ConfigBundle{}, false
	}
	raw, err := os.ReadFile(m.cachePath)
	if err != nil || len(raw) == 0 {
		return wt.ConfigBundle{}, false
	}
	var b wt.ConfigBundle
	if err := json.Unmarshal(raw, &b); err != nil {
		return wt.ConfigBundle{}, false
	}
	if b.ETag == "" {
		b.ETag = wt.ComputeBundleETag(b.PolicyPreset, b.PolicyYAML, b.NetworkPreset, b.NetworkFiles)
	}
	return b, true
}

func (m *Manager) writeCache(b wt.ConfigBundle) error {
	if m.cachePath == "" {
		return nil
	}
	pol := m.engine.PolicySnapshot()
	// Include top-level mode and fail_closed alongside ConfigBundle so stdlib-only
	// hook scripts (which lack a YAML parser) can detect fail-closed mode offline.
	doc := struct {
		wt.ConfigBundle
		Mode       string `json:"mode,omitempty"`
		FailClosed bool   `json:"fail_closed,omitempty"`
	}{
		ConfigBundle: b,
		Mode:         pol.Mode,
		FailClosed:   pol.FailClosed,
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(m.cachePath, raw, 0o600)
}

func (m *Manager) logf(format string, args ...any) {
	if m.logger != nil {
		m.logger(format, args...)
	}
}

// BuildPresetBundle constructs a ConfigBundle from embedded OSS policy and network presets.
func BuildPresetBundle(policyPreset, networkPreset string) (wt.ConfigBundle, error) {
	pp := wt.NormalizePreset(policyPreset)
	if pp == "" || pp == wt.PresetCustom {
		return wt.ConfigBundle{}, fmt.Errorf("invalid policy preset %q (valid: off, relaxed, balanced, strict)", policyPreset)
	}
	np := wt.NormalizePreset(networkPreset)
	if np == "" || np == wt.PresetCustom {
		return wt.ConfigBundle{}, fmt.Errorf("invalid network preset %q (valid: off, relaxed, balanced, strict)", networkPreset)
	}
	polYAML, err := wt.PolicyPresetYAML(pp)
	if err != nil {
		return wt.ConfigBundle{}, err
	}
	netFiles, err := wt.NetworkPresetFiles(np)
	if err != nil {
		return wt.ConfigBundle{}, err
	}
	b := wt.ConfigBundle{
		Version:       1,
		PolicyPreset:  pp,
		PolicyYAML:    polYAML,
		NetworkPreset: np,
		NetworkFiles:  netFiles,
	}
	b.ETag = wt.ComputeBundleETag(b.PolicyPreset, b.PolicyYAML, b.NetworkPreset, b.NetworkFiles)
	return b, nil
}

func atomicWriteFile(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".wt-tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func actionSeverityRank(action string) int {
	switch action {
	case wt.ActionDeny:
		return 3
	case wt.ActionAsk:
		return 2
	case wt.ActionAlert:
		return 1
	default:
		return 0
	}
}
