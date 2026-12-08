package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/client"
	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
	"github.com/23Step/23step/cli/pkg/upload"
)

func newPerfTestServer(t *testing.T) (*httptest.Server, *Server) {
	t.Helper()
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail:   testOwner,
		GoogleClient: "test-client.apps.googleusercontent.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })
	return ts, srv
}

func extractStepDataJSON(t *testing.T, htmlBody string) ([]byte, contract.StepDocument) {
	t.Helper()
	const startTag = `<script id="step-data" type="application/json">`
	s := strings.Index(htmlBody, startTag)
	if s < 0 {
		t.Fatalf("missing #step-data script tag in HTML")
	}
	rest := htmlBody[s+len(startTag):]
	e := strings.Index(rest, `</script>`)
	if e < 0 {
		t.Fatalf("unterminated #step-data script tag in HTML")
	}
	raw := []byte(rest[:e])
	var doc contract.StepDocument
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal #step-data: %v", err)
	}
	return raw, doc
}

func TestTrimStepDocForHTMLAndTraceHydration(t *testing.T) {
	ts, srv := newPerfTestServer(t)
	runID, shareID := seedStep(t, ts)

	// Mark run finalized & public so anonymous visitors can view it.
	patchRes := sessionReq(t, http.MethodPatch, ts.URL+"/s/"+shareID, `{"visibility":"public"}`, testOwner)
	if patchRes.StatusCode != http.StatusOK {
		t.Fatalf("patch public failed: %d %s", patchRes.StatusCode, readBody(t, patchRes))
	}
	patchRes.Body.Close()

	// Seed bulky trace events + narrative events + annotated event + ask tool event.
	bigContent := strings.Repeat("const line = 'payload_data_0123456789';\n", 450) // ~18 KB
	bigResult := strings.Repeat("output row 0123456789 abcdefghijklmnopqrstuvwxyz\n", 500) // ~24 KB
	writeArgsBytes, _ := json.Marshal(map[string]any{
		"Content": bigContent,
		"Path":    "/workspace/internal/api/step.go",
	})
	askArgsBytes, _ := json.Marshal(map[string]any{
		"question": strings.Repeat("Clarify design choice? ", 40),
	})

	events := []tenant.TraceEvent{
		{
			ID: "ev-prompt", RunID: runID, Kind: "user_prompt", Ts: "2026-12-01T10:00:01Z", TsUnix: 1796119201,
			Text: "Optimize the public demo step page so it loads fast.",
		},
		{
			ID: "ev-thought", RunID: runID, Kind: "thought", Ts: "2026-12-01T10:00:02Z", TsUnix: 1796119202,
			Text: strings.Repeat("Thinking carefully about payload size. ", 40),
		},
		{
			ID: "ev-ask", RunID: runID, Kind: "tool_call", ToolName: "ask_user_question", Ts: "2026-12-01T10:00:03Z", TsUnix: 1796119203,
			Args: string(askArgsBytes),
		},
		{
			ID: "ev-annotated", RunID: runID, Kind: "tool_result", ToolName: "read_file", Ts: "2026-12-01T10:00:04Z", TsUnix: 1796119204,
			Result: bigResult,
		},
	}
	for i := 0; i < 8; i++ {
		events = append(events,
			tenant.TraceEvent{
				ID: fmt.Sprintf("ev-call-%d", i), RunID: runID, Kind: "tool_call", ToolName: "write_file",
				Ts: fmt.Sprintf("2026-12-01T10:00:%02dZ", 10+i*2), TsUnix: int64(1796119210 + i*2),
				Args: string(writeArgsBytes),
			},
			tenant.TraceEvent{
				ID: fmt.Sprintf("ev-res-%d", i), RunID: runID, Kind: "tool_result", ToolName: "read_file",
				Ts: fmt.Sprintf("2026-12-01T10:00:%02dZ", 11+i*2), TsUnix: int64(1796119211 + i*2),
				Result: bigResult,
			},
		)
	}
	ctx := context.Background()
	caller, err := srv.accounts.ResolveKey(ctx, testToken)
	if err != nil {
		t.Fatalf("ResolveKey: %v", err)
	}
	if err := srv.accounts.InsertTraceEvents(ctx, caller, events); err != nil {
		t.Fatalf("InsertTraceEvents: %v", err)
	}

	// Add an annotation to ev-annotated so it must NOT be trimmed in HTML.
	annReq, err := http.NewRequest(http.MethodPut, ts.URL+"/s/"+shareID+"/events/ev-annotated/annotations", strings.NewReader(`{"comment":"Keep exact text offsets","strokes":[],"notes":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	annReq.Header.Set("Content-Type", "application/json")
	annReq.Header.Set("If-Match", `"0"`)
	sum := sha256.Sum256([]byte("step23-session:" + testToken))
	annReq.AddCookie(&http.Cookie{Name: sessionCookie, Value: signSession(sum[:], testOwner, time.Now().Add(time.Hour))})
	annRes, err := http.DefaultClient.Do(annReq)
	if err != nil {
		t.Fatal(err)
	}
	if annRes.StatusCode != http.StatusOK {
		t.Fatalf("annotate ev-annotated: %d %s", annRes.StatusCode, readBody(t, annRes))
	}
	annRes.Body.Close()

	// 1. Fetch HTML as anonymous public visitor.
	htmlRes := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shareID, "", "")
	htmlBody := readBody(t, htmlRes)
	if htmlRes.StatusCode != http.StatusOK {
		t.Fatalf("GET /s/%s HTML status %d: %s", shareID, htmlRes.StatusCode, htmlBody)
	}
	inlineRaw, htmlDoc := extractStepDataJSON(t, htmlBody)

	// 2. Fetch full .json and .md and verify they stay untrimmed with sheets intact.
	jsonRes := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shareID+".json", "", "")
	jsonBody := readBody(t, jsonRes)
	if jsonRes.StatusCode != http.StatusOK {
		t.Fatalf("GET /s/%s.json status %d", shareID, jsonRes.StatusCode)
	}
	var fullDoc contract.StepDocument
	if err := json.Unmarshal([]byte(jsonBody), &fullDoc); err != nil {
		t.Fatalf("unmarshal full .json: %v", err)
	}
	if len(fullDoc.Sheets) == 0 {
		t.Fatalf("expected full .json to keep sheets populated")
	}
	if fullDoc.EventsDeferred {
		t.Fatalf("expected full .json not to defer events")
	}

	mdRes := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shareID+".md", "", "")
	mdBody := readBody(t, mdRes)
	if mdRes.StatusCode != http.StatusOK || !strings.Contains(mdBody, "/sheets/1") {
		t.Fatalf("GET /s/%s.md missing sheet link: %d", shareID, mdRes.StatusCode)
	}

	// 3. Assert dramatic inline #step-data size reduction and field invariants.
	if len(htmlDoc.Sheets) != 0 {
		t.Fatalf("expected HTML #step-data to omit sheets, got %d", len(htmlDoc.Sheets))
	}
	if !htmlDoc.EventsDeferred {
		t.Fatalf("expected HTML #step-data events_deferred=true")
	}
	if len(inlineRaw)*4 >= len(jsonBody) {
		t.Fatalf("expected inline #step-data (%d B) to be <25%% of full JSON (%d B)", len(inlineRaw), len(jsonBody))
	}
	t.Logf("HTML #step-data=%d B vs full .json=%d B (%.1f%% reduction)", len(inlineRaw), len(jsonBody), 100.0*(1.0-float64(len(inlineRaw))/float64(len(jsonBody))))
	for _, f := range htmlDoc.Frames {
		if f.SHA256 != "" || f.PHash != "" || f.DOMSnapshot != "" {
			t.Fatalf("expected HTML frame hashes/dom_snapshot stripped, got sha=%q phash=%q dom=%q", f.SHA256, f.PHash, f.DOMSnapshot)
		}
	}

	byID := map[string]contract.TraceEvent{}
	for _, ev := range htmlDoc.Events {
		byID[ev.ID] = ev
	}
	if byID["ev-thought"].Text != events[1].Text {
		t.Fatalf("thought event should remain intact")
	}
	if byID["ev-ask"].ArgsDeferred || byID["ev-ask"].Args != string(askArgsBytes) {
		t.Fatalf("ask_user_question args should remain intact")
	}
	if byID["ev-annotated"].ResultDeferred || byID["ev-annotated"].Result != bigResult {
		t.Fatalf("annotated tool_result should remain intact")
	}
	trimmedCall := byID["ev-call-0"]
	if !trimmedCall.ArgsDeferred || trimmedCall.ArgsBytes != len(writeArgsBytes) {
		t.Fatalf("expected ev-call-0 args deferred with bytes=%d, got deferred=%v bytes=%d", len(writeArgsBytes), trimmedCall.ArgsDeferred, trimmedCall.ArgsBytes)
	}
	var parsedSlim map[string]any
	if err := json.Unmarshal([]byte(trimmedCall.Args), &parsedSlim); err != nil {
		t.Fatalf("expected trimmed JSON args to stay valid JSON, got %v (%q)", err, trimmedCall.Args)
	}
	if parsedSlim["Path"] != "/workspace/internal/api/step.go" {
		t.Fatalf("expected trimmed JSON args to preserve Path key, got %v", parsedSlim["Path"])
	}
	trimmedRes := byID["ev-res-0"]
	if !trimmedRes.ResultDeferred || trimmedRes.ResultBytes != len(bigResult) || len(trimmedRes.Result) > htmlToolPreviewMaxBytes {
		t.Fatalf("unexpected trimmed result: deferred=%v bytes=%d len=%d", trimmedRes.ResultDeferred, trimmedRes.ResultBytes, len(trimmedRes.Result))
	}

	// 4. StepPrefixDigest must match between trimmed HTML doc and full server doc!
	htmlPdig, ok1 := contract.StepPrefixDigest(htmlDoc, len(htmlDoc.Frames), len(htmlDoc.Commands), len(htmlDoc.Events))
	fullPdig, ok2 := contract.StepPrefixDigest(fullDoc, len(fullDoc.Frames), len(fullDoc.Commands), len(fullDoc.Events))
	if !ok1 || !ok2 || htmlPdig != fullPdig {
		t.Fatalf("StepPrefixDigest mismatch: html=%q (%v) vs full=%q (%v)", htmlPdig, ok1, fullPdig, ok2)
	}

	// 5. Hydrate single event by ID.
	oneRes := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shareID+"/trace-events/ev-call-0", "", "")
	oneBody := readBody(t, oneRes)
	if oneRes.StatusCode != http.StatusOK {
		t.Fatalf("GET single trace-event status %d: %s", oneRes.StatusCode, oneBody)
	}
	var onePayload traceEventPayloadItem
	if err := json.Unmarshal([]byte(oneBody), &onePayload); err != nil {
		t.Fatalf("unmarshal single trace-event: %v", err)
	}
	if onePayload.ID != "ev-call-0" || onePayload.Args != string(writeArgsBytes) {
		t.Fatalf("hydrated ev-call-0 args mismatch (got len %d, want %d)", len(onePayload.Args), len(writeArgsBytes))
	}
	missRes := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shareID+"/trace-events/does-not-exist", "", "")
	missRes.Body.Close()
	if missRes.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown event ID, got %d", missRes.StatusCode)
	}

	// 6. Hydrate all events in bulk.
	allRes := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shareID+"/trace-events", "", "")
	allBody := readBody(t, allRes)
	if allRes.StatusCode != http.StatusOK {
		t.Fatalf("GET bulk trace-events status %d: %s", allRes.StatusCode, allBody)
	}
	var bulk struct {
		Events []traceEventPayloadItem `json:"events"`
	}
	if err := json.Unmarshal([]byte(allBody), &bulk); err != nil {
		t.Fatalf("unmarshal bulk trace-events: %v", err)
	}
	foundRes0 := false
	for _, it := range bulk.Events {
		if it.ID == "ev-res-0" && it.Result == bigResult {
			foundRes0 = true
		}
	}
	if !foundRes0 {
		t.Fatalf("bulk trace-events did not return full ev-res-0 result")
	}

	// 7. Fail-closed authorization when visibility returns to private.
	privRes := sessionReq(t, http.MethodPatch, ts.URL+"/s/"+shareID, `{"visibility":"private"}`, testOwner)
	privRes.Body.Close()
	if privRes.StatusCode != http.StatusOK {
		t.Fatalf("patch private failed: %d", privRes.StatusCode)
	}
	anonAll := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shareID+"/trace-events", "", "")
	anonAll.Body.Close()
	if anonAll.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on private bulk trace-events for anon, got %d", anonAll.StatusCode)
	}
	anonOne := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shareID+"/trace-events/ev-call-0", "", "")
	anonOne.Body.Close()
	if anonOne.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on private single trace-event for anon, got %d", anonOne.StatusCode)
	}
	ownerOne := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shareID+"/trace-events/ev-call-0", "", testOwner)
	ownerOne.Body.Close()
	if ownerOne.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on private single trace-event for owner, got %d", ownerOne.StatusCode)
	}
}

func TestPublicViewerAndSessionConversionUX(t *testing.T) {
	ts, _ := newPerfTestServer(t)

	// Create a run with an explicit session_id so /app/sessions/{sessionID} resolves.
	const sessionID = "sess-public-demo-1"
	runRes := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1440,"screen_h":900,"scale":1,"run_name":"Public Demo Run","session_id":"`+sessionID+`","prompt":"Demo prompt"}`)
	var created contract.CreateRunResponse
	if err := decodeJSON(t, runRes, &created); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	shareRes := authed(t, ts, http.MethodPost, "/runs/"+created.RunID+"/share", "")
	var shared contract.ShareResponse
	if err := decodeJSON(t, shareRes, &shared); err != nil {
		t.Fatalf("createShare: %v", err)
	}
	shareID := shared.ShareID

	// Make step public so anonymous visitors can view /s/{shareID} and /app/sessions/{sessionID}.
	patchRes := sessionReq(t, http.MethodPatch, ts.URL+"/s/"+shareID, `{"visibility":"public"}`, testOwner)
	patchRes.Body.Close()
	if patchRes.StatusCode != http.StatusOK {
		t.Fatalf("patch public failed: %d", patchRes.StatusCode)
	}

	// 1. Anonymous public /s/{id} gets clean public topbar + Start free + banner, no internal app nav clutter.
	anonStep := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shareID, "", "")
	anonBody := readBody(t, anonStep)
	if anonStep.StatusCode != http.StatusOK {
		t.Fatalf("anon public step status %d", anonStep.StatusCode)
	}
	for _, want := range []string{
		`public-viewer-topbar`,
		`href="https://23step.com"`,
		`href="https://23step.com/pricing"`,
		`href="/auth/start"`,
		`Start free`,
		`id="public-demo-banner"`,
	} {
		if !strings.Contains(anonBody, want) {
			t.Fatalf("anon public /s/%s missing %q", shareID, want)
		}
	}
	for _, unwanted := range []string{
		`href="/app/dashboard"`,
		`href="/app/brain"`,
		`href="/app/settings"`,
	} {
		if strings.Contains(anonBody, unwanted) {
			t.Fatalf("anon public /s/%s unexpectedly rendered auth-gated nav %q", shareID, unwanted)
		}
	}

	// 2. Signed-in owner still sees full app nav and NO public conversion banner.
	ownerStep := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shareID, "", testOwner)
	ownerBody := readBody(t, ownerStep)
	if ownerStep.StatusCode != http.StatusOK {
		t.Fatalf("owner step status %d", ownerStep.StatusCode)
	}
	if strings.Contains(ownerBody, `id="public-demo-banner"`) || strings.Contains(ownerBody, `public-viewer-topbar`) {
		t.Fatalf("signed-in owner should not see public demo banner or public-viewer-topbar")
	}
	if !strings.Contains(ownerBody, `href="/app/dashboard"`) {
		t.Fatalf("signed-in owner missing app nav")
	}

	// 3. Anonymous public /app/sessions/{id} gets public topbar + banner and non-link chips.
	anonSess := sessionReq(t, http.MethodGet, ts.URL+"/app/sessions/"+sessionID, "", "")
	anonSessBody := readBody(t, anonSess)
	if anonSess.StatusCode != http.StatusOK {
		t.Fatalf("anon public session status %d: %s", anonSess.StatusCode, anonSessBody)
	}
	for _, want := range []string{
		`public-topbar`,
		`Start free`,
		`id="public-demo-banner"`,
		`Public session replay`,
	} {
		if !strings.Contains(anonSessBody, want) {
			t.Fatalf("anon public session missing %q", want)
		}
	}
	for _, unwanted := range []string{
		`← All sessions`,
		`Open in Runs table`,
		`href="/app/sessions?`,
	} {
		if strings.Contains(anonSessBody, unwanted) {
			t.Fatalf("anon public session unexpectedly rendered auth-gated link %q", unwanted)
		}
	}

	// 4. Signed-out /app/brain redirects cleanly to /auth/start?next=%2Fapp%2Fbrain (Item 2 check).
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/brain", nil)
	req.Header.Set("Accept", "text/html")
	cl := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	brainRes, err := cl.Do(req)
	if err != nil {
		t.Fatalf("GET /app/brain: %v", err)
	}
	brainRes.Body.Close()
	if brainRes.StatusCode != http.StatusFound || !strings.HasSuffix(brainRes.Header.Get("Location"), "/auth/start?next=%2Fapp%2Fbrain") {
		t.Fatalf("GET /app/brain signed-out = %d Location=%q, want 302 ending in /auth/start?next=%%2Fapp%%2Fbrain", brainRes.StatusCode, brainRes.Header.Get("Location"))
	}

	// 5. Private gate (401) uses direct /auth/google/start and NO broken GSI accounts.google.com/gsi/client.
	privPatch := sessionReq(t, http.MethodPatch, ts.URL+"/s/"+shareID, `{"visibility":"private"}`, testOwner)
	privPatch.Body.Close()
	gateRes := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shareID, "", "")
	gateBody := readBody(t, gateRes)
	if gateRes.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 gate on private step, got %d", gateRes.StatusCode)
	}
	if strings.Contains(gateBody, "accounts.google.com/gsi/client") {
		t.Fatalf("private gate still embeds broken GSI client script")
	}
	if !strings.Contains(gateBody, "/auth/start?next=") && !strings.Contains(gateBody, "/auth/google/start?next=") {
		t.Fatalf("private gate missing direct OAuth button")
	}
	// 6. Signed-in outsider hitting 403 private step gets switch=1 direct OAuth switch link.
	switchRes := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shareID, "", "outsider@other.test")
	switchBody := readBody(t, switchRes)
	if switchRes.StatusCode != http.StatusForbidden || !strings.Contains(switchBody, "/auth/google/start?next=") || !strings.Contains(switchBody, "&switch=1") {
		t.Fatalf("403 switch gate = %d missing switch=1 OAuth link", switchRes.StatusCode)
	}
}

