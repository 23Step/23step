package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/23Step/23step/cli/internal/hooksinstall"
)

func mcpCmd(args []string) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		mcpUsage()
		return 0
	}
	switch args[0] {
	case "install":
		return mcpInstallCmd(args[1:], false)
	case "uninstall", "remove":
		return mcpInstallCmd(args[1:], true)
	case "status":
		return mcpStatusCmd(args[1:])
	case "proxy":
		return mcpProxyCmd(args[1:])
	default:
		return mcpInstallCmd(args, false)
	}
}

func mcpUsage() {
	fmt.Fprintf(os.Stderr, `Configure 23step MCP context-sharing server across coding agents, or run the stdio proxy.

Usage:
  23step mcp install [--global|--repo] [--local|--url URL|--dev] [--name NAME] [--stdio] [--ask-in-23step|--no-ask-in-23step] [--dir PATH] [--json] <agent...>
  23step mcp uninstall [--global|--repo] [--local|--url URL|--dev] [--name NAME] [--dir PATH] [--json] <agent...>
  23step mcp status [--global|--repo] [--name NAME] [--dir PATH] [--json]
  23step mcp proxy [--local|--url URL|--dev] [--ask-in-23step] [--token-file PATH] [--timeout 60s]

Agents:
  antigravity (agy, antigravity-cli), claude (claude-code), codex, copilot (github-copilot, copilot-cli), cursor, gemini (gemini-cli), all

Notes:
  - Installing for antigravity also adds "mcp(<name>/*)" under permissions.allow
    in ~/.gemini/antigravity-cli/settings.json so headless "agy -p" runs can call
    23step MCP tools without interactive approval.
  - Installing for claude also adds read-only 23step MCP tool rules
    (get_run_summary, inspect_step, search_run_logs, get_step_image) under
    permissions.allow in ~/.claude/settings.json (or .claude/settings.json with
    --repo) so headless "claude -p" launches can read 23step context without
    interactive approval.

Examples:
  23step mcp install --global --local claude cursor codex gemini antigravity
  23step mcp install --global --local all
  23step mcp status --global
`)
}

func mcpInstallCmd(args []string, uninstall bool) int {
	var (
		global          bool
		localMode       bool
		devMode         bool
		stdioMode       bool
		askIn23stepMode string
		explicitURL     string
		explicitDir     string
		serverName      string
		asJSON          bool
		agents          []string
	)
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "-h" || arg == "--help":
			mcpUsage()
			return 0
		case arg == "-g" || arg == "--global" || arg == "--user":
			global = true
		case arg == "--repo" || arg == "--project":
			global = false
		case arg == "--local" || arg == "--local-server":
			localMode = true
		case arg == "--dev":
			devMode = true
		case arg == "--stdio":
			stdioMode = true
		case arg == "--ask-in-23step":
			askIn23stepMode = "on"
		case arg == "--no-ask-in-23step":
			askIn23stepMode = "off"
		case arg == "--json":
			asJSON = true
		case arg == "--url":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "23step mcp: --url requires a URL")
				return 2
			}
			i++
			explicitURL = args[i]
		case strings.HasPrefix(arg, "--url="):
			explicitURL = strings.TrimPrefix(arg, "--url=")
		case arg == "--name":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "23step mcp: --name requires a server name")
				return 2
			}
			i++
			serverName = args[i]
		case strings.HasPrefix(arg, "--name="):
			serverName = strings.TrimPrefix(arg, "--name=")
		case arg == "--dir":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "23step mcp: --dir requires a path")
				return 2
			}
			i++
			explicitDir = args[i]
		case strings.HasPrefix(arg, "--dir="):
			explicitDir = strings.TrimPrefix(arg, "--dir=")
		case strings.HasPrefix(arg, "-"):
			fmt.Fprintf(os.Stderr, "23step mcp: unknown flag %q\n", arg)
			return 2
		default:
			agents = append(agents, arg)
		}
	}

	mcpURL := resolveMCPProxyURL(explicitURL, devMode, localMode)
	if !allowedMCPProxyURL(mcpURL) {
		fmt.Fprintf(os.Stderr, "23step mcp: refusing insecure MCP URL %q (must use https:// or loopback http://)\n", mcpURL)
		return 2
	}

	binPath := "23step"
	if exe, err := os.Executable(); err == nil && strings.TrimSpace(exe) != "" {
		binPath = exe
	}

	opts := hooksinstall.MCPInstallOptions{
		Agents:     agents,
		Global:     global,
		RootDir:    explicitDir,
		ServerName: serverName,
		MCPURL:          mcpURL,
		Stdio:           stdioMode,
		AskIn23stepMode: askIn23stepMode,
		BinaryPath:      binPath,
		CodexHome:  os.Getenv("CODEX_HOME"),
	}

	var (
		res *hooksinstall.MCPInstallResult
		err error
	)
	if uninstall {
		res, err = hooksinstall.UninstallMCP(opts)
	} else {
		res, err = hooksinstall.InstallMCP(opts)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "23step mcp: %v\n", err)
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
	fmt.Printf("%s MCP server %q (%s, %s) for: %s\n", verb, res.ServerName, res.Scope, res.MCPURL, strings.Join(res.Agents, ", "))
	for _, f := range res.UpdatedFiles {
		fmt.Printf("  updated %s\n", f)
	}
	if !uninstall && isLoopbackHTTPURL(mcpURL) {
		base := apiBaseForMCPURL(mcpURL)
		fmt.Printf("Paste any %s/s/<run-id> or %s/app/sessions/<session-id> link into any configured harness to share context.\n", base, base)
	}
	return 0
}

