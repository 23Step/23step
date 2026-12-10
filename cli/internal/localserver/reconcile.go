package localserver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	otelmap "github.com/23Step/23step/cli/pkg/otel"
)

const (
	reconcileMaxSessions = 100
	reconcileMaxRuns     = 100
	reconcileMaxSteps    = 500
	// Minimum age before an unmatched open run in an idle session is auto-finalized,
	// avoiding races with a brand-new turn whose hook fired milliseconds ago.
	reconcileIdleMinRunAge = 5 * time.Second
	// Grok Bot turns are matched to an existing OTel run only when the prompt
	// and the run start are this close. A later identical prompt stays its own turn.
	grokPromptMatchWindow = 15 * time.Minute
	// Local stale run timeout used when deciding whether to reopen or infer inactivity.
	localStaleRunTimeout = 30 * time.Minute
)

var (
	reUnresolvedAgyMention = regexp.MustCompile(`@\[[^\r\n]+?\]`)
	reAgyTruncatedSpan     = regexp.MustCompile(`\n?<truncated \d+ bytes>\n?`)
)

func normalizePromptText(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.TrimSpace(s)
}

func stripPromptRolePrefix(s string) (string, string, bool) {
	s = normalizePromptText(s)
	if !strings.HasPrefix(s, "[") {
		return "", s, false
	}
	end := strings.Index(s, "] ")
	if end <= 1 || end > 80 {
		return "", s, false
	}
	role := strings.TrimSpace(s[1:end])
	if role == "" || strings.ContainsAny(role, "\n[]") {
		return "", s, false
	}
	rest := strings.TrimSpace(s[end+2:])
	if rest == "" {
		return "", s, false
	}
	return role, rest, true
}

func countUnresolvedAgyMentions(s string) int {
	if !strings.Contains(s, "@[") {
		return 0
	}
	return len(reUnresolvedAgyMention.FindAllStringIndex(s, -1))
}

