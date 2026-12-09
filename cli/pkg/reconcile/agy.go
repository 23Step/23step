package reconcile

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/23Step/23step/cli/pkg/contract"
)

const (
	// agyIdleAfter closes a status-less transcript whose final reply finished.
	agyIdleAfter = 2 * time.Minute
	// agyDBRunningReplyIdleAfter closes a turn whose final reply finished in
	// transcript.jsonl even if conversation_summaries.db still says RUNNING.
	agyDBRunningReplyIdleAfter = 5 * time.Minute
	// agyBusyIdleAfter is the limit while a tool call or model generation is
	// outstanding in transcript.jsonl (e.g. streaming a large file write).
	// Matches the server's 30-minute stale run timeout.
	agyBusyIdleAfter = 30 * time.Minute
)

var (
	agyWorkflowTaskLineRe  = regexp.MustCompile(`(?m)^\s*-\s*\[agent:([^\]\r\n]+)\]\s*([^\r\n]*?):\s*[A-Za-z_]+\s*\(([A-Za-z0-9_-]{4,128})\)`)
	agyBgTaskRe            = regexp.MustCompile(`^(?:(?:Created|Completed) At:[^\r\n]*\r?\n)*Tool is running as a background task with task id:\s*([A-Za-z0-9_./:-]{3,160})\s*(?:\r?\n|$)`)
	agyBgTaskLogRe         = regexp.MustCompile(`Task logs are available at:\s*([^\s\r\n]+)`)
	agySysMsgSenderRe      = regexp.MustCompile(`sender=([A-Za-z0-9_./:-]{3,160})`)
	agySysMsgTaskDoneRe    = regexp.MustCompile(`Task id\s+"([A-Za-z0-9_./:-]{3,160})"\s+finished`)
	agyManageTaskDoneRe    = regexp.MustCompile(`^(?:(?:Created|Completed) At:[^\r\n]*\r?\n)*Task:\s*([A-Za-z0-9_./:-]{3,160})\r?\nStatus:\s*(DONE|ERROR|FAILED|KILLED|CANCELED|CANCELLED)\b`)
)

type agySummaryRow struct {
	ConversationID        string
	Title                 string
	StepCount             int
	LastModifiedTime      string
	Workspace             string
	Status                string
	AgentName             string
	AgentRole             string
	ParentConversationID  string
	RootConversationID    string
	NestingDepth          int
	IsWorkflowAgent       bool
	NotFullyIdle          bool
	Killed                bool
	LastUserInputStepIdx  int
	GitRepo               string
	GitBranch             string
}

func decodeProtoVarint(buf []byte, i int) (uint64, int, bool) {
	var val uint64
	var shift uint
	for i < len(buf) && shift < 64 {
		b := buf[i]
		i++
		val |= uint64(b&0x7f) << shift
		if b&0x80 == 0 {
			return val, i, true
		}
		shift += 7
	}
	return 0, i, false
}

func decodeProtoMap(buf []byte, depth int) map[int][][]byte {
	if depth > 6 || len(buf) == 0 {
		return nil
	}
	out := make(map[int][][]byte)
	i := 0
	for i < len(buf) {
		tag, next, ok := decodeProtoVarint(buf, i)
		if !ok || tag == 0 {
			return nil
		}
		i = next
		fieldNum := int(tag >> 3)
		wireType := int(tag & 0x7)
		if fieldNum <= 0 || fieldNum > 10000 {
			return nil
		}
		switch wireType {
		case 0: // varint
			_, nextV, okV := decodeProtoVarint(buf, i)
			if !okV {
				return nil
			}
			i = nextV
		case 1: // 64-bit
			if i+8 > len(buf) {
				return nil
			}
			i += 8
		case 2: // length-delimited
			ln, nextL, okL := decodeProtoVarint(buf, i)
			if !okL || ln > uint64(len(buf)-nextL) {
				return nil
			}
			start := nextL
			end := start + int(ln)
			out[fieldNum] = append(out[fieldNum], buf[start:end])
			i = end
		case 5: // 32-bit
			if i+4 > len(buf) {
				return nil
			}
			i += 4
		default:
			return nil
		}
	}
	return out
}

func protoStr(m map[int][][]byte, field int) string {
	for _, b := range m[field] {
		if len(b) == 0 || !utf8.Valid(b) {
			continue
		}
		s := strings.TrimSpace(string(b))
		if s != "" {
			return s
		}
	}
	return ""
}

func protoSub(m map[int][][]byte, field, depth int) map[int][][]byte {
	for _, b := range m[field] {
		if len(b) == 0 {
			continue
		}
		if sub := decodeProtoMap(b, depth+1); len(sub) > 0 {
			return sub
		}
	}
	return nil
}

func enrichAgySummaryFromProto(row *agySummaryRow, blob []byte) {
	if len(blob) == 0 {
		return
	}
	top := decodeProtoMap(blob, 0)
	if len(top) == 0 {
		return
	}
	if wsMsg := protoSub(top, 9, 1); wsMsg != nil {
		wsURI := protoStr(wsMsg, 1)
		if wsURI == "" {
			wsURI = protoStr(wsMsg, 2)
		}
		if wsURI != "" && row.Workspace == "" {
			row.Workspace = cleanWorkspaceURI(wsURI)
		}
		if repoMsg := protoSub(wsMsg, 3, 2); repoMsg != nil {
			if slug := normalizeRepoURL(protoStr(repoMsg, 1)); slug != "" && row.GitRepo == "" {
				row.GitRepo = slug
			}
		}
		if br := protoStr(wsMsg, 4); br != "" && row.GitBranch == "" {
			row.GitBranch = br
		}
	}
	if cfgMsg := protoSub(top, 17, 1); cfgMsg != nil {
		if row.Workspace == "" {
			if wsFB := protoStr(cfgMsg, 7); wsFB != "" {
				row.Workspace = cleanWorkspaceURI(wsFB)
			}
		}
		if agCfg := protoSub(cfgMsg, 4, 2); agCfg != nil && row.AgentName == "" {
			if agFB := protoStr(agCfg, 1); agFB != "" {
				row.AgentName = agFB
			}
		}
		if pcid := protoStr(cfgMsg, 5); pcid != "" && row.ParentConversationID == "" {
			row.ParentConversationID = pcid
		}
		if rcid := protoStr(cfgMsg, 6); rcid != "" && row.RootConversationID == "" {
			row.RootConversationID = rcid
		}
		if subMsg := protoSub(cfgMsg, 8, 2); subMsg != nil {
			if agType := protoStr(subMsg, 1); agType != "" && row.AgentName == "" {
				row.AgentName = agType
			}
			if agRole := protoStr(subMsg, 2); agRole != "" && row.AgentRole == "" {
				row.AgentRole = agRole
			}
		}
		if wfMsg := protoSub(cfgMsg, 12, 2); wfMsg != nil {
			row.IsWorkflowAgent = true
			if wfOrigin := protoSub(wfMsg, 1, 3); wfOrigin != nil {
				if wfParent := protoStr(wfOrigin, 1); wfParent != "" && row.ParentConversationID == "" {
					row.ParentConversationID = wfParent
				}
				if wfRole := protoStr(wfOrigin, 4); wfRole != "" && row.AgentRole == "" {
					row.AgentRole = wfRole
				}
			}
		}
	}
	if row.ParentConversationID == "" && row.RootConversationID != "" && row.RootConversationID != row.ConversationID && (row.IsWorkflowAgent || row.AgentName != "") {
		row.ParentConversationID = row.RootConversationID
	}
}

