package x11

import (
	"os"
	"strings"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
)

// ActiveWindow returns the focused window title, an app label, and the
// _NET_WM_PID when the window publishes one. The label is the WM_CLASS class
// and, when the pid resolves, /proc/<pid>/comm.
func (d *Display) ActiveWindow() (title, app string, pid int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	win := d.activeWindow()
	if win <= 1 || win == d.root {
		return "", "", 0
	}
	title = d.windowTitle(win)
	class := d.windowClass(win)
	pid = d.windowPID(win)
	comm := ""
	if pid > 0 {
		if b, err := os.ReadFile("/proc/" + itoa(uint32(pid)) + "/comm"); err == nil {
			comm = strings.TrimSpace(string(b))
		}
	}
	switch {
	case class != "" && comm != "":
		app = class + "/" + comm
	case class != "":
		app = class
	default:
		app = comm
	}
	return title, app, pid
}

func (d *Display) activeWindow() xproto.Window {
	if b := d.property(d.root, d.atomActive); len(b) >= 4 {
		win := xproto.Window(xgb.Get32(b))
		if win > 1 && win != d.root {
			return win
		}
	}
	rep, err := xproto.GetInputFocus(d.conn).Reply()
	if err != nil {
		return 0
	}
	return rep.Focus
}

func (d *Display) windowTitle(win xproto.Window) string {
	if s := cstring(d.property(win, d.atomNetName)); s != "" {
		return s
	}
	return cstring(d.property(win, d.atomWMName))
}

func (d *Display) windowClass(win xproto.Window) string {
	raw := d.property(win, d.atomClass)
	if len(raw) == 0 {
		return ""
	}
	parts := strings.Split(string(raw), "\x00")
	var inst, class string
	if len(parts) > 0 {
		inst = strings.TrimSpace(parts[0])
	}
	if len(parts) > 1 {
		class = strings.TrimSpace(parts[1])
	}
	if class != "" {
		return class
	}
	return inst
}

func (d *Display) windowPID(win xproto.Window) int {
	b := d.property(win, d.atomPID)
	if len(b) < 4 {
		return 0
	}
	pid := xgb.Get32(b)
	if pid == 0 || pid > 1<<31-1 {
		return 0
	}
	return int(pid)
}

func (d *Display) property(win xproto.Window, atom xproto.Atom) []byte {
	if win == 0 || atom == 0 || d.conn == nil {
		return nil
	}
	rep, err := xproto.GetProperty(d.conn, false, win, atom, xproto.GetPropertyTypeAny, 0, 512).Reply()
	if err != nil || rep == nil {
		return nil
	}
	return rep.Value
}

func cstring(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	if i := indexByte(b, 0); i >= 0 {
		b = b[:i]
	}
	return strings.TrimSpace(string(b))
}

func indexByte(b []byte, c byte) int {
	for i, v := range b {
		if v == c {
			return i
		}
	}
	return -1
}

func itoa(n uint32) string {
	if n == 0 {
		return "0"
	}
	var buf [12]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
