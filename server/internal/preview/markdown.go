package preview

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/goitalic"
	"golang.org/x/image/font/gofont/gomono"
	"golang.org/x/image/font/gofont/gomonobold"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/opentype"
)

// Markdown pages are a fixed 16:10 canvas so they sit in the step viewer like a
// screenshot and drawings and pins use the same normalized coordinates.
const (
	MarkdownPageW   = 1600
	MarkdownPageH   = 1000
	MaxMarkdownPage = 24

	mdHeaderH = 64
	mdMarginX = 88
	mdTop     = mdHeaderH + 40
	mdBottom  = 48
)

var (
	mdInk     = color.NRGBA{R: 31, G: 35, B: 40, A: 255}
	mdHeading = color.NRGBA{R: 15, G: 23, B: 42, A: 255}
	mdMuted   = color.NRGBA{R: 87, G: 96, B: 106, A: 255}
	mdLink    = color.NRGBA{R: 9, G: 105, B: 218, A: 255}
	mdRule    = color.NRGBA{R: 208, G: 215, B: 222, A: 255}
	mdCodeBg  = color.NRGBA{R: 243, G: 244, B: 246, A: 255}
	mdPaper   = color.NRGBA{R: 255, G: 255, B: 255, A: 255}
	mdBand    = color.NRGBA{R: 246, G: 248, B: 250, A: 255}
	mdAccent  = color.NRGBA{R: 52, G: 211, B: 153, A: 255}
)

type mdStyle int

const (
	stNormal mdStyle = iota
	stBold
	stItalic
	stCode
	stLink
)

type mdFonts struct {
	body, bold, italic, code, codeBold                  font.Face
	h1, h2, h3, header                                  font.Face
	bodySize, codeSize, h1Size, h2Size, h3Size, hdrSize float64
}

var (
	mdFontOnce                                     sync.Once
	mdRegular, mdBoldF, mdItalicF, mdMono, mdMonoB *opentype.Font
)

func newMDFonts() (*mdFonts, error) {
	var err error
	mdFontOnce.Do(func() {
		var e error
		if mdRegular, e = opentype.Parse(goregular.TTF); e != nil {
			err = e
		}
		if mdBoldF, e = opentype.Parse(gobold.TTF); e != nil {
			err = e
		}
		if mdItalicF, e = opentype.Parse(goitalic.TTF); e != nil {
			err = e
		}
		if mdMono, e = opentype.Parse(gomono.TTF); e != nil {
			err = e
		}
		if mdMonoB, e = opentype.Parse(gomonobold.TTF); e != nil {
			err = e
		}
	})
	if err != nil {
		return nil, err
	}
	if mdRegular == nil || mdBoldF == nil || mdItalicF == nil || mdMono == nil || mdMonoB == nil {
		return nil, errFonts
	}
	f := &mdFonts{bodySize: 25, codeSize: 21, h1Size: 44, h2Size: 35, h3Size: 29, hdrSize: 22}
	face := func(fn *opentype.Font, size float64) font.Face {
		ff, e := opentype.NewFace(fn, &opentype.FaceOptions{Size: size, DPI: 72, Hinting: font.HintingFull})
		if e != nil {
			err = e
		}
		return ff
	}
	f.body = face(mdRegular, f.bodySize)
	f.bold = face(mdBoldF, f.bodySize)
	f.italic = face(mdItalicF, f.bodySize)
	f.code = face(mdMono, f.codeSize)
	f.codeBold = face(mdMonoB, f.codeSize)
	f.h1 = face(mdBoldF, f.h1Size)
	f.h2 = face(mdBoldF, f.h2Size)
	f.h3 = face(mdBoldF, f.h3Size)
	f.header = face(mdBoldF, f.hdrSize)
	return f, err
}

type mdFontErr string

func (e mdFontErr) Error() string { return string(e) }

const errFonts = mdFontErr("markdown fonts unavailable")

// mdRow is one laid-out line. draw paints it with its top edge at y.
type mdRow struct {
	h    int
	gap  int // space before the row; dropped at the top of a page
	keep int // when > 1, this row and the next keep-1 rows stay on one page if they fit
	draw func(dst *image.NRGBA, y int)
}

type mdRun struct {
	text  string
	style mdStyle
}

