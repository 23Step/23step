// Command fillwin maps a full-screen red window. Xvfb's root background is not
// visible to GetImage; a mapped child window is.
package main

import (
	"io"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
)

func main() {
	xgb.Logger = log.New(io.Discard, "", 0)
	conn, err := xgb.NewConn()
	if err != nil {
		log.Fatal(err)
	}
	defer conn.Close()
	screen := xproto.Setup(conn).DefaultScreen(conn)
	id, err := conn.NewId()
	if err != nil {
		log.Fatal(err)
	}
	win := xproto.Window(id)
	// 0x00ff0000 is red in the usual Xvfb TrueColor masks.
	_ = xproto.CreateWindow(conn, screen.RootDepth, win, screen.Root,
		0, 0, screen.WidthInPixels, screen.HeightInPixels, 0,
		xproto.WindowClassInputOutput, screen.RootVisual,
		xproto.CwBackPixel|xproto.CwOverrideRedirect, []uint32{0x00ff0000, 1})
	_ = xproto.MapWindow(conn, win)
	_, _ = xproto.GetInputFocus(conn).Reply()
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	<-sig
}