func TestPublicDemoBrowserHydrationAndLeanPreload(t *testing.T) {
	requireChrome(t)

	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail:   testOwner,
		GoogleClient: "test-client.apps.googleusercontent.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	var thumbHits atomic.Int64
	var singleHydrateHits atomic.Int64
	var bulkHydrateHits atomic.Int64
	baseHandler := srv.Handler()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			switch {
			case strings.Contains(r.URL.Path, "/thumb/"):
				thumbHits.Add(1)
			case strings.Contains(r.URL.Path, "/trace-events/"):
				singleHydrateHits.Add(1)
			case strings.HasSuffix(r.URL.Path, "/trace-events"):
				bulkHydrateHits.Add(1)
			}
		}
		baseHandler.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)

	ctx := context.Background()
	cl := client.New(ts.URL, testToken)
	created, err := cl.CreateRun(ctx, contract.CreateRunRequest{
		RunName: "Fast Public Demo Browser Test",
		ScreenW: 1280,
		ScreenH: 800,
		Scale:   1,
		Prompt:  "Verify fast demo load, on-demand hydration, lean preloading, and clean public conversion UX.",
	})
	if err != nil {
		t.Fatalf("CreateRun: %v", err)
	}

	// Upload 35 distinct screenshot frames so we can verify initial paused load (at the last frame,
	// with bottom viewport lazy thumbs + wrap-around Play buffer) does NOT eagerly fetch all 35 thumbnails.
	up, err := upload.New(cl, created.RunID, t.TempDir())
	if err != nil {
		t.Fatalf("upload.New: %v", err)
	}
	baseTS := time.Date(2026, 12, 1, 11, 0, 0, 0, time.UTC)
	for seq := 1; seq <= 35; seq++ {
		im := image.NewNRGBA(image.Rect(0, 0, 160, 100))
		for y := 0; y < 100; y++ {
			for x := 0; x < 160; x++ {
				im.SetNRGBA(x, y, color.NRGBA{
					R: uint8((x + seq*23) & 0xff),
					G: uint8((y + seq*41) & 0xff),
					B: uint8(60 + (seq*19)%170),
					A: 255,
				})
			}
		}
		var buf bytes.Buffer
		if err := png.Encode(&buf, im); err != nil {
			t.Fatal(err)
		}
		rawPNG := buf.Bytes()
		fp, _, thumb, err := contract.AnalyzeFramePNG(rawPNG, contract.ImageFingerprint{}, false)
		if err != nil {
			t.Fatal(err)
		}
		up.Submit(upload.Item{
			Frame: contract.Frame{
				Seq:         seq,
				Trigger:     contract.TriggerTimer,
				Ts:          baseTS.Add(time.Duration(seq) * time.Second).Format(time.RFC3339Nano),
				WindowTitle: fmt.Sprintf("Demo Frame %d", seq),
				App:         "Chrome",
				URL:         fmt.Sprintf("https://23step.com/demo/%d", seq),
				Width:       fp.Width,
				Height:      fp.Height,
				SHA256:      fp.SHA256,
				PHash:       fp.PHash,
			},
			PNG:   rawPNG,
			Thumb: thumb,
		})
	}
	if err := up.Drain(ctx); err != nil {
		t.Fatalf("upload.Drain: %v", err)
	}

	// Insert bulky deferred tool_result events with unique tail sentinels far beyond 512 bytes.
	tailClickSentinel := "HYDRATED_CLICK_TAIL_SENTINEL_9942"
	tailSearchSentinel := "HYDRATED_SEARCH_TAIL_SENTINEL_7731"
	caller, err := srv.accounts.ResolveKey(ctx, testToken)
	if err != nil {
		t.Fatalf("ResolveKey: %v", err)
	}
	if err := srv.accounts.InsertTraceEvents(ctx, caller, []tenant.TraceEvent{
		{
			ID: "ev-click-hydrate", RunID: created.RunID, Kind: "tool_result", ToolName: "read_file",
			Ts:     baseTS.Add(12*time.Second + 500*time.Millisecond).Format(time.RFC3339Nano),
			TsUnix: baseTS.Add(12 * time.Second).Unix(),
			Result: strings.Repeat("header log line 0123456789\n", 600) + "\n" + tailClickSentinel,
		},
		{
			ID: "ev-search-hydrate", RunID: created.RunID, Kind: "tool_result", ToolName: "run_command",
			Ts:     baseTS.Add(13*time.Second + 500*time.Millisecond).Format(time.RFC3339Nano),
			TsUnix: baseTS.Add(13 * time.Second).Unix(),
			Result: strings.Repeat("build output line abcdefgh\n", 600) + "\n" + tailSearchSentinel,
		},
	}); err != nil {
		t.Fatalf("InsertTraceEvents: %v", err)
	}
	finRes := authed(t, ts, http.MethodPost, "/runs/"+created.RunID+"/finalize", "{}")
	finRes.Body.Close()
	if finRes.StatusCode != http.StatusOK {
		t.Fatalf("finalize run status = %d", finRes.StatusCode)
	}

	shareRes := authed(t, ts, http.MethodPost, "/runs/"+created.RunID+"/share", "")
	var shared contract.ShareResponse
	if err := decodeJSON(t, shareRes, &shared); err != nil {
		t.Fatalf("createShare: %v", err)
	}
	patchRes := sessionReq(t, http.MethodPatch, ts.URL+"/s/"+shared.ShareID, `{"visibility":"public"}`, testOwner)
	patchRes.Body.Close()
	if patchRes.StatusCode != http.StatusOK {
		t.Fatalf("patch public failed: %d", patchRes.StatusCode)
	}

	// Open anonymously (no session cookie!) in real headless Chrome.
	port, ws, logBuf := launchChrome(t, devToolsLoopbackArgs()...)
	setChromeWindow(t, port, ws, 1440, 900)
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + shared.ShareID + "?event=all"})
	time.Sleep(500 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!(window.__step && document.querySelector("#public-demo-banner") && document.querySelectorAll("#contextlist .ctx-card").length > 0)`)

	// Wait briefly to confirm paused preloader settles lean (NOT all 35 frames).
	time.Sleep(800 * time.Millisecond)
	initialThumbs := thumbHits.Load()
	if initialThumbs >= 28 {
		t.Fatalf("expected lean initial paused preload (<28 of 35 thumbs), got %d thumb requests", initialThumbs)
	}
	t.Logf("Lean paused preload fetched %d / 35 thumbnails on initial load", initialThumbs)

	// Verify desktop public conversion UX + single-row topbar + zero horizontal overflow.
	desktopCheck := evalJS(t, ws, `(function(){
		var header = document.querySelector("header.topbar");
		var startBtn = document.querySelector(".public-start-free");
		var visWrap = document.getElementById("vis-ctrl-wrap");
		var banner = document.getElementById("public-demo-banner");
		var visHidden = !visWrap || visWrap.hidden || getComputedStyle(visWrap).display === "none";
		return JSON.stringify({
			hasPublicClass: !!(header && header.classList.contains("public-viewer-topbar")),
			headerHeight: header ? Math.round(header.getBoundingClientRect().height) : 0,
			startVisible: !!(startBtn && startBtn.getBoundingClientRect().width > 40),
			visHidden: visHidden,
			bannerVisible: !!(banner && !banner.hidden && banner.getBoundingClientRect().height > 20),
			overflowX: document.documentElement.scrollWidth - window.innerWidth
		});
	})()`)
	var desk struct {
		HasPublicClass bool `json:"hasPublicClass"`
		HeaderHeight   int  `json:"headerHeight"`
		StartVisible   bool `json:"startVisible"`
		VisHidden      bool `json:"visHidden"`
		BannerVisible  bool `json:"bannerVisible"`
		OverflowX      int  `json:"overflowX"`
	}
	if err := json.Unmarshal([]byte(desktopCheck), &desk); err != nil {
		t.Fatalf("unmarshal desktopCheck %q: %v", desktopCheck, err)
	}
	if !desk.HasPublicClass || !desk.StartVisible || !desk.VisHidden || !desk.BannerVisible || desk.OverflowX > 2 || desk.HeaderHeight > 76 {
		t.Fatalf("desktop public viewer UX check failed: %+v", desk)
	}

	// Dismiss banner and confirm it hides cleanly.
	evalJS(t, ws, `document.getElementById("public-demo-dismiss").click()`)
	waitJS(t, ws, `document.getElementById("public-demo-banner").hidden === true`)

	// Select the mid-run deferred event (index 12 after screenshot seq 12) -> auto-hydrates via /trace-events/{eid}!
	evalJS(t, ws, `window.__step.show(12)`)
	waitJS(t, ws, `document.body.textContent.indexOf("`+tailClickSentinel+`") >= 0`)
	if singleHydrateHits.Load() < 1 {
		t.Fatalf("expected single-event /trace-events/{eid} fetch on selecting deferred event, got %d", singleHydrateHits.Load())
	}

	// Search for sentinel only present in the tail of ev-search-hydrate -> auto bulk hydration!
	evalJS(t, ws, `(function(){
		var inp = document.getElementById("stepsearch");
		inp.value = "` + tailSearchSentinel + `";
		inp.dispatchEvent(new Event("input", {bubbles: true}));
	})()`)
	waitJS(t, ws, `document.getElementById("searchcount").textContent.indexOf("1 / 1") >= 0`)
	if bulkHydrateHits.Load() < 1 {
		t.Fatalf("expected bulk /trace-events fetch on searching deferred run, got %d", bulkHydrateHits.Load())
	}

	// Check mobile viewport (390x844) for zero horizontal overflow!
	cdpCall(t, ws, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 390, "height": 844, "deviceScaleFactor": 2, "mobile": true,
	})
	time.Sleep(250 * time.Millisecond)
	mobileOverflow := evalJS(t, ws, `String(Math.max(0, document.documentElement.scrollWidth - document.documentElement.clientWidth))`)
	if mobileOverflow != "0" {
		t.Fatalf("mobile 390px horizontal overflow = %spx (want 0)", mobileOverflow)
	}
}
