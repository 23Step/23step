package lastlook

import (
	"fmt"
	"hash/fnv"
	"html"
	"math"
	"regexp"
	"strings"
)

var mermaidEdgeRe = regexp.MustCompile(`^\s*([A-Za-z0-9_]+)(?:\["?([^"\]]+)"?\])?\s*--+>(?:\|([^|]+)\|)?\s*([A-Za-z0-9_]+)(?:\["?([^"\]]+)"?\])?`)

// RenderDiagramSVG renders Section "5. Diagram" into a crisp same-origin inline SVG
// so strict Content-Security-Policy ('self', no external CDNs) pages display visual
// architecture & change-flow diagrams reliably alongside the raw Mermaid source.
func RenderDiagramSVG(d DiagramSection) string {
	nodes := d.Nodes
	edges := d.Edges
	if len(nodes) == 0 && strings.TrimSpace(d.Mermaid) != "" {
		nodes, edges = parseMermaidSimple(d.Mermaid)
	}
	if len(nodes) == 0 {
		return ""
	}
	if len(nodes) > 10 {
		nodes = nodes[:10]
	}

	// Arrange up to 3 columns per row in clean left-to-right flow.
	cols := 3
	if len(nodes) <= 4 {
		cols = len(nodes)
	}
	rows := (len(nodes) + cols - 1) / cols
	boxW := 220
	boxH := 64
	gapX := 64
	gapY := 52
	padX := 32
	padY := 28

	totalW := padX*2 + cols*boxW + (cols-1)*gapX
	totalH := padY*2 + rows*boxH + (rows-1)*gapY

	type pos struct {
		x, y int
		node DiagramNode
	}
	posByID := make(map[string]pos, len(nodes))
	orderedPos := make([]pos, 0, len(nodes))
	for i, n := range nodes {
		r := i / cols
		c := i % cols
		x := padX + c*(boxW+gapX)
		y := padY + r*(boxH+gapY)
		p := pos{x: x, y: y, node: n}
		if n.ID != "" {
			posByID[n.ID] = p
		}
		orderedPos = append(orderedPos, p)
	}

	var b strings.Builder
	fmt.Fprintf(&b, `<svg class="lastlook-diagram-svg" viewBox="0 0 %d %d" width="%d" height="%d" role="img" aria-label="%s" xmlns="http://www.w3.org/2000/svg">`,
		totalW, totalH, totalW, totalH, html.EscapeString(nonEmpty(d.Title, "Session change diagram")))
	b.WriteString(`<defs>`)
	b.WriteString(`<marker id="lastlook-arrow" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="7" markerHeight="7" orient="auto-start-reverse">`)
	b.WriteString(`<path d="M 0 1.5 L 9 5 L 0 8.5 z" fill="#64748b"/>`)
	b.WriteString(`</marker>`)
	b.WriteString(`</defs>`)

	// Draw edges first so node cards sit cleanly above connector lines.
	for _, e := range edges {
		src, ok1 := posByID[e.From]
		dst, ok2 := posByID[e.To]
		if !ok1 || !ok2 {
			continue
		}
		var x1, y1, x2, y2 int
		if src.y == dst.y && dst.x > src.x {
			x1 = src.x + boxW
			y1 = src.y + boxH/2
			x2 = dst.x - 4
			y2 = dst.y + boxH/2
		} else if dst.y > src.y {
			x1 = src.x + boxW/2
			y1 = src.y + boxH
			x2 = dst.x + boxW/2
			y2 = dst.y - 4
		} else {
			x1 = src.x + boxW
			y1 = src.y + boxH/2
			x2 = dst.x
			y2 = dst.y + boxH/2
		}
		mx := (x1 + x2) / 2
		my := (y1 + y2) / 2
		fmt.Fprintf(&b, `<path d="M %d %d C %d %d, %d %d, %d %d" fill="none" stroke="#64748b" stroke-width="1.75" marker-end="url(#lastlook-arrow)"/>`,
			x1, y1, mx, y1, mx, y2, x2, y2)
		if lbl := truncateRunes(strings.TrimSpace(e.Label), 24); lbl != "" {
			fmt.Fprintf(&b, `<text x="%d" y="%d" text-anchor="middle" font-family="Inter, system-ui, sans-serif" font-size="10.5" fill="#94a3b8">%s</text>`,
				mx, my-6, html.EscapeString(lbl))
		}
	}

	for _, p := range orderedPos {
		stroke := "#334155"
		fill := "#0f172a"
		badgeFill := "#94a3b8"
		switch strings.ToLower(strings.TrimSpace(p.node.Kind)) {
		case "changed":
			stroke = "#38bdf8"
			fill = "#0c1929"
			badgeFill = "#38bdf8"
		case "verified":
			stroke = "#34d399"
			fill = "#091e1a"
			badgeFill = "#34d399"
		case "warning":
			stroke = "#fbbf24"
			fill = "#231b0a"
			badgeFill = "#fbbf24"
		case "actor":
			stroke = "#a78bfa"
			fill = "#17132a"
			badgeFill = "#c4b5fd"
		}
		fmt.Fprintf(&b, `<g transform="translate(%d,%d)">`, p.x, p.y)
		fmt.Fprintf(&b, `<rect width="%d" height="%d" rx="10" fill="%s" stroke="%s" stroke-width="1.5"/>`, boxW, boxH, fill, stroke)
		title := truncateRunes(nonEmpty(p.node.Label, p.node.ID), 28)
		sub := truncateRunes(strings.TrimSpace(p.node.Sublabel), 34)
		if sub != "" {
			fmt.Fprintf(&b, `<text x="14" y="27" font-family="Inter, system-ui, sans-serif" font-size="12.5" font-weight="600" fill="#f8fafc">%s</text>`, html.EscapeString(title))
			fmt.Fprintf(&b, `<text x="14" y="46" font-family="ui-monospace, SFMono-Regular, Menlo, monospace" font-size="10.5" fill="%s">%s</text>`, badgeFill, html.EscapeString(sub))
		} else {
			fmt.Fprintf(&b, `<text x="14" y="37" font-family="Inter, system-ui, sans-serif" font-size="12.5" font-weight="600" fill="#f8fafc">%s</text>`, html.EscapeString(title))
		}
		b.WriteString(`</g>`)
	}
	b.WriteString(`</svg>`)
	return b.String()
}

