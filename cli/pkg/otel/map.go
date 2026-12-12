// Package otel maps OTLP traces and logs from opentelemetry-hooks into step events.
package otel

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/23Step/23step/cli/pkg/contract"
)

// Event is one mapped agent event before it is stored.
type Event struct {
	Kind            string
	Ts              string
	TsUnix          int64
	DurationMS      int64
	ToolName        string
	Harness         string
	Model           string
	Hostname        string
	ThinkingLevel   string
	ProgressPct     int
	EstimatedSteps  int
	ETASeconds      int
	Status          string
	Text            string
	Args            string
	Result          string
	InputTokens     int64
	OutputTokens    int64
	CacheReadTokens int64
	TotalTokens     int64
	Truncated       bool
	Redacted        bool
	SpanID          string
	SessionID       string
	RunID           string
	LaunchID        string
	PreviousRunID   string
	IsBackground    bool
	BackgroundKind  string
	ConversationID  string
	SessionTitle    string
	AgentName       string
	AgentRole       string
	Killed          bool
	GitRepo         string
	GitBranch       string
	Workspace       string
}

// FromSpans maps an OTLP export with PII redaction enabled. Spans without a session or run id are rejected.
func FromSpans(spans []*tracepb.ResourceSpans) (events []Event, rejected int64) {
	return FromSpansPII(spans, true)
}

// FromSpansPII maps an OTLP export, applying secret redaction and optional PII redaction.
func FromSpansPII(spans []*tracepb.ResourceSpans, redactPII bool) (events []Event, rejected int64) {
	for _, rs := range spans {
		resource := attrs(nil)
		if rs.GetResource() != nil {
			resource = attrs(rs.GetResource().GetAttributes())
		}
		for _, ss := range rs.GetScopeSpans() {
			for _, sp := range ss.GetSpans() {
				evs, ok := fromSpanEvents(resource, sp, redactPII)
				if !ok || len(evs) == 0 {
					rejected++
					continue
				}
				events = append(events, evs...)
			}
		}
	}
	return events, rejected
}

// FromLogs maps an OTLP log export with PII redaction enabled.
func FromLogs(logs []*logspb.ResourceLogs) (events []Event, rejected int64) {
	return FromLogsPII(logs, true)
}

// FromLogsPII maps an OTLP log export, applying secret redaction and optional PII redaction.
func FromLogsPII(logs []*logspb.ResourceLogs, redactPII bool) (events []Event, rejected int64) {
	for _, rl := range logs {
		resource := attrs(nil)
		if rl.GetResource() != nil {
			resource = attrs(rl.GetResource().GetAttributes())
		}
		for _, sl := range rl.GetScopeLogs() {
			for _, rec := range sl.GetLogRecords() {
				ev, ok := fromLog(resource, rec, redactPII)
				if !ok {
					rejected++
					continue
				}
				events = append(events, ev)
			}
		}
	}
	return events, rejected
}

