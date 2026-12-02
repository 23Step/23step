package contract

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"testing"
)

func encodeTestImg(t *testing.T, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func sampleDashboardImg() *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, 640, 400))
	for y := 0; y < 400; y++ {
		for x := 0; x < 640; x++ {
			c := color.NRGBA{R: 245, G: 247, B: 250, A: 255}
			if y < 48 {
				c = color.NRGBA{R: 15, G: 23, B: 42, A: 255}
			} else if x < 140 {
				c = color.NRGBA{R: 226, G: 232, B: 240, A: 255}
			} else if x >= 180 && x <= 340 && y >= 90 && y <= 140 {
				c = color.NRGBA{R: 37, G: 99, B: 235, A: 255}
			}
			img.SetNRGBA(x, y, c)
		}
	}
	return img
}

func TestPerceptualHashDeduplicationAndDiscrimination(t *testing.T) {
	base := sampleDashboardImg()
	fpBase, err := FingerprintPNG(encodeTestImg(t, base))
	if err != nil {
		t.Fatal(err)
	}
	if fpBase.Width != 640 || fpBase.Height != 400 || len(fpBase.PHash) != 16 || len(fpBase.SHA256) != 64 {
		t.Fatalf("unexpected fingerprint: %+v", fpBase)
	}

	// 1. Exact duplicate matches.
	if !SameVisualFrame(fpBase, fpBase) {
		t.Fatal("exact frame should match itself")
	}

	// 2. Tiny 2x14 blinking text caret on a 640x400 page still matches perceptually.
	caret := sampleDashboardImg()
	for y := 200; y < 214; y++ {
		for x := 220; x < 222; x++ {
			caret.SetNRGBA(x, y, color.NRGBA{R: 15, G: 23, B: 42, A: 255})
		}
	}
	fpCaret, err := FingerprintPNG(encodeTestImg(t, caret))
	if err != nil {
		t.Fatal(err)
	}
	if fpCaret.SHA256 == fpBase.SHA256 {
		t.Fatal("caret image should have distinct SHA-256")
	}
	if !SameVisualFrame(fpBase, fpCaret) {
		t.Fatalf("minor caret blink should be perceptually identical: base=%s caret=%s", fpBase.PHash, fpCaret.PHash)
	}
	// Stored sidecar-only check (Valid=false, only PHash+Width+Height).
	sidecarA := ImageFingerprint{Width: 640, Height: 400, PHash: fpBase.PHash}
	sidecarB := ImageFingerprint{Width: 640, Height: 400, PHash: fpCaret.PHash}
	if !SameVisualFrame(sidecarA, sidecarB) {
		t.Fatal("sidecar pHash comparison should match caret frame")
	}

	// 3. Large modal/error banner change does NOT match.
	modal := sampleDashboardImg()
	for y := 120; y < 300; y++ {
		for x := 160; x < 520; x++ {
			modal.SetNRGBA(x, y, color.NRGBA{R: 220, G: 38, B: 38, A: 255})
		}
	}
	fpModal, err := FingerprintPNG(encodeTestImg(t, modal))
	if err != nil {
		t.Fatal(err)
	}
	if SameVisualFrame(fpBase, fpModal) {
		t.Fatalf("modal screenshot should NOT match base dashboard: %s vs %s", fpBase.PHash, fpModal.PHash)
	}

	// 4. Flat solid red vs flat solid blue must NEVER collide.
	redImg := image.NewNRGBA(image.Rect(0, 0, 32, 32))
	blueImg := image.NewNRGBA(image.Rect(0, 0, 32, 32))
	for y := 0; y < 32; y++ {
		for x := 0; x < 32; x++ {
			redImg.SetNRGBA(x, y, color.NRGBA{R: 220, G: 20, B: 20, A: 255})
			blueImg.SetNRGBA(x, y, color.NRGBA{R: 20, G: 60, B: 220, A: 255})
		}
	}
	fpRed, _ := FingerprintPNG(encodeTestImg(t, redImg))
	fpBlue, _ := FingerprintPNG(encodeTestImg(t, blueImg))
	if SameVisualFrame(fpRed, fpBlue) {
		t.Fatalf("solid red (%s) must not match solid blue (%s)", fpRed.PHash, fpBlue.PHash)
	}
	if SameVisualFrame(
		ImageFingerprint{Width: 32, Height: 32, PHash: fpRed.PHash},
		ImageFingerprint{Width: 32, Height: 32, PHash: fpBlue.PHash},
	) {
		t.Fatalf("sidecar solid red (%s) must not match solid blue (%s)", fpRed.PHash, fpBlue.PHash)
	}
}

func TestValidateFrameDedupAndDOMRedaction(t *testing.T) {
	_, err := ValidateFrame(Frame{
		Seq: 3, Trigger: TriggerTimer, Ts: "2026-11-20T00:00:00Z",
		IdenticalToSeq: 3,
	})
	if err == nil {
		t.Fatal("self-referencing identical_to_seq should fail validation")
	}
	valid, err := ValidateFrame(Frame{
		Seq: 4, Trigger: TriggerTimer, Ts: "2026-11-20T00:00:00Z",
		IdenticalToSeq: 3,
		PHash:          "ABCDEF0123456789",
		DOMSnapshot:    "[h1] Dashboard\n[button] Token Bearer st_live_secret99999999 user@example.com",
		Element: &Element{
			Tag: "BUTTON", Name: "Retry",
			Rect: &ElementRect{X: 0.1, Y: 0.2, W: 0.3, H: 0.1},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if valid.IdenticalToSeq != 3 || valid.PHash != "abcdef0123456789" {
		t.Fatalf("unexpected dedup fields: %+v", valid)
	}
	if valid.Element == nil || valid.Element.Rect == nil || valid.Element.Rect.W != 0.3 {
		t.Fatalf("element rect dropped: %+v", valid.Element)
	}
	if bytes.Contains([]byte(valid.DOMSnapshot), []byte("st_live_secret")) || bytes.Contains([]byte(valid.DOMSnapshot), []byte("user@example.com")) {
		t.Fatalf("DOMSnapshot failed to redact secrets/emails: %q", valid.DOMSnapshot)
	}
}