func parseMermaidSimple(src string) ([]DiagramNode, []DiagramEdge) {
	nodeMap := map[string]DiagramNode{}
	var order []string
	var edges []DiagramEdge
	addNode := func(id, lbl string) {
		if id == "" {
			return
		}
		if existing, ok := nodeMap[id]; ok {
			if existing.Label == existing.ID && lbl != "" {
				existing.Label = lbl
				nodeMap[id] = existing
			}
			return
		}
		if lbl == "" {
			lbl = id
		}
		nodeMap[id] = DiagramNode{ID: id, Label: lbl, Kind: "changed"}
		order = append(order, id)
	}
	for _, line := range strings.Split(src, "\n") {
		m := mermaidEdgeRe.FindStringSubmatch(line)
		if len(m) == 0 {
			continue
		}
		addNode(m[1], strings.TrimSpace(m[2]))
		addNode(m[4], strings.TrimSpace(m[5]))
		edges = append(edges, DiagramEdge{
			From:  m[1],
			To:    m[4],
			Label: strings.TrimSpace(m[3]),
		})
	}
	nodes := make([]DiagramNode, 0, len(order))
	for _, id := range order {
		nodes = append(nodes, nodeMap[id])
	}
	return nodes, edges
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max-1]) + "…"
}

func nonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return strings.TrimSpace(a)
	}
	return strings.TrimSpace(b)
}

// PluginBadgeTone selects the semantic right-half palette for a 24px PR Sync SVG pill.
type PluginBadgeTone string

