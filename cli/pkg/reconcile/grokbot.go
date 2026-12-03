package reconcile

import (
	"context"
	"encoding/base32"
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

type grokRosterMeta struct {
	ID             string
	Title          string
	Name           string
	Description    string
	UpdatedAtMs    int64
	LastActivityMs int64
}

type grokCloudAgentInfo struct {
	BcID           string
	Status         string
	Name           string
	Prompt         string
	BranchName     string
	PrURL          string
	UpdatedAtMs    int64
	LastActivityMs int64
}

func defaultGrokBotPaths(opt Options) (persistDir, daemonJSON string) {
	home, _ := os.UserHomeDir()
	persistDir = strings.TrimSpace(opt.GrokBotDir)
	if persistDir == "" {
		if env, ok := os.LookupEnv("STEP23_GROKBOT_DIR"); ok {
			if !strings.EqualFold(strings.TrimSpace(env), "none") {
				persistDir = expandHome(env, home)
			}
		} else if home != "" && !opt.Hermetic {
			switch runtime.GOOS {
			case "darwin":
				persistDir = filepath.Join(home, "Library", "Application Support", "Grok Bot", "sand-client-persistence")
			case "windows":
				if appData := os.Getenv("APPDATA"); appData != "" {
					persistDir = filepath.Join(appData, "Grok Bot", "sand-client-persistence")
				}
			default:
				persistDir = filepath.Join(home, ".config", "Grok Bot", "sand-client-persistence")
			}
		}
	}
	// Accept either the parent "Grok Bot" directory or "sand-client-persistence" directly.
	if persistDir != "" {
		sub := filepath.Join(persistDir, "sand-client-persistence")
		if fi, err := os.Stat(sub); err == nil && fi.IsDir() {
			persistDir = sub
		}
	}

	if home != "" && !opt.Hermetic {
		daemonJSON = filepath.Join(home, ".grokbot", "local-exec-daemon.json")
	}
	if envD, ok := os.LookupEnv("STEP23_GROKBOT_DAEMON_JSON"); ok {
		daemonJSON = expandHome(envD, home)
	}
	return persistDir, daemonJSON
}

// decodeGrokBlobKey decodes a Grok Bot sand-client-persistence `<base32>.blob` filename
// into its logical slice key (e.g. `sand.client.slice.account.<acct>.transcript.replicas.<id>`).
func decodeGrokBlobKey(filename string) (string, bool) {
	if !strings.HasSuffix(strings.ToLower(filename), ".blob") {
		return "", false
	}
	stem := strings.ToUpper(strings.TrimSuffix(filename, filename[len(filename)-5:]))
	if stem == "" {
		return "", false
	}
	dec, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(stem)
	if err != nil {
		// Also tolerate padded base32 just in case.
		dec, err = base32.StdEncoding.DecodeString(stem)
		if err != nil {
			return "", false
		}
	}
	key := strings.TrimSpace(string(dec))
	if !strings.HasPrefix(key, "sand.client.slice.") {
		return "", false
	}
	return key, true
}

func collectGrokBotSessions(ctx context.Context, opt Options, cutoff time.Time, forcedConvIDs map[string]bool) ([]contract.ReconcileSession, bool) {
	persistDir, daemonJSON := defaultGrokBotPaths(opt)
	if persistDir == "" {
		return nil, false
	}
	entries, err := os.ReadDir(persistDir)
	if err != nil {
		return nil, false
	}

	cutoffMs := cutoff.UnixMilli()
	now := time.Now().UTC()
	inflightExec := readGrokDaemonInflight(daemonJSON, now)

	type transcriptBlob struct {
		convID  string
		path    string
		modTime time.Time
	}

	rosterByID := make(map[string]grokRosterMeta)
	cloudByID := make(map[string]grokCloudAgentInfo)
	var transcripts []transcriptBlob

	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		key, ok := decodeGrokBlobKey(ent.Name())
		if !ok {
			continue
		}
		fullPath := filepath.Join(persistDir, ent.Name())
		switch {
		case strings.HasSuffix(key, ".roster.last-roster"):
			parseGrokRosterBlob(fullPath, rosterByID)
		case strings.HasSuffix(key, ".cloud-agents.infos"):
			if fi, serr := ent.Info(); serr == nil && (fi.ModTime().After(cutoff) || len(forcedConvIDs) > 0) {
				parseGrokCloudAgentsBlob(fullPath, cloudByID)
			}
		case strings.Contains(key, ".transcript.replicas."):
			idx := strings.Index(key, ".transcript.replicas.")
			cid := strings.TrimSpace(key[idx+len(".transcript.replicas."):])
			if cid == "" {
				continue
			}
			fi, serr := ent.Info()
			if serr != nil {
				continue
			}
			transcripts = append(transcripts, transcriptBlob{
				convID:  cid,
				path:    fullPath,
				modTime: fi.ModTime(),
			})
		}
	}

	sort.Slice(transcripts, func(i, j int) bool {
		return transcripts[i].convID < transcripts[j].convID
	})

	parentForCloud := make(map[string]string)
	var out []contract.ReconcileSession

	for _, tb := range transcripts {
		if ctx.Err() != nil {
			break
		}
		rm := rosterByID[tb.convID]
		recentRoster := rm.UpdatedAtMs >= cutoffMs || rm.LastActivityMs >= cutoffMs
		if !tb.modTime.After(cutoff) && !recentRoster && !forcedConvIDs[tb.convID] {
			continue
		}
		sess, spawnedCloudIDs, ok := parseGrokTranscriptBlob(tb.path, tb.convID, tb.modTime, rm, inflightExec > 0, now)
		if !ok {
			continue
		}
		for _, bcID := range spawnedCloudIDs {
			parentForCloud[bcID] = sess.SessionID
		}
		out = append(out, sess)
	}

	// Emit linked background sessions for active/recent Grok-spawned Cloud Agents (`bc-...`).
	if len(cloudByID) > 0 {
		bcIDs := make([]string, 0, len(cloudByID))
		for bcID := range cloudByID {
			bcIDs = append(bcIDs, bcID)
		}
		sort.Strings(bcIDs)
		for _, bcID := range bcIDs {
			info := cloudByID[bcID]
			latestMs := info.UpdatedAtMs
			if info.LastActivityMs > latestMs {
				latestMs = info.LastActivityMs
			}
			if latestMs > 0 && latestMs < cutoffMs && !forcedConvIDs[bcID] {
				continue
			}
			stLow := strings.ToLower(strings.TrimSpace(info.Status))
			isRunning := stLow == "running" || stLow == "starting" || stLow == "in_progress" || stLow == "queued"
			if isRunning && latestMs > 0 && now.Sub(time.UnixMilli(latestMs)) > 45*time.Minute {
				isRunning = false
			}
			isKilled := stLow == "stopped" || stLow == "cancelled" || stLow == "canceled" || stLow == "aborted"
			ts := now.Format(time.RFC3339Nano)
			if latestMs > 0 {
				ts = time.UnixMilli(latestMs).UTC().Format(time.RFC3339Nano)
			}

			var runs []contract.ReconcileRun
			if strings.TrimSpace(info.Prompt) != "" {
				rr := contract.ReconcileRun{
					CorrelationID:  "grok-cloud-" + bcID,
					Prompt:         strings.TrimSpace(info.Prompt),
					CreatedAt:      ts,
					Finalized:      !isRunning,
					FinalizedAt:    ts,
					Killed:         isKilled,
					IsBackground:   true,
					BackgroundKind: "subagent",
					Steps: []contract.ReconcileStep{
						{
							Key:  bcID + ":prompt",
							Kind: "user_prompt",
							Ts:   ts,
							Text: strings.TrimSpace(info.Prompt),
						},
					},
				}
				if stLow == "error" || stLow == "failed" {
					rr.Outcome = contract.StepStatusError
					rr.Status = "ERROR"
				}
				runs = append(runs, rr)
			}

			cs := contract.ReconcileSession{
				Harness:           "grokbot",
				SessionID:         "grok-cloud-" + sanitizeClientID(bcID),
				ConversationID:    bcID,
				SessionTitle:      strings.TrimSpace(info.Name),
				AgentName:         "cloud-agent",
				GitBranch:         strings.TrimSpace(info.BranchName),
				ParentSessionID:   parentForCloud[bcID],
				IsBackground:      true,
				BackgroundKind:    "subagent",
				Killed:            isKilled,
				Idle:              !isRunning,
				IdleAt:            ts,
				CreateMissingRuns: len(runs) > 0,
				Runs:              runs,
			}
			out = append(out, cs)
		}
	}

	return out, true
}

