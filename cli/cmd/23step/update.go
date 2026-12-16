package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/23Step/23step/cli/internal/hooksinstall"
	"github.com/23Step/23step/cli/internal/localserver"
	"github.com/23Step/23step/cli/pkg/selfupdate"
)

type updateCLIOutput struct {
	selfupdate.CheckResult
	Services         []serviceActionResult `json:"services,omitempty"`
	HooksRefreshHint string                `json:"hooks_refresh_hint,omitempty"`
}

func updateCmd(args []string) int {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	urlFlag := fs.String("url", "", "update feed URL (defaults to GitHub Releases or STEP23_UPDATE_URL)")
	apiFlag := fs.String("api", "", "legacy alias for --url")
	checkOnly := fs.Bool("check", false, "only check whether an update is available")
	restartFlag := fs.Bool("restart", false, "restart running 23step serve and reconcile processes even if already up to date")
	noRestartFlag := fs.Bool("no-restart", false, "do not restart running background services after updating; print restart instructions instead")
	asJSON := fs.Bool("json", false, "output result as JSON")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *restartFlag && *noRestartFlag {
		fmt.Fprintln(os.Stderr, "23step update: --restart and --no-restart cannot be used together")
		return 2
	}
	explicit := strings.TrimSpace(*urlFlag)
	if explicit == "" {
		explicit = strings.TrimSpace(*apiFlag)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	opt := selfupdate.Options{
		BinaryName: "23step",
		APIBase:    explicit,
	}
	var (
		res selfupdate.CheckResult
		err error
	)
	if *checkOnly {
		res, err = selfupdate.Check(ctx, opt)
	} else {
		res, err = selfupdate.Update(ctx, opt)
		if err == nil {
			selfupdate.RecordAutoCheck("23step", res.RemoteSHA256, res.Updated)
			if res.Updated {
				clearSharedSkippedUpdateVersionIfMatched(res.RemoteVersion)
			}
		}
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "23step update: %s\n", err)
		return 1
	}

	targetBin := res.TargetPath
	if targetBin == "" {
		if exe, e := os.Executable(); e == nil {
			targetBin = exe
		}
	}

	var (
		svcResults []serviceActionResult
		hooksHint  string
	)
	if !*checkOnly {
		running := discoverRunningServices(targetBin)
		switch {
		case res.Updated:
			refreshGlobalHookScriptsViaBin(targetBin)
			svcResults = restartDiscoveredServices(running, targetBin, *restartFlag, *noRestartFlag, defaultServiceRestartOps())
			hooksHint = installedGlobalHooksRefreshHint()
		case *restartFlag:
			_, _ = hooksinstall.RefreshInstalledGlobalScripts("")
			svcResults = restartDiscoveredServices(running, targetBin, true, false, defaultServiceRestartOps())
		case res.ManagedBy != "" && res.UpdateAvailable:
			for _, svc := range running {
				if svc.Kind == "serve" || svc.Kind == "reconcile" {
					svcResults = append(svcResults, serviceActionResult{
						Kind:           svc.Kind,
						PID:            svc.PID,
						Addr:           svc.Addr,
						OldVersion:     svc.Version,
						Action:         "manual",
						Detail:         "restart after upgrading with package manager",
						RestartCommand: manualRestartHint(svc),
					})
				}
			}
		default:
			_, _ = hooksinstall.RefreshInstalledGlobalScripts("")
			// Binary is already up to date on disk, but a long-lived `serve`
			// process (e.g. from before a background auto-update) may still be
			// running an older version. Surface a clear restart hint.
			for _, svc := range running {
				if svc.Kind == "serve" && isRunningVersionStale(svc.Version, res.CurrentVersion) {
					svcResults = append(svcResults, serviceActionResult{
						Kind:           svc.Kind,
						PID:            svc.PID,
						Addr:           svc.Addr,
						OldVersion:     svc.Version,
						Action:         "stale",
						Detail:         fmt.Sprintf("running %s while installed CLI is %s", svc.Version, res.CurrentVersion),
						RestartCommand: manualRestartHint(svc),
					})
				}
			}
		}
	}

	if *asJSON {
		out := updateCLIOutput{
			CheckResult:      res,
			Services:         svcResults,
			HooksRefreshHint: hooksHint,
		}
		enc := json.NewEncoder(os.Stdout)
		_ = enc.Encode(out)
		return 0
	}

	renderUpdateCLIOutput(os.Stdout, res, *checkOnly, *restartFlag, svcResults, hooksHint)
	return 0
}

