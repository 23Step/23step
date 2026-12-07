package api

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

func TestGridPreviewScreenshots(t *testing.T) {
	t.Parallel()
	requireChrome(t)
	dir := t.TempDir()
	srv, err := New(Config{Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: dir, OwnerEmail: testOwner})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })
	res := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1600,"screen_h":1000,"scale":1,"run_name":"Inbox","prompt":"Reply to the Gmail thread and keep the subject readable."}`)
	var created contract.CreateRunResponse
	if err := decodeJSON(t, res, &created); err != nil {
		t.Fatal(err)
	}
	frames := []struct {
		seq     int
		trigger string
		x, y    int
		label   string
	}{
		{1, contract.TriggerClick, 560, 268, "Inbox row"},
		{2, contract.TriggerKey, 1200, 700, "Send mail"},
		{3, contract.TriggerTimer, 760, 520, "Clock"},
		{4, contract.TriggerClick, 400, 400, "Archive"},
		{5, contract.TriggerClick, 900, 300, "Label"},
	}
	for _, f := range frames {
		up := postFrame(t, ts, created.RunID, contract.Frame{
			Seq: f.seq, Trigger: f.trigger, Ts: "2026-11-01T00:00:00Z",
			X: f.x, Y: f.y, WindowTitle: "Inbox", App: "Gmail",
		}, false)
		putPNG(t, up.UploadURL, gridLabeled(t, f.label, f.x, f.y))
	}
	shareRes := authed(t, ts, http.MethodPost, "/runs/"+created.RunID+"/share", "{}")
	var share contract.ShareResponse
	if err := decodeJSON(t, shareRes, &share); err != nil {
		t.Fatal(err)
	}

	port, ws, logBuf := launchChrome(t, append([]string{"--force-device-scale-factor=1"}, devToolsLoopbackArgs()...)...)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	for _, width := range []int{390, 1280} {
		height := 844
		if width > 600 {
			height = 900
		}
		setChromeWindow(t, port, ws, width, height)
		cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/steps"})
		time.Sleep(700 * time.Millisecond)
		ws = waitPage(t, port, logBuf)
		cdpCall(t, ws, "Emulation.setDeviceMetricsOverride", map[string]any{
			"width": width, "height": height, "deviceScaleFactor": 1, "mobile": width < 600,
		})
		waitJS(t, ws, `var img=document.querySelector(".sheet-card img"); img && img.complete && img.naturalWidth > 0`)
		count := evalJS(t, ws, `document.querySelector(".sheet-count") ? document.querySelector(".sheet-count").textContent : ""`)
		if count != "5 steps" {
			t.Fatalf("viewport %d count %q", width, count)
		}
		evalJS(t, ws, `var g=document.querySelector(".sheet-card"); if (g) g.scrollIntoView({block:"start"});`)
		time.Sleep(200 * time.Millisecond)
		saveShot(t, ws, "sheets-after-"+strconv.Itoa(width)+".png")
	}
	for _, width := range []int{390, 1280} {
		height := 844
		if width > 600 {
			height = 900
		}
		setChromeWindow(t, port, ws, width, height)
		cdpCall(t, ws, "Emulation.setDeviceMetricsOverride", map[string]any{
			"width": width, "height": height, "deviceScaleFactor": 1, "mobile": width < 600,
		})
		cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + share.ShareID + "?frame=2&view=context"})
		time.Sleep(700 * time.Millisecond)
		ws = waitPage(t, port, logBuf)
		cdpCall(t, ws, "Emulation.setDeviceMetricsOverride", map[string]any{
			"width": width, "height": height, "deviceScaleFactor": 1, "mobile": width < 600,
		})
		waitJS(t, ws, `window.__step && window.__step.view === "context" && window.__step.index === 1 && !document.getElementById("contextview").hidden && document.querySelectorAll("#contextlist .ctx-card").length === 5 && !!document.querySelector("#contextlist .ctx-card.is-active")`)
		hlKind := evalJS(t, ws, `(function(){ var a = document.querySelector("#contextlist .ctx-card.is-active"); return a ? (a.getAttribute("data-highlight-kind") + ":" + a.getAttribute("data-index")) : ""; })()`)
		if hlKind != "subimage:1" {
			t.Fatalf("context highlight %q", hlKind)
		}
		evalJS(t, ws, `document.getElementById("contextview").scrollIntoView({block:"start"})`)
		time.Sleep(300 * time.Millisecond)
		saveShot(t, ws, "sheets-after-player-"+strconv.Itoa(width)+".png")
	}
	evalJS(t, ws, `document.querySelectorAll("#contextlist .ctx-card")[3].click()`)
	time.Sleep(200 * time.Millisecond)
	if evalJS(t, ws, `String(window.__step.index)`) != "3" || evalJS(t, ws, `document.querySelector("#contextlist .ctx-card.is-active").getAttribute("data-index")`) != "3" {
		t.Fatal("tapping a context card did not jump player and highlight to that moment")
	}
}

func saveFull(t *testing.T, wsURL, name string) {
	t.Helper()
	raw := cdpResult(t, wsURL, "Page.captureScreenshot", map[string]any{
		"format": "png", "captureBeyondViewport": true,
	})
	var shot struct {
		Data string `json:"data"`
	}
	if err := json.Unmarshal(raw, &shot); err != nil || shot.Data == "" {
		t.Fatalf("screenshot %s: %s", name, raw)
	}
	buf, err := base64.StdEncoding.DecodeString(shot.Data)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(artifactPath(t, name), buf, 0o644); err != nil {
		t.Fatal(err)
	}
}

func gridLabeled(t *testing.T, label string, textX, textY int) []byte {
	t.Helper()
	const w, h = 1600, 1000
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: 243, G: 244, B: 246, A: 255})
		}
	}
	parsed, err := opentype.Parse(goregular.TTF)
	if err != nil {
		t.Fatal(err)
	}
	face, err := opentype.NewFace(parsed, &opentype.FaceOptions{Size: 28, DPI: 72, Hinting: font.HintingFull})
	if err != nil {
		t.Fatal(err)
	}
	d := font.Drawer{Dst: img, Src: image.NewUniform(color.NRGBA{R: 17, G: 24, B: 39, A: 255}), Face: face}
	if textX < 16 {
		textX = 16
	}
	if textY < 24 {
		textY = 24
	}
	d.Dot = fixed.P(textX, textY)
	d.DrawString(label)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