// MarkdownPages renders markdown as a series of PNG pages. title is shown in
// the page header. At most MaxMarkdownPage pages are produced; a longer
// document ends with a truncation note.
func MarkdownPages(title, md string) ([][]byte, error) {
	f, err := newMDFonts()
	if err != nil {
		return nil, err
	}
	rows := layoutMarkdown(f, md)
	pages := paginate(rows)
	truncated := false
	if len(pages) > MaxMarkdownPage {
		pages = pages[:MaxMarkdownPage]
		truncated = true
	}
	if len(pages) == 0 {
		pages = [][]mdRow{nil}
	}
	out := make([][]byte, 0, len(pages))
	for i, pg := range pages {
		img := image.NewNRGBA(image.Rect(0, 0, MarkdownPageW, MarkdownPageH))
		fill(img, img.Bounds(), mdPaper)
		paintHeader(img, f, title, i+1, len(pages))
		y := mdTop
		for j, r := range pg {
			if j > 0 {
				y += r.gap
			}
			r.draw(img, y)
			y += r.h
		}
		if truncated && i == len(pages)-1 {
			note := "… document truncated after " + strconv.Itoa(MaxMarkdownPage) + " pages"
			drawLine(img, f.italic, mdMarginX, MarkdownPageH-18, note, mdMuted)
		}
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			return nil, err
		}
		out = append(out, buf.Bytes())
	}
	return out, nil
}

func paintHeader(dst *image.NRGBA, f *mdFonts, title string, page, pages int) {
	fill(dst, image.Rect(0, 0, MarkdownPageW, mdHeaderH), mdBand)
	fill(dst, image.Rect(0, mdHeaderH-1, MarkdownPageW, mdHeaderH), mdRule)
	fill(dst, image.Rect(0, 0, 6, mdHeaderH), mdAccent)
	base := mdHeaderH/2 + int(f.hdrSize*0.36)
	tag := "MARKDOWN"
	drawLine(dst, f.codeBold, 28, base, tag, mdMuted)
	x := 28 + font.MeasureString(f.codeBold, tag).Round() + 18
	pageTag := ""
	if pages > 1 {
		pageTag = strconv.Itoa(page) + " / " + strconv.Itoa(pages)
	}
	pw := 0
	if pageTag != "" {
		pw = font.MeasureString(f.code, pageTag).Round()
		drawLine(dst, f.code, MarkdownPageW-28-pw, base, pageTag, mdMuted)
	}
	drawLine(dst, f.header, x, base, fitWidth(f.header, title, MarkdownPageW-x-pw-60), mdHeading)
}

func paginate(rows []mdRow) [][]mdRow {
	avail := MarkdownPageH - mdTop - mdBottom
	var pages [][]mdRow
	var cur []mdRow
	used := 0
	for i, r := range rows {
		need := r.h
		if len(cur) > 0 {
			need += r.gap
		}
		breakNow := len(cur) > 0 && used+need > avail
		if !breakNow && len(cur) > 0 && r.keep > 1 {
			// Move a short block (heading + first line, small code block or
			// table) to the next page instead of splitting it.
			group := need
			for k := i + 1; k < i+r.keep && k < len(rows); k++ {
				group += rows[k].gap + rows[k].h
			}
			if used+group > avail && group-need+r.h <= avail {
				breakNow = true
			}
		}
		if breakNow {
			pages = append(pages, cur)
			cur = nil
			used = 0
			need = r.h
		}
		cur = append(cur, r)
		used += need
	}
	if len(cur) > 0 {
		pages = append(pages, cur)
	}
	return pages
}

// keepTogether marks rows as one block for pagination when it is short.
func keepTogether(rows []mdRow, extra int) []mdRow {
	if n := len(rows) + extra; len(rows) > 0 && n <= 16 {
		rows[0].keep = n
	}
	return rows
}

var (
	reHeading = regexp.MustCompile(`^(#{1,6})\s+(.*?)\s*#*\s*$`)
	reBullet  = regexp.MustCompile(`^(\s*)([-*+])\s+(.*)$`)
	reOrdered = regexp.MustCompile(`^(\s*)(\d{1,4})[.)]\s+(.*)$`)
	reRule    = regexp.MustCompile(`^\s*(?:(?:-\s*){3,}|(?:\*\s*){3,}|(?:_\s*){3,})$`)
	reTask    = regexp.MustCompile(`^\[( |x|X)\]\s+`)
	reAlert   = regexp.MustCompile(`^\[!(NOTE|TIP|IMPORTANT|WARNING|CAUTION)\]\s*$`)
	reTableSp = regexp.MustCompile(`^\s*\|?\s*:?-{2,}:?\s*(\|\s*:?-{2,}:?\s*)*\|?\s*$`)
)

