package reconcile

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
)

const (
	// codexIdleAfter closes a turn whose rollout file stopped growing without
	// writing a task_complete or turn_aborted event.
	codexIdleAfter = 2 * time.Minute
	// codexBusyIdleAfter is the limit while a tool call or model reply is
	// outstanding (or active_chat_turns marks the thread running).
	codexBusyIdleAfter = 30 * time.Minute
)

var reTrailingUUID = regexp.MustCompile(`([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})$`)

type codexThreadMeta struct {
	ID            string
	RolloutPath   string
	IndexTitle    string
	CatalogTitle  string
	ThreadName    string
	FirstMsgTitle string
	Cwd           string
	GitBranch     string
	GitOriginURL  string
	AgentNickname   string
	AgentRole       string
	Model           string
	ReasoningEffort string
	ThreadSource    string
	ParentID      string
	ActiveInDB    bool
}

func resolveCodexDirs(opt Options) (codexRoot string, sessionRoots []string) {
	home, _ := os.UserHomeDir()
	explicitSess := strings.TrimSpace(opt.CodexSessionsDir)
	if explicitSess == "" {
		if envSess, ok := os.LookupEnv("STEP23_CODEX_SESSIONS_DIR"); ok {
			if strings.EqualFold(strings.TrimSpace(envSess), "none") {
				return "", nil
			}
			explicitSess = expandHome(envSess, home)
		}
	}
	dir := strings.TrimSpace(opt.CodexDir)
	if dir == "" {
		if env, ok := os.LookupEnv("STEP23_CODEX_DIR"); ok {
			if strings.EqualFold(strings.TrimSpace(env), "none") {
				return "", nil
			}
			dir = expandHome(env, home)
		} else if explicitSess != "" {
			cleanSess := filepath.Clean(explicitSess)
			if filepath.Base(cleanSess) == "sessions" {
				dir = filepath.Dir(cleanSess)
			}
			return dir, []string{cleanSess}
		} else if ch, ok := os.LookupEnv("CODEX_HOME"); ok && !opt.Hermetic {
			if strings.EqualFold(strings.TrimSpace(ch), "none") {
				return "", nil
			}
			dir = expandHome(ch, home)
		} else if home != "" && !opt.Hermetic {
			dir = filepath.Join(home, ".codex")
		}
	}
	if explicitSess != "" {
		return dir, []string{filepath.Clean(explicitSess)}
	}
	if dir == "" {
		return "", nil
	}
	return dir, []string{
		filepath.Join(dir, "sessions"),
		filepath.Join(dir, "archived_sessions"),
	}
}

func collectCodexSessions(ctx context.Context, opt Options, cutoff time.Time, forcedConvIDs map[string]bool, gitCache map[string]gitMeta) ([]contract.ReconcileSession, bool) {
	root, sessRoots := resolveCodexDirs(opt)
	if root == "" && len(sessRoots) == 0 {
		return nil, false
	}

	now := time.Now().UTC()
	metaByID := make(map[string]*codexThreadMeta)
	ensureMeta := func(id string) *codexThreadMeta {
		m := metaByID[id]
		if m == nil {
			m = &codexThreadMeta{ID: id}
			metaByID[id] = m
		}
		return m
	}

	if root != "" {
		if fi, err := os.Stat(root); err == nil && fi.IsDir() {
			readCodexSessionIndex(filepath.Join(root, "session_index.jsonl"), ensureMeta)
			readCodexStateSQLite(ctx, root, ensureMeta)
			readCodexDesktopCatalogSQLite(ctx, filepath.Join(root, "sqlite", "codex.db"), now, ensureMeta)
		}
	}

	seenPaths := make(map[string]bool)
	var candidateFiles []string
	addCandidate := func(p string) {
		clean := filepath.Clean(p)
		if clean == "" || seenPaths[clean] {
			return
		}
		seenPaths[clean] = true
		candidateFiles = append(candidateFiles, clean)
	}

	storeInspected := false
	for _, sessRoot := range sessRoots {
		sfi, serr := os.Stat(sessRoot)
		if serr != nil || !sfi.IsDir() {
			continue
		}
		storeInspected = true
		_ = filepath.WalkDir(sessRoot, func(p string, d fs.DirEntry, werr error) error {
			if werr != nil || ctx.Err() != nil {
				return nil
			}
			if d.IsDir() {
				rel, _ := filepath.Rel(sessRoot, p)
				if strings.Count(rel, string(filepath.Separator)) > 5 {
					return filepath.SkipDir
				}
				return nil
			}
			base := d.Name()
			if !strings.HasSuffix(base, ".jsonl") {
				return nil
			}
			info, ierr := d.Info()
			if ierr != nil {
				return nil
			}
			tid := codexThreadIDFromPath(p)
			tm := metaByID[tid]
			isActive := tm != nil && tm.ActiveInDB
			if info.ModTime().After(cutoff) || isActive || forcedConvIDs[tid] || matchesAnyForcedID(p, forcedConvIDs) {
				addCandidate(p)
			}
			return nil
		})
	}

	for id, tm := range metaByID {
		if tm.RolloutPath == "" {
			continue
		}
		p := filepath.Clean(tm.RolloutPath)
		if seenPaths[p] {
			continue
		}
		info, ierr := os.Stat(p)
		if ierr != nil || info.IsDir() {
			continue
		}
		if info.ModTime().After(cutoff) || tm.ActiveInDB || forcedConvIDs[id] || matchesAnyForcedID(p, forcedConvIDs) {
			addCandidate(p)
		}
	}

	sort.Strings(candidateFiles)
	var out []contract.ReconcileSession
	for _, fp := range candidateFiles {
		if ctx.Err() != nil {
			break
		}
		if sess, ok := parseCodexSessionFile(fp, metaByID, gitCache, now); ok {
			out = append(out, sess)
		}
	}
	return out, storeInspected
}

