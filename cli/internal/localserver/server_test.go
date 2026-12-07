package localserver

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/cli/pkg/viewer"
)

func makeTestPNG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func TestLocalServerEndToEndVertexThinkingClicksAndFeedback(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "local")
	srv, err := New(Config{
		DataDir:   dir,
		RedactPII: true,
		Version:   "test",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer srv.Close()

	// Verify private 0700 permissions on data dir and 0600 on index.db (POSIX).
	if runtime.GOOS != "windows" {
		if st, err := os.Stat(dir); err != nil || st.Mode().Perm() != 0o700 {
			t.Fatalf("data dir mode = %o (err=%v), want 0700", st.Mode().Perm(), err)
		}
		if st, err := os.Stat(filepath.Join(dir, "index.db")); err != nil || st.Mode().Perm() != 0o600 {
			t.Fatalf("index.db mode = %o (err=%v), want 0600", st.Mode().Perm(), err)
		}
	}

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. Send standard OTLP/JSON with lowercase-hex traceId/spanId from Vertex AI generate_content.
	otlpBody := []byte(`{
		"resourceSpans": [{
			"resource": {
				"attributes": [
					{"key": "step23.session_id", "value": {"stringValue": "vertex-local-sess"}},
					{"key": "gen_ai.provider.name", "value": {"stringValue": "gcp.vertex_ai"}},
					{"key": "step23.git_repo", "value": {"stringValue": "23step-open"}}
				]
			},
			"scopeSpans": [{
				"spans": [{
					"traceId": "11223344556677889900aabbccddeeff",
					"spanId": "1122334455667788",
					"name": "generate_content gemini-2.5-pro",
					"startTimeUnixNano": "1733100000000000000",
					"endTimeUnixNano": "1733100001500000000",
					"attributes": [
						{"key": "gen_ai.operation.name", "value": {"stringValue": "generate_content"}},
						{"key": "gen_ai.request.model", "value": {"stringValue": "gemini-2.5-pro"}},
						{"key": "gen_ai.input.messages", "value": {"stringValue": "[{\"role\":\"user\",\"parts\":[{\"type\":\"text\",\"content\":\"Verify pricing page clicks\"}]}]"}},
						{"key": "gen_ai.output.messages", "value": {"stringValue": "[{\"role\":\"model\",\"parts\":[{\"type\":\"reasoning\",\"content\":\"Opening /pricing and clicking the toggle.\"},{\"type\":\"tool_call\",\"name\":\"click_at\",\"arguments\":{\"x\":420,\"y\":180}},{\"type\":\"text\",\"content\":\"Clicked the annual toggle.\"}]}]"}},
						{"key": "gen_ai.usage.input_tokens", "value": {"intValue": "900"}},
						{"key": "gen_ai.usage.output_tokens", "value": {"intValue": "150"}},
						{"key": "gen_ai.usage.reasoning_tokens", "value": {"intValue": "250"}}
					]
				}]
			}]
		}]
	}`)
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/traces", bytes.NewReader(otlpBody))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /v1/traces: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("POST /v1/traces status %d: %s", resp.StatusCode, b)
	}
	runID := resp.Header.Get("X-Step23-Run-Id")
	stepURL := resp.Header.Get("X-Step23-Step-Url")
	if !contract.ValidRunID(runID) || !strings.HasSuffix(stepURL, "/s/"+runID) {
		t.Fatalf("unexpected headers run_id=%q step_url=%q", runID, stepURL)
	}

	// 2. Join that open session via POST /runs (like `23step start --join-session --headless --cdp`).
	joinBody := `{"session_id":"vertex-local-sess","join_session":true,"screen_w":1280,"screen_h":720,"scale":1}`
	jResp, err := http.Post(ts.URL+"/runs", "application/json", strings.NewReader(joinBody))
	if err != nil {
		t.Fatalf("POST /runs join: %v", err)
	}
	var joined contract.CreateRunResponse
	_ = json.NewDecoder(jResp.Body).Decode(&joined)
	jResp.Body.Close()
	if joined.RunID != runID {
		t.Fatalf("joined run %q != otel run %q", joined.RunID, runID)
	}

	// 3. Upload a browser click frame + PNG.
	frameBody := `{
		"seq": 1,
		"trigger": "click",
		"ts": "2026-12-02T01:00:01Z",
		"x": 420,
		"y": 180,
		"width": 640,
		"height": 360,
		"window_title": "Pricing — Local Demo",
		"app": "Chrome",
		"url": "http://127.0.0.1:3000/pricing",
		"element": {"tag":"button","role":"button","name":"Annual billing","rect":{"x":0.6,"y":0.4,"w":0.15,"h":0.08,"space":"viewport"}}
	}`
	fResp, err := http.Post(ts.URL+"/runs/"+runID+"/frames", "application/json", strings.NewReader(frameBody))
	if err != nil {
		t.Fatalf("POST /frames: %v", err)
	}
	var upload contract.FrameUpload
	_ = json.NewDecoder(fResp.Body).Decode(&upload)
	fResp.Body.Close()
	if upload.UploadURL == "" {
		t.Fatalf("missing upload_url: %+v", upload)
	}

	pngBytes := makeTestPNG(t, 640, 360, color.RGBA{R: 17, G: 24, B: 39, A: 255})
	putReq, _ := http.NewRequest(http.MethodPut, upload.UploadURL, bytes.NewReader(pngBytes))
	putReq.Header.Set("Content-Type", contract.ImageContentType)
	putReq.Header.Set(contract.GenerationMatchHeader, contract.GenerationMatchValue)
	putResp, err := http.DefaultClient.Do(putReq)
	if err != nil || putResp.StatusCode != http.StatusOK {
		t.Fatalf("PUT frame err=%v status=%v", err, putResp)
	}
	putResp.Body.Close()

	// Duplicate PUT with x-goog-if-generation-match: 0 must return 412 (client treats 412 as idempotent success).
	putReq2, _ := http.NewRequest(http.MethodPut, upload.UploadURL, bytes.NewReader(pngBytes))
	putReq2.Header.Set("Content-Type", contract.ImageContentType)
	putReq2.Header.Set(contract.GenerationMatchHeader, contract.GenerationMatchValue)
	putResp2, err := http.DefaultClient.Do(putReq2)
	if err != nil || putResp2.StatusCode != http.StatusPreconditionFailed {
		t.Fatalf("duplicate PUT expected 412, got err=%v status=%v", err, putResp2)
	}
	putResp2.Body.Close()

	// Fetch back the PNG via /s/{id}/frames/1.
	imgResp, err := http.Get(ts.URL + "/s/" + runID + "/frames/1")
	if err != nil || imgResp.StatusCode != http.StatusOK {
		t.Fatalf("GET frame png err=%v status=%v", err, imgResp)
	}
	gotPNG, _ := io.ReadAll(imgResp.Body)
	imgResp.Body.Close()
	if !bytes.Equal(gotPNG, pngBytes) {
		t.Fatalf("served PNG mismatch: got %d bytes, want %d", len(gotPNG), len(pngBytes))
	}

	// 4. Test live mid-run human feedback loop.
	cResp, err := http.Post(ts.URL+"/api/runs/"+runID+"/comments", "application/json", strings.NewReader(`{"seq":1,"x":0.65,"y":0.5,"text":"Check monthly price too"}`))
	if err != nil || cResp.StatusCode != http.StatusCreated {
		t.Fatalf("POST comment err=%v status=%v", err, cResp)
	}
	cResp.Body.Close()

	fbResp, err := http.Get(ts.URL + "/runs/" + runID + "/feedback?include_session=1")
	if err != nil || fbResp.StatusCode != http.StatusOK {
		t.Fatalf("GET feedback err=%v status=%v", err, fbResp)
	}
	fbSeq := fbResp.Header.Get("X-Step23-Feedback-Seq")
	var fb contract.FeedbackResponse
	_ = json.NewDecoder(fbResp.Body).Decode(&fb)
	fbResp.Body.Close()
	if len(fb.Items) != 1 || fb.Items[0].Comment != "Check monthly price too" || fb.Items[0].Kind != "pin" {
		t.Fatalf("unexpected feedback: %+v", fb)
	}

	// Polling again with since_seq = current must return 304 Not Modified.
	fb304, err := http.Get(ts.URL + "/runs/" + runID + "/feedback?since_seq=" + fbSeq)
	if err != nil || fb304.StatusCode != http.StatusNotModified {
		t.Fatalf("expected 304 on unchanged since_seq=%s, got err=%v status=%v", fbSeq, err, fb304)
	}
	fb304.Body.Close()

	// 5. Verify live snapshot & SSE for Electron Overlay compatibility.
	snapResp, err := http.Get(ts.URL + "/app/live/snapshot")
	if err != nil || snapResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /app/live/snapshot err=%v status=%v", err, snapResp)
	}
	var snap LiveSnapshot
	_ = json.NewDecoder(snapResp.Body).Decode(&snap)
	snapResp.Body.Close()
	if snap.Mode != "local" || len(snap.Agents) != 1 || snap.Agents[0].RunID != runID || snap.Agents[0].LatestShot == nil || snap.Agents[0].TotalTokens != 1300 {
		t.Fatalf("unexpected live snapshot: %+v", snap)
	}

	sseCtx, cancelSSE := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancelSSE()
	sseReq, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, ts.URL+"/app/live/events", nil)
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil || sseResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /app/live/events err=%v status=%v", err, sseResp)
	}
	sc := bufio.NewScanner(sseResp.Body)
	gotEvent := false
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "data: ") && strings.Contains(line, runID) {
			gotEvent = true
			break
		}
	}
	sseResp.Body.Close()
	if !gotEvent {
		t.Fatalf("did not receive initial SSE snapshot containing run %s", runID)
	}

	// 6. Finalize and test Markdown + JSON exports.
	finResp, err := http.Post(ts.URL+"/runs/"+runID+"/finalize", "application/json", strings.NewReader(`{"outcome":"completed"}`))
	if err != nil || finResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /finalize err=%v status=%v", err, finResp)
	}
	finResp.Body.Close()

	mdResp, err := http.Get(ts.URL + "/s/" + runID + "?format=md")
	if err != nil || mdResp.StatusCode != http.StatusOK {
		t.Fatalf("GET ?format=md err=%v status=%v", err, mdResp)
	}
	mdBytes, _ := io.ReadAll(mdResp.Body)
	mdResp.Body.Close()
	md := string(mdBytes)
	if !strings.Contains(md, "Opening /pricing and clicking the toggle.") || !strings.Contains(md, "click_at") || !strings.Contains(md, "Check monthly price too") {
		t.Fatalf("markdown export missing expected sections:\n%s", md)
	}

	// 7. Verify protobuf OTLP ingest works without gRPC collector stubs.
	protoPayload, err := proto.Marshal(&tracepb.TracesData{
		ResourceSpans: []*tracepb.ResourceSpans{{
			Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{{
				Key: "step23.session_id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "proto-sess-1"}},
			}}},
			ScopeSpans: []*tracepb.ScopeSpans{{
				Spans: []*tracepb.Span{{
					TraceId: []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16},
					SpanId:  []byte{1, 2, 3, 4, 5, 6, 7, 8},
					Name:    "gen_ai.client.hook.afterAgentThought",
					Attributes: []*commonpb.KeyValue{
						{Key: "gen_ai.client.hook.event", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "afterAgentThought"}}},
						{Key: "gen_ai.client.reasoning.text", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "Protobuf thought arrived"}}},
					},
				}},
			}},
		}},
	})
	if err != nil {
		t.Fatalf("marshal proto: %v", err)
	}
	pReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/traces", bytes.NewReader(protoPayload))
	pReq.Header.Set("Content-Type", "application/x-protobuf")
	pResp, err := http.DefaultClient.Do(pReq)
	if err != nil || pResp.StatusCode != http.StatusOK {
		t.Fatalf("POST protobuf /v1/traces err=%v status=%v", err, pResp)
	}
	protoRunID := pResp.Header.Get("X-Step23-Run-Id")
	pResp.Body.Close()
	if !contract.ValidRunID(protoRunID) {
		t.Fatalf("missing proto run id")
	}

	// 8. Verify prune removes finalized runs older than retain.
	time.Sleep(15 * time.Millisecond)
	pruned, err := srv.Store().Prune(context.Background(), time.Nanosecond, 0)
	if err != nil || pruned != 1 {
		t.Fatalf("Prune got deleted=%d err=%v, want 1", pruned, err)
	}
	if _, err := srv.Store().GetRun(context.Background(), runID); err != ErrNotFound {
		t.Fatalf("pruned run still exists: err=%v", err)
	}
}

