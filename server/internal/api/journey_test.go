package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestCorrelationBranchesTokenAndForkStop(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	srv, err := New(Config{Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: dir, OwnerEmail: testOwner, Team: testMember})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	first := postJSON(t, ts, http.MethodPost, "/runs", `{"screen_w":80,"screen_h":40,"scale":1,"run_name":"journey","correlation_id":"parent-agent"}`, testToken)
	if first.StatusCode != http.StatusCreated {
		t.Fatalf("create %d %s", first.StatusCode, readBody(t, first))
	}
	var created contract.CreateRunResponse
	if err := json.Unmarshal([]byte(readBody(t, first)), &created); err != nil {
		t.Fatal(err)
	}
	again := postJSON(t, ts, http.MethodPost, "/runs", `{"screen_w":80,"screen_h":40,"scale":1,"run_name":"journey","correlation_id":"parent-agent"}`, testToken)
	againBody := readBody(t, again)
	if again.StatusCode != http.StatusOK || !strings.Contains(againBody, created.RunID) {
		t.Fatalf("reuse %d %s", again.StatusCode, againBody)
	}

	ctx := context.Background()
	memberP, err := srv.accounts.PrincipalForEmail(ctx, testMember)
	if err != nil {
		t.Fatal(err)
	}
	memberKey, _, err := srv.accounts.CreateKey(ctx, memberP, "writer", []string{tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	denied := postJSON(t, ts, http.MethodPost, "/runs", `{"screen_w":80,"screen_h":40,"scale":1,"correlation_id":"parent-agent"}`, memberKey)
	if denied.StatusCode != http.StatusForbidden {
		t.Fatalf("same org other owner %d", denied.StatusCode)
	}
	denied.Body.Close()

	outsider, err := srv.accounts.EnsureUserOrg(ctx, "outsider-journey@example.com")
	if err != nil {
		t.Fatal(err)
	}
	outKey, _, err := srv.accounts.CreateKey(ctx, outsider, "writer", []string{tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	other := postJSON(t, ts, http.MethodPost, "/runs", `{"screen_w":80,"screen_h":40,"scale":1,"correlation_id":"parent-agent"}`, outKey)
	otherBody := readBody(t, other)
	if other.StatusCode != http.StatusCreated || strings.Contains(otherBody, created.RunID) {
		t.Fatalf("cross org create %d %s", other.StatusCode, otherBody)
	}
	injected := postJSON(t, ts, http.MethodPost, "/runs/"+created.RunID+"/frames", `{"seq":1,"trigger":"click","ts":"2026-01-01T00:00:00Z","x":1,"y":1,"window_title":"x","app":"app"}`, outKey)
	if injected.StatusCode != http.StatusNotFound && injected.StatusCode != http.StatusForbidden {
		t.Fatalf("cross org frame %d", injected.StatusCode)
	}
	injected.Body.Close()

	up := postJSON(t, ts, http.MethodPost, "/runs/"+created.RunID+"/frames", `{"seq":1,"trigger":"click","ts":"2026-01-01T00:00:01Z","x":1,"y":1,"window_title":"main","app":"app","branch":"main"}`, testToken)
	var mainUp contract.FrameUpload
	if err := json.Unmarshal([]byte(readBody(t, up)), &mainUp); err != nil || up.StatusCode != http.StatusOK {
		t.Fatalf("main frame %d %v", up.StatusCode, err)
	}
	putPNG(t, mainUp.UploadURL, tinyPNG(t))
	up2 := postJSON(t, ts, http.MethodPost, "/runs/"+created.RunID+"/frames", `{"seq":1,"trigger":"click","ts":"2026-01-01T00:00:02Z","x":2,"y":2,"window_title":"fork","app":"app","branch":"agent-a","parent_branch":"main","fork_kind":"frame","fork_seq":1,"fork_branch":"main"}`, testToken)
	up2Body := readBody(t, up2)
	var forkUp contract.FrameUpload
	if err := json.Unmarshal([]byte(up2Body), &forkUp); err != nil || up2.StatusCode != http.StatusOK {
		t.Fatalf("fork frame %d %s", up2.StatusCode, up2Body)
	}
	putPNG(t, forkUp.UploadURL, tinyPNG(t))

	shareRes := postJSON(t, ts, http.MethodPost, "/runs/"+created.RunID+"/share", `{}`, testToken)
	var share contract.ShareResponse
	if err := json.Unmarshal([]byte(readBody(t, shareRes)), &share); err != nil {
		t.Fatal(err)
	}
	doc := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID+".json", "", testOwner)
	docBody := readBody(t, doc)
	if !strings.Contains(docBody, `"correlation_id":"parent-agent"`) || !strings.Contains(docBody, `"id":"agent-a"`) {
		t.Fatalf("export missing branches %s", docBody)
	}
	md := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID+".md", "", testOwner)
	mdBody := readBody(t, md)
	if !strings.Contains(mdBody, "correlation: parent-agent") || !strings.Contains(mdBody, "branch: agent-a") {
		t.Fatal("markdown missing journey")
	}

	tokRes := sessionReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/upload-token", `{"ttl_seconds":60}`, testOwner)
	var minted struct {
		Token string `json:"token"`
	}
	raw := readBody(t, tokRes)
	if tokRes.StatusCode != http.StatusCreated || json.Unmarshal([]byte(raw), &minted) != nil || !strings.HasPrefix(minted.Token, "up_") {
		t.Fatalf("token status %d", tokRes.StatusCode)
	}
	cmd := postJSON(t, ts, http.MethodPost, "/runs/"+created.RunID+"/commands", `{"command":"go test","branch":"agent-a","parent_branch":"main","fork_kind":"frame","fork_seq":1,"fork_branch":"main"}`, minted.Token)
	if cmd.StatusCode != http.StatusCreated {
		t.Fatalf("token command %d", cmd.StatusCode)
	}
	cmd.Body.Close()
	var otherRun contract.CreateRunResponse
	_ = json.Unmarshal([]byte(otherBody), &otherRun)
	miss := postJSON(t, ts, http.MethodPost, "/runs/"+otherRun.RunID+"/frames", `{"seq":1,"trigger":"timer","ts":"2026-01-01T00:00:03Z","x":1,"y":1,"window_title":"no","app":"app"}`, minted.Token)
	if miss.StatusCode != http.StatusNotFound {
		t.Fatalf("token other run %d", miss.StatusCode)
	}
	miss.Body.Close()
	read := postJSON(t, ts, http.MethodGet, "/runs/"+created.RunID, "", minted.Token)
	if read.StatusCode != http.StatusForbidden {
		t.Fatalf("token read %d", read.StatusCode)
	}
	read.Body.Close()
	del := postJSON(t, ts, http.MethodDelete, "/runs/"+created.RunID, "", minted.Token)
	if del.StatusCode != http.StatusForbidden {
		t.Fatalf("token delete %d", del.StatusCode)
	}
	del.Body.Close()

	short := sessionReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/upload-token", `{"ttl_seconds":1}`, testOwner)
	var brief struct {
		Token string `json:"token"`
	}
	if json.Unmarshal([]byte(readBody(t, short)), &brief) != nil || !strings.HasPrefix(brief.Token, "up_") {
		t.Fatal("short token")
	}
	time.Sleep(1100 * time.Millisecond)
	expired := postJSON(t, ts, http.MethodPost, "/runs/"+created.RunID+"/commands", `{"command":"late"}`, brief.Token)
	if expired.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expired %d", expired.StatusCode)
	}
	expired.Body.Close()

	assertForkStop(t, ts, share.ShareID)
}

func postJSON(t *testing.T, ts *httptest.Server, method, path, body, key string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func assertForkStop(t *testing.T, ts *httptest.Server, shareID string) {
	t.Helper()
	_, ws, _ := launchChrome(t)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + shareID})
	time.Sleep(400 * time.Millisecond)
	waitJS(t, ws, `!!window.__step && document.getElementById("play") && document.getElementById("play").disabled === false`)
	evalJS(t, ws, `window.__step.show(0)`)
	waitJS(t, ws, `window.__step.index === 0 && document.getElementById("play").disabled === false && document.getElementById("play").textContent === "Play"`)
	evalJS(t, ws, `window.__step.play()`)
	waitJS(t, ws, `!!document.querySelector("#journey text.lane-label") && !!document.querySelector("#journey .edge") && !!document.querySelector("#journey .node.now")`)
	waitJS(t, ws, `!!document.querySelector("#forks button.lane-card .name") && !!document.querySelector("#forks button.lane-card .count") && !!document.querySelector("#forks button.lane-card img")`)
	evalJS(t, ws, `document.querySelector("#forks button").click()`)
	waitJS(t, ws, `location.search.indexOf("agent-a") >= 0`)
}
