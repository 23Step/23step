package selfupdate

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fakeBinaryPayload(goos, tag string) []byte {
	var magic []byte
	if goos == "darwin" {
		magic = []byte{0xcf, 0xfa, 0xed, 0xfe}
	} else {
		magic = []byte{0x7f, 'E', 'L', 'F'}
	}
	return append(magic, []byte("-payload-"+tag)...)
}

func shaHex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func TestCheckAndUpdateAtomicSwap(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "23step")
	v1 := fakeBinaryPayload("linux", "v1")
	v2 := fakeBinaryPayload("linux", "v2-updated")
	if err := os.WriteFile(target, v1, 0o755); err != nil {
		t.Fatal(err)
	}

	asset := "23step-linux-amd64"
	v2Sum := shaHex(v2)
	man := Manifest{
		Version: "0.2.0+abc1234",
		Commit:  "abc1234",
		Assets: map[string]AssetMeta{
			asset: {
				SHA256:  v2Sum,
				Size:    int64(len(v2)),
				Version: "0.2.0+abc1234",
				Commit:  "abc1234",
				URL:     "/dist/" + asset,
			},
		},
	}

	var serveCorrupt bool
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dist/manifest.json":
			_ = json.NewEncoder(w).Encode(man)
		case "/dist/" + asset + ".sha256":
			_, _ = w.Write([]byte(v2Sum + "  " + asset + "\n"))
		case "/dist/" + asset:
			if serveCorrupt {
				_, _ = w.Write(fakeBinaryPayload("linux", "tampered"))
				return
			}
			_, _ = w.Write(v2)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)

	opt := Options{
		BinaryName: "23step",
		APIBase:    ts.URL,
		TargetPath: target,
		GOOS:       "linux",
		GOARCH:     "amd64",
	}

	chk, err := Check(context.Background(), opt)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if !chk.UpdateAvailable || chk.RemoteVersion != "0.2.0+abc1234" {
		t.Fatalf("unexpected Check result: %+v", chk)
	}

	// Tampered payload must be rejected and leave v1 untouched.
	serveCorrupt = true
	if _, err := Update(context.Background(), opt); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("expected checksum mismatch error, got %v", err)
	}
	gotDisk, _ := os.ReadFile(target)
	if !bytes.Equal(gotDisk, v1) {
		t.Fatal("target binary was modified despite checksum mismatch")
	}

	// Valid payload atomically replaces v1 with v2.
	serveCorrupt = false
	upd, err := Update(context.Background(), opt)
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if !upd.Updated {
		t.Fatalf("expected Updated=true, got %+v", upd)
	}
	gotDisk, _ = os.ReadFile(target)
	if !bytes.Equal(gotDisk, v2) {
		t.Fatal("target binary did not match v2 bytes")
	}

	// Second Update is a no-op.
	again, err := Update(context.Background(), opt)
	if err != nil {
		t.Fatalf("second Update: %v", err)
	}
	if again.UpdateAvailable || again.Updated {
		t.Fatalf("expected up-to-date no-op, got %+v", again)
	}
}

func TestRejectNonExecutablePayload(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "23step-mcp")
	v1 := fakeBinaryPayload("darwin", "v1")
	htmlPage := []byte("<html>502 Bad Gateway</html>")
	htmlSum := shaHex(htmlPage)
	if err := os.WriteFile(target, v1, 0o755); err != nil {
		t.Fatal(err)
	}

	asset := "23step-mcp-darwin-arm64"
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dist/" + asset + ".sha256":
			_, _ = w.Write([]byte(htmlSum + "  " + asset + "\n"))
		case "/dist/" + asset:
			_, _ = w.Write(htmlPage)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)

	_, err := Update(context.Background(), Options{
		BinaryName: "23step-mcp",
		APIBase:    ts.URL,
		TargetPath: target,
		GOOS:       "darwin",
		GOARCH:     "arm64",
	})
	if err == nil || !strings.Contains(err.Error(), "Mach-O") {
		t.Fatalf("expected Mach-O validation error, got %v", err)
	}
	gotDisk, _ := os.ReadFile(target)
	if !bytes.Equal(gotDisk, v1) {
		t.Fatal("target binary was overwritten with HTML error payload")
	}
}

