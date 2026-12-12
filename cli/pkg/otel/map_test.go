package otel

import (
	"strings"
	"testing"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/23Step/23step/cli/pkg/contract"
)

func TestFromSpansMapsHookEvents(t *testing.T) {
	spans := []*tracepb.ResourceSpans{{
		Resource: &resourcepb.Resource{Attributes: kvs(
			"step23.session_id", "cursor-agent-conv",
			"gen_ai.conversation.id", "other",
		)},
		ScopeSpans: []*tracepb.ScopeSpans{{
			Spans: []*tracepb.Span{
				span("gen_ai.client.hook.UserPromptSubmit", kvs(
					"gen_ai.client.hook.event", "UserPromptSubmit",
					"gen_ai.input.messages", `[{"role":"user","parts":[{"type":"text","content":"record this prompt sk_live_zzzzzzzzzzzz"}]}]`,
					"gen_ai.client.name", "cursor",
				)),
				span("gen_ai.client.hook.afterAgentThought", kvs(
					"gen_ai.client.hook.event", "afterAgentThought",
					"gen_ai.output.messages", "attached thought",
				)),
				span("tool", kvs(
					"gen_ai.operation.name", "execute_tool",
					"gen_ai.tool.name", "shell",
					"gen_ai.tool.call.arguments", `{"cmd":"ls"}`,
				)),
			},
		}},
	}, {
		ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{span("orphan", nil)}}},
	}}
	events, rejected := FromSpans(spans)
	if rejected != 1 || len(events) != 3 {
		t.Fatalf("events %d rejected %d", len(events), rejected)
	}
	if events[0].Kind != "user_prompt" || events[0].SessionID != "cursor-agent-conv" {
		t.Fatalf("prompt %+v", events[0])
	}
	if events[0].Text != "record this prompt [redacted]" || !events[0].Redacted || strings.Contains(events[0].Text, "sk_live") {
		t.Fatalf("prompt text %q", events[0].Text)
	}
	if events[1].Kind != "thought" || events[1].Text != "attached thought" {
		t.Fatalf("thought %+v", events[1])
	}
	if events[2].Kind != "tool_call" || events[2].ToolName != "shell" || events[2].Args != `{"cmd":"ls"}` {
		t.Fatalf("tool %+v", events[2])
	}
}

func TestFromSpansMapsGeminiAndAntigravityEvents(t *testing.T) {
	spans := []*tracepb.ResourceSpans{{
		Resource: &resourcepb.Resource{Attributes: kvs(
			"session.id", "gemini-session-42",
			"gen_ai.provider.name", "gcp.gemini",
		)},
		ScopeSpans: []*tracepb.ScopeSpans{{
			Spans: []*tracepb.Span{
				span("gen_ai.client.hook.BeforeAgent", kvs(
					"gen_ai.client.hook.event", "BeforeAgent",
					"gen_ai.input.messages", "explain traces",
				)),
				span("gen_ai.client.hook.BeforeTool", kvs(
					"gen_ai.client.hook.event", "BeforeTool",
					"gen_ai.tool.name", "run_command",
					"gen_ai.tool.call.arguments", `{"CommandLine":"ls"}`,
				)),
				span("gen_ai.client.hook.AfterTool", kvs(
					"gen_ai.client.hook.event", "AfterTool",
					"gen_ai.tool.name", "run_command",
					"gen_ai.tool.call.result", "README.md",
					"gen_ai.client.status", "ok",
				)),
				span("gen_ai.client.hook.Notification", kvs(
					"gen_ai.client.hook.event", "Notification",
					"gen_ai.client.notification_type", "ToolPermission",
					"gen_ai.client.notification.message", "Gemini CLI requires approval to execute tool: write_file",
					"gen_ai.tool.name", "write_file",
					"gen_ai.tool.call.arguments", `{"toolName":"write_file","file_path":"app.go"}`,
				)),
				span("gen_ai.client.hook.Stop", kvs(
					"gen_ai.client.hook.event", "Stop",
					"gen_ai.output.messages", `[{"role":"assistant","parts":[{"type":"text","content":"Traces are active."}]}]`,
				)),
			},
		}},
	}}
	events, rejected := FromSpans(spans)
	if rejected != 0 || len(events) != 5 {
		t.Fatalf("events %d rejected %d", len(events), rejected)
	}
	if events[0].Kind != "user_prompt" || events[0].SessionID != "gemini-session-42" || events[0].Harness != "gcp.gemini" || events[0].Text != "explain traces" {
		t.Fatalf("prompt %+v", events[0])
	}
	if events[1].Kind != "tool_call" || events[1].ToolName != "run_command" || events[1].Args != `{"CommandLine":"ls"}` {
		t.Fatalf("tool_call %+v", events[1])
	}
	if events[2].Kind != "tool_result" || events[2].ToolName != "run_command" || events[2].Result != "README.md" || events[2].Status != "ok" {
		t.Fatalf("tool_result %+v", events[2])
	}
	if events[3].Kind != "session" || events[3].Status != contract.StepStatusWaitingForUser ||
		events[3].ToolName != "write_file" || events[3].Text != "Gemini CLI requires approval to execute tool: write_file" {
		t.Fatalf("notification waiting event %+v", events[3])
	}
	if events[4].Kind != "assistant_response" || events[4].Text != "Traces are active." {
		t.Fatalf("assistant_response %+v", events[4])
	}
}

