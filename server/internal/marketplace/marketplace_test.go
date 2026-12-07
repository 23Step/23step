package marketplace

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
	"go.temporal.io/sdk/testsuite"
)

type fakeObjStore struct {
	manifests map[string]contract.Manifest
	thumbs    map[string][]byte
	overflow  map[string][]byte
}

func (f *fakeObjStore) ReadManifest(_ context.Context, runID string) (contract.Manifest, bool) {
	m, ok := f.manifests[runID]
	return m, ok
}
func (f *fakeObjStore) ReadThumbJPEG(_ context.Context, runID, _ string, _ int) ([]byte, error) {
	return f.thumbs[runID], nil
}
func (f *fakeObjStore) ListAnnotations(_ context.Context, _ string) (map[string][]byte, error) {
	return nil, nil
}
func (f *fakeObjStore) PutOverflow(_ context.Context, key string, data []byte) error {
	if f.overflow == nil {
		f.overflow = map[string][]byte{}
	}
	cp := make([]byte, len(data))
	copy(cp, data)
	f.overflow[key] = cp
	return nil
}
func (f *fakeObjStore) GetOverflow(_ context.Context, key string) ([]byte, error) {
	if b, ok := f.overflow[key]; ok {
		return b, nil
	}
	return nil, errors.New("object not found")
}

type stubPluginHandler struct {
	id           string
	objs         ObjectReader
	failFirst    bool
	triggerOvr   bool
	attempts     atomic.Int32
	seenSessions chan SessionSnapshotV1
}

func (s *stubPluginHandler) PluginID() string { return s.id }

func (s *stubPluginHandler) HandleSession(ctx context.Context, env SessionEnvelope) (PluginTaskResult, error) {
	RecordActivityHeartbeat(ctx, s.id, env.SessionID)
	n := s.attempts.Add(1)
	if s.failFirst && n == 1 {
		return PluginTaskResult{}, errors.New("transient vertex 503")
	}
	if env.SnapshotKey == "" || len(env.InlinePayload) != 0 {
		return PluginTaskResult{}, errors.New("expected claim-check SnapshotKey without inline payload bloat")
	}
	snap, err := HydrateEnvelope(ctx, env, s.objs)
	if err != nil {
		return PluginTaskResult{}, err
	}
	if s.seenSessions != nil {
		s.seenSessions <- snap
	}
	return PluginTaskResult{
		PluginID:        s.id,
		OrgID:           env.OrgID,
		SessionID:       env.SessionID,
		SessionRevision: env.SessionRevision,
		Processed:       true,
		Overage:         s.triggerOvr,
		Subscription: tenant.PluginSubscription{
			OrgID:    env.OrgID,
			PluginID: s.id,
			Status:   "active",
		},
	}, nil
}

