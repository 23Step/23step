package api

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	colltrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestOTLPReceiverAuthRedactionAndSession(t *testing.T) {
	ts := newStoppedServer(t, Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner,
	})
	anon := postOTLP(t, ts, "", "application/json", traceJSON(t, "cursor-agent-conv", "", "hello <script>alert(1)</script> sk_live_abc123456789"))
	if anon.code != http.StatusUnauthorized {
		t.Fatalf("anon %d %s", anon.code, anon.body)
	}

	first := postOTLP(t, ts, testToken, "application/json", traceJSON(t, "cursor-agent-conv", "", "hello <script>alert(1)</script> Bearer s3cret-token sk_live_abc123456789"))
	if first.code != http.StatusOK || strings.Contains(first.body, "rejectedSpans") {
		t.Fatalf("first %d %s", first.code, first.body)
	}
	second := postOTLP(t, ts, testToken, "application/json", traceJSON(t, "cursor-agent-conv", "", "second prompt"))
	if second.code != http.StatusOK {
		t.Fatalf("second %d %s", second.code, second.body)
	}

	page := sessionReq(t, http.MethodGet, ts.URL+"/app/steps", "", testOwner)
	body := readBody(t, page)
	if strings.Count(body, ">hello") != 1 && !strings.Contains(body, "hello") {
		t.Fatalf("trace run missing from the list\n%s", body)
	}
	if !strings.Contains(body, "hello") || strings.Contains(body, "<script>alert") || strings.Contains(body, "sk_live_abc") || strings.Contains(body, "s3cret-token") {
		t.Fatal("list leaked a secret or raw html")
	}

	share := authed(t, ts, http.MethodPost, "/runs/"+runIDFromList(t, ts)+"/share", "{}")
	var shared contract.ShareResponse
	if err := decodeJSON(t, share, &shared); err != nil {
		t.Fatal(err)
	}
	html := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shared.ShareID, "", testOwner)
	pageHTML := readBody(t, html)
	if strings.Contains(pageHTML, "<script>alert") || strings.Contains(pageHTML, "sk_live_abc") || !strings.Contains(pageHTML, "[redacted]") {
		t.Fatal("step html did not escape or redact")
	}
	if !strings.Contains(pageHTML, "user_prompt") || !strings.Contains(pageHTML, "trace-card") {
		t.Fatal("step page did not render the trace")
	}
	doc := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shared.ShareID+".json", "", testOwner)
	docBody := readBody(t, doc)
	if !strings.Contains(docBody, `"kind":"user_prompt"`) || strings.Contains(docBody, "sk_live_abc") {
		t.Fatalf("json %s", docBody)
	}
	md := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shared.ShareID+".md", "", testOwner)
	if !strings.Contains(readBody(t, md), "user_prompt") {
		t.Fatal("markdown missing the event")
	}

	rawRun := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":10,"screen_h":10,"scale":1,"run_name":"daemon"}`)
	var created contract.CreateRunResponse
	if err := decodeJSON(t, rawRun, &created); err != nil {
		t.Fatal(err)
	}
	attached := postOTLP(t, ts, testToken, "application/x-protobuf", traceProto(t, "", created.RunID, "attached thought"))
	if attached.code != http.StatusOK {
		t.Fatalf("proto %d %s", attached.code, attached.body)
	}
	shareRes := authed(t, ts, http.MethodPost, "/runs/"+created.RunID+"/share", "{}")
	var attachedShare contract.ShareResponse
	if err := decodeJSON(t, shareRes, &attachedShare); err != nil {
		t.Fatal(err)
	}
	attachedDoc := sessionReq(t, http.MethodGet, ts.URL+"/s/"+attachedShare.ShareID+".json", "", testOwner)
	attachedBody := readBody(t, attachedDoc)
	if !strings.Contains(attachedBody, `"kind":"thought"`) || !strings.Contains(attachedBody, "attached thought") {
		t.Fatalf("step json missing the thought: %s", attachedBody)
	}

	big := bytes.Repeat([]byte("a"), otelMaxBody+8)
	over := postOTLP(t, ts, testToken, "application/json", big)
	if over.code != http.StatusOK || !strings.Contains(over.body, "rejectedSpans") {
		t.Fatalf("oversize %d %s", over.code, over.body)
	}
	_ = time.Second
}

