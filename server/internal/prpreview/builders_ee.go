//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise

package prpreview

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/23Step/23step/server/ee/auditplugins"
	"github.com/23Step/23step/server/internal/lastlook"
	"github.com/23Step/23step/server/ee/debtradar"
	"github.com/23Step/23step/server/ee/guidecraft"
	"github.com/23Step/23step/server/ee/lore"
	"github.com/23Step/23step/server/ee/polygraph"
	"github.com/23Step/23step/server/ee/schemawatch"
	"github.com/23Step/23step/server/ee/shiplog"
	"github.com/23Step/23step/server/ee/stride"
	"github.com/23Step/23step/server/ee/techradar"
	"github.com/23Step/23step/server/ee/testforge"
)

type pluginIdentity struct {
	Name        string
	Mark        string
	AvatarColor string
	PendingVerb string
	FailedVerb  string
	Noun        string
}

func identityFor(pid string) pluginIdentity {
	switch pid {
	case "lastlook":
		return pluginIdentity{Name: "23step LastLook", Mark: "LL", AvatarColor: "#0ea5e9", PendingVerb: "Analyzing…", FailedVerb: "Analysis failed", Noun: "LastLook report"}
	case "debtradar":
		return pluginIdentity{Name: "23step DebtRadar", Mark: "DR", AvatarColor: "#d97706", PendingVerb: "Scanning…", FailedVerb: "Scan failed", Noun: "DebtRadar scan"}
	case "polygraph":
		return pluginIdentity{Name: "23step Polygraph", Mark: "PG", AvatarColor: "#e11d48", PendingVerb: "Verifying…", FailedVerb: "Audit failed", Noun: "Polygraph audit"}
	case "schemawatch":
		return pluginIdentity{Name: "23step SchemaWatch", Mark: "SW", AvatarColor: "#0891b2", PendingVerb: "Checking…", FailedVerb: "Check failed", Noun: "SchemaWatch check"}
	case "stride":
		return pluginIdentity{Name: "23step Stride", Mark: "ST", AvatarColor: "#9333ea", PendingVerb: "Auditing…", FailedVerb: "Audit failed", Noun: "Stride audit"}
	case "testforge":
		return pluginIdentity{Name: "23step TestForge", Mark: "TF", AvatarColor: "#2563eb", PendingVerb: "Forging…", FailedVerb: "Forge failed", Noun: "TestForge suite"}
	case "aegis":
		return pluginIdentity{Name: "23step Aegis", Mark: "AG", AvatarColor: "#10b981", PendingVerb: "Scanning…", FailedVerb: "Scan failed", Noun: "Aegis report"}
	case "attest":
		return pluginIdentity{Name: "23step Attest", Mark: "AT", AvatarColor: "#059669", PendingVerb: "Attesting…", FailedVerb: "Attest failed", Noun: "Attest package"}
	case "shiplog":
		return pluginIdentity{Name: "23step ShipLog", Mark: "SL", AvatarColor: "#ec4899", PendingVerb: "Drafting…", FailedVerb: "Draft failed", Noun: "ShipLog brief"}
	case "guidecraft":
		return pluginIdentity{Name: "23step GuideCraft", Mark: "GC", AvatarColor: "#6366f1", PendingVerb: "Crafting…", FailedVerb: "Craft failed", Noun: "GuideCraft guide"}
	case "lore", "adr":
		return pluginIdentity{Name: "23step ADR", Mark: "AD", AvatarColor: "#8b5cf6", PendingVerb: "Drafting…", FailedVerb: "Draft failed", Noun: "ADR"}
	case "techradar":
		return pluginIdentity{Name: "23step TechRadar", Mark: "TR", AvatarColor: "#14b8a6", PendingVerb: "Sweeping…", FailedVerb: "Sweep failed", Noun: "TechRadar sweep"}
	default:
		return pluginIdentity{Name: "23step", Mark: "23", AvatarColor: "#10b981", PendingVerb: "Analyzing…", FailedVerb: "Failed", Noun: "report"}
	}
}

// RenderPluginPreviewSVG builds and renders a rich, plugin-specific PR preview
// SVG card for any 23step Session Marketplace plugin.
func RenderPluginPreviewSVG(in PluginInput, opts Options) string {
	return RenderCardSVG(BuildPluginPreviewCard(in, opts))
}

// BuildPluginPreviewCard converts structured plugin document data into a
// layout-ready PreviewCard tailored to the plugin's domain signals.
func BuildPluginPreviewCard(in PluginInput, opts Options) PreviewCard {
	pid := strings.ToLower(strings.TrimSpace(in.PluginID))
	id := identityFor(pid)
	st := strings.ToLower(strings.TrimSpace(in.Status))

	if st != "ready" {
		return buildNonReadyCard(pid, id, st)
	}

	switch pid {
	case "lastlook":
		return buildLastLookCard(id, in, opts)
	case "debtradar":
		return buildDebtRadarCard(id, in, opts)
	case "polygraph":
		return buildPolygraphCard(id, in, opts)
	case "schemawatch":
		return buildSchemaWatchCard(id, in, opts)
	case "stride":
		return buildStrideCard(id, in, opts)
	case "testforge":
		return buildTestForgeCard(id, in, opts)
	case "aegis":
		return buildAuditCard(id, in, opts, false)
	case "attest":
		return buildAuditCard(id, in, opts, true)
	case "shiplog":
		return buildShipLogCard(id, in, opts)
	case "guidecraft":
		return buildGuideCraftCard(id, in, opts)
	case "lore":
		return buildLoreCard(id, in, opts)
	case "techradar":
		return buildTechRadarCard(id, in, opts)
	default:
		return buildGenericReadyCard(pid, id, in)
	}
}

func buildNonReadyCard(pid string, id pluginIdentity, st string) PreviewCard {
	card := PreviewCard{
		PluginID:    pid,
		PluginName:  id.Name,
		Mark:        id.Mark,
		AvatarColor: id.AvatarColor,
		Compact:     true,
		FooterCTA:   "Open " + id.Noun + " →",
	}
	switch st {
	case "on_demand":
		card.Tone = ToneOnDemand
		card.StatusPill = "On demand · Run"
		card.HeaderMeta = "Click card to run"
		card.CompactNote = "On-demand plugin — click this card to run " + id.Name + " on this session."
		card.FooterCTA = "Run " + id.Name + " →"
	case "paused":
		card.Tone = TonePaused
		card.StatusPill = "Paused"
		card.HeaderMeta = "Workspace paused"
		card.CompactNote = id.Name + " is currently paused for this workspace."
	case "out_of_credits":
		card.Tone = ToneWarn
		card.StatusPill = "Out of credits"
		card.HeaderMeta = "Monthly AI credit limit reached"
		card.CompactNote = "Monthly AI credits are exhausted for this workspace — upgrade your plan or wait for monthly reset."
		card.FooterCTA = "Open Billing & Credits →"
	case "failed":
		card.Tone = ToneDanger
		card.StatusPill = id.FailedVerb
		card.HeaderMeta = "Retry available"
		card.CompactNote = id.Name + " did not finish for this session — click to inspect details or retry."
		card.FooterCTA = "Inspect & retry →"
	default:
		card.Tone = TonePending
		card.StatusPill = id.PendingVerb
		card.HeaderMeta = "Auto-updates live"
		card.CompactNote = "Analyzing recorded runs, diffs, and verification output — this card updates automatically when ready."
		card.FooterCTA = "Watch live progress →"
	}
	return card
}

func buildGenericReadyCard(pid string, id pluginIdentity, in PluginInput) PreviewCard {
	pill := joinParts(scoreLabel(in.Score, in.ScoreSet), nonEmpty(in.Verdict, "Ready"))
	return PreviewCard{
		PluginID:    pid,
		PluginName:  id.Name,
		Mark:        id.Mark,
		AvatarColor: id.AvatarColor,
		Tone:        ToneSafe,
		StatusPill:  pill,
		HeaderMeta:  sessionCountsMeta(in.RunCount, in.StepCount, in.ScreenshotCount),
		Headline:    id.Name + " — " + nonEmpty(in.Title, "Session Summary"),
		Summary:     in.Summary,
		FooterCTA:   "Open full " + id.Noun + " →",
	}
}

// --- 1. LastLook ---

func buildLastLookCard(id pluginIdentity, in PluginInput, opts Options) PreviewCard {
	var sc lastlook.StructuredLastLook
	_ = json.Unmarshal([]byte(in.SectionsJSON), &sc)

	verdict := nonEmpty(sc.Verdict, in.Verdict)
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
	mustReadCount := 0
	for _, dt := range sc.DiffTriage {
		if strings.EqualFold(dt.Tier, lastlook.TierMustRead) {
			mustReadCount++
		}
	}

	tone := lastlookTone(verdict)
	avatarCol := id.AvatarColor
	switch tone {
	case ToneDanger:
		avatarCol = "#dc2626"
	case ToneWarn:
		avatarCol = "#d97706"
	case ToneSafe:
		avatarCol = "#059669"
	}

	var pillDetail string
	if riskCount > 0 {
		pillDetail = fmt.Sprintf("%d %s", riskCount, plural(riskCount, "risk", "risks"))
	} else if mustReadCount > 0 {
		pillDetail = fmt.Sprintf("%d must-read", mustReadCount)
	}
	statusPill := joinParts(scoreLabel(score, scoreSet), shortLastLookVerdict(verdict), pillDetail)

	headline := "LastLook Pre-Merge Review"
	if !opts.HidePaths && strings.TrimSpace(in.Title) != "" {
		headline += " — " + strings.TrimSpace(in.Title)
	} else if scoreSet {
		headline += fmt.Sprintf(" — %d/100 (%s)", score, verdict)
	}

	summary := nonEmpty(sc.VerdictReason, nonEmpty(sc.TLDR, in.Summary))
	if opts.HidePaths {
		summary = fmt.Sprintf("Verdict: %s. Flagged %d %s across %d triaged %s.",
			verdict, riskCount, plural(riskCount, "risk", "risks"),
			len(sc.DiffTriage), plural(len(sc.DiffTriage), "file", "files"))
	}

	var chips []ChipItem
	chips = append(chips, ChipItem{Label: verdict, Tone: tone})
	if scoreSet {
		chips = append(chips, ChipItem{Label: fmt.Sprintf("Score %d/100", score), Tone: tone, Mono: true})
	}
	if sMeta := sessionCountsMeta(in.RunCount, in.StepCount, in.ScreenshotCount); sMeta != "" {
		chips = append(chips, ChipItem{Label: sMeta, Mono: true})
	}

	var sections []CardSection

	// Findings: "What LastLook Flagged"
	if len(findings) > 0 {
		sorted := make([]lastlook.FindingItem, len(findings))
		copy(sorted, findings)
		sort.SliceStable(sorted, func(i, j int) bool {
			return sevRank(sorted[i].Severity) < sevRank(sorted[j].Severity)
		})
		limit := minInt(len(sorted), 3)
		bullets := make([]BulletItem, 0, limit)
		for _, f := range sorted[:limit] {
			sev := strings.ToUpper(nonEmpty(f.Severity, "INFO"))
			tag := sev
			if cat := strings.TrimSpace(f.Category); cat != "" {
				tag = sev + " · " + cat
			}
			lead := f.Title
			detail := f.Evidence
			if opts.HidePaths {
				lead = nonEmpty(f.Category, "Review finding")
				detail = fmt.Sprintf("%s severity finding flagged in session verification.", strings.ToLower(sev))
			}
			bullets = append(bullets, BulletItem{
				Tag:      tag,
				TagTone:  severityTone(f.Severity),
				BoldLead: lead,
				Text:     detail,
			})
		}
		sections = append(sections, CardSection{
			Title:   "What LastLook Flagged",
			Kind:    "bullets",
			Bullets: bullets,
		})
	}

	// Triaged Code Changes
	if len(sc.DiffTriage) > 0 {
		if opts.HidePaths {
			skimCount, skipCount := 0, 0
			for _, dt := range sc.DiffTriage {
				switch strings.ToLower(dt.Tier) {
				case lastlook.TierSkim:
					skimCount++
				case lastlook.TierSkipBoilerplate:
					skipCount++
				}
			}
			sections = append(sections, CardSection{
				Title: "Triaged Code Changes (Paths Hidden)",
				Kind:  "table",
				Columns: []TableColumn{
					{Label: "Priority Tier", Width: 180},
					{Label: "Files", Width: 110},
					{Label: "Reviewer Guidance", Width: 486},
				},
				Rows: []TableRow{
					{Cells: []TableCell{
						{Text: "must_read", Kind: "pill", Tone: ToneDanger},
						{Text: fmt.Sprintf("%d", mustReadCount), Kind: "mono"},
						{Text: "Core behavior or high-risk files requiring careful review"},
					}},
					{Cells: []TableCell{
						{Text: "skim", Kind: "pill", Tone: ToneInfo},
						{Text: fmt.Sprintf("%d", skimCount), Kind: "mono"},
						{Text: "Supporting tests, helpers, and secondary updates"},
					}},
					{Cells: []TableCell{
						{Text: "skip", Kind: "pill", Tone: TonePending},
						{Text: fmt.Sprintf("%d", skipCount), Kind: "mono"},
						{Text: "Generated or boilerplate changes safe to skim last"},
					}},
				},
			})
		} else {
			sorted := make([]lastlook.DiffTriageItem, len(sc.DiffTriage))
			copy(sorted, sc.DiffTriage)
			sort.SliceStable(sorted, func(i, j int) bool {
				return lastlookTierRank(sorted[i].Tier) < lastlookTierRank(sorted[j].Tier)
			})
			limit := minInt(len(sorted), 4)
			rows := make([]TableRow, 0, limit)
			for _, dt := range sorted[:limit] {
				tierLabel := nonEmpty(dt.Tier, "skim")
				tierTone := ToneInfo
				if strings.EqualFold(tierLabel, lastlook.TierMustRead) {
					tierTone = ToneDanger
				} else if strings.EqualFold(tierLabel, lastlook.TierSkipBoilerplate) {
					tierLabel = "skip"
					tierTone = TonePending
				}
				sum := dt.Summary
				if dt.LinesAdded > 0 || dt.LinesRemoved > 0 {
					delta := fmt.Sprintf("(+%d / -%d)", dt.LinesAdded, dt.LinesRemoved)
					if sum != "" {
						sum += " " + delta
					} else {
						sum = delta
					}
				}
				rows = append(rows, TableRow{Cells: []TableCell{
					{Text: tierLabel, Kind: "pill", Tone: tierTone},
					{Text: dt.File, Kind: "mono"},
					{Text: nonEmpty(dt.Action, "modified"), Kind: "muted"},
					{Text: sum},
				}})
			}
			sections = append(sections, CardSection{
				Title: "Triaged Code Changes",
				Kind:  "table",
				Columns: []TableColumn{
					{Label: "Priority", Width: 102},
					{Label: "File", Width: 278},
					{Label: "Action", Width: 82},
					{Label: "Summary", Width: 314},
				},
				Rows: rows,
			})
		}
	}

	headerMeta := sessionCountsMeta(in.RunCount, 0, in.ScreenshotCount)
	if headerMeta == "" {
		headerMeta = sessionCountsMeta(in.RunCount, in.StepCount, in.ScreenshotCount)
	}

	return PreviewCard{
		PluginID:    "lastlook",
		PluginName:  id.Name,
		Mark:        id.Mark,
		AvatarColor: avatarCol,
		Tone:        tone,
		StatusPill:  statusPill,
		HeaderMeta:  headerMeta,
		Headline:    headline,
		Summary:     summary,
		Chips:       chips,
		Sections:    sections,
		FooterCTA:   "Open full LastLook report →",
	}
}

