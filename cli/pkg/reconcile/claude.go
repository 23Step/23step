package reconcile

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
)

const (
	// claudeIdleAfter closes a turn whose transcript stopped without saying why.
	claudeIdleAfter = 2 * time.Minute
	// claudeBusyIdleAfter is the limit while a tool or a model reply is
	// outstanding. Claude Code writes nothing to the transcript meanwhile, so a
	// quiet file is normal. It matches the server's stale run timeout.
	claudeBusyIdleAfter = 30 * time.Minute
)

type claudeIndexMeta struct {
	Summary     string
	CustomTitle string
	GitBranch   string
	ProjectPath string
}

func defaultClaudeProjectsDir(opt Options) string {
	home, _ := os.UserHomeDir()
	dir := strings.TrimSpace(opt.ClaudeProjectsDir)
	if dir == "" {
		if env, ok := os.LookupEnv("STEP23_CLAUDE_PROJECTS_DIR"); ok {
			if !strings.EqualFold(strings.TrimSpace(env), "none") {
				dir = expandHome(env, home)
			}
		} else if home != "" && !opt.Hermetic {
			dir = filepath.Join(home, ".claude", "projects")
		}
	}
	return dir
}

func collectClaudeSessions(ctx context.Context, opt Options, cutoff time.Time, forcedConvIDs map[string]bool, gitCache map[string]gitMeta) ([]contract.ReconcileSession, bool) {
	root := defaultClaudeProjectsDir(opt)
	if root == "" {
		return nil, false
	}
	fi, err := os.Stat(root)
	if err != nil || !fi.IsDir() {
		return nil, false
	}

	now := time.Now().UTC()
	projectDirs, err := os.ReadDir(root)
	if err != nil {
		return nil, false
	}

	var out []contract.ReconcileSession
	for _, pd := range projectDirs {
		if ctx.Err() != nil {
			break
		}
		if !pd.IsDir() || strings.HasPrefix(pd.Name(), ".") {
			continue
		}
		projPath := filepath.Join(root, pd.Name())
		idxMeta := readClaudeSessionsIndex(projPath)

		var candidateFiles []string
		_ = filepath.WalkDir(projPath, func(p string, d fs.DirEntry, werr error) error {
			if werr != nil {
				return nil
			}
			if d.IsDir() {
				rel, _ := filepath.Rel(projPath, p)
				if strings.Count(rel, string(filepath.Separator)) > 3 {
					return filepath.SkipDir
				}
				return nil
			}
			base := d.Name()
			if !strings.HasSuffix(base, ".jsonl") || strings.HasPrefix(base, "sessions-index") {
				return nil
			}
			info, ierr := d.Info()
			if ierr != nil {
				return nil
			}
			stem := strings.TrimSuffix(base, ".jsonl")
			if info.ModTime().After(cutoff) || forcedConvIDs[stem] || matchesAnyForcedID(p, forcedConvIDs) {
				candidateFiles = append(candidateFiles, p)
			}
			return nil
		})

		sort.Strings(candidateFiles)
		for _, fp := range candidateFiles {
			if sess, ok := parseClaudeSessionFile(fp, projPath, idxMeta, gitCache, now); ok {
				out = append(out, sess)
			}
		}
	}
	return out, true
}

func readClaudeSessionsIndex(projDir string) map[string]claudeIndexMeta {
	out := make(map[string]claudeIndexMeta)
	jsonPath := filepath.Join(projDir, "sessions-index.json")
	if raw, err := os.ReadFile(jsonPath); err == nil && len(raw) > 0 {
		var doc struct {
			Entries []struct {
				SessionID   string `json:"sessionId"`
				Summary     string `json:"summary"`
				CustomTitle string `json:"customTitle"`
				GitBranch   string `json:"gitBranch"`
				ProjectPath string `json:"projectPath"`
			} `json:"entries"`
		}
		if json.Unmarshal(raw, &doc) == nil {
			for _, e := range doc.Entries {
				sid := strings.TrimSpace(e.SessionID)
				if sid == "" {
					continue
				}
				out[sid] = claudeIndexMeta{
					Summary:     strings.TrimSpace(e.Summary),
					CustomTitle: strings.TrimSpace(e.CustomTitle),
					GitBranch:   strings.TrimSpace(e.GitBranch),
					ProjectPath: strings.TrimSpace(e.ProjectPath),
				}
			}
		}
	}
	return out
}

