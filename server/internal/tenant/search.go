package tenant

import (
	"context"
	"database/sql"
	"encoding/json"
	"sort"
	"strings"
	"unicode"

	"github.com/23Step/23step/cli/pkg/contract"
)

// Step search is full-text search over every piece of text a step stores:
// the run name, prompt, session metadata, and source; agent trace events (user
// prompts, responses, thoughts, tool calls and results); shell commands and
// their notes; and frame titles, apps, windows, URLs, and agent notes.
//
// Supported query syntax (in both Runs and Sessions search):
//   - Bare words: prefix match, case-insensitive, implicit AND
//   - "exact phrase" / "word": exact word/phrase match including punctuation
//   - case:"ExactCase": case-sensitive exact match
//   - OR, AND, NOT, -term, -"phrase", (...): boolean logic, exclusion, grouping
//   - Wildcards: tax*, *_spec.rb, deploy/*payments
//   - Field filters: prompt:, response:, thought:, tool:, args:, result:, cmd:,
//     cwd:, url:, window:, app:, note:, title:, session:, conv:, repo:, branch:,
//     host:, author:, harness:, model:, agent:, has:, is:, in:
//
// Postgres matches stored tsvector columns through GIN indexes. SQLite uses
// FTS5 external-content tables kept in sync by triggers. Exact quotes use FTS /
// tsvector exact token phrases (without prefix expansion) paired with literal
// per-column verification.

const (
	maxHitsPerSource = 400
)

// SearchTerms returns the positive searchable terms extracted from query.
// Quoted phrases have their surrounding quotes stripped and are kept intact.
// Negated terms and metadata-only qualifiers (has:/is:/in:) are excluded.
func SearchTerms(query string) []string {
	pq, ok := ParseSearchQuery(query)
	if !ok {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for _, spec := range pq.PositiveTerms() {
		w := spec.Value
		if w == "" || (!spec.Exact && !spec.Wildcard && !hasWordRune(w)) {
			continue
		}
		key := strings.ToLower(w)
		if spec.CaseSensitive {
			key = "cs:" + w
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, w)
		if len(out) == maxSearchTerms {
			break
		}
	}
	return out
}

func hasWordRune(s string) bool {
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return true
		}
	}
	return false
}

func isASCIIPunct(r rune) bool {
	return r < 0x80 && !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9')
}

func isPGTokenSep(r rune) bool {
	return isASCIIPunct(r) || unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r)
}

// pgTSQueryTerm builds a single Postgres to_tsquery('simple', ...) operand.
// When prefix is true, the last token receives ':*'. When prefix is false
// (exact quoted phrases/words), every token is matched strictly without ':*'.
func pgTSQueryTerm(term string, prefix bool) string {
	words := strings.FieldsFunc(term, isPGTokenSep)
	if len(words) == 0 {
		return ""
	}
	for j, w := range words {
		words[j] = `'` + w + `'`
	}
	if prefix {
		words[len(words)-1] += ":*"
	}
	phrase := strings.Join(words, " <-> ")
	if len(words) > 1 {
		phrase = "(" + phrase + ")"
	}
	return phrase
}

// pgTSQuery builds a to_tsquery('simple', ...) string, every word a prefix.
// A word with ASCII punctuation becomes a phrase of its parts, which the
// split half of the stored vector (see pgVectorExpr) matches. Other words
// match the parser's own tokens.
func pgTSQuery(terms []string) string {
	var parts []string
	for _, t := range terms {
		if phrase := pgTSQueryTerm(t, true); phrase != "" {
			parts = append(parts, phrase)
		}
	}
	return strings.Join(parts, " & ")
}

// pgVectorExpr is the Postgres search vector over cols of alias: the text as
// the parser tokenizes it, followed by the same text with every run of
// non-alphanumerics replaced by a space. The DDL and the prompts-only
// predicate share it so the expression indexes apply.
func pgVectorExpr(alias string, cols []string) string {
	if alias != "" {
		alias += "."
	}
	parts := make([]string, len(cols))
	for i, c := range cols {
		parts[i] = `coalesce(` + alias + c + `, '')`
	}
	doc := strings.Join(parts, ` || ' ' || `)
	return `to_tsvector('simple', ` + doc + `) || to_tsvector('simple', regexp_replace(` + doc + `, '[^[:alnum:]]+', ' ', 'g'))`
}

// pgTraceVectorExpr builds a lighter stored tsvector for trace_events: it caps
// bulky text (4 KiB), tool args (1 KiB), and tool results (512 B) instead of
// indexing full 32 KiB payloads, cutting GIN index size and write amplification
// while keeping prompts, responses, tool calls, summaries, and hostnames searchable.
func pgTraceVectorExpr(alias string) string {
	if alias != "" {
		alias += "."
	}
	doc := `left(coalesce(` + alias + `text, ''), 4096) || ' ' || coalesce(` + alias + `tool_name, '') || ' ' || left(coalesce(` + alias + `args, ''), 1024) || ' ' || left(coalesce(` + alias + `result, ''), 512) || ' ' || coalesce(` + alias + `hostname, '')`
	return `to_tsvector('simple', ` + doc + `) || to_tsvector('simple', regexp_replace(` + doc + `, '[^[:alnum:]]+', ' ', 'g'))`
}

// ftsQuery builds an FTS5 MATCH string: each word is a quoted prefix phrase.
func ftsQuery(terms []string) string {
	parts := make([]string, len(terms))
	for i, t := range terms {
		parts[i] = `"` + strings.ReplaceAll(t, `"`, `""`) + `"*`
	}
	return strings.Join(parts, " AND ")
}

func ftsPrefixExpr(term string) string {
	return `"` + strings.ReplaceAll(term, `"`, `""`) + `"*`
}

func ftsExactPhraseExpr(term string) string {
	words := wordParts(term)
	if len(words) == 0 || !hasWordRune(term) {
		return ""
	}
	return `"` + strings.ReplaceAll(strings.Join(words, " "), `"`, `""`) + `"`
}

func wildcardLikePattern(pattern string) string {
	var b strings.Builder
	b.WriteByte('%')
	prevStar := false
	for _, r := range strings.ToLower(pattern) {
		switch r {
		case '*':
			if !prevStar {
				b.WriteByte('%')
				prevStar = true
			}
		case '\\', '%', '_':
			prevStar = false
			b.WriteByte('\\')
			b.WriteRune(r)
		default:
			prevStar = false
			b.WriteRune(r)
		}
	}
	if !prevStar {
		b.WriteByte('%')
	}
	return b.String()
}

// wildcardLeadingPrefix returns a leading non-wildcard word prefix (at least 2
// runes) when pattern begins with literal characters before its first '*'.
func wildcardLeadingPrefix(pattern string) string {
	idx := strings.IndexByte(pattern, '*')
	if idx <= 0 {
		return ""
	}
	lead := pattern[:idx]
	if !hasWordRune(lead) || len([]rune(lead)) < 2 {
		return ""
	}
	return lead
}

// searchSource is one table that carries step text.
type searchSource struct {
	table string
	fts   string
	cols  []string
}