func fromSpanEvents(resource map[string]string, sp *tracepb.Span, redactPII bool) ([]Event, bool) {
	a := merge(resource, attrs(sp.GetAttributes()))
	// otel-hook 0.15 emits synthetic parent spans (gen_ai.client.session,
	// gen_ai.client.generation) at flush time with no hook.event; they carry no
	// prompt/response body and repeat summed token counts already on child spans.
	if spName := strings.TrimSpace(sp.GetName()); (spName == "gen_ai.client.generation" || spName == "gen_ai.client.session") &&
		first(a, "gen_ai.client.hook.event", "event.name") == "" &&
		first(a, "gen_ai.client.error", "error.message", "exception.message") == "" {
		return nil, false
	}
	session, run := ids(a)
	if session == "" && run == "" {
		return nil, false
	}
	if sp.GetStatus() != nil {
		if msg := strings.TrimSpace(sp.GetStatus().GetMessage()); msg != "" && a["otel.status_message"] == "" {
			a["otel.status_message"] = msg
		}
	}
	start := int64(sp.GetStartTimeUnixNano())
	end := int64(sp.GetEndTimeUnixNano())
	dur := int64(0)
	if end > start && start > 0 {
		dur = (end - start) / int64(time.Millisecond)
	}
	if ms := atoi(a["gen_ai.client.duration_ms"]); ms > 0 {
		dur = ms
	}
	ts, unix := stamp(start, a["gen_ai.client.timestamp"])
	status := ""
	if sp.GetStatus() != nil {
		if code := sp.GetStatus().GetCode().String(); code != "" && code != "STATUS_CODE_UNSET" {
			status = code
		}
	}
	if s := first(a, "gen_ai.client.termination_reason", "termination_reason", "terminationReason", "gen_ai.client.status", "error.type", "stop_reason", "gen_ai.response.finish_reasons", "ai.response.finishReason"); s != "" {
		status = s
	}
	if isWaitingNotificationEvent(sp.GetName(), a) && (status == "" || strings.EqualFold(status, "ok") || strings.EqualFold(status, "STATUS_CODE_OK")) {
		status = contract.StepStatusWaitingForUser
	}
	inTok, outTok, cacheTok, totalTok := usageOf(a)
	prevRun, isBg, bgKind := backgroundMeta(a)
	convID, sessTitle, agName, agRole, killed, gitRepo, gitBranch, workspace := sessionMeta(a, redactPII)
	progPct, estSteps, etaSecs := progressHintsOf(a)
	harness := first(a, "gen_ai.client.name", "gen_ai.provider.name", "gen_ai.system", "ai.model.provider", "llm.provider", "llm.system", "service.name")
	model := modelOf(a)
	hostname := hostnameOf(a)
	thinkingLvl := thinkingLevelOf(a)
	launchID := launchIDOf(a)
	spanHex := hex.EncodeToString(sp.GetSpanId())

	base := Event{
		Ts: ts, TsUnix: unix, DurationMS: dur,
		Harness:        harness,
		Model:          model,
		Hostname:       hostname,
		ThinkingLevel:  thinkingLvl,
		ProgressPct:    progPct,
		EstimatedSteps: estSteps,
		ETASeconds:     etaSecs,
		Status:         status,
		SpanID:         spanHex, SessionID: session, RunID: run, LaunchID: launchID,
		PreviousRunID: prevRun, IsBackground: isBg, BackgroundKind: bgKind,
		ConversationID: convID, SessionTitle: sessTitle, AgentName: agName, AgentRole: agRole,
		Killed: killed, GitRepo: gitRepo, GitBranch: gitBranch, Workspace: workspace,
	}

	// Standard GenAI / Vertex AI / OpenLLMetry / OpenInference / Vercel AI SDK spans
	// often bundle user prompt, reasoning/thought parts, tool calls, and final response
	// into one generate_content/chat span. Fan those out into ordered 23step events
	// without duplicating token usage.
	if isMultiPartGenAISpan(sp, a) {
		parts := extractGenAIParts(sp, a)
		hasStructured := parts.UserPrompt != "" || len(parts.Thoughts) > 0 || len(parts.ToolCalls) > 0 || parts.Response != ""
		if hasStructured {
			var out []Event
			stepIdx := 0
			emitSub := func(kind, toolName, text, args string) {
				ev := base
				ev.Kind = kind
				ev.ToolName = toolName
				evUnix := unix + int64(stepIdx)*int64(time.Millisecond)
				ev.TsUnix = evUnix
				ev.Ts = time.Unix(0, evUnix).UTC().Format(time.RFC3339Nano)
				if stepIdx > 0 {
					ev.SpanID = spanHex + ":" + strconv.Itoa(stepIdx)
					ev.DurationMS = 0
				}
				stepIdx++
				if kind == "user_prompt" {
					text = contract.CleanUserPrompt(text)
				}
				tClean, redT, truncT := contract.RedactTracePII(text, redactPII)
				aClean, redA, truncA := contract.RedactTracePII(args, redactPII)
				ev.Text = tClean
				ev.Args = aClean
				ev.Redacted = redT || redA
				ev.Truncated = truncT || truncA
				if !ev.IsBackground && kind == "user_prompt" && !contract.HasHumanPrompt(ev.Text) {
					ev.IsBackground = true
					if contract.IsWakeupNotificationPrompt(ev.Text) {
						ev.BackgroundKind = "wakeup"
					} else {
						ev.BackgroundKind = "background"
					}
				}
				out = append(out, ev)
			}
			if parts.UserPrompt != "" {
				emitSub("user_prompt", "", parts.UserPrompt, "")
			}
			for _, th := range parts.Thoughts {
				emitSub("thought", "", th, "")
			}
			for _, tc := range parts.ToolCalls {
				emitSub("tool_call", tc.Name, tc.Name, tc.Args)
			}
			if parts.Response != "" {
				emitSub("assistant_response", "", parts.Response, "")
			}
			if len(out) > 0 {
				// Attach span token usage & full duration once on the final output event
				// (or the only emitted event) so session totals never double-count.
				last := &out[len(out)-1]
				last.InputTokens = inTok
				last.OutputTokens = outTok
				last.CacheReadTokens = cacheTok
				last.TotalTokens = totalTok
				last.DurationMS = dur
				return out, true
			}
		}
	}

	kind := kindOf(sp.GetName(), a)
	text, args, result := payload(kind, a)
	text, red, trunc := contract.RedactTracePII(text, redactPII)
	args, redA, truncA := contract.RedactTracePII(args, redactPII)
	result, redR, truncR := contract.RedactTracePII(result, redactPII)
	ev := base
	ev.Kind = kind
	ev.ToolName = toolNameOf(a)
	ev.Text = text
	ev.Args = args
	ev.Result = result
	ev.InputTokens = inTok
	ev.OutputTokens = outTok
	ev.CacheReadTokens = cacheTok
	ev.TotalTokens = totalTok
	ev.Truncated = trunc || truncA || truncR
	ev.Redacted = red || redA || redR
	if !ev.IsBackground && kind == "user_prompt" && !contract.HasHumanPrompt(ev.Text) {
		ev.IsBackground = true
		if contract.IsWakeupNotificationPrompt(ev.Text) {
			ev.BackgroundKind = "wakeup"
		} else {
			ev.BackgroundKind = "background"
		}
	}
	return []Event{ev}, true
}