func renderUpdateCLIOutput(w io.Writer, res selfupdate.CheckResult, checkOnly, explicitRestart bool, svcResults []serviceActionResult, hooksHint string) {
	if checkOnly {
		if res.UpdateAvailable {
			if res.ManagedBy != "" && res.UpgradeCommand != "" {
				fmt.Fprintf(w, "update available: %s (%s -> %s); managed by %s — run: %s\n", res.Asset, shortDigestCLI(res.CurrentSHA256), shortDigestCLI(res.RemoteSHA256), res.ManagedBy, res.UpgradeCommand)
			} else {
				fmt.Fprintf(w, "update available: %s (%s -> %s)\n", res.Asset, shortDigestCLI(res.CurrentSHA256), shortDigestCLI(res.RemoteSHA256))
			}
		} else {
			fmt.Fprintf(w, "23step is up to date (%s, sha256:%s)\n", res.CurrentVersion, shortDigestCLI(res.CurrentSHA256))
		}
		return
	}

	if res.Updated {
		ver := res.RemoteVersion
		if ver == "" {
			ver = shortDigestCLI(res.RemoteSHA256)
		}
		fmt.Fprintf(w, "updated %s to %s (%s)\n", res.TargetPath, ver, shortDigestCLI(res.RemoteSHA256))
	} else if res.UpdateAvailable && res.ManagedBy != "" {
		fmt.Fprintf(w, "23step is managed by %s; upgrade with:\n  %s\n", res.ManagedBy, res.UpgradeCommand)
		if len(svcResults) > 0 {
			fmt.Fprintln(w, "\nAfter upgrading, restart running background services with:")
			fmt.Fprintln(w, "  23step update --restart")
		}
		return
	} else {
		fmt.Fprintf(w, "23step is already up to date (%s, sha256:%s)\n", res.CurrentVersion, shortDigestCLI(res.CurrentSHA256))
		if explicitRestart && len(svcResults) == 0 {
			fmt.Fprintln(w, "no running 23step serve or reconcile processes to restart")
		}
	}

	for _, sr := range svcResults {
		switch sr.Action {
		case "reloaded":
			extra := ""
			if sr.Addr != "" {
				extra += ", http://" + sr.Addr
			}
			if sr.NewVersion != "" {
				extra += ", " + sr.NewVersion
			}
			fmt.Fprintf(w, "reloaded 23step %s in-place (pid %d%s)\n", sr.Kind, sr.PID, extra)
		case "restarted":
			extra := ""
			if sr.Addr != "" {
				extra += ", http://" + sr.Addr
			}
			if sr.NewVersion != "" {
				extra += ", " + sr.NewVersion
			}
			fmt.Fprintf(w, "restarted 23step %s (pid %d -> %d%s)\n", sr.Kind, sr.PID, sr.NewPID, extra)
		case "restarted_by_supervisor":
			extra := ""
			if sr.NewVersion != "" {
				extra = " (" + sr.NewVersion + ")"
			}
			fmt.Fprintf(w, "restarted 23step %s on http://%s via service supervisor%s\n", sr.Kind, sr.Addr, extra)
		case "stale":
			fmt.Fprintf(w, "\nNote: running 23step %s (pid %d, http://%s) is still on %s (installed: %s).\n", sr.Kind, sr.PID, sr.Addr, sr.OldVersion, res.CurrentVersion)
			fmt.Fprintln(w, "Restart running services automatically with:")
			fmt.Fprintln(w, "  23step update --restart")
			if sr.RestartCommand != "" {
				fmt.Fprintln(w, "Or manually:")
				fmt.Fprintf(w, "  %s\n", sr.RestartCommand)
			}
		case "manual":
			addrPart := ""
			if sr.Addr != "" {
				addrPart = ", http://" + sr.Addr
			}
			fmt.Fprintf(w, "\nNote: 23step %s (pid %d%s) was not restarted (%s).\n", sr.Kind, sr.PID, addrPart, sr.Detail)
			if sr.RestartCommand != "" {
				fmt.Fprintln(w, "To restart it manually:")
				fmt.Fprintf(w, "  %s\n", sr.RestartCommand)
			}
		case "active_capture":
			fmt.Fprintf(w, "\nNote: 23step start (pid %d) is actively recording and was left running.\n", sr.PID)
			if sr.RestartCommand != "" {
				fmt.Fprintf(w, "Stop it when ready with: %s\n", sr.RestartCommand)
			}
		case "failed":
			fmt.Fprintf(w, "\nWarning: failed to restart 23step %s (pid %d): %s\n", sr.Kind, sr.PID, sr.Detail)
			if sr.RestartCommand != "" {
				fmt.Fprintln(w, "Restart it manually:")
				fmt.Fprintf(w, "  %s\n", sr.RestartCommand)
			}
		}
	}

	if hooksHint != "" {
		fmt.Fprintf(w, "\nTip: refresh installed agent hooks with:\n  %s\n", hooksHint)
	}
}

