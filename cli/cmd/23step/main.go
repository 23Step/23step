package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/jezek/xgb"

	"github.com/23Step/23step-client/cli/internal/agent"
	"github.com/23Step/23step-client/cli/internal/hooksinstall"
	"github.com/23Step/23step-client/cli/internal/reconcile"
	"github.com/23Step/23step-client/cli/internal/selfupdate"
	"github.com/23Step/23step-client/cli/internal/tokenfile"
)

func main() {
	log.SetPrefix("23step: ")
	log.SetFlags(log.LstdFlags)
	xgb.Logger = log.New(nopWriter{}, "", 0)

	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	switch os.Args[1] {
	case "start":
		os.Exit(start(os.Args[2:]))
	case "stop":
		selfupdate.MaybeSpawnBackgroundUpdate("23step", backgroundUpdateAPI(os.Args[2:]))
		os.Exit(stop(os.Args[2:]))
	case "status":
		selfupdate.MaybeSpawnBackgroundUpdate("23step", backgroundUpdateAPI(os.Args[2:]))
		os.Exit(status(os.Args[2:]))
	case "note":
		selfupdate.MaybeSpawnBackgroundUpdate("23step", backgroundUpdateAPI(os.Args[2:]))
		os.Exit(note(os.Args[2:]))
	case "feedback":
		selfupdate.MaybeSpawnBackgroundUpdate("23step", backgroundUpdateAPI(os.Args[2:]))
		os.Exit(feedback(os.Args[2:]))
	case "finalize":
		selfupdate.MaybeSpawnBackgroundUpdate("23step", backgroundUpdateAPI(os.Args[2:]))
		os.Exit(finalize(os.Args[2:]))
	case "reconcile":
		os.Exit(reconcileCmd(os.Args[2:]))
	case "login":
		os.Exit(loginCmd(os.Args[2:]))
	case "hooks":
		os.Exit(hooksCmd(os.Args[2:]))
	case "doctor":
		os.Exit(doctorCmd(os.Args[2:]))
	case "pause":
		os.Exit(pauseCmd(os.Args[2:]))
	case "resume":
		os.Exit(resumeCmd(os.Args[2:]))
	case "redact":
		os.Exit(redactCmd(os.Args[2:]))
	case "update":
		os.Exit(selfupdate.RunUpdateCLI("23step", updateArgs(os.Args[2:])))
	case "version", "-v", "--version":
		os.Exit(selfupdate.RunVersionCLI("23step", os.Args[2:]))
	case selfupdate.InternalAutoUpdateSubcommand:
		os.Exit(selfupdate.RunInternalAutoUpdate("23step", os.Args[2:]))
	case "-h", "--help", "help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n", os.Args[1])
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprintf(os.Stderr, `23step records X11 clicks and key presses and uploads a screenshot per action.

Usage:
  23step start --api URL [--run-name NAME] [--prompt TEXT] [--session grok-agent-CONVERSATION] [--hostname NAME] [--token-file PATH] [--cdp URL] [--headless] [--no-urls]
  23step stop
  23step finalize
  23step status
  23step note [--state-dir PATH] TEXT
  23step feedback [--state-dir PATH] [--peek] [--json]
  23step reconcile [--api URL] [--token-file PATH] [--watch] [--interval 15s] [--idle-exit 15m] [--lookback 20m] [--json]
  23step login [--dev] [--api URL] [--scopes "runs:write"] [--name NAME] [--key-file PATH] [--no-browser] [--status] [--json]
  23step hooks install|uninstall|status [--global|--repo] [--step-link] [--progress-bar] [--api URL|--dev] <agent...>
  23step doctor [--api URL] [--offline] [--json]
  23step pause [--repo|--global] [--reason TEXT]
  23step resume [--repo|--global]
  23step redact [--no-pii] [--json] [TEXT|-]
  23step update [--api URL] [--check] [--json]
  23step version [--json]

The bearer token is read from STEP23_TOKEN or from --token-file.
Do not pass the token as an argument.

STEP23_API is used when --api is omitted.

`)
}

