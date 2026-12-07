package preview

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	xdraw "golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

func TestSheetOCRBeatsAShrunkFrame(t *testing.T) {
	if _, err := exec.LookPath("tesseract"); err != nil {
		t.Skip("tesseract is not installed")
	}
	const text = "Account settings Inbox Compose"
	pngBytes := textFrame(t, text, 700, 400)
	cell := Cell{
		Source: Source{Trigger: "click", Seq: 4, X: 700, Y: 400, ScreenW: 1600, ScreenH: 1000, PNG: pngBytes},
		Title:  "#4 click · 15:04:05",
	}
	raw, mime, err := Sheet([]Cell{cell}, SheetW)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("legible sheet %s %d bytes", mime, len(raw))
	sheet := decodeSheet(t, mime, raw)
	cellImg := image.NewNRGBA(image.Rect(0, 0, sheetCellW, sheetCellH-bandH))
	xdraw.Draw(cellImg, cellImg.Bounds(), sheet, image.Point{}, xdraw.Src)
	got := ocrImage(t, cellImg)
	old := ocrImage(t, fitWhole(t, pngBytes, 720, 450))
	t.Logf("ocr new %q", got)
	t.Logf("ocr old %q", old)
	want := []string{"Account", "settings", "Inbox", "Compose"}
	newHits := wordsFound(got, want)
	oldHits := wordsFound(old, want)
	t.Logf("recovered %d/%d words on the 1:1 sheet and %d/%d on the shrunk frame", newHits, len(want), oldHits, len(want))
	if newHits < len(want) || newHits <= oldHits {
		t.Fatalf("1:1 sheet recovered %d/%d (%q), shrunk frame recovered %d/%d (%q)", newHits, len(want), got, oldHits, len(want), old)
	}
}

func textFrame(t *testing.T, text string, x, y int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 1600, 1000))
	xdraw.Draw(img, img.Bounds(), image.NewUniform(color.NRGBA{R: 255, G: 255, B: 255, A: 255}), image.Point{}, xdraw.Src)
	parsed, err := opentype.Parse(goregular.TTF)
	if err != nil {
		t.Fatal(err)
	}
	face, err := opentype.NewFace(parsed, &opentype.FaceOptions{Size: 18, DPI: 72, Hinting: font.HintingFull})
	if err != nil {
		t.Fatal(err)
	}
	d := font.Drawer{Dst: img, Src: image.Black, Face: face, Dot: fixed.P(x-300, y)}
	d.DrawString(text)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func ocrImage(t *testing.T, img image.Image) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "sheet.png")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(f, img); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()
	cmd := exec.Command("tesseract", path, "stdout", "--psm", "6")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("tesseract: %v\n%s", err, out)
	}
	return string(out)
}

func wordsFound(text string, words []string) int {
	n := 0
	lower := strings.ToLower(text)
	for _, word := range words {
		if strings.Contains(lower, strings.ToLower(word)) {
			n++
		}
	}
	return n
}
