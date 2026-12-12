package api

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	colltrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestLiveSnapshotAndEventsStream(t *testing.T) {
	ts := newTestServer(t)

	// Anonymous access must fail closed.
	anonSnap := sessionReq(t, http.MethodGet, ts.URL+"/app/live/snapshot", "", "")
	readBody(t, anonSnap)
	if anonSnap.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anon snapshot %d", anonSnap.StatusCode)
	}
	anonEvents := sessionReq(t, http.MethodGet, ts.URL+"/app/live/events", "", "")
	readBody(t, anonEvents)
	if anonEvents.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anon events %d", anonEvents.StatusCode)
	}

	// Signed-in pages include the live agent dock script and connect-src 'self'.
	stepsPage := sessionReq(t, http.MethodGet, ts.URL+"/app/steps", "", testOwner)
	stepsHTML := readBody(t, stepsPage)
	if !strings.Contains(stepsHTML, navScript) || !strings.Contains(assetText(t, "nav.js"), "data-agent-dock") {
		t.Fatal("steps page missing live agent dock script")
	}
	if !strings.Contains(stepsPage.Header.Get("Content-Security-Policy"), "connect-src 'self'") {
		t.Fatalf("steps CSP missing connect-src 'self': %s", stepsPage.Header.Get("Content-Security-Policy"))
	}

	// Open an SSE stream as testOwner.
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/app/live/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("step23-session:" + testToken))
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: signSession(sum[:], testOwner, time.Now().Add(time.Hour))})
	sseRes, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer sseRes.Body.Close()
	if sseRes.StatusCode != http.StatusOK || !strings.HasPrefix(sseRes.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("sse status=%d ct=%q", sseRes.StatusCode, sseRes.Header.Get("Content-Type"))
	}

	type sseMsg struct {
		event string
		body  livePayload
	}
	msgs := make(chan sseMsg, 16)
	go func() {
		sc := bufio.NewScanner(sseRes.Body)
		sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		var curEvent string
		for sc.Scan() {
			line := sc.Text()
			if strings.HasPrefix(line, "event: ") {
				curEvent = strings.TrimSpace(strings.TrimPrefix(line, "event: "))
			} else if strings.HasPrefix(line, "data: ") {
				raw := strings.TrimPrefix(line, "data: ")
				var p livePayload
				if json.Unmarshal([]byte(raw), &p) == nil {
					msgs <- sseMsg{event: curEvent, body: p}
				}
				curEvent = ""
			}
		}
	}()

	nextEvent := func(wantReason string) livePayload {
		t.Helper()
		deadline := time.After(4 * time.Second)
		for {
			select {
			case m := <-msgs:
				if wantReason == "" || m.body.Reason == wantReason || m.event == wantReason {
					return m.body
				}
			case <-deadline:
				t.Fatalf("timed out waiting for SSE event %q", wantReason)
			}
		}
	}

	initSnap := nextEvent("snapshot")
	if len(initSnap.Agents) != 0 {
		t.Fatalf("expected 0 initial agents, got %d", len(initSnap.Agents))
	}

	// 1. Start a new run -> pushes run_started with 0 tokens and starting stage.
	createRes := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1280,"screen_h":720,"scale":1,"run_name":"Checkout flow","prompt":"Verify the checkout flow"}`)
	var created contract.CreateRunResponse
	if err := decodeJSON(t, createRes, &created); err != nil {
		t.Fatal(err)
	}
	started := nextEvent("run_started")
	if len(started.Agents) != 1 {
		t.Fatalf("expected 1 agent after start, got %d", len(started.Agents))
	}
	if !started.Agents[0].Running || started.Agents[0].Stage != "starting" || started.Agents[0].TokenSummary != "0 tokens" {
		t.Fatalf("unexpected started agent: %+v", started.Agents[0])
	}

	// 2. Send an OTLP thought span with thinking_level=high and token usage.
	otlpReq := &colltrace.ExportTraceServiceRequest{
		ResourceSpans: []*tracepb.ResourceSpans{{
			Resource: &resourcepb.Resource{
				Attributes: []*commonpb.KeyValue{
					{Key: "step23.run_id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: created.RunID}}},
				},
			},
			ScopeSpans: []*tracepb.ScopeSpans{{
				Spans: []*tracepb.Span{{
					SpanId:            []byte{1, 2, 3, 4, 5, 6, 7, 8},
					Name:              "gen_ai.client.hook.afterAgentThought",
					StartTimeUnixNano: uint64(time.Now().UnixNano()),
					EndTimeUnixNano:   uint64(time.Now().Add(2 * time.Second).UnixNano()),
					Attributes: []*commonpb.KeyValue{
						{Key: "gen_ai.client.hook.event", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "afterAgentThought"}}},
						{Key: "gen_ai.output.messages", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "Analyzing checkout cart state and totals"}}},
						{Key: "gen_ai.request.thinking_level", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "high"}}},
						{Key: "gen_ai.usage.input_tokens", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: 11200}}},
						{Key: "gen_ai.usage.cache_read.input_tokens", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: 1000}}},
						{Key: "gen_ai.usage.output_tokens", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: 300}}},
					},
				}},
			}},
		}},
	}
	rawOTLP, err := protojson.Marshal(otlpReq)
	if err != nil {
		t.Fatal(err)
	}
	otlpRes := authed(t, ts, http.MethodPost, "/v1/traces", string(rawOTLP))
	readBody(t, otlpRes)
	if otlpRes.StatusCode != http.StatusOK {
		t.Fatalf("otlp %d", otlpRes.StatusCode)
	}

	thoughtUp := nextEvent("run_updated")
	a := thoughtUp.Agents[0]
	if a.Stage != "thinking" || a.StageColor != liveProgressDotColor(a.Progress) {
		t.Fatalf("expected thinking stage with progress color %q, got stage=%q progress=%d color=%q", liveProgressDotColor(a.Progress), a.Stage, a.Progress, a.StageColor)
	}
	if a.ThinkingLevel != "high" || a.ThinkingLabel != "High" {
		t.Fatalf("expected high thinking level, got %q (%q)", a.ThinkingLevel, a.ThinkingLabel)
	}
	if a.TotalTokens != 12500 || a.TokenSummary != "12.5k tokens" {
		t.Fatalf("expected 12500 tokens (12.5k tokens), got %d (%q)", a.TotalTokens, a.TokenSummary)
	}

	// 3. Upload a screenshot frame -> pushes screenshot update with thumbnail URL and caption.
	up := postFrame(t, ts, created.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: time.Now().UTC().Format(time.RFC3339Nano),
		X: 200, Y: 150, WindowTitle: "Cart Review", App: "Chrome",
	}, false)
	putPNG(t, up.UploadURL, tinyPNG(t))

	shotUp := nextEvent("screenshot")
	sa := shotUp.Agents[0]
	if sa.LatestShot == nil || sa.LatestShot.Seq != 1 || !strings.Contains(sa.LatestShot.Caption, "Chrome") {
		t.Fatalf("expected latest_shot seq=1 with Chrome caption, got %+v", sa.LatestShot)
	}
	if !strings.HasPrefix(sa.LatestShot.ImageURL, "/s/") || !strings.Contains(sa.LatestShot.ImageURL, "/thumb/1") || sa.LatestShot.ThumbURL != sa.LatestShot.ImageURL {
		t.Fatalf("expected share thumb image_url, got %+v", sa.LatestShot)
	}

	// 4. Finalize the run -> pushes run_completed with progress=100 and step link.
	finRes := authed(t, ts, http.MethodPost, "/runs/"+created.RunID+"/finalize", "{}")
	readBody(t, finRes)
	if finRes.StatusCode != http.StatusOK {
		t.Fatalf("finalize %d", finRes.StatusCode)
	}

	doneUp := nextEvent("run_completed")
	da := doneUp.Agents[0]
	if !da.Finalized || da.Running || da.Progress != 100 || da.Stage != "completed" {
		t.Fatalf("expected completed agent at 100%%, got %+v", da)
	}
	if !strings.HasPrefix(da.StepURL, "/s/") {
		t.Fatalf("expected /s/ step link, got %q", da.StepURL)
	}

	// API key (used by standalone Electron desktop app) sees the owner's runs and fetches /runs/{id}/thumb/{seq}.
	keySnapRes := authed(t, ts, http.MethodGet, "/app/live/snapshot", "")
	var keySnap livePayload
	if err := decodeJSON(t, keySnapRes, &keySnap); err != nil {
		t.Fatal(err)
	}
	if len(keySnap.Agents) != 1 || keySnap.Agents[0].LatestShot == nil || !strings.HasPrefix(keySnap.Agents[0].LatestShot.ImageURL, "/runs/"+created.RunID+"/thumb/1") {
		t.Fatalf("api key snapshot unexpected: %+v", keySnap.Agents)
	}
	thumbRes := authed(t, ts, http.MethodGet, keySnap.Agents[0].LatestShot.ImageURL, "")
	thumbBytes := readBody(t, thumbRes)
	if thumbRes.StatusCode != http.StatusOK || thumbRes.Header.Get("Content-Type") != contract.ThumbContentType || len(thumbBytes) == 0 {
		t.Fatalf("api key thumb status=%d ct=%q len=%d", thumbRes.StatusCode, thumbRes.Header.Get("Content-Type"), len(thumbBytes))
	}
	// Steps list (/app/steps) uses the exact same compressed thumbnail URL (/s/{shareID}/thumb/1) as the web live widget!
	stepsAfter := sessionReq(t, http.MethodGet, ts.URL+"/app/steps", "", testOwner)
	stepsAfterHTML := readBody(t, stepsAfter)
	if !strings.Contains(stepsAfterHTML, `src="`+sa.LatestShot.ImageURL+`"`) {
		t.Fatalf("steps list did not use the shared compressed thumbnail URL %q", sa.LatestShot.ImageURL)
	}

	// Another teammate cannot see testOwner's private run in their snapshot.
	memberSnap := sessionReq(t, http.MethodGet, ts.URL+"/app/live/snapshot", "", testMember)
	var memberBody livePayload
	if err := decodeJSON(t, memberSnap, &memberBody); err != nil {
		t.Fatal(err)
	}
	if len(memberBody.Agents) != 0 {
		t.Fatalf("teammate saw private run: %+v", memberBody.Agents)
	}
}

func TestLiveAgentOverlayInChrome(t *testing.T) {
	t.Parallel()
	requireChrome(t)
	ts := newTestServer(t)

	// Seed one existing step so /app/steps renders a populated list too.
	seedStep(t, ts)

	chromeArgs := []string{"--force-device-scale-factor=1"}
	if ln, err := net.Listen("tcp", "127.0.0.1:9222"); err == nil {
		_ = ln.Close()
		chromeArgs = append(chromeArgs, "--remote-debugging-address=127.0.0.1", "--remote-debugging-port=9222")
	}

	port, ws, logBuf := launchChrome(t, chromeArgs...)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	setChromeWindow(t, port, ws, 1280, 820)
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/steps"})
	time.Sleep(450 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	// Wait for the initial /app/live/snapshot bootstrap to complete before creating runs.
	waitJS(t, ws, `!!(window.__agentDock && window.__agentDock.isInitialized && window.__agentDock.isInitialized() && document.querySelector("[data-agent-dock]"))`)

	// Verify right-edge positioning and no horizontal overflow.
	dockRight := evalJS(t, ws, `(function(){
		var r = document.querySelector("[data-dock-rail]").getBoundingClientRect();
		var vw = document.documentElement.clientWidth;
		return Math.abs(r.right - vw) <= 2 && document.documentElement.scrollWidth <= vw ? "ok" : (r.right + "/" + vw);
	})()`)
	if dockRight != "ok" {
		t.Fatalf("dock right edge alignment: %s", dockRight)
	}

	// 1. Start a live agent -> flashes yellow 3 times on the rail dot + shows tokens in flash.
	createRes := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1280,"screen_h":720,"scale":1,"run_name":"Deploy Billing UI","prompt":"Verify Stripe billing settings page"}`)
	var created contract.CreateRunResponse
	if err := decodeJSON(t, createRes, &created); err != nil {
		t.Fatal(err)
	}

	// Also start a second parallel subagent to verify multi-dot rail & thinking levels.
	createRes2 := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1280,"screen_h":720,"scale":1,"run_name":"Audit SQL Indexes","prompt":"Check query execution plan on runs"}`)
	var created2 contract.CreateRunResponse
	if err := decodeJSON(t, createRes2, &created2); err != nil {
		t.Fatal(err)
	}
	cmdRes := authed(t, ts, http.MethodPost, "/runs/"+created2.RunID+"/commands", `{"command":"EXPLAIN ANALYZE SELECT * FROM runs LIMIT 50","shell":"zsh"}`)
	readBody(t, cmdRes)

	waitJS(t, ws, `!!document.querySelector('[data-rail-dots] [data-run-id="`+created.RunID+`"] .agent-dot.is-flash-yellow')`)
	if got := evalJS(t, ws, `String(document.querySelector("[data-shot-pop]").hidden)`); got != "true" {
		t.Fatalf("expected run-started pop-up to stay hidden by default, got hidden=%s", got)
	}
	time.Sleep(250 * time.Millisecond)
	saveShot(t, ws, "live-dock-1-start-yellow.png")

	// 2. Push OTLP thought + tokens -> radial blur color updates & dot highlight opens status overlay with step link.
	otlpReq := &colltrace.ExportTraceServiceRequest{
		ResourceSpans: []*tracepb.ResourceSpans{{
			Resource: &resourcepb.Resource{
				Attributes: []*commonpb.KeyValue{
					{Key: "step23.run_id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: created.RunID}}},
				},
			},
			ScopeSpans: []*tracepb.ScopeSpans{{
				Spans: []*tracepb.Span{{
					SpanId:            []byte{9, 8, 7, 6, 5, 4, 3, 2},
					Name:              "gen_ai.client.hook.afterAgentThought",
					StartTimeUnixNano: uint64(time.Now().UnixNano()),
					EndTimeUnixNano:   uint64(time.Now().Add(3 * time.Second).UnixNano()),
					Attributes: []*commonpb.KeyValue{
						{Key: "gen_ai.client.hook.event", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "afterAgentThought"}}},
						{Key: "gen_ai.output.messages", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "Inspecting billing settings layout and form state"}}},
						{Key: "gen_ai.request.thinking_level", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "high"}}},
						{Key: "gen_ai.usage.input_tokens", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: 14000}}},
						{Key: "gen_ai.usage.cache_read.input_tokens", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: 3200}}},
						{Key: "gen_ai.usage.output_tokens", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: 1200}}},
					},
				}},
			}},
		}},
	}
	rawOTLP, err := protojson.Marshal(otlpReq)
	if err != nil {
		t.Fatal(err)
	}
	otlpRes := authed(t, ts, http.MethodPost, "/v1/traces", string(rawOTLP))
	readBody(t, otlpRes)

	waitJS(t, ws, `(function(){
		var d = document.querySelector('[data-rail-dots] [data-run-id="`+created.RunID+`"] .agent-dot');
		if (!d) return false;
		var col = (d.style.getPropertyValue("--dot-color") || "").trim();
		if (!/^#[0-9a-f]{6}$/i.test(col) || col.toLowerCase() === "#a78bfa") return false;
		var r = parseInt(col.slice(1, 3), 16), g = parseInt(col.slice(3, 5), 16), b = parseInt(col.slice(5, 7), 16);
		return g > r && g > b;
	})()`)

	// Highlighting the dot opens the status overlay with tokens and step UI link.
	evalJS(t, ws, `window.__agentDock.hoverDot("`+created.RunID+`")`)
	waitJS(t, ws, `(function(){
		var pop = document.querySelector("[data-dot-popover]");
		if (!pop || pop.hidden) return false;
		var pr = pop.getBoundingClientRect();
		if (pr.top < 50 || pr.bottom > window.innerHeight) return false;
		var sessCard = pop.querySelector("[data-session-card]");
		var tok = document.querySelector("[data-pop-tokens]").textContent;
		var think = document.querySelector("[data-pop-thinking]").textContent;
		var stage = document.querySelector("[data-pop-stage]").textContent;
		var pct = (document.querySelector("[data-pop-pct]") || {}).textContent || "";
		var popBar = document.querySelector("[data-dot-popover] [data-pop-track]");
		var popSrc = document.querySelector("[data-dot-popover] [data-pop-prog-source]");
		var href = document.querySelector("[data-pop-open]").getAttribute("href") || "";
		return !!sessCard && tok === "18.4k tokens" && think.indexOf("High") >= 0 && !!popBar && popBar.getBoundingClientRect().height >= 4 && !!stage && pct.indexOf("%") >= 0 && popSrc && popSrc.getAttribute("data-source") === "telemetry" && popSrc.textContent === "Rough est" && href.indexOf("/s/") === 0;
	})()`)
	saveShot(t, ws, "live-dock-2-dot-popover.png")

	// 3. Upload a screenshot -> blinks over the dot and expands preview box above it with tokens used.
	up := postFrame(t, ts, created.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: time.Now().UTC().Format(time.RFC3339Nano),
		X: 420, Y: 280, WindowTitle: "Billing Portal", App: "Chrome",
	}, false)
	putPNG(t, up.UploadURL, gridLabeled(t, "Billing UI", 420, 280))

	waitJS(t, ws, `(function(){
		var pop = document.querySelector("[data-shot-pop]");
		var img = document.querySelector("[data-shot-img]");
		var tok = document.querySelector("[data-shot-tokens]");
		return pop && !pop.hidden && img && !img.parentElement.hidden && img.complete && img.naturalWidth > 0 && tok && tok.textContent === "18.4k tokens";
	})()`)
	saveShot(t, ws, "live-dock-3-screenshot-flash.png")

	// 4. Expand the overlay -> renders a rough-estimate progress bar by default, and keeps it visible when accurate progress is toggled on.
	evalJS(t, ws, `document.querySelector("[data-dock-toggle]").click()`)
	waitJS(t, ws, `(function(){
		var panel = document.querySelector("[data-dock-panel]");
		if (!panel || panel.hidden) return false;
		var pr = panel.getBoundingClientRect();
		var sp = document.querySelector("[data-shot-pop]");
		if (pr.top < 50 || pr.bottom > window.innerHeight) return false;
		if (sp && !sp.hidden) {
			var sr = sp.getBoundingClientRect();
			if (sr.top < 50 || sr.bottom > window.innerHeight) return false;
		}
		var row = panel.querySelector('[data-running-list] [data-agent-row="`+created.RunID+`"]');
		if (!row) return false;
		var bar = row.querySelector('[role="progressbar"]');
		var src = row.querySelector('.agent-progress-source');
		return bar && Number(bar.getAttribute("aria-valuenow")) >= 24 && src && src.getAttribute("data-source") === "telemetry" && src.textContent === "Rough est" && row.textContent.indexOf("Thinking") >= 0 && row.textContent.indexOf("18.4k tokens") >= 0;
	})()`)
	evalJS(t, ws, `window.__agentDock.updatePrefs({showProgressBar: true}); "ok"`)
	waitJS(t, ws, `(function(){
		var row = document.querySelector('[data-running-list] [data-agent-row="`+created.RunID+`"]');
		if (!row) return false;
		var bar = row.querySelector('[role="progressbar"]');
		return bar && Number(bar.getAttribute("aria-valuenow")) >= 24 && row.textContent.indexOf("Thinking") >= 0 && row.textContent.indexOf("18.4k tokens") >= 0;
	})()`)
	saveShot(t, ws, "live-dock-4-expanded-running.png")

	// 5. Finalize the run -> session card flashes blue in Completed (collapsed by default) without opening a done pop-up,
	//    and expanding the session reveals the completed prompt row with a link to the step.
	evalJS(t, ws, `var b = document.querySelector("[data-shot-close]"); if (b && !document.querySelector("[data-shot-pop]").hidden) b.click(); "ok"`)
	waitJS(t, ws, `document.querySelector("[data-shot-pop]").hidden === true`)
	finRes := authed(t, ts, http.MethodPost, "/runs/"+created.RunID+"/finalize", "{}")
	readBody(t, finRes)

	sessKey := "run:" + created.RunID
	waitJS(t, ws, `(function(){
		var sessCard = document.querySelector('[data-done-list] [data-session-card="`+sessKey+`"]');
		var doneRow = document.querySelector('[data-done-list] [data-agent-row="`+created.RunID+`"]');
		return sessCard && !doneRow && sessCard.classList.contains("is-flash-blue") &&
			sessCard.textContent.indexOf("Deploy Billing UI") >= 0 &&
			sessCard.textContent.indexOf("18.4k tokens") >= 0;
	})()`)
	if got := evalJS(t, ws, `String(document.querySelector("[data-shot-pop]").hidden)`); got != "true" {
		t.Fatalf("expected completion pop-up to stay hidden by default, got hidden=%s", got)
	}
	evalJS(t, ws, `document.querySelector('[data-done-list] [data-session-toggle="`+sessKey+`"]').click()`)
	waitJS(t, ws, `(function(){
		var doneRow = document.querySelector('[data-done-list] [data-agent-row="`+created.RunID+`"]');
		if (!doneRow) return false;
		var link = doneRow.querySelector(".agent-step-link");
		return doneRow.textContent.indexOf("Verify Stripe billing settings page") >= 0 &&
			doneRow.textContent.indexOf("18.4k tokens") >= 0 &&
			link && link.getAttribute("href").indexOf("/s/") === 0;
	})()`)
	time.Sleep(350 * time.Millisecond)
	saveShot(t, ws, "live-dock-5-completed-blue.png")

	// 6. Turn off the web UI overlay via the panel button -> hides dock, persists to /app/settings,
	//    AND opening an active step view (/s/{share_id}) still live-updates over the shared socket!
	evalJS(t, ws, `document.querySelector("[data-dock-disable]").click()`)
	waitJS(t, ws, `document.querySelector("[data-agent-dock]").hidden === true && window.__agentDock.isEnabled() === false`)

	// Navigate to /app/settings and confirm the toggle reflects Off, and can toggle On/Off.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/settings"})
	time.Sleep(350 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.getElementById("web-overlay-toggle") && document.getElementById("web-overlay-toggle").checked === false && document.querySelector("[data-agent-dock]").hidden === true`)

	// Open the still-running second agent's step page (/s/{share_id}) while overlay is turned OFF,
	// and verify the step view live-updates frames, tokens, and completion over the shared stream!
	share2Res := authed(t, ts, http.MethodPost, "/runs/"+created2.RunID+"/share", "{}")
	var share2 contract.ShareResponse
	if err := decodeJSON(t, share2Res, &share2); err != nil {
		t.Fatal(err)
	}
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + share2.ShareID})
	time.Sleep(400 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!window.__step && document.querySelector("[data-agent-dock]").hidden === true && document.getElementById("stepstatus").getAttribute("data-step-status") === "running"`)

	// Push a new screenshot + finalize created2 -> step view updates live without reload!
	up2 := postFrame(t, ts, created2.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: time.Now().UTC().Format(time.RFC3339Nano),
		X: 120, Y: 90, WindowTitle: "Query Plan", App: "psql",
	}, false)
	putPNG(t, up2.UploadURL, gridLabeled(t, "Query Plan", 120, 90))
	fin2 := authed(t, ts, http.MethodPost, "/runs/"+created2.RunID+"/finalize", "{}")
	readBody(t, fin2)

	waitJS(t, ws, `document.getElementById("stepstatus").getAttribute("data-step-status") === "completed" && document.getElementById("contextlist").textContent.indexOf("Query Plan") >= 0`)
	time.Sleep(500 * time.Millisecond)
}

func TestLiveStepCapturePreservesScrollPosition(t *testing.T) {
	t.Parallel()
	requireChrome(t)
	ts := newTestServer(t)

	createRes := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1280,"screen_h":720,"scale":1,"run_name":"Live Scroll Stability","prompt":"Verify live capture does not scroll back to top when new moments arrive"}`)
	var created contract.CreateRunResponse
	if err := decodeJSON(t, createRes, &created); err != nil {
		t.Fatal(err)
	}

	baseTime := time.Now().Add(-20 * time.Second).UTC()
	for seq := 1; seq <= 8; seq++ {
		up := postFrame(t, ts, created.RunID, contract.Frame{
			Seq:         seq,
			Trigger:     contract.TriggerClick,
			Ts:          baseTime.Add(time.Duration(seq) * time.Second).Format(time.RFC3339Nano),
			X:           100 + seq*20,
			Y:           120 + seq*15,
			WindowTitle: fmt.Sprintf("Initial Shot %d", seq),
			App:         "Chrome",
			URL:         fmt.Sprintf("http://127.0.0.1/page-%d", seq),
		}, false)
		putPNG(t, up.UploadURL, gridLabeled(t, fmt.Sprintf("Shot %d", seq), 100+seq*20, 120+seq*15))

		cmdRes := authed(t, ts, http.MethodPost, "/runs/"+created.RunID+"/commands",
			fmt.Sprintf(`{"command":"echo moment-%d && ls -la /var/log/step-%d","shell":"zsh","started_at":%q}`,
				seq, seq, baseTime.Add(time.Duration(seq)*time.Second+500*time.Millisecond).Format(time.RFC3339Nano)))
		readBody(t, cmdRes)
	}

	shareRes := authed(t, ts, http.MethodPost, "/runs/"+created.RunID+"/share", "{}")
	var share contract.ShareResponse
	if err := decodeJSON(t, shareRes, &share); err != nil {
		t.Fatal(err)
	}

	chromeArgs := []string{"--force-device-scale-factor=1", "--remote-debugging-address=127.0.0.1"}
	if ln, err := net.Listen("tcp", "127.0.0.1:9222"); err == nil {
		_ = ln.Close()
		chromeArgs = append(chromeArgs, "--remote-debugging-port=9222")
	}
	port, ws, logBuf := launchChrome(t, chromeArgs...)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	setChromeWindow(t, port, ws, 1280, 760)
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + share.ShareID})
	time.Sleep(400 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!window.__step && window.__step.view === "context" && !document.getElementById("contextview").hidden && document.querySelectorAll("#contextlist .ctx-card").length === 16 && document.getElementById("stepstatus").getAttribute("data-step-status") === "running"`)
	evalJS(t, ws, `window.__step.show(0); document.getElementById("mode-text").click()`)
	waitJS(t, ws, `window.__step.view === "raw" && window.__step.index === 0 && !document.getElementById("textview").hidden && document.querySelectorAll("#textlist .text-entry").length === 16`)
	waitJS(t, ws, `(function(){
		var imgs = document.querySelectorAll("#textlist img.text-shot");
		if (imgs.length < 2) return false;
		return imgs[0].complete && imgs[0].naturalWidth > 0;
	})()`)

	// Scroll both the page window and #textlist well away from top (while active index is 0 at top),
	// and tag an existing screenshot <img> to confirm it is reused without re-creating DOM media.
	type scrollMetrics struct {
		WinY    int `json:"winY"`
		ListTop int `json:"listTop"`
		Count   int `json:"count"`
		Reused  int `json:"reused"`
	}
	parseMetrics := func(raw string) scrollMetrics {
		t.Helper()
		var m scrollMetrics
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			t.Fatalf("parse metrics %q: %v", raw, err)
		}
		return m
	}

	beforeText := parseMetrics(evalJS(t, ws, `(function(){
		var list = document.getElementById("textlist");
		var imgs = list.querySelectorAll("img.text-shot");
		for (var i = 0; i < imgs.length; i++) imgs[i].__reusedMarker = true;
		window.scrollTo(0, 320);
		list.scrollTop = 480;
		return JSON.stringify({
			winY: Math.round(window.scrollY),
			listTop: Math.round(list.scrollTop),
			count: list.querySelectorAll(".text-entry").length,
			reused: imgs.length
		});
	})()`))
	if beforeText.WinY < 100 || beforeText.ListTop < 250 {
		t.Fatalf("expected scrollable page and #textlist before live update, got %+v", beforeText)
	}

	// Daemon appends a new screenshot + command while user is scrolled down in Text view (active index === 0).
	up9 := postFrame(t, ts, created.RunID, contract.Frame{
		Seq:         9,
		Trigger:     contract.TriggerClick,
		Ts:          time.Now().UTC().Format(time.RFC3339Nano),
		X:           310,
		Y:           240,
		WindowTitle: "Live Daemon Frame 9",
		App:         "Chrome",
	}, false)
	putPNG(t, up9.UploadURL, gridLabeled(t, "Shot 9", 310, 240))
	cmd9 := authed(t, ts, http.MethodPost, "/runs/"+created.RunID+"/commands", `{"command":"echo live-moment-9","shell":"zsh"}`)
	readBody(t, cmd9)

	waitJS(t, ws, `document.querySelectorAll("#textlist .text-entry").length === 18`)
	afterText := parseMetrics(evalJS(t, ws, `(function(){
		var list = document.getElementById("textlist");
		var reused = 0;
		Array.prototype.forEach.call(list.querySelectorAll("img.text-shot"), function(im){
			if (im.__reusedMarker) reused++;
		});
		return JSON.stringify({
			winY: Math.round(window.scrollY),
			listTop: Math.round(list.scrollTop),
			count: list.querySelectorAll(".text-entry").length,
			reused: reused
		});
	})()`))
	if diff := afterText.WinY - beforeText.WinY; diff < -4 || diff > 4 {
		t.Fatalf("window.scrollY jumped during live update: before=%d after=%d", beforeText.WinY, afterText.WinY)
	}
	if diff := afterText.ListTop - beforeText.ListTop; diff < -4 || diff > 4 {
		t.Fatalf("#textlist.scrollTop jumped during live update: before=%d after=%d", beforeText.ListTop, afterText.ListTop)
	}
	if afterText.Reused != 8 {
		t.Fatalf("expected all 8 prior screenshot <img> elements reused, got %d", afterText.Reused)
	}

	// Also verify when active index is at tail (wasAtTail === true) and user scrolled partway up #textlist:
	// adding another daemon moment must still not yank #textlist scroll!
	beforeTail := parseMetrics(evalJS(t, ws, `(function(){
		window.__step.show(17, {keepTextScroll: true});
		var list = document.getElementById("textlist");
		list.scrollTop = 360;
		window.scrollTo(0, 280);
		return JSON.stringify({
			winY: Math.round(window.scrollY),
			listTop: Math.round(list.scrollTop),
			count: list.querySelectorAll(".text-entry").length,
			reused: 0
		});
	})()`))
	cmd10 := authed(t, ts, http.MethodPost, "/runs/"+created.RunID+"/commands", `{"command":"echo live-moment-10","shell":"zsh"}`)
	readBody(t, cmd10)
	waitJS(t, ws, `document.querySelectorAll("#textlist .text-entry").length === 19`)
	afterTail := parseMetrics(evalJS(t, ws, `(function(){
		var list = document.getElementById("textlist");
		return JSON.stringify({
			winY: Math.round(window.scrollY),
			listTop: Math.round(list.scrollTop),
			count: list.querySelectorAll(".text-entry").length,
			reused: 0
		});
	})()`))
	if diff := afterTail.WinY - beforeTail.WinY; diff < -4 || diff > 4 {
		t.Fatalf("window.scrollY jumped when at tail: before=%d after=%d", beforeTail.WinY, afterTail.WinY)
	}
	if diff := afterTail.ListTop - beforeTail.ListTop; diff < -4 || diff > 4 {
		t.Fatalf("#textlist.scrollTop jumped when at tail: before=%d after=%d", beforeTail.ListTop, afterTail.ListTop)
	}

	// Switch to Context view, select moment 0, scroll #contextscroll down, and push another daemon moment.
	evalJS(t, ws, `window.__step.show(0); document.getElementById("mode-context").click()`)
	waitJS(t, ws, `window.__step.view === "context" && !document.getElementById("contextview").hidden && document.querySelectorAll("#contextlist .ctx-card").length === 19`)
	beforeCtx := parseMetrics(evalJS(t, ws, `(function(){
		var sc = document.getElementById("contextscroll");
		sc.scrollTop = 520;
		window.scrollTo(0, 300);
		return JSON.stringify({
			winY: Math.round(window.scrollY),
			listTop: Math.round(sc.scrollTop),
			count: document.querySelectorAll("#contextlist .ctx-card").length,
			reused: 0
		});
	})()`))
	if beforeCtx.ListTop < 250 {
		t.Fatalf("expected #contextscroll to scroll before live update, got %+v", beforeCtx)
	}

	cmd11 := authed(t, ts, http.MethodPost, "/runs/"+created.RunID+"/commands", `{"command":"echo live-moment-11","shell":"zsh"}`)
	readBody(t, cmd11)
	waitJS(t, ws, `document.querySelectorAll("#contextlist .ctx-card").length === 20`)
	afterCtx := parseMetrics(evalJS(t, ws, `(function(){
		var sc = document.getElementById("contextscroll");
		return JSON.stringify({
			winY: Math.round(window.scrollY),
			listTop: Math.round(sc.scrollTop),
			count: document.querySelectorAll("#contextlist .ctx-card").length,
			reused: 0
		});
	})()`))
	if diff := afterCtx.WinY - beforeCtx.WinY; diff < -4 || diff > 4 {
		t.Fatalf("window.scrollY jumped in Context view: before=%d after=%d", beforeCtx.WinY, afterCtx.WinY)
	}
	if diff := afterCtx.ListTop - beforeCtx.ListTop; diff < -4 || diff > 4 {
		t.Fatalf("#contextscroll.scrollTop jumped in Context view: before=%d after=%d", beforeCtx.ListTop, afterCtx.ListTop)
	}
	time.Sleep(500 * time.Millisecond)
}

func TestLiveStartNotificationWaitsForContextAndSyncsLive(t *testing.T) {
	t.Parallel()
	requireChrome(t)
	ts := newTestServer(t)

	// 1. Verify bare SessionStart OTLP span does NOT create an empty run or emit run_started,
	//    and UserPromptSubmit emits run_started AFTER trace events are stored (with prompt label + Reading prompt stage).
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	sseReq, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/app/live/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	sseReq.Header.Set("Authorization", "Bearer "+testToken)
	sseRes, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatal(err)
	}
	defer sseRes.Body.Close()

	msgs := make(chan livePayload, 16)
	go func() {
		sc := bufio.NewScanner(sseRes.Body)
		sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for sc.Scan() {
			line := sc.Text()
			if strings.HasPrefix(line, "data: ") {
				var p livePayload
				if json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &p) == nil {
					msgs <- p
				}
			}
		}
	}()

	waitReason := func(want string) livePayload {
		t.Helper()
		deadline := time.After(4 * time.Second)
		for {
			select {
			case p := <-msgs:
				if p.Reason == want {
					return p
				}
			case <-deadline:
				t.Fatalf("timed out waiting for live payload reason %q", want)
			}
		}
	}
	_ = waitReason("snapshot")

	bareSessionOTLP := &colltrace.ExportTraceServiceRequest{
		ResourceSpans: []*tracepb.ResourceSpans{{
			ScopeSpans: []*tracepb.ScopeSpans{{
				Spans: []*tracepb.Span{{
					SpanId:            []byte{9, 1, 9, 1, 9, 1, 9, 1},
					Name:              "gen_ai.client.hook.SessionStart",
					StartTimeUnixNano: uint64(time.Now().UnixNano()),
					EndTimeUnixNano:   uint64(time.Now().Add(5 * time.Millisecond).UnixNano()),
					Attributes: []*commonpb.KeyValue{
						{Key: "step23.session_id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "gemini-agent-session-only"}}},
						{Key: "gen_ai.client.hook.event", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "SessionStart"}}},
						{Key: "gen_ai.client.name", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "gemini"}}},
					},
				}},
			}},
		}},
	}
	rawBare, _ := protojson.Marshal(bareSessionOTLP)
	bareRes := authed(t, ts, http.MethodPost, "/v1/traces", string(rawBare))
	readBody(t, bareRes)
	if bareRes.StatusCode != http.StatusOK {
		t.Fatalf("bare SessionStart status=%d", bareRes.StatusCode)
	}

	snapRes := authed(t, ts, http.MethodGet, "/app/live/snapshot", "")
	var snapAfterBare livePayload
	if err := decodeJSON(t, snapRes, &snapAfterBare); err != nil {
		t.Fatal(err)
	}
	if len(snapAfterBare.Agents) != 0 {
		t.Fatalf("bare SessionStart should not create an empty live agent, got %+v", snapAfterBare.Agents)
	}

	// Now send UserPromptSubmit on that same session -> run_started already includes prompt label, model, and planning stage!
	promptOTLP := &colltrace.ExportTraceServiceRequest{
		ResourceSpans: []*tracepb.ResourceSpans{{
			ScopeSpans: []*tracepb.ScopeSpans{{
				Spans: []*tracepb.Span{{
					SpanId:            []byte{9, 2, 9, 2, 9, 2, 9, 2},
					Name:              "gen_ai.client.hook.UserPromptSubmit",
					StartTimeUnixNano: uint64(time.Now().UnixNano()),
					EndTimeUnixNano:   uint64(time.Now().Add(5 * time.Millisecond).UnixNano()),
					Attributes: []*commonpb.KeyValue{
						{Key: "step23.session_id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "gemini-agent-session-only"}}},
						{Key: "gen_ai.client.hook.event", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "UserPromptSubmit"}}},
						{Key: "gen_ai.client.name", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "gemini"}}},
						{Key: "gen_ai.request.model", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "gemini-4-carbon-medium"}}},
						{Key: "gen_ai.input.messages", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "Clarify live comment reaction banner"}}},
					},
				}},
			}},
		}},
	}
	rawPrompt, _ := protojson.Marshal(promptOTLP)
	promptRes := authed(t, ts, http.MethodPost, "/v1/traces", string(rawPrompt))
	readBody(t, promptRes)

	startedEv := waitReason("run_started")
	if len(startedEv.Agents) != 1 {
		t.Fatalf("expected 1 agent on UserPromptSubmit, got %d", len(startedEv.Agents))
	}
	if startedEv.Agents[0].Label != "Clarify live comment reaction banner" || startedEv.Agents[0].Stage != "planning" || startedEv.Agents[0].Model != "gemini-4-carbon-medium" {
		t.Fatalf("expected run_started to carry committed prompt + model, got %+v", startedEv.Agents[0])
	}
	finFirst := authed(t, ts, http.MethodPost, "/runs/"+startedEv.Agents[0].RunID+"/finalize", "{}")
	readBody(t, finFirst)
	_ = waitReason("run_completed")

	// 2. Open the live widget in Chrome and verify:
	//    - A bare POST /runs (no human prompt) starts in the Background tab (quiet by default, no rail dot or popup).
	//    - As soon as a human prompt arrives, it promotes to Live, flashes the rail dot yellow, and opens the popup with the real title & model.
	//    - When a thought + tokens arrive while open, the popup live-updates its caption and token count!
	chromeArgs := []string{"--force-device-scale-factor=1", "--remote-debugging-address=127.0.0.1"}
	if ln, err := net.Listen("tcp", "127.0.0.1:9222"); err == nil {
		_ = ln.Close()
		chromeArgs = append(chromeArgs, "--remote-debugging-port=9222")
	}
	port, ws, logBuf := launchChrome(t, chromeArgs...)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	setChromeWindow(t, port, ws, 1280, 820)
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/steps"})
	time.Sleep(450 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	// Wait for the initial /app/live/snapshot bootstrap to complete before creating runs.
	waitJS(t, ws, `!!(window.__agentDock && window.__agentDock.isInitialized && window.__agentDock.isInitialized() && document.querySelector("[data-agent-dock]"))`)
	// Opt in to start pop-ups for this test, which verifies start popup prompt/thought live sync.
	evalJS(t, ws, `window.__agentDock.updatePrefs({startPopupsEnabled: true}); "ok"`)

	bareRunRes := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1280,"screen_h":720,"scale":1,"session_id":"bare-daemon-session"}`)
	var bareCreated contract.CreateRunResponse
	if err := decodeJSON(t, bareRunRes, &bareCreated); err != nil {
		t.Fatal(err)
	}

	// Without a human prompt, bareCreated is treated as a background task (quiet by default on rail & popup).
	waitJS(t, ws, `(function(){
		var bgBadge = document.querySelector('[data-tab-bg-count]');
		var railDot = document.querySelector('[data-rail-dots] [data-run-id="`+bareCreated.RunID+`"]');
		return bgBadge && bgBadge.textContent === "1" && !railDot;
	})()`)
	popHidden := evalJS(t, ws, `String(document.querySelector("[data-shot-pop]").hidden)`)
	if popHidden != "true" {
		t.Fatalf("expected bare start popup to remain hidden without a human prompt, got hidden=%s", popHidden)
	}

	// Now prompt arrives on that run -> promotes to foreground, flashes rail dot yellow, and opens popup with real prompt title & model!
	attachPrompt := &colltrace.ExportTraceServiceRequest{
		ResourceSpans: []*tracepb.ResourceSpans{{
			Resource: &resourcepb.Resource{
				Attributes: []*commonpb.KeyValue{
					{Key: "step23.run_id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: bareCreated.RunID}}},
				},
			},
			ScopeSpans: []*tracepb.ScopeSpans{{
				Spans: []*tracepb.Span{{
					SpanId:            []byte{7, 1, 7, 1, 7, 1, 7, 1},
					Name:              "gen_ai.client.hook.UserPromptSubmit",
					StartTimeUnixNano: uint64(time.Now().UnixNano()),
					EndTimeUnixNano:   uint64(time.Now().Add(5 * time.Millisecond).UnixNano()),
					Attributes: []*commonpb.KeyValue{
						{Key: "gen_ai.client.hook.event", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "UserPromptSubmit"}}},
						{Key: "gen_ai.request.model", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "gemini-4-carbon-medium"}}},
						{Key: "gen_ai.input.messages", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "Refactor step viewer comment composer"}}},
					},
				}},
			}},
		}},
	}
	rawAttachPrompt, _ := protojson.Marshal(attachPrompt)
	resAttachPrompt := authed(t, ts, http.MethodPost, "/v1/traces", string(rawAttachPrompt))
	readBody(t, resAttachPrompt)

	waitJS(t, ws, `(function(){
		var dot = document.querySelector('[data-rail-dots] [data-run-id="`+bareCreated.RunID+`"] .agent-dot.is-flash-yellow');
		var bgBadge = document.querySelector('[data-tab-bg-count]');
		var pop = document.querySelector("[data-shot-pop]");
		var title = document.querySelector("[data-shot-title]");
		var cap = document.querySelector("[data-shot-caption]");
		return !!dot && bgBadge && bgBadge.textContent === "0" &&
			pop && !pop.hidden &&
			title && title.textContent === "Refactor step viewer comment composer" &&
			cap && cap.textContent.indexOf("Reading prompt") >= 0 &&
			cap && cap.textContent.indexOf("gemini-4-carbon-medium") >= 0;
	})()`)

	// Next, a thought + token usage arrives while the start popup is still open -> caption & tokens sync live!
	attachThought := &colltrace.ExportTraceServiceRequest{
		ResourceSpans: []*tracepb.ResourceSpans{{
			Resource: &resourcepb.Resource{
				Attributes: []*commonpb.KeyValue{
					{Key: "step23.run_id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: bareCreated.RunID}}},
				},
			},
			ScopeSpans: []*tracepb.ScopeSpans{{
				Spans: []*tracepb.Span{{
					SpanId:            []byte{7, 2, 7, 2, 7, 2, 7, 2},
					Name:              "gen_ai.client.hook.afterAgentThought",
					StartTimeUnixNano: uint64(time.Now().Add(time.Second).UnixNano()),
					EndTimeUnixNano:   uint64(time.Now().Add(2 * time.Second).UnixNano()),
					Attributes: []*commonpb.KeyValue{
						{Key: "gen_ai.client.hook.event", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "afterAgentThought"}}},
						{Key: "gen_ai.request.model", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "gemini-4-carbon-medium"}}},
						{Key: "gen_ai.output.messages", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "Checking step_html.go comment composer state"}}},
						{Key: "gen_ai.usage.input_tokens", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: 12700}}},
						{Key: "gen_ai.usage.output_tokens", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: 200}}},
					},
				}},
			}},
		}},
	}
	rawAttachThought, _ := protojson.Marshal(attachThought)
	resAttachThought := authed(t, ts, http.MethodPost, "/v1/traces", string(rawAttachThought))
	readBody(t, resAttachThought)

	waitJS(t, ws, `(function(){
		var pop = document.querySelector("[data-shot-pop]");
		var cap = document.querySelector("[data-shot-caption]");
		var tok = document.querySelector("[data-shot-tokens]");
		return pop && !pop.hidden &&
			cap && cap.textContent.indexOf("Thinking · Checking step_html.go comment composer state") === 0 &&
			tok && tok.textContent === "12.9k tokens";
	})()`)
	time.Sleep(500 * time.Millisecond)
}

