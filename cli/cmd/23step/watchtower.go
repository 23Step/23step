package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/23Step/23step/cli/internal/agent"
	"github.com/23Step/23step/cli/internal/authstore"
	wtinternal "github.com/23Step/23step/cli/internal/watchtower"
	"github.com/23Step/23step/cli/pkg/client"
	wt "github.com/23Step/23step/cli/pkg/watchtower"
)

func watchtowerCmd(args []string) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		watchtowerUsage()
		return 0
	}
	switch args[0] {
	case "status":
		return watchtowerStatusCmd(args[1:])
	case "sync":
		return watchtowerSyncCmd(args[1:])
	case "presets":
		return watchtowerPresetsCmd(args[1:])
	case "validate":
		return watchtowerValidateCmd(args[1:])
	case "test":
		return watchtowerTestCmd(args[1:])
	case "proxy":
		return watchtowerProxyCmd(args[1:])
	case "mcp-wrap":
		return watchtowerMCPWrapCmd(args[1:])
	case "scan-local":
		return watchtowerScanLocalCmd(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "23step watchtower: unknown subcommand %q\n\n", args[0])
		watchtowerUsage()
		return 2
	}
}

func watchtowerUsage() {
	fmt.Fprintf(os.Stderr, `23step Watchtower — org policy engine, local HTTP/HTTPS forward proxy, MCP guard, and passive inventory.

Usage:
  23step watchtower status [--state-dir PATH] [--json]
  23step watchtower sync [--api URL] [--token-file PATH] [--state-dir PATH] [--json]
  23step watchtower presets [--show off|relaxed|balanced|strict] [--network] [--json]
  23step watchtower validate [--policy FILE] [--network FILE] [--kind domains|mcp|dlp|taint] [--json] [FILE...]
  23step watchtower test [--type TYPE] [--tool NAME] [--server NAME] [--target TARGET] [--domain HOST] [--method METHOD] [--path PATH] [--dlp-direction request|response] [--mcp] [--response] [--preset LEVEL] [--policy FILE] [--network-dir DIR] [--state-dir PATH] [--session ID] [--json] [TEXT|-]
  23step watchtower proxy [--listen 127.0.0.1:18787] [--allow-non-loopback] [--mitm-ca] [--allow-mitm] [--preset LEVEL] [--api URL] [--token-file PATH] [--state-dir PATH] [--sync-interval 15s] [--offline]
  23step watchtower mcp-wrap [--server-name NAME] [--preset LEVEL] [--api URL] [--token-file PATH] [--state-dir PATH] [--session ID] [--run-id ID] [--sync-interval 15s] [--offline] -- <command> [args...]
  23step watchtower scan-local [--dir PATH] [--report] [--api URL] [--token-file PATH] [--state-dir PATH] [--json]

Note: --mitm-ca enables an opt-in self-signed local CA under <state-dir>/watchtower-ca.pem and NEVER modifies the OS trust store automatically.
`)
}

func resolveWatchtowerStateDir(explicit string) (string, error) {
	if s := strings.TrimSpace(explicit); s != "" {
		return s, nil
	}
	return agent.DefaultStateDir()
}

func resolveWatchtowerAPI(explicit string) string {
	if s := strings.TrimSpace(explicit); s != "" {
		return agent.NormalizeAPIBase(s)
	}
	if s := strings.TrimSpace(os.Getenv("STEP23_API")); s != "" {
		return agent.NormalizeAPIBase(s)
	}
	if s := strings.TrimSpace(os.Getenv("STEP23_OTEL_ENDPOINT")); s != "" {
		return agent.NormalizeAPIBase(s)
	}
	if ep := preferredLocalAPIEndpoint(); ep != "" {
		return ep
	}
	return "https://api.23step.com"
}

