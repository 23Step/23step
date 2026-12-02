package localserver

import (
	"bytes"
	"errors"
	"image"
	"image/jpeg"
	"image/png"
	"math"
	"strconv"
	"strings"

	"github.com/23Step/23step/cli/pkg/contract"
	xdraw "golang.org/x/image/draw"
)

const (
	mcpDefaultByteCap     = 1_500_000
	mcpMaxImageBytes      = 8 << 20
	mcpMaxImagePixels     = 34_000_000 // allows 8K (7680x4320), rejects decode bombs
	mcpDefaultMaxEdge     = 1280       // fits Claude/GPT vision tile budgets without wasting tokens
	mcpMaxAllowedEdge     = 1568
	mcpMinAllowedEdge     = 256
	mcpDefaultJPEGQuality = 78
)

var errMCPImageTooLarge = errors.New("image exceeds size cap")

func clampMCPMaxEdge(requested int) int {
	if requested <= 0 {
		return mcpDefaultMaxEdge
	}
	if requested < mcpMinAllowedEdge {
		return mcpMinAllowedEdge
	}
	if requested > mcpMaxAllowedEdge {
		return mcpMaxAllowedEdge
	}
	return requested
}

func decodeMCPLimitedImage(raw []byte) (image.Image, error) {
	if len(raw) == 0 {
		return nil, errors.New("empty image")
	}
	if len(raw) > mcpMaxImageBytes {
		return nil, errMCPImageTooLarge
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > mcpMaxImagePixels {
		return nil, errMCPImageTooLarge
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		// Explicit PNG/JPEG fallbacks.
		if pImg, perr := png.Decode(bytes.NewReader(raw)); perr == nil {
			return pImg, nil
		}
		if jImg, jerr := jpeg.Decode(bytes.NewReader(raw)); jerr == nil {
			return jImg, nil
		}
		return nil, err
	}
	return img, nil
}

func scaleMCPImageToMaxEdge(src image.Image, maxEdge int) image.Image {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 || (w <= maxEdge && h <= maxEdge) {
		return src
	}
	var nw, nh int
	if w >= h {
		nw = maxEdge
		nh = maxIntLocal(1, int(math.Round(float64(h)*float64(maxEdge)/float64(w))))
	} else {
		nh = maxEdge
		nw = maxIntLocal(1, int(math.Round(float64(w)*float64(maxEdge)/float64(h))))
	}
	dst := image.NewRGBA(image.Rect(0, 0, nw, nh))
	xdraw.CatmullRom.Scale(dst, dst.Bounds(), src, b, xdraw.Over, nil)
	return dst
}

// encodeOptimalMCPVisionImage downscales src to <=maxEdge and encodes compact JPEG
// (stepping down quality/size automatically to stay below byteCap).
func encodeOptimalMCPVisionImage(src image.Image, maxEdge, quality, byteCap int) (encoded []byte, mime string, outW, outH int, err error) {
	if byteCap <= 0 {
		byteCap = mcpDefaultByteCap
	}
	if quality < 50 {
		quality = 50
	} else if quality > 90 {
		quality = 90
	}
	curEdge := clampMCPMaxEdge(maxEdge)
	curQ := quality
	for attempt := 0; attempt < 5; attempt++ {
		scaled := scaleMCPImageToMaxEdge(src, curEdge)
		sb := scaled.Bounds()
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, scaled, &jpeg.Options{Quality: curQ}); err != nil {
			return nil, "", 0, 0, err
		}
		if buf.Len() <= byteCap || attempt == 4 {
			return buf.Bytes(), "image/jpeg", sb.Dx(), sb.Dy(), nil
		}
		curQ = maxIntLocal(50, curQ-12)
		curEdge = maxIntLocal(mcpMinAllowedEdge, int(float64(curEdge)*0.8))
	}
	return nil, "", 0, 0, errMCPImageTooLarge
}

func cropMCPNormRect(src image.Image, nx, ny, nw, nh float64) image.Image {
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	if sw < 2 || sh < 2 || nw <= 0 || nh <= 0 {
		return src
	}
	if nx < 0 {
		nx = 0
	}
	if ny < 0 {
		ny = 0
	}
	if nx >= 1 || ny >= 1 {
		return src
	}
	if nx+nw > 1 {
		nw = 1 - nx
	}
	if ny+nh > 1 {
		nh = 1 - ny
	}
	x0 := b.Min.X + int(math.Floor(nx*float64(sw)))
	y0 := b.Min.Y + int(math.Floor(ny*float64(sh)))
	x1 := b.Min.X + int(math.Ceil((nx+nw)*float64(sw)))
	y1 := b.Min.Y + int(math.Ceil((ny+nh)*float64(sh)))
	if x1 <= x0+1 {
		x1 = minIntLocal(b.Max.X, x0+2)
	}
	if y1 <= y0+1 {
		y1 = minIntLocal(b.Max.Y, y0+2)
	}
	rect := image.Rect(x0, y0, x1, y1).Intersect(b)
	if rect.Empty() {
		return src
	}
	dst := image.NewRGBA(image.Rect(0, 0, rect.Dx(), rect.Dy()))
	xdraw.Copy(dst, image.Point{}, src, rect, xdraw.Src, nil)
	return dst
}

