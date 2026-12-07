package preview

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/HugoSmits86/nativewebp"
	xdraw "golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

const (
	sheetCellW = 784
	sheetCellH = 490
	// FramesPerSheet is the 2×2 grid.
	FramesPerSheet = 4
	// SheetW and SheetH are the full sheet. The long edge stays near 1568px
	// so a vision model does not scale the sheet down again. The phone
	// rendition is half of that.
	SheetW      = sheetCellW * 2
	SheetH      = sheetCellH * 2
	SheetPhoneW = SheetW / 2
	SheetPhoneH = SheetH / 2
	// SheetBudget is the size target for one full sheet.
	SheetBudget = 300 * 1024
	// minCropScale is the smallest scale used when a frame only just misses
	// the cell. Larger frames are cropped at 1:1 around the click.
	minCropScale = 0.75
	// bandH is one compact label line, not a second row for the prompt.
	bandH = 44
)

// Cell is one frame inside a sheet. Title is burned into the pixels.
// The prompt is not: it is the same on every cell.
type Cell struct {
	Source
	Title string
}

// SheetCount is the number of 2×2 sheets needed for n image frames.
func SheetCount(n int) int {
	if n <= 0 {
		return 0
	}
	return (n + FramesPerSheet - 1) / FramesPerSheet
}

// CellTitle is the burned first line, for example "#12 click · 15:04:05".
func CellTitle(seq int, trigger, ts string) string {
	if trigger == "" {
		trigger = "frame"
	}
	label := "#" + strconv.Itoa(seq) + " " + trigger
	if clock := shortClock(ts); clock != "" {
		label += " · " + clock
	}
	return label
}

func shortClock(ts string) string {
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		parsed, err := time.Parse(layout, ts)
		if err == nil {
			return parsed.UTC().Format("15:04:05")
		}
	}
	return ""
}

// Sheet paints up to four cells in seq order. Missing cells stay blank.
// width SheetW is the native sheet. Anything smaller is a Lanczos half-size
// for phones. The encoding is lossless WebP, or JPEG when that exceeds SheetBudget.
func Sheet(cells []Cell, width int) ([]byte, string, error) {
	full := paintSheet(cells)
	out := image.Image(full)
	outW, outH := SheetW, SheetH
	if width < SheetW {
		outW, outH = SheetPhoneW, SheetPhoneH
		out = scaleLanczos(full, outW, outH)
	}
	return encodeSheet(out)
}

func paintSheet(cells []Cell) *image.NRGBA {
	dst := image.NewNRGBA(image.Rect(0, 0, SheetW, SheetH))
	fill(dst, dst.Bounds(), color.NRGBA{R: 11, G: 15, B: 23, A: 255})
	face, _ := labelFace()
	for i := 0; i < FramesPerSheet && i < len(cells); i++ {
		cell := cells[i]
		if len(cell.PNG) == 0 {
			if len(cell.Lines) > 0 || cell.Text != "" || cell.Badge != "" {
				if len(cell.Lines) == 0 && cell.Text != "" {
					cell.Lines = strings.Split(cell.Text, "\n")
				}
				paintTextCell(dst, i%2, i/2, cell)
			}
			continue
		}
		src, err := png.Decode(bytes.NewReader(cell.PNG))
		if err != nil {
			continue
		}
		crop, mx, my := cropCell(src, cell.Source)
		col := i % 2
		row := i / 2
		ox := col * sheetCellW
		oy := row * sheetCellH
		xdraw.Draw(dst, image.Rect(ox, oy, ox+sheetCellW, oy+sheetCellH), crop, crop.Bounds().Min, xdraw.Src)
		cx := ox + mx
		cy := oy + my
		bandTop := row*sheetCellH + sheetCellH - bandH
		if cy >= bandTop && cy < (row+1)*sheetCellH {
			bandTop = row * sheetCellH
		}
		band := image.Rect(col*sheetCellW, bandTop, (col+1)*sheetCellW, bandTop+bandH)
		fill(dst, band, color.NRGBA{R: 8, G: 12, B: 20, A: 255})
		if face != nil && cell.Title != "" {
			drawLine(dst, face, col*sheetCellW+12, bandTop+32, fitWidth(face, cell.Title, sheetCellW-24), color.NRGBA{R: 248, G: 250, B: 252, A: 255})
		}
		if bandTop == row*sheetCellH+sheetCellH-bandH {
			drawInset(dst, src, col, row, image.Point{cx, cy})
		}
		drawMark(dst, cx, cy, cell.Source)
	}
	return dst
}

