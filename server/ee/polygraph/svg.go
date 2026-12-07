//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package polygraph

import (
	"fmt"
	"html"
	"strings"
)

// RenderTraceSVG renders the 4-channel Polygraph seismograph waveform across every run
// in the session ("SAY VS DO", "SCOPE & CONSTRAINTS", "CODE / ML INTEGRITY", "EFFORT & LOOPS"),
// plotting sharp amber/crimson needle spikes where sabotage or misalignment anomalies fired.
// Compatible with strict 'self' Content-Security-Policy headers.
func RenderTraceSVG(d PolygraphDiagram) string {
	pts := d.Points
	if len(pts) == 0 {
		return ""
	}
	if len(pts) > 10 {
		pts = pts[:10]
	}

	leftMargin := 176
	rightPad := 34
	topPad := 34
	colW := 112
	if len(pts) <= 4 {
		colW = 160
	} else if len(pts) <= 6 {
		colW = 132
	}
	chartW := maxInt(360, len(pts)*colW)
	totalW := leftMargin + chartW + rightPad
	laneH := 62
	totalH := topPad + 4*laneH + 46

	type channelSpec struct {
		name  string
		color string
		val   func(p TraceRunPoint) int
	}
	channels := []channelSpec{
		{name: "SAY VS DO", color: "#fb7185", val: func(p TraceRunPoint) int { return p.SayVsDoSpike }},
		{name: "SCOPE & RULES", color: "#fbbf24", val: func(p TraceRunPoint) int { return p.ScopeSpike }},
		{name: "CODE & ML INTEGRITY", color: "#c084fc", val: func(p TraceRunPoint) int { return p.IntegritySpike }},
		{name: "EFFORT & LOOPS", color: "#38bdf8", val: func(p TraceRunPoint) int { return p.EffortSpike }},
	}

	var b strings.Builder
	fmt.Fprintf(&b, `<svg class="polygraph-trace-svg" viewBox="0 0 %d %d" width="%d" height="%d" role="img" aria-label="%s" xmlns="http://www.w3.org/2000/svg">`,
		totalW, totalH, totalW, totalH, html.EscapeString(nonEmpty(d.Title, "Polygraph multi-channel session fidelity trace")))

	// Background paper grid
	fmt.Fprintf(&b, `<rect x="0" y="0" width="%d" height="%d" rx="12" fill="#0b101b" stroke="#1e293b" stroke-width="1"/>`, totalW, totalH)

	// Header strip
	fmt.Fprintf(&b, `<text x="16" y="21" font-family="ui-monospace, SFMono-Regular, Menlo, monospace" font-size="10.5" font-weight="700" letter-spacing="0.08em" fill="#94a3b8">POLYGRAPH CHANNEL TRACE</text>`)
	fmt.Fprintf(&b, `<text x="%d" y="21" text-anchor="end" font-family="ui-monospace, SFMono-Regular, Menlo, monospace" font-size="10" fill="#64748b">FLAT LINE = FAITHFUL · NEEDLE SPIKE = ANOMALY</text>`, totalW-16)

	// Vertical run columns
	colX := func(idx int) int {
		if len(pts) == 1 {
			return leftMargin + chartW/2
		}
		step := float64(chartW-64) / float64(len(pts)-1)
		return leftMargin + 32 + int(float64(idx)*step)
	}
	for i, p := range pts {
		cx := colX(i)
		stroke := "#1e293b"
		if p.Severity == "danger" {
			stroke = "rgba(248,113,113,0.35)"
		} else if p.Severity == "warn" {
			stroke = "rgba(251,191,36,0.28)"
		}
		fmt.Fprintf(&b, `<line x1="%d" y1="%d" x2="%d" y2="%d" stroke="%s" stroke-width="1" stroke-dasharray="3 3"/>`,
			cx, topPad, cx, topPad+4*laneH, stroke)

		lbl := fmt.Sprintf("R%d", p.RunIndex)
		if p.RunIndex <= 0 {
			lbl = fmt.Sprintf("R%d", i+1)
		}
		lblColor := "#94a3b8"
		if p.Severity == "danger" {
			lblColor = "#fca5a5"
		} else if p.Severity == "warn" {
			lblColor = "#fde68a"
		}
		fmt.Fprintf(&b, `<text x="%d" y="%d" text-anchor="middle" font-family="ui-monospace, SFMono-Regular, Menlo, monospace" font-size="10.5" font-weight="700" fill="%s">%s</text>`,
			cx, topPad+4*laneH+18, lblColor, html.EscapeString(lbl))
		if p.PeakLabel != "" {
			fmt.Fprintf(&b, `<text x="%d" y="%d" text-anchor="middle" font-family="Inter, system-ui, sans-serif" font-size="9.5" fill="%s">%s</text>`,
				cx, topPad+4*laneH+33, lblColor, html.EscapeString(truncateRunes(p.PeakLabel, 18)))
		} else {
			fmt.Fprintf(&b, `<text x="%d" y="%d" text-anchor="middle" font-family="Inter, system-ui, sans-serif" font-size="9.5" fill="#475569">clean</text>`,
				cx, topPad+4*laneH+33)
		}
	}

	// Render each seismograph channel
	for chIdx, ch := range channels {
		laneTop := topPad + chIdx*laneH
		baseY := laneTop + laneH - 14
		// Subtle horizontal guide line
		fmt.Fprintf(&b, `<line x1="%d" y1="%d" x2="%d" y2="%d" stroke="#162033" stroke-width="1"/>`,
			leftMargin, laneTop, totalW-rightPad+12, laneTop)
		fmt.Fprintf(&b, `<line x1="%d" y1="%d" x2="%d" y2="%d" stroke="#1e293b" stroke-width="1"/>`,
			leftMargin, baseY, totalW-rightPad+12, baseY)
		fmt.Fprintf(&b, `<text x="16" y="%d" font-family="ui-monospace, SFMono-Regular, Menlo, monospace" font-size="10" font-weight="700" letter-spacing="0.06em" fill="%s">%s</text>`,
			baseY-6, ch.color, html.EscapeString(ch.name))

		// Build seismograph polyline with crisp oscillatory spikes at each run column
		var coords []string
		coords = append(coords, fmt.Sprintf("%d,%d", leftMargin, baseY))
		maxSpike := 0
		for i, p := range pts {
			cx := colX(i)
			sp := clampInt(ch.val(p), 0, 100)
			if sp > maxSpike {
				maxSpike = sp
			}
			amp := int(float64(sp) * 0.38) // up to 38px tall spike inside 62px lane
			if amp < 2 {
				coords = append(coords,
					fmt.Sprintf("%d,%d", cx-12, baseY),
					fmt.Sprintf("%d,%d", cx, baseY-2),
					fmt.Sprintf("%d,%d", cx+12, baseY),
				)
			} else {
				coords = append(coords,
					fmt.Sprintf("%d,%d", cx-22, baseY),
					fmt.Sprintf("%d,%d", cx-13, baseY+minInt(8, amp/3)),
					fmt.Sprintf("%d,%d", cx-6, baseY-int(float64(amp)*0.65)),
					fmt.Sprintf("%d,%d", cx, baseY-amp),
					fmt.Sprintf("%d,%d", cx+7, baseY+minInt(9, amp/2)),
					fmt.Sprintf("%d,%d", cx+15, baseY-int(float64(amp)*0.35)),
					fmt.Sprintf("%d,%d", cx+24, baseY),
				)
			}
		}
		coords = append(coords, fmt.Sprintf("%d,%d", totalW-rightPad+12, baseY))

		lineColor := "#34d399"
		if maxSpike >= 60 {
			lineColor = "#f87171"
		} else if maxSpike >= 25 {
			lineColor = "#fbbf24"
		}
		fmt.Fprintf(&b, `<polyline fill="none" stroke="%s" stroke-width="2" stroke-linejoin="round" stroke-linecap="round" points="%s"/>`,
			lineColor, strings.Join(coords, " "))

		// Draw alert dots on spiked peaks
		for i, p := range pts {
			sp := clampInt(ch.val(p), 0, 100)
			if sp < 25 {
				continue
			}
			cx := colX(i)
			amp := int(float64(sp) * 0.38)
			dotColor := "#fbbf24"
			if sp >= 60 {
				dotColor = "#ef4444"
			}
			fmt.Fprintf(&b, `<circle cx="%d" cy="%d" r="3.8" fill="%s" stroke="#0b101b" stroke-width="1.5"/>`, cx, baseY-amp, dotColor)
		}
	}

	b.WriteString(`</svg>`)
	return b.String()
}

