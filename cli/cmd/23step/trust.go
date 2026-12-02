package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/cli/internal/hooksinstall"
	"github.com/23Step/23step/cli/pkg/selfupdate"
)

type doctorCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"` // "ok", "warn", "fail", "info"
	Detail string `json:"detail"`
}

type doctorReport struct {
	OK                bool            `json:"ok"`
	Binary            selfupdate.Info `json:"binary"`
	APIBase           string          `json:"api_base"`
	OutboundEndpoints []string        `json:"outbound_endpoints"`
	Checks            []doctorCheck   `json:"checks"`
}

func doctorCmd(args []string) int {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	apiFlag := fs.String("api", "", "API base URL to probe (defaults to STEP23_API or https://api.23step.com)")
	offline := fs.Bool("offline", false, "skip live API /health and signed manifest checks")
	asJSON := fs.Bool("json", false, "output diagnostic report as JSON")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}

	info := selfupdate.Current("23step")
	apiBase := selfupdate.ResolveAPIBase(*apiFlag)
	home, _ := os.UserHomeDir()
	cwd, _ := os.Getwd()

	rep := doctorReport{
		OK:      true,
		Binary:  info,
		APIBase: apiBase,
		OutboundEndpoints: []string{
			apiBase + " (ingest, SSE, signed /dist/)",
			"https://app.23step.com (browser viewer & sign-in)",
			"https://mcp.23step.com (MCP read server)",
			"http://127.0.0.1:<cdp-port> (loopback Chrome DevTools only)",
		},
	}
	add := func(name, status, detail string) {
		if status == "fail" {
			rep.OK = false
		}
		rep.Checks = append(rep.Checks, doctorCheck{Name: name, Status: status, Detail: detail})
	}

	// 1. Binary provenance & package manager status.
	mgr := info.ManagedBy
	if mgr == "" {
		mgr = "standalone"
	}
	pinStatus := "warn"
	pinDetail := fmt.Sprintf("version=%s commit=%s managed_by=%s manifest_key_pinned=%v", info.Version, info.Commit, mgr, info.ManifestKeyPinned)
	if info.ManifestKeyPinned {
		pinStatus = "ok"
	}
	add("binary", pinStatus, pinDetail)

	// 2. macOS codesign + Apple Developer ID TeamIdentifier (+ Gatekeeper spctl for Overlay) verification.
	if runtime.GOOS == "darwin" {
		if info.Executable != "" {
			sigStatus := selfupdate.DetectMacCodeSignStatus(info.Executable)
			if sigStatus == "developer_id" {
				if err := selfupdate.VerifyMacCodeSign(info.Executable); err == nil {
					add("macos_cli_codesign", "ok", fmt.Sprintf("Apple Developer ID signature verified (Team %s) for %s", selfupdate.ExpectedAppleTeamID(), info.Executable))
				} else {
					add("macos_cli_codesign", "warn", err.Error())
				}
			} else if sigStatus == "adhoc" {
				add("macos_cli_codesign", "warn", "ad-hoc signed binary (not Apple Developer ID signed): "+info.Executable)
			} else {
				add("macos_cli_codesign", "warn", "binary is not signed with 23step Apple Developer ID certificate: "+info.Executable)
			}
		}
		for _, appPath := range []string{"/Applications/23step Overlay.app", filepath.Join(home, "Applications", "23step Overlay.app")} {
			if st, err := os.Stat(appPath); err == nil && st.IsDir() {
				sigStatus := selfupdate.DetectMacCodeSignStatus(appPath)
				if sigStatus != "developer_id" {
					add("macos_overlay_codesign", "warn", fmt.Sprintf("%s is %s (not Apple Developer ID signed for Team %s)", appPath, sigStatus, selfupdate.ExpectedAppleTeamID()))
				} else if out, err := exec.Command("/usr/bin/codesign", "--verify", "--deep", "--strict", appPath).CombinedOutput(); err != nil {
					add("macos_overlay_codesign", "warn", appPath+": "+strings.TrimSpace(string(out)))
				} else if spOut, spErr := exec.Command("/usr/sbin/spctl", "--assess", "--type", "execute", appPath).CombinedOutput(); spErr != nil {
					add("macos_overlay_codesign", "warn", appPath+" Gatekeeper check failed: "+strings.TrimSpace(string(spOut)))
				} else {
					add("macos_overlay_codesign", "ok", fmt.Sprintf("Apple Developer ID + Gatekeeper notarization verified (Team %s) for %s", selfupdate.ExpectedAppleTeamID(), appPath))
				}
				break
			}
		}
	}

	// 3. OAuth 2.1 credentials / API key presence & 0600 file permission check.
	checkKeyFiles := func() {
		envKey := strings.TrimSpace(os.Getenv("STEP23_OTEL_KEY"))
		if envKey == "" {
			envKey = strings.TrimSpace(os.Getenv("STEP23_TOKEN"))
		}
		foundKey := envKey != ""
		if envKey != "" {
			add("api_key_env", "ok", "API key present via environment variable")
		}
		credPath := strings.TrimSpace(os.Getenv("STEP23_CREDENTIALS_FILE"))
		if credPath == "" {
			credPath = filepath.Join(home, ".config", "23step", "credentials.json")
		}
		if st, err := os.Stat(credPath); err == nil && !st.IsDir() && st.Size() > 0 {
			foundKey = true
			perm := st.Mode().Perm()
			if runtime.GOOS != "windows" && perm&0o077 != 0 {
				add("oauth_credentials", "warn", fmt.Sprintf("%s has overly broad permissions %04o (run: chmod 600 %s)", credPath, perm, credPath))
			} else {
				add("oauth_credentials", "ok", fmt.Sprintf("%s present (OAuth 2.1, mode %04o)", credPath, perm))
			}
		}
		candidates := []string{
			filepath.Join(home, ".config", "23step-otel-key"),
			filepath.Join(home, ".config", "23step", "token"),
			filepath.Join(home, ".config", "23step", "otel-key"),
		}
		for _, p := range candidates {
			st, err := os.Stat(p)
			if err != nil || st.IsDir() || st.Size() == 0 {
				continue
			}
			foundKey = true
			perm := st.Mode().Perm()
			if runtime.GOOS != "windows" && perm&0o077 != 0 {
				add("api_key_file", "warn", fmt.Sprintf("%s has overly broad permissions %04o (run: chmod 600 %s)", p, perm, p))
			} else {
				add("api_key_file", "ok", fmt.Sprintf("%s present (mode %04o)", p, perm))
			}
		}
		if !foundKey {
			add("api_key", "warn", "not signed in yet (run `23step login` for OAuth 2.1, or save a static key to ~/.config/23step-otel-key); hooks fail open until configured")
		}
	}
	checkKeyFiles()

	// 4. Pause & .23stepignore state.
	if sup, reason, src := hooksinstall.CheckSuppression(cwd, home); sup {
		add("capture_guardrails", "info", fmt.Sprintf("capture is paused/ignored (%s: %s)", reason, src))
	} else {
		add("capture_guardrails", "ok", "capture active (run `23step pause` or add `.23stepignore` to suppress)")
	}

	// 5. Configured hooks summary (global + current repo).
	globalRep := hooksinstall.Status(home, cwd, home, true, os.Getenv("CODEX_HOME"), os.Getenv("CLINE_HOOKS_DIR"))
	var globalAgents []string
	for _, a := range globalRep.Agents {
		if a.Configured {
			globalAgents = append(globalAgents, a.Agent)
		}
	}
	repoRoot, _ := hooksinstall.ResolveTargetRoot(false, "")
	var repoAgents []string
	if repoRoot != "" && repoRoot != home {
		repoRep := hooksinstall.Status(repoRoot, cwd, home, false, "", "")
		for _, a := range repoRep.Agents {
			if a.Configured {
				repoAgents = append(repoAgents, a.Agent)
			}
		}
	}
	add("hooks", "info", fmt.Sprintf("global=[%s] repo=[%s]", strings.Join(globalAgents, ","), strings.Join(repoAgents, ",")))

	// 6. Live API /health & signed manifest verification (unless --offline).
	if !*offline {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiBase+"/health", nil)
		if err == nil {
			resp, derr := (&http.Client{Timeout: 8 * time.Second}).Do(req)
			if derr != nil {
				add("api_health", "fail", fmt.Sprintf("GET %s/health failed: %v", apiBase, derr))
			} else {
				_, _ = io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					add("api_health", "ok", fmt.Sprintf("GET %s/health -> 200 OK", apiBase))
				} else {
					add("api_health", "fail", fmt.Sprintf("GET %s/health -> HTTP %d", apiBase, resp.StatusCode))
				}
			}
		}
		if chk, cerr := selfupdate.Check(ctx, selfupdate.Options{BinaryName: "23step", APIBase: apiBase}); cerr != nil {
			add("signed_manifest", "fail", cerr.Error())
		} else if chk.UpdateAvailable {
			hint := chk.UpgradeCommand
			if hint == "" {
				hint = "23step update"
			}
			add("signed_manifest", "info", fmt.Sprintf("verified manifest (%s); update available -> %s", chk.RemoteVersion, hint))
		} else {
			add("signed_manifest", "ok", fmt.Sprintf("verified manifest (%s); up to date", chk.RemoteVersion))
		}
	}

	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(rep)
		if !rep.OK {
			return 1
		}
		return 0
	}
	fmt.Printf("23step doctor (%s)\n", apiBase)
	for _, c := range rep.Checks {
		fmt.Printf("  [%-4s] %-24s %s\n", strings.ToUpper(c.Status), c.Name, c.Detail)
	}
	fmt.Println("Outbound network endpoints:")
	for _, ep := range rep.OutboundEndpoints {
		fmt.Printf("  - %s\n", ep)
	}
	if !rep.OK {
		return 1
	}
	return 0
}

