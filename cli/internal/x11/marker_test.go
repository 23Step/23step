package x11

import "testing"

func TestMarkerOnAMonitorAboveAndLeft(t *testing.T) {
	primary := Monitor{Name: "eDP", Index: 0, X: 0, Y: 0, W: 1920, H: 1200, Primary: true}
	above := Monitor{Name: "HDMI", Index: 1, X: -400, Y: -1200, W: 1920, H: 1200}
	mons := []Monitor{primary, above}
	root := Monitor{Name: "root", W: 1920, H: 1200}

	// Chrome reports this click relative to the primary output. The window
	// is on the monitor above, 504px down from that monitor's top.
	screenX, screenY := 44, -696
	px, py, ok := PrimaryOrigin(mons)
	if !ok || px != 0 || py != 0 {
		t.Fatalf("primary origin %d,%d ok=%v", px, py, ok)
	}
	rootX, rootY := RootFromScreen(screenX, screenY, px, py)
	got := monitorContaining(mons, rootX, rootY, root)
	if got.Name != "HDMI" {
		t.Fatalf("monitor %+v", got)
	}
	x, y, inside := MarkerOnMonitor(rootX, rootY, got)
	if !inside || x != 444 || y != 504 {
		t.Fatalf("marker %d,%d inside=%v", x, y, inside)
	}
	sx, sy := drawableShift(mons)
	if sx != -400 || sy != -1200 {
		t.Fatalf("drawable shift %d,%d", sx, sy)
	}

	// The same click after the server shifts the framebuffer so the upper
	// monitor is at y=0 and the primary is lower. Chrome is still
	// primary-relative, so the point has to be translated before it matches.
	shifted := []Monitor{
		{Name: "HDMI", Index: 1, X: 0, Y: 0, W: 1920, H: 1200},
		{Name: "eDP", Index: 0, X: 400, Y: 1200, W: 1920, H: 1200, Primary: true},
	}
	px, py, ok = PrimaryOrigin(shifted)
	if !ok || py != 1200 {
		t.Fatalf("shifted primary %d,%d", px, py)
	}
	rootX, rootY = RootFromScreen(screenX, screenY, px, py)
	got = monitorContaining(shifted, rootX, rootY, root)
	if got.Name != "HDMI" {
		t.Fatalf("shifted monitor %+v root %d,%d", got, rootX, rootY)
	}
	x, y, inside = MarkerOnMonitor(rootX, rootY, got)
	if !inside || x != 444 || y != 504 {
		t.Fatalf("shifted marker %d,%d inside=%v", x, y, inside)
	}
}

func TestClampMarkerStaysOnTheFrame(t *testing.T) {
	x, y, off := ClampMarker(44, -696, 1920, 1200)
	if !off || x != 44 || y != 0 {
		t.Fatalf("clamped %d,%d off=%v", x, y, off)
	}
	x, y, off = ClampMarker(2000, 10, 1920, 1200)
	if !off || x != 1919 || y != 10 {
		t.Fatalf("right edge %d,%d off=%v", x, y, off)
	}
	_, _, off = ClampMarker(10, 10, 1920, 1200)
	if off {
		t.Fatal("in-range point was flagged")
	}
}