func TestResolveAPIBaseRejectsRemoteHTTP(t *testing.T) {
	t.Setenv("STEP23_UPDATE_URL", "")
	t.Setenv("STEP23_API", "")
	t.Setenv("STEP23_OTEL_ENDPOINT", "")
	if got := ResolveAPIBase("http://downloads.example"); got != DefaultAPI {
		t.Fatalf("remote http got %s", got)
	}
	if got := ResolveAPIBase("http://127.0.0.1:9"); got != "http://127.0.0.1:9" {
		t.Fatalf("loopback http got %s", got)
	}
}

func TestResolveAPIBaseStripsOTELSuffix(t *testing.T) {
	t.Setenv("STEP23_UPDATE_URL", "")
	t.Setenv("STEP23_API", "")
	t.Setenv("STEP23_OTEL_ENDPOINT", "https://api.23step.com/v1/traces")
	if got := ResolveAPIBase(""); got != "https://api.23step.com" {
		t.Fatalf("ResolveAPIBase = %q, want https://api.23step.com", got)
	}
}

func TestPinnedEd25519ManifestSignatureVerification(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)
	pubB64 := base64.StdEncoding.EncodeToString(pub)

	dir := t.TempDir()
	target := filepath.Join(dir, "23step")
	v1 := fakeBinaryPayload("linux", "v1")
	v2 := fakeBinaryPayload("linux", "v2-signed")
	if err := os.WriteFile(target, v1, 0o755); err != nil {
		t.Fatal(err)
	}

	asset := "23step-linux-amd64"
	v2Sum := shaHex(v2)
	manBytes, err := json.Marshal(Manifest{
		Version: "0.2.0+signed1",
		Commit:  "signed1",
		Assets: map[string]AssetMeta{
			asset: {
				SHA256:  v2Sum,
				Size:    int64(len(v2)),
				Version: "0.2.0+signed1",
				Commit:  "signed1",
				URL:     "/dist/" + asset,
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	goodSig := hex.EncodeToString(ed25519.Sign(priv, manBytes))

	sigMode := "missing"
	tamperManifest := false
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dist/manifest.json":
			if tamperManifest {
				_, _ = w.Write(append(append([]byte{}, manBytes...), ' '))
				return
			}
			_, _ = w.Write(manBytes)
		case "/dist/manifest.json.sig":
			switch sigMode {
			case "missing":
				http.NotFound(w, r)
			case "bad":
				_, _ = w.Write([]byte(strings.Repeat("0", 128) + "\n"))
			case "good":
				_, _ = w.Write([]byte(goodSig + "\n"))
			}
		case "/dist/" + asset + ".sha256":
			_, _ = w.Write([]byte(v2Sum + "  " + asset + "\n"))
		case "/dist/" + asset:
			_, _ = w.Write(v2)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)

	opt := Options{
		BinaryName:        "23step",
		APIBase:           ts.URL,
		TargetPath:        target,
		GOOS:              "linux",
		GOARCH:            "amd64",
		ManifestPublicKey: pubHex,
	}

	// 1. Missing signature fails closed.
	if _, err := Check(context.Background(), opt); err == nil || !strings.Contains(err.Error(), "manifest signature verification failed") {
		t.Fatalf("expected missing signature error, got %v", err)
	}

	// 2. Invalid signature fails closed.
	sigMode = "bad"
	if _, err := Check(context.Background(), opt); err == nil || !strings.Contains(err.Error(), "manifest signature verification failed") {
		t.Fatalf("expected bad signature error, got %v", err)
	}

	// 3. Tampered manifest fails closed even with original signature.
	sigMode = "good"
	tamperManifest = true
	if _, err := Check(context.Background(), opt); err == nil || !strings.Contains(err.Error(), "manifest signature verification failed") {
		t.Fatalf("expected tampered manifest error, got %v", err)
	}

	// 4. Valid signature + untampered manifest succeeds (with both hex and base64 public keys).
	tamperManifest = false
	chk, err := Check(context.Background(), opt)
	if err != nil {
		t.Fatalf("Check with hex pubkey: %v", err)
	}
	if !chk.UpdateAvailable {
		t.Fatalf("expected UpdateAvailable=true, got %+v", chk)
	}
	opt.ManifestPublicKey = pubB64
	upd, err := Update(context.Background(), opt)
	if err != nil {
		t.Fatalf("Update with base64 pubkey: %v", err)
	}
	if !upd.Updated {
		t.Fatalf("expected Updated=true, got %+v", upd)
	}
}

func TestDualKeyEd25519ManifestRotation(t *testing.T) {
	pubOld, privOld, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubNew, privNew, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	_, privUnknown, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	payload := []byte(`{"version":"0.3.0","assets":{}}`)
	dualPin := hex.EncodeToString(pubOld) + "," + base64.StdEncoding.EncodeToString(pubNew)

	sigOld := hex.EncodeToString(ed25519.Sign(privOld, payload))
	sigNew := hex.EncodeToString(ed25519.Sign(privNew, payload))
	sigUnknown := hex.EncodeToString(ed25519.Sign(privUnknown, payload))

	if err := VerifyManifestSignature(payload, sigOld, dualPin); err != nil {
		t.Fatalf("expected old key signature accepted during rotation overlap: %v", err)
	}
	if err := VerifyManifestSignature(payload, sigNew, dualPin); err != nil {
		t.Fatalf("expected new key signature accepted during rotation overlap: %v", err)
	}
	if err := VerifyManifestSignature(payload, sigUnknown+"\n"+sigNew, dualPin); err != nil {
		t.Fatalf("expected multi-signature file accepted when one matches: %v", err)
	}
	if err := VerifyManifestSignature(payload, sigUnknown, dualPin); err == nil {
		t.Fatalf("expected unknown key signature rejected")
	}
	if got := DetectPackageManagerWithMarker("/nix/store/abc123-23step-0.3.0/bin/23step", ""); got != "nix" {
		t.Fatalf("expected nix package manager detection, got %q", got)
	}
}

func TestPackageManagerDetectionAndNoOverwrite(t *testing.T) {
	tmp := t.TempDir()
	marker := filepath.Join(tmp, ".package-manager")

	// Homebrew Cellar detection
	if got := DetectPackageManagerWithMarker("/opt/homebrew/Cellar/step23/0.2.0/bin/23step", marker); got != "homebrew" {
		t.Fatalf("expected homebrew, got %q", got)
	}
	if got := DetectPackageManagerWithMarker("/home/linuxbrew/.linuxbrew/Cellar/step23/0.2.0/bin/23step", marker); got != "homebrew" {
		t.Fatalf("expected linuxbrew -> homebrew, got %q", got)
	}

	// APT & RPM marker detection under /usr/bin
	if err := os.WriteFile(marker, []byte("apt\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := DetectPackageManagerWithMarker("/usr/bin/23step", marker); got != "apt" {
		t.Fatalf("expected apt, got %q", got)
	}
	if err := os.WriteFile(marker, []byte("rpm\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := DetectPackageManagerWithMarker("/usr/bin/23step", marker); got != "rpm" {
		t.Fatalf("expected rpm, got %q", got)
	}

	// Standalone ~/.local/bin install returns ""
	if got := DetectPackageManagerWithMarker("/home/alice/.local/bin/23step", marker); got != "" {
		t.Fatalf("expected empty manager for ~/.local/bin, got %q", got)
	}

	// Managed binaries never overwrite themselves during Update().
	target := filepath.Join(tmp, "23step")
	v1 := fakeBinaryPayload("linux", "v1")
	v2 := fakeBinaryPayload("linux", "v2")
	if err := os.WriteFile(target, v1, 0o755); err != nil {
		t.Fatal(err)
	}
	asset := "23step-linux-amd64"
	v2Sum := shaHex(v2)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dist/" + asset + ".sha256":
			_, _ = w.Write([]byte(v2Sum + "  " + asset + "\n"))
		case "/dist/" + asset:
			t.Error("should not download payload for package-managed binary")
			_, _ = w.Write(v2)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)

	res, err := Update(context.Background(), Options{
		BinaryName: "23step",
		APIBase:    ts.URL,
		TargetPath: target,
		GOOS:       "linux",
		GOARCH:     "amd64",
		ManagedBy:  "apt",
	})
	if err != nil {
		t.Fatalf("Update on managed binary: %v", err)
	}
	if !res.UpdateAvailable || res.Updated || res.ManagedBy != "apt" || !strings.Contains(res.UpgradeCommand, "apt-get") {
		t.Fatalf("unexpected managed Update result: %+v", res)
	}
	gotDisk, _ := os.ReadFile(target)
	if !bytes.Equal(gotDisk, v1) {
		t.Fatal("package-managed binary was modified on disk")
	}
}

func TestMacOSCodeSignVerificationAndNoDowngrade(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "23step")
	v1 := fakeBinaryPayload("darwin", "v1-signed")
	v2 := fakeBinaryPayload("darwin", "v2-candidate")
	if err := os.WriteFile(target, v1, 0o755); err != nil {
		t.Fatal(err)
	}

	asset := "23step-darwin-arm64"
	v2Sum := shaHex(v2)
	man := Manifest{
		Version: "0.2.0+macsig",
		Commit:  "macsig1",
		Assets: map[string]AssetMeta{
			asset: {
				SHA256:    v2Sum,
				Size:      int64(len(v2)),
				Version:   "0.2.0+macsig",
				Commit:    "macsig1",
				Signed:    true,
				Notarized: true,
				URL:       "/dist/" + asset,
			},
		},
	}

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dist/manifest.json":
			_ = json.NewEncoder(w).Encode(man)
		case "/dist/" + asset + ".sha256":
			_, _ = w.Write([]byte(v2Sum + "  " + asset + "\n"))
		case "/dist/" + asset:
			_, _ = w.Write(v2)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)

	// 1. Signed macOS binary refuses downgrade to ad-hoc/unsigned incoming binary.
	_, err := Update(context.Background(), Options{
		BinaryName: "23step",
		APIBase:    ts.URL,
		TargetPath: target,
		GOOS:       "darwin",
		GOARCH:     "arm64",
		InspectMacSignature: func(p string) string {
			if p == target {
				return "developer_id"
			}
			return "adhoc"
		},
		VerifyMacSignature: func(string) error { return nil },
	})
	if err == nil || !strings.Contains(err.Error(), "refusing to downgrade signed macOS binary") {
		t.Fatalf("expected downgrade rejection, got %v", err)
	}

	// 2. Even from an unsigned local build, a signed manifest rejects unsigned incoming binary.
	_, err = Update(context.Background(), Options{
		BinaryName: "23step",
		APIBase:    ts.URL,
		TargetPath: target,
		GOOS:       "darwin",
		GOARCH:     "arm64",
		InspectMacSignature: func(string) string {
			return "unsigned"
		},
		VerifyMacSignature: func(string) error { return nil },
	})
	if err == nil || !strings.Contains(err.Error(), "refusing unsigned or ad-hoc macOS binary update") {
		t.Fatalf("expected unsigned update rejection when manifest signed=true, got %v", err)
	}

	// 3. Developer ID incoming binary failing strict codesign verify is rejected.
	_, err = Update(context.Background(), Options{
		BinaryName: "23step",
		APIBase:    ts.URL,
		TargetPath: target,
		GOOS:       "darwin",
		GOARCH:     "arm64",
		InspectMacSignature: func(string) string {
			return "developer_id"
		},
		VerifyMacSignature: func(string) error { return errors.New("invalid seal") },
	})
	if err == nil || !strings.Contains(err.Error(), "macOS codesign verification failed") {
		t.Fatalf("expected strict codesign failure, got %v", err)
	}
	gotDisk, _ := os.ReadFile(target)
	if !bytes.Equal(gotDisk, v1) {
		t.Fatal("target binary was modified despite codesign failure")
	}

	// 4. Valid Developer ID + strict codesign verify succeeds and swaps atomically.
	upd, err := Update(context.Background(), Options{
		BinaryName: "23step",
		APIBase:    ts.URL,
		TargetPath: target,
		GOOS:       "darwin",
		GOARCH:     "arm64",
		InspectMacSignature: func(string) string {
			return "developer_id"
		},
		VerifyMacSignature: func(string) error { return nil },
	})
	if err != nil || !upd.Updated {
		t.Fatalf("expected signed macOS update to succeed, upd=%+v err=%v", upd, err)
	}
	gotDisk, _ = os.ReadFile(target)
	if !bytes.Equal(gotDisk, v2) {
		t.Fatal("target binary did not update to v2")
	}
}

func makeTarGzBinary(t *testing.T, name string, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{
		Name: name,
		Mode: 0o755,
		Size: int64(len(data)),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestGitHubReleasesSignedManifestAndTarGzExtraction(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)

	dir := t.TempDir()
	target := filepath.Join(dir, "23step")
	v1 := fakeBinaryPayload("linux", "v0.3.2")
	v2 := fakeBinaryPayload("linux", "v0.3.3")
	if err := os.WriteFile(target, v1, 0o755); err != nil {
		t.Fatal(err)
	}
	v2Tar := makeTarGzBinary(t, "23step", v2)
	v2SHA := shaHex(v2)
	v2TarSHA := shaHex(v2Tar)

	prevVer := Version
	Version = "0.3.2"
	t.Cleanup(func() { Version = prevVer })

	var requested []string
	var tsURL string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requested = append(requested, r.URL.Path)
		manBytes, _ := json.Marshal(Manifest{
			Version: "0.3.3",
			Commit:  "fedcba9",
			Assets: map[string]AssetMeta{
				"23step-linux-amd64": {
					SHA256:        v2SHA,
					ArchiveSHA256: v2TarSHA,
					Size:          int64(len(v2Tar)),
					Version:       "0.3.3",
					Commit:        "fedcba9",
					URL:           tsURL + "/23Step/23step/releases/download/v0.3.3/23step_0.3.3_linux_amd64.tar.gz",
				},
			},
		})
		sigHex := hex.EncodeToString(ed25519.Sign(priv, manBytes)) + "\n"

		switch r.URL.Path {
		case "/23Step/23step/releases/latest/download/manifest.json":
			http.Redirect(w, r, "/23Step/23step/releases/download/v0.3.3/manifest.json", http.StatusFound)
		case "/23Step/23step/releases/download/v0.3.3/manifest.json":
			http.Redirect(w, r, "/cdn/manifest-blob", http.StatusFound)
		case "/cdn/manifest-blob":
			_, _ = w.Write(manBytes)
		case "/23Step/23step/releases/download/v0.3.3/manifest.json.sig":
			http.Redirect(w, r, "/cdn/sig-blob", http.StatusFound)
		case "/cdn/sig-blob":
			_, _ = w.Write([]byte(sigHex))
		case "/23Step/23step/releases/download/v0.3.3/23step_0.3.3_linux_amd64.tar.gz":
			http.Redirect(w, r, "/cdn/cli-tar-blob", http.StatusFound)
		case "/cdn/cli-tar-blob":
			_, _ = w.Write(v2Tar)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)
	tsURL = ts.URL

	upd, err := Update(context.Background(), Options{
		BinaryName:        "23step",
		APIBase:           tsURL + "/23Step/23step/releases/latest/download",
		TargetPath:        target,
		GOOS:              "linux",
		GOARCH:            "amd64",
		ManifestPublicKey: pubHex,
	})
	if err != nil {
		t.Fatalf("GitHub Releases Update failed: %v", err)
	}
	if !upd.Updated || upd.RemoteVersion != "0.3.3" {
		t.Fatalf("unexpected update result: %+v", upd)
	}
	gotDisk, _ := os.ReadFile(target)
	if !bytes.Equal(gotDisk, v2) {
		t.Fatal("extracted binary does not match v2 payload")
	}

	sawPinnedSig := false
	for _, p := range requested {
		if p == "/23Step/23step/releases/download/v0.3.3/manifest.json.sig" {
			sawPinnedSig = true
		}
		if strings.HasSuffix(p, ".sha256") {
			t.Fatalf("unexpected legacy .sha256 sidecar probe on GitHub Releases feed: %s", p)
		}
	}
	if !sawPinnedSig {
		t.Fatalf("expected signature request pinned to resolved v0.3.3 tag; got %v", requested)
	}

	// Semver no-downgrade guard: running 0.3.4 must not downgrade to 0.3.3.
	Version = "0.3.4"
	chk, err := Check(context.Background(), Options{
		BinaryName:        "23step",
		APIBase:           tsURL + "/23Step/23step/releases/latest/download",
		TargetPath:        target,
		GOOS:              "linux",
		GOARCH:            "amd64",
		ManifestPublicKey: pubHex,
	})
	if err != nil {
		t.Fatalf("Check no-downgrade failed: %v", err)
	}
	if chk.UpdateAvailable {
		t.Fatalf("expected no downgrade from 0.3.4 to 0.3.3, got %+v", chk)
	}
}
