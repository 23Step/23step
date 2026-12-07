//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package schemawatch

import (
	"fmt"
	"html"
	"strings"
)

// RenderDiagramSVG renders the three-stage SchemaWatch Contract Blast-Radius diagram
// ("TOUCHED CONTRACT SURFACES" -> "COMPATIBILITY GATE" -> "DOWNSTREAM CONSUMERS & DEPLOY")
// into a crisp inline SVG compatible with strict 'self' Content-Security-Policy headers.
func RenderDiagramSVG(d ContractDiagram) string {
	surfaces := d.SurfaceNodes
	consumers := d.ConsumerNodes
	if len(surfaces) == 0 && len(consumers) == 0 {
		return ""
	}
	if len(surfaces) > 5 {
		surfaces = surfaces[:5]
	}
	if len(consumers) > 5 {
		consumers = consumers[:5]
	}
	rows := len(surfaces)
	if len(consumers) > rows {
		rows = len(consumers)
	}
	if rows < 1 {
		rows = 1
	}

	boxW := 230
	gateW := 214
	boxH := 62
	gapY := 18
	padX := 28
	topY := 46
	colGap := 72

	leftX := padX
	gateX := leftX + boxW + colGap
	rightX := gateX + gateW + colGap

	totalW := rightX + boxW + padX
	contentH := rows*boxH + maxInt(0, rows-1)*gapY
	totalH := topY + contentH + 28
	if totalH < 176 {
		totalH = 176
	}
	gateH := 82
	gateY := topY + (contentH-gateH)/2
	if gateY < topY {
		gateY = topY
	}

	var b strings.Builder
	fmt.Fprintf(&b, `<svg class="schemawatch-diagram-svg" viewBox="0 0 %d %d" width="%d" height="%d" role="img" aria-label="%s" xmlns="http://www.w3.org/2000/svg">`,
		totalW, totalH, totalW, totalH, html.EscapeString(nonEmpty(d.Title, "SchemaWatch contract compatibility blast radius")))
	b.WriteString(`<defs>`)
	b.WriteString(`<marker id="sw-arrow-safe" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="7" markerHeight="7" orient="auto-start-reverse"><path d="M 0 1.5 L 9 5 L 0 8.5 z" fill="#34d399"/></marker>`)
	b.WriteString(`<marker id="sw-arrow-warn" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="7" markerHeight="7" orient="auto-start-reverse"><path d="M 0 1.5 L 9 5 L 0 8.5 z" fill="#fbbf24"/></marker>`)
	b.WriteString(`<marker id="sw-arrow-break" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="7" markerHeight="7" orient="auto-start-reverse"><path d="M 0 1.5 L 9 5 L 0 8.5 z" fill="#f87171"/></marker>`)
	b.WriteString(`<marker id="sw-arrow-muted" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="7" markerHeight="7" orient="auto-start-reverse"><path d="M 0 1.5 L 9 5 L 0 8.5 z" fill="#64748b"/></marker>`)
	b.WriteString(`</defs>`)

	// Column headers
	fmt.Fprintf(&b, `<text x="%d" y="26" font-family="ui-monospace, SFMono-Regular, Menlo, monospace" font-size="10.5" font-weight="700" letter-spacing="0.08em" fill="#94a3b8">CHANGED CONTRACT SURFACES</text>`, leftX)
	fmt.Fprintf(&b, `<text x="%d" y="26" font-family="ui-monospace, SFMono-Regular, Menlo, monospace" font-size="10.5" font-weight="700" letter-spacing="0.08em" fill="#38bdf8">COMPATIBILITY GATE</text>`, gateX)
	fmt.Fprintf(&b, `<text x="%d" y="26" font-family="ui-monospace, SFMono-Regular, Menlo, monospace" font-size="10.5" font-weight="700" letter-spacing="0.08em" fill="#94a3b8">CONSUMERS &amp; ROLLOUT TARGETS</text>`, rightX)

	edgeStyle := func(kind string) (stroke, marker string) {
		switch strings.ToLower(strings.TrimSpace(kind)) {
		case "breaking":
			return "#f87171", "url(#sw-arrow-break)"
		case "review":
			return "#fbbf24", "url(#sw-arrow-warn)"
		case "compatible":
			return "#34d399", "url(#sw-arrow-safe)"
		default:
			return "#64748b", "url(#sw-arrow-muted)"
		}
	}

	leftSpanH := len(surfaces)*boxH + maxInt(0, len(surfaces)-1)*gapY
	leftStartY := topY + maxInt(0, (contentH-leftSpanH)/2)
	rightSpanH := len(consumers)*boxH + maxInt(0, len(consumers)-1)*gapY
	rightStartY := topY + maxInt(0, (contentH-rightSpanH)/2)
	gateMidY := gateY + gateH/2

	// Edges from Changed Surfaces -> Gate
	for i, n := range surfaces {
		ny := leftStartY + i*(boxH+gapY) + boxH/2
		x1 := leftX + boxW
		x2 := gateX - 4
		cx := (x1 + x2) / 2
		stroke, marker := edgeStyle(n.Kind)
		fmt.Fprintf(&b, `<path d="M %d %d C %d %d, %d %d, %d %d" fill="none" stroke="%s" stroke-width="1.7" marker-end="%s"/>`,
			x1, ny, cx, ny, cx, gateMidY, x2, gateMidY, stroke, marker)
	}

	// Edges from Gate -> Consumers
	for i, n := range consumers {
		ny := rightStartY + i*(boxH+gapY) + boxH/2
		x1 := gateX + gateW
		x2 := rightX - 4
		cx := (x1 + x2) / 2
		stroke, marker := edgeStyle(n.Kind)
		dash := ""
		if strings.EqualFold(n.Kind, "review") || strings.EqualFold(n.Kind, "breaking") {
			dash = ` stroke-dasharray="5 3"`
		}
		fmt.Fprintf(&b, `<path d="M %d %d C %d %d, %d %d, %d %d" fill="none" stroke="%s" stroke-width="1.7"%s marker-end="%s"/>`,
			x1, gateMidY, cx, gateMidY, cx, ny, x2, ny, stroke, dash, marker)
	}

	nodeColors := func(kind string) (fill, stroke, sub string) {
		switch strings.ToLower(strings.TrimSpace(kind)) {
		case "breaking":
			return "#281115", "#f87171", "#fca5a5"
		case "review":
			return "#231b0a", "#fbbf24", "#fcd34d"
		case "compatible":
			return "#091e1a", "#34d399", "#6ee7b7"
		default:
			return "#0f172a", "#334155", "#94a3b8"
		}
	}

	drawBox := func(x, y, w, h int, n DiagramNode, isGate bool) {
		fill, stroke, subColor := nodeColors(n.Kind)
		sw := "1.5"
		if isGate {
			sw = "2"
		}
		fmt.Fprintf(&b, `<g transform="translate(%d,%d)">`, x, y)
		fmt.Fprintf(&b, `<rect width="%d" height="%d" rx="10" fill="%s" stroke="%s" stroke-width="%s"/>`, w, h, fill, stroke, sw)
		lbl := truncateRunes(nonEmpty(n.Label, n.ID), 27)
		sub := truncateRunes(strings.TrimSpace(n.Sublabel), 33)
		ty := 25
		sy := 45
		if isGate {
			ty = 32
			sy = 54
		}
		fmt.Fprintf(&b, `<text x="14" y="%d" font-family="Inter, system-ui, sans-serif" font-size="12" font-weight="600" fill="#f8fafc">%s</text>`, ty, html.EscapeString(lbl))
		if sub != "" {
			fmt.Fprintf(&b, `<text x="14" y="%d" font-family="ui-monospace, SFMono-Regular, Menlo, monospace" font-size="10.5" fill="%s">%s</text>`, sy, subColor, html.EscapeString(sub))
		}
		b.WriteString(`</g>`)
	}

	for i, n := range surfaces {
		drawBox(leftX, leftStartY+i*(boxH+gapY), boxW, boxH, n, false)
	}
	drawBox(gateX, gateY, gateW, gateH, d.GateNode, true)
	for i, n := range consumers {
		drawBox(rightX, rightStartY+i*(boxH+gapY), boxW, boxH, n, false)
	}

	b.WriteString(`</svg>`)
	return b.String()
}