func TestFromSpansMapsTokenUsageAndModel(t *testing.T) {
	spans := []*tracepb.ResourceSpans{{
		Resource: &resourcepb.Resource{Attributes: kvs(
			"step23.session_id", "gemini-agent-tok",
			"gen_ai.client.name", "gemini",
		)},
		ScopeSpans: []*tracepb.ScopeSpans{{
			Spans: []*tracepb.Span{
				span("gen_ai.client.hook.afterAgentResponse", append(kvs(
					"gen_ai.client.hook.event", "afterAgentResponse",
					"gen_ai.request.model", "gemini-4-carbon",
					"gen_ai.output.messages", "Done.",
				),
					intKV("gen_ai.usage.input_tokens", 2288),
					intKV("gen_ai.usage.cache_read.input_tokens", 10932),
					intKV("gen_ai.usage.output_tokens", 75),
				)),
				span("chat", append(kvs(
					"gen_ai.operation.name", "chat",
					"gen_ai.response.model", "gpt-5",
					"gen_ai.output.messages", "All set.",
				),
					intKV("gen_ai.usage.input_tokens", 1000),
					intKV("gen_ai.usage.cached_tokens", 800),
					intKV("gen_ai.usage.output_tokens", 50),
					intKV("gen_ai.usage.total_tokens", 1050),
				)),
			},
		}},
	}}
	events, rejected := FromSpans(spans)
	if rejected != 0 || len(events) != 2 {
		t.Fatalf("events %d rejected %d", len(events), rejected)
	}
	if events[0].Model != "gemini-4-carbon" || events[0].InputTokens != 2288 || events[0].CacheReadTokens != 10932 || events[0].OutputTokens != 75 || events[0].TotalTokens != 13295 {
		t.Fatalf("summed usage %+v", events[0])
	}
	if events[1].Model != "gpt-5" || events[1].InputTokens != 1000 || events[1].CacheReadTokens != 800 || events[1].OutputTokens != 50 || events[1].TotalTokens != 1050 {
		t.Fatalf("explicit total usage %+v", events[1])
	}
}

func TestFromSpansRejectsAMissingSession(t *testing.T) {
	_, rejected := FromSpans([]*tracepb.ResourceSpans{{
		ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{span("chat", kvs("gen_ai.operation.name", "chat"))}}},
	}})
	if rejected != 1 {
		t.Fatalf("rejected %d", rejected)
	}
}

