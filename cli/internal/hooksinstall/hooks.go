package hooksinstall

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

//go:embed embedded/step23_otel.py
var Step23OtelPy []byte

//go:embed all:embedded/step23
var Step23PkgFS embed.FS

//go:embed embedded/cursor_step23_otel.py
var CursorStep23OtelPy []byte

//go:embed embedded/23step-grokbot-turn
var GrokbotTurnScript []byte

const (
	hookMark   = "step23_otel.py"
	repoHook   = ".agents/hooks/step23_otel.py"
	globalHook = `"$HOME/.agents/hooks/step23_otel.py"`
)

// AllAgents lists all supported coding-agent targets in canonical order.
var AllAgents = []string{"antigravity", "claude", "codex", "copilot", "cursor", "gemini", "cline"}

// NormalizeAgents expands aliases and "all" into a deduplicated canonical list.
func NormalizeAgents(raw []string) (agents []string, explicitCline bool, err error) {
	seen := map[string]bool{}
	add := func(a string) {
		if !seen[a] {
			seen[a] = true
			agents = append(agents, a)
		}
	}
	for _, item := range raw {
		tok := strings.ToLower(strings.TrimSpace(item))
		switch tok {
		case "all":
			for _, a := range AllAgents {
				add(a)
			}
		case "antigravity", "claude", "codex", "copilot", "cursor", "gemini":
			add(tok)
		case "claude-code":
			add("claude")
		case "github-copilot", "copilot-cli":
			add("copilot")
		case "gemini-cli":
			add("gemini")
		case "cline", "openrouter":
			add("cline")
			explicitCline = true
		case "openrouter-sdk", "sdk":
			add("openrouter-sdk")
		case "grokbot":
			add("grokbot")
		default:
			return nil, false, fmt.Errorf("unknown agent %q (expected: antigravity, claude, codex, copilot, cursor, gemini, cline, openrouter-sdk, grokbot, all)", item)
		}
	}
	if len(agents) == 0 {
		return nil, false, errors.New("at least one agent is required (e.g. claude, cursor, codex, copilot, antigravity, gemini, cline, all)")
	}
	return agents, explicitCline, nil
}

// InstallOptions controls Install.
type InstallOptions struct {
	Agents        []string
	ExplicitCline bool
	Global        bool
	RootDir       string // target repo root (when !Global) or HOME dir (when Global)
	HomeDir       string // user's HOME for ~/.config/23step/preferences.json & grokbot
	APIEndpoint     string // optional custom API URL (e.g. https://dev.23step.com)
	StepLinkMode    string // "", "on", "off"
	ProgressMode    string // "", "on", "off"
	AskIn23stepMode string // "", "on", "off"
	CommitReadyMode string // "", "on", "off"
	CodexHome       string // optional CODEX_HOME override
	ClineHooksDir string // optional CLINE_HOOKS_DIR override
}

// InstallResult describes every file written or updated by Install.
type InstallResult struct {
	Scope        string   `json:"scope"`
	RootDir      string   `json:"root_dir"`
	Agents       []string `json:"agents"`
	WrittenFiles []string `json:"written_files"`
	UpdatedFiles []string `json:"updated_files"`
	SkippedFiles []string `json:"skipped_files,omitempty"`
}

// ResolveTargetRoot resolves the repository root (via git or cwd) or HOME directory.
func ResolveTargetRoot(global bool, explicitDir string) (string, error) {
	if s := strings.TrimSpace(explicitDir); s != "" {
		return filepath.Abs(s)
	}
	if global {
		h, err := os.UserHomeDir()
		if err != nil || h == "" {
			return "", errors.New("could not determine HOME directory")
		}
		return h, nil
	}
	cmd := exec.Command("git", "rev-parse", "--show-toplevel")
	if out, err := cmd.Output(); err == nil {
		if top := strings.TrimSpace(string(out)); top != "" {
			return top, nil
		}
	}
	return os.Getwd()
}

