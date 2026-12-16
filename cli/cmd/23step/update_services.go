package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/23Step/23step/cli/internal/agent"
	"github.com/23Step/23step/cli/internal/localserver"
	"github.com/23Step/23step/cli/pkg/selfupdate"
)

const serveStateFileName = "serve.json"

type serveRuntimeState struct {
	PID                int      `json:"pid"`
	Addr               string   `json:"addr"`
	Args               []string `json:"args,omitempty"`
	Binary             string   `json:"binary,omitempty"`
	Version            string   `json:"version,omitempty"`
	Commit             string   `json:"commit,omitempty"`
	DataDir            string   `json:"data_dir,omitempty"`
	HasTokenArg        bool     `json:"has_token_arg,omitempty"`
	SupportsExecReload bool     `json:"supports_exec_reload,omitempty"`
	StartedAt          string   `json:"started_at"`
}

type runningService struct {
	Kind               string   `json:"kind"` // "serve", "reconcile", "start"
	PID                int      `json:"pid"`
	PPID               int      `json:"ppid,omitempty"`
	Binary             string   `json:"binary,omitempty"`
	Addr               string   `json:"addr,omitempty"`
	StateDir           string   `json:"state_dir,omitempty"`
	DataDir            string   `json:"data_dir,omitempty"`
	Args               []string `json:"args,omitempty"`
	Version            string   `json:"version,omitempty"`
	Foreground         bool     `json:"foreground,omitempty"`
	HasTokenArg        bool     `json:"-"`
	SupportsExecReload bool     `json:"supports_exec_reload,omitempty"`
	Source             string   `json:"source,omitempty"`
}

type serviceActionResult struct {
	Kind           string `json:"kind"`
	PID            int    `json:"pid"`
	NewPID         int    `json:"new_pid,omitempty"`
	Addr           string `json:"addr,omitempty"`
	StateDir       string `json:"state_dir,omitempty"`
	OldVersion     string `json:"old_version,omitempty"`
	NewVersion     string `json:"new_version,omitempty"`
	Action         string `json:"action"` // "restarted", "restarted_by_supervisor", "manual", "active_capture", "failed", "stale"
	Detail         string `json:"detail,omitempty"`
	RestartCommand string `json:"restart_command,omitempty"`
}

// sanitizeServeArgs strips any explicit --token / -token values so secrets are
// never persisted to serve.json or printed in restart instructions.
func sanitizeServeArgs(raw []string) ([]string, bool) {
	out := make([]string, 0, len(raw))
	hasToken := false
	for i := 0; i < len(raw); i++ {
		a := raw[i]
		if a == "--token" || a == "-token" {
			hasToken = true
			if i+1 < len(raw) {
				i++
			}
			continue
		}
		if strings.HasPrefix(a, "--token=") || strings.HasPrefix(a, "-token=") {
			hasToken = true
			continue
		}
		out = append(out, a)
	}
	return out, hasToken
}

func writeServeState(dataDir, addr string, rawArgs []string) string {
	if strings.TrimSpace(dataDir) == "" {
		return ""
	}
	cleanArgs, hasToken := sanitizeServeArgs(rawArgs)
	exePath, _ := os.Executable()
	st := serveRuntimeState{
		PID:                os.Getpid(),
		Addr:               addr,
		Args:               cleanArgs,
		Binary:             exePath,
		Version:            selfupdate.Version,
		Commit:             selfupdate.Commit,
		DataDir:            dataDir,
		HasTokenArg:        hasToken,
		SupportsExecReload: supportsServeExecReload,
		StartedAt:          time.Now().UTC().Format(time.RFC3339),
	}
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return ""
	}
	raw = append(raw, '\n')
	statePath := filepath.Join(dataDir, serveStateFileName)
	tmpPath := fmt.Sprintf("%s.tmp.%d", statePath, os.Getpid())
	if err := os.WriteFile(tmpPath, raw, 0o600); err != nil {
		return ""
	}
	if err := os.Rename(tmpPath, statePath); err != nil {
		_ = os.Remove(tmpPath)
		return ""
	}
	return statePath
}

func cleanupServeState(statePath string, pid int) {
	if statePath == "" {
		return
	}
	b, err := os.ReadFile(statePath)
	if err != nil {
		return
	}
	var st serveRuntimeState
	if err := json.Unmarshal(b, &st); err != nil {
		return
	}
	if st.PID == pid {
		_ = os.Remove(statePath)
	}
}

