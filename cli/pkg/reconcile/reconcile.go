// Package reconcile synchronizes local agent persistence stores (Antigravity,
// Cursor, Claude Code, OpenAI Codex, Gemini CLI, Cline, and Grok Bot) with the
// 23step server so Sessions, Runs, and Steps are eventually consistent.
package reconcile

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/23Step/23step/cli/pkg/client"
	"github.com/23Step/23step/cli/pkg/contract"
)

const (
	DefaultInterval            = 15 * time.Second
	DefaultLookback            = 20 * time.Minute
	upgradeLookback            = 24 * time.Hour
	defaultOpenRefreshInterval = 2 * time.Minute
	maxIdleLoopInterval        = 2 * time.Minute
	maxBatchSessions           = 4
	stateRetentionDays         = 7
	stateSchemaVersion         = 3
	// Grace windows before finalizing an open server run whose local conversation
	// store no longer contains it (e.g. deleted from Antigravity/IDE without a Stop hook).
	deletedConvMinAge  = 15 * time.Second
	vanishedConvMinAge = 2 * time.Minute
)

// Options configures one reconciliation pass or a continuous watch loop.
type Options struct {
	API                 string
	Token               string
	TokenSource         client.TokenSource
	Hostname            string
	StateDir            string
	Interval            time.Duration
	IdleExit            time.Duration
	Lookback            time.Duration
	OpenRefreshInterval time.Duration
	EnableLaunches      bool
	DisableLaunches     bool
	AllowFullAuto       bool
	AllowedWorkspaces   []string
	MachineID           string
	DisablePIIRedaction bool
	CLIVersion          string

	// Explicit path overrides (primarily for hermetic tests).
	Hermetic                  bool
	EnableLaunchesInHermetic  bool
	LaunchHomeDir             string
	LaunchLogDir              string
	LaunchLookPath            func(string) (string, error)
	AgySummaryDB              string
	AgyBrainDir               string
	GeminiTmpDir              string
	CursorStateDB             string
	CursorSearchDB            string
	CursorTrackingDB          string
	CursorWorkspaceStorageDir string
	CursorTranscriptsDir      string
	ClaudeProjectsDir         string
	CodexDir                  string
	CodexSessionsDir          string
	ClineDir                  string
	GrokBotDir                string
	HookTempDir               string
}

// Stats summarizes a single RunOnce reconciliation pass.
type Stats struct {
	SkippedLocked     bool `json:"skipped_locked,omitempty"`
	OpenServerRuns    int  `json:"open_server_runs"`
	SessionsInspected int  `json:"sessions_inspected"`
	SessionsSent      int  `json:"sessions_sent"`
	SessionsUpdated   int  `json:"sessions_updated"`
	RunsCreated       int  `json:"runs_created"`
	RunsUpdated       int  `json:"runs_updated"`
	RunsFinalized     int  `json:"runs_finalized"`
	StepsInserted     int  `json:"steps_inserted"`
	StepsEnriched     int  `json:"steps_enriched"`
	LaunchesClaimed   int  `json:"launches_claimed,omitempty"`
	LaunchesStarted   int  `json:"launches_started,omitempty"`
}

type persistedState struct {
	SchemaVersion  int               `json:"schema_version,omitempty"`
	LastSweepAt    string            `json:"last_sweep_at"`
	SessionDigests map[string]string `json:"session_digests,omitempty"`
	UpdatedAtMap   map[string]int64  `json:"updated_at_unix,omitempty"`
}

// DefaultStateDir resolves the directory used for the singleton reconciler lock
// and watermark state.
func DefaultStateDir() string {
	if env := strings.TrimSpace(os.Getenv("STEP23_RECONCILE_STATE_DIR")); env != "" {
		home, _ := os.UserHomeDir()
		return expandHome(env, home)
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_DATA_HOME")); xdg != "" {
		return filepath.Join(xdg, "23step", "reconcile")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".local", "share", "23step", "reconcile")
	}
	return filepath.Join(os.TempDir(), fmt.Sprintf("23step-reconcile-%d", os.Getuid()))
}

func resolveHostname(explicit string) string {
	if h := contract.CleanHostname(explicit); h != "" {
		return h
	}
	if h := contract.CleanHostname(os.Getenv("STEP23_HOSTNAME")); h != "" {
		return h
	}
	if raw, err := os.Hostname(); err == nil {
		return contract.CleanHostname(raw)
	}
	return ""
}

func apiEndpointHash(apiURL string) string {
	norm := strings.ToLower(strings.TrimRight(strings.TrimSpace(apiURL), "/"))
	sum := sha256.Sum256([]byte(norm))
	return hex.EncodeToString(sum[:6])
}

