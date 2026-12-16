package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/23Step/23step/cli/internal/hooksinstall"
)

func hooksCmd(args []string) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		hooksUsage()
		return 0
	}
	switch args[0] {
	case "install":
		return hooksInstallCmd(args[1:], false)
	case "uninstall", "remove":
		return hooksInstallCmd(args[1:], true)
	case "status":
		return hooksStatusCmd(args[1:])
	case "refresh-scripts":
		return hooksRefreshScriptsCmd(args[1:])
	default:
		// Convenience: `23step hooks [--global] claude` aliases `23step hooks install ...`.
		return hooksInstallCmd(args, false)
	}
}

func hooksUsage() {
	fmt.Fprintf(os.Stderr, `Manage 23step coding-agent hooks directly from the signed 23step binary (no curl|sh required).

Usage:
  23step hooks install [--global|--repo] [--step-link|--no-step-link] [--progress-bar|--no-progress-bar] [--ask-in-23step|--no-ask-in-23step] [--commit-ready|--no-commit-ready] [--local-server|--api URL|--dev] [--dir PATH] [--json] <agent...>
  23step hooks uninstall [--global|--repo] [--dir PATH] [--json] <agent...>
  23step hooks status [--global|--repo] [--dir PATH] [--json]
  23step hooks refresh-scripts [--quiet] [--json]

Agents:
  antigravity, claude (claude-code), codex, copilot (github-copilot, copilot-cli), cursor, gemini (gemini-cli), cline (openrouter), openrouter-sdk (sdk), grokbot (turn adapter; Grok Bot has no native hooks), all
`)
}

func hooksInstallCmd(args []string, uninstall bool) int {
	var (
		global          bool
		explicitDir     string
		apiEndpoint     string
		stepLinkMode    string
		progressMode    string
		askIn23stepMode string
		commitReadyMode string
		asJSON          bool
		agents          []string
	)
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "-h" || arg == "--help":
			hooksUsage()
			return 0
		case arg == "-g" || arg == "--global" || arg == "--user":
			global = true
		case arg == "--repo" || arg == "--local" || arg == "--project":
			global = false
		case arg == "--step-link":
			stepLinkMode = "on"
		case arg == "--no-step-link":
			stepLinkMode = "off"
		case arg == "--progress-bar":
			progressMode = "on"
		case arg == "--no-progress-bar":
			progressMode = "off"
		case arg == "--ask-in-23step":
			askIn23stepMode = "on"
		case arg == "--no-ask-in-23step":
			askIn23stepMode = "off"
		case arg == "--commit-ready":
			commitReadyMode = "on"
		case arg == "--no-commit-ready":
			commitReadyMode = "off"
		case arg == "--dev":
			apiEndpoint = "https://dev.23step.com"
		case arg == "--local-server" || arg == "--open-local":
			apiEndpoint = "http://127.0.0.1:8787"
		case arg == "--json":
			asJSON = true
		case arg == "--api":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "23step hooks: --api requires a URL")
				return 2
			}
			i++
			apiEndpoint = args[i]
		case strings.HasPrefix(arg, "--api="):
			apiEndpoint = strings.TrimPrefix(arg, "--api=")
		case arg == "--dir":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "23step hooks: --dir requires a path")
				return 2
			}
			i++
			explicitDir = args[i]
		case strings.HasPrefix(arg, "--dir="):
			explicitDir = strings.TrimPrefix(arg, "--dir=")
		case strings.HasPrefix(arg, "-"):
			fmt.Fprintf(os.Stderr, "23step hooks: unknown flag %q\n", arg)
			return 2
		default:
			agents = append(agents, arg)
		}
	}

	opts := hooksinstall.InstallOptions{
		Agents:        agents,
		Global:        global,
		RootDir:       explicitDir,
		APIEndpoint:   apiEndpoint,
		StepLinkMode:    stepLinkMode,
		ProgressMode:    progressMode,
		AskIn23stepMode: askIn23stepMode,
		CommitReadyMode: commitReadyMode,
		CodexHome:       os.Getenv("CODEX_HOME"),
		ClineHooksDir: os.Getenv("CLINE_HOOKS_DIR"),
	}

	var (
		res *hooksinstall.InstallResult
		err error
	)
	if uninstall {
		res, err = hooksinstall.Uninstall(opts)
	} else {
		res, err = hooksinstall.Install(opts)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "23step hooks: %v\n", err)
		return 1
	}
	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(res)
		return 0
	}
	verb := "Installed"
	if uninstall {
		verb = "Removed"
	}
	fmt.Printf("%s 23step hooks (%s) in %s for: %s\n", verb, res.Scope, res.RootDir, strings.Join(res.Agents, ", "))
	for _, f := range res.WrittenFiles {
		fmt.Printf("  wrote %s\n", f)
	}
	for _, f := range res.UpdatedFiles {
		fmt.Printf("  updated %s\n", f)
	}
	for _, f := range res.SkippedFiles {
		fmt.Printf("  skipped %s (existing non-23step hook)\n", f)
	}
	if !uninstall {
		fmt.Println("Next: run `23step login` (or save a runs:write key to ~/.config/23step-otel-key), then `23step doctor`.")
	}
	return 0
}

