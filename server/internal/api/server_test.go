package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
)

const testToken = "test-token-0123456789"
const testMediaKey = "0123456789abcdef0123456789abcdef"
const testOwner = "owner@example.com"
const testMember = "member@example.com"

func newTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner, Team: testMember + ",@squad.test",
		GoogleClient: "test-client.apps.googleusercontent.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })
	return ts
}

func sessionReq(t *testing.T, method, url, body, email string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if body != "" && method != http.MethodGet {
		req.Header.Set("Content-Type", "application/json")
	}
	if email != "" {
		sum := sha256.Sum256([]byte("step23-session:" + testToken))
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: signSession(sum[:], email, time.Now().Add(time.Hour))})
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestMCPUnmountedWhenDisabled(t *testing.T) {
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
	res, err := http.Post(ts.URL+"/mcp", "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("unmounted /mcp %d", res.StatusCode)
	}
	health, err := http.Get(ts.URL + "/health")
	if err != nil {
		t.Fatal(err)
	}
	health.Body.Close()
	if health.StatusCode != http.StatusOK {
		t.Fatalf("health %d", health.StatusCode)
	}
}

func TestRefuseEmptyOrShortToken(t *testing.T) {
	if _, err := New(Config{MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir()}); err != nil {
		t.Fatalf("empty token should boot with accounts, got %v", err)
	}
	if _, err := New(Config{Token: "too-short", MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir()}); err == nil || !strings.Contains(err.Error(), "refusing to start") {
		t.Fatal("short token was accepted")
	}
	if _, err := New(Config{Storage: "local", LocalDir: t.TempDir()}); err == nil || !strings.Contains(err.Error(), "STEP23_MEDIA_KEY") {
		t.Fatal("missing media key was accepted")
	}
}