// Install writes the embedded signed hook scripts and merges 23step hook entries
// into each requested coding agent's config without network downloads or shell piping.
func Install(opts InstallOptions) (*InstallResult, error) {
	agents, expCline, err := NormalizeAgents(opts.Agents)
	if err != nil {
		return nil, err
	}
	explicitCline := opts.ExplicitCline || expCline
	root, err := ResolveTargetRoot(opts.Global, opts.RootDir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, err
	}
	home := opts.HomeDir
	if home == "" {
		if opts.Global {
			home = root
		} else {
			home, _ = os.UserHomeDir()
		}
	}

	res := &InstallResult{
		Scope:   "repo",
		RootDir: root,
		Agents:  agents,
	}
	if opts.Global {
		res.Scope = "global"
	}

	needsOtelPy := false
	needsCursorPy := false
	for _, a := range agents {
		if a == "cursor" {
			needsCursorPy = true
		}
		if a != "grokbot" {
			needsOtelPy = true
		}
	}

	if needsOtelPy {
		written, err := writeStep23Package(filepath.Join(root, ".agents", "hooks"), 0o755)
		if err != nil {
			return nil, err
		}
		res.WrittenFiles = append(res.WrittenFiles, written...)
	}
	if needsCursorPy {
		dest := filepath.Join(root, ".cursor", "hooks", "step23_otel.py")
		if err := writeFileAtomic(dest, CursorStep23OtelPy, 0o755); err != nil {
			return nil, fmt.Errorf("write %s: %w", dest, err)
		}
		res.WrittenFiles = append(res.WrittenFiles, dest)
	}

	extraArgs := buildHookExtraArgs(opts.APIEndpoint, opts.StepLinkMode, opts.ProgressMode, opts.AskIn23stepMode, opts.CommitReadyMode)

	for _, a := range agents {
		switch a {
		case "antigravity":
			p := filepath.Join(root, ".agents", "hooks.json")
			cmd := "python3 ./hooks/step23_otel.py" + extraArgs
			if opts.Global {
				p = filepath.Join(root, ".gemini", "config", "hooks.json")
				cmd = "python3 " + globalHook + extraArgs
			}
			if err := mergeAntigravity(p, cmd); err != nil {
				return nil, err
			}
			res.UpdatedFiles = append(res.UpdatedFiles, p)

		case "gemini":
			p := filepath.Join(root, ".gemini", "settings.json")
			cmd := "python3 " + repoHook + extraArgs
			if opts.Global {
				cmd = "python3 " + globalHook + extraArgs
			}
			if err := mergeGemini(p, cmd); err != nil {
				return nil, err
			}
			res.UpdatedFiles = append(res.UpdatedFiles, p)

		case "claude":
			p := filepath.Join(root, ".claude", "settings.json")
			cmd := `python3 "$CLAUDE_PROJECT_DIR/.agents/hooks/step23_otel.py" --claude` + extraArgs
			if opts.Global {
				cmd = "python3 " + globalHook + " --claude" + extraArgs
			}
			if err := mergeClaudeOrCodex(p, cmd); err != nil {
				return nil, err
			}
			res.UpdatedFiles = append(res.UpdatedFiles, p)

		case "codex":
			p := filepath.Join(root, ".codex", "hooks.json")
			if opts.Global && strings.TrimSpace(opts.CodexHome) != "" {
				p = filepath.Join(expandTilde(opts.CodexHome, home), "hooks.json")
			}
			cmd := `python3 "$(git rev-parse --show-toplevel)/.agents/hooks/step23_otel.py" --codex` + extraArgs
			if opts.Global {
				cmd = "python3 " + globalHook + " --codex" + extraArgs
			}
			if err := mergeClaudeOrCodex(p, cmd); err != nil {
				return nil, err
			}
			res.UpdatedFiles = append(res.UpdatedFiles, p)

		case "copilot":
			p := filepath.Join(root, ".github", "hooks", "23step.json")
			cmd := `python3 "$(git rev-parse --show-toplevel)/.agents/hooks/step23_otel.py" --copilot` + extraArgs
			if opts.Global {
				p = filepath.Join(root, ".copilot", "hooks", "23step.json")
				cmd = "python3 " + globalHook + " --copilot" + extraArgs
			}
			if err := mergeCopilot(p, cmd); err != nil {
				return nil, err
			}
			res.UpdatedFiles = append(res.UpdatedFiles, p)

		case "cursor":
			p := filepath.Join(root, ".cursor", "hooks.json")
			cmd := "python3 .cursor/hooks/step23_otel.py" + extraArgs
			if opts.Global {
				cmd = `python3 "$HOME/.cursor/hooks/step23_otel.py"` + extraArgs
			}
			if err := mergeCursor(p, cmd); err != nil {
				return nil, err
			}
			res.UpdatedFiles = append(res.UpdatedFiles, p)

		case "cline":
			written, skipped, err := installCline(root, home, opts.Global, explicitCline, opts.ClineHooksDir, extraArgs)
			if err != nil {
				return nil, err
			}
			res.WrittenFiles = append(res.WrittenFiles, written...)
			res.SkippedFiles = append(res.SkippedFiles, skipped...)

		case "grokbot":
			written, err := installGrokbot(home, opts.APIEndpoint)
			if err != nil {
				return nil, err
			}
			res.WrittenFiles = append(res.WrittenFiles, written...)
		}
	}

	if opts.Global && home != "" && (opts.ProgressMode == "on" || opts.ProgressMode == "off" || opts.StepLinkMode == "on" || opts.StepLinkMode == "off" || opts.AskIn23stepMode == "on" || opts.AskIn23stepMode == "off" || opts.CommitReadyMode == "on" || opts.CommitReadyMode == "off" || strings.TrimSpace(opts.APIEndpoint) != "") {
		prefsPath := filepath.Join(home, ".config", "23step", "preferences.json")
		if err := updatePreferences(prefsPath, opts.StepLinkMode, opts.ProgressMode, opts.AskIn23stepMode, opts.CommitReadyMode, opts.APIEndpoint); err != nil {
			return nil, err
		}
		res.UpdatedFiles = append(res.UpdatedFiles, prefsPath)
	}

	return res, nil
}

