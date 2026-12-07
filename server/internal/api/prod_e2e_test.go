package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestReadKeyCannotUploadAndWebhookIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: dir, OwnerEmail: testOwner,
		StripeWebhook: "whsec_test",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })
	owner, err := srv.accounts.PrincipalForEmail(context.Background(), testOwner)
	if err != nil {
		t.Fatal(err)
	}
	readKey, _, err := srv.accounts.CreateKey(context.Background(), owner, "mcp", []string{tenant.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/runs", strings.NewReader(`{"screen_w":20,"screen_h":20,"scale":1}`))
	req.Header.Set("Authorization", "Bearer "+readKey)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("read key upload %d", res.StatusCode)
	}
	q, _ := http.NewRequest(http.MethodPost, ts.URL+"/runs?token="+testToken, strings.NewReader(`{"screen_w":20,"screen_h":20,"scale":1}`))
	q.Header.Set("Content-Type", "application/json")
	res, err = http.DefaultClient.Do(q)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("query token %d", res.StatusCode)
	}

	body := `{"id":"evt_test","type":"checkout.session.completed","data":{"object":{"customer":"cus","subscription":"sub","metadata":{"org_id":"` + tenant.SeedOrgID + `","plan":"pro"}}}}`
	now := time.Now()
	mac := hmac.New(sha256.New, []byte("whsec_test"))
	mac.Write([]byte(strconv.FormatInt(now.Unix(), 10)))
	mac.Write([]byte("."))
	mac.Write([]byte(body))
	header := "t=" + strconv.FormatInt(now.Unix(), 10) + ",v1=" + hex.EncodeToString(mac.Sum(nil))
	for i := 0; i < 2; i++ {
		hook, _ := http.NewRequest(http.MethodPost, ts.URL+"/billing/webhook", strings.NewReader(body))
		hook.Header.Set("Stripe-Signature", header)
		res, err = http.DefaultClient.Do(hook)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("webhook %d %s", res.StatusCode, raw)
		}
	}
	org, err := srv.accounts.Org(context.Background(), tenant.SeedOrgID)
	if err != nil || org.Plan != "pro" {
		t.Fatalf("plan %+v %v", org, err)
	}
}