func TestAuthAndCapabilityURLs(t *testing.T) {
	ts := newTestServer(t)
	res, err := http.Get(ts.URL + "/health")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("health without token %d", res.StatusCode)
	}
	res, err = http.Post(ts.URL+"/runs", "application/json", strings.NewReader(`{"screen_w":100,"screen_h":50,"scale":1}`))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("create without token %d", res.StatusCode)
	}
	bad, err := http.NewRequest(http.MethodPost, ts.URL+"/runs", strings.NewReader(`{"screen_w":100,"screen_h":50,"scale":1}`))
	if err != nil {
		t.Fatal(err)
	}
	bad.Header.Set("Authorization", "Bearer wrong-token-value")
	bad.Header.Set("Content-Type", "application/json")
	res, err = http.DefaultClient.Do(bad)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong token status %d", res.StatusCode)
	}

	run := createRun(t, ts, 200, 100, 1)
	// Manifest requires the token. The view does not.
	res, err = http.Get(ts.URL + "/runs/" + run.RunID)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("manifest without token status %d", res.StatusCode)
	}
	res, err = http.Get(ts.URL + "/runs/" + run.RunID + "/view")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("view without token %d", res.StatusCode)
	}

	up := postFrame(t, ts, run.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: "2026-01-01T00:00:00Z",
		X: 50, Y: 25, WindowTitle: "demo", App: "XTerm/xterm", Button: intPtr(1),
		URL: "http://user:secret@example.com/demo",
	}, false)
	putPNG(t, up.UploadURL, tinyPNG(t))
	// A second registration is the same object and a fresh URL.
	up2 := postFrame(t, ts, run.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: "2026-01-01T00:00:00Z",
		X: 1, Y: 1, WindowTitle: "changed",
	}, false)
	if up2.Object != up.Object {
		t.Fatalf("object changed %s %s", up.Object, up2.Object)
	}
	if up2.UploadURL == up.UploadURL {
		t.Fatal("expected a fresh upload url")
	}
	// The first metadata wins, and a repeat PUT is 412.
	openFrame, err := http.Get(ts.URL + "/runs/" + run.RunID + "/frames/1")
	if err != nil {
		t.Fatal(err)
	}
	openFrame.Body.Close()
	if openFrame.StatusCode != http.StatusUnauthorized {
		t.Fatalf("frame without token %d", openFrame.StatusCode)
	}
	res = authed(t, ts, http.MethodGet, "/runs/"+run.RunID+"/frames/1", "")
	if err != nil {
		t.Fatal(err)
	}
	img, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || !bytes.HasPrefix(img, []byte("\x89PNG")) {
		t.Fatalf("frame get %d", res.StatusCode)
	}
	req, _ := http.NewRequest(http.MethodPut, up2.UploadURL, bytes.NewReader(tinyPNG(t)))
	req.Header.Set("Content-Type", "image/png")
	req.Header.Set("x-goog-if-generation-match", "0")
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusPreconditionFailed {
		t.Fatalf("second put status %d", res.StatusCode)
	}

	res = authed(t, ts, http.MethodGet, "/runs/"+run.RunID+"/view", "")
	html, _ := io.ReadAll(res.Body)
	res.Body.Close()
	page := string(html)
	if !strings.Contains(page, "/runs/"+run.RunID+"/frames/1") {
		t.Fatal("view does not point at the frame route")
	}
	if !strings.Contains(page, "left:25.0000%;top:25.0000%") {
		t.Fatalf("marker missing in %s", page)
	}
	if !strings.Contains(page, "demo") {
		t.Fatal("title missing")
	}
	if !strings.Contains(page, "url http://user:secret@example.com/demo") {
		t.Fatal("view did not show the frame url")
	}
	if !strings.Contains(page, "60000") || !strings.Contains(page, "setTimeout") {
		t.Fatal("live view should refresh until it has been idle for about 60s")
	}

	// Seq cap, finalize gaps, batch, and live manifest order.
	postFrame(t, ts, run.RunID, contract.Frame{
		Seq: 3, Trigger: contract.TriggerKey, Ts: "2026-01-01T00:00:02Z",
		X: 0, Y: 0, KeyCategory: contract.KeyEnter,
	}, false)
	man := getManifest(t, ts, run.RunID)
	if man.Finalized || len(man.Frames) != 2 || man.Frames[0].Seq != 1 || man.Frames[1].Seq != 3 {
		t.Fatalf("live manifest %+v", man)
	}
	if man.Frames[0].WindowTitle != "demo" {
		t.Fatalf("idempotent rewrite changed metadata: %+v", man.Frames[0])
	}
	if len(man.Gaps) != 1 || man.Gaps[0].Missing[0] != 2 {
		t.Fatalf("gaps %+v", man.Gaps)
	}
	batch := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/frames",
		`{"frames":[{"seq":4,"trigger":"timer","ts":"2026-01-01T00:00:04Z","x":1,"y":2},{"seq":2,"trigger":"key","ts":"2026-01-01T00:00:01Z","x":3,"y":4,"key_category":"letter"}]}`)
	var batchOut contract.BatchFrameResponse
	if err := json.NewDecoder(batch.Body).Decode(&batchOut); err != nil {
		t.Fatal(err)
	}
	batch.Body.Close()
	if batch.StatusCode != http.StatusOK || len(batchOut.Frames) != 2 {
		t.Fatalf("batch %d %+v", batch.StatusCode, batchOut)
	}
	man = getManifest(t, ts, run.RunID)
	if man.FrameCount != 4 || man.Frames[0].Seq != 1 || man.Frames[1].Seq != 2 || man.Frames[3].Seq != 4 {
		t.Fatalf("order %+v", man.Frames)
	}
	if len(man.Gaps) != 0 {
		t.Fatalf("gaps after fill %+v", man.Gaps)
	}
	fin := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/finalize", `{}`)
	if fin.StatusCode != http.StatusOK {
		t.Fatalf("finalize %d", fin.StatusCode)
	}
	fin.Body.Close()
	// Finalize without a token is rejected.
	open, err := http.Post(ts.URL+"/runs/"+run.RunID+"/finalize", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	open.Body.Close()
	if open.StatusCode != http.StatusUnauthorized {
		t.Fatalf("open finalize %d", open.StatusCode)
	}
	man = getManifest(t, ts, run.RunID)
	if !man.Finalized {
		t.Fatal("expected finalized")
	}
	finalView := authed(t, ts, http.MethodGet, "/runs/"+run.RunID+"/view", "")
	if err != nil {
		t.Fatal(err)
	}
	finalHTML, _ := io.ReadAll(finalView.Body)
	finalView.Body.Close()
	if strings.Contains(string(finalHTML), "setTimeout") {
		t.Fatal("finalized view should not keep refreshing")
	}

	over := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/frames",
		`{"seq":5001,"trigger":"timer","ts":"2026-01-01T00:00:00Z","x":0,"y":0}`)
	over.Body.Close()
	if over.StatusCode != http.StatusBadRequest {
		t.Fatalf("cap status %d", over.StatusCode)
	}

	late := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/frames",
		`{"frames":[{"seq":5,"trigger":"timer","ts":"2026-01-01T00:00:05Z","x":1,"y":2}]}`)
	late.Body.Close()
	if late.StatusCode != http.StatusConflict {
		t.Fatalf("frame after finalize %d", late.StatusCode)
	}
}