func TestFromSpansAndFromLogsMapHostname(t *testing.T) {
	spans := []*tracepb.ResourceSpans{{
		Resource: &resourcepb.Resource{Attributes: kvs(
			"step23.session_id", "host-session-1",
			"host.name", "resource-box.local.",
		)},
		ScopeSpans: []*tracepb.ScopeSpans{{
			Spans: []*tracepb.Span{
				span("gen_ai.client.hook.BeforeAgent", kvs(
					"gen_ai.client.hook.event", "BeforeAgent",
					"gen_ai.input.messages", "check host",
				)),
				span("gen_ai.client.hook.AfterTool", kvs(
					"gen_ai.client.hook.event", "AfterTool",
					"gen_ai.tool.name", "run_command",
					"gen_ai.tool.call.result", "ok",
					"step23.hostname", "span-override-box.internal.",
				)),
			},
		}},
	}}
	events, rejected := FromSpans(spans)
	if rejected != 0 || len(events) != 2 {
		t.Fatalf("FromSpans events=%d rejected=%d", len(events), rejected)
	}
	if events[0].Hostname != "resource-box.local" {
		t.Fatalf("events[0].Hostname = %q, want resource-box.local", events[0].Hostname)
	}
	if events[1].Hostname != "span-override-box.internal" {
		t.Fatalf("events[1].Hostname = %q, want span-override-box.internal", events[1].Hostname)
	}

	logs := []*logspb.ResourceLogs{{
		Resource: &resourcepb.Resource{Attributes: kvs(
			"session.id", "host-log-session",
			"os.hostname", "log-worker-09.corp.",
		)},
		ScopeLogs: []*logspb.ScopeLogs{{
			LogRecords: []*logspb.LogRecord{{
				Attributes: kvs("event.name", "gen_ai.user.message"),
				Body:       &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "hello from logs"}},
			}},
		}},
	}}
	logEvents, logRejected := FromLogs(logs)
	if logRejected != 0 || len(logEvents) != 1 {
		t.Fatalf("FromLogs events=%d rejected=%d", len(logEvents), logRejected)
	}
	if logEvents[0].Hostname != "log-worker-09.corp" {
		t.Fatalf("logEvents[0].Hostname = %q, want log-worker-09.corp", logEvents[0].Hostname)
	}
}