func start(args []string) int {
	fs := flag.NewFlagSet("start", flag.ContinueOnError)
	apiURL := fs.String("api", os.Getenv("STEP23_API"), "API base URL")
	tokenFile := fs.String("token-file", "", "file containing the bearer token")
	runName := fs.String("run-name", "", "optional label stored with the run")
	hostname := fs.String("hostname", os.Getenv("STEP23_HOSTNAME"), "machine hostname stored with the run; empty detects automatically")
	prompt := fs.String("prompt", os.Getenv("STEP23_PROMPT"), "user prompt that started the run")
	sessionID := fs.String("session", os.Getenv("STEP23_SESSION"), "agent conversation id; Grok Bot uses grok-agent-<conversation id>")
	joinSession := fs.Bool("join-session", false, "attach to an open run (from current.json or --session) when one exists")
	runID := fs.String("run-id", os.Getenv("STEP23_RUN_ID"), "attach directly to an open run id")
	previous := fs.String("previous-step", os.Getenv("STEP23_PREVIOUS_STEP"), "earlier run id in this conversation")
	background := fs.Bool("background", envBool("STEP23_BACKGROUND"), "mark this run as a background task")
	backgroundKind := fs.String("background-kind", os.Getenv("STEP23_BACKGROUND_KIND"), "background task kind (command, subagent, schedule, workflow, swarm)")
	debounce := fs.Duration("debounce", 400*time.Millisecond, "typing burst window")
	settle := fs.Duration("settle", 300*time.Millisecond, "post-action frame delay; 0 disables")
	maxDuration := fs.Duration("max-duration", 0, "optional safety cap before auto-stopping; 0 disables")
	scale := fs.Float64("scale", 1, "scale sent with screen size; X11 pixels use 1")
	stateDir := fs.String("state-dir", "", "pid, status, and retry queue directory")
	cdp := fs.String("cdp", os.Getenv("STEP23_CDP_URL"), "loopback Chrome DevTools base URL; empty discovers a port")
	headless := fs.Bool("headless", envBool("STEP23_HEADLESS"), "capture Chrome via DevTools Page.captureScreenshot without X11")
	noURLs := fs.Bool("no-urls", false, "do not attach the active Chrome tab URL")
	noCDPInput := fs.Bool("no-cdp-input", false, "do not capture clicks and keys from Chrome DevTools")
	forceCapture := fs.Bool("force", false, "start capture even if paused globally or .23stepignore is present")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if !*forceCapture {
		cwd, _ := os.Getwd()
		home, _ := os.UserHomeDir()
		if sup, reason, src := hooksinstall.CheckSuppression(cwd, home); sup {
			fmt.Fprintf(os.Stderr, "23step start: capture suppressed (%s: %s); run `23step resume` or pass --force\n", reason, src)
			return 0
		}
	}
	passedFlags := map[string]bool{}
	fs.Visit(func(f *flag.Flag) {
		passedFlags[f.Name] = true
	})
	dir := *stateDir
	var err error
	if dir == "" {
		dir, err = agent.DefaultStateDir()
		if err != nil {
			fmt.Fprintf(os.Stderr, "23step: %s\n", err)
			return 1
		}
	}
	attachRunID := strings.TrimSpace(*runID)
	detachOnStop := attachRunID != ""
	if *joinSession {
		explicitAPI := ""
		if passedFlags["api"] {
			explicitAPI = *apiURL
		}
		if cur, ok := agent.ResolveCurrentRun(dir, *sessionID, explicitAPI); ok {
			if attachRunID == "" {
				attachRunID = cur.RunID
				detachOnStop = true
			}
			if strings.TrimSpace(*sessionID) == "" && cur.SessionID != "" {
				*sessionID = cur.SessionID
			}
			if !passedFlags["api"] && cur.EffectiveAPI() != "" {
				*apiURL = cur.EffectiveAPI()
			}
			if strings.TrimSpace(*prompt) == "" && cur.Prompt != "" {
				*prompt = cur.Prompt
			}
			if *tokenFile == "" && strings.TrimSpace(os.Getenv("STEP23_TOKEN")) == "" && cur.KeyFile != "" {
				*tokenFile = cur.KeyFile
			}
		}
		if strings.TrimSpace(*apiURL) == "" {
			if otelEP := agent.NormalizeAPIBase(os.Getenv("STEP23_OTEL_ENDPOINT")); otelEP != "" {
				*apiURL = otelEP
			}
		}
	}
	var token string
	if *tokenFile == "" && strings.TrimSpace(os.Getenv("STEP23_TOKEN")) == "" && (*joinSession || attachRunID != "") {
		token, err = resolveStartJoinToken(*apiURL)
	} else {
		token, err = tokenfile.Load(*tokenFile)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "23step: %s\n", err)
		return 1
	}
	if *apiURL == "" {
		fmt.Fprintln(os.Stderr, "23step: --api or STEP23_API is required")
		return 2
	}
	updCtx, updCancel := context.WithCancel(context.Background())
	defer updCancel()
	go selfupdate.RunBackgroundLoop(updCtx, "23step", *apiURL, 30*time.Minute)

	err = agent.Start(agent.Options{
		API:            *apiURL,
		Token:          token,
		RunName:        *runName,
		Hostname:       *hostname,
		Prompt:         *prompt,
		SessionID:      *sessionID,
		JoinSession:    *joinSession,
		AttachRunID:    attachRunID,
		DetachOnStop:   detachOnStop,
		PreviousStep:   *previous,
		IsBackground:   *background,
		BackgroundKind: *backgroundKind,
		StateDir:       dir,
		Debounce:       *debounce,
		Settle:         *settle,
		MaxDuration:    *maxDuration,
		Scale:          *scale,
		CDP:            *cdp,
		Headless:       *headless,
		NoURLs:         *noURLs,
		NoCDPInput:     *noCDPInput,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "23step: %s\n", err)
		return 1
	}
	return 0
}

