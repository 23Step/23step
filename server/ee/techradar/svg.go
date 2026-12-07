//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package techradar

import (
	"fmt"
	"hash/fnv"
	"html"
	"math"
	"sort"
	"strings"

	"github.com/23Step/23step/server/internal/tenant"
)

// PlottedBlip holds deterministic polar & SVG Cartesian coordinates for one blip on the Sonar Radar.
type PlottedBlip struct {
	Index        int     `json:"index"`
	TechKey      string  `json:"tech_key"`
	Name         string  `json:"name"`
	Quadrant     string  `json:"quadrant"`
	Ring         string  `json:"ring"`
	PreviousRing string  `json:"previous_ring,omitempty"`
	Movement     string  `json:"movement"`
	Confidence   int     `json:"confidence"`
	MigratingTo  string  `json:"migrating_to,omitempty"`
	SessionCount int     `json:"session_count"`
	AngleDeg     float64 `json:"angle_deg"`
	Radius       float64 `json:"radius"`
	X            float64 `json:"x"`
	Y            float64 `json:"y"`
	PrevX        float64 `json:"prev_x,omitempty"`
	PrevY        float64 `json:"prev_y,omitempty"`
	HasVector    bool    `json:"has_vector,omitempty"`
}

const (
	sonarSize   = 680.0
	sonarCenter = 340.0
	sonarMaxR   = 292.0
)

func ringBandBounds(ring string) (innerR, outerR float64) {
	switch tenant.NormalizeRadarRing(ring) {
	case RingAdopted:
		return 18, 88
	case RingTesting:
		return 94, 150
	case RingPrototyping:
		return 156, 206
	case RingMigrating:
		return 212, 254
	case RingHold:
		return 260, 290
	default:
		return 156, 206
	}
}

func quadrantAngleBounds(quad string) (startDeg, endDeg float64) {
	// Standard mathematical degrees converted via (cos, sin) in SVG space:
	// Q1 (top-right: -82..-8), Q2 (top-left: -172..-98), Q3 (bottom-left: 98..172), Q4 (bottom-right: 8..82)
	switch tenant.NormalizeRadarQuadrant(quad) {
	case QuadLanguages: // Top-Left
		return 192, 258
	case QuadData: // Top-Right
		return 282, 348
	case QuadPlatforms: // Bottom-Left
		return 102, 168
	case QuadTools: // Bottom-Right
		return 12, 78
	default:
		return 192, 258
	}
}

func hashUnit(seed string) float64 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(seed))
	return float64(h.Sum32()%10000) / 10000.0
}

