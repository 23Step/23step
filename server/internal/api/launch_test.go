package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestLaunchTabHostHarnessIsolationResumeAndMCP(t *testing.T) {
	if got, ok := safeNext("/app/launch?session=s1&host=macbook"); !ok || got != "/app/launch?session=s1&host=macbook" {
		t.Fatalf("safeNext rejected /app/launch: ok=%v got=%q", ok, got)
	}

	dir := t.TempDir()
	srv, err := New(Config{
		Token:      testToken,
		MediaKey:   testMediaKey,
		Storage:    "local",
		LocalDir:   dir,
		OwnerEmail: testOwner,
		Team:       testMember,
		ServeMCP:   "1",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })
	ctx := context.Background()

	aliceP, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	bobP, err := srv.accounts.PrincipalForEmail(ctx, testMember)
	if err != nil {
		t.Fatal(err)
	}
	aliceKey, _, err := srv.accounts.CreateKey(ctx, aliceP, "alice-daemon", []string{tenant.ScopeRead, tenant.ScopeWrite, tenant.ScopeLaunch})
	if err != nil {
		t.Fatal(err)
	}
	bobKey, _, err := srv.accounts.CreateKey(ctx, bobP, "bob-daemon", []string{tenant.ScopeRead, tenant.ScopeWrite, tenant.ScopeLaunch})
	if err != nil {
		t.Fatal(err)
	}

	postBearer := func(token, path string, payload any) *http.Response {
		t.Helper()
		b, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequest(http.MethodPost, ts.URL+path, bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	getBearer := func(token, path string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, ts.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	seedSession := func(token, host, harness, sessID, convID, title, ws, model, prompt string) string {
		t.Helper()
		resp := postBearer(token, "/runs/reconcile", contract.ReconcileRequest{
			Hostname: host,
			Sessions: []contract.ReconcileSession{{
				Harness:           harness,
				SessionID:         sessID,
				ConversationID:    convID,
				SessionTitle:      title,
				Workspace:         ws,
				Hostname:          host,
				CreateMissingRuns: true,
				Runs: []contract.ReconcileRun{{
					Prompt:          prompt,
					Model:           model,
					CreateIfMissing: true,
					Finalized:       true,
					Steps: []contract.ReconcileStep{{
						Key:    "s1",
						Kind:   "thought",
						Text:   "working on " + title,
						Model:  model,
						Status: "ok",
					}},
				}},
			}},
		})
		body := readBody(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("seed reconcile %s status=%d body=%s", sessID, resp.StatusCode, body)
		}
		runs, err := srv.accounts.AllSessionRunsForOrg(ctx, aliceP.OrgID, sessID)
		if err != nil || len(runs) == 0 {
			t.Fatalf("seed session %s missing run: err=%v len=%d", sessID, err, len(runs))
		}
		return runs[0].ID
	}

	rAliceCLI := seedSession(aliceKey, "Alice-Mac.local", "antigravity-cli", "gemini-agent-conv-cli-10", "conv-cli-10", "CLI refactor", "/Users/alice/repo", "gemini-3-pro", "Refactor parser")
	_ = seedSession(aliceKey, "alice-mac", "antigravity-app", "gemini-agent-conv-app-20", "conv-app-20", "Desktop UI chat", "/Users/alice/repo", "gemini-3-pro", "Design UI")
	_ = seedSession(aliceKey, "alice-mac", "antigravity-ide", "gemini-agent-conv-ide-21", "conv-ide-21", "IDE chat", "/Users/alice/repo", "gemini-3-pro", "Edit CSS")
	rAliceLinux := seedSession(aliceKey, "alice-linux", "claude-code", "claude-agent-lin-30", "lin-30", "Linux CI debug", "/home/alice/srv", "claude-sonnet-4-6", "Debug CI")

	rBobPriv := seedSession(bobKey, "bob-box", "codex", "codex-agent-bob-priv", "bob-priv", "Bob private", "/home/bob/secret", "o4-mini", "Secret task")
	_ = seedSession(bobKey, "alice-mac", "antigravity-cli", "gemini-agent-bob-shared", "bob-shared", "Bob shared same hostname", "/Users/bob/private-path", "gemini-3-pro", "Shared task")
	if _, err := srv.accounts.SetSessionAccess(ctx, bobP, "gemini-agent-bob-shared", contract.VisOrg, contract.DiscOrg, true, true); err != nil {
		t.Fatal(err)
	}

	// 1. SSR Launch page renders with active nav tab and CSP header.
	pageResp := sessionReq(t, http.MethodGet, ts.URL+"/app/launch", "", testOwner)
	pageHTML := readBody(t, pageResp)
	if pageResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /app/launch status=%d", pageResp.StatusCode)
	}
	if !strings.Contains(pageHTML, `href="/app/launch" aria-current="page">Launch</a>`) {
		t.Fatalf("launch page missing active nav link")
	}
	if pageResp.Header.Get("Content-Security-Policy") == "" {
		t.Fatalf("launch page missing Content-Security-Policy header")
	}

	// 2. Signed-out requests rejected.
	unauthData := sessionReq(t, http.MethodGet, ts.URL+"/app/launch/data", "", "")
	unauthData.Body.Close()
	if unauthData.StatusCode != http.StatusUnauthorized {
		t.Fatalf("signed out data got %d, want 401", unauthData.StatusCode)
	}

	// 3. Per-user host isolation in /app/launch/data + shared session workspace redaction.
	dataResp := getBearer(aliceKey, "/app/launch/data")
	var aliceData struct {
		Hosts    []tenant.UserHostSummary `json:"hosts"`
		Sessions []launchContextItemView  `json:"sessions"`
		Runs     []launchContextItemView  `json:"runs"`
	}
	if err := json.Unmarshal([]byte(readBody(t, dataResp)), &aliceData); err != nil {
		t.Fatal(err)
	}
	if len(aliceData.Hosts) != 2 {
		t.Fatalf("alice expected 2 hosts (alice-mac, alice-linux), got %+v", aliceData.Hosts)
	}
	for _, h := range aliceData.Hosts {
		if h.HostKey == "bob-box" {
			t.Fatalf("alice saw bob's host: %+v", h)
		}
	}
	for _, s := range aliceData.Sessions {
		if s.ID == "codex-agent-bob-priv" {
			t.Fatalf("alice saw bob's private session")
		}
		if s.ID == "gemini-agent-bob-shared" {
			if s.IsMine || s.Workspace != "" || s.Hostname != "" || s.ConversationID != "" {
				t.Fatalf("bob's shared session leaked local fields: %+v", s)
			}
		}
	}

	// 4. Bob cannot launch onto Alice's host (403) or unknown host (403).
	if resp := postBearer(bobKey, "/app/launch", createLaunchBody{
		Hostname: "alice-linux", Harness: "claude", Prompt: "Hack",
	}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("bob launching on alice-linux got %d: %s", resp.StatusCode, readBody(t, resp))
	} else {
		resp.Body.Close()
	}

	// 5. UI-only Antigravity IDE rejected with helpful error directing to Antigravity CLI (agy).
	{
		resp := postBearer(aliceKey, "/app/launch", createLaunchBody{
			Hostname: "alice-mac", Harness: "antigravity-ide", Prompt: "Hello",
		})
		body := readBody(t, resp)
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "Antigravity CLI") {
			t.Fatalf("antigravity-ide launch got %d body=%s", resp.StatusCode, body)
		}
	}

	// 5b. Antigravity App delegates to Antigravity CLI (agy) in new/MCP-context mode (never native resume),
	// even on a host where only antigravity-app has been recorded.
	_ = seedSession(aliceKey, "alice-apponly", "antigravity-app", "gemini-agent-apponly-1", "apponly-1", "App only chat", "/Users/alice/app", "gemini-3-pro", "Start from app")
	{
		resp := postBearer(aliceKey, "/app/launch", createLaunchBody{
			Hostname:        "alice-apponly",
			Harness:         "antigravity-app",
			Prompt:          "Run via agy",
			ContextSessions: []string{"gemini-agent-apponly-1"},
		})
		raw := readBody(t, resp)
		var out struct {
			Launch tenant.SessionLaunchJob `json:"launch"`
		}
		_ = json.Unmarshal([]byte(raw), &out)
		if resp.StatusCode != http.StatusCreated || out.Launch.Harness != "antigravity-cli" || out.Launch.Mode != tenant.LaunchModeMCPContext || out.Launch.ResumeConversationID != "" || !strings.Contains(out.Launch.CommandPreview, "agy -p") {
			t.Fatalf("antigravity-app launch on app-only host got %d job=%+v raw=%s", resp.StatusCode, out.Launch, raw)
		}
	}
	{
		resp := postBearer(aliceKey, "/app/launch", createLaunchBody{
			Hostname: "alice-apponly",
			Harness:  "antigravity-cli",
			Prompt:   "Companion agy launch",
		})
		raw := readBody(t, resp)
		if resp.StatusCode != http.StatusCreated || !strings.Contains(raw, `"harness":"antigravity-cli"`) {
			t.Fatalf("companion antigravity-cli launch on app-only host got %d raw=%s", resp.StatusCode, raw)
		}
	}

	// 6. Harness not recorded on host rejected.
	if resp := postBearer(aliceKey, "/app/launch", createLaunchBody{
		Hostname: "alice-mac", Harness: "codex", Prompt: "Hello",
	}); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("unrecorded codex on alice-mac got %d: %s", resp.StatusCode, readBody(t, resp))
	} else {
		resp.Body.Close()
	}

	// 7. Single matching Antigravity CLI session on same host resumes natively.
	launchJob := func(token string, body createLaunchBody) (int, tenant.SessionLaunchJob, string) {
		t.Helper()
		resp := postBearer(token, "/app/launch", body)
		raw := readBody(t, resp)
		var out struct {
			Launch tenant.SessionLaunchJob `json:"launch"`
		}
		_ = json.Unmarshal([]byte(raw), &out)
		return resp.StatusCode, out.Launch, raw
	}

	code, resJob, raw := launchJob(aliceKey, createLaunchBody{
		Hostname:        "alice-mac",
		Harness:         "antigravity-cli",
		Model:           "gemini-3-pro",
		PermissionMode:  "auto-edit",
		Prompt:          "Finish parser refactor",
		ContextSessions: []string{"gemini-agent-conv-cli-10"},
	})
	if code != http.StatusCreated || resJob.Mode != tenant.LaunchModeResume || resJob.ResumeConversationID != "conv-cli-10" || resJob.EffectivePrompt != "Finish parser refactor" {
		t.Fatalf("expected resume job, code=%d job=%+v raw=%s", code, resJob, raw)
	}
	if !strings.Contains(resJob.CommandPreview, "agy --mode accept-edits --model gemini-3-pro --conversation conv-cli-10 -p") {
		t.Fatalf("unexpected agy command preview: %s", resJob.CommandPreview)
	}

	// 8. Single Antigravity App UI session selected with target Antigravity CLI falls back to MCP context.
	code, appJob, raw := launchJob(aliceKey, createLaunchBody{
		Hostname:        "alice-mac",
		Harness:         "antigravity-cli",
		Prompt:          "Continue desktop chat from CLI",
		ContextSessions: []string{"gemini-agent-conv-app-20"},
	})
	if code != http.StatusCreated || appJob.Mode != tenant.LaunchModeMCPContext || appJob.ResumeConversationID != "" {
		t.Fatalf("expected mcp_context for antigravity-app, code=%d job=%+v raw=%s", code, appJob, raw)
	}
	if !strings.Contains(appJob.EffectivePrompt, "gemini-agent-conv-app-20") || !strings.Contains(appJob.EffectivePrompt, `get_run_summary(session_id=`) {
		t.Fatalf("missing session MCP instruction: %s", appJob.EffectivePrompt)
	}

	// 9. Teammate's SHARED session with SAME hostname ("alice-mac") NEVER resumes natively; uses MCP context.
	code, sharedJob, raw := launchJob(aliceKey, createLaunchBody{
		Hostname:        "alice-mac",
		Harness:         "antigravity-cli",
		Prompt:          "Build on Bob's work",
		ContextSessions: []string{"gemini-agent-bob-shared"},
	})
	if code != http.StatusCreated || sharedJob.Mode != tenant.LaunchModeMCPContext || sharedJob.ResumeConversationID != "" {
		t.Fatalf("teammate shared session must use mcp_context, code=%d job=%+v raw=%s", code, sharedJob, raw)
	}
	if strings.Contains(sharedJob.Workspace, "/Users/bob/") || strings.Contains(sharedJob.EffectivePrompt, "/Users/bob/") {
		t.Fatalf("leaked bob's workspace path into alice's launch: %+v", sharedJob)
	}

	// 10. Teammate's PRIVATE session/run rejected (404).
	if code, _, raw := launchJob(aliceKey, createLaunchBody{
		Hostname: "alice-mac", Harness: "antigravity-cli", Prompt: "Peek", ContextSessions: []string{"codex-agent-bob-priv"},
	}); code != http.StatusNotFound {
		t.Fatalf("private teammate session got %d: %s", code, raw)
	}
	if code, _, raw := launchJob(aliceKey, createLaunchBody{
		Hostname: "alice-mac", Harness: "antigravity-cli", Prompt: "Peek", ContextRuns: []string{rBobPriv},
	}); code != http.StatusNotFound {
		t.Fatalf("private teammate run got %d: %s", code, raw)
	}

	// 11. Multiple sessions + runs include all exact 23step IDs via MCP.
	code, multiJob, raw := launchJob(aliceKey, createLaunchBody{
		Hostname:        "alice-linux",
		Harness:         "claude",
		Prompt:          "Combine findings",
		ContextSessions: []string{"gemini-agent-conv-cli-10", "claude-agent-lin-30"},
		ContextRuns:     []string{rAliceCLI, rAliceLinux},
	})
	if code != http.StatusCreated || multiJob.Mode != tenant.LaunchModeMCPContext {
		t.Fatalf("multi context got code=%d job=%+v raw=%s", code, multiJob, raw)
	}
	for _, id := range []string{"gemini-agent-conv-cli-10", "claude-agent-lin-30", rAliceCLI, rAliceLinux} {
		if !strings.Contains(multiJob.EffectivePrompt, id) {
			t.Errorf("multi prompt missing %s:\n%s", id, multiJob.EffectivePrompt)
		}
	}

	// 12. Browser cookie POST without same-site Origin rejected (CSRF).
	csrfReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/launch", strings.NewReader(`{"hostname":"alice-mac","harness":"antigravity-cli","prompt":"csrf"}`))
	csrfReq.Header.Set("Content-Type", "application/json")
	csrfReq.Header.Set("Origin", "https://evil.example")
	csrfReq.Header.Set("Sec-Fetch-Site", "cross-site")
	sum := sha256.Sum256([]byte("step23-session:" + testToken))
	csrfReq.AddCookie(&http.Cookie{Name: sessionCookie, Value: signSession(sum[:], testOwner, time.Now().Add(time.Hour))})
	csrfResp, err := http.DefaultClient.Do(csrfReq)
	if err != nil {
		t.Fatal(err)
	}
	csrfResp.Body.Close()
	if csrfResp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-site cookie POST got %d, want 403", csrfResp.StatusCode)
	}

	// 13. Daemon claim atomicity, heartbeat online flag, owner isolation, status updates, and cancel.
	bobClaimResp := postBearer(bobKey, "/sessions/launches/claim", claimLaunchesBody{Hostname: "alice-mac", CLIVersion: "v0.4.5"})
	var bobClaim struct {
		Launches []tenant.SessionLaunchJob `json:"launches"`
	}
	_ = json.Unmarshal([]byte(readBody(t, bobClaimResp)), &bobClaim)
	if len(bobClaim.Launches) != 0 {
		t.Fatalf("bob daemon claimed alice's jobs: %+v", bobClaim.Launches)
	}

	aliceClaimResp := postBearer(aliceKey, "/sessions/launches/claim", claimLaunchesBody{Hostname: "alice-mac.local", CLIVersion: "v0.4.5"})
	var aliceClaim struct {
		Launches []tenant.SessionLaunchJob `json:"launches"`
	}
	_ = json.Unmarshal([]byte(readBody(t, aliceClaimResp)), &aliceClaim)
	if len(aliceClaim.Launches) != 3 {
		t.Fatalf("expected 3 alice-mac launches claimed, got %d", len(aliceClaim.Launches))
	}
	aliceClaim2 := postBearer(aliceKey, "/sessions/launches/claim", claimLaunchesBody{Hostname: "alice-mac"})
	var ac2 struct {
		Launches []tenant.SessionLaunchJob `json:"launches"`
	}
	_ = json.Unmarshal([]byte(readBody(t, aliceClaim2)), &ac2)
	if len(ac2.Launches) != 0 {
		t.Fatalf("second claim expected 0, got %d", len(ac2.Launches))
	}

	// Bob cannot update Alice's launch status (403).
	if stResp := postBearer(bobKey, "/sessions/launches/"+resJob.ID+"/status", tenant.UpdateSessionLaunchStatusInput{Status: "running", PID: 9}); stResp.StatusCode != http.StatusForbidden {
		t.Fatalf("bob status update got %d, want 403", stResp.StatusCode)
	} else {
		stResp.Body.Close()
	}

	// Alice updates status running -> completed.
	if stResp := postBearer(aliceKey, "/sessions/launches/"+resJob.ID+"/status", tenant.UpdateSessionLaunchStatusInput{Status: "running", PID: 4242, LogPath: "/tmp/l.log"}); stResp.StatusCode != http.StatusOK {
		t.Fatalf("alice running status got %d: %s", stResp.StatusCode, readBody(t, stResp))
	} else {
		stResp.Body.Close()
	}
	if stResp := postBearer(aliceKey, "/sessions/launches/"+resJob.ID+"/status", tenant.UpdateSessionLaunchStatusInput{Status: "completed", PID: 4242, OutputTail: "done!"}); stResp.StatusCode != http.StatusOK {
		t.Fatalf("alice completed status got %d: %s", stResp.StatusCode, readBody(t, stResp))
	} else {
		stResp.Body.Close()
	}

	// Cancel pending multiJob on alice-linux succeeds; canceling already-completed resJob returns 409.
	if cResp := postBearer(aliceKey, "/app/launch/"+multiJob.ID+"/cancel", map[string]any{}); cResp.StatusCode != http.StatusOK {
		t.Fatalf("cancel pending got %d: %s", cResp.StatusCode, readBody(t, cResp))
	} else {
		cResp.Body.Close()
	}
	if cResp := postBearer(aliceKey, "/app/launch/"+resJob.ID+"/cancel", map[string]any{}); cResp.StatusCode != http.StatusConflict {
		t.Fatalf("cancel completed got %d, want 409", cResp.StatusCode)
	} else {
		cResp.Body.Close()
	}

	// Heartbeat marked alice-mac online in /app/launch/data, AND deleting rAliceCLI preserves observed antigravity-cli harness!
	rAliceMeta, err := srv.accounts.GetRun(ctx, aliceP, rAliceCLI)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.DeleteRun(ctx, aliceP, rAliceMeta); err != nil {
		t.Fatal(err)
	}
	afterResp := getBearer(aliceKey, "/app/launch/data")
	var after struct {
		Hosts    []tenant.UserHostSummary  `json:"hosts"`
		Launches []tenant.SessionLaunchJob `json:"launches"`
	}
	_ = json.Unmarshal([]byte(readBody(t, afterResp)), &after)
	foundOnlineCLI := false
	for _, h := range after.Hosts {
		if h.HostKey == "alice-mac" && h.DaemonOnline && h.DaemonCLIVersion == "v0.4.5" {
			for _, har := range h.Harnesses {
				if har.Harness == "antigravity-cli" {
					foundOnlineCLI = true
				}
			}
		}
	}
	if !foundOnlineCLI {
		t.Fatalf("expected alice-mac online with persisted antigravity-cli after run delete, got %+v", after.Hosts)
	}
}

