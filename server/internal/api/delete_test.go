package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestDeleteRunAuthArtifactsAndConfirm(t *testing.T) {
	dir := t.TempDir()
	srv, err := New(Config{Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: dir, OwnerEmail: testOwner, Team: testMember, ServeMCP: "1"})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })
	ctx := context.Background()

	run, share := seedDeletable(t, ts, srv)
	pngPath := filepath.Join(dir, "runs", run.RunID, "frames", "000001.png")
	sharePath := filepath.Join(dir, "shares", share.ShareID+".json")
	previewPath := filepath.Join(dir, "runs", run.RunID, "preview")
	for _, p := range []string{pngPath, sharePath, previewPath} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("missing %s: %v", p, err)
		}
	}

	list := sessionReq(t, http.MethodGet, ts.URL+"/app/steps", "", testOwner)
	listHTML := readBody(t, list)
	if !strings.Contains(listHTML, ">Delete<") || !strings.Contains(listHTML, `aria-label="Select harness"`) || !strings.Contains(listHTML, `id="bulk-delete"`) {
		t.Fatalf("list missing delete controls")
	}

	anon := sessionReq(t, http.MethodDelete, ts.URL+"/runs/"+run.RunID, "", "")
	anon.Body.Close()
	if anon.StatusCode != http.StatusUnauthorized {
		t.Fatalf("signed out %d", anon.StatusCode)
	}
	member := sessionReq(t, http.MethodDelete, ts.URL+"/runs/"+run.RunID, "", testMember)
	member.Body.Close()
	if member.StatusCode != http.StatusForbidden {
		t.Fatalf("member %d", member.StatusCode)
	}
	if _, err := srv.accounts.EnsureUserOrg(ctx, "outsider-delete@example.com"); err != nil {
		t.Fatal(err)
	}
	out := sessionReq(t, http.MethodDelete, ts.URL+"/runs/"+run.RunID, "", "outsider-delete@example.com")
	out.Body.Close()
	if out.StatusCode != http.StatusNotFound {
		t.Fatalf("outsider %d", out.StatusCode)
	}
	ownerP, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	readKey, _, err := srv.accounts.CreateKey(ctx, ownerP, "read", []string{tenant.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	ro := bearerReq(t, http.MethodDelete, ts.URL+"/runs/"+run.RunID, readKey)
	ro.Body.Close()
	if ro.StatusCode != http.StatusForbidden {
		t.Fatalf("read-only key %d", ro.StatusCode)
	}
	sessionOwned := "11111111-1111-4111-8111-111111111111"
	if err := srv.accounts.InsertRun(ctx, ownerP, tenant.RunMeta{
		ID: sessionOwned, OwnerEmail: testOwner, Name: "session", Visibility: "private", CreatedAt: "2026-01-02T00:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	legacy := authed(t, ts, http.MethodDelete, "/runs/"+sessionOwned, "")
	legacy.Body.Close()
	if legacy.StatusCode != http.StatusForbidden {
		t.Fatalf("legacy key on someone else's run %d", legacy.StatusCode)
	}
	ownedByKey := createRun(t, ts, 40, 20, 1)
	keyDelete := authed(t, ts, http.MethodDelete, "/runs/"+ownedByKey.RunID, "")
	keyDelete.Body.Close()
	if keyDelete.StatusCode != http.StatusNoContent {
		t.Fatalf("legacy key delete its own run %d", keyDelete.StatusCode)
	}
	keyActor, _, _, err := srv.accounts.LastAudit(ctx, ownerP.OrgID, "delete_step", ownedByKey.RunID)
	if err != nil || !strings.HasPrefix(keyActor, "key:") {
		t.Fatalf("key delete audit %q %v", keyActor, err)
	}
	memberP, err := srv.accounts.PrincipalForEmail(ctx, testMember)
	if err != nil {
		t.Fatal(err)
	}
	memberKey, _, err := srv.accounts.CreateKey(ctx, memberP, "write", []string{tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	otherWrite := bearerReq(t, http.MethodDelete, ts.URL+"/runs/"+run.RunID, memberKey)
	otherWrite.Body.Close()
	if otherWrite.StatusCode != http.StatusForbidden {
		t.Fatalf("member key %d", otherWrite.StatusCode)
	}

	ask := formReq(t, ts.URL+"/app/steps/delete", url.Values{"id": {run.RunID}}, testOwner)
	askHTML := readBody(t, ask)
	if ask.StatusCode != http.StatusOK || !strings.Contains(askHTML, "Delete this run?") || !strings.Contains(askHTML, "harness") || strings.Contains(withoutPageScripts(askHTML), "<script") {
		t.Fatalf("confirm %d", ask.StatusCode)
	}
	if _, err := os.Stat(sharePath); err != nil {
		t.Fatal("confirm deleted the share")
	}

	gone := sessionReq(t, http.MethodDelete, ts.URL+"/runs/"+run.RunID, "", testOwner)
	gone.Body.Close()
	if gone.StatusCode != http.StatusNoContent {
		t.Fatalf("owner delete %d", gone.StatusCode)
	}
	for _, p := range []string{pngPath, sharePath, previewPath} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("artifact %s err=%v", p, err)
		}
	}
	for _, suffix := range []string{"", ".json", ".md"} {
		res := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID+suffix, "", "")
		res.Body.Close()
		if res.StatusCode != http.StatusNotFound {
			t.Fatalf("share %s %d", suffix, res.StatusCode)
		}
	}
	after := sessionReq(t, http.MethodGet, ts.URL+"/app/steps", "", testOwner)
	afterHTML := readBody(t, after)
	if strings.Contains(afterHTML, run.RunID) {
		t.Fatal("deleted run still listed")
	}
	cmds, err := srv.accounts.ListCommands(ctx, ownerP.OrgID, run.RunID)
	if err != nil || len(cmds) != 0 {
		t.Fatalf("commands %+v %v", cmds, err)
	}
	who, at, n, err := srv.accounts.LastAudit(ctx, ownerP.OrgID, "delete_step", run.RunID)
	if err != nil || who != testOwner || at == "" || n != 0 {
		t.Fatalf("audit %s %s %d %v", who, at, n, err)
	}
	pending, err := srv.accounts.PendingCleanup(ctx, ownerP.OrgID)
	if err != nil || pending != 0 {
		t.Fatalf("pending cleanup %d %v", pending, err)
	}

	rawTools := mcpRaw(t, ts.URL, readKey, "tools/list", nil)
	if strings.Contains(rawTools, `"name":"delete`) {
		t.Fatal("mcp exposed a delete tool")
	}

	other, otherLink := seedDeletable(t, ts, srv)
	srv.store = failTree{store: srv.store}
	failed := sessionReq(t, http.MethodDelete, ts.URL+"/runs/"+other.RunID, "", testOwner)
	failed.Body.Close()
	if failed.StatusCode != http.StatusNoContent {
		t.Fatalf("delete during storage failure %d", failed.StatusCode)
	}
	if _, err := os.Stat(filepath.Join(dir, "runs", other.RunID, "frames", "000001.png")); err != nil {
		t.Fatal("storage failure removed the frame")
	}
	shareRes := sessionReq(t, http.MethodGet, ts.URL+"/s/"+otherLink.ShareID, "", "")
	shareRes.Body.Close()
	if shareRes.StatusCode != http.StatusNotFound {
		t.Fatalf("share stayed live %d", shareRes.StatusCode)
	}
	left, err := srv.accounts.PendingCleanup(ctx, ownerP.OrgID)
	if err != nil || left != 1 {
		t.Fatalf("cleanup not marked %d %v", left, err)
	}
	srv.store = srv.store.(failTree).store
	srv.sweepGC(ctx, ownerP.OrgID)
	if _, err := os.Stat(filepath.Join(dir, "runs", other.RunID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("sweep left the run dir %v", err)
	}
	left, err = srv.accounts.PendingCleanup(ctx, ownerP.OrgID)
	if err != nil || left != 0 {
		t.Fatalf("sweep pending %d %v", left, err)
	}
}

func seedDeletable(t *testing.T, ts *httptest.Server, srv *Server) (contract.CreateRunResponse, contract.ShareResponse) {
	t.Helper()
	run := createRun(t, ts, 80, 40, 1)
	up := postFrame(t, ts, run.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: "2026-01-01T00:00:00Z", X: 2, Y: 2, WindowTitle: "A", App: "app",
	}, false)
	putPNG(t, up.UploadURL, tinyPNG(t))
	caller, err := srv.accounts.ResolveKey(context.Background(), testToken)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.accounts.RecordCommand(context.Background(), caller, tenant.CommandInput{
		RunID: run.RunID, Command: "secret-command-text", StartedAt: "2026-01-01T00:00:02Z",
	}); err != nil {
		t.Fatal(err)
	}
	shareRes := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/share", "{}")
	var share contract.ShareResponse
	if err := json.NewDecoder(shareRes.Body).Decode(&share); err != nil {
		t.Fatal(err)
	}
	shareRes.Body.Close()
	cmt := sessionReq(t, http.MethodPost, ts.URL+"/s/"+share.ShareID+"/comments", `{"text":"a note"}`, testOwner)
	cmt.Body.Close()
	if cmt.StatusCode != http.StatusOK {
		t.Fatalf("comment %d", cmt.StatusCode)
	}
	prev := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID+"/preview", "", testOwner)
	prev.Body.Close()
	if prev.StatusCode != http.StatusOK {
		t.Fatalf("preview %d", prev.StatusCode)
	}
	return run, share
}

func bearerReq(t *testing.T, method, url, key string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func formReq(t *testing.T, raw string, vals url.Values, email string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, raw, strings.NewReader(vals.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	sum := sha256.Sum256([]byte("step23-session:" + testToken))
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: signSession(sum[:], email, time.Now().Add(time.Hour))})
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

type failTree struct{ store }

func (failTree) DeleteTree(context.Context, string, string) error {
	return errors.New("storage down")
}

func seedDeletableSession(t *testing.T, ts *httptest.Server, srv *Server, sessionID, convID, title string) (contract.CreateRunResponse, contract.ShareResponse, contract.CreateRunResponse, contract.ShareResponse) {
	t.Helper()
	fgRes := authed(t, ts, http.MethodPost, "/runs", `{
		"screen_w": 80, "screen_h": 40, "scale": 1,
		"session_id": "`+sessionID+`",
		"conversation_id": "`+convID+`",
		"session_title": "`+title+`",
		"prompt": "Foreground prompt for `+title+`"
	}`)
	var fg contract.CreateRunResponse
	if err := decodeJSON(t, fgRes, &fg); err != nil {
		t.Fatal(err)
	}
	up1 := postFrame(t, ts, fg.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: "2026-01-01T00:00:00Z", X: 2, Y: 2, WindowTitle: "Main", App: "app",
	}, false)
	putPNG(t, up1.UploadURL, tinyPNG(t))
	authed(t, ts, http.MethodPost, "/runs/"+fg.RunID+"/commands", `{"command":"echo fg","exit_code":0,"duration_ms":50}`).Body.Close()
	authed(t, ts, http.MethodPost, "/runs/"+fg.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()
	fgShareRes := authed(t, ts, http.MethodPost, "/runs/"+fg.RunID+"/share", `{"visibility":"org","discoverability":"org"}`)
	var fgShare contract.ShareResponse
	if err := decodeJSON(t, fgShareRes, &fgShare); err != nil {
		t.Fatal(err)
	}
	prev1 := sessionReq(t, http.MethodGet, ts.URL+"/s/"+fgShare.ShareID+"/preview", "", testOwner)
	prev1.Body.Close()

	subRes := authed(t, ts, http.MethodPost, "/runs", `{
		"screen_w": 80, "screen_h": 40, "scale": 1,
		"session_id": "`+sessionID+`-sub",
		"conversation_id": "`+convID+`-sub",
		"session_title": "`+title+`",
		"agent_name": "browser",
		"agent_role": "QA Subagent",
		"is_background": true,
		"background_kind": "subagent",
		"previous_step": "`+fg.RunID+`",
		"prompt": "Subagent verification for `+title+`"
	}`)
	var sub contract.CreateRunResponse
	if err := decodeJSON(t, subRes, &sub); err != nil {
		t.Fatal(err)
	}
	up2 := postFrame(t, ts, sub.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: "2026-01-01T00:00:05Z", X: 4, Y: 4, WindowTitle: "Sub", App: "chrome",
	}, false)
	putPNG(t, up2.UploadURL, tinyPNG(t))
	authed(t, ts, http.MethodPost, "/runs/"+sub.RunID+"/commands", `{"command":"echo sub","exit_code":0,"duration_ms":30}`).Body.Close()
	authed(t, ts, http.MethodPost, "/runs/"+sub.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()
	subShareRes := authed(t, ts, http.MethodPost, "/runs/"+sub.RunID+"/share", `{"visibility":"org","discoverability":"org"}`)
	var subShare contract.ShareResponse
	if err := decodeJSON(t, subShareRes, &subShare); err != nil {
		t.Fatal(err)
	}
	prev2 := sessionReq(t, http.MethodGet, ts.URL+"/s/"+subShare.ShareID+"/preview", "", testOwner)
	prev2.Body.Close()
	return fg, fgShare, sub, subShare
}

func TestDeleteSessionAuthArtifactsConfirmAndBrowserUI(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: dir,
		OwnerEmail: testOwner, Team: testMember, ServeMCP: "1",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })
	ctx := context.Background()

	ownerP, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}

	fg1, fgShare1, sub1, subShare1 := seedDeletableSession(t, ts, srv, "sess-del-api", "conv-del-api", "API Delete Session")
	fg2, fgShare2, sub2, subShare2 := seedDeletableSession(t, ts, srv, "sess-del-detail", "conv-del-detail", "Detail Delete Session")
	_, _, _, _ = seedDeletableSession(t, ts, srv, "sess-del-bulk-a", "conv-del-bulk-a", "Bulk Session Alpha")
	_, _, _, _ = seedDeletableSession(t, ts, srv, "sess-del-bulk-b", "conv-del-bulk-b", "Bulk Session Beta")

	// 1. Verify /app/sessions and /app/sessions/{id} render delete controls for owner, and hide them for non-owner org member.
	sessListOwner := sessionReq(t, http.MethodGet, ts.URL+"/app/sessions", "", testOwner)
	sessListOwnerHTML := readBody(t, sessListOwner)
	if !strings.Contains(sessListOwnerHTML, `action="/app/sessions/delete"`) || !strings.Contains(sessListOwnerHTML, `id="bulk-delete"`) || !strings.Contains(sessListOwnerHTML, `aria-label="Select API Delete Session"`) {
		t.Fatalf("owner /app/sessions missing session delete controls")
	}
	sessListMember := sessionReq(t, http.MethodGet, ts.URL+"/app/sessions?view=org", "", testMember)
	sessListMemberHTML := readBody(t, sessListMember)
	if strings.Contains(sessListMemberHTML, `action="/app/sessions/delete"`) || strings.Contains(sessListMemberHTML, `id="bulk-delete"`) {
		t.Fatalf("non-owner /app/sessions?view=org leaked session delete controls")
	}

	detailOwner := sessionReq(t, http.MethodGet, ts.URL+"/app/sessions/sess-del-detail", "", testOwner)
	detailOwnerHTML := readBody(t, detailOwner)
	if !strings.Contains(detailOwnerHTML, `>Delete session<`) || !strings.Contains(detailOwnerHTML, `action="/app/runs/delete"`) {
		t.Fatalf("owner /app/sessions/{id} missing Delete session or per-run Delete controls")
	}
	detailMember := sessionReq(t, http.MethodGet, ts.URL+"/app/sessions/sess-del-detail", "", testMember)
	detailMemberHTML := readBody(t, detailMember)
	if strings.Contains(detailMemberHTML, `>Delete session<`) || strings.Contains(detailMemberHTML, `action="/app/runs/delete"`) {
		t.Fatalf("non-owner /app/sessions/{id} leaked delete controls")
	}

	// 2. Auth checks on DELETE /sessions/{id}, DELETE /app/sessions/{id}, and POST /app/sessions/delete.
	for _, endpoint := range []string{"/sessions/sess-del-api", "/app/sessions/sess-del-api"} {
		anon := sessionReq(t, http.MethodDelete, ts.URL+endpoint, "", "")
		anon.Body.Close()
		if anon.StatusCode != http.StatusUnauthorized {
			t.Fatalf("anon DELETE %s = %d, want 401", endpoint, anon.StatusCode)
		}
		mem := sessionReq(t, http.MethodDelete, ts.URL+endpoint, "", testMember)
		mem.Body.Close()
		if mem.StatusCode != http.StatusForbidden {
			t.Fatalf("member DELETE %s = %d, want 403", endpoint, mem.StatusCode)
		}
		if _, err := srv.accounts.EnsureUserOrg(ctx, "outsider-sess-del@example.com"); err != nil {
			t.Fatal(err)
		}
		out := sessionReq(t, http.MethodDelete, ts.URL+endpoint, "", "outsider-sess-del@example.com")
		out.Body.Close()
		if out.StatusCode != http.StatusNotFound {
			t.Fatalf("outsider DELETE %s = %d, want 404", endpoint, out.StatusCode)
		}
	}

	readKey, _, err := srv.accounts.CreateKey(ctx, ownerP, "read-sess", []string{tenant.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	ro := bearerReq(t, http.MethodDelete, ts.URL+"/sessions/sess-del-api", readKey)
	ro.Body.Close()
	if ro.StatusCode != http.StatusForbidden {
		t.Fatalf("read-only key DELETE /sessions/{id} = %d, want 403", ro.StatusCode)
	}
	anonForm := sessionReq(t, http.MethodPost, ts.URL+"/app/sessions/delete", "id=sess-del-api&confirm=yes", "")
	anonFormHTML := readBody(t, anonForm)
	if anonForm.StatusCode != http.StatusUnauthorized || !strings.Contains(anonFormHTML, "Sign in to delete a session") {
		t.Fatalf("anon POST /app/sessions/delete = %d", anonForm.StatusCode)
	}
	memForm := formReq(t, ts.URL+"/app/sessions/delete", url.Values{"id": {"sess-del-api"}, "confirm": {"yes"}}, testMember)
	memForm.Body.Close()
	if memForm.StatusCode != http.StatusForbidden {
		t.Fatalf("member POST /app/sessions/delete = %d, want 403", memForm.StatusCode)
	}

	// 3. Confirmation dialog (confirm != "yes") displays session title + total run count (fg + subagent = 2 runs), CSP-safe without inline <script>, and preserves data.
	ask := formReq(t, ts.URL+"/app/sessions/delete", url.Values{"id": {"sess-del-api"}}, testOwner)
	askHTML := readBody(t, ask)
	if ask.StatusCode != http.StatusOK || !strings.Contains(askHTML, "Delete this session?") || !strings.Contains(askHTML, "API Delete Session") || !strings.Contains(askHTML, "2 runs") || strings.Contains(withoutPageScripts(askHTML), "<script") {
		t.Fatalf("confirm dialog unexpected status=%d\n%s", ask.StatusCode, askHTML)
	}
	if _, err := os.Stat(filepath.Join(dir, "shares", fgShare1.ShareID+".json")); err != nil {
		t.Fatal("confirmation step prematurely deleted share")
	}

	// 4. DELETE /sessions/{id} deletes foreground run + linked subagent run, their frames, shares, previews, commands, and audit logs.
	delAPI := sessionReq(t, http.MethodDelete, ts.URL+"/sessions/sess-del-api", "", testOwner)
	delAPI.Body.Close()
	if delAPI.StatusCode != http.StatusNoContent {
		t.Fatalf("owner DELETE /sessions/sess-del-api = %d, want 204", delAPI.StatusCode)
	}
	for _, rid := range []string{fg1.RunID, sub1.RunID} {
		if _, err := os.Stat(filepath.Join(dir, "runs", rid)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("run dir %s still exists: %v", rid, err)
		}
		who, _, _, err := srv.accounts.LastAudit(ctx, ownerP.OrgID, "delete_step", rid)
		if err != nil || who != testOwner {
			t.Fatalf("missing delete audit for %s: who=%q err=%v", rid, who, err)
		}
	}
	for _, sh := range []string{fgShare1.ShareID, subShare1.ShareID} {
		res := sessionReq(t, http.MethodGet, ts.URL+"/s/"+sh, "", testOwner)
		res.Body.Close()
		if res.StatusCode != http.StatusNotFound {
			t.Fatalf("share %s still accessible: %d", sh, res.StatusCode)
		}
	}
	goneDetail := sessionReq(t, http.MethodGet, ts.URL+"/app/sessions/sess-del-api", "", testOwner)
	goneDetail.Body.Close()
	if goneDetail.StatusCode != http.StatusNotFound {
		t.Fatalf("deleted session detail status = %d, want 404", goneDetail.StatusCode)
	}

	// 5. Confirming POST /app/sessions/delete from session detail page (/app/sessions/sess-del-detail) deletes all runs and redirects to /app/sessions (not a 404 detail URL!).
	noRedirectClient := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	postFormNoRedirect := func(target string, vals url.Values) *http.Response {
		req, err := http.NewRequest(http.MethodPost, target, strings.NewReader(vals.Encode()))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(stepCookie(testOwner))
		res, err := noRedirectClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	confirmDetail := postFormNoRedirect(ts.URL+"/app/sessions/delete", url.Values{
		"id":        {"sess-del-detail"},
		"return_to": {"/app/sessions/sess-del-detail"},
		"confirm":   {"yes"},
	})
	confirmDetail.Body.Close()
	if confirmDetail.StatusCode != http.StatusSeeOther || confirmDetail.Header.Get("Location") != "/app/sessions" {
		t.Fatalf("expected 303 redirect to /app/sessions after deleting session from detail page, got %d Location=%q", confirmDetail.StatusCode, confirmDetail.Header.Get("Location"))
	}
	for _, sh := range []string{fgShare2.ShareID, subShare2.ShareID} {
		res := sessionReq(t, http.MethodGet, ts.URL+"/s/"+sh, "", testOwner)
		res.Body.Close()
		if res.StatusCode != http.StatusNotFound {
			t.Fatalf("detail-deleted share %s status=%d", sh, res.StatusCode)
		}
	}
	_ = fg2
	_ = sub2

	// 6. Verify interactive UI in headless Chrome (with loopback CDP exposed so 23step captures live frames).
	if !chromeOptional() {
		requireChrome(t)
		chromeArgs := []string{"--window-size=1360,900", "--force-device-scale-factor=1", "--remote-debugging-address=127.0.0.1"}
		if ln, err := net.Listen("tcp", "127.0.0.1:9222"); err == nil {
			_ = ln.Close()
			chromeArgs = append(chromeArgs, "--remote-debugging-port=9222")
		}
		port, ws, logBuf := launchChrome(t, chromeArgs...)
		cdpCall(t, ws, "Network.setCookie", map[string]any{
			"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
		})
		cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/sessions"})
		time.Sleep(300 * time.Millisecond)
		ws = waitPage(t, port, logBuf)
		waitJS(t, ws, `document.querySelectorAll("li.session-card").length === 2 && !!document.getElementById("bulk-delete")`)

		// Click "Select all" -> bulk bar activates with "2 sessions selected" and both session cards highlight with .is-selected!
		evalJS(t, ws, `document.getElementById("bulk-toggle-all").click()`)
		waitJS(t, ws, `document.getElementById("bulk-delete").getAttribute("data-selected") === "true" && document.querySelector("[data-bulk-status]").textContent === "2 sessions selected" && document.querySelectorAll("li.session-card.is-selected").length === 2`)
		time.Sleep(900 * time.Millisecond)

		// Submit bulk delete -> opens confirmation modal ("Delete these sessions?", "4 runs")!
		evalJS(t, ws, `document.querySelector("#bulk-delete button.bulk-btn").click()`)
		time.Sleep(350 * time.Millisecond)
		ws = waitPage(t, port, logBuf)
		waitJS(t, ws, `!!document.querySelector("dialog.confirm") && document.querySelector("dialog.confirm h1").textContent === "Delete these sessions?"`)
		time.Sleep(900 * time.Millisecond)

		// Confirm delete -> redirects back to /app/sessions showing empty state ("No sessions yet")!
		evalJS(t, ws, `document.querySelector("form#confirm-delete button.btn-confirm-del").click()`)
		time.Sleep(350 * time.Millisecond)
		ws = waitPage(t, port, logBuf)
		waitJS(t, ws, `location.pathname === "/app/sessions" && document.querySelectorAll("li.session-card").length === 0 && document.body.textContent.indexOf("No sessions yet") >= 0`)
		time.Sleep(1000 * time.Millisecond)
	}
}