func TestIsLoopbackAddr(t *testing.T) {
	for _, good := range []string{"127.0.0.1:8787", "localhost:8787", "[::1]:8787", "127.0.0.1"} {
		if !IsLoopbackAddr(good) {
			t.Fatalf("expected loopback for %q", good)
		}
	}
	for _, bad := range []string{"0.0.0.0:8787", ":8787", "192.168.1.5:8787"} {
		if IsLoopbackAddr(bad) {
			t.Fatalf("expected non-loopback for %q", bad)
		}
	}
}

func TestLocalServerSharedViewerSessionsRunsStepAndLiveWidget(t *testing.T) {
	srv, err := New(Config{
		DataDir:   filepath.Join(t.TempDir(), "local"),
		RedactPII: true,
		Version:   "test",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer srv.Close()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// Seed a two-run session (parent turn + child turn with shell/network tool events and screenshot).
	mustCreateRun := func(body string) string {
		t.Helper()
		resp, err := http.Post(ts.URL+"/runs", "application/json", strings.NewReader(body))
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("POST /runs err=%v status=%v", err, resp)
		}
		var out contract.CreateRunResponse
		_ = json.NewDecoder(resp.Body).Decode(&out)
		resp.Body.Close()
		return out.RunID
	}

	run1 := mustCreateRun(`{"session_id":"sess-graph-1","session_title":"Investigate checkout","prompt":"Check API latency","hostname":"mac-dev","git_repo":"23step","git_branch":"main","screen_w":1280,"screen_h":720,"scale":1}`)
	run2 := mustCreateRun(`{"session_id":"sess-graph-1","session_title":"Investigate checkout","previous_step":"` + run1 + `","prompt":"Run curl and verify UI","hostname":"mac-dev","git_repo":"23step","git_branch":"main","screen_w":1280,"screen_h":720,"scale":1}`)

	// Record shell/network tool trace events on run2 (feeds Connection Graph #toolgraphsec).
	otlp := `{"resourceSpans":[{"resource":{"attributes":[{"key":"step23.run_id","value":{"stringValue":"` + run2 + `"}},{"key":"step23.session_id","value":{"stringValue":"sess-graph-1"}},{"key":"step23.harness","value":{"stringValue":"claude-code"}}]},"scopeSpans":[{"spans":[{"traceId":"aa11223344556677889900aabbccddee","spanId":"11223344556677aa","name":"generate_content claude-sonnet-4","startTimeUnixNano":"1733100000000000000","endTimeUnixNano":"1733100002000000000","attributes":[{"key":"gen_ai.operation.name","value":{"stringValue":"generate_content"}},{"key":"gen_ai.request.model","value":{"stringValue":"claude-sonnet-4"}},{"key":"gen_ai.output.messages","value":{"stringValue":"[{\"role\":\"model\",\"parts\":[{\"type\":\"reasoning\",\"content\":\"Inspecting endpoint\"},{\"type\":\"tool_call\",\"name\":\"Bash\",\"arguments\":{\"command\":\"curl -s https://api.example.com/health\"}},{\"type\":\"text\",\"content\":\"Endpoint returned 200 OK\"}]}]"}}]}]}]}]}`
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/traces", strings.NewReader(otlp))
	req.Header.Set("Content-Type", "application/json")
	tResp, err := http.DefaultClient.Do(req)
	if err != nil || tResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /v1/traces err=%v status=%v", err, tResp)
	}
	tResp.Body.Close()

	// Upload frame 1 PNG to run2.
	fResp, err := http.Post(ts.URL+"/runs/"+run2+"/frames", "application/json", strings.NewReader(`{"seq":1,"trigger":"click","ts":"2026-12-02T01:00:05Z","x":120,"y":90,"width":320,"height":180,"window_title":"Dashboard","app":"Chrome","url":"http://127.0.0.1:3000"}`))
	if err != nil || fResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /frames err=%v status=%v", err, fResp)
	}
	var up contract.FrameUpload
	_ = json.NewDecoder(fResp.Body).Decode(&up)
	fResp.Body.Close()
	putReq, _ := http.NewRequest(http.MethodPut, up.UploadURL, bytes.NewReader(makeTestPNG(t, 320, 180, color.RGBA{R: 30, G: 41, B: 59, A: 255})))
	putResp, err := http.DefaultClient.Do(putReq)
	if err != nil || putResp.StatusCode != http.StatusOK {
		t.Fatalf("PUT frame err=%v status=%v", err, putResp)
	}
	putResp.Body.Close()

	// 1. Sessions, Session Detail, Runs (Cards + List), and root / render with shared viewer assets & zero Cloud leakage.
	getHTML := func(path string) string {
		t.Helper()
		resp, err := http.Get(ts.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status=%d body=%s", path, resp.StatusCode, string(b))
		}
		return string(b)
	}

	for _, p := range []string{"/", "/app/sessions", "/app/sessions/sess-graph-1", "/app/runs", "/app/runs?layout=list"} {
		body := getHTML(p)
		for _, want := range []string{localAssetURL("viewer.css"), localAssetURL("nav.js"), localAssetURL("runs.js"), "Investigate checkout"} {
			if !strings.Contains(body, want) {
				t.Fatalf("GET %s missing %q", p, want)
			}
		}
		for _, forbidden := range []string{"/app/marketplace", "/app/billing", "/app/brain", "vis-ctrl-wrap"} {
			if strings.Contains(body, forbidden) {
				t.Fatalf("GET %s leaked cloud-only token %q", p, forbidden)
			}
		}
	}

	// Verify hashed assets, ETag 304, font, mark, favicon.
	for _, assetPath := range []string{localAssetURL("viewer.css"), localAssetURL("nav.js"), localAssetURL("runs.js"), localAssetURL("step.js"), "/favicon.ico", "/app/mark.png", "/app/font/inter-latin.woff2"} {
		resp, err := http.Get(ts.URL + assetPath)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s err=%v status=%v", assetPath, err, resp)
		}
		etag := resp.Header.Get("ETag")
		bodyBytes, readErr := io.ReadAll(resp.Body)
		resp.Body.Close()
		if readErr != nil {
			t.Fatalf("read %s: %v", assetPath, readErr)
		}
		switch assetPath {
		case "/app/mark.png":
			if resp.Header.Get("Content-Type") != "image/png" || !bytes.Equal(bodyBytes, viewer.MarkPNG) {
				t.Fatalf("GET /app/mark.png did not serve emerald viewer.MarkPNG (%s, %d bytes)", resp.Header.Get("Content-Type"), len(bodyBytes))
			}
		case "/favicon.ico":
			if resp.Header.Get("Content-Type") != "image/png" || !bytes.Equal(bodyBytes, viewer.FaviconPNG) {
				t.Fatalf("GET /favicon.ico did not serve emerald viewer.FaviconPNG (%s, %d bytes)", resp.Header.Get("Content-Type"), len(bodyBytes))
			}
		}
		if strings.HasPrefix(assetPath, "/app/assets/") && etag != "" {
			req304, _ := http.NewRequest(http.MethodGet, ts.URL+assetPath, nil)
			req304.Header.Set("If-None-Match", etag)
			r304, err := http.DefaultClient.Do(req304)
			if err != nil || r304.StatusCode != http.StatusNotModified {
				t.Fatalf("GET %s If-None-Match=%s got %v (err=%v), want 304", assetPath, etag, r304, err)
			}
			r304.Body.Close()
		}
	}

	// 2. Step Viewer HTML has Player (#stage), Run Graph (#sessiongraph), Connection Graph (#toolgraphsec), and Live Widget (nav.js).
	stepHTML := getHTML("/s/" + run2)
	for _, want := range []string{`id="stage"`, `id="sessiongraph"`, `id="toolgraphsec"`, `id="step-data"`, localAssetURL("nav.js"), localAssetURL("step.js"), localAssetURL("viewer.css")} {
		if !strings.Contains(stepHTML, want) {
			t.Fatalf("GET /s/%s missing %q", run2, want)
		}
	}

	// 3. Step JSON + Delta + Trace Events endpoints.
	jsonResp, err := http.Get(ts.URL + "/s/" + run2 + ".json")
	if err != nil || jsonResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /s/%s.json err=%v status=%v", run2, err, jsonResp)
	}
	var doc contract.StepDocument
	if err := json.NewDecoder(jsonResp.Body).Decode(&doc); err != nil {
		t.Fatalf("decode step doc: %v", err)
	}
	jsonResp.Body.Close()
	if len(doc.Session) != 2 || doc.PreviousRunID != run1 || !doc.CanWrite || doc.CanManage {
		t.Fatalf("unexpected step doc session/perms: session=%d prev=%q canWrite=%v canManage=%v", len(doc.Session), doc.PreviousRunID, doc.CanWrite, doc.CanManage)
	}
	if len(doc.Frames) != 1 || len(doc.Events) == 0 {
		t.Fatalf("expected frames=1 and events>0, got frames=%d events=%d", len(doc.Frames), len(doc.Events))
	}

	pdig, ok := contract.StepPrefixDigest(doc, len(doc.Frames), len(doc.Commands), len(doc.Events))
	if !ok {
		t.Fatalf("StepPrefixDigest failed")
	}
	deltaURL := ts.URL + "/s/" + run2 + ".json?delta=1&pdig=" + url.QueryEscape(pdig) + "&fc=1&cc=0&ec=" + jsonNumber(len(doc.Events))
	dResp, err := http.Get(deltaURL)
	if err != nil || dResp.StatusCode != http.StatusOK {
		t.Fatalf("GET delta err=%v status=%v", err, dResp)
	}
	var deltaMap map[string]any
	_ = json.NewDecoder(dResp.Body).Decode(&deltaMap)
	dResp.Body.Close()
	if deltaMap["delta"] != true {
		t.Fatalf("expected delta=true response, got %+v", deltaMap)
	}

	// 4. Step comments (POST + DELETE) and frame/prompt/event annotations with If-Match optimistic locking.
	cmtResp, err := http.Post(ts.URL+"/s/"+run2+"/comments", "application/json", strings.NewReader(`{"text":"Looks fast!"}`))
	if err != nil || cmtResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /s/%s/comments err=%v status=%v", run2, err, cmtResp)
	}
	var cmtOut struct {
		Comment  contract.Comment   `json:"comment"`
		Comments []contract.Comment `json:"comments"`
	}
	_ = json.NewDecoder(cmtResp.Body).Decode(&cmtOut)
	cmtResp.Body.Close()
	if cmtOut.Comment.ID == "" || len(cmtOut.Comments) != 1 {
		t.Fatalf("unexpected comment response: %+v", cmtOut)
	}

	// Frame annotation without If-Match → 428; with If-Match: 0 → 200; stale If-Match: 0 → 412.
	annBody := `{"seq":1,"strokes":[],"notes":[{"x":0.5,"y":0.4,"text":"Check button alignment"}]}`
	req428, _ := http.NewRequest(http.MethodPut, ts.URL+"/s/"+run2+"/frames/1/annotations", strings.NewReader(annBody))
	r428, _ := http.DefaultClient.Do(req428)
	if r428.StatusCode != http.StatusPreconditionRequired {
		t.Fatalf("missing If-Match status=%d, want 428", r428.StatusCode)
	}
	r428.Body.Close()

	req200, _ := http.NewRequest(http.MethodPut, ts.URL+"/s/"+run2+"/frames/1/annotations", strings.NewReader(annBody))
	req200.Header.Set("If-Match", "0")
	r200, err := http.DefaultClient.Do(req200)
	if err != nil || r200.StatusCode != http.StatusOK || r200.Header.Get("ETag") != "1" {
		t.Fatalf("PUT annotation err=%v status=%v etag=%q", err, r200, r200.Header.Get("ETag"))
	}
	r200.Body.Close()

	req412, _ := http.NewRequest(http.MethodPut, ts.URL+"/s/"+run2+"/frames/1/annotations", strings.NewReader(annBody))
	req412.Header.Set("If-Match", "0")
	r412, _ := http.DefaultClient.Do(req412)
	if r412.StatusCode != http.StatusPreconditionFailed {
		t.Fatalf("stale If-Match status=%d, want 412", r412.StatusCode)
	}
	r412.Body.Close()

	// Verify annotation pin surfaces in GET /runs/{id}/feedback!
	fbResp, err := http.Get(ts.URL + "/runs/" + run2 + "/feedback")
	if err != nil || fbResp.StatusCode != http.StatusOK {
		t.Fatalf("GET feedback err=%v status=%v", err, fbResp)
	}
	var fb contract.FeedbackResponse
	_ = json.NewDecoder(fbResp.Body).Decode(&fb)
	fbResp.Body.Close()
	foundPin := false
	for _, it := range fb.Items {
		if it.Kind == "pin" && it.Comment == "Check button alignment" {
			foundPin = true
		}
	}
	if !foundPin {
		t.Fatalf("expected annotation pin in feedback items, got %+v", fb.Items)
	}

	// Delete comment.
	delReq, _ := http.NewRequest(http.MethodDelete, ts.URL+"/s/"+run2+"/comments/"+cmtOut.Comment.ID, nil)
	delResp, err := http.DefaultClient.Do(delReq)
	if err != nil || delResp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE comment err=%v status=%v", err, delResp)
	}
	delResp.Body.Close()

	// 5. Web Live Widget preferences & relative step_url/session_url in /app/live/snapshot.
	prefResp, err := http.Post(ts.URL+"/app/live/preferences", "application/json", strings.NewReader(`{"show_progress_bar":true,"ui_prefs":{"shotPopupSec":6}}`))
	if err != nil || prefResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /app/live/preferences err=%v status=%v", err, prefResp)
	}
	prefResp.Body.Close()

	snapResp, err := http.Get(ts.URL + "/app/live/snapshot")
	if err != nil || snapResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /app/live/snapshot err=%v status=%v", err, snapResp)
	}
	var snap LiveSnapshot
	_ = json.NewDecoder(snapResp.Body).Decode(&snap)
	snapResp.Body.Close()
	if snap.ShowProgressBar == nil || !*snap.ShowProgressBar {
		t.Fatalf("expected show_progress_bar=true in live snapshot, got %+v", snap.ShowProgressBar)
	}
	if len(snap.Agents) != 2 || !strings.HasPrefix(snap.Agents[0].StepURL, "/s/") || !strings.HasPrefix(snap.Agents[0].SessionURL, "/app/sessions/") || !strings.HasPrefix(snap.Agents[0].WebURL, "http://") {
		t.Fatalf("unexpected live snapshot URLs: %+v", snap.Agents)
	}

	// 6. Bulk delete form safely ignores external return_to and deletes session.
	noRedirectClient := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	form := url.Values{"id": {"sess-graph-1"}, "return_to": {"//evil.example/phish"}}
	formResp, err := noRedirectClient.PostForm(ts.URL+"/app/sessions/delete", form)
	if err != nil || formResp.StatusCode != http.StatusSeeOther || formResp.Header.Get("Location") != "/app/sessions" {
		t.Fatalf("POST /app/sessions/delete got err=%v status=%v loc=%q", err, formResp, formResp.Header.Get("Location"))
	}
	formResp.Body.Close()
	if _, err := srv.Store().GetRun(context.Background(), run2); err != ErrNotFound {
		t.Fatalf("expected run2 deleted with session, got err=%v", err)
	}
}