func TestFromSpansMapsCursorOtelHookContent(t *testing.T) {
	spans := []*tracepb.ResourceSpans{{
		Resource: &resourcepb.Resource{Attributes: kvs(
			"step23.session_id", "cursor-agent-conv",
			"gen_ai.client.name", "cursor",
		)},
		ScopeSpans: []*tracepb.ScopeSpans{{
			Spans: []*tracepb.Span{
				span("gen_ai.client.hook.afterAgentThought", append(kvs(
					"gen_ai.client.hook.event", "afterAgentThought",
					"gen_ai.client.reasoning.text", "Look through the README first.",
					"gen_ai.request.model", "grok-4.7",
				), intKV("gen_ai.client.duration_ms", 1525))),
				span("gen_ai.client.hook.PreToolUse", kvs(
					"gen_ai.client.hook.event", "PreToolUse",
					"gen_ai.client.tool_name", "Grep",
					"gen_ai.client.tool.input.pattern", "afterAgentThought",
					"gen_ai.client.tool.input.path", "/tmp/repo",
					"gen_ai.client.tool.input.length", "40",
					"gen_ai.client.tool.input.sha256", "abc",
				)),
				span("gen_ai.client.hook.PostToolUse", kvs(
					"gen_ai.client.hook.event", "PostToolUse",
					"gen_ai.client.tool_name", "Grep",
					"gen_ai.client.tool_output.text", "map.go:346",
				)),
				span("gen_ai.client.hook.BeforeReadFile", kvs(
					"gen_ai.client.hook.event", "BeforeReadFile",
					"gen_ai.client.file_path", "/tmp/repo/README.md",
				)),
				span("gen_ai.client.hook.AfterFileEdit", kvs(
					"gen_ai.client.hook.event", "AfterFileEdit",
					"gen_ai.client.file_path", "/tmp/repo/map.go",
					"gen_ai.client.edits", `[{"old_string":"a","new_string":"b"}]`,
				)),
				span("gen_ai.client.generation", append(kvs(
					"gen_ai.operation.name", "chat",
					"gen_ai.client.status", "completed",
				), intKV("gen_ai.usage.input_tokens", 177414))),
				span("gen_ai.client.session", kvs(
					"gen_ai.operation.name", "chat",
				)),
			},
		}},
	}}
	events, rejected := FromSpans(spans)
	if rejected != 2 || len(events) != 5 {
		t.Fatalf("events %d rejected %d", len(events), rejected)
	}
	if events[0].Kind != "thought" || events[0].Text != "Look through the README first." || events[0].DurationMS != 1525 {
		t.Fatalf("thought %+v", events[0])
	}
	if events[1].Kind != "tool_call" || events[1].ToolName != "Grep" || events[1].Args != `{"path":"/tmp/repo","pattern":"afterAgentThought"}` {
		t.Fatalf("grep %+v", events[1])
	}
	if events[2].Kind != "tool_result" || events[2].Result != "map.go:346" {
		t.Fatalf("result %+v", events[2])
	}
	if events[3].Kind != "tool_call" || events[3].ToolName != "Read" || events[3].Args != "/tmp/repo/README.md" {
		t.Fatalf("read %+v", events[3])
	}
	if events[4].Kind != "tool_result" || events[4].ToolName != "Edit" || events[4].Args != `{"edits":[{"new_string":"b","old_string":"a"}],"file_path":"/tmp/repo/map.go"}` {
		t.Fatalf("edit %+v", events[4])
	}
}

func TestFromLogsDropsOtelHookSummaryMirrors(t *testing.T) {
	logs := []*logspb.ResourceLogs{{
		Resource: &resourcepb.Resource{Attributes: kvs("step23.session_id", "cursor-agent-conv")},
		ScopeLogs: []*logspb.ScopeLogs{{
			LogRecords: []*logspb.LogRecord{
				{
					Attributes: kvs("gen_ai.client.hook.event", "PreToolUse", "gen_ai.client.tool_name", "Grep"),
					Body:       &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "[eeb2527712b111ab] Tool call: Grep"}},
				},
				{
					Attributes: kvs("gen_ai.client.hook.event", "PostToolUse", "gen_ai.client.tool_name", "Grep"),
					Body:       &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "[d593dc2d6e50fd30] Tool result: Grep duration=n/a"}},
				},
				{
					Attributes: kvs("event.name", "gen_ai.user.message"),
					Body:       &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "a real log line"}},
				},
			},
		}},
	}}
	events, rejected := FromLogs(logs)
	if rejected != 2 || len(events) != 1 || events[0].Text != "a real log line" {
		t.Fatalf("events %+v rejected %d", events, rejected)
	}
}

func TestMessageTextKeepsProseAndFlattensParts(t *testing.T) {
	if got := messageText("plain prompt"); got != "plain prompt" {
		t.Fatal(got)
	}
	got := messageText(`[{"role":"user","parts":[{"type":"text","content":"one"},{"type":"text","content":"two"}]}]`)
	if got != "one\ntwo" {
		t.Fatal(got)
	}
}

