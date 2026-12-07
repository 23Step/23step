//go:build e2e_agents

package e2eagents

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/23Step/23step/cli/pkg/selfupdate"
)

// TestDevSignedDistAndPackageRepos verifies that the target environment serves
// signed release metadata, OpenPGP public keys, signed APT/RPM repositories,
// SPDX 2.3 SBOM, and immutable versioned release paths.
func TestDevSignedDistAndPackageRepos(t *testing.T) {
	cfg := loadE2EConfig(t)
	if cfg.AgentFilter != "all" && cfg.AgentFilter != "preflight" && cfg.AgentFilter != "installers" {
		t.Skipf("skipping installer check for STEP23_E2E_AGENT=%s", cfg.AgentFilter)
	}

	// 1. manifest.json + optional Ed25519 manifest.json.sig verification.
	manRes, manBody := doHTTP(t, http.MethodGet, cfg.APIURL+"/dist/manifest.json", "", "", nil)
	if manRes.StatusCode != http.StatusOK {
		t.Fatalf("GET /dist/manifest.json = %d: %s", manRes.StatusCode, manBody)
	}
	var man struct {
		Version        string `json:"version"`
		Commit         string `json:"commit"`
		ReleaseID      string `json:"release_id"`
		GPGFingerprint string `json:"gpg_fingerprint"`
		Assets         map[string]struct {
			SHA256 string `json:"sha256"`
			Size   int64  `json:"size"`
			URL    string `json:"url"`
		} `json:"assets"`
	}
	if err := json.Unmarshal([]byte(manBody), &man); err != nil {
		t.Fatalf("parse /dist/manifest.json: %v", err)
	}
	if len(man.Assets) == 0 {
		t.Fatalf("manifest.json has no assets")
	}

	// Verify /dist/manifest.json.sig is published alongside manifest.json, and verify cryptographically
	// whenever STEP23_MANIFEST_PUBKEY is provided.
	sigRes, sigBody := doHTTP(t, http.MethodGet, cfg.APIURL+"/dist/manifest.json.sig", "", "", nil)
	if pubKey := strings.TrimSpace(os.Getenv("STEP23_MANIFEST_PUBKEY")); pubKey != "" {
		if sigRes.StatusCode != http.StatusOK {
			t.Fatalf("GET /dist/manifest.json.sig = %d (STEP23_MANIFEST_PUBKEY is set)", sigRes.StatusCode)
		}
		if err := selfupdate.VerifyManifestSignature([]byte(manBody), sigBody, pubKey); err != nil {
			t.Fatalf("Ed25519 manifest signature verification failed: %v", err)
		}
	} else if man.ReleaseID != "" && sigRes.StatusCode != http.StatusOK {
		t.Fatalf("GET /dist/manifest.json.sig = %d (expected signed manifest when release_id=%q)", sigRes.StatusCode, man.ReleaseID)
	}

	// Verify unallowlisted / path-traversal /dist/ paths fail closed with 404.
	for _, forbidden := range []string{
		"/dist/rollout-state.json",
		"/dist/apt/dists/stable/.hidden",
		"/dist/releases/badver/SHA256SUMS",
	} {
		fRes, _ := doHTTP(t, http.MethodGet, cfg.APIURL+forbidden, "", "", nil)
		if fRes.StatusCode != http.StatusNotFound {
			t.Fatalf("GET %s = %d, want 404", forbidden, fRes.StatusCode)
		}
	}

	// 2. Signed package repository & supply-chain endpoints.
	if man.ReleaseID == "" {
		t.Skip("target dist bucket has not published pkgrepo artifacts yet (release_id empty in manifest.json)")
	}

	requiredEndpoints := []string{
		"/dist/23step.gpg",
		"/dist/23step.gpg.asc",
		"/dist/SHA256SUMS",
		"/dist/SHA256SUMS.asc",
		"/dist/sbom.spdx.json",
		"/dist/apt/dists/stable/InRelease",
		"/dist/apt/dists/stable/Release",
		"/dist/apt/dists/stable/Release.gpg",
		"/dist/apt/dists/stable/main/binary-amd64/Packages.gz",
		"/dist/apt/dists/stable/main/binary-arm64/Packages.gz",
		"/dist/rpm/repodata/repomd.xml",
		"/dist/rpm/repodata/repomd.xml.asc",
		"/dist/rpm/repodata/primary.xml.gz",
	}
	bodies := map[string]string{}
	for _, ep := range requiredEndpoints {
		res, body := doHTTP(t, http.MethodGet, cfg.APIURL+ep, "", "", nil)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("GET %s = %d", ep, res.StatusCode)
		}
		bodies[ep] = body
	}
	if !strings.Contains(bodies["/dist/23step.gpg.asc"], "BEGIN PGP PUBLIC KEY BLOCK") {
		t.Fatalf("/dist/23step.gpg.asc missing ASCII-armored OpenPGP header")
	}

	// 2b. Verify SHA256SUMS contains versioned release tarballs and matches manifest.json digests for Linux .deb/.rpm packages.
	sumsByFile := map[string]string{}
	sumsSet := map[string]string{}
	for _, line := range strings.Split(bodies["/dist/SHA256SUMS"], "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 {
			name := filepath.Base(strings.TrimPrefix(fields[1], "*"))
			sumsByFile[name] = fields[0]
			sumsSet[fields[0]] = name
		}
	}
	for _, tarSuffix := range []string{"_linux_amd64.tar.gz", "_linux_arm64.tar.gz", "_darwin_arm64.tar.gz"} {
		wantName := "23step_" + man.ReleaseID + tarSuffix
		if sumsByFile[wantName] == "" {
			t.Fatalf("SHA256SUMS missing release archive %q (entries=%v)", wantName, sumsByFile)
		}
	}
	for _, pkgAsset := range []string{"23step-linux-amd64.deb", "23step-linux-arm64.deb", "23step-linux-amd64.rpm", "23step-linux-arm64.rpm"} {
		meta, ok := man.Assets[pkgAsset]
		if !ok || meta.SHA256 == "" {
			t.Fatalf("manifest.json missing package asset %q", pkgAsset)
		}
		if sumsSet[meta.SHA256] == "" {
			t.Fatalf("SHA256SUMS missing digest %s for manifest asset %s", meta.SHA256, pkgAsset)
		}
	}

	// 3. Validate SPDX 2.3 SBOM structure.
	var sbom struct {
		SPDXVersion string `json:"spdxVersion"`
		Packages    []any  `json:"packages"`
	}
	if err := json.Unmarshal([]byte(bodies["/dist/sbom.spdx.json"]), &sbom); err != nil {
		t.Fatalf("parse /dist/sbom.spdx.json: %v", err)
	}
	if sbom.SPDXVersion != "SPDX-2.3" || len(sbom.Packages) == 0 {
		t.Fatalf("unexpected SBOM: version=%q packages=%d", sbom.SPDXVersion, len(sbom.Packages))
	}

	// 4. Verify immutable versioned release path and Cache-Control header.
	relURL := fmt.Sprintf("%s/dist/releases/%s/SHA256SUMS", cfg.APIURL, man.ReleaseID)
	relRes, _ := doHTTP(t, http.MethodGet, relURL, "", "", nil)
	if relRes.StatusCode != http.StatusOK {
		t.Fatalf("GET %s = %d", relURL, relRes.StatusCode)
	}
	if cc := relRes.Header.Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Fatalf("expected immutable Cache-Control on %s, got %q", relURL, cc)
	}

	// 5. Cryptographic GPG verification when gpgv is installed (including APT InRelease & Release.gpg).
	if _, err := exec.LookPath("gpgv"); err == nil {
		tmp := t.TempDir()
		keyring := filepath.Join(tmp, "23step.gpg")
		if err := os.WriteFile(keyring, []byte(bodies["/dist/23step.gpg"]), 0o644); err != nil {
			t.Fatal(err)
		}
		verifyDetached := func(name, data, sig string) {
			t.Helper()
			dp := filepath.Join(tmp, name)
			sp := filepath.Join(tmp, name+".sig")
			if err := os.WriteFile(dp, []byte(data), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(sp, []byte(sig), 0o644); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("gpgv", "--keyring", keyring, sp, dp)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("gpgv verification failed for %s: %v\n%s", name, err, out)
			}
		}
		verifyDetached("SHA256SUMS", bodies["/dist/SHA256SUMS"], bodies["/dist/SHA256SUMS.asc"])
		verifyDetached("repomd.xml", bodies["/dist/rpm/repodata/repomd.xml"], bodies["/dist/rpm/repodata/repomd.xml.asc"])
		verifyDetached("apt-Release", bodies["/dist/apt/dists/stable/Release"], bodies["/dist/apt/dists/stable/Release.gpg"])

		inRelPath := filepath.Join(tmp, "InRelease")
		if err := os.WriteFile(inRelPath, []byte(bodies["/dist/apt/dists/stable/InRelease"]), 0o644); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("gpgv", "--keyring", keyring, inRelPath).CombinedOutput(); err != nil {
			t.Fatalf("gpgv verification failed for APT InRelease: %v\n%s", err, out)
		}
	}
}

