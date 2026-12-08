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
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestKeyNameIsNotAnEmailAndSessionOwnsKeys(t *testing.T) {
	dir := t.TempDir()
	srv, err := New(Config{Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: dir, OwnerEmail: testOwner, GoogleClient: "test-client"})
	if err != nil {
		t.Fatal(err)
	}
	srv.googleVerify = func(ctx context.Context, raw string) (string, error) {
		if raw == "ok" {
			return testOwner, nil
		}
		return "", errSignInOff
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })
	run := createRun(t, ts, 20, 20, 1)
	up := postFrame(t, ts, run.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: "2026-01-01T00:00:00Z", X: 1, Y: 1, Button: intPtr(1),
	}, false)
	putPNG(t, up.UploadURL, tinyPNG(t))
	shareRes := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/share", "{}")
	var share contract.ShareResponse
	if err := decode(t, shareRes, &share); err != nil {
		t.Fatal(err)
	}
	login, _ := http.NewRequest(http.MethodPost, ts.URL+"/auth/google", strings.NewReader(`{"id_token":"ok"}`))
	login.Header.Set("Content-Type", "application/json")
	logged, err := http.DefaultClient.Do(login)
	if err != nil {
		t.Fatal(err)
	}
	logged.Body.Close()
	keyReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/keys", strings.NewReader(`{"name":"`+testOwner+`","scopes":["steps:read"]}`))
	keyReq.Header.Set("Content-Type", "application/json")
	for _, c := range logged.Cookies() {
		keyReq.AddCookie(c)
	}
	created, err := http.DefaultClient.Do(keyReq)
	if err != nil {
		t.Fatal(err)
	}
	var body struct {
		Token string `json:"token"`
		ID    string `json:"id"`
	}
	if err := decode(t, created, &body); err != nil {
		t.Fatal(err)
	}
	page, _ := http.NewRequest(http.MethodGet, ts.URL+"/s/"+share.ShareID, nil)
	page.Header.Set("Authorization", "Bearer "+body.Token)
	view, err := http.DefaultClient.Do(page)
	if err != nil {
		t.Fatal(err)
	}
	view.Body.Close()
	if view.StatusCode == http.StatusOK {
		t.Fatal("key named as the owner opened the private step")
	}
	mint, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/keys", strings.NewReader(`{"name":"extra","scopes":["steps:read"]}`))
	mint.Header.Set("Authorization", "Bearer "+testToken)
	mint.Header.Set("Content-Type", "application/json")
	minted, err := http.DefaultClient.Do(mint)
	if err != nil {
		t.Fatal(err)
	}
	minted.Body.Close()
	if minted.StatusCode != http.StatusForbidden {
		t.Fatalf("imported key created a key: %d", minted.StatusCode)
	}
	revoke, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/keys/"+body.ID+"/revoke", nil)
	revoke.Header.Set("Authorization", "Bearer "+testToken)
	revoked, err := http.DefaultClient.Do(revoke)
	if err != nil {
		t.Fatal(err)
	}
	revoked.Body.Close()
	if revoked.StatusCode != http.StatusForbidden {
		t.Fatalf("imported key revoked a key: %d", revoked.StatusCode)
	}
	if err := srv.accounts.SetOrgName(context.Background(), tenant.SeedOrgID, `<script>alert(1)</script>`); err != nil {
		t.Fatal(err)
	}
	app, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/account", nil)
	for _, c := range logged.Cookies() {
		app.AddCookie(c)
	}
	htmlRes, err := http.DefaultClient.Do(app)
	if err != nil {
		t.Fatal(err)
	}
	html, _ := io.ReadAll(htmlRes.Body)
	htmlRes.Body.Close()
	if strings.Contains(string(html), "<script>alert") || !strings.Contains(string(html), "&lt;script&gt;") {
		t.Fatalf("org name was not escaped: %s", html)
	}

	owner, err := srv.accounts.PrincipalForEmail(context.Background(), testOwner)
	if err != nil {
		t.Fatal(err)
	}
	link, err := srv.signMedia(owner, run.RunID, "", 1)
	if err != nil {
		t.Fatal(err)
	}
	token := link
	if i := strings.LastIndex(link, "/media/"); i >= 0 {
		token = link[i+len("/media/"):]
	}
	okRes, err := http.Get(ts.URL + "/media/" + token)
	if err != nil {
		t.Fatal(err)
	}
	okBody, _ := io.ReadAll(okRes.Body)
	okRes.Body.Close()
	if okRes.StatusCode != http.StatusOK || len(okBody) < 8 {
		t.Fatalf("media %d %d", okRes.StatusCode, len(okBody))
	}
	payload, sig, _ := strings.Cut(token, ".")
	raw, _ := base64.RawURLEncoding.DecodeString(payload)
	parts := strings.Split(string(raw), "|")
	parts[3] = strconv.FormatInt(time.Now().Add(-time.Minute).Unix(), 10)
	expiredPayload := strings.Join(parts, "|")
	mac := hmac.New(sha256.New, srv.mediaKey)
	_, _ = mac.Write([]byte(expiredPayload))
	expired := base64.RawURLEncoding.EncodeToString([]byte(expiredPayload)) + "." + hex.EncodeToString(mac.Sum(nil))
	expRes, err := http.Get(ts.URL + "/media/" + expired)
	if err != nil {
		t.Fatal(err)
	}
	expRes.Body.Close()
	if expRes.StatusCode != http.StatusNotFound {
		t.Fatalf("expired media %d", expRes.StatusCode)
	}
	badSuffix := "00"
	if strings.HasSuffix(sig, badSuffix) {
		badSuffix = "ff"
	}
	forged := payload + "." + sig[:len(sig)-2] + badSuffix
	bad, err := http.Get(ts.URL + "/media/" + forged)
	if err != nil {
		t.Fatal(err)
	}
	bad.Body.Close()
	if bad.StatusCode != http.StatusNotFound {
		t.Fatalf("forged media %d", bad.StatusCode)
	}
	writeKey, _, err := srv.accounts.CreateKey(context.Background(), owner, "upload", []string{tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	mint2, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/keys", strings.NewReader(`{"name":"extra","scopes":["steps:read"]}`))
	mint2.Header.Set("Authorization", "Bearer "+writeKey)
	mint2.Header.Set("Content-Type", "application/json")
	minted2, err := http.DefaultClient.Do(mint2)
	if err != nil {
		t.Fatal(err)
	}
	minted2.Body.Close()
	if minted2.StatusCode != http.StatusForbidden {
		t.Fatalf("write key minted a key: %d", minted2.StatusCode)
	}
	readKey, readInfo, err := srv.accounts.CreateKey(context.Background(), owner, "media", []string{tenant.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	_ = readKey
	mediaPrincipal, err := srv.accounts.ResolveKey(context.Background(), readKey)
	if err != nil {
		t.Fatal(err)
	}
	mediaLink, err := srv.signMedia(mediaPrincipal, run.RunID, "", 1)
	if err != nil {
		t.Fatal(err)
	}
	mediaToken := mediaLink
	if i := strings.LastIndex(mediaLink, "/media/"); i >= 0 {
		mediaToken = mediaLink[i+len("/media/"):]
	}
	if err := srv.accounts.RevokeKey(context.Background(), owner, readInfo.ID); err != nil {
		t.Fatal(err)
	}
	revokedMedia, err := http.Get(ts.URL + "/media/" + mediaToken)
	if err != nil {
		t.Fatal(err)
	}
	revokedMedia.Body.Close()
	if revokedMedia.StatusCode != http.StatusNotFound {
		t.Fatalf("revoked media key %d", revokedMedia.StatusCode)
	}
}

func TestCrossOrgUploadAndEmptyBearer(t *testing.T) {
	dir := t.TempDir()
	srv, err := New(Config{Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: dir, OwnerEmail: testOwner})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })
	run := createRun(t, ts, 20, 20, 1)
	other, err := srv.accounts.EnsureUserOrg(context.Background(), "other@example.com")
	if err != nil {
		t.Fatal(err)
	}
	writeKey, _, err := srv.accounts.CreateKey(context.Background(), other, "upload", []string{tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	body := `{"seq":1,"trigger":"click","ts":"2026-01-01T00:00:00Z","x":1,"y":1,"button":1}`
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/runs/"+run.RunID+"/frames", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+writeKey)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("cross-org frames %d", res.StatusCode)
	}
	fin, _ := http.NewRequest(http.MethodPost, ts.URL+"/runs/"+run.RunID+"/finalize", nil)
	fin.Header.Set("Authorization", "Bearer "+writeKey)
	finRes, err := http.DefaultClient.Do(fin)
	if err != nil {
		t.Fatal(err)
	}
	finRes.Body.Close()
	if finRes.StatusCode != http.StatusNotFound {
		t.Fatalf("cross-org finalize %d", finRes.StatusCode)
	}
	man := getManifest(t, ts, run.RunID)
	if man.FrameCount != 0 || man.Finalized {
		t.Fatalf("foreign write landed: %+v", man)
	}
	for _, path := range []string{"/health", "/runs", "/runs/" + run.RunID + "/finalize", "/app/keys", "/mcp"} {
		empty, _ := http.NewRequest(http.MethodPost, ts.URL+path, strings.NewReader(`{}`))
		if path == "/health" {
			empty, _ = http.NewRequest(http.MethodGet, ts.URL+path, nil)
		}
		empty.Header.Set("Authorization", "Bearer")
		empty.Header.Set("Content-Type", "application/json")
		got, err := http.DefaultClient.Do(empty)
		if err != nil {
			t.Fatal(err)
		}
		got.Body.Close()
		if path == "/mcp" {
			if got.StatusCode != http.StatusNotFound {
				t.Fatalf("unset STEP23_SERVE_MCP still served /mcp: %d", got.StatusCode)
			}
			continue
		}
		if got.StatusCode != http.StatusUnauthorized {
			t.Fatalf("empty bearer %s %d", path, got.StatusCode)
		}
	}
	mcpSrv, err := New(Config{Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(), OwnerEmail: testOwner, ServeMCP: "1"})
	if err != nil {
		t.Fatal(err)
	}
	mcpTS := httptest.NewServer(mcpSrv.Handler())
	t.Cleanup(mcpTS.Close)
	t.Cleanup(func() { _ = mcpSrv.Close() })
	mcpEmpty, _ := http.NewRequest(http.MethodPost, mcpTS.URL+"/mcp", strings.NewReader(`{}`))
	mcpEmpty.Header.Set("Authorization", "Bearer")
	mcpEmpty.Header.Set("Content-Type", "application/json")
	mcpGot, err := http.DefaultClient.Do(mcpEmpty)
	if err != nil {
		t.Fatal(err)
	}
	mcpGot.Body.Close()
	wwwAuth := mcpGot.Header.Get("WWW-Authenticate")
	if mcpGot.StatusCode != http.StatusUnauthorized || !strings.Contains(wwwAuth, `Bearer realm="mcp"`) || !strings.Contains(wwwAuth, `resource_metadata="`+mcpTS.URL+`/.well-known/oauth-protected-resource/mcp"`) {
		t.Fatalf("empty bearer /mcp %d %q", mcpGot.StatusCode, wwwAuth)
	}
}

func decode(t *testing.T, res *http.Response, dest any) error {
	t.Helper()
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		b, _ := io.ReadAll(res.Body)
		t.Fatalf("status %d %s", res.StatusCode, b)
	}
	return json.NewDecoder(res.Body).Decode(dest)
}
