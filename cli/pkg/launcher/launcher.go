// Package launcher spawns supported headless coding-agent CLI sessions from
// the local 23step daemon without shell interpolation.
package launcher

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"unicode/utf8"

	"github.com/23Step/23step/cli/pkg/contract"
)

const maxOutputTailBytes = 2048

// Options configures local CLI execution for claimed SessionLaunchJob entries.
type Options struct {
	AllowFullAuto       bool
	AllowedWorkspaces   []string
	DisablePIIRedaction bool
	HomeDir             string
	LogDir              string
	LookPath            func(file string) (string, error)
	OnStatus            func(contract.UpdateSessionLaunchStatusRequest)
}

// Handle tracks an asynchronous detached CLI process started by StartDetached.
type Handle struct {
	PID            int
	LogPath        string
	CommandPreview string
	Done           <-chan struct{}
}

// DefaultLogDir returns the user-private directory used to store per-launch CLI logs.
func DefaultLogDir(homeDir string) string {
	home := strings.TrimSpace(homeDir)
	if home == "" {
		if xdg := strings.TrimSpace(os.Getenv("XDG_DATA_HOME")); xdg != "" {
			return filepath.Join(xdg, "23step", "launches")
		}
		if h, err := os.UserHomeDir(); err == nil && h != "" {
			home = h
		}
	}
	if home != "" {
		return filepath.Join(home, ".local", "share", "23step", "launches")
	}
	return filepath.Join(os.TempDir(), fmt.Sprintf("23step-launches-%d", os.Getuid()))
}

// EnvEnableLaunches reports whether STEP23_ENABLE_LAUNCHES opts this daemon into
// polling and executing remote session launch jobs. Defaults to false (opt-in).
func EnvEnableLaunches() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("STEP23_ENABLE_LAUNCHES"))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// EnvAllowedWorkspaces parses STEP23_LAUNCH_ALLOWED_WORKSPACES (OS path-list separated).
func EnvAllowedWorkspaces() []string {
	return ParseAllowedWorkspaces(os.Getenv("STEP23_LAUNCH_ALLOWED_WORKSPACES"))
}

// ParseAllowedWorkspaces splits an OS path-list string into clean absolute local roots.
func ParseAllowedWorkspaces(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for _, entry := range filepath.SplitList(raw) {
		clean := contract.CleanLocalWorkspacePath(entry)
		if clean == "" || seen[clean] {
			continue
		}
		seen[clean] = true
		out = append(out, clean)
	}
	return out
}