// RunOnce performs one non-blocking reconciliation pass across Antigravity,
// Cursor, Claude Code, Gemini CLI, and Grok Bot. If another reconciler process
// already holds the lock for the same API endpoint, RunOnce returns immediately
// with Stats{SkippedLocked: true}.
func RunOnce(ctx context.Context, opt Options) (Stats, error) {
	if strings.TrimSpace(opt.API) == "" || (strings.TrimSpace(opt.Token) == "" && opt.TokenSource == nil) {
		return Stats{}, fmt.Errorf("api and token are required")
	}
	stateDir := strings.TrimSpace(opt.StateDir)
	if stateDir == "" {
		stateDir = DefaultStateDir()
	}
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return Stats{}, err
	}

	epHash := apiEndpointHash(opt.API)
	lockPath := filepath.Join(stateDir, "reconcile-"+epHash+".lock")
	lk, acquired, err := tryAcquireLock(lockPath)
	if err != nil {
		return Stats{}, err
	}
	if !acquired {
		return Stats{SkippedLocked: true}, nil
	}
	defer lk.Release()

	return runOnceLocked(ctx, opt, stateDir, epHash)
}

// RunLoop runs periodic reconciliation passes while holding a singleton lock,
// optionally exiting cleanly after opt.IdleExit when there are zero open server
// runs and zero recent session changes.
func RunLoop(ctx context.Context, opt Options) error {
	if strings.TrimSpace(opt.API) == "" || (strings.TrimSpace(opt.Token) == "" && opt.TokenSource == nil) {
		return fmt.Errorf("api and token are required")
	}
	stateDir := strings.TrimSpace(opt.StateDir)
	if stateDir == "" {
		stateDir = DefaultStateDir()
	}
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return err
	}
	epHash := apiEndpointHash(opt.API)
	lockPath := filepath.Join(stateDir, "reconcile-"+epHash+".lock")
	lk, acquired, err := tryAcquireLock(lockPath)
	if err != nil {
		return err
	}
	if !acquired {
		// Another reconciler daemon is already active for this API endpoint.
		return nil
	}
	defer lk.Release()

	interval := opt.Interval
	if interval <= 0 {
		interval = DefaultInterval
	}
	maxIdle := maxIdleLoopInterval
	if interval > maxIdle {
		maxIdle = interval
	}
	if opt.IdleExit > 0 && opt.IdleExit/2 < maxIdle {
		maxIdle = opt.IdleExit / 2
		if maxIdle < interval {
			maxIdle = interval
		}
	}
	curInterval := interval
	lastActive := time.Now()

	for {
		if ctx.Err() != nil {
			return nil
		}
		st, _ := runOnceLocked(ctx, opt, stateDir, epHash)
		active := st.OpenServerRuns > 0 || st.SessionsSent > 0 || st.RunsFinalized > 0 || st.RunsCreated > 0 || st.StepsInserted > 0 || st.LaunchesClaimed > 0 || st.LaunchesStarted > 0
		if active {
			lastActive = time.Now()
		} else if opt.IdleExit > 0 && time.Since(lastActive) >= opt.IdleExit {
			return nil
		}
		curInterval = NextIdleInterval(curInterval, interval, maxIdle, active)

		timer := time.NewTimer(curInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
	}
}

// NextIdleInterval returns the next reconciliation loop delay: it resets to base
// whenever activity is observed and backs off exponentially up to maxInterval
// when idle so idle machines do not poll GET /runs/reconcile/open every 15s.
func NextIdleInterval(cur, base, maxInterval time.Duration, active bool) time.Duration {
	if base <= 0 {
		base = DefaultInterval
	}
	if maxInterval < base {
		maxInterval = base
	}
	if active {
		return base
	}
	if cur < base {
		cur = base
	}
	next := cur * 2
	if next > maxInterval {
		return maxInterval
	}
	return next
}

