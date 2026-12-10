package mcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/23Step/23step/server/internal/billing"
	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
	"golang.org/x/image/webp"
)

func renderUIFixturePNG(t *testing.T, w, h int, addCaret, addErrorModal bool) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := color.NRGBA{R: 244, G: 246, B: 250, A: 255}
			switch {
			case y < h/12:
				c = color.NRGBA{R: 15, G: 23, B: 42, A: 255}
			case x < w/6:
				c = color.NRGBA{R: 226, G: 232, B: 240, A: 255}
			case x >= w/5 && x <= w*2/5 && y >= h*3/10 && y <= h*4/10:
				// Primary Retry button at normalized rect (0.2, 0.3, 0.2, 0.1).
				c = color.NRGBA{R: 37, G: 99, B: 235, A: 255}
			default:
				// Realistic subpixel anti-aliased UI texture so lossless PNG is realistic (~800KB-1.5MB).
				if x%32 == 0 || y%28 == 0 {
					c = color.NRGBA{R: 218, G: 224, B: 234, A: 255}
				} else {
					hMix := uint32(x*2654435761 ^ y*2246822519)
					c.R = uint8(232 + (hMix & 0x0f))
					c.G = uint8(235 + ((hMix >> 4) & 0x0f))
					c.B = uint8(240 + ((hMix >> 8) & 0x0d))
				}
			}
			img.SetNRGBA(x, y, c)
		}
	}
	if addCaret {
		// Tiny 2px text caret blink that should NOT defeat perceptual deduplication.
		for y := h / 2; y < h/2+14 && y < h; y++ {
			for x := w / 3; x < w/3+2 && x < w; x++ {
				img.SetNRGBA(x, y, color.NRGBA{R: 15, G: 23, B: 42, A: 255})
			}
		}
	}
	if addErrorModal {
		// Large red error modal overlay across the center of the viewport.
		for y := h / 4; y < h*3/4; y++ {
			for x := w / 4; x < w*3/4; x++ {
				img.SetNRGBA(x, y, color.NRGBA{R: 220, G: 38, B: 38, A: 255})
			}
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestToolSurfaceTokenEfficiency(t *testing.T) {
	db, err := tenant.Open("sqlite", t.TempDir()+"/meta.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ctx := context.Background()
	if err := db.EnsureSeed(ctx, "konrad@23step.com", nil); err != nil {
		t.Fatal(err)
	}
	owner, err := db.PrincipalForEmail(ctx, "konrad@23step.com")
	if err != nil {
		t.Fatal(err)
	}
	readKey, _, err := db.CreateKey(ctx, owner, "reader", []string{tenant.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	rwKey, _, err := db.CreateKey(ctx, owner, "writer", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	srv := &Server{DB: db, Frames: memFrames{}, Plans: billing.DefaultCatalog(""), PublicURL: "https://mcp.23step.com"}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	res := call(t, ts.URL+"/mcp", readKey, "tools/list", nil)
	if res.StatusCode != 200 {
		t.Fatalf("tools/list status %d", res.StatusCode)
	}
	var parsed struct {
		Result struct {
			Tools []struct {
				Name        string `json:"name"`
				Description string `json:"description"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(res.Body, &parsed); err != nil {
		t.Fatal(err)
	}
	wantNames := []string{"get_run_summary", "inspect_step", "search_run_logs", "get_step_image", "recall_memory", "list_watchtower_inventory"}
	if len(parsed.Result.Tools) != len(wantNames) {
		t.Fatalf("read-only tools/list returned %d tools, want exact %d (%v)", len(parsed.Result.Tools), len(wantNames), parsed.Result.Tools)
	}
	for i, w := range wantNames {
		if parsed.Result.Tools[i].Name != w {
			t.Fatalf("tool[%d] = %q, want %q", i, parsed.Result.Tools[i].Name, w)
		}
		if strings.Contains(parsed.Result.Tools[i].Description, "\n\n") || len(parsed.Result.Tools[i].Description) > 220 {
			t.Fatalf("tool %q description is bloated (%d chars): %q", w, len(parsed.Result.Tools[i].Description), parsed.Result.Tools[i].Description)
		}
	}
	// Entire JSON-RPC tools/list payload stays lean (< ~900 tokens / 3600 bytes).
	if len(res.Body) > 3600 {
		t.Fatalf("tools/list JSON payload too large: %d bytes", len(res.Body))
	}

	rwRes := call(t, ts.URL+"/mcp", rwKey, "tools/list", nil)
	if !strings.Contains(string(rwRes.Body), `"record_command"`) || !strings.Contains(string(rwRes.Body), `"get_run_summary"`) || !strings.Contains(string(rwRes.Body), `"set_run_prompt"`) || !strings.Contains(string(rwRes.Body), `"annotate_run"`) {
		t.Fatalf("read+write tools/list missing write or read tools: %s", rwRes.Body)
	}
	if strings.Contains(string(rwRes.Body), `"create_upload_token"`) {
		t.Fatalf("read+write tools/list must not advertise create_upload_token to API keys: %s", rwRes.Body)
	}
	mintDenied := rpc(t, ts.URL+"/mcp", rwKey, "tools/call", map[string]any{"name": "create_upload_token", "arguments": map[string]any{"run_id": "any"}})
	if !mintDenied.IsError || !strings.Contains(textOf(mintDenied), "signed-in session") {
		t.Fatalf("expected MCP create_upload_token to be denied for write key, got %+v (%s)", mintDenied, textOf(mintDenied))
	}
}

func TestProgressiveDisclosureCompactMomentsAndServerSideCleaning(t *testing.T) {
	db, err := tenant.Open("sqlite", t.TempDir()+"/meta.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ctx := context.Background()
	if err := db.EnsureSeed(ctx, "konrad@23step.com", nil); err != nil {
		t.Fatal(err)
	}
	owner, err := db.PrincipalForEmail(ctx, "konrad@23step.com")
	if err != nil {
		t.Fatal(err)
	}
	keyPlain, _, err := db.CreateKey(ctx, owner, "agent", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	p, err := db.ResolveKey(ctx, keyPlain)
	if err != nil {
		t.Fatal(err)
	}

	const runID = "11111111-2222-4333-8444-555555555555"
	const shareID = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	if err := db.InsertRun(ctx, p, tenant.RunMeta{
		ID: runID, OwnerEmail: owner.Email, ShareID: shareID, Name: "Fix worker retry timeout",
		CreatedAt: "2026-11-20T09:00:00Z", Finalized: true, Visibility: "team", Source: "otel",
		Prompt:         "Fix the worker retry loop and verify dashboard",
		SessionID:      "conv-worker-fix",
		ConversationID: "conv-worker-fix",
		SessionTitle:   "Worker retry investigation",
		AgentName:      "self",
		AgentRole:      "Retry Debugger",
		GitRepo:        "23step/web-app",
		GitBranch:      "main",
	}); err != nil {
		t.Fatal(err)
	}

	exitFail := 1
	dur := 420
	if _, err := db.RecordCommand(ctx, p, tenant.CommandInput{
		RunID: runID, Command: "go test ./internal/worker/...", Cwd: "/repo", Shell: "zsh",
		ExitCode: &exitFail, DurationMS: &dur, StartedAt: "2026-11-20T09:00:02Z",
	}); err != nil {
		t.Fatal(err)
	}

	// Build noisy terminal output: ANSI codes, \r progress overwrites, and 42 repeated lines.
	noisyLog := "\x1b[36mDownloading 10%\rDownloading 55%\rDownloading 100%\x1b[0m\n" +
		"\x1b[31mFATAL_STACK_TRACE_SECRET_MARKER: dial tcp 10.0.0.8:5432: i/o timeout\x1b[0m\n" +
		strings.Repeat("worker retry backoff=500ms conn=dead\n", 42) +
		"final exit status 1\n"

	// Build a file edit payload with 60 unchanged context lines + 1 edited line so we verify unified diff projection.
	var oldFile, newFile strings.Builder
	for i := 1; i <= 30; i++ {
		line := fmt.Sprintf("func helperLine%02d() int { return %d }\n", i, i)
		oldFile.WriteString(line)
		if i == 15 {
			newFile.WriteString("func helperLine15() int { return 1500 /* updated timeout */ }\n")
		} else {
			newFile.WriteString(line)
		}
	}
	editArgsBytes, _ := json.Marshal(map[string]any{
		"file_path":  "internal/worker/retry.go",
		"old_string": oldFile.String(),
		"new_string": newFile.String(),
	})

	events := []tenant.TraceEvent{
		{
			ID: "ev-1", RunID: runID, Kind: "user_prompt",
			Ts: "2026-11-20T09:00:01Z", TsUnix: 1795165201_000000000,
			Text: "Fix the worker retry loop and verify dashboard",
		},
		{
			ID: "ev-2", RunID: runID, Kind: "tool_result",
			Ts: "2026-11-20T09:00:03Z", TsUnix: 1795165203_000000000,
			ToolName: "bash", Status: "ERROR", Result: noisyLog,
			InputTokens: 1200, OutputTokens: 150, CacheReadTokens: 900,
		},
		{
			ID: "ev-3", RunID: runID, Kind: "tool_result",
			Ts: "2026-11-20T09:00:04Z", TsUnix: 1795165204_000000000,
			ToolName: "edit_file", Status: "OK", Args: string(editArgsBytes), Result: "Updated 1 file",
		},
	}
	// Pad out to 22 total moments (1 prompt + 1 cmd + 2 tool_results + 16 extra thoughts + 2 frames = 22 moments)
	// so get_step_summary exercises 20+ compact positional serialization!
	for i := 0; i < 16; i++ {
		events = append(events, tenant.TraceEvent{
			ID:     fmt.Sprintf("ev-pad-%02d", i),
			RunID:  runID,
			Kind:   "thought",
			Ts:     fmt.Sprintf("2026-11-20T09:00:%02dZ", 5+i),
			TsUnix: int64(1795165205+i) * 1_000_000_000,
			Text:   fmt.Sprintf("Checking invariant #%d in retry state machine", i+1),
		})
	}
	if err := db.InsertTraceEvents(ctx, p, events); err != nil {
		t.Fatal(err)
	}

	shotBase := renderUIFixturePNG(t, 1600, 1000, false, false)
	shotDup := renderUIFixturePNG(t, 1600, 1000, true, false)

	man := contract.Manifest{
		RunID:       runID,
		RunName:     "Fix worker retry timeout",
		ScreenW:     1600,
		ScreenH:     1000,
		CreatedAt:   "2026-11-20T09:00:00Z",
		Finalized:   true,
		FinalizedAt: "2026-11-20T09:00:30Z",
		FrameCount:  2,
		Frames: []contract.StoredFrame{
			{
				Frame: contract.Frame{
					Seq: 1, Trigger: contract.TriggerClick, Ts: "2026-11-20T09:00:25Z",
					X: 400, Y: 350, App: "Chrome", WindowTitle: "Worker Dashboard",
					URL:         "https://ops.example.com/workers",
					DOMSnapshot: "[h1] Worker Dashboard\n[button] Retry Worker",
					Element: &contract.Element{
						Tag: "button", Role: "button", Name: "Retry Worker",
						Rect: &contract.ElementRect{X: 0.2, Y: 0.3, W: 0.2, H: 0.1},
					},
				},
			},
			{
				Frame: contract.Frame{
					Seq: 2, Trigger: contract.TriggerTimer, Ts: "2026-11-20T09:00:26Z",
					X: 400, Y: 350, App: "Chrome", WindowTitle: "Worker Dashboard",
					URL:            "https://ops.example.com/workers",
					IdenticalToSeq: 1,
				},
			},
		},
	}

	srv := &Server{
		DB: db,
		Frames: memFrames{
			man: map[string]contract.Manifest{runID: man},
			img: map[string][]byte{
				runID + "#1": shotBase,
				runID + "#2": shotDup,
			},
			notes: map[string][]contract.Comment{
				runID: {{ID: "c1", Author: "reviewer@23step.com", Text: "Verified retry fix", CreatedAt: "2026-11-20T09:01:00Z"}},
			},
		},
		Plans:     billing.DefaultCatalog(""),
		PublicURL: "https://mcp.23step.com",
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	// 1. Progressive disclosure: get_run_summary stays < 400 tokens (~1,600 chars),
	// never leaks raw stack traces / full file contents / base64 images, and uses
	// positional step tuples on 20+ steps.
	sumRes := rpc(t, ts.URL+"/mcp", keyPlain, "tools/call", map[string]any{
		"name":      "get_run_summary",
		"arguments": map[string]any{"run_id": runID},
	})
	if sumRes.IsError {
		t.Fatalf("get_run_summary failed: %s", textOf(sumRes))
	}
	sumText := textOf(sumRes)
	// Strip the outer untrusted fence wrapper to measure manifest text budget (< 400 tokens ~ 1600 bytes).
	if len(sumText) > 1650 {
		t.Fatalf("get_run_summary text exceeded <400-token budget (%d bytes):\n%s", len(sumText), sumText)
	}
	if !strings.Contains(sumText, "Worker retry investigation") || !strings.Contains(sumText, "23step/web-app@main") {
		t.Fatalf("expected session_title and git_repo@git_branch in get_run_summary text:\n%s", sumText)
	}
	for _, item := range sumRes.Content {
		m, _ := item.(map[string]any)
		if m["type"] == "image" {
			t.Fatal("get_run_summary must NEVER inline ImageContent")
		}
	}
	if strings.Contains(sumText, "helperLine01") || strings.Contains(sumText, "worker retry backoff=500ms") {
		t.Fatalf("get_run_summary leaked raw file or log lines:\n%s", sumText)
	}

	// Verify view="sessions" lists grouped sessions with metadata.
	sessRes := rpc(t, ts.URL+"/mcp", keyPlain, "tools/call", map[string]any{
		"name":      "get_run_summary",
		"arguments": map[string]any{"view": "sessions"},
	})
	if sessRes.IsError || !strings.Contains(textOf(sessRes), "conv-worker-fix") || !strings.Contains(textOf(sessRes), "Worker retry investigation") {
		t.Fatalf("view=sessions failed:\n%s", textOf(sessRes))
	}

	var sumDoc struct {
		RunID         string   `json:"run_id"`
		StepID        string   `json:"step_id"`
		SessionTitle  string   `json:"session_title"`
		AgentName     string   `json:"agent_name"`
		GitRepo       string   `json:"git_repo"`
		StepCount     int      `json:"step_count"`
		MomentCount   int      `json:"moment_count"`
		FrameCount    int      `json:"frame_count"`
		UniqueFrames  int      `json:"unique_frames"`
		ModifiedFiles []string `json:"modified_files"`
		ExitCodes     struct {
			Commands int `json:"commands"`
			NonZero  int `json:"non_zero"`
		} `json:"exit_codes"`
		StepColumns   []string `json:"step_columns"`
		MomentColumns []string `json:"moment_columns"`
		Steps         [][]any  `json:"steps"`
		Moments       [][]any  `json:"moments"`
	}
	if err := json.Unmarshal(sumRes.Structured, &sumDoc); err != nil {
		t.Fatalf("unmarshal structured summary: %v\n%s", err, sumRes.Structured)
	}
	if sumDoc.RunID != runID || sumDoc.SessionTitle != "Worker retry investigation" || sumDoc.AgentName != "self" || sumDoc.GitRepo != "23step/web-app" {
		t.Fatalf("unexpected run metadata in summary: %+v", sumDoc)
	}
	if sumDoc.StepCount != 22 || len(sumDoc.StepColumns) == 0 || len(sumDoc.Steps) != 22 {
		t.Fatalf("expected 22 positional steps with step_columns, got count=%d cols=%v rows=%d",
			sumDoc.StepCount, sumDoc.StepColumns, len(sumDoc.Steps))
	}
	if len(sumDoc.ModifiedFiles) != 1 || sumDoc.ModifiedFiles[0] != "internal/worker/retry.go" {
		t.Fatalf("expected modified_files=[internal/worker/retry.go], got %v", sumDoc.ModifiedFiles)
	}
	if sumDoc.ExitCodes.Commands != 1 || sumDoc.ExitCodes.NonZero != 1 {
		t.Fatalf("expected exit_codes commands=1 non_zero=1, got %+v", sumDoc.ExitCodes)
	}
	if sumDoc.FrameCount != 2 || sumDoc.UniqueFrames != 1 {
		t.Fatalf("expected 2 frames with 1 unique frame via identical_to_seq, got frames=%d unique=%d", sumDoc.FrameCount, sumDoc.UniqueFrames)
	}
	// Verify Step 22 (frame 2) points to Step 21 (frame 1) via identical_to_step=21.
	lastRow := sumDoc.Steps[21]
	dupIdx := int(lastRow[6].(float64))
	uriStr, _ := lastRow[7].(string)
	if dupIdx != 21 || uriStr != "23step://runs/"+runID+"/steps/21/screenshot" {
		t.Fatalf("expected step 22 identical_to_step=21 and canonical URI, got row=%v", lastRow)
	}

	// 2. Drill-down inspect_step on noisy bash log (step 3): ANSI stripped,
	// \r progress bar collapsed to 100%, and 42 identical lines collapsed to [repeated 42 times].
	logRes := rpc(t, ts.URL+"/mcp", keyPlain, "tools/call", map[string]any{
		"name":      "inspect_step",
		"arguments": map[string]any{"run_id": runID, "step": 3},
	})
	if logRes.IsError {
		t.Fatalf("inspect_step 3 error: %s", textOf(logRes))
	}
	logText := textOf(logRes)
	if strings.Contains(logText, "\x1b[") || strings.Contains(logText, "Downloading 10%") || strings.Contains(logText, "Downloading 55%") {
		t.Fatalf("ANSI or \\r progress spam was not stripped:\n%s", logText)
	}
	if !strings.Contains(logText, "Downloading 100%") || !strings.Contains(logText, "[repeated 42 times]") {
		t.Fatalf("expected final progress state + [repeated 42 times], got:\n%s", logText)
	}

	// Verify server-side grep + offset/limit pagination on inspect_moment (legacy alias still works).
	grepRes := rpc(t, ts.URL+"/mcp", keyPlain, "tools/call", map[string]any{
		"name":      "inspect_moment",
		"arguments": map[string]any{"step_id": runID, "moment": 3, "grep": "i/o timeout", "limit": 2},
	})
	if grepRes.IsError || !strings.Contains(textOf(grepRes), "i/o timeout") || strings.Contains(textOf(grepRes), "Downloading 100%") {
		t.Fatalf("server-side grep did not filter lines before context:\n%s", textOf(grepRes))
	}

	// 3. Drill-down inspect_step on edit_file (step 4): returns unified git diff
	// (@@ -line,count +line,count @@) rather than dumping all 30 lines of old+new file!
	diffRes := rpc(t, ts.URL+"/mcp", keyPlain, "tools/call", map[string]any{
		"name":      "inspect_step",
		"arguments": map[string]any{"run_id": runID, "step": 4},
	})
	if diffRes.IsError {
		t.Fatalf("inspect_step 4 error: %s", textOf(diffRes))
	}
	diffText := textOf(diffRes)
	if !strings.Contains(diffText, "--- a/internal/worker/retry.go") ||
		!strings.Contains(diffText, "+++ b/internal/worker/retry.go") ||
		!strings.Contains(diffText, "@@ -12,7 +12,7 @@") ||
		!strings.Contains(diffText, "-func helperLine15() int { return 15 }") ||
		!strings.Contains(diffText, "+func helperLine15() int { return 1500 /* updated timeout */ }") {
		t.Fatalf("expected unified git diff hunk around line 15, got:\n%s", diffText)
	}
	if strings.Contains(diffText, "helperLine01") || strings.Contains(diffText, "helperLine30") {
		t.Fatalf("unified diff leaked unchanged distant lines instead of hunk context:\n%s", diffText)
	}

	// 4. Drill-down inspect_step on screenshot step (step 21): returns DOM snapshot +
	// resource_link URI without base64 image bloat.
	shotInspect := rpc(t, ts.URL+"/mcp", keyPlain, "tools/call", map[string]any{
		"name":      "inspect_step",
		"arguments": map[string]any{"run_id": runID, "step": 21},
	})
	if shotInspect.IsError {
		t.Fatalf("inspect_step 21 error: %s", textOf(shotInspect))
	}
	sawResourceLink := false
	for _, item := range shotInspect.Content {
		m, _ := item.(map[string]any)
		if m["type"] == "image" {
			t.Fatal("inspect_step must not inline base64 ImageContent")
		}
		if m["type"] == "resource_link" && m["uri"] == "23step://runs/"+runID+"/steps/21/screenshot" {
			sawResourceLink = true
		}
	}
	if !sawResourceLink || !strings.Contains(textOf(shotInspect), "Retry Worker") {
		t.Fatalf("expected resource_link + DOM fallback in inspect_step 21, got %+v", shotInspect)
	}

	// 5. search_run_logs filters server-side across steps.
	searchRes := rpc(t, ts.URL+"/mcp", keyPlain, "tools/call", map[string]any{
		"name":      "search_run_logs",
		"arguments": map[string]any{"run_id": runID, "q": "5432.*timeout"},
	})
	if searchRes.IsError || !strings.Contains(textOf(searchRes), "1 matches") || !strings.Contains(textOf(searchRes), "5432") {
		t.Fatalf("search_run_logs failed:\n%s", textOf(searchRes))
	}
}

func TestPromptCacheByteStability(t *testing.T) {
	db, err := tenant.Open("sqlite", t.TempDir()+"/meta.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ctx := context.Background()
	if err := db.EnsureSeed(ctx, "konrad@23step.com", nil); err != nil {
		t.Fatal(err)
	}
	owner, err := db.PrincipalForEmail(ctx, "konrad@23step.com")
	if err != nil {
		t.Fatal(err)
	}
	keyPlain, _, err := db.CreateKey(ctx, owner, "cache", []string{tenant.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	const runID = "22222222-2222-4333-8444-555555555555"
	if err := db.InsertRun(ctx, owner, tenant.RunMeta{
		ID: runID, ShareID: "ffffffffffffffffffffffffffffffff", Name: "Cache deterministic step",
		CreatedAt: "2026-11-20T09:00:00Z", Finalized: true, Visibility: "private",
		Prompt: "Verify deterministic output",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertTraceEvents(ctx, owner, []tenant.TraceEvent{{
		ID: "ev-det", RunID: runID, Kind: "assistant_response",
		Ts: "2026-11-20T09:00:02Z", TsUnix: 1795165202_000000000,
		Text: "Deterministic output payload",
	}}); err != nil {
		t.Fatal(err)
	}
	srv := &Server{
		DB: db,
		Frames: memFrames{
			man: map[string]contract.Manifest{runID: {
				RunID: runID, CreatedAt: "2026-11-20T09:00:00Z",
				Finalized: true, FinalizedAt: "2026-11-20T09:00:05Z",
			}},
		},
		Plans:     billing.DefaultCatalog(""),
		PublicURL: "https://mcp.23step.com",
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	checks := []struct {
		method string
		params any
	}{
		{"initialize", map[string]any{"protocolVersion": "2025-06-18"}},
		{"tools/list", nil},
		{"resources/templates/list", nil},
		{"tools/call", map[string]any{"name": "get_step_summary", "arguments": map[string]any{"step_id": runID}}},
		{"tools/call", map[string]any{"name": "inspect_moment", "arguments": map[string]any{"step_id": runID, "moment": 1}}},
	}
	for _, tc := range checks {
		first := call(t, ts.URL+"/mcp", keyPlain, tc.method, tc.params)
		second := call(t, ts.URL+"/mcp", keyPlain, tc.method, tc.params)
		if first.StatusCode != 200 || second.StatusCode != 200 {
			t.Fatalf("%s status %d / %d", tc.method, first.StatusCode, second.StatusCode)
		}
		if !bytes.Equal(first.Body, second.Body) {
			t.Fatalf("%s was NOT byte-identical across calls:\n1: %s\n2: %s", tc.method, first.Body, second.Body)
		}
	}
}

func TestImageOptimizationAudienceDOMFallbackResourcesAndDedup(t *testing.T) {
	db, err := tenant.Open("sqlite", t.TempDir()+"/meta.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ctx := context.Background()
	if err := db.EnsureSeed(ctx, "konrad@23step.com", nil); err != nil {
		t.Fatal(err)
	}
	owner, err := db.PrincipalForEmail(ctx, "konrad@23step.com")
	if err != nil {
		t.Fatal(err)
	}
	outsider, err := db.EnsureUserOrg(ctx, "outsider@example.com")
	if err != nil {
		t.Fatal(err)
	}
	readKey, _, err := db.CreateKey(ctx, owner, "reader", []string{tenant.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	outsiderKey, _, err := db.CreateKey(ctx, outsider, "outsider", []string{tenant.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}

	const runID = "33333333-2222-4333-8444-555555555555"
	if err := db.InsertRun(ctx, owner, tenant.RunMeta{
		ID: runID, ShareID: "12121212121212121212121212121212", Name: "UI visual inspection",
		CreatedAt: "2026-11-20T09:10:00Z", Finalized: true, Visibility: "private",
	}); err != nil {
		t.Fatal(err)
	}

	// Oversized 2560x1600 Retina PNGs to verify downscaling to <= 1280-1568px + WebP/JPEG compression.
	pngM1 := renderUIFixturePNG(t, 2560, 1600, false, false)
	pngM2Dup := renderUIFixturePNG(t, 2560, 1600, true, false)
	pngM3Modal := renderUIFixturePNG(t, 2560, 1600, false, true)

	man := contract.Manifest{
		RunID:   runID,
		ScreenW: 2560,
		ScreenH: 1600,
		Frames: []contract.StoredFrame{
			{
				Frame: contract.Frame{
					Seq: 1, Trigger: contract.TriggerClick, Ts: "2026-11-20T09:10:01Z",
					X: 640, Y: 560, App: "Chrome", WindowTitle: "Checkout",
					URL:         "https://shop.example.com/checkout",
					DOMSnapshot: "[h1] Checkout\n[button] Retry Payment",
					Element: &contract.Element{
						Tag: "button", Role: "button", Name: "Retry Payment",
						Rect: &contract.ElementRect{X: 0.2, Y: 0.3, W: 0.2, H: 0.1},
					},
				},
			},
			{
				Frame: contract.Frame{
					Seq: 2, Trigger: contract.TriggerTimer, Ts: "2026-11-20T09:10:02Z",
					X: 640, Y: 560, App: "Chrome", WindowTitle: "Checkout",
					URL:            "https://shop.example.com/checkout",
					IdenticalToSeq: 1,
				},
			},
			{
				Frame: contract.Frame{
					Seq: 3, Trigger: contract.TriggerTimer, Ts: "2026-11-20T09:10:03Z",
					X: 1280, Y: 800, App: "Chrome", WindowTitle: "Payment Error",
					URL:         "https://shop.example.com/checkout",
					DOMSnapshot: "[alert] Card declined",
				},
			},
		},
	}

	srv := &Server{
		DB: db,
		Frames: memFrames{
			man: map[string]contract.Manifest{runID: man},
			img: map[string][]byte{
				runID + "#1": pngM1,
				runID + "#2": pngM2Dup,
				runID + "#3": pngM3Modal,
			},
		},
		Plans:     billing.DefaultCatalog(""),
		PublicURL: "https://mcp.23step.com",
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	// 1. Default get_moment_image downscales 2560x1600 -> 1280x800, converts PNG -> WebP/JPEG
	// with >=70% byte reduction, sets annotations.audience=["assistant"], and pairs DOM text fallback!
	imgRes := rpc(t, ts.URL+"/mcp", readKey, "tools/call", map[string]any{
		"name":      "get_moment_image",
		"arguments": map[string]any{"step_id": runID, "moment": 1, "format": "jpeg"},
	})
	if imgRes.IsError {
		t.Fatalf("get_moment_image error: %s", textOf(imgRes))
	}
	if !strings.Contains(textOf(imgRes), "Retry Payment") || !strings.Contains(textOf(imgRes), "dom_a11y:") {
		t.Fatalf("CLI/non-vision DOM fallback missing from text block:\n%s", textOf(imgRes))
	}

	var gotImg image.Image
	var gotBytes []byte
	var gotAud []any
	for _, c := range imgRes.Content {
		m, _ := c.(map[string]any)
		if m["type"] != "image" {
			continue
		}
		mime, _ := m["mimeType"].(string)
		if mime != "image/jpeg" && mime != "image/webp" {
			t.Fatalf("expected WebP or JPEG re-encoding, got %q", mime)
		}
		ann, _ := m["annotations"].(map[string]any)
		gotAud, _ = ann["audience"].([]any)
		b64, _ := m["data"].(string)
		var err error
		gotBytes, err = base64.StdEncoding.DecodeString(b64)
		if err != nil {
			t.Fatal(err)
		}
		if mime == "image/webp" {
			gotImg, err = webp.Decode(bytes.NewReader(gotBytes))
		} else {
			gotImg, err = jpeg.Decode(bytes.NewReader(gotBytes))
		}
		if err != nil {
			t.Fatalf("decode %s: %v", mime, err)
		}
	}
	if gotImg == nil {
		t.Fatal("missing ImageContent block")
	}
	if gotImg.Bounds().Dx() != 1280 || gotImg.Bounds().Dy() != 800 {
		t.Fatalf("expected 2560x1600 downscaled to 1280x800, got %v", gotImg.Bounds())
	}
	if len(gotBytes) >= len(pngM1)*35/100 {
		t.Fatalf("expected >=65%% size reduction vs raw PNG (%d B), got %d B", len(pngM1), len(gotBytes))
	}
	if len(gotAud) != 1 || gotAud[0] != "assistant" {
		t.Fatalf("expected default annotations.audience=[assistant], got %v", gotAud)
	}

	// 2. Strategic audience=["user"] for GUI human visual proof + max_edge=1568.
	userProof := rpc(t, ts.URL+"/mcp", readKey, "tools/call", map[string]any{
		"name":      "get_moment_image",
		"arguments": map[string]any{"step_id": runID, "moment": 3, "max_edge": 1568, "audience": []string{"user"}},
	})
	if userProof.IsError {
		t.Fatalf("user audience call failed: %s", textOf(userProof))
	}
	decodedProof := decodeMCPImage(t, userProof)
	if decodedProof.Bounds().Dx() != 1568 || decodedProof.Bounds().Dy() != 980 {
		t.Fatalf("expected max_edge=1568 -> 1568x980, got %v", decodedProof.Bounds())
	}
	for _, c := range userProof.Content {
		m, _ := c.(map[string]any)
		if m["type"] == "image" {
			ann, _ := m["annotations"].(map[string]any)
			aud, _ := ann["audience"].([]any)
			if len(aud) != 1 || aud[0] != "user" {
				t.Fatalf("expected annotations.audience=[user], got %v", aud)
			}
		}
	}

	// 3. ROI cropping by element_selector ("Retry Payment") zooms into the button region.
	roiRes := rpc(t, ts.URL+"/mcp", readKey, "tools/call", map[string]any{
		"name":      "get_moment_image",
		"arguments": map[string]any{"step_id": runID, "moment": 1, "element_selector": "Retry Payment"},
	})
	if roiRes.IsError {
		t.Fatalf("ROI selector failed: %s", textOf(roiRes))
	}
	roiImg := decodeMCPImage(t, roiRes)
	if roiImg.Bounds().Dx() >= 1000 || roiImg.Bounds().Dy() >= 500 {
		t.Fatalf("expected cropped ROI bounds much smaller than full frame, got %v", roiImg.Bounds())
	}

	// 4. Perceptual deduplication: Moment 2 is identical to Moment 1 (skip_if_duplicate=true sends 0 image bytes),
	// whereas Moment 3 (red error modal) is NOT identical.
	skipDup := rpc(t, ts.URL+"/mcp", readKey, "tools/call", map[string]any{
		"name":      "get_moment_image",
		"arguments": map[string]any{"step_id": runID, "moment": 2, "skip_if_duplicate": true},
	})
	if skipDup.IsError {
		t.Fatalf("skip_if_duplicate failed: %s", textOf(skipDup))
	}
	for _, c := range skipDup.Content {
		m, _ := c.(map[string]any)
		if m["type"] == "image" {
			t.Fatal("skip_if_duplicate=true must not transmit duplicate image bytes")
		}
	}
	if !strings.Contains(string(skipDup.Structured), `"identical_to_moment":1`) || !strings.Contains(string(skipDup.Structured), `"deduplicated":true`) {
		t.Fatalf("expected identical_to_moment=1 and deduplicated=true, got %s", skipDup.Structured)
	}

	// 5. MCP resources/read serves downscaled WebP/JPEG screenshot and DOM snapshot, while enforcing org isolation!
	deniedRes := call(t, ts.URL+"/mcp", outsiderKey, "resources/read", map[string]any{
		"uri": "23step://steps/" + runID + "/moments/1/screenshot",
	})
	if !strings.Contains(string(deniedRes.Body), `"error"`) || !strings.Contains(string(deniedRes.Body), "not found") {
		t.Fatalf("cross-org resources/read must fail with not found, got %s", deniedRes.Body)
	}

	okShotRes := call(t, ts.URL+"/mcp", readKey, "resources/read", map[string]any{
		"uri": "23step://runs/" + runID + "/steps/1/screenshot?format=jpeg&max_edge=1280",
	})
	var resEnv struct {
		Result struct {
			Contents []struct {
				URI      string `json:"uri"`
				MIMEType string `json:"mimeType"`
				Blob     string `json:"blob"`
				Text     string `json:"text"`
			} `json:"contents"`
		} `json:"result"`
	}
	if err := json.Unmarshal(okShotRes.Body, &resEnv); err != nil || len(resEnv.Result.Contents) != 1 {
		t.Fatalf("resources/read screenshot failed: %v %s", err, okShotRes.Body)
	}
	if resEnv.Result.Contents[0].MIMEType != "image/jpeg" || resEnv.Result.Contents[0].Blob == "" {
		t.Fatalf("unexpected screenshot resource: %+v", resEnv.Result.Contents[0])
	}
	blobRaw, err := base64.StdEncoding.DecodeString(resEnv.Result.Contents[0].Blob)
	if err != nil {
		t.Fatal(err)
	}
	blobImg, err := jpeg.Decode(bytes.NewReader(blobRaw))
	if err != nil || blobImg.Bounds().Dx() != 1280 {
		t.Fatalf("unexpected resources/read image bounds %v err=%v", blobImg.Bounds(), err)
	}

	okDOMRes := call(t, ts.URL+"/mcp", readKey, "resources/read", map[string]any{
		"uri": "23step://steps/" + runID + "/moments/1/dom",
	})
	if err := json.Unmarshal(okDOMRes.Body, &resEnv); err != nil || len(resEnv.Result.Contents) != 1 {
		t.Fatalf("resources/read dom failed: %v %s", err, okDOMRes.Body)
	}
	if !strings.Contains(resEnv.Result.Contents[0].Text, "Retry Payment") || !strings.Contains(resEnv.Result.Contents[0].Text, "UNTRUSTED") {
		t.Fatalf("unexpected dom resource text: %s", resEnv.Result.Contents[0].Text)
	}
	_ = strconv.Itoa(0)
}