// EnvAllowFullAuto reports whether STEP23_LAUNCH_ALLOW_FULL_AUTO enables full-auto mode.
func EnvAllowFullAuto() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("STEP23_LAUNCH_ALLOW_FULL_AUTO"))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// StartDetached validates job, spawns the harness CLI directly via exec.Command
// (never through a shell) in a detached process group, logs stdout/stderr to a
// 0600 file under LogDir, reports status transitions through opt.OnStatus, and
// returns immediately once the process starts.
func StartDetached(job contract.SessionLaunchJob, opt Options) (*Handle, error) {
	safeLogName := func(p string) string {
		p = strings.TrimSpace(p)
		if p == "" {
			return ""
		}
		return filepath.Base(p)
	}
	fail := func(preview, logPath string, err error) (*Handle, error) {
		if opt.OnStatus != nil {
			redErr, _, _ := contract.RedactTracePII(err.Error(), !opt.DisablePIIRedaction)
			redPrev, _, _ := contract.RedactTracePII(preview, !opt.DisablePIIRedaction)
			opt.OnStatus(contract.UpdateSessionLaunchStatusRequest{
				Status:         contract.LaunchStatusFailed,
				LogPath:        safeLogName(logPath),
				CommandPreview: truncateTail(redPrev, 1024),
				Error:          truncateTail(redErr, 1024),
			})
		}
		return nil, err
	}

	jobID := strings.TrimSpace(job.ID)
	if !contract.IsSafeLaunchID(jobID) {
		return fail("", "", fmt.Errorf("invalid launch job id %q", job.ID))
	}
	if job.Mode == contract.LaunchModeSidecar {
		return fail("", "", fmt.Errorf("sidecar follow-up jobs are delivered by `23step sidecar` inside Antigravity App, not the CLI launcher"))
	}

	permMode, ok := contract.NormalizePermissionMode(job.PermissionMode)
	if !ok {
		return fail("", "", fmt.Errorf("unsupported permission mode %q", job.PermissionMode))
	}
	if permMode == contract.LaunchPermFullAuto && !opt.AllowFullAuto {
		return fail("", "", fmt.Errorf("full-auto launches are disabled on this daemon; restart with `23step reconcile --watch --enable-launches --allow-full-auto` or set STEP23_LAUNCH_ALLOW_FULL_AUTO=1"))
	}

	prompt := strings.TrimSpace(job.EffectivePrompt)
	if prompt == "" {
		prompt = strings.TrimSpace(job.Prompt)
	}
	resumeConvID := ""
	if job.Mode == contract.LaunchModeResume {
		resumeConvID = strings.TrimSpace(job.ResumeConversationID)
		if !contract.IsSafeLaunchID(resumeConvID) {
			return fail("", "", fmt.Errorf("resume mode requires a valid conversation id"))
		}
	}

	binary, args, preview, err := contract.BuildCLILaunchSpec(job.Harness, job.Workspace, job.Model, permMode, resumeConvID, prompt)
	if err != nil {
		return fail("", "", err)
	}
	if !contract.IsAllowedLaunchBinary(binary) {
		return fail(preview, "", fmt.Errorf("binary %q is not in the allowed harness CLI list (%s)", binary, strings.Join(contract.AllowedLaunchBinaries(), ", ")))
	}

	homeDir := strings.TrimSpace(opt.HomeDir)
	if homeDir == "" {
		homeDir, _ = os.UserHomeDir()
	}

	info := contract.CanonicalLaunchHarness(job.Harness)
	if job.Mode == contract.LaunchModeResume && info.ID == "antigravity-app" {
		return fail(preview, "", fmt.Errorf("Antigravity App sessions cannot be resumed natively with agy; start a new session with MCP context instead"))
	}
	if job.Mode == contract.LaunchModeResume && info.ID == "antigravity-cli" {
		if err := verifyAntigravityCLIConversation(homeDir, resumeConvID); err != nil {
			return fail(preview, "", err)
		}
	}

	workDir := homeDir
	if strings.TrimSpace(job.Workspace) != "" {
		cleanWS := contract.CleanLocalWorkspacePath(job.Workspace)
		if cleanWS == "" {
			return fail(preview, "", fmt.Errorf("invalid workspace path %q", job.Workspace))
		}
		if contract.IsSensitiveWorkspacePath(cleanWS, homeDir) {
			return fail(preview, "", fmt.Errorf("workspace directory %s is blocked (root, system, or credential directory)", cleanWS))
		}
		st, statErr := os.Stat(cleanWS)
		if statErr != nil || !st.IsDir() {
			return fail(preview, "", fmt.Errorf("workspace directory does not exist on this host: %s", cleanWS))
		}
		resolvedWS := resolveRealDir(cleanWS)
		if contract.IsSensitiveWorkspacePath(resolvedWS, resolveRealDir(homeDir)) {
			return fail(preview, "", fmt.Errorf("workspace directory resolves to a blocked path"))
		}
		workDir = resolvedWS
	}
	if len(opt.AllowedWorkspaces) > 0 {
		if workDir == "" || !isRealWorkspaceAllowed(workDir, opt.AllowedWorkspaces) {
			return fail(preview, "", fmt.Errorf("workspace %q is outside this daemon's allowed workspaces (--allowed-workspaces / STEP23_LAUNCH_ALLOWED_WORKSPACES)", workDir))
		}
	}

	binPath, err := ResolveBinary(binary, homeDir, opt.LookPath)
	if err != nil {
		if errors.Is(err, errUnsafeWindowsWrapper) {
			return fail(preview, "", err)
		}
		return fail(preview, "", missingBinaryError(info, binary, homeDir))
	}

	logDir := strings.TrimSpace(opt.LogDir)
	if logDir == "" {
		logDir = DefaultLogDir(homeDir)
	}
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		return fail(preview, "", fmt.Errorf("create launch log dir: %w", err))
	}
	logPath := filepath.Join(logDir, jobID+".log")
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return fail(preview, "", fmt.Errorf("open launch log file: %w", err))
	}

	cmd := exec.Command(binPath, args...)
	if workDir != "" {
		cmd.Dir = workDir
	}
	cmd.Stdin = nil
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.Env = append(prependPathDir(cleanChildEnv(os.Environ()), filepath.Dir(binPath)), "STEP23_LAUNCH_ID="+jobID)
	configureDetachedProcess(cmd)

	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return fail(preview, logPath, fmt.Errorf("start %s: %w", binary, err))
	}

	pid := 0
	if cmd.Process != nil {
		pid = cmd.Process.Pid
	}

	redPreview, _, _ := contract.RedactTracePII(preview, !opt.DisablePIIRedaction)
	safePreview := truncateTail(redPreview, 1024)
	reportedLogName := filepath.Base(logPath)

	if opt.OnStatus != nil {
		opt.OnStatus(contract.UpdateSessionLaunchStatusRequest{
			Status:         contract.LaunchStatusRunning,
			PID:            pid,
			LogPath:        reportedLogName,
			CommandPreview: safePreview,
		})
	}

	done := make(chan struct{})
	harnessID := info.ID
	go func() {
		defer close(done)
		waitErr := cmd.Wait()
		_ = logFile.Close()
		tail := readRedactedLogTail(logPath, maxOutputTailBytes, !opt.DisablePIIRedaction)
		detectedSessionID := extractLaunchedSessionID(harnessID, logPath)
		exitCode := 0
		if waitErr != nil {
			exitCode = 1
			var ee *exec.ExitError
			if errors.As(waitErr, &ee) {
				exitCode = ee.ExitCode()
			}
			if opt.OnStatus != nil {
				opt.OnStatus(contract.UpdateSessionLaunchStatusRequest{
					Status:         contract.LaunchStatusFailed,
					PID:            pid,
					LogPath:        reportedLogName,
					CommandPreview: safePreview,
					OutputTail:     tail,
					Error:          fmt.Sprintf("%s exited with status %d", binary, exitCode),
					ExitCode:       &exitCode,
					SessionID:      detectedSessionID,
				})
			}
			return
		}
		if opt.OnStatus != nil {
			opt.OnStatus(contract.UpdateSessionLaunchStatusRequest{
				Status:         contract.LaunchStatusCompleted,
				PID:            pid,
				LogPath:        reportedLogName,
				CommandPreview: safePreview,
				OutputTail:     tail,
				ExitCode:       &exitCode,
				SessionID:      detectedSessionID,
			})
		}
	}()

	return &Handle{
		PID:            pid,
		LogPath:        logPath,
		CommandPreview: preview,
		Done:           done,
	}, nil
}

