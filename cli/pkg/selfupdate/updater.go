package selfupdate

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	// InternalAutoUpdateSubcommand is invoked in a detached child process for non-blocking CLI updates.
	InternalAutoUpdateSubcommand = "__internal-auto-update"

	defaultCheckInterval = 15 * time.Minute
	maxBinaryBytes       = 128 << 20 // 128 MiB cap
)

// Manifest represents /dist/manifest.json published by publish-dist.sh.
type Manifest struct {
	Version         string               `json:"version"`
	Commit          string               `json:"commit"`
	PublishedAt     string               `json:"published_at"`
	ElectronVersion string               `json:"electron_version,omitempty"`
	Assets          map[string]AssetMeta `json:"assets"`
}

// AssetMeta describes one artifact in /dist/manifest.json.
type AssetMeta struct {
	SHA256          string `json:"sha256"`
	Size            int64  `json:"size"`
	Version         string `json:"version,omitempty"`
	Commit          string `json:"commit,omitempty"`
	ElectronVersion string `json:"electron_version,omitempty"`
	Signed          bool   `json:"signed,omitempty"`
	Notarized       bool   `json:"notarized,omitempty"`
	URL             string `json:"url"`
}

// CheckResult reports whether a newer binary is available on the API.
type CheckResult struct {
	Binary          string `json:"binary"`
	Asset           string `json:"asset"`
	APIBase         string `json:"api_base"`
	CurrentVersion  string `json:"current_version"`
	CurrentCommit   string `json:"current_commit"`
	CurrentSHA256   string `json:"current_sha256"`
	RemoteVersion   string `json:"remote_version,omitempty"`
	RemoteCommit    string `json:"remote_commit,omitempty"`
	RemoteSHA256    string `json:"remote_sha256"`
	RemoteSigned    bool   `json:"remote_signed,omitempty"`
	UpdateAvailable bool   `json:"update_available"`
	Updated         bool   `json:"updated"`
	TargetPath      string `json:"target_path,omitempty"`
	ManagedBy       string `json:"managed_by,omitempty"`
	UpgradeCommand  string `json:"upgrade_command,omitempty"`
}

// Options configures Check and Update.
type Options struct {
	BinaryName        string
	APIBase           string
	TargetPath        string
	GOOS              string
	GOARCH            string
	Client            *http.Client
	ManifestPublicKey string
	// ManagedBy overrides package-manager detection when non-empty (tests or explicit config).
	ManagedBy string
	// Optional macOS code-signature inspection/verification hooks (used by tests).
	InspectMacSignature func(path string) string
	VerifyMacSignature  func(path string) error
}

// ResolveAPIBase returns the normalized HTTP(S) base URL for /dist/ lookups.
func ResolveAPIBase(explicit string) string {
	candidates := []string{
		explicit,
		os.Getenv("STEP23_UPDATE_URL"),
		os.Getenv("STEP23_API"),
		os.Getenv("STEP23_OTEL_ENDPOINT"),
		DefaultAPI,
	}
	for _, raw := range candidates {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		s = strings.TrimRight(s, "/")
		for _, suffix := range []string{"/v1/traces", "/v1/logs"} {
			if strings.HasSuffix(s, suffix) {
				s = strings.TrimRight(strings.TrimSuffix(s, suffix), "/")
				break
			}
		}
		u, err := url.Parse(s)
		if err != nil || u.Host == "" || !allowedUpdateScheme(u) {
			continue
		}
		return u.Scheme + "://" + u.Host + strings.TrimRight(u.Path, "/")
	}
	return DefaultAPI
}

// allowedUpdateScheme accepts https, and http only for loopback. A non-loopback
// http URL must not replace the binary.
func allowedUpdateScheme(u *url.URL) bool {
	switch u.Scheme {
	case "https":
		return true
	case "http":
		return loopbackHost(u.Hostname())
	default:
		return false
	}
}

