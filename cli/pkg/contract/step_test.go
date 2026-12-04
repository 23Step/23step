package contract

import (
	"strings"
	"testing"
	"time"
)

func TestIsFrameSidecar(t *testing.T) {
	ok := []string{
		"000001.json",
		"000015.json",
		"runs/abc/frames/000015.json",
	}
	for _, name := range ok {
		if !IsFrameSidecar(name) {
			t.Fatalf("want sidecar %s", name)
		}
	}
	bad := []string{
		"000015.annotations.json",
		"runs/abc/frames/000015.annotations.json",
		"000015.json.bak",
		"15.json",
		"000015.JSON",
		"notes.json",
		"000015.png",
		"",
	}
	for _, name := range bad {
		if IsFrameSidecar(name) {
			t.Fatalf("not a sidecar %s", name)
		}
	}
}

func TestFormatStepDuration(t *testing.T) {
	cases := []struct {
		ms      int64
		running bool
		want    string
	}{
		{0, false, "0s"},
		{450, false, "<1s"},
		{450, true, "0s"},
		{4200, false, "4s"},
		{42900, true, "42s"},
		{65000, false, "1m 05s"},
		{125000, true, "2m 05s"},
		{3845000, false, "1h 04m"},
		{3845000, true, "1h 04m 05s"},
		{97200000, false, "1d 3h"},
	}
	for _, tc := range cases {
		if got := FormatStepDuration(tc.ms, tc.running); got != tc.want {
			t.Fatalf("FormatStepDuration(%d, %v) = %q, want %q", tc.ms, tc.running, got, tc.want)
		}
	}
}

func TestComputeStepTiming(t *testing.T) {
	now := time.Date(2026, 11, 20, 2, 0, 30, 0, time.UTC)

	// Live duration is the event span, not created→now, and does not tick.
	s1, _ := EntrySpanFromTS("2026-11-20T01:59:58Z", 0)
	s2, _ := EntrySpanFromTS("2026-11-20T02:00:10Z", 500)
	dur, liveStart := ComputeStepTiming("2026-11-20T02:00:00Z", false, "", []EntrySpan{s1, s2}, now)
	if dur != 12500 || liveStart != s1.Start.UnixMilli() {
		t.Fatalf("live same-clock got dur=%d liveStart=%d", dur, liveStart)
	}
	later := now.Add(5 * time.Minute)
	durLater, _ := ComputeStepTiming("2026-11-20T02:00:00Z", false, "", []EntrySpan{s1, s2}, later)
	if durLater != dur {
		t.Fatalf("live duration changed with the clock: %d vs %d", dur, durLater)
	}

	// Finalized step on same clock spans start through finalize/last entry.
	finDur, finLive := ComputeStepTiming("2026-11-20T02:00:00Z", true, "2026-11-20T02:00:42Z", []EntrySpan{s1, s2}, now)
	if finDur != 44000 || finLive != 0 {
		t.Fatalf("finalized same-clock got dur=%d liveStart=%d", finDur, finLive)
	}

	// Finalized step with synthetic past frame timestamps uses entry span rather than mixing wall clocks.
	old1, _ := EntrySpanFromTS("2026-01-01T00:00:00Z", 0)
	old2, _ := EntrySpanFromTS("2026-01-01T00:00:42Z", 0)
	synDur, synLive := ComputeStepTiming("2026-11-20T02:00:00Z", true, "2026-11-20T02:00:01Z", []EntrySpan{old1, old2}, now)
	if synDur != 42000 || synLive != 0 {
		t.Fatalf("finalized synthetic got dur=%d liveStart=%d", synDur, synLive)
	}
}

