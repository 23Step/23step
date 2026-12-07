package mcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/jpeg"
	"image/png"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/23Step/23step/server/internal/billing"
	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/preview"
	"github.com/23Step/23step/server/internal/tenant"
	"golang.org/x/image/webp"
)

func TestMCPTelemetrySheetCompaction(t *testing.T) {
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
	other, err := db.EnsureUserOrg(ctx, "viewer@example.com")
	if err != nil {
		t.Fatal(err)
	}
	keyPlain, _, err := db.CreateKey(ctx, owner, "agent", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	otherReadPlain, _, err := db.CreateKey(ctx, other, "viewer", []string{tenant.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	key, err := db.ResolveKey(ctx, keyPlain)
	if err != nil {
		t.Fatal(err)
	}

	const runID = "run-telemetry"
	const shareID = "dddddddddddddddddddddddddddddddd"
	if err := db.InsertRun(ctx, key, tenant.RunMeta{
		ID: runID, ShareID: shareID, Name: "telemetry compaction",
		CreatedAt: "2026-11-19T18:00:00Z", Visibility: "public", Source: "otel",
		Prompt: "Diagnose the worker timeout",
	}); err != nil {
		t.Fatal(err)
	}

	bulkyResult := strings.Repeat("worker queue depth=42 latency_p99=812ms status=retrying\n", 26)
	events := []tenant.TraceEvent{
		{
			ID: "ev-prompt", RunID: runID, Kind: "user_prompt",
			Ts: "2026-11-19T18:00:01Z", TsUnix: 1795111201_000000000,
			Harness: "gemini-cli", Text: "Diagnose the worker timeout",
		},
		{
			ID: "ev-thought", RunID: runID, Kind: "thought",
			Ts: "2026-11-19T18:00:02Z", TsUnix: 1795111202_000000000,
			Harness: "gemini-cli", Text: "UNIQUE_THOUGHT_PAYLOAD_FOR_COMPACTION_CHECK",
		},
		{
			ID: "ev-call", RunID: runID, Kind: "tool_call",
			Ts: "2026-11-19T18:00:03Z", TsUnix: 1795111203_000000000,
			ToolName: "check_queue", Harness: "gemini-cli", Args: `{"service":"worker-eu"}`,
		},
		{
			ID: "ev-result", RunID: runID, Kind: "tool_result",
			Ts: "2026-11-19T18:00:04Z", TsUnix: 1795111204_000000000,
			DurationMS: 340, ToolName: "check_queue", Harness: "gemini-cli", Status: "OK",
			Result: bulkyResult,
		},
	}
	if err := db.InsertTraceEvents(ctx, key, events); err != nil {
		t.Fatal(err)
	}

	srv := &Server{
		DB: db,
		Frames: memFrames{
			man: map[string]contract.Manifest{runID: {RunID: runID, Source: "otel"}},
		},
		Plans:     billing.DefaultCatalog(""),
		PublicURL: "https://mcp.23step.com",
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	// 1. Default get_step compacts bulky telemetry text/args/result out of JSON.
	compactRes := rpc(t, ts.URL+"/mcp", keyPlain, "tools/call", map[string]any{
		"name":      "get_step",
		"arguments": map[string]any{"id": runID},
	})
	if compactRes.IsError {
		t.Fatalf("compact get_step error: %s", textOf(compactRes))
	}
	compactJSON := string(compactRes.Structured)
	if strings.Contains(compactJSON, "UNIQUE_THOUGHT_PAYLOAD_FOR_COMPACTION_CHECK") || strings.Contains(compactJSON, "worker queue depth=42") {
		t.Fatalf("default get_step leaked bulky telemetry text instead of compacting:\n%s", compactJSON)
	}
	if !strings.Contains(compactJSON, `"events_compacted":true`) || !strings.Contains(compactJSON, `"sheet_count":2`) {
		t.Fatalf("expected events_compacted=true and sheet_count=2:\n%s", compactJSON)
	}
	// Multi-page ev-result spans sheet 1 (cell 4) and sheet 2 (cell 1), so sheets=[1,2].
	if !strings.Contains(compactJSON, `"sheets":[1,2]`) {
		t.Fatalf("expected paginated event to advertise sheets [1,2]:\n%s", compactJSON)
	}

	// 2. Explicit include_text=true returns raw telemetry strings when needed.
	fullRes := rpc(t, ts.URL+"/mcp", keyPlain, "tools/call", map[string]any{
		"name":      "get_step",
		"arguments": map[string]any{"id": runID, "include_text": true},
	})
	if fullRes.IsError {
		t.Fatalf("include_text get_step error: %s", textOf(fullRes))
	}
	fullJSON := string(fullRes.Structured)
	if !strings.Contains(fullJSON, "UNIQUE_THOUGHT_PAYLOAD_FOR_COMPACTION_CHECK") || !strings.Contains(fullJSON, "worker queue depth=42") {
		t.Fatalf("include_text=true missing raw event payload:\n%s", fullJSON)
	}
	if len(compactJSON) >= len(fullJSON) {
		t.Fatalf("expected compact JSON (%d B) < full JSON (%d B)", len(compactJSON), len(fullJSON))
	}

	// 3. get_step_sheet returns one 1568×980 2×2 image even for telemetry-only steps,
	// including for cross-org readers opening a public step link.
	sheet1 := rpc(t, ts.URL+"/mcp", otherReadPlain, "tools/call", map[string]any{
		"name":      "get_step_sheet",
		"arguments": map[string]any{"id": "https://app.23step.com/s/" + shareID, "n": 1},
	})
	if sheet1.IsError {
		t.Fatalf("get_step_sheet 1 error: %s", textOf(sheet1))
	}
	img := decodeMCPImage(t, sheet1)
	if img.Bounds().Dx() != preview.SheetW || img.Bounds().Dy() != preview.SheetH {
		t.Fatalf("sheet 1 bounds = %v, want %dx%d", img.Bounds(), preview.SheetW, preview.SheetH)
	}
	if !strings.Contains(string(sheet1.Structured), `"total_sheets":2`) || !strings.Contains(string(sheet1.Structured), `"user_prompt"`) {
		t.Fatalf("sheet 1 structured metadata missing kinds/total_sheets: %s", sheet1.Structured)
	}

	outOfRange := rpc(t, ts.URL+"/mcp", keyPlain, "tools/call", map[string]any{
		"name":      "get_step_sheet",
		"arguments": map[string]any{"id": runID, "n": 3},
	})
	if !outOfRange.IsError || !strings.Contains(textOf(outOfRange), "out of range") {
		t.Fatalf("expected out of range error, got %+v", outOfRange)
	}
}

func decodeMCPImage(t *testing.T, r rpcResult) image.Image {
	t.Helper()
	var imgCount int
	var decoded image.Image
	for _, c := range r.Content {
		m, _ := c.(map[string]any)
		if m["type"] != "image" {
			continue
		}
		imgCount++
		b64, _ := m["data"].(string)
		mime, _ := m["mimeType"].(string)
		raw, err := base64.StdEncoding.DecodeString(b64)
		if err != nil {
			t.Fatal(err)
		}
		switch mime {
		case "image/webp":
			decoded, err = webp.Decode(bytes.NewReader(raw))
		case "image/jpeg":
			decoded, err = jpeg.Decode(bytes.NewReader(raw))
		default:
			decoded, err = png.Decode(bytes.NewReader(raw))
		}
		if err != nil {
			t.Fatalf("decode %s: %v", mime, err)
		}
	}
	if imgCount != 1 {
		t.Fatalf("expected exactly 1 single 2x2 sheet image, got %d", imgCount)
	}
	return decoded
}