func fromLog(resource map[string]string, rec *logspb.LogRecord, redactPII bool) (Event, bool) {
	a := merge(resource, attrs(rec.GetAttributes()))
	if rec.GetBody() != nil {
		body := strings.TrimSpace(valueString(rec.GetBody()))
		// otel-hook 0.15 mirrors each span as a log whose body is
		// "[span] Tool call: Grep". The span is the moment; the log is a
		// second copy with no arguments and duration=n/a.
		if otelHookSummaryLog.MatchString(body) {
			return Event{}, false
		}
		if body != "" && a["gen_ai.input.messages"] == "" && a["gen_ai.output.messages"] == "" {
			a["body"] = body
		}
	}
	kind := kindOf(a["gen_ai.client.hook.event"], a)
	session, run := ids(a)
	if session == "" && run == "" {
		return Event{}, false
	}
	text, args, result := payload(kind, a)
	text, red, trunc := contract.RedactTracePII(text, redactPII)
	args, redA, truncA := contract.RedactTracePII(args, redactPII)
	result, redR, truncR := contract.RedactTracePII(result, redactPII)
	when := int64(rec.GetTimeUnixNano())
	ts, unix := stamp(when, a["gen_ai.client.timestamp"])
	inTok, outTok, cacheTok, totalTok := usageOf(a)
	prevRun, isBg, bgKind := backgroundMeta(a)
	if !isBg && kind == "user_prompt" && !contract.HasHumanPrompt(text) {
		isBg = true
		if contract.IsWakeupNotificationPrompt(text) {
			bgKind = "wakeup"
		} else {
			bgKind = "background"
		}
	}
	convID, sessTitle, agName, agRole, killed, gitRepo, gitBranch, workspace := sessionMeta(a, redactPII)
	progPct, estSteps, etaSecs := progressHintsOf(a)
	logStatus := first(a, "gen_ai.client.termination_reason", "termination_reason", "terminationReason", "gen_ai.client.status", "error.type", "stop_reason")
	if isWaitingNotificationEvent(a["gen_ai.client.hook.event"], a) && (logStatus == "" || strings.EqualFold(logStatus, "ok")) {
		logStatus = contract.StepStatusWaitingForUser
	}
	return Event{
		Kind: kind, Ts: ts, TsUnix: unix, DurationMS: atoi(a["gen_ai.client.duration_ms"]),
		ToolName:       toolNameOf(a),
		Harness:        first(a, "gen_ai.client.name", "gen_ai.provider.name", "gen_ai.system", "service.name"),
		Model:          modelOf(a),
		Hostname:       hostnameOf(a),
		ThinkingLevel:  thinkingLevelOf(a),
		ProgressPct:    progPct,
		EstimatedSteps: estSteps,
		ETASeconds:     etaSecs,
		Status:         logStatus, Text: text, Args: args, Result: result,
		InputTokens:     inTok,
		OutputTokens:    outTok,
		CacheReadTokens: cacheTok,
		TotalTokens:     totalTok,
		Truncated:       trunc || truncA || truncR, Redacted: red || redA || redR,
		SpanID: hex.EncodeToString(rec.GetSpanId()), SessionID: session, RunID: run, LaunchID: launchIDOf(a),
		PreviousRunID: prevRun, IsBackground: isBg, BackgroundKind: bgKind,
		ConversationID: convID, SessionTitle: sessTitle, AgentName: agName, AgentRole: agRole,
		Killed: killed, GitRepo: gitRepo, GitBranch: gitBranch, Workspace: workspace,
	}, true
}

