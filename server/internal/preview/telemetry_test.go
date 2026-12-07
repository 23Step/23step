package preview

import (
	"bytes"
	"image"
	"image/png"
	"os"
	"strings"
	"testing"
	"time"
)

func TestTelemetryAndMixedSheetCompaction(t *testing.T) {
	exitZero := 0
	exitFail := 1
	click := uiPNG(t, 1600, 1000, 560, 268)

	entries := []TimelineEntry{
		// Empty session heartbeat should be filtered out when substantive entries exist.
		{Kind: "session", ID: "ev-hb", Ts: "2026-11-19T16:51:12Z", Harness: "gemini-cli"},
		{Kind: "user_prompt", ID: "ev-1", Ts: "2026-11-19T16:51:13.100Z", Harness: "gemini-cli", Text: "Inspect the failing deployment and fix the CSP image loader."},
		{Kind: "thought", ID: "ev-2", Ts: "2026-11-19T16:51:13.400Z", Harness: "gemini-cli", Text: "Checking step_html.go and deploy-production.sh for origin mismatches."},
		{Kind: "frame", Seq: 1, Ts: "2026-11-19T16:51:14.000Z", Trigger: "click", X: 560, Y: 268, ScreenW: 1600, ScreenH: 1000, PNG: click},
		{Kind: "command", Seq: 1, Ts: "2026-11-19T16:51:14.500Z", Command: "git diff internal/api/step_html.go", Cwd: "/workspace", Shell: "zsh", ExitCode: &exitZero, DurationMS: 42},
		{Kind: "tool_call", ID: "ev-3", Ts: "2026-11-19T16:51:15.000Z", ToolName: "run_command", Harness: "gemini-cli", Args: `{"CommandLine":"./scripts/deploy-production.sh"}`},
		{Kind: "command", Seq: 2, Ts: "2026-11-19T16:51:15.200Z", Command: "./scripts/deploy-production.sh", Cwd: "/workspace", Shell: "zsh", ExitCode: &exitFail, DurationMS: 1280, Redacted: true},
	}

	cells := BuildSheetCells(entries)
	if len(cells) != 6 {
		t.Fatalf("expected 6 cells (empty session filtered), got %d", len(cells))
	}
	wantKinds := []string{"user_prompt", "thought", "frame", "command", "tool_call", "command"}
	for i, want := range wantKinds {
		if cells[i].Kind != want {
			t.Fatalf("cell %d kind = %q, want %q", i, cells[i].Kind, want)
		}
		if cells[i].TimelineIndex != i {
			t.Fatalf("cell %d timeline_index = %d, want %d", i, cells[i].TimelineIndex, i)
		}
	}

	// Sheet 1 packs cells 0..3 into a single 1568×980 2×2 image.
	raw1, mime1, err := Sheet(cells[:4], SheetW)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw1) > SheetBudget {
		t.Fatalf("sheet 1 %d bytes exceeds budget %d", len(raw1), SheetBudget)
	}
	img1 := decodeSheet(t, mime1, raw1)
	if dump := os.Getenv("STEP23_DUMP_SHEET"); dump != "" {
		var pngBuf bytes.Buffer
		if err := png.Encode(&pngBuf, img1); err == nil {
			_ = os.WriteFile(dump, pngBuf.Bytes(), 0o644)
		}
	}
	if img1.Bounds().Dx() != SheetW || img1.Bounds().Dy() != SheetH {
		t.Fatalf("sheet 1 bounds %v", img1.Bounds())
	}
	for q := 0; q < 4; q++ {
		col, row := q%2, q/2
		if !bandHasInk(img1, col, row) {
			t.Fatalf("quadrant (%d,%d) missing title band ink", col, row)
		}
	}
	// Quadrant (0,0) is user_prompt text card: verify header/body ink is rendered.
	if !quadrantHasBodyInk(img1, 0, 0) || !quadrantHasBodyInk(img1, 1, 0) || !quadrantHasBodyInk(img1, 1, 1) {
		t.Fatal("telemetry/command quadrants missing rendered text ink")
	}
	// Quadrant (0,1) is click screenshot: verify red click marker is preserved.
	if !hasRed(img1, sheetCellW/2, sheetCellH+sheetCellH/2, 24) {
		t.Fatal("frame quadrant in mixed sheet lost click marker")
	}

	// Phone rendition (784×490) must also stay within budget and preserve 16:10 aspect.
	phoneRaw, phoneMIME, err := Sheet(cells[:4], SheetPhoneW)
	if err != nil {
		t.Fatal(err)
	}
	phoneImg := decodeSheet(t, phoneMIME, phoneRaw)
	if phoneImg.Bounds().Dx() != SheetPhoneW || phoneImg.Bounds().Dy() != SheetH/2 {
		t.Fatalf("phone sheet bounds %v", phoneImg.Bounds())
	}

	// Sheet 2 packs cells 4..5 into top row and leaves bottom row blank.
	raw2, mime2, err := Sheet(cells[4:], SheetW)
	if err != nil {
		t.Fatal(err)
	}
	img2 := decodeSheet(t, mime2, raw2)
	if !quadrantHasBodyInk(img2, 0, 0) || !quadrantHasBodyInk(img2, 1, 0) {
		t.Fatal("sheet 2 top quadrants missing telemetry/command ink")
	}
	if !blankCell(img2, 0, 1) || !blankCell(img2, 1, 1) {
		t.Fatal("sheet 2 unused bottom quadrants were not left blank")
	}
}