var (
	searchRuns     = searchSource{table: "runs", fts: "runs_fts", cols: []string{"name", "prompt", "source", "hostname", "session_title", "conversation_id", "agent_name", "agent_role", "git_repo", "git_branch", "workspace"}}
	searchFrames   = searchSource{table: "frame_meta", fts: "frame_meta_fts", cols: []string{"description", "title", "app", "window_title", "url", "hostname"}}
	searchCommands = searchSource{table: "commands", fts: "commands_fts", cols: []string{"command", "cwd", "shell", "note", "hostname"}}
	searchTraces   = searchSource{table: "trace_events", fts: "trace_events_fts", cols: []string{"text", "tool_name", "args", "result", "hostname"}}
	searchSources  = []searchSource{searchRuns, searchFrames, searchCommands, searchTraces}
)

// stepQuery wraps the parsed search AST.
type stepQuery struct {
	parsed ParsedSearchQuery
}

func parseStepQuery(query string) (stepQuery, bool) {
	pq, ok := ParseSearchQuery(query)
	if !ok {
		return stepQuery{}, false
	}
	return stepQuery{parsed: pq}, true
}

func (d *DB) likeAnyCol(alias string, cols []string, pattern string) (string, []any) {
	parts := make([]string, len(cols))
	args := make([]any, len(cols))
	for i, c := range cols {
		parts[i] = `lower(` + alias + `.` + c + `) LIKE ? ESCAPE '\'`
		args[i] = pattern
	}
	return `(` + strings.Join(parts, ` OR `) + `)`, args
}

func (d *DB) caseSubstrAnyCol(alias string, cols []string, needle string) (string, []any) {
	parts := make([]string, len(cols))
	args := make([]any, len(cols))
	for i, c := range cols {
		if d.postgres {
			parts[i] = `strpos(` + alias + `.` + c + `, ?) > 0`
		} else {
			parts[i] = `instr(` + alias + `.` + c + `, ?) > 0`
		}
		args[i] = needle
	}
	return `(` + strings.Join(parts, ` OR `) + `)`, args
}

// matchTerm returns a SQL predicate on alias (a row of src) restricted to cols
// for one SearchTermSpec. A nil cols means every searchable column of src.
func (d *DB) matchTerm(src searchSource, alias string, cols []string, spec SearchTermSpec) (string, []any) {
	full := cols == nil
	if full {
		cols = src.cols
	}
	if spec.Wildcard {
		pat := wildcardLikePattern(spec.Value)
		likeClause, likeArgs := d.likeAnyCol(alias, cols, pat)
		if lead := wildcardLeadingPrefix(spec.Value); lead != "" {
			idxClause, idxArgs := d.matchIndexed(src, alias, cols, full, lead, true)
			if idxClause != "" {
				return `(` + idxClause + ` AND ` + likeClause + `)`, append(idxArgs, likeArgs...)
			}
		}
		return likeClause, likeArgs
	}
	if spec.Exact {
		var verifyClause string
		var verifyArgs []any
		if spec.CaseSensitive {
			verifyClause, verifyArgs = d.caseSubstrAnyCol(alias, cols, spec.Value)
		} else {
			verifyClause, verifyArgs = d.likeAnyCol(alias, cols, likePattern(spec.Value))
		}
		if hasWordRune(spec.Value) {
			idxClause, idxArgs := d.matchIndexed(src, alias, cols, full, spec.Value, false)
			if idxClause != "" {
				return `(` + idxClause + ` AND ` + verifyClause + `)`, append(idxArgs, verifyArgs...)
			}
		}
		return verifyClause, verifyArgs
	}
	if !hasWordRune(spec.Value) {
		return d.likeAnyCol(alias, cols, likePattern(spec.Value))
	}
	idxClause, idxArgs := d.matchIndexed(src, alias, cols, full, spec.Value, true)
	if idxClause == "" {
		return d.likeAnyCol(alias, cols, likePattern(spec.Value))
	}
	return idxClause, idxArgs
}

func (d *DB) matchIndexed(src searchSource, alias string, cols []string, full bool, val string, prefix bool) (string, []any) {
	if d.postgres {
		tsq := pgTSQueryTerm(val, prefix)
		if tsq == "" {
			return "", nil
		}
		if full {
			return alias + `.search_tsv @@ to_tsquery('simple', ?)`, []any{tsq}
		}
		if src.table == "runs" && len(cols) == 1 && cols[0] == "prompt" {
			return `(` + pgVectorExpr(alias, cols) + `) @@ to_tsquery('simple', ?)`, []any{tsq}
		}
		// Pre-filter with the stored GIN search_tsv index before restricting to specific columns.
		return `(` + alias + `.search_tsv @@ to_tsquery('simple', ?) AND (` + pgVectorExpr(alias, cols) + `) @@ to_tsquery('simple', ?))`, []any{tsq, tsq}
	}
	var expr string
	if prefix {
		expr = ftsPrefixExpr(val)
	} else {
		expr = ftsExactPhraseExpr(val)
	}
	if expr == "" {
		return "", nil
	}
	if !full {
		expr = `{` + strings.Join(cols, " ") + `} : (` + expr + `)`
	}
	return alias + `.rowid IN (SELECT rowid FROM ` + src.fts + ` WHERE ` + src.fts + ` MATCH ?)`, []any{expr}
}

// matchPlainColumn matches a non-FTS column directly (e.g. runs.session_id, runs.owner_email).
func (d *DB) matchPlainColumn(colExpr string, spec SearchTermSpec, exactEquality bool) (string, []any) {
	if spec.Wildcard {
		return `lower(` + colExpr + `) LIKE ? ESCAPE '\'`, []any{wildcardLikePattern(spec.Value)}
	}
	if spec.CaseSensitive {
		if d.postgres {
			return `strpos(` + colExpr + `, ?) > 0`, []any{spec.Value}
		}
		return `instr(` + colExpr + `, ?) > 0`, []any{spec.Value}
	}
	if spec.Exact && exactEquality {
		return `lower(trim(` + colExpr + `)) = ?`, []any{strings.ToLower(strings.TrimSpace(spec.Value))}
	}
	return `lower(` + colExpr + `) LIKE ? ESCAPE '\'`, []any{likePattern(spec.Value)}
}

// stepMatch is the ListSteps and SearchRuns predicate on runs. promptsOnly
// narrows unqualified terms to the run prompt and user prompts recorded by
// agent hooks.
func (d *DB) stepMatch(q stepQuery, promptsOnly bool) (string, []any) {
	defaultScope := q.parsed.Scope
	if promptsOnly {
		defaultScope = "prompts"
	}
	return d.compileExpr(q.parsed.Root, defaultScope)
}

