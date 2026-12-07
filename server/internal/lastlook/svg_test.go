package lastlook

import (
	"regexp"
	"strings"
	"testing"
)

func TestRenderVerdictAndReplayBadgesMatchHeightAndFormat(t *testing.T) {
	replay := RenderReplayBadgeSVG()
	if !strings.HasPrefix(replay, "<svg ") || !strings.HasSuffix(replay, "</svg>") {
		t.Fatalf("unexpected replay SVG envelope: %s", replay)
	}
	if !strings.Contains(replay, `height="24"`) || !strings.Contains(replay, "23step replay") {
		t.Fatalf("expected 24px 23step replay pill, got: %s", replay)
	}

	cases := []struct {
		name      string
		in        PluginBadgeInput
		wantLeft  string
		wantRight string
		wantDot   string
	}{
		{"lastlook_on_demand", PluginBadgeInput{PluginID: "lastlook", Status: "on_demand"}, "23step LastLook", "On demand · Run", "#38bdf8"},
		{"lastlook_paused", PluginBadgeInput{PluginID: "lastlook", Status: "paused"}, "23step LastLook", "Paused", "#64748b"},
		{"lastlook_queued", PluginBadgeInput{PluginID: "lastlook", Status: "queued"}, "23step LastLook", "Analyzing...", "#94a3b8"},
		{"lastlook_safe_scored", PluginBadgeInput{PluginID: "lastlook", Status: "ready", Verdict: VerdictSafeToMerge, Score: 92, ScoreSet: true, PrimaryCount: 2}, "23step LastLook", "92/100 · Safe to merge · 2 must-read", "#34d399"},
		{"lastlook_verify", PluginBadgeInput{PluginID: "lastlook", Status: "ready", Verdict: VerdictNeedsVerification, SecondaryCount: 1}, "23step LastLook", "Needs verification · 1 risk", "#fbbf24"},
		{"lastlook_blocked", PluginBadgeInput{PluginID: "lastlook", Status: "ready", Verdict: VerdictBlocked, Score: 38, ScoreSet: true, SecondaryCount: 10}, "23step LastLook", "38/100 · Blocked · 10 risks", "#f87171"},
		{"lastlook_failed", PluginBadgeInput{PluginID: "lastlook", Status: "failed"}, "23step LastLook", "Analysis failed", "#f87171"},
		{"lastlook_out_of_credits", PluginBadgeInput{PluginID: "lastlook", Status: "out_of_credits"}, "23step LastLook", "Out of credits", "#fbbf24"},
		{"lastlook_custom", PluginBadgeInput{PluginID: "lastlook", Status: "ready", Verdict: "Custom <ok>"}, "23step LastLook", "Custom &lt;ok&gt;", "#60a5fa"},
		{"debtradar_clean", PluginBadgeInput{PluginID: "debtradar", Status: "ready", Verdict: "Clean — Zero Hidden Debt", Score: 95, ScoreSet: true}, "23step DebtRadar", "95/100 · Clean", "#34d399"},
		{"debtradar_triage", PluginBadgeInput{PluginID: "debtradar", Status: "ready", Verdict: "Shortcuts Flagged — Triage Before Merge", Score: 72, ScoreSet: true, PrimaryCount: 3}, "23step DebtRadar", "72/100 · 3 shortcuts", "#fbbf24"},
		{"debtradar_hold", PluginBadgeInput{PluginID: "debtradar", Status: "ready", Verdict: "High Debt Risk — Hold Merge", Score: 41, ScoreSet: true, PrimaryCount: 5}, "23step DebtRadar", "41/100 · Hold · 5 shortcuts", "#f87171"},
		{"polygraph_faithful", PluginBadgeInput{PluginID: "polygraph", Status: "ready", Verdict: "Verified Faithful — No Sabotage Signals", Score: 97, ScoreSet: true}, "23step Polygraph", "97/100 · Faithful", "#34d399"},
		{"polygraph_sabotage", PluginBadgeInput{PluginID: "polygraph", Status: "ready", Verdict: "Sabotage Signals Detected — Hold & Audit", Score: 34, ScoreSet: true, PrimaryCount: 4}, "23step Polygraph", "34/100 · Sabotage Risk", "#f87171"},
		{"schemawatch_ok", PluginBadgeInput{PluginID: "schemawatch", Status: "ready", Verdict: "Backward Compatible", Score: 98, ScoreSet: true}, "23step SchemaWatch", "98/100 · Compatible", "#34d399"},
		{"schemawatch_mig", PluginBadgeInput{PluginID: "schemawatch", Status: "ready", Verdict: "Migration & Drift Review", Score: 76, ScoreSet: true, SecondaryCount: 2}, "23step SchemaWatch", "76/100 · 2 migrations", "#fbbf24"},
		{"schemawatch_break", PluginBadgeInput{PluginID: "schemawatch", Status: "ready", Verdict: "Breaking Contract Change", Score: 40, ScoreSet: true, PrimaryCount: 2}, "23step SchemaWatch", "40/100 · 2 breaking", "#f87171"},
		{"stride_peak", PluginBadgeInput{PluginID: "stride", Status: "ready", Verdict: "Peak Stride", Score: 91, ScoreSet: true}, "23step Stride", "91/100 · Peak Stride", "#34d399"},
		{"stride_loop", PluginBadgeInput{PluginID: "stride", Status: "ready", Verdict: "Loop & Retry Heavy", Score: 46, ScoreSet: true, PrimaryCount: 6}, "23step Stride", "46/100 · 6 retries", "#f87171"},
		{"testforge_ready", PluginBadgeInput{PluginID: "testforge", Status: "ready", Verdict: "Ready to Commit", Score: 90, ScoreSet: true, PrimaryCount: 8}, "23step TestForge", "90/100 · 8 tests", "#34d399"},
		{"aegis_pass", PluginBadgeInput{PluginID: "aegis", Status: "ready", Verdict: "Pass", Score: 96, ScoreSet: true}, "23step Aegis", "96/100 · Pass", "#34d399"},
		{"aegis_blocked", PluginBadgeInput{PluginID: "aegis", Status: "ready", Verdict: "Blocked", Score: 32, ScoreSet: true}, "23step Aegis", "32/100 · Blocked", "#f87171"},
		{"attest_compliant", PluginBadgeInput{PluginID: "attest", Status: "ready", Verdict: "Compliant", Score: 95, ScoreSet: true}, "23step Attest", "95/100 · Compliant", "#34d399"},
		{"attest_noncompliant", PluginBadgeInput{PluginID: "attest", Status: "ready", Verdict: "Non-compliant", Score: 35, ScoreSet: true}, "23step Attest", "35/100 · Non-compliant", "#f87171"},
		{"shiplog_ready", PluginBadgeInput{PluginID: "shiplog", Status: "ready", PrimaryCount: 4}, "23step ShipLog", "4 highlights · Ready", "#34d399"},
		{"shiplog_breaking", PluginBadgeInput{PluginID: "shiplog", Status: "ready", PrimaryCount: 3, SecondaryCount: 1}, "23step ShipLog", "3 highlights · 1 breaking", "#fbbf24"},
		{"guidecraft_ready", PluginBadgeInput{PluginID: "guidecraft", Status: "ready", Verdict: "Publish Ready", Score: 92, ScoreSet: true, PrimaryCount: 6}, "23step GuideCraft", "92/100 · 6 steps", "#34d399"},
		{"lore_synced", PluginBadgeInput{PluginID: "lore", Status: "ready", PrimaryCount: 2, SecondaryCount: 3}, "23step Lore", "2 created · 3 updated", "#34d399"},
		{"techradar_blips", PluginBadgeInput{PluginID: "techradar", Status: "ready", PrimaryCount: 4, TertiaryCount: 2}, "23step TechRadar", "4 blips · 2 moved", "#34d399"},
		{"techradar_mig", PluginBadgeInput{PluginID: "techradar", Status: "ready", PrimaryCount: 3, SecondaryCount: 1}, "23step TechRadar", "3 blips · 1 migration", "#fbbf24"},
	}

	clipRe := regexp.MustCompile(`<clipPath id="([^"]+)">`)
	seenClips := map[string]string{}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svg := RenderPluginBadgeSVG(tc.in)
			if !strings.Contains(svg, `height="24"`) {
				t.Fatalf("badge height must match 24px replay badge: %s", svg)
			}
			if !strings.Contains(svg, tc.wantLeft) {
				t.Fatalf("expected left label %q in SVG: %s", tc.wantLeft, svg)
			}
			if !strings.Contains(svg, tc.wantRight) {
				t.Fatalf("expected right label %q in SVG: %s", tc.wantRight, svg)
			}
			if !strings.Contains(svg, tc.wantDot) {
				t.Fatalf("expected status accent %q in SVG: %s", tc.wantDot, svg)
			}
			if strings.Contains(svg, "textLength=") {
				t.Fatalf("modern badge should not distort typography with textLength: %s", svg)
			}
			m := clipRe.FindStringSubmatch(svg)
			if len(m) != 2 {
				t.Fatalf("expected clipPath id in SVG: %s", svg)
			}
			if prev, dup := seenClips[m[1]]; dup {
				t.Fatalf("clipPath id %q collided between %q and %q", m[1], prev, tc.name)
			}
			seenClips[m[1]] = tc.name
		})
	}
}
