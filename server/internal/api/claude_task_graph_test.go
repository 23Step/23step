package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/cli/pkg/reconcile"
	"github.com/23Step/23step/server/internal/tenant"
)

// claudeHookRig drives the hook the way Claude Code does: every event carries the
// main session's session_id and transcript, and agent_id marks subagent events.
type claudeHookRig struct {
	t      *testing.T
	srv    *Server
	ts     *httptest.Server
	env    []string
	conv   string
	tp     string
	tasks  string
	script string
	down   *atomic.Bool // refuses span uploads while set
}

func newClaudeHookRig(t *testing.T) *claudeHookRig {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Fatal("python3 is required")
	}
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner, Team: testMember,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	down, inner := new(atomic.Bool), srv.Handler()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if down.Load() && q.URL.Path == "/v1/traces" {
			http.Error(w, "slow", http.StatusGatewayTimeout)
			return
		}
		inner.ServeHTTP(w, q)
	}))
	t.Cleanup(ts.Close)
	root := t.TempDir()
	conv := "cc-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	r := &claudeHookRig{
		t: t, srv: srv, ts: ts, conv: conv, down: down,
		tp:     filepath.Join(root, "projects", "-work-site", conv+".jsonl"),
		tasks:  filepath.Join(root, conv, "tasks"),
		script: filepath.Clean("../../../.agents/hooks/step23_otel.py"),
		env: []string{
			"PATH=" + os.Getenv("PATH"),
			"HOME=" + t.TempDir(),
			"STEP23_STATE_ROOT=" + t.TempDir(),
			"STEP23_OTEL_KEY=" + testToken,
			"STEP23_OTEL_ENDPOINT=" + ts.URL,
			"STEP23_OTEL_TIMEOUT=10",
			"STEP23_DAEMON=0",
			"STEP23_DISABLE_BG_WATCHER=1",
			"STEP23_BG_MAX_SECONDS=5",
		},
	}
	for _, d := range []string{filepath.Dir(r.tp), r.tasks} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

func (r *claudeHookRig) hook(event string, fields map[string]any) {
	r.t.Helper()
	p := map[string]any{"hook_event_name": event, "session_id": r.conv, "transcript_path": r.tp}
	for k, v := range fields {
		p[k] = v
	}
	raw, err := json.Marshal(p)
	if err != nil {
		r.t.Fatal(err)
	}
	cmd := exec.Command("python3", r.script, "--claude")
	cmd.Stdin = strings.NewReader(string(raw))
	cmd.Env = r.env
	if out, err := cmd.CombinedOutput(); err != nil {
		r.t.Fatalf("hook %s: %v\n%s", event, err, out)
	}
}

func (r *claudeHookRig) line(path string, v map[string]any) {
	r.t.Helper()
	now := time.Now().UTC()
	v["timestamp"] = now.Format(time.RFC3339Nano)
	v["sessionId"] = r.conv
	v["uuid"] = "u-" + strconv.FormatInt(now.UnixNano(), 36)
	raw, _ := json.Marshal(v)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		r.t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		r.t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write(append(raw, '\n')); err != nil {
		r.t.Fatal(err)
	}
}

func (r *claudeHookRig) prompt(text string) {
	r.t.Helper()
	r.hook("UserPromptSubmit", map[string]any{"prompt": text})
	r.line(r.tp, map[string]any{"type": "user", "origin": map[string]any{"kind": "human"}, "message": map[string]any{"role": "user", "content": text}})
}

func (r *claudeHookRig) reply(path, id, text string) {
	r.t.Helper()
	r.line(path, map[string]any{"type": "assistant", "message": map[string]any{
		"id": id, "model": "claude-opus-5-5", "role": "assistant", "stop_reason": "end_turn",
		"content": []any{map[string]any{"type": "text", "text": text}},
	}})
}

func (r *claudeHookRig) bgBash(toolID, taskID, command, desc string) {
	r.t.Helper()
	in := map[string]any{"command": command, "description": desc, "run_in_background": true}
	r.hook("PreToolUse", map[string]any{"tool_name": "Bash", "tool_use_id": toolID, "tool_input": in})
	r.hook("PostToolUse", map[string]any{
		"tool_name": "Bash", "tool_use_id": toolID, "tool_input": in,
		"tool_response": map[string]any{"stdout": "", "stderr": "", "interrupted": false, "backgroundTaskId": taskID},
	})
}

