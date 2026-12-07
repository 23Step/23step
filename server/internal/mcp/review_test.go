package mcp

import (
	"bytes"
	"context"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/23Step/23step/server/internal/billing"
	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/pgtest"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestReviewTools(t *testing.T) {
	db, err := tenant.Open("sqlite", t.TempDir()+"/meta.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ctx := context.Background()
	if err := db.EnsureSeed(ctx, "konrad@23step.com", nil); err != nil {
		t.Fatal(err)
	}
	owner, err := db.PrincipalForEmail(ctx, "konrad@23step.com")
	if err != nil {
		t.Fatal(err)
	}
	other, err := db.EnsureUserOrg(ctx, "other@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.InsertRun(ctx, owner, tenant.RunMeta{
		ID: "run-secret", ShareID: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Name: "hidden",
		CreatedAt: "2026-02-01T00:00:00Z", Source: "extension", Visibility: "private",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertRun(ctx, owner, tenant.RunMeta{
		ID: "run-public", ShareID: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", Name: "shown",
		CreatedAt: "2026-02-02T00:00:00Z", Source: "extension", Visibility: "public",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.IndexFrame(ctx, owner, "run-secret", 1, "Chrome", "https://secret.example/path", "Secret Window", "", "", ""); err != nil {
		t.Fatal(err)
	}
	if err := db.IndexFrame(ctx, owner, "run-public", 1, "Chrome", "https://public.example/path", "Public Window", "", "", ""); err != nil {
		t.Fatal(err)
	}
	readKey, _, err := db.CreateKey(ctx, owner, "konrad@23step.com", []string{tenant.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	writeKey, _, err := db.CreateKey(ctx, owner, "upload", []string{tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	otherKey, _, err := db.CreateKey(ctx, other, "other", []string{tenant.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	legacy := "legacy-token-0123456789abcdef"
	if err := db.ImportPlainKey(ctx, tenant.SeedOrgID, "imported-shared-token", legacy, []string{tenant.ScopeRead, tenant.ScopeWrite}); err != nil {
		t.Fatal(err)
	}
	frames := memFrames{
		man: map[string]contract.Manifest{
			"run-secret": {RunID: "run-secret", Frames: []contract.StoredFrame{{Frame: contract.Frame{Seq: 1, URL: "https://secret.example/path", WindowTitle: "Secret Window", App: "Chrome"}}}},
			"run-public": {RunID: "run-public", Frames: []contract.StoredFrame{{Frame: contract.Frame{Seq: 1, URL: "https://public.example/path", WindowTitle: "Public Window", App: "Chrome"}}}},
		},
		img: map[string][]byte{"run-secret": solidPNG(t, 32, 32), "run-public": solidPNG(t, 32, 32)},
	}
	counting := countingFrames{memFrames: frames}
	srv := &Server{
		DB: db, Frames: counting, Plans: billing.Catalog{Plans: map[string]billing.Plan{
			"free": {ID: "free", KeyRPM: 30, OrgRPM: 30, DailyImageBytes: 50},
		}},
		PublicURL: "https://mcp.23step.com", ByteCap: 80_000,
		AllowedHosts: []string{"step23-api-test.a.run.app"},
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	for _, name := range []string{"get_step", "get_frame", "get_contact_sheet"} {
		res := rpc(t, ts.URL+"/mcp", otherKey, "tools/call", map[string]any{"name": name, "arguments": map[string]any{"id": "run-secret", "seq": 1}})
		if !res.IsError || !strings.Contains(textOf(res), "not found") {
			t.Fatalf("%s cross org %+v", name, res)
		}
	}
	listed := rpc(t, ts.URL+"/mcp", otherKey, "tools/call", map[string]any{"name": "list_steps", "arguments": map[string]any{}})
	if listed.IsError || strings.Contains(textOf(listed), "run-secret") {
		t.Fatalf("list leaked %+v", listed)
	}
	searched := rpc(t, ts.URL+"/mcp", otherKey, "tools/call", map[string]any{"name": "search_steps", "arguments": map[string]any{"url": "secret.example"}})
	if searched.IsError || strings.Contains(textOf(searched), "1 matches") {
		t.Fatalf("search leaked %+v %s", searched, textOf(searched))
	}
	pub := rpc(t, ts.URL+"/mcp", otherKey, "tools/call", map[string]any{
		"name": "get_step", "arguments": map[string]any{"id": "https://step23-api-test.a.run.app/s/bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb?x=1#frag"},
	})
	if pub.IsError {
		t.Fatalf("public run.app url %+v %s", pub, textOf(pub))
	}
	evil := rpc(t, ts.URL+"/mcp", readKey, "tools/call", map[string]any{
		"name": "get_step", "arguments": map[string]any{"id": "https://evil.example/s/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
	})
	if !evil.IsError || !strings.Contains(textOf(evil), "not found") {
		t.Fatalf("evil host %+v", evil)
	}
	bare := rpc(t, ts.URL+"/mcp", readKey, "tools/call", map[string]any{
		"name": "get_step", "arguments": map[string]any{"id": "https://not-ours.a.run.app/s/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
	})
	if !bare.IsError {
		t.Fatal("unlisted run.app host was accepted")
	}
	frameDenied := call(t, ts.URL+"/mcp", writeKey, "tools/call", map[string]any{"name": "get_frame", "arguments": map[string]any{"id": "run-secret", "seq": 1}})
	if frameDenied.StatusCode != http.StatusForbidden {
		t.Fatalf("write key get_frame %d", frameDenied.StatusCode)
	}
	legacyRes := call(t, ts.URL+"/mcp", legacy, "tools/list", nil)
	if legacyRes.StatusCode != http.StatusUnauthorized {
		t.Fatalf("legacy mcp %d %s", legacyRes.StatusCode, legacyRes.Body)
	}
	if err := db.RevokeKey(ctx, owner, mustKeyID(t, db, readKey)); err != nil {
		t.Fatal(err)
	}
	revoked := call(t, ts.URL+"/mcp", readKey, "tools/list", nil)
	if revoked.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked %d", revoked.StatusCode)
	}

	limited := &Server{
		DB: db, Frames: counting, Plans: billing.Catalog{Plans: map[string]billing.Plan{
			"free": {ID: "free", KeyRPM: 1, OrgRPM: 1000, DailyImageBytes: 1_000_000},
		}},
		PublicURL: "https://mcp.23step.com",
	}
	lts := httptest.NewServer(limited.Handler())
	t.Cleanup(lts.Close)
	fresh, _, err := db.CreateKey(ctx, owner, "limit", []string{tenant.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	first := rpc(t, lts.URL+"/mcp", fresh, "tools/call", map[string]any{"name": "get_step", "arguments": map[string]any{"id": "missing"}})
	if !first.IsError || !strings.Contains(textOf(first), "not found") {
		t.Fatalf("missing %+v", first)
	}
	second := rpc(t, lts.URL+"/mcp", fresh, "tools/call", map[string]any{"name": "get_step", "arguments": map[string]any{"id": "missing"}})
	if !second.IsError || !strings.Contains(textOf(second), "retry after") {
		t.Fatalf("rate limit %+v %s", second, textOf(second))
	}
	if _, err := decodeLimited(encodedSize(t, 3840, 2160)); err != nil {
		t.Fatalf("4K frame rejected: %v", err)
	}
	if _, err := decodeLimited(pngSize(20000, 20000)); err != errImageTooLarge {
		t.Fatalf("decode cap %v", err)
	}
}

func TestPostgresMCPAllow(t *testing.T) {
	db := pgtest.OpenRuntime(t, "step23_m")
	ctx := context.Background()
	if err := db.EnsureSeed(ctx, "konrad@23step.com", nil); err != nil {
		t.Fatal(err)
	}
	owner, err := db.PrincipalForEmail(ctx, "konrad@23step.com")
	if err != nil {
		t.Fatal(err)
	}
	other, err := db.EnsureUserOrg(ctx, "other@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.InsertRun(ctx, owner, tenant.RunMeta{
		ID: "run-secret", ShareID: "cccccccccccccccccccccccccccccccc", Name: "hidden",
		CreatedAt: "2026-04-01T00:00:00Z", Visibility: "private", Source: "extension",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.IndexFrame(ctx, owner, "run-secret", 1, "Chrome", "https://secret.example/pg", "Secret", "", "", ""); err != nil {
		t.Fatal(err)
	}
	key, _, err := db.CreateKey(ctx, owner, "mcp", []string{tenant.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	otherKey, _, err := db.CreateKey(ctx, other, "other", []string{tenant.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	frames := memFrames{
		man: map[string]contract.Manifest{"run-secret": {RunID: "run-secret", Frames: []contract.StoredFrame{{Frame: contract.Frame{Seq: 1, URL: "https://secret.example/pg"}}}}},
		img: map[string][]byte{"run-secret": solidPNG(t, 8, 8)},
	}
	srv := &Server{DB: db, Frames: frames, Plans: billing.DefaultCatalog(""), PublicURL: "https://mcp.23step.com"}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	res := rpc(t, ts.URL+"/mcp", key, "tools/call", map[string]any{"name": "list_steps", "arguments": map[string]any{}})
	if res.IsError {
		t.Fatalf("postgres list %+v %s", res, textOf(res))
	}
	for _, name := range []string{"get_step", "get_frame"} {
		got := rpc(t, ts.URL+"/mcp", otherKey, "tools/call", map[string]any{"name": name, "arguments": map[string]any{"id": "run-secret", "seq": 1}})
		if !got.IsError || !strings.Contains(textOf(got), "not found") {
			t.Fatalf("postgres %s cross org %+v", name, got)
		}
	}
	searched := rpc(t, ts.URL+"/mcp", otherKey, "tools/call", map[string]any{"name": "search_steps", "arguments": map[string]any{"url": "secret.example/pg"}})
	if searched.IsError || strings.Contains(textOf(searched), "1 matches") {
		t.Fatalf("postgres search %+v %s", searched, textOf(searched))
	}
	if _, err := decodeLimited(encodedSize(t, 3840, 2160)); err != nil {
		t.Fatalf("4K frame rejected: %v", err)
	}
	if _, err := decodeLimited(pngSize(8000, 5000)); err != errImageTooLarge {
		t.Fatalf("oversize frame accepted: %v", err)
	}
}

type countingFrames struct {
	memFrames
}

func (c countingFrames) Image(ctx context.Context, id, branch string, seq int) ([]byte, error) {
	return c.memFrames.Image(ctx, id, branch, seq)
}

func mustKeyID(t *testing.T, db *tenant.DB, plain string) string {
	t.Helper()
	p, err := db.ResolveKey(context.Background(), plain)
	if err != nil {
		t.Fatal(err)
	}
	return p.KeyID
}

func encodedSize(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func pngSize(w, h int) []byte {
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:4], uint32(w))
	binary.BigEndian.PutUint32(ihdr[4:8], uint32(h))
	ihdr[8] = 8
	ihdr[9] = 2
	var buf bytes.Buffer
	buf.Write([]byte{137, 80, 78, 71, 13, 10, 26, 10})
	writeChunk(&buf, "IHDR", ihdr)
	writeChunk(&buf, "IEND", nil)
	return buf.Bytes()
}

func writeChunk(buf *bytes.Buffer, tag string, data []byte) {
	_ = binary.Write(buf, binary.BigEndian, uint32(len(data)))
	buf.WriteString(tag)
	buf.Write(data)
	sum := crc32.ChecksumIEEE(append([]byte(tag), data...))
	_ = binary.Write(buf, binary.BigEndian, sum)
}