func TestClassifyAndResolveStepStatus(t *testing.T) {
	cases := []struct {
		name     string
		outcome  string
		status   string
		reason   string
		wantCode string
		wantLbl  string
	}{
		{"normal", "", "NO_TOOL_CALL", "", StepStatusCompleted, "Completed"},
		{"cursor_completed", "completed", "completed", "", StepStatusCompleted, "Completed"},
		{"agy_token_budget", "", "MAX_TOKEN_BUDGET_EXCEEDED", "", StepStatusQuotaExceeded, "Out of quota"},
		{"resource_exhausted", "error", "RESOURCE_EXHAUSTED", "Quota exceeded for model", StepStatusQuotaExceeded, "Out of quota"},
		{"http_429_reason", "", "ERROR", "API returned HTTP 429: rate limit exceeded " + fakeToken("sk_live_", "secret123456"), StepStatusQuotaExceeded, "Out of quota"},
		{"agy_user_canceled", "", "USER_CANCELED", "", StepStatusStoppedByUser, "Stopped by user"},
		{"cursor_aborted", "", "aborted", "Canceled by user", StepStatusStoppedByUser, "Stopped by user"},
		{"runtime_error", "", "ERROR", "upstream connection reset", StepStatusError, "Failed"},
		{"max_invocations", "", "MAX_INVOCATIONS", "", StepStatusError, "Failed"},
	}
	for _, tc := range cases {
		got, det := ClassifyStepOutcome(tc.outcome, tc.status, tc.reason)
		if got != tc.wantCode {
			t.Fatalf("%s: ClassifyStepOutcome(%q,%q,%q) = %q, want %q", tc.name, tc.outcome, tc.status, tc.reason, got, tc.wantCode)
		}
		if FormatStepStatusLabel(got) != tc.wantLbl {
			t.Fatalf("%s: label = %q, want %q", tc.name, FormatStepStatusLabel(got), tc.wantLbl)
		}
		if strings.Contains(det, "sk_live_") {
			t.Fatalf("%s: detail leaked secret: %q", tc.name, det)
		}
	}

	// Unfinalized run is always running.
	st, lbl, _ := ResolveStepStatus(false, StepStatusQuotaExceeded, "ignored while live", nil)
	if st != StepStatusRunning || lbl != "Running" {
		t.Fatalf("live step got %q / %q", st, lbl)
	}

	// Mid-turn tool error followed by normal assistant response resolves to completed.
	midTurnEvents := []TraceEvent{
		{Kind: "user_prompt", Text: "run tests"},
		{Kind: "tool_result", ToolName: "run_command", Status: "error", Result: "FAIL exit status 1"},
		{Kind: "assistant_response", Status: "STATUS_CODE_UNSET", Text: "Fixed the failing test."},
	}
	st, lbl, _ = ResolveStepStatus(true, "", "", midTurnEvents)
	if st != StepStatusCompleted || lbl != "Completed" {
		t.Fatalf("mid-turn tool error should stay completed, got %q / %q", st, lbl)
	}

	// OTLP fallback detects Stop span quota and user-cancel statuses when manifestOutcome is empty.
	quotaEvents := append([]TraceEvent{}, midTurnEvents...)
	quotaEvents = append(quotaEvents, TraceEvent{Kind: "session", Status: "MAX_TOKEN_BUDGET_EXCEEDED", Text: "Token budget reached"})
	st, lbl, det := ResolveStepStatus(true, "", "", quotaEvents)
	if st != StepStatusQuotaExceeded || lbl != "Out of quota" || det != "Token budget reached" {
		t.Fatalf("quota fallback got %q / %q / %q", st, lbl, det)
	}

	stopEvents := []TraceEvent{
		{Kind: "user_prompt", Text: "refactor module"},
		{Kind: "session", Status: "USER_CANCELED"},
	}
	st, lbl, _ = ResolveStepStatus(true, "", "", stopEvents)
	if st != StepStatusStoppedByUser || lbl != "Stopped by user" {
		t.Fatalf("user-stop fallback got %q / %q", st, lbl)
	}
}

func TestStepErrorCountAndBreakdown(t *testing.T) {
	for _, okStatus := range []string{"", "ok", "STATUS_CODE_UNSET", "STATUS_CODE_OK", "USER_CANCELED", "MAX_TOKEN_BUDGET_EXCEEDED"} {
		if IsTraceErrorStatus(okStatus) {
			t.Fatalf("IsTraceErrorStatus(%q) = true, want false", okStatus)
		}
	}
	for _, errStatus := range []string{"error", "STATUS_CODE_ERROR", "failed", "failure", "deny", "PERMISSION_DENIED", "max_invocations"} {
		if !IsTraceErrorStatus(errStatus) {
			t.Fatalf("IsTraceErrorStatus(%q) = false, want true", errStatus)
		}
	}

	if got := FormatErrorCount(0); got != "0 errors" {
		t.Fatalf("FormatErrorCount(0) = %q", got)
	}
	if got := FormatErrorCount(1); got != "1 error" {
		t.Fatalf("FormatErrorCount(1) = %q", got)
	}
	if got := FormatErrorCount(1250); got != "1,250 errors" {
		t.Fatalf("FormatErrorCount(1250) = %q", got)
	}

	if got := FormatErrorBreakdown(0, 0, 0, StepStatusCompleted); got != "No errors recorded in this run" {
		t.Fatalf("clean run breakdown = %q", got)
	}
	if got := FormatErrorBreakdown(1, 0, 0, StepStatusCompleted); got != "1 error in this run (1 tool error)" {
		t.Fatalf("1 tool error breakdown = %q", got)
	}
	if got := FormatErrorBreakdown(2, 1, 1, StepStatusError); got != "4 errors in this run (2 tool errors · 1 failed command · 1 runtime error)" {
		t.Fatalf("mixed error breakdown = %q", got)
	}
	// Terminal failed run with no individual step error still reports 1 error.
	total, _, _, rtErr := ResolveStepErrorCounts(0, 0, 0, StepStatusError)
	if total != 1 || rtErr != 1 {
		t.Fatalf("terminal error fallback got total=%d runtime=%d", total, rtErr)
	}
	if got := FormatErrorBreakdown(0, 0, 0, StepStatusError); got != "1 error in this run (1 runtime error)" {
		t.Fatalf("terminal error breakdown = %q", got)
	}
	if st, lbl, det := ResolveRunStatus(true, true, "", "", nil); st != StepStatusStoppedByUser || lbl != "Killed" || det != "Killed" {
		t.Fatalf("killed run status = (%q, %q, %q)", st, lbl, det)
	}
}

