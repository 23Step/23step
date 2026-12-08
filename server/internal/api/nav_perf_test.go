package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

type slowCountingDistStore struct {
	store
	delay     time.Duration
	body      string
	distReads atomic.Int64
}

func (s *slowCountingDistStore) OpenDist(ctx context.Context, name string) (io.ReadCloser, error) {
	s.distReads.Add(1)
	if s.delay > 0 {
		select {
		case <-time.After(s.delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return io.NopCloser(strings.NewReader(s.body)), nil
}

func TestRolloutDisabledInUnifiedDevStagingZeroGCSReads(t *testing.T) {
	for _, tc := range []struct {
		name     string
		env      string
		serveMCP string
	}{
		{name: "dev unified", env: "dev", serveMCP: "1"},
		{name: "staging unified", env: "staging", serveMCP: "1"},
		{name: "unified serveApp+serveMCP", env: "", serveMCP: "1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, err := New(Config{
				Token:        testToken,
				MediaKey:     testMediaKey,
				Storage:      "local",
				LocalDir:     t.TempDir(),
				OwnerEmail:   testOwner,
				AppURL:       "https://dev.23step.com",
				ServeApp:     "1",
				ServeMCP:     tc.serveMCP,
				Environment:  tc.env,
				RevisionTag:  "rev-aaaa111",
				AppCommit:    "aaaa111",
				AppVersion:   "0.2.0+aaaa111",
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = srv.Close() })
			ds := &slowCountingDistStore{store: srv.store, body: `{}`}
			srv.store = ds

			ctx := context.Background()
			if srv.inlineAssets(ctx, time.Now()) {
				t.Fatalf("inlineAssets = true in unified/preprod, want false")
			}
			if srv.inlineAssetsForRequest(ctx) {
				t.Fatalf("inlineAssetsForRequest = true in unified/preprod, want false")
			}
			if _, ok := srv.cohortTarget(ctx, testOwner); ok {
				t.Fatalf("cohortTarget routed in unified/preprod")
			}
			if st := srv.currentRollout(ctx); st.inProgress() {
				t.Fatalf("currentRollout inProgress in unified/preprod")
			}
			if got := ds.distReads.Load(); got != 0 {
				t.Fatalf("expected 0 rollout-state.json reads in %s, got %d", tc.name, got)
			}
		})
	}
}