func cropMCPAroundNormPoint(src image.Image, nx, ny, winW, winH float64) image.Image {
	x0 := math.Max(0, nx-winW/2)
	y0 := math.Max(0, ny-winH/2)
	if x0+winW > 1 {
		x0 = math.Max(0, 1-winW)
	}
	if y0+winH > 1 {
		y0 = math.Max(0, 1-winH)
	}
	return cropMCPNormRect(src, x0, y0, winW, winH)
}

func applyMCPImageROICrop(src image.Image, f contract.StoredFrame, ann contract.Annotation, cropMap map[string]any, selector string) (image.Image, bool) {
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	if sw < 2 || sh < 2 {
		return src, false
	}

	if len(cropMap) > 0 {
		fx := mcpFloatArg(cropMap, "x")
		fy := mcpFloatArg(cropMap, "y")
		fw := mcpFloatArg(cropMap, "w")
		fh := mcpFloatArg(cropMap, "h")
		if fw > 0 && fh > 0 {
			if fx > 1 || fy > 1 || fw > 1 || fh > 1 || mcpBoolArg(cropMap, "pixels") {
				fx /= float64(sw)
				fy /= float64(sh)
				fw /= float64(sw)
				fh /= float64(sh)
			}
			out := cropMCPNormRect(src, fx, fy, fw, fh)
			return out, out.Bounds().Dx() != sw || out.Bounds().Dy() != sh
		}
	}

	selector = strings.TrimSpace(selector)
	if selector == "" {
		return src, false
	}
	low := strings.ToLower(selector)

	if f.Element != nil {
		matchesElem := low == "target" || low == "focus" || low == "active" || low == "element" || low == "click"
		if !matchesElem {
			cleanSel := strings.TrimPrefix(strings.Trim(low, "#.[]\"'"), "role=")
			if (f.Element.Tag != "" && strings.Contains(strings.ToLower(f.Element.Tag), cleanSel)) ||
				(f.Element.Role != "" && strings.Contains(strings.ToLower(f.Element.Role), cleanSel)) ||
				(f.Element.Name != "" && strings.Contains(strings.ToLower(f.Element.Name), cleanSel)) {
				matchesElem = true
			}
		}
		if matchesElem && f.Element.Rect != nil && f.Element.Rect.W > 0 && f.Element.Rect.H > 0 {
			padX := math.Max(0.06, f.Element.Rect.W*0.25)
			padY := math.Max(0.06, f.Element.Rect.H*0.25)
			rx := math.Max(0, f.Element.Rect.X-padX)
			ry := math.Max(0, f.Element.Rect.Y-padY)
			rw := math.Min(1-rx, f.Element.Rect.W+padX*2)
			rh := math.Min(1-ry, f.Element.Rect.H+padY*2)
			out := cropMCPNormRect(src, rx, ry, rw, rh)
			return out, out.Bounds().Dx() != sw || out.Bounds().Dy() != sh
		}
	}

	if strings.HasPrefix(low, "pin:") {
		if idx, err := strconv.Atoi(strings.TrimPrefix(low, "pin:")); err == nil && idx >= 1 && idx <= len(ann.Notes) {
			pin := ann.Notes[idx-1]
			out := cropMCPAroundNormPoint(src, pin.X, pin.Y, 0.45, 0.45)
			return out, out.Bounds().Dx() != sw || out.Bounds().Dy() != sh
		}
	}
	for _, pin := range ann.Notes {
		if pin.Text != "" && strings.Contains(strings.ToLower(pin.Text), low) {
			out := cropMCPAroundNormPoint(src, pin.X, pin.Y, 0.45, 0.45)
			return out, out.Bounds().Dx() != sw || out.Bounds().Dy() != sh
		}
	}
	for _, st := range ann.Strokes {
		if st.W > 0 && st.H > 0 && (low == "rect" || low == "annotation" || (st.Text != "" && strings.Contains(strings.ToLower(st.Text), low))) {
			out := cropMCPNormRect(src, st.X, st.Y, st.W, st.H)
			return out, out.Bounds().Dx() != sw || out.Bounds().Dy() != sh
		}
	}

	cx, cy := f.X, f.Y
	if f.Monitor != nil && f.Monitor.W > 0 && f.Monitor.H > 0 && (f.Monitor.W != sw || f.Monitor.H != sh) {
		cx = cx * sw / f.Monitor.W
		cy = cy * sh / f.Monitor.H
	}
	if cx > 0 || cy > 0 || low == "click" || low == "focus" || low == "active" {
		if cx <= 0 && cy <= 0 {
			cx, cy = sw/2, sh/2
		}
		roiW := minIntLocal(sw, maxIntLocal(320, sw/2))
		roiH := minIntLocal(sh, maxIntLocal(240, sh/2))
		x0 := maxIntLocal(0, minIntLocal(sw-roiW, cx-roiW/2))
		y0 := maxIntLocal(0, minIntLocal(sh-roiH, cy-roiH/2))
		out := cropMCPNormRect(src, float64(x0)/float64(sw), float64(y0)/float64(sh), float64(roiW)/float64(sw), float64(roiH)/float64(sh))
		return out, out.Bounds().Dx() != sw || out.Bounds().Dy() != sh
	}

	return src, false
}

func minIntLocal(a, b int) int {
	if a < b {
		return a
	}
	return b
}
