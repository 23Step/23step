package preview

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"testing"

	xdraw "golang.org/x/image/draw"
	"golang.org/x/image/webp"
)

func TestSheetLayoutLabelsAndOddCount(t *testing.T) {
	click := uiPNG(t, 1600, 1000, 560, 268)
	cells := []Cell{{
		Source: Source{Trigger: "click", Seq: 1, X: 560, Y: 268, ScreenW: 1600, ScreenH: 1000, PNG: click},
		Title:  "#1 click · 15:04:05",
	}}
	raw, mime, err := Sheet(cells, SheetW)
	if err != nil {
		t.Fatal(err)
	}
	img := decodeSheet(t, mime, raw)
	if img.Bounds().Dx() != SheetW || img.Bounds().Dy() != SheetH {
		t.Fatalf("bounds %v", img.Bounds())
	}
	if len(raw) > SheetBudget {
		t.Fatalf("sheet is %d bytes", len(raw))
	}
	t.Logf("one-cell %s %d bytes", mime, len(raw))
	if !bandHasInk(img, 0, 0) {
		t.Fatal("label band has no text")
	}
	if !hasRed(img, sheetCellW/2, sheetCellH/2, 24) {
		t.Fatal("click marker is missing")
	}
	if !blankCell(img, 1, 0) || !blankCell(img, 0, 1) || !blankCell(img, 1, 1) {
		t.Fatal("empty cells were not left blank")
	}

	five := make([]Cell, 5)
	for i := range five {
		five[i] = Cell{Source: Source{Trigger: "timer", Seq: i + 1, PNG: click}, Title: CellTitle(i+1, "timer", "2026-11-01T15:04:05Z")}
	}
	if SheetCount(5) != 2 || SheetCount(0) != 0 || SheetCount(4) != 1 {
		t.Fatalf("counts %d %d %d", SheetCount(5), SheetCount(0), SheetCount(4))
	}
	last, lastMIME, err := Sheet(five[4:], SheetW)
	if err != nil {
		t.Fatal(err)
	}
	lastImg := decodeSheet(t, lastMIME, last)
	if blankCell(lastImg, 0, 0) || !blankCell(lastImg, 1, 0) {
		t.Fatal("a short sheet did not keep the used cell and blank the rest")
	}
	if CellTitle(12, "click", "2026-11-01T15:04:05Z") != "#12 click · 15:04:05" {
		t.Fatal(CellTitle(12, "click", "2026-11-01T15:04:05Z"))
	}
}

func TestTimerSheetHasNoClickMarker(t *testing.T) {
	png := uiPNG(t, 1600, 1000, 800, 500)
	img := mustSheet(t, []Cell{{
		Source: Source{Trigger: "timer", Seq: 2, X: 800, Y: 500, ScreenW: 1600, ScreenH: 1000, PNG: png},
		Title:  "#2 timer · 15:04:05",
	}})
	if hasRed(img, sheetCellW/2, sheetCellH/2, 24) {
		t.Fatal("settle/timer frame drew a click marker")
	}
}

func TestKeyMarkersUseDifferentStyles(t *testing.T) {
	png := uiPNG(t, 1600, 1000, 800, 500)
	base := Source{Seq: 1, X: 800, Y: 500, ScreenW: 1600, ScreenH: 1000, PNG: png}
	focus := base
	focus.Trigger = "key"
	focus.Mark = "focus"
	pointer := base
	pointer.Trigger = "key"
	pointer.Mark = "pointer"
	focusImg := mustSheet(t, []Cell{{Source: focus, Title: "#1 key · 21:24:37"}})
	pointerImg := mustSheet(t, []Cell{{Source: pointer, Title: "#1 key · 21:24:37"}})
	if !hasColor(focusImg, sheetCellW/2, sheetCellH/2, 28, func(r, g, b uint32) bool { return b > 180 && r < 180 && g > 140 }) {
		t.Fatal("focus key has no square marker")
	}
	if !hasColor(pointerImg, sheetCellW/2, sheetCellH/2, 20, func(r, g, b uint32) bool { return r > 200 && g > 150 && b < 80 }) {
		t.Fatal("pointer key has no cross marker")
	}
}

func mustSheet(t *testing.T, cells []Cell) image.Image {
	t.Helper()
	raw, mime, err := Sheet(cells, SheetW)
	if err != nil {
		t.Fatal(err)
	}
	return decodeSheet(t, mime, raw)
}

func TestLabelCapHeight(t *testing.T) {
	face, err := labelFace()
	if err != nil {
		t.Fatal(err)
	}
	if face.Metrics().CapHeight.Round() < 14 {
		t.Fatalf("cap height %dpx", face.Metrics().CapHeight.Round())
	}
}

func TestCropKeepsClickTextAtNativeSize(t *testing.T) {
	const bar = 20
	png := barPNG(t, 1600, 1000, 560, 268, bar)
	img := mustSheet(t, []Cell{{
		Source: Source{Trigger: "click", Seq: 1, X: 560, Y: 268, ScreenW: 1600, ScreenH: 1000, PNG: png},
		Title:  "#1 click · 15:04:05",
	}})
	native := darkRun(img, sheetCellW/2, sheetCellH/2)
	if native < bar-2 || native > bar+4 {
		t.Fatalf("1:1 crop changed a %dpx bar to %dpx", bar, native)
	}
	shrunk := fitWhole(t, png, 720, 450)
	if darkRun(shrunk, 252, 120) >= bar-2 {
		t.Fatal("the comparison sheet did not shrink the bar")
	}
}

