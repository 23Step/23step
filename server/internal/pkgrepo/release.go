package pkgrepo

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
)

const desktopEntryTemplate = `[Desktop Entry]
Name=23step Overlay
Comment=Floating desktop HUD for live 23step cloud and local AI coding agents
Exec=/usr/bin/23step-overlay %U
Icon=23step-overlay
Terminal=false
Type=Application
Categories=Development;Utility;
StartupWMClass=23step Overlay
`

// Versions holds normalized package-manager-safe versions derived from a build.
type Versions struct {
	ReleaseID   string // URL-safe monotonic version, e.g. "0.2.0.20261130023000" or "0.3.0"
	DebVersion  string // e.g. "0.2.0.20261130023000+ge6fe93b" or "0.3.0-1"
	RPMVersion  string // e.g. "0.2.0.20261130023000" or "0.3.0"
	RPMRelease  string // e.g. "1.ge6fe93b" or "1"
	BrewVersion string // e.g. "0.2.0.20261130023000" or "0.3.0"
}

var cleanSemverRe = regexp.MustCompile(`^v?([0-9]+\.[0-9]+\.[0-9]+)$`)
var baseSemverRe = regexp.MustCompile(`^v?([0-9]+\.[0-9]+\.[0-9]+)`)

// NormalizeVersions derives monotonic, syntax-valid versions for Homebrew, APT,
// RPM, and immutable release URLs.
func NormalizeVersions(baseVersion, releaseVersion, commit string, now time.Time) Versions {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	now = now.UTC()

	rel := strings.TrimSpace(releaseVersion)
	if m := cleanSemverRe.FindStringSubmatch(rel); m != nil {
		v := m[1]
		return Versions{
			ReleaseID:   v,
			DebVersion:  v + "-1",
			RPMVersion:  v,
			RPMRelease:  "1",
			BrewVersion: v,
		}
	}

	base := "0.2.0"
	for _, cand := range []string{rel, strings.TrimSpace(baseVersion)} {
		if m := baseSemverRe.FindStringSubmatch(cand); m != nil {
			base = m[1]
			break
		}
	}
	shortCommit := sanitizeCommit(commit)
	stamp := now.Format("20060102150405")
	relID := fmt.Sprintf("%s.%s", base, stamp)
	return Versions{
		ReleaseID:   relID,
		DebVersion:  fmt.Sprintf("%s-1.g%s", relID, shortCommit),
		RPMVersion:  relID,
		RPMRelease:  fmt.Sprintf("1.g%s", shortCommit),
		BrewVersion: relID,
	}
}

func sanitizeCommit(c string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(c)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			if b.Len() >= 7 {
				break
			}
		}
	}
	if b.Len() == 0 {
		return "0000000"
	}
	return b.String()
}

// Config controls BuildAll.
type Config struct {
	DistDir         string
	BaseURL         string // e.g. "https://api.23step.com"
	BaseVersion     string // e.g. "0.2.0"
	ReleaseVersion  string // optional explicit semver override, e.g. "0.3.0"
	Commit          string
	ElectronVersion string
	OverlayIconPath string
	GPGSigner       *openpgp.Entity
	Ed25519PrivKey  ed25519.PrivateKey
	HomebrewOutDir  string // defaults to <DistDir>/homebrew
	Now             time.Time
}

// Result summarizes generated release artifacts and signing metadata.
type Result struct {
	Versions        Versions          `json:"versions"`
	ReleaseDir      string            `json:"release_dir"`
	GPGFingerprint  string            `json:"gpg_fingerprint,omitempty"`
	Artifacts       map[string]string `json:"artifacts"` // rel path under releases/<id> -> sha256
	LatestAssets    []string          `json:"latest_assets"`
	HomebrewFormula string            `json:"homebrew_formula,omitempty"`
	HomebrewCask    string            `json:"homebrew_cask,omitempty"`
	AURPackages     []string          `json:"aur_packages,omitempty"`
	NixFlake        string            `json:"nix_flake,omitempty"`
}