func pauseCmd(args []string) int {
	fs := flag.NewFlagSet("pause", flag.ContinueOnError)
	repoScope := fs.Bool("repo", false, "create .23stepignore in the current repository/directory instead of pausing globally")
	globalScope := fs.Bool("global", false, "pause capture globally on this machine (~/.config/23step/paused)")
	dirFlag := fs.String("dir", "", "target repository directory for --repo")
	reason := fs.String("reason", "", "optional reason recorded in the pause marker")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	global := !*repoScope || *globalScope
	home, _ := os.UserHomeDir()
	root := ""
	if !global {
		var err error
		root, err = hooksinstall.ResolveTargetRoot(false, *dirFlag)
		if err != nil {
			fmt.Fprintf(os.Stderr, "23step pause: %v\n", err)
			return 1
		}
	}
	p, err := hooksinstall.Pause(global, root, home, *reason)
	if err != nil {
		fmt.Fprintf(os.Stderr, "23step pause: %v\n", err)
		return 1
	}
	if global {
		fmt.Printf("Paused 23step capture globally (%s). Run `23step resume` to re-enable.\n", p)
	} else {
		fmt.Printf("Ignored repository for 23step capture (%s). Run `23step resume --repo` to re-enable.\n", p)
	}
	return 0
}

func resumeCmd(args []string) int {
	fs := flag.NewFlagSet("resume", flag.ContinueOnError)
	repoScope := fs.Bool("repo", false, "remove .23stepignore in the current repository/directory")
	globalScope := fs.Bool("global", false, "remove global pause (~/.config/23step/paused)")
	dirFlag := fs.String("dir", "", "target repository directory for --repo")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	global := !*repoScope || *globalScope
	home, _ := os.UserHomeDir()
	root := ""
	if !global {
		var err error
		root, err = hooksinstall.ResolveTargetRoot(false, *dirFlag)
		if err != nil {
			fmt.Fprintf(os.Stderr, "23step resume: %v\n", err)
			return 1
		}
	}
	p, removed, err := hooksinstall.Resume(global, root, home)
	if err != nil {
		fmt.Fprintf(os.Stderr, "23step resume: %v\n", err)
		return 1
	}
	if removed {
		fmt.Printf("Resumed 23step capture (removed %s).\n", p)
	} else {
		fmt.Printf("23step capture was already active (%s not present).\n", p)
	}
	return 0
}

func redactCmd(args []string) int {
	fs := flag.NewFlagSet("redact", flag.ContinueOnError)
	noPII := fs.Bool("no-pii", false, "disable email PII redaction (still scrubs secrets & tokens)")
	asJSON := fs.Bool("json", false, "output redacted text and metadata as JSON")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	var raw string
	if fs.NArg() > 0 && fs.Arg(0) != "-" {
		raw = strings.Join(fs.Args(), " ")
	} else {
		b, err := io.ReadAll(os.Stdin)
		if err != nil {
			fmt.Fprintf(os.Stderr, "23step redact: %v\n", err)
			return 1
		}
		raw = string(b)
	}
	cleaned, redacted, truncated := contract.RedactTracePII(raw, !*noPII)
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(map[string]any{
			"text":       cleaned,
			"redacted":   redacted,
			"truncated":  truncated,
			"redact_pii": !*noPII,
		})
		return 0
	}
	fmt.Print(cleaned)
	if !strings.HasSuffix(cleaned, "\n") {
		fmt.Println()
	}
	return 0
}