func TestCloudLaunchResumeLinksAndHydration(t *testing.T) {
	dir := t.TempDir()
	srv, err := New(Config{
		Token:      testToken,
		MediaKey:   testMediaKey,
		Storage:    "local",
		LocalDir:   dir,
		OwnerEmail: testOwner,
		Team:       testMember,
		ServeMCP:   "1",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })
	ctx := context.Background()

	aliceP, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	bobP, err := srv.accounts.PrincipalForEmail(ctx, testMember)
	if err != nil {
		t.Fatal(err)
	}
	aliceKey, _, err := srv.accounts.CreateKey(ctx, aliceP, "alice-key", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	bobKey, _, err := srv.accounts.CreateKey(ctx, bobP, "bob-key", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}

	postBearer := func(token, path string, payload any) *http.Response {
		t.Helper()
		b, _ := json.Marshal(payload)
		req, _ := http.NewRequest(http.MethodPost, ts.URL+path, bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	seedSession := func(token, host, harness, sessID, convID, title, ws, prompt string) tenant.RunMeta {
		t.Helper()
		resp := postBearer(token, "/runs/reconcile", contract.ReconcileRequest{
			Hostname: host,
			Sessions: []contract.ReconcileSession{{
				Harness:           harness,
				SessionID:         sessID,
				ConversationID:    convID,
				SessionTitle:      title,
				Workspace:         ws,
				Hostname:          host,
				CreateMissingRuns: true,
				Runs: []contract.ReconcileRun{{
					Prompt:          prompt,
					CreateIfMissing: true,
					Finalized:       true,
					Steps: []contract.ReconcileStep{{
						Key:    "s1",
						Kind:   "thought",
						Text:   "step for " + title,
						Status: "ok",
					}},
				}},
			}},
		})
		body := readBody(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("seed %s failed: %d %s", sessID, resp.StatusCode, body)
		}
		runs, err := srv.accounts.AllSessionRunsForOrg(ctx, aliceP.OrgID, sessID)
		if err != nil || len(runs) == 0 {
			t.Fatalf("missing seeded run for %s", sessID)
		}
		return runs[0]
	}

	rAliceCLI := seedSession(aliceKey, "alice-linux", "claude-code", "claude-agent-lin-77", "lin-77", "Linux CI fix", "/home/alice/srv", "Fix flaky CI")
	rAliceApp := seedSession(aliceKey, "alice-mac", "antigravity-app", "gemini-agent-app-88", "app-88", "App design chat", "/Users/alice/app", "Polish layout")
	rBobShared := seedSession(bobKey, "bob-secret-host", "claude-code", "claude-agent-bob-shared-1", "bob-shared-1", "Bob shared session", "/Users/bob/secret-ws", "Shared work")
	rBobPriv := seedSession(bobKey, "bob-secret-host", "codex", "codex-agent-bob-priv-1", "bob-priv-1", "Bob private session", "/Users/bob/priv-ws", "Private work")

	// Standalone Alice run without session_id.
	var soloResp contract.CreateRunResponse
	soloHTTP := postBearer(aliceKey, "/runs", map[string]any{
		"screen_w": 1280, "screen_h": 800, "scale": 1,
		"hostname": "alice-linux", "workspace": "/home/alice/solo",
		"harness": "codex", "prompt": "Standalone solo task",
	})
	if err := decodeJSON(t, soloHTTP, &soloResp); err != nil {
		t.Fatal(err)
	}
	postBearer(aliceKey, "/runs/"+soloResp.RunID+"/commands", map[string]any{"command": "echo hi", "exit_code": 0}).Body.Close()
	postBearer(aliceKey, "/runs/"+soloResp.RunID+"/finalize", map[string]any{"outcome": "completed"}).Body.Close()

	// Mint shares first, then apply session-wide visibility/discoverability.
	var shareCLI, shareSolo, shareBobShared contract.ShareResponse
	if err := decodeJSON(t, postBearer(aliceKey, "/runs/"+rAliceCLI.ID+"/share", map[string]any{"visibility": contract.VisPublic}), &shareCLI); err != nil {
		t.Fatal(err)
	}
	if err := decodeJSON(t, postBearer(aliceKey, "/runs/"+soloResp.RunID+"/share", map[string]any{}), &shareSolo); err != nil {
		t.Fatal(err)
	}
	if err := decodeJSON(t, postBearer(bobKey, "/runs/"+rBobShared.ID+"/share", map[string]any{"visibility": contract.VisOrg, "discoverability": contract.DiscOrg}), &shareBobShared); err != nil {
		t.Fatal(err)
	}
	if updated, err := srv.accounts.SetSessionAccess(ctx, aliceP, "claude-agent-lin-77", contract.VisPublic, contract.DiscHidden, true, true); err != nil {
		t.Fatal(err)
	} else if err := srv.syncUpdatedSessionShares(ctx, aliceP, updated, true); err != nil {
		t.Fatal(err)
	}
	if updated, err := srv.accounts.SetSessionAccess(ctx, bobP, "claude-agent-bob-shared-1", contract.VisOrg, contract.DiscOrg, true, true); err != nil {
		t.Fatal(err)
	} else if err := srv.syncUpdatedSessionShares(ctx, bobP, updated, true); err != nil {
		t.Fatal(err)
	}

	getPage := func(path, email string) string {
		t.Helper()
		resp := sessionReq(t, http.MethodGet, ts.URL+path, "", email)
		body := readBody(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s (as %q) status=%d body=%s", path, email, resp.StatusCode, body)
		}
		return body
	}

	wantCLIHref := `href="/app/launch?host=alice-linux&amp;session=claude-agent-lin-77"`
	wantAppHref := `href="/app/launch?host=alice-mac&amp;session=gemini-agent-app-88"`
	wantSoloHref := fmt.Sprintf(`href="/app/launch?host=alice-linux&amp;run=%s"`, soloResp.RunID)
	wantBobSharedHref := `href="/app/launch?session=claude-agent-bob-shared-1"`

	// 1. Sessions list (Mine + Org shared).
	mineSessHTML := getPage("/app/sessions?view=mine", testOwner)
	for _, want := range []string{wantCLIHref, wantAppHref, wantSoloHref, "Resume in Launch", "Continue in Launch"} {
		if !strings.Contains(mineSessHTML, want) {
			t.Errorf("/app/sessions?view=mine missing %q", want)
		}
	}
	orgSessHTML := getPage("/app/sessions?view=org", testOwner)
	if !strings.Contains(orgSessHTML, wantBobSharedHref) {
		t.Errorf("/app/sessions?view=org missing host-redacted shared session link %q", wantBobSharedHref)
	}
	if strings.Contains(orgSessHTML, "host=bob-secret-host") {
		t.Errorf("/app/sessions?view=org leaked teammate hostname into launch URL")
	}

	// 2. Session detail (signed-in owner vs signed-in teammate vs signed-out public).
	detailOwnHTML := getPage("/app/sessions/claude-agent-lin-77", testOwner)
	if !strings.Contains(detailOwnHTML, `id="session-launch-resume-btn"`) || !strings.Contains(detailOwnHTML, wantCLIHref) || !strings.Contains(detailOwnHTML, ">Resume in Launch<") || !strings.Contains(detailOwnHTML, ">Resume<") {
		t.Errorf("owner session detail missing expected launch links")
	}
	detailSharedHTML := getPage("/app/sessions/claude-agent-bob-shared-1", testOwner)
	if !strings.Contains(detailSharedHTML, `id="session-launch-resume-btn"`) || !strings.Contains(detailSharedHTML, wantBobSharedHref) || strings.Contains(detailSharedHTML, "host=bob-secret-host") {
		t.Errorf("shared session detail link mismatch or leaked host")
	}
	detailPubHTML := getPage("/app/sessions/claude-agent-lin-77", "")
	if strings.Contains(detailPubHTML, "data-launch-resume") || strings.Contains(detailPubHTML, "/app/launch?") {
		t.Errorf("signed-out public session detail must not show Launch button")
	}

	// 3. Runs page (cards + list, mine + org shared).
	runsCards := getPage("/app/runs?view=mine", testOwner)
	for _, want := range []string{wantCLIHref, wantAppHref, wantSoloHref, "Resume in Launch", "Continue in Launch"} {
		if !strings.Contains(runsCards, want) {
			t.Errorf("/app/runs (cards) missing %q", want)
		}
	}
	runsList := getPage("/app/runs?view=mine&layout=list", testOwner)
	for _, want := range []string{wantCLIHref, wantSoloHref, ">Resume<", ">Launch<"} {
		if !strings.Contains(runsList, want) {
			t.Errorf("/app/runs?layout=list missing %q", want)
		}
	}
	runsOrg := getPage("/app/runs?view=org", testOwner)
	if !strings.Contains(runsOrg, wantBobSharedHref) || strings.Contains(runsOrg, "host=bob-secret-host") {
		t.Errorf("/app/runs?view=org missing host-redacted launch link or leaked host")
	}

	// 4. Replay viewer (/s/<shareID>): owned CLI, owned solo, teammate shared, signed-out public.
	replayOwn := getPage("/s/"+shareCLI.ShareID, testOwner)
	if !strings.Contains(replayOwn, `id="launch-resume-btn"`) || !strings.Contains(replayOwn, wantCLIHref) || !strings.Contains(replayOwn, "Resume in Launch") {
		t.Errorf("owner replay missing native resume launch link")
	}
	if strings.Contains(replayOwn, "__LAUNCH_CONTROL__") {
		t.Errorf("replay left raw __LAUNCH_CONTROL__ placeholder")
	}
	replaySolo := getPage("/s/"+shareSolo.ShareID, testOwner)
	if !strings.Contains(replaySolo, `id="launch-resume-btn"`) || !strings.Contains(replaySolo, wantSoloHref) || !strings.Contains(replaySolo, "Continue in Launch") {
		t.Errorf("solo replay missing continue launch link")
	}
	replayShared := getPage("/s/"+shareBobShared.ShareID, testOwner)
	if !strings.Contains(replayShared, `id="launch-resume-btn"`) || !strings.Contains(replayShared, wantBobSharedHref) || strings.Contains(replayShared, "host=bob-secret-host") {
		t.Errorf("shared replay missing host-redacted launch link or leaked host")
	}
	replayPub := getPage("/s/"+shareCLI.ShareID, "")
	if strings.Contains(replayPub, "data-launch-resume") || strings.Contains(replayPub, "/app/launch?") || strings.Contains(replayPub, "__LAUNCH_CONTROL__") {
		t.Errorf("signed-out public replay must not render Launch button")
	}

	// 5. Query hydration on /app/launch/data restores missing older items and never leaks Bob's private session/run.
	// Use a direct call with empty base slices to simulate items beyond the 120-entry picker window.
	_ = rAliceApp
	hydSessions, hydRuns := srv.hydrateCloudLaunchContext(
		ctx, aliceP, testOwner,
		nil, nil,
		[]string{"claude-agent-lin-77", "claude-agent-bob-shared-1", "codex-agent-bob-priv-1", "run:" + soloResp.RunID, "missing-sess"},
		[]string{rBobPriv.ID},
	)
	if len(hydSessions) != 2 {
		t.Fatalf("expected 2 hydrated sessions (alice own + bob shared), got %+v", hydSessions)
	}
	if hydSessions[0].ID != "claude-agent-lin-77" || !hydSessions[0].IsMine || hydSessions[0].Hostname != "alice-linux" || hydSessions[0].Workspace != "/home/alice/srv" || hydSessions[0].ConversationID != "lin-77" {
		t.Fatalf("unexpected hydrated own session: %+v", hydSessions[0])
	}
	if hydSessions[1].ID != "claude-agent-bob-shared-1" || hydSessions[1].IsMine || hydSessions[1].Hostname != "" || hydSessions[1].Workspace != "" || hydSessions[1].ConversationID != "" || hydSessions[1].OwnerEmail != testMember {
		t.Fatalf("unexpected hydrated shared session (redaction check): %+v", hydSessions[1])
	}
	if len(hydRuns) != 1 || hydRuns[0].ID != soloResp.RunID || !hydRuns[0].IsMine || hydRuns[0].Workspace != "/home/alice/solo" {
		t.Fatalf("expected only alice's synthetic run: hydrated (no bob private run), got %+v", hydRuns)
	}

	// 6. Browser E2E: click Resume in Launch from Sessions, Runs, and Replay -> verify pre-selected Native CLI resume & prompt focus.
	t.Run("browser_e2e", func(t *testing.T) {
		requireChrome(t)
		port, ws, logBuf := launchChrome(t, append([]string{"--force-device-scale-factor=1"}, devToolsLoopbackArgs()...)...)
		setChromeWindow(t, port, ws, 1366, 900)
		cdpCall(t, ws, "Network.setCookie", map[string]any{
			"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
		})

		verifyResumeClick := func(sourcePath, selector string) {
			t.Helper()
			cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + sourcePath})
			time.Sleep(250 * time.Millisecond)
			ws = waitPage(t, port, logBuf)
			waitJS(t, ws, `!!document.querySelector(`+fmt.Sprintf("%q", selector)+`)`)
			evalJS(t, ws, `document.querySelector(`+fmt.Sprintf("%q", selector)+`).click(); "ok"`)
			time.Sleep(300 * time.Millisecond)
			ws = waitPage(t, port, logBuf)
			waitJS(t, ws, `location.pathname === "/app/launch" && document.getElementById("launch-mode-badge") && document.getElementById("launch-mode-badge").textContent === "Native CLI resume"`)
			stateJSON := evalJS(t, ws, `JSON.stringify({
				host: document.getElementById("launch-host").value,
				ws: document.getElementById("launch-workspace").value,
				submit: document.getElementById("launch-submit").textContent,
				cmd: document.getElementById("launch-cmd-preview").textContent,
				tray: document.getElementById("launch-selected-tray").textContent,
				focusedId: document.activeElement ? document.activeElement.id : ""
			})`)
			var st struct {
				Host      string `json:"host"`
				WS        string `json:"ws"`
				Submit    string `json:"submit"`
				Cmd       string `json:"cmd"`
				Tray      string `json:"tray"`
				FocusedID string `json:"focusedId"`
			}
			if err := json.Unmarshal([]byte(stateJSON), &st); err != nil {
				t.Fatal(err)
			}
			if st.Host != "alice-linux" || st.WS != "/home/alice/srv" || st.Submit != "Resume session" || !strings.Contains(st.Cmd, "--resume lin-77") || !strings.Contains(st.Tray, "claude-agent-lin-77") || st.FocusedID != "launch-prompt" {
				t.Fatalf("from %s: unexpected launch state: %+v", sourcePath, st)
			}
		}

		verifyResumeClick("/app/sessions?view=mine", `li[data-session-id="claude-agent-lin-77"] a[data-launch-resume]`)
		verifyResumeClick("/app/sessions/claude-agent-lin-77", `#session-launch-resume-btn`)
		verifyResumeClick("/app/runs?view=mine", `li[data-run-id="`+rAliceCLI.ID+`"] a[data-launch-resume]`)
		verifyResumeClick("/app/runs?view=mine&layout=list", `tr[data-run-id="`+rAliceCLI.ID+`"] a[data-launch-resume]`)
		verifyResumeClick("/s/"+shareCLI.ShareID, `#launch-resume-btn`)

		// Standalone run replay -> opens Launch on Runs tab in MCP context mode.
		cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + shareSolo.ShareID})
		time.Sleep(250 * time.Millisecond)
		ws = waitPage(t, port, logBuf)
		waitJS(t, ws, `!!document.getElementById("launch-resume-btn")`)
		evalJS(t, ws, `document.getElementById("launch-resume-btn").click(); "ok"`)
		time.Sleep(300 * time.Millisecond)
		ws = waitPage(t, port, logBuf)
		waitJS(t, ws, `location.pathname === "/app/launch" && document.getElementById("launch-mode-badge") && document.getElementById("launch-mode-badge").textContent === "New session + MCP context"`)
		soloTab := evalJS(t, ws, `document.getElementById("launch-tab-runs").getAttribute("aria-selected")`)
		if soloTab != "true" {
			t.Fatalf("expected Runs tab active for standalone run launch, got aria-selected=%q", soloTab)
		}
	})
}

