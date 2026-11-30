package contract

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"
)

func TestEncodeThumbnailResizesAndCompresses(t *testing.T) {
	const srcW, srcH = 2560, 1600
	src := image.NewNRGBA(image.Rect(0, 0, srcW, srcH))
	var seed uint32 = 0x9e3779b9
	for y := 0; y < srcH; y++ {
		for x := 0; x < srcW; x++ {
			// Realistic UI gradient + subtle photographic dither (non-linear so PNG filter cannot collapse rows).
			seed = seed*1664525 + 1013904223
			dither := uint8((seed >> 24) & 0x0f)
			src.SetNRGBA(x, y, color.NRGBA{
				R: uint8(24 + (x*140)/srcW + int(dither)),
				G: uint8(32 + (y*150)/srcH + int(dither)),
				B: uint8(64 + ((x+y)*110)/(srcW+srcH) + int(dither)),
				A: 255,
			})
		}
	}
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, src); err != nil {
		t.Fatal(err)
	}
	rawPNG := pngBuf.Bytes()

	fp, dup, thumb, err := AnalyzeFramePNG(rawPNG, ImageFingerprint{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if dup || fp.Width != srcW || fp.Height != srcH || fp.SHA256 == "" || fp.PHash == "" {
		t.Fatalf("unexpected fingerprint: dup=%v fp=%+v", dup, fp)
	}
	if len(thumb) == 0 || len(thumb) >= len(rawPNG)/4 {
		t.Fatalf("expected significant compression: png=%d thumb=%d", len(rawPNG), len(thumb))
	}
	decoded, err := jpeg.Decode(bytes.NewReader(thumb))
	if err != nil {
		t.Fatalf("decode jpeg: %v", err)
	}
	if decoded.Bounds().Dx() != ThumbMaxWidth || decoded.Bounds().Dy() != ThumbMaxHeight {
		t.Fatalf("expected %dx%d, got %v", ThumbMaxWidth, ThumbMaxHeight, decoded.Bounds())
	}

	// Identical frame skips thumbnail encoding and marks duplicate=true.
	_, dup2, thumb2, err := AnalyzeFramePNG(rawPNG, fp, true)
	if err != nil {
		t.Fatal(err)
	}
	if !dup2 || thumb2 != nil {
		t.Fatalf("expected duplicate with nil thumb, got dup=%v len=%d", dup2, len(thumb2))
	}

	// Small source image is never upscaled.
	tiny := image.NewNRGBA(image.Rect(0, 0, 120, 80))
	var tinyBuf bytes.Buffer
	if err := png.Encode(&tinyBuf, tiny); err != nil {
		t.Fatal(err)
	}
	tinyThumb, err := EncodeThumbnail(tinyBuf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	tinyDecoded, err := jpeg.Decode(bytes.NewReader(tinyThumb))
	if err != nil {
		t.Fatal(err)
	}
	if tinyDecoded.Bounds().Dx() != 120 || tinyDecoded.Bounds().Dy() != 80 {
		t.Fatalf("tiny source was upscaled: %v", tinyDecoded.Bounds())
	}
}
