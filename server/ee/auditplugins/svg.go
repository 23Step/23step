//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package auditplugins

import (
	"fmt"
	"html"
	"strings"
)

// RenderDiagramSVG renders an attack-surface threat model (Aegis) or regulatory
// data-flow boundary diagram (Attest) as clean, CSP-safe inline SVG.
func RenderDiagramSVG(d DiagramSection) string {
	nodes := d.Nodes
	if len(nodes) == 0 {
		return ""
	}
	if len(nodes) > 8 {
		nodes = nodes[:8]
	}

	const (
		nodeW = 196
		nodeH = 74
		gapX  = 44
		padX  = 24
		padY  = 44
	)

	// Arrange up to 4 columns × 2 rows cleanly inside a trust-boundary frame.
	cols := len(nodes)
	rows := 1
	if len(nodes) >= 5 {
		cols = (len(nodes) + 1) / 2
		rows = 2
	}
	totalW := padX*2 + cols*nodeW + max(0, cols-1)*gapX
	totalH := padY + rows*nodeH + (rows-1)*30 + 28

	type pos struct{ x, y int }
	coords := make(map[string]pos, len(nodes))
	orderedPos := make([]pos, len(nodes))
	for i, n := range nodes {
		var c, r int
		if rows == 1 {
			c = i
			r = 0
		} else {
			c = i / 2
			r = i % 2
		}
		x := padX + c*(nodeW+gapX)
		y := padY + r*(nodeH+30)
		coords[n.ID] = pos{x, y}
		orderedPos[i] = pos{x, y}
	}

	var b strings.Builder
	fmt.Fprintf(&b, `<svg class="lastlook-diagram-svg" viewBox="0 0 %d %d" role="img" aria-label="%s">`,
		totalW, totalH, html.EscapeString(nonEmptyStr(d.Title, "Security & Compliance Boundary Diagram")))
	b.WriteString(`<defs><marker id="sc-arrow" viewBox="0 0 10 10" refX="8" refY="5" markerWidth="6" markerHeight="6" orient="auto-start-reverse"><path d="M 0 1 L 10 5 L 0 9 z" fill="#64748b"/></marker><marker id="sc-arrow-warn" viewBox="0 0 10 10" refX="8" refY="5" markerWidth="6" markerHeight="6" orient="auto-start-reverse"><path d="M 0 1 L 10 5 L 0 9 z" fill="#f59e0b"/></marker></defs>`)

	boundaryTitle := nonEmptyStr(d.Boundary, "TRUST BOUNDARY · 23STEP SESSION EXECUTION & TENANT SCOPE")
	bx := padX - 10
	if cols > 1 {
		bx = padX + nodeW + gapX/2
	}
	bw := totalW - bx - 14
	if bw > 140 {
		fmt.Fprintf(&b, `<rect x="%d" y="10" width="%d" height="%d" rx="10" fill="none" stroke="#334155" stroke-dasharray="5 4" stroke-width="1.3"/>`,
			bx, bw, totalH-20)
		fmt.Fprintf(&b, `<text x="%d" y="28" fill="#94a3b8" font-size="10" font-weight="700">%s</text>`,
			bx+12, html.EscapeString(boundaryTitle))
	}

	for _, e := range d.Edges {
		p1, ok1 := coords[e.From]
		p2, ok2 := coords[e.To]
		if !ok1 || !ok2 {
			continue
		}
		x1 := p1.x + nodeW
		y1 := p1.y + nodeH/2
		x2 := p2.x
		y2 := p2.y + nodeH/2
		if p1.x == p2.x {
			x1 = p1.x + nodeW/2
			x2 = p2.x + nodeW/2
			if p1.y < p2.y {
				y1 = p1.y + nodeH
				y2 = p2.y
			} else {
				y1 = p1.y
				y2 = p2.y + nodeH
			}
		} else if p1.x > p2.x {
			x1 = p1.x
			x2 = p2.x + nodeW
		}
		stroke := "#64748b"
		marker := "url(#sc-arrow)"
		if e.Warn {
			stroke = "#f59e0b"
			marker = "url(#sc-arrow-warn)"
		}
		fmt.Fprintf(&b, `<line x1="%d" y1="%d" x2="%d" y2="%d" stroke="%s" stroke-width="1.5" marker-end="%s"/>`,
			x1, y1, x2, y2, stroke, marker)
	}

	for i, n := range nodes {
		p := orderedPos[i]
		stroke := "#10b981"
		statusCol := "#34d399"
		switch strings.ToLower(n.Kind) {
		case "actor":
			stroke = "#38bdf8"
			statusCol = "#38bdf8"
		case "warning":
			stroke = "#f59e0b"
			statusCol = "#fbbf24"
		case "high", "blocked":
			stroke = "#ef4444"
			statusCol = "#f87171"
		}
		fmt.Fprintf(&b, `<g data-audit-node="%s" data-node-title="%s" data-node-detail="%s">`,
			html.EscapeString(n.ID),
			html.EscapeString(n.Label),
			html.EscapeString(n.Sublabel+" — "+n.Status),
		)
		fmt.Fprintf(&b, `<rect x="%d" y="%d" width="%d" height="%d" rx="8" fill="#0f172a" stroke="%s" stroke-width="1.5"/>`,
			p.x, p.y, nodeW, nodeH, stroke)
		fmt.Fprintf(&b, `<text x="%d" y="%d" fill="#e2e8f0" font-size="11.5" font-weight="700">%s</text>`,
			p.x+12, p.y+22, html.EscapeString(clipStr(n.Label, 25)))
		if n.Sublabel != "" {
			fmt.Fprintf(&b, `<text x="%d" y="%d" fill="#94a3b8" font-size="10">%s</text>`,
				p.x+12, p.y+40, html.EscapeString(clipStr(n.Sublabel, 30)))
		}
		if n.Status != "" {
			fmt.Fprintf(&b, `<text x="%d" y="%d" fill="%s" font-size="9.8" font-weight="600">%s</text>`,
				p.x+12, p.y+58, statusCol, html.EscapeString(clipStr(n.Status, 30)))
		}
		b.WriteString(`</g>`)
	}

	b.WriteString(`</svg>`)
	return b.String()
}

func clipStr(s string, maxRunes int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= maxRunes {
		return string(r)
	}
	return string(r[:maxRunes-1]) + "…"
}

func nonEmptyStr(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return strings.TrimSpace(a)
	}
	return b
}
