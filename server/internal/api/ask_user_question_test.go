package api

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	colltrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/23Step/23step/cli/pkg/contract"
)

func TestAskUserQuestionSpecialStateAcrossLiveRunsAndSessions(t *testing.T) {
	srv, err := New(Config{
		Token:      testToken,
		MediaKey:   testMediaKey,
		Storage:    "local",
		LocalDir:   t.TempDir(),
		OwnerEmail: testOwner,
		ServeMCP:   "1",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	createRes := authed(t, ts, http.MethodPost, "/runs", `{
		"screen_w": 1440,
		"screen_h": 900,
		"scale": 2,
		"session_id": "claude-sess-ask-1",
		"conversation_id": "conv-ask-1",
		"session_title": "Install 23step Claude Hooks",
		"prompt": "Set up 23step hooks for Claude Code"
	}`)
	var created contract.CreateRunResponse
	if err := decodeJSON(t, createRes, &created); err != nil {
		t.Fatal(err)
	}
	shareRes := authed(t, ts, http.MethodPost, "/runs/"+created.RunID+"/share", `{}`)
	var shared contract.ShareResponse
	if err := decodeJSON(t, shareRes, &shared); err != nil {
		t.Fatal(err)
	}

	sendOTLPSpan := func(spanByte byte, tsNano int64, hookEvent, toolName, argsJSON, resultText string) {
		t.Helper()
		attrs := []*commonpb.KeyValue{
			{Key: "step23.session_id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "claude-sess-ask-1"}}},
			{Key: "gen_ai.client.hook.event", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: hookEvent}}},
			{Key: "gen_ai.client.name", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "claude-code"}}},
			{Key: "gen_ai.request.model", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "claude-opus-4-7"}}},
		}
		if toolName != "" {
			attrs = append(attrs, &commonpb.KeyValue{Key: "gen_ai.tool.name", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: toolName}}})
		}
		if argsJSON != "" {
			attrs = append(attrs, &commonpb.KeyValue{Key: "gen_ai.tool.call.arguments", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: argsJSON}}})
		}
		if resultText != "" {
			attrs = append(attrs, &commonpb.KeyValue{Key: "gen_ai.tool.call.result", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: resultText}}})
		}
		req := &colltrace.ExportTraceServiceRequest{
			ResourceSpans: []*tracepb.ResourceSpans{{
				Resource: &resourcepb.Resource{
					Attributes: []*commonpb.KeyValue{
						{Key: "step23.run_id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: created.RunID}}},
					},
				},
				ScopeSpans: []*tracepb.ScopeSpans{{
					Spans: []*tracepb.Span{{
						TraceId:           bytes.Repeat([]byte{0x42}, 16),
						SpanId:            bytes.Repeat([]byte{spanByte}, 8),
						Name:              "gen_ai.client.hook." + hookEvent,
						StartTimeUnixNano: uint64(tsNano),
						EndTimeUnixNano:   uint64(tsNano + int64(50*time.Millisecond)),
						Attributes:        attrs,
					}},
				}},
			}},
		}
		raw, merr := protojson.Marshal(req)
		if merr != nil {
			t.Fatal(merr)
		}
		res := authed(t, ts, http.MethodPost, "/v1/traces", string(raw))
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("OTLP post status = %d", res.StatusCode)
		}
	}

	baseNano := time.Now().Add(-20 * time.Second).UnixNano()
	// Emit an initial tool call + result, then Claude's AskUserQuestion PreToolUse as the last step.
	// Options appear before "question" (>300 bytes in) just like real Claude Code payloads.
	claudeAskArgs := `{"questions":[{"header":"Scope","multiSelect":false,"options":[{"description":"Writes hook entries into .claude/settings.local.json in the current workspace","label":"This repository (Recommended)"},{"description":"Writes hook entries into ~/.claude/settings.json for all projects","label":"Global (all Claude Code projects)"}],"question":"Where should the 23step Claude Code hooks be installed?"},{"header":"Overlay","multiSelect":false,"options":[{"description":"Installs and launches the native desktop overlay","label":"Yes, install desktop overlay"},{"description":"Only install CLI + Claude Code hooks","label":"Skip desktop overlay"}],"question":"Should the 23step Overlay Electron desktop app also be installed?"}]}`
	sendOTLPSpan(0x01, baseNano, "PreToolUse", "Bash", `{"command":"which 23step"}`, "")
	sendOTLPSpan(0x02, baseNano+int64(time.Second), "PostToolUse", "Bash", "", "/usr/local/bin/23step")
	sendOTLPSpan(0x03, baseNano+int64(2*time.Second), "PreToolUse", "AskUserQuestion", claudeAskArgs, "")

	// 1. Live snapshot (/app/live/snapshot) surfaces waiting_for_user stage, status, question activity, and paused progress.
	snapRes := sessionReq(t, http.MethodGet, ts.URL+"/app/live/snapshot", "", testOwner)
	var snap livePayload
	if err := decodeJSON(t, snapRes, &snap); err != nil {
		t.Fatal(err)
	}
	if len(snap.Agents) != 1 {
		t.Fatalf("expected 1 live agent, got %d", len(snap.Agents))
	}
	ag := snap.Agents[0]
	if !ag.Running || ag.Status != contract.StepStatusWaitingForUser || ag.StatusLabel != "Waiting for user" {
		t.Fatalf("live agent status = (running=%v, status=%q, label=%q), want waiting_for_user", ag.Running, ag.Status, ag.StatusLabel)
	}
	if ag.Stage != "waiting_for_user" || ag.StageLabel != "Waiting for user" || ag.StageColor != "#ef4444" {
		t.Fatalf("live agent stage = (%q, %q, %q)", ag.Stage, ag.StageLabel, ag.StageColor)
	}
	if !strings.Contains(ag.Activity, "Where should the 23step Claude Code hooks be installed?") || !strings.Contains(ag.Activity, "(+1 more)") {
		t.Fatalf("live agent activity missing extracted question: %q", ag.Activity)
	}
	if ag.ProgressCeiling != ag.Progress || ag.ETASeconds != 0 || ag.ProgressLabel != "Waiting for your answer" {
		t.Fatalf("live agent progress should pause while waiting: prog=%d ceil=%d eta=%d label=%q", ag.Progress, ag.ProgressCeiling, ag.ETASeconds, ag.ProgressLabel)
	}

	// 2. Runs page (/app/runs cards & list view + status filter) surfaces waiting_for_user.
	runsHTML := readBody(t, sessionReq(t, http.MethodGet, ts.URL+"/app/runs", "", testOwner))
	for _, want := range []string{
		`is-waiting`,
		`data-step-status="waiting_for_user"`,
		`Waiting for user`,
		`Where should the 23step Claude Code hooks be installed?`,
		`<option value="waiting_for_user"`,
	} {
		if !strings.Contains(runsHTML, want) {
			t.Fatalf("/app/runs cards HTML missing %q", want)
		}
	}
	runsListHTML := readBody(t, sessionReq(t, http.MethodGet, ts.URL+"/app/runs?layout=list", "", testOwner))
	if !strings.Contains(runsListHTML, `is-waiting`) || !strings.Contains(runsListHTML, `Question: Where should the 23step Claude Code hooks be installed?`) {
		t.Fatalf("/app/runs?layout=list missing waiting row or question subtitle:\n%s", runsListHTML)
	}
	waitFilterHTML := readBody(t, sessionReq(t, http.MethodGet, ts.URL+"/app/runs?status=waiting_for_user", "", testOwner))
	if !strings.Contains(waitFilterHTML, created.RunID) || !strings.Contains(waitFilterHTML, "Status: Waiting for user") {
		t.Fatalf("/app/runs?status=waiting_for_user did not match waiting run")
	}
	runningOnlyHTML := readBody(t, sessionReq(t, http.MethodGet, ts.URL+"/app/runs?status=running", "", testOwner))
	if strings.Contains(runningOnlyHTML, `data-run-id="`+created.RunID+`"`) {
		t.Fatalf("/app/runs?status=running should exclude waiting_for_user run")
	}

	// 3. Sessions page (/app/sessions JSON, HTML, status filter, and /app/sessions/{id} detail) surfaces waiting_for_user.
	sessJSONReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/sessions", nil)
	sessJSONReq.Header.Set("Accept", "application/json")
	sessJSONReq.AddCookie(stepCookie(testOwner))
	sessJSONRes, err := http.DefaultClient.Do(sessJSONReq)
	if err != nil {
		t.Fatal(err)
	}
	var sessList struct {
		Count    int             `json:"count"`
		Sessions []listedSession `json:"sessions"`
	}
	if err := decodeJSON(t, sessJSONRes, &sessList); err != nil {
		t.Fatal(err)
	}
	if sessList.Count != 1 || sessList.Sessions[0].Status != contract.StepStatusWaitingForUser || sessList.Sessions[0].StatusLabel != "Waiting for user" {
		t.Fatalf("expected session status waiting_for_user, got %+v", sessList.Sessions)
	}
	if len(sessList.Sessions[0].PreviewRuns) != 1 || sessList.Sessions[0].PreviewRuns[0].Status != contract.StepStatusWaitingForUser {
		t.Fatalf("expected session mini-run status waiting_for_user, got %+v", sessList.Sessions[0].PreviewRuns)
	}
	sessHTML := readBody(t, sessionReq(t, http.MethodGet, ts.URL+"/app/sessions", "", testOwner))
	if !strings.Contains(sessHTML, `data-session-status="waiting_for_user"`) || !strings.Contains(sessHTML, `is-waiting`) || !strings.Contains(sessHTML, `Waiting for user`) {
		t.Fatalf("/app/sessions HTML missing waiting_for_user state")
	}
	sessWaitFilterReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/sessions?status=waiting_for_user", nil)
	sessWaitFilterReq.Header.Set("Accept", "application/json")
	sessWaitFilterReq.AddCookie(stepCookie(testOwner))
	sessWaitFilterRes, err := http.DefaultClient.Do(sessWaitFilterReq)
	if err != nil {
		t.Fatal(err)
	}
	var sessWaitFiltered struct {
		Count int `json:"count"`
	}
	if err := decodeJSON(t, sessWaitFilterRes, &sessWaitFiltered); err != nil || sessWaitFiltered.Count != 1 {
		t.Fatalf("/app/sessions?status=waiting_for_user count=%d err=%v", sessWaitFiltered.Count, err)
	}
	sessDetailHTML := readBody(t, sessionReq(t, http.MethodGet, ts.URL+"/app/sessions/claude-sess-ask-1", "", testOwner))
	if !strings.Contains(sessDetailHTML, `is-waiting`) || !strings.Contains(sessDetailHTML, `Waiting for user`) {
		t.Fatalf("/app/sessions/{id} detail HTML missing waiting_for_user state")
	}

	// 4. Step JSON (/s/{share}.json) surfaces waiting_for_user and extracted question detail.
	var stepDoc contract.StepDocument
	if err := decodeJSON(t, sessionReq(t, http.MethodGet, ts.URL+"/s/"+shared.ShareID+".json", "", testOwner), &stepDoc); err != nil {
		t.Fatal(err)
	}
	if stepDoc.StepStatus != contract.StepStatusWaitingForUser || stepDoc.StepStatusLabel != "Waiting for user" || !strings.Contains(stepDoc.StepStatusDetail, "Where should the 23step Claude Code hooks be installed?") {
		t.Fatalf("StepDocument waiting state = (%q, %q, %q)", stepDoc.StepStatus, stepDoc.StepStatusLabel, stepDoc.StepStatusDetail)
	}

	// 5. User answers AskUserQuestion -> PostToolUse arrives -> all surfaces immediately resume "running"!
	sendOTLPSpan(0x04, baseNano+int64(8*time.Second), "PostToolUse", "AskUserQuestion", "", "Your questions have been answered: Scope=This repository, Overlay=Yes")

	var resumedSnap livePayload
	if err := decodeJSON(t, sessionReq(t, http.MethodGet, ts.URL+"/app/live/snapshot", "", testOwner), &resumedSnap); err != nil {
		t.Fatal(err)
	}
	if len(resumedSnap.Agents) != 1 || resumedSnap.Agents[0].Status != contract.StepStatusRunning || resumedSnap.Agents[0].Stage == "waiting_for_user" {
		t.Fatalf("expected live agent to resume running after answer, got %+v", resumedSnap.Agents)
	}
	afterAnswerWaitHTML := readBody(t, sessionReq(t, http.MethodGet, ts.URL+"/app/runs?status=waiting_for_user", "", testOwner))
	if strings.Contains(afterAnswerWaitHTML, `data-run-id="`+created.RunID+`"`) {
		t.Fatalf("answered run should no longer match status=waiting_for_user")
	}
	afterAnswerRunHTML := readBody(t, sessionReq(t, http.MethodGet, ts.URL+"/app/runs?status=running", "", testOwner))
	if !strings.Contains(afterAnswerRunHTML, `data-run-id="`+created.RunID+`"`) {
		t.Fatalf("answered unfinalized run should match status=running")
	}

	// 6. Finalize -> transitions cleanly to completed.
	authed(t, ts, http.MethodPost, "/runs/"+created.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()
	var finalDoc contract.StepDocument
	if err := decodeJSON(t, sessionReq(t, http.MethodGet, ts.URL+"/s/"+shared.ShareID+".json", "", testOwner), &finalDoc); err != nil {
		t.Fatal(err)
	}
	if !finalDoc.Finalized || finalDoc.StepStatus != contract.StepStatusCompleted || finalDoc.StepStatusLabel != "Completed" {
		t.Fatalf("finalized StepDocument = (%v, %q, %q)", finalDoc.Finalized, finalDoc.StepStatus, finalDoc.StepStatusLabel)
	}
}