func jsonNumber(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func TestLocalServerDashboardHTMLJSONCSVAndIsolation(t *testing.T) {
	srv, err := New(Config{
		DataDir:   filepath.Join(t.TempDir(), "local"),
		RedactPII: true,
		Version:   "test",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer srv.Close()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	mustCreateRun := func(body string) string {
		t.Helper()
		resp, err := http.Post(ts.URL+"/runs", "application/json", strings.NewReader(body))
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("POST /runs err=%v status=%v", err, resp)
		}
		var out contract.CreateRunResponse
		_ = json.NewDecoder(resp.Body).Decode(&out)
		resp.Body.Close()
		return out.RunID
	}

	// Include a CSV formula-injection title on one run to verify CSV sanitization.
	run1 := mustCreateRun(`{"session_id":"dash-sess-1","session_title":"=CMD|Refactor checkout","prompt":"Refactor checkout service","hostname":"dev-mac","git_repo":"23step","git_branch":"main","screen_w":1280,"screen_h":720,"scale":1}`)
	run2 := mustCreateRun(`{"session_id":"dash-sess-1","session_title":"=CMD|Refactor checkout","previous_step":"` + run1 + `","prompt":"Run tests and verify build","is_background":true,"background_kind":"subagent","agent_name":"tester","hostname":"dev-mac","git_repo":"23step","git_branch":"main","screen_w":1280,"screen_h":720,"scale":1}`)

	// Post OTLP trace spans with token counts, model, harness, and tool calls.
	otlp := `{"resourceSpans":[{"resource":{"attributes":[{"key":"step23.run_id","value":{"stringValue":"` + run1 + `"}},{"key":"step23.session_id","value":{"stringValue":"dash-sess-1"}},{"key":"service.name","value":{"stringValue":"claude-code"}}]},"scopeSpans":[{"spans":[{"traceId":"aa11223344556677889900aabbcc1122","spanId":"1122334455661122","name":"generate_content claude-sonnet-4","startTimeUnixNano":"1733100000000000000","endTimeUnixNano":"1733100002500000000","attributes":[{"key":"gen_ai.operation.name","value":{"stringValue":"generate_content"}},{"key":"gen_ai.request.model","value":{"stringValue":"claude-sonnet-4"}},{"key":"gen_ai.usage.input_tokens","value":{"intValue":"1200"}},{"key":"gen_ai.usage.output_tokens","value":{"intValue":"300"}},{"key":"gen_ai.usage.cache_read.input_tokens","value":{"intValue":"800"}},{"key":"gen_ai.output.messages","value":{"stringValue":"[{\"role\":\"model\",\"parts\":[{\"type\":\"reasoning\",\"content\":\"Planning refactor\"},{\"type\":\"tool_call\",\"name\":\"EditFile\",\"arguments\":{\"path\":\"checkout.go\"}},{\"type\":\"text\",\"content\":\"Updated checkout\"}]}]"}}]}]}]}]}`
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/traces", strings.NewReader(otlp))
	req.Header.Set("Content-Type", "application/json")
	tResp, err := http.DefaultClient.Do(req)
	if err != nil || tResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /v1/traces err=%v status=%v", err, tResp)
	}
	tResp.Body.Close()

	// Record a frame with app name so Captured Applications populates.
	fResp, err := http.Post(ts.URL+"/runs/"+run1+"/frames", "application/json", strings.NewReader(`{"seq":1,"trigger":"click","ts":"2026-12-02T01:00:05Z","x":10,"y":10,"width":320,"height":180,"window_title":"Checkout","app":"Chrome","url":"http://127.0.0.1:3000"}`))
	if err != nil || fResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /frames err=%v status=%v", err, fResp)
	}
	fResp.Body.Close()

	// Finalize run1 and run2.
	for _, rid := range []string{run1, run2} {
		fin, err := http.Post(ts.URL+"/runs/"+rid+"/finalize", "application/json", strings.NewReader(`{"outcome":"completed"}`))
		if err != nil || fin.StatusCode != http.StatusOK {
			t.Fatalf("finalize %s err=%v status=%v", rid, err, fin)
		}
		fin.Body.Close()
	}

	// 1. HTML dashboard on /, /app, /app/dashboard, and /app/dashboard?range=7d.
	for _, p := range []string{"/", "/app", "/app/dashboard", "/app/dashboard?range=7d", "/app/dashboard?harness=claude-code"} {
		resp, err := http.Get(ts.URL + p)
		if err != nil {
			t.Fatalf("GET %s: %v", p, err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status=%d", p, resp.StatusCode)
		}
		html := string(b)
		for _, want := range []string{
			`<h1>Usage Dashboard</h1>`,
			`<a href="/app/dashboard" aria-current="page">Dashboard</a>`,
			`<a href="/app/sessions">Sessions</a>`,
			`<a href="/app/runs">Runs</a>`,
			`data-kpi="tokens"`,
			`data-kpi="sessions"`,
			`data-kpi="runs"`,
			`data-kpi="capture"`,
			`data-kpi="duration"`,
			`data-kpi="tooling"`,
			`data-trend-chart`,
			`data-chart-mode="sessions"`,
			`claude-sonnet-4`,
			`claude-code`,
			`EditFile`,
			`Chrome`,
			`Highest-Usage Sessions`,
			`Highest-Usage Runs`,
			localAssetURL("viewer.css"),
			localAssetURL("nav.js"),
			localAssetURL("runs.js"),
		} {
			if !strings.Contains(html, want) {
				t.Fatalf("GET %s missing %q", p, want)
			}
		}
		// Strictly assert zero Cloud-only UI leaked into local Dashboard.
		for _, forbidden := range []string{
			"Team &amp; Squad",
			"Org Quota",
			"Individual Leaderboard",
			"dash-plan-badge",
			"/app/marketplace",
			"/app/billing",
			"/app/brain",
			"tier-fill-org",
		} {
			if strings.Contains(html, forbidden) {
				t.Fatalf("GET %s leaked cloud-only token %q", p, forbidden)
			}
		}
	}

	// 2. JSON export.
	jResp, err := http.Get(ts.URL + "/app/dashboard?format=json")
	if err != nil || jResp.StatusCode != http.StatusOK {
		t.Fatalf("GET ?format=json err=%v status=%v", err, jResp)
	}
	var doc localDashboardDocument
	if err := json.NewDecoder(jResp.Body).Decode(&doc); err != nil {
		t.Fatalf("decode dashboard json: %v", err)
	}
	jResp.Body.Close()
	if doc.Focus.TotalSessions != 1 || doc.Focus.TotalRuns != 2 || doc.Focus.BackgroundRuns != 1 || doc.Focus.TotalTokens != 2300 {
		t.Fatalf("unexpected dashboard json rollup: %+v", doc.Focus)
	}
	if len(doc.Focus.Models) == 0 || doc.Focus.Models[0].Model != "claude-sonnet-4" {
		t.Fatalf("expected claude-sonnet-4 in models breakdown, got %+v", doc.Focus.Models)
	}
	if len(doc.Focus.Tools) == 0 || doc.Focus.Tools[0].Tool != "EditFile" {
		t.Fatalf("expected EditFile in tools breakdown, got %+v", doc.Focus.Tools)
	}

	// 3. CSV export + formula injection neutralization.
	cResp, err := http.Get(ts.URL + "/app/dashboard?format=csv")
	if err != nil || cResp.StatusCode != http.StatusOK {
		t.Fatalf("GET ?format=csv err=%v status=%v", err, cResp)
	}
	csvBytes, _ := io.ReadAll(cResp.Body)
	cResp.Body.Close()
	csvText := string(csvBytes)
	if !strings.Contains(csvText, "section,name,sessions,runs,steps,total_tokens") {
		t.Fatalf("CSV missing expected header:\n%s", csvText)
	}
	if !strings.Contains(csvText, "'=CMD|Refactor checkout") {
		t.Fatalf("CSV did not sanitize leading '=' formula cell:\n%s", csvText)
	}
}

func TestLocalServerSearchHighlighting(t *testing.T) {
	srv, err := New(Config{
		DataDir:   filepath.Join(t.TempDir(), "local"),
		RedactPII: true,
		Version:   "test",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer srv.Close()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	mustCreateRun := func(body string) string {
		t.Helper()
		resp, err := http.Post(ts.URL+"/runs", "application/json", strings.NewReader(body))
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("POST /runs err=%v status=%v", err, resp)
		}
		var out contract.CreateRunResponse
		_ = json.NewDecoder(resp.Body).Decode(&out)
		resp.Body.Close()
		return out.RunID
	}

	// Multi-run session: runA has term in prompt (with XSS chars to verify escaping); runB has term only in tool args.
	runA := mustCreateRun(`{"session_id":"sess-hl-1","session_title":"Checkout tax investigation","prompt":"Audit checkout tax calculation <script>alert(1)</script>","hostname":"dev-mac","screen_w":1280,"screen_h":720,"scale":1}`)
	runB := mustCreateRun(`{"session_id":"sess-hl-1","session_title":"Checkout tax investigation","previous_step":"` + runA + `","prompt":"Run smoke check","hostname":"dev-mac","screen_w":1280,"screen_h":720,"scale":1}`)
	// Unrelated session that should be filtered out.
	_ = mustCreateRun(`{"session_id":"sess-hl-other","session_title":"Unrelated docs update","prompt":"Update README badges","hostname":"dev-mac","screen_w":1280,"screen_h":720,"scale":1}`)

	// Add trace event on runB whose args contain "goreleaser-checksum" and "checkout tax".
	otlp := `{"resourceSpans":[{"resource":{"attributes":[{"key":"step23.run_id","value":{"stringValue":"` + runB + `"}},{"key":"step23.session_id","value":{"stringValue":"sess-hl-1"}}]},"scopeSpans":[{"spans":[{"traceId":"bb11223344556677889900aabbcc3344","spanId":"2233445566778899","name":"generate_content gemini-2.5-pro","startTimeUnixNano":"1733100000000000000","endTimeUnixNano":"1733100001000000000","attributes":[{"key":"gen_ai.operation.name","value":{"stringValue":"generate_content"}},{"key":"gen_ai.request.model","value":{"stringValue":"gemini-2.5-pro"}},{"key":"gen_ai.output.messages","value":{"stringValue":"[{\"role\":\"model\",\"parts\":[{\"type\":\"tool_call\",\"name\":\"Bash\",\"arguments\":{\"command\":\"verify goreleaser-checksum for checkout tax\"}}]}]"}}]}]}]}]}`
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/traces", strings.NewReader(otlp))
	req.Header.Set("Content-Type", "application/json")
	tResp, err := http.DefaultClient.Do(req)
	if err != nil || tResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /v1/traces err=%v status=%v", err, tResp)
	}
	tResp.Body.Close()

	getBody := func(p string) string {
		t.Helper()
		resp, err := http.Get(ts.URL + p)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s err=%v status=%v", p, err, resp)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return string(b)
	}

	// 1. /app/sessions?q=checkout+tax highlights session title, .session-search-hit, and per-run .session-run-hit, and excludes unrelated session.
	sessHTML := getBody("/app/sessions?q=" + url.QueryEscape(`"checkout tax"`))
	if !strings.Contains(sessHTML, `class="search-hit session-search-hit"`) || !strings.Contains(sessHTML, `<mark>checkout tax</mark>`) {
		t.Fatalf("expected highlighted .session-search-hit with <mark>checkout tax</mark>:\n%s", sessHTML)
	}
	if !strings.Contains(sessHTML, `class="session-run-hit"`) {
		t.Fatalf("expected per-run .session-run-hit highlight for multi-run session")
	}
	if strings.Contains(sessHTML, "Unrelated docs update") {
		t.Fatalf("unrelated session should be excluded by search query")
	}
	if strings.Contains(sessHTML, "<script>alert(1)</script>") {
		t.Fatalf("raw script tag must be HTML-escaped")
	}

	// 2. /app/sessions/{id}?q=goreleaser-checksum renders query bar + .search-hit <mark> from tool_call args!
	detailHTML := getBody("/app/sessions/sess-hl-1?q=goreleaser-checksum")
	if !strings.Contains(detailHTML, `class="session-detail-query-bar"`) || !strings.Contains(detailHTML, `<mark>goreleaser-checksum</mark>`) {
		t.Fatalf("expected query bar and <mark>goreleaser-checksum</mark> on session detail:\n%s", detailHTML)
	}

	// 3. /app/runs?q=goreleaser-checksum (Cards) & layout=list both highlight <mark>goreleaser-checksum</mark> and match tool args!
	runsCards := getBody("/app/runs?q=goreleaser-checksum")
	if !strings.Contains(runsCards, `class="search-hit"`) || !strings.Contains(runsCards, `<mark>goreleaser-checksum</mark>`) {
		t.Fatalf("expected .search-hit with <mark>goreleaser-checksum</mark> on runs cards:\n%s", runsCards)
	}
	runsList := getBody("/app/runs?layout=list&q=goreleaser-checksum")
	if !strings.Contains(runsList, `class="list-step-sub"`) || !strings.Contains(runsList, `<mark>goreleaser-checksum</mark>`) {
		t.Fatalf("expected .list-step-sub with <mark>goreleaser-checksum</mark> on runs list:\n%s", runsList)
	}

	// 4. Scope `in=prompts` excludes runs matching only in tool args, and negation `-smoke` excludes runB.
	promptsOnly := getBody("/app/runs?q=goreleaser-checksum&in=prompts")
	if strings.Contains(promptsOnly, runB) {
		t.Fatalf("in=prompts should not match term appearing only in tool_call args")
	}
	negated := getBody("/app/runs?q=" + url.QueryEscape(`"checkout tax" -smoke`))
	if !strings.Contains(negated, runA) || strings.Contains(negated, runB) {
		t.Fatalf("negation -smoke should keep runA (%s) and exclude runB (%s)", runA, runB)
	}
}

func TestLocalServerLiveSnapshotHarnessLinksAndHostname(t *testing.T) {
	t.Setenv("STEP23_HOSTNAME", "konrad-macbook.local")

	srv, err := New(Config{
		DataDir: filepath.Join(t.TempDir(), "local"),
		Version: "test",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer srv.Close()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	postRun := func(payload string) string {
		t.Helper()
		resp, err := http.Post(ts.URL+"/runs", "application/json", strings.NewReader(payload))
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("POST /runs err=%v status=%v", err, resp)
		}
		var out contract.CreateRunResponse
		_ = json.NewDecoder(resp.Body).Decode(&out)
		resp.Body.Close()
		return out.RunID
	}

	curRun := postRun(`{
		"screen_w":1280,"screen_h":720,"scale":1,
		"hostname":"konrad-macbook.local",
		"session_id":"cursor-agent-local-99",
		"conversation_id":"local-99",
		"session_title":"Cursor Local Fix",
		"workspace":"/Users/alice/my repo",
		"prompt":"Fix OAuth callback"
	}`)
	cdxRun := postRun(`{
		"screen_w":1280,"screen_h":720,"scale":1,
		"hostname":"remote-linux-vm",
		"session_id":"codex-agent-019aaabbb-1111",
		"conversation_id":"019aaabbb-1111",
		"session_title":"Codex Remote Migration",
		"workspace":"/home/ubuntu/service",
		"prompt":"Audit locks"
	}`)
	claudeRun := postRun(`{
		"screen_w":1280,"screen_h":720,"scale":1,
		"hostname":"konrad-macbook",
		"session_id":"claude-agent-550e8400-e29b-41d4-a716-446655440000",
		"conversation_id":"550e8400-e29b-41d4-a716-446655440000",
		"session_title":"Claude Code Terminal",
		"workspace":"/Users/alice/app",
		"prompt":"Add live harness link"
	}`)
	cdpRun := postRun(`{
		"screen_w":1280,"screen_h":720,"scale":1,
		"hostname":"konrad-macbook",
		"session_id":"browser-capture-1",
		"source":"cdp",
		"workspace":"/Users/alice/app",
		"prompt":"Capture screenshot"
	}`)

	// Attach OTLP trace with gemini-cli harness on a fifth run to verify trace-inferred harness resolution.
	gemRun := postRun(`{
		"screen_w":1280,"screen_h":720,"scale":1,
		"hostname":"konrad-macbook",
		"session_id":"gem-cli-1",
		"conversation_id":"gem-conv-55",
		"workspace":"/Users/alice/cli-app",
		"prompt":"Audit Dockerfile"
	}`)
	otlp := `{"resourceSpans":[{"resource":{"attributes":[{"key":"step23.run_id","value":{"stringValue":"` + gemRun + `"}},{"key":"gen_ai.client.name","value":{"stringValue":"gemini-cli"}}]},"scopeSpans":[{"spans":[{"traceId":"cc11223344556677889900aabbcc3344","spanId":"33445566778899aa","name":"gen_ai.client.hook.afterAgentThought","startTimeUnixNano":"1733100000000000000","endTimeUnixNano":"1733100001000000000","attributes":[{"key":"gen_ai.client.name","value":{"stringValue":"gemini-cli"}},{"key":"gen_ai.output.messages","value":{"stringValue":"Reading Dockerfile"}}]}]}]}]}`
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/traces", strings.NewReader(otlp))
	req.Header.Set("Content-Type", "application/json")
	tResp, err := http.DefaultClient.Do(req)
	if err != nil || tResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /v1/traces err=%v status=%v", err, tResp)
	}
	tResp.Body.Close()

	snapResp, err := http.Get(ts.URL + "/app/live/snapshot")
	if err != nil || snapResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /app/live/snapshot err=%v status=%v", err, snapResp)
	}
	var snap LiveSnapshot
	if err := json.NewDecoder(snapResp.Body).Decode(&snap); err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}
	snapResp.Body.Close()

	if snap.LocalHostname != "konrad-macbook.local" {
		t.Fatalf("LocalHostname = %q, want %q", snap.LocalHostname, "konrad-macbook.local")
	}

	byID := make(map[string]LiveAgent, len(snap.Agents))
	for _, a := range snap.Agents {
		byID[a.RunID] = a
	}

	if a := byID[curRun]; a.HarnessID != "cursor" || a.HarnessURL != "cursor://file/Users/alice/my%20repo" || a.HarnessScope != "local" || a.Workspace != "/Users/alice/my repo" || a.ConversationID != "local-99" {
		t.Fatalf("unexpected Cursor local LiveAgent: %+v", a)
	}
	if a := byID[cdxRun]; a.HarnessID != "codex" || a.HarnessURL != "codex://threads/019aaabbb-1111" || !strings.Contains(a.HarnessCLI, "codex resume 019aaabbb-1111") || a.Hostname != "remote-linux-vm" {
		t.Fatalf("unexpected Codex local LiveAgent: %+v", a)
	}
	if a := byID[claudeRun]; a.HarnessID != "claude" || a.HarnessURL != "claude://" || !strings.Contains(a.HarnessCLI, "claude --resume 550e8400-e29b-41d4-a716-446655440000") {
		t.Fatalf("unexpected Claude local LiveAgent: %+v", a)
	}
	if a := byID[gemRun]; a.HarnessID != "gemini-cli" || a.HarnessURL != "" || !strings.Contains(a.HarnessCLI, "gemini --resume gem-conv-55") {
		t.Fatalf("unexpected Gemini CLI local LiveAgent: %+v", a)
	}
	if a := byID[cdpRun]; a.HarnessID != "" || a.HarnessURL != "" || a.HarnessCLI != "" {
		t.Fatalf("non-harness CDP run should have empty harness link fields, got %+v", a)
	}
}

