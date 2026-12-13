// Package sidecar implements the Antigravity App sidecar that delivers
// follow-up prompts from the 23step Live Widget, Desktop Overlay, and Replay UI
// directly into existing Antigravity App conversations via `agentapi send-message`.
//
// Only Antigravity App UI sessions (`mode == "sidecar"`, `harness == "antigravity-app"`)
// are handled here; all other harnesses continue to use standard Launch/Resume.
package sidecar

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/23Step/23step/cli/internal/agent"
	"github.com/23Step/23step/cli/pkg/client"
	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/cli/pkg/reconcile"
)

const (
	// SidecarID is the directory name under ~/.gemini/config/sidecars/.
	SidecarID = "23step-followup"
	// DefaultSafetyPollInterval is the fallback sweep interval while SSE is healthy.
	DefaultSafetyPollInterval = 60 * time.Second
	// DefaultFallbackPollInterval is the sweep interval while SSE is disconnected.
	DefaultFallbackPollInterval = 15 * time.Second
	// DefaultDeliverTimeout bounds a single `agentapi send-message` invocation.
	DefaultDeliverTimeout = 30 * time.Second
	maxOutputTailBytes    = 2048
)

// SidecarManifest matches Antigravity's documented sidecar.json schema
// (https://antigravity.google/docs/sidecars).
type SidecarManifest struct {
	DisplayName   string            `json:"display_name,omitempty"`
	Description   string            `json:"description,omitempty"`
	Command       string            `json:"command"`
	Args          []string          `json:"args,omitempty"`
	RestartPolicy string            `json:"restart_policy,omitempty"`
	Env           map[string]string `json:"env,omitempty"`
}

// InstallOptions controls `23step sidecar install` / `uninstall` / `status`.
type InstallOptions struct {
	HomeDir    string
	BinaryPath string
	API        string
	TokenFile  string
	Enable     bool
}

// InstallStatus describes whether the Antigravity App sidecar is installed & enabled.
type InstallStatus struct {
	SidecarID        string `json:"sidecar_id"`
	SidecarDir       string `json:"sidecar_dir"`
	ManifestPath     string `json:"manifest_path"`
	ConfigPath       string `json:"config_path"`
	Installed        bool   `json:"installed"`
	Enabled          bool   `json:"enabled"`
	Command           string   `json:"command,omitempty"`
	Args              []string `json:"args,omitempty"`
	APIURL            string   `json:"api_url,omitempty"`
	AgentAPIAvailable bool     `json:"agentapi_available"`
	AgentAPIPath      string   `json:"agentapi_path,omitempty"`
}

// DeliverOptions configures direct execution of `agentapi send-message`.
type DeliverOptions struct {
	LookPath            func(file string) (string, error)
	DisablePIIRedaction bool
	Timeout             time.Duration
	OnStatus            func(contract.UpdateSessionLaunchStatusRequest)
}

// RunOptions configures the long-running event-driven sidecar loop.
type RunOptions struct {
	API                 string
	Token               string
	TokenSource         client.TokenSource
	Hostname            string
	StateDir            string
	CLIVersion          string
	SafetyPollInterval  time.Duration
	FallbackPollInterval time.Duration
	DeliverTimeout      time.Duration
	DisablePIIRedaction bool
	LookPath            func(file string) (string, error)
	Log                 io.Writer
}

// RunStats summarizes one claim+delivery sweep.
type RunStats struct {
	Claimed   int `json:"claimed"`
	Delivered int `json:"delivered"`
	Failed    int `json:"failed"`
}

func resolveHomeDir(home string) (string, error) {
	if h := strings.TrimSpace(home); h != "" {
		return h, nil
	}
	h, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(h) == "" {
		return "", fmt.Errorf("cannot determine home directory")
	}
	return h, nil
}

// ManifestPath returns ~/.gemini/config/sidecars/23step-followup/sidecar.json.
func ManifestPath(homeDir string) string {
	return filepath.Join(homeDir, ".gemini", "config", "sidecars", SidecarID, "sidecar.json")
}

// ConfigPath returns ~/.gemini/config/config.json.
func ConfigPath(homeDir string) string {
	return filepath.Join(homeDir, ".gemini", "config", "config.json")
}

// ResolveAgentAPI locates Antigravity's `agentapi` CLI executable.
// See ResolveAgentAPICommand for prefix arguments needed when falling back to
// ANTIGRAVITY_AGENTAPI_EXE (which points to Antigravity's language_server binary).
func ResolveAgentAPI(customLookPath func(string) (string, error)) (string, error) {
	binPath, _, err := ResolveAgentAPICommand(customLookPath)
	return binPath, err
}