func installedGlobalHooksRefreshHint() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	cwd, _ := os.Getwd()
	rep := hooksinstall.Status(home, cwd, home, true, os.Getenv("CODEX_HOME"), os.Getenv("CLINE_HOOKS_DIR"))
	var agents []string
	var configPaths []string
	for _, a := range rep.Agents {
		if a.Configured {
			agents = append(agents, a.Agent)
			if a.ConfigPath != "" {
				configPaths = append(configPaths, a.ConfigPath)
			}
		}
	}
	if len(agents) == 0 {
		return ""
	}
	endpointFlag := detectInstalledHookEndpointFlag(home, configPaths)
	parts := []string{"23step", "hooks", "install", "--global"}
	if endpointFlag != "" {
		parts = append(parts, endpointFlag)
	}
	parts = append(parts, agents...)
	return strings.Join(parts, " ")
}

func detectInstalledHookEndpointFlag(home string, configPaths []string) string {
	prefsPath := filepath.Join(home, ".config", "23step", "preferences.json")
	if raw, err := os.ReadFile(prefsPath); err == nil {
		var doc map[string]any
		if json.Unmarshal(raw, &doc) == nil {
			for _, key := range []string{"api_endpoint", "apiEndpoint", "api"} {
				if ep, ok := doc[key].(string); ok {
					ep = strings.TrimSpace(ep)
					if ep == "http://127.0.0.1:8787" || ep == "http://localhost:8787" {
						return "--local-server"
					}
					if ep != "" && ep != "https://api.23step.com" {
						return "--api " + shellQuoteArg(ep)
					}
				}
			}
		}
	}
	for _, p := range configPaths {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		text := string(raw)
		if strings.Contains(text, "http://127.0.0.1:8787") || strings.Contains(text, "http://localhost:8787") {
			return "--local-server"
		}
	}
	return ""
}