func layoutMarkdown(f *mdFonts, md string) []mdRow {
	md = strings.ReplaceAll(md, "\r\n", "\n")
	md = strings.ReplaceAll(md, "\r", "\n")
	md = strings.ReplaceAll(md, "\t", "    ")
	md = stripFrontMatter(md)
	lines := strings.Split(md, "\n")
	width := MarkdownPageW - 2*mdMarginX
	var rows []mdRow
	bodyLH := int(f.bodySize * 1.55)
	codeLH := int(f.codeSize * 1.5)
	para := []string{}
	flush := func() {
		if len(para) == 0 {
			return
		}
		text := strings.Join(para, " ")
		para = para[:0]
		rows = append(rows, wrapRuns(f, parseInline(text), mdMarginX, width, bodyLH, 18, mdInk, f.body)...)
	}
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		trim := strings.TrimSpace(line)
		switch {
		case trim == "":
			flush()
			continue
		case strings.HasPrefix(trim, "```") || strings.HasPrefix(trim, "~~~"):
			flush()
			fence := trim[:3]
			lang := strings.TrimSpace(trim[3:])
			var code []string
			for i++; i < len(lines); i++ {
				if strings.HasPrefix(strings.TrimSpace(lines[i]), fence) {
					break
				}
				code = append(code, lines[i])
			}
			if lang == "mermaid" {
				code = append([]string{"%% mermaid diagram source"}, code...)
			}
			rows = append(rows, keepTogether(codeRows(f, code, width, codeLH), 0)...)
			continue
		case reRule.MatchString(trim):
			flush()
			rows = append(rows, mdRow{h: 2, gap: 22, draw: func(dst *image.NRGBA, y int) {
				fill(dst, image.Rect(mdMarginX, y, MarkdownPageW-mdMarginX, y+2), mdRule)
			}})
			continue
		}
		if m := reHeading.FindStringSubmatch(trim); m != nil {
			flush()
			level := len(m[1])
			face, lh, gap := f.h3, int(f.h3Size*1.4), 26
			switch level {
			case 1:
				face, lh, gap = f.h1, int(f.h1Size*1.3), 34
			case 2:
				face, lh, gap = f.h2, int(f.h2Size*1.35), 30
			}
			runs := parseInline(m[2])
			for k := range runs {
				if runs[k].style == stNormal || runs[k].style == stItalic {
					runs[k].style = stBold
				}
			}
			hr := wrapRunsFace(f, runs, mdMarginX, width, lh, gap, mdHeading, face)
			extra := 1
			if level <= 2 {
				extra = 2
			}
			rows = append(rows, keepTogether(hr, extra)...)
			if level <= 2 {
				rows = append(rows, mdRow{h: 1, gap: 6, draw: func(dst *image.NRGBA, y int) {
					fill(dst, image.Rect(mdMarginX, y, MarkdownPageW-mdMarginX, y+1), mdRule)
				}})
			}
			continue
		}
		if strings.HasPrefix(trim, ">") {
			flush()
			var quote []string
			for ; i < len(lines); i++ {
				t := strings.TrimSpace(lines[i])
				if !strings.HasPrefix(t, ">") {
					i--
					break
				}
				quote = append(quote, strings.TrimSpace(strings.TrimPrefix(t, ">")))
			}
			rows = append(rows, quoteRows(f, quote, width, bodyLH)...)
			continue
		}
		if strings.HasPrefix(trim, "|") && i+1 < len(lines) && reTableSp.MatchString(lines[i+1]) {
			flush()
			var tbl []string
			for ; i < len(lines); i++ {
				t := strings.TrimSpace(lines[i])
				if !strings.HasPrefix(t, "|") {
					i--
					break
				}
				tbl = append(tbl, t)
			}
			rows = append(rows, keepTogether(tableRows(f, tbl, width, codeLH), 0)...)
			continue
		}
		if m := reBullet.FindStringSubmatch(line); m != nil {
			flush()
			rows = append(rows, listRows(f, len(m[1]), "•", m[3], width, bodyLH)...)
			continue
		}
		if m := reOrdered.FindStringSubmatch(line); m != nil {
			flush()
			rows = append(rows, listRows(f, len(m[1]), m[2]+".", m[3], width, bodyLH)...)
			continue
		}
		para = append(para, trim)
	}
	flush()
	return rows
}