func loopbackHost(host string) bool {
	switch strings.ToLower(strings.TrimSpace(host)) {
	case "localhost", "127.0.0.1", "::1":
		return true
	default:
		return false
	}
}

// AutoUpdateEnabled reports whether automatic background updates are active.
// Unstamped local `go run` / `go test` builds (Version == "dev") and binaries
// managed by Homebrew / APT / RPM stay opted out unless STEP23_AUTO_UPDATE=1
// is explicitly set.
func AutoUpdateEnabled() bool {
	if envBool("STEP23_NO_AUTO_UPDATE") {
		return false
	}
	raw := strings.ToLower(strings.TrimSpace(os.Getenv("STEP23_AUTO_UPDATE")))
	switch raw {
	case "0", "false", "no", "off":
		return false
	case "1", "true", "yes", "on":
		return true
	}
	if exe, err := ExecutablePath(); err == nil && DetectPackageManager(exe) != "" {
		return false
	}
	return Version != "" && Version != "dev"
}

func checkInterval() time.Duration {
	if raw := strings.TrimSpace(os.Getenv("STEP23_UPDATE_CHECK_INTERVAL")); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d >= 0 {
			return d
		}
	}
	return defaultCheckInterval
}

type checkStamp struct {
	CheckedAt string `json:"checked_at"`
	UpdatedAt string `json:"updated_at,omitempty"`
	SHA256    string `json:"sha256,omitempty"`
}

func stateFilePath(binaryName string) string {
	if dir := strings.TrimSpace(os.Getenv("STEP23_UPDATE_STATE_DIR")); dir != "" {
		return filepath.Join(dir, "autoupdate-"+binaryName+".json")
	}
	if dir, err := os.UserCacheDir(); err == nil && dir != "" {
		return filepath.Join(dir, "23step", "autoupdate-"+binaryName+".json")
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".cache", "23step", "autoupdate-"+binaryName+".json")
}

func dueForAutoCheck(binaryName string, interval time.Duration) bool {
	if interval <= 0 {
		return true
	}
	p := stateFilePath(binaryName)
	if p == "" {
		return true
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return true
	}
	var st checkStamp
	if json.Unmarshal(raw, &st) != nil || st.CheckedAt == "" {
		return true
	}
	t, err := time.Parse(time.RFC3339, st.CheckedAt)
	if err != nil {
		return true
	}
	return time.Since(t) >= interval
}

func recordAutoCheck(binaryName, sha string, updated bool) {
	p := stateFilePath(binaryName)
	if p == "" {
		return
	}
	_ = os.MkdirAll(filepath.Dir(p), 0o700)
	now := time.Now().UTC().Format(time.RFC3339)
	st := checkStamp{CheckedAt: now, SHA256: sha}
	if updated {
		st.UpdatedAt = now
	}
	b, err := json.Marshal(st)
	if err != nil {
		return
	}
	tmp := fmt.Sprintf("%s.tmp.%d", p, os.Getpid())
	if os.WriteFile(tmp, b, 0o600) == nil {
		_ = os.Rename(tmp, p)
	}
}

// MaybeSpawnBackgroundUpdate launches a non-blocking detached self-update check
// when AutoUpdateEnabled() is true and the check throttle interval has elapsed.
func MaybeSpawnBackgroundUpdate(binaryName, explicitAPI string) {
	if !AutoUpdateEnabled() {
		return
	}
	if !dueForAutoCheck(binaryName, checkInterval()) {
		return
	}
	exe, err := ExecutablePath()
	if err != nil || exe == "" {
		return
	}
	// Record timestamp optimistically so concurrent CLI invocations do not stampede.
	recordAutoCheck(binaryName, SelfSHA256(), false)
	apiBase := ResolveAPIBase(explicitAPI)
	cmd := exec.Command(exe, InternalAutoUpdateSubcommand, "--api", apiBase)
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	configureDetached(cmd)
	if err := cmd.Start(); err == nil && cmd.Process != nil {
		_ = cmd.Process.Release()
	}
}