// ResolveAgentAPICommand locates Antigravity's `agentapi` CLI executable and
// any required subcommand prefix arguments.
//
// Antigravity App puts the `agentapi` wrapper on PATH and also sets
// ANTIGRAVITY_AGENTAPI_EXE to its `language_server` binary (which requires
// `agentapi` as argv[1]). Checking PATH first avoids booting a bare
// `language_server` daemon, and falling back to ANTIGRAVITY_AGENTAPI_EXE
// prepends `"agentapi"` whenever the target binary is not itself named agentapi.
func ResolveAgentAPICommand(customLookPath func(string) (string, error)) (string, []string, error) {
	if customLookPath != nil {
		p, err := customLookPath("agentapi")
		p = strings.TrimSpace(p)
		if err != nil || p == "" {
			if err == nil {
				err = exec.ErrNotFound
			}
			return "", nil, err
		}
		return p, nil, nil
	}
	if p, err := exec.LookPath("agentapi"); err == nil && strings.TrimSpace(p) != "" {
		return p, nil, nil
	}
	if envExe := strings.TrimSpace(os.Getenv("ANTIGRAVITY_AGENTAPI_EXE")); envExe != "" {
		if st, err := os.Stat(envExe); err == nil && !st.IsDir() {
			base := strings.ToLower(filepath.Base(envExe))
			if !strings.Contains(base, "agentapi") {
				return envExe, []string{"agentapi"}, nil
			}
			return envExe, nil, nil
		}
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		cand := filepath.Join(home, ".gemini", "antigravity", "bin", "agentapi")
		if st, serr := os.Stat(cand); serr == nil && !st.IsDir() {
			return cand, nil, nil
		}
	}
	return "", nil, fmt.Errorf("agentapi executable not found on PATH; this sidecar must be launched by Antigravity App (run `23step sidecar install` and restart Antigravity App)")
}

// Install writes ~/.gemini/config/sidecars/23step-followup/sidecar.json and
// optionally enables it inside ~/.gemini/config/config.json (preserving all existing keys).
func Install(opt InstallOptions) (InstallStatus, error) {
	home, err := resolveHomeDir(opt.HomeDir)
	if err != nil {
		return InstallStatus{}, err
	}
	bin := strings.TrimSpace(opt.BinaryPath)
	if bin == "" {
		if exe, eerr := os.Executable(); eerr == nil && strings.TrimSpace(exe) != "" {
			if real, rerr := filepath.EvalSymlinks(exe); rerr == nil && strings.TrimSpace(real) != "" {
				bin = real
			} else {
				bin = exe
			}
		} else {
			bin = "23step"
		}
	}

	args := []string{"sidecar", "run"}
	if api := strings.TrimSpace(opt.API); api != "" {
		args = append(args, "--api", api)
	}
	if tf := strings.TrimSpace(opt.TokenFile); tf != "" {
		args = append(args, "--token-file", tf)
	}

	manifest := SidecarManifest{
		DisplayName:   "23step Follow-Up Prompts",
		Description:   "Delivers follow-up prompts from the 23step Live Widget, Desktop Overlay, and Replay UI directly into Antigravity App conversations.",
		Command:       bin,
		Args:          args,
		RestartPolicy: "always",
	}

	mPath := ManifestPath(home)
	if err := os.MkdirAll(filepath.Dir(mPath), 0o755); err != nil {
		return InstallStatus{}, fmt.Errorf("create sidecar dir: %w", err)
	}
	raw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return InstallStatus{}, err
	}
	raw = append(raw, '\n')
	if err := writeFileAtomic(mPath, raw, 0o644); err != nil {
		return InstallStatus{}, fmt.Errorf("write sidecar.json: %w", err)
	}

	if opt.Enable {
		if err := setSidecarEnabledInConfig(ConfigPath(home), true, false); err != nil {
			return InstallStatus{}, err
		}
	}
	return Status(opt)
}

// Uninstall removes ~/.gemini/config/sidecars/23step-followup/ and removes its
// entry from ~/.gemini/config/config.json if present.
func Uninstall(opt InstallOptions) error {
	home, err := resolveHomeDir(opt.HomeDir)
	if err != nil {
		return err
	}
	dir := filepath.Dir(ManifestPath(home))
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("remove sidecar dir: %w", err)
	}
	cfgPath := ConfigPath(home)
	if _, err := os.Stat(cfgPath); err == nil {
		if err := setSidecarEnabledInConfig(cfgPath, false, true); err != nil {
			return err
		}
	}
	return nil
}