func runOnceLocked(ctx context.Context, opt Options, stateDir, epHash string) (Stats, error) {
	var stats Stats
	now := time.Now().UTC()
	host := resolveHostname(opt.Hostname)
	var cl *client.Client
	if opt.TokenSource != nil {
		cl = client.NewWithSource(opt.API, opt.TokenSource)
	} else {
		cl = client.New(opt.API, opt.Token)
	}

	statePath := filepath.Join(stateDir, "state-"+epHash+".json")
	pState := loadPersistedState(statePath)
	schemaUpgrade := pState.SchemaVersion < stateSchemaVersion
	if schemaUpgrade {
		pState.SessionDigests = make(map[string]string)
	}

	lookback := opt.Lookback
	if lookback <= 0 {
		if schemaUpgrade && pState.LastSweepAt != "" {
			lookback = upgradeLookback
		} else {
			lookback = DefaultLookback
		}
	}
	cutoff := now.Add(-lookback)
	if !schemaUpgrade && pState.LastSweepAt != "" {
		if prevT, ok := contract.ParseStepTime(pState.LastSweepAt); ok {
			// Overlap by 2 minutes so delayed DB flushes / WAL commits are never missed.
			withOverlap := prevT.Add(-2 * time.Minute)
			if withOverlap.After(cutoff) && withOverlap.Before(now) {
				cutoff = withOverlap
			}
		}
	}

	forcedConvIDs := make(map[string]bool)
	openSessionIDs := make(map[string]bool)
	openConvIDs := make(map[string]bool)
	var openRunsList []contract.OpenReconcileRun
	localRunBySession := make(map[string]string)
	activeLocalSessions := make(map[string]bool)
	activeLocalConvs := make(map[string]bool)
	localKnownSessions := make(map[string]bool)
	localKnownConvs := make(map[string]bool)
	deletedLocalSessions := make(map[string]bool)
	deletedLocalConvs := make(map[string]bool)

	// 1. Fetch currently open (finalized=0) runs on the server so we ALWAYS reconcile
	// stuck/open runs even if they were created hours or days before `cutoff`.
	if openResp, err := cl.OpenReconcileRuns(ctx, host); err == nil {
		stats.OpenServerRuns = len(openResp.Runs)
		openRunsList = openResp.Runs
		for _, r := range openResp.Runs {
			if r.SessionID != "" {
				openSessionIDs[r.SessionID] = true
				if cid := extractConvIDFromSessionID(r.SessionID); cid != "" {
					forcedConvIDs[cid] = true
					openConvIDs[cid] = true
				}
			}
			if r.ConversationID != "" {
				forcedConvIDs[r.ConversationID] = true
				openConvIDs[r.ConversationID] = true
			}
		}
	}

	// 1b. Heartbeat this host daemon and claim/spawn any pending CLI session launches.
	// Remote launches are strictly opt-in (EnableLaunches=true and DisableLaunches=false).
	if opt.EnableLaunches && !opt.DisableLaunches && (!opt.Hermetic || opt.EnableLaunchesInHermetic) && host != "" {
		processPendingLaunches(ctx, cl, host, stateDir, opt, &stats)
	}

	// 2. Also inspect local hook `s23-<uid>-conv-*.json` files in /tmp (or HookTempDir)
	// for any unfinalized local turns, known session -> run_id mappings, and deleted transcripts.
	discoverLocalHookConvState(
		opt, now, cutoff, openSessionIDs, openConvIDs,
		forcedConvIDs, localRunBySession, activeLocalSessions, activeLocalConvs,
		localKnownSessions, localKnownConvs, deletedLocalSessions, deletedLocalConvs,
	)

	gitCache := make(map[string]gitMeta)

	// 3. Collect local ground-truth sessions from all 6 harness families and track
	// which harness stores were present and inspected cleanly without read errors.
	var allSessions []contract.ReconcileSession
	storeHealthy := make(map[string]bool, 6)
	if list, ok := collectAntigravitySessionsChecked(ctx, opt, cutoff, forcedConvIDs, gitCache); true {
		allSessions = append(allSessions, list...)
		storeHealthy["gemini"] = ok
	}
	if list, ok := collectCursorSessions(ctx, opt, cutoff, forcedConvIDs, gitCache); true {
		allSessions = append(allSessions, list...)
		storeHealthy["cursor"] = ok
	}
	if list, ok := collectClaudeSessions(ctx, opt, cutoff, forcedConvIDs, gitCache); true {
		allSessions = append(allSessions, list...)
		storeHealthy["claude"] = ok
	}
	if list, ok := collectCodexSessions(ctx, opt, cutoff, forcedConvIDs, gitCache); true {
		allSessions = append(allSessions, list...)
		storeHealthy["codex"] = ok
	}
	if list, ok := collectClineSessions(ctx, opt, cutoff, forcedConvIDs, gitCache); true {
		allSessions = append(allSessions, list...)
		storeHealthy["cline"] = ok
	}
	if list, ok := collectGrokBotSessions(ctx, opt, cutoff, forcedConvIDs); true {
		allSessions = append(allSessions, list...)
		storeHealthy["grokbot"] = ok
	}

	// 3b. Reconcile open server runs whose local conversation was deleted from the
	// harness store (e.g. deleted in Antigravity while waiting for ask_question without
	// firing a Stop hook). Only finalize when the harness store was cleanly inspected
	// on this host and the run is past the creation grace period.
	idleConvByID := make(map[string]contract.ReconcileSession)
	busyConvByID := make(map[string]bool)
	collectedSessionIDs := make(map[string]bool, len(allSessions))
	for _, s := range allSessions {
		collectedSessionIDs[s.SessionID] = true
		if s.ConversationID != "" {
			if s.Idle {
				idleConvByID[s.ConversationID] = s
			} else {
				busyConvByID[s.ConversationID] = true
			}
		}
	}
	missingBySession := make(map[string][]contract.OpenReconcileRun)
	var missingSessionOrder []string
	for _, or := range openRunsList {
		if or.SessionID == "" || collectedSessionIDs[or.SessionID] {
			continue
		}
		if strings.Contains(or.SessionID, "-bg-task-") || strings.Contains(or.SessionID, "-wakeup-") {
			continue
		}
		if _, seen := missingBySession[or.SessionID]; !seen {
			missingSessionOrder = append(missingSessionOrder, or.SessionID)
		}
		missingBySession[or.SessionID] = append(missingBySession[or.SessionID], or)
	}
	for _, sessionID := range missingSessionOrder {
		orList := missingBySession[sessionID]
		family := sessionHarnessFamily(sessionID)
		if family == "" || !storeHealthy[family] {
			continue
		}
		cid := firstNonEmpty(orList[0].ConversationID, extractConvIDFromSessionID(sessionID))
		if cid == "" || strings.HasPrefix(cid, "bc-") {
			continue
		}
		if activeLocalSessions[sessionID] || activeLocalConvs[cid] {
			continue
		}
		sameHost := false
		var newestCreated time.Time
		allHaveCreated := true
		for _, or := range orList {
			if or.Hostname != "" && host != "" && strings.EqualFold(or.Hostname, host) {
				sameHost = true
			}
			ct, ok := contract.ParseStepTime(or.CreatedAt)
			if !ok {
				allHaveCreated = false
				break
			}
			if newestCreated.IsZero() || ct.After(newestCreated) {
				newestCreated = ct
			}
		}
		locallyKnown := localKnownSessions[sessionID] || localKnownConvs[cid] || deletedLocalSessions[sessionID] || deletedLocalConvs[cid]
		if (!sameHost && !locallyKnown) || !allHaveCreated {
			continue
		}
		minAge := vanishedConvMinAge
		if deletedLocalSessions[sessionID] || deletedLocalConvs[cid] {
			minAge = deletedConvMinAge
		}
		if now.Sub(newestCreated) < minAge {
			continue
		}
		runs := make([]contract.ReconcileRun, 0, len(orList))
		for _, or := range orList {
			runs = append(runs, contract.ReconcileRun{
				RunID:        or.RunID,
				CreatedAt:    or.CreatedAt,
				Finalized:    true,
				Outcome:      contract.StepStatusStoppedByUser,
				Status:       "USER_CANCELED",
				Reason:       "Conversation deleted",
				IsBackground: or.IsBackground,
			})
		}
		deletedSess := contract.ReconcileSession{
			Harness:        firstNonEmpty(orList[0].Harness, family),
			SessionID:      sessionID,
			ConversationID: cid,
			Hostname:       firstNonEmpty(orList[0].Hostname, host),
			Idle:           true,
			Runs:           runs,
		}
		collectedSessionIDs[sessionID] = true
		idleConvByID[cid] = deletedSess
		allSessions = append(allSessions, deletedSess)
	}

	// 3c. Reconcile orphaned synthetic child background sessions (`-bg-task-*`, `-wakeup-*`)
	// whose parent conversation is already idle or deleted (or when the synthetic run is > 10m old).
	syntheticAdded := 0
	for _, or := range openRunsList {
		if syntheticAdded >= 6 {
			break
		}
		if or.SessionID == "" || collectedSessionIDs[or.SessionID] {
			continue
		}
		if !strings.Contains(or.SessionID, "-bg-task-") && !strings.Contains(or.SessionID, "-wakeup-") {
			continue
		}
		ct, ok := contract.ParseStepTime(or.CreatedAt)
		parentSess, parentIdle := idleConvByID[or.ConversationID]
		if !parentIdle && busyConvByID[or.ConversationID] {
			continue
		}
		if !parentIdle && (!ok || now.Sub(ct) < 10*time.Minute) {
			continue
		}
		if ok && now.Sub(ct) < 90*time.Second && !parentIdle {
			continue
		}
		collectedSessionIDs[or.SessionID] = true
		syntheticAdded++
		allSessions = append(allSessions, contract.ReconcileSession{
			Harness:        firstNonEmpty(or.Harness, parentSess.Harness, "gemini"),
			SessionID:      or.SessionID,
			ConversationID: or.ConversationID,
			SessionTitle:   parentSess.SessionTitle,
			GitRepo:        parentSess.GitRepo,
			GitBranch:      parentSess.GitBranch,
			Workspace:      parentSess.Workspace,
			IsBackground:   true,
			Idle:           true,
			IdleAt:         parentSess.IdleAt,
		})
	}

	stats.SessionsInspected = len(allSessions)

	// Attach known active run_id hint from local hook state onto the latest run when unset,
	// and filter out sessions whose digest is completely unchanged AND have no open server run.
	var toSend []contract.ReconcileSession
	nextDigests := make(map[string]string, len(pState.SessionDigests)+len(allSessions))
	nextUpdated := make(map[string]int64, len(pState.UpdatedAtMap)+len(allSessions))
	minKeepUnix := now.Add(-stateRetentionDays * 24 * time.Hour).Unix()
	for k, d := range pState.SessionDigests {
		if ts := pState.UpdatedAtMap[k]; ts == 0 || ts >= minKeepUnix {
			nextDigests[k] = d
			if ts > 0 {
				nextUpdated[k] = ts
			}
		}
	}

	openRefresh := opt.OpenRefreshInterval
	if openRefresh <= 0 {
		openRefresh = defaultOpenRefreshInterval
	}
	openRefreshSec := int64(openRefresh / time.Second)
	if openRefreshSec <= 0 {
		openRefreshSec = int64(defaultOpenRefreshInterval / time.Second)
	}

	for i := range allSessions {
		sess := &allSessions[i]
		if sess.Hostname == "" {
			sess.Hostname = host
		}
		if activeLocalSessions[sess.SessionID] || (sess.ConversationID != "" && activeLocalConvs[sess.ConversationID]) {
			sess.Idle = false
			sess.IdleAt = ""
			if len(sess.Runs) > 0 {
				lastIdx := len(sess.Runs) - 1
				sess.Runs[lastIdx].Finalized = false
				sess.Runs[lastIdx].FinalizedAt = ""
			}
		}
		stampRunCreatePolicy(sess, cutoff, now)
		if hintRunID := localRunBySession[sess.SessionID]; hintRunID != "" && len(sess.Runs) > 0 {
			lastIdx := len(sess.Runs) - 1
			if sess.Runs[lastIdx].RunID == "" && !sess.CreateMissingRuns {
				sess.Runs[lastIdx].RunID = hintRunID
			}
		}
		dig := sessionStateDigest(*sess)
		prevDig := pState.SessionDigests[sess.SessionID]
		if dig == prevDig && prevDig != "" {
			openOnServer := openSessionIDs[sess.SessionID] || (sess.ConversationID != "" && openConvIDs[sess.ConversationID])
			if !openOnServer {
				continue
			}
			localWantsFinalize := sess.Idle || (len(sess.Runs) > 0 && sess.Runs[len(sess.Runs)-1].Finalized)
			if !localWantsFinalize {
				if lastSent := pState.UpdatedAtMap[sess.SessionID]; lastSent > 0 && now.Unix()-lastSent < openRefreshSec {
					continue
				}
			}
		}
		toSend = append(toSend, *sess)
		nextDigests[sess.SessionID] = dig
		nextUpdated[sess.SessionID] = now.Unix()
	}

	stats.SessionsSent = len(toSend)
	allSucceeded := true
	committedDigests := make(map[string]string, len(pState.SessionDigests)+len(toSend))
	committedUpdated := make(map[string]int64, len(pState.UpdatedAtMap)+len(toSend))
	for k, d := range pState.SessionDigests {
		if ts := pState.UpdatedAtMap[k]; ts == 0 || ts >= minKeepUnix {
			committedDigests[k] = d
			if ts > 0 {
				committedUpdated[k] = ts
			}
		}
	}

	for start := 0; start < len(toSend); start += maxBatchSessions {
		end := start + maxBatchSessions
		if end > len(toSend) {
			end = len(toSend)
		}
		batch := toSend[start:end]
		resp, err := cl.Reconcile(ctx, contract.ReconcileRequest{
			Hostname: host,
			Sessions: batch,
		})
		if err != nil {
			allSucceeded = false
			return stats, err
		}
		stats.SessionsUpdated += resp.SessionsUpdated
		stats.RunsCreated += resp.RunsCreated
		stats.RunsUpdated += resp.RunsUpdated
		stats.RunsFinalized += resp.RunsFinalized
		stats.StepsInserted += resp.StepsInserted
		stats.StepsEnriched += resp.StepsEnriched
		for _, bs := range batch {
			committedDigests[bs.SessionID] = nextDigests[bs.SessionID]
			committedUpdated[bs.SessionID] = now.Unix()
		}
		savePersistedState(statePath, persistedState{
			SchemaVersion:  stateSchemaVersion,
			LastSweepAt:    pState.LastSweepAt,
			SessionDigests: committedDigests,
			UpdatedAtMap:   committedUpdated,
		})
	}

	if allSucceeded {
		savePersistedState(statePath, persistedState{
			SchemaVersion:  stateSchemaVersion,
			LastSweepAt:    now.Format(time.RFC3339Nano),
			SessionDigests: nextDigests,
			UpdatedAtMap:   nextUpdated,
		})
	}
	return stats, nil
}