// RunBackgroundLoop periodically checks and applies updates onto disk in the background
// while a long-lived daemon or local MCP server is running.
func RunBackgroundLoop(ctx context.Context, binaryName, explicitAPI string, period time.Duration) {
	if !AutoUpdateEnabled() {
		return
	}
	if period <= 0 {
		period = 30 * time.Minute
	}
	apiBase := ResolveAPIBase(explicitAPI)
	runOnce := func() {
		if !dueForAutoCheck(binaryName, checkInterval()) {
			return
		}
		uctx, cancel := context.WithTimeout(ctx, 45*time.Second)
		defer cancel()
		res, err := Update(uctx, Options{BinaryName: binaryName, APIBase: apiBase})
		if err == nil {
			recordAutoCheck(binaryName, res.RemoteSHA256, res.Updated)
		} else {
			recordAutoCheck(binaryName, SelfSHA256(), false)
		}
	}
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return
	case <-timer.C:
		runOnce()
	}
	ticker := time.NewTicker(period)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			runOnce()
		}
	}
}

// Check queries the API's /dist/ endpoints and compares the remote digest with TargetPath (or os.Executable).
func Check(ctx context.Context, opt Options) (CheckResult, error) {
	goos := opt.GOOS
	if goos == "" {
		goos = runtime.GOOS
	}
	goarch := opt.GOARCH
	if goarch == "" {
		goarch = runtime.GOARCH
	}
	asset, ok := DistAssetName(opt.BinaryName, goos, goarch)
	if !ok {
		return CheckResult{}, fmt.Errorf("auto-update unsupported for %s on %s/%s", opt.BinaryName, goos, goarch)
	}
	target := opt.TargetPath
	var err error
	if target == "" {
		target, err = ExecutablePath()
		if err != nil {
			return CheckResult{}, err
		}
	}
	curSHA, err := FileSHA256(target)
	if err != nil {
		return CheckResult{}, err
	}
	apiBase := ResolveAPIBase(opt.APIBase)
	hc := opt.Client
	if hc == nil {
		hc = &http.Client{Timeout: 20 * time.Second}
	}

	mgr := strings.TrimSpace(opt.ManagedBy)
	if mgr == "" {
		mgr = DetectPackageManager(target)
	}
	out := CheckResult{
		Binary:         opt.BinaryName,
		Asset:          asset,
		APIBase:        apiBase,
		CurrentVersion: Version,
		CurrentCommit:  Commit,
		CurrentSHA256:  curSHA,
		TargetPath:     target,
		ManagedBy:      mgr,
		UpgradeCommand: UpgradeCommand(mgr),
	}

	pinnedPubKey := resolveManifestPublicKey(opt.ManifestPublicKey)

	// Fetch manifest.json (mandatory + Ed25519-verified whenever a public key is pinned).
	man, rawManifest, merr := fetchManifest(ctx, hc, apiBase)
	if pinnedPubKey != "" {
		if merr != nil {
			return out, fmt.Errorf("manifest signature verification failed: %w", merr)
		}
		sigText, serr := fetchManifestSignature(ctx, hc, apiBase+"/dist/manifest.json.sig")
		if serr != nil {
			return out, fmt.Errorf("manifest signature verification failed: %w", serr)
		}
		if verr := VerifyManifestSignature(rawManifest, sigText, pinnedPubKey); verr != nil {
			return out, fmt.Errorf("manifest signature verification failed: %w", verr)
		}
	}
	if merr == nil {
		out.RemoteVersion = man.Version
		out.RemoteCommit = man.Commit
		if meta, ok := man.Assets[asset]; ok {
			if meta.Version != "" {
				out.RemoteVersion = meta.Version
			}
			if meta.Commit != "" {
				out.RemoteCommit = meta.Commit
			}
			if meta.Signed {
				out.RemoteSigned = true
			}
			if isHexSHA256(meta.SHA256) {
				out.RemoteSHA256 = strings.ToLower(meta.SHA256)
			}
		}
	}
	if pinnedPubKey != "" && out.RemoteSHA256 == "" {
		return out, fmt.Errorf("signed manifest missing valid sha256 for %s", asset)
	}

	// Authoritative checksum from <asset>.sha256.
	sumSHA, serr := fetchChecksum(ctx, hc, apiBase+"/dist/"+asset+".sha256")
	if serr != nil {
		if out.RemoteSHA256 == "" {
			return out, serr
		}
	} else {
		if out.RemoteSHA256 != "" && out.RemoteSHA256 != sumSHA {
			return out, errors.New("manifest and sha256 sidecar disagree")
		}
		out.RemoteSHA256 = sumSHA
	}

	out.UpdateAvailable = out.RemoteSHA256 != "" && !strings.EqualFold(out.RemoteSHA256, out.CurrentSHA256)
	return out, nil
}

