package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestGetFrameReadsTheRequestedBranch(t *testing.T) {
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner, ServeMCP: "1",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	created := postJSON(t, ts, http.MethodPost, "/runs", `{"screen_w":32,"screen_h":32,"scale":1,"run_name":"branches"}`, testToken)
	var run contract.CreateRunResponse
	if err := json.Unmarshal([]byte(readBody(t, created)), &run); err != nil || created.StatusCode != http.StatusCreated {
		t.Fatalf("create %d %v", created.StatusCode, err)
	}
	mainUp := uploadColored(t, ts, run.RunID, `{"seq":1,"trigger":"click","ts":"2026-01-01T00:00:01Z","x":1,"y":1,"window_title":"main","app":"app"}`, 0, 80, 200)
	forkUp := uploadColored(t, ts, run.RunID, `{"seq":1,"trigger":"click","ts":"2026-01-01T00:00:02Z","x":2,"y":2,"window_title":"fork","app":"app","branch":"agent-a","parent_branch":"main","fork_kind":"frame","fork_seq":1,"fork_branch":"main"}`, 220, 30, 40)
	if mainUp == forkUp {
		t.Fatal("fixture colors match")
	}

	owner, err := srv.accounts.PrincipalForEmail(context.Background(), testOwner)
	if err != nil {
		t.Fatal(err)
	}
	key, _, err := srv.accounts.CreateKey(context.Background(), owner, "reader", []string{tenant.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	listed := mcpRaw(t, ts.URL, key, "tools/list", nil)
	if !strings.Contains(listed, `"branch"`) || !strings.Contains(listed, "main") {
		t.Fatal("MCP read tools do not advertise branch")
	}

	mainFrame := mcpImage(t, ts.URL, key, map[string]any{"id": run.RunID, "seq": 1})
	same := mcpImage(t, ts.URL, key, map[string]any{"id": run.RunID, "seq": 1, "branch": "main"})
	forkFrame := mcpImage(t, ts.URL, key, map[string]any{"id": run.RunID, "seq": 1, "branch": "agent-a"})
	if !colorClose(mainFrame, same) || colorClose(mainFrame, forkFrame) {
		t.Fatalf("main %v same %v fork %v", mainFrame, same, forkFrame)
	}
	if forkFrame[0] < forkFrame[2] {
		t.Fatalf("fork frame did not keep its red %v", forkFrame)
	}
	bad := mcpCall(t, ts.URL, key, "get_frame", map[string]any{"id": run.RunID, "seq": 1, "branch": "../secret"})
	if !bad.IsError || !strings.Contains(textOfMCP(bad), "branch is invalid") {
		t.Fatalf("bad branch %+v %s", bad, textOfMCP(bad))
	}
}

func uploadColored(t *testing.T, ts *httptest.Server, runID, body string, r, g, b int) [3]int {
	t.Helper()
	res := postJSON(t, ts, http.MethodPost, "/runs/"+runID+"/frames", body, testToken)
	var up contract.FrameUpload
	raw := readBody(t, res)
	if err := json.Unmarshal([]byte(raw), &up); err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("upload %d %s", res.StatusCode, raw)
	}
	putPNG(t, up.UploadURL, solidColorPNG(t, r, g, b))
	return [3]int{r, g, b}
}

func solidColorPNG(t *testing.T, r, g, b int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 8, 8))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i] = uint8(r)
		img.Pix[i+1] = uint8(g)
		img.Pix[i+2] = uint8(b)
		img.Pix[i+3] = 255
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func mcpImage(t *testing.T, base, key string, args map[string]any) [3]int {
	t.Helper()
	got := mcpCall(t, base, key, "get_frame", args)
	if got.IsError {
		t.Fatalf("get_frame %s %+v", textOfMCP(got), args)
	}
	for _, c := range got.Content {
		if c["type"] != "image" {
			continue
		}
		data, _ := c["data"].(string)
		raw, err := base64.StdEncoding.DecodeString(data)
		if err != nil {
			t.Fatal(err)
		}
		img, err := png.Decode(bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		rr, gg, bb, _ := img.At(img.Bounds().Min.X, img.Bounds().Min.Y).RGBA()
		return [3]int{int(rr >> 8), int(gg >> 8), int(bb >> 8)}
	}
	t.Fatal("no image")
	return [3]int{}
}

func colorClose(a, b [3]int) bool {
	for i := range a {
		d := a[i] - b[i]
		if d < 0 {
			d = -d
		}
		if d > 12 {
			return false
		}
	}
	return true
}