func defaultServeStatePath() string {
	if d := strings.TrimSpace(os.Getenv("STEP23_LOCAL_DIR")); d != "" {
		return filepath.Join(d, serveStateFileName)
	}
	dir, err := agent.DefaultStateDir()
	if err != nil || dir == "" {
		return ""
	}
	return filepath.Join(dir, "local", serveStateFileName)
}

func defaultServeLogPath() string {
	dir, err := agent.DefaultStateDir()
	if err != nil || dir == "" {
		return filepath.Join(os.TempDir(), "23step-serve.log")
	}
	return filepath.Join(dir, "serve.log")
}

func readServeStateFile(path string) (serveRuntimeState, bool) {
	var st serveRuntimeState
	if path == "" {
		return st, false
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return st, false
	}
	if err := json.Unmarshal(b, &st); err != nil || st.PID <= 0 {
		return st, false
	}
	return st, true
}

func parseServeAddrFromArgs(args []string) string {
	addr := ""
	for i := 0; i < len(args); i++ {
		a := args[i]
		if (a == "--addr" || a == "-addr") && i+1 < len(args) {
			addr = strings.TrimSpace(args[i+1])
			i++
		} else if strings.HasPrefix(a, "--addr=") {
			addr = strings.TrimSpace(strings.TrimPrefix(a, "--addr="))
		} else if strings.HasPrefix(a, "-addr=") {
			addr = strings.TrimSpace(strings.TrimPrefix(a, "-addr="))
		}
	}
	if addr == "" {
		if v := strings.TrimSpace(os.Getenv("STEP23_LOCAL_ADDR")); v != "" {
			return v
		}
		return "127.0.0.1:8787"
	}
	return addr
}

func parseStateDirFromArgs(args []string) string {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if (a == "--state-dir" || a == "-state-dir") && i+1 < len(args) {
			return strings.TrimSpace(args[i+1])
		}
		if strings.HasPrefix(a, "--state-dir=") {
			return strings.TrimSpace(strings.TrimPrefix(a, "--state-dir="))
		}
		if strings.HasPrefix(a, "-state-dir=") {
			return strings.TrimSpace(strings.TrimPrefix(a, "-state-dir="))
		}
	}
	return ""
}

func hasWatchFlag(args []string) bool {
	for _, a := range args {
		if a == "--watch" || a == "-watch" || a == "--watch=true" || a == "-watch=true" {
			return true
		}
	}
	return false
}

