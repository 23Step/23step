// Package preview builds one still grid from a step's frames and command entries.
package preview

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"strings"

	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"
)

const (
	// MaxBytes is the stored and returned cap for a preview.
	MaxBytes = 1_500_000
	// MaxFrames is the sampling budget.
	MaxFrames = 40
	// CellW is the starting width of one grid cell.
	CellW = 240
	// ThumbW is the list thumbnail width. It is the same grid, scaled down.
	ThumbW = 480
)

// Source is one timeline entry. Kind is "frame", "command", or an OTLP
// telemetry event kind ("user_prompt", "thought", "tool_call", "tool_result",
// "assistant_response", "subagent", "session").
type Source struct {
	Kind    string
	Branch  string
	EntryID string
	Seq     int
	Trigger string
	Text    string
	PNG     []byte
	X       int
	Y       int
	ScreenW int
	ScreenH int
	// AtMS is the entry time in Unix milliseconds. HasAt is false when unknown.
	AtMS  int64
	HasAt bool
	// Mark is how a key frame was aimed. "focus" is the focused element's
	// centre from a browser event. "pointer" is an X key with no element,
	// aimed at the pointer. Clicks leave it empty.
	Mark          string
	Badge         string
	Subtitle      string
	Lines         []string
	Page          int
	Pages         int
	TimelineIndex int
}

// Result is a cached preview. Image is the grid. Thumb is the first cell.
type Result struct {
	Image       []byte
	MIME        string
	Thumb       []byte
	Seqs        []int
	Kinds       []string
	DurationMS  int
	Fingerprint string
}

// SampleIndex picks up to max indexes from n entries. The first and last
// indexes are always included. max must be at least 2 when n > 1.
func SampleIndex(n, max int) []int {
	if n <= 0 {
		return nil
	}
	if max < 1 || n <= max {
		out := make([]int, n)
		for i := range out {
			out[i] = i
		}
		return out
	}
	if max == 1 {
		return []int{0}
	}
	out := make([]int, 0, max)
	seen := map[int]bool{}
	for i := 0; i < max; i++ {
		idx := i * (n - 1) / (max - 1)
		if seen[idx] {
			continue
		}
		seen[idx] = true
		out = append(out, idx)
	}
	return out
}