func (r *claudeHookRig) note(taskID, toolID, status, summary, result string) string {
	s := "<task-notification>\n<task-id>" + taskID + "</task-id>\n<tool-use-id>" + toolID + "</tool-use-id>\n<output-file>" +
		filepath.ToSlash(filepath.Join(r.tasks, taskID+".output")) + "</output-file>\n<status>" + status + "</status>\n<summary>" + summary + "</summary>\n"
	if result != "" {
		s += "<result>" + result + "</result>\n"
	}
	return s + "</task-notification>"
}

func (r *claudeHookRig) runs() []tenant.RunMeta {
	r.t.Helper()
	ctx := context.Background()
	p, err := r.srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		r.t.Fatal(err)
	}
	out, err := r.srv.accounts.ListSteps(ctx, p, tenant.StepFilter{Mine: true, IncludeEmpty: true, Limit: 50})
	if err != nil {
		r.t.Fatal(err)
	}
	return out
}

// byKind groups runs by background kind; foreground prompts are under "".
func (r *claudeHookRig) byKind() map[string][]tenant.RunMeta {
	r.t.Helper()
	out := map[string][]tenant.RunMeta{}
	for _, m := range r.runs() {
		k := m.BackgroundKind
		if !m.IsBackground {
			k = ""
		}
		out[k] = append(out[k], m)
	}
	return out
}

func (r *claudeHookRig) want(kinds map[string]int) map[string][]tenant.RunMeta {
	r.t.Helper()
	got := r.byKind()
	total := 0
	for k, n := range kinds {
		total += n
		if len(got[k]) != n {
			r.t.Fatalf("kind %q: got %d runs, want %d: %+v", k, len(got[k]), n, r.runs())
		}
	}
	if all := r.runs(); len(all) != total {
		r.t.Fatalf("got %d runs, want %d: %+v", len(all), total, all)
	}
	return got
}

func (r *claudeHookRig) doc(runID string) (contract.StepDocument, string) {
	r.t.Helper()
	share := authed(r.t, r.ts, http.MethodPost, "/runs/"+runID+"/share", "{}")
	var sh contract.ShareResponse
	if err := decodeJSON(r.t, share, &sh); err != nil {
		r.t.Fatal(err)
	}
	res := sessionReq(r.t, http.MethodGet, r.ts.URL+"/s/"+sh.ShareID+".json", "", testOwner)
	raw := readBody(r.t, res)
	var d contract.StepDocument
	if err := json.Unmarshal([]byte(raw), &d); err != nil {
		r.t.Fatalf("%v\n%s", err, raw)
	}
	return d, raw
}