// Update checks for a newer binary and atomically replaces TargetPath when one exists.
func Update(ctx context.Context, opt Options) (CheckResult, error) {
	goos := opt.GOOS
	if goos == "" {
		goos = runtime.GOOS
	}
	res, err := Check(ctx, opt)
	if err != nil {
		return res, err
	}
	if !res.UpdateAvailable {
		return res, nil
	}
	if res.ManagedBy != "" {
		return res, nil
	}

	hc := opt.Client
	if hc == nil {
		hc = &http.Client{Timeout: 60 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, res.APIBase+"/dist/"+res.Asset, nil)
	if err != nil {
		return res, err
	}
	req.Header.Set("Cache-Control", "no-cache")
	req.Header.Set("User-Agent", res.Binary+"-updater/"+Version)
	resp, err := hc.Do(req)
	if err != nil {
		return res, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return res, fmt.Errorf("download %s: status %d", res.Asset, resp.StatusCode)
	}

	dir := filepath.Dir(res.TargetPath)
	base := filepath.Base(res.TargetPath)
	tmpFile, err := os.CreateTemp(dir, "."+base+".update-*")
	if err != nil {
		return res, fmt.Errorf("prepare update in %s: %w", dir, err)
	}
	tmpPath := tmpFile.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	hasher := sha256.New()
	var head [8]byte
	headN := 0
	buf := make([]byte, 64*1024)
	var total int64
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			total += int64(n)
			if total > maxBinaryBytes {
				_ = tmpFile.Close()
				return res, errors.New("downloaded binary exceeds maximum allowed size")
			}
			if headN < len(head) {
				copied := copy(head[headN:], buf[:n])
				headN += copied
			}
			if _, werr := tmpFile.Write(buf[:n]); werr != nil {
				_ = tmpFile.Close()
				return res, werr
			}
			_, _ = hasher.Write(buf[:n])
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			_ = tmpFile.Close()
			return res, rerr
		}
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return res, err
	}
	if err := tmpFile.Close(); err != nil {
		return res, err
	}

	gotSHA := hex.EncodeToString(hasher.Sum(nil))
	if !strings.EqualFold(gotSHA, res.RemoteSHA256) {
		return res, fmt.Errorf("checksum mismatch: expected %s, got %s", res.RemoteSHA256, gotSHA)
	}
	if err := verifyExecutableHeader(goos, head[:headN]); err != nil {
		return res, err
	}
	if goos == "darwin" && (runtime.GOOS == "darwin" || opt.InspectMacSignature != nil || opt.VerifyMacSignature != nil) {
		inspectFn := opt.InspectMacSignature
		if inspectFn == nil {
			inspectFn = DetectMacCodeSignStatus
		}
		verifyFn := opt.VerifyMacSignature
		if verifyFn == nil {
			verifyFn = VerifyMacCodeSign
		}
		runningSig := inspectFn(res.TargetPath)
		incomingSig := inspectFn(tmpPath)
		if runningSig == "developer_id" && incomingSig != "developer_id" {
			return res, errors.New("refusing to downgrade signed macOS binary to an unsigned or ad-hoc build")
		}
		if (res.RemoteSigned || resolveManifestPublicKey(opt.ManifestPublicKey) != "") && incomingSig != "developer_id" {
			return res, errors.New("refusing unsigned or ad-hoc macOS binary update")
		}
		if incomingSig == "developer_id" {
			if verr := verifyFn(tmpPath); verr != nil {
				return res, fmt.Errorf("macOS codesign verification failed: %w", verr)
			}
		}
	}
	mode := os.FileMode(0o755)
	if st, serr := os.Stat(res.TargetPath); serr == nil {
		mode = st.Mode().Perm() | 0o111
	}
	if err := os.Chmod(tmpPath, mode); err != nil {
		return res, err
	}
	if err := os.Rename(tmpPath, res.TargetPath); err != nil {
		return res, err
	}
	cleanup = false
	res.Updated = true
	return res, nil
}