func newOptionalWatchtowerClient(apiURL, tokenFile string) (*client.Client, error) {
	base := resolveWatchtowerAPI(apiURL)
	if base == "" {
		return nil, fmt.Errorf("missing API URL")
	}
	resolved, err := authstore.Resolve(strings.TrimSpace(tokenFile), base)
	if err != nil {
		if isLoopbackHTTPURL(base) && strings.TrimSpace(tokenFile) == "" {
			return client.New(base, ""), nil
		}
		return nil, err
	}
	if resolved.Source != nil {
		return client.NewWithSource(base, resolved.Source), nil
	}
	return client.New(base, ""), nil
}

func watchtowerStatusCmd(args []string) int {
	fs := flag.NewFlagSet("watchtower status", flag.ContinueOnError)
	stateDirFlag := fs.String("state-dir", "", "state directory")
	asJSON := fs.Bool("json", false, "output status as JSON")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	dir, err := resolveWatchtowerStateDir(*stateDirFlag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "23step watchtower: %v\n", err)
		return 1
	}

	daemonRunning := true
	st, err := agent.WatchtowerStatus(dir)
	if err != nil {
		daemonRunning = false
		mgr := wtinternal.NewManager(wtinternal.ManagerOptions{StateDir: dir})
		st = mgr.Status()
	}

	if *asJSON {
		out := struct {
			DaemonRunning bool `json:"daemon_running"`
			wtinternal.ManagerStatus
		}{
			DaemonRunning: daemonRunning,
			ManagerStatus: st,
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(out)
		return 0
	}

	fmt.Printf("daemon_running: %t\n", daemonRunning)
	fmt.Printf("version: %d\n", st.Version)
	fmt.Printf("etag: %s\n", st.ETag)
	fmt.Printf("policy_preset: %s (mode=%s, rules=%d)\n", st.PolicyPreset, st.PolicyMode, st.PolicyRules)
	fmt.Printf("network_preset: %s (domains=%t, mcp=%t, dlp=%t)\n", st.NetworkPreset, st.DomainsEnabled, st.MCPEnabled, st.DLPEnabled)
	if st.ProxyRunning {
		fmt.Printf("proxy: running (%s)\n", st.ProxyListen)
	} else {
		fmt.Println("proxy: stopped")
	}
	fmt.Printf("mcp_pins: %d\n", st.PinCount)
	if st.LastSyncAt != "" {
		fmt.Printf("last_sync_at: %s\n", st.LastSyncAt)
	}
	if st.LastSyncError != "" {
		fmt.Printf("last_sync_error: %s\n", st.LastSyncError)
	}
	if st.CachePath != "" {
		fmt.Printf("cache: %s\n", st.CachePath)
	}
	return 0
}

func watchtowerSyncCmd(args []string) int {
	fs := flag.NewFlagSet("watchtower sync", flag.ContinueOnError)
	apiFlag := fs.String("api", "", "API base URL")
	tokenFile := fs.String("token-file", "", "file containing bearer token")
	stateDirFlag := fs.String("state-dir", "", "state directory")
	asJSON := fs.Bool("json", false, "output result as JSON")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	dir, err := resolveWatchtowerStateDir(*stateDirFlag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "23step watchtower: %v\n", err)
		return 1
	}

	if strings.TrimSpace(*apiFlag) == "" && strings.TrimSpace(*tokenFile) == "" {
		if resp, serr := agent.WatchtowerSync(dir); serr == nil {
			if *asJSON {
				_ = json.NewEncoder(os.Stdout).Encode(resp)
				return 0
			}
			fmt.Printf("synced via daemon: version=%d etag=%s policy_preset=%s network_preset=%s changed=%t\n",
				resp.Version, resp.ETag, resp.PolicyPreset, resp.NetworkPreset, resp.Changed)
			return 0
		}
	}

	cl, err := newOptionalWatchtowerClient(*apiFlag, *tokenFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "23step watchtower sync: %v\n", err)
		return 1
	}
	mgr := wtinternal.NewManager(wtinternal.ManagerOptions{
		Client:   cl,
		StateDir: dir,
		Hostname: agent.ResolveHostname(""),
	})
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	bundle, changed, err := mgr.Sync(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "23step watchtower sync: %v\n", err)
		return 1
	}
	if *asJSON {
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{
			"ok":             true,
			"version":        bundle.Version,
			"etag":           bundle.ETag,
			"policy_preset":  bundle.PolicyPreset,
			"network_preset": bundle.NetworkPreset,
			"changed":        changed,
		})
		return 0
	}
	fmt.Printf("synced: version=%d etag=%s policy_preset=%s network_preset=%s changed=%t\n",
		bundle.Version, bundle.ETag, bundle.PolicyPreset, bundle.NetworkPreset, changed)
	return 0
}

