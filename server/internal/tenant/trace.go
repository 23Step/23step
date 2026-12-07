package tenant

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
)

// TraceEvent is one agent prompt, response, thought, or tool call on a run.
type TraceEvent struct {
	ID              string
	OrgID           string
	RunID           string
	Kind            string
	Ts              string
	TsUnix          int64
	DurationMS      int64
	ToolName        string
	Harness         string
	Model           string
	Hostname        string
	Status          string
	Text            string
	Args            string
	Result          string
	InputTokens     int64
	OutputTokens    int64
	CacheReadTokens int64
	TotalTokens     int64
	Truncated       bool
	Redacted        bool
	SpanID          string
}

// normalizePromptText normalizes line endings and outer whitespace for prompt comparison.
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

var (
	reUnresolvedAgyMention = regexp.MustCompile(`@\[[^\r\n]+?\]`)
	reAgyTruncatedSpan     = regexp.MustCompile(`\n?<truncated \d+ bytes>\n?`)
)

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

// SameUserPromptText reports whether two user_prompt texts represent the same prompt,
// accounting for line-ending normalization, optional "[Role] " subagent prefixes,
// resolved Antigravity @[ITEM] mentions, and compact-transcript truncation markers.
func SameUserPromptText(a, b string) bool {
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

// PrefersPromptText reports whether candidate is a richer variant of the same prompt
// (for example "[Role] prompt" over bare "prompt", a concrete subagent task over
// "Subagent: <type>", resolved Markdown links over raw @[ITEM] tokens, or an
// untruncated transcript_full prompt over a <truncated N bytes> excerpt).
func PrefersPromptText(candidate, existing string) bool {
	nc := normalizePromptText(candidate)
	ne := normalizePromptText(existing)
	if nc != "" && !isGenericSubagentPlaceholderPrompt(nc) && isGenericSubagentPlaceholderPrompt(ne) {
		return true
	}
	if !SameUserPromptText(nc, ne) {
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

func mergeDuplicateUserPrompt(dst *TraceEvent, dup TraceEvent) {
	if PrefersPromptText(dup.Text, dst.Text) {
		dst.Text = dup.Text
		dst.Redacted = dst.Redacted || dup.Redacted
		dst.Truncated = dst.Truncated || dup.Truncated
	}
	if dst.Model == "" && dup.Model != "" {
		dst.Model = dup.Model
	}
	if dst.Harness == "" && dup.Harness != "" {
		dst.Harness = dup.Harness
	}
	if dst.Hostname == "" && dup.Hostname != "" {
		dst.Hostname = dup.Hostname
	}
	if dst.TotalTokens == 0 && dup.TotalTokens > 0 {
		dst.InputTokens = dup.InputTokens
		dst.OutputTokens = dup.OutputTokens
		dst.CacheReadTokens = dup.CacheReadTokens
		dst.TotalTokens = dup.TotalTokens
	}
}

func mergeDuplicateThought(dst *TraceEvent, dup TraceEvent) {
	if len(dup.Model) > len(dst.Model) && (dst.Model == "" || strings.HasPrefix(dup.Model, dst.Model+"-")) {
		dst.Model = dup.Model
	} else if dst.Model == "" && dup.Model != "" {
		dst.Model = dup.Model
	}
	if dst.DurationMS == 0 && dup.DurationMS > 0 {
		dst.DurationMS = dup.DurationMS
	}
	if dst.Harness == "" && dup.Harness != "" {
		dst.Harness = dup.Harness
	}
	if dst.Hostname == "" && dup.Hostname != "" {
		dst.Hostname = dup.Hostname
	}
	if dst.TotalTokens == 0 && dup.TotalTokens > 0 {
		dst.InputTokens = dup.InputTokens
		dst.OutputTokens = dup.OutputTokens
		dst.CacheReadTokens = dup.CacheReadTokens
		dst.TotalTokens = dup.TotalTokens
	}
}

func sameThoughtWindow(a, b TraceEvent) bool {
	if a.DurationMS > 0 && b.DurationMS > 0 && a.DurationMS != b.DurationMS {
		return false
	}
	ta, errA := time.Parse(time.RFC3339Nano, a.Ts)
	tb, errB := time.Parse(time.RFC3339Nano, b.Ts)
	if errA == nil && errB == nil {
		diff := tb.Sub(ta)
		if diff < 0 {
			diff = -diff
		}
		return diff <= 5*time.Second
	}
	diff := b.TsUnix - a.TsUnix
	if diff < 0 {
		diff = -diff
	}
	return diff <= int64(5*time.Second)
}

func isErrorTraceStatus(s string) bool {
	low := strings.ToLower(strings.TrimSpace(s))
	return strings.Contains(low, "err") || strings.Contains(low, "fail") || strings.Contains(low, "deny") || strings.Contains(low, "denied")
}

func mergeDuplicateToolResult(dst *TraceEvent, dup TraceEvent) {
	dstRes := strings.TrimSpace(dst.Result)
	dupRes := strings.TrimSpace(dup.Result)
	if dupRes != "" && (dstRes == "" || (dst.Truncated && !dup.Truncated && len(dup.Result) > len(dst.Result))) {
		dst.Result = dup.Result
		dst.Truncated = dup.Truncated
		dst.Redacted = dst.Redacted || dup.Redacted
	}
	if isErrorTraceStatus(dup.Status) && !isErrorTraceStatus(dst.Status) {
		dst.Status = dup.Status
	} else if dst.Status == "" && dup.Status != "" {
		dst.Status = dup.Status
	}
	if dst.DurationMS == 0 && dup.DurationMS > 0 {
		dst.DurationMS = dup.DurationMS
	}
	if dst.Args == "" && dup.Args != "" {
		dst.Args = dup.Args
	}
	if dst.ToolName == "" && dup.ToolName != "" {
		dst.ToolName = dup.ToolName
	}
	if dst.Text == "" && dup.Text != "" {
		dst.Text = dup.Text
	}
	if dst.Model == "" && dup.Model != "" {
		dst.Model = dup.Model
	}
	if dst.Harness == "" && dup.Harness != "" {
		dst.Harness = dup.Harness
	}
	if dst.Hostname == "" && dup.Hostname != "" {
		dst.Hostname = dup.Hostname
	}
	if dst.TotalTokens == 0 && dup.TotalTokens > 0 {
		dst.InputTokens = dup.InputTokens
		dst.OutputTokens = dup.OutputTokens
		dst.CacheReadTokens = dup.CacheReadTokens
		dst.TotalTokens = dup.TotalTokens
	}
}

// DedupeTraceEvents collapses duplicate user_prompt events within the same turn
// (before any assistant_response), adjacent duplicate thought events emitted
// concurrently for the same reasoning block (such as Cursor's sub-generation and
// turn-level afterAgentThought callbacks), and hydrated tool_result updates sharing
// the same SpanID, while preserving distinct prompts, thoughts, and tool calls.
func DedupeTraceEvents(events []TraceEvent) []TraceEvent {
	if len(events) <= 1 {
		return events
	}
	out := make([]TraceEvent, 0, len(events))
	var turnPromptIdx []int
	toolResultBySpan := map[string]int{}
	for _, ev := range events {
		if ev.Kind == "assistant_response" && strings.TrimSpace(ev.Text) != "" {
			turnPromptIdx = turnPromptIdx[:0]
			out = append(out, ev)
			continue
		}
		if ev.Kind == "tool_result" && strings.TrimSpace(ev.SpanID) != "" {
			key := ev.RunID + "\n" + strings.TrimSpace(ev.SpanID)
			if idx, exists := toolResultBySpan[key]; exists {
				mergeDuplicateToolResult(&out[idx], ev)
				continue
			}
			toolResultBySpan[key] = len(out)
			out = append(out, ev)
			continue
		}
		if ev.Kind == "thought" && strings.TrimSpace(ev.Text) != "" && len(out) > 0 {
			normText := normalizePromptText(ev.Text)
			merged := false
			for j := len(out) - 1; j >= 0 && out[j].Kind == "thought"; j-- {
				if normalizePromptText(out[j].Text) == normText && sameThoughtWindow(out[j], ev) {
					mergeDuplicateThought(&out[j], ev)
					merged = true
					break
				}
			}
			if merged {
				continue
			}
			out = append(out, ev)
			continue
		}
		if ev.Kind == "user_prompt" && strings.TrimSpace(ev.Text) != "" {
			merged := false
			for _, idx := range turnPromptIdx {
				if SameUserPromptText(out[idx].Text, ev.Text) || PrefersPromptText(ev.Text, out[idx].Text) || PrefersPromptText(out[idx].Text, ev.Text) {
					mergeDuplicateUserPrompt(&out[idx], ev)
					merged = true
					break
				}
			}
			if merged {
				continue
			}
			turnPromptIdx = append(turnPromptIdx, len(out))
			out = append(out, ev)
			continue
		}
		out = append(out, ev)
	}
	return out
}

// InsertTraceEvents stores events for one run. An empty slice is a no-op.
func (d *DB) InsertTraceEvents(ctx context.Context, p Principal, events []TraceEvent) error {
	if len(events) == 0 {
		return nil
	}
	tx, err := d.begin(ctx, p.OrgID)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var promptRuns []string
	seenPromptRun := map[string]bool{}
	for _, ev := range events {
		if ev.Kind == "user_prompt" && strings.TrimSpace(ev.Text) != "" && ev.RunID != "" && !seenPromptRun[ev.RunID] {
			seenPromptRun[ev.RunID] = true
			promptRuns = append(promptRuns, ev.RunID)
		}
	}

	activeStoredPrompts := map[string][]string{}
	for _, runID := range promptRuns {
		if d.postgres {
			var locked string
			_ = tx.QueryRowContext(ctx, d.rebind(`SELECT id FROM runs WHERE id = ? AND org_id = ? FOR UPDATE`), runID, p.OrgID).Scan(&locked)
		}
		rows, qerr := tx.QueryContext(ctx, d.rebind(`
			SELECT kind, text FROM trace_events
			WHERE org_id = ? AND run_id = ? AND kind IN ('user_prompt', 'assistant_response')
			ORDER BY ts_unix, id`), p.OrgID, runID)
		if qerr != nil {
			return qerr
		}
		var active []string
		for rows.Next() {
			var kind, text string
			if serr := rows.Scan(&kind, &text); serr != nil {
				rows.Close()
				return serr
			}
			if kind == "assistant_response" && strings.TrimSpace(text) != "" {
				active = active[:0]
			} else if kind == "user_prompt" && strings.TrimSpace(text) != "" {
				active = append(active, text)
			}
		}
		if rerr := rows.Err(); rerr != nil {
			rows.Close()
			return rerr
		}
		rows.Close()
		activeStoredPrompts[runID] = active
	}

	toInsert := make([]TraceEvent, 0, len(events))
	batchPromptIdx := map[string][]int{}
	batchToolResultIdx := map[string]int{}
	for _, ev := range events {
		if ev.OrgID == "" {
			ev.OrgID = p.OrgID
		}
		if ev.Kind == "tool_result" && strings.TrimSpace(ev.SpanID) != "" {
			trKey := ev.RunID + "\n" + strings.TrimSpace(ev.SpanID)
			if idx, exists := batchToolResultIdx[trKey]; exists {
				mergeDuplicateToolResult(&toInsert[idx], ev)
				continue
			}
			batchToolResultIdx[trKey] = len(toInsert)
			toInsert = append(toInsert, ev)
			continue
		}
		if len(promptRuns) > 0 {
			if ev.Kind == "assistant_response" && strings.TrimSpace(ev.Text) != "" {
				activeStoredPrompts[ev.RunID] = nil
				batchPromptIdx[ev.RunID] = nil
				toInsert = append(toInsert, ev)
				continue
			}
			if ev.Kind == "user_prompt" && strings.TrimSpace(ev.Text) != "" {
				dupStored := false
				for _, existingText := range activeStoredPrompts[ev.RunID] {
					if SameUserPromptText(existingText, ev.Text) {
						dupStored = true
						break
					}
				}
				if dupStored {
					continue
				}
				dupBatch := false
				for _, idx := range batchPromptIdx[ev.RunID] {
					if SameUserPromptText(toInsert[idx].Text, ev.Text) {
						mergeDuplicateUserPrompt(&toInsert[idx], ev)
						dupBatch = true
						break
					}
				}
				if dupBatch {
					continue
				}
				batchPromptIdx[ev.RunID] = append(batchPromptIdx[ev.RunID], len(toInsert))
				toInsert = append(toInsert, ev)
				continue
			}
		}
		toInsert = append(toInsert, ev)
	}

	// Batch-lookup existing tool_result rows per run instead of running a separate SELECT per event.
	type toolResultCandKeys struct {
		ids     []string
		spanIDs []string
	}
	trKeysByRun := map[string]*toolResultCandKeys{}
	for _, ev := range toInsert {
		if ev.Kind == "tool_result" && ev.RunID != "" {
			ck := trKeysByRun[ev.RunID]
			if ck == nil {
				ck = &toolResultCandKeys{}
				trKeysByRun[ev.RunID] = ck
			}
			if ev.ID != "" {
				ck.ids = append(ck.ids, ev.ID)
			}
			if sp := strings.TrimSpace(ev.SpanID); sp != "" {
				ck.spanIDs = append(ck.spanIDs, sp)
			}
		}
	}
	existingTRByID := map[string]TraceEvent{}
	existingTRBySpan := map[string]TraceEvent{}
	for runID, ck := range trKeysByRun {
		if len(ck.ids) == 0 && len(ck.spanIDs) == 0 {
			continue
		}
		var conds []string
		args := []any{p.OrgID, runID}
		if len(ck.ids) > 0 {
			var b strings.Builder
			for i, id := range ck.ids {
				if i > 0 {
					b.WriteByte(',')
				}
				b.WriteByte('?')
				args = append(args, id)
			}
			conds = append(conds, "id IN ("+b.String()+")")
		}
		if len(ck.spanIDs) > 0 {
			var b strings.Builder
			for i, sp := range ck.spanIDs {
				if i > 0 {
					b.WriteByte(',')
				}
				b.WriteByte('?')
				args = append(args, sp)
			}
			conds = append(conds, "span_id IN ("+b.String()+")")
		}
		rows, qErr := tx.QueryContext(ctx, d.rebind(`
			SELECT id, org_id, run_id, kind, ts, ts_unix, duration_ms, tool_name, harness, model, hostname, status,
			       text, args, result, input_tokens, output_tokens, cache_read_tokens, total_tokens,
			       truncated, redacted, span_id
			FROM trace_events
			WHERE org_id = ? AND run_id = ? AND kind = 'tool_result'
			  AND (`+strings.Join(conds, " OR ")+`)
			ORDER BY ts_unix, id`), args...)
		if qErr != nil {
			return qErr
		}
		for rows.Next() {
			var ex TraceEvent
			var truncInt, redInt int
			if serr := rows.Scan(
				&ex.ID, &ex.OrgID, &ex.RunID, &ex.Kind, &ex.Ts, &ex.TsUnix, &ex.DurationMS,
				&ex.ToolName, &ex.Harness, &ex.Model, &ex.Hostname, &ex.Status,
				&ex.Text, &ex.Args, &ex.Result, &ex.InputTokens, &ex.OutputTokens,
				&ex.CacheReadTokens, &ex.TotalTokens, &truncInt, &redInt, &ex.SpanID,
			); serr != nil {
				rows.Close()
				return serr
			}
			ex.Truncated = truncInt != 0
			ex.Redacted = redInt != 0
			if _, seen := existingTRByID[ex.ID]; !seen {
				existingTRByID[ex.ID] = ex
			}
			if sp := strings.TrimSpace(ex.SpanID); sp != "" {
				spKey := runID + "\n" + sp
				if _, seen := existingTRBySpan[spKey]; !seen {
					existingTRBySpan[spKey] = ex
				}
			}
		}
		if rerr := rows.Err(); rerr != nil {
			rows.Close()
			return rerr
		}
		rows.Close()
	}

	runHosts := map[string]string{}
	replacedRun := map[string]bool{}
	seenBatchID := map[string]bool{}
	readyRows := make([]TraceEvent, 0, len(toInsert))
	for _, ev := range toInsert {
		if ev.OrgID == "" {
			ev.OrgID = p.OrgID
		}
		ev.Hostname = contract.CleanHostname(ev.Hostname)
		if ev.Hostname != "" && ev.RunID != "" && runHosts[ev.RunID] == "" {
			runHosts[ev.RunID] = ev.Hostname
		}
		if ev.Kind == "tool_result" && ev.RunID != "" {
			existing, found := existingTRByID[ev.ID]
			if !found {
				if sp := strings.TrimSpace(ev.SpanID); sp != "" {
					existing, found = existingTRBySpan[ev.RunID+"\n"+sp]
				}
			}
			if found {
				existRes := strings.TrimSpace(existing.Result)
				newRes := strings.TrimSpace(ev.Result)
				shouldUpgrade := (newRes != "" && (existRes == "" || (existing.Truncated && !ev.Truncated && len(ev.Result) > len(existing.Result)))) ||
					(isErrorTraceStatus(ev.Status) && !isErrorTraceStatus(existing.Status))
				if !shouldUpgrade {
					continue
				}
				mergeDuplicateToolResult(&existing, ev)
				if _, derr := tx.ExecContext(ctx, d.rebind(`DELETE FROM trace_events WHERE id = ? AND org_id = ?`), existing.ID, existing.OrgID); derr != nil {
					return derr
				}
				delete(existingTRByID, existing.ID)
				if sp := strings.TrimSpace(existing.SpanID); sp != "" {
					delete(existingTRBySpan, ev.RunID+"\n"+sp)
				}
				replacedRun[ev.RunID] = true
				ev = existing
			}
		}
		if ev.ID != "" {
			if seenBatchID[ev.ID] {
				continue
			}
			seenBatchID[ev.ID] = true
		}
		readyRows = append(readyRows, ev)
	}

	// Filter out any IDs already stored in trace_events so incremental summary updates
	// count only genuinely newly-inserted rows.
	if len(readyRows) > 0 {
		alreadyStored := make(map[string]bool)
		const idCheckChunk = 200
		for start := 0; start < len(readyRows); start += idCheckChunk {
			end := start + idCheckChunk
			if end > len(readyRows) {
				end = len(readyRows)
			}
			chunkIDs := make([]string, 0, end-start)
			for _, ev := range readyRows[start:end] {
				if ev.ID != "" {
					chunkIDs = append(chunkIDs, ev.ID)
				}
			}
			if len(chunkIDs) == 0 {
				continue
			}
			inClause, inArgs := buildInClause(p.OrgID, chunkIDs)
			idRows, ierr := tx.QueryContext(ctx, d.rebind(`SELECT id FROM trace_events WHERE org_id = ? AND id IN (`+inClause+`)`), inArgs...)
			if ierr != nil {
				return ierr
			}
			for idRows.Next() {
				var gotID string
				if serr := idRows.Scan(&gotID); serr != nil {
					idRows.Close()
					return serr
				}
				alreadyStored[gotID] = true
			}
			if rerr := idRows.Err(); rerr != nil {
				idRows.Close()
				return rerr
			}
			idRows.Close()
		}
		if len(alreadyStored) > 0 {
			filtered := readyRows[:0]
			for _, ev := range readyRows {
				if !alreadyStored[ev.ID] {
					filtered = append(filtered, ev)
				}
			}
			readyRows = filtered
		}
	}

	const insertBatchSize = 40
	for start := 0; start < len(readyRows); start += insertBatchSize {
		end := start + insertBatchSize
		if end > len(readyRows) {
			end = len(readyRows)
		}
		chunk := readyRows[start:end]
		var qb strings.Builder
		qb.WriteString(`INSERT INTO trace_events (
			id, org_id, run_id, kind, ts, ts_unix, duration_ms, tool_name, harness, model, hostname, status,
			text, args, result, input_tokens, output_tokens, cache_read_tokens, total_tokens,
			truncated, redacted, span_id
		) VALUES `)
		args := make([]any, 0, len(chunk)*22)
		for i, ev := range chunk {
			if i > 0 {
				qb.WriteString(", ")
			}
			qb.WriteString("(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)")
			args = append(args,
				ev.ID, ev.OrgID, ev.RunID, ev.Kind, ev.Ts, ev.TsUnix, ev.DurationMS, ev.ToolName, ev.Harness, ev.Model, ev.Hostname, ev.Status,
				ev.Text, ev.Args, ev.Result, ev.InputTokens, ev.OutputTokens, ev.CacheReadTokens, ev.TotalTokens,
				boolInt(ev.Truncated), boolInt(ev.Redacted), ev.SpanID,
			)
		}
		qb.WriteString(` ON CONFLICT(id) DO NOTHING`)
		if _, err := tx.ExecContext(ctx, d.rebind(qb.String()), args...); err != nil {
			return err
		}
	}
	for runID, host := range runHosts {
		_, _ = tx.ExecContext(ctx, d.rebind(`UPDATE runs SET hostname = ? WHERE id = ? AND org_id = ? AND hostname = ''`), host, runID, p.OrgID)
	}

	byRun := make(map[string][]TraceEvent)
	var runOrder []string
	for _, ev := range readyRows {
		if ev.RunID == "" {
			continue
		}
		if _, exists := byRun[ev.RunID]; !exists {
			runOrder = append(runOrder, ev.RunID)
		}
		byRun[ev.RunID] = append(byRun[ev.RunID], ev)
	}
	for runID := range replacedRun {
		if _, exists := byRun[runID]; !exists {
			runOrder = append(runOrder, runID)
		}
	}
	sort.Strings(runOrder)

	var fallbackRuns []string
	for _, runID := range runOrder {
		if replacedRun[runID] {
			fallbackRuns = append(fallbackRuns, runID)
			continue
		}
		inserted := byRun[runID]
		if len(inserted) == 0 {
			continue
		}
		sort.Slice(inserted, func(i, j int) bool {
			if inserted[i].TsUnix != inserted[j].TsUnix {
				return inserted[i].TsUnix < inserted[j].TsUnix
			}
			return inserted[i].ID < inserted[j].ID
		})
		if err := d.appendTraceEventsSummaryTx(ctx, tx, p.OrgID, runID, inserted); err != nil {
			return err
		}
	}
	if len(fallbackRuns) > 0 {
		if err := d.recomputeRunSummariesTx(ctx, tx, p.OrgID, fallbackRuns); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ListTraceEvents returns events for a run in time order.
func (d *DB) ListTraceEvents(ctx context.Context, orgID, runID string) ([]TraceEvent, error) {
	var out []TraceEvent
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT id, org_id, run_id, kind, ts, ts_unix, duration_ms, tool_name, harness, model, hostname, status,
			       text, args, result, input_tokens, output_tokens, cache_read_tokens, total_tokens,
			       truncated, redacted, span_id
			FROM trace_events WHERE org_id = ? AND run_id = ?
			ORDER BY ts_unix, id`), orgID, runID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var ev TraceEvent
			var truncated, redacted int
			if err := rows.Scan(
				&ev.ID, &ev.OrgID, &ev.RunID, &ev.Kind, &ev.Ts, &ev.TsUnix, &ev.DurationMS,
				&ev.ToolName, &ev.Harness, &ev.Model, &ev.Hostname, &ev.Status,
				&ev.Text, &ev.Args, &ev.Result,
				&ev.InputTokens, &ev.OutputTokens, &ev.CacheReadTokens, &ev.TotalTokens,
				&truncated, &redacted, &ev.SpanID,
			); err != nil {
				return err
			}
			ev.Truncated = truncated != 0
			ev.Redacted = redacted != 0
			out = append(out, ev)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return DedupeTraceEvents(out), nil
}

// GetTraceEvent returns a single trace event's full payload by run and event ID.
func (d *DB) GetTraceEvent(ctx context.Context, orgID, runID, eventID string) (TraceEvent, bool, error) {
	var (
		ev    TraceEvent
		found bool
	)
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		var truncated, redacted int
		err := qx.QueryRowContext(ctx, d.rebind(`
			SELECT id, org_id, run_id, kind, ts, ts_unix, duration_ms, tool_name, harness, model, hostname, status,
			       text, args, result, input_tokens, output_tokens, cache_read_tokens, total_tokens,
			       truncated, redacted, span_id
			FROM trace_events WHERE org_id = ? AND run_id = ? AND id = ?
			LIMIT 1`), orgID, runID, eventID).Scan(
			&ev.ID, &ev.OrgID, &ev.RunID, &ev.Kind, &ev.Ts, &ev.TsUnix, &ev.DurationMS,
			&ev.ToolName, &ev.Harness, &ev.Model, &ev.Hostname, &ev.Status,
			&ev.Text, &ev.Args, &ev.Result,
			&ev.InputTokens, &ev.OutputTokens, &ev.CacheReadTokens, &ev.TotalTokens,
			&truncated, &redacted, &ev.SpanID,
		)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		ev.Truncated = truncated != 0
		ev.Redacted = redacted != 0
		found = true
		return nil
	})
	return ev, found, err
}

// LatestSessionRun is the newest run in a session for this owner that is still open.
func (d *DB) LatestSessionRun(ctx context.Context, orgID, owner, sessionID string) (RunMeta, error) {
	owner = strings.ToLower(strings.TrimSpace(owner))
	sessionID = strings.TrimSpace(sessionID)
	if owner == "" || sessionID == "" {
		return RunMeta{}, ErrNotFound
	}
	q := `SELECT ` + runSelect + ` FROM runs WHERE runs.org_id = ? AND lower(runs.owner_email) = ? AND runs.session_id = ? AND runs.finalized = 0 ORDER BY runs.created_unix DESC, runs.id DESC LIMIT 1`
	return d.scanRun(ctx, orgID, d.rebind(q), orgID, owner, sessionID)
}

// LatestAnySessionRun is the newest run in a session for this owner, whether
// open or already finalized.
func (d *DB) LatestAnySessionRun(ctx context.Context, orgID, owner, sessionID string) (RunMeta, error) {
	owner = strings.ToLower(strings.TrimSpace(owner))
	sessionID = strings.TrimSpace(sessionID)
	if owner == "" || sessionID == "" {
		return RunMeta{}, ErrNotFound
	}
	q := `SELECT ` + runSelect + ` FROM runs WHERE runs.org_id = ? AND lower(runs.owner_email) = ? AND runs.session_id = ? ORDER BY runs.created_unix DESC, runs.id DESC LIMIT 1`
	return d.scanRun(ctx, orgID, d.rebind(q), orgID, owner, sessionID)
}

// LatestRunTraceEndUnix returns the maximum trace event end timestamp (nanoseconds)
// recorded on runID, or 0 when no trace events exist.
func (d *DB) LatestRunTraceEndUnix(ctx context.Context, orgID, runID string) int64 {
	var maxUnix int64
	_ = d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		return qx.QueryRowContext(ctx, d.rebind(`
			SELECT COALESCE(MAX(ts_unix + CAST(duration_ms AS BIGINT) * 1000000), 0)
			FROM trace_events WHERE org_id = ? AND run_id = ?`), orgID, runID).Scan(&maxUnix)
	})
	return maxUnix
}

// TraceNow is the clock used when an event has no timestamp.
func TraceNow() (string, int64) {
	now := time.Now().UTC()
	return now.Format(time.RFC3339Nano), now.UnixNano()
}