func TestTraceOnlyRunStaysOnTheList(t *testing.T) {
	ts := newStoppedServer(t, Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner,
	})
	got := postOTLP(t, ts, testToken, "application/json", traceJSON(t, "cursor-agent-only", "", "only a prompt"))
	if got.code != http.StatusOK {
		t.Fatalf("export %d %s", got.code, got.body)
	}
	id := runIDFromList(t, ts)
	fin := authed(t, ts, http.MethodPost, "/runs/"+id+"/finalize", "{}")
	fin.Body.Close()
	if fin.StatusCode != http.StatusOK {
		t.Fatalf("finalize %d", fin.StatusCode)
	}
	page := sessionReq(t, http.MethodGet, ts.URL+"/app/steps", "", testOwner)
	body := readBody(t, page)
	if !strings.Contains(body, "only a prompt") {
		t.Fatal("finalized trace-only run was hidden")
	}
}

func TestOTLPTokenUsageInStepListAndViewer(t *testing.T) {
	t.Parallel()
	ts := newStoppedServer(t, Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner,
	})
	now := time.Now().UTC()
	req := &colltrace.ExportTraceServiceRequest{ResourceSpans: []*tracepb.ResourceSpans{{
		ScopeSpans: []*tracepb.ScopeSpans{{
			Spans: []*tracepb.Span{
				{
					TraceId:           bytes.Repeat([]byte{3}, 16),
					SpanId:            []byte{1, 1, 1, 1, 1, 1, 1, 1},
					Name:              "gen_ai.client.hook.UserPromptSubmit",
					StartTimeUnixNano: uint64(now.UnixNano()),
					EndTimeUnixNano:   uint64(now.Add(10 * time.Millisecond).UnixNano()),
					Attributes: []*commonpb.KeyValue{
						{Key: "step23.session_id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "tok-session-1"}}},
						{Key: "gen_ai.client.hook.event", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "UserPromptSubmit"}}},
						{Key: "gen_ai.client.name", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "gemini"}}},
						{Key: "gen_ai.input.messages", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "measure token usage"}}},
					},
				},
				{
					TraceId:           bytes.Repeat([]byte{3}, 16),
					SpanId:            []byte{2, 2, 2, 2, 2, 2, 2, 2},
					Name:              "gen_ai.client.hook.afterAgentResponse",
					StartTimeUnixNano: uint64(now.Add(time.Second).UnixNano()),
					EndTimeUnixNano:   uint64(now.Add(2 * time.Second).UnixNano()),
					Attributes: []*commonpb.KeyValue{
						{Key: "step23.session_id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "tok-session-1"}}},
						{Key: "gen_ai.client.hook.event", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "afterAgentResponse"}}},
						{Key: "gen_ai.client.name", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "gemini"}}},
						{Key: "gen_ai.request.model", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "gemini-4-carbon"}}},
						{Key: "gen_ai.output.messages", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "Token tracking is live."}}},
						{Key: "gen_ai.usage.input_tokens", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: 2288}}},
						{Key: "gen_ai.usage.cache_read.input_tokens", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: 10932}}},
						{Key: "gen_ai.usage.output_tokens", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: 75}}},
					},
				},
			},
		}},
	}}}
	raw := []byte(protojson.Format(req))
	if res := postOTLP(t, ts, testToken, "application/json", raw); res.code != http.StatusOK {
		t.Fatalf("export %d %s", res.code, res.body)
	}

	stepsResp := sessionReq(t, http.MethodGet, ts.URL+"/app/steps", "", testOwner)
	stepsHTML := readBody(t, stepsResp)
	for _, want := range []string{
		"chip-tokens",
		"13.3k tokens",
		"13,295 tokens (2,288 in · 10,932 cached · 75 out)",
	} {
		if !strings.Contains(stepsHTML, want) {
			t.Fatalf("steps list missing %q:\n%s", want, stepsHTML)
		}
	}

	share := authed(t, ts, http.MethodPost, "/runs/"+runIDFromList(t, ts)+"/share", "{}")
	var shared contract.ShareResponse
	if err := decodeJSON(t, share, &shared); err != nil {
		t.Fatal(err)
	}

	var doc contract.StepDocument
	docResp := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shared.ShareID+".json", "", testOwner)
	if err := decodeJSON(t, docResp, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.TokenUsage == nil || doc.TokenUsage.InputTokens != 2288 || doc.TokenUsage.CacheReadTokens != 10932 || doc.TokenUsage.OutputTokens != 75 || doc.TokenUsage.TotalTokens != 13295 {
		t.Fatalf("doc token_usage = %+v", doc.TokenUsage)
	}
	if len(doc.Events) != 2 || doc.Events[1].Model != "gemini-4-carbon" || doc.Events[1].TotalTokens != 13295 {
		t.Fatalf("doc events = %+v", doc.Events)
	}

	viewerResp := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shared.ShareID, "", testOwner)
	viewerHTML := readBody(t, viewerResp)
	for _, want := range []string{
		`id="steptokens"`,
		stepScript,
		`"token_usage":{"input_tokens":2288,"output_tokens":75,"cache_read_tokens":10932,"total_tokens":13295}`,
		`"model":"gemini-4-carbon"`,
	} {
		if !strings.Contains(viewerHTML, want) {
			t.Fatalf("viewer HTML missing %q", want)
		}
	}

	if !strings.Contains(assetText(t, "step.js"), "trace-tokens") {
		t.Fatal("step.js missing trace-tokens")
	}

	mdResp := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shared.ShareID+".md", "", testOwner)
	mdBody := readBody(t, mdResp)
	for _, want := range []string{
		"- tokens: 13,295 tokens (2,288 in · 10,932 cached · 75 out)",
		"- model: gemini-4-carbon",
	} {
		if !strings.Contains(mdBody, want) {
			t.Fatalf("markdown missing %q:\n%s", want, mdBody)
		}
	}

	requireChrome(t)
	port, ws, logBuf := launchChrome(t, "--force-device-scale-factor=1")
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/steps"})
	time.Sleep(300 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.querySelector(".chip-tokens") !== null`)
	listTok := evalJS(t, ws, `document.querySelector(".chip-tokens").textContent + "|" + document.querySelector(".chip-tokens").getAttribute("title")`)
	if listTok != "13.3k tokens|13,295 tokens (2,288 in · 10,932 cached · 75 out)" {
		t.Fatalf("steps list token chip = %q", listTok)
	}

	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + shared.ShareID})
	time.Sleep(300 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.getElementById("modesummary") && document.getElementById("modesummary").textContent.indexOf("13.3k tokens") >= 0`)

	viewerSummary := evalJS(t, ws, `[
		document.getElementById("modesummary").textContent,
		String(!document.getElementById("steptokens").hidden),
		document.getElementById("steptokens").textContent
	].join("|")`)
	if viewerSummary != "2 steps · 13.3k tokens|true|13.3k tokens" {
		t.Fatalf("viewer summary = %q", viewerSummary)
	}

	evalJS(t, ws, `(function(){ var s = document.getElementById("scrub"); s.value = "1"; s.dispatchEvent(new Event("input", {bubbles: true})); return "ok"; })()`)
	waitJS(t, ws, `document.querySelector("#tracecard .trace-tokens") !== null`)
	gridTok := evalJS(t, ws, `[
		document.querySelector("#tracecard .trace-tokens").textContent,
		document.getElementById("chips").textContent,
		document.getElementById("meta").textContent
	].join("|")`)
	for _, want := range []string{
		"13.3k tokens",
		"Modelgemini-4-carbon",
		"13,295 tokens (2,288 in · 10,932 cached · 75 out)",
	} {
		if !strings.Contains(gridTok, want) {
			t.Fatalf("grid telemetry view missing %q in %q", want, gridTok)
		}
	}

	evalJS(t, ws, `(function(){ document.getElementById("mode-text").click(); return "ok"; })()`)
	waitJS(t, ws, `!document.getElementById("textview").hidden && document.querySelector("#textlist .trace-tokens") !== null`)
	textTok := evalJS(t, ws, `document.querySelector("#textlist .trace-tokens").textContent + "|" + document.getElementById("textlist").textContent`)
	if !strings.HasPrefix(textTok, "13.3k tokens|") || !strings.Contains(textTok, "gemini-4-carbon") {
		t.Fatalf("text view missing token pill or model: %q", textTok)
	}
}

