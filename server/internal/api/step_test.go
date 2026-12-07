package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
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

func TestShareLinkAndAnnotations(t *testing.T) {
	ts := newTestServer(t)
	run := createRun(t, ts, 200, 100, 1)
	postFrame(t, ts, run.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: "2026-01-01T00:00:00Z",
		X: 10, Y: 20, WindowTitle: "Alpha", App: "Google-chrome/chrome",
		URL: "http://127.0.0.1:8765/a.html", Button: intPtr(1),
	}, false)
	putPNG(t, postFrame(t, ts, run.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: "2026-01-01T00:00:00Z",
		X: 10, Y: 20, App: "Google-chrome/chrome",
	}, false).UploadURL, tinyPNG(t))

	noAuth, err := http.Post(ts.URL+"/runs/"+run.RunID+"/share", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	noAuth.Body.Close()
	if noAuth.StatusCode != http.StatusUnauthorized {
		t.Fatalf("share without token %d", noAuth.StatusCode)
	}

	res := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/share", "{}")
	var created contract.ShareResponse
	if err := json.NewDecoder(res.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusCreated || !contract.ValidShareID(created.ShareID) || created.ShareID == run.RunID {
		t.Fatalf("share %+v status %d", created, res.StatusCode)
	}
	again := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/share", "{}")
	var second contract.ShareResponse
	if err := json.NewDecoder(again.Body).Decode(&second); err != nil {
		t.Fatal(err)
	}
	again.Body.Close()
	if second.ShareID != created.ShareID {
		t.Fatalf("share id changed %s %s", created.ShareID, second.ShareID)
	}

	page := sessionReq(t, http.MethodGet, ts.URL+"/s/"+created.ShareID, "", testOwner)
	html, _ := io.ReadAll(page.Body)
	page.Body.Close()
	if page.StatusCode != http.StatusOK || !strings.Contains(string(html), `rel="alternate"`) {
		t.Fatalf("step page %d", page.StatusCode)
	}
	if !strings.Contains(string(html), "Copy run link") || !strings.Contains(string(html), created.ShareID+".json") {
		t.Fatal("player chrome missing")
	}

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/s/"+created.ShareID, nil)
	req.Header.Set("Accept", "application/json")
	sum := sha256.Sum256([]byte("step23-session:" + testToken))
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: signSession(sum[:], testOwner, time.Now().Add(time.Hour))})
	negotiated, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var doc contract.StepDocument
	if err := json.NewDecoder(negotiated.Body).Decode(&doc); err != nil {
		t.Fatal(err)
	}
	negotiated.Body.Close()
	if negotiated.Header.Get("Content-Type") != "application/json" || doc.Schema != contract.StepSchema {
		t.Fatalf("negotiated %+v type %s", doc.Schema, negotiated.Header.Get("Content-Type"))
	}
	if len(doc.Frames) != 1 || doc.Frames[0].URL != "http://127.0.0.1:8765/a.html" {
		t.Fatalf("frame %+v", doc.Frames)
	}
	if !strings.Contains(doc.Frames[0].ImageURL, "/s/"+created.ShareID+"/frames/1") {
		t.Fatalf("image %s", doc.Frames[0].ImageURL)
	}

	raw := sessionReq(t, http.MethodGet, ts.URL+"/s/"+created.ShareID+".json", "", testOwner)
	raw.Body.Close()
	if raw.StatusCode != http.StatusOK {
		t.Fatalf("json %d", raw.StatusCode)
	}
	md := sessionReq(t, http.MethodGet, ts.URL+"/s/"+created.ShareID+".md", "", testOwner)
	mdBody, _ := io.ReadAll(md.Body)
	md.Body.Close()
	if md.StatusCode != http.StatusOK || !bytes.Contains(mdBody, []byte("## Frame 1")) {
		t.Fatalf("md %d %s", md.StatusCode, mdBody)
	}

	ann := `{"seq":1,"comment":"look here","strokes":[{"tool":"pen","color":"#ff2a2a","points":[[0.1,0.2],[0.3,0.4]]}]}`
	bare, err := http.NewRequest(http.MethodPut, ts.URL+"/s/"+created.ShareID+"/frames/1/annotations", strings.NewReader(ann))
	if err != nil {
		t.Fatal(err)
	}
	bare.Header.Set("Content-Type", "application/json")
	bare.AddCookie(stepCookie(testOwner))
	needMatch, err := http.DefaultClient.Do(bare)
	if err != nil {
		t.Fatal(err)
	}
	needMatch.Body.Close()
	if needMatch.StatusCode != http.StatusPreconditionRequired {
		t.Fatalf("missing If-Match %d", needMatch.StatusCode)
	}
	saved := putAnnotation(t, ts.URL+"/s/"+created.ShareID+"/frames/1/annotations", ann, "0")
	var stored contract.Annotation
	if err := json.NewDecoder(saved.Body).Decode(&stored); err != nil {
		t.Fatal(err)
	}
	saved.Body.Close()
	if saved.StatusCode != http.StatusOK || stored.Version != 1 || saved.Header.Get("ETag") != "1" {
		t.Fatalf("annotate %d version %d", saved.StatusCode, stored.Version)
	}
	stale := putAnnotation(t, ts.URL+"/s/"+created.ShareID+"/frames/1/annotations", ann, "0")
	stale.Body.Close()
	if stale.StatusCode != http.StatusPreconditionFailed {
		t.Fatalf("stale If-Match %d", stale.StatusCode)
	}
	bad := putAnnotation(t, ts.URL+"/s/"+created.ShareID+"/frames/1/annotations", `{"seq":1,"strokes":[{"tool":"nope","color":"#fff"}]}`, "1")
	rejected := bad
	rejected.Body.Close()
	if rejected.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad stroke %d", rejected.StatusCode)
	}

	againJSON := sessionReq(t, http.MethodGet, ts.URL+"/s/"+created.ShareID+".json", "", testOwner)
	if err != nil {
		t.Fatal(err)
	}
	var after contract.StepDocument
	if err := json.NewDecoder(againJSON.Body).Decode(&after); err != nil {
		t.Fatal(err)
	}
	againJSON.Body.Close()
	if after.Frames[0].Annotations.Comment != "look here" || len(after.Frames[0].Annotations.Strokes) != 1 {
		t.Fatalf("annotations %+v", after.Frames[0].Annotations)
	}

	missing, err := http.Get(ts.URL + "/s/" + strings.Repeat("ab", 16))
	if err != nil {
		t.Fatal(err)
	}
	missing.Body.Close()
	if missing.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown step %d", missing.StatusCode)
	}
}