// ExpectedAppleTeamID returns the pinned Apple Developer ID TeamIdentifier
// (overridable via STEP23_APPLE_TEAM_ID for testing or certificate migration).
func ExpectedAppleTeamID() string {
	if s := strings.TrimSpace(os.Getenv("STEP23_APPLE_TEAM_ID")); s != "" {
		return s
	}
	return AppleTeamID
}

// DetectMacCodeSignStatus inspects a macOS binary or .app bundle using codesign
// and returns "developer_id", "adhoc", or "unsigned".
func DetectMacCodeSignStatus(targetPath string) string {
	if strings.TrimSpace(targetPath) == "" {
		return "unsigned"
	}
	out, err := exec.Command("/usr/bin/codesign", "-dvv", targetPath).CombinedOutput()
	if err != nil {
		return "unsigned"
	}
	text := string(out)
	if strings.Contains(strings.ToLower(text), "signature=adhoc") {
		return "adhoc"
	}
	hasDevID := false
	hasTeam := false
	wantTeam := ExpectedAppleTeamID()
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "Authority=Developer ID Application:") {
			hasDevID = true
		}
		if wantTeam != "" && line == "TeamIdentifier="+wantTeam {
			hasTeam = true
		}
	}
	if !hasDevID {
		return "unsigned"
	}
	if wantTeam != "" && !hasTeam {
		return "unsigned"
	}
	return "developer_id"
}

// VerifyMacCodeSign strictly verifies a macOS binary with codesign --verify --strict.
func VerifyMacCodeSign(targetPath string) error {
	out, err := exec.Command("/usr/bin/codesign", "--verify", "--strict", targetPath).CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			return err
		}
		return errors.New(msg)
	}
	return nil
}

func verifyExecutableHeader(goos string, header []byte) error {
	if len(header) < 4 {
		return errors.New("downloaded binary is truncated")
	}
	switch goos {
	case "linux":
		if !bytes.Equal(header[:4], []byte{0x7f, 'E', 'L', 'F'}) {
			return errors.New("downloaded payload is not a valid ELF binary")
		}
	case "darwin":
		magic := binary.BigEndian.Uint32(header[:4])
		switch magic {
		case 0xfeedfacf, 0xcffaedfe, 0xfeedface, 0xcefaedfe, 0xcafebabe, 0xbebafeca:
		default:
			return errors.New("downloaded payload is not a valid Mach-O binary")
		}
	case "windows":
		if header[0] != 'M' || header[1] != 'Z' {
			return errors.New("downloaded payload is not a valid PE executable")
		}
	}
	return nil
}

func resolveManifestPublicKey(explicit string) string {
	for _, raw := range []string{
		explicit,
		os.Getenv("STEP23_MANIFEST_PUBKEY"),
		ManifestPublicKey,
	} {
		if s := strings.TrimSpace(raw); s != "" {
			return s
		}
	}
	return ""
}