const (
	BadgeToneSafe     PluginBadgeTone = "safe"
	BadgeToneWarn     PluginBadgeTone = "warn"
	BadgeToneDanger   PluginBadgeTone = "danger"
	BadgeToneInfo     PluginBadgeTone = "info"
	BadgeTonePending  PluginBadgeTone = "pending"
	BadgeToneOnDemand PluginBadgeTone = "on_demand"
	BadgeTonePaused   PluginBadgeTone = "paused"
)

// PluginBadgeInput holds the minimal, zero-PII status, score, verdict, and
// numeric count fields used to render a live 24px PR Sync SVG pill for any
// 23step Session Marketplace plugin.
type PluginBadgeInput struct {
	PluginID       string
	Status         string
	Verdict        string
	Score          int
	ScoreSet       bool
	PrimaryCount   int
	SecondaryCount int
	TertiaryCount  int
}

// RenderVerdictBadgeSVG renders a crisp 24px modern SVG status pill for LastLook
// PR descriptions (`[![23step LastLook](.../c/<id>/badge.svg)](.../c/<id>)`),
// paired to the exact same height and visual grammar as RenderReplayBadgeSVG.
func RenderVerdictBadgeSVG(status, verdict string, mustReadCount, riskCount int) string {
	return RenderLastLookBadgeSVG(status, verdict, 0, mustReadCount, riskCount)
}

// RenderLastLookBadgeSVG renders the 24px LastLook status pill, including the 0-100
// Review Score when score > 0 alongside verdict and triage counts.
func RenderLastLookBadgeSVG(status, verdict string, score, mustReadCount, riskCount int) string {
	return RenderPluginBadgeSVG(PluginBadgeInput{
		PluginID:       "lastlook",
		Status:         status,
		Verdict:        verdict,
		Score:          score,
		ScoreSet:       score > 0,
		PrimaryCount:   mustReadCount,
		SecondaryCount: riskCount,
	})
}

// RenderPluginBadgeSVG renders a unified 24px modern SVG status pill for any
// 23step Session Marketplace plugin (LastLook, DebtRadar, Polygraph, SchemaWatch,
// Stride, TestForge, Aegis, Attest, ShipLog, GuideCraft, Lore, TechRadar).
// It intentionally contains only generic plugin names, numeric scores/counts,
// and status/verdict labels (never filenames, prompts, repo names, or PII).
func RenderPluginBadgeSVG(in PluginBadgeInput) string {
	pid := strings.ToLower(strings.TrimSpace(in.PluginID))
	leftText, pendingText, failedText := pluginBadgeCopy(pid)
	rightText := pendingText
	tone := BadgeTonePending

	st := strings.ToLower(strings.TrimSpace(in.Status))
	switch st {
	case "ready":
		rightText, tone = formatReadyPluginBadge(pid, in)
	case "failed":
		rightText = failedText
		tone = BadgeToneDanger
	case "out_of_credits":
		rightText = "Out of credits"
		tone = BadgeToneWarn
	case "on_demand":
		rightText = "On demand · Run"
		tone = BadgeToneOnDemand
	case "paused":
		rightText = "Paused"
		tone = BadgeTonePaused
	default:
		rightText = pendingText
		tone = BadgeTonePending
	}

	return renderMatchedPillSVG(leftText, rightText, tone)
}

func pluginBadgeCopy(pluginID string) (leftText, pendingText, failedText string) {
	switch pluginID {
	case "lastlook":
		return "23step LastLook", "Analyzing...", "Analysis failed"
	case "debtradar":
		return "23step DebtRadar", "Scanning...", "Scan failed"
	case "polygraph":
		return "23step Polygraph", "Auditing...", "Audit failed"
	case "schemawatch":
		return "23step SchemaWatch", "Checking...", "Check failed"
	case "stride":
		return "23step Stride", "Auditing...", "Audit failed"
	case "testforge":
		return "23step TestForge", "Forging...", "Forge failed"
	case "aegis":
		return "23step Aegis", "Scanning...", "Scan failed"
	case "attest":
		return "23step Attest", "Attesting...", "Attest failed"
	case "shiplog":
		return "23step ShipLog", "Drafting...", "Draft failed"
	case "guidecraft":
		return "23step GuideCraft", "Crafting...", "Craft failed"
	case "lore":
		return "23step Lore", "Syncing...", "Sync failed"
	case "techradar":
		return "23step TechRadar", "Sweeping...", "Sweep failed"
	default:
		return "23step", "Analyzing...", "Failed"
	}
}