func TestClaudeTaskNotificationMidTurnClosesTaskNotTurn(t *testing.T) {
	r := newClaudeHookRig(t)
	r.prompt("Run the suite and refactor meanwhile")
	r.bgBash("toolu_bg1", "bq1111111", "go test ./...", "Run Go tests")
	if err := os.WriteFile(filepath.Join(r.tasks, "bq1111111.output"), []byte("ok  pkg/api 4.2s\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A prompt that only mentions the tag, and tool output that quotes one, must not close the task.
	r.hook("PostToolUse", map[string]any{
		"tool_name": "Read", "tool_use_id": "toolu_r", "tool_input": map[string]any{"file_path": "/x"},
		"tool_response": map[string]any{"content": r.note("bq1111111", "toolu_bg1", "completed", "quoted", "")},
	})
	r.reply(r.tp, "m0", r.note("bq1111111", "toolu_bg1", "completed", "quoted by the model", ""))
	r.hook("PreToolUse", map[string]any{"tool_name": "Read", "tool_use_id": "toolu_r2", "tool_input": map[string]any{"file_path": "/x"}})
	got := r.want(map[string]int{"": 1, "command": 1})
	parent := got[""][0]
	if got["command"][0].Finalized || got["command"][0].PreviousRunID != parent.ID {
		t.Fatalf("background command should be running under its prompt: %+v", got["command"][0])
	}

	r.hook("UserPromptSubmit", map[string]any{"prompt": r.note("bq1111111", "toolu_bg1", "completed", `Background command "Run Go tests" completed (exit code 0)`, "")})

	got = r.want(map[string]int{"": 1, "command": 1})
	if got[""][0].Finalized {
		t.Fatalf("a notification closed the running turn: %+v", got[""][0])
	}
	if !got["command"][0].Finalized {
		t.Fatalf("notification did not close its background command: %+v", got["command"][0])
	}
	if _, raw := r.doc(got["command"][0].ID); !strings.Contains(raw, "pkg/api 4.2s") {
		t.Fatalf("command output missing from its run:\n%s", raw)
	}

	// The turn carries on in the same run, and the next prompt is the second one.
	r.hook("PreToolUse", map[string]any{"tool_name": "Read", "tool_use_id": "toolu_after", "tool_input": map[string]any{"file_path": "/y"}})
	r.hook("Stop", map[string]any{"last_assistant_message": "Done."})
	r.prompt("Ship it")
	got = r.want(map[string]int{"": 2, "command": 1})
	for _, m := range got[""] {
		if strings.Contains(m.Prompt, "task-notification") {
			t.Fatalf("notification stored as a prompt: %q", m.Prompt)
		}
	}
	if _, raw := r.doc(parent.ID); !strings.Contains(raw, "toolu_after") && !strings.Contains(raw, "/y") {
		t.Fatalf("tool after the notification left the turn's run:\n%s", raw)
	}
}

func TestClaudeTaskNotificationWhenIdleIsAWakeupUnderTheTask(t *testing.T) {
	r := newClaudeHookRig(t)
	r.prompt("Start the build in the background")
	r.bgBash("toolu_bg2", "bq2222222", "npm run build", "Build the site")
	r.reply(r.tp, "m1", "Build started.")
	r.hook("Stop", map[string]any{"last_assistant_message": "Build started."})

	note := r.note("bq2222222", "toolu_bg2", "failed", `Background command "Build the site" failed (exit code 2)`, "")
	r.hook("UserPromptSubmit", map[string]any{"prompt": note})
	r.line(r.tp, map[string]any{"type": "user", "origin": map[string]any{"kind": "task-notification"}, "message": map[string]any{"role": "user", "content": note}})
	r.hook("PreToolUse", map[string]any{"tool_name": "Read", "tool_use_id": "toolu_wk", "tool_input": map[string]any{"file_path": "/build.log"}})
	// A second task ending during the wakeup joins it.
	r.hook("UserPromptSubmit", map[string]any{"prompt": r.note("bother", "toolu_other", "completed", "Other done", "")})
	r.reply(r.tp, "m2", "The build failed on a missing import.")
	r.hook("Stop", map[string]any{"last_assistant_message": "The build failed on a missing import."})

	got := r.want(map[string]int{"": 1, "command": 1, "wakeup": 1})
	cmd, wake := got["command"][0], got["wakeup"][0]
	if cmd.PreviousRunID != got[""][0].ID || wake.PreviousRunID != cmd.ID {
		t.Fatalf("want prompt -> command -> wakeup, got command under %q, wakeup under %q", cmd.PreviousRunID, wake.PreviousRunID)
	}
	if !cmd.Finalized || !wake.Finalized || !got[""][0].Finalized {
		t.Fatalf("runs left open: %+v", r.runs())
	}
	if !strings.HasPrefix(wake.Prompt, "Background command \"Build the site\" failed") || strings.Contains(wake.Prompt, "<") {
		t.Fatalf("wakeup prompt should be the plain summary, got %q", wake.Prompt)
	}
	if d, _ := r.doc(cmd.ID); d.StepStatus != "error" {
		t.Fatalf("failed command status = %q, want error", d.StepStatus)
	}

	r.prompt("Fix the import")
	got = r.want(map[string]int{"": 2, "command": 1, "wakeup": 1})
	for _, m := range got[""] {
		if m.PreviousRunID == cmd.ID || m.PreviousRunID == wake.ID {
			t.Fatalf("prompt %q chained to background run %q", m.Prompt, m.PreviousRunID)
		}
	}
}

func TestClaudeNotificationAfterInterruptStartsWakeup(t *testing.T) {
	r := newClaudeHookRig(t)
	r.prompt("Long job")
	r.bgBash("toolu_bg3", "bq3333333", "sleep 99", "Long job")
	r.line(r.tp, map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "[Request interrupted by user]"}}}})
	r.hook("UserPromptSubmit", map[string]any{"prompt": r.note("bq3333333", "toolu_bg3", "killed", `Background command "Long job" was stopped`, "")})
	got := r.want(map[string]int{"": 1, "command": 1, "wakeup": 1})
	if d, _ := r.doc(got["command"][0].ID); d.StepStatus != "stopped_by_user" {
		t.Fatalf("killed command status = %q", d.StepStatus)
	}
}