func barPNG(t *testing.T, w, h, markX, markY, bar int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: 236, G: 238, B: 242, A: 255})
		}
	}
	for y := markY - bar/2; y < markY+bar/2; y++ {
		for x := markX - 80; x < markX+80; x++ {
			if x >= 0 && y >= 0 && x < w && y < h {
				img.SetNRGBA(x, y, color.NRGBA{R: 17, G: 24, B: 39, A: 255})
			}
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func darkRun(img image.Image, cx, cy int) int {
	dark := func(y int) bool {
		if y < 0 || y >= img.Bounds().Dy() {
			return false
		}
		r, g, b, _ := img.At(cx, y).RGBA()
		return r>>8 < 40 && g>>8 < 40 && b>>8 < 50
	}
	if !dark(cy) {
		return 0
	}
	n := 1
	for y := cy - 1; dark(y); y-- {
		n++
	}
	for y := cy + 1; dark(y); y++ {
		n++
	}
	return n
}

func fitWhole(t *testing.T, png []byte, w, h int) image.Image {
	t.Helper()
	src, err := pngDecode(png)
	if err != nil {
		t.Fatal(err)
	}
	dst := image.NewNRGBA(image.Rect(0, 0, w, h))
	xdraw.CatmullRom.Scale(dst, dst.Bounds(), src, src.Bounds(), xdraw.Over, nil)
	return dst
}

func pngDecode(raw []byte) (image.Image, error) {
	return png.Decode(bytes.NewReader(raw))
}

func TestSheetBytesForALongRun(t *testing.T) {
	const frames = 34
	cells := make([]Cell, frames)
	for i := range cells {
		x := 200 + (i%6)*180
		y := 180 + (i%4)*160
		cells[i] = Cell{
			Source: Source{Trigger: "click", Seq: i + 1, X: x, Y: y, ScreenW: 1280, ScreenH: 800, PNG: uiPNG(t, 1280, 800, x, y)},
			Title:  CellTitle(i+1, "click", "2026-11-16T15:04:05Z"),
		}
	}
	var biggest int
	for n := 0; n < SheetCount(frames); n++ {
		end := (n + 1) * FramesPerSheet
		if end > len(cells) {
			end = len(cells)
		}
		raw, mime, err := Sheet(cells[n*FramesPerSheet:end], SheetW)
		if err != nil {
			t.Fatal(err)
		}
		if len(raw) > biggest {
			biggest = len(raw)
		}
		if len(raw) > SheetBudget {
			t.Fatalf("sheet %d is %d bytes", n+1, len(raw))
		}
		t.Logf("sheet %d %s %d bytes", n+1, mime, len(raw))
	}
	t.Logf("largest of %d sheets %d bytes", SheetCount(frames), biggest)
}

func uiPNG(t *testing.T, w, h, markX, markY int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: 236, G: 238, B: 242, A: 255})
		}
	}
	for y := 80; y < 140; y++ {
		for x := 40; x < w-40; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: 255, G: 255, B: 255, A: 255})
		}
	}
	for y := markY - 8; y < markY+8 && y < h; y++ {
		for x := markX - 40; x < markX+80 && x < w; x++ {
			if x >= 0 && y >= 0 {
				img.SetNRGBA(x, y, color.NRGBA{R: 17, G: 24, B: 39, A: 255})
			}
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func decodeSheet(t *testing.T, mime string, raw []byte) image.Image {
	t.Helper()
	var img image.Image
	var err error
	switch mime {
	case "image/webp":
		img, err = webp.Decode(bytes.NewReader(raw))
	case "image/jpeg":
		img, err = jpegDecode(raw)
	default:
		img, err = png.Decode(bytes.NewReader(raw))
	}
	if err != nil {
		t.Fatalf("decode %s: %v", mime, err)
	}
	return img
}

func bandHasInk(img image.Image, col, row int) bool {
	x0 := col*sheetCellW + 16
	y0 := row*sheetCellH + sheetCellH - bandH
	light := 0
	for y := y0; y < y0+bandH; y++ {
		for x := x0; x < x0+200; x++ {
			r, g, b, _ := img.At(x, y).RGBA()
			if r>>8 > 180 && g>>8 > 180 && b>>8 > 180 {
				light++
			}
		}
	}
	return light > 20
}

func hasRed(img image.Image, cx, cy, radius int) bool {
	return hasColor(img, cx, cy, radius, func(r, g, b uint32) bool {
		return r > 180 && g < 160 && b < 160
	})
}

func hasColor(img image.Image, cx, cy, radius int, match func(r, g, b uint32) bool) bool {
	for y := cy - radius; y <= cy+radius; y++ {
		for x := cx - radius; x <= cx+radius; x++ {
			r, g, b, _ := img.At(x, y).RGBA()
			if match(r>>8, g>>8, b>>8) {
				return true
			}
		}
	}
	return false
}

func blankCell(img image.Image, col, row int) bool {
	x := col*sheetCellW + sheetCellW/2
	y := row*sheetCellH + sheetCellH/2
	r, g, b, _ := img.At(x, y).RGBA()
	return r>>8 < 30 && g>>8 < 30 && b>>8 < 40
}