// BuildAll generates versioned archives, signed .deb + APT repo, signed .rpm +
// DNF/YUM repo, GPG public keys, signed SHA256SUMS, SPDX SBOM, and pinned
// Homebrew Formula & Cask definitions from built artifacts in cfg.DistDir.
func BuildAll(cfg Config) (*Result, error) {
	if cfg.DistDir == "" {
		return nil, errors.New("DistDir is required")
	}
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if baseURL == "" {
		baseURL = "https://api.23step.com"
	}
	now := cfg.Now.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	vers := NormalizeVersions(cfg.BaseVersion, cfg.ReleaseVersion, cfg.Commit, now)

	relDir := filepath.Join(cfg.DistDir, "releases", vers.ReleaseID)
	if err := os.MkdirAll(relDir, 0o755); err != nil {
		return nil, err
	}
	brewOut := cfg.HomebrewOutDir
	if brewOut == "" {
		brewOut = filepath.Join(cfg.DistDir, "homebrew")
	}

	res := &Result{
		Versions:   vers,
		ReleaseDir: relDir,
		Artifacts:  map[string]string{},
	}

	// 1. Export public GPG key (binary .gpg keyring + ASCII-armored .gpg.asc).
	if cfg.GPGSigner != nil {
		armored, bin, fp, err := ExportPublicKey(cfg.GPGSigner)
		if err != nil {
			return nil, err
		}
		res.GPGFingerprint = fp
		if err := os.WriteFile(filepath.Join(cfg.DistDir, "23step.gpg"), bin, 0o644); err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(cfg.DistDir, "23step.gpg.asc"), []byte(armored), 0o644); err != nil {
			return nil, err
		}
		res.LatestAssets = append(res.LatestAssets, "23step.gpg", "23step.gpg.asc")
	}

	// 2. Build immutable versioned CLI tarballs (23step + 23step-mcp) for Homebrew & direct download.
	cliTarballs := map[string]string{} // "<os>_<arch>" -> sha256
	for _, target := range []struct {
		goos, goarch string
	}{
		{"darwin", "arm64"},
		{"darwin", "amd64"},
		{"linux", "amd64"},
		{"linux", "arm64"},
	} {
		cliPath := filepath.Join(cfg.DistDir, fmt.Sprintf("23step-%s-%s", target.goos, target.goarch))
		if !fileExists(cliPath) {
			continue
		}
		mcpPath := filepath.Join(cfg.DistDir, fmt.Sprintf("23step-mcp-%s-%s", target.goos, target.goarch))
		tarName := fmt.Sprintf("23step_%s_%s_%s.tar.gz", vers.ReleaseID, target.goos, target.goarch)
		tarPath := filepath.Join(relDir, tarName)
		if err := writeCLITarball(tarPath, cliPath, mcpPath, now); err != nil {
			return nil, fmt.Errorf("build %s: %w", tarName, err)
		}
		sum, err := writeFileSHA256Sidecar(tarPath)
		if err != nil {
			return nil, err
		}
		res.Artifacts[tarName] = sum
		cliTarballs[target.goos+"_"+target.goarch] = sum
	}

	// 3. Copy Apple-signed & notarized macOS Overlay zips to immutable versioned release paths.
	overlayZips := map[string]string{} // "arm64"|"amd64" -> sha256
	for _, arch := range []string{"arm64", "amd64"} {
		srcZip := filepath.Join(cfg.DistDir, fmt.Sprintf("23step-overlay-darwin-%s.zip", arch))
		if !fileExists(srcZip) {
			continue
		}
		dstName := fmt.Sprintf("23step-overlay_%s_darwin_%s.zip", vers.ReleaseID, arch)
		dstPath := filepath.Join(relDir, dstName)
		if err := copyFile(srcZip, dstPath, 0o644); err != nil {
			return nil, err
		}
		sum, err := writeFileSHA256Sidecar(dstPath)
		if err != nil {
			return nil, err
		}
		res.Artifacts[dstName] = sum
		overlayZips[arch] = sum
	}

	// 3b. Copy Linux Overlay tarballs to immutable versioned release paths for AUR & archival downloads.
	overlayLinuxTarballs := map[string]string{} // "amd64"|"arm64" -> sha256
	for _, arch := range []string{"amd64", "arm64"} {
		srcTar := filepath.Join(cfg.DistDir, fmt.Sprintf("23step-overlay-linux-%s.tar.gz", arch))
		if !fileExists(srcTar) {
			continue
		}
		dstName := fmt.Sprintf("23step-overlay_%s_linux_%s.tar.gz", vers.ReleaseID, arch)
		dstPath := filepath.Join(relDir, dstName)
		if err := copyFile(srcTar, dstPath, 0o644); err != nil {
			return nil, err
		}
		sum, err := writeFileSHA256Sidecar(dstPath)
		if err != nil {
			return nil, err
		}
		res.Artifacts[dstName] = sum
		overlayLinuxTarballs[arch] = sum
	}

	// 4. Build Linux .deb and .rpm packages for 23step CLI (+ 23step-mcp) and 23step-overlay.
	var (
		builtDebs []*DebBuilt
		builtRPMs []*RPMBuilt
	)

	for _, pair := range []struct {
		goarch  string
		debArch string
		rpmArch string
	}{
		{"amd64", "amd64", "x86_64"},
		{"arm64", "arm64", "aarch64"},
	} {
		cliPath := filepath.Join(cfg.DistDir, "23step-linux-"+pair.goarch)
		if fileExists(cliPath) {
			cliBytes, err := os.ReadFile(cliPath)
			if err != nil {
				return nil, err
			}
			baseFiles := []PackageFile{
				{Path: "/usr/bin/23step", Mode: 0o755, Body: cliBytes},
			}
			mcpPath := filepath.Join(cfg.DistDir, "23step-mcp-linux-"+pair.goarch)
			if fileExists(mcpPath) {
				mcpBytes, err := os.ReadFile(mcpPath)
				if err != nil {
					return nil, err
				}
				baseFiles = append(baseFiles, PackageFile{Path: "/usr/bin/23step-mcp", Mode: 0o755, Body: mcpBytes})
			}

			// .deb for 23step CLI
			debFiles := append([]PackageFile{}, baseFiles...)
			debFiles = append(debFiles,
				PackageFile{Path: "/usr/share/23step", Mode: 0o755, IsDir: true},
				PackageFile{Path: "/usr/share/23step/.package-manager", Mode: 0o644, Body: []byte("apt\n")},
			)
			debPkg, err := BuildDeb(DebSpec{
				Name:    "23step",
				Version: vers.DebVersion,
				Arch:    pair.debArch,
				Summary: "23step CLI, capture daemon, and local MCP server for AI coding agents",
				Description: []string{
					"23step records coding-agent steps, browser captures, and command metadata,",
					"and ships both the 23step CLI and 23step-mcp local MCP server.",
				},
				Files:     debFiles,
				BuildTime: now,
			})
			if err != nil {
				return nil, err
			}
			builtDebs = append(builtDebs, debPkg)

			// Latest & versioned direct .deb copies
			if err := writeDirectPackageCopies(cfg.DistDir, relDir, fmt.Sprintf("23step-linux-%s.deb", pair.goarch), path.Base(debPkg.PoolRelPath), debPkg.RawBytes, res); err != nil {
				return nil, err
			}

			// .rpm for 23step CLI
			rpmFiles := append([]PackageFile{}, baseFiles...)
			rpmFiles = append(rpmFiles,
				PackageFile{Path: "/usr/share/23step", Mode: 0o755, IsDir: true},
				PackageFile{Path: "/usr/share/23step/.package-manager", Mode: 0o644, Body: []byte("rpm\n")},
			)
			rpmPkg, err := BuildRPM(RPMSpec{
				Name:        "23step",
				Version:     vers.RPMVersion,
				Release:     vers.RPMRelease,
				Arch:        pair.rpmArch,
				Summary:     "23step CLI, capture daemon, and local MCP server for AI coding agents",
				Description: "23step records coding-agent steps, browser captures, and command metadata, and ships both the 23step CLI and 23step-mcp local MCP server.",
				Files:       rpmFiles,
				BuildTime:   now,
			}, cfg.GPGSigner)
			if err != nil {
				return nil, err
			}
			builtRPMs = append(builtRPMs, rpmPkg)

			if err := writeDirectPackageCopies(cfg.DistDir, relDir, fmt.Sprintf("23step-linux-%s.rpm", pair.goarch), path.Base(rpmPkg.RelPath), rpmPkg.RawBytes, res); err != nil {
				return nil, err
			}
		}

		// 23step-overlay Linux bundle (.deb and .rpm)
		overlayTar := filepath.Join(cfg.DistDir, fmt.Sprintf("23step-overlay-linux-%s.tar.gz", pair.goarch))
		if fileExists(overlayTar) {
			overlayFiles, iconBytes, err := loadLinuxOverlayFiles(overlayTar, cfg.OverlayIconPath)
			if err != nil {
				return nil, fmt.Errorf("load %s: %w", filepath.Base(overlayTar), err)
			}
			sharedOverlay := append([]PackageFile{}, overlayFiles...)
			sharedOverlay = append(sharedOverlay,
				PackageFile{Path: "/usr/bin/23step-overlay", LinkTarget: "/opt/23step-overlay/23step-overlay"},
				PackageFile{Path: "/usr/share/applications/23step-overlay.desktop", Mode: 0o644, Body: []byte(desktopEntryTemplate)},
			)
			if len(iconBytes) > 0 {
				sharedOverlay = append(sharedOverlay, PackageFile{
					Path: "/usr/share/icons/hicolor/512x512/apps/23step-overlay.png",
					Mode: 0o644,
					Body: iconBytes,
				})
			}

			debOverlayFiles := append([]PackageFile{}, sharedOverlay...)
			debOverlayFiles = append(debOverlayFiles, PackageFile{
				Path: "/opt/23step-overlay/.23step-package-manager",
				Mode: 0o644,
				Body: []byte("apt\n"),
			})
			debOverlay, err := BuildDeb(DebSpec{
				Name:    "23step-overlay",
				Version: vers.DebVersion,
				Arch:    pair.debArch,
				Depends: []string{
					"libgtk-3-0 | libgtk-3-0t64",
					"libnss3",
					"libasound2 | libasound2t64",
					"libgbm1",
					"libxss1",
					"libxtst6",
					"libatk-bridge2.0-0 | libatk-bridge2.0-0t64",
					"libdrm2",
					"libsecret-1-0",
				},
				Summary: "Floating desktop overlay HUD for live 23step cloud and local AI coding agents",
				Description: []string{
					"23step Overlay is a hardened Electron desktop HUD that streams live",
					"coding-agent steps over SSE with OS keyring token encryption.",
				},
				Files:     debOverlayFiles,
				BuildTime: now,
			})
			if err != nil {
				return nil, err
			}
			builtDebs = append(builtDebs, debOverlay)

			if err := writeDirectPackageCopies(cfg.DistDir, relDir, fmt.Sprintf("23step-overlay-linux-%s.deb", pair.goarch), path.Base(debOverlay.PoolRelPath), debOverlay.RawBytes, res); err != nil {
				return nil, err
			}

			rpmOverlayFiles := append([]PackageFile{}, sharedOverlay...)
			rpmOverlayFiles = append(rpmOverlayFiles, PackageFile{
				Path: "/opt/23step-overlay/.23step-package-manager",
				Mode: 0o644,
				Body: []byte("rpm\n"),
			})
			rpmOverlay, err := BuildRPM(RPMSpec{
				Name:        "23step-overlay",
				Version:     vers.RPMVersion,
				Release:     vers.RPMRelease,
				Arch:        pair.rpmArch,
				Requires:    []string{"gtk3", "nss", "libXScrnSaver", "alsa-lib", "libsecret"},
				Summary:     "Floating desktop overlay HUD for live 23step cloud and local AI coding agents",
				Description: "23step Overlay is a hardened Electron desktop HUD that streams live coding-agent steps over SSE with OS keyring token encryption.",
				Files:       rpmOverlayFiles,
				BuildTime:   now,
			}, cfg.GPGSigner)
			if err != nil {
				return nil, err
			}
			builtRPMs = append(builtRPMs, rpmOverlay)

			if err := writeDirectPackageCopies(cfg.DistDir, relDir, fmt.Sprintf("23step-overlay-linux-%s.rpm", pair.goarch), path.Base(rpmOverlay.RelPath), rpmOverlay.RawBytes, res); err != nil {
				return nil, err
			}
		}
	}

	// 5. Write signed APT & RPM repositories.
	if len(builtDebs) > 0 {
		aptRoot := filepath.Join(cfg.DistDir, "apt")
		if err := os.RemoveAll(aptRoot); err != nil {
			return nil, err
		}
		if err := WriteAPTRepo(aptRoot, builtDebs, cfg.GPGSigner, now); err != nil {
			return nil, fmt.Errorf("write APT repo: %w", err)
		}
	}
	if len(builtRPMs) > 0 {
		rpmRoot := filepath.Join(cfg.DistDir, "rpm")
		if err := os.RemoveAll(rpmRoot); err != nil {
			return nil, err
		}
		if err := WriteRPMRepo(rpmRoot, builtRPMs, cfg.GPGSigner, now); err != nil {
			return nil, fmt.Errorf("write RPM repo: %w", err)
		}
	}

	// 6. Write SPDX 2.3 SBOM and signed SHA256SUMS.
	sbomBytes, err := renderSPDXSBOM(baseURL, vers, cfg.Commit, cfg.ElectronVersion, res.Artifacts, now)
	if err != nil {
		return nil, err
	}
	for _, dst := range []string{
		filepath.Join(relDir, "sbom.spdx.json"),
		filepath.Join(cfg.DistDir, "sbom.spdx.json"),
	} {
		if err := os.WriteFile(dst, sbomBytes, 0o644); err != nil {
			return nil, err
		}
	}
	res.LatestAssets = append(res.LatestAssets, "sbom.spdx.json")

	sumsBytes := renderSHA256SUMS(res.Artifacts)
	for _, dst := range []string{
		filepath.Join(relDir, "SHA256SUMS"),
		filepath.Join(cfg.DistDir, "SHA256SUMS"),
	} {
		if err := os.WriteFile(dst, sumsBytes, 0o644); err != nil {
			return nil, err
		}
	}
	res.LatestAssets = append(res.LatestAssets, "SHA256SUMS")

	if cfg.GPGSigner != nil {
		ascSig, err := ArmoredDetachSign(cfg.GPGSigner, sumsBytes)
		if err != nil {
			return nil, fmt.Errorf("sign SHA256SUMS.asc: %w", err)
		}
		for _, dst := range []string{
			filepath.Join(relDir, "SHA256SUMS.asc"),
			filepath.Join(cfg.DistDir, "SHA256SUMS.asc"),
		} {
			if err := os.WriteFile(dst, ascSig, 0o644); err != nil {
				return nil, err
			}
		}
		res.LatestAssets = append(res.LatestAssets, "SHA256SUMS.asc")
	}
	if len(cfg.Ed25519PrivKey) == ed25519.PrivateKeySize {
		sigHex := hex.EncodeToString(ed25519.Sign(cfg.Ed25519PrivKey, sumsBytes)) + "\n"
		for _, dst := range []string{
			filepath.Join(relDir, "SHA256SUMS.sig"),
			filepath.Join(cfg.DistDir, "SHA256SUMS.sig"),
		} {
			if err := os.WriteFile(dst, []byte(sigHex), 0o644); err != nil {
				return nil, err
			}
		}
		res.LatestAssets = append(res.LatestAssets, "SHA256SUMS.sig")
	}

	// 7. Render pinned Homebrew Formula (Formula/step23.rb + Aliases/23step) & Cask (Casks/23step-overlay.rb).
	// Ruby class names cannot start with a digit, so Homebrew taps use Formula/step23.rb
	// with Aliases/23step -> ../Formula/step23.rb (matching core's sevenzip -> 7zip pattern)
	// so both `brew install 23step/tap/23step` and `brew install 23step/tap/step23` work seamlessly.
	if len(cliTarballs) > 0 {
		formula := RenderHomebrewFormula(baseURL, vers.BrewVersion, vers.ReleaseID, cliTarballs)
		formulaPath := filepath.Join(brewOut, "Formula", "step23.rb")
		if err := os.MkdirAll(filepath.Dir(formulaPath), 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(formulaPath, []byte(formula), 0o644); err != nil {
			return nil, err
		}
		aliasDir := filepath.Join(brewOut, "Aliases")
		if err := os.MkdirAll(aliasDir, 0o755); err != nil {
			return nil, err
		}
		aliasPath := filepath.Join(aliasDir, "23step")
		_ = os.Remove(aliasPath)
		if err := os.Symlink("../Formula/step23.rb", aliasPath); err != nil {
			return nil, err
		}
		res.HomebrewFormula = formulaPath
	}
	if overlayZips["arm64"] != "" && overlayZips["amd64"] != "" {
		cask := RenderHomebrewCask(baseURL, vers.BrewVersion, vers.ReleaseID, overlayZips["arm64"], overlayZips["amd64"])
		caskPath := filepath.Join(brewOut, "Casks", "23step-overlay.rb")
		if err := os.MkdirAll(filepath.Dir(caskPath), 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(caskPath, []byte(cask), 0o644); err != nil {
			return nil, err
		}
		res.HomebrewCask = caskPath
	}

	// 8. Render pinned Arch Linux AUR (PKGBUILD + .SRCINFO) and Nix flake (`flake.nix`).
	if cliTarballs["linux_amd64"] != "" || cliTarballs["linux_arm64"] != "" {
		aurDir := filepath.Join(cfg.DistDir, "aur", "23step-bin")
		if err := os.MkdirAll(aurDir, 0o755); err != nil {
			return nil, err
		}
		pb, si := RenderAURCLIDefs(baseURL, vers.BrewVersion, vers.ReleaseID, cliTarballs["linux_amd64"], cliTarballs["linux_arm64"])
		if err := os.WriteFile(filepath.Join(aurDir, "PKGBUILD"), []byte(pb), 0o644); err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(aurDir, ".SRCINFO"), []byte(si), 0o644); err != nil {
			return nil, err
		}
		res.AURPackages = append(res.AURPackages, aurDir)
	}
	if overlayLinuxTarballs["amd64"] != "" || overlayLinuxTarballs["arm64"] != "" {
		aurDir := filepath.Join(cfg.DistDir, "aur", "23step-overlay-bin")
		if err := os.MkdirAll(aurDir, 0o755); err != nil {
			return nil, err
		}
		pb, si := RenderAUROverlayDefs(baseURL, vers.BrewVersion, vers.ReleaseID, overlayLinuxTarballs["amd64"], overlayLinuxTarballs["arm64"])
		if err := os.WriteFile(filepath.Join(aurDir, "PKGBUILD"), []byte(pb), 0o644); err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(aurDir, ".SRCINFO"), []byte(si), 0o644); err != nil {
			return nil, err
		}
		res.AURPackages = append(res.AURPackages, aurDir)
	}
	if len(cliTarballs) > 0 {
		nixDir := filepath.Join(cfg.DistDir, "nix")
		if err := os.MkdirAll(nixDir, 0o755); err != nil {
			return nil, err
		}
		flakePath := filepath.Join(nixDir, "flake.nix")
		flake := RenderNixFlake(baseURL, vers.BrewVersion, vers.ReleaseID, cliTarballs)
		if err := os.WriteFile(flakePath, []byte(flake), 0o644); err != nil {
			return nil, err
		}
		res.NixFlake = flakePath
	}

	return res, nil
}