type agyStorePaths struct {
	SummaryDB string
	BrainDir  string
}

func defaultAgyStores(opt Options) ([]agyStorePaths, string) {
	home, _ := os.UserHomeDir()
	explicitDB := strings.TrimSpace(opt.AgySummaryDB)
	hasDBOverride := explicitDB != ""
	if !hasDBOverride {
		if env, ok := os.LookupEnv("STEP23_AGY_SUMMARY_DB"); ok {
			hasDBOverride = true
			if !strings.EqualFold(strings.TrimSpace(env), "none") {
				explicitDB = expandHome(env, home)
			}
		}
	}

	explicitBrain := strings.TrimSpace(opt.AgyBrainDir)
	hasBrainOverride := explicitBrain != ""
	if !hasBrainOverride {
		if env, ok := os.LookupEnv("STEP23_AGY_BRAIN_DIR"); ok {
			hasBrainOverride = true
			if !strings.EqualFold(strings.TrimSpace(env), "none") {
				explicitBrain = expandHome(env, home)
			}
		}
	}

	var stores []agyStorePaths
	if hasDBOverride || hasBrainOverride {
		brainDir := explicitBrain
		if brainDir == "" && !hasBrainOverride && explicitDB != "" {
			cand := filepath.Join(filepath.Dir(explicitDB), "brain")
			if fi, err := os.Stat(cand); err == nil && fi.IsDir() {
				brainDir = cand
			}
		}
		if explicitDB != "" || brainDir != "" {
			stores = append(stores, agyStorePaths{SummaryDB: explicitDB, BrainDir: brainDir})
		}
	} else if home != "" && !opt.Hermetic {
		for _, rootName := range []string{"antigravity", "antigravity-cli", "antigravity-ide"} {
			base := filepath.Join(home, ".gemini", rootName)
			if fi, err := os.Stat(base); err == nil && fi.IsDir() {
				stores = append(stores, agyStorePaths{
					SummaryDB: filepath.Join(base, "conversation_summaries.db"),
					BrainDir:  filepath.Join(base, "brain"),
				})
			}
		}
	}

	geminiTmpDir := strings.TrimSpace(opt.GeminiTmpDir)
	if geminiTmpDir == "" {
		if env, ok := os.LookupEnv("STEP23_GEMINI_TMP_DIR"); ok {
			if !strings.EqualFold(strings.TrimSpace(env), "none") {
				geminiTmpDir = expandHome(env, home)
			}
		} else if home != "" && !opt.Hermetic {
			geminiTmpDir = filepath.Join(home, ".gemini", "tmp")
		}
	}
	return stores, geminiTmpDir
}

func collectAntigravitySessions(ctx context.Context, opt Options, cutoff time.Time, forcedConvIDs map[string]bool, gitCache map[string]gitMeta) []contract.ReconcileSession {
	sessions, _ := collectAntigravitySessionsChecked(ctx, opt, cutoff, forcedConvIDs, gitCache)
	return sessions
}

func collectAntigravitySessionsChecked(ctx context.Context, opt Options, cutoff time.Time, forcedConvIDs map[string]bool, gitCache map[string]gitMeta) ([]contract.ReconcileSession, bool) {
	stores, geminiTmpDir := defaultAgyStores(opt)
	var out []contract.ReconcileSession
	seenSessions := make(map[string]bool)
	anyStorePresent := false
	allStoresHealthy := true
	for _, st := range stores {
		sessList, present, healthy := collectAntigravityStoreSessions(ctx, st.SummaryDB, st.BrainDir, cutoff, forcedConvIDs, gitCache)
		if present {
			anyStorePresent = true
			if !healthy {
				allStoresHealthy = false
			}
		}
		for _, sess := range sessList {
			if seenSessions[sess.SessionID] {
				continue
			}
			seenSessions[sess.SessionID] = true
			out = append(out, sess)
		}
	}
	if geminiTmpDir != "" {
		now := time.Now().UTC()
		gcliSessions, gcliPresent, gcliHealthy := collectGeminiCLISessions(geminiTmpDir, cutoff, forcedConvIDs, now)
		if gcliPresent {
			anyStorePresent = true
			if !gcliHealthy {
				allStoresHealthy = false
			}
		}
		out = append(out, gcliSessions...)
	}
	return out, anyStorePresent && allStoresHealthy
}