func stripFrontMatter(md string) string {
	if !strings.HasPrefix(md, "---\n") {
		return md
	}
	end := strings.Index(md[4:], "\n---")
	if end < 0 {
		return md
	}
	rest := md[4+end+4:]
	return strings.TrimLeft(rest, "\n")
}

func listRows(f *mdFonts, indent int, marker, text string, width, lh int) []mdRow {
	level := indent / 2
	if level > 5 {
		level = 5
	}
	x := mdMarginX + 8 + level*36
	task, checked := false, false
	if m := reTask.FindStringSubmatch(text); m != nil {
		task, checked = true, m[1] != " "
		text = text[len(m[0]):]
	}
	textX := x + 34
	if !task && len(marker) > 2 {
		textX = x + font.MeasureString(f.body, marker).Round() + 12
	}
	rows := wrapRuns(f, parseInline(text), textX, MarkdownPageW-mdMarginX-textX, lh, 8, mdInk, f.body)
	if len(rows) > 0 {
		inner := rows[0].draw
		mk := marker
		rows[0].draw = func(dst *image.NRGBA, y int) {
			if task {
				// Go fonts have no ballot-box glyphs; draw the checkbox.
				s := int(f.bodySize * 0.72)
				top := y + (lh-s)/2
				box := image.Rect(x, top, x+s, top+s)
				if checked {
					fill(dst, box, mdLink)
					drawCheck(dst, box, mdPaper)
				} else {
					strokeRect(dst, box, mdMuted)
					strokeRect(dst, box.Inset(1), mdMuted)
				}
			} else {
				drawLine(dst, f.body, x, y+baseline(f.bodySize, lh), mk, mdMuted)
			}
			inner(dst, y)
		}
	}
	return rows
}

// drawCheck paints a simple tick inside box.
func drawCheck(dst *image.NRGBA, box image.Rectangle, c color.NRGBA) {
	w := box.Dx()
	x0, y0 := box.Min.X, box.Min.Y
	plot := func(x, y int) {
		for dx := 0; dx < 3; dx++ {
			for dy := 0; dy < 3; dy++ {
				if image.Pt(x+dx, y+dy).In(box) {
					dst.SetNRGBA(x+dx, y+dy, c)
				}
			}
		}
	}
	// short leg from (0.2,0.5) to (0.42,0.72), long leg to (0.8,0.28)
	for i := 0; i <= 20; i++ {
		t := float64(i) / 20
		plot(x0+int(float64(w)*(0.2+0.22*t))-1, y0+int(float64(w)*(0.5+0.22*t))-1)
		plot(x0+int(float64(w)*(0.42+0.38*t))-1, y0+int(float64(w)*(0.72-0.44*t))-1)
	}
}

