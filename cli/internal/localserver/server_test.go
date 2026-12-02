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
		resp.Body.Close()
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
