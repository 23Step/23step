package pkgrepo

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNormalizeVersions(t *testing.T) {
	now := time.Date(2026, 11, 30, 2, 30, 45, 0, time.UTC)

	clean := NormalizeVersions("0.2.0", "v0.3.0", "abcdef1", now)
	if clean.ReleaseID != "0.3.0" || clean.DebVersion != "0.3.0-1" || clean.RPMVersion != "0.3.0" || clean.RPMRelease != "1" || clean.BrewVersion != "0.3.0" {
		t.Fatalf("unexpected clean semver normalization: %+v", clean)
	}

	cont := NormalizeVersions("0.2.0", "0.2.0+e6fe93b", "e6fe93b", now)
	if cont.ReleaseID != "0.2.0.20261130023045" {
		t.Fatalf("expected monotonic release id, got %q", cont.ReleaseID)
	}
	if cont.DebVersion != "0.2.0.20261130023045-1.ge6fe93b" {
		t.Fatalf("unexpected deb version: %q", cont.DebVersion)
	}
	if cont.RPMVersion != "0.2.0.20261130023045" || cont.RPMRelease != "1.ge6fe93b" {
		t.Fatalf("unexpected rpm version/release: %+v", cont)
	}
	if strings.Contains(cont.ReleaseID, "+") {
		t.Fatalf("release id must be URL-safe without '+': %q", cont.ReleaseID)
	}
}