func writeDirectPackageCopies(distDir, relDir, latestName, versionedName string, raw []byte, res *Result) error {
	latestPath := filepath.Join(distDir, latestName)
	if err := os.WriteFile(latestPath, raw, 0o644); err != nil {
		return err
	}
	if _, err := writeFileSHA256Sidecar(latestPath); err != nil {
		return err
	}
	res.LatestAssets = append(res.LatestAssets, latestName, latestName+".sha256")

	verPath := filepath.Join(relDir, versionedName)
	if err := os.WriteFile(verPath, raw, 0o644); err != nil {
		return err
	}
	sum, err := writeFileSHA256Sidecar(verPath)
	if err != nil {
		return err
	}
	res.Artifacts[versionedName] = sum
	return nil
}

func writeCLITarball(outPath, cliPath, mcpPath string, now time.Time) error {
	var buf bytes.Buffer
	gz, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return err
	}
	tw := tar.NewWriter(gz)
	addBin := func(src, name string) error {
		data, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		if err := tw.WriteHeader(&tar.Header{
			Name:     name,
			Typeflag: tar.TypeReg,
			Mode:     0o755,
			Size:     int64(len(data)),
			ModTime:  now,
		}); err != nil {
			return err
		}
		_, err = tw.Write(data)
		return err
	}
	if err := addBin(cliPath, "23step"); err != nil {
		return err
	}
	if fileExists(mcpPath) {
		if err := addBin(mcpPath, "23step-mcp"); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	if err := gz.Close(); err != nil {
		return err
	}
	return os.WriteFile(outPath, buf.Bytes(), 0o644)
}

