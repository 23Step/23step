package marketplace

import (
	"context"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
	"go.temporal.io/sdk/activity"
)

// EntitlementCache maintains a concurrent in-memory lookup table of org_id -> active plugin_ids.
type EntitlementCache struct {
	mu      sync.RWMutex
	byOrgID map[string]map[string]struct{}
}

func NewEntitlementCache() *EntitlementCache {
	return &EntitlementCache{
		byOrgID: make(map[string]map[string]struct{}),
	}
}

func (c *EntitlementCache) ReplaceAll(seed map[string][]string) {
	next := make(map[string]map[string]struct{}, len(seed))
	for orgID, plugins := range seed {
		orgID = strings.TrimSpace(orgID)
		if orgID == "" || len(plugins) == 0 {
			continue
		}
		set := make(map[string]struct{}, len(plugins))
		for _, p := range plugins {
			p = strings.ToLower(strings.TrimSpace(p))
			if p != "" {
				set[p] = struct{}{}
			}
		}
		if len(set) > 0 {
			next[orgID] = set
		}
	}
	c.mu.Lock()
	c.byOrgID = next
	c.mu.Unlock()
}

func (c *EntitlementCache) SetOrgPlugins(orgID string, plugins []string) {
	orgID = strings.TrimSpace(orgID)
	if orgID == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(plugins) == 0 {
		delete(c.byOrgID, orgID)
		return
	}
	set := make(map[string]struct{}, len(plugins))
	for _, p := range plugins {
		p = strings.ToLower(strings.TrimSpace(p))
		if p != "" {
			set[p] = struct{}{}
		}
	}
	if len(set) == 0 {
		delete(c.byOrgID, orgID)
		return
	}
	c.byOrgID[orgID] = set
}

