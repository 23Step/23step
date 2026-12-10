package prpreview

import (
	"fmt"
	"strings"
)

// CodeStampPluginSummary describes one workspace plugin's live status/score
// inside the unified single-SVG CodeStamp card for a shared step (/s/<id>).
type CodeStampPluginSummary struct {
	PluginID       string
	Name           string
	Status         string // "ready", "queued", "processing", "failed", "on_demand", "out_of_credits", "paused"
	Verdict        string
	Score          int
	ScoreSet       bool
	PrimaryCount   int
	SecondaryCount int
	TertiaryCount  int
}

// CodeStampInput carries all data needed to render the single unified
// CodeStamp SVG (`GET /s/{id}/codestamp.svg`) linking straight to `/s/{id}`.
type CodeStampInput struct {
	StepTitle       string
	RunCount        int
	StepCount       int
	ScreenshotCount int
	Finalized       bool
	SourcePublic    bool
	CompactOnly     bool
	UsePrimaryTone  bool
	Plugins         []CodeStampPluginSummary
	PrimaryPreview  *PluginInput
}

// RenderCodeStampSVG renders a single, self-contained, GitHub-safe SVG card
// combining step replay metadata, live plugin score/verdict chips, optional
// primary plugin highlights, and a CTA directing reviewers to `/s/<id>` where
// they can view any report or run additional plugins with their own credits.
func RenderCodeStampSVG(in CodeStampInput, opts Options) string {
	return RenderCardSVG(BuildCodeStampCard(in, opts))
}

