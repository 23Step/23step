package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/23Step/23step-client/cli/internal/client"
	"github.com/23Step/23step-client/cli/internal/contract"
)

// FeedbackTracker polls the API for live review comments and pins on the active
// step and serves unseen items over the daemon's local Unix socket.
type FeedbackTracker struct {
	cl             *client.Client
	runID          string
	stepURL        string
	stateDir       string
	includeSession bool

	mu          sync.Mutex
	pollSem     chan struct{}
	items       []contract.FeedbackItem
	prSync      *contract.PRSyncInfo
	prSyncState string
	seen        map[string]bool
	seenList    []string
	lastPoll    time.Time
	lastSeq     int64
}

type seenStateFile struct {
	Seen []string `json:"seen"`
}

func NewFeedbackTracker(cl *client.Client, stateDir, runID, stepURL string, includeSession bool) *FeedbackTracker {
	ft := &FeedbackTracker{
		cl:             cl,
		runID:          runID,
		stepURL:        stepURL,
		stateDir:       stateDir,
		includeSession: includeSession,
		pollSem:        make(chan struct{}, 1),
		seen:           make(map[string]bool),
		lastSeq:        -1,
	}
	ft.loadSeen()
	return ft
}

func FeedbackSeenPath(stateDir string) string {
	return filepath.Join(stateDir, "feedback_seen.json")
}

func (ft *FeedbackTracker) loadSeen() {
	if ft == nil || ft.stateDir == "" {
		return
	}
	raw, err := os.ReadFile(FeedbackSeenPath(ft.stateDir))
	if err != nil {
		return
	}
	var st seenStateFile
	if json.Unmarshal(raw, &st) != nil {
		return
	}
	for _, id := range st.Seen {
		if id != "" && !ft.seen[id] {
			ft.seen[id] = true
			ft.seenList = append(ft.seenList, id)
		}
	}
}

func (ft *FeedbackTracker) saveSeenLocked() {
	if ft == nil || ft.stateDir == "" {
		return
	}
	if len(ft.seenList) > 2000 {
		trimmed := ft.seenList[len(ft.seenList)-1500:]
		nextMap := make(map[string]bool, len(trimmed))
		for _, id := range trimmed {
			nextMap[id] = true
		}
		ft.seenList = trimmed
		ft.seen = nextMap
	}
	raw, err := json.Marshal(seenStateFile{Seen: ft.seenList})
	if err != nil {
		return
	}
	_ = os.MkdirAll(ft.stateDir, 0o700)
	path := FeedbackSeenPath(ft.stateDir)
	tmp := path + ".tmp"
	if os.WriteFile(tmp, raw, 0o600) == nil {
		_ = os.Rename(tmp, path)
	}
}

// Run polls the API periodically in the background until ctx is cancelled.
func (ft *FeedbackTracker) Run(ctx context.Context, interval time.Duration) {
	if ft == nil || ft.cl == nil || ft.runID == "" {
		return
	}
	if interval <= 0 {
		interval = 1500 * time.Millisecond
	}
	initCtx, initCancel := context.WithTimeout(ctx, 10*time.Second)
	_ = ft.Refresh(initCtx)
	initCancel()
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			_ = ft.Refresh(pctx)
			cancel()
		}
	}
}

// Retarget points the tracker at a new run after the daemon finalizes one.
func (ft *FeedbackTracker) Retarget(runID, stepURL string) {
	if ft == nil {
		return
	}
	ft.mu.Lock()
	ft.runID = runID
	ft.stepURL = stepURL
	ft.lastPoll = time.Time{}
	ft.lastSeq = -1
	ft.mu.Unlock()
}

// Refresh fetches the latest feedback items from the API.
func (ft *FeedbackTracker) Refresh(ctx context.Context) error {
	if ft == nil || ft.cl == nil {
		return nil
	}
	ft.mu.Lock()
	runID := ft.runID
	sinceSeq := ft.lastSeq
	prSyncState := ft.prSyncState
	ft.mu.Unlock()
	if runID == "" {
		return nil
	}
	select {
	case ft.pollSem <- struct{}{}:
		defer func() { <-ft.pollSem }()
	case <-ctx.Done():
		return ctx.Err()
	}

	resp, serverSeq, serverPRState, modified, err := ft.cl.GetFeedbackWithPRSyncState(ctx, runID, ft.includeSession, sinceSeq, prSyncState)
	if err != nil {
		return err
	}
	ft.mu.Lock()
	defer ft.mu.Unlock()
	if serverSeq >= 0 {
		ft.lastSeq = serverSeq
	}
	if serverPRState != "" {
		ft.prSyncState = serverPRState
		if serverPRState == "off" {
			ft.prSync = nil
		}
	}
	if modified {
		if resp.StepURL != "" {
			ft.stepURL = resp.StepURL
		}
		ft.items = resp.Items
		ft.prSync = resp.PRSync
		if resp.PRSync != nil && resp.PRSync.State != "" {
			ft.prSyncState = resp.PRSync.State
		}
	}
	ft.lastPoll = time.Now()
	return nil
}

// PRSync returns the latest structured PR Sync state fetched by this tracker.
func (ft *FeedbackTracker) PRSync() (*contract.PRSyncInfo, string) {
	if ft == nil {
		return nil, ""
	}
	ft.mu.Lock()
	defer ft.mu.Unlock()
	if ft.prSync == nil {
		return nil, ft.prSyncState
	}
	cp := *ft.prSync
	return &cp, ft.prSyncState
}

// Collect returns unseen feedback items. When consume is true, returned items
// are marked as seen so subsequent before-hooks only receive newly added items.
func (ft *FeedbackTracker) Collect(ctx context.Context, consume bool) (string, string, []contract.FeedbackItem, error) {
	if ft == nil {
		return "", "", []contract.FeedbackItem{}, nil
	}
	ft.mu.Lock()
	stale := time.Since(ft.lastPoll) > 200*time.Millisecond
	ft.mu.Unlock()

	var refreshErr error
	if stale {
		rctx, cancel := context.WithTimeout(ctx, 1200*time.Millisecond)
		refreshErr = ft.Refresh(rctx)
		cancel()
	}

	ft.mu.Lock()
	defer ft.mu.Unlock()
	// Reload seen file in case an external process updated it.
	ft.loadSeen()

	out := make([]contract.FeedbackItem, 0)
	changed := false
	for _, it := range ft.items {
		if it.ID == "" || ft.seen[it.ID] {
			continue
		}
		if it.StepURL == "" && ft.stepURL != "" {
			it.StepURL = ft.stepURL
		}
		out = append(out, it)
		if consume {
			ft.seen[it.ID] = true
			ft.seenList = append(ft.seenList, it.ID)
			changed = true
		}
	}
	if changed {
		ft.saveSeenLocked()
	}
	return ft.runID, ft.stepURL, out, refreshErr
}
