package cdpinput

import (
	"math"
	"testing"

	"github.com/23Step/23step-client/cli/internal/capture"
)

func TestElementRectUsesClickOrigin(t *testing.T) {
	// Window at screen (100, 80) with 87px of browser chrome, dpr 1.
	// The element is CSS (200, 300, 400, 40) inside the viewport.
	// A click at the element's centre must land on the centre of the box
	// once both are mapped onto a 1920x1200 screen image.
	const (
		originX = 100.0
		originY = 80.0 + 87.0
		dpr     = 1.0
		left    = 200.0
		top     = 300.0
		width   = 400.0
		height  = 40.0
		imgW    = 1920
		imgH    = 1200
	)
	box := capture.CSSBox{
		Left: left, Top: top, Width: width, Height: height,
		OriginX: originX, OriginY: originY, DPR: dpr,
	}
	rect, ok := PlaceElementRect(box, true, 0, 0, 0, 0, 0, 0, imgW, imgH)
	if !ok {
		t.Fatal("rect dropped")
	}
	clickX := int(math.Round((originX + left + width/2) * dpr))
	clickY := int(math.Round((originY + top + height/2) * dpr))
	boxCX := int(math.Round((rect.X + rect.W/2) * imgW))
	boxCY := int(math.Round((rect.Y + rect.H/2) * imgH))
	if boxCX != clickX || boxCY != clickY {
		t.Fatalf("box centre (%d,%d) != click (%d,%d) rect=%+v", boxCX, boxCY, clickX, clickY, rect)
	}

	// Viewport-normalized (200/1000, 300/700) is not the screen position.
	viewX := left / 1000
	if math.Abs(rect.X-viewX) < 0.01 {
		t.Fatalf("rect stayed in viewport space: %+v", rect)
	}

	// A monitor that is not at the root origin shifts the box with the click.
	rect2, ok := PlaceElementRect(box, true, 0, -1200, 0, -1200, 0, 0, imgW, imgH)
	if !ok {
		t.Fatal("shifted rect dropped")
	}
	if math.Abs(rect2.X-rect.X) > 0.0001 || math.Abs(rect2.Y-rect.Y) > 0.0001 {
		t.Fatalf("primary and monitor offsets should cancel, got %+v vs %+v", rect2, rect)
	}

	const insetX, insetY = 10, 8
	inset, ok := PlaceElementRect(box, true, 0, 0, 0, 0, insetX, insetY, imgW, imgH)
	if !ok {
		t.Fatal("inset rect dropped")
	}
	if math.Abs(inset.X-(rect.X-float64(insetX)/imgW)) > 0.002 || math.Abs(inset.Y-(rect.Y-float64(insetY)/imgH)) > 0.002 {
		t.Fatalf("inset did not shift the box: base=%+v inset=%+v", rect, inset)
	}
}
