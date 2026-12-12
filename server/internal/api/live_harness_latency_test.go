package api

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestLiveWidgetShowsRunQuicklyAfterPromptAllHarnesses verifies end-to-end across
// every supported coding-agent harness (Claude Code, OpenAI Codex, Cursor sync +
// live async FIFO queue, Gemini CLI, Antigravity Turn 1 & Turn 2, Cline, and
// Grok Bot) that executing only the prompt-submit hook immediately surfaces a live,
// non-background run with the real prompt title on BOTH `/app/live/events` SSE and
// the rendered live widget (`[data-agent-dock]`) in headless Chrome before any tool
// call or Stop event arrives.
func TestLiveWidgetShowsRunQuicklyAfterPromptAllHarnesses(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Fatal("python3 is required")
	}
	requireChrome(t)

	agentsScript, err := filepath.Abs(filepath.Clean("../../../.agents/hooks/step23_otel.py"))
	if err != nil {
		t.Fatal(err)
	}
	cursorScript, err := filepath.Abs(filepath.Clean("../../../.cursor/hooks/step23_otel.py"))
	if err != nil {
		t.Fatal(err)
	}
	grokbotScript, err := filepath.Abs(filepath.Clean("../../../integrations/grokbot/23step-grokbot-turn"))
	if err != nil {
		t.Fatal(err)
	}
	for _, sc := range []string{agentsScript, cursorScript, grokbotScript} {
		if _, err := os.Stat(sc); err != nil {
			t.Fatalf("missing hook script %s: %v", sc, err)
		}
	}

	ts := newTestServer(t)

	// Open an authenticated SSE subscription to /app/live/events before any prompt hook runs.
	sseCtx, sseCancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer sseCancel()
	sseReq, err := http.NewRequestWithContext(sseCtx, http.MethodGet, ts.URL+"/app/live/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	sseReq.Header.Set("Authorization", "Bearer "+testToken)
	sseRes, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatal(err)
	}
	defer sseRes.Body.Close()
	if sseRes.StatusCode != http.StatusOK || !strings.HasPrefix(sseRes.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("GET /app/live/events status=%d ct=%q", sseRes.StatusCode, sseRes.Header.Get("Content-Type"))
	}

	msgs := make(chan livePayload, 64)
	go func() {
		sc := bufio.NewScanner(sseRes.Body)
		sc.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)
		for sc.Scan() {
			line := sc.Text()
			if strings.HasPrefix(line, "data: ") {
				var p livePayload
				if json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &p) == nil {
					select {
					case msgs <- p:
					default:
					}
				}
			}
		}
	}()

	// Wait for the initial SSE snapshot so we know the subscription is live.
	select {
	case initEv := <-msgs:
		if initEv.Reason != "snapshot" {
			t.Fatalf("expected initial SSE snapshot, got reason=%q", initEv.Reason)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for initial /app/live/events snapshot")
	}

	// Launch headless Chrome via shared slot-managed helper and open /app/steps
	// so the real web live widget dock is mounted and polling `/app/live/snapshot`.
	port, ws, logBuf := launchChrome(t, "--force-device-scale-factor=1")
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	setChromeWindow(t, port, ws, 1280, 820)
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/steps"})
	time.Sleep(450 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!(window.__agentDock && window.__agentDock.isInitialized && window.__agentDock.isInitialized() && document.querySelector("[data-agent-dock]"))`)
	// Opt in to start pop-ups so each harness latency case verifies both yellow rail dot and start popup title rendering.
	evalJS(t, ws, `window.__agentDock.updatePrefs({startPopupsEnabled: true}); "ok"`)

	repoDir := t.TempDir()
	stateRoot := t.TempDir()
	homeDir := t.TempDir()
	baseEnv := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + homeDir,
		"STEP23_STATE_ROOT=" + stateRoot,
		"STEP23_OTEL_KEY=" + testToken,
		"STEP23_OTEL_ENDPOINT=" + ts.URL,
		"STEP23_OTEL_TIMEOUT=5",
		"STEP23_DAEMON=0",
		"STEP23_DISABLE_RECONCILER=1",
		"STEP23_DISABLE_TURN_WATCHER=1",
	}

	runHook := func(t *testing.T, script string, args []string, extraEnv []string, stdin string) {
		t.Helper()
		cmd := exec.Command("python3", append([]string{script}, args...)...)
		cmd.Dir = repoDir
		cmd.Stdin = strings.NewReader(stdin)
		cmd.Env = append(append([]string{}, baseEnv...), extraEnv...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("hook %s %v failed: %v\n%s", filepath.Base(script), args, err, out)
		}
	}

	waitLiveAgent := func(t *testing.T, host, promptMarker string, maxWait time.Duration) (LiveAgent, time.Duration) {
		t.Helper()
		start := time.Now()
		deadline := time.After(maxWait)
		for {
			select {
			case p := <-msgs:
				for _, a := range p.Agents {
					if (a.Hostname == host || strings.Contains(a.Label, promptMarker) || strings.Contains(a.Prompt, promptMarker)) && a.Running && !a.Finalized {
						return a, time.Since(start)
					}
				}
			case <-deadline:
				t.Fatalf("timed out after %v waiting for live running agent on /app/live/events (host=%q marker=%q)", maxWait, host, promptMarker)
			}
		}
	}

	waitFinalizedAgent := func(t *testing.T, runID string, maxWait time.Duration) {
		t.Helper()
		deadline := time.After(maxWait)
		for {
			select {
			case p := <-msgs:
				for _, a := range p.Agents {
					if a.RunID == runID && a.Finalized {
						return
					}
				}
			case <-deadline:
				t.Fatalf("timed out after %v waiting for run %s to finalize on /app/live/events", maxWait, runID)
			}
		}
	}

	type harnessCase struct {
		name        string
		script      string
		promptArgs  []string
		stopArgs    []string
		extraEnv    []string
		promptStdin func(prompt string) string
		stopStdin   string
		maxSSE      time.Duration
		maxDOM      time.Duration
	}

	agyConvID := "lw-latency-agy-multi"
	cases := []harnessCase{
		{
			name:       "claude",
			script:     agentsScript,
			promptArgs: []string{"--claude"},
			stopArgs:   []string{"--claude"},
			extraEnv:   []string{"CLAUDECODE=1"},
			promptStdin: func(prompt string) string {
				return fmt.Sprintf(`{"hook_event_name":"UserPromptSubmit","session_id":"lw-claude-1","cwd":%q,"prompt":%q}`, repoDir, prompt)
			},
			stopStdin: fmt.Sprintf(`{"hook_event_name":"Stop","session_id":"lw-claude-1","cwd":%q,"last_assistant_message":"Done."}`, repoDir),
			maxSSE:    2000 * time.Millisecond,
			maxDOM:    5500 * time.Millisecond,
		},
		{
			name:       "codex",
			script:     agentsScript,
			promptArgs: []string{"--codex"},
			stopArgs:   []string{"--codex"},
			promptStdin: func(prompt string) string {
				return fmt.Sprintf(`{"hook_event_name":"UserPromptSubmit","session_id":"lw-codex-1","cwd":%q,"prompt":%q}`, repoDir, prompt)
			},
			stopStdin: fmt.Sprintf(`{"hook_event_name":"Stop","session_id":"lw-codex-1","cwd":%q,"last_assistant_message":"Done."}`, repoDir),
			maxSSE:    2000 * time.Millisecond,
			maxDOM:    5500 * time.Millisecond,
		},
		{
			name:   "cursor_sync",
			script: cursorScript,
			promptStdin: func(prompt string) string {
				return fmt.Sprintf(`{"hook_event_name":"beforeSubmitPrompt","conversation_id":"lw-cursor-sync-1","workspace_roots":[%q],"prompt":%q}`, repoDir, prompt)
			},
			stopStdin: fmt.Sprintf(`{"hook_event_name":"stop","conversation_id":"lw-cursor-sync-1","workspace_roots":[%q],"status":"completed"}`, repoDir),
			maxSSE:    2000 * time.Millisecond,
			maxDOM:    5500 * time.Millisecond,
		},
		{
			name:     "cursor_live_queue",
			script:   cursorScript,
			extraEnv: []string{"CURSOR_VERSION=0.48.0"},
			promptStdin: func(prompt string) string {
				return fmt.Sprintf(`{"hook_event_name":"beforeSubmitPrompt","conversation_id":"lw-cursor-live-1","cursor_version":"0.48.0","workspace_roots":[%q],"prompt":%q}`, repoDir, prompt)
			},
			stopStdin: fmt.Sprintf(`{"hook_event_name":"stop","conversation_id":"lw-cursor-live-1","cursor_version":"0.48.0","workspace_roots":[%q],"status":"completed"}`, repoDir),
			maxSSE:    2500 * time.Millisecond,
			maxDOM:    5500 * time.Millisecond,
		},
		{
			name:       "gemini_cli",
			script:     agentsScript,
			promptArgs: []string{"--gemini-cli"},
			stopArgs:   []string{"--gemini-cli"},
			promptStdin: func(prompt string) string {
				return fmt.Sprintf(`{"hook_event_name":"BeforeAgent","session_id":"lw-gemini-1","cwd":%q,"prompt":%q}`, repoDir, prompt)
			},
			stopStdin: fmt.Sprintf(`{"hook_event_name":"AfterAgent","session_id":"lw-gemini-1","cwd":%q,"prompt_response":"Done."}`, repoDir),
			maxSSE:    2000 * time.Millisecond,
			maxDOM:    5500 * time.Millisecond,
		},
		{
			name:   "antigravity_turn1",
			script: agentsScript,
			promptStdin: func(prompt string) string {
				return fmt.Sprintf(`{"hookEventName":"PreInvocation","conversationId":%q,"invocationNum":0,"cwd":%q,"lastUserInput":%q}`, agyConvID, repoDir, "<USER_REQUEST>\n"+prompt+"\n</USER_REQUEST>")
			},
			stopStdin: fmt.Sprintf(`{"hookEventName":"Stop","conversationId":%q,"cwd":%q,"terminationReason":"NO_TOOL_CALL"}`, agyConvID, repoDir),
			maxSSE:    2000 * time.Millisecond,
			maxDOM:    5500 * time.Millisecond,
		},
		{
			name:   "antigravity_turn2",
			script: agentsScript,
			promptStdin: func(prompt string) string {
				return fmt.Sprintf(`{"hookEventName":"PreInvocation","conversationId":%q,"invocationNum":0,"cwd":%q,"lastUserInput":%q}`, agyConvID, repoDir, "<USER_REQUEST>\n"+prompt+"\n</USER_REQUEST>")
			},
			stopStdin: fmt.Sprintf(`{"hookEventName":"Stop","conversationId":%q,"cwd":%q,"terminationReason":"NO_TOOL_CALL"}`, agyConvID, repoDir),
			maxSSE:    2000 * time.Millisecond,
			maxDOM:    5500 * time.Millisecond,
		},
		{
			name:       "cline",
			script:     agentsScript,
			promptArgs: []string{"--openrouter", "--cline", "TaskStart"},
			stopArgs:   []string{"--openrouter", "--cline", "TaskComplete"},
			promptStdin: func(prompt string) string {
				return fmt.Sprintf(`{"event":"TaskStart","taskId":"lw-cline-1","clineVersion":"3.8.0","cwd":%q,"prompt":%q}`, repoDir, prompt)
			},
			stopStdin: fmt.Sprintf(`{"event":"TaskComplete","taskId":"lw-cline-1","clineVersion":"3.8.0","cwd":%q}`, repoDir),
			maxSSE:    2000 * time.Millisecond,
			maxDOM:    5500 * time.Millisecond,
		},
		{
			name:       "grokbot",
			script:     grokbotScript,
			promptArgs: []string{"--begin", "-"},
			stopArgs:   []string{"--end", "-"},
			extraEnv:   []string{"STEP23_HELPER=" + agentsScript, "STEP23_BOT=grok"},
			promptStdin: func(prompt string) string {
				return fmt.Sprintf(`{"prompt":%q,"model":"grok-4"}`, prompt)
			},
			stopStdin: `{"status":"completed","events":[{"kind":"response","text":"Done."}]}`,
			maxSSE:    2000 * time.Millisecond,
			maxDOM:    5500 * time.Millisecond,
		},
	}

	type activeRun struct {
		tc    harnessCase
		env   []string
		runID string
	}
	var deferredStops []activeRun

	for i, tc := range cases {
		tc := tc
		keepOpenForFastPoll := i == 0 // Keep the first run active so Chrome stays on its 1.5s active-run poll cadence for harnesses 2..N.
		t.Run(tc.name, func(t *testing.T) {
			// Dismiss any prior popup and mark the tab active so the browser dock stays on
			// its active-tab poll cadence rather than unattended-tab 8s idle backoff.
			_ = evalJS(t, ws, `(function(){
				var btn = document.querySelector("[data-shot-close]");
				var pop = document.querySelector("[data-shot-pop]");
				if (btn && pop && !pop.hidden) btn.click();
				document.dispatchEvent(new Event("pointerdown"));
				return "ok";
			})()`)
			// Drain stale buffered SSE events before firing this harness's prompt hook.
		drain:
			for {
				select {
				case <-msgs:
				default:
					break drain
				}
			}

			host := fmt.Sprintf("lw-lat-%s-%x", tc.name, time.Now().UnixNano())
			promptText := fmt.Sprintf("Quick live widget check for %s", tc.name)
			env := append(append([]string{}, tc.extraEnv...), "STEP23_HOSTNAME="+host)

			t0 := time.Now()
			runHook(t, tc.script, tc.promptArgs, env, tc.promptStdin(promptText))

			agent, _ := waitLiveAgent(t, host, promptText, tc.maxSSE)
			sseElapsed := time.Since(t0)
			if sseElapsed > tc.maxSSE {
				t.Fatalf("[%s] live widget SSE latency %v exceeded max %v", tc.name, sseElapsed, tc.maxSSE)
			}
			if agent.IsBackground {
				t.Fatalf("[%s] prompt run %s was misclassified as background (kind=%q)", tc.name, agent.RunID, agent.BackgroundKind)
			}
			if !strings.Contains(agent.Label, promptText) {
				t.Fatalf("[%s] live agent label %q missing prompt %q", tc.name, agent.Label, promptText)
			}
			if agent.Stage == "" || agent.Stage == "starting" {
				t.Fatalf("[%s] expected active planning stage immediately after prompt, got stage=%q", tc.name, agent.Stage)
			}

			// Assert the real headless Chrome live widget renders the foreground rail dot
			// and start popup quickly after making the prompt (before Stop runs).
			domExpr := fmt.Sprintf(`(function(){
				var dot = document.querySelector('[data-rail-dots] [data-run-id=%q] .agent-dot');
				var pop = document.querySelector("[data-shot-pop]");
				var title = document.querySelector("[data-shot-title]");
				var bgBadge = document.querySelector("[data-tab-bg-count]");
				return !!dot && dot.classList.contains("is-flash-yellow") &&
					!!pop && !pop.hidden &&
					pop.getAttribute("data-flash-kind") === "start" &&
					!!title && title.textContent.indexOf(%q) >= 0 &&
					(!bgBadge || bgBadge.textContent === "0");
			})()`, agent.RunID, promptText)
			waitJS(t, ws, domExpr)
			domElapsed := time.Since(t0)
			if domElapsed > tc.maxDOM {
				t.Fatalf("[%s] live widget Chrome DOM latency %v exceeded max %v", tc.name, domElapsed, tc.maxDOM)
			}
			t.Logf("[%s] live widget showed run=%s quickly after prompt: sse=%v dom=%v stage=%s label=%q",
				tc.name, agent.RunID, sseElapsed.Round(time.Millisecond), domElapsed.Round(time.Millisecond), agent.Stage, agent.Label)

			if keepOpenForFastPoll {
				deferredStops = append(deferredStops, activeRun{tc: tc, env: env, runID: agent.RunID})
				return
			}

			// Close the turn cleanly and flush the live widget snapshot immediately during
			// cleanup so a trailing done popup cannot race with the next harness's start popup.
			runHook(t, tc.script, tc.stopArgs, env, tc.stopStdin)
			waitFinalizedAgent(t, agent.RunID, 5*time.Second)
			_ = evalJS(t, ws, `window.__step23Live && window.__step23Live.refresh && (window.__step23Live.refresh(), "ok")`)
			waitJS(t, ws, fmt.Sprintf(`!document.querySelector('[data-running-list] [data-agent-row=%q]')`, agent.RunID))
		})
	}

	for _, ar := range deferredStops {
		runHook(t, ar.tc.script, ar.tc.stopArgs, ar.env, ar.tc.stopStdin)
		waitFinalizedAgent(t, ar.runID, 5*time.Second)
		_ = evalJS(t, ws, `window.__step23Live && window.__step23Live.refresh && (window.__step23Live.refresh(), "ok")`)
		waitJS(t, ws, fmt.Sprintf(`!document.querySelector('[data-running-list] [data-agent-row=%q]')`, ar.runID))
	}
}