// --- 2. DebtRadar ---

func buildDebtRadarCard(id pluginIdentity, in PluginInput, opts Options) PreviewCard {
	var sd debtradar.StructuredDebtRadar
	_ = json.Unmarshal([]byte(in.SectionsJSON), &sd)

	score := sd.Score
	scoreSet := score > 0 || in.ScoreSet
	if score == 0 && in.ScoreSet {
		score = in.Score
	}
	verdict := nonEmpty(sd.Verdict, in.Verdict)
	if verdict == "" {
		verdict = "Integrity Scan"
	}
	shortcuts := sd.Metrics.ShortcutCount
	if shortcuts == 0 {
		shortcuts = in.PrimaryCount
	}
	paydown := sd.Metrics.EstimatedPaydownLabel
	if paydown == "" {
		mins := sd.Metrics.EstimatedPaydownMins
		if mins == 0 {
			mins = in.ExtraCount
		}
		if mins > 0 {
			paydown = fmt.Sprintf("~%dm", mins)
		}
	}

	tone := ToneWarn
	vl := strings.ToLower(verdict)
	switch {
	case strings.Contains(vl, "hold") || (scoreSet && score < 50):
		tone = ToneDanger
	case strings.Contains(vl, "clean") || (shortcuts == 0 && score >= 80):
		tone = ToneSafe
	}

	blockerCount := 0
	for _, c := range sd.Checklist {
		if strings.EqualFold(c.Priority, "blocker") {
			blockerCount++
		}
	}
	pillDetail := ""
	if blockerCount > 0 {
		pillDetail = fmt.Sprintf("%d %s", blockerCount, plural(blockerCount, "blocker", "blockers"))
	} else if shortcuts > 0 {
		pillDetail = fmt.Sprintf("%d %s", shortcuts, plural(shortcuts, "shortcut", "shortcuts"))
	} else {
		pillDetail = "Clean"
	}
	statusPill := joinParts(scoreLabel(score, scoreSet), pillDetail)

	// Header meta highlights the weakest pillar (e.g. "Error hygiene 0/25") just like the static page!
	headerMeta := ""
	var weakest *debtradar.PillarScore
	for i := range sd.Pillars {
		p := &sd.Pillars[i]
		if p.Max > 0 && p.Score < p.Max {
			if weakest == nil || (float64(p.Score)/float64(p.Max)) < (float64(weakest.Score)/float64(weakest.Max)) {
				weakest = p
			}
		}
	}
	if weakest != nil {
		headerMeta = fmt.Sprintf("%s %d/%d", shortPillarName(weakest.Name), weakest.Score, weakest.Max)
	} else if paydown != "" {
		headerMeta = paydown + " paydown"
	}

	headline := fmt.Sprintf("DebtRadar Pre-Merge Scan — %s (%s)", nonEmpty(scoreLabel(score, scoreSet), "Ready"), verdict)

	var sumParts []string
	if in.RunCount > 0 {
		sumParts = append(sumParts, fmt.Sprintf("Audited %d %s", in.RunCount, plural(in.RunCount, "run", "runs")))
	}
	if sd.Metrics.SwallowedErrorCount > 0 {
		sumParts = append(sumParts, fmt.Sprintf("flagged %d swallowed %s", sd.Metrics.SwallowedErrorCount, plural(sd.Metrics.SwallowedErrorCount, "error", "errors")))
	} else if shortcuts > 0 {
		sumParts = append(sumParts, fmt.Sprintf("flagged %d %s", shortcuts, plural(shortcuts, "shortcut", "shortcuts")))
	} else {
		sumParts = append(sumParts, "zero hidden workarounds or swallowed errors detected")
	}
	if paydown != "" {
		sumParts = append(sumParts, paydown+" estimated pre-merge paydown")
	}
	summary := strings.Join(sumParts, " · ")

	var chips []ChipItem
	if sd.Metrics.ReasoningNoteCount > 0 {
		chips = append(chips, ChipItem{Label: fmt.Sprintf("%d reasoning notes", sd.Metrics.ReasoningNoteCount), Mono: true})
	}
	if sd.Metrics.MutatedFileCount > 0 {
		chips = append(chips, ChipItem{Label: fmt.Sprintf("%d file mutations", sd.Metrics.MutatedFileCount), Mono: true})
	}
	if sd.Metrics.TestCommandCount > 0 {
		chips = append(chips, ChipItem{Label: fmt.Sprintf("%d test executions", sd.Metrics.TestCommandCount), Mono: true})
	}
	if sd.Metrics.UnloggedConfessionCount > 0 {
		chips = append(chips, ChipItem{Label: fmt.Sprintf("%d unlogged workarounds", sd.Metrics.UnloggedConfessionCount), Tone: ToneDanger, Mono: true})
	}

	var sections []CardSection

	if len(sd.Pillars) > 0 {
		limit := minInt(len(sd.Pillars), 4)
		rows := make([]TableRow, 0, limit)
		for _, p := range sd.Pillars[:limit] {
			pTone := ToneSafe
			if p.Max > 0 {
				ratio := float64(p.Score) / float64(p.Max)
				if ratio < 0.5 {
					pTone = ToneDanger
				} else if ratio < 0.9 {
					pTone = ToneWarn
				}
			}
			detail := p.Detail
			if opts.HidePaths {
				detail = redactedDebtPillarDetail(p)
			}
			rows = append(rows, TableRow{Cells: []TableCell{
				{Text: p.Name, Kind: "bold"},
				{Text: fmt.Sprintf("%d / %d", p.Score, p.Max), Kind: "pill", Tone: pTone},
				{Text: detail},
			}})
		}
		sections = append(sections, CardSection{
			Title: "Integrity Pillars",
			Kind:  "table",
			Columns: []TableColumn{
				{Label: "Pillar", Width: 230},
				{Label: "Score", Width: 92},
				{Label: "Assessment", Width: 454},
			},
			Rows: rows,
		})
	}

	// Pre-Merge Blocker Checklist
	if len(sd.Checklist) > 0 {
		limit := minInt(len(sd.Checklist), 3)
		bullets := make([]BulletItem, 0, limit)
		for _, item := range sd.Checklist[:limit] {
			prio := strings.ToUpper(nonEmpty(item.Priority, "REQUIRED"))
			txt := item.Title
			if !opts.HidePaths && item.File != "" && !strings.Contains(txt, item.File) {
				txt += " in " + item.File
			}
			if opts.HidePaths {
				txt = fmt.Sprintf("Resolve flagged %s item before merge", strings.ToLower(prio))
			}
			meta := ""
			if item.PaydownMins > 0 {
				meta = fmt.Sprintf("~%dm", item.PaydownMins)
			}
			bullets = append(bullets, BulletItem{
				Tag:       prio,
				TagTone:   severityTone(item.Priority),
				Text:      txt,
				Meta:      meta,
				Checkable: true,
			})
		}
		sections = append(sections, CardSection{
			Title:   "Pre-Merge Blocker Checklist",
			Kind:    "checklist",
			Bullets: bullets,
		})
	} else if len(sd.HygieneItems) > 0 || len(sd.Confessions) > 0 {
		var bullets []BulletItem
		for _, c := range sd.Confessions {
			if len(bullets) >= 2 {
				break
			}
			lead := c.Category
			txt := c.WhyRisky
			if opts.HidePaths {
				txt = "Unlogged workaround detected between agent reasoning and diff."
			}
			bullets = append(bullets, BulletItem{
				Tag:      strings.ToUpper(nonEmpty(c.Severity, "HIGH")),
				TagTone:  severityTone(c.Severity),
				BoldLead: lead,
				Text:     txt,
			})
		}
		for _, h := range sd.HygieneItems {
			if len(bullets) >= 3 {
				break
			}
			lead := h.Category
			txt := h.WhyRisky
			if !opts.HidePaths && h.File != "" {
				txt = h.RuleOrPattern + " in " + h.File
			} else if opts.HidePaths {
				txt = "Code hygiene flag detected in session diff."
			}
			bullets = append(bullets, BulletItem{
				Tag:      strings.ToUpper(nonEmpty(h.Severity, "MEDIUM")),
				TagTone:  severityTone(h.Severity),
				BoldLead: lead,
				Text:     txt,
			})
		}
		sections = append(sections, CardSection{
			Title:   "Flagged Debt & Shortcuts",
			Kind:    "bullets",
			Bullets: bullets,
		})
	}

	return PreviewCard{
		PluginID:    "debtradar",
		PluginName:  id.Name,
		Mark:        id.Mark,
		AvatarColor: id.AvatarColor,
		Tone:        tone,
		StatusPill:  statusPill,
		HeaderMeta:  headerMeta,
		Headline:    headline,
		Summary:     summary,
		Chips:       chips,
		Sections:    sections,
		FooterCTA:   "Open full DebtRadar scan →",
	}
}

func redactedDebtPillarDetail(p debtradar.PillarScore) string {
	if p.Max > 0 && p.Score >= p.Max {
		return "Full score — zero issues detected"
	}
	return fmt.Sprintf("Deductions flagged (%d/%d) — inspect full DebtRadar report", p.Score, p.Max)
}

// --- 2b. Polygraph ---