func launchIDOf(a map[string]string) string {
	id := strings.TrimSpace(first(a, "step23.launch_id"))
	if !contract.IsSafeLaunchID(id) {
		return ""
	}
	return id
}

func sessionMeta(a map[string]string, redactPII bool) (convID, sessTitle, agName, agRole string, killed bool, gitRepo, gitBranch, workspace string) {
	convID = contract.CleanMetaText(first(a, "step23.conversation_id", "gen_ai.conversation.id", "conversation.id", "conversation_id", "conversationId"), 128)
	if convID == "unknown" {
		convID = ""
	}
	sessTitle = contract.CleanSessionTitlePII(first(a, "step23.session_title", "gen_ai.conversation.title", "session.title"), redactPII)
	agName = contract.CleanMetaText(first(a, "step23.agent_name", "gen_ai.agent.name", "subagent_type", "agent_name"), 80)
	agRole = contract.CleanMetaText(first(a, "step23.agent_role", "gen_ai.agent.description", "agent_role"), 120)
	rawKilled := strings.ToLower(strings.TrimSpace(first(a, "step23.killed", "gen_ai.agent.killed")))
	killed = rawKilled == "true" || rawKilled == "1" || rawKilled == "yes"
	gitRepo = contract.CleanMetaText(first(a, "step23.git_repo", "vcs.repository.name"), 200)
	gitBranch = contract.CleanMetaText(first(a, "step23.git_branch", "vcs.ref.head.name"), 120)
	workspace = contract.CleanMetaText(first(a, "step23.workspace"), 300)
	return
}

func backgroundMeta(a map[string]string) (prevRun string, isBg bool, bgKind string) {
	prevRun = strings.TrimSpace(first(a, "step23.previous_run_id", "step23.parent_run_id"))
	if !contract.ValidRunID(prevRun) {
		prevRun = ""
	}
	bgKind = strings.ToLower(strings.TrimSpace(a["step23.background_kind"]))
	switch bgKind {
	case "command", "subagent", "schedule", "workflow", "swarm", "wakeup", "background":
	default:
		bgKind = ""
	}
	rawBg := strings.ToLower(strings.TrimSpace(a["step23.background"]))
	isBg = rawBg == "true" || rawBg == "1" || rawBg == "yes" || bgKind != ""
	if isBg && bgKind == "" {
		bgKind = "background"
	}
	return prevRun, isBg, bgKind
}

func ids(a map[string]string) (session, run string) {
	session = sanitizeID(first(
		a,
		"step23.session_id",
		"gen_ai.conversation.id",
		"gen_ai.client.session_id",
		"session.id",
		"openinference.session.id",
		"langfuse.session.id",
		"ai.telemetry.metadata.sessionId",
		"ai.telemetry.metadata.session_id",
		"session_id",
		"sessionId",
		"conversation.id",
		"conversation_id",
		"conversationId",
	))
	run = strings.TrimSpace(a["step23.run_id"])
	if !contract.ValidRunID(run) {
		run = ""
	}
	return session, run
}

func sanitizeID(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	out := b.String()
	if len(out) > 128 {
		out = out[:128]
	}
	if !contract.ValidSessionID(out) {
		return ""
	}
	return out
}