// Fingerprint identifies every source so a changed frame invalidates the cache.
func Fingerprint(sources []Source, indexes []int) string {
	h := sha256.New()
	for _, i := range indexes {
		s := sources[i]
		h.Write([]byte(s.Kind))
		h.Write([]byte{0})
		var seq [8]byte
		for b := 0; b < 8; b++ {
			seq[b] = byte(s.Seq >> (8 * b))
		}
		h.Write(seq[:])
		if s.HasAt {
			h.Write([]byte{1})
		} else {
			h.Write([]byte{0})
		}
		var at [8]byte
		for b := 0; b < 8; b++ {
			at[b] = byte(uint64(s.AtMS) >> (8 * b))
		}
		h.Write(at[:])
		h.Write([]byte(s.Trigger))
		h.Write([]byte{0})
		h.Write([]byte(s.Badge))
		h.Write([]byte{0})
		h.Write([]byte(s.Subtitle))
		h.Write([]byte{0})
		h.Write([]byte(s.Text))
		h.Write([]byte{0})
		for _, ln := range s.Lines {
			h.Write([]byte(ln))
			h.Write([]byte{'\n'})
		}
		h.Write([]byte{0})
		h.Write(s.PNG)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Build samples sources and encodes one labeled grid. It shrinks the sample
// until the image is within MaxBytes, then falls back to JPEG.
func Build(sources []Source) (Result, error) {
	var last built
	frames := MaxFrames
	width := CellW
	for {
		idx := SampleIndex(len(sources), frames)
		res, err := buildAt(sources, idx, width)
		if err != nil {
			return Result{}, err
		}
		last = res
		if len(res.Image) <= MaxBytes {
			return res.Result, nil
		}
		if frames > 8 {
			frames = frames * 2 / 3
			if frames < 2 && len(sources) > 1 {
				frames = 2
			}
			continue
		}
		if width > 120 {
			width = width * 3 / 4
			frames = MaxFrames
			continue
		}
		break
	}
	jpg, err := encodeJPEG(last.grid, 70)
	if err != nil {
		return last.Result, nil
	}
	last.Image = jpg
	last.MIME = "image/jpeg"
	return last.Result, nil
}

type built struct {
	Result
	grid image.Image
}

func buildAt(sources []Source, idx []int, width int) (built, error) {
	if len(idx) == 0 {
		return built{}, nil
	}
	height := width * 10 / 16
	if height < 1 {
		height = 1
	}
	cells := make([]*image.NRGBA, len(idx))
	for n, i := range idx {
		cells[n] = renderSource(sources[i], width, height)
	}
	grid := storyboard(cells)
	pngBytes, err := encodePNG(grid)
	if err != nil {
		return built{}, err
	}
	thumb, err := encodePNG(downscale(grid, ThumbW))
	if err != nil {
		return built{}, err
	}
	seqs := make([]int, len(idx))
	kinds := make([]string, len(idx))
	for i, at := range idx {
		seqs[i] = sources[at].Seq
		kinds[i] = sources[at].Kind
	}
	return built{
		Result: Result{
			Image:       pngBytes,
			MIME:        "image/png",
			Thumb:       thumb,
			Seqs:        seqs,
			Kinds:       kinds,
			DurationMS:  durationMS(sources, idx),
			Fingerprint: Fingerprint(sources, idx),
		},
		grid: grid,
	}, nil
}

func durationMS(sources []Source, idx []int) int {
	if len(idx) < 2 {
		return 0
	}
	a := sources[idx[0]]
	b := sources[idx[len(idx)-1]]
	if !a.HasAt || !b.HasAt || b.AtMS < a.AtMS {
		return 0
	}
	return int(b.AtMS - a.AtMS)
}

func renderSource(s Source, w, h int) *image.NRGBA {
	dst := image.NewNRGBA(image.Rect(0, 0, w, h))
	draw.Draw(dst, dst.Bounds(), &image.Uniform{color.NRGBA{R: 11, G: 15, B: 23, A: 255}}, image.Point{}, draw.Src)
	if s.Kind == "command" {
		drawTerminal(dst, s.Text)
	} else if len(s.PNG) > 0 {
		if src, err := png.Decode(bytes.NewReader(s.PNG)); err == nil {
			fitDraw(dst, src)
			drawMarker(dst, s)
		}
	} else if s.Kind != "" && s.Kind != "frame" {
		drawTelemetryThumb(dst, s)
	}
	drawSeq(dst, s.Seq, s.Trigger)
	return dst
}

func fitDraw(dst *image.NRGBA, src image.Image) {
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	if sw < 1 || sh < 1 {
		return
	}
	dw, dh := dst.Bounds().Dx(), dst.Bounds().Dy()
	scale := float64(dw) / float64(sw)
	if float64(sh)*scale > float64(dh) {
		scale = float64(dh) / float64(sh)
	}
	nw := int(float64(sw) * scale)
	nh := int(float64(sh) * scale)
	if nw < 1 {
		nw = 1
	}
	if nh < 1 {
		nh = 1
	}
	ox := (dw - nw) / 2
	oy := (dh - nh) / 2
	scaled := scaleNearest(src, nw, nh)
	draw.Draw(dst, image.Rect(ox, oy, ox+nw, oy+nh), scaled, image.Point{}, draw.Src)
}

func scaleNearest(src image.Image, w, h int) *image.NRGBA {
	sb := src.Bounds()
	dst := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		sy := sb.Min.Y + y*sb.Dy()/h
		for x := 0; x < w; x++ {
			sx := sb.Min.X + x*sb.Dx()/w
			r, g, b, a := src.At(sx, sy).RGBA()
			dst.SetNRGBA(x, y, color.NRGBA{uint8(r >> 8), uint8(g >> 8), uint8(b >> 8), uint8(a >> 8)})
		}
	}
	return dst
}

func drawMarker(dst *image.NRGBA, s Source) {
	if s.Trigger != "click" && s.Trigger != "key" {
		return
	}
	w, h := dst.Bounds().Dx(), dst.Bounds().Dy()
	x, y := w/2, h/2
	if s.ScreenW > 0 && s.ScreenH > 0 {
		x = s.X * w / s.ScreenW
		y = s.Y * h / s.ScreenH
	}
	col := color.NRGBA{R: 248, G: 113, B: 113, A: 255}
	if s.Trigger == "key" {
		col = color.NRGBA{R: 147, G: 197, B: 253, A: 255}
	}
	for dy := -6; dy <= 6; dy++ {
		for dx := -6; dx <= 6; dx++ {
			if dx*dx+dy*dy > 36 || dx*dx+dy*dy < 16 {
				continue
			}
			px, py := x+dx, y+dy
			if px >= 0 && py >= 0 && px < w && py < h {
				dst.SetNRGBA(px, py, col)
			}
		}
	}
}

func drawTerminal(dst *image.NRGBA, text string) {
	b := dst.Bounds()
	draw.Draw(dst, b, &image.Uniform{color.NRGBA{R: 7, G: 17, B: 13, A: 255}}, image.Point{}, draw.Src)
	for i, c := range []color.NRGBA{{248, 113, 113, 255}, {251, 191, 36, 255}, {52, 211, 153, 255}} {
		draw.Draw(dst, image.Rect(12+i*16, 12, 22+i*16, 22), &image.Uniform{c}, image.Point{}, draw.Src)
	}
	d := font.Drawer{Dst: dst, Src: image.NewUniform(color.NRGBA{R: 209, G: 250, B: 229, A: 255}), Face: basicfont.Face7x13}
	y := 40
	for _, line := range wrap(text, (b.Dx()-16)/7) {
		if y > b.Dy()-8 {
			break
		}
		d.Dot = fixed.P(12, y)
		d.DrawString(line)
		y += 16
	}
}

func wrap(s string, cols int) []string {
	if cols < 8 {
		cols = 8
	}
	s = strings.ReplaceAll(s, "\n", " ")
	var lines []string
	for len(s) > 0 {
		if len(s) <= cols {
			lines = append(lines, s)
			break
		}
		lines = append(lines, s[:cols])
		s = s[cols:]
	}
	if len(lines) == 0 {
		lines = []string{""}
	}
	return lines
}

func drawSeq(dst *image.NRGBA, seq int, trigger string) {
	label := "seq " + itoa(seq)
	if trigger == "click" || trigger == "key" {
		label += " " + trigger
	}
	w := len(label)*7 + 8
	b := dst.Bounds()
	x0 := 6
	y0 := b.Max.Y - 18
	x1 := x0 + w
	if x1 > b.Max.X-6 {
		x1 = b.Max.X - 6
	}
	draw.Draw(dst, image.Rect(x0, y0, x1, b.Max.Y-6), &image.Uniform{color.NRGBA{A: 190}}, image.Point{}, draw.Over)
	d := font.Drawer{Dst: dst, Src: image.White, Face: basicfont.Face7x13}
	d.Dot = fixed.P(x0+4, y0+12)
	d.DrawString(label)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	if n < 0 {
		return "-" + itoa(-n)
	}
	var b [16]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

func storyboard(cells []*image.NRGBA) *image.NRGBA {
	cols := 4
	if len(cells) < cols {
		cols = len(cells)
	}
	if cols < 1 {
		cols = 1
	}
	cellW := cells[0].Bounds().Dx()
	cellH := cells[0].Bounds().Dy()
	gap := 4
	rows := (len(cells) + cols - 1) / cols
	dst := image.NewNRGBA(image.Rect(0, 0, cols*cellW+(cols-1)*gap, rows*cellH+(rows-1)*gap))
	draw.Draw(dst, dst.Bounds(), &image.Uniform{color.NRGBA{R: 11, G: 15, B: 23, A: 255}}, image.Point{}, draw.Src)
	for i, cell := range cells {
		x := (i % cols) * (cellW + gap)
		y := (i / cols) * (cellH + gap)
		draw.Draw(dst, image.Rect(x, y, x+cellW, y+cellH), cell, cell.Bounds().Min, draw.Src)
	}
	return dst
}

func downscale(src image.Image, maxW int) image.Image {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= maxW || w < 1 || h < 1 {
		return src
	}
	nh := h * maxW / w
	if nh < 1 {
		nh = 1
	}
	return scaleNearest(src, maxW, nh)
}

func encodePNG(img image.Image) ([]byte, error) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func encodeJPEG(img image.Image, quality int) ([]byte, error) {
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
