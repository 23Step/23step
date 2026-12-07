package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestStepAccessMatrix(t *testing.T) {
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail:   testOwner,
		Team:         testMember + ",teammate@example.com,squadmate@example.com",
		GoogleClient: "test-client.apps.googleusercontent.com",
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
	tm, err := srv.accounts.CreateTeam(ctx, ownerP, "Engineering")
	if err != nil {
		t.Fatal(err)
	}
	for _, em := range []string{testOwner, "teammate@example.com", "squadmate@example.com"} {
		if err := srv.accounts.AddTeamMember(ctx, ownerP, tm.ID, em); err != nil {
			t.Fatal(err)
		}
	}
	sq, err := srv.accounts.CreateSquad(ctx, ownerP, tm.ID, "Checkout")
	if err != nil {
		t.Fatal(err)
	}
	for _, em := range []string{testOwner, "squadmate@example.com"} {
		if err := srv.accounts.AddSquadMember(ctx, ownerP, sq.ID, em); err != nil {
			t.Fatal(err)
		}
	}

	actors := []struct{ name, email string }{
		{"anon", ""},
		{"outsider", "outsider@nope.test"},
		{"org_member", testMember},
		{"team_member", "teammate@example.com"},
		{"squad_member", "squadmate@example.com"},
		{"owner", testOwner},
	}
	for _, vis := range []string{contract.VisPrivate, contract.VisSquad, contract.VisTeam, contract.VisOrg, contract.VisPublic} {
		id, shareID := seedStep(t, ts)
		if vis != contract.VisPrivate {
			res := sessionReq(t, http.MethodPatch, ts.URL+"/s/"+shareID, `{"visibility":"`+vis+`"}`, testOwner)
			res.Body.Close()
			if res.StatusCode != http.StatusOK {
				t.Fatalf("set %s: %d", vis, res.StatusCode)
			}
		}
		for _, a := range actors {
			read := wantAccess(vis, a.name, false)
			for _, path := range []string{"/s/" + shareID, "/s/" + shareID + ".json", "/s/" + shareID + ".md", "/s/" + shareID + "/frames/1"} {
				res := sessionReq(t, http.MethodGet, ts.URL+path, "", a.email)
				body, _ := io.ReadAll(res.Body)
				res.Body.Close()
				if res.StatusCode != read {
					t.Fatalf("%s %s GET %s: got %d want %d (%s)", vis, a.name, path, res.StatusCode, read, body)
				}
			}
			accept, err := http.NewRequest(http.MethodGet, ts.URL+"/s/"+shareID, nil)
			if err != nil {
				t.Fatal(err)
			}
			accept.Header.Set("Accept", "application/json")
			if a.email != "" {
				accept.AddCookie(stepCookie(a.email))
			}
			negotiated, err := http.DefaultClient.Do(accept)
			if err != nil {
				t.Fatal(err)
			}
			negotiated.Body.Close()
			if negotiated.StatusCode != read {
				t.Fatalf("%s %s accept json: got %d want %d", vis, a.name, negotiated.StatusCode, read)
			}
			write := wantAccess(vis, a.name, true)
			match := "0"
			if write == http.StatusOK {
				doc := getStepAs(t, ts.URL+"/s/"+shareID+".json", a.email)
				if len(doc.Frames) != 1 || doc.Visibility != vis {
					t.Fatalf("doc vis %s frames %d", doc.Visibility, len(doc.Frames))
				}
				match = itoa(doc.Frames[0].Annotations.Version)
			}
			body := `{"seq":1,"comment":"n","strokes":[{"tool":"rect","color":"#ff2a2a","x":0.1,"y":0.1,"w":0.2,"h":0.2}],"notes":[]}`
			put := putAs(t, ts.URL+"/s/"+shareID+"/frames/1/annotations", body, match, a.email)
			put.Body.Close()
			if put.StatusCode != write {
				t.Fatalf("%s %s annotate: got %d want %d", vis, a.name, put.StatusCode, write)
			}
			cmt := sessionReq(t, http.MethodPost, ts.URL+"/s/"+shareID+"/comments", `{"text":"hello"}`, a.email)
			cmt.Body.Close()
			if cmt.StatusCode != write {
				t.Fatalf("%s %s comment: got %d want %d", vis, a.name, cmt.StatusCode, write)
			}
		}
		_ = id
	}
}

