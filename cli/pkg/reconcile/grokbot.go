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
	"strconv"
	"strings"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
)

const (
	// grokTurnFollowupWindow is the maximum gap between consecutive steps in a
	// single human-prompted turn when Grok Bot's Temporal workflow emits follow-up
	// send-message replies under a fresh requestId.
	grokTurnFollowupWindow = 15 * time.Minute
	// grokApprovalFollowupWindow groups an auto-review/permission card with the
	// bot's immediately following text status message even across requestIds.
	grokApprovalFollowupWindow = 2 * time.Minute
	// grokPendingReplyWindow bounds how long a newly submitted human prompt with
	// no bot reply yet stays live before auto-finalizing, so cancelled or failed
	// cloud turns do not linger in the live widget.
	grokPendingReplyWindow = 90 * time.Second
	// grokActiveInflightWindow caps streaming or local-exec liveness based on the
	// newest transcript entry timestamp (never the blob file mtime).
	grokActiveInflightWindow = 5 * time.Minute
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
		sess, spawnedCloudIDs, lastEntryTime, ok := parseGrokTranscriptBlob(tb.path, tb.convID, tb.modTime, rm, inflightExec > 0, now)
		if !ok {
			continue
		}
		// Grok Bot rewrites untouched older transcript blobs whenever the desktop client
		// syncs or renders a conversation. Skip stale conversations unless they have an
		// open server run (forcedConvIDs) or recent roster activity.
		if !forcedConvIDs[tb.convID] && !recentRoster && !lastEntryTime.IsZero() && lastEntryTime.Before(cutoff) {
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
		meta := grokRosterMeta{
			ID:             id,
			Title:          strings.TrimSpace(r.Title),
			Name:           strings.TrimSpace(r.Name),
			Description:    strings.TrimSpace(r.Description),
			UpdatedAtMs:    parseAnyEpochMs(r.UpdatedAt),
			LastActivityMs: parseAnyEpochMs(r.LastActivityAt),
		}
		if prev, exists := dst[id]; exists {
			prevMax := maxInt64(prev.UpdatedAtMs, prev.LastActivityMs)
			nextMax := maxInt64(meta.UpdatedAtMs, meta.LastActivityMs)
			if prevMax > nextMax {
				continue
			}
		}
		dst[id] = meta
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

type grokTranscriptEntry struct {
	ID             string `json:"id"`
	Kind           string `json:"kind"`
	Seq            int64  `json:"seq"`
	TimestampMs    int64  `json:"timestampMs"`
	RequestID      string `json:"requestId"`
	ClientNonce    string `json:"clientNonce"`
	Role           string `json:"role"`
	Content        string `json:"content"`
	Text           string `json:"text"`
	IsStreaming    bool   `json:"isStreaming"`
	FromAgent      any    `json:"fromAgent"`
	ToAgent        any    `json:"toAgent"`
	CloudAgentWake any    `json:"cloudAgentWake"`
	Suppressed     any    `json:"suppressed"`
	RespondedValue any    `json:"respondedValue"`
	WidgetSkipped  any    `json:"widgetSkipped"`
	SecretProvided any    `json:"secretProvided"`
	FormResolution any    `json:"formResolution"`
	BoxRequestID   string `json:"boxRequestId"`
	BoxInstruction string `json:"boxInstruction"`
	BoxReason      string `json:"boxReason"`
	BoxResolution  any    `json:"boxResolution"`
	FileName       string `json:"file_name"`
	FilePath       string `json:"file_path"`
	Event          *struct {
		Type           string `json:"type"`
		Action         string `json:"action"`
		AutomationID   string `json:"automationId"`
		AutomationName string `json:"automationName"`
	} `json:"event"`
	Message *struct {
		Type       string `json:"type"`
		Content    string `json:"content"`
		BcID       string `json:"bcId"`
		Name       string `json:"name"`
		Title      string `json:"title"`
		Command    string `json:"command"`
		Tool       string `json:"tool"`
		Role       string `json:"role"`
		FromAgent  any    `json:"fromAgent"`
		FileName   string `json:"file_name"`
		Alt        string `json:"alt"`
		URL        string `json:"url"`
		Connector  string `json:"connector"`
		ServerID   string `json:"serverId"`
		Variant    string `json:"variant"`
		Ask        *struct {
			RequestID string `json:"requestId"`
			Action    string `json:"action"`
			Target    string `json:"target"`
			MachineID string `json:"machineId"`
			Status    string `json:"status"`
		} `json:"ask"`
		Approval *struct {
			RequestID   string `json:"requestId"`
			Surface     string `json:"surface"`
			Summary     string `json:"summary"`
			Reason      string `json:"reason"`
			Status      string `json:"status"`
			Command     string `json:"command"`
			SummaryCopy *struct {
				Kind   string         `json:"kind"`
				Params map[string]any `json:"params"`
			} `json:"summaryCopy"`
		} `json:"approval"`
		Permission *struct {
			ToolID       string `json:"toolId"`
			MachineID    string `json:"machineId"`
			MachineLabel string `json:"machineLabel"`
			Status       string `json:"status"`
		} `json:"permission"`
		Widget *struct {
			Prompt   string `json:"prompt"`
			HelpText string `json:"helpText"`
			Options  []struct {
				Label string `json:"label"`
				Value string `json:"value"`
			} `json:"options"`
		} `json:"widget"`
		SecretRequest *struct {
			Label       string `json:"label"`
			Description string `json:"description"`
			Target      *struct {
				Kind string `json:"kind"`
				Name string `json:"name"`
			} `json:"target"`
		} `json:"secretRequest"`
		FormRequest *struct {
			Title   string   `json:"title"`
			Reason  string   `json:"reason"`
			Domains []string `json:"domains"`
		} `json:"formRequest"`
		Draft *struct {
			From    string   `json:"from"`
			To      []string `json:"to"`
			Subject string   `json:"subject"`
		} `json:"draft"`
	} `json:"message"`
}

func parseGrokTranscriptBlob(path, convID string, modTime time.Time, rm grokRosterMeta, hasInflightExec bool, now time.Time) (contract.ReconcileSession, []string, time.Time, bool) {
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) == 0 {
		return contract.ReconcileSession{}, nil, time.Time{}, false
	}
	var env struct {
		Value struct {
			Entries []json.RawMessage `json:"entries"`
		} `json:"value"`
	}
	if json.Unmarshal(raw, &env) != nil || len(env.Value.Entries) == 0 {
		return contract.ReconcileSession{}, nil, time.Time{}, false
	}

	entries := make([]grokTranscriptEntry, 0, len(env.Value.Entries))
	for _, item := range env.Value.Entries {
		var ge grokTranscriptEntry
		if json.Unmarshal(item, &ge) == nil {
			entries = append(entries, ge)
		}
	}
	if len(entries) == 0 {
		return contract.ReconcileSession{}, nil, time.Time{}, false
	}
	// Timestamp order decides which user prompt a reply belongs to. When a user
	// attachment (t<N>ua0) and its prompt (t<N>u) share the same timestamp or are
	// stamped within 1s, place the user prompt first so the attachment lands on
	// that turn instead of the previous one.
	sort.SliceStable(entries, func(i, j int) bool {
		ti, tj := entries[i].TimestampMs, entries[j].TimestampMs
		if ti != tj {
			if ti == 0 {
				return false
			}
			if tj == 0 {
				return true
			}
			if absInt64(ti-tj) <= 1000 {
				tnI, okI := grokTurnNumber(entries[i].ID)
				tnJ, okJ := grokTurnNumber(entries[j].ID)
				if okI && okJ && tnI == tnJ {
					ki := strings.ToLower(strings.TrimSpace(entries[i].Kind))
					kj := strings.ToLower(strings.TrimSpace(entries[j].Kind))
					if ki == "message" && kj == "user-attachment" {
						return true
					}
					if ki == "user-attachment" && kj == "message" {
						return false
					}
				}
			}
			return ti < tj
		}
		ki := strings.ToLower(strings.TrimSpace(entries[i].Kind))
		kj := strings.ToLower(strings.TrimSpace(entries[j].Kind))
		if ki == "message" && kj == "user-attachment" {
			return true
		}
		if ki == "user-attachment" && kj == "message" {
			return false
		}
		return entries[i].Seq < entries[j].Seq
	})

	var runs []contract.ReconcileRun
	var cur *contract.ReconcileRun
	var curReqID string
	var curTurnNum int = -1
	var curLastTs string
	var curLastTsMs int64
	var curIsHuman bool
	var curIsAutonomous bool
	var curHasOnlyActions bool

	seenReqPrompt := make(map[string]bool)
	var lastPromptText string
	var lastEntryMs int64
	var lastAssistantDone bool
	var lastStreaming bool
	var spawnedCloud []string

	closeCur := func() {
		if cur == nil {
			return
		}
		finTs := curLastTs
		if finTs == "" {
			finTs = cur.CreatedAt
		}
		cur.Finalized = true
		cur.FinalizedAt = finTs
		cur.LastActivityAt = finTs
		runs = append(runs, *cur)
		cur = nil
		curReqID = ""
		curTurnNum = -1
		curLastTs = ""
		curLastTsMs = 0
		curIsHuman = false
		curIsAutonomous = false
		curHasOnlyActions = false
	}

	touchCur := func(ts string, tsMs int64) {
		if ts != "" {
			curLastTs = ts
		}
		if tsMs > curLastTsMs {
			curLastTsMs = tsMs
		}
	}

	openBackgroundRun := func(corrKey, prompt, bgKind, ts string, tsMs int64, reqID string, turnNum int, autonomous, onlyActions bool) {
		closeCur()
		cur = &contract.ReconcileRun{
			CorrelationID:  "grok-" + sanitizeClientID(convID) + "-" + sanitizeClientID(corrKey),
			Prompt:         strings.TrimSpace(prompt),
			CreatedAt:      ts,
			IsBackground:   true,
			BackgroundKind: bgKind,
		}
		curReqID = reqID
		curTurnNum = turnNum
		curIsHuman = false
		curIsAutonomous = autonomous
		curHasOnlyActions = onlyActions
		touchCur(ts, tsMs)
	}

	shouldAttachBotEntry := func(entryTurn int, reqID string, tsMs int64) bool {
		if cur == nil {
			return false
		}
		if reqID != "" && curReqID != "" && reqID == curReqID {
			return true
		}
		if curHasOnlyActions {
			if tsMs == 0 || curLastTsMs == 0 || tsMs-curLastTsMs <= int64(grokApprovalFollowupWindow/time.Millisecond) {
				return true
			}
		}
		if curIsHuman || !curIsAutonomous {
			if entryTurn >= 0 && curTurnNum >= 0 && entryTurn != curTurnNum {
				return false
			}
			if tsMs == 0 || curLastTsMs == 0 || tsMs-curLastTsMs <= int64(grokTurnFollowupWindow/time.Millisecond) {
				return true
			}
		}
		return false
	}

	for idx, e := range entries {
		ts := modTime.UTC().Format(time.RFC3339Nano)
		if e.TimestampMs > 0 {
			ts = time.UnixMilli(e.TimestampMs).UTC().Format(time.RFC3339Nano)
			if e.TimestampMs > lastEntryMs {
				lastEntryMs = e.TimestampMs
			}
		}
		entryKey := strings.TrimSpace(e.ID)
		if entryKey == "" {
			entryKey = fmt.Sprintf("grok:%d", idx)
		}
		kindLow := strings.ToLower(strings.TrimSpace(e.Kind))
		roleLow := strings.ToLower(strings.TrimSpace(e.Role))
		reqID := strings.TrimSpace(e.RequestID)
		entryTurn, hasTurnNum := grokTurnNumber(entryKey)
		if !hasTurnNum {
			entryTurn = -1
		}
		corrKey := reqID
		if corrKey == "" {
			corrKey = entryKey
		}

		// 1. User attachment (e.g. pasted screenshot attached to a user turn).
		if kindLow == "user-attachment" {
			name := firstNonEmpty(e.FileName, filepath.Base(e.FilePath))
			if cur != nil && name != "" {
				cur.Steps = append(cur.Steps, contract.ReconcileStep{
					Key:      "grok:uattach:" + entryKey,
					Kind:     "tool_call",
					Ts:       ts,
					ToolName: "user_attachment",
					Args:     name,
					Status:   "ok",
				})
				touchCur(ts, e.TimestampMs)
			}
			continue
		}

		// 2. System events (e.g. automation-changed created/updated).
		if kindLow == "event" && e.Event != nil {
			evType := firstNonEmpty(e.Event.Type, "event")
			evTarget := firstNonEmpty(e.Event.AutomationName, e.Event.AutomationID)
			evArgs := strings.TrimSpace(strings.TrimPrefix(e.Event.Action+": "+evTarget, ": "))
			if !shouldAttachBotEntry(entryTurn, reqID, e.TimestampMs) {
				openBackgroundRun(corrKey, firstNonEmpty(evArgs, evType), "background", ts, e.TimestampMs, reqID, -1, true, true)
			}
			cur.Steps = append(cur.Steps, contract.ReconcileStep{
				Key:      "grok:event:" + entryKey,
				Kind:     "tool_call",
				Ts:       ts,
				ToolName: grokSanitizeToolName(evType),
				Args:     evArgs,
				Status:   "ok",
			})
			touchCur(ts, e.TimestampMs)
			lastAssistantDone = true
			lastStreaming = false
			continue
		}

		// 3. System notices (e.g. "A background task was stopped after 50 minutes...").
		if kindLow == "notice" {
			txt := strings.TrimSpace(firstNonEmpty(e.Text, e.Content))
			if txt == "" {
				continue
			}
			if !shouldAttachBotEntry(entryTurn, reqID, e.TimestampMs) {
				openBackgroundRun(corrKey, txt, "background", ts, e.TimestampMs, reqID, -1, true, false)
			}
			status := ""
			lowTxt := strings.ToLower(txt)
			if strings.Contains(lowTxt, "stopped") || strings.Contains(lowTxt, "hang") || strings.Contains(lowTxt, "failed") || strings.Contains(lowTxt, "error") {
				status = "error"
			}
			cur.Steps = append(cur.Steps, contract.ReconcileStep{
				Key:    "grok:notice:" + entryKey,
				Kind:   "assistant_response",
				Ts:     ts,
				Text:   txt,
				Status: status,
			})
			touchCur(ts, e.TimestampMs)
			lastAssistantDone = true
			lastStreaming = false
			continue
		}

		// 4. Bot-authored `send-message` entries (text replies, permission/approval
		// cards, widgets, cloud-agent spawns, forms, drafts, connectors, attachments).
		// In Grok Bot's sand-client-persistence schema, `send-message` is ALWAYS
		// emitted by the bot, never by the human user.
		if kindLow == "send-message" && e.Message != nil {
			mType := strings.ToLower(strings.TrimSpace(e.Message.Type))
			bgKind := "background"
			if grokIsBackgroundID(entryKey) || (curIsHuman && cur != nil && e.TimestampMs > 0 && curLastTsMs > 0 && e.TimestampMs-curLastTsMs > int64(grokTurnFollowupWindow/time.Millisecond)) {
				bgKind = "schedule"
			}
			switch mType {
			case "cursor-agent":
				bcID := strings.TrimSpace(e.Message.BcID)
				if bcID != "" {
					spawnedCloud = append(spawnedCloud, bcID)
				}
				label := firstNonEmpty(e.Message.Title, e.Message.Name, e.Message.Content, bcID)
				if !shouldAttachBotEntry(entryTurn, reqID, e.TimestampMs) {
					openBackgroundRun(corrKey, label, "subagent", ts, e.TimestampMs, reqID, -1, true, true)
				}
				cur.Steps = append(cur.Steps, contract.ReconcileStep{
					Key:      "grok:cloud:" + entryKey,
					Kind:     "subagent",
					Ts:       ts,
					ToolName: "cursor_cloud_agent",
					Text:     label,
					Args:     firstNonEmpty(bcID, stringifyAny(e.Message)),
				})
				touchCur(ts, e.TimestampMs)
				lastAssistantDone = !e.IsStreaming
				lastStreaming = e.IsStreaming
				continue

			case "local-tool-permission":
				action := ""
				target := ""
				rawStatus := ""
				if e.Message.Ask != nil {
					action = strings.TrimSpace(e.Message.Ask.Action)
					target = strings.TrimSpace(e.Message.Ask.Target)
					rawStatus = strings.TrimSpace(e.Message.Ask.Status)
				}
				tName := grokLocalActionToolName(firstNonEmpty(action, e.Message.Tool, e.Message.Name))
				args := firstNonEmpty(target, e.Message.Command, e.Message.Content)
				if !shouldAttachBotEntry(entryTurn, reqID, e.TimestampMs) {
					openBackgroundRun(corrKey, firstNonEmpty(args, tName), bgKind, ts, e.TimestampMs, reqID, -1, true, true)
				}
				cur.Steps = append(cur.Steps, contract.ReconcileStep{
					Key:      "grok:tool:" + entryKey,
					Kind:     "tool_call",
					Ts:       ts,
					ToolName: tName,
					Args:     args,
					Result:   rawStatus,
					Status:   grokStatusNormalize(rawStatus),
				})
				touchCur(ts, e.TimestampMs)
				lastAssistantDone = !e.IsStreaming
				lastStreaming = e.IsStreaming
				continue

			case "auto-review-approval":
				surface := ""
				summary := ""
				command := ""
				rawStatus := ""
				reason := ""
				var params map[string]any
				if e.Message.Approval != nil {
					surface = e.Message.Approval.Surface
					summary = strings.TrimSpace(e.Message.Approval.Summary)
					command = strings.TrimSpace(e.Message.Approval.Command)
					rawStatus = strings.TrimSpace(e.Message.Approval.Status)
					reason = strings.TrimSpace(e.Message.Approval.Reason)
					if e.Message.Approval.SummaryCopy != nil {
						params = e.Message.Approval.SummaryCopy.Params
					}
				}
				tName := grokApprovalToolName(surface, params)
				args := firstNonEmpty(command, summary, e.Message.Content)
				if !shouldAttachBotEntry(entryTurn, reqID, e.TimestampMs) {
					openBackgroundRun(corrKey, firstNonEmpty(summary, tName), bgKind, ts, e.TimestampMs, reqID, -1, true, true)
				}
				cur.Steps = append(cur.Steps, contract.ReconcileStep{
					Key:      "grok:approval:" + entryKey,
					Kind:     "tool_call",
					Ts:       ts,
					ToolName: tName,
					Text:     summary,
					Args:     args,
					Result:   firstNonEmpty(rawStatus, reason),
					Status:   grokStatusNormalize(rawStatus),
				})
				touchCur(ts, e.TimestampMs)
				lastAssistantDone = !e.IsStreaming
				lastStreaming = e.IsStreaming
				continue

			case "mobile-tool-permission":
				toolID := ""
				machine := ""
				rawStatus := ""
				if e.Message.Permission != nil {
					toolID = strings.TrimSpace(e.Message.Permission.ToolID)
					machine = strings.TrimSpace(e.Message.Permission.MachineLabel)
					rawStatus = strings.TrimSpace(e.Message.Permission.Status)
				}
				tName := grokSanitizeToolName(firstNonEmpty(toolID, e.Message.Title, "device_tool"))
				args := firstNonEmpty(machine, e.Message.Title)
				if !shouldAttachBotEntry(entryTurn, reqID, e.TimestampMs) {
					openBackgroundRun(corrKey, firstNonEmpty(e.Message.Title, tName), bgKind, ts, e.TimestampMs, reqID, -1, true, true)
				}
				cur.Steps = append(cur.Steps, contract.ReconcileStep{
					Key:      "grok:perm:" + entryKey,
					Kind:     "tool_call",
					Ts:       ts,
					ToolName: tName,
					Args:     args,
					Result:   rawStatus,
					Status:   grokStatusNormalize(rawStatus),
				})
				touchCur(ts, e.TimestampMs)
				lastAssistantDone = !e.IsStreaming
				lastStreaming = e.IsStreaming
				continue

			case "widget":
				promptTxt := ""
				if e.Message.Widget != nil {
					promptTxt = strings.TrimSpace(e.Message.Widget.Prompt)
				}
				promptTxt = firstNonEmpty(promptTxt, e.Message.Title, e.Message.Content)
				resTxt := stringifyAny(e.RespondedValue)
				status := ""
				if resTxt != "" {
					status = "ok"
				} else if grokFromAgent(e.WidgetSkipped) {
					resTxt = "skipped"
					status = "ok"
				}
				if !shouldAttachBotEntry(entryTurn, reqID, e.TimestampMs) {
					openBackgroundRun(corrKey, firstNonEmpty(promptTxt, "Ask user widget"), bgKind, ts, e.TimestampMs, reqID, -1, true, true)
				}
				cur.Steps = append(cur.Steps, contract.ReconcileStep{
					Key:      "grok:tool:" + entryKey,
					Kind:     "tool_call",
					Ts:       ts,
					ToolName: "ask_user_widget",
					Args:     promptTxt,
					Result:   resTxt,
					Status:   status,
				})
				touchCur(ts, e.TimestampMs)
				lastAssistantDone = !e.IsStreaming
				lastStreaming = e.IsStreaming
				continue

			case "connector":
				connName := strings.TrimSpace(e.Message.Connector)
				args := firstNonEmpty(connName, e.Message.ServerID)
				if v := strings.TrimSpace(e.Message.Variant); v != "" && args != "" {
					args = v + " " + args
				}
				if !shouldAttachBotEntry(entryTurn, reqID, e.TimestampMs) {
					openBackgroundRun(corrKey, firstNonEmpty(args, "connector"), bgKind, ts, e.TimestampMs, reqID, -1, true, true)
				}
				cur.Steps = append(cur.Steps, contract.ReconcileStep{
					Key:      "grok:connector:" + entryKey,
					Kind:     "tool_call",
					Ts:       ts,
					ToolName: "connector",
					Args:     args,
					Status:   "ok",
				})
				touchCur(ts, e.TimestampMs)
				lastAssistantDone = !e.IsStreaming
				lastStreaming = e.IsStreaming
				continue

			case "email-draft":
				args := ""
				if e.Message.Draft != nil {
					var parts []string
					if len(e.Message.Draft.To) > 0 {
						parts = append(parts, "To: "+strings.Join(e.Message.Draft.To, ", "))
					}
					if s := strings.TrimSpace(e.Message.Draft.Subject); s != "" {
						parts = append(parts, "Subject: "+s)
					}
					args = strings.Join(parts, " | ")
				}
				if !shouldAttachBotEntry(entryTurn, reqID, e.TimestampMs) {
					openBackgroundRun(corrKey, firstNonEmpty(args, "Email draft"), bgKind, ts, e.TimestampMs, reqID, -1, true, true)
				}
				cur.Steps = append(cur.Steps, contract.ReconcileStep{
					Key:      "grok:email:" + entryKey,
					Kind:     "tool_call",
					Ts:       ts,
					ToolName: "email_draft",
					Args:     args,
					Status:   "ok",
				})
				touchCur(ts, e.TimestampMs)
				lastAssistantDone = !e.IsStreaming
				lastStreaming = e.IsStreaming
				continue

			case "secret-request":
				// Record only the label / target env var name (never secret values).
				args := ""
				if e.Message.SecretRequest != nil {
					targetName := ""
					if e.Message.SecretRequest.Target != nil {
						targetName = strings.TrimSpace(e.Message.SecretRequest.Target.Name)
					}
					args = firstNonEmpty(e.Message.SecretRequest.Label, targetName)
					if targetName != "" && args != targetName {
						args += " (" + targetName + ")"
					}
				}
				resTxt := ""
				status := ""
				if grokFromAgent(e.SecretProvided) {
					resTxt = "provided"
					status = "ok"
				}
				if !shouldAttachBotEntry(entryTurn, reqID, e.TimestampMs) {
					openBackgroundRun(corrKey, firstNonEmpty(args, "Secret request"), bgKind, ts, e.TimestampMs, reqID, -1, true, true)
				}
				cur.Steps = append(cur.Steps, contract.ReconcileStep{
					Key:      "grok:secret:" + entryKey,
					Kind:     "tool_call",
					Ts:       ts,
					ToolName: "secret_request",
					Args:     args,
					Result:   resTxt,
					Status:   status,
				})
				touchCur(ts, e.TimestampMs)
				lastAssistantDone = !e.IsStreaming
				lastStreaming = e.IsStreaming
				continue

			case "user-form":
				// Record only the form title / domain metadata (never field values).
				args := ""
				if e.Message.FormRequest != nil {
					args = strings.TrimSpace(e.Message.FormRequest.Title)
					if len(e.Message.FormRequest.Domains) > 0 {
						doms := strings.Join(e.Message.FormRequest.Domains, ", ")
						if args == "" {
							args = doms
						} else {
							args += " (" + doms + ")"
						}
					}
				}
				resTxt := stringifyAny(e.FormResolution)
				if !shouldAttachBotEntry(entryTurn, reqID, e.TimestampMs) {
					openBackgroundRun(corrKey, firstNonEmpty(args, "User form"), bgKind, ts, e.TimestampMs, reqID, -1, true, true)
				}
				cur.Steps = append(cur.Steps, contract.ReconcileStep{
					Key:      "grok:form:" + entryKey,
					Kind:     "tool_call",
					Ts:       ts,
					ToolName: "user_form",
					Args:     args,
					Result:   resTxt,
					Status:   grokStatusNormalize(resTxt),
				})
				touchCur(ts, e.TimestampMs)
				lastAssistantDone = !e.IsStreaming
				lastStreaming = e.IsStreaming
				continue

			case "attachment":
				args := firstNonEmpty(e.Message.FileName, e.Message.Alt, e.Message.URL)
				if !shouldAttachBotEntry(entryTurn, reqID, e.TimestampMs) {
					openBackgroundRun(corrKey, firstNonEmpty(args, "Attachment"), bgKind, ts, e.TimestampMs, reqID, -1, true, true)
				}
				cur.Steps = append(cur.Steps, contract.ReconcileStep{
					Key:      "grok:attach:" + entryKey,
					Kind:     "tool_call",
					Ts:       ts,
					ToolName: "attachment",
					Args:     args,
					Status:   "ok",
				})
				touchCur(ts, e.TimestampMs)
				lastAssistantDone = !e.IsStreaming
				lastStreaming = e.IsStreaming
				continue

			default:
				// Text message (type == "text" or "") authored by the bot.
				text := strings.TrimSpace(firstNonEmpty(e.Message.Content, e.Content))
				lastStreaming = e.IsStreaming
				if text == "" {
					continue
				}
				if !shouldAttachBotEntry(entryTurn, reqID, e.TimestampMs) {
					openBackgroundRun(corrKey, text, bgKind, ts, e.TimestampMs, reqID, -1, true, false)
				} else if cur.Prompt == "" {
					cur.Prompt = text
				}
				if strings.TrimSpace(e.BoxRequestID) != "" {
					boxRes := stringifyAny(e.BoxResolution)
					cur.Steps = append(cur.Steps, contract.ReconcileStep{
						Key:      "grok:box:" + entryKey,
						Kind:     "tool_call",
						Ts:       ts,
						ToolName: "box_handoff",
						Args:     firstNonEmpty(e.BoxInstruction, text),
						Result:   boxRes,
						Status:   grokStatusNormalize(boxRes),
					})
				}
				cur.Steps = append(cur.Steps, contract.ReconcileStep{
					Key:  "grok:resp:" + entryKey,
					Kind: "assistant_response",
					Ts:   ts,
					Text: text,
				})
				curHasOnlyActions = false
				touchCur(ts, e.TimestampMs)
				lastAssistantDone = !e.IsStreaming
				continue
			}
		}

		// 5. Outbound assistant messages (role == assistant/bot/agent/model, e.g.
		// agent-outbound-* delegating to another Grok agent or cloud agent).
		if kindLow == "message" && grokAgentRole(roleLow) {
			text := strings.TrimSpace(e.Content)
			lastStreaming = e.IsStreaming
			if text == "" {
				continue
			}
			toName := grokAgentName(e.ToAgent)
			if !shouldAttachBotEntry(entryTurn, reqID, e.TimestampMs) {
				title := text
				if toName != "" {
					title = "[To " + toName + "] " + text
				}
				openBackgroundRun(corrKey, title, "subagent", ts, e.TimestampMs, reqID, -1, true, toName != "")
			}
			if toName != "" {
				cur.Steps = append(cur.Steps, contract.ReconcileStep{
					Key:      "grok:agentout:" + entryKey,
					Kind:     "subagent",
					Ts:       ts,
					ToolName: "send_agent_message",
					Args:     toName,
					Text:     text,
				})
			} else {
				cur.Steps = append(cur.Steps, contract.ReconcileStep{
					Key:  "grok:resp:" + entryKey,
					Kind: "assistant_response",
					Ts:   ts,
					Text: text,
				})
				curHasOnlyActions = false
			}
			touchCur(ts, e.TimestampMs)
			lastAssistantDone = !e.IsStreaming
			continue
		}

		// 6. Inbound agent-to-agent prompt or cloud-agent wakeup
		// (`kind == "message", role == "user", fromAgent != nil`).
		if kindLow == "message" && roleLow == "user" && grokFromAgent(e.FromAgent) {
			text := strings.TrimSpace(e.Content)
			if text == "" {
				continue
			}
			// Ignore cache echoes of the current human user prompt sharing the same requestId.
			if reqID != "" && seenReqPrompt[reqID] && normalizePromptSimple(text) == normalizePromptSimple(lastPromptText) {
				continue
			}
			fromName := grokAgentName(e.FromAgent)
			title := text
			if fromName != "" {
				title = "[" + fromName + "] " + text
			}
			toolName := "agent_message"
			if grokFromAgent(e.CloudAgentWake) {
				toolName = "cloud_agent_wakeup"
			} else if strings.TrimSpace(e.ClientNonce) != "" {
				toolName = "agent_prompt"
			}
			// Asynchronous wakeups (`agent-inbound-*`, no clientNonce) attach to an
			// actively matching requestId or fresh human turn; otherwise they open
			// their own background subagent run. Delegated prompts with clientNonce
			// (`t<N>u` from another agent) always open a background subagent run.
			attachExisting := strings.TrimSpace(e.ClientNonce) == "" && cur != nil &&
				((reqID != "" && reqID == curReqID) ||
					(curIsHuman && e.TimestampMs > 0 && curLastTsMs > 0 && e.TimestampMs-curLastTsMs <= int64(5*time.Minute/time.Millisecond)))
			if !attachExisting {
				isAuto := strings.TrimSpace(e.ClientNonce) == ""
				openBackgroundRun(corrKey, title, "subagent", ts, e.TimestampMs, reqID, entryTurn, isAuto, true)
			}
			cur.Steps = append(cur.Steps, contract.ReconcileStep{
				Key:      "grok:in:" + entryKey,
				Kind:     "subagent",
				Ts:       ts,
				ToolName: toolName,
				Args:     fromName,
				Text:     text,
			})
			touchCur(ts, e.TimestampMs)
			// Background/agent wakeups never hold the live widget open on their own.
			lastAssistantDone = true
			lastStreaming = false
			continue
		}

		// 7. Human user prompt (`kind == "message", role == "user", fromAgent == nil`).
		if kindLow == "message" && roleLow == "user" && strings.TrimSpace(e.Content) != "" {
			prompt := strings.TrimSpace(e.Content)
			if (reqID != "" && seenReqPrompt[reqID]) ||
				(cur != nil && curIsHuman && len(cur.Steps) == 1 && normalizePromptSimple(lastPromptText) == normalizePromptSimple(prompt)) {
				continue
			}
			if reqID != "" {
				seenReqPrompt[reqID] = true
			}
			lastPromptText = prompt

			closeCur()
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
			curReqID = reqID
			curTurnNum = entryTurn
			curIsHuman = true
			curIsAutonomous = false
			curHasOnlyActions = false
			touchCur(ts, e.TimestampMs)
			lastAssistantDone = false
			lastStreaming = false
			continue
		}
	}

	if cur == nil && len(runs) == 0 {
		return contract.ReconcileSession{}, nil, time.Time{}, false
	}

	var lastEntryTime time.Time
	if lastEntryMs > 0 {
		lastEntryTime = time.UnixMilli(lastEntryMs).UTC()
	}
	refTime := lastEntryTime
	if refTime.IsZero() {
		refTime = modTime
	}
	entryAge := now.Sub(refTime)
	if entryAge < 0 {
		entryAge = 0
	}

	freshStreaming := lastStreaming && entryAge <= grokActiveInflightWindow
	freshAwaitingReply := !lastAssistantDone && cur != nil && curIsHuman &&
		(entryAge <= grokPendingReplyWindow || (hasInflightExec && entryAge <= grokActiveInflightWindow))
	activelyRunning := freshStreaming || freshAwaitingReply
	idle := !activelyRunning

	idleAt := curLastTs
	if cur != nil {
		if curLastTs != "" {
			cur.LastActivityAt = curLastTs
		}
		if idle {
			cur.Finalized = true
			cur.FinalizedAt = firstNonEmpty(curLastTs, cur.CreatedAt)
		}
		runs = append(runs, *cur)
	}
	if idleAt == "" && len(runs) > 0 {
		lastRun := runs[len(runs)-1]
		idleAt = firstNonEmpty(lastRun.FinalizedAt, lastRun.LastActivityAt, lastRun.CreatedAt)
	}
	for i := range runs {
		if !runs[i].IsBackground && !contract.HasHumanPrompt(runs[i].Prompt) {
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
		IdleAt:            idleAt,
		CreateMissingRuns: true,
		Runs:              runs,
	}
	return sess, spawnedCloud, lastEntryTime, true
}

func grokTurnNumber(id string) (int, bool) {
	s := strings.ToLower(strings.TrimSpace(id))
	if len(s) < 3 || s[0] != 't' || s[1] < '0' || s[1] > '9' {
		return -1, false
	}
	i := 1
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i >= len(s) {
		return -1, false
	}
	rest := s[i:]
	if rest != "u" && !strings.HasPrefix(rest, "s") && !strings.HasPrefix(rest, "ua") {
		return -1, false
	}
	n, err := strconv.Atoi(s[1:i])
	if err != nil {
		return -1, false
	}
	return n, true
}

func grokIsBackgroundID(id string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(id)), "tbs")
}