func codexThreadIDFromPath(path string) string {
	stem := strings.TrimSuffix(filepath.Base(path), ".jsonl")
	if m := reTrailingUUID.FindStringSubmatch(stem); len(m) == 2 {
		return strings.ToLower(m[1])
	}
	return stem
}

func readCodexSessionIndex(indexPath string, ensureMeta func(string) *codexThreadMeta) {
	f, err := os.Open(indexPath)
	if err != nil {
		return
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 16*1024), 1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var row struct {
			ID         string `json:"id"`
			ThreadName string `json:"thread_name"`
		}
		if json.Unmarshal([]byte(line), &row) != nil {
			continue
		}
		id := strings.TrimSpace(row.ID)
		if id == "" {
			continue
		}
		m := ensureMeta(id)
		if tn := strings.TrimSpace(row.ThreadName); tn != "" {
			m.IndexTitle = tn
		}
	}
}

func findLatestCodexStateDB(root string) string {
	entries, err := os.ReadDir(root)
	if err != nil {
		return ""
	}
	bestPath := ""
	bestNum := -1
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, "state_") || !strings.HasSuffix(name, ".sqlite") {
			continue
		}
		mid := strings.TrimSuffix(strings.TrimPrefix(name, "state_"), ".sqlite")
		n, nerr := strconv.Atoi(mid)
		if nerr != nil {
			n = 0
		}
		if n > bestNum {
			bestNum = n
			bestPath = filepath.Join(root, name)
		}
	}
	return bestPath
}

func sqliteTableColumns(ctx context.Context, db *sql.DB, table string) map[string]bool {
	cols := make(map[string]bool)
	qctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	rows, err := db.QueryContext(qctx, "PRAGMA table_info("+table+")")
	if err != nil {
		return cols
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, ctype string
		var notNull int
		var dflt sql.NullString
		var pk int
		if rows.Scan(&cid, &name, &ctype, &notNull, &dflt, &pk) == nil && name != "" {
			cols[strings.ToLower(name)] = true
		}
	}
	return cols
}

func readCodexStateSQLite(ctx context.Context, root string, ensureMeta func(string) *codexThreadMeta) {
	dbPath := findLatestCodexStateDB(root)
	if dbPath == "" {
		return
	}
	db, err := openReadOnlySQLite(ctx, dbPath)
	if err != nil {
		return
	}
	defer db.Close()

	tCols := sqliteTableColumns(ctx, db, "threads")
	if tCols["id"] {
		colOrEmpty := func(col string) string {
			if tCols[col] {
				return "COALESCE(CAST(" + col + " AS TEXT), '')"
			}
			return "''"
		}
		q := fmt.Sprintf(
			"SELECT id, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s FROM threads",
			colOrEmpty("rollout_path"),
			colOrEmpty("cwd"),
			colOrEmpty("name"),
			colOrEmpty("title"),
			colOrEmpty("git_branch"),
			colOrEmpty("git_origin_url"),
			colOrEmpty("agent_nickname"),
			colOrEmpty("agent_role"),
			colOrEmpty("model"),
			colOrEmpty("reasoning_effort"),
			colOrEmpty("thread_source"),
			colOrEmpty("attached_thread_parent_id"),
		)
		qctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		rows, qerr := db.QueryContext(qctx, q)
		if qerr == nil {
			for rows.Next() {
				var id, rolloutPath, cwd, name, title, gitBranch, gitOrigin, nick, role, model, effort, threadSrc, attachedParent string
				if rows.Scan(&id, &rolloutPath, &cwd, &name, &title, &gitBranch, &gitOrigin, &nick, &role, &model, &effort, &threadSrc, &attachedParent) != nil {
					continue
				}
				id = strings.TrimSpace(id)
				if id == "" {
					continue
				}
				m := ensureMeta(id)
				if strings.TrimSpace(rolloutPath) != "" {
					m.RolloutPath = strings.TrimSpace(rolloutPath)
				}
				if strings.TrimSpace(cwd) != "" {
					m.Cwd = strings.TrimSpace(cwd)
				}
				if strings.TrimSpace(name) != "" {
					m.ThreadName = strings.TrimSpace(name)
				}
				if strings.TrimSpace(title) != "" {
					m.FirstMsgTitle = strings.TrimSpace(title)
				}
				if strings.TrimSpace(gitBranch) != "" {
					m.GitBranch = strings.TrimSpace(gitBranch)
				}
				if strings.TrimSpace(gitOrigin) != "" {
					m.GitOriginURL = strings.TrimSpace(gitOrigin)
				}
				if strings.TrimSpace(nick) != "" {
					m.AgentNickname = strings.TrimSpace(nick)
				}
				if strings.TrimSpace(role) != "" {
					m.AgentRole = strings.TrimSpace(role)
				}
				if strings.TrimSpace(model) != "" {
					m.Model = strings.TrimSpace(model)
				}
				if norm := contract.NormalizeThinkingLevel(effort); norm != "" {
					m.ReasoningEffort = norm
				}
				if strings.TrimSpace(threadSrc) != "" {
					m.ThreadSource = strings.TrimSpace(threadSrc)
				}
				if strings.TrimSpace(attachedParent) != "" {
					m.ParentID = strings.TrimSpace(attachedParent)
				}
			}
			_ = rows.Close()
		}
		cancel()
	}

	eCols := sqliteTableColumns(ctx, db, "thread_spawn_edges")
	if eCols["parent_thread_id"] && eCols["child_thread_id"] {
		qctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		rows, qerr := db.QueryContext(qctx, "SELECT COALESCE(parent_thread_id, ''), COALESCE(child_thread_id, '') FROM thread_spawn_edges")
		if qerr == nil {
			for rows.Next() {
				var parentID, childID string
				if rows.Scan(&parentID, &childID) == nil {
					parentID = strings.TrimSpace(parentID)
					childID = strings.TrimSpace(childID)
					if childID != "" && parentID != "" && childID != parentID {
						m := ensureMeta(childID)
						if m.ParentID == "" {
							m.ParentID = parentID
						}
					}
				}
			}
			_ = rows.Close()
		}
		cancel()
	}
}

