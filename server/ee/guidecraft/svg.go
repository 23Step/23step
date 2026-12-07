//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package guidecraft

import (
	"fmt"
	"html"
	"strings"
)

// RenderFlowSVG renders a responsive, interactive horizontal user-journey SVG
// mapping each GuideCraft step so readers can click any node to jump straight to that step.
func RenderFlowSVG(fd FlowDiagram) string {
	nodes := fd.Nodes
	if len(nodes) == 0 {
		return ""
	}
	if len(nodes) > 8 {
		nodes = nodes[:8]
	}

	const (
		boxW  = 176
		boxH  = 74
		gapX  = 38
		padX  = 24
		padY  = 22
		viewH = boxH + padY*2
	)
	viewW := padX*2 + len(nodes)*boxW + (len(nodes)-1)*gapX

	var b strings.Builder
	fmt.Fprintf(&b, `<svg class="guidecraft-diagram-svg" viewBox="0 0 %d %d" width="%d" height="%d" role="img" aria-label="%s" xmlns="http://www.w3.org/2000/svg">`,
		viewW, viewH, viewW, viewH, html.EscapeString(nonEmptySVG(fd.Title, "Product Walkthrough Journey")))
	b.WriteString(`<defs>`)
	b.WriteString(`<marker id="gc-arrow" viewBox="0 0 10 10" refX="8" refY="5" markerWidth="6" markerHeight="6" orient="auto-start-reverse"><path d="M 0 1.5 L 8.5 5 L 0 8.5 z" fill="#38bdf8"/></marker>`)
	b.WriteString(`</defs>`)

	for i, nd := range nodes {
		x := padX + i*(boxW+gapX)
		y := padY

		stroke := "#38bdf8"
		fill := "#0b1324"
		badgeBg := "#0f2942"
		badgeText := "#7dd3fc"
		switch nd.Kind {
		case "start":
			stroke = "#a78bfa"
			badgeBg = "#271b4b"
			badgeText = "#ddd6fe"
		case "verify", "done":
			stroke = "#34d399"
			badgeBg = "#0a2e26"
			badgeText = "#6ee7b7"
		}

		if i < len(nodes)-1 {
			x1 := x + boxW + 3
			x2 := x + boxW + gapX - 5
			cy := y + boxH/2
			fmt.Fprintf(&b, `<line x1="%d" y1="%d" x2="%d" y2="%d" stroke="#38bdf8" stroke-width="1.8" stroke-dasharray="4 3" marker-end="url(#gc-arrow)"/>`,
				x1, cy, x2, cy)
		}

		stepNum := nd.StepNumber
		if stepNum <= 0 {
			stepNum = i + 1
		}
		fmt.Fprintf(&b, `<g data-guide-node="%d" data-node-title="%s" data-node-detail="%s">`,
			stepNum,
			html.EscapeString(nd.Label),
			html.EscapeString(nd.Sublabel),
		)
		fmt.Fprintf(&b, `<rect x="%d" y="%d" width="%d" height="%d" rx="11" fill="%s" stroke="%s" stroke-width="1.5"/>`,
			x, y, boxW, boxH, fill, stroke)
		fmt.Fprintf(&b, `<rect x="%d" y="%d" width="52" height="18" rx="9" fill="%s"/>`,
			x+10, y+9, badgeBg)
		fmt.Fprintf(&b, `<text x="%d" y="%d" text-anchor="middle" fill="%s" font-family="ui-monospace, SFMono-Regular, Menlo, monospace" font-size="10" font-weight="700">STEP %d</text>`,
			x+36, y+21, badgeText, stepNum)
		fmt.Fprintf(&b, `<text x="%d" y="%d" fill="#f8fafc" font-family="system-ui, -apple-system, sans-serif" font-size="12" font-weight="650">%s</text>`,
			x+10, y+43, html.EscapeString(clipSVGRunes(nd.Label, 23)))
		fmt.Fprintf(&b, `<text x="%d" y="%d" fill="#94a3b8" font-family="ui-monospace, SFMono-Regular, Menlo, monospace" font-size="10">%s</text>`,
			x+10, y+60, html.EscapeString(clipSVGRunes(nd.Sublabel, 25)))
		b.WriteString(`</g>`)
	}

	b.WriteString(`</svg>`)
	return b.String()
}

func nonEmptySVG(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return strings.TrimSpace(a)
	}
	return b
}

func clipSVGRunes(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	runes := []rune(s)
	if len(runes) <= maxLen {
		return s
	}
	return string(runes[:maxLen-1]) + "…"
}