func kindOf(name string, a map[string]string) string {
	ev := strings.ToLower(strings.TrimSpace(first(a, "gen_ai.client.hook.event", "event.name")))
	if ev == "" {
		ev = strings.ToLower(name)
	}
	hasOutput := first(a, "gen_ai.output.messages", "gen_ai.response.text", "gen_ai.completion", "prompt_response", "response") != ""
	switch {
	case strings.Contains(ev, "security_gate") || strings.Contains(ev, "watchtower_gate") || strings.ToLower(a["gen_ai.operation.name"]) == "security_gate" || a["step23.security.rule_id"] != "":
		return "security_gate"
	case strings.Contains(ev, "userprompt"),
		strings.Contains(ev, "user_prompt"),
		strings.Contains(ev, "beforesubmitprompt"),
		strings.Contains(ev, "beforeagent"),
		strings.Contains(ev, "beforemodel"),
		strings.Contains(ev, "preinvocation"):
		return "user_prompt"
	case strings.Contains(ev, "afteragentresponse"),
		strings.Contains(ev, "assistant_response"),
		strings.Contains(ev, "aftermodel"),
		strings.Contains(ev, "api_response"):
		return "assistant_response"
	case strings.Contains(ev, "afteragentthought"), strings.Contains(ev, "thought"):
		return "thought"
	case (strings.Contains(ev, "afteragent") || strings.Contains(ev, "postinvocation") || ev == "stop" || strings.HasSuffix(ev, ".stop")) && hasOutput:
		return "assistant_response"
	case strings.Contains(ev, "pretool"),
		strings.Contains(ev, "beforetool"),
		strings.Contains(ev, "beforeshell"),
		strings.Contains(ev, "beforemcp"),
		strings.Contains(ev, "beforereadfile"),
		strings.Contains(ev, "beforefileedit"):
		return "tool_call"
	case strings.Contains(ev, "posttool"),
		strings.Contains(ev, "aftertool"),
		strings.Contains(ev, "aftershell"),
		strings.Contains(ev, "aftermcp"),
		strings.Contains(ev, "afterfileedit"),
		strings.Contains(ev, "afterreadfile"),
		strings.Contains(ev, "tool_result"):
		return "tool_result"
	case strings.Contains(ev, "subagent"):
		return "subagent"
	case strings.Contains(ev, "notification"),
		strings.Contains(ev, "permissionrequest"),
		strings.Contains(ev, "permission_request"):
		return "session"
	case strings.Contains(ev, "session"):
		return "session"
	}
	switch strings.ToLower(a["gen_ai.operation.name"]) {
	case "execute_tool":
		if first(a, "gen_ai.tool.call.result", "gen_ai.client.tool_result", "result") != "" {
			return "tool_result"
		}
		return "tool_call"
	case "invoke_agent":
		return "subagent"
	case "chat", "generate_content", "text_completion":
		if hasOutput {
			return "assistant_response"
		}
		return "user_prompt"
	}
	return "session"
}

// messageText pulls plain text out of an otel-hook messages JSON value.
// A string that is already prose is returned unchanged.
func messageText(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || (s[0] != '[' && s[0] != '{') {
		return s
	}
	var parsed any
	if json.Unmarshal([]byte(s), &parsed) != nil {
		return s
	}
	var parts []string
	var walk func(any)
	walk = func(v any) {
		switch n := v.(type) {
		case map[string]any:
			if content, ok := n["content"].(string); ok && strings.TrimSpace(content) != "" {
				parts = append(parts, strings.TrimSpace(content))
			}
			for _, child := range n {
				walk(child)
			}
		case []any:
			for _, child := range n {
				walk(child)
			}
		}
	}
	walk(parsed)
	if len(parts) == 0 {
		return s
	}
	return strings.Join(parts, "\n")
}