func TestLongTelemetryPaginatesAcrossCells(t *testing.T) {
	var b strings.Builder
	for i := 1; i <= 34; i++ {
		b.WriteString("line ")
		b.WriteString(strings.Repeat("x", 48))
		b.WriteByte('\n')
	}
	cells := BuildSheetCells([]TimelineEntry{{
		Kind:     "tool_result",
		ID:       "ev-long",
		Ts:       "2026-11-19T17:00:00Z",
		ToolName: "read_file",
		Result:   b.String(),
	}})
	if len(cells) != 2 {
		t.Fatalf("expected 2 paginated cells for 35-line tool_result, got %d", len(cells))
	}
	if cells[0].Page != 1 || cells[0].Pages != 2 || cells[1].Page != 2 || cells[1].Pages != 2 {
		t.Fatalf("unexpected page metadata: %+v %+v", cells[0], cells[1])
	}
	if cells[0].TimelineIndex != 0 || cells[1].TimelineIndex != 0 {
		t.Fatalf("paginated cells must map back to timeline index 0: %d %d", cells[0].TimelineIndex, cells[1].TimelineIndex)
	}
	if !strings.Contains(cells[0].Title, "(1/2)") || !strings.Contains(cells[1].Title, "(2/2)") {
		t.Fatalf("titles missing page indicator: %q %q", cells[0].Title, cells[1].Title)
	}

	// Verify MaxCellsPerEntry cap + overflow hint for huge outputs.
	var huge strings.Builder
	for i := 1; i <= 150; i++ {
		huge.WriteString("row output payload detail\n")
	}
	capped := BuildSheetCells([]TimelineEntry{{
		Kind:     "tool_result",
		ID:       "ev-huge",
		Ts:       "2026-11-19T17:01:00Z",
		ToolName: "search",
		Result:   huge.String(),
	}})
	if len(capped) != MaxCellsPerEntry {
		t.Fatalf("expected cap of %d cells, got %d", MaxCellsPerEntry, len(capped))
	}
	lastLines := capped[len(capped)-1].Lines
	if !strings.Contains(lastLines[len(lastLines)-1], "include_text=true") {
		t.Fatalf("expected overflow hint on final line, got %q", lastLines[len(lastLines)-1])
	}

	// Sole session heartbeat is kept when no other entries exist yet.
	sole := BuildSheetCells([]TimelineEntry{{Kind: "session", ID: "ev-only", Ts: "2026-11-19T17:02:00Z", Harness: "cursor"}})
	if len(sole) != 1 {
		t.Fatalf("expected sole session heartbeat to keep 1 cell, got %d", len(sole))
	}
}

func TestBuildSheetCellsLargePayloadLinearSpeed(t *testing.T) {
	// Simulate ~1MB of minified JSON across 32KB tool outputs (the exact shape
	// that previously triggered O(L^2) MeasureString wrapping).
	chunk := `{"path":"/workspace/internal/api/step.go","content":"` + strings.Repeat("abcdef0123456789,:/;", 1600) + `"}`
	entries := make([]TimelineEntry, 0, 32)
	for i := 0; i < 32; i++ {
		entries = append(entries, TimelineEntry{
			Kind:     "tool_result",
			ID:       "ev-big",
			Ts:       "2026-11-19T17:00:00Z",
			ToolName: "read_file",
			Result:   chunk,
		})
	}
	start := time.Now()
	cells := BuildSheetCells(entries)
	elapsed := time.Since(start)
	if len(cells) != 32*MaxCellsPerEntry {
		t.Fatalf("expected %d cells, got %d", 32*MaxCellsPerEntry, len(cells))
	}
	if elapsed > 250*time.Millisecond {
		t.Fatalf("BuildSheetCells on ~1MB took %v (want <250ms)", elapsed)
	}
	t.Logf("BuildSheetCells on ~1MB minified JSON completed in %v", elapsed)

	// Verify cached monoLineWrapper matches uncached wrapPixelLines.
	mono, err := monoFace()
	if err != nil {
		t.Fatal(err)
	}
	sample := []string{
		"short line",
		`{"url":"https://app.23step.com/s/demo","note":"unicode — café 日本語 /path/to/file/with/many/segments,key:value;more"}`,
		strings.Repeat("x", 240),
	}
	maxW := sheetCellW - textPadX*2 - 6
	gotFast := newMonoLineWrapper().wrapLines(sample, maxW)
	gotRef := wrapPixelLines(mono, sample, maxW)
	if strings.Join(gotFast, "\n") != strings.Join(gotRef, "\n") {
		t.Fatalf("monoLineWrapper mismatch:\nfast=%q\nref =%q", gotFast, gotRef)
	}
}

func quadrantHasBodyInk(img image.Image, col, row int) bool {
	x0 := col*sheetCellW + 14
	y0 := row*sheetCellH + 48
	bright := 0
	for y := y0; y < y0+260; y++ {
		for x := x0; x < x0+520; x++ {
			r, g, b, _ := img.At(x, y).RGBA()
			if r>>8 > 165 || g>>8 > 165 || b>>8 > 165 {
				bright++
			}
		}
	}
	return bright > 40
}
