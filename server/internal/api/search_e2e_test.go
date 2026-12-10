package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/pgtest"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestSearchSessionsRunsAndReplaysEndToEndInChrome(t *testing.T) {
	t.Parallel()
	runSearchSessionsRunsAndReplaysE2EInChrome(t, "")
}

func TestSearchSessionsRunsAndReplaysEndToEndInChromePostgres(t *testing.T) {
	t.Parallel()
	runSearchSessionsRunsAndReplaysE2EInChrome(t, pgtest.RuntimeDSN(t, "step23_searche2e"))
}

func runSearchSessionsRunsAndReplaysE2EInChrome(t *testing.T, dbURL string) {
	t.Helper()
	requireChrome(t)

	srv, err := New(Config{
		Token:       testToken,
		MediaKey:    testMediaKey,
		Storage:     "local",
		LocalDir:    t.TempDir(),
		DatabaseURL: dbURL,
		OwnerEmail:  testOwner,
		Team:        testMember,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	ctx := context.Background()
	owner, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	member, err := srv.accounts.PrincipalForEmail(ctx, testMember)
	if err != nil {
		t.Fatal(err)
	}

	tm, err := srv.accounts.CreateTeam(ctx, owner, "Platform")
	if err != nil {
		t.Fatal(err)
	}
	for _, em := range []string{owner.Email, member.Email} {
		if err := srv.accounts.AddTeamMember(ctx, owner, tm.ID, em); err != nil {
			t.Fatal(err)
		}
	}
	sq, err := srv.accounts.CreateSquad(ctx, owner, tm.ID, "Checkout")
	if err != nil {
		t.Fatal(err)
	}
	for _, em := range []string{owner.Email, member.Email} {
		if err := srv.accounts.AddSquadMember(ctx, owner, sq.ID, em); err != nil {
			t.Fatal(err)
		}
	}

	ownerKey, _, err := srv.accounts.CreateKey(ctx, owner, "owner-search-e2e", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	memberKey, _, err := srv.accounts.CreateKey(ctx, member, "member-search-e2e", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}

	createRunAs := func(key, who string, payload map[string]any, vis, disc string) (string, string) {
		t.Helper()
		raw, _ := json.Marshal(payload)
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/runs", strings.NewReader(string(raw)))
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var created contract.CreateRunResponse
		if err := decodeJSON(t, res, &created); err != nil {
			t.Fatal(err)
		}
		sreq, _ := http.NewRequest(http.MethodPost, ts.URL+"/runs/"+created.RunID+"/share", strings.NewReader("{}"))
		sreq.Header.Set("Authorization", "Bearer "+key)
		sres, err := http.DefaultClient.Do(sreq)
		if err != nil {
			t.Fatal(err)
		}
		var shared contract.ShareResponse
		if err := decodeJSON(t, sres, &shared); err != nil {
			t.Fatal(err)
		}
		if vis != "" && vis != "private" {
			p1 := sessionReq(t, http.MethodPatch, ts.URL+"/s/"+shared.ShareID, `{"visibility":"`+vis+`"}`, who)
			p1.Body.Close()
		}
		if disc != "" && disc != "hidden" {
			p2 := sessionReq(t, http.MethodPatch, ts.URL+"/s/"+shared.ShareID, `{"discoverability":"`+disc+`"}`, who)
			p2.Body.Close()
		}
		return created.RunID, shared.ShareID
	}

	finalizeAs := func(key, runID, body string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/runs/"+runID+"/finalize", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		readBody(t, res)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("finalize %s: %d", runID, res.StatusCode)
		}
	}

	baseTS := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

	// --- Seed multi-user, multi-session dataset ---
	// 1. Owner Session ("sess-e2e-checkout", squad+team discoverable via team):
	//    - run1: screenshots, commands (exit 0 + exit 2), user_prompt, thought ("checkout taxation"),
	//            tool_call (spec/checkout_tax_spec.rb), tool_result (AssertCaseToken + error),
	//            assistant_response ("checkout tax"), comment ("Verified rounding_mismatch_42").
	//    - run2: linked background subagent ("auditor" / "Billing Auditor"), killed.
	run1, share1 := createRunAs(ownerKey, testOwner, map[string]any{
		"run_name":      "Checkout tax fix",
		"session_id":    "sess-e2e-checkout",
		"session_title": "Checkout Billing Pipeline",
		"git_repo":      "acme/billing",
		"git_branch":    "feat/vat-fix",
		"workspace":     "/workspace/billing",
		"hostname":      "mac-studio-1",
		"screen_w":      640,
		"screen_h":      360,
		"scale":         1,
		"prompt":        "Fix checkout tax rounding for EU invoices",
	}, "team", "team")

	up1 := postFrame(t, ts, run1, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: baseTS.Format(time.RFC3339),
		X: 40, Y: 40, WindowTitle: "Cart Overview", App: "Chrome", URL: "https://shop.example/cart",
		Description: "Initial cart total", Hostname: "mac-studio-1",
	}, false)
	putPNG(t, up1.UploadURL, gridLabeled(t, "Cart Overview", 40, 40))

	up2 := postFrame(t, ts, run1, contract.Frame{
		Seq: 2, Trigger: contract.TriggerKey, Ts: baseTS.Add(1 * time.Second).Format(time.RFC3339),
		X: 80, Y: 60, WindowTitle: "Checkout Confirm", App: "Chrome", URL: "https://shop.example/checkout/confirm",
		Description: "Observed rounding_mismatch_42 on VAT line", Hostname: "mac-studio-1",
	}, false)
	putPNG(t, up2.UploadURL, gridLabeled(t, "Checkout Confirm", 80, 60))

	exitZero, exitTwo := 0, 2
	if _, err := srv.accounts.RecordCommand(ctx, owner, tenant.CommandInput{
		RunID: run1, Command: "go test ./internal/billing/... -run TestVATRounding",
		Cwd: "/workspace/billing", Shell: "zsh", ExitCode: &exitZero,
		StartedAt: baseTS.Add(2 * time.Second).Format(time.RFC3339), Hostname: "mac-studio-1",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.accounts.RecordCommand(ctx, owner, tenant.CommandInput{
		RunID: run1, Command: "deploy/eu-payments --dry-run",
		Cwd: "/workspace/billing", Shell: "zsh", ExitCode: &exitTwo,
		StartedAt: baseTS.Add(3 * time.Second).Format(time.RFC3339), Hostname: "mac-studio-1",
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertTraceEvents(ctx, owner, []tenant.TraceEvent{
		{
			ID: "e2e-te-1", RunID: run1, Kind: "user_prompt",
			Ts: baseTS.Add(4 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(4 * time.Second).UnixNano(),
			Harness: "claude-code", Model: "claude-sonnet-4-5", Hostname: "mac-studio-1",
			Text: "Verify stripe_webhook_retry idempotency",
		},
		{
			ID: "e2e-te-2", RunID: run1, Kind: "thought",
			Ts: baseTS.Add(5 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(5 * time.Second).UnixNano(),
			Harness: "claude-code", Model: "claude-sonnet-4-5", Hostname: "mac-studio-1",
			Text: "Reviewing checkout taxation guidelines vs exact tax formula",
		},
		{
			ID: "e2e-te-3", RunID: run1, Kind: "tool_call", ToolName: "read_file",
			Ts: baseTS.Add(6 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(6 * time.Second).UnixNano(),
			Harness: "claude-code", Model: "claude-sonnet-4-5", Hostname: "mac-studio-1",
			Args: `{"path":"spec/checkout_tax_spec.rb"}`,
		},
		{
			ID: "e2e-te-4", RunID: run1, Kind: "tool_result", ToolName: "read_file", Status: "STATUS_CODE_ERROR",
			Ts: baseTS.Add(7 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(7 * time.Second).UnixNano(),
			Harness: "claude-code", Model: "claude-sonnet-4-5", Hostname: "mac-studio-1",
			Result: "AssertCaseToken expected 19.99 got 20.00",
		},
		{
			ID: "e2e-te-5", RunID: run1, Kind: "assistant_response",
			Ts: baseTS.Add(8 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(8 * time.Second).UnixNano(),
			Harness: "claude-code", Model: "claude-sonnet-4-5", Hostname: "mac-studio-1",
			Text: "Fixed checkout tax rounding in billing/vat.go",
		},
	}); err != nil {
		t.Fatal(err)
	}
	cmtRes := sessionReq(t, http.MethodPost, ts.URL+"/s/"+share1+"/comments", `{"text":"Verified rounding_mismatch_42 fix on staging"}`, testOwner)
	cmtRes.Body.Close()
	finalizeAs(ownerKey, run1, `{"outcome":"completed"}`)

	run2, _ := createRunAs(ownerKey, testOwner, map[string]any{
		"run_name":        "Checkout tax edge audit",
		"session_id":      "sess-e2e-checkout-sub",
		"previous_step":   run1,
		"session_title":   "Checkout Billing Pipeline",
		"git_repo":        "acme/billing",
		"git_branch":      "feat/vat-fix",
		"hostname":        "mac-studio-1",
		"is_background":   true,
		"background_kind": "subagent",
		"agent_name":      "auditor",
		"agent_role":      "Billing Auditor",
		"screen_w":        640,
		"screen_h":        360,
		"scale":           1,
		"prompt":          "Audit checkout tax edge cases",
	}, "team", "team")
	if err := srv.accounts.InsertTraceEvents(ctx, owner, []tenant.TraceEvent{
		{
			ID: "e2e-te-sub1", RunID: run2, Kind: "thought",
			Ts: baseTS.Add(15 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(15 * time.Second).UnixNano(),
			Harness: "claude-code", Model: "claude-sonnet-4-5", Hostname: "mac-studio-1",
			Text: "Auditing checkout tax rounding snapshots",
		},
	}); err != nil {
		t.Fatal(err)
	}
	finalizeAs(ownerKey, run2, `{"outcome":"stopped","killed":true}`)

	// 2. Member Team Shared Session ("sess-e2e-ingress"):
	run3, _ := createRunAs(memberKey, testMember, map[string]any{
		"run_name":      "Ingress rollout runbook",
		"session_id":    "sess-e2e-ingress",
		"session_title": "Ingress Rollout Runbook",
		"git_repo":      "acme/infra",
		"git_branch":    "main",
		"workspace":     "/ops/k8s",
		"hostname":      "linux-ci-2",
		"screen_w":      640,
		"screen_h":      360,
		"scale":         1,
		"prompt":        "Audit checkout taxation ingress rules for deploy/us-payments",
	}, "team", "team")
	if _, err := srv.accounts.RecordCommand(ctx, member, tenant.CommandInput{
		RunID: run3, Command: "kubectl describe ingress billing-gw",
		Cwd: "/ops/k8s", Shell: "bash", ExitCode: &exitZero,
		StartedAt: baseTS.Add(20 * time.Second).Format(time.RFC3339), Hostname: "linux-ci-2",
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertTraceEvents(ctx, member, []tenant.TraceEvent{
		{
			ID: "e2e-te-m1", RunID: run3, Kind: "tool_call", ToolName: "edit_file",
			Ts: baseTS.Add(21 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(21 * time.Second).UnixNano(),
			Harness: "codex", Model: "gpt-5", Hostname: "linux-ci-2",
			Args: `{"path":"k8s/ingress.yaml"}`,
		},
		{
			ID: "e2e-te-m2", RunID: run3, Kind: "assistant_response",
			Ts: baseTS.Add(22 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(22 * time.Second).UnixNano(),
			Harness: "codex", Model: "gpt-5", Hostname: "linux-ci-2",
			Text: "Updated ingress annotations for billing-gw",
		},
	}); err != nil {
		t.Fatal(err)
	}
	finalizeAs(memberKey, run3, `{"outcome":"completed"}`)

	// 2b. Member Squad-Only Shared Session ("sess-e2e-squad"): listed only in Squad feed.
	runSquad, _ := createRunAs(memberKey, testMember, map[string]any{
		"run_name":      "Squad checkout checklist",
		"session_id":    "sess-e2e-squad",
		"session_title": "Squad Checkout Checklist",
		"git_repo":      "acme/billing",
		"git_branch":    "squad/qa",
		"hostname":      "linux-ci-2",
		"screen_w":      640,
		"screen_h":      360,
		"scale":         1,
		"prompt":        "Verify squad-only canary rollout checklist",
	}, "squad", "squad")
	if _, err := srv.accounts.RecordCommand(ctx, member, tenant.CommandInput{
		RunID: runSquad, Command: "helm status checkout-squad-canary",
		Cwd: "/ops/helm", Shell: "bash", ExitCode: &exitZero,
		StartedAt: baseTS.Add(25 * time.Second).Format(time.RFC3339), Hostname: "linux-ci-2",
	}); err != nil {
		t.Fatal(err)
	}
	finalizeAs(memberKey, runSquad, `{"outcome":"completed"}`)

	// 3. Member Private Session ("sess-e2e-private"): MUST NEVER leak into Owner's searches!
	run4, _ := createRunAs(memberKey, testMember, map[string]any{
		"run_name":      "Private compensation sheet",
		"session_id":    "sess-e2e-private",
		"session_title": "Private Compensation Notes",
		"hostname":      "linux-ci-2",
		"screen_w":      640,
		"screen_h":      360,
		"scale":         1,
		"prompt":        "Review checkout tax top_secret_salary_token spreadsheet",
	}, "private", "hidden")
	if _, err := srv.accounts.RecordCommand(ctx, member, tenant.CommandInput{
		RunID: run4, Command: "cat /private/top_secret_salary_token.csv",
		Cwd: "/private", Shell: "bash", ExitCode: &exitZero,
		StartedAt: baseTS.Add(30 * time.Second).Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	finalizeAs(memberKey, run4, `{"outcome":"completed"}`)

	// 4. Owner Live (unfinalized) Session ("sess-e2e-live"):
	run5, _ := createRunAs(ownerKey, testOwner, map[string]any{
		"run_name":      "Live canary watcher",
		"session_id":    "sess-e2e-live",
		"session_title": "Live Canary Watcher",
		"git_repo":      "acme/infra",
		"git_branch":    "ops/canary",
		"hostname":      "mac-studio-1",
		"screen_w":      640,
		"screen_h":      360,
		"scale":         1,
		"prompt":        "Watch canary latency metrics",
	}, "private", "hidden")
	if err := srv.accounts.InsertTraceEvents(ctx, owner, []tenant.TraceEvent{
		{
			ID: "e2e-te-live1", RunID: run5, Kind: "thought",
			Ts: baseTS.Add(35 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(35 * time.Second).UnixNano(),
			Harness: "gemini", Model: "gemini-2.5-pro", Hostname: "mac-studio-1",
			Text: "Polling live canary p99 latency",
		},
	}); err != nil {
		t.Fatal(err)
	}

	port, ws, logBuf := launchChrome(t, "--force-device-scale-factor=1")
	setChromeWindow(t, port, ws, 1440, 920)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})

	navAndWait := func(rawURL, readyExpr string) {
		t.Helper()
		cdpCall(t, ws, "Page.navigate", map[string]any{"url": rawURL})
		time.Sleep(250 * time.Millisecond)
		ws = waitPage(t, port, logBuf)
		waitJS(t, ws, readyExpr)
	}

	submitSearch := func(formSel, query, scope string) {
		t.Helper()
		qJSON, _ := json.Marshal(query)
		scJSON, _ := json.Marshal(scope)
		evalJS(t, ws, `(function(){
			var f = document.querySelector(`+strconv.Quote(formSel)+`);
			if (!f) throw new Error("missing form " + `+strconv.Quote(formSel)+`);
			var inp = f.querySelector('input[name="q"]');
			var sel = f.querySelector('select[name="in"]');
			inp.value = `+string(qJSON)+`;
			if (sel) sel.value = `+string(scJSON)+`;
			f.querySelector('button[type="submit"]').click();
			return "ok";
		})()`)
	}

	// =========================================================================
	// PART 1: Sessions Search (/app/sessions) — multi-user feeds, privacy, syntax
	// =========================================================================
	navAndWait(ts.URL+"/app/sessions?view=team", `document.querySelectorAll(".session-card").length === 2`)

	// 1a. Boolean OR across teammates' shared sessions; private teammate session NEVER appears.
	submitSearch("#sessions-filter-form", `(stripe_webhook_retry OR billing-gw)`, "")
	waitJS(t, ws, `new URLSearchParams(location.search).get("q") === "(stripe_webhook_retry OR billing-gw)" && document.querySelectorAll(".session-card").length === 2`)
	if hasPriv := evalJS(t, ws, `String(document.body.textContent.indexOf("sess-e2e-private") >= 0)`); hasPriv != "false" {
		t.Fatalf("private teammate session leaked into team search")
	}

	// 1b. Direct search for teammate's private sentinel returns 0 sessions across mine, squad, team, and org.
	for _, feed := range []string{"mine", "squad", "team", "org"} {
		navAndWait(ts.URL+"/app/sessions?view="+feed+"&q=top_secret_salary_token", `document.querySelector(".empty h2") !== null`)
		if cards := evalJS(t, ws, `String(document.querySelectorAll(".session-card").length)`); cards != "0" {
			t.Fatalf("private sentinel leaked in /app/sessions?view=%s: cards=%s", feed, cards)
		}
	}

	// 1c. Squad feed finds ONLY member's squad-listed session via cmd:helm + author filter (never team-only or private sessions).
	navAndWait(ts.URL+"/app/sessions?view=squad", `document.querySelectorAll(".session-card").length === 1`)
	submitSearch("#sessions-filter-form", `cmd:helm author:`+testMember, "")
	waitJS(t, ws, `new URLSearchParams(location.search).get("q") === `+strconv.Quote(`cmd:helm author:`+testMember)+` && document.querySelectorAll(".session-card").length === 1`)
	squadHit := evalJS(t, ws, `JSON.stringify({
		id: document.querySelector(".session-card").getAttribute("data-session-id"),
		kind: document.querySelector(".session-search-hit .hit-kind") ? document.querySelector(".session-search-hit .hit-kind").textContent : "",
		marks: Array.prototype.map.call(document.querySelectorAll(".session-search-hit mark"), function(m){ return m.textContent; })
	})`)
	if !strings.Contains(squadHit, `"sess-e2e-squad"`) || !strings.Contains(squadHit, `"helm"`) {
		t.Fatalf("unexpected squad cmd+author hit: %s", squadHit)
	}

	// Team feed cmd:kubectl + author filter finds ONLY member's team-listed session.
	navAndWait(ts.URL+"/app/sessions?view=team", `document.querySelectorAll(".session-card").length === 2`)
	submitSearch("#sessions-filter-form", `cmd:kubectl author:`+testMember, "")
	waitJS(t, ws, `new URLSearchParams(location.search).get("q") === `+strconv.Quote(`cmd:kubectl author:`+testMember)+` && document.querySelectorAll(".session-card").length === 1`)
	teamAuthorHit := evalJS(t, ws, `JSON.stringify({
		id: document.querySelector(".session-card").getAttribute("data-session-id"),
		marks: Array.prototype.map.call(document.querySelectorAll(".session-search-hit mark"), function(m){ return m.textContent; })
	})`)
	if !strings.Contains(teamAuthorHit, `"sess-e2e-ingress"`) || !strings.Contains(teamAuthorHit, `"kubectl"`) {
		t.Fatalf("unexpected team cmd+author hit: %s", teamAuthorHit)
	}

	// 1d. Wildcards (`deploy/*payments`), exact phrases, case sensitivity, field qualifiers, status qualifiers on Team & Mine.
	navAndWait(ts.URL+"/app/sessions?view=team", `document.querySelectorAll(".session-card").length === 2`)
	teamCases := []struct {
		query   string
		wantIDs []string
	}{
		{query: `deploy/*payments`, wantIDs: []string{"sess-e2e-ingress", "sess-e2e-checkout"}},
		{query: `"checkout tax" -ingress`, wantIDs: []string{"sess-e2e-checkout"}},
		{query: `case:"AssertCaseToken"`, wantIDs: []string{"sess-e2e-checkout"}},
		{query: `case:"assertcasetoken"`, wantIDs: []string{}},
		{query: `*_spec.rb`, wantIDs: []string{"sess-e2e-checkout"}},
		{query: `repo:acme/billing branch:feat/vat-fix`, wantIDs: []string{"sess-e2e-checkout"}},
		{query: `agent:auditor`, wantIDs: []string{"sess-e2e-checkout-sub"}},
		{query: `has:errors`, wantIDs: []string{"sess-e2e-checkout"}},
		{query: `has:screenshots`, wantIDs: []string{"sess-e2e-checkout"}},
		{query: `is:killed`, wantIDs: []string{"sess-e2e-checkout-sub"}},
		{query: `host:linux-ci-2`, wantIDs: []string{"sess-e2e-ingress"}},
	}
	for _, tc := range teamCases {
		submitSearch("#sessions-filter-form", tc.query, "")
		waitJS(t, ws, `new URLSearchParams(location.search).get("q") === `+strconv.Quote(tc.query)+` && document.querySelectorAll(".session-card").length === `+strconv.Itoa(len(tc.wantIDs)))
		gotIDsJSON := evalJS(t, ws, `JSON.stringify(Array.prototype.map.call(document.querySelectorAll(".session-card"), function(el){ return el.getAttribute("data-session-id"); }))`)
		var gotIDs []string
		if err := json.Unmarshal([]byte(gotIDsJSON), &gotIDs); err != nil {
			t.Fatal(err)
		}
		if !sameStringSet(gotIDs, tc.wantIDs) {
			t.Fatalf("/app/sessions?view=team query %q: got %v, want %v", tc.query, gotIDs, tc.wantIDs)
		}
	}

	// Mine feed: is:running finds Owner's live session; Search syntax popover opens with zero horizontal overflow; Clear resets.
	navAndWait(ts.URL+"/app/sessions?view=mine", `document.querySelectorAll(".session-card").length === 2`)
	submitSearch("#sessions-filter-form", `is:running`, "")
	waitJS(t, ws, `new URLSearchParams(location.search).get("q") === "is:running" && document.querySelectorAll(".session-card").length === 1 && document.querySelector('.session-card[data-session-id="sess-e2e-live"]') !== null`)
	synCheck := evalJS(t, ws, `(function(){
		var d = document.querySelector("details.search-syntax-pop");
		if (!d) return "missing";
		d.open = true;
		if (document.documentElement.scrollWidth > window.innerWidth + 2) return "overflow";
		return "ok";
	})()`)
	if synCheck != "ok" {
		t.Fatalf("search syntax popover check failed: %s", synCheck)
	}
	evalJS(t, ws, `document.querySelector(".clear-all-link").click(); "ok"`)
	waitJS(t, ws, `!new URLSearchParams(location.search).get("q") && document.querySelectorAll(".session-card").length === 2`)

	// 1e. Click-through: /app/sessions search -> /app/sessions/sess-e2e-checkout?q=... -> verify highlights & Clear highlight.
	submitSearch("#sessions-filter-form", `"checkout tax"`, "")
	waitJS(t, ws, `new URLSearchParams(location.search).get("q") === '"checkout tax"' && document.querySelectorAll(".session-card").length === 1`)
	evalJS(t, ws, `document.querySelector('.session-card[data-session-id="sess-e2e-checkout"] .session-title a').click(); "ok"`)
	waitJS(t, ws, `location.pathname === "/app/sessions/sess-e2e-checkout" && document.querySelector(".session-detail-query-bar") !== null && document.querySelectorAll(".search-hit mark").length >= 1`)

	// =========================================================================
	// PART 2: Runs Search (/app/runs) — Cards/List, scope, toggles, cross-field -> Replay
	// =========================================================================
	navAndWait(ts.URL+"/app/runs?view=team", `document.querySelectorAll(".step-card").length === 3`)

	// 2a. Boolean + exclusion on Team feed: matches run1 + run3 (never private run4).
	submitSearch("#steps-filter-form", `(billing-gw OR rounding_mismatch_42) -private`, "")
	waitJS(t, ws, `new URLSearchParams(location.search).get("q") === "(billing-gw OR rounding_mismatch_42) -private" && document.querySelectorAll(".step-card").length === 2`)

	// Toggle List view preserving q & view=team; verify .list-step-sub <mark>.
	evalJS(t, ws, `document.querySelector('.layout-seg a[href*="layout=list"]').click(); "ok"`)
	waitJS(t, ws, `new URLSearchParams(location.search).get("layout") === "list" && new URLSearchParams(location.search).get("q") === "(billing-gw OR rounding_mismatch_42) -private" && document.querySelectorAll("tr.step-row").length === 2 && document.querySelectorAll(".list-step-sub mark").length >= 2`)

	// 2b. Scope in=prompts on /app/runs matches user_prompt trace event (stripe_webhook_retry) and skips frame note (rounding_mismatch_42).
	submitSearch("#steps-filter-form", `stripe_webhook_retry`, "prompts")
	waitJS(t, ws, `new URLSearchParams(location.search).get("in") === "prompts" && document.querySelectorAll("tr.step-row").length === 1 && document.querySelector('tr.step-row[data-run-id="`+run1+`"]') !== null`)

	submitSearch("#steps-filter-form", `rounding_mismatch_42`, "prompts")
	waitJS(t, ws, `new URLSearchParams(location.search).get("q") === "rounding_mismatch_42" && document.querySelector(".empty h2") !== null`)

	// 2c. Field qualifiers on /app/runs (cwd, url, window, note, has:errors, is:background).
	runFieldCases := []struct {
		query  string
		wantID string
	}{
		{query: `cwd:/ops/k8s`, wantID: run3},
		{query: `url:checkout/confirm`, wantID: run1},
		{query: `window:"Checkout Confirm"`, wantID: run1},
		{query: `note:rounding_mismatch_42`, wantID: run1},
		{query: `is:background`, wantID: run2},
	}
	for _, tc := range runFieldCases {
		submitSearch("#steps-filter-form", tc.query, "")
		waitJS(t, ws, `new URLSearchParams(location.search).get("q") === `+strconv.Quote(tc.query)+` && document.querySelectorAll("tr.step-row").length === 1 && document.querySelector('tr.step-row[data-run-id="`+tc.wantID+`"]') !== null`)
	}

	// 2d. Cross-field query propagation: search `prompt:invoices cmd:TestVATRounding` on /app/runs -> click Run 1 -> lands in Replay!
	submitSearch("#steps-filter-form", `prompt:invoices cmd:TestVATRounding`, "")
	waitJS(t, ws, `new URLSearchParams(location.search).get("q") === "prompt:invoices cmd:TestVATRounding" && document.querySelectorAll("tr.step-row").length === 1`)
	evalJS(t, ws, `document.querySelector('tr.step-row[data-run-id="`+run1+`"] a.list-step-title').click(); "ok"`)

	// =========================================================================
	// PART 3: Replay Search (/s/{share1}) — cross-field, collapse auto-expand,
	//         all syntax & field qualifiers, filters, Raw sync, reload & clear
	// =========================================================================
	waitJS(t, ws, `location.pathname === "/s/`+share1+`" && !!window.__step && document.getElementById("stepsearch") && document.getElementById("stepsearch").value === "prompt:invoices cmd:TestVATRounding" && !document.getElementById("searchcount").hidden`)

	// 3a. Cross-field fallback highlights BOTH the prompt ("invoices") AND the command step ("TestVATRounding").
	crossState := evalJS(t, ws, `JSON.stringify({
		count: document.getElementById("searchcount").textContent,
		matches: window.__step.matches().length,
		promptMarks: document.querySelectorAll("#prompttext mark").length,
		markerMatches: document.querySelectorAll("#markers .marker-bar.is-match").length
	})`)
	if crossState != `{"count":"2 / 2","matches":2,"promptMarks":1,"markerMatches":1}` {
		t.Fatalf("unexpected cross-field replay search state: %s", crossState)
	}

	// 3b. Collapse all cards in Context view, search for `rounding_mismatch_42`, and step to the frame hit:
	//     verifies collapsed card auto-expands and active highlight (.is-search-active) is applied!
	evalJS(t, ws, `(function(){
		document.getElementById("searchclear").click();
		document.getElementById("ctx-collapse-all").click();
		return "ok";
	})()`)
	waitJS(t, ws, `document.querySelectorAll("#contextlist .ctx-card.is-collapsed").length >= 3`)

	evalJS(t, ws, `(function(){
		var inp = document.getElementById("stepsearch");
		inp.value = "rounding_mismatch_42";
		inp.dispatchEvent(new Event("input", {bubbles: true}));
		return "ok";
	})()`)
	waitJS(t, ws, `document.getElementById("searchcount").textContent === "1 / 2" && window.__step.index === 1`)
	expandedCheck := evalJS(t, ws, `(function(){
		var card = document.querySelector('#contextlist .ctx-card[data-index="1"]');
		return JSON.stringify({
			exists: !!card,
			collapsed: !!(card && card.classList.contains("is-collapsed")),
			threadMarks: document.querySelectorAll("#thread mark").length
		});
	})()`)
	if expandedCheck != `{"exists":true,"collapsed":false,"threadMarks":1}` {
		t.Fatalf("expected collapsed card to auto-expand on search hit focus, got %s", expandedCheck)
	}

	// Step via Cmd+G -> moves to comment hit (2 / 2), Shift+Cmd+G -> back to frame hit (1 / 2).
	evalJS(t, ws, `document.dispatchEvent(new KeyboardEvent("keydown", {key: "g", metaKey: true, bubbles: true, cancelable: true})); "ok"`)
	if c := evalJS(t, ws, `document.getElementById("searchcount").textContent`); c != "2 / 2" {
		t.Fatalf("after Cmd+G want 2 / 2, got %q", c)
	}
	evalJS(t, ws, `document.dispatchEvent(new KeyboardEvent("keydown", {key: "g", metaKey: true, shiftKey: true, bubbles: true, cancelable: true})); "ok"`)
	if c := evalJS(t, ws, `document.getElementById("searchcount").textContent`); c != "1 / 2" {
		t.Fatalf("after Shift+Cmd+G want 1 / 2, got %q", c)
	}

	// 3c. Combine search with #ctx-screenshots-only -> narrows to ONLY the screenshot frame (1 / 1), excluding the comment.
	evalJS(t, ws, `document.getElementById("ctx-screenshots-only").click(); "ok"`)
	waitJS(t, ws, `window.__step.screenshotsOnly === true && document.getElementById("searchcount").textContent === "1 / 1"`)
	evalJS(t, ws, `document.getElementById("ctx-screenshots-only").click(); "ok"`)
	waitJS(t, ws, `window.__step.screenshotsOnly === false && document.getElementById("searchcount").textContent === "1 / 2"`)

	// 3d. Combine search with #ctx-errors-only -> matches only error entries (`deploy/eu-payments` exit 2 + error tool_result).
	evalJS(t, ws, `(function(){
		var inp = document.getElementById("stepsearch");
		inp.value = "deploy/eu-payments OR TestVATRounding OR AssertCaseToken";
		inp.dispatchEvent(new Event("input", {bubbles: true}));
		return "ok";
	})()`)
	waitJS(t, ws, `window.__step.matches().length === 3`)
	evalJS(t, ws, `document.getElementById("ctx-errors-only").click(); "ok"`)
	waitJS(t, ws, `window.__step.errorsOnly === true && window.__step.matches().length === 2`)
	evalJS(t, ws, `document.getElementById("ctx-errors-only").click(); "ok"`)
	waitJS(t, ws, `window.__step.errorsOnly === false && window.__step.matches().length === 3`)

	// 3e. Comprehensive replay syntax matrix inside #stepsearch:
	replayCases := []struct {
		query  string
		wantN  int
		wantMM int
		wantPM int
	}{
		{query: `"checkout tax"`, wantN: 2, wantMM: 1, wantPM: 1}, // prompt + assistant_response (NOT thought "checkout taxation")
		{query: `case:"AssertCaseToken"`, wantN: 1, wantMM: 1, wantPM: 0},
		{query: `case:"assertcasetoken"`, wantN: 0, wantMM: 0, wantPM: 0},
		{query: `(TestVATRounding OR AssertCaseToken) -dry-run`, wantN: 2, wantMM: 2, wantPM: 0},
		{query: `*_spec.rb`, wantN: 1, wantMM: 1, wantPM: 0},
		{query: `deploy/*payments`, wantN: 1, wantMM: 1, wantPM: 0},
		{query: `cmd:TestVATRounding`, wantN: 1, wantMM: 1, wantPM: 0},
		{query: `cwd:/workspace/billing`, wantN: 9, wantMM: 9, wantPM: 0}, // doc.workspace + commands cwd match all 9 timeline entries
		{query: `url:checkout/confirm`, wantN: 1, wantMM: 1, wantPM: 0},
		{query: `window:"Checkout Confirm"`, wantN: 1, wantMM: 1, wantPM: 0},
		{query: `app:Chrome`, wantN: 2, wantMM: 2, wantPM: 0},
		{query: `note:rounding_mismatch_42`, wantN: 1, wantMM: 1, wantPM: 0},
		{query: `in:commands`, wantN: 2, wantMM: 2, wantPM: 0},
		{query: `in:prompts`, wantN: 2, wantMM: 1, wantPM: 0}, // top prompt + user_prompt event (scope-only, no text mark)
		{query: `in:prompts invoices`, wantN: 1, wantMM: 0, wantPM: 1},
		{query: `in:prompts stripe_webhook_retry`, wantN: 1, wantMM: 1, wantPM: 0},
	}
	for _, tc := range replayCases {
		raw := evalJS(t, ws, `(function(){
			var inp = document.getElementById("stepsearch");
			inp.value = `+strconv.Quote(tc.query)+`;
			inp.dispatchEvent(new Event("input", {bubbles: true}));
			return JSON.stringify({
				n: window.__step.matches().length,
				mm: document.querySelectorAll("#markers .marker-bar.is-match").length,
				pm: document.querySelectorAll("#prompttext mark").length
			});
		})()`)
		var got struct {
			N  int `json:"n"`
			MM int `json:"mm"`
			PM int `json:"pm"`
		}
		if err := json.Unmarshal([]byte(raw), &got); err != nil {
			t.Fatal(err)
		}
		if got.N != tc.wantN || got.MM != tc.wantMM || got.PM != tc.wantPM {
			t.Fatalf("replay query %q: got %+v, want n=%d mm=%d pm=%d", tc.query, got, tc.wantN, tc.wantMM, tc.wantPM)
		}
	}

	// 3f. Switch to Raw view -> edit #textfilter -> verify sync to #stepsearch & URL -> full reload restores search -> clear strips ?q=.
	evalJS(t, ws, `document.getElementById("mode-text").click(); "ok"`)
	waitJS(t, ws, `window.__step.view === "raw"`)
	evalJS(t, ws, `(function(){
		var tf = document.getElementById("textfilter");
		tf.value = "cmd:TestVATRounding";
		tf.dispatchEvent(new Event("input", {bubbles: true}));
		return "ok";
	})()`)
	waitJS(t, ws, `document.getElementById("stepsearch").value === "cmd:TestVATRounding" && new URLSearchParams(location.search).get("q") === "cmd:TestVATRounding" && document.querySelectorAll("#textlist .text-entry").length === 1`)

	// Full reload preserves ?q=cmd:TestVATRounding and restores search match state.
	reloadedURL := evalJS(t, ws, `location.href`)
	navAndWait(reloadedURL, `!!window.__step && document.getElementById("stepsearch").value === "cmd:TestVATRounding" && document.getElementById("searchcount").textContent === "1 / 1"`)

	evalJS(t, ws, `document.getElementById("searchclear").click(); "ok"`)
	waitJS(t, ws, `document.getElementById("searchcount").hidden && !new URLSearchParams(location.search).get("q")`)
}

func sameStringSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	counts := make(map[string]int, len(a))
	for _, s := range a {
		counts[s]++
	}
	for _, s := range b {
		if counts[s] == 0 {
			return false
		}
		counts[s]--
	}
	return true
}
