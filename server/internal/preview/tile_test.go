package preview

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"

	"golang.org/x/image/webp"
)

func TestTileCropsTheClickAndStaysSmall(t *testing.T) {
	src := paint(t, 1600, 1000, func(img *image.NRGBA) {
		for y := 250; y < 290; y++ {
			for x := 500; x < 640; x++ {
				img.SetNRGBA(x, y, color.NRGBA{R: 10, G: 10, B: 12, A: 255})
			}
		}
	})
	click := Source{Trigger: "click", X: 560, Y: 268, ScreenW: 1600, ScreenH: 1000, PNG: src}
	hi, mime, err := TileImage(click, TileW2)
	if err != nil {
		t.Fatal(err)
	}
	img := decodeTile(t, mime, hi)
	if img.Bounds().Dx() != TileW2 || img.Bounds().Dy() != TileH2 {
		t.Fatalf("2x bounds %v", img.Bounds())
	}
	if len(hi) > TileBudget {
		t.Fatalf("2x tile is %d bytes", len(hi))
	}
	// The dark glyph block sits inside the crop, not the full frame.
	dark := 0
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			r, g, bl, _ := img.At(x, y).RGBA()
			if r>>8 < 40 && g>>8 < 40 && bl>>8 < 40 {
				dark++
			}
		}
	}
	if dark < 1000 {
		t.Fatalf("click crop lost the text block (%d dark pixels)", dark)
	}
	t.Logf("2x %s %d bytes", mime, len(hi))

	lo, loMIME, err := TileImage(click, TileW)
	if err != nil {
		t.Fatal(err)
	}
	loImg := decodeTile(t, loMIME, lo)
	if loImg.Bounds().Dx() != TileW || loImg.Bounds().Dy() != TileH {
		t.Fatalf("1x bounds %v", loImg.Bounds())
	}
	if loImg.Bounds().Dx() >= img.Bounds().Dx() {
		t.Fatal("1x rendition was not smaller than 2x")
	}
	t.Logf("1x %s %d bytes", loMIME, len(lo))

	// A marker above the image clamps to the top edge instead of fitting
	// the whole frame.
	neg := click
	neg.Y = -696
	clamped, cMIME, err := TileImage(neg, TileW2)
	if err != nil {
		t.Fatal(err)
	}
	cImg := decodeTile(t, cMIME, clamped)
	if cImg.Bounds().Dx() != TileW2 {
		t.Fatalf("clamped tile width %d", cImg.Bounds().Dx())
	}

	timer := Source{Trigger: "timer", PNG: src}
	center, _, err := TileImage(timer, TileW2)
	if err != nil || len(center) == 0 {
		t.Fatal(err)
	}
}

func paint(t *testing.T, w, h int, draw func(*image.NRGBA)) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: 243, G: 244, B: 246, A: 255})
		}
	}
	draw(img)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func decodeTile(t *testing.T, mime string, raw []byte) image.Image {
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

func jpegDecode(raw []byte) (image.Image, error) {
	return jpeg.Decode(bytes.NewReader(raw))
}