func TestRedactTraceCapsAndPIIToggle(t *testing.T) {
	pem := "-----BEGIN PRIVATE KEY-----\nsecret\n-----END PRIVATE KEY-----"
	in := "mail ada@example.com " + pem + " sk_live_abcdefghij Bearer s3cret AIzaSyD-abcdefghijklmnopqrstuvwxyz KEY=supersecret " + strings.Repeat("x", contract.MaxTraceBytes)
	text, redacted, truncated := contract.RedactTrace(in)
	if !redacted || !truncated {
		t.Fatalf("flags redacted=%v truncated=%v", redacted, truncated)
	}
	if strings.Contains(text, "BEGIN PRIVATE KEY") || strings.Contains(text, "sk_live_") || strings.Contains(text, "s3cret") || strings.Contains(text, "AIza") || strings.Contains(text, "supersecret") {
		t.Fatal(text[:200])
	}
	if strings.Contains(text, "ada@example.com") || !strings.Contains(text, "[redacted]") {
		t.Fatal("email was not redacted by default or the mark is missing")
	}
	if len(text) > contract.MaxTraceBytes {
		t.Fatalf("len %d", len(text))
	}

	optOut, redactedOff, truncatedOff := contract.RedactTracePII(in, false)
	if !redactedOff || !truncatedOff {
		t.Fatalf("opt-out flags redacted=%v truncated=%v", redactedOff, truncatedOff)
	}
	if strings.Contains(optOut, "sk_live_") || strings.Contains(optOut, "s3cret") {
		t.Fatal(optOut[:200])
	}
	if !strings.Contains(optOut, "ada@example.com") || !strings.Contains(optOut, "[redacted]") {
		t.Fatal("opt-out removed email or skipped secret redaction")
	}
}

func span(name string, attrs []*commonpb.KeyValue) *tracepb.Span {
	return &tracepb.Span{
		TraceId: []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16},
		SpanId:  []byte{1, 2, 3, 4, 5, 6, 7, 8},
		Name:    name, Attributes: attrs,
	}
}

func kvs(pairs ...string) []*commonpb.KeyValue {
	var out []*commonpb.KeyValue
	for i := 0; i < len(pairs); i += 2 {
		out = append(out, &commonpb.KeyValue{
			Key:   pairs[i],
			Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: pairs[i+1]}},
		})
	}
	return out
}

func intKV(key string, val int64) *commonpb.KeyValue {
	return &commonpb.KeyValue{
		Key:   key,
		Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: val}},
	}
}

func TestFromSpansFansOutVertexGenAIMultiPartSpan(t *testing.T) {
	spans := []*tracepb.ResourceSpans{{
		Resource: &resourcepb.Resource{Attributes: kvs(
			"step23.session_id", "vertex-browser-sess-1",
			"gen_ai.provider.name", "gcp.vertex_ai",
		)},
		ScopeSpans: []*tracepb.ScopeSpans{{
			Spans: []*tracepb.Span{
				span("generate_content gemini-2.5-pro", append(kvs(
					"gen_ai.operation.name", "generate_content",
					"gen_ai.request.model", "gemini-2.5-pro",
					"gen_ai.input.messages", `[{"role":"user","parts":[{"type":"text","content":"Click the billing tab and verify the invoice total"}]}]`,
					"gen_ai.output.messages", `[{"role":"model","parts":[{"type":"reasoning","content":"I see the Billing link in the top nav at x=612, y=44. Let me click it."},{"type":"tool_call","name":"click_at","arguments":{"x":612,"y":44}},{"type":"text","content":"Clicking the Billing tab now."}]}]`,
				),
					intKV("gen_ai.usage.input_tokens", 1200),
					intKV("gen_ai.usage.output_tokens", 180),
					intKV("gen_ai.usage.reasoning_tokens", 320),
				)),
			},
		}},
	}}
	events, rejected := FromSpans(spans)
	if rejected != 0 || len(events) != 4 {
		t.Fatalf("got %d events (rejected=%d), want 4: %+v", len(events), rejected, events)
	}
	if events[0].Kind != "user_prompt" || events[0].Text != "Click the billing tab and verify the invoice total" {
		t.Fatalf("event[0] = %+v", events[0])
	}
	if events[1].Kind != "thought" || !strings.Contains(events[1].Text, "x=612, y=44") {
		t.Fatalf("event[1] = %+v", events[1])
	}
	if events[2].Kind != "tool_call" || events[2].ToolName != "click_at" || events[2].Args != `{"x":612,"y":44}` {
		t.Fatalf("event[2] = %+v", events[2])
	}
	if events[3].Kind != "assistant_response" || events[3].Text != "Clicking the Billing tab now." {
		t.Fatalf("event[3] = %+v", events[3])
	}
	// Tokens must only appear once on the final output event (no double-counting).
	if events[0].TotalTokens != 0 || events[1].TotalTokens != 0 || events[2].TotalTokens != 0 {
		t.Fatalf("unexpected tokens on earlier fanned-out events: %d %d %d", events[0].TotalTokens, events[1].TotalTokens, events[2].TotalTokens)
	}
	if events[3].InputTokens != 1200 || events[3].OutputTokens != 180 || events[3].TotalTokens != 1700 {
		t.Fatalf("unexpected final tokens: %+v", events[3])
	}
	if events[3].Harness != "gcp.vertex_ai" || events[3].Model != "gemini-2.5-pro" {
		t.Fatalf("unexpected harness/model: %+v", events[3])
	}
}

