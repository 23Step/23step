package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/pgtest"
)

func TestPublicStepWritesRequireOrgMembership(t *testing.T) {
	dsn := pgtest.RuntimeDSN(t, "step23_pub")
	dir := t.TempDir()
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: dir,
		DatabaseURL: dsn, OwnerEmail: testOwner, Team: testMember,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })
	run := createRun(t, ts, 40, 20, 1)
	up := postFrame(t, ts, run.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: "2026-01-01T00:00:00Z", X: 1, Y: 1, Button: intPtr(1),
	}, false)
	putPNG(t, up.UploadURL, tinyPNG(t))
	shareRes := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/share", "{}")
	var share contract.ShareResponse
	if err := decode(t, shareRes, &share); err != nil {
		t.Fatal(err)
	}
	vis := sessionReq(t, http.MethodPatch, ts.URL+"/s/"+share.ShareID, `{"visibility":"public"}`, testOwner)
	vis.Body.Close()
	if vis.StatusCode != http.StatusOK {
		t.Fatalf("publish %d", vis.StatusCode)
	}
	if _, err := srv.accounts.EnsureUserOrg(context.Background(), "other@example.com"); err != nil {
		t.Fatal(err)
	}
	cmt := sessionReq(t, http.MethodPost, ts.URL+"/s/"+share.ShareID+"/comments", `{"text":"from org B"}`, "other@example.com")
	cmt.Body.Close()
	if cmt.StatusCode != http.StatusForbidden {
		t.Fatalf("outsider comment %d", cmt.StatusCode)
	}
	ann := putAs(t, ts.URL+"/s/"+share.ShareID+"/frames/1/annotations", `{"seq":1,"comment":"ink","strokes":[],"notes":[]}`, "0", "other@example.com")
	ann.Body.Close()
	if ann.StatusCode != http.StatusForbidden {
		t.Fatalf("outsider annotation %d", ann.StatusCode)
	}
	if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(contract.CommentsKey(run.RunID)))); !os.IsNotExist(err) {
		t.Fatalf("outsider comment was stored: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(contract.AnnotationKey(run.RunID, 1)))); !os.IsNotExist(err) {
		t.Fatalf("outsider annotation was stored: %v", err)
	}
	page := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID, "", "other@example.com")
	html := readBody(t, page)
	if page.StatusCode != http.StatusOK || !strings.Contains(html, `"can_write":false`) {
		t.Fatalf("public read for outsider %d", page.StatusCode)
	}
	ok := sessionReq(t, http.MethodPost, ts.URL+"/s/"+share.ShareID+"/comments", `{"text":"from org A"}`, testMember)
	var thread struct {
		Comments []contract.Comment `json:"comments"`
	}
	if err := decode(t, ok, &thread); err != nil || len(thread.Comments) != 1 {
		t.Fatalf("member comment %+v %v", thread, err)
	}
	if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(contract.CommentsKey(run.RunID)))); err != nil {
		t.Fatal(err)
	}
	outsiderVis := sessionReq(t, http.MethodPatch, ts.URL+"/s/"+share.ShareID, `{"visibility":"private"}`, "other@example.com")
	outsiderVis.Body.Close()
	if outsiderVis.StatusCode != http.StatusForbidden {
		t.Fatalf("outsider visibility %d", outsiderVis.StatusCode)
	}
	outsiderDel := sessionReq(t, http.MethodDelete, ts.URL+"/s/"+share.ShareID+"/comments/"+thread.Comments[0].ID, "", "other@example.com")
	outsiderDel.Body.Close()
	if outsiderDel.StatusCode != http.StatusForbidden {
		t.Fatalf("outsider delete %d", outsiderDel.StatusCode)
	}
	still := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID+".json", "", testMember)
	var doc contract.StepDocument
	if err := decode(t, still, &doc); err != nil || doc.Visibility != contract.VisPublic || len(doc.Comments) != 1 || doc.Comments[0].Text != "from org A" {
		t.Fatalf("outsider writes landed %+v %v", doc, err)
	}
	ownerPage := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID, "", testOwner)
	ownerHTML := readBody(t, ownerPage)
	if !strings.Contains(ownerHTML, `"can_write":true`) {
		t.Fatal("member page hid write controls")
	}
}

func readBody(t *testing.T, res *http.Response) string {
	t.Helper()
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