func (d *DB) compileExpr(expr *SearchExpr, defaultScope string) (string, []any) {
	if expr == nil {
		return `1 = 1`, nil
	}
	switch expr.Kind {
	case searchNodeAnd:
		lc, la := d.compileExpr(expr.Left, defaultScope)
		rc, ra := d.compileExpr(expr.Right, defaultScope)
		return `(` + lc + ` AND ` + rc + `)`, append(la, ra...)
	case searchNodeOr:
		lc, la := d.compileExpr(expr.Left, defaultScope)
		rc, ra := d.compileExpr(expr.Right, defaultScope)
		return `(` + lc + ` OR ` + rc + `)`, append(la, ra...)
	case searchNodeNot:
		ic, ia := d.compileExpr(expr.Left, defaultScope)
		return `NOT (` + ic + `)`, ia
	case searchNodeTerm:
		return d.compileTermOnRun(expr.Term, defaultScope)
	default:
		return `1 = 1`, nil
	}
}

func (d *DB) compileTermOnRun(spec SearchTermSpec, defaultScope string) (string, []any) {
	switch spec.Field {
	case "has":
		return d.compileHasFilter(spec.Value)
	case "is":
		return d.compileIsFilter(spec.Value)
	case "in":
		return d.compileInPresence(spec.Value)
	case "prompt":
		return d.matchPromptScope(spec)
	case "response":
		return d.matchTraceKind(spec, "assistant_response", []string{"text"})
	case "thought":
		return d.matchTraceKind(spec, "thought", []string{"text"})
	case "tool":
		return d.matchTraceCols(spec, []string{"tool_name"})
	case "args":
		return d.matchTraceCols(spec, []string{"args"})
	case "result":
		return d.matchTraceCols(spec, []string{"result"})
	case "cmd":
		return d.matchSubtable(searchCommands, "c", nil, spec)
	case "cwd":
		rClause, rArgs := d.matchTerm(searchRuns, "runs", []string{"workspace"}, spec)
		cClause, cArgs := d.matchTerm(searchCommands, "c", []string{"cwd"}, spec)
		return `(` + rClause + ` OR EXISTS (SELECT 1 FROM commands c WHERE c.run_id = runs.id AND c.org_id = runs.org_id AND ` + cClause + `))`, append(rArgs, cArgs...)
	case "url":
		return d.matchSubtable(searchFrames, "fm", []string{"url"}, spec)
	case "window":
		return d.matchSubtable(searchFrames, "fm", []string{"window_title"}, spec)
	case "app":
		rClause, rArgs := d.matchTerm(searchRuns, "runs", []string{"source"}, spec)
		fClause, fArgs := d.matchTerm(searchFrames, "fm", []string{"app"}, spec)
		return `(` + rClause + ` OR EXISTS (SELECT 1 FROM frame_meta fm WHERE fm.run_id = runs.id AND fm.org_id = runs.org_id AND ` + fClause + `))`, append(rArgs, fArgs...)
	case "note":
		fClause, fArgs := d.matchTerm(searchFrames, "fm", []string{"description"}, spec)
		cClause, cArgs := d.matchTerm(searchCommands, "c", []string{"note"}, spec)
		return `(EXISTS (SELECT 1 FROM frame_meta fm WHERE fm.run_id = runs.id AND fm.org_id = runs.org_id AND ` + fClause + `) OR EXISTS (SELECT 1 FROM commands c WHERE c.run_id = runs.id AND c.org_id = runs.org_id AND ` + cClause + `))`, append(fArgs, cArgs...)
	case "title":
		rClause, rArgs := d.matchTerm(searchRuns, "runs", []string{"name", "session_title"}, spec)
		fClause, fArgs := d.matchTerm(searchFrames, "fm", []string{"title"}, spec)
		return `(` + rClause + ` OR EXISTS (SELECT 1 FROM frame_meta fm WHERE fm.run_id = runs.id AND fm.org_id = runs.org_id AND ` + fClause + `))`, append(rArgs, fArgs...)
	case "session":
		rClause, rArgs := d.matchTerm(searchRuns, "runs", []string{"session_title", "conversation_id"}, spec)
		sidClause, sidArgs := d.matchPlainColumn("runs.session_id", spec, spec.Exact && !strings.Contains(spec.Value, " "))
		return `(` + rClause + ` OR ` + sidClause + `)`, append(rArgs, sidArgs...)
	case "conv":
		rClause, rArgs := d.matchTerm(searchRuns, "runs", []string{"conversation_id"}, spec)
		sidClause, sidArgs := d.matchPlainColumn("runs.session_id", spec, spec.Exact && !strings.Contains(spec.Value, " "))
		return `(` + rClause + ` OR ` + sidClause + `)`, append(rArgs, sidArgs...)
	case "repo":
		return d.matchTerm(searchRuns, "runs", []string{"git_repo"}, spec)
	case "branch":
		return d.matchTerm(searchRuns, "runs", []string{"git_branch"}, spec)
	case "host":
		rClause, rArgs := d.matchTerm(searchRuns, "runs", []string{"hostname"}, spec)
		fClause, fArgs := d.matchTerm(searchFrames, "fm", []string{"hostname"}, spec)
		cClause, cArgs := d.matchTerm(searchCommands, "c", []string{"hostname"}, spec)
		tClause, tArgs := d.matchTerm(searchTraces, "te", []string{"hostname"}, spec)
		args := append(rArgs, fArgs...)
		args = append(args, cArgs...)
		args = append(args, tArgs...)
		return `(` + rClause +
			` OR EXISTS (SELECT 1 FROM frame_meta fm WHERE fm.run_id = runs.id AND fm.org_id = runs.org_id AND ` + fClause + `)` +
			` OR EXISTS (SELECT 1 FROM commands c WHERE c.run_id = runs.id AND c.org_id = runs.org_id AND ` + cClause + `)` +
			` OR EXISTS (SELECT 1 FROM trace_events te WHERE te.run_id = runs.id AND te.org_id = runs.org_id AND ` + tClause + `))`, args
	case "author":
		return d.matchPlainColumn("runs.owner_email", spec, spec.Exact && strings.Contains(spec.Value, "@"))
	case "harness":
		return d.matchHarnessOrModel("primary_harness", "harness", spec)
	case "model":
		return d.matchHarnessOrModel("primary_model", "model", spec)
	case "agent":
		return d.matchTerm(searchRuns, "runs", []string{"agent_name", "agent_role"}, spec)
	}

	// Unqualified text term: honor defaultScope (e.g. promptsOnly or in:<scope>).
	switch defaultScope {
	case "prompts":
		return d.matchPromptScope(spec)
	case "responses":
		return d.matchTraceKind(spec, "assistant_response", []string{"text"})
	case "thoughts":
		return d.matchTraceKind(spec, "thought", []string{"text"})
	case "tools":
		return d.matchTraceCols(spec, []string{"tool_name", "args", "result"})
	case "commands":
		return d.matchSubtable(searchCommands, "c", nil, spec)
	case "frames":
		return d.matchSubtable(searchFrames, "fm", nil, spec)
	}

	// Full search across runs, frames, commands, and trace_events.
	clauses := make([]string, 0, 5)
	var args []any
	runClause, runArgs := d.matchTerm(searchRuns, "runs", nil, spec)
	clauses = append(clauses, runClause)
	args = append(args, runArgs...)
	// Also allow direct lookup by session_id (e.g. pasting a session ID on /app/sessions).
	if !strings.Contains(spec.Value, " ") {
		sidClause, sidArgs := d.matchPlainColumn("runs.session_id", spec, spec.Exact)
		clauses = append(clauses, sidClause)
		args = append(args, sidArgs...)
	}
	for _, s := range []struct {
		src   searchSource
		alias string
	}{{searchFrames, "fm"}, {searchCommands, "c"}, {searchTraces, "te"}} {
		clause, cargs := d.matchTerm(s.src, s.alias, nil, spec)
		clauses = append(clauses, `EXISTS (SELECT 1 FROM `+s.src.table+` `+s.alias+` WHERE `+s.alias+`.run_id = runs.id AND `+s.alias+`.org_id = runs.org_id AND `+clause+`)`)
		args = append(args, cargs...)
	}
	return `(` + strings.Join(clauses, `
			OR `) + `)`, args
}

