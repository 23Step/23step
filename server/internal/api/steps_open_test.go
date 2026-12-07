package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestPreviewCaptionOmitsTheTitle(t *testing.T) {
	run := tenant.RunMeta{WindowTitle: "Inbox", App: "Chrome", Prompt: "do the thing", Name: "Inbox · Chrome"}
	if previewCaption(run, "  inbox · chrome ") != "" {
		t.Fatal("caption repeated the title")
	}
	if previewCaption(run, "do the thing") != "Inbox · Chrome" {
		t.Fatal("caption should be the window and app, not the prompt")
	}
	if previewCaption(tenant.RunMeta{Prompt: "only a prompt", Name: "only a prompt"}, "only a prompt") != "" {
		t.Fatal("empty screen text still produced a caption")
	}
}

func TestStepsListLinksEveryRunAndShowsThePromptOnce(t *testing.T) {
	ts := newStoppedServer(t, Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner,
	})
	res := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1920,"screen_h":1200,"scale":1,"prompt":"smoke: CDP capture after #38"}`)
	var created contract.CreateRunResponse
	if err := decodeJSON(t, res, &created); err != nil {
		t.Fatal(err)
	}
	up := postFrame(t, ts, created.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: "2026-11-01T00:00:00Z",
		X: 44, Y: -696, WindowTitle: "Inbox", App: "Chrome",
	}, false)
	putPNG(t, up.UploadURL, tinyPNG(t))

	page := sessionReq(t, http.MethodGet, ts.URL+"/app/steps", "", testOwner)
	body := readBody(t, page)
	if page.StatusCode != http.StatusOK {
		t.Fatalf("steps %d %s", page.StatusCode, body)
	}
	if strings.Count(body, ">smoke: CDP capture after #38</a>") != 1 {
		t.Fatalf("prompt title count %d", strings.Count(body, ">smoke: CDP capture after #38</a>"))
	}
	if !strings.Contains(body, `class="shot-caption">Inbox · Chrome</p>`) {
		t.Fatal("caption missing")
	}
	if !strings.Contains(body, `href="/s/`) || !strings.Contains(body, `class="sheet-card preview-card`) || !strings.Contains(body, `/thumb/1`) || !strings.Contains(body, `>1 step</p>`) {
		t.Fatal("unshared run was not given a preview card")
	}

	same := authed(t, ts, http.MethodPost, "/runs/"+created.RunID+"/share", "{}")
	var share contract.ShareResponse
	if err := decodeJSON(t, same, &share); err != nil {
		t.Fatal(err)
	}
	again := authed(t, ts, http.MethodPost, "/runs/"+created.RunID+"/share", "{}")
	var share2 contract.ShareResponse
	if err := decodeJSON(t, again, &share2); err != nil {
		t.Fatal(err)
	}
	if share.ShareID == "" || share.ShareID != share2.ShareID || share.Visibility != contract.VisPrivate {
		t.Fatalf("share %+v %+v", share, share2)
	}
}

func TestOpenStepRedirectsAnOrgMember(t *testing.T) {
	ts := newStoppedServer(t, Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner, AppURL: "https://app.23step.com",
	})
	res := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":100,"screen_h":80,"scale":1,"run_name":"Untitled"}`)
	var created contract.CreateRunResponse
	if err := decodeJSON(t, res, &created); err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodGet, ts.URL+"/app/steps/"+created.RunID, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept", "text/html")
	req.AddCookie(stepCookie(testOwner))
	got, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer got.Body.Close()
	if got.StatusCode != http.StatusSeeOther || !strings.HasPrefix(got.Header.Get("Location"), "https://app.23step.com/s/") {
		t.Fatalf("open %d %q", got.StatusCode, got.Header.Get("Location"))
	}
	anon, err := http.NewRequest(http.MethodGet, ts.URL+"/app/steps/"+created.RunID, nil)
	if err != nil {
		t.Fatal(err)
	}
	anon.Header.Set("Accept", "text/html")
	no, err := ts.Client().Do(anon)
	if err != nil {
		t.Fatal(err)
	}
	defer no.Body.Close()
	if no.StatusCode == http.StatusSeeOther && strings.Contains(no.Header.Get("Location"), "/s/") {
		t.Fatalf("anonymous open leaked %s", no.Header.Get("Location"))
	}
}

func TestViewRedirectsASessionAndKeepsBearer(t *testing.T) {
	ts := newStoppedServer(t, Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner,
	})
	res := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":100,"screen_h":80,"scale":1,"run_name":"Raw"}`)
	var created contract.CreateRunResponse
	if err := decodeJSON(t, res, &created); err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodGet, ts.URL+"/runs/"+created.RunID+"/view", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept", "text/html")
	req.AddCookie(stepCookie(testOwner))
	got, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer got.Body.Close()
	if got.StatusCode != http.StatusSeeOther || !strings.Contains(got.Header.Get("Location"), "/s/") {
		t.Fatalf("session view %d %q", got.StatusCode, got.Header.Get("Location"))
	}
	raw := authed(t, ts, http.MethodGet, "/runs/"+created.RunID+"/view", "")
	defer raw.Body.Close()
	if raw.StatusCode != http.StatusOK || raw.Header.Get("Location") != "" {
		t.Fatalf("bearer view %d %q", raw.StatusCode, raw.Header.Get("Location"))
	}
	anon, err := http.NewRequest(http.MethodGet, ts.URL+"/runs/"+created.RunID+"/view", nil)
	if err != nil {
		t.Fatal(err)
	}
	anon.Header.Set("Accept", "text/html")
	no, err := ts.Client().Do(anon)
	if err != nil {
		t.Fatal(err)
	}
	defer no.Body.Close()
	if no.StatusCode == http.StatusSeeOther && strings.Contains(no.Header.Get("Location"), "/s/") {
		t.Fatalf("anonymous view leaked %s", no.Header.Get("Location"))
	}
	if strings.Contains(readBody(t, no), created.RunID) && no.StatusCode == http.StatusOK {
		t.Fatal("anonymous view rendered the run")
	}
}

func TestMarkerStyleStaysOnTheFrame(t *testing.T) {
	style := markerStyle(44, -696, 1920, 1200)
	if strings.Contains(style, "-") {
		t.Fatalf("off-frame marker %s", style)
	}
	if !strings.Contains(style, "top:0.0000%") {
		t.Fatalf("style %s", style)
	}
}