func loadLinuxOverlayFiles(tarGzPath, fallbackIconPath string) ([]PackageFile, []byte, error) {
	f, err := os.Open(tarGzPath)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return nil, nil, err
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	var (
		files     []PackageFile
		iconBytes []byte
		seenDirs  = map[string]bool{}
	)
	ensureDir := func(p string) {
		p = path.Clean("/" + p)
		if p == "/" || seenDirs[p] {
			return
		}
		seenDirs[p] = true
		files = append(files, PackageFile{Path: p, Mode: 0o755, IsDir: true})
	}
	ensureDir("/opt/23step-overlay")

	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, err
		}
		clean := strings.TrimPrefix(path.Clean("/"+hdr.Name), "/")
		if clean == "" || clean == "." {
			continue
		}
		// Expect paths like "23step-overlay/..." -> map to "/opt/23step-overlay/...".
		if clean == "23step-overlay" {
			continue
		}
		rel := strings.TrimPrefix(clean, "23step-overlay/")
		if rel == "" || strings.HasPrefix(rel, "..") {
			continue
		}
		targetPath := path.Join("/opt/23step-overlay", rel)
		switch hdr.Typeflag {
		case tar.TypeDir:
			ensureDir(targetPath)
		case tar.TypeSymlink:
			files = append(files, PackageFile{
				Path:       targetPath,
				LinkTarget: hdr.Linkname,
			})
		case tar.TypeReg, tar.TypeRegA:
			body, err := io.ReadAll(tr)
			if err != nil {
				return nil, nil, err
			}
			mode := hdr.Mode & 0o7777
			if mode == 0 {
				mode = 0o644
			}
			files = append(files, PackageFile{
				Path: targetPath,
				Mode: mode,
				Body: body,
			})
			if rel == "icon.png" && len(body) > 0 {
				iconBytes = body
			}
		}
	}

	if len(iconBytes) == 0 && fallbackIconPath != "" && fileExists(fallbackIconPath) {
		if b, err := os.ReadFile(fallbackIconPath); err == nil {
			iconBytes = b
		}
	}
	return files, iconBytes, nil
}

