package preview

import (
	"image"
	"image/color"
	"image/draw"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/gomono"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

const (
	// MaxCellsPerEntry bounds how many 784×490 cells one huge telemetry block
	// can occupy (one full 2×2 sheet per single event) so a giant tool output
	// stays cheap while keeping ~7,000 characters legible in sheet images.
	MaxCellsPerEntry = 4
	textHeaderH      = 38
	textPadX         = 18
	textLineH        = 19
	textLinesPerCell = 20
)

// TimelineEntry is one screenshot frame, shell command, or OTLP telemetry
// event on a step timeline. PNG may be nil when building a sheet index without
// decoding pixels.
type TimelineEntry struct {
	Kind       string
	ID         string
	Branch     string
	Seq        int
	Ts         string
	TsUnixNano int64

	// Screenshot frame fields (Kind == "frame"):
	Trigger       string
	PNG           []byte
	HasImage      bool
	ImageW        int
	ImageH        int
	X             int
	Y             int
	ScreenW       int
	ScreenH       int
	Mark          string
	App           string
	WindowTitle   string
	URL           string
	KeyCategory   string
	Element       string
	ArtifactName  string
	ArtifactKind  string
	ArtifactPage  int
	ArtifactPages int
	ArtifactText  string
	Description   string
	Comment       string
	Pins          []string

	// Command fields (Kind == "command"):
	Command    string
	Cwd        string
	Shell      string
	ExitCode   *int
	DurationMS int64
	Note       string

	// Telemetry fields (OTLP trace events):
	ToolName        string
	Harness         string
	Model           string
	Status          string
	Text            string
	Args            string
	Result          string
	InputTokens     int64
	OutputTokens    int64
	CacheReadTokens int64
	TotalTokens     int64
	Redacted        bool
	Truncated       bool
}

func entryTotalTokens(e TimelineEntry) int64 {
	if e.TotalTokens > 0 {
		if sum := e.InputTokens + e.OutputTokens; e.TotalTokens < sum {
			return sum
		}
		return e.TotalTokens
	}
	if sum := e.InputTokens + e.CacheReadTokens + e.OutputTokens; sum > 0 {
		return sum
	}
	return 0
}

func compactTokens(n int64) string {
	if n <= 0 {
		return ""
	}
	if n < 1000 {
		return strconv.FormatInt(n, 10) + " tok"
	}
	if n < 1_000_000 {
		s := strconv.FormatFloat(float64(n)/1000.0, 'f', 1, 64)
		return strings.TrimSuffix(s, ".0") + "k tok"
	}
	s := strconv.FormatFloat(float64(n)/1_000_000.0, 'f', 1, 64)
	return strings.TrimSuffix(s, ".0") + "M tok"
}

func isEmptySessionHeartbeat(e TimelineEntry) bool {
	return e.Kind == "session" &&
		strings.TrimSpace(e.Text) == "" &&
		strings.TrimSpace(e.Args) == "" &&
		strings.TrimSpace(e.Result) == "" &&
		strings.TrimSpace(e.ToolName) == "" &&
		entryTotalTokens(e) == 0
}

// FilterTimeline removes empty session-start heartbeats when the run already
// has substantive frames, commands, or trace events. If a live run only has
// session heartbeats so far, the first one is kept so the step still renders a
// sheet.
func FilterTimeline(entries []TimelineEntry) []TimelineEntry {
	if len(entries) == 0 {
		return nil
	}
	hasSubstantive := false
	for _, e := range entries {
		if !isEmptySessionHeartbeat(e) {
			hasSubstantive = true
			break
		}
	}
	if !hasSubstantive {
		return []TimelineEntry{entries[0]}
	}
	out := make([]TimelineEntry, 0, len(entries))
	for _, e := range entries {
		if isEmptySessionHeartbeat(e) {
			continue
		}
		out = append(out, e)
	}
	return out
}

func entryTimeNano(ts string, pre int64) (int64, bool) {
	if pre > 0 {
		return pre, true
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, ts); err == nil {
			return t.UnixNano(), true
		}
	}
	return 0, false
}

func kindRank(kind string) int {
	switch kind {
	case "user_prompt":
		return 0
	case "frame":
		return 1
	case "command":
		return 2
	case "thought":
		return 3
	case "tool_call":
		return 4
	case "tool_result":
		return 5
	case "assistant_response":
		return 6
	case "subagent":
		return 7
	default:
		return 8
	}
}