func finalize(args []string) int {
	fs := flag.NewFlagSet("finalize", flag.ContinueOnError)
	dirFlag := fs.String("state-dir", "", "state directory")
	prompt := fs.String("prompt", "", "prompt stored on the next run")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	dir := *dirFlag
	var err error
	if dir == "" {
		dir, err = agent.DefaultStateDir()
		if err != nil {
			fmt.Fprintf(os.Stderr, "23step: %s\n", err)
			return 1
		}
	}
	idle, err := agent.RequestFinalize(dir, *prompt)
	if err != nil {
		fmt.Fprintf(os.Stderr, "23step: %s\n", err)
		return 1
	}
	if idle {
		fmt.Println("no open run")
		return 0
	}
	fmt.Println("finalized")
	return 0
}

func stop(args []string) int {
	dir, err := stateDirFlag(args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "23step: %s\n", err)
		return 1
	}
	if err := agent.Stop(dir); err != nil {
		fmt.Fprintf(os.Stderr, "23step: %s\n", err)
		return 1
	}
	return 0
}

func status(args []string) int {
	dir, err := stateDirFlag(args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "23step: %s\n", err)
		return 1
	}
	st, err := agent.ReadStatus(dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "23step is not running")
		return 1
	}
	fmt.Printf("state: %s\n", st.State)
	fmt.Printf("pid: %d\n", st.PID)
	fmt.Printf("run_id: %s\n", st.RunID)
	if st.Hostname != "" {
		fmt.Printf("hostname: %s\n", st.Hostname)
	}
	if st.StepURL != "" {
		fmt.Printf("step_url: %s\n", st.StepURL)
		if st.Visibility == "" || st.Visibility == "private" {
			fmt.Println("sign in to view")
		}
	}
	fmt.Printf("captured: %d\n", st.Captured)
	fmt.Printf("uploaded: %d\n", st.Uploaded)
	fmt.Printf("failed: %d\n", st.Failed)
	return 0
}

func note(args []string) int {
	fs := flag.NewFlagSet("note", flag.ContinueOnError)
	dirFlag := fs.String("state-dir", "", "state directory")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	text := strings.Join(fs.Args(), " ")
	if text == "" {
		fmt.Fprintln(os.Stderr, "23step: note text is required")
		return 2
	}
	dir := *dirFlag
	var err error
	if dir == "" {
		dir, err = agent.DefaultStateDir()
		if err != nil {
			fmt.Fprintf(os.Stderr, "23step: %s\n", err)
			return 1
		}
	}
	if err := agent.SendNote(dir, text); err != nil {
		fmt.Fprintf(os.Stderr, "23step: %s\n", err)
		return 1
	}
	fmt.Println("queued")
	return 0
}