// RenderHomebrewFormula produces a pinned Formula/step23.rb (aliased as 23step
// via Aliases/23step) supporting macOS (arm64 + amd64) and Linux (amd64 + arm64).
func RenderHomebrewFormula(baseURL, version, releaseID string, shaByTarget map[string]string) string {
	baseURL = strings.TrimRight(baseURL, "/")
	var b strings.Builder

	b.WriteString("class Step23 < Formula\n")
	b.WriteString("  desc \"CLI, browser/X11 capture daemon, and local MCP server for 23step\"\n")
	b.WriteString("  homepage \"https://23step.com\"\n")
	fmt.Fprintf(&b, "  version %q\n\n", version)

	hasDarwin := shaByTarget["darwin_arm64"] != "" || shaByTarget["darwin_amd64"] != ""
	hasLinux := shaByTarget["linux_arm64"] != "" || shaByTarget["linux_amd64"] != ""

	if hasDarwin {
		b.WriteString("  on_macos do\n")
		if sha := shaByTarget["darwin_arm64"]; sha != "" {
			b.WriteString("    if Hardware::CPU.arm?\n")
			fmt.Fprintf(&b, "      url \"%s/dist/releases/%s/23step_%s_darwin_arm64.tar.gz\"\n", baseURL, releaseID, releaseID)
			fmt.Fprintf(&b, "      sha256 %q\n", sha)
			b.WriteString("    end\n")
		}
		if sha := shaByTarget["darwin_amd64"]; sha != "" {
			b.WriteString("    if Hardware::CPU.intel?\n")
			fmt.Fprintf(&b, "      url \"%s/dist/releases/%s/23step_%s_darwin_amd64.tar.gz\"\n", baseURL, releaseID, releaseID)
			fmt.Fprintf(&b, "      sha256 %q\n", sha)
			b.WriteString("    end\n")
		}
		b.WriteString("  end\n\n")
	}

	if hasLinux {
		b.WriteString("  on_linux do\n")
		if sha := shaByTarget["linux_arm64"]; sha != "" {
			b.WriteString("    if Hardware::CPU.arm? && Hardware::CPU.is_64_bit?\n")
			fmt.Fprintf(&b, "      url \"%s/dist/releases/%s/23step_%s_linux_arm64.tar.gz\"\n", baseURL, releaseID, releaseID)
			fmt.Fprintf(&b, "      sha256 %q\n", sha)
			b.WriteString("    end\n")
		}
		if sha := shaByTarget["linux_amd64"]; sha != "" {
			b.WriteString("    if Hardware::CPU.intel? && Hardware::CPU.is_64_bit?\n")
			fmt.Fprintf(&b, "      url \"%s/dist/releases/%s/23step_%s_linux_amd64.tar.gz\"\n", baseURL, releaseID, releaseID)
			fmt.Fprintf(&b, "      sha256 %q\n", sha)
			b.WriteString("    end\n")
		}
		b.WriteString("  end\n\n")
	}

	b.WriteString("  def install\n")
	b.WriteString("    bin.install \"23step\"\n")
	b.WriteString("    bin.install \"23step-mcp\" if File.exist?(\"23step-mcp\")\n")
	b.WriteString("  end\n\n")
	b.WriteString("  test do\n")
	b.WriteString("    assert_match \"23step\", shell_output(\"#{bin}/23step --version\")\n")
	b.WriteString("    assert_match \"23step-mcp\", shell_output(\"#{bin}/23step-mcp --version\") if File.exist?(\"#{bin}/23step-mcp\")\n")
	b.WriteString("  end\n")
	b.WriteString("end\n")
	return b.String()
}

