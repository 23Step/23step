package reconcile

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
)

const (
	clineIdleAfter     = 2 * time.Minute
	clineBusyIdleAfter = 30 * time.Minute
)

type clineHistoryMeta struct {
	TaskTitle string
	Cwd       string
	Model     string
	TokensIn  int64
	TokensOut int64
	CacheRead int64
}

func resolveClineRoots(opt Options) []string {
	home, _ := os.UserHomeDir()
	if explicit := strings.TrimSpace(opt.ClineDir); explicit != "" {
		if strings.EqualFold(explicit, "none") {
			return nil
		}
		return []string{expandHome(explicit, home)}
	}
	if env, ok := os.LookupEnv("STEP23_CLINE_DIR"); ok {
		if strings.EqualFold(strings.TrimSpace(env), "none") {
			return nil
		}
		return []string{expandHome(env, home)}
	}
	if opt.Hermetic || home == "" {
		return nil
	}

	var cands []string
	cands = append(cands,
		filepath.Join(home, ".cline", "data"),
		filepath.Join(home, ".cline"),
	)
	switch runtime.GOOS {
	case "darwin":
		for _, app := range []string{"Code", "Cursor", "Windsurf", "VSCodium"} {
			cands = append(cands, filepath.Join(home, "Library", "Application Support", app, "User", "globalStorage", "saoudrizwan.claude-dev"))
		}
	case "windows":
		if appData := os.Getenv("APPDATA"); appData != "" {
			for _, app := range []string{"Code", "Cursor", "Windsurf", "VSCodium"} {
				cands = append(cands, filepath.Join(appData, app, "User", "globalStorage", "saoudrizwan.claude-dev"))
			}
		}
	default:
		cfgHome := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME"))
		if cfgHome == "" {
			cfgHome = filepath.Join(home, ".config")
		}
		for _, app := range []string{"Code", "Cursor", "Windsurf", "VSCodium"} {
			cands = append(cands, filepath.Join(cfgHome, app, "User", "globalStorage", "saoudrizwan.claude-dev"))
		}
	}

	seen := make(map[string]bool)
	var out []string
	for _, c := range cands {
		clean := filepath.Clean(c)
		if seen[clean] {
			continue
		}
		if fi, err := os.Stat(filepath.Join(clean, "tasks")); err == nil && fi.IsDir() {
			seen[clean] = true
			out = append(out, clean)
		}
	}
	return out
}

func collectClineSessions(ctx context.Context, opt Options, cutoff time.Time, forcedConvIDs map[string]bool, gitCache map[string]gitMeta) ([]contract.ReconcileSession, bool) {
	roots := resolveClineRoots(opt)
	if len(roots) == 0 {
		return nil, false
	}
	now := time.Now().UTC()
	seenTaskIDs := make(map[string]bool)
	var out []contract.ReconcileSession
	storeInspected := false

	for _, root := range roots {
		if ctx.Err() != nil {
			break
		}
		histMap := readClineTaskHistory(filepath.Join(root, "state", "taskHistory.json"))
		tasksDir := filepath.Join(root, "tasks")
		entries, err := os.ReadDir(tasksDir)
		if err != nil {
			continue
		}
		storeInspected = true
		var taskNames []string
		for _, e := range entries {
			if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			taskID := strings.TrimSpace(e.Name())
			if taskID == "" || seenTaskIDs[taskID] {
				continue
			}
			tDir := filepath.Join(tasksDir, taskID)
			modTime := clineTaskDirModTime(tDir, e)
			if modTime.After(cutoff) || forcedConvIDs[taskID] || matchesAnyForcedID(taskID, forcedConvIDs) {
				taskNames = append(taskNames, taskID)
			}
		}
		sort.Strings(taskNames)
		for _, taskID := range taskNames {
			if ctx.Err() != nil {
				break
			}
			tDir := filepath.Join(tasksDir, taskID)
			if sess, ok := parseClineTaskDir(taskID, tDir, histMap[taskID], gitCache, now); ok {
				seenTaskIDs[taskID] = true
				out = append(out, sess)
			}
		}
	}
	return out, storeInspected
}

func clineTaskDirModTime(taskDir string, d os.DirEntry) time.Time {
	var best time.Time
	if info, err := d.Info(); err == nil {
		best = info.ModTime()
	}
	for _, fn := range []string{"ui_messages.json", "api_conversation_history.json", "task_metadata.json"} {
		if fi, err := os.Stat(filepath.Join(taskDir, fn)); err == nil && fi.ModTime().After(best) {
			best = fi.ModTime()
		}
	}
	return best
}

