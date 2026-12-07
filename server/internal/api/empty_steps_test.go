package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/23Step/23step/cli/pkg/contract"
)

func TestEmptyFinalizedRunsAndLocalTimes(t *testing.T) {
	dir := t.TempDir()
	srv, err := New(Config{Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: dir, OwnerEmail: testOwner})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	empty := createNamedRun(t, ts, "empty-finalized")
	live := createNamedRun(t, ts, "empty-live")
	kept := createNamedRun(t, ts, "kept-finalized")
	postFrame(t, ts, kept.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: "2026-01-01T00:00:00Z", X: 1, Y: 1, WindowTitle: "A", App: "app",
	}, false)
	finalizeRun(t, ts, empty.RunID)
	finalizeRun(t, ts, kept.RunID)

	page := sessionReq(t, http.MethodGet, ts.URL+"/app/steps", "", testOwner)
	body := readBody(t, page)
	if page.StatusCode != http.StatusOK {
		t.Fatalf("list %d %s", page.StatusCode, body)
	}
	if strings.Contains(body, "empty-finalized") || !strings.Contains(body, "empty-live") || !strings.Contains(body, "kept-finalized") {
		t.Fatalf("default list hid a live or framed run, or showed an empty finalized run:\n%s", body)
	}
	liveCard := listCard(t, body, "empty-live")
	if !strings.Contains(liveCard, `class="sheet-card sheet-empty"`) || !strings.Contains(liveCard, ">No screenshots</a>") || strings.Contains(liveCard, "<img") {
		t.Fatalf("zero-frame card:\n%s", liveCard)
	}
	if strings.Contains(body, "No frames yet") || strings.Contains(body, "screenshots show up here") {
		t.Fatal("the list used the step page's empty copy")
	}
	if !strings.Contains(body, `class="localtime"`) || !strings.Contains(body, " UTC</time>") || !strings.Contains(body, stepsPreviewScript) || !strings.Contains(assetText(t, "runs.js"), "toLocaleString") {
		t.Fatal("list time is not an ISO instant with a UTC fallback and a local formatter")
	}
	if strings.Contains(body, "Show empty runs") || strings.Contains(body, "Hide empty runs") || strings.Contains(body, "Screenshots only") {
		t.Fatalf("expected confusing empty-runs / screenshots-only toggles to be removed:\n%s", body)
	}
	shown := sessionReq(t, http.MethodGet, ts.URL+"/app/steps?empty=1", "", testOwner)
	shownBody := readBody(t, shown)
	if !strings.Contains(shownBody, "empty-finalized") || !strings.Contains(shownBody, "0 frames") || strings.Contains(shownBody, "Hide empty runs") {
		t.Fatalf("empty=1 did not reveal the empty run cleanly:\n%s", shownBody)
	}
	finalCard := listCard(t, shownBody, "empty-finalized")
	if !strings.Contains(finalCard, ">No screenshots</a>") || strings.Contains(finalCard, "<img") {
		t.Fatalf("finalized zero-frame card:\n%s", finalCard)
	}

	view := authed(t, ts, http.MethodGet, "/runs/"+kept.RunID+"/view", "")
	viewBody := readBody(t, view)
	if view.StatusCode != http.StatusOK || !strings.Contains(viewBody, `datetime="2026-01-01T00:00:00Z"`) || !strings.Contains(viewBody, stepsPreviewScript) || !strings.Contains(assetText(t, "runs.js"), "toLocaleString") {
		t.Fatalf("viewer time %d %s", view.StatusCode, viewBody)
	}
	_ = live
}

func listCard(t *testing.T, body, label string) string {
	t.Helper()
	needle := ">" + label + "</a>"
	at := strings.Index(body, needle)
	if at < 0 {
		t.Fatalf("missing %s", label)
	}
	start := strings.LastIndex(body[:at], "<li")
	end := strings.Index(body[at:], "</li>")
	if start < 0 || end < 0 {
		t.Fatalf("card bounds for %s", label)
	}
	return body[start : at+end]
}

func createNamedRun(t *testing.T, ts *httptest.Server, name string) contract.CreateRunResponse {
	t.Helper()
	res := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":20,"screen_h":20,"scale":1,"run_name":"`+name+`"}`)
	defer res.Body.Close()
	if res.StatusCode != http.StatusCreated {
		b, _ := io.ReadAll(res.Body)
		t.Fatalf("create %s %d %s", name, res.StatusCode, b)
	}
	var out contract.CreateRunResponse
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

func finalizeRun(t *testing.T, ts *httptest.Server, id string) {
	t.Helper()
	res := authed(t, ts, http.MethodPost, "/runs/"+id+"/finalize", "")
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(res.Body)
		t.Fatalf("finalize %d %s", res.StatusCode, b)
	}
}