func (d *DB) matchPromptScope(spec SearchTermSpec) (string, []any) {
	runClause, runArgs := d.matchTerm(searchRuns, "runs", []string{"prompt"}, spec)
	teClause, teArgs := d.matchTerm(searchTraces, "te", []string{"text"}, spec)
	return `(` + runClause + `
			OR EXISTS (
				SELECT 1 FROM trace_events te
				WHERE te.run_id = runs.id AND te.org_id = runs.org_id AND te.kind = 'user_prompt' AND ` + teClause + `
			))`, append(runArgs, teArgs...)
}

func (d *DB) matchTraceKind(spec SearchTermSpec, kind string, cols []string) (string, []any) {
	teClause, teArgs := d.matchTerm(searchTraces, "te", cols, spec)
	args := append([]any{kind}, teArgs...)
	return `EXISTS (SELECT 1 FROM trace_events te WHERE te.run_id = runs.id AND te.org_id = runs.org_id AND te.kind = ? AND ` + teClause + `)`, args
}

func (d *DB) matchTraceCols(spec SearchTermSpec, cols []string) (string, []any) {
	teClause, teArgs := d.matchTerm(searchTraces, "te", cols, spec)
	return `EXISTS (SELECT 1 FROM trace_events te WHERE te.run_id = runs.id AND te.org_id = runs.org_id AND ` + teClause + `)`, teArgs
}

func (d *DB) matchSubtable(src searchSource, alias string, cols []string, spec SearchTermSpec) (string, []any) {
	clause, cargs := d.matchTerm(src, alias, cols, spec)
	return `EXISTS (SELECT 1 FROM ` + src.table + ` ` + alias + ` WHERE ` + alias + `.run_id = runs.id AND ` + alias + `.org_id = runs.org_id AND ` + clause + `)`, cargs
}

func (d *DB) matchHarnessOrModel(runCol, traceCol string, spec SearchTermSpec) (string, []any) {
	rClause, rArgs := d.matchPlainColumn("runs."+runCol, spec, spec.Exact)
	uClause, uArgs := d.matchPlainColumn("runs.usage_summary", spec, false)
	tClause, tArgs := d.matchPlainColumn("te."+traceCol, spec, spec.Exact)
	args := append(rArgs, uArgs...)
	args = append(args, tArgs...)
	return `(` + rClause + ` OR ((runs.summary_synced = 0 OR ` + uClause + `) AND EXISTS (SELECT 1 FROM trace_events te WHERE te.org_id = runs.org_id AND te.run_id = runs.id AND ` + tClause + `)))`, args
}

func (d *DB) compileHasFilter(val string) (string, []any) {
	switch strings.ToLower(strings.TrimSpace(val)) {
	case "error", "errors":
		return `((runs.summary_synced = 1 AND (runs.failed_command_count > 0 OR runs.tool_error_count > 0 OR runs.other_error_count > 0 OR runs.outcome = 'error')) OR (runs.summary_synced = 0 AND (EXISTS (SELECT 1 FROM commands cmd WHERE cmd.org_id = runs.org_id AND cmd.run_id = runs.id AND cmd.exit_code IS NOT NULL AND cmd.exit_code <> 0) OR EXISTS (SELECT 1 FROM trace_events te WHERE te.org_id = runs.org_id AND te.run_id = runs.id AND (lower(te.status) LIKE '%err%' OR lower(te.status) LIKE '%fail%' OR lower(te.status) LIKE '%deny%' OR lower(te.status) LIKE '%denied%' OR lower(trim(te.status)) IN ('max_invocations', 'max_forced_invocations'))))))`, nil
	case "screenshot", "screenshots", "frame", "frames":
		return `((runs.summary_synced = 1 AND runs.screenshot_count > 0) OR (runs.summary_synced = 0 AND EXISTS (SELECT 1 FROM frame_meta fm WHERE fm.org_id = runs.org_id AND fm.run_id = runs.id AND fm.seq > 0 AND NOT (fm.branch_id = '' AND fm.seq > ? AND fm.app = 'Artifact'))))`, []any{contract.ArtifactSeqBase}
	case "command", "commands", "cmd", "cmds":
		return `((runs.summary_synced = 1 AND runs.command_count > 0) OR EXISTS (SELECT 1 FROM commands cmd WHERE cmd.org_id = runs.org_id AND cmd.run_id = runs.id))`, nil
	case "background", "bg", "subagent", "subagents":
		return `runs.is_background = 1`, nil
	default:
		return `1 = 0`, nil
	}
}

func (d *DB) compileIsFilter(val string) (string, []any) {
	switch strings.ToLower(strings.TrimSpace(val)) {
	case "running", "live":
		return `runs.finalized = 0`, nil
	case "completed", "done", "ok":
		return `(runs.finalized = 1 AND runs.killed = 0 AND (runs.outcome = '' OR lower(runs.outcome) = 'completed'))`, nil
	case "killed":
		return `runs.killed = 1`, nil
	case "error", "failed", "err":
		return `(lower(runs.outcome) = 'error' OR (runs.summary_synced = 1 AND (runs.failed_command_count > 0 OR runs.tool_error_count > 0 OR runs.other_error_count > 0)))`, nil
	case "stopped", "stopped_by_user", "canceled", "cancelled":
		return `(lower(runs.outcome) = 'stopped' OR lower(runs.outcome) = 'stopped_by_user')`, nil
	case "quota", "quota_exceeded":
		return `(lower(runs.outcome) = 'quota_exceeded' OR lower(runs.outcome) = 'quota')`, nil
	case "background", "bg", "subagent":
		return `runs.is_background = 1`, nil
	case "foreground", "fg":
		return `runs.is_background = 0`, nil
	case "private", "squad", "team", "org", "public":
		return `lower(runs.visibility) = ?`, []any{strings.ToLower(strings.TrimSpace(val))}
	default:
		return `1 = 0`, nil
	}
}