func TestClaudeSubagentsGetTheirOwnLinkedRuns(t *testing.T) {
	r := newClaudeHookRig(t)
	subTP := func(id string) string {
		return filepath.Join(strings.TrimSuffix(r.tp, ".jsonl"), "subagents", "agent-"+id+".jsonl")
	}
	agentIn := func(typ, desc, prompt string) map[string]any {
		return map[string]any{"subagent_type": typ, "description": desc, "prompt": prompt}
	}
	r.prompt("Review auth and find callers")
	parent := r.want(map[string]int{"": 1})[""][0]

	// Two parallel agents: one in the background, one the turn waits for.
	bgIn := agentIn("Explore", "Find callers", "List every caller of Login")
	fgIn := agentIn("Plan", "Review auth", "Review the auth flow")
	r.hook("PreToolUse", map[string]any{"tool_name": "Agent", "tool_use_id": "toolu_a1", "tool_input": bgIn})
	r.hook("SubagentStart", map[string]any{"agent_id": "a1111111", "agent_type": "Explore"})
	r.hook("PostToolUse", map[string]any{
		"tool_name": "Agent", "tool_use_id": "toolu_a1", "tool_input": bgIn,
		"tool_response": map[string]any{"isAsync": true, "status": "async_launched", "agentId": "a1111111", "description": "Find callers", "prompt": "List every caller of Login"},
	})
	r.hook("PreToolUse", map[string]any{"tool_name": "Agent", "tool_use_id": "toolu_a2", "tool_input": fgIn})
	r.line(subTP("a2222222"), map[string]any{"type": "user", "isSidechain": true, "agentId": "a2222222", "message": map[string]any{"role": "user", "content": "Review the auth flow"}})
	r.hook("SubagentStart", map[string]any{"agent_id": "a2222222", "agent_type": "Plan"})
	r.hook("PreToolUse", map[string]any{"agent_id": "a2222222", "agent_type": "Plan", "tool_name": "Read", "tool_use_id": "toolu_s1", "tool_input": map[string]any{"file_path": "/auth-only-in-child.go"}})
	r.hook("PostToolUse", map[string]any{"agent_id": "a2222222", "agent_type": "Plan", "tool_name": "Read", "tool_use_id": "toolu_s1", "tool_input": map[string]any{"file_path": "/auth-only-in-child.go"}, "tool_response": map[string]any{"content": "package auth"}})
	r.reply(subTP("a2222222"), "s1", "Auth flow reviewed cleanly.")
	r.hook("SubagentStop", map[string]any{"agent_id": "a2222222", "agent_type": "Plan", "agent_transcript_path": subTP("a2222222"), "last_assistant_message": "Auth flow reviewed cleanly."})
	r.hook("PostToolUse", map[string]any{
		"tool_name": "Agent", "tool_use_id": "toolu_a2", "tool_input": fgIn,
		"tool_response": map[string]any{"status": "completed", "agentId": "a2222222", "content": []any{map[string]any{"type": "text", "text": "Auth flow reviewed cleanly."}}},
	})
	// Claude ends internal forks through the same event.
	r.hook("SubagentStop", map[string]any{"agent_id": "ainternal", "agent_type": ""})
	r.hook("Stop", map[string]any{"last_assistant_message": "Waiting on the caller search."})

	got := r.want(map[string]int{"": 1, "subagent": 2})
	byPrompt := map[string]tenant.RunMeta{}
	for _, m := range got["subagent"] {
		if m.PreviousRunID != parent.ID {
			t.Fatalf("subagent not under its prompt: %+v", m)
		}
		byPrompt[strings.SplitN(m.Prompt, "\n", 2)[0]] = m
	}
	bg, fg := byPrompt["[Explore] List every caller of Login"], byPrompt["[Plan] Review the auth flow"]
	if bg.ID == "" || fg.ID == "" {
		t.Fatalf("subagent prompts: %+v", byPrompt)
	}
	if bg.Finalized || !fg.Finalized {
		t.Fatalf("the parent's Stop must leave the background agent running (bg=%v) and the awaited one closed (fg=%v)", bg.Finalized, fg.Finalized)
	}
	if _, raw := r.doc(fg.ID); !strings.Contains(raw, "auth-only-in-child") || !strings.Contains(raw, "Auth flow reviewed cleanly") {
		t.Fatalf("subagent run is missing its tool call or reply:\n%s", raw)
	}
	if _, raw := r.doc(parent.ID); strings.Contains(raw, "auth-only-in-child") {
		t.Fatalf("subagent tool call leaked into the parent run:\n%s", raw)
	}

	// The background agent ends and wakes Claude: prompt -> subagent -> wakeup.
	r.hook("UserPromptSubmit", map[string]any{"prompt": r.note("a1111111", "toolu_a1", "completed", `Agent "Find callers" completed`, "Login has <b>3</b> callers.")})
	r.hook("Stop", map[string]any{"last_assistant_message": "Three callers."})
	got = r.want(map[string]int{"": 1, "subagent": 2, "wakeup": 1})
	if got["wakeup"][0].PreviousRunID != bg.ID {
		t.Fatalf("wakeup under %q, want the agent %q", got["wakeup"][0].PreviousRunID, bg.ID)
	}
	for _, m := range got["subagent"] {
		if !m.Finalized {
			t.Fatalf("subagent left open: %+v", m)
		}
	}
	if _, raw := r.doc(bg.ID); !strings.Contains(raw, "callers.") {
		t.Fatalf("agent result missing from its run:\n%s", raw)
	}
	// Every run sits in one chain, which is what the step page draws as a graph.
	if d, _ := r.doc(parent.ID); len(d.Session) != 4 {
		t.Fatalf("session graph has %d nodes, want 4", len(d.Session))
	}

	// Resuming a finished agent opens a new run instead of writing into the closed one.
	r.prompt("Ask the explorer about Logout too")
	r.hook("PreToolUse", map[string]any{"agent_id": "a1111111", "agent_type": "Explore", "tool_name": "Grep", "tool_use_id": "toolu_s9", "tool_input": map[string]any{"pattern": "Logout"}})
	r.want(map[string]int{"": 2, "subagent": 3, "wakeup": 1})
}

