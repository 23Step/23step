package api

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func writeSignedTestManifest(t *testing.T, distDir string, assets map[string][]byte) (pubHex string, priv ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	assetMap := map[string]any{}
	for name, data := range assets {
		sum := sha256.Sum256(data)
		assetMap[name] = map[string]any{
			"sha256": hex.EncodeToString(sum[:]),
			"size":   len(data),
			"url":    "/dist/" + name,
		}
	}
	manBytes, err := json.Marshal(map[string]any{
		"version": "0.2.0+test",
		"commit":  "abcdef0",
		"assets":  assetMap,
	})
	if err != nil {
		t.Fatal(err)
	}
	sigHex := hex.EncodeToString(ed25519.Sign(priv, manBytes)) + "\n"
	if err := os.WriteFile(filepath.Join(distDir, "manifest.json"), manBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(distDir, "manifest.json.sig"), []byte(sigHex), 0o644); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(pub), priv
}

func TestDistEndpointsServeAllAllowlistedBinariesAndManifest(t *testing.T) {
	dir := t.TempDir()
	assets := map[string][]byte{
		"23step-linux-amd64":                []byte("step-linux-amd64"),
		"23step-mcp-darwin-arm64":           []byte("mcp-darwin-arm64"),
		"23step-overlay-app.tar.gz":         []byte("overlay-app-bundle"),
		"23step-overlay-darwin-arm64.zip":   []byte("overlay-mac-zip"),
		"23step-overlay-linux-amd64.tar.gz": []byte("overlay-linux-tgz"),
	}
	manifest := map[string]any{
		"version": "0.2.0+test",
		"commit":  "abcdef0",
		"assets":  map[string]any{},
	}
	for name, data := range assets {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(data)
		sumHex := hex.EncodeToString(sum[:])
		if err := os.WriteFile(filepath.Join(dir, name+".sha256"), []byte(sumHex+"  "+name+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		manifest["assets"].(map[string]any)[name] = map[string]any{
			"sha256": sumHex,
			"size":   len(data),
			"url":    "/dist/" + name,
		}
	}
	manBytes, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), manBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "not-allowed.bin"), []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}

	srv, err := New(Config{Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(), DistDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	// 1. manifest.json is public and uncached.
	res, err := http.Get(ts.URL + "/dist/manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("manifest status %d", res.StatusCode)
	}
	if res.Header.Get("Cache-Control") != "no-cache, max-age=0" {
		t.Fatalf("manifest cache-control %q", res.Header.Get("Cache-Control"))
	}

	// 2. Every allowlisted asset and checksum streams without auth.
	for name, want := range assets {
		r, gerr := http.Get(ts.URL + "/dist/" + name)
		if gerr != nil {
			t.Fatal(gerr)
		}
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(r.Body)
		r.Body.Close()
		if r.StatusCode != http.StatusOK || !bytes.Equal(buf.Bytes(), want) {
			t.Fatalf("asset %s status=%d", name, r.StatusCode)
		}

		sr, serr := http.Get(ts.URL + "/dist/" + name + ".sha256")
		if serr != nil {
			t.Fatal(serr)
		}
		sr.Body.Close()
		if sr.StatusCode != http.StatusOK {
			t.Fatalf("sha256 %s status=%d", name, sr.StatusCode)
		}
	}

	// 3. Unallowlisted files in DistDir remain 404.
	bad, err := http.Get(ts.URL + "/dist/not-allowed.bin")
	if err != nil {
		t.Fatal(err)
	}
	bad.Body.Close()
	if bad.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for unallowlisted dist asset, got %d", bad.StatusCode)
	}
}