// SortTimeline orders frames, commands, and telemetry events chronologically
// with deterministic tie-breakers matching the step player.
func SortTimeline(entries []TimelineEntry) []TimelineEntry {
	filtered := FilterTimeline(entries)
	type stamped struct {
		entry TimelineEntry
		ns    int64
		hasAt bool
		order int
	}
	items := make([]stamped, len(filtered))
	for i, e := range filtered {
		ns, ok := entryTimeNano(e.Ts, e.TsUnixNano)
		e.TsUnixNano = ns
		items[i] = stamped{entry: e, ns: ns, hasAt: ok, order: i}
	}
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if a.hasAt != b.hasAt {
			return a.hasAt
		}
		if a.hasAt && a.ns != b.ns {
			return a.ns < b.ns
		}
		ra, rb := kindRank(a.entry.Kind), kindRank(b.entry.Kind)
		if ra != rb {
			return ra < rb
		}
		if a.entry.Seq != b.entry.Seq && a.entry.Seq > 0 && b.entry.Seq > 0 {
			return a.entry.Seq < b.entry.Seq
		}
		if a.entry.ID != b.entry.ID {
			return a.entry.ID < b.entry.ID
		}
		return a.order < b.order
	})
	out := make([]TimelineEntry, len(items))
	eventOrdinal := 0
	for i, it := range items {
		e := it.entry
		if e.Kind != "frame" && e.Kind != "command" && e.Seq <= 0 {
			eventOrdinal++
			e.Seq = eventOrdinal
		}
		out[i] = e
	}
	return out
}

// BuildSheetCells turns a step's frames, commands, and telemetry events into
// the ordered list of 784×490 cells packed 4-per-image by Sheet. Long text
// entries paginate across up to MaxCellsPerEntry consecutive cells.
func BuildSheetCells(entries []TimelineEntry) []Cell {
	sorted := SortTimeline(entries)
	if len(sorted) == 0 {
		return nil
	}
	w := newMonoLineWrapper()
	maxW := sheetCellW - textPadX*2 - 6
	var cells []Cell
	for timelineIdx, e := range sorted {
		ns, hasAt := entryTimeNano(e.Ts, e.TsUnixNano)
		atMS := int64(0)
		if hasAt {
			atMS = ns / int64(time.Millisecond)
		}
		if e.Kind == "frame" {
			cells = append(cells, Cell{
				Source: Source{
					Kind:          "frame",
					Branch:        e.Branch,
					Seq:           e.Seq,
					Trigger:       e.Trigger,
					PNG:           e.PNG,
					X:             e.X,
					Y:             e.Y,
					ScreenW:       e.ScreenW,
					ScreenH:       e.ScreenH,
					AtMS:          atMS,
					HasAt:         hasAt,
					Mark:          e.Mark,
					TimelineIndex: timelineIdx,
				},
				Title: CellTitle(e.Seq, e.Trigger, e.Ts),
			})
			continue
		}
		badge, subtitle, rawLines, shortLabel := formatTextEntry(e)
		wrapped := w.wrapLines(rawLines, maxW)
		if len(wrapped) == 0 {
			wrapped = []string{"(empty)"}
		}
		maxLines := MaxCellsPerEntry * textLinesPerCell
		if len(wrapped) > maxLines {
			extra := len(wrapped) - maxLines + 1
			wrapped = append([]string{}, wrapped[:maxLines-1]...)
			wrapped = append(wrapped, "… [+"+strconv.Itoa(extra)+" more lines — call get_step(include_text=true) for full raw text]")
		}
		pages := (len(wrapped) + textLinesPerCell - 1) / textLinesPerCell
		if pages < 1 {
			pages = 1
		}
		for p := 0; p < pages; p++ {
			start := p * textLinesPerCell
			end := start + textLinesPerCell
			if end > len(wrapped) {
				end = len(wrapped)
			}
			pageLines := wrapped[start:end]
			title := shortLabel
			if pages > 1 {
				title += " (" + strconv.Itoa(p+1) + "/" + strconv.Itoa(pages) + ")"
			}
			if clock := shortClock(e.Ts); clock != "" {
				title += " · " + clock
			}
			cells = append(cells, Cell{
				Source: Source{
					Kind:          e.Kind,
					EntryID:       e.ID,
					Seq:           e.Seq,
					Trigger:       e.Kind,
					Text:          strings.Join(pageLines, "\n"),
					AtMS:          atMS,
					HasAt:         hasAt,
					Badge:         badge,
					Subtitle:      subtitle,
					Lines:         pageLines,
					Page:          p + 1,
					Pages:         pages,
					TimelineIndex: timelineIdx,
				},
				Title: title,
			})
		}
	}
	return cells
}

