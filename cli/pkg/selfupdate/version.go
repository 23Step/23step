package selfupdate

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

// Build metadata stamped via -ldflags "-X github.com/23Step/23step/cli/pkg/selfupdate.Version=...".
var (
	Version           = "dev"
	Commit            = "unknown"
	BuiltAt           = ""
	DefaultUpdateURL  = "https://github.com/23Step/23step/releases/latest/download"
	DefaultAPI        = "https://api.23step.com"
	ManifestPublicKey = ""
	AppleTeamID       = "2879R39WBH"
	ManagedBy         = ""
)

// Info describes the running binary.
type Info struct {
	Binary            string `json:"binary"`
	Version           string `json:"version"`
	Commit            string `json:"commit"`
	BuiltAt           string `json:"built_at,omitempty"`
	OS                string `json:"os"`
	Arch              string `json:"arch"`
	Asset             string `json:"asset,omitempty"`
	Executable        string `json:"executable,omitempty"`
	SHA256            string `json:"sha256,omitempty"`
	ManagedBy         string `json:"managed_by,omitempty"`
	ManifestKeyPinned bool   `json:"manifest_key_pinned,omitempty"`
}

var (
	selfHashOnce sync.Once
	selfHashVal  string
	selfPathVal  string
)

// ExecutablePath returns the resolved path to the current binary when available.
func ExecutablePath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if resolved, rerr := filepath.EvalSymlinks(exe); rerr == nil && resolved != "" {
		return resolved, nil
	}
	return exe, nil
}

// SelfSHA256 returns the hex-encoded SHA-256 digest of the running executable.
func SelfSHA256() string {
	selfHashOnce.Do(func() {
		p, err := ExecutablePath()
		if err != nil {
			return
		}
		selfPathVal = p
		selfHashVal, _ = FileSHA256(p)
	})
	return selfHashVal
}

// FileSHA256 computes the lowercase hex SHA-256 of path.
func FileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// DistAssetName returns the /dist/<name> object name for a binary on goos/goarch.
func DistAssetName(binaryName, goos, goarch string) (string, bool) {
	switch binaryName {
	case "23step", "23step-mcp":
	default:
		return "", false
	}
	switch goos {
	case "linux", "darwin", "windows":
	default:
		return "", false
	}
	switch goarch {
	case "amd64", "arm64":
	default:
		return "", false
	}
	name := binaryName + "-" + goos + "-" + goarch
	if goos == "windows" {
		name += ".exe"
	}
	return name, true
}

const defaultLinuxPackageMarker = "/usr/share/23step/.package-manager"

// DetectPackageManager returns the package manager owning exePath ("homebrew",
// "apt", "rpm", "system") or "" for standalone user-writable installations.
func DetectPackageManager(exePath string) string {
	return DetectPackageManagerWithMarker(exePath, defaultLinuxPackageMarker)
}

// DetectPackageManagerWithMarker behaves like DetectPackageManager using a
// caller-supplied marker path for testing.
func DetectPackageManagerWithMarker(exePath, markerPath string) string {
	if s := strings.ToLower(strings.TrimSpace(ManagedBy)); s != "" {
		return s
	}
	if exePath == "" {
		return ""
	}
	resolved := exePath
	if eval, err := filepath.EvalSymlinks(exePath); err == nil && eval != "" {
		resolved = eval
	}
	norm := filepath.ToSlash(filepath.Clean(resolved))
	if strings.Contains(norm, "/Cellar/") ||
		strings.Contains(norm, "/homebrew/opt/") ||
		strings.Contains(norm, "/linuxbrew/opt/") {
		return "homebrew"
	}
	if strings.HasPrefix(norm, "/nix/store/") {
		return "nix"
	}
	if strings.Contains(norm, "/uv/tools/") {
		return "uv"
	}
	if strings.Contains(norm, "/pipx/venvs/") {
		return "pipx"
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(filepath.Dir(resolved)), "pyvenv.cfg")); err == nil {
		return "pip"
	}
	if strings.HasPrefix(norm, "/usr/bin/") ||
		strings.HasPrefix(norm, "/usr/sbin/") ||
		strings.HasPrefix(norm, "/bin/") ||
		strings.HasPrefix(norm, "/sbin/") {
		if markerPath != "" {
			if raw, err := os.ReadFile(markerPath); err == nil {
				switch v := strings.ToLower(strings.TrimSpace(string(raw))); v {
				case "apt", "rpm", "pacman", "apk", "homebrew", "nix", "system":
					return v
				}
			}
		}
		if _, err := os.Stat("/var/lib/dpkg/info/23step.list"); err == nil {
			return "apt"
		}
		if _, err := os.Stat("/var/lib/rpm"); err == nil {
			return "rpm"
		}
		return "system"
	}
	return ""
}

// UpgradeCommand returns the recommended package-manager upgrade command.
func UpgradeCommand(manager string) string {
	switch strings.ToLower(strings.TrimSpace(manager)) {
	case "homebrew":
		return "brew upgrade 23step"
	case "apt":
		return "sudo apt-get update && sudo apt-get install --only-upgrade 23step"
	case "rpm":
		return "sudo dnf upgrade 23step"
	case "pacman":
		return "yay -Syu 23step-bin"
	case "apk":
		return "sudo apk upgrade 23step"
	case "pypi", "pip":
		return "pip install --upgrade 23step"
	case "uv":
		return "uv tool upgrade 23step"
	case "pipx":
		return "pipx upgrade 23step"
	case "nix":
		return "nix profile upgrade 23step"
	case "system":
		return "use your system package manager to upgrade 23step"
	default:
		return ""
	}
}

// Current returns build and binary identity metadata for binaryName.
func Current(binaryName string) Info {
	asset, _ := DistAssetName(binaryName, runtime.GOOS, runtime.GOARCH)
	sha := SelfSHA256()
	return Info{
		Binary:            binaryName,
		Version:           Version,
		Commit:            Commit,
		BuiltAt:           BuiltAt,
		OS:                runtime.GOOS,
		Arch:              runtime.GOARCH,
		Asset:             asset,
		Executable:        selfPathVal,
		SHA256:            sha,
		ManagedBy:         DetectPackageManager(selfPathVal),
		ManifestKeyPinned: strings.TrimSpace(ManifestPublicKey) != "",
	}
}