func TestTemporalWorkflowsLifecycleFanoutRetryAndBackfill(t *testing.T) {
	ctx := context.Background()
	db, err := tenant.Open("sqlite", filepath.Join(t.TempDir(), "mp_temporal.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	pSub, err := db.EnsureUserOrg(ctx, "subscribed@acme.test")
	if err != nil {
		t.Fatal(err)
	}
	pFree, err := db.EnsureUserOrg(ctx, "free@other.test")
	if err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 11, 25, 4, 0, 0, 0, time.UTC)
	objs := &fakeObjStore{
		manifests: map[string]contract.Manifest{
			"run_sub_1": {
				RunID:     "run_sub_1",
				Finalized: true,
				Frames: []contract.StoredFrame{
					{Frame: contract.Frame{Seq: 1, Ts: now.Add(-10 * time.Minute).Format(time.RFC3339), App: "Chrome", URL: "http://127.0.0.1:8080/app/marketplace", Description: "Marketplace Feed"}},
				},
			},
		},
		thumbs: map[string][]byte{"run_sub_1": []byte("fake-jpeg-bytes")},
	}

	// Subscribe pSub to TWO plugins (lastlook + aegis) to prove parallel Temporal ChildWorkflow fan-out.
	for _, pid := range []string{tenant.PluginLastLook, tenant.PluginAegis} {
		if _, err := db.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
			OrgID:    pSub.OrgID,
			PluginID: pid,
			Status:   "active",
		}); err != nil {
			t.Fatal(err)
		}
	}

	tStart := now.Add(-15 * time.Minute).Format(time.RFC3339Nano)
	tEnd := now.Add(-10 * time.Minute).Format(time.RFC3339Nano)
	if err := db.InsertRun(ctx, pSub, tenant.RunMeta{
		ID: "run_sub_1", OwnerEmail: pSub.Email, Name: "Switch to Temporal", SessionID: "sess_sub_a",
		Prompt: "Migrate marketplace to Temporal", Visibility: contract.VisTeam, GitRepo: "23step", GitBranch: "main",
		CreatedAt: tStart, FinalizedAt: tEnd, Outcome: "completed", ScreenshotCount: 1, FrameCount: 1,
	}); err != nil {
		t.Fatal(err)
	}
	_ = db.MarkFinal(ctx, pSub, "run_sub_1")

	if err := db.InsertRun(ctx, pSub, tenant.RunMeta{
		ID: "run_sub_bg", OwnerEmail: pSub.Email, Name: "go test", SessionID: "sess_sub_a-bg-task-1",
		IsBackground: true, BackgroundKind: "command", Visibility: contract.VisTeam, CreatedAt: tStart, FinalizedAt: tEnd,
	}); err != nil {
		t.Fatal(err)
	}
	_ = db.MarkFinal(ctx, pSub, "run_sub_bg")

	if err := db.InsertRun(ctx, pFree, tenant.RunMeta{
		ID: "run_free_1", OwnerEmail: pFree.Email, Name: "Unsubscribed work", SessionID: "sess_free_b",
		Prompt: "Fix typo", Visibility: contract.VisPrivate, CreatedAt: tStart, FinalizedAt: tEnd,
	}); err != nil {
		t.Fatal(err)
	}
	_ = db.MarkFinal(ctx, pFree, "run_free_1")

	// Also insert an expired (>7d old) session on pFree to verify 7-day backfill cutoff.
	tOld := now.Add(-8 * 24 * time.Hour).Format(time.RFC3339Nano)
	if err := db.InsertRun(ctx, pFree, tenant.RunMeta{
		ID: "run_free_old", OwnerEmail: pFree.Email, Name: "Old work", SessionID: "sess_free_expired",
		Prompt: "Old session", Visibility: contract.VisPrivate, CreatedAt: tOld, FinalizedAt: tOld,
	}); err != nil {
		t.Fatal(err)
	}
	_ = db.MarkFinal(ctx, pFree, "run_free_old")
	_, _, _ = db.RecordSessionPublication(ctx, tenant.SessionPublication{
		OrgID:             pFree.OrgID,
		SessionID:         "sess_free_expired",
		RunCount:          1,
		LatestRunID:       "run_free_old",
		LastFinalizedUnix: now.Add(-8 * 24 * time.Hour).Unix(),
	}, true)

	var stripeAttempts atomic.Int32
	var stripeSucceeded atomic.Int32
	acts := NewActivities(db, objs, NewEntitlementCache(), func(_ context.Context, sub tenant.PluginSubscription, _ string, _ int) error {
		if stripeAttempts.Add(1) == 1 {
			return errors.New("transient stripe 502")
		}
		stripeSucceeded.Add(1)
		return nil
	}, func() time.Time { return now })

	lastlookStub := &stubPluginHandler{
		id:           tenant.PluginLastLook,
		objs:         objs,
		failFirst:    true, // Prove Temporal retries failed plugin synthesis automatically
		triggerOvr:   true, // Prove Temporal retries Stripe overage in isolated activity without re-running LastLook
		seenSessions: make(chan SessionSnapshotV1, 8),
	}
	aegisStub := &stubPluginHandler{
		id:           tenant.PluginAegis,
		objs:         objs,
		seenSessions: make(chan SessionSnapshotV1, 8),
	}
	acts.RegisterPlugin(lastlookStub)
	acts.RegisterPlugin(aegisStub)

	// 1. Test SessionLifecycleWorkflow with resettable 5m quiet timer + multi-plugin fan-out + retries!
	var suite testsuite.WorkflowTestSuite
	wfEnv := suite.NewTestWorkflowEnvironment()
	RegisterWorkflows(wfEnv)
	acts.RegisterActivities(wfEnv)

	// Deliver a follow-up activity signal 3m into the 5m quiet window to verify timer reset.
	wfEnv.RegisterDelayedCallback(func() {
		wfEnv.SignalWorkflow(SignalSessionActivity, SessionActivitySignal{
			RunID:      "run_sub_bg",
			Finalized:  true,
			AtUnixNano: now.UnixNano(),
		})
	}, 3*time.Minute)

	now = now.Add(10 * time.Minute)
	wfEnv.ExecuteWorkflow(SessionLifecycleWorkflow, SessionLifecycleParams{
		OrgID:         pSub.OrgID,
		SessionID:     "sess_sub_a",
		QuietWindowMS: (5 * time.Minute).Milliseconds(),
	})
	if !wfEnv.IsWorkflowCompleted() || wfEnv.GetWorkflowError() != nil {
		t.Fatalf("SessionLifecycleWorkflow failed: %v", wfEnv.GetWorkflowError())
	}
	var rev int
	if err := wfEnv.GetWorkflowResult(&rev); err != nil || rev != 1 {
		t.Fatalf("expected revision 1 from SessionLifecycleWorkflow, got rev=%d err=%v", rev, err)
	}

	// LastLook failed once then succeeded on retry #2 (2 attempts total), while Stripe failed once and succeeded on retry #2 WITHOUT re-running LastLook!
	if lastlookStub.attempts.Load() != 2 {
		t.Fatalf("expected 2 attempts on LastLook (1 transient error + 1 retry), got %d", lastlookStub.attempts.Load())
	}
	if aegisStub.attempts.Load() != 1 {
		t.Fatalf("expected 1 attempt on Aegis, got %d", aegisStub.attempts.Load())
	}
	if stripeAttempts.Load() != 2 || stripeSucceeded.Load() != 1 {
		t.Fatalf("expected isolated Stripe retry (2 attempts, 1 success), got attempts=%d ok=%d", stripeAttempts.Load(), stripeSucceeded.Load())
	}

	snap := <-lastlookStub.seenSessions
	if snap.RunCount != 2 || len(snap.Keyframes) != 1 || snap.Keyframes[0].JPEGBase64 == "" {
		t.Fatalf("expected foreground + -bg-task-1 run and 1 base64 keyframe, got runs=%d keyframes=%d", snap.RunCount, len(snap.Keyframes))
	}
	var rawCheck map[string]any
	for _, b := range objs.overflow {
		_ = json.Unmarshal(b, &rawCheck)
	}
	if rawCheck["session_id"] != "sess_sub_a" {
		t.Fatalf("expected SessionSnapshotV1 stored in claim-check object store, got %+v", rawCheck)
	}

	// 2. Subscribe pFree 1 hour later and run BackfillOrgPluginWorkflow via Temporal!
	now = now.Add(time.Hour)
	if _, err := db.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
		OrgID:    pFree.OrgID,
		PluginID: tenant.PluginAegis,
		Status:   "active",
	}); err != nil {
		t.Fatal(err)
	}

	bfEnv := suite.NewTestWorkflowEnvironment()
	RegisterWorkflows(bfEnv)
	acts.RegisterActivities(bfEnv)
	bfEnv.ExecuteWorkflow(BackfillOrgPluginWorkflow, BackfillPluginInput{
		OrgID:       pFree.OrgID,
		PluginID:    tenant.PluginAegis,
		MaxSessions: 10,
	})
	if !bfEnv.IsWorkflowCompleted() || bfEnv.GetWorkflowError() != nil {
		t.Fatalf("BackfillOrgPluginWorkflow failed: %v", bfEnv.GetWorkflowError())
	}
	var bfRes BackfillPluginResult
	if err := bfEnv.GetWorkflowResult(&bfRes); err != nil {
		t.Fatal(err)
	}
	if bfRes.Replayed != 1 {
		t.Fatalf("expected exactly 1 recent session backfilled (excluding >7d expired session), got %d", bfRes.Replayed)
	}
	bfSnap := <-aegisStub.seenSessions
	bfSnap2 := <-aegisStub.seenSessions
	if bfSnap.SessionID != "sess_free_b" && bfSnap2.SessionID != "sess_free_b" {
		t.Fatalf("expected sess_free_b backfilled into Aegis, got %s and %s", bfSnap.SessionID, bfSnap2.SessionID)
	}
}

