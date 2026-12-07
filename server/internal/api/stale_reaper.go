package api

import (
	"context"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

const (
	// DefaultStaleRunTimeout is the inactivity window after which an unfinalized
	// run with no new frames, commands, or OTLP trace events is auto-finalized.
	// Matches the 23step capture daemon's default --max-duration 30m.
	DefaultStaleRunTimeout = 30 * time.Minute

	staleOrgCheckMinInterval = 10 * time.Second
	staleReaperMaxTick       = 2 * time.Minute
)

func resolveStaleRunTimeout(explicit time.Duration, rawEnv string) time.Duration {
	if explicit < 0 {
		return 0
	}
	if explicit > 0 {
		return explicit
	}
	s := strings.TrimSpace(rawEnv)
	if s != "" {
		if s == "0" || strings.EqualFold(s, "off") || strings.EqualFold(s, "false") || strings.EqualFold(s, "disabled") {
			return 0
		}
		if d, err := time.ParseDuration(s); err == nil {
			if d <= 0 {
				return 0
			}
			return d
		}
	}
	return DefaultStaleRunTimeout
}

// clampActivityTime discards bogus far-future client timestamps (> now + 5m) so
// clock skew on a client hook cannot keep an abandoned run open forever.
func clampActivityTime(cand, latest, maxAllowed time.Time) time.Time {
	if cand.IsZero() || cand.After(maxAllowed) {
		return latest
	}
	if latest.IsZero() || cand.After(latest) {
		return cand
	}
	return latest
}

// lastRunActivityTime returns the latest recorded activity timestamp across the
// run creation time, stored frame sidecars, recorded shell commands, and OTLP
// trace events.
func lastRunActivityTime(run tenant.RunMeta, man contract.Manifest, cmds []tenant.Command, traces []tenant.TraceEvent, now time.Time) time.Time {
	maxAllowed := now.Add(5 * time.Minute)
	var latest time.Time

	if t, ok := contract.ParseStepTime(run.CreatedAt); ok {
		latest = clampActivityTime(t, latest, maxAllowed)
	}
	if t, ok := contract.ParseStepTime(man.CreatedAt); ok {
		latest = clampActivityTime(t, latest, maxAllowed)
	}
	for _, f := range man.Frames {
		if t, ok := contract.ParseStepTime(f.ReceivedAt); ok {
			latest = clampActivityTime(t, latest, maxAllowed)
		}
		if t, ok := contract.ParseStepTime(f.Ts); ok {
			latest = clampActivityTime(t, latest, maxAllowed)
		}
	}
	for _, c := range cmds {
		if t, ok := contract.ParseStepTime(c.ReceivedAt); ok {
			latest = clampActivityTime(t, latest, maxAllowed)
		}
		if t, ok := contract.ParseStepTime(c.StartedAt); ok {
			end := t
			if c.DurationMS != nil && *c.DurationMS > 0 {
				end = t.Add(time.Duration(*c.DurationMS) * time.Millisecond)
			}
			latest = clampActivityTime(t, latest, maxAllowed)
			latest = clampActivityTime(end, latest, maxAllowed)
		}
	}
	for _, te := range traces {
		if t, ok := contract.ParseStepTime(te.Ts); ok {
			end := t
			if te.DurationMS > 0 {
				end = t.Add(time.Duration(te.DurationMS) * time.Millisecond)
			}
			latest = clampActivityTime(t, latest, maxAllowed)
			latest = clampActivityTime(end, latest, maxAllowed)
		}
	}
	return latest
}

func inferAutoFinalizeOutcome(run tenant.RunMeta, man contract.Manifest, traces []tenant.TraceEvent, defaultStatus, defaultReason string) (outcome, status, reason string) {
	if run.Killed || man.Killed {
		return contract.StepStatusStoppedByUser, "KILLED", "Killed"
	}
	cTraces := make([]contract.TraceEvent, 0, len(traces))
	for _, te := range traces {
		cTraces = append(cTraces, contract.TraceEvent{
			Kind:   te.Kind,
			Status: te.Status,
			Text:   te.Text,
			Result: te.Result,
		})
	}
	if st, _, det := contract.ResolveStepStatus(true, "", "", cTraces); st == contract.StepStatusQuotaExceeded || st == contract.StepStatusError || st == contract.StepStatusStoppedByUser {
		return st, "", det
	}
	for i := len(traces) - 1; i >= 0; i-- {
		if traces[i].Kind == "session" {
			continue
		}
		if traces[i].Kind == "assistant_response" && strings.TrimSpace(traces[i].Text) != "" {
			return contract.StepStatusCompleted, "", ""
		}
		break
	}
	// Frames without a clean daemon finalize are not completed. A crash or an
	// idle process that stopped heartbeating is an inactive timeout.
	if len(man.Frames) > 0 && !hasHookEvent(traces) {
		detail := defaultReason
		if strings.TrimSpace(detail) == "" {
			detail = "Inactive timeout"
		}
		return contract.StepStatusInactive, "INACTIVE_TIMEOUT", detail
	}
	return contract.StepStatusStoppedByUser, defaultStatus, defaultReason
}

func hasHookEvent(traces []tenant.TraceEvent) bool {
	for _, te := range traces {
		if te.Kind != "" && te.Kind != "session" {
			return true
		}
	}
	return false
}

func (s *Server) reapCandidateRun(ctx context.Context, run tenant.RunMeta, now time.Time) (contract.Manifest, bool) {
	if s == nil || s.accounts == nil || s.store == nil || s.staleRunTimeout <= 0 || run.Finalized || run.ID == "" || run.OrgID == "" {
		return contract.Manifest{}, false
	}
	p := tenant.Principal{
		OrgID:  run.OrgID,
		Email:  run.OwnerEmail,
		Scopes: map[string]bool{tenant.ScopeRead: true, tenant.ScopeWrite: true},
	}
	man, err := s.manifest(ctx, run.ID)
	if err != nil {
		return contract.Manifest{}, false
	}
	if man.Finalized {
		// Heal DB/manifest drift if manifest.json already exists in object storage.
		_ = s.accounts.MarkFinal(ctx, p, run.ID)
		s.syncFinalizedManifest(ctx, run.OrgID, run.ID, man)
		return man, true
	}

	cmds, _ := s.accounts.ListCommands(ctx, run.OrgID, run.ID)
	traces, _ := s.accounts.ListTraceEvents(ctx, run.OrgID, run.ID)
	return s.reapCandidateRunWithData(ctx, run, man, cmds, traces, now)
}

func (s *Server) reapCandidateRunWithData(ctx context.Context, run tenant.RunMeta, man contract.Manifest, cmds []tenant.Command, traces []tenant.TraceEvent, now time.Time) (contract.Manifest, bool) {
	if s == nil || s.accounts == nil || s.store == nil || s.staleRunTimeout <= 0 || run.Finalized || run.ID == "" || run.OrgID == "" {
		return contract.Manifest{}, false
	}
	p := tenant.Principal{
		OrgID:  run.OrgID,
		Email:  run.OwnerEmail,
		Scopes: map[string]bool{tenant.ScopeRead: true, tenant.ScopeWrite: true},
	}
	if man.Finalized {
		// Heal DB/manifest drift if manifest.json already exists in object storage.
		_ = s.accounts.MarkFinal(ctx, p, run.ID)
		s.syncFinalizedManifest(ctx, run.OrgID, run.ID, man)
		return man, true
	}
	lastAct := lastRunActivityTime(run, man, cmds, traces, now)
	if !lastAct.IsZero() && now.Sub(lastAct) < s.staleRunTimeout {
		s.accounts.TouchRunLastActivity(ctx, run.OrgID, run.ID, lastAct.UnixNano())
		return contract.Manifest{}, false
	}
	if beat := s.heartbeatTime(ctx, run.ID); beat.After(lastAct) {
		lastAct = beat
		if !lastAct.IsZero() && now.Sub(lastAct) < s.staleRunTimeout {
			s.accounts.TouchRunLastActivity(ctx, run.OrgID, run.ID, lastAct.UnixNano())
			return contract.Manifest{}, false
		}
	}

	finAt := lastAct
	if finAt.IsZero() {
		finAt = now
	}
	outcome, status, reason := inferAutoFinalizeOutcome(run, man, traces, "INACTIVE_TIMEOUT", "Inactive timeout")
	finalMan, ferr := s.finalizeRunWithMeta(ctx, p, run.ID, contract.FinalizeRequest{
		Outcome:     outcome,
		Status:      status,
		Reason:      reason,
		Killed:      run.Killed || man.Killed,
		FinalizedAt: finAt.UTC().Format(time.RFC3339Nano),
	})
	if ferr != nil {
		return contract.Manifest{}, false
	}
	log.Printf("auto-finalized stale run %s (org=%s outcome=%s last_activity=%s)", run.ID, run.OrgID, finalMan.Outcome, finAt.UTC().Format(time.RFC3339))
	return finalMan, true
}

// maybeReapSingleRunWithData checks one unfinalized run using already-loaded manifest,
// commands, and trace events to avoid re-listing frame sidecars or repeating DB queries.
func (s *Server) maybeReapSingleRunWithData(ctx context.Context, run tenant.RunMeta, man contract.Manifest, cmds []tenant.Command, traces []tenant.TraceEvent, now time.Time) (contract.Manifest, bool) {
	if s == nil || s.accounts == nil || s.staleRunTimeout <= 0 || run.Finalized || man.Finalized || !contract.ValidRunID(run.ID) || run.OrgID == "" {
		return contract.Manifest{}, false
	}
	if run.CreatedUnix > 0 && now.Add(-s.staleRunTimeout).UnixNano() <= run.CreatedUnix {
		return contract.Manifest{}, false
	}
	return s.reapCandidateRunWithData(ctx, run, man, cmds, traces, now)
}

// maybeReapSingleRun checks one unfinalized run on direct view/API/MCP access
// and auto-finalizes it immediately if its last activity is older than staleRunTimeout.
func (s *Server) maybeReapSingleRun(ctx context.Context, orgID, runID string, now time.Time) (contract.Manifest, bool) {
	if s == nil || s.accounts == nil || s.staleRunTimeout <= 0 || !contract.ValidRunID(runID) {
		return contract.Manifest{}, false
	}
	if orgID == "" {
		if storedRun, err := s.cachedStoredRun(ctx, runID); err == nil {
			orgID = storedRun.OrgID
		}
	}
	if orgID == "" {
		return contract.Manifest{}, false
	}
	run, err := s.accounts.GetRun(ctx, tenant.Principal{
		OrgID:  orgID,
		Scopes: map[string]bool{tenant.ScopeRead: true},
	}, runID)
	if err != nil || run.Finalized {
		return contract.Manifest{}, false
	}
	if run.CreatedUnix > 0 && now.Add(-s.staleRunTimeout).UnixNano() <= run.CreatedUnix {
		return contract.Manifest{}, false
	}
	return s.reapCandidateRun(ctx, run, now)
}

// reapStaleOrgRuns sweeps unfinalized runs in orgID that have been inactive for
// at least s.staleRunTimeout. Rate-limited per org so callers incur near-zero
// overhead when no runs are stale.
func (s *Server) reapStaleOrgRuns(ctx context.Context, orgID string, now time.Time) int {
	if s == nil || s.accounts == nil || s.staleRunTimeout <= 0 || orgID == "" {
		return 0
	}
	minInterval := staleOrgCheckMinInterval
	if half := s.staleRunTimeout / 2; half < minInterval {
		minInterval = half
	}
	if s.runCache != nil {
		s.runCache.mu.Lock()
		if s.runCache.closed {
			s.runCache.mu.Unlock()
			return 0
		}
		if last, ok := s.runCache.lastStaleReap[orgID]; ok && now.Sub(last) < minInterval {
			s.runCache.mu.Unlock()
			return 0
		}
		s.runCache.lastStaleReap[orgID] = now
		s.runCache.mu.Unlock()
	}
	return s.sweepStaleOrgRunsNow(ctx, orgID, now)
}

// scheduleStaleOrgReap triggers a rate-limited background sweep of stale
// unfinalized runs in orgID so UI list/dashboard/live endpoints never block on
// object-storage sidecar or manifest I/O.
func (s *Server) scheduleStaleOrgReap(orgID string, now time.Time) {
	if s == nil || s.accounts == nil || s.runCache == nil || s.staleRunTimeout <= 0 || orgID == "" {
		return
	}
	minInterval := staleOrgCheckMinInterval
	if half := s.staleRunTimeout / 2; half < minInterval {
		minInterval = half
	}
	s.runCache.mu.Lock()
	if s.runCache.closed || s.runCache.staleReapRunning[orgID] {
		s.runCache.mu.Unlock()
		return
	}
	if last, ok := s.runCache.lastStaleReap[orgID]; ok && now.Sub(last) < minInterval {
		s.runCache.mu.Unlock()
		return
	}
	s.runCache.lastStaleReap[orgID] = now
	s.runCache.staleReapRunning[orgID] = true
	s.runCache.bgWG.Add(1)
	s.runCache.mu.Unlock()

	stopCh := s.reaperStop
	go func() {
		defer s.runCache.bgWG.Done()
		defer func() {
			s.runCache.mu.Lock()
			delete(s.runCache.staleReapRunning, orgID)
			s.runCache.mu.Unlock()
		}()
		if stopCh != nil {
			select {
			case <-stopCh:
				return
			case <-time.After(25 * time.Millisecond):
			}
		} else {
			time.Sleep(25 * time.Millisecond)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		done := make(chan struct{})
		if stopCh != nil {
			go func() {
				select {
				case <-stopCh:
					cancel()
				case <-done:
				}
			}()
		}
		s.sweepStaleOrgRunsNow(ctx, orgID, now)
		close(done)
		cancel()
	}()
}

func (s *Server) sweepStaleOrgRunsNow(ctx context.Context, orgID string, now time.Time) int {
	cutoff := now.Add(-s.staleRunTimeout).UnixNano()
	candidates, err := s.accounts.ListCandidateStaleRuns(ctx, orgID, cutoff, 50)
	if err != nil || len(candidates) == 0 {
		return 0
	}
	var reaped atomic.Int64
	sem := make(chan struct{}, manifestFetchPar)
	var wg sync.WaitGroup
	for _, run := range candidates {
		if ctx.Err() != nil {
			break
		}
		run := run
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if ctx.Err() != nil {
				return
			}
			if _, ok := s.reapCandidateRun(ctx, run, now); ok {
				reaped.Add(1)
			}
		}()
	}
	wg.Wait()
	reapedCount := int(reaped.Load())
	if reapedCount > 0 && s.runCache != nil {
		// Allow another batch immediately on the next check if >= 50 stale runs existed.
		if len(candidates) >= 50 {
			s.runCache.mu.Lock()
			delete(s.runCache.lastStaleReap, orgID)
			s.runCache.mu.Unlock()
		}
	}
	return reapedCount
}

func (s *Server) sweepAllStaleOrgs(ctx context.Context, now time.Time) {
	if s == nil || s.accounts == nil || s.staleRunTimeout <= 0 {
		return
	}
	cutoff := now.Add(-s.staleRunTimeout).UnixNano()
	orgs, err := s.accounts.ListOrgsWithCandidateStaleRuns(ctx, cutoff, 32)
	if err != nil || len(orgs) == 0 {
		return
	}
	for _, orgID := range orgs {
		if ctx.Err() != nil {
			return
		}
		candidates, cerr := s.accounts.ListCandidateStaleRuns(ctx, orgID, cutoff, 50)
		if cerr != nil {
			continue
		}
		for _, run := range candidates {
			if ctx.Err() != nil {
				return
			}
			s.reapCandidateRun(ctx, run, now)
		}
	}
}

func (s *Server) startStaleRunReaper() {
	if s == nil || s.runCache == nil || s.staleRunTimeout <= 0 {
		return
	}
	interval := staleReaperMaxTick
	if half := s.staleRunTimeout / 2; half > 0 && half < interval {
		interval = half
	}
	if interval < 50*time.Millisecond {
		interval = 50 * time.Millisecond
	}
	stopCh := make(chan struct{})
	s.reaperStop = stopCh
	s.runCache.bgWG.Add(1)
	go func() {
		defer s.runCache.bgWG.Done()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-stopCh:
				return
			case <-ticker.C:
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				done := make(chan struct{})
				go func() {
					select {
					case <-stopCh:
						cancel()
					case <-done:
					}
				}()
				s.sweepAllStaleOrgs(ctx, time.Now().UTC())
				close(done)
				cancel()
			}
		}
	}()
}