func printStopOtherServicesHint(w io.Writer, targetStateDir string) {
	running := discoverRunningServices("")
	if len(running) == 0 {
		return
	}
	var lines []string
	var killPIDs []string
	for _, svc := range running {
		switch svc.Kind {
		case "serve":
			killPIDs = append(killPIDs, fmt.Sprintf("%d", svc.PID))
			lines = append(lines, fmt.Sprintf("  - 23step serve (pid %d, http://%s)", svc.PID, svc.Addr))
		case "reconcile":
			killPIDs = append(killPIDs, fmt.Sprintf("%d", svc.PID))
			lines = append(lines, fmt.Sprintf("  - 23step reconcile --watch (pid %d)", svc.PID))
		case "start":
			if svc.StateDir != "" && svc.StateDir != targetStateDir {
				lines = append(lines, fmt.Sprintf("  - 23step start (pid %d) — stop with: 23step stop --state-dir %s", svc.PID, shellQuoteArg(svc.StateDir)))
			}
		}
	}
	if len(lines) == 0 {
		return
	}
	fmt.Fprintln(w, "\n`23step stop` only stops a `23step start` capture daemon using the default state dir.")
	fmt.Fprintln(w, "Other 23step processes currently running:")
	for _, l := range lines {
		fmt.Fprintln(w, l)
	}
	if len(killPIDs) > 0 {
		fmt.Fprintf(w, "To stop serve/reconcile: kill %s\n", strings.Join(killPIDs, " "))
	}
	fmt.Fprintln(w, "To pause automatic agent hooks: 23step pause")
}

func shortDigestCLI(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

type sharedUpdatePrefs struct {
	SkippedVersion     string
	AutoUpdateExplicit *bool
}

func readSharedUpdatePrefs() sharedUpdatePrefs {
	var out sharedUpdatePrefs
	p := localserver.DefaultSharedPrefsFile()
	if p == "" {
		return out
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return out
	}
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil {
		return out
	}
	for _, k := range []string{"skipped_update_version", "skippedUpdateVersion"} {
		if v, ok := doc[k].(string); ok && strings.TrimSpace(v) != "" {
			out.SkippedVersion = normalizeVersionTag(v)
			break
		}
	}
	for _, k := range []string{"auto_update", "autoUpdate"} {
		if v, ok := doc[k].(bool); ok {
			b := v
			out.AutoUpdateExplicit = &b
			break
		}
	}
	return out
}

func clearSharedSkippedUpdateVersionIfMatched(installedVer string) {
	inst := normalizeVersionTag(installedVer)
	if inst == "" {
		return
	}
	p := localserver.DefaultSharedPrefsFile()
	if p == "" {
		return
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return
	}
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil {
		return
	}
	changed := false
	for _, k := range []string{"skipped_update_version", "skippedUpdateVersion"} {
		if v, ok := doc[k].(string); ok && normalizeVersionTag(v) == inst {
			delete(doc, k)
			changed = true
		}
	}
	if !changed {
		return
	}
	enc, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return
	}
	enc = append(enc, '\n')
	tmp := fmt.Sprintf("%s.tmp.%d", p, os.Getpid())
	if os.WriteFile(tmp, enc, 0o600) == nil {
		_ = os.Rename(tmp, p)
	}
}

func shouldSkipAutoUpdateForPrefs(prefs sharedUpdatePrefs, remoteVer string) bool {
	if prefs.AutoUpdateExplicit != nil && !*prefs.AutoUpdateExplicit && strings.TrimSpace(os.Getenv("STEP23_AUTO_UPDATE")) == "" {
		return true
	}
	if prefs.SkippedVersion != "" && remoteVer != "" && strings.EqualFold(prefs.SkippedVersion, normalizeVersionTag(remoteVer)) {
		return true
	}
	return false
}

