package mcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"math"
	"strconv"
	"strings"

	"github.com/HugoSmits86/nativewebp"
	"github.com/23Step/23step/server/internal/billing"
	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
	xdraw "golang.org/x/image/draw"
)

const (
	// DefaultMomentMaxEdge and MaxMomentEdge match Claude/GPT vision tile limits
	// (1280px–1568px long edge) so higher resolutions never waste bandwidth/tokens.
	DefaultMomentMaxEdge = 1280
	MaxMomentEdge        = 1568
	MinMomentEdge        = 256
	// DefaultLossyQuality (78, within 75–82) cuts PNG UI payloads by 70–85% with crisp text.
	DefaultLossyQuality = 78
)

type momentImageDoc struct {
	RunID             string     `json:"run_id"`
	StepID            string     `json:"step_id,omitempty"`
	Step              int        `json:"step"`
	Moment            int        `json:"moment"`
	Seq               int        `json:"seq,omitempty"`
	Branch            string     `json:"branch,omitempty"`
	MIME              string     `json:"mime,omitempty"`
	Bytes             int        `json:"bytes"`
	SourceDimensions  *frameDims `json:"source_dimensions,omitempty"`
	OutputDimensions  *frameDims `json:"output_dimensions,omitempty"`
	Cropped           bool       `json:"cropped,omitempty"`
	IdenticalToStep   int        `json:"identical_to_step,omitempty"`
	IdenticalToMoment int        `json:"identical_to_moment,omitempty"`
	Deduplicated      bool       `json:"deduplicated,omitempty"`
	Audience          []string   `json:"audience"`
	ScreenshotURI     string     `json:"screenshot_uri,omitempty"`
	SignedURL         string     `json:"signed_url,omitempty"`
	DOMSnapshot       string     `json:"dom_snapshot,omitempty"`
}

func parseAudience(args map[string]any, defaultAud []string) []string {
	raw, ok := args["audience"]
	if !ok || raw == nil {
		return defaultAud
	}
	var out []string
	add := func(s string) {
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "assistant":
			out = appendUniqueStr(out, "assistant")
		case "user":
			out = appendUniqueStr(out, "user")
		case "both", "all":
			out = appendUniqueStr(out, "user")
			out = appendUniqueStr(out, "assistant")
		}
	}
	switch v := raw.(type) {
	case string:
		for _, p := range strings.Split(v, ",") {
			add(p)
		}
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok {
				add(s)
			}
		}
	case []string:
		for _, s := range v {
			add(s)
		}
	}
	if len(out) == 0 {
		return defaultAud
	}
	return out
}

func appendUniqueStr(list []string, val string) []string {
	for _, s := range list {
		if s == val {
			return list
		}
	}
	return append(list, val)
}

func boolArgDefault(args map[string]any, key string, def bool) bool {
	if _, ok := args[key]; !ok {
		return def
	}
	return boolArg(args, key)
}

func clampMaxEdge(requested int) int {
	if requested <= 0 {
		return DefaultMomentMaxEdge
	}
	if requested < MinMomentEdge {
		return MinMomentEdge
	}
	if requested > MaxMomentEdge {
		return MaxMomentEdge
	}
	return requested
}