func TestLocalServerOpenHarnessEndpoint(t *testing.T) {
	srv, err := New(Config{
		DataDir: filepath.Join(t.TempDir(), "local"),
		Version: "test",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer srv.Close()

	var opened []string
	srv.openHarnessURL = func(_ context.Context, safeURL string) error {
		opened = append(opened, safeURL)
		return nil
	}

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. Valid same-origin loopback harness URL launches cleanly.
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/live/open-harness", strings.NewReader(`{"url":"cursor://file/Users/alice/repo"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", ts.URL)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("valid open-harness err=%v status=%v", err, resp)
	}
	resp.Body.Close()
	if len(opened) != 1 || opened[0] != "cursor://file/Users/alice/repo" {
		t.Fatalf("expected opener called once with cursor URI, got %+v", opened)
	}

	// 2. Disallowed URL schemes are rejected with 400.
	for _, bad := range []string{"javascript:alert(1)", "file:///etc/passwd", "https://evil.example.com/x"} {
		badReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/live/open-harness", strings.NewReader(`{"url":"`+bad+`"}`))
		badReq.Header.Set("Content-Type", "application/json")
		badResp, err := http.DefaultClient.Do(badReq)
		if err != nil || badResp.StatusCode != http.StatusBadRequest {
			t.Fatalf("bad url %q: expected 400, got err=%v status=%v", bad, err, badResp)
		}
		badResp.Body.Close()
	}

	// 3. Cross-origin / cross-site CSRF requests are rejected with 403.
	csrfReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/live/open-harness", strings.NewReader(`{"url":"antigravity://"}`))
	csrfReq.Header.Set("Content-Type", "application/json")
	csrfReq.Header.Set("Origin", "https://evil.example.com")
	csrfResp, err := http.DefaultClient.Do(csrfReq)
	if err != nil || csrfResp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin request expected 403, got err=%v status=%v", err, csrfResp)
	}
	csrfResp.Body.Close()

	// 4. Non-loopback RemoteAddr is rejected with 403.
	rec := httptest.NewRecorder()
	lanReq := httptest.NewRequest(http.MethodPost, "/app/live/open-harness", strings.NewReader(`{"url":"antigravity://"}`))
	lanReq.RemoteAddr = "192.168.1.50:54321"
	srv.Handler().ServeHTTP(rec, lanReq)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-loopback request expected 403, got %d", rec.Code)
	}

	if len(opened) != 1 {
		t.Fatalf("rejected requests must never invoke opener, got %+v", opened)
	}
}