func TestRolloutRefreshAheadNonBlockingInProdSplit(t *testing.T) {
	srv, err := New(Config{
		Token:       testToken,
		MediaKey:    testMediaKey,
		Storage:     "local",
		LocalDir:    t.TempDir(),
		OwnerEmail:  testOwner,
		AppURL:      "https://app.23step.com",
		ServeApp:    "1",
		ServeMCP:    "0",
		Environment: "prod",
		RevisionTag: "rev-aaaa111",
		AppCommit:   "aaaa111",
		AppVersion:  "0.2.0+aaaa111",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	ds := &slowCountingDistStore{store: srv.store, delay: 180 * time.Millisecond, body: `{}`}
	srv.store = ds

	// Seed cache as read 7s ago (past rolloutStateRefreshAhead=6s, before rolloutStateTTL=10s).
	seededAt := time.Now().Add(-(rolloutStateRefreshAhead + time.Second))
	srv.rollout.put(rolloutState{published: true}, nil, seededAt)

	start := time.Now()
	inlined := srv.inlineAssetsForRequest(context.Background())
	elapsed := time.Since(start)
	if inlined {
		t.Fatalf("expected inlineAssetsForRequest=false when state is fresh and published")
	}
	if elapsed >= 100*time.Millisecond {
		t.Fatalf("inlineAssetsForRequest blocked for %v during refresh-ahead (delay=180ms)", elapsed)
	}

	// Wait for the background refresh goroutine to finish and verify it updated the cache.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if ds.distReads.Load() >= 1 && !srv.rollout.get(time.Now()).refreshSoon {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if got := ds.distReads.Load(); got != 1 {
		t.Fatalf("expected 1 background refresh read, got %d", got)
	}
	if srv.rollout.get(time.Now()).refreshSoon {
		t.Fatalf("expected background refresh to renew triedAt so refreshSoon is false")
	}
}

func TestLiveSnapshotPluginAndOrgCacheInvalidation(t *testing.T) {
	ctx := context.Background()
	srv, err := New(Config{
		Token:      testToken,
		MediaKey:   testMediaKey,
		Storage:    "local",
		LocalDir:   t.TempDir(),
		OwnerEmail: testOwner,
		Team:       testMember,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	pOwner, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.accounts.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
		OrgID:               pOwner.OrgID,
		PluginID:            tenant.PluginLastLook,
		Status:              "active",
		Enabled:             true,
		EnabledSet:          true,
		TriggerMode:         tenant.TriggerModeOnDemand,
		IncludedMonthlyDocs: 150,
	}); err != nil {
		t.Fatal(err)
	}

	// First snapshot populates livePlugins + cachedOrg + cachedOrgPluginSubs.
	var snap1 livePayload
	if err := decodeJSON(t, sessionReq(t, http.MethodGet, ts.URL+"/app/live/snapshot", "", testOwner), &snap1); err != nil {
		t.Fatal(err)
	}
	if len(snap1.Plugins) != 0 {
		t.Fatalf("initial plugins len = %d, want 0", len(snap1.Plugins))
	}
	if snap1.Quota == nil || snap1.Quota.PlanID != "free" {
		t.Fatalf("initial quota plan = %+v, want free", snap1.Quota)
	}

	// Direct DB plugin write must immediately invalidate cached live plugins via PluginWriteSeq.
	if err := srv.accounts.UpsertLastLookDocument(ctx, tenant.LastLookDocument{
		OrgID:      pOwner.OrgID,
		SessionID:  "sess-live-cache-1",
		Status:     "ready",
		Title:      "Live cache invalidation check",
		OwnerEmail: testOwner,
		Visibility: contract.VisPrivate,
		Verdict:    "Ready to Merge",
		TLDR:       "All checks green.",
	}); err != nil {
		t.Fatal(err)
	}
	// Direct DB org plan write must immediately invalidate cachedOrg via OrgWriteSeq.
	if err := srv.accounts.SetPlan(ctx, pOwner.OrgID, "pro", "active", "cus_test", "sub_test"); err != nil {
		t.Fatal(err)
	}

	var snap2 livePayload
	if err := decodeJSON(t, sessionReq(t, http.MethodGet, ts.URL+"/app/live/snapshot", "", testOwner), &snap2); err != nil {
		t.Fatal(err)
	}
	if len(snap2.Plugins) != 1 || snap2.Plugins[0].SessionID != "sess-live-cache-1" {
		t.Fatalf("expected updated lastlook plugin immediately after write, got %+v", snap2.Plugins)
	}
	if snap2.Quota == nil || snap2.Quota.PlanID != "pro" {
		t.Fatalf("expected updated org plan immediately after SetPlan, got %+v", snap2.Quota)
	}
}

func TestPluginAccessEvaluatorMatchesPerUserRulesAndPopulatesPages(t *testing.T) {
	ctx := context.Background()
	srv, err := New(Config{
		Token:      testToken,
		MediaKey:   testMediaKey,
		Storage:    "local",
		LocalDir:   t.TempDir(),
		OwnerEmail: testOwner,
		Team:       testMember,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	pOwner, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	pMember, err := srv.accounts.PrincipalForEmail(ctx, testMember)
	if err != nil {
		t.Fatal(err)
	}

	team, err := srv.accounts.CreateTeam(ctx, pOwner, "Core")
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.AddTeamMember(ctx, pOwner, team.ID, testMember); err != nil {
		t.Fatal(err)
	}
	squad, err := srv.accounts.CreateSquad(ctx, pOwner, team.ID, "Infra")
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.AddSquadMember(ctx, pOwner, squad.ID, testMember); err != nil {
		t.Fatal(err)
	}

	for _, pid := range []string{tenant.PluginLastLook, tenant.PluginStride, tenant.PluginAegis, tenant.PluginLore} {
		if _, err := srv.accounts.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
			OrgID:               pOwner.OrgID,
			PluginID:            pid,
			Status:              "active",
			Enabled:             pid != tenant.PluginLore,
			EnabledSet:          true,
			TriggerMode:         tenant.TriggerModeOnDemand,
			IncludedMonthlyDocs: 150,
		}); err != nil {
			t.Fatal(err)
		}
	}
	// Disable LastLook for the team, disable Stride for the squad, leave Aegis enabled for everyone.
	if err := srv.accounts.SetPluginTeamEnabled(ctx, pOwner, tenant.PluginLastLook, team.ID, false); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.SetPluginSquadEnabled(ctx, pOwner, tenant.PluginStride, squad.ID, false); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	evalMember := srv.accounts.LoadPluginAccessEvaluator(ctx, pOwner.OrgID, testMember, []string{testOwner, testMember}, now)
	evalOwner := srv.accounts.LoadPluginAccessEvaluator(ctx, pOwner.OrgID, testOwner, []string{testOwner, testMember}, now)

	for _, pid := range []string{tenant.PluginLastLook, tenant.PluginStride, tenant.PluginAegis, tenant.PluginLore, tenant.PluginShipLog} {
		for _, email := range []string{testOwner, testMember} {
			want, _ := srv.accounts.IsPluginEnabledForUser(ctx, pOwner.OrgID, pid, email, now)
			if got := evalMember.EnabledForUser(pid, email); got != want {
				t.Fatalf("evalMember.EnabledForUser(%s, %s) = %v, want %v", pid, email, got, want)
			}
			if got := evalOwner.EnabledForUser(pid, email); got != want {
				t.Fatalf("evalOwner.EnabledForUser(%s, %s) = %v, want %v", pid, email, got, want)
			}
		}
	}

	// Owner (org admin) can still access LastLook on owner's own session, while team-disabled member cannot.
	if !evalOwner.EnabledForSession(tenant.PluginLastLook, testOwner) {
		t.Fatalf("expected owner to have LastLook enabled on own session")
	}
	if evalOwner.EnabledForSession(tenant.PluginLastLook, testMember) {
		t.Fatalf("expected LastLook disabled for member-owned session even when viewed by owner")
	}
	if evalMember.EnabledForSession(tenant.PluginLastLook, testOwner) {
		t.Fatalf("expected LastLook disabled when non-admin caller is in disabled team")
	}
	if !evalMember.EnabledForSession(tenant.PluginAegis, testOwner) {
		t.Fatalf("expected Aegis enabled for member viewing owner session")
	}

	// Seed a session + plugin docs and verify /app/sessions JSON & /app/runs HTML render with batched loader.
	run := createRun(t, ts, 640, 360, 1)
	if _, err := srv.accounts.SetStepPrompt(ctx, pOwner, tenant.PromptUpdate{
		RunID:     run.RunID,
		Prompt:    "Batched plugin list verification",
		SessionID: "sess-batch-plugins-1",
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.UpsertLastLookDocument(ctx, tenant.LastLookDocument{
		OrgID:      pOwner.OrgID,
		SessionID:  "sess-batch-plugins-1",
		Status:     "ready",
		Title:      "Batched plugin list verification",
		OwnerEmail: testOwner,
		Visibility: contract.VisOrg,
		Verdict:    "Ready to Merge",
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.UpsertStrideDocument(ctx, tenant.StrideDocument{
		OrgID:      pOwner.OrgID,
		SessionID:  "sess-batch-plugins-1",
		Status:     "ready",
		Title:      "Batched plugin list verification",
		OwnerEmail: testOwner,
		Visibility: contract.VisOrg,
		Score:      91,
		Verdict:    "Direct path",
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.UpsertAuditDocument(ctx, tenant.AuditDocument{
		OrgID:      pOwner.OrgID,
		PluginID:   tenant.PluginAegis,
		SessionID:  "sess-batch-plugins-1",
		Status:     "ready",
		Title:      "Batched plugin list verification",
		OwnerEmail: testOwner,
		Visibility: contract.VisOrg,
		Score:      88,
		Verdict:    "Low risk",
	}); err != nil {
		t.Fatal(err)
	}

	req, err := http.NewRequest(http.MethodGet, ts.URL+"/app/sessions", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept", "application/json")
	req.AddCookie(stepCookie(testOwner))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var body struct {
		Sessions []listedSession `json:"sessions"`
	}
	if err := decodeJSON(t, res, &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Sessions) != 1 {
		t.Fatalf("sessions count = %d, want 1", len(body.Sessions))
	}
	s0 := body.Sessions[0]
	if !s0.LastLookSubscribed || !s0.LastLookEnabled || s0.LastLookStatus != "ready" {
		t.Fatalf("unexpected LastLook fields: %+v", s0)
	}
	if !s0.StrideSubscribed || !s0.StrideEnabled || s0.StrideStatus != "ready" || s0.StrideScore != 91 {
		t.Fatalf("unexpected Stride fields: %+v", s0)
	}
	if !s0.AegisSubscribed || !s0.AegisEnabled || s0.AegisStatus != "ready" || s0.AegisScore != 88 {
		t.Fatalf("unexpected Aegis fields: %+v", s0)
	}
	if !s0.LoreSubscribed || s0.LoreEnabled {
		t.Fatalf("expected LoreSubscribed=true LoreEnabled=false, got sub=%v en=%v", s0.LoreSubscribed, s0.LoreEnabled)
	}

	// Verify /app/sessions/{id} and /app/runs render 200 cleanly too.
	for _, route := range []string{"/app/sessions/sess-batch-plugins-1", "/app/runs"} {
		r := sessionReq(t, http.MethodGet, ts.URL+route, "", testOwner)
		txt := readBody(t, r)
		if r.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status=%d", route, r.StatusCode)
		}
		if !strings.Contains(txt, "sess-batch-plugins-1") && !strings.Contains(txt, "Batched plugin list verification") {
			t.Fatalf("GET %s missing session content", route)
		}
	}
	_ = pMember
}

func TestSoftNavJoinsInflightPrefetchAndKeepsStaticCacheOnLiveEventBrowser(t *testing.T) {
	requireChrome(t)
	srv, err := New(Config{
		Token:        testToken,
		MediaKey:     testMediaKey,
		Storage:      "local",
		LocalDir:     t.TempDir(),
		OwnerEmail:   testOwner,
		Team:         testMember,
		GoogleClient: "test-client.apps.googleusercontent.com",
	})
	if err != nil {
		t.Fatal(err)
	}

	var sessionsHits atomic.Int64
	var settingsHits atomic.Int64
	baseHandler := srv.Handler()
	wrapped := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/sessions":
			sessionsHits.Add(1)
			// Slow response so pointerdown prefetch is still in flight when click fires!
			time.Sleep(350 * time.Millisecond)
		case "/app/settings":
			settingsHits.Add(1)
		}
		baseHandler.ServeHTTP(w, r)
	})
	ts := httptest.NewServer(wrapped)
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	port, _, logBuf := launchChrome(t)
	ws := waitPage(t, port, logBuf)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	setChromeWindow(t, port, ws, 1280, 900)

	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/dashboard"})
	time.Sleep(400 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!window.__step23SoftNav && !!document.querySelector('.site-nav a[href="/app/sessions"]')`)

	// 1. Trigger pointerdown (starts prefetch) followed 40ms later by click (while prefetch is still in flight).
	evalJS(t, ws, `(function(){
		var a = document.querySelector('.site-nav a[href="/app/sessions"]');
		a.dispatchEvent(new PointerEvent("pointerdown", {bubbles: true, button: 0}));
		setTimeout(function(){ a.click(); }, 40);
		return "ok";
	})()`)
	waitJS(t, ws, `location.pathname === "/app/sessions" && window.__step23SoftNav.stats().swaps >= 1`)
	time.Sleep(100 * time.Millisecond)

	if got := sessionsHits.Load(); got != 1 {
		t.Fatalf("expected pointerdown+click to join in-flight prefetch and hit /app/sessions once, got %d requests", got)
	}
	if joins := evalJS(t, ws, `String(window.__step23SoftNav.stats().prefetchJoins)`); joins != "1" {
		t.Fatalf("expected prefetchJoins=1, got %s", joins)
	}

	// 2. Navigate to /app/settings, then back to /app/runs, then dispatch a step23:live run_updated event.
	// /app/settings must stay fresh in soft cache (0 extra requests on return)!
	evalJS(t, ws, `document.querySelector('#account-menu a[href="/app/settings"]').click(); "ok"`)
	waitJS(t, ws, `location.pathname === "/app/settings"`)
	settingsBefore := settingsHits.Load()

	evalJS(t, ws, `document.querySelector('.site-nav a[href="/app/runs"]').click(); "ok"`)
	waitJS(t, ws, `location.pathname === "/app/runs"`)

	evalJS(t, ws, `window.dispatchEvent(new CustomEvent("step23:live", {detail: {reason: "run_updated", agents: []}})); "ok"`)
	evalJS(t, ws, `document.querySelector('#account-menu a[href="/app/settings"]').click(); "ok"`)
	waitJS(t, ws, `location.pathname === "/app/settings" && window.__step23SoftNav.stats().cacheHits >= 1`)
	time.Sleep(150 * time.Millisecond)

	if after := settingsHits.Load(); after != settingsBefore {
		t.Fatalf("expected /app/settings to remain fresh in soft cache across step23:live run_updated, before=%d after=%d", settingsBefore, after)
	}
}
