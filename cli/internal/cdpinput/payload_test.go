package cdpinput

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/23Step/23step-client/cli/internal/capture"
	"github.com/23Step/23step-client/cli/internal/contract"
	"github.com/23Step/23step-client/cli/internal/urlprobe"
)

func TestPayloadDropsSecretsAndKeys(t *testing.T) {
	ev, ok := parsePayload(`{"kind":"key","x":10,"y":20,"vx":120,"vy":60,"vw":1000,"vh":700,"focus":true,"keyCategory":"letter","key":"a","value":"s3cret-value","url":"https://user:pass@example.com/a","title":"Inbox","element":{"tag":"INPUT","type":"password","name":"s3cret-value"}}`)
	if !ok {
		t.Fatal("rejected")
	}
	if !ev.Focus {
		t.Fatal("focus flag dropped")
	}
	if ev.VX != 120 || ev.VY != 60 || ev.VW != 1000 || ev.VH != 700 {
		t.Fatalf("viewport %+v", ev)
	}
	if ev.KeyCategory != contract.KeyLetter || ev.Element == nil || ev.Element.Type != "password" {
		t.Fatalf("event %+v element %+v", ev, ev.Element)
	}
	if strings.Contains(ev.URL, "user:pass") || strings.Contains(ev.URL, "s3cret") {
		t.Fatalf("secret leaked into %q", ev.URL)
	}
	frame := contract.Frame{Seq: 1, Trigger: contract.TriggerKey, Ts: "2026-01-01T00:00:00Z", KeyCategory: ev.KeyCategory, Element: ev.Element, URL: ev.URL}
	frame, err := contract.ValidateFrame(frame)
	if err != nil {
		t.Fatal(err)
	}
	if frame.Element.Name != "" || frame.Element.Tag != "input" {
		t.Fatalf("stored %+v", frame.Element)
	}
}

func TestPageScriptMarksTheFocusedElement(t *testing.T) {
	if !strings.Contains(pageScript, "document.activeElement") || !strings.Contains(pageScript, "getBoundingClientRect") || !strings.Contains(pageScript, "body.focus") {
		t.Fatal("keydown does not centre on the focused element")
	}
	if !strings.Contains(pageScript, "function screenOrigin") || !strings.Contains(pageScript, "body.box = box") {
		t.Fatal("element box does not use the click screen origin")
	}
}

func TestGateCollapsesXAndDOM(t *testing.T) {
	g := &capture.Gate{Window: 50 * time.Millisecond}
	now := time.Now()
	first := capture.Event{Kind: "click", At: now, X: 10, Y: 10}
	second := capture.Event{Kind: "click", At: now.Add(20 * time.Millisecond), X: 12, Y: 11}
	later := capture.Event{Kind: "click", At: now.Add(80 * time.Millisecond), X: 40, Y: 40}
	if !g.Allow(first) || g.Allow(second) || !g.Allow(later) {
		t.Fatal("dedupe window")
	}
}

func TestHeadlessListenerCapturesScreenshotAndScalesViewport(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 400, 200))
	img.SetNRGBA(100, 50, color.NRGBA{R: 12, G: 200, B: 40, A: 255})
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatal(err)
	}
	b64 := base64.StdEncoding.EncodeToString(pngBuf.Bytes())

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/json/version":
			ws := "ws" + strings.TrimPrefix(srv.URL, "http") + "/devtools/browser/mock"
			_ = json.NewEncoder(w).Encode(map[string]string{
				"Browser":              "HeadlessChrome/131.0.0.0",
				"webSocketDebuggerUrl": ws,
			})
		case "/json":
			_ = json.NewEncoder(w).Encode([]map[string]string{
				{"id": "t1", "type": "page", "url": "http://127.0.0.1/app", "title": "App"},
			})
		case "/devtools/browser/mock":
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close(websocket.StatusNormalClosure, "")
			for {
				_, data, err := conn.Read(r.Context())
				if err != nil {
					return
				}
				var req struct {
					ID        int            `json:"id"`
					SessionID string         `json:"sessionId"`
					Method    string         `json:"method"`
					Params    map[string]any `json:"params"`
				}
				if json.Unmarshal(data, &req) != nil {
					continue
				}
				reply := func(res any) {
					b, _ := json.Marshal(map[string]any{"id": req.ID, "result": res})
					_ = conn.Write(r.Context(), websocket.MessageText, b)
				}
				switch req.Method {
				case "Target.attachToTarget":
					reply(map[string]any{"sessionId": "s1"})
					ev, _ := json.Marshal(map[string]any{
						"method": "Target.attachedToTarget",
						"params": map[string]any{
							"sessionId": "s1",
							"targetInfo": map[string]any{
								"targetId": "t1", "type": "page",
								"url": "http://127.0.0.1/app", "title": "App",
							},
						},
					})
					_ = conn.Write(r.Context(), websocket.MessageText, ev)
				case "Runtime.evaluate":
					expr, _ := req.Params["expression"].(string)
					if strings.Contains(expr, "document.readyState") {
						reply(map[string]any{
							"result": map[string]any{
								"value": `{"ready":"complete","url":"http://127.0.0.1/app","title":"App"}`,
							},
						})
					} else {
						reply(map[string]any{})
					}
				case "Page.captureScreenshot":
					reply(map[string]any{"data": b64})
				default:
					reply(map[string]any{})
				}
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events := make(chan capture.Event, 4)
	ln := &Listener{Probe: &urlprobe.Probe{Override: srv.URL}}
	go ln.Run(ctx, func(ev capture.Event) {
		events <- ev
	})

	var nav capture.Event
	select {
	case nav = <-events:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for initial headless page timer event")
	}
	if !nav.Headless || nav.Kind != contract.TriggerTimer || nav.URL != "http://127.0.0.1/app" {
		t.Fatalf("nav event %+v", nav)
	}

	clickEv := capture.Event{
		Kind: contract.TriggerClick, SessionID: nav.SessionID, Headless: true,
		VX: 50, VY: 25, VW: 200, VH: 100,
	}
	shot, err := ln.Capture(ctx, clickEv)
	if err != nil {
		t.Fatal(err)
	}
	if shot.W != 400 || shot.H != 200 || shot.X != 100 || shot.Y != 50 {
		t.Fatalf("shot dims/coords got %dx%d @ %d,%d, want 400x200 @ 100,50", shot.W, shot.H, shot.X, shot.Y)
	}
	if shot.URL != "http://127.0.0.1/app" || shot.Title != "App" {
		t.Fatalf("shot meta url=%q title=%q", shot.URL, shot.Title)
	}
}