// Status reports whether the Antigravity App sidecar manifest exists and is enabled.
func Status(opt InstallOptions) (InstallStatus, error) {
	home, err := resolveHomeDir(opt.HomeDir)
	if err != nil {
		return InstallStatus{}, err
	}
	mPath := ManifestPath(home)
	cPath := ConfigPath(home)
	st := InstallStatus{
		SidecarID:    SidecarID,
		SidecarDir:   filepath.Dir(mPath),
		ManifestPath: mPath,
		ConfigPath:   cPath,
	}
	if raw, err := os.ReadFile(mPath); err == nil {
		var m SidecarManifest
		if json.Unmarshal(raw, &m) == nil && strings.TrimSpace(m.Command) != "" {
			st.Installed = true
			st.Command = m.Command
			st.Args = m.Args
		}
	}
	if raw, err := os.ReadFile(cPath); err == nil {
		var doc map[string]any
		if json.Unmarshal(raw, &doc) == nil {
			if scs, ok := doc["sidecars"].(map[string]any); ok {
				if entry, ok := scs[SidecarID].(map[string]any); ok {
					if en, ok := entry["enabled"].(bool); ok {
						st.Enabled = en
					}
				}
			}
		}
	}
	if p, err := ResolveAgentAPI(nil); err == nil && p != "" {
		st.AgentAPIAvailable = true
		st.AgentAPIPath = p
	}
	return st, nil
}

