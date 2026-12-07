package marketplace

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/worker"
)

const (
	DefaultSessionQuietWindow    = 5 * time.Minute
	defaultScanInterval          = 15 * time.Second
	defaultRevisionFenceInterval = 15 * time.Second
	defaultRevisionStaleAfter    = 90 * time.Second
	defaultPerOrgScanTimeout     = 15 * time.Second
	defaultScanErrorBackoff      = 15 * time.Minute
	maxDispatchesPerOrgPerScan   = 5
	freeAutoLastLookTrialLimit      = 5
)

// TemporalConfig configures the connection and worker queue for Temporal Cloud or Temporal Server.
type TemporalConfig struct {
	Address               string
	Namespace             string
	TaskQueue             string
	APIKey                string
	TLS                   bool
	TLSExplicit           bool
	DisableEmbeddedWorker bool
}

// EngineConfig configures the Session Marketplace Temporal orchestrator and local test runner.
type EngineConfig struct {
	Temporal              TemporalConfig
	QuietWindow           time.Duration
	ScanInterval          time.Duration
	OnOverage             OverageReporter
	Now                   func() time.Time
	ServiceName           string
	RevisionName          string
	InstanceID            string
	RevisionFenceInterval time.Duration
	RevisionStaleAfter    time.Duration
}

type scanSkipWatermark struct {
	runCount      int
	latestRunID   string
	latestActUnix int64
}

type scanErrorEntry struct {
	mark       scanSkipWatermark
	retryAfter time.Time
}

// Engine orchestrates all Session Marketplace plugins over Temporal workflows and activities.
// When TemporalConfig.Address is set, Engine dispatches durable workflows to Temporal Cloud /
// Temporal Server and optionally runs an embedded Temporal worker; when unset (local dev or
// HTTP test suites), Engine executes the exact same activity pipeline in-process.
type Engine struct {
	db         *tenant.DB
	objs       ObjectReader
	activities *Activities
	cfg        EngineConfig
	namespace  string
	taskQueue  string

	tClient        client.Client
	workerMu       sync.Mutex
	tWorker        worker.Worker
	workerStarted  bool
	fenced         bool
	startedUnix    int64
	useSearchAttrs bool

	timerMu       sync.Mutex
	localTimers   map[string]*time.Timer
	scanMu        sync.Mutex
	scanClosed    bool
	lastOrgScan   map[string]time.Time
	inFlightOrg   map[string]bool
	scanSkipMu     sync.Mutex
	scanSkipCache  map[string]scanSkipWatermark
	scanErrorCache map[string]scanErrorEntry
	stopCh        chan struct{}
	closeOnce     sync.Once
	wg            sync.WaitGroup
}

func NewEngine(db *tenant.DB, objs ObjectReader, cfg EngineConfig) *Engine {
	if cfg.QuietWindow <= 0 {
		cfg.QuietWindow = DefaultSessionQuietWindow
	}
	if cfg.ScanInterval <= 0 {
		cfg.ScanInterval = defaultScanInterval
	}
	if cfg.RevisionFenceInterval <= 0 {
		cfg.RevisionFenceInterval = defaultRevisionFenceInterval
	}
	if cfg.RevisionStaleAfter <= 0 {
		cfg.RevisionStaleAfter = defaultRevisionStaleAfter
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}

	ns := strings.TrimSpace(cfg.Temporal.Namespace)
	if ns == "" {
		ns = DefaultTemporalNamespace
	}
	tq := strings.TrimSpace(cfg.Temporal.TaskQueue)
	if tq == "" {
		tq = DefaultTemporalTaskQueue
	}

	cache := NewEntitlementCache()
	acts := NewActivities(db, objs, cache, cfg.OnOverage, cfg.Now)

	e := &Engine{
		db:            db,
		objs:          objs,
		activities:    acts,
		cfg:           cfg,
		namespace:     ns,
		taskQueue:     tq,
		startedUnix:   cfg.Now().UTC().Unix(),
		localTimers:   make(map[string]*time.Timer),
		lastOrgScan:   make(map[string]time.Time),
		inFlightOrg:   make(map[string]bool),
		scanSkipCache:  make(map[string]scanSkipWatermark),
		scanErrorCache: make(map[string]scanErrorEntry),
		stopCh:        make(chan struct{}),
	}

	if addr := strings.TrimSpace(cfg.Temporal.Address); addr != "" {
		tc, err := dialTemporalClient(cfg.Temporal, ns)
		if err != nil {
			log.Printf("marketplace temporal dial (%s ns=%s) failed, using local runner until reachable: %v", addr, ns, err)
		} else {
			e.tClient = tc
			e.useSearchAttrs = strings.Contains(strings.ToLower(addr), ".tmprl.cloud")
			if !cfg.Temporal.DisableEmbeddedWorker {
				tw := worker.New(tc, tq, worker.Options{})
				RegisterWorkflows(tw)
				acts.RegisterActivities(tw)
				e.tWorker = tw
			}
		}
	}
	return e
}

