package contract

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
)

// PlanProgress represents structured checklist progress extracted from an AI
// planning tool call (update_steps, TodoWrite, update_plan, TaskCreate/TaskUpdate).
type PlanProgress struct {
	Total       int
	Done        int
	Active      int
	ActiveTitle string
	Valid       bool
}

// TaskPlanAccum tracks incremental TaskCreate / TaskUpdate tool calls across a run.
type TaskPlanAccum struct {
	order  []string
	status map[string]string
	titles map[string]string
	nextID int
}

// Observe updates the accumulator when toolName is a TaskCreate/TaskUpdate call.
func (acc *TaskPlanAccum) Observe(toolName, rawArgs string) (PlanProgress, bool) {
	if acc == nil {
		return PlanProgress{}, false
	}
	base := canonicalToolBase(toolName)
	if base != "taskcreate" && base != "taskupdate" && base != "task_create" && base != "task_update" {
		return PlanProgress{}, false
	}
	rawArgs = strings.TrimSpace(rawArgs)
	if rawArgs == "" || rawArgs[0] != '{' {
		return PlanProgress{}, false
	}
	var obj map[string]any
	if json.Unmarshal([]byte(rawArgs), &obj) != nil {
		return PlanProgress{}, false
	}
	if acc.status == nil {
		acc.status = make(map[string]string)
		acc.titles = make(map[string]string)
	}
	if base == "taskcreate" || base == "task_create" {
		acc.nextID++
		id := firstMapStr(obj, "id", "taskId", "task_id")
		if id == "" {
			id = strconv.Itoa(acc.nextID)
		}
		if _, exists := acc.status[id]; !exists {
			acc.order = append(acc.order, id)
		}
		st := firstMapStr(obj, "status")
		if st == "" {
			st = "pending"
		}
		acc.status[id] = st
		if title := firstMapStr(obj, "subject", "title", "content", "description"); title != "" {
			acc.titles[id] = title
		}
	} else {
		id := firstMapStr(obj, "taskId", "task_id", "id")
		if id == "" {
			return PlanProgress{}, false
		}
		st := strings.ToLower(strings.TrimSpace(firstMapStr(obj, "status")))
		if st == "deleted" {
			delete(acc.status, id)
			delete(acc.titles, id)
		} else {
			if _, exists := acc.status[id]; !exists {
				acc.order = append(acc.order, id)
			}
			if st != "" {
				acc.status[id] = st
			}
			if title := firstMapStr(obj, "subject", "title", "activeForm", "content"); title != "" {
				acc.titles[id] = title
			}
		}
	}
	return acc.Snapshot()
}

// Snapshot returns the current PlanProgress if at least 2 tasks have been registered.
func (acc *TaskPlanAccum) Snapshot() (PlanProgress, bool) {
	if acc == nil || len(acc.status) < 2 {
		return PlanProgress{}, false
	}
	var total, done, active int
	var activeTitle, firstPendingTitle string
	for _, id := range acc.order {
		st, ok := acc.status[id]
		if !ok {
			continue
		}
		total++
		switch classifyPlanItemStatus(st) {
		case "done":
			done++
		case "active":
			active++
			if activeTitle == "" {
				activeTitle = acc.titles[id]
			}
		default:
			if firstPendingTitle == "" {
				firstPendingTitle = acc.titles[id]
			}
		}
	}
	if total < 2 {
		return PlanProgress{}, false
	}
	if activeTitle == "" && done < total {
		activeTitle = firstPendingTitle
	}
	return PlanProgress{
		Total:       total,
		Done:        done,
		Active:      active,
		ActiveTitle: CleanMetaText(activeTitle, 80),
		Valid:       true,
	}, true
}

func canonicalToolBase(toolName string) string {
	s := strings.ToLower(strings.TrimSpace(toolName))
	if s == "" {
		return ""
	}
	for _, sep := range []string{":", "__", "/", "."} {
		if idx := strings.LastIndex(s, sep); idx >= 0 && idx+len(sep) < len(s) {
			s = s[idx+len(sep):]
		}
	}
	return s
}