func parseClaudeSessionFile(path, projDir string, idxMap map[string]claudeIndexMeta, gitCache map[string]gitMeta, now time.Time) (contract.ReconcileSession, bool) {
	f, err := os.Open(path)
	if err != nil {
		return contract.ReconcileSession{}, false
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return contract.ReconcileSession{}, false
	}

	stem := strings.TrimSuffix(filepath.Base(path), ".jsonl")
	relToProj, _ := filepath.Rel(projDir, path)
	inSubagentsDir := strings.Contains(filepath.ToSlash(relToProj), "/subagents/") || strings.HasPrefix(filepath.ToSlash(relToProj), "subagents/")

	// When stored as <proj>/<parentSessionId>/subagents/agent-xxx.jsonl, extract parentSessionId from path.
	var pathParentSessionID string
	if parts := strings.Split(filepath.ToSlash(relToProj), "/"); len(parts) >= 3 && parts[1] == "subagents" {
		pathParentSessionID = strings.TrimSpace(parts[0])
	}

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 8*1024*1024)

	var (
		fileSessionID string
		agentID       string
		isSidechain   bool
		title         string
		customTitle   string
		cwd           string
		gitBranch     string
		lastTs        string
		lastStop      string
		pendingTools  int
		turnDuration  bool
		killedSession bool
		awaitingReply bool
	)

	var runs []contract.ReconcileRun
	var cur *contract.ReconcileRun
	toolNames := make(map[string]string)
	seenMsgBlocks := make(map[string]bool)
	seenMsgUsage := make(map[string]bool)

	lineNum := 0
	for sc.Scan() {
		lineNum++
		raw := strings.TrimSpace(sc.Text())
		if raw == "" {
			continue
		}
		var ev struct {
			Type             string `json:"type"`
			Subtype          string `json:"subtype"`
			SessionID        string `json:"sessionId"`
			AgentID          string `json:"agentId"`
			UUID             string `json:"uuid"`
			Timestamp        string `json:"timestamp"`
			Cwd              string `json:"cwd"`
			GitBranch        string `json:"gitBranch"`
			IsSidechain      bool   `json:"isSidechain"`
			Summary          string `json:"summary"`
			CustomTitle      string `json:"customTitle"`
			IsMeta           bool   `json:"isMeta"`
			PerTurnEffort    string `json:"perTurnEffort"`
			Effort           string `json:"effort"`
			EffortLevel      string `json:"effortLevel"`
			ReasoningEffort  string `json:"reasoningEffort"`
			ThinkingLevel    string `json:"thinkingLevel"`
			ThinkingMetadata *struct {
				Level             string `json:"level"`
				Disabled          bool   `json:"disabled"`
				MaxThinkingTokens *int   `json:"maxThinkingTokens"`
			} `json:"thinkingMetadata"`
			Message struct {
				ID         string `json:"id"`
				Role       string `json:"role"`
				Model      string `json:"model"`
				Effort     string `json:"effort"`
				StopReason string `json:"stop_reason"`
				Content    any    `json:"content"`
				Usage      struct {
					InputTokens              int64 `json:"input_tokens"`
					CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
					CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
					OutputTokens             int64 `json:"output_tokens"`
				} `json:"usage"`
			} `json:"message"`
		}
		if json.Unmarshal([]byte(raw), &ev) != nil {
			continue
		}

		evEffort := strings.TrimSpace(firstNonEmpty(
			ev.PerTurnEffort,
			ev.Effort,
			ev.EffortLevel,
			ev.ReasoningEffort,
			ev.ThinkingLevel,
			ev.Message.Effort,
		))
		if evEffort == "" && ev.ThinkingMetadata != nil {
			if ev.ThinkingMetadata.Disabled {
				evEffort = "none"
			} else if lvl := strings.TrimSpace(ev.ThinkingMetadata.Level); lvl != "" {
				evEffort = lvl
			} else if ev.ThinkingMetadata.MaxThinkingTokens != nil {
				evEffort = contract.NormalizeThinkingBudget(*ev.ThinkingMetadata.MaxThinkingTokens)
			}
		}

		if ev.SessionID != "" && fileSessionID == "" {
			fileSessionID = strings.TrimSpace(ev.SessionID)
		}
		if ev.AgentID != "" && agentID == "" {
			agentID = strings.TrimSpace(ev.AgentID)
		}
		if ev.IsSidechain {
			isSidechain = true
		}
		if ev.Cwd != "" && cwd == "" {
			cwd = strings.TrimSpace(ev.Cwd)
		}
		if ev.GitBranch != "" && gitBranch == "" {
			gitBranch = strings.TrimSpace(ev.GitBranch)
		}
		ts := strings.TrimSpace(ev.Timestamp)
		if ts != "" {
			lastTs = ts
		}
		rowKey := strings.TrimSpace(ev.UUID)
		if rowKey == "" {
			rowKey = fmt.Sprintf("cl:%d", lineNum)
		}

		switch strings.ToLower(strings.TrimSpace(ev.Type)) {
		case "summary":
			if strings.TrimSpace(ev.Summary) != "" {
				title = strings.TrimSpace(ev.Summary)
			}
		case "custom-title":
			if strings.TrimSpace(ev.CustomTitle) != "" {
				customTitle = strings.TrimSpace(ev.CustomTitle)
			}
		case "system":
			sub := strings.ToLower(strings.TrimSpace(ev.Subtype))
			if sub == "turn_duration" || sub == "stop_hook_summary" {
				turnDuration = true
			}
		case "user":
			if ev.IsMeta {
				continue
			}
			promptText, toolResults, interrupted := parseClaudeUserContent(ev.Message.Content)
			if interrupted {
				if cur != nil {
					cur.Killed = true
				}
				killedSession = true
				pendingTools = 0
				awaitingReply = false
			}
			if len(toolResults) > 0 {
				awaitingReply = !interrupted
				if cur == nil {
					cur = &contract.ReconcileRun{
						CreatedAt:    ts,
						IsBackground: isSidechain || inSubagentsDir,
					}
				}
				for tri, tr := range toolResults {
					if pendingTools > 0 {
						pendingTools--
					}
					tName := toolNames[tr.ToolUseID]
					st := ""
					if tr.IsError {
						st = "error"
					}
					trKey := tr.ToolUseID
					if trKey == "" {
						trKey = fmt.Sprintf("%s:%d", rowKey, tri)
					}
					cur.Steps = append(cur.Steps, contract.ReconcileStep{
						Key:      "cl:tr:" + trKey,
						Kind:     "tool_result",
						Ts:       ts,
						ToolName: tName,
						Status:   st,
						Result:   tr.Result,
					})
				}
				turnDuration = false
			}
			isSubRow := isSidechain || inSubagentsDir
			// A finished background task that woke an idle agent. It ends the turn
			// before it, but nobody typed it: the hook records the work that follows
			// as a wakeup run under the task, so it must not be backfilled as a prompt.
			isWakeup := !isSubRow && isClaudeTaskNotification(promptText)
			if promptText != "" && (!isClaudeInternalNoisePrompt(promptText) || isWakeup) {
				isSub := isSubRow
				if cur != nil && (!isSub || len(cur.Steps) > 1) {
					cur.Finalized = true
					cur.FinalizedAt = ts
					runs = append(runs, *cur)
					cur = nil
				}
				if cur == nil {
					cur = &contract.ReconcileRun{
						Prompt:        promptText,
						CreatedAt:     ts,
						ThinkingLevel: contract.NormalizeThinkingLevel(evEffort),
						IsBackground:  isSub,
					}
					if isSub {
						cur.BackgroundKind = "subagent"
					} else if isWakeup {
						cur.IsBackground = true
						cur.BackgroundKind = claudeWakeupKind
					}
				} else if norm := contract.NormalizeThinkingLevel(evEffort); norm != "" {
					cur.ThinkingLevel = norm
				}
				cur.Steps = append(cur.Steps, contract.ReconcileStep{
					Key:  "cl:prompt:" + rowKey,
					Kind: "user_prompt",
					Ts:   ts,
					Text: promptText,
				})
				lastStop = ""
				pendingTools = 0
				turnDuration = false
				// An interrupt belongs to the turn it ended, not to this one.
				killedSession = interrupted
				awaitingReply = !interrupted
			}

		case "assistant":
			isSub := isSidechain || inSubagentsDir
			if cur == nil {
				cur = &contract.ReconcileRun{
					CreatedAt:    ts,
					IsBackground: isSub,
				}
				if isSub {
					cur.BackgroundKind = "subagent"
				}
			}
			model := strings.TrimSpace(ev.Message.Model)
			if model == "<synthetic>" {
				model = ""
			}
			if model != "" && cur.Model == "" {
				cur.Model = model
			}
			if norm := contract.NormalizeThinkingLevel(evEffort); norm != "" {
				cur.ThinkingLevel = norm
			}
			if sr := strings.TrimSpace(ev.Message.StopReason); sr != "" {
				lastStop = sr
			}

			msgID := strings.TrimSpace(ev.Message.ID)
			if msgID == "" {
				msgID = rowKey
			}

			var usage *stepUsage
			inTok := ev.Message.Usage.InputTokens + ev.Message.Usage.CacheCreationInputTokens
			cacheTok := ev.Message.Usage.CacheReadInputTokens
			outTok := ev.Message.Usage.OutputTokens
			if !seenMsgUsage[msgID] && (inTok > 0 || cacheTok > 0 || outTok > 0) {
				seenMsgUsage[msgID] = true
				usage = &stepUsage{
					Input:  inTok,
					Cache:  cacheTok,
					Output: outTok,
					Total:  inTok + cacheTok + outTok,
				}
			}

			addedTools := appendClaudeAssistantSteps(cur, msgID, ts, model, ev.Message.Content, toolNames, seenMsgBlocks, usage)
			pendingTools += addedTools
			turnDuration = false
			awaitingReply = false
		}
	}

	isSub := isSidechain || inSubagentsDir || agentID != ""
	convID := fileSessionID
	if isSub && stem != "" {
		// Subagents share sessionId with their parent in Claude Code JSONL; keep their distinct agent stem!
		convID = stem
	}
	if convID == "" {
		convID = stem
	}
	if convID == "" || len(runs) == 0 && cur == nil {
		return contract.ReconcileSession{}, false
	}

	parentConv := ""
	if isSub {
		if fileSessionID != "" && fileSessionID != convID {
			parentConv = fileSessionID
		} else if pathParentSessionID != "" && pathParentSessionID != convID {
			parentConv = pathParentSessionID
		}
	}

	if im, ok := idxMap[convID]; ok {
		if customTitle == "" && im.CustomTitle != "" {
			customTitle = im.CustomTitle
		}
		if title == "" && im.Summary != "" {
			title = im.Summary
		}
		if gitBranch == "" && im.GitBranch != "" {
			gitBranch = im.GitBranch
		}
		if cwd == "" && im.ProjectPath != "" {
			cwd = im.ProjectPath
		}
	}
	if parentConv != "" && title == "" && customTitle == "" {
		if pim, ok := idxMap[parentConv]; ok {
			title = firstNonEmpty(pim.CustomTitle, pim.Summary)
		}
	}

	finalTitle := firstNonEmpty(customTitle, title)
	ws := cleanWorkspaceURI(cwd)
	var gitRepo string
	if ws != "" {
		gm := resolveGitMetaCached(ws, gitCache)
		gitRepo = gm.Repo
		if gitBranch == "" {
			gitBranch = gm.Branch
		}
	}

	idleAt := lastTs
	if idleAt == "" {
		idleAt = fi.ModTime().UTC().Format(time.RFC3339Nano)
	}
	idleAfter := claudeIdleAfter
	if pendingTools > 0 || awaitingReply || lastStop == "tool_use" {
		idleAfter = claudeBusyIdleAfter
	}
	idle := turnDuration ||
		((lastStop == "end_turn" || lastStop == "stop_sequence" || lastStop == "max_tokens") && pendingTools <= 0) ||
		killedSession ||
		now.Sub(fi.ModTime()) > idleAfter

	if cur != nil {
		if idle {
			cur.Finalized = true
			cur.FinalizedAt = idleAt
		}
		runs = append(runs, *cur)
	}
	kept := runs[:0]
	for _, rr := range runs {
		if rr.BackgroundKind != claudeWakeupKind {
			kept = append(kept, rr)
		}
	}
	runs = kept
	if len(runs) == 0 {
		return contract.ReconcileSession{}, false
	}
	for i := range runs {
		if !contract.HasHumanPrompt(runs[i].Prompt) {
			runs[i].IsBackground = true
		}
	}

	agName := ""
	if isSub {
		agName = firstNonEmpty(agentID, "subagent")
	}

	sess := contract.ReconcileSession{
		Harness:           "claude",
		SessionID:         "claude-agent-" + sanitizeClientID(convID),
		ConversationID:    convID,
		SessionTitle:      finalTitle,
		AgentName:         agName,
		GitRepo:           gitRepo,
		GitBranch:         gitBranch,
		Workspace:         ws,
		IsBackground:      isSub,
		Killed:            killedSession && len(runs) <= 1,
		Idle:              idle,
		IdleAt:            idleAt,
		CreateMissingRuns: false,
		Runs:              runs,
	}
	if isSub {
		sess.BackgroundKind = "subagent"
		if parentConv != "" {
			sess.ParentConversationID = parentConv
			sess.ParentSessionID = "claude-agent-" + sanitizeClientID(parentConv)
			// The hook files an agent's live events under this id; a different one
			// here would backfill every agent a second time.
			if id := strings.TrimPrefix(stem, "agent-"); id != stem && id != "" {
				sess.SessionID = sess.ParentSessionID + "-sub-" + sanitizeClientID(id)
			}
		}
	}
	return sess, true
}

