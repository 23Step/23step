package contract

import (
	"net/url"
	"regexp"
	"strings"
)

// Canonical preset action IDs for ready-to-merge commit workflows.
const (
	CommitActionPushCommit   = "push_commit"
	CommitActionCreatePR     = "create_pr"
	CommitActionPushAndMerge = "push_and_merge"
)

// CommitReadySignal describes an explicit agent-reported commit-readiness tag.
type CommitReadySignal struct {
	Ready    bool
	Explicit bool
	Branch   string
}

// CommitActionOption is one clickable action in a Commit Ready dropdown menu.
type CommitActionOption struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Href  string `json:"href"`
}

// CommitActionLinks carries the rendered dropdown links and target metadata for a
// ready-to-merge session or run.
type CommitActionLinks struct {
	Ready     bool                 `json:"ready,omitempty"`
	Branch    string               `json:"branch,omitempty"`
	SessionID string               `json:"session_id,omitempty"`
	RunID     string               `json:"run_id,omitempty"`
	Hostname  string               `json:"hostname,omitempty"`
	Harness   string               `json:"harness,omitempty"`
	Workspace string               `json:"workspace,omitempty"`
	Options   []CommitActionOption `json:"options,omitempty"`
}

var (
	reSystemMsgBlock    = regexp.MustCompile(`(?is)<(?:SYSTEM_MESSAGE|ADDITIONAL_METADATA)>.*?</(?:SYSTEM_MESSAGE|ADDITIONAL_METADATA)>`)
	reCommitReadyTag    = regexp.MustCompile(`(?i)\[\s*(commit[-_\s]?ready|ready[-_\s]?to[-_\s]?merge|commit[-_\s]?not[-_\s]?ready|commit[-_\s]?shipped|commit[-_\s]?merged)(?:\s*:\s*([^\[\]\r\n]{1,160}))?\s*\]`)
	reCommitBranchKV    = regexp.MustCompile(`(?i)\bbranch\s*=\s*([^\s,;\]"']+)`)
	reCommitBranchClean = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/\-]{0,119}$`)
)

// CleanCommitBranch sanitizes a branch name extracted from an agent tag or URL parameter.
func CleanCommitBranch(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.Trim(s, `"'`+"`")
	if s == "" || len(s) > 120 {
		return ""
	}
	if strings.Contains(s, "..") || strings.ContainsAny(s, "<>{} \t\r\n\\") {
		return ""
	}
	low := strings.ToLower(s)
	if low == "true" || low == "false" || low == "yes" || low == "no" || low == "ready" || low == "ok" || low == "name" || low == "branch" {
		return ""
	}
	if !reCommitBranchClean.MatchString(s) {
		return ""
	}
	return s
}

func isCommitReadyInstructionLine(line string) bool {
	low := strings.ToLower(line)
	return strings.Contains(low, "[23step commit ready]") ||
		strings.Contains(low, "include [commit-ready]") ||
		strings.Contains(low, "emit [commit-ready]") ||
		strings.Contains(low, "branch=<name>") ||
		strings.Contains(low, "branch=<branch>")
}

// ParseCommitReadyText extracts the latest explicit agent-reported commit-readiness
// marker from a thought, response, or agent note.
//
// Supported forms:
//   - [commit-ready]
//   - [commit-ready: branch=feat/login]
//   - [commit-ready: feat/login]
//   - [commit-ready: true]
//   - [commit-ready: false]
//   - [commit-not-ready] / [commit-shipped] / [commit-merged]
func ParseCommitReadyText(text string) (CommitReadySignal, bool) {
	if strings.TrimSpace(text) == "" {
		return CommitReadySignal{}, false
	}
	cleaned := reSystemMsgBlock.ReplaceAllString(text, " ")
	var (
		out   CommitReadySignal
		found bool
	)
	for _, line := range strings.Split(cleaned, "\n") {
		if isCommitReadyInstructionLine(line) {
			continue
		}
		matches := reCommitReadyTag.FindAllStringSubmatch(line, 16)
		for _, m := range matches {
			kind := strings.ToLower(strings.TrimSpace(m[1]))
			kind = strings.NewReplacer("_", "-", " ", "-").Replace(kind)
			body := strings.TrimSpace(m[2])
			if strings.ContainsAny(body, "<>") {
				continue
			}
			switch kind {
			case "commit-not-ready", "commit-shipped", "commit-merged":
				out = CommitReadySignal{Ready: false, Explicit: true}
				found = true
			case "commit-ready", "ready-to-merge":
				lowBody := strings.ToLower(body)
				if lowBody == "false" || lowBody == "no" || lowBody == "off" || lowBody == "0" || lowBody == "cleared" || lowBody == "merged" || lowBody == "shipped" {
					out = CommitReadySignal{Ready: false, Explicit: true}
					found = true
					continue
				}
				branch := ""
				if bm := reCommitBranchKV.FindStringSubmatch(body); len(bm) == 2 {
					branch = CleanCommitBranch(bm[1])
				} else if body != "" && !strings.Contains(body, "=") {
					fields := strings.Fields(body)
					if len(fields) == 1 {
						branch = CleanCommitBranch(fields[0])
					}
				}
				out = CommitReadySignal{
					Ready:    true,
					Explicit: true,
					Branch:   branch,
				}
				found = true
			}
		}
	}
	return out, found
}

// IsCommitReadyTraceKind reports whether a trace event kind may carry an
// explicit agent-reported [commit-ready] tag.
func IsCommitReadyTraceKind(kind string) bool {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "thought", "assistant_response", "response":
		return true
	default:
		return false
	}
}

// ReduceCommitReadyEvents scans canonical trace events (thought and assistant_response)
// and an optional run-level agent note in order, returning the final commit-ready state.
func ReduceCommitReadyEvents(events []TraceEvent, agentNote string) (ready bool, branch string) {
	for _, ev := range events {
		if !IsCommitReadyTraceKind(ev.Kind) {
			continue
		}
		if sig, ok := ParseCommitReadyText(ev.Text); ok {
			ready = sig.Ready
			if sig.Ready {
				if sig.Branch != "" {
					branch = sig.Branch
				}
			} else {
				branch = ""
			}
		}
	}
	if strings.TrimSpace(agentNote) != "" {
		if sig, ok := ParseCommitReadyText(agentNote); ok {
			ready = sig.Ready
			if sig.Ready {
				if sig.Branch != "" {
					branch = sig.Branch
				}
			} else {
				branch = ""
			}
		}
	}
	return ready, branch
}

// NormalizeCommitAction validates and canonicalizes a commit action preset ID.
func NormalizeCommitAction(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case CommitActionPushCommit, "push", "push-commit":
		return CommitActionPushCommit, true
	case CommitActionCreatePR, "pr", "create-pr":
		return CommitActionCreatePR, true
	case CommitActionPushAndMerge, "merge", "push-and-merge", "push_merge", "push-merge":
		return CommitActionPushAndMerge, true
	default:
		return "", false
	}
}

// CommitActionLabel returns the UI label for a canonical commit action preset.
func CommitActionLabel(action string) string {
	norm, ok := NormalizeCommitAction(action)
	if !ok {
		return ""
	}
	switch norm {
	case CommitActionPushCommit:
		return "Push commit"
	case CommitActionCreatePR:
		return "Create PR"
	case CommitActionPushAndMerge:
		return "Push and Merge"
	default:
		return ""
	}
}

// CommitActionPrompt returns the default Launch prompt for a canonical commit action preset.
func CommitActionPrompt(action, branch string) string {
	norm, ok := NormalizeCommitAction(action)
	if !ok {
		return ""
	}
	b := CleanCommitBranch(branch)
	ref := "this branch"
	if b != "" {
		ref = "branch " + b
	}
	switch norm {
	case CommitActionPushCommit:
		return "Push the ready commit on " + ref + " to origin."
	case CommitActionCreatePR:
		return "Push the ready commit on " + ref + " and create a pull request with a concise summary and test plan."
	case CommitActionPushAndMerge:
		return "Push the ready commit on " + ref + ", open a pull request, and merge it into main once checks pass."
	default:
		return ""
	}
}

// BuildCommitActionLinks builds the /app/launch deep links for the 3 commit-ready
// actions ("Push commit", "Create PR", "Push and Merge") when ready && isMine.
func BuildCommitActionLinks(ready bool, sessionID, runID, harness, hostname, workspace, branch string, isMine bool) CommitActionLinks {
	if !ready || !isMine {
		return CommitActionLinks{}
	}
	sid := cleanLaunchRef(sessionID)
	rid := cleanLaunchRef(runID)
	if strings.HasPrefix(sid, "run:") {
		extracted := cleanLaunchRef(strings.TrimPrefix(sid, "run:"))
		if rid == "" {
			rid = extracted
		}
		sid = ""
	}
	if sid == "" && rid == "" {
		return CommitActionLinks{}
	}
	cleanHost := CleanHostname(hostname)
	cleanBranch := CleanCommitBranch(branch)
	cleanWS := CleanLocalWorkspacePath(workspace)
	canonHar := CanonicalLaunchHarness(harness)
	harID := canonHar.ID
	if harID == "" {
		harID = strings.TrimSpace(harness)
	}

	buildHref := func(preset string) string {
		q := url.Values{}
		if sid != "" {
			q.Set("session", sid)
		} else {
			q.Set("run", rid)
		}
		if cleanHost != "" {
			q.Set("host", cleanHost)
		}
		q.Set("preset", preset)
		if cleanBranch != "" {
			q.Set("branch", cleanBranch)
		}
		return "/app/launch?" + q.Encode()
	}

	actions := []string{
		CommitActionPushCommit,
		CommitActionCreatePR,
		CommitActionPushAndMerge,
	}
	opts := make([]CommitActionOption, 0, len(actions))
	for _, act := range actions {
		opts = append(opts, CommitActionOption{
			ID:    act,
			Label: CommitActionLabel(act),
			Href:  buildHref(act),
		})
	}
	return CommitActionLinks{
		Ready:     true,
		Branch:    cleanBranch,
		SessionID: sid,
		RunID:     rid,
		Hostname:  cleanHost,
		Harness:   harID,
		Workspace: cleanWS,
		Options:   opts,
	}
}

// ResolveAutoLaunchTarget selects a CLI-launchable (host, harness) pair from hosts
// for one-click auto-launch actions when the caller omits hostname/harness or passes
// a desktop/IDE harness variant that has a CLI companion on the same host.
func ResolveAutoLaunchTarget(hosts []UserHostSummary, preferredHost, preferredHarness string) (*UserHostSummary, *HostHarnessRecord, LaunchHarnessInfo) {
	if len(hosts) == 0 {
		return nil, nil, LaunchHarnessInfo{}
	}
	pickHarnessOnHost := func(h *UserHostSummary, pref string) (*HostHarnessRecord, LaunchHarnessInfo) {
		if h == nil || len(h.Harnesses) == 0 {
			return nil, LaunchHarnessInfo{}
		}
		isAvail := func(rec HostHarnessRecord) bool {
			return rec.CLIAvailable == nil || *rec.CLIAvailable
		}
		if strings.TrimSpace(pref) != "" {
			want := ExecutionLaunchHarness(pref)
			if want.ID == "" {
				want = CanonicalLaunchHarness(pref)
			}
			if want.CLILaunchable {
				for i := range h.Harnesses {
					if h.Harnesses[i].Harness == want.ID && isAvail(h.Harnesses[i]) {
						return &h.Harnesses[i], want
					}
				}
				for i := range h.Harnesses {
					if IsCompanionHostHarness(want.ID, h.Harnesses[i].Harness) && isAvail(h.Harnesses[i]) {
						return &h.Harnesses[i], want
					}
				}
			}
		}
		// Fallback: any available CLI-launchable harness recorded on this host.
		for i := range h.Harnesses {
			info := CanonicalLaunchHarness(h.Harnesses[i].Harness)
			if info.CLILaunchable && isAvail(h.Harnesses[i]) {
				return &h.Harnesses[i], info
			}
		}
		for i := range h.Harnesses {
			info := ExecutionLaunchHarness(h.Harnesses[i].Harness)
			if info.CLILaunchable && isAvail(h.Harnesses[i]) {
				return &h.Harnesses[i], info
			}
		}
		return nil, LaunchHarnessInfo{}
	}

	prefHostKey := NormalizeHostname(preferredHost)
	if prefHostKey != "" {
		for i := range hosts {
			if hosts[i].HostKey == prefHostKey {
				if rec, info := pickHarnessOnHost(&hosts[i], preferredHarness); rec != nil {
					return &hosts[i], rec, info
				}
			}
		}
	}
	// Prefer an online daemon host with a CLI-launchable harness.
	for i := range hosts {
		if !hosts[i].DaemonOnline {
			continue
		}
		if rec, info := pickHarnessOnHost(&hosts[i], preferredHarness); rec != nil {
			return &hosts[i], rec, info
		}
	}
	for i := range hosts {
		if rec, info := pickHarnessOnHost(&hosts[i], preferredHarness); rec != nil {
			return &hosts[i], rec, info
		}
	}
	return nil, nil, LaunchHarnessInfo{}
}