func putAnnotation(t *testing.T, url, body, match string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPut, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	sum := sha256.Sum256([]byte("step23-session:" + testToken))
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: signSession(sum[:], testOwner, time.Now().Add(time.Hour))})
	if match != "" {
		req.Header.Set("If-Match", match)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestAnnotationDoesNotInventFrames(t *testing.T) {
	dir := t.TempDir()
	srv, err := New(Config{Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: dir, OwnerEmail: testOwner, Team: testMember})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	run := createRun(t, ts, 200, 100, 1)
	up := postFrame(t, ts, run.RunID, contract.Frame{
		Seq: 15, Trigger: contract.TriggerClick, Ts: "2026-01-01T00:00:15Z",
		X: 10, Y: 20, WindowTitle: "Alpha", App: "Google-chrome/chrome",
		URL: "http://127.0.0.1/a.html", Button: intPtr(1),
	}, false)
	putPNG(t, up.UploadURL, tinyPNG(t))
	shareRes := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/share", "{}")
	var share contract.ShareResponse
	if err := json.NewDecoder(shareRes.Body).Decode(&share); err != nil {
		t.Fatal(err)
	}
	shareRes.Body.Close()

	legacy := filepath.Join(dir, "runs", run.RunID, "frames", "000015.annotations.json")
	if err := os.WriteFile(legacy, []byte(`{"seq":15,"comment":"from-legacy","strokes":[],"version":0}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "runs", run.RunID, "frames", "notes.json"), []byte(`{"seq":99,"app":"ghost-app"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	doc := getStep(t, ts.URL+"/s/"+share.ShareID+".json")
	if len(doc.Frames) != 1 || doc.Frames[0].Seq != 15 || doc.Frames[0].App != "Google-chrome/chrome" {
		t.Fatalf("frames %+v", doc.Frames)
	}
	if doc.Frames[0].Annotations.Comment != "from-legacy" {
		t.Fatalf("legacy comment %q", doc.Frames[0].Annotations.Comment)
	}
	man := getManifest(t, ts, run.RunID)
	if man.FrameCount != 1 || man.Frames[0].App != "Google-chrome/chrome" {
		t.Fatalf("manifest %+v", man.Frames)
	}

	body := `{"seq":15,"comment":"kept","strokes":[{"tool":"pen","color":"#ff2a2a","points":[[0.1,0.2],[0.4,0.4]]}]}`
	saved := putAnnotation(t, ts.URL+"/s/"+share.ShareID+"/frames/15/annotations", body, "0")
	saved.Body.Close()
	if saved.StatusCode != http.StatusOK {
		t.Fatalf("put %d", saved.StatusCode)
	}
	if _, err := os.Stat(filepath.Join(dir, "runs", run.RunID, "annotations", "000015.json")); err != nil {
		t.Fatal(err)
	}
	doc = getStep(t, ts.URL+"/s/"+share.ShareID+".json")
	if len(doc.Frames) != 1 || doc.Frames[0].Annotations.Comment != "kept" || doc.Frames[0].App == "" {
		t.Fatalf("after put %+v", doc.Frames)
	}
	man = getManifest(t, ts, run.RunID)
	if man.FrameCount != 1 {
		t.Fatalf("manifest grew to %d", man.FrameCount)
	}
	view := authed(t, ts, http.MethodGet, "/runs/"+run.RunID+"/view", "")
	viewBody, _ := io.ReadAll(view.Body)
	view.Body.Close()
	if view.StatusCode != http.StatusOK || bytes.Contains(viewBody, []byte("ghost-app")) {
		t.Fatalf("view %d polluted", view.StatusCode)
	}
}

func TestAnnotationLimits(t *testing.T) {
	dir := t.TempDir()
	srv, err := New(Config{Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: dir, OwnerEmail: testOwner})
	if err != nil {
		t.Fatal(err)
	}
	srv.annLimit = newAnnLimiter(2, time.Hour)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })
	run := createRun(t, ts, 80, 40, 1)
	postFrame(t, ts, run.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerTimer, Ts: "2026-01-01T00:00:00Z",
		WindowTitle: "w", App: "app",
	}, false)
	shareRes := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/share", "{}")
	var share contract.ShareResponse
	if err := json.NewDecoder(shareRes.Body).Decode(&share); err != nil {
		t.Fatal(err)
	}
	shareRes.Body.Close()
	url := ts.URL + "/s/" + share.ShareID + "/frames/1/annotations"
	small := `{"seq":1,"comment":"a","strokes":[]}`
	for i, match := range []string{"0", "1"} {
		res := putAnnotation(t, url, small, match)
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("write %d status %d", i, res.StatusCode)
		}
	}
	limited := putAnnotation(t, url, small, "2")
	limited.Body.Close()
	if limited.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("rate limit %d", limited.StatusCode)
	}
	huge := `{"seq":1,"comment":"` + strings.Repeat("x", contract.MaxAnnotationBytes) + `","strokes":[]}`
	srv.annLimit = newAnnLimiter(5, time.Second)
	tooBig := putAnnotation(t, url, huge, "2")
	tooBig.Body.Close()
	if tooBig.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("size %d", tooBig.StatusCode)
	}
}

func getStep(t *testing.T, url string) contract.StepDocument {
	t.Helper()
	res := sessionReq(t, http.MethodGet, url, "", testOwner)
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(res.Body)
		t.Fatalf("step %d %s", res.StatusCode, b)
	}
	var doc contract.StepDocument
	if err := json.NewDecoder(res.Body).Decode(&doc); err != nil {
		t.Fatal(err)
	}
	return doc
}