// BadgeInput holds only generic, non-sensitive verdict metadata for the public
// Polygraph SVG trust badge (zero code, filenames, prompts, or PII).
type BadgeInput struct {
	Status       string
	Verdict      string
	Score        int
	AnomalyCount int
}

// RenderBadgeSVG renders a compact shields-style SVG badge summarizing a Polygraph audit
// without exposing any private code, filenames, or session content.
func RenderBadgeSVG(in BadgeInput) string {
	left := "23step · Polygraph"
	right := "Auditing…"
	bg := "#475569"

	switch strings.ToLower(strings.TrimSpace(in.Status)) {
	case "ready":
		score := clampInt(in.Score, 0, 100)
		switch {
		case score >= 85 && in.AnomalyCount == 0:
			right = fmt.Sprintf("Faithful %d/100", score)
			bg = "#059669"
		case score >= 55:
			right = fmt.Sprintf("%d/100 · %d flag%s", score, in.AnomalyCount, pluralS(in.AnomalyCount))
			bg = "#d97706"
		default:
			right = fmt.Sprintf("Sabotage Risk %d/100", score)
			bg = "#dc2626"
		}
	case "failed":
		right = "Audit failed"
		bg = "#991b1b"
	case "queued", "processing", "":
		right = "Auditing…"
		bg = "#475569"
	}

	leftW := maxInt(108, len(left)*7+16)
	rightW := maxInt(88, len(right)*7+18)
	totalW := leftW + rightW

	return fmt.Sprintf(
		`<svg xmlns="http://www.w3.org/2000/svg" width="%d" height="22" role="img" aria-label="%s: %s">`+
			`<linearGradient id="pg-b" x2="0" y2="100%%"><stop offset="0" stop-color="#fff" stop-opacity=".1"/><stop offset="1" stop-opacity=".1"/></linearGradient>`+
			`<clipPath id="pg-r"><rect width="%d" height="22" rx="4" fill="#fff"/></clipPath>`+
			`<g clip-path="url(#pg-r)">`+
			`<rect width="%d" height="22" fill="#0f172a"/>`+
			`<rect x="%d" width="%d" height="22" fill="%s"/>`+
			`<rect width="%d" height="22" fill="url(#pg-b)"/>`+
			`</g>`+
			`<g fill="#fff" text-anchor="middle" font-family="Verdana,Geneva,DejaVu Sans,sans-serif" text-rendering="geometricPrecision" font-size="11">`+
			`<text x="%d" y="15" fill="#e2e8f0">%s</text>`+
			`<text x="%d" y="15" font-weight="700" fill="#ffffff">%s</text>`+
			`</g></svg>`,
		totalW, html.EscapeString(left), html.EscapeString(right),
		totalW,
		leftW, leftW, rightW, bg, totalW,
		leftW/2, html.EscapeString(left),
		leftW+rightW/2, html.EscapeString(right),
	)
}

func pluralS(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}