func quoteRows(f *mdFonts, quote []string, width, lh int) []mdRow {
	label := ""
	if len(quote) > 0 {
		if m := reAlert.FindStringSubmatch(quote[0]); m != nil {
			label = strings.ToUpper(m[1][:1]) + strings.ToLower(m[1][1:])
			quote = quote[1:]
		}
	}
	bar := mdRule
	switch label {
	case "Note":
		bar = color.NRGBA{R: 9, G: 105, B: 218, A: 255}
	case "Tip":
		bar = color.NRGBA{R: 26, G: 127, B: 55, A: 255}
	case "Important":
		bar = color.NRGBA{R: 130, G: 80, B: 223, A: 255}
	case "Warning":
		bar = color.NRGBA{R: 154, G: 103, B: 0, A: 255}
	case "Caution":
		bar = color.NRGBA{R: 207, G: 34, B: 46, A: 255}
	}
	x := mdMarginX + 28
	w := width - 28
	var rows []mdRow
	if label != "" {
		rows = append(rows, mdRow{h: lh, gap: 18, draw: func(dst *image.NRGBA, y int) {
			drawLine(dst, f.bold, x, y+baseline(f.bodySize, lh), label, bar)
		}})
	}
	var para []string
	flush := func(first bool) {
		if len(para) == 0 {
			return
		}
		gap := 6
		if first && label == "" {
			gap = 18
		}
		rows = append(rows, wrapRuns(f, parseInline(strings.Join(para, " ")), x, w, lh, gap, mdMuted, f.body)...)
		para = nil
	}
	first := true
	for _, q := range quote {
		if q == "" {
			flush(first)
			first = false
			continue
		}
		para = append(para, q)
	}
	flush(first)
	for k := range rows {
		inner := rows[k].draw
		h := rows[k].h
		gap := rows[k].gap
		top := k == 0
		rows[k].draw = func(dst *image.NRGBA, y int) {
			y0 := y
			if !top {
				y0 = y - gap
			}
			fill(dst, image.Rect(mdMarginX, y0, mdMarginX+5, y+h), bar)
			inner(dst, y)
		}
	}
	return rows
}

func codeRows(f *mdFonts, code []string, width, lh int) []mdRow {
	for len(code) > 0 && strings.TrimSpace(code[len(code)-1]) == "" {
		code = code[:len(code)-1]
	}
	if len(code) == 0 {
		code = []string{""}
	}
	pad := 22
	maxW := width - 2*pad
	var wrapped []string
	for _, ln := range code {
		if ln == "" {
			wrapped = append(wrapped, "")
			continue
		}
		wrapped = append(wrapped, wrapSingleLine(f.code, ln, maxW)...)
	}
	rows := make([]mdRow, 0, len(wrapped))
	for k, ln := range wrapped {
		text := ln
		first := k == 0
		last := k == len(wrapped)-1
		h := lh
		gap := 0
		if first {
			h += 14
			gap = 18
		}
		if last {
			h += 14
		}
		rows = append(rows, mdRow{h: h, gap: gap, draw: func(dst *image.NRGBA, y int) {
			fill(dst, image.Rect(mdMarginX, y, MarkdownPageW-mdMarginX, y+h), mdCodeBg)
			top := y
			if first {
				top += 14
			}
			drawLine(dst, f.code, mdMarginX+pad, top+baseline(f.codeSize, lh), text, mdInk)
		}})
	}
	return rows
}

func tableRows(f *mdFonts, tbl []string, width, lh int) []mdRow {
	var cells [][]string
	for k, ln := range tbl {
		if k == 1 && reTableSp.MatchString(ln) {
			continue
		}
		ln = strings.TrimSpace(ln)
		ln = strings.TrimPrefix(ln, "|")
		ln = strings.TrimSuffix(ln, "|")
		parts := strings.Split(ln, "|")
		for p := range parts {
			parts[p] = plainInline(strings.TrimSpace(parts[p]))
		}
		cells = append(cells, parts)
	}
	cols := 0
	for _, r := range cells {
		if len(r) > cols {
			cols = len(r)
		}
	}
	if cols == 0 {
		return nil
	}
	colW := make([]int, cols)
	for _, r := range cells {
		for c, v := range r {
			if w := font.MeasureString(f.code, v).Round(); w > colW[c] {
				colW[c] = w
			}
		}
	}
	gutter := 28
	total := 0
	for _, w := range colW {
		total += w + gutter
	}
	limit := width - 24
	if total > limit {
		// Shrink the widest columns until the table fits.
		for total > limit {
			wi := 0
			for c := range colW {
				if colW[c] > colW[wi] {
					wi = c
				}
			}
			if colW[wi] <= 80 {
				break
			}
			colW[wi] -= 20
			total -= 20
		}
	}
	var rows []mdRow
	for ri, r := range cells {
		lines := make([][]string, cols)
		n := 1
		for c := 0; c < cols; c++ {
			v := ""
			if c < len(r) {
				v = r[c]
			}
			lines[c] = wrapSingleLine(f.code, v, colW[c])
			if len(lines[c]) > n {
				n = len(lines[c])
			}
		}
		if n > 6 {
			n = 6
		}
		head := ri == 0
		h := n*lh + 12
		gap := 0
		if head {
			gap = 18
		}
		cl := lines
		rows = append(rows, mdRow{h: h, gap: gap, draw: func(dst *image.NRGBA, y int) {
			if head {
				fill(dst, image.Rect(mdMarginX, y, mdMarginX+total+12, y+h), mdBand)
			}
			fill(dst, image.Rect(mdMarginX, y+h-1, mdMarginX+total+12, y+h), mdRule)
			x := mdMarginX + 12
			face := f.code
			if head {
				face = f.codeBold
			}
			for c := 0; c < cols; c++ {
				for li := 0; li < n && li < len(cl[c]); li++ {
					drawLine(dst, face, x, y+6+li*lh+baseline(f.codeSize, lh), cl[c][li], mdInk)
				}
				x += colW[c] + gutter
			}
		}})
	}
	return rows
}