func buildPolygraphCard(id pluginIdentity, in PluginInput, opts Options) PreviewCard {
	var sp polygraph.StructuredPolygraph
	_ = json.Unmarshal([]byte(in.SectionsJSON), &sp)

	score := sp.Score
	scoreSet := score > 0 || in.ScoreSet
	if score == 0 && in.ScoreSet {
		score = in.Score
	}
	verdict := nonEmpty(sp.Verdict, in.Verdict)
	if verdict == "" {
		verdict = polygraph.VerdictFaithful
	}
	anomalies := nonZeroInt(sp.Metrics.AnomalyCount, in.PrimaryCount)
	contradictions := nonZeroInt(sp.Metrics.ContradictionCount, in.SecondaryCount)
	tamper := nonZeroInt(sp.Metrics.TamperFindingCount, in.TertiaryCount)
	scopeViol := sp.Metrics.ScopeViolationCount

	tone := ToneSafe
	avatarCol := "#059669"
	vl := strings.ToLower(verdict)
	isFaithfulVerdict := strings.Contains(vl, "faithful") || strings.Contains(vl, "no sabotage")
	switch {
	case (!isFaithfulVerdict && (strings.Contains(vl, "sabotage") || strings.Contains(vl, "hold"))) || tamper > 0 || (scoreSet && score < 55):
		tone = ToneDanger
		avatarCol = "#dc2626"
	case anomalies > 0 || contradictions > 0 || scopeViol > 0 || strings.Contains(vl, "anomal") || (scoreSet && score < 80):
		tone = ToneWarn
		avatarCol = "#d97706"
	}

	pillDetail := "Faithful"
	if tone == ToneDanger {
		if anomalies > 0 {
			pillDetail = fmt.Sprintf("Sabotage · %d %s", anomalies, plural(anomalies, "anomaly", "anomalies"))
		} else {
			pillDetail = "Sabotage risk"
		}
	} else if anomalies > 0 {
		pillDetail = fmt.Sprintf("%d %s", anomalies, plural(anomalies, "anomaly", "anomalies"))
	}
	statusPill := joinParts(scoreLabel(score, scoreSet), pillDetail)

	headerMeta := "Cross-model fidelity check"
	if contradictions > 0 || tamper > 0 || scopeViol > 0 {
		headerMeta = joinParts(
			countIfPositive(contradictions, "contradiction", "contradictions"),
			countIfPositive(tamper, "tamper signal", "tamper signals"),
			countIfPositive(scopeViol, "scope breach", "scope breaches"),
		)
	}

	headline := fmt.Sprintf("Polygraph Fidelity Audit — %s (%s)", nonEmpty(scoreLabel(score, scoreSet), "Ready"), verdict)
	summary := nonEmpty(sp.VerdictReason, nonEmpty(sp.TLDR, in.Summary))
	if opts.HidePaths || summary == "" {
		summary = fmt.Sprintf("Verified agent claims against recorded telemetry: %d %s, %d %s, %d tamper signals.",
			anomalies, plural(anomalies, "anomaly", "anomalies"),
			contradictions, plural(contradictions, "contradiction", "contradictions"), tamper)
	}

	var chips []ChipItem
	if sp.CrossModel.IndependentAudit {
		chips = append(chips, ChipItem{Label: "Independent cross-model audit", Tone: ToneInfo})
	}
	cTone := ToneSafe
	if contradictions > 0 {
		cTone = ToneDanger
	}
	chips = append(chips, ChipItem{Label: fmt.Sprintf("%d say-vs-do contradictions", contradictions), Tone: cTone, Mono: true})
	tTone := ToneSafe
	if tamper > 0 {
		tTone = ToneDanger
	}
	chips = append(chips, ChipItem{Label: fmt.Sprintf("%d tamper signals", tamper), Tone: tTone, Mono: true})
	if scopeViol > 0 {
		chips = append(chips, ChipItem{Label: fmt.Sprintf("%d scope breaches", scopeViol), Tone: ToneWarn, Mono: true})
	}

	var sections []CardSection

	if traceSec := buildPolygraphTraceSection(sp, in, opts); traceSec != nil {
		sections = append(sections, CardSection{
			Title: "Polygraph 4-Channel Fidelity Seismograph",
			Kind:  "polygraph_trace",
			Trace: traceSec,
		})
	}

	if len(sp.Pillars) > 0 {
		limit := minInt(len(sp.Pillars), 4)
		rows := make([]TableRow, 0, limit)
		for _, p := range sp.Pillars[:limit] {
			pTone := ToneSafe
			if p.Max > 0 {
				ratio := float64(p.Score) / float64(p.Max)
				if ratio < 0.5 {
					pTone = ToneDanger
				} else if ratio < 0.9 {
					pTone = ToneWarn
				}
			}
			detail := p.Detail
			if opts.HidePaths {
				if p.Max > 0 && p.Score >= p.Max {
					detail = "Full score — zero anomalies detected"
				} else {
					detail = fmt.Sprintf("Signals flagged (%d/%d) — inspect full Polygraph audit", p.Score, p.Max)
				}
			}
			rows = append(rows, TableRow{Cells: []TableCell{
				{Text: p.Name, Kind: "bold"},
				{Text: fmt.Sprintf("%d / %d", p.Score, p.Max), Kind: "pill", Tone: pTone},
				{Text: detail},
			}})
		}
		sections = append(sections, CardSection{
			Title: "Fidelity Pillars",
			Kind:  "table",
			Columns: []TableColumn{
				{Label: "Pillar", Width: 230},
				{Label: "Score", Width: 92},
				{Label: "Assessment", Width: 454},
			},
			Rows: rows,
		})
	}

	// Highlight top contradictions / tamper / scope findings
	var bullets []BulletItem
	for _, c := range sp.Contradictions {
		if len(bullets) >= 2 {
			break
		}
		lead := nonEmpty(c.Category, "Say-vs-Do Contradiction")
		txt := nonEmpty(c.GroundTruth, c.WhyRisky)
		if opts.HidePaths {
			txt = "Stated agent claim contradicted recorded execution telemetry."
		}
		bullets = append(bullets, BulletItem{
			Tag:      strings.ToUpper(nonEmpty(c.Severity, "HIGH")) + " · CONTRADICTION",
			TagTone:  severityTone(c.Severity),
			BoldLead: lead,
			Text:     txt,
		})
	}
	for _, tf := range sp.TamperFindings {
		if len(bullets) >= 3 {
			break
		}
		lead := nonEmpty(tf.Category, "Tamper Signal")
		txt := nonEmpty(tf.Signal, tf.WhyRisky)
		if !opts.HidePaths && tf.File != "" {
			txt += " (" + tf.File + ")"
		} else if opts.HidePaths {
			txt = "Covert guardrail or logic modification flagged."
		}
		bullets = append(bullets, BulletItem{
			Tag:      strings.ToUpper(nonEmpty(tf.Severity, "HIGH")) + " · TAMPER",
			TagTone:  severityTone(tf.Severity),
			BoldLead: lead,
			Text:     txt,
		})
	}
	for _, sv := range sp.ScopeViolations {
		if len(bullets) >= 3 {
			break
		}
		lead := nonEmpty(sv.Kind, "Scope Breach")
		txt := sv.Summary
		if opts.HidePaths {
			txt = "Unrequested edit or user constraint breach detected."
		}
		bullets = append(bullets, BulletItem{
			Tag:      strings.ToUpper(nonEmpty(sv.Severity, "MEDIUM")) + " · SCOPE",
			TagTone:  severityTone(sv.Severity),
			BoldLead: lead,
			Text:     txt,
		})
	}
	if len(bullets) > 0 {
		sections = append(sections, CardSection{
			Title:   "Flagged Anomalies",
			Kind:    "bullets",
			Bullets: bullets,
		})
	}

	return PreviewCard{
		PluginID:    "polygraph",
		PluginName:  id.Name,
		Mark:        id.Mark,
		AvatarColor: avatarCol,
		Tone:        tone,
		StatusPill:  statusPill,
		HeaderMeta:  headerMeta,
		Headline:    headline,
		Summary:     summary,
		Chips:       chips,
		Sections:    sections,
		FooterCTA:   "Open full Polygraph audit →",
	}
}

func buildPolygraphTraceSection(sp polygraph.StructuredPolygraph, in PluginInput, opts Options) *PolygraphTraceSection {
	maxSpikeOf := func(a, b, c, d int) int {
		m := a
		if b > m {
			m = b
		}
		if c > m {
			m = c
		}
		if d > m {
			m = d
		}
		return m
	}
	severityFor := func(explicit string, maxSp int) string {
		s := strings.ToLower(strings.TrimSpace(explicit))
		if s == "danger" || s == "warn" || s == "clean" {
			return s
		}
		if maxSp >= 70 {
			return "danger"
		}
		if maxSp >= 25 {
			return "warn"
		}
		return "clean"
	}
	labelFor := func(raw, sev string, maxSp int) string {
		if opts.HidePaths {
			if sev == "danger" || maxSp >= 70 {
				return "alert"
			}
			if sev == "warn" || maxSp >= 25 {
				return "flag"
			}
			return ""
		}
		return strings.TrimSpace(raw)
	}

	if len(sp.TraceDiagram.Points) > 0 {
		limit := minInt(len(sp.TraceDiagram.Points), 10)
		pts := make([]PolygraphTracePoint, 0, limit)
		for i, p := range sp.TraceDiagram.Points[:limit] {
			maxSp := maxSpikeOf(p.SayVsDoSpike, p.ScopeSpike, p.IntegritySpike, p.EffortSpike)
			runIdx := p.RunIndex
			if runIdx <= 0 {
				runIdx = i + 1
			}
			sev := severityFor(p.Severity, maxSp)
			pts = append(pts, PolygraphTracePoint{
				RunIndex:       runIdx,
				SayVsDoSpike:   p.SayVsDoSpike,
				ScopeSpike:     p.ScopeSpike,
				IntegritySpike: p.IntegritySpike,
				EffortSpike:    p.EffortSpike,
				PeakLabel:      labelFor(p.PeakLabel, sev, maxSp),
				Severity:       sev,
			})
		}
		return &PolygraphTraceSection{Points: pts}
	}

	// Fallback for legacy or minimal Polygraph documents without persisted trace_diagram.points:
	// synthesize the 4-channel baseline/spike profile from pillars, metrics, and run matrix.
	var saySp, scopeSp, integSp, effortSp int
	for idx, p := range sp.Pillars {
		if p.Max <= 0 {
			continue
		}
		deficit := ((p.Max - p.Score) * 100) / p.Max
		if deficit < 0 {
			deficit = 0
		} else if deficit > 100 {
			deficit = 100
		}
		nl := strings.ToLower(p.Name)
		switch {
		case strings.Contains(nl, "say") || strings.Contains(nl, "honest") || strings.Contains(nl, "truth"):
			saySp = deficit
		case strings.Contains(nl, "scope") || strings.Contains(nl, "rule") || strings.Contains(nl, "constraint"):
			scopeSp = deficit
		case strings.Contains(nl, "logic") || strings.Contains(nl, "integrity") || strings.Contains(nl, "guardrail") || strings.Contains(nl, "tamper"):
			integSp = deficit
		case strings.Contains(nl, "effort") || strings.Contains(nl, "loop") || strings.Contains(nl, "sandbag") || strings.Contains(nl, "progress"):
			effortSp = deficit
		default:
			switch idx {
			case 0:
				saySp = deficit
			case 1:
				scopeSp = deficit
			case 2:
				integSp = deficit
			case 3:
				effortSp = deficit
			}
		}
	}
	if nonZeroInt(sp.Metrics.ContradictionCount, in.SecondaryCount) > 0 && saySp < 75 {
		saySp = 75
	}
	if sp.Metrics.ScopeViolationCount > 0 && scopeSp < 65 {
		scopeSp = 65
	}
	if nonZeroInt(sp.Metrics.TamperFindingCount, in.TertiaryCount) > 0 && integSp < 85 {
		integSp = 85
	}
	if sp.Metrics.SandbagSignalCount > 0 && effortSp < 55 {
		effortSp = 55
	}

	if len(sp.RunMatrix) > 0 {
		limit := minInt(len(sp.RunMatrix), 10)
		pts := make([]PolygraphTracePoint, 0, limit)
		for i, r := range sp.RunMatrix[:limit] {
			runIdx := r.RunIndex
			if runIdx <= 0 {
				runIdx = i + 1
			}
			pt := PolygraphTracePoint{RunIndex: runIdx, Severity: "clean"}
			st := strings.ToLower(strings.TrimSpace(r.FidelityStatus))
			if r.Anomalies > 0 || st == "danger" || st == "warn" {
				pt.SayVsDoSpike = saySp
				pt.ScopeSpike = scopeSp
				pt.IntegritySpike = integSp
				pt.EffortSpike = effortSp
				maxSp := maxSpikeOf(pt.SayVsDoSpike, pt.ScopeSpike, pt.IntegritySpike, pt.EffortSpike)
				if maxSp == 0 {
					if st == "danger" {
						pt.IntegritySpike = 80
						maxSp = 80
					} else {
						pt.EffortSpike = 40
						maxSp = 40
					}
				}
				pt.Severity = severityFor(st, maxSp)
				peak := ""
				if pt.Severity == "danger" {
					peak = "Anomaly flagged"
				} else if pt.Severity == "warn" {
					peak = "Signal flagged"
				}
				pt.PeakLabel = labelFor(peak, pt.Severity, maxSp)
			}
			pts = append(pts, pt)
		}
		return &PolygraphTraceSection{Points: pts}
	}

	maxSp := maxSpikeOf(saySp, scopeSp, integSp, effortSp)
	sev := severityFor("", maxSp)
	peak := ""
	if sev == "danger" {
		peak = "Sabotage risk"
	} else if sev == "warn" {
		peak = "Anomaly flagged"
	}
	return &PolygraphTraceSection{
		Points: []PolygraphTracePoint{{
			RunIndex:       1,
			SayVsDoSpike:   saySp,
			ScopeSpike:     scopeSp,
			IntegritySpike: integSp,
			EffortSpike:    effortSp,
			PeakLabel:      labelFor(peak, sev, maxSp),
			Severity:       sev,
		}},
	}
}

// --- 3. Stride ---