// The hooks must give the same graph when only the tool events are registered.
func TestClaudeSubagentWithoutLifecycleHooks(t *testing.T) {
	r := newClaudeHookRig(t)
	r.prompt("Audit the config")
	in := map[string]any{"subagent_type": "general-purpose", "description": "Audit config", "prompt": "Audit config.yaml"}
	r.hook("PreToolUse", map[string]any{"tool_name": "Agent", "tool_use_id": "toolu_b1", "tool_input": in})
	r.hook("PreToolUse", map[string]any{"agent_id": "b1111111", "agent_type": "general-purpose", "tool_name": "Read", "tool_use_id": "toolu_b2", "tool_input": map[string]any{"file_path": "/config.yaml"}})
	r.hook("PostToolUse", map[string]any{
		"tool_name": "Agent", "tool_use_id": "toolu_b1", "tool_input": in,
		"tool_response": map[string]any{"status": "completed", "agentId": "b1111111", "content": []any{map[string]any{"type": "text", "text": "Config is fine."}}},
	})
	got := r.want(map[string]int{"": 1, "subagent": 1})
	if !got["subagent"][0].Finalized || got[""][0].Finalized {
		t.Fatalf("agent should be closed and its turn open: %+v", r.runs())
	}
	if _, raw := r.doc(got["subagent"][0].ID); !strings.Contains(raw, "Config is fine.") {
		t.Fatalf("agent reply missing:\n%s", raw)
	}
}