// LayoutSonarBlips computes collision-avoiding polar coordinates for blips across all 4 quadrants & 5 rings.
func LayoutSonarBlips(blips []PlottedBlip) []PlottedBlip {
	out := make([]PlottedBlip, len(blips))
	copy(out, blips)

	// Group by (quadrant, ring) so multiple blips in the same sector spread evenly across the arc.
	type bucketKey struct {
		quad string
		ring string
	}
	buckets := map[bucketKey][]int{}
	for i := range out {
		out[i].Quadrant = tenant.NormalizeRadarQuadrant(out[i].Quadrant)
		out[i].Ring = tenant.NormalizeRadarRing(out[i].Ring)
		bk := bucketKey{quad: out[i].Quadrant, ring: out[i].Ring}
		buckets[bk] = append(buckets[bk], i)
	}

	for bk, idxs := range buckets {
		sort.Slice(idxs, func(a, b int) bool {
			return out[idxs[a]].TechKey < out[idxs[b]].TechKey
		})
		a0, a1 := quadrantAngleBounds(bk.quad)
		r0, r1 := ringBandBounds(bk.ring)
		n := len(idxs)
		for pos, idx := range idxs {
			b := &out[idx]
			if b.Index == 0 {
				b.Index = idx + 1
			}
			// Even angular slot + deterministic subtle jitter
			slotSpan := (a1 - a0) / float64(n)
			jitterA := (hashUnit(b.TechKey+":a") - 0.5) * math.Min(slotSpan*0.45, 9.0)
			deg := a0 + slotSpan*(float64(pos)+0.5) + jitterA

			// Stagger radius across odd/even slots so adjacent labels never collide
			rFrac := 0.32 + 0.42*hashUnit(b.TechKey+":r")
			if n > 2 {
				if pos%2 == 0 {
					rFrac = 0.28 + 0.22*hashUnit(b.TechKey+":r")
				} else {
					rFrac = 0.58 + 0.24*hashUnit(b.TechKey+":r")
				}
			}
			rad := r0 + (r1-r0)*rFrac
			radAngle := deg * math.Pi / 180.0

			b.AngleDeg = deg
			b.Radius = rad
			b.X = sonarCenter + rad*math.Cos(radAngle)
			b.Y = sonarCenter + rad*math.Sin(radAngle)

			if b.PreviousRing != "" && tenant.NormalizeRadarRing(b.PreviousRing) != b.Ring {
				pr0, pr1 := ringBandBounds(b.PreviousRing)
				prevR := (pr0 + pr1) * 0.5
				b.PrevX = sonarCenter + prevR*math.Cos(radAngle)
				b.PrevY = sonarCenter + prevR*math.Sin(radAngle)
				b.HasVector = true
			}
		}
	}

	// Deterministic collision-relaxation pass so neighboring blip labels across rings never overlap.
	for iter := 0; iter < 10; iter++ {
		for i := 0; i < len(out); i++ {
			for j := i + 1; j < len(out); j++ {
				if out[i].Quadrant != out[j].Quadrant {
					continue
				}
				dx := out[j].X - out[i].X
				dy := out[j].Y - out[i].Y
				if math.Abs(dy) < 16.0 && math.Abs(dx) < 92.0 {
					shift := (16.5 - math.Abs(dy)) * 0.52
					if dy >= 0 {
						out[i].Y -= shift
						out[j].Y += shift
					} else {
						out[i].Y += shift
						out[j].Y -= shift
					}
				}
			}
		}
		// Keep relaxed blips comfortably away from orthogonal quadrant crosshairs
		for i := range out {
			if math.Abs(out[i].X-sonarCenter) < 18 {
				if out[i].Quadrant == QuadLanguages || out[i].Quadrant == QuadPlatforms {
					out[i].X = sonarCenter - 20
				} else {
					out[i].X = sonarCenter + 20
				}
			}
			if math.Abs(out[i].Y-sonarCenter) < 16 {
				if out[i].Quadrant == QuadLanguages || out[i].Quadrant == QuadData {
					out[i].Y = sonarCenter - 18
				} else {
					out[i].Y = sonarCenter + 18
				}
			}
		}
	}
	return out
}

func ringColorHex(ring string) string {
	switch tenant.NormalizeRadarRing(ring) {
	case RingAdopted:
		return "#34d399" // Emerald sonar core
	case RingTesting:
		return "#38bdf8" // Cyan verification ring
	case RingPrototyping:
		return "#a78bfa" // Violet prototype ring
	case RingMigrating:
		return "#fbbf24" // Amber active migration ring
	case RingHold:
		return "#fb7185" // Rose hold/deprecation ring
	default:
		return "#38bdf8"
	}
}

