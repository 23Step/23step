// Package launcher spawns supported headless coding-agent CLI sessions from
// the local 23step daemon without shell interpolation.
package launcher

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/23Step/23step/cli/pkg/contract"
)

const maxOutputTailBytes = 2048

// Options configures local CLI execution for claimed SessionLaunchJob entries.
type Options struct {
	AllowFullAuto bool
	HomeDir       string
	LogDir        string
	LookPath      func(file string) (string, error)
	OnStatus      func(contract.UpdateSessionLaunchStatusRequest)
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
	fail := func(preview, logPath string, err error) (*Handle, error) {
		if opt.OnStatus != nil {
			opt.OnStatus(contract.UpdateSessionLaunchStatusRequest{
				Status:         contract.LaunchStatusFailed,
				LogPath:        logPath,
				CommandPreview: preview,
				Error:          truncateTail(err.Error(), 1024),
			})
		}
		return nil, err
	}

	jobID := strings.TrimSpace(job.ID)
	if !contract.IsSafeLaunchID(jobID) {
		return fail("", "", fmt.Errorf("invalid launch job id %q", job.ID))
	}

	permMode, ok := contract.NormalizePermissionMode(job.PermissionMode)
	if !ok {
		return fail("", "", fmt.Errorf("unsupported permission mode %q", job.PermissionMode))
	}
	if permMode == contract.LaunchPermFullAuto && !opt.AllowFullAuto {
		return fail("", "", fmt.Errorf("full-auto launches are disabled on this daemon; restart with `23step reconcile --watch --allow-full-auto` or set STEP23_LAUNCH_ALLOW_FULL_AUTO=1"))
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
		return fail(preview, "", fmt.Errorf("binary %q is not in the allowed harness CLI list", binary))
	}

	homeDir := strings.TrimSpace(opt.HomeDir)
	if homeDir == "" {
		homeDir, _ = os.UserHomeDir()
	}

	info := contract.CanonicalLaunchHarness(job.Harness)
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
		st, statErr := os.Stat(cleanWS)
		if statErr != nil || !st.IsDir() {
			return fail(preview, "", fmt.Errorf("workspace directory does not exist on this host: %s", cleanWS))
		}
		workDir = cleanWS
	}

	lookPath := opt.LookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	binPath, err := lookPath(binary)
	if err != nil || strings.TrimSpace(binPath) == "" {
		return fail(preview, "", fmt.Errorf("%s CLI (%s) was not found in PATH on this host", info.Label, binary))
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
	cmd.Env = cleanChildEnv(os.Environ())
	configureDetachedProcess(cmd)

	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return fail(preview, logPath, fmt.Errorf("start %s: %w", binary, err))
	}

	pid := 0
	if cmd.Process != nil {
		pid = cmd.Process.Pid
	}

	if opt.OnStatus != nil {
		opt.OnStatus(contract.UpdateSessionLaunchStatusRequest{
			Status:         contract.LaunchStatusRunning,
			PID:            pid,
			LogPath:        logPath,
			CommandPreview: preview,
		})
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		waitErr := cmd.Wait()
		_ = logFile.Close()
		tail := readLogTail(logPath, maxOutputTailBytes)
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
					LogPath:        logPath,
					CommandPreview: preview,
					OutputTail:     tail,
					Error:          fmt.Sprintf("%s exited with status %d", binary, exitCode),
					ExitCode:       &exitCode,
				})
			}
			return
		}
		if opt.OnStatus != nil {
			opt.OnStatus(contract.UpdateSessionLaunchStatusRequest{
				Status:         contract.LaunchStatusCompleted,
				PID:            pid,
				LogPath:        logPath,
				CommandPreview: preview,
				OutputTail:     tail,
				ExitCode:       &exitCode,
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

// cleanChildEnv removes inherited parent session/surface variables so a CLI launched
// by a daemon originally spawned inside an IDE or App does not inherit stale run IDs
// or Antigravity surface paths.
func cleanChildEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		key, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		switch strings.ToUpper(strings.TrimSpace(key)) {
		case "ANTIGRAVITY_APP_DATA_DIR",
			"ANTIGRAVITY_SURFACE",
			"STEP23_HARNESS",
			"STEP23_RUN_ID",
			"STEP23_SESSION_ID",
			"STEP23_CONVERSATION_ID",
			"STEP23_STATE_DIR":
			continue
		}
		out = append(out, kv)
	}
	return out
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