func watchtowerPresetsCmd(args []string) int {
	fs := flag.NewFlagSet("watchtower presets", flag.ContinueOnError)
	showFlag := fs.String("show", "", "print embedded YAML for a preset (off|relaxed|balanced|strict)")
	showNet := fs.Bool("network", false, "with --show, print network config files instead of policy.yaml")
	asJSON := fs.Bool("json", false, "output presets as JSON")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}

	if level := strings.TrimSpace(*showFlag); level != "" {
		if *showNet {
			files, err := wt.NetworkPresetFiles(level)
			if err != nil {
				fmt.Fprintf(os.Stderr, "23step watchtower presets: %v\n", err)
				return 2
			}
			if *asJSON {
				enc := json.NewEncoder(os.Stdout)
				enc.SetIndent("", "  ")
				_ = enc.Encode(files)
				return 0
			}
			for i, f := range files {
				if i > 0 {
					fmt.Println()
				}
				fmt.Printf("# --- %s (%s) ---\n%s", f.Name, f.Kind, f.Content)
				if !strings.HasSuffix(f.Content, "\n") {
					fmt.Println()
				}
			}
			return 0
		}
		raw, err := wt.PolicyPresetYAML(level)
		if err != nil {
			fmt.Fprintf(os.Stderr, "23step watchtower presets: %v\n", err)
			return 2
		}
		if *asJSON {
			_ = json.NewEncoder(os.Stdout).Encode(map[string]string{
				"preset": wt.NormalizePreset(level),
				"yaml":   raw,
			})
			return 0
		}
		fmt.Print(raw)
		if !strings.HasSuffix(raw, "\n") {
			fmt.Println()
		}
		return 0
	}

	infos := wt.ListPresetInfos()
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(infos)
		return 0
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tLABEL\tRULES\tASK\tDENY\tNETWORK")
	for _, info := range infos {
		fmt.Fprintf(tw, "%s\t%s\t%d\t%d\t%d\t%s\n",
			info.ID, info.Label, info.PolicyRules, info.AskRules, info.DenyRules, info.NetworkMode)
	}
	_ = tw.Flush()
	return 0
}

type stringSliceFlag []string

func (s *stringSliceFlag) String() string { return strings.Join(*s, ",") }
func (s *stringSliceFlag) Set(v string) error {
	*s = append(*s, v)
	return nil
}