func createRun(t *testing.T, ts *httptest.Server, w, h int, scale float64) contract.CreateRunResponse {
	t.Helper()
	body := `{"screen_w":` + itoa(w) + `,"screen_h":` + itoa(h) + `,"scale":1,"run_name":"harness"}`
	if scale != 1 {
		body = `{"screen_w":` + itoa(w) + `,"screen_h":` + itoa(h) + `,"scale":2}`
	}
	res := authed(t, ts, http.MethodPost, "/runs", body)
	defer res.Body.Close()
	if res.StatusCode != http.StatusCreated {
		b, _ := io.ReadAll(res.Body)
		t.Fatalf("create %d %s", res.StatusCode, b)
	}
	var out contract.CreateRunResponse
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if !contract.ValidRunID(out.RunID) || !strings.Contains(out.ViewerURL, "/view") {
		t.Fatalf("create response %+v", out)
	}
	return out
}

func postFrame(t *testing.T, ts *httptest.Server, id string, f contract.Frame, batch bool) contract.FrameUpload {
	t.Helper()
	raw, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	res := authed(t, ts, http.MethodPost, "/runs/"+id+"/frames", string(raw))
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(res.Body)
		t.Fatalf("frame %d %s", res.StatusCode, b)
	}
	var out contract.FrameUpload
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if out.Object != contract.PNGKey(id, f.Seq) || out.UploadURL == "" {
		t.Fatalf("upload %+v", out)
	}
	return out
}

func getManifest(t *testing.T, ts *httptest.Server, id string) contract.Manifest {
	t.Helper()
	res := authed(t, ts, http.MethodGet, "/runs/"+id, "")
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(res.Body)
		t.Fatalf("manifest %d %s", res.StatusCode, b)
	}
	var man contract.Manifest
	if err := json.NewDecoder(res.Body).Decode(&man); err != nil {
		t.Fatal(err)
	}
	return man
}

func putPNG(t *testing.T, url string, png []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPut, url, bytes.NewReader(png))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "image/png")
	req.Header.Set("x-goog-if-generation-match", "0")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("put %d", res.StatusCode)
	}
}

func authed(t *testing.T, ts *httptest.Server, method, path, body string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+testToken)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func tinyPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 2, 2))
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestViewUnknownRunIs404(t *testing.T) {
	ts := newTestServer(t)
	id, err := contract.NewRunID()
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.Get(ts.URL + "/runs/" + id + "/view")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unknown view without token %d", res.StatusCode)
	}
	res = authed(t, ts, http.MethodGet, "/runs/"+id+"/view", "")
	res.Body.Close()
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown view status %d", res.StatusCode)
	}
}

func TestInstallerIsPublic(t *testing.T) {
	dir := t.TempDir()
	payload := []byte("not-a-real-elf")
	if err := os.WriteFile(filepath.Join(dir, "23step-linux-amd64"), payload, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(payload)
	line := hex.EncodeToString(sum[:]) + "  23step-linux-amd64\n"
	if err := os.WriteFile(filepath.Join(dir, "23step-linux-amd64.sha256"), []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}
	srv, err := New(Config{Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(), DistDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	res, err := http.Get(ts.URL + "/install.sh")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("install.sh %d", res.StatusCode)
	}
	if !strings.Contains(string(body), "API_BASE="+ts.URL) || !strings.Contains(string(body), "/dist/23step-linux-amd64") {
		t.Fatalf("install.sh was not templated: %s", body)
	}
	if strings.Contains(string(body), "__API_BASE__") {
		t.Fatal("placeholder left in served install.sh")
	}
	if res.Header.Get("Cache-Control") != "no-cache, max-age=0" {
		t.Fatalf("cache-control %q", res.Header.Get("Cache-Control"))
	}
	res, err = http.Get(ts.URL + "/dist/23step-linux-amd64")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || !bytes.Equal(got, payload) {
		t.Fatalf("binary status %d", res.StatusCode)
	}
	res, err = http.Get(ts.URL + "/dist/23step-linux-amd64.sha256")
	if err != nil {
		t.Fatal(err)
	}
	sumBody, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || !strings.Contains(string(sumBody), hex.EncodeToString(sum[:])) {
		t.Fatalf("checksum status %d body %s", res.StatusCode, sumBody)
	}
}

func artifactPath(t *testing.T, name string) string {
	t.Helper()
	dir := os.Getenv("STEP23_ARTIFACT_DIR")
	if dir == "" {
		dir = t.TempDir()
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, name)
}

func intPtr(n int) *int { return &n }

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [16]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
