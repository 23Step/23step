package preview

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"image"
	"image/png"
	"math"

	xdraw "golang.org/x/image/draw"
)

const (
	// CardW is the 1x grid thumbnail width in source pixels.
	// A 13–14px glyph stays about that size when the card shows this width.
	CardW = 720
	// CardH keeps the card's 16:10 frame.
	CardH = 450
	// CardW2 is the 2x rendition of the same crop, for high-DPI screens.
	CardW2 = 1440
	CardH2 = 900
)

// Lanczos is a 3-lobed Lanczos kernel. It is the downscale used for card
// renditions. Tiny sources are not enlarged with it.
var Lanczos = &xdraw.Kernel{
	Support: 3,
	At: func(t float64) float64 {
		if t < 0 {
			t = -t
		}
		if t == 0 {
			return 1
		}
		if t >= 3 {
			return 0
		}
		return 3 * math.Sin(math.Pi*t) * math.Sin(math.Pi*t/3) / (math.Pi * math.Pi * t * t)
	},
}

// CardImage is the grid thumbnail for one frame.
// A click or key marker crops a window around that point at about 1:1.
// With no marker the whole frame is fitted inside the box and never enlarged.
// width 1440 is a 2x Lanczos of the same 1:1 crop, not a wider view.
func CardImage(s Source, width int) ([]byte, error) {
	outW, outH := cardSize(width)
	if len(s.PNG) == 0 {
		return nil, nil
	}
	src, err := png.Decode(bytes.NewReader(s.PNG))
	if err != nil {
		return nil, err
	}
	img := renderCard(src, s, outW, outH)
	return encodePNG(img)
}

func cardSize(width int) (int, int) {
	if width >= CardW2 {
		return CardW2, CardH2
	}
	return CardW, CardH
}

func renderCard(src image.Image, s Source, outW, outH int) image.Image {
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	if sw < 1 || sh < 1 {
		return src
	}
	if !hasMarker(s) {
		return fitDown(src, outW, outH)
	}
	mx := b.Min.X + s.X*sw/s.ScreenW
	my := b.Min.Y + s.Y*sh/s.ScreenH
	cropW, cropH := CardW, CardH
	if sw < cropW {
		cropW = sw
	}
	if sh < cropH {
		cropH = sh
	}
	x0 := mx - cropW/2
	y0 := my - cropH/2
	if x0 < b.Min.X {
		x0 = b.Min.X
	}
	if y0 < b.Min.Y {
		y0 = b.Min.Y
	}
	if x0+cropW > b.Max.X {
		x0 = b.Max.X - cropW
	}
	if y0+cropH > b.Max.Y {
		y0 = b.Max.Y - cropH
	}
	crop := image.Rect(x0, y0, x0+cropW, y0+cropH).Intersect(b)
	if crop.Empty() {
		return fitDown(src, outW, outH)
	}
	view := image.NewNRGBA(image.Rect(0, 0, crop.Dx(), crop.Dy()))
	xdraw.Draw(view, view.Bounds(), src, crop.Min, xdraw.Src)
	if view.Bounds().Dx() == outW && view.Bounds().Dy() == outH {
		return view
	}
	if outW > view.Bounds().Dx() || outH > view.Bounds().Dy() {
		if view.Bounds().Dx() < CardW || view.Bounds().Dy() < CardH {
			return view
		}
	}
	return scaleLanczos(view, outW, outH)
}

func hasMarker(s Source) bool {
	if s.Trigger != "click" && s.Trigger != "key" {
		return false
	}
	if s.ScreenW < 1 || s.ScreenH < 1 {
		return false
	}
	return s.X >= 0 && s.Y >= 0 && s.X <= s.ScreenW && s.Y <= s.ScreenH
}

func fitDown(src image.Image, maxW, maxH int) image.Image {
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	if sw <= maxW && sh <= maxH {
		return src
	}
	scale := float64(maxW) / float64(sw)
	if float64(sh)*scale > float64(maxH) {
		scale = float64(maxH) / float64(sh)
	}
	nw := int(float64(sw) * scale)
	nh := int(float64(sh) * scale)
	if nw < 1 {
		nw = 1
	}
	if nh < 1 {
		nh = 1
	}
	return scaleLanczos(src, nw, nh)
}

func scaleLanczos(src image.Image, w, h int) *image.NRGBA {
	dst := image.NewNRGBA(image.Rect(0, 0, w, h))
	Lanczos.Scale(dst, dst.Bounds(), src, src.Bounds(), xdraw.Over, nil)
	return dst
}

// CardFingerprint identifies the frame a card crop was built from.
func CardFingerprint(s Source) string {
	h := sha256.New()
	h.Write(s.PNG)
	var buf [32]byte
	putInt(buf[0:], s.X)
	putInt(buf[8:], s.Y)
	putInt(buf[16:], s.ScreenW)
	putInt(buf[24:], s.ScreenH)
	h.Write(buf[:])
	h.Write([]byte(s.Kind))
	h.Write([]byte{0})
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
	var seq [24]byte
	putInt(seq[0:], s.Seq)
	putInt(seq[8:], s.Page)
	putInt(seq[16:], s.Pages)
	h.Write(seq[:])
	return hex.EncodeToString(h.Sum(nil))
}

func putInt(b []byte, n int) {
	u := uint64(n)
	for i := 0; i < 8 && i < len(b); i++ {
		b[i] = byte(u >> (8 * i))
	}
}

// Representative is the frame the grid card shows: the first click, else the
// first key, else the first frame that has pixels.
func Representative(sources []Source) (Source, bool) {
	var first Source
	var have bool
	var key *Source
	for i := range sources {
		s := sources[i]
		if s.Kind == "command" || len(s.PNG) == 0 {
			continue
		}
		if !have {
			first = s
			have = true
		}
		if s.Trigger == "click" && hasMarker(s) {
			return s, true
		}
		if key == nil && s.Trigger == "key" && hasMarker(s) {
			cp := s
			key = &cp
		}
	}
	if key != nil {
		return *key, true
	}
	return first, have
}