func hooksStatusCmd(args []string) int {
	var (
		global      bool
		explicitDir string
		asJSON      bool
	)
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "-h" || arg == "--help":
			hooksUsage()
			return 0
		case arg == "-g" || arg == "--global" || arg == "--user":
			global = true
		case arg == "--repo" || arg == "--local" || arg == "--project":
			global = false
		case arg == "--json":
			asJSON = true
		case arg == "--dir":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "23step hooks status: --dir requires a path")
				return 2
			}
			i++
			explicitDir = args[i]
		case strings.HasPrefix(arg, "--dir="):
			explicitDir = strings.TrimPrefix(arg, "--dir=")
		default:
			fmt.Fprintf(os.Stderr, "23step hooks status: unknown argument %q\n", arg)
			return 2
		}
	}
	root, err := hooksinstall.ResolveTargetRoot(global, explicitDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "23step hooks status: %v\n", err)
		return 1
	}
	cwd, _ := os.Getwd()
	home, _ := os.UserHomeDir()
	rep := hooksinstall.Status(root, cwd, home, global, os.Getenv("CODEX_HOME"), os.Getenv("CLINE_HOOKS_DIR"))
	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(rep)
		return 0
	}
	fmt.Printf("23step hooks (%s) in %s\n", rep.Scope, rep.RootDir)
	if rep.Suppressed {
		fmt.Printf("Capture status: PAUSED (%s: %s)\n", rep.Reason, rep.SourcePath)
	} else {
		fmt.Println("Capture status: active")
	}
	for _, a := range rep.Agents {
		mark := "not installed"
		if a.Configured {
			mark = "installed"
		}
		fmt.Printf("  %-12s %-14s %s\n", a.Agent, mark, a.ConfigPath)
	}
	return 0
}

func hooksRefreshScriptsCmd(args []string) int {
	var (
		quiet  bool
		asJSON bool
	)
	for _, arg := range args {
		switch arg {
		case "-h", "--help":
			hooksUsage()
			return 0
		case "-q", "--quiet":
			quiet = true
		case "--json":
			asJSON = true
		default:
			fmt.Fprintf(os.Stderr, "23step hooks refresh-scripts: unknown argument %q\n", arg)
			return 2
		}
	}
	updated, err := hooksinstall.RefreshInstalledGlobalScripts("")
	if err != nil {
		if !quiet {
			fmt.Fprintf(os.Stderr, "23step hooks refresh-scripts: %v\n", err)
		}
		return 1
	}
	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(map[string]any{"updated_files": updated})
		return 0
	}
	if !quiet {
		if len(updated) == 0 {
			fmt.Println("Global 23step hook scripts are already up to date (or not installed).")
		} else {
			fmt.Println("Refreshed global 23step hook scripts:")
			for _, f := range updated {
				fmt.Printf("  updated %s\n", f)
			}
		}
	}
	return 0
}