func TestRefineLocalHarnessLinkAntigravityStores(t *testing.T) {
	home := t.TempDir()
	for _, rel := range []string{
		filepath.Join(".gemini", "antigravity", "brain", "conv-app-brain"),
		filepath.Join(".gemini", "antigravity", "conversations"),
		filepath.Join(".gemini", "antigravity-ide", "brain", "conv-ide-1"),
		filepath.Join(".gemini", "antigravity-cli", "conversations"),
	} {
		if err := os.MkdirAll(filepath.Join(home, rel), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", rel, err)
		}
	}
	// App conversation with only conversations/<id>.db (before brain dir exists)
	if err := os.WriteFile(filepath.Join(home, ".gemini", "antigravity", "conversations", "conv-app-db.db"), []byte("db"), 0o600); err != nil {
		t.Fatal(err)
	}
	// CLI conversation with only conversations/<id>.db
	if err := os.WriteFile(filepath.Join(home, ".gemini", "antigravity-cli", "conversations", "conv-cli-db.db"), []byte("db"), 0o600); err != nil {
		t.Fatal(err)
	}

	// App conversation (even if caller passed a stale CLI command) clears CLI and opens antigravity://c/<id>.
	staleApp := contract.LiveHarnessLink{
		ID:    "antigravity",
		Label: "Antigravity",
		URL:   "antigravity://",
		CLI:   "cd '/Users/alice/repo' && agy --conversation conv-app-brain",
		Scope: "local",
	}
	gotApp := refineLocalHarnessLinkInHome(staleApp, "conv-app-brain", "/Users/alice/repo", home)
	if gotApp.URL != "antigravity://c/conv-app-brain" || gotApp.Label != "Antigravity" || gotApp.CLI != "" {
		t.Fatalf("app brain refined = %+v, want antigravity://c/conv-app-brain with empty CLI", gotApp)
	}

	// App DB-only conversation also clears CLI and routes to antigravity://c/<id>.
	gotAppDB := refineLocalHarnessLinkInHome(
		contract.ResolveLiveHarnessLink("gemini", "", "conv-app-db", "/Users/alice/repo", true),
		"conv-app-db", "/Users/alice/repo", home,
	)
	if gotAppDB.URL != "antigravity://c/conv-app-db" || gotAppDB.CLI != "" {
		t.Fatalf("app db refined = %+v, want antigravity://c/conv-app-db with empty CLI", gotAppDB)
	}

	// IDE conversation routes to antigravity-ide://google.google-antigravity/open-conversation?... with empty CLI.
	gotIDE := refineLocalHarnessLinkInHome(
		contract.ResolveLiveHarnessLink("gemini", "", "conv-ide-1", "/Users/alice/repo", true),
		"conv-ide-1", "/Users/alice/repo", home,
	)
	wantIDEURL := "antigravity-ide://google.google-antigravity/open-conversation?cascadeId=conv-ide-1&path=%2Fc%2Fconv-ide-1"
	if gotIDE.URL != wantIDEURL || gotIDE.Label != "Antigravity IDE" || gotIDE.CLI != "" {
		t.Fatalf("ide refined = %+v, want %s with empty CLI", gotIDE, wantIDEURL)
	}

	// CLI conversation (detected via conversations/<id>.db) gets Antigravity CLI resume command and no desktop URI.
	gotCLI := refineLocalHarnessLinkInHome(
		contract.ResolveLiveHarnessLink("gemini", "", "conv-cli-db", "/Users/alice/repo", true),
		"conv-cli-db", "/Users/alice/repo", home,
	)
	wantCLI := "cd '/Users/alice/repo' && agy --conversation conv-cli-db"
	if gotCLI.URL != "" || gotCLI.Label != "Antigravity CLI" || gotCLI.CLI != wantCLI {
		t.Fatalf("cli refined = %+v, want empty URL and CLI=%q", gotCLI, wantCLI)
	}
}