func TestLiveWidgetQuotaLimitsAndBlockedAlert(t *testing.T) {
	t.Parallel()
	requireChrome(t)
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

	port, ws, logBuf := launchChrome(t, "--force-device-scale-factor=1")
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/steps"})
	time.Sleep(300 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!(window.__agentDock && window.__agentDock.getQuota())`)

	// 1. Initial Free quota (0 / 300 runs): bar shows Free & 0 / 300 runs; rail warning is hidden.
	initState := evalJS(t, ws, `[
		document.querySelector("[data-dock-quota]").getAttribute("data-quota-state"),
		document.querySelector("[data-quota-plan]").textContent,
		document.querySelector("[data-quota-nums]").textContent,
		String(document.querySelector("[data-rail-quota]").hidden),
		String(document.querySelector("[data-quota-banner]").hidden)
	].join("|")`)
	if initState != "ok|Free|0 / 300 runs|true|true" {
		t.Fatalf("unexpected initial quota UI: %q", initState)
	}

	// 2. Seed 295 finalized runs -> near-limit warning (295 / 300 · 5 left) & rail badge "5".
	now := time.Now().UTC()
	seedRun := func(idx int) {
		id := fmt.Sprintf("33333333-4444-4555-8666-%012x", idx+1)
		createdAt := now.Add(-time.Duration(idx+2) * time.Second).Format(time.RFC3339Nano)
		if err := srv.store.CreateRun(ctx, contract.Run{
			RunID: id, OrgID: ownerP.OrgID, ScreenW: 10, ScreenH: 10, Scale: 1, CreatedAt: createdAt,
		}); err != nil {
			t.Fatal(err)
		}
		if err := srv.accounts.InsertRun(ctx, ownerP, tenant.RunMeta{
			ID: id, OwnerEmail: testOwner, Name: fmt.Sprintf("hist-%d", idx),
			Visibility: "private", ScreenW: 10, ScreenH: 10, CreatedAt: createdAt,
		}); err != nil {
			t.Fatal(err)
		}
		if err := srv.accounts.MarkFinal(ctx, ownerP, id); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 295; i++ {
		seedRun(i)
	}
	srv.notifyLive(ownerP.OrgID, "settings_changed", "")

	waitJS(t, ws, `document.querySelector("[data-dock-quota]").getAttribute("data-quota-state") === "warn"`)
	warnState := evalJS(t, ws, `[
		document.querySelector("[data-quota-nums]").textContent,
		String(document.querySelector("[data-rail-quota]").hidden),
		document.querySelector("[data-rail-quota]").textContent
	].join("|")`)
	if warnState != "295 / 300 · 5 left|false|5" {
		t.Fatalf("unexpected near-limit quota UI: %q", warnState)
	}

	// 3. Seed up to 300 runs and trigger a blocked 301st run via OTLP -> live widget flashes quota alert!
	for i := 295; i < 300; i++ {
		seedRun(i)
	}
	overOTLP := postOTLP(t, ts, testToken, "application/json", traceJSON(t, "blocked-sess-301", "", "Fix checkout webhook"))
	if overOTLP.code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on 301st OTLP run, got %d", overOTLP.code)
	}

	waitJS(t, ws, `(function(){
		var pop = document.querySelector("[data-shot-pop]");
		return pop && !pop.hidden && pop.getAttribute("data-flash-kind") === "quota";
	})()`)
	limitState := evalJS(t, ws, `[
		document.querySelector("[data-shot-title]").textContent,
		document.querySelector("[data-shot-link]").textContent,
		document.querySelector("[data-shot-caption]").textContent,
		document.querySelector("[data-dock-quota]").getAttribute("data-quota-state"),
		document.querySelector("[data-rail-quota]").getAttribute("data-quota-state"),
		String(document.querySelector("[data-quota-banner]").hidden)
	].join("|")`)
	if limitState != "Run paused · Fix checkout webhook|Upgrade →|300 / 300 monthly runs used on Free|limit|limit|false" {
		t.Fatalf("unexpected limit-reached UI: %q", limitState)
	}

	// Clicking the rail quota warning expands the live panel.
	evalJS(t, ws, `(function(){ document.querySelector("[data-rail-quota]").click(); return "ok"; })()`)
	waitJS(t, ws, `window.__agentDock.isExpanded() === true`)

	// 4. Upgrading the org to Pro updates the live widget immediately and clears the limit alert.
	if err := srv.accounts.SetPlan(ctx, ownerP.OrgID, "pro", "active", "cus_live", "sub_live"); err != nil {
		t.Fatal(err)
	}
	srv.notifyLive(ownerP.OrgID, "plan_updated", "")

	waitJS(t, ws, `document.querySelector("[data-dock-quota]").getAttribute("data-quota-state") === "ok"`)
	proState := evalJS(t, ws, `[
		document.querySelector("[data-quota-plan]").textContent,
		document.querySelector("[data-quota-nums]").textContent,
		document.querySelector("[data-quota-link]").textContent,
		String(document.querySelector("[data-quota-banner]").hidden),
		String(document.querySelector("[data-rail-quota]").hidden),
		String(document.querySelector("[data-shot-pop]").hidden)
	].join("|")`)
	if proState != "Pro|300 / 3000 runs|Manage|true|true|true" {
		t.Fatalf("unexpected upgraded Pro quota UI: %q", proState)
	}
	time.Sleep(500 * time.Millisecond)
}

func TestLiveWidgetBackgroundTabDefaultOffNotifsAndWebUITuningInChrome(t *testing.T) {
	t.Parallel()
	requireChrome(t)
	ts := newTestServer(t)

	chromeArgs := []string{"--force-device-scale-factor=1", "--remote-debugging-address=127.0.0.1"}
	if ln, err := net.Listen("tcp", "127.0.0.1:9222"); err == nil {
		_ = ln.Close()
		chromeArgs = append(chromeArgs, "--remote-debugging-port=9222")
	}
	port, ws, logBuf := launchChrome(t, chromeArgs...)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	setChromeWindow(t, port, ws, 1280, 900)

	// 1. Open /app/steps and verify initial snapshot has notify_background=false and notify_plugins=false by default.
	snapRes := sessionReq(t, http.MethodGet, ts.URL+"/app/live/snapshot", "", testOwner)
	var initSnap livePayload
	if err := decodeJSON(t, snapRes, &initSnap); err != nil {
		t.Fatal(err)
	}
	if initSnap.NotifyBackground == nil || *initSnap.NotifyBackground != false {
		t.Fatalf("expected notify_background=false by default, got %v", initSnap.NotifyBackground)
	}
	if initSnap.NotifyPlugins == nil || *initSnap.NotifyPlugins != false {
		t.Fatalf("expected notify_plugins=false by default, got %v", initSnap.NotifyPlugins)
	}

	// Seed 1 completed foreground run and 1 completed background run before opening the page
	// to verify tab badges ignore completed tasks from the initial snapshot.
	fgDoneRes := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1280,"screen_h":720,"scale":1,"run_name":"Completed Foreground Step","prompt":"Earlier foreground task"}`)
	var fgDoneCreated contract.CreateRunResponse
	if err := decodeJSON(t, fgDoneRes, &fgDoneCreated); err != nil {
		t.Fatal(err)
	}
	authed(t, ts, http.MethodPost, "/runs/"+fgDoneCreated.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	bgDoneRes := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1280,"screen_h":720,"scale":1,"is_background":true,"background_kind":"command","run_name":"Completed Bg Build","prompt":"npm run build"}`)
	var bgDoneCreated contract.CreateRunResponse
	if err := decodeJSON(t, bgDoneRes, &bgDoneCreated); err != nil {
		t.Fatal(err)
	}
	authed(t, ts, http.MethodPost, "/runs/"+bgDoneCreated.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/steps"})
	time.Sleep(450 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!(window.__agentDock && window.__agentDock.isInitialized && window.__agentDock.isInitialized() && document.querySelector("[data-agent-dock]"))`)
	waitJS(t, ws, `document.querySelector("[data-tab-live-count]").textContent === "0" && document.querySelector("[data-tab-bg-count]").textContent === "0" && document.querySelector("[data-tab-plugins-count]").textContent === "0"`)

	// 2. Start 1 foreground agent and 2 background agents (subagent + command).
	fgRes := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1280,"screen_h":720,"scale":1,"run_name":"Implement Checkout Page","prompt":"Build checkout form"}`)
	var fgCreated contract.CreateRunResponse
	if err := decodeJSON(t, fgRes, &fgCreated); err != nil {
		t.Fatal(err)
	}
	waitJS(t, ws, `!!document.querySelector('[data-rail-dots] [data-run-id="`+fgCreated.RunID+`"]')`)
	evalJS(t, ws, `document.querySelector("[data-shot-close]").click()`)
	waitJS(t, ws, `document.querySelector("[data-shot-pop]").hidden === true`)

	bgSubRes := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1280,"screen_h":720,"scale":1,"is_background":true,"background_kind":"subagent","previous_step":"`+fgCreated.RunID+`","run_name":"QA Browser Subagent","prompt":"Verify checkout validation"}`)
	var bgSubCreated contract.CreateRunResponse
	if err := decodeJSON(t, bgSubRes, &bgSubCreated); err != nil {
		t.Fatal(err)
	}
	bgCmdRes := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1280,"screen_h":720,"scale":1,"is_background":true,"background_kind":"command","previous_step":"`+fgCreated.RunID+`","run_name":"npm run typecheck","prompt":"npm run typecheck"}`)
	var bgCmdCreated contract.CreateRunResponse
	if err := decodeJSON(t, bgCmdRes, &bgCmdCreated); err != nil {
		t.Fatal(err)
	}
	// Upload a screenshot on the background subagent -> DOES pop open [data-shot-pop] by default even while background notifications are off (rail still stays foreground-only)!
	upBg := postFrame(t, ts, bgSubCreated.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: time.Now().UTC().Format(time.RFC3339Nano),
		X: 200, Y: 140, WindowTitle: "Subagent QA", App: "Chrome",
	}, false)
	putPNG(t, upBg.UploadURL, gridLabeled(t, "Subagent QA", 200, 140))

	waitJS(t, ws, `document.querySelector("[data-tab-live-count]").textContent === "1" && document.querySelector("[data-tab-bg-count]").textContent === "2" && !document.querySelector("[data-shot-pop]").hidden && document.querySelector("[data-shot-pop]").getAttribute("data-flash-kind") === "shot" && document.querySelector("[data-shot-title]").textContent === "QA Browser Subagent"`)

	// Verify background agents do NOT appear on the rail, while the background screenshot popup IS shown with its thumbnail.
	bgDefaultState := evalJS(t, ws, `JSON.stringify({
		railCount: document.querySelectorAll("[data-rail-dots] [data-run-id]").length,
		railID: document.querySelector("[data-rail-dots] [data-run-id]") ? document.querySelector("[data-rail-dots] [data-run-id]").getAttribute("data-run-id") : "",
		shotPopHidden: document.querySelector("[data-shot-pop]").hidden,
		shotThumbHidden: document.querySelector("[data-shot-thumb-link]").hidden,
		shotKind: document.querySelector("[data-shot-pop]").getAttribute("data-flash-kind")
	})`)
	if bgDefaultState != `{"railCount":1,"railID":"`+fgCreated.RunID+`","shotPopHidden":false,"shotThumbHidden":false,"shotKind":"shot"}` {
		t.Fatalf("expected background screenshot popup with foreground-only rail by default, got %s", bgDefaultState)
	}
	evalJS(t, ws, `document.querySelector("[data-shot-close]").click()`)
	waitJS(t, ws, `document.querySelector("[data-shot-pop]").hidden === true`)

	// Expand live widget -> Live tab shows only foreground agent; Background tab shows both background agents with badges!
	evalJS(t, ws, `window.__agentDock.expand()`)
	waitJS(t, ws, `!document.querySelector("[data-dock-panel]").hidden && document.querySelectorAll("[data-running-list] [data-agent-row]").length === 1 && document.querySelector("[data-running-list] [data-agent-row]").getAttribute("data-agent-row") === "`+fgCreated.RunID+`"`)

	evalJS(t, ws, `document.querySelector('[data-dock-tab="background"]').click()`)
	waitJS(t, ws, `window.__agentDock.getTab() === "background" && document.querySelectorAll("[data-running-list] [data-agent-row]").length === 2`)
	bgBadges := evalJS(t, ws, `Array.prototype.map.call(document.querySelectorAll("[data-running-list] .agent-bg-pill"), function(el){ return el.textContent; }).sort().join(",")`)
	if bgBadges != "Bg cmd,Subagent" {
		t.Fatalf("expected background badges 'Bg cmd,Subagent', got %q", bgBadges)
	}
	saveShot(t, ws, "live-dock-background-tab.png")

	// 3. Navigate to /app/settings -> verify background notifications toggle is OFF by default and full UI tuning settings work!
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/settings"})
	time.Sleep(450 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.getElementById("pref-notify-background") && !!document.getElementById("live-overlay-settings")`)

	initSettingsState := evalJS(t, ws, `JSON.stringify({
		bgNotif: document.getElementById("pref-notify-background").checked,
		pluginsNotif: document.getElementById("pref-notify-plugins").checked,
		squadNotif: document.getElementById("pref-notify-squads").checked,
		teamNotif: document.getElementById("pref-notify-teams").checked,
		showLogo: document.getElementById("pref-show-logo").checked,
		stagePulse: document.getElementById("pref-stage-pulse").checked,
		startPopups: document.getElementById("pref-start-popups").checked,
		questionPopups: document.getElementById("pref-question-popups").checked,
		donePopups: document.getElementById("pref-done-popups").checked,
		screenshotPopups: document.getElementById("pref-screenshot-popups").checked,
		bgShotPopup: document.getElementById("pref-bg-shot-popup").checked,
		blurRadius: document.getElementById("pref-blur-radius").value,
		flashCount: document.getElementById("pref-flash-count").value,
		flashSpeed: document.getElementById("pref-flash-speed").value,
		shotSec: document.getElementById("pref-shot-sec").value
	})`)
	if initSettingsState != `{"bgNotif":false,"pluginsNotif":false,"squadNotif":true,"teamNotif":true,"showLogo":true,"stagePulse":true,"startPopups":false,"questionPopups":true,"donePopups":false,"screenshotPopups":true,"bgShotPopup":true,"blurRadius":"6","flashCount":"3","flashSpeed":"560","shotSec":"4.8"}` {
		t.Fatalf("unexpected initial web settings state: %s", initSettingsState)
	}
	evalJS(t, ws, `document.getElementById("live-notif-form").scrollIntoView({block:"center"})`)
	saveShot(t, ws, "web-settings-notifications.png")

	// Disable background screenshot popups -> background screenshot must NOT pop up, while foreground screenshot still pops up.
	evalJS(t, ws, `document.getElementById("pref-bg-shot-popup").click()`)
	waitJS(t, ws, `document.getElementById("ui-prefs-status").textContent === "Saved" && document.getElementById("pref-bg-shot-popup").checked === false`)
	upBg2 := postFrame(t, ts, bgSubCreated.RunID, contract.Frame{
		Seq: 2, Trigger: contract.TriggerClick, Ts: time.Now().UTC().Format(time.RFC3339Nano),
		X: 240, Y: 160, WindowTitle: "Subagent QA 2", App: "Chrome",
	}, false)
	putPNG(t, upBg2.UploadURL, gridLabeled(t, "Subagent QA 2", 240, 160))
	evalJS(t, ws, `window.__step23Live.refresh()`)
	time.Sleep(350 * time.Millisecond)
	if evalJS(t, ws, `String(document.querySelector("[data-shot-pop]").hidden)`) != "true" {
		t.Fatalf("expected background screenshot popup to stay hidden when pref-bg-shot-popup is off")
	}
	upFg1 := postFrame(t, ts, fgCreated.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: time.Now().UTC().Format(time.RFC3339Nano),
		X: 160, Y: 120, WindowTitle: "Checkout Screen", App: "Chrome",
	}, false)
	putPNG(t, upFg1.UploadURL, gridLabeled(t, "Checkout Screen", 160, 120))
	evalJS(t, ws, `window.__step23Live.refresh()`)
	waitJS(t, ws, `!document.querySelector("[data-shot-pop]").hidden && document.querySelector("[data-shot-title]").textContent === "Implement Checkout Page"`)

	// Disable ALL screenshot popups -> immediately closes the open screenshot popup and blocks subsequent foreground screenshots too.
	evalJS(t, ws, `document.getElementById("pref-screenshot-popups").click()`)
	waitJS(t, ws, `document.getElementById("pref-screenshot-popups").checked === false && document.querySelector("[data-shot-pop]").hidden === true`)
	upFg2 := postFrame(t, ts, fgCreated.RunID, contract.Frame{
		Seq: 2, Trigger: contract.TriggerClick, Ts: time.Now().UTC().Format(time.RFC3339Nano),
		X: 190, Y: 150, WindowTitle: "Checkout Screen 2", App: "Chrome",
	}, false)
	putPNG(t, upFg2.UploadURL, gridLabeled(t, "Checkout Screen 2", 190, 150))
	evalJS(t, ws, `window.__step23Live.refresh()`)
	time.Sleep(350 * time.Millisecond)
	if evalJS(t, ws, `String(document.querySelector("[data-shot-pop]").hidden)`) != "true" {
		t.Fatalf("expected foreground screenshot popup to stay hidden when pref-screenshot-popups is off")
	}

	// Re-enable screenshot popups for the Test Shot preview below, while leaving pref-bg-shot-popup off to verify DB persistence.
	evalJS(t, ws, `document.getElementById("pref-screenshot-popups").click()`)
	waitJS(t, ws, `document.getElementById("pref-screenshot-popups").checked === true`)

	// Turn ON background notifications -> saves to /app/settings, puts running background agents onto rail while keeping them in Background tab!
	evalJS(t, ws, `document.getElementById("pref-notify-background").click()`)
	waitJS(t, ws, `document.getElementById("live-notif-status").textContent === "Saved" && document.querySelectorAll("[data-rail-dots] [data-run-id]").length === 3 && document.querySelector("[data-tab-live-count]").textContent === "1" && document.querySelector("[data-tab-bg-count]").textContent === "2"`)

	// Tune UI settings on web (hide logo, adjust blur radius, pulse speed, flash count/speed, popup duration) and verify live DOM & CSS vars!
	evalJS(t, ws, `(function(){
		document.getElementById("pref-show-logo").click();
		var br = document.getElementById("pref-blur-radius"); br.value = "12"; br.dispatchEvent(new Event("change"));
		var pd = document.getElementById("pref-pulse-dur"); pd.value = "3.4"; pd.dispatchEvent(new Event("change"));
		var fc = document.getElementById("pref-flash-count"); fc.value = "5"; fc.dispatchEvent(new Event("change"));
		var fs = document.getElementById("pref-flash-speed"); fs.value = "420"; fs.dispatchEvent(new Event("change"));
		var ss = document.getElementById("pref-shot-sec"); ss.value = "7.5"; ss.dispatchEvent(new Event("change"));
		return "ok";
	})()`)
	waitJS(t, ws, `document.getElementById("ui-prefs-status").textContent === "Saved"`)
	tunedState := evalJS(t, ws, `JSON.stringify({
		showLogoAttr: document.querySelector("[data-agent-dock]").getAttribute("data-show-logo"),
		railLogoDisplay: getComputedStyle(document.querySelector(".agent-rail-logo")).display,
		blurVar: document.documentElement.style.getPropertyValue("--dot-blur-radius"),
		pulseVar: document.documentElement.style.getPropertyValue("--stage-pulse-duration"),
		flashCountVar: document.documentElement.style.getPropertyValue("--flash-iterations"),
		flashSpeedVar: document.documentElement.style.getPropertyValue("--flash-step-duration"),
		valBlur: document.getElementById("val-blur-radius").textContent,
		valFlashCount: document.getElementById("val-flash-count").textContent
	})`)
	if tunedState != `{"showLogoAttr":"false","railLogoDisplay":"none","blurVar":"12px","pulseVar":"3.4s","flashCountVar":"5","flashSpeedVar":"420ms","valBlur":"12px","valFlashCount":"5×"}` {
		t.Fatalf("unexpected tuned UI state on web: %s", tunedState)
	}

	// Test interactive "Test Shot" preview button on Web Settings -> opens preview dot & dock screenshot preview cleanly under CSP!
	evalJS(t, ws, `document.getElementById("live-overlay-settings").scrollIntoView({block:"start"})`)
	evalJS(t, ws, `document.querySelector('[data-test="shot"]').click()`)
	waitJS(t, ws, `(function(){
		var pop = document.querySelector("[data-shot-pop]");
		var img = document.querySelector("[data-shot-img]");
		return pop && !pop.hidden && img && img.complete && img.naturalWidth > 0 && document.getElementById("preview-dot").classList.contains("is-shot");
	})()`)
	saveShot(t, ws, "web-settings-ui-tuning.png")

	// Clear localStorage and reload /app/settings -> hydrates saved UI preferences from server DB!
	evalJS(t, ws, `localStorage.removeItem("step23_web_ui_prefs_v1")`)
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/settings"})
	time.Sleep(450 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.getElementById("pref-blur-radius").value === "12" && document.getElementById("pref-show-logo").checked === false && document.getElementById("pref-notify-background").checked === true && document.getElementById("pref-bg-shot-popup").checked === false && document.getElementById("pref-screenshot-popups").checked === true`)

	// Click "Reset defaults" -> resets blinking & animation sliders and screenshot popup toggles to defaults while preserving showLogo.
	evalJS(t, ws, `document.getElementById("btn-reset-blink").click()`)
	waitJS(t, ws, `document.getElementById("pref-blur-radius").value === "6" && document.getElementById("pref-flash-count").value === "3" && document.getElementById("pref-bg-shot-popup").checked === true && document.getElementById("pref-screenshot-popups").checked === true && document.getElementById("pref-show-logo").checked === false`)

	// Finalize foreground run and 1 background run -> tab counts immediately drop to running-only counts (0 and 1).
	authed(t, ts, http.MethodPost, "/runs/"+fgCreated.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()
	authed(t, ts, http.MethodPost, "/runs/"+bgCmdCreated.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()
	waitJS(t, ws, `document.querySelector("[data-tab-live-count]").textContent === "0" && document.querySelector("[data-tab-bg-count]").textContent === "1"`)
	time.Sleep(900 * time.Millisecond)
}

func TestLiveWidgetPromptTooltipInChrome(t *testing.T) {
	t.Parallel()
	requireChrome(t)
	ts := newTestServer(t)
	seedStep(t, ts)

	chromeArgs := []string{"--force-device-scale-factor=1"}
	if ln, err := net.Listen("tcp", "127.0.0.1:9222"); err == nil {
		_ = ln.Close()
		chromeArgs = append(chromeArgs, "--remote-debugging-address=127.0.0.1", "--remote-debugging-port=9222")
	}

	port, ws, logBuf := launchChrome(t, chromeArgs...)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	setChromeWindow(t, port, ws, 1280, 820)
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/steps"})
	time.Sleep(450 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	// Wait for the initial /app/live/snapshot bootstrap to complete so the newly created run
	// transitions after initialized=true and reliably opens the start flash popup.
	waitJS(t, ws, `!!(window.__agentDock && window.__agentDock.isInitialized && window.__agentDock.isInitialized() && document.querySelector("[data-agent-dock]"))`)
	// Give the start flash popup comfortable headroom under parallel CI load; this test explicitly opts into start pop-ups and closes it via [data-shot-close].
	evalJS(t, ws, `window.__agentDock.updatePrefs({shotPopupSec: 12, startPopupsEnabled: true}); "ok"`)

	fullPrompt := "Refactor the payment reconciliation worker so duplicate Stripe webhooks are idempotent across retries and dead-letter queues.\nAlso add metrics for retry backoff latency and verify zero dropped events."
	bodyBytes, err := json.Marshal(map[string]any{
		"screen_w": 1280,
		"screen_h": 720,
		"scale":    1,
		"prompt":   fullPrompt,
	})
	if err != nil {
		t.Fatal(err)
	}
	createRes := authed(t, ts, http.MethodPost, "/runs", string(bodyBytes))
	var created contract.CreateRunResponse
	if err := decodeJSON(t, createRes, &created); err != nil {
		t.Fatal(err)
	}

	// 1. Verify /app/live/snapshot carries the full multi-line prompt alongside the truncated 1-line label.
	snapRes := sessionReq(t, http.MethodGet, ts.URL+"/app/live/snapshot", "", testOwner)
	var snap livePayload
	if err := decodeJSON(t, snapRes, &snap); err != nil {
		t.Fatal(err)
	}
	var gotAgent *LiveAgent
	for i := range snap.Agents {
		if snap.Agents[i].RunID == created.RunID {
			gotAgent = &snap.Agents[i]
			break
		}
	}
	if gotAgent == nil {
		t.Fatalf("created run %s missing from /app/live/snapshot", created.RunID)
	}
	if gotAgent.Prompt != fullPrompt {
		t.Fatalf("snapshot prompt = %q, want %q", gotAgent.Prompt, fullPrompt)
	}
	if gotAgent.Label == fullPrompt || !strings.HasSuffix(gotAgent.Label, "…") {
		t.Fatalf("expected truncated 1-line label, got %q", gotAgent.Label)
	}

	hoverSelector := func(sel string) {
		var pt struct {
			X float64 `json:"x"`
			Y float64 `json:"y"`
		}
		deadline := time.Now().Add(15 * time.Second)
		var last string
		for time.Now().Before(deadline) {
			raw, err := evalRaw(ws, `(function(){
				var el = document.querySelector(`+strconv.Quote(sel)+`);
				if (!el) return "";
				var pop = el.closest("[data-shot-pop]");
				if (pop && typeof pop.getAnimations === "function") {
					var anims = pop.getAnimations();
					for (var i = 0; i < anims.length; i++) {
						if (anims[i].playState === "running") return "animating";
					}
				}
				var pb = el.closest("[data-panel-body]");
				if (pb && typeof el.scrollIntoView === "function") {
					el.scrollIntoView({ block: "nearest" });
				}
				var r = el.getBoundingClientRect();
				if (r.width <= 0 || r.height <= 0) return "empty";
				var x = Math.round(r.left + Math.min(24, r.width / 2));
				var y = Math.round(r.top + r.height / 2);
				var hit = document.elementFromPoint(x, y);
				if (!hit || (hit !== el && !el.contains(hit))) return "covered:" + (hit ? (hit.tagName + "." + hit.className) : "null");
				return JSON.stringify({x: x, y: y});
			})()`)
			if err == nil && strings.HasPrefix(raw, "{") {
				if jerr := json.Unmarshal([]byte(raw), &pt); jerr == nil {
					cdpCall(t, ws, "Input.dispatchMouseEvent", map[string]any{
						"type": "mouseMoved", "x": pt.X, "y": pt.Y,
					})
					return
				}
			}
			if err != nil {
				last = err.Error()
			} else {
				last = raw
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("selector %s not ready for hover, last=%s", sel, last)
	}

	// 2. Start flash popup appears -> hovering [data-shot-title] or [data-shot-caption] must NOT show any tooltip;
	//    instead clicking the inline expand button reveals the full multi-line prompt and collapses cleanly.
	waitJS(t, ws, `!!document.querySelector("[data-shot-pop]:not([hidden]) [data-shot-title]")`)
	hoverSelector("[data-shot-pop] [data-shot-title]")
	time.Sleep(200 * time.Millisecond)
	shotNoTip := evalJS(t, ws, `(function(){
		var tip = document.querySelector("[data-prompt-tooltip]");
		var st = document.querySelector("[data-shot-title]");
		var sc = document.querySelector("[data-shot-caption]");
		var btn = document.querySelector("[data-shot-title-expand]");
		return JSON.stringify({
			tipHidden: !tip || tip.hidden,
			titleHasAttr: st ? (st.hasAttribute("title") || st.hasAttribute("aria-describedby")) : true,
			capHasAttr: sc ? sc.hasAttribute("title") : true,
			expandVisible: !!(btn && !btn.hidden),
			expandHasTitle: btn ? btn.hasAttribute("title") : true,
			ariaExpanded: btn ? btn.getAttribute("aria-expanded") : ""
		});
	})()`)
	if shotNoTip != `{"tipHidden":true,"titleHasAttr":false,"capHasAttr":false,"expandVisible":true,"expandHasTitle":false,"ariaExpanded":"false"}` {
		t.Fatalf("unexpected shot popup collapsed/no-tooltip state: %s", shotNoTip)
	}
	evalJS(t, ws, `document.querySelector("[data-shot-title-expand]").click(); "ok"`)
	waitJS(t, ws, `(function(){
		var st = document.querySelector("[data-shot-title]");
		var btn = document.querySelector("[data-shot-title-expand]");
		var pop = document.querySelector("[data-shot-pop]");
		return st && st.classList.contains("is-expanded") && st.textContent === `+strconv.Quote(fullPrompt)+` &&
			btn && btn.getAttribute("aria-expanded") === "true" &&
			pop && pop.scrollWidth <= pop.clientWidth + 1;
	})()`)
	evalJS(t, ws, `document.querySelector("[data-shot-title-expand]").click(); "ok"`)
	waitJS(t, ws, `!document.querySelector("[data-shot-title]").classList.contains("is-expanded") && document.querySelector("[data-shot-title-expand]").getAttribute("aria-expanded") === "false"`)

	// Dismiss flash popup.
	evalJS(t, ws, `document.querySelector("[data-shot-close]").click()`)
	waitJS(t, ws, `document.querySelector("[data-shot-pop]").hidden === true`)

	// 3. Hover collapsed rail dot to open dot popover -> hovering [data-pop-title] does NOT open tooltip;
	//    clicking [data-pop-title-expand] expands full prompt inline while keeping popover open & in bounds.
	hoverSelector(`[data-rail-dots] [data-run-id="` + created.RunID + `"]`)
	waitJS(t, ws, `!document.querySelector("[data-dot-popover]").hidden`)
	hoverSelector("[data-dot-popover] [data-pop-title]")
	time.Sleep(200 * time.Millisecond)
	waitJS(t, ws, `(function(){
		var tip = document.querySelector("[data-prompt-tooltip]");
		var pt = document.querySelector("[data-pop-title]");
		var btn = document.querySelector("[data-pop-title-expand]");
		return (!tip || tip.hidden) && pt && !pt.hasAttribute("title") && !pt.hasAttribute("aria-describedby") && btn && !btn.hidden;
	})()`)
	evalJS(t, ws, `document.querySelector("[data-pop-title-expand]").click(); "ok"`)
	waitJS(t, ws, `(function(){
		var pop = document.querySelector("[data-dot-popover]");
		var pt = document.querySelector("[data-pop-title]");
		var btn = document.querySelector("[data-pop-title-expand]");
		if (!pop || pop.hidden || !pt || !btn) return false;
		var r = pop.getBoundingClientRect();
		return pt.classList.contains("is-expanded") &&
			pt.textContent === `+strconv.Quote(fullPrompt)+` &&
			btn.getAttribute("aria-expanded") === "true" &&
			r.left >= 0 && r.right <= window.innerWidth && r.top >= 0 && r.bottom <= window.innerHeight;
	})()`)
	time.Sleep(250 * time.Millisecond)

	// 4. Seed a second run with a short single-line prompt & command to confirm non-truncated lines do NOT show cluttering expand buttons.
	shortRes := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1280,"screen_h":720,"scale":1,"session_id":"sess-short-expand","session_title":"Quick check","prompt":"Run tests"}`)
	var shortRun contract.CreateRunResponse
	if err := decodeJSON(t, shortRes, &shortRun); err != nil {
		t.Fatal(err)
	}
	readBody(t, authed(t, ts, http.MethodPost, "/runs/"+shortRun.RunID+"/commands", `{"command":"go vet ./...","shell":"zsh"}`))

	// 5. Expand the live widget panel:
	//    - hovering .agent-session-title / .agent-item-title does NOT show any tooltip
	//    - clicking inline expand buttons expands session title & prompt without navigating
	//    - expanded prompt survives live SSE updates
	//    - long multi-line command populates activity_full and expands inline with monospace styling
	evalJS(t, ws, `document.querySelector("[data-dock-toggle]").click()`)
	sessCardSel := `[data-running-list] [data-session-card="run:` + created.RunID + `"]`
	sessTitleSel := sessCardSel + ` .agent-session-title`
	sessExpandSel := sessCardSel + ` > .agent-session-head > [data-expand-btn="session-title"]`
	waitJS(t, ws, `!!document.querySelector(`+strconv.Quote(sessTitleSel)+`) && !!document.querySelector('[data-agent-row="`+shortRun.RunID+`"]')`)
	evalJS(t, ws, `var sc = document.querySelector("[data-shot-pop]:not([hidden]) [data-shot-close]"); if (sc) sc.click(); "ok"`)
	// Verify short session/prompt/command hide their expand buttons.
	shortExpandState := evalJS(t, ws, `(function(){
		var sBtn = document.querySelector('[data-session-card="sess-short-expand"] > .agent-session-head > [data-expand-btn="session-title"]');
		var rBtn = document.querySelector('[data-agent-row="`+shortRun.RunID+`"] [data-expand-btn="item-title"]');
		var aBtn = document.querySelector('[data-agent-row="`+shortRun.RunID+`"] [data-expand-btn="item-activity"]');
		return JSON.stringify({
			sessHidden: !!(sBtn && sBtn.hidden),
			promptHidden: !!(rBtn && rBtn.hidden),
			cmdHidden: !!(aBtn && aBtn.hidden)
		});
	})()`)
	if shortExpandState != `{"sessHidden":true,"promptHidden":true,"cmdHidden":true}` {
		t.Fatalf("expected short single-line titles/commands to hide expand buttons, got %s", shortExpandState)
	}

	urlBefore := evalJS(t, ws, `window.location.href`)
	hoverSelector(sessTitleSel)
	time.Sleep(200 * time.Millisecond)
	waitJS(t, ws, `(function(){
		var tip = document.querySelector("[data-prompt-tooltip]");
		var sEl = document.querySelector(`+strconv.Quote(sessTitleSel)+`);
		var sBtn = document.querySelector(`+strconv.Quote(sessExpandSel)+`);
		return (!tip || tip.hidden) && sEl && !sEl.hasAttribute("title") && !sEl.hasAttribute("aria-describedby") && sBtn && !sBtn.hidden;
	})()`)
	evalJS(t, ws, `document.querySelector(`+strconv.Quote(sessExpandSel)+`).click(); "ok"`)
	waitJS(t, ws, `(function(){
		var sEl = document.querySelector(`+strconv.Quote(sessTitleSel)+`);
		var sBtn = document.querySelector(`+strconv.Quote(sessExpandSel)+`);
		return sEl && sEl.classList.contains("is-expanded") && sEl.textContent === `+strconv.Quote(fullPrompt)+` &&
			sBtn && sBtn.getAttribute("aria-expanded") === "true" && window.location.href === `+strconv.Quote(urlBefore)+`;
	})()`)
	// Collapse session title back so screenshot shows clean header + expanded prompt + expanded command.
	evalJS(t, ws, `document.querySelector(`+strconv.Quote(sessExpandSel)+`).click(); "ok"`)
	waitJS(t, ws, `!document.querySelector(`+strconv.Quote(sessTitleSel)+`).classList.contains("is-expanded")`)

	rowSel := `[data-running-list] [data-agent-row="` + created.RunID + `"]`
	rowTitleSel := rowSel + ` .agent-item-title`
	rowTitleExpandSel := rowSel + ` [data-expand-btn="item-title"]`
	hoverSelector(rowTitleSel)
	time.Sleep(200 * time.Millisecond)
	waitJS(t, ws, `(function(){
		var tip = document.querySelector("[data-prompt-tooltip]");
		var titleEl = document.querySelector(`+strconv.Quote(rowTitleSel)+`);
		var btn = document.querySelector(`+strconv.Quote(rowTitleExpandSel)+`);
		return (!tip || tip.hidden) && titleEl && !titleEl.hasAttribute("title") && !titleEl.hasAttribute("aria-describedby") && btn && !btn.hidden;
	})()`)
	evalJS(t, ws, `document.querySelector(`+strconv.Quote(rowTitleExpandSel)+`).click(); "ok"`)
	waitJS(t, ws, `(function(){
		var titleEl = document.querySelector(`+strconv.Quote(rowTitleSel)+`);
		var btn = document.querySelector(`+strconv.Quote(rowTitleExpandSel)+`);
		return titleEl && titleEl.classList.contains("is-expanded") && titleEl.textContent === `+strconv.Quote(fullPrompt)+` &&
			btn && btn.getAttribute("aria-expanded") === "true" && window.location.href === `+strconv.Quote(urlBefore)+`;
	})()`)

	// Trigger a live SSE update with a long multi-line command while the prompt is expanded.
	longCmd := "go test -v -count=1 ./internal/reconcile/... ./internal/api/... -run TestStripeWebhookIdempotency\necho \"done verifying retries\""
	wantFullCmd := "$ " + longCmd
	cmdPayload, _ := json.Marshal(map[string]any{"command": longCmd, "shell": "zsh"})
	cmdRes := authed(t, ts, http.MethodPost, "/runs/"+created.RunID+"/commands", string(cmdPayload))
	readBody(t, cmdRes)

	// Verify /app/live/snapshot carries truncated 1-line activity alongside full multi-line activity_full.
	snap2Res := sessionReq(t, http.MethodGet, ts.URL+"/app/live/snapshot", "", testOwner)
	var snap2 livePayload
	if err := decodeJSON(t, snap2Res, &snap2); err != nil {
		t.Fatal(err)
	}
	var gotCmdAgent *LiveAgent
	for i := range snap2.Agents {
		if snap2.Agents[i].RunID == created.RunID {
			gotCmdAgent = &snap2.Agents[i]
			break
		}
	}
	if gotCmdAgent == nil || gotCmdAgent.ActivityFull != wantFullCmd || !strings.HasSuffix(gotCmdAgent.Activity, "…") {
		t.Fatalf("unexpected command snapshot activity: agent=%+v", gotCmdAgent)
	}

	rowActSel := rowSel + ` .agent-item-activity`
	rowActExpandSel := rowSel + ` [data-expand-btn="item-activity"]`
	waitJS(t, ws, `(function(){
		var row = document.querySelector(`+strconv.Quote(rowSel)+`);
		var titleEl = document.querySelector(`+strconv.Quote(rowTitleSel)+`);
		var actBtn = document.querySelector(`+strconv.Quote(rowActExpandSel)+`);
		var tip = document.querySelector("[data-prompt-tooltip]");
		return row && row.textContent.indexOf("Running command") >= 0 &&
			titleEl && titleEl.classList.contains("is-expanded") && titleEl.textContent === `+strconv.Quote(fullPrompt)+` &&
			actBtn && !actBtn.hidden && (!tip || tip.hidden);
	})()`)

	// Hovering command line must NOT open tooltip; clicking its expand button reveals the full multi-line command.
	hoverSelector(rowActSel)
	time.Sleep(200 * time.Millisecond)
	waitJS(t, ws, `(function(){
		var tip = document.querySelector("[data-prompt-tooltip]");
		var act = document.querySelector(`+strconv.Quote(rowActSel)+`);
		return (!tip || tip.hidden) && act && !act.hasAttribute("title") && !act.hasAttribute("aria-describedby");
	})()`)
	evalJS(t, ws, `document.querySelector(`+strconv.Quote(rowActExpandSel)+`).click(); "ok"`)
	waitJS(t, ws, `(function(){
		var act = document.querySelector(`+strconv.Quote(rowActSel)+`);
		var btn = document.querySelector(`+strconv.Quote(rowActExpandSel)+`);
		var panel = document.querySelector("[data-dock-panel]");
		return act && act.classList.contains("is-expanded") && act.classList.contains("is-command") &&
			act.textContent === `+strconv.Quote(wantFullCmd)+` &&
			btn && btn.getAttribute("aria-expanded") === "true" &&
			panel && panel.scrollWidth <= panel.clientWidth + 1;
	})()`)
	saveShot(t, ws, "live-dock-prompt-command-expanded-web.png")
	time.Sleep(350 * time.Millisecond)

	// Collapsing command restores single-line ellipsis while keeping the expand button visible.
	evalJS(t, ws, `document.querySelector(`+strconv.Quote(rowActExpandSel)+`).click(); "ok"`)
	waitJS(t, ws, `(function(){
		var act = document.querySelector(`+strconv.Quote(rowActSel)+`);
		var btn = document.querySelector(`+strconv.Quote(rowActExpandSel)+`);
		return act && !act.classList.contains("is-expanded") && act.textContent !== `+strconv.Quote(wantFullCmd)+` &&
			btn && !btn.hidden && btn.getAttribute("aria-expanded") === "false";
	})()`)

	// Collapse panel and verify dot popover command expand button also reveals full command with no tooltip.
	evalJS(t, ws, `document.querySelector("[data-dock-collapse]").click(); "ok"`)
	hoverSelector(`[data-rail-dots] [data-run-id="` + created.RunID + `"]`)
	waitJS(t, ws, `!document.querySelector("[data-dot-popover]").hidden && !document.querySelector("[data-pop-activity-expand]").hidden`)
	hoverSelector("[data-dot-popover] [data-pop-activity]")
	time.Sleep(200 * time.Millisecond)
	waitJS(t, ws, `document.querySelector("[data-prompt-tooltip]").hidden === true && !document.querySelector("[data-pop-activity]").hasAttribute("title")`)
	evalJS(t, ws, `document.querySelector("[data-pop-activity-expand]").click(); "ok"`)
	waitJS(t, ws, `document.querySelector("[data-pop-activity]").classList.contains("is-expanded") && document.querySelector("[data-pop-activity]").textContent === `+strconv.Quote(wantFullCmd))
	saveShot(t, ws, "live-dock-popover-expanded-web.png")

	// 6. Verify Desktop Live Widget (desktop/index.html + renderer.js + styles.css) has identical expand buttons & no prompt/command tooltips!
	desktopDir, err := filepath.Abs("../../../desktop")
	if err == nil {
		if _, statErr := os.Stat(filepath.Join(desktopDir, "index.html")); statErr == nil {
			const desktopMockBridge = `
				window.__desktopOpenUrls = [];
				window.__payloadListeners = [];
				window.step23Desktop = {
					getSettings: function() { return Promise.resolve({ state: "live", apiUrl: "https://api.23step.com", appUrl: "https://app.23step.com", hasToken: true, preferences: { hideOverlay: false, showLogo: true, notifyBackground: false, notifySquads: true, notifyTeams: true, stagePulseEnabled: true, stagePulseDurationSec: 2.3, blurRadiusPx: 6, startFlashEnabled: true, doneFlashEnabled: true, flashCount: 3, flashSpeedMs: 560, shotBlinkEnabled: true, shotPopupEnabled: true, shotPopupSec: 12 } }); },
					updateSettings: function() { return Promise.resolve({}); },
					resetBlinkSettings: function() { return Promise.resolve({}); },
					saveConnection: function() { return Promise.resolve({}); },
					openSettingsWindow: function() {},
					previewEffect: function() {},
					openExternal: function(u) { window.__desktopOpenUrls.push(u); },
					setInteractive: function() {},
					setLayoutState: function() {},
					onPayload: function(fn) { window.__payloadListeners.push(fn); },
					onSettingsUpdated: function() {},
					onPreviewEffect: function() {},
					onConnectionState: function() {},
					onToggleExpand: function() {}
				};
			`
			staticFS := http.FileServer(http.Dir(desktopDir))
			desktopSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/mock-bridge.js" {
					w.Header().Set("Content-Type", "application/javascript")
					_, _ = w.Write([]byte(desktopMockBridge))
					return
				}
				if r.URL.Path == "/index.html" {
					raw, rerr := os.ReadFile(filepath.Join(desktopDir, "index.html"))
					if rerr != nil {
						http.NotFound(w, r)
						return
					}
					html := strings.Replace(string(raw), "</head>", `<script src="./mock-bridge.js"></script></head>`, 1)
					w.Header().Set("Content-Type", "text/html; charset=utf-8")
					_, _ = w.Write([]byte(html))
					return
				}
				staticFS.ServeHTTP(w, r)
			}))
			t.Cleanup(desktopSrv.Close)

			rawSnap2, _ := json.Marshal(snap2)
			setChromeWindow(t, port, ws, 460, 820)
			cdpCall(t, ws, "Page.navigate", map[string]any{"url": desktopSrv.URL + "/index.html"})
			time.Sleep(450 * time.Millisecond)
			ws = waitPage(t, port, logBuf)
			waitJS(t, ws, `!!window.__desktopOverlay`)
			evalJS(t, ws, `var p = `+string(rawSnap2)+`; window.__payloadListeners.forEach(function(fn){ fn(p); }); window.__desktopOverlay.expand(); "ok"`)
			waitJS(t, ws, `!!document.querySelector(`+strconv.Quote(rowTitleExpandSel)+`) && !!document.querySelector(`+strconv.Quote(rowActExpandSel)+`)`)

			hoverSelector(rowTitleSel)
			time.Sleep(150 * time.Millisecond)
			hoverSelector(rowActSel)
			time.Sleep(150 * time.Millisecond)
			waitJS(t, ws, `document.querySelector("[data-prompt-tooltip]").hidden === true`)

			// Click desktop expand buttons for session title, prompt, and command -> expands inline without opening external URLs!
			evalJS(t, ws, `document.querySelector(`+strconv.Quote(sessExpandSel)+`).click(); document.querySelector(`+strconv.Quote(rowTitleExpandSel)+`).click(); document.querySelector(`+strconv.Quote(rowActExpandSel)+`).click(); "ok"`)
			waitJS(t, ws, `(function(){
				var sEl = document.querySelector(`+strconv.Quote(sessTitleSel)+`);
				var tEl = document.querySelector(`+strconv.Quote(rowTitleSel)+`);
				var aEl = document.querySelector(`+strconv.Quote(rowActSel)+`);
				var sShort = document.querySelector('[data-agent-row="`+shortRun.RunID+`"] [data-expand-btn="item-title"]');
				var panel = document.querySelector("[data-dock-panel]");
				return sEl && sEl.classList.contains("is-expanded") && sEl.textContent === `+strconv.Quote(fullPrompt)+` &&
					tEl && tEl.classList.contains("is-expanded") && tEl.textContent === `+strconv.Quote(fullPrompt)+` &&
					aEl && aEl.classList.contains("is-expanded") && aEl.classList.contains("is-command") && aEl.textContent === `+strconv.Quote(wantFullCmd)+` &&
					sShort && sShort.hidden &&
					window.__desktopOpenUrls.length === 0 &&
					panel && panel.scrollWidth <= panel.clientWidth + 1;
			})()`)
			// Re-deliver payload and ensure expanded state persists across live updates on Desktop too.
			evalJS(t, ws, `var p = `+string(rawSnap2)+`; window.__payloadListeners.forEach(function(fn){ fn(p); }); "ok"`)
			waitJS(t, ws, `document.querySelector(`+strconv.Quote(rowTitleSel)+`).classList.contains("is-expanded") && document.querySelector(`+strconv.Quote(rowActSel)+`).classList.contains("is-expanded")`)
			saveShot(t, ws, "live-dock-prompt-command-expanded-desktop.png")
		}
	}
	time.Sleep(300 * time.Millisecond)
}

