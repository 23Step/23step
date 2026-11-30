package x11

import (
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"reflect"
	"time"
	"unsafe"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/record"
	"github.com/jezek/xgb/xproto"
)

// Event is a press observed through the RECORD extension.
// KeyCategory is a class such as "letter"; the key itself is discarded.
type Event struct {
	Kind        string
	Button      int
	KeyCategory string
	X           int
	Y           int
	When        time.Time
}

// Record listens for device button and key presses, including events injected
// with the XTEST extension (xdotool, agent computer-use).
//
// XRecord delivers an unbounded series of replies on a single EnableContext
// request. xgb stores one reply per cookie and then drops the cookie, so each
// reply is re-queued onto the connection's cookie channel before we parse it.
// That behavior was checked under Xvfb: xdotool clicks and keys showed up as
// RECORD device events with the injected root coordinates.
func (d *Display) Record(ctx context.Context, out chan<- Event) error {
	defer close(out)

	data, err := xgb.NewConnDisplay(d.name)
	if err != nil {
		return err
	}
	defer data.Close()
	go func() {
		<-ctx.Done()
		// xgb.Conn.Close tries a round trip before dropping the socket, which
		// never finishes while EnableContext owns the reply stream. Close the
		// net.Conn directly so Reply unblocks.
		forceClose(data)
	}()

	if err := record.Init(data); err != nil {
		return fmt.Errorf("xrecord init: %w", err)
	}
	d.mu.Lock()
	err = record.Init(d.conn)
	d.mu.Unlock()
	if err != nil {
		return fmt.Errorf("xrecord init: %w", err)
	}

	d.mu.Lock()
	ver, err := record.QueryVersion(d.conn, 1, 13).Reply()
	if err != nil {
		d.mu.Unlock()
		return fmt.Errorf("xrecord version: %w", err)
	}
	ctxID, err := record.NewContextId(d.conn)
	if err != nil {
		d.mu.Unlock()
		return err
	}
	rng := record.Range{
		DeviceEvents: record.Range8{First: xproto.KeyPress, Last: xproto.ButtonRelease},
	}
	err = record.CreateContextChecked(d.conn, ctxID, 0, 1, 1,
		[]record.ClientSpec{record.CsAllClients},
		[]record.Range{rng},
	).Check()
	d.mu.Unlock()
	if err != nil {
		return fmt.Errorf("xrecord create: %w", err)
	}
	// The context is dropped when the control connection closes. Disabling it
	// here would take the control-connection lock and can deadlock a screenshot
	// that is still in flight on the way out.
	_ = ver
	ck := record.EnableContext(data, ctxID)
	for {
		if ctx.Err() != nil {
			return nil
		}
		rep, err := ck.Reply()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("xrecord read: %w", err)
		}
		if err := requeueRecordCookie(data, ck.Cookie); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		// 4 is StartOfData, 5 is EndOfData. 0 is data from the server.
		if rep.Category == 5 {
			return nil
		}
		if rep.Category != 0 || len(rep.Data) < 32 {
			continue
		}
		for _, ev := range decodePresses(rep.Data, rep.ClientSwapped, d) {
			select {
			case <-ctx.Done():
				return nil
			case out <- ev:
			}
		}
	}
}

func decodePresses(data []byte, swapped bool, d *Display) []Event {
	var out []Event
	now := time.Now()
	for off := 0; off+32 <= len(data); off += 32 {
		ev := data[off : off+32]
		typ := ev[0] & 0x7f
		detail := ev[1]
		x := int(i16(ev, 20, swapped))
		y := int(i16(ev, 22, swapped))
		switch typ {
		case xproto.ButtonPress:
			out = append(out, Event{
				Kind:   "click",
				Button: int(detail),
				X:      x,
				Y:      y,
				When:   now,
			})
		case xproto.KeyPress:
			out = append(out, Event{
				Kind:        "key",
				KeyCategory: d.KeyCategory(detail),
				X:           x,
				Y:           y,
				When:        now,
			})
		}
	}
	return out
}

func i16(b []byte, off int, swapped bool) int16 {
	if swapped {
		var tmp [2]byte
		tmp[0], tmp[1] = b[off+1], b[off]
		return int16(binary.LittleEndian.Uint16(tmp[:]))
	}
	return int16(binary.LittleEndian.Uint16(b[off:]))
}

func forceClose(c *xgb.Conn) {
	defer func() { _ = recover() }()
	rv := reflect.ValueOf(c).Elem().FieldByName("conn")
	if !rv.IsValid() {
		c.Close()
		return
	}
	nc := reflect.NewAt(rv.Type(), unsafe.Pointer(rv.UnsafeAddr())).Elem().Interface().(net.Conn)
	_ = nc.Close()
}

// requeueRecordCookie puts the EnableContext cookie back so the next reply
// with the same sequence number is delivered. The channel is unexported; the
// field layout is pinned by the jezek/xgb dependency version.
func requeueRecordCookie(c *xgb.Conn, cookie *xgb.Cookie) (err error) {
	defer func() {
		if recover() != nil {
			err = fmt.Errorf("xrecord connection closed")
		}
	}()
	rv := reflect.ValueOf(c).Elem().FieldByName("cookieChan")
	if !rv.IsValid() {
		return fmt.Errorf("xgb cookie channel not found")
	}
	ch := reflect.NewAt(rv.Type(), unsafe.Pointer(rv.UnsafeAddr())).Elem()
	ch.Send(reflect.ValueOf(cookie))
	return nil
}