// RenderHomebrewCask produces a pinned Casks/23step-overlay.rb pointing to
// immutable, Apple Developer ID-signed and notarized macOS Overlay zips.
func RenderHomebrewCask(baseURL, version, releaseID, armSHA, intelSHA string) string {
	baseURL = strings.TrimRight(baseURL, "/")
	urlVer := releaseID
	if urlVer == "" || urlVer == version {
		urlVer = "#{version}"
	}
	var b strings.Builder
	b.WriteString("cask \"23step-overlay\" do\n")
	b.WriteString("  arch arm: \"arm64\", intel: \"amd64\"\n\n")
	fmt.Fprintf(&b, "  version %q\n", version)
	fmt.Fprintf(&b, "  sha256 arm:   %q,\n", armSHA)
	fmt.Fprintf(&b, "         intel: %q\n\n", intelSHA)
	fmt.Fprintf(&b, "  url \"%s/dist/releases/%s/23step-overlay_%s_darwin_#{arch}.zip\"\n", baseURL, urlVer, urlVer)
	b.WriteString("  name \"23step Overlay\"\n")
	b.WriteString("  desc \"Floating desktop HUD for live 23step cloud and local AI coding agents\"\n")
	b.WriteString("  homepage \"https://23step.com/getting-started/desktop-overlay\"\n\n")
	b.WriteString("  livecheck do\n")
	fmt.Fprintf(&b, "    url \"%s/dist/manifest.json\"\n", baseURL)
	b.WriteString("    strategy :json do |json|\n")
	b.WriteString("      json[\"release_id\"]\n")
	b.WriteString("    end\n")
	b.WriteString("  end\n\n")
	b.WriteString("  auto_updates true\n")
	b.WriteString("  depends_on macos: :ventura\n\n")
	b.WriteString("  app \"23step Overlay.app\"\n\n")
	b.WriteString("  zap trash: [\n")
	b.WriteString("    \"~/Library/Application Support/23step-desktop-overlay\",\n")
	b.WriteString("    \"~/Library/Preferences/com.23step.overlay.plist\",\n")
	b.WriteString("    \"~/Library/Saved Application State/com.23step.overlay.savedState\",\n")
	b.WriteString("  ]\n")
	b.WriteString("end\n")
	return b.String()
}