func (c *EntitlementCache) IsEntitled(orgID, pluginID string) bool {
	orgID = strings.TrimSpace(orgID)
	pluginID = strings.ToLower(strings.TrimSpace(pluginID))
	if orgID == "" || pluginID == "" {
		return false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	set := c.byOrgID[orgID]
	if set == nil {
		return false
	}
	_, ok := set[pluginID]
	return ok
}

// NormalizeBaseSessionID strips "-bg-task-" suffixes onto their parent session ID.
func NormalizeBaseSessionID(sid string) string {
	sid = strings.TrimSpace(sid)
	if idx := strings.Index(sid, "-bg-task-"); idx > 0 {
		return sid[:idx]
	}
	return sid
}

// ActivityRegistrar matches both worker.Worker and testsuite.TestWorkflowEnvironment.
type ActivityRegistrar interface {
	RegisterActivityWithOptions(a any, options activity.RegisterOptions)
}

// Activities implements the Temporal activities backing all Session Marketplace workflows.
type Activities struct {
	db           *tenant.DB
	objs         ObjectReader
	entitlements *EntitlementCache
	onOverage    OverageReporter
	nowFn        func() time.Time

	mu       sync.RWMutex
	handlers map[string]PluginHandler
}

func NewActivities(
	db *tenant.DB,
	objs ObjectReader,
	entitlements *EntitlementCache,
	onOverage OverageReporter,
	nowFn func() time.Time,
) *Activities {
	if entitlements == nil {
		entitlements = NewEntitlementCache()
	}
	if nowFn == nil {
		nowFn = time.Now
	}
	return &Activities{
		db:           db,
		objs:         objs,
		entitlements: entitlements,
		onOverage:    onOverage,
		nowFn:        nowFn,
		handlers:     make(map[string]PluginHandler),
	}
}

func (a *Activities) now() time.Time {
	if a != nil && a.nowFn != nil {
		return a.nowFn().UTC()
	}
	return time.Now().UTC()
}

func (a *Activities) Entitlements() *EntitlementCache {
	return a.entitlements
}

func (a *Activities) RegisterPlugin(h PluginHandler) {
	if a == nil || h == nil {
		return
	}
	pid := strings.ToLower(strings.TrimSpace(h.PluginID()))
	if pid == "" {
		return
	}
	a.mu.Lock()
	a.handlers[pid] = h
	a.mu.Unlock()
}

func (a *Activities) Plugin(pluginID string) PluginHandler {
	if a == nil {
		return nil
	}
	pid := strings.ToLower(strings.TrimSpace(pluginID))
	a.mu.RLock()
	h := a.handlers[pid]
	a.mu.RUnlock()
	return h
}

func (a *Activities) RegisteredPluginIDs() []string {
	if a == nil {
		return nil
	}
	a.mu.RLock()
	out := make([]string, 0, len(a.handlers))
	for pid := range a.handlers {
		out = append(out, pid)
	}
	a.mu.RUnlock()
	sort.Strings(out)
	return out
}

func (a *Activities) RegisterActivities(reg ActivityRegistrar) {
	reg.RegisterActivityWithOptions(a.AssembleSessionSnapshot, activity.RegisterOptions{
		Name: ActivityAssembleSessionSnapshot,
	})
	reg.RegisterActivityWithOptions(a.ResolveEntitledPlugins, activity.RegisterOptions{
		Name: ActivityResolveEntitledPlugins,
	})
	reg.RegisterActivityWithOptions(a.ExecutePlugin, activity.RegisterOptions{
		Name: ActivityExecutePlugin,
	})
	reg.RegisterActivityWithOptions(a.ReportPluginOverage, activity.RegisterOptions{
		Name: ActivityReportPluginOverage,
	})
	reg.RegisterActivityWithOptions(a.ListBackfillSessions, activity.RegisterOptions{
		Name: ActivityListBackfillSessions,
	})
}

// AssembleSessionSnapshot packages a completed session, records its monotonic watermark in
// session_publications, and stores the full JSON in GCS claim-check storage so Temporal
// workflow payloads stay tiny.
func (a *Activities) AssembleSessionSnapshot(ctx context.Context, in AssembleSessionInput) (SessionEnvelope, error) {
	RecordActivityHeartbeat(ctx, "assemble", in.OrgID, in.SessionID)
	orgID := strings.TrimSpace(in.OrgID)
	sessionID := NormalizeBaseSessionID(in.SessionID)
	if orgID == "" || sessionID == "" || a.db == nil {
		return SessionEnvelope{OrgID: orgID, SessionID: sessionID}, nil
	}

	now := a.now()
	runs, err := a.db.AllSessionRunsForOrg(ctx, orgID, sessionID)
	if err != nil {
		return SessionEnvelope{OrgID: orgID, SessionID: sessionID}, err
	}
	if len(runs) == 0 {
		if in.RequireQuietMS > 0 {
			return SessionEnvelope{OrgID: orgID, SessionID: sessionID}, nil
		}
		return SessionEnvelope{OrgID: orgID, SessionID: sessionID}, tenant.ErrNotFound
	}
	if in.RequireQuietMS > 0 {
		var latestAct time.Time
		for _, r := range runs {
			if !r.Finalized {
				return SessionEnvelope{OrgID: orgID, SessionID: sessionID, Published: false}, nil
			}
			if r.LastActivityUnix > 0 {
				if t := time.Unix(0, r.LastActivityUnix); t.After(latestAct) {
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
		quietDur := time.Duration(in.RequireQuietMS) * time.Millisecond
		if !latestAct.IsZero() && now.Sub(latestAct) < quietDur {
			return SessionEnvelope{OrgID: orgID, SessionID: sessionID, Published: false}, nil
		}
	}

	trigger := strings.TrimSpace(in.TriggerSource)
	if trigger == "" {
		trigger = TriggerAutoCompleted
	}
	target := strings.ToLower(strings.TrimSpace(in.TargetPlugin))
	depth := strings.ToLower(strings.TrimSpace(in.AnalysisDepth))

	// Short-circuit before reading manifests or listing GCS annotations when this
	// exact (run_count, latest_run_id) watermark is already published in Postgres.
	if !in.ForceNewRevision {
		latestRunID := runs[len(runs)-1].ID
		if prev, found, perr := a.db.GetSessionPublication(ctx, orgID, sessionID); perr == nil && found && prev.RunCount >= len(runs) && prev.LatestRunID == latestRunID {
			return SessionEnvelope{
				OrgID:           orgID,
				SessionID:       sessionID,
				SessionRevision: prev.SessionRevision,
				TriggerSource:   trigger,
				TargetPlugin:    target,
				AnalysisDepth:   depth,
				Published:       false,
			}, nil
		}
	}

	snap, pub, err := AssembleSessionSnapshotFromRuns(
		ctx, a.db, a.objs,
		orgID, orgID, sessionID,
		runs,
		trigger, target,
		"", "", "",
	)
	if err != nil {
		return SessionEnvelope{OrgID: orgID, SessionID: sessionID}, err
	}
	snap.AnalysisDepth = depth

	rev, published, err := a.db.RecordSessionPublication(ctx, pub, in.ForceNewRevision)
	if err != nil || !published {
		return SessionEnvelope{
			OrgID:           orgID,
			SessionID:       sessionID,
			SessionRevision: rev,
			TriggerSource:   trigger,
			TargetPlugin:    target,
			AnalysisDepth:   depth,
			Published:       false,
		}, err
	}
	snap.SessionRevision = rev

	env, err := StoreSnapshotEnvelope(ctx, snap, a.objs, now)
	if err != nil {
		return SessionEnvelope{}, err
	}
	env.DocID = strings.TrimSpace(in.DocID)
	env.SourceSessionIDs = in.SourceSessionIDs
	env.CustomFocus = strings.TrimSpace(in.CustomFocus)
	env.RequestedByEmail = strings.TrimSpace(in.RequestedByEmail)
	return env, nil
}

// ResolveEntitledPlugins returns the sorted list of active subscribed plugins for in.OrgID
// (optionally narrowed to in.TargetPlugin for single-plugin on-demand or backfill runs).
func (a *Activities) ResolveEntitledPlugins(ctx context.Context, in ResolveEntitlementsInput) ([]string, error) {
	orgID := strings.TrimSpace(in.OrgID)
	target := strings.ToLower(strings.TrimSpace(in.TargetPlugin))
	if orgID == "" || a.db == nil {
		return nil, nil
	}

	now := a.now()
	if in.ExternalReview && target != "" {
		if !tenant.IsExternalStepPlugin(target) {
			return nil, nil
		}
		if allowed, _ := a.db.IsExternalPluginReviewAllowed(ctx, orgID, target, "", now); !allowed {
			return nil, nil
		}
		a.mu.RLock()
		hasRegistered := len(a.handlers) > 0
		_, registered := a.handlers[target]
		a.mu.RUnlock()
		if hasRegistered && !registered {
			return nil, nil
		}
		return []string{target}, nil
	}
	subs, err := a.db.ListOrgPluginSubscriptions(ctx, orgID)
	if err != nil {
		return nil, err
	}

	var activeAll []string
	hasLastLookRow := false
	for _, s := range subs {
		pid := strings.ToLower(strings.TrimSpace(s.PluginID))
		if pid == tenant.PluginLastLook {
			hasLastLookRow = true
		}
		if s.Active(now) {
			if pid != "" {
				activeAll = append(activeAll, pid)
			}
		}
	}
	a.entitlements.SetOrgPlugins(orgID, activeAll)

	// Lever 1: Automatically evaluate LastLook for the org's first 5 pushed/PR sessions
	// when the org has never configured or disabled LastLook and still has included AI credits.
	autoLastLookEligible := false
	if !hasLastLookRow && (target == "" || target == tenant.PluginLastLook) {
		if org, oerr := a.db.Org(ctx, orgID); oerr == nil && org.AutoLastLookCount < 5 {
			if !org.AICreditsExhausted(now, tenant.PluginCreditCost(tenant.PluginLastLook)) {
				autoLastLookEligible = true
			}
		}
	}

	a.mu.RLock()
	hasRegistered := len(a.handlers) > 0
	var out []string
	seen := make(map[string]bool, len(activeAll)+1)
	for _, pid := range activeAll {
		if target != "" && pid != target {
			continue
		}
		// Never fan out on-demand-only plugins during automatic session completion sweeps.
		if target == "" && tenant.IsOnDemandOnlyPlugin(pid) {
			continue
		}
		if hasRegistered {
			if _, ok := a.handlers[pid]; !ok {
				continue
			}
		}
		if !seen[pid] {
			seen[pid] = true
			out = append(out, pid)
		}
	}
	if autoLastLookEligible && !seen[tenant.PluginLastLook] {
		if !hasRegistered {
			out = append(out, tenant.PluginLastLook)
		} else if _, ok := a.handlers[tenant.PluginLastLook]; ok {
			out = append(out, tenant.PluginLastLook)
		}
	}
	a.mu.RUnlock()

	sort.Strings(out)
	return out, nil
}

// ExecutePlugin invokes the registered Marketplace plugin handler inside a Temporal Activity.
func (a *Activities) ExecutePlugin(ctx context.Context, in PluginTaskInput) (PluginTaskResult, error) {
	pid := strings.ToLower(strings.TrimSpace(in.PluginID))
	RecordActivityHeartbeat(ctx, "execute_plugin", pid, in.Envelope.OrgID, in.Envelope.SessionID)

	h := a.Plugin(pid)
	if h == nil {
		return PluginTaskResult{
			PluginID:        pid,
			OrgID:           in.Envelope.OrgID,
			SessionID:       in.Envelope.SessionID,
			SessionRevision: in.Envelope.SessionRevision,
		}, nil
	}
	return h.HandleSession(ctx, in.Envelope)
}

// ReportPluginOverage reports 1 metered overage unit to Stripe for a completed plugin execution.
func (a *Activities) ReportPluginOverage(ctx context.Context, in ReportOverageInput) error {
	RecordActivityHeartbeat(ctx, "report_overage", in.PluginID, in.OrgID, in.SessionID)
	if a.onOverage == nil {
		return nil
	}
	return a.onOverage(ctx, in.Subscription, in.SessionID, in.SessionRevision)
}

// ListBackfillSessions finds finalized sessions in the last 7 days for in.OrgID so newly
// subscribed organizations immediately backfill recent completed sessions via Temporal.
func (a *Activities) ListBackfillSessions(ctx context.Context, in BackfillPluginInput) ([]string, error) {
	orgID := strings.TrimSpace(in.OrgID)
	if orgID == "" || a.db == nil {
		return nil, nil
	}
	maxSessions := in.MaxSessions
	if maxSessions <= 0 {
		maxSessions = 10
	}

	now := a.now()
	cutoff := now.Add(-Retention7Days)
	sinceNano := cutoff.UnixNano()

	type cand struct {
		sid    string
		finSec int64
	}
	byID := make(map[string]int64)

	if runs, err := a.db.ListRecentOrgRunsForMarketplace(ctx, orgID, sinceNano, 500); err == nil && len(runs) > 0 {
		normalized := make([]tenant.RunMeta, len(runs))
		for i, r := range runs {
			r.SessionID = NormalizeBaseSessionID(r.SessionID)
			normalized[i] = r
		}
		for _, g := range tenant.GroupRunsIntoSessions(normalized) {
			if g.Running || len(g.Runs) == 0 {
				continue
			}
			allFinal := true
			var latestSec int64
			for _, r := range g.Runs {
				if !r.Finalized {
					allFinal = false
					break
				}
				if t, ok := contract.ParseStepTime(r.FinalizedAt); ok && t.Unix() > latestSec {
					latestSec = t.Unix()
				} else if t, ok := contract.ParseStepTime(r.CreatedAt); ok && t.Unix() > latestSec {
					latestSec = t.Unix()
				}
				if r.LastActivityUnix > 0 {
					if sec := r.LastActivityUnix / int64(time.Second); sec > latestSec {
						latestSec = sec
					}
				}
			}
			if !allFinal {
				continue
			}
			if latestSec > 0 && latestSec < cutoff.Unix() {
				continue
			}
			if latestSec == 0 {
				latestSec = now.Unix()
			}
			byID[g.SessionID] = latestSec
		}
	}

	if pubs, err := a.db.MapSessionPublications(ctx, orgID); err == nil {
		for sid, pub := range pubs {
			if pub.LastFinalizedUnix < cutoff.Unix() {
				continue
			}
			if pub.LastFinalizedUnix > byID[sid] {
				byID[sid] = pub.LastFinalizedUnix
			}
		}
	}

	cands := make([]cand, 0, len(byID))
	for sid, sec := range byID {
		cands = append(cands, cand{sid: sid, finSec: sec})
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].finSec != cands[j].finSec {
			return cands[i].finSec > cands[j].finSec
		}
		return cands[i].sid < cands[j].sid
	})
	if len(cands) > maxSessions {
		cands = cands[:maxSessions]
	}
	out := make([]string, len(cands))
	for i, c := range cands {
		out[i] = c.sid
	}
	return out, nil
}