func traceJSON(t *testing.T, session, runID, text string) []byte {
	t.Helper()
	return []byte(protojson.Format(traceReq(session, runID, text)))
}

func traceProto(t *testing.T, session, runID, text string) []byte {
	t.Helper()
	raw, err := proto.Marshal(traceReq(session, runID, text))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func traceReq(session, runID, text string) *colltrace.ExportTraceServiceRequest {
	attrs := []*commonpb.KeyValue{
		{Key: "gen_ai.client.hook.event", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "UserPromptSubmit"}}},
		{Key: "gen_ai.client.name", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "cursor"}}},
		{Key: "gen_ai.conversation.id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: session}}},
		{Key: "gen_ai.input.messages", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: text}}},
	}
	if session != "" {
		attrs = append(attrs, &commonpb.KeyValue{Key: "step23.session_id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: session}}})
	}
	if runID != "" {
		attrs = append(attrs, &commonpb.KeyValue{Key: "step23.run_id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: runID}}})
		attrs[0].Value = &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "afterAgentThought"}}
	}
	return &colltrace.ExportTraceServiceRequest{ResourceSpans: []*tracepb.ResourceSpans{{
		ScopeSpans: []*tracepb.ScopeSpans{{
			Spans: []*tracepb.Span{{
				TraceId:           bytes.Repeat([]byte{1}, 16),
				SpanId:            bytes.Repeat([]byte{2}, 8),
				Name:              "gen_ai.client.hook.UserPromptSubmit",
				StartTimeUnixNano: uint64(time.Now().UnixNano()),
				EndTimeUnixNano:   uint64(time.Now().Add(time.Second).UnixNano()),
				Attributes:        attrs,
			}},
		}},
	}}}
}

func postOTLP(t *testing.T, ts *httptest.Server, token, contentType string, body []byte) hostResponse {
	t.Helper()
	return postOTLPURL(t, ts.URL, token, contentType, body)
}

func postOTLPURL(t *testing.T, base, token, contentType string, body []byte) hostResponse {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, base+"/v1/traces", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", contentType)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	return hostResponse{code: res.StatusCode, header: res.Header.Clone(), body: string(raw)}
}

func runIDFromList(t *testing.T, ts *httptest.Server) string {
	t.Helper()
	page := sessionReq(t, http.MethodGet, ts.URL+"/app/steps", "", testOwner)
	body := readBody(t, page)
	const needle = `name="id" value="`
	i := strings.Index(body, needle)
	if i < 0 {
		t.Fatalf("no run id in %s", body)
	}
	rest := body[i+len(needle):]
	j := strings.Index(rest, `"`)
	return rest[:j]
}

func TestPlanLimitEnforcedForRunsAndOTLP(t *testing.T) {
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	ctx := context.Background()
	ownerP, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	var existingID string
	for i := 0; i < 300; i++ {
		id := fmt.Sprintf("22222222-3333-4444-8555-%012x", i+1)
		existingID = id
		createdAt := now.Add(-time.Duration(i) * time.Second).Format(time.RFC3339Nano)
		if err := srv.store.CreateRun(ctx, contract.Run{
			RunID: id, OrgID: ownerP.OrgID, ScreenW: 10, ScreenH: 10, Scale: 1, CreatedAt: createdAt,
		}); err != nil {
			t.Fatal(err)
		}
		if err := srv.accounts.InsertRun(ctx, ownerP, tenant.RunMeta{
			ID: id, OwnerEmail: testOwner, Name: fmt.Sprintf("seed-%d", i),
			Visibility: "private", ScreenW: 10, ScreenH: 10, CreatedAt: createdAt,
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Creating a 301st run via POST /runs on Free plan returns 429.
	overRun := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":10,"screen_h":10,"scale":1,"run_name":"over"}`)
	overRunBody := readBody(t, overRun)
	if overRun.StatusCode != http.StatusTooManyRequests || !strings.Contains(overRunBody, "plan limit exceeded") {
		t.Fatalf("expected 429 plan limit exceeded on POST /runs, got %d %s", overRun.StatusCode, overRunBody)
	}

	// Creating a 301st run via OTLP traces on Free plan also returns 429.
	overOTLP := postOTLP(t, ts, testToken, "application/json", traceJSON(t, "new-free-session", "", "blocked prompt"))
	if overOTLP.code != http.StatusTooManyRequests || !strings.Contains(overOTLP.body, "plan limit exceeded") {
		t.Fatalf("expected 429 plan limit exceeded on POST /v1/traces, got %d %s", overOTLP.code, overOTLP.body)
	}

	// Appending telemetry to an already-created run still succeeds at the plan limit.
	attached := postOTLP(t, ts, testToken, "application/json", traceJSON(t, "", existingID, "attached at cap"))
	if attached.code != http.StatusOK || strings.Contains(attached.body, "rejectedSpans") {
		t.Fatalf("expected existing run telemetry to succeed, got %d %s", attached.code, attached.body)
	}

	// Upgrading to Pro lifts the monthly run limit; canceling falls back to Free limits.
	if err := srv.accounts.SetPlan(ctx, ownerP.OrgID, "pro", "active", "cus_1", "sub_1"); err != nil {
		t.Fatal(err)
	}
	proOTLP := postOTLP(t, ts, testToken, "application/json", traceJSON(t, "pro-session", "", "allowed on pro"))
	if proOTLP.code != http.StatusOK || strings.Contains(proOTLP.body, "rejectedSpans") {
		t.Fatalf("expected OTLP run creation on Pro to succeed, got %d %s", proOTLP.code, proOTLP.body)
	}

	if err := srv.accounts.SetPlan(ctx, ownerP.OrgID, "pro", "canceled", "cus_1", "sub_1"); err != nil {
		t.Fatal(err)
	}
	canceledOTLP := postOTLP(t, ts, testToken, "application/json", traceJSON(t, "canceled-session", "", "blocked when canceled"))
	if canceledOTLP.code != http.StatusTooManyRequests || !strings.Contains(canceledOTLP.body, "plan limit exceeded") {
		t.Fatalf("expected canceled subscription to enforce Free limit, got %d %s", canceledOTLP.code, canceledOTLP.body)
	}
}

func TestDuplicateUserPromptsDeduplicatedOnIngestAndRead(t *testing.T) {
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	t0 := time.Date(2026, 11, 21, 14, 48, 13, 0, time.UTC)
	t1 := t0.Add(692856064 * time.Nanosecond)
	promptText := "Run a full check on all the capabilities of 23step and update the static site for adoption purposes."

	sendPromptSpan := func(session string, spanByte byte, start time.Time, model, text string) {
		t.Helper()
		attrs := []*commonpb.KeyValue{
			{Key: "step23.session_id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: session}}},
			{Key: "gen_ai.client.hook.event", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "UserPromptSubmit"}}},
			{Key: "gen_ai.client.name", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "gemini"}}},
			{Key: "gen_ai.input.messages", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: text}}},
		}
		if model != "" {
			attrs = append(attrs, &commonpb.KeyValue{Key: "gen_ai.request.model", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: model}}})
		}
		req := &colltrace.ExportTraceServiceRequest{ResourceSpans: []*tracepb.ResourceSpans{{
			ScopeSpans: []*tracepb.ScopeSpans{{
				Spans: []*tracepb.Span{{
					TraceId:           bytes.Repeat([]byte{7}, 16),
					SpanId:            bytes.Repeat([]byte{spanByte}, 8),
					Name:              "gen_ai.client.hook.UserPromptSubmit",
					StartTimeUnixNano: uint64(start.UnixNano()),
					EndTimeUnixNano:   uint64(start.UnixNano()),
					Attributes:        attrs,
				}},
			}},
		}}}
		res := postOTLP(t, ts, testToken, "application/json", []byte(protojson.Format(req)))
		if res.code != http.StatusOK || strings.Contains(res.body, "rejectedSpans") {
			t.Fatalf("OTLP export failed: %d %s", res.code, res.body)
		}
	}

	// 1. Two separate OTLP exports with different span IDs and timestamps for the same opening prompt.
	sendPromptSpan("dup-ingest-sess", 0x11, t1, "claude-opus-5-5-high", promptText)
	sendPromptSpan("dup-ingest-sess", 0x22, t0, "claude-opus-5-5-high", promptText)

	runID := runIDFromList(t, ts)
	shareRes := authed(t, ts, http.MethodPost, "/runs/"+runID+"/share", "{}")
	var shared contract.ShareResponse
	if err := decodeJSON(t, shareRes, &shared); err != nil {
		t.Fatal(err)
	}
	var doc contract.StepDocument
	docRes := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shared.ShareID+".json", "", testOwner)
	if err := decodeJSON(t, docRes, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Events) != 1 || doc.Events[0].Kind != "user_prompt" || doc.Events[0].Text != promptText {
		t.Fatalf("expected 1 deduplicated user_prompt on ingest, got %+v", doc.Events)
	}

	// 2. Historical step with pre-existing duplicate user_prompt rows already in trace_events
	//    is deduplicated on read, while a later identical prompt after an assistant_response is kept.
	ctx := context.Background()
	ownerP, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	legacyRunID := "33333333-4444-4555-8666-777777777777"
	createdAt := t0.Format(time.RFC3339Nano)
	if err := srv.store.CreateRun(ctx, contract.Run{
		RunID: legacyRunID, RunName: "legacy", OrgID: ownerP.OrgID, Scale: 1, CreatedAt: createdAt, Source: "otel",
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertRun(ctx, ownerP, tenant.RunMeta{
		ID: legacyRunID, OwnerEmail: testOwner, Name: "legacy", Source: "otel",
		Visibility: "public", CreatedAt: createdAt, Prompt: promptText,
	}); err != nil {
		t.Fatal(err)
	}
	rawDedupeCheck := tenant.DedupeTraceEvents([]tenant.TraceEvent{
		{ID: "ev-a", Kind: "user_prompt", Ts: t0.Format(time.RFC3339Nano), TsUnix: t0.UnixNano(), Text: "Inspect page"},
		{ID: "ev-b", Kind: "user_prompt", Ts: t1.Format(time.RFC3339Nano), TsUnix: t1.UnixNano(), Model: "claude-opus-5-5-high", Text: "[Step Page Inspector] Inspect page"},
		{ID: "ev-c", Kind: "thought", Ts: t0.Add(2 * time.Second).Format(time.RFC3339Nano), TsUnix: t0.Add(2 * time.Second).UnixNano(), Text: "Checking..."},
		{ID: "ev-d", Kind: "assistant_response", Ts: t0.Add(3 * time.Second).Format(time.RFC3339Nano), TsUnix: t0.Add(3 * time.Second).UnixNano(), Text: "Done."},
		{ID: "ev-e", Kind: "user_prompt", Ts: t0.Add(10 * time.Second).Format(time.RFC3339Nano), TsUnix: t0.Add(10 * time.Second).UnixNano(), Text: "Inspect page"},
	})
	if len(rawDedupeCheck) != 4 {
		t.Fatalf("expected 4 events after read-time dedupe, got %d: %+v", len(rawDedupeCheck), rawDedupeCheck)
	}
	if rawDedupeCheck[0].ID != "ev-a" || rawDedupeCheck[0].Text != "[Step Page Inspector] Inspect page" || rawDedupeCheck[0].Model != "claude-opus-5-5-high" {
		t.Fatalf("expected merged opening prompt metadata, got %+v", rawDedupeCheck[0])
	}
	if rawDedupeCheck[3].ID != "ev-e" || rawDedupeCheck[3].Kind != "user_prompt" {
		t.Fatalf("expected follow-up turn prompt after assistant_response to be preserved, got %+v", rawDedupeCheck[3])
	}
}

func TestOTLPAutoFinalizesInterruptedSessionOnNextPrompt(t *testing.T) {
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	sendSpan := func(session string, spanByte byte, hookEv, text, toolName string) string {
		t.Helper()
		now := uint64(time.Now().UnixNano())
		attrs := []*commonpb.KeyValue{
			{Key: "step23.session_id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: session}}},
			{Key: "gen_ai.client.hook.event", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: hookEv}}},
			{Key: "gen_ai.client.name", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "cursor"}}},
		}
		if text != "" {
			key := "gen_ai.input.messages"
			if hookEv == "afterAgentResponse" {
				key = "gen_ai.output.messages"
			}
			attrs = append(attrs, &commonpb.KeyValue{Key: key, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: text}}})
		}
		if toolName != "" {
			attrs = append(attrs, &commonpb.KeyValue{Key: "gen_ai.tool.name", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: toolName}}})
		}
		req := &colltrace.ExportTraceServiceRequest{ResourceSpans: []*tracepb.ResourceSpans{{
			ScopeSpans: []*tracepb.ScopeSpans{{
				Spans: []*tracepb.Span{{
					TraceId:           bytes.Repeat([]byte{9}, 16),
					SpanId:            bytes.Repeat([]byte{spanByte}, 8),
					Name:              "gen_ai.client.hook." + hookEv,
					StartTimeUnixNano: now,
					EndTimeUnixNano:   now + 1000,
					Attributes:        attrs,
				}},
			}},
		}}}
		httpReq, err := http.NewRequest(http.MethodPost, ts.URL+"/v1/traces", bytes.NewReader([]byte(protojson.Format(req))))
		if err != nil {
			t.Fatal(err)
		}
		httpReq.Header.Set("Authorization", "Bearer "+testToken)
		httpReq.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(httpReq)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("OTLP status = %d", resp.StatusCode)
		}
		return strings.TrimSpace(resp.Header.Get("X-Step23-Run-Id"))
	}

	// Turn 1 starts with "Audit auth middleware" + a PreToolUse, then user aborts without Stop/finalize.
	r1 := sendSpan("cursor-agent-abort-1", 0x31, "UserPromptSubmit", "Audit auth middleware", "")
	_ = sendSpan("cursor-agent-abort-1", 0x32, "PreToolUse", "", "grep")
	if r1 == "" {
		t.Fatal("missing X-Step23-Run-Id for Turn 1")
	}

	// Turn 2 arrives on the same session_id (with no explicit run_id) and a new prompt.
	r2 := sendSpan("cursor-agent-abort-1", 0x33, "UserPromptSubmit", "Audit auth middleware and rate limits", "")
	if r2 == "" || r2 == r1 {
		t.Fatalf("expected new run_id for Turn 2, got r1=%q r2=%q", r1, r2)
	}

	share1Res := authed(t, ts, http.MethodPost, "/runs/"+r1+"/share", "{}")
	var sh1 contract.ShareResponse
	if err := decodeJSON(t, share1Res, &sh1); err != nil {
		t.Fatal(err)
	}
	var doc1 contract.StepDocument
	if err := decodeJSON(t, sessionReq(t, http.MethodGet, ts.URL+"/s/"+sh1.ShareID+".json", "", testOwner), &doc1); err != nil {
		t.Fatal(err)
	}
	if !doc1.Finalized || doc1.StepStatus != contract.StepStatusStoppedByUser {
		t.Fatalf("Turn 1 status = (%v, %q), want (true, stopped_by_user)", doc1.Finalized, doc1.StepStatus)
	}
}
