package contract

import (
	"strings"
	"testing"
)

func TestParseUserQuestionArgsAndAnswers(t *testing.T) {
	title, items, err := ParseUserQuestionArgs(map[string]any{
		"title": "Deploy target",
		"questions": []any{
			map[string]any{
				"header":   "Environment",
				"question": "Which environment should we deploy to?",
				"options":  []any{"Staging", map[string]any{"label": "Production", "description": "requires approval"}},
			},
			map[string]any{
				"id":              "checks",
				"question":        "Select verification steps",
				"options":         []any{"Unit tests", "E2E smoke"},
				"is_multi_select": true,
				"allow_other":     false,
			},
		},
	})
	if err != nil {
		t.Fatalf("ParseUserQuestionArgs: %v", err)
	}
	if title != "Deploy target" {
		t.Fatalf("title = %q, want Deploy target", title)
	}
	if len(items) != 2 {
		t.Fatalf("len(items) = %d, want 2", len(items))
	}
	if items[0].ID != "q1" || !items[0].AllowOther || len(items[0].Options) != 2 {
		t.Fatalf("unexpected item[0]: %+v", items[0])
	}
	if !strings.Contains(items[0].Options[1], "Production — requires approval") {
		t.Fatalf("unexpected option object formatting: %q", items[0].Options[1])
	}
	if items[1].ID != "checks" || !items[1].MultiSelect || items[1].AllowOther {
		t.Fatalf("unexpected item[1]: %+v", items[1])
	}

	answers, err := NormalizeUserQuestionAnswers(items, []UserQuestionAnswer{
		{QuestionID: "q1", Selected: []string{"Staging"}, Other: "deploy at 5pm"},
		{QuestionID: "checks", Selected: []string{"Unit tests", "E2E smoke"}, Other: "ignored because allow_other=false"},
	})
	if err != nil {
		t.Fatalf("NormalizeUserQuestionAnswers: %v", err)
	}
	if len(answers) != 2 {
		t.Fatalf("len(answers) = %d, want 2", len(answers))
	}
	if answers[1].Other != "" {
		t.Fatalf("expected allow_other=false to ignore Other text, got %q", answers[1].Other)
	}
	txt := FormatUserQuestionAnswerText(UserQuestionRecord{Questions: items, Answers: answers})
	if !strings.Contains(txt, "Staging") || !strings.Contains(txt, "deploy at 5pm") || !strings.Contains(txt, "Unit tests, E2E smoke") {
		t.Fatalf("unexpected formatted text:\n%s", txt)
	}
}

func TestParseUserQuestionSingleShorthand(t *testing.T) {
	_, items, err := ParseUserQuestionArgs(map[string]any{
		"question": "Coffee or tea?",
		"options":  []any{"Coffee", "Tea"},
	})
	if err != nil {
		t.Fatalf("ParseUserQuestionArgs shorthand: %v", err)
	}
	if len(items) != 1 || items[0].Question != "Coffee or tea?" || len(items[0].Options) != 2 {
		t.Fatalf("unexpected shorthand items: %+v", items)
	}
	if !IsAskUserQuestionTool("ask_user_in_23step") || !IsAskUserQuestionTool("mcp__23step__ask_user_in_23step") {
		t.Fatal("expected ask_user_in_23step to be recognized as an ask-user tool")
	}
}

func TestUserQuestionPrefTimeoutAndFallbackText(t *testing.T) {
	if got := ClampUserQuestionPrefTimeoutSeconds(0); got != DefaultUserQuestionWaitSeconds {
		t.Fatalf("Clamp(0) = %d, want %d", got, DefaultUserQuestionWaitSeconds)
	}
	if got := ClampUserQuestionPrefTimeoutSeconds(5); got != MinUserQuestionPrefTimeoutSeconds {
		t.Fatalf("Clamp(5) = %d, want %d", got, MinUserQuestionPrefTimeoutSeconds)
	}
	if got := ClampUserQuestionPrefTimeoutSeconds(999); got != MaxUserQuestionPrefTimeoutSeconds {
		t.Fatalf("Clamp(999) = %d, want %d", got, MaxUserQuestionPrefTimeoutSeconds)
	}
	if got := ClampUserQuestionPrefTimeoutSeconds(45); got != 45 {
		t.Fatalf("Clamp(45) = %d, want 45", got)
	}

	rec := UserQuestionRecord{ID: "uq_fallback_01"}
	dismissed := FormatUserQuestionFallbackText(rec, "dismissed")
	if !strings.Contains(dismissed, "uq_fallback_01") || !strings.Contains(dismissed, "dismissed") || !strings.Contains(dismissed, "Do NOT proceed with assumptions") || !strings.Contains(dismissed, "Do NOT call ask_user_in_23step again") {
		t.Fatalf("unexpected dismissed fallback text: %q", dismissed)
	}
	timedOut := FormatUserQuestionFallbackText(rec, "timeout")
	if !strings.Contains(timedOut, "uq_fallback_01") || !strings.Contains(timedOut, "Timed out") || !strings.Contains(timedOut, "Do NOT proceed with assumptions") || !strings.Contains(timedOut, "Do NOT call ask_user_in_23step again") {
		t.Fatalf("unexpected timeout fallback text: %q", timedOut)
	}
}