func (d *DB) compileInPresence(scope string) (string, []any) {
	switch scope {
	case "prompts":
		return `(runs.prompt <> '' OR EXISTS (SELECT 1 FROM trace_events te WHERE te.org_id = runs.org_id AND te.run_id = runs.id AND te.kind = 'user_prompt'))`, nil
	case "responses":
		return `EXISTS (SELECT 1 FROM trace_events te WHERE te.org_id = runs.org_id AND te.run_id = runs.id AND te.kind = 'assistant_response')`, nil
	case "thoughts":
		return `EXISTS (SELECT 1 FROM trace_events te WHERE te.org_id = runs.org_id AND te.run_id = runs.id AND te.kind = 'thought')`, nil
	case "tools":
		return `EXISTS (SELECT 1 FROM trace_events te WHERE te.org_id = runs.org_id AND te.run_id = runs.id AND te.kind IN ('tool_call', 'tool_result'))`, nil
	case "commands":
		return `EXISTS (SELECT 1 FROM commands c WHERE c.org_id = runs.org_id AND c.run_id = runs.id)`, nil
	case "frames":
		return `EXISTS (SELECT 1 FROM frame_meta fm WHERE fm.org_id = runs.org_id AND fm.run_id = runs.id)`, nil
	default:
		return `1 = 1`, nil
	}
}

// SearchHit is the text that made a step match, for the list page.
type SearchHit struct {
	// Kind is user_prompt, assistant_response, thought, tool_call,
	// tool_result, subagent, session, command, note, frame, prompt, name,
	// hostname, author, harness, or model.
	Kind string
	// Field names the column inside Kind, for example args or url.
	Field string
	Text  string
	rank  int
}

// Rank returns the display priority of this hit (lower is higher priority).
func (h SearchHit) Rank() int {
	return rankOf(h.Kind)
}

// hitRank orders hit kinds. Prompts first, because finding a prompt is the
// common reason to search.
var hitRank = map[string]int{
	"prompt": 0, "user_prompt": 1, "assistant_response": 2, "thought": 3,
	"tool_call": 4, "tool_result": 5, "subagent": 6, "session": 7,
	"command": 8, "note": 9, "frame": 10, "name": 11, "hostname": 12,
	"harness": 13, "model": 14, "author": 15,
}

func rankOf(kind string) int {
	if r, ok := hitRank[kind]; ok {
		return r
	}
	return 20
}

