package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
)

func TestViewerLayoutScreenshots(t *testing.T) {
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
	for _, f := range []struct {
		seq     int
		trigger string
		x, y    int
		label   string
	}{
		{1, contract.TriggerClick, 560, 268, "Inbox row"},
		{2, contract.TriggerKey, 1200, 700, "Send mail"},
		{3, contract.TriggerTimer, 760, 520, "Clock"},
		{4, contract.TriggerClick, 400, 400, "Archive"},
	} {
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
	sizes := [][2]int{{1440, 900}, {1280, 800}, {768, 1024}, {390, 844}}
	for _, size := range sizes {
		width, height := size[0], size[1]
		setChromeWindow(t, port, ws, width, height)
		cdpCall(t, ws, "Emulation.setDeviceMetricsOverride", map[string]any{
			"width": width, "height": height, "deviceScaleFactor": 1, "mobile": width < 600,
		})
		cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + share.ShareID})
		time.Sleep(400 * time.Millisecond)
		ws = waitPage(t, port, logBuf)
		cdpCall(t, ws, "Emulation.setDeviceMetricsOverride", map[string]any{
			"width": width, "height": height, "deviceScaleFactor": 1, "mobile": width < 600,
		})
		waitJS(t, ws, `document.getElementById("play") && document.getElementById("play").textContent === "Live" && document.getElementById("play").disabled === false && window.__step && window.__step.index === 3 && window.__step.live === true && window.__step.playing === false && window.__step.view === "context" && !document.getElementById("contextview").hidden && document.querySelectorAll("#contextlist .ctx-card").length === 4`)
		checkNoOverlap := func(modeLabel, lowerSel string) {
			t.Helper()
			overlap := evalJS(t, ws, `JSON.stringify((function () {
      function box(sel) {
        var el = document.querySelector(sel);
        if (!el || el.hidden) return null;
        var r = el.getBoundingClientRect();
        if (r.width < 2 || r.height < 2) return null;
        return {l: r.left, t: r.top, r: r.right, b: r.bottom};
      }
      function area(a, b) {
        if (!a || !b) return 0;
        var w = Math.min(a.r, b.r) - Math.max(a.l, b.l);
        var h = Math.min(a.b, b.b) - Math.max(a.t, b.t);
        if (w <= 1 || h <= 1) return 0;
        return Math.round(w * h);
      }
      var names = ["#stage", ".tools", ".transport", `+strconv.Quote(lowerSel)+`, "aside.card"];
      var boxes = names.map(box);
      var hits = [];
      for (var i = 0; i < names.length; i++) {
        for (var j = i + 1; j < names.length; j++) {
          var n = area(boxes[i], boxes[j]);
          if (n) hits.push(names[i] + " " + names[j] + " " + n);
        }
      }
      return hits;
    })())`)
			var hits []string
			if err := json.Unmarshal([]byte(overlap), &hits); err != nil {
				t.Fatalf("viewport %dx%d (%s) overlap %s", width, height, modeLabel, overlap)
			}
			if len(hits) > 0 {
				t.Fatalf("viewport %dx%d (%s) panels overlap: %v", width, height, modeLabel, hits)
			}
		}
		checkNoOverlap("context", "#contextview")
		evalJS(t, ws, `document.getElementById("mode-text").click()`)
		waitJS(t, ws, `window.__step.view === "raw" && !document.getElementById("textview").hidden && document.querySelectorAll("#textlist .text-entry").length === 4`)
		checkNoOverlap("raw", "#textview")
		evalJS(t, ws, `document.getElementById("mode-preview").click()`)
		waitJS(t, ws, `window.__step.view === "preview" && !document.getElementById("previewview").hidden && document.querySelectorAll("#previewlist .pv-mode-card").length >= 2`)
		checkNoOverlap("preview", "#previewview")
		evalJS(t, ws, `document.getElementById("mode-context").click()`)
		waitJS(t, ws, `window.__step.view === "context" && !document.getElementById("contextview").hidden`)
		saveFull(t, ws, "viewer-"+strconv.Itoa(width)+"x"+strconv.Itoa(height)+".png")
	}
}
