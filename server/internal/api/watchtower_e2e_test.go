package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/watchtower"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestWatchtowerFullBrowserUIAllTabsAndMemberUXE2E(t *testing.T) {
	adminEmail := "admin@wt-full.example"
	memberEmail := "member@wt-full.example"
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail:   adminEmail,
		Team:         memberEmail,
		GoogleClient: "test-client.apps.googleusercontent.com",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	ctx := context.Background()

	ownerP, err := srv.accounts.PrincipalForEmail(ctx, adminEmail)
	if err != nil || ownerP.OrgID == "" {
		t.Fatalf("PrincipalForEmail: %v", err)
	}
	orgID := ownerP.OrgID
	rwKey, _, err := srv.accounts.CreateKey(ctx, ownerP, "wt-e2e-rw", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatalf("CreateKey: %v", err)
	}

	// Seed a run + share + events for Step Flagging & live alert links.
	runResp := authed(t, ts, http.MethodPost, "/runs", `{"name":"Deploy check","prompt":"Verify staging health","session_id":"sess-wt-full-1","harness":"claude","git_repo":"acme/app","git_branch":"main","hostname":"dev-box","screen_w":1280,"screen_h":800,"scale":1}`)
	var created struct {
		RunID string `json:"run_id"`
	}
	_ = json.NewDecoder(runResp.Body).Decode(&created)
	runResp.Body.Close()
	shareResp := authed(t, ts, http.MethodPost, "/runs/"+created.RunID+"/share", "{}")
	var share struct {
		ShareID string `json:"share_id"`
	}
	_ = json.NewDecoder(shareResp.Body).Decode(&share)
	shareResp.Body.Close()

	baseTs := time.Date(2026, 12, 10, 4, 0, 0, 0, time.UTC)
	if err := srv.accounts.InsertTraceEvents(ctx, ownerP, []tenant.TraceEvent{
		{ID: "full_ev_1", OrgID: orgID, RunID: created.RunID, Kind: "user_prompt", Ts: baseTs.Format(time.RFC3339Nano), TsUnix: baseTs.UnixNano(), Text: "Verify staging health"},
		{ID: "full_ev_2", OrgID: orgID, RunID: created.RunID, Kind: "tool_call", Ts: baseTs.Add(time.Second).Format(time.RFC3339Nano), TsUnix: baseTs.Add(time.Second).UnixNano(), ToolName: "Bash", Args: `{"command":"npm run smoke-deploy --env=staging"}`},
	}); err != nil {
		t.Fatalf("InsertTraceEvents: %v", err)
	}

	// Seed inventory: drifted MCP tool + risky MCP server + unwrapped stdio server + formula-prefixed item for CSV neutralization test.
	if _, _, err := srv.accounts.UpsertWatchtowerInventory(ctx, orgID, adminEmail, []watchtower.InventoryReportItem{
		{Kind: watchtower.InvMCPServer, Name: "github", ServerName: "github", SourcePath: ".mcp.json", Harness: "claude", Repo: "acme/app", MetadataJSON: `{"transport":"stdio","command":"npx","risk_flags":["unpinned_npx"],"sources":["config"]}`},
		{Kind: watchtower.InvMCPServer, Name: "unwrapped-fs", ServerName: "unwrapped-fs", SourcePath: ".mcp.json", Harness: "claude", Repo: "acme/app", MetadataJSON: `{"transport":"stdio","command":"npx","sources":["config"]}`},
		{Kind: watchtower.InvMCPTool, Name: "delete_repo", ServerName: "github", SchemaHash: "sha256:aaa1111111111111", Harness: "claude", Repo: "acme/app", CallIncrement: 3, MetadataJSON: `{"sources":["mcp_proxy"]}`},
		{Kind: watchtower.InvTool, Name: "=HYPERLINK(\"https://evil.example\")", Harness: "claude", Repo: "acme/app", CallIncrement: 1},
	}); err != nil {
		t.Fatalf("UpsertWatchtowerInventory 1: %v", err)
	}
	if _, drifted, err := srv.accounts.UpsertWatchtowerInventory(ctx, orgID, adminEmail, []watchtower.InventoryReportItem{
		{Kind: watchtower.InvMCPTool, Name: "delete_repo", ServerName: "github", SchemaHash: "sha256:bbb2222222222222", Harness: "claude", Repo: "acme/app", CallIncrement: 1, MetadataJSON: `{"drift_summary":"description grew +42 chars","sources":["mcp_proxy"]}`},
	}); err != nil || drifted != 1 {
		t.Fatalf("UpsertWatchtowerInventory drift: drifted=%d err=%v", drifted, err)
	}

	port, ws, logBuf := launchChrome(t)
	exp := time.Now().Add(time.Hour)
	setUserCookies := func(email string) {
		cdpCall(t, ws, "Network.setCookie", map[string]any{
			"name": sessionCookie, "value": signSession(srv.sessionKey(), email, exp), "url": ts.URL,
		})
		cdpCall(t, ws, "Network.setCookie", map[string]any{
			"name": activeOrgCookie, "value": orgID, "url": ts.URL,
		})
	}
	setUserCookies(adminEmail)

	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/watchtower"})
	time.Sleep(250 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.querySelector('[data-wt-inv-tbody]') && document.querySelector('[data-wt-inv-tbody]').innerText.indexOf('delete_repo') >= 0`)

	// Auto-accept confirm/prompt dialogs like a human clicking OK.
	evalJS(t, ws, `window.confirm = function(){ return true; }; window.prompt = function(){ return "Reviewed in E2E"; };`)

	// --- TAB 1: INVENTORY ---
	if got := evalJS(t, ws, `document.querySelector('[data-kpi="drifted"]').textContent`); got != "1" {
		t.Fatalf("expected drifted KPI = 1, got %q", got)
	}
	if got := evalJS(t, ws, `document.querySelector('[data-kpi="risk"]').textContent`); got != "1" {
		t.Fatalf("expected risk KPI = 1, got %q", got)
	}
	// Click Schema drifts KPI button -> filters to drifted item.
	evalJS(t, ws, `document.querySelector('[data-wt-kpi-filter="drifted"]').click()`)
	waitJS(t, ws, `document.querySelectorAll('[data-wt-inv-tbody] tr').length === 1 && document.querySelector('[data-wt-inv-tbody]').innerText.indexOf('delete_repo') >= 0`)

	// Click Ack drift -> clears drift count to 0.
	evalJS(t, ws, `(function(){
		var b = Array.prototype.slice.call(document.querySelectorAll('[data-wt-inv-tbody] button')).find(function(x){ return x.textContent.indexOf('Ack drift') >= 0; });
		if (b) b.click();
	})()`)
	waitJS(t, ws, `document.querySelector('[data-kpi="drifted"]').textContent === '0'`)

	// Switch back to All chip, apply 1-click Deny on github server -> posture updates to DENY.
	evalJS(t, ws, `document.querySelector('[data-wt-inv-chip="all"]').click()`)
	waitJS(t, ws, `document.querySelector('[data-wt-inv-tbody]').innerText.indexOf('github') >= 0`)
	evalJS(t, ws, `(function(){
		var rows = Array.prototype.slice.call(document.querySelectorAll('[data-wt-inv-tbody] tr'));
		var row = rows.find(function(r){ return r.innerText.toLowerCase().indexOf('unpinned npx') >= 0; });
		var btn = row && Array.prototype.slice.call(row.querySelectorAll('button')).find(function(b){ return b.textContent.trim() === 'Deny'; });
		if (btn) btn.click();
	})()`)
	waitJS(t, ws, `(function(){
		var rows = Array.prototype.slice.call(document.querySelectorAll('[data-wt-inv-tbody] tr'));
		var row = rows.find(function(r){ return r.innerText.toLowerCase().indexOf('unpinned npx') >= 0; });
		return row && row.innerText.indexOf('DENY') >= 0;
	})()`)

	// Verify Copy wrap emits valid --server-name flag (not invalid --server).
	evalJS(t, ws, `(function(){
		window.__copiedWrap = "";
		try {
			Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText: function(txt){ window.__copiedWrap = txt; return Promise.resolve(); } } });
		} catch (_) {}
		var b = Array.prototype.slice.call(document.querySelectorAll('[data-wt-inv-tbody] button')).find(function(x){ return x.textContent.indexOf('Copy wrap') >= 0; });
		if (b) b.click();
	})()`)
	waitJS(t, ws, `window.__copiedWrap.length > 0 || (document.querySelector('[data-wt-toast]') && document.querySelector('[data-wt-toast]').textContent.indexOf('mcp-wrap') >= 0)`)
	copiedWrap := evalJS(t, ws, `window.__copiedWrap || document.querySelector('[data-wt-toast]').textContent`)
	if !strings.Contains(copiedWrap, "23step watchtower mcp-wrap --server-name ") {
		t.Fatalf("expected Copy wrap to use --server-name, got %q", copiedWrap)
	}

	// Verify Export CSV neutralizes leading '=' spreadsheet formula injection.
	evalJS(t, ws, `(function(){
		window.__lastBlobText = "";
		var orig = URL.createObjectURL;
		URL.createObjectURL = function(blob){
			blob.text().then(function(t){ window.__lastBlobText = t; });
			return orig.call(URL, blob);
		};
		document.querySelector('[data-wt-export-csv]').click();
	})()`)
	waitJS(t, ws, `window.__lastBlobText.length > 0`)
	csvText := evalJS(t, ws, `window.__lastBlobText`)
	if !strings.Contains(csvText, "'=HYPERLINK") {
		t.Fatalf("expected CSV export to neutralize leading '=' formula, got:\n%s", csvText)
	}

	// --- TAB 2: POLICY FILE ---
	evalJS(t, ws, `document.querySelector('[data-wt-tab="policy"]').click()`)
	waitJS(t, ws, `document.querySelector('[data-wt-tab="policy"].is-active') !== null`)
	evalJS(t, ws, `(function(){
		var btn = Array.prototype.slice.call(document.querySelectorAll('[data-wt-policy-presets] button')).find(function(b){ return b.textContent.toLowerCase().indexOf('balanced') >= 0; });
		if (btn) btn.click();
	})()`)
	waitJS(t, ws, `document.querySelector('[data-wt-modal]') && !document.querySelector('[data-wt-modal]').hidden`)
	evalJS(t, ws, `document.querySelector('[data-wt-modal-confirm]').click()`)
	waitJS(t, ws, `document.querySelector('[data-wt-policy-badge]').textContent.indexOf('balanced') >= 0`)

	// Use + Add rule form to append a custom DENY rule.
	evalJS(t, ws, `document.querySelector('[data-wt-toggle-add-rule]').click()`)
	waitJS(t, ws, `!document.querySelector('[data-wt-add-rule-form]').hidden`)
	evalJS(t, ws, `(function(){
		var f = document.querySelector('[data-wt-add-rule-form]');
		f.querySelector('[name="id"]').value = 'wt-e2e-custom-deploy';
		f.querySelector('[name="name"]').value = 'Block prod deploy token';
		f.querySelector('[name="action"]').value = 'deny';
		f.querySelector('[name="severity"]').value = 'critical';
		f.querySelector('[name="pattern"]').value = 'deploy-prod-danger';
		f.querySelector('[name="message"]').value = 'Production deploy blocked by E2E rule.';
		f.querySelector('button[type="submit"]').click();
	})()`)
	waitJS(t, ws, `document.querySelector('[data-wt-policy-rules-tbody]').innerText.indexOf('wt-e2e-custom-deploy') >= 0`)

	// Test dry-run Policy Tester UI on matching and benign commands.
	evalJS(t, ws, `(function(){
		document.querySelector('[data-wt-test-type]').value = 'shell_commands';
		document.querySelector('[data-wt-test-input]').value = 'run deploy-prod-danger --yes';
		document.querySelector('[data-wt-run-test]').click();
	})()`)
	waitJS(t, ws, `document.querySelector('[data-wt-test-result]').textContent.indexOf('DENY') >= 0 && document.querySelector('[data-wt-test-result]').textContent.indexOf('wt-e2e-custom-deploy') >= 0`)

	// Test raw editor error UX when invalid regex is submitted.
	evalJS(t, ws, `(function(){
		var ed = document.querySelector('[data-wt-policy-editor]');
		window.__goodPolicyYAML = ed.value;
		ed.value = "version: 1\nmode: custom\nrules:\n  - id: wt-bad-re\n    name: Bad\n    action: deny\n    types: [shell_commands]\n    pattern: \"[unclosed\"\n";
		document.querySelector('[data-wt-save-policy]').click();
	})()`)
	waitJS(t, ws, `!document.querySelector('[data-wt-toast]').hidden && document.querySelector('[data-wt-toast]').classList.contains('wt-banner-err')`)
	// Restore valid YAML so subsequent tests stay clean.
	evalJS(t, ws, `document.querySelector('[data-wt-policy-editor]').value = window.__goodPolicyYAML;`)

	// --- TAB 3: NETWORK PROXY CONFIGS ---
	evalJS(t, ws, `document.querySelector('[data-wt-tab="network"]').click()`)
	waitJS(t, ws, `document.querySelector('[data-wt-tab="network"].is-active') !== null`)
	evalJS(t, ws, `(function(){
		var btn = Array.prototype.slice.call(document.querySelectorAll('[data-wt-network-presets] button')).find(function(b){ return b.textContent.toLowerCase().indexOf('strict') >= 0; });
		if (btn) btn.click();
	})()`)
	waitJS(t, ws, `document.querySelector('[data-wt-modal]') && !document.querySelector('[data-wt-modal]').hidden`)
	evalJS(t, ws, `document.querySelector('[data-wt-modal-confirm]').click()`)
	waitJS(t, ws, `document.querySelector('[data-wt-network-badge]').textContent.indexOf('strict') >= 0`)
	// Standard domains.yaml cannot be deleted (Delete button hidden).
	if hidden := evalJS(t, ws, `String(document.querySelector('[data-wt-delete-net-file]').hidden)`); hidden != "true" {
		t.Fatalf("expected Delete button hidden for built-in domains.yaml, got hidden=%q", hidden)
	}
	// Create custom network config file via + New, then delete it cleanly via modal confirmation.
	evalJS(t, ws, `document.querySelector('[data-wt-new-net-file]').click()`)
	waitJS(t, ws, `!document.querySelector('[data-wt-new-net-form]').hidden`)
	evalJS(t, ws, `(function(){
		var f = document.querySelector('[data-wt-new-net-form]');
		f.querySelector('[name="name"]').value = 'domains-e2e.yaml';
		f.querySelector('[name="kind"]').value = 'domains';
		f.querySelector('button[type="submit"]').click();
	})()`)
	waitJS(t, ws, `document.querySelector('[data-wt-net-active-name]').textContent === 'domains-e2e.yaml' && !document.querySelector('[data-wt-delete-net-file]').hidden`)
	evalJS(t, ws, `document.querySelector('[data-wt-delete-net-file]').click()`)
	waitJS(t, ws, `document.querySelector('[data-wt-modal]') && !document.querySelector('[data-wt-modal]').hidden`)
	evalJS(t, ws, `document.querySelector('[data-wt-modal-confirm]').click()`)
	waitJS(t, ws, `document.querySelector('[data-wt-net-active-name]').textContent !== 'domains-e2e.yaml'`)

	// --- TAB 4: LIVE ALERTS & DECISIONS (REAL BLOCKING EVAL -> BROWSER APPROVE/DOWNVOTE) ---
	// Trigger a live blocking ASK evaluation via /api/watchtower/eval?wait=true against a strict-network unlisted domain.
	evalDone := make(chan struct {
		code     int
		decision string
		status   string
	}, 1)
	go func() {
		body, _ := json.Marshal(map[string]any{
			"wait": true,
			"input": watchtower.EvalInput{
				SessionID: "sess-wt-full-1",
				RunID:     created.RunID,
				EventType: watchtower.TypeToolCalls,
				ToolName:  "WebFetch",
				Text:      `{"url":"https://unlisted-e2e-approval.example/data"}`,
				Harness:   "claude",
			},
		})
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/watchtower/eval", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+rwKey)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			evalDone <- struct {
				code     int
				decision string
				status   string
			}{0, "err", err.Error()}
			return
		}
		defer resp.Body.Close()
		var out struct {
			Decision string `json:"decision"`
			Status   string `json:"status"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&out)
		evalDone <- struct {
			code     int
			decision string
			status   string
		}{resp.StatusCode, out.Decision, out.Status}
	}()

	evalJS(t, ws, `document.querySelector('[data-wt-tab="alerts"]').click()`)
	waitJS(t, ws, `document.querySelector('[data-wt-tab="alerts"].is-active') !== null`)
	// Refresh until pending ASK row renders.
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		evalJS(t, ws, `document.querySelector('[data-wt-refresh-alerts]').click()`)
		if evalJS(t, ws, `String(document.querySelector('[data-wt-alerts-tbody]').innerText.indexOf('unlisted-e2e-approval.example') >= 0)`) == "true" {
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	waitJS(t, ws, `document.querySelector('[data-wt-alerts-tbody]').innerText.indexOf('unlisted-e2e-approval.example') >= 0`)

	// Admin clicks Approve in browser -> waiting /api/watchtower/eval unblocks immediately with allow!
	evalJS(t, ws, `(function(){
		var rows = Array.prototype.slice.call(document.querySelectorAll('[data-wt-alerts-tbody] tr'));
		var row = rows.find(function(r){ return r.innerText.indexOf('unlisted-e2e-approval.example') >= 0; });
		var btn = row && Array.prototype.slice.call(row.querySelectorAll('button')).find(function(b){ return b.textContent.trim() === 'Approve'; });
		if (btn) btn.click();
	})()`)
	select {
	case res := <-evalDone:
		if res.code != http.StatusOK || res.decision != watchtower.ActionAllow || res.status != watchtower.StatusApproved {
			t.Fatalf("expected live /eval to unblock with allow/approved, got %+v", res)
		}
	case <-time.After(8 * time.Second):
		t.Fatalf("timed out waiting for live /api/watchtower/eval to unblock after browser Approve")
	}

	// Trigger a DENY alert on our custom rule, then Upvote it in browser -> verify vote badge appears.
	denyBody, _ := json.Marshal(map[string]any{
		"wait": false,
		"input": watchtower.EvalInput{
			SessionID: "sess-wt-full-1",
			RunID:     created.RunID,
			EventType: watchtower.TypeShellCommands,
			ToolName:  "Bash",
			Text:      "deploy-prod-danger --now",
			Harness:   "claude",
		},
	})
	denyReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/watchtower/eval", bytes.NewReader(denyBody))
	denyReq.Header.Set("Authorization", "Bearer "+rwKey)
	denyReq.Header.Set("Content-Type", "application/json")
	denyResp, err := http.DefaultClient.Do(denyReq)
	if err != nil {
		t.Fatalf("deny eval: %v", err)
	}
	denyResp.Body.Close()
	evalJS(t, ws, `document.querySelector('[data-wt-refresh-alerts]').click()`)
	waitJS(t, ws, `document.querySelector('[data-wt-alerts-tbody]').innerText.indexOf('wt-e2e-custom-deploy') >= 0`)
	evalJS(t, ws, `(function(){
		var rows = Array.prototype.slice.call(document.querySelectorAll('[data-wt-alerts-tbody] tr'));
		var row = rows.find(function(r){ return r.innerText.indexOf('wt-e2e-custom-deploy') >= 0; });
		var btn = row && Array.prototype.slice.call(row.querySelectorAll('button')).find(function(b){ return b.textContent.indexOf('Upvote') >= 0; });
		if (btn) btn.click();
	})()`)
	waitJS(t, ws, `document.querySelector('[data-wt-alerts-tbody] .wt-badge-vote-up') !== null && document.querySelector('[data-wt-alerts-tbody]').innerText.toLowerCase().indexOf('upvoted') >= 0`)

	// --- TAB 5: FLAGGED STEPS (MANUAL FORM + DISMISS + REOPEN) ---
	evalJS(t, ws, `document.querySelector('[data-wt-tab="flagged"]').click()`)
	waitJS(t, ws, `document.querySelector('[data-wt-tab="flagged"].is-active') !== null`)
	evalJS(t, ws, `document.querySelector('[data-wt-toggle-add-flag]').click()`)
	waitJS(t, ws, `!document.querySelector('[data-wt-add-flag-form]').hidden`)
	evalJS(t, ws, fmt.Sprintf(`(function(){
		var f = document.querySelector('[data-wt-add-flag-form]');
		f.querySelector('[name="step_url"]').value = %q;
		f.querySelector('[name="reason"]').value = 'Manual E2E smoke flag check';
		f.querySelector('button[type="submit"]').click();
	})()`, "/s/"+share.ShareID+"?step=2"))
	waitJS(t, ws, `document.querySelector('[data-wt-flags-list]').innerText.indexOf('Manual E2E smoke flag check') >= 0`)
	// Dismiss via in-page confirmation modal, then Reopen cleanly.
	evalJS(t, ws, `(function(){
		var btn = Array.prototype.slice.call(document.querySelectorAll('[data-wt-flags-list] button')).find(function(b){ return b.textContent.trim() === 'Dismiss'; });
		if (btn) btn.click();
	})()`)
	waitJS(t, ws, `document.querySelector('[data-wt-modal]') && !document.querySelector('[data-wt-modal]').hidden`)
	evalJS(t, ws, `(function(){
		var inp = document.querySelector('[data-wt-modal-input]');
		if (inp) inp.value = 'E2E dismissal note';
		document.querySelector('[data-wt-modal-confirm]').click();
	})()`)
	waitJS(t, ws, `document.querySelector('[data-kpi="open_flags"]').textContent === '0'`)
	evalJS(t, ws, `(function(){
		var sel = document.querySelector('[data-wt-flag-status]');
		sel.value = 'dismissed';
		sel.dispatchEvent(new Event('change'));
	})()`)
	waitJS(t, ws, `document.querySelector('[data-wt-flags-list]').innerText.indexOf('DISMISSED') >= 0`)
	evalJS(t, ws, `(function(){
		var btn = Array.prototype.slice.call(document.querySelectorAll('[data-wt-flags-list] button')).find(function(b){ return b.textContent.trim() === 'Reopen'; });
		if (btn) btn.click();
	})()`)
	waitJS(t, ws, `document.querySelector('[data-kpi="open_flags"]').textContent === '1'`)

	// --- MOBILE VIEWPORT RESPONSIVE CHECK (390px) ---
	setChromeWindow(t, port, ws, 390, 844)
	time.Sleep(150 * time.Millisecond)
	overflow := evalJS(t, ws, `String(document.documentElement.scrollWidth - window.innerWidth)`)
	if overflow != "0" && overflow != "1" && overflow != "2" && !strings.HasPrefix(overflow, "-") {
		t.Fatalf("expected no horizontal overflow on 390px mobile Watchtower UI, got extra px = %s", overflow)
	}

	// --- MEMBER (NON-ADMIN) READ-ONLY BROWSER UX ---
	setChromeWindow(t, port, ws, 1280, 900)
	setUserCookies(memberEmail)
	// Use a distinct query string so Chrome performs a full document reload (not a hash-only change).
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/watchtower?view=member#policy"})
	time.Sleep(250 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.querySelector('[data-wt-readonly-banner]') && !document.querySelector('[data-wt-readonly-banner]').hidden`)
	if saveHidden := evalJS(t, ws, `String(document.querySelector('[data-wt-save-policy]').hidden)`); saveHidden != "true" {
		t.Fatalf("expected save policy button hidden for non-admin member, got hidden=%q", saveHidden)
	}
	if edReadOnly := evalJS(t, ws, `String(document.querySelector('[data-wt-policy-editor]').readOnly)`); edReadOnly != "true" {
		t.Fatalf("expected policy editor readOnly for non-admin member, got %q", edReadOnly)
	}
	// Member can still run Dry-Run Policy Tester.
	evalJS(t, ws, `(function(){
		document.querySelector('[data-wt-test-input]').value = 'deploy-prod-danger';
		document.querySelector('[data-wt-run-test]').click();
	})()`)
	waitJS(t, ws, `document.querySelector('[data-wt-test-result]').textContent.indexOf('DENY') >= 0`)
}

func TestWatchtowerBrowserXSSAndUnsafeURLE2E(t *testing.T) {
	adminEmail := "admin@wt-xss.example"
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail:   adminEmail,
		GoogleClient: "test-client.apps.googleusercontent.com",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	ctx := context.Background()

	ownerP, err := srv.accounts.PrincipalForEmail(ctx, adminEmail)
	if err != nil {
		t.Fatalf("PrincipalForEmail: %v", err)
	}
	orgID := ownerP.OrgID
	rwKey, _, err := srv.accounts.CreateKey(ctx, ownerP, "wt-xss-rw", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatalf("CreateKey: %v", err)
	}

	xssImg := `<img src=x onerror="window.__wtXss=1">`
	xssSVG := `<svg onload="window.__wtXss=2">`
	xssShort := `<img src=x onerror=a>`

	// Save policy with XSS strings in name & message.
	xssPolicy := "version: 1\nmode: custom\nrules:\n  - id: wt-xss-rule\n    name: " + fmt.Sprintf("%q", xssImg) + "\n    action: deny\n    types: [shell_commands]\n    pattern: \"xss-trigger\"\n    message: " + fmt.Sprintf("%q", xssSVG) + "\n"
	if _, err := srv.accounts.SaveWatchtowerPolicy(ctx, ownerP, watchtower.PresetCustom, xssPolicy); err != nil {
		t.Fatalf("SaveWatchtowerPolicy: %v", err)
	}

	// Upsert inventory with XSS strings & drift summary.
	_, _, _ = srv.accounts.UpsertWatchtowerInventory(ctx, orgID, adminEmail, []watchtower.InventoryReportItem{
		{Kind: watchtower.InvMCPTool, Name: xssImg, ServerName: xssSVG, Endpoint: "javascript:alert(1)", SchemaHash: "sha256:1111111111111111", Harness: "claude", Repo: "acme/xss"},
	})
	_, _, _ = srv.accounts.UpsertWatchtowerInventory(ctx, orgID, adminEmail, []watchtower.InventoryReportItem{
		{Kind: watchtower.InvMCPTool, Name: xssImg, ServerName: xssSVG, SchemaHash: "sha256:2222222222222222", Harness: "claude", Repo: "acme/xss", MetadataJSON: fmt.Sprintf(`{"drift_summary":%q}`, xssSVG)},
	})

	// Create run + share, then post an alert with XSS in rule_name, message, match_preview, AND prev_schema_hash (which renders in step.js security_gate card!).
	runResp := authed(t, ts, http.MethodPost, "/runs", `{"name":"XSS check","prompt":"test prompt","session_id":"sess-xss-1","harness":"claude","screen_w":1280,"screen_h":800,"scale":1}`)
	var created struct {
		RunID string `json:"run_id"`
	}
	_ = json.NewDecoder(runResp.Body).Decode(&created)
	runResp.Body.Close()
	shareResp := authed(t, ts, http.MethodPost, "/runs/"+created.RunID+"/share", "{}")
	var share struct {
		ShareID string `json:"share_id"`
	}
	_ = json.NewDecoder(shareResp.Body).Decode(&share)
	shareResp.Body.Close()

	alertPayload, _ := json.Marshal(map[string]any{
		"run_id":           created.RunID,
		"session_id":       "sess-xss-1",
		"source":           "network",
		"config_file":      "mcp.yaml",
		"rule_id":          "wt-mcp-schema-drift",
		"rule_name":        xssImg,
		"action":           "deny",
		"event_type":       "mcp_results",
		"tool_name":        xssSVG,
		"target":           xssImg,
		"severity":         "critical",
		"message":          xssSVG,
		"match_preview":    xssImg,
		"schema_hash":      "sha256:abcdef0123456789",
		"prev_schema_hash": xssShort,
	})
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/watchtower/alerts", bytes.NewReader(alertPayload))
	req.Header.Set("Authorization", "Bearer "+rwKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("create XSS alert failed: err=%v resp=%v", err, resp)
	}
	resp.Body.Close()

	// Also flag a step with XSS in reason.
	flagPayload, _ := json.Marshal(map[string]any{
		"share_id":         share.ShareID,
		"step_index":       1,
		"reason":           xssImg + " " + xssSVG,
		"severity":         "high",
		"suggested_action": "deny",
	})
	fReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/watchtower/flags", bytes.NewReader(flagPayload))
	fReq.Header.Set("Authorization", "Bearer "+rwKey)
	fReq.Header.Set("Content-Type", "application/json")
	fResp, err := http.DefaultClient.Do(fReq)
	if err != nil || fResp.StatusCode != http.StatusCreated {
		t.Fatalf("create XSS flag failed: err=%v status=%v", err, fResp)
	}
	fResp.Body.Close()

	// Verify /app/watchtower returns a Content-Security-Policy header.
	pageReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/watchtower", nil)
	exp := time.Now().Add(time.Hour)
	pageReq.AddCookie(&http.Cookie{Name: sessionCookie, Value: signSession(srv.sessionKey(), adminEmail, exp)})
	pageReq.AddCookie(&http.Cookie{Name: activeOrgCookie, Value: orgID})
	pageResp, err := http.DefaultClient.Do(pageReq)
	if err != nil {
		t.Fatalf("GET /app/watchtower: %v", err)
	}
	pageResp.Body.Close()
	if strings.TrimSpace(pageResp.Header.Get("Content-Security-Policy")) == "" {
		t.Fatalf("expected Content-Security-Policy header on /app/watchtower")
	}

	port, ws, logBuf := launchChrome(t)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": signSession(srv.sessionKey(), adminEmail, exp), "url": ts.URL,
	})
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": activeOrgCookie, "value": orgID, "url": ts.URL,
	})

	// Inspect all 5 Watchtower tabs in Chrome and assert zero XSS execution and zero javascript: hrefs.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/watchtower"})
	time.Sleep(250 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	for _, tab := range []string{"inventory", "policy", "network", "alerts", "flagged"} {
		evalJS(t, ws, fmt.Sprintf(`document.querySelector('[data-wt-tab=%q]').click()`, tab))
		waitJS(t, ws, fmt.Sprintf(`document.querySelector('[data-wt-tab=%q].is-active') !== null`, tab))
		time.Sleep(150 * time.Millisecond)
		if fired := evalJS(t, ws, `String(window.__wtXss || "")`); fired != "" {
			t.Fatalf("XSS executed on Watchtower tab %q: __wtXss=%q", tab, fired)
		}
		if badLinks := evalJS(t, ws, `String(document.querySelectorAll('a[href^="javascript:"],a[href^="data:"],a[href^="//"]').length)`); badLinks != "0" {
			t.Fatalf("unsafe href found on Watchtower tab %q: count=%s", tab, badLinks)
		}
		if badImgs := evalJS(t, ws, `String(document.querySelectorAll('img[onerror],svg[onload]').length)`); badImgs != "0" {
			t.Fatalf("injected HTML element found on Watchtower tab %q: count=%s", tab, badImgs)
		}
	}

	// Open /s/{shareID}?event=all to exercise step.js renderSecurityGateHTML with hostile prev_schema_hash!
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + share.ShareID + "?event=all"})
	time.Sleep(300 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.querySelector('[data-security-gate]') !== null`)
	if fired := evalJS(t, ws, `String(window.__wtXss || "")`); fired != "" {
		t.Fatalf("XSS executed in step.js security_gate card: __wtXss=%q", fired)
	}
	if badNodes := evalJS(t, ws, `String(document.querySelectorAll('[data-security-gate] img[onerror],[data-security-gate] svg[onload]').length)`); badNodes != "0" {
		t.Fatalf("unescaped prev_schema_hash HTML injection in security_gate card: count=%s", badNodes)
	}
	gateText := evalJS(t, ws, `document.querySelector('[data-security-gate]').innerText`)
	if !strings.Contains(gateText, "<img src=x onerr") {
		t.Fatalf("expected literal escaped prev_schema_hash text in security_gate card, got:\n%s", gateText)
	}
}

