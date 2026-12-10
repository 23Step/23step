package prpreview

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/23Step/23step/server/internal/lastlook"
)

func TestRenderCodeStampSVGCompactAndRichUnified(t *testing.T) {
	// 1. Compact state when no plugins have run yet.
	svgEmpty := RenderCodeStampSVG(CodeStampInput{
		StepTitle:    "Fix mobile header spacing",
		RunCount:     1,
		Finalized:    true,
		SourcePublic: true,
	}, Options{})
	if !strings.HasPrefix(svgEmpty, "<svg ") || !strings.HasSuffix(svgEmpty, "</svg>") {
		t.Fatalf("expected valid SVG wrapper")
	}
	if !strings.Contains(svgEmpty, "23step CodeStamp") || !strings.Contains(svgEmpty, "Replay Ready") || !strings.Contains(svgEmpty, "Sign in · Replay &amp; select plugin") {
		t.Fatalf("expected compact replay CodeStamp SVG, got: %s", svgEmpty)
	}

	// 2. Pending plugins show Analyzing compact card.
	svgPending := RenderCodeStampSVG(CodeStampInput{
		RunCount:  2,
		Finalized: true,
		Plugins: []CodeStampPluginSummary{
			{PluginID: "lastlook", Name: "LastLook", Status: "queued"},
			{PluginID: "debtradar", Name: "DebtRadar", Status: "processing"},
		},
	}, Options{})
	if !strings.Contains(svgPending, "Analyzing 2 plugins") || !strings.Contains(svgPending, "Running LastLook, DebtRadar") {
		t.Fatalf("expected pending CodeStamp SVG, got: %s", svgPending)
	}

	// 3. Rich unified CodeStamp SVG combining multiple ready plugins + LastLook highlights + secret scrubbing.
	lastlookSec, _ := json.Marshal(lastlook.StructuredLastLook{
		Score:         38,
		Verdict:       lastlook.VerdictBlocked,
		VerdictReason: "Auth check bypassed by bob@secret.example using sk-live-1234567890abcdef12345678.",
		WhatLastLookCaught: []lastlook.FindingItem{
			{Severity: "high", Category: "Security", Title: "Unchecked webhook token", Evidence: "web-app/internal/api/auth.go skips signature verification"},
		},
	})
	richInput := CodeStampInput{
		StepTitle:       "Refactor auth callback",
		RunCount:        3,
		StepCount:       18,
		ScreenshotCount: 5,
		Finalized:       true,
		SourcePublic:    true,
		Plugins: []CodeStampPluginSummary{
			{PluginID: "lastlook", Name: "LastLook", Status: "ready", Verdict: lastlook.VerdictBlocked, Score: 38, ScoreSet: true, SecondaryCount: 1},
			{PluginID: "debtradar", Name: "DebtRadar", Status: "ready", Verdict: "Clean", Score: 94, ScoreSet: true},
			{PluginID: "aegis", Name: "Aegis", Status: "ready", Verdict: "Pass", Score: 96, ScoreSet: true},
		},
		PrimaryPreview: &PluginInput{
			PluginID:     "lastlook",
			Status:       "ready",
			Title:        "Refactor auth callback",
			Verdict:      lastlook.VerdictBlocked,
			Score:        38,
			ScoreSet:     true,
			SectionsJSON: string(lastlookSec),
		},
	}

	svgRich := RenderCodeStampSVG(richInput, Options{})
	for _, want := range []string{
		"23step CodeStamp",
		"38/100 · Blocked",
		"LastLook · 38/100 · Blocked",
		"DebtRadar · 94/100 · Clean",
		"Aegis · 96/100 · Pass",
		"+ Run any plugin in step view",
		"Sign in to open step replay &amp; select any plugin",
		"[redacted-email]",
		"[redacted]",
	} {
		if !strings.Contains(svgRich, want) {
			t.Fatalf("rich CodeStamp SVG missing %q:\n%s", want, svgRich)
		}
	}
	for _, forbidden := range []string{"bob@secret.example", "sk-live-1234567890abcdef12345678"} {
		if strings.Contains(svgRich, forbidden) {
			t.Fatalf("rich CodeStamp SVG leaked %q", forbidden)
		}
	}

	// 4. HidePaths redacts file paths and step title.
	svgHidden := RenderCodeStampSVG(richInput, Options{HidePaths: true})
	if strings.Contains(svgHidden, "web-app/internal/api/auth.go") || strings.Contains(svgHidden, "Refactor auth callback") {
		t.Fatalf("HidePaths CodeStamp SVG must redact paths and title:\n%s", svgHidden)
	}

	// 5. CompactOnly=true collapses rich ready state to compact banner with inline scores.
	compactReady := richInput
	compactReady.CompactOnly = true
	svgCompactReady := RenderCodeStampSVG(compactReady, Options{})
	if !strings.Contains(svgCompactReady, "LastLook · 38/100 · Blocked") || !strings.Contains(svgCompactReady, "DebtRadar · 94/100 · Clean") {
		t.Fatalf("expected compact ready CodeStamp SVG to list inline plugin scores:\n%s", svgCompactReady)
	}
}

func TestSampleCodeStampSVGWithPrimaryDeduplicatesAndFocuses(t *testing.T) {
	svg := SampleCodeStampSVGWithPrimary([]string{"lastlook", "debtradar", "debtradar"}, "debtradar", false, Options{})
	if !strings.HasPrefix(svg, "<svg ") || !strings.HasSuffix(svg, "</svg>") {
		t.Fatalf("expected valid SVG wrapper")
	}
	if !strings.Contains(svg, "23step CodeStamp — DebtRadar") || !strings.Contains(svg, "LastLook ·") {
		t.Fatalf("expected DebtRadar header pill and LastLook chip:\n%s", svg)
	}
	if strings.Count(svg, ">DebtRadar ·") != 2 {
		// One occurrence in the header status pill and one in the chips row (deduplicated).
		t.Fatalf("expected deduplicated DebtRadar entries (header pill + single chip), got count=%d:\n%s", strings.Count(svg, ">DebtRadar ·"), svg)
	}
}
