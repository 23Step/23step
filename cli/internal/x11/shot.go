package x11

import (
	"bytes"
	"fmt"
	"image"
	"image/png"
	"math/bits"

	"github.com/jezek/xgb/xproto"
)

// Shot is one captured monitor. X and Y are the event point in that image,
// not in the root window. Mark is false for settle and other non-click
// shots: the focus centre is only used to choose a monitor, and must not
// be drawn as a click.
type Shot struct {
	PNG     []byte
	W       int
	H       int
	X       int
	Y       int
	Mark    bool
	// InsetX and InsetY are the pixels clipRect moved the grab relative to
	// the monitor origin. Element boxes subtract the same inset.
	InsetX  int
	InsetY  int
	Monitor Monitor
}

// Capture grabs the monitor under a click, or the monitor that holds the
// focused window's centre on any other trigger. The centre falls back to
// the pointer, then to the event point. GetImage reads only that rectangle.
func (d *Display) Capture(click bool, rootX, rootY int) (Shot, error) {
	return d.capture(click, false, rootX, rootY)
}

// CapturePointer grabs the monitor under the current pointer. An X key
// uses this so the marker stays on the pointer instead of the focused
// window's centre. rootX and rootY are the fallback.
func (d *Display) CapturePointer(rootX, rootY int) (Shot, error) {
	return d.capture(false, true, rootX, rootY)
}

func (d *Display) capture(click, pointer bool, rootX, rootY int) (Shot, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.conn == nil {
		return Shot{}, fmt.Errorf("x11: closed")
	}
	d.refreshMonitors()
	x, y := rootX, rootY
	if pointer {
		if px, py, ok := d.pointer(); ok {
			x, y = px, py
		}
	} else if !click {
		if fx, fy, ok := d.focusedCentre(); ok {
			x, y = fx, fy
		} else if px, py, ok := d.pointer(); ok {
			x, y = px, py
		}
	}
	mon := d.monitorAt(x, y)
	shiftX, shiftY := drawableShift(d.monitors)
	grabX, grabY := mon.X-shiftX, mon.Y-shiftY
	png, got, err := d.captureRect(grabX, grabY, mon.W, mon.H)
	if err != nil {
		return Shot{}, err
	}
	relX, relY, _ := MarkerOnMonitor(x, y, mon)
	// clipRect may inset the grab. Keep the marker on the pixel that was stored.
	relX -= got.x - grabX
	relY -= got.y - grabY
	mx, my, marked := ClickMarker(click, pointer, relX, relY)
	return Shot{
		PNG: png, W: got.w, H: got.h,
		X: mx, Y: my, Mark: marked,
		InsetX:  got.x - grabX,
		InsetY:  got.y - grabY,
		Monitor: mon,
	}, nil
}

// ClickMarker reports the point to store on a frame. Settle and timer shots
// pass click=false and pointer=false; they keep the monitor choice but do
// not emit a click or key marker.
func ClickMarker(click, pointer bool, x, y int) (int, int, bool) {
	if click || pointer {
		return x, y, true
	}
	return 0, 0, false
}

// Screenshot returns a PNG of the full default screen.
func (d *Display) Screenshot() ([]byte, int, int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.conn == nil {
		return nil, 0, 0, fmt.Errorf("x11: closed")
	}
	w, h := d.rootSize()
	png, got, err := d.captureRect(0, 0, w, h)
	if err != nil {
		return nil, 0, 0, err
	}
	return png, got.w, got.h, nil
}

type capturedRect struct {
	x, y, w, h int
}

