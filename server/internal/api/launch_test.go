package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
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
	aliceKey, _, err := srv.accounts.CreateKey(ctx, aliceP, "alice-daemon", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	bobKey, _, err := srv.accounts.CreateKey(ctx, bobP, "bob-daemon", []string{tenant.ScopeRead, tenant.ScopeWrite})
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