// BuildCodeStampCard converts CodeStampInput into a layout-ready PreviewCard.
func BuildCodeStampCard(in CodeStampInput, opts Options) PreviewCard {
	headerMeta := formatCodeStampMeta(in.RunCount, in.StepCount, in.ScreenshotCount)

	var (
		readyCount     int
		pendingNames   []string
		overallTone    Tone
		hasTone        bool
		primarySum     *CodeStampPluginSummary
		primaryTone    Tone
		hasPrimaryTone bool
		matchedPrimary bool
	)

	wantPrimary := ""
	if in.PrimaryPreview != nil && strings.EqualFold(strings.TrimSpace(in.PrimaryPreview.Status), "ready") {
		wantPrimary = strings.ToLower(strings.TrimSpace(in.PrimaryPreview.PluginID))
	}

	chips := make([]ChipItem, 0, len(in.Plugins)+1)
	compactParts := make([]string, 0, len(in.Plugins))

	for i := range in.Plugins {
		ps := in.Plugins[i]
		name := codeStampPluginName(ps.PluginID, ps.Name)
		label, tone, isReady, isPending := formatCodeStampPluginChip(ps, name)
		chips = append(chips, ChipItem{Label: label, Tone: tone})
		if isReady {
			readyCount++
			if wantPrimary != "" && strings.EqualFold(ps.PluginID, wantPrimary) {
				cp := ps
				primarySum = &cp
				primaryTone = tone
				hasPrimaryTone = true
				matchedPrimary = true
			} else if !matchedPrimary && (primarySum == nil || (ps.PluginID == "lastlook" && primarySum.PluginID != "lastlook")) {
				cp := ps
				primarySum = &cp
				primaryTone = tone
				hasPrimaryTone = true
			}
			compactParts = append(compactParts, label)
			overallTone = moreSevereTone(overallTone, tone, hasTone)
			hasTone = true
		} else if isPending {
			pendingNames = append(pendingNames, name)
			if !hasTone {
				overallTone = TonePending
			}
		}
	}

	if in.UsePrimaryTone && hasPrimaryTone {
		overallTone = primaryTone
		hasTone = true
	}

	if !hasTone {
		if len(pendingNames) > 0 {
			overallTone = TonePending
		} else if in.Finalized {
			overallTone = ToneSafe
		} else {
			overallTone = ToneInfo
		}
	}

	avatarColor := "#10b981"
	switch overallTone {
	case ToneDanger:
		avatarColor = "#dc2626"
	case ToneWarn:
		avatarColor = "#d97706"
	case ToneInfo:
		avatarColor = "#2563eb"
	case TonePending:
		avatarColor = "#475569"
	}

	statusPill := "Replay Ready"
	if primarySum != nil {
		statusPill = formatCodeStampHeaderPill(*primarySum)
	} else if len(pendingNames) > 0 {
		if len(pendingNames) == 1 {
			statusPill = "Analyzing " + pendingNames[0] + "…"
		} else {
			statusPill = fmt.Sprintf("Analyzing %d plugins…", len(pendingNames))
		}
	} else if !in.Finalized {
		statusPill = "Recording…"
	}

	// Compact single-row card when rich previews are disabled OR no plugin is ready yet.
	if in.CompactOnly || readyCount == 0 {
		note := ""
		switch {
		case len(compactParts) > 0:
			shown := compactParts
			extra := 0
			if len(shown) > 3 {
				extra = len(shown) - 3
				shown = shown[:3]
			}
			note = strings.Join(shown, " · ")
			if extra > 0 {
				note += fmt.Sprintf(" · +%d more", extra)
			}
		case len(pendingNames) > 0:
			shown := pendingNames
			if len(shown) > 3 {
				shown = shown[:3]
			}
			note = "Running " + strings.Join(shown, ", ") + " — live results update automatically; sign in to open step replay or run plugins."
		case !in.Finalized:
			note = "Session in progress — sign in to follow live or run plugins once complete."
		default:
			note = "Interactive step replay ready — sign in to inspect timeline or run LastLook, DebtRadar, Aegis & more with your credits."
		}
		return PreviewCard{
			PluginID:    "codestamp",
			PluginName:  "23step CodeStamp",
			Mark:        "23",
			AvatarColor: avatarColor,
			Tone:        overallTone,
			StatusPill:  statusPill,
			HeaderMeta:  headerMeta,
			Compact:     true,
			CompactNote: note,
			FooterCTA:   "Sign in · Replay & select plugin →",
		}
	}

	// Rich unified summary card: combine all active plugin chips + primary plugin highlights.
	headline := "Step Review & Replay"
	if !opts.HidePaths && strings.TrimSpace(in.StepTitle) != "" {
		headline = strings.TrimSpace(in.StepTitle)
	}
	summary := "Sign in with a 23step account to replay the session, switch between plugin reports, or run any additional plugin with your own credits."
	var sections []CardSection

	if in.PrimaryPreview != nil && strings.EqualFold(strings.TrimSpace(in.PrimaryPreview.Status), "ready") {
		primCard := BuildPluginPreviewCard(*in.PrimaryPreview, opts)
		if strings.TrimSpace(primCard.Headline) != "" {
			headline = primCard.Headline
		}
		if strings.TrimSpace(primCard.Summary) != "" {
			summary = primCard.Summary
		}
		// Keep up to 2 highest-signal sections so the single CodeStamp SVG stays crisp on PRs.
		maxSecs := 2
		if len(primCard.Sections) < maxSecs {
			maxSecs = len(primCard.Sections)
		}
		if maxSecs > 0 {
			sections = append(sections, primCard.Sections[:maxSecs]...)
		}
	}

	if in.SourcePublic {
		chips = append(chips, ChipItem{Label: "+ Run any plugin in step view"})
	} else {
		chips = append(chips, ChipItem{Label: "Select plugin in step view"})
	}

	return PreviewCard{
		PluginID:    "codestamp",
		PluginName:  "23step CodeStamp",
		Mark:        "23",
		AvatarColor: avatarColor,
		Tone:        overallTone,
		StatusPill:  statusPill,
		HeaderMeta:  headerMeta,
		Headline:    headline,
		Summary:     summary,
		Chips:       chips,
		Sections:    sections,
		FooterCTA:   "Sign in to open step replay & select any plugin →",
	}
}

// SampleCodeStampSVG renders a realistic single CodeStamp SVG preview for the
// CodeStamp settings page given the org's selected plugin IDs and options.
func SampleCodeStampSVG(pluginIDs []string, compactOnly bool, opts Options) string {
	return SampleCodeStampSVGWithPrimary(pluginIDs, "", compactOnly, opts)
}

