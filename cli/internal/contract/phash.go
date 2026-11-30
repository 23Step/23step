package contract

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"
	"image"
	"image/color"
	"image/png"
	"math"
	"math/bits"
	"sort"
	"strconv"
	"strings"
	"sync"
)

const (
	dctGridSize     = 32
	dctLowFreqSize  = 8
	maxPHashPixels  = 34_000_000
	phashSpatialBit = 52
	phashSpatialMsk = (uint64(1) << phashSpatialBit) - 1
)

var (
	dctOnce  sync.Once
	dctCos   [dctLowFreqSize][dctGridSize]float64
	dctScale [dctLowFreqSize]float64
)

func initDCT() {
	dctOnce.Do(func() {
		for u := 0; u < dctLowFreqSize; u++ {
			if u == 0 {
				dctScale[u] = math.Sqrt(1.0 / float64(dctGridSize))
			} else {
				dctScale[u] = math.Sqrt(2.0 / float64(dctGridSize))
			}
			for x := 0; x < dctGridSize; x++ {
				dctCos[u][x] = math.Cos((float64(2*x+1) * float64(u) * math.Pi) / float64(2*dctGridSize))
			}
		}
	})
}

// ImageFingerprint summarizes a screenshot's dimensions, cryptographic digest,
// and 64-bit perceptual hash for visual deduplication.
type ImageFingerprint struct {
	Width     int       `json:"width,omitempty"`
	Height    int       `json:"height,omitempty"`
	SHA256    string    `json:"sha256,omitempty"`
	PHash     string    `json:"phash,omitempty"`
	MeanR     uint8     `json:"-"`
	MeanG     uint8     `json:"-"`
	MeanB     uint8     `json:"-"`
	BlockLuma [64]uint8 `json:"-"`
	Valid     bool      `json:"-"`
	// PixelSHA is the SHA-256 of width, height, and every 8-bit pixel.
	// Capture dedupe uses it for an exact pixel match. It is not stored.
	PixelSHA string `json:"-"`
}

// PNGDimensions reads the width and height from a PNG IHDR header without decoding pixels.
func PNGDimensions(raw []byte) (w, h int, ok bool) {
	if len(raw) < 24 {
		return 0, 0, false
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(raw))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return 0, 0, false
	}
	return cfg.Width, cfg.Height, true
}

// FingerprintPNG computes SHA-256, dimensions, and a 64-bit DCT perceptual hash
// from encoded PNG bytes.
func FingerprintPNG(raw []byte) (ImageFingerprint, error) {
	if len(raw) == 0 {
		return ImageFingerprint{}, fmt.Errorf("empty png")
	}
	sum := sha256.Sum256(raw)
	digest := hex.EncodeToString(sum[:])
	cfg, err := png.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return ImageFingerprint{}, err
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width*cfg.Height > maxPHashPixels {
		return ImageFingerprint{}, fmt.Errorf("png dimensions out of bounds")
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return ImageFingerprint{}, err
	}
	fp := FingerprintImage(img)
	fp.SHA256 = digest
	return fp, nil
}

