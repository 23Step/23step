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
