package otel

import (
	"encoding/json"
	"sort"
	"strconv"
	"strings"

	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
)

type parsedToolCall struct {
	Name string
	Args string
}

type genAIParts struct {
	UserPrompt string
	Thoughts   []string
	ToolCalls  []parsedToolCall
	Response   string
}

func isMultiPartGenAISpan(sp *tracepb.Span, a map[string]string) bool {
	// Explicit coding-agent lifecycle hooks (Cursor, Claude Code, Gemini CLI, Antigravity, otel-hook)
	// already emit one span per granular moment and must stay 1:1.
	if first(a, "gen_ai.client.hook.event", "event.name") != "" {
		return false
	}
	op := strings.ToLower(strings.TrimSpace(a["gen_ai.operation.name"]))
	if op == "chat" || op == "generate_content" || op == "text_completion" {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(a["openinference.span.kind"]), "llm") {
		return true
	}
	aiOp := strings.ToLower(strings.TrimSpace(a["ai.operationId"]))
	if strings.HasPrefix(aiOp, "ai.generatetext") ||
		strings.HasPrefix(aiOp, "ai.streamtext") ||
		strings.HasPrefix(aiOp, "ai.generateobject") ||
		strings.HasPrefix(aiOp, "ai.streamobject") {
		return true
	}
	if a["ai.response.reasoning"] != "" || a["ai.response.text"] != "" || a["ai.response.toolCalls"] != "" {
		return true
	}
	if a["llm.output_messages.0.message.content"] != "" || a["llm.output_messages.0.message.role"] != "" ||
		a["llm.output_messages.0.message.tool_calls.0.tool_call.function.name"] != "" {
		return true
	}
	if a["gen_ai.completion.0.content"] != "" || a["gen_ai.completion.0.role"] != "" ||
		a["gen_ai.completion.0.tool_calls.0.name"] != "" {
		return true
	}
	// Check if structured JSON output messages contain reasoning or tool_call parts.
	if out := strings.TrimSpace(a["gen_ai.output.messages"]); out != "" && (out[0] == '[' || out[0] == '{') {
		return true
	}
	if sp != nil {
		for _, ev := range sp.GetEvents() {
			n := strings.ToLower(strings.TrimSpace(ev.GetName()))
			if strings.HasPrefix(n, "gen_ai.") {
				return true
			}
		}
	}
	return false
}