// TestDevSignedCLIHooksDoctorPauseAndRedact exercises the zero-curl|sh CLI trust
// commands (`23step hooks install`, `doctor`, `pause`, `resume`, `redact`) against
// the target API.
func TestDevSignedCLIHooksDoctorPauseAndRedact(t *testing.T) {
	cfg := loadE2EConfig(t)
	if cfg.AgentFilter != "all" && cfg.AgentFilter != "preflight" && cfg.AgentFilter != "installers" {
		t.Skipf("skipping installer CLI check for STEP23_E2E_AGENT=%s", cfg.AgentFilter)
	}

	home := t.TempDir()
	repo := initTempGitRepo(t, "https://github.com/23Step/e2e-cli-trust.git", "main")

	// Build local 23step binary from this checkout so new trust commands are exercised
	// even before the target dev bucket is promoted.
	bin := filepath.Join(t.TempDir(), "23step")
	buildCmd := exec.Command("go", "build", "-o", bin, "./cmd/23step")
	buildCmd.Dir = filepath.Join(cfg.RepoRoot, "client", "cli")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build ./cmd/23step: %v\n%s", err, out)
	}

	run := func(stdin string, args ...string) string {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Dir = repo
		cmd.Env = cleanBaseEnv(home)
		if stdin != "" {
			cmd.Stdin = strings.NewReader(stdin)
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("23step %v failed: %v\n%s", args, err, out)
		}
		return string(out)
	}

	// 1. Signed binary hooks install (repo + global) without curl|sh.
	run("", "hooks", "install", "--dev", "--step-link", "claude", "cursor", "codex")
	statusJSON := run("", "hooks", "status", "--json")
	if !strings.Contains(statusJSON, `"agent": "claude"`) || !strings.Contains(statusJSON, `"configured": true`) {
		t.Fatalf("unexpected hooks status output:\n%s", statusJSON)
	}

	// 2. Doctor verifies live API health, signed manifest, and outbound endpoints.
	if cfg.WriteKey != "" {
		writeKeyFile(t, home, cfg.WriteKey)
	}
	docJSON := run("", "doctor", "--api", cfg.APIURL, "--json")
	if !strings.Contains(docJSON, `"ok": true`) || !strings.Contains(docJSON, `"api_health"`) {
		t.Fatalf("unexpected doctor output:\n%s", docJSON)
	}

	// 3. Pause / .23stepignore / resume round-trip.
	run("", "pause", "--repo", "--reason", "e2e-check")
	if _, err := os.Stat(filepath.Join(repo, ".23stepignore")); err != nil {
		t.Fatalf("expected .23stepignore after pause --repo: %v", err)
	}
	pausedStatus := run("", "hooks", "status", "--json")
	if !strings.Contains(pausedStatus, `"suppressed": true`) {
		t.Fatalf("expected suppressed=true when .23stepignore exists:\n%s", pausedStatus)
	}
	run("", "resume", "--repo")

	// 4. Local secret & PII redaction preview.
	redJSON := run("token="+"sk_live_"+"e2etest98765432109876543210 user=dev@example.com", "redact", "--json")
	if !strings.Contains(redJSON, `"redacted": true`) ||
		strings.Contains(redJSON, "sk_live_e2etest") ||
		strings.Contains(redJSON, "dev@example.com") {
		t.Fatalf("23step redact leaked sensitive input:\n%s", redJSON)
	}

	// 5. Uninstall cleans up cleanly.
	run("", "hooks", "uninstall", "claude", "cursor", "codex")
}

