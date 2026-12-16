package contract

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

const (
	UserQuestionStatusPending  = "pending"
	UserQuestionStatusAnswered = "answered"
	UserQuestionStatusTimedOut = "timed_out"
	UserQuestionStatusCanceled = "canceled"

	DefaultUserQuestionWaitSeconds        = 60
	MinUserQuestionWaitSeconds            = 5
	MaxUserQuestionWaitSeconds            = 600
	MinUserQuestionPrefTimeoutSeconds     = 15
	MaxUserQuestionPrefTimeoutSeconds     = 240
	DefaultUserQuestionExpirySeconds      = 900 // keep unanswered questions visible in UI for 15 minutes when keep_pending=true
	MaxUserQuestionItems              = 8
	MaxUserQuestionOptions            = 12
	MaxUserQuestionTextRunes          = 1000
	MaxUserQuestionOptionRunes        = 200
	MaxUserQuestionHeaderRunes        = 48
	MaxUserQuestionTitleRunes         = 140
	MaxUserQuestionAnswerTextRunes    = 2000
)

// UserQuestionItem represents one interactive question presented in the 23step
// Web UI or Desktop Overlay by the opt-in ask_user_in_23step MCP tool.
type UserQuestionItem struct {
	ID          string   `json:"id"`
	Header      string   `json:"header,omitempty"`
	Question    string   `json:"question"`
	Options     []string `json:"options,omitempty"`
	MultiSelect bool     `json:"multi_select,omitempty"`
	AllowOther  bool     `json:"allow_other"`
	Placeholder string   `json:"placeholder,omitempty"`
}

// UserQuestionAnswer captures a user's selection(s) and/or free-text response
// for one UserQuestionItem.
type UserQuestionAnswer struct {
	QuestionID string   `json:"question_id"`
	Question   string   `json:"question,omitempty"`
	Selected   []string `json:"selected,omitempty"`
	Other      string   `json:"other,omitempty"`
}

// UserQuestionRecord is a persisted interactive question prompt waiting for
// (or answered by) a human in the 23step Web UI, Step Viewer, or Desktop Overlay.
type UserQuestionRecord struct {
	ID           string               `json:"id"`
	OrgID        string               `json:"org_id,omitempty"`
	RunID        string               `json:"run_id,omitempty"`
	ShareID      string               `json:"share_id,omitempty"`
	SessionID    string               `json:"session_id,omitempty"`
	SessionTitle string               `json:"session_title,omitempty"`
	Harness      string               `json:"harness,omitempty"`
	Repo         string               `json:"repo,omitempty"`
	Hostname     string               `json:"hostname,omitempty"`
	UserEmail    string               `json:"user_email,omitempty"`
	Status       string               `json:"status"`
	Title        string               `json:"title,omitempty"`
	Questions    []UserQuestionItem   `json:"questions"`
	Answers      []UserQuestionAnswer `json:"answers,omitempty"`
	AnsweredBy   string               `json:"answered_by,omitempty"`
	AnsweredAt   string               `json:"answered_at,omitempty"`
	CreatedAt    string               `json:"created_at"`
	CreatedUnix  int64                `json:"created_unix"`
	ExpiresAt    string               `json:"expires_at,omitempty"`
	ExpiresUnix  int64                `json:"expires_unix,omitempty"`
	OpenURL      string               `json:"open_url,omitempty"`
	StepURL      string               `json:"step_url,omitempty"`
}

// NewUserQuestionID returns an unguessable "uq_<24 hex>" identifier.
func NewUserQuestionID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return "uq_" + hex.EncodeToString(b[:])
}

// ValidUserQuestionID validates a user question identifier to keep URLs and DB lookups clean.
func ValidUserQuestionID(id string) bool {
	if len(id) < 6 || len(id) > 80 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-'
		if !ok {
			return false
		}
	}
	return true
}

func cleanQuestionText(raw string, maxRunes int) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	red, _, _ := RedactTrace(s)
	red = strings.TrimSpace(red)
	if red == "" {
		return ""
	}
	runes := []rune(red)
	if maxRunes > 0 && len(runes) > maxRunes {
		red = strings.TrimSpace(string(runes[:maxRunes]))
	}
	return red
}

func parseOptionString(raw any) string {
	switch v := raw.(type) {
	case string:
		return cleanQuestionText(v, MaxUserQuestionOptionRunes)
	case map[string]any:
		lbl := firstMapStr(v, "label", "title", "value", "text", "name")
		desc := firstMapStr(v, "description", "detail", "hint")
		if lbl != "" && desc != "" && !strings.EqualFold(lbl, desc) {
			return cleanQuestionText(lbl+" — "+desc, MaxUserQuestionOptionRunes)
		}
		if lbl != "" {
			return cleanQuestionText(lbl, MaxUserQuestionOptionRunes)
		}
		return cleanQuestionText(desc, MaxUserQuestionOptionRunes)
	default:
		return ""
	}
}

func parseBoolMap(m map[string]any, keys ...string) (val bool, ok bool) {
	for _, k := range keys {
		raw, exists := m[k]
		if !exists || raw == nil {
			continue
		}
		if b, isBool := raw.(bool); isBool {
			return b, true
		}
	}
	return false, false
}