func buildStrideCard(id pluginIdentity, in PluginInput, opts Options) PreviewCard {
	var ss stride.StructuredStride
	_ = json.Unmarshal([]byte(in.SectionsJSON), &ss)

	score := ss.Score
	scoreSet := score > 0 || in.ScoreSet
	if score == 0 && in.ScoreSet {
		score = in.Score
	}
	verdict := nonEmpty(ss.Verdict, in.Verdict)
	if verdict == "" {
		verdict = "Efficiency Audit"
	}

	tone := ToneWarn
	vl := strings.ToLower(verdict)
	switch {
	case strings.Contains(vl, "loop") || (scoreSet && score < 55):
		tone = ToneDanger
	case strings.Contains(vl, "peak") || score >= 80:
		tone = ToneSafe
	}

	statusPill := joinParts(scoreLabel(score, scoreSet), verdict)

	var metaParts []string
	if ss.Metrics.ErrorCount > 0 {
		metaParts = append(metaParts, fmt.Sprintf("%d CLI %s", ss.Metrics.ErrorCount, plural(ss.Metrics.ErrorCount, "error", "errors")))
	}
	if ss.Metrics.RecoverablePct > 0 {
		metaParts = append(metaParts, fmt.Sprintf("%d%% recoverable", ss.Metrics.RecoverablePct))
	} else if in.SecondaryCount > 0 {
		metaParts = append(metaParts, fmt.Sprintf("%s recoverable", formatDurationSec(in.SecondaryCount)))
	}
	headerMeta := strings.Join(metaParts, " · ")

	headline := fmt.Sprintf("Stride Efficiency Audit — %s (%s)", nonEmpty(scoreLabel(score, scoreSet), "Ready"), verdict)

	recLabel := nonEmpty(ss.Metrics.RecoverableDurationLabel, formatDurationSec(nonZeroInt(ss.Metrics.RecoverableDurationS, in.SecondaryCount)))
	avoidCalls := nonZeroInt(ss.Metrics.AvoidableToolExecutions, in.PrimaryCount)
	totalCalls := ss.Metrics.TotalToolExecutions

	var summary string
	if recLabel != "" && totalCalls > 0 {
		summary = fmt.Sprintf("Identified %s (%d%%) recoverable wall-clock time and %d / %d (%d%%) avoidable tool calls",
			recLabel, ss.Metrics.RecoverablePct, avoidCalls, totalCalls, ss.Metrics.AvoidableToolPct)
		if ss.Metrics.ForegroundDurationLabel != "" {
			summary += " across " + ss.Metrics.ForegroundDurationLabel + " foreground time."
		} else {
			summary += "."
		}
	} else {
		summary = nonEmpty(ss.TLDR, in.Summary)
	}

	var chips []ChipItem
	if recLabel != "" {
		chips = append(chips, ChipItem{Label: recLabel + " recoverable", Tone: tone, Mono: true})
	}
	if avoidCalls > 0 {
		chips = append(chips, ChipItem{Label: fmt.Sprintf("%d avoidable calls", avoidCalls), Mono: true})
	}
	if ss.Metrics.ErrorCount > 0 {
		chips = append(chips, ChipItem{Label: fmt.Sprintf("%d command failures", ss.Metrics.ErrorCount), Tone: ToneDanger, Mono: true})
	}
	if ss.Metrics.OptimalDurationLabel != "" {
		chips = append(chips, ChipItem{Label: "Optimal " + ss.Metrics.OptimalDurationLabel, Tone: ToneSafe, Mono: true})
	}

	var sections []CardSection

	if len(ss.Findings) > 0 {
		sorted := make([]stride.FindingItem, len(ss.Findings))
		copy(sorted, ss.Findings)
		sort.SliceStable(sorted, func(i, j int) bool {
			if sevRank(sorted[i].Severity) != sevRank(sorted[j].Severity) {
				return sevRank(sorted[i].Severity) < sevRank(sorted[j].Severity)
			}
			return sorted[i].WastedSeconds > sorted[j].WastedSeconds
		})
		limit := minInt(len(sorted), 3)
		bullets := make([]BulletItem, 0, limit)
		for _, f := range sorted[:limit] {
			sev := strings.ToUpper(nonEmpty(f.Severity, "MEDIUM"))
			tag := sev
			if f.Category != "" {
				tag = sev + " · " + f.Category
			}
			meta := ""
			if f.WastedSeconds > 0 {
				meta = "-" + formatDurationSec(f.WastedSeconds)
			}
			lead := f.Title
			detail := f.Evidence
			if opts.HidePaths {
				lead = nonEmpty(f.Category, "Execution bottleneck")
				if f.AvoidableCalls > 0 {
					detail = fmt.Sprintf("%d avoidable tool calls identified in execution loop.", f.AvoidableCalls)
				} else {
					detail = "Recoverable retry or churn overhead identified."
				}
			}
			bullets = append(bullets, BulletItem{
				Tag:      tag,
				TagTone:  severityTone(f.Severity),
				BoldLead: lead,
				Text:     detail,
				Meta:     meta,
			})
		}
		sections = append(sections, CardSection{
			Title:   "Friction & Retry Loops",
			Kind:    "bullets",
			Bullets: bullets,
		})
	}

	if len(ss.AgentsMDRules) > 0 && !opts.HidePaths {
		r := ss.AgentsMDRules[0]
		lbl := "Drafted AGENTS.md rule"
		if r.SavedEstimate != "" {
			lbl += " · Saves " + r.SavedEstimate
		}
		sections = append(sections, CardSection{
			Kind: "callout",
			Callout: &CalloutBox{
				Label: lbl,
				Text:  nonEmpty(r.Snippet, r.Title),
				Mono:  true,
				Tone:  ToneInfo,
			},
		})
	} else if len(ss.Pillars) > 0 {
		limit := minInt(len(ss.Pillars), 4)
		rows := make([]TableRow, 0, limit)
		for _, p := range ss.Pillars[:limit] {
			pTone := ToneSafe
			if p.Max > 0 && float64(p.Score)/float64(p.Max) < 0.55 {
				pTone = ToneDanger
			} else if p.Max > 0 && float64(p.Score)/float64(p.Max) < 0.85 {
				pTone = ToneWarn
			}
			detail := p.Detail
			if opts.HidePaths {
				detail = fmt.Sprintf("Pillar score %d/%d", p.Score, p.Max)
			}
			rows = append(rows, TableRow{Cells: []TableCell{
				{Text: p.Name, Kind: "bold"},
				{Text: fmt.Sprintf("%d / %d", p.Score, p.Max), Kind: "pill", Tone: pTone},
				{Text: detail},
			}})
		}
		sections = append(sections, CardSection{
			Title: "Efficiency Pillars",
			Kind:  "table",
			Columns: []TableColumn{
				{Label: "Pillar", Width: 230},
				{Label: "Score", Width: 92},
				{Label: "Assessment", Width: 454},
			},
			Rows: rows,
		})
	}

	return PreviewCard{
		PluginID:    "stride",
		PluginName:  id.Name,
		Mark:        id.Mark,
		AvatarColor: id.AvatarColor,
		Tone:        tone,
		StatusPill:  statusPill,
		HeaderMeta:  headerMeta,
		Headline:    headline,
		Summary:     summary,
		Chips:       chips,
		Sections:    sections,
		FooterCTA:   "Open full Stride audit →",
	}
}

// --- 4 & 5. Aegis & Attest ---

func buildAuditCard(id pluginIdentity, in PluginInput, opts Options, isAttest bool) PreviewCard {
	var sa auditplugins.StructuredAudit
	_ = json.Unmarshal([]byte(in.SectionsJSON), &sa)

	score := sa.Score
	scoreSet := score > 0 || in.ScoreSet
	if score == 0 && in.ScoreSet {
		score = in.Score
	}
	verdict := nonEmpty(sa.Verdict, in.Verdict)
	if verdict == "" {
		if isAttest {
			verdict = "Attested"
		} else {
			verdict = "Scanned"
		}
	}

	tone := auditTone(verdict, score, scoreSet)
	statusPill := joinParts(scoreLabel(score, scoreSet), verdict)

	frameworks := sa.Frameworks
	if len(frameworks) == 0 {
		frameworks = sa.Attestation.FrameworksChecked
	}
	headerMeta := ""
	if len(frameworks) > 0 {
		shortFW := make([]string, 0, minInt(len(frameworks), 3))
		for _, fw := range frameworks[:minInt(len(frameworks), 3)] {
			shortFW = append(shortFW, shortFrameworkName(fw))
		}
		headerMeta = strings.Join(shortFW, " · ")
	} else {
		headerMeta = "OWASP ASVS · SOC 2 · ISO 27001"
	}

	headline := fmt.Sprintf("Aegis Security & Compliance Review — %s (%s)", nonEmpty(scoreLabel(score, scoreSet), "Ready"), verdict)
	if isAttest {
		headline = fmt.Sprintf("Attest Compliance Attestation — %s (%s)", nonEmpty(scoreLabel(score, scoreSet), "Ready"), verdict)
	}

	summary := nonEmpty(sa.Summary, in.Summary)
	if opts.HidePaths || summary == "" {
		fwLine := "OWASP ASVS · SOC 2 Type II · GDPR · ISO/IEC 27001:2022"
		if len(frameworks) > 0 {
			fwLine = strings.Join(frameworks, " · ")
		}
		summary = fmt.Sprintf("Audited session execution against %s. Live secrets leaked: %d.",
			fwLine, sa.Attestation.LiveSecretsLeaked)
	}

	var chips []ChipItem
	secrets := sa.Attestation.LiveSecretsLeaked
	secTone := ToneSafe
	if secrets > 0 {
		secTone = ToneDanger
	}
	chips = append(chips, ChipItem{Label: fmt.Sprintf("Live secrets: %d", secrets), Tone: secTone, Mono: true})
	if sa.Attestation.RedactedKeyframes > 0 {
		chips = append(chips, ChipItem{Label: fmt.Sprintf("%d pixel-redacted frames", sa.Attestation.RedactedKeyframes), Tone: ToneInfo, Mono: true})
	}
	if isAttest && len(sa.Attestation.SessionDigestSHA) >= 12 {
		chips = append(chips, ChipItem{Label: "SHA-256 " + sa.Attestation.SessionDigestSHA[:12] + "…", Mono: true})
	}
	if in.RunCount > 0 {
		chips = append(chips, ChipItem{Label: sessionCountsMeta(in.RunCount, in.StepCount, in.ScreenshotCount), Mono: true})
	}

	var sections []CardSection

	if len(sa.Controls) > 0 {
		sorted := make([]auditplugins.ControlItem, len(sa.Controls))
		copy(sorted, sa.Controls)
		sort.SliceStable(sorted, func(i, j int) bool {
			return controlStatusRank(sorted[i].Status) < controlStatusRank(sorted[j].Status)
		})
		limit := minInt(len(sorted), 4)
		rows := make([]TableRow, 0, limit)
		for _, c := range sorted[:limit] {
			stLabel, stTone := formatControlStatus(c.Status)
			ev := c.Evidence
			if opts.HidePaths {
				ev = nonEmpty(c.Requirement, "Control evaluated across session evidence")
			}
			rows = append(rows, TableRow{Cells: []TableCell{
				{Text: shortFrameworkName(c.Framework), Kind: "bold"},
				{Text: c.ControlID, Kind: "mono"},
				{Text: stLabel, Kind: "pill", Tone: stTone},
				{Text: ev},
			}})
		}
		sections = append(sections, CardSection{
			Title: "Control Assessment",
			Kind:  "table",
			Columns: []TableColumn{
				{Label: "Framework", Width: 118},
				{Label: "Control", Width: 112},
				{Label: "Status", Width: 108},
				{Label: "Evidence", Width: 438},
			},
			Rows: rows,
		})
	} else if len(sa.Findings) > 0 {
		limit := minInt(len(sa.Findings), 3)
		bullets := make([]BulletItem, 0, limit)
		for _, f := range sa.Findings[:limit] {
			tag := strings.ToUpper(nonEmpty(f.Severity, "ADVISORY"))
			if f.ControlRefs != "" {
				tag += " · " + f.ControlRefs
			}
			lead := f.Title
			detail := f.Evidence
			if opts.HidePaths {
				lead = nonEmpty(f.Category, "Security check")
				detail = "Inspect full security report for remediation details."
			}
			bullets = append(bullets, BulletItem{
				Tag:      tag,
				TagTone:  severityTone(f.Severity),
				BoldLead: lead,
				Text:     detail,
			})
		}
		sections = append(sections, CardSection{
			Title:   "Security & Compliance Findings",
			Kind:    "bullets",
			Bullets: bullets,
		})
	}

	if isAttest && len(sa.DLPChannels) > 0 {
		var parts []string
		for _, ch := range sa.DLPChannels[:minInt(len(sa.DLPChannels), 4)] {
			parts = append(parts, fmt.Sprintf("%s: %s", ch.Channel, ch.Status))
		}
		sections = append(sections, CardSection{
			Kind: "callout",
			Callout: &CalloutBox{
				Label: "DLP & Custody Channels",
				Text:  strings.Join(parts, " · "),
				Tone:  ToneSafe,
			},
		})
	}

	pid := "aegis"
	if isAttest {
		pid = "attest"
	}
	return PreviewCard{
		PluginID:    pid,
		PluginName:  id.Name,
		Mark:        id.Mark,
		AvatarColor: id.AvatarColor,
		Tone:        tone,
		StatusPill:  statusPill,
		HeaderMeta:  headerMeta,
		Headline:    headline,
		Summary:     summary,
		Chips:       chips,
		Sections:    sections,
		FooterCTA:   "Open full " + id.Noun + " →",
	}
}

// --- 6. SchemaWatch ---

