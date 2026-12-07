package prpreview

import (
	"fmt"
	"hash/fnv"
	"html"
	"math"
	"regexp"
	"strings"
)

// Tone controls semantic colors across headers, pills, borders, and badges.
type Tone string

const (
	ToneSafe     Tone = "safe"
	ToneWarn     Tone = "warn"
	ToneDanger   Tone = "danger"
	ToneInfo     Tone = "info"
	TonePending  Tone = "pending"
	ToneOnDemand Tone = "on_demand"
	TonePaused   Tone = "paused"
)

// Options controls privacy and rendering behavior for PR preview SVGs.
type Options struct {
	HidePaths bool
}

// PluginInput carries DB metadata and structured sections JSON for rendering a
// rich PR preview SVG card for any 23step Session Marketplace plugin.
type PluginInput struct {
	PluginID        string
	Status          string
	Title           string
	Subtitle        string
	Verdict         string
	Score           int
	ScoreSet        bool
	RunCount        int
	StepCount       int
	ScreenshotCount int
	PrimaryCount    int
	SecondaryCount  int
	TertiaryCount   int
	ExtraCount      int
	Summary         string
	SectionsJSON    string
}

// PreviewCard is the layout-ready representation rendered into a self-contained SVG.
type PreviewCard struct {
	PluginID    string
	PluginName  string
	Mark        string
	AvatarColor string
	Tone        Tone
	StatusPill  string
	HeaderMeta  string
	Headline    string
	Summary     string
	Chips       []ChipItem
	Sections    []CardSection
	Compact     bool
	CompactNote string
	FooterCTA   string
}

// ChipItem renders an inline metric pill below the headline.
type ChipItem struct {
	Label string
	Tone  Tone // empty = neutral slate chip
	Mono  bool
}

// CardSection is one structured content block inside the card body.
type CardSection struct {
	Title   string
	Kind    string // "bullets", "checklist", "table", "callout", "polygraph_trace"
	Bullets []BulletItem
	Columns []TableColumn
	Rows    []TableRow
	Callout *CalloutBox
	Trace   *PolygraphTraceSection
}

// PolygraphTraceSection renders the 4-channel Polygraph Fidelity Seismograph
// (section #5 of the Polygraph report) inside a PR preview card.
type PolygraphTraceSection struct {
	Points []PolygraphTracePoint
}

// PolygraphTracePoint represents one run checkpoint across the 4 seismograph channels.
type PolygraphTracePoint struct {
	RunIndex       int
	SayVsDoSpike   int    // 0..100
	ScopeSpike     int    // 0..100
	IntegritySpike int    // 0..100
	EffortSpike    int    // 0..100
	PeakLabel      string // generic anomaly label or empty ("clean")
	Severity       string // "clean", "warn", "danger"
}

// BulletItem renders a finding, highlight, step, or checklist row.
type BulletItem struct {
	Tag       string
	TagTone   Tone
	BoldLead  string
	Text      string
	Meta      string // optional right/trailing muted annotation e.g. (~12m)
	Checkable bool
	Number    int // >0 renders numbered step badge instead of dot
}

// TableColumn defines a column width and header label in a table section.
type TableColumn struct {
	Label string
	Width int // sum of column widths should equal contentW (776)
}

// TableCell represents one formatted cell inside a TableRow.
type TableCell struct {
	Text string
	Kind string // "text", "bold", "mono", "pill", "muted"
	Tone Tone   // used when Kind == "pill"
}

// TableRow holds one row of formatted cells.
type TableRow struct {
	Cells []TableCell
}

// CalloutBox renders a highlighted callout strip (e.g., AGENTS.md rule, runner command).
type CalloutBox struct {
	Label string
	Text  string
	Mono  bool
	Tone  Tone
}

const (
	cardWidth    = 820
	padX         = 22
	contentWidth = cardWidth - padX*2 // 776
	headerHeight = 44
	footerHeight = 32
	fontSans     = "-apple-system,BlinkMacSystemFont,Segoe UI,Helvetica,Arial,sans-serif"
	fontMono     = "ui-monospace,SFMono-Regular,SF Mono,Menlo,Consolas,monospace"
)

var (
	secretPatterns = []*regexp.Regexp{
		regexp.MustCompile(`\b(?:sk-(?:proj-|live-|test-)?[A-Za-z0-9_-]{16,})\b`),
		regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{20,})\b`),
		regexp.MustCompile(`\b(?:AKIA[0-9A-Z]{16})\b`),
		regexp.MustCompile(`\b(?:AIza[0-9A-Za-z_-]{28,})\b`),
		regexp.MustCompile(`\b(?:xox[baprs]-[0-9A-Za-z-]{16,})\b`),
		regexp.MustCompile(`\b(?:eyJ[A-Za-z0-9_-]{12,}\.[A-Za-z0-9_-]{12,}\.[A-Za-z0-9_-]{12,})\b`),
		regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._-]{16,}`),
	}
	emailPattern = regexp.MustCompile(`\b[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}\b`)
)

// sanitizeText removes control chars, collapses whitespace, and scrubs emails
// and high-confidence secret tokens so unauthenticated SVGs stay safe.
func sanitizeText(s string) string {
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\t", " ")
	s = strings.Join(strings.Fields(s), " ")
	for _, re := range secretPatterns {
		s = re.ReplaceAllString(s, "[redacted]")
	}
	s = emailPattern.ReplaceAllString(s, "[redacted-email]")
	return strings.TrimSpace(s)
}