func TestDistEndpointsServeAPTRPMGPGAndImmutableReleases(t *testing.T) {
	dir := t.TempDir()
	writeFile := func(rel string, body []byte) {
		t.Helper()
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, body, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	allowed := []struct {
		rel      string
		wantCT   string
		wantCC   string
		contents []byte
	}{
		{"23step.gpg", "application/octet-stream", distNoCache, []byte("gpg-bin")},
		{"23step.gpg.asc", "application/pgp-keys; charset=utf-8", distNoCache, []byte("-----BEGIN PGP PUBLIC KEY BLOCK-----")},
		{"SHA256SUMS", "text/plain; charset=utf-8", distNoCache, []byte("abc  file\n")},
		{"SHA256SUMS.asc", "application/pgp-signature; charset=utf-8", distNoCache, []byte("-----BEGIN PGP SIGNATURE-----")},
		{"SHA256SUMS.bundle", "application/vnd.dev.sigstore.bundle.v0.3+json; charset=utf-8", distNoCache, []byte(`{"mediaType":"application/vnd.dev.sigstore.bundle.v0.3+json"}`)},
		{"manifest.json.bundle", "application/vnd.dev.sigstore.bundle.v0.3+json; charset=utf-8", distNoCache, []byte(`{"mediaType":"application/vnd.dev.sigstore.bundle.v0.3+json"}`)},
		{"sbom.spdx.json", "application/spdx+json; charset=utf-8", distNoCache, []byte(`{"spdxVersion":"SPDX-2.3"}`)},
		{"23step-linux-amd64.deb", "application/vnd.debian.binary-package", distNoCache, []byte("!<arch>\n")},
		{"23step-linux-amd64.rpm", "application/x-rpm", distNoCache, []byte{0xed, 0xab, 0xee, 0xdb}},
		{"apt/dists/stable/InRelease", "text/plain; charset=utf-8", distNoCache, []byte("InRelease")},
		{"apt/dists/stable/Release", "text/plain; charset=utf-8", distNoCache, []byte("Release")},
		{"apt/dists/stable/Release.gpg", "application/pgp-signature; charset=utf-8", distNoCache, []byte("sig")},
		{"apt/dists/stable/main/binary-amd64/Packages", "text/plain; charset=utf-8", distNoCache, []byte("Package: 23step\n")},
		{"apt/dists/stable/main/binary-arm64/Packages.gz", "application/gzip", distNoCache, []byte{0x1f, 0x8b}},
		{"apt/pool/main/2/23step/23step_0.2.0.20261130+ge6fe93b_amd64.deb", "application/vnd.debian.binary-package", distImmutableCache, []byte("deb-body")},
		{"rpm/repodata/repomd.xml", "application/xml; charset=utf-8", distNoCache, []byte("<repomd/>")},
		{"rpm/repodata/repomd.xml.asc", "application/pgp-signature; charset=utf-8", distNoCache, []byte("rpm-sig")},
		{"rpm/repodata/primary.xml.gz", "application/gzip", distNoCache, []byte{0x1f, 0x8b}},
		{"rpm/packages/23step-0.2.0.20261130-1.ge6fe93b.x86_64.rpm", "application/x-rpm", distImmutableCache, []byte("rpm-body")},
		{"releases/0.3.0/23step_0.3.0_darwin_arm64.tar.gz", "application/gzip", distImmutableCache, []byte("tgz")},
		{"releases/0.3.0/23step-overlay_0.3.0_darwin_arm64.zip", "application/zip", distImmutableCache, []byte("zip")},
		{"releases/0.3.0/SHA256SUMS.asc", "application/pgp-signature; charset=utf-8", distImmutableCache, []byte("sig")},
		{"releases/0.3.0/SHA256SUMS.bundle", "application/vnd.dev.sigstore.bundle.v0.3+json; charset=utf-8", distImmutableCache, []byte(`{"mediaType":"application/vnd.dev.sigstore.bundle.v0.3+json"}`)},
		{"releases/0.3.0/sbom.spdx.json", "application/spdx+json; charset=utf-8", distImmutableCache, []byte("{}")},
	}
	for _, tc := range allowed {
		writeFile(tc.rel, tc.contents)
	}
	// Secret / forbidden files that must never be served.
	writeFile("rollout-state.json", []byte(`{"pct":10}`))
	writeFile("apt/dists/stable/.hidden", []byte("no"))
	writeFile("releases/0.3.0/secret.key", []byte("no"))
	writeFile("releases/badver/SHA256SUMS", []byte("no"))

	srv, err := New(Config{Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(), DistDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	for _, tc := range allowed {
		res, err := http.Get(ts.URL + "/dist/" + tc.rel)
		if err != nil {
			t.Fatalf("GET %s: %v", tc.rel, err)
		}
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(res.Body)
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200", tc.rel, res.StatusCode)
		}
		if got := res.Header.Get("Content-Type"); got != tc.wantCT {
			t.Fatalf("GET %s Content-Type = %q, want %q", tc.rel, got, tc.wantCT)
		}
		if got := res.Header.Get("Cache-Control"); got != tc.wantCC {
			t.Fatalf("GET %s Cache-Control = %q, want %q", tc.rel, got, tc.wantCC)
		}
		if !bytes.Equal(buf.Bytes(), tc.contents) {
			t.Fatalf("GET %s body mismatch", tc.rel)
		}
	}

	for _, denied := range []string{
		"/dist/rollout-state.json",
		"/dist/apt/dists/stable/.hidden",
		"/dist/releases/0.3.0/secret.key",
		"/dist/releases/badver/SHA256SUMS",
		"/dist/rpm/packages/not-an-rpm.sh",
	} {
		res, err := http.Get(ts.URL + denied)
		if err != nil {
			t.Fatalf("GET %s: %v", denied, err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusNotFound {
			t.Fatalf("GET %s = %d, want 404", denied, res.StatusCode)
		}
	}

	// Direct unit check on resolveDistAsset for path traversal / backslash / null-byte inputs.
	for _, raw := range []string{
		"",
		"../etc/passwd",
		"apt/../../etc/passwd",
		"releases/0.3.0/../secret",
		`releases\0.3.0\SHA256SUMS`,
		"apt/dists/stable/Release\x00.txt",
		"rollout-state.json",
	} {
		if _, _, _, ok := resolveDistAsset(raw); ok {
			t.Fatalf("resolveDistAsset(%q) unexpectedly allowed", raw)
		}
	}
}

func TestInstallShInstalls23stepAndMCP(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("install.sh supports darwin and linux")
	}
	distDir := t.TempDir()
	plat := runtime.GOOS + "-" + runtime.GOARCH
	stepPayload := []byte("#!/bin/sh\necho step-ok\n")
	mcpPayload := []byte("#!/bin/sh\necho mcp-ok\n")

	writeDist := func(name string, b []byte) {
		if err := os.WriteFile(filepath.Join(distDir, name), b, 0o755); err != nil {
			t.Fatal(err)
		}
		s := sha256.Sum256(b)
		if err := os.WriteFile(filepath.Join(distDir, name+".sha256"), []byte(hex.EncodeToString(s[:])+"  "+name+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeDist("23step-"+plat, stepPayload)
	writeDist("23step-mcp-"+plat, mcpPayload)

	srv, err := New(Config{Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(), DistDir: distDir})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	home := t.TempDir()
	// 1. Without a valid Ed25519 manifest.json.sig, install.sh MUST fail closed on every OS.
	noSigCmd := exec.Command("sh", "-c", "curl -fsSL "+ts.URL+"/install.sh | sh")
	noSigCmd.Env = append(os.Environ(), "HOME="+home)
	if out, err := noSigCmd.CombinedOutput(); err == nil || !bytes.Contains(out, []byte("manifest signature verification failed")) {
		t.Fatalf("expected missing manifest signature failure, err=%v out=%s", err, out)
	}

	// 2. Publish a genuinely Ed25519-signed manifest.json + manifest.json.sig.
	pubHex, _ := writeSignedTestManifest(t, distDir, map[string][]byte{
		"23step-" + plat:     stepPayload,
		"23step-mcp-" + plat: mcpPayload,
	})
	// Tampered signature MUST fail closed.
	origSig, _ := os.ReadFile(filepath.Join(distDir, "manifest.json.sig"))
	_ = os.WriteFile(filepath.Join(distDir, "manifest.json.sig"), []byte(strings.Repeat("0", 128)+"\n"), 0o644)
	badSigCmd := exec.Command("sh", "-c", "curl -fsSL "+ts.URL+"/install.sh | sh")
	badSigCmd.Env = append(os.Environ(), "HOME="+home, "STEP23_MANIFEST_PUBKEY="+pubHex)
	if out, err := badSigCmd.CombinedOutput(); err == nil || !bytes.Contains(out, []byte("manifest signature verification failed")) {
		t.Fatalf("expected invalid Ed25519 signature failure, err=%v out=%s", err, out)
	}
	_ = os.WriteFile(filepath.Join(distDir, "manifest.json.sig"), origSig, 0o644)

	if runtime.GOOS == "darwin" {
		// Even with a valid Ed25519 manifest, unsigned macOS CLI binaries MUST be rejected.
		rejectCmd := exec.Command("sh", "-c", "curl -fsSL "+ts.URL+"/install.sh | sh")
		rejectCmd.Env = append(os.Environ(), "HOME="+home, "STEP23_MANIFEST_PUBKEY="+pubHex)
		out, err := rejectCmd.CombinedOutput()
		if err == nil {
			t.Fatalf("expected install.sh to reject unsigned macOS CLI binary, but it succeeded:\n%s", out)
		}
		if !bytes.Contains(out, []byte("refusing to install unsigned or ad-hoc macOS binary")) {
			t.Fatalf("unexpected unsigned CLI rejection message:\n%s", out)
		}
		if _, err := os.Stat(filepath.Join(home, ".local", "bin", "23step")); !os.IsNotExist(err) {
			t.Fatalf("unsigned 23step binary should not have been installed")
		}
	}

	cmd := exec.Command("sh", "-c", "curl -fsSL "+ts.URL+"/install.sh | sh")
	if runtime.GOOS == "darwin" {
		cmd.Env = append(os.Environ(), "HOME="+home, "STEP23_MANIFEST_PUBKEY="+pubHex, "STEP23_ALLOW_UNSIGNED_CLI=1")
	} else {
		// On Linux, valid Ed25519 manifest succeeds without STEP23_ALLOW_UNSIGNED_CLI!
		cmd.Env = append(os.Environ(), "HOME="+home, "STEP23_MANIFEST_PUBKEY="+pubHex)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("install.sh failed: %v\n%s", err, out)
	}

	gotStep, err := os.ReadFile(filepath.Join(home, ".local", "bin", "23step"))
	if err != nil || !bytes.Equal(gotStep, stepPayload) {
		t.Fatalf("installed 23step mismatch: err=%v", err)
	}
	gotMCP, err := os.ReadFile(filepath.Join(home, ".local", "bin", "23step-mcp"))
	if err != nil || !bytes.Equal(gotMCP, mcpPayload) {
		t.Fatalf("installed 23step-mcp mismatch: err=%v", err)
	}
}

func TestInstallShOverlayOption(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("install.sh supports darwin and linux")
	}
	distDir := t.TempDir()
	plat := runtime.GOOS + "-" + runtime.GOARCH
	stepPayload := []byte("#!/bin/sh\necho step-ok\n")

	writeDist := func(name string, b []byte) {
		if err := os.WriteFile(filepath.Join(distDir, name), b, 0o755); err != nil {
			t.Fatal(err)
		}
		s := sha256.Sum256(b)
		if err := os.WriteFile(filepath.Join(distDir, name+".sha256"), []byte(hex.EncodeToString(s[:])+"  "+name+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeDist("23step-"+plat, stepPayload)

	stageDir := t.TempDir()
	if runtime.GOOS == "darwin" {
		appDir := filepath.Join(stageDir, "23step Overlay.app", "Contents", "MacOS")
		if err := os.MkdirAll(appDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(appDir, "23step Overlay"), []byte("#!/bin/sh\necho overlay\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		plist := `<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>CFBundleExecutable</key><string>23step Overlay</string><key>CFBundleIdentifier</key><string>com.23step.overlay</string></dict></plist>`
		if err := os.WriteFile(filepath.Join(stageDir, "23step Overlay.app", "Contents", "Info.plist"), []byte(plist), 0o644); err != nil {
			t.Fatal(err)
		}
		zipOut := filepath.Join(stageDir, "overlay.zip")
		zcmd := exec.Command("/usr/bin/ditto", "-c", "-k", "--keepParent", filepath.Join(stageDir, "23step Overlay.app"), zipOut)
		if out, err := zcmd.CombinedOutput(); err != nil {
			t.Fatalf("ditto zip failed: %v\n%s", err, out)
		}
		zb, err := os.ReadFile(zipOut)
		if err != nil {
			t.Fatal(err)
		}
		writeDist("23step-overlay-"+plat+".zip", zb)
		signedAssets := map[string][]byte{
			"23step-" + plat:                stepPayload,
			"23step-overlay-" + plat + ".zip": zb,
		}
		pubHex, _ := writeSignedTestManifest(t, distDir, signedAssets)
		_ = os.WriteFile(filepath.Join(stageDir, "pubhex"), []byte(pubHex), 0o600)
	} else {
		linDir := filepath.Join(stageDir, "23step-overlay")
		if err := os.MkdirAll(linDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(linDir, "23step-overlay"), []byte("#!/bin/sh\necho overlay\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		tgzOut := filepath.Join(stageDir, "overlay.tar.gz")
		tcmd := exec.Command("tar", "-czf", tgzOut, "-C", stageDir, "23step-overlay")
		if out, err := tcmd.CombinedOutput(); err != nil {
			t.Fatalf("tar failed: %v\n%s", err, out)
		}
		tb, err := os.ReadFile(tgzOut)
		if err != nil {
			t.Fatal(err)
		}
		writeDist("23step-overlay-"+plat+".tar.gz", tb)
		signedAssets := map[string][]byte{
			"23step-" + plat:                   stepPayload,
			"23step-overlay-" + plat + ".tar.gz": tb,
		}
		pubHex, _ := writeSignedTestManifest(t, distDir, signedAssets)
		_ = os.WriteFile(filepath.Join(stageDir, "pubhex"), []byte(pubHex), 0o600)
	}
	pubHexBytes, _ := os.ReadFile(filepath.Join(stageDir, "pubhex"))
	pubHex := string(pubHexBytes)

	srv, err := New(Config{Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(), DistDir: distDir})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	home := t.TempDir()
	if runtime.GOOS == "darwin" {
		// Even with a valid Ed25519 manifest, unsigned macOS overlay bundles MUST be rejected
		// rather than stripped of quarantine or ad-hoc re-signed.
		rejectCmd := exec.Command("sh", "-c", "curl -fsSL "+ts.URL+"/install.sh | sh -s -- --overlay --no-mcp")
		rejectCmd.Env = append(os.Environ(), "HOME="+home, "STEP23_NO_LAUNCH_OVERLAY=1", "STEP23_MANIFEST_PUBKEY="+pubHex, "STEP23_ALLOW_UNSIGNED_CLI=1")
		out, err := rejectCmd.CombinedOutput()
		if err == nil {
			t.Fatalf("expected install.sh --overlay to reject unsigned macOS bundle, but it succeeded:\n%s", out)
		}
		if !bytes.Contains(out, []byte("refusing to install unsigned or ad-hoc macOS overlay bundle")) {
			t.Fatalf("unexpected unsigned rejection message:\n%s", out)
		}
		if _, err := os.Stat(filepath.Join(home, "Applications", "23step Overlay.app")); !os.IsNotExist(err) {
			t.Fatalf("unsigned overlay app should not have been installed")
		}
	}

	cmd := exec.Command("sh", "-c", "curl -fsSL "+ts.URL+"/install.sh | sh -s -- --overlay --no-mcp")
	if runtime.GOOS == "darwin" {
		cmd.Env = append(os.Environ(), "HOME="+home, "STEP23_NO_LAUNCH_OVERLAY=1", "STEP23_MANIFEST_PUBKEY="+pubHex, "STEP23_ALLOW_UNSIGNED_CLI=1", "STEP23_ALLOW_UNSIGNED_OVERLAY=1")
	} else {
		cmd.Env = append(os.Environ(), "HOME="+home, "STEP23_NO_LAUNCH_OVERLAY=1", "STEP23_MANIFEST_PUBKEY="+pubHex)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("install.sh --overlay failed: %v\n%s", err, out)
	}

	if runtime.GOOS == "darwin" {
		if _, err := os.Stat(filepath.Join(home, "Applications", "23step Overlay.app", "Contents", "MacOS", "23step Overlay")); err != nil {
			t.Fatalf("expected installed 23step Overlay.app: %v", err)
		}
	} else {
		if _, err := os.Stat(filepath.Join(home, ".local", "bin", "23step-overlay")); err != nil {
			t.Fatalf("expected installed 23step-overlay symlink: %v", err)
		}
	}
}

func TestInstallShGrokbot(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("install.sh supports darwin and linux")
	}
	script, err := filepath.Abs("install.sh")
	if err != nil {
		t.Fatal(err)
	}
	repoRoot, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(repoRoot, "integrations", "grokbot")
	helper := filepath.Join(repoRoot, ".agents", "hooks", "step23_otel.py")
	key := "st_installtestkeyvalue0001"
	home := t.TempDir()
	run := func(extra ...string) []byte {
		t.Helper()
		args := append([]string{script, "--grokbot"}, extra...)
		cmd := exec.Command("sh", args...)
		cmd.Env = []string{
			"HOME=" + home,
			"PATH=" + os.Getenv("PATH"),
			"STEP23_KEY=" + key,
			"STEP23_GROKBOT_SRC=" + src,
			"STEP23_HELPER_SRC=" + helper,
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("install.sh --grokbot: %v\n%s", err, out)
		}
		if strings.Contains(string(out), key) {
			t.Fatal("installer printed the key")
		}
		return out
	}
	out := run()
	if !strings.Contains(string(out), "https://api.23step.com") {
		t.Fatalf("prod endpoint missing: %s", out)
	}
	wrapper := filepath.Join(home, ".local", "bin", "23step-grokbot-turn")
	body, err := os.ReadFile(wrapper)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `STEP23_OTEL_ENDPOINT="${STEP23_OTEL_ENDPOINT:-https://api.23step.com}"`) {
		t.Fatalf("wrapper endpoint: %s", body)
	}
	if !strings.Contains(string(body), `STEP23_OTEL_KEY_FILE="${STEP23_OTEL_KEY_FILE:-$HOME/.config/23step/otel-key}"`) {
		t.Fatalf("wrapper key file: %s", body)
	}
	installed, err := os.ReadFile(filepath.Join(home, ".local", "share", "23step", "23step-grokbot-turn"))
	if err != nil {
		t.Fatal(err)
	}
	wantAdapter, err := os.ReadFile(filepath.Join(src, "23step-grokbot-turn"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(installed, wantAdapter) {
		t.Fatalf("installed adapter differs from source (%d vs %d bytes)", len(installed), len(wantAdapter))
	}
	hook, err := os.ReadFile(filepath.Join(home, ".local", "share", "23step", "hooks", "step23_otel.py"))
	if err != nil {
		t.Fatalf("helper missing: %v", err)
	}
	hasBuildSpans := bytes.Contains(hook, []byte("def build_spans"))
	if !hasBuildSpans {
		spansMod, serr := os.ReadFile(filepath.Join(home, ".local", "share", "23step", "hooks", "step23", "core", "spans.py"))
		if serr == nil && bytes.Contains(spansMod, []byte("def build_spans")) {
			hasBuildSpans = true
		}
	}
	if !hasBuildSpans {
		t.Fatalf("helper missing def build_spans (neither single-file bundle nor hooks/step23/core/spans.py)")
	}
	keyPath := filepath.Join(home, ".config", "23step", "otel-key")
	got, err := os.ReadFile(keyPath)
	if err != nil || string(got) != key+"\n" {
		t.Fatalf("key file %q err=%v", got, err)
	}
	info, err := os.Stat(keyPath)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("key mode %v", info.Mode().Perm())
	}
	dirInfo, err := os.Stat(filepath.Join(home, ".config", "23step"))
	if err != nil || dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("config dir mode %v", dirInfo.Mode().Perm())
	}
	// Idempotent: second run keeps the key and still does not print it.
	run()
	got, err = os.ReadFile(keyPath)
	if err != nil || string(got) != key+"\n" {
		t.Fatalf("key changed on re-run: %q", got)
	}

	devHome := t.TempDir()
	cmd := exec.Command("sh", script, "--grokbot", "--dev")
	cmd.Env = []string{
		"HOME=" + devHome,
		"PATH=" + os.Getenv("PATH"),
		"STEP23_NONINTERACTIVE=1",
		"STEP23_GROKBOT_SRC=" + src,
		"STEP23_HELPER_SRC=" + helper,
	}
	devOut, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("install --dev: %v\n%s", err, devOut)
	}
	devWrap, err := os.ReadFile(filepath.Join(devHome, ".local", "bin", "23step-grokbot-turn"))
	if err != nil || !bytes.Contains(devWrap, []byte("https://dev.23step.com")) {
		t.Fatalf("dev wrapper: %s", devWrap)
	}

	// Served over HTTP, install.sh --grokbot installs BOTH 23step-grokbot-turn AND 23step CLI.
	plat := runtime.GOOS + "-" + runtime.GOARCH
	distDir := t.TempDir()
	stepPayload := []byte("#!/bin/sh\necho step-cli-ok\n")
	if err := os.WriteFile(filepath.Join(distDir, "23step-"+plat), stepPayload, 0o755); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(stepPayload)
	if err := os.WriteFile(filepath.Join(distDir, "23step-"+plat+".sha256"), []byte(hex.EncodeToString(sum[:])+"  23step-"+plat+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv, err := New(Config{Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(), DistDir: distDir})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	httpHome := t.TempDir()
	httpCmd := exec.Command("sh", "-c", "curl -fsSL "+ts.URL+"/install.sh | sh -s -- --grokbot --no-mcp")
	httpCmd.Env = append(os.Environ(),
		"HOME="+httpHome,
		"STEP23_KEY="+key,
		"STEP23_GROKBOT_SRC="+src,
		"STEP23_HELPER_SRC="+helper,
		"STEP23_ALLOW_UNSIGNED_CLI=1",
	)
	if httpOut, err := httpCmd.CombinedOutput(); err != nil {
		t.Fatalf("served install.sh --grokbot failed: %v\n%s", err, httpOut)
	}
	gotCLI, err := os.ReadFile(filepath.Join(httpHome, ".local", "bin", "23step"))
	if err != nil || !bytes.Equal(gotCLI, stepPayload) {
		t.Fatalf("expected served install.sh --grokbot to also install 23step CLI, err=%v", err)
	}
}

func TestHookAutoUpdatesStaleCachedBinary(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("darwin/linux only")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 required")
	}
	script, err := filepath.Abs("../../../.agents/hooks/step23_otel.py")
	if err != nil {
		t.Fatal(err)
	}

	plat := runtime.GOOS + "-" + runtime.GOARCH
	asset := "23step-" + plat
	oldBin := []byte("#!/bin/sh\nif [ \"$2\" = \"-h\" ]; then echo '--headless old-v1'; fi\n")
	newBin := []byte("#!/bin/sh\nif [ \"$2\" = \"-h\" ]; then echo '--headless new-v2'; fi\n")

	distDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(distDir, asset), newBin, 0o755); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(newBin)
	if err := os.WriteFile(filepath.Join(distDir, asset+".sha256"), []byte(hex.EncodeToString(sum[:])+"  "+asset+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	srv, err := New(Config{Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(), DistDir: distDir})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	home := t.TempDir()
	installedBin := filepath.Join(home, ".local", "bin", "23step")
	if err := os.MkdirAll(filepath.Dir(installedBin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(installedBin, oldBin, 0o755); err != nil {
		t.Fatal(err)
	}

	pyCode := `import importlib.util, os, sys
spec = importlib.util.spec_from_file_location("h", sys.argv[1])
mod = importlib.util.module_from_spec(spec)
spec.loader.exec_module(mod)
out = mod.maybe_auto_update_step23_bin(sys.argv[2], sys.argv[3], sys.argv[4], sys.argv[2], 5.0)
print(out)
`
	// 1. Without a valid Ed25519 manifest signature, hook auto-update MUST refuse to overwrite the binary.
	rejectCmd := exec.Command("python3", "-c", pyCode, script, installedBin, ts.URL, asset)
	rejectCmd.Env = append(os.Environ(),
		"HOME="+home,
		"STEP23_UPDATE_INTERVAL_SEC=0",
	)
	if out, err := rejectCmd.CombinedOutput(); err != nil {
		t.Fatalf("python unsigned-reject check crashed: %v\n%s", err, out)
	}
	gotBytes, err := os.ReadFile(installedBin)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotBytes, oldBin) {
		t.Fatalf("hook auto-updater overwrote binary despite missing Ed25519 manifest signature")
	}

	// 2. Publish a validly Ed25519-signed manifest.json + manifest.json.sig.
	pubHex, _ := writeSignedTestManifest(t, distDir, map[string][]byte{asset: newBin})

	// 2a. On macOS, even with a signed manifest, an unsigned script payload MUST still be rejected by codesign.
	if runtime.GOOS == "darwin" {
		macReject := exec.Command("python3", "-c", pyCode, script, installedBin, ts.URL, asset)
		macReject.Env = append(os.Environ(),
			"HOME="+home,
			"STEP23_UPDATE_INTERVAL_SEC=0",
			"STEP23_MANIFEST_PUBKEY="+pubHex,
		)
		if out, err := macReject.CombinedOutput(); err != nil {
			t.Fatalf("python macos codesign reject crashed: %v\n%s", err, out)
		}
		gotMac, _ := os.ReadFile(installedBin)
		if !bytes.Equal(gotMac, oldBin) {
			t.Fatalf("hook auto-updater overwrote macOS binary with unsigned payload")
		}
	}

	// 2b. Verify pure-Python Ed25519 verification directly against the signed manifest.
	verifyCode := `import importlib.util, sys
spec = importlib.util.spec_from_file_location("h", sys.argv[1])
mod = importlib.util.module_from_spec(spec)
spec.loader.exec_module(mod)
man = open(sys.argv[2], "rb").read()
sig = open(sys.argv[3], "r", encoding="utf-8").read()
assert mod.verify_manifest_signature(man, sig, sys.argv[4]) is True
assert mod.verify_manifest_signature(man + b" ", sig, sys.argv[4]) is False
assert mod._is_allowed_update_url("http://evil.example") is False
assert mod._is_allowed_update_url("https://api.23step.com") is True
`
	vcmd := exec.Command("python3", "-c", verifyCode, script, filepath.Join(distDir, "manifest.json"), filepath.Join(distDir, "manifest.json.sig"), pubHex)
	if out, err := vcmd.CombinedOutput(); err != nil {
		t.Fatalf("python Ed25519 signature verification self-test failed: %v\n%s", err, out)
	}

	// 3. Valid update succeeds (on Linux purely via signed manifest; on macOS with dev opt-in for synthetic shell payload).
	cmd := exec.Command("python3", "-c", pyCode, script, installedBin, ts.URL, asset)
	env := append(os.Environ(),
		"HOME="+home,
		"STEP23_UPDATE_INTERVAL_SEC=0",
		"STEP23_MANIFEST_PUBKEY="+pubHex,
	)
	if runtime.GOOS == "darwin" {
		env = append(env, "STEP23_ALLOW_UNSIGNED_CLI=1")
	}
	cmd.Env = env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("python auto-update failed: %v\n%s", err, out)
	}

	gotBytes, err = os.ReadFile(installedBin)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotBytes, newBin) {
		t.Fatalf("expected installed binary to auto-update to new-v2, got:\n%s", gotBytes)
	}
}