func extractGenAIParts(sp *tracepb.Span, a map[string]string) genAIParts {
	var out genAIParts

	// 1. User prompt extraction across OTel GenAI, OpenLLMetry, OpenInference, and Vercel AI SDK.
	if raw := strings.TrimSpace(a["gen_ai.input.messages"]); raw != "" {
		out.UserPrompt = extractLastUserMessage(raw)
	}
	if out.UserPrompt == "" {
		out.UserPrompt = extractIndexedPrompt(a, "gen_ai.prompt.", ".role", ".content")
	}
	if out.UserPrompt == "" {
		out.UserPrompt = extractIndexedPrompt(a, "llm.input_messages.", ".message.role", ".message.content")
	}
	if out.UserPrompt == "" {
		if raw := strings.TrimSpace(a["ai.prompt.messages"]); raw != "" {
			out.UserPrompt = extractLastUserMessage(raw)
		}
	}
	if out.UserPrompt == "" {
		if raw := strings.TrimSpace(first(a, "ai.prompt", "gen_ai.prompt", "gen_ai.client.prompt.text")); raw != "" {
			out.UserPrompt = extractPromptFromMaybeJSON(raw)
		}
	}

	// 2. Output parsing: OTel GenAI structured gen_ai.output.messages (including Vertex AI / google-genai parts).
	var respParts []string
	if raw := strings.TrimSpace(a["gen_ai.output.messages"]); raw != "" {
		thoughts, calls, texts := parseStructuredOutputMessages(raw)
		out.Thoughts = append(out.Thoughts, thoughts...)
		out.ToolCalls = append(out.ToolCalls, calls...)
		respParts = append(respParts, texts...)
	}

	// 3. Explicit reasoning attributes (OTel / Vercel AI SDK / OpenLLMetry / OpenInference).
	for _, key := range []string{
		"gen_ai.client.reasoning.text",
		"gen_ai.response.reasoning",
		"ai.response.reasoning",
		"gen_ai.completion.0.reasoning",
		"llm.output_messages.0.message.reasoning",
		"thought",
		"thinking",
	} {
		if v := strings.TrimSpace(a[key]); v != "" {
			out.Thoughts = appendUniqueText(out.Thoughts, v)
		}
	}

	// 4. OpenLLMetry indexed completions (gen_ai.completion.N.*).
	olThoughts, olCalls, olTexts := extractOpenLLMetryCompletions(a)
	for _, t := range olThoughts {
		out.Thoughts = appendUniqueText(out.Thoughts, t)
	}
	out.ToolCalls = append(out.ToolCalls, olCalls...)
	respParts = append(respParts, olTexts...)

	// 5. OpenInference indexed output messages (llm.output_messages.N.message.*).
	oiThoughts, oiCalls, oiTexts := extractOpenInferenceOutputs(a)
	for _, t := range oiThoughts {
		out.Thoughts = appendUniqueText(out.Thoughts, t)
	}
	out.ToolCalls = append(out.ToolCalls, oiCalls...)
	respParts = append(respParts, oiTexts...)

	// 6. Vercel AI SDK tool calls & response text.
	if rawCalls := strings.TrimSpace(a["ai.response.toolCalls"]); rawCalls != "" {
		out.ToolCalls = append(out.ToolCalls, parseVercelToolCalls(rawCalls)...)
	}
	if len(respParts) == 0 {
		if v := strings.TrimSpace(first(a, "ai.response.text", "gen_ai.response.text", "gen_ai.completion", "gen_ai.client.response.text")); v != "" {
			respParts = append(respParts, messageText(v))
		}
	}

	// 7. OTel span events (gen_ai.user.message, gen_ai.choice, gen_ai.assistant.message).
	if sp != nil {
		for _, ev := range sp.GetEvents() {
			evName := strings.ToLower(strings.TrimSpace(ev.GetName()))
			ea := attrs(ev.GetAttributes())
			switch evName {
			case "gen_ai.user.message", "gen_ai.content.prompt":
				if out.UserPrompt == "" {
					if txt := messageText(first(ea, "content", "gen_ai.prompt", "message")); txt != "" {
						out.UserPrompt = txt
					}
				}
			case "gen_ai.choice", "gen_ai.assistant.message", "gen_ai.content.completion":
				if raw := strings.TrimSpace(first(ea, "message", "content", "gen_ai.completion")); raw != "" {
					th, tc, tx := parseStructuredOutputMessages(raw)
					for _, t := range th {
						out.Thoughts = appendUniqueText(out.Thoughts, t)
					}
					out.ToolCalls = append(out.ToolCalls, tc...)
					if len(respParts) == 0 {
						respParts = append(respParts, tx...)
					}
				}
			}
		}
	}

	if len(respParts) > 0 {
		out.Response = strings.TrimSpace(strings.Join(respParts, "\n"))
	}
	return out
}

func appendUniqueText(dst []string, s string) []string {
	s = strings.TrimSpace(s)
	if s == "" {
		return dst
	}
	for _, existing := range dst {
		if existing == s {
			return dst
		}
	}
	return append(dst, s)
}

func extractPromptFromMaybeJSON(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if s[0] == '{' {
		var obj map[string]any
		if json.Unmarshal([]byte(s), &obj) == nil {
			if p, ok := obj["prompt"].(string); ok && strings.TrimSpace(p) != "" {
				return strings.TrimSpace(p)
			}
			if msgs, ok := obj["messages"]; ok {
				if b, err := json.Marshal(msgs); err == nil {
					if u := extractLastUserMessage(string(b)); u != "" {
						return u
					}
				}
			}
		}
	}
	if s[0] == '[' {
		if u := extractLastUserMessage(s); u != "" {
			return u
		}
	}
	return messageText(s)
}