func extractConvIDFromSessionID(sessionID string) string {
	for _, pfx := range []string{"gemini-agent-", "cursor-agent-", "claude-agent-", "codex-agent-", "openrouter-agent-", "grok-agent-", "grok-cloud-"} {
		if strings.HasPrefix(sessionID, pfx) {
			return strings.TrimSpace(strings.TrimPrefix(sessionID, pfx))
		}
	}
	return ""
}

func sessionHarnessFamily(sessionID string) string {
	switch {
	case strings.HasPrefix(sessionID, "gemini-agent-"):
		return "gemini"
	case strings.HasPrefix(sessionID, "cursor-agent-"):
		return "cursor"
	case strings.HasPrefix(sessionID, "claude-agent-"):
		return "claude"
	case strings.HasPrefix(sessionID, "codex-agent-"):
		return "codex"
	case strings.HasPrefix(sessionID, "openrouter-agent-"):
		return "cline"
	case strings.HasPrefix(sessionID, "grok-agent-"):
		return "grokbot"
	default:
		return ""
	}
}

// stampRunCreatePolicy marks individual recent turns (`CreatedAt >= cutoff`) eligible
// for backfill creation when missing on the server, while ensuring older historical
// turns (`CreatedAt < cutoff`) never resurrect deleted runs and active hooked turns
// get a 10s head-start before backfill creation.
func stampRunCreatePolicy(sess *contract.ReconcileSession, cutoff, now time.Time) {
	if sess == nil {
		return
	}
	hookless := sess.CreateMissingRuns || sess.Harness == "grokbot"
	// Clear session-wide CreateMissingRuns so per-run CreateIfMissing governs historical cutoff.
	sess.CreateMissingRuns = false
	recentTailStart := len(sess.Runs) - 3
	if recentTailStart < 0 {
		recentTailStart = 0
	}
	for i := range sess.Runs {
		rr := &sess.Runs[i]
		if strings.TrimSpace(rr.Prompt) == "" && len(rr.Steps) == 0 {
			continue
		}
		ct, ok := contract.ParseStepTime(rr.CreatedAt)
		if !ok {
			for _, st := range rr.Steps {
				if t, sok := contract.ParseStepTime(st.Ts); sok {
					ct = t
					ok = true
					break
				}
			}
		}
		if !ok || ct.Before(cutoff) {
			// Keep run header (Prompt/CreatedAt/Finalized) for session matching, but drop bulky
			// historical step arrays on older finalized turns before the last 3 turns.
			if rr.Finalized && i < recentTailStart {
				rr.Steps = nil
			}
			continue
		}
		if hookless || rr.Finalized || now.Sub(ct) >= 10*time.Second {
			rr.CreateIfMissing = true
		}
	}
}