func (s *Server) getMomentImage(ctx context.Context, p tenant.Principal, args map[string]any, plan billing.Plan) (toolResult, error) {
	mode := strings.ToLower(strings.TrimSpace(strArg(args, "mode")))
	audience := parseAudience(args, []string{"assistant"})

	switch mode {
	case "sheet":
		sheetArgs := cloneMap(args)
		if _, ok := sheetArgs["id"]; !ok {
			sheetArgs["id"] = firstArgStr(args, "run_id", "step_id", "id", "run", "step")
		}
		if _, ok := sheetArgs["n"]; !ok {
			nVal := intArg(args, "step", 0)
			if nVal <= 0 {
				nVal = intArg(args, "moment", 1)
			}
			sheetArgs["n"] = nVal
		}
		res, err := s.getSheet(ctx, p, sheetArgs, plan)
		if err != nil {
			return res, err
		}
		attachAudienceToImages(&res, audience)
		return res, nil

	case "preview":
		prevArgs := cloneMap(args)
		if _, ok := prevArgs["step"]; !ok {
			prevArgs["step"] = firstArgStr(args, "run_id", "step_id", "id", "run", "step")
		}
		res, err := s.stepPreview(ctx, p, prevArgs, "get_step_image")
		if err != nil {
			return res, err
		}
		reencodePreviewResult(&res, s.cap())
		attachAudienceToImages(&res, audience)
		return res, nil
	}

	ref := firstArgStr(args, "run_id", "step_id", "id", "run")
	if ref == "" {
		if rawStep := strings.TrimSpace(strArg(args, "step")); rawStep != "" {
			if _, nerr := strconv.Atoi(rawStep); nerr != nil {
				ref = rawStep
			}
		}
	}
	run, err := s.resolve(ctx, p, ref)
	if err != nil {
		return toolResult{}, err
	}
	branch := contract.NormalizeBranch(strArg(args, "branch"))
	if branch != "" && !contract.ValidActorID(branch) {
		return toolError("branch is invalid"), nil
	}

	tl, err := s.resolveTimeline(ctx, p, run, strArg(args, "branch"))
	if err != nil {
		return toolResult{}, err
	}

	mIdx := intArg(args, "step", 0)
	if mIdx <= 0 {
		mIdx = intArg(args, "moment", 0)
	}
	var target *resolvedMoment
	if mIdx >= 1 && mIdx <= len(tl.Moments) {
		cand := tl.Moments[mIdx-1]
		target = &cand
	} else if seq := intArg(args, "seq", 0); seq > 0 {
		for i := range tl.Moments {
			if tl.Moments[i].Frame != nil && tl.Moments[i].Frame.Seq == seq {
				cand := tl.Moments[i]
				target = &cand
				break
			}
		}
	}
	if target == nil {
		return toolError(fmt.Sprintf("step %d is out of range (1..%d)", mIdx, len(tl.Moments))), nil
	}
	if !target.HasScreenshot || target.Frame == nil {
		return toolError(fmt.Sprintf("step %d (%s) has no screenshot; call inspect_step instead", target.Moment, target.Kind)), nil
	}

	includeDOM := boolArgDefault(args, "include_dom", true)
	shownBranch := branch
	if shownBranch == "" {
		shownBranch = "main"
	}

	// If caller passes skip_if_duplicate=true on a visually identical frame,
	// return the pointer + DOM text snapshot without transmitting duplicate bytes.
	if boolArg(args, "skip_if_duplicate") && target.IdenticalToMoment > 0 {
		doc := momentImageDoc{
			RunID:             run.ID,
			StepID:            run.ID,
			Step:              target.Moment,
			Moment:            target.Moment,
			Seq:               target.Frame.Seq,
			Branch:            shownBranch,
			Bytes:             0,
			SourceDimensions:  &frameDims{W: target.Width, H: target.Height},
			IdenticalToStep:   target.IdenticalToMoment,
			IdenticalToMoment: target.IdenticalToMoment,
			Deduplicated:      true,
			Audience:          audience,
			ScreenshotURI:     target.ScreenshotURI,
		}
		if includeDOM {
			doc.DOMSnapshot = target.DOMSnapshot
		}
		msg := fmt.Sprintf("step %d screenshot is visually identical to step %d (uri=%s); skipped duplicate image bytes",
			target.Moment, target.IdenticalToMoment, target.ScreenshotURI)
		if includeDOM && target.DOMSnapshot != "" {
			msg += "\n" + target.DOMSnapshot
		}
		if err := s.DB.Audit(ctx, p, "get_step_image", run.ID, "ok", 0); err != nil {
			return toolResult{}, err
		}
		return toolResult{
			Content: []any{
				map[string]any{"type": "text", "text": s.fence(fmt.Sprintf("img:%s:%d", run.ID, target.Moment), msg)},
				map[string]any{"type": "resource_link", "uri": target.ScreenshotURI, "name": fmt.Sprintf("step-%d-screenshot", target.IdenticalToMoment), "mimeType": "image/webp"},
			},
			StructuredContent: doc,
		}, nil
	}

	encoded, mime, srcW, srcH, outW, outH, cropped, err := s.renderMomentScreenshot(ctx, p, run, *target, args, plan)
	if err != nil {
		return toolResult{}, err
	}

	link := ""
	if s.SignMedia != nil {
		link, err = s.SignMedia(p, run.ID, target.CanonicalBranch, target.CanonicalSeq)
		if err != nil {
			return toolResult{}, err
		}
	}
	if err := s.DB.Audit(ctx, p, "get_step_image", run.ID, "ok", len(encoded)); err != nil {
		return toolResult{}, err
	}

	var tb strings.Builder
	tb.WriteString(fmt.Sprintf("step %d screenshot (%dx%d -> %dx%d %s, %d B)",
		target.Moment, srcW, srcH, outW, outH, mime, len(encoded)))
	if target.IdenticalToMoment > 0 {
		tb.WriteString(fmt.Sprintf(" [identical_to_step=%d]", target.IdenticalToMoment))
	}
	if cropped {
		tb.WriteString(" [cropped ROI]")
	}
	if includeDOM && target.DOMSnapshot != "" {
		tb.WriteByte('\n')
		tb.WriteString(target.DOMSnapshot)
	}

	imgBlock := map[string]any{
		"type":        "image",
		"data":        base64.StdEncoding.EncodeToString(encoded),
		"mimeType":    mime,
		"annotations": map[string]any{"audience": audience},
	}
	content := []any{
		map[string]any{"type": "text", "text": s.fence(fmt.Sprintf("img:%s:%d", run.ID, target.Moment), tb.String())},
		imgBlock,
	}
	if target.ScreenshotURI != "" {
		content = append(content, map[string]any{
			"type":     "resource_link",
			"uri":      target.ScreenshotURI,
			"name":     fmt.Sprintf("step-%d-screenshot", target.Moment),
			"mimeType": mime,
		})
	}

	doc := momentImageDoc{
		RunID:             run.ID,
		StepID:            run.ID,
		Step:              target.Moment,
		Moment:            target.Moment,
		Seq:               target.Frame.Seq,
		Branch:            shownBranch,
		MIME:              mime,
		Bytes:             len(encoded),
		SourceDimensions:  &frameDims{W: srcW, H: srcH},
		OutputDimensions:  &frameDims{W: outW, H: outH},
		Cropped:           cropped,
		IdenticalToStep:   target.IdenticalToMoment,
		IdenticalToMoment: target.IdenticalToMoment,
		Audience:          audience,
		ScreenshotURI:     target.ScreenshotURI,
		SignedURL:         link,
	}
	if includeDOM {
		doc.DOMSnapshot = target.DOMSnapshot
	}

	return toolResult{
		Content:           content,
		StructuredContent: doc,
	}, nil
}

