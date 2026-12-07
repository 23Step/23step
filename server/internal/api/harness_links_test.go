package api

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestResolveLiveHarnessLink(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		harness   string
		sessionID string
		convID    string
		workspace string
		isMine    bool
		want      LiveHarnessLink
	}{
		{
			name:      "cursor local workspace encodes spaces and special chars",
			harness:   "cursor",
			sessionID: "cursor-agent-abc123",
			convID:    "abc123",
			workspace: "/Users/alice/My Projects/23step #1/",
			isMine:    true,
			want: LiveHarnessLink{
				ID:    "cursor",
				Label: "Cursor",
				URL:   "cursor://file/Users/alice/My%20Projects/23step%20%231",
				Scope: "local",
			},
		},
		{
			name:      "cursor cloud agent available to owner and teammates",
			harness:   "cursor",
			sessionID: "cursor-agent-bc-e39a7c9c-5321-47a5-9440-7783e721d04f",
			convID:    "bc-e39a7c9c-5321-47a5-9440-7783e721d04f",
			isMine:    false,
			want: LiveHarnessLink{
				ID:     "cursor",
				Label:  "Cursor",
				URL:    "cursor://anysphere.cursor-deeplink/background-agent?bcId=bc-e39a7c9c-5321-47a5-9440-7783e721d04f",
				WebURL: "https://cursor.com/agents/bc-e39a7c9c-5321-47a5-9440-7783e721d04f",
				Scope:  "cloud",
			},
		},
		{
			name:      "cursor local hidden for non-owner",
			harness:   "cursor",
			sessionID: "cursor-agent-local-1",
			workspace: "/Users/alice/secret-repo",
			isMine:    false,
			want:      LiveHarnessLink{},
		},
		{
			name:      "codex thread deep link plus cli resume command",
			harness:   "codex",
			sessionID: "codex-agent-019abc12-3456-7890-abcd-ef0123456789",
			convID:    "019abc12-3456-7890-abcd-ef0123456789",
			workspace: "/Users/alice/23step.com",
			isMine:    true,
			want: LiveHarnessLink{
				ID:    "codex",
				Label: "Codex",
				URL:   "codex://threads/019abc12-3456-7890-abcd-ef0123456789",
				CLI:   "cd '/Users/alice/23step.com' && codex resume 019abc12-3456-7890-abcd-ef0123456789",
				Scope: "local",
			},
		},
		{
			name:      "codex workspace without conversation id",
			harness:   "codex",
			workspace: "/Users/alice/repo",
			isMine:    true,
			want: LiveHarnessLink{
				ID:    "codex",
				Label: "Codex",
				URL:   "codex://threads/new?path=%2FUsers%2Falice%2Frepo",
				CLI:   "cd '/Users/alice/repo' && codex",
				Scope: "local",
			},
		},
		{
			name:      "claude code local desktop uri plus resume cli",
			harness:   "claude-code",
			sessionID: "claude-agent-550e8400-e29b-41d4-a716-446655440000",
			convID:    "550e8400-e29b-41d4-a716-446655440000",
			workspace: "/Users/alice/app",
			isMine:    true,
			want: LiveHarnessLink{
				ID:    "claude",
				Label: "Claude Code",
				URL:   "claude://",
				CLI:   "cd '/Users/alice/app' && claude --resume 550e8400-e29b-41d4-a716-446655440000",
				Scope: "local",
			},
		},
		{
			name:      "claude code cloud session",
			harness:   "claude",
			convID:    "session_011234abc",
			isMine:    false,
			want: LiveHarnessLink{
				ID:     "claude",
				Label:  "Claude Code",
				URL:    "claude://claude.ai/code/session_011234abc",
				WebURL: "https://claude.ai/code/session_011234abc",
				Scope:  "cloud",
			},
		},
		{
			name:      "antigravity from gemini reconciler with worktree workspace opens antigravity app session uri without broken agy cli",
			harness:   "gemini",
			sessionID: "gemini-agent-ffabf416-669b-486a-a124-b48256216a96",
			convID:    "ffabf416-669b-486a-a124-b48256216a96",
			workspace: "/Users/alice/.gemini/antigravity/worktrees/23Step.com/feat",
			isMine:    true,
			want: LiveHarnessLink{
				ID:    "antigravity",
				Label: "Antigravity",
				URL:   "antigravity://c/ffabf416-669b-486a-a124-b48256216a96",
				Scope: "local",
			},
		},
		{
			name:      "antigravity cli uses copyable resume command without desktop uri",
			harness:   "antigravity-cli",
			convID:    "conv-cli-77",
			workspace: "/Users/alice/repo",
			isMine:    true,
			want: LiveHarnessLink{
				ID:    "antigravity",
				Label: "Antigravity CLI",
				CLI:   "cd '/Users/alice/repo' && agy --conversation conv-cli-77",
				Scope: "local",
			},
		},
		{
			name:      "agy alias uses copyable resume command without desktop uri",
			harness:   "agy",
			convID:    "conv-agy-cli-88",
			workspace: "/Users/alice/repo",
			isMine:    true,
			want: LiveHarnessLink{
				ID:    "antigravity",
				Label: "Antigravity CLI",
				CLI:   "cd '/Users/alice/repo' && agy --conversation conv-agy-cli-88",
				Scope: "local",
			},
		},
		{
			name:      "antigravity app prefers antigravity conversation uri without agy cli fallback",
			harness:   "antigravity-app",
			convID:    "conv-app-88",
			workspace: "/Users/alice/repo",
			isMine:    true,
			want: LiveHarnessLink{
				ID:    "antigravity",
				Label: "Antigravity",
				URL:   "antigravity://c/conv-app-88",
				Scope: "local",
			},
		},
		{
			name:      "antigravity ide uses exact open-conversation uri without agy cli fallback",
			harness:   "antigravity-ide",
			convID:    "conv-ide-99",
			workspace: "/Users/alice/repo",
			isMine:    true,
			want: LiveHarnessLink{
				ID:    "antigravity",
				Label: "Antigravity IDE",
				URL:   "antigravity-ide://google.google-antigravity/open-conversation?cascadeId=conv-ide-99&path=%2Fc%2Fconv-ide-99",
				Scope: "local",
			},
		},
		{
			name:      "antigravity ide without conversation id falls back to workspace file uri",
			harness:   "antigravity-ide",
			workspace: "/Users/alice/repo",
			isMine:    true,
			want: LiveHarnessLink{
				ID:    "antigravity",
				Label: "Antigravity IDE",
				URL:   "antigravity-ide://file/Users/alice/repo",
				Scope: "local",
			},
		},
		{
			name:      "antigravity without workspace uses conversation uri without agy cli",
			harness:   "antigravity",
			convID:    "conv-agy-1",
			isMine:    true,
			want: LiveHarnessLink{
				ID:    "antigravity",
				Label: "Antigravity",
				URL:   "antigravity://c/conv-agy-1",
				Scope: "local",
			},
		},
		{
			name:    "antigravity without conversation id or workspace falls back to antigravity scheme",
			harness: "antigravity",
			isMine:  true,
			want: LiveHarnessLink{
				ID:    "antigravity",
				Label: "Antigravity",
				URL:   "antigravity://",
				Scope: "local",
			},
		},
		{
			name:      "gemini cli uses copyable resume command",
			harness:   "gemini-cli",
			convID:    "gem-sess-42",
			workspace: "/Users/alice/cli-proj",
			isMine:    true,
			want: LiveHarnessLink{
				ID:    "gemini-cli",
				Label: "Gemini CLI",
				CLI:   "cd '/Users/alice/cli-proj' && gemini --resume gem-sess-42",
				Scope: "local",
			},
		},
		{
			name:      "grok bot desktop uri",
			harness:   "grokbot",
			sessionID: "grok-agent-conv-99",
			isMine:    true,
			want: LiveHarnessLink{
				ID:    "grokbot",
				Label: "Grok Bot",
				URL:   "grokbot://",
				Scope: "local",
			},
		},
		{
			name:      "cline opens workspace in vscode",
			harness:   "openrouter",
			sessionID: "openrouter-agent-task-1",
			workspace: "C:\\Users\\alice\\repo",
			isMine:    true,
			want: LiveHarnessLink{
				ID:    "cline",
				Label: "Cline",
				URL:   "vscode://file/C:/Users/alice/repo",
				Scope: "local",
			},
		},
		{
			name:      "windsurf opens workspace",
			harness:   "windsurf",
			workspace: "/Users/alice/ws",
			isMine:    true,
			want: LiveHarnessLink{
				ID:    "windsurf",
				Label: "Windsurf",
				URL:   "windsurf://file/Users/alice/ws",
				Scope: "local",
			},
		},
		{
			name:      "zed opens workspace",
			harness:   "zed",
			workspace: "/Users/alice/zed-proj",
			isMine:    true,
			want: LiveHarnessLink{
				ID:    "zed",
				Label: "Zed",
				URL:   "zed://file/Users/alice/zed-proj",
				Scope: "local",
			},
		},
		{
			name:      "control characters in workspace are stripped safely",
			harness:   "cursor",
			workspace: "/Users/alice/bad\npath",
			isMine:    true,
			want: LiveHarnessLink{
				ID:    "cursor",
				Label: "Cursor",
				URL:   "cursor://",
				Scope: "local",
			},
		},
		{
			name:      "unknown capture source yields no harness link",
			harness:   "cdp",
			workspace: "/Users/alice/repo",
			isMine:    true,
			want:      LiveHarnessLink{},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := resolveLiveHarnessLink(tc.harness, tc.sessionID, tc.convID, tc.workspace, tc.isMine)
			if got != tc.want {
				t.Fatalf("resolveLiveHarnessLink(%q, %q, %q, %q, %t)\ngot:  %+v\nwant: %+v",
					tc.harness, tc.sessionID, tc.convID, tc.workspace, tc.isMine, got, tc.want)
			}
		})
	}
}