func extractLastUserMessage(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if s[0] != '[' && s[0] != '{' {
		return s
	}
	var parsed any
	if json.Unmarshal([]byte(s), &parsed) != nil {
		return s
	}
	var list []any
	switch n := parsed.(type) {
	case []any:
		list = n
	case map[string]any:
		list = []any{n}
	}
	lastUser := ""
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		role := strings.ToLower(strings.TrimSpace(asString(m["role"])))
		if role != "" && role != "user" && role != "human" {
			continue
		}
		txt := extractMessageTextContent(m)
		if txt != "" {
			lastUser = txt
		}
	}
	if lastUser != "" {
		return lastUser
	}
	return messageText(s)
}

func extractMessageTextContent(m map[string]any) string {
	if c, ok := m["content"].(string); ok && strings.TrimSpace(c) != "" {
		return strings.TrimSpace(c)
	}
	var texts []string
	if parts, ok := m["parts"].([]any); ok {
		for _, p := range parts {
			pm, ok := p.(map[string]any)
			if !ok {
				continue
			}
			ptype := strings.ToLower(strings.TrimSpace(asString(pm["type"])))
			if ptype == "tool_call_response" || ptype == "function_response" || ptype == "tool_result" || ptype == "blob" || ptype == "image" {
				continue
			}
			if txt := firstNonEmptyString(pm, "content", "text"); txt != "" {
				texts = append(texts, txt)
			}
		}
	}
	if contentArr, ok := m["content"].([]any); ok {
		for _, p := range contentArr {
			pm, ok := p.(map[string]any)
			if !ok {
				continue
			}
			ptype := strings.ToLower(strings.TrimSpace(asString(pm["type"])))
			if ptype == "image" || ptype == "image_url" || ptype == "tool-result" || ptype == "tool_result" {
				continue
			}
			if txt := firstNonEmptyString(pm, "text", "content"); txt != "" {
				texts = append(texts, txt)
			}
		}
	}
	return strings.TrimSpace(strings.Join(texts, "\n"))
}

// parseStructuredOutputMessages splits OTel GenAI / Vertex AI output messages into
// thoughts (reasoning/thought parts), tool calls, and plain assistant text.
func parseStructuredOutputMessages(raw string) (thoughts []string, calls []parsedToolCall, texts []string) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, nil, nil
	}
	if s[0] != '[' && s[0] != '{' {
		return nil, nil, []string{s}
	}
	var parsed any
	if json.Unmarshal([]byte(s), &parsed) != nil {
		return nil, nil, []string{s}
	}
	var msgs []any
	switch n := parsed.(type) {
	case []any:
		msgs = n
	case map[string]any:
		if inner, ok := n["message"].(map[string]any); ok {
			msgs = []any{inner}
		} else if inner, ok := n["content"].(map[string]any); ok {
			msgs = []any{inner}
		} else {
			msgs = []any{n}
		}
	}
	for _, item := range msgs {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if r := strings.TrimSpace(firstNonEmptyString(m, "reasoning", "thought", "thinking")); r != "" {
			thoughts = appendUniqueText(thoughts, r)
		}
		if c, ok := m["content"].(string); ok && strings.TrimSpace(c) != "" {
			texts = append(texts, strings.TrimSpace(c))
		}
		if rawParts, ok := m["parts"].([]any); ok {
			th, tc, tx := parseOutputParts(rawParts)
			for _, t := range th {
				thoughts = appendUniqueText(thoughts, t)
			}
			calls = append(calls, tc...)
			texts = append(texts, tx...)
		}
		if contentParts, ok := m["content"].([]any); ok {
			th, tc, tx := parseOutputParts(contentParts)
			for _, t := range th {
				thoughts = appendUniqueText(thoughts, t)
			}
			calls = append(calls, tc...)
			texts = append(texts, tx...)
		}
		if rawToolCalls, ok := m["tool_calls"].([]any); ok {
			calls = append(calls, parseToolCallSlice(rawToolCalls)...)
		}
	}
	if len(thoughts) == 0 && len(calls) == 0 && len(texts) == 0 {
		if fallback := messageText(s); fallback != "" && fallback != s {
			texts = append(texts, fallback)
		}
	}
	return thoughts, calls, texts
}