func readClineTaskHistory(path string) map[string]clineHistoryMeta {
	out := make(map[string]clineHistoryMeta)
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) == 0 {
		return out
	}
	var rows []struct {
		ID                      string `json:"id"`
		Task                    string `json:"task"`
		CwdOnTaskInitialization string `json:"cwdOnTaskInitialization"`
		ModelID                 string `json:"modelId"`
		TokensIn                int64  `json:"tokensIn"`
		TokensOut               int64  `json:"tokensOut"`
		CacheWrites             int64  `json:"cacheWrites"`
		CacheReads              int64  `json:"cacheReads"`
	}
	if json.Unmarshal(raw, &rows) != nil {
		return out
	}
	for _, r := range rows {
		id := strings.TrimSpace(r.ID)
		if id == "" {
			continue
		}
		out[id] = clineHistoryMeta{
			TaskTitle: strings.TrimSpace(r.Task),
			Cwd:       strings.TrimSpace(r.CwdOnTaskInitialization),
			Model:     strings.TrimSpace(r.ModelID),
			TokensIn:  r.TokensIn + r.CacheWrites,
			TokensOut: r.TokensOut,
			CacheRead: r.CacheReads,
		}
	}
	return out
}

func readClineTaskMetadataFile(path string) (model, cwd string) {
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) == 0 {
		return "", ""
	}
	var doc struct {
		ModelUsage []struct {
			ModelID string `json:"model_id"`
		} `json:"model_usage"`
		EnvironmentHistory []struct {
			Cwd string `json:"cwd"`
		} `json:"environment_history"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return "", ""
	}
	for i := len(doc.ModelUsage) - 1; i >= 0; i-- {
		if m := strings.TrimSpace(doc.ModelUsage[i].ModelID); m != "" {
			model = m
			break
		}
	}
	for i := len(doc.EnvironmentHistory) - 1; i >= 0; i-- {
		if c := strings.TrimSpace(doc.EnvironmentHistory[i].Cwd); c != "" {
			cwd = c
			break
		}
	}
	return model, cwd
}

func formatClineMillisTS(ms int64, fallback time.Time) string {
	if ms > 0 {
		return time.UnixMilli(ms).UTC().Format(time.RFC3339Nano)
	}
	return fallback.UTC().Format(time.RFC3339Nano)
}

func parseClineTaskDir(taskID, taskDir string, hist clineHistoryMeta, gitCache map[string]gitMeta, now time.Time) (contract.ReconcileSession, bool) {
	metaModel, metaCwd := readClineTaskMetadataFile(filepath.Join(taskDir, "task_metadata.json"))
	curModel := firstNonEmpty(metaModel, hist.Model)
	cwd := firstNonEmpty(metaCwd, hist.Cwd)

	uiPath := filepath.Join(taskDir, "ui_messages.json")
	apiPath := filepath.Join(taskDir, "api_conversation_history.json")

	var latestMod time.Time
	for _, p := range []string{uiPath, apiPath, filepath.Join(taskDir, "task_metadata.json")} {
		if fi, err := os.Stat(p); err == nil && fi.ModTime().After(latestMod) {
			latestMod = fi.ModTime().UTC()
		}
	}
	if latestMod.IsZero() {
		latestMod = now
	}

	runs, lastTs, idle, lastKilled := parseClineUIMessages(uiPath, curModel, latestMod, now)
	if len(runs) == 0 {
		runs, lastTs, idle, lastKilled = parseClineAPIConversation(apiPath, curModel, latestMod, now)
	}
	if len(runs) == 0 {
		return contract.ReconcileSession{}, false
	}

	// If taskHistory.json has aggregate token usage and individual steps recorded zero tokens,
	// attach the aggregate onto the latest assistant step of the first run.
	var recordedTok int64
	for _, r := range runs {
		for _, st := range r.Steps {
			recordedTok += st.InputTokens + st.CacheReadTokens + st.OutputTokens + st.TotalTokens
		}
	}
	if recordedTok == 0 && (hist.TokensIn > 0 || hist.TokensOut > 0 || hist.CacheRead > 0) && len(runs[0].Steps) > 0 {
		u := &stepUsage{
			Input:  hist.TokensIn,
			Cache:  hist.CacheRead,
			Output: hist.TokensOut,
			Total:  hist.TokensIn + hist.CacheRead + hist.TokensOut,
		}
		for i := len(runs[0].Steps) - 1; i >= 0; i-- {
			k := runs[0].Steps[i].Kind
			if k == "assistant_response" || k == "thought" || k == "tool_call" {
				applyUsageToStep(&runs[0].Steps[i], u)
				break
			}
		}
	}

	for i := range runs {
		if runs[i].Model == "" && curModel != "" {
			runs[i].Model = curModel
		}
		if !contract.HasHumanPrompt(runs[i].Prompt) {
			runs[i].IsBackground = true
		}
	}

	ws := cleanWorkspaceURI(cwd)
	var gitRepo, gitBranch string
	if ws != "" {
		gm := resolveGitMetaCached(ws, gitCache)
		gitRepo = gm.Repo
		gitBranch = gm.Branch
	}

	title := contract.PromptTitle(firstNonEmpty(hist.TaskTitle, runs[0].Prompt))
	idleAt := firstNonEmpty(lastTs, latestMod.Format(time.RFC3339Nano))

	return contract.ReconcileSession{
		Harness:        "openrouter",
		SessionID:      "openrouter-agent-" + sanitizeClientID(taskID),
		ConversationID: taskID,
		SessionTitle:   title,
		GitRepo:        gitRepo,
		GitBranch:      gitBranch,
		Workspace:      ws,
		Killed:         lastKilled && len(runs) <= 1,
		Idle:           idle,
		IdleAt:         idleAt,
		Runs:           runs,
	}, true
}

func parseClineUIMessages(path, model string, modTime, now time.Time) (runs []contract.ReconcileRun, lastTs string, idle bool, lastKilled bool) {
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) == 0 {
		return nil, "", false, false
	}
	var msgs []struct {
		Ts      int64  `json:"ts"`
		Type    string `json:"type"`
		Say     string `json:"say"`
		Ask     string `json:"ask"`
		Text    string `json:"text"`
		Partial bool   `json:"partial"`
	}
	if json.Unmarshal(raw, &msgs) != nil || len(msgs) == 0 {
		return nil, "", false, false
	}

	var cur *contract.ReconcileRun
	var pendingUsage *stepUsage
	turnSettled := false
	streamingPartial := false

	flushUsage := func() {
		if pendingUsage == nil || cur == nil || len(cur.Steps) == 0 {
			return
		}
		for i := len(cur.Steps) - 1; i >= 0; i-- {
			k := cur.Steps[i].Kind
			if k == "assistant_response" || k == "thought" || k == "tool_call" {
				addUsageToStep(&cur.Steps[i], pendingUsage)
				pendingUsage = nil
				return
			}
		}
	}

	startTurn := func(promptText, ts, key string) {
		promptText = strings.TrimSpace(promptText)
		if promptText == "" || !contract.HasHumanPrompt(promptText) {
			return
		}
		flushUsage()
		if cur != nil && (cur.Prompt != "" || len(cur.Steps) > 0) {
			if !cur.Finalized {
				cur.Finalized = true
				cur.FinalizedAt = firstNonEmpty(lastTs, ts)
			}
			runs = append(runs, *cur)
		}
		cur = &contract.ReconcileRun{
			Prompt:    promptText,
			CreatedAt: ts,
			Model:     model,
			Steps: []contract.ReconcileStep{
				{
					Key:  key,
					Kind: "user_prompt",
					Ts:   ts,
					Text: promptText,
				},
			},
		}
		turnSettled = false
		lastKilled = false
		streamingPartial = false
	}

	ensureRun := func(ts string) *contract.ReconcileRun {
		if cur == nil {
			cur = &contract.ReconcileRun{CreatedAt: ts, Model: model}
		}
		return cur
	}

	for idx, m := range msgs {
		ts := formatClineMillisTS(m.Ts, modTime)
		lastTs = ts
		streamingPartial = m.Partial
		keyBase := fmt.Sprintf("cline:%d:%d", m.Ts, idx)

		switch strings.ToLower(strings.TrimSpace(m.Type)) {
		case "say":
			sayKind := strings.ToLower(strings.TrimSpace(m.Say))
			switch sayKind {
			case "task", "user_feedback":
				startTurn(m.Text, ts, keyBase+":prompt")

			case "api_req_started":
				var reqInfo struct {
					TokensIn     int64  `json:"tokensIn"`
					TokensOut    int64  `json:"tokensOut"`
					CacheWrites  int64  `json:"cacheWrites"`
					CacheReads   int64  `json:"cacheReads"`
					CancelReason string `json:"cancelReason"`
				}
				if json.Unmarshal([]byte(m.Text), &reqInfo) == nil {
					inTok := reqInfo.TokensIn + reqInfo.CacheWrites
					if inTok > 0 || reqInfo.TokensOut > 0 || reqInfo.CacheReads > 0 {
						flushUsage()
						pendingUsage = &stepUsage{
							Input:  inTok,
							Cache:  reqInfo.CacheReads,
							Output: reqInfo.TokensOut,
							Total:  inTok + reqInfo.CacheReads + reqInfo.TokensOut,
						}
					}
					if strings.EqualFold(strings.TrimSpace(reqInfo.CancelReason), "user_cancelled") {
						if cur != nil {
							cur.Killed = true
						}
						lastKilled = true
						turnSettled = true
					}
				}

			case "reasoning":
				if m.Partial {
					continue
				}
				th := strings.TrimSpace(m.Text)
				if th != "" {
					r := ensureRun(ts)
					r.Steps = append(r.Steps, contract.ReconcileStep{
						Key:   keyBase + ":thought",
						Kind:  "thought",
						Ts:    ts,
						Model: model,
						Text:  th,
					})
					flushUsage()
				}

			case "command":
				if m.Partial {
					continue
				}
				cmdTxt := strings.TrimSpace(m.Text)
				if cmdTxt != "" {
					r := ensureRun(ts)
					r.Steps = append(r.Steps, contract.ReconcileStep{
						Key:      keyBase + ":tc",
						Kind:     "tool_call",
						Ts:       ts,
						Model:    model,
						ToolName: "shell",
						Args:     cmdTxt,
					})
					flushUsage()
					turnSettled = false
				}

			case "command_output":
				if m.Partial {
					continue
				}
				outTxt := strings.TrimSpace(m.Text)
				if outTxt != "" {
					r := ensureRun(ts)
					r.Steps = append(r.Steps, contract.ReconcileStep{
						Key:      keyBase + ":tr",
						Kind:     "tool_result",
						Ts:       ts,
						ToolName: "shell",
						Result:   outTxt,
					})
				}

			case "tool":
				if m.Partial {
					continue
				}
				tName, tArgs := parseClineToolSay(m.Text)
				if tName != "" || tArgs != "" {
					r := ensureRun(ts)
					r.Steps = append(r.Steps, contract.ReconcileStep{
						Key:      keyBase + ":tool",
						Kind:     "tool_call",
						Ts:       ts,
						Model:    model,
						ToolName: firstNonEmpty(tName, "tool"),
						Args:     tArgs,
					})
					flushUsage()
				}

			case "completion_result":
				if m.Partial {
					continue
				}
				txt := strings.TrimSpace(m.Text)
				if txt != "" {
					r := ensureRun(ts)
					r.Steps = append(r.Steps, contract.ReconcileStep{
						Key:   keyBase + ":final",
						Kind:  "assistant_response",
						Ts:    ts,
						Model: model,
						Text:  txt,
					})
					flushUsage()
				}
				turnSettled = true

			case "text":
				if m.Partial {
					continue
				}
				txt := strings.TrimSpace(m.Text)
				if txt != "" {
					r := ensureRun(ts)
					r.Steps = append(r.Steps, contract.ReconcileStep{
						Key:   keyBase + ":resp",
						Kind:  "assistant_response",
						Ts:    ts,
						Model: model,
						Text:  txt,
					})
					flushUsage()
				}
			}

		case "ask":
			askKind := strings.ToLower(strings.TrimSpace(m.Ask))
			switch askKind {
			case "completion_result", "resume_task", "resume_completed_task":
				turnSettled = true
				if askKind == "resume_task" && cur != nil && !turnHasCompletion(cur) {
					cur.Killed = true
					lastKilled = true
				}
			}
		}
	}

	flushUsage()
	idleLimit := clineIdleAfter
	if streamingPartial || !turnSettled {
		idleLimit = clineBusyIdleAfter
	}
	idle = (!streamingPartial && turnSettled) || now.Sub(modTime) >= idleLimit

	if cur != nil && (cur.Prompt != "" || len(cur.Steps) > 0) {
		if idle && !cur.Finalized {
			cur.Finalized = true
			cur.FinalizedAt = firstNonEmpty(lastTs, modTime.Format(time.RFC3339Nano))
		}
		runs = append(runs, *cur)
	}
	return runs, lastTs, idle, lastKilled
}

func turnHasCompletion(r *contract.ReconcileRun) bool {
	if r == nil {
		return false
	}
	for _, st := range r.Steps {
		if strings.HasSuffix(st.Key, ":final") {
			return true
		}
	}
	return false
}

func parseClineToolSay(raw string) (toolName, args string) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", ""
	}
	var m map[string]any
	if json.Unmarshal([]byte(s), &m) == nil {
		tName := strings.TrimSpace(strField(m, "tool"))
		return tName, s
	}
	return "tool", s
}

func unwrapClineXMLTag(s, tag string) (string, bool) {
	openTag := "<" + tag + ">"
	closeTag := "</" + tag + ">"
	start := strings.Index(s, openTag)
	if start < 0 {
		return "", false
	}
	rest := s[start+len(openTag):]
	end := strings.Index(rest, closeTag)
	if end < 0 {
		return "", false
	}
	return strings.TrimSpace(rest[:end]), true
}

func parseClineAPIConversation(path, model string, modTime, now time.Time) (runs []contract.ReconcileRun, lastTs string, idle bool, lastKilled bool) {
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) == 0 {
		return nil, "", false, false
	}
	var msgs []struct {
		Role    string `json:"role"`
		Content any    `json:"content"`
		Ts      int64  `json:"ts"`
	}
	if json.Unmarshal(raw, &msgs) != nil || len(msgs) == 0 {
		return nil, "", false, false
	}

	var cur *contract.ReconcileRun
	toolNames := make(map[string]string)
	seenBlocks := make(map[string]bool)
	pendingTools := 0

	for idx, m := range msgs {
		ts := formatClineMillisTS(m.Ts, modTime.Add(time.Duration(idx)*time.Millisecond))
		lastTs = ts
		role := strings.ToLower(strings.TrimSpace(m.Role))
		rowKey := fmt.Sprintf("cline-api:%d", idx)

		if role == "user" {
			rawPrompt, toolResults, interrupted := parseClaudeUserContent(m.Content)
			if interrupted {
				if cur != nil {
					cur.Killed = true
				}
				lastKilled = true
				pendingTools = 0
			}
			for tri, tr := range toolResults {
				if pendingTools > 0 {
					pendingTools--
				}
				if cur == nil {
					cur = &contract.ReconcileRun{CreatedAt: ts, Model: model}
				}
				st := ""
				if tr.IsError {
					st = "error"
				}
				cur.Steps = append(cur.Steps, contract.ReconcileStep{
					Key:      fmt.Sprintf("%s:tr:%d", rowKey, tri),
					Kind:     "tool_result",
					Ts:       ts,
					ToolName: toolNames[tr.ToolUseID],
					Status:   st,
					Result:   tr.Result,
				})
			}
			cleanPrompt := ""
			if inner, ok := unwrapClineXMLTag(rawPrompt, "task"); ok {
				cleanPrompt = inner
			} else if inner, ok := unwrapClineXMLTag(rawPrompt, "feedback"); ok {
				cleanPrompt = inner
			} else if !strings.HasPrefix(rawPrompt, "[") && !strings.HasPrefix(rawPrompt, "<environment_details>") && contract.HasHumanPrompt(rawPrompt) {
				cleanPrompt = rawPrompt
			}
			if cleanPrompt != "" {
				if cur != nil && (cur.Prompt != "" || len(cur.Steps) > 0) {
					cur.Finalized = true
					cur.FinalizedAt = ts
					runs = append(runs, *cur)
				}
				cur = &contract.ReconcileRun{
					Prompt:    cleanPrompt,
					CreatedAt: ts,
					Model:     model,
					Steps: []contract.ReconcileStep{
						{
							Key:  rowKey + ":prompt",
							Kind: "user_prompt",
							Ts:   ts,
							Text: cleanPrompt,
						},
					},
				}
				lastKilled = false
				pendingTools = 0
			}
		} else if role == "assistant" {
			if cur == nil {
				cur = &contract.ReconcileRun{CreatedAt: ts, Model: model}
			}
			pendingTools += appendClaudeAssistantSteps(cur, rowKey, ts, model, m.Content, toolNames, seenBlocks, nil)
		}
	}

	idleAfter := clineIdleAfter
	if pendingTools > 0 {
		idleAfter = clineBusyIdleAfter
	}
	idle = (pendingTools == 0 && now.Sub(modTime) >= clineIdleAfter) || now.Sub(modTime) >= idleAfter
	if cur != nil && (cur.Prompt != "" || len(cur.Steps) > 0) {
		if idle && !cur.Finalized {
			cur.Finalized = true
			cur.FinalizedAt = lastTs
		}
		runs = append(runs, *cur)
	}
	return runs, lastTs, idle, lastKilled
}