func mcpStatusCmd(args []string) int {
	var (
		global      bool
		localMode   bool
		devMode     bool
		explicitURL string
		explicitDir string
		serverName  string
		asJSON      bool
	)
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "-h" || arg == "--help":
			mcpUsage()
			return 0
		case arg == "-g" || arg == "--global" || arg == "--user":
			global = true
		case arg == "--repo" || arg == "--project":
			global = false
		case arg == "--local" || arg == "--local-server":
			localMode = true
		case arg == "--dev":
			devMode = true
		case arg == "--json":
			asJSON = true
		case arg == "--url":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "23step mcp status: --url requires a URL")
				return 2
			}
			i++
			explicitURL = args[i]
		case strings.HasPrefix(arg, "--url="):
			explicitURL = strings.TrimPrefix(arg, "--url=")
		case arg == "--name":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "23step mcp status: --name requires a value")
				return 2
			}
			i++
			serverName = args[i]
		case strings.HasPrefix(arg, "--name="):
			serverName = strings.TrimPrefix(arg, "--name=")
		case arg == "--dir":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "23step mcp status: --dir requires a path")
				return 2
			}
			i++
			explicitDir = args[i]
		case strings.HasPrefix(arg, "--dir="):
			explicitDir = strings.TrimPrefix(arg, "--dir=")
		default:
			fmt.Fprintf(os.Stderr, "23step mcp status: unknown argument %q\n", arg)
			return 2
		}
	}
	if strings.TrimSpace(serverName) == "" {
		if explicitURL != "" || devMode || localMode {
			mcpURL := resolveMCPProxyURL(explicitURL, devMode, localMode)
			switch {
			case isLoopbackHTTPURL(mcpURL):
				serverName = "23step-local"
			case strings.Contains(strings.ToLower(mcpURL), "dev.23step.com"):
				serverName = "23step-dev"
			default:
				serverName = "23step"
			}
		} else {
			serverName = "23step-local"
		}
	}
	root, err := hooksinstall.ResolveTargetRoot(global, explicitDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "23step mcp status: %v\n", err)
		return 1
	}
	home, _ := os.UserHomeDir()
	rep := hooksinstall.StatusMCP(root, home, serverName, global, os.Getenv("CODEX_HOME"))
	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(rep)
		return 0
	}
	fmt.Printf("23step MCP %q (%s) in %s\n", rep.ServerName, rep.Scope, rep.RootDir)
	for _, a := range rep.Agents {
		mark := "not configured"
		if a.Configured {
			mark = "configured"
			if a.Target != "" {
				mark += " (" + a.Target + ")"
			}
		}
		fmt.Printf("  %-12s %-42s %s\n", a.Agent, mark, a.ConfigPath)
		if a.Agent == "antigravity" && a.Configured && a.CLIAutoApproved != nil {
			if *a.CLIAutoApproved {
				fmt.Printf("  %-12s %-42s %s\n", "", fmt.Sprintf("headless CLI allowed (mcp(%s/*))", rep.ServerName), a.CLISettingsPath)
			} else {
				fmt.Printf("  %-12s %-42s %s\n", "", fmt.Sprintf("headless CLI missing mcp(%s/*) — re-run `23step mcp install`", rep.ServerName), a.CLISettingsPath)
			}
		}
		if a.Agent == "claude" && a.Configured && a.CLIAutoApproved != nil {
			if *a.CLIAutoApproved {
				fmt.Printf("  %-12s %-42s %s\n", "", fmt.Sprintf("headless CLI read-only allowed (mcp__%s__*)", rep.ServerName), a.CLISettingsPath)
			} else {
				fmt.Printf("  %-12s %-42s %s\n", "", fmt.Sprintf("headless CLI missing read-only mcp__%s__* allow rules — re-run `23step mcp install`", rep.ServerName), a.CLISettingsPath)
			}
		}
	}
	return 0
}