func TestAskUserQuestionLastStepStatus(t *testing.T) {
	claudeArgs := `{"questions":[{"header":"Scope","multiSelect":false,"options":[{"description":"Writes hook entries into .claude/settings.local.json","label":"This repository (Recommended)"},{"description":"Writes hook entries into ~/.claude/settings.json","label":"Global (all Claude Code projects)"}],"question":"Where should the 23step Claude Code hooks be installed?"},{"header":"Overlay","multiSelect":false,"options":[{"description":"Installs and launches the native desktop overlay","label":"Yes, install desktop overlay"},{"description":"Only install CLI + Claude Code hooks","label":"Skip desktop overlay"}],"question":"Should the 23step Overlay Electron desktop app also be installed?"}]}`

	if !IsAskUserQuestionTool("AskUserQuestion") || !IsAskUserQuestionTool("mcp__claude__AskUserQuestion") ||
		!IsAskUserQuestionTool("ask_question") || !IsAskUserQuestionTool("ask_user") || !IsAskUserQuestionTool("mcp__gemini__ask_user") {
		t.Fatal("expected IsAskUserQuestionTool to match AskUserQuestion, ask_question, and ask_user variants")
	}
	if IsAskUserQuestionTool("Bash") || IsAskUserQuestionTool("TodoWrite") {
		t.Fatal("unexpected IsAskUserQuestionTool match on non-question tool")
	}

	gotSummary := ExtractAskUserQuestionSummary(claudeArgs, "AskUserQuestion")
	wantSummary := "Where should the 23step Claude Code hooks be installed? (+1 more)"
	if gotSummary != wantSummary {
		t.Fatalf("ExtractAskUserQuestionSummary = %q, want %q", gotSummary, wantSummary)
	}

	// Antigravity transcript/protojson payloads often stringify nested "questions" JSON.
	agyStringifiedArgs := `{"questions":"[{\"question\":\"Which Gemini surface should we test first?\",\"options\":[\"Antigravity\",\"Gemini CLI\"]}]"}`
	if gotAgy := ExtractAskUserQuestionSummary(agyStringifiedArgs, "ask_question"); gotAgy != "Which Gemini surface should we test first?" {
		t.Fatalf("ExtractAskUserQuestionSummary(stringified questions) = %q", gotAgy)
	}

	askTS := "2026-11-25T00:10:25Z"
	askEvents := []TraceEvent{
		{Kind: "user_prompt", Ts: "2026-11-25T00:10:00Z", Text: "set up 23step hooks"},
		{Kind: "thought", Ts: "2026-11-25T00:10:10Z", Text: "Checking environment before asking user."},
		{Kind: "tool_call", Ts: askTS, ToolName: "AskUserQuestion", Status: "ok", Text: "AskUserQuestion", Args: claudeArgs},
		{Kind: "session", Ts: "2026-11-25T00:10:26Z", Status: "ok"},
	}

	// 1. Live unfinalized run with AskUserQuestion as last step -> waiting_for_user.
	st, lbl, det := ResolveRunStatusAt(false, false, "", "", askEvents, 0, 0)
	if st != StepStatusWaitingForUser || lbl != "Waiting for user" || det != wantSummary {
		t.Fatalf("live AskUserQuestion got (%q, %q, %q)", st, lbl, det)
	}

	// 2. Newer shell command supersedes waiting_for_user -> back to running,
	// whereas passive background screenshot frames (maxFrameNS) keep waiting_for_user active.
	newerNS := time.Date(2026, 11, 25, 0, 10, 30, 0, time.UTC).UnixNano()
	if st2, lbl2, _ := ResolveRunStatusAt(false, false, "", "", askEvents, 0, newerNS); st2 != StepStatusRunning || lbl2 != "Running" {
		t.Fatalf("newer command should supersede AskUserQuestion, got (%q, %q)", st2, lbl2)
	}
	if st3, lbl3, det3 := ResolveRunStatusAt(false, false, "", "", askEvents, newerNS, 0); st3 != StepStatusWaitingForUser || lbl3 != "Waiting for user" || det3 != wantSummary {
		t.Fatalf("passive background frame must NOT clear waiting_for_user, got (%q, %q, %q)", st3, lbl3, det3)
	}

	// 2b. Gemini CLI Notification (ToolPermission) session event with status=waiting_for_user -> waiting_for_user,
	// and clears as soon as BeforeTool/AfterTool arrives.
	permEvents := []TraceEvent{
		{Kind: "user_prompt", Ts: "2026-11-25T00:10:00Z", Text: "run deploy"},
		{Kind: "tool_call", Ts: "2026-11-25T00:10:05Z", ToolName: "run_shell_command", Args: `{"command":"./deploy.sh"}`},
		{Kind: "session", Ts: "2026-11-25T00:10:06Z", ToolName: "run_shell_command", Status: StepStatusWaitingForUser, Text: "Gemini CLI requires approval to execute tool: run_shell_command"},
	}
	if stP, lblP, detP := ResolveRunStatusAt(false, false, "", "", permEvents, newerNS, 0); stP != StepStatusWaitingForUser || lblP != "Waiting for user" || detP != "Gemini CLI requires approval to execute tool: run_shell_command" {
		t.Fatalf("Notification ToolPermission got (%q, %q, %q)", stP, lblP, detP)
	}
	permApproved := append(append([]TraceEvent{}, permEvents...), TraceEvent{
		Kind:     "tool_result",
		Ts:       "2026-11-25T00:10:15Z",
		ToolName: "run_shell_command",
		Status:   "ok",
		Result:   "deployed",
	})
	if stPA, lblPA, _ := ResolveRunStatusAt(false, false, "", "", permApproved, newerNS, 0); stPA != StepStatusRunning || lblPA != "Running" {
		t.Fatalf("approved ToolPermission should resume running, got (%q, %q)", stPA, lblPA)
	}

	// 3. User answers (tool_result arrives) -> back to running while unfinalized, completed when finalized.
	answeredEvents := append([]TraceEvent{}, askEvents...)
	answeredEvents = append(answeredEvents, TraceEvent{
		Kind:     "tool_result",
		Ts:       "2026-11-25T00:12:57Z",
		ToolName: "AskUserQuestion",
		Status:   "ok",
		Result:   "Your questions have been answered",
	})
	if st4, lbl4, _ := ResolveRunStatusAt(false, false, "", "", answeredEvents, 0, 0); st4 != StepStatusRunning || lbl4 != "Running" {
		t.Fatalf("answered live run got (%q, %q), want running", st4, lbl4)
	}
	if st5, lbl5, _ := ResolveRunStatusAt(true, false, "", "", answeredEvents, 0, 0); st5 != StepStatusCompleted || lbl5 != "Completed" {
		t.Fatalf("answered finalized run got (%q, %q), want completed", st5, lbl5)
	}

	// 4. Finalized run that ended cleanly on unanswered AskUserQuestion -> waiting_for_user,
	// unless killed or errored.
	if st6, lbl6, det6 := ResolveRunStatusAt(true, false, "completed", "", askEvents, 0, 0); st6 != StepStatusWaitingForUser || lbl6 != "Waiting for user" || det6 != wantSummary {
		t.Fatalf("finalized unanswered AskUserQuestion got (%q, %q, %q)", st6, lbl6, det6)
	}
	if st7, lbl7, _ := ResolveRunStatusAt(true, true, "", "", askEvents, 0, 0); st7 != StepStatusStoppedByUser || lbl7 != "Killed" {
		t.Fatalf("killed run should override waiting_for_user, got (%q, %q)", st7, lbl7)
	}
	if st8, lbl8, _ := ResolveRunStatusAt(true, false, "error", "boom", askEvents, 0, 0); st8 != StepStatusError || lbl8 != "Failed" {
		t.Fatalf("error outcome should override waiting_for_user, got (%q, %q)", st8, lbl8)
	}
	if st9, lbl9, det9 := ResolveRunStatusAt(true, false, StepStatusCompleted, ManualCompletedDetail, askEvents, 0, 0); st9 != StepStatusCompleted || lbl9 != "Completed" || det9 != ManualCompletedDetail {
		t.Fatalf("manual completed should override waiting_for_user, got (%q, %q, %q)", st9, lbl9, det9)
	}
	if !IsManualCompletedOutcome(StepStatusCompleted, ManualCompletedDetail) || IsManualCompletedOutcome(StepStatusCompleted, "") {
		t.Fatalf("IsManualCompletedOutcome mismatch")
	}
}
