package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/pgtest"
	"github.com/23Step/23step/server/internal/tenant"
)

type countingStore struct {
	store
	listSidecars atomic.Int64
	imageSize    atomic.Int64
	thumbSize    atomic.Int64
	openFrame    atomic.Int64
	getManifest  atomic.Int64
	getShare     atomic.Int64
	getRunObj    atomic.Int64
}

func (c *countingStore) ListSidecars(ctx context.Context, id string) ([][]byte, error) {
	c.listSidecars.Add(1)
	return c.store.ListSidecars(ctx, id)
}

func (c *countingStore) ImageSize(ctx context.Context, id, branch string, seq int) (int64, error) {
	c.imageSize.Add(1)
	return c.store.ImageSize(ctx, id, branch, seq)
}

func (c *countingStore) ThumbSize(ctx context.Context, id, branch string, seq int) (int64, error) {
	c.thumbSize.Add(1)
	return c.store.ThumbSize(ctx, id, branch, seq)
}

func (c *countingStore) OpenFrame(ctx context.Context, id, branch string, seq int) (io.ReadCloser, error) {
	c.openFrame.Add(1)
	return c.store.OpenFrame(ctx, id, branch, seq)
}

func (c *countingStore) GetRun(ctx context.Context, id string) (contract.Run, error) {
	c.getRunObj.Add(1)
	return c.store.GetRun(ctx, id)
}

func (c *countingStore) GetBytes(ctx context.Context, key string) ([]byte, error) {
	if strings.HasSuffix(key, "/manifest.json") {
		c.getManifest.Add(1)
	} else if strings.HasPrefix(key, "shares/") && strings.HasSuffix(key, ".json") {
		c.getShare.Add(1)
	}
	return c.store.GetBytes(ctx, key)
}

func (c *countingStore) reset() {
	c.listSidecars.Store(0)
	c.imageSize.Store(0)
	c.thumbSize.Store(0)
	c.openFrame.Store(0)
	c.getManifest.Store(0)
	c.getShare.Store(0)
	c.getRunObj.Store(0)
}

func TestStepsListBatchEquivalenceAndBoundedStorageOps(t *testing.T) {
	exerciseStepsListScale(t, "")
}

func TestStepsListBatchEquivalencePostgres(t *testing.T) {
	exerciseStepsListScale(t, pgtest.RuntimeDSN(t, "step23_scale"))
}