// SampleCodeStampSVGWithPrimary renders a realistic single CodeStamp SVG
// preview displaying live score/verdict chips for every plugin in pluginIDs
// while optionally focusing primaryPluginID's highlight sections and header pill.
func SampleCodeStampSVGWithPrimary(pluginIDs []string, primaryPluginID string, compactOnly bool, opts Options) string {
	in := CodeStampInput{
		StepTitle:       "Harden session auth & add external reviewer plugin runs",
		RunCount:        2,
		StepCount:       14,
		ScreenshotCount: 4,
		Finalized:       true,
		SourcePublic:    true,
		CompactOnly:     compactOnly,
	}
	wantPrimary := strings.ToLower(strings.TrimSpace(primaryPluginID))
	seen := make(map[string]bool, len(pluginIDs))
	var (
		primary        *PluginInput
		matchedPrimary bool
	)
	for _, rawPID := range pluginIDs {
		pid := strings.ToLower(strings.TrimSpace(rawPID))
		if pid == "" || seen[pid] {
			continue
		}
		seen[pid] = true
		sample := SamplePluginInput(pid)
		sum := CodeStampPluginSummary{
			PluginID:       pid,
			Name:           codeStampPluginName(pid, ""),
			Status:         sample.Status,
			Verdict:        sample.Verdict,
			Score:          sample.Score,
			ScoreSet:       sample.ScoreSet,
			PrimaryCount:   sample.PrimaryCount,
			SecondaryCount: sample.SecondaryCount,
			TertiaryCount:  sample.TertiaryCount,
		}
		in.Plugins = append(in.Plugins, sum)
		if wantPrimary != "" && pid == wantPrimary {
			cp := sample
			primary = &cp
			matchedPrimary = true
		} else if !matchedPrimary && (primary == nil || (pid == "lastlook" && primary.PluginID != "lastlook")) {
			cp := sample
			primary = &cp
		}
	}
	in.PrimaryPreview = primary
	in.UsePrimaryTone = wantPrimary != "" && matchedPrimary
	return RenderCodeStampSVG(in, opts)
}

func formatCodeStampMeta(runs, steps, shots int) string {
	var parts []string
	if runs > 0 {
		if runs == 1 {
			parts = append(parts, "1 run")
		} else {
			parts = append(parts, fmt.Sprintf("%d runs", runs))
		}
	}
	if steps > 0 {
		if steps == 1 {
			parts = append(parts, "1 step")
		} else {
			parts = append(parts, fmt.Sprintf("%d steps", steps))
		}
	}
	if shots > 0 {
		if shots == 1 {
			parts = append(parts, "1 shot")
		} else {
			parts = append(parts, fmt.Sprintf("%d shots", shots))
		}
	}
	if len(parts) == 0 {
		return "Step replay"
	}
	return strings.Join(parts, " · ")
}

func codeStampPluginName(pid, fallback string) string {
	if strings.TrimSpace(fallback) != "" {
		return strings.TrimSpace(fallback)
	}
	switch strings.ToLower(strings.TrimSpace(pid)) {
	case "lastlook":
		return "LastLook"
	case "debtradar":
		return "DebtRadar"
	case "polygraph":
		return "Polygraph"
	case "schemawatch":
		return "SchemaWatch"
	case "stride":
		return "Stride"
	case "testforge":
		return "TestForge"
	case "aegis":
		return "Aegis"
	case "attest":
		return "Attest"
	case "shiplog":
		return "ShipLog"
	case "guidecraft":
		return "GuideCraft"
	case "lore", "adr":
		return "ADR"
	case "techradar":
		return "TechRadar"
	case "skilled":
		return "Skilled"
	default:
		if pid == "" {
			return "Plugin"
		}
		return strings.ToUpper(pid[:1]) + pid[1:]
	}
}