// IsPlanToolName reports whether toolName may carry a structured plan or task update.
func IsPlanToolName(toolName string) bool {
	switch canonicalToolBase(toolName) {
	case "update_steps", "updatesteps",
		"todowrite", "todo_write", "write_todos", "writetodos",
		"update_plan", "updateplan",
		"taskcreate", "task_create", "taskupdate", "task_update":
		return true
	default:
		return false
	}
}

// ParsePlanToolCall extracts checklist completion counts from a full-list AI plan tool call.
func ParsePlanToolCall(toolName, rawArgs string) (PlanProgress, bool) {
	base := canonicalToolBase(toolName)
	switch base {
	case "update_steps", "updatesteps",
		"todowrite", "todo_write", "write_todos", "writetodos",
		"update_plan", "updateplan":
	default:
		return PlanProgress{}, false
	}
	rawArgs = strings.TrimSpace(rawArgs)
	if rawArgs == "" || (rawArgs[0] != '{' && rawArgs[0] != '[') {
		return PlanProgress{}, false
	}
	var items []any
	if rawArgs[0] == '[' {
		if json.Unmarshal([]byte(rawArgs), &items) != nil {
			return PlanProgress{}, false
		}
	} else {
		var obj map[string]any
		if json.Unmarshal([]byte(rawArgs), &obj) != nil {
			return PlanProgress{}, false
		}
		for _, key := range []string{"steps", "todos", "plan", "tasks", "items"} {
			if arr, ok := obj[key].([]any); ok && len(arr) > 0 {
				items = arr
				break
			}
			if strVal, ok := obj[key].(string); ok && strings.HasPrefix(strings.TrimSpace(strVal), "[") {
				var parsedArr []any
				if json.Unmarshal([]byte(strVal), &parsedArr) == nil && len(parsedArr) > 0 {
					items = parsedArr
					break
				}
			}
		}
	}
	if len(items) == 0 {
		return PlanProgress{}, false
	}
	var total, done, active int
	var activeTitle, firstPendingTitle string
	for _, rawItem := range items {
		m, ok := rawItem.(map[string]any)
		if !ok {
			continue
		}
		st := firstMapStr(m, "status", "state")
		if doneBool, ok := m["completed"].(bool); ok && st == "" {
			if doneBool {
				st = "completed"
			} else {
				st = "pending"
			}
		}
		title := firstMapStr(m, "activeForm", "title", "step", "content", "description", "label", "task")
		if st == "" && title == "" {
			continue
		}
		total++
		switch classifyPlanItemStatus(st) {
		case "done":
			done++
		case "active":
			active++
			if activeTitle == "" {
				activeTitle = title
			}
		default:
			if firstPendingTitle == "" {
				firstPendingTitle = title
			}
		}
	}
	if total < 1 {
		return PlanProgress{}, false
	}
	if activeTitle == "" && done < total {
		activeTitle = firstPendingTitle
	}
	return PlanProgress{
		Total:       total,
		Done:        done,
		Active:      active,
		ActiveTitle: CleanMetaText(activeTitle, 80),
		Valid:       true,
	}, true
}

func classifyPlanItemStatus(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "done", "completed", "complete", "skipped", "cancelled", "canceled", "finished":
		return "done"
	case "in_progress", "in-progress", "inprogress", "active", "running", "working", "doing":
		return "active"
	default:
		return "pending"
	}
}

func firstMapStr(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			switch tv := v.(type) {
			case string:
				if s := strings.TrimSpace(tv); s != "" {
					return s
				}
			case float64:
				if tv > 0 {
					return strconv.Itoa(int(tv))
				}
			}
		}
	}
	return ""
}

// AIEstimateSignal holds explicit progress, step-count, or ETA estimates emitted
// by an AI agent in thoughts, notes, or tool metadata.
type AIEstimateSignal struct {
	HasPct           bool
	Pct              int
	HasSteps         bool
	EstimatedSteps   int
	HasDuration      bool
	EstimatedSeconds int
	HasInlinePlan    bool
	PlanDone         int
	PlanTotal        int
}

