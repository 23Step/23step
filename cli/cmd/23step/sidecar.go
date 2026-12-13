package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/23Step/23step/cli/internal/authstore"
	"github.com/23Step/23step/cli/internal/sidecar"
	"github.com/23Step/23step/cli/pkg/client"
	"github.com/23Step/23step/cli/pkg/selfupdate"
)

func sidecarCmd(args []string) int {
	if len(args) == 0 {
		sidecarUsage()
		return 2
	}
	switch args[0] {
	case "run":
		return sidecarRunCmd(args[1:])
	case "install":
		return sidecarInstallCmd(args[1:])
	case "uninstall":
		return sidecarUninstallCmd(args[1:])
	case "status":
		return sidecarStatusCmd(args[1:])
	case "-h", "--help", "help":
		sidecarUsage()
		return 0
	default:
		fmt.Fprintf(os.Stderr, "23step sidecar: unknown subcommand %q\n", args[0])
		sidecarUsage()
		return 2
	}
}

func sidecarUsage() {
	fmt.Fprintf(os.Stderr, `Manage the Antigravity App sidecar that delivers follow-up prompts natively into
Antigravity App UI conversations via agentapi send-message.

Usage:
  23step sidecar install   [--api URL|--local|--dev] [--token-file PATH] [--no-enable] [--json]
  23step sidecar uninstall [--json]
  23step sidecar status    [--json]
  23step sidecar run       [--api URL|--local|--dev] [--token-file PATH] [--hostname NAME] [--once] [--poll-interval 60s]

`)
}

func readPreferredSidecarAPIEndpoint() string {
	prefsPath := strings.TrimSpace(os.Getenv("STEP23_PREFS_FILE"))
	if prefsPath == "" {
		home, err := os.UserHomeDir()
		if err != nil || strings.TrimSpace(home) == "" {
			return ""
		}
		prefsPath = filepath.Join(home, ".config", "23step", "preferences.json")
	}
	raw, err := os.ReadFile(prefsPath)
	if err != nil {
		return ""
	}
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil || doc == nil {
		return ""
	}
	for _, key := range []string{"apiEndpoint", "api_endpoint", "api"} {
		if v, ok := doc[key].(string); ok {
			ep := strings.TrimRight(strings.TrimSpace(v), "/")
			u, uerr := url.Parse(ep)
			if uerr == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" {
				return ep
			}
		}
	}
	return ""
}

func resolveSidecarAPIURL(apiFlag string, localFlag, devFlag bool) string {
	if localFlag {
		addr := strings.TrimSpace(os.Getenv("STEP23_LOCAL_ADDR"))
		if addr == "" {
			return "http://127.0.0.1:8787"
		}
		if strings.HasPrefix(addr, "http://") || strings.HasPrefix(addr, "https://") {
			return strings.TrimRight(addr, "/")
		}
		return "http://" + strings.TrimRight(addr, "/")
	}
	if devFlag {
		return "https://dev.23step.com"
	}
	if v := strings.TrimSpace(apiFlag); v != "" {
		return strings.TrimRight(v, "/")
	}
	if v := strings.TrimSpace(os.Getenv("STEP23_API")); v != "" {
		return strings.TrimRight(v, "/")
	}
	if pref := readPreferredSidecarAPIEndpoint(); pref != "" {
		return pref
	}
	return "https://api.23step.com"
}

func sidecarInstallCmd(args []string) int {
	fs := flag.NewFlagSet("sidecar install", flag.ContinueOnError)
	apiURL := fs.String("api", "", "23step API URL (defaults to STEP23_API, ~/.config/23step/preferences.json apiEndpoint, or https://api.23step.com)")
	localFlag := fs.Bool("local", false, "target local 23step serve (http://127.0.0.1:8787)")
	devFlag := fs.Bool("dev", false, "target https://dev.23step.com")
	tokenFile := fs.String("token-file", "", "optional token file path")
	noEnable := fs.Bool("no-enable", false, "write sidecar.json without enabling it in ~/.gemini/config/config.json")
	asJSON := fs.Bool("json", false, "emit JSON output")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	pinnedAPI := ""
	if *localFlag || *devFlag || strings.TrimSpace(*apiURL) != "" {
		pinnedAPI = resolveSidecarAPIURL(*apiURL, *localFlag, *devFlag)
	}
	effectiveAPI := pinnedAPI
	if effectiveAPI == "" {
		effectiveAPI = resolveSidecarAPIURL("", false, false)
	}
	st, err := sidecar.Install(sidecar.InstallOptions{
		API:       pinnedAPI,
		TokenFile: strings.TrimSpace(*tokenFile),
		Enable:    !*noEnable,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "23step sidecar install: %v\n", err)
		return 1
	}
	if *asJSON {
		_ = json.NewEncoder(os.Stdout).Encode(st)
		return 0
	}
	fmt.Printf("Installed Antigravity App sidecar: %s\n", st.ManifestPath)
	fmt.Printf("Target 23step API: %s\n", effectiveAPI)
	if st.Enabled {
		fmt.Printf("Enabled %q in %s\n", st.SidecarID, st.ConfigPath)
		fmt.Println("Restart Antigravity App (if already running) to start the sidecar.")
	}
	return 0
}

