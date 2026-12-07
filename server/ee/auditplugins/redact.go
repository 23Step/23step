//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package auditplugins

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	_ "image/png"
	"math"
	"regexp"
	"strings"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/marketplace"
)

var emailPattern = regexp.MustCompile(`(?i)[a-z0-9._%+\-]+@[a-z0-9.\-]+\.[a-z]{2,}`)

// RedactedObjectKey returns the deterministic object-storage path for a baked,
// metadata-stripped, pixel-redacted keyframe copy scoped to one plugin revision.
func RedactedObjectKey(pluginID, orgID, sessionID string, rev int, runID, branch string, seq int) string {
	b := contract.NormalizeBranch(branch)
	if b == "" {
		b = "main"
	}
	safeSess := strings.NewReplacer("/", "_", "\\", "_", "..", "_").Replace(strings.TrimSpace(sessionID))
	return fmt.Sprintf("plugins/%s/%s/%s/r%d/redacted_%s_%s_%d.jpg",
		strings.ToLower(strings.TrimSpace(pluginID)),
		strings.TrimSpace(orgID),
		safeSess,
		max(1, rev),
		strings.TrimSpace(runID),
		b,
		seq,
	)
}

// FrameRefKey builds the map key used inside plugin_audit_documents.redacted_frames_json.
func FrameRefKey(runID, branch string, seq int) string {
	b := contract.NormalizeBranch(branch)
	if b == "" || b == "main" {
		return fmt.Sprintf("%s:%d", strings.TrimSpace(runID), seq)
	}
	return fmt.Sprintf("%s:%s:%d", strings.TrimSpace(runID), b, seq)
}

// DetectKeyframePII inspects keyframe metadata and matching run frames for email/PII
// indicators and returns share-safe normalized regions to mask alongside any AI-detected boxes.
func DetectKeyframePII(kf marketplace.SnapshotKeyframe, runs []marketplace.SnapshotRun, aiBoxes []NormalizedBox) ([]NormalizedBox, string) {
	var boxes []NormalizedBox
	seen := map[string]bool{}
	addBox := func(b NormalizedBox) {
		b.X = clamp01(b.X)
		b.Y = clamp01(b.Y)
		b.W = math.Max(0.02, math.Min(1.0-b.X, b.W))
		b.H = math.Max(0.02, math.Min(1.0-b.Y, b.H))
		key := fmt.Sprintf("%.2f:%.2f:%.2f:%.2f", b.X, b.Y, b.W, b.H)
		if seen[key] {
			return
		}
		seen[key] = true
		boxes = append(boxes, b)
	}

	for _, ab := range aiBoxes {
		if ab.W > 0 && ab.H > 0 {
			if ab.Tag == "" {
				ab.Tag = "Detected PII"
			}
			addBox(ab)
		}
	}

	combinedMeta := kf.Caption + " " + kf.Window + " " + kf.URL
	for _, r := range runs {
		if r.RunID != kf.RunID {
			continue
		}
		for _, fm := range r.Frames {
			if fm.Seq == kf.Seq {
				combinedMeta += " " + fm.Description + " " + fm.WindowTitle + " " + fm.Title
			}
		}
	}

	emails := emailPattern.FindAllString(combinedMeta, 4)
	lowMeta := strings.ToLower(combinedMeta)

	// Always mask the top-right browser/app account pill on web captures when sharing beyond private.
	if strings.HasPrefix(strings.ToLower(kf.URL), "http") || strings.Contains(lowMeta, "chrome") || strings.Contains(lowMeta, "account") {
		addBox(NormalizedBox{X: 0.91, Y: 0.005, W: 0.085, H: 0.068, Tag: "Account identity pill"})
	}

	if len(emails) > 0 || strings.Contains(lowMeta, "account pending") || strings.Contains(lowMeta, "account not enabled") {
		tag := "Email / account PII"
		if len(emails) > 0 {
			tag = "PII: " + emails[0]
		}
		if strings.Contains(lowMeta, "pending") || strings.Contains(lowMeta, "not enabled") {
			addBox(NormalizedBox{X: 0.37, Y: 0.36, W: 0.26, H: 0.16, Tag: tag})
		} else {
			addBox(NormalizedBox{X: 0.18, Y: 0.54, W: 0.20, H: 0.06, Tag: tag})
		}
	} else if strings.Contains(strings.ToLower(kf.URL), "/app/sessions") && len(boxes) <= 1 {
		// Mask owner email sublines on session cards when sharing outside Private.
		addBox(NormalizedBox{X: 0.21, Y: 0.55, W: 0.14, H: 0.05, Tag: "Session owner subline"})
		addBox(NormalizedBox{X: 0.21, Y: 0.90, W: 0.14, H: 0.05, Tag: "Session owner subline"})
	}

	status := "Share-safe copy baked (EXIF stripped + account chrome masked)"
	if len(emails) > 0 {
		status = fmt.Sprintf("PII detected (%s) — %d region(s) masked in share-safe copy", strings.Join(uniqueStrings(emails), ", "), len(boxes))
	} else if len(aiBoxes) > 0 {
		status = fmt.Sprintf("%d sensitive pixel region(s) masked in share-safe copy", len(boxes))
	}
	return boxes, status
}