func feedback(args []string) int {
	fs := flag.NewFlagSet("feedback", flag.ContinueOnError)
	dirFlag := fs.String("state-dir", "", "state directory")
	peek := fs.Bool("peek", false, "do not mark returned feedback items as seen")
	asJSON := fs.Bool("json", true, "print feedback response as JSON")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	dir := *dirFlag
	var err error
	if dir == "" {
		dir, err = agent.DefaultStateDir()
		if err != nil {
			fmt.Fprintf(os.Stderr, "23step: %s\n", err)
			return 1
		}
	}
	resp, err := agent.FetchFeedback(dir, !*peek)
	if err != nil {
		fmt.Fprintf(os.Stderr, "23step: %s\n", err)
		return 1
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		_ = enc.Encode(resp)
		return 0
	}
	for _, it := range resp.Items {
		fmt.Printf("[%s seq=%d] %s\n", it.Kind, it.Seq, it.Comment)
	}
	return 0
}

func resolveStartJoinToken(apiURL string) (string, error) {
	if k := strings.TrimSpace(os.Getenv("STEP23_OTEL_KEY")); len(k) >= 16 {
		return k, nil
	}
	home, _ := os.UserHomeDir()
	var cands []string
	if kf := strings.TrimSpace(os.Getenv("STEP23_OTEL_KEY_FILE")); kf != "" {
		cands = append(cands, kf)
	}
	if home != "" {
		if strings.Contains(strings.ToLower(apiURL), "dev.23step.com") {
			cands = append(cands,
				filepath.Join(home, ".config", "23step", "otel-key-dev"),
				filepath.Join(home, ".config", "23step-dev-key"),
			)
		}
		cands = append(cands,
			filepath.Join(home, ".config", "23step", "otel-key"),
			filepath.Join(home, ".config", "23step-otel-key"),
			filepath.Join(home, ".config", "23step", "token"),
		)
	}
	for _, p := range cands {
		if _, err := os.Stat(p); err == nil {
			if tok, err := tokenfile.Load(p); err == nil {
				return tok, nil
			}
		}
	}
	return tokenfile.Load("")
}

func resolveReconcileToken(tokenFileFlag, apiURL string) (string, error) {
	if tokenFileFlag != "" || strings.TrimSpace(os.Getenv("STEP23_TOKEN")) != "" {
		return tokenfile.Load(tokenFileFlag)
	}
	if k := strings.TrimSpace(os.Getenv("STEP23_OTEL_KEY")); len(k) >= 16 {
		return k, nil
	}
	home, _ := os.UserHomeDir()
	var cands []string
	if kf := strings.TrimSpace(os.Getenv("STEP23_OTEL_KEY_FILE")); kf != "" {
		cands = append(cands, kf)
	}
	if home != "" {
		if strings.Contains(strings.ToLower(apiURL), "dev.23step.com") {
			cands = append(cands,
				filepath.Join(home, ".config", "23step-dev-key"),
				filepath.Join(home, ".config", "23step", "otel-key-dev"),
			)
		}
		cands = append(cands,
			filepath.Join(home, ".config", "23step-otel-key"),
			filepath.Join(home, ".config", "23step", "token"),
		)
	}
	for _, p := range cands {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		val := strings.TrimSpace(string(raw))
		if len(val) >= 16 {
			return val, nil
		}
	}
	return tokenfile.Load("")
}

