package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestDeduplicatedFramePointerSkipsUploadAndResolvesInHTTPAndMCP(t *testing.T) {
	dir := t.TempDir()
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: dir,
		OwnerEmail: testOwner, ServeMCP: "1",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	created := postJSON(t, ts, http.MethodPost, "/runs", `{"screen_w":640,"screen_h":400,"scale":1,"run_name":"dedup-e2e"}`, testToken)
	var run contract.CreateRunResponse
	if err := json.Unmarshal([]byte(readBody(t, created)), &run); err != nil || created.StatusCode != http.StatusCreated {
		t.Fatalf("create run %d %v", created.StatusCode, err)
	}

	pngBytes := solidColorPNG(t, 40, 110, 220)
	fp, err := contract.FingerprintPNG(pngBytes)
	if err != nil {
		t.Fatal(err)
	}

	// Frame 1: canonical frame uploads PNG bytes.
	f1Body, _ := json.Marshal(contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: "2026-11-20T09:00:01Z",
		X: 120, Y: 80, WindowTitle: "Dashboard", App: "Chrome",
		URL: "https://app.example/dash", Width: fp.Width, Height: fp.Height,
		SHA256: fp.SHA256, PHash: fp.PHash,
		DOMSnapshot: "[h1] Dashboard\n[button] Save",
	})
	res1 := postJSON(t, ts, http.MethodPost, "/runs/"+run.RunID+"/frames", string(f1Body), testToken)
	var up1 contract.FrameUpload
	if err := json.Unmarshal([]byte(readBody(t, res1)), &up1); err != nil || up1.UploadURL == "" || up1.Deduplicated {
		t.Fatalf("frame 1 upload response: %+v err=%v", up1, err)
	}
	putPNG(t, up1.UploadURL, pngBytes)

	// Frame 2: visually identical to Frame 1 -> pointer stored, UploadURL is empty, no 000002.png written.
	f2Body, _ := json.Marshal(contract.Frame{
		Seq: 2, Trigger: contract.TriggerTimer, Ts: "2026-11-20T09:00:02Z",
		X: 120, Y: 80, WindowTitle: "Dashboard", App: "Chrome",
		URL: "https://app.example/dash", Width: fp.Width, Height: fp.Height,
		SHA256: fp.SHA256, PHash: fp.PHash, IdenticalToSeq: 1,
	})
	res2 := postJSON(t, ts, http.MethodPost, "/runs/"+run.RunID+"/frames", string(f2Body), testToken)
	var up2 contract.FrameUpload
	if err := json.Unmarshal([]byte(readBody(t, res2)), &up2); err != nil || !up2.Deduplicated || up2.UploadURL != "" {
		t.Fatalf("expected deduplicated frame 2 without UploadURL, got %+v err=%v", up2, err)
	}

	if _, err := os.Stat(filepath.Join(dir, "runs", run.RunID, "frames", "000002.png")); !os.IsNotExist(err) {
		t.Fatalf("duplicate 000002.png should not exist on disk, stat err=%v", err)
	}

	// HTTP frame endpoint transparently resolves Frame 2 -> Frame 1's stored PNG.
	getF2, _ := http.NewRequest(http.MethodGet, ts.URL+"/runs/"+run.RunID+"/frames/2", nil)
	getF2.Header.Set("Authorization", "Bearer "+testToken)
	f2HTTP, err := http.DefaultClient.Do(getF2)
	if err != nil {
		t.Fatal(err)
	}
	gotPNG := readBodyBytes(t, f2HTTP)
	if f2HTTP.StatusCode != http.StatusOK || len(gotPNG) != len(pngBytes) {
		t.Fatalf("GET /runs/%s/frames/2 status=%d len=%d want %d", run.RunID, f2HTTP.StatusCode, len(gotPNG), len(pngBytes))
	}

	// MCP get_run_summary / get_step_summary reports =s1 and get_step_image / get_moment_image resolves cleanly.
	key, _, err := srv.accounts.CreateKey(context.Background(), mustPrincipal(t, srv), "mcp-dedup", []string{tenant.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	sum := mcpCall(t, ts.URL, key, "get_step_summary", map[string]any{"step_id": run.RunID})
	if sum.IsError || !strings.Contains(textOfMCP(sum), "=s1") {
		t.Fatalf("expected =s1 dedup marker in get_step_summary, got:\n%s", textOfMCP(sum))
	}
	skip := mcpCall(t, ts.URL, key, "get_moment_image", map[string]any{
		"step_id": run.RunID, "moment": 2, "skip_if_duplicate": true,
	})
	if skip.IsError || !strings.Contains(textOfMCP(skip), "visually identical to step 1") {
		t.Fatalf("expected skip_if_duplicate pointer message, got:\n%s", textOfMCP(skip))
	}
	resolved := mcpCall(t, ts.URL, key, "get_moment_image", map[string]any{
		"step_id": run.RunID, "moment": 2, "format": "webp",
	})
	if resolved.IsError || !strings.Contains(textOfMCP(resolved), "identical_to_step=1") {
		t.Fatalf("expected resolved image with identical_to_step=1, got:\n%s", textOfMCP(resolved))
	}
}
