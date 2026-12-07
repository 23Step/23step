package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestPreviewAuthCacheAndMCP(t *testing.T) {
	dir := t.TempDir()
	srv, err := New(Config{Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: dir, OwnerEmail: testOwner, Team: testMember, ServeMCP: "1", AppURL: "https://app.23step.com"})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })
	ctx := context.Background()
	run := createRun(t, ts, 200, 100, 1)
	up := postFrame(t, ts, run.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: "2026-01-01T00:00:00Z", X: 4, Y: 4, WindowTitle: "A", App: "app",
	}, false)
	putPNG(t, up.UploadURL, colorPNG(t))
	up2 := postFrame(t, ts, run.RunID, contract.Frame{
		Seq: 2, Trigger: contract.TriggerKey, Ts: "2026-01-01T00:00:02Z", X: 8, Y: 8, WindowTitle: "B", App: "app",
	}, false)
	putPNG(t, up2.UploadURL, colorPNG(t))
	caller, err := srv.accounts.ResolveKey(ctx, testToken)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.accounts.RecordCommand(ctx, caller, tenant.CommandInput{
		RunID: run.RunID, Command: "make preview", StartedAt: "2026-01-01T00:00:03Z",
	}); err != nil {
		t.Fatal(err)
	}
	shareRes := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/share", "{}")
	var share contract.ShareResponse
	if err := json.NewDecoder(shareRes.Body).Decode(&share); err != nil {
		t.Fatal(err)
	}
	shareRes.Body.Close()

	page := sessionReq(t, http.MethodGet, ts.URL+"/app/steps", "", testOwner)
	html, _ := io.ReadAll(page.Body)
	page.Body.Close()
	list := string(html)
	if page.StatusCode != http.StatusOK || !strings.Contains(list, `/s/`+share.ShareID+`/thumb/1`) || !strings.Contains(list, `class="sheet-card preview-card`) || strings.Contains(list, `/context`) || strings.Contains(list, `<dialog class="preview"`) || strings.Contains(list, `class="frame-tile"`) {
		t.Fatalf("steps preview markup %d", page.StatusCode)
	}
	title := `<a href="/s/` + share.ShareID + `">`
	if !strings.Contains(list, title) || strings.Contains(list, "hover: hover") || strings.Contains(list, ".thumb:hover") || strings.Contains(list, ":focus-within") {
		t.Fatal("title link missing or thumbnail still enlarges without a click")
	}
	if strings.Contains(list, "showModal") || strings.Contains(list, "IntersectionObserver") {
		t.Fatal("the card still opens a single-image dialog")
	}

	anon := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID+"/preview", "", "")
	anon.Body.Close()
	if anon.StatusCode != http.StatusUnauthorized {
		t.Fatalf("signed out %d", anon.StatusCode)
	}
	member := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID+"/preview", "", testMember)
	member.Body.Close()
	if member.StatusCode != http.StatusForbidden {
		t.Fatalf("member %d", member.StatusCode)
	}
	out := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID+"/preview", "", "outsider@nope.test")
	out.Body.Close()
	if out.StatusCode != http.StatusForbidden {
		t.Fatalf("outsider %d", out.StatusCode)
	}
	owner := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID+"/preview", "", testOwner)
	grid1, _ := io.ReadAll(owner.Body)
	owner.Body.Close()
	if owner.StatusCode != http.StatusOK || owner.Header.Get("Cache-Control") != "private" || !strings.HasPrefix(string(grid1), "\x89PNG") {
		t.Fatalf("owner preview %d %q %d", owner.StatusCode, owner.Header.Get("Cache-Control"), len(grid1))
	}
	if len(grid1) > 1_500_000 {
		t.Fatalf("preview %d exceeds cap", len(grid1))
	}
	if art := os.Getenv("STEP23_ARTIFACT_DIR"); art != "" {
		_ = os.MkdirAll(art, 0o755)
		_ = os.WriteFile(filepath.Join(art, "step-storyboard.png"), grid1, 0o644)
	}
	thumb := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID+"/preview-thumb", "", "")
	thumb.Body.Close()
	if thumb.StatusCode != http.StatusUnauthorized {
		t.Fatalf("thumb signed out %d", thumb.StatusCode)
	}
	again := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID+"/preview", "", testOwner)
	grid2, _ := io.ReadAll(again.Body)
	again.Body.Close()
	if string(grid1) != string(grid2) {
		t.Fatal("cache miss on unchanged frames")
	}
	pngKey := contract.PNGKey(run.RunID, 1)
	orig, err := srv.store.GetBytes(ctx, pngKey)
	if err != nil {
		t.Fatal(err)
	}
	mut := append([]byte{}, orig...)
	if len(mut) > 24 {
		mut[24] ^= 0x5a
	}
	if err := srv.store.PutBytes(ctx, pngKey, mut); err != nil {
		t.Fatal(err)
	}
	changed := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID+"/preview", "", testOwner)
	grid3, _ := io.ReadAll(changed.Body)
	changed.Body.Close()
	if changed.StatusCode != http.StatusOK || string(grid3) == string(grid1) {
		t.Fatal("preview was not invalidated")
	}

	ownerP := mustPrincipal(t, srv)
	key, _, err := srv.accounts.CreateKey(ctx, ownerP, "mcp", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	other, err := srv.accounts.EnsureUserOrg(ctx, "other-preview@example.com")
	if err != nil {
		t.Fatal(err)
	}
	otherKey, _, err := srv.accounts.CreateKey(ctx, other, "nope", []string{tenant.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	denied := mcpCall(t, ts.URL, otherKey, "get_step_preview", map[string]any{"step": run.RunID})
	if !denied.IsError {
		t.Fatal("wrong org preview was allowed")
	}

	pub := sessionReq(t, http.MethodPatch, ts.URL+"/s/"+share.ShareID, `{"visibility":"public"}`, testOwner)
	pub.Body.Close()
	if pub.StatusCode != http.StatusOK {
		t.Fatalf("public %d", pub.StatusCode)
	}
	open := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID+"/preview", "", "")
	open.Body.Close()
	if open.StatusCode != http.StatusOK {
		t.Fatalf("public gif %d", open.StatusCode)
	}
	doc := getStepAs(t, ts.URL+"/s/"+share.ShareID+".json", "")
	if !strings.HasSuffix(doc.PreviewURL, "/preview") {
		t.Fatalf("json preview %q", doc.PreviewURL)
	}
	if !strings.Contains(mustMD(t, ts.URL+"/s/"+share.ShareID+".md"), "preview:") {
		t.Fatal("markdown missing preview")
	}

	rawTools := mcpRaw(t, ts.URL, key, "tools/list", nil)
	if !strings.Contains(rawTools, "get_step_image") || !strings.Contains(rawTools, `"preview"`) || !strings.Contains(rawTools, "readOnlyHint") || strings.Contains(rawTools, "image/gif") {
		t.Fatalf("schema missing tool: %s", rawTools)
	}
	okPrev := mcpCall(t, ts.URL, key, "get_step_preview", map[string]any{"step": share.ShareID})
	text := textOfMCP(okPrev)
	if okPrev.IsError || !strings.Contains(text, "frames:") || !strings.Contains(text, "seqs:") || !strings.Contains(text, "duration_ms:") || !strings.Contains(text, "step_url:") {
		t.Fatalf("preview %s", text)
	}
	alias := mcpCall(t, ts.URL, key, "get_contact_sheet", map[string]any{"id": share.ShareID})
	aliasText := textOfMCP(alias)
	if alias.IsError || !strings.Contains(aliasText, "seqs:") || !strings.Contains(aliasText, "duration_ms:") {
		t.Fatalf("alias %s", aliasText)
	}
	for _, c := range okPrev.Content {
		if c["type"] != "image" {
			continue
		}
		data, _ := c["data"].(string)
		raw, err := base64.StdEncoding.DecodeString(data)
		if err != nil || len(raw) < 8 || string(raw[:8]) != "\x89PNG\r\n\x1a\n" {
			t.Fatal("mcp image is not a png")
		}
	}
}

func mcpRaw(t *testing.T, base, key, method string, params any) string {
	t.Helper()
	body := map[string]any{"jsonrpc": "2.0", "id": 1, "method": method}
	if params != nil {
		body["params"] = params
	}
	raw, _ := json.Marshal(body)
	req, err := http.NewRequest(http.MethodPost, base+"/mcp", strings.NewReader(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return string(b)
}

func mustPrincipal(t *testing.T, srv *Server) tenant.Principal {
	t.Helper()
	p, err := srv.accounts.PrincipalForEmail(context.Background(), testOwner)
	if err != nil {
		t.Fatal(err)
	}
	return p
}