// cropCell returns a cell-sized image. Text stays at its source pixel size:
// a frame larger than the cell is cropped 1:1 around the click or focus,
// and a frame that only just misses the cell is scaled by at least 0.75.
func cropCell(src image.Image, s Source) (image.Image, int, int) {
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	out := image.NewNRGBA(image.Rect(0, 0, sheetCellW, sheetCellH))
	fill(out, out.Bounds(), color.NRGBA{R: 11, G: 15, B: 23, A: 255})
	if sw < 1 || sh < 1 {
		return out, 0, 0
	}
	mx, my := focusPoint(b, s)
	fit := math.Min(float64(sheetCellW)/float64(sw), float64(sheetCellH)/float64(sh))
	winW, winH := sw, sh
	scale := 1.0
	switch {
	case fit >= 1:
		scale = 1
	case fit >= minCropScale:
		scale = fit
	default:
		winW, winH = sheetCellW, sheetCellH
		if winW > sw {
			winW = sw
		}
		if winH > sh {
			winH = sh
		}
	}
	x0 := mx - winW/2
	y0 := my - winH/2
	if x0 < b.Min.X {
		x0 = b.Min.X
	}
	if y0 < b.Min.Y {
		y0 = b.Min.Y
	}
	if x0+winW > b.Max.X {
		x0 = b.Max.X - winW
	}
	if y0+winH > b.Max.Y {
		y0 = b.Max.Y - winH
	}
	dstW := int(math.Round(float64(winW) * scale))
	dstH := int(math.Round(float64(winH) * scale))
	if dstW > sheetCellW {
		dstW = sheetCellW
	}
	if dstH > sheetCellH {
		dstH = sheetCellH
	}
	if dstW < 1 {
		dstW = 1
	}
	if dstH < 1 {
		dstH = 1
	}
	ox := (sheetCellW - dstW) / 2
	oy := (sheetCellH - dstH) / 2
	window := image.Rect(x0, y0, x0+winW, y0+winH)
	if scale == 1 {
		xdraw.Draw(out, image.Rect(ox, oy, ox+winW, oy+winH), src, window.Min, xdraw.Src)
	} else {
		xdraw.CatmullRom.Scale(out, image.Rect(ox, oy, ox+dstW, oy+dstH), src, window, xdraw.Over, nil)
	}
	relX := ox + int(math.Round(float64(mx-x0)*scale))
	relY := oy + int(math.Round(float64(my-y0)*scale))
	return out, relX, relY
}

func drawInset(dst *image.NRGBA, src image.Image, col, row int, mark image.Point) {
	b := src.Bounds()
	if b.Dx() < 2 || b.Dy() < 2 {
		return
	}
	const insetW, insetH = 112, 70
	x := col*sheetCellW + 8
	y := row*sheetCellH + 8
	if mark.X >= x-8 && mark.X < x+insetW+16 && mark.Y >= y-8 && mark.Y < y+insetH+16 {
		x = (col+1)*sheetCellW - insetW - 8
	}
	if mark.X >= x-8 && mark.X < x+insetW+8 && mark.Y >= y-8 && mark.Y < y+insetH+8 {
		return
	}
	rect := image.Rect(x, y, x+insetW, y+insetH)
	fill(dst, rect.Inset(-2), color.NRGBA{R: 11, G: 15, B: 23, A: 255})
	xdraw.ApproxBiLinear.Scale(dst, rect, src, b, xdraw.Over, nil)
}

func fill(dst *image.NRGBA, r image.Rectangle, c color.NRGBA) {
	r = r.Intersect(dst.Bounds())
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			dst.SetNRGBA(x, y, c)
		}
	}
}