// Uninstall removes only 23step-managed hook entries while keeping all user hooks intact.
func Uninstall(opts InstallOptions) (*InstallResult, error) {
	agents, expCline, err := NormalizeAgents(opts.Agents)
	if err != nil {
		return nil, err
	}
	explicitCline := opts.ExplicitCline || expCline
	root, err := ResolveTargetRoot(opts.Global, opts.RootDir)
	if err != nil {
		return nil, err
	}
	home := opts.HomeDir
	if home == "" {
		if opts.Global {
			home = root
		} else {
			home, _ = os.UserHomeDir()
		}
	}

	res := &InstallResult{
		Scope:   "repo",
		RootDir: root,
		Agents:  agents,
	}
	if opts.Global {
		res.Scope = "global"
	}

	for _, a := range agents {
		switch a {
		case "antigravity":
			p := filepath.Join(root, ".agents", "hooks.json")
			if opts.Global {
				p = filepath.Join(root, ".gemini", "config", "hooks.json")
			}
			if changed, err := removeJSONHooks(p, "step23-otel"); err != nil {
				return nil, err
			} else if changed {
				res.UpdatedFiles = append(res.UpdatedFiles, p)
			}
		case "gemini":
			p := filepath.Join(root, ".gemini", "settings.json")
			if changed, err := removeJSONHooks(p, "hooks"); err != nil {
				return nil, err
			} else if changed {
				res.UpdatedFiles = append(res.UpdatedFiles, p)
			}
		case "claude":
			p := filepath.Join(root, ".claude", "settings.json")
			if changed, err := removeJSONHooks(p, "hooks"); err != nil {
				return nil, err
			} else if changed {
				res.UpdatedFiles = append(res.UpdatedFiles, p)
			}
		case "codex":
			p := filepath.Join(root, ".codex", "hooks.json")
			if opts.Global && strings.TrimSpace(opts.CodexHome) != "" {
				p = filepath.Join(expandTilde(opts.CodexHome, home), "hooks.json")
			}
			if changed, err := removeJSONHooks(p, "hooks"); err != nil {
				return nil, err
			} else if changed {
				res.UpdatedFiles = append(res.UpdatedFiles, p)
			}
		case "copilot":
			p := filepath.Join(root, ".github", "hooks", "23step.json")
			if opts.Global {
				p = filepath.Join(root, ".copilot", "hooks", "23step.json")
			}
			if changed, err := removeJSONHooks(p, "hooks"); err != nil {
				return nil, err
			} else if changed {
				res.UpdatedFiles = append(res.UpdatedFiles, p)
			}
		case "cursor":
			p := filepath.Join(root, ".cursor", "hooks.json")
			if changed, err := removeJSONHooks(p, "hooks"); err != nil {
				return nil, err
			} else if changed {
				res.UpdatedFiles = append(res.UpdatedFiles, p)
			}
		case "cline":
			for _, folder := range clineFolders(root, home, opts.Global, explicitCline, opts.ClineHooksDir) {
				for _, ev := range []string{"TaskStart", "UserPromptSubmit", "PreToolUse", "PostToolUse", "TaskComplete"} {
					p := filepath.Join(folder, ev)
					raw, err := os.ReadFile(p)
					if err == nil && strings.Contains(string(raw), hookMark) {
						if err := os.Remove(p); err == nil {
							res.UpdatedFiles = append(res.UpdatedFiles, p)
						}
					}
				}
			}
		}
	}
	return res, nil
}

// AgentHookStatus describes whether one agent has 23step hooks configured.
type AgentHookStatus struct {
	Agent      string `json:"agent"`
	Configured bool   `json:"configured"`
	ConfigPath string `json:"config_path"`
}

// StatusReport summarizes configured hooks and capture pause/ignore state.
type StatusReport struct {
	Scope      string            `json:"scope"`
	RootDir    string            `json:"root_dir"`
	Suppressed bool              `json:"suppressed"`
	Reason     string            `json:"suppression_reason,omitempty"`
	SourcePath string            `json:"suppression_path,omitempty"`
	Agents     []AgentHookStatus `json:"agents"`
}