type claudeToolResult struct {
	ToolUseID string
	Result    string
	IsError   bool
}

// isClaudeInterruptMarker reports whether text is the marker Claude Code writes
// when the user stops a turn. The marker is the whole text, so a tool result or
// prompt that only quotes it does not count.
func isClaudeInterruptMarker(s string) bool {
	s = strings.TrimSpace(s)
	return strings.HasPrefix(s, "[Request interrupted by user") && strings.HasSuffix(s, "]") && !strings.Contains(s, "\n")
}

func parseClaudeUserContent(raw any) (prompt string, results []claudeToolResult, interrupted bool) {
	switch v := raw.(type) {
	case string:
		s := strings.TrimSpace(v)
		if isClaudeInterruptMarker(s) {
			return "", nil, true
		}
		return s, nil, false
	case []any:
		var textParts []string
		for _, item := range v {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			bType, _ := m["type"].(string)
			switch strings.ToLower(strings.TrimSpace(bType)) {
			case "tool_result":
				tuID, _ := m["tool_use_id"].(string)
				isErr, _ := m["is_error"].(bool)
				resText := stringifyTextContent(m["content"])
				if isErr && isClaudeInterruptMarker(resText) {
					interrupted = true
				}
				results = append(results, claudeToolResult{
					ToolUseID: strings.TrimSpace(tuID),
					Result:    resText,
					IsError:   isErr,
				})
			case "text":
				if txt, _ := m["text"].(string); strings.TrimSpace(txt) != "" {
					trimmed := strings.TrimSpace(txt)
					if isClaudeInterruptMarker(trimmed) {
						interrupted = true
						continue
					}
					textParts = append(textParts, trimmed)
				}
			}
		}
		return strings.TrimSpace(strings.Join(textParts, "\n\n")), results, interrupted
	}
	return "", nil, false
}

