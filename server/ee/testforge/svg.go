//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package testforge

import (
	"fmt"
	"html"
	"strings"
)

// RenderDiagramSVG renders a self-contained inline SVG diagram mapping recorded
// 23step session signals through TestForge synthesis into runnable E2E & unit suites.
func RenderDiagramSVG(d TestForgeDiagram) string {
	signals := d.SignalNodes
	suites := d.SuiteNodes
	if len(signals) == 0 && len(suites) == 0 {
		return ""
	}
	rows := len(signals)
	if len(suites) > rows {
		rows = len(suites)
	}
	if rows < 2 {
		rows = 2
	}

	const (
		width    = 880
		padTop   = 54
		rowH     = 68
		boxW     = 236
		boxH     = 52
		leftX    = 28
		midX     = 342
		midW     = 196
		rightX   = 616
		padBot   = 26
	)
	height := padTop + rows*rowH + padBot
	centerY := padTop + (rows*rowH)/2 - 8

	var b strings.Builder
	fmt.Fprintf(&b, `<svg class="testforge-diagram-svg" viewBox="0 0 %d %d" width="%d" height="%d" role="img" aria-label="%s" xmlns="http://www.w3.org/2000/svg">`,
		width, height, width, height, html.EscapeString(nonEmpty(d.Title, "TestForge Session-to-Suite Flow")))
	b.WriteString(`<defs>`)
	b.WriteString(`<marker id="tf-arrow" viewBox="0 0 10 10" refX="8" refY="5" markerWidth="6" markerHeight="6" orient="auto-start-reverse"><path d="M 0 1 L 10 5 L 0 9 z" fill="#38bdf8"/></marker>`)
	b.WriteString(`<marker id="tf-arrow-ok" viewBox="0 0 10 10" refX="8" refY="5" markerWidth="6" markerHeight="6" orient="auto-start-reverse"><path d="M 0 1 L 10 5 L 0 9 z" fill="#34d399"/></marker>`)
	b.WriteString(`</defs>`)

	fmt.Fprintf(&b, `<rect x="0" y="0" width="%d" height="%d" rx="12" fill="#080d18" stroke="#1e293b"/>`, width, height)
	fmt.Fprintf(&b, `<text x="%d" y="30" fill="#94a3b8" font-family="ui-monospace, SFMono-Regular, Menlo, monospace" font-size="11" font-weight="700" letter-spacing="0.06em">RECORDED 23STEP SIGNALS</text>`, leftX+4)
	fmt.Fprintf(&b, `<text x="%d" y="30" fill="#38bdf8" font-family="ui-monospace, SFMono-Regular, Menlo, monospace" font-size="11" font-weight="700" letter-spacing="0.06em">SYNTHESIS ENGINE</text>`, midX+26)
	fmt.Fprintf(&b, `<text x="%d" y="30" fill="#6ee7b7" font-family="ui-monospace, SFMono-Regular, Menlo, monospace" font-size="11" font-weight="700" letter-spacing="0.06em">RUNNABLE TEST ARTIFACTS</text>`, rightX+4)

	// Center synthesis hub
	hubH := 86
	hubY := centerY - hubH/2
	if hubY < padTop {
		hubY = padTop
	}
	fmt.Fprintf(&b, `<rect x="%d" y="%d" width="%d" height="%d" rx="12" fill="#0f1b33" stroke="#38bdf8" stroke-width="1.6"/>`, midX, hubY, midW, hubH)
	fmt.Fprintf(&b, `<text x="%d" y="%d" text-anchor="middle" fill="#e0f2fe" font-family="system-ui, -apple-system, sans-serif" font-size="13.5" font-weight="700">TestForge Engine</text>`, midX+midW/2, hubY+34)
	fmt.Fprintf(&b, `<text x="%d" y="%d" text-anchor="middle" fill="#7dd3fc" font-family="ui-monospace, SFMono-Regular, Menlo, monospace" font-size="10.5">Flows + Diffs + Failures</text>`, midX+midW/2, hubY+54)
	fmt.Fprintf(&b, `<text x="%d" y="%d" text-anchor="middle" fill="#94a3b8" font-family="ui-monospace, SFMono-Regular, Menlo, monospace" font-size="10">Playwright · Cypress · Unit</text>`, midX+midW/2, hubY+71)

	hubMidY := hubY + hubH/2

	for i, n := range signals {
		y := padTop + i*rowH
		stroke, badgeFill := signalNodeColors(n.Kind)
		cy := y + boxH/2
		fmt.Fprintf(&b, `<path d="M %d %d C %d %d, %d %d, %d %d" fill="none" stroke="#38bdf8" stroke-width="1.4" stroke-dasharray="4 3" marker-end="url(#tf-arrow)"/>`,
			leftX+boxW, cy, leftX+boxW+42, cy, midX-42, hubMidY, midX-2, hubMidY)
		fmt.Fprintf(&b, `<rect x="%d" y="%d" width="%d" height="%d" rx="9" fill="%s" stroke="%s" stroke-width="1.3"/>`,
			leftX, y, boxW, boxH, badgeFill, stroke)
		fmt.Fprintf(&b, `<text x="%d" y="%d" fill="#f1f5f9" font-family="system-ui, -apple-system, sans-serif" font-size="12.5" font-weight="600">%s</text>`,
			leftX+12, y+22, html.EscapeString(clipSVGText(n.Label, 28)))
		fmt.Fprintf(&b, `<text x="%d" y="%d" fill="#94a3b8" font-family="ui-monospace, SFMono-Regular, Menlo, monospace" font-size="10.5">%s</text>`,
			leftX+12, y+39, html.EscapeString(clipSVGText(n.Sublabel, 33)))
	}

	for i, n := range suites {
		y := padTop + i*rowH
		stroke, badgeFill := suiteNodeColors(n.Kind)
		cy := y + boxH/2
		fmt.Fprintf(&b, `<path d="M %d %d C %d %d, %d %d, %d %d" fill="none" stroke="#34d399" stroke-width="1.5" marker-end="url(#tf-arrow-ok)"/>`,
			midX+midW, hubMidY, midX+midW+40, hubMidY, rightX-40, cy, rightX-2, cy)
		fmt.Fprintf(&b, `<rect x="%d" y="%d" width="%d" height="%d" rx="9" fill="%s" stroke="%s" stroke-width="1.4"/>`,
			rightX, y, boxW, boxH, badgeFill, stroke)
		fmt.Fprintf(&b, `<text x="%d" y="%d" fill="#ecfdf5" font-family="system-ui, -apple-system, sans-serif" font-size="12.5" font-weight="600">%s</text>`,
			rightX+12, y+22, html.EscapeString(clipSVGText(n.Label, 28)))
		fmt.Fprintf(&b, `<text x="%d" y="%d" fill="#a7f3d0" font-family="ui-monospace, SFMono-Regular, Menlo, monospace" font-size="10.5">%s</text>`,
			rightX+12, y+39, html.EscapeString(clipSVGText(n.Sublabel, 33)))
	}

	b.WriteString(`</svg>`)
	return b.String()
}

func signalNodeColors(kind string) (stroke, fill string) {
	switch kind {
	case "failure":
		return "#f87171", "#1f1218"
	case "browser":
		return "#38bdf8", "#0c1a2e"
	case "cli":
		return "#fbbf24", "#1c1810"
	default:
		return "#818cf8", "#11162b"
	}
}

func suiteNodeColors(kind string) (stroke, fill string) {
	switch kind {
	case "playwright":
		return "#34d399", "#0b221c"
	case "cypress":
		return "#2dd4bf", "#0b2122"
	default:
		return "#60a5fa", "#0d1b30"
	}
}

func clipSVGText(s string, maxRunes int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= maxRunes {
		return string(r)
	}
	return string(r[:maxRunes-1]) + "…"
}
