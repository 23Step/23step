package cdpinput

import (
	"math"

	"github.com/23Step/23step-client/cli/internal/capture"
	"github.com/23Step/23step-client/cli/internal/contract"
)

// PlaceElementRect converts an element box from viewport CSS pixels into a
// 0..1 box on the captured screen image.
//
// The CSS origin is the same one click points use: screenX/screenY plus the
// browser chrome offset, then device pixels. When the event is a CDP screen
// point, primaryX/primaryY is the RandR origin of that screen, and monX/monY
// is the captured monitor. Subtracting both maps the box into the same image
// pixels as the click.
func PlaceElementRect(box capture.CSSBox, screen bool, primaryX, primaryY, monX, monY, insetX, insetY, imgW, imgH int) (contract.ElementRect, bool) {
	if box.DPR <= 0 || box.Width <= 0 || box.Height <= 0 || imgW <= 0 || imgH <= 0 {
		return contract.ElementRect{}, false
	}
	x := int(math.Round((box.OriginX + box.Left) * box.DPR))
	y := int(math.Round((box.OriginY + box.Top) * box.DPR))
	w := int(math.Round(box.Width * box.DPR))
	h := int(math.Round(box.Height * box.DPR))
	if w <= 0 || h <= 0 {
		return contract.ElementRect{}, false
	}
	if screen {
		x += primaryX
		y += primaryY
	}
	x -= monX
	y -= monY
	// clipRect can inset the stored image relative to the monitor origin.
	// Clicks subtract the same delta (shot inset).
	x -= insetX
	y -= insetY
	nx := float64(x) / float64(imgW)
	ny := float64(y) / float64(imgH)
	nw := float64(w) / float64(imgW)
	nh := float64(h) / float64(imgH)
	if nx < 0 {
		nw += nx
		nx = 0
	}
	if ny < 0 {
		nh += ny
		ny = 0
	}
	if nx+nw > 1 {
		nw = 1 - nx
	}
	if ny+nh > 1 {
		nh = 1 - ny
	}
	if nw < 0.001 || nh < 0.001 || nx < 0 || ny < 0 || nx > 1 || ny > 1 {
		return contract.ElementRect{}, false
	}
	return contract.ElementRect{X: nx, Y: ny, W: nw, H: nh}, true
}
