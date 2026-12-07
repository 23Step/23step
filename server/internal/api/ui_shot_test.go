package api

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestAppUIScreenshots(t *testing.T) {
	t.Parallel()
	requireChrome(t)
	dir := t.TempDir()
	srv, err := New(Config{Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: dir, OwnerEmail: testOwner, Team: testMember, GoogleClient: "test-client.apps.googleusercontent.com"})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	owner, err := srv.accounts.PrincipalForEmail(context.Background(), testOwner)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := srv.accounts.CreateKey(context.Background(), owner, "daemon", []string{tenant.ScopeRead, tenant.ScopeWrite}); err != nil {
		t.Fatal(err)
	}

	run := createRun(t, ts, 1280, 720, 1)
	up := postFrame(t, ts, run.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: "2026-06-01T00:00:00Z",
		X: 40, Y: 30, WindowTitle: "Billing", App: "Google Chrome", URL: "http://127.0.0.1/billing",
	}, false)
	putPNG(t, up.UploadURL, colorPNG(t))
	caller, err := srv.accounts.ResolveKey(context.Background(), testToken)
	if err != nil {
		t.Fatal(err)
	}
	exitCode := 1
	duration := 840
	if _, err := srv.accounts.RecordCommand(context.Background(), caller, tenant.CommandInput{
		RunID: run.RunID, Command: "npm test", Cwd: "/src/app", Shell: "bash",
		ExitCode: &exitCode, StartedAt: "2026-06-01T00:00:03Z", DurationMS: &duration,
	}); err != nil {
		t.Fatal(err)
	}
	shareRes := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/share", "{}")
	var share contract.ShareResponse
	if err := json.NewDecoder(shareRes.Body).Decode(&share); err != nil {
		t.Fatal(err)
	}
	shareRes.Body.Close()

	port, _, logBuf := launchChrome(t)

	shot := func(name, url string, mobile bool, email, js string) {
		t.Helper()
		ws := waitPage(t, port, logBuf)
		if email != "" {
			cdpCall(t, ws, "Network.setCookie", map[string]any{
				"name": sessionCookie, "value": stepCookie(email).Value, "url": ts.URL,
			})
		} else {
			cdpCall(t, ws, "Network.deleteCookies", map[string]any{"name": sessionCookie, "url": ts.URL})
		}
		if mobile {
			setChromeWindow(t, port, ws, 390, 844)
			cdpCall(t, ws, "Emulation.setDeviceMetricsOverride", map[string]any{
				"width": 390, "height": 844, "deviceScaleFactor": 1, "mobile": true,
				"screenWidth": 390, "screenHeight": 844,
			})
		} else {
			cdpCall(t, ws, "Emulation.clearDeviceMetricsOverride", map[string]any{})
			setChromeWindow(t, port, ws, 1280, 900)
		}
		cdpCall(t, ws, "Page.navigate", map[string]any{"url": url})
		time.Sleep(450 * time.Millisecond)
		ws = waitPage(t, port, logBuf)
		if js != "" {
			if strings.Contains(js, "__step") {
				waitJS(t, ws, `!!window.__step`)
			}
			evalJS(t, ws, js)
			time.Sleep(500 * time.Millisecond)
		}
		saveShot(t, ws, name)
	}

	prefix := "after-"
	shot(prefix+"app-signed-out-desktop.png", ts.URL+"/app", false, "", "")
	shot(prefix+"app-signed-out-mobile.png", ts.URL+"/app", true, "", "")
	shot(prefix+"app-signed-in-desktop.png", ts.URL+"/app/account", false, testOwner, "")
	shot(prefix+"app-signed-in-mobile.png", ts.URL+"/app/account", true, testOwner, "")
	shot(prefix+"viewer-desktop.png", ts.URL+"/s/"+share.ShareID, false, testOwner, `window.__step.show(1)`)
	shot(prefix+"viewer-mobile.png", ts.URL+"/s/"+share.ShareID, true, testOwner, `window.__step.show(1)`)
	shot(prefix+"steps-desktop.png", ts.URL+"/app/steps", false, testOwner, "")
	shot(prefix+"steps-mobile.png", ts.URL+"/app/steps", true, testOwner, "")
	shot(prefix+"steps-delete-desktop.png", ts.URL+"/app/steps", false, testOwner, `var f=document.querySelector(".del-one"); if(f) f.submit();`)
	shot(prefix+"steps-preview-desktop.png", ts.URL+"/app/steps", false, testOwner, `var g=document.querySelector(".sheet-card"); if(g) g.scrollIntoView();`)
	shot(prefix+"gate-desktop.png", ts.URL+"/s/"+share.ShareID, false, testMember, "")
	shot(prefix+"gate-mobile.png", ts.URL+"/s/"+share.ShareID, true, testMember, "")
}

func colorPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 320, 200))
	for y := 0; y < 200; y++ {
		for x := 0; x < 320; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: uint8(40 + x/3), G: uint8(90 + y/4), B: 120, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