func payload(kind string, a map[string]string) (text, args, result string) {
	switch kind {
	case "security_gate":
		text = first(a, "step23.security.message", "step23.security.summary", "body")
		args = first(a, "step23.security.payload", "gen_ai.tool.call.arguments", "arguments")
		result = first(a, "step23.security.result", "gen_ai.tool.call.result", "result")
	case "user_prompt":
		text = contract.CleanUserPrompt(messageText(first(a, "gen_ai.client.prompt.text", "gen_ai.input.messages", "gen_ai.prompt", "gen_ai.system_instructions", "prompt", "lastUserInput", "last_user_input", "body")))
	case "assistant_response":
		text = messageText(first(a, "gen_ai.output.messages", "gen_ai.client.response.text", "gen_ai.response.text", "gen_ai.completion", "prompt_response", "response", "body"))
	case "thought":
		text = messageText(first(a, "gen_ai.output.messages", "gen_ai.client.reasoning.text", "gen_ai.input.messages", "thought", "thinking", "body"))
	case "tool_call":
		args = first(a, "gen_ai.tool.call.arguments", "gen_ai.client.tool_arguments", "gen_ai.client.tool.input", "gen_ai.client.tool_input.text")
		if args == "" && a["gen_ai.client.edits"] != "" {
			args = fileEditsArgsJSON(a["gen_ai.client.file_path"], a["gen_ai.client.edits"])
		}
		if args == "" {
			args = first(a, "gen_ai.client.command", "gen_ai.client.file_path", "tool_args", "arguments", "body")
		}
		if args == "" {
			args = flattenedObject(a, "gen_ai.client.tool.input.")
		}
		text = toolNameOf(a)
	case "tool_result":
		result = first(a, "gen_ai.tool.call.result", "gen_ai.client.tool_result", "gen_ai.client.tool_output.text", "gen_ai.client.tool_response.text", "gen_ai.client.mcp.output", "result", "gen_ai.output.messages", "body")
		if result == "" {
			result = flattenedObject(a, "gen_ai.client.tool.response.")
		}
		args = first(a, "gen_ai.tool.call.arguments", "gen_ai.client.tool_arguments", "gen_ai.client.tool.input", "gen_ai.client.tool_input.text")
		if args == "" && a["gen_ai.client.edits"] != "" {
			args = fileEditsArgsJSON(a["gen_ai.client.file_path"], a["gen_ai.client.edits"])
		}
		if args == "" {
			args = first(a, "gen_ai.client.command", "gen_ai.client.file_path", "tool_args", "arguments")
		}
		if args == "" {
			args = flattenedObject(a, "gen_ai.client.tool.input.")
		}
		text = toolNameOf(a)
	case "subagent":
		text = messageText(first(a, "gen_ai.client.prompt.text", "gen_ai.input.messages", "prompt", "description", "task", "subagent_type", "agent_type", "body"))
		args = first(a, "gen_ai.tool.call.arguments", "gen_ai.client.tool_arguments", "arguments")
		result = messageText(first(a, "gen_ai.output.messages", "gen_ai.tool.call.result", "gen_ai.client.tool_result", "result", "response"))
	default:
		text = messageText(first(a, "gen_ai.client.notification.message", "notification.message", "gen_ai.client.error", "error.message", "exception.message", "error", "otel.status_message", "gen_ai.input.messages", "gen_ai.output.messages", "message", "body"))
		args = first(a, "gen_ai.tool.call.arguments", "gen_ai.client.tool_arguments", "gen_ai.client.tool.input", "arguments")
	}
	return text, args, result
}

func isWaitingNotificationEvent(name string, a map[string]string) bool {
	ev := strings.ToLower(strings.TrimSpace(first(a, "gen_ai.client.hook.event", "event.name")))
	if ev == "" {
		ev = strings.ToLower(strings.TrimSpace(name))
	}
	if strings.Contains(ev, "permissionrequest") || strings.Contains(ev, "permission_request") {
		return true
	}
	if !strings.Contains(ev, "notification") {
		return false
	}
	if contract.IsWaitingForUserStatus(first(a, "gen_ai.client.status", "status")) {
		return true
	}
	ntype := strings.ToLower(strings.TrimSpace(first(a, "gen_ai.client.notification_type", "notification_type", "notificationType")))
	switch ntype {
	case "idle_prompt", "auth_success", "info", "completed", "done":
		return false
	case "toolpermission", "tool_permission", "permission_prompt", "permission",
		"permission_request", "elicitation_dialog", "elicitation",
		"awaiting_approval", "awaiting_input", "ask_user", "user_input", "waiting_for_user":
		return true
	}
	return false
}

// otel-hook 0.15 log bodies. The span for the same call is the moment.
var otelHookSummaryLog = regexp.MustCompile(`^\[[0-9a-fA-F]{8,32}\] (?:Tool call|Tool result|Tool failed|Shell exec|Shell result|MCP call|MCP result|Conversation event|Hook event):`)