func watchtowerValidateCmd(args []string) int {
	fs := flag.NewFlagSet("watchtower validate", flag.ContinueOnError)
	var policyFiles, networkFiles stringSliceFlag
	fs.Var(&policyFiles, "policy", "path to a policy.yaml/json file (repeatable)")
	fs.Var(&networkFiles, "network", "path to a network config yaml/json file (repeatable)")
	kindFlag := fs.String("kind", "", "explicit network config kind (domains|mcp|dlp|taint)")
	asJSON := fs.Bool("json", false, "output validation report as JSON")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}

	type target struct {
		path     string
		isPolicy bool
	}
	var targets []target
	for _, p := range policyFiles {
		targets = append(targets, target{path: p, isPolicy: true})
	}
	for _, p := range networkFiles {
		targets = append(targets, target{path: p, isPolicy: false})
	}
	for _, p := range fs.Args() {
		base := strings.ToLower(filepath.Base(p))
		slash := filepath.ToSlash(strings.ToLower(p))
		isPol := strings.TrimSpace(*kindFlag) == "" && (strings.HasPrefix(base, "policy") ||
			strings.Contains(slash, "/policies/") ||
			strings.HasPrefix(slash, "policies/") ||
			base == "off.yaml" || base == "relaxed.yaml" || base == "balanced.yaml" || base == "strict.yaml")
		targets = append(targets, target{path: p, isPolicy: isPol})
	}
	if len(targets) == 0 {
		fmt.Fprintln(os.Stderr, "23step watchtower validate: provide --policy FILE, --network FILE, or positional file paths")
		return 2
	}

	type fileResult struct {
		Path  string `json:"path"`
		Kind  string `json:"kind"`
		Valid bool   `json:"valid"`
		Error string `json:"error,omitempty"`
	}
	results := make([]fileResult, 0, len(targets))
	allOK := true

	for _, t := range targets {
		raw, err := os.ReadFile(t.path)
		if err != nil {
			allOK = false
			results = append(results, fileResult{Path: t.path, Valid: false, Error: err.Error()})
			continue
		}
		if t.isPolicy {
			if _, perr := wt.ParsePolicy(string(raw)); perr != nil {
				allOK = false
				results = append(results, fileResult{Path: t.path, Kind: "policy", Valid: false, Error: perr.Error()})
			} else {
				results = append(results, fileResult{Path: t.path, Kind: "policy", Valid: true})
			}
		} else {
			kind, verr := wt.ValidateNetworkFile(filepath.Base(t.path), *kindFlag, string(raw))
			if verr != nil {
				allOK = false
				results = append(results, fileResult{Path: t.path, Kind: kind, Valid: false, Error: verr.Error()})
			} else {
				results = append(results, fileResult{Path: t.path, Kind: kind, Valid: true})
			}
		}
	}

	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(map[string]any{"valid": allOK, "files": results})
	} else {
		for _, r := range results {
			if r.Valid {
				fmt.Printf("OK    %s (%s)\n", r.Path, r.Kind)
			} else {
				fmt.Fprintf(os.Stderr, "FAIL  %s: %s\n", r.Path, r.Error)
			}
		}
	}
	if !allOK {
		return 1
	}
	return 0
}

