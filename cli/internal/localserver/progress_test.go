package localserver

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
)

func TestLocalLiveAdaptiveProgressCalibrationPlanEstimateAndWaiting(t *testing.T) {
	srv, err := New(Config{
		DataDir:   t.TempDir(),
		RedactPII: true,
		Version:   "test-local",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	postJSON := func(path, body string) []byte {
		t.Helper()
		resp, err := http.Post(ts.URL+path, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		b := readAllClose(t, resp.Body)
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			t.Fatalf("POST %s status=%d body=%s", path, resp.StatusCode, b)
		}
		return b
	}

	strKV := func(k, v string) map[string]any {
		return map[string]any{"key": k, "value": map[string]any{"stringValue": v}}
	}
	intKV := func(k string, v int) map[string]any {
		return map[string]any{"key": k, "value": map[string]any{"intValue": strconv.Itoa(v)}}
	}

	sendSpan := func(runID string, spanSeq int, name, hookEvent string, attrs ...map[string]any) {
		t.Helper()
		now := time.Now().UTC()
		spanAttrs := append([]map[string]any{strKV("gen_ai.client.hook.event", hookEvent)}, attrs...)
		payload := map[string]any{
			"resourceSpans": []any{
				map[string]any{
					"resource": map[string]any{
						"attributes": []any{strKV("step23.run_id", runID)},
					},
					"scopeSpans": []any{
						map[string]any{
							"spans": []any{
								map[string]any{
									"traceId":           "0102030405060708090a0b0c0d0e0f10",
									"spanId":            fmt.Sprintf("%016x", spanSeq),
									"name":              name,
									"startTimeUnixNano": strconv.FormatInt(now.UnixNano(), 10),
									"endTimeUnixNano":   strconv.FormatInt(now.Add(1500*time.Millisecond).UnixNano(), 10),
									"attributes":        spanAttrs,
								},
							},
						},
					},
				},
			},
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		postJSON("/v1/traces", string(raw))
	}

	getAgent := func(runID string) LiveAgent {
		t.Helper()
		resp, err := http.Get(ts.URL + "/app/live/snapshot")
		if err != nil {
			t.Fatalf("GET /app/live/snapshot: %v", err)
		}
		var snap LiveSnapshot
		if err := json.Unmarshal(readAllClose(t, resp.Body), &snap); err != nil {
			t.Fatalf("decode snapshot: %v", err)
		}
		for _, a := range snap.Agents {
			if a.RunID == runID {
				return a
			}
		}
		t.Fatalf("run %s not found in live snapshot", runID)
		return LiveAgent{}
	}

	// 1. Seed 4 completed local runs with realistic work (~18 steps each) to activate local dashboard calibration.
	for i := 0; i < 4; i++ {
		var created contract.CreateRunResponse
		if err := json.Unmarshal(postJSON("/runs", fmt.Sprintf(`{"screen_w":1280,"screen_h":720,"scale":1,"run_name":"Hist %d","prompt":"Historical refactor","model":"claude-sonnet-4-6","harness":"claude-code"}`, i)), &created); err != nil {
			t.Fatal(err)
		}
		for k := 0; k < 18; k++ {
			sendSpan(created.RunID, 100+i*50+k, "gen_ai.client.hook.beforeToolUse", "beforeToolUse",
				strKV("gen_ai.tool.name", "read_file"),
				strKV("gen_ai.tool.call.arguments", fmt.Sprintf(`{"Path":"f%d.go"}`, k)),
			)
		}
		postJSON("/runs/"+created.RunID+"/finalize", `{"outcome":"completed"}`)
	}

	// 2. Start a new active run -> calibrated from local dashboard history with rich fields!
	var active contract.CreateRunResponse
	if err := json.Unmarshal(postJSON("/runs", `{"screen_w":1280,"screen_h":720,"scale":1,"run_name":"Local Progress Test","prompt":"Implement adaptive progress for local live widgets","model":"claude-sonnet-4-6","harness":"claude-code"}`), &active); err != nil {
		t.Fatal(err)
	}

	// Send 6 tool_call + 6 tool_result pairs (12 raw trace events — old stub formula would slam to 92%!).
	for k := 0; k < 6; k++ {
		sendSpan(active.RunID, 1000+k*2, "gen_ai.client.hook.beforeToolUse", "beforeToolUse",
			strKV("gen_ai.tool.name", "read_file"),
			strKV("gen_ai.tool.call.arguments", fmt.Sprintf(`{"Path":"a%d.go"}`, k)),
		)
		sendSpan(active.RunID, 1001+k*2, "gen_ai.client.hook.afterToolUse", "afterToolUse",
			strKV("gen_ai.tool.name", "read_file"),
			strKV("gen_ai.tool.call.result", "ok"),
		)
	}

	a0 := getAgent(active.RunID)
	if a0.ProgressSource != "dashboard" {
		t.Fatalf("expected progress_source=dashboard, got %q (%+v)", a0.ProgressSource, a0)
	}
	if a0.Progress >= 80 {
		t.Fatalf("expected calibrated progress well below 80%% after 6 logical tool calls, got %d%%", a0.Progress)
	}
	if a0.ProgressCeiling <= a0.Progress || a0.ProgressLabel == "" || a0.ProgressDetail == "" || a0.ExpectedSteps < 10 || a0.ExpectedMS <= 0 {
		t.Fatalf("expected rich progress metadata populated, got %+v", a0)
	}

	// 3. Thought tag [est: ~10 steps, ~50s] stays on rough dashboard estimate by default (accurate progress off).
	sendSpan(active.RunID, 2000, "gen_ai.client.hook.afterAgentThought", "afterAgentThought",
		strKV("gen_ai.output.messages", "Planning local progress [est: ~10 steps, ~50s]"),
	)
	aRough := getAgent(active.RunID)
	if aRough.ProgressSource != "dashboard" || strings.Contains(aRough.ProgressLabel, "AI est") {
		t.Fatalf("expected rough dashboard estimate when accurate progress is off, got source=%q label=%q", aRough.ProgressSource, aRough.ProgressLabel)
	}

	// Opt in to accurate progress bar (agent estimates) -> switches to ai_estimate!
	postJSON("/app/live/preferences", `{"show_progress_bar":true}`)
	a1 := getAgent(active.RunID)
	if a1.ProgressSource != "ai_estimate" || !strings.Contains(a1.ProgressLabel, "AI est") {
		t.Fatalf("expected ai_estimate from thought tag after enabling accurate progress, got source=%q label=%q", a1.ProgressSource, a1.ProgressLabel)
	}

	// 4. AI checklist tool call (update_steps: 2 done, 1 in_progress, 1 pending) -> switches to ai_plan!
	planJSON := `{"steps":[{"title":"Parse signals","status":"done"},{"title":"Calibrate local SQLite","status":"done"},{"title":"Emit live fields","status":"in_progress"},{"title":"Run tests","status":"pending"}]}`
	sendSpan(active.RunID, 2001, "gen_ai.client.hook.beforeToolUse", "beforeToolUse",
		strKV("gen_ai.tool.name", "default_api:update_steps"),
		strKV("gen_ai.tool.call.arguments", planJSON),
	)
	a2 := getAgent(active.RunID)
	if a2.ProgressSource != "ai_plan" || a2.PlanDone != 2 || a2.PlanTotal != 4 {
		t.Fatalf("expected ai_plan 2/4, got source=%q done=%d total=%d (%+v)", a2.ProgressSource, a2.PlanDone, a2.PlanTotal, a2)
	}
	if !strings.HasPrefix(a2.ProgressLabel, "Step 3/4") || !strings.Contains(a2.ProgressDetail, "Emit live fields") {
		t.Fatalf("unexpected plan label/detail: label=%q detail=%q", a2.ProgressLabel, a2.ProgressDetail)
	}

	// 5. AskUserQuestion pauses progress ceiling & ETA!
	sendSpan(active.RunID, 2002, "gen_ai.client.hook.beforeToolUse", "beforeToolUse",
		strKV("gen_ai.tool.name", "AskUserQuestion"),
		strKV("gen_ai.tool.call.arguments", `{"question":"Proceed with deployment?"}`),
	)
	a3 := getAgent(active.RunID)
	if a3.Stage != "waiting_for_user" || a3.ProgressCeiling != a3.Progress || a3.ETASeconds != 0 {
		t.Fatalf("expected paused progress while waiting_for_user, got stage=%q prog=%d ceil=%d eta=%d", a3.Stage, a3.Progress, a3.ProgressCeiling, a3.ETASeconds)
	}
	if !strings.Contains(a3.ProgressLabel, "waiting for user") {
		t.Fatalf("expected waiting progress label, got %q", a3.ProgressLabel)
	}
	if !strings.Contains(a3.Activity, "Proceed with deployment?") {
		t.Fatalf("expected extracted question summary in activity, got %q", a3.Activity)
	}

	// 6. MCP annotate_run with progress estimate on a fresh run sets ai_estimate!
	var mcpRun contract.CreateRunResponse
	if err := json.Unmarshal(postJSON("/runs", `{"screen_w":1280,"screen_h":720,"scale":1,"run_name":"MCP Estimate Run","prompt":"Annotate progress"}`), &mcpRun); err != nil {
		t.Fatal(err)
	}
	postJSON("/mcp", fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"annotate_run","arguments":{"run_id":%q,"text":"progress: 72%% est: ~8 steps"}}}`, mcpRun.RunID))
	aMCP := getAgent(mcpRun.RunID)
	if aMCP.ProgressSource != "ai_estimate" || aMCP.Progress < 72 {
		t.Fatalf("expected MCP annotate_run progress estimate >=72%%, got source=%q prog=%d (%+v)", aMCP.ProgressSource, aMCP.Progress, aMCP)
	}

	// 7. Explicit OTLP progress_pct + thinking_level attributes are captured by local liveHub!
	var otlpRun contract.CreateRunResponse
	if err := json.Unmarshal(postJSON("/runs", `{"screen_w":1280,"screen_h":720,"scale":1,"run_name":"OTLP Attr Run","prompt":"Explicit OTLP progress"}`), &otlpRun); err != nil {
		t.Fatal(err)
	}
	sendSpan(otlpRun.RunID, 3000, "gen_ai.client.hook.beforeToolUse", "beforeToolUse",
		strKV("gen_ai.tool.name", "read_file"),
		strKV("gen_ai.request.thinking_level", "high"),
		intKV("step23.progress", 64),
		intKV("step23.estimated_steps", 9),
		intKV("step23.eta_seconds", 45),
	)
	aOTLP := getAgent(otlpRun.RunID)
	if aOTLP.ThinkingLevel != "high" || aOTLP.ProgressSource != "ai_estimate" || aOTLP.Progress < 64 {
		t.Fatalf("expected OTLP progress & thinking_level hints honored, got thinking=%q source=%q prog=%d (%+v)", aOTLP.ThinkingLevel, aOTLP.ProgressSource, aOTLP.Progress, aOTLP)
	}

	// Turning accurate progress back off returns active runs to rough dashboard estimates without plan ticks.
	postJSON("/app/live/preferences", `{"show_progress_bar":false}`)
	aBackToRough := getAgent(active.RunID)
	if aBackToRough.ProgressSource != "dashboard" || aBackToRough.PlanTotal != 0 || aBackToRough.PlanDone != 0 {
		t.Fatalf("expected active run to revert to rough dashboard estimate when toggled off, got %+v", aBackToRough)
	}
	aOTLPRough := getAgent(otlpRun.RunID)
	if aOTLPRough.ProgressSource != "dashboard" || aOTLPRough.Progress >= 64 {
		t.Fatalf("expected OTLP run to ignore explicit progress when accurate progress is off, got source=%q prog=%d", aOTLPRough.ProgressSource, aOTLPRough.Progress)
	}

	// 8. Model suffix "-xhigh" (Antigravity Gemini 4 Neon Extra High) resolves to high without explicit attr.
	var neonRun contract.CreateRunResponse
	if err := json.Unmarshal(postJSON("/runs", `{"screen_w":1280,"screen_h":720,"scale":1,"run_name":"Neon XHigh","prompt":"Inspect thinking level"}`), &neonRun); err != nil {
		t.Fatal(err)
	}
	sendSpan(neonRun.RunID, 3100, "gen_ai.client.hook.UserPromptSubmit", "UserPromptSubmit",
		strKV("gen_ai.request.model", "gemini-4-neon-xhigh"),
		strKV("gen_ai.input.messages", "Inspect thinking level"),
	)
	if aNeon := getAgent(neonRun.RunID); aNeon.ThinkingLevel != "high" || aNeon.ThinkingLabel != "High" {
		t.Fatalf("expected gemini-4-neon-xhigh -> high/High, got %q/%q", aNeon.ThinkingLevel, aNeon.ThinkingLabel)
	}

	// 9. Reconciled ThinkingLevel flows into local liveHub (Claude Opus medium + Codex xhigh).
	nowISO := time.Now().UTC().Format(time.RFC3339)
	const claudeRecID = "11111111-1111-4111-8111-111111111111"
	const codexRecID = "22222222-2222-4222-8222-222222222222"
	postJSON("/runs/reconcile", `{
		"hostname": "devbox",
		"sessions": [
			{
				"harness": "claude",
				"session_id": "claude-agent-eff-1",
				"conversation_id": "eff-1",
				"create_missing_runs": true,
				"runs": [{
					"run_id": "`+claudeRecID+`",
					"prompt": "Claude medium run",
					"created_at": "`+nowISO+`",
					"model": "claude-opus-5-5",
					"thinking_level": "medium",
					"create_if_missing": true
				}]
			},
			{
				"harness": "codex",
				"session_id": "codex-agent-eff-2",
				"conversation_id": "eff-2",
				"create_missing_runs": true,
				"runs": [{
					"run_id": "`+codexRecID+`",
					"prompt": "Codex xhigh run",
					"created_at": "`+nowISO+`",
					"model": "gpt-6-luna",
					"thinking_level": "xhigh",
					"create_if_missing": true
				}]
			}
		]
	}`)
	if aClaude := getAgent(claudeRecID); aClaude.ThinkingLevel != "medium" || aClaude.ThinkingLabel != "Medium" {
		t.Fatalf("expected reconciled claude-opus-5-5 medium -> medium/Medium, got %q/%q", aClaude.ThinkingLevel, aClaude.ThinkingLabel)
	}
	if aCodex := getAgent(codexRecID); aCodex.ThinkingLevel != "high" || aCodex.ThinkingLabel != "High" {
		t.Fatalf("expected reconciled codex gpt-6-luna xhigh -> high/High, got %q/%q", aCodex.ThinkingLevel, aCodex.ThinkingLabel)
	}
}

func TestLocalPreferencesSyncWithSharedFileAndSSESettingsChanged(t *testing.T) {
	prefsDir := t.TempDir()
	prefsPath := filepath.Join(prefsDir, "preferences.json")
	if err := os.WriteFile(prefsPath, []byte(`{"postStepLink":true,"showProgressBar":true}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	srv, err := New(Config{
		DataDir:   t.TempDir(),
		RedactPII: true,
		Version:   "test-local",
		PrefsFile: prefsPath,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	// 1. Local server inherits showProgressBar=true from shared ~/.config/23step/preferences.json on cold SQLite DB.
	snap0Resp, err := http.Get(ts.URL + "/app/live/snapshot")
	if err != nil {
		t.Fatalf("GET /app/live/snapshot: %v", err)
	}
	var snap0 LiveSnapshot
	if err := json.Unmarshal(readAllClose(t, snap0Resp.Body), &snap0); err != nil {
		t.Fatalf("decode snap0: %v", err)
	}
	if snap0.ShowProgressBar == nil || !*snap0.ShowProgressBar {
		t.Fatalf("expected snapshot to inherit show_progress_bar=true from preferences.json, got %v", snap0.ShowProgressBar)
	}

	// 2. Subscribe to SSE /app/live/events and toggle show_progress_bar=false via POST /app/live/preferences.
	sseCtx, sseCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer sseCancel()
	sseReq, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, ts.URL+"/app/live/events", nil)
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatalf("GET /app/live/events: %v", err)
	}
	defer sseResp.Body.Close()

	evCh := make(chan LiveSnapshot, 4)
	go func() {
		sc := bufio.NewScanner(sseResp.Body)
		for sc.Scan() {
			line := sc.Text()
			if strings.HasPrefix(line, "data:") {
				raw := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
				var s LiveSnapshot
				if json.Unmarshal([]byte(raw), &s) == nil {
					evCh <- s
				}
			}
		}
	}()

	// Consume initial snapshot.
	select {
	case initSnap := <-evCh:
		if initSnap.Reason != "snapshot" || initSnap.ShowProgressBar == nil || !*initSnap.ShowProgressBar {
			t.Fatalf("unexpected initial SSE snapshot: reason=%q spb=%v", initSnap.Reason, initSnap.ShowProgressBar)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for initial SSE snapshot")
	}

	// Toggle show_progress_bar=false -> SSE receives reason=settings_changed AND preferences.json updates while preserving postStepLink!
	prefResp, err := http.Post(ts.URL+"/app/live/preferences", "application/json", strings.NewReader(`{"show_progress_bar":false}`))
	if err != nil {
		t.Fatalf("POST /app/live/preferences: %v", err)
	}
	_ = readAllClose(t, prefResp.Body)

	select {
	case upd := <-evCh:
		if upd.Reason != "settings_changed" || upd.ShowProgressBar == nil || *upd.ShowProgressBar {
			t.Fatalf("expected SSE settings_changed with show_progress_bar=false, got reason=%q spb=%v", upd.Reason, upd.ShowProgressBar)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for settings_changed SSE event")
	}

	rawPrefs, err := os.ReadFile(prefsPath)
	if err != nil {
		t.Fatalf("read preferences.json: %v", err)
	}
	var diskPrefs map[string]any
	if err := json.Unmarshal(rawPrefs, &diskPrefs); err != nil {
		t.Fatalf("parse preferences.json: %v", err)
	}
	if diskPrefs["showProgressBar"] != false || diskPrefs["postStepLink"] != true {
		t.Fatalf("expected preferences.json to write showProgressBar=false while preserving postStepLink=true, got %+v", diskPrefs)
	}

	// 3. External CLI write to preferences.json with newer mtime propagates back into localserver snapshot.
	time.Sleep(15 * time.Millisecond)
	if err := os.WriteFile(prefsPath, []byte(`{"postStepLink":true,"showProgressBar":true}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(prefsPath, future, future)

	snap1Resp, err := http.Get(ts.URL + "/app/live/snapshot")
	if err != nil {
		t.Fatalf("GET /app/live/snapshot after external prefs edit: %v", err)
	}
	var snap1 LiveSnapshot
	if err := json.Unmarshal(readAllClose(t, snap1Resp.Body), &snap1); err != nil {
		t.Fatalf("decode snap1: %v", err)
	}
	if snap1.ShowProgressBar == nil || !*snap1.ShowProgressBar {
		t.Fatalf("expected snapshot to pick up newer preferences.json showProgressBar=true, got %v", snap1.ShowProgressBar)
	}
}

func TestLocalInferStageActivityFullForCommands(t *testing.T) {
	shortCmd := "go test ./..."
	stage, label, _, act, actFull := inferStage(RunRecord{}, []StoredEvent{
		{Kind: "command", Text: shortCmd, TsUnix: 100},
	}, nil, "")
	if stage != "command" || label != "Running command" || act != shortCmd || actFull != "" {
		t.Fatalf("unexpected short command result: stage=%q label=%q act=%q full=%q", stage, label, act, actFull)
	}

	longCmd := "go test -v -count=1 ./internal/localserver/... ./pkg/viewer/... -run TestLiveWidgetExpandButton\necho \"done\""
	stage, _, _, act, actFull = inferStage(RunRecord{}, []StoredEvent{
		{Kind: "command", Text: longCmd, TsUnix: 200},
	}, nil, "")
	if stage != "command" {
		t.Fatalf("expected command stage, got %q", stage)
	}
	if act == longCmd || !strings.HasSuffix(act, "…") {
		t.Fatalf("expected truncated 1-line command activity, got %q", act)
	}
	if actFull != longCmd {
		t.Fatalf("expected full multi-line command in activityFull:\ngot:  %q\nwant: %q", actFull, longCmd)
	}

	multiShort := "git status\ngit diff --stat"
	_, _, _, act, actFull = inferStage(RunRecord{}, []StoredEvent{
		{Kind: "command", Text: multiShort, TsUnix: 300},
	}, nil, "")
	if act != "git status git diff --stat" || actFull != multiShort {
		t.Fatalf("expected multi-line short command preserved in activityFull: act=%q full=%q", act, actFull)
	}
}
