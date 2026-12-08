package api

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/client"
	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
	"github.com/23Step/23step/cli/pkg/upload"
)

func TestPlaybackLargeScreenshotRunAndIncomingLiveFrames(t *testing.T) {
	t.Parallel()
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

	baseHandler := srv.Handler()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Simulate realistic network decode latency for newly arriving live thumbnails (>65)
		// so tick() exercises the non-stopping decode wait path too.
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/thumb/") {
			parts := strings.Split(r.URL.Path, "/thumb/")
			if len(parts) == 2 {
				if seq, convErr := strconv.Atoi(parts[1]); convErr == nil && seq > 65 {
					time.Sleep(45 * time.Millisecond)
				}
			}
		}
		baseHandler.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)

	ctx := context.Background()
	ownerP, err := srv.accounts.EnsureUserOrg(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}

	cl := client.New(ts.URL, testToken)
	const srcW, srcH = 320, 200
	created, err := cl.CreateRun(ctx, contract.CreateRunRequest{
		RunName: "Large Live Screenshot Playback",
		ScreenW: srcW,
		ScreenH: srcH,
		Scale:   1,
		Prompt:  "Verify >60 screenshot playback and incoming live frames never stall or stop the player",
	})
	if err != nil {
		t.Fatal(err)
	}

	makePNG := func(seq int) ([]byte, []byte, contract.ImageFingerprint) {
		img := image.NewNRGBA(image.Rect(0, 0, srcW, srcH))
		for y := 0; y < srcH; y++ {
			for x := 0; x < srcW; x++ {
				img.SetNRGBA(x, y, color.NRGBA{
					R: uint8((x + seq*19) & 0xff),
					G: uint8((y + seq*37) & 0xff),
					B: uint8(70 + (seq*17)%150),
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

	baseTime := time.Now().Add(-2 * time.Minute).UTC()
	uploadBatch := func(fromSeq, toSeq int) {
		upQueue, qErr := upload.New(cl, created.RunID, t.TempDir())
		if qErr != nil {
			t.Fatal(qErr)
		}
		for seq := fromSeq; seq <= toSeq; seq++ {
			raw, thumb, fp := makePNG(seq)
			upQueue.Submit(upload.Item{
				Frame: contract.Frame{
					Seq:         seq,
					Trigger:     contract.TriggerTimer,
					Ts:          baseTime.Add(time.Duration(seq) * time.Second).Format(time.RFC3339Nano),
					WindowTitle: "Shot " + strconv.Itoa(seq),
					App:         "Chrome",
					URL:         "http://127.0.0.1/shot-" + strconv.Itoa(seq),
					Width:       fp.Width,
					Height:      fp.Height,
					SHA256:      fp.SHA256,
					PHash:       fp.PHash,
				},
				PNG:   raw,
				Thumb: thumb,
			})
		}
		if dErr := upQueue.Drain(ctx); dErr != nil {
			t.Fatal(dErr)
		}
	}

	// Seed 65 screenshots (>60 threshold) plus trace events on an active (non-finalized) run.
	uploadBatch(1, 65)
	if err := srv.accounts.InsertTraceEvents(ctx, ownerP, []tenant.TraceEvent{{
		ID: "ev-mid-1", OrgID: ownerP.OrgID, RunID: created.RunID, Kind: "thought",
		Ts: baseTime.Add(10 * time.Second).Format(time.RFC3339Nano), TsUnix: baseTime.Add(10 * time.Second).UnixNano(),
		Text: "Checking screenshots", Harness: "gemini",
	}}); err != nil {
		t.Fatal(err)
	}

	var share contract.ShareResponse
	if err := decodeJSON(t, authed(t, ts, http.MethodPost, "/runs/"+created.RunID+"/share", "{}"), &share); err != nil {
		t.Fatal(err)
	}

	port, ws, logBuf := launchChrome(t)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	cdpCall(t, ws, "Page.navigate", map[string]any{
		"url": ts.URL + "/s/" + share.ShareID + "?screenshots=1&event=all",
	})
	time.Sleep(300 * time.Millisecond)
	ws = waitPage(t, port, logBuf)

	// Active run opens at the last screenshot in Live mode; jump to index 0 to verify continuous playback from frame 1.
	waitJS(t, ws, `!!window.__step && window.__step.live === true && document.getElementById("framecount").textContent === "65 / 65" && document.getElementById("play").classList.contains("is-live")`)
	evalJS(t, ws, `window.__step.show(0); ""`)
	waitJS(t, ws, `!!window.__step && window.__step.index === 0 && document.getElementById("play") && !document.getElementById("play").disabled && document.getElementById("play").textContent === "Play"`)

	// Speed up playback to 25x (30ms per frame) and record every #play state transition during playback.
	evalJS(t, ws, `(function(){
		var sp = document.getElementById("speed");
		var opt = document.createElement("option");
		opt.value = "25";
		opt.textContent = "25x";
		sp.appendChild(opt);
		sp.value = "25";
		window.__playStates = [];
		var pb = document.getElementById("play");
		var rec = function() {
			var label = pb.textContent.trim();
			var entry = label + ":" + (pb.disabled ? "disabled" : "enabled") + ":" + (window.__step ? window.__step.playing : false);
			if (!window.__playStates.length || window.__playStates[window.__playStates.length - 1] !== entry) {
				window.__playStates.push(entry);
			}
		};
		new MutationObserver(rec).observe(pb, {childList: true, characterData: true, subtree: true, attributes: true});
		pb.click();
		rec();
		return "";
	})()`)

	// Wait until playback has crossed the old 12-frame boundary (e.g. past frame 15) while still playing!
	waitJS(t, ws, `window.__step.playing === true && window.__step.index >= 16`)

	// While playback is actively running, inject:
	// 1) A finished shell command whose started_at is BEFORE frame 1 (shifts every frame index right by +1!), and
	// 2) 5 new live screenshots (seq 66..70) at the tail, notifying the live stream!
	exitZero := 0
	durMS := 120
	if _, err := srv.accounts.RecordCommand(ctx, ownerP, tenant.CommandInput{
		RunID:      created.RunID,
		Command:    "go test ./...",
		Cwd:        "/app",
		Shell:      "zsh",
		ExitCode:   &exitZero,
		StartedAt:  baseTime.Add(-5 * time.Second).Format(time.RFC3339Nano),
		DurationMS: &durMS,
	}); err != nil {
		t.Fatal(err)
	}
	uploadBatch(66, 70)
	srv.notifyLive(ownerP.OrgID, "frame", created.RunID)

	// Playback must continue uninterrupted all the way through screenshot 70/70 and transition directly to Live!
	waitJS(t, ws, `document.getElementById("framecount").textContent === "70 / 70" && document.getElementById("play").classList.contains("is-live") && window.__step.playing === false`)

	statesLog := evalJS(t, ws, `JSON.stringify(window.__playStates)`)
	if strings.Contains(statesLog, "Loading") {
		t.Fatalf("expected #play never to switch to Loading during >60 screenshot playback & live frame arrival, got transitions: %s", statesLog)
	}
	if strings.Contains(statesLog, "Play:") {
		t.Fatalf("expected playback never to drop back to stopped Play before reaching live tail, got transitions: %s", statesLog)
	}

	// Append one more live screenshot (seq 71) while at Live tail -> viewer auto-advances to 71 / 71 and stays Live.
	uploadBatch(71, 71)
	srv.notifyLive(ownerP.OrgID, "frame", created.RunID)
	waitJS(t, ws, `document.getElementById("framecount").textContent === "71 / 71" && document.getElementById("play").classList.contains("is-live")`)

	// Finalize the run -> #play transitions cleanly to enabled "Play" (ready to replay from 01 / 71) without getting stuck on Loading.
	finRes := authed(t, ts, http.MethodPost, fmt.Sprintf("/runs/%s/finalize", created.RunID), `{}`)
	finRes.Body.Close()
	if finRes.StatusCode != http.StatusOK {
		t.Fatalf("finalize status %d", finRes.StatusCode)
	}
	srv.notifyLive(ownerP.OrgID, "finalize", created.RunID)
	waitJS(t, ws, `!document.getElementById("play").classList.contains("is-live") && document.getElementById("play").textContent === "Play" && !document.getElementById("play").disabled`)
}