func canonicalMentionLabel(s string) string {
	s = strings.ReplaceAll(s, `\[`, "[")
	s = strings.ReplaceAll(s, `\]`, "]")
	s = strings.ReplaceAll(s, `\\`, `\`)
	s = strings.ReplaceAll(s, ": ", ":")
	return strings.Join(strings.Fields(s), " ")
}

func scanPromptMdLink(s string, bracketIdx int) (label string, end int, ok bool) {
	if bracketIdx >= len(s) || s[bracketIdx] != '[' {
		return "", 0, false
	}
	depth := 0
	closeBracket := -1
	for k := bracketIdx; k < len(s); k++ {
		c := s[k]
		if c == '\\' {
			k++
			continue
		}
		if c == '[' {
			depth++
		} else if c == ']' {
			depth--
			if depth == 0 {
				closeBracket = k
				break
			}
		}
	}
	if closeBracket < 0 || closeBracket+1 >= len(s) || s[closeBracket+1] != '(' {
		return "", 0, false
	}
	pDepth := 1
	pIdx := closeBracket + 2
	closeParen := -1
	for pIdx < len(s) {
		pc := s[pIdx]
		if pc == '\\' {
			pIdx += 2
			continue
		}
		if pc == '(' {
			pDepth++
		} else if pc == ')' {
			pDepth--
			if pDepth == 0 {
				closeParen = pIdx
				break
			}
		}
		pIdx++
	}
	if closeParen < 0 {
		return "", 0, false
	}
	urlPart := strings.TrimSpace(s[closeBracket+2 : closeParen])
	if urlPart == "" || strings.ContainsAny(urlPart, " \t\r\n") {
		return "", 0, false
	}
	return s[bracketIdx+1 : closeBracket], closeParen + 1, true
}

func normalizePromptMentionSurface(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	n := len(s)
	for i := 0; i < n; {
		if s[i] == '@' && i+1 < n && s[i+1] == '[' {
			if closeIdx := strings.IndexByte(s[i+2:], ']'); closeIdx > 0 && !strings.ContainsAny(s[i+2:i+2+closeIdx], "\r\n") {
				b.WriteString(canonicalMentionLabel(s[i+2 : i+2+closeIdx]))
				i = i + 2 + closeIdx + 1
				continue
			}
		}
		if s[i] == '[' {
			if lbl, end, ok := scanPromptMdLink(s, i); ok {
				b.WriteString(canonicalMentionLabel(lbl))
				i = end
				continue
			}
		}
		if s[i] == '`' && (i == 0 || s[i-1] != '`') && i+1 < n && s[i+1] != '`' {
			if closeTick := strings.IndexByte(s[i+1:], '`'); closeTick > 0 && !strings.ContainsAny(s[i+1:i+1+closeTick], "\r\n`") {
				if i+1+closeTick+1 >= n || s[i+1+closeTick+1] != '`' {
					b.WriteString(canonicalMentionLabel(s[i+1 : i+1+closeTick]))
					i = i + 1 + closeTick + 1
					continue
				}
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

func matchesAgyTruncatedPrompt(full, truncated string) bool {
	if !strings.Contains(truncated, "<truncated ") || strings.Contains(full, "<truncated ") {
		return false
	}
	locs := reAgyTruncatedSpan.FindAllStringIndex(truncated, -1)
	if len(locs) == 0 {
		return false
	}
	var segs []string
	last := 0
	keptBytes := 0
	for _, loc := range locs {
		seg := truncated[last:loc[0]]
		segs = append(segs, seg)
		keptBytes += len(seg)
		last = loc[1]
	}
	tail := truncated[last:]
	segs = append(segs, tail)
	keptBytes += len(tail)
	if keptBytes < 16 || len(full) < keptBytes {
		return false
	}
	if !strings.HasPrefix(full, segs[0]) || !strings.HasSuffix(full, segs[len(segs)-1]) {
		return false
	}
	searchFrom := len(segs[0])
	limitEnd := len(full) - len(segs[len(segs)-1])
	for i := 1; i < len(segs)-1; i++ {
		if segs[i] == "" {
			continue
		}
		idx := strings.Index(full[searchFrom:limitEnd], segs[i])
		if idx < 0 {
			return false
		}
		searchFrom += idx + len(segs[i])
	}
	return true
}

func samePromptCore(a, b string) bool {
	if a == b {
		return true
	}
	ca := countUnresolvedAgyMentions(a)
	cb := countUnresolvedAgyMentions(b)
	if (ca > 0) != (cb > 0) || (ca > 0 && cb > 0 && ca != cb) {
		if normalizePromptMentionSurface(a) == normalizePromptMentionSurface(b) {
			return true
		}
	}
	if matchesAgyTruncatedPrompt(a, b) || matchesAgyTruncatedPrompt(b, a) {
		return true
	}
	return false
}

// sameUserPromptText reports whether two user_prompt texts represent the same prompt,
// accounting for line-ending normalization, optional "[Role] " subagent prefixes,
// resolved Antigravity @[ITEM] mentions, and compact-transcript truncation markers.
func sameUserPromptText(a, b string) bool {
	na := normalizePromptText(a)
	nb := normalizePromptText(b)
	if na == "" || nb == "" {
		return false
	}
	if samePromptCore(na, nb) {
		return true
	}
	_, ra, okA := stripPromptRolePrefix(na)
	_, rb, okB := stripPromptRolePrefix(nb)
	if okA && samePromptCore(ra, nb) {
		return true
	}
	if okB && samePromptCore(na, rb) {
		return true
	}
	if okA && okB && samePromptCore(ra, rb) {
		return true
	}
	return false
}

func isGenericSubagentPlaceholderPrompt(s string) bool {
	n := normalizePromptText(s)
	return n == "Background subagent" || strings.HasPrefix(n, "Subagent: ")
}

// prefersPromptText reports whether candidate is a richer variant of the same prompt
// (for example "[Role] prompt" over bare "prompt", a concrete subagent task over
// "Subagent: <type>", resolved Markdown links over raw @[ITEM] tokens, or an
// untruncated transcript_full prompt over a <truncated N bytes> excerpt).
func prefersPromptText(candidate, existing string) bool {
	nc := normalizePromptText(candidate)
	ne := normalizePromptText(existing)
	if nc != "" && !isGenericSubagentPlaceholderPrompt(nc) && isGenericSubagentPlaceholderPrompt(ne) {
		return true
	}
	if !sameUserPromptText(nc, ne) {
		return false
	}
	_, rc, candHasRole := stripPromptRolePrefix(nc)
	if !candHasRole {
		rc = nc
	}
	_, re, existHasRole := stripPromptRolePrefix(ne)
	if !existHasRole {
		re = ne
	}
	if matchesAgyTruncatedPrompt(rc, re) {
		return true
	}
	if matchesAgyTruncatedPrompt(re, rc) {
		return false
	}
	candUnres := countUnresolvedAgyMentions(rc)
	existUnres := countUnresolvedAgyMentions(re)
	if candUnres < existUnres {
		return true
	}
	if candUnres > existUnres {
		return false
	}
	return candHasRole && !existHasRole
}

func sanitizeReconcileSessionID(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range raw {
		if b.Len() >= 128 {
			break
		}
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' || r == ':' || r == '.' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

func absDuration(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}

func absInt64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

func normalizeCompareText(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.TrimSpace(s)
}

func sameOrTruncatedText(a, b string) bool {
	na := normalizeCompareText(a)
	nb := normalizeCompareText(b)
	if na == "" || nb == "" {
		return na == nb
	}
	if na == nb {
		return true
	}
	minLen := len(na)
	if len(nb) < minLen {
		minLen = len(nb)
	}
	if minLen >= 2048 && (strings.HasPrefix(na, nb) || strings.HasPrefix(nb, na)) {
		return true
	}
	return false
}

func canonicalReconcileToolName(name string) string {
	n := strings.ToLower(strings.TrimSpace(name))
	switch n {
	case "run_command", "bash", "shell", "run_terminal_cmd", "execute_command", "exec_command", "shell_command", "local_shell", "container.exec":
		return "shell"
	case "read_file", "read", "view_file", "readfile":
		return "read_file"
	case "write_file", "write", "write_to_file", "newfilecreated":
		return "write_file"
	case "edit_file", "edit", "str_replace", "replace_file_content", "multi_replace_file_content", "apply_patch", "editedexistingfile":
		return "edit_file"
	case "grep", "grep_search", "ripgrep", "searchfiles":
		return "grep"
	case "glob", "find_by_name", "file_search", "listfilestoplevel", "listfilesrecursive":
		return "glob"
	case "invoke_subagent", "task", "agent", "subagent", "spawn_agent":
		return "subagent"
	default:
		return n
	}
}

func sameReconcileToolName(a, b string) bool {
	ca := canonicalReconcileToolName(a)
	cb := canonicalReconcileToolName(b)
	if ca == "" || cb == "" {
		return ca == cb
	}
	return ca == cb
}

func normalizeJSONOrText(s string) string {
	t := normalizeCompareText(s)
	if t == "" {
		return ""
	}
	if (strings.HasPrefix(t, "{") && strings.HasSuffix(t, "}")) || (strings.HasPrefix(t, "[") && strings.HasSuffix(t, "]")) {
		var v any
		if json.Unmarshal([]byte(t), &v) == nil {
			if norm, err := json.Marshal(v); err == nil {
				return string(norm)
			}
		}
	}
	return t
}

func reconcileSpanID(stepKey, kind string, idx int) string {
	seed := strings.TrimSpace(stepKey)
	if seed == "" {
		seed = kind + "#" + strconv.Itoa(idx)
	}
	sum := sha256.Sum256([]byte("reconcile:" + seed))
	return hex.EncodeToString(sum[:8])
}

func needsTraceEnrichment(te StoredEvent, runHasModel bool, model, status string, durationMS, inputTok, outputTok, cacheTok, totalTok int64) bool {
	if (te.Kind == "thought" || te.Kind == "assistant_response" || !runHasModel) &&
		model != "" && (te.Model == "" || (len(model) > len(te.Model) && strings.HasPrefix(model, te.Model+"-"))) {
		return true
	}
	if status != "" && (te.Status == "" || strings.EqualFold(te.Status, "ok") || strings.EqualFold(te.Status, "status_code_ok")) &&
		(contract.IsTraceErrorStatus(status) || contract.IsWaitingForUserStatus(status)) {
		return true
	}
	if te.Kind == "thought" && durationMS > 0 && te.DurationMS == 0 {
		return true
	}
	if te.InputTokens == 0 && te.OutputTokens == 0 && te.CacheReadTokens == 0 && te.TotalTokens == 0 &&
		(inputTok > 0 || outputTok > 0 || cacheTok > 0 || totalTok > 0) {
		return true
	}
	return false
}

// ApplyReconcile merges reconciled transcript sessions/runs into the local database
// using 4-pass run matching (RunID/CorrelationID -> chronological prompt -> empty-prompt
// -> create-if-missing) and semantic trace-event deduplication, matching the Cloud API.
func (s *Store) ApplyReconcile(ctx context.Context, req contract.ReconcileRequest, redactPII bool) (contract.ReconcileResponse, error) {
	resp, _, err := s.applyReconcileWithLevels(ctx, req, redactPII)
	return resp, err
}

func (s *Store) applyReconcileWithLevels(ctx context.Context, req contract.ReconcileRequest, redactPII bool) (contract.ReconcileResponse, map[string]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	resp := contract.ReconcileResponse{OK: true}
	var levels map[string]string
	now := time.Now().UTC()
	defaultHost := contract.CleanHostname(req.Hostname)

	sessions := req.Sessions
	if len(sessions) > reconcileMaxSessions {
		sessions = sessions[:reconcileMaxSessions]
	}

	for _, sess := range sessions {
		if ctx.Err() != nil {
			break
		}
		s.reconcileOneSessionLocked(ctx, defaultHost, redactPII, sess, now, &resp, &levels)
	}
	return resp, levels, nil
}

func (s *Store) runsForSessionOrConvLocked(ctx context.Context, sessionID, convID string) ([]RunRecord, error) {
	sessionID = strings.TrimSpace(sessionID)
	convID = contract.CleanMetaText(convID, 128)
	if sessionID == "" && convID == "" {
		return nil, nil
	}
	var cond string
	var args []any
	if sessionID != "" && convID != "" {
		cond = `session_id = ? OR (session_id = '' AND conversation_id = ?)`
		args = append(args, sessionID, convID)
	} else if sessionID != "" {
		cond = `session_id = ?`
		args = append(args, sessionID)
	} else {
		cond = `conversation_id = ?`
		args = append(args, convID)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+runSelectCols+` FROM runs WHERE `+cond+` ORDER BY created_unix ASC, id ASC LIMIT 200`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]RunRecord, 0)
	for rows.Next() {
		r, scanErr := scanRun(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) latestForegroundParentRunLocked(ctx context.Context, parentSessionID, parentConvID string, beforeUnixNano int64) (RunRecord, bool) {
	runs, err := s.runsForSessionOrConvLocked(ctx, parentSessionID, parentConvID)
	if err != nil || len(runs) == 0 {
		return RunRecord{}, false
	}
	var bestBefore, latestAny, bestBgBefore, latestBgAny *RunRecord
	cutoff := beforeUnixNano
	if cutoff > 0 {
		cutoff += int64(5 * time.Second)
	}
	for i := range runs {
		rCopy := runs[i]
		if rCopy.IsBackground {
			latestBgAny = &rCopy
			if cutoff <= 0 || rCopy.CreatedUnix <= cutoff {
				bestBgBefore = &rCopy
			}
			continue
		}
		latestAny = &rCopy
		if cutoff <= 0 || rCopy.CreatedUnix <= cutoff {
			bestBefore = &rCopy
		}
	}
	if bestBefore != nil {
		return *bestBefore, true
	}
	if latestAny != nil {
		return *latestAny, true
	}
	if bestBgBefore != nil {
		return *bestBgBefore, true
	}
	if latestBgAny != nil {
		return *latestBgAny, true
	}
	return RunRecord{}, false
}

func (s *Store) reconcileOneSessionLocked(
	ctx context.Context,
	defaultHost string,
	redactPII bool,
	sess contract.ReconcileSession,
	now time.Time,
	resp *contract.ReconcileResponse,
	levels *map[string]string,
) {
	sessionID := sanitizeReconcileSessionID(sess.SessionID)
	convID := contract.CleanMetaText(sess.ConversationID, 128)
	if convID == "unknown" {
		convID = ""
	}
	if sessionID == "" && convID == "" {
		return
	}
	if sessionID == "" {
		harnessPrefix := strings.ToLower(strings.TrimSpace(sess.Harness))
		if harnessPrefix == "" {
			harnessPrefix = "agent"
		}
		sessionID = sanitizeReconcileSessionID(harnessPrefix + "-agent-" + convID)
	}
	host := contract.CleanHostname(sess.Hostname)
	if host == "" {
		host = defaultHost
	}
	harness := contract.CleanMetaText(strings.ToLower(strings.TrimSpace(sess.Harness)), 40)

	runsIn := sess.Runs
	if len(runsIn) > reconcileMaxRuns {
		runsIn = runsIn[len(runsIn)-reconcileMaxRuns:]
	}

	existingRuns, err := s.runsForSessionOrConvLocked(ctx, sessionID, convID)
	if err != nil {
		return
	}

	var parentRunID string
	parentSessID := sanitizeReconcileSessionID(sess.ParentSessionID)
	parentConvID := contract.CleanMetaText(sess.ParentConversationID, 128)
	if parentSessID != "" || parentConvID != "" {
		var refUnix int64
		if len(runsIn) > 0 {
			if t, ok := contract.ParseStepTime(runsIn[0].CreatedAt); ok {
				refUnix = t.UnixNano()
			}
		}
		if refUnix == 0 && len(existingRuns) > 0 {
			refUnix = existingRuns[0].CreatedUnix
		}
		if par, ok := s.latestForegroundParentRunLocked(ctx, parentSessID, parentConvID, refUnix); ok {
			parentRunID = par.ID
		}
	}

	type preppedRun struct {
		in          contract.ReconcileRun
		prompt      string
		createdTime time.Time
		isBg        bool
		bgKind      string
		matchedIdx  int
		resolvedRun RunRecord
		hasRun      bool
	}
	prepped := make([]preppedRun, len(runsIn))
	for i, rr := range runsIn {
		pr, _, _ := contract.PreparePromptPII(rr.Prompt, redactPII)
		if pr == "" {
			for _, st := range rr.Steps {
				if st.Kind == "user_prompt" && strings.TrimSpace(st.Text) != "" {
					pr, _, _ = contract.PreparePromptPII(st.Text, redactPII)
					break
				}
			}
		}
		ct, ok := contract.ParseStepTime(rr.CreatedAt)
		if !ok {
			for _, st := range rr.Steps {
				if t, sok := contract.ParseStepTime(st.Ts); sok {
					ct = t
					ok = true
					break
				}
			}
		}
		if !ok {
			ct = now
		}
		isBg := rr.IsBackground || sess.IsBackground || !contract.HasHumanPrompt(pr)
		bgKind := strings.ToLower(strings.TrimSpace(rr.BackgroundKind))
		if bgKind == "" {
			bgKind = strings.ToLower(strings.TrimSpace(sess.BackgroundKind))
		}
		prepped[i] = preppedRun{
			in:          rr,
			prompt:      pr,
			createdTime: ct.UTC(),
			isBg:        isBg,
			bgKind:      bgKind,
			matchedIdx:  -1,
		}
	}

	usedExisting := make([]bool, len(existingRuns))

	// Pass A: Exact RunID or CorrelationID match against all session runs (open or finalized).
	for i := range prepped {
		rid := strings.TrimSpace(prepped[i].in.RunID)
		corr := strings.TrimSpace(prepped[i].in.CorrelationID)
		if rid == "" && corr == "" {
			continue
		}
		matched := false
		for j, er := range existingRuns {
			if usedExisting[j] {
				continue
			}
			corrMatch := corr != "" && er.CorrelationID != "" && er.CorrelationID == corr
			ridMatch := rid != "" && er.ID == rid
			if !corrMatch && !ridMatch {
				continue
			}
			// Guard against stale local hook hintRunID pointing at a previously finalized
			// turn with a completely different prompt: let Pass B match that finalized run
			// to its own earlier turn instead of cross-binding turns.
			if ridMatch && !corrMatch && er.Finalized &&
				prepped[i].prompt != "" && strings.TrimSpace(er.Prompt) != "" &&
				!sameUserPromptText(er.Prompt, prepped[i].prompt) &&
				!prefersPromptText(prepped[i].prompt, er.Prompt) &&
				!prefersPromptText(er.Prompt, prepped[i].prompt) {
				continue
			}
			usedExisting[j] = true
			prepped[i].matchedIdx = j
			prepped[i].resolvedRun = er
			prepped[i].hasRun = true
			matched = true
			break
		}
		// Fallback for explicit RunID whose session_id was not yet populated in SQLite.
		if !matched && rid != "" {
			if r, gerr := s.getRunLocked(ctx, rid); gerr == nil && (r.SessionID == "" || r.SessionID == sessionID) {
				if !r.Finalized || prepped[i].prompt == "" || strings.TrimSpace(r.Prompt) == "" ||
					sameUserPromptText(r.Prompt, prepped[i].prompt) ||
					prefersPromptText(prepped[i].prompt, r.Prompt) ||
					prefersPromptText(r.Prompt, prepped[i].prompt) {
					prepped[i].resolvedRun = r
					prepped[i].hasRun = true
				}
			}
		}
	}

	// Pass B: Chronological prompt match against all session runs (open or finalized).
	for i := range prepped {
		if prepped[i].hasRun || prepped[i].prompt == "" {
			continue
		}
		bestJ := -1
		bestDelta := time.Duration(math.MaxInt64)
		for j, er := range existingRuns {
			if usedExisting[j] {
				continue
			}
			userMovedBg := er.IsBackground && strings.EqualFold(er.BackgroundKind, "background") && !prepped[i].isBg
			grokRepairBg := harness == "grokbot" && !er.IsBackground && prepped[i].isBg
			if len(existingRuns) > 1 && !sess.IsBackground && er.IsBackground != prepped[i].isBg && !userMovedBg && !grokRepairBg {
				continue
			}
			if sameUserPromptText(er.Prompt, prepped[i].prompt) ||
				prefersPromptText(prepped[i].prompt, er.Prompt) ||
				prefersPromptText(er.Prompt, prepped[i].prompt) {
				delta := absDuration(time.Unix(0, er.CreatedUnix).Sub(prepped[i].createdTime))
				if harness == "grokbot" && delta > grokPromptMatchWindow {
					continue
				}
				if bestJ == -1 || delta < bestDelta {
					bestJ = j
					bestDelta = delta
				}
				// Prefer the earliest chronological match when timestamps are close or ordered.
				if delta <= 10*time.Minute {
					break
				}
			}
		}
		if bestJ >= 0 {
			usedExisting[bestJ] = true
			prepped[i].matchedIdx = bestJ
			prepped[i].resolvedRun = existingRuns[bestJ]
			prepped[i].hasRun = true
		}
	}

	// Pass C: Match runs started with an empty prompt (or single-run subagent session).
	for i := range prepped {
		if prepped[i].hasRun {
			continue
		}
		for j, er := range existingRuns {
			if usedExisting[j] {
				continue
			}
			emptyPrompt := strings.TrimSpace(er.Prompt) == ""
			singleWildcard := len(prepped) == 1 && len(existingRuns) == 1
			if harness == "grokbot" {
				singleWildcard = false
			}
			if !emptyPrompt && !singleWildcard {
				continue
			}
			delta := absDuration(time.Unix(0, er.CreatedUnix).Sub(prepped[i].createdTime))
			promptlessAutoBg := emptyPrompt && er.IsBackground && er.BackgroundKind == "" && !prepped[i].isBg && delta <= 2*time.Minute
			userMovedBg := er.IsBackground && strings.EqualFold(er.BackgroundKind, "background") && !prepped[i].isBg
			if len(existingRuns) > 1 && !sess.IsBackground && er.IsBackground != prepped[i].isBg && !promptlessAutoBg && !userMovedBg {
				continue
			}
			if harness == "grokbot" && delta > grokPromptMatchWindow {
				continue
			}
			if promptlessAutoBg || len(existingRuns) == 1 || delta <= 30*time.Minute {
				usedExisting[j] = true
				prepped[i].matchedIdx = j
				prepped[i].resolvedRun = er
				prepped[i].hasRun = true
				break
			}
		}
	}

	// Pass D: Create missing runs ONLY when truly unmatched and CreateIfMissing/CreateMissingRuns is set.
	for i := range prepped {
		if prepped[i].hasRun {
			continue
		}
		if !prepped[i].in.CreateIfMissing && !sess.CreateMissingRuns {
			continue
		}
		createdRun, ok := s.createReconciledRunLocked(
			ctx, sessionID, convID, harness, host, parentRunID, redactPII,
			sess, prepped[i].in, prepped[i].prompt, prepped[i].createdTime,
			prepped[i].isBg, prepped[i].bgKind, i == len(prepped)-1, now,
		)
		if ok {
			prepped[i].resolvedRun = createdRun
			prepped[i].hasRun = true
			resp.RunsCreated++
		}
	}

	// Propagate session-level metadata across existing runs in this session.
	if s.updateSessionRunsMetaLocked(ctx, sessionID, convID, harness, host, sess, len(prepped) <= 1, now) {
		resp.SessionsUpdated++
	}

	// Reconcile each matched/created run's prompt, parent link, steps, and finalization state.
	for i := range prepped {
		if !prepped[i].hasRun {
			continue
		}
		cur := prepped[i].resolvedRun
		if refreshed, rerr := s.getRunLocked(ctx, cur.ID); rerr == nil {
			cur = refreshed
		}
		runChanged := false

		desiredPrev := strings.TrimSpace(prepped[i].in.PreviousRunID)
		if desiredPrev == "" && prepped[i].isBg && parentRunID != "" {
			desiredPrev = parentRunID
		}
		if !contract.ValidRunID(desiredPrev) {
			desiredPrev = ""
		}

		// Upgrade prompt, background flags, session_id/previous_run_id, model, or hostname.
		if prepped[i].prompt != "" && (strings.TrimSpace(cur.Prompt) == "" || prefersPromptText(prepped[i].prompt, cur.Prompt)) {
			cur.Prompt = prepped[i].prompt
			if cur.RunName == "" || cur.RunName == "Untitled" || cur.RunName == "Step" {
				cur.RunName = contract.PromptTitle(prepped[i].prompt)
			}
			runChanged = true
		}
		if cur.SessionID == "" && sessionID != "" {
			cur.SessionID = sessionID
			runChanged = true
		}
		if cur.PreviousRunID == "" && desiredPrev != "" && desiredPrev != cur.ID {
			cur.PreviousRunID = desiredPrev
			runChanged = true
		}
		if prepped[i].isBg && !cur.IsBackground {
			cur.IsBackground = true
			runChanged = true
		}
		if prepped[i].bgKind != "" && cur.BackgroundKind == "" {
			cur.BackgroundKind = prepped[i].bgKind
			runChanged = true
		}
		if cur.Harness == "" && harness != "" {
			cur.Harness = harness
			runChanged = true
		}
		if cur.Hostname == "" && host != "" {
			cur.Hostname = host
			runChanged = true
		}
		if m := contract.CleanMetaText(prepped[i].in.Model, 120); m != "" && (cur.Model == "" || (len(m) > len(cur.Model) && strings.HasPrefix(m, cur.Model+"-"))) {
			cur.Model = m
			runChanged = true
		}
		if lvl := contract.NormalizeThinkingLevel(prepped[i].in.ThinkingLevel); lvl != "" && levels != nil {
			if *levels == nil {
				*levels = make(map[string]string)
			}
			(*levels)[cur.ID] = lvl
		}
		if cur.CorrelationID == "" && strings.TrimSpace(prepped[i].in.CorrelationID) != "" {
			cur.CorrelationID = strings.TrimSpace(prepped[i].in.CorrelationID)
			runChanged = true
		}
		if runChanged {
			cur.UpdatedUnix = now.UnixNano()
			_, _ = s.db.ExecContext(ctx, `
				UPDATE runs SET
					session_id = ?, previous_run_id = ?, correlation_id = ?, run_name = ?, prompt = ?,
					harness = ?, model = ?, hostname = ?, is_background = ?, background_kind = ?,
					updated_unix = ?
				WHERE id = ?`,
				cur.SessionID, cur.PreviousRunID, cur.CorrelationID, cur.RunName, cur.Prompt,
				cur.Harness, cur.Model, cur.Hostname, boolInt(cur.IsBackground), cur.BackgroundKind,
				cur.UpdatedUnix, cur.ID,
			)
			s.writeRunJSON(cur)
			if cur.Hostname != "" && cur.Harness != "" {
				s.upsertHostHarnessLocked(ctx, cur.Hostname, cur.Harness, cur.Workspace, cur.Model, cur.CreatedAt, cur.UpdatedUnix, 0)
			}
		}

		if harness == "grokbot" && cur.Source == "reconcile" && prepped[i].isBg {
			if s.cleanupMisfiledGrokPromptStepLocked(ctx, cur.ID, redactPII, prepped[i].in.Steps) {
				runChanged = true
			}
		}

		insCount, enrCount := s.reconcileRunStepsLocked(ctx, cur, harness, host, prepped[i].in.Model, redactPII, prepped[i].in.Steps, prepped[i].createdTime)
		resp.StepsInserted += insCount
		resp.StepsEnriched += enrCount
		if insCount > 0 || enrCount > 0 {
			runChanged = true
			s.recomputeRunCountersLocked(ctx, cur.ID)
		}

		if cur.Finalized && prepped[i].in.Finalized && insCount > 0 && strings.TrimSpace(prepped[i].in.FinalizedAt) != "" {
			if nextFin, ok := contract.ParseStepTime(prepped[i].in.FinalizedAt); ok {
				if nextFin.After(now) {
					nextFin = now
				}
				curFin, hasCurFin := contract.ParseStepTime(cur.FinalizedAt)
				if !hasCurFin || nextFin.After(curFin) {
					cur.FinalizedAt = nextFin.UTC().Format(time.RFC3339Nano)
					cur.UpdatedUnix = now.UnixNano()
					_, _ = s.db.ExecContext(ctx, `UPDATE runs SET finalized_at = ?, updated_unix = ? WHERE id = ?`, cur.FinalizedAt, cur.UpdatedUnix, cur.ID)
					s.writeRunJSON(cur)
					runChanged = true
				}
			}
		}

		var liveActUnix int64
		if prepped[i].in.LastActivityAt != "" {
			if actT, ok := contract.ParseStepTime(prepped[i].in.LastActivityAt); ok {
				if actT.After(now) {
					actT = now
				}
				liveActUnix = actT.UTC().UnixNano()
			}
		}

		effectiveKilled := prepped[i].in.Killed || (sess.Killed && i == len(prepped)-1)
		if !cur.Finalized && prepped[i].in.Finalized {
			if s.finalizeReconciledRunLocked(ctx, cur, prepped[i].in, effectiveKilled, sess, now) {
				resp.RunsFinalized++
				runChanged = false
			}
		} else if cur.Finalized && effectiveKilled && !cur.Killed {
			if s.stampKilledOnFinalizedRunLocked(ctx, cur.ID, now) {
				runChanged = true
			}
		} else if cur.Finalized && !cur.Killed && !effectiveKilled && !contract.IsManualCompletedOutcome(cur.Outcome, cur.OutcomeDetail) && !prepped[i].in.Finalized && !sess.Idle && i == len(prepped)-1 && len(prepped[i].in.Steps) > 0 {
			lastAct := cur.UpdatedUnix
			if liveActUnix > lastAct {
				lastAct = liveActUnix
			}
			withinTimeout := insCount > 0 || lastAct <= 0 || now.UnixNano()-lastAct < int64(localStaleRunTimeout)
			if withinTimeout && s.reopenRunLocked(ctx, cur.ID, now) {
				cur.Finalized = false
				cur.FinalizedAt = ""
				cur.Outcome = ""
				cur.Status = ""
				cur.OutcomeDetail = ""
				resp.RunsUpdated++
				runChanged = false
			}
		} else if !cur.Finalized && !prepped[i].in.Finalized && !sess.Idle && i == len(prepped)-1 && liveActUnix > cur.UpdatedUnix {
			_, _ = s.db.ExecContext(ctx, `UPDATE runs SET updated_unix = ? WHERE id = ? AND finalized = 0 AND updated_unix < ?`, liveActUnix, cur.ID, liveActUnix)
			cur.UpdatedUnix = liveActUnix
		}

		if runChanged {
			resp.RunsUpdated++
		}
		prepped[i].resolvedRun = cur
	}

	var grokSlots []localGrokReconcilePrep
	if harness == "grokbot" {
		grokSlots = make([]localGrokReconcilePrep, len(prepped))
		for i := range prepped {
			grokSlots[i] = localGrokReconcilePrep{
				HasRun:  prepped[i].hasRun,
				Prompt:  prepped[i].prompt,
				Created: prepped[i].createdTime,
				Run:     prepped[i].resolvedRun,
				Steps:   prepped[i].in.Steps,
			}
		}
	}
	retired := s.retireMisfiledGrokRunsLocked(ctx, harness, redactPII, existingRuns, grokSlots, resp)

	// Backfill background/parent link on any unmatched runs belonging to a background child session.
	if sess.IsBackground {
		fallbackKind := strings.ToLower(strings.TrimSpace(sess.BackgroundKind))
		if fallbackKind == "" {
			fallbackKind = "subagent"
		}
		for j, er := range existingRuns {
			if usedExisting[j] || retired[er.ID] {
				continue
			}
			needBg := !er.IsBackground
			needPrev := parentRunID != "" && er.PreviousRunID == "" && parentRunID != er.ID
			if needBg || needPrev {
				nextPrev := er.PreviousRunID
				if needPrev {
					nextPrev = parentRunID
				}
				nextKind := er.BackgroundKind
				if nextKind == "" {
					nextKind = fallbackKind
				}
				_, _ = s.db.ExecContext(ctx, `
					UPDATE runs SET is_background = 1, background_kind = ?, previous_run_id = ?, updated_unix = ?
					WHERE id = ?`,
					nextKind, nextPrev, now.UnixNano(), er.ID,
				)
				resp.RunsUpdated++
			}
		}
	}

	// If the local DB/transcript reports the entire session is currently idle, auto-finalize
	// only leftover UNMATCHED unfinalized runs in this session older than reconcileIdleMinRunAge.
	if sess.Idle {
		for j, er := range existingRuns {
			if usedExisting[j] || retired[er.ID] || er.Finalized {
				continue
			}
			if er.CreatedUnix > 0 && now.UnixNano()-er.CreatedUnix < int64(reconcileIdleMinRunAge) {
				continue
			}
			finIn := contract.ReconcileRun{
				Finalized:   true,
				FinalizedAt: sess.IdleAt,
				Killed:      er.Killed || sess.Killed,
			}
			if s.finalizeReconciledRunLocked(ctx, er, finIn, finIn.Killed, sess, now) {
				resp.RunsFinalized++
			}
		}
	}
}

func (s *Store) createReconciledRunLocked(
	ctx context.Context,
	sessionID, convID, harness, host, parentRunID string,
	redactPII bool,
	sess contract.ReconcileSession,
	in contract.ReconcileRun,
	prompt string,
	createdTime time.Time,
	isBg bool,
	bgKind string,
	isLatest bool,
	now time.Time,
) (RunRecord, bool) {
	id := strings.TrimSpace(in.RunID)
	if !contract.ValidRunID(id) {
		var err error
		id, err = contract.NewRunID()
		if err != nil {
			return RunRecord{}, false
		}
	} else if _, err := s.getRunLocked(ctx, id); err == nil {
		// Never collide with an existing run ID in SQLite.
		var gerr error
		id, gerr = contract.NewRunID()
		if gerr != nil {
			return RunRecord{}, false
		}
	}
	createdAt := createdTime.UTC().Format(time.RFC3339Nano)
	name := contract.PromptTitle(prompt)
	if name == "" && sess.SessionTitle != "" {
		name = contract.PromptTitle(contract.CleanSessionTitlePII(sess.SessionTitle, redactPII))
	}
	prevID := strings.TrimSpace(in.PreviousRunID)
	if prevID == "" && isBg && parentRunID != "" {
		prevID = parentRunID
	}
	if !contract.ValidRunID(prevID) || prevID == id {
		prevID = ""
	}
	if !isBg && bgKind == "" && s.sessionIsMovedToBackgroundLocked(ctx, sessionID) {
		isBg = true
		bgKind = "background"
	}
	corr := strings.TrimSpace(in.CorrelationID)
	rec := RunRecord{
		ID:             id,
		SessionID:      sessionID,
		PreviousRunID:  prevID,
		CorrelationID:  corr,
		RunName:        name,
		Prompt:         prompt,
		Harness:        harness,
		Model:          contract.CleanMetaText(in.Model, 120),
		Hostname:       host,
		GitRepo:        sess.GitRepo,
		GitBranch:      sess.GitBranch,
		Workspace:      sess.Workspace,
		Source:         "reconcile",
		Scale:          1,
		IsBackground:   isBg,
		BackgroundKind: bgKind,
		AgentName:      sess.AgentName,
		AgentRole:      sess.AgentRole,
		ConversationID: convID,
		SessionTitle:   sess.SessionTitle,
		Killed:         in.Killed || (sess.Killed && isLatest),
		CreatedAt:      createdAt,
		CreatedUnix:    createdTime.UTC().UnixNano(),
		UpdatedUnix:    now.UnixNano(),
	}
	if err := s.insertRunLocked(ctx, rec, corr); err != nil {
		return RunRecord{}, false
	}
	s.writeRunJSON(rec)
	return rec, true
}

func (s *Store) updateSessionRunsMetaLocked(
	ctx context.Context,
	sessionID, convID, harness, host string,
	sess contract.ReconcileSession,
	propagateKilled bool,
	now time.Time,
) bool {
	runs, err := s.runsForSessionOrConvLocked(ctx, sessionID, convID)
	if err != nil || len(runs) == 0 {
		return false
	}
	anyChanged := false
	for _, r := range runs {
		changed := false
		if convID != "" && r.ConversationID == "" {
			r.ConversationID = convID
			changed = true
		}
		if sess.SessionTitle != "" && sess.SessionTitle != r.SessionTitle {
			r.SessionTitle = sess.SessionTitle
			changed = true
		}
		if sess.AgentName != "" && r.AgentName == "" {
			r.AgentName = sess.AgentName
			changed = true
		}
		if sess.AgentRole != "" && r.AgentRole == "" {
			r.AgentRole = sess.AgentRole
			changed = true
		}
		if sess.GitRepo != "" && r.GitRepo == "" {
			r.GitRepo = sess.GitRepo
			changed = true
		}
		if sess.GitBranch != "" && r.GitBranch == "" {
			r.GitBranch = sess.GitBranch
			changed = true
		}
		if sess.Workspace != "" && r.Workspace == "" {
			r.Workspace = sess.Workspace
			changed = true
		}
		if host != "" && r.Hostname == "" {
			r.Hostname = host
			changed = true
		}
		if harness != "" && r.Harness == "" {
			r.Harness = harness
			changed = true
		}
		if propagateKilled && sess.Killed && !r.Killed {
			r.Killed = true
			changed = true
		}
		if !changed {
			continue
		}
		_, _ = s.db.ExecContext(ctx, `
			UPDATE runs SET
				conversation_id = ?, session_title = ?, agent_name = ?, agent_role = ?,
				git_repo = ?, git_branch = ?, workspace = ?, hostname = ?, harness = ?,
				killed = ?, updated_unix = ?
			WHERE id = ?`,
			r.ConversationID, r.SessionTitle, r.AgentName, r.AgentRole,
			r.GitRepo, r.GitBranch, r.Workspace, r.Hostname, r.Harness,
			boolInt(r.Killed), now.UnixNano(), r.ID,
		)
		if r.Hostname != "" && r.Harness != "" {
			s.upsertHostHarnessLocked(ctx, r.Hostname, r.Harness, r.Workspace, r.Model, r.CreatedAt, now.UnixNano(), 0)
		}
		anyChanged = true
	}
	return anyChanged
}

func (s *Store) reconcileRunStepsLocked(
	ctx context.Context,
	run RunRecord,
	harness, host, defaultModel string,
	redactPII bool,
	steps []contract.ReconcileStep,
	fallbackStart time.Time,
) (inserted int, enriched int) {
	if len(steps) == 0 {
		return 0, 0
	}
	if len(steps) > reconcileMaxSteps {
		steps = steps[:reconcileMaxSteps]
	}
	traces, _ := s.listEventsLocked(ctx, run.ID)

	byEventID := make(map[string]int, len(traces))
	usedTrace := make([]bool, len(traces))
	var existingTotalTokens int64
	runHasModel := strings.TrimSpace(run.Model) != ""
	for i, te := range traces {
		byEventID[te.ID] = i
		if strings.TrimSpace(te.Model) != "" {
			runHasModel = true
		}
		existingTotalTokens += contract.ResolveTotalTokens(te.InputTokens, te.CacheReadTokens, te.OutputTokens, te.TotalTokens)
	}

	for idx, st := range steps {
		kind := strings.ToLower(strings.TrimSpace(st.Kind))
		switch kind {
		case "user_prompt", "thought", "tool_call", "tool_result", "assistant_response", "subagent", "command":
		default:
			continue
		}

		stepTime, ok := contract.ParseStepTime(st.Ts)
		if !ok {
			stepTime = fallbackStart.Add(time.Duration(idx) * time.Millisecond)
		}
		tsStr := stepTime.UTC().Format(time.RFC3339Nano)
		tsUnix := stepTime.UTC().UnixNano()

		model := contract.CleanMetaText(st.Model, 120)
		if model == "" {
			model = contract.CleanMetaText(defaultModel, 120)
		}
		status := contract.CleanMetaText(st.Status, 80)

		rawStepText := st.Text
		if kind == "user_prompt" {
			rawStepText = contract.CleanUserPrompt(rawStepText)
		}
		var text string
		var redT, truncT bool
		if kind == "command" {
			text, redT = contract.RedactCommandPII(strings.TrimSpace(rawStepText), redactPII)
			text, truncT = contract.CapCommand(text)
		} else {
			text, redT, truncT = contract.RedactTracePII(rawStepText, redactPII)
		}
		args, redA, truncA := contract.RedactTracePII(st.Args, redactPII)
		result, redR, truncR := contract.RedactTracePII(st.Result, redactPII)
		toolName := contract.CleanMetaText(st.ToolName, 120)

		if (kind == "user_prompt" || kind == "thought" || kind == "assistant_response" || kind == "command") && strings.TrimSpace(text) == "" {
			continue
		}
		if kind == "tool_call" && toolName == "" && strings.TrimSpace(args) == "" && strings.TrimSpace(text) == "" {
			continue
		}
		if kind == "tool_result" && toolName == "" && strings.TrimSpace(result) == "" && strings.TrimSpace(text) == "" {
			continue
		}

		spanID := reconcileSpanID(st.Key, kind, idx)
		evID := otelmap.EventID(run.ID, spanID, kind, tsStr)

		// 1. Exact deterministic EventID match (including legacy raw st.Key EventID from older localserver builds).
		matchedByID := -1
		if ti, exists := byEventID[evID]; exists {
			matchedByID = ti
		} else if rawSeed := strings.TrimSpace(st.Key); rawSeed != "" {
			legacyID := otelmap.EventID(run.ID, rawSeed, kind, tsStr)
			if ti, exists := byEventID[legacyID]; exists {
				matchedByID = ti
			}
		}
		if matchedByID >= 0 {
			usedTrace[matchedByID] = true
			if s.enrichMatchedTraceLocked(ctx, run.ID, &traces[matchedByID], &runHasModel, existingTotalTokens, kind, text, redT, truncT, model, status, st) {
				enriched++
			}
			continue
		}

		// 2. Semantic match against existing live OTLP hook events.
		matchedTI := -1
		for ti, te := range traces {
			if usedTrace[ti] {
				continue
			}
			if kind == "command" && te.Kind == "tool_call" && canonicalReconcileToolName(te.ToolName) == "shell" && strings.Contains(te.Args, text) {
				matchedTI = ti
				break
			}
			if te.Kind != kind {
				continue
			}
			switch kind {
			case "user_prompt":
				if sameUserPromptText(te.Text, text) || prefersPromptText(text, te.Text) || prefersPromptText(te.Text, text) {
					matchedTI = ti
				}
			case "thought", "assistant_response":
				if sameOrTruncatedText(te.Text, text) {
					matchedTI = ti
				}
			case "command":
				if normalizeCompareText(te.Text) == normalizeCompareText(text) {
					matchedTI = ti
				}
			case "tool_call":
				if sameReconcileToolName(te.ToolName, toolName) {
					na := normalizeJSONOrText(te.Args)
					nb := normalizeJSONOrText(args)
					if na == nb || sameOrTruncatedText(na, nb) || ((na == "" || nb == "") && absInt64(te.TsUnix-tsUnix) <= int64(30*time.Second)) {
						matchedTI = ti
					}
				}
			case "tool_result":
				if sameReconcileToolName(te.ToolName, toolName) || te.ToolName == "" || toolName == "" {
					ra := normalizeJSONOrText(te.Result)
					rb := normalizeJSONOrText(result)
					if ra == rb || sameOrTruncatedText(ra, rb) || ((ra == "" || rb == "") && absInt64(te.TsUnix-tsUnix) <= int64(30*time.Second)) {
						matchedTI = ti
					}
				}
			case "subagent":
				if sameOrTruncatedText(te.Text, text) || (toolName != "" && sameReconcileToolName(te.ToolName, toolName)) {
					matchedTI = ti
				}
			}
			if matchedTI >= 0 {
				break
			}
		}
		if matchedTI >= 0 {
			usedTrace[matchedTI] = true
			if s.enrichMatchedTraceLocked(ctx, run.ID, &traces[matchedTI], &runHasModel, existingTotalTokens, kind, text, redT, truncT, model, status, st) {
				enriched++
			}
			continue
		}

		// 3. Avoid inserting a duplicate initial user_prompt when run.Prompt already holds it
		// and there are already trace events from live hooks that merely omitted a separate user_prompt span.
		if kind == "user_prompt" && idx == 0 && run.Prompt != "" && sameUserPromptText(run.Prompt, text) && len(traces) > 0 {
			continue
		}

		// 4. Avoid double-counting tokens when live hooks already recorded usage on sibling spans.
		inTok, outTok, cacheTok, totTok := st.InputTokens, st.OutputTokens, st.CacheReadTokens, st.TotalTokens
		if existingTotalTokens > 0 {
			inTok, outTok, cacheTok, totTok = 0, 0, 0, 0
		} else if inTok > 0 || outTok > 0 || cacheTok > 0 || totTok > 0 {
			totTok = contract.ResolveTotalTokens(inTok, cacheTok, outTok, totTok)
		}

		r, err := s.db.ExecContext(ctx, `
			INSERT OR IGNORE INTO trace_events (
				id, run_id, kind, ts, ts_unix, duration_ms, tool_name, harness, model, hostname, status,
				text, args, result, input_tokens, output_tokens, cache_read_tokens, total_tokens,
				redacted, truncated, span_id
			) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			evID, run.ID, kind, tsStr, tsUnix, st.DurationMS, toolName, harness, model, host, status,
			text, args, result, inTok, outTok, cacheTok, totTok,
			boolInt(redT || redA || redR), boolInt(truncT || truncA || truncR), spanID,
		)
		if err == nil {
			if n, _ := r.RowsAffected(); n > 0 {
				inserted++
				if model != "" {
					runHasModel = true
				}
				newEv := StoredEvent{
					ID:              evID,
					RunID:           run.ID,
					Kind:            kind,
					Ts:              tsStr,
					TsUnix:          tsUnix,
					DurationMS:      st.DurationMS,
					ToolName:        toolName,
					Harness:         harness,
					Model:           model,
					Hostname:        host,
					Status:          status,
					Text:            text,
					Args:            args,
					Result:          result,
					InputTokens:     inTok,
					OutputTokens:    outTok,
					CacheReadTokens: cacheTok,
					TotalTokens:     totTok,
					Redacted:        redT || redA || redR,
					Truncated:       truncT || truncA || truncR,
					SpanID:          spanID,
				}
				byEventID[evID] = len(traces)
				traces = append(traces, newEv)
				usedTrace = append(usedTrace, true)
			}
		}
	}
	return inserted, enriched
}

func (s *Store) enrichMatchedTraceLocked(
	ctx context.Context,
	runID string,
	te *StoredEvent,
	runHasModel *bool,
	existingTotalTokens int64,
	kind, text string,
	redT, truncT bool,
	model, status string,
	st contract.ReconcileStep,
) bool {
	changed := false
	if kind == "user_prompt" && te.Kind == "user_prompt" && prefersPromptText(text, te.Text) {
		if _, err := s.db.ExecContext(ctx, `
			UPDATE trace_events SET text = ?, redacted = CASE WHEN ? = 1 THEN 1 ELSE redacted END,
				truncated = CASE WHEN ? = 1 THEN 1 ELSE truncated END
			WHERE run_id = ? AND id = ?`,
			text, boolInt(redT), boolInt(truncT), runID, te.ID,
		); err == nil {
			te.Text = text
			changed = true
		}
	}
	enrIn, enrOut, enrCache, enrTot := st.InputTokens, st.OutputTokens, st.CacheReadTokens, st.TotalTokens
	if existingTotalTokens > 0 && te.TotalTokens == 0 && te.InputTokens == 0 && te.OutputTokens == 0 {
		enrIn, enrOut, enrCache, enrTot = 0, 0, 0, 0
	}
	if !needsTraceEnrichment(*te, *runHasModel, model, status, st.DurationMS, enrIn, enrOut, enrCache, enrTot) {
		return changed
	}
	nextModel := te.Model
	if (te.Kind == "thought" || te.Kind == "assistant_response" || !*runHasModel) &&
		model != "" && (te.Model == "" || (len(model) > len(te.Model) && strings.HasPrefix(model, te.Model+"-"))) {
		nextModel = model
	}
	nextStatus := te.Status
	if status != "" && (te.Status == "" || strings.EqualFold(te.Status, "ok") || strings.EqualFold(te.Status, "status_code_ok")) &&
		(contract.IsTraceErrorStatus(status) || contract.IsWaitingForUserStatus(status)) {
		nextStatus = status
	}
	nextDur := te.DurationMS
	if te.Kind == "thought" && st.DurationMS > 0 && te.DurationMS == 0 {
		nextDur = st.DurationMS
	}
	nextIn, nextOut, nextCache, nextTot := te.InputTokens, te.OutputTokens, te.CacheReadTokens, te.TotalTokens
	if te.InputTokens == 0 && te.OutputTokens == 0 && te.CacheReadTokens == 0 && te.TotalTokens == 0 &&
		(enrIn > 0 || enrOut > 0 || enrCache > 0 || enrTot > 0) {
		nextIn, nextOut, nextCache = enrIn, enrOut, enrCache
		nextTot = contract.ResolveTotalTokens(enrIn, enrCache, enrOut, enrTot)
	}
	if _, err := s.db.ExecContext(ctx, `
		UPDATE trace_events SET
			model = ?, status = ?, duration_ms = ?,
			input_tokens = ?, output_tokens = ?, cache_read_tokens = ?, total_tokens = ?
		WHERE run_id = ? AND id = ?`,
		nextModel, nextStatus, nextDur,
		nextIn, nextOut, nextCache, nextTot,
		runID, te.ID,
	); err == nil {
		te.Model = nextModel
		te.Status = nextStatus
		te.DurationMS = nextDur
		te.InputTokens = nextIn
		te.OutputTokens = nextOut
		te.CacheReadTokens = nextCache
		te.TotalTokens = nextTot
		if nextModel != "" {
			*runHasModel = true
		}
		changed = true
	}
	return changed
}

func (s *Store) finalizeReconciledRunLocked(
	ctx context.Context,
	run RunRecord,
	in contract.ReconcileRun,
	killed bool,
	sess contract.ReconcileSession,
	now time.Time,
) bool {
	if run.Finalized {
		if killed && !run.Killed {
			return s.stampKilledOnFinalizedRunLocked(ctx, run.ID, now)
		}
		return false
	}
	traces, _ := s.listEventsLocked(ctx, run.ID)
	frames, _ := s.listFramesLocked(ctx, run.ID)

	var finAt time.Time
	if t, ok := contract.ParseStepTime(in.FinalizedAt); ok {
		if t.After(now.Add(5 * time.Minute)) {
			t = now
		}
		finAt = t.UTC()
	}
	if act := lastLocalRunActivityTime(run, frames, traces); !act.IsZero() && (finAt.IsZero() || act.After(finAt)) {
		finAt = act
	}
	if finAt.IsZero() {
		finAt = now
	}

	outcome := strings.TrimSpace(in.Outcome)
	status := strings.TrimSpace(in.Status)
	reason := strings.TrimSpace(in.Reason)
	if killed {
		outcome = contract.StepStatusStoppedByUser
		if status == "" {
			status = "KILLED"
		}
		if reason == "" {
			reason = "Killed"
		}
	} else if outcome == "" && status == "" && reason == "" {
		outcome, status, reason = inferLocalReconcileOutcome(run, frames, traces, finAt, now)
	}

	_, err := s.finalizeRunLocked(ctx, run.ID, contract.FinalizeRequest{
		Outcome:        outcome,
		Status:         status,
		Reason:         reason,
		FinalizedAt:    finAt.UTC().Format(time.RFC3339Nano),
		ConversationID: sess.ConversationID,
		SessionTitle:   sess.SessionTitle,
		AgentName:      sess.AgentName,
		AgentRole:      sess.AgentRole,
		Killed:         killed || run.Killed,
		GitRepo:        sess.GitRepo,
		GitBranch:      sess.GitBranch,
		Workspace:      sess.Workspace,
	})
	return err == nil
}

func lastLocalRunActivityTime(run RunRecord, frames []contract.StoredFrame, traces []StoredEvent) time.Time {
	var best time.Time
	consider := func(t time.Time) {
		if !t.IsZero() && t.After(best) {
			best = t.UTC()
		}
	}
	if ct, ok := contract.ParseStepTime(run.CreatedAt); ok {
		consider(ct)
	}
	for _, f := range frames {
		if t, ok := contract.ParseStepTime(f.Ts); ok {
			consider(t)
		}
	}
	for _, ev := range traces {
		if t, ok := contract.ParseStepTime(ev.Ts); ok {
			if ev.DurationMS > 0 {
				t = t.Add(time.Duration(ev.DurationMS) * time.Millisecond)
			}
			consider(t)
		}
	}
	return best
}

func inferLocalReconcileOutcome(run RunRecord, frames []contract.StoredFrame, traces []StoredEvent, finAt, now time.Time) (outcome, status, reason string) {
	if run.Killed {
		return contract.StepStatusStoppedByUser, "KILLED", "Killed"
	}
	cTraces := make([]contract.TraceEvent, 0, len(traces))
	for _, te := range traces {
		cTraces = append(cTraces, contract.TraceEvent{
			Kind:   te.Kind,
			Status: te.Status,
			Text:   te.Text,
			Result: te.Result,
		})
	}
	if st, _, det := contract.ResolveStepStatus(true, "", "", cTraces); st == contract.StepStatusQuotaExceeded || st == contract.StepStatusError || st == contract.StepStatusStoppedByUser {
		return st, "", det
	}
	for i := len(traces) - 1; i >= 0; i-- {
		if traces[i].Kind == "session" {
			continue
		}
		if traces[i].Kind == "assistant_response" && strings.TrimSpace(traces[i].Text) != "" {
			return contract.StepStatusCompleted, "COMPLETED", ""
		}
		break
	}
	if len(frames) > 0 && len(traces) == 0 {
		return contract.StepStatusInactive, "INACTIVE_TIMEOUT", "Inactive timeout"
	}
	if !finAt.IsZero() && now.Sub(finAt) >= localStaleRunTimeout {
		return contract.StepStatusInactive, "INACTIVE_TIMEOUT", "Inactive timeout"
	}
	return contract.StepStatusCompleted, "COMPLETED", ""
}

func (s *Store) stampKilledOnFinalizedRunLocked(ctx context.Context, runID string, now time.Time) bool {
	run, err := s.getRunLocked(ctx, runID)
	if err != nil || run.Killed {
		return false
	}
	outcome := run.Outcome
	status := run.Status
	detail := run.OutcomeDetail
	if outcome == "" || outcome == contract.StepStatusCompleted {
		outcome = contract.StepStatusStoppedByUser
		if status == "" || status == contract.StepStatusCompleted || status == "COMPLETED" {
			status = "KILLED"
		}
		if detail == "" {
			detail = "Killed"
		}
	}
	_, err = s.db.ExecContext(ctx, `
		UPDATE runs SET killed = 1, outcome = ?, status = ?, outcome_detail = ?, updated_unix = ?
		WHERE id = ?`,
		outcome, status, detail, now.UnixNano(), runID,
	)
	return err == nil
}

func (s *Store) reopenRunLocked(ctx context.Context, runID string, now time.Time) bool {
	res, err := s.db.ExecContext(ctx, `
		UPDATE runs SET finalized = 0, finalized_at = '', outcome = '', status = '', outcome_detail = '', updated_unix = ?
		WHERE id = ? AND finalized = 1 AND killed = 0`,
		now.UnixNano(), runID,
	)
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	if n > 0 {
		if p, perr := s.safePath(fmt.Sprintf("runs/%s/manifest.json", runID)); perr == nil {
			_ = os.Remove(p)
		}
		return true
	}
	return false
}

// mergeLiveDuplicateTraceEventLocked checks whether an incoming live OTLP event duplicates
// an already-stored trace event on runID (for example a duplicate user_prompt within the same
// turn, or a thought/assistant_response already backfilled by reconcile). If so, it upgrades
// any missing metadata on the existing row and returns true so the caller skips insertion.
func (s *Store) mergeLiveDuplicateTraceEventLocked(ctx context.Context, runID string, ev otelmap.Event) bool {
	switch ev.Kind {
	case "user_prompt", "thought", "assistant_response":
	default:
		return false
	}
	if strings.TrimSpace(ev.Text) == "" {
		return false
	}
	existing, err := s.listEventsLocked(ctx, runID)
	if err != nil || len(existing) == 0 {
		return false
	}

	var matched *StoredEvent
	switch ev.Kind {
	case "user_prompt":
		// Match any existing identical user_prompt on the same run (even if reconcile
		// already backfilled an assistant_response before a delayed live OTLP span arrived).
		for i := range existing {
			if existing[i].Kind != "user_prompt" {
				continue
			}
			if sameUserPromptText(existing[i].Text, ev.Text) ||
				prefersPromptText(ev.Text, existing[i].Text) ||
				prefersPromptText(existing[i].Text, ev.Text) {
				matched = &existing[i]
				break
			}
		}
	case "thought", "assistant_response":
		for i := len(existing) - 1; i >= 0; i-- {
			if existing[i].Kind != ev.Kind {
				continue
			}
			if sameOrTruncatedText(existing[i].Text, ev.Text) &&
				(existing[i].TsUnix == 0 || ev.TsUnix == 0 || absInt64(existing[i].TsUnix-ev.TsUnix) <= int64(10*time.Second)) {
				matched = &existing[i]
				break
			}
		}
	}
	if matched == nil {
		return false
	}

	nextText := matched.Text
	nextRed := matched.Redacted
	nextTrunc := matched.Truncated
	if ev.Kind == "user_prompt" && prefersPromptText(ev.Text, matched.Text) {
		nextText = ev.Text
		nextRed = nextRed || ev.Redacted
		nextTrunc = nextTrunc || ev.Truncated
	}
	nextModel := matched.Model
	if ev.Model != "" && (nextModel == "" || (len(ev.Model) > len(nextModel) && strings.HasPrefix(ev.Model, nextModel+"-"))) {
		nextModel = ev.Model
	}
	nextHarness := matched.Harness
	if nextHarness == "" && ev.Harness != "" {
		nextHarness = ev.Harness
	}
	nextHost := matched.Hostname
	if nextHost == "" && ev.Hostname != "" {
		nextHost = ev.Hostname
	}
	nextDur := matched.DurationMS
	if nextDur == 0 && ev.DurationMS > 0 {
		nextDur = ev.DurationMS
	}
	nextIn, nextOut, nextCache, nextTot := matched.InputTokens, matched.OutputTokens, matched.CacheReadTokens, matched.TotalTokens
	if nextIn == 0 && nextOut == 0 && nextCache == 0 && nextTot == 0 &&
		(ev.InputTokens > 0 || ev.OutputTokens > 0 || ev.CacheReadTokens > 0 || ev.TotalTokens > 0) {
		nextIn, nextOut, nextCache = ev.InputTokens, ev.OutputTokens, ev.CacheReadTokens
		nextTot = contract.ResolveTotalTokens(ev.InputTokens, ev.CacheReadTokens, ev.OutputTokens, ev.TotalTokens)
	}
	if nextText != matched.Text || nextModel != matched.Model || nextHarness != matched.Harness ||
		nextHost != matched.Hostname || nextDur != matched.DurationMS || nextTot != matched.TotalTokens ||
		nextIn != matched.InputTokens || nextOut != matched.OutputTokens || nextCache != matched.CacheReadTokens {
		_, _ = s.db.ExecContext(ctx, `
			UPDATE trace_events SET
				text = ?, redacted = ?, truncated = ?, model = ?, harness = ?, hostname = ?,
				duration_ms = ?, input_tokens = ?, output_tokens = ?, cache_read_tokens = ?, total_tokens = ?
			WHERE run_id = ? AND id = ?`,
			nextText, boolInt(nextRed), boolInt(nextTrunc), nextModel, nextHarness, nextHost,
			nextDur, nextIn, nextOut, nextCache, nextTot,
			runID, matched.ID,
		)
	}
	return true
}

type localGrokReconcilePrep struct {
	HasRun  bool
	Prompt  string
	Created time.Time
	Run     RunRecord
	Steps   []contract.ReconcileStep
}

// cleanupMisfiledGrokPromptStepLocked removes a legacy reconciled `user_prompt`
// step from an autonomous/background Grok Bot run when the repaired parser now
// classifies that exact message as a bot `assistant_response` or `subagent` step.
func (s *Store) cleanupMisfiledGrokPromptStepLocked(ctx context.Context, runID string, redactPII bool, steps []contract.ReconcileStep) bool {
	if len(steps) == 0 {
		return false
	}
	var botTexts []string
	for _, st := range steps {
		k := strings.ToLower(strings.TrimSpace(st.Kind))
		if k == "user_prompt" {
			return false
		}
		if k != "assistant_response" && k != "subagent" {
			continue
		}
		if raw := strings.TrimSpace(st.Text); raw != "" {
			botTexts = append(botTexts, raw)
			if red, _, _ := contract.RedactTracePII(raw, redactPII); red != "" && red != raw {
				botTexts = append(botTexts, red)
			}
			if pr, _, _ := contract.PreparePromptPII(raw, redactPII); pr != "" && pr != raw {
				botTexts = append(botTexts, pr)
			}
		}
	}
	if len(botTexts) == 0 {
		return false
	}
	traces, err := s.listEventsLocked(ctx, runID)
	if err != nil || len(traces) == 0 {
		return false
	}
	removed := false
	for _, te := range traces {
		if te.Kind != "user_prompt" {
			continue
		}
		for _, bt := range botTexts {
			if sameUserPromptText(te.Text, bt) || normalizeCompareText(te.Text) == normalizeCompareText(bt) {
				if _, derr := s.db.ExecContext(ctx, `DELETE FROM trace_events WHERE run_id = ? AND id = ?`, runID, te.ID); derr == nil {
					removed = true
				}
				break
			}
		}
	}
	return removed
}

// retireMisfiledGrokRunsLocked folds agent replies that an older reconcile stored
// as their own prompt runs back into the enclosing turn, then deletes the bogus run.
func (s *Store) retireMisfiledGrokRunsLocked(
	ctx context.Context,
	harness string,
	redactPII bool,
	existing []RunRecord,
	prepped []localGrokReconcilePrep,
	resp *contract.ReconcileResponse,
) map[string]bool {
	retired := map[string]bool{}
	if harness != "grokbot" || len(existing) == 0 || len(prepped) == 0 {
		return retired
	}
	type slot struct {
		run     RunRecord
		created time.Time
		replies []string
	}
	var slots []slot
	kept := map[string]bool{}
	for i := range prepped {
		if !prepped[i].HasRun || strings.TrimSpace(prepped[i].Prompt) == "" {
			continue
		}
		sl := slot{run: prepped[i].Run, created: prepped[i].Created}
		kept[sl.run.ID] = true
		for _, st := range prepped[i].Steps {
			k := strings.ToLower(strings.TrimSpace(st.Kind))
			if k != "assistant_response" && k != "subagent" {
				continue
			}
			if text, _, _ := contract.PreparePromptPII(st.Text, redactPII); text != "" {
				sl.replies = append(sl.replies, text)
				if raw := strings.TrimSpace(st.Text); raw != "" && raw != text {
					sl.replies = append(sl.replies, raw)
				}
			}
		}
		slots = append(slots, sl)
	}
	if len(slots) == 0 {
		return retired
	}
	for _, er := range existing {
		if kept[er.ID] || strings.TrimSpace(er.Prompt) == "" {
			continue
		}
		// Never silently delete a run that already has captured frames or commands.
		if er.FrameCount > 0 {
			continue
		}
		var cmdCnt int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM trace_events WHERE run_id = ? AND kind = 'command'`, er.ID).Scan(&cmdCnt); err == nil && cmdCnt > 0 {
			continue
		}
		erTime := time.Unix(0, er.CreatedUnix).UTC()
		var host *slot
		for i := range slots {
			if er.CreatedUnix != 0 && erTime.Before(slots[i].created) {
				continue
			}
			if i+1 < len(slots) && !erTime.Before(slots[i+1].created) {
				continue
			}
			host = &slots[i]
			break
		}
		if host == nil || len(host.replies) == 0 {
			continue
		}
		match := false
		for _, reply := range host.replies {
			if sameUserPromptText(er.Prompt, reply) || normalizeCompareText(er.Prompt) == normalizeCompareText(reply) {
				match = true
				break
			}
		}
		if !match {
			continue
		}
		_, _ = s.db.ExecContext(ctx, `UPDATE runs SET previous_run_id = ? WHERE previous_run_id = ?`, host.run.ID, er.ID)
		if _, err := s.db.ExecContext(ctx, `DELETE FROM runs WHERE id = ?`, er.ID); err != nil {
			continue
		}
		if dir, perr := s.safePath("runs/" + er.ID); perr == nil {
			_ = os.RemoveAll(dir)
		}
		retired[er.ID] = true
		if resp != nil {
			resp.RunsUpdated++
		}
	}
	return retired
}