func readCodexDesktopCatalogSQLite(ctx context.Context, dbPath string, now time.Time, ensureMeta func(string) *codexThreadMeta) {
	if _, err := os.Stat(dbPath); err != nil {
		return
	}
	db, err := openReadOnlySQLite(ctx, dbPath)
	if err != nil {
		return
	}
	defer db.Close()

	cCols := sqliteTableColumns(ctx, db, "local_thread_catalog")
	if cCols["thread_id"] {
		colOrEmpty := func(col string) string {
			if cCols[col] {
				return "COALESCE(CAST(" + col + " AS TEXT), '')"
			}
			return "''"
		}
		q := fmt.Sprintf(
			"SELECT thread_id, %s, %s, %s FROM local_thread_catalog",
			colOrEmpty("display_title"),
			colOrEmpty("cwd"),
			colOrEmpty("git_branch"),
		)
		qctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		rows, qerr := db.QueryContext(qctx, q)
		if qerr == nil {
			for rows.Next() {
				var tid, dispTitle, cwd, gitBranch string
				if rows.Scan(&tid, &dispTitle, &cwd, &gitBranch) != nil {
					continue
				}
				tid = strings.TrimSpace(tid)
				if tid == "" {
					continue
				}
				m := ensureMeta(tid)
				if strings.TrimSpace(dispTitle) != "" && dispTitle != "None" {
					m.CatalogTitle = strings.TrimSpace(dispTitle)
				}
				if m.Cwd == "" && strings.TrimSpace(cwd) != "" && cwd != "None" {
					m.Cwd = strings.TrimSpace(cwd)
				}
				if m.GitBranch == "" && strings.TrimSpace(gitBranch) != "" && gitBranch != "None" {
					m.GitBranch = strings.TrimSpace(gitBranch)
				}
			}
			_ = rows.Close()
		}
		cancel()
	}

	aCols := sqliteTableColumns(ctx, db, "active_chat_turns")
	if aCols["thread_id"] {
		obsCol := "0"
		if aCols["observed_at_ms"] {
			obsCol = "COALESCE(observed_at_ms, 0)"
		}
		qctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		rows, qerr := db.QueryContext(qctx, "SELECT COALESCE(thread_id, ''), "+obsCol+" FROM active_chat_turns")
		if qerr == nil {
			nowMS := now.UnixMilli()
			maxAgeMS := codexBusyIdleAfter.Milliseconds()
			for rows.Next() {
				var tid string
				var obsMS int64
				if rows.Scan(&tid, &obsMS) == nil {
					tid = strings.TrimSpace(tid)
					if tid == "" {
						continue
					}
					if obsMS <= 0 || nowMS-obsMS <= maxAgeMS {
						ensureMeta(tid).ActiveInDB = true
					}
				}
			}
			_ = rows.Close()
		}
		cancel()
	}
}

func isCodexSystemUserBlock(raw string) bool {
	s := strings.TrimSpace(raw)
	if s == "" {
		return true
	}
	if strings.HasPrefix(s, "# AGENTS.md instructions for ") ||
		strings.HasPrefix(s, "# AGENTS.md instructions") ||
		strings.HasPrefix(s, "<INSTRUCTIONS>") ||
		strings.HasPrefix(s, "<environment_context>") ||
		strings.HasPrefix(s, "<permissions instructions>") ||
		strings.HasPrefix(s, "<collaboration_mode>") ||
		strings.HasPrefix(s, "<user_instructions>") ||
		strings.HasPrefix(s, "<skills_instructions>") ||
		strings.HasPrefix(s, "<app-context>") ||
		strings.HasPrefix(s, "<subagent_notification>") ||
		strings.HasPrefix(s, "<turn_aborted>") {
		return true
	}
	return !contract.HasHumanPrompt(s)
}