func dialTemporalClient(cfg TemporalConfig, namespace string) (client.Client, error) {
	addr := strings.TrimSpace(cfg.Address)
	if addr == "" {
		return nil, errors.New("STEP23_TEMPORAL_ADDRESS is required")
	}
	apiKey := strings.TrimSpace(cfg.APIKey)
	useTLS := cfg.TLS
	if !cfg.TLSExplicit {
		lowerAddr := strings.ToLower(addr)
		if apiKey != "" || strings.Contains(lowerAddr, ".tmprl.cloud") || strings.Contains(lowerAddr, ".temporal.io") {
			useTLS = true
		}
	}

	opts := client.Options{
		HostPort:  addr,
		Namespace: namespace,
	}
	if apiKey != "" {
		opts.Credentials = client.NewAPIKeyStaticCredentials(apiKey)
	}
	if useTLS {
		opts.ConnectionOptions = client.ConnectionOptions{
			TLS: &tls.Config{MinVersion: tls.VersionTLS12},
		}
	}
	return client.Dial(opts)
}

func (e *Engine) Activities() *Activities {
	if e == nil {
		return nil
	}
	return e.activities
}

func (e *Engine) Entitlements() *EntitlementCache {
	if e == nil || e.activities == nil {
		return nil
	}
	return e.activities.Entitlements()
}

func (e *Engine) TemporalConfigured() bool {
	return e != nil && strings.TrimSpace(e.cfg.Temporal.Address) != ""
}

func (e *Engine) EmbeddedWorkerDisabled() bool {
	return e != nil && e.cfg.Temporal.DisableEmbeddedWorker
}

func (e *Engine) TemporalConnected() bool {
	return e != nil && e.tClient != nil
}

// CheckTemporalHealth performs a live gRPC health check against Temporal when configured.
func (e *Engine) CheckTemporalHealth(ctx context.Context) error {
	if !e.TemporalConfigured() {
		return nil
	}
	if e.tClient == nil {
		return errors.New("temporal client is not connected")
	}
	_, err := e.tClient.CheckHealth(ctx, &client.CheckHealthRequest{})
	return err
}

func (e *Engine) WorkerStarted() bool {
	if e == nil {
		return false
	}
	e.workerMu.Lock()
	defer e.workerMu.Unlock()
	return e.workerStarted
}

// IsFenced reports whether this instance has yielded Temporal polling and background scanning
// because a newer Cloud Run revision of the same service is active.
func (e *Engine) IsFenced() bool {
	if e == nil {
		return false
	}
	e.workerMu.Lock()
	defer e.workerMu.Unlock()
	return e.fenced
}

func (e *Engine) RegisteredPlugins() []string {
	if e == nil || e.activities == nil {
		return nil
	}
	return e.activities.RegisteredPluginIDs()
}

func (e *Engine) RegisterPlugin(h PluginHandler) {
	if e == nil || e.activities == nil {
		return
	}
	e.activities.RegisterPlugin(h)
}

// SyncAllEntitlements seeds the EntitlementCache from the database at startup.
func (e *Engine) SyncAllEntitlements(ctx context.Context) error {
	if e == nil || e.db == nil || e.activities == nil {
		return nil
	}
	active, err := e.db.ListAllActivePluginEntitlements(ctx, e.cfg.Now().UTC())
	if err != nil {
		return err
	}
	e.activities.Entitlements().ReplaceAll(active)
	return nil
}

// SyncOrgEntitlement refreshes the EntitlementCache for orgID immediately after a subscription change.
func (e *Engine) SyncOrgEntitlement(ctx context.Context, orgID string) error {
	if e == nil || e.db == nil || e.activities == nil {
		return nil
	}
	orgID = strings.TrimSpace(orgID)
	if orgID == "" {
		return nil
	}
	now := e.cfg.Now().UTC()
	subs, err := e.db.ListOrgPluginSubscriptions(ctx, orgID)
	if err != nil {
		return err
	}
	var active []string
	for _, s := range subs {
		if s.Active(now) {
			active = append(active, s.PluginID)
		}
	}
	e.activities.Entitlements().SetOrgPlugins(orgID, active)
	return nil
}

func (e *Engine) startEmbeddedWorkerLocked() {
	if e.cfg.Temporal.DisableEmbeddedWorker || e.tClient == nil || e.workerStarted {
		return
	}
	if e.tWorker == nil {
		tw := worker.New(e.tClient, e.taskQueue, worker.Options{})
		RegisterWorkflows(tw)
		e.activities.RegisterActivities(tw)
		e.tWorker = tw
	}
	if err := e.tWorker.Start(); err != nil {
		log.Printf("marketplace temporal embedded worker start failed: %v", err)
		return
	}
	e.workerStarted = true
}

