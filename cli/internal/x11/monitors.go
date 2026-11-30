package x11

import (
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jezek/xgb/randr"
	"github.com/jezek/xgb/xinerama"
	"github.com/jezek/xgb/xproto"
)

// Monitor is one output in root-window coordinates.
// X and Y are the rectangle's origin. W and H are its size, which is also
// the size of a screenshot taken of that rectangle.
type Monitor struct {
	Name    string
	Index   int
	X       int
	Y       int
	W       int
	H       int
	Primary bool
}

const monitorCacheTTL = 2 * time.Second

// PrimaryOrigin is the RandR position of the primary output.
func (d *Display) PrimaryOrigin() (int, int, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.refreshMonitors()
	return PrimaryOrigin(d.monitors)
}

// Monitors returns the cached output list, refreshing it first.
func (d *Display) Monitors() []Monitor {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.monitorsStale = true
	d.refreshMonitors()
	out := make([]Monitor, len(d.monitors))
	copy(out, d.monitors)
	return out
}

// refreshMonitors reloads the list after RRScreenChangeNotify or when the
// cache is older than monitorCacheTTL. The caller holds d.mu.
func (d *Display) refreshMonitors() {
	d.noteScreenChanges()
	if !d.monitorsStale && len(d.monitors) > 0 && time.Since(d.monitorsAt) < monitorCacheTTL {
		return
	}
	d.monitors = d.queryMonitors()
	d.monitorsAt = time.Now()
	d.monitorsStale = false
}

func (d *Display) noteScreenChanges() {
	if d.conn == nil {
		return
	}
	for {
		ev, xerr := d.conn.PollForEvent()
		if ev == nil && xerr == nil {
			return
		}
		if _, ok := ev.(randr.ScreenChangeNotifyEvent); ok {
			d.monitorsStale = true
		}
	}
}

func (d *Display) queryMonitors() []Monitor {
	if mons := d.randrMonitors(); len(mons) > 0 {
		return mons
	}
	if mons := d.xineramaMonitors(); len(mons) > 0 {
		return mons
	}
	w, h := d.rootSize()
	return []Monitor{{Name: "root", Index: 0, X: 0, Y: 0, W: w, H: h}}
}

func (d *Display) randrMonitors() []Monitor {
	if !d.randrOn || d.conn == nil {
		return nil
	}
	rep, err := randr.GetMonitors(d.conn, d.root, true).Reply()
	if err != nil || rep == nil || len(rep.Monitors) == 0 {
		return nil
	}
	out := make([]Monitor, 0, len(rep.Monitors))
	for i, m := range rep.Monitors {
		if m.Width == 0 || m.Height == 0 {
			continue
		}
		name := d.atomName(m.Name)
		if name == "" {
			name = "monitor-" + itoa(uint32(i))
		}
		out = append(out, Monitor{
			Name: name, Index: i,
			X: int(m.X), Y: int(m.Y), W: int(m.Width), H: int(m.Height),
			Primary: m.Primary,
		})
	}
	return out
}

func (d *Display) xineramaMonitors() []Monitor {
	if !d.xineramaOn || d.conn == nil {
		return nil
	}
	rep, err := xinerama.QueryScreens(d.conn).Reply()
	if err != nil || rep == nil || len(rep.ScreenInfo) < 2 {
		// One Xinerama screen is the whole root. Leave that to the root fallback
		// unless RandR already failed and this is the only geometry we have.
		if err != nil || rep == nil || len(rep.ScreenInfo) == 0 {
			return nil
		}
	}
	out := make([]Monitor, 0, len(rep.ScreenInfo))
	for i, s := range rep.ScreenInfo {
		if s.Width == 0 || s.Height == 0 {
			continue
		}
		out = append(out, Monitor{
			Name: "screen-" + itoa(uint32(i)), Index: i,
			X: int(s.XOrg), Y: int(s.YOrg), W: int(s.Width), H: int(s.Height),
		})
	}
	return out
}

