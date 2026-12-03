package localserver

import (
	"context"
	"os"
	"strings"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
)

const (
	// DefaultStaleRunTimeout is the inactivity window after which an unfinalized
	// local run with no new frames, trace events, or heartbeats is auto-finalized.
	DefaultStaleRunTimeout = localStaleRunTimeout

	localStaleReapMinInterval = 10 * time.Second
	localStaleReaperMaxTick   = 2 * time.Minute
)

// ResolveStaleRunTimeout resolves the effective local stale-run timeout from
// explicit config, STEP23_STALE_RUN_TIMEOUT env var, or DefaultStaleRunTimeout.
// Negative explicit values or "0"/"off"/"false"/"disabled" disable reaping.
func ResolveStaleRunTimeout(explicit time.Duration, rawEnv string) time.Duration {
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

func clampLocalActivityTime(cand, latest, maxAllowed time.Time) time.Time {
	if cand.IsZero() || cand.After(maxAllowed) {
		return latest
	}
	if latest.IsZero() || cand.After(latest) {
		return cand
	}
	return latest
}

func localRunLastActivity(run RunRecord, frames []contract.StoredFrame, traces []StoredEvent, now time.Time) time.Time {
	maxAllowed := now.Add(5 * time.Minute)
	var latest time.Time
	if ct, ok := contract.ParseStepTime(run.CreatedAt); ok {
		latest = clampLocalActivityTime(ct, latest, maxAllowed)
	}
	if run.UpdatedUnix > 0 {
		latest = clampLocalActivityTime(time.Unix(0, run.UpdatedUnix).UTC(), latest, maxAllowed)
	}
	for _, f := range frames {
		if t, ok := contract.ParseStepTime(f.ReceivedAt); ok {
			latest = clampLocalActivityTime(t, latest, maxAllowed)
		}
		if t, ok := contract.ParseStepTime(f.Ts); ok {
			latest = clampLocalActivityTime(t, latest, maxAllowed)
		}
	}
	for _, ev := range traces {
		if t, ok := contract.ParseStepTime(ev.Ts); ok {
			end := t
			if ev.DurationMS > 0 {
				end = t.Add(time.Duration(ev.DurationMS) * time.Millisecond)
			}
			latest = clampLocalActivityTime(t, latest, maxAllowed)
			latest = clampLocalActivityTime(end, latest, maxAllowed)
		}
	}
	return latest
}

func inferLocalStaleOutcome(run RunRecord, traces []StoredEvent) (outcome, status, reason string) {
	if run.Killed {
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
			return contract.StepStatusCompleted, "COMPLETED", ""
		}
		break
	}
	return contract.StepStatusInactive, "INACTIVE_TIMEOUT", "Inactive timeout"
}

// ReapStaleRuns auto-finalizes open local runs that have seen no activity for at least timeout.
func (s *Store) ReapStaleRuns(ctx context.Context, timeout time.Duration, now time.Time) (int, error) {
	if timeout <= 0 {
		return 0, nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	rows, err := s.db.QueryContext(ctx, `SELECT `+runSelectCols+` FROM runs WHERE finalized = 0 ORDER BY updated_unix ASC LIMIT 100`)
	if err != nil {
		return 0, err
	}
	var openRuns []RunRecord
	for rows.Next() {
		r, serr := scanRun(rows)
		if serr != nil {
			_ = rows.Close()
			return 0, serr
		}
		openRuns = append(openRuns, r)
	}
	_ = rows.Close()
	if len(openRuns) == 0 {
		return 0, nil
	}

	reaped := 0
	for _, run := range openRuns {
		if ctx.Err() != nil {
			break
		}
		frames, _ := s.listFramesLocked(ctx, run.ID)
		traces, _ := s.listEventsLocked(ctx, run.ID)
		lastAct := localRunLastActivity(run, frames, traces, now)
		if lastAct.IsZero() || now.Sub(lastAct) < timeout {
			continue
		}
		outcome, status, reason := inferLocalStaleOutcome(run, traces)
		if _, ferr := s.finalizeRunLocked(ctx, run.ID, contract.FinalizeRequest{
			Outcome:     outcome,
			Status:      status,
			Reason:      reason,
			Killed:      run.Killed,
			FinalizedAt: lastAct.UTC().Format(time.RFC3339Nano),
		}); ferr == nil {
			reaped++
		}
	}
	return reaped, nil
}

// StartStaleRunReaper runs periodic stale-run finalization until ctx is canceled.
func (s *Server) StartStaleRunReaper(ctx context.Context) {
	if s == nil || s.staleTimeout <= 0 {
		return
	}
	interval := localStaleReaperMaxTick
	if half := s.staleTimeout / 2; half > 0 && half < interval {
		interval = half
	}
	if interval < 50*time.Millisecond {
		interval = 50 * time.Millisecond
	}
	go func() {
		if n, err := s.store.ReapStaleRuns(ctx, s.staleTimeout, time.Now().UTC()); err == nil && n > 0 {
			s.hub.invalidateProgressCal()
			s.hub.notify()
		}
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if n, err := s.store.ReapStaleRuns(ctx, s.staleTimeout, time.Now().UTC()); err == nil && n > 0 {
					s.hub.invalidateProgressCal()
					s.hub.notify()
				}
			}
		}
	}()
}

// maybeReapStale runs a rate-limited stale-run sweep on read endpoints so abandoned
// runs (e.g. deleted conversations) are reaped promptly even between background ticks.
func (s *Server) maybeReapStale(ctx context.Context) {
	if s == nil || s.staleTimeout <= 0 {
		return
	}
	minInterval := localStaleReapMinInterval
	if half := s.staleTimeout / 2; half > 0 && half < minInterval {
		minInterval = half
	}
	now := time.Now().UTC()
	s.staleReapMu.Lock()
	if !s.lastStaleReap.IsZero() && now.Sub(s.lastStaleReap) < minInterval {
		s.staleReapMu.Unlock()
		return
	}
	s.lastStaleReap = now
	s.staleReapMu.Unlock()

	if n, err := s.store.ReapStaleRuns(ctx, s.staleTimeout, now); err == nil && n > 0 {
		s.hub.invalidateProgressCal()
		s.hub.notify()
	}
}

func resolveLocalStaleEnv() string {
	return os.Getenv("STEP23_STALE_RUN_TIMEOUT")
}