func (s *Server) renderMomentScreenshot(ctx context.Context, p tenant.Principal, run tenant.RunMeta, target resolvedMoment, args map[string]any, plan billing.Plan) (encoded []byte, mime string, srcW, srcH, outW, outH int, cropped bool, err error) {
	retry, err := s.DB.Allow(ctx, p, 0, s.cap(), plan.KeyRPM, plan.OrgRPM, plan.DailyImageBytes)
	if err != nil {
		if errors.Is(err, tenant.ErrLimited) {
			return nil, "", 0, 0, 0, 0, false, limitError{retry: retry}
		}
		return nil, "", 0, 0, 0, 0, false, err
	}

	raw, err := s.Frames.Image(ctx, run.ID, target.CanonicalBranch, target.CanonicalSeq)
	if err != nil && target.CanonicalSeq != target.Frame.Seq {
		raw, err = s.Frames.Image(ctx, run.ID, target.Frame.Branch, target.Frame.Seq)
	}
	if err != nil {
		return nil, "", 0, 0, 0, 0, false, err
	}

	img, err := decodeLimited(raw)
	if err != nil {
		return nil, "", 0, 0, 0, 0, false, err
	}
	srcBounds := img.Bounds()
	srcW, srcH = srcBounds.Dx(), srcBounds.Dy()

	selector := firstArgStr(args, "element_selector", "selector")
	cropMap, _ := args["crop"].(map[string]any)
	img, cropped = applyROICrop(img, *target.Frame, target.Annotation, cropMap, selector)

	maxEdge := clampMaxEdge(intArg(args, "max_edge", DefaultMomentMaxEdge))
	quality := intArg(args, "quality", DefaultLossyQuality)
	if quality < 50 {
		quality = 50
	} else if quality > 90 {
		quality = 90
	}
	format := strings.ToLower(strings.TrimSpace(strArg(args, "format")))

	encoded, mime, outW, outH, err = encodeOptimalVisionImage(img, maxEdge, format, quality, s.cap())
	if err != nil {
		return nil, "", 0, 0, 0, 0, false, err
	}
	return encoded, mime, srcW, srcH, outW, outH, cropped, nil
}

func cropROIImage(src image.Image, crop map[string]any) image.Image {
	fx := floatArg(crop, "x")
	fy := floatArg(crop, "y")
	fw := floatArg(crop, "w")
	fh := floatArg(crop, "h")
	if fw <= 0 || fh <= 0 {
		return src
	}
	if fx > 1 || fy > 1 || fw > 1 || fh > 1 || boolArg(crop, "pixels") {
		b := src.Bounds()
		if b.Dx() > 0 && b.Dy() > 0 {
			return cropImage(src, map[string]any{
				"x": fx / float64(b.Dx()),
				"y": fy / float64(b.Dy()),
				"w": fw / float64(b.Dx()),
				"h": fh / float64(b.Dy()),
			})
		}
	}
	return cropImage(src, crop)
}

