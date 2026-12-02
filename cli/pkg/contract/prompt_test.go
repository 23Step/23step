package contract

import "strings"
import "testing"

func TestPreparePromptRedactsAndCaps(t *testing.T) {
	in := "email ada@example.com\nuse st_live_7f3a91c0example"
	got, redacted, truncated := PreparePrompt(in)
	if !redacted || truncated || strings.Contains(got, "ada@") || strings.Contains(got, "st_live") || !strings.Contains(got, "\n") {
		t.Fatalf("prompt %q redacted %v truncated %v", got, redacted, truncated)
	}
	long := strings.Repeat("b", MaxPromptBytes+32)
	capped, _, truncated := PreparePrompt(long)
	if !truncated || len(capped) != MaxPromptBytes {
		t.Fatalf("cap %d truncated %v", len(capped), truncated)
	}
	if PromptTitle("ignored\nrest") != "ignored" {
		t.Fatal(PromptTitle("ignored\nrest"))
	}
}

func TestCleanUserPromptResolvesMentionsAndWrappers(t *testing.T) {
	rawAgy := `<USER_REQUEST>
Review @[23step.com#74:Add /docs developer reference and retire the setup wizard] and @[web-app/internal/api/step.go] from codex and fix tests
</USER_REQUEST>
<ADDITIONAL_METADATA>
The current local time is: 2026-11-23T18:48:56+01:00.

The user has mentioned some items in the form @[ITEM]. Here is extra information about the items that were mentioned by the user, in the order that they appear:

@[23step.com#74:Add /docs developer reference and retire the setup wizard] is a [Link]:
URL: https://github.com/KonradJanica/23step.com/pull/74
Title: Add /docs developer reference and retire the setup wizard
Provider: github
Description:
## What changed
URL: https://decoy.example.com/should-not-override
Title: Decoy title inside description

@[web-app/internal/api/step.go] is a [File]:
URI: file:///Users/konradjanica/23step.com/web-app/internal/api/step.go
Path: /Users/konradjanica/23step.com/web-app/internal/api/step.go
</ADDITIONAL_METADATA>
<USER_SETTINGS_CHANGE>
The user changed setting Model Selection.
</USER_SETTINGS_CHANGE>`

	got := CleanUserPrompt(rawAgy)
	want := "Review [23step.com#74: Add /docs developer reference and retire the setup wizard](https://github.com/KonradJanica/23step.com/pull/74) and `web-app/internal/api/step.go` from codex and fix tests"
	if got != want {
		t.Fatalf("CleanUserPrompt got:\n%s\nwant:\n%s", got, want)
	}

	title := PromptTitle(got)
	wantTitle := "Review 23step.com#74: Add /docs developer reference and retire the setup wizard …"
	if title != wantTitle {
		t.Fatalf("PromptTitle got %q, want %q", title, wantTitle)
	}

	// Bracketed PR title and Wikipedia unbalanced parenthesis URL.
	rawBrackets := `<USER_REQUEST>
Check @[repo#12:[WIP] Scope (v2)]
</USER_REQUEST>
<ADDITIONAL_METADATA>
@[repo#12:[WIP] Scope (v2)] is a [Link]:
URL: https://en.wikipedia.org/wiki/Scope_(computer_science)
Title: [WIP] Scope (v2)
</ADDITIONAL_METADATA>`
	gotB := CleanUserPrompt(rawBrackets)
	wantB := `Check [repo#12: \[WIP\] Scope (v2)](https://en.wikipedia.org/wiki/Scope_(computer_science))`
	if gotB != wantB {
		t.Fatalf("brackets CleanUserPrompt got %q, want %q", gotB, wantB)
	}
	if gotBT := PromptTitle(gotB); gotBT != "Check repo#12: [WIP] Scope (v2)" {
		t.Fatalf("brackets PromptTitle got %q", gotBT)
	}

	// Subagent role prefix must remain intact in PromptTitle.
	if roleTitle := PromptTitle("[Auth Researcher] Audit auth routes"); roleTitle != "[Auth Researcher] Audit auth routes" {
		t.Fatalf("role PromptTitle got %q", roleTitle)
	}

	// Cursor <user_query> wrapper with <timestamp> and <image_files>.
	rawCursor := "[Image]\n<image_files>\n1. /tmp/img.png\n</image_files>\n<timestamp>Monday, Nov 23, 2026</timestamp>\n<user_query>\nFix navbar alignment on mobile\n</user_query>"
	if gotC := CleanUserPrompt(rawCursor); gotC != "Fix navbar alignment on mobile" {
		t.Fatalf("Cursor CleanUserPrompt got %q", gotC)
	}
	if !HasHumanPrompt(rawCursor) || HasHumanPrompt("<timestamp>now</timestamp>\n<user_query>\n   \n</user_query>") {
		t.Fatalf("Cursor HasHumanPrompt mismatch")
	}

	// Mid-sentence mention of <user_query> must not be stripped.
	quoted := "Why does Cursor wrap prompts in <user_query>foo</user_query>?"
	if gotQ := CleanUserPrompt(quoted); gotQ != quoted {
		t.Fatalf("mid-sentence <user_query> altered: %q", gotQ)
	}
}