func TestFromSpansSupportsOpenInferenceAndVercelAISDK(t *testing.T) {
	spans := []*tracepb.ResourceSpans{{
		Resource: &resourcepb.Resource{Attributes: kvs(
			"openinference.session.id", "oi-sess-9",
		)},
		ScopeSpans: []*tracepb.ScopeSpans{{
			Spans: []*tracepb.Span{
				span("GoogleGenAI.generate_content", append(kvs(
					"openinference.span.kind", "LLM",
					"llm.provider", "vertexai",
					"llm.model_name", "gemini-2.5-flash",
					"llm.input_messages.0.message.role", "user",
					"llm.input_messages.0.message.content", "Open pricing page",
					"llm.output_messages.0.message.contents.0.message_content.type", "reasoning",
					"llm.output_messages.0.message.contents.0.message_content.text", "Navigate to /pricing first",
					"llm.output_messages.0.message.tool_calls.0.tool_call.function.name", "browser_navigate",
					"llm.output_messages.0.message.tool_calls.0.tool_call.function.arguments", `{"url":"https://example.com/pricing"}`,
				),
					intKV("llm.token_count.prompt", 400),
					intKV("llm.token_count.completion", 90),
				)),
				span("ai.generateText.doGenerate", append(kvs(
					"ai.operationId", "ai.generateText.doGenerate",
					"ai.model.provider", "google.vertex",
					"ai.model.id", "gemini-2.5-pro",
					"ai.prompt", `{"prompt":"Summarize checkout flow"}`,
					"ai.response.reasoning", "Check step 1 and step 2",
					"ai.response.text", "Checkout takes 2 clicks.",
				),
					intKV("ai.usage.promptTokens", 200),
					intKV("ai.usage.completionTokens", 45),
				)),
			},
		}},
	}}
	events, rejected := FromSpans(spans)
	if rejected != 0 || len(events) != 6 {
		t.Fatalf("got %d events (rejected=%d): %+v", len(events), rejected, events)
	}
	if events[0].Kind != "user_prompt" || events[1].Kind != "thought" || events[2].Kind != "tool_call" {
		t.Fatalf("openinference sequence mismatch: %+v %+v %+v", events[0], events[1], events[2])
	}
	if events[3].Kind != "user_prompt" || events[4].Kind != "thought" || events[5].Kind != "assistant_response" {
		t.Fatalf("vercel ai sdk sequence mismatch: %+v %+v %+v", events[3], events[4], events[5])
	}
	if events[5].Model != "gemini-2.5-pro" || events[5].Harness != "google.vertex" || events[5].TotalTokens != 245 {
		t.Fatalf("vercel ai sdk metadata mismatch: %+v", events[5])
	}
}