func (e *Engine) stopEmbeddedWorkerLocked() {
	if !e.workerStarted || e.tWorker == nil {
		return
	}
	e.tWorker.Stop()
	e.tWorker = nil
	e.workerStarted = false
}

// syncRevisionFence coordinates active Cloud Run revisions so older draining revisions stop
// polling Temporal and pause background session scanning as soon as a newer revision is live.
func (e *Engine) syncRevisionFence(ctx context.Context) bool {
	if e == nil || e.db == nil || strings.TrimSpace(e.cfg.RevisionName) == "" {
		return false
	}
	nowUnix := e.cfg.Now().UTC().Unix()
	staleSec := int64(e.cfg.RevisionStaleAfter.Seconds())
	if staleSec <= 0 {
		staleSec = 90
	}
	superseded, activeRev, err := e.db.SyncMarketplaceActiveRevision(
		ctx,
		e.cfg.ServiceName,
		e.cfg.RevisionName,
		e.cfg.InstanceID,
		e.startedUnix,
		nowUnix,
		staleSec,
	)
	if err != nil {
		log.Printf("marketplace revision fence (%s): %v", e.cfg.RevisionName, err)
		return e.IsFenced()
	}

	e.workerMu.Lock()
	defer e.workerMu.Unlock()
	if superseded {
		if !e.fenced {
			log.Printf("marketplace: revision %s superseded by %s; stopping embedded Temporal worker and background scanner", e.cfg.RevisionName, activeRev)
			e.fenced = true
		}
		e.stopEmbeddedWorkerLocked()
		return true
	}
	if e.fenced {
		log.Printf("marketplace: revision %s resumed active leadership; restarting embedded Temporal worker", e.cfg.RevisionName)
		e.fenced = false
		e.startEmbeddedWorkerLocked()
	}
	return false
}

// Start launches the embedded Temporal worker (when enabled) and background session reconciler.
func (e *Engine) Start() {
	if e == nil {
		return
	}
	_ = e.SyncAllEntitlements(context.Background())

	fenced := false
	if strings.TrimSpace(e.cfg.RevisionName) != "" {
		fCtx, fCancel := context.WithTimeout(context.Background(), 5*time.Second)
		fenced = e.syncRevisionFence(fCtx)
		fCancel()
	}

	if !fenced {
		e.workerMu.Lock()
		e.startEmbeddedWorkerLocked()
		e.workerMu.Unlock()
	}

	if strings.TrimSpace(e.cfg.RevisionName) != "" {
		e.wg.Add(1)
		go func() {
			defer e.wg.Done()
			ticker := time.NewTicker(e.cfg.RevisionFenceInterval)
			defer ticker.Stop()
			for {
				select {
				case <-e.stopCh:
					return
				case <-ticker.C:
					ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					e.syncRevisionFence(ctx)
					cancel()
				}
			}
		}()
	}

	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		ticker := time.NewTicker(e.cfg.ScanInterval)
		defer ticker.Stop()
		for {
			select {
			case <-e.stopCh:
				return
			case <-ticker.C:
				if e.IsFenced() {
					continue
				}
				ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
				if e.db != nil && strings.TrimSpace(e.cfg.InstanceID) != "" && e.cfg.ScanInterval >= 5*time.Second {
					ttlSec := int64(e.cfg.ScanInterval.Seconds()) - 2
					if ttlSec < 5 {
						ttlSec = 5
					}
					if ttlSec > 55 {
						ttlSec = 55
					}
					acquired, lerr := e.db.TryAcquireMarketplaceScanLease(ctx, "scan_completed_sessions", e.cfg.InstanceID, e.cfg.Now().UTC().Unix(), ttlSec)
					if lerr == nil && !acquired {
						cancel()
						continue
					}
				}
				_ = e.ScanCompletedSessions(ctx)
				cancel()
			}
		}
	}()
}

// RunWorker runs a standalone Temporal worker in the foreground until ctx is canceled.
// Used by `/api temporal-worker` (and legacy `*-worker` aliases) in split worker deployments.
func (e *Engine) RunWorker(ctx context.Context) error {
	if e == nil {
		return errors.New("marketplace engine is not initialized")
	}
	tc := e.tClient
	ownsClient := false
	if tc == nil {
		dialed, err := dialTemporalClient(e.cfg.Temporal, e.namespace)
		if err != nil {
			return err
		}
		tc = dialed
		ownsClient = true
	}
	if ownsClient {
		defer tc.Close()
	}

	w := worker.New(tc, e.taskQueue, worker.Options{})
	RegisterWorkflows(w)
	e.activities.RegisterActivities(w)
	if err := w.Start(); err != nil {
		return err
	}
	<-ctx.Done()
	w.Stop()
	return nil
}