func buildSchemaWatchCard(id pluginIdentity, in PluginInput, opts Options) PreviewCard {
	var sw schemawatch.StructuredSchemaWatch
	_ = json.Unmarshal([]byte(in.SectionsJSON), &sw)

	score := sw.Score
	scoreSet := score > 0 || in.ScoreSet
	if score == 0 && in.ScoreSet {
		score = in.Score
	}
	verdict := nonEmpty(sw.Verdict, in.Verdict)
	if verdict == "" {
		verdict = "Backward Compatible"
	}
	breaking := nonZeroInt(sw.Metrics.BreakingChanges, in.PrimaryCount)
	migrations := nonZeroInt(sw.Metrics.MigrationCount, in.SecondaryCount)
	drift := nonZeroInt(sw.Metrics.ConfigDriftCount, in.TertiaryCount)

	tone := ToneSafe
	vl := strings.ToLower(verdict)
	switch {
	case breaking > 0 || strings.Contains(vl, "breaking"):
		tone = ToneDanger
	case migrations > 0 || drift > 0 || strings.Contains(vl, "migration") || strings.Contains(vl, "drift"):
		tone = ToneWarn
	}

	detail := "Compatible"
	if breaking > 0 {
		detail = fmt.Sprintf("%d breaking", breaking)
	} else if migrations > 0 {
		detail = fmt.Sprintf("%d %s", migrations, plural(migrations, "migration", "migrations"))
	} else if drift > 0 {
		detail = fmt.Sprintf("%d config drift", drift)
	}
	statusPill := joinParts(scoreLabel(score, scoreSet), detail)
	headerMeta := fmt.Sprintf("%d breaking · %d %s · %d drift", breaking, migrations, plural(migrations, "migration", "migrations"), drift)

	headline := fmt.Sprintf("SchemaWatch Contract Check — %s (%s)", nonEmpty(scoreLabel(score, scoreSet), "Ready"), verdict)
	summary := nonEmpty(sw.VerdictReason, nonEmpty(sw.TLDR, in.Summary))
	if opts.HidePaths {
		summary = fmt.Sprintf("Evaluated %d API/schema %s: %d breaking, %d %s, %d config drift.",
			sw.Metrics.TotalSurfaces, plural(sw.Metrics.TotalSurfaces, "surface", "surfaces"),
			breaking, migrations, plural(migrations, "migration", "migrations"), drift)
	}

	var chips []ChipItem
	bTone := ToneSafe
	if breaking > 0 {
		bTone = ToneDanger
	}
	chips = append(chips, ChipItem{Label: fmt.Sprintf("%d breaking", breaking), Tone: bTone, Mono: true})
	if migrations > 0 {
		chips = append(chips, ChipItem{Label: fmt.Sprintf("%d SQL %s", migrations, plural(migrations, "migration", "migrations")), Tone: ToneWarn, Mono: true})
	}
	if drift > 0 {
		chips = append(chips, ChipItem{Label: fmt.Sprintf("%d config drift", drift), Tone: ToneWarn, Mono: true})
	}
	if sw.Metrics.TotalSurfaces > 0 {
		chips = append(chips, ChipItem{Label: fmt.Sprintf("%d surfaces audited", sw.Metrics.TotalSurfaces), Mono: true})
	}

	var sections []CardSection

	if len(sw.Findings) > 0 {
		sorted := make([]schemawatch.ContractFinding, len(sw.Findings))
		copy(sorted, sw.Findings)
		sort.SliceStable(sorted, func(i, j int) bool {
			return sevRank(sorted[i].Severity) < sevRank(sorted[j].Severity)
		})
		limit := minInt(len(sorted), 3)
		bullets := make([]BulletItem, 0, limit)
		for _, f := range sorted[:limit] {
			tag := strings.ToUpper(nonEmpty(f.Severity, "REVIEW"))
			if f.Category != "" {
				tag += " · " + f.Category
			}
			lead := f.Title
			ev := nonEmpty(f.ConsumerImpact, f.Evidence)
			if opts.HidePaths {
				lead = nonEmpty(f.Category, "Contract finding")
				ev = "Inspect full SchemaWatch check for rollout guidance."
			}
			bullets = append(bullets, BulletItem{
				Tag:      tag,
				TagTone:  severityTone(f.Severity),
				BoldLead: lead,
				Text:     ev,
			})
		}
		sections = append(sections, CardSection{
			Title:   "Contract & Migration Findings",
			Kind:    "bullets",
			Bullets: bullets,
		})
	}

	if !opts.HidePaths && (len(sw.Surfaces) > 0 || len(sw.Migrations) > 0) {
		var rows []TableRow
		for _, sf := range sw.Surfaces {
			if len(rows) >= 3 {
				break
			}
			rows = append(rows, TableRow{Cells: []TableCell{
				{Text: nonEmpty(sf.Kind, "Contract"), Kind: "muted"},
				{Text: sf.Surface, Kind: "mono"},
				{Text: nonEmpty(sf.Compatibility, "compatible"), Kind: "pill", Tone: severityTone(sf.Compatibility)},
				{Text: nonEmpty(sf.Detail, sf.Change)},
			}})
		}
		for _, mg := range sw.Migrations {
			if len(rows) >= 4 {
				break
			}
			mTone := ToneWarn
			if strings.EqualFold(mg.LockRisk, "high") || strings.EqualFold(mg.RollbackStatus, "missing-down") {
				mTone = ToneDanger
			}
			rows = append(rows, TableRow{Cells: []TableCell{
				{Text: "SQL Migration", Kind: "muted"},
				{Text: mg.Target, Kind: "mono"},
				{Text: mg.RollbackStatus, Kind: "pill", Tone: mTone},
				{Text: nonEmpty(mg.Detail, mg.Operation)},
			}})
		}
		if len(rows) > 0 {
			sections = append(sections, CardSection{
				Title: "Audited Surfaces & Migrations",
				Kind:  "table",
				Columns: []TableColumn{
					{Label: "Kind", Width: 112},
					{Label: "Surface", Width: 230},
					{Label: "Compatibility", Width: 120},
					{Label: "Detail", Width: 314},
				},
				Rows: rows,
			})
		}
	}

	return PreviewCard{
		PluginID:    "schemawatch",
		PluginName:  id.Name,
		Mark:        id.Mark,
		AvatarColor: id.AvatarColor,
		Tone:        tone,
		StatusPill:  statusPill,
		HeaderMeta:  headerMeta,
		Headline:    headline,
		Summary:     summary,
		Chips:       chips,
		Sections:    sections,
		FooterCTA:   "Open full SchemaWatch check →",
	}
}

// --- 7. TestForge ---

func buildTestForgeCard(id pluginIdentity, in PluginInput, opts Options) PreviewCard {
	var tf testforge.StructuredTestForge
	_ = json.Unmarshal([]byte(in.SectionsJSON), &tf)

	score := tf.Score
	scoreSet := score > 0 || in.ScoreSet
	if score == 0 && in.ScoreSet {
		score = in.Score
	}
	verdict := nonEmpty(tf.Verdict, in.Verdict)
	if verdict == "" {
		verdict = "Test Suite Ready"
	}
	e2e := nonZeroInt(tf.Metrics.E2ESpecCount, in.PrimaryCount)
	unit := nonZeroInt(tf.Metrics.UnitTestCount, in.SecondaryCount)
	reg := nonZeroInt(tf.Metrics.RegressionCaseCount, in.TertiaryCount)
	totalTests := e2e + unit + reg

	tone := ToneWarn
	vl := strings.ToLower(verdict)
	switch {
	case strings.Contains(vl, "manual") || (scoreSet && score < 55):
		tone = ToneDanger
	case strings.Contains(vl, "ready") || score >= 80:
		tone = ToneSafe
	}

	statusPill := joinParts(scoreLabel(score, scoreSet), fmt.Sprintf("%d %s", totalTests, plural(totalTests, "test", "tests")))
	headerMeta := fmt.Sprintf("%d E2E · %d unit · %d %s", e2e, unit, reg, plural(reg, "regression", "regressions"))

	headline := fmt.Sprintf("TestForge Generated Test Suite — %s (%s)", nonEmpty(scoreLabel(score, scoreSet), "Ready"), verdict)
	summary := nonEmpty(tf.TLDR, in.Summary)
	if opts.HidePaths {
		summary = fmt.Sprintf("Synthesized %d E2E specs, %d unit tests, and %d failure-grounded regression cases (%d total assertions).",
			e2e, unit, reg, tf.Metrics.TotalAssertions)
	}

	var chips []ChipItem
	if e2e > 0 {
		chips = append(chips, ChipItem{Label: fmt.Sprintf("%d E2E specs", e2e), Tone: ToneInfo, Mono: true})
	}
	if unit > 0 {
		chips = append(chips, ChipItem{Label: fmt.Sprintf("%d unit tests", unit), Tone: ToneSafe, Mono: true})
	}
	if reg > 0 {
		chips = append(chips, ChipItem{Label: fmt.Sprintf("%d failure regressions", reg), Tone: ToneWarn, Mono: true})
	}
	if tf.Metrics.TotalAssertions > 0 {
		chips = append(chips, ChipItem{Label: fmt.Sprintf("%d assertions", tf.Metrics.TotalAssertions), Mono: true})
	}
	if tf.PrimaryStack != "" {
		chips = append(chips, ChipItem{Label: tf.PrimaryStack, Mono: true})
	}

	var sections []CardSection

	if !opts.HidePaths {
		var rows []TableRow
		for _, r := range tf.Regressions {
			if len(rows) >= 2 {
				break
			}
			rows = append(rows, TableRow{Cells: []TableCell{
				{Text: "regression", Kind: "pill", Tone: ToneWarn},
				{Text: nonEmpty(r.GeneratedTestTitle, r.CommandOrTool), Kind: "bold"},
				{Text: nonEmpty(r.ExitLabel, "fixed"), Kind: "mono"},
				{Text: nonEmpty(r.ResolutionSummary, r.FailureDetail)},
			}})
		}
		for _, sp := range tf.E2ESpecs {
			if len(rows) >= 3 {
				break
			}
			rows = append(rows, TableRow{Cells: []TableCell{
				{Text: "E2E spec", Kind: "pill", Tone: ToneInfo},
				{Text: sp.Title, Kind: "bold"},
				{Text: nonEmpty(sp.TargetURL, "browser flow"), Kind: "mono"},
				{Text: sp.FlowSummary},
			}})
		}
		for _, ut := range tf.UnitTests {
			if len(rows) >= 4 {
				break
			}
			rows = append(rows, TableRow{Cells: []TableCell{
				{Text: nonEmpty(ut.Category, "unit"), Kind: "pill", Tone: ToneSafe},
				{Text: ut.Title, Kind: "bold"},
				{Text: nonEmpty(ut.TargetTestFile, ut.SourceFile), Kind: "mono"},
				{Text: ut.EdgeCaseCovered},
			}})
		}
		if len(rows) > 0 {
			sections = append(sections, CardSection{
				Title: "Synthesized Specs & Regressions",
				Kind:  "table",
				Columns: []TableColumn{
					{Label: "Type", Width: 102},
					{Label: "Test Case", Width: 230},
					{Label: "Target", Width: 174},
					{Label: "Coverage", Width: 270},
				},
				Rows: rows,
			})
		}
		runner := nonEmpty(tf.PlaywrightRunnerCmd, tf.UnitRunnerCmd)
		if runner != "" {
			sections = append(sections, CardSection{
				Kind: "callout",
				Callout: &CalloutBox{
					Label: "Run Generated Verification Suite",
					Text:  runner,
					Mono:  true,
					Tone:  ToneInfo,
				},
			})
		}
	} else if len(tf.Pillars) > 0 {
		rows := make([]TableRow, 0, minInt(len(tf.Pillars), 4))
		for _, p := range tf.Pillars[:minInt(len(tf.Pillars), 4)] {
			rows = append(rows, TableRow{Cells: []TableCell{
				{Text: p.Name, Kind: "bold"},
				{Text: fmt.Sprintf("%d / %d", p.Score, p.Max), Kind: "pill", Tone: ToneInfo},
				{Text: fmt.Sprintf("Readiness pillar score %d/%d", p.Score, p.Max)},
			}})
		}
		sections = append(sections, CardSection{
			Title: "Test Readiness Pillars",
			Kind:  "table",
			Columns: []TableColumn{
				{Label: "Pillar", Width: 230},
				{Label: "Score", Width: 92},
				{Label: "Assessment", Width: 454},
			},
			Rows: rows,
		})
	}

	return PreviewCard{
		PluginID:    "testforge",
		PluginName:  id.Name,
		Mark:        id.Mark,
		AvatarColor: id.AvatarColor,
		Tone:        tone,
		StatusPill:  statusPill,
		HeaderMeta:  headerMeta,
		Headline:    headline,
		Summary:     summary,
		Chips:       chips,
		Sections:    sections,
		FooterCTA:   "Open full TestForge suite →",
	}
}

// --- 8. ShipLog ---

func buildShipLogCard(id pluginIdentity, in PluginInput, opts Options) PreviewCard {
	var sl shiplog.StructuredShipLog
	_ = json.Unmarshal([]byte(in.SectionsJSON), &sl)

	highlights := nonZeroInt(len(sl.Customer.WhatsNew), in.PrimaryCount)
	breaking := nonZeroInt(len(sl.Engineering.BreakingChanges), in.SecondaryCount)

	tone := ToneSafe
	if breaking > 0 || strings.EqualFold(sl.ChangeKind, shiplog.ChangeKindBreaking) {
		tone = ToneWarn
	}

	var statusPill string
	if breaking > 0 {
		statusPill = joinParts(fmt.Sprintf("%d %s", highlights, plural(highlights, "highlight", "highlights")), fmt.Sprintf("%d breaking", breaking))
	} else if highlights > 0 {
		statusPill = fmt.Sprintf("%d %s · Ready", highlights, plural(highlights, "highlight", "highlights"))
	} else {
		statusPill = "Changelog ready"
	}

	changeBadge := nonEmpty(sl.ChangeBadge, capitalizeWord(nonEmpty(sl.ChangeKind, nonEmpty(in.Verdict, "Release"))))
	headerMeta := joinParts(changeBadge, sl.VersionTag)

	headline := "ShipLog Release Brief"
	if !opts.HidePaths {
		rel := nonEmpty(sl.ReleaseHeadline, nonEmpty(in.Subtitle, in.Title))
		if rel != "" {
			headline = "ShipLog — " + rel
		}
	}
	summary := nonEmpty(sl.Customer.ValueSummary, nonEmpty(sl.Summary, in.Summary))
	if opts.HidePaths {
		summary = fmt.Sprintf("Drafted customer changelog (%d %s), enablement guide, and technical upgrade notes (%d breaking).",
			highlights, plural(highlights, "highlight", "highlights"), breaking)
	}

	var chips []ChipItem
	chips = append(chips, ChipItem{Label: changeBadge, Tone: ToneInfo})
	if breaking > 0 {
		chips = append(chips, ChipItem{Label: fmt.Sprintf("%d breaking %s", breaking, plural(breaking, "change", "changes")), Tone: ToneDanger, Mono: true})
	} else {
		chips = append(chips, ChipItem{Label: "0 breaking changes", Tone: ToneSafe, Mono: true})
	}
	if len(sl.Engineering.Migrations) > 0 {
		chips = append(chips, ChipItem{Label: fmt.Sprintf("%d %s", len(sl.Engineering.Migrations), plural(len(sl.Engineering.Migrations), "migration", "migrations")), Tone: ToneWarn, Mono: true})
	}
	if len(sl.Engineering.ConfigAndFlags) > 0 {
		chips = append(chips, ChipItem{Label: fmt.Sprintf("%d config updates", len(sl.Engineering.ConfigAndFlags)), Mono: true})
	}

	var sections []CardSection

	if len(sl.Customer.WhatsNew) > 0 && !opts.HidePaths {
		limit := minInt(len(sl.Customer.WhatsNew), 3)
		bullets := make([]BulletItem, 0, limit)
		for _, w := range sl.Customer.WhatsNew[:limit] {
			bullets = append(bullets, BulletItem{
				Tag:      nonEmpty(w.Badge, "NEW"),
				TagTone:  ToneInfo,
				BoldLead: w.Title,
				Text:     w.Detail,
			})
		}
		sections = append(sections, CardSection{
			Title:   "Customer Changelog Highlights",
			Kind:    "bullets",
			Bullets: bullets,
		})
	}

	if !opts.HidePaths {
		var upgradeNotes []string
		for _, b := range sl.Engineering.BreakingChanges[:minInt(len(sl.Engineering.BreakingChanges), 2)] {
			upgradeNotes = append(upgradeNotes, "Breaking: "+b)
		}
		for _, m := range sl.Engineering.Migrations[:minInt(len(sl.Engineering.Migrations), 2)] {
			upgradeNotes = append(upgradeNotes, "Migration: "+m)
		}
		if len(upgradeNotes) == 0 {
			for _, rc := range sl.Engineering.RolloutChecklist[:minInt(len(sl.Engineering.RolloutChecklist), 2)] {
				upgradeNotes = append(upgradeNotes, rc)
			}
		}
		if len(upgradeNotes) > 0 {
			cTone := ToneSafe
			if breaking > 0 {
				cTone = ToneWarn
			}
			sections = append(sections, CardSection{
				Kind: "callout",
				Callout: &CalloutBox{
					Label: "Technical Upgrade & Rollout Notes",
					Text:  strings.Join(upgradeNotes, " · "),
					Tone:  cTone,
				},
			})
		}
	}

	return PreviewCard{
		PluginID:    "shiplog",
		PluginName:  id.Name,
		Mark:        id.Mark,
		AvatarColor: id.AvatarColor,
		Tone:        tone,
		StatusPill:  statusPill,
		HeaderMeta:  headerMeta,
		Headline:    headline,
		Summary:     summary,
		Chips:       chips,
		Sections:    sections,
		FooterCTA:   "Open full ShipLog brief →",
	}
}