func parseOutputParts(parts []any) (thoughts []string, calls []parsedToolCall, texts []string) {
	for _, p := range parts {
		pm, ok := p.(map[string]any)
		if !ok {
			continue
		}
		ptype := strings.ToLower(strings.TrimSpace(asString(pm["type"])))
		isThought, _ := pm["thought"].(bool)

		// Vertex AI / google-genai raw functionCall part.
		if fc, ok := pm["functionCall"].(map[string]any); ok {
			if name := strings.TrimSpace(asString(fc["name"])); name != "" {
				calls = append(calls, parsedToolCall{Name: name, Args: jsonCompact(fc["args"])})
				continue
			}
		}
		if fc, ok := pm["function_call"].(map[string]any); ok {
			if name := strings.TrimSpace(asString(fc["name"])); name != "" {
				args := fc["args"]
				if args == nil {
					args = fc["arguments"]
				}
				calls = append(calls, parsedToolCall{Name: name, Args: jsonCompact(args)})
				continue
			}
		}

		switch ptype {
		case "reasoning", "thought", "thinking", "reasoning_content":
			if txt := firstNonEmptyString(pm, "content", "text", "reasoning", "thinking"); txt != "" {
				thoughts = appendUniqueText(thoughts, txt)
			}
		case "tool_call", "function_call", "tool-call", "tool_use":
			name := strings.TrimSpace(firstNonEmptyString(pm, "name", "toolName", "tool_name"))
			argsVal := pm["arguments"]
			if argsVal == nil {
				argsVal = pm["args"]
			}
			if argsVal == nil {
				argsVal = pm["input"]
			}
			if fn, ok := pm["function"].(map[string]any); ok {
				if name == "" {
					name = strings.TrimSpace(asString(fn["name"]))
				}
				if argsVal == nil {
					argsVal = fn["arguments"]
				}
			}
			if name != "" {
				calls = append(calls, parsedToolCall{Name: name, Args: jsonCompact(argsVal)})
			}
		default:
			txt := firstNonEmptyString(pm, "content", "text")
			if txt == "" {
				continue
			}
			if isThought {
				thoughts = appendUniqueText(thoughts, txt)
			} else {
				texts = append(texts, txt)
			}
		}
	}
	return thoughts, calls, texts
}

func parseToolCallSlice(raw []any) []parsedToolCall {
	var out []parsedToolCall
	for _, item := range raw {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		name := strings.TrimSpace(firstNonEmptyString(m, "name", "toolName", "tool_name"))
		argsVal := m["arguments"]
		if argsVal == nil {
			argsVal = m["args"]
		}
		if argsVal == nil {
			argsVal = m["input"]
		}
		if fn, ok := m["function"].(map[string]any); ok {
			if name == "" {
				name = strings.TrimSpace(asString(fn["name"]))
			}
			if argsVal == nil {
				argsVal = fn["arguments"]
			}
		}
		if name != "" {
			out = append(out, parsedToolCall{Name: name, Args: jsonCompact(argsVal)})
		}
	}
	return out
}

func parseVercelToolCalls(raw string) []parsedToolCall {
	var list []any
	if json.Unmarshal([]byte(raw), &list) != nil {
		return nil
	}
	return parseToolCallSlice(list)
}