func localTranscriptDeleted(tp string) bool {
	tp = strings.TrimSpace(tp)
	if tp == "" {
		return false
	}
	if _, err := os.Stat(tp); err == nil {
		return false
	} else if !os.IsNotExist(err) {
		return false
	}
	// Antigravity: ~/.gemini/<root>/brain/<cid>/.system_generated/logs/transcript*.jsonl.
	// Confirm the outer brain/ directory still exists while the <cid> directory is gone.
	norm := filepath.ToSlash(filepath.Clean(tp))
	if idx := strings.Index(norm, "/brain/"); idx >= 0 {
		brainRoot := filepath.FromSlash(norm[:idx+len("/brain")])
		rest := norm[idx+len("/brain/"):]
		if slash := strings.IndexByte(rest, '/'); slash > 0 {
			convDir := filepath.Join(brainRoot, filepath.FromSlash(rest[:slash]))
			if rfi, rerr := os.Stat(brainRoot); rerr == nil && rfi.IsDir() {
				if _, cerr := os.Stat(convDir); os.IsNotExist(cerr) {
					return true
				}
			}
		}
	}
	// Other harnesses (Claude, Codex, Gemini CLI, Cursor JSONL): parent store dir exists, file is gone.
	parent := filepath.Dir(tp)
	if pfi, perr := os.Stat(parent); perr == nil && pfi.IsDir() {
		return true
	}
	return false
}