func TestVisibilityChangeIsOwnerOnly(t *testing.T) {
	ts := newTestServer(t)
	_, shareID := seedStep(t, ts)
	for _, a := range []struct {
		email string
		want  int
	}{
		{"", http.StatusUnauthorized},
		{"outsider@nope.test", http.StatusForbidden},
		{testMember, http.StatusForbidden},
		{testOwner, http.StatusOK},
	} {
		res := sessionReq(t, http.MethodPatch, ts.URL+"/s/"+shareID, `{"visibility":"public"}`, a.email)
		res.Body.Close()
		if res.StatusCode != a.want {
			t.Fatalf("%s patch: got %d want %d", a.email, res.StatusCode, a.want)
		}
	}
	res := sessionReq(t, http.MethodPatch, ts.URL+"/s/"+shareID, `{"visibility":"nope"}`, testOwner)
	res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad visibility %d", res.StatusCode)
	}
}

func TestAnnotationEditPersists(t *testing.T) {
	ts := newTestServer(t)
	_, shareID := seedStep(t, ts)
	url := ts.URL + "/s/" + shareID + "/frames/1/annotations"
	first := putAs(t, url, `{"seq":1,"strokes":[{"id":"stroke01","tool":"rect","color":"#ff2a2a","x":0.1,"y":0.2,"w":0.3,"h":0.2}],"notes":[{"id":"pinspoof01","author":"evil@nope.test","text":"here","x":0.4,"y":0.5}]}`, "0", testOwner)
	first.Body.Close()
	if first.StatusCode != http.StatusOK {
		t.Fatalf("create %d", first.StatusCode)
	}
	moved := putAs(t, url, `{"seq":1,"strokes":[{"id":"stroke01","tool":"rect","color":"#ff2a2a","x":0.5,"y":0.2,"w":0.4,"h":0.25}],"notes":[{"id":"pinspoof01","author":"evil@nope.test","text":"moved","x":0.6,"y":0.7}]}`, "1", testOwner)
	moved.Body.Close()
	if moved.StatusCode != http.StatusOK {
		t.Fatalf("move %d", moved.StatusCode)
	}
	doc := getStepAs(t, ts.URL+"/s/"+shareID+".json", testOwner)
	stroke := doc.Frames[0].Annotations.Strokes[0]
	pin := doc.Frames[0].Annotations.Notes[0]
	if stroke.X != 0.5 || stroke.W != 0.4 || pin.X != 0.6 || pin.Author != testOwner || pin.Text != "moved" {
		t.Fatalf("edited %+v pin %+v", stroke, pin)
	}
	if !strings.Contains(mustMD(t, ts.URL+"/s/"+shareID+".md"), "0.6000, 0.7000") {
		t.Fatal("markdown missing pin")
	}
	deleted := putAs(t, url, `{"seq":1,"strokes":[],"notes":[{"id":"pinspoof01","text":"moved","x":0.6,"y":0.7}]}`, "2", testOwner)
	deleted.Body.Close()
	if deleted.StatusCode != http.StatusOK {
		t.Fatalf("delete %d", deleted.StatusCode)
	}
	doc = getStepAs(t, ts.URL+"/s/"+shareID+".json", testOwner)
	if len(doc.Frames[0].Annotations.Strokes) != 0 || len(doc.Frames[0].Annotations.Notes) != 1 {
		t.Fatalf("after delete %+v", doc.Frames[0].Annotations)
	}
	cmt := sessionReq(t, http.MethodPost, ts.URL+"/s/"+shareID+"/comments", `{"text":"step note"}`, testOwner)
	var thread struct {
		Comments []contract.Comment `json:"comments"`
	}
	if err := json.NewDecoder(cmt.Body).Decode(&thread); err != nil {
		t.Fatal(err)
	}
	cmt.Body.Close()
	doc = getStepAs(t, ts.URL+"/s/"+shareID+".json", testOwner)
	if len(doc.Comments) != 1 || doc.Comments[0].Author != testOwner || doc.Comments[0].Text != "step note" {
		t.Fatalf("thread %+v", doc.Comments)
	}
	gone := sessionReq(t, http.MethodDelete, ts.URL+"/s/"+shareID+"/comments/"+doc.Comments[0].ID, "", testMember)
	gone.Body.Close()
	if gone.StatusCode != http.StatusForbidden {
		t.Fatalf("member delete %d", gone.StatusCode)
	}
}