var (
	reBracketBlock = regexp.MustCompile(`(?i)\[\s*(?:23step\s*[:·-]?\s*)?(est(?:imate)?|progress|eta|step)\b([^\]]{0,80})\]`)
	reNotePct      = regexp.MustCompile(`(?i)(?:^|\b)(?:progress|completion)\s*[:=]\s*~?\s*(\d{1,3})\s*%`)
	reNoteStepFrac = regexp.MustCompile(`(?i)(?:^|\b)step\s+(\d{1,2})\s*(?:/|of)\s*(\d{1,2})\b`)
	reNoteEstSteps = regexp.MustCompile(`(?i)(?:^|\b)est(?:imate|imated)?\s*[:=]?\s*~?\s*(\d{1,3})\s*(?:steps?|actions?|tool\s*calls?)\b`)
	rePctVal       = regexp.MustCompile(`~?\s*(\d{1,3})\s*%`)
	reStepFracVal  = regexp.MustCompile(`(\d{1,2})\s*(?:/|of)\s*(\d{1,2})`)
	reStepsCount   = regexp.MustCompile(`(?i)~?\s*(\d{1,3})\s*(?:steps?|actions?|calls?|tools?)\b`)
	reDurMinSec      = regexp.MustCompile(`(?i)~?\s*(\d{1,3})\s*(?:m|min|mins|minutes?)\s*(?:(\d{1,2})\s*(?:s|sec|secs|seconds?))?\b`)
	reDurSec         = regexp.MustCompile(`(?i)~?\s*(\d{1,4})\s*(?:s|sec|secs|seconds?)\b`)
	reJSONQuestionKV = regexp.MustCompile(`"question"\s*:\s*"((?:\\.|[^"\\])+)"`)
)

// ParseAIEstimateText extracts explicit AI progress/estimate markers from text.
// When allowUnbracketed is true (e.g. dedicated agent notes), unbracketed
// "progress: 65%" or "step 3/5" markers are also accepted; for raw thoughts,
// only explicit bracketed tags like [est: ~8 steps, ~60s] or [progress: 65%] match.
func ParseAIEstimateText(text string, allowUnbracketed bool) (AIEstimateSignal, bool) {
	var sig AIEstimateSignal
	if strings.TrimSpace(text) == "" {
		return sig, false
	}
	matches := reBracketBlock.FindAllStringSubmatch(text, 8)
	for _, m := range matches {
		kind := strings.ToLower(strings.TrimSpace(m[1]))
		body := m[2]
		switch kind {
		case "progress":
			if pm := rePctVal.FindStringSubmatch(body); len(pm) == 2 {
				if n, err := strconv.Atoi(pm[1]); err == nil && n >= 1 && n <= 99 {
					sig.HasPct = true
					sig.Pct = n
				}
			}
			if sm := reStepFracVal.FindStringSubmatch(body); len(sm) == 3 {
				applyInlineStepFrac(&sig, sm[1], sm[2])
			}
		case "step":
			if sm := reStepFracVal.FindStringSubmatch(body); len(sm) == 3 {
				applyInlineStepFrac(&sig, sm[1], sm[2])
			}
		case "est", "estimate", "eta":
			if sm := reStepsCount.FindStringSubmatch(body); len(sm) == 2 {
				if n, err := strconv.Atoi(sm[1]); err == nil && n >= 1 && n <= 400 {
					sig.HasSteps = true
					sig.EstimatedSteps = n
				}
			}
			if secs, ok := parseDurationSeconds(body); ok {
				sig.HasDuration = true
				sig.EstimatedSeconds = secs
			}
			if pm := rePctVal.FindStringSubmatch(body); len(pm) == 2 {
				if n, err := strconv.Atoi(pm[1]); err == nil && n >= 1 && n <= 99 {
					sig.HasPct = true
					sig.Pct = n
				}
			}
		}
	}
	if allowUnbracketed {
		if !sig.HasPct {
			if pm := reNotePct.FindStringSubmatch(text); len(pm) == 2 {
				if n, err := strconv.Atoi(pm[1]); err == nil && n >= 1 && n <= 99 {
					sig.HasPct = true
					sig.Pct = n
				}
			}
		}
		if !sig.HasInlinePlan {
			if sm := reNoteStepFrac.FindStringSubmatch(text); len(sm) == 3 {
				applyInlineStepFrac(&sig, sm[1], sm[2])
			}
		}
		if !sig.HasSteps {
			if sm := reNoteEstSteps.FindStringSubmatch(text); len(sm) == 2 {
				if n, err := strconv.Atoi(sm[1]); err == nil && n >= 1 && n <= 400 {
					sig.HasSteps = true
					sig.EstimatedSteps = n
				}
			}
		}
	}
	ok := sig.HasPct || sig.HasSteps || sig.HasDuration || sig.HasInlinePlan
	return sig, ok
}