func badgeScorePrefix(in PluginBadgeInput) string {
	if in.Score > 0 || (in.ScoreSet && in.Score >= 0) {
		s := in.Score
		if s < 0 {
			s = 0
		} else if s > 100 {
			s = 100
		}
		return fmt.Sprintf("%d/100", s)
	}
	return ""
}

func joinBadgeParts(parts ...string) string {
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return strings.Join(out, " · ")
}

func formatReadyPluginBadge(pid string, in PluginBadgeInput) (string, PluginBadgeTone) {
	v := strings.TrimSpace(in.Verdict)
	vl := strings.ToLower(v)
	scoreStr := badgeScorePrefix(in)

	switch pid {
	case "lastlook":
		mustRead := in.PrimaryCount
		risks := in.SecondaryCount
		switch vl {
		case strings.ToLower(VerdictSafeToMerge):
			detail := ""
			if mustRead > 0 {
				detail = fmt.Sprintf("%d must-read", mustRead)
			}
			return joinBadgeParts(scoreStr, VerdictSafeToMerge, detail), BadgeToneSafe
		case strings.ToLower(VerdictReviewCarefully):
			detail := ""
			if risks > 0 {
				detail = fmt.Sprintf("%d %s", risks, pluralWord(risks, "risk", "risks"))
			} else if mustRead > 0 {
				detail = fmt.Sprintf("%d must-read", mustRead)
			}
			return joinBadgeParts(scoreStr, VerdictReviewCarefully, detail), BadgeToneWarn
		case strings.ToLower(VerdictNeedsVerification):
			detail := ""
			if risks > 0 {
				detail = fmt.Sprintf("%d %s", risks, pluralWord(risks, "risk", "risks"))
			}
			return joinBadgeParts(scoreStr, VerdictNeedsVerification, detail), BadgeToneWarn
		case strings.ToLower(VerdictBlocked), "blocked":
			detail := ""
			if risks > 0 {
				detail = fmt.Sprintf("%d %s", risks, pluralWord(risks, "risk", "risks"))
			}
			return joinBadgeParts(scoreStr, "Blocked", detail), BadgeToneDanger
		default:
			if v != "" {
				return joinBadgeParts(scoreStr, truncateRunes(v, 36)), BadgeToneInfo
			}
			return joinBadgeParts(scoreStr, "Ready"), BadgeToneSafe
		}

	case "debtradar":
		shortcuts := in.PrimaryCount
		switch {
		case strings.Contains(vl, "hold") || (scoreStr != "" && in.Score < 50):
			detail := "Hold"
			if shortcuts > 0 {
				detail = fmt.Sprintf("Hold · %d %s", shortcuts, pluralWord(shortcuts, "shortcut", "shortcuts"))
			}
			return joinBadgeParts(scoreStr, detail), BadgeToneDanger
		case strings.Contains(vl, "clean") || (shortcuts == 0 && in.Score >= 80):
			return joinBadgeParts(scoreStr, "Clean"), BadgeToneSafe
		default:
			detail := "Triage"
			if shortcuts > 0 {
				detail = fmt.Sprintf("%d %s", shortcuts, pluralWord(shortcuts, "shortcut", "shortcuts"))
			}
			return joinBadgeParts(scoreStr, detail), BadgeToneWarn
		}

	case "polygraph":
		anomalies := in.PrimaryCount
		switch {
		case strings.Contains(vl, "faithful") || strings.Contains(vl, "no sabotage"):
			return joinBadgeParts(scoreStr, "Faithful"), BadgeToneSafe
		case strings.Contains(vl, "sabotage") || strings.Contains(vl, "hold") || (scoreStr != "" && in.Score < 55):
			return joinBadgeParts(scoreStr, "Sabotage Risk"), BadgeToneDanger
		case anomalies == 0 && in.Score >= 80:
			return joinBadgeParts(scoreStr, "Faithful"), BadgeToneSafe
		default:
			detail := "Anomalies"
			if anomalies > 0 {
				detail = fmt.Sprintf("%d %s", anomalies, pluralWord(anomalies, "anomaly", "anomalies"))
			}
			return joinBadgeParts(scoreStr, detail), BadgeToneWarn
		}

	case "schemawatch":
		breaking := in.PrimaryCount
		migrations := in.SecondaryCount
		drift := in.TertiaryCount
		switch {
		case breaking > 0 || strings.Contains(vl, "breaking"):
			detail := "Breaking"
			if breaking > 0 {
				detail = fmt.Sprintf("%d breaking", breaking)
			}
			return joinBadgeParts(scoreStr, detail), BadgeToneDanger
		case migrations > 0 || drift > 0 || strings.Contains(vl, "migration") || strings.Contains(vl, "drift"):
			detail := "Review"
			if migrations > 0 {
				detail = fmt.Sprintf("%d %s", migrations, pluralWord(migrations, "migration", "migrations"))
			} else if drift > 0 {
				detail = fmt.Sprintf("%d drift", drift)
			}
			return joinBadgeParts(scoreStr, detail), BadgeToneWarn
		default:
			return joinBadgeParts(scoreStr, "Compatible"), BadgeToneSafe
		}

	case "stride":
		avoidable := in.PrimaryCount
		switch {
		case strings.Contains(vl, "loop") || (scoreStr != "" && in.Score < 55):
			detail := "Loop heavy"
			if avoidable > 0 {
				detail = fmt.Sprintf("%d %s", avoidable, pluralWord(avoidable, "retry", "retries"))
			}
			return joinBadgeParts(scoreStr, detail), BadgeToneDanger
		case strings.Contains(vl, "peak") || in.Score >= 80:
			return joinBadgeParts(scoreStr, "Peak Stride"), BadgeToneSafe
		default:
			detail := "Tighten"
			if avoidable > 0 {
				detail = fmt.Sprintf("%d %s", avoidable, pluralWord(avoidable, "retry", "retries"))
			}
			return joinBadgeParts(scoreStr, detail), BadgeToneWarn
		}

	case "testforge":
		totalTests := in.PrimaryCount
		testsLabel := ""
		if totalTests > 0 {
			testsLabel = fmt.Sprintf("%d %s", totalTests, pluralWord(totalTests, "test", "tests"))
		}
		switch {
		case strings.Contains(vl, "manual") || (scoreStr != "" && in.Score < 55):
			if testsLabel == "" {
				testsLabel = "Manual gaps"
			}
			return joinBadgeParts(scoreStr, testsLabel), BadgeToneDanger
		case strings.Contains(vl, "ready") || in.Score >= 80:
			if testsLabel == "" {
				testsLabel = "Ready"
			}
			return joinBadgeParts(scoreStr, testsLabel), BadgeToneSafe
		default:
			if testsLabel == "" {
				testsLabel = "Needs edges"
			}
			return joinBadgeParts(scoreStr, testsLabel), BadgeToneWarn
		}

	case "aegis":
		switch {
		case vl == "pass":
			return joinBadgeParts(scoreStr, "Pass"), BadgeToneSafe
		case strings.Contains(vl, "advisories"):
			return joinBadgeParts(scoreStr, "Advisories"), BadgeToneWarn
		case strings.Contains(vl, "conditional"):
			return joinBadgeParts(scoreStr, "Conditional"), BadgeToneWarn
		case strings.Contains(vl, "blocked") || strings.Contains(vl, "fail"):
			return joinBadgeParts(scoreStr, "Blocked"), BadgeToneDanger
		case v != "":
			return joinBadgeParts(scoreStr, truncateRunes(v, 28)), BadgeToneInfo
		default:
			return joinBadgeParts(scoreStr, "Scanned"), BadgeToneSafe
		}

	case "attest":
		switch {
		case vl == "compliant":
			return joinBadgeParts(scoreStr, "Compliant"), BadgeToneSafe
		case strings.Contains(vl, "advisories"):
			return joinBadgeParts(scoreStr, "Advisories"), BadgeToneWarn
		case strings.Contains(vl, "action"):
			return joinBadgeParts(scoreStr, "Action required"), BadgeToneWarn
		case strings.Contains(vl, "non-compliant") || strings.Contains(vl, "fail"):
			return joinBadgeParts(scoreStr, "Non-compliant"), BadgeToneDanger
		case v != "":
			return joinBadgeParts(scoreStr, truncateRunes(v, 28)), BadgeToneInfo
		default:
			return joinBadgeParts(scoreStr, "Attested"), BadgeToneSafe
		}

	case "shiplog":
		highlights := in.PrimaryCount
		breaking := in.SecondaryCount
		if breaking > 0 {
			hPart := ""
			if highlights > 0 {
				hPart = fmt.Sprintf("%d %s", highlights, pluralWord(highlights, "highlight", "highlights"))
			}
			return joinBadgeParts(hPart, fmt.Sprintf("%d breaking", breaking)), BadgeToneWarn
		}
		if highlights > 0 {
			return fmt.Sprintf("%d %s · Ready", highlights, pluralWord(highlights, "highlight", "highlights")), BadgeToneSafe
		}
		return "Changelog ready", BadgeToneSafe

	case "guidecraft":
		steps := in.PrimaryCount
		stepsLabel := ""
		if steps > 0 {
			stepsLabel = fmt.Sprintf("%d %s", steps, pluralWord(steps, "step", "steps"))
		}
		switch {
		case strings.Contains(vl, "publish") || in.Score >= 80:
			if stepsLabel == "" {
				stepsLabel = "Publish ready"
			}
			return joinBadgeParts(scoreStr, stepsLabel), BadgeToneSafe
		case scoreStr != "" && in.Score < 60:
			if stepsLabel == "" {
				stepsLabel = "Draft"
			}
			return joinBadgeParts(scoreStr, stepsLabel), BadgeToneWarn
		default:
			if stepsLabel == "" {
				stepsLabel = "Walkthrough"
			}
			return joinBadgeParts(scoreStr, stepsLabel), BadgeToneInfo
		}

	case "lore":
		created := in.PrimaryCount
		updated := in.SecondaryCount
		switch {
		case created > 0 && updated > 0:
			return fmt.Sprintf("%d created · %d updated", created, updated), BadgeToneSafe
		case created > 0:
			return fmt.Sprintf("%d %s created", created, pluralWord(created, "page", "pages")), BadgeToneSafe
		case updated > 0:
			return fmt.Sprintf("%d %s updated", updated, pluralWord(updated, "page", "pages")), BadgeToneSafe
		default:
			return "Up to date", BadgeToneInfo
		}

	case "techradar":
		blips := in.PrimaryCount
		migrations := in.SecondaryCount
		moved := in.TertiaryCount
		if migrations > 0 {
			bPart := ""
			if blips > 0 {
				bPart = fmt.Sprintf("%d %s", blips, pluralWord(blips, "blip", "blips"))
			}
			return joinBadgeParts(bPart, fmt.Sprintf("%d %s", migrations, pluralWord(migrations, "migration", "migrations"))), BadgeToneWarn
		}
		if blips > 0 && moved > 0 {
			return fmt.Sprintf("%d %s · %d moved", blips, pluralWord(blips, "blip", "blips"), moved), BadgeToneSafe
		}
		if blips > 0 {
			return fmt.Sprintf("%d %s", blips, pluralWord(blips, "blip", "blips")), BadgeToneSafe
		}
		return "Up to date", BadgeToneInfo

	default:
		if v != "" {
			return joinBadgeParts(scoreStr, truncateRunes(v, 32)), BadgeToneInfo
		}
		return joinBadgeParts(scoreStr, "Ready"), BadgeToneSafe
	}
}

