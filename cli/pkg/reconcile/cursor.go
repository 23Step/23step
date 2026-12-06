package reconcile

import (
	"bufio"
	"context"
	"database/sql"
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

type cursorConvMeta struct {
	ID                   string
	Source               string // "local" or "cloud-cache"
	Title                string
	WorkspaceID          string
	Workspace            string
	GitRepo              string
	GitBranch            string
	Model                string
	ThinkingLevel        string
	Status               string
	IsSubagent           bool
	SubagentTypeName     string
	ParentConversationID string
	GeneratingCount      int
	UpdatedAtMs          int64
	UnfinishedRunAt      int64
}

func defaultCursorPaths(opt Options) (stateDB, searchDB, trackingDB, wsStorageDir, transcriptsDir string) {
	home, _ := os.UserHomeDir()
	var userDir string
	if home != "" && !opt.Hermetic {
		switch runtime.GOOS {
		case "darwin":
			userDir = filepath.Join(home, "Library", "Application Support", "Cursor", "User")
		case "windows":
			if appData := os.Getenv("APPDATA"); appData != "" {
				userDir = filepath.Join(appData, "Cursor", "User")
			}
		default:
			userDir = filepath.Join(home, ".config", "Cursor", "User")
		}
	}

	stateDB = strings.TrimSpace(opt.CursorStateDB)
	if stateDB == "" {
		if env, ok := os.LookupEnv("STEP23_CURSOR_STATE_DB"); ok {
			if !strings.EqualFold(strings.TrimSpace(env), "none") {
				stateDB = expandHome(env, home)
			}
		} else if userDir != "" {
			stateDB = filepath.Join(userDir, "globalStorage", "state.vscdb")
		}
	}

	searchDB = strings.TrimSpace(opt.CursorSearchDB)
	if searchDB == "" {
		if env, ok := os.LookupEnv("STEP23_CURSOR_SEARCH_DB"); ok {
			if !strings.EqualFold(strings.TrimSpace(env), "none") {
				searchDB = expandHome(env, home)
			}
		} else if stateDB != "" {
			cand := filepath.Join(filepath.Dir(stateDB), "conversation-search.db")
			if _, err := os.Stat(cand); err == nil {
				searchDB = cand
			}
		} else if userDir != "" {
			searchDB = filepath.Join(userDir, "globalStorage", "conversation-search.db")
		}
	}

	trackingDB = strings.TrimSpace(opt.CursorTrackingDB)
	if trackingDB == "" {
		if env, ok := os.LookupEnv("STEP23_CURSOR_TRACKING_DB"); ok {
			if !strings.EqualFold(strings.TrimSpace(env), "none") {
				trackingDB = expandHome(env, home)
			}
		} else if home != "" && !opt.Hermetic {
			trackingDB = filepath.Join(home, ".cursor", "ai-tracking", "ai-code-tracking.db")
		}
	}

	wsStorageDir = strings.TrimSpace(opt.CursorWorkspaceStorageDir)
	if wsStorageDir == "" {
		if env, ok := os.LookupEnv("STEP23_CURSOR_WORKSPACE_STORAGE_DIR"); ok {
			if !strings.EqualFold(strings.TrimSpace(env), "none") {
				wsStorageDir = expandHome(env, home)
			}
		} else if stateDB != "" {
			cand := filepath.Join(filepath.Dir(filepath.Dir(stateDB)), "workspaceStorage")
			if fi, err := os.Stat(cand); err == nil && fi.IsDir() {
				wsStorageDir = cand
			}
		} else if userDir != "" {
			wsStorageDir = filepath.Join(userDir, "workspaceStorage")
		}
	}

	transcriptsDir = strings.TrimSpace(opt.CursorTranscriptsDir)
	if transcriptsDir == "" {
		if env, ok := os.LookupEnv("STEP23_CURSOR_TRANSCRIPTS_DIR"); ok {
			if !strings.EqualFold(strings.TrimSpace(env), "none") {
				transcriptsDir = expandHome(env, home)
			}
		} else if home != "" && !opt.Hermetic {
			transcriptsDir = filepath.Join(home, ".cursor", "projects")
		}
	}

	return stateDB, searchDB, trackingDB, wsStorageDir, transcriptsDir
}

func cursorAbortStatus(st string) bool {
	switch st {
	case "aborted", "cancelled", "canceled", "killed":
		return true
	default:
		return false
	}
}

// cursorComposerActivity reports whether a Cursor composer is still generating
// and whether the turn was killed.
//
// NAL agent turns store status "aborted" with unfinishedRunAt set for the whole
// turn. That row is in progress. A user abort leaves status aborted and clears
// unfinishedRunAt.
func cursorComposerActivity(status string, generatingCount int, unfinishedRunAt, updatedAtMs int64, now time.Time) (generating, killed bool) {
	st := strings.ToLower(strings.TrimSpace(status))
	inProgress := unfinishedRunAt > 0 && cursorAbortStatus(st)
	generating = generatingCount > 0 || st == "running" || st == "generating" || st == "in_progress" || inProgress
	if generating && !inProgress && updatedAtMs > 0 && now.Sub(time.UnixMilli(updatedAtMs)) > 30*time.Minute {
		generating = false
	}
	killed = cursorAbortStatus(st) && !inProgress
	return generating, killed
}

func collectCursorSessions(ctx context.Context, opt Options, cutoff time.Time, forcedConvIDs map[string]bool, gitCache map[string]gitMeta) ([]contract.ReconcileSession, bool) {
	stateDB, searchDB, trackingDB, wsStorageDir, transcriptsDir := defaultCursorPaths(opt)
	cutoffMs := cutoff.UnixMilli()
	now := time.Now().UTC()

	byID := make(map[string]*cursorConvMeta)
	ensureMeta := func(id string) *cursorConvMeta {
		id = strings.TrimSpace(id)
		if id == "" {
			return nil
		}
		m := byID[id]
		if m == nil {
			m = &cursorConvMeta{ID: id}
			byID[id] = m
		}
		return m
	}
	for fid := range forcedConvIDs {
		ensureMeta(fid)
	}

	storePresent := false
	storeHealthy := true

	// 1. Read conversation-search.db (`conversations`: both local composers and `bc-...` cloud agents).
	if searchDB != "" {
		if fi, serr := os.Stat(searchDB); serr == nil && !fi.IsDir() {
			storePresent = true
			if !readCursorSearchDB(ctx, searchDB, cutoffMs, forcedConvIDs, ensureMeta) {
				storeHealthy = false
			}
		}
	}

	// 2. Read state.vscdb (`composerHeaders`, `remoteAgentHeaders`, and indexed `cursorDiskKV` keys).
	bubbleRunsByID := make(map[string][]contract.ReconcileRun)
	if stateDB != "" {
		if fi, serr := os.Stat(stateDB); serr == nil && !fi.IsDir() {
			storePresent = true
			if !readCursorStateDB(ctx, stateDB, wsStorageDir, cutoffMs, forcedConvIDs, byID, ensureMeta, bubbleRunsByID, gitCache, now) {
				storeHealthy = false
			}
		}
	}

	// 3. Enrich titles & models from ~/.cursor/ai-tracking/ai-code-tracking.db (`conversation_summaries`).
	if trackingDB != "" && len(byID) > 0 {
		enrichFromCursorTrackingDB(ctx, trackingDB, byID)
	}

	// 4. Discover / fallback to ~/.cursor/projects/*/agent-transcripts/<cid>/<cid>.jsonl.
	jsonlTranscripts := make(map[string]string)
	if transcriptsDir != "" {
		if fi, serr := os.Stat(transcriptsDir); serr == nil && fi.IsDir() {
			storePresent = true
		}
		discoverCursorJSONLTranscripts(transcriptsDir, cutoff, forcedConvIDs, ensureMeta, jsonlTranscripts)
	}

	ids := make([]string, 0, len(byID))
	for id := range byID {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	var out []contract.ReconcileSession
	for _, cid := range ids {
		m := byID[cid]
		if m == nil {
			continue
		}
		runs := bubbleRunsByID[cid]
		jsonlInProgress := false
		if len(runs) == 0 {
			if tp := jsonlTranscripts[cid]; tp != "" {
				runs, jsonlInProgress = parseCursorJSONLTranscript(tp, m.IsSubagent, now)
			}
		}

		// Skip empty forced lookups that don't actually belong to Cursor at all.
		hasCursorSignal := m.Title != "" || m.Status != "" || m.UpdatedAtMs > 0 || m.Workspace != "" || len(runs) > 0 || strings.HasPrefix(cid, "bc-")
		if !hasCursorSignal {
			continue
		}

		if m.Workspace != "" && (m.GitRepo == "" || m.GitBranch == "") {
			gm := resolveGitMetaCached(m.Workspace, gitCache)
			if m.GitRepo == "" {
				m.GitRepo = gm.Repo
			}
			if m.GitBranch == "" {
				m.GitBranch = gm.Branch
			}
		}

		stLower := strings.ToLower(strings.TrimSpace(m.Status))
		isGenerating, isKilled := cursorComposerActivity(m.Status, m.GeneratingCount, m.UnfinishedRunAt, m.UpdatedAtMs, now)
		isCloud := m.Source == "cloud-cache" || strings.HasPrefix(cid, "bc-")
		if stLower == "" && jsonlInProgress && m.GeneratingCount == 0 && !isCloud && !opt.Hermetic {
			// Cursor CLI writes `{"type":"turn_ended"}` at turn completion; before it arrives,
			// treat recent transcripts (< 2m) as in-progress so live turns are never closed mid-run.
			if m.UpdatedAtMs > 0 && now.Sub(time.UnixMilli(m.UpdatedAtMs)) < 2*time.Minute {
				isGenerating = true
			}
		}
		isIdle := !isGenerating
		if stLower == "" && len(runs) == 0 && m.GeneratingCount == 0 {
			// conversation-search.db rows carry no explicit status column; only treat status-less
			// header-only entries as idle once their updated_at is at least 2 minutes old.
			isIdle = m.UpdatedAtMs > 0 && now.Sub(time.UnixMilli(m.UpdatedAtMs)) >= 2*time.Minute
		}

		agName := m.SubagentTypeName
		if agName == "" && m.IsSubagent {
			agName = "subagent"
		} else if agName == "" && isCloud {
			agName = "cloud-agent"
		}

		idleAt := ""
		if m.UpdatedAtMs > 0 {
			idleAt = time.UnixMilli(m.UpdatedAtMs).UTC().Format(time.RFC3339Nano)
		} else if len(runs) > 0 {
			idleAt = runs[len(runs)-1].FinalizedAt
		}

		if len(runs) > 0 {
			lastIdx := len(runs) - 1
			if isKilled {
				runs[lastIdx].Killed = true
			}
			if !isGenerating {
				runs[lastIdx].Finalized = true
				if runs[lastIdx].FinalizedAt == "" {
					runs[lastIdx].FinalizedAt = idleAt
				}
			} else {
				runs[lastIdx].Finalized = false
			}
		}

		sess := contract.ReconcileSession{
			Harness:           "cursor",
			SessionID:         "cursor-agent-" + sanitizeClientID(cid),
			ConversationID:    cid,
			SessionTitle:      m.Title,
			AgentName:         agName,
			GitRepo:           m.GitRepo,
			GitBranch:         m.GitBranch,
			Workspace:         m.Workspace,
			IsBackground:      m.IsSubagent || isCloud,
			Killed:            isKilled,
			Idle:              isIdle,
			IdleAt:            idleAt,
			CreateMissingRuns: isCloud,
			Runs:              runs,
		}
		if m.IsSubagent || isCloud {
			sess.BackgroundKind = "subagent"
		}
		if m.ParentConversationID != "" {
			sess.ParentConversationID = m.ParentConversationID
			sess.ParentSessionID = "cursor-agent-" + sanitizeClientID(m.ParentConversationID)
		}
		out = append(out, sess)
	}
	return out, storePresent && storeHealthy
}

func readCursorSearchDB(ctx context.Context, dbPath string, cutoffMs int64, forcedIDs map[string]bool, ensureMeta func(string) *cursorConvMeta) bool {
	db, err := openReadOnlySQLite(ctx, dbPath)
	if err != nil {
		return false
	}
	defer db.Close()

	q := `SELECT COALESCE(source, ''), COALESCE(id, ''), COALESCE(title, ''), COALESCE(branches, ''), COALESCE(updated_at, 0)
	      FROM conversations
	      WHERE updated_at >= ?`
	args := []any{cutoffMs}
	if len(forcedIDs) > 0 {
		ph := make([]string, 0, len(forcedIDs))
		for id := range forcedIDs {
			if id != "" {
				ph = append(ph, "?")
				args = append(args, id)
			}
		}
		if len(ph) > 0 {
			q += ` OR id IN (` + strings.Join(ph, ",") + `)`
		}
	}
	q += ` ORDER BY updated_at DESC LIMIT 200`

	qctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	rows, err := db.QueryContext(qctx, q, args...)
	if err != nil {
		return false
	}
	defer rows.Close()

	for rows.Next() {
		var src, id, title, branches string
		var updatedAt int64
		if rows.Scan(&src, &id, &title, &branches, &updatedAt) != nil {
			continue
		}
		m := ensureMeta(id)
		if m == nil {
			continue
		}
		if src != "" && m.Source == "" {
			m.Source = src
		}
		if strings.TrimSpace(title) != "" && m.Title == "" {
			m.Title = strings.TrimSpace(title)
		}
		if updatedAt > m.UpdatedAtMs {
			m.UpdatedAtMs = updatedAt
		}
		if m.GitBranch == "" && strings.TrimSpace(branches) != "" {
			m.GitBranch = parseCursorBranchesField(branches)
		}
	}
	return true
}

func parseCursorBranchesField(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "[") {
		var list []string
		if json.Unmarshal([]byte(s), &list) == nil && len(list) > 0 {
			return strings.TrimSpace(list[0])
		}
	}
	for _, part := range strings.FieldsFunc(s, func(r rune) bool {
		return r == ',' || r == ';' || r == '\n' || r == ' '
	}) {
		if p := strings.TrimSpace(part); p != "" {
			return p
		}
	}
	return ""
}

func readCursorWorkspaceFolder(wsStorageDir, workspaceID string) string {
	if wsStorageDir == "" || strings.TrimSpace(workspaceID) == "" {
		return ""
	}
	p := filepath.Join(wsStorageDir, strings.TrimSpace(workspaceID), "workspace.json")
	raw, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	var doc struct {
		Folder    string `json:"folder"`
		Workspace string `json:"workspace"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return ""
	}
	if doc.Folder != "" {
		return cleanWorkspaceURI(doc.Folder)
	}
	return cleanWorkspaceURI(doc.Workspace)
}

func readCursorStateDB(
	ctx context.Context,
	dbPath, wsStorageDir string,
	cutoffMs int64,
	forcedIDs map[string]bool,
	byID map[string]*cursorConvMeta,
	ensureMeta func(string) *cursorConvMeta,
	bubbleRunsByID map[string][]contract.ReconcileRun,
	gitCache map[string]gitMeta,
	now time.Time,
) bool {
	db, err := openReadOnlySQLite(ctx, dbPath)
	if err != nil {
		return false
	}
	defer db.Close()

	// 2a. Scan composerHeaders (small indexed metadata table).
	{
		q := `SELECT composerId, COALESCE(workspaceId, ''), COALESCE(lastUpdatedAt, COALESCE(createdAt, 0)),
		             COALESCE(isSubagent, 0), COALESCE(subagentTypeName, ''), COALESCE(value, '')
		      FROM composerHeaders
		      WHERE lastUpdatedAt >= ? OR createdAt >= ?`
		args := []any{cutoffMs, cutoffMs}
		if len(forcedIDs) > 0 {
			ph := make([]string, 0, len(forcedIDs))
			for id := range forcedIDs {
				if id != "" {
					ph = append(ph, "?")
					args = append(args, id)
				}
			}
			if len(ph) > 0 {
				q += ` OR composerId IN (` + strings.Join(ph, ",") + `)`
			}
		}
		q += ` ORDER BY lastUpdatedAt DESC LIMIT 150`
		qctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		rows, qerr := db.QueryContext(qctx, q, args...)
		if qerr == nil {
			for rows.Next() {
				var cid, wsID, subType, valJSON string
				var updatedMs int64
				var isSub int
				if rows.Scan(&cid, &wsID, &updatedMs, &isSub, &subType, &valJSON) != nil {
					continue
				}
				m := ensureMeta(cid)
				if m == nil {
					continue
				}
				if wsID != "" && m.WorkspaceID == "" {
					m.WorkspaceID = wsID
					if wsPath := readCursorWorkspaceFolder(wsStorageDir, wsID); wsPath != "" {
						m.Workspace = wsPath
						gm := resolveGitMetaCached(wsPath, gitCache)
						if m.GitRepo == "" {
							m.GitRepo = gm.Repo
						}
						if m.GitBranch == "" {
							m.GitBranch = gm.Branch
						}
					}
				}
				if updatedMs > m.UpdatedAtMs {
					m.UpdatedAtMs = updatedMs
				}
				if isSub != 0 {
					m.IsSubagent = true
				}
				if strings.TrimSpace(subType) != "" && m.SubagentTypeName == "" {
					m.SubagentTypeName = strings.TrimSpace(subType)
				}
				if strings.TrimSpace(valJSON) != "" {
					var hdr struct {
						Name             string `json:"name"`
						ParentComposerID string `json:"parentComposerId"`
					}
					if json.Unmarshal([]byte(valJSON), &hdr) == nil {
						if strings.TrimSpace(hdr.Name) != "" {
							m.Title = strings.TrimSpace(hdr.Name)
						}
						if strings.TrimSpace(hdr.ParentComposerID) != "" && m.ParentConversationID == "" {
							m.ParentConversationID = strings.TrimSpace(hdr.ParentComposerID)
						}
					}
				}
			}
			rows.Close()
		}
		cancel()
	}

	// 2b. Scan remoteAgentHeaders (small indexed table for remote/cloud agent sessions).
	{
		q := `SELECT sessionId, COALESCE(updatedAtMs, 0), COALESCE(value, '')
		      FROM remoteAgentHeaders
		      WHERE updatedAtMs >= ?`
		args := []any{cutoffMs}
		if len(forcedIDs) > 0 {
			ph := make([]string, 0, len(forcedIDs))
			for id := range forcedIDs {
				if id != "" {
					ph = append(ph, "?")
					args = append(args, id)
				}
			}
			if len(ph) > 0 {
				q += ` OR sessionId IN (` + strings.Join(ph, ",") + `)`
			}
		}
		q += ` ORDER BY updatedAtMs DESC LIMIT 100`
		qctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		rows, qerr := db.QueryContext(qctx, q, args...)
		if qerr == nil {
			for rows.Next() {
				var sid, valJSON string
				var updatedMs int64
				if rows.Scan(&sid, &updatedMs, &valJSON) != nil {
					continue
				}
				m := ensureMeta(sid)
				if m == nil {
					continue
				}
				if updatedMs > m.UpdatedAtMs {
					m.UpdatedAtMs = updatedMs
				}
				if strings.TrimSpace(valJSON) != "" {
					var rh struct {
						Name       string `json:"name"`
						Title      string `json:"title"`
						Status     string `json:"status"`
						BranchName string `json:"branchName"`
					}
					if json.Unmarshal([]byte(valJSON), &rh) == nil {
						if t := firstNonEmpty(rh.Title, rh.Name); t != "" && m.Title == "" {
							m.Title = t
						}
						if rh.Status != "" && m.Status == "" {
							m.Status = rh.Status
						}
						if rh.BranchName != "" && m.GitBranch == "" {
							m.GitBranch = rh.BranchName
						}
					}
				}
			}
			rows.Close()
		}
		cancel()
	}

	// 2c. For each candidate conversation ID, perform O(log N) exact/prefix-range lookups in cursorDiskKV.
	// NEVER use unanchored LIKE on cursorDiskKV (can exceed 3 GB).
	candIDs := make([]string, 0, len(byID))
	for cid := range byID {
		if cid != "" {
			candIDs = append(candIDs, cid)
		}
	}
	sort.Strings(candIDs)

	for _, cid := range candIDs {
		if ctx.Err() != nil {
			break
		}
		m := ensureMeta(cid)
		if m == nil {
			continue
		}
		runs := loadCursorComposerFromKV(ctx, db, cid, m, now)
		if len(runs) > 0 {
			bubbleRunsByID[cid] = runs
		}
	}
	return true
}

type cursorConvHeader struct {
	BubbleID    string `json:"bubbleId"`
	Type        int    `json:"type"`
	CreatedAt   string `json:"createdAt"`
	StartedAtMs int64  `json:"startedAtMs"`
	CompletedMs int64  `json:"completedAtMs"`
	Grouping    struct {
		ThinkingDurationMs int64 `json:"thinkingDurationMs"`
	} `json:"grouping"`
}

func loadCursorComposerFromKV(ctx context.Context, db *sql.DB, cid string, m *cursorConvMeta, now time.Time) []contract.ReconcileRun {
	var rawData []byte
	qctx1, cancel1 := context.WithTimeout(ctx, 1500*time.Millisecond)
	err := db.QueryRowContext(qctx1, `SELECT value FROM cursorDiskKV WHERE key = ?`, "composerData:"+cid).Scan(&rawData)
	cancel1()
	if err != nil || len(rawData) == 0 {
		return nil
	}

	var comp struct {
		Name                string   `json:"name"`
		Status              string   `json:"status"`
		GeneratingBubbleIDs []string `json:"generatingBubbleIds"`
		UnfinishedRunAt     int64    `json:"unfinishedRunAt"`
		ActiveBranchName    string   `json:"activeBranchName"`
		ParentComposerID    string   `json:"parentComposerId"`
		LastUpdatedAt       int64    `json:"lastUpdatedAt"`
		CreatedAt           int64    `json:"createdAt"`
		IsSubagent          bool     `json:"isSubagent"`
		ModelConfig         struct {
			ModelName       string `json:"modelName"`
			ReasoningEffort string `json:"reasoningEffort"`
			ThinkingLevel   string `json:"thinkingLevel"`
			Effort          string `json:"effort"`
		} `json:"modelConfig"`
		SubagentInfo struct {
			SubagentTypeName string `json:"subagentTypeName"`
			ParentComposerID string `json:"parentComposerId"`
			Description      string `json:"description"`
		} `json:"subagentInfo"`
		FullConversationHeadersOnly []cursorConvHeader `json:"fullConversationHeadersOnly"`
	}
	if json.Unmarshal(rawData, &comp) != nil {
		return nil
	}

	if strings.TrimSpace(comp.Name) != "" {
		m.Title = strings.TrimSpace(comp.Name)
	}
	if strings.TrimSpace(comp.Status) != "" {
		m.Status = strings.TrimSpace(comp.Status)
	}
	m.GeneratingCount = len(comp.GeneratingBubbleIDs)
	if comp.UnfinishedRunAt > m.UnfinishedRunAt {
		m.UnfinishedRunAt = comp.UnfinishedRunAt
	}
	if comp.LastUpdatedAt > m.UpdatedAtMs {
		m.UpdatedAtMs = comp.LastUpdatedAt
	} else if comp.CreatedAt > m.UpdatedAtMs {
		m.UpdatedAtMs = comp.CreatedAt
	}
	if strings.TrimSpace(comp.ActiveBranchName) != "" && m.GitBranch == "" {
		m.GitBranch = strings.TrimSpace(comp.ActiveBranchName)
	}
	if strings.TrimSpace(comp.ModelConfig.ModelName) != "" && m.Model == "" {
		m.Model = strings.TrimSpace(comp.ModelConfig.ModelName)
	}
	if lvl := contract.NormalizeThinkingLevel(firstNonEmpty(comp.ModelConfig.ReasoningEffort, comp.ModelConfig.ThinkingLevel, comp.ModelConfig.Effort)); lvl != "" && m.ThinkingLevel == "" {
		m.ThinkingLevel = lvl
	}
	if comp.IsSubagent {
		m.IsSubagent = true
	}
	if sType := strings.TrimSpace(comp.SubagentInfo.SubagentTypeName); sType != "" && m.SubagentTypeName == "" {
		m.SubagentTypeName = sType
		m.IsSubagent = true
	}
	if pID := firstNonEmpty(comp.ParentComposerID, comp.SubagentInfo.ParentComposerID); pID != "" && m.ParentConversationID == "" {
		m.ParentConversationID = pID
		m.IsSubagent = true
	}

	headers := comp.FullConversationHeadersOnly
	var rawHeaders []byte
	qctx2, cancel2 := context.WithTimeout(ctx, 1500*time.Millisecond)
	if db.QueryRowContext(qctx2, `SELECT value FROM cursorDiskKV WHERE key = ?`, "composerConvHeaders:"+cid).Scan(&rawHeaders) == nil && len(rawHeaders) > 0 {
		var parsed []cursorConvHeader
		if json.Unmarshal(rawHeaders, &parsed) == nil && len(parsed) > 0 {
			headers = parsed
		}
	}
	cancel2()

	// Indexed B-tree range scan: 'bubbleId:<cid>:' .. 'bubbleId:<cid>;' (':' + 1 == ';').
	prefixLo := "bubbleId:" + cid + ":"
	prefixHi := "bubbleId:" + cid + ";"
	qctx3, cancel3 := context.WithTimeout(ctx, 3*time.Second)
	bRows, berr := db.QueryContext(qctx3, `SELECT key, value FROM cursorDiskKV WHERE key >= ? AND key < ?`, prefixLo, prefixHi)
	if berr != nil {
		cancel3()
		return nil
	}
	bubbles := make(map[string][]byte)
	for bRows.Next() {
		var k string
		var v []byte
		if bRows.Scan(&k, &v) == nil && strings.HasPrefix(k, prefixLo) && len(v) > 0 {
			bid := k[len(prefixLo):]
			cp := make([]byte, len(v))
			copy(cp, v)
			bubbles[bid] = cp
		}
	}
	bRows.Close()
	cancel3()

	if len(bubbles) == 0 {
		return nil
	}

	if len(headers) == 0 {
		for bid, rawB := range bubbles {
			var probe struct {
				Type      int    `json:"type"`
				CreatedAt string `json:"createdAt"`
			}
			_ = json.Unmarshal(rawB, &probe)
			headers = append(headers, cursorConvHeader{
				BubbleID:  bid,
				Type:      probe.Type,
				CreatedAt: probe.CreatedAt,
			})
		}
		sort.Slice(headers, func(i, j int) bool {
			if headers[i].CreatedAt != headers[j].CreatedAt {
				return headers[i].CreatedAt < headers[j].CreatedAt
			}
			return headers[i].BubbleID < headers[j].BubbleID
		})
	}

	var runs []contract.ReconcileRun
	var cur *contract.ReconcileRun
	var lastTs string

	for _, hdr := range headers {
		rawB := bubbles[hdr.BubbleID]
		if len(rawB) == 0 {
			continue
		}
		var b struct {
			BubbleID      string `json:"bubbleId"`
			Type          int    `json:"type"`
			Text          string `json:"text"`
			CreatedAt     string `json:"createdAt"`
			Thinking      any    `json:"thinking"`
			ThinkingDurMs int64  `json:"thinkingDurationMs"`
			ModelInfo     struct {
				ModelName string `json:"modelName"`
			} `json:"modelInfo"`
			TokenCount struct {
				InputTokens  int64 `json:"inputTokens"`
				OutputTokens int64 `json:"outputTokens"`
			} `json:"tokenCount"`
			ToolFormerData *struct {
				Name       string `json:"name"`
				Status     string `json:"status"`
				RawArgs    any    `json:"rawArgs"`
				Params     any    `json:"params"`
				Result     any    `json:"result"`
				ToolCallID string `json:"toolCallId"`
			} `json:"toolFormerData"`
		}
		if json.Unmarshal(rawB, &b) != nil {
			continue
		}
		bType := b.Type
		if bType == 0 {
			bType = hdr.Type
		}
		ts := firstNonEmpty(b.CreatedAt, hdr.CreatedAt)
		if ts == "" && hdr.StartedAtMs > 0 {
			ts = time.UnixMilli(hdr.StartedAtMs).UTC().Format(time.RFC3339Nano)
		}
		if ts != "" {
			lastTs = ts
		}
		model := firstNonEmpty(b.ModelInfo.ModelName, m.Model)
		bid := firstNonEmpty(b.BubbleID, hdr.BubbleID)

		switch bType {
		case 1: // User prompt bubble
			prompt := strings.TrimSpace(b.Text)
			if prompt == "" {
				continue
			}
			if cur != nil && (!m.IsSubagent || len(cur.Steps) > 1) {
				cur.Finalized = true
				cur.FinalizedAt = lastTs
				runs = append(runs, *cur)
				cur = nil
			}
			if cur == nil {
				cur = &contract.ReconcileRun{
					Prompt:        prompt,
					CreatedAt:     ts,
					Model:         m.Model,
					ThinkingLevel: m.ThinkingLevel,
					IsBackground:  m.IsSubagent,
				}
				if m.IsSubagent {
					cur.BackgroundKind = "subagent"
				}
			}
			cur.Steps = append(cur.Steps, contract.ReconcileStep{
				Key:  "bubble:" + bid + ":prompt",
				Kind: "user_prompt",
				Ts:   ts,
				Text: prompt,
			})

		case 2: // Assistant thought / tool / response bubble
			if cur == nil {
				cur = &contract.ReconcileRun{
					CreatedAt:     ts,
					Model:         model,
					ThinkingLevel: m.ThinkingLevel,
					IsBackground:  m.IsSubagent,
				}
				if m.IsSubagent {
					cur.BackgroundKind = "subagent"
				}
			}
			if cur.Model == "" && model != "" {
				cur.Model = model
			}
			if cur.ThinkingLevel == "" && m.ThinkingLevel != "" {
				cur.ThinkingLevel = m.ThinkingLevel
			}
			thoughtText := extractCursorThinkingText(b.Thinking)
			if thoughtText != "" {
				thinkDur := b.ThinkingDurMs
				if thinkDur <= 0 {
					thinkDur = hdr.Grouping.ThinkingDurationMs
				}
				cur.Steps = append(cur.Steps, contract.ReconcileStep{
					Key:        "bubble:" + bid + ":thought",
					Kind:       "thought",
					Ts:         ts,
					DurationMS: thinkDur,
					Model:      model,
					Text:       thoughtText,
				})
			}
			if b.ToolFormerData != nil && strings.TrimSpace(b.ToolFormerData.Name) != "" {
				tf := b.ToolFormerData
				argsVal := tf.RawArgs
				if argsVal == nil || stringifyAny(argsVal) == "" {
					argsVal = tf.Params
				}
				durMs := int64(0)
				if hdr.CompletedMs > hdr.StartedAtMs && hdr.StartedAtMs > 0 {
					durMs = hdr.CompletedMs - hdr.StartedAtMs
				}
				cur.Steps = append(cur.Steps, contract.ReconcileStep{
					Key:        "bubble:" + bid + ":tc",
					Kind:       "tool_call",
					Ts:         ts,
					DurationMS: durMs,
					ToolName:   strings.TrimSpace(tf.Name),
					Model:      model,
					Args:       stringifyAny(argsVal),
				})
				tfStatus := strings.ToLower(strings.TrimSpace(tf.Status))
				resStr := stringifyAny(tf.Result)
				if resStr != "" || tfStatus == "completed" || tfStatus == "error" || tfStatus == "failed" || tfStatus == "cancelled" || tfStatus == "aborted" {
					evSt := ""
					if tfStatus == "error" || tfStatus == "failed" {
						evSt = "error"
					}
					resTs := ts
					if hdr.CompletedMs > 0 {
						resTs = time.UnixMilli(hdr.CompletedMs).UTC().Format(time.RFC3339Nano)
					}
					cur.Steps = append(cur.Steps, contract.ReconcileStep{
						Key:      "bubble:" + bid + ":tr",
						Kind:     "tool_result",
						Ts:       resTs,
						ToolName: strings.TrimSpace(tf.Name),
						Status:   evSt,
						Result:   resStr,
					})
				}
			}
			if strings.TrimSpace(b.Text) != "" {
				cur.Steps = append(cur.Steps, contract.ReconcileStep{
					Key:          "bubble:" + bid + ":resp",
					Kind:         "assistant_response",
					Ts:           ts,
					Model:        model,
					Text:         strings.TrimSpace(b.Text),
					InputTokens:  b.TokenCount.InputTokens,
					OutputTokens: b.TokenCount.OutputTokens,
					TotalTokens:  b.TokenCount.InputTokens + b.TokenCount.OutputTokens,
				})
			}
		}
	}

	if cur != nil {
		if hdrEnd := lastTs; hdrEnd != "" {
			cur.FinalizedAt = hdrEnd
		} else {
			cur.FinalizedAt = now.Format(time.RFC3339Nano)
		}
		runs = append(runs, *cur)
	}
	for i := range runs {
		if !contract.HasHumanPrompt(runs[i].Prompt) {
			runs[i].IsBackground = true
		}
	}
	return runs
}

func extractCursorThinkingText(raw any) string {
	switch v := raw.(type) {
	case string:
		return strings.TrimSpace(v)
	case map[string]any:
		if t, ok := v["text"].(string); ok {
			return strings.TrimSpace(t)
		}
		if t, ok := v["thinking"].(string); ok {
			return strings.TrimSpace(t)
		}
	}
	return ""
}

func enrichFromCursorTrackingDB(ctx context.Context, dbPath string, byID map[string]*cursorConvMeta) {
	db, err := openReadOnlySQLite(ctx, dbPath)
	if err != nil {
		return
	}
	defer db.Close()

	ph := make([]string, 0, len(byID))
	args := make([]any, 0, len(byID))
	for cid := range byID {
		if cid != "" {
			ph = append(ph, "?")
			args = append(args, cid)
		}
	}
	if len(ph) == 0 {
		return
	}
	qctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	rows, err := db.QueryContext(qctx, `SELECT conversationId, COALESCE(title, ''), COALESCE(model, ''), COALESCE(updatedAt, 0) FROM conversation_summaries WHERE conversationId IN (`+strings.Join(ph, ",")+`)`, args...)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var cid, title, model string
		var updatedAt int64
		if rows.Scan(&cid, &title, &model, &updatedAt) != nil {
			continue
		}
		m := byID[strings.TrimSpace(cid)]
		if m == nil {
			continue
		}
		if strings.TrimSpace(title) != "" && m.Title == "" {
			m.Title = strings.TrimSpace(title)
		}
		if strings.TrimSpace(model) != "" && m.Model == "" {
			m.Model = strings.TrimSpace(model)
		}
		if updatedAt > m.UpdatedAtMs {
			m.UpdatedAtMs = updatedAt
		}
	}
}

func discoverCursorJSONLTranscripts(projectsDir string, cutoff time.Time, forcedIDs map[string]bool, ensureMeta func(string) *cursorConvMeta, outPaths map[string]string) {
	pattern := filepath.Join(projectsDir, "*", "agent-transcripts", "*", "*.jsonl")
	matches, err := filepath.Glob(pattern)
	if err != nil {
		return
	}
	for _, p := range matches {
		fi, serr := os.Stat(p)
		if serr != nil || fi.IsDir() {
			continue
		}
		cid := strings.TrimSuffix(filepath.Base(p), ".jsonl")
		if cid == "" {
			continue
		}
		if !fi.ModTime().After(cutoff) && !forcedIDs[cid] {
			continue
		}
		m := ensureMeta(cid)
		if m != nil && fi.ModTime().UnixMilli() > m.UpdatedAtMs {
			m.UpdatedAtMs = fi.ModTime().UnixMilli()
		}
		outPaths[cid] = p
	}
}

func hasCursorUserQueryTag(raw string) bool {
	return strings.Contains(raw, "<user_query>")
}

func isCursorSyntheticContinuePrompt(prompt string) bool {
	s := strings.ToLower(strings.TrimSpace(prompt))
	if s == "" || len(s) > 300 {
		return false
	}
	return strings.Contains(s, "previous response was interrupted") ||
		strings.Contains(s, "continue from where you left off") ||
		strings.Contains(s, "interrupted. please continue") ||
		strings.Contains(s, "interrupted, please continue")
}

func parseCursorJSONLTranscript(path string, isSubagent bool, now time.Time) ([]contract.ReconcileRun, bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	fi, _ := f.Stat()
	baseTs := now
	if fi != nil {
		baseTs = fi.ModTime().UTC()
	}

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 8*1024*1024)

	var runs []contract.ReconcileRun
	var cur *contract.ReconcileRun
	lastTurnEnded := false
	transcriptUsesUserQuery := false
	lineIdx := 0

	for sc.Scan() {
		lineIdx++
		raw := strings.TrimSpace(sc.Text())
		if raw == "" {
			continue
		}
		var entry struct {
			Type      string `json:"type"`
			Status    string `json:"status"`
			Role      string `json:"role"`
			Timestamp string `json:"timestamp"`
			Message   struct {
				Content any `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal([]byte(raw), &entry) != nil {
			continue
		}
		ts := strings.TrimSpace(entry.Timestamp)
		if ts == "" {
			ts = baseTs.Add(time.Duration(lineIdx) * time.Millisecond).Format(time.RFC3339Nano)
		}
		if strings.EqualFold(strings.TrimSpace(entry.Type), "turn_ended") {
			lastTurnEnded = true
			if cur != nil {
				cur.Finalized = true
				if isKilledStatusWord(entry.Status) {
					cur.Killed = true
				}
			}
			continue
		}
		switch strings.ToLower(strings.TrimSpace(entry.Role)) {
		case "user":
			rawPrompt, toolResults, _ := parseClaudeUserContent(entry.Message.Content)
			hasUserQuery := hasCursorUserQueryTag(rawPrompt)
			if hasUserQuery {
				transcriptUsesUserQuery = true
			}
			if len(toolResults) > 0 {
				lastTurnEnded = false
				if cur == nil {
					cur = &contract.ReconcileRun{
						CreatedAt:    ts,
						IsBackground: isSubagent,
					}
				}
				for tri, tr := range toolResults {
					st := ""
					if tr.IsError {
						st = "error"
					}
					trKey := tr.ToolUseID
					if trKey == "" {
						trKey = fmt.Sprintf("%d:%d", lineIdx, tri)
					}
					cur.Steps = append(cur.Steps, contract.ReconcileStep{
						Key:    "cjsonl:tr:" + trKey,
						Kind:   "tool_result",
						Ts:     ts,
						Status: st,
						Result: tr.Result,
					})
				}
			}
			prompt := cleanAgyUserPrompt(rawPrompt)
			if prompt == "" {
				continue
			}
			if cur != nil && !lastTurnEnded {
				if cur.Prompt == prompt {
					continue
				}
				// Mid-turn non-<user_query> user rows (such as Cursor's server-injected
				// retry/resuming continuation prompt or hook context injected before
				// `{"type":"turn_ended"}`) belong to the active turn and must not split
				// it into a finalized run plus a duplicate run.
				if !hasUserQuery && (transcriptUsesUserQuery || isCursorSyntheticContinuePrompt(prompt)) {
					continue
				}
			}
			if cur != nil && (!isSubagent || len(cur.Steps) > 1) {
				cur.Finalized = true
				cur.FinalizedAt = ts
				runs = append(runs, *cur)
				cur = nil
			}
			lastTurnEnded = false
			if cur == nil {
				cur = &contract.ReconcileRun{
					Prompt:       prompt,
					CreatedAt:    ts,
					IsBackground: isSubagent,
				}
				if isSubagent {
					cur.BackgroundKind = "subagent"
				}
			}
			cur.Steps = append(cur.Steps, contract.ReconcileStep{
				Key:  fmt.Sprintf("cjsonl:%d:prompt", lineIdx),
				Kind: "user_prompt",
				Ts:   ts,
				Text: prompt,
			})
		case "assistant":
			lastTurnEnded = false
			if cur == nil {
				cur = &contract.ReconcileRun{
					CreatedAt:    ts,
					IsBackground: isSubagent,
				}
			}
			appendContentBlockSteps(cur, fmt.Sprintf("cjsonl:%d", lineIdx), ts, "", entry.Message.Content, nil)
		}
	}
	if cur != nil {
		cur.FinalizedAt = baseTs.Format(time.RFC3339Nano)
		runs = append(runs, *cur)
	}
	for i := range runs {
		if !contract.HasHumanPrompt(runs[i].Prompt) {
			runs[i].IsBackground = true
		}
	}
	return runs, len(runs) > 0 && !lastTurnEnded
}