func extractIndexedPrompt(a map[string]string, prefix, roleSuffix, contentSuffix string) string {
	idxs := sortedIndices(a, prefix)
	lastUser := ""
	lastAny := ""
	for _, idx := range idxs {
		base := prefix + strconv.Itoa(idx)
		role := strings.ToLower(strings.TrimSpace(a[base+roleSuffix]))
		content := strings.TrimSpace(a[base+contentSuffix])
		if content == "" {
			continue
		}
		lastAny = content
		if role == "" || role == "user" || role == "human" {
			lastUser = content
		}
	}
	if lastUser != "" {
		return lastUser
	}
	return lastAny
}

func extractOpenLLMetryCompletions(a map[string]string) (thoughts []string, calls []parsedToolCall, texts []string) {
	for _, idx := range sortedIndices(a, "gen_ai.completion.") {
		base := "gen_ai.completion." + strconv.Itoa(idx)
		if r := strings.TrimSpace(a[base+".reasoning"]); r != "" {
			thoughts = appendUniqueText(thoughts, r)
		}
		if c := strings.TrimSpace(a[base+".content"]); c != "" {
			texts = append(texts, c)
		}
		tcPrefix := base + ".tool_calls."
		for _, tcIdx := range sortedIndices(a, tcPrefix) {
			tb := tcPrefix + strconv.Itoa(tcIdx)
			name := strings.TrimSpace(first(a, tb+".name", tb+".function.name"))
			args := strings.TrimSpace(first(a, tb+".arguments", tb+".function.arguments"))
			if name != "" {
				calls = append(calls, parsedToolCall{Name: name, Args: args})
			}
		}
	}
	return thoughts, calls, texts
}

func extractOpenInferenceOutputs(a map[string]string) (thoughts []string, calls []parsedToolCall, texts []string) {
	for _, idx := range sortedIndices(a, "llm.output_messages.") {
		base := "llm.output_messages." + strconv.Itoa(idx) + ".message"
		if r := strings.TrimSpace(first(a, base+".reasoning", base+".thinking")); r != "" {
			thoughts = appendUniqueText(thoughts, r)
		}
		if c := strings.TrimSpace(a[base+".content"]); c != "" {
			texts = append(texts, c)
		}
		// OpenInference structured contents array: llm.output_messages.0.message.contents.0.message_content.{type,text}
		cp := base + ".contents."
		for _, ci := range sortedIndices(a, cp) {
			cb := cp + strconv.Itoa(ci) + ".message_content"
			ctype := strings.ToLower(strings.TrimSpace(a[cb+".type"]))
			ctext := strings.TrimSpace(a[cb+".text"])
			if ctext == "" {
				continue
			}
			if ctype == "reasoning" || ctype == "thought" || ctype == "thinking" {
				thoughts = appendUniqueText(thoughts, ctext)
			} else {
				texts = append(texts, ctext)
			}
		}
		tcPrefix := base + ".tool_calls."
		for _, tcIdx := range sortedIndices(a, tcPrefix) {
			tb := tcPrefix + strconv.Itoa(tcIdx) + ".tool_call.function"
			name := strings.TrimSpace(a[tb+".name"])
			args := strings.TrimSpace(a[tb+".arguments"])
			if name != "" {
				calls = append(calls, parsedToolCall{Name: name, Args: args})
			}
		}
	}
	return thoughts, calls, texts
}

func sortedIndices(a map[string]string, prefix string) []int {
	seen := map[int]struct{}{}
	for k := range a {
		if !strings.HasPrefix(k, prefix) {
			continue
		}
		rest := strings.TrimPrefix(k, prefix)
		dot := strings.IndexByte(rest, '.')
		numStr := rest
		if dot >= 0 {
			numStr = rest[:dot]
		}
		if n, err := strconv.Atoi(numStr); err == nil && n >= 0 {
			seen[n] = struct{}{}
		}
	}
	if len(seen) == 0 {
		return nil
	}
	out := make([]int, 0, len(seen))
	for n := range seen {
		out = append(out, n)
	}
	sort.Ints(out)
	return out
}

func firstNonEmptyString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s := strings.TrimSpace(asString(m[k])); s != "" {
			return s
		}
	}
	return ""
}

func asString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func jsonCompact(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}