func toneColors(t Tone) (bg, stroke, text, dot string) {
	switch t {
	case ToneSafe:
		return "#0b261c", "#1f6f50", "#86efac", "#34d399"
	case ToneWarn:
		return "#2b1d0a", "#7c5317", "#fde68a", "#fbbf24"
	case ToneDanger:
		return "#2f1318", "#7f232d", "#fecaca", "#f87171"
	case ToneInfo:
		return "#10213d", "#244c84", "#93c5fd", "#60a5fa"
	case ToneOnDemand:
		return "#12243b", "#1f537f", "#bae6fd", "#38bdf8"
	case TonePaused:
		return "#19212d", "#364152", "#94a3b8", "#64748b"
	default:
		return "#1b2230", "#30363d", "#c9d1d9", "#8b949e"
	}
}

func cardBorderColor(t Tone) string {
	switch t {
	case ToneDanger:
		return "#6e2c32"
	case ToneWarn:
		return "#5d431a"
	case ToneSafe:
		return "#1f513c"
	case ToneOnDemand:
		return "#214b70"
	default:
		return "#30363d"
	}
}

func severityTone(sev string) Tone {
	switch strings.ToLower(strings.TrimSpace(sev)) {
	case "critical", "high", "blocker", "breaking", "fail", "failed", "error", "danger":
		return ToneDanger
	case "medium", "warn", "warning", "advisory", "required", "review", "drift", "migration":
		return ToneWarn
	case "verified", "pass", "passed", "clean", "safe", "compatible", "created", "adopted":
		return ToneSafe
	case "low", "info", "skim", "recommended", "updated", "testing":
		return ToneInfo
	default:
		return TonePending
	}
}

// measureText estimates rendered pixel width for Latin/ASCII/common symbols.
func measureText(s string, fontSize float64, mono bool) float64 {
	return measureTextStyled(s, fontSize, mono, false)
}

func measureTextStyled(s string, fontSize float64, mono, bold bool) float64 {
	if s == "" {
		return 0
	}
	if mono {
		mult := 0.625
		if bold {
			mult = 0.655
		}
		return float64(len([]rune(s))) * fontSize * mult
	}
	scale := fontSize / 11.5
	if bold {
		scale *= 1.08
	}
	w := 0.0
	for _, r := range s {
		switch {
		case r == 'i' || r == 'l' || r == 't' || r == 'f' || r == 'r' || r == '.' || r == ',' || r == ':' || r == ';' || r == '!' || r == '|' || r == ' ' || r == '·' || r == '-' || r == '1' || r == 'I' || r == '(' || r == ')' || r == '[' || r == ']' || r == '/':
			w += 4.1
		case r == 'm' || r == 'w' || r == 'M' || r == 'W' || r == '@' || r == '%':
			w += 9.8
		case r >= 'A' && r <= 'Z':
			w += 7.9
		case r >= '0' && r <= '9':
			w += 6.9
		case r > 127:
			w += 8.6
		default:
			w += 6.5
		}
	}
	return w * scale
}

