package contract

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"math"

	xdraw "golang.org/x/image/draw"
)

// EncodeThumbnail resizes rawPNG to fit within ThumbMaxWidth×ThumbMaxHeight
// (never enlarging smaller images) and compresses it as JPEG.
func EncodeThumbnail(rawPNG []byte) ([]byte, error) {
	if len(rawPNG) == 0 {
		return nil, fmt.Errorf("empty png")
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(rawPNG))
	if err != nil {
		return nil, err
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width*cfg.Height > maxPHashPixels {
		return nil, fmt.Errorf("png dimensions out of bounds")
	}
	img, err := png.Decode(bytes.NewReader(rawPNG))
	if err != nil {
		return nil, err
	}
	return EncodeThumbnailImage(img)
}

// EncodeThumbnailImage downscales img to fit within ThumbMaxWidth×ThumbMaxHeight
// without enlarging smaller sources and encodes a compressed JPEG copy.
func EncodeThumbnailImage(img image.Image) ([]byte, error) {
	if img == nil {
		return nil, fmt.Errorf("nil image")
	}
	b := img.Bounds()
	sw, sh := b.Dx(), b.Dy()
	if sw <= 0 || sh <= 0 {
		return nil, fmt.Errorf("empty image bounds")
	}
	tw, th := thumbFitDimensions(sw, sh, ThumbMaxWidth, ThumbMaxHeight)
	dst := image.NewRGBA(image.Rect(0, 0, tw, th))
	// Fill dark surface backdrop so any translucent pixels composite cleanly into JPEG.
	draw.Draw(dst, dst.Bounds(), &image.Uniform{C: color.RGBA{R: 11, G: 15, B: 23, A: 255}}, image.Point{}, draw.Src)
	if tw == sw && th == sh {
		draw.Draw(dst, dst.Bounds(), img, b.Min, draw.Over)
	} else {
		xdraw.CatmullRom.Scale(dst, dst.Bounds(), img, b, xdraw.Over, nil)
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: ThumbJPEGQuality}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// AnalyzeFramePNG decodes rawPNG once to compute its ImageFingerprint, check visual
// deduplication against prev (when hasPrev is true), and encode a compressed JPEG
// thumbnail when the frame is not a duplicate.
func AnalyzeFramePNG(rawPNG []byte, prev ImageFingerprint, hasPrev bool) (fp ImageFingerprint, duplicate bool, thumbJPEG []byte, err error) {
	if len(rawPNG) == 0 {
		return ImageFingerprint{}, false, nil, fmt.Errorf("empty png")
	}
	sum := sha256.Sum256(rawPNG)
	digest := hex.EncodeToString(sum[:])
	if hasPrev && SameSHA256(prev.SHA256, digest) {
		cp := prev
		return cp, true, nil, nil
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(rawPNG))
	if err != nil {
		return ImageFingerprint{}, false, nil, err
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width*cfg.Height > maxPHashPixels {
		return ImageFingerprint{}, false, nil, fmt.Errorf("png dimensions out of bounds")
	}
	img, err := png.Decode(bytes.NewReader(rawPNG))
	if err != nil {
		return ImageFingerprint{}, false, nil, err
	}
	fp = FingerprintImage(img)
	fp.SHA256 = digest
	fp.PixelSHA = hashPixels(img)
	// Exact pixels only. A coarse perceptual hash treats typed characters
	// as the same frame, so text never shows up in the recording.
	if hasPrev && prev.PixelSHA != "" && prev.PixelSHA == fp.PixelSHA && prev.Width == fp.Width && prev.Height == fp.Height {
		return fp, true, nil, nil
	}
	thumbJPEG, err = EncodeThumbnailImage(img)
	if err != nil {
		return fp, false, nil, err
	}
	return fp, false, thumbJPEG, nil
}

func thumbFitDimensions(sw, sh, maxW, maxH int) (int, int) {
	if sw <= maxW && sh <= maxH {
		return sw, sh
	}
	scale := float64(maxW) / float64(sw)
	if float64(sh)*scale > float64(maxH) {
		scale = float64(maxH) / float64(sh)
	}
	nw := int(math.Round(float64(sw) * scale))
	nh := int(math.Round(float64(sh) * scale))
	if nw < 1 {
		nw = 1
	}
	if nh < 1 {
		nh = 1
	}
	return nw, nh
}
