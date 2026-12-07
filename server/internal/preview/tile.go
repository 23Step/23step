package preview

import (
	"bytes"
	"image"
	"image/jpeg"
	"image/png"

	"github.com/HugoSmits86/nativewebp"
	xdraw "golang.org/x/image/draw"
)

const (
	// TileW is the 1x frame-grid tile. TileW2 is the same crop at 2x,
	// taken from native pixels and never enlarged.
	TileW  = 360
	TileH  = 225
	TileW2 = 720
	TileH2 = 450
	// TileBudget is the size target for one 2x tile.
	TileBudget = 150 * 1024
)

// TileImage crops one frame around its click or key point and encodes it.
// Timer frames (and anything without a marker) crop the centre.
// The 2x rendition is a native crop. The 1x rendition is a Lanczos downsample
// of that same crop, so the framing matches and text is not upscaled.
// WebP is used when it fits the budget. Otherwise JPEG, then PNG.
func TileImage(s Source, width int) ([]byte, string, error) {
	outW, outH := tileSize(width)
	if len(s.PNG) == 0 {
		return nil, "", nil
	}
	src, err := png.Decode(bytes.NewReader(s.PNG))
	if err != nil {
		return nil, "", err
	}
	img := renderTile(src, s, outW, outH)
	return encodeTile(img)
}

func tileSize(width int) (int, int) {
	if width >= TileW2 {
		return TileW2, TileH2
	}
	return TileW, TileH
}

func renderTile(src image.Image, s Source, outW, outH int) image.Image {
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	if sw < 1 || sh < 1 {
		return src
	}
	mx, my := focusPoint(b, s)
	cropW, cropH := TileW2, TileH2
	if cropW > sw {
		cropW = sw
	}
	if cropH > sh {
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
		return src
	}
	view := image.NewNRGBA(image.Rect(0, 0, crop.Dx(), crop.Dy()))
	xdraw.Draw(view, view.Bounds(), src, crop.Min, xdraw.Src)
	if outW >= view.Bounds().Dx() && outH >= view.Bounds().Dy() {
		return view
	}
	return scaleLanczos(view, outW, outH)
}

// focusPoint maps a marker into image pixels and clamps it to the bitmap.
// A point that already lies inside the image is used as-is, which matches
// markers stored relative to the captured monitor. Anything else is scaled
// from the coordinate space, then clamped to the edges. Timer frames use
// the centre.
func focusPoint(b image.Rectangle, s Source) (int, int) {
	sw, sh := b.Dx(), b.Dy()
	if s.Trigger != "click" && s.Trigger != "key" {
		return b.Min.X + sw/2, b.Min.Y + sh/2
	}
	x, y := s.X, s.Y
	inside := x >= 0 && y >= 0 && x < sw && y < sh
	if !inside && s.ScreenW > 0 && s.ScreenH > 0 {
		x = x * sw / s.ScreenW
		y = y * sh / s.ScreenH
	}
	if x < 0 {
		x = 0
	}
	if y < 0 {
		y = 0
	}
	if x >= sw {
		x = sw - 1
	}
	if y >= sh {
		y = sh - 1
	}
	return b.Min.X + x, b.Min.Y + y
}

func encodeTile(img image.Image) ([]byte, string, error) {
	var webpBuf bytes.Buffer
	webpErr := nativewebp.Encode(&webpBuf, img, nil)
	if webpErr == nil && webpBuf.Len() > 0 && webpBuf.Len() <= TileBudget {
		return webpBuf.Bytes(), "image/webp", nil
	}
	var jpgBuf bytes.Buffer
	if err := jpeg.Encode(&jpgBuf, img, &jpeg.Options{Quality: 80}); err == nil && jpgBuf.Len() > 0 {
		return jpgBuf.Bytes(), "image/jpeg", nil
	}
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		if webpErr != nil {
			return nil, "", webpErr
		}
		return nil, "", err
	}
	return pngBuf.Bytes(), "image/png", nil
}