func exerciseStepsListScale(t *testing.T, dbURL string) {
	t.Helper()
	dir := t.TempDir()
	srv, err := New(Config{
		Token:       testToken,
		MediaKey:    testMediaKey,
		Storage:     "local",
		LocalDir:    dir,
		DatabaseURL: dbURL,
		OwnerEmail:  testOwner,
		Team:        testMember,
	})
	if err != nil {
		t.Fatal(err)
	}
	cs := &countingStore{store: srv.store}
	srv.store = cs
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	ctx := context.Background()
	ownerP, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	framePNG := tinyPNG(t)
	largePayload := strings.Repeat("line of verbose tool output with json fields and logs\n", 400)
	baseTime := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)

	// Seed 20 finalized runs, each with 40 non-click desktop frames (legacy sidecars without ThumbObject)
	// plus deduplicated frames, large trace payloads, commands, and mixed outcomes.
	const numRuns = 20
	const framesPerRun = 40
	for r := 0; r < numRuns; r++ {
		runID := "11111111-2222-4333-8444-" + leftPadHex(r+1, 12)
		createdAt := baseTime.Add(time.Duration(r) * time.Minute).Format(time.RFC3339Nano)
		if err := srv.store.CreateRun(ctx, contract.Run{
			RunID: runID, OrgID: ownerP.OrgID,
			ScreenW: 1600, ScreenH: 1000, Scale: 1, CreatedAt: createdAt,
		}); err != nil {
			t.Fatal(err)
		}
		prompt := "Investigate step performance #" + strconv.Itoa(r)
		if r%5 == 0 {
			prompt = ""
		}
		if err := srv.accounts.InsertRun(ctx, ownerP, tenant.RunMeta{
			ID: runID, OwnerEmail: testOwner, Name: "Perf Run " + strconv.Itoa(r),
			Visibility: "private", ScreenW: 1600, ScreenH: 1000,
			CreatedAt: createdAt, Prompt: prompt,
		}); err != nil {
			t.Fatal(err)
		}
		share, err := srv.ensureShare(ctx, runID, testOwner, "private")
		if err != nil {
			t.Fatal(err)
		}
		if err := srv.accounts.BindShare(ctx, ownerP, runID, share.ShareID, "private"); err != nil {
			t.Fatal(err)
		}

		frames := make([]contract.StoredFrame, 0, framesPerRun)
		if err := srv.store.SaveFrame(ctx, runID, "", 1, strings.NewReader(string(framePNG)), false); err != nil {
			t.Fatal(err)
		}
		for seq := 1; seq <= framesPerRun; seq++ {
			fTs := baseTime.Add(time.Duration(r)*time.Minute + time.Duration(seq)*time.Second).Format(time.RFC3339Nano)
			ident := 0
			obj := contract.FramePNG(runID, "", seq)
			if seq > 1 {
				ident = 1
				obj = contract.FramePNG(runID, "", 1)
			}
			// Simulate legacy desktop/timer captures (no URL, non-click trigger, empty ThumbObject).
			sf := contract.StoredFrame{
				Frame: contract.Frame{
					Seq:            seq,
					Trigger:        contract.TriggerTimer,
					Ts:             fTs,
					App:            "Terminal",
					WindowTitle:    "zsh — build",
					IdenticalToSeq: ident,
				},
				Object:     obj,
				ReceivedAt: fTs,
			}
			frames = append(frames, sf)
			rawSF, _ := json.Marshal(sf)
			_, _ = srv.store.PutSidecar(ctx, runID, seq, rawSF)
			_ = srv.accounts.IndexFrame(ctx, ownerP, runID, seq, sf.App, sf.URL, sf.WindowTitle, "", "daemon", "")
		}

		dur := 250
		var cmdExit *int
		if r%3 == 0 {
			nz := 1
			cmdExit = &nz
		} else if r%3 == 1 {
			z := 0
			cmdExit = &z
		}
		if _, err := srv.accounts.RecordCommand(ctx, ownerP, tenant.CommandInput{
			RunID:      runID,
			Command:    "go test ./... -count=1",
			StartedAt:  baseTime.Add(time.Duration(r)*time.Minute + 5*time.Second).Format(time.RFC3339Nano),
			DurationMS: &dur,
			ExitCode:   cmdExit,
		}); err != nil {
			t.Fatal(err)
		}

		toolStatus := "OK"
		if r%5 == 2 {
			toolStatus = "STATUS_CODE_ERROR"
		}
		evBase := baseTime.Add(time.Duration(r) * time.Minute)
		events := []tenant.TraceEvent{
			{
				ID: runID + "-hb", RunID: runID, Kind: "session",
				Ts: evBase.Format(time.RFC3339Nano), TsUnix: evBase.UnixNano(),
			},
			{
				ID: runID + "-up", RunID: runID, Kind: "user_prompt",
				Ts: evBase.Add(time.Second).Format(time.RFC3339Nano), TsUnix: evBase.Add(time.Second).UnixNano(),
				Text: "User prompt from hook #" + strconv.Itoa(r),
			},
			{
				ID: runID + "-th", RunID: runID, Kind: "thought",
				Ts: evBase.Add(2 * time.Second).Format(time.RFC3339Nano), TsUnix: evBase.Add(2 * time.Second).UnixNano(),
				Model: "gemini-2.5-pro", Harness: "antigravity",
				Text: "Checking query plan and GCS round-trips", InputTokens: 2000, OutputTokens: 300, TotalTokens: 2300,
			},
			{
				ID: runID + "-tr", RunID: runID, Kind: "tool_result",
				Ts: evBase.Add(3 * time.Second).Format(time.RFC3339Nano), TsUnix: evBase.Add(3 * time.Second).UnixNano(),
				ToolName: "run_command", Status: toolStatus, Args: largePayload, Result: "PASS ok internal/api 0.42s\n" + largePayload,
			},
		}
		if r%4 == 1 {
			events = append(events, tenant.TraceEvent{
				ID: runID + "-stop", RunID: runID, Kind: "session",
				Ts: evBase.Add(45 * time.Second).Format(time.RFC3339Nano), TsUnix: evBase.Add(45 * time.Second).UnixNano(),
				Status: "MAX_TOKEN_BUDGET_EXCEEDED", Text: "Workspace quota reached",
			})
		}
		if err := srv.accounts.InsertTraceEvents(ctx, ownerP, events); err != nil {
			t.Fatal(err)
		}

		man := contract.Manifest{
			RunID:       runID,
			ScreenW:     1600,
			ScreenH:     1000,
			CreatedAt:   createdAt,
			Finalized:   true,
			FinalizedAt: evBase.Add(50 * time.Second).Format(time.RFC3339Nano),
			FrameCount:  len(frames),
			Frames:      frames,
		}
		if r%4 == 2 {
			man.Outcome = contract.StepStatusStoppedByUser
			man.OutcomeDetail = "Canceled in editor"
		} else if r%4 == 3 {
			man.Outcome = contract.StepStatusError
			man.OutcomeDetail = "Daemon terminated unexpectedly"
		}
		rawMan, _ := json.Marshal(man)
		if err := srv.store.PutManifest(ctx, runID, rawMan); err != nil {
			t.Fatal(err)
		}
		if err := srv.accounts.MarkFinal(ctx, ownerP, runID); err != nil {
			t.Fatal(err)
		}
	}

	// Simulate a cold container restart by resetting in-memory runCache and counters.
	srv.runCache = newStepRunCache()
	cs.reset()

	listed, err := srv.accounts.ListSteps(ctx, ownerP, tenant.StepFilter{Mine: true, Limit: 50})
	if err != nil || len(listed) != numRuns {
		t.Fatalf("ListSteps got %d err=%v, want %d", len(listed), err, numRuns)
	}

	now := baseTime.Add(2 * time.Hour)
	batchStats := srv.buildRunListStatsBatch(ctx, ownerP.OrgID, listed, now)

	coldSidecars := cs.listSidecars.Load()
	coldImageChecks := cs.imageSize.Load() + cs.thumbSize.Load()
	if coldSidecars != 0 {
		t.Fatalf("expected 0 ListSidecars calls on cold finalized runs, got %d", coldSidecars)
	}
	// Each of the 20 runs has 40 non-click frames (800 total frames), yet pickPreviewFrame
	// must probe only 1 frame per run instead of scanning all 800 frames.
	if coldImageChecks > int64(numRuns) {
		t.Fatalf("expected <= %d image/thumb size checks on cold load, got %d (N-frame scan regression)", numRuns, coldImageChecks)
	}

	// Verify 100% field-by-field equivalence against legacy per-run runListStats.
	for i, run := range listed {
		want := srv.runListStats(ctx, ownerP.OrgID, run, now)
		got := batchStats[i]
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("run %d (%s) mismatch:\ngot:  %+v\nwant: %+v", i, run.ID, got, want)
		}
	}

	// Warm /app/steps load + /app/live/snapshot must do ZERO manifest/sidecar/size storage ops.
	cs.reset()
	start := time.Now()
	res := sessionReq(t, http.MethodGet, ts.URL+"/app/steps", "", testOwner)
	html := readBody(t, res)
	elapsed := time.Since(start)
	if res.StatusCode != http.StatusOK || !strings.Contains(html, "Perf Run 0") {
		t.Fatalf("steps page status=%d len=%d", res.StatusCode, len(html))
	}
	if cs.listSidecars.Load() != 0 || cs.getManifest.Load() != 0 || cs.imageSize.Load() != 0 || cs.thumbSize.Load() != 0 {
		t.Fatalf("expected 0 storage ops on warm /app/steps, got sidecars=%d manifests=%d imgSize=%d thumbSize=%d",
			cs.listSidecars.Load(), cs.getManifest.Load(), cs.imageSize.Load(), cs.thumbSize.Load())
	}
	t.Logf("warm /app/steps (20 runs x 40 frames = 800 frames) rendered in %v with 0 storage calls", elapsed)

	cs.reset()
	snapRes := sessionReq(t, http.MethodGet, ts.URL+"/app/live/snapshot", "", testOwner)
	var snap livePayload
	if err := decodeJSON(t, snapRes, &snap); err != nil {
		t.Fatal(err)
	}
	if len(snap.Agents) != 12 { // 8 finalized foreground runs (cap 8) + 4 finalized promptless background runs
		t.Fatalf("expected 12 finalized agents (8 fg + 4 bg) in live snapshot, got %d", len(snap.Agents))
	}
	if cs.listSidecars.Load() != 0 || cs.getManifest.Load() != 0 || cs.imageSize.Load() != 0 || cs.thumbSize.Load() != 0 {
		t.Fatalf("expected 0 storage ops on warm /app/live/snapshot, got sidecars=%d manifests=%d imgSize=%d thumbSize=%d",
			cs.listSidecars.Load(), cs.getManifest.Load(), cs.imageSize.Load(), cs.thumbSize.Load())
	}

	// Simulate brand-new cold container restarts now that manifest_synced=1 & preview_ready=1 are in SQL:
	// /app/steps, /app/steps?sort=tokens, /app/sessions, and /app/dashboard must ALL do ZERO GCS ops!
	for _, tc := range []struct {
		name   string
		path   string
		needle string
	}{
		{"cold /app/steps", "/app/steps", "Perf Run 0"},
		{"cold /app/steps?sort=tokens", "/app/steps?sort=tokens", "Perf Run 0"},
		{"cold /app/sessions", "/app/sessions", "Perf Run"},
		{"cold /app/dashboard", "/app/dashboard", "Usage"},
	} {
		srv.runCache = newStepRunCache()
		cs.reset()
		coldStart := time.Now()
		pageRes := sessionReq(t, http.MethodGet, ts.URL+tc.path, "", testOwner)
		pageHTML := readBody(t, pageRes)
		coldDur := time.Since(coldStart)
		if pageRes.StatusCode != http.StatusOK || !strings.Contains(pageHTML, tc.needle) {
			t.Fatalf("%s status=%d len=%d", tc.name, pageRes.StatusCode, len(pageHTML))
		}
		if cs.listSidecars.Load() != 0 || cs.getManifest.Load() != 0 || cs.imageSize.Load() != 0 || cs.thumbSize.Load() != 0 {
			t.Fatalf("expected 0 storage ops on %s, got sidecars=%d manifests=%d imgSize=%d thumbSize=%d",
				tc.name, cs.listSidecars.Load(), cs.getManifest.Load(), cs.imageSize.Load(), cs.thumbSize.Load())
		}
		t.Logf("%s rendered in %v with 0 storage calls", tc.name, coldDur)
	}

	// Verify /app/dashboard serves Brotli-compressed HTML when Accept-Encoding: br, gzip is sent.
	brReq, err := http.NewRequest(http.MethodGet, ts.URL+"/app/dashboard", nil)
	if err != nil {
		t.Fatal(err)
	}
	brReq.Header.Set("Accept-Encoding", "br, gzip")
	brReq.AddCookie(&http.Cookie{Name: sessionCookie, Value: signSession(srv.sessionKey(), testOwner, time.Now().Add(time.Hour))})
	brRes, err := (&http.Client{Transport: &http.Transport{DisableCompression: true}}).Do(brReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = brRes.Body.Close()
	if brRes.StatusCode != http.StatusOK || brRes.Header.Get("Content-Encoding") != "br" {
		t.Fatalf("expected Content-Encoding=br on /app/dashboard, got status=%d enc=%q", brRes.StatusCode, brRes.Header.Get("Content-Encoding"))
	}

	// Verify progressive /s/{shareID}/thumb/1 -> /s/{shareID}/frames/1 upgrade caches share.json & run.json in memory.
	firstShareID := listed[0].ShareID
	firstThumb := sessionReq(t, http.MethodGet, ts.URL+"/s/"+firstShareID+"/thumb/1", "", testOwner)
	_ = firstThumb.Body.Close()
	if firstThumb.StatusCode != http.StatusOK {
		t.Fatalf("thumb status=%d", firstThumb.StatusCode)
	}
	cs.reset()
	upFull := sessionReq(t, http.MethodGet, ts.URL+"/s/"+firstShareID+"/frames/1", "", testOwner)
	_ = upFull.Body.Close()
	if upFull.StatusCode != http.StatusOK {
		t.Fatalf("frame status=%d", upFull.StatusCode)
	}
	if cs.getShare.Load() != 0 || cs.getRunObj.Load() != 0 {
		t.Fatalf("expected 0 share/run object reads on cached progressive frame upgrade, got shares=%d runObjs=%d",
			cs.getShare.Load(), cs.getRunObj.Load())
	}
}