// FingerprintImage computes a 64-bit perceptual hash from an in-memory image.
// The top 12 bits encode quantized 4-bit mean R, G, B channels so flat frames
// of different colors never collide, and the low 52 bits encode the 2D-DCT AC
// spatial structure around the median coefficient.
func FingerprintImage(img image.Image) ImageFingerprint {
	initDCT()
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return ImageFingerprint{}
	}
	var luma [dctGridSize][dctGridSize]float64
	var sumR, sumG, sumB uint64
	for gy := 0; gy < dctGridSize; gy++ {
		// Sample center of each 32×32 cell.
		sy := b.Min.Y + (gy*2+1)*h/(2*dctGridSize)
		if sy >= b.Max.Y {
			sy = b.Max.Y - 1
		}
		for gx := 0; gx < dctGridSize; gx++ {
			sx := b.Min.X + (gx*2+1)*w/(2*dctGridSize)
			if sx >= b.Max.X {
				sx = b.Max.X - 1
			}
			r16, g16, b16, _ := img.At(sx, sy).RGBA()
			r := uint8(r16 >> 8)
			g := uint8(g16 >> 8)
			bl := uint8(b16 >> 8)
			sumR += uint64(r)
			sumG += uint64(g)
			sumB += uint64(bl)
			luma[gy][gx] = 0.299*float64(r) + 0.587*float64(g) + 0.114*float64(bl)
		}
	}

	const samples = dctGridSize * dctGridSize
	meanR := uint8(sumR / samples)
	meanG := uint8(sumG / samples)
	meanB := uint8(sumB / samples)

	var blockLuma [64]uint8
	for by := 0; by < 8; by++ {
		for bx := 0; bx < 8; bx++ {
			var acc float64
			for dy := 0; dy < 4; dy++ {
				for dx := 0; dx < 4; dx++ {
					acc += luma[by*4+dy][bx*4+dx]
				}
			}
			v := int(math.Round(acc / 16.0))
			if v < 0 {
				v = 0
			} else if v > 255 {
				v = 255
			}
			blockLuma[by*8+bx] = uint8(v)
		}
	}

	// Separable 2D DCT: first rows (32 -> 8), then columns (32 -> 8).
	var rowDCT [dctGridSize][dctLowFreqSize]float64
	for y := 0; y < dctGridSize; y++ {
		for u := 0; u < dctLowFreqSize; u++ {
			var acc float64
			for x := 0; x < dctGridSize; x++ {
				acc += luma[y][x] * dctCos[u][x]
			}
			rowDCT[y][u] = acc * dctScale[u]
		}
	}
	var dct [dctLowFreqSize][dctLowFreqSize]float64
	for v := 0; v < dctLowFreqSize; v++ {
		for u := 0; u < dctLowFreqSize; u++ {
			var acc float64
			for y := 0; y < dctGridSize; y++ {
				acc += rowDCT[y][u] * dctCos[v][y]
			}
			dct[v][u] = acc * dctScale[v]
		}
	}

	// Collect the first 52 low-frequency AC terms in zig-zag / radial order.
	ac := make([]float64, 0, phashSpatialBit)
	for sumUV := 1; sumUV <= (dctLowFreqSize-1)*2 && len(ac) < phashSpatialBit; sumUV++ {
		for v := 0; v <= sumUV && len(ac) < phashSpatialBit; v++ {
			u := sumUV - v
			if u < 0 || u >= dctLowFreqSize || v >= dctLowFreqSize {
				continue
			}
			ac = append(ac, dct[v][u])
		}
	}
	sorted := make([]float64, len(ac))
	copy(sorted, ac)
	sort.Float64s(sorted)
	median := sorted[len(sorted)/2]

	var spatial uint64
	for i, coeff := range ac {
		if coeff > median+1e-4 {
			spatial |= uint64(1) << uint(i)
		}
	}
	colorBits := (uint64(meanR>>4)&0x0f)<<8 | (uint64(meanG>>4)&0x0f)<<4 | (uint64(meanB>>4) & 0x0f)
	packed := (colorBits << phashSpatialBit) | (spatial & phashSpatialMsk)

	return ImageFingerprint{
		Width:     w,
		Height:    h,
		PHash:     fmt.Sprintf("%016x", packed),
		MeanR:     meanR,
		MeanG:     meanG,
		MeanB:     meanB,
		BlockLuma: blockLuma,
		Valid:     true,
	}
}

// ParsePHash parses a 16-hex-character perceptual hash.
func ParsePHash(s string) (uint64, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	if len(s) != 16 {
		return 0, false
	}
	v, err := strconv.ParseUint(s, 16, 64)
	if err != nil {
		return 0, false
	}
	return v, true
}

// PHashDistance returns the spatial Hamming distance (0..52) and max 4-bit RGB
// channel delta (0..15) between two packed 64-bit perceptual hashes.
func PHashDistance(h1, h2 uint64) (spatialBits int, maxColorStep int) {
	spatialBits = bits.OnesCount64((h1 ^ h2) & phashSpatialMsk)
	c1 := h1 >> phashSpatialBit
	c2 := h2 >> phashSpatialBit
	for shift := uint(0); shift <= 8; shift += 4 {
		v1 := int((c1 >> shift) & 0x0f)
		v2 := int((c2 >> shift) & 0x0f)
		diff := v1 - v2
		if diff < 0 {
			diff = -diff
		}
		if diff > maxColorStep {
			maxColorStep = diff
		}
	}
	return spatialBits, maxColorStep
}

// SameVisualFrame reports whether two frames represent visually identical UI
// states (exact SHA-256 match, or matching dimensions + near-identical pHash).
func SameVisualFrame(a, b ImageFingerprint) bool {
	if a.SHA256 != "" && a.SHA256 == b.SHA256 {
		return true
	}
	if a.Width > 0 && b.Width > 0 && (a.Width != b.Width || a.Height != b.Height) {
		return false
	}
	h1, ok1 := ParsePHash(a.PHash)
	h2, ok2 := ParsePHash(b.PHash)
	if !ok1 || !ok2 {
		return false
	}
	spatialDist, colorStep := PHashDistance(h1, h2)
	if spatialDist > 2 || colorStep > 1 {
		return false
	}
	if a.Valid && b.Valid {
		if absDiffU8(a.MeanR, b.MeanR) > 3 || absDiffU8(a.MeanG, b.MeanG) > 3 || absDiffU8(a.MeanB, b.MeanB) > 3 {
			return false
		}
		for i := range a.BlockLuma {
			if absDiffU8(a.BlockLuma[i], b.BlockLuma[i]) > 8 {
				return false
			}
		}
	}
	return true
}

