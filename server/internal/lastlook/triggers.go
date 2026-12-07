package lastlook

import (
	"encoding/json"
	"regexp"
	"strings"

	"github.com/23Step/23step/server/internal/marketplace"
)

var (
	gitPushCmdRe    = regexp.MustCompile(`(?i)(?:^|[;&|()\s])git(?:\s+-[^\s]+)*\s+push(?:\s|$)`)
	gitPushDryRunRe = regexp.MustCompile(`(?i)\s(?:--dry-run|-n)(?:\s|$)`)
	prCLIRe         = regexp.MustCompile(`(?i)(?:^|[;&|()\s])(?:gh\s+pr\s+(?:create|merge|ready)|glab\s+mr\s+(?:create|merge)|hub\s+pull-request|git\s+send-email)(?:\s|$)`)
	nonZeroExitRe   = regexp.MustCompile(`(?i)(?:exited with code|exit[_ ]code["']?\s*[:=]\s*)([1-9][0-9]*)`)
)

// SessionEndsWithPushOrPR reports whether the session's concluding work (its final
// foreground run and any trailing background/subagent runs) pushed commits or
// created/merged a pull request, using strictly 23step command & trace telemetry.
func SessionEndsWithPushOrPR(snap marketplace.SessionSnapshotV1) bool {
	if len(snap.Runs) == 0 {
		return false
	}
	startIdx := len(snap.Runs) - 1
	for i := len(snap.Runs) - 1; i >= 0; i-- {
		if !snap.Runs[i].IsBackground {
			startIdx = i
			break
		}
	}
	for i := startIdx; i < len(snap.Runs); i++ {
		if RunHasPushOrPR(snap.Runs[i]) {
			return true
		}
	}
	return false
}

// RunHasPushOrPR reports whether a single run successfully executed a git push
// or created/merged a pull request via shell commands or MCP/agent tools.
func RunHasPushOrPR(run marketplace.SnapshotRun) bool {
	for _, cmd := range run.Commands {
		if cmd.ExitCode != nil && *cmd.ExitCode != 0 {
			continue
		}
		if commandStringIsPushOrPR(cmd.Command) {
			return true
		}
	}
	for _, te := range run.Traces {
		if strings.EqualFold(strings.TrimSpace(te.Status), "error") {
			continue
		}
		kind := strings.ToLower(strings.TrimSpace(te.Kind))
		if kind != "tool_call" && kind != "tool_result" {
			continue
		}
		if nonZeroExitRe.MatchString(te.Result) {
			continue
		}
		tool := strings.ToLower(strings.TrimSpace(te.ToolName))
		if isPushOrPRToolName(tool) {
			return true
		}
		if isShellToolName(tool) && traceArgsContainPushOrPR(te.Args) {
			return true
		}
	}
	return false
}

func commandStringIsPushOrPR(raw string) bool {
	s := strings.TrimSpace(raw)
	if s == "" {
		return false
	}
	if prCLIRe.MatchString(s) {
		return true
	}
	if gitPushCmdRe.MatchString(s) && !gitPushDryRunRe.MatchString(s) {
		return true
	}
	return false
}

func isPushOrPRToolName(tool string) bool {
	switch tool {
	case "git_push", "push_files", "create_pull_request", "open_pull_request",
		"merge_pull_request", "github_create_pull_request", "create_merge_request":
		return true
	}
	return strings.HasSuffix(tool, "_create_pull_request") ||
		strings.HasSuffix(tool, ".create_pull_request") ||
		strings.HasSuffix(tool, "_merge_pull_request") ||
		strings.HasSuffix(tool, "_git_push")
}

func isShellToolName(tool string) bool {
	return strings.Contains(tool, "command") ||
		tool == "bash" ||
		tool == "sh" ||
		tool == "zsh" ||
		tool == "shell" ||
		strings.HasSuffix(tool, "_bash") ||
		strings.HasSuffix(tool, "_shell")
}

func traceArgsContainPushOrPR(rawArgs string) bool {
	rawArgs = strings.TrimSpace(rawArgs)
	if rawArgs == "" {
		return false
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(rawArgs), &m); err == nil {
		for _, key := range []string{"CommandLine", "command", "cmd", "script", "input"} {
			if v, ok := m[key].(string); ok && commandStringIsPushOrPR(v) {
				return true
			}
		}
		return false
	}
	return commandStringIsPushOrPR(rawArgs)
}
