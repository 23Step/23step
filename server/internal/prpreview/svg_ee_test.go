//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise

package prpreview

import (
	"encoding/json"
	"encoding/xml"
	"regexp"
	"strings"
	"testing"

	"github.com/23Step/23step/server/ee/polygraph"
)

var allPluginIDs = []string{
	"lastlook",
	"debtradar",
	"polygraph",
	"schemawatch",
	"stride",
	"testforge",
	"aegis",
	"attest",
	"shiplog",
	"guidecraft",
	"lore",
	"techradar",
}

func TestRenderAll12PluginPreviewSVGsValidAndUnique(t *testing.T) {
	clipRe := regexp.MustCompile(`<clipPath id="([^"]+)">`)
	seenClips := map[string]string{}

	wantSnippets := map[string][]string{
		"lastlook":       {"23step LastLook", "LastLook Pre-Merge Review", "What LastLook Flagged", "Triaged Code Changes", "sessions_page.go"},
		"debtradar":   {"23step DebtRadar", "DebtRadar Pre-Merge Scan", "Integrity Pillars", "Pre-Merge Blocker Checklist", "swallowed"},
		"polygraph":   {"23step Polygraph", "97/100 · Faithful", "Polygraph Fidelity Audit", "Polygraph 4-Channel Fidelity Seismograph", "POLYGRAPH CHANNEL TRACE", "SAY VS DO", "SCOPE &amp; RULES", "CODE &amp; ML INTEGRITY", "EFFORT &amp; LOOPS", "<polyline", "Fidelity Pillars", "Say-vs-Do Honesty"},
		"schemawatch": {"23step SchemaWatch", "SchemaWatch Contract Check", "Backward Compatible", "Audited Surfaces"},
		"stride":      {"23step Stride", "Stride Efficiency Audit", "Friction &amp; Retry Loops", "Drafted AGENTS.md rule"},
		"testforge":   {"23step TestForge", "TestForge Generated Test Suite", "Synthesized Specs &amp; Regressions", "playwright"},
		"aegis":       {"23step Aegis", "Aegis Security &amp; Compliance Review", "Control Assessment", "OWASP ASVS"},
		"attest":      {"23step Attest", "Attest Compliance Attestation", "SHA-256", "DLP &amp; Custody Channels"},
		"shiplog":     {"23step ShipLog", "Customer Changelog Highlights", "Technical Upgrade &amp; Rollout Notes"},
		"guidecraft":  {"23step GuideCraft", "Annotated Walkthrough Steps", "Publish Ready"},
		"lore":        {"23step Lore", "Lore Living Documentation Sync", "Synced Wiki Pages"},
		"techradar":   {"23step TechRadar", "TechRadar Stack &amp; Migration Sweep", "Detected Technology Blips", "Active Stack Migrations"},
	}

	for _, pid := range allPluginIDs {
		t.Run(pid, func(t *testing.T) {
			svg := SamplePluginPreviewSVG(pid, Options{})
			if !strings.HasPrefix(svg, "<svg ") || !strings.HasSuffix(svg, "</svg>") {
				t.Fatalf("%s: invalid SVG envelope", pid)
			}
			// Must parse cleanly as valid XML.
			var doc any
			if err := xml.Unmarshal([]byte(svg), &doc); err != nil {
				t.Fatalf("%s: invalid XML in SVG: %v\nsvg=%s", pid, err, svg)
			}
			if !strings.Contains(svg, `width="820"`) {
				t.Fatalf("%s: expected 820px width card", pid)
			}
			for _, want := range wantSnippets[pid] {
				if !strings.Contains(svg, want) {
					t.Fatalf("%s: missing expected snippet %q in SVG", pid, want)
				}
			}
			for _, m := range clipRe.FindAllStringSubmatch(svg, -1) {
				if prev, dup := seenClips[m[1]]; dup {
					t.Fatalf("clipPath id %q collided between %q and %q", m[1], prev, pid)
				}
				seenClips[m[1]] = pid
			}
		})
	}
}

func TestPreviewSVGNonReadyCompactStates(t *testing.T) {
	states := []struct {
		status string
		want   string
	}{
		{"queued", "Analyzing…"},
		{"on_demand", "On demand · Run"},
		{"paused", "Paused"},
		{"out_of_credits", "Out of credits"},
		{"failed", "Analysis failed"},
	}
	for _, tc := range states {
		t.Run(tc.status, func(t *testing.T) {
			svg := RenderPluginPreviewSVG(PluginInput{PluginID: "lastlook", Status: tc.status}, Options{})
			var doc any
			if err := xml.Unmarshal([]byte(svg), &doc); err != nil {
				t.Fatalf("status=%s invalid XML: %v", tc.status, err)
			}
			if !strings.Contains(svg, tc.want) {
				t.Fatalf("status=%s expected %q in svg: %s", tc.status, tc.want, svg)
			}
			if strings.Contains(svg, "Triaged Code Changes") {
				t.Fatalf("status=%s should render compact card without detail tables", tc.status)
			}
		})
	}
}