func formatTextEntry(e TimelineEntry) (badge, subtitle string, lines []string, shortLabel string) {
	dur := ""
	if e.DurationMS > 0 {
		if e.DurationMS < 1000 {
			dur = strconv.FormatInt(e.DurationMS, 10) + "ms"
		} else {
			dur = strconv.FormatFloat(float64(e.DurationMS)/1000.0, 'f', 1, 64) + "s"
		}
	}
	var flags []string
	if e.Redacted {
		flags = append(flags, "redacted")
	}
	if e.Truncated {
		flags = append(flags, "truncated")
	}

	if e.Kind == "command" {
		badge = "SHELL COMMAND"
		exitText := "exit —"
		if e.ExitCode != nil {
			exitText = "exit " + strconv.Itoa(*e.ExitCode)
			if *e.ExitCode != 0 {
				badge = "COMMAND FAILED"
			}
		}
		var sub []string
		if e.Cwd != "" {
			sub = append(sub, e.Cwd)
		}
		if e.Shell != "" {
			sub = append(sub, e.Shell)
		}
		sub = append(sub, exitText)
		if dur != "" {
			sub = append(sub, dur)
		}
		sub = append(sub, flags...)
		subtitle = strings.Join(sub, " · ")

		cmdText := cleanBlock(e.Command)
		for i, ln := range strings.Split(cmdText, "\n") {
			if i == 0 {
				lines = append(lines, "$ "+ln)
			} else {
				lines = append(lines, "  "+ln)
			}
		}
		if note := cleanBlock(e.Note); note != "" {
			lines = append(lines, "", "note: "+note)
		}
		shortLabel = "cmd #" + strconv.Itoa(e.Seq) + " " + exitText
		return badge, subtitle, lines, shortLabel
	}

	tool := strings.TrimSpace(e.ToolName)
	if tool == "" && (e.Kind == "tool_call" || e.Kind == "tool_result") {
		tool = strings.TrimSpace(e.Text)
	}
	var sub []string
	if tool != "" {
		sub = append(sub, tool)
	}
	if e.Harness != "" {
		sub = append(sub, e.Harness)
	}
	if e.Model != "" {
		sub = append(sub, compactToken(e.Model, 26))
	}
	if tok := compactTokens(entryTotalTokens(e)); tok != "" {
		sub = append(sub, tok)
	}
	if e.Status != "" && !strings.EqualFold(e.Status, "STATUS_CODE_UNSET") {
		sub = append(sub, e.Status)
	}
	if dur != "" {
		sub = append(sub, dur)
	}
	sub = append(sub, flags...)
	subtitle = strings.Join(sub, " · ")

	seqPrefix := "#" + strconv.Itoa(e.Seq) + " "
	switch e.Kind {
	case "user_prompt":
		badge = "USER PROMPT"
		shortLabel = seqPrefix + "prompt"
		lines = splitNonEmpty(cleanBlock(e.Text))
	case "thought":
		badge = "THOUGHT"
		shortLabel = seqPrefix + "thought"
		lines = splitNonEmpty(cleanBlock(e.Text))
	case "tool_call":
		badge = "TOOL CALL"
		if tool != "" {
			shortLabel = seqPrefix + "call " + compactToken(tool, 22)
			lines = append(lines, "tool: "+tool)
		} else {
			shortLabel = seqPrefix + "tool_call"
		}
		if args := cleanBlock(e.Args); args != "" {
			lines = append(lines, "args:")
			lines = append(lines, strings.Split(args, "\n")...)
		} else if txt := cleanBlock(e.Text); txt != "" && txt != tool {
			lines = append(lines, strings.Split(txt, "\n")...)
		}
	case "tool_result":
		badge = "TOOL RESULT"
		if isErrorStatus(e.Status) {
			badge = "TOOL ERROR"
		}
		if tool != "" {
			shortLabel = seqPrefix + "result " + compactToken(tool, 20)
			lines = append(lines, "tool: "+tool)
		} else {
			shortLabel = seqPrefix + "tool_result"
		}
		if args := cleanBlock(e.Args); args != "" {
			argLines := strings.Split(args, "\n")
			if e.Result != "" && len(argLines) > 3 {
				argLines = append(argLines[:3], "…")
			}
			lines = append(lines, "args: "+argLines[0])
			for _, al := range argLines[1:] {
				lines = append(lines, "  "+al)
			}
		}
		if res := cleanBlock(e.Result); res != "" {
			lines = append(lines, "result:")
			lines = append(lines, strings.Split(res, "\n")...)
		} else if txt := cleanBlock(e.Text); txt != "" && txt != tool {
			lines = append(lines, strings.Split(txt, "\n")...)
		}
	case "assistant_response":
		badge = "RESPONSE"
		shortLabel = seqPrefix + "response"
		lines = splitNonEmpty(cleanBlock(e.Text))
	case "subagent":
		badge = "SUBAGENT"
		shortLabel = seqPrefix + "subagent"
		lines = splitNonEmpty(cleanBlock(firstNonEmpty(e.Text, e.Args, e.Result)))
	default:
		kindName := e.Kind
		if kindName == "" {
			kindName = "event"
		}
		badge = strings.ToUpper(strings.ReplaceAll(kindName, "_", " "))
		shortLabel = seqPrefix + kindName
		body := cleanBlock(firstNonEmpty(e.Text, e.Args, e.Result))
		if body == "" {
			if e.Harness != "" {
				body = "Session active (" + e.Harness + ")"
			} else {
				body = "Session event"
			}
		}
		lines = splitNonEmpty(body)
	}
	return badge, subtitle, lines, shortLabel
}