// Status inspects installed hooks for root (global or repo) and suppression state.
func Status(root, cwd, home string, global bool, codexHome, clineHooksDir string) StatusReport {
	scope := "repo"
	if global {
		scope = "global"
	}
	suppressed, reason, src := CheckSuppression(cwd, home)
	rep := StatusReport{
		Scope:      scope,
		RootDir:    root,
		Suppressed: suppressed,
		Reason:     reason,
		SourcePath: src,
	}
	checkFileContains := func(p string) bool {
		b, err := os.ReadFile(p)
		return err == nil && strings.Contains(string(b), hookMark)
	}
	for _, a := range AllAgents {
		st := AgentHookStatus{Agent: a}
		switch a {
		case "antigravity":
			st.ConfigPath = filepath.Join(root, ".agents", "hooks.json")
			if global {
				st.ConfigPath = filepath.Join(root, ".gemini", "config", "hooks.json")
			}
			st.Configured = checkFileContains(st.ConfigPath)
		case "claude":
			st.ConfigPath = filepath.Join(root, ".claude", "settings.json")
			st.Configured = checkFileContains(st.ConfigPath)
		case "codex":
			st.ConfigPath = filepath.Join(root, ".codex", "hooks.json")
			if global && strings.TrimSpace(codexHome) != "" {
				st.ConfigPath = filepath.Join(expandTilde(codexHome, home), "hooks.json")
			}
			st.Configured = checkFileContains(st.ConfigPath)
		case "copilot":
			st.ConfigPath = filepath.Join(root, ".github", "hooks", "23step.json")
			if global {
				st.ConfigPath = filepath.Join(root, ".copilot", "hooks", "23step.json")
			}
			st.Configured = checkFileContains(st.ConfigPath)
		case "cursor":
			st.ConfigPath = filepath.Join(root, ".cursor", "hooks.json")
			st.Configured = checkFileContains(st.ConfigPath)
		case "gemini":
			st.ConfigPath = filepath.Join(root, ".gemini", "settings.json")
			st.Configured = checkFileContains(st.ConfigPath)
		case "cline":
			folders := clineFolders(root, home, global, true, clineHooksDir)
			if len(folders) > 0 {
				st.ConfigPath = filepath.Join(folders[0], "PreToolUse")
			}
			for _, f := range folders {
				if checkFileContains(filepath.Join(f, "PreToolUse")) {
					st.Configured = true
					st.ConfigPath = filepath.Join(f, "PreToolUse")
					break
				}
			}
		}
		rep.Agents = append(rep.Agents, st)
	}
	return rep
}

// PauseState is written to ~/.config/23step/paused or .23stepignore.
type PauseState struct {
	PausedAt string `json:"paused_at"`
	Reason   string `json:"reason,omitempty"`
}

// GlobalPausePath returns ~/.config/23step/paused.
func GlobalPausePath(home string) string {
	return filepath.Join(home, ".config", "23step", "paused")
}

// Pause creates either ~/.config/23step/paused (global=true) or <root>/.23stepignore (global=false).
func Pause(global bool, root, home, reason string) (string, error) {
	if global {
		if home == "" {
			return "", errors.New("HOME directory unavailable")
		}
		p := GlobalPausePath(home)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return "", err
		}
		st := PauseState{PausedAt: time.Now().UTC().Format(time.RFC3339), Reason: strings.TrimSpace(reason)}
		b, err := json.MarshalIndent(st, "", "  ")
		if err != nil {
			return "", err
		}
		if err := writeFileAtomic(p, append(b, '\n'), 0o600); err != nil {
			return "", err
		}
		return p, nil
	}
	p := filepath.Join(root, ".23stepignore")
	body := "# 23step capture disabled for this repository/directory.\n# Remove this file or run `23step resume --repo` to re-enable.\n"
	if r := strings.TrimSpace(reason); r != "" {
		body += "# Reason: " + strings.ReplaceAll(r, "\n", " ") + "\n"
	}
	if err := writeFileAtomic(p, []byte(body), 0o644); err != nil {
		return "", err
	}
	return p, nil
}

// Resume removes ~/.config/23step/paused (global=true) or <root>/.23stepignore (global=false).
func Resume(global bool, root, home string) (string, bool, error) {
	p := filepath.Join(root, ".23stepignore")
	if global {
		if home == "" {
			return "", false, errors.New("HOME directory unavailable")
		}
		p = GlobalPausePath(home)
	}
	if err := os.Remove(p); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return p, false, nil
		}
		return p, false, err
	}
	return p, true, nil
}