func TestCloudLaunchPaginationShareHydrationStepPinAndDesignA(t *testing.T) {
	dir := t.TempDir()
	srv, err := New(Config{
		Token:      testToken,
		MediaKey:   testMediaKey,
		Storage:    "local",
		LocalDir:   dir,
		OwnerEmail: testOwner,
		Team:       testMember,
		ServeMCP:   "1",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })
	ctx := context.Background()

	aliceP, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	bobP, err := srv.accounts.PrincipalForEmail(ctx, testMember)
	if err != nil {
		t.Fatal(err)
	}
	aliceKey, _, err := srv.accounts.CreateKey(ctx, aliceP, "alice-k", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	bobKey, _, err := srv.accounts.CreateKey(ctx, bobP, "bob-k", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}

	seed := func(token, host, sid, conv, title string) string {
		t.Helper()
		b, _ := json.Marshal(contract.ReconcileRequest{
			Hostname: host,
			Sessions: []contract.ReconcileSession{{
				Harness: "claude", SessionID: sid, ConversationID: conv, SessionTitle: title,
				Workspace: "/Users/alice/app", Hostname: host, CreateMissingRuns: true,
				Runs: []contract.ReconcileRun{{
					Prompt: title, Model: "claude-sonnet-4-6", CreateIfMissing: true, Finalized: true,
					Steps: []contract.ReconcileStep{{Key: "s1", Kind: "thought", Text: "step text " + title, Status: "ok"}},
				}},
			}},
		})
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/runs/reconcile", bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body := readBody(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("seed %s status=%d body=%s", sid, resp.StatusCode, body)
		}
		runs, err := srv.accounts.AllSessionRunsForOrg(ctx, aliceP.OrgID, sid)
		if err != nil || len(runs) == 0 {
			t.Fatalf("missing seeded run for %s", sid)
		}
		return runs[0].ID
	}

	mintShare := func(token, runID, vis, disc string) string {
		t.Helper()
		payload := map[string]any{}
		if vis != "" {
			payload["visibility"] = vis
		}
		if disc != "" {
			payload["discoverability"] = disc
		}
		b, _ := json.Marshal(payload)
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/runs/"+runID+"/share", bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var out contract.ShareResponse
		if err := decodeJSON(t, resp, &out); err != nil {
			t.Fatal(err)
		}
		return out.ShareID
	}

	var targetRunID, targetShareID string
	for i := 0; i < 8; i++ {
		title := fmt.Sprintf("Alpha sprint task %02d", i)
		if i == 1 {
			title = "OAuthRefreshMutexNeedle"
		}
		rid := seed(aliceKey, "alice-mbp", fmt.Sprintf("claude-agent-a-%02d", i), fmt.Sprintf("conv-a-%02d", i), title)
		if i == 1 {
			targetRunID = rid
			targetShareID = mintShare(aliceKey, rid, "", "")
		}
	}
	bobSharedRun := seed(bobKey, "bob-secret-host", "claude-agent-bob-sh", "conv-bob-sh", "Bob shared Entra fix")
	bobSharedShare := mintShare(bobKey, bobSharedRun, contract.VisOrg, contract.DiscOrg)
	if updated, err := srv.accounts.SetSessionAccess(ctx, bobP, "claude-agent-bob-sh", contract.VisOrg, contract.DiscOrg, true, true); err != nil {
		t.Fatal(err)
	} else if err := srv.syncUpdatedSessionShares(ctx, bobP, updated, true); err != nil {
		t.Fatal(err)
	}
	bobPrivRun := seed(bobKey, "bob-secret-host", "claude-agent-bob-pr", "conv-bob-pr", "Bob private secret")
	bobPrivShare := mintShare(bobKey, bobPrivRun, contract.VisPrivate, contract.DiscHidden)

	getAlice := func(path, accept string) string {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, ts.URL+path, nil)
		req.AddCookie(stepCookie(testOwner))
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body := readBody(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status=%d body=%s", path, resp.StatusCode, body)
		}
		return body
	}

	// 1. Paginated /app/launch/data + shared facet isolation.
	var ld1 struct {
		Sessions        []launchContextItemView `json:"sessions"`
		SessionsTotal   int                     `json:"sessions_total"`
		SessionsHasMore bool                    `json:"sessions_has_more"`
	}
	_ = json.Unmarshal([]byte(getAlice("/app/launch/data?limit=5&sessions_page=1", "application/json")), &ld1)
	if len(ld1.Sessions) != 5 || ld1.SessionsTotal != 9 || !ld1.SessionsHasMore {
		t.Fatalf("expected 5 of 9 visible sessions (8 alice + 1 bob shared), got len=%d total=%d more=%v", len(ld1.Sessions), ld1.SessionsTotal, ld1.SessionsHasMore)
	}
	var ldShared struct {
		Sessions      []launchContextItemView `json:"sessions"`
		SessionsTotal int                     `json:"sessions_total"`
	}
	_ = json.Unmarshal([]byte(getAlice("/app/launch/data?filter=shared&limit=10", "application/json")), &ldShared)
	if ldShared.SessionsTotal != 1 || ldShared.Sessions[0].ID != "claude-agent-bob-sh" || ldShared.Sessions[0].Hostname != "" {
		t.Fatalf("expected only redacted bob shared session, got %+v", ldShared)
	}

	// 2. ?share= hydration resolves accessible shared run and drops private teammate run.
	var ldShare struct {
		Runs []launchContextItemView `json:"runs"`
	}
	_ = json.Unmarshal([]byte(getAlice("/app/launch/data?limit=2&share="+bobSharedShare+"&share="+bobPrivShare, "application/json")), &ldShare)
	if len(ldShare.Runs) == 0 || ldShare.Runs[0].ID != bobSharedRun || ldShare.Runs[0].Hostname != "" {
		t.Fatalf("expected redacted bob shared run hydrated first, got %+v", ldShare.Runs)
	}
	for _, r := range ldShare.Runs {
		if r.ID == bobPrivRun {
			t.Fatalf("private teammate run leaked via ?share= hydration")
		}
	}

	// 3. POST /app/launch context_steps pin + private run denial.
	postAlice := func(payload map[string]any) *http.Response {
		b, _ := json.Marshal(payload)
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/launch", bytes.NewReader(b))
		req.AddCookie(stepCookie(testOwner))
		req.Header.Set("Origin", ts.URL)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	denyResp := postAlice(map[string]any{
		"hostname": "alice-mbp", "harness": "claude", "prompt": "peek",
		"context_steps": []string{bobPrivRun + ":1"},
	})
	_ = readBody(t, denyResp)
	if denyResp.StatusCode != http.StatusNotFound && denyResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 404/403 pinning private teammate step, got %d", denyResp.StatusCode)
	}
	okResp := postAlice(map[string]any{
		"hostname": "alice-mbp", "harness": "claude", "prompt": "Fix step 7",
		"context_steps": []string{targetRunID + ":7"},
	})
	okBody := readBody(t, okResp)
	if okResp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 for step pin launch, got %d body=%s", okResp.StatusCode, okBody)
	}
	if !strings.Contains(okBody, `inspect_step(run_id=\"`+targetRunID+`\", step=7)`) {
		t.Fatalf("expected inspect_step call in launch job, got %s", okBody)
	}

	// 4. Cloud /app/sessions pagination (JSON + HTML).
	var sp struct {
		Count      int  `json:"count"`
		Total      int  `json:"total"`
		Page       int  `json:"page"`
		TotalPages int  `json:"total_pages"`
		HasPrev    bool `json:"has_prev"`
		HasNext    bool `json:"has_next"`
	}
	_ = json.Unmarshal([]byte(getAlice("/app/sessions?view=mine&limit=5&page=2", "application/json")), &sp)
	if sp.Count != 3 || sp.Total != 8 || sp.Page != 2 || sp.TotalPages != 2 || !sp.HasPrev || sp.HasNext {
		t.Fatalf("unexpected cloud sessions pagination JSON: %+v", sp)
	}
	spHTML := getAlice("/app/sessions?view=mine&limit=5&page=1", "text/html")
	for _, want := range []string{`Showing 1–5 of 8 · Page 1 of 2`, `href="/app/sessions?view=mine&amp;page=2"`} {
		if !strings.Contains(spHTML, want) {
			t.Errorf("cloud /app/sessions page 1 missing %q", want)
		}
	}

	// 5. Real Chrome E2E: Design A @mentions, URL paste unfurl, Replay Share menu launch links, & bulk launch button.
	t.Run("browser_e2e", func(t *testing.T) {
		requireChrome(t)
		port, ws, logBuf := launchChrome(t, append([]string{"--force-device-scale-factor=1"}, devToolsLoopbackArgs()...)...)
		setChromeWindow(t, port, ws, 1366, 900)
		cdpCall(t, ws, "Network.setCookie", map[string]any{
			"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
		})

		// A. /app/launch @mention + step URL paste.
		cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/launch"})
		time.Sleep(250 * time.Millisecond)
		ws = waitPage(t, port, logBuf)
		waitJS(t, ws, `document.getElementById("launch-host-label").textContent === "alice-mbp"`)
		evalJS(t, ws, `(() => {
			const ta = document.getElementById("launch-prompt");
			ta.focus();
			ta.value = "Check @OAuthRefreshMutexNeedle";
			ta.setSelectionRange(ta.value.length, ta.value.length);
			ta.dispatchEvent(new Event("input", {bubbles:true}));
		})()`)
		waitJS(t, ws, `!document.getElementById("launch-mentions").hidden && document.getElementById("launch-mentions").textContent.includes("OAuthRefreshMutexNeedle")`)
		evalJS(t, ws, `document.getElementById("launch-prompt").dispatchEvent(new KeyboardEvent("keydown", {key:"Enter", bubbles:true, cancelable:true}))`)
		waitJS(t, ws, `document.getElementById("launch-selected-tray").textContent.includes("claude-agent-a-01")`)

		// Paste replay step URL -> auto-unfurls into #7 pinned chip.
		evalJS(t, ws, `(() => {
			const ta = document.getElementById("launch-prompt");
			const ev = new Event("paste", {bubbles:true, cancelable:true});
			ev.clipboardData = { getData: () => location.origin + "/s/`+targetShareID+`?step=7" };
			ta.dispatchEvent(ev);
		})()`)
		waitJS(t, ws, `document.getElementById("launch-selected-tray").textContent.includes("#7") && document.getElementById("launch-mcp-preview").textContent.includes("step=7")`)

		// B. Replay viewer Share popover renders Continue in agent links.
		cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + targetShareID})
		time.Sleep(250 * time.Millisecond)
		ws = waitPage(t, port, logBuf)
		waitJS(t, ws, `!!document.getElementById("share-btn")`)
		evalJS(t, ws, `document.getElementById("share-btn").click()`)
		waitJS(t, ws, `(() => {
			const box = document.querySelector("[data-share-pop-launch]");
			return !!box && !box.hidden && box.textContent.includes("Resume session") && box.textContent.includes("Launch from Step #1 (MCP)");
		})()`)

		// C. /app/sessions bulk checkbox enables Launch with 2 selected link.
		cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/sessions?view=mine&limit=5"})
		time.Sleep(250 * time.Millisecond)
		ws = waitPage(t, port, logBuf)
		waitJS(t, ws, `document.querySelectorAll('input[type="checkbox"][form="bulk-delete"]').length === 5`)
		evalJS(t, ws, `(() => {
			const cbs = document.querySelectorAll('input[type="checkbox"][form="bulk-delete"]');
			cbs[0].click(); cbs[1].click();
		})()`)
		waitJS(t, ws, `(() => {
			const a = document.querySelector("[data-bulk-launch]");
			return !!a && !a.hidden && a.textContent === "Launch with 2 selected" && a.getAttribute("href").includes("/app/launch?session=");
		})()`)
	})
}