func inferAgySurfaceFromPath(raw string) string {
	norm := strings.ToLower(strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/"), "/"))
	if norm == "" {
		return ""
	}
	rawParts := strings.Split(norm, "/")
	parts := make([]string, 0, len(rawParts))
	for _, seg := range rawParts {
		if seg != "" {
			parts = append(parts, seg)
		}
	}
	for i := len(parts) - 1; i >= 0; i-- {
		var mapped string
		switch parts[i] {
		case "antigravity-cli":
			mapped = "antigravity-cli"
		case "antigravity-ide":
			mapped = "antigravity-ide"
		case "antigravity-app", "antigravity":
			mapped = "antigravity-app"
		default:
			continue
		}
		prev := ""
		if i > 0 {
			prev = parts[i-1]
		}
		nxt := ""
		if i+1 < len(parts) {
			nxt = parts[i+1]
		}
		if nxt == "worktrees" {
			continue
		}
		if prev == ".gemini" || nxt == "brain" || nxt == "conversations" || nxt == "conversation_summaries.db" {
			return mapped
		}
	}
	return ""
}

func inferAgyStoreHarness(summaryDB, brainDir string) string {
	for _, raw := range []string{summaryDB, brainDir} {
		if surf := inferAgySurfaceFromPath(raw); surf != "" {
			return surf
		}
	}
	return "gemini"
}

func collectAntigravityStoreSessions(ctx context.Context, summaryDB, brainDir string, cutoff time.Time, forcedConvIDs map[string]bool, gitCache map[string]gitMeta) ([]contract.ReconcileSession, bool, bool) {
	storeHarness := inferAgyStoreHarness(summaryDB, brainDir)
	byConv := make(map[string]*agySummaryRow)
	var parentTitleLookup []string

	lookupIDs := make(map[string]bool, len(forcedConvIDs))
	for id := range forcedConvIDs {
		if id != "" {
			lookupIDs[id] = true
		}
	}

	present := false
	healthy := true

	// 1. Discover brain/<conv_id>/.system_generated/logs/transcript.jsonl modified since cutoff or forced,
	// so we also fetch their exact metadata row from conversation_summaries.db even if last_modified_time lags.
	transcriptPaths := make(map[string]string)
	transcriptModISO := make(map[string]string)
	if brainDir != "" {
		if bfi, berr := os.Stat(brainDir); berr == nil && bfi.IsDir() {
			present = true
			if entries, err := os.ReadDir(brainDir); err == nil {
				for _, ent := range entries {
					if !ent.IsDir() {
						continue
					}
					cid := strings.TrimSpace(ent.Name())
					if cid == "" || strings.HasPrefix(cid, ".") {
						continue
					}
					tp := filepath.Join(brainDir, cid, ".system_generated", "logs", "transcript.jsonl")
					fi, serr := os.Stat(tp)
					if serr != nil || fi.IsDir() {
						continue
					}
					if lookupIDs[cid] || fi.ModTime().After(cutoff) {
						transcriptPaths[cid] = tp
						transcriptModISO[cid] = fi.ModTime().UTC().Format(time.RFC3339Nano)
						lookupIDs[cid] = true
					}
				}
			} else {
				healthy = false
			}
		}
	}

	// 2. Query conversation_summaries.db for rows modified since cutoff OR in lookupIDs.
	if summaryDB != "" {
		if sfi, serr := os.Stat(summaryDB); serr == nil && !sfi.IsDir() {
			present = true
			if rows, err := readAgySummaryRows(ctx, summaryDB, cutoff, lookupIDs); err == nil {
				for i := range rows {
					r := rows[i]
					byConv[r.ConversationID] = &r
					if r.ParentConversationID != "" && r.Title == "" {
						parentTitleLookup = append(parentTitleLookup, r.ParentConversationID)
					}
				}
				if len(parentTitleLookup) > 0 {
					parentTitles := readAgyTitlesByIDs(ctx, summaryDB, parentTitleLookup)
					for _, r := range byConv {
						if r.Title == "" && r.ParentConversationID != "" {
							if pt := parentTitles[r.ParentConversationID]; pt != "" {
								r.Title = pt
							}
						}
					}
				}
			} else {
				healthy = false
			}
		}
	}

	for cid, modISO := range transcriptModISO {
		if _, exists := byConv[cid]; !exists {
			byConv[cid] = &agySummaryRow{
				ConversationID:   cid,
				LastModifiedTime: modISO,
			}
		}
	}

	// 2b. Enrich workflow child conversations from parent brain/<cid>/.system_generated/tasks/*.log
	// when conversation_summaries.db is absent or has not flushed the child row yet.
	if brainDir != "" && len(byConv) > 0 {
		enrichAgyWorkflowChildrenFromTaskLogs(ctx, brainDir, summaryDB, cutoff, byConv)
	}

	convIDs := make([]string, 0, len(byConv))
	for cid := range byConv {
		convIDs = append(convIDs, cid)
	}
	sort.Strings(convIDs)

	var out []contract.ReconcileSession
	now := time.Now().UTC()

	for _, cid := range convIDs {
		row := byConv[cid]
		tp := transcriptPaths[cid]
		if tp == "" && brainDir != "" {
			cand := filepath.Join(brainDir, cid, ".system_generated", "logs", "transcript.jsonl")
			if fi, err := os.Stat(cand); err == nil && !fi.IsDir() {
				tp = cand
			}
		}

		ws := row.Workspace
		repo := row.GitRepo
		branch := row.GitBranch
		if ws != "" && (repo == "" || branch == "") {
			gm := resolveGitMetaCached(ws, gitCache)
			if repo == "" {
				repo = gm.Repo
			}
			if branch == "" {
				branch = gm.Branch
			}
		}

		isSub := (row.ParentConversationID != "" && row.ParentConversationID != cid) || row.NestingDepth > 0 || row.IsWorkflowAgent
		statusUpper := strings.ToUpper(strings.TrimSpace(row.Status))
		rowKilled := row.Killed || isKilledStatusWord(statusUpper)
		hasDBStatus := statusUpper != "" || row.NotFullyIdle || rowKilled
		dbStatusRunning := strings.Contains(statusUpper, "RUNNING")
		dbNotFullyIdle := row.NotFullyIdle && !rowKilled
		isRunningInDB := dbStatusRunning || dbNotFullyIdle
		if isRunningInDB {
			if modT, ok := contract.ParseStepTime(row.LastModifiedTime); ok && now.Sub(modT) > agyBusyIdleAfter {
				isRunningInDB = false
			}
		}
		dbIdle := hasDBStatus && !isRunningInDB
		sessIdle := dbIdle
		if !hasDBStatus {
			if modT, ok := contract.ParseStepTime(row.LastModifiedTime); ok && now.Sub(modT) > agyBusyIdleAfter {
				sessIdle = true
			}
		}

		sess := contract.ReconcileSession{
			Harness:              storeHarness,
			SessionID:            "gemini-agent-" + sanitizeClientID(cid),
			ConversationID:       cid,
			SessionTitle:         row.Title,
			AgentName:            row.AgentName,
			AgentRole:            row.AgentRole,
			GitRepo:              repo,
			GitBranch:            branch,
			Workspace:            ws,
			IsBackground:         isSub,
			Killed:               rowKilled,
			Idle:                 sessIdle,
			IdleAt:               row.LastModifiedTime,
			CreateMissingRuns:    false,
		}
		if isSub {
			sess.BackgroundKind = "subagent"
			if row.ParentConversationID != "" {
				sess.ParentConversationID = row.ParentConversationID
				sess.ParentSessionID = "gemini-agent-" + sanitizeClientID(row.ParentConversationID)
			}
			if sess.AgentName == "" {
				sess.AgentName = "subagent"
			}
		}

		if tp != "" {
			runs, trIdle, trIdleAt, trKilled := parseAgyTranscriptRunsWithDB(tp, isSub, hasDBStatus, dbIdle, dbStatusRunning, dbNotFullyIdle, rowKilled, now)
			sess.Runs = runs
			sess.Idle = trIdle
			if sess.IdleAt == "" {
				sess.IdleAt = trIdleAt
			}
			if trKilled {
				sess.Killed = true
			}
		}
		out = append(out, sess)
	}
	return out, present, healthy
}

func readAgySummaryRows(ctx context.Context, dbPath string, cutoff time.Time, forcedIDs map[string]bool) ([]agySummaryRow, error) {
	db, err := openReadOnlySQLite(ctx, dbPath)
	if err != nil {
		return nil, err
	}
	defer db.Close()

	cutoffISO := cutoff.UTC().Format(time.RFC3339)
	q := `SELECT conversation_id, COALESCE(title, ''), COALESCE(step_count, 0), COALESCE(last_modified_time, ''),
	             COALESCE(workspace_uris, ''), COALESCE(status, ''), COALESCE(agent_name, ''),
	             COALESCE(parent_conversation_id, ''), COALESCE(nesting_depth, 0),
	             COALESCE(not_fully_idle, 0), COALESCE(killed, 0), COALESCE(last_user_input_step_index, -1),
	             raw_summary
	      FROM conversation_summaries
	      WHERE REPLACE(COALESCE(last_modified_time, ''), ' ', 'T') >= ?`
	args := []any{cutoffISO}
	forcedOrder := ""
	if len(forcedIDs) > 0 {
		placeholders := make([]string, 0, len(forcedIDs))
		forcedArgs := make([]any, 0, len(forcedIDs))
		for id := range forcedIDs {
			if id != "" {
				placeholders = append(placeholders, "?")
				forcedArgs = append(forcedArgs, id)
			}
		}
		if len(placeholders) > 0 {
			inClause := strings.Join(placeholders, ",")
			q += ` OR conversation_id IN (` + inClause + `)`
			args = append(args, forcedArgs...)
			forcedOrder = `CASE WHEN conversation_id IN (` + inClause + `) THEN 0 ELSE 1 END, `
			args = append(args, forcedArgs...)
		}
	}
	q += ` ORDER BY ` + forcedOrder + `REPLACE(COALESCE(last_modified_time, ''), ' ', 'T') DESC LIMIT 150`

	qctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	rows, err := db.QueryContext(qctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []agySummaryRow
	for rows.Next() {
		var r agySummaryRow
		var rawWS string
		var notIdleInt, killedInt int
		var rawBlob []byte
		if serr := rows.Scan(
			&r.ConversationID, &r.Title, &r.StepCount, &r.LastModifiedTime,
			&rawWS, &r.Status, &r.AgentName,
			&r.ParentConversationID, &r.NestingDepth,
			&notIdleInt, &killedInt, &r.LastUserInputStepIdx,
			&rawBlob,
		); serr != nil {
			return out, serr
		}
		r.ConversationID = strings.TrimSpace(r.ConversationID)
		r.Title = strings.TrimSpace(r.Title)
		r.Status = strings.TrimSpace(r.Status)
		r.AgentName = strings.TrimSpace(r.AgentName)
		r.ParentConversationID = strings.TrimSpace(r.ParentConversationID)
		r.NotFullyIdle = notIdleInt != 0
		r.Killed = killedInt != 0
		rawWS = strings.TrimSpace(rawWS)
		if strings.HasPrefix(rawWS, "[") {
			var list []string
			if json.Unmarshal([]byte(rawWS), &list) == nil && len(list) > 0 {
				r.Workspace = cleanWorkspaceURI(list[0])
			}
		}
		enrichAgySummaryFromProto(&r, rawBlob)
		if r.ConversationID != "" {
			out = append(out, r)
		}
	}
	return out, rows.Err()
}

func enrichAgyWorkflowChildrenFromTaskLogs(ctx context.Context, brainDir, summaryDB string, cutoff time.Time, byConv map[string]*agySummaryRow) {
	needLink := false
	for cid, r := range byConv {
		if r.ParentConversationID == "" || r.ParentConversationID == cid {
			needLink = true
			break
		}
	}
	if !needLink {
		return
	}
	entries, err := os.ReadDir(brainDir)
	if err != nil {
		return
	}
	var needTitles []string
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		parentCID := strings.TrimSpace(ent.Name())
		if parentCID == "" || strings.HasPrefix(parentCID, ".") {
			continue
		}
		tasksDir := filepath.Join(brainDir, parentCID, ".system_generated", "tasks")
		logs, lerr := os.ReadDir(tasksDir)
		if lerr != nil {
			continue
		}
		for _, lg := range logs {
			if lg.IsDir() || !strings.HasSuffix(lg.Name(), ".log") {
				continue
			}
			lpath := filepath.Join(tasksDir, lg.Name())
			fi, serr := os.Stat(lpath)
			if serr != nil || (!fi.ModTime().After(cutoff.Add(-2*time.Hour)) && byConv[parentCID] == nil) {
				continue
			}
			raw, rerr := os.ReadFile(lpath)
			if rerr != nil || len(raw) == 0 || !strings.Contains(string(raw), "[agent:") {
				continue
			}
			if len(raw) > 256*1024 {
				raw = raw[:256*1024]
			}
			for _, m := range agyWorkflowTaskLineRe.FindAllStringSubmatch(string(raw), -1) {
				if len(m) < 4 {
					continue
				}
				childCID := strings.TrimSpace(m[3])
				if childCID == "" || childCID == parentCID {
					continue
				}
				childRow := byConv[childCID]
				if childRow == nil {
					continue
				}
				childRow.IsWorkflowAgent = true
				if childRow.ParentConversationID == "" {
					childRow.ParentConversationID = parentCID
				}
				if agName := strings.TrimSpace(m[1]); agName != "" && childRow.AgentName == "" {
					childRow.AgentName = agName
				}
				if agRole := strings.TrimSpace(m[2]); agRole != "" && childRow.AgentRole == "" {
					childRow.AgentRole = agRole
				}
				if childRow.Title == "" {
					if pr := byConv[parentCID]; pr != nil && pr.Title != "" {
						childRow.Title = pr.Title
					} else if summaryDB != "" {
						needTitles = append(needTitles, parentCID)
					}
				}
			}
		}
	}
	if len(needTitles) > 0 && summaryDB != "" {
		titles := readAgyTitlesByIDs(ctx, summaryDB, needTitles)
		for _, r := range byConv {
			if r.Title == "" && r.ParentConversationID != "" {
				if pt := titles[r.ParentConversationID]; pt != "" {
					r.Title = pt
				}
			}
		}
	}
}

func readAgyTitlesByIDs(ctx context.Context, dbPath string, ids []string) map[string]string {
	out := make(map[string]string)
	if len(ids) == 0 {
		return out
	}
	db, err := openReadOnlySQLite(ctx, dbPath)
	if err != nil {
		return out
	}
	defer db.Close()
	placeholders := make([]string, 0, len(ids))
	args := make([]any, 0, len(ids))
	seen := map[string]bool{}
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		placeholders = append(placeholders, "?")
		args = append(args, id)
	}
	if len(placeholders) == 0 {
		return out
	}
	qctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	rows, err := db.QueryContext(qctx, `SELECT conversation_id, COALESCE(title, '') FROM conversation_summaries WHERE conversation_id IN (`+strings.Join(placeholders, ",")+`)`, args...)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var cid, title string
		if rows.Scan(&cid, &title) == nil && strings.TrimSpace(title) != "" {
			out[strings.TrimSpace(cid)] = strings.TrimSpace(title)
		}
	}
	return out
}