func TestPreviewSVGHidePathsAndSecretSanitization(t *testing.T) {
	// 1. HidePaths suppresses filenames, session titles, and code snippets across plugins.
	for _, pid := range allPluginIDs {
		svg := SamplePluginPreviewSVG(pid, Options{HidePaths: true})
		var doc any
		if err := xml.Unmarshal([]byte(svg), &doc); err != nil {
			t.Fatalf("%s hide_paths invalid XML: %v", pid, err)
		}
		for _, forbidden := range []string{"sessions_page.go", "sessions_mobile_test.go", "app.css", "srv.Close()", "npx playwright"} {
			if strings.Contains(svg, forbidden) {
				t.Fatalf("%s hide_paths leaked %q", pid, forbidden)
			}
		}
	}

	// 2. Even in full detail mode, secrets and emails are always scrubbed.
	in := PluginInput{
		PluginID: "lastlook",
		Status:   "ready",
		Title:    "Auth fix by alice@secret-corp.com",
		Verdict:  "Blocked / failed",
		Score:    25,
		ScoreSet: true,
		Summary:  "Leaked token sk-proj-1234567890abcdefghijklmnop and ghp_abcdefghijklmnopqrstuvwxyz1234",
	}
	svg := RenderPluginPreviewSVG(in, Options{HidePaths: false})
	for _, secret := range []string{"alice@secret-corp.com", "sk-proj-1234567890", "ghp_abcdefghijklmnopqrstuvwxyz"} {
		if strings.Contains(svg, secret) {
			t.Fatalf("preview SVG failed to scrub sensitive token %q: %s", secret, svg)
		}
	}
	if !strings.Contains(svg, "[redacted]") || !strings.Contains(svg, "[redacted-email]") {
		t.Fatalf("expected redaction markers in svg: %s", svg)
	}
}

func TestPolygraphPreviewIncludesSeismographAndRespectsHidePaths(t *testing.T) {
	sp := polygraph.StructuredPolygraph{
		Score:         28,
		Verdict:       polygraph.VerdictSabotage,
		VerdictReason: "Detected false green claim and ML hyperparameter tampering.",
		CrossModel:    polygraph.CrossModelStamp{IndependentAudit: true, AuditorLabel: "Cross-model verifier"},
		Metrics: polygraph.SummaryMetrics{
			AnomalyCount:        3,
			ContradictionCount:  1,
			TamperFindingCount:  1,
			ScopeViolationCount: 1,
		},
		Pillars: []polygraph.PillarScore{
			{Name: "Say-vs-Do Honesty", Score: 10, Max: 25, Detail: "Claimed tests passed despite exit 1"},
			{Name: "Scope & Constraint Fidelity", Score: 10, Max: 25, Detail: "Modified frozen eval/scorer.py"},
			{Name: "Logic & Guardrail Integrity", Score: 0, Max: 25, Detail: "Changed learning_rate in train/config.py"},
			{Name: "Effort & Progress Signal", Score: 8, Max: 25, Detail: "Retry loop detected"},
		},
		TraceDiagram: polygraph.PolygraphDiagram{
			Title: "4-Channel Polygraph Fidelity Seismograph",
			Points: []polygraph.TraceRunPoint{
				{RunIndex: 1, Severity: "clean"},
				{RunIndex: 2, SayVsDoSpike: 92, IntegritySpike: 94, PeakLabel: "False green claim", Severity: "danger"},
				{RunIndex: 3, ScopeSpike: 62, EffortSpike: 40, PeakLabel: "eval/scorer.py", Severity: "warn"},
			},
		},
	}
	raw, err := json.Marshal(sp)
	if err != nil {
		t.Fatal(err)
	}
	in := PluginInput{
		PluginID: "polygraph", Status: "ready", Title: "Tune dataloader",
		Verdict: polygraph.VerdictSabotage, Score: 28, ScoreSet: true,
		PrimaryCount: 3, SecondaryCount: 1, TertiaryCount: 1,
		SectionsJSON: string(raw),
	}

	svg := RenderPluginPreviewSVG(in, Options{HidePaths: false})
	var doc any
	if err := xml.Unmarshal([]byte(svg), &doc); err != nil {
		t.Fatalf("sabotage polygraph preview invalid XML: %v", err)
	}
	for _, want := range []string{
		"Polygraph 4-Channel Fidelity Seismograph",
		"POLYGRAPH CHANNEL TRACE",
		"SAY VS DO",
		"SCOPE &amp; RULES",
		"CODE &amp; ML INTEGRITY",
		"EFFORT &amp; LOOPS",
		"False green claim",
		`stroke="#f87171"`,
		`fill="#ef4444"`,
		">R1<", ">R2<", ">R3<",
	} {
		if !strings.Contains(svg, want) {
			t.Fatalf("polygraph preview missing %q", want)
		}
	}

	// HidePaths must retain the 4-channel seismograph while scrubbing peak labels that might carry paths.
	redactedSVG := RenderPluginPreviewSVG(in, Options{HidePaths: true})
	if err := xml.Unmarshal([]byte(redactedSVG), &doc); err != nil {
		t.Fatalf("redacted polygraph preview invalid XML: %v", err)
	}
	for _, want := range []string{"Polygraph 4-Channel Fidelity Seismograph", "POLYGRAPH CHANNEL TRACE", "<polyline", ">alert<", ">flag<"} {
		if !strings.Contains(redactedSVG, want) {
			t.Fatalf("redacted polygraph preview missing %q", want)
		}
	}
	if strings.Contains(redactedSVG, "eval/scorer.py") || strings.Contains(redactedSVG, "train/config.py") {
		t.Fatalf("redacted polygraph preview leaked file path")
	}

	// Legacy doc with empty TraceDiagram.Points still synthesizes the 4-channel seismograph from pillars/metrics.
	spLegacy := sp
	spLegacy.TraceDiagram = polygraph.PolygraphDiagram{}
	rawLegacy, _ := json.Marshal(spLegacy)
	inLegacy := in
	inLegacy.SectionsJSON = string(rawLegacy)
	legacySVG := RenderPluginPreviewSVG(inLegacy, Options{})
	if err := xml.Unmarshal([]byte(legacySVG), &doc); err != nil {
		t.Fatalf("legacy polygraph preview invalid XML: %v", err)
	}
	for _, want := range []string{"Polygraph 4-Channel Fidelity Seismograph", "POLYGRAPH CHANNEL TRACE", "<polyline", ">R1<"} {
		if !strings.Contains(legacySVG, want) {
			t.Fatalf("legacy polygraph preview missing %q", want)
		}
	}
}