// Close stops background timers/scanners, stops any embedded Temporal worker, and closes the Temporal client.
func (e *Engine) Close() error {
	if e == nil {
		return nil
	}
	e.closeOnce.Do(func() {
		e.scanMu.Lock()
		e.scanClosed = true
		e.scanMu.Unlock()
		close(e.stopCh)
		e.timerMu.Lock()
		for k, tm := range e.localTimers {
			tm.Stop()
			delete(e.localTimers, k)
		}
		e.timerMu.Unlock()
	})
	e.wg.Wait()
	e.workerMu.Lock()
	e.stopEmbeddedWorkerLocked()
	e.workerMu.Unlock()
	if e.tClient != nil {
		e.tClient.Close()
	}
	return nil
}

// NotifySessionActivity signals (or starts) the Temporal SessionLifecycleWorkflow for (orgID, sessionID)
// so completed sessions automatically trigger Marketplace plugin workflows once QuietWindow elapses.
func (e *Engine) NotifySessionActivity(ctx context.Context, orgID, sessionID, runID string, finalized bool) {
	if e == nil {
		return
	}
	orgID = strings.TrimSpace(orgID)
	sid := NormalizeBaseSessionID(sessionID)
	if sid == "" && strings.TrimSpace(runID) != "" {
		sid = "run:" + strings.TrimSpace(runID)
	}
	if orgID == "" || sid == "" {
		return
	}

	if e.tClient != nil {
		wfID := fmt.Sprintf("step23-session-lifecycle:%s:%s", orgID, sid)
		sig := SessionActivitySignal{
			RunID:      runID,
			Finalized:  finalized,
			AtUnixNano: e.cfg.Now().UTC().UnixNano(),
		}
		if finalized {
			params := SessionLifecycleParams{
				OrgID:             orgID,
				SessionID:         sid,
				QuietWindowMS:     e.cfg.QuietWindow.Milliseconds(),
				EnableSearchAttrs: e.useSearchAttrs,
			}
			startOpts := client.StartWorkflowOptions{
				ID:        wfID,
				TaskQueue: e.taskQueue,
			}
			if e.useSearchAttrs {
				startOpts.TypedSearchAttributes = buildSearchAttributes(true, orgID, sid, "")
			}
			sigCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			_, err := e.tClient.SignalWithStartWorkflow(
				sigCtx,
				wfID,
				SignalSessionActivity,
				sig,
				startOpts,
				WorkflowSessionLifecycle,
				params,
			)
			cancel()
			if err != nil {
				log.Printf("marketplace temporal SignalWithStart (%s/%s): %v", orgID, sid, err)
			}
			return
		}
		select {
		case <-e.stopCh:
			return
		default:
		}
		e.wg.Add(1)
		go func() {
			defer e.wg.Done()
			sigCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = e.tClient.SignalWorkflow(sigCtx, wfID, "", SignalSessionActivity, sig)
			cancel()
		}()
		return
	}

	if e.cfg.Temporal.DisableEmbeddedWorker {
		return
	}
	key := orgID + ":" + sid
	e.timerMu.Lock()
	select {
	case <-e.stopCh:
		e.timerMu.Unlock()
		return
	default:
	}
	if prev, ok := e.localTimers[key]; ok {
		prev.Stop()
		delete(e.localTimers, key)
	}
	if !finalized {
		e.timerMu.Unlock()
		return
	}
	quiet := e.cfg.QuietWindow
	e.localTimers[key] = time.AfterFunc(quiet, func() {
		e.timerMu.Lock()
		delete(e.localTimers, key)
		e.timerMu.Unlock()

		select {
		case <-e.stopCh:
			return
		default:
		}
		bgCtx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		_, _, _ = e.DispatchSessionNow(bgCtx, orgID, sid, TriggerAutoCompleted, "", false)
	})
	e.timerMu.Unlock()
}

// DispatchSessionNow packages sessionID into GCS claim-check storage, records its monotonic
// session_revision, and dispatches Temporal WorkflowSessionDispatch (or local execution).
func (e *Engine) DispatchSessionNow(
	ctx context.Context,
	orgID, sessionID, triggerSource, targetPlugin string,
	forceNewRevision bool,
) (rev int, dispatched bool, err error) {
	return e.DispatchSessionWithDepth(ctx, orgID, sessionID, triggerSource, targetPlugin, "", forceNewRevision)
}

