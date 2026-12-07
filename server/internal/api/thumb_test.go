package api

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/client"
	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/cli/pkg/upload"
)

func TestFrameThumbnailUploadDedupLegacyBackfillAndStepsList(t *testing.T) {
	dir := t.TempDir()
	srv, err := New(Config{
		Token:      testToken,
		MediaKey:   testMediaKey,
		Storage:    "local",
		LocalDir:   dir,
		OwnerEmail: testOwner,
		Team:       testMember,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	ctx := context.Background()
	cl := client.New(ts.URL, testToken)
	created, err := cl.CreateRun(ctx, contract.CreateRunRequest{
		RunName: "Thumbnail Speed Test",
		ScreenW: 1920,
		ScreenH: 1200,
		Scale:   2,
		Prompt:  "Verify compressed thumbnail copy in live widget and steps list",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Build a realistic 1920x1200 screenshot so PNG vs JPEG thumbnail size difference is clear.
	const srcW, srcH = 1920, 1200
	srcImg := image.NewNRGBA(image.Rect(0, 0, srcW, srcH))
	var seed uint32 = 0x12345678
	for y := 0; y < srcH; y++ {
		for x := 0; x < srcW; x++ {
			seed = seed*1664525 + 1013904223
			dither := uint8((seed >> 24) & 0x0f)
			srcImg.SetNRGBA(x, y, color.NRGBA{
				R: uint8(20 + (x*140)/srcW + int(dither)),
				G: uint8(36 + (y*140)/srcH + int(dither)),
				B: uint8(70 + ((x+y)*100)/(srcW+srcH) + int(dither)),
				A: 255,
			})
		}
	}
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, srcImg); err != nil {
		t.Fatal(err)
	}
	fullPNG := pngBuf.Bytes()

	fp, dup, thumbBytes, err := contract.AnalyzeFramePNG(fullPNG, contract.ImageFingerprint{}, false)
	if err != nil || dup || len(thumbBytes) == 0 {
		t.Fatalf("AnalyzeFramePNG err=%v dup=%v len=%d", err, dup, len(thumbBytes))
	}

	upQueue, err := upload.New(cl, created.RunID, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	upQueue.Submit(upload.Item{
		Frame: contract.Frame{
			Seq: 1, Trigger: contract.TriggerClick, Ts: "2026-11-20T10:00:00Z",
			X: 480, Y: 320, WindowTitle: "Dashboard", App: "Chrome",
			Width: fp.Width, Height: fp.Height, SHA256: fp.SHA256, PHash: fp.PHash,
		},
		PNG:   fullPNG,
		Thumb: thumbBytes,
	})
	upQueue.Submit(upload.Item{
		Frame: contract.Frame{
			Seq: 2, Trigger: contract.TriggerTimer, Ts: "2026-11-20T10:00:02Z",
			X: 480, Y: 320, WindowTitle: "Dashboard", App: "Chrome",
			Width: fp.Width, Height: fp.Height, SHA256: fp.SHA256, PHash: fp.PHash,
			IdenticalToSeq: 1,
		},
	})
	if err := upQueue.Drain(ctx); err != nil {
		t.Fatal(err)
	}

	// Confirm the compressed thumbnail object was persisted alongside the full PNG and is much smaller.
	storedThumb, err := srv.store.GetBytes(ctx, contract.ThumbKey(created.RunID, 1))
	if err != nil {
		t.Fatalf("expected stored thumbnail object: %v", err)
	}
	if len(storedThumb) >= len(fullPNG)/4 {
		t.Fatalf("expected compressed thumbnail (%d B) to be <25%% of PNG (%d B)", len(storedThumb), len(fullPNG))
	}
	decodedThumb, err := jpeg.Decode(bytes.NewReader(storedThumb))
	if err != nil {
		t.Fatalf("stored thumbnail is not valid JPEG: %v", err)
	}
	if decodedThumb.Bounds().Dx() != contract.ThumbMaxWidth || decodedThumb.Bounds().Dy() != contract.ThumbMaxHeight {
		t.Fatalf("unexpected thumbnail dimensions: %v", decodedThumb.Bounds())
	}

	// Check live snapshot for web session: LatestShot points to /s/{shareID}/thumb/2 (deduplicated to seq 1's thumb!).
	snapRes := sessionReq(t, http.MethodGet, ts.URL+"/app/live/snapshot", "", testOwner)
	var snap livePayload
	if err := decodeJSON(t, snapRes, &snap); err != nil {
		t.Fatal(err)
	}
	if len(snap.Agents) != 1 || snap.Agents[0].LatestShot == nil {
		t.Fatalf("expected live agent with latest_shot, got %+v", snap.Agents)
	}
	shareID := snap.Agents[0].ShareID
	wantLiveThumb := "/s/" + shareID + "/thumb/2"
	if snap.Agents[0].LatestShot.ImageURL != wantLiveThumb || snap.Agents[0].LatestShot.ThumbURL != wantLiveThumb {
		t.Fatalf("expected live shot %q, got %+v", wantLiveThumb, snap.Agents[0].LatestShot)
	}

	// Deduplicated seq=2 resolves to seq=1's compressed JPEG thumbnail on both /s/ and /runs/.
	dedupShareRes := sessionReq(t, http.MethodGet, ts.URL+wantLiveThumb, "", testOwner)
	dedupShareBytes := readBodyBytes(t, dedupShareRes)
	if dedupShareRes.StatusCode != http.StatusOK || dedupShareRes.Header.Get("Content-Type") != contract.ThumbContentType || !bytes.Equal(dedupShareBytes, storedThumb) {
		t.Fatalf("dedup share thumb status=%d ct=%q len=%d", dedupShareRes.StatusCode, dedupShareRes.Header.Get("Content-Type"), len(dedupShareBytes))
	}
	dedupRunRes := authed(t, ts, http.MethodGet, "/runs/"+created.RunID+"/thumb/2", "")
	dedupRunBytes := readBodyBytes(t, dedupRunRes)
	if dedupRunRes.StatusCode != http.StatusOK || !bytes.Equal(dedupRunBytes, storedThumb) {
		t.Fatalf("dedup run thumb status=%d len=%d", dedupRunRes.StatusCode, len(dedupRunBytes))
	}

	// Outsider and anonymous fail closed on private step thumbnails.
	outsiderRes := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shareID+"/thumb/1", "", "outsider@nope.test")
	outsiderRes.Body.Close()
	if outsiderRes.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for outsider thumb, got %d", outsiderRes.StatusCode)
	}

	// Steps list (/app/steps) uses /s/{shareID}/thumb/1 (no heavy 1440w PNG srcset).
	stepsRes := sessionReq(t, http.MethodGet, ts.URL+"/app/steps", "", testOwner)
	stepsHTML := readBody(t, stepsRes)
	wantListThumb := "/s/" + shareID + "/thumb/1"
	if !strings.Contains(stepsHTML, `src="`+wantListThumb+`"`) || strings.Contains(stepsHTML, "preview-thumb?w=1440") {
		t.Fatalf("steps list did not use compressed frame thumbnail %q", wantListThumb)
	}

	// Simulate a legacy run that has 000001.png on disk but no 000001.thumb.jpg yet:
	// reading /s/{shareID}/thumb/1 lazily generates and persists 000001.thumb.jpg.
	ls := srv.store.(*localStore)
	thumbDiskPath, err := ls.path(contract.ThumbKey(created.RunID, 1))
	if err != nil {
		t.Fatal(err)
	}
	if err := ls.write(contract.ThumbKey(created.RunID, 1), nil); err != nil {
		t.Fatal(err)
	}
	_ = thumbDiskPath
	backfillRes := sessionReq(t, http.MethodGet, ts.URL+wantListThumb, "", testOwner)
	backfillBytes := readBodyBytes(t, backfillRes)
	if backfillRes.StatusCode != http.StatusOK || backfillRes.Header.Get("Content-Type") != contract.ThumbContentType || len(backfillBytes) == 0 {
		t.Fatalf("legacy backfill failed: status=%d ct=%q len=%d", backfillRes.StatusCode, backfillRes.Header.Get("Content-Type"), len(backfillBytes))
	}
	persistedAfter, err := srv.store.GetBytes(ctx, contract.ThumbKey(created.RunID, 1))
	if err != nil || !bytes.Equal(persistedAfter, backfillBytes) {
		t.Fatalf("expected lazy backfill to persist thumbnail copy: err=%v len=%d", err, len(persistedAfter))
	}
}

func TestProgressivePreviewThenFullWhileWatchingInChrome(t *testing.T) {
	t.Parallel()
	requireChrome(t)

	dir := t.TempDir()
	srv, err := New(Config{
		Token:      testToken,
		MediaKey:   testMediaKey,
		Storage:    "local",
		LocalDir:   dir,
		OwnerEmail: testOwner,
		Team:       testMember,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	var mu sync.Mutex
	thumbHits := map[int]int{}
	frameHits := map[int]int{}
	resetHits := func() {
		mu.Lock()
		thumbHits = map[int]int{}
		frameHits = map[int]int{}
		mu.Unlock()
	}
	getHits := func(seq int) (thumbs, frames int) {
		mu.Lock()
		defer mu.Unlock()
		return thumbHits[seq], frameHits[seq]
	}

	baseHandler := srv.Handler()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/s/") {
			parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/s/"), "/")
			if len(parts) == 3 {
				if seq, convErr := strconv.Atoi(parts[2]); convErr == nil {
					mu.Lock()
					switch parts[1] {
					case "thumb":
						thumbHits[seq]++
					case "frames":
						frameHits[seq]++
					}
					mu.Unlock()
				}
			}
		}
		baseHandler.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)

	ctx := context.Background()
	cl := client.New(ts.URL, testToken)
	const srcW, srcH = 1600, 1000
	created, err := cl.CreateRun(ctx, contract.CreateRunRequest{
		RunName: "Progressive Preview Upgrade",
		ScreenW: srcW,
		ScreenH: srcH,
		Scale:   2,
		Prompt:  "Load compressed preview image first and render full image only while watching",
	})
	if err != nil {
		t.Fatal(err)
	}

	makeHiResPNG := func(seq int) ([]byte, []byte, contract.ImageFingerprint) {
		img := image.NewNRGBA(image.Rect(0, 0, srcW, srcH))
		for y := 0; y < srcH; y++ {
			for x := 0; x < srcW; x++ {
				img.SetNRGBA(x, y, color.NRGBA{
					R: uint8((x/8 + seq*23) & 0xff),
					G: uint8((y/8 + seq*41) & 0xff),
					B: uint8(90 + (seq*13)%120),
					A: 255,
				})
			}
		}
		var buf bytes.Buffer
		if encErr := png.Encode(&buf, img); encErr != nil {
			t.Fatal(encErr)
		}
		raw := buf.Bytes()
		fp, _, thumb, fpErr := contract.AnalyzeFramePNG(raw, contract.ImageFingerprint{}, false)
		if fpErr != nil {
			t.Fatal(fpErr)
		}
		return raw, thumb, fp
	}

	upQueue, err := upload.New(cl, created.RunID, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	baseTime := time.Now().Add(-30 * time.Second).UTC()
	for seq := 1; seq <= 10; seq++ {
		raw, thumb, fp := makeHiResPNG(seq)
		upQueue.Submit(upload.Item{
			Frame: contract.Frame{
				Seq:         seq,
				Trigger:     contract.TriggerClick,
				Ts:          baseTime.Add(time.Duration(seq) * time.Second).Format(time.RFC3339Nano),
				X:           320 + seq*25,
				Y:           240 + seq*15,
				WindowTitle: "Screen " + strconv.Itoa(seq),
				App:         "Chrome",
				URL:         "http://127.0.0.1/view-" + strconv.Itoa(seq),
				Width:       fp.Width,
				Height:      fp.Height,
				SHA256:      fp.SHA256,
				PHash:       fp.PHash,
			},
			PNG:   raw,
			Thumb: thumb,
		})
	}
	if err := upQueue.Drain(ctx); err != nil {
		t.Fatal(err)
	}

	var share contract.ShareResponse
	if err := decodeJSON(t, authed(t, ts, http.MethodPost, "/runs/"+created.RunID+"/share", "{}"), &share); err != nil {
		t.Fatal(err)
	}

	extraArgs := []string{"--force-device-scale-factor=1"}
	if ln, lnErr := net.Listen("tcp", "127.0.0.1:9222"); lnErr == nil {
		_ = ln.Close()
		extraArgs = append(extraArgs, "--remote-debugging-address=127.0.0.1", "--remote-debugging-port=9222")
	}
	port, ws, logBuf := launchChrome(t, extraArgs...)
	setChromeWindow(t, port, ws, 1280, 820)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})

	// 1. /app/steps loads compressed thumbnail (720w) first, then upgrades to full PNG (1600w) while watched.
	resetHits()
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/steps"})
	time.Sleep(250 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `(function(){
		var im = document.querySelector("li.step-card .pv-shot img");
		return !!(im && im.complete && im.naturalWidth === 720 && im.getAttribute("src").indexOf("/thumb/1") >= 0 && im.getAttribute("data-full-src").indexOf("/frames/1") >= 0);
	})()`)
	if th1, fr1 := getHits(1); th1 < 1 || fr1 != 0 {
		t.Fatalf("expected /app/steps to load /thumb/1 first with 0 /frames/1 hits before dwell, got thumb=%d frame=%d", th1, fr1)
	}
	waitJS(t, ws, `(function(){
		var im = document.querySelector("li.step-card .pv-shot img");
		return !!(im && im.getAttribute("data-upgraded") === "1" && im.getAttribute("src").indexOf("/frames/1") >= 0 && im.complete && im.naturalWidth === 1600);
	})()`)

	// 2. /s/{shareID} loads compressed previews first, skips full PNGs for unwatched/scrubbed-past frames,
	//    and upgrades watched stage + inline images without layout shift.
	resetHits()
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + share.ShareID})
	time.Sleep(250 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!window.__step && (function(){
		var stageImg = document.getElementById("frame");
		return !!(stageImg && stageImg.complete && stageImg.naturalWidth === 720 && stageImg.getAttribute("src").indexOf("/thumb/") >= 0);
	})()`)

	// Scrub briefly to moment 4 (seq 5) and immediately move to moment 5 (seq 6) before dwell expires.
	evalJS(t, ws, `(function(){ window.__step.show(4); return ""; })()`)
	time.Sleep(80 * time.Millisecond)
	evalJS(t, ws, `(function(){ window.__step.show(5); return ""; })()`)

	// Stay watching moment 5 (seq 6) -> stage #frame upgrades to full 1600x1000 PNG once!
	waitJS(t, ws, `(function(){
		var stageImg = document.getElementById("frame");
		return !!(stageImg && stageImg.getAttribute("data-upgraded") === "1" && stageImg.getAttribute("src").indexOf("/frames/6") >= 0 && stageImg.complete && stageImg.naturalWidth === 1600);
	})()`)
	if _, fr5 := getHits(5); fr5 != 0 {
		t.Fatalf("expected scrubbed-past seq 5 never to download full PNG, got %d hits", fr5)
	}
	if _, fr10 := getHits(10); fr10 != 0 {
		t.Fatalf("expected offscreen seq 10 never to download full PNG while at top, got %d hits", fr10)
	}
	if _, fr6 := getHits(6); fr6 != 1 {
		t.Fatalf("expected watched seq 6 full PNG to be fetched once, got %d hits", fr6)
	}

	// 3. Switch to Text view, scroll to bottom (seq 10), verify compressed preview renders at exact target height
	//    and upgrades to full 1600w PNG while watched without changing rendered height.
	evalJS(t, ws, `document.getElementById("mode-text").click()`)
	waitJS(t, ws, `window.__step.view === "raw" && document.querySelectorAll("#textlist img.text-shot").length === 10`)
	beforeH := evalJS(t, ws, `(function(){
		var list = document.getElementById("textlist");
		list.scrollTop = list.scrollHeight;
		var imgs = list.querySelectorAll("img.text-shot");
		var last = imgs[imgs.length - 1];
		last.scrollIntoView({block: "center"});
		return String(Math.round(last.getBoundingClientRect().height));
	})()`)
	waitJS(t, ws, `(function(){
		var imgs = document.querySelectorAll("#textlist img.text-shot");
		var last = imgs[imgs.length - 1];
		return !!(last && last.getAttribute("data-upgraded") === "1" && last.getAttribute("src").indexOf("/frames/10") >= 0 && last.complete && last.naturalWidth === 1600);
	})()`)
	afterH := evalJS(t, ws, `(function(){
		var imgs = document.querySelectorAll("#textlist img.text-shot");
		var last = imgs[imgs.length - 1];
		return String(Math.round(last.getBoundingClientRect().height));
	})()`)
	if beforeH != afterH {
		t.Fatalf("expected zero layout height shift on text-shot upgrade, before=%s after=%s", beforeH, afterH)
	}

	// 4. Live screenshot flash popup loads compressed preview first and upgrades to full PNG while open.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/dashboard"})
	time.Sleep(300 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!window.__agentDock && window.__agentDock.isEnabled() === true`)

	raw11, thumb11, fp11 := makeHiResPNG(11)
	upQueue2, err := upload.New(cl, created.RunID, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	upQueue2.Submit(upload.Item{
		Frame: contract.Frame{
			Seq: 11, Trigger: contract.TriggerClick, Ts: time.Now().UTC().Format(time.RFC3339Nano),
			X: 500, Y: 300, WindowTitle: "Live Upgrade Shot", App: "Chrome",
			Width: fp11.Width, Height: fp11.Height, SHA256: fp11.SHA256, PHash: fp11.PHash,
		},
		PNG: raw11, Thumb: thumb11,
	})
	if err := upQueue2.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	waitJS(t, ws, `(function(){
		var pop = document.querySelector("[data-shot-pop]");
		var im = document.querySelector("[data-shot-img]");
		return !!(pop && !pop.hidden && im && im.getAttribute("data-thumb-src").indexOf("/thumb/11") >= 0 && im.getAttribute("data-upgraded") === "1" && im.getAttribute("src").indexOf("/frames/11") >= 0 && im.complete && im.naturalWidth === 1600);
	})()`)
}
