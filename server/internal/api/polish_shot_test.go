package api

import (
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestViewerPolishShots(t *testing.T) {
	t.Parallel()
	requireChrome(t)
	prefix := os.Getenv("STEP23_SHOT_PREFIX")
	if prefix == "" {
		prefix = "after"
	}
	dir := t.TempDir()
	srv, err := New(Config{Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: dir, OwnerEmail: testOwner, Team: testMember})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })
	ctx := context.Background()
	owner, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.SetPlan(ctx, owner.OrgID, "pro", "active", "", ""); err != nil {
		t.Fatal(err)
	}
	run := createRun(t, ts, 1280, 720, 1)
	for i, title := range []string{"Inbox", "Draft", "Sent"} {
		up := postFrame(t, ts, run.RunID, contract.Frame{
			Seq: i + 1, Trigger: contract.TriggerClick, Ts: "2026-11-01T00:00:0" + strconv.Itoa(i) + "Z",
			X: 40 + i*10, Y: 30, WindowTitle: title, App: "Mail", URL: "https://mail.example/box",
		}, false)
		putPNG(t, up.UploadURL, filmPNG(t, i))
	}
	exitCode := 0
	duration := 120
	if _, err := srv.accounts.RecordCommand(ctx, owner, tenant.CommandInput{
		RunID: run.RunID, Command: "git status", Cwd: "/src", Shell: "bash",
		ExitCode: &exitCode, StartedAt: "2026-11-01T00:00:04Z", DurationMS: &duration,
	}); err != nil {
		t.Fatal(err)
	}
	shareRes := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/share", "{}")
	var share contract.ShareResponse
	if err := json.NewDecoder(shareRes.Body).Decode(&share); err != nil {
		t.Fatal(err)
	}
	shareRes.Body.Close()
	note := putAnnotation(t, ts.URL+"/s/"+share.ShareID+"/frames/1/annotations", `{"seq":1,"comment":"The agent opened the inbox and waited for the list to settle.","strokes":[],"notes":[],"version":0}`, "0")
	if note.StatusCode != http.StatusOK {
		t.Fatalf("note %d %s", note.StatusCode, readBody(t, note))
	}
	note.Body.Close()

	openComment := `window.__step.show(0); document.querySelector('[data-tool=select]').click(); var ink=document.getElementById('ink'); var r=ink.getBoundingClientRect(); ink.dispatchEvent(new PointerEvent('pointerdown',{bubbles:true,clientX:r.left+r.width*0.42,clientY:r.top+r.height*0.55,pointerId:1,buttons:1,pointerType:'mouse'})); var box=document.getElementById('composer-text'); if(box){ box.value='Looks good'; box.focus(); }`
	// The app stays on the marketing dark theme even when the browser
	// prefers a light scheme. preferredColorScheme is still varied so a
	// regression that reintroduces a light palette fails this check.
	for _, scheme := range []struct{ name, setting, bg string }{
		{"dark", "0", "rgb(11, 15, 23)"},
		{"light", "1", "rgb(11, 15, 23)"},
	} {
		port, _, logBuf := launchChrome(t, "--blink-settings=preferredColorScheme="+scheme.setting)
		shot := func(name, url, js string) {
			t.Helper()
			ws := waitPage(t, port, logBuf)
			setChromeWindow(t, port, ws, 1280, 900)
			cdpCall(t, ws, "Network.setCookie", map[string]any{
				"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
			})
			cdpCall(t, ws, "Page.navigate", map[string]any{"url": url})
			time.Sleep(500 * time.Millisecond)
			ws = waitPage(t, port, logBuf)
			if bg := evalJS(t, ws, `getComputedStyle(document.body).backgroundColor`); bg != scheme.bg {
				t.Fatalf("%s background %s, want %s", scheme.name, bg, scheme.bg)
			}
			if strings.Contains(url, "/s/") {
				waitJS(t, ws, `!!window.__step`)
			}
			if js != "" {
				evalJS(t, ws, js)
				time.Sleep(250 * time.Millisecond)
			}
			if strings.Contains(name, "comment") {
				waitJS(t, ws, `!!document.getElementById('composer') && document.getElementById('composer').hidden === false && document.getElementById('composer-text').value === 'Looks good' && !!document.getElementById('draft-pin')`)
			}
			saveShot(t, ws, prefix+"-"+name+".png")
		}
		shot("list-"+scheme.name, ts.URL+"/app/steps", "")
		shot("viewer-"+scheme.name, ts.URL+"/s/"+share.ShareID, `window.__step.show(0)`)
		shot("comment-"+scheme.name, ts.URL+"/s/"+share.ShareID, openComment)
	}
}

func filmPNG(t *testing.T, n int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 640, 400))
	base := []color.NRGBA{{R: 32, G: 64, B: 120, A: 255}, {R: 20, G: 90, B: 70, A: 255}, {R: 120, G: 48, B: 32, A: 255}}[n%3]
	for y := 0; y < 400; y++ {
		for x := 0; x < 640; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: base.R + uint8(x/10), G: base.G + uint8(y/12), B: base.B, A: 255})
		}
	}
	var buf bytesBuffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}

type bytesBuffer struct{ b []byte }

func (b *bytesBuffer) Write(p []byte) (int, error) {
	b.b = append(b.b, p...)
	return len(p), nil
}
func (b *bytesBuffer) Bytes() []byte { return b.b }