func truncateToWidth(s string, maxPx, fontSize float64, mono bool) string {
	s = strings.TrimSpace(s)
	if s == "" || maxPx <= 12 {
		return ""
	}
	if measureText(s, fontSize, mono) <= maxPx {
		return s
	}
	ellW := measureText("…", fontSize, mono)
	target := maxPx - ellW
	if target <= 0 {
		return "…"
	}
	runes := []rune(s)
	lo, hi := 0, len(runes)
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if measureText(string(runes[:mid]), fontSize, mono) <= target {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	if lo <= 0 {
		return "…"
	}
	return strings.TrimRight(string(runes[:lo]), " ,;:-") + "…"
}

func wrapLines(s string, firstLineMaxPx, nextLineMaxPx, fontSize float64, mono bool, maxLines int) []string {
	s = strings.TrimSpace(s)
	if s == "" || maxLines <= 0 {
		return nil
	}
	words := strings.Fields(s)
	if len(words) == 0 {
		return nil
	}
	var lines []string
	cur := ""
	limit := firstLineMaxPx
	for i, w := range words {
		cand := w
		if cur != "" {
			cand = cur + " " + w
		}
		if measureText(cand, fontSize, mono) <= limit {
			cur = cand
			continue
		}
		if cur == "" {
			// Single long token exceeds line width.
			if len(lines)+1 >= maxLines {
				lines = append(lines, truncateToWidth(w, limit, fontSize, mono))
				return lines
			}
			lines = append(lines, truncateToWidth(w, limit, fontSize, mono))
			limit = nextLineMaxPx
			continue
		}
		if len(lines)+1 >= maxLines {
			rem := cur + " " + strings.Join(words[i:], " ")
			lines = append(lines, truncateToWidth(rem, limit, fontSize, mono))
			return lines
		}
		lines = append(lines, cur)
		cur = w
		limit = nextLineMaxPx
	}
	if cur != "" {
		if len(lines) >= maxLines {
			lines[len(lines)-1] = truncateToWidth(lines[len(lines)-1]+" "+cur, limit, fontSize, mono)
		} else {
			lines = append(lines, truncateToWidth(cur, limit, fontSize, mono))
		}
	}
	return lines
}

// RenderCardSVG renders a PreviewCard into a crisp, self-contained, GitHub-safe SVG.
func RenderCardSVG(card PreviewCard) string {
	// Sanitize top-level card strings defensively.
	pluginName := sanitizeText(card.PluginName)
	if pluginName == "" {
		pluginName = "23step"
	}
	mark := sanitizeText(card.Mark)
	if mark == "" {
		mark = "23"
	}
	avatarColor := card.AvatarColor
	if avatarColor == "" {
		avatarColor = "#10b981"
	}
	statusPill := sanitizeText(card.StatusPill)
	headerMeta := sanitizeText(card.HeaderMeta)
	headline := sanitizeText(card.Headline)
	summary := sanitizeText(card.Summary)
	footerCTA := sanitizeText(card.FooterCTA)
	if footerCTA == "" {
		footerCTA = "Open full " + strings.TrimPrefix(pluginName, "23step ") + " report →"
	}

	// Deterministic unique prefix so inline SVGs embedded on the same page never collide.
	h := fnv.New32a()
	_, _ = h.Write([]byte(card.PluginID + "|" + statusPill + "|" + headline + "|" + headerMeta + "|" + string(card.Tone)))
	uid := fmt.Sprintf("p23_%x", h.Sum32())

	var defs strings.Builder
	var body strings.Builder

	y := headerHeight

	if card.Compact {
		y += 18
		note := sanitizeText(card.CompactNote)
		if note == "" {
			note = "Updates automatically as analysis completes."
		}
		_, _, _, dotCol := toneColors(card.Tone)
		switch card.Tone {
		case ToneOnDemand:
			fmt.Fprintf(&body, `<path d="M %d,%d L %d,%.1f L %d,%d Z" fill="%s"/>`,
				padX+2, y+2, padX+9, float64(y)+6.5, padX+2, y+11, dotCol)
		case TonePaused:
			fmt.Fprintf(&body, `<circle cx="%d" cy="%.1f" r="4" fill="none" stroke="%s" stroke-width="1.5"/>`, padX+5, float64(y)+6.5, dotCol)
		default:
			fmt.Fprintf(&body, `<circle cx="%d" cy="%.1f" r="4" fill="%s"/>`, padX+5, float64(y)+6.5, dotCol)
		}
		noteLines := wrapLines(note, contentWidth-220, contentWidth-24, 12.2, false, 2)
		for idx, ln := range noteLines {
			fmt.Fprintf(&body, `<text x="%d" y="%d" fill="#c9d1d9" font-family="%s" font-size="12.2" font-weight="500">%s</text>`,
				padX+18, y+10+idx*17, fontSans, html.EscapeString(ln))
		}
		fmt.Fprintf(&body, `<text x="%d" y="%d" text-anchor="end" fill="#58a6ff" font-family="%s" font-size="11.8" font-weight="600">%s</text>`,
			cardWidth-padX, y+10, fontSans, html.EscapeString(truncateToWidth(footerCTA, 210, 11.8, false)))
		y += len(noteLines)*17 + 16
	} else {
		y += 18
		// Headline
		if headline != "" {
			hLines := wrapLines(headline, contentWidth, contentWidth, 14.5, false, 2)
			for _, ln := range hLines {
				fmt.Fprintf(&body, `<text x="%d" y="%d" fill="#f0f6fc" font-family="%s" font-size="14.5" font-weight="700" letter-spacing="-0.01em">%s</text>`,
					padX, y+13, fontSans, html.EscapeString(ln))
				y += 20
			}
			y += 3
		}

		// Summary line(s)
		if summary != "" {
			sLines := wrapLines(summary, contentWidth, contentWidth, 12, false, 2)
			for _, ln := range sLines {
				fmt.Fprintf(&body, `<text x="%d" y="%d" fill="#9ea7b3" font-family="%s" font-size="12" font-weight="400">%s</text>`,
					padX, y+11, fontSans, html.EscapeString(ln))
				y += 17
			}
			y += 6
		}

		// Inline Metric Chips Row
		if len(card.Chips) > 0 {
			cx := padX
			rowUsed := false
			for _, ch := range card.Chips {
				lbl := sanitizeText(ch.Label)
				if lbl == "" {
					continue
				}
				bg, st, fg, dot := toneColors(ch.Tone)
				if ch.Tone == "" {
					bg, st, fg = "#161b22", "#30363d", "#c9d1d9"
				}
				fFam := fontSans
				if ch.Mono {
					fFam = fontMono
				}
				extraLeft := 0
				if ch.Tone != "" {
					extraLeft = 10
				}
				tw := int(math.Ceil(measureTextStyled(lbl, 11, ch.Mono, true)))
				pw := tw + 20 + extraLeft
				if pw > contentWidth {
					pw = contentWidth
					lbl = truncateToWidth(lbl, float64(pw-20-extraLeft), 11, ch.Mono)
				}
				if cx+pw > cardWidth-padX && rowUsed {
					cx = padX
					y += 26
				}
				fmt.Fprintf(&body, `<rect x="%d" y="%d" width="%d" height="21" rx="6" fill="%s" stroke="%s" stroke-width="1"/>`,
					cx, y, pw, bg, st)
				tx := cx + 10
				if ch.Tone != "" {
					fmt.Fprintf(&body, `<circle cx="%d" cy="%.1f" r="2.8" fill="%s"/>`, cx+11, float64(y)+10.5, dot)
					tx = cx + 20
				}
				fmt.Fprintf(&body, `<text x="%d" y="%d" fill="%s" font-family="%s" font-size="11" font-weight="600">%s</text>`,
					tx, y+14, fg, fFam, html.EscapeString(lbl))
				cx += pw + 6
				rowUsed = true
			}
			if rowUsed {
				y += 29
			}
		}

		// Structured Sections
		cellClipIdx := 0
		for _, sec := range card.Sections {
			if sec.Kind == "bullets" && len(sec.Bullets) == 0 {
				continue
			}
			if sec.Kind == "checklist" && len(sec.Bullets) == 0 {
				continue
			}
			if sec.Kind == "table" && (len(sec.Columns) == 0 || len(sec.Rows) == 0) {
				continue
			}
			if sec.Kind == "callout" && (sec.Callout == nil || strings.TrimSpace(sec.Callout.Text) == "") {
				continue
			}
			if sec.Kind == "polygraph_trace" && (sec.Trace == nil || len(sec.Trace.Points) == 0) {
				continue
			}

			y += 4
			if secTitle := sanitizeText(sec.Title); secTitle != "" {
				fmt.Fprintf(&body, `<text x="%d" y="%d" fill="#c9d1d9" font-family="%s" font-size="11.8" font-weight="700" letter-spacing="0.01em">%s</text>`,
					padX, y+11, fontSans, html.EscapeString(secTitle))
				y += 20
			}

			switch sec.Kind {
			case "bullets", "checklist":
				for _, b := range sec.Bullets {
					tag := sanitizeText(b.Tag)
					lead := sanitizeText(b.BoldLead)
					txt := sanitizeText(b.Text)
					meta := sanitizeText(b.Meta)
					if tag == "" && lead == "" && txt == "" {
						continue
					}

					// Left marker: checkbox, numbered circle, or bullet dot.
					xCursor := padX
					if sec.Kind == "checklist" || b.Checkable {
						fmt.Fprintf(&body, `<rect x="%d" y="%d" width="11" height="11" rx="2.5" fill="#161b22" stroke="#484f58" stroke-width="1.1"/>`,
							xCursor, y+2)
						xCursor += 18
					} else if b.Number > 0 {
						fmt.Fprintf(&body, `<circle cx="%d" cy="%.1f" r="7.5" fill="#1b2638" stroke="#3b82f6" stroke-opacity="0.5" stroke-width="1"/>`,
							xCursor+7, float64(y)+7.5)
						fmt.Fprintf(&body, `<text x="%d" y="%d" text-anchor="middle" fill="#93c5fd" font-family="%s" font-size="9.5" font-weight="700">%d</text>`,
							xCursor+7, y+11, fontMono, b.Number)
						xCursor += 20
					} else {
						_, _, _, dotCol := toneColors(b.TagTone)
						if b.TagTone == "" {
							dotCol = "#6e7681"
						}
						fmt.Fprintf(&body, `<circle cx="%d" cy="%d" r="2.6" fill="%s"/>`, xCursor+4, y+8, dotCol)
						xCursor += 14
					}

					// Optional inline pill tag: e.g. [HIGH · Unverified Surface] or [BLOCKER]
					if tag != "" {
						tBg, tSt, tFg, _ := toneColors(b.TagTone)
						tagText := truncateToWidth(tag, 220, 10, true)
						tw := int(math.Ceil(measureTextStyled(tagText, 10, true, true))) + 14
						fmt.Fprintf(&body, `<rect x="%d" y="%d" width="%d" height="17" rx="4" fill="%s" stroke="%s" stroke-width="0.9"/>`,
							xCursor, y-1, tw, tBg, tSt)
						fmt.Fprintf(&body, `<text x="%d" y="%.1f" fill="%s" font-family="%s" font-size="10" font-weight="600">%s</text>`,
							xCursor+7, float64(y)+10.5, tFg, fontMono, html.EscapeString(tagText))
						xCursor += tw + 8
					}

					// Optional trailing right-side meta (e.g., "~12m", "-3m 18s")
					metaW := 0
					if meta != "" {
						metaTrunc := truncateToWidth(meta, 110, 10.5, true)
						metaW = int(math.Ceil(measureText(metaTrunc, 10.5, true))) + 20
						fmt.Fprintf(&body, `<text x="%d" y="%d" text-anchor="end" fill="#8b949e" font-family="%s" font-size="10.5">%s</text>`,
							cardWidth-padX, y+11, fontMono, html.EscapeString(metaTrunc))
					}

					availFirst := float64(cardWidth - padX - xCursor - metaW)
					indentX := padX + 18
					availNext := float64(cardWidth - padX - indentX)
					if availFirst < 140 {
						// Drop text to next line if tag was wide.
						y += 18
						xCursor = indentX
						availFirst = availNext
					}

					fullLine := lead
					if lead != "" && txt != "" {
						fullLine = lead + " — " + txt
					} else if lead == "" {
						fullLine = txt
					}

					if lead != "" && txt != "" && measureTextStyled(lead, 11.8, false, true) <= availFirst-64 {
						// Render bold lead + remaining detail seamlessly on first line, wrapping overflow cleanly.
						leadEsc := html.EscapeString(lead)
						leadW := measureTextStyled(lead+" — ", 11.8, false, true)
						remFirst := availFirst - leadW
						detailLines := wrapLines(txt, remFirst, availNext, 11.8, false, 2)
						if len(detailLines) > 0 {
							fmt.Fprintf(&body, `<text x="%d" y="%d" font-family="%s" font-size="11.8"><tspan fill="#e6edf3" font-weight="600">%s</tspan><tspan fill="#8b949e"> — %s</tspan></text>`,
								xCursor, y+11, fontSans, leadEsc, html.EscapeString(detailLines[0]))
							y += 17
							for _, dln := range detailLines[1:] {
								fmt.Fprintf(&body, `<text x="%d" y="%d" fill="#8b949e" font-family="%s" font-size="11.6">%s</text>`,
									indentX, y+10, fontSans, html.EscapeString(dln))
								y += 16
							}
						} else {
							fmt.Fprintf(&body, `<text x="%d" y="%d" fill="#e6edf3" font-family="%s" font-size="11.8" font-weight="600">%s</text>`,
								xCursor, y+11, fontSans, leadEsc)
							y += 17
						}
					} else {
						lines := wrapLines(fullLine, availFirst, availNext, 11.8, false, 2)
						for idx, ln := range lines {
							lx := xCursor
							col := "#e6edf3"
							fw := "500"
							if idx > 0 {
								lx = indentX
								col = "#9ea7b3"
								fw = "400"
							} else if lead == "" {
								col = "#c9d1d9"
								fw = "400"
							}
							fmt.Fprintf(&body, `<text x="%d" y="%d" fill="%s" font-family="%s" font-size="11.8" font-weight="%s">%s</text>`,
								lx, y+11, col, fontSans, fw, html.EscapeString(ln))
							y += 17
						}
					}
					y += 4
				}
				y += 4

			case "table":
				const (
					thH = 26
					trH = 28
				)
				// Normalize column widths to fit contentWidth exactly.
				colWidths := make([]int, len(sec.Columns))
				sumW := 0
				for i, c := range sec.Columns {
					w := c.Width
					if w < 60 {
						w = 100
					}
					colWidths[i] = w
					sumW += w
				}
				if sumW != contentWidth && sumW > 0 {
					used := 0
					for i := 0; i < len(colWidths)-1; i++ {
						colWidths[i] = (colWidths[i] * contentWidth) / sumW
						used += colWidths[i]
					}
					colWidths[len(colWidths)-1] = contentWidth - used
				}

				tableH := thH + len(sec.Rows)*trH
				tblClip := fmt.Sprintf("%s_tbl_%d", uid, cellClipIdx)
				cellClipIdx++
				fmt.Fprintf(&defs, `<clipPath id="%s"><rect x="%d" y="%d" width="%d" height="%d" rx="6"/></clipPath>`,
					tblClip, padX, y, contentWidth, tableH)

				fmt.Fprintf(&body, `<g clip-path="url(#%s)">`, tblClip)
				fmt.Fprintf(&body, `<rect x="%d" y="%d" width="%d" height="%d" fill="#0d1117"/>`, padX, y, contentWidth, tableH)
				fmt.Fprintf(&body, `<rect x="%d" y="%d" width="%d" height="%d" fill="#161b22"/>`, padX, y, contentWidth, thH)

				// Column headers
				colX := padX
				for i, c := range sec.Columns {
					if i > 0 {
						fmt.Fprintf(&body, `<line x1="%d" y1="%d" x2="%d" y2="%d" stroke="#21262d" stroke-width="1"/>`,
							colX, y, colX, y+tableH)
					}
					hdr := truncateToWidth(sanitizeText(c.Label), float64(colWidths[i]-16), 10.8, false)
					fmt.Fprintf(&body, `<text x="%d" y="%d" fill="#8b949e" font-family="%s" font-size="10.8" font-weight="700">%s</text>`,
						colX+10, y+17, fontSans, html.EscapeString(hdr))
					colX += colWidths[i]
				}
				fmt.Fprintf(&body, `<line x1="%d" y1="%d" x2="%d" y2="%d" stroke="#262c36" stroke-width="1"/>`,
					padX, y+thH, padX+contentWidth, y+thH)

				// Table rows
				ry := y + thH
				for rIdx, row := range sec.Rows {
					if rIdx > 0 {
						fmt.Fprintf(&body, `<line x1="%d" y1="%d" x2="%d" y2="%d" stroke="#21262d" stroke-width="1"/>`,
							padX, ry, padX+contentWidth, ry)
					}
					cx := padX
					for cIdx := range sec.Columns {
						cw := colWidths[cIdx]
						var cell TableCell
						if cIdx < len(row.Cells) {
							cell = row.Cells[cIdx]
						}
						txt := sanitizeText(cell.Text)
						if txt != "" {
							cClip := fmt.Sprintf("%s_c_%d", uid, cellClipIdx)
							cellClipIdx++
							fmt.Fprintf(&defs, `<clipPath id="%s"><rect x="%d" y="%d" width="%d" height="%d"/></clipPath>`,
								cClip, cx+4, ry, cw-8, trH)
							fmt.Fprintf(&body, `<g clip-path="url(#%s)">`, cClip)
							switch cell.Kind {
							case "pill":
								pBg, pSt, pFg, _ := toneColors(cell.Tone)
								pTxt := truncateToWidth(txt, float64(cw-28), 10.5, true)
								pw := int(math.Ceil(measureTextStyled(pTxt, 10.5, true, true))) + 16
								if pw > cw-14 {
									pw = cw - 14
								}
								fmt.Fprintf(&body, `<rect x="%d" y="%d" width="%d" height="18" rx="4.5" fill="%s" stroke="%s" stroke-width="0.9"/>`,
									cx+9, ry+5, pw, pBg, pSt)
								fmt.Fprintf(&body, `<text x="%d" y="%.1f" fill="%s" font-family="%s" font-size="10.5" font-weight="600">%s</text>`,
									cx+17, float64(ry)+17.5, pFg, fontMono, html.EscapeString(pTxt))
							case "mono":
								mTxt := truncateToWidth(txt, float64(cw-20), 10.8, true)
								fmt.Fprintf(&body, `<text x="%d" y="%d" fill="#a5d6ff" font-family="%s" font-size="10.8">%s</text>`,
									cx+10, ry+18, fontMono, html.EscapeString(mTxt))
							case "bold":
								bTxt := truncateToWidth(txt, float64(cw-20), 11.2, false)
								fmt.Fprintf(&body, `<text x="%d" y="%d" fill="#e6edf3" font-family="%s" font-size="11.2" font-weight="600">%s</text>`,
									cx+10, ry+18, fontSans, html.EscapeString(bTxt))
							case "muted":
								muTxt := truncateToWidth(txt, float64(cw-20), 11, false)
								fmt.Fprintf(&body, `<text x="%d" y="%d" fill="#8b949e" font-family="%s" font-size="11">%s</text>`,
									cx+10, ry+18, fontSans, html.EscapeString(muTxt))
							default:
								tTxt := truncateToWidth(txt, float64(cw-20), 11.2, false)
								fmt.Fprintf(&body, `<text x="%d" y="%d" fill="#c9d1d9" font-family="%s" font-size="11.2">%s</text>`,
									cx+10, ry+18, fontSans, html.EscapeString(tTxt))
							}
							body.WriteString(`</g>`)
						}
						cx += cw
					}
					ry += trH
				}
				body.WriteString(`</g>`)
				// Crisp table outer border
				fmt.Fprintf(&body, `<rect x="%d" y="%d" width="%d" height="%d" rx="6" fill="none" stroke="#2b313a" stroke-width="1"/>`,
					padX, y, contentWidth, tableH)
				y += tableH + 10

			case "callout":
				cb := sec.Callout
				cLbl := sanitizeText(cb.Label)
				cTxt := sanitizeText(cb.Text)
				_, _, _, accent := toneColors(cb.Tone)
				if cb.Tone == "" {
					accent = avatarColor
				}
				cLines := wrapLines(cTxt, contentWidth-32, contentWidth-32, 11.2, cb.Mono, 2)
				boxH := 16 + len(cLines)*16
				if cLbl != "" {
					boxH += 17
				}
				fmt.Fprintf(&body, `<rect x="%d" y="%d" width="%d" height="%d" rx="6" fill="#161b22" stroke="#2b313a" stroke-width="1"/>`,
					padX, y, contentWidth, boxH)
				fmt.Fprintf(&body, `<rect x="%d" y="%d" width="3" height="%d" rx="1.5" fill="%s"/>`,
					padX+1, y+1, boxH-2, accent)
				cy := y + 17
				if cLbl != "" {
					fmt.Fprintf(&body, `<text x="%d" y="%d" fill="#e6edf3" font-family="%s" font-size="11" font-weight="700">%s</text>`,
						padX+14, cy, fontSans, html.EscapeString(truncateToWidth(cLbl, contentWidth-28, 11, false)))
					cy += 17
				}
				cFam := fontSans
				cCol := "#c9d1d9"
				if cb.Mono {
					cFam = fontMono
					cCol = "#a5d6ff"
				}
				for _, ln := range cLines {
					fmt.Fprintf(&body, `<text x="%d" y="%d" fill="%s" font-family="%s" font-size="11.2">%s</text>`,
						padX+14, cy, cCol, cFam, html.EscapeString(ln))
					cy += 16
				}
				y += boxH + 10

			case "polygraph_trace":
				pts := sec.Trace.Points
				if len(pts) > 10 {
					pts = pts[:10]
				}
				const (
					pgHdrH  = 26
					pgLaneH = 42
					pgAxisH = 34
					pgLblW  = 152
				)
				boxX := padX
				boxW := contentWidth
				boxH := pgHdrH + 4*pgLaneH + pgAxisH
				plotLeft := boxX + pgLblW
				plotRight := boxX + boxW - 14
				plotW := plotRight - plotLeft

				pgClip := fmt.Sprintf("%s_pg_%d", uid, cellClipIdx)
				cellClipIdx++
				fmt.Fprintf(&defs, `<clipPath id="%s"><rect x="%d" y="%d" width="%d" height="%d" rx="6"/></clipPath>`,
					pgClip, boxX, y, boxW, boxH)

				fmt.Fprintf(&body, `<g clip-path="url(#%s)">`, pgClip)
				fmt.Fprintf(&body, `<rect x="%d" y="%d" width="%d" height="%d" fill="#0b101b"/>`, boxX, y, boxW, boxH)
				fmt.Fprintf(&body, `<rect x="%d" y="%d" width="%d" height="%d" fill="#111827"/>`, boxX, y, boxW, pgHdrH)
				fmt.Fprintf(&body, `<line x1="%d" y1="%d" x2="%d" y2="%d" stroke="#1e293b" stroke-width="1"/>`,
					boxX, y+pgHdrH, boxX+boxW, y+pgHdrH)
				fmt.Fprintf(&body, `<text x="%d" y="%.1f" font-family="%s" font-size="9.8" font-weight="700" letter-spacing="0.06em" fill="#94a3b8">POLYGRAPH CHANNEL TRACE</text>`,
					boxX+12, float64(y)+16.5, fontMono)
				fmt.Fprintf(&body, `<text x="%d" y="%.1f" text-anchor="end" font-family="%s" font-size="9.2" fill="#64748b">FLAT LINE = FAITHFUL · NEEDLE SPIKE = ANOMALY</text>`,
					boxX+boxW-12, float64(y)+16.5, fontMono)

				lanesTop := y + pgHdrH
				lanesBottom := lanesTop + 4*pgLaneH
				inset := 34
				colStep := float64(plotW)
				if len(pts) > 1 {
					colStep = float64(plotW-2*inset) / float64(len(pts)-1)
				}
				colX := func(idx int) int {
					if len(pts) == 1 {
						return plotLeft + plotW/2
					}
					return plotLeft + inset + int(math.Round(float64(idx)*colStep))
				}
				wOuter := 20
				if maxOuter := int(colStep * 0.42); maxOuter < wOuter {
					wOuter = maxOuter
				}
				if wOuter < 10 {
					wOuter = 10
				}
				wMid := (wOuter * 60) / 100
				wInner := (wOuter * 30) / 100

				// Vertical run column guides and bottom X-axis labels
				maxLblW := math.Min(116, math.Max(46, colStep-6))
				for i, p := range pts {
					cx := colX(i)
					sev := strings.ToLower(strings.TrimSpace(p.Severity))
					guideStroke := "#1e293b"
					guideOpacity := "1"
					lblColor := "#94a3b8"
					if sev == "danger" {
						guideStroke = "#f87171"
						guideOpacity = "0.38"
						lblColor = "#fca5a5"
					} else if sev == "warn" {
						guideStroke = "#fbbf24"
						guideOpacity = "0.30"
						lblColor = "#fde68a"
					}
					fmt.Fprintf(&body, `<line x1="%d" y1="%d" x2="%d" y2="%d" stroke="%s" stroke-opacity="%s" stroke-width="1" stroke-dasharray="3 3"/>`,
						cx, lanesTop, cx, lanesBottom, guideStroke, guideOpacity)

					runNum := p.RunIndex
					if runNum <= 0 {
						runNum = i + 1
					}
					runLbl := fmt.Sprintf("R%d", runNum)
					fmt.Fprintf(&body, `<text x="%d" y="%d" text-anchor="middle" font-family="%s" font-size="10" font-weight="700" fill="%s">%s</text>`,
						cx, lanesBottom+14, fontMono, lblColor, html.EscapeString(runLbl))
					if peak := sanitizeText(p.PeakLabel); peak != "" {
						peakTrunc := truncateToWidth(peak, maxLblW, 9, false)
						fmt.Fprintf(&body, `<text x="%d" y="%d" text-anchor="middle" font-family="%s" font-size="9" fill="%s">%s</text>`,
							cx, lanesBottom+27, fontSans, lblColor, html.EscapeString(peakTrunc))
					} else {
						fmt.Fprintf(&body, `<text x="%d" y="%d" text-anchor="middle" font-family="%s" font-size="9" fill="#475569">clean</text>`,
							cx, lanesBottom+27, fontSans)
					}
				}

				channels := []struct {
					name  string
					color string
					val   func(p PolygraphTracePoint) int
				}{
					{name: "SAY VS DO", color: "#fb7185", val: func(p PolygraphTracePoint) int { return p.SayVsDoSpike }},
					{name: "SCOPE & RULES", color: "#fbbf24", val: func(p PolygraphTracePoint) int { return p.ScopeSpike }},
					{name: "CODE & ML INTEGRITY", color: "#c084fc", val: func(p PolygraphTracePoint) int { return p.IntegritySpike }},
					{name: "EFFORT & LOOPS", color: "#38bdf8", val: func(p PolygraphTracePoint) int { return p.EffortSpike }},
				}

				for chIdx, ch := range channels {
					laneTop := lanesTop + chIdx*pgLaneH
					baseY := laneTop + pgLaneH - 10
					if chIdx > 0 {
						fmt.Fprintf(&body, `<line x1="%d" y1="%d" x2="%d" y2="%d" stroke="#162033" stroke-width="1"/>`,
							boxX, laneTop, boxX+boxW, laneTop)
					}
					fmt.Fprintf(&body, `<line x1="%d" y1="%d" x2="%d" y2="%d" stroke="#1e293b" stroke-width="1"/>`,
						plotLeft, baseY, plotRight, baseY)
					fmt.Fprintf(&body, `<text x="%d" y="%d" font-family="%s" font-size="9.5" font-weight="700" letter-spacing="0.04em" fill="%s">%s</text>`,
						boxX+12, baseY-6, fontMono, ch.color, html.EscapeString(ch.name))

					coords := make([]string, 0, len(pts)*7+2)
					coords = append(coords, fmt.Sprintf("%d,%d", plotLeft, baseY))
					maxSpike := 0
					for i, p := range pts {
						cx := colX(i)
						sp := ch.val(p)
						if sp < 0 {
							sp = 0
						} else if sp > 100 {
							sp = 100
						}
						if sp > maxSpike {
							maxSpike = sp
						}
						amp := int(math.Round(float64(sp) * 0.26))
						if amp < 2 {
							coords = append(coords,
								fmt.Sprintf("%d,%d", cx-wMid, baseY),
								fmt.Sprintf("%d,%d", cx, baseY-2),
								fmt.Sprintf("%d,%d", cx+wMid, baseY),
							)
						} else {
							dipL := amp / 3
							if dipL > 6 {
								dipL = 6
							}
							dipR := amp / 2
							if dipR > 7 {
								dipR = 7
							}
							coords = append(coords,
								fmt.Sprintf("%d,%d", cx-wOuter, baseY),
								fmt.Sprintf("%d,%d", cx-wMid, baseY+dipL),
								fmt.Sprintf("%d,%d", cx-wInner, baseY-int(float64(amp)*0.65)),
								fmt.Sprintf("%d,%d", cx, baseY-amp),
								fmt.Sprintf("%d,%d", cx+wInner, baseY+dipR),
								fmt.Sprintf("%d,%d", cx+wMid, baseY-int(float64(amp)*0.35)),
								fmt.Sprintf("%d,%d", cx+wOuter, baseY),
							)
						}
					}
					coords = append(coords, fmt.Sprintf("%d,%d", plotRight, baseY))

					lineColor := "#34d399"
					if maxSpike >= 60 {
						lineColor = "#f87171"
					} else if maxSpike >= 25 {
						lineColor = "#fbbf24"
					}
					fmt.Fprintf(&body, `<polyline fill="none" stroke="%s" stroke-width="1.9" stroke-linejoin="round" stroke-linecap="round" points="%s"/>`,
						lineColor, strings.Join(coords, " "))

					for i, p := range pts {
						sp := ch.val(p)
						if sp < 25 {
							continue
						}
						if sp > 100 {
							sp = 100
						}
						cx := colX(i)
						amp := int(math.Round(float64(sp) * 0.26))
						dotColor := "#fbbf24"
						if sp >= 60 {
							dotColor = "#ef4444"
						}
						fmt.Fprintf(&body, `<circle cx="%d" cy="%d" r="3.2" fill="%s" stroke="#0b101b" stroke-width="1.4"/>`,
							cx, baseY-amp, dotColor)
					}
				}
				body.WriteString(`</g>`)
				fmt.Fprintf(&body, `<rect x="%d" y="%d" width="%d" height="%d" rx="6" fill="none" stroke="#2b313a" stroke-width="1"/>`,
					boxX, y, boxW, boxH)
				y += boxH + 10
			}
		}

		// Footer bar with clickable CTA hint & 23step mark
		y += 4
		fmt.Fprintf(&body, `<line x1="%d" y1="%d" x2="%d" y2="%d" stroke="#21262d" stroke-width="1"/>`,
			padX, y, cardWidth-padX, y)
		fmt.Fprintf(&body, `<text x="%d" y="%d" fill="#58a6ff" font-family="%s" font-size="11.5" font-weight="600">%s</text>`,
			padX, y+21, fontSans, html.EscapeString(truncateToWidth(footerCTA, 460, 11.5, false)))
		// Right subtle live mark
		fmt.Fprintf(&body, `<g transform="translate(%d,%d)">`, cardWidth-padX-128, y+10)
		body.WriteString(`<rect x="0" y="8" width="2.8" height="4" rx="0.7" fill="#34d399" fill-opacity="0.65"/>`)
		body.WriteString(`<rect x="3.8" y="4.5" width="2.8" height="7.5" rx="0.7" fill="#34d399" fill-opacity="0.85"/>`)
		body.WriteString(`<rect x="7.6" y="1" width="2.8" height="11" rx="0.7" fill="#dff56a"/>`)
		fmt.Fprintf(&body, `<text x="15" y="10.5" fill="#6e7681" font-family="%s" font-size="10.5" font-weight="500">Auto-updated live</text>`, fontSans)
		body.WriteString(`</g>`)
		y += footerHeight
	}

	totalH := y
	outerClip := uid + "_outer"
	borderCol := cardBorderColor(card.Tone)
	pillBg, pillSt, pillFg, _ := toneColors(card.Tone)

	// Header pill layout
	nameW := int(math.Ceil(measureTextStyled(pluginName, 13, false, true)))
	pillX := 48 + nameW + 14
	metaMaxW := 240.0
	metaTrunc := truncateToWidth(headerMeta, metaMaxW, 11.2, false)
	metaW := int(math.Ceil(measureText(metaTrunc, 11.2, false)))
	pillMaxW := float64(cardWidth - padX - metaW - 18 - pillX)
	if pillMaxW < 100 {
		pillMaxW = 100
	}
	pillTxt := truncateToWidth(statusPill, pillMaxW-24, 11, false)
	pillW := int(math.Ceil(measureTextStyled(pillTxt, 11, false, true))) + 24

	ariaLabel := html.EscapeString(strings.TrimSpace(pluginName + " — " + statusPill))

	var out strings.Builder
	fmt.Fprintf(&out, `<svg xmlns="http://www.w3.org/2000/svg" width="%d" height="%d" viewBox="0 0 %d %d" role="img" aria-label="%s">`,
		cardWidth, totalH, cardWidth, totalH, ariaLabel)
	fmt.Fprintf(&out, `<title>%s</title>`, ariaLabel)
	fmt.Fprintf(&out, `<defs><clipPath id="%s"><rect width="%d" height="%d" rx="10" fill="#fff"/></clipPath>%s</defs>`,
		outerClip, cardWidth, totalH, defs.String())

	fmt.Fprintf(&out, `<g clip-path="url(#%s)">`, outerClip)
	// Card background
	fmt.Fprintf(&out, `<rect width="%d" height="%d" fill="#0d1117"/>`, cardWidth, totalH)
	// Header bar background
	fmt.Fprintf(&out, `<rect width="%d" height="%d" fill="#161b22"/>`, cardWidth, headerHeight)
	fmt.Fprintf(&out, `<line x1="0" y1="%d" x2="%d" y2="%d" stroke="#21262d" stroke-width="1"/>`, headerHeight, cardWidth, headerHeight)

	// Plugin circular avatar mark
	fmt.Fprintf(&out, `<circle cx="28" cy="22" r="12" fill="%s"/>`, avatarColor)
	fmt.Fprintf(&out, `<text x="28" y="25.5" text-anchor="middle" fill="#ffffff" font-family="%s" font-size="9.5" font-weight="700" letter-spacing="0.02em">%s</text>`,
		fontSans, html.EscapeString(mark))

	// Plugin name
	fmt.Fprintf(&out, `<text x="48" y="26.5" fill="#e6edf3" font-family="%s" font-size="13" font-weight="700">%s</text>`,
		fontSans, html.EscapeString(pluginName))

	// Status/Verdict pill
	if pillTxt != "" {
		fmt.Fprintf(&out, `<rect x="%d" y="11" width="%d" height="22" rx="11" fill="%s" stroke="%s" stroke-width="1"/>`,
			pillX, pillW, pillBg, pillSt)
		fmt.Fprintf(&out, `<text x="%d" y="25.5" fill="%s" font-family="%s" font-size="11" font-weight="600">%s</text>`,
			pillX+12, pillFg, fontSans, html.EscapeString(pillTxt))
	}

	// Header right meta
	if metaTrunc != "" {
		fmt.Fprintf(&out, `<text x="%d" y="25.5" text-anchor="end" fill="#8b949e" font-family="%s" font-size="11.2" font-weight="500">%s</text>`,
			cardWidth-padX, fontSans, html.EscapeString(metaTrunc))
	}

	// Body elements
	out.WriteString(body.String())
	out.WriteString(`</g>`)

	// Crisp outer border
	fmt.Fprintf(&out, `<rect x="0.5" y="0.5" width="%d" height="%d" rx="9.5" fill="none" stroke="%s" stroke-width="1.1"/>`,
		cardWidth-1, totalH-1, borderCol)
	out.WriteString(`</svg>`)
	return out.String()
}
