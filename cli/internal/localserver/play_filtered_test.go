package localserver

import (
	"bytes"
	"encoding/json"
	"image/color"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/coder/websocket"
)

func TestPlayButtonIgnoresFilteredFramesInChrome(t *testing.T) {
	chrome := findTourTestChrome()
	if chrome == "" {
		t.Skip("Chrome / chrome-headless-shell not installed")
	}

	srv, err := New(Config{
		DataDir:   t.TempDir(),
		RedactPII: true,
		Version:   "test-play-filtered",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	// Seed a run with mixed frames, thoughts, tool_calls, and responses:
	// Timeline order (by timestamp):
	//   0: frame #1 (2026-12-02T01:00:00Z, "Home")
	//   1: thought  (2026-12-02T01:00:01Z, "Inspecting billing rules")   <-- matches "billing"
	//   2: tool_call (2026-12-02T01:00:02Z, "read_billing_config")       <-- excluded by default, matches "billing"
	//   3: frame #2 (2026-12-02T01:00:03Z, "Settings")
	//   4: response (2026-12-02T01:00:04Z, "Fixed billing calculation")  <-- matches "billing"
	//   5: frame #3 (2026-12-02T01:00:05Z, "Done")
	runResp, err := http.Post(ts.URL+"/runs", "application/json", strings.NewReader(`{"session_id":"sess-play-filter","session_title":"Play filter test","prompt":"Audit payment logic","hostname":"mac-dev","git_repo":"23step","git_branch":"main","screen_w":640,"screen_h":360,"scale":1}`))
	if err != nil || runResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /runs err=%v status=%v", err, runResp)
	}
	var created contract.CreateRunResponse
	_ = json.NewDecoder(runResp.Body).Decode(&created)
	runResp.Body.Close()
	runID := created.RunID

	uploadFrame := func(seq int, tsStr, title string, col color.RGBA) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{
			"seq":          seq,
			"trigger":      "click",
			"ts":           tsStr,
			"x":            40,
			"y":            40,
			"width":        320,
			"height":       180,
			"window_title": title,
			"app":          "Chrome",
			"url":          "http://127.0.0.1:3000/" + strings.ToLower(title),
		})
		fResp, err := http.Post(ts.URL+"/runs/"+runID+"/frames", "application/json", bytes.NewReader(body))
		if err != nil || fResp.StatusCode != http.StatusOK {
			t.Fatalf("POST frame %d err=%v status=%v", seq, err, fResp)
		}
		var up contract.FrameUpload
		_ = json.NewDecoder(fResp.Body).Decode(&up)
		fResp.Body.Close()
		pngBytes := makeTestPNG(t, 320, 180, col)
		putReq, _ := http.NewRequest(http.MethodPut, up.UploadURL, bytes.NewReader(pngBytes))
		putReq.Header.Set("Content-Type", contract.ImageContentType)
		putReq.Header.Set(contract.GenerationMatchHeader, contract.GenerationMatchValue)
		putResp, err := http.DefaultClient.Do(putReq)
		if err != nil || putResp.StatusCode != http.StatusOK {
			t.Fatalf("PUT frame %d err=%v status=%v", seq, err, putResp)
		}
		putResp.Body.Close()
	}

	uploadFrame(1, "2026-12-02T01:00:00Z", "Home", color.RGBA{R: 30, G: 40, B: 60, A: 255})
	uploadFrame(2, "2026-12-02T01:00:03Z", "Settings", color.RGBA{R: 60, G: 40, B: 30, A: 255})
	uploadFrame(3, "2026-12-02T01:00:05Z", "Done", color.RGBA{R: 30, G: 60, B: 40, A: 255})

	// Insert OTLP spans matching exact timestamps (2026-12-02T01:00:01Z..04Z).
	// 2026-12-02T01:00:00Z = 1796173200s
	otlpBody := []byte(`{
		"resourceSpans": [{
			"resource": {
				"attributes": [
					{"key": "step23.session_id", "value": {"stringValue": "sess-play-filter"}},
					{"key": "step23.run_id", "value": {"stringValue": "` + runID + `"}}
				]
			},
			"scopeSpans": [{
				"spans": [
					{
						"traceId": "aa223344556677889900aabbccddeeff",
						"spanId": "1111111111111111",
						"name": "generate_content gemini-2.5-pro",
						"startTimeUnixNano": "1796173201000000000",
						"endTimeUnixNano": "1796173201500000000",
						"attributes": [
							{"key": "gen_ai.operation.name", "value": {"stringValue": "generate_content"}},
							{"key": "gen_ai.request.model", "value": {"stringValue": "gemini-2.5-pro"}},
							{"key": "gen_ai.output.messages", "value": {"stringValue": "[{\"role\":\"model\",\"parts\":[{\"type\":\"reasoning\",\"content\":\"Inspecting billing rules\"}]}]"}}
						]
					},
					{
						"traceId": "aa223344556677889900aabbccddeeff",
						"spanId": "2222222222222222",
						"name": "generate_content gemini-2.5-pro",
						"startTimeUnixNano": "1796173202000000000",
						"endTimeUnixNano": "1796173202500000000",
						"attributes": [
							{"key": "gen_ai.operation.name", "value": {"stringValue": "generate_content"}},
							{"key": "gen_ai.request.model", "value": {"stringValue": "gemini-2.5-pro"}},
							{"key": "gen_ai.output.messages", "value": {"stringValue": "[{\"role\":\"model\",\"parts\":[{\"type\":\"tool_call\",\"name\":\"read_billing_config\",\"arguments\":{\"file\":\"billing.yaml\"}}]}]"}}
						]
					},
					{
						"traceId": "aa223344556677889900aabbccddeeff",
						"spanId": "3333333333333333",
						"name": "generate_content gemini-2.5-pro",
						"startTimeUnixNano": "1796173204000000000",
						"endTimeUnixNano": "1796173204500000000",
						"attributes": [
							{"key": "gen_ai.operation.name", "value": {"stringValue": "generate_content"}},
							{"key": "gen_ai.request.model", "value": {"stringValue": "gemini-2.5-pro"}},
							{"key": "gen_ai.output.messages", "value": {"stringValue": "[{\"role\":\"model\",\"parts\":[{\"type\":\"text\",\"content\":\"Fixed billing calculation\"}]}]"}}
						]
					}
				]
			}]
		}]
	}`)
	otlpReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/traces", bytes.NewReader(otlpBody))
	otlpReq.Header.Set("Content-Type", "application/json")
	otlpResp, err := http.DefaultClient.Do(otlpReq)
	if err != nil || otlpResp.StatusCode != http.StatusOK {
		var body []byte
		if otlpResp != nil {
			body, _ = io.ReadAll(otlpResp.Body)
			otlpResp.Body.Close()
		}
		t.Fatalf("POST /v1/traces err=%v body=%s", err, string(body))
	}
	otlpResp.Body.Close()

	finResp, err := http.Post(ts.URL+"/runs/"+runID+"/finalize", "application/json", strings.NewReader(`{"outcome":"completed"}`))
	if err != nil || finResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /finalize err=%v status=%v", err, finResp)
	}
	finResp.Body.Close()

	ws := startAndConnectTourChrome(t, chrome, ts.URL+"/s/"+runID)
	defer ws.Close(websocket.StatusNormalClosure, "")
	waitTourJS(t, ws, `!!window.__step && document.getElementById("play") && !document.getElementById("play").disabled && document.getElementById("play").textContent === "Play"`)
	if got := evalTourJS(t, ws, `JSON.stringify({opening: window.__step.opening, idx: window.__step.index, fc: document.getElementById("framecount").textContent, search: location.search, mode: window.__step.eventFilterMode})`); got != `{"opening":5,"idx":5,"fc":"06 / 06","search":"","mode":"all"}` {
		t.Fatalf("expected local replay to open at last frame with all filter (index 5, 06 / 06), got %s", got)
	}

	// Speed up playback to 25x so tests finish quickly and deterministically.
	evalTourJS(t, ws, `(function(){
		var sp = document.getElementById("speed");
		var opt = document.createElement("option");
		opt.value = "25";
		opt.textContent = "25x";
		sp.appendChild(opt);
		sp.value = "25";
		window.__startPlayCapture = function() {
			window.__visited = [window.__step.index];
			if (window.__poll) clearInterval(window.__poll);
			window.__poll = setInterval(function(){
				var cur = window.__step.index;
				if (window.__visited[window.__visited.length - 1] !== cur) {
					window.__visited.push(cur);
				}
			}, 10);
			document.getElementById("play").click();
		};
		return "ok";
	})()`)

	// 1. Search filter ("billing") matches indices [1, 2, 4]: Play must ONLY visit 1,2,4 (ignoring 0, 3, 5).
	searchState := evalTourJS(t, ws, `(function(){
		var inp = document.getElementById("stepsearch");
		inp.value = "billing";
		inp.dispatchEvent(new Event("input", {bubbles: true}));
		var fc = document.getElementById("framecount").textContent;
		var playDisabled = document.getElementById("play").disabled;
		var toolBarFiltered = document.querySelectorAll("#markers .marker-bar")[2].classList.contains("is-filtered-out");
		window.__startPlayCapture();
		return JSON.stringify({idx: window.__step.index, fc: fc, playDisabled: playDisabled, toolBarFiltered: toolBarFiltered});
	})()`)
	if searchState != `{"idx":1,"fc":"01 / 03","playDisabled":false,"toolBarFiltered":false}` {
		t.Fatalf("unexpected search filter state: %s", searchState)
	}
	waitTourJS(t, ws, `!window.__step.playing && window.__step.index === 4`)
	visitedSearch := evalTourJS(t, ws, `(function(){ clearInterval(window.__poll); return window.__visited.join(","); })()`)
	if visitedSearch != "1,2,4" {
		t.Fatalf("expected search-filtered Play to visit only 1,2,4; got %q", visitedSearch)
	}

	// 2. Zero-match search disables Play; clearing search restores all frames (including tool_call index 2).
	zeroState := evalTourJS(t, ws, `(function(){
		var inp = document.getElementById("stepsearch");
		inp.value = "does_not_exist_anywhere";
		inp.dispatchEvent(new Event("input", {bubbles: true}));
		var zeroDisabled = document.getElementById("play").disabled;
		var zeroFC = document.getElementById("framecount").textContent;
		inp.value = "";
		inp.dispatchEvent(new Event("input", {bubbles: true}));
		var clearedDisabled = document.getElementById("play").disabled;
		var clearedToolFiltered = document.querySelectorAll("#markers .marker-bar")[2].classList.contains("is-filtered-out");
		return JSON.stringify({zeroDisabled: zeroDisabled, zeroFC: zeroFC, clearedDisabled: clearedDisabled, clearedToolFiltered: clearedToolFiltered});
	})()`)
	if zeroState != `{"zeroDisabled":true,"zeroFC":"0 / 0","clearedDisabled":false,"clearedToolFiltered":false}` {
		t.Fatalf("unexpected zero-match/clear search state: %s", zeroState)
	}

	// 3. Screenshots filter: Play visits ONLY screenshot frames [0, 3, 5] (ignoring 1, 2, 4).
	evalTourJS(t, ws, `(function(){
		document.getElementById("ctx-screenshots-only").click();
		window.__step.show(0);
		window.__startPlayCapture();
		return "ok";
	})()`)
	waitTourJS(t, ws, `!window.__step.playing && window.__step.index === 5`)
	visitedShots := evalTourJS(t, ws, `(function(){ clearInterval(window.__poll); return window.__visited.join(","); })()`)
	if visitedShots != "0,3,5" {
		t.Fatalf("expected screenshots-filtered Play to visit only 0,3,5; got %q", visitedShots)
	}
}