func (d *Display) captureRect(x, y, w, h int) ([]byte, capturedRect, error) {
	got := d.clipRect(x, y, w, h)
	bppBytes := d.bpp / 8
	if bppBytes != 4 && bppBytes != 3 {
		return nil, capturedRect{}, fmt.Errorf("x11: unsupported bpp %d", d.bpp)
	}
	padBytes := d.scanPad / 8
	if padBytes < 1 {
		padBytes = 4
	}
	stride := got.w * bppBytes
	if rem := stride % padBytes; rem != 0 {
		stride += padBytes - rem
	}
	img := image.NewNRGBA(image.Rect(0, 0, got.w, got.h))
	strip := got.h
	const budget = 512 * 1024
	if stride > 0 && stride < budget {
		if n := budget / stride; n >= 1 && n < strip {
			strip = n
		}
	}
	for row0 := 0; row0 < got.h; {
		n := strip
		if row0+n > got.h {
			n = got.h - row0
		}
		rep, err := xproto.GetImage(d.conn, xproto.ImageFormatZPixmap, xproto.Drawable(d.root),
			int16(got.x), int16(got.y+row0), uint16(got.w), uint16(n), 0xffffffff).Reply()
		if err != nil {
			return nil, capturedRect{}, fmt.Errorf("x11: getimage y=%d: %w", got.y+row0, err)
		}
		for row := 0; row < n; row++ {
			src := row * stride
			if src+got.w*bppBytes > len(rep.Data) {
				return nil, capturedRect{}, fmt.Errorf("x11: short image row")
			}
			dst := img.Pix[(row0+row)*img.Stride:]
			for col := 0; col < got.w; col++ {
				pix := pixel(rep.Data[src+col*bppBytes:], bppBytes, d.lsb)
				o := col * 4
				dst[o] = chan8(pix, d.red)
				dst[o+1] = chan8(pix, d.green)
				dst[o+2] = chan8(pix, d.blue)
				dst[o+3] = 255
			}
		}
		row0 += n
	}
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&buf, img); err != nil {
		return nil, capturedRect{}, err
	}
	return buf.Bytes(), got, nil
}

func (d *Display) clipRect(x, y, w, h int) capturedRect {
	rw, rh := d.rootSize()
	if x < 0 {
		w += x
		x = 0
	}
	if y < 0 {
		h += y
		y = 0
	}
	if x >= rw {
		x = rw - 1
		w = 1
	}
	if y >= rh {
		y = rh - 1
		h = 1
	}
	if x+w > rw {
		w = rw - x
	}
	if y+h > rh {
		h = rh - y
	}
	if w < 1 {
		w = 1
	}
	if h < 1 {
		h = 1
	}
	return capturedRect{x: x, y: y, w: w, h: h}
}

func (d *Display) pointer() (int, int, bool) {
	if d.conn == nil {
		return 0, 0, false
	}
	rep, err := xproto.QueryPointer(d.conn, d.root).Reply()
	if err != nil || rep == nil {
		return 0, 0, false
	}
	return int(rep.RootX), int(rep.RootY), true
}

func (d *Display) focusedCentre() (int, int, bool) {
	win := d.activeWindow()
	if win <= 1 || win == d.root || d.conn == nil {
		return 0, 0, false
	}
	geo, err := xproto.GetGeometry(d.conn, xproto.Drawable(win)).Reply()
	if err != nil || geo == nil || geo.Width == 0 || geo.Height == 0 {
		return 0, 0, false
	}
	tr, err := xproto.TranslateCoordinates(d.conn, win, d.root, int16(geo.Width/2), int16(geo.Height/2)).Reply()
	if err != nil || tr == nil {
		return 0, 0, false
	}
	return int(tr.DstX), int(tr.DstY), true
}

// Pointer returns the current root-window pointer position.
func (d *Display) Pointer() (int, int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	rep, err := xproto.QueryPointer(d.conn, d.root).Reply()
	if err != nil {
		return 0, 0, err
	}
	return int(rep.RootX), int(rep.RootY), nil
}

func pixel(b []byte, bpp int, lsb bool) uint32 {
	if bpp == 4 {
		if lsb {
			return uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 | uint32(b[3])<<24
		}
		return uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
	}
	if lsb {
		return uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16
	}
	return uint32(b[0])<<16 | uint32(b[1])<<8 | uint32(b[2])
}

func chan8(v, mask uint32) uint8 {
	if mask == 0 {
		return 0
	}
	shift := bits.TrailingZeros32(mask)
	width := bits.OnesCount32(mask)
	val := (v & mask) >> uint(shift)
	if width >= 8 {
		return uint8(val >> uint(width-8))
	}
	return uint8(val << uint(8-width))
}