func readGrokDaemonInflight(daemonJSON string, now time.Time) int {
	if daemonJSON == "" {
		return 0
	}
	fi, err := os.Stat(daemonJSON)
	if err != nil || now.Sub(fi.ModTime()) > 10*time.Minute {
		return 0
	}
	raw, err := os.ReadFile(daemonJSON)
	if err != nil {
		return 0
	}
	var d struct {
		InflightCount int `json:"inflightCount"`
	}
	if json.Unmarshal(raw, &d) != nil {
		return 0
	}
	return d.InflightCount
}

func parseGrokRosterBlob(path string, dst map[string]grokRosterMeta) {
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) == 0 {
		return
	}
	var env struct {
		Value struct {
			Rows []struct {
				ID             string `json:"id"`
				Title          string `json:"title"`
				Name           string `json:"name"`
				Description    string `json:"description"`
				UpdatedAt      any    `json:"updatedAt"`
				LastActivityAt any    `json:"lastActivityAt"`
			} `json:"rows"`
		} `json:"value"`
	}
	if json.Unmarshal(raw, &env) != nil {
		return
	}
	for _, r := range env.Value.Rows {
		id := strings.TrimSpace(r.ID)
		if id == "" {
			continue
		}
		dst[id] = grokRosterMeta{
			ID:             id,
			Title:          strings.TrimSpace(r.Title),
			Name:           strings.TrimSpace(r.Name),
			Description:    strings.TrimSpace(r.Description),
			UpdatedAtMs:    parseAnyEpochMs(r.UpdatedAt),
			LastActivityMs: parseAnyEpochMs(r.LastActivityAt),
		}
	}
}