func cleanAgyUserPrompt(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || !contract.HasHumanPrompt(s) {
		return ""
	}
	return contract.CleanUserPrompt(s)
}

func isKilledStatusWord(s string) bool {
	u := strings.ToUpper(strings.TrimSpace(s))
	return strings.Contains(u, "ABORT") || strings.Contains(u, "CANCEL") || strings.Contains(u, "KILLED") || strings.Contains(u, "INTERRUPTED")
}

// normalizeAgyToolArgs unwraps Antigravity transcript.jsonl's stringified JSON
// values inside tool_calls[].args (e.g. `{"Path": "\"foo.go\""}` -> `{"Path": "foo.go"}`)
// so transcript tool_call args match live PreToolUse hook payloads identically.
func normalizeAgyToolArgs(raw any) any {
	m, ok := raw.(map[string]any)
	if !ok {
		return raw
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		if s, isStr := v.(string); isStr {
			trimmed := strings.TrimSpace(s)
			if len(trimmed) >= 2 {
				var parsed any
				if json.Unmarshal([]byte(trimmed), &parsed) == nil {
					out[k] = parsed
					continue
				}
			}
		}
		out[k] = v
	}
	return out
}

func agyArgsIsDaemon(raw any) bool {
	m, ok := raw.(map[string]any)
	if !ok {
		return false
	}
	for _, k := range []string{"IsDaemon", "is_daemon"} {
		v, exists := m[k]
		if !exists || v == nil {
			continue
		}
		switch tv := v.(type) {
		case bool:
			if tv {
				return true
			}
		case string:
			low := strings.ToLower(strings.TrimSpace(tv))
			if low == "true" || low == "1" {
				return true
			}
		case float64:
			if tv == 1 {
				return true
			}
		}
	}
	return false
}