func extractCodexUserPrompt(content any) string {
	switch v := content.(type) {
	case string:
		s := strings.TrimSpace(v)
		if isCodexSystemUserBlock(s) {
			return ""
		}
		return s
	case []any:
		var parts []string
		for _, item := range v {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			typ := strings.ToLower(strings.TrimSpace(strField(m, "type")))
			if typ != "" && typ != "input_text" && typ != "text" {
				continue
			}
			txt := strings.TrimSpace(strField(m, "text"))
			if txt == "" || isCodexSystemUserBlock(txt) {
				continue
			}
			parts = append(parts, txt)
		}
		joined := strings.TrimSpace(strings.Join(parts, "\n\n"))
		if isCodexSystemUserBlock(joined) {
			return ""
		}
		return joined
	}
	return ""
}

func extractCodexReasoningSummary(payload map[string]any) string {
	var parts []string
	if sumList, ok := payload["summary"].([]any); ok {
		for _, item := range sumList {
			switch v := item.(type) {
			case string:
				if strings.TrimSpace(v) != "" {
					parts = append(parts, strings.TrimSpace(v))
				}
			case map[string]any:
				if t := strings.TrimSpace(firstNonEmpty(strField(v, "text"), strField(v, "summary_text"))); t != "" {
					parts = append(parts, t)
				}
			}
		}
	}
	if len(parts) == 0 {
		if cList, ok := payload["content"].([]any); ok {
			for _, item := range cList {
				if m, ok := item.(map[string]any); ok {
					if t := strings.TrimSpace(strField(m, "text")); t != "" {
						parts = append(parts, t)
					}
				}
			}
		}
	}
	return strings.TrimSpace(strings.Join(parts, "\n\n"))
}

func parseCodexSubagentSource(src any) (isSub bool, parentID, nickname, role string) {
	switch v := src.(type) {
	case string:
		low := strings.ToLower(strings.TrimSpace(v))
		if strings.HasPrefix(low, "subagent") {
			return true, "", "", strings.TrimPrefix(low, "subagent:")
		}
	case map[string]any:
		subVal, hasSub := v["subagent"]
		if !hasSub {
			return false, "", "", ""
		}
		isSub = true
		switch sv := subVal.(type) {
		case string:
			role = strings.TrimSpace(sv)
		case map[string]any:
			if ts, ok := sv["thread_spawn"].(map[string]any); ok {
				parentID = strings.TrimSpace(firstNonEmpty(strField(ts, "parent_thread_id"), strField(ts, "parent_session_id")))
				nickname = strings.TrimSpace(strField(ts, "agent_nickname"))
				role = strings.TrimSpace(strField(ts, "agent_role"))
			} else {
				parentID = strings.TrimSpace(firstNonEmpty(strField(sv, "parent_thread_id"), strField(sv, "parent_session_id")))
				nickname = strings.TrimSpace(strField(sv, "agent_nickname"))
				role = strings.TrimSpace(strField(sv, "agent_role"))
			}
		}
	}
	return isSub, parentID, nickname, role
}

func codexUsageFromMap(u map[string]any) *stepUsage {
	if u == nil {
		return nil
	}
	inRaw := int64Field(u, "input_tokens")
	cachedIn := int64Field(u, "cached_input_tokens")
	cacheWrite := int64Field(u, "cache_write_input_tokens")
	outTok := int64Field(u, "output_tokens")
	totTok := int64Field(u, "total_tokens")
	if inRaw <= 0 && cachedIn <= 0 && outTok <= 0 && totTok <= 0 {
		return nil
	}
	uncachedIn := inRaw
	if cachedIn > 0 && inRaw >= cachedIn {
		// In OpenAI / Codex usage records, cached_input_tokens is a subset of input_tokens.
		uncachedIn = inRaw - cachedIn
	}
	uncachedIn += cacheWrite
	if totTok <= 0 {
		totTok = uncachedIn + cachedIn + outTok
	}
	return &stepUsage{
		Input:  uncachedIn,
		Cache:  cachedIn,
		Output: outTok,
		Total:  totTok,
	}
}

func int64Field(m map[string]any, key string) int64 {
	if m == nil {
		return 0
	}
	switch v := m[key].(type) {
	case float64:
		return int64(v)
	case int64:
		return v
	case int:
		return int64(v)
	case json.Number:
		n, _ := v.Int64()
		return n
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		return n
	}
	return 0
}

func addUsageToStep(st *contract.ReconcileStep, u *stepUsage) {
	if st == nil || u == nil {
		return
	}
	st.InputTokens += u.Input
	st.CacheReadTokens += u.Cache
	st.OutputTokens += u.Output
	st.TotalTokens += u.Total
}

func detectCodexToolError(resText string) string {
	s := strings.TrimSpace(resText)
	if s == "" {
		return ""
	}
	if strings.Contains(s, `"isError":true`) || strings.Contains(s, `"is_error":true`) {
		return "error"
	}
	if strings.HasPrefix(s, "failed to parse function arguments:") {
		return "error"
	}
	for _, ln := range strings.Split(s, "\n") {
		t := strings.TrimSpace(ln)
		if strings.HasPrefix(t, "Process exited with code ") {
			codeStr := strings.TrimSpace(strings.TrimPrefix(t, "Process exited with code "))
			if code, err := strconv.Atoi(codeStr); err == nil && code != 0 {
				return "error"
			}
			break
		}
		if strings.HasPrefix(t, "Exit code: ") {
			codeStr := strings.TrimSpace(strings.TrimPrefix(t, "Exit code: "))
			if code, err := strconv.Atoi(codeStr); err == nil && code != 0 {
				return "error"
			}
			break
		}
	}
	return ""
}