// DispatchSessionWithDepth packages sessionID with an optional explicit analysisDepth override
// ("standard" or "deep") and dispatches Temporal WorkflowSessionDispatch (or local execution).
func (e *Engine) DispatchSessionWithDepth(
	ctx context.Context,
	orgID, sessionID, triggerSource, targetPlugin, analysisDepth string,
	forceNewRevision bool,
) (rev int, dispatched bool, err error) {
	return e.DispatchMultiSessionWithDepth(ctx, AssembleSessionInput{
		OrgID:            orgID,
		SessionID:        sessionID,
		TriggerSource:    triggerSource,
		TargetPlugin:     targetPlugin,
		AnalysisDepth:    strings.ToLower(strings.TrimSpace(analysisDepth)),
		ForceNewRevision: forceNewRevision,
	})
}

// DispatchMultiSessionWithDepth packages a primary session (plus optional extra source session IDs,
// target DocID, and custom focus for multi-session plugins like Skilled) and dispatches Temporal
// WorkflowSessionDispatch (or local execution).
func (e *Engine) DispatchMultiSessionWithDepth(
	ctx context.Context,
	in AssembleSessionInput,
) (rev int, dispatched bool, err error) {
	if e == nil || e.activities == nil {
		return 0, false, nil
	}
	in.AnalysisDepth = strings.ToLower(strings.TrimSpace(in.AnalysisDepth))
	env, err := e.activities.AssembleSessionSnapshot(ctx, in)
	if err != nil || !env.Published {
		return env.SessionRevision, false, err
	}

	if e.tClient != nil {
		env.EnableSearchAttrs = e.useSearchAttrs
		wfKey := nonEmpty(env.DocID, env.SessionID)
		wfID := fmt.Sprintf(
			"step23-dispatch:%s:%s:r%d:%s:%s:%d",
			env.OrgID,
			wfKey,
			env.SessionRevision,
			env.TriggerSource,
			nonEmpty(env.TargetPlugin, "all"),
			e.cfg.Now().UTC().UnixNano(),
		)
		startOpts := client.StartWorkflowOptions{
			ID:        wfID,
			TaskQueue: e.taskQueue,
		}
		if e.useSearchAttrs {
			startOpts.TypedSearchAttributes = buildSearchAttributes(true, env.OrgID, env.SessionID, env.TargetPlugin)
		}
		_, werr := e.tClient.ExecuteWorkflow(ctx, startOpts, WorkflowSessionDispatch, env)
		if werr != nil {
			return env.SessionRevision, false, werr
		}
		return env.SessionRevision, true, nil
	}

	if !e.cfg.Temporal.DisableEmbeddedWorker {
		e.spawnLocalDispatch(env)
	}
	return env.SessionRevision, true, nil
}

// ExternalDispatchInput configures an on-demand plugin run triggered by a viewer
// outside the source step's organization against public shared runs, billed strictly
// to TargetOrgID and stored privately inside TargetOrgID.
type ExternalDispatchInput struct {
	SourceOrgID      string
	TargetOrgID      string
	TargetSessionID  string
	RequestedByEmail string
	TargetPlugin     string
	AnalysisDepth    string
	Runs             []tenant.RunMeta
}

// DispatchExternalSession assembles a public-only snapshot from Runs (belonging to
// SourceOrgID), stores it scoped to TargetOrgID, and dispatches TargetPlugin under
// TargetOrgID's credit pool (via Temporal when connected or the local worker).
func (e *Engine) DispatchExternalSession(
	ctx context.Context,
	in ExternalDispatchInput,
) (rev int, dispatched bool, err error) {
	if e == nil || e.activities == nil || e.db == nil {
		return 0, false, nil
	}
	targetOrgID := strings.TrimSpace(in.TargetOrgID)
	targetSessionID := strings.TrimSpace(in.TargetSessionID)
	targetPlugin := strings.ToLower(strings.TrimSpace(in.TargetPlugin))
	depth := strings.ToLower(strings.TrimSpace(in.AnalysisDepth))
	if targetOrgID == "" || targetSessionID == "" || targetPlugin == "" || len(in.Runs) == 0 {
		return 0, false, tenant.ErrNotFound
	}
	snap, pub, err := AssembleSessionSnapshotFromRuns(
		ctx,
		e.db,
		e.objs,
		in.SourceOrgID,
		targetOrgID,
		targetSessionID,
		in.Runs,
		TriggerOnDemand,
		targetPlugin,
		strings.TrimSpace(in.RequestedByEmail),
		contract.VisPrivate,
		contract.DiscHidden,
	)
	if err != nil {
		return 0, false, err
	}
	snap.AnalysisDepth = depth
	rev, published, err := e.db.RecordSessionPublication(ctx, pub, true)
	if err != nil || !published {
		return rev, false, err
	}
	snap.SessionRevision = rev

	env, err := StoreSnapshotEnvelope(ctx, snap, e.objs, e.cfg.Now().UTC())
	if err != nil {
		return rev, false, err
	}
	env.DocID = targetSessionID
	env.RequestedByEmail = strings.TrimSpace(in.RequestedByEmail)
	env.ExternalReview = true

	if e.tClient != nil {
		env.EnableSearchAttrs = e.useSearchAttrs
		wfID := fmt.Sprintf(
			"step23-dispatch:%s:%s:r%d:%s:%s:%d",
			env.OrgID,
			nonEmpty(env.DocID, env.SessionID),
			env.SessionRevision,
			env.TriggerSource,
			nonEmpty(env.TargetPlugin, "all"),
			e.cfg.Now().UTC().UnixNano(),
		)
		startOpts := client.StartWorkflowOptions{
			ID:        wfID,
			TaskQueue: e.taskQueue,
		}
		if e.useSearchAttrs {
			startOpts.TypedSearchAttributes = buildSearchAttributes(true, env.OrgID, env.SessionID, env.TargetPlugin)
		}
		if _, werr := e.tClient.ExecuteWorkflow(ctx, startOpts, WorkflowSessionDispatch, env); werr != nil {
			return env.SessionRevision, false, werr
		}
		return env.SessionRevision, true, nil
	}

	if !e.cfg.Temporal.DisableEmbeddedWorker {
		e.spawnLocalDispatch(env)
	}
	return env.SessionRevision, true, nil
}