// ParseUserQuestionArgs parses and redacts the `questions` array (or single
// `question`/`options` shorthand) from ask_user_in_23step MCP tool arguments.
func ParseUserQuestionArgs(args map[string]any) (title string, items []UserQuestionItem, err error) {
	if args == nil {
		return "", nil, errors.New("questions or question is required")
	}
	if t, ok := args["title"].(string); ok {
		title = cleanQuestionText(t, MaxUserQuestionTitleRunes)
	}

	var rawItems []any
	if qRaw, exists := args["questions"]; exists && qRaw != nil {
		switch typed := qRaw.(type) {
		case []any:
			rawItems = typed
		case string:
			trimmed := strings.TrimSpace(typed)
			if strings.HasPrefix(trimmed, "[") {
				_ = json.Unmarshal([]byte(trimmed), &rawItems)
			}
		}
	}

	if len(rawItems) == 0 {
		singleQ, _ := args["question"].(string)
		singleQ = strings.TrimSpace(singleQ)
		if singleQ == "" {
			singleQ, _ = args["prompt"].(string)
			singleQ = strings.TrimSpace(singleQ)
		}
		if singleQ != "" {
			singleObj := map[string]any{
				"question": singleQ,
			}
			if opts, ok := args["options"]; ok {
				singleObj["options"] = opts
			}
			if hdr, ok := args["header"]; ok {
				singleObj["header"] = hdr
			}
			if ph, ok := args["placeholder"]; ok {
				singleObj["placeholder"] = ph
			}
			if ms, ok := parseBoolMap(args, "multi_select", "is_multi_select", "multiSelect"); ok {
				singleObj["multi_select"] = ms
			}
			if ao, ok := parseBoolMap(args, "allow_other", "allowOther"); ok {
				singleObj["allow_other"] = ao
			}
			rawItems = []any{singleObj}
		}
	}

	if len(rawItems) == 0 {
		return "", nil, errors.New("at least one question is required")
	}
	if len(rawItems) > MaxUserQuestionItems {
		rawItems = rawItems[:MaxUserQuestionItems]
	}

	seenIDs := make(map[string]bool, len(rawItems))
	items = make([]UserQuestionItem, 0, len(rawItems))

	for idx, raw := range rawItems {
		var m map[string]any
		switch typed := raw.(type) {
		case map[string]any:
			m = typed
		case string:
			m = map[string]any{"question": typed}
		default:
			continue
		}
		qText := cleanQuestionText(firstMapStr(m, "question", "prompt", "text", "message"), MaxUserQuestionTextRunes)
		if qText == "" {
			continue
		}
		id := strings.TrimSpace(firstMapStr(m, "id"))
		if id == "" || len(id) > 48 || seenIDs[id] {
			id = fmt.Sprintf("q%d", idx+1)
			for seenIDs[id] {
				id += "_"
			}
		}
		seenIDs[id] = true

		header := cleanQuestionText(firstMapStr(m, "header", "label", "tag"), MaxUserQuestionHeaderRunes)
		placeholder := cleanQuestionText(firstMapStr(m, "placeholder"), MaxUserQuestionOptionRunes)
		multiSelect, _ := parseBoolMap(m, "multi_select", "is_multi_select", "multiSelect")
		allowOther, hasAllowOther := parseBoolMap(m, "allow_other", "allowOther")
		if !hasAllowOther {
			allowOther = true
		}

		var opts []string
		seenOpt := map[string]bool{}
		if rawOpts, ok := m["options"].([]any); ok {
			for _, ro := range rawOpts {
				optStr := parseOptionString(ro)
				if optStr == "" || seenOpt[optStr] {
					continue
				}
				seenOpt[optStr] = true
				opts = append(opts, optStr)
				if len(opts) >= MaxUserQuestionOptions {
					break
				}
			}
		}
		if len(opts) == 0 {
			// Free-text questions must always allow typing an answer.
			allowOther = true
		}
		items = append(items, UserQuestionItem{
			ID:          id,
			Header:      header,
			Question:    qText,
			Options:     opts,
			MultiSelect: multiSelect,
			AllowOther:  allowOther,
			Placeholder: placeholder,
		})
	}

	if len(items) == 0 {
		return "", nil, errors.New("at least one non-empty question is required")
	}
	return title, items, nil
}