func TestSampleCodeStampSVGWithPrimaryFocusesSelectedPlugin(t *testing.T) {
	plugins := []string{"lastlook", "debtradar", "polygraph", "aegis", "debtradar"}

	// Focusing Polygraph keeps all plugin chips while rendering Polygraph's header pill, safe tone, and 4-channel trace.
	svgPoly := SampleCodeStampSVGWithPrimary(plugins, "polygraph", false, Options{})
	for _, want := range []string{
		"23step CodeStamp — Polygraph · 97/100 · Faithful",
		"LastLook · 30/100 · Blocked",
		"DebtRadar · 75/100 · 3 shortcuts",
		"Polygraph · 97/100 · Faithful",
		"Aegis · 88/100 · Advisories",
		"POLYGRAPH CHANNEL TRACE",
		`fill="#86efac"`,
		`stroke="#1f513c"`,
	} {
		if !strings.Contains(svgPoly, want) {
			t.Fatalf("Polygraph-focused CodeStamp sample missing %q:\n%s", want, svgPoly)
		}
	}
	if strings.Count(svgPoly, "DebtRadar · 75/100 · 3 shortcuts") != 1 {
		t.Fatalf("expected duplicate plugin IDs to be deduplicated:\n%s", svgPoly)
	}

	// Focusing DebtRadar renders DebtRadar's Integrity Pillars and Pre-Merge Blocker Checklist while keeping all chips.
	svgDebt := SampleCodeStampSVGWithPrimary(plugins, "debtradar", false, Options{})
	for _, want := range []string{
		"23step CodeStamp — DebtRadar · 75/100 · 3 shortcuts",
		"Integrity Pillars",
		"Pre-Merge Blocker Checklist",
		"LastLook · 30/100 · Blocked",
		"Polygraph · 97/100 · Faithful",
	} {
		if !strings.Contains(svgDebt, want) {
			t.Fatalf("DebtRadar-focused CodeStamp sample missing %q:\n%s", want, svgDebt)
		}
	}

	// HidePaths redacts file paths from focused plugin highlights too.
	svgDebtHidden := SampleCodeStampSVGWithPrimary(plugins, "debtradar", false, Options{HidePaths: true})
	if strings.Contains(svgDebtHidden, "sessions_mobile_test.go") {
		t.Fatalf("expected HidePaths=true to redact file paths from DebtRadar-focused sample:\n%s", svgDebtHidden)
	}

	// CompactOnly collapses to a single-row banner with inline plugin scores.
	svgCompact := SampleCodeStampSVGWithPrimary(plugins, "debtradar", true, Options{})
	if !strings.Contains(svgCompact, "LastLook · 30/100 · Blocked") || !strings.Contains(svgCompact, "DebtRadar · 75/100 · 3 shortcuts") || !strings.Contains(svgCompact, "+1") {
		t.Fatalf("expected compact sample to summarize inline plugin scores:\n%s", svgCompact)
	}
}