// SearchHits returns, for each run in runs, the best-ranked text that
// matches query. runs must already have passed the visibility predicate;
// the lookups are still scoped to the caller's org.
func (d *DB) SearchHits(ctx context.Context, p Principal, runs []RunMeta, query string, promptsOnly bool) (map[string]SearchHit, error) {
	pq, ok := ParseSearchQuery(query)
	if !ok || len(runs) == 0 {
		return nil, nil
	}
	posTerms := pq.PositiveTerms()
	if len(posTerms) == 0 {
		return nil, nil
	}
	defaultScope := pq.Scope
	if promptsOnly {
		defaultScope = "prompts"
	}

	// Partition positive terms by which tables/scopes they can match.
	var (
		traceTerms []SearchTermSpec
		cmdTerms   []SearchTermSpec
		frameTerms []SearchTermSpec
	)
	for _, t := range posTerms {
		eff := t.Field
		if eff == "" {
			switch defaultScope {
			case "prompts":
				eff = "prompt"
			case "responses":
				eff = "response"
			case "thoughts":
				eff = "thought"
			case "tools":
				eff = "tools_any"
			case "commands":
				eff = "cmd"
			case "frames":
				eff = "frames_any"
			}
		}
		switch eff {
		case "":
			traceTerms = append(traceTerms, t)
			cmdTerms = append(cmdTerms, t)
			frameTerms = append(frameTerms, t)
		case "prompt", "response", "thought", "tool", "args", "result", "tools_any", "harness", "model":
			traceTerms = append(traceTerms, t)
		case "cmd", "cwd":
			cmdTerms = append(cmdTerms, t)
		case "note":
			cmdTerms = append(cmdTerms, t)
			frameTerms = append(frameTerms, t)
		case "url", "window", "app", "title", "frames_any":
			frameTerms = append(frameTerms, t)
		case "host":
			traceTerms = append(traceTerms, t)
			cmdTerms = append(cmdTerms, t)
			frameTerms = append(frameTerms, t)
		}
	}

	ids := make([]any, 0, len(runs))
	marks := make([]string, 0, len(runs))
	for _, r := range runs {
		ids = append(ids, r.ID)
		marks = append(marks, "?")
	}
	in := `(` + strings.Join(marks, ",") + `)`

	best := map[string]SearchHit{}
	bestMatchesAll := map[string]bool{}
	offer := func(runID string, h SearchHit, matchesAll bool) {
		h.rank = rankOf(h.Kind)
		if cur, ok := best[runID]; ok {
			curAll := bestMatchesAll[runID]
			if curAll && !matchesAll && cur.rank <= h.rank+2 {
				return
			}
			if curAll == matchesAll && cur.rank <= h.rank {
				return
			}
			if !curAll && matchesAll && cur.rank < h.rank-4 {
				return
			}
		}
		best[runID] = h
		bestMatchesAll[runID] = matchesAll
	}

	// 1. Check in-memory RunMeta fields first (zero extra queries).
	type runCand struct {
		kind  string
		field string
		text  string
	}
	for _, r := range runs {
		cands := []runCand{
			{kind: "prompt", field: "prompt", text: r.Prompt},
			{kind: "name", field: "name", text: r.Name},
			{kind: "session", field: "session_title", text: r.SessionTitle},
			{kind: "session", field: "session_id", text: r.SessionID},
			{kind: "session", field: "conversation_id", text: r.ConversationID},
			{kind: "subagent", field: "agent_name", text: strings.TrimSpace(r.AgentName + " " + r.AgentRole)},
			{kind: "session", field: "git_repo", text: r.GitRepo},
			{kind: "session", field: "git_branch", text: r.GitBranch},
			{kind: "session", field: "workspace", text: r.Workspace},
			{kind: "hostname", field: "hostname", text: r.Hostname},
			{kind: "harness", field: "harness", text: r.Harness},
			{kind: "model", field: "model", text: r.Model},
			{kind: "author", field: "owner_email", text: r.OwnerEmail},
			{kind: "frame", field: "app", text: r.Source},
		}
		for _, c := range cands {
			if c.text == "" {
				continue
			}
			if defaultScope != "" && !hitMatchesDefaultScope(c.kind, c.field, defaultScope) {
				// Still allow if an explicit field-qualified positive term targets this candidate.
				if !hasExplicitFieldTerm(posTerms, c.kind, c.field) {
					continue
				}
			}
			applicable := applicableTermsForHit(posTerms, c.kind, c.field, defaultScope)
			if len(applicable) == 0 {
				continue
			}
			if textMatchesAllSpecs(c.text, applicable) {
				offer(r.ID, SearchHit{Kind: c.kind, Field: c.field, Text: c.text}, true)
			} else if textMatchesAnySpec(c.text, applicable) {
				offer(r.ID, SearchHit{Kind: c.kind, Field: c.field, Text: c.text}, false)
			}
		}
	}

	// 2. Query trace_events, commands, and frame_meta for matching rows.
	err := d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		if len(traceTerms) > 0 {
			clause, cargs := d.buildTraceHitsClause(traceTerms, defaultScope)
			if clause != "" {
				args := append([]any{p.OrgID}, ids...)
				args = append(args, cargs...)
				args = append(args, maxHitsPerSource)
				rows, err := qx.QueryContext(ctx, d.rebind(`
					SELECT te.run_id, te.kind, te.text, te.tool_name, te.args, te.result, te.hostname, te.harness, te.model
					FROM trace_events te
					WHERE te.org_id = ? AND te.run_id IN `+in+` AND `+clause+`
					ORDER BY te.run_id, CASE te.kind WHEN 'user_prompt' THEN 0 WHEN 'assistant_response' THEN 1 ELSE 2 END, te.ts_unix, te.id
					LIMIT ?`), args...)
				if err != nil {
					return err
				}
				if err := scanHits(rows, func(runID string, v []string) {
					kind := v[0]
					fields := []string{"text", "tool_name", "args", "result", "hostname", "harness", "model"}
					if field, text, allMatch, ok := pickHitFieldSpecs(kind, fields, v[1:], posTerms, defaultScope); ok {
						hKind := kind
						switch field {
						case "hostname":
							hKind = "hostname"
						case "harness":
							hKind = "harness"
						case "model":
							hKind = "model"
						}
						offer(runID, SearchHit{Kind: hKind, Field: field, Text: text}, allMatch)
					}
				}); err != nil {
					return err
				}
			}
		}

		if len(cmdTerms) > 0 {
			clause, cargs := d.buildCommandHitsClause(cmdTerms)
			if clause != "" {
				args := append([]any{p.OrgID}, ids...)
				args = append(args, cargs...)
				args = append(args, maxHitsPerSource)
				rows, err := qx.QueryContext(ctx, d.rebind(`
					SELECT c.run_id, c.command, c.note, c.cwd, c.shell, c.hostname
					FROM commands c
					WHERE c.org_id = ? AND c.run_id IN `+in+` AND `+clause+`
					ORDER BY c.run_id, c.seq
					LIMIT ?`), args...)
				if err != nil {
					return err
				}
				if err := scanHits(rows, func(runID string, v []string) {
					fields := []string{"command", "note", "cwd", "shell", "hostname"}
					if field, text, allMatch, ok := pickHitFieldSpecs("command", fields, v, posTerms, defaultScope); ok {
						kind := "command"
						if field == "note" {
							kind = "note"
						} else if field == "hostname" {
							kind = "hostname"
						}
						offer(runID, SearchHit{Kind: kind, Field: field, Text: text}, allMatch)
					}
				}); err != nil {
					return err
				}
			}
		}

		if len(frameTerms) > 0 {
			clause, cargs := d.buildFrameHitsClause(frameTerms)
			if clause != "" {
				args := append([]any{p.OrgID}, ids...)
				args = append(args, cargs...)
				args = append(args, maxHitsPerSource)
				rows, err := qx.QueryContext(ctx, d.rebind(`
					SELECT fm.run_id, fm.description, fm.window_title, fm.url, fm.app, fm.title, fm.hostname
					FROM frame_meta fm
					WHERE fm.org_id = ? AND fm.run_id IN `+in+` AND `+clause+`
					ORDER BY fm.run_id, fm.seq
					LIMIT ?`), args...)
				if err != nil {
					return err
				}
				if err := scanHits(rows, func(runID string, v []string) {
					fields := []string{"description", "window_title", "url", "app", "title", "hostname"}
					if field, text, allMatch, ok := pickHitFieldSpecs("frame", fields, v, posTerms, defaultScope); ok {
						kind := "frame"
						if field == "description" {
							kind = "note"
						} else if field == "hostname" {
							kind = "hostname"
						}
						offer(runID, SearchHit{Kind: kind, Field: field, Text: text}, allMatch)
					}
				}); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return best, nil
}

func (d *DB) buildTraceHitsClause(terms []SearchTermSpec, defaultScope string) (string, []any) {
	var parts []string
	var args []any
	for _, t := range terms {
		fld := t.Field
		if fld == "" {
			switch defaultScope {
			case "prompts":
				fld = "prompt"
			case "responses":
				fld = "response"
			case "thoughts":
				fld = "thought"
			case "tools":
				fld = "tools_any"
			}
		}
		switch fld {
		case "prompt":
			c, a := d.matchTerm(searchTraces, "te", []string{"text"}, t)
			parts = append(parts, `(te.kind = 'user_prompt' AND `+c+`)`)
			args = append(args, a...)
		case "response":
			c, a := d.matchTerm(searchTraces, "te", []string{"text"}, t)
			parts = append(parts, `(te.kind = 'assistant_response' AND `+c+`)`)
			args = append(args, a...)
		case "thought":
			c, a := d.matchTerm(searchTraces, "te", []string{"text"}, t)
			parts = append(parts, `(te.kind = 'thought' AND `+c+`)`)
			args = append(args, a...)
		case "tool":
			c, a := d.matchTerm(searchTraces, "te", []string{"tool_name"}, t)
			parts = append(parts, c)
			args = append(args, a...)
		case "args":
			c, a := d.matchTerm(searchTraces, "te", []string{"args"}, t)
			parts = append(parts, c)
			args = append(args, a...)
		case "result":
			c, a := d.matchTerm(searchTraces, "te", []string{"result"}, t)
			parts = append(parts, c)
			args = append(args, a...)
		case "tools_any":
			c, a := d.matchTerm(searchTraces, "te", []string{"tool_name", "args", "result"}, t)
			parts = append(parts, c)
			args = append(args, a...)
		case "host":
			c, a := d.matchTerm(searchTraces, "te", []string{"hostname"}, t)
			parts = append(parts, c)
			args = append(args, a...)
		case "harness":
			c, a := d.matchPlainColumn("te.harness", t, t.Exact)
			parts = append(parts, c)
			args = append(args, a...)
		case "model":
			c, a := d.matchPlainColumn("te.model", t, t.Exact)
			parts = append(parts, c)
			args = append(args, a...)
		default:
			c, a := d.matchTerm(searchTraces, "te", nil, t)
			parts = append(parts, c)
			args = append(args, a...)
		}
	}
	if len(parts) == 0 {
		return "", nil
	}
	return `(` + strings.Join(parts, ` OR `) + `)`, args
}

func (d *DB) buildCommandHitsClause(terms []SearchTermSpec) (string, []any) {
	var parts []string
	var args []any
	for _, t := range terms {
		var cols []string
		switch t.Field {
		case "cwd":
			cols = []string{"cwd"}
		case "note":
			cols = []string{"note"}
		case "host":
			cols = []string{"hostname"}
		}
		c, a := d.matchTerm(searchCommands, "c", cols, t)
		parts = append(parts, c)
		args = append(args, a...)
	}
	if len(parts) == 0 {
		return "", nil
	}
	return `(` + strings.Join(parts, ` OR `) + `)`, args
}

func (d *DB) buildFrameHitsClause(terms []SearchTermSpec) (string, []any) {
	var parts []string
	var args []any
	for _, t := range terms {
		var cols []string
		switch t.Field {
		case "url":
			cols = []string{"url"}
		case "window":
			cols = []string{"window_title"}
		case "app":
			cols = []string{"app"}
		case "note":
			cols = []string{"description"}
		case "title":
			cols = []string{"title"}
		case "host":
			cols = []string{"hostname"}
		}
		c, a := d.matchTerm(searchFrames, "fm", cols, t)
		parts = append(parts, c)
		args = append(args, a...)
	}
	if len(parts) == 0 {
		return "", nil
	}
	return `(` + strings.Join(parts, ` OR `) + `)`, args
}

func hitMatchesDefaultScope(kind, field, defaultScope string) bool {
	switch defaultScope {
	case "":
		return true
	case "prompts":
		return kind == "prompt" || kind == "user_prompt"
	case "responses":
		return kind == "assistant_response"
	case "thoughts":
		return kind == "thought"
	case "tools":
		return kind == "tool_call" || kind == "tool_result" || field == "tool_name" || field == "args" || field == "result"
	case "commands":
		return kind == "command" || field == "command" || field == "cwd" || field == "shell"
	case "frames":
		return kind == "frame" || field == "url" || field == "window_title" || field == "app" || field == "description" || field == "title"
	default:
		return true
	}
}

func hasExplicitFieldTerm(terms []SearchTermSpec, kind, field string) bool {
	for _, t := range terms {
		if t.Field != "" && HitMatchesQueryField(kind, field, t.Field) {
			return true
		}
	}
	return false
}

func applicableTermsForHit(terms []SearchTermSpec, kind, field, defaultScope string) []SearchTermSpec {
	var out []SearchTermSpec
	for _, t := range terms {
		if t.Field == "" {
			if hitMatchesDefaultScope(kind, field, defaultScope) {
				out = append(out, t)
			}
			continue
		}
		if HitMatchesQueryField(kind, field, t.Field) {
			out = append(out, t)
		}
	}
	return out
}

func pickHitFieldSpecs(rowKind string, fields, vals []string, terms []SearchTermSpec, defaultScope string) (string, string, bool, bool) {
	// First pass: prefer a column that matches ALL applicable terms.
	for i, field := range fields {
		if vals[i] == "" {
			continue
		}
		effKind := effectiveFieldKind(rowKind, field)
		applicable := applicableTermsForHit(terms, effKind, field, defaultScope)
		if len(applicable) == 0 {
			continue
		}
		if textMatchesAllSpecs(vals[i], applicable) {
			return field, vals[i], true, true
		}
	}
	// Second pass: accept any column matching at least one applicable term.
	for i, field := range fields {
		if vals[i] == "" {
			continue
		}
		effKind := effectiveFieldKind(rowKind, field)
		applicable := applicableTermsForHit(terms, effKind, field, defaultScope)
		if len(applicable) == 0 {
			continue
		}
		if textMatchesAnySpec(vals[i], applicable) {
			return field, vals[i], false, true
		}
	}
	return "", "", false, false
}

func effectiveFieldKind(rowKind, field string) string {
	switch field {
	case "hostname":
		return "hostname"
	case "harness":
		return "harness"
	case "model":
		return "model"
	case "description":
		return "note"
	case "note":
		if rowKind == "command" {
			return "note"
		}
	}
	return rowKind
}

func textMatchesAllSpecs(s string, specs []SearchTermSpec) bool {
	if s == "" || len(specs) == 0 {
		return false
	}
	for _, spec := range specs {
		if !TextMatchesTerm(s, spec) {
			return false
		}
	}
	return true
}

func textMatchesAnySpec(s string, specs []SearchTermSpec) bool {
	if s == "" || len(specs) == 0 {
		return false
	}
	for _, spec := range specs {
		if TextMatchesTerm(s, spec) {
			return true
		}
	}
	return false
}

func scanHits(rows *sql.Rows, fn func(runID string, vals []string)) error {
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return err
	}
	for rows.Next() {
		vals := make([]sql.NullString, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return err
		}
		out := make([]string, len(cols)-1)
		for i := range out {
			out[i] = vals[i+1].String
		}
		fn(vals[0].String, out)
	}
	return rows.Err()
}

// wordParts lowercases a term and splits it on the punctuation the text
// parsers split on, so "login-page" also finds "login".
func wordParts(term string) []string {
	parts := strings.FieldsFunc(strings.ToLower(term), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	if len(parts) == 0 {
		return []string{strings.ToLower(term)}
	}
	return parts
}

// StepAuthors lists the owners of steps the caller can find, for the author
// filter. team narrows it to steps shared with the team.
func (d *DB) StepAuthors(ctx context.Context, p Principal, team bool) ([]string, error) {
	clause, cargs := visibleSteps(p, StepFilter{Team: team})
	args := append([]any{p.OrgID}, cargs...)
	var out []string
	err := d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT DISTINCT lower(runs.owner_email) FROM runs
			WHERE runs.org_id = ? AND runs.owner_email <> '' AND `+clause+`
			LIMIT 200`), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var email string
			if err := rows.Scan(&email); err != nil {
				return err
			}
			out = append(out, email)
		}
		return rows.Err()
	})
	sort.Strings(out)
	return out, err
}

// StepFilterOptions returns distinct authors, harnesses, and models across steps
// visible to p inside one RLS transaction directly from pre-aggregated runs rows
// (with zero trace_events joins once summary_synced = 1).
func (d *DB) StepFilterOptions(ctx context.Context, p Principal) (authors, harnesses, models []string, err error) {
	authors, harnesses, models, _, err = d.StepFilterOptionsWithHosts(ctx, p)
	return authors, harnesses, models, err
}

// StepFilterOptionsWithHosts returns distinct authors, harnesses, models, and
// hostnames across steps visible to p inside one RLS transaction.
func (d *DB) StepFilterOptionsWithHosts(ctx context.Context, p Principal) (authors, harnesses, models, hostnames []string, err error) {
	clause, cargs := visibleSteps(p, StepFilter{})
	args := append([]any{p.OrgID}, cargs...)
	var rawHarnesses, rawModels, rawHosts []string
	err = d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		// Lazily sync any unsynced runs first so runs holds complete harness/model metadata.
		uRows, uerr := qx.QueryContext(ctx, d.rebind(`SELECT id FROM runs WHERE org_id = ? AND summary_synced = 0 LIMIT 200`), p.OrgID)
		if uerr == nil {
			var unsynced []string
			for uRows.Next() {
				var id string
				if uRows.Scan(&id) == nil {
					unsynced = append(unsynced, id)
				}
			}
			uRows.Close()
			if len(unsynced) > 0 {
				_ = d.recomputeRunSummariesTx(ctx, qx, p.OrgID, unsynced)
			}
		}

		aRows, qerr := qx.QueryContext(ctx, d.rebind(`
			SELECT DISTINCT lower(runs.owner_email) FROM runs
			WHERE runs.org_id = ? AND runs.owner_email <> '' AND `+clause+`
			LIMIT 200`), args...)
		if qerr != nil {
			return qerr
		}
		for aRows.Next() {
			var email string
			if qerr := aRows.Scan(&email); qerr != nil {
				aRows.Close()
				return qerr
			}
			authors = append(authors, email)
		}
		if qerr := aRows.Err(); qerr != nil {
			aRows.Close()
			return qerr
		}
		aRows.Close()

		hRows, qerr := qx.QueryContext(ctx, d.rebind(`
			SELECT DISTINCT trim(runs.primary_harness) FROM runs
			WHERE runs.org_id = ? AND runs.primary_harness <> '' AND `+clause+`
			LIMIT 200`), args...)
		if qerr != nil {
			return qerr
		}
		for hRows.Next() {
			var h string
			if qerr := hRows.Scan(&h); qerr != nil {
				hRows.Close()
				return qerr
			}
			rawHarnesses = append(rawHarnesses, h)
		}
		if qerr := hRows.Err(); qerr != nil {
			hRows.Close()
			return qerr
		}
		aHostRows, qerr := qx.QueryContext(ctx, d.rebind(`
			SELECT DISTINCT trim(runs.hostname) FROM runs
			WHERE runs.org_id = ? AND runs.hostname <> '' AND `+clause+`
			LIMIT 200`), args...)
		if qerr != nil {
			hRows.Close()
			return qerr
		}
		hRows.Close()
		for aHostRows.Next() {
			var hn string
			if qerr := aHostRows.Scan(&hn); qerr != nil {
				aHostRows.Close()
				return qerr
			}
			rawHosts = append(rawHosts, hn)
		}
		if qerr := aHostRows.Err(); qerr != nil {
			aHostRows.Close()
			return qerr
		}
		aHostRows.Close()

		mRows, qerr := qx.QueryContext(ctx, d.rebind(`
			SELECT DISTINCT trim(runs.primary_model) FROM runs
			WHERE runs.org_id = ? AND runs.primary_model <> '' AND `+clause+`
			LIMIT 200`), args...)
		if qerr != nil {
			return qerr
		}
		for mRows.Next() {
			var m string
			if qerr := mRows.Scan(&m); qerr != nil {
				mRows.Close()
				return qerr
			}
			rawModels = append(rawModels, m)
		}
		if qerr := mRows.Err(); qerr != nil {
			mRows.Close()
			return qerr
		}
		mRows.Close()

		// Also include any secondary models/harnesses recorded inside multi-model runs.
		multiRows, qerr := qx.QueryContext(ctx, d.rebind(`
			SELECT runs.usage_summary FROM runs
			WHERE runs.org_id = ? AND runs.usage_summary <> '' AND runs.usage_summary <> '{}' AND `+clause+`
			ORDER BY runs.created_unix DESC LIMIT 500`), args...)
		if qerr == nil {
			for multiRows.Next() {
				var uj string
				if multiRows.Scan(&uj) == nil && (strings.Contains(uj, `"models"`) || strings.Contains(uj, `"harnesses"`)) {
					var us RunUsageSummary
					if json.Unmarshal([]byte(uj), &us) == nil {
						for m := range us.Models {
							rawModels = append(rawModels, m)
						}
						for h := range us.Harnesses {
							rawHarnesses = append(rawHarnesses, h)
						}
					}
				}
			}
			multiRows.Close()
		}
		return nil
	})
	sort.Strings(authors)
	harnesses = dedupCaseFoldSorted(rawHarnesses)
	models = dedupCaseFoldSorted(rawModels)
	hostnames = dedupCaseFoldSorted(rawHosts)
	return authors, harnesses, models, hostnames, err
}

func dedupCaseFoldSorted(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	sorted := make([]string, len(items))
	copy(sorted, items)
	sort.Strings(sorted)
	seen := make(map[string]bool, len(sorted))
	out := make([]string, 0, len(sorted))
	for _, s := range sorted {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		k := strings.ToLower(s)
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, s)
	}
	sort.SliceStable(out, func(i, j int) bool {
		li, lj := strings.ToLower(out[i]), strings.ToLower(out[j])
		if li != lj {
			return li < lj
		}
		return out[i] < out[j]
	})
	return out
}

// ensureSQLiteSearch creates the FTS5 tables and the triggers that keep them
// in step with their content tables. A table created here is rebuilt once
// from existing rows.
func (d *DB) ensureSQLiteSearch(ctx context.Context) error {
	for _, s := range searchSources {
		var n int
		if err := d.sql.QueryRowContext(ctx, `SELECT COUNT(1) FROM sqlite_master WHERE type = 'table' AND name = ?`, s.fts).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			stale := false
			var ftsColCount int
			if err := d.sql.QueryRowContext(ctx, `SELECT COUNT(1) FROM pragma_table_info('`+s.fts+`')`).Scan(&ftsColCount); err == nil && ftsColCount != len(s.cols) {
				stale = true
			}
			for _, col := range s.cols {
				if stale {
					break
				}
				ok, err := sqliteColumn(ctx, d.sql, s.fts, col)
				if err != nil {
					return err
				}
				if !ok {
					stale = true
					break
				}
			}
			if stale {
				for _, drop := range []string{
					`DROP TRIGGER IF EXISTS ` + s.fts + `_ai`,
					`DROP TRIGGER IF EXISTS ` + s.fts + `_ad`,
					`DROP TRIGGER IF EXISTS ` + s.fts + `_au`,
					`DROP TABLE IF EXISTS ` + s.fts,
				} {
					if _, err := d.sql.ExecContext(ctx, drop); err != nil {
						return err
					}
				}
				n = 0
			}
		}
		cols := strings.Join(s.cols, ", ")
		newCols := prefixed("new.", s.cols)
		oldCols := prefixed("old.", s.cols)
		stmts := []string{
			`CREATE VIRTUAL TABLE IF NOT EXISTS ` + s.fts + ` USING fts5(` + cols + `, content='` + s.table + `', content_rowid='rowid', tokenize='unicode61 remove_diacritics 2')`,
			`CREATE TRIGGER IF NOT EXISTS ` + s.fts + `_ai AFTER INSERT ON ` + s.table + ` BEGIN
				INSERT INTO ` + s.fts + `(rowid, ` + cols + `) VALUES (new.rowid, ` + newCols + `);
			END`,
			`CREATE TRIGGER IF NOT EXISTS ` + s.fts + `_ad AFTER DELETE ON ` + s.table + ` BEGIN
				INSERT INTO ` + s.fts + `(` + s.fts + `, rowid, ` + cols + `) VALUES ('delete', old.rowid, ` + oldCols + `);
			END`,
			`CREATE TRIGGER IF NOT EXISTS ` + s.fts + `_au AFTER UPDATE OF ` + cols + ` ON ` + s.table + ` BEGIN
				INSERT INTO ` + s.fts + `(` + s.fts + `, rowid, ` + cols + `) VALUES ('delete', old.rowid, ` + oldCols + `);
				INSERT INTO ` + s.fts + `(rowid, ` + cols + `) VALUES (new.rowid, ` + newCols + `);
			END`,
		}
		if n == 0 {
			stmts = append(stmts, `INSERT INTO `+s.fts+`(`+s.fts+`) VALUES ('rebuild')`)
		}
		for _, stmt := range stmts {
			if _, err := d.sql.ExecContext(ctx, stmt); err != nil {
				return err
			}
		}
	}
	return nil
}

func prefixed(p string, cols []string) string {
	out := make([]string, len(cols))
	for i, c := range cols {
		out[i] = p + c
	}
	return strings.Join(out, ", ")
}