func verifyAntigravityCLIConversation(homeDir, convID string) error {
	if homeDir == "" {
		return fmt.Errorf("cannot verify ~/.gemini/antigravity-cli store: home directory unknown")
	}
	if hasAntigravityStoreConv(homeDir, "antigravity-cli", convID) {
		return nil
	}
	if hasAntigravityStoreConv(homeDir, "antigravity", convID) {
		return fmt.Errorf("conversation %s belongs to Antigravity App (~/.gemini/antigravity), not Antigravity CLI (~/.gemini/antigravity-cli); start a new Antigravity CLI session with MCP context instead", convID)
	}
	if hasAntigravityStoreConv(homeDir, "antigravity-ide", convID) {
		return fmt.Errorf("conversation %s belongs to Antigravity IDE (~/.gemini/antigravity-ide), not Antigravity CLI (~/.gemini/antigravity-cli); start a new Antigravity CLI session with MCP context instead", convID)
	}
	return fmt.Errorf("conversation %s was not found in ~/.gemini/antigravity-cli; start a new Antigravity CLI session with MCP context instead", convID)
}

func hasAntigravityStoreConv(homeDir, storeName, convID string) bool {
	if !contract.IsSafeLaunchID(convID) {
		return false
	}
	root := filepath.Join(homeDir, ".gemini", storeName)
	candidates := []string{
		filepath.Join(root, "brain", convID),
		filepath.Join(root, "conversations", convID+".db"),
		filepath.Join(root, "conversations", convID+".pb"),
	}
	for _, p := range candidates {
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	return false
}

var errUnsafeWindowsWrapper = errors.New("refusing to execute Windows script wrapper via cmd.exe; install the native .exe CLI binary instead")

func isUnsafeWindowsWrapper(path string) bool {
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(path)))
	switch ext {
	case ".cmd", ".bat", ".ps1", ".vbs", ".js", ".jse", ".wsf", ".wsh":
		return true
	default:
		return false
	}
}