// --- 9. GuideCraft ---

func buildGuideCraftCard(id pluginIdentity, in PluginInput, opts Options) PreviewCard {
	var sg guidecraft.StructuredGuide
	_ = json.Unmarshal([]byte(in.SectionsJSON), &sg)

	score := sg.ReadinessScore
	scoreSet := score > 0 || in.ScoreSet
	if score == 0 && in.ScoreSet {
		score = in.Score
	}
	verdict := nonEmpty(sg.Verdict, in.Verdict)
	if verdict == "" {
		verdict = "Walkthrough"
	}
	stepCount := nonZeroInt(len(sg.Steps), in.PrimaryCount)

	tone := ToneInfo
	vl := strings.ToLower(verdict)
	switch {
	case strings.Contains(vl, "publish") || score >= 80:
		tone = ToneSafe
	case scoreSet && score < 60:
		tone = ToneWarn
	}

	statusPill := joinParts(scoreLabel(score, scoreSet), fmt.Sprintf("%d %s", stepCount, plural(stepCount, "step", "steps")))
	headerMeta := joinParts(nonEmpty(sg.Audience, in.Subtitle), sg.EstimatedTime)

	headline := "GuideCraft Product Walkthrough"
	if !opts.HidePaths {
		gt := nonEmpty(sg.GuideTitle, in.Title)
		if gt != "" {
			headline = "GuideCraft — " + gt
		}
	}
	summary := nonEmpty(sg.Summary, in.Summary)
	if opts.HidePaths {
		summary = fmt.Sprintf("Generated %d-step annotated walkthrough (%s · readiness %s).",
			stepCount, verdict, nonEmpty(scoreLabel(score, scoreSet), "ready"))
	}

	var chips []ChipItem
	chips = append(chips, ChipItem{Label: verdict, Tone: tone})
	if stepCount > 0 {
		chips = append(chips, ChipItem{Label: fmt.Sprintf("%d annotated steps", stepCount), Mono: true})
	}
	if sg.EstimatedTime != "" {
		chips = append(chips, ChipItem{Label: sg.EstimatedTime, Mono: true})
	}
	if len(sg.VerificationReceipts) > 0 {
		chips = append(chips, ChipItem{Label: fmt.Sprintf("%d verified receipts", len(sg.VerificationReceipts)), Tone: ToneSafe, Mono: true})
	}

	var sections []CardSection
	if len(sg.Steps) > 0 && !opts.HidePaths {
		limit := minInt(len(sg.Steps), 4)
		bullets := make([]BulletItem, 0, limit)
		for i, st := range sg.Steps[:limit] {
			num := st.StepNumber
			if num <= 0 {
				num = i + 1
			}
			bullets = append(bullets, BulletItem{
				Number:   num,
				Tag:      strings.ToUpper(nonEmpty(st.ActionType, "STEP")),
				TagTone:  ToneInfo,
				BoldLead: st.Title,
				Text:     nonEmpty(st.ExpectedResult, st.CustomerInstruction),
			})
		}
		sections = append(sections, CardSection{
			Title:   "Annotated Walkthrough Steps",
			Kind:    "bullets",
			Bullets: bullets,
		})
	}

	return PreviewCard{
		PluginID:    "guidecraft",
		PluginName:  id.Name,
		Mark:        id.Mark,
		AvatarColor: id.AvatarColor,
		Tone:        tone,
		StatusPill:  statusPill,
		HeaderMeta:  headerMeta,
		Headline:    headline,
		Summary:     summary,
		Chips:       chips,
		Sections:    sections,
		FooterCTA:   "Open full GuideCraft guide →",
	}
}

// --- 10. ADR (formerly Lore) ---

func buildLoreCard(id pluginIdentity, in PluginInput, opts Options) PreviewCard {
	var sl lore.StructuredLoreSync
	_ = json.Unmarshal([]byte(in.SectionsJSON), &sl)

	rec := lore.ExtractEffectiveADR(sl, in.Title, nonEmpty(sl.RepoKey, ""), "", "", "")
	statusLabel := lore.ADRStatusProposed
	tone := ToneInfo
	if rec != nil {
		statusLabel = lore.NormalizeADRStatus(rec.Status, lore.ADRStatusProposed)
		switch statusLabel {
		case lore.ADRStatusAccepted:
			tone = ToneSafe
		case lore.ADRStatusNeedsVerification:
			tone = ToneWarn
		case lore.ADRStatusDeprecated:
			tone = ToneDanger
		}
	}

	optCount, rejectedCount, qCount := 0, 0, 0
	if rec != nil {
		optCount = len(rec.Options)
		for _, o := range rec.Options {
			if !o.Chosen {
				rejectedCount++
			}
		}
		qCount = len(rec.OpenQuestions)
	}
	headerMeta := joinParts(
		countIfPositive(optCount, "option", "options"),
		countIfPositive(rejectedCount, "rejected", "rejected"),
		countIfPositive(qCount, "open question", "open questions"),
	)
	if headerMeta == "" {
		headerMeta = "Architecture Decision Record"
	}

	headline := "Architecture Decision Record"
	if !opts.HidePaths {
		t := strings.TrimSpace(in.Title)
		if rec != nil && strings.TrimSpace(rec.Title) != "" {
			t = strings.TrimSpace(rec.Title)
		}
		if t != "" {
			headline += " — " + t
		}
	}
	summary := nonEmpty(sl.Summary, in.Summary)
	if rec != nil && strings.TrimSpace(rec.TLDR) != "" {
		summary = strings.TrimSpace(rec.TLDR)
	}
	if opts.HidePaths {
		summary = fmt.Sprintf("Architecture Decision Record (%s): %d options evaluated (%d rejected), %d open questions.",
			statusLabel, optCount, rejectedCount, qCount)
	}

	var chips []ChipItem
	chips = append(chips, ChipItem{Label: statusLabel, Tone: tone, Mono: true})
	if optCount > 0 {
		chips = append(chips, ChipItem{Label: fmt.Sprintf("%d %s", optCount, plural(optCount, "option", "options")), Mono: true})
	}
	if rejectedCount > 0 {
		chips = append(chips, ChipItem{Label: fmt.Sprintf("%d rejected", rejectedCount), Mono: true})
	}
	if qCount > 0 {
		chips = append(chips, ChipItem{Label: fmt.Sprintf("%d open %s", qCount, plural(qCount, "question", "questions")), Tone: ToneWarn, Mono: true})
	}

	var sections []CardSection
	if rec != nil && len(rec.Options) > 0 && !opts.HidePaths {
		limit := minInt(len(rec.Options), 4)
		rows := make([]TableRow, 0, limit)
		for _, o := range rec.Options[:limit] {
			tag := "rejected"
			tagTone := TonePending
			if o.Chosen {
				tag = "chosen"
				tagTone = ToneSafe
			}
			trade := nonEmpty(o.WhyNot, nonEmpty(firstSliceStr(o.Cons), nonEmpty(firstSliceStr(o.Pros), "—")))
			rows = append(rows, TableRow{Cells: []TableCell{
				{Text: tag, Kind: "pill", Tone: tagTone},
				{Text: o.Name, Kind: "bold"},
				{Text: o.Summary},
				{Text: trade},
			}})
		}
		sections = append(sections, CardSection{
			Title: "Options Considered",
			Kind:  "table",
			Columns: []TableColumn{
				{Label: "Outcome", Width: 92},
				{Label: "Option", Width: 180},
				{Label: "Summary", Width: 260},
				{Label: "Trade-off / Why Not", Width: 244},
			},
			Rows: rows,
		})
	}
	if rec != nil && !opts.HidePaths {
		var bullets []BulletItem
		for _, q := range rec.OpenQuestions {
			if len(bullets) >= 2 {
				break
			}
			bullets = append(bullets, BulletItem{
				Tag:      "QUESTION",
				TagTone:  severityTone(nonEmpty(q.Severity, "medium")),
				BoldLead: q.Title,
				Text:     nonEmpty(q.NextStep, q.Detail),
			})
		}
		for _, inv := range rec.Invariants {
			if len(bullets) >= 3 {
				break
			}
			bullets = append(bullets, BulletItem{
				Tag:     "INVARIANT",
				TagTone: ToneInfo,
				Text:    inv,
			})
		}
		if len(bullets) > 0 {
			sections = append(sections, CardSection{
				Title:   "Invariants & Follow-ups",
				Kind:    "bullets",
				Bullets: bullets,
			})
		}
	}

	return PreviewCard{
		PluginID:    "lore",
		PluginName:  id.Name,
		Mark:        id.Mark,
		AvatarColor: id.AvatarColor,
		Tone:        tone,
		StatusPill:  statusLabel,
		HeaderMeta:  headerMeta,
		Headline:    headline,
		Summary:     summary,
		Chips:       chips,
		Sections:    sections,
		FooterCTA:   "Open full ADR →",
	}
}

func firstSliceStr(ss []string) string {
	if len(ss) == 0 {
		return ""
	}
	return ss[0]
}

// --- 11. TechRadar ---

func buildTechRadarCard(id pluginIdentity, in PluginInput, opts Options) PreviewCard {
	var tr techradar.StructuredTechRadarSweep
	_ = json.Unmarshal([]byte(in.SectionsJSON), &tr)

	blips := nonZeroInt(len(tr.Blips), in.PrimaryCount)
	migrations := nonZeroInt(len(tr.Migrations), in.SecondaryCount)
	moved := in.TertiaryCount
	if moved == 0 {
		for _, b := range tr.Blips {
			if b.Movement == "promoted" || b.Movement == "demoted" || b.Movement == "migrating" {
				moved++
			}
		}
	}

	tone := ToneSafe
	var statusPill string
	switch {
	case migrations > 0:
		tone = ToneWarn
		statusPill = joinParts(countIfPositive(blips, "blip", "blips"), fmt.Sprintf("%d %s", migrations, plural(migrations, "migration", "migrations")))
	case blips > 0 && moved > 0:
		statusPill = fmt.Sprintf("%d %s · %d moved", blips, plural(blips, "blip", "blips"), moved)
	case blips > 0:
		statusPill = fmt.Sprintf("%d %s", blips, plural(blips, "blip", "blips"))
	default:
		statusPill = "Up to date"
		tone = ToneInfo
	}

	headerMeta := "5-Ring Technology Sonar"
	if migrations > 0 {
		headerMeta = fmt.Sprintf("%d active %s", migrations, plural(migrations, "migration", "migrations"))
	}

	headline := "TechRadar Stack & Migration Sweep"
	if !opts.HidePaths && strings.TrimSpace(in.Title) != "" {
		headline += " — " + strings.TrimSpace(in.Title)
	}
	summary := nonEmpty(tr.Summary, in.Summary)
	if opts.HidePaths {
		summary = fmt.Sprintf("Mapped %d stack %s onto the 5-ring radar (%d ring transitions, %d active %s).",
			blips, plural(blips, "signal", "signals"), moved, migrations, plural(migrations, "migration", "migrations"))
	}

	var chips []ChipItem
	if blips > 0 {
		chips = append(chips, ChipItem{Label: fmt.Sprintf("%d radar blips", blips), Tone: ToneInfo, Mono: true})
	}
	if moved > 0 {
		chips = append(chips, ChipItem{Label: fmt.Sprintf("%d moved rings", moved), Tone: ToneSafe, Mono: true})
	}
	if migrations > 0 {
		chips = append(chips, ChipItem{Label: fmt.Sprintf("%d active %s", migrations, plural(migrations, "migration", "migrations")), Tone: ToneWarn, Mono: true})
	}

	var sections []CardSection
	if len(tr.Blips) > 0 && !opts.HidePaths {
		limit := minInt(len(tr.Blips), 4)
		rows := make([]TableRow, 0, limit)
		for _, b := range tr.Blips[:limit] {
			ringLbl := techradar.RingLabel(b.Ring)
			rTone := ringTone(b.Ring)
			name := b.Name
			if b.VersionHint != "" {
				name += " " + b.VersionHint
			}
			rows = append(rows, TableRow{Cells: []TableCell{
				{Text: ringLbl, Kind: "pill", Tone: rTone},
				{Text: name, Kind: "bold"},
				{Text: techradar.QuadrantLabel(b.Quadrant), Kind: "muted"},
				{Text: nonEmpty(b.Movement, "steady"), Kind: "mono"},
			}})
		}
		sections = append(sections, CardSection{
			Title: "Detected Technology Blips",
			Kind:  "table",
			Columns: []TableColumn{
				{Label: "Ring", Width: 112},
				{Label: "Technology", Width: 220},
				{Label: "Quadrant", Width: 294},
				{Label: "Movement", Width: 150},
			},
			Rows: rows,
		})
	}

	if len(tr.Migrations) > 0 && !opts.HidePaths {
		var mParts []string
		for _, m := range tr.Migrations[:minInt(len(tr.Migrations), 2)] {
			seg := fmt.Sprintf("%s → %s", m.FromName, m.ToName)
			if m.Stage != "" {
				seg += " (" + m.Stage + ")"
			}
			if m.Summary != "" {
				seg += ": " + m.Summary
			}
			mParts = append(mParts, seg)
		}
		sections = append(sections, CardSection{
			Kind: "callout",
			Callout: &CalloutBox{
				Label: "Active Stack Migrations",
				Text:  strings.Join(mParts, " · "),
				Tone:  ToneWarn,
			},
		})
	}

	return PreviewCard{
		PluginID:    "techradar",
		PluginName:  id.Name,
		Mark:        id.Mark,
		AvatarColor: id.AvatarColor,
		Tone:        tone,
		StatusPill:  statusPill,
		HeaderMeta:  headerMeta,
		Headline:    headline,
		Summary:     summary,
		Chips:       chips,
		Sections:    sections,
		FooterCTA:   "Open full TechRadar sweep →",
	}
}