// VerifyManifestSignature verifies an Ed25519 signature (hex or base64, or
// multiple newline-separated signatures) over the raw bytes of manifest.json
// against one or more pinned Ed25519 public keys (comma/whitespace-separated
// hex or base64). Supporting multiple pinned public keys enables zero-downtime
// key rotation: ship clients pinning "oldKey,newKey", rotate the signing key,
// then drop oldKey after clients upgrade.
func VerifyManifestSignature(manifestBytes []byte, sigText, pubKeyRaw string) error {
	pubKeys, err := parseEd25519PublicKeys(pubKeyRaw)
	if err != nil {
		return err
	}
	sigs, err := parseEd25519Signatures(sigText)
	if err != nil {
		return err
	}
	for _, pubKey := range pubKeys {
		for _, sig := range sigs {
			if ed25519.Verify(pubKey, manifestBytes, sig) {
				return nil
			}
		}
	}
	return errors.New("invalid Ed25519 signature")
}

func parseEd25519PublicKeys(raw string) ([]ed25519.PublicKey, error) {
	tokens := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ';' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
	})
	if len(tokens) == 0 {
		return nil, errors.New("empty Ed25519 public key")
	}
	keys := make([]ed25519.PublicKey, 0, len(tokens))
	for _, tok := range tokens {
		k, err := parseEd25519PublicKey(tok)
		if err != nil {
			return nil, err
		}
		keys = append(keys, k)
	}
	return keys, nil
}

func parseEd25519PublicKey(raw string) (ed25519.PublicKey, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, errors.New("empty Ed25519 public key")
	}
	if b, err := hex.DecodeString(s); err == nil && len(b) == ed25519.PublicKeySize {
		return ed25519.PublicKey(b), nil
	}
	if b, err := base64.StdEncoding.DecodeString(s); err == nil && len(b) == ed25519.PublicKeySize {
		return ed25519.PublicKey(b), nil
	}
	return nil, errors.New("invalid Ed25519 public key encoding")
}

func parseEd25519Signatures(raw string) ([][]byte, error) {
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		return nil, errors.New("empty Ed25519 signature")
	}
	sigs := make([][]byte, 0, len(fields))
	for _, tok := range fields {
		if b, err := hex.DecodeString(tok); err == nil && len(b) == ed25519.SignatureSize {
			sigs = append(sigs, b)
			continue
		}
		if b, err := base64.StdEncoding.DecodeString(tok); err == nil && len(b) == ed25519.SignatureSize {
			sigs = append(sigs, b)
			continue
		}
		return nil, errors.New("invalid Ed25519 signature encoding")
	}
	return sigs, nil
}

func fetchManifest(ctx context.Context, hc *http.Client, apiBase string) (Manifest, []byte, error) {
	var man Manifest
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiBase+"/dist/manifest.json", nil)
	if err != nil {
		return man, nil, err
	}
	req.Header.Set("Cache-Control", "no-cache")
	resp, err := hc.Do(req)
	if err != nil {
		return man, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return man, nil, fmt.Errorf("manifest status %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return man, nil, err
	}
	if err := json.Unmarshal(raw, &man); err != nil {
		return man, nil, err
	}
	return man, raw, nil
}

func fetchManifestSignature(ctx context.Context, hc *http.Client, targetURL string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Cache-Control", "no-cache")
	resp, err := hc.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("manifest signature status %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func fetchChecksum(ctx context.Context, hc *http.Client, targetURL string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Cache-Control", "no-cache")
	resp, err := hc.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("checksum status %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return "", err
	}
	fields := strings.Fields(string(raw))
	if len(fields) == 0 || !isHexSHA256(fields[0]) {
		return "", errors.New("invalid sha256 response")
	}
	return strings.ToLower(fields[0]), nil
}

func isHexSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func envBool(name string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(name))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// RunVersionCLI handles `<bin> version [--json]` and `--version`.
func RunVersionCLI(binaryName string, args []string) int {
	fs := flag.NewFlagSet("version", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "output version metadata as JSON")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	info := Current(binaryName)
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		_ = enc.Encode(info)
		return 0
	}
	shortSHA := info.SHA256
	if len(shortSHA) > 12 {
		shortSHA = shortSHA[:12]
	}
	extra := ""
	if info.ManagedBy != "" {
		extra += " managed-by:" + info.ManagedBy
	}
	if info.ManifestKeyPinned {
		extra += " signed-manifest:pinned"
	}
	fmt.Printf("%s %s (%s) %s/%s sha256:%s%s\n", info.Binary, info.Version, info.Commit, info.OS, info.Arch, shortSHA, extra)
	return 0
}

// RunUpdateCLI handles `<bin> update [--api URL] [--check] [--json]`.
func RunUpdateCLI(binaryName string, args []string) int {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	apiFlag := fs.String("api", "", "API base URL (defaults to STEP23_API or https://api.23step.com)")
	checkOnly := fs.Bool("check", false, "only check whether an update is available")
	asJSON := fs.Bool("json", false, "output result as JSON")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	opt := Options{
		BinaryName: binaryName,
		APIBase:    *apiFlag,
	}
	var (
		res CheckResult
		err error
	)
	if *checkOnly {
		res, err = Check(ctx, opt)
	} else {
		res, err = Update(ctx, opt)
		if err == nil {
			recordAutoCheck(binaryName, res.RemoteSHA256, res.Updated)
		}
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s update: %s\n", binaryName, err)
		return 1
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		_ = enc.Encode(res)
		return 0
	}
	if *checkOnly {
		if res.UpdateAvailable {
			if res.ManagedBy != "" && res.UpgradeCommand != "" {
				fmt.Printf("update available: %s (%s -> %s); managed by %s — run: %s\n", res.Asset, shortDigest(res.CurrentSHA256), shortDigest(res.RemoteSHA256), res.ManagedBy, res.UpgradeCommand)
			} else {
				fmt.Printf("update available: %s (%s -> %s)\n", res.Asset, shortDigest(res.CurrentSHA256), shortDigest(res.RemoteSHA256))
			}
		} else {
			fmt.Printf("%s is up to date (%s, sha256:%s)\n", binaryName, res.CurrentVersion, shortDigest(res.CurrentSHA256))
		}
		return 0
	}
	if res.Updated {
		ver := res.RemoteVersion
		if ver == "" {
			ver = shortDigest(res.RemoteSHA256)
		}
		fmt.Printf("updated %s to %s (%s)\n", res.TargetPath, ver, shortDigest(res.RemoteSHA256))
	} else if res.UpdateAvailable && res.ManagedBy != "" {
		fmt.Printf("%s is managed by %s; upgrade with:\n  %s\n", binaryName, res.ManagedBy, res.UpgradeCommand)
	} else {
		fmt.Printf("%s is already up to date (%s, sha256:%s)\n", binaryName, res.CurrentVersion, shortDigest(res.CurrentSHA256))
	}
	return 0
}

// RunInternalAutoUpdate handles the silent detached `__internal-auto-update` child invocation.
func RunInternalAutoUpdate(binaryName string, args []string) int {
	fs := flag.NewFlagSet(InternalAutoUpdateSubcommand, flag.ContinueOnError)
	apiFlag := fs.String("api", "", "API base URL")
	fs.SetOutput(io.Discard)
	if err := fs.Parse(args); err != nil {
		return 0
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	res, err := Update(ctx, Options{BinaryName: binaryName, APIBase: *apiFlag})
	if err == nil {
		recordAutoCheck(binaryName, res.RemoteSHA256, res.Updated)
	} else {
		recordAutoCheck(binaryName, SelfSHA256(), false)
	}
	return 0
}

func shortDigest(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}