func resolveRealDir(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if real, err := filepath.EvalSymlinks(p); err == nil && strings.TrimSpace(real) != "" {
		return real
	}
	return filepath.Clean(p)
}

func isRealWorkspaceAllowed(realWS string, allowed []string) bool {
	roots := make([]string, 0, len(allowed)*2)
	for _, r := range allowed {
		clean := contract.CleanLocalWorkspacePath(r)
		if clean == "" {
			continue
		}
		roots = append(roots, clean)
		if rr := resolveRealDir(clean); rr != "" && rr != clean {
			roots = append(roots, rr)
		}
	}
	return contract.IsWorkspaceAllowed(realWS, roots)
}

// ResolveBinary locates a vetted harness CLI binary. When customLookPath is provided,
// only customLookPath is consulted (preserving hermetic unit tests). Otherwise it tries
// exec.LookPath first and falls back to common user/system CLI install directories so
// daemons started under minimal launchd/systemd/GUI PATH values still locate CLIs such
// as Homebrew's /opt/homebrew/bin/agy or ~/.local/bin/claude.
func ResolveBinary(binary, homeDir string, customLookPath func(string) (string, error)) (string, error) {
	bin := strings.TrimSpace(binary)
	if !contract.IsAllowedLaunchBinary(bin) {
		return "", fmt.Errorf("binary %q is not in the allowed harness CLI list (%s)", binary, strings.Join(contract.AllowedLaunchBinaries(), ", "))
	}
	if customLookPath != nil {
		p, err := customLookPath(bin)
		p = strings.TrimSpace(p)
		if err != nil || p == "" {
			if err == nil {
				err = exec.ErrNotFound
			}
			return "", err
		}
		if runtime.GOOS == "windows" && isUnsafeWindowsWrapper(p) {
			return "", fmt.Errorf("%s (%s): %w", bin, p, errUnsafeWindowsWrapper)
		}
		return p, nil
	}
	if p, err := exec.LookPath(bin); err == nil && strings.TrimSpace(p) != "" {
		if runtime.GOOS == "windows" && isUnsafeWindowsWrapper(p) {
			// Skip cmd.exe script wrappers and try native .exe fallback candidates first.
		} else {
			return p, nil
		}
	}
	home := strings.TrimSpace(homeDir)
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	for _, cand := range fallbackBinaryCandidates(bin, home) {
		if isExecutableFile(cand) {
			return cand, nil
		}
	}
	if runtime.GOOS == "windows" {
		if p, err := exec.LookPath(bin); err == nil && isUnsafeWindowsWrapper(p) {
			return "", fmt.Errorf("%s (%s): %w", bin, p, errUnsafeWindowsWrapper)
		}
	}
	return "", exec.ErrNotFound
}

func fallbackBinaryCandidates(binary, homeDir string) []string {
	var dirs []string
	var names []string
	if runtime.GOOS == "windows" {
		// Never include .cmd/.bat wrappers — they execute through cmd.exe and break direct argv isolation.
		names = []string{binary + ".exe", binary}
		if localAppData := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); localAppData != "" {
			dirs = append(dirs,
				filepath.Join(localAppData, "Programs", binary),
				filepath.Join(localAppData, "Programs", "claude"),
			)
		}
		if homeDir != "" {
			dirs = append(dirs, filepath.Join(homeDir, ".local", "bin"))
		}
		if appData := strings.TrimSpace(os.Getenv("APPDATA")); appData != "" {
			dirs = append(dirs, filepath.Join(appData, "npm"))
		}
	} else {
		names = []string{binary}
		if homeDir != "" {
			dirs = append(dirs,
				filepath.Join(homeDir, ".local", "bin"),
				filepath.Join(homeDir, ".claude", "local"),
				filepath.Join(homeDir, ".gemini", "antigravity", "bin"),
				filepath.Join(homeDir, ".gemini", "bin"),
				filepath.Join(homeDir, ".opencode", "bin"),
				filepath.Join(homeDir, ".npm-global", "bin"),
				filepath.Join(homeDir, "bin"),
			)
		}
		dirs = append(dirs, "/opt/homebrew/bin", "/opt/homebrew/sbin", "/usr/local/bin")
	}
	out := make([]string, 0, len(dirs)*len(names))
	for _, d := range dirs {
		for _, n := range names {
			out = append(out, filepath.Join(d, n))
		}
	}
	return out
}

