package preview

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"testing"
)

func TestSampleIncludesEnds(t *testing.T) {
	got := SampleIndex(100, 40)
	if len(got) == 0 || got[0] != 0 || got[len(got)-1] != 99 {
		t.Fatalf("sample %v", got)
	}
	if len(got) > 40 {
		t.Fatalf("too many %d", len(got))
	}
	all := SampleIndex(5, 40)
	if len(all) != 5 || all[0] != 0 || all[4] != 4 {
		t.Fatalf("short %v", all)
	}
}

func TestBuildGridAndCommand(t *testing.T) {
	var sources []Source
	for i := 0; i < 6; i++ {
		sources = append(sources, Source{
			Kind: "frame", Seq: i + 1, Trigger: "click", PNG: solidPNG(t, 80+i*10, 40, uint8(i*30)),
			X: 10, Y: 10, ScreenW: 100, ScreenH: 50, AtMS: int64(i) * 1000, HasAt: true,
		})
	}
	sources = append(sources, Source{Kind: "command", Seq: 7, Text: "go test ./...", AtMS: 8000, HasAt: true})
	res, err := Build(sources)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Image) == 0 || len(res.Image) > MaxBytes || len(res.Thumb) == 0 || len(res.Thumb) > MaxBytes {
		t.Fatalf("sizes image %d thumb %d", len(res.Image), len(res.Thumb))
	}
	if res.MIME != "image/png" {
		t.Fatalf("mime %s", res.MIME)
	}
	img, err := png.Decode(bytes.NewReader(res.Image))
	if err != nil {
		t.Fatal(err)
	}
	if img.Bounds().Dx() > CellW*4+16 {
		t.Fatalf("grid width %d", img.Bounds().Dx())
	}
	if res.Seqs[0] != 1 || res.Seqs[len(res.Seqs)-1] != 7 || len(res.Seqs) != 7 {
		t.Fatalf("seqs %v", res.Seqs)
	}
	if res.DurationMS != 8000 {
		t.Fatalf("duration %d", res.DurationMS)
	}
	if !hasLightPixel(img) {
		t.Fatal("command tile has no text pixels")
	}
	thumb, err := png.Decode(bytes.NewReader(res.Thumb))
	if err != nil {
		t.Fatal(err)
	}
	if thumb.Bounds().Dx() > ThumbW || thumb.Bounds().Dx() >= img.Bounds().Dx() {
		t.Fatalf("thumb width %d grid %d", thumb.Bounds().Dx(), img.Bounds().Dx())
	}
}

func TestBuildSamplesEndsWhenLong(t *testing.T) {
	sources := make([]Source, 100)
	for i := range sources {
		sources[i] = Source{Kind: "frame", Seq: i + 1, PNG: solidPNG(t, 8, 8, uint8(i))}
	}
	res, err := Build(sources)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Seqs) > MaxFrames || res.Seqs[0] != 1 || res.Seqs[len(res.Seqs)-1] != 100 {
		t.Fatalf("seqs %v", res.Seqs)
	}
	if len(res.Image) > MaxBytes {
		t.Fatalf("size %d", len(res.Image))
	}
}

func TestFingerprintChangesWithPixels(t *testing.T) {
	a := []Source{{Kind: "frame", Seq: 1, PNG: solidPNG(t, 8, 8, 1)}}
	b := []Source{{Kind: "frame", Seq: 1, PNG: solidPNG(t, 8, 8, 200)}}
	if Fingerprint(a, []int{0}) == Fingerprint(b, []int{0}) {
		t.Fatal("fingerprint ignored pixel change")
	}
}

func solidPNG(t *testing.T, w, h int, v uint8) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: v, G: uint8(x), B: uint8(y), A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func hasLightPixel(img image.Image) bool {
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			r, g, bl, _ := img.At(x, y).RGBA()
			if r > 40000 && g > 40000 && bl > 40000 {
				return true
			}
		}
	}
	return false
}