func isErrorStatus(status string) bool {
	s := strings.ToLower(status)
	return strings.Contains(s, "err") || strings.Contains(s, "fail") || strings.Contains(s, "deny") || strings.Contains(s, "denied")
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func compactToken(s string, maxRunes int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= maxRunes {
		return string(r)
	}
	return string(r[:maxRunes-1]) + "…"
}

func cleanBlock(s string) string {
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = strings.ReplaceAll(s, "\t", "  ")
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == '\n' || r >= 0x20 && r != 0x7f {
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}

func splitNonEmpty(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

type monoLineWrapper struct {
	face      font.Face
	faceInit  bool
	extraAdv  map[rune]fixed.Int26_6
	hasMono   bool
	asciiAdv  [128]fixed.Int26_6
	asciiOkay [128]bool
}

func newMonoLineWrapper() *monoLineWrapper {
	initMonoASCIIAdvances()
	return &monoLineWrapper{
		hasMono:   monoASCIIReady,
		asciiAdv:  monoASCIIAdv,
		asciiOkay: monoASCIIOkay,
	}
}

func (w *monoLineWrapper) glyphAdvance(r rune) (fixed.Int26_6, bool) {
	if r >= 0 && r < 128 && w.hasMono {
		return w.asciiAdv[r], w.asciiOkay[r]
	}
	if w.extraAdv != nil {
		if a, ok := w.extraAdv[r]; ok {
			return a, a >= 0
		}
	}
	if !w.faceInit {
		w.face, _ = monoFace()
		w.faceInit = true
	}
	if w.face == nil {
		return 0, false
	}
	a, ok := w.face.GlyphAdvance(r)
	if w.extraAdv == nil {
		w.extraAdv = make(map[rune]fixed.Int26_6, 32)
	}
	if ok {
		w.extraAdv[r] = a
	} else {
		w.extraAdv[r] = -1
	}
	return a, ok
}

func (w *monoLineWrapper) wrapLines(raw []string, maxW int) []string {
	if maxW < 80 {
		maxW = 80
	}
	var out []string
	for _, line := range raw {
		if line == "" {
			if len(out) > 0 && out[len(out)-1] != "" {
				out = append(out, "")
			}
			continue
		}
		out = append(out, w.wrapSingle(line, maxW)...)
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	return out
}

func (w *monoLineWrapper) wrapSingle(s string, maxW int) []string {
	if !w.hasMono {
		return wrap(s, maxW/8)
	}
	runes := []rune(s)
	var out []string
	start := 0
	for start < len(runes) {
		var adv fixed.Int26_6
		limit := start
		exceeded := false
		for i := start; i < len(runes); i++ {
			a, ok := w.glyphAdvance(runes[i])
			if ok {
				adv += a
			}
			if adv.Round() > maxW {
				if i == start {
					limit = start + 1
				} else {
					limit = i
				}
				exceeded = true
				break
			}
			limit = i + 1
		}
		if !exceeded {
			out = append(out, string(runes[start:]))
			break
		}
		cut := limit
		minBreak := start + (cut-start)*2/3
		if minBreak < start+1 {
			minBreak = start + 1
		}
		for k := cut; k > minBreak; k-- {
			r := runes[k-1]
			if unicode.IsSpace(r) || r == ',' || r == ';' || r == '/' || r == ':' || r == '}' || r == ']' {
				cut = k
				break
			}
		}
		seg := strings.TrimRightFunc(string(runes[start:cut]), unicode.IsSpace)
		if seg == "" {
			seg = string(runes[start:cut])
		}
		out = append(out, seg)
		start = cut
		for start < len(runes) && runes[start] == ' ' {
			start++
		}
	}
	return out
}

func wrapPixelLines(face font.Face, raw []string, maxW int) []string {
	if maxW < 80 {
		maxW = 80
	}
	var out []string
	for _, line := range raw {
		if line == "" {
			if len(out) > 0 && out[len(out)-1] != "" {
				out = append(out, "")
			}
			continue
		}
		out = append(out, wrapSingleLine(face, line, maxW)...)
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	return out
}

func wrapSingleLine(face font.Face, s string, maxW int) []string {
	if face == nil {
		return wrap(s, maxW/8)
	}
	runes := []rune(s)
	var out []string
	start := 0
	for start < len(runes) {
		var adv fixed.Int26_6
		prev := rune(-1)
		limit := start
		exceeded := false
		for i := start; i < len(runes); i++ {
			r := runes[i]
			if prev >= 0 {
				adv += face.Kern(prev, r)
			}
			if a, ok := face.GlyphAdvance(r); ok {
				adv += a
				prev = r
			}
			if adv.Round() > maxW {
				if i == start {
					limit = start + 1
				} else {
					limit = i
				}
				exceeded = true
				break
			}
			limit = i + 1
		}
		if !exceeded {
			out = append(out, string(runes[start:]))
			break
		}
		cut := limit
		// Prefer breaking at whitespace or JSON/path punctuation in the back third.
		minBreak := start + (cut-start)*2/3
		if minBreak < start+1 {
			minBreak = start + 1
		}
		for k := cut; k > minBreak; k-- {
			r := runes[k-1]
			if unicode.IsSpace(r) || r == ',' || r == ';' || r == '/' || r == ':' || r == '}' || r == ']' {
				cut = k
				break
			}
		}
		seg := strings.TrimRightFunc(string(runes[start:cut]), unicode.IsSpace)
		if seg == "" {
			seg = string(runes[start:cut])
		}
		out = append(out, seg)
		start = cut
		for start < len(runes) && runes[start] == ' ' {
			start++
		}
	}
	return out
}

func kindAccent(kind, badge string) color.NRGBA {
	if strings.Contains(badge, "ERROR") || strings.Contains(badge, "FAILED") {
		return color.NRGBA{R: 248, G: 113, B: 113, A: 255}
	}
	switch kind {
	case "user_prompt":
		return color.NRGBA{R: 52, G: 211, B: 153, A: 255}
	case "thought":
		return color.NRGBA{R: 167, G: 139, B: 250, A: 255}
	case "tool_call":
		return color.NRGBA{R: 251, G: 191, B: 36, A: 255}
	case "tool_result":
		return color.NRGBA{R: 56, G: 189, B: 248, A: 255}
	case "assistant_response":
		return color.NRGBA{R: 110, G: 231, B: 183, A: 255}
	case "command":
		return color.NRGBA{R: 52, G: 211, B: 153, A: 255}
	default:
		return color.NRGBA{R: 148, G: 163, B: 184, A: 255}
	}
}

// paintTextCell renders a high-contrast 784×490 telemetry or shell-command card
// into one quadrant of a 1568×980 2×2 sheet.
func paintTextCell(dst *image.NRGBA, col, row int, cell Cell) {
	ox := col * sheetCellW
	oy := row * sheetCellH
	card := image.Rect(ox+2, oy+2, ox+sheetCellW-2, oy+sheetCellH-bandH)
	fill(dst, card, color.NRGBA{R: 15, G: 23, B: 42, A: 255})
	strokeRect(dst, card, color.NRGBA{R: 30, G: 41, B: 59, A: 255})

	header := image.Rect(ox+3, oy+3, ox+sheetCellW-3, oy+3+textHeaderH)
	fill(dst, header, color.NRGBA{R: 19, G: 28, B: 46, A: 255})
	fill(dst, image.Rect(ox+3, oy+3+textHeaderH, ox+sheetCellW-3, oy+4+textHeaderH), color.NRGBA{R: 30, G: 41, B: 59, A: 255})

	accent := kindAccent(cell.Kind, cell.Badge)
	fill(dst, image.Rect(ox+3, oy+3, ox+7, oy+sheetCellH-bandH-1), accent)

	bold, _ := boldFace()
	sub, _ := subFace()
	mono, _ := monoFace()
	label, _ := labelFace()

	badge := cell.Badge
	if badge == "" {
		badge = strings.ToUpper(cell.Kind)
	}
	hx := ox + textPadX
	hy := oy + 27
	if bold != nil {
		drawLine(dst, bold, hx, hy, badge, accent)
		hx += font.MeasureString(bold, badge).Round() + 12
	}
	pageTag := ""
	pageW := 0
	if cell.Pages > 1 && sub != nil {
		pageTag = "p. " + strconv.Itoa(cell.Page) + "/" + strconv.Itoa(cell.Pages)
		pageW = font.MeasureString(sub, pageTag).Round() + 14
	}
	if sub != nil && cell.Subtitle != "" {
		avail := (ox + sheetCellW - 14 - pageW) - hx
		if avail > 40 {
			drawLine(dst, sub, hx, hy, fitWidth(sub, cell.Subtitle, avail), color.NRGBA{R: 148, G: 163, B: 184, A: 255})
		}
	}
	if sub != nil && pageTag != "" {
		px := ox + sheetCellW - 12 - font.MeasureString(sub, pageTag).Round()
		drawLine(dst, sub, px, hy, pageTag, color.NRGBA{R: 203, G: 213, B: 225, A: 255})
	}

	if mono != nil {
		y := oy + 3 + textHeaderH + 21
		maxY := oy + sheetCellH - bandH - 6
		for _, line := range cell.Lines {
			if y > maxY {
				break
			}
			ink := color.NRGBA{R: 241, G: 245, B: 249, A: 255}
			switch {
			case strings.HasPrefix(line, "$ "):
				ink = color.NRGBA{R: 110, G: 231, B: 183, A: 255}
			case line == "args:" || line == "result:" || strings.HasPrefix(line, "tool: ") || strings.HasPrefix(line, "args: ") || strings.HasPrefix(line, "note: "):
				ink = color.NRGBA{R: 147, G: 197, B: 253, A: 255}
			case strings.HasPrefix(line, "… ["):
				ink = color.NRGBA{R: 251, G: 191, B: 36, A: 255}
			}
			drawLine(dst, mono, ox+textPadX, y, line, ink)
			y += textLineH
		}
	}

	bandTop := oy + sheetCellH - bandH
	band := image.Rect(ox, bandTop, ox+sheetCellW, bandTop+bandH)
	fill(dst, band, color.NRGBA{R: 8, G: 12, B: 20, A: 255})
	if label != nil && cell.Title != "" {
		drawLine(dst, label, ox+12, bandTop+32, fitWidth(label, cell.Title, sheetCellW-24), color.NRGBA{R: 248, G: 250, B: 252, A: 255})
	}
}

func strokeRect(dst *image.NRGBA, r image.Rectangle, c color.NRGBA) {
	r = r.Intersect(dst.Bounds())
	if r.Empty() {
		return
	}
	for x := r.Min.X; x < r.Max.X; x++ {
		dst.SetNRGBA(x, r.Min.Y, c)
		dst.SetNRGBA(x, r.Max.Y-1, c)
	}
	for y := r.Min.Y; y < r.Max.Y; y++ {
		dst.SetNRGBA(r.Min.X, y, c)
		dst.SetNRGBA(r.Max.X-1, y, c)
	}
}

// drawTelemetryThumb renders a compact telemetry tile inside the multi-row
// overview storyboard (get_step_preview / /s/{id}/preview).
func drawTelemetryThumb(dst *image.NRGBA, s Source) {
	b := dst.Bounds()
	draw.Draw(dst, b, &image.Uniform{color.NRGBA{R: 15, G: 23, B: 42, A: 255}}, image.Point{}, draw.Src)
	accent := kindAccent(s.Kind, s.Badge)
	draw.Draw(dst, image.Rect(b.Min.X, b.Min.Y, b.Min.X+4, b.Max.Y), &image.Uniform{accent}, image.Point{}, draw.Src)
	head := s.Badge
	if head == "" {
		head = strings.ToUpper(s.Kind)
	}
	d := font.Drawer{Dst: dst, Src: image.NewUniform(accent), Face: basicfont.Face7x13}
	d.Dot = fixed.P(10, 16)
	d.DrawString(compactRunes(head, (b.Dx()-16)/7))

	bodyDrawer := font.Drawer{Dst: dst, Src: image.NewUniform(color.NRGBA{R: 226, G: 232, B: 240, A: 255}), Face: basicfont.Face7x13}
	y := 32
	text := s.Text
	if text == "" && len(s.Lines) > 0 {
		text = strings.Join(s.Lines, " ")
	}
	for _, line := range wrapRunes(text, (b.Dx()-16)/7) {
		if y > b.Dy()-22 {
			break
		}
		bodyDrawer.Dot = fixed.P(10, y)
		bodyDrawer.DrawString(line)
		y += 14
	}
}

func compactRunes(s string, cols int) string {
	if cols < 4 {
		cols = 4
	}
	r := []rune(s)
	if len(r) <= cols {
		return s
	}
	return string(r[:cols-1]) + "…"
}

func wrapRunes(s string, cols int) []string {
	if cols < 8 {
		cols = 8
	}
	s = strings.Join(strings.Fields(s), " ")
	var out []string
	r := []rune(s)
	for len(r) > 0 {
		if len(r) <= cols {
			out = append(out, string(r))
			break
		}
		out = append(out, string(r[:cols]))
		r = r[cols:]
	}
	if len(out) == 0 {
		return []string{""}
	}
	for i := range out {
		if !utf8.ValidString(out[i]) {
			out[i] = strings.ToValidUTF8(out[i], "")
		}
	}
	return out
}

var (
	extraFontsOnce sync.Once
	monoFontParsed *opentype.Font
	boldFontParsed *opentype.Font
	subFontParsed  *opentype.Font

	monoASCIIOnce  sync.Once
	monoASCIIReady bool
	monoASCIIAdv   [128]fixed.Int26_6
	monoASCIIOkay  [128]bool
)

func initMonoASCIIAdvances() {
	monoASCIIOnce.Do(func() {
		f, err := monoFace()
		if err != nil || f == nil {
			return
		}
		for r := rune(0); r < 128; r++ {
			a, ok := f.GlyphAdvance(r)
			monoASCIIAdv[r] = a
			monoASCIIOkay[r] = ok
		}
		monoASCIIReady = true
	})
}

func initExtraFonts() {
	extraFontsOnce.Do(func() {
		monoFontParsed, _ = opentype.Parse(gomono.TTF)
		boldFontParsed, _ = opentype.Parse(gobold.TTF)
		subFontParsed, _ = opentype.Parse(goregular.TTF)
	})
}

func monoFace() (font.Face, error) {
	initExtraFonts()
	if monoFontParsed == nil {
		return nil, nil
	}
	return opentype.NewFace(monoFontParsed, &opentype.FaceOptions{Size: 14, DPI: 72, Hinting: font.HintingFull})
}

func boldFace() (font.Face, error) {
	initExtraFonts()
	if boldFontParsed == nil {
		return nil, nil
	}
	return opentype.NewFace(boldFontParsed, &opentype.FaceOptions{Size: 13, DPI: 72, Hinting: font.HintingFull})
}

func subFace() (font.Face, error) {
	initExtraFonts()
	if subFontParsed == nil {
		return nil, nil
	}
	return opentype.NewFace(subFontParsed, &opentype.FaceOptions{Size: 13, DPI: 72, Hinting: font.HintingFull})
}