func TestFinalizeRunPopulatesManifestMetaZeroColdGCS(t *testing.T) {
	dir := t.TempDir()
	srv, err := New(Config{
		Token:      testToken,
		MediaKey:   testMediaKey,
		Storage:    "local",
		LocalDir:   dir,
		OwnerEmail: testOwner,
		Team:       testMember,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	run := createRun(t, ts, 1280, 720, 1)
	up := postFrame(t, ts, run.RunID, contract.Frame{
		Seq:         1,
		Trigger:     contract.TriggerClick,
		Ts:          time.Now().UTC().Format(time.RFC3339Nano),
		X:           100,
		Y:           200,
		App:         "Chrome",
		WindowTitle: "Dashboard",
		URL:         "https://app.23step.com/app/dashboard",
	}, false)
	putPNG(t, up.UploadURL, tinyPNG(t))

	cs := &countingStore{store: srv.store}
	srv.store = cs
	finRes := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/finalize", `{"outcome":"completed"}`)
	_ = finRes.Body.Close()
	if finRes.StatusCode != http.StatusOK {
		t.Fatalf("finalize status=%d", finRes.StatusCode)
	}

	// Even on a brand-new cold container before ANY read has ever occurred, finalizeRunWithMeta
	// already persisted manifest_synced=1 and preview_ready=1 in SQL.
	for _, path := range []string{"/app/steps", "/app/sessions", "/app/dashboard"} {
		srv.runCache = newStepRunCache()
		cs.reset()
		res := sessionReq(t, http.MethodGet, ts.URL+path, "", testOwner)
		_ = readBody(t, res)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("%s status=%d", path, res.StatusCode)
		}
		if cs.listSidecars.Load() != 0 || cs.getManifest.Load() != 0 || cs.imageSize.Load() != 0 || cs.thumbSize.Load() != 0 {
			t.Fatalf("expected 0 cold storage ops on %s right after finalize, got sidecars=%d manifests=%d imgSize=%d thumbSize=%d",
				path, cs.listSidecars.Load(), cs.getManifest.Load(), cs.imageSize.Load(), cs.thumbSize.Load())
		}
	}
}

func TestStepViewLiveRunCachingAndNoDoubleSidecars(t *testing.T) {
	ctx := context.Background()
	srv, err := New(Config{
		Token:           testToken,
		MediaKey:        testMediaKey,
		Storage:         "local",
		LocalDir:        t.TempDir(),
		OwnerEmail:      testOwner,
		Team:            testMember,
		StaleRunTimeout: 10 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	cs := &countingStore{store: srv.store}
	srv.store = cs
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	ownerP, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}

	// Create an unfinalized run backdated beyond staleRunTimeout so maybeReapSingleRunWithData
	// exercises its activity check without reaping (frames are recent).
	runID := "22222222-3333-4444-8555-000000000001"
	oldCreatedAt := time.Now().UTC().Add(-20 * time.Minute).Format(time.RFC3339Nano)
	if err := srv.store.CreateRun(ctx, contract.Run{
		RunID: runID, OrgID: ownerP.OrgID, RunName: "Live Step View Perf",
		ScreenW: 1280, ScreenH: 720, Scale: 1, CreatedAt: oldCreatedAt,
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertRun(ctx, ownerP, tenant.RunMeta{
		ID: runID, OwnerEmail: testOwner, Name: "Live Step View Perf",
		Visibility: contract.VisOrg, ScreenW: 1280, ScreenH: 720,
		CreatedAt: oldCreatedAt,
	}); err != nil {
		t.Fatal(err)
	}
	share, err := srv.ensureShare(ctx, runID, testOwner, contract.VisOrg)
	if err != nil {
		t.Fatalf("ensureShare: %v", err)
	}
	if err := srv.accounts.BindShare(ctx, ownerP, runID, share.ShareID, contract.VisOrg); err != nil {
		t.Fatal(err)
	}

	// Post initial frame via the real HTTP endpoint.
	postFrame := func(seq int, u string) {
		t.Helper()
		body, _ := json.Marshal(contract.Frame{
			Seq:     seq,
			Trigger: contract.TriggerClick,
			Ts:      time.Now().UTC().Format(time.RFC3339Nano),
			App:     "Chrome",
			URL:     u,
		})
		req, err := http.NewRequest(http.MethodPost, ts.URL+"/runs/"+runID+"/frames", strings.NewReader(string(body)))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+testToken)
		req.Header.Set("Content-Type", "application/json")
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if r.StatusCode != http.StatusOK {
			t.Fatalf("POST frame %d status=%d body=%s", seq, r.StatusCode, readBody(t, r))
		}
		_ = r.Body.Close()
	}
	postFrame(1, "https://example.com/1")

	// Cold /s/{id}.json load: at most 1 ListSidecars call (never 2 from maybeReapSingleRun).
	srv.evictRunCache(runID)
	cs.reset()
	res1 := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID+".json", "", testOwner)
	var doc1 contract.StepDocument
	if err := decodeJSON(t, res1, &doc1); err != nil {
		t.Fatalf("decode doc1: %v", err)
	}
	if len(doc1.Frames) != 1 || doc1.Finalized {
		t.Fatalf("doc1 got frames=%d finalized=%v, want 1 false", len(doc1.Frames), doc1.Finalized)
	}
	if got := cs.listSidecars.Load(); got != 1 {
		t.Fatalf("cold live step view called ListSidecars %d times, want 1", got)
	}

	// Warm /s/{id}.json reload with no new frames: 0 ListSidecars calls.
	cs.reset()
	res2 := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID+".json", "", testOwner)
	var doc2 contract.StepDocument
	if err := decodeJSON(t, res2, &doc2); err != nil {
		t.Fatalf("decode doc2: %v", err)
	}
	if len(doc2.Frames) != 1 {
		t.Fatalf("doc2 got frames=%d, want 1", len(doc2.Frames))
	}
	if got := cs.listSidecars.Load(); got != 0 {
		t.Fatalf("warm live step view called ListSidecars %d times, want 0", got)
	}

	// Post a second frame: recordLiveFrameCache updates the cached live manifest in-place,
	// so the next /s/{id}.json sees 2 frames with 0 ListSidecars calls!
	postFrame(2, "https://example.com/2")

	cs.reset()
	res3 := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID+".json", "", testOwner)
	var doc3 contract.StepDocument
	if err := decodeJSON(t, res3, &doc3); err != nil {
		t.Fatalf("decode doc3: %v", err)
	}
	if len(doc3.Frames) != 2 || doc3.Frames[1].Seq != 2 {
		t.Fatalf("doc3 got frames=%d, want 2 with seq=2", len(doc3.Frames))
	}
	if got := cs.listSidecars.Load(); got != 0 {
		t.Fatalf("live step view after incremental frame called ListSidecars %d times, want 0", got)
	}
}

func leftPadHex(n, width int) string {
	s := strconv.FormatInt(int64(n), 16)
	if len(s) >= width {
		return s
	}
	return strings.Repeat("0", width-len(s)) + s
}