func absDiffU8(a, b uint8) int {
	if a >= b {
		return int(a - b)
	}
	return int(b - a)
}

// ExactPixelDiff counts pixels whose 8-bit RGBA values differ.
// ok is false when the images have different dimensions or either is nil.
func ExactPixelDiff(a, b image.Image) (n int, ok bool) {
	if a == nil || b == nil {
		return 0, false
	}
	ab, bb := a.Bounds(), b.Bounds()
	if ab.Dx() != bb.Dx() || ab.Dy() != bb.Dy() || ab.Dx() <= 0 || ab.Dy() <= 0 {
		return 0, false
	}
	for y := 0; y < ab.Dy(); y++ {
		for x := 0; x < ab.Dx(); x++ {
			if pixel8(a.At(ab.Min.X+x, ab.Min.Y+y)) != pixel8(b.At(bb.Min.X+x, bb.Min.Y+y)) {
				n++
			}
		}
	}
	return n, true
}

func hashPixels(img image.Image) string {
	if img == nil {
		return ""
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return ""
	}
	sum := sha256.New()
	var hdr [8]byte
	hdr[0] = byte(w >> 24)
	hdr[1] = byte(w >> 16)
	hdr[2] = byte(w >> 8)
	hdr[3] = byte(w)
	hdr[4] = byte(h >> 24)
	hdr[5] = byte(h >> 16)
	hdr[6] = byte(h >> 8)
	hdr[7] = byte(h)
	sum.Write(hdr[:])
	if rgba, ok := img.(*image.RGBA); ok && writePix(sum, rgba.Pix, rgba.Stride, rgba.Rect, b, w, h) {
		return hex.EncodeToString(sum.Sum(nil))
	}
	if nrgba, ok := img.(*image.NRGBA); ok && nrgba.Rect.Eq(b) {
		row := make([]byte, w*4)
		for y := 0; y < h; y++ {
			off := nrgba.PixOffset(b.Min.X, b.Min.Y+y)
			src := nrgba.Pix[off : off+w*4]
			opaque := true
			for i := 3; i < len(src); i += 4 {
				if src[i] != 0xff {
					opaque = false
					break
				}
			}
			if opaque {
				sum.Write(src)
				continue
			}
			for i := 0; i < len(src); i += 4 {
				a := uint32(src[i+3])
				r := uint32(src[i]) * 0x101 * a / 0xff
				g := uint32(src[i+1]) * 0x101 * a / 0xff
				bl := uint32(src[i+2]) * 0x101 * a / 0xff
				row[i] = uint8(r >> 8)
				row[i+1] = uint8(g >> 8)
				row[i+2] = uint8(bl >> 8)
				row[i+3] = uint8(a)
			}
			sum.Write(row)
		}
		return hex.EncodeToString(sum.Sum(nil))
	}
	writePixelHash(sum, img)
	return hex.EncodeToString(sum.Sum(nil))
}

// SameSHA256 reports an exact encoded-byte match. Callers use it to skip
// a pixel walk.
func SameSHA256(a, b string) bool {
	return a != "" && a == b
}

func writePix(sum hash.Hash, pix []byte, stride int, rect, b image.Rectangle, w, h int) bool {
	if stride != w*4 || !rect.Eq(b) {
		return false
	}
	start := (b.Min.Y-rect.Min.Y)*stride + (b.Min.X-rect.Min.X)*4
	end := start + h*stride
	if start < 0 || end > len(pix) {
		return false
	}
	sum.Write(pix[start:end])
	return true
}

func writePixelHash(sum hash.Hash, img image.Image) {
	b := img.Bounds()
	row := make([]byte, b.Dx()*4)
	for y := b.Min.Y; y < b.Max.Y; y++ {
		i := 0
		for x := b.Min.X; x < b.Max.X; x++ {
			p := pixel8(img.At(x, y))
			row[i] = p[0]
			row[i+1] = p[1]
			row[i+2] = p[2]
			row[i+3] = p[3]
			i += 4
		}
		sum.Write(row)
	}
}

func pixel8(c color.Color) [4]byte {
	r, g, b, a := c.RGBA()
	return [4]byte{uint8(r >> 8), uint8(g >> 8), uint8(b >> 8), uint8(a >> 8)}
}
