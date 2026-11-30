package x11

import (
	"bytes"
	"fmt"
	"image/png"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
)

func TestMonitorContainingPrefersTheSmallerOutput(t *testing.T) {
	root := Monitor{Name: "root", W: 1280, H: 720}
	mons := []Monitor{
		{Name: "all", Index: 0, X: 0, Y: 0, W: 1280, H: 720},
		{Name: "right", Index: 1, X: 640, Y: 0, W: 640, H: 720},
	}
	if got := monitorContaining(mons, 700, 10, root); got.Name != "right" || got.Index != 1 {
		t.Fatalf("right click picked %+v", got)
	}
	if got := monitorContaining(mons, 10, 10, root); got.Name != "all" {
		t.Fatalf("left click picked %+v", got)
	}
	if got := monitorContaining(nil, 10, 10, root); got.Name != "root" {
		t.Fatalf("fallback picked %+v", got)
	}
}

func TestCaptureRightMonitor(t *testing.T) {
	if _, err := exec.LookPath("xrandr"); err != nil {
		t.Skip("xrandr is not installed")
	}
	display := startTwoMonitorDisplay(t)

	left := mapWindow(t, display, 0, 0, 640, 720, 0x000000ff)
	right := mapWindow(t, display, 640, 0, 640, 720, 0x0000ff00)
	defer left.Close()
	defer right.Close()

	d, err := Open(display)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	clickX, clickY := 660, 40
	shot, err := d.Capture(true, clickX, clickY)
	if err != nil {
		t.Fatal(err)
	}
	if shot.W >= 1280 || shot.W < 200 || shot.H < 200 {
		t.Fatalf("right click captured %dx%d, monitor %+v", shot.W, shot.H, shot.Monitor)
	}
	if shot.Monitor.X < 640 || shot.W != shot.Monitor.W || shot.H != shot.Monitor.H {
		t.Fatalf("monitor metadata %+v size %dx%d", shot.Monitor, shot.W, shot.H)
	}
	if shot.X != clickX-shot.Monitor.X || shot.Y != clickY-shot.Monitor.Y {
		t.Fatalf("marker (%d,%d) is not relative to monitor origin (%d,%d)", shot.X, shot.Y, shot.Monitor.X, shot.Monitor.Y)
	}
	if shot.Monitor.Name == "" {
		t.Fatal("monitor name is empty")
	}
	img, err := png.Decode(bytes.NewReader(shot.PNG))
	if err != nil {
		t.Fatal(err)
	}
	if img.Bounds().Dx() != shot.W || img.Bounds().Dy() != shot.H {
		t.Fatalf("png bounds %v", img.Bounds())
	}
	r, g, b, _ := img.At(shot.X, shot.Y).RGBA()
	if g>>8 < 200 || r>>8 > 40 || b>>8 > 40 {
		t.Fatalf("right monitor pixel at marker is r=%d g=%d b=%d, want green", r>>8, g>>8, b>>8)
	}

	leftShot, err := d.Capture(true, 20, 30)
	if err != nil {
		t.Fatal(err)
	}
	if leftShot.Monitor.X != 0 || leftShot.W >= 1280 {
		t.Fatalf("left click captured %+v %dx%d", leftShot.Monitor, leftShot.W, leftShot.H)
	}
	if leftShot.X != 20 || leftShot.Y != 30 {
		t.Fatalf("left marker (%d,%d)", leftShot.X, leftShot.Y)
	}
	limg, err := png.Decode(bytes.NewReader(leftShot.PNG))
	if err != nil {
		t.Fatal(err)
	}
	lr, lg, lb, _ := limg.At(leftShot.X, leftShot.Y).RGBA()
	if bChannel(lb) < 200 || bChannel(lr) > 40 || bChannel(lg) > 40 {
		t.Fatalf("left monitor pixel is r=%d g=%d b=%d, want blue", bChannel(lr), bChannel(lg), bChannel(lb))
	}

	_ = xproto.SetInputFocus(right.conn, xproto.InputFocusPointerRoot, right.win, xproto.TimeCurrentTime)
	_, _ = xproto.GetInputFocus(right.conn).Reply()
	keyed, err := d.Capture(false, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if keyed.Monitor.X < 640 || keyed.W >= 1280 {
		t.Fatalf("key capture used %+v %dx%d", keyed.Monitor, keyed.W, keyed.H)
	}
}

func bChannel(v uint32) uint32 { return v >> 8 }

func startTwoMonitorDisplay(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("Xvfb"); err == nil {
		if display, ok := tryXvfbSetMonitor(t); ok {
			t.Logf("using Xvfb %s after xrandr --setmonitor", display)
			return display
		}
		t.Log("Xvfb accepted --setmonitor but GetMonitors still returned one screen; using the dummy driver")
	}
	if _, err := exec.LookPath("Xorg"); err != nil {
		t.Fatal("need Xvfb with working --setmonitor, or Xorg with the dummy driver")
	}
	return startDummyMonitors(t)
}

// tryXvfbSetMonitor is the layout from the request. Xvfb 21.1 accepts the
// request and still publishes a single automatic monitor, so the caller
// falls back when fewer than two origins come back.
func tryXvfbSetMonitor(t *testing.T) (string, bool) {
	t.Helper()
	display, stop := startXvfb(t)
	runOnDisplay(t, display, "xrandr", "--setmonitor", "LEFT", "640/100x720/100+0+0", "none")
	runOnDisplay(t, display, "xrandr", "--setmonitor", "RIGHT", "640/100x720/100+640+0", "none")
	d, err := Open(display)
	if err != nil {
		stop()
		t.Logf("Xvfb %s closed before it could be used: %v", display, err)
		return "", false
	}
	mons := d.Monitors()
	d.Close()
	split := false
	for _, m := range mons {
		if m.X > 0 && m.W > 0 && m.W < 1280 {
			split = true
		}
	}
	if !split {
		stop()
		return "", false
	}
	t.Cleanup(stop)
	return display, true
}

func startDummyMonitors(t *testing.T) string {
	t.Helper()
	n := freeDisplay(t)
	display := fmt.Sprintf(":%d", n)
	dir := t.TempDir()
	conf := dir + "/xorg.conf"
	if err := os.WriteFile(conf, []byte(dummyTwoMonitorConf), 0o644); err != nil {
		t.Fatal(err)
	}
	logPath := dir + "/xorg.log"
	cmd := exec.Command("Xorg", display, "-config", conf, "-noreset", "-nolisten", "tcp", "-logfile", logPath)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	})
	waitForDisplay(t, n, logPath)
	runOnDisplay(t, display, "xrandr", "--newmode", "640x720_60", "40.00", "640", "672", "768", "800", "720", "721", "724", "746")
	runOnDisplay(t, display, "xrandr", "--addmode", "DUMMY1", "640x720_60")
	runOnDisplay(t, display, "xrandr", "--fb", "1280x720",
		"--output", "DUMMY0", "--mode", "640x720", "--pos", "0x0",
		"--output", "DUMMY1", "--mode", "640x720_60", "--pos", "640x0")
	return display
}