func sidecarUninstallCmd(args []string) int {
	fs := flag.NewFlagSet("sidecar uninstall", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "emit JSON output")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if err := sidecar.Uninstall(sidecar.InstallOptions{}); err != nil {
		fmt.Fprintf(os.Stderr, "23step sidecar uninstall: %v\n", err)
		return 1
	}
	if *asJSON {
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"ok": true, "removed": sidecar.SidecarID})
		return 0
	}
	fmt.Printf("Removed Antigravity App sidecar %q.\n", sidecar.SidecarID)
	return 0
}

func sidecarAPIURLFromArgs(args []string) string {
	for i := 0; i < len(args); i++ {
		a := strings.TrimSpace(args[i])
		if a == "--api" && i+1 < len(args) {
			return strings.TrimRight(strings.TrimSpace(args[i+1]), "/")
		}
		if strings.HasPrefix(a, "--api=") {
			return strings.TrimRight(strings.TrimSpace(strings.TrimPrefix(a, "--api=")), "/")
		}
		if a == "--local" {
			return resolveSidecarAPIURL("", true, false)
		}
		if a == "--dev" {
			return resolveSidecarAPIURL("", false, true)
		}
	}
	return resolveSidecarAPIURL("", false, false)
}

func sidecarStatusCmd(args []string) int {
	fs := flag.NewFlagSet("sidecar status", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "emit JSON output")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	st, err := sidecar.Status(sidecar.InstallOptions{})
	if err != nil {
		fmt.Fprintf(os.Stderr, "23step sidecar status: %v\n", err)
		return 1
	}
	st.APIURL = sidecarAPIURLFromArgs(st.Args)
	if *asJSON {
		_ = json.NewEncoder(os.Stdout).Encode(st)
		return 0
	}
	fmt.Printf("sidecar=%s installed=%v enabled=%v api=%s manifest=%s agentapi=%v\n",
		st.SidecarID, st.Installed, st.Enabled, st.APIURL, st.ManifestPath, st.AgentAPIAvailable)
	return 0
}

func sidecarRunCmd(args []string) int {
	fs := flag.NewFlagSet("sidecar run", flag.ContinueOnError)
	apiURL := fs.String("api", "", "23step API URL (defaults to STEP23_API, ~/.config/23step/preferences.json apiEndpoint, or https://api.23step.com)")
	localFlag := fs.Bool("local", false, "target local 23step serve (http://127.0.0.1:8787)")
	devFlag := fs.Bool("dev", false, "target https://dev.23step.com")
	tokenFile := fs.String("token-file", "", "optional token file path")
	hostname := fs.String("hostname", os.Getenv("STEP23_HOSTNAME"), "machine hostname override")
	stateDir := fs.String("state-dir", "", "optional 23step state directory")
	pollInterval := fs.Duration("poll-interval", sidecar.DefaultSafetyPollInterval, "safety-net sweep interval while SSE is healthy")
	once := fs.Bool("once", false, "run one claim and delivery sweep then exit")
	asJSON := fs.Bool("json", false, "emit JSON output (with --once)")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}

	resolvedAPI := resolveSidecarAPIURL(*apiURL, *localFlag, *devFlag)
	var cl *client.Client
	resolvedAuth, authErr := authstore.Resolve(strings.TrimSpace(*tokenFile), resolvedAPI)
	if authErr != nil {
		if isLoopbackHTTPURL(resolvedAPI) {
			cl = client.New(resolvedAPI, "")
		} else {
			fmt.Fprintf(os.Stderr, "23step sidecar: %v\n", authErr)
			return 1
		}
	} else if resolvedAuth.Source != nil {
		cl = client.NewWithSource(resolvedAPI, resolvedAuth.Source)
	} else {
		cl = client.New(resolvedAPI, "")
	}

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	opt := sidecar.RunOptions{
		API:                resolvedAPI,
		Hostname:           strings.TrimSpace(*hostname),
		StateDir:           strings.TrimSpace(*stateDir),
		CLIVersion:         selfupdate.Current("23step").Version,
		SafetyPollInterval: *pollInterval,
		Log:                os.Stderr,
	}
	if *once {
		stats, err := sidecar.RunOnce(ctx, cl, opt)
		if err != nil {
			fmt.Fprintf(os.Stderr, "23step sidecar: %v\n", err)
			return 1
		}
		if *asJSON {
			_ = json.NewEncoder(os.Stdout).Encode(stats)
		} else {
			fmt.Printf("claimed=%d delivered=%d failed=%d\n", stats.Claimed, stats.Delivered, stats.Failed)
		}
		return 0
	}
	if err := sidecar.RunLoop(ctx, cl, opt); err != nil {
		fmt.Fprintf(os.Stderr, "23step sidecar: %v\n", err)
		return 1
	}
	return 0
}