func watchtowerTestCmd(args []string) int {
	fs := flag.NewFlagSet("watchtower test", flag.ContinueOnError)
	eventType := fs.String("type", wt.TypeShellCommands, "event type (prompts|thoughts|tool_calls|tool_results|shell_commands|file_reads|file_edits|mcp_calls|mcp_results|all)")
	toolName := fs.String("tool", "", "tool name")
	serverName := fs.String("server", "", "MCP server name (evaluates mcp.yaml when combined with --tool)")
	targetFlag := fs.String("target", "", "event target (file path, host, or server)")
	domainFlag := fs.String("domain", "", "test outbound domain against domains.yaml")
	methodFlag := fs.String("method", "GET", "HTTP method for --domain")
	pathFlag := fs.String("path", "/", "URL path for --domain")
	dlpDir := fs.String("dlp-direction", "", "test payload against dlp.yaml (request|response)")
	isMCP := fs.Bool("mcp", false, "mark --dlp-direction test as MCP payload")
	isResp := fs.Bool("response", false, "with --server/--tool, treat text as MCP tool response")
	presetFlag := fs.String("preset", "", "override config using embedded preset (off|relaxed|balanced|strict)")
	policyFile := fs.String("policy", "", "load policy.yaml from local file")
	networkDir := fs.String("network-dir", "", "load network *.yaml files from local directory")
	stateDirFlag := fs.String("state-dir", "", "state directory containing watchtower-config.json")
	sessionID := fs.String("session", "cli-test", "session ID for taint evaluation")
	inputFlag := fs.String("input", "", "sample text to test (alternative to positional args or '-' for stdin)")
	asJSON := fs.Bool("json", false, "print EvalMatch as JSON")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}

	dir, err := resolveWatchtowerStateDir(*stateDirFlag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "23step watchtower test: %v\n", err)
		return 1
	}

	mgr, err := loadTestManager(dir, *presetFlag, *policyFile, *networkDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "23step watchtower test: %v\n", err)
		return 1
	}

	text := *inputFlag
	if text == "" {
		text = strings.Join(fs.Args(), " ")
	}
	if text == "-" {
		raw, rerr := io.ReadAll(io.LimitReader(os.Stdin, 2<<20))
		if rerr != nil {
			fmt.Fprintf(os.Stderr, "23step watchtower test: read stdin: %v\n", rerr)
			return 1
		}
		text = string(raw)
	}

	eng := mgr.Engine()
	var match wt.EvalMatch
	switch {
	case strings.TrimSpace(*domainFlag) != "":
		match = eng.EvaluateDomain(*sessionID, *methodFlag, *domainFlag, *pathFlag)
	case strings.TrimSpace(*dlpDir) != "":
		d := strings.ToLower(strings.TrimSpace(*dlpDir))
		if d != "request" && d != "response" {
			fmt.Fprintln(os.Stderr, "23step watchtower test: --dlp-direction must be request or response")
			return 2
		}
		match = eng.EvaluateDLP(d, *targetFlag, text, *isMCP)
	case strings.TrimSpace(*serverName) != "":
		if *isResp {
			match = eng.EvaluateMCPCall(*serverName, *toolName, "", text)
		} else {
			match = eng.EvaluateMCPCall(*serverName, *toolName, text, "")
		}
	default:
		if strings.TrimSpace(text) == "" {
			fmt.Fprintln(os.Stderr, "23step watchtower test: provide text (or '-' for stdin), --domain, or --server")
			return 2
		}
		match = eng.EvaluateEvent(wt.EvalInput{
			SessionID: *sessionID,
			EventType: *eventType,
			ToolName:  *toolName,
			Server:    *serverName,
			Target:    *targetFlag,
			Text:      text,
		})
	}

	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(match)
		return 0
	}
	if !match.Matched {
		fmt.Printf("action: %s (no rule matched)\n", wt.ActionAllow)
		return 0
	}
	fmt.Printf("action: %s\n", match.Action)
	fmt.Printf("rule_id: %s\n", match.RuleID)
	fmt.Printf("rule_name: %s\n", match.RuleName)
	fmt.Printf("source: %s (%s)\n", match.Source, match.ConfigFile)
	if match.Severity != "" {
		fmt.Printf("severity: %s\n", match.Severity)
	}
	if match.Message != "" {
		fmt.Printf("message: %s\n", match.Message)
	}
	if match.MatchPreview != "" {
		fmt.Printf("preview: %s\n", match.MatchPreview)
	}
	if match.RedactedBody != "" {
		fmt.Printf("redacted: true\n")
	}
	return 0
}

