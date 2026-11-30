package contract

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"testing"
)

func encodePNGLevel(t *testing.T, img image.Image, level png.CompressionLevel) []byte {
	t.Helper()
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: level}
	if err := enc.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestTypedTextFramesAreNotIdentical(t *testing.T) {
	base := sampleDashboardImg()
	typed := sampleDashboardImg()
	// A short run of dark pixels, like a character appearing in a compose box.
	for y := 210; y < 224; y++ {
		for x := 240; x < 248; x++ {
			typed.SetNRGBA(x, y, color.NRGBA{R: 15, G: 23, B: 42, A: 255})
		}
	}
	diff, ok := ExactPixelDiff(base, typed)
	if !ok || diff == 0 {
		t.Fatalf("typed frame should differ by at least one pixel, diff=%d ok=%v", diff, ok)
	}
	rawBase := encodeTestImg(t, base)
	rawTyped := encodeTestImg(t, typed)
	fpBase, err := FingerprintPNG(rawBase)
	if err != nil {
		t.Fatal(err)
	}
	fpTyped, err := FingerprintPNG(rawTyped)
	if err != nil {
		t.Fatal(err)
	}
	if !SameVisualFrame(fpBase, fpTyped) {
		t.Fatal("fixture must still be inside the old perceptual threshold so this test guards the bug")
	}

	var d FrameDedupe
	_, ident, _, err := d.Consider(TriggerTimer, rawBase, 1)
	if err != nil || ident != 0 {
		t.Fatalf("first frame ident=%d err=%v", ident, err)
	}
	_, ident, thumb, err := d.Consider(TriggerTimer, rawTyped, 2)
	if err != nil {
		t.Fatal(err)
	}
	if ident != 0 || thumb == nil {
		t.Fatalf("typed text must be kept, ident=%d thumb=%d", ident, len(thumb))
	}

	// A later frame that matches the original but not the immediately previous
	// frame is a new moment, not a duplicate of the older unique frame.
	_, ident, _, err = d.Consider(TriggerTimer, rawBase, 3)
	if err != nil {
		t.Fatal(err)
	}
	if ident != 0 {
		t.Fatalf("frame matching an older unique frame must not collapse, ident=%d", ident)
	}
}

func TestExactPixelMatchDedupesAndClicksAreKept(t *testing.T) {
	img := sampleDashboardImg()
	fast := encodePNGLevel(t, img, png.BestSpeed)
	small := encodePNGLevel(t, img, png.BestCompression)
	if bytes.Equal(fast, small) {
		t.Fatal("expected two PNG encodings of the same pixels")
	}
	diff, ok := ExactPixelDiff(mustDecode(t, fast), mustDecode(t, small))
	if !ok || diff != 0 {
		t.Fatalf("re-encoded PNG pixels diff=%d ok=%v", diff, ok)
	}

	var d FrameDedupe
	if _, ident, _, err := d.Consider(TriggerTimer, fast, 1); err != nil || ident != 0 {
		t.Fatalf("seed ident=%d err=%v", ident, err)
	}
	// Byte-different encoding, zero pixel diff: still a duplicate of the previous frame.
	if _, ident, thumb, err := d.Consider(TriggerTimer, small, 2); err != nil || ident != 1 || thumb != nil {
		t.Fatalf("exact pixels ident=%d thumb=%d err=%v", ident, len(thumb), err)
	}
	// Another exact copy chains to the frame that owns the PNG, not to the duplicate.
	if _, ident, _, err := d.Consider(TriggerTimer, fast, 3); err != nil || ident != 1 {
		t.Fatalf("third frame ident=%d err=%v", ident, err)
	}
	// Clicks and keys are never dropped, even when the pixels match.
	if _, ident, thumb, err := d.Consider(TriggerClick, fast, 4); err != nil || ident != 0 || thumb == nil {
		t.Fatalf("click ident=%d thumb=%d err=%v", ident, len(thumb), err)
	}
	if _, ident, thumb, err := d.Consider(TriggerKey, fast, 5); err != nil || ident != 0 || thumb == nil {
		t.Fatalf("key ident=%d thumb=%d err=%v", ident, len(thumb), err)
	}
	// The settle frame after the key may dedupe against that key.
	if _, ident, _, err := d.Consider(TriggerTimer, fast, 6); err != nil || ident != 5 {
		t.Fatalf("settle after key ident=%d err=%v", ident, err)
	}
}

func mustDecode(t *testing.T, raw []byte) image.Image {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	return img
}

func TestHashPixelsConsistentAcrossImageTypes(t *testing.T) {
	nrgba := image.NewNRGBA(image.Rect(0, 0, 4, 4))
	rgba := image.NewRGBA(image.Rect(0, 0, 4, 4))
	for y := 0; y < 4; y++ {
		for x := 0; x < 4; x++ {
			c := color.NRGBA{R: uint8(40 * x), G: uint8(50 * y), B: 200, A: uint8(60 + 40*x)}
			nrgba.SetNRGBA(x, y, c)
			rgba.Set(x, y, c)
		}
	}
	if h1, h2 := hashPixels(nrgba), hashPixels(rgba); h1 == "" || h1 != h2 {
		t.Fatalf("NRGBA vs RGBA hash mismatch: %s vs %s", h1, h2)
	}
}