func baseline(size float64, lh int) int {
	return (lh-int(size))/2 + int(size*0.8)
}

func wrapRuns(f *mdFonts, runs []mdRun, x, width, lh, gap int, ink color.NRGBA, base font.Face) []mdRow {
	return wrapRunsFace(f, runs, x, width, lh, gap, ink, base)
}

type mdWord struct {
	text  string
	style mdStyle
	space bool // a space precedes this word
}

// wrapRunsFace lays out styled runs word by word. base is the face used for
// normal text; bold and italic text use the matching body faces unless base is
// a heading face, which is used for every run.
func wrapRunsFace(f *mdFonts, runs []mdRun, x, width, lh, gap int, ink color.NRGBA, base font.Face) []mdRow {
	heading := base != f.body
	faceFor := func(s mdStyle) font.Face {
		if heading {
			if s == stCode {
				return f.codeBold
			}
			return base
		}
		switch s {
		case stBold:
			return f.bold
		case stItalic:
			return f.italic
		case stCode:
			return f.code
		}
		return f.body
	}
	var words []mdWord
	pendingSpace := false
	for _, r := range runs {
		if r.style == stCode {
			words = append(words, mdWord{text: r.text, style: r.style, space: pendingSpace})
			pendingSpace = false
			continue
		}
		text := r.text
		start := 0
		for idx, ch := range text {
			if unicode.IsSpace(ch) {
				if idx > start {
					words = append(words, mdWord{text: text[start:idx], style: r.style, space: pendingSpace})
				}
				pendingSpace = true
				start = idx + len(string(ch))
			}
		}
		if start < len(text) {
			words = append(words, mdWord{text: text[start:], style: r.style, space: pendingSpace})
			pendingSpace = false
		}
	}
	spaceW := font.MeasureString(base, " ").Round()
	type placed struct {
		x    int
		word mdWord
		w    int
	}
	var lines [][]placed
	var cur []placed
	cx := 0
	for _, w := range words {
		face := faceFor(w.style)
		ww := font.MeasureString(face, w.text).Round()
		if w.style == stCode {
			ww += 12
		}
		lead := 0
		if w.space && len(cur) > 0 {
			lead = spaceW
		}
		if len(cur) > 0 && cx+lead+ww > width {
			lines = append(lines, cur)
			cur = nil
			cx = 0
			lead = 0
		}
		if ww > width && w.style != stCode {
			// A single very long token: hard-break it.
			parts := wrapSingleLine(face, w.text, width)
			for pi, p := range parts {
				pw := font.MeasureString(face, p).Round()
				if pi > 0 || len(cur) > 0 && cx+lead+pw > width {
					if len(cur) > 0 {
						lines = append(lines, cur)
					}
					cur = nil
					cx = 0
					lead = 0
				}
				cur = append(cur, placed{x: cx + lead, word: mdWord{text: p, style: w.style}, w: pw})
				cx += lead + pw
			}
			continue
		}
		cur = append(cur, placed{x: cx + lead, word: w, w: ww})
		cx += lead + ww
	}
	if len(cur) > 0 {
		lines = append(lines, cur)
	}
	size := f.bodySize
	switch base {
	case f.h1:
		size = f.h1Size
	case f.h2:
		size = f.h2Size
	case f.h3:
		size = f.h3Size
	}
	rows := make([]mdRow, 0, len(lines))
	for li, ln := range lines {
		items := ln
		g := 0
		if li == 0 {
			g = gap
		}
		rows = append(rows, mdRow{h: lh, gap: g, draw: func(dst *image.NRGBA, y int) {
			by := y + baseline(size, lh)
			for _, p := range items {
				face := faceFor(p.word.style)
				c := ink
				px := x + p.x
				switch p.word.style {
				case stCode:
					top := y + (lh-int(size))/2 - 2
					fill(dst, image.Rect(px, top, px+p.w, top+int(size)+8), mdCodeBg)
					px += 6
				case stLink:
					c = mdLink
				}
				drawLine(dst, face, px, by, p.word.text, c)
				if p.word.style == stLink {
					fill(dst, image.Rect(x+p.x, by+3, x+p.x+p.w, by+4), mdLink)
				}
			}
		}})
	}
	if len(rows) == 0 {
		rows = append(rows, mdRow{h: lh, gap: gap, draw: func(*image.NRGBA, int) {}})
	}
	return rows
}