func TestCloudLaunchSecurityAndOrgAdminDisable(t *testing.T) {
	dir := t.TempDir()
	srv, err := New(Config{
		Token:      testToken,
		MediaKey:   testMediaKey,
		Storage:    "local",
		LocalDir:   dir,
		OwnerEmail: testOwner,
		Team:       testMember,
		ServeMCP:   "1",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })
	ctx := context.Background()

	aliceP, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	bobP, err := srv.accounts.PrincipalForEmail(ctx, testMember)
	if err != nil {
		t.Fatal(err)
	}
	// Plain telemetry key (runs:read + runs:write, NO sessions:launch).
	telemetryKey, _, err := srv.accounts.CreateKey(ctx, aliceP, "telemetry-only", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	// Dedicated launch key (includes sessions:launch).
	launchKey, _, err := srv.accounts.CreateKey(ctx, aliceP, "daemon-launch", []string{tenant.ScopeRead, tenant.ScopeWrite, tenant.ScopeLaunch})
	if err != nil {
		t.Fatal(err)
	}
	// Unowned/empty-email key (must NEVER fall back to org.OwnerEmail).
	emptyEmailP := tenant.Principal{
		UserID:  "service",
		OrgID:   aliceP.OrgID,
		Email:   "",
		Session: true,
		Scopes:  map[string]bool{tenant.ScopeRead: true, tenant.ScopeWrite: true, tenant.ScopeLaunch: true},
	}
	unownedKey, _, err := srv.accounts.CreateKey(ctx, emptyEmailP, "legacy-unowned", []string{tenant.ScopeRead, tenant.ScopeWrite, tenant.ScopeLaunch})
	if err != nil {
		t.Fatal(err)
	}

	doJSON := func(method, path string, payload any, token string, cookies ...*http.Cookie) (int, string) {
		t.Helper()
		var body io.Reader
		if payload != nil {
			b, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			body = bytes.NewReader(b)
		}
		req, err := http.NewRequest(method, ts.URL+path, body)
		if err != nil {
			t.Fatal(err)
		}
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Origin", ts.URL)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		for _, c := range cookies {
			req.AddCookie(c)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, readBody(t, resp)
	}

	// Seed one host & workspace for Alice using the plain telemetry key (must still work).
	code, body := doJSON(http.MethodPost, "/runs/reconcile", contract.ReconcileRequest{
		Hostname: "alice-laptop",
		Sessions: []contract.ReconcileSession{{
			Harness:           "claude",
			SessionID:         "claude-agent-sec-01",
			ConversationID:    "sec-01",
			SessionTitle:      "Security audit",
			Workspace:         "/Users/alice/work/app",
			Hostname:          "alice-laptop",
			CreateMissingRuns: true,
			Runs: []contract.ReconcileRun{{
				Prompt: "audit", Model: "claude-sonnet-4-6", CreateIfMissing: true, Finalized: true,
			}},
		}},
	}, telemetryKey)
	if code != http.StatusOK {
		t.Fatalf("seed reconcile got %d: %s", code, body)
	}

	// 1. Telemetry-only runs:write token MUST be rejected (403) on launch create & claim.
	if c, b := doJSON(http.MethodPost, "/app/launch", createLaunchBody{
		Hostname: "alice-laptop", Harness: "claude", Workspace: "/Users/alice/work/app", Prompt: "hi",
	}, telemetryKey); c != http.StatusForbidden || !strings.Contains(b, "sessions:launch") {
		t.Fatalf("telemetry-only POST /app/launch got %d: %s", c, b)
	}
	if c, b := doJSON(http.MethodPost, "/sessions/launches/claim", claimLaunchesBody{
		Hostname: "alice-laptop", MachineID: "m_alice000111222333",
	}, telemetryKey); c != http.StatusForbidden || !strings.Contains(b, "sessions:launch") {
		t.Fatalf("telemetry-only claim got %d: %s", c, b)
	}

	// 2. Empty-email key MUST NOT fall back to org.OwnerEmail on data, create, or claim.
	if c, _ := doJSON(http.MethodGet, "/app/launch/data", nil, unownedKey); c != http.StatusForbidden {
		t.Fatalf("unowned key GET /app/launch/data got %d, want 403", c)
	}
	if c, _ := doJSON(http.MethodPost, "/app/launch", createLaunchBody{
		Hostname: "alice-laptop", Harness: "claude", Workspace: "/Users/alice/work/app", Prompt: "hi",
	}, unownedKey); c != http.StatusForbidden {
		t.Fatalf("unowned key POST /app/launch got %d, want 403", c)
	}
	if c, _ := doJSON(http.MethodPost, "/sessions/launches/claim", claimLaunchesBody{
		Hostname: "alice-laptop",
	}, unownedKey); c != http.StatusForbidden {
		t.Fatalf("unowned key claim got %d, want 403", c)
	}

	// 3. Platform-admin perspective impersonation MUST be blocked (403) on POST /app/launch
	//    and flagged as perspective_read_only in GET /app/launch/data.
	adminEmail := "admin@23step.com"
	adminSess := &http.Cookie{Name: sessionCookie, Value: signSession(srv.sessionKey(), adminEmail, time.Now().Add(time.Hour))}
	perspCk := &http.Cookie{Name: perspectiveCookie, Value: signPerspective(srv.sessionKey(), adminEmail, testOwner, aliceP.OrgID, time.Now().Add(time.Hour))}
	cPerspData, bPerspData := doJSON(http.MethodGet, "/app/launch/data", nil, "", adminSess, perspCk)
	if cPerspData != http.StatusOK || !strings.Contains(bPerspData, `"perspective_read_only":true`) {
		t.Fatalf("perspective GET /app/launch/data got %d: %s", cPerspData, bPerspData)
	}
	if c, b := doJSON(http.MethodPost, "/app/launch", createLaunchBody{
		Hostname: "alice-laptop", Harness: "claude", Workspace: "/Users/alice/work/app", Prompt: "impersonated",
	}, "", adminSess, perspCk); c != http.StatusForbidden || !strings.Contains(b, "perspective") {
		t.Fatalf("perspective POST /app/launch got %d: %s", c, b)
	}

	// 4. Workspace outside recorded host workspaces (and "/" root) rejected with 403.
	for _, badWS := range []string{"/", "/etc", "/Users/alice/other-repo", "/Users/alice/work/app-evil"} {
		if c, b := doJSON(http.MethodPost, "/app/launch", createLaunchBody{
			Hostname: "alice-laptop", Harness: "claude", Workspace: badWS, Prompt: "hi",
		}, launchKey); c != http.StatusForbidden {
			t.Fatalf("bad workspace %q got %d, want 403 (%s)", badWS, c, b)
		}
	}

	// 5. Machine-ID binding prevents colliding-hostname daemon from claiming another device's job.
	if c, b := doJSON(http.MethodPost, "/sessions/launches/claim", claimLaunchesBody{
		Hostname: "alice-laptop", MachineID: "m_device_a_123456", CLIVersion: "v0.4.14",
	}, launchKey); c != http.StatusOK {
		t.Fatalf("heartbeat claim got %d: %s", c, b)
	}
	cCreate, bCreate := doJSON(http.MethodPost, "/app/launch", createLaunchBody{
		Hostname: "alice-laptop", Harness: "claude", Workspace: "/Users/alice/work/app/sub", Prompt: "run on A",
	}, launchKey)
	if cCreate != http.StatusCreated {
		t.Fatalf("POST /app/launch subdir got %d: %s", cCreate, bCreate)
	}
	var created1 struct {
		Launch tenant.SessionLaunchJob `json:"launch"`
	}
	_ = json.Unmarshal([]byte(bCreate), &created1)
	if created1.Launch.TargetMachineID != "m_device_a_123456" {
		t.Fatalf("expected auto-pinned target_machine_id m_device_a_123456, got %q", created1.Launch.TargetMachineID)
	}
	// Wrong machine ID and empty machine ID must NOT claim device A's job.
	for _, otherID := range []string{"m_device_b_999999", ""} {
		c, b := doJSON(http.MethodPost, "/sessions/launches/claim", claimLaunchesBody{
			Hostname: "alice-laptop", MachineID: otherID,
		}, launchKey)
		if c != http.StatusOK || !strings.Contains(b, `"launches":[]`) {
			t.Fatalf("machine %q unexpectedly claimed job: %d %s", otherID, c, b)
		}
	}
	// Telemetry-only key cannot cancel or update status either.
	if c, _ := doJSON(http.MethodPost, "/app/launch/"+created1.Launch.ID+"/cancel", nil, telemetryKey); c != http.StatusForbidden {
		t.Fatalf("telemetry-only cancel got %d, want 403", c)
	}
	// Device A claims successfully.
	cClaimA, bClaimA := doJSON(http.MethodPost, "/sessions/launches/claim", claimLaunchesBody{
		Hostname: "alice-laptop", MachineID: "m_device_a_123456",
	}, launchKey)
	if cClaimA != http.StatusOK || !strings.Contains(bClaimA, created1.Launch.ID) {
		t.Fatalf("device A claim got %d: %s", cClaimA, bClaimA)
	}
	if c, _ := doJSON(http.MethodPost, "/sessions/launches/"+created1.Launch.ID+"/status", tenant.UpdateSessionLaunchStatusInput{
		Status: tenant.LaunchStatusCompleted,
	}, telemetryKey); c != http.StatusForbidden {
		t.Fatalf("telemetry-only status update got %d, want 403", c)
	}

	// Queue a second pending job before admin disables Launch so we can verify pending cancel still works.
	cCreate2, bCreate2 := doJSON(http.MethodPost, "/app/launch", createLaunchBody{
		Hostname: "alice-laptop", Harness: "claude", Workspace: "/Users/alice/work/app", Prompt: "pending job",
	}, launchKey)
	if cCreate2 != http.StatusCreated {
		t.Fatalf("second launch got %d: %s", cCreate2, bCreate2)
	}
	var created2 struct {
		Launch tenant.SessionLaunchJob `json:"launch"`
	}
	_ = json.Unmarshal([]byte(bCreate2), &created2)

	// 6. Org admin disables Launch via POST /app/settings; non-admin Bob gets 403 (with valid CSRF so RBAC is tested).
	aliceSess := &http.Cookie{Name: sessionCookie, Value: signSession(srv.sessionKey(), testOwner, time.Now().Add(time.Hour))}
	bobSess := &http.Cookie{Name: sessionCookie, Value: signSession(srv.sessionKey(), bobP.Email, time.Now().Add(time.Hour))}
	aliceCSRF := srv.csrfToken(testOwner)
	bobCSRF := srv.csrfToken(bobP.Email)
	if c, b := doJSON(http.MethodPost, "/app/settings", map[string]any{"launches_disabled": true, "csrf": bobCSRF}, "", bobSess); c != http.StatusForbidden || strings.Contains(b, "csrf") {
		t.Fatalf("non-admin disabling launches got %d (%s), want RBAC 403", c, b)
	}
	if c, b := doJSON(http.MethodPost, "/app/settings", map[string]any{"launches_disabled": true, "csrf": aliceCSRF}, "", aliceSess); c != http.StatusOK || !strings.Contains(b, `"launches_disabled":true`) {
		t.Fatalf("admin disabling launches got %d: %s", c, b)
	}

	// Settings HTML card, /app/launch HTML, GET /app/launch/data, and /auth/me reflect policy & 6 allowed binaries.
	cData, bData := doJSON(http.MethodGet, "/app/launch/data", nil, "", aliceSess)
	if cData != http.StatusOK || !strings.Contains(bData, `"launches_disabled":true`) || !strings.Contains(bData, `"cursor-agent"`) {
		t.Fatalf("launch data while disabled got %d: %s", cData, bData)
	}
	cMe, bMe := doJSON(http.MethodGet, "/auth/me", nil, "", aliceSess)
	if cMe != http.StatusOK || !strings.Contains(bMe, `"launches_disabled":true`) {
		t.Fatalf("/auth/me while disabled got %d: %s", cMe, bMe)
	}
	cSet, bSet := doJSON(http.MethodGet, "/app/settings", nil, "", aliceSess)
	if cSet != http.StatusOK || !strings.Contains(bSet, `id="pref-launches-disabled"`) || !strings.Contains(bSet, `id="settings-launch-policy"`) {
		t.Fatalf("/app/settings missing launch policy toggle: status=%d", cSet)
	}
	for _, bin := range []string{"agy", "claude", "codex", "cursor-agent", "gemini", "opencode"} {
		if !strings.Contains(bSet, "<code>"+bin+"</code>") {
			t.Errorf("/app/settings missing allowed binary %q", bin)
		}
	}
	// New creates & daemon claims are blocked (403).
	if c, b := doJSON(http.MethodPost, "/app/launch", createLaunchBody{
		Hostname: "alice-laptop", Harness: "claude", Workspace: "/Users/alice/work/app", Prompt: "blocked",
	}, "", aliceSess); c != http.StatusForbidden || !strings.Contains(b, "disabled") {
		t.Fatalf("browser POST /app/launch while disabled got %d: %s", c, b)
	}
	if c, b := doJSON(http.MethodPost, "/sessions/launches/claim", claimLaunchesBody{
		Hostname: "alice-laptop", MachineID: "m_device_a_123456",
	}, launchKey); c != http.StatusForbidden || !strings.Contains(b, "disabled") {
		t.Fatalf("daemon claim while disabled got %d: %s", c, b)
	}
	// Canceling an already-pending job and finishing an already-claimed job STILL succeed,
	// and output_tail secrets are redacted + log_path stripped to basename server-side.
	if c, b := doJSON(http.MethodPost, "/app/launch/"+created2.Launch.ID+"/cancel", nil, "", aliceSess); c != http.StatusOK {
		t.Fatalf("cancel pending while disabled got %d: %s", c, b)
	}
	secret := "ghp_1234567890abcdefghijklmnopqrstuvwxyzABCD"
	cSt, bSt := doJSON(http.MethodPost, "/sessions/launches/"+created1.Launch.ID+"/status", tenant.UpdateSessionLaunchStatusInput{
		Status:     tenant.LaunchStatusCompleted,
		LogPath:    "/Users/alice/.local/share/23step/launches/" + created1.Launch.ID + ".log",
		OutputTail: "leak=" + secret,
	}, launchKey)
	if cSt != http.StatusOK {
		t.Fatalf("status update while disabled got %d: %s", cSt, bSt)
	}
	if strings.Contains(bSt, secret) {
		t.Fatalf("expected secret redacted in stored output_tail: %s", bSt)
	}
	if strings.Contains(bSt, "/Users/alice/.local/share") || !strings.Contains(bSt, created1.Launch.ID+".log") {
		t.Fatalf("expected basename-only log_path in stored job: %s", bSt)
	}

	// Re-enabling restores launching.
	if c, b := doJSON(http.MethodPost, "/app/settings", map[string]any{"launches_disabled": false, "csrf": aliceCSRF}, "", aliceSess); c != http.StatusOK || !strings.Contains(b, `"launches_disabled":false`) {
		t.Fatalf("admin re-enabling launches got %d: %s", c, b)
	}
	if c, b := doJSON(http.MethodPost, "/app/launch", createLaunchBody{
		Hostname: "alice-laptop", Harness: "claude", Workspace: "/Users/alice/work/app", Prompt: "allowed again",
	}, "", aliceSess); c != http.StatusCreated {
		t.Fatalf("POST /app/launch after re-enable got %d: %s", c, b)
	}
}

func TestCloudLaunchDropdownsModelsAndKeyboardUX(t *testing.T) {
	dir := t.TempDir()
	srv, err := New(Config{
		Token:      testToken,
		MediaKey:   testMediaKey,
		Storage:    "local",
		LocalDir:   dir,
		OwnerEmail: testOwner,
		ServeMCP:   "1",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })
	ctx := context.Background()

	aliceP, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	aliceKey, _, err := srv.accounts.CreateKey(ctx, aliceP, "alice-dd", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}

	seedRun := func(harness, sid, conv, title, model, ws string) {
		t.Helper()
		b, _ := json.Marshal(contract.ReconcileRequest{
			Hostname: "alice-studio",
			Sessions: []contract.ReconcileSession{{
				Harness: harness, SessionID: sid, ConversationID: conv, SessionTitle: title,
				Workspace: ws, Hostname: "alice-studio", CreateMissingRuns: true,
				Runs: []contract.ReconcileRun{{
					Prompt: title, Model: model, CreateIfMissing: true, Finalized: true,
					Steps: []contract.ReconcileStep{{Key: "s1", Kind: "thought", Text: "ok", Status: "ok"}},
				}},
			}},
		})
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/runs/reconcile", bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer "+aliceKey)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body := readBody(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("seed %s got %d: %s", sid, resp.StatusCode, body)
		}
	}

	// Seed enough sessions & multiple harnesses + models so @mention scrolls and harness/model dropdowns are populated.
	for i := 1; i <= 7; i++ {
		model := "claude-sonnet-4-6"
		if i == 7 {
			model = "claude-opus-4-6"
		}
		seedRun("claude", fmt.Sprintf("claude-agent-u-%02d", i), fmt.Sprintf("u-%02d", i), fmt.Sprintf("Task Alpha #%02d", i), model, "/Users/alice/repo-a")
	}
	seedRun("codex", "codex-agent-c-01", "c-01", "Codex refactor", "gpt-5.2-codex", "/Users/alice/repo-b")
	seedRun("gemini-cli", "gemini-agent-g-01", "g-01", "Gemini check", "gemini-2.5-pro", "/Users/alice/repo-a")
	seedRun("cursor", "cursor-agent-cur-01", "cur-01", "Cursor run", "sonnet-4.6", "/Users/alice/repo-b")
	seedRun("antigravity-cli", "agy-agent-a-01", "a-01", "Agy run", "gemini-3-pro", "/Users/alice/repo-a")

	// 1. Verify /app/launch/data exposes observed models per harness.
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/launch/data", nil)
	req.AddCookie(stepCookie(testOwner))
	req.Header.Set("Accept", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw := readBody(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /app/launch/data got %d: %s", resp.StatusCode, raw)
	}
	var payload struct {
		Hosts []tenant.UserHostSummary `json:"hosts"`
	}
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Hosts) != 1 {
		t.Fatalf("expected 1 host, got %+v", payload.Hosts)
	}
	var claudeRec *tenant.HostHarnessRecord
	for i := range payload.Hosts[0].Harnesses {
		if payload.Hosts[0].Harnesses[i].Harness == "claude" {
			claudeRec = &payload.Hosts[0].Harnesses[i]
			break
		}
	}
	if claudeRec == nil {
		t.Fatalf("missing claude harness in %+v", payload.Hosts[0].Harnesses)
	}
	hasOpus, hasSonnet := false, false
	for _, m := range claudeRec.Models {
		if m == "claude-opus-4-6" {
			hasOpus = true
		}
		if m == "claude-sonnet-4-6" {
			hasSonnet = true
		}
	}
	if !hasOpus || !hasSonnet {
		t.Fatalf("expected both observed claude models in host harness record, got %+v", claudeRec.Models)
	}

	// 2. Real Chrome E2E verifying @mention background & arrow-key scroll/selection,
	// downward harness/workspace/options popovers without overlapping .topbar, and model combobox + free text.
	t.Run("browser_e2e", func(t *testing.T) {
		requireChrome(t)
		port, ws, logBuf := launchChrome(t, append([]string{"--force-device-scale-factor=1"}, devToolsLoopbackArgs()...)...)
		setChromeWindow(t, port, ws, 1366, 900)
		cdpCall(t, ws, "Network.setCookie", map[string]any{
			"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
		})

		cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/launch"})
		time.Sleep(250 * time.Millisecond)
		ws = waitPage(t, port, logBuf)
		waitJS(t, ws, `document.getElementById("launch-host-label").textContent === "alice-studio"`)

		dispatchKey := func(k string, vk int) {
			cdpCall(t, ws, "Input.dispatchKeyEvent", map[string]any{
				"type": "keyDown", "key": k, "code": k, "windowsVirtualKeyCode": vk,
			})
			cdpCall(t, ws, "Input.dispatchKeyEvent", map[string]any{
				"type": "keyUp", "key": k, "code": k, "windowsVirtualKeyCode": vk,
			})
		}

		// A. @mention dropdown: solid opaque background, non-overlapping rows, ArrowDown scrolls & Enter selects active item.
		evalJS(t, ws, `(() => {
			const ta = document.getElementById("launch-prompt");
			ta.focus();
			ta.value = "Inspect @";
			ta.setSelectionRange(ta.value.length, ta.value.length);
			ta.dispatchEvent(new Event("input", {bubbles:true}));
		})()`)
		waitJS(t, ws, `!document.getElementById("launch-mentions").hidden && document.querySelectorAll("#launch-mentions button.launch-mention-row").length >= 8`)

		for i := 0; i < 6; i++ {
			dispatchKey("ArrowDown", 40)
		}
		dispatchKey("ArrowUp", 38) // should land on index 5

		mentionCheck := evalJS(t, ws, `JSON.stringify((() => {
			const m = document.getElementById("launch-mentions");
			const list = m.querySelector(".launch-mentions-list");
			const rows = Array.from(m.querySelectorAll("button.launch-mention-row"));
			const rects = rows.map((r) => r.getBoundingClientRect());
			let anyOverlap = false;
			for (let i = 1; i < rects.length; i++) {
				if (rects[i].top < rects[i - 1].bottom - 0.5) anyOverlap = true;
			}
			const active = m.querySelector("button.launch-mention-row.is-active");
			const activeIdx = rows.indexOf(active);
			const aRect = active ? active.getBoundingClientRect() : null;
			const lRect = list ? list.getBoundingClientRect() : null;
			return {
				bg: getComputedStyle(m).backgroundColor,
				rowHeight: rects[0] ? rects[0].height : 0,
				anyOverlap,
				activeIdx,
				activeTitle: active ? active.querySelector(".launch-mention-title").textContent : "",
				activeInView: !!(aRect && lRect && aRect.top >= lRect.top - 1 && aRect.bottom <= lRect.bottom + 1),
			};
		})())`)
		var mc struct {
			BG           string  `json:"bg"`
			RowHeight    float64 `json:"rowHeight"`
			AnyOverlap   bool    `json:"anyOverlap"`
			ActiveIdx    int     `json:"activeIdx"`
			ActiveTitle  string  `json:"activeTitle"`
			ActiveInView bool    `json:"activeInView"`
		}
		if err := json.Unmarshal([]byte(mentionCheck), &mc); err != nil {
			t.Fatal(err)
		}
		if mc.BG == "" || mc.BG == "rgba(0, 0, 0, 0)" || mc.BG == "transparent" {
			t.Fatalf("expected opaque @mention background, got %q", mc.BG)
		}
		if mc.AnyOverlap || mc.RowHeight < 36 {
			t.Fatalf("expected non-overlapping @mention rows >= 36px, got height=%.1f overlap=%v", mc.RowHeight, mc.AnyOverlap)
		}
		if mc.ActiveIdx != 5 || !mc.ActiveInView {
			t.Fatalf("expected arrow-key nav to land visibly on idx 5, got %+v", mc)
		}
		dispatchKey("Enter", 13)
		waitJS(t, ws, `document.getElementById("launch-mentions").hidden && document.getElementById("launch-selected-tray").textContent.includes(`+fmt.Sprintf("%q", mc.ActiveTitle)+`)`)

		// B. Harness dropdown opens DOWN below trigger, never overlaps .topbar, and supports ArrowDown + Enter.
		evalJS(t, ws, `document.getElementById("launch-harness-trigger").click()`)
		waitJS(t, ws, `!document.getElementById("launch-pop-harness").hidden`)
		harnessGeom := evalJS(t, ws, `JSON.stringify((() => {
			const pop = document.getElementById("launch-pop-harness").getBoundingClientRect();
			const trig = document.getElementById("launch-harness-trigger").getBoundingClientRect();
			const nav = document.querySelector(".topbar").getBoundingClientRect();
			return {
				opensDown: pop.top >= trig.bottom,
				overlapsNav: pop.top < nav.bottom,
				clippedTop: pop.top < 0,
				initialHarness: document.getElementById("launch-harness-label").textContent,
			};
		})())`)
		var hg struct {
			OpensDown      bool   `json:"opensDown"`
			OverlapsNav    bool   `json:"overlapsNav"`
			ClippedTop     bool   `json:"clippedTop"`
			InitialHarness string `json:"initialHarness"`
		}
		if err := json.Unmarshal([]byte(harnessGeom), &hg); err != nil {
			t.Fatal(err)
		}
		if !hg.OpensDown || hg.OverlapsNav || hg.ClippedTop {
			t.Fatalf("harness dropdown must open downward without overlapping menu: %+v", hg)
		}
		dispatchKey("ArrowDown", 40)
		dispatchKey("Enter", 13)
		waitJS(t, ws, `document.getElementById("launch-pop-harness").hidden && document.getElementById("launch-harness-label").textContent !== `+fmt.Sprintf("%q", hg.InitialHarness))

		// Switch back to Claude Code to test observed + curated model options.
		evalJS(t, ws, `(() => {
			document.getElementById("launch-harness-trigger").click();
			const btn = Array.from(document.querySelectorAll("#launch-harnesses button.launch-hbtn")).find((b) => b.textContent.includes("Claude Code"));
			if (btn) btn.click();
		})()`)
		waitJS(t, ws, `document.getElementById("launch-harness-label").textContent === "Claude Code"`)

		// C. Workspace dropdown opens DOWN below trigger.
		evalJS(t, ws, `document.getElementById("launch-ws-trigger").click()`)
		waitJS(t, ws, `!document.getElementById("launch-pop-ws").hidden`)
		if evalJS(t, ws, `(() => { const p = document.getElementById("launch-pop-ws").getBoundingClientRect(); const tr = document.getElementById("launch-ws-trigger").getBoundingClientRect(); return String(p.top >= tr.bottom); })()`) != "true" {
			t.Fatalf("workspace dropdown should open downward below trigger")
		}

		// D. Options popover opens DOWN, allows selecting model from dropdown (keyboard & click) AND free text, with layered Escape.
		evalJS(t, ws, `document.getElementById("launch-opt-trigger").click()`)
		waitJS(t, ws, `!document.getElementById("launch-pop-opt").hidden`)
		if evalJS(t, ws, `(() => { const p = document.getElementById("launch-pop-opt").getBoundingClientRect(); const tr = document.getElementById("launch-opt-trigger").getBoundingClientRect(); return String(p.top >= tr.bottom); })()`) != "true" {
			t.Fatalf("options popover should open downward below trigger")
		}
		evalJS(t, ws, `document.getElementById("launch-model-toggle").click()`)
		waitJS(t, ws, `!document.getElementById("launch-model-menu").hidden && document.getElementById("launch-model-menu").textContent.includes("claude-opus-4-6") && document.getElementById("launch-model-menu").textContent.includes("sonnet")`)

		// ArrowDown from Harness default (idx 0) -> first observed model (idx 1), Enter selects it.
		dispatchKey("ArrowDown", 40)
		dispatchKey("Enter", 13)
		waitJS(t, ws, `document.getElementById("launch-model-menu").hidden && document.getElementById("launch-model").value !== "" && document.getElementById("launch-cmd-preview").textContent.includes("--model " + document.getElementById("launch-model").value)`)

		// Free text custom model typing updates command preview immediately.
		evalJS(t, ws, `(() => {
			const m = document.getElementById("launch-model");
			m.focus();
			m.value = "claude-custom-preview-99";
			m.dispatchEvent(new Event("input", {bubbles:true}));
		})()`)
		waitJS(t, ws, `!document.getElementById("launch-model-menu").hidden && document.getElementById("launch-model-menu").textContent.includes('Use "claude-custom-preview-99"') && document.getElementById("launch-cmd-preview").textContent.includes("--model claude-custom-preview-99")`)

		// First Escape closes only the model dropdown (Options popover stays open); second Escape closes Options popover.
		dispatchKey("Escape", 27)
		waitJS(t, ws, `document.getElementById("launch-model-menu").hidden && !document.getElementById("launch-pop-opt").hidden`)
		dispatchKey("Escape", 27)
		waitJS(t, ws, `document.getElementById("launch-pop-opt").hidden`)

		// Re-open Options and clear model back to Harness default.
		evalJS(t, ws, `document.getElementById("launch-opt-trigger").click(); document.getElementById("launch-model-clear").click()`)
		waitJS(t, ws, `document.getElementById("launch-model").value === "" && document.getElementById("launch-opt-label").textContent === "Options"`)
	})
}