func TestLiveWidgetSessionsAndExpandableCompletedRuns(t *testing.T) {
	t.Parallel()
	requireChrome(t)
	ts := newTestServer(t)

	// 1. Seed a completed multi-turn session ("Ops overview is slow") with 2 completed prompts.
	ops1Res := authed(t, ts, http.MethodPost, "/runs", `{
		"screen_w":1280,"screen_h":720,"scale":1,
		"session_id":"sess-ops",
		"session_title":"Ops overview is slow",
		"prompt":"Profile slow SQL queries on the ops overview endpoint"
	}`)
	var ops1 contract.CreateRunResponse
	if err := decodeJSON(t, ops1Res, &ops1); err != nil {
		t.Fatal(err)
	}
	authed(t, ts, http.MethodPost, "/runs/"+ops1.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	ops2Res := authed(t, ts, http.MethodPost, "/runs", `{
		"screen_w":1280,"screen_h":720,"scale":1,
		"session_id":"sess-ops",
		"session_title":"Ops overview is slow",
		"previous_step":"`+ops1.RunID+`",
		"prompt":"Add composite index on orders(org_id, created_unix) and benchmark"
	}`)
	var ops2 contract.CreateRunResponse
	if err := decodeJSON(t, ops2Res, &ops2); err != nil {
		t.Fatal(err)
	}
	authed(t, ts, http.MethodPost, "/runs/"+ops2.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	// 2. Seed an active multi-turn session ("Multi-currency checkout") with:
	//    - 2 completed foreground prompts
	//    - 1 running foreground prompt
	//    - 1 completed background command + 1 running background subagent
	cur1Res := authed(t, ts, http.MethodPost, "/runs", `{
		"screen_w":1280,"screen_h":720,"scale":1,
		"session_id":"sess-checkout",
		"session_title":"Multi-currency checkout",
		"prompt":"Add euro, pound, and yen support to checkout pricing"
	}`)
	var cur1 contract.CreateRunResponse
	if err := decodeJSON(t, cur1Res, &cur1); err != nil {
		t.Fatal(err)
	}
	authed(t, ts, http.MethodPost, "/runs/"+cur1.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	cur2Res := authed(t, ts, http.MethodPost, "/runs", `{
		"screen_w":1280,"screen_h":720,"scale":1,
		"session_id":"sess-checkout",
		"session_title":"Multi-currency checkout",
		"previous_step":"`+cur1.RunID+`",
		"prompt":"Check receipt email currency precision for zero-decimal yen"
	}`)
	var cur2 contract.CreateRunResponse
	if err := decodeJSON(t, cur2Res, &cur2); err != nil {
		t.Fatal(err)
	}
	authed(t, ts, http.MethodPost, "/runs/"+cur2.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	cur3Res := authed(t, ts, http.MethodPost, "/runs", `{
		"screen_w":1280,"screen_h":720,"scale":1,
		"session_id":"sess-checkout",
		"session_title":"Multi-currency checkout",
		"previous_step":"`+cur2.RunID+`",
		"prompt":"Fix order summary rounding and run full test suite"
	}`)
	var cur3 contract.CreateRunResponse
	if err := decodeJSON(t, cur3Res, &cur3); err != nil {
		t.Fatal(err)
	}

	bgDoneRes := authed(t, ts, http.MethodPost, "/runs", `{
		"screen_w":1280,"screen_h":720,"scale":1,
		"is_background":true,"background_kind":"command",
		"previous_step":"`+cur2.RunID+`",
		"run_name":"npm run test:currencies",
		"prompt":"npm run test:currencies"
	}`)
	var bgDone contract.CreateRunResponse
	if err := decodeJSON(t, bgDoneRes, &bgDone); err != nil {
		t.Fatal(err)
	}
	authed(t, ts, http.MethodPost, "/runs/"+bgDone.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	bgRunRes := authed(t, ts, http.MethodPost, "/runs", `{
		"screen_w":1280,"screen_h":720,"scale":1,
		"is_background":true,"background_kind":"subagent",
		"previous_step":"`+cur3.RunID+`",
		"run_name":"Browser QA Verifier",
		"prompt":"Verify JPY cart total in browser"
	}`)
	var bgRun contract.CreateRunResponse
	if err := decodeJSON(t, bgRunRes, &bgRun); err != nil {
		t.Fatal(err)
	}

	// Verify /app/live/snapshot carries session_title and session_url on all runs (including linked background runs).
	snapRes := sessionReq(t, http.MethodGet, ts.URL+"/app/live/snapshot", "", testOwner)
	var snap livePayload
	if err := decodeJSON(t, snapRes, &snap); err != nil {
		t.Fatal(err)
	}
	foundBgWithSess := false
	for _, ag := range snap.Agents {
		if ag.RunID == bgRun.RunID {
			foundBgWithSess = ag.SessionTitle == "Multi-currency checkout" && ag.SessionURL == "/app/sessions/sess-checkout"
		}
	}
	if !foundBgWithSess {
		t.Fatalf("expected background subagent to inherit session_title & session_url, got %+v", snap.Agents)
	}

	chromeArgs := []string{"--force-device-scale-factor=1", "--remote-debugging-address=127.0.0.1"}
	if ln, err := net.Listen("tcp", "127.0.0.1:9222"); err == nil {
		_ = ln.Close()
		chromeArgs = append(chromeArgs, "--remote-debugging-port=9222")
	}
	port, ws, logBuf := launchChrome(t, chromeArgs...)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	setChromeWindow(t, port, ws, 1280, 860)
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/steps"})
	time.Sleep(450 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!(window.__agentDock && document.querySelector("[data-agent-dock]"))`)

	// 3. Expand Web Live Widget and verify session organization + collapsed completed runs by default.
	evalJS(t, ws, `window.__agentDock.expand()`)
	waitJS(t, ws, `(function(){
		var activeCard = document.querySelector('[data-running-list] [data-session-card="sess-checkout"]');
		var doneCard = document.querySelector('[data-done-list] [data-session-card="sess-ops"]');
		return !!activeCard && !!doneCard;
	})()`)

	webCollapsedState := evalJS(t, ws, `JSON.stringify({
		activeTitle: document.querySelector('[data-running-list] [data-session-card="sess-checkout"] .agent-session-title').textContent,
		activeDoneBadge: document.querySelector('[data-running-list] [data-session-card="sess-checkout"] [data-session-done-count]').textContent,
		activeRunningPrompts: Array.prototype.map.call(document.querySelectorAll('[data-running-list] [data-session-card="sess-checkout"] .agent-item-title'), function(el){ return el.textContent; }),
		activeDoneListPresent: !!document.querySelector('[data-running-list] [data-session-done-list="sess-checkout"]'),
		checkoutInDoneSection: !!document.querySelector('[data-done-list] [data-session-card="sess-checkout"]'),
		opsTitle: document.querySelector('[data-done-list] [data-session-card="sess-ops"] .agent-session-title').textContent,
		opsDoneBadge: document.querySelector('[data-done-list] [data-session-card="sess-ops"] [data-session-done-count]').textContent,
		opsRenderedRows: document.querySelectorAll('[data-done-list] [data-session-card="sess-ops"] [data-agent-row]').length,
		panelOverflow: document.querySelector("[data-dock-panel]").scrollWidth > document.querySelector("[data-dock-panel]").clientWidth + 1
	})`)
	wantWebCollapsed := `{"activeTitle":"Multi-currency checkout","activeDoneBadge":"2 done","activeRunningPrompts":["Fix order summary rounding and run full test suite"],"activeDoneListPresent":false,"checkoutInDoneSection":false,"opsTitle":"Ops overview is slow","opsDoneBadge":"2 runs","opsRenderedRows":0,"panelOverflow":false}`
	if webCollapsedState != wantWebCollapsed {
		t.Fatalf("unexpected web collapsed session state:\ngot:  %s\nwant: %s", webCollapsedState, wantWebCollapsed)
	}
	saveShot(t, ws, "live-dock-sessions-web-collapsed.png")

	hoverSelector := func(sel string) {
		rawPt := evalJS(t, ws, `(function(){
			var el = document.querySelector(`+strconv.Quote(sel)+`);
			if (!el) return "";
			var r = el.getBoundingClientRect();
			return JSON.stringify({x: Math.round(r.left + Math.min(24, r.width / 2)), y: Math.round(r.top + r.height / 2)});
		})()`)
		if rawPt == "" {
			t.Fatalf("selector %s not found for hover", sel)
		}
		var pt struct {
			X float64 `json:"x"`
			Y float64 `json:"y"`
		}
		if err := json.Unmarshal([]byte(rawPt), &pt); err != nil {
			t.Fatal(err)
		}
		cdpCall(t, ws, "Input.dispatchMouseEvent", map[string]any{
			"type": "mouseMoved", "x": pt.X, "y": pt.Y,
		})
	}

	// Hovering session titles in the Web Live Widget must NOT open a tooltip; short titles keep their expand button hidden.
	webActiveSessTitleSel := `[data-running-list] [data-session-card="sess-checkout"] .agent-session-title`
	hoverSelector(webActiveSessTitleSel)
	time.Sleep(150 * time.Millisecond)
	waitJS(t, ws, `(function(){
		var tip = document.querySelector("[data-prompt-tooltip]");
		var el = document.querySelector(`+strconv.Quote(webActiveSessTitleSel)+`);
		var btn = document.querySelector('[data-running-list] [data-session-card="sess-checkout"] > .agent-session-head > [data-expand-btn="session-title"]');
		return (!tip || tip.hidden) && el && !el.hasAttribute("aria-describedby") && !el.hasAttribute("title") && btn && btn.hidden;
	})()`)

	webDoneSessTitleSel := `[data-done-list] [data-session-card="sess-ops"] .agent-session-title`
	hoverSelector(webDoneSessTitleSel)
	time.Sleep(150 * time.Millisecond)
	waitJS(t, ws, `(function(){
		var tip = document.querySelector("[data-prompt-tooltip]");
		var el = document.querySelector(`+strconv.Quote(webDoneSessTitleSel)+`);
		var btn = document.querySelector('[data-done-list] [data-session-card="sess-ops"] > .agent-session-head > [data-expand-btn="session-title"]');
		return (!tip || tip.hidden) && el && !el.hasAttribute("aria-describedby") && !el.hasAttribute("title") && btn && btn.hidden;
	})()`)

	// 4. Expand BOTH sessions on Web -> completed runs within each session now appear!
	evalJS(t, ws, `document.querySelector('[data-running-list] [data-session-toggle="sess-checkout"]').click()`)
	evalJS(t, ws, `document.querySelector('[data-done-list] [data-session-toggle="sess-ops"]').click()`)
	waitJS(t, ws, `document.querySelectorAll('[data-running-list] [data-session-done-list="sess-checkout"] [data-agent-row]').length === 2 && document.querySelectorAll('[data-done-list] [data-session-done-list="sess-ops"] [data-agent-row]').length === 2`)

	webExpandedPrompts := evalJS(t, ws, `JSON.stringify({
		checkoutDonePrompts: Array.prototype.map.call(document.querySelectorAll('[data-running-list] [data-session-done-list="sess-checkout"] .agent-item-title'), function(el){ return el.textContent; }),
		opsDonePrompts: Array.prototype.map.call(document.querySelectorAll('[data-done-list] [data-session-done-list="sess-ops"] .agent-item-title'), function(el){ return el.textContent; })
	})`)
	wantWebExpanded := `{"checkoutDonePrompts":["Check receipt email currency precision for zero-decimal yen","Add euro, pound, and yen support to checkout pricing"],"opsDonePrompts":["Add composite index on orders(org_id, created_unix) and benchmark","Profile slow SQL queries on the ops overview endpoint"]}`
	if webExpandedPrompts != wantWebExpanded {
		t.Fatalf("unexpected web expanded session prompts:\ngot:  %s\nwant: %s", webExpandedPrompts, wantWebExpanded)
	}
	saveShot(t, ws, "live-dock-sessions-web-expanded.png")

	// 5. Switch to Background tab -> grouped under "Multi-currency checkout", running subagent visible, completed bg cmd hidden until expanded!
	evalJS(t, ws, `document.querySelector('[data-dock-tab="background"]').click()`)
	waitJS(t, ws, `window.__agentDock.getTab() === "background" && !!document.querySelector('[data-running-list] [data-session-card="sess-checkout"]')`)
	bgCollapsed := evalJS(t, ws, `JSON.stringify({
		sessTitle: document.querySelector('[data-running-list] [data-session-card="sess-checkout"] .agent-session-title').textContent,
		doneBadge: document.querySelector('[data-running-list] [data-session-card="sess-checkout"] [data-session-done-count]').textContent,
		visibleRows: Array.prototype.map.call(document.querySelectorAll('[data-running-list] [data-agent-row] .agent-item-title'), function(el){ return el.textContent; })
	})`)
	if bgCollapsed != `{"sessTitle":"Multi-currency checkout","doneBadge":"1 done","visibleRows":["Browser QA Verifier"]}` {
		t.Fatalf("unexpected web background session state: %s", bgCollapsed)
	}
	evalJS(t, ws, `document.querySelector('[data-running-list] [data-session-toggle="sess-checkout"]').click()`)
	waitJS(t, ws, `document.querySelectorAll('[data-running-list] [data-session-done-list="sess-checkout"] [data-agent-row]').length === 1`)

	// Switch back to Live tab and click Clear on Completed -> clears "Ops overview is slow" while preserving "Multi-currency checkout" completed runs!
	evalJS(t, ws, `document.querySelector('[data-dock-tab="live"]').click()`)
	waitJS(t, ws, `!document.querySelector("[data-done-section]").hidden`)
	evalJS(t, ws, `document.querySelector("[data-clear-done]").click()`)
	waitJS(t, ws, `document.querySelector("[data-done-section]").hidden === true && document.querySelectorAll('[data-running-list] [data-session-done-list="sess-checkout"] [data-agent-row]').length === 2`)
	time.Sleep(500 * time.Millisecond)

	// 6. Now test the Desktop Live Widget (desktop/index.html + renderer.js + styles.css) with the exact same live snapshot!
	desktopDir, err := filepath.Abs("../../../desktop")
	if err != nil {
		t.Fatal(err)
	}
	const desktopMockBridge = `
		window.__desktopOpenUrls = [];
		window.__payloadListeners = [];
		window.step23Desktop = {
			getSettings: function() { return Promise.resolve({ state: "live", apiUrl: "https://api.23step.com", appUrl: "https://app.23step.com", hasToken: true, preferences: { hideOverlay: false, showLogo: true, notifyBackground: false, notifySquads: true, notifyTeams: true, stagePulseEnabled: true, stagePulseDurationSec: 2.3, blurRadiusPx: 6, startFlashEnabled: true, doneFlashEnabled: true, flashCount: 3, flashSpeedMs: 560, shotBlinkEnabled: true, shotPopupEnabled: true, shotPopupSec: 4.8 } }); },
			updateSettings: function() { return Promise.resolve({}); },
			resetBlinkSettings: function() { return Promise.resolve({}); },
			saveConnection: function() { return Promise.resolve({}); },
			openSettingsWindow: function() {},
			previewEffect: function() {},
			openExternal: function(u) { window.__desktopOpenUrls.push(u); },
			setInteractive: function() {},
			setLayoutState: function() {},
			onPayload: function(fn) { window.__payloadListeners.push(fn); },
			onSettingsUpdated: function() {},
			onPreviewEffect: function() {},
			onConnectionState: function() {},
			onToggleExpand: function() {}
		};
	`
	staticFS := http.FileServer(http.Dir(desktopDir))
	desktopServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/mock-bridge.js" {
			w.Header().Set("Content-Type", "application/javascript")
			_, _ = w.Write([]byte(desktopMockBridge))
			return
		}
		if r.URL.Path == "/index.html" {
			raw, err := os.ReadFile(filepath.Join(desktopDir, "index.html"))
			if err != nil {
				http.NotFound(w, r)
				return
			}
			html := strings.Replace(string(raw), "</head>", `<script src="./mock-bridge.js"></script></head>`, 1)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(html))
			return
		}
		staticFS.ServeHTTP(w, r)
	}))
	t.Cleanup(desktopServer.Close)

	rawSnapJSON, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}

	setChromeWindow(t, port, ws, 420, 800)
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": desktopServer.URL + "/index.html"})
	time.Sleep(500 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!window.__desktopOverlay`)

	evalJS(t, ws, `var p = `+string(rawSnapJSON)+`; window.__payloadListeners.forEach(function(fn){ fn(p); }); "ok"`)
	evalJS(t, ws, `window.__desktopOverlay.expand()`)
	waitJS(t, ws, `!!document.querySelector('[data-running-list] [data-session-card="sess-checkout"]') && !!document.querySelector('[data-done-list] [data-session-card="sess-ops"]')`)

	desktopCollapsed := evalJS(t, ws, `JSON.stringify({
		activeTitle: document.querySelector('[data-running-list] [data-session-card="sess-checkout"] .agent-session-title').textContent,
		activeDoneBadge: document.querySelector('[data-running-list] [data-session-card="sess-checkout"] [data-session-done-count]').textContent,
		activeRunningPrompts: Array.prototype.map.call(document.querySelectorAll('[data-running-list] [data-session-card="sess-checkout"] .agent-item-title'), function(el){ return el.textContent; }),
		activeDoneRows: document.querySelectorAll('[data-running-list] [data-session-done-list="sess-checkout"] [data-agent-row]').length,
		opsTitle: document.querySelector('[data-done-list] [data-session-card="sess-ops"] .agent-session-title').textContent,
		opsDoneRows: document.querySelectorAll('[data-done-list] [data-session-card="sess-ops"] [data-agent-row]').length,
		panelOverflow: document.querySelector("[data-dock-panel]").scrollWidth > document.querySelector("[data-dock-panel]").clientWidth + 1
	})`)
	wantDesktopCollapsed := `{"activeTitle":"Multi-currency checkout","activeDoneBadge":"2 done","activeRunningPrompts":["Fix order summary rounding and run full test suite"],"activeDoneRows":0,"opsTitle":"Ops overview is slow","opsDoneRows":0,"panelOverflow":false}`
	if desktopCollapsed != wantDesktopCollapsed {
		t.Fatalf("unexpected desktop collapsed session state:\ngot:  %s\nwant: %s", desktopCollapsed, wantDesktopCollapsed)
	}
	saveShot(t, ws, "live-dock-sessions-desktop-collapsed.png")

	// Hovering session title on Desktop Live Widget must NOT open a tooltip; short titles keep expand button hidden.
	desktopSessTitleSel := `[data-running-list] [data-session-card="sess-checkout"] .agent-session-title`
	hoverSelector(desktopSessTitleSel)
	time.Sleep(150 * time.Millisecond)
	waitJS(t, ws, `(function(){
		var tip = document.querySelector("[data-prompt-tooltip]");
		var el = document.querySelector(`+strconv.Quote(desktopSessTitleSel)+`);
		var btn = document.querySelector('[data-running-list] [data-session-card="sess-checkout"] > .agent-session-head > [data-expand-btn="session-title"]');
		return (!tip || tip.hidden) && el && !el.hasAttribute("aria-describedby") && !el.hasAttribute("title") && btn && btn.hidden;
	})()`)

	// Expand both sessions on Desktop -> completed prompts appear and Session → opens /app/sessions/sess-checkout!
	evalJS(t, ws, `document.querySelector('[data-running-list] [data-session-toggle="sess-checkout"]').click()`)
	evalJS(t, ws, `document.querySelector('[data-done-list] [data-session-toggle="sess-ops"]').click()`)
	waitJS(t, ws, `document.querySelectorAll('[data-running-list] [data-session-done-list="sess-checkout"] [data-agent-row]').length === 2 && document.querySelectorAll('[data-done-list] [data-session-done-list="sess-ops"] [data-agent-row]').length === 2`)
	evalJS(t, ws, `document.querySelector('[data-running-list] [data-session-card="sess-checkout"] .agent-session-link').click()`)
	openedURL := evalJS(t, ws, `window.__desktopOpenUrls[0] || ""`)
	if !strings.HasSuffix(openedURL, "/app/sessions/sess-checkout") {
		t.Fatalf("expected desktop Session → button to open /app/sessions/sess-checkout, got %q", openedURL)
	}
	saveShot(t, ws, "live-dock-sessions-desktop-expanded.png")
	time.Sleep(1000 * time.Millisecond)
}

func TestLiveWidgetPluginsTabEndToEnd(t *testing.T) {
	t.Parallel()
	requireChrome(t)
	srv, err := New(Config{
		Token:        testToken,
		MediaKey:     testMediaKey,
		Storage:      "local",
		LocalDir:     t.TempDir(),
		OwnerEmail:   testOwner,
		Team:         testMember,
		GoogleClient: "test-client.apps.googleusercontent.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	ctx := context.Background()
	pOwner, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	for _, pid := range []string{tenant.PluginLastLook, tenant.PluginAegis, tenant.PluginStride} {
		if _, err := srv.accounts.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
			OrgID:               pOwner.OrgID,
			PluginID:            pid,
			Status:              "active",
			Enabled:             true,
			EnabledSet:          true,
			TriggerMode:         tenant.TriggerModeOnDemand,
			IncludedMonthlyDocs: 150,
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Seed 1 foreground session ("Checkout hardening") with a running prompt + 1 completed background task.
	fgRes := authed(t, ts, http.MethodPost, "/runs", `{
		"screen_w":1280,"screen_h":720,"scale":1,
		"session_id":"sess-plugins-e2e",
		"session_title":"Checkout hardening",
		"prompt":"Harden checkout CSRF and audit database queries"
	}`)
	var fgRun contract.CreateRunResponse
	if err := decodeJSON(t, fgRes, &fgRun); err != nil {
		t.Fatal(err)
	}

	bgRes := authed(t, ts, http.MethodPost, "/runs", `{
		"screen_w":1280,"screen_h":720,"scale":1,
		"is_background":true,"background_kind":"subagent",
		"previous_step":"`+fgRun.RunID+`",
		"run_name":"Security Subagent",
		"prompt":"Inspect CSRF middleware"
	}`)
	var bgRun contract.CreateRunResponse
	if err := decodeJSON(t, bgRes, &bgRun); err != nil {
		t.Fatal(err)
	}

	// Seed 1 ready LastLook brief + 1 processing Aegis scan on "sess-plugins-e2e", plus 1 ready Stride audit on "sess-done-plugin".
	if err := srv.accounts.UpsertLastLookDocument(ctx, tenant.LastLookDocument{
		OrgID:      pOwner.OrgID,
		SessionID:  "sess-plugins-e2e",
		Status:     "ready",
		Title:      "Checkout hardening",
		OwnerEmail: testOwner,
		Visibility: contract.VisPrivate,
		Verdict:    "Ready to Merge",
		TLDR:       "All CSRF and SQL parameterization checks verified.",
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.UpsertAuditDocument(ctx, tenant.AuditDocument{
		OrgID:      pOwner.OrgID,
		PluginID:   tenant.PluginAegis,
		SessionID:  "sess-plugins-e2e",
		Status:     "processing",
		Title:      "Checkout hardening",
		OwnerEmail: testOwner,
		Visibility: contract.VisPrivate,
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.UpsertStrideDocument(ctx, tenant.StrideDocument{
		OrgID:      pOwner.OrgID,
		SessionID:  "sess-done-plugin",
		Status:     "ready",
		Title:      "Optimize search index",
		OwnerEmail: testOwner,
		Visibility: contract.VisPrivate,
		Score:      93,
		Verdict:    "Direct path",
		TLDR:       "Zero redundant reads across 6 steps.",
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Verify /app/live/snapshot returns notify_plugins=false and all 3 plugin items in plugins[].
	snapRes := sessionReq(t, http.MethodGet, ts.URL+"/app/live/snapshot", "", testOwner)
	var snap livePayload
	if err := decodeJSON(t, snapRes, &snap); err != nil {
		t.Fatal(err)
	}
	if snap.NotifyPlugins == nil || *snap.NotifyPlugins != false {
		t.Fatalf("expected notify_plugins=false by default, got %v", snap.NotifyPlugins)
	}
	if len(snap.Plugins) != 3 {
		t.Fatalf("expected 3 plugin items in snapshot, got %d (%+v)", len(snap.Plugins), snap.Plugins)
	}

	chromeArgs := []string{"--force-device-scale-factor=1", "--remote-debugging-address=127.0.0.1"}
	if ln, err := net.Listen("tcp", "127.0.0.1:9222"); err == nil {
		_ = ln.Close()
		chromeArgs = append(chromeArgs, "--remote-debugging-port=9222")
	}
	port, ws, logBuf := launchChrome(t, chromeArgs...)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	setChromeWindow(t, port, ws, 1280, 860)
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/steps"})
	time.Sleep(450 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!(window.__agentDock && document.querySelector("[data-agent-dock]"))`)

	// 2. Verify tab counts: Live=1, Background=1, Plugins=1 (only the processing Aegis scan, ignoring the 2 ready plugins),
	//    and only the foreground run is on the rail when notify_background=false and notify_plugins=false.
	waitJS(t, ws, `document.querySelector("[data-tab-live-count]").textContent === "1" && document.querySelector("[data-tab-bg-count]").textContent === "1" && document.querySelector("[data-tab-plugins-count]").textContent === "1"`)
	railIDs := evalJS(t, ws, `Array.prototype.map.call(document.querySelectorAll("[data-rail-dots] [data-run-id]"), function(el){ return el.getAttribute("data-run-id"); }).join(",")`)
	if railIDs != fgRun.RunID {
		t.Fatalf("expected only foreground run on rail by default, got %q (bg=%s)", railIDs, bgRun.RunID)
	}

	// Expand dock -> Live tab has 0 plugin pills/rows; Plugins tab shows running Aegis scan (with 1 done LastLook expandable) and completed Stride session!
	evalJS(t, ws, `window.__agentDock.expand()`)
	waitJS(t, ws, `!document.querySelector("[data-dock-panel]").hidden`)
	liveHasPlugins := evalJS(t, ws, `String(document.querySelectorAll("[data-dock-plugin], [data-plugin-row]").length)`)
	if liveHasPlugins != "0" {
		t.Fatalf("expected 0 plugin elements inside Live tab, got %s", liveHasPlugins)
	}

	// Check Web 3-tab geometry (Live, Background, Plugins) fits cleanly without wrapping or overflow.
	webTabGeom := evalJS(t, ws, `(function(){
		var btns = Array.prototype.slice.call(document.querySelectorAll("[data-dock-tabs] button:not([hidden])"));
		if (btns.length !== 3) return "btns=" + btns.length;
		var top0 = Math.round(btns[0].getBoundingClientRect().top);
		for (var i = 1; i < btns.length; i++) {
			if (Math.abs(Math.round(btns[i].getBoundingClientRect().top) - top0) > 2) return "wrapped";
		}
		var panelR = document.querySelector("[data-dock-panel]").getBoundingClientRect();
		var lastR = btns[btns.length - 1].getBoundingClientRect();
		return lastR.right <= panelR.right + 1 ? "ok" : ("overflow:" + lastR.right + ">" + panelR.right);
	})()`)
	if webTabGeom != "ok" {
		t.Fatalf("web 3-tab geometry check failed: %s", webTabGeom)
	}

	evalJS(t, ws, `document.querySelector('[data-dock-tab="plugins"]').click()`)
	waitJS(t, ws, `window.__agentDock.getTab() === "plugins" && !!document.querySelector('[data-running-list] [data-plugin-row="aegis:sess-plugins-e2e"]') && !!document.querySelector('[data-done-list] [data-dock-plugin="stride:sess-done-plugin"]')`)
	// Expand completed plugins inside the active "Checkout hardening" session -> reveals LastLook brief row!
	evalJS(t, ws, `document.querySelector('[data-running-list] [data-session-toggle="sess-plugins-e2e"]').click()`)
	waitJS(t, ws, `!!document.querySelector('[data-running-list] [data-session-done-list="sess-plugins-e2e"] [data-plugin-row="lastlook:sess-plugins-e2e"]')`)
	saveShot(t, ws, "live-dock-plugins-tab-web.png")

	// 3. Navigate to /app/settings and enable Plugin notifications -> active Aegis scan appears on the rail while staying in Plugins tab!
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/settings"})
	time.Sleep(450 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.getElementById("pref-notify-plugins") && document.getElementById("pref-notify-plugins").checked === false`)
	evalJS(t, ws, `document.getElementById("pref-notify-plugins").click()`)
	waitJS(t, ws, `document.getElementById("live-notif-status").textContent === "Saved" && !!document.querySelector('[data-rail-dots] [data-run-id="plugin:aegis:sess-plugins-e2e"]') && document.querySelector("[data-tab-plugins-count]").textContent === "1"`)

	// Complete the Aegis scan -> Plugins tab count drops to 0 and Clear in Plugins tab clears completed plugin sessions without affecting Live/Background!
	if err := srv.accounts.UpsertAuditDocument(ctx, tenant.AuditDocument{
		OrgID:      pOwner.OrgID,
		PluginID:   tenant.PluginAegis,
		SessionID:  "sess-plugins-e2e",
		Status:     "ready",
		Title:      "Checkout hardening",
		OwnerEmail: testOwner,
		Visibility: contract.VisPrivate,
		Score:      97,
		Verdict:    "Pass",
		Summary:    "Zero OWASP ASVS findings.",
	}); err != nil {
		t.Fatal(err)
	}
	srv.notifyLive(pOwner.OrgID, "aegis_ready", "sess-plugins-e2e")
	waitJS(t, ws, `document.querySelector("[data-tab-plugins-count]").textContent === "0"`)

	evalJS(t, ws, `window.__agentDock.expand(); document.querySelector('[data-dock-tab="plugins"]').click()`)
	waitJS(t, ws, `document.querySelectorAll("[data-done-list] [data-plugin-session-card]").length === 2`)
	evalJS(t, ws, `document.querySelector("[data-clear-done]").click()`)
	waitJS(t, ws, `document.querySelector("[data-done-section]").hidden === true && document.querySelector("[data-tab-live-count]").textContent === "1" && document.querySelector("[data-tab-bg-count]").textContent === "1"`)
	time.Sleep(900 * time.Millisecond)
}

func TestLiveSnapshotInflightDoesNotPoisonCacheAcrossInvalidate(t *testing.T) {
	c := newStepRunCache()
	now := time.Now().UTC()
	orgID := "org_live_gen"
	key := orgID + "\x00owner@example.com\x00true\x00https://app.23step.com"

	// 1. Snapshot starts at gen 0 (stale 0-token view), then an OTLP trace commits and invalidates live cache -> gen 1.
	c.mu.Lock()
	staleGen := c.liveGen[orgID]
	c.mu.Unlock()
	c.invalidateOrgLive(orgID)

	// Stale in-flight fetch finishes AFTER invalidation: MUST NOT poison c.liveSnaps.
	c.putLiveSnap(orgID, key, staleGen, []LiveAgent{{RunID: "run-1", TotalTokens: 0}}, now)
	if _, ok := c.getLiveSnap(key, now); ok {
		t.Fatalf("stale generation putLiveSnap poisoned liveSnaps cache after invalidateOrgLive")
	}

	// Current generation fetch populates cache cleanly.
	c.mu.Lock()
	curGen := c.liveGen[orgID]
	c.mu.Unlock()
	if curGen <= staleGen {
		t.Fatalf("expected liveGen to advance after invalidateOrgLive (stale=%d cur=%d)", staleGen, curGen)
	}
	c.putLiveSnap(orgID, key, curGen, []LiveAgent{{RunID: "run-1", TotalTokens: 4500}}, now)
	got, ok := c.getLiveSnap(key, now)
	if !ok || len(got) != 1 || got[0].TotalTokens != 4500 {
		t.Fatalf("expected fresh live snapshot with 4500 tokens, got ok=%v agents=%+v", ok, got)
	}

	// Same generation guard applies to putLivePlugins.
	plugKey := orgID + "\x00owner@example.com\x00true\x00https://app.23step.com"
	c.invalidateOrgLive(orgID)
	c.putLivePlugins(orgID, plugKey, curGen, []LivePluginItem{{ID: "stale"}}, nil, nil, 1, now)
	if _, _, _, pok := c.getLivePlugins(plugKey, 1, now); pok {
		t.Fatalf("stale generation putLivePlugins poisoned livePlugins cache after invalidateOrgLive")
	}
}

func TestLiveWidgetHoverPopoverExpandableSessionView(t *testing.T) {
	t.Parallel()
	requireChrome(t)
	ts := newTestServer(t)

	// Seed a multi-turn active session ("Hover checkout session") with 2 completed prompts
	// and 2 concurrent running prompts so both expandable completed runs and hovered-row highlighting are verified.
	done1Res := authed(t, ts, http.MethodPost, "/runs", `{
		"screen_w":1280,"screen_h":720,"scale":1,
		"session_id":"sess-hover",
		"session_title":"Hover checkout session",
		"prompt":"Add euro and yen exchange rates to checkout pricing"
	}`)
	var done1 contract.CreateRunResponse
	if err := decodeJSON(t, done1Res, &done1); err != nil {
		t.Fatal(err)
	}
	authed(t, ts, http.MethodPost, "/runs/"+done1.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	done2Res := authed(t, ts, http.MethodPost, "/runs", `{
		"screen_w":1280,"screen_h":720,"scale":1,
		"session_id":"sess-hover",
		"session_title":"Hover checkout session",
		"previous_step":"`+done1.RunID+`",
		"prompt":"Wire tax rounding rules for zero-decimal currencies"
	}`)
	var done2 contract.CreateRunResponse
	if err := decodeJSON(t, done2Res, &done2); err != nil {
		t.Fatal(err)
	}
	authed(t, ts, http.MethodPost, "/runs/"+done2.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	run1Res := authed(t, ts, http.MethodPost, "/runs", `{
		"screen_w":1280,"screen_h":720,"scale":1,
		"session_id":"sess-hover",
		"session_title":"Hover checkout session",
		"previous_step":"`+done2.RunID+`",
		"prompt":"Update checkout receipt rendering and snapshot tests"
	}`)
	var run1 contract.CreateRunResponse
	if err := decodeJSON(t, run1Res, &run1); err != nil {
		t.Fatal(err)
	}
	readBody(t, authed(t, ts, http.MethodPost, "/runs/"+run1.RunID+"/commands", `{"command":"go test ./internal/checkout/...","shell":"zsh"}`))

	run2Res := authed(t, ts, http.MethodPost, "/runs", `{
		"screen_w":1280,"screen_h":720,"scale":1,
		"session_id":"sess-hover",
		"session_title":"Hover checkout session",
		"previous_step":"`+done2.RunID+`",
		"prompt":"Verify refund webhook totals in staging"
	}`)
	var run2 contract.CreateRunResponse
	if err := decodeJSON(t, run2Res, &run2); err != nil {
		t.Fatal(err)
	}

	port, ws, logBuf := launchChrome(t, "--force-device-scale-factor=1", "--remote-debugging-address=127.0.0.1")
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	setChromeWindow(t, port, ws, 1280, 860)
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/steps"})
	time.Sleep(450 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!(window.__agentDock && document.querySelector('[data-rail-dots] [data-run-id="`+run1.RunID+`"]') && document.querySelector('[data-rail-dots] [data-run-id="`+run2.RunID+`"]'))`)

	// Dismiss any startup flash popup so screenshots show the hover popover clearly.
	evalJS(t, ws, `var sc = document.querySelector("[data-shot-pop]:not([hidden]) [data-shot-close]"); if (sc) sc.click(); "ok"`)

	// 1. Web Live Widget: hover run2 dot while collapsed -> renders full session card with "2 done",
	//    highlights hovered run2 row among the 2 concurrent running runs, and keeps completed runs collapsed.
	evalJS(t, ws, `window.__agentDock.hoverDot("`+run2.RunID+`"); "ok"`)
	waitJS(t, ws, `!document.querySelector("[data-dot-popover]").hidden && !!document.querySelector('[data-dot-popover] [data-session-card="sess-hover"]')`)
	webCollapsed := evalJS(t, ws, `(function(){
		var pop = document.querySelector("[data-dot-popover]");
		var card = pop.querySelector('[data-session-card="sess-hover"]');
		var list = pop.querySelector("[data-pop-session-list]");
		var r = pop.getBoundingClientRect();
		return JSON.stringify({
			title: (card.querySelector(".agent-session-title") || {}).textContent || "",
			doneBadge: (card.querySelector("[data-session-done-count]") || {}).textContent || "",
			expanded: card.getAttribute("data-session-expanded"),
			runningCount: card.querySelectorAll('[data-session-running-list="sess-hover"] [data-agent-row]').length,
			doneCount: card.querySelectorAll('[data-session-done-list="sess-hover"] [data-agent-row]').length,
			hoveredRowID: (card.querySelector(".agent-item.is-popover-hovered") || {}).getAttribute ? card.querySelector(".agent-item.is-popover-hovered").getAttribute("data-agent-row") : "",
			hoveredCount: card.querySelectorAll(".agent-item.is-popover-hovered").length,
			sessHref: (card.querySelector(".agent-session-link") || {}).getAttribute("href") || "",
			inBounds: r.top >= 50 && r.bottom <= window.innerHeight && r.left >= 0 && r.right <= window.innerWidth,
			overflowX: list.scrollWidth > list.clientWidth + 1
		});
	})()`)
	wantWebCollapsed := `{"title":"Hover checkout session","doneBadge":"2 done","expanded":"false","runningCount":2,"doneCount":0,"hoveredRowID":"` + run2.RunID + `","hoveredCount":1,"sessHref":"/app/sessions/sess-hover","inBounds":true,"overflowX":false}`
	if webCollapsed != wantWebCollapsed {
		t.Fatalf("unexpected web collapsed hover session card:\ngot:  %s\nwant: %s", webCollapsed, wantWebCollapsed)
	}
	saveShot(t, ws, "hover-session-web-collapsed.png")

	// 2. Click session toggle inside web hover popover -> expands completed runs newest-first in place!
	evalJS(t, ws, `document.querySelector('[data-dot-popover] [data-session-toggle="sess-hover"]').click(); "ok"`)
	waitJS(t, ws, `document.querySelectorAll('[data-dot-popover] [data-session-done-list="sess-hover"] [data-agent-row]').length === 2`)
	webExpanded := evalJS(t, ws, `(function(){
		var pop = document.querySelector("[data-dot-popover]");
		var card = pop.querySelector('[data-session-card="sess-hover"]');
		var toggle = card.querySelector('[data-session-toggle="sess-hover"]');
		var list = pop.querySelector("[data-pop-session-list]");
		var r = pop.getBoundingClientRect();
		return JSON.stringify({
			hidden: pop.hidden,
			expanded: card.getAttribute("data-session-expanded"),
			ariaExpanded: toggle.getAttribute("aria-expanded"),
			donePrompts: Array.prototype.map.call(card.querySelectorAll('[data-session-done-list="sess-hover"] .agent-item-title'), function(el){ return el.textContent; }),
			inBounds: r.top >= 50 && r.bottom <= window.innerHeight && r.left >= 0 && r.right <= window.innerWidth,
			overflowX: list.scrollWidth > list.clientWidth + 1
		});
	})()`)
	wantWebExpanded := `{"hidden":false,"expanded":"true","ariaExpanded":"true","donePrompts":["Wire tax rounding rules for zero-decimal currencies","Add euro and yen exchange rates to checkout pricing"],"inBounds":true,"overflowX":false}`
	if webExpanded != wantWebExpanded {
		t.Fatalf("unexpected web expanded hover session card:\ngot:  %s\nwant: %s", webExpanded, wantWebExpanded)
	}
	saveShot(t, ws, "hover-session-web-expanded.png")

	// Live SSE update while expanded must keep the hover popover open and session expanded.
	readBody(t, authed(t, ts, http.MethodPost, "/runs/"+run2.RunID+"/commands", `{"command":"npm run verify:webhooks","shell":"zsh"}`))
	waitJS(t, ws, `(function(){
		var pop = document.querySelector("[data-dot-popover]");
		var act = pop && pop.querySelector('[data-agent-row="`+run2.RunID+`"] .agent-item-activity');
		var doneRows = pop ? pop.querySelectorAll('[data-session-done-list="sess-hover"] [data-agent-row]').length : 0;
		return pop && !pop.hidden && act && act.textContent.indexOf("verify:webhooks") >= 0 && doneRows === 2;
	})()`)

	// Toggle closed inside popover, then open full drawer -> popover hides & clears DOM so no duplicate cards remain.
	evalJS(t, ws, `document.querySelector('[data-dot-popover] [data-session-toggle="sess-hover"]').click(); "ok"`)
	waitJS(t, ws, `document.querySelectorAll('[data-dot-popover] [data-session-done-list="sess-hover"] [data-agent-row]').length === 0`)
	evalJS(t, ws, `document.querySelector("[data-dock-toggle]").click(); "ok"`)
	waitJS(t, ws, `document.querySelector("[data-dot-popover]").hidden && document.querySelector("[data-pop-session-list]").children.length === 0`)

	// 3. Desktop Live Widget: verify active multi-turn session, lingering completed multi-turn session,
	//    plugin session card expansion, live payload persistence, and Escape cleanup.
	desktopDir, err := filepath.Abs("../../../desktop")
	if err != nil {
		t.Fatal(err)
	}
	const desktopMockBridge = `
		window.__desktopOpenUrls = [];
		window.__payloadListeners = [];
		window.step23Desktop = {
			getSettings: function() { return Promise.resolve({ state: "live", apiUrl: "https://api.23step.com", appUrl: "https://app.23step.com", hasToken: true, preferences: { hideOverlay: false, showLogo: true, notifyPrivate: true, notifyBackground: false, notifyPlugins: true, notifySquads: true, notifyTeams: true, stagePulseEnabled: true, stagePulseDurationSec: 2.3, blurRadiusPx: 6, startFlashEnabled: true, doneFlashEnabled: true, flashCount: 3, flashSpeedMs: 560, shotBlinkEnabled: true, shotPopupEnabled: false, shotPopupSec: 4.8 } }); },
			updateSettings: function() { return Promise.resolve({}); },
			resetBlinkSettings: function() { return Promise.resolve({}); },
			saveConnection: function() { return Promise.resolve({}); },
			openSettingsWindow: function() {},
			previewEffect: function() {},
			openExternal: function(u) { window.__desktopOpenUrls.push(u); },
			setInteractive: function() {},
			setLayoutState: function() {},
			onPayload: function(fn) { window.__payloadListeners.push(fn); },
			onSettingsUpdated: function() {},
			onPreviewEffect: function() {},
			onConnectionState: function() {},
			onToggleExpand: function() {}
		};
	`
	staticFS := http.FileServer(http.Dir(desktopDir))
	desktopSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/mock-bridge.js" {
			w.Header().Set("Content-Type", "application/javascript")
			_, _ = w.Write([]byte(desktopMockBridge))
			return
		}
		if r.URL.Path == "/index.html" {
			raw, rerr := os.ReadFile(filepath.Join(desktopDir, "index.html"))
			if rerr != nil {
				http.NotFound(w, r)
				return
			}
			html := strings.Replace(string(raw), "</head>", `<script src="./mock-bridge.js"></script></head>`, 1)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(html))
			return
		}
		staticFS.ServeHTTP(w, r)
	}))
	t.Cleanup(desktopSrv.Close)

	setChromeWindow(t, port, ws, 480, 820)
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": desktopSrv.URL + "/index.html"})
	time.Sleep(450 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!window.__desktopOverlay`)

	evalJS(t, ws, `(function(){
		var now = Date.now();
		var initialSnap = {
			reason: "snapshot",
			agents: [
				{ run_id: "d-old-1", session_id: "sess-hover", session_title: "Hover checkout session", session_open_url: "https://app.23step.com/app/sessions/sess-hover", label: "First completed prompt", prompt: "First completed prompt", visibility: "private", is_mine: true, running: false, finalized: true, status: "completed", status_label: "Completed", stage: "completed", stage_label: "Completed", token_summary: "3.1k tokens", total_tokens: 3100, duration_label: "14s", duration_ms: 14000, created_unix_ms: now - 60000 },
				{ run_id: "d-old-2", session_id: "sess-hover", session_title: "Hover checkout session", session_open_url: "https://app.23step.com/app/sessions/sess-hover", previous_run_id: "d-old-1", label: "Second completed prompt", prompt: "Second completed prompt", visibility: "private", is_mine: true, running: false, finalized: true, status: "completed", status_label: "Completed", stage: "completed", stage_label: "Completed", token_summary: "4.2k tokens", total_tokens: 4200, duration_label: "19s", duration_ms: 19000, created_unix_ms: now - 30000 },
				{ run_id: "d-run-1", session_id: "sess-hover", session_title: "Hover checkout session", session_open_url: "https://app.23step.com/app/sessions/sess-hover", previous_run_id: "d-old-2", label: "Active billing fix", prompt: "Active billing fix", visibility: "private", is_mine: true, running: true, finalized: false, status: "running", stage: "editing", stage_label: "Editing files", thinking_level: "high", thinking_label: "High", activity: "Editing internal/checkout/tax.go", progress_pct: 58, progress_source: "telemetry", token_summary: "9.4k tokens", duration_label: "22s", created_unix_ms: now - 10000 },
				{ run_id: "d-run-2", session_id: "sess-hover", session_title: "Hover checkout session", session_open_url: "https://app.23step.com/app/sessions/sess-hover", previous_run_id: "d-old-2", label: "Parallel test runner", prompt: "Parallel test runner", visibility: "private", is_mine: true, running: true, finalized: false, status: "running", stage: "command", stage_label: "Running command", thinking_level: "medium", thinking_label: "Medium", activity: "go test ./...", progress_pct: 34, progress_source: "telemetry", token_summary: "2.8k tokens", duration_label: "9s", created_unix_ms: now - 5000 },
				{ run_id: "d-fin-1", session_id: "sess-done-hover", session_title: "Finished SQL audit", session_open_url: "https://app.23step.com/app/sessions/sess-done-hover", label: "Inspect query plan", prompt: "Inspect query plan", visibility: "private", is_mine: true, running: false, finalized: true, status: "completed", status_label: "Completed", stage: "completed", stage_label: "Completed", token_summary: "1.5k tokens", total_tokens: 1500, duration_label: "8s", duration_ms: 8000, created_unix_ms: now - 40000 },
				{ run_id: "d-fin-2", session_id: "sess-done-hover", session_title: "Finished SQL audit", session_open_url: "https://app.23step.com/app/sessions/sess-done-hover", previous_run_id: "d-fin-1", label: "Add composite index", prompt: "Add composite index", visibility: "private", is_mine: true, running: true, finalized: false, status: "running", stage: "editing", stage_label: "Editing files", token_summary: "2.5k tokens", total_tokens: 2500, duration_label: "12s", duration_ms: 12000, created_unix_ms: now - 2000 }
			],
			plugins: [
				{ id: "p-done-1", plugin_id: "aegis", plugin_name: "Aegis", session_id: "sess-plug-hover", session_title: "Security review session", session_open_url: "https://app.23step.com/app/sessions/sess-plug-hover", visibility: "private", is_mine: true, status: "ready", status_label: "Passed", verdict: "clean", created_unix_ms: now - 25000 },
				{ id: "p-run-1", plugin_id: "lastlook", plugin_name: "LastLook", session_id: "sess-plug-hover", session_title: "Security review session", session_open_url: "https://app.23step.com/app/sessions/sess-plug-hover", visibility: "private", is_mine: true, status: "processing", status_label: "Analyzing diff", progress_pct: 45, created_unix_ms: now - 4000 }
			]
		};
		window.__payloadListeners.forEach(function(fn){ fn(initialSnap); });
		// Transition d-fin-2 from running to completed so Finished SQL audit lingers on the minimized rail.
		window.__testHoverPayload = {
			reason: "run_completed",
			run_id: "d-fin-2",
			agents: initialSnap.agents.map(function(a){
				if (a.run_id !== "d-fin-2") return a;
				return Object.assign({}, a, { running: false, finalized: true, status: "completed", status_label: "Completed", stage: "completed", stage_label: "Completed" });
			}),
			plugins: initialSnap.plugins
		};
		window.__payloadListeners.forEach(function(fn){ fn(window.__testHoverPayload); });
		return "ok";
	})()`)
	waitJS(t, ws, `!!document.querySelector('[data-rail-dots] [data-run-id="d-run-1"]') && !!document.querySelector('[data-rail-dots] [data-run-id="d-fin-2"]') && !!document.querySelector('[data-rail-dots] [data-run-id^="plugin:"]')`)

	// Active multi-turn session on Desktop.
	evalJS(t, ws, `window.__desktopOverlay.hoverDot("d-run-1"); "ok"`)
	waitJS(t, ws, `!document.querySelector("[data-dot-popover]").hidden && document.querySelector('[data-dot-popover] [data-session-card="sess-hover"] [data-session-done-count]').textContent === "2 done" && document.querySelector('[data-dot-popover] .agent-item.is-popover-hovered').getAttribute("data-agent-row") === "d-run-1"`)
	saveShot(t, ws, "hover-session-desktop-collapsed.png")

	evalJS(t, ws, `document.querySelector('[data-dot-popover] [data-session-toggle="sess-hover"]').click(); "ok"`)
	waitJS(t, ws, `document.querySelectorAll('[data-dot-popover] [data-session-done-list="sess-hover"] [data-agent-row]').length === 2`)
	// Re-deliver payload -> expanded session state persists in Desktop popover.
	evalJS(t, ws, `window.__payloadListeners.forEach(function(fn){ fn(window.__testHoverPayload); }); "ok"`)
	waitJS(t, ws, `(function(){
		var pop = document.querySelector("[data-dot-popover]");
		var r = pop.getBoundingClientRect();
		var list = pop.querySelector("[data-pop-session-list]");
		var prompts = Array.prototype.map.call(pop.querySelectorAll('[data-session-done-list="sess-hover"] .agent-item-title'), function(el){ return el.textContent; });
		return !pop.hidden && JSON.stringify(prompts) === '["Second completed prompt","First completed prompt"]' &&
			r.top >= 12 && r.bottom <= window.innerHeight - 12 && list.scrollWidth <= list.clientWidth + 1;
	})()`)
	saveShot(t, ws, "hover-session-desktop-expanded.png")

	// Clicking Session → inside the popover opens the session URL externally.
	evalJS(t, ws, `document.querySelector('[data-dot-popover] .agent-session-link').click(); "ok"`)
	if got := evalJS(t, ws, `window.__desktopOpenUrls[0] || ""`); got != "https://app.23step.com/app/sessions/sess-hover" {
		t.Fatalf("expected desktop popover Session → to open session URL, got %q", got)
	}

	// Lingering completed multi-turn session on Desktop: collapsed ("2 runs") -> click toggle -> expands both runs.
	evalJS(t, ws, `window.__desktopOverlay.hoverDot("d-fin-2"); "ok"`)
	waitJS(t, ws, `!document.querySelector("[data-dot-popover]").hidden && document.querySelector('[data-dot-popover] [data-session-card="sess-done-hover"] [data-session-done-count]').textContent === "2 runs" && document.querySelectorAll('[data-dot-popover] [data-session-done-list="sess-done-hover"] [data-agent-row]').length === 0`)
	evalJS(t, ws, `document.querySelector('[data-dot-popover] [data-session-toggle="sess-done-hover"]').click(); "ok"`)
	waitJS(t, ws, `document.querySelectorAll('[data-dot-popover] [data-session-done-list="sess-done-hover"] [data-agent-row]').length === 2`)
	saveShot(t, ws, "hover-session-desktop-done-expanded.png")

	// Plugin session dot on Desktop: shows expandable plugin session card ("1 done") -> click toggle -> expands completed plugin row.
	plugRailID := evalJS(t, ws, `document.querySelector('[data-rail-dots] [data-run-id^="plugin:"]').getAttribute("data-run-id")`)
	evalJS(t, ws, `window.__desktopOverlay.hoverDot(`+strconv.Quote(plugRailID)+`); "ok"`)
	waitJS(t, ws, `!document.querySelector("[data-dot-popover]").hidden && document.querySelector('[data-dot-popover] [data-plugin-session-card="sess-plug-hover"] [data-session-done-count]').textContent === "1 done"`)
	evalJS(t, ws, `document.querySelector('[data-dot-popover] [data-session-toggle="sess-plug-hover"]').click(); "ok"`)
	waitJS(t, ws, `document.querySelectorAll('[data-dot-popover] [data-session-done-list="sess-plug-hover"] [data-plugin-row]').length === 1`)

	// Escape hides popover and clears its rendered session card DOM.
	evalJS(t, ws, `document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })); "ok"`)
	waitJS(t, ws, `document.querySelector("[data-dot-popover]").hidden && document.querySelector("[data-pop-session-list]").children.length === 0`)
}