func applyROICrop(src image.Image, f contract.StoredFrame, ann contract.Annotation, cropMap map[string]any, selector string) (image.Image, bool) {
	if len(cropMap) > 0 {
		out := cropROIImage(src, cropMap)
		return out, out.Bounds() != src.Bounds()
	}
	selector = strings.TrimSpace(selector)
	if selector == "" {
		return src, false
	}

	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	if sw < 2 || sh < 2 {
		return src, false
	}
	low := strings.ToLower(selector)

	// 1. Check recorded DOM Element bounding box if selector names target/focus/click or matches tag/role/name.
	if f.Element != nil {
		matchesElem := low == "target" || low == "focus" || low == "active" || low == "element" || low == "click"
		if !matchesElem {
			cleanSel := strings.Trim(low, "#.[]\"'")
			cleanSel = strings.TrimPrefix(cleanSel, "role=")
			if (f.Element.Tag != "" && strings.Contains(f.Element.Tag, cleanSel)) ||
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
			out := cropImage(src, map[string]any{"x": rx, "y": ry, "w": rw, "h": rh})
			return out, out.Bounds() != b
		}
	}

	// 2. Check annotation pins (e.g. "pin:1" or pin text) and rect strokes.
	if strings.HasPrefix(low, "pin:") {
		if idx, err := strconv.Atoi(strings.TrimPrefix(low, "pin:")); err == nil && idx >= 1 && idx <= len(ann.Notes) {
			pin := ann.Notes[idx-1]
			out := cropAroundNormPoint(src, pin.X, pin.Y, 0.45, 0.45)
			return out, out.Bounds() != b
		}
	}
	for _, pin := range ann.Notes {
		if pin.Text != "" && strings.Contains(strings.ToLower(pin.Text), low) {
			out := cropAroundNormPoint(src, pin.X, pin.Y, 0.45, 0.45)
			return out, out.Bounds() != b
		}
	}
	for _, st := range ann.Strokes {
		if st.W > 0 && st.H > 0 && (low == "rect" || low == "annotation" || (st.Text != "" && strings.Contains(strings.ToLower(st.Text), low))) {
			out := cropImage(src, map[string]any{"x": st.X, "y": st.Y, "w": st.W, "h": st.H})
			return out, out.Bounds() != b
		}
	}

	// 3. Fallback ROI window centered around the captured interaction point (f.X, f.Y).
	cx, cy := f.X, f.Y
	if f.Monitor != nil && f.Monitor.W > 0 && f.Monitor.H > 0 && (f.Monitor.W != sw || f.Monitor.H != sh) {
		cx = cx * sw / f.Monitor.W
		cy = cy * sh / f.Monitor.H
	}
	if cx > 0 || cy > 0 || low == "click" || low == "focus" || low == "active" {
		if cx <= 0 && cy <= 0 {
			cx, cy = sw/2, sh/2
		}
		roiW := minInt(sw, maxInt(320, sw/2))
		roiH := minInt(sh, maxInt(240, sh/2))
		x0 := cx - roiW/2
		y0 := cy - roiH/2
		if x0 < 0 {
			x0 = 0
		}
		if y0 < 0 {
			y0 = 0
		}
		if x0+roiW > sw {
			x0 = sw - roiW
		}
		if y0+roiH > sh {
			y0 = sh - roiH
		}
		out := cropImage(src, map[string]any{
			"x": float64(x0) / float64(sw),
			"y": float64(y0) / float64(sh),
			"w": float64(roiW) / float64(sw),
			"h": float64(roiH) / float64(sh),
		})
		return out, out.Bounds() != b
	}

	return src, false
}

func cropAroundNormPoint(src image.Image, nx, ny, winW, winH float64) image.Image {
	x0 := math.Max(0, nx-winW/2)
	y0 := math.Max(0, ny-winH/2)
	if x0+winW > 1 {
		x0 = math.Max(0, 1-winW)
	}
	if y0+winH > 1 {
		y0 = math.Max(0, 1-winH)
	}
	return cropImage(src, map[string]any{
		"x": x0, "y": y0,
		"w": math.Min(1-x0, winW),
		"h": math.Min(1-y0, winH),
	})
}