func parseGrokCloudAgentsBlob(path string, dst map[string]grokCloudAgentInfo) {
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) == 0 {
		return
	}
	var env struct {
		Value struct {
			Entries []struct {
				BcID string `json:"bcId"`
				Info struct {
					BcID             string `json:"bcId"`
					Status           string `json:"status"`
					Name             string `json:"name"`
					Prompt           string `json:"prompt"`
					BranchName       string `json:"branchName"`
					PrURL            string `json:"prUrl"`
					UpdatedAtMs      int64  `json:"updatedAtMs"`
					LastActivityAtMs int64  `json:"lastActivityAtMs"`
				} `json:"info"`
			} `json:"entries"`
		} `json:"value"`
	}
	if json.Unmarshal(raw, &env) != nil {
		return
	}
	for _, e := range env.Value.Entries {
		bcID := firstNonEmpty(e.BcID, e.Info.BcID)
		if bcID == "" {
			continue
		}
		dst[bcID] = grokCloudAgentInfo{
			BcID:           bcID,
			Status:         strings.TrimSpace(e.Info.Status),
			Name:           strings.TrimSpace(e.Info.Name),
			Prompt:         strings.TrimSpace(e.Info.Prompt),
			BranchName:     strings.TrimSpace(e.Info.BranchName),
			PrURL:          strings.TrimSpace(e.Info.PrURL),
			UpdatedAtMs:    e.Info.UpdatedAtMs,
			LastActivityMs: e.Info.LastActivityAtMs,
		}
	}
}