func toolNameOf(a map[string]string) string {
	if n := first(a, "gen_ai.tool.name", "gen_ai.client.tool_name", "gen_ai.client.mcp_tool", "tool_name", "function_name"); n != "" {
		return n
	}
	switch strings.ToLower(strings.TrimSpace(first(a, "gen_ai.client.hook.event", "event.name"))) {
	case "beforereadfile", "afterreadfile":
		return "Read"
	case "beforefileedit", "afterfileedit":
		return "Edit"
	case "beforeshellexecution", "aftershellexecution":
		return "Shell"
	default:
		return ""
	}
}

func fileEditsArgsJSON(filePath, rawEdits string) string {
	rawEdits = strings.TrimSpace(rawEdits)
	if rawEdits == "" {
		return ""
	}
	var editsVal any = rawEdits
	if rawEdits[0] == '[' || rawEdits[0] == '{' {
		var parsed any
		if json.Unmarshal([]byte(rawEdits), &parsed) == nil {
			editsVal = parsed
		}
	}
	obj := map[string]any{"edits": editsVal}
	if fp := strings.TrimSpace(filePath); fp != "" {
		obj["file_path"] = fp
	}
	b, err := json.Marshal(obj)
	if err != nil {
		return ""
	}
	return string(b)
}

// flattenedObject rebuilds a JSON object from otel-hook's dotted tool attributes
// (gen_ai.client.tool.input.pattern, and so on). length and sha256 are digests, not arguments.
func flattenedObject(a map[string]string, prefix string) string {
	root := map[string]any{}
	for k, v := range a {
		if !strings.HasPrefix(k, prefix) {
			continue
		}
		field := strings.TrimPrefix(k, prefix)
		if field == "" || field == "length" || field == "sha256" || field == "truncated" {
			continue
		}
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		putDotted(root, field, v)
	}
	if len(root) == 0 {
		return ""
	}
	b, err := json.Marshal(root)
	if err != nil {
		return ""
	}
	return string(b)
}

func putDotted(root map[string]any, field, val string) {
	parts := strings.Split(field, ".")
	cur := root
	for _, p := range parts[:len(parts)-1] {
		next, ok := cur[p].(map[string]any)
		if !ok {
			next = map[string]any{}
			cur[p] = next
		}
		cur = next
	}
	cur[parts[len(parts)-1]] = val
}

func stamp(nanos int64, iso string) (string, int64) {
	if nanos > 0 {
		t := time.Unix(0, nanos).UTC()
		return t.Format(time.RFC3339Nano), t.UnixNano()
	}
	if iso != "" {
		if t, err := time.Parse(time.RFC3339Nano, iso); err == nil {
			return t.UTC().Format(time.RFC3339Nano), t.UnixNano()
		}
		if t, err := time.Parse(time.RFC3339, iso); err == nil {
			return t.UTC().Format(time.RFC3339Nano), t.UnixNano()
		}
	}
	now := time.Now().UTC()
	return now.Format(time.RFC3339Nano), now.UnixNano()
}

func hostnameOf(a map[string]string) string {
	return contract.CleanHostname(first(a, "step23.hostname", "host.name", "os.hostname", "machine.name", "hostname"))
}

func modelOf(a map[string]string) string {
	m := first(a, "gen_ai.response.model", "gen_ai.request.model", "gen_ai.client.model", "ai.model.id", "llm.model_name", "model")
	if len(m) > 128 {
		m = m[:128]
	}
	return m
}

func thinkingLevelOf(a map[string]string) string {
	lvl := strings.ToLower(strings.TrimSpace(first(a,
		"gen_ai.request.thinking_level",
		"gen_ai.thinking.level",
		"gen_ai.request.reasoning_effort",
		"gen_ai.reasoning.effort",
		"gen_ai.request.effort",
		"reasoning_effort",
		"reasoningEffort",
		"thinking_level",
		"thinkingLevel",
		"per_turn_effort",
		"perTurnEffort",
		"effort_level",
		"effortLevel",
		"effort",
	)))
	if len(lvl) > 32 {
		lvl = lvl[:32]
	}
	return lvl
}

