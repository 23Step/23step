package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

// cdpSession keeps a single DevTools WebSocket open so Emulation.setDeviceMetricsOverride
// persists across navigation, JS evaluation, and screenshots (closing the socket resets emulation).
type cdpSession struct {
	t    *testing.T
	conn *websocket.Conn
	id   int
}

func dialCDP(t *testing.T, wsURL string) *cdpSession {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("dial cdp: %v", err)
	}
	conn.SetReadLimit(64 << 20)
	t.Cleanup(func() { _ = conn.Close(websocket.StatusNormalClosure, "") })
	return &cdpSession{t: t, conn: conn}
}

func (c *cdpSession) call(method string, params map[string]any) json.RawMessage {
	c.t.Helper()
	c.id++
	reqID := c.id
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	payload, _ := json.Marshal(map[string]any{"id": reqID, "method": method, "params": params})
	if err := c.conn.Write(ctx, websocket.MessageText, payload); err != nil {
		c.t.Fatalf("cdp write %s: %v", method, err)
	}
	for {
		_, data, err := c.conn.Read(ctx)
		if err != nil {
			c.t.Fatalf("cdp read %s: %v", method, err)
		}
		var msg struct {
			ID     int             `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(data, &msg) != nil || msg.ID != reqID {
			continue
		}
		if msg.Error != nil {
			c.t.Fatalf("cdp %s error: %s", method, msg.Error.Message)
		}
		return msg.Result
	}
}

func (c *cdpSession) eval(expr string) string {
	c.t.Helper()
	raw := c.call("Runtime.evaluate", map[string]any{
		"expression":    expr,
		"returnByValue": true,
		"awaitPromise":  true,
	})
	var res struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		ExceptionDetails json.RawMessage `json:"exceptionDetails"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		c.t.Fatalf("eval unmarshal: %v (%s)", err, raw)
	}
	if len(res.ExceptionDetails) > 0 && string(res.ExceptionDetails) != "null" {
		c.t.Fatalf("eval exception: %s", res.ExceptionDetails)
	}
	var s string
	if err := json.Unmarshal(res.Result.Value, &s); err == nil {
		return s
	}
	var b bool
	if err := json.Unmarshal(res.Result.Value, &b); err == nil {
		if b {
			return "true"
		}
		return "false"
	}
	return string(res.Result.Value)
}

func (c *cdpSession) waitJS(expr string) {
	c.t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	var last string
	for time.Now().Before(deadline) {
		last = c.eval(expr)
		if last == "true" {
			return
		}
		time.Sleep(80 * time.Millisecond)
	}
	c.t.Fatalf("timeout waiting for %s, last=%s", expr, last)
}

func (c *cdpSession) saveFull(name string) {
	c.t.Helper()
	raw := c.call("Page.captureScreenshot", map[string]any{
		"format":                "png",
		"captureBeyondViewport": true,
	})
	var shot struct {
		Data string `json:"data"`
	}
	if err := json.Unmarshal(raw, &shot); err != nil || shot.Data == "" {
		c.t.Fatalf("screenshot %s: %s", name, raw)
	}
	buf, err := base64.StdEncoding.DecodeString(shot.Data)
	if err != nil {
		c.t.Fatal(err)
	}
	if err := os.WriteFile(artifactPath(c.t, name), buf, 0o644); err != nil {
		c.t.Fatal(err)
	}
}

func TestSessionsMobileLayout(t *testing.T) {
	t.Parallel()
	requireChrome(t)
	dir := t.TempDir()
	srv, err := New(Config{
		Token:        testToken,
		MediaKey:     testMediaKey,
		Storage:      "local",
		LocalDir:     dir,
		OwnerEmail:   testOwner,
		Team:         testMember,
		GoogleClient: "test-client.apps.googleusercontent.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	ctx := context.Background()
	pOwner, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	for _, pid := range []string{
		tenant.PluginLastLook,
		tenant.PluginLore,
		tenant.PluginStride,
		tenant.PluginDebtRadar,
		tenant.PluginSchemaWatch,
		tenant.PluginTestForge,
	} {
		if _, err := srv.accounts.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
			OrgID:               pOwner.OrgID,
			PluginID:            pid,
			Status:              "active",
			Enabled:             true,
			TriggerMode:         tenant.TriggerModeOnDemand,
			IncludedMonthlyDocs: 100,
			SubscribedByEmail:   testOwner,
		}); err != nil {
			t.Fatalf("subscribe %s: %v", pid, err)
		}
	}

	// Session 1: Realistic multi-run session with long title, long session ID, distinct conversation ID,
	// long repo@branch (including unbroken segments), long workspace, long hostname, long run prompts,
	// subagent run, screenshot, and errors.
	const sessID1 = "antigravity-sess-2026-11-27-a3e72cd617fa40309d0c9ac2d2522b8c"
	const convID1 = "conv-a3e72cd6-17fa-4030-9d0c-9ac2d2522b8c"

	var fg1 contract.CreateRunResponse
	if err := decodeJSON(t, authed(t, ts, http.MethodPost, "/runs", fmt.Sprintf(`{
		"screen_w": 1440,
		"screen_h": 900,
		"scale": 1,
		"session_id": %q,
		"conversation_id": %q,
		"session_title": "Refactor responsive mobile layout across Sessions list, detail hero, and preview runs",
		"git_repo": "KonradJanica/23step.com-monorepo-web-platform",
		"git_branch": "feat/fix_sessions_mobile_layout_overflow_and_wrapping_2026",
		"workspace": "/Users/konradjanica/development/23step/23Step.com/web-app",
		"hostname": "konrad-macbook-pro-16-m4-max.local",
		"harness": "claude-code",
		"model": "claude-opus-4-6-20260901",
		"prompt": "Audit the sessions view on mobile devices and fix all horizontal overflow, squished controls, and awkward wrapping across cards and detail views"
	}`, sessID1, convID1)), &fg1); err != nil {
		t.Fatal(err)
	}
	up := postFrame(t, ts, fg1.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: "2026-11-27T22:00:00Z",
		X: 220, Y: 180, App: "Google Chrome", WindowTitle: "Sessions · 23step", URL: "https://23step.com/app/sessions",
	}, false)
	putPNG(t, up.UploadURL, gridLabeled(t, "Sessions Mobile", 220, 180))
	authed(t, ts, http.MethodPost, "/runs/"+fg1.RunID+"/commands", `{"command":"go test ./internal/api -run TestSessions","exit_code":0,"duration_ms":1420}`).Body.Close()
	authed(t, ts, http.MethodPost, "/runs/"+fg1.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	var sub1 contract.CreateRunResponse
	if err := decodeJSON(t, authed(t, ts, http.MethodPost, "/runs", fmt.Sprintf(`{
		"screen_w": 1440,
		"screen_h": 900,
		"scale": 1,
		"session_id": %q,
		"previous_step": %q,
		"is_background": true,
		"background_kind": "subagent",
		"agent_name": "browser",
		"agent_role": "Mobile Layout Verifier",
		"git_repo": "KonradJanica/23step.com-monorepo-web-platform",
		"git_branch": "feat/fix_sessions_mobile_layout_overflow_and_wrapping_2026",
		"hostname": "konrad-macbook-pro-16-m4-max.local",
		"harness": "claude-code",
		"model": "claude-sonnet-4-6",
		"prompt": "Verify mobile viewport screenshots at 360px and 390px width for every card, chip, dropdown, and run preview row"
	}`, sessID1, fg1.RunID)), &sub1); err != nil {
		t.Fatal(err)
	}
	authed(t, ts, http.MethodPost, "/runs/"+sub1.RunID+"/commands", `{"command":"chromium --headless=new --screenshot","exit_code":1,"duration_ms":2100}`).Body.Close()
	authed(t, ts, http.MethodPost, "/runs/"+sub1.RunID+"/finalize", `{"outcome":"error"}`).Body.Close()

	var fg2 contract.CreateRunResponse
	if err := decodeJSON(t, authed(t, ts, http.MethodPost, "/runs", fmt.Sprintf(`{
		"screen_w": 1440,
		"screen_h": 900,
		"scale": 1,
		"session_id": %q,
		"previous_step": %q,
		"hostname": "konrad-macbook-pro-16-m4-max.local",
		"harness": "claude-code",
		"model": "claude-opus-4-6-20260901",
		"prompt": "Follow-up turn with verylongunbrokenidentifier_https://example.com/extremely/long/path/without/spaces/to/test/wrapping_behavior in the title"
	}`, sessID1, fg1.RunID)), &fg2); err != nil {
		t.Fatal(err)
	}
	authed(t, ts, http.MethodPost, "/runs/"+fg2.RunID+"/commands", `{"command":"go test ./...","exit_code":0,"duration_ms":800}`).Body.Close()
	authed(t, ts, http.MethodPost, "/runs/"+fg2.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	// Session 2: Currently running session with a very long unbroken title segment
	var runLive contract.CreateRunResponse
	if err := decodeJSON(t, authed(t, ts, http.MethodPost, "/runs", `{
		"screen_w": 1440,
		"screen_h": 900,
		"scale": 1,
		"session_id": "sess-live-running-2026-11-27",
		"session_title": "Investigate Stripe webhook retries in production_cluster_eu_central_1_deployment_v20261127",
		"git_repo": "KonradJanica/23step.com",
		"git_branch": "main",
		"hostname": "prod-builder-01",
		"harness": "antigravity",
		"model": "gemini-3.5-pro",
		"prompt": "Inspect webhook delivery logs and patch idempotency keys"
	}`), &runLive); err != nil {
		t.Fatal(err)
	}

	_, wsURL, _ := launchChrome(t, "--force-device-scale-factor=1", "--remote-debugging-address=127.0.0.1", "--remote-debugging-port=0")
	cdp := dialCDP(t, wsURL)
	cdp.call("Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})

	type overflowOffender struct {
		Tag   string  `json:"tag"`
		Cls   string  `json:"cls"`
		Left  float64 `json:"left"`
		Right float64 `json:"right"`
		Width float64 `json:"width"`
		Text  string  `json:"text"`
	}
	type layoutReport struct {
		InnerWidth       int                `json:"innerWidth"`
		DocScrollWidth   int                `json:"docScrollWidth"`
		BodyScrollWidth  int                `json:"bodyScrollWidth"`
		OverflowPx       int                `json:"overflowPx"`
		TopbarHeight     float64            `json:"topbarHeight"`
		CardWidths       []float64          `json:"cardWidths"`
		MiniWidths       []float64          `json:"miniWidths"`
		StatusChipWidths []float64          `json:"statusChipWidths"`
		SplitShareGroups int                `json:"splitShareGroups"`
		ClippedStatuses  int                `json:"clippedStatuses"`
		Offenders        []overflowOffender `json:"offenders"`
	}

	auditPage := func(label, pagePath string, width, height int, saveName string, afterJS string) {
		t.Helper()
		mobile := width < 640
		cdp.call("Emulation.setDeviceMetricsOverride", map[string]any{
			"width":             width,
			"height":            height,
			"deviceScaleFactor": 1,
			"mobile":            mobile,
			"screenWidth":       width,
			"screenHeight":      height,
		})
		parsedPath, _ := url.Parse(pagePath)
		wantPathname := pagePath
		if parsedPath != nil && parsedPath.Path != "" {
			wantPathname = parsedPath.Path
		}
		cdp.call("Page.navigate", map[string]any{"url": ts.URL + pagePath})
		time.Sleep(350 * time.Millisecond)
		cdp.waitJS(`document.readyState === "complete" && location.pathname === ` + strconv.Quote(wantPathname) + ` && !!document.querySelector("main")`)
		if afterJS != "" {
			cdp.eval(afterJS)
			time.Sleep(150 * time.Millisecond)
		}
		time.Sleep(200 * time.Millisecond)

		raw := cdp.eval(`(function(){
			var targetW = ` + strconv.Itoa(width) + `;
			var vw = window.innerWidth;
			var docSW = document.documentElement.scrollWidth;
			var bodySW = document.body.scrollWidth;
			var topbar = document.querySelector("header.topbar");
			var cards = Array.from(document.querySelectorAll(".card")).map(function(el){
				return Math.round(el.getBoundingClientRect().width * 10) / 10;
			});
			var minis = Array.from(document.querySelectorAll(".session-runs-mini")).map(function(el){
				return Math.round(el.getBoundingClientRect().width * 10) / 10;
			});
			var statusChips = Array.from(document.querySelectorAll(".session-run-left > .chip-duration")).map(function(el){
				return Math.round(el.getBoundingClientRect().width * 10) / 10;
			});
			var clippedStatuses = 0;
			document.querySelectorAll(".session-run-left > .chip-duration").forEach(function(el){
				if (el.scrollWidth > el.clientWidth + 1) clippedStatuses++;
			});
			var splitShareGroups = 0;
			document.querySelectorAll(".session-run-right").forEach(function(el){
				var c = el.querySelector(".js-copy-url");
				var s = el.querySelector(".js-share-item");
				if (c && s) {
					var cr = c.getBoundingClientRect();
					var sr = s.getBoundingClientRect();
					if (Math.abs(cr.top - sr.top) > 2) splitShareGroups++;
				}
			});
			var offenders = [];
			var all = document.querySelectorAll("main *, header.topbar *, #step23-share-pop, #step23-share-pop *");
			for (var i = 0; i < all.length; i++) {
				var el = all[i];
				if (el.closest(".site-nav")) continue;
				if (el.closest(".seg")) continue;
				if (el.closest(".agent-dock")) continue;
				var st = getComputedStyle(el);
				if (st.display === "none" || st.visibility === "hidden") continue;
				var r = el.getBoundingClientRect();
				if (r.width < 1 || r.height < 1) continue;
				if (r.right > targetW + 1.5 || r.left < -1.5) {
					offenders.push({
						tag: el.tagName.toLowerCase(),
						cls: (typeof el.className === "string" ? el.className : "").slice(0, 60),
						left: Math.round(r.left * 10) / 10,
						right: Math.round(r.right * 10) / 10,
						width: Math.round(r.width * 10) / 10,
						text: (el.textContent || "").trim().replace(/\s+/g, " ").slice(0, 50)
					});
					if (offenders.length >= 25) break;
				}
			}
			return JSON.stringify({
				innerWidth: vw,
				docScrollWidth: docSW,
				bodyScrollWidth: bodySW,
				overflowPx: Math.max(docSW, bodySW, vw) - targetW,
				topbarHeight: topbar ? Math.round(topbar.getBoundingClientRect().height) : 0,
				cardWidths: cards,
				miniWidths: minis,
				statusChipWidths: statusChips,
				splitShareGroups: splitShareGroups,
				clippedStatuses: clippedStatuses,
				offenders: offenders
			});
		})()`)

		var rep layoutReport
		if err := json.Unmarshal([]byte(raw), &rep); err != nil {
			t.Fatalf("%s unmarshal failed: %v (%s)", label, err, raw)
		}
		if saveName != "" {
			cdp.saveFull(saveName)
		}
		t.Logf("%s (%dx%d): innerW=%d scrollW=%d/%d overflow=%dpx topbarH=%.0f cardW=%v miniW=%v statusChipW=%v offenders=%d",
			label, width, height, rep.InnerWidth, rep.DocScrollWidth, rep.BodyScrollWidth, rep.OverflowPx, rep.TopbarHeight, rep.CardWidths, rep.MiniWidths, rep.StatusChipWidths, len(rep.Offenders))
		for _, off := range rep.Offenders {
			t.Logf("  OVERFLOW: <%s class=%q> left=%.1f right=%.1f width=%.1f text=%q",
				off.Tag, off.Cls, off.Left, off.Right, off.Width, off.Text)
		}
		if rep.OverflowPx > 1 {
			t.Errorf("%s (%dx%d): horizontal overflow of %dpx (innerWidth=%d docScrollWidth=%d bodyScrollWidth=%d)",
				label, width, height, rep.OverflowPx, rep.InnerWidth, rep.DocScrollWidth, rep.BodyScrollWidth)
		}
		if len(rep.Offenders) > 0 {
			t.Errorf("%s (%dx%d): %d element(s) extend beyond viewport width %d", label, width, height, len(rep.Offenders), width)
		}
		if rep.ClippedStatuses > 0 {
			t.Errorf("%s (%dx%d): %d session run status chip(s) were clipped/truncated", label, width, height, rep.ClippedStatuses)
		}
		if rep.SplitShareGroups > 0 {
			t.Errorf("%s (%dx%d): %d session run Copy URL / Share button pair(s) split across lines", label, width, height, rep.SplitShareGroups)
		}
		if len(rep.CardWidths) > 1 && width < 640 {
			wantW := rep.CardWidths[0]
			for idx, cw := range rep.CardWidths[1:] {
				if cw > wantW+2 {
					t.Errorf("%s (%dx%d): card[%d] width %.1f exceeds toolbar card width %.1f", label, width, height, idx+1, cw, wantW)
				}
			}
		}
	}

	viewports := [][2]int{{360, 800}, {390, 844}, {1280, 900}}
	for _, vp := range viewports {
		w, h := vp[0], vp[1]
		tag := strconv.Itoa(w) + "x" + strconv.Itoa(h)
		auditPage("sessions-list", "/app/sessions", w, h, "sessions-list-"+tag+".png", "")
		auditPage("sessions-list-filtered", "/app/sessions?q=mobile&status=completed&harness=claude-code", w, h, "sessions-list-filtered-"+tag+".png", "")
		auditPage("session-detail", "/app/sessions/"+sessID1, w, h, "session-detail-"+tag+".png", "")
	}

	// Also verify Share popover and Filter guide on 360px mobile
	auditPage("sessions-share-pop", "/app/sessions", 360, 800, "sessions-share-pop-360x800.png", `var b = document.querySelector(".js-share-item"); if (b) b.click(); "ok"`)
	auditPage("sessions-guide-open", "/app/sessions", 360, 800, "sessions-guide-360x800.png", `var d = document.querySelector("details.steps-guide"); if (d) d.open = true; "ok"`)
}
