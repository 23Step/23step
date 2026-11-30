package x11

import (
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/randr"
	"github.com/jezek/xgb/xinerama"
	"github.com/jezek/xgb/xproto"
)

// Display is the control connection: screenshots, pointer, window metadata,
// and the keyboard map. Input observation uses a second connection so the
// RECORD stream does not share a socket with GetImage.
type Display struct {
	mu      sync.Mutex
	conn    *xgb.Conn
	name    string
	root    xproto.Window
	width   int
	height  int
	depth   byte
	bpp     int
	scanPad int
	lsb     bool
	red     uint32
	green   uint32
	blue    uint32

	minKey  byte
	symsPer int
	keysyms []uint32

	atomActive  xproto.Atom
	atomNetName xproto.Atom
	atomWMName  xproto.Atom
	atomClass   xproto.Atom
	atomPID     xproto.Atom

	randrOn       bool
	xineramaOn    bool
	monitors      []Monitor
	monitorsAt    time.Time
	monitorsStale bool
}

// Open connects to display (or $DISPLAY when display is empty).
func Open(display string) (*Display, error) {
	if display == "" {
		display = os.Getenv("DISPLAY")
	}
	if display == "" {
		return nil, fmt.Errorf("DISPLAY is not set")
	}
	// xgb logs a harmless fallback when Xvfb has an empty authority file.
	xgb.Logger.SetOutput(nopWriter{})

	conn, err := xgb.NewConnDisplay(display)
	if err != nil {
		return nil, err
	}
	d := &Display{conn: conn, name: display}
	if err := d.init(); err != nil {
		conn.Close()
		return nil, err
	}
	return d, nil
}

type nopWriter struct{}

func (nopWriter) Write(p []byte) (int, error) { return len(p), nil }

// Close closes the control connection.
func (d *Display) Close() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.conn != nil {
		// xgb.Conn.Close round-trips before it drops the socket and can sit
		// there after the run has already finalized. Close the net.Conn directly.
		forceClose(d.conn)
		d.conn = nil
	}
}

// Size is the screen size in pixels, which is the coordinate space sent to POST /runs.
func (d *Display) Size() (int, int) { return d.width, d.height }

func (d *Display) init() error {
	setup := xproto.Setup(d.conn)
	if d.conn.DefaultScreen >= len(setup.Roots) {
		return fmt.Errorf("x11: default screen %d missing", d.conn.DefaultScreen)
	}
	screen := setup.Roots[d.conn.DefaultScreen]
	d.root = screen.Root
	d.width = int(screen.WidthInPixels)
	d.height = int(screen.HeightInPixels)
	d.depth = screen.RootDepth
	d.bpp = 32
	d.scanPad = 32
	for _, f := range setup.PixmapFormats {
		if f.Depth == screen.RootDepth {
			d.bpp = int(f.BitsPerPixel)
			d.scanPad = int(f.ScanlinePad)
			break
		}
	}
	if d.scanPad < 8 {
		d.scanPad = 32
	}
	d.lsb = setup.ImageByteOrder == xproto.ImageOrderLSBFirst
	d.red, d.green, d.blue = 0x00ff0000, 0x0000ff00, 0x000000ff
	for _, depth := range screen.AllowedDepths {
		if depth.Depth != screen.RootDepth {
			continue
		}
		for _, vis := range depth.Visuals {
			if vis.VisualId == screen.RootVisual && (vis.RedMask|vis.GreenMask|vis.BlueMask) != 0 {
				d.red, d.green, d.blue = vis.RedMask, vis.GreenMask, vis.BlueMask
			}
		}
	}
	if d.width < 1 || d.height < 1 {
		return fmt.Errorf("x11: empty screen")
	}
	if err := d.loadKeymap(setup.MinKeycode, setup.MaxKeycode); err != nil {
		return err
	}
	d.atomActive, _ = d.intern("_NET_ACTIVE_WINDOW")
	d.atomNetName, _ = d.intern("_NET_WM_NAME")
	d.atomWMName, _ = d.intern("WM_NAME")
	d.atomClass, _ = d.intern("WM_CLASS")
	d.atomPID, _ = d.intern("_NET_WM_PID")
	d.setupMonitors()
	return nil
}

func (d *Display) setupMonitors() {
	if err := randr.Init(d.conn); err == nil {
		d.randrOn = true
		// A failed select still leaves GetMonitors usable. The cache also refreshes on a timer.
		_ = randr.SelectInputChecked(d.conn, d.root, randr.NotifyMaskScreenChange).Check()
	}
	if err := xinerama.Init(d.conn); err == nil {
		d.xineramaOn = true
	}
}

func (d *Display) loadKeymap(min, max xproto.Keycode) error {
	count := byte(max - min + 1)
	rep, err := xproto.GetKeyboardMapping(d.conn, min, count).Reply()
	if err != nil {
		return fmt.Errorf("x11: keymap: %w", err)
	}
	d.minKey = byte(min)
	d.symsPer = int(rep.KeysymsPerKeycode)
	d.keysyms = make([]uint32, len(rep.Keysyms))
	for i, s := range rep.Keysyms {
		d.keysyms[i] = uint32(s)
	}
	return nil
}

// KeyCategory resolves a keycode through the map captured at startup.
// The keycode and keysym are not returned.
func (d *Display) KeyCategory(keycode byte) string {
	if d.symsPer <= 0 || keycode < d.minKey {
		return Category(0)
	}
	idx := int(keycode-d.minKey) * d.symsPer
	if idx < 0 || idx >= len(d.keysyms) {
		return Category(0)
	}
	return Category(d.keysyms[idx])
}

func (d *Display) intern(name string) (xproto.Atom, error) {
	rep, err := xproto.InternAtom(d.conn, true, uint16(len(name)), name).Reply()
	if err != nil {
		return 0, err
	}
	return rep.Atom, nil
}