func loadTestManager(stateDir, preset, policyPath, networkDir string) (*wtinternal.Manager, error) {
	mgr := wtinternal.NewManager(wtinternal.ManagerOptions{StateDir: stateDir})
	bundle := mgr.Bundle()
	modified := false

	if strings.TrimSpace(preset) != "" {
		pb, err := wtinternal.BuildPresetBundle(preset, preset)
		if err != nil {
			return nil, err
		}
		bundle = pb
		modified = true
	}
	if strings.TrimSpace(policyPath) != "" {
		raw, err := os.ReadFile(policyPath)
		if err != nil {
			return nil, err
		}
		pol, err := wt.ParsePolicy(string(raw))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", policyPath, err)
		}
		bundle.PolicyPreset = pol.Mode
		bundle.PolicyYAML = string(raw)
		modified = true
	}
	if strings.TrimSpace(networkDir) != "" {
		entries, err := os.ReadDir(networkDir)
		if err != nil {
			return nil, err
		}
		var files []wt.NetworkFileDoc
		for _, ent := range entries {
			if ent.IsDir() || !wt.IsValidNetworkFileName(ent.Name()) {
				continue
			}
			full := filepath.Join(networkDir, ent.Name())
			raw, rerr := os.ReadFile(full)
			if rerr != nil {
				return nil, rerr
			}
			kind, verr := wt.ValidateNetworkFile(ent.Name(), "", string(raw))
			if verr != nil {
				return nil, fmt.Errorf("%s: %w", full, verr)
			}
			files = append(files, wt.NetworkFileDoc{
				Name:    ent.Name(),
				Kind:    kind,
				Content: string(raw),
			})
		}
		bundle.NetworkPreset = wt.PresetCustom
		bundle.NetworkFiles = files
		modified = true
	}
	if modified {
		bundle.ETag = ""
		if err := mgr.LoadBundle(bundle, false); err != nil {
			return nil, err
		}
	}
	return mgr, nil
}

func watchtowerProxyCmd(args []string) int {
	fs := flag.NewFlagSet("watchtower proxy", flag.ContinueOnError)
	listenFlag := fs.String("listen", "", "listen address (default domains.yaml listen or 127.0.0.1:18787)")
	allowNonLoopback := fs.Bool("allow-non-loopback", false, "allow binding to non-loopback interfaces")
	mitmCA := fs.Bool("mitm-ca", false, "enable opt-in self-signed local CA MITM inside HTTPS CONNECT (never modifies OS trust store)")
	allowMITM := fs.Bool("allow-mitm", false, "honor domains.yaml tls_mitm_enabled flag using local CA")
	presetFlag := fs.String("preset", "", "run with embedded preset (off|relaxed|balanced|strict) instead of syncing")
	apiFlag := fs.String("api", "", "API base URL")
	tokenFile := fs.String("token-file", "", "file containing bearer token")
	stateDirFlag := fs.String("state-dir", "", "state directory for config cache, pins, and optional local CA")
	syncInterval := fs.Duration("sync-interval", wtinternal.DefaultSyncInterval, "config sync interval")
	offline := fs.Bool("offline", false, "do not sync from API (use local cache or --preset)")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	dir, err := resolveWatchtowerStateDir(*stateDirFlag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "23step watchtower proxy: %v\n", err)
		return 1
	}

	var apiClient wtinternal.APIClient
	if !*offline {
		if cl, cerr := newOptionalWatchtowerClient(*apiFlag, *tokenFile); cerr == nil {
			apiClient = cl
		}
	}

	curRunFn := func() (string, string) {
		if cur, ok := agent.ResolveCurrentRun(dir, "", *apiFlag); ok {
			return cur.RunID, cur.SessionID
		}
		return "", ""
	}

	mgr := wtinternal.NewManager(wtinternal.ManagerOptions{
		Client:       apiClient,
		StateDir:     dir,
		Hostname:     agent.ResolveHostname(""),
		SyncInterval: *syncInterval,
		CurrentRunFn: curRunFn,
	})

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	if strings.TrimSpace(*presetFlag) != "" {
		pb, perr := wtinternal.BuildPresetBundle(*presetFlag, *presetFlag)
		if perr != nil {
			fmt.Fprintf(os.Stderr, "23step watchtower proxy: %v\n", perr)
			return 2
		}
		if err := mgr.LoadBundle(pb, false); err != nil {
			fmt.Fprintf(os.Stderr, "23step watchtower proxy: %v\n", err)
			return 1
		}
	} else if apiClient != nil {
		sctx, scancel := context.WithTimeout(ctx, 5*time.Second)
		if _, _, serr := mgr.Sync(sctx); serr != nil {
			fmt.Fprintf(os.Stderr, "23step watchtower proxy: initial sync failed (using cache): %v\n", serr)
		}
		scancel()
		go mgr.RunSyncLoop(ctx, *syncInterval)
	}

	listen := strings.TrimSpace(*listenFlag)
	if listen == "" {
		listen = strings.TrimSpace(mgr.Engine().DomainsSnapshot().Listen)
	}
	if listen == "" {
		listen = wt.DefaultListenAddr
	}

	proxy, err := wtinternal.NewForwardProxy(wtinternal.ProxyOptions{
		Listen:           listen,
		AllowNonLoopback: *allowNonLoopback,
		ForceMITM:        *mitmCA,
		AllowMITM:        *allowMITM,
		StateDir:         dir,
		Manager:          mgr,
		CurrentRunFn:     curRunFn,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "23step watchtower proxy: %v\n", err)
		return 2
	}
	if err := proxy.Start(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "23step watchtower proxy: %v\n", err)
		return 1
	}
	defer func() {
		fctx, fcancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer fcancel()
		_ = mgr.Flush(fctx)
	}()

	proxyURL := "http://" + proxy.Addr()
	fmt.Fprintf(os.Stderr, "23step watchtower proxy listening on %s\n", proxy.Addr())
	fmt.Fprintf(os.Stderr, "export HTTP_PROXY=%s HTTPS_PROXY=%s\n", proxyURL, proxyURL)
	if caPath := proxy.CACertPath(); caPath != "" {
		fmt.Fprintf(os.Stderr, "local MITM CA certificate: %s (OS trust store is NOT modified automatically)\n", caPath)
		fmt.Fprintf(os.Stderr, "export SSL_CERT_FILE=%s NODE_EXTRA_CA_CERTS=%s\n", caPath, caPath)
	}

	<-ctx.Done()
	return 0
}