func applyInlineStepFrac(sig *AIEstimateSignal, curRaw, totRaw string) {
	cur, err1 := strconv.Atoi(curRaw)
	tot, err2 := strconv.Atoi(totRaw)
	if err1 != nil || err2 != nil || tot < 2 || tot > 50 || cur < 0 || cur > tot {
		return
	}
	// "step 3/5" means currently working on step 3 (so 2 completed, 1 active),
	// unless cur == tot where at least tot-1 are completed.
	done := cur - 1
	if done < 0 {
		done = 0
	}
	sig.HasInlinePlan = true
	sig.PlanDone = done
	sig.PlanTotal = tot
}

func parseDurationSeconds(s string) (int, bool) {
	if mm := reDurMinSec.FindStringSubmatch(s); len(mm) >= 2 {
		mins, err := strconv.Atoi(mm[1])
		if err == nil && mins >= 1 && mins <= 240 {
			secs := mins * 60
			if len(mm) >= 3 && mm[2] != "" {
				if rem, err2 := strconv.Atoi(mm[2]); err2 == nil && rem >= 0 && rem < 60 {
					secs += rem
				}
			}
			return secs, true
		}
	}
	if sm := reDurSec.FindStringSubmatch(s); len(sm) == 2 {
		if secs, err := strconv.Atoi(sm[1]); err == nil && secs >= 3 && secs <= 14400 {
			return secs, true
		}
	}
	return 0, false
}

// IsEditToolName reports whether toolName modifies workspace files.
func IsEditToolName(toolName string) bool {
	switch canonicalToolBase(toolName) {
	case "edit", "write", "multiedit", "multi_edit", "notebookedit", "notebook_edit",
		"edit_file", "write_file", "create_file", "replace_in_file", "apply_patch",
		"str_replace_editor", "str_replace_based_edit_tool", "insert_edit_into_file",
		"create_or_update_file", "delete_file":
		return true
	default:
		return false
	}
}

// IsShellToolName reports whether toolName executes a shell command.
func IsShellToolName(toolName string) bool {
	switch canonicalToolBase(toolName) {
	case "bash", "shell", "run_command", "run_terminal_cmd", "execute_command", "exec_command", "terminal":
		return true
	default:
		return false
	}
}

// IsVerifyCommand reports whether a command or tool invocation runs tests, builds, or linters.
func IsVerifyCommand(cmd string) bool {
	s := strings.ToLower(strings.TrimSpace(cmd))
	if s == "" {
		return false
	}
	for _, kw := range []string{
		"go test", "npm test", "npm run test", "pnpm test", "yarn test", "bun test",
		"node --test", "pytest", "cargo test", "cargo check", "vitest", "jest",
		"playwright test", "cypress run", "rspec", "phpunit", "mvn test", "gradle test",
		"go vet", "go build", "npm run build", "pnpm build", "tsc --noemit", "ruff check",
		"eslint ", "golangci-lint",
	} {
		if strings.Contains(s, kw) {
			return true
		}
	}
	return false
}

// IsAskUserQuestionTool reports whether toolName is an interactive user-question
// tool (such as Claude Code's AskUserQuestion, Antigravity's ask_question, or
// Gemini CLI's ask_user) that blocks waiting for user input.
func IsAskUserQuestionTool(toolName string) bool {
	switch canonicalToolBase(toolName) {
	case "askuserquestion", "ask_user_question",
		"ask_question", "askquestion",
		"ask_user", "askuser",
		"ask_user_in_23step", "askuserin23step",
		"ask_followup_question", "askfollowupquestion",
		"request_user_input", "requestuserinput":
		return true
	default:
		return false
	}
}

// IsWaitingForUserStatus reports whether a trace event status marks a tool or
// permission prompt that is paused waiting for user confirmation or input.
func IsWaitingForUserStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case StepStatusWaitingForUser,
		"awaiting_approval",
		"awaiting_input",
		"confirming",
		"pending_confirmation",
		"tool_permission",
		"permission_required",
		"permission_prompt",
		"elicitation_dialog":
		return true
	default:
		return false
	}
}