func badgeTonePalette(tone PluginBadgeTone) (rightBg, dotColor, rightTextColor string) {
	switch tone {
	case BadgeToneSafe:
		return "#0b261c", "#34d399", "#a7f3d0"
	case BadgeToneWarn:
		return "#271b09", "#fbbf24", "#fde68a"
	case BadgeToneDanger:
		return "#2b1216", "#f87171", "#fecaca"
	case BadgeToneInfo:
		return "#0f1e3a", "#60a5fa", "#bfdbfe"
	case BadgeToneOnDemand:
		return "#142238", "#38bdf8", "#bae6fd"
	case BadgeTonePaused:
		return "#18202c", "#64748b", "#94a3b8"
	default:
		return "#1e293b", "#94a3b8", "#cbd5e1"
	}
}

func renderMatchedPillSVG(leftText, rightText string, tone PluginBadgeTone) string {
	const height = 24
	rightBg, dotColor, rightTextColor := badgeTonePalette(tone)

	leftW := badgeTextWidth(leftText) + 38
	if leftW < 104 {
		leftW = 104
	}
	rightW := badgeTextWidth(rightText) + 36
	if rightW < 88 {
		rightW = 88
	}
	totalW := leftW + rightW

	// Deterministic unique clipPath ID avoids inline SVG ID collisions when
	// multiple badges are embedded on the same HTML page (e.g. PR Sync preview).
	h := fnv.New32a()
	_, _ = h.Write([]byte(leftText + "|" + rightText + "|" + rightBg + "|" + string(tone)))
	clipID := fmt.Sprintf("s23p_%d_%x", totalW, h.Sum32())

	ariaLabel := html.EscapeString(leftText + ": " + rightText)
	dotX := leftW + 12
	rightTextX := leftW + 21

	var indicator string
	switch tone {
	case BadgeToneOnDemand:
		indicator = fmt.Sprintf(`<path d="M %d,8.5 L %d,12 L %d,15.5 Z" fill="%s"/>`, leftW+9, leftW+15, leftW+9, dotColor)
	case BadgeTonePaused:
		indicator = fmt.Sprintf(`<circle cx="%d" cy="12" r="3" fill="none" stroke="%s" stroke-width="1.4"/>`, dotX, dotColor)
	default:
		indicator = fmt.Sprintf(`<circle cx="%d" cy="12" r="3.2" fill="%s"/>`, dotX, dotColor)
	}

	return fmt.Sprintf(
		`<svg xmlns="http://www.w3.org/2000/svg" width="%d" height="%d" viewBox="0 0 %d %d" role="img" aria-label="%s">`+
			`<title>%s</title>`+
			`<defs><clipPath id="%s"><rect width="%d" height="%d" rx="6" fill="#fff"/></clipPath></defs>`+
			`<g clip-path="url(#%s)">`+
			`<rect width="%d" height="%d" fill="#0f172a"/>`+
			`<rect x="%d" width="%d" height="%d" fill="%s"/>`+
			`<line x1="%d" y1="0" x2="%d" y2="%d" stroke="#ffffff" stroke-opacity="0.12" stroke-width="1"/>`+
			`</g>`+
			`<rect x="0.5" y="0.5" width="%d" height="%d" rx="5.5" fill="none" stroke="#334155" stroke-width="1"/>`+
			`<g transform="translate(9,6)">`+
			`<rect x="0" y="8" width="3" height="4" rx="0.7" fill="#34d399" fill-opacity="0.65"/>`+
			`<rect x="4" y="4.5" width="3" height="7.5" rx="0.7" fill="#34d399" fill-opacity="0.85"/>`+
			`<rect x="8" y="1" width="3" height="11" rx="0.7" fill="#dff56a"/>`+
			`</g>`+
			`<text x="26" y="15.5" fill="#f1f5f9" font-family="-apple-system,BlinkMacSystemFont,Segoe UI,Helvetica,Arial,sans-serif" font-size="11.5" font-weight="600" letter-spacing="-0.01em">%s</text>`+
			`%s`+
			`<text x="%d" y="15.5" fill="%s" font-family="-apple-system,BlinkMacSystemFont,Segoe UI,Helvetica,Arial,sans-serif" font-size="11.5" font-weight="500" letter-spacing="-0.01em">%s</text>`+
			`</svg>`,
		totalW, height, totalW, height, ariaLabel,
		ariaLabel,
		clipID, totalW, height,
		clipID,
		leftW, height,
		leftW, rightW, height, rightBg,
		leftW, leftW, height,
		totalW-1, height-1,
		html.EscapeString(leftText),
		indicator,
		rightTextX, rightTextColor, html.EscapeString(rightText),
	)
}