func TestBuildAllGeneratesSignedReposHomebrewAndSBOM(t *testing.T) {
	tmp := t.TempDir()
	dist := filepath.Join(tmp, "dist")
	if err := os.MkdirAll(dist, 0o755); err != nil {
		t.Fatal(err)
	}

	// Synthetic ELF / Mach-O binaries for all 4 targets.
	elf := append([]byte{0x7f, 'E', 'L', 'F'}, []byte("fake-elf-binary-payload")...)
	macho := append([]byte{0xcf, 0xfa, 0xed, 0xfe}, []byte("fake-macho-binary-payload")...)
	for _, item := range []struct {
		name string
		data []byte
	}{
		{"23step-linux-amd64", elf},
		{"23step-linux-arm64", elf},
		{"23step-mcp-linux-amd64", elf},
		{"23step-mcp-linux-arm64", elf},
		{"23step-darwin-arm64", macho},
		{"23step-darwin-amd64", macho},
		{"23step-mcp-darwin-arm64", macho},
		{"23step-mcp-darwin-amd64", macho},
		{"23step-overlay-darwin-arm64.zip", []byte("PK\x03\x04fake-arm64-zip")},
		{"23step-overlay-darwin-amd64.zip", []byte("PK\x03\x04fake-amd64-zip")},
	} {
		if err := os.WriteFile(filepath.Join(dist, item.name), item.data, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// Synthetic Linux overlay tar.gz bundles.
	for _, arch := range []string{"amd64", "arm64"} {
		writeSyntheticOverlayTarGz(t, filepath.Join(dist, "23step-overlay-linux-"+arch+".tar.gz"))
	}

	// Generate fresh OpenPGP & Ed25519 signing keys.
	privAsc, _, _, fp, err := GenerateSigningKey("23step Test Key", "", "test@23step.com")
	if err != nil {
		t.Fatalf("GenerateSigningKey: %v", err)
	}
	entity, err := LoadSigningKey(privAsc, "")
	if err != nil {
		t.Fatalf("LoadSigningKey: %v", err)
	}
	edPub, edPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 11, 30, 3, 0, 0, 0, time.UTC)
	res, err := BuildAll(Config{
		DistDir:         dist,
		BaseURL:         "https://api.23step.com",
		BaseVersion:     "0.2.0",
		ReleaseVersion:  "0.3.0",
		Commit:          "e6fe93b",
		ElectronVersion: "35.7.5",
		GPGSigner:       entity,
		Ed25519PrivKey:  edPriv,
		Now:             now,
	})
	if err != nil {
		t.Fatalf("BuildAll: %v", err)
	}
	if res.GPGFingerprint != fp {
		t.Fatalf("fingerprint mismatch: got %q want %q", res.GPGFingerprint, fp)
	}

	// 1. Verify APT repository signatures (InRelease clearsign + Release.gpg detached).
	releaseBytes, err := os.ReadFile(filepath.Join(dist, "apt", "dists", "stable", "Release"))
	if err != nil {
		t.Fatal(err)
	}
	releaseSig, err := os.ReadFile(filepath.Join(dist, "apt", "dists", "stable", "Release.gpg"))
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyArmoredDetached(entity, releaseBytes, releaseSig); err != nil {
		t.Fatalf("APT Release.gpg verification failed: %v", err)
	}
	inReleaseBytes, err := os.ReadFile(filepath.Join(dist, "apt", "dists", "stable", "InRelease"))
	if err != nil {
		t.Fatal(err)
	}
	clearPlain, err := VerifyClearsigned(entity, inReleaseBytes)
	if err != nil {
		t.Fatalf("APT InRelease verification failed: %v", err)
	}
	if !strings.Contains(string(clearPlain), "Suite: stable") || !strings.Contains(string(clearPlain), "main/binary-amd64/Packages") {
		t.Fatalf("unexpected APT Release content:\n%s", string(clearPlain))
	}
	pkgsAmd64, err := os.ReadFile(filepath.Join(dist, "apt", "dists", "stable", "main", "binary-amd64", "Packages"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(pkgsAmd64), "Package: 23step\n") || !strings.Contains(string(pkgsAmd64), "Package: 23step-overlay\n") {
		t.Fatalf("missing packages in APT amd64 index:\n%s", string(pkgsAmd64))
	}

	// 2. Verify RPM repository metadata + repomd.xml.asc signature.
	repomdBytes, err := os.ReadFile(filepath.Join(dist, "rpm", "repodata", "repomd.xml"))
	if err != nil {
		t.Fatal(err)
	}
	repomdSig, err := os.ReadFile(filepath.Join(dist, "rpm", "repodata", "repomd.xml.asc"))
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyArmoredDetached(entity, repomdBytes, repomdSig); err != nil {
		t.Fatalf("RPM repomd.xml.asc verification failed: %v", err)
	}
	var xmlCheck any
	if err := xml.Unmarshal(repomdBytes, &xmlCheck); err != nil {
		t.Fatalf("invalid repomd.xml: %v", err)
	}
	// Verify every generated .rpm parses with valid RPM lead & header range.
	for _, arch := range []string{"amd64", "arm64"} {
		for _, pkg := range []string{"23step", "23step-overlay"} {
			rpmBytes, err := os.ReadFile(filepath.Join(dist, pkg+"-linux-"+arch+".rpm"))
			if err != nil {
				t.Fatalf("missing latest rpm %s/%s: %v", pkg, arch, err)
			}
			start, end, err := ExtractRPMHeaderRange(rpmBytes)
			if err != nil || start <= 96 || end <= start {
				t.Fatalf("invalid rpm header range for %s/%s: start=%d end=%d err=%v", pkg, arch, start, end, err)
			}
		}
	}

	// 3. Verify SHA256SUMS + OpenPGP (.asc) + Ed25519 (.sig).
	sumsBytes, err := os.ReadFile(filepath.Join(dist, "releases", "0.3.0", "SHA256SUMS"))
	if err != nil {
		t.Fatal(err)
	}
	sumsAsc, err := os.ReadFile(filepath.Join(dist, "releases", "0.3.0", "SHA256SUMS.asc"))
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyArmoredDetached(entity, sumsBytes, sumsAsc); err != nil {
		t.Fatalf("SHA256SUMS.asc verification failed: %v", err)
	}
	sumsSigHex, err := os.ReadFile(filepath.Join(dist, "releases", "0.3.0", "SHA256SUMS.sig"))
	if err != nil {
		t.Fatal(err)
	}
	sigBytes, err := hex.DecodeString(strings.TrimSpace(string(sumsSigHex)))
	if err != nil || !ed25519.Verify(edPub, sumsBytes, sigBytes) {
		t.Fatalf("SHA256SUMS.sig Ed25519 verification failed")
	}

	// 4. Verify SPDX 2.3 SBOM JSON.
	sbomBytes, err := os.ReadFile(filepath.Join(dist, "releases", "0.3.0", "sbom.spdx.json"))
	if err != nil {
		t.Fatal(err)
	}
	var sbomDoc map[string]any
	if err := json.Unmarshal(sbomBytes, &sbomDoc); err != nil {
		t.Fatalf("invalid sbom JSON: %v", err)
	}
	if sbomDoc["spdxVersion"] != "SPDX-2.3" {
		t.Fatalf("unexpected spdxVersion: %v", sbomDoc["spdxVersion"])
	}

	// 5. Verify Homebrew Formula + Alias + Cask contain pinned versions & sha256s (no :no_check).
	formulaBytes, err := os.ReadFile(filepath.Join(dist, "homebrew", "Formula", "step23.rb"))
	if err != nil {
		t.Fatal(err)
	}
	formula := string(formulaBytes)
	if !strings.Contains(formula, "class Step23 < Formula") ||
		!strings.Contains(formula, `version "0.3.0"`) ||
		!strings.Contains(formula, "23step_0.3.0_darwin_arm64.tar.gz") ||
		!strings.Contains(formula, "23step_0.3.0_linux_amd64.tar.gz") ||
		strings.Contains(formula, ":no_check") {
		t.Fatalf("unexpected Homebrew formula:\n%s", formula)
	}
	aliasTarget, err := os.Readlink(filepath.Join(dist, "homebrew", "Aliases", "23step"))
	if err != nil || aliasTarget != "../Formula/step23.rb" {
		t.Fatalf("unexpected Aliases/23step symlink: %q (%v)", aliasTarget, err)
	}

	caskBytes, err := os.ReadFile(filepath.Join(dist, "homebrew", "Casks", "23step-overlay.rb"))
	if err != nil {
		t.Fatal(err)
	}
	cask := string(caskBytes)
	if !strings.Contains(cask, `version "0.3.0"`) ||
		!strings.Contains(cask, "auto_updates true") ||
		!strings.Contains(cask, "releases/#{version}/23step-overlay_#{version}_darwin_#{arch}.zip") ||
		!strings.Contains(cask, "livecheck do") ||
		!strings.Contains(cask, `json["release_id"]`) ||
		!strings.Contains(cask, "depends_on macos: :ventura") ||
		strings.Contains(cask, ":no_check") {
		t.Fatalf("unexpected Homebrew cask:\n%s", cask)
	}

	// 6. Verify Arch Linux AUR PKGBUILD + .SRCINFO and Nix flake.nix.
	aurCLI, err := os.ReadFile(filepath.Join(dist, "aur", "23step-bin", "PKGBUILD"))
	if err != nil {
		t.Fatal(err)
	}
	aurCLISrcInfo, err := os.ReadFile(filepath.Join(dist, "aur", "23step-bin", ".SRCINFO"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(aurCLI), "pkgname=23step-bin") ||
		!strings.Contains(string(aurCLI), "23step_0.3.0_linux_amd64.tar.gz") ||
		!strings.Contains(string(aurCLI), "23step_0.3.0_linux_arm64.tar.gz") ||
		!strings.Contains(string(aurCLISrcInfo), "pkgbase = 23step-bin") {
		t.Fatalf("unexpected AUR 23step-bin output:\n%s\n---\n%s", string(aurCLI), string(aurCLISrcInfo))
	}
	aurOverlay, err := os.ReadFile(filepath.Join(dist, "aur", "23step-overlay-bin", "PKGBUILD"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(aurOverlay), "pkgname=23step-overlay-bin") ||
		!strings.Contains(string(aurOverlay), "23step-overlay_0.3.0_linux_amd64.tar.gz") {
		t.Fatalf("unexpected AUR 23step-overlay-bin output:\n%s", string(aurOverlay))
	}
	nixFlake, err := os.ReadFile(filepath.Join(dist, "nix", "flake.nix"))
	if err != nil {
		t.Fatal(err)
	}
	flakeStr := string(nixFlake)
	if !strings.Contains(flakeStr, `"aarch64-darwin"`) ||
		!strings.Contains(flakeStr, `"x86_64-linux"`) ||
		!strings.Contains(flakeStr, `hash = "sha256-`) ||
		!strings.Contains(flakeStr, "23step_0.3.0_darwin_arm64.tar.gz") {
		t.Fatalf("unexpected Nix flake.nix:\n%s", flakeStr)
	}
}

func writeSyntheticOverlayTarGz(t *testing.T, outPath string) {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	files := []struct {
		name string
		mode int64
		body []byte
	}{
		{"23step-overlay/23step-overlay", 0o755, []byte{0x7f, 'E', 'L', 'F', 1, 2, 3}},
		{"23step-overlay/resources/app.asar", 0o644, []byte("asar-bytes")},
		{"23step-overlay/icon.png", 0o644, []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}},
	}
	for _, f := range files {
		if err := tw.WriteHeader(&tar.Header{
			Name:     f.name,
			Typeflag: tar.TypeReg,
			Mode:     f.mode,
			Size:     int64(len(f.body)),
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(f.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outPath, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}
