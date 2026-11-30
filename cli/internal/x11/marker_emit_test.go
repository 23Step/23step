package x11

import "testing"

func TestSettleShotHasNoClickMarker(t *testing.T) {
	// A timer/settle capture uses the focused window centre only to pick a
	// monitor. That centre must not be stored as a click.
	x, y, marked := ClickMarker(false, false, 960, 600)
	if marked || x != 0 || y != 0 {
		t.Fatalf("settle marker = (%d,%d) marked=%v", x, y, marked)
	}
	if _, _, ok := ClickMarker(true, false, 12, 34); !ok {
		t.Fatal("click shot must keep its marker")
	}
	if _, _, ok := ClickMarker(false, true, 12, 34); !ok {
		t.Fatal("key shot must keep its pointer marker")
	}
}
