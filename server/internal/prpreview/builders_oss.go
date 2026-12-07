//go:build !ee

package prpreview

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/23Step/23step/server/internal/lastlook"
)

// RenderPluginPreviewSVG builds and renders the LastLook PR preview SVG card
// in 23step OSS builds.
func RenderPluginPreviewSVG(in PluginInput, opts Options) string {
	return RenderCardSVG(BuildPluginPreviewCard(in, opts))
}

// SamplePluginPreviewSVG renders a realistic LastLook sample preview card in OSS builds.
func SamplePluginPreviewSVG(pluginID string, opts Options) string {
	return RenderPluginPreviewSVG(SamplePluginInput(pluginID), opts)
}

// SamplePluginInput returns a realistic sample PluginInput for LastLook in OSS builds.
func SamplePluginInput(pluginID string) PluginInput {
	pid := strings.ToLower(strings.TrimSpace(pluginID))
	if pid == "" {
		pid = "lastlook"
	}
	return PluginInput{
		PluginID: pid,
		Status:   "ready",
		Title:    "Add self-hosted OIDC sign-in & LastLook BYOK",
		Verdict:  lastlook.VerdictSafeToMerge,
		Score:    92,
		ScoreSet: true,
		Summary:  "All unit tests passed with clean diff triage and zero regressions.",
	}
}

// BuildPluginPreviewCard builds a LastLook preview card or a generic ready/pending card.
func BuildPluginPreviewCard(in PluginInput, opts Options) PreviewCard {
	pid := strings.ToLower(strings.TrimSpace(in.PluginID))
	st := strings.ToLower(strings.TrimSpace(in.Status))
	name, mark, color := "23step LastLook", "CT", "#0ea5e9"
	if pid != "lastlook" {
		name, mark, color = "23step", "23", "#10b981"
	}
	if st != "ready" {
		pill := "Analyzing…"
		tone := TonePending
		if st == "failed" {
			pill = "Analysis failed"
			tone = ToneDanger
		}
		return PreviewCard{
			PluginID:    pid,
			PluginName:  name,
			Mark:        mark,
			AvatarColor: color,
			Compact:     true,
			Tone:        tone,
			StatusPill:  pill,
			Headline:    name + " — " + pill,
			Summary:     "Open 23step to inspect this session.",
			FooterCTA:   "Open report →",
		}
	}
	if pid != "lastlook" {
		return PreviewCard{
			PluginID:    pid,
			PluginName:  name,
			Mark:        mark,
			AvatarColor: color,
			Tone:        ToneInfo,
			StatusPill:  in.Verdict,
			Headline:    in.Title,
			Summary:     in.Summary,
			FooterCTA:   "Open report →",
		}
	}

	var sc lastlook.StructuredLastLook
	_ = json.Unmarshal([]byte(in.SectionsJSON), &sc)
	verdict := strings.TrimSpace(sc.Verdict)
	if verdict == "" {
		verdict = strings.TrimSpace(in.Verdict)
	}
	if verdict == "" {
		verdict = "Ready"
	}
	score := sc.Score
	scoreSet := score > 0
	if !scoreSet && in.ScoreSet {
		score = in.Score
		scoreSet = true
	}
	findings := sc.WhatLastLookCaught
	if len(findings) == 0 {
		findings = sc.WhatsTheLastLook
	}
	riskCount := 0
	for _, f := range findings {
		if !strings.EqualFold(strings.TrimSpace(f.Severity), "verified") {
			riskCount++
		}
	}
	tone := ToneInfo
	vl := strings.ToLower(verdict)
	switch {
	case strings.Contains(vl, "safe"):
		tone = ToneSafe
		color = "#059669"
	case strings.Contains(vl, "block") || strings.Contains(vl, "fail"):
		tone = ToneDanger
		color = "#dc2626"
	case strings.Contains(vl, "review") || strings.Contains(vl, "verif"):
		tone = ToneWarn
		color = "#d97706"
	}
	statusPill := verdict
	if scoreSet {
		statusPill = fmt.Sprintf("%d/100 · %s", score, verdict)
	}
	headline := "LastLook Pre-Merge Review"
	if !opts.HidePaths && strings.TrimSpace(in.Title) != "" {
		headline += " — " + strings.TrimSpace(in.Title)
	}
	summary := strings.TrimSpace(sc.VerdictReason)
	if summary == "" {
		summary = strings.TrimSpace(sc.TLDR)
	}
	if opts.HidePaths {
		summary = fmt.Sprintf("Verdict: %s. Flagged %d risks across %d triaged files.", verdict, riskCount, len(sc.DiffTriage))
	}

	var sections []CardSection
	if len(findings) > 0 {
		sorted := append([]lastlook.FindingItem(nil), findings...)
		sort.SliceStable(sorted, func(i, j int) bool {
			return ossSevRank(sorted[i].Severity) < ossSevRank(sorted[j].Severity)
		})
		if len(sorted) > 3 {
			sorted = sorted[:3]
		}
		bullets := make([]BulletItem, 0, len(sorted))
		for _, f := range sorted {
			lead := f.Title
			detail := f.Evidence
			if opts.HidePaths {
				lead = f.Category
				detail = "Flagged in session verification."
			}
			bullets = append(bullets, BulletItem{
				Tag:      strings.ToUpper(strings.TrimSpace(f.Severity)),
				TagTone:  ossSeverityTone(f.Severity),
				BoldLead: lead,
				Text:     detail,
			})
		}
		sections = append(sections, CardSection{Title: "What LastLook Flagged", Kind: "bullets", Bullets: bullets})
	}
	return PreviewCard{
		PluginID:    "lastlook",
		PluginName:  name,
		Mark:        mark,
		AvatarColor: color,
		Tone:        tone,
		StatusPill:  statusPill,
		Headline:    headline,
		Summary:     summary,
		Sections:    sections,
		FooterCTA:   "Open full LastLook report →",
	}
}

func ossSevRank(s string) int {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "critical":
		return 0
	case "high":
		return 1
	case "medium":
		return 2
	case "low":
		return 3
	default:
		return 4
	}
}

func ossSeverityTone(s string) Tone {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "critical", "high":
		return ToneDanger
	case "medium":
		return ToneWarn
	case "verified":
		return ToneSafe
	default:
		return ToneInfo
	}
}