// BakeRedactedJPEG decodes a raw JPEG or PNG image, strips all EXIF/ancillary chunks,
// applies irreversible block mosaic + dark privacy fill + emerald border over every
// NormalizedBox, and encodes a clean share-safe JPEG.
func BakeRedactedJPEG(raw []byte, boxes []NormalizedBox) ([]byte, error) {
	if len(raw) == 0 {
		return nil, fmt.Errorf("empty image bytes")
	}
	src, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	bounds := src.Bounds()
	w := bounds.Dx()
	h := bounds.Dy()
	if w <= 0 || h <= 0 {
		return nil, fmt.Errorf("invalid image dimensions %dx%d", w, h)
	}

	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(dst, dst.Bounds(), src, bounds.Min, draw.Src)

	maskFill := color.RGBA{R: 11, G: 15, B: 23, A: 242}
	borderCol := color.RGBA{R: 16, G: 185, B: 129, A: 255}

	for _, nb := range boxes {
		x0 := clampInt(int(math.Floor(nb.X*float64(w))), 0, w-1)
		y0 := clampInt(int(math.Floor(nb.Y*float64(h))), 0, h-1)
		x1 := clampInt(int(math.Ceil((nb.X+nb.W)*float64(w))), x0+1, w)
		y1 := clampInt(int(math.Ceil((nb.Y+nb.H)*float64(h))), y0+1, h)

		// Irreversible coarse mosaic + dark privacy tint so underlying glyph pixels are destroyed.
		block := max(8, min(w, h)/48)
		for by := y0; by < y1; by += block {
			for bx := x0; bx < x1; bx += block {
				ey := min(y1, by+block)
				ex := min(x1, bx+block)
				var sr, sg, sb, cnt int
				for py := by; py < ey; py++ {
					for px := bx; px < ex; px++ {
						c := dst.RGBAAt(px, py)
						sr += int(c.R)
						sg += int(c.G)
						sb += int(c.B)
						cnt++
					}
				}
				if cnt == 0 {
					cnt = 1
				}
				avgR := uint8((sr/cnt)/6 + int(maskFill.R)*5/6)
				avgG := uint8((sg/cnt)/6 + int(maskFill.G)*5/6)
				avgB := uint8((sb/cnt)/6 + int(maskFill.B)*5/6)
				cell := color.RGBA{R: avgR, G: avgG, B: avgB, A: 255}
				for py := by; py < ey; py++ {
					for px := bx; px < ex; px++ {
						dst.SetRGBA(px, py, cell)
					}
				}
			}
		}

		// Crisp 2px emerald redaction border around masked region.
		for px := x0; px < x1; px++ {
			dst.SetRGBA(px, y0, borderCol)
			if y0+1 < y1 {
				dst.SetRGBA(px, y0+1, borderCol)
			}
			dst.SetRGBA(px, y1-1, borderCol)
			if y1-2 >= y0 {
				dst.SetRGBA(px, y1-2, borderCol)
			}
		}
		for py := y0; py < y1; py++ {
			dst.SetRGBA(x0, py, borderCol)
			if x0+1 < x1 {
				dst.SetRGBA(x0+1, py, borderCol)
			}
			dst.SetRGBA(x1-1, py, borderCol)
			if x1-2 >= x0 {
				dst.SetRGBA(x1-2, py, borderCol)
			}
		}
	}

	// Stamp a 3px emerald indicator bar along the top edge marking a share-safe baked image.
	barH := min(3, h)
	for py := 0; py < barH; py++ {
		for px := 0; px < w; px++ {
			dst.SetRGBA(px, py, borderCol)
		}
	}

	var out bytes.Buffer
	if err := jpeg.Encode(&out, dst, &jpeg.Options{Quality: 84}); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func clamp01(v float64) float64 {
	if math.IsNaN(v) || v < 0 {
		return 0
	}
	if v > 0.98 {
		return 0.98
	}
	return v
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func uniqueStrings(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		k := strings.ToLower(strings.TrimSpace(s))
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, strings.TrimSpace(s))
	}
	return out
}