// CheckSuppression checks STEP23_PAUSED, ~/.config/23step/paused, ancestor
// .23stepignore files, and ~/.config/23step/ignore rules.
func CheckSuppression(cwd, home string) (suppressed bool, reason string, sourcePath string) {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("STEP23_PAUSED"))) {
	case "1", "true", "yes", "on":
		return true, "STEP23_PAUSED environment variable is set", "env:STEP23_PAUSED"
	}
	if home != "" {
		gp := GlobalPausePath(home)
		if raw, err := os.ReadFile(gp); err == nil {
			var st PauseState
			_ = json.Unmarshal(raw, &st)
			if st.Reason != "" {
				return true, "paused globally: " + st.Reason, gp
			}
			return true, "paused globally", gp
		}
	}
	var ignoreRules []string
	if home != "" {
		ignFile := filepath.Join(home, ".config", "23step", "ignore")
		if raw, err := os.ReadFile(ignFile); err == nil {
			for _, ln := range strings.Split(string(raw), "\n") {
				ln = strings.TrimSpace(ln)
				if ln == "" || strings.HasPrefix(ln, "#") {
					continue
				}
				p := expandTilde(ln, home)
				if realP, err := filepath.EvalSymlinks(p); err == nil {
					p = realP
				}
				ignoreRules = append(ignoreRules, filepath.Clean(p))
			}
		}
	}
	if cwd == "" {
		return false, "", ""
	}
	homeReal := home
	if home != "" {
		if r, err := filepath.EvalSymlinks(home); err == nil {
			homeReal = r
		}
		homeReal = filepath.Clean(homeReal)
	}
	cur := cwd
	if r, err := filepath.EvalSymlinks(cwd); err == nil {
		cur = r
	}
	cur = filepath.Clean(cur)
	for i := 0; i < 32; i++ {
		ign := filepath.Join(cur, ".23stepignore")
		if _, err := os.Stat(ign); err == nil {
			return true, ".23stepignore present", ign
		}
		for _, rule := range ignoreRules {
			if cur == rule || strings.HasPrefix(cur, rule+string(os.PathSeparator)) {
				return true, "matched ~/.config/23step/ignore", filepath.Join(home, ".config", "23step", "ignore")
			}
		}
		if homeReal != "" && cur == homeReal {
			break
		}
		parent := filepath.Dir(cur)
		if parent == "" || parent == cur {
			break
		}
		cur = parent
	}
	return false, "", ""
}

func buildHookExtraArgs(apiEndpoint, stepLinkMode, progressMode, askMode, commitReadyMode string) string {
	var b strings.Builder
	ep := strings.TrimRight(strings.TrimSpace(apiEndpoint), "/")
	if ep == "https://dev.23step.com" {
		b.WriteString(" --dev")
	} else if ep != "" {
		b.WriteString(" --api ")
		b.WriteString(shellQuote(ep))
	}
	switch stepLinkMode {
	case "on":
		b.WriteString(" --step-link")
	case "off":
		b.WriteString(" --no-step-link")
	}
	switch progressMode {
	case "on":
		b.WriteString(" --progress-bar")
	case "off":
		b.WriteString(" --no-progress-bar")
	}
	switch askMode {
	case "on":
		b.WriteString(" --ask-in-23step")
	case "off":
		b.WriteString(" --no-ask-in-23step")
	}
	switch commitReadyMode {
	case "on":
		b.WriteString(" --commit-ready")
	case "off":
		b.WriteString(" --no-commit-ready")
	}
	return b.String()
}

func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	safe := true
	for _, r := range s {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || strings.ContainsRune(":/._-@", r)) {
			safe = false
			break
		}
	}
	if safe {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func expandTilde(p, home string) string {
	if p == "~" && home != "" {
		return home
	}
	if strings.HasPrefix(p, "~/") && home != "" {
		return filepath.Join(home, p[2:])
	}
	return p
}

func writeFileAtomic(dest string, data []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.tmp.%d", dest, os.Getpid())
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return err
	}
	if err := os.Chmod(tmp, mode); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dest)
}

// writeStep23Package writes step23_otel.py alongside the embedded modular step23/
// Python package in hooksDir and removes stale files from older hook versions.
func writeStep23Package(hooksDir string, entryMode os.FileMode) ([]string, error) {
	entryPath := filepath.Join(hooksDir, "step23_otel.py")
	if err := writeFileAtomic(entryPath, Step23OtelPy, entryMode); err != nil {
		return nil, fmt.Errorf("write %s: %w", entryPath, err)
	}

	pkgDir := filepath.Join(hooksDir, "step23")
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		return nil, fmt.Errorf("mkdir %s: %w", pkgDir, err)
	}

	expected := map[string]struct{}{}
	const embedPrefix = "embedded/step23"
	err := fs.WalkDir(Step23PkgFS, embedPrefix, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		rel := strings.TrimPrefix(p, embedPrefix+"/")
		if rel == "" || rel == p {
			return nil
		}
		data, err := Step23PkgFS.ReadFile(p)
		if err != nil {
			return err
		}
		dest := filepath.Join(pkgDir, filepath.FromSlash(rel))
		if err := writeFileAtomic(dest, data, 0o644); err != nil {
			return fmt.Errorf("write %s: %w", dest, err)
		}
		expected[filepath.Clean(dest)] = struct{}{}
		return nil
	})
	if err != nil {
		return nil, err
	}

	// Prune stale files and empty directories left behind by previous versions.
	var dirs []string
	_ = filepath.WalkDir(pkgDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			if filepath.Clean(p) != filepath.Clean(pkgDir) {
				dirs = append(dirs, p)
			}
			return nil
		}
		if _, ok := expected[filepath.Clean(p)]; !ok {
			_ = os.Remove(p)
		}
		return nil
	})
	sort.Slice(dirs, func(i, j int) bool { return len(dirs[i]) > len(dirs[j]) })
	for _, d := range dirs {
		_ = os.Remove(d) // succeeds only for empty directories
	}

	return []string{entryPath, pkgDir}, nil
}