// internalAutoUpdateCmd handles the silent detached `__internal-auto-update`
// child invocation for `23step`. Unlike the generic selfupdate helper, after a
// successful binary replacement it also gracefully restarts detached `23step
// serve` and `23step reconcile --watch` processes belonging to this binary.
func internalAutoUpdateCmd(args []string) int {
	fs := flag.NewFlagSet(selfupdate.InternalAutoUpdateSubcommand, flag.ContinueOnError)
	urlFlag := fs.String("url", "", "update feed URL")
	apiFlag := fs.String("api", "", "legacy alias for --url")
	fs.SetOutput(io.Discard)
	if err := fs.Parse(args); err != nil {
		return 0
	}
	prefs := readSharedUpdatePrefs()
	if prefs.AutoUpdateExplicit != nil && !*prefs.AutoUpdateExplicit && strings.TrimSpace(os.Getenv("STEP23_AUTO_UPDATE")) == "" {
		return 0
	}
	explicit := strings.TrimSpace(*urlFlag)
	if explicit == "" {
		explicit = strings.TrimSpace(*apiFlag)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 55*time.Second)
	defer cancel()

	opt := selfupdate.Options{
		BinaryName: "23step",
		APIBase:    explicit,
	}
	chk, err := selfupdate.Check(ctx, opt)
	if err != nil {
		selfupdate.RecordAutoCheck("23step", selfupdate.SelfSHA256(), false)
		return 0
	}
	if !chk.UpdateAvailable || chk.ManagedBy != "" {
		selfupdate.RecordAutoCheck("23step", chk.RemoteSHA256, false)
		return 0
	}
	if shouldSkipAutoUpdateForPrefs(prefs, chk.RemoteVersion) {
		selfupdate.RecordAutoCheck("23step", selfupdate.SelfSHA256(), false)
		return 0
	}

	res, err := selfupdate.Update(ctx, opt)
	if err != nil {
		selfupdate.RecordAutoCheck("23step", selfupdate.SelfSHA256(), false)
		return 0
	}
	selfupdate.RecordAutoCheck("23step", res.RemoteSHA256, res.Updated)
	if res.Updated {
		targetBin := res.TargetPath
		if targetBin == "" {
			if exe, e := os.Executable(); e == nil {
				targetBin = exe
			}
		}
		refreshGlobalHookScriptsViaBin(targetBin)
		running := discoverRunningServices(targetBin)
		_ = restartDiscoveredServices(running, targetBin, false, false, defaultServiceRestartOps())
	}
	return 0
}

// refreshGlobalHookScriptsViaBin invokes the newly installed CLI binary so
// already-installed global hook scripts (~/.agents/hooks/step23_otel.py and
// step23/*) are updated from the new binary's embedded copy without modifying
// any agent JSON configs or preferences.
func refreshGlobalHookScriptsViaBin(binPath string) {
	binPath = strings.TrimSpace(binPath)
	if binPath == "" {
		_, _ = hooksinstall.RefreshInstalledGlobalScripts("")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binPath, "hooks", "refresh-scripts", "--quiet")
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	_ = cmd.Run()
}

// startPeriodicAutoUpdateLoop runs in long-lived daemons (`serve`, `reconcile --watch`,
// `start`) and periodically spawns the detached `__internal-auto-update` child so
// both the CLI binary and detached background daemons stay up to date automatically.
func startPeriodicAutoUpdateLoop(ctx context.Context, period time.Duration) {
	if !selfupdate.AutoUpdateEnabled() {
		return
	}
	if period <= 0 {
		period = 30 * time.Minute
	}
	if raw := strings.TrimSpace(os.Getenv("STEP23_UPDATE_CHECK_INTERVAL")); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d > 0 && d < period {
			period = d
		}
	}
	initialDelay := 3 * time.Second
	if raw := strings.TrimSpace(os.Getenv("STEP23_UPDATE_INITIAL_DELAY")); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d >= 0 {
			initialDelay = d
		}
	}
	timer := time.NewTimer(initialDelay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return
	case <-timer.C:
		selfupdate.MaybeSpawnBackgroundUpdate("23step", "")
	}
	ticker := time.NewTicker(period)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			selfupdate.MaybeSpawnBackgroundUpdate("23step", "")
		}
	}
}