func parseCodexSessionFile(path string, metaByID map[string]*codexThreadMeta, gitCache map[string]gitMeta, now time.Time) (contract.ReconcileSession, bool) {
	f, err := os.Open(path)
	if err != nil {
		return contract.ReconcileSession{}, false
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return contract.ReconcileSession{}, false
	}

	pathThreadID := codexThreadIDFromPath(path)

	var (
		fileSessionID  string
		parentConv     string
		agentName      string
		agentRole      string
		isSub          bool
		cwd            string
		gitBranch      string
		gitRepo        string
		curModel       string
		curEffort      string
		lastTs         string
		curTurnID      string
		turnOpen       bool
		turnDone       bool
		lastTurnKilled bool
		pendingTools   int
		awaitingReply  bool
		hasTokenRecord bool
	)

	var runs []contract.ReconcileRun
	var cur *contract.ReconcileRun
	toolNames := make(map[string]string)
	seenStepKeys := make(map[string]bool)
	seenRespIDs := make(map[string]bool)
	var prevTotalTokenCount int64

	hasModelOrToolWork := func(r *contract.ReconcileRun) bool {
		if r == nil {
			return false
		}
		for _, st := range r.Steps {
			if st.Kind != "user_prompt" {
				return true
			}
		}
		return false
	}

	startOrReuseTurnForPrompt := func(promptText, turnID, rowKey, ts string) {
		promptText = strings.TrimSpace(promptText)
		if promptText == "" || isCodexSystemUserBlock(promptText) {
			return
		}
		if cur != nil && cur.Prompt != "" {
			sameTurn := turnID != "" && curTurnID != "" && turnID == curTurnID
			samePrompt := strings.TrimSpace(cur.Prompt) == promptText
			if (sameTurn && samePrompt) || (samePrompt && !hasModelOrToolWork(cur)) {
				return
			}
		}
		if cur != nil && (cur.Prompt != "" || len(cur.Steps) > 0) {
			if !cur.Finalized {
				cur.Finalized = true
				cur.FinalizedAt = firstNonEmpty(lastTs, ts)
			}
			runs = append(runs, *cur)
			cur = nil
		}
		if cur == nil {
			cur = &contract.ReconcileRun{
				Prompt:        promptText,
				CreatedAt:     ts,
				Model:         curModel,
				ThinkingLevel: curEffort,
				IsBackground:  isSub,
			}
			if isSub {
				cur.BackgroundKind = "subagent"
			}
		} else {
			cur.Prompt = promptText
			if cur.CreatedAt == "" {
				cur.CreatedAt = ts
			}
			if cur.Model == "" && curModel != "" {
				cur.Model = curModel
			}
			if cur.ThinkingLevel == "" && curEffort != "" {
				cur.ThinkingLevel = curEffort
			}
		}
		if turnID != "" {
			curTurnID = turnID
		}
		pKey := "cx:prompt:" + firstNonEmpty(turnID, rowKey)
		if !seenStepKeys[pKey] {
			seenStepKeys[pKey] = true
			cur.Steps = append(cur.Steps, contract.ReconcileStep{
				Key:  pKey,
				Kind: "user_prompt",
				Ts:   ts,
				Text: promptText,
			})
		}
		turnDone = false
		lastTurnKilled = false
		pendingTools = 0
		awaitingReply = true
	}

	ensureCurRun := func(ts string) *contract.ReconcileRun {
		if cur == nil {
			cur = &contract.ReconcileRun{
				CreatedAt:     ts,
				Model:         curModel,
				ThinkingLevel: curEffort,
				IsBackground:  isSub,
			}
			if isSub {
				cur.BackgroundKind = "subagent"
			}
		}
		if cur.Model == "" && curModel != "" {
			cur.Model = curModel
		}
		if cur.ThinkingLevel == "" && curEffort != "" {
			cur.ThinkingLevel = curEffort
		}
		return cur
	}

	attachUsage := func(u *stepUsage) {
		if u == nil || cur == nil || len(cur.Steps) == 0 {
			return
		}
		for i := len(cur.Steps) - 1; i >= 0; i-- {
			k := cur.Steps[i].Kind
			if k == "assistant_response" || k == "thought" || k == "tool_call" {
				addUsageToStep(&cur.Steps[i], u)
				return
			}
		}
	}

	reader := bufio.NewReaderSize(f, 64*1024)
	lineNum := 0
	for {
		rawBytes, rerr := reader.ReadBytes('\n')
		if len(rawBytes) == 0 && rerr != nil {
			break
		}
		lineNum++
		rawBytes = bytes.TrimSpace(rawBytes)
		if len(rawBytes) == 0 {
			if rerr == io.EOF {
				break
			}
			continue
		}

		var env struct {
			Timestamp string         `json:"timestamp"`
			Type      string         `json:"type"`
			Payload   map[string]any `json:"payload"`
		}
		if json.Unmarshal(rawBytes, &env) != nil {
			if rerr == io.EOF {
				break
			}
			continue
		}

		ts := strings.TrimSpace(env.Timestamp)
		if ts != "" {
			lastTs = ts
		}
		pl := env.Payload
		if pl == nil {
			if rerr == io.EOF {
				break
			}
			continue
		}
		rowKey := fmt.Sprintf("L%d", lineNum)

		switch strings.ToLower(strings.TrimSpace(env.Type)) {
		case "session_meta":
			if sid := firstNonEmpty(strField(pl, "id"), strField(pl, "session_id")); sid != "" && fileSessionID == "" {
				fileSessionID = sid
			}
			if c := strField(pl, "cwd"); c != "" && cwd == "" {
				cwd = c
			}
			if gitMap, ok := pl["git"].(map[string]any); ok {
				if b := strField(gitMap, "branch"); b != "" && gitBranch == "" {
					gitBranch = b
				}
				if ru := strField(gitMap, "repository_url"); ru != "" && gitRepo == "" {
					gitRepo = normalizeRepoURL(ru)
				}
			}
			if nick := strField(pl, "agent_nickname"); nick != "" && agentName == "" {
				agentName = nick
			}
			if role := strField(pl, "agent_role"); role != "" && agentRole == "" {
				agentRole = role
			}
			if sub, pID, nick, role := parseCodexSubagentSource(pl["source"]); sub {
				isSub = true
				if pID != "" && parentConv == "" {
					parentConv = pID
				}
				if nick != "" && agentName == "" {
					agentName = nick
				}
				if role != "" && agentRole == "" {
					agentRole = role
				}
			}
			if tSrc := strings.ToLower(strings.TrimSpace(strField(pl, "thread_source"))); strings.Contains(tSrc, "subagent") {
				isSub = true
			}
			if pID := firstNonEmpty(strField(pl, "parent_thread_id"), strField(pl, "parent_session_id")); pID != "" && parentConv == "" {
				parentConv = pID
				isSub = true
			}

		case "turn_context":
			if tid := strField(pl, "turn_id"); tid != "" {
				if cur != nil && curTurnID != "" && curTurnID != tid && (cur.Prompt != "" || len(cur.Steps) > 0) {
					if !cur.Finalized {
						cur.Finalized = true
						cur.FinalizedAt = ts
					}
					runs = append(runs, *cur)
					cur = nil
				}
				curTurnID = tid
			}
			if c := strField(pl, "cwd"); c != "" && cwd == "" {
				cwd = c
			}
			if m := strField(pl, "model"); m != "" {
				curModel = m
				if cur != nil && cur.Model == "" {
					cur.Model = m
				}
			}
			rawEffort := firstNonEmpty(
				strField(pl, "effort"),
				strField(pl, "reasoning_effort"),
				strField(pl, "reasoningEffort"),
				strField(pl, "thinking_level"),
				strField(pl, "thinkingLevel"),
			)
			if rawEffort == "" {
				if cm, ok := pl["collaboration_mode"].(map[string]any); ok {
					if settings, ok := cm["settings"].(map[string]any); ok {
						rawEffort = firstNonEmpty(
							strField(settings, "reasoning_effort"),
							strField(settings, "reasoningEffort"),
							strField(settings, "effort"),
							strField(settings, "thinking_level"),
						)
					}
				}
			}
			if norm := contract.NormalizeThinkingLevel(rawEffort); norm != "" {
				curEffort = norm
				if cur != nil {
					cur.ThinkingLevel = norm
				}
			}

		case "token_usage_record":
			respID := strField(pl, "response_id")
			if respID != "" && seenRespIDs[respID] {
				break
			}
			if respID != "" {
				seenRespIDs[respID] = true
			}
			if uMap, ok := pl["usage"].(map[string]any); ok {
				if u := codexUsageFromMap(uMap); u != nil {
					hasTokenRecord = true
					attachUsage(u)
				}
			}

		case "event_msg":
			pt := strings.ToLower(strings.TrimSpace(strField(pl, "type")))
			turnID := strField(pl, "turn_id")
			switch pt {
			case "task_started", "turn_started":
				if cur != nil && turnID != "" && curTurnID != "" && curTurnID != turnID && (cur.Prompt != "" || len(cur.Steps) > 0) {
					if !cur.Finalized {
						cur.Finalized = true
						cur.FinalizedAt = ts
					}
					runs = append(runs, *cur)
					cur = nil
				}
				if turnID != "" {
					curTurnID = turnID
				}
				turnOpen = true
				turnDone = false
				lastTurnKilled = false
				awaitingReply = true

			case "thread_settings_applied":
				if tsMap, ok := pl["thread_settings"].(map[string]any); ok {
					if m := strField(tsMap, "model"); m != "" && curModel == "" {
						curModel = m
						if cur != nil && cur.Model == "" {
							cur.Model = m
						}
					}
					if c := strField(tsMap, "cwd"); c != "" && cwd == "" {
						cwd = c
					}
				}

			case "user_message":
				msg := firstNonEmpty(strField(pl, "message"), strField(pl, "text"))
				startOrReuseTurnForPrompt(msg, turnID, rowKey, ts)

			case "item_completed":
				if item, ok := pl["item"].(map[string]any); ok {
					iType := strings.ToLower(strings.TrimSpace(strField(item, "type")))
					if iType == "usermessage" || iType == "user_message" {
						pTxt := extractCodexUserPrompt(item["content"])
						startOrReuseTurnForPrompt(pTxt, turnID, firstNonEmpty(strField(item, "id"), rowKey), ts)
					}
				}

			case "agent_reasoning":
				th := strings.TrimSpace(strField(pl, "text"))
				if th != "" {
					r := ensureCurRun(ts)
					key := "cx:evthought:" + rowKey
					if !seenStepKeys[key] {
						seenStepKeys[key] = true
						r.Steps = append(r.Steps, contract.ReconcileStep{
							Key:   key,
							Kind:  "thought",
							Ts:    ts,
							Model: curModel,
							Text:  th,
						})
					}
					awaitingReply = false
				}

			case "token_count":
				if !hasTokenRecord {
					if infoMap, ok := pl["info"].(map[string]any); ok {
						if totMap, ok := infoMap["total_token_usage"].(map[string]any); ok {
							tot := int64Field(totMap, "total_tokens")
							if tot > prevTotalTokenCount {
								prevTotalTokenCount = tot
								if lastMap, ok := infoMap["last_token_usage"].(map[string]any); ok {
									attachUsage(codexUsageFromMap(lastMap))
								}
							}
						}
					}
				}

			case "task_complete", "turn_complete":
				if cur != nil {
					hasResp := false
					for _, st := range cur.Steps {
						if st.Kind == "assistant_response" && strings.TrimSpace(st.Text) != "" {
							hasResp = true
							break
						}
					}
					if !hasResp {
						if lastMsg := strings.TrimSpace(strField(pl, "last_agent_message")); lastMsg != "" {
							key := "cx:final:" + firstNonEmpty(turnID, rowKey)
							if !seenStepKeys[key] {
								seenStepKeys[key] = true
								cur.Steps = append(cur.Steps, contract.ReconcileStep{
									Key:   key,
									Kind:  "assistant_response",
									Ts:    ts,
									Model: curModel,
									Text:  lastMsg,
								})
							}
						}
					}
					cur.Finalized = true
					cur.FinalizedAt = ts
				}
				turnOpen = false
				turnDone = true
				pendingTools = 0
				awaitingReply = false

			case "turn_aborted", "interrupted":
				if cur != nil {
					cur.Killed = true
					cur.Outcome = contract.StepStatusStoppedByUser
					cur.Reason = strings.TrimSpace(strField(pl, "reason"))
					cur.Finalized = true
					cur.FinalizedAt = ts
				}
				lastTurnKilled = true
				turnOpen = false
				turnDone = true
				pendingTools = 0
				awaitingReply = false
			}

		case "response_item":
			pt := strings.ToLower(strings.TrimSpace(strField(pl, "type")))
			role := strings.ToLower(strings.TrimSpace(strField(pl, "role")))
			var metaTurnID string
			if mp, ok := pl["internal_chat_message_metadata_passthrough"].(map[string]any); ok {
				metaTurnID = strField(mp, "turn_id")
			}
			itemID := firstNonEmpty(strField(pl, "id"), rowKey)

			switch pt {
			case "message":
				if role == "user" {
					pTxt := extractCodexUserPrompt(pl["content"])
					startOrReuseTurnForPrompt(pTxt, firstNonEmpty(metaTurnID, curTurnID), itemID, ts)
				} else if role == "assistant" {
					txt := strings.TrimSpace(stringifyTextContent(pl["content"]))
					if txt != "" {
						r := ensureCurRun(ts)
						key := "cx:resp:" + itemID
						if !seenStepKeys[key] {
							seenStepKeys[key] = true
							r.Steps = append(r.Steps, contract.ReconcileStep{
								Key:   key,
								Kind:  "assistant_response",
								Ts:    ts,
								Model: curModel,
								Text:  txt,
							})
						}
						awaitingReply = false
					}
				}

			case "reasoning":
				th := extractCodexReasoningSummary(pl)
				if th != "" {
					r := ensureCurRun(ts)
					key := "cx:thought:" + itemID
					if !seenStepKeys[key] {
						seenStepKeys[key] = true
						r.Steps = append(r.Steps, contract.ReconcileStep{
							Key:   key,
							Kind:  "thought",
							Ts:    ts,
							Model: curModel,
							Text:  th,
						})
					}
					awaitingReply = false
				}

			case "function_call", "custom_tool_call", "local_shell_call", "web_search_call":
				callID := firstNonEmpty(strField(pl, "call_id"), itemID)
				tName := strings.TrimSpace(strField(pl, "name"))
				if tName == "" {
					switch pt {
					case "local_shell_call":
						tName = "shell"
					case "web_search_call":
						tName = "web_search"
					default:
						tName = pt
					}
				}
				args := stringifyAny(firstNonNil(pl["arguments"], pl["input"], pl["action"]))
				key := "cx:tc:" + callID
				if !seenStepKeys[key] {
					seenStepKeys[key] = true
					if callID != "" && tName != "" {
						toolNames[callID] = tName
					}
					r := ensureCurRun(ts)
					r.Steps = append(r.Steps, contract.ReconcileStep{
						Key:      key,
						Kind:     "tool_call",
						Ts:       ts,
						Model:    curModel,
						ToolName: tName,
						Args:     args,
					})
					pendingTools++
					awaitingReply = false
				}

			case "function_call_output", "custom_tool_call_output":
				callID := strField(pl, "call_id")
				resText := strings.TrimSpace(stringifyTextContent(pl["output"]))
				key := "cx:tr:" + firstNonEmpty(callID, itemID)
				if !seenStepKeys[key] {
					seenStepKeys[key] = true
					if pendingTools > 0 {
						pendingTools--
					}
					tName := toolNames[callID]
					r := ensureCurRun(ts)
					r.Steps = append(r.Steps, contract.ReconcileStep{
						Key:      key,
						Kind:     "tool_result",
						Ts:       ts,
						ToolName: tName,
						Status:   detectCodexToolError(resText),
						Result:   resText,
					})
					awaitingReply = true
				}
			}
		}

		if rerr == io.EOF {
			break
		}
	}

	convID := firstNonEmpty(fileSessionID, pathThreadID)
	if convID == "" {
		return contract.ReconcileSession{}, false
	}

	var tm *codexThreadMeta
	if metaByID != nil {
		tm = metaByID[convID]
		if tm == nil && pathThreadID != "" {
			tm = metaByID[pathThreadID]
		}
	}
	if tm != nil {
		if cwd == "" && tm.Cwd != "" {
			cwd = tm.Cwd
		}
		if gitBranch == "" && tm.GitBranch != "" {
			gitBranch = tm.GitBranch
		}
		if gitRepo == "" && tm.GitOriginURL != "" {
			gitRepo = normalizeRepoURL(tm.GitOriginURL)
		}
		if curModel == "" && tm.Model != "" {
			curModel = tm.Model
		}
		if curEffort == "" && tm.ReasoningEffort != "" {
			curEffort = tm.ReasoningEffort
		}
		if agentName == "" && tm.AgentNickname != "" {
			agentName = tm.AgentNickname
		}
		if agentRole == "" && tm.AgentRole != "" {
			agentRole = tm.AgentRole
		}
		if parentConv == "" && tm.ParentID != "" && tm.ParentID != convID {
			parentConv = tm.ParentID
			isSub = true
		}
		if strings.Contains(strings.ToLower(tm.ThreadSource), "subagent") {
			isSub = true
		}
	}

	idleAt := lastTs
	if idleAt == "" {
		idleAt = fi.ModTime().UTC().Format(time.RFC3339Nano)
	}
	idleAfter := codexIdleAfter
	activeInDB := tm != nil && tm.ActiveInDB
	if turnOpen || pendingTools > 0 || awaitingReply || activeInDB {
		idleAfter = codexBusyIdleAfter
	}
	idle := !activeInDB && (turnDone || (!turnOpen && pendingTools == 0 && !awaitingReply && now.Sub(fi.ModTime()) > codexIdleAfter) || now.Sub(fi.ModTime()) > idleAfter)

	if cur != nil && (cur.Prompt != "" || len(cur.Steps) > 0) {
		if cur.Model == "" && curModel != "" {
			cur.Model = curModel
		}
		if cur.ThinkingLevel == "" && curEffort != "" {
			cur.ThinkingLevel = curEffort
		}
		if isSub {
			cur.IsBackground = true
			if cur.BackgroundKind == "" {
				cur.BackgroundKind = "subagent"
			}
		}
		if idle && !cur.Finalized {
			cur.Finalized = true
			cur.FinalizedAt = idleAt
		}
		runs = append(runs, *cur)
	}
	if len(runs) == 0 {
		return contract.ReconcileSession{}, false
	}
	for i := range runs {
		if runs[i].Model == "" && curModel != "" {
			runs[i].Model = curModel
		}
		if !contract.HasHumanPrompt(runs[i].Prompt) {
			runs[i].IsBackground = true
		}
	}

	var sessionTitle string
	if tm != nil {
		sessionTitle = firstNonEmpty(tm.IndexTitle, tm.CatalogTitle, tm.ThreadName)
		if sessionTitle == "" && tm.FirstMsgTitle != "" {
			sessionTitle = contract.PromptTitle(tm.FirstMsgTitle)
		}
	}
	if parentConv != "" && sessionTitle == "" && metaByID != nil {
		if pm := metaByID[parentConv]; pm != nil {
			sessionTitle = firstNonEmpty(pm.IndexTitle, pm.CatalogTitle, pm.ThreadName)
		}
	}
	if sessionTitle == "" && runs[0].Prompt != "" {
		sessionTitle = contract.PromptTitle(runs[0].Prompt)
	}

	ws := cleanWorkspaceURI(cwd)
	if ws != "" {
		gm := resolveGitMetaCached(ws, gitCache)
		if gitRepo == "" {
			gitRepo = gm.Repo
		}
		if gitBranch == "" {
			gitBranch = gm.Branch
		}
	}

	if isSub && agentName == "" {
		agentName = firstNonEmpty(agentRole, "subagent")
	}

	sess := contract.ReconcileSession{
		Harness:           "codex",
		SessionID:         "codex-agent-" + sanitizeClientID(convID),
		ConversationID:    convID,
		SessionTitle:      sessionTitle,
		AgentName:         agentName,
		AgentRole:         agentRole,
		GitRepo:           gitRepo,
		GitBranch:         gitBranch,
		Workspace:         ws,
		IsBackground:      isSub,
		Killed:            lastTurnKilled && len(runs) <= 1,
		Idle:              idle,
		IdleAt:            idleAt,
		CreateMissingRuns: false,
		Runs:              runs,
	}
	if isSub {
		sess.BackgroundKind = "subagent"
		if parentConv != "" {
			sess.ParentConversationID = parentConv
			sess.ParentSessionID = "codex-agent-" + sanitizeClientID(parentConv)
		}
	}
	return sess, true
}