func setSidecarEnabledInConfig(cfgPath string, enabled, removeEntry bool) error {
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		return fmt.Errorf("create gemini config dir: %w", err)
	}
	doc := map[string]any{}
	if raw, err := os.ReadFile(cfgPath); err == nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &doc); err != nil {
			return fmt.Errorf("parse %s: %w", cfgPath, err)
		}
		if doc == nil {
			doc = map[string]any{}
		}
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read %s: %w", cfgPath, err)
	}

	scs, _ := doc["sidecars"].(map[string]any)
	if removeEntry {
		if scs != nil {
			delete(scs, SidecarID)
			if len(scs) == 0 {
				delete(doc, "sidecars")
			} else {
				doc["sidecars"] = scs
			}
		}
	} else {
		if scs == nil {
			scs = map[string]any{}
		}
		entry, _ := scs[SidecarID].(map[string]any)
		if entry == nil {
			entry = map[string]any{}
		}
		entry["enabled"] = enabled
		scs[SidecarID] = entry
		doc["sidecars"] = scs
	}

	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	out = append(out, '\n')
	return writeFileAtomic(cfgPath, out, 0o600)
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".23step-tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// DeliverJob validates a claimed sidecar follow-up job and executes
// `agentapi send-message <conversation_id> <prompt>` directly (never via a shell).
func DeliverJob(ctx context.Context, job contract.SessionLaunchJob, opt DeliverOptions) error {
	reportFail := func(preview, tail string, exitCode *int, err error) error {
		if opt.OnStatus != nil {
			redErr, _, _ := contract.RedactTracePII(err.Error(), !opt.DisablePIIRedaction)
			redPrev, _, _ := contract.RedactTracePII(preview, !opt.DisablePIIRedaction)
			redTail, _, _ := contract.RedactTracePII(tail, !opt.DisablePIIRedaction)
			opt.OnStatus(contract.UpdateSessionLaunchStatusRequest{
				Status:         contract.LaunchStatusFailed,
				CommandPreview: truncateTail(redPrev, 1024),
				OutputTail:     truncateTail(redTail, maxOutputTailBytes),
				Error:          truncateTail(redErr, 1024),
				ExitCode:       exitCode,
				SessionID:      strings.TrimSpace(job.ResumeSessionID),
			})
		}
		return err
	}

	if job.Mode != contract.LaunchModeSidecar {
		return reportFail("", "", nil, fmt.Errorf("refusing non-sidecar launch mode %q", job.Mode))
	}
	if contract.CanonicalLaunchHarness(job.Harness).ID != "antigravity-app" {
		return reportFail("", "", nil, fmt.Errorf("sidecar only supports antigravity-app conversations (got %q)", job.Harness))
	}
	convID := strings.TrimSpace(job.ResumeConversationID)
	if !contract.IsSafeLaunchID(convID) {
		return reportFail("", "", nil, fmt.Errorf("invalid Antigravity conversation id %q", job.ResumeConversationID))
	}
	prompt := strings.TrimSpace(job.EffectivePrompt)
	if prompt == "" {
		prompt = strings.TrimSpace(job.Prompt)
	}
	if prompt == "" {
		return reportFail("", "", nil, fmt.Errorf("follow-up prompt is empty"))
	}
	if strings.ContainsRune(prompt, '\x00') {
		return reportFail("", "", nil, fmt.Errorf("follow-up prompt contains null byte"))
	}

	preview := contract.FormatSidecarCommandPreview(convID, prompt)
	binPath, prefixArgs, err := ResolveAgentAPICommand(opt.LookPath)
	if err != nil {
		return reportFail(preview, "", nil, err)
	}

	timeout := opt.Timeout
	if timeout <= 0 {
		timeout = DefaultDeliverTimeout
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// Execute agentapi directly without a shell so user prompt text can never be shell-interpreted.
	// Use --as-user so the follow-up continues the Antigravity App conversation as a user prompt,
	// and `--` so prompts starting with `-` are never parsed as CLI flags.
	argv := make([]string, 0, len(prefixArgs)+5)
	argv = append(argv, prefixArgs...)
	argv = append(argv, "send-message", "--as-user", "--", convID, prompt)
	cmd := exec.CommandContext(runCtx, binPath, argv...)
	cmd.Stdin = nil
	var outBuf cappedTailBuffer
	outBuf.max = maxOutputTailBytes * 4
	cmd.Stdout = &outBuf
	cmd.Stderr = &outBuf

	if err := cmd.Start(); err != nil {
		return reportFail(preview, "", nil, fmt.Errorf("start agentapi: %w", err))
	}
	pid := 0
	if cmd.Process != nil {
		pid = cmd.Process.Pid
	}
	redPrev, _, _ := contract.RedactTracePII(preview, !opt.DisablePIIRedaction)
	safePrev := truncateTail(redPrev, 1024)
	if opt.OnStatus != nil {
		opt.OnStatus(contract.UpdateSessionLaunchStatusRequest{
			Status:         contract.LaunchStatusRunning,
			PID:            pid,
			CommandPreview: safePrev,
			SessionID:      strings.TrimSpace(job.ResumeSessionID),
		})
	}

	waitErr := cmd.Wait()
	rawTail := outBuf.String()
	redTail, _, _ := contract.RedactTracePII(rawTail, !opt.DisablePIIRedaction)
	safeTail := truncateTail(redTail, maxOutputTailBytes)
	exitCode := 0
	if waitErr != nil {
		exitCode = 1
		var ee *exec.ExitError
		if errors.As(waitErr, &ee) {
			exitCode = ee.ExitCode()
		}
		errMsg := fmt.Sprintf("agentapi send-message exited with status %d", exitCode)
		if safeTail != "" {
			errMsg += ": " + truncateTail(safeTail, 300)
		}
		return reportFail(safePrev, safeTail, &exitCode, errors.New(errMsg))
	}
	if opt.OnStatus != nil {
		opt.OnStatus(contract.UpdateSessionLaunchStatusRequest{
			Status:         contract.LaunchStatusCompleted,
			PID:            pid,
			CommandPreview: safePrev,
			OutputTail:     safeTail,
			ExitCode:       &exitCode,
			SessionID:      strings.TrimSpace(job.ResumeSessionID),
		})
	}
	return nil
}

// RunOnce claims any pending Antigravity App sidecar follow-up jobs for this host
// and delivers them via `agentapi send-message`.
func RunOnce(ctx context.Context, cl *client.Client, opt RunOptions) (RunStats, error) {
	var stats RunStats
	if cl == nil {
		return stats, fmt.Errorf("api client is required")
	}
	host := agent.ResolveHostname(opt.Hostname)
	if contract.NormalizeHostname(host) == "" {
		return stats, fmt.Errorf("hostname could not be determined")
	}
	stateDir := strings.TrimSpace(opt.StateDir)
	if stateDir == "" {
		stateDir = reconcile.DefaultStateDir()
	}
	machineID := reconcile.LoadOrCreateMachineID(stateDir)
	claimCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	resp, err := cl.ClaimSessionLaunches(claimCtx, contract.ClaimSessionLaunchesRequest{
		Hostname:   host,
		MachineID:  machineID,
		Limit:      4,
		CLIVersion: opt.CLIVersion,
		Modes:      []string{contract.LaunchModeSidecar},
	})
	if err != nil {
		return stats, err
	}
	if len(resp.Launches) == 0 {
		return stats, nil
	}
	stats.Claimed = len(resp.Launches)
	for _, job := range resp.Launches {
		jobID := job.ID
		derr := DeliverJob(ctx, job, DeliverOptions{
			LookPath:            opt.LookPath,
			DisablePIIRedaction: opt.DisablePIIRedaction,
			Timeout:             opt.DeliverTimeout,
			OnStatus: func(upd contract.UpdateSessionLaunchStatusRequest) {
				sctx, scancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer scancel()
				_ = cl.UpdateSessionLaunchStatus(sctx, jobID, upd)
			},
		})
		if derr != nil {
			stats.Failed++
			if opt.Log != nil {
				fmt.Fprintf(opt.Log, "23step sidecar: deliver %s failed: %v\n", jobID, derr)
			}
		} else {
			stats.Delivered++
			if opt.Log != nil {
				fmt.Fprintf(opt.Log, "23step sidecar: delivered follow-up %s to conversation %s\n", jobID, job.ResumeConversationID)
			}
		}
	}
	return stats, nil
}

// RunLoop runs the persistent event-driven sidecar loop:
//   - Subscribes to /app/live/events over a single SSE connection per machine.
//   - Wakes immediately on `launch_created` (or stream reconnect) to claim & deliver.
//   - Uses a slow safety-net timer (60s when SSE connected, 15s fallback) so idle
//     Cloud/Postgres load stays near zero.
func RunLoop(ctx context.Context, cl *client.Client, opt RunOptions) error {
	if cl == nil {
		return fmt.Errorf("api client is required")
	}
	safetyInterval := opt.SafetyPollInterval
	if safetyInterval <= 0 {
		safetyInterval = DefaultSafetyPollInterval
	}
	fallbackInterval := opt.FallbackPollInterval
	if fallbackInterval <= 0 {
		fallbackInterval = DefaultFallbackPollInterval
	}

	wakeCh := make(chan struct{}, 1)
	triggerWake := func() {
		select {
		case wakeCh <- struct{}{}:
		default:
		}
	}

	var sseHealthy atomic.Bool
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		runSSEWatcher(ctx, cl, &sseHealthy, triggerWake, opt.Log)
	}()

	// Initial claim pass on startup.
	if _, err := RunOnce(ctx, cl, opt); err != nil && opt.Log != nil && ctx.Err() == nil {
		fmt.Fprintf(opt.Log, "23step sidecar: initial claim error: %v\n", err)
	}

	nextDelay := func() time.Duration {
		if sseHealthy.Load() {
			return safetyInterval
		}
		return fallbackInterval
	}
	timer := time.NewTimer(nextDelay())
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			wg.Wait()
			return nil
		case <-wakeCh:
			for {
				stats, err := RunOnce(ctx, cl, opt)
				if err != nil {
					if opt.Log != nil && ctx.Err() == nil {
						fmt.Fprintf(opt.Log, "23step sidecar: claim error: %v\n", err)
					}
					break
				}
				if stats.Claimed < 4 || ctx.Err() != nil {
					break
				}
			}
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(nextDelay())
		case <-timer.C:
			if _, err := RunOnce(ctx, cl, opt); err != nil && opt.Log != nil && ctx.Err() == nil {
				fmt.Fprintf(opt.Log, "23step sidecar: sweep error: %v\n", err)
			}
			timer.Reset(nextDelay())
		}
	}
}