func (e *Engine) spawnLocalDispatch(env SessionEnvelope) {
	select {
	case <-e.stopCh:
		return
	default:
	}
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		bgCtx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		_, _ = e.ExecuteDispatchSync(bgCtx, env)
	}()
}

// ExecuteDispatchSync runs the exact SessionDispatchWorkflow -> PluginExecutionWorkflow activity
// sequence synchronously in-process (used by local fallback and deterministic integration tests).
func (e *Engine) ExecuteDispatchSync(ctx context.Context, env SessionEnvelope) ([]PluginTaskResult, error) {
	if e == nil || e.activities == nil {
		return nil, nil
	}
	plugins, err := e.activities.ResolveEntitledPlugins(ctx, ResolveEntitlementsInput{
		OrgID:          env.OrgID,
		TargetPlugin:   env.TargetPlugin,
		ExternalReview: env.ExternalReview,
	})
	if err != nil || len(plugins) == 0 {
		return nil, err
	}

	type outcome struct {
		res PluginTaskResult
		err error
	}
	ch := make(chan outcome, len(plugins))
	for _, pid := range plugins {
		pluginID := pid
		go func() {
			var res PluginTaskResult
			var execErr error
			for attempt := 1; attempt <= 3; attempt++ {
				res, execErr = e.activities.ExecutePlugin(ctx, PluginTaskInput{
					PluginID: pluginID,
					Envelope: env,
				})
				if execErr == nil {
					break
				}
				select {
				case <-ctx.Done():
					ch <- outcome{res: res, err: ctx.Err()}
					return
				case <-time.After(time.Duration(attempt*20) * time.Millisecond):
				}
			}
			if execErr == nil && res.Overage {
				_ = e.activities.ReportPluginOverage(ctx, ReportOverageInput{
					PluginID:        pluginID,
					OrgID:           res.OrgID,
					SessionID:       res.SessionID,
					SessionRevision: res.SessionRevision,
					Subscription:    res.Subscription,
				})
			}
			ch <- outcome{res: res, err: execErr}
		}()
	}

	out := make([]PluginTaskResult, 0, len(plugins))
	var firstErr error
	for range plugins {
		o := <-ch
		if o.err != nil {
			if firstErr == nil {
				firstErr = o.err
			}
			continue
		}
		out = append(out, o.res)
	}
	return out, firstErr
}

// ScanOrgCompletedSessions reconciles quiet completed sessions for a single organization.
func (e *Engine) ScanOrgCompletedSessions(ctx context.Context, orgID string) error {
	if e == nil || e.db == nil {
		return nil
	}
	orgID = strings.TrimSpace(orgID)
	if orgID == "" {
		return nil
	}
	now := e.cfg.Now().UTC()
	sinceNano := now.Add(-Retention7Days).UnixNano()
	return e.scanOrgCompletedSessions(ctx, orgID, now, sinceNano)
}