func resolveAgyBgTaskLogPath(transcriptPath, taskID, content string) string {
	var parsedPath string
	if m := agyBgTaskLogRe.FindStringSubmatch(content); len(m) >= 2 {
		parsedPath = cleanWorkspaceURI(m[1])
		if parsedPath != "" {
			if fi, err := os.Stat(parsedPath); err == nil && !fi.IsDir() {
				return parsedPath
			}
		}
	}
	if taskID != "" && transcriptPath != "" {
		shortID := taskID
		if slash := strings.LastIndex(shortID, "/"); slash >= 0 {
			shortID = shortID[slash+1:]
		}
		shortID = strings.TrimSpace(shortID)
		if shortID != "" && !strings.Contains(shortID, "..") && !strings.ContainsAny(shortID, `/\`) {
			logsDir := filepath.Dir(transcriptPath)
			if filepath.Base(logsDir) == "logs" {
				fallback := filepath.Join(filepath.Dir(logsDir), "tasks", shortID+".log")
				if fi, err := os.Stat(fallback); err == nil && !fi.IsDir() {
					return fallback
				}
				if parsedPath == "" {
					return fallback
				}
			}
		}
	}
	return parsedPath
}

func parseAgyTranscriptRuns(path string, isSubagent, hasDBStatus, dbIdle, dbKilled bool, now time.Time) (runs []contract.ReconcileRun, idle bool, idleAt string, killed bool) {
	return parseAgyTranscriptRunsWithDB(path, isSubagent, hasDBStatus, dbIdle, hasDBStatus && !dbIdle, false, dbKilled, now)
}

func parseAgyTranscriptRunsWithDB(path string, isSubagent, hasDBStatus, dbIdle, dbStatusRunning, dbNotFullyIdle, dbKilled bool, now time.Time) (runs []contract.ReconcileRun, idle bool, idleAt string, killed bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, dbIdle, "", dbKilled
	}
	defer f.Close()
	fi, _ := f.Stat()

	type agyToolCall struct {
		ID        string `json:"id"`
		Name      string `json:"name"`
		ToolName  string `json:"tool_name"`
		Arguments any    `json:"arguments"`
		Args      any    `json:"args"`
	}
	type agyLine struct {
		StepIndex       *int          `json:"step_index"`
		Source          string        `json:"source"`
		Type            string        `json:"type"`
		Status          string        `json:"status"`
		CreatedAt       string        `json:"created_at"`
		Model           string        `json:"model"`
		ReasoningEffort string        `json:"reasoning_effort"`
		ThinkingLevel   string        `json:"thinking_level"`
		Effort          string        `json:"effort"`
		InputTokens     int64         `json:"input_tokens"`
		CacheReadTokens int64         `json:"cache_read_tokens"`
		OutputTokens    int64         `json:"output_tokens"`
		Content         string        `json:"content"`
		Thinking        string        `json:"thinking"`
		ToolCalls       []agyToolCall `json:"tool_calls"`
		TruncatedFields []string      `json:"truncated_fields"`
	}

	var fullLoaded bool
	var fullByStepIdx map[int]agyLine
	var fullByLineNum map[int]agyLine
	lookupFullLine := func(stepIdxPtr *int, lnNum int) (agyLine, bool) {
		if !fullLoaded {
			fullLoaded = true
			if filepath.Base(path) == "transcript.jsonl" {
				fullPath := filepath.Join(filepath.Dir(path), "transcript_full.jsonl")
				if ff, ferr := os.Open(fullPath); ferr == nil {
					defer ff.Close()
					fullByStepIdx = make(map[int]agyLine)
					fullByLineNum = make(map[int]agyLine)
					fsc := bufio.NewScanner(ff)
					fsc.Buffer(make([]byte, 64*1024), 16*1024*1024)
					fLine := 0
					for fsc.Scan() {
						fLine++
						fRaw := strings.TrimSpace(fsc.Text())
						if fRaw == "" || (!strings.Contains(fRaw, `"USER_INPUT"`) && !strings.Contains(fRaw, `"PLANNER_RESPONSE"`) && !strings.Contains(fRaw, `"GENERIC"`)) {
							continue
						}
						var fln agyLine
						if json.Unmarshal([]byte(fRaw), &fln) != nil {
							continue
						}
						ft := strings.ToUpper(strings.TrimSpace(fln.Type))
						if ft != "USER_INPUT" && ft != "PLANNER_RESPONSE" && ft != "GENERIC" {
							continue
						}
						if fln.StepIndex != nil {
							fullByStepIdx[*fln.StepIndex] = fln
						}
						fullByLineNum[fLine] = fln
					}
				}
			}
		}
		if stepIdxPtr != nil && fullByStepIdx != nil {
			if got, ok := fullByStepIdx[*stepIdxPtr]; ok {
				return got, true
			}
		}
		if fullByLineNum != nil {
			if got, ok := fullByLineNum[lnNum]; ok {
				return got, true
			}
		}
		return agyLine{}, false
	}

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 8*1024*1024)

	type pendingAgyCall struct {
		key      string
		toolName string
		isAsk    bool
		isDaemon bool
	}
	type agyBgTask struct {
		logPath  string
		isDaemon bool
	}

	var cur *contract.ReconcileRun
	var lastStepTs string
	var lastStepType string
	var lastStepStatus string
	var lastStepHasToolCalls bool
	var lastStepHasContent bool
	var pendingCalls []pendingAgyCall
	hasPendingAskQuestion := false
	daemonByStepIdx := make(map[int]bool)
	activeBgTasks := make(map[string]agyBgTask)

	recomputePendingAsk := func() {
		hasPendingAskQuestion = false
		for _, pc := range pendingCalls {
			if pc.isAsk {
				hasPendingAskQuestion = true
				return
			}
		}
	}

	flushCur := func(finAt string) {
		if cur == nil {
			return
		}
		if !contract.HasHumanPrompt(cur.Prompt) {
			cur.IsBackground = true
		}
		cur.Finalized = true
		if cur.FinalizedAt == "" {
			cur.FinalizedAt = finAt
		}
		runs = append(runs, *cur)
		cur = nil
		clear(activeBgTasks)
		clear(daemonByStepIdx)
	}

	lineNum := 0
	for sc.Scan() {
		lineNum++
		raw := strings.TrimSpace(sc.Text())
		if raw == "" {
			continue
		}
		var ln agyLine
		if json.Unmarshal([]byte(raw), &ln) != nil {
			continue
		}
		typUpper := strings.ToUpper(strings.TrimSpace(ln.Type))
		if len(ln.TruncatedFields) > 0 && (typUpper == "USER_INPUT" || typUpper == "PLANNER_RESPONSE" || typUpper == "GENERIC") {
			if fullLn, ok := lookupFullLine(ln.StepIndex, lineNum); ok {
				ln = fullLn
			}
		}
		stepIdx := lineNum
		if ln.StepIndex != nil && *ln.StepIndex > 0 {
			stepIdx = *ln.StepIndex
		}
		ts := strings.TrimSpace(ln.CreatedAt)
		if ts != "" {
			lastStepTs = ts
		}
		stUpper := strings.ToUpper(strings.TrimSpace(ln.Status))
		lastStepType = typUpper
		lastStepStatus = stUpper
		lastStepHasToolCalls = len(ln.ToolCalls) > 0
		lastStepHasContent = strings.TrimSpace(ln.Content) != ""

		switch typUpper {
		case "USER_INPUT":
			prompt := cleanAgyUserPrompt(ln.Content)
			if prompt == "" {
				continue
			}
			pendingCalls = nil
			hasPendingAskQuestion = false
			// For subagents, keep a single background run unless additional explicit user turns occur.
			if cur != nil && (!isSubagent || len(cur.Steps) > 1) {
				flushCur(lastStepTs)
			}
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
				Key:  fmt.Sprintf("agy:%d:prompt", stepIdx),
				Kind: "user_prompt",
				Ts:   ts,
				Text: prompt,
			})

		case "PLANNER_RESPONSE":
			pendingCalls = nil
			hasPendingAskQuestion = false
			if cur == nil {
				cur = &contract.ReconcileRun{
					CreatedAt:    ts,
					IsBackground: isSubagent,
				}
				if isSubagent {
					cur.BackgroundKind = "subagent"
				}
			}
			mName := strings.TrimSpace(ln.Model)
			if mName != "" && (cur.Model == "" || (len(mName) > len(cur.Model) && strings.HasPrefix(mName, cur.Model+"-"))) {
				cur.Model = mName
			}
			if norm := contract.NormalizeThinkingLevel(firstNonEmpty(ln.ReasoningEffort, ln.ThinkingLevel, ln.Effort)); norm != "" {
				cur.ThinkingLevel = norm
			}
			if isKilledStatusWord(stUpper) {
				cur.Killed = true
				killed = true
			}
			var usage *stepUsage
			if ln.InputTokens > 0 || ln.CacheReadTokens > 0 || ln.OutputTokens > 0 {
				usage = &stepUsage{
					Input:  ln.InputTokens,
					Cache:  ln.CacheReadTokens,
					Output: ln.OutputTokens,
					Total:  ln.InputTokens + ln.CacheReadTokens + ln.OutputTokens,
				}
			}
			startStepLen := len(cur.Steps)
			if strings.TrimSpace(ln.Thinking) != "" {
				cur.Steps = append(cur.Steps, contract.ReconcileStep{
					Key:   fmt.Sprintf("agy:%d:thought", stepIdx),
					Kind:  "thought",
					Ts:    ts,
					Model: mName,
					Text:  strings.TrimSpace(ln.Thinking),
				})
			}
			for tci, tc := range ln.ToolCalls {
				tName := strings.TrimSpace(tc.Name)
				if tName == "" {
					tName = strings.TrimSpace(tc.ToolName)
				}
				rawArgs := tc.Arguments
				if rawArgs == nil {
					rawArgs = tc.Args
				}
				normArgs := normalizeAgyToolArgs(rawArgs)
				argsStr := stringifyAny(normArgs)
				tcKey := strings.TrimSpace(tc.ID)
				if tcKey == "" {
					tcKey = fmt.Sprintf("agy:%d:tc:%d", stepIdx, tci)
				}
				isAsk := contract.IsAskUserQuestionTool(tName)
				isDaemon := agyArgsIsDaemon(normArgs)
				if isDaemon && ln.StepIndex != nil {
					daemonByStepIdx[*ln.StepIndex+1+tci] = true
				}
				pendingCalls = append(pendingCalls, pendingAgyCall{
					key:      tcKey,
					toolName: tName,
					isAsk:    isAsk,
					isDaemon: isDaemon,
				})
				if isAsk {
					hasPendingAskQuestion = true
				}
				cur.Steps = append(cur.Steps, contract.ReconcileStep{
					Key:      tcKey,
					Kind:     "tool_call",
					Ts:       ts,
					Model:    mName,
					ToolName: tName,
					Args:     argsStr,
				})
			}
			if strings.TrimSpace(ln.Content) != "" {
				stField := ""
				if stUpper == "ERROR" {
					stField = "error"
				}
				cur.Steps = append(cur.Steps, contract.ReconcileStep{
					Key:    fmt.Sprintf("agy:%d:resp", stepIdx),
					Kind:   "assistant_response",
					Ts:     ts,
					Model:  mName,
					Status: stField,
					Text:   strings.TrimSpace(ln.Content),
				})
			}
			if usage != nil && len(cur.Steps) > startStepLen {
				applyUsageToStep(&cur.Steps[len(cur.Steps)-1], usage)
			}

		case "GENERIC":
			if cur != nil && stUpper == "RUNNING" {
				if m := agyBgTaskRe.FindStringSubmatch(ln.Content); len(m) >= 2 {
					taskID := strings.TrimSpace(m[1])
					if taskID != "" {
						isDaemon := false
						if ln.StepIndex != nil && daemonByStepIdx[*ln.StepIndex] {
							isDaemon = true
						} else if len(pendingCalls) > 0 && pendingCalls[0].isDaemon {
							isDaemon = true
						}
						activeBgTasks[taskID] = agyBgTask{
							logPath:  resolveAgyBgTaskLogPath(path, taskID, ln.Content),
							isDaemon: isDaemon,
						}
					}
				}
				if len(pendingCalls) > 0 && !pendingCalls[0].isAsk {
					pendingCalls = pendingCalls[1:]
					recomputePendingAsk()
				}
			} else if cur != nil && stUpper != "RUNNING" {
				if m := agyManageTaskDoneRe.FindStringSubmatch(ln.Content); len(m) >= 2 {
					delete(activeBgTasks, strings.TrimSpace(m[1]))
				}
				if len(pendingCalls) > 0 {
					pc := pendingCalls[0]
					pendingCalls = pendingCalls[1:]
					recomputePendingAsk()
					if pc.isAsk {
						resStatus := ""
						if stUpper == "ERROR" || stUpper == "FAILED" {
							resStatus = "error"
						}
						resBody := cleanAgyGenericContent(ln.Content)
						if resBody == "" {
							resBody = "Answered"
						}
						cur.Steps = append(cur.Steps, contract.ReconcileStep{
							Key:      pc.key + ":res",
							Kind:     "tool_result",
							Ts:       ts,
							ToolName: pc.toolName,
							Status:   resStatus,
							Result:   resBody,
						})
					}
				}
			}

		case "SYSTEM_MESSAGE":
			if len(activeBgTasks) > 0 && strings.TrimSpace(ln.Content) != "" {
				for _, m := range agySysMsgSenderRe.FindAllStringSubmatch(ln.Content, -1) {
					if len(m) >= 2 {
						delete(activeBgTasks, strings.TrimSpace(m[1]))
					}
				}
				for _, m := range agySysMsgTaskDoneRe.FindAllStringSubmatch(ln.Content, -1) {
					if len(m) >= 2 {
						delete(activeBgTasks, strings.TrimSpace(m[1]))
					}
				}
			}
		}
	}

	turnCompleted := lastStepType == "PLANNER_RESPONSE" &&
		(lastStepStatus == "DONE" || lastStepStatus == "OK" || lastStepStatus == "COMPLETED" || lastStepStatus == "") &&
		!lastStepHasToolCalls && lastStepHasContent
	turnTerminalErr := lastStepType == "PLANNER_RESPONSE" && lastStepStatus == "ERROR" && !lastStepHasToolCalls
	midTurn := cur != nil && !turnCompleted && !turnTerminalErr && !killed && !dbKilled

	hasActiveBgTask := false
	hasDaemonBgTask := false
	var effectiveMod time.Time
	if fi != nil {
		effectiveMod = fi.ModTime()
	}
	for _, bg := range activeBgTasks {
		if bg.isDaemon {
			hasDaemonBgTask = true
			continue
		}
		hasActiveBgTask = true
		if bg.logPath != "" {
			if lfi, lerr := os.Stat(bg.logPath); lerr == nil && !lfi.IsDir() && lfi.ModTime().After(effectiveMod) {
				effectiveMod = lfi.ModTime()
			}
		}
	}
	hasFreshBgLog := hasActiveBgTask && fi != nil && effectiveMod.After(fi.ModTime())
	dbWaitingOnBg := hasDBStatus && !dbStatusRunning && dbNotFullyIdle && !hasDaemonBgTask

	switch {
	case killed || dbKilled:
		idle = true
	case hasActiveBgTask:
		// An unresolved non-daemon background task in the current turn keeps the run live
		// up to agyBusyIdleAfter past the latest transcript or task-log activity, even
		// after the agent emits a status PLANNER_RESPONSE and waits for wakeup.
		if hasDBStatus && dbIdle && !dbNotFullyIdle && !midTurn {
			if hasFreshBgLog && now.Sub(effectiveMod) <= agyIdleAfter {
				idle = false
			} else {
				idle = true
			}
		} else if !effectiveMod.IsZero() && now.Sub(effectiveMod) > agyBusyIdleAfter {
			idle = true
		} else {
			idle = false
		}
	case dbWaitingOnBg:
		// Antigravity explicitly transitioned status to IDLE while keeping not_fully_idle=1
		// because background work (command/timer/subagent) is still active.
		if !effectiveMod.IsZero() && now.Sub(effectiveMod) > agyBusyIdleAfter {
			idle = true
		} else {
			idle = false
		}
	case hasDBStatus && dbIdle:
		// Guard against transient DB IDLE blips while a tool or user question is pending
		// or the model just emitted tool_calls/tool results moments ago.
		if midTurn && fi != nil && (((lastStepStatus == "RUNNING" || hasPendingAskQuestion) && now.Sub(fi.ModTime()) <= agyBusyIdleAfter) || now.Sub(fi.ModTime()) <= agyIdleAfter) {
			idle = false
		} else {
			idle = true
		}
	case hasDBStatus && !dbIdle:
		if hasDaemonBgTask && !dbStatusRunning && (turnCompleted || turnTerminalErr) {
			idle = true
		} else if (turnCompleted || turnTerminalErr) && !effectiveMod.IsZero() && now.Sub(effectiveMod) > agyDBRunningReplyIdleAfter {
			idle = true
		} else if midTurn && !effectiveMod.IsZero() && now.Sub(effectiveMod) > agyBusyIdleAfter {
			idle = true
		}
	default:
		// No conversation_summaries.db status (e.g. DB absent, locked, or row not flushed yet):
		// wait 2m after a completed final reply, and 30m while tools/model output are outstanding.
		idleAfter := agyBusyIdleAfter
		if turnCompleted || turnTerminalErr {
			idleAfter = agyIdleAfter
		}
		if !effectiveMod.IsZero() && now.Sub(effectiveMod) > idleAfter {
			idle = true
		}
	}

	idleAt = lastStepTs
	if idleAt == "" && !effectiveMod.IsZero() {
		idleAt = effectiveMod.UTC().Format(time.RFC3339Nano)
	}

	if cur != nil {
		if !contract.HasHumanPrompt(cur.Prompt) {
			cur.IsBackground = true
		}
		if dbKilled {
			cur.Killed = true
			killed = true
		}
		if idle {
			cur.Finalized = true
			cur.FinalizedAt = idleAt
		} else if !effectiveMod.IsZero() && (hasActiveBgTask || dbWaitingOnBg) {
			cur.LastActivityAt = effectiveMod.UTC().Format(time.RFC3339Nano)
		}
		runs = append(runs, *cur)
	}
	return runs, idle, idleAt, killed || dbKilled
}

func collectGeminiCLISessions(geminiTmpDir string, cutoff time.Time, forcedIDs map[string]bool, now time.Time) ([]contract.ReconcileSession, bool, bool) {
	fiDir, dirErr := os.Stat(geminiTmpDir)
	if dirErr != nil || !fiDir.IsDir() {
		return nil, false, true
	}
	pattern := filepath.Join(geminiTmpDir, "*", "chats", "session-*.json")
	matches, err := filepath.Glob(pattern)
	if err != nil {
		return nil, true, false
	}
	if len(matches) == 0 {
		return nil, true, true
	}
	var out []contract.ReconcileSession
	for _, p := range matches {
		fi, serr := os.Stat(p)
		if serr != nil || fi.IsDir() {
			continue
		}
		base := filepath.Base(p)
		if !fi.ModTime().After(cutoff) && !matchesAnyForcedID(base, forcedIDs) {
			continue
		}
		sess, ok := parseGeminiCLISessionFile(p, fi.ModTime(), forcedIDs, cutoff, now)
		if ok {
			out = append(out, sess)
		}
	}
	return out, true, true
}

func parseGeminiCLISessionFile(path string, modTime time.Time, forcedIDs map[string]bool, cutoff time.Time, now time.Time) (contract.ReconcileSession, bool) {
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) == 0 {
		return contract.ReconcileSession{}, false
	}
	var doc struct {
		SessionID   string `json:"sessionId"`
		StartTime   string `json:"startTime"`
		LastUpdated string `json:"lastUpdated"`
		Messages    []struct {
			ID        string `json:"id"`
			Timestamp string `json:"timestamp"`
			Type      string `json:"type"`
			Content   any    `json:"content"`
			Model     string `json:"model"`
			Thoughts  []struct {
				Subject     string `json:"subject"`
				Description string `json:"description"`
				Timestamp   string `json:"timestamp"`
			} `json:"thoughts"`
			ToolCalls []struct {
				ID     string `json:"id"`
				Name   string `json:"name"`
				Args   any    `json:"args"`
				Status string `json:"status"`
				Result any    `json:"result"`
			} `json:"toolCalls"`
			Tokens struct {
				Input  int64 `json:"input"`
				Output int64 `json:"output"`
				Cached int64 `json:"cached"`
				Total  int64 `json:"total"`
			} `json:"tokens"`
		} `json:"messages"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return contract.ReconcileSession{}, false
	}
	sid := strings.TrimSpace(doc.SessionID)
	if sid == "" {
		return contract.ReconcileSession{}, false
	}
	if !modTime.After(cutoff) && !forcedIDs[sid] {
		return contract.ReconcileSession{}, false
	}

	var runs []contract.ReconcileRun
	var cur *contract.ReconcileRun
	var lastTs string
	lastWasFinalAssistant := false
	lastHasPendingToolCall := false

	for mi, m := range doc.Messages {
		ts := strings.TrimSpace(m.Timestamp)
		if ts != "" {
			lastTs = ts
		}
		msgKey := strings.TrimSpace(m.ID)
		if msgKey == "" {
			msgKey = fmt.Sprintf("gcli:%d", mi)
		}
		mType := strings.ToLower(strings.TrimSpace(m.Type))
		switch mType {
		case "user":
			prompt := strings.TrimSpace(stringifyTextContent(m.Content))
			if prompt == "" {
				continue
			}
			if cur != nil {
				cur.Finalized = true
				cur.FinalizedAt = lastTs
				runs = append(runs, *cur)
			}
			cur = &contract.ReconcileRun{
				Prompt:    prompt,
				CreatedAt: ts,
			}
			cur.Steps = append(cur.Steps, contract.ReconcileStep{
				Key:  msgKey + ":prompt",
				Kind: "user_prompt",
				Ts:   ts,
				Text: prompt,
			})
			lastWasFinalAssistant = false
			lastHasPendingToolCall = false

		case "gemini", "model", "assistant":
			lastHasPendingToolCall = false
			if cur == nil {
				cur = &contract.ReconcileRun{CreatedAt: ts}
			}
			if m.Model != "" && cur.Model == "" {
				cur.Model = m.Model
			}
			for ti, th := range m.Thoughts {
				tBody := strings.TrimSpace(th.Description)
				if th.Subject != "" && tBody != "" {
					tBody = strings.TrimSpace(th.Subject) + ": " + tBody
				} else if tBody == "" {
					tBody = strings.TrimSpace(th.Subject)
				}
				if tBody == "" {
					continue
				}
				thTs := strings.TrimSpace(th.Timestamp)
				if thTs == "" {
					thTs = ts
				}
				cur.Steps = append(cur.Steps, contract.ReconcileStep{
					Key:   fmt.Sprintf("%s:thought:%d", msgKey, ti),
					Kind:  "thought",
					Ts:    thTs,
					Model: m.Model,
					Text:  tBody,
				})
			}
			for tci, tc := range m.ToolCalls {
				tcID := strings.TrimSpace(tc.ID)
				if tcID == "" {
					tcID = fmt.Sprintf("%s:tc:%d", msgKey, tci)
				}
				resStr := stringifyAny(tc.Result)
				stLow := strings.ToLower(strings.TrimSpace(tc.Status))
				callStatus := ""
				callText := ""
				if contract.IsWaitingForUserStatus(stLow) && resStr == "" {
					callStatus = contract.StepStatusWaitingForUser
					if tNameTrim := strings.TrimSpace(tc.Name); tNameTrim != "" && !contract.IsAskUserQuestionTool(tNameTrim) {
						callText = "Waiting for approval: " + tNameTrim
					}
				}
				cur.Steps = append(cur.Steps, contract.ReconcileStep{
					Key:      tcID + ":call",
					Kind:     "tool_call",
					Ts:       ts,
					Model:    m.Model,
					ToolName: tc.Name,
					Status:   callStatus,
					Text:     callText,
					Args:     stringifyAny(tc.Args),
				})
				isTerminalTool := resStr != "" || stLow == "error" || stLow == "failed" || stLow == "success" || stLow == "completed" || stLow == "cancelled" || stLow == "canceled"
				if isTerminalTool {
					evSt := ""
					if stLow == "error" || stLow == "failed" {
						evSt = "error"
					} else if stLow == "cancelled" || stLow == "canceled" {
						evSt = "canceled"
					}
					cur.Steps = append(cur.Steps, contract.ReconcileStep{
						Key:      tcID + ":res",
						Kind:     "tool_result",
						Ts:       ts,
						ToolName: tc.Name,
						Status:   evSt,
						Result:   resStr,
					})
				} else {
					lastHasPendingToolCall = true
				}
			}
			text := strings.TrimSpace(stringifyTextContent(m.Content))
			if text != "" {
				cur.Steps = append(cur.Steps, contract.ReconcileStep{
					Key:             msgKey + ":resp",
					Kind:            "assistant_response",
					Ts:              ts,
					Model:           m.Model,
					Text:            text,
					InputTokens:     m.Tokens.Input,
					OutputTokens:    m.Tokens.Output,
					CacheReadTokens: m.Tokens.Cached,
					TotalTokens:     m.Tokens.Total,
				})
				lastWasFinalAssistant = len(m.ToolCalls) == 0
			} else {
				lastWasFinalAssistant = false
			}
		}
	}

	idleAt := strings.TrimSpace(doc.LastUpdated)
	if idleAt == "" {
		idleAt = lastTs
	}
	if idleAt == "" {
		idleAt = modTime.UTC().Format(time.RFC3339Nano)
	}
	idleTimeout := 2 * time.Minute
	if lastHasPendingToolCall {
		idleTimeout = agyBusyIdleAfter
	}
	idle := lastWasFinalAssistant || now.Sub(modTime) > idleTimeout
	if cur != nil {
		if idle {
			cur.Finalized = true
			cur.FinalizedAt = idleAt
		}
		runs = append(runs, *cur)
	}
	for i := range runs {
		if !contract.HasHumanPrompt(runs[i].Prompt) {
			runs[i].IsBackground = true
		}
	}
	return contract.ReconcileSession{
		Harness:           "gemini-cli",
		SessionID:         "gemini-agent-" + sanitizeClientID(sid),
		ConversationID:    sid,
		Idle:              idle,
		IdleAt:            idleAt,
		CreateMissingRuns: false,
		Runs:              runs,
	}, true
}

func matchesAnyForcedID(haystack string, forced map[string]bool) bool {
	for id := range forced {
		if id != "" && strings.Contains(haystack, id) {
			return true
		}
	}
	return false
}

func cleanAgyGenericContent(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	lines := strings.Split(s, "\n")
	idx := 0
	for idx < len(lines) {
		trimmed := strings.TrimSpace(lines[idx])
		if strings.HasPrefix(trimmed, "Created At:") || strings.HasPrefix(trimmed, "Completed At:") {
			idx++
			continue
		}
		break
	}
	return strings.TrimSpace(strings.Join(lines[idx:], "\n"))
}