const claudeWakeupKind = "wakeup"

// isClaudeTaskNotification reports whether a user row is Claude Code's notice that
// a background task changed state. It is the whole text, so a prompt that quotes
// one does not count.
func isClaudeTaskNotification(s string) bool {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "<system-reminder>") {
		s = strings.TrimSpace(strings.TrimPrefix(s, "<system-reminder>"))
	}
	return (strings.HasPrefix(s, "<task-notification>") || strings.HasPrefix(s, "[SYSTEM NOTIFICATION - NOT USER INPUT]")) &&
		strings.Contains(s, "<task-id>")
}

func isClaudeInternalNoisePrompt(s string) bool {
	return !contract.HasHumanPrompt(s)
}

func appendClaudeAssistantSteps(
	cur *contract.ReconcileRun,
	msgID, ts, model string,
	content any,
	toolNames map[string]string,
	seenBlocks map[string]bool,
	usage *stepUsage,
) int {
	blocks, ok := content.([]any)
	if !ok {
		txt := strings.TrimSpace(stringifyTextContent(content))
		if txt == "" {
			return 0
		}
		sig := msgID + ":text:0"
		if seenBlocks[sig] {
			return 0
		}
		seenBlocks[sig] = true
		st := contract.ReconcileStep{
			Key:   "cl:" + sig,
			Kind:  "assistant_response",
			Ts:    ts,
			Model: model,
			Text:  txt,
		}
		applyUsageToStep(&st, usage)
		cur.Steps = append(cur.Steps, st)
		return 0
	}

	addedTools := 0
	startLen := len(cur.Steps)
	respIdx := -1

	for bi, item := range blocks {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		bType := strings.ToLower(strings.TrimSpace(strField(m, "type")))
		switch bType {
		case "thinking":
			th := strings.TrimSpace(firstNonEmpty(strField(m, "thinking"), strField(m, "text")))
			if th == "" {
				continue
			}
			sig := fmt.Sprintf("%s:thought:%d:%d", msgID, bi, len(th))
			if seenBlocks[sig] {
				continue
			}
			seenBlocks[sig] = true
			cur.Steps = append(cur.Steps, contract.ReconcileStep{
				Key:   "cl:" + msgID + fmt.Sprintf(":thought:%d", bi),
				Kind:  "thought",
				Ts:    ts,
				Model: model,
				Text:  th,
			})
		case "tool_use":
			tcID := strings.TrimSpace(strField(m, "id"))
			tName := strings.TrimSpace(strField(m, "name"))
			if tcID == "" {
				tcID = fmt.Sprintf("%s:tc:%d", msgID, bi)
			}
			if seenBlocks["tc:"+tcID] {
				continue
			}
			seenBlocks["tc:"+tcID] = true
			if tName != "" {
				toolNames[tcID] = tName
			}
			cur.Steps = append(cur.Steps, contract.ReconcileStep{
				Key:      "cl:tc:" + tcID,
				Kind:     "tool_call",
				Ts:       ts,
				Model:    model,
				ToolName: tName,
				Args:     stringifyAny(m["input"]),
			})
			addedTools++
		case "text":
			txt := strings.TrimSpace(strField(m, "text"))
			if txt == "" {
				continue
			}
			sig := fmt.Sprintf("%s:text:%d:%d", msgID, bi, len(txt))
			if seenBlocks[sig] {
				continue
			}
			seenBlocks[sig] = true
			respIdx = len(cur.Steps)
			cur.Steps = append(cur.Steps, contract.ReconcileStep{
				Key:   "cl:" + msgID + fmt.Sprintf(":resp:%d", bi),
				Kind:  "assistant_response",
				Ts:    ts,
				Model: model,
				Text:  txt,
			})
		}
	}

	if usage != nil && len(cur.Steps) > startLen {
		target := len(cur.Steps) - 1
		if respIdx >= startLen {
			target = respIdx
		}
		applyUsageToStep(&cur.Steps[target], usage)
	}
	return addedTools
}