// The transcript reconciler backfills turns the hook missed. It must recognise the
// wakeup and the agents as runs the hook already made.
func TestClaudeReconcilerDoesNotDuplicateTaskRuns(t *testing.T) {
	r := newClaudeHookRig(t)
	subTP := filepath.Join(strings.TrimSuffix(r.tp, ".jsonl"), "subagents", "agent-c1111111.jsonl")
	in := map[string]any{"subagent_type": "Explore", "description": "Find callers", "prompt": "List every caller of Login"}
	agentTurn := func(prompt, toolID, replyID, reply string) {
		r.line(subTP, map[string]any{"type": "user", "isSidechain": true, "agentId": "c1111111", "message": map[string]any{"role": "user", "content": prompt}})
		r.hook("PreToolUse", map[string]any{"agent_id": "c1111111", "agent_type": "Explore", "tool_name": "Grep", "tool_use_id": toolID, "tool_input": map[string]any{"pattern": "Login"}})
		r.line(subTP, map[string]any{"type": "assistant", "isSidechain": true, "agentId": "c1111111", "message": map[string]any{
			"id": replyID, "role": "assistant", "stop_reason": "end_turn", "content": []any{map[string]any{"type": "text", "text": reply}},
		}})
		r.hook("SubagentStop", map[string]any{"agent_id": "c1111111", "agent_type": "Explore", "agent_transcript_path": subTP, "last_assistant_message": reply})
	}

	r.prompt("Find the callers in the background")
	r.hook("PostToolUse", map[string]any{
		"tool_name": "Agent", "tool_use_id": "toolu_c1", "tool_input": in,
		"tool_response": map[string]any{"isAsync": true, "status": "async_launched", "agentId": "c1111111"},
	})
	r.reply(r.tp, "m1", "Searching.")
	r.hook("Stop", map[string]any{"last_assistant_message": "Searching."})
	agentTurn("List every caller of Login", "toolu_g1", "s1", "Three callers.")

	note := r.note("c1111111", "toolu_c1", "completed", `Agent "Find callers" completed`, "Three callers.")
	r.hook("UserPromptSubmit", map[string]any{"prompt": note})
	r.line(r.tp, map[string]any{"type": "user", "origin": map[string]any{"kind": "task-notification"}, "message": map[string]any{"role": "user", "content": note}})
	r.reply(r.tp, "m2", "Login has three callers.")
	r.hook("Stop", map[string]any{"last_assistant_message": "Login has three callers."})

	want := map[string]int{"": 1, "subagent": 1, "wakeup": 1}
	before := r.want(want)
	sync := func() {
		t.Helper()
		if _, err := reconcile.RunOnce(context.Background(), reconcile.Options{
			API: r.ts.URL, Token: testToken, Hostname: "dev-mac", StateDir: t.TempDir(), Lookback: 30 * time.Minute,
			Hermetic: true, ClaudeProjectsDir: filepath.Dir(filepath.Dir(r.tp)),
		}); err != nil {
			t.Fatal(err)
		}
	}
	sync()
	after := r.want(want)
	for kind := range want {
		if after[kind][0].ID != before[kind][0].ID || after[kind][0].PreviousRunID != before[kind][0].PreviousRunID {
			t.Fatalf("reconciling changed the %q run: %+v -> %+v", kind, before[kind][0], after[kind][0])
		}
	}

	// A resumed agent has two runs in one transcript.
	agentTurn("And every caller of Logout", "toolu_g2", "s2", "One caller.")
	want["subagent"] = 2
	r.want(want)
	sync()
	r.want(want)
}

func TestClaudeBackgroundRunSurvivesAFailedUpload(t *testing.T) {
	r := newClaudeHookRig(t)
	r.prompt("Build it")
	r.down.Store(true)
	r.bgBash("toolu_d1", "bd1111111", "npm run build", "Build the site")
	r.want(map[string]int{"": 1})
	r.down.Store(false)
	r.hook("PreToolUse", map[string]any{"tool_name": "Read", "tool_use_id": "toolu_d2", "tool_input": map[string]any{"file_path": "/x"}})
	got := r.want(map[string]int{"": 1, "command": 1})
	if got["command"][0].PreviousRunID != got[""][0].ID {
		t.Fatalf("retried command lost its parent: %+v", got["command"][0])
	}
	r.hook("UserPromptSubmit", map[string]any{"prompt": r.note("bd1111111", "toolu_d1", "completed", "Build done", "")})
	if got = r.want(map[string]int{"": 1, "command": 1}); !got["command"][0].Finalized {
		t.Fatal("retried command was not closed")
	}
}

func TestClaudeAutoBackgroundedCommandGetsARun(t *testing.T) {
	r := newClaudeHookRig(t)
	r.prompt("Run the slow suite")
	in := map[string]any{"command": "go test ./...", "description": "Run Go tests"}
	r.hook("PostToolUse", map[string]any{
		"tool_name": "Bash", "tool_use_id": "toolu_e0", "tool_input": in,
		"tool_response": map[string]any{"stdout": "ok", "stderr": ""},
	})
	r.want(map[string]int{"": 1})
	r.hook("PostToolUse", map[string]any{
		"tool_name": "Bash", "tool_use_id": "toolu_e1", "tool_input": in,
		"tool_response": map[string]any{"stdout": "", "stderr": "", "backgroundTaskId": "be1111111"},
	})
	r.want(map[string]int{"": 1, "command": 1})
}