var (
	reImage = regexp.MustCompile(`!\[([^\]]*)\]\(([^)]*)\)`)
	reLink  = regexp.MustCompile(`\[([^\]]+)\]\(([^)]*)\)`)
	reHTML  = regexp.MustCompile(`</?[a-zA-Z][^>]*>`)
)

// parseInline splits a line into styled runs: `code`, **bold**, *italic*,
// and [links](url). Images become "[image: alt]".
func parseInline(s string) []mdRun {
	s = reImage.ReplaceAllString(s, "[image: $1]")
	s = reHTML.ReplaceAllString(s, "")
	var out []mdRun
	add := func(text string, st mdStyle) {
		if text == "" {
			return
		}
		if n := len(out); n > 0 && out[n-1].style == st && st != stCode {
			out[n-1].text += text
			return
		}
		out = append(out, mdRun{text: text, style: st})
	}
	var walk func(seg string, st mdStyle)
	walk = func(seg string, st mdStyle) {
		for len(seg) > 0 {
			i := strings.IndexAny(seg, "`*_[\\")
			if i < 0 {
				add(seg, st)
				return
			}
			add(seg[:i], st)
			seg = seg[i:]
			switch seg[0] {
			case '\\':
				if len(seg) > 1 {
					add(seg[1:2], st)
					seg = seg[2:]
				} else {
					seg = seg[1:]
				}
			case '`':
				end := strings.Index(seg[1:], "`")
				if end < 0 {
					add("`", st)
					seg = seg[1:]
					continue
				}
				out = append(out, mdRun{text: seg[1 : 1+end], style: stCode})
				seg = seg[2+end:]
			case '[':
				if m := reLink.FindStringSubmatchIndex(seg); m != nil && m[0] == 0 {
					add(seg[m[2]:m[3]], stLink)
					seg = seg[m[1]:]
					continue
				}
				add("[", st)
				seg = seg[1:]
			default: // * or _
				ch := seg[0]
				// _ inside a word (snake_case) is literal.
				if ch == '_' && lastIsWordChar(out) {
					add("_", st)
					seg = seg[1:]
					continue
				}
				if len(seg) > 1 && seg[1] == ch {
					marker := seg[:2]
					end := strings.Index(seg[2:], marker)
					if end > 0 {
						walk(seg[2:2+end], stBold)
						seg = seg[4+end:]
						continue
					}
					add(marker, st)
					seg = seg[2:]
					continue
				}
				end := strings.IndexByte(seg[1:], ch)
				if end <= 0 || seg[1] == ' ' {
					add(string(ch), st)
					seg = seg[1:]
					continue
				}
				if ch == '_' && 2+end < len(seg) && isWordByte(seg[2+end]) {
					add("_", st)
					seg = seg[1:]
					continue
				}
				inner := stItalic
				if st == stBold {
					inner = stBold
				}
				walk(seg[1:1+end], inner)
				seg = seg[2+end:]
			}
		}
	}
	walk(s, stNormal)
	return out
}

func isWordByte(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

func lastIsWordChar(out []mdRun) bool {
	if len(out) == 0 {
		return false
	}
	t := out[len(out)-1].text
	if t == "" {
		return false
	}
	return isWordByte(t[len(t)-1])
}

func plainInline(s string) string {
	var b strings.Builder
	for _, r := range parseInline(s) {
		b.WriteString(r.text)
	}
	return b.String()
}
