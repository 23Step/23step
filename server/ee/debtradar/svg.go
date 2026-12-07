//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package debtradar

import (
	"fmt"
	"html"
	"strings"
)

// RenderDiagramSVG renders the dual-lane DebtRadar reasoning-to-diff origin map
// ("AGENT REASONING & PRESSURE POINTS" on top vs "COMMITTED DIFF & MERGE GATE" on bottom)
// as a crisp inline SVG compatible with strict 'self' Content-Security-Policy headers.
func RenderDiagramSVG(d DebtDiagram) string {
	thoughts := d.ThoughtNodes
	codes := d.CodeNodes
	if len(thoughts) == 0 && len(codes) == 0 {
		return ""
	}
	cols := len(thoughts)
	if len(codes) > cols {
		cols = len(codes)
	}
	if cols > 6 {
		cols = 6
		if len(thoughts) > 6 {
			thoughts = thoughts[:6]
		}
		if len(codes) > 6 {
			codes = codes[:6]
		}
	}

	boxW := 208
	boxH := 64
	gapX := 44
	padX := 32
	laneTopY := 44
	laneBotY := 180
	totalW := padX*2 + cols*boxW + maxInt(0, cols-1)*gapX
	totalH := laneBotY + boxH + 30

	var b strings.Builder
	fmt.Fprintf(&b, `<svg class="debtradar-diagram-svg" viewBox="0 0 %d %d" width="%d" height="%d" role="img" aria-label="%s" xmlns="http://www.w3.org/2000/svg">`,
		totalW, totalH, totalW, totalH, html.EscapeString(nonEmpty(d.Title, "Reasoning vs diff shortcut origin map")))
	b.WriteString(`<defs>`)
	b.WriteString(`<marker id="dr-arrow-muted" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="7" markerHeight="7" orient="auto-start-reverse"><path d="M 0 1.5 L 9 5 L 0 8.5 z" fill="#64748b"/></marker>`)
	b.WriteString(`<marker id="dr-arrow-warn" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="7" markerHeight="7" orient="auto-start-reverse"><path d="M 0 1.5 L 9 5 L 0 8.5 z" fill="#f59e0b"/></marker>`)
	b.WriteString(`<marker id="dr-arrow-safe" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="7" markerHeight="7" orient="auto-start-reverse"><path d="M 0 1.5 L 9 5 L 0 8.5 z" fill="#34d399"/></marker>`)
	b.WriteString(`</defs>`)

	// Lane headers
	fmt.Fprintf(&b, `<text x="%d" y="26" font-family="ui-monospace, SFMono-Regular, Menlo, monospace" font-size="10.5" font-weight="700" letter-spacing="0.08em" fill="#c4b5fd">AGENT REASONING &amp; SESSION PRESSURE</text>`, padX)
	fmt.Fprintf(&b, `<text x="%d" y="164" font-family="ui-monospace, SFMono-Regular, Menlo, monospace" font-size="10.5" font-weight="700" letter-spacing="0.08em" fill="#fbbf24">CODE DIFF, TESTS &amp; PRE-MERGE GATE</text>`, padX)

	// Horizontal connectors
	for i := 0; i+1 < len(thoughts); i++ {
		x1 := padX + i*(boxW+gapX) + boxW
		x2 := padX + (i+1)*(boxW+gapX) - 4
		y := laneTopY + boxH/2
		fmt.Fprintf(&b, `<line x1="%d" y1="%d" x2="%d" y2="%d" stroke="#64748b" stroke-width="1.75" marker-end="url(#dr-arrow-muted)"/>`, x1, y, x2, y)
	}
	for i := 0; i+1 < len(codes); i++ {
		x1 := padX + i*(boxW+gapX) + boxW
		x2 := padX + (i+1)*(boxW+gapX) - 4
		y := laneBotY + boxH/2
		marker := "url(#dr-arrow-warn)"
		stroke := "#f59e0b"
		if codes[i+1].Kind == "verified" {
			marker = "url(#dr-arrow-safe)"
			stroke = "#34d399"
		}
		fmt.Fprintf(&b, `<line x1="%d" y1="%d" x2="%d" y2="%d" stroke="%s" stroke-width="1.75" marker-end="%s"/>`, x1, y, x2, y, stroke, marker)
	}

	// Cross-lane bridges linking confessed thoughts to code diffs
	for _, br := range d.Bridges {
		if br.FromThoughtIdx < 0 || br.FromThoughtIdx >= len(thoughts) || br.ToCodeIdx < 0 || br.ToCodeIdx >= len(codes) {
			continue
		}
		x1 := padX + br.FromThoughtIdx*(boxW+gapX) + boxW/2
		y1 := laneTopY + boxH + 3
		x2 := padX + br.ToCodeIdx*(boxW+gapX) + boxW/2
		y2 := laneBotY - 20
		fmt.Fprintf(&b, `<line x1="%d" y1="%d" x2="%d" y2="%d" stroke="#fbbf24" stroke-width="1.45" stroke-dasharray="4 3" marker-end="url(#dr-arrow-warn)"/>`, x1, y1, x2, y2)
		if lbl := truncateRunes(strings.TrimSpace(br.Badge), 28); lbl != "" {
			mx := (x1 + x2) / 2
			my := (y1 + y2) / 2
			pillW := maxInt(92, len([]rune(lbl))*6+18)
			fmt.Fprintf(&b, `<rect x="%d" y="%d" width="%d" height="18" rx="9" fill="#231808" stroke="#f59e0b" stroke-width="1"/>`, mx-pillW/2, my-10, pillW)
			fmt.Fprintf(&b, `<text x="%d" y="%d" text-anchor="middle" font-family="ui-monospace, SFMono-Regular, Menlo, monospace" font-size="10" font-weight="600" fill="#fde68a">%s</text>`, mx, my+2, html.EscapeString(lbl))
		}
	}

	drawNode := func(x, y int, n DiagramNode) {
		stroke := "#334155"
		fill := "#0f172a"
		subColor := "#94a3b8"
		switch strings.ToLower(strings.TrimSpace(n.Kind)) {
		case "warn":
			stroke = "#fbbf24"
			fill = "#241a09"
			subColor = "#fde68a"
		case "danger":
			stroke = "#f87171"
			fill = "#291116"
			subColor = "#fca5a5"
		case "verified":
			stroke = "#34d399"
			fill = "#091e1a"
			subColor = "#6ee7b7"
		}
		fmt.Fprintf(&b, `<g transform="translate(%d,%d)">`, x, y)
		fmt.Fprintf(&b, `<rect width="%d" height="%d" rx="10" fill="%s" stroke="%s" stroke-width="1.5"/>`, boxW, boxH, fill, stroke)
		title := truncateRunes(nonEmpty(n.Label, n.ID), 26)
		sub := truncateRunes(strings.TrimSpace(n.Sublabel), 32)
		fmt.Fprintf(&b, `<text x="13" y="26" font-family="Inter, system-ui, sans-serif" font-size="12" font-weight="600" fill="#f8fafc">%s</text>`, html.EscapeString(title))
		if sub != "" {
			fmt.Fprintf(&b, `<text x="13" y="46" font-family="ui-monospace, SFMono-Regular, Menlo, monospace" font-size="10.5" fill="%s">%s</text>`, subColor, html.EscapeString(sub))
		}
		b.WriteString(`</g>`)
	}

	for i, n := range thoughts {
		drawNode(padX+i*(boxW+gapX), laneTopY, n)
	}
	for i, n := range codes {
		drawNode(padX+i*(boxW+gapX), laneBotY, n)
	}

	b.WriteString(`</svg>`)
	return b.String()
}