func progressHintsOf(a map[string]string) (pct, estSteps, etaSecs int) {
	if p := firstInt(a, "step23.progress", "gen_ai.agent.progress", "progress_pct"); p >= 1 && p <= 99 {
		pct = int(p)
	}
	if s := firstInt(a, "step23.estimated_steps", "gen_ai.agent.estimated_steps", "estimated_steps"); s >= 1 && s <= 500 {
		estSteps = int(s)
	}
	if e := firstInt(a, "step23.eta_seconds", "gen_ai.agent.eta_seconds", "eta_seconds"); e >= 3 && e <= 14400 {
		etaSecs = int(e)
	}
	return pct, estSteps, etaSecs
}

func usageOf(a map[string]string) (inTok, outTok, cacheTok, totalTok int64) {
	inTok = firstInt(a,
		"gen_ai.usage.input_tokens",
		"gen_ai.usage.prompt_tokens",
		"gen_ai.client.input_tokens",
		"ai.usage.promptTokens",
		"ai.usage.inputTokens",
		"llm.token_count.prompt",
		"input_tokens",
		"prompt_tokens",
	)
	outTok = firstInt(a,
		"gen_ai.usage.output_tokens",
		"gen_ai.usage.completion_tokens",
		"gen_ai.client.output_tokens",
		"ai.usage.completionTokens",
		"ai.usage.outputTokens",
		"llm.token_count.completion",
		"output_tokens",
		"completion_tokens",
	)
	reasonTok := firstInt(a,
		"gen_ai.usage.reasoning_tokens",
		"gen_ai.client.inference.usage.reasoning.output_tokens",
		"llm.token_count.completion_details.reasoning",
		"ai.usage.reasoningTokens",
		"thoughts_token_count",
		"thoughtsTokenCount",
		"reasoning_tokens",
	)
	if outTok == 0 && reasonTok > 0 {
		outTok = reasonTok
	}
	cacheTok = firstInt(a,
		"gen_ai.usage.cache_read.input_tokens",
		"gen_ai.usage.cache_read_input_tokens",
		"gen_ai.usage.cached_tokens",
		"gen_ai.client.cache_read_tokens",
		"llm.token_count.prompt_details.cache_read",
		"cache_read_tokens",
		"cache_read_input_tokens",
		"cached_tokens",
	)
	rawTotal := firstInt(a,
		"gen_ai.usage.total_tokens",
		"gen_ai.client.total_tokens",
		"ai.usage.totalTokens",
		"llm.token_count.total",
		"total_tokens",
	)
	totalTok = contract.ResolveTotalTokens(inTok, cacheTok, outTok, rawTotal)
	if rawTotal == 0 && reasonTok > 0 && outTok != reasonTok && totalTok == inTok+cacheTok+outTok {
		// Some Vertex AI payloads report thoughts_token_count outside candidates_token_count
		// when total_token_count is omitted.
		totalTok += reasonTok
	}
	return inTok, outTok, cacheTok, totalTok
}

func firstInt(a map[string]string, keys ...string) int64 {
	for _, k := range keys {
		if n := atoi(a[k]); n > 0 {
			return n
		}
	}
	return 0
}

func atoi(s string) int64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil && n > 0 {
		return n
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil && f > 0 {
		return int64(f)
	}
	return 0
}

func first(a map[string]string, keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(a[k]); v != "" {
			return v
		}
	}
	return ""
}

func attrs(kvs []*commonpb.KeyValue) map[string]string {
	out := map[string]string{}
	for _, kv := range kvs {
		if kv == nil || kv.GetKey() == "" || kv.GetValue() == nil {
			continue
		}
		if s := valueString(kv.GetValue()); s != "" {
			out[kv.GetKey()] = s
		}
	}
	return out
}

func valueString(v *commonpb.AnyValue) string {
	if v == nil {
		return ""
	}
	if s := v.GetStringValue(); s != "" {
		return s
	}
	if v.GetIntValue() != 0 {
		return itoa(v.GetIntValue())
	}
	if v.GetBoolValue() {
		return "true"
	}
	if v.GetDoubleValue() != 0 {
		return itoa(int64(v.GetDoubleValue()))
	}
	return ""
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

func merge(base, extra map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range base {
		out[k] = v
	}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

// EventID is a stable id for one span on one run.
func EventID(runID, spanID, kind, ts string) string {
	sum := sha256.Sum256([]byte(runID + "\n" + spanID + "\n" + kind + "\n" + ts))
	return hex.EncodeToString(sum[:16])
}
