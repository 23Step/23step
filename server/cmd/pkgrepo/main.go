package main

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"

	"github.com/23Step/23step/server/internal/pkgrepo"
)

func main() {
	keygen := flag.Bool("keygen", false, "generate a new RSA-4096 OpenPGP release signing keypair")
	keyName := flag.String("key-name", "23step Release Signing Key", "OpenPGP key display name for -keygen")
	keyEmail := flag.String("key-email", "konradjanica@23step.com", "OpenPGP key email for -keygen")
	keyOutDir := flag.String("key-out-dir", "", "optional directory to write 23step-release.priv.asc, 23step.gpg.asc, and 23step.gpg for -keygen")

	distDir := flag.String("dist-dir", "", "directory containing built 23step binaries and overlay archives")
	baseURL := flag.String("base-url", "https://api.23step.com", "public API base URL for Homebrew formula/cask download URLs")
	baseVersion := flag.String("base-version", "0.2.0", "base semver version from desktop/package.json")
	releaseVersion := flag.String("release-version", "", "optional explicit release version (e.g. 0.3.0)")
	commit := flag.String("commit", "unknown", "short git commit SHA")
	electronVersion := flag.String("electron-version", "", "packaged Electron version")
	overlayIcon := flag.String("overlay-icon", "", "fallback PNG icon path for Linux desktop entry")
	gpgKeyFile := flag.String("gpg-key-file", "", "path to ASCII-armored or binary OpenPGP private key (defaults to STEP23_GPG_PRIVATE_KEY[_BASE64|_FILE])")
	gpgPassphrase := flag.String("gpg-passphrase", "", "optional passphrase for encrypted OpenPGP private key (defaults to STEP23_GPG_PASSPHRASE)")
	ed25519KeyFile := flag.String("ed25519-key-file", "", "optional Ed25519 signing key file (defaults to STEP23_MANIFEST_SIGNING_KEY[_FILE])")
	homebrewOut := flag.String("homebrew-out", "", "output directory for Homebrew tap files (defaults to <dist-dir>/homebrew)")
	builtAt := flag.String("built-at", "", "optional RFC3339 build timestamp")
	flag.Parse()

	if *keygen {
		privAsc, pubAsc, pubBin, fp, err := pkgrepo.GenerateSigningKey(*keyName, "", *keyEmail)
		if err != nil {
			fatal(err)
		}
		if *keyOutDir != "" {
			if err := os.MkdirAll(*keyOutDir, 0o700); err != nil {
				fatal(err)
			}
			if err := os.WriteFile(filepath.Join(*keyOutDir, "23step-release.priv.asc"), []byte(privAsc), 0o600); err != nil {
				fatal(err)
			}
			if err := os.WriteFile(filepath.Join(*keyOutDir, "23step.gpg.asc"), []byte(pubAsc), 0o644); err != nil {
				fatal(err)
			}
			if err := os.WriteFile(filepath.Join(*keyOutDir, "23step.gpg"), pubBin, 0o644); err != nil {
				fatal(err)
			}
		}
		fmt.Printf("STEP23_GPG_FINGERPRINT=%s\n", fp)
		fmt.Printf("STEP23_GPG_PRIVATE_KEY_BASE64=%s\n", base64.StdEncoding.EncodeToString([]byte(privAsc)))
		return
	}

	if *distDir == "" {
		fatal(fmt.Errorf("-dist-dir is required (or pass -keygen)"))
	}

	var now time.Time
	if s := strings.TrimSpace(*builtAt); s != "" {
		parsed, err := time.Parse(time.RFC3339, s)
		if err != nil {
			fatal(fmt.Errorf("parse -built-at: %w", err))
		}
		now = parsed.UTC()
	}

	signer, err := loadOptionalGPGSigner(*gpgKeyFile, *gpgPassphrase)
	if err != nil {
		fatal(err)
	}
	edKey, err := loadOptionalEd25519Key(*ed25519KeyFile)
	if err != nil {
		fatal(err)
	}

	res, err := pkgrepo.BuildAll(pkgrepo.Config{
		DistDir:         *distDir,
		BaseURL:         *baseURL,
		BaseVersion:     *baseVersion,
		ReleaseVersion:  *releaseVersion,
		Commit:          *commit,
		ElectronVersion: *electronVersion,
		OverlayIconPath: *overlayIcon,
		GPGSigner:       signer,
		Ed25519PrivKey:  edKey,
		HomebrewOutDir:  *homebrewOut,
		Now:             now,
	})
	if err != nil {
		fatal(err)
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(res); err != nil {
		fatal(err)
	}
}

func loadOptionalGPGSigner(fileFlag, passFlag string) (*openpgp.Entity, error) {
	pass := passFlag
	if pass == "" {
		pass = os.Getenv("STEP23_GPG_PASSPHRASE")
	}
	var raw string
	switch {
	case strings.TrimSpace(fileFlag) != "":
		b, err := os.ReadFile(fileFlag)
		if err != nil {
			return nil, fmt.Errorf("read -gpg-key-file: %w", err)
		}
		raw = string(b)
	case strings.TrimSpace(os.Getenv("STEP23_GPG_PRIVATE_KEY_FILE")) != "":
		b, err := os.ReadFile(strings.TrimSpace(os.Getenv("STEP23_GPG_PRIVATE_KEY_FILE")))
		if err != nil {
			return nil, fmt.Errorf("read STEP23_GPG_PRIVATE_KEY_FILE: %w", err)
		}
		raw = string(b)
	case strings.TrimSpace(os.Getenv("STEP23_GPG_PRIVATE_KEY_BASE64")) != "":
		raw = strings.TrimSpace(os.Getenv("STEP23_GPG_PRIVATE_KEY_BASE64"))
	case strings.TrimSpace(os.Getenv("STEP23_GPG_PRIVATE_KEY")) != "":
		raw = strings.TrimSpace(os.Getenv("STEP23_GPG_PRIVATE_KEY"))
	default:
		return nil, nil
	}
	return pkgrepo.LoadSigningKey(raw, pass)
}

func loadOptionalEd25519Key(fileFlag string) (ed25519.PrivateKey, error) {
	var raw string
	switch {
	case strings.TrimSpace(fileFlag) != "":
		b, err := os.ReadFile(fileFlag)
		if err != nil {
			return nil, fmt.Errorf("read -ed25519-key-file: %w", err)
		}
		raw = string(b)
	case strings.TrimSpace(os.Getenv("STEP23_MANIFEST_SIGNING_KEY")) != "":
		raw = strings.TrimSpace(os.Getenv("STEP23_MANIFEST_SIGNING_KEY"))
	case strings.TrimSpace(os.Getenv("STEP23_MANIFEST_SIGNING_KEY_FILE")) != "":
		b, err := os.ReadFile(strings.TrimSpace(os.Getenv("STEP23_MANIFEST_SIGNING_KEY_FILE")))
		if err != nil {
			return nil, fmt.Errorf("read STEP23_MANIFEST_SIGNING_KEY_FILE: %w", err)
		}
		raw = string(b)
	default:
		return nil, nil
	}
	return pkgrepo.ParseEd25519PrivateKey(raw)
}

func fatal(err error) {
	fmt.Fprintf(os.Stderr, "pkgrepo: %v\n", err)
	os.Exit(1)
}