func reconcileCmd(args []string) int {
	fs := flag.NewFlagSet("reconcile", flag.ContinueOnError)
	defaultAPI := strings.TrimSpace(os.Getenv("STEP23_API"))
	if defaultAPI == "" {
		defaultAPI = strings.TrimSpace(os.Getenv("STEP23_OTEL_ENDPOINT"))
	}
	if defaultAPI == "" {
		defaultAPI = "https://api.23step.com"
	}
	apiURL := fs.String("api", defaultAPI, "API base URL")
	tokenFile := fs.String("token-file", "", "file containing the bearer token")
	hostname := fs.String("hostname", os.Getenv("STEP23_HOSTNAME"), "machine hostname; empty detects automatically")
	stateDir := fs.String("state-dir", "", "reconciler lock and state directory")
	watch := fs.Bool("watch", false, "run continuously in the background")
	interval := fs.Duration("interval", reconcile.DefaultInterval, "polling interval when --watch is set")
	idleExit := fs.Duration("idle-exit", 0, "optional duration after which --watch exits when idle; 0 stays running")
	lookback := fs.Duration("lookback", reconcile.DefaultLookback, "initial lookback window when no state file exists")
	asJSON := fs.Bool("json", false, "print RunOnce stats as JSON")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	token, err := resolveReconcileToken(*tokenFile, *apiURL)
	if err != nil {
		fmt.Fprintf(os.Stderr, "23step: %s\n", err)
		return 1
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	opt := reconcile.Options{
		API:      *apiURL,
		Token:    token,
		Hostname: *hostname,
		StateDir: *stateDir,
		Interval: *interval,
		IdleExit: *idleExit,
		Lookback: *lookback,
	}
	if *watch {
		if err := reconcile.RunLoop(ctx, opt); err != nil {
			fmt.Fprintf(os.Stderr, "23step: %s\n", err)
			return 1
		}
		return 0
	}
	stats, err := reconcile.RunOnce(ctx, opt)
	if err != nil {
		fmt.Fprintf(os.Stderr, "23step: %s\n", err)
		return 1
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		_ = enc.Encode(stats)
		return 0
	}
	if stats.SkippedLocked {
		fmt.Println("skipped: another reconciler is already active")
		return 0
	}
	fmt.Printf("inspected=%d sent=%d sessions_updated=%d runs_created=%d runs_updated=%d runs_finalized=%d steps_inserted=%d steps_enriched=%d\n",
		stats.SessionsInspected, stats.SessionsSent, stats.SessionsUpdated,
		stats.RunsCreated, stats.RunsUpdated, stats.RunsFinalized,
		stats.StepsInserted, stats.StepsEnriched)
	return 0
}

// backgroundUpdateAPI is the API the running daemon was started with.
// An empty return leaves ResolveAPIBase free to use STEP23_UPDATE_URL and
// STEP23_API. Passing DefaultAPI here would hide those and force prod.
func backgroundUpdateAPI(args []string) string {
	return recordedDaemonAPI(args)
}

// updateArgs pins `23step update` to the running daemon's API unless --api
// was passed explicitly.
func updateArgs(args []string) []string {
	if flagValue(args, "api") != "" {
		return args
	}
	if api := recordedDaemonAPI(args); api != "" {
		return append([]string{"--api", api}, args...)
	}
	return args
}

func recordedDaemonAPI(args []string) string {
	dir := flagValue(args, "state-dir")
	if dir == "" {
		var err error
		dir, err = agent.DefaultStateDir()
		if err != nil {
			return ""
		}
	}
	st, err := agent.ReadStatus(dir)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(st.API)
}

func flagValue(args []string, name string) string {
	longFlag := "--" + name
	shortFlag := "-" + name
	longPrefix := longFlag + "="
	shortPrefix := shortFlag + "="
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			break
		}
		if (a == longFlag || a == shortFlag) && i+1 < len(args) {
			return args[i+1]
		}
		if strings.HasPrefix(a, longPrefix) {
			return strings.TrimPrefix(a, longPrefix)
		}
		if strings.HasPrefix(a, shortPrefix) {
			return strings.TrimPrefix(a, shortPrefix)
		}
	}
	return ""
}

func stateDirFlag(args []string) (string, error) {
	fs := flag.NewFlagSet("cmd", flag.ContinueOnError)
	dir := fs.String("state-dir", "", "state directory")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return "", err
	}
	if *dir != "" {
		return *dir, nil
	}
	return agent.DefaultStateDir()
}

func envBool(name string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(name))) {
	case "1", "true", "yes":
		return true
	default:
		return false
	}
}

type nopWriter struct{}

func (nopWriter) Write(p []byte) (int, error) { return len(p), nil }