func drawMark(dst *image.NRGBA, cx, cy int, s Source) {
	switch {
	case s.Trigger == "click":
		drawRing(dst, cx, cy, 16, color.NRGBA{R: 248, G: 113, B: 113, A: 255})
	case s.Trigger == "key" && s.Mark == "focus":
		drawSquare(dst, cx, cy, 14, color.NRGBA{R: 147, G: 197, B: 253, A: 255})
	case s.Trigger == "key":
		drawCross(dst, cx, cy, 16, color.NRGBA{R: 251, G: 191, B: 36, A: 255})
	}
}

func drawRing(dst *image.NRGBA, cx, cy, radius int, col color.NRGBA) {
	b := dst.Bounds()
	for deg := 0; deg < 360; deg++ {
		rad := float64(deg) * math.Pi / 180
		for t := radius - 2; t <= radius+1; t++ {
			x := cx + int(math.Cos(rad)*float64(t)+0.5)
			y := cy + int(math.Sin(rad)*float64(t)+0.5)
			if x >= b.Min.X && x < b.Max.X && y >= b.Min.Y && y < b.Max.Y {
				dst.SetNRGBA(x, y, col)
			}
		}
	}
}

func drawLine(dst *image.NRGBA, face font.Face, x, y int, text string, c color.NRGBA) {
	d := font.Drawer{Dst: dst, Src: image.NewUniform(c), Face: face}
	d.Dot = fixed.P(x, y)
	d.DrawString(text)
}

func fitWidth(face font.Face, s string, maxW int) string {
	if s == "" || font.MeasureString(face, s).Round() <= maxW {
		return s
	}
	r := []rune(s)
	for len(r) > 1 {
		r = r[:len(r)-1]
		for len(r) > 0 && !utf8.ValidString(string(r)) {
			r = r[:len(r)-1]
		}
		candidate := string(r) + "…"
		if font.MeasureString(face, candidate).Round() <= maxW {
			return candidate
		}
	}
	return "…"
}

var (
	faceOnce   sync.Once
	fontParsed *opentype.Font
	fontErr    error
)

func labelFace() (font.Face, error) {
	faceOnce.Do(func() {
		fontParsed, fontErr = opentype.Parse(goregular.TTF)
	})
	if fontErr != nil || fontParsed == nil {
		return nil, fontErr
	}
	return opentype.NewFace(fontParsed, &opentype.FaceOptions{Size: 22, DPI: 72, Hinting: font.HintingFull})
}

func encodeSheet(img image.Image) ([]byte, string, error) {
	var webpBuf bytes.Buffer
	// Lossless pure-Go WebP. It does not link a dynamic loader, so the API
	// binary stays static for distroless/static.
	if err := nativewebp.Encode(&webpBuf, img, nil); err == nil && webpBuf.Len() > 0 && webpBuf.Len() <= SheetBudget {
		return webpBuf.Bytes(), "image/webp", nil
	}
	for _, quality := range []int{90, 75} {
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err == nil && buf.Len() > 0 && buf.Len() <= SheetBudget {
			return buf.Bytes(), "image/jpeg", nil
		}
	}
	if webpBuf.Len() > 0 {
		return webpBuf.Bytes(), "image/webp", nil
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 50}); err != nil {
		return nil, "", err
	}
	return buf.Bytes(), "image/jpeg", nil
}

func drawSquare(dst *image.NRGBA, cx, cy, radius int, col color.NRGBA) {
	b := dst.Bounds()
	for t := 0; t < 3; t++ {
		r := radius - t
		for x := cx - r; x <= cx+r; x++ {
			setPix(dst, b, x, cy-r, col)
			setPix(dst, b, x, cy+r, col)
		}
		for y := cy - r; y <= cy+r; y++ {
			setPix(dst, b, cx-r, y, col)
			setPix(dst, b, cx+r, y, col)
		}
	}
}

func drawCross(dst *image.NRGBA, cx, cy, radius int, col color.NRGBA) {
	b := dst.Bounds()
	for d := -radius; d <= radius; d++ {
		for t := -1; t <= 1; t++ {
			setPix(dst, b, cx+d, cy+t, col)
			setPix(dst, b, cx+t, cy+d, col)
		}
	}
}

func setPix(dst *image.NRGBA, b image.Rectangle, x, y int, col color.NRGBA) {
	if x >= b.Min.X && x < b.Max.X && y >= b.Min.Y && y < b.Max.Y {
		dst.SetNRGBA(x, y, col)
	}
}