func discoverLocalHookConvFiles(opt Options, now, cutoff time.Time, forcedConvIDs map[string]bool, localRunBySession map[string]string, activeLocalSessions, activeLocalConvs map[string]bool) {
	discoverLocalHookConvState(
		opt, now, cutoff, nil, nil,
		forcedConvIDs, localRunBySession, activeLocalSessions, activeLocalConvs,
		nil, nil, nil, nil,
	)
}

func discoverLocalHookConvState(
	opt Options,
	now, cutoff time.Time,
	openSessionIDs, openConvIDs map[string]bool,
	forcedConvIDs map[string]bool,
	localRunBySession map[string]string,
	activeLocalSessions, activeLocalConvs map[string]bool,
	localKnownSessions, localKnownConvs map[string]bool,
	deletedLocalSessions, deletedLocalConvs map[string]bool,
) {
	var tmpDirs []string
	addDir := func(d string) {
		d = strings.TrimSpace(d)
		if d == "" {
			return
		}
		clean := filepath.Clean(d)
		for _, prev := range tmpDirs {
			if prev == clean {
				return
			}
		}
		tmpDirs = append(tmpDirs, clean)
	}
	if explicit := strings.TrimSpace(opt.HookTempDir); explicit != "" {
		addDir(explicit)
	} else if envRoot := strings.TrimSpace(os.Getenv("STEP23_STATE_ROOT")); envRoot != "" {
		addDir(envRoot)
	} else if !opt.Hermetic {
		// Python hooks default to /tmp on Unix (macOS os.TempDir() returns /var/folders/...).
		addDir("/tmp")
		addDir(os.TempDir())
	}
	if len(tmpDirs) == 0 {
		return
	}
	var matches []string
	for _, tmpDir := range tmpDirs {
		pattern := filepath.Join(tmpDir, fmt.Sprintf("s23-%d-conv-*.json", os.Getuid()))
		if m, err := filepath.Glob(pattern); err == nil {
			matches = append(matches, m...)
		}
	}
	if len(matches) == 0 {
		return
	}
	normOptAPI := strings.ToLower(strings.TrimRight(strings.TrimSpace(opt.API), "/"))
	hintMTime := make(map[string]time.Time)
	for _, p := range matches {
		fi, serr := os.Stat(p)
		if serr != nil || fi.IsDir() {
			continue
		}
		raw, rerr := os.ReadFile(p)
		if rerr != nil || len(raw) == 0 {
			continue
		}
		var info struct {
			RunID          string `json:"run_id"`
			SessionID      string `json:"session_id"`
			ConversationID string `json:"conversation_id"`
			APIBase        string `json:"api_base"`
			TranscriptPath string `json:"transcript_path"`
			Finalized      *bool  `json:"finalized"`
			HarnessPID     int    `json:"harness_pid"`
		}
		if json.Unmarshal(raw, &info) != nil {
			continue
		}
		cid := firstNonEmpty(info.ConversationID, extractConvIDFromSessionID(info.SessionID))
		isOpen := info.Finalized != nil && !*info.Finalized
		matchesOpenOnServer := (info.SessionID != "" && openSessionIDs[info.SessionID]) || (cid != "" && openConvIDs[cid])
		if !isOpen && !matchesOpenOnServer && !fi.ModTime().After(cutoff) {
			continue
		}
		normInfoAPI := strings.ToLower(strings.TrimRight(strings.TrimSpace(info.APIBase), "/"))
		apiMatches := normOptAPI == "" || normInfoAPI == "" || normInfoAPI == normOptAPI
		if apiMatches {
			if localKnownSessions != nil && info.SessionID != "" {
				localKnownSessions[info.SessionID] = true
			}
			if localKnownConvs != nil && cid != "" {
				localKnownConvs[cid] = true
			}
		}
		if apiMatches && info.SessionID != "" && contract.ValidRunID(info.RunID) {
			if prevT, hasPrev := hintMTime[info.SessionID]; !hasPrev || fi.ModTime().After(prevT) {
				localRunBySession[info.SessionID] = info.RunID
				hintMTime[info.SessionID] = fi.ModTime()
			}
		}
		tpDeleted := localTranscriptDeleted(info.TranscriptPath)
		if tpDeleted && apiMatches {
			if deletedLocalSessions != nil && info.SessionID != "" {
				deletedLocalSessions[info.SessionID] = true
			}
			if deletedLocalConvs != nil && cid != "" {
				deletedLocalConvs[cid] = true
			}
		}
		if cid != "" && isOpen {
			forcedConvIDs[cid] = true
		}
		if isOpen && !tpDeleted {
			age := now.Sub(fi.ModTime())
			activelyRunning := false
			if info.HarnessPID > 1 {
				activelyRunning = localPidAlive(info.HarnessPID) && age < 30*time.Minute
			} else if !opt.Hermetic {
				activelyRunning = age < 90*time.Second
			}
			if activelyRunning {
				if info.SessionID != "" {
					activeLocalSessions[info.SessionID] = true
				}
				if cid != "" {
					activeLocalConvs[cid] = true
				}
			}
		}
	}
}

