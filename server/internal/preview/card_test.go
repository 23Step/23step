package preview

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"testing"

	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

func TestCardCropKeepsFourteenPixelText(t *testing.T) {
	pngBytes := uiFramePNG(t, 1600, 1000, 480, 260)
	src := Source{
		Kind: "frame", Trigger: "click", Seq: 3, PNG: pngBytes,
		X: 560, Y: 268, ScreenW: 1600, ScreenH: 1000,
	}
	out, err := CardImage(src, CardW)
	if err != nil {
		t.Fatal(err)
	}
	img := mustDecode(t, out)
	if img.Bounds().Dx() != CardW || img.Bounds().Dy() != CardH {
		t.Fatalf("1x crop %v", img.Bounds())
	}
	h := inkHeight(img)
	if h < 11 || h > 22 {
		t.Fatalf("glyph height %d, want about 14", h)
	}
	hi, err := CardImage(src, CardW2)
	if err != nil {
		t.Fatal(err)
	}
	big := mustDecode(t, hi)
	if big.Bounds().Dx() != CardW2 || big.Bounds().Dy() != CardH2 {
		t.Fatalf("2x rendition %v", big.Bounds())
	}
}

func TestCardWithoutMarkerDoesNotEnlarge(t *testing.T) {
	src := Source{Kind: "frame", Trigger: "timer", Seq: 1, PNG: solidCardPNG(t, 200, 120), ScreenW: 0}
	out, err := CardImage(src, CardW)
	if err != nil {
		t.Fatal(err)
	}
	img := mustDecode(t, out)
	if img.Bounds().Dx() != 200 || img.Bounds().Dy() != 120 {
		t.Fatalf("small frame was scaled to %v", img.Bounds())
	}
	full := Source{Kind: "frame", Trigger: "timer", Seq: 1, PNG: solidCardPNG(t, 1600, 1000)}
	fitted, err := CardImage(full, CardW)
	if err != nil {
		t.Fatal(err)
	}
	fit := mustDecode(t, fitted)
	if fit.Bounds().Dx() > CardW || fit.Bounds().Dy() > CardH {
		t.Fatalf("full frame did not fit %v", fit.Bounds())
	}
	if fit.Bounds().Dx() < CardW-2 {
		t.Fatalf("full frame fit width %d", fit.Bounds().Dx())
	}
}

func TestRepresentativePrefersTheClick(t *testing.T) {
	sources := []Source{
		{Kind: "frame", Trigger: "timer", Seq: 1, PNG: []byte{1}},
		{Kind: "frame", Trigger: "key", Seq: 2, PNG: []byte{2}, X: 1, Y: 1, ScreenW: 10, ScreenH: 10},
		{Kind: "frame", Trigger: "click", Seq: 4, PNG: []byte{4}, X: 2, Y: 2, ScreenW: 10, ScreenH: 10},
	}
	got, ok := Representative(sources)
	if !ok || got.Seq != 4 {
		t.Fatalf("representative %+v %v", got, ok)
	}
}

func uiFramePNG(t *testing.T, w, h, textX, textY int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: 243, G: 244, B: 246, A: 255})
		}
	}
	face := uiFace(t)
	d := font.Drawer{Dst: img, Src: image.NewUniform(color.NRGBA{R: 17, G: 24, B: 39, A: 255}), Face: face}
	d.Dot = fixed.P(textX, textY)
	d.DrawString("Account settings")
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func uiFace(t *testing.T) font.Face {
	t.Helper()
	parsed, err := opentype.Parse(goregular.TTF)
	if err != nil {
		t.Fatal(err)
	}
	face, err := opentype.NewFace(parsed, &opentype.FaceOptions{Size: 14, DPI: 72, Hinting: font.HintingFull})
	if err != nil {
		t.Fatal(err)
	}
	return face
}

func inkHeight(img image.Image) int {
	b := img.Bounds()
	top, bottom := b.Max.Y, b.Min.Y
	found := false
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			r, g, bl, _ := img.At(x, y).RGBA()
			if r>>8 < 80 && g>>8 < 80 && bl>>8 < 80 {
				found = true
				if y < top {
					top = y
				}
				if y > bottom {
					bottom = y
				}
			}
		}
	}
	if !found {
		return 0
	}
	return bottom - top + 1
}

func mustDecode(t *testing.T, raw []byte) image.Image {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	return img
}

func solidCardPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: 200, G: 200, B: 200, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