// TriggerOrgScan ensures recent quiet sessions for orgID are reconciled without blocking
// interactive HTTP page loads when Temporal is connected. In local/test mode (no Temporal
// client), it runs a single-org scan synchronously so millisecond quiet-window tests stay deterministic.
func (e *Engine) TriggerOrgScan(ctx context.Context, orgID string) {
	if e == nil || e.db == nil {
		return
	}
	orgID = strings.TrimSpace(orgID)
	if orgID == "" {
		return
	}
	if !e.TemporalConnected() {
		_ = e.ScanOrgCompletedSessions(ctx, orgID)
		return
	}

	now := e.cfg.Now().UTC()
	minGap := e.cfg.ScanInterval
	if minGap <= 0 {
		minGap = defaultScanInterval
	}

	e.scanMu.Lock()
	if e.scanClosed {
		e.scanMu.Unlock()
		return
	}
	if e.inFlightOrg[orgID] {
		e.scanMu.Unlock()
		return
	}
	if last, ok := e.lastOrgScan[orgID]; ok && now.Sub(last) < minGap {
		e.scanMu.Unlock()
		return
	}
	e.inFlightOrg[orgID] = true
	e.lastOrgScan[orgID] = now
	e.wg.Add(1)
	e.scanMu.Unlock()

	go func() {
		defer func() {
			e.scanMu.Lock()
			delete(e.inFlightOrg, orgID)
			e.scanMu.Unlock()
			e.wg.Done()
		}()
		select {
		case <-e.stopCh:
			return
		default:
		}
		bgCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := e.ScanOrgCompletedSessions(bgCtx, orgID); err != nil {
			log.Printf("marketplace async scan org %s: %v", orgID, err)
		}
	}()
}

// ScanCompletedSessions reconciles any completed sessions across orgs that have been quiet for
// QuietWindow and have not yet been dispatched at their latest run watermark.
func (e *Engine) ScanCompletedSessions(ctx context.Context) error {
	if e == nil || e.db == nil {
		return nil
	}
	now := e.cfg.Now().UTC()
	sinceNano := now.Add(-Retention7Days).UnixNano()
	orgs, err := e.db.ListOrgsWithRecentRuns(ctx, sinceNano, 100)
	if err != nil {
		return err
	}
	for _, orgID := range orgs {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		orgCtx, cancel := context.WithTimeout(ctx, defaultPerOrgScanTimeout)
		err := e.scanOrgCompletedSessions(orgCtx, orgID, now, sinceNano)
		cancel()
		if err != nil {
			log.Printf("marketplace scan org %s: %v", orgID, err)
		}
	}
	return nil
}

func (e *Engine) orgEligibleForAutoScan(ctx context.Context, orgID string, now time.Time) (bool, error) {
	subs, err := e.db.ListOrgPluginSubscriptions(ctx, orgID)
	if err != nil {
		return false, err
	}
	for _, s := range subs {
		if s.Active(now) {
			return true, nil
		}
	}
	org, oerr := e.db.Org(ctx, orgID)
	if oerr != nil {
		return false, nil
	}
	return org.AutoLastLookCount < freeAutoLastLookTrialLimit, nil
}

func (e *Engine) scanOrgCompletedSessions(ctx context.Context, orgID string, now time.Time, sinceNano int64) error {
	eligible, err := e.orgEligibleForAutoScan(ctx, orgID, now)
	if err != nil || !eligible {
		return err
	}
	runs, err := e.db.ListRecentOrgRunsForMarketplace(ctx, orgID, sinceNano, 500)
	if err != nil || len(runs) == 0 {
		return err
	}
	normalized := make([]tenant.RunMeta, len(runs))
	for i, r := range runs {
		r.SessionID = NormalizeBaseSessionID(r.SessionID)
		normalized[i] = r
	}
	groups := tenant.GroupRunsIntoSessions(normalized)
	if len(groups) == 0 {
		return nil
	}
	publishedMap, err := e.db.MapSessionPublications(ctx, orgID)
	if err != nil {
		return err
	}

	dispatchedThisScan := 0
	for _, g := range groups {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if g.Running || len(g.Runs) == 0 {
			continue
		}
		allFinal := true
		var latestAct time.Time
		var latestRunID string
		for _, r := range g.Runs {
			if !r.Finalized {
				allFinal = false
				break
			}
			latestRunID = r.ID
			if r.LastActivityUnix > 0 {
				t := time.Unix(0, r.LastActivityUnix)
				if t.After(latestAct) {
					latestAct = t
				}
			}
			if t, ok := contract.ParseStepTime(r.FinalizedAt); ok && t.After(latestAct) {
				latestAct = t
			}
			if t, ok := contract.ParseStepTime(r.CreatedAt); ok && t.After(latestAct) {
				latestAct = t
			}
		}
		if !allFinal {
			continue
		}
		if !latestAct.IsZero() && now.Sub(latestAct) < e.cfg.QuietWindow {
			continue
		}
		latestActUnix := int64(0)
		if !latestAct.IsZero() {
			latestActUnix = latestAct.Unix()
		}
		if prev, exists := publishedMap[g.SessionID]; exists && prev.RunCount >= len(g.Runs) {
			if prev.LatestRunID == latestRunID || (prev.LastFinalizedUnix > 0 && latestActUnix > 0 && latestActUnix <= prev.LastFinalizedUnix) {
				continue
			}
		}
		skipKey := orgID + "\x00" + g.SessionID
		mark := scanSkipWatermark{
			runCount:      len(g.Runs),
			latestRunID:   latestRunID,
			latestActUnix: latestActUnix,
		}
		e.scanSkipMu.Lock()
		prevSkip, hasSkip := e.scanSkipCache[skipKey]
		prevErr, hasErr := e.scanErrorCache[skipKey]
		e.scanSkipMu.Unlock()
		if hasSkip && prevSkip == mark {
			continue
		}
		if hasErr && prevErr.mark == mark && now.Before(prevErr.retryAfter) {
			continue
		}

		_, dispatched, derr := e.DispatchSessionNow(ctx, orgID, g.SessionID, TriggerAutoCompleted, "", false)
		if derr != nil && !errors.Is(derr, context.Canceled) {
			// Back off failing/timed-out sessions (e.g. large multi-run snapshots hitting
			// defaultPerOrgScanTimeout) so subsequent scan ticks do not re-list GCS every
			// minute or starve newer completed sessions behind them. Retries immediately
			// if a new run updates the session watermark.
			e.scanSkipMu.Lock()
			if len(e.scanErrorCache) >= 4096 {
				e.scanErrorCache = make(map[string]scanErrorEntry)
			}
			e.scanErrorCache[skipKey] = scanErrorEntry{
				mark:       mark,
				retryAfter: now.Add(defaultScanErrorBackoff),
			}
			e.scanSkipMu.Unlock()
		} else if derr == nil && !dispatched {
			// RecordSessionPublication confirmed no newer runs exist (e.g. PromptChain-linked
			// wakeup session whose published LatestRunID belongs to a sibling run). Cache this
			// watermark so subsequent scan ticks do not re-assemble the full snapshot repeatedly.
			e.scanSkipMu.Lock()
			delete(e.scanErrorCache, skipKey)
			if len(e.scanSkipCache) >= 4096 {
				e.scanSkipCache = make(map[string]scanSkipWatermark)
			}
			e.scanSkipCache[skipKey] = mark
			e.scanSkipMu.Unlock()
		} else if dispatched {
			e.scanSkipMu.Lock()
			delete(e.scanErrorCache, skipKey)
			e.scanSkipMu.Unlock()
			dispatchedThisScan++
			if dispatchedThisScan >= maxDispatchesPerOrgPerScan {
				break
			}
		}
	}
	return nil
}