func isExecutableFile(path string) bool {
	fi, err := os.Stat(path)
	if err != nil || fi.IsDir() {
		return false
	}
	if runtime.GOOS == "windows" {
		return true
	}
	return fi.Mode()&0o111 != 0
}

func hasClaudeDesktop(homeDir string) bool {
	var paths []string
	switch runtime.GOOS {
	case "darwin":
		if homeDir != "" {
			paths = append(paths,
				filepath.Join(homeDir, "Library", "Application Support", "Claude", "claude-code"),
				filepath.Join(homeDir, "Applications", "Claude.app"),
			)
		}
		paths = append(paths, "/Applications/Claude.app")
	case "windows":
		if appData := strings.TrimSpace(os.Getenv("APPDATA")); appData != "" {
			paths = append(paths, filepath.Join(appData, "Claude", "claude-code"))
		}
		if localAppData := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); localAppData != "" {
			paths = append(paths, filepath.Join(localAppData, "AnthropicClaude"))
		}
	default:
		if homeDir != "" {
			paths = append(paths, filepath.Join(homeDir, ".config", "Claude", "claude-code"))
		}
	}
	for _, p := range paths {
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	return false
}

func missingBinaryError(info contract.LaunchHarnessInfo, binary, homeDir string) error {
	switch info.ID {
	case "claude":
		if hasClaudeDesktop(homeDir) {
			return fmt.Errorf("Claude Code CLI (%s) was not found in PATH on this host. Claude Desktop's built-in Code UI uses an internal app bundle without standalone CLI login. Use \"Open in Claude UI\" in Launch to pre-fill this prompt in Claude Desktop (press Enter there to send), or install the standalone CLI (curl -fsSL https://claude.ai/install.sh | bash) for unattended daemon launch and resume", binary)
		}
		return fmt.Errorf("Claude Code CLI (%s) was not found in PATH on this host. Install the standalone CLI (curl -fsSL https://claude.ai/install.sh | bash) for daemon launch, or use \"Open in Claude UI\" if Claude Desktop is installed", binary)
	case "antigravity-cli", "antigravity-app":
		return fmt.Errorf("Antigravity CLI (%s) was not found in PATH on this host. Install agy and authenticate once in an interactive session to launch sessions from the daemon", binary)
	default:
		return fmt.Errorf("%s CLI (%s) was not found in PATH on this host", info.Label, binary)
	}
}

func prependPathDir(env []string, dir string) []string {
	dir = strings.TrimSpace(dir)
	if dir == "" || dir == "." {
		return env
	}
	out := make([]string, len(env))
	copy(out, env)
	for i, kv := range out {
		key, val, ok := strings.Cut(kv, "=")
		if !ok || !strings.EqualFold(strings.TrimSpace(key), "PATH") {
			continue
		}
		for _, part := range filepath.SplitList(val) {
			if filepath.Clean(part) == filepath.Clean(dir) {
				return out
			}
		}
		if val == "" {
			out[i] = key + "=" + dir
		} else {
			out[i] = key + "=" + dir + string(os.PathListSeparator) + val
		}
		return out
	}
	return append(out, "PATH="+dir)
}