func runSSEWatcher(ctx context.Context, cl *client.Client, healthy *atomic.Bool, onLaunch func(), logOut io.Writer) {
	backoff := time.Second
	const maxBackoff = 30 * time.Second
	for {
		if ctx.Err() != nil {
			healthy.Store(false)
			return
		}
		resp, err := cl.OpenSSE(ctx, "/app/live/events")
		if err != nil {
			healthy.Store(false)
			if ctx.Err() != nil {
				return
			}
			if logOut != nil {
				fmt.Fprintf(logOut, "23step sidecar: live SSE reconnect in %s (%v)\n", backoff, err)
			}
			t := time.NewTimer(backoff)
			select {
			case <-ctx.Done():
				t.Stop()
				return
			case <-t.C:
			}
			backoff *= 2
			if backoff > maxBackoff {
				backoff = maxBackoff
			}
			continue
		}

		backoff = time.Second
		healthy.Store(true)
		onLaunch() // catch up any jobs queued while disconnected

		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 8192), 2<<20)
		for sc.Scan() {
			line := sc.Text()
			if !strings.HasPrefix(line, "data:") {
				continue
			}
			raw := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if raw == "" {
				continue
			}
			if strings.Contains(raw, `"launch_created"`) {
				onLaunch()
			}
		}
		_ = resp.Body.Close()
		healthy.Store(false)
	}
}

type cappedTailBuffer struct {
	mu  sync.Mutex
	buf []byte
	max int
}

func (b *cappedTailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf = append(b.buf, p...)
	if b.max > 0 && len(b.buf) > b.max {
		b.buf = append([]byte(nil), b.buf[len(b.buf)-b.max:]...)
	}
	return len(p), nil
}

func (b *cappedTailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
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