func step23PackageNeedsRefresh(hooksDir string) bool {
	entryPath := filepath.Join(hooksDir, "step23_otel.py")
	curEntry, err := os.ReadFile(entryPath)
	if err != nil || !bytes.Equal(curEntry, Step23OtelPy) {
		return true
	}
	pkgDir := filepath.Join(hooksDir, "step23")
	const embedPrefix = "embedded/step23"
	needs := false
	_ = fs.WalkDir(Step23PkgFS, embedPrefix, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || needs || d.IsDir() {
			return nil
		}
		rel := strings.TrimPrefix(p, embedPrefix+"/")
		if rel == "" || rel == p {
			return nil
		}
		want, err := Step23PkgFS.ReadFile(p)
		if err != nil {
			return nil
		}
		got, err := os.ReadFile(filepath.Join(pkgDir, filepath.FromSlash(rel)))
		if err != nil || !bytes.Equal(got, want) {
			needs = true
		}
		return nil
	})
	return needs
}

// RefreshInstalledGlobalScripts updates already-installed global 23step hook
// scripts (~/.agents/hooks/step23_otel.py + step23/* and ~/.cursor/hooks/step23_otel.py)
// in place without modifying any agent JSON configuration or user preferences.
// If global hook scripts are not installed, it is a no-op.
func RefreshInstalledGlobalScripts(home string) ([]string, error) {
	home = strings.TrimSpace(home)
	if home == "" {
		h, err := os.UserHomeDir()
		if err != nil || h == "" {
			return nil, nil
		}
		home = h
	}
	var updated []string
	agentsHooksDir := filepath.Join(home, ".agents", "hooks")
	if fi, err := os.Stat(filepath.Join(agentsHooksDir, "step23_otel.py")); err == nil && !fi.IsDir() {
		if step23PackageNeedsRefresh(agentsHooksDir) {
			written, err := writeStep23Package(agentsHooksDir, 0o755)
			if err != nil {
				return updated, err
			}
			updated = append(updated, written...)
		}
	}
	cursorHookPath := filepath.Join(home, ".cursor", "hooks", "step23_otel.py")
	if fi, err := os.Stat(cursorHookPath); err == nil && !fi.IsDir() {
		cur, err := os.ReadFile(cursorHookPath)
		if err != nil || !bytes.Equal(cur, CursorStep23OtelPy) {
			if err := writeFileAtomic(cursorHookPath, CursorStep23OtelPy, 0o755); err != nil {
				return updated, fmt.Errorf("write %s: %w", cursorHookPath, err)
			}
			updated = append(updated, cursorHookPath)
		}
	}
	return updated, nil
}

func loadJSONMap(path string) (map[string]any, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]any{}, nil
		}
		return nil, err
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return map[string]any{}, nil
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("%s is not valid JSON: %w", path, err)
	}
	if doc == nil {
		doc = map[string]any{}
	}
	return doc, nil
}

func saveJSONMap(path string, doc map[string]any, mode os.FileMode) error {
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(path, append(b, '\n'), mode)
}

func isOurs(entry any) bool {
	b, err := json.Marshal(entry)
	return err == nil && strings.Contains(string(b), hookMark)
}