func watchtowerMCPWrapCmd(args []string) int {
	fs := flag.NewFlagSet("watchtower mcp-wrap", flag.ContinueOnError)
	serverName := fs.String("server-name", "", "logical MCP server name (defaults to command basename)")
	fs.StringVar(serverName, "server", "", "alias for --server-name")
	presetFlag := fs.String("preset", "", "run with embedded preset (off|relaxed|balanced|strict)")
	apiFlag := fs.String("api", "", "API base URL")
	tokenFile := fs.String("token-file", "", "file containing bearer token")
	stateDirFlag := fs.String("state-dir", "", "state directory")
	sessionID := fs.String("session", os.Getenv("STEP23_SESSION"), "session ID")
	runID := fs.String("run-id", os.Getenv("STEP23_RUN_ID"), "run ID")
	syncInterval := fs.Duration("sync-interval", wtinternal.DefaultSyncInterval, "config sync interval")
	offline := fs.Bool("offline", false, "do not sync from API")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cmdArgs := fs.Args()
	if len(cmdArgs) == 0 {
		fmt.Fprintln(os.Stderr, "23step watchtower mcp-wrap: target command is required (e.g. 23step watchtower mcp-wrap --server-name fs -- npx @modelcontextprotocol/server-filesystem@1.0.0 .)")
		return 2
	}
	dir, err := resolveWatchtowerStateDir(*stateDirFlag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "23step watchtower mcp-wrap: %v\n", err)
		return 1
	}

	var apiClient wtinternal.APIClient
	if !*offline {
		if cl, cerr := newOptionalWatchtowerClient(*apiFlag, *tokenFile); cerr == nil {
			apiClient = cl
		}
	}
	curRunFn := func() (string, string) {
		if cur, ok := agent.ResolveCurrentRun(dir, *sessionID, *apiFlag); ok {
			return cur.RunID, cur.SessionID
		}
		return "", ""
	}
	mgr := wtinternal.NewManager(wtinternal.ManagerOptions{
		Client:       apiClient,
		StateDir:     dir,
		Hostname:     agent.ResolveHostname(""),
		SyncInterval: *syncInterval,
		CurrentRunFn: curRunFn,
	})

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	if strings.TrimSpace(*presetFlag) != "" {
		pb, perr := wtinternal.BuildPresetBundle(*presetFlag, *presetFlag)
		if perr != nil {
			fmt.Fprintf(os.Stderr, "23step watchtower mcp-wrap: %v\n", perr)
			return 2
		}
		if err := mgr.LoadBundle(pb, false); err != nil {
			fmt.Fprintf(os.Stderr, "23step watchtower mcp-wrap: %v\n", err)
			return 1
		}
	} else if apiClient != nil {
		sctx, scancel := context.WithTimeout(ctx, 3*time.Second)
		_, _, _ = mgr.Sync(sctx)
		scancel()
		go mgr.RunSyncLoop(ctx, *syncInterval)
	}

	err = wtinternal.RunStdioWrapper(ctx, wtinternal.StdioWrapOptions{
		ServerName: *serverName,
		Command:    cmdArgs[0],
		Args:       cmdArgs[1:],
		SessionID:  *sessionID,
		RunID:      *runID,
		Stdin:      os.Stdin,
		Stdout:     os.Stdout,
		Stderr:     os.Stderr,
		Manager:    mgr,
	})
	fctx, fcancel := context.WithTimeout(context.Background(), 2*time.Second)
	_ = mgr.Flush(fctx)
	fcancel()
	if err != nil {
		fmt.Fprintf(os.Stderr, "23step watchtower mcp-wrap: %v\n", err)
		return 1
	}
	return 0
}