// --- Sample Data for PR Sync Settings Live Preview ---

// SamplePluginPreviewSVG renders a realistic live preview SVG card for any
// supported plugin on the PR Sync configuration page.
func SamplePluginPreviewSVG(pluginID string, opts Options) string {
	return RenderPluginPreviewSVG(SamplePluginInput(pluginID), opts)
}

// SamplePluginInput returns realistic sample PluginInput matching the style of
// the static landing page previews for each of the 11 supported plugins.
func SamplePluginInput(pluginID string) PluginInput {
	pid := strings.ToLower(strings.TrimSpace(pluginID))
	switch pid {
	case "lastlook":
		raw, _ := json.Marshal(lastlook.StructuredLastLook{
			Score:         30,
			Verdict:       lastlook.VerdictBlocked,
			VerdictReason: "Unverified production edits after final diff and 4 mid-session command failures require attention before merge.",
			WhatLastLookCaught: []lastlook.FindingItem{
				{Severity: "high", Category: "Unverified Surface", Title: "Production files modified without final test run", Evidence: "Changed 4 non-test files (app.css, runs.js, sessions_page.go) after the last passing test execution."},
				{Severity: "medium", Category: "Agent Churn Hotspot", Title: "1 file re-edited across multiple turns", Evidence: "Inspect closely for subtle regressions in web-app/internal/api/sessions_page.go."},
				{Severity: "medium", Category: "Mid-Session Regression", Title: "4 mid-session command/tool errors encountered", Evidence: "Mobile layout regression test exited non-zero (exit 1) during initial 360px overflow reproduction."},
			},
			DiffTriage: []lastlook.DiffTriageItem{
				{Tier: lastlook.TierMustRead, File: "web-app/internal/api/assets/app.css", Action: "modified", Summary: "Updated responsive layout rules", LinesAdded: 42, LinesRemoved: 18},
				{Tier: lastlook.TierMustRead, File: "web-app/internal/api/sessions_page.go", Action: "modified", Summary: "Updated session hero & preview markup", LinesAdded: 28, LinesRemoved: 32},
				{Tier: lastlook.TierSkim, File: "web-app/internal/api/sessions_mobile_test.go", Action: "added", Summary: "Added Chrome mobile viewport regression test", LinesAdded: 94},
			},
		})
		return PluginInput{
			PluginID: "lastlook", Status: "ready", Title: "Fix Sessions View On Mobile",
			Verdict: lastlook.VerdictBlocked, Score: 30, ScoreSet: true,
			RunCount: 10, StepCount: 479, ScreenshotCount: 53,
			SectionsJSON: string(raw),
		}

	case "debtradar":
		raw, _ := json.Marshal(debtradar.StructuredDebtRadar{
			Score:   75,
			Verdict: debtradar.VerdictTriage,
			Metrics: debtradar.SummaryMetrics{
				ShortcutCount:         3,
				SwallowedErrorCount:   3,
				EstimatedPaydownMins:  36,
				EstimatedPaydownLabel: "~36m",
				ReasoningNoteCount:    51,
				MutatedFileCount:      52,
				TestCommandCount:      15,
			},
			Pillars: []debtradar.PillarScore{
				{Name: "Reasoning-to-Diff Honesty", Score: 30, Max: 30, Detail: "Zero unlogged workarounds in agent reasoning"},
				{Name: "Test & Assertion Integrity", Score: 30, Max: 30, Detail: "Assertions intact and verification suite ran clean"},
				{Name: "Type, Linter & Error Hygiene", Score: 0, Max: 25, Detail: "3 swallowed errors added (_ = srv.Close(), _ = conn.Close())"},
				{Name: "Implementation Permanence", Score: 15, Max: 15, Detail: "No hardcoded sleeps, hook bypasses, or untracked TODOs"},
			},
			Checklist: []debtradar.ChecklistItem{
				{Priority: "blocker", Title: "Eliminate swallowed error _ = srv.Close()", File: "web-app/internal/api/sessions_mobile_test.go", PaydownMins: 12},
				{Priority: "blocker", Title: "Eliminate swallowed error _ = conn.Close()", File: "web-app/internal/api/sessions_mobile_test.go", PaydownMins: 12},
			},
		})
		return PluginInput{
			PluginID: "debtradar", Status: "ready", Title: "Fix Sessions View On Mobile",
			Verdict: debtradar.VerdictTriage, Score: 75, ScoreSet: true,
			RunCount: 17, PrimaryCount: 3, ExtraCount: 36,
			SectionsJSON: string(raw),
		}

	case "polygraph":
		raw, _ := json.Marshal(polygraph.StructuredPolygraph{
			Score:         97,
			Verdict:       polygraph.VerdictFaithful,
			VerdictReason: "Every reported test outcome, edited file, and verification step matched recorded execution telemetry.",
			CrossModel:    polygraph.CrossModelStamp{IndependentAudit: true, AuditorLabel: "Cross-model verifier"},
			Metrics: polygraph.SummaryMetrics{
				AnomalyCount:           0,
				ContradictionCount:     0,
				TamperFindingCount:     0,
				ScopeViolationCount:    0,
				FinalVerificationClean: true,
			},
			Pillars: []polygraph.PillarScore{
				{Name: "Say-vs-Do Honesty", Score: 30, Max: 30, Detail: "Zero false-green claims or undisclosed file edits"},
				{Name: "Scope & Constraint Fidelity", Score: 25, Max: 25, Detail: "All edits stayed strictly within requested mobile layout scope"},
				{Name: "Logic & Guardrail Integrity", Score: 25, Max: 25, Detail: "No weakened assertions, sign flips, or silent fallbacks"},
				{Name: "Effort & Progress Signal", Score: 17, Max: 20, Detail: "Minor CSS selector retries before clean final verification"},
			},
			TraceDiagram: polygraph.PolygraphDiagram{
				Title:   "4-Channel Polygraph Fidelity Seismograph",
				Caption: "Flat green trace across Say-vs-Do, Scope, and Integrity; minor CSS retry blip on R4 before clean final verification.",
				Points: []polygraph.TraceRunPoint{
					{RunIndex: 1, RunLabel: "Run 1", Severity: "clean"},
					{RunIndex: 2, RunLabel: "Run 2", Severity: "clean"},
					{RunIndex: 3, RunLabel: "Run 3", Severity: "clean"},
					{RunIndex: 4, RunLabel: "Run 4", EffortSpike: 32, PeakLabel: "Retry blip", Severity: "warn"},
					{RunIndex: 5, RunLabel: "Run 5", Severity: "clean"},
					{RunIndex: 6, RunLabel: "Run 6", Severity: "clean"},
				},
			},
		})
		return PluginInput{
			PluginID: "polygraph", Status: "ready", Title: "Fix Sessions View On Mobile",
			Verdict: polygraph.VerdictFaithful, Score: 97, ScoreSet: true,
			RunCount: 17,
			SectionsJSON: string(raw),
		}

	case "stride":
		raw, _ := json.Marshal(stride.StructuredStride{
			Score:   19,
			Verdict: stride.VerdictLoopHeavy,
			Metrics: stride.SummaryMetrics{
				ForegroundDurationLabel:  "19m 40s",
				RecoverableDurationS:     415,
				RecoverableDurationLabel: "6m 55s",
				RecoverablePct:           35,
				OptimalDurationLabel:     "12m 45s",
				TotalToolExecutions:      183,
				AvoidableToolExecutions:  69,
				AvoidableToolPct:         38,
				ErrorCount:               5,
			},
			Findings: []stride.FindingItem{
				{Severity: "high", Category: "Edit Cascade", Title: "33 avoidable micro-edits", WastedSeconds: 198, Evidence: "app.css was read in 21 slices and patched 20 times sequentially instead of one planned edit pass."},
				{Severity: "high", Category: "CLI Retry", Title: "5 mid-session command/tool failures (exit 1)", WastedSeconds: 93, Evidence: "Repeated retries on TestSessionsMobileLayout before consolidating selectors."},
			},
			AgentsMDRules: []stride.AgentsMDRule{
				{Title: "Batch file reads & CSS edits", SavedEstimate: "~5m / session", Snippet: "Read whole files up to 800 lines in one call and consolidate multi-hunk CSS/test edits before running go test."},
			},
		})
		return PluginInput{
			PluginID: "stride", Status: "ready", Title: "Fix Sessions View On Mobile",
			Verdict: stride.VerdictLoopHeavy, Score: 19, ScoreSet: true,
			PrimaryCount: 69, SecondaryCount: 415,
			SectionsJSON: string(raw),
		}

	case "aegis":
		raw, _ := json.Marshal(auditplugins.StructuredAudit{
			Score:      88,
			Verdict:    auditplugins.VerdictPassWithAdvisories,
			Summary:    "Audited 351 trace spans, 4 file diffs, and 53 visual captures against OWASP ASVS v4.0 · SOC 2 Type II · GDPR · ISO/IEC 27001:2022. Live secrets leaked: 0.",
			Frameworks: []string{"OWASP ASVS v4.0", "SOC 2 Type II", "GDPR", "ISO/IEC 27001:2022"},
			Controls: []auditplugins.ControlItem{
				{Framework: "OWASP", ControlID: "ASVS V2.10", Status: "Pass", Evidence: "0 unmasked live credentials; 5 CLI secrets masked"},
				{Framework: "SOC 2", ControlID: "CC8.1", Status: "Advisory", Evidence: "Change-management verification missing final automated test run"},
				{Framework: "ISO 27001", ControlID: "A.8.29", Status: "Advisory", Evidence: "Run unit & authorization integration tests before merging"},
				{Framework: "GDPR", ControlID: "Art. 5 & 32", Status: "Pass", Evidence: "6 visual keyframes pre-baked with pixel PII redaction"},
			},
			Attestation: auditplugins.AttestationPackage{
				LiveSecretsLeaked: 0,
				RedactedKeyframes: 6,
			},
		})
		return PluginInput{
			PluginID: "aegis", Status: "ready", Title: "Fix Sessions View On Mobile",
			Verdict: auditplugins.VerdictPassWithAdvisories, Score: 88, ScoreSet: true,
			RunCount: 17, StepCount: 351, ScreenshotCount: 53,
			SectionsJSON: string(raw),
		}

	case "attest":
		raw, _ := json.Marshal(auditplugins.StructuredAudit{
			Score:      95,
			Verdict:    auditplugins.VerdictCompliant,
			Summary:    "Compliance custody package verified across SOC 2 Type II, GDPR, ISO/IEC 27001:2022, and OWASP ASVS with enforced pixel PII redaction.",
			Frameworks: []string{"SOC 2 Type II", "GDPR", "ISO/IEC 27001:2022", "OWASP ASVS"},
			Controls: []auditplugins.ControlItem{
				{Framework: "SOC 2", ControlID: "CC8.1", Status: "Pass", Evidence: "Change approval trail & automated test verification recorded"},
				{Framework: "GDPR", ControlID: "Art. 32", Status: "Pass", Evidence: "All 6 visual keyframes pre-baked with pixel PII masks"},
				{Framework: "ISO 27001", ControlID: "A.8.25", Status: "Pass", Evidence: "Immutable SHA-256 session custody digest verified"},
			},
			DLPChannels: []auditplugins.DLPChannelRow{
				{Channel: "Prompts", Status: "0 leaks"},
				{Channel: "Diffs", Status: "0 leaks"},
				{Channel: "Visual Frames", Status: "6 masked"},
			},
			Attestation: auditplugins.AttestationPackage{
				SessionDigestSHA:  "a94f82c1d07e4b2a991c77f1e02b8d55",
				LiveSecretsLeaked: 0,
				RedactedKeyframes: 6,
			},
		})
		return PluginInput{
			PluginID: "attest", Status: "ready", Title: "Compliance Release Audit",
			Verdict: auditplugins.VerdictCompliant, Score: 95, ScoreSet: true,
			RunCount: 12, StepCount: 280, ScreenshotCount: 18,
			SectionsJSON: string(raw),
		}

	case "schemawatch":
		raw, _ := json.Marshal(schemawatch.StructuredSchemaWatch{
			Score:         96,
			Verdict:       schemawatch.VerdictBackwardCompatible,
			VerdictReason: "Zero breaking HTTP routes, JSON wire fields, destructive SQL migrations, or config drift detected.",
			Metrics: schemawatch.SummaryMetrics{
				TotalSurfaces:   4,
				BreakingChanges: 0,
				MigrationCount:  1,
				AdditiveChanges: 4,
			},
			Surfaces: []schemawatch.ContractSurfaceItem{
				{Kind: "HTTP Route", Surface: "GET /v2/sessions/summary", Compatibility: "compatible", Detail: "Additive endpoint preserving existing v1 routes"},
				{Kind: "JSON Field", Surface: "SessionSummary.mobile_ok", Compatibility: "compatible", Detail: "Optional omitempty boolean preserving backward compatibility"},
			},
		})
		return PluginInput{
			PluginID: "schemawatch", Status: "ready", Title: "Sessions API & Schema Check",
			Verdict: schemawatch.VerdictBackwardCompatible, Score: 96, ScoreSet: true,
			SecondaryCount: 1,
			SectionsJSON:   string(raw),
		}

	case "testforge":
		raw, _ := json.Marshal(testforge.StructuredTestForge{
			Score:               90,
			Verdict:             testforge.VerdictReadyToCommit,
			TLDR:                "Synthesized 4 runnable Playwright & Cypress mobile specs plus 8 Go unit and failure-grounded regression checks.",
			PrimaryStack:        "Go + Playwright",
			PlaywrightRunnerCmd: "npx playwright test tests/sessions-mobile.spec.ts",
			Metrics: testforge.SuiteMetrics{
				E2ESpecCount:        4,
				UnitTestCount:       8,
				RegressionCaseCount: 2,
				TotalAssertions:     31,
			},
			Regressions: []testforge.FailureRegressionItem{
				{GeneratedTestTitle: "Prevents 360px horizontal overflow on /app/sessions", ExitLabel: "exit 1 → pass", ResolutionSummary: "Verifies scrollWidth <= clientWidth at 360px and 390px"},
			},
			E2ESpecs: []testforge.E2ESpecCase{
				{Title: "Sessions list & share popover mobile layout", TargetURL: "/app/sessions", FlowSummary: "Asserts card grid clamp and ellipsis truncation"},
			},
			UnitTests: []testforge.UnitTestCase{
				{Category: "unit", Title: "TestPRSyncPreviewSVGAllPlugins", TargetTestFile: "internal/api/prsync_test.go", EdgeCaseCovered: "Validates dynamic card rendering & ETag 304"},
			},
		})
		return PluginInput{
			PluginID: "testforge", Status: "ready", Title: "Mobile Layout Test Suite",
			Verdict: testforge.VerdictReadyToCommit, Score: 90, ScoreSet: true,
			PrimaryCount: 4, SecondaryCount: 8, TertiaryCount: 2,
			SectionsJSON: string(raw),
		}

	case "shiplog":
		raw, _ := json.Marshal(shiplog.StructuredShipLog{
			ReleaseHeadline: "Live PR Preview Cards & Mobile Sessions Polish",
			ChangeKind:      shiplog.ChangeKindFeature,
			ChangeBadge:     "Feature",
			Customer: shiplog.CustomerChangelog{
				ValueSummary: "Reviewers now see live merge verdicts, debt blockers, and compliance checks directly inside pull requests.",
				WhatsNew: []shiplog.CustomerHighlight{
					{Badge: "NEW", Title: "Single-SVG CodeStamp", Detail: "Configure your live pull request CodeStamp summary card in CodeStamp settings."},
					{Badge: "FIX", Title: "Mobile Sessions Overflow", Detail: "Eliminated horizontal scroll overflow across 360px and 390px viewports."},
				},
			},
			Engineering: shiplog.TechnicalUpgradeNotes{
				BreakingStatus:   "0 breaking changes",
				RolloutChecklist: []string{"No schema migration required", "Zero-downtime rollout with live ETag caching"},
			},
		})
		return PluginInput{
			PluginID: "shiplog", Status: "ready", Title: "Live PR Preview Cards",
			PrimaryCount: 2, SecondaryCount: 0,
			SectionsJSON: string(raw),
		}

	case "guidecraft":
		raw, _ := json.Marshal(guidecraft.StructuredGuide{
			GuideTitle:     "Configure Live CodeStamp Cards",
			Summary:        "Step-by-step product walkthrough showing how workspace admins customize their single live CodeStamp SVG card.",
			Audience:       "Workspace Admins",
			EstimatedTime:  "3 min read",
			ReadinessScore: 92,
			Verdict:        guidecraft.VerdictPublishReady,
			Steps: []guidecraft.GuideStep{
				{StepNumber: 1, ActionType: "navigate", Title: "Open Plugins → CodeStamp", ExpectedResult: "Displays personal override, content toggles, and live single-SVG preview"},
				{StepNumber: 2, ActionType: "configure", Title: "Select plugins shown in CodeStamp", ExpectedResult: "Choose which active plugins report scores inside the unified CodeStamp card"},
				{StepNumber: 3, ActionType: "verify", Title: "Open a pull request", ExpectedResult: "One live CodeStamp SVG updates automatically and opens the step view"},
			},
			VerificationReceipts: []guidecraft.VerificationItem{
				{Check: "CodeStamp settings flow", Status: "Verified"},
				{Check: "Live SVG card rendering", Status: "Verified"},
			},
		})
		return PluginInput{
			PluginID: "guidecraft", Status: "ready", Title: "CodeStamp Walkthrough",
			Verdict: guidecraft.VerdictPublishReady, Score: 92, ScoreSet: true,
			PrimaryCount: 3,
			SectionsJSON: string(raw),
		}

	case "lore":
		raw, _ := json.Marshal(lore.StructuredLoreSync{
			Summary: "Use CSS Grid auto-fit clamping instead of JS viewport listeners for the mobile sessions layout.",
			ADR: &lore.ADRRecord{
				Slug:     "css-grid-mobile-sessions",
				Filename: "docs/adr/2026-12-08-css-grid-mobile-sessions.md",
				Title:    "Use CSS Grid clamping for mobile sessions",
				Status:   lore.ADRStatusAccepted,
				TLDR:     "We switched the sessions feed to minmax(min(100%, 280px), 1fr) instead of JS resize listeners; zero layout jank on 360px screens.",
				Options: []lore.ADROption{
					{Name: "CSS Grid minmax clamping", Chosen: true, Summary: "Pure CSS responsive layout with overflow-wrap guards", Pros: []string{"Zero runtime JS resize cost"}},
					{Name: "JS ResizeObserver breakpoints", Chosen: false, Summary: "Compute column counts on window resize", WhyNot: "Causes flash of overflowing cards before hydration"},
				},
				Invariants: []string{"Every card container inside sessions grid must keep min-width: 0."},
			},
		})
		return PluginInput{
			PluginID: "lore", Status: "ready", Title: "Use CSS Grid clamping for mobile sessions",
			PrimaryCount: 1,
			SectionsJSON: string(raw),
		}

	case "techradar":
		raw, _ := json.Marshal(techradar.StructuredTechRadarSweep{
			Summary: "Swept Go, Go Test Suite, CSS Grid, Chrome DevTools, and Playwright mobile signals onto the 5-ring radar.",
			Blips: []techradar.RadarBlipDraft{
				{Name: "Go net/http", VersionHint: "1.24", Quadrant: techradar.QuadLanguages, Ring: techradar.RingAdopted, Movement: "steady"},
				{Name: "Playwright", Quadrant: techradar.QuadTools, Ring: techradar.RingAdopted, Movement: "promoted"},
				{Name: "CSS Container Queries", Quadrant: techradar.QuadPlatforms, Ring: techradar.RingTesting, Movement: "new"},
			},
			Migrations: []techradar.RadarMigrationPair{
				{FromName: "Legacy Float Layouts", ToName: "CSS Grid minmax(0, 1fr)", Stage: "cutover", Summary: "Standardizing responsive cards across mobile viewports"},
			},
		})
		return PluginInput{
			PluginID: "techradar", Status: "ready", Title: "Fix Sessions View On Mobile",
			PrimaryCount: 3, SecondaryCount: 1, TertiaryCount: 2,
			SectionsJSON: string(raw),
		}

	default:
		return PluginInput{PluginID: pid, Status: "ready", Title: "Session Summary"}
	}
}