func sessionStateDigest(sess contract.ReconcileSession) string {
	norm := sess
	if len(sess.Runs) > 0 {
		runsCopy := make([]contract.ReconcileRun, len(sess.Runs))
		copy(runsCopy, sess.Runs)
		tailStart := len(runsCopy) - 3
		for i := range runsCopy {
			runsCopy[i].CreateIfMissing = false
			runsCopy[i].LastActivityAt = ""
			if runsCopy[i].Finalized && i < tailStart {
				runsCopy[i].Steps = nil
			}
		}
		norm.Runs = runsCopy
	}
	raw, _ := json.Marshal(norm)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:12])
}

func loadPersistedState(path string) persistedState {
	var st persistedState
	raw, err := os.ReadFile(path)
	if err == nil && len(raw) > 0 {
		_ = json.Unmarshal(raw, &st)
	}
	if st.SessionDigests == nil {
		st.SessionDigests = make(map[string]string)
	}
	if st.UpdatedAtMap == nil {
		st.UpdatedAtMap = make(map[string]int64)
	}
	return st
}

func savePersistedState(path string, st persistedState) {
	raw, err := json.Marshal(st)
	if err != nil {
		return
	}
	tmp := path + ".tmp"
	if os.WriteFile(tmp, raw, 0o600) == nil {
		_ = os.Rename(tmp, path)
	}
}