// probeLocalServerHealth checks GET http://<addr>/health for a loopback local server.
func probeLocalServerHealth(ctx context.Context, addr string) (ok bool, version string) {
	addr = strings.TrimSpace(addr)
	if addr == "" || !localserver.IsLoopbackAddr(addr) {
		return false, ""
	}
	url := "http://" + addr + "/health"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false, ""
	}
	hc := &http.Client{Timeout: 800 * time.Millisecond}
	resp, err := hc.Do(req)
	if err != nil {
		return false, ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, ""
	}
	var payload struct {
		OK      bool   `json:"ok"`
		Mode    string `json:"mode"`
		Version string `json:"version"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return false, ""
	}
	if !payload.OK || payload.Mode != "local" {
		return false, ""
	}
	return true, strings.TrimSpace(payload.Version)
}

func normalizeVersionTag(v string) string {
	s := strings.TrimSpace(v)
	s = strings.TrimPrefix(s, "v")
	s = strings.TrimPrefix(s, "V")
	if idx := strings.IndexByte(s, '+'); idx >= 0 {
		s = s[:idx]
	}
	return strings.TrimSpace(s)
}

func isRunningVersionStale(runningVer, installedVer string) bool {
	r := normalizeVersionTag(runningVer)
	inst := normalizeVersionTag(installedVer)
	if r == "" || inst == "" || r == "dev" || inst == "dev" {
		return false
	}
	return !strings.EqualFold(r, inst)
}

func canonicalBinaryPath(raw string) string {
	p := strings.TrimSpace(raw)
	if p == "" {
		return ""
	}
	if !strings.ContainsAny(p, `/\`) {
		if resolved, err := exec.LookPath(p); err == nil {
			p = resolved
		}
	}
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return filepath.Clean(real)
	}
	// If the binary itself was atomically replaced/unlinked, resolve its parent dir
	// (e.g. macOS /var -> /private/var) so paths still match reliably.
	if realDir, err := filepath.EvalSymlinks(filepath.Dir(p)); err == nil {
		return filepath.Join(filepath.Clean(realDir), filepath.Base(p))
	}
	return filepath.Clean(p)
}

func sameBinaryPath(svcBinary, targetBin string) bool {
	if strings.TrimSpace(targetBin) == "" {
		return true
	}
	if strings.TrimSpace(svcBinary) == "" {
		return false
	}
	return canonicalBinaryPath(svcBinary) == canonicalBinaryPath(targetBin)
}

// discoverRunningServices inspects serve.json and current-user processes for
// running 23step serve, reconcile --watch, and start daemons. When targetBin is
// non-empty, only processes matching that binary path are returned so test or
// alternate-prefix binaries never restart another installation's daemons.
func discoverRunningServices(targetBin string) []runningService {
	byPID := map[int]runningService{}
	order := []int{}
	addOrMerge := func(svc runningService) {
		if svc.PID <= 0 || svc.PID == os.Getpid() {
			return
		}
		if cur, exists := byPID[svc.PID]; exists {
			// Prefer serve.json's structured Args/Addr/Version/DataDir/Binary while
			// preserving ps's PPID/Foreground status.
			if cur.Source == "serve.json" {
				if cur.PPID == 0 {
					cur.PPID = svc.PPID
				}
				if cur.Binary == "" {
					cur.Binary = svc.Binary
				}
				cur.Foreground = cur.Foreground || svc.Foreground
				byPID[svc.PID] = cur
				return
			}
			if svc.Source == "serve.json" {
				svc.PPID = cur.PPID
				svc.Foreground = cur.Foreground
				if svc.Binary == "" {
					svc.Binary = cur.Binary
				}
				byPID[svc.PID] = svc
				return
			}
			return
		}
		byPID[svc.PID] = svc
		order = append(order, svc.PID)
	}

	if st, ok := readServeStateFile(defaultServeStatePath()); ok && processAlive(st.PID) {
		addOrMerge(runningService{
			Kind:               "serve",
			PID:                st.PID,
			Binary:             st.Binary,
			Addr:               st.Addr,
			DataDir:            st.DataDir,
			Args:               st.Args,
			Version:            st.Version,
			HasTokenArg:        st.HasTokenArg,
			SupportsExecReload: st.SupportsExecReload,
			Source:             "serve.json",
		})
	}

	for _, svc := range listUserStep23Processes() {
		addOrMerge(svc)
	}

	out := make([]runningService, 0, len(order))
	for _, pid := range order {
		svc := byPID[pid]
		if targetBin != "" && !sameBinaryPath(svc.Binary, targetBin) {
			continue
		}
		if svc.Kind == "serve" && svc.Addr != "" && svc.Version == "" {
			ctx, cancel := context.WithTimeout(context.Background(), 900*time.Millisecond)
			if ok, ver := probeLocalServerHealth(ctx, svc.Addr); ok && ver != "" {
				svc.Version = ver
			}
			cancel()
		}
		out = append(out, svc)
	}
	return out
}

func shellQuoteArg(s string) string {
	if s == "" {
		return "''"
	}
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			r == '-' || r == '_' || r == '.' || r == '/' || r == ':' || r == '=' || r == '@' {
			continue
		}
		return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
	}
	return s
}

func formatCommandLine(bin string, subcmd string, args []string) string {
	parts := []string{bin, subcmd}
	for _, a := range args {
		parts = append(parts, shellQuoteArg(a))
	}
	return strings.Join(parts, " ")
}

func manualRestartHint(svc runningService) string {
	switch svc.Kind {
	case "serve":
		args := svc.Args
		if len(args) == 0 && svc.Addr != "" {
			args = []string{"--addr", svc.Addr}
		}
		cmd := formatCommandLine("23step", "serve", args)
		if svc.HasTokenArg {
			cmd += " --token <your-token>"
		}
		logPath := "~/.local/share/23step/serve.log"
		if svc.PID > 0 {
			return fmt.Sprintf("kill %d && nohup %s >> %s 2>&1 &", svc.PID, cmd, logPath)
		}
		return fmt.Sprintf("nohup %s >> %s 2>&1 &", cmd, logPath)
	case "reconcile":
		cmd := formatCommandLine("23step", "reconcile", svc.Args)
		if svc.PID > 0 {
			return fmt.Sprintf("kill %d && nohup %s >/dev/null 2>&1 &", svc.PID, cmd)
		}
		return fmt.Sprintf("nohup %s >/dev/null 2>&1 &", cmd)
	case "start":
		if svc.StateDir != "" {
			return fmt.Sprintf("23step stop --state-dir %s", shellQuoteArg(svc.StateDir))
		}
		return "23step stop"
	default:
		if svc.PID > 0 {
			return "kill " + strconv.Itoa(svc.PID)
		}
		return ""
	}
}

type serviceRestartOps struct {
	terminate   func(pid int) error
	reload      func(pid int) error
	waitExit    func(pid int, timeout time.Duration) bool
	probeHealth func(ctx context.Context, addr string) (bool, string)
	spawn       func(binPath string, subcmd string, args []string, logPath string) (int, error)
}

func defaultServiceRestartOps() serviceRestartOps {
	return serviceRestartOps{
		terminate:   terminateProcess,
		reload:      signalReloadProcess,
		waitExit:    waitForProcessExit,
		probeHealth: probeLocalServerHealth,
		spawn:       spawnDetachedService,
	}
}

func waitForProcessExit(pid int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !processAlive(pid) {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return !processAlive(pid)
}

func spawnDetachedService(binPath, subcmd string, args []string, logPath string) (int, error) {
	argv := append([]string{subcmd}, args...)
	cmd := exec.Command(binPath, argv...)
	cmd.Stdin = nil
	var logFile *os.File
	if logPath != "" {
		_ = os.MkdirAll(filepath.Dir(logPath), 0o700)
		if f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
			logFile = f
			cmd.Stdout = f
			cmd.Stderr = f
		}
	}
	if logFile == nil {
		devNull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
		if err == nil {
			defer devNull.Close()
			cmd.Stdout = devNull
			cmd.Stderr = devNull
		}
	} else {
		defer logFile.Close()
	}
	detachServiceCmd(cmd)
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	pid := cmd.Process.Pid
	_ = cmd.Process.Release()
	return pid, nil
}

func restartDiscoveredServices(services []runningService, binPath string, forceRestart bool, noRestart bool, ops serviceRestartOps) []serviceActionResult {
	results := make([]serviceActionResult, 0, len(services))
	for _, svc := range services {
		res := serviceActionResult{
			Kind:           svc.Kind,
			PID:            svc.PID,
			Addr:           svc.Addr,
			StateDir:       svc.StateDir,
			OldVersion:     svc.Version,
			RestartCommand: manualRestartHint(svc),
		}
		switch svc.Kind {
		case "start":
			res.Action = "active_capture"
			res.Detail = "active capture session was left running"
			results = append(results, res)
			continue
		case "serve", "reconcile":
			if noRestart {
				res.Action = "manual"
				res.Detail = "auto-restart skipped (--no-restart)"
				results = append(results, res)
				continue
			}
			if svc.HasTokenArg {
				res.Action = "manual"
				res.Detail = "started with an inline --token flag; restart manually so your token is preserved"
				results = append(results, res)
				continue
			}
			if svc.Kind == "serve" && svc.Foreground && svc.SupportsExecReload && ops.reload != nil {
				if err := ops.reload(svc.PID); err == nil {
					res.Action = "reloaded"
					res.NewPID = svc.PID
					res.Detail = "reloaded in-place in foreground terminal"
					if svc.Addr != "" && ops.probeHealth != nil {
						time.Sleep(150 * time.Millisecond)
						deadline := time.Now().Add(3 * time.Second)
						for time.Now().Before(deadline) {
							pctx, pcancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
							ok, ver := ops.probeHealth(pctx, svc.Addr)
							pcancel()
							if ok {
								res.NewVersion = ver
								if svc.Version == "" || !strings.EqualFold(normalizeVersionTag(ver), normalizeVersionTag(svc.Version)) {
									break
								}
							}
							time.Sleep(100 * time.Millisecond)
						}
					}
					results = append(results, res)
					continue
				}
			}
			if svc.Kind == "serve" && svc.Foreground && !forceRestart {
				res.Action = "manual"
				res.Detail = "running in a foreground terminal (press Ctrl+C and re-run, or pass `23step update --restart`)"
				results = append(results, res)
				continue
			}
			if err := ops.terminate(svc.PID); err != nil {
				res.Action = "failed"
				res.Detail = fmt.Sprintf("could not stop pid %d: %v", svc.PID, err)
				results = append(results, res)
				continue
			}
			if !ops.waitExit(svc.PID, 5*time.Second) {
				res.Action = "failed"
				res.Detail = fmt.Sprintf("pid %d did not exit within 5s", svc.PID)
				results = append(results, res)
				continue
			}
			if svc.Kind == "serve" && svc.Addr != "" {
				// Give a supervisor (launchd/systemd) a short window to respawn
				// before launching our own detached replacement.
				time.Sleep(250 * time.Millisecond)
				pctx, pcancel := context.WithTimeout(context.Background(), 700*time.Millisecond)
				ok, ver := ops.probeHealth(pctx, svc.Addr)
				pcancel()
				if ok {
					res.Action = "restarted_by_supervisor"
					res.NewVersion = ver
					res.Detail = "restarted automatically by service supervisor"
					results = append(results, res)
					continue
				}
			}
			logPath := ""
			if svc.Kind == "serve" {
				logPath = defaultServeLogPath()
			}
			args := svc.Args
			if svc.Kind == "serve" && len(args) == 0 && svc.Addr != "" {
				args = []string{"--addr", svc.Addr}
			}
			newPID, err := ops.spawn(binPath, svc.Kind, args, logPath)
			if err != nil {
				res.Action = "failed"
				res.Detail = fmt.Sprintf("stopped pid %d, but failed to start replacement: %v", svc.PID, err)
				results = append(results, res)
				continue
			}
			res.NewPID = newPID
			res.Action = "restarted"
			if svc.Kind == "serve" && svc.Addr != "" {
				deadline := time.Now().Add(3 * time.Second)
				for time.Now().Before(deadline) {
					pctx, pcancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
					ok, ver := ops.probeHealth(pctx, svc.Addr)
					pcancel()
					if ok {
						res.NewVersion = ver
						break
					}
					time.Sleep(100 * time.Millisecond)
				}
			}
			results = append(results, res)
		}
	}
	return results
}

// parseProcessTable parses lines produced by `ps -u <uid> -o pid=,ppid=,stat=,args=`.
func parseProcessTable(output string, selfPID int) []runningService {
	var out []runningService
	for _, rawLine := range strings.Split(output, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 5 {
			continue
		}
		pid, err1 := strconv.Atoi(fields[0])
		ppid, err2 := strconv.Atoi(fields[1])
		if err1 != nil || err2 != nil || pid <= 0 || pid == selfPID {
			continue
		}
		stat := fields[2]
		if strings.HasPrefix(stat, "Z") {
			continue
		}
		cmdToken := fields[3]
		base := filepath.Base(cmdToken)
		if base != "23step" && base != "23step.exe" {
			continue
		}
		subcmd := fields[4]
		subArgs := fields[5:]
		switch subcmd {
		case "serve":
			cleanArgs, hasToken := sanitizeServeArgs(subArgs)
			out = append(out, runningService{
				Kind:        "serve",
				PID:         pid,
				PPID:        ppid,
				Binary:      cmdToken,
				Addr:        parseServeAddrFromArgs(cleanArgs),
				Args:        cleanArgs,
				Foreground:  strings.Contains(stat, "+"),
				HasTokenArg: hasToken,
				Source:      "ps",
			})
		case "reconcile":
			if !hasWatchFlag(subArgs) {
				continue
			}
			out = append(out, runningService{
				Kind:       "reconcile",
				PID:        pid,
				PPID:       ppid,
				Binary:     cmdToken,
				Args:       subArgs,
				Foreground: strings.Contains(stat, "+"),
				Source:     "ps",
			})
		case "start":
			out = append(out, runningService{
				Kind:       "start",
				PID:        pid,
				PPID:       ppid,
				Binary:     cmdToken,
				StateDir:   parseStateDirFromArgs(subArgs),
				Args:       subArgs,
				Foreground: strings.Contains(stat, "+"),
				Source:     "ps",
			})
		}
	}
	return out
}