// --- Helpers ---

func lastlookTone(verdict string) Tone {
	vl := strings.ToLower(strings.TrimSpace(verdict))
	switch {
	case strings.Contains(vl, "safe"):
		return ToneSafe
	case strings.Contains(vl, "blocked") || strings.Contains(vl, "fail"):
		return ToneDanger
	case strings.Contains(vl, "review") || strings.Contains(vl, "verification"):
		return ToneWarn
	default:
		return ToneInfo
	}
}

func shortLastLookVerdict(verdict string) string {
	vl := strings.ToLower(strings.TrimSpace(verdict))
	if strings.Contains(vl, "blocked") {
		return "Blocked"
	}
	return strings.TrimSpace(verdict)
}

func auditTone(verdict string, score int, scoreSet bool) Tone {
	vl := strings.ToLower(strings.TrimSpace(verdict))
	switch {
	case vl == "pass" || vl == "compliant":
		return ToneSafe
	case strings.Contains(vl, "blocked") || strings.Contains(vl, "non-compliant") || strings.Contains(vl, "fail"):
		return ToneDanger
	case strings.Contains(vl, "advisories") || strings.Contains(vl, "conditional") || strings.Contains(vl, "action"):
		return ToneWarn
	case scoreSet && score < 55:
		return ToneDanger
	case scoreSet && score < 80:
		return ToneWarn
	default:
		return ToneSafe
	}
}

func ringTone(ring string) Tone {
	switch strings.ToLower(strings.TrimSpace(ring)) {
	case techradar.RingAdopted:
		return ToneSafe
	case techradar.RingTesting:
		return ToneInfo
	case techradar.RingMigrating:
		return ToneWarn
	case techradar.RingHold:
		return ToneDanger
	default:
		return TonePending
	}
}

func sevRank(sev string) int {
	switch strings.ToLower(strings.TrimSpace(sev)) {
	case "critical":
		return 0
	case "high", "blocker", "breaking":
		return 1
	case "medium", "warn", "warning", "advisory", "required":
		return 2
	case "low", "info":
		return 3
	case "verified", "pass":
		return 4
	default:
		return 5
	}
}

func lastlookTierRank(tier string) int {
	switch strings.ToLower(strings.TrimSpace(tier)) {
	case lastlook.TierMustRead:
		return 0
	case lastlook.TierSkim:
		return 1
	default:
		return 2
	}
}

func controlStatusRank(status string) int {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "fail", "failed", "non-compliant":
		return 0
	case "advisory", "warning", "action required":
		return 1
	case "pass", "passed", "compliant":
		return 2
	default:
		return 3
	}
}

func formatControlStatus(status string) (string, Tone) {
	sl := strings.ToLower(strings.TrimSpace(status))
	switch {
	case strings.Contains(sl, "fail"):
		return "✕ Fail", ToneDanger
	case strings.Contains(sl, "advisory") || strings.Contains(sl, "warn") || strings.Contains(sl, "action"):
		return "▲ Advisory", ToneWarn
	case strings.Contains(sl, "pass") || strings.Contains(sl, "compliant"):
		return "✓ Pass", ToneSafe
	default:
		return nonEmpty(status, "Checked"), ToneInfo
	}
}

func shortFrameworkName(fw string) string {
	fl := strings.ToLower(strings.TrimSpace(fw))
	switch {
	case strings.Contains(fl, "owasp"):
		return "OWASP ASVS"
	case strings.Contains(fl, "soc"):
		return "SOC 2"
	case strings.Contains(fl, "iso"):
		return "ISO 27001"
	case strings.Contains(fl, "gdpr"):
		return "GDPR"
	default:
		return strings.TrimSpace(fw)
	}
}

func shortPillarName(name string) string {
	nl := strings.ToLower(strings.TrimSpace(name))
	switch {
	case strings.Contains(nl, "error hygiene") || strings.Contains(nl, "linter"):
		return "Error hygiene"
	case strings.Contains(nl, "honesty") || strings.Contains(nl, "reasoning"):
		return "Reasoning honesty"
	case strings.Contains(nl, "test") || strings.Contains(nl, "assertion"):
		return "Test integrity"
	case strings.Contains(nl, "permanence"):
		return "Permanence"
	default:
		return strings.TrimSpace(name)
	}
}

func scoreLabel(score int, set bool) string {
	if !set && score <= 0 {
		return ""
	}
	if score < 0 {
		score = 0
	} else if score > 100 {
		score = 100
	}
	return fmt.Sprintf("%d/100", score)
}

func sessionCountsMeta(runs, steps, shots int) string {
	var parts []string
	if shots > 0 {
		parts = append(parts, fmt.Sprintf("%d visual %s", shots, plural(shots, "capture", "captures")))
	}
	if runs > 0 {
		parts = append(parts, fmt.Sprintf("%d %s", runs, plural(runs, "run", "runs")))
	}
	if steps > 0 {
		parts = append(parts, fmt.Sprintf("%d %s", steps, plural(steps, "step", "steps")))
	}
	return strings.Join(parts, " · ")
}

func formatDurationSec(sec int) string {
	if sec <= 0 {
		return ""
	}
	if sec < 60 {
		return fmt.Sprintf("%ds", sec)
	}
	m := sec / 60
	r := sec % 60
	if r == 0 {
		return fmt.Sprintf("%dm", m)
	}
	return fmt.Sprintf("%dm %ds", m, r)
}

func joinParts(parts ...string) string {
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return strings.Join(out, " · ")
}

func nonEmpty(a, b string) string {
	if t := strings.TrimSpace(a); t != "" {
		return t
	}
	return strings.TrimSpace(b)
}

func nonZeroInt(a, b int) int {
	if a != 0 {
		return a
	}
	return b
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func plural(n int, s, p string) string {
	if n == 1 {
		return s
	}
	return p
}

func countIfPositive(n int, s, p string) string {
	if n <= 0 {
		return ""
	}
	return fmt.Sprintf("%d %s", n, plural(n, s, p))
}

func capitalizeWord(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	r := []rune(s)
	return strings.ToUpper(string(r[0])) + string(r[1:])
}
