package api

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/preview"
	"github.com/23Step/23step/server/internal/tenant"
	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
	"golang.org/x/image/webp"
)

func TestGridPreviewCaptionAndRendition(t *testing.T) {
	dir := t.TempDir()
	srv, err := New(Config{Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: dir, OwnerEmail: testOwner})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	res := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1600,"screen_h":1000,"scale":1,"prompt":"Open <script>alert(1)</script> the account settings\nsecond line\nthird line\nfourth line stays in the markup"}`)
	var created contract.CreateRunResponse
	if err := decodeJSON(t, res, &created); err != nil {
		t.Fatal(err)
	}
	up := postFrame(t, ts, created.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: "2026-11-01T00:00:00Z",
		X: 560, Y: 268, WindowTitle: "Settings", App: "Chrome",
	}, false)
	putPNG(t, up.UploadURL, gridUIFrame(t))
	shareRes := authed(t, ts, http.MethodPost, "/runs/"+created.RunID+"/share", "{}")
	var share contract.ShareResponse
	if err := decodeJSON(t, shareRes, &share); err != nil {
		t.Fatal(err)
	}

	page := sessionReq(t, http.MethodGet, ts.URL+"/app/steps", "", testOwner)
	body := readBody(t, page)
	if page.StatusCode != http.StatusOK {
		t.Fatalf("steps %d %s", page.StatusCode, body)
	}
	if strings.Contains(body, "<script>alert") || !strings.Contains(body, "Open &lt;script&gt;alert(1)&lt;/script&gt; the account settings") {
		t.Fatal("prompt was not escaped in the card")
	}
	prompt := "Open &lt;script&gt;alert(1)&lt;/script&gt; the account settings"
	if strings.Count(body, ">"+prompt+"</a>") != 1 {
		t.Fatalf("prompt title count %d", strings.Count(body, ">"+prompt+"</a>"))
	}
	if strings.Contains(body, "fourth line stays in the markup") {
		t.Fatal("caption repeated the prompt")
	}
	if !strings.Contains(body, `class="shot-caption">Settings · Chrome</p>`) {
		t.Fatal("caption is not the window and app")
	}
	thumbCard := `/s/` + share.ShareID + `/thumb/1`
	if !strings.Contains(body, `class="sheet-card preview-card`) || !strings.Contains(body, thumbCard) || !strings.Contains(body, `>1 step</p>`) {
		t.Fatal("preview card missing")
	}
	if strings.Contains(body, `/context`) || strings.Contains(body, `class="frame-tile"`) || strings.Contains(body, `<dialog class="preview"`) {
		t.Fatal("obsolete context image or per-frame tiles remained on steps list")
	}
	goneCtx := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID+"/context", "", testOwner)
	goneCtx.Body.Close()
	if goneCtx.StatusCode != http.StatusNotFound {
		t.Fatalf("expected /context to be removed (404), got %d", goneCtx.StatusCode)
	}

	stepThumbRes := sessionReq(t, http.MethodGet, ts.URL+thumbCard, "", testOwner)
	stepThumbRaw := readBodyBytes(t, stepThumbRes)
	if stepThumbRes.StatusCode != http.StatusOK || stepThumbRes.Header.Get("Content-Type") != contract.ThumbContentType {
		t.Fatalf("step thumb %d %s", stepThumbRes.StatusCode, stepThumbRes.Header.Get("Content-Type"))
	}
	stepThumbImg := decodeRendition(t, stepThumbRes.Header.Get("Content-Type"), stepThumbRaw)
	if stepThumbImg.Bounds().Dx() != contract.ThumbMaxWidth || stepThumbImg.Bounds().Dy() != contract.ThumbMaxHeight {
		t.Fatalf("step thumb bounds %v", stepThumbImg.Bounds())
	}
	signedOutThumb := sessionReq(t, http.MethodGet, ts.URL+thumbCard, "", "")
	signedOutThumb.Body.Close()
	if signedOutThumb.StatusCode != http.StatusUnauthorized {
		t.Fatalf("signed out step thumb %d", signedOutThumb.StatusCode)
	}

	thumb := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID+"/preview-thumb?w=720", "", testOwner)
	raw := readBodyBytes(t, thumb)
	if thumb.StatusCode != http.StatusOK || thumb.Header.Get("Content-Type") != "image/png" {
		t.Fatalf("thumb %d %s", thumb.StatusCode, thumb.Header.Get("Content-Type"))
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if img.Bounds().Dx() != 720 || img.Bounds().Dy() != 450 {
		t.Fatalf("thumb bounds %v", img.Bounds())
	}
	full := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID+"/preview-frame", "", testOwner)
	fullRaw := readBodyBytes(t, full)
	fullImg, err := png.Decode(bytes.NewReader(fullRaw))
	if err != nil || fullImg.Bounds().Dx() != 1600 {
		t.Fatalf("full frame %v %v", fullImg, err)
	}
	cached := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID+"/preview-thumb?w=720", "", testOwner)
	if !bytes.Equal(readBodyBytes(t, cached), raw) {
		t.Fatal("card thumb was not cached")
	}

	tileRes := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID+"/tile/1?w=720", "", testOwner)
	tileRaw := readBodyBytes(t, tileRes)
	if tileRes.StatusCode != http.StatusOK || tileRes.Header.Get("Cache-Control") != "private" {
		t.Fatalf("tile %d %s", tileRes.StatusCode, tileRes.Header.Get("Cache-Control"))
	}
	tileImg := decodeRendition(t, tileRes.Header.Get("Content-Type"), tileRaw)
	if tileImg.Bounds().Dx() != preview.TileW2 || tileImg.Bounds().Dy() != preview.TileH2 {
		t.Fatalf("tile bounds %v", tileImg.Bounds())
	}
	if len(tileRaw) > preview.TileBudget {
		t.Fatalf("2x tile is %d bytes", len(tileRaw))
	}
	t.Logf("tile %s %d bytes", tileRes.Header.Get("Content-Type"), len(tileRaw))
	again := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID+"/tile/1?w=720", "", testOwner)
	if !bytes.Equal(readBodyBytes(t, again), tileRaw) {
		t.Fatal("tile rendition was not cached")
	}
	signedOut := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID+"/tile/1?w=360", "", "")
	signedOut.Body.Close()
	if signedOut.StatusCode != http.StatusUnauthorized {
		t.Fatalf("signed out tile %d", signedOut.StatusCode)
	}
}