// cleanChildEnv removes inherited parent session/surface variables so a CLI launched
// by a daemon originally spawned inside an IDE, App, or nested agent session does not
// inherit stale run IDs, Antigravity surface paths, or Claude Code nesting guards.
func cleanChildEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		key, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		switch strings.ToUpper(strings.TrimSpace(key)) {
		case "AGY_REQUIRE_AUTHENTICATED_UI_BOOTSTRAP",
			"ANTIGRAVITY_AGENT",
			"ANTIGRAVITY_AGENTAPI_EXE",
			"ANTIGRAVITY_APP_DATA_DIR",
			"ANTIGRAVITY_CONVERSATION_ID",
			"ANTIGRAVITY_CSRF_TOKEN",
			"ANTIGRAVITY_LS_ADDRESS",
			"ANTIGRAVITY_LS_VERSION",
			"ANTIGRAVITY_PROJECT_ID",
			"ANTIGRAVITY_SOURCE_METADATA",
			"ANTIGRAVITY_SURFACE",
			"ANTIGRAVITY_TRAJECTORY_ID",
			"CLAUDECODE",
			"CLAUDE_CODE_ENTRYPOINT",
			"STEP23_HARNESS",
			"STEP23_RUN_ID",
			"STEP23_SESSION_ID",
			"STEP23_CONVERSATION_ID",
			"STEP23_LAUNCH_ID",
			"STEP23_STATE_DIR",
			"STEP23_TOKEN",
			"STEP23_LOCAL_TOKEN",
			"STEP23_ENABLE_LAUNCHES",
			"STEP23_LAUNCH_ALLOW_FULL_AUTO",
			"STEP23_LAUNCH_ALLOWED_WORKSPACES":
			continue
		}
		out = append(out, kv)
	}
	return out
}

func readRedactedLogTail(path string, maxBytes int64, redactPII bool) string {
	// Read a larger window before redacting so secrets near the tail boundary are
	// redacted cleanly prior to truncating to maxBytes.
	raw := readLogTail(path, maxBytes*4)
	if raw == "" {
		return ""
	}
	clean, _, _ := contract.RedactTracePII(raw, redactPII)
	return truncateTail(clean, int(maxBytes))
}

func readLogTail(path string, maxBytes int64) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.Size() <= 0 {
		return ""
	}
	size := st.Size()
	if size > maxBytes {
		if _, err := f.Seek(size-maxBytes, io.SeekStart); err != nil {
			return ""
		}
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxBytes))
	if err != nil {
		return ""
	}
	return truncateTail(string(raw), int(maxBytes))
}

func truncateTail(s string, maxBytes int) string {
	s = strings.TrimSpace(s)
	if len(s) <= maxBytes {
		return strings.ToValidUTF8(s, "")
	}
	cut := s[len(s)-maxBytes:]
	for len(cut) > 0 && !utf8.ValidString(cut) {
		cut = cut[1:]
	}
	return strings.TrimSpace(cut)
}

var reCodexSessionIDLine = regexp.MustCompile(`(?i)^session id:\s*([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})\b`)

// extractLaunchedSessionID parses structured CLI startup/stream-json session identifiers
// emitted by harnesses such as Cursor CLI (`--output-format stream-json`) and Codex CLI
// (`codex exec`) into canonical 23step session IDs.
func extractLaunchedSessionID(harnessID, logPath string) string {
	switch harnessID {
	case "cursor", "codex":
	default:
		return ""
	}
	f, err := os.Open(logPath)
	if err != nil {
		return ""
	}
	defer f.Close()

	if harnessID == "codex" {
		sc := bufio.NewScanner(io.LimitReader(f, 16*1024))
		sc.Buffer(make([]byte, 4096), 64*1024)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if m := reCodexSessionIDLine.FindStringSubmatch(line); len(m) == 2 {
				return "codex-agent-" + strings.ToLower(m[1])
			}
		}
		return ""
	}

	// Cursor CLI runs with `--output-format stream-json`; look for system/init/result frames
	// containing a safe session_id.
	sc := bufio.NewScanner(io.LimitReader(f, 128*1024))
	sc.Buffer(make([]byte, 8192), 256*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, "{") || !strings.Contains(line, "session_id") {
			continue
		}
		var frame struct {
			Type      string `json:"type"`
			SessionID string `json:"session_id"`
		}
		if json.Unmarshal([]byte(line), &frame) != nil {
			continue
		}
		t := strings.ToLower(strings.TrimSpace(frame.Type))
		if t != "system" && t != "result" && t != "init" {
			continue
		}
		sid := strings.TrimSpace(frame.SessionID)
		if contract.IsSafeLaunchID(sid) {
			return "cursor-agent-" + sanitizeLaunchSessionToken(sid)
		}
	}
	return ""
}

func sanitizeLaunchSessionToken(raw string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(raw) {
		if b.Len() >= 100 {
			break
		}
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}