func TestGeminiWaitingForUserHooksFramesAndNotification(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Fatal("python3 is required")
	}
	script := filepath.Clean("../../../.agents/hooks/step23_otel.py")
	if _, err := os.Stat(script); err != nil {
		t.Fatal(err)
	}

	srv, err := New(Config{
		Token:      testToken,
		MediaKey:   testMediaKey,
		Storage:    "local",
		LocalDir:   t.TempDir(),
		OwnerEmail: testOwner,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	fakeHome := t.TempDir()
	env := append(os.Environ(),
		"HOME="+fakeHome,
		"STEP23_OTEL_KEY="+testToken,
		"STEP23_OTEL_ENDPOINT="+ts.URL,
		"STEP23_API="+ts.URL,
		"STEP23_OTEL_TIMEOUT=15",
		"STEP23_DISABLE_BG_WATCHER=1",
		"STEP23_DISABLE_TURN_WATCHER=1",
	)
	fireHook := func(payload string) string {
		t.Helper()
		cmd := exec.Command("python3", script)
		cmd.Stdin = strings.NewReader(payload)
		cmd.Env = env
		out, herr := cmd.CombinedOutput()
		if herr != nil {
			t.Fatalf("hook failed: %v\nout=%s", herr, out)
		}
		return strings.TrimSpace(string(out))
	}

	// =========================================================================
	// Part 1: Antigravity (gemini-agent-*) ask_question + background screenshots
	// =========================================================================
	agyConvID := "agy-wait-frames-1"
	tStart := time.Now().UTC().Add(-30 * time.Second)
	agyTranscript := filepath.Join(t.TempDir(), "transcript.jsonl")
	tLine0 := `{"step_index":0,"type":"USER_INPUT","status":"DONE","created_at":"` + tStart.Format(time.RFC3339Nano) + `","content":"<USER_REQUEST>\nSet up deployment pipeline\n</USER_REQUEST>"}`
	tLine1 := `{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + tStart.Add(2*time.Second).Format(time.RFC3339Nano) + `","model":"gemini-4-carbon-high","tool_calls":[{"name":"ask_question","args":{"questions":"[{\"question\":\"Which cloud region should we deploy to?\"}]"}}]}`
	if err := os.WriteFile(agyTranscript, []byte(tLine0+"\n"+tLine1+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	fireHook(`{"hookEventName":"PreInvocation","conversationId":"` + agyConvID + `","invocationNum":1,"lastUserInput":"<USER_REQUEST>\nSet up deployment pipeline\n</USER_REQUEST>","transcriptPath":"` + filepath.ToSlash(agyTranscript) + `"}`)
	askOut := fireHook(`{"hookEventName":"PreToolUse","conversationId":"` + agyConvID + `","stepIdx":1,"timestamp":"` + tStart.Add(2*time.Second).Format(time.RFC3339Nano) + `","toolCall":{"id":"tc-ask-1","name":"ask_question","args":{"questions":"[{\"question\":\"Which cloud region should we deploy to?\"}]"}},"transcriptPath":"` + filepath.ToSlash(agyTranscript) + `"}`)
	if askOut != `{"decision": "allow"}` {
		t.Fatalf("Antigravity PreToolUse stdout = %q", askOut)
	}

	var snap1 livePayload
	if err := decodeJSON(t, sessionReq(t, http.MethodGet, ts.URL+"/app/live/snapshot", "", testOwner), &snap1); err != nil {
		t.Fatal(err)
	}
	if len(snap1.Agents) != 1 {
		t.Fatalf("expected 1 live Antigravity agent, got %d", len(snap1.Agents))
	}
	agyRunID := snap1.Agents[0].RunID
	if snap1.Agents[0].Status != contract.StepStatusWaitingForUser || !strings.Contains(snap1.Agents[0].Activity, "Which cloud region should we deploy to?") {
		t.Fatalf("Antigravity live agent before frames = %+v", snap1.Agents[0])
	}

	// Simulate passive background 23step timer/click screenshots arriving AFTER ask_question
	// while the user switches windows to inspect /app/runs.
	laterFrameTS := tStart.Add(15 * time.Second).Format(time.RFC3339Nano)
	up := postFrame(t, ts, agyRunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerTimer, Ts: laterFrameTS,
		X: 100, Y: 100, WindowTitle: "Runs — 23step", App: "Google Chrome",
	}, false)
	putPNG(t, up.UploadURL, tinyPNG(t))

	// Run MUST remain waiting_for_user across live snapshot, /app/runs, and /app/sessions!
	var snapAfterFrame livePayload
	if err := decodeJSON(t, sessionReq(t, http.MethodGet, ts.URL+"/app/live/snapshot", "", testOwner), &snapAfterFrame); err != nil {
		t.Fatal(err)
	}
	if len(snapAfterFrame.Agents) != 1 || snapAfterFrame.Agents[0].Status != contract.StepStatusWaitingForUser || snapAfterFrame.Agents[0].Stage != "waiting_for_user" {
		t.Fatalf("passive screenshot frame wiped out waiting_for_user: %+v", snapAfterFrame.Agents)
	}
	runsWaitHTML := readBody(t, sessionReq(t, http.MethodGet, ts.URL+"/app/runs?status=waiting_for_user", "", testOwner))
	if !strings.Contains(runsWaitHTML, agyRunID) || !strings.Contains(runsWaitHTML, "Which cloud region should we deploy to?") {
		t.Fatalf("/app/runs?status=waiting_for_user missing Antigravity run after passive frame")
	}

	// User answers ask_question -> PostToolUse clears waiting_for_user back to running, then Stop completes.
	fireHook(`{"hookEventName":"PostToolUse","conversationId":"` + agyConvID + `","stepIdx":1,"timestamp":"` + tStart.Add(20*time.Second).Format(time.RFC3339Nano) + `","toolCall":{"id":"tc-ask-1","name":"ask_question","args":{"questions":"[{\"question\":\"Which cloud region should we deploy to?\"}]"}},"toolResponse":"Q1: Which cloud region should we deploy to?\nA1: europe-west1"}`)
	var snapAnswered livePayload
	if err := decodeJSON(t, sessionReq(t, http.MethodGet, ts.URL+"/app/live/snapshot", "", testOwner), &snapAnswered); err != nil {
		t.Fatal(err)
	}
	if len(snapAnswered.Agents) != 1 || snapAnswered.Agents[0].Status != contract.StepStatusRunning {
		t.Fatalf("expected Antigravity run to resume running after PostToolUse, got %+v", snapAnswered.Agents)
	}
	tLine2 := `{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + tStart.Add(22*time.Second).Format(time.RFC3339Nano) + `","model":"gemini-4-carbon-high","content":"Deploying to europe-west1."}`
	_ = os.WriteFile(agyTranscript, []byte(tLine0+"\n"+tLine1+"\n"+tLine2+"\n"), 0o600)
	fireHook(`{"hookEventName":"Stop","conversationId":"` + agyConvID + `","transcriptPath":"` + filepath.ToSlash(agyTranscript) + `"}`)

	// =========================================================================
	// Part 2: Gemini CLI ask_user tool + Notification(ToolPermission) hook
	// =========================================================================
	findAgent := func(snap livePayload, sessionID string) *LiveAgent {
		for i := range snap.Agents {
			if snap.Agents[i].SessionID == sessionID {
				return &snap.Agents[i]
			}
		}
		return nil
	}
	gcliSess := "gcli-e2e-wait-1"
	wantGcliSessID := "gemini-agent-" + gcliSess
	gStart := time.Now().UTC().Add(-10 * time.Second)
	if out := fireHook(`{"hook_event_name":"BeforeAgent","session_id":"` + gcliSess + `","timestamp":"` + gStart.Format(time.RFC3339Nano) + `","prompt":"Configure release environment"}`); out != "{}" {
		t.Fatalf("BeforeAgent stdout = %q", out)
	}
	if out := fireHook(`{"hook_event_name":"BeforeTool","session_id":"` + gcliSess + `","timestamp":"` + gStart.Add(time.Second).Format(time.RFC3339Nano) + `","tool_name":"ask_user","tool_input":{"questions":[{"header":"Target","question":"Should we run database migrations now?","type":"yesno"}]}}`); out != "{}" {
		t.Fatalf("BeforeTool(ask_user) stdout = %q", out)
	}

	var gSnapAsk livePayload
	if err := decodeJSON(t, sessionReq(t, http.MethodGet, ts.URL+"/app/live/snapshot", "", testOwner), &gSnapAsk); err != nil {
		t.Fatal(err)
	}
	gAgentAsk := findAgent(gSnapAsk, wantGcliSessID)
	if gAgentAsk == nil || gAgentAsk.Status != contract.StepStatusWaitingForUser || !strings.Contains(gAgentAsk.Activity, "Should we run database migrations now?") {
		t.Fatalf("Gemini CLI ask_user live state = %+v (all=%+v)", gAgentAsk, gSnapAsk.Agents)
	}

	// User answers ask_user -> AfterTool resumes running.
	fireHook(`{"hook_event_name":"AfterTool","session_id":"` + gcliSess + `","timestamp":"` + gStart.Add(3*time.Second).Format(time.RFC3339Nano) + `","tool_name":"ask_user","tool_response":"yes"}`)
	var gSnapAfterAsk livePayload
	if err := decodeJSON(t, sessionReq(t, http.MethodGet, ts.URL+"/app/live/snapshot", "", testOwner), &gSnapAfterAsk); err != nil {
		t.Fatal(err)
	}
	gAgentAfterAsk := findAgent(gSnapAfterAsk, wantGcliSessID)
	if gAgentAfterAsk == nil || gAgentAfterAsk.Status != contract.StepStatusRunning {
		t.Fatalf("Gemini CLI after ask_user answer = %+v", gAgentAfterAsk)
	}

	// Gemini CLI pauses on tool confirmation -> Notification(ToolPermission) enters waiting_for_user!
	notifOut := fireHook(`{"hook_event_name":"Notification","session_id":"` + gcliSess + `","timestamp":"` + gStart.Add(4*time.Second).Format(time.RFC3339Nano) + `","notification_type":"ToolPermission","message":"Gemini CLI requires approval to execute tool: run_shell_command","details":{"toolName":"run_shell_command","command":"./migrate.sh"}}`)
	if notifOut != "{}" {
		t.Fatalf("Notification(ToolPermission) stdout = %q", notifOut)
	}
	var gSnapPerm livePayload
	if err := decodeJSON(t, sessionReq(t, http.MethodGet, ts.URL+"/app/live/snapshot", "", testOwner), &gSnapPerm); err != nil {
		t.Fatal(err)
	}
	gAgentPerm := findAgent(gSnapPerm, wantGcliSessID)
	if gAgentPerm == nil || gAgentPerm.Status != contract.StepStatusWaitingForUser || !strings.Contains(gAgentPerm.Activity, "Gemini CLI requires approval to execute tool: run_shell_command") {
		t.Fatalf("Gemini CLI Notification(ToolPermission) live state = %+v", gAgentPerm)
	}
	gcliRunsHTML := readBody(t, sessionReq(t, http.MethodGet, ts.URL+"/app/runs?status=waiting_for_user", "", testOwner))
	if !strings.Contains(gcliRunsHTML, gAgentPerm.RunID) {
		t.Fatalf("/app/runs?status=waiting_for_user missing Gemini CLI ToolPermission run")
	}

	// User approves tool -> BeforeTool / AfterTool clears waiting_for_user -> AfterAgent completes!
	fireHook(`{"hook_event_name":"BeforeTool","session_id":"` + gcliSess + `","timestamp":"` + gStart.Add(6*time.Second).Format(time.RFC3339Nano) + `","tool_name":"run_shell_command","tool_input":{"command":"./migrate.sh"}}`)
	var gSnapApproved livePayload
	if err := decodeJSON(t, sessionReq(t, http.MethodGet, ts.URL+"/app/live/snapshot", "", testOwner), &gSnapApproved); err != nil {
		t.Fatal(err)
	}
	gAgentApproved := findAgent(gSnapApproved, wantGcliSessID)
	if gAgentApproved == nil || gAgentApproved.Status != contract.StepStatusRunning {
		t.Fatalf("expected Gemini CLI run to resume running upon BeforeTool after approval, got %+v", gAgentApproved)
	}
	fireHook(`{"hook_event_name":"AfterTool","session_id":"` + gcliSess + `","timestamp":"` + gStart.Add(7*time.Second).Format(time.RFC3339Nano) + `","tool_name":"run_shell_command","tool_response":"Migrations complete"}`)
	fireHook(`{"hook_event_name":"AfterAgent","session_id":"` + gcliSess + `","timestamp":"` + gStart.Add(8*time.Second).Format(time.RFC3339Nano) + `","prompt_response":"Migrations finished successfully."}`)

	completedRunsHTML := readBody(t, sessionReq(t, http.MethodGet, ts.URL+"/app/runs?status=completed", "", testOwner))
	if !strings.Contains(completedRunsHTML, gAgentPerm.RunID) {
		t.Fatalf("expected completed Gemini CLI run in /app/runs?status=completed")
	}
}