// TestDevSignedAPTRepoInstall verifies real signed `apt-get install 23step`
// against cfg.APIURL/dist/apt when running as root (or passwordless sudo) on a
// Debian/Ubuntu container.
func TestDevSignedAPTRepoInstall(t *testing.T) {
	cfg := loadE2EConfig(t)
	if cfg.AgentFilter != "all" && cfg.AgentFilter != "preflight" && cfg.AgentFilter != "installers" {
		t.Skipf("skipping APT installer check for STEP23_E2E_AGENT=%s", cfg.AgentFilter)
	}
	if runtime.GOOS != "linux" {
		t.Skip("signed APT repo install test runs on Linux only")
	}
	if _, err := exec.LookPath("apt-get"); err != nil {
		t.Skip("apt-get not available")
	}
	useSudo := false
	if os.Geteuid() != 0 {
		if _, err := exec.LookPath("sudo"); err == nil && exec.Command("sudo", "-n", "true").Run() == nil {
			useSudo = true
		} else {
			t.Skip("requires root or passwordless sudo (runs inside ephemeral E2E Docker containers)")
		}
	}
	rootCmd := func(name string, args ...string) *exec.Cmd {
		if useSudo {
			return exec.Command("sudo", append([]string{"-n", name}, args...)...)
		}
		return exec.Command(name, args...)
	}

	// Skip cleanly if target environment hasn't published /dist/apt yet.
	res, _ := doHTTP(t, http.MethodGet, cfg.APIURL+"/dist/apt/dists/stable/InRelease", "", "", nil)
	if res.StatusCode != http.StatusOK {
		t.Skipf("%s/dist/apt/dists/stable/InRelease returned %d", cfg.APIURL, res.StatusCode)
	}

	keyring := "/usr/share/keyrings/23step-e2e.gpg"
	listFile := "/etc/apt/sources.list.d/23step-e2e.list"
	t.Cleanup(func() {
		_ = rootCmd("apt-get", "remove", "-y", "23step").Run()
		_ = rootCmd("rm", "-f", listFile, keyring).Run()
	})

	setupCmd := fmt.Sprintf(
		"curl -fsSL %s/dist/23step.gpg -o %s && "+
			"printf 'deb [signed-by=%s] %s/dist/apt stable main\\n' > %s && "+
			"apt-get update -o Dir::Etc::sourcelist=%s -o Dir::Etc::sourceparts=- -o APT::Get::List-Cleanup=0 && "+
			"DEBIAN_FRONTEND=noninteractive apt-get install -y 23step",
		shellQuote(cfg.APIURL), shellQuote(keyring), keyring, cfg.APIURL, shellQuote(listFile), shellQuote(listFile),
	)
	out, err := rootCmd("sh", "-c", setupCmd).CombinedOutput()
	if err != nil {
		t.Fatalf("signed APT install failed: %v\n%s", err, out)
	}

	if vOut, err := exec.Command("dpkg", "--verify", "23step").CombinedOutput(); err != nil {
		t.Fatalf("dpkg --verify 23step failed: %v\n%s", err, vOut)
	}
	if st, err := os.Stat("/usr/bin/23step-mcp"); err != nil || st.Mode()&0o111 == 0 {
		t.Fatalf("expected executable /usr/bin/23step-mcp after APT install (err=%v)", err)
	}

	verOut, err := exec.Command("/usr/bin/23step", "version", "--json").CombinedOutput()
	if err != nil {
		t.Fatalf("/usr/bin/23step version --json failed: %v\n%s", err, verOut)
	}
	var verInfo struct {
		ManagedBy         string `json:"managed_by"`
		ManifestKeyPinned bool   `json:"manifest_key_pinned"`
	}
	if err := json.Unmarshal(verOut, &verInfo); err != nil {
		t.Fatalf("parse 23step version --json: %v\n%s", err, verOut)
	}
	if verInfo.ManagedBy != "apt" {
		t.Fatalf("expected managed_by=apt for APT-installed binary, got %q (%s)", verInfo.ManagedBy, verOut)
	}
	if !verInfo.ManifestKeyPinned {
		t.Fatalf("expected manifest_key_pinned=true for APT-installed binary (%s)", verOut)
	}

	// Verify the APT-installed binary's pinned Ed25519 key validates live /dist/manifest.json.sig!
	docHome := t.TempDir()
	if cfg.WriteKey != "" {
		writeKeyFile(t, docHome, cfg.WriteKey)
	}
	docCmd := exec.Command("/usr/bin/23step", "doctor", "--api", cfg.APIURL, "--json")
	docCmd.Env = cleanBaseEnv(docHome)
	docOut, err := docCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("/usr/bin/23step doctor --api %s failed: %v\n%s", cfg.APIURL, err, docOut)
	}
	var docReport struct {
		OK     bool `json:"ok"`
		Checks []struct {
			Name   string `json:"name"`
			Status string `json:"status"`
			Detail string `json:"detail"`
		} `json:"checks"`
	}
	if err := json.Unmarshal(docOut, &docReport); err != nil {
		t.Fatalf("parse /usr/bin/23step doctor --json: %v\n%s", err, docOut)
	}
	if !docReport.OK {
		t.Fatalf("expected /usr/bin/23step doctor ok=true, got:\n%s", docOut)
	}
	signedOK := false
	for _, c := range docReport.Checks {
		if c.Name == "signed_manifest" && c.Status == "ok" {
			signedOK = true
		}
	}
	if !signedOK {
		t.Fatalf("expected signed_manifest check status=ok from pinned APT binary, got:\n%s", docOut)
	}
}
