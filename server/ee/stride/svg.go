//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package stride

import (
	"fmt"
	"html"
	"strings"
)

// RenderDiagramSVG renders the dual-lane Stride trajectory diagram ("RECORDED TRAJECTORY"
// on top vs "SHORTER PATH" on bottom with savings callout arrows) into a crisp inline SVG
// compatible with strict 'self' Content-Security-Policy headers.
func RenderDiagramSVG(d StrideDiagram) string {
	actual := d.ActualNodes
	optimal := d.OptimalNodes
	if len(actual) == 0 && len(optimal) == 0 {
		return ""
	}
	cols := len(actual)
	if len(optimal) > cols {
		cols = len(optimal)
	}
	if cols > 6 {
		cols = 6
		if len(actual) > 6 {
			actual = actual[:6]
		}
		if len(optimal) > 6 {
			optimal = optimal[:6]
		}
	}

	boxW := 204
	boxH := 64
	gapX := 44
	padX := 32
	laneTopY := 44
	laneBotY := 178
	totalW := padX*2 + cols*boxW + maxInt(0, cols-1)*gapX
	totalH := laneBotY + boxH + 30

	var b strings.Builder
	fmt.Fprintf(&b, `<svg class="stride-diagram-svg" viewBox="0 0 %d %d" width="%d" height="%d" role="img" aria-label="%s" xmlns="http://www.w3.org/2000/svg">`,
		totalW, totalH, totalW, totalH, html.EscapeString(nonEmpty(d.Title, "Recorded trajectory vs shorter path")))
	b.WriteString(`<defs>`)
	b.WriteString(`<marker id="stride-arrow-muted" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="7" markerHeight="7" orient="auto-start-reverse"><path d="M 0 1.5 L 9 5 L 0 8.5 z" fill="#64748b"/></marker>`)
	b.WriteString(`<marker id="stride-arrow-opt" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="7" markerHeight="7" orient="auto-start-reverse"><path d="M 0 1.5 L 9 5 L 0 8.5 z" fill="#34d399"/></marker>`)
	b.WriteString(`</defs>`)

	// Lane headers
	fmt.Fprintf(&b, `<text x="%d" y="26" font-family="ui-monospace, SFMono-Regular, Menlo, monospace" font-size="10.5" font-weight="700" letter-spacing="0.08em" fill="#94a3b8">RECORDED TRAJECTORY</text>`, padX)
	fmt.Fprintf(&b, `<text x="%d" y="162" font-family="ui-monospace, SFMono-Regular, Menlo, monospace" font-size="10.5" font-weight="700" letter-spacing="0.08em" fill="#34d399">SHORTER PATH (WITH STRIDE GUIDANCE)</text>`, padX)

	// Horizontal connectors
	for i := 0; i+1 < len(actual); i++ {
		x1 := padX + i*(boxW+gapX) + boxW
		x2 := padX + (i+1)*(boxW+gapX) - 4
		y := laneTopY + boxH/2
		fmt.Fprintf(&b, `<line x1="%d" y1="%d" x2="%d" y2="%d" stroke="#64748b" stroke-width="1.75" marker-end="url(#stride-arrow-muted)"/>`, x1, y, x2, y)
	}
	for i := 0; i+1 < len(optimal); i++ {
		x1 := padX + i*(boxW+gapX) + boxW
		x2 := padX + (i+1)*(boxW+gapX) - 4
		y := laneBotY + boxH/2
		fmt.Fprintf(&b, `<line x1="%d" y1="%d" x2="%d" y2="%d" stroke="#34d399" stroke-width="1.75" marker-end="url(#stride-arrow-opt)"/>`, x1, y, x2, y)
	}

	// Vertical callouts between actual and optimal phases
	for _, c := range d.Callouts {
		if c.FromActualIndex < 0 || c.FromActualIndex >= len(actual) || c.ToOptimalIndex < 0 || c.ToOptimalIndex >= len(optimal) {
			continue
		}
		x1 := padX + c.FromActualIndex*(boxW+gapX) + boxW/2
		y1 := laneTopY + boxH + 3
		x2 := padX + c.ToOptimalIndex*(boxW+gapX) + boxW/2
		y2 := laneBotY - 20
		fmt.Fprintf(&b, `<line x1="%d" y1="%d" x2="%d" y2="%d" stroke="#38bdf8" stroke-width="1.4" stroke-dasharray="4 3" marker-end="url(#stride-arrow-opt)"/>`, x1, y1, x2, y2)
		if lbl := truncateRunes(strings.TrimSpace(c.SavedDescription), 26); lbl != "" {
			mx := (x1 + x2) / 2
			my := (y1 + y2) / 2
			pillW := maxInt(88, len([]rune(lbl))*6+16)
			fmt.Fprintf(&b, `<rect x="%d" y="%d" width="%d" height="18" rx="9" fill="#0c1929" stroke="#38bdf8" stroke-width="1"/>`, mx-pillW/2, my-10, pillW)
			fmt.Fprintf(&b, `<text x="%d" y="%d" text-anchor="middle" font-family="ui-monospace, SFMono-Regular, Menlo, monospace" font-size="10" font-weight="600" fill="#7dd3fc">%s</text>`, mx, my+2, html.EscapeString(lbl))
		}
	}

	drawNode := func(x, y int, n DiagramPhaseNode) {
		stroke := "#334155"
		fill := "#0f172a"
		subColor := "#94a3b8"
		switch strings.ToLower(strings.TrimSpace(n.Kind)) {
		case "churn":
			stroke = "#fbbf24"
			fill = "#231b0a"
			subColor = "#fcd34d"
		case "error":
			stroke = "#f87171"
			fill = "#281115"
			subColor = "#fca5a5"
		case "optimal":
			stroke = "#34d399"
			fill = "#091e1a"
			subColor = "#6ee7b7"
		}
		fmt.Fprintf(&b, `<g transform="translate(%d,%d)">`, x, y)
		fmt.Fprintf(&b, `<rect width="%d" height="%d" rx="10" fill="%s" stroke="%s" stroke-width="1.5"/>`, boxW, boxH, fill, stroke)
		title := truncateRunes(nonEmpty(n.Label, n.ID), 25)
		sub := truncateRunes(strings.TrimSpace(n.Sublabel), 31)
		fmt.Fprintf(&b, `<text x="13" y="26" font-family="Inter, system-ui, sans-serif" font-size="12" font-weight="600" fill="#f8fafc">%s</text>`, html.EscapeString(title))
		if sub != "" {
			fmt.Fprintf(&b, `<text x="13" y="46" font-family="ui-monospace, SFMono-Regular, Menlo, monospace" font-size="10.5" fill="%s">%s</text>`, subColor, html.EscapeString(sub))
		}
		b.WriteString(`</g>`)
	}

	for i, n := range actual {
		drawNode(padX+i*(boxW+gapX), laneTopY, n)
	}
	for i, n := range optimal {
		drawNode(padX+i*(boxW+gapX), laneBotY, n)
	}

	b.WriteString(`</svg>`)
	return b.String()
}