// Shared helpers used across harness parsers.

type stepUsage struct {
	Input  int64
	Cache  int64
	Output int64
	Total  int64
}

func applyUsageToStep(st *contract.ReconcileStep, u *stepUsage) {
	if st == nil || u == nil {
		return
	}
	st.InputTokens = u.Input
	st.CacheReadTokens = u.Cache
	st.OutputTokens = u.Output
	st.TotalTokens = u.Total
}

func appendContentBlockSteps(cur *contract.ReconcileRun, keyPrefix, ts, model string, content any, usage *stepUsage) {
	switch v := content.(type) {
	case string:
		if strings.TrimSpace(v) != "" {
			st := contract.ReconcileStep{
				Key:   keyPrefix + ":resp",
				Kind:  "assistant_response",
				Ts:    ts,
				Model: model,
				Text:  strings.TrimSpace(v),
			}
			applyUsageToStep(&st, usage)
			cur.Steps = append(cur.Steps, st)
		}
	case []any:
		startLen := len(cur.Steps)
		for bi, item := range v {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			switch strings.ToLower(strings.TrimSpace(strField(m, "type"))) {
			case "thinking":
				th := strings.TrimSpace(firstNonEmpty(strField(m, "thinking"), strField(m, "text")))
				if th != "" {
					cur.Steps = append(cur.Steps, contract.ReconcileStep{
						Key:   fmt.Sprintf("%s:thought:%d", keyPrefix, bi),
						Kind:  "thought",
						Ts:    ts,
						Model: model,
						Text:  th,
					})
				}
			case "tool_use", "tool_call":
				cur.Steps = append(cur.Steps, contract.ReconcileStep{
					Key:      fmt.Sprintf("%s:tc:%d", keyPrefix, bi),
					Kind:     "tool_call",
					Ts:       ts,
					Model:    model,
					ToolName: firstNonEmpty(strField(m, "name"), strField(m, "tool_name")),
					Args:     stringifyAny(firstNonNil(m["input"], m["args"], m["arguments"])),
				})
			case "text":
				txt := strings.TrimSpace(strField(m, "text"))
				if txt != "" {
					cur.Steps = append(cur.Steps, contract.ReconcileStep{
						Key:   fmt.Sprintf("%s:resp:%d", keyPrefix, bi),
						Kind:  "assistant_response",
						Ts:    ts,
						Model: model,
						Text:  txt,
					})
				}
			}
		}
		if usage != nil && len(cur.Steps) > startLen {
			applyUsageToStep(&cur.Steps[len(cur.Steps)-1], usage)
		}
	}
}

func stringifyTextContent(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case []any:
		var parts []string
		for _, item := range x {
			switch elem := item.(type) {
			case string:
				if strings.TrimSpace(elem) != "" {
					parts = append(parts, strings.TrimSpace(elem))
				}
			case map[string]any:
				if t := strings.TrimSpace(firstNonEmpty(strField(elem, "text"), strField(elem, "content"))); t != "" {
					parts = append(parts, t)
				}
			}
		}
		return strings.Join(parts, "\n")
	default:
		return stringifyAny(v)
	}
}

func stringifyAny(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%v", v)
	}
	s := strings.TrimSpace(string(raw))
	if s == "null" || s == "{}" || s == "[]" {
		return ""
	}
	return s
}

func strField(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	if s, ok := m[key].(string); ok {
		return s
	}
	return ""
}

func firstNonNil(vals ...any) any {
	for _, v := range vals {
		if v != nil {
			return v
		}
	}
	return nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func sanitizeClientID(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "unknown"
	}
	var b strings.Builder
	for _, r := range raw {
		if b.Len() >= 100 {
			break
		}
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "unknown"
	}
	return b.String()
}

func expandHome(p, home string) string {
	p = strings.TrimSpace(p)
	if p == "~" && home != "" {
		return home
	}
	if strings.HasPrefix(p, "~/") && home != "" {
		return filepath.Join(home, p[2:])
	}
	return p
}

// SortSessionsDeterministic sorts sessions by Harness, SessionID for stable test assertions.
func SortSessionsDeterministic(s []contract.ReconcileSession) {
	sort.Slice(s, func(i, j int) bool {
		if s[i].Harness != s[j].Harness {
			return s[i].Harness < s[j].Harness
		}
		return s[i].SessionID < s[j].SessionID
	})
}
