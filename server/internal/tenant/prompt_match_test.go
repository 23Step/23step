package tenant

import (
	"context"
	"strings"
	"testing"
)

func TestSameAndPrefersPromptTextMentionsAndTruncation(t *testing.T) {
	unresolved := "Review @[23step.com#74:Add /docs developer reference and retire the setup wizard] from codex and fix tests"
	resolved := "Review [23step.com#74: Add /docs developer reference and retire the setup wizard](https://github.com/KonradJanica/23step.com/pull/74) from codex and fix tests"

	if !SameUserPromptText(unresolved, resolved) || !SameUserPromptText(resolved, unresolved) {
		t.Fatalf("expected unresolved and resolved @[ITEM] prompts to match")
	}
	if !PrefersPromptText(resolved, unresolved) {
		t.Fatalf("expected resolved Markdown link prompt to be preferred over unresolved @[ITEM]")
	}
	if PrefersPromptText(unresolved, resolved) {
		t.Fatalf("unresolved @[ITEM] must not overwrite resolved Markdown link prompt")
	}

	// Distinct resolved URLs with identical labels must NOT match as the same prompt.
	pr1 := "Review [PR](https://github.com/KonradJanica/23step.com/pull/74)"
	pr2 := "Review [PR](https://github.com/KonradJanica/23step.com/pull/75)"
	if SameUserPromptText(pr1, pr2) {
		t.Fatalf("distinct URLs with same label must not match as same prompt")
	}

	// Antigravity compact transcript.jsonl truncation marker vs full transcript_full.jsonl prompt.
	prefix := "Investigate deploy failure:\n" + strings.Repeat("log line alpha\n", 40)
	middle := strings.Repeat("important middle stacktrace detail\n", 80)
	suffix := "Final error code: 42"
	truncated := prefix + "\n<truncated 2800 bytes>\n" + suffix
	full := prefix + middle + suffix

	if !SameUserPromptText(truncated, full) || !SameUserPromptText(full, truncated) {
		t.Fatalf("expected truncated and full prompts to match")
	}
	if !PrefersPromptText(full, truncated) {
		t.Fatalf("expected full prompt to be preferred over <truncated N bytes> excerpt")
	}
	if PrefersPromptText(truncated, full) {
		t.Fatalf("truncated prompt must not overwrite full prompt")
	}
}

func TestUpgradeTracePromptText(t *testing.T) {
	db, err := Open("sqlite", t.TempDir()+"/meta.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx := context.Background()
	if err := db.EnsureSeed(ctx, "konrad@23step.com", nil); err != nil {
		t.Fatal(err)
	}
	owner, err := db.PrincipalForEmail(ctx, "konrad@23step.com")
	if err != nil {
		t.Fatal(err)
	}
	unresolved := "Review @[23step.com#74:Add /docs developer reference and retire the setup wizard] from codex and fix tests"
	resolved := "Review [23step.com#74: Add /docs developer reference and retire the setup wizard](https://github.com/KonradJanica/23step.com/pull/74) from codex and fix tests"

	if err := db.InsertRun(ctx, owner, RunMeta{
		ID:         "run-up-1",
		OwnerEmail: owner.Email,
		CreatedAt:  "2026-11-23T18:00:00Z",
		Visibility: "private",
		Prompt:     unresolved,
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertTraceEvents(ctx, owner, []TraceEvent{{
		ID:      "ev-up-1",
		OrgID:   owner.OrgID,
		RunID:   "run-up-1",
		Kind:    "user_prompt",
		Ts:      "2026-11-23T18:00:00Z",
		TsUnix:  1795456800000000000,
		Text:    unresolved,
		Harness: "gemini",
	}}); err != nil {
		t.Fatal(err)
	}

	ok, err := db.UpgradeTracePromptText(ctx, owner, "run-up-1", "ev-up-1", resolved, false, false)
	if err != nil || !ok {
		t.Fatalf("UpgradeTracePromptText: ok=%v err=%v", ok, err)
	}
	// Steady-state call must be a no-op, and reverse call must not downgrade.
	ok2, err := db.UpgradeTracePromptText(ctx, owner, "run-up-1", "ev-up-1", resolved, false, false)
	if err != nil || ok2 {
		t.Fatalf("steady-state UpgradeTracePromptText: ok=%v err=%v", ok2, err)
	}
	ok3, err := db.UpgradeTracePromptText(ctx, owner, "run-up-1", "ev-up-1", unresolved, false, false)
	if err != nil || ok3 {
		t.Fatalf("downgrade UpgradeTracePromptText: ok=%v err=%v", ok3, err)
	}
	evs, err := db.ListTraceEvents(ctx, owner.OrgID, "run-up-1")
	if err != nil || len(evs) != 1 || evs[0].Text != resolved {
		t.Fatalf("upgraded trace events = %+v, err=%v", evs, err)
	}
}