func grokAgentName(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case map[string]any:
		return firstNonEmpty(strField(x, "name"), strField(x, "title"), strField(x, "id"))
	default:
		return ""
	}
}

func grokSanitizeToolName(raw string) string {
	raw = strings.ToLower(strings.TrimSpace(raw))
	if raw == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == ':' {
			b.WriteRune(r)
		} else if r == '-' || r == ' ' || r == '.' || r == '/' {
			b.WriteByte('_')
		}
	}
	return strings.Trim(b.String(), "_:")
}

func grokLocalActionToolName(action string) string {
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "run-command", "run_command", "exec", "shell":
		return "local_shell"
	case "write-file", "write_file":
		return "local_write_file"
	case "read-file", "read_file":
		return "local_read_file"
	case "edit-file", "edit_file":
		return "local_edit_file"
	default:
		if s := grokSanitizeToolName(action); s != "" {
			return s
		}
		return "local_tool"
	}
}

func grokApprovalToolName(surface string, params map[string]any) string {
	s := strings.ToLower(strings.TrimSpace(surface))
	switch s {
	case "mcp":
		if srv := grokSanitizeToolName(firstNonEmpty(strField(params, "serverDisplayName"), strField(params, "server"))); srv != "" {
			return "mcp:" + srv
		}
		return "mcp"
	case "computer":
		return "computer_use"
	case "":
		return "auto_review_approval"
	default:
		return "grok_" + grokSanitizeToolName(s)
	}
}

func grokStatusNormalize(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "allowed", "approved", "granted", "handed_back", "completed", "submitted", "provided", "ok":
		return "ok"
	case "denied", "rejected", "expired", "failed", "error", "dismissed", "cancelled", "canceled":
		return "error"
	default:
		return ""
	}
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

func maxInt64(a, b int64) int64 {
	if a >= b {
		return a
	}
	return b
}

func absInt64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}