// RenderSonarRadarSVG renders an interactive, self-contained tactical Sonar Radar SVG.
func RenderSonarRadarSVG(blips []PlottedBlip, activeKey string) string {
	laidOut := LayoutSonarBlips(blips)
	byKey := make(map[string]PlottedBlip, len(laidOut))
	byNameLower := make(map[string]PlottedBlip, len(laidOut))
	for _, b := range laidOut {
		byKey[b.TechKey] = b
		byNameLower[strings.ToLower(b.Name)] = b
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, `<svg class="tr-sonar-svg" id="tr-sonar-svg" viewBox="0 0 %.0f %.0f" role="img" aria-label="Company Technology Sonar Radar">`, sonarSize, sonarSize)
	sb.WriteString(`<defs>
<radialGradient id="tr-sonar-bg" cx="50%" cy="50%" r="52%">
  <stop offset="0%" stop-color="#0a262e"/>
  <stop offset="58%" stop-color="#071923"/>
  <stop offset="100%" stop-color="#040e15"/>
</radialGradient>
<linearGradient id="tr-sweep-grad" x1="0%" y1="0%" x2="100%" y2="35%">
  <stop offset="0%" stop-color="#34d399" stop-opacity="0.34"/>
  <stop offset="55%" stop-color="#22d3ee" stop-opacity="0.09"/>
  <stop offset="100%" stop-color="#22d3ee" stop-opacity="0"/>
</linearGradient>
<filter id="tr-glow" x="-40%" y="-40%" width="180%" height="180%">
  <feGaussianBlur stdDeviation="2.6" result="blur"/>
  <feMerge><feMergeNode in="blur"/><feMergeNode in="SourceGraphic"/></feMerge>
</filter>
</defs>`)

	// Outer bezel + deep-ocean sonar screen
	fmt.Fprintf(&sb, `<circle cx="%.0f" cy="%.0f" r="312" fill="#041017" stroke="#164e63" stroke-width="1.5"/>`, sonarCenter, sonarCenter)
	fmt.Fprintf(&sb, `<circle cx="%.0f" cy="%.0f" r="%.0f" fill="url(#tr-sonar-bg)" stroke="#0e7490" stroke-width="1.6"/>`, sonarCenter, sonarCenter, sonarMaxR)

	// Degree compass ticks around the perimeter
	for deg := 0; deg < 360; deg += 10 {
		rad := float64(deg) * math.Pi / 180.0
		inner := sonarMaxR
		outer := sonarMaxR + 6
		stroke := "#155e75"
		sw := "1"
		if deg%30 == 0 {
			outer = sonarMaxR + 11
			stroke = "#22d3ee"
			sw = "1.3"
		}
		x1 := sonarCenter + inner*math.Cos(rad)
		y1 := sonarCenter + inner*math.Sin(rad)
		x2 := sonarCenter + outer*math.Cos(rad)
		y2 := sonarCenter + outer*math.Sin(rad)
		fmt.Fprintf(&sb, `<line x1="%.1f" y1="%.1f" x2="%.1f" y2="%.1f" stroke="%s" stroke-width="%s" opacity="0.65"/>`, x1, y1, x2, y2, stroke, sw)
	}

	// 5 Concentric Sonar Range Rings (outer to inner)
	rings := []struct {
		r     float64
		label string
		color string
	}{
		{290, "HOLD", "#fb7185"},
		{254, "MIGRATING", "#fbbf24"},
		{206, "PROTOTYPING", "#a78bfa"},
		{150, "TESTING", "#38bdf8"},
		{88, "ADOPTED", "#34d399"},
	}
	for _, rg := range rings {
		fmt.Fprintf(&sb, `<circle cx="%.0f" cy="%.0f" r="%.0f" fill="none" stroke="%s" stroke-opacity="0.26" stroke-width="1.2" stroke-dasharray="4 4"/>`,
			sonarCenter, sonarCenter, rg.r, rg.color)
		fmt.Fprintf(&sb, `<text x="%.0f" y="%.1f" text-anchor="middle" fill="%s" fill-opacity="0.78" font-size="9" font-weight="700" letter-spacing="1.4">%s</text>`,
			sonarCenter, sonarCenter-rg.r+11, rg.color, rg.label)
	}

	// Orthogonal Quadrant Crosshairs
	fmt.Fprintf(&sb, `<line x1="%.0f" y1="%.0f" x2="%.0f" y2="%.0f" stroke="#22d3ee" stroke-opacity="0.28" stroke-width="1.2"/>`,
		sonarCenter-sonarMaxR, sonarCenter, sonarCenter+sonarMaxR, sonarCenter)
	fmt.Fprintf(&sb, `<line x1="%.0f" y1="%.0f" x2="%.0f" y2="%.0f" stroke="#22d3ee" stroke-opacity="0.28" stroke-width="1.2"/>`,
		sonarCenter, sonarCenter-sonarMaxR, sonarCenter, sonarCenter+sonarMaxR)
	fmt.Fprintf(&sb, `<circle cx="%.0f" cy="%.0f" r="4" fill="#34d399" opacity="0.85"/>`, sonarCenter, sonarCenter)

	// Corner Quadrant Labels
	sb.WriteString(`<text x="28" y="32" fill="#94a3b8" font-size="10.5" font-weight="700" letter-spacing="0.8">LANGUAGES &amp; FRAMEWORKS</text>`)
	sb.WriteString(`<text x="652" y="32" text-anchor="end" fill="#94a3b8" font-size="10.5" font-weight="700" letter-spacing="0.8">DATA &amp; MESSAGING</text>`)
	sb.WriteString(`<text x="28" y="660" fill="#94a3b8" font-size="10.5" font-weight="700" letter-spacing="0.8">PLATFORMS, CLOUD &amp; AI</text>`)
	sb.WriteString(`<text x="652" y="660" text-anchor="end" fill="#94a3b8" font-size="10.5" font-weight="700" letter-spacing="0.8">TOOLING, TESTING &amp; QA</text>`)

	// Rotating Sonar Sweep Wedge
	wRad := sonarMaxR
	wx := sonarCenter + wRad*math.Cos(-0.62)
	wy := sonarCenter + wRad*math.Sin(-0.62)
	fmt.Fprintf(&sb, `<g class="tr-sonar-beam" id="tr-sonar-beam" style="transform-origin: %.0fpx %.0fpx">`, sonarCenter, sonarCenter)
	fmt.Fprintf(&sb, `<path d="M %.0f %.0f L %.0f %.0f A %.0f %.0f 0 0 0 %.1f %.1f Z" fill="url(#tr-sweep-grad)"/>`,
		sonarCenter, sonarCenter, sonarCenter+wRad, sonarCenter, wRad, wRad, wx, wy)
	fmt.Fprintf(&sb, `<line x1="%.0f" y1="%.0f" x2="%.0f" y2="%.0f" stroke="#34d399" stroke-width="1.8" stroke-opacity="0.85"/>`,
		sonarCenter, sonarCenter, sonarCenter+wRad, sonarCenter)
	sb.WriteString(`</g>`)

	// Migration Arcs (FromBlip ⇢ ToBlip) and Ring Movement Tails (PrevX,PrevY -> X,Y)
	sb.WriteString(`<g class="tr-sonar-vectors">`)
	for _, b := range laidOut {
		col := ringColorHex(b.Ring)
		if b.HasVector {
			fmt.Fprintf(&sb, `<line x1="%.1f" y1="%.1f" x2="%.1f" y2="%.1f" stroke="%s" stroke-width="1.5" stroke-dasharray="3 3" opacity="0.72" data-tr-vec="%s"/>`,
				b.PrevX, b.PrevY, b.X, b.Y, col, html.EscapeString(b.TechKey))
			fmt.Fprintf(&sb, `<circle cx="%.1f" cy="%.1f" r="2.6" fill="none" stroke="%s" stroke-width="1.2" opacity="0.65" data-tr-vec="%s"/>`,
				b.PrevX, b.PrevY, col, html.EscapeString(b.TechKey))
		}
		if b.MigratingTo != "" {
			target, ok := byKey[NormalizeTechKey(b.MigratingTo)]
			if !ok {
				target, ok = byNameLower[strings.ToLower(strings.TrimSpace(b.MigratingTo))]
			}
			if ok && target.TechKey != b.TechKey {
				mx := (b.X+target.X)*0.5 + (sonarCenter-(b.Y+target.Y)*0.5)*0.18
				my := (b.Y+target.Y)*0.5 + ((b.X+target.X)*0.5-sonarCenter)*0.18
				fmt.Fprintf(&sb, `<path d="M %.1f %.1f Q %.1f %.1f %.1f %.1f" fill="none" stroke="#fbbf24" stroke-width="1.7" stroke-dasharray="5 4" opacity="0.82" data-tr-arc-from="%s" data-tr-arc-to="%s"/>`,
					b.X, b.Y, mx, my, target.X, target.Y, html.EscapeString(b.TechKey), html.EscapeString(target.TechKey))
			}
		}
	}
	sb.WriteString(`</g>`)

	// Interactive Blip Nodes
	sb.WriteString(`<g class="tr-sonar-blips">`)
	for _, b := range laidOut {
		col := ringColorHex(b.Ring)
		isActive := activeKey != "" && strings.EqualFold(activeKey, b.TechKey)
		cls := "tr-blip-node"
		if isActive {
			cls += " is-selected"
		}
		if b.Movement == "new" {
			cls += " is-new"
		}
		fmt.Fprintf(&sb, `<g class="%s" tabindex="0" role="button" aria-label="%s (%s, %s)" data-blip-key="%s" data-quadrant="%s" data-ring="%s" data-movement="%s" transform="translate(%.1f,%.1f)">`,
			cls,
			html.EscapeString(b.Name),
			html.EscapeString(RingLabel(b.Ring)),
			html.EscapeString(QuadrantLabel(b.Quadrant)),
			html.EscapeString(b.TechKey),
			html.EscapeString(b.Quadrant),
			html.EscapeString(b.Ring),
			html.EscapeString(b.Movement),
			b.X, b.Y,
		)
		// Sonar ping halo + selection reticle
		fmt.Fprintf(&sb, `<circle class="tr-blip-reticle" cx="0" cy="0" r="15" fill="none" stroke="%s" stroke-width="1.5" stroke-dasharray="3 2"/>`, col)
		if b.Movement == "new" || b.Movement == "promoted" || b.Movement == "migrating" {
			fmt.Fprintf(&sb, `<circle class="tr-blip-ping" cx="0" cy="0" r="11" fill="none" stroke="%s" stroke-width="1.2" opacity="0.55"/>`, col)
		}

		switch b.Movement {
		case "new":
			// Delta triangle for newly discovered technologies
			fmt.Fprintf(&sb, `<polygon points="0,-8.5 7.8,6.2 -7.8,6.2" fill="%s" stroke="#041017" stroke-width="1.3" filter="url(#tr-glow)"/>`, col)
		case "promoted":
			// Diamond glyph for inward ring promotions
			fmt.Fprintf(&sb, `<polygon points="0,-8.5 8.5,0 0,8.5 -8.5,0" fill="%s" stroke="#041017" stroke-width="1.3" filter="url(#tr-glow)"/>`, col)
		default:
			rDot := 6.8
			if b.SessionCount >= 3 {
				rDot = 8.0
			}
			fmt.Fprintf(&sb, `<circle cx="0" cy="0" r="%.1f" fill="%s" stroke="#041017" stroke-width="1.4" filter="url(#tr-glow)"/>`, rDot, col)
		}

		labelX := 11.0
		anchor := "start"
		if b.Quadrant == QuadLanguages || b.Quadrant == QuadPlatforms {
			// Left quadrants: anchor text to the left of the blip when close to the vertical centerline so it never crosses into right quadrants.
			if b.X > sonarCenter-115 {
				labelX = -11.0
				anchor = "end"
			}
		} else if b.X > sonarCenter+125 {
			labelX = -11.0
			anchor = "end"
		}
		shortName := b.Name
		if len(shortName) > 20 {
			shortName = shortName[:19] + "…"
		}
		fmt.Fprintf(&sb, `<text x="%.1f" y="3.5" text-anchor="%s" fill="#e2e8f0" font-size="10.5" font-weight="600" class="tr-blip-label">%d · %s</text>`,
			labelX, anchor, b.Index, html.EscapeString(shortName))
		sb.WriteString(`</g>`)
	}
	sb.WriteString(`</g></svg>`)
	return sb.String()
}