func TestKeyCreatedPrivateStepBelongsToTheMinter(t *testing.T) {
	dir := t.TempDir()
	srv, err := New(Config{Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: dir, OwnerEmail: testOwner, Team: testMember})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })
	const creator = "ada@example.com"
	if err := srv.accounts.AddMember(context.Background(), tenant.SeedOrgID, creator, "member"); err != nil {
		t.Fatal(err)
	}
	mint := sessionReq(t, http.MethodPost, ts.URL+"/app/keys", `{"name":"daemon","scopes":["steps:read","steps:write"]}`, creator)
	var created struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(mint.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	mint.Body.Close()
	if mint.StatusCode != http.StatusCreated || created.Token == "" {
		t.Fatalf("mint %d %q", mint.StatusCode, created.Token)
	}
	req, err := http.NewRequest(http.MethodPost, ts.URL+"/runs", strings.NewReader(`{"screen_w":200,"screen_h":100,"scale":1}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+created.Token)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var run contract.CreateRunResponse
	if err := json.NewDecoder(res.Body).Decode(&run); err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("create run %d", res.StatusCode)
	}
	up := postFrame(t, ts, run.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: "2026-01-01T00:00:00Z",
		X: 1, Y: 1, WindowTitle: "Ada", App: "app",
	}, false)
	putPNG(t, up.UploadURL, tinyPNG(t))
	shareReq, err := http.NewRequest(http.MethodPost, ts.URL+"/runs/"+run.RunID+"/share", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	shareReq.Header.Set("Authorization", "Bearer "+created.Token)
	shareReq.Header.Set("Content-Type", "application/json")
	shareRes, err := http.DefaultClient.Do(shareReq)
	if err != nil {
		t.Fatal(err)
	}
	var share contract.ShareResponse
	if err := json.NewDecoder(shareRes.Body).Decode(&share); err != nil {
		t.Fatal(err)
	}
	shareRes.Body.Close()
	if shareRes.StatusCode != http.StatusCreated || share.Owner != creator {
		t.Fatalf("share %d owner %q", shareRes.StatusCode, share.Owner)
	}
	for _, path := range []string{"/s/" + share.ShareID, "/s/" + share.ShareID + ".json", "/s/" + share.ShareID + ".md", "/s/" + share.ShareID + "/frames/1"} {
		ok := sessionReq(t, http.MethodGet, ts.URL+path, "", creator)
		ok.Body.Close()
		if ok.StatusCode != http.StatusOK {
			t.Fatalf("creator %s %d", path, ok.StatusCode)
		}
		member := sessionReq(t, http.MethodGet, ts.URL+path, "", testMember)
		member.Body.Close()
		if member.StatusCode != http.StatusForbidden {
			t.Fatalf("member %s %d", path, member.StatusCode)
		}
		out := sessionReq(t, http.MethodGet, ts.URL+path, "", "outsider@nope.test")
		out.Body.Close()
		if out.StatusCode != http.StatusForbidden {
			t.Fatalf("outsider %s %d", path, out.StatusCode)
		}
		anon := sessionReq(t, http.MethodGet, ts.URL+path, "", "")
		anon.Body.Close()
		if anon.StatusCode != http.StatusUnauthorized {
			t.Fatalf("anon %s %d", path, anon.StatusCode)
		}
	}
}

func TestLegacyShareIsPrivateForConfiguredOwner(t *testing.T) {
	dir := t.TempDir()
	srv, err := New(Config{Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: dir, OwnerEmail: testOwner, Team: testMember})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })
	_, shareID := seedStep(t, ts)
	share, err := srv.store.GetBytes(context.Background(), contract.ShareKey(shareID))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(share, &doc); err != nil {
		t.Fatal(err)
	}
	delete(doc, "visibility")
	delete(doc, "owner_email")
	raw, _ := json.Marshal(doc)
	if err := srv.store.PutBytes(context.Background(), contract.ShareKey(shareID), raw); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.PutBytes(context.Background(), contract.RunShareKey(doc["run_id"].(string)), raw); err != nil {
		t.Fatal(err)
	}
	owner := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shareID+".json", "", testOwner)
	owner.Body.Close()
	if owner.StatusCode != http.StatusOK {
		t.Fatalf("legacy owner %d", owner.StatusCode)
	}
	member := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shareID+".json", "", testMember)
	member.Body.Close()
	if member.StatusCode != http.StatusForbidden {
		t.Fatalf("legacy member %d", member.StatusCode)
	}
	if err := srv.store.PutBytes(context.Background(), contract.TeamConfigKey(), []byte(`{"emails":["file@extra.test"]}`)); err != nil {
		t.Fatal(err)
	}
	srv.teamAt = time.Time{}
	res := sessionReq(t, http.MethodPatch, ts.URL+"/s/"+shareID, `{"visibility":"team"}`, testOwner)
	res.Body.Close()
	extra := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shareID+".json", "", "file@extra.test")
	extra.Body.Close()
	if extra.StatusCode != http.StatusForbidden {
		t.Fatalf("team file no longer grants access, got %d", extra.StatusCode)
	}
	if err := srv.accounts.AddMember(context.Background(), tenant.SeedOrgID, "file@extra.test", "member"); err != nil {
		t.Fatal(err)
	}
	// Org membership alone does not grant team visibility until designated into a team.
	extra = sessionReq(t, http.MethodGet, ts.URL+"/s/"+shareID+".json", "", "file@extra.test")
	extra.Body.Close()
	if extra.StatusCode != http.StatusForbidden {
		t.Fatalf("org-only member on team step %d", extra.StatusCode)
	}
	orgVis := sessionReq(t, http.MethodPatch, ts.URL+"/s/"+shareID, `{"visibility":"org"}`, testOwner)
	orgVis.Body.Close()
	extra = sessionReq(t, http.MethodGet, ts.URL+"/s/"+shareID+".json", "", "file@extra.test")
	extra.Body.Close()
	if extra.StatusCode != http.StatusOK {
		t.Fatalf("org member on org step %d", extra.StatusCode)
	}
}

func TestGoogleSession(t *testing.T) {
	dir := t.TempDir()
	custom, err := New(Config{Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: dir, OwnerEmail: testOwner, GoogleClient: "test-client"})
	if err != nil {
		t.Fatal(err)
	}
	custom.googleVerify = func(ctx context.Context, raw string) (string, error) {
		if raw == "ok" {
			return testOwner, nil
		}
		return "", io.EOF
	}
	local := httptest.NewServer(custom.Handler())
	t.Cleanup(local.Close)
	t.Cleanup(func() { _ = custom.Close() })
	bad := sessionReq(t, http.MethodPost, local.URL+"/auth/google", `{"id_token":"nope"}`, "")
	bad.Body.Close()
	if bad.StatusCode != http.StatusUnauthorized {
		t.Fatalf("bad token %d", bad.StatusCode)
	}
	ok := sessionReq(t, http.MethodPost, local.URL+"/auth/google", `{"id_token":"ok"}`, "")
	if ok.StatusCode != http.StatusOK || ok.Header.Get("Set-Cookie") == "" {
		t.Fatalf("session %d cookie %q", ok.StatusCode, ok.Header.Get("Set-Cookie"))
	}
	ok.Body.Close()
	me, err := http.NewRequest(http.MethodGet, local.URL+"/auth/me", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range ok.Cookies() {
		me.AddCookie(c)
	}
	who, err := http.DefaultClient.Do(me)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(who.Body)
	who.Body.Close()
	if who.StatusCode != http.StatusOK || !strings.Contains(string(body), testOwner) {
		t.Fatalf("me %d %s", who.StatusCode, body)
	}
}

func wantAccess(vis, who string, write bool) int {
	view := false
	switch vis {
	case contract.VisPublic:
		view = true
	case contract.VisOrg:
		view = who == "org_member" || who == "team_member" || who == "squad_member" || who == "owner"
	case contract.VisTeam:
		view = who == "team_member" || who == "squad_member" || who == "owner"
	case contract.VisSquad:
		view = who == "squad_member" || who == "owner"
	default:
		view = who == "owner"
	}
	if !view {
		if who == "anon" {
			return http.StatusUnauthorized
		}
		return http.StatusForbidden
	}
	if write && (who == "anon" || who == "outsider") {
		if who == "anon" {
			return http.StatusUnauthorized
		}
		return http.StatusForbidden
	}
	return http.StatusOK
}

func seedStep(t *testing.T, ts *httptest.Server) (runID, shareID string) {
	t.Helper()
	run := createRun(t, ts, 200, 100, 1)
	up := postFrame(t, ts, run.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: "2026-01-01T00:00:00Z",
		X: 10, Y: 20, WindowTitle: "Alpha", App: "app", URL: "http://127.0.0.1/a",
	}, false)
	putPNG(t, up.UploadURL, tinyPNG(t))
	res := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/share", "{}")
	var share contract.ShareResponse
	if err := json.NewDecoder(res.Body).Decode(&share); err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if share.Visibility != contract.VisPrivate || share.Owner != testOwner {
		t.Fatalf("new share %+v", share)
	}
	return run.RunID, share.ShareID
}

func getStepAs(t *testing.T, url, email string) contract.StepDocument {
	t.Helper()
	res := sessionReq(t, http.MethodGet, url, "", email)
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

func putAs(t *testing.T, url, body, match, email string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPut, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("If-Match", match)
	if email != "" {
		req.AddCookie(stepCookie(email))
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func stepCookie(email string) *http.Cookie {
	sum := sha256.Sum256([]byte("step23-session:" + testToken))
	return &http.Cookie{Name: sessionCookie, Value: signSession(sum[:], email, time.Now().Add(time.Hour))}
}

func mustMD(t *testing.T, url string) string {
	t.Helper()
	res := sessionReq(t, http.MethodGet, url, "", testOwner)
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return string(b)
}

func TestCreateAPIKeyHTMLIncludesCopyButton(t *testing.T) {
	dir := t.TempDir()
	srv, err := New(Config{Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: dir, OwnerEmail: testOwner, Team: testMember})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	req, err := http.NewRequest(http.MethodPost, ts.URL+"/app/keys", strings.NewReader("name=cli&scopes=steps%3Aread"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "text/html")
	req.AddCookie(stepCookie(testOwner))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("status = %d, want %d", res.StatusCode, http.StatusCreated)
	}
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	html := string(body)
	for _, want := range []string{`id="api-key-token"`, `id="copy-key-btn"`, `>Copy key</button>`, `navigator.clipboard.writeText`} {
		if !strings.Contains(html, want) {
			t.Fatalf("expected /app/keys HTML to contain %q", want)
		}
	}
}