// BackfillSubscribedOrg runs Temporal WorkflowPluginBackfill (or its local equivalent) to
// synthesize up to 10 completed sessions from the past 7 days when an org subscribes to pluginID.
func (e *Engine) BackfillSubscribedOrg(ctx context.Context, orgID, pluginID string) (int, error) {
	if e == nil || e.activities == nil {
		return 0, nil
	}
	orgID = strings.TrimSpace(orgID)
	pluginID = strings.ToLower(strings.TrimSpace(pluginID))
	if orgID == "" || pluginID == "" || tenant.IsOnDemandOnlyPlugin(pluginID) {
		return 0, nil
	}
	_ = e.SyncOrgEntitlement(ctx, orgID)

	in := BackfillPluginInput{
		OrgID:             orgID,
		PluginID:          pluginID,
		MaxSessions:       10,
		EnableSearchAttrs: e.useSearchAttrs,
	}
	if e.tClient != nil {
		wfID := fmt.Sprintf("step23-backfill:%s:%s:%d", orgID, pluginID, e.cfg.Now().UTC().UnixNano())
		startOpts := client.StartWorkflowOptions{
			ID:        wfID,
			TaskQueue: e.taskQueue,
		}
		if e.useSearchAttrs {
			startOpts.TypedSearchAttributes = buildSearchAttributes(true, orgID, "", pluginID)
		}
		run, err := e.tClient.ExecuteWorkflow(ctx, startOpts, WorkflowPluginBackfill, in)
		if err != nil {
			return 0, err
		}
		var out BackfillPluginResult
		if err := run.Get(ctx, &out); err != nil {
			return 0, err
		}
		return out.Replayed, nil
	}

	sids, err := e.activities.ListBackfillSessions(ctx, in)
	if err != nil || len(sids) == 0 {
		return 0, err
	}
	replayed := 0
	for _, sid := range sids {
		env, aerr := e.activities.AssembleSessionSnapshot(ctx, AssembleSessionInput{
			OrgID:            orgID,
			SessionID:        sid,
			TriggerSource:    TriggerBackfill,
			TargetPlugin:     pluginID,
			ForceNewRevision: true,
		})
		if aerr != nil || !env.Published {
			continue
		}
		if !e.cfg.Temporal.DisableEmbeddedWorker {
			if _, derr := e.ExecuteDispatchSync(ctx, env); derr == nil {
				replayed++
			}
		} else {
			replayed++
		}
	}
	return replayed, nil
}

func nonEmpty(v, fallback string) string {
	if strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return fallback
}