func TestDeletedConversationClearsWaitingForUserAcrossWebAppSurfaces(t *testing.T) {
	srv, err := New(Config{
		Token:           testToken,
		MediaKey:        testMediaKey,
		Storage:         "local",
		LocalDir:        t.TempDir(),
		OwnerEmail:      testOwner,
		StaleRunTimeout: 30 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	createRes := authed(t, ts, http.MethodPost, "/runs", `{
		"screen_w": 1440,
		"screen_h": 900,
		"scale": 2,
		"session_id": "gemini-agent-deleted-conv-1",
		"conversation_id": "deleted-conv-1",
		"session_title": "Interactive Question Prompting",
		"prompt": "Ask me a question"
	}`)
	var created contract.CreateRunResponse
	if err := decodeJSON(t, createRes, &created); err != nil {
		t.Fatal(err)
	}
	shareRes := authed(t, ts, http.MethodPost, "/runs/"+created.RunID+"/share", `{}`)
	var shared contract.ShareResponse
	if err := decodeJSON(t, shareRes, &shared); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	tsNano := now.Add(-3 * time.Minute).UnixNano()
	req := &colltrace.ExportTraceServiceRequest{
		ResourceSpans: []*tracepb.ResourceSpans{{
			Resource: &resourcepb.Resource{
				Attributes: []*commonpb.KeyValue{
					{Key: "step23.run_id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: created.RunID}}},
				},
			},
			ScopeSpans: []*tracepb.ScopeSpans{{
				Spans: []*tracepb.Span{{
					TraceId:           bytes.Repeat([]byte{0x55}, 16),
					SpanId:            bytes.Repeat([]byte{0x09}, 8),
					Name:              "gen_ai.client.hook.PreToolUse",
					StartTimeUnixNano: uint64(tsNano),
					EndTimeUnixNano:   uint64(tsNano + int64(20*time.Millisecond)),
					Attributes: []*commonpb.KeyValue{
						{Key: "step23.session_id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "gemini-agent-deleted-conv-1"}}},
						{Key: "gen_ai.client.hook.event", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "PreToolUse"}}},
						{Key: "gen_ai.client.name", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "gemini"}}},
						{Key: "gen_ai.tool.name", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "ask_question"}}},
						{Key: "gen_ai.tool.call.arguments", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: `{"questions":[{"question":"What would you like to work on today?"}]}`}}},
					},
				}},
			}},
		}},
	}
	rawOTLP, err := protojson.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	otlpRes := authed(t, ts, http.MethodPost, "/v1/traces", string(rawOTLP))
	otlpRes.Body.Close()
	if otlpRes.StatusCode != http.StatusOK {
		t.Fatalf("OTLP post status = %d", otlpRes.StatusCode)
	}

	// Verify run is waiting_for_user before deletion reconcile.
	var beforeSnap livePayload
	if err := decodeJSON(t, sessionReq(t, http.MethodGet, ts.URL+"/app/live/snapshot", "", testOwner), &beforeSnap); err != nil {
		t.Fatal(err)
	}
	if len(beforeSnap.Agents) != 1 || beforeSnap.Agents[0].Status != contract.StepStatusWaitingForUser {
		t.Fatalf("expected waiting_for_user before deletion reconcile, got %+v", beforeSnap.Agents)
	}

	// Reconciler sends deleted-conversation finalization payload.
	recBody := `{"hostname":"mac-1.home","sessions":[{"harness":"gemini","session_id":"gemini-agent-deleted-conv-1","conversation_id":"deleted-conv-1","idle":true,"runs":[{"run_id":"` + created.RunID + `","finalized":true,"outcome":"stopped_by_user","status":"USER_CANCELED","reason":"Conversation deleted"}]}]}`
	recRes := authed(t, ts, http.MethodPost, "/runs/reconcile", recBody)
	var recOut contract.ReconcileResponse
	if err := decodeJSON(t, recRes, &recOut); err != nil {
		t.Fatal(err)
	}
	if recOut.RunsFinalized != 1 {
		t.Fatalf("expected RunsFinalized=1, got %+v", recOut)
	}

	// StepDocument, /app/live/snapshot, and /app/runs?status=waiting_for_user must all clear waiting_for_user.
	var doc contract.StepDocument
	if err := decodeJSON(t, sessionReq(t, http.MethodGet, ts.URL+"/s/"+shared.ShareID+".json", "", testOwner), &doc); err != nil {
		t.Fatal(err)
	}
	if !doc.Finalized || doc.StepStatus != contract.StepStatusStoppedByUser || doc.StepStatusDetail != "Conversation deleted" {
		t.Fatalf("after deletion StepDocument = (finalized=%v status=%q detail=%q)", doc.Finalized, doc.StepStatus, doc.StepStatusDetail)
	}

	var afterSnap livePayload
	if err := decodeJSON(t, sessionReq(t, http.MethodGet, ts.URL+"/app/live/snapshot", "", testOwner), &afterSnap); err != nil {
		t.Fatal(err)
	}
	if len(afterSnap.Agents) != 1 || afterSnap.Agents[0].Running || afterSnap.Agents[0].Status != contract.StepStatusStoppedByUser || afterSnap.Agents[0].Stage != "stopped" {
		t.Fatalf("after deletion live snapshot = %+v, want stopped_by_user/stopped", afterSnap.Agents)
	}

	waitHTML := readBody(t, sessionReq(t, http.MethodGet, ts.URL+"/app/runs?status=waiting_for_user", "", testOwner))
	if strings.Contains(waitHTML, `data-run-id="`+created.RunID+`"`) {
		t.Fatalf("deleted conversation run still appears under /app/runs?status=waiting_for_user")
	}
}