func TestCloudLaunchHistoryCollapseAndTitleAlignment(t *testing.T) {
	requireChrome(t)

	dir := t.TempDir()
	srv, err := New(Config{
		Token:      testToken,
		MediaKey:   testMediaKey,
		Storage:    "local",
		LocalDir:   dir,
		OwnerEmail: testOwner,
		Team:       testMember,
		ServeMCP:   "1",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })
	ctx := context.Background()

	aliceP, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	launchKey, _, err := srv.accounts.CreateKey(ctx, aliceP, "alice-launch", []string{tenant.ScopeRead, tenant.ScopeWrite, tenant.ScopeLaunch})
	if err != nil {
		t.Fatal(err)
	}

	postBearer := func(path string, payload any) (int, string) {
		t.Helper()
		b, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequest(http.MethodPost, ts.URL+path, bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+launchKey)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, readBody(t, resp)
	}

	// Seed 2 sessions across 2 workspaces so Quick Resume and Workspace chips both render.
	for _, s := range []struct {
		sid, conv, title, ws string
	}{
		{"claude-agent-ui-1", "ui-1", "Short", "/Users/alice/app"},
		{"claude-agent-ui-2", "ui-2", "Fix login redirect edge case", "/Users/alice/other-repo"},
	} {
		code, body := postBearer("/runs/reconcile", contract.ReconcileRequest{
			Hostname: "alice-mbp",
			Sessions: []contract.ReconcileSession{{
				Harness: "claude", SessionID: s.sid, ConversationID: s.conv, SessionTitle: s.title,
				Workspace: s.ws, Hostname: "alice-mbp", CreateMissingRuns: true,
				Runs: []contract.ReconcileRun{{
					Prompt: s.title, Model: "claude-sonnet-4-6", CreateIfMissing: true, Finalized: true,
					Steps: []contract.ReconcileStep{{Key: "s1", Kind: "thought", Text: "ok", Status: "ok"}},
				}},
			}},
		})
		if code != http.StatusOK {
			t.Fatalf("seed %s got %d: %s", s.sid, code, body)
		}
	}

	createJob := func(prompt string) string {
		t.Helper()
		code, body := postBearer("/app/launch", createLaunchBody{
			Hostname:  "alice-mbp",
			Harness:   "claude",
			Workspace: "/Users/alice/app",
			Prompt:    prompt,
		})
		if code != http.StatusCreated {
			t.Fatalf("create launch %q got %d: %s", prompt, code, body)
		}
		var out struct {
			Launch tenant.SessionLaunchJob `json:"launch"`
		}
		if err := json.Unmarshal([]byte(body), &out); err != nil {
			t.Fatal(err)
		}
		return out.Launch.ID
	}

	failedID := createJob("Short fail")
	completedID := createJob("Completed refactor task")
	runningID := createJob("Run")
	if code, body := postBearer("/sessions/launches/claim", claimLaunchesBody{Hostname: "alice-mbp", Limit: 10}); code != http.StatusOK {
		t.Fatalf("claim got %d: %s", code, body)
	}
	if code, body := postBearer("/sessions/launches/"+failedID+"/status", tenant.UpdateSessionLaunchStatusInput{
		Status:     tenant.LaunchStatusFailed,
		Error:      "claude binary exited with status 1",
		OutputTail: "Error: API token expired",
	}); code != http.StatusOK {
		t.Fatalf("mark failed got %d: %s", code, body)
	}
	if code, body := postBearer("/sessions/launches/"+completedID+"/status", tenant.UpdateSessionLaunchStatusInput{
		Status:     tenant.LaunchStatusCompleted,
		OutputTail: "All done",
	}); code != http.StatusOK {
		t.Fatalf("mark completed got %d: %s", code, body)
	}
	if code, body := postBearer("/sessions/launches/"+runningID+"/status", tenant.UpdateSessionLaunchStatusInput{
		Status: tenant.LaunchStatusRunning,
		PID:    9999,
	}); code != http.StatusOK {
		t.Fatalf("mark running got %d: %s", code, body)
	}
	_ = createJob("Very long pending launch prompt that should cleanly left-align and truncate with ellipsis when horizontal space is constrained in the launches list")

	port, ws, logBuf := launchChrome(t, append([]string{"--force-device-scale-factor=1"}, devToolsLoopbackArgs()...)...)
	setChromeWindow(t, port, ws, 1366, 900)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/launch"})
	time.Sleep(250 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.querySelectorAll("#launch-history .launch-job").length === 4`)

	// 1. All launches (including failed, running, completed, pending) must start collapsed by default.
	initialJSON := evalJS(t, ws, `JSON.stringify({
		total: document.querySelectorAll("#launch-history .launch-job").length,
		expandedPanels: document.querySelectorAll("#launch-history .launch-job-exp").length,
		expandedToggles: Array.from(document.querySelectorAll("#launch-history .launch-job-toggle")).filter((b) => b.getAttribute("aria-expanded") !== "false").length,
		statuses: Array.from(document.querySelectorAll("#launch-history .launch-job")).map((el) => ({
			status: (el.querySelector(".launch-badge") && el.querySelector(".launch-badge").textContent) || "",
			expanded: el.querySelector(".launch-job-toggle").getAttribute("aria-expanded"),
			hasExp: !!el.querySelector(".launch-job-exp")
		}))
	})`)
	var initial struct {
		Total           int `json:"total"`
		ExpandedPanels  int `json:"expandedPanels"`
		ExpandedToggles int `json:"expandedToggles"`
		Statuses        []struct {
			Status   string `json:"status"`
			Expanded string `json:"expanded"`
			HasExp   bool   `json:"hasExp"`
		} `json:"statuses"`
	}
	if err := json.Unmarshal([]byte(initialJSON), &initial); err != nil {
		t.Fatal(err)
	}
	if initial.Total != 4 || initial.ExpandedPanels != 0 || initial.ExpandedToggles != 0 {
		t.Fatalf("expected all 4 launches collapsed by default, got %+v", initial)
	}

	// 2. Clicking a failed launch expands it (showing error details), and clicking again collapses it.
	evalJS(t, ws, `(() => {
		const row = Array.from(document.querySelectorAll("#launch-history .launch-job")).find((j) => j.textContent.includes("Short fail"));
		row.querySelector(".launch-job-toggle").click();
	})()`)
	waitJS(t, ws, `(() => {
		const row = Array.from(document.querySelectorAll("#launch-history .launch-job")).find((j) => j.textContent.includes("Short fail"));
		return !!row && row.querySelector(".launch-job-toggle").getAttribute("aria-expanded") === "true" && !!row.querySelector(".launch-job-exp") && row.querySelector(".launch-job-exp").textContent.includes("claude binary exited with status 1");
	})()`)
	evalJS(t, ws, `(() => {
		const row = Array.from(document.querySelectorAll("#launch-history .launch-job")).find((j) => j.textContent.includes("Short fail"));
		row.querySelector(".launch-job-toggle").click();
	})()`)
	waitJS(t, ws, `(() => {
		const row = Array.from(document.querySelectorAll("#launch-history .launch-job")).find((j) => j.textContent.includes("Short fail"));
		return !!row && row.querySelector(".launch-job-toggle").getAttribute("aria-expanded") === "false" && !row.querySelector(".launch-job-exp");
	})()`)

	// 3. Submitting a new launch also leaves launches collapsed by default, and it can be expanded/collapsed.
	evalJS(t, ws, `(() => {
		const ta = document.getElementById("launch-prompt");
		ta.value = "Newly submitted launch";
		ta.dispatchEvent(new Event("input", {bubbles:true}));
		document.getElementById("launch-submit").click();
	})()`)
	waitJS(t, ws, `document.querySelectorAll("#launch-history .launch-job").length === 5`)
	afterSubmitExp := evalJS(t, ws, `String(document.querySelectorAll("#launch-history .launch-job-exp").length)`)
	if afterSubmitExp != "0" {
		t.Fatalf("expected newly submitted launch to start collapsed by default, got %s expanded panels", afterSubmitExp)
	}
	evalJS(t, ws, `(() => {
		const row = Array.from(document.querySelectorAll("#launch-history .launch-job")).find((j) => j.textContent.includes("Newly submitted launch"));
		row.querySelector(".launch-job-toggle").click();
	})()`)
	waitJS(t, ws, `(() => {
		const row = Array.from(document.querySelectorAll("#launch-history .launch-job")).find((j) => j.textContent.includes("Newly submitted launch"));
		return !!row && row.querySelector(".launch-job-toggle").getAttribute("aria-expanded") === "true" && !!row.querySelector(".launch-job-exp");
	})()`)
	evalJS(t, ws, `(() => {
		const row = Array.from(document.querySelectorAll("#launch-history .launch-job")).find((j) => j.textContent.includes("Newly submitted launch"));
		row.querySelector(".launch-job-toggle").click();
	})()`)
	waitJS(t, ws, `(() => {
		const row = Array.from(document.querySelectorAll("#launch-history .launch-job")).find((j) => j.textContent.includes("Newly submitted launch"));
		return !!row && row.querySelector(".launch-job-toggle").getAttribute("aria-expanded") === "false" && !row.querySelector(".launch-job-exp");
	})()`)

	// 4. Verify titles and row toggles are left-aligned (not centered by global button CSS).
	geomJSON := evalJS(t, ws, `JSON.stringify((() => {
		const colRect = document.querySelector(".launch-col").getBoundingClientRect();
		const h1Rect = document.querySelector(".launch-top h1").getBoundingClientRect();
		const histH2Rect = document.querySelector(".launch-hist-head h2").getBoundingClientRect();
		const jobs = Array.from(document.querySelectorAll("#launch-history .launch-job")).map((el) => {
			const tog = el.querySelector(".launch-job-toggle");
			const caret = tog.firstElementChild;
			const badge = tog.querySelector(".launch-badge");
			const prompt = tog.querySelector(".launch-job-prompt-inline");
			const togR = tog.getBoundingClientRect();
			const caretR = caret.getBoundingClientRect();
			const badgeR = badge.getBoundingClientRect();
			const promptR = prompt.getBoundingClientRect();
			const cs = getComputedStyle(tog);
			const pcs = getComputedStyle(prompt);
			return {
				text: prompt.textContent,
				justify: cs.justifyContent,
				textAlign: pcs.textAlign,
				caretOffsetFromTogLeft: Math.round(caretR.left - togR.left),
				promptGapFromBadge: Math.round(promptR.left - badgeR.right),
				caretLeft: Math.round(caretR.left),
				promptLeft: Math.round(promptR.left),
				togMidX: Math.round(togR.left + togR.width / 2),
			};
		});
		const qbtns = Array.from(document.querySelectorAll("#launch-quick-grid .launch-qbtn")).map((b) => {
			const cs = getComputedStyle(b);
			const br = b.getBoundingClientRect();
			const tr = b.querySelector(".launch-qbtn-title").getBoundingClientRect();
			return {
				justify: cs.justifyContent,
				textAlign: getComputedStyle(b.querySelector(".launch-qbtn-title")).textAlign,
				titleOffsetFromBtnLeft: Math.round(tr.left - br.left),
			};
		});
		const cmdTog = document.getElementById("launch-cmd-toggle");
		const cmdJustify = getComputedStyle(cmdTog).justifyContent;
		document.getElementById("launch-ws-trigger").click();
		const wsChips = Array.from(document.querySelectorAll("#launch-ws-chips .launch-ws-chip")).map((b) => {
			const cs = getComputedStyle(b);
			return { display: cs.display, justify: cs.justifyContent, textAlign: cs.textAlign };
		});
		document.getElementById("launch-ws-trigger").click();
		return {
			colLeft: Math.round(colRect.left),
			h1Left: Math.round(h1Rect.left),
			histH2Left: Math.round(histH2Rect.left),
			jobs,
			qbtns,
			cmdJustify,
			wsChips,
		};
	})())`)
	var geom struct {
		ColLeft    int `json:"colLeft"`
		H1Left     int `json:"h1Left"`
		HistH2Left int `json:"histH2Left"`
		Jobs       []struct {
			Text                   string `json:"text"`
			Justify                string `json:"justify"`
			TextAlign              string `json:"textAlign"`
			CaretOffsetFromTogLeft int    `json:"caretOffsetFromTogLeft"`
			PromptGapFromBadge     int    `json:"promptGapFromBadge"`
			CaretLeft              int    `json:"caretLeft"`
			PromptLeft             int    `json:"promptLeft"`
			TogMidX                int    `json:"togMidX"`
		} `json:"jobs"`
		Qbtns []struct {
			Justify                string `json:"justify"`
			TextAlign              string `json:"textAlign"`
			TitleOffsetFromBtnLeft int    `json:"titleOffsetFromBtnLeft"`
		} `json:"qbtns"`
		CmdJustify string `json:"cmdJustify"`
		WSChips    []struct {
			Display   string `json:"display"`
			Justify   string `json:"justify"`
			TextAlign string `json:"textAlign"`
		} `json:"wsChips"`
	}
	if err := json.Unmarshal([]byte(geomJSON), &geom); err != nil {
		t.Fatal(err)
	}
	if absInt(geom.H1Left-geom.ColLeft) > 2 || absInt(geom.HistH2Left-geom.ColLeft) > 2 {
		t.Fatalf("headings not left-aligned with column: col=%d h1=%d h2=%d", geom.ColLeft, geom.H1Left, geom.HistH2Left)
	}
	if len(geom.Jobs) != 5 {
		t.Fatalf("expected 5 jobs in geometry check, got %d", len(geom.Jobs))
	}
	isStartJustify := func(v string) bool {
		return v == "flex-start" || v == "flow-start" || v == "start" || v == "left"
	}
	firstCaretLeft := geom.Jobs[0].CaretLeft
	for _, j := range geom.Jobs {
		if !isStartJustify(j.Justify) || j.TextAlign != "left" {
			t.Errorf("launch row %q not left-aligned: justify=%q textAlign=%q", j.Text, j.Justify, j.TextAlign)
		}
		if j.CaretOffsetFromTogLeft > 2 {
			t.Errorf("launch row %q caret offset from toggle left=%dpx (want <=2px, centered?)", j.Text, j.CaretOffsetFromTogLeft)
		}
		if absInt(j.CaretLeft-firstCaretLeft) > 1 {
			t.Errorf("launch row %q caret left=%dpx differs from row 0 (%dpx)", j.Text, j.CaretLeft, firstCaretLeft)
		}
		if j.PromptGapFromBadge < 0 || j.PromptGapFromBadge > 12 {
			t.Errorf("launch row %q prompt gap from status badge=%dpx (want 0..12px)", j.Text, j.PromptGapFromBadge)
		}
		if j.PromptLeft >= j.TogMidX {
			t.Errorf("launch row %q prompt starts at %dpx >= toggle midpoint %dpx (not left-aligned)", j.Text, j.PromptLeft, j.TogMidX)
		}
	}
	for i, q := range geom.Qbtns {
		if !isStartJustify(q.Justify) || q.TextAlign != "left" {
			t.Errorf("quick resume card %d not left-aligned: %+v", i, q)
		}
	}
	if !isStartJustify(geom.CmdJustify) {
		t.Errorf("command preview toggle not left-aligned: justify=%q", geom.CmdJustify)
	}
	for i, w := range geom.WSChips {
		if w.TextAlign != "left" || (w.Display != "block" && w.Justify != "space-between" && !isStartJustify(w.Justify)) {
			t.Errorf("workspace chip %d not left-aligned: %+v", i, w)
		}
	}
}

func absInt(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

func TestCloudLaunchSessionAndRunLinksBrowser(t *testing.T) {
	requireChrome(t)

	dir := t.TempDir()
	srv, err := New(Config{
		Token:      testToken,
		MediaKey:   testMediaKey,
		Storage:    "local",
		LocalDir:   dir,
		OwnerEmail: testOwner,
		Team:       testMember,
		ServeMCP:   "1",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })
	ctx := context.Background()

	aliceP, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	aliceKey, _, err := srv.accounts.CreateKey(ctx, aliceP, "alice-launch-links", []string{tenant.ScopeRead, tenant.ScopeWrite, tenant.ScopeLaunch})
	if err != nil {
		t.Fatal(err)
	}

	postBearer := func(path string, payload any) (int, string, http.Header) {
		t.Helper()
		b, _ := json.Marshal(payload)
		req, _ := http.NewRequest(http.MethodPost, ts.URL+path, bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer "+aliceKey)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(raw), resp.Header
	}

	// 1. Seed a resumable session on alice-mbp and a context run.
	code, body, _ := postBearer("/runs/reconcile", contract.ReconcileRequest{
		Hostname: "alice-mbp",
		Sessions: []contract.ReconcileSession{{
			Harness: "claude", SessionID: "claude-agent-link-res-1", ConversationID: "link-res-1",
			SessionTitle: "Auth middleware cleanup", Workspace: "/Users/alice/app", Hostname: "alice-mbp",
			CreateMissingRuns: true,
			Runs: []contract.ReconcileRun{{
				Prompt: "Clean up auth middleware", Model: "claude-sonnet-4-6", CreateIfMissing: true, Finalized: true,
				Steps: []contract.ReconcileStep{{Key: "s1", Kind: "thought", Text: "cleaned", Status: "ok"}},
			}},
		}},
	})
	if code != http.StatusOK {
		t.Fatalf("seed reconcile got %d: %s", code, body)
	}

	// 2. Create a fresh launch job with MCP context and link it via OTLP step23.launch_id.
	code, body, _ = postBearer("/app/launch", createLaunchBody{
		Hostname:        "alice-mbp",
		Harness:         "claude",
		Workspace:       "/Users/alice/app",
		Prompt:          "Verify checkout retries",
		ContextSessions: []string{"claude-agent-link-res-1"},
		ForceNewWithMCP: true,
	})
	if code != http.StatusCreated {
		t.Fatalf("create mcp launch got %d: %s", code, body)
	}
	var mcpOut struct {
		Launch tenant.SessionLaunchJob `json:"launch"`
	}
	if err := json.Unmarshal([]byte(body), &mcpOut); err != nil {
		t.Fatal(err)
	}

	// Simulate the launched CLI hook sending OTLP trace carrying step23.launch_id!
	otlpBody := fmt.Sprintf(`{"resourceSpans":[{"resource":{"attributes":[
		{"key":"step23.session_id","value":{"stringValue":"claude-agent-launched-live-1"}},
		{"key":"step23.launch_id","value":{"stringValue":%q}},
		{"key":"gen_ai.client.name","value":{"stringValue":"claude"}},
		{"key":"step23.hostname","value":{"stringValue":"alice-mbp"}},
		{"key":"step23.workspace","value":{"stringValue":"/Users/alice/app"}}
	]},"scopeSpans":[{"spans":[{
		"traceId":"0102030405060708090a0b0c0d0e0f21",
		"spanId":"0102030405060721",
		"name":"gen_ai.client.hook.UserPromptSubmit",
		"startTimeUnixNano":"%d",
		"endTimeUnixNano":"%d",
		"attributes":[
			{"key":"gen_ai.client.hook.event","value":{"stringValue":"UserPromptSubmit"}},
			{"key":"gen_ai.input.messages","value":{"stringValue":"Verify checkout retries"}}
		]
	}]}]}]}`, mcpOut.Launch.ID, time.Now().UnixNano(), time.Now().Add(time.Second).UnixNano())
	otlpReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/traces", strings.NewReader(otlpBody))
	otlpReq.Header.Set("Authorization", "Bearer "+aliceKey)
	otlpReq.Header.Set("Content-Type", "application/json")
	otlpResp, err := http.DefaultClient.Do(otlpReq)
	if err != nil {
		t.Fatal(err)
	}
	otlpRaw, _ := io.ReadAll(otlpResp.Body)
	otlpResp.Body.Close()
	if otlpResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /v1/traces got %d: %s", otlpResp.StatusCode, string(otlpRaw))
	}
	launchedRunID := strings.TrimSpace(otlpResp.Header.Get("X-Step23-Run-Id"))
	stepURL := strings.TrimSpace(otlpResp.Header.Get("X-Step23-Step-Url"))
	if launchedRunID == "" || !strings.Contains(stepURL, "/s/") {
		t.Fatalf("expected run id & /s/ share URL from OTLP, got run=%q stepURL=%q", launchedRunID, stepURL)
	}
	shareID := stepURL[strings.LastIndex(stepURL, "/s/")+3:]

	// 3. Also create a native resume job (pending) to verify Session link appears immediately.
	code, body, _ = postBearer("/app/launch", createLaunchBody{
		Hostname:        "alice-mbp",
		Harness:         "claude",
		Workspace:       "/Users/alice/app",
		Prompt:          "Follow up on auth middleware",
		ContextSessions: []string{"claude-agent-link-res-1"},
	})
	if code != http.StatusCreated {
		t.Fatalf("create resume launch got %d: %s", code, body)
	}

	// Verify /app/launch/data JSON contains resolved session_id, run_id, and share_id.
	dataReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/launch/data", nil)
	dataReq.Header.Set("Authorization", "Bearer "+aliceKey)
	dataResp, err := http.DefaultClient.Do(dataReq)
	if err != nil {
		t.Fatal(err)
	}
	dataRaw, _ := io.ReadAll(dataResp.Body)
	dataResp.Body.Close()
	if dataResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /app/launch/data got %d: %s", dataResp.StatusCode, string(dataRaw))
	}
	var payload struct {
		Launches []tenant.SessionLaunchJob `json:"launches"`
	}
	if err := json.Unmarshal(dataRaw, &payload); err != nil {
		t.Fatal(err)
	}
	byPrompt := map[string]tenant.SessionLaunchJob{}
	for _, j := range payload.Launches {
		byPrompt[j.Prompt] = j
	}
	if got := byPrompt["Verify checkout retries"]; got.SessionID != "claude-agent-launched-live-1" || got.RunID != launchedRunID || got.ShareID != shareID {
		t.Fatalf("OTLP-linked cloud launch mismatch: %+v (want run=%s share=%s)", got, launchedRunID, shareID)
	}
	if got := byPrompt["Follow up on auth middleware"]; got.SessionID != "claude-agent-link-res-1" {
		t.Fatalf("resume cloud launch missing session_id: %+v", got)
	}

	// 4. Verify in real headless Chrome: collapsed row links, expanded links + context links,
	//    composer chip link, + Context drawer link (without toggling checkbox), and click-through!
	port, ws, logBuf := launchChrome(t, append([]string{"--force-device-scale-factor=1"}, devToolsLoopbackArgs()...)...)
	setChromeWindow(t, port, ws, 1366, 900)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/launch?session=claude-agent-link-res-1"})
	time.Sleep(250 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.querySelectorAll("#launch-history .launch-job").length === 2`)

	// Check composer attached context chip has link to /app/sessions/claude-agent-link-res-1.
	chipHref := evalJS(t, ws, `(() => {
		const a = document.querySelector("#launch-selected-tray a.launch-sel-chip-link");
		return a ? a.getAttribute("href") : "";
	})()`)
	if chipHref != "/app/sessions/claude-agent-link-res-1" {
		t.Fatalf("expected composer context chip link /app/sessions/claude-agent-link-res-1, got %q", chipHref)
	}

	// Check + Context drawer has ↗ link that does not toggle checkbox when inspected.
	evalJS(t, ws, `document.getElementById("launch-ctx-trigger").click()`)
	waitJS(t, ws, `!document.getElementById("launch-drawer-bg").hidden && document.querySelectorAll("#launch-picker-list a.launch-ctx-open").length >= 1`)
	drawerHref := evalJS(t, ws, `(() => {
		const a = document.querySelector("#launch-picker-list a.launch-ctx-open");
		return a ? a.getAttribute("href") : "";
	})()`)
	if !strings.HasPrefix(drawerHref, "/app/sessions/") {
		t.Fatalf("expected drawer open link to /app/sessions/..., got %q", drawerHref)
	}
	evalJS(t, ws, `document.getElementById("launch-drawer-close").click()`)

	// Check collapsed launch row shows BOTH Session -> and Run -> links for the OTLP-linked job,
	// and expanded details show Open session ->, Open run ->, and Context links.
	linksJSON := evalJS(t, ws, `JSON.stringify((() => {
		const findRow = () => Array.from(document.querySelectorAll("#launch-history .launch-job")).find((j) => j.textContent.includes("Verify checkout retries"));
		const rowBefore = findRow();
		const sA = rowBefore.querySelector('.launch-job-right a[data-launch-link="session"]');
		const rA = rowBefore.querySelector('.launch-job-right a[data-launch-link="run"]');
		rowBefore.querySelector(".launch-job-toggle").click();
		const rowAfter = findRow();
		const exp = rowAfter && rowAfter.querySelector(".launch-job-exp");
		const expS = exp && exp.querySelector('a[data-launch-link="session"]');
		const expR = exp && exp.querySelector('a[data-launch-link="run"]');
		const ctxA = exp && exp.querySelector('a[data-launch-context-link]');
		return {
			rowSession: sA ? sA.getAttribute("href") : "",
			rowRun: rA ? rA.getAttribute("href") : "",
			expSession: expS ? expS.getAttribute("href") : "",
			expRun: expR ? expR.getAttribute("href") : "",
			ctxHref: ctxA ? ctxA.getAttribute("href") : "",
			overflowX: document.documentElement.scrollWidth > window.innerWidth,
		};
	})())`)
	var gotLinks struct {
		RowSession string `json:"rowSession"`
		RowRun     string `json:"rowRun"`
		ExpSession string `json:"expSession"`
		ExpRun     string `json:"expRun"`
		CtxHref    string `json:"ctxHref"`
		OverflowX  bool   `json:"overflowX"`
	}
	if err := json.Unmarshal([]byte(linksJSON), &gotLinks); err != nil {
		t.Fatal(err)
	}
	wantSess := "/app/sessions/claude-agent-launched-live-1"
	wantRun := "/s/" + shareID
	if gotLinks.RowSession != wantSess || gotLinks.ExpSession != wantSess {
		t.Fatalf("session link mismatch: %+v (want %s)", gotLinks, wantSess)
	}
	if gotLinks.RowRun != wantRun || gotLinks.ExpRun != wantRun {
		t.Fatalf("run link mismatch: %+v (want %s)", gotLinks, wantRun)
	}
	if gotLinks.CtxHref != "/app/sessions/claude-agent-link-res-1" {
		t.Fatalf("expanded context link mismatch: %+v", gotLinks)
	}
	if gotLinks.OverflowX {
		t.Fatalf("unexpected horizontal overflow on /app/launch with session/run links")
	}

	// Click the Run -> link and verify real navigation lands on the step replay page!
	evalJS(t, ws, `(() => {
		const row = Array.from(document.querySelectorAll("#launch-history .launch-job")).find((j) => j.textContent.includes("Verify checkout retries"));
		row.querySelector('.launch-job-right a[data-launch-link="run"]').click();
	})()`)
	waitJS(t, ws, `location.pathname === `+fmt.Sprintf("%q", wantRun))
}