func formatCodeStampHeaderPill(ps CodeStampPluginSummary) string {
	name := codeStampPluginName(ps.PluginID, ps.Name)
	v := shortCodeStampVerdict(ps.PluginID, ps.Verdict, ps.PrimaryCount, ps.SecondaryCount)
	score := ""
	if ps.Score > 0 || (ps.ScoreSet && ps.Score >= 0) {
		score = fmt.Sprintf("%d/100", clampScore(ps.Score))
	}
	if ps.PluginID == "lastlook" {
		if score != "" && v != "" {
			return score + " · " + v
		}
		if v != "" {
			return v
		}
		if score != "" {
			return score
		}
		return "LastLook Ready"
	}
	var parts []string
	parts = append(parts, name)
	if score != "" {
		parts = append(parts, score)
	}
	if v != "" {
		parts = append(parts, v)
	}
	return strings.Join(parts, " · ")
}

func formatCodeStampPluginChip(ps CodeStampPluginSummary, name string) (label string, tone Tone, isReady bool, isPending bool) {
	st := strings.ToLower(strings.TrimSpace(ps.Status))
	switch st {
	case "ready":
		v := shortCodeStampVerdict(ps.PluginID, ps.Verdict, ps.PrimaryCount, ps.SecondaryCount)
		t := codeStampReadyTone(ps)
		score := ""
		if ps.Score > 0 || (ps.ScoreSet && ps.Score >= 0) {
			score = fmt.Sprintf("%d/100", clampScore(ps.Score))
		}
		parts := []string{name}
		if score != "" {
			parts = append(parts, score)
		}
		if v != "" {
			parts = append(parts, v)
		}
		return strings.Join(parts, " · "), t, true, false
	case "failed":
		return name + " · Failed", ToneDanger, false, false
	case "out_of_credits":
		return name + " · Out of credits", ToneWarn, false, false
	case "on_demand":
		return name + " · On demand", ToneOnDemand, false, false
	case "paused":
		return name + " · Paused", TonePaused, false, false
	default:
		return name + " · Running…", TonePending, false, true
	}
}

func shortCodeStampVerdict(pid, verdict string, primary, secondary int) string {
	v := strings.TrimSpace(verdict)
	vl := strings.ToLower(v)
	switch strings.ToLower(strings.TrimSpace(pid)) {
	case "lastlook":
		switch {
		case strings.Contains(vl, "safe"):
			return "Safe to merge"
		case strings.Contains(vl, "block"):
			return "Blocked"
		case strings.Contains(vl, "verif"):
			return "Needs verification"
		case strings.Contains(vl, "review"):
			return "Review carefully"
		}
	case "debtradar":
		switch {
		case strings.Contains(vl, "hold"):
			return "Hold"
		case strings.Contains(vl, "clean"):
			return "Clean"
		case primary > 0:
			return fmt.Sprintf("%d shortcuts", primary)
		}
	case "polygraph":
		switch {
		case strings.Contains(vl, "faithful") || strings.Contains(vl, "no sabotage"):
			return "Faithful"
		case strings.Contains(vl, "sabotage") || strings.Contains(vl, "hold"):
			return "Sabotage Risk"
		case primary > 0:
			return fmt.Sprintf("%d anomalies", primary)
		}
	case "schemawatch":
		if primary > 0 || strings.Contains(vl, "breaking") {
			return "Breaking"
		}
		if secondary > 0 || strings.Contains(vl, "migration") || strings.Contains(vl, "drift") {
			return "Review"
		}
		return "Compatible"
	case "stride":
		switch {
		case strings.Contains(vl, "peak"):
			return "Peak Stride"
		case strings.Contains(vl, "loop"):
			return "Loop heavy"
		}
	case "testforge":
		if primary > 0 {
			return fmt.Sprintf("%d tests", primary)
		}
	case "aegis":
		switch {
		case vl == "pass":
			return "Pass"
		case strings.Contains(vl, "block") || strings.Contains(vl, "fail"):
			return "Blocked"
		case strings.Contains(vl, "advisories"):
			return "Advisories"
		case strings.Contains(vl, "conditional"):
			return "Conditional"
		}
	case "attest":
		switch {
		case vl == "compliant":
			return "Compliant"
		case strings.Contains(vl, "non-compliant") || strings.Contains(vl, "fail"):
			return "Non-compliant"
		case strings.Contains(vl, "advisories"):
			return "Advisories"
		}
	case "shiplog":
		if secondary > 0 {
			return fmt.Sprintf("%d breaking", secondary)
		}
		if primary > 0 {
			return fmt.Sprintf("%d highlights", primary)
		}
		return "Ready"
	case "guidecraft":
		if primary > 0 {
			return fmt.Sprintf("%d steps", primary)
		}
	case "lore":
		if primary+secondary > 0 {
			return fmt.Sprintf("%d pages", primary+secondary)
		}
		return "Synced"
	case "techradar":
		if primary > 0 {
			return fmt.Sprintf("%d blips", primary)
		}
		return "Up to date"
	}
	if v != "" {
		if len([]rune(v)) > 24 {
			return string([]rune(v)[:23]) + "…"
		}
		return v
	}
	return "Ready"
}