func displayBusy(n int) bool {
	lock := fmt.Sprintf("/tmp/.X%d-lock", n)
	sock := fmt.Sprintf("/tmp/.X11-unix/X%d", n)
	pidRaw, err := os.ReadFile(lock)
	if err == nil {
		pid := strings.TrimSpace(string(pidRaw))
		if pid != "" {
			if _, statErr := os.Stat("/proc/" + pid); statErr == nil {
				return true
			}
		}
		_ = os.Remove(lock)
		_ = os.Remove(sock)
		return false
	}
	if _, statErr := os.Stat(sock); statErr == nil {
		_ = os.Remove(sock)
	}
	return false
}

func startXvfb(t *testing.T) (string, func()) {
	t.Helper()
	for n := 80; n < 90; n++ {
		if displayBusy(n) {
			continue
		}
		display := fmt.Sprintf(":%d", n)
		cmd := exec.Command("Xvfb", display, "-screen", "0", "1280x720x24", "+extension", "RANDR")
		var errb bytes.Buffer
		cmd.Stderr = &errb
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		})
		stop := func() {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(fmt.Sprintf("/tmp/.X11-unix/X%d", n)); err == nil {
				probe, err := Open(display)
				if err == nil {
					probe.Close()
					return display, stop
				}
			}
			time.Sleep(30 * time.Millisecond)
		}
		stop()
		t.Fatalf("Xvfb %s did not start: %s", display, errb.String())
	}
	t.Fatal("no free X display")
	return "", func() {}
}

func freeDisplay(t *testing.T) int {
	t.Helper()
	for n := 80; n < 90; n++ {
		if displayBusy(n) {
			continue
		}
		return n
	}
	t.Fatal("no free X display")
	return 0
}

func waitForDisplay(t *testing.T, n int, logPath string) {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(fmt.Sprintf("/tmp/.X11-unix/X%d", n)); err == nil {
			return
		}
		time.Sleep(40 * time.Millisecond)
	}
	body, _ := os.ReadFile(logPath)
	t.Fatalf("X display :%d did not start\n%s", n, body)
}

const dummyTwoMonitorConf = `
Section "Device"
    Identifier "Dummy"
    Driver "dummy"
    VideoRam 256000
    Option "Monitor-DUMMY0" "Left"
    Option "Monitor-DUMMY1" "Right"
EndSection
Section "Monitor"
    Identifier "Left"
    HorizSync 5.0-1000.0
    VertRefresh 5.0-200.0
    Modeline "640x720" 40.00 640 672 768 800 720 721 724 746
EndSection
Section "Monitor"
    Identifier "Right"
    HorizSync 5.0-1000.0
    VertRefresh 5.0-200.0
    Option "RightOf" "Left"
EndSection
Section "Screen"
    Identifier "Screen"
    Device "Dummy"
    Monitor "Left"
    DefaultDepth 24
    SubSection "Display"
        Depth 24
        Modes "640x720"
    EndSubSection
EndSection
`

func runOnDisplay(t *testing.T, display string, name string, args ...string) {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Env = append(os.Environ(), "DISPLAY="+display)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v\n%s", name, args, err, out)
	}
}

type mappedWindow struct {
	conn *xgb.Conn
	win  xproto.Window
}

func (m mappedWindow) Close() { m.conn.Close() }

func mapWindow(t *testing.T, display string, x, y int, w, h uint16, pixel uint32) mappedWindow {
	t.Helper()
	conn, err := xgb.NewConnDisplay(display)
	if err != nil {
		t.Fatal(err)
	}
	screen := xproto.Setup(conn).DefaultScreen(conn)
	id, err := conn.NewId()
	if err != nil {
		conn.Close()
		t.Fatal(err)
	}
	win := xproto.Window(id)
	err = xproto.CreateWindowChecked(conn, screen.RootDepth, win, screen.Root,
		int16(x), int16(y), w, h, 0,
		xproto.WindowClassInputOutput, screen.RootVisual,
		xproto.CwBackPixel|xproto.CwOverrideRedirect, []uint32{pixel, 1}).Check()
	if err != nil {
		conn.Close()
		t.Fatal(err)
	}
	if err := xproto.MapWindowChecked(conn, win).Check(); err != nil {
		conn.Close()
		t.Fatal(err)
	}
	_, _ = xproto.GetInputFocus(conn).Reply()
	return mappedWindow{conn: conn, win: win}
}