// RenderReplayBadgeSVG renders the 24px companion "23step replay" SVG pill
// (`[![23step replay](.../badge/replay.svg)](.../s/<id>)`) matched to the exact
// height, border, and typography of RenderVerdictBadgeSVG so PR footers stay
// pixel-aligned on GitHub, GitLab, Bitbucket, mobile, and email clients.
func RenderReplayBadgeSVG() string {
	const (
		width  = 126
		height = 24
	)
	return fmt.Sprintf(
		`<svg xmlns="http://www.w3.org/2000/svg" width="%d" height="%d" viewBox="0 0 %d %d" role="img" aria-label="23step replay">`+
			`<title>23step replay</title>`+
			`<defs><clipPath id="s23r_126"><rect width="%d" height="%d" rx="6" fill="#fff"/></clipPath></defs>`+
			`<g clip-path="url(#s23r_126)">`+
			`<rect width="%d" height="%d" fill="#161f30"/>`+
			`</g>`+
			`<rect x="0.5" y="0.5" width="%d" height="%d" rx="5.5" fill="none" stroke="#334155" stroke-width="1"/>`+
			`<path d="M 10,8.2 L 16.2,12 L 10,15.8 Z" fill="#34d399"/>`+
			`<text x="22" y="15.5" fill="#e2e8f0" font-family="-apple-system,BlinkMacSystemFont,Segoe UI,Helvetica,Arial,sans-serif" font-size="11.5" font-weight="500" letter-spacing="-0.01em">23step replay</text>`+
			`<path d="M 113,14.2 L 117.5,9.8 M 114,9.8 H 117.5 V 13.3" fill="none" stroke="#94a3b8" stroke-width="1.3" stroke-linecap="round" stroke-linejoin="round"/>`+
			`</svg>`,
		width, height, width, height,
		width, height,
		width, height,
		width-1, height-1,
	)
}

func badgeTextWidth(s string) int {
	w := 0.0
	for _, r := range s {
		switch {
		case r == 'i' || r == 'l' || r == 't' || r == 'f' || r == 'r' || r == '.' || r == ' ' || r == '·' || r == '-' || r == '1' || r == 'I':
			w += 4.2
		case r == 'm' || r == 'w' || r == 'M' || r == 'W':
			w += 9.6
		case r >= 'A' && r <= 'Z':
			w += 7.8
		case r >= '0' && r <= '9':
			w += 6.8
		default:
			w += 6.6
		}
	}
	res := int(math.Ceil(w))
	if res < 48 {
		res = 48
	}
	return res
}

func pluralWord(n int, singular, plural string) string {
	if n == 1 {
		return singular
	}
	return plural
}