// IsWaitingForUserEvent reports whether ev is an interactive user-question
// tool call or a tool/permission event explicitly waiting on user input.
func IsWaitingForUserEvent(ev TraceEvent) bool {
	if ev.Kind == "tool_call" {
		return IsAskUserQuestionTool(ev.ToolName) || IsWaitingForUserStatus(ev.Status)
	}
	if ev.Kind == "session" {
		return IsWaitingForUserStatus(ev.Status)
	}
	return false
}

// ExtractAskUserQuestionSummary extracts a concise, redacted one-line question
// summary from an AskUserQuestion / ask_question / ask_user / permission event's
// JSON arguments or fallback text.
func ExtractAskUserQuestionSummary(rawArgs, fallbackText string) string {
	var questions []string
	addQuestion := func(q string) {
		q = strings.TrimSpace(q)
		if q == "" {
			return
		}
		red, _, _ := RedactTrace(q)
		clean := CleanMetaText(red, 160)
		if clean != "" {
			questions = append(questions, clean)
		}
	}
	addItemsSlice := func(arr []any) {
		for _, rawItem := range arr {
			switch item := rawItem.(type) {
			case map[string]any:
				addQuestion(firstMapStr(item, "question", "prompt", "text", "message", "title", "header"))
			case string:
				addQuestion(item)
			}
		}
	}

	trimmed := strings.TrimSpace(rawArgs)
	if trimmed != "" {
		if trimmed[0] == '{' {
			var obj map[string]any
			if json.Unmarshal([]byte(trimmed), &obj) == nil {
				for _, key := range []string{"questions", "prompts", "items"} {
					switch rawList := obj[key].(type) {
					case []any:
						addItemsSlice(rawList)
					case string:
						inner := strings.TrimSpace(rawList)
						if strings.HasPrefix(inner, "[") {
							var arr []any
							if json.Unmarshal([]byte(inner), &arr) == nil {
								addItemsSlice(arr)
							}
						} else if strings.HasPrefix(inner, "{") {
							var sub map[string]any
							if json.Unmarshal([]byte(inner), &sub) == nil {
								addQuestion(firstMapStr(sub, "question", "prompt", "text", "message", "title", "header"))
							}
						}
					}
				}
				if len(questions) == 0 {
					addQuestion(firstMapStr(obj, "question", "prompt", "message", "text", "title"))
				}
				if len(questions) == 0 {
					if details, ok := obj["details"].(map[string]any); ok {
						addQuestion(firstMapStr(details, "question", "prompt", "message", "description", "title"))
						if len(questions) == 0 && strings.TrimSpace(fallbackText) == "" {
							if tn := firstMapStr(details, "toolName", "tool_name"); tn != "" && !IsAskUserQuestionTool(tn) {
								addQuestion("Waiting for approval: " + tn)
							}
						}
					}
				}
				if len(questions) == 0 && strings.TrimSpace(fallbackText) == "" {
					if tn := firstMapStr(obj, "toolName", "tool_name"); tn != "" && !IsAskUserQuestionTool(tn) {
						addQuestion("Waiting for approval: " + tn)
					}
				}
			} else {
				for _, m := range reJSONQuestionKV.FindAllStringSubmatch(trimmed, 6) {
					if len(m) == 2 {
						var unq string
						if json.Unmarshal([]byte(`"`+m[1]+`"`), &unq) == nil {
							addQuestion(unq)
						} else {
							addQuestion(m[1])
						}
					}
				}
			}
		} else if trimmed[0] == '[' {
			var arr []any
			if json.Unmarshal([]byte(trimmed), &arr) == nil {
				addItemsSlice(arr)
			}
		}
	}

	if len(questions) == 1 {
		return questions[0]
	}
	if len(questions) > 1 {
		first := CleanMetaText(questions[0], 140)
		return first + " (+" + strconv.Itoa(len(questions)-1) + " more)"
	}

	fb := strings.TrimSpace(fallbackText)
	if fb != "" && !IsAskUserQuestionTool(fb) {
		red, _, _ := RedactTrace(fb)
		if clean := CleanMetaText(red, 160); clean != "" {
			return clean
		}
	}
	return ""
}