// A Claude session draws the same graph as Antigravity: tasks under the prompt that
// launched them, and each wakeup under the task that caused it.
func TestClaudeSessionGraphInChrome(t *testing.T) {
	t.Parallel()
	requireChrome(t)
	r := newClaudeHookRig(t)
	launch := func(id, typ, prompt string) {
		r.hook("PostToolUse", map[string]any{
			"tool_name": "Agent", "tool_use_id": "toolu_" + id,
			"tool_input":    map[string]any{"subagent_type": typ, "description": prompt, "prompt": prompt},
			"tool_response": map[string]any{"isAsync": true, "status": "async_launched", "agentId": id},
		})
	}
	r.prompt("Build the site, run the tests, and audit CSP in parallel")
	root := r.want(map[string]int{"": 1})[""][0]
	r.bgBash("toolu_g1", "bg1111111", "npm run build", "Build the site")
	r.bgBash("toolu_g2", "bg2222222", "go test ./...", "Run Go tests")
	launch("ag111111", "Explore", "Audit CSP headers on staging")
	// The build ends mid-turn, so it wakes nobody. The audit ends while Claude is idle.
	r.hook("UserPromptSubmit", map[string]any{"prompt": r.note("bg1111111", "toolu_g1", "completed", `Background command "Build the site" completed (exit code 0)`, "")})
	r.hook("Stop", map[string]any{"last_assistant_message": "Waiting on tests and the audit."})
	r.hook("UserPromptSubmit", map[string]any{"prompt": r.note("ag111111", "toolu_ag111111", "completed", `Agent "Audit CSP headers" completed`, "No unsafe-eval.")})
	r.hook("Stop", map[string]any{"last_assistant_message": "The CSP audit is clean."})

	got := r.want(map[string]int{"": 1, "command": 2, "subagent": 1, "wakeup": 1})
	share := authed(t, r.ts, http.MethodPost, "/runs/"+root.ID+"/share", "{}")
	var sh contract.ShareResponse
	if err := decodeJSON(t, share, &sh); err != nil {
		t.Fatal(err)
	}
	port, ws, logBuf := launchChrome(t)
	setChromeWindow(t, port, ws, 1280, 900)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": r.ts.URL,
	})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": r.ts.URL + "/s/" + sh.ShareID})
	time.Sleep(250 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.getElementById('sessiongraph') && !document.getElementById('sessiongraph').hidden`)
	raw := evalJS(t, ws, `JSON.stringify({
		meta: document.getElementById('sessiongraphmeta').textContent,
		edges: document.querySelectorAll('#sessiongraph path.sg-edge').length,
		nodes: Array.prototype.map.call(document.querySelectorAll('#sessiongraph a.sg-node'), function(n){
			return {id: n.getAttribute('data-step-id'), kind: n.querySelector('.sg-kind').textContent,
				title: n.querySelector('.sg-title').textContent, running: !!n.querySelector('.run-dot'),
				left: n.getBoundingClientRect().left};
		})
	})`)
	var g struct {
		Meta  string
		Edges int
		Nodes []struct {
			ID, Kind, Title string
			Running         bool
			Left            float64
		}
	}
	if err := json.Unmarshal([]byte(raw), &g); err != nil {
		t.Fatal(err)
	}
	if len(g.Nodes) != 5 || g.Edges != 4 || !strings.Contains(g.Meta, "4 background tasks") || !strings.Contains(g.Meta, "1 running") {
		t.Fatalf("graph = %s", raw)
	}
	left := map[string]float64{}
	for _, n := range g.Nodes {
		left[n.ID] = n.Left
		if strings.Contains(n.Title, "<") || n.Running != strings.HasPrefix(n.Title, "Run Go tests") {
			t.Fatalf("unexpected node %+v", n)
		}
	}
	agent, wake := got["subagent"][0], got["wakeup"][0]
	if !(left[root.ID] < left[agent.ID] && left[agent.ID] < left[wake.ID]) {
		t.Fatalf("want prompt, then subagent, then wakeup from left to right: %s", raw)
	}
	if dir := strings.TrimSpace(os.Getenv("STEP23_SAVE_BG_SHOTS")); dir != "" {
		writeBGShot(t, ws, filepath.Join(dir, "claude-session-graph.png"))
	}
}