func watchtowerScanLocalCmd(args []string) int {
	fs := flag.NewFlagSet("watchtower scan-local", flag.ContinueOnError)
	dirFlag := fs.String("dir", "", "workspace directory to scan (defaults to current working directory)")
	report := fs.Bool("report", false, "report discovered inventory items to 23step Watchtower")
	apiFlag := fs.String("api", "", "API base URL (used with --report)")
	tokenFile := fs.String("token-file", "", "file containing bearer token (used with --report)")
	stateDirFlag := fs.String("state-dir", "", "state directory")
	asJSON := fs.Bool("json", false, "output inventory as JSON")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}

	ws := strings.TrimSpace(*dirFlag)
	if ws == "" {
		var err error
		ws, err = os.Getwd()
		if err != nil {
			fmt.Fprintf(os.Stderr, "23step watchtower scan-local: %v\n", err)
			return 1
		}
	}
	items := wtinternal.DiscoverLocalInventory(ws)

	reported := false
	if *report && len(items) > 0 {
		stateDir, _ := resolveWatchtowerStateDir(*stateDirFlag)
		if strings.TrimSpace(*apiFlag) == "" && strings.TrimSpace(*tokenFile) == "" && stateDir != "" {
			if err := agent.WatchtowerReportInventory(stateDir, items); err == nil {
				reported = true
			}
		}
		if !reported {
			cl, err := newOptionalWatchtowerClient(*apiFlag, *tokenFile)
			if err != nil {
				fmt.Fprintf(os.Stderr, "23step watchtower scan-local --report: %v\n", err)
				return 1
			}
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			err = cl.PostWatchtowerInventory(ctx, items)
			cancel()
			if err != nil {
				fmt.Fprintf(os.Stderr, "23step watchtower scan-local --report: %v\n", err)
				return 1
			}
			reported = true
		}
	}

	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(map[string]any{
			"workspace": ws,
			"count":     len(items),
			"reported":  reported,
			"items":     items,
		})
		return 0
	}
	if len(items) == 0 {
		fmt.Println("no local MCP servers, skills, rule files, or hooks discovered")
		return 0
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "KIND\tNAME\tHARNESS\tENDPOINT\tSOURCE")
	for _, it := range items {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", it.Kind, it.Name, it.Harness, it.Endpoint, it.SourcePath)
	}
	_ = tw.Flush()
	if reported {
		fmt.Printf("\nreported %d items to Watchtower\n", len(items))
	}
	return 0
}