func TestDecodeTracesAcceptsHexAndBase64OTLPJSON(t *testing.T) {
	hexPayload := []byte(`{
		"resourceSpans": [{
			"resource": {"attributes": [{"key":"step23.session_id","value":{"stringValue":"hex-sess-1"}}]},
			"scopeSpans": [{
				"spans": [{
					"traceId": "0102030405060708090a0b0c0d0e0f10",
					"spanId": "0102030405060708",
					"name": "generate_content",
					"startTimeUnixNano": "1733100000000000000",
					"endTimeUnixNano": "1733100001000000000",
					"attributes": [
						{"key":"gen_ai.operation.name","value":{"stringValue":"generate_content"}},
						{"key":"gen_ai.output.messages","value":{"stringValue":"[{\"role\":\"model\",\"parts\":[{\"type\":\"reasoning\",\"content\":\"hex thought\"},{\"type\":\"text\",\"content\":\"hex reply\"}]}]"}}
					]
				}]
			}]
		}]
	}`)
	rs, err := DecodeTraces(hexPayload, true)
	if err != nil {
		t.Fatalf("DecodeTraces hex json: %v", err)
	}
	evs, rej := FromSpans(rs)
	if rej != 0 || len(evs) != 2 {
		t.Fatalf("got %d events (rej=%d): %+v", len(evs), rej, evs)
	}
	if evs[0].Kind != "thought" || evs[0].Text != "hex thought" || evs[1].Kind != "assistant_response" || evs[1].Text != "hex reply" {
		t.Fatalf("unexpected decoded events: %+v", evs)
	}
	if evs[0].SpanID != "0102030405060708" {
		t.Fatalf("span id = %q, want 0102030405060708", evs[0].SpanID)
	}
}

func TestFromSpansExtractsSafeLaunchID(t *testing.T) {
	payload := []byte(`{
		"resourceSpans": [{
			"resource": {"attributes": [
				{"key":"step23.session_id","value":{"stringValue":"claude-agent-lnch-1"}},
				{"key":"step23.launch_id","value":{"stringValue":"lnch_abc123456789"}}
			]},
			"scopeSpans": [{
				"spans": [{
					"traceId": "0102030405060708090a0b0c0d0e0f10",
					"spanId": "0102030405060709",
					"name": "gen_ai.client.hook.UserPromptSubmit",
					"startTimeUnixNano": "1733100000000000000",
					"endTimeUnixNano": "1733100001000000000",
					"attributes": [
						{"key":"gen_ai.client.hook.event","value":{"stringValue":"UserPromptSubmit"}},
						{"key":"gen_ai.input.messages","value":{"stringValue":"Fix failing tests"}}
					]
				}]
			}]
		}, {
			"resource": {"attributes": [
				{"key":"step23.session_id","value":{"stringValue":"claude-agent-lnch-bad"}},
				{"key":"step23.launch_id","value":{"stringValue":"../escape"}}
			]},
			"scopeSpans": [{
				"spans": [{
					"traceId": "0102030405060708090a0b0c0d0e0f11",
					"spanId": "010203040506070a",
					"name": "gen_ai.client.hook.UserPromptSubmit",
					"startTimeUnixNano": "1733100000000000000",
					"endTimeUnixNano": "1733100001000000000",
					"attributes": [
						{"key":"gen_ai.client.hook.event","value":{"stringValue":"UserPromptSubmit"}},
						{"key":"gen_ai.input.messages","value":{"stringValue":"Bad id"}}
					]
				}]
			}]
		}]
	}`)
	rs, err := DecodeTraces(payload, true)
	if err != nil {
		t.Fatalf("DecodeTraces: %v", err)
	}
	evs, rej := FromSpans(rs)
	if rej != 0 || len(evs) != 2 {
		t.Fatalf("got %d events (rej=%d)", len(evs), rej)
	}
	if evs[0].LaunchID != "lnch_abc123456789" {
		t.Fatalf("expected LaunchID lnch_abc123456789, got %q", evs[0].LaunchID)
	}
	if evs[1].LaunchID != "" {
		t.Fatalf("expected unsafe launch_id to be rejected, got %q", evs[1].LaunchID)
	}
}