func TestSignedInAppAndMCPFrame(t *testing.T) {
	dir := t.TempDir()
	srv, err := New(Config{MediaKey: testMediaKey, Storage: "local", LocalDir: dir, OwnerEmail: "konrad@23step.com", GoogleClient: "test-client"})
	if err != nil {
		t.Fatal(err)
	}
	srv.googleVerify = func(ctx context.Context, raw string) (string, error) {
		if raw == "ok" {
			return "konrad@23step.com", nil
		}
		return "", errSignInOff
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })
	login, _ := http.NewRequest(http.MethodPost, ts.URL+"/auth/google", strings.NewReader(`{"id_token":"ok"}`))
	login.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(login)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK || len(res.Cookies()) == 0 {
		t.Fatalf("login %d", res.StatusCode)
	}
	app, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/account", nil)
	for _, c := range res.Cookies() {
		app.AddCookie(c)
	}
	page, err := http.DefaultClient.Do(app)
	if err != nil {
		t.Fatal(err)
	}
	html, _ := io.ReadAll(page.Body)
	page.Body.Close()
	if page.StatusCode != http.StatusOK || !strings.Contains(string(html), "plan Free") {
		t.Fatalf("app %d %s", page.StatusCode, html)
	}
	keyReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/keys", strings.NewReader(`{"name":"daemon","scopes":["steps:write"]}`))
	keyReq.Header.Set("Content-Type", "application/json")
	for _, c := range res.Cookies() {
		keyReq.AddCookie(c)
	}
	created, err := http.DefaultClient.Do(keyReq)
	if err != nil {
		t.Fatal(err)
	}
	var keyBody struct {
		Token string `json:"token"`
		Last4 string `json:"last4"`
	}
	if err := json.NewDecoder(created.Body).Decode(&keyBody); err != nil {
		t.Fatal(err)
	}
	created.Body.Close()
	if created.StatusCode != http.StatusCreated || !strings.HasPrefix(keyBody.Token, "st_") {
		t.Fatalf("key status %d %+v", created.StatusCode, keyBody)
	}
	runReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/runs", strings.NewReader(`{"screen_w":80,"screen_h":40,"scale":1,"source":"extension","run_name":"browser"}`))
	runReq.Header.Set("Authorization", "Bearer "+keyBody.Token)
	runReq.Header.Set("Content-Type", "application/json")
	runRes, err := http.DefaultClient.Do(runReq)
	if err != nil {
		t.Fatal(err)
	}
	var run contract.CreateRunResponse
	if err := json.NewDecoder(runRes.Body).Decode(&run); err != nil {
		t.Fatal(err)
	}
	runRes.Body.Close()
	if runRes.StatusCode != http.StatusCreated {
		t.Fatalf("run %d", runRes.StatusCode)
	}
	raw, _ := json.Marshal(contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: "2026-01-01T00:00:00Z",
		X: 4, Y: 4, WindowTitle: "Demo", App: "extension", URL: "https://example.com", Source: "extension", Button: intPtr(1),
	})
	frameReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/runs/"+run.RunID+"/frames", strings.NewReader(string(raw)))
	frameReq.Header.Set("Authorization", "Bearer "+keyBody.Token)
	frameReq.Header.Set("Content-Type", "application/json")
	frameRes, err := http.DefaultClient.Do(frameReq)
	if err != nil {
		t.Fatal(err)
	}
	var up contract.FrameUpload
	if err := json.NewDecoder(frameRes.Body).Decode(&up); err != nil {
		t.Fatal(err)
	}
	frameRes.Body.Close()
	putPNG(t, up.UploadURL, tinyPNG(t))
	shareReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/runs/"+run.RunID+"/share", strings.NewReader(`{}`))
	shareReq.Header.Set("Authorization", "Bearer "+keyBody.Token)
	shareRes, err := http.DefaultClient.Do(shareReq)
	if err != nil {
		t.Fatal(err)
	}
	var share contract.ShareResponse
	if err := json.NewDecoder(shareRes.Body).Decode(&share); err != nil {
		t.Fatal(err)
	}
	shareRes.Body.Close()
	if share.Visibility != contract.VisPrivate {
		t.Fatalf("share %+v", share)
	}
	readReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/keys", strings.NewReader(`{"name":"mcp","scopes":["steps:read"]}`))
	readReq.Header.Set("Content-Type", "application/json")
	for _, c := range res.Cookies() {
		readReq.AddCookie(c)
	}
	readRes, err := http.DefaultClient.Do(readReq)
	if err != nil {
		t.Fatal(err)
	}
	var readBody struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(readRes.Body).Decode(&readBody); err != nil {
		t.Fatal(err)
	}
	readRes.Body.Close()
	if readRes.StatusCode != http.StatusCreated {
		t.Fatalf("session read key %d", readRes.StatusCode)
	}
	readKey := readBody.Token
	denied, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/keys", strings.NewReader(`{"name":"nope","scopes":["steps:read"]}`))
	denied.Header.Set("Authorization", "Bearer "+keyBody.Token)
	denied.Header.Set("Content-Type", "application/json")
	deniedRes, err := http.DefaultClient.Do(denied)
	if err != nil {
		t.Fatal(err)
	}
	deniedRes.Body.Close()
	if deniedRes.StatusCode != http.StatusForbidden {
		t.Fatalf("write key minted a key: %d", deniedRes.StatusCode)
	}
	mts := httptest.NewServer(srv.MCPHandler())
	t.Cleanup(mts.Close)
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_frame","arguments":{"id":"` + share.StepURL + `","seq":1,"size":"thumb"}}}`
	mreq, _ := http.NewRequest(http.MethodPost, mts.URL+"/mcp", strings.NewReader(body))
	mreq.Header.Set("Authorization", "Bearer "+readKey)
	mres, err := http.DefaultClient.Do(mreq)
	if err != nil {
		t.Fatal(err)
	}
	mcpBody, _ := io.ReadAll(mres.Body)
	mres.Body.Close()
	if mres.StatusCode != http.StatusOK || !strings.Contains(string(mcpBody), "image/png") || !strings.Contains(string(mcpBody), "UNTRUSTED") {
		t.Fatalf("mcp %d %s", mres.StatusCode, mcpBody)
	}
	step, _ := http.NewRequest(http.MethodGet, ts.URL+"/s/"+share.ShareID, nil)
	for _, c := range res.Cookies() {
		step.AddCookie(c)
	}
	view, err := http.DefaultClient.Do(step)
	if err != nil {
		t.Fatal(err)
	}
	viewBody, _ := io.ReadAll(view.Body)
	view.Body.Close()
	if view.StatusCode != http.StatusOK || !strings.Contains(string(viewBody), "extension") {
		t.Fatalf("step page %d %s", view.StatusCode, viewBody)
	}
	shotApp(t, ts.URL+"/app/account", res.Cookies())
}

func shotApp(t *testing.T, url string, cookies []*http.Cookie) {
	t.Helper()
	port, ws, logBuf := launchChrome(t)
	for _, c := range cookies {
		cdpCall(t, ws, "Network.setCookie", map[string]any{"name": c.Name, "value": c.Value, "url": url})
	}
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": url})
	time.Sleep(500 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	raw := cdpResult(t, ws, "Page.captureScreenshot", map[string]any{"format": "png"})
	var shot struct {
		Data string `json:"data"`
	}
	if err := json.Unmarshal(raw, &shot); err != nil {
		t.Fatal(err)
	}
	png, err := base64.StdEncoding.DecodeString(shot.Data)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(artifactPath(t, "app-settings.png"), png, 0o644); err != nil {
		t.Fatal(err)
	}
}