func scaleFitCatmullRom(src image.Image, maxEdge int) image.Image {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return src
	}
	long := w
	if h > long {
		long = h
	}
	if long <= maxEdge {
		return src
	}
	nw := int(math.Round(float64(w) * float64(maxEdge) / float64(long)))
	nh := int(math.Round(float64(h) * float64(maxEdge) / float64(long)))
	if nw < 1 {
		nw = 1
	}
	if nh < 1 {
		nh = 1
	}
	dst := image.NewNRGBA(image.Rect(0, 0, nw, nh))
	xdraw.CatmullRom.Scale(dst, dst.Bounds(), src, b, xdraw.Src, nil)
	return dst
}

// encodeOptimalVisionImage downscales img to maxEdge and encodes it as WebP or
// JPEG (quality 75–82 default) within capBytes.
func encodeOptimalVisionImage(src image.Image, maxEdge int, format string, quality, capBytes int) (raw []byte, mime string, outW, outH int, err error) {
	edge := maxEdge
	q := quality
	for attempt := 0; attempt < 5; attempt++ {
		scaled := scaleFitCatmullRom(src, edge)
		sb := scaled.Bounds()
		outW, outH = sb.Dx(), sb.Dy()

		switch format {
		case "jpeg", "jpg":
			var jbuf bytes.Buffer
			if jerr := jpeg.Encode(&jbuf, scaled, &jpeg.Options{Quality: q}); jerr == nil && jbuf.Len() <= capBytes {
				return jbuf.Bytes(), "image/jpeg", outW, outH, nil
			}
		case "webp":
			var wbuf bytes.Buffer
			if werr := nativewebp.Encode(&wbuf, scaled, nil); werr == nil && wbuf.Len() > 0 && wbuf.Len() <= capBytes {
				return wbuf.Bytes(), "image/webp", outW, outH, nil
			}
			// Fallback to JPEG if lossless WebP exceeds byte cap on noisy photos.
			var jbuf bytes.Buffer
			if jerr := jpeg.Encode(&jbuf, scaled, &jpeg.Options{Quality: q}); jerr == nil && jbuf.Len() <= capBytes {
				return jbuf.Bytes(), "image/jpeg", outW, outH, nil
			}
		default:
			// Auto: compare JPEG(q=78) vs WebP and serve whichever is smaller & fits capBytes.
			var jbuf bytes.Buffer
			jOK := jpeg.Encode(&jbuf, scaled, &jpeg.Options{Quality: q}) == nil && jbuf.Len() > 0
			var wbuf bytes.Buffer
			wOK := nativewebp.Encode(&wbuf, scaled, nil) == nil && wbuf.Len() > 0

			if wOK && jOK {
				if wbuf.Len() <= jbuf.Len() && wbuf.Len() <= capBytes {
					return wbuf.Bytes(), "image/webp", outW, outH, nil
				}
				if jbuf.Len() <= capBytes {
					return jbuf.Bytes(), "image/jpeg", outW, outH, nil
				}
			} else if jOK && jbuf.Len() <= capBytes {
				return jbuf.Bytes(), "image/jpeg", outW, outH, nil
			} else if wOK && wbuf.Len() <= capBytes {
				return wbuf.Bytes(), "image/webp", outW, outH, nil
			}
		}

		edge = edge * 3 / 4
		if q > 60 {
			q -= 8
		}
		if edge < 128 {
			break
		}
	}
	return nil, "", 0, 0, errImageTooLarge
}

func attachAudienceToImages(res *toolResult, audience []string) {
	if len(audience) == 0 {
		return
	}
	for i := range res.Content {
		m, ok := res.Content[i].(map[string]any)
		if !ok || m["type"] != "image" {
			continue
		}
		m["annotations"] = map[string]any{"audience": audience}
	}
}

func reencodePreviewResult(res *toolResult, capBytes int) {
	for i := range res.Content {
		m, ok := res.Content[i].(map[string]any)
		if !ok || m["type"] != "image" {
			continue
		}
		mime, _ := m["mimeType"].(string)
		b64, _ := m["data"].(string)
		if mime != "image/png" || b64 == "" {
			continue
		}
		raw, err := base64.StdEncoding.DecodeString(b64)
		if err != nil {
			continue
		}
		img, err := decodeAnyImage(mime, raw)
		if err != nil {
			continue
		}
		optBytes, optMIME, _, _, err := encodeOptimalVisionImage(img, MaxMomentEdge, "", DefaultLossyQuality, capBytes)
		if err != nil {
			continue
		}
		m["data"] = base64.StdEncoding.EncodeToString(optBytes)
		m["mimeType"] = optMIME
		if sc, ok := res.StructuredContent.(map[string]any); ok {
			sc["mime"] = optMIME
			sc["bytes"] = len(optBytes)
		}
	}
}

func cloneMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in)+2)
	for k, v := range in {
		out[k] = v
	}
	return out
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