func TestRevisionFenceScanLeaseAndWatermarkSkip(t *testing.T) {
	ctx := context.Background()
	db, err := tenant.Open("sqlite", filepath.Join(t.TempDir(), "mp_fence.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// 1. Active-revision fencing: older revision yields immediately when a newer revision starts,
	//    and cleanly resumes if the newer revision stops heartbeating (rollback scenario).
	baseRealNow := time.Now().UTC()
	curTime := baseRealNow.Add(30 * time.Minute)
	oldEng := NewEngine(db, nil, EngineConfig{
		ServiceName:        "step23-app",
		RevisionName:       "step23-app-00211-tip",
		InstanceID:         "inst-old",
		RevisionStaleAfter: 90 * time.Second,
		Now:                func() time.Time { return curTime },
	})
	defer oldEng.Close()
	if oldEng.syncRevisionFence(ctx) || oldEng.IsFenced() {
		t.Fatal("initial active revision must not be fenced")
	}

	curTime = curTime.Add(15 * time.Second)
	newEng := NewEngine(db, nil, EngineConfig{
		ServiceName:        "step23-app",
		RevisionName:       "step23-app-00217-foj",
		InstanceID:         "inst-new",
		RevisionStaleAfter: 90 * time.Second,
		Now:                func() time.Time { return curTime },
	})
	defer newEng.Close()
	if newEng.syncRevisionFence(ctx) || newEng.IsFenced() {
		t.Fatal("newer revision must take leadership without being fenced")
	}

	curTime = curTime.Add(5 * time.Second)
	if !oldEng.syncRevisionFence(ctx) || !oldEng.IsFenced() {
		t.Fatal("older revision must become fenced once a newer revision is heartbeating")
	}
	if newEng.syncRevisionFence(ctx) || newEng.IsFenced() {
		t.Fatal("newer revision must remain unfenced")
	}

	// Simulate newer revision stopping heartbeats past stale threshold -> old revision resumes cleanly.
	curTime = curTime.Add(120 * time.Second)
	if oldEng.syncRevisionFence(ctx) || oldEng.IsFenced() {
		t.Fatal("older revision should resume leadership if newer revision stops heartbeating")
	}

	// 2. Single-leader scan lease prevents concurrent replicas from running scans on the same tick.
	ok1, err := db.TryAcquireMarketplaceScanLease(ctx, "scan_completed_sessions", "inst-a", curTime.Unix(), 30)
	if err != nil || !ok1 {
		t.Fatalf("expected inst-a to acquire scan lease, got ok=%v err=%v", ok1, err)
	}
	ok2, err := db.TryAcquireMarketplaceScanLease(ctx, "scan_completed_sessions", "inst-b", curTime.Unix()+10, 30)
	if err != nil || ok2 {
		t.Fatalf("expected inst-b to be blocked while inst-a lease is active, got ok=%v err=%v", ok2, err)
	}
	ok3, err := db.TryAcquireMarketplaceScanLease(ctx, "scan_completed_sessions", "inst-b", curTime.Unix()+35, 30)
	if err != nil || !ok3 {
		t.Fatalf("expected inst-b to acquire scan lease after expiry, got ok=%v err=%v", ok3, err)
	}

	// 3. Watermark skip + LastFinalizedUnix check prevents repeated snapshot re-assembly when
	//    a session's published LatestRunID differs (e.g. PromptChain wakeup sibling runs).
	pSub, err := db.EnsureUserOrg(ctx, "scan@acme.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
		OrgID:      pSub.OrgID,
		PluginID:   tenant.PluginLastLook,
		Status:     "active",
		Enabled:    true,
		EnabledSet: true,
	}); err != nil {
		t.Fatal(err)
	}
	tStart := curTime.Add(-20 * time.Minute).Format(time.RFC3339Nano)
	tEnd := curTime.Add(-15 * time.Minute).Format(time.RFC3339Nano)
	if err := db.InsertRun(ctx, pSub, tenant.RunMeta{
		ID: "run_parent", OwnerEmail: pSub.Email, Name: "Parent run", Prompt: "Parent task", SessionID: "sess_chain", ConversationID: "conv_chain",
		Visibility: contract.VisPrivate, CreatedAt: tStart, FinalizedAt: tEnd, Outcome: "completed",
	}); err != nil {
		t.Fatal(err)
	}
	_ = db.MarkFinal(ctx, pSub, "run_parent")
	if err := db.InsertRun(ctx, pSub, tenant.RunMeta{
		ID: "run_wakeup", OwnerEmail: pSub.Email, Name: "Wakeup run", Prompt: "Wakeup task", SessionID: "sess_chain-wakeup-next-1", ConversationID: "conv_chain",
		Visibility: contract.VisPrivate, CreatedAt: tStart, FinalizedAt: tEnd, Outcome: "completed",
	}); err != nil {
		t.Fatal(err)
	}
	_ = db.MarkFinal(ctx, pSub, "run_wakeup")

	// Publish wakeup session with a sibling LatestRunID and a LastFinalizedUnix >= MarkFinal & tEnd.
	if _, _, err := db.RecordSessionPublication(ctx, tenant.SessionPublication{
		OrgID:             pSub.OrgID,
		SessionID:         "sess_chain-wakeup-next-1",
		RunCount:          2,
		LatestRunID:       "run_sibling_newer",
		LastFinalizedUnix: curTime.Add(-10 * time.Minute).Unix(),
	}, true); err != nil {
		t.Fatal(err)
	}
	// Publish parent session cleanly too.
	if _, _, err := db.RecordSessionPublication(ctx, tenant.SessionPublication{
		OrgID:             pSub.OrgID,
		SessionID:         "sess_chain",
		RunCount:          1,
		LatestRunID:       "run_parent",
		LastFinalizedUnix: curTime.Add(-10 * time.Minute).Unix(),
	}, true); err != nil {
		t.Fatal(err)
	}

	var manifestReads atomic.Int32
	countingObjs := &countingObjStore{onRead: func() { manifestReads.Add(1) }}
	scanEng := NewEngine(db, countingObjs, EngineConfig{
		QuietWindow: 5 * time.Minute,
		Now:         func() time.Time { return curTime },
	})
	defer scanEng.Close()
	if err := scanEng.ScanCompletedSessions(ctx); err != nil {
		t.Fatalf("ScanCompletedSessions: %v", err)
	}
	if manifestReads.Load() != 0 {
		t.Fatalf("expected already-published PromptChain wakeup session to skip AssembleSessionSnapshot, got %d manifest reads", manifestReads.Load())
	}

	// 4. Even if LastFinalizedUnix is older and published LatestRunID belongs to a PromptChain
	//    sibling run, once DispatchSessionNow sees published=false, scanSkipCache prevents
	//    repeated AssembleSessionSnapshot calls on subsequent ticks.
	if err := db.InsertRun(ctx, pSub, tenant.RunMeta{
		ID: "run_z_sibling", OwnerEmail: pSub.Email, Name: "Sibling run", Prompt: "Sibling task", SessionID: "sess_chain", ConversationID: "conv_chain",
		Visibility: contract.VisPrivate, CreatedAt: tEnd, FinalizedAt: tEnd, Outcome: "completed",
	}); err != nil {
		t.Fatal(err)
	}
	_ = db.MarkFinal(ctx, pSub, "run_z_sibling")
	if _, _, err := db.RecordSessionPublication(ctx, tenant.SessionPublication{
		OrgID:             pSub.OrgID,
		SessionID:         "sess_chain-wakeup-next-1",
		RunCount:          3,
		LatestRunID:       "run_z_sibling",
		LastFinalizedUnix: 1,
	}, true); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.RecordSessionPublication(ctx, tenant.SessionPublication{
		OrgID:             pSub.OrgID,
		SessionID:         "sess_chain",
		RunCount:          3,
		LatestRunID:       "run_z_sibling",
		LastFinalizedUnix: curTime.Add(-10 * time.Minute).Unix(),
	}, true); err != nil {
		t.Fatal(err)
	}
	// First scan checks sess_chain-wakeup-next-1 once, caches/records the watermark, and
	// second scan performs 0 additional GCS manifest reads.
	if err := scanEng.ScanCompletedSessions(ctx); err != nil {
		t.Fatalf("ScanCompletedSessions pass 2: %v", err)
	}
	readsAfterFirst := manifestReads.Load()
	if readsAfterFirst == 0 {
		t.Fatalf("expected pass 2 to exercise DispatchSessionNow at least once before caching skip")
	}
	if err := scanEng.ScanCompletedSessions(ctx); err != nil {
		t.Fatalf("ScanCompletedSessions pass 3: %v", err)
	}
	if manifestReads.Load() != readsAfterFirst {
		t.Fatalf("expected scanSkipCache to prevent repeat AssembleSessionSnapshot calls, reads jumped %d -> %d", readsAfterFirst, manifestReads.Load())
	}
}

func TestScanCompletedSessionsBacksOffOnTimeoutAndAbortsCanceledCtx(t *testing.T) {
	ctx := context.Background()
	db, err := tenant.Open("sqlite", filepath.Join(t.TempDir(), "mp-backoff.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	now := time.Now().UTC().Add(30 * time.Minute)
	p, err := db.EnsureUserOrg(ctx, "backoff@acme.test")
	if err != nil {
		t.Fatal(err)
	}
	tOld := now.Add(-15 * time.Minute).Format(time.RFC3339)
	for _, id := range []string{"run_bo_1", "run_bo_2"} {
		if err := db.InsertRun(ctx, p, tenant.RunMeta{
			ID: id, OwnerEmail: p.Email, Name: id, Prompt: "task",
			SessionID: "sess_bo", ConversationID: "conv_bo",
			Visibility: contract.VisPrivate, CreatedAt: tOld, FinalizedAt: tOld, Outcome: "completed",
		}); err != nil {
			t.Fatal(err)
		}
		_ = db.MarkFinal(ctx, p, id)
	}

	var annCalls atomic.Int64
	var slowAnn atomic.Bool
	objs := &errObjStore{
		onListAnn: func() {
			annCalls.Add(1)
			if slowAnn.Load() {
				time.Sleep(40 * time.Millisecond)
			}
		},
	}

	// Verify canceled context aborts AssembleSessionSnapshotFromRuns before listing annotations.
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, cerr := AssembleSessionSnapshot(cctx, db, objs, p.OrgID, "sess_bo", TriggerAutoCompleted, ""); !errors.Is(cerr, context.Canceled) {
		t.Fatalf("expected context.Canceled from canceled assembly, got %v", cerr)
	}
	if got := annCalls.Load(); got != 0 {
		t.Fatalf("expected 0 ListAnnotations on canceled context, got %d", got)
	}

	curTime := now
	eng := NewEngine(db, objs, EngineConfig{
		QuietWindow:  5 * time.Minute,
		ScanInterval: time.Minute,
		Now:          func() time.Time { return curTime },
		Temporal:     TemporalConfig{DisableEmbeddedWorker: true},
	})
	defer eng.Close()
	sinceNano := now.Add(-Retention7Days).UnixNano()

	// First scan hits context.DeadlineExceeded mid-assembly (between run 1 and run 2) before
	// RecordSessionPublication runs, so it records a backoff entry for sess_bo.
	slowAnn.Store(true)
	scan1Ctx, scan1Cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer scan1Cancel()
	_ = eng.scanOrgCompletedSessions(scan1Ctx, p.OrgID, curTime, sinceNano)
	slowAnn.Store(false)
	callsAfter1 := annCalls.Load()
	if callsAfter1 != 1 {
		t.Fatalf("expected scan 1 to abort after run 1 on deadline, got %d ListAnnotations calls", callsAfter1)
	}

	// 1 minute later (inside 15m backoff window): skipped with 0 extra GCS annotation calls.
	curTime = now.Add(time.Minute)
	if err := eng.ScanCompletedSessions(ctx); err != nil {
		t.Fatalf("scan 2: %v", err)
	}
	if annCalls.Load() != callsAfter1 {
		t.Fatalf("expected backoff to suppress repeat scan, calls jumped %d -> %d", callsAfter1, annCalls.Load())
	}

	// After backoff expires (16m later): retries cleanly and processes both runs.
	curTime = now.Add(defaultScanErrorBackoff + time.Minute)
	if err := eng.ScanCompletedSessions(ctx); err != nil {
		t.Fatalf("scan 3: %v", err)
	}
	if got := annCalls.Load(); got != callsAfter1+2 {
		t.Fatalf("expected scan 3 after backoff expiry to assemble both runs (%d calls), got %d", callsAfter1+2, got)
	}

	// On a cold Activities instance with ForceNewRevision=false, DB watermark pre-check
	// skips all GCS annotation reads when (run_count, latest_run_id) is already published.
	callsBeforeCold := annCalls.Load()
	coldActs := NewActivities(db, objs, NewEntitlementCache(), nil, func() time.Time { return curTime })
	env, aerr := coldActs.AssembleSessionSnapshot(ctx, AssembleSessionInput{
		OrgID:         p.OrgID,
		SessionID:     "sess_bo",
		TriggerSource: TriggerAutoCompleted,
	})
	if aerr != nil {
		t.Fatalf("cold AssembleSessionSnapshot: %v", aerr)
	}
	if env.Published {
		t.Fatalf("expected already-published session to return Published=false")
	}
	if annCalls.Load() != callsBeforeCold {
		t.Fatalf("expected 0 GCS ListAnnotations on already-published session, got +%d", annCalls.Load()-callsBeforeCold)
	}
}

type errObjStore struct {
	fakeObjStore
	onListAnn func()
	putErr    func() error
}

func (e *errObjStore) ListAnnotations(ctx context.Context, runID string) (map[string][]byte, error) {
	if e.onListAnn != nil {
		e.onListAnn()
	}
	return e.fakeObjStore.ListAnnotations(ctx, runID)
}

func (e *errObjStore) PutOverflow(ctx context.Context, key string, data []byte) error {
	if e.putErr != nil {
		if err := e.putErr(); err != nil {
			return err
		}
	}
	return e.fakeObjStore.PutOverflow(ctx, key, data)
}

type countingObjStore struct {
	fakeObjStore
	onRead func()
}

func (c *countingObjStore) ReadManifest(ctx context.Context, runID string) (contract.Manifest, bool) {
	if c.onRead != nil {
		c.onRead()
	}
	return c.fakeObjStore.ReadManifest(ctx, runID)
}