func TestFrameGridListsEveryFrame(t *testing.T) {
	dir := t.TempDir()
	srv, err := New(Config{Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: dir, OwnerEmail: testOwner, ServeMCP: "1"})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })
	res := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1600,"screen_h":1000,"scale":1,"prompt":"Reply <script>alert(1)</script> to the Gmail thread"}`)
	var created contract.CreateRunResponse
	if err := decodeJSON(t, res, &created); err != nil {
		t.Fatal(err)
	}
	for seq := 1; seq <= 13; seq++ {
		trigger := contract.TriggerClick
		y := 200
		if seq == 2 {
			trigger = contract.TriggerKey
		}
		if seq == 3 {
			trigger = contract.TriggerTimer
			y = 0
		}
		if seq == 4 {
			y = -696
		}
		up := postFrame(t, ts, created.RunID, contract.Frame{
			Seq: seq, Trigger: trigger, Ts: "2026-11-01T00:00:00Z",
			X: 80 + seq*20, Y: y, WindowTitle: "Inbox", App: "Gmail",
		}, false)
		putPNG(t, up.UploadURL, gridUIFrame(t))
	}
	shareRes := authed(t, ts, http.MethodPost, "/runs/"+created.RunID+"/share", "{}")
	var share contract.ShareResponse
	if err := decodeJSON(t, shareRes, &share); err != nil {
		t.Fatal(err)
	}
	page := sessionReq(t, http.MethodGet, ts.URL+"/app/steps", "", testOwner)
	body := readBody(t, page)
	if strings.Contains(body, "<script>alert") || !strings.Contains(body, `>13 steps</p>`) || !strings.Contains(body, `preview-card`) || !strings.Contains(body, `/s/`+share.ShareID+`/thumb/1`) || strings.Contains(body, `/context`) || strings.Contains(body, `class="frame-tile"`) {
		t.Fatal("list did not render preview card or leaked markup")
	}
	anon := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID+"/sheets", "", "")
	anon.Body.Close()
	if anon.StatusCode != http.StatusUnauthorized {
		t.Fatalf("signed out sheets %d", anon.StatusCode)
	}
	outsider := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID+"/sheets/1", "", "outsider@nope.test")
	outsider.Body.Close()
	if outsider.StatusCode != http.StatusForbidden {
		t.Fatalf("outsider sheet %d", outsider.StatusCode)
	}
	missing := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID+"/sheets/0", "", testOwner)
	missing.Body.Close()
	past := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID+"/sheets/5", "", testOwner)
	past.Body.Close()
	if missing.StatusCode != http.StatusNotFound || past.StatusCode != http.StatusNotFound {
		t.Fatalf("bounds %d %d", missing.StatusCode, past.StatusCode)
	}
	index := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID+"/sheets", "", testOwner)
	rawIndex := readBody(t, index)
	if index.Header.Get("Cache-Control") != "private" || strings.Contains(rawIndex, "<script>alert") || !strings.Contains(rawIndex, `"count":4`) || !strings.Contains(rawIndex, `"seqs":[13]`) {
		t.Fatalf("index %s", rawIndex)
	}
	full := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID+"/sheets/4", "", testOwner)
	fullRaw := readBodyBytes(t, full)
	img := decodeRendition(t, full.Header.Get("Content-Type"), fullRaw)
	if img.Bounds().Dx() != preview.SheetW || img.Bounds().Dy() != preview.SheetH || len(fullRaw) > preview.SheetBudget || full.Header.Get("Cache-Control") != "private" {
		t.Fatalf("sheet %v %d %s", img.Bounds(), len(fullRaw), full.Header.Get("Cache-Control"))
	}
	t.Logf("sheet 4 %s %d bytes", full.Header.Get("Content-Type"), len(fullRaw))
	again := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID+"/sheets/4", "", testOwner)
	if !bytes.Equal(readBodyBytes(t, again), fullRaw) {
		t.Fatal("sheet was not cached")
	}
	phone := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID+"/sheets/1?w="+strconv.Itoa(preview.SheetPhoneW), "", testOwner)
	phoneImg := decodeRendition(t, phone.Header.Get("Content-Type"), readBodyBytes(t, phone))
	if phoneImg.Bounds().Dx() != preview.SheetPhoneW {
		t.Fatalf("phone sheet %v", phoneImg.Bounds())
	}
	doc := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID+".json", "", testOwner)
	docBody := readBody(t, doc)
	if strings.Contains(docBody, `/context"`) || !strings.Contains(docBody, `/sheets/1"`) || !strings.Contains(docBody, `"seqs":[1,2,3,4]`) || strings.Contains(docBody, "<script>alert") {
		t.Fatal("step json leaked obsolete context image or is missing sheet urls")
	}
	md := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID+".md", "", testOwner)
	mdBody := readBody(t, md)
	if strings.Contains(mdBody, "context_image:") || !strings.Contains(mdBody, "sheet 1 (frames 1 2 3 4)") {
		t.Fatal("markdown leaked context_image or is missing sheet metadata")
	}
	player := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID+"?frame=13", "", testOwner)
	html := readBody(t, player)
	if !strings.Contains(html, `id="mode-context"`) || !strings.Contains(html, `id="mode-preview"`) || !strings.Contains(html, `id="ctx-screenshots-only"`) || !strings.Contains(html, `id="text-screenshots-only"`) || strings.Contains(html, `id="topfilters"`) || strings.Contains(html, `id="viewbarhint"`) || !strings.Contains(html, `id="contextview"`) || !strings.Contains(html, `id="contextlist"`) || !strings.Contains(html, `id="previewview"`) || strings.Contains(html, `id="contextimg"`) || strings.Contains(html, `id="mode-grid"`) || strings.Contains(html, "<script>alert") {
		t.Fatal("player does not expose DOM context/preview views or leaked markup")
	}
	playerJS := assetText(t, "step.js")
	if !strings.Contains(html, stepScript) || !strings.Contains(playerJS, "probe.decode") || !strings.Contains(playerJS, `playBtn.disabled`) || strings.Contains(html+playerJS, `class="frame-tile"`) {
		t.Fatal("playback is not gated on decoded frames, or the grid is still per-frame tiles")
	}
	key, _, err := srv.accounts.CreateKey(context.Background(), mustPrincipal(t, srv), "sheets", []string{tenant.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	sheetTool := mcpCall(t, ts.URL, key, "get_step_sheet", map[string]any{"id": share.ShareID, "n": 4})
	sawImage := false
	for _, c := range sheetTool.Content {
		if c["type"] == "image" && c["mimeType"] != "" && c["data"] != "" {
			sawImage = true
		}
	}
	if sheetTool.IsError || !sawImage {
		t.Fatalf("mcp sheet %+v", sheetTool)
	}
	stepTool := mcpCall(t, ts.URL, key, "get_step", map[string]any{"id": share.ShareID})
	if stepTool.IsError || !strings.Contains(textOfMCP(stepTool), `"n":1`) || !strings.Contains(textOfMCP(stepTool), "/sheets/1") {
		t.Fatal("get_step did not list sheets")
	}
	badSheet := mcpCall(t, ts.URL, key, "get_step_sheet", map[string]any{"id": share.ShareID, "n": 9})
	if !badSheet.IsError {
		t.Fatal("out of range sheet was returned")
	}
}

func decodeRendition(t *testing.T, mime string, raw []byte) image.Image {
	t.Helper()
	var img image.Image
	var err error
	switch mime {
	case "image/webp":
		img, err = webp.Decode(bytes.NewReader(raw))
	case "image/jpeg":
		img, err = jpeg.Decode(bytes.NewReader(raw))
	default:
		img, err = png.Decode(bytes.NewReader(raw))
	}
	if err != nil {
		t.Fatalf("decode %s: %v", mime, err)
	}
	return img
}

func decodeJSON(t *testing.T, res *http.Response, dest any) error {
	t.Helper()
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		b, _ := io.ReadAll(res.Body)
		t.Fatalf("status %d %s", res.StatusCode, b)
	}
	return json.NewDecoder(res.Body).Decode(dest)
}

func readBodyBytes(t *testing.T, res *http.Response) []byte {
	t.Helper()
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func gridUIFrame(t *testing.T) []byte {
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
	face, err := opentype.NewFace(parsed, &opentype.FaceOptions{Size: 14, DPI: 72, Hinting: font.HintingFull})
	if err != nil {
		t.Fatal(err)
	}
	d := font.Drawer{Dst: img, Src: image.NewUniform(color.NRGBA{R: 17, G: 24, B: 39, A: 255}), Face: face}
	d.Dot = fixed.P(480, 268)
	d.DrawString("Account settings")
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