func TestLiveWidgetHarnessLinksEndToEnd(t *testing.T) {
	t.Parallel()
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
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	ctx := context.Background()
	pOwner, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	pMember, err := srv.accounts.PrincipalForEmail(ctx, testMember)
	if err != nil {
		t.Fatal(err)
	}

	// Create a Cursor local running session owned by testOwner.
	curRes := authed(t, ts, http.MethodPost, "/runs", `{
		"screen_w":1280,"screen_h":720,"scale":1,
		"hostname":"alice-macbook",
		"session_id":"cursor-agent-local-99",
		"conversation_id":"local-99",
		"session_title":"Cursor Auth Flow",
		"workspace":"/Users/alice/my repo",
		"prompt":"Add OAuth PKCE verification"
	}`)
	var curRun contract.CreateRunResponse
	if err := decodeJSON(t, curRes, &curRun); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertTraceEvents(ctx, pOwner, []tenant.TraceEvent{{
		ID: "ev-cur-1", RunID: curRun.RunID, Kind: "thought",
		Ts: time.Now().UTC().Format(time.RFC3339Nano), TsUnix: time.Now().UTC().UnixNano(),
		Harness: "cursor", Model: "claude-sonnet-4-5", Text: "Checking callback handler",
	}}); err != nil {
		t.Fatal(err)
	}

	// Create a Codex running session owned by testOwner.
	cdxRes := authed(t, ts, http.MethodPost, "/runs", `{
		"screen_w":1280,"screen_h":720,"scale":1,
		"hostname":"remote-linux-vm",
		"session_id":"codex-agent-019aaabbb-1111",
		"conversation_id":"019aaabbb-1111",
		"session_title":"Codex Migration",
		"workspace":"/home/ubuntu/service",
		"prompt":"Check schema migration locks"
	}`)
	var cdxRun contract.CreateRunResponse
	if err := decodeJSON(t, cdxRes, &cdxRun); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertTraceEvents(ctx, pOwner, []tenant.TraceEvent{{
		ID: "ev-cdx-1", RunID: cdxRun.RunID, Kind: "thought",
		Ts: time.Now().UTC().Format(time.RFC3339Nano), TsUnix: time.Now().UTC().UnixNano(),
		Harness: "codex", Model: "gpt-5", Text: "Inspecting advisory lock",
	}}); err != nil {
		t.Fatal(err)
	}

	// Create a completed Cursor Cloud Agent owned by testOwner.
	cloudRes := authed(t, ts, http.MethodPost, "/runs", `{
		"screen_w":1280,"screen_h":720,"scale":1,
		"session_id":"cursor-agent-bc-cloud-777",
		"conversation_id":"bc-cloud-777",
		"session_title":"Cloud Refactor",
		"prompt":"Refactor billing webhook retries"
	}`)
	var cloudRun contract.CreateRunResponse
	if err := decodeJSON(t, cloudRes, &cloudRun); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertTraceEvents(ctx, pOwner, []tenant.TraceEvent{{
		ID: "ev-cloud-1", RunID: cloudRun.RunID, Kind: "assistant_response",
		Ts: time.Now().UTC().Format(time.RFC3339Nano), TsUnix: time.Now().UTC().UnixNano(),
		Harness: "cursor", Model: "claude-sonnet-4-5", Text: "Refactored retries.",
	}}); err != nil {
		t.Fatal(err)
	}
	finResp := authed(t, ts, http.MethodPost, "/runs/"+cloudRun.RunID+"/finalize", `{}`)
	finResp.Body.Close()

	// Create a Gemini CLI running session (CLI copy-command only).
	gemRes := authed(t, ts, http.MethodPost, "/runs", `{
		"screen_w":1280,"screen_h":720,"scale":1,
		"hostname":"alice-macbook",
		"session_id":"gem-cli-session-1",
		"conversation_id":"gem-conv-55",
		"session_title":"Gemini CLI Audit",
		"workspace":"/Users/alice/cli-app",
		"prompt":"Audit Dockerfile layers"
	}`)
	var gemRun contract.CreateRunResponse
	if err := decodeJSON(t, gemRes, &gemRun); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertTraceEvents(ctx, pOwner, []tenant.TraceEvent{{
		ID: "ev-gem-1", RunID: gemRun.RunID, Kind: "thought",
		Ts: time.Now().UTC().Format(time.RFC3339Nano), TsUnix: time.Now().UTC().UnixNano(),
		Harness: "gemini-cli", Model: "gemini-2.5-pro", Text: "Reading Dockerfile",
	}}); err != nil {
		t.Fatal(err)
	}

	// Create an Antigravity Desktop App running session in an Antigravity worktree
	// (must expose antigravity:// and must NOT expose a broken `agy --conversation` CLI command).
	agyRes := authed(t, ts, http.MethodPost, "/runs", `{
		"screen_w":1280,"screen_h":720,"scale":1,
		"hostname":"alice-macbook",
		"session_id":"gemini-agent-25089147-d2cf-4b53-ae90-6f772779d862",
		"conversation_id":"25089147-d2cf-4b53-ae90-6f772779d862",
		"session_title":"Interactive Prompt Feature",
		"workspace":"/Users/alice/.gemini/antigravity/worktrees/23Step.com/interactive_prompt_feature",
		"prompt":"Build interactive prompt UI"
	}`)
	var agyRun contract.CreateRunResponse
	if err := decodeJSON(t, agyRes, &agyRun); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertTraceEvents(ctx, pOwner, []tenant.TraceEvent{{
		ID: "ev-agy-1", RunID: agyRun.RunID, Kind: "thought",
		Ts: time.Now().UTC().Format(time.RFC3339Nano), TsUnix: time.Now().UTC().UnixNano(),
		Harness: "gemini", Model: "gemini-4-carbon", Text: "Designing interactive prompt flow",
	}}); err != nil {
		t.Fatal(err)
	}

	// Create a teammate-owned local Cursor run shared to team (must NOT leak teammate's local harness link/workspace to owner).
	if err := srv.accounts.InsertRun(ctx, pMember, tenant.RunMeta{
		ID:             "11111111-2222-4333-8444-555555555555",
		OrgID:          pMember.OrgID,
		OwnerEmail:     testMember,
		Visibility:     contract.VisTeam,
		Name:           "Teammate local cursor",
		Prompt:         "Teammate task",
		SessionID:      "cursor-agent-member-1",
		ConversationID: "member-1",
		SessionTitle:   "Teammate Session",
		Workspace:      "/Users/bob/private-repo",
		Harness:        "cursor",
		Hostname:       "bob-laptop",
		CreatedAt:      time.Now().UTC().Format(time.RFC3339Nano),
		CreatedUnix:    time.Now().UTC().Unix(),
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Verify /app/live/snapshot JSON fields + non-owner privacy.
	resSnap := sessionReq(t, http.MethodGet, ts.URL+"/app/live/snapshot", "", testOwner)
	var snap livePayload
	if err := decodeJSON(t, resSnap, &snap); err != nil {
		t.Fatal(err)
	}
	byID := make(map[string]LiveAgent, len(snap.Agents))
	for _, a := range snap.Agents {
		byID[a.RunID] = a
	}
	if a := byID[curRun.RunID]; a.HarnessID != "cursor" || a.HarnessURL != "cursor://file/Users/alice/my%20repo" || a.Workspace != "/Users/alice/my repo" {
		t.Fatalf("unexpected Cursor local LiveAgent: %+v", a)
	}
	if a := byID[cdxRun.RunID]; a.HarnessID != "codex" || a.HarnessURL != "codex://threads/019aaabbb-1111" || !strings.Contains(a.HarnessCLI, "codex resume 019aaabbb-1111") {
		t.Fatalf("unexpected Codex LiveAgent: %+v", a)
	}
	if a := byID[cloudRun.RunID]; a.HarnessScope != "cloud" || a.HarnessWebURL != "https://cursor.com/agents/bc-cloud-777" || a.HarnessURL != "cursor://anysphere.cursor-deeplink/background-agent?bcId=bc-cloud-777" {
		t.Fatalf("unexpected Cursor cloud LiveAgent: %+v", a)
	}
	if a := byID[gemRun.RunID]; a.HarnessID != "gemini-cli" || a.HarnessURL != "" || !strings.Contains(a.HarnessCLI, "gemini --resume gem-conv-55") {
		t.Fatalf("unexpected Gemini CLI LiveAgent: %+v", a)
	}
	if a := byID[agyRun.RunID]; a.HarnessID != "antigravity" || a.HarnessURL != "antigravity://c/25089147-d2cf-4b53-ae90-6f772779d862" || a.HarnessCLI != "" {
		t.Fatalf("unexpected Antigravity App LiveAgent (must route to session URI and omit broken agy CLI): %+v", a)
	}
	if a, ok := byID["11111111-2222-4333-8444-555555555555"]; ok {
		if a.Workspace != "" || a.HarnessURL != "" || a.HarnessCLI != "" {
			t.Fatalf("teammate local run leaked workspace or local harness URL to viewer: %+v", a)
		}
	}

	// 2. Verify Web Live Widget renders harness links in session headers and dot popover.
	chromeArgs := []string{"--force-device-scale-factor=1", "--remote-debugging-address=127.0.0.1"}
	if ln, err := net.Listen("tcp", "127.0.0.1:9222"); err == nil {
		_ = ln.Close()
		chromeArgs = append(chromeArgs, "--remote-debugging-port=9222")
	}
	port, ws, logBuf := launchChrome(t, chromeArgs...)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name":  sessionCookie,
		"value": stepCookie(testOwner).Value,
		"url":   ts.URL,
	})
	setChromeWindow(t, port, ws, 1280, 900)
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/steps"})
	time.Sleep(500 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.querySelector("[data-agent-dock]") && document.querySelectorAll("[data-rail-dots] .agent-dot-btn").length >= 3`)

	// Hover the Cursor rail dot and verify dot popover displays Open run + Cursor ↗ link.
	evalJS(t, ws, `(function(){
		var btn = document.querySelector('[data-rail-dots] [data-run-id="`+curRun.RunID+`"]');
		if (!btn) return "missing";
		btn.dispatchEvent(new MouseEvent("mouseenter", { bubbles: true }));
		return "ok";
	})()`)
	waitJS(t, ws, `!document.querySelector("[data-dot-popover]").hidden && !document.querySelector("[data-pop-harness]").hidden`)
	saveShot(t, ws, "harness-links-web-popover.png")
	webPopInfo := evalJS(t, ws, `(function(){
		var a = document.querySelector("[data-pop-harness]");
		return JSON.stringify({
			href: a.getAttribute("href"),
			target: a.getAttribute("target") || "",
			text: a.textContent,
			id: a.getAttribute("data-harness-id")
		});
	})()`)
	wantWebPop := `{"href":"cursor://file/Users/alice/my%20repo","target":"","text":"Cursor ↗","id":"cursor"}`
	if webPopInfo != wantWebPop {
		t.Fatalf("unexpected web dot popover harness button:\ngot:  %s\nwant: %s", webPopInfo, wantWebPop)
	}

	// Expand Web Live Widget drawer and verify session header links + no horizontal overflow.
	evalJS(t, ws, `document.querySelector("[data-dock-toggle]").click()`)
	waitJS(t, ws, `document.querySelector("[data-agent-dock]").getAttribute("data-expanded") === "true"`)
	waitJS(t, ws, `!!document.querySelector('[data-session-card="cursor-agent-local-99"] [data-harness-link]')`)
	saveShot(t, ws, "harness-links-web-drawer.png")

	webDrawerInfo := evalJS(t, ws, `(function(){
		var cur = document.querySelector('[data-session-card="cursor-agent-local-99"] [data-harness-link]');
		var cdx = document.querySelector('[data-session-card="codex-agent-019aaabbb-1111"] [data-harness-link]');
		var cld = document.querySelector('[data-session-card="cursor-agent-bc-cloud-777"] [data-harness-link]');
		var gem = document.querySelector('[data-session-card="gem-cli-session-1"] [data-harness-link]');
		var bob = document.querySelector('[data-session-card="cursor-agent-member-1"] [data-harness-link]');
		var panel = document.querySelector("[data-dock-panel]");
		return JSON.stringify({
			curHref: cur ? cur.getAttribute("href") : "",
			curTarget: cur ? (cur.getAttribute("target") || "") : "",
			cdxHref: cdx ? cdx.getAttribute("href") : "",
			cldHref: cld ? cld.getAttribute("href") : "",
			cldTarget: cld ? (cld.getAttribute("target") || "") : "",
			gemMode: gem ? gem.getAttribute("data-harness-mode") : "",
			bobHasLink: !!bob,
			panelOverflow: panel.scrollWidth > panel.clientWidth + 1
		});
	})()`)
	wantWebDrawer := `{"curHref":"cursor://file/Users/alice/my%20repo","curTarget":"","cdxHref":"codex://threads/019aaabbb-1111","cldHref":"https://cursor.com/agents/bc-cloud-777","cldTarget":"_blank","gemMode":"copy","bobHasLink":false,"panelOverflow":false}`
	if webDrawerInfo != wantWebDrawer {
		t.Fatalf("unexpected web drawer harness links:\ngot:  %s\nwant: %s", webDrawerInfo, wantWebDrawer)
	}

	// Verify Web dot popover shows compact CLI copy button ([data-pop-harness-cli]) and hover tooltip for Codex (which has both URI + CLI).
	evalJS(t, ws, `(function(){
		window.__agentDock.collapse();
		var btn = document.querySelector('[data-rail-dots] [data-run-id="`+cdxRun.RunID+`"]');
		if (!btn) return "missing";
		btn.dispatchEvent(new MouseEvent("mouseenter", { bubbles: true }));
		return "ok";
	})()`)
	waitJS(t, ws, `!document.querySelector("[data-dot-popover]").hidden && !document.querySelector("[data-pop-harness-cli]").hidden`)
	webCliBtn := evalJS(t, ws, `document.querySelector("[data-pop-harness-cli]").getAttribute("data-harness-cli") || ""`)
	if !strings.Contains(webCliBtn, "codex resume 019aaabbb-1111") {
		t.Fatalf("unexpected web popover CLI copy button attr: %q", webCliBtn)
	}
	// Hover copy button and verify styled floating tooltip renders exact CLI command.
	evalJS(t, ws, `document.querySelector("[data-pop-harness-cli]").dispatchEvent(new MouseEvent("mouseover", { bubbles: true })); "ok"`)
	waitJS(t, ws, `!!document.getElementById("plugin-btn-tooltip") && !document.getElementById("plugin-btn-tooltip").hidden && document.getElementById("plugin-btn-tooltip").classList.contains("is-copy-tip")`)
	webCopyTipCmd := evalJS(t, ws, `(document.querySelector("#plugin-btn-tooltip .plugin-tip-cmd") || {}).textContent || ""`)
	if !strings.Contains(webCopyTipCmd, "codex resume 019aaabbb-1111") {
		t.Fatalf("unexpected web copy tooltip command: %q", webCopyTipCmd)
	}
	saveShot(t, ws, "harness-links-web-copy-tooltip.png")
	evalJS(t, ws, `document.querySelector("[data-pop-harness-cli]").click(); "ok"`)
	waitJS(t, ws, `document.querySelector("[data-pop-harness-cli]").classList.contains("is-copied")`)

	// Hover the Antigravity App dot and verify it opens antigravity://c/<id>, hides [data-pop-harness-cli], and clears its tooltip attribute.
	evalJS(t, ws, `(function(){
		var btn = document.querySelector('[data-rail-dots] [data-run-id="`+agyRun.RunID+`"]');
		if (!btn) return "missing";
		btn.dispatchEvent(new MouseEvent("mouseenter", { bubbles: true }));
		return "ok";
	})()`)
	waitJS(t, ws, `!document.querySelector("[data-dot-popover]").hidden && document.querySelector("[data-pop-harness]").getAttribute("href") === "antigravity://c/25089147-d2cf-4b53-ae90-6f772779d862" && document.querySelector("[data-pop-harness-cli]").hidden && !document.querySelector("[data-pop-harness-cli]").hasAttribute("data-plugin-tip")`)

	// Verify browser-local "This machine" scoping in /app/settings downgrades remote-linux-vm Codex to copy mode while keeping alice-macbook Cursor open.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/settings#live-overlay-settings"})
	time.Sleep(400 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.getElementById("pref-local-hostname") && document.getElementById("live-overlay-settings").getAttribute("data-dock-bound") === "1"`)
	evalJS(t, ws, `(function(){
		var inp = document.getElementById("pref-local-hostname");
		inp.value = "alice-macbook";
		inp.dispatchEvent(new Event("change", { bubbles: true }));
		window.__agentDock.expand();
		return "ok";
	})()`)
	waitJS(t, ws, `(function(){
		var cur = document.querySelector('[data-session-card="cursor-agent-local-99"] [data-harness-link]');
		var cdx = document.querySelector('[data-session-card="codex-agent-019aaabbb-1111"] [data-harness-link]');
		return cur && cur.getAttribute("data-harness-mode") === "open" && cdx && cdx.getAttribute("data-harness-mode") === "copy";
	})()`)
	evalJS(t, ws, `document.getElementById("pref-local-hostname-clear").click(); "ok"`)
	waitJS(t, ws, `(function(){
		var cdx = document.querySelector('[data-session-card="codex-agent-019aaabbb-1111"] [data-harness-link]');
		return cdx && cdx.getAttribute("data-harness-mode") === "open";
	})()`)

	// 3. Verify Desktop Overlay Live Widget (same-host vs remote-host + IPC openHarness + copied feedback).
	desktopDir := filepath.Clean(filepath.Join("..", "..", "client", "desktop"))
	desktopMockBridge := `
		window.__desktopOpenUrls = [];
		window.__desktopHarnessCalls = [];
		window.__desktopSavedConnections = [];
		window.__payloadListeners = [];
		window.__connListeners = [];
		window.step23Desktop = {
			getSettings: function() {
				return Promise.resolve({
					apiUrl: "http://127.0.0.1:8787",
					appUrl: "http://127.0.0.1:8787",
					state: "live",
					hostname: "alice-macbook",
					preferences: { showLogo: true, stagePulseEnabled: true, notifyBackground: false, notifyPlugins: false, notifySquads: true, notifyTeams: true, shotPopupEnabled: true, startPopupsEnabled: true, donePopupsEnabled: true }
				});
			},
			saveConnection: function(cfg) {
				window.__desktopSavedConnections.push(cfg);
				return Promise.resolve({
					apiUrl: cfg.apiUrl,
					appUrl: cfg.appUrl,
					state: "live",
					hostname: "alice-macbook",
					preferences: { showLogo: true, stagePulseEnabled: true, notifyBackground: false, notifyPlugins: false, notifySquads: true, notifyTeams: true, shotPopupEnabled: true, startPopupsEnabled: true, donePopupsEnabled: true }
				});
			},
			updateSettings: function() { return Promise.resolve({}); },
			openSettingsWindow: function() { return Promise.resolve(true); },
			openExternal: function(u) { window.__desktopOpenUrls.push(u); return Promise.resolve(true); },
			openHarness: function(target) {
				window.__desktopHarnessCalls.push(target);
				if (target && (target.mode === "copy" || (!target.url && !target.webUrl && target.cli))) {
					return Promise.resolve({ ok: true, method: "copied", command: target.cli || "" });
				}
				return Promise.resolve({ ok: true, method: "uri", url: target.url || target.webUrl || "" });
			},
			setInteractive: function() {},
			setLayoutState: function() {},
			onPayload: function(fn) { window.__payloadListeners.push(fn); },
			onSettingsUpdated: function() {},
			onPreviewEffect: function() {},
			onConnectionState: function(fn) { window.__connListeners.push(fn); },
			onToggleExpand: function() {}
		};
	`
	staticFS := http.FileServer(http.Dir(desktopDir))
	desktopServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/mock-bridge.js" {
			w.Header().Set("Content-Type", "application/javascript")
			_, _ = w.Write([]byte(desktopMockBridge))
			return
		}
		if r.URL.Path == "/index.html" || r.URL.Path == "/settings.html" {
			raw, err := os.ReadFile(filepath.Join(desktopDir, strings.TrimPrefix(r.URL.Path, "/")))
			if err != nil {
				http.NotFound(w, r)
				return
			}
			html := strings.Replace(string(raw), "</head>", `<script src="./mock-bridge.js"></script></head>`, 1)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(html))
			return
		}
		staticFS.ServeHTTP(w, r)
	}))
	t.Cleanup(desktopServer.Close)

	rawSnapJSON, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	setChromeWindow(t, port, ws, 420, 820)
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": desktopServer.URL + "/index.html"})
	time.Sleep(500 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!window.__desktopOverlay`)

	evalJS(t, ws, `var p = `+string(rawSnapJSON)+`; window.__connListeners.forEach(function(fn){ fn({ state: "live", hostname: "alice-macbook" }); }); window.__payloadListeners.forEach(function(fn){ fn(p); }); "ok"`)
	evalJS(t, ws, `window.__desktopOverlay.expand()`)
	waitJS(t, ws, `!!document.querySelector('[data-session-card="cursor-agent-local-99"] [data-harness-link]')`)

	desktopInfo := evalJS(t, ws, `(function(){
		var cur = document.querySelector('[data-session-card="cursor-agent-local-99"] [data-harness-link]');
		var cdx = document.querySelector('[data-session-card="codex-agent-019aaabbb-1111"] [data-harness-link]');
		var cld = document.querySelector('[data-session-card="cursor-agent-bc-cloud-777"] [data-harness-link]');
		var gem = document.querySelector('[data-session-card="gem-cli-session-1"] [data-harness-link]');
		var panel = document.querySelector("[data-dock-panel]");
		return JSON.stringify({
			curMode: cur ? cur.getAttribute("data-harness-mode") : "",
			curUrl: cur ? cur.getAttribute("data-harness-url") : "",
			cdxMode: cdx ? cdx.getAttribute("data-harness-mode") : "",
			cldUrl: cld ? cld.getAttribute("data-harness-url") : "",
			gemMode: gem ? gem.getAttribute("data-harness-mode") : "",
			panelOverflow: panel.scrollWidth > panel.clientWidth + 1
		});
	})()`)
	// Notice cdxRun has hostname "remote-linux-vm" != "alice-macbook", so desktop switches Codex to copy-command mode!
	wantDesktopInfo := `{"curMode":"open","curUrl":"cursor://file/Users/alice/my%20repo","cdxMode":"copy","cldUrl":"cursor://anysphere.cursor-deeplink/background-agent?bcId=bc-cloud-777","gemMode":"copy","panelOverflow":false}`
	if desktopInfo != wantDesktopInfo {
		t.Fatalf("unexpected desktop harness links:\ngot:  %s\nwant: %s", desktopInfo, wantDesktopInfo)
	}

	// Click Cursor ↗ and Gemini CLI ⧉ in Desktop Overlay -> verify IPC payload & copied visual feedback!
	evalJS(t, ws, `document.querySelector('[data-session-card="cursor-agent-local-99"] [data-harness-link]').click(); document.querySelector('[data-session-card="gem-cli-session-1"] [data-harness-link]').click(); "ok"`)
	waitJS(t, ws, `window.__desktopHarnessCalls.length === 2 && document.querySelector('[data-session-card="gem-cli-session-1"] [data-harness-link]').classList.contains("is-copied")`)
	callsJSON := evalJS(t, ws, `JSON.stringify(window.__desktopHarnessCalls.map(function(c){ return { id: c.id, mode: c.mode, url: c.url, cli: c.cli }; }))`)
	if !strings.Contains(callsJSON, `"cursor://file/Users/alice/my%20repo"`) || !strings.Contains(callsJSON, `"mode":"copy"`) {
		t.Fatalf("unexpected desktop openHarness IPC calls: %s", callsJSON)
	}

	// Collapse drawer, hover Cursor dot in Desktop Overlay -> verify popover harness button invokes openHarness.
	saveShot(t, ws, "harness-links-desktop-drawer.png")
	evalJS(t, ws, `window.__desktopOverlay.collapse(); window.__desktopOverlay.hoverDot("`+curRun.RunID+`"); "ok"`)
	waitJS(t, ws, `!document.querySelector("[data-dot-popover]").hidden && !document.querySelector("[data-pop-harness]").hidden`)
	saveShot(t, ws, "harness-links-desktop-popover.png")
	evalJS(t, ws, `document.querySelector("[data-pop-harness]").click(); "ok"`)
	waitJS(t, ws, `window.__desktopHarnessCalls.length === 3`)

	// Trigger a live "question" flash popup in Desktop Overlay -> verify [data-shot-harness] appears and invokes openHarness.
	evalJS(t, ws, `(function(){
		var next = `+string(rawSnapJSON)+`;
		next.reason = "run_updated";
		next.run_id = "`+curRun.RunID+`";
		next.agents.push({
			run_id: "new-q-run-1",
			session_id: "cursor-agent-q-1",
			session_title: "Schema Question",
			label: "Choose index strategy",
			prompt: "Choose index strategy",
			run_url: "/app/runs/new-q-run-1",
			step_url: "/app/runs/new-q-run-1",
			visibility: "private",
			is_mine: true,
			hostname: "alice-macbook",
			harness: "codex",
			harness_id: "codex",
			harness_label: "Codex",
			harness_url: "codex://threads/019q-1",
			harness_cli: "cd '/Users/alice/my repo' && codex resume 019q-1",
			harness_scope: "local",
			running: true,
			finalized: false,
			status: "waiting_for_user",
			stage: "waiting_for_user",
			stage_label: "Waiting for user",
			stage_color: "#f59e0b",
			activity: "Use GIN or GiST index?",
			token_summary: "2.4k tokens",
			duration_label: "8s"
		});
		window.__payloadListeners.forEach(function(fn){ fn(next); });
		return "ok";
	})()`)
	waitJS(t, ws, `!document.querySelector("[data-shot-pop]").hidden && !document.querySelector("[data-shot-harness]").hidden`)
	saveShot(t, ws, "harness-links-desktop-flash.png")
	evalJS(t, ws, `document.querySelector("[data-shot-harness]").click(); "ok"`)
	waitJS(t, ws, `window.__desktopHarnessCalls.length === 4`)

	// Hover the same-host Codex dot and verify Desktop Overlay popover CLI copy button ([data-pop-harness-cli]) shows tooltip and triggers copy IPC.
	evalJS(t, ws, `window.__desktopOverlay.hoverDot("new-q-run-1"); "ok"`)
	waitJS(t, ws, `!document.querySelector("[data-dot-popover]").hidden && !document.querySelector("[data-pop-harness-cli]").hidden`)
	evalJS(t, ws, `document.querySelector("[data-pop-harness-cli]").dispatchEvent(new MouseEvent("mouseenter", { bubbles: true })); "ok"`)
	waitJS(t, ws, `!document.querySelector("[data-prompt-tooltip]").hidden && document.querySelector("[data-prompt-tooltip]").classList.contains("is-copy-tip")`)
	desktopCopyTipCmd := evalJS(t, ws, `(document.querySelector("[data-prompt-tooltip] .agent-tip-cmd") || {}).textContent || ""`)
	if !strings.Contains(desktopCopyTipCmd, "codex resume 019q-1") {
		t.Fatalf("unexpected desktop copy tooltip command: %q", desktopCopyTipCmd)
	}
	saveShot(t, ws, "harness-links-desktop-copy-tooltip.png")
	evalJS(t, ws, `document.querySelector("[data-pop-harness-cli]").click(); "ok"`)
	waitJS(t, ws, `window.__desktopHarnessCalls.length === 5 && window.__desktopHarnessCalls[4].mode === "copy" && document.querySelector("[data-pop-harness-cli]").classList.contains("is-copied")`)

	// Hover the Antigravity App dot in Desktop Overlay and verify copy button stays hidden with no copy tooltip.
	evalJS(t, ws, `window.__desktopOverlay.hoverDot("`+agyRun.RunID+`"); "ok"`)
	waitJS(t, ws, `!document.querySelector("[data-dot-popover]").hidden && document.querySelector("[data-pop-harness]").getAttribute("data-harness-url") === "antigravity://c/25089147-d2cf-4b53-ae90-6f772779d862" && document.querySelector("[data-pop-harness-cli]").hidden && !document.querySelector("[data-pop-harness-cli]").hasAttribute("data-copy-tip")`)

	// 4. Verify Desktop Overlay Settings Connection tab has "23step Cloud" button after local server button and switches to prod.
	setChromeWindow(t, port, ws, 548, 700)
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": desktopServer.URL + "/settings.html"})
	time.Sleep(400 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.getElementById("tab-connection") && !!document.getElementById("btn-use-cloud-server")`)
	evalJS(t, ws, `document.getElementById("tab-connection").click(); "ok"`)
	waitJS(t, ws, `!document.getElementById("panel-connection").hidden`)
	saveShot(t, ws, "desktop-settings-connection-cloud-btn.png")
	btnOrder := evalJS(t, ws, `(function(){
		var loc = document.getElementById("btn-use-local-server").getBoundingClientRect();
		var cld = document.getElementById("btn-use-cloud-server").getBoundingClientRect();
		return JSON.stringify({
			cloudText: document.getElementById("btn-use-cloud-server").textContent.trim(),
			afterLocal: cld.left >= loc.right - 1 || cld.top >= loc.bottom - 1,
			overflow: document.documentElement.scrollWidth > document.documentElement.clientWidth + 1
		});
	})()`)
	if btnOrder != `{"cloudText":"23step Cloud","afterLocal":true,"overflow":false}` {
		t.Fatalf("unexpected desktop settings cloud button layout: %s", btnOrder)
	}
	evalJS(t, ws, `document.getElementById("btn-use-cloud-server").click(); "ok"`)
	waitJS(t, ws, `window.__desktopSavedConnections.length === 1 && document.getElementById("cfg-api").value === "https://api.23step.com" && document.getElementById("cfg-app").value === "https://app.23step.com"`)
}