func parseGrokTranscriptBlob(path, convID string, modTime time.Time, rm grokRosterMeta, hasInflightExec bool, now time.Time) (contract.ReconcileSession, []string, bool) {
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) == 0 {
		return contract.ReconcileSession{}, nil, false
	}
	type grokEntry struct {
		ID          string `json:"id"`
		Kind        string `json:"kind"`
		Seq         int64  `json:"seq"`
		TimestampMs int64  `json:"timestampMs"`
		RequestID   string `json:"requestId"`
		Role        string `json:"role"`
		Content     string `json:"content"`
		IsStreaming bool   `json:"isStreaming"`
		FromAgent   any    `json:"fromAgent"`
		Message     *struct {
			Type      string `json:"type"`
			Content   string `json:"content"`
			BcID      string `json:"bcId"`
			Name      string `json:"name"`
			Title     string `json:"title"`
			Command   string `json:"command"`
			Tool      string `json:"tool"`
			Role      string `json:"role"`
			FromAgent any    `json:"fromAgent"`
		} `json:"message"`
	}
	var env struct {
		Value struct {
			Entries []grokEntry `json:"entries"`
		} `json:"value"`
	}
	if json.Unmarshal(raw, &env) != nil || len(env.Value.Entries) == 0 {
		return contract.ReconcileSession{}, nil, false
	}

	entries := env.Value.Entries
	// Timestamp order decides which user prompt a reply belongs to. Seq is only
	// a tiebreaker, so a reply written later in the file but stamped earlier
	// still lands on the preceding prompt.
	sort.SliceStable(entries, func(i, j int) bool {
		ti, tj := entries[i].TimestampMs, entries[j].TimestampMs
		if ti != tj {
			if ti == 0 {
				return false
			}
			if tj == 0 {
				return true
			}
			return ti < tj
		}
		return entries[i].Seq < entries[j].Seq
	})

	var runs []contract.ReconcileRun
	var cur *contract.ReconcileRun
	seenReqPrompt := make(map[string]bool)
	var lastPromptText string
	var lastTs string
	var lastAssistantDone bool
	var lastStreaming bool
	var spawnedCloud []string

	for idx, e := range entries {
		ts := modTime.UTC().Format(time.RFC3339Nano)
		if e.TimestampMs > 0 {
			ts = time.UnixMilli(e.TimestampMs).UTC().Format(time.RFC3339Nano)
		}
		lastTs = ts
		entryKey := strings.TrimSpace(e.ID)
		if entryKey == "" {
			entryKey = fmt.Sprintf("grok:%d", idx)
		}
		kindLow := strings.ToLower(strings.TrimSpace(e.Kind))
		roleLow := strings.ToLower(strings.TrimSpace(e.Role))

		// Tool and cloud-agent cards stay on the current run. They are not prompts.
		if kindLow == "send-message" && e.Message != nil {
			mType := strings.ToLower(strings.TrimSpace(e.Message.Type))
			switch mType {
			case "cursor-agent":
				if cur == nil {
					cur = &contract.ReconcileRun{CreatedAt: ts}
				}
				bcID := strings.TrimSpace(e.Message.BcID)
				if bcID != "" {
					spawnedCloud = append(spawnedCloud, bcID)
				}
				cur.Steps = append(cur.Steps, contract.ReconcileStep{
					Key:      "grok:cloud:" + entryKey,
					Kind:     "subagent",
					Ts:       ts,
					ToolName: "cursor_cloud_agent",
					Text:     firstNonEmpty(e.Message.Title, e.Message.Name, e.Message.Content, bcID),
					Args:     stringifyAny(e.Message),
				})
				continue
			case "local-tool-permission", "widget":
				if cur == nil {
					cur = &contract.ReconcileRun{CreatedAt: ts}
				}
				tName := firstNonEmpty(e.Message.Tool, e.Message.Name, mType)
				cur.Steps = append(cur.Steps, contract.ReconcileStep{
					Key:      "grok:tool:" + entryKey,
					Kind:     "tool_call",
					Ts:       ts,
					ToolName: tName,
					Args:     firstNonEmpty(e.Message.Command, e.Message.Content, stringifyAny(e.Message)),
				})
				continue
			}
		}

		// Agent replies (role assistant, fromAgent, or a send the bot authored)
		// attach to the preceding user prompt. They never open a prompt run.
		msgRole, msgFrom := "", any(nil)
		if e.Message != nil {
			msgRole = e.Message.Role
			msgFrom = e.Message.FromAgent
		}
		if grokAgentSent(e.Role, e.FromAgent, msgRole, msgFrom) {
			text := strings.TrimSpace(e.Content)
			if text == "" && e.Message != nil {
				text = strings.TrimSpace(e.Message.Content)
			}
			lastStreaming = e.IsStreaming
			if text == "" {
				continue
			}
			reqID := strings.TrimSpace(e.RequestID)
			if reqID != "" && seenReqPrompt[reqID] {
				// The cache echoes the user send with the same request id.
				continue
			}
			if cur == nil {
				cur = &contract.ReconcileRun{CreatedAt: ts}
			}
			lastAssistantDone = !e.IsStreaming
			cur.Steps = append(cur.Steps, contract.ReconcileStep{
				Key:  "grok:resp:" + entryKey,
				Kind: "assistant_response",
				Ts:   ts,
				Text: text,
			})
			continue
		}

		// User prompt can appear as ('send-message', message.type == 'text') AND ('message', role == 'user').
		isUserSend := kindLow == "send-message" && e.Message != nil && (e.Message.Type == "" || e.Message.Type == "text") && strings.TrimSpace(e.Message.Content) != ""
		isUserMsg := kindLow == "message" && roleLow == "user" && strings.TrimSpace(e.Content) != ""

		if isUserSend || isUserMsg {
			prompt := strings.TrimSpace(e.Content)
			if isUserSend {
				prompt = strings.TrimSpace(e.Message.Content)
			}
			reqID := strings.TrimSpace(e.RequestID)
			if (reqID != "" && seenReqPrompt[reqID]) || (cur != nil && len(cur.Steps) == 1 && normalizePromptSimple(lastPromptText) == normalizePromptSimple(prompt)) {
				continue
			}
			if reqID != "" {
				seenReqPrompt[reqID] = true
			}
			lastPromptText = prompt

			if cur != nil {
				cur.Finalized = true
				cur.FinalizedAt = ts
				runs = append(runs, *cur)
			}
			corrKey := reqID
			if corrKey == "" {
				corrKey = entryKey
			}
			cur = &contract.ReconcileRun{
				CorrelationID: "grok-" + sanitizeClientID(convID) + "-" + sanitizeClientID(corrKey),
				Prompt:        prompt,
				CreatedAt:     ts,
			}
			cur.Steps = append(cur.Steps, contract.ReconcileStep{
				Key:  "grok:prompt:" + corrKey,
				Kind: "user_prompt",
				Ts:   ts,
				Text: prompt,
			})
			lastAssistantDone = false
			lastStreaming = false
			continue
		}
	}

	if cur == nil && len(runs) == 0 {
		return contract.ReconcileSession{}, nil, false
	}

	staleFile := now.Sub(modTime) > 5*time.Minute
	activelyRunning := (lastStreaming || (!lastAssistantDone && hasInflightExec)) && !staleFile
	idle := !activelyRunning && (lastAssistantDone || staleFile)

	if cur != nil {
		if idle {
			cur.Finalized = true
			cur.FinalizedAt = lastTs
		}
		runs = append(runs, *cur)
	}
	for i := range runs {
		if !contract.HasHumanPrompt(runs[i].Prompt) {
			runs[i].IsBackground = true
		}
	}

	title := firstNonEmpty(rm.Title, rm.Name)
	sess := contract.ReconcileSession{
		Harness:           "grokbot",
		SessionID:         "grok-agent-" + sanitizeClientID(convID),
		ConversationID:    convID,
		SessionTitle:      title,
		AgentName:         rm.Name,
		AgentRole:         rm.Description,
		Idle:              idle,
		IdleAt:            lastTs,
		CreateMissingRuns: true,
		Runs:              runs,
	}
	return sess, spawnedCloud, true
}

func grokFromAgent(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return strings.TrimSpace(x) != ""
	case float64:
		return x != 0
	case map[string]any:
		return len(x) > 0
	default:
		return true
	}
}

func grokAgentRole(role string) bool {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "assistant", "bot", "agent", "model":
		return true
	default:
		return false
	}
}

// grokAgentSent reports a chat-cache message the bot authored. Those become
// assistant_response moments on the preceding user prompt, never a new run.
func grokAgentSent(role string, fromAgent any, msgRole string, msgFrom any) bool {
	return grokFromAgent(fromAgent) || grokAgentRole(role) || grokFromAgent(msgFrom) || grokAgentRole(msgRole)
}

func parseAnyEpochMs(v any) int64 {
	switch x := v.(type) {
	case float64:
		if x > 1e12 {
			return int64(x)
		}
		if x > 1e9 {
			return int64(x * 1000)
		}
	case int64:
		if x > 1e12 {
			return x
		}
		if x > 1e9 {
			return x * 1000
		}
	case string:
		if t, ok := contract.ParseStepTime(strings.TrimSpace(x)); ok {
			return t.UnixMilli()
		}
	}
	return 0
}

func normalizePromptSimple(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.TrimSpace(s)
}