func codeStampReadyTone(ps CodeStampPluginSummary) Tone {
	vl := strings.ToLower(strings.TrimSpace(ps.Verdict))
	switch strings.ToLower(strings.TrimSpace(ps.PluginID)) {
	case "lastlook":
		switch {
		case strings.Contains(vl, "block") || strings.Contains(vl, "fail"):
			return ToneDanger
		case strings.Contains(vl, "review") || strings.Contains(vl, "verif"):
			return ToneWarn
		case strings.Contains(vl, "safe"):
			return ToneSafe
		}
	case "debtradar":
		if strings.Contains(vl, "hold") || (ps.ScoreSet && ps.Score < 50) {
			return ToneDanger
		}
		if strings.Contains(vl, "clean") || (ps.PrimaryCount == 0 && ps.Score >= 80) {
			return ToneSafe
		}
		return ToneWarn
	case "polygraph":
		isFaithful := strings.Contains(vl, "faithful") || strings.Contains(vl, "no sabotage")
		if (!isFaithful && (strings.Contains(vl, "sabotage") || strings.Contains(vl, "hold"))) || ps.TertiaryCount > 0 || (ps.ScoreSet && ps.Score < 55) {
			return ToneDanger
		}
		if isFaithful || (ps.PrimaryCount == 0 && ps.Score >= 80) {
			return ToneSafe
		}
		return ToneWarn
	case "schemawatch":
		if ps.PrimaryCount > 0 || strings.Contains(vl, "breaking") {
			return ToneDanger
		}
		if ps.SecondaryCount > 0 || ps.TertiaryCount > 0 || strings.Contains(vl, "migration") || strings.Contains(vl, "drift") {
			return ToneWarn
		}
		return ToneSafe
	case "aegis", "attest":
		if strings.Contains(vl, "block") || strings.Contains(vl, "fail") || strings.Contains(vl, "non-compliant") {
			return ToneDanger
		}
		if strings.Contains(vl, "advisories") || strings.Contains(vl, "conditional") || strings.Contains(vl, "action") {
			return ToneWarn
		}
		return ToneSafe
	case "shiplog":
		if ps.SecondaryCount > 0 {
			return ToneWarn
		}
		return ToneSafe
	case "techradar":
		if ps.SecondaryCount > 0 {
			return ToneWarn
		}
		return ToneSafe
	}
	if ps.ScoreSet {
		if ps.Score < 55 {
			return ToneDanger
		}
		if ps.Score < 80 {
			return ToneWarn
		}
		return ToneSafe
	}
	return ToneSafe
}

func toneSeverityRank(t Tone) int {
	switch t {
	case ToneDanger:
		return 4
	case ToneWarn:
		return 3
	case ToneSafe:
		return 2
	case ToneInfo:
		return 1
	default:
		return 0
	}
}

func moreSevereTone(cur, next Tone, hasCur bool) Tone {
	if !hasCur {
		return next
	}
	if toneSeverityRank(next) > toneSeverityRank(cur) {
		return next
	}
	return cur
}

func clampScore(s int) int {
	if s < 0 {
		return 0
	}
	if s > 100 {
		return 100
	}
	return s
}