func renderSHA256SUMS(artifacts map[string]string) []byte {
	names := make([]string, 0, len(artifacts))
	for name := range artifacts {
		names = append(names, name)
	}
	sort.Strings(names)
	var b strings.Builder
	for _, name := range names {
		fmt.Fprintf(&b, "%s  %s\n", artifacts[name], name)
	}
	return []byte(b.String())
}

func renderSPDXSBOM(baseURL string, vers Versions, commit, electronVersion string, artifacts map[string]string, now time.Time) ([]byte, error) {
	baseURL = strings.TrimRight(baseURL, "/")
	names := make([]string, 0, len(artifacts))
	for name := range artifacts {
		names = append(names, name)
	}
	sort.Strings(names)

	type spdxChecksum struct {
		Algorithm     string `json:"algorithm"`
		ChecksumValue string `json:"checksumValue"`
	}
	type spdxPackage struct {
		Name             string         `json:"name"`
		SPDXID           string         `json:"SPDXID"`
		VersionInfo      string         `json:"versionInfo"`
		DownloadLocation string         `json:"downloadLocation"`
		FilesAnalyzed    bool           `json:"filesAnalyzed"`
		Supplier         string         `json:"supplier"`
		Checksums        []spdxChecksum `json:"checksums,omitempty"`
		Comment          string         `json:"comment,omitempty"`
	}
	pkgs := make([]spdxPackage, 0, len(names)+1)
	for i, name := range names {
		pkgs = append(pkgs, spdxPackage{
			Name:             name,
			SPDXID:           fmt.Sprintf("SPDXRef-Artifact-%d", i+1),
			VersionInfo:      vers.ReleaseID,
			DownloadLocation: fmt.Sprintf("%s/dist/releases/%s/%s", baseURL, vers.ReleaseID, name),
			FilesAnalyzed:    false,
			Supplier:         "Organization: 23step",
			Checksums: []spdxChecksum{
				{Algorithm: "SHA256", ChecksumValue: artifacts[name]},
			},
			Comment: fmt.Sprintf("commit=%s", commit),
		})
	}
	if electronVersion != "" {
		pkgs = append(pkgs, spdxPackage{
			Name:             "electron",
			SPDXID:           "SPDXRef-Runtime-Electron",
			VersionInfo:      electronVersion,
			DownloadLocation: fmt.Sprintf("https://github.com/electron/electron/releases/tag/v%s", electronVersion),
			FilesAnalyzed:    false,
			Supplier:         "Organization: OpenJS Foundation",
		})
	}

	doc := map[string]any{
		"spdxVersion":       "SPDX-2.3",
		"dataLicense":       "CC0-1.0",
		"SPDXID":            "SPDXRef-DOCUMENT",
		"name":              fmt.Sprintf("23step-%s", vers.ReleaseID),
		"documentNamespace": fmt.Sprintf("https://23step.com/spdx/%s", vers.ReleaseID),
		"creationInfo": map[string]any{
			"created":  now.UTC().Format(time.RFC3339),
			"creators": []string{"Tool: 23step-pkgrepo", "Organization: 23step"},
		},
		"packages": pkgs,
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}

// ParseEd25519PrivateKey parses a 32-byte seed or 64-byte Ed25519 private key in hex or base64.
func ParseEd25519PrivateKey(raw string) (ed25519.PrivateKey, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, errors.New("empty Ed25519 private key")
	}
	var b []byte
	if dec, err := hex.DecodeString(s); err == nil && (len(dec) == ed25519.SeedSize || len(dec) == ed25519.PrivateKeySize) {
		b = dec
	} else if dec, err := base64.StdEncoding.DecodeString(s); err == nil && (len(dec) == ed25519.SeedSize || len(dec) == ed25519.PrivateKeySize) {
		b = dec
	} else {
		return nil, errors.New("invalid Ed25519 private key encoding")
	}
	if len(b) == ed25519.SeedSize {
		return ed25519.NewKeyFromSeed(b), nil
	}
	return ed25519.PrivateKey(b), nil
}

func writeFileSHA256Sidecar(filePath string) (string, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	sum := hex.EncodeToString(h.Sum(nil))
	if err := os.WriteFile(filePath+".sha256", []byte(fmt.Sprintf("%s  %s\n", sum, filepath.Base(filePath))), 0o644); err != nil {
		return "", err
	}
	return sum, nil
}

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}