func (d *Display) atomName(atom xproto.Atom) string {
	if atom == 0 || d.conn == nil {
		return ""
	}
	rep, err := xproto.GetAtomName(d.conn, atom).Reply()
	if err != nil || rep == nil {
		return ""
	}
	return cleanMonitorName(rep.Name)
}

func cleanMonitorName(s string) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) > 64 {
		s = string([]rune(s)[:64])
	}
	return s
}

func (d *Display) rootSize() (int, int) {
	if d.conn != nil {
		if geo, err := xproto.GetGeometry(d.conn, xproto.Drawable(d.root)).Reply(); err == nil && geo != nil && geo.Width > 0 && geo.Height > 0 {
			d.width = int(geo.Width)
			d.height = int(geo.Height)
		}
	}
	if d.width < 1 {
		d.width = 1
	}
	if d.height < 1 {
		d.height = 1
	}
	return d.width, d.height
}

// monitorAt picks the smallest monitor that contains the root point.
// A full-root monitor listed beside two halves must not swallow a click
// that also lands in a half. A point in none of them uses the whole root.
func (d *Display) monitorAt(x, y int) Monitor {
	rw, rh := d.rootSize()
	root := Monitor{Name: "root", Index: 0, X: 0, Y: 0, W: rw, H: rh}
	return monitorContaining(d.monitors, x, y, root)
}

func monitorContaining(mons []Monitor, x, y int, fallback Monitor) Monitor {
	found := false
	var best Monitor
	bestArea := 0
	for _, m := range mons {
		if m.W < 1 || m.H < 1 {
			continue
		}
		if x < m.X || y < m.Y || x >= m.X+m.W || y >= m.Y+m.H {
			continue
		}
		area := m.W * m.H
		if !found || area < bestArea {
			best = m
			bestArea = area
			found = true
		}
	}
	if !found {
		return fallback
	}
	return best
}

// PrimaryOrigin is the RandR position of the output Chrome treats as the
// screen origin. screenX and screenY are CSS pixels from that output.
func PrimaryOrigin(mons []Monitor) (int, int, bool) {
	for _, m := range mons {
		if m.Primary && m.W > 0 && m.H > 0 {
			return m.X, m.Y, true
		}
	}
	return 0, 0, false
}

// RootFromScreen maps a Chrome screen point, in device pixels relative to the
// primary output, into RandR root coordinates.
func RootFromScreen(screenX, screenY, primaryX, primaryY int) (int, int) {
	return screenX + primaryX, screenY + primaryY
}

// drawableShift moves a negative CRTC into the root pixmap. The pixmap's
// (0,0) is the top-left of the bounding box, so a monitor at y=-1200 is
// drawn at pixmap y=0 when that is the minimum CRTC.
func drawableShift(mons []Monitor) (int, int) {
	minX, minY := 0, 0
	for _, m := range mons {
		if m.W < 1 || m.H < 1 {
			continue
		}
		if m.X < minX {
			minX = m.X
		}
		if m.Y < minY {
			minY = m.Y
		}
	}
	return minX, minY
}

// MarkerOnMonitor returns the event point relative to the monitor's CRTC
// origin, and whether it lands inside that image.
func MarkerOnMonitor(rootX, rootY int, mon Monitor) (int, int, bool) {
	x := rootX - mon.X
	y := rootY - mon.Y
	inside := mon.W > 0 && mon.H > 0 && x >= 0 && y >= 0 && x < mon.W && y < mon.H
	return x, y, inside
}

// ClampMarker keeps a marker inside the captured image. off is true when the
// stored point was outside the frame.
func ClampMarker(x, y, w, h int) (int, int, bool) {
	if w < 1 {
		w = 1
	}
	if h < 1 {
		h = 1
	}
	off := x < 0 || y < 0 || x >= w || y >= h
	if x < 0 {
		x = 0
	}
	if y < 0 {
		y = 0
	}
	if x >= w {
		x = w - 1
	}
	if y >= h {
		y = h - 1
	}
	return x, y, off
}