// NormalizeUserQuestionAnswers validates, redacts, and aligns submitted answers
// against the original question items.
func NormalizeUserQuestionAnswers(questions []UserQuestionItem, raw []UserQuestionAnswer) ([]UserQuestionAnswer, error) {
	byID := make(map[string]UserQuestionItem, len(questions))
	for _, q := range questions {
		byID[q.ID] = q
	}
	submitted := make(map[string]UserQuestionAnswer, len(raw))
	for i, a := range raw {
		qid := strings.TrimSpace(a.QuestionID)
		if qid == "" && i < len(questions) {
			qid = questions[i].ID
		}
		if qid == "" {
			continue
		}
		if _, exists := byID[qid]; !exists {
			continue
		}
		submitted[qid] = a
	}

	out := make([]UserQuestionAnswer, 0, len(questions))
	answeredAny := false
	for _, q := range questions {
		a, ok := submitted[q.ID]
		if !ok {
			continue
		}
		optSet := make(map[string]bool, len(q.Options))
		for _, o := range q.Options {
			optSet[o] = true
		}
		var sel []string
		seenSel := map[string]bool{}
		for _, s := range a.Selected {
			clean := cleanQuestionText(s, MaxUserQuestionOptionRunes)
			if clean == "" || seenSel[clean] {
				continue
			}
			// Keep known options verbatim; treat unknown strings as custom other when allowed.
			if len(optSet) > 0 && !optSet[clean] {
				if q.AllowOther && strings.TrimSpace(a.Other) == "" {
					a.Other = clean
				}
				continue
			}
			seenSel[clean] = true
			sel = append(sel, clean)
			if !q.MultiSelect && len(sel) >= 1 {
				break
			}
		}
		other := ""
		if q.AllowOther || len(q.Options) == 0 {
			other = cleanQuestionText(a.Other, MaxUserQuestionAnswerTextRunes)
		}
		if len(sel) == 0 && other == "" {
			continue
		}
		answeredAny = true
		out = append(out, UserQuestionAnswer{
			QuestionID: q.ID,
			Question:   q.Question,
			Selected:   sel,
			Other:      other,
		})
	}
	if !answeredAny {
		return nil, errors.New("at least one answer selection or response is required")
	}
	return out, nil
}

// SummarizeUserQuestion returns a concise one-line summary for LiveAgent / badges.
func SummarizeUserQuestion(rec UserQuestionRecord) string {
	if len(rec.Questions) == 0 {
		return cleanQuestionText(rec.Title, 160)
	}
	first := cleanQuestionText(rec.Questions[0].Question, 140)
	if len(rec.Questions) == 1 {
		return first
	}
	return fmt.Sprintf("%s (+%d more)", first, len(rec.Questions)-1)
}

// ClampUserQuestionPrefTimeoutSeconds normalizes a user-configured ask_user_in_23step
// wait timeout preference into [MinUserQuestionPrefTimeoutSeconds, MaxUserQuestionPrefTimeoutSeconds].
func ClampUserQuestionPrefTimeoutSeconds(sec int) int {
	if sec <= 0 {
		return DefaultUserQuestionWaitSeconds
	}
	if sec < MinUserQuestionPrefTimeoutSeconds {
		return MinUserQuestionPrefTimeoutSeconds
	}
	if sec > MaxUserQuestionPrefTimeoutSeconds {
		return MaxUserQuestionPrefTimeoutSeconds
	}
	return sec
}

// FormatUserQuestionFallbackText returns clear, unambiguous instructions for a
// coding agent when a 23step interactive question was dismissed or timed out,
// directing it to immediately re-ask in its native harness UI or chat.
func FormatUserQuestionFallbackText(rec UserQuestionRecord, reason string) string {
	id := strings.TrimSpace(rec.ID)
	var lead string
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case "dismissed", "canceled":
		if id != "" {
			lead = fmt.Sprintf("User dismissed question %s in 23step UI to answer in their harness.", id)
		} else {
			lead = "User dismissed this question in 23step UI to answer in their harness."
		}
	default:
		if id != "" {
			lead = fmt.Sprintf("Timed out waiting for an answer in 23step UI (question %s closed).", id)
		} else {
			lead = "Timed out waiting for an answer in 23step UI (question closed)."
		}
	}
	return lead + " Do NOT proceed with assumptions, pick defaults, or continue without the user's answer. Immediately re-ask the exact same question in the harness using your native interactive question tool (for example ask_question, AskUserQuestion, ask_user, or ask_followup_question) or directly in chat if no native question tool is available. Do NOT call ask_user_in_23step again for this question."
}

// FormatUserQuestionAnswerText formats an answered question record into a concise
// human- and LLM-readable block (caller wraps untrusted user text with HMAC fence).
func FormatUserQuestionAnswerText(rec UserQuestionRecord) string {
	var b strings.Builder
	for i, a := range rec.Answers {
		if i > 0 {
			b.WriteByte('\n')
		}
		qLabel := a.Question
		if qLabel == "" {
			for _, q := range rec.Questions {
				if q.ID == a.QuestionID {
					qLabel = q.Question
					break
				}
			}
		}
		var parts []string
		if len(a.Selected) > 0 {
			parts = append(parts, strings.Join(a.Selected, ", "))
		}
		if a.Other != "" {
			if len(parts) > 0 {
				parts = append(parts, "Other: "+a.Other)
			} else {
				parts = append(parts, a.Other)
			}
		}
		ans := strings.Join(parts, " | ")
		if qLabel != "" {
			fmt.Fprintf(&b, "Q%d (%s): %s\nA%d: %s", i+1, a.QuestionID, qLabel, i+1, ans)
		} else {
			fmt.Fprintf(&b, "A%d (%s): %s", i+1, a.QuestionID, ans)
		}
	}
	return b.String()
}