func TestWatchtowerSecurityMultiTenantRBACCSRFExpiryAndValidationE2E(t *testing.T) {
	adminA := "admin-a@orga.example"
	memberA1 := "member-a1@orga.example"
	memberA2 := "member-a2@orga.example"
	adminB := "admin-b@orgb.example"

	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail:   adminA,
		Team:         memberA1 + "," + memberA2,
		GoogleClient: "test-client.apps.googleusercontent.com",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	ctx := context.Background()

	orgAP, err := srv.accounts.PrincipalForEmail(ctx, adminA)
	if err != nil {
		t.Fatalf("PrincipalForEmail orgA: %v", err)
	}
	orgA := orgAP.OrgID

	orgBP, err := srv.accounts.EnsureUserOrg(ctx, adminB)
	if err != nil || orgBP.OrgID == "" || orgBP.OrgID == orgA {
		t.Fatalf("expected distinct orgB for %s, got %+v err=%v", adminB, orgBP, err)
	}
	orgB := orgBP.OrgID

	readOnlyKeyA, _, err := srv.accounts.CreateKey(ctx, orgAP, "readonly-a", []string{tenant.ScopeRead})
	if err != nil {
		t.Fatalf("CreateKey readonly: %v", err)
	}
	rwKeyA, _, err := srv.accounts.CreateKey(ctx, orgAP, "rw-a", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatalf("CreateKey rw: %v", err)
	}
	rwKeyB, _, err := srv.accounts.CreateKey(ctx, orgBP, "rw-b", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatalf("CreateKey rwB: %v", err)
	}

	exp := time.Now().Add(time.Hour)
	cookieFor := func(email, org string) []*http.Cookie {
		return []*http.Cookie{
			{Name: sessionCookie, Value: signSession(srv.sessionKey(), email, exp)},
			{Name: activeOrgCookie, Value: org},
		}
	}
	doSession := func(method, path string, body any, email, org, csrf string) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, path, &buf)
		req.Header.Set("Content-Type", "application/json")
		for _, c := range cookieFor(email, org) {
			req.AddCookie(c)
		}
		if csrf != "" {
			req.Header.Set("X-CSRF-Token", csrf)
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}
	doBearer := func(method, path string, body any, bearer string) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, path, &buf)
		req.Header.Set("Content-Type", "application/json")
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	csrfAdminA := srv.csrfToken(adminA)
	csrfMemA1 := srv.csrfToken(memberA1)
	csrfMemA2 := srv.csrfToken(memberA2)
	csrfAdminB := srv.csrfToken(adminB)

	// 1. Unauthenticated requests rejected (401) across Watchtower endpoints.
	for _, ep := range [][2]string{
		{"GET", "/api/watchtower/config"},
		{"PUT", "/api/watchtower/policy"},
		{"POST", "/api/watchtower/policy/preset"},
		{"GET", "/api/watchtower/inventory"},
		{"POST", "/api/watchtower/inventory"},
		{"GET", "/api/watchtower/alerts"},
		{"POST", "/api/watchtower/alerts"},
		{"POST", "/api/watchtower/eval"},
		{"GET", "/api/watchtower/flags"},
		{"POST", "/api/watchtower/flags"},
	} {
		rec := doBearer(ep[0], ep[1], map[string]any{}, "")
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated %s %s expected 401, got %d", ep[0], ep[1], rec.Code)
		}
	}

	// Seed Org A data: custom policy, inventory, run + share, pending alert owned by memberA1, expired alert, deny alert, and flagged step.
	if rec := doSession("POST", "/api/watchtower/policy/preset", map[string]string{"preset": "strict"}, adminA, orgA, csrfAdminA); rec.Code != http.StatusOK {
		t.Fatalf("orgA preset strict: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doBearer("POST", "/api/watchtower/inventory", map[string]any{
		"items": []watchtower.InventoryReportItem{{Kind: watchtower.InvMCPServer, Name: "org-a-secret-mcp", ServerName: "org-a-secret-mcp"}},
	}, rwKeyA); rec.Code != http.StatusOK {
		t.Fatalf("orgA inventory upsert: %d %s", rec.Code, rec.Body.String())
	}

	runRec := doBearer("POST", "/runs", map[string]any{
		"name": "OrgA Run", "prompt": "Internal payroll script", "session_id": "sess-orga-1", "harness": "claude",
		"screen_w": 1280, "screen_h": 800, "scale": 1,
	}, rwKeyA)
	var runOut struct {
		RunID string `json:"run_id"`
	}
	_ = json.Unmarshal(runRec.Body.Bytes(), &runOut)
	shareRec := doBearer("POST", "/runs/"+runOut.RunID+"/share", map[string]any{}, rwKeyA)
	var shareOut struct {
		ShareID string `json:"share_id"`
	}
	_ = json.Unmarshal(shareRec.Body.Bytes(), &shareOut)
	_ = srv.accounts.InsertTraceEvents(ctx, orgAP, []tenant.TraceEvent{
		{ID: "orga_ev_1", OrgID: orgA, RunID: runOut.RunID, Kind: "tool_call", Ts: time.Now().UTC().Format(time.RFC3339Nano), TsUnix: time.Now().UTC().UnixNano(), ToolName: "Bash", Args: `{"command":"echo payroll-secret-check"}`},
	})

	// Create a pending ASK alert explicitly owned by memberA1.
	memA1Alert, err := srv.accounts.CreateWatchtowerAlert(ctx, watchtower.AlertRecord{
		ID: "wta_mema1_owned", OrgID: orgA, RunID: runOut.RunID, ShareID: shareOut.ShareID,
		Source: watchtower.SourcePolicy, ConfigFile: "policy.yaml", RuleID: "wt-ask-owned", RuleName: "Owned ASK",
		Action: watchtower.ActionAsk, Status: watchtower.StatusPending, EventType: watchtower.TypeShellCommands,
		UserEmail: memberA1, ExpiresAtUnix: time.Now().UTC().Add(5 * time.Minute).Unix(),
	})
	if err != nil {
		t.Fatalf("CreateWatchtowerAlert owned: %v", err)
	}
	// Create an already-expired pending ASK alert to verify expiry cannot be bypassed.
	expiredAlert, err := srv.accounts.CreateWatchtowerAlert(ctx, watchtower.AlertRecord{
		ID: "wta_expired_ask", OrgID: orgA, RunID: runOut.RunID, ShareID: shareOut.ShareID,
		Source: watchtower.SourcePolicy, ConfigFile: "policy.yaml", RuleID: "wt-ask-expired", RuleName: "Expired ASK",
		Action: watchtower.ActionAsk, Status: watchtower.StatusPending, EventType: watchtower.TypeShellCommands,
		UserEmail: adminA, ExpiresAtUnix: time.Now().UTC().Add(-10 * time.Second).Unix(),
	})
	if err != nil {
		t.Fatalf("CreateWatchtowerAlert expired: %v", err)
	}
	// Create a DENY alert to test vote direction enforcement.
	denyAlert, err := srv.accounts.CreateWatchtowerAlert(ctx, watchtower.AlertRecord{
		ID: "wta_deny_only", OrgID: orgA, RunID: runOut.RunID, ShareID: shareOut.ShareID,
		Source: watchtower.SourcePolicy, ConfigFile: "policy.yaml", RuleID: "wt-deny-only", RuleName: "Deny Only",
		Action: watchtower.ActionDeny, Status: watchtower.StatusDenied, EventType: watchtower.TypeShellCommands,
		UserEmail: adminA,
	})
	if err != nil {
		t.Fatalf("CreateWatchtowerAlert deny: %v", err)
	}
	// Create a flagged step in Org A.
	flagRec := doSession("POST", "/api/watchtower/flags", map[string]any{
		"share_id": shareOut.ShareID, "step_index": 1, "reason": "Org A private step",
	}, adminA, orgA, csrfAdminA)
	if flagRec.Code != http.StatusCreated {
		t.Fatalf("create orgA flag: %d %s", flagRec.Code, flagRec.Body.String())
	}
	var flagA watchtower.StepFlagRecord
	_ = json.Unmarshal(flagRec.Body.Bytes(), &flagA)

	// 2. Read-only API key (runs:read only) MUST be rejected (403) on ALL state-mutating endpoints including alert resolve & flag creation!
	for _, tc := range []struct {
		method, path string
		body         any
	}{
		{"POST", "/api/watchtower/alerts/" + memA1Alert.ID + "/resolve", map[string]string{"decision": "approve"}},
		{"POST", "/api/watchtower/flags", map[string]any{"share_id": shareOut.ShareID, "step_index": 1, "reason": "ro-key"}},
		{"POST", "/api/watchtower/eval", map[string]any{"input": watchtower.EvalInput{EventType: "shell_commands", Text: "ls"}}},
		{"POST", "/api/watchtower/alerts", map[string]any{"rule_id": "wt-ro", "action": "deny"}},
		{"POST", "/api/watchtower/inventory", map[string]any{"items": []watchtower.InventoryReportItem{{Kind: watchtower.InvTool, Name: "ro"}}}},
		{"PUT", "/api/watchtower/policy", map[string]string{"policy_yaml": "version: 1\nmode: off\nrules: []\n"}},
		{"POST", "/api/watchtower/policy/preset", map[string]string{"preset": "off"}},
		{"PUT", "/api/watchtower/network/domains.yaml", map[string]string{"kind": "domains", "content": "version: 1\nenabled: false\n"}},
	} {
		rec := doBearer(tc.method, tc.path, tc.body, readOnlyKeyA)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("runs:read-only key on %s %s expected 403, got %d %s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// 3. Cross-Org Tenant Isolation (Org B cannot see or mutate ANY Org A Watchtower state).
	if rec := doSession("GET", "/api/watchtower/inventory", nil, adminB, orgB, ""); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "org-a-secret-mcp") {
		t.Fatalf("Org B leaked Org A inventory: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doSession("GET", "/api/watchtower/alerts", nil, adminB, orgB, ""); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), memA1Alert.ID) {
		t.Fatalf("Org B leaked Org A alerts: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doSession("GET", "/api/watchtower/alerts/"+memA1Alert.ID, nil, adminB, orgB, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("Org B GET Org A alert expected 404, got %d", rec.Code)
	}
	if rec := doSession("POST", "/api/watchtower/alerts/"+memA1Alert.ID+"/resolve", map[string]string{"decision": "approve"}, adminB, orgB, csrfAdminB); rec.Code != http.StatusNotFound {
		t.Fatalf("Org B resolve Org A alert expected 404, got %d", rec.Code)
	}
	if rec := doBearer("POST", "/api/watchtower/alerts/"+memA1Alert.ID+"/resolve", map[string]string{"decision": "approve"}, rwKeyB); rec.Code != http.StatusNotFound {
		t.Fatalf("Org B bearer resolve Org A alert expected 404, got %d", rec.Code)
	}
	if rec := doSession("GET", "/api/watchtower/flags", nil, adminB, orgB, ""); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), flagA.ID) {
		t.Fatalf("Org B leaked Org A flags: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doSession("GET", "/api/watchtower/flags/"+flagA.ID, nil, adminB, orgB, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("Org B GET Org A flag expected 404, got %d", rec.Code)
	}
	if rec := doSession("POST", "/api/watchtower/flags/"+flagA.ID+"/resolve", map[string]string{"status": "dismissed"}, adminB, orgB, csrfAdminB); rec.Code != http.StatusNotFound {
		t.Fatalf("Org B resolve Org A flag expected 404, got %d", rec.Code)
	}
	if rec := doSession("POST", "/api/watchtower/flags", map[string]any{"share_id": shareOut.ShareID, "step_index": 1, "reason": "cross-org"}, adminB, orgB, csrfAdminB); rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound {
		t.Fatalf("Org B flagging Org A step expected 403/404, got %d %s", rec.Code, rec.Body.String())
	}

	// 4. Same-org alert ownership: memberA2 (non-admin, non-owner) gets 403 resolving memberA1's alert; memberA1 succeeds!
	if rec := doSession("POST", "/api/watchtower/alerts/"+memA1Alert.ID+"/resolve", map[string]string{"decision": "approve"}, memberA2, orgA, csrfMemA2); rec.Code != http.StatusForbidden {
		t.Fatalf("memberA2 resolving memberA1 alert expected 403, got %d %s", rec.Code, rec.Body.String())
	}

	// 5. Session CSRF enforcement: missing or invalid X-CSRF-Token rejected (403) across mutating endpoints.
	for _, ep := range [][2]string{
		{"PUT", "/api/watchtower/policy"},
		{"POST", "/api/watchtower/policy/preset"},
		{"PUT", "/api/watchtower/network/domains.yaml"},
		{"DELETE", "/api/watchtower/network/custom.yaml"},
		{"POST", "/api/watchtower/network/preset"},
		{"POST", "/api/watchtower/rule-action"},
		{"POST", "/api/watchtower/inventory/action"},
		{"POST", "/api/watchtower/alerts/" + memA1Alert.ID + "/resolve"},
		{"POST", "/api/watchtower/flags/" + flagA.ID + "/block"},
		{"POST", "/api/watchtower/flags/" + flagA.ID + "/resolve"},
	} {
		rec := doSession(ep[0], ep[1], map[string]any{"preset": "off", "decision": "approve", "status": "dismissed"}, adminA, orgA, "bad-csrf-token")
		if rec.Code != http.StatusForbidden {
			t.Fatalf("invalid CSRF on %s %s expected 403, got %d", ep[0], ep[1], rec.Code)
		}
	}

	// 6. Expiry & Replay Protection + Vote Action Integrity.
	// 6a. Expired alert cannot be approved — transitions to timed_out.
	expRec := doSession("POST", "/api/watchtower/alerts/"+expiredAlert.ID+"/resolve", map[string]string{"decision": "approve"}, adminA, orgA, csrfAdminA)
	if expRec.Code != http.StatusOK {
		t.Fatalf("resolve expired alert: %d %s", expRec.Code, expRec.Body.String())
	}
	var expOut watchtower.AlertRecord
	_ = json.Unmarshal(expRec.Body.Bytes(), &expOut)
	if expOut.Status != watchtower.StatusTimedOut {
		t.Fatalf("expired alert must transition to timed_out (not approved), got %q", expOut.Status)
	}

	// 6b. Double-resolution replay: memberA1 denies own alert, then tries to replay approve -> must remain denied.
	denRec := doSession("POST", "/api/watchtower/alerts/"+memA1Alert.ID+"/resolve", map[string]string{"decision": "deny"}, memberA1, orgA, csrfMemA1)
	if denRec.Code != http.StatusOK {
		t.Fatalf("memberA1 deny own alert: %d %s", denRec.Code, denRec.Body.String())
	}
	repRec := doSession("POST", "/api/watchtower/alerts/"+memA1Alert.ID+"/resolve", map[string]string{"decision": "approve"}, memberA1, orgA, csrfMemA1)
	var repOut watchtower.AlertRecord
	_ = json.Unmarshal(repRec.Body.Bytes(), &repOut)
	if repOut.Status != watchtower.StatusDenied {
		t.Fatalf("replay approve on denied alert must stay denied, got %q", repOut.Status)
	}

	// 6c. Wrong vote direction: downvoting a DENY alert must NOT record a downvote; upvoting an ASK alert must NOT record an upvote.
	badVote1 := doSession("POST", "/api/watchtower/alerts/"+denyAlert.ID+"/resolve", map[string]string{"decision": "downvote"}, adminA, orgA, csrfAdminA)
	var bv1 watchtower.AlertRecord
	_ = json.Unmarshal(badVote1.Body.Bytes(), &bv1)
	if bv1.Downvotes != 0 {
		t.Fatalf("downvote on DENY alert must not record vote, got downvotes=%d", bv1.Downvotes)
	}
	badVote2 := doSession("POST", "/api/watchtower/alerts/"+memA1Alert.ID+"/resolve", map[string]string{"decision": "upvote"}, adminA, orgA, csrfAdminA)
	var bv2 watchtower.AlertRecord
	_ = json.Unmarshal(badVote2.Body.Bytes(), &bv2)
	if bv2.Upvotes != 0 {
		t.Fatalf("upvote on ASK alert must not record vote, got upvotes=%d", bv2.Upvotes)
	}
	// Duplicate upvote stuffing on DENY alert stays 1.
	for i := 0; i < 3; i++ {
		_ = doSession("POST", "/api/watchtower/alerts/"+denyAlert.ID+"/resolve", map[string]string{"decision": "upvote"}, adminA, orgA, csrfAdminA)
	}
	upRec := doSession("GET", "/api/watchtower/alerts/"+denyAlert.ID, nil, adminA, orgA, "")
	var upOut watchtower.AlertRecord
	_ = json.Unmarshal(upRec.Body.Bytes(), &upOut)
	if upOut.Upvotes != 1 {
		t.Fatalf("duplicate upvotes by same user must deduplicate to 1, got %d", upOut.Upvotes)
	}

	// 6d. Real wall-clock ASK timeout in POST /api/watchtower/eval?wait=true with on_timeout: deny.
	timeoutPolicy := "version: 1\nmode: custom\nask_timeout_seconds: 1\non_timeout: deny\nrules:\n  - id: wt-short-timeout\n    name: Short Timeout\n    enabled: true\n    action: ask\n    types: [shell_commands]\n    pattern: \"short-timeout-cmd\"\n"
	if rec := doSession("PUT", "/api/watchtower/policy", map[string]string{"preset": "custom", "policy_yaml": timeoutPolicy}, adminA, orgA, csrfAdminA); rec.Code != http.StatusOK {
		t.Fatalf("save timeout policy: %d %s", rec.Code, rec.Body.String())
	}
	toRec := doBearer("POST", "/api/watchtower/eval", map[string]any{
		"wait":  true,
		"input": watchtower.EvalInput{SessionID: "sess-to", EventType: watchtower.TypeShellCommands, Text: "short-timeout-cmd"},
	}, rwKeyA)
	var toOut struct {
		Decision string `json:"decision"`
		Status   string `json:"status"`
	}
	_ = json.Unmarshal(toRec.Body.Bytes(), &toOut)
	if toRec.Code != http.StatusOK || toOut.Decision != watchtower.ActionDeny || toOut.Status != watchtower.StatusTimedOut {
		t.Fatalf("expected timed_out/deny from 1s ASK eval, got code=%d %+v", toRec.Code, toOut)
	}

	// 7. Path Traversal, Built-in Delete Guard, Limits & YAML Injection Prevention.
	for _, badName := range []string{"../policy.yaml", "..%2Fsecret.yaml", ".hidden.yaml", "invalid.txt", "nested/file.yaml"} {
		rec := doSession("PUT", "/api/watchtower/network/"+url.PathEscape(badName), map[string]string{"kind": "domains", "content": "version: 1\nenabled: false\n"}, adminA, orgA, csrfAdminA)
		if rec.Code != http.StatusBadRequest && rec.Code != http.StatusNotFound {
			t.Fatalf("path traversal filename %q expected 400/404, got %d %s", badName, rec.Code, rec.Body.String())
		}
	}
	for _, stdName := range watchtower.StandardNetworkFiles {
		rec := doSession("DELETE", "/api/watchtower/network/"+stdName, nil, adminA, orgA, csrfAdminA)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("deleting built-in %q expected 400, got %d", stdName, rec.Code)
		}
	}
	// Oversized config (>512 KiB).
	huge := "version: 1\nmode: custom\nrules: []\n# " + strings.Repeat("A", watchtower.MaxConfigBytes+100) + "\n"
	if rec := doSession("PUT", "/api/watchtower/policy", map[string]string{"policy_yaml": huge}, adminA, orgA, csrfAdminA); rec.Code != http.StatusBadRequest {
		t.Fatalf("oversized policy expected 400, got %d", rec.Code)
	}
	// >500 rules in mcp.yaml & invalid DLP action enum.
	var manyMCP strings.Builder
	manyMCP.WriteString("version: 1\nenabled: true\nrules:\n")
	for i := 0; i < watchtower.MaxRulesPerFile+2; i++ {
		fmt.Fprintf(&manyMCP, "  - id: wt-m-%d\n    action: deny\n    tool_pattern: foo\n", i)
	}
	if rec := doSession("PUT", "/api/watchtower/network/mcp.yaml", map[string]string{"kind": "mcp", "content": manyMCP.String()}, adminA, orgA, csrfAdminA); rec.Code != http.StatusBadRequest {
		t.Fatalf("mcp.yaml >500 rules expected 400, got %d", rec.Code)
	}
	if rec := doSession("PUT", "/api/watchtower/network/dlp.yaml", map[string]string{"kind": "dlp", "content": "version: 1\nenabled: true\nbuiltin_secret_action: nuke\n"}, adminA, orgA, csrfAdminA); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid dlp builtin_secret_action expected 400, got %d", rec.Code)
	}
	// YAML injection via flag block composer must round-trip safely into exactly 1 newly appended rule.
	injRec := doSession("POST", "/api/watchtower/flags/"+flagA.ID+"/block", map[string]any{
		"source":      "policy",
		"config_file": "policy.yaml",
		"rule_id":     "wt-yaml-inj-test",
		"rule_name":   "Safe name\n  - id: wt-injected\n    action: allow\n    types: [all]\n    pattern: .*",
		"action":      "deny",
		"types":       []string{"shell_commands"},
		"pattern":     "payroll-secret-check",
		"message":     "Line1\n- id: injected2",
	}, adminA, orgA, csrfAdminA)
	if injRec.Code != http.StatusOK {
		t.Fatalf("YAML injection block test failed: %d %s", injRec.Code, injRec.Body.String())
	}
	var injResp struct {
		Config struct {
			ParsedPolicy *watchtower.PolicyFile `json:"parsed_policy"`
		} `json:"config"`
	}
	_ = json.Unmarshal(injRec.Body.Bytes(), &injResp)
	if injResp.Config.ParsedPolicy == nil || len(injResp.Config.ParsedPolicy.Rules) != 2 {
		t.Fatalf("expected exactly 2 policy rules (timeout + 1 new, zero injected), got %+v", injResp.Config.ParsedPolicy)
	}
	for _, r := range injResp.Config.ParsedPolicy.Rules {
		if r.ID == "wt-injected" || r.ID == "injected2" {
			t.Fatalf("YAML injection succeeded and created rule %q", r.ID)
		}
	}
}