func mergeEventTable(table map[string]any, events map[string]any) {
	keys := make([]string, 0, len(events))
	for k := range events {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, ev := range keys {
		var kept []any
		if cur, ok := table[ev].([]any); ok {
			for _, item := range cur {
				if !isOurs(item) {
					kept = append(kept, item)
				}
			}
		}
		kept = append(kept, events[ev])
		table[ev] = kept
	}
}

func removeJSONHooks(path, topKey string) (bool, error) {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	doc, err := loadJSONMap(path)
	if err != nil {
		return false, err
	}
	table, ok := doc[topKey].(map[string]any)
	if !ok {
		return false, nil
	}
	changed := false
	for ev, val := range table {
		arr, ok := val.([]any)
		if !ok {
			continue
		}
		var kept []any
		for _, item := range arr {
			if isOurs(item) {
				changed = true
				continue
			}
			kept = append(kept, item)
		}
		if len(kept) == 0 {
			delete(table, ev)
		} else {
			table[ev] = kept
		}
	}
	if !changed {
		return false, nil
	}
	if len(table) == 0 {
		delete(doc, topKey)
	} else {
		doc[topKey] = table
	}
	return true, saveJSONMap(path, doc, 0o644)
}

func flatEntry(cmd string, matcher bool) map[string]any {
	e := map[string]any{"type": "command", "command": cmd}
	if matcher {
		return map[string]any{"matcher": "*", "hooks": []any{e}}
	}
	return e
}

func nestedEntry(cmd string, matcher bool, name string) map[string]any {
	h := map[string]any{"type": "command", "command": cmd}
	if name != "" {
		h["name"] = name
	}
	e := map[string]any{"hooks": []any{h}}
	if matcher {
		e["matcher"] = "*"
	}
	return e
}

func mergeAntigravity(path, cmd string) error {
	doc, err := loadJSONMap(path)
	if err != nil {
		return err
	}
	block, _ := doc["step23-otel"].(map[string]any)
	if block == nil {
		block = map[string]any{}
	}
	mergeEventTable(block, map[string]any{
		"SessionStart":   flatEntry(cmd, false),
		"PreInvocation":  flatEntry(cmd, false),
		"PostInvocation": flatEntry(cmd, false),
		"PreToolUse":     flatEntry(cmd, true),
		"PostToolUse":    flatEntry(cmd, true),
		"Stop":           flatEntry(cmd, false),
	})
	doc["step23-otel"] = block
	return saveJSONMap(path, doc, 0o644)
}

func mergeGemini(path, cmd string) error {
	doc, err := loadJSONMap(path)
	if err != nil {
		return err
	}
	hooks, _ := doc["hooks"].(map[string]any)
	if hooks == nil {
		hooks = map[string]any{}
	}
	mergeEventTable(hooks, map[string]any{
		"SessionStart": nestedEntry(cmd, false, "step23-otel"),
		"SessionEnd":   nestedEntry(cmd, false, "step23-otel"),
		"BeforeAgent":  nestedEntry(cmd, true, "step23-otel"),
		"AfterAgent":   nestedEntry(cmd, true, "step23-otel"),
		"BeforeModel":  nestedEntry(cmd, true, "step23-otel"),
		"AfterModel":   nestedEntry(cmd, true, "step23-otel"),
		"BeforeTool":   nestedEntry(cmd, true, "step23-otel"),
		"AfterTool":    nestedEntry(cmd, true, "step23-otel"),
		"Notification": nestedEntry(cmd, true, "step23-otel"),
	})
	doc["hooks"] = hooks
	return saveJSONMap(path, doc, 0o644)
}

func mergeClaudeOrCodex(path, cmd string) error {
	doc, err := loadJSONMap(path)
	if err != nil {
		return err
	}
	hooks, _ := doc["hooks"].(map[string]any)
	if hooks == nil {
		hooks = map[string]any{}
	}
	mergeEventTable(hooks, map[string]any{
		"SessionStart":     nestedEntry(cmd, false, ""),
		"UserPromptSubmit": nestedEntry(cmd, false, ""),
		"PreToolUse":       nestedEntry(cmd, true, ""),
		"PostToolUse":      nestedEntry(cmd, true, ""),
		"Stop":             nestedEntry(cmd, false, ""),
	})
	doc["hooks"] = hooks
	return saveJSONMap(path, doc, 0o644)
}

func mergeCursor(path, cmd string) error {
	doc, err := loadJSONMap(path)
	if err != nil {
		return err
	}
	if _, ok := doc["version"]; !ok {
		doc["version"] = 1
	}
	hooks, _ := doc["hooks"].(map[string]any)
	if hooks == nil {
		hooks = map[string]any{}
	}
	events := []string{
		"sessionStart", "sessionEnd", "subagentStart", "subagentStop",
		"preToolUse", "postToolUse", "postToolUseFailure",
		"beforeShellExecution", "afterShellExecution",
		"beforeMCPExecution", "afterMCPExecution",
		"beforeReadFile", "afterFileEdit", "beforeSubmitPrompt",
		"afterAgentResponse", "afterAgentThought", "stop", "preCompact",
	}
	evMap := make(map[string]any, len(events))
	for _, ev := range events {
		evMap[ev] = map[string]any{"command": cmd}
	}
	mergeEventTable(hooks, evMap)
	doc["hooks"] = hooks
	return saveJSONMap(path, doc, 0o644)
}

func mergeCopilot(path, baseCmd string) error {
	doc, err := loadJSONMap(path)
	if err != nil {
		return err
	}
	if _, ok := doc["version"]; !ok {
		doc["version"] = 1
	}
	hooks, _ := doc["hooks"].(map[string]any)
	if hooks == nil {
		hooks = map[string]any{}
	}
	events := []string{
		"sessionStart",
		"sessionEnd",
		"userPromptSubmitted",
		"preToolUse",
		"postToolUse",
		"agentStop",
		"subagentStart",
		"subagentStop",
		"errorOccurred",
	}
	evMap := make(map[string]any, len(events))
	for _, ev := range events {
		evMap[ev] = map[string]any{
			"type":       "command",
			"bash":       baseCmd + " --event " + ev,
			"timeoutSec": 15,
		}
	}
	mergeEventTable(hooks, evMap)
	doc["hooks"] = hooks
	return saveJSONMap(path, doc, 0o644)
}

func clineFolders(root, home string, global, explicitCline bool, customDir string) []string {
	if global {
		if s := strings.TrimSpace(customDir); s != "" {
			return []string{expandTilde(s, home)}
		}
		folders := []string{filepath.Join(root, ".cline", "hooks")}
		if explicitCline {
			if st, err := os.Stat(filepath.Join(root, "Documents")); err == nil && st.IsDir() {
				folders = append(folders, filepath.Join(root, "Documents", "Cline", "Hooks"))
			}
		}
		return folders
	}
	return []string{filepath.Join(root, ".clinerules", "hooks")}
}

func installCline(root, home string, global, explicitCline bool, customDir, extraArgs string) (written, skipped []string, err error) {
	folders := clineFolders(root, home, global, explicitCline, customDir)
	for _, folder := range folders {
		if err := os.MkdirAll(folder, 0o755); err != nil {
			return nil, nil, err
		}
		for _, ev := range []string{"TaskStart", "UserPromptSubmit", "PreToolUse", "PostToolUse", "TaskComplete"} {
			p := filepath.Join(folder, ev)
			if raw, rerr := os.ReadFile(p); rerr == nil && !strings.Contains(string(raw), hookMark) {
				skipped = append(skipped, p)
				continue
			}
			var body string
			if global {
				body = fmt.Sprintf("#!/bin/sh\n# 23step: forward this global Cline hook to ~/.agents/hooks/step23_otel.py\nexec python3 %s --openrouter --cline%s %s\n", globalHook, extraArgs, ev)
			} else {
				body = fmt.Sprintf("#!/bin/sh\n# 23step: forward this Cline hook to .agents/hooks/step23_otel.py\nroot=$(CDPATH= cd -- \"$(dirname -- \"$0\")/../..\" && pwd)\nexec python3 \"$root/%s\" --openrouter --cline%s %s\n", repoHook, extraArgs, ev)
			}
			if err := writeFileAtomic(p, []byte(body), 0o755); err != nil {
				return nil, nil, err
			}
			written = append(written, p)
		}
	}
	return written, skipped, nil
}

func installGrokbot(home, apiEndpoint string) ([]string, error) {
	if home == "" {
		return nil, errors.New("HOME directory unavailable")
	}
	endpoint := strings.TrimRight(strings.TrimSpace(apiEndpoint), "/")
	if endpoint == "" {
		endpoint = "https://api.23step.com"
	}
	binDir := filepath.Join(home, ".local", "bin")
	shareDir := filepath.Join(home, ".local", "share", "23step")
	hookDir := filepath.Join(shareDir, "hooks")
	cfgDir := filepath.Join(home, ".config", "23step")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		return nil, err
	}
	_ = os.Chmod(cfgDir, 0o700)

	adapterPath := filepath.Join(shareDir, "23step-grokbot-turn")
	if err := writeFileAtomic(adapterPath, GrokbotTurnScript, 0o755); err != nil {
		return nil, err
	}
	hookWritten, err := writeStep23Package(hookDir, 0o644)
	if err != nil {
		return nil, err
	}
	wrapperPath := filepath.Join(binDir, "23step-grokbot-turn")
	wrapper := fmt.Sprintf(`#!/bin/sh
# Sets the trace endpoint and key file for the verbatim turn adapter.
export PATH="$HOME/.local/bin:$PATH"
export STEP23_OTEL_ENDPOINT="${STEP23_OTEL_ENDPOINT:-%s}"
export STEP23_OTEL_KEY_FILE="${STEP23_OTEL_KEY_FILE:-$HOME/.config/23step/otel-key}"
exec python3 "$HOME/.local/share/23step/23step-grokbot-turn" "$@"
`, endpoint)
	if err := writeFileAtomic(wrapperPath, []byte(wrapper), 0o755); err != nil {
		return nil, err
	}
	written := append([]string{adapterPath}, hookWritten...)
	written = append(written, wrapperPath)
	return written, nil
}

func updatePreferences(prefsPath, stepLinkMode, progressMode, askMode, commitReadyMode, apiEndpoint string) error {
	if err := os.MkdirAll(filepath.Dir(prefsPath), 0o700); err != nil {
		return err
	}
	doc, err := loadJSONMap(prefsPath)
	if err != nil {
		doc = map[string]any{}
	}
	if progressMode == "on" || progressMode == "off" {
		doc["showProgressBar"] = progressMode == "on"
	}
	if stepLinkMode == "on" || stepLinkMode == "off" {
		doc["postStepLink"] = stepLinkMode == "on"
	}
	if askMode == "on" || askMode == "off" {
		doc["askIn23step"] = askMode == "on"
	}
	if commitReadyMode == "on" || commitReadyMode == "off" {
		doc["commitReady"] = commitReadyMode == "on"
	}
	if ep := strings.TrimRight(strings.TrimSpace(apiEndpoint), "/"); ep != "" {
		doc["apiEndpoint"] = ep
	}
	return saveJSONMap(prefsPath, doc, 0o600)
}
