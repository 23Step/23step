package tenant

import (
	"context"
	"database/sql"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
)

const currentSummaryGen = 1

// RawToolUsageAccum preserves per-tool call/result split counts in usage_summary
// so incremental trace appends compute max(calls, results) without rescanning trace_events.
type RawToolUsageAccum struct {
	CallCount   int   `json:"c,omitempty"`
	ResultCount int   `json:"r,omitempty"`
	CallDurMS   int64 `json:"cd,omitempty"`
	ResultDurMS int64 `json:"rd,omitempty"`
	ErrCount    int   `json:"e,omitempty"`
}

// RunUsageSummary is serialized into runs.usage_summary so /app/dashboard and
// StepFilterOptions can aggregate models, harnesses, tools, apps, and terminal
// status events directly from the runs table without scanning trace_events,
// commands, or frame_meta.
type RunUsageSummary struct {
	SummaryGen           int                          `json:"summary_gen,omitempty"`
	PromptCount          int                          `json:"prompts,omitempty"`
	ThoughtCount         int                          `json:"thoughts,omitempty"`
	ToolCallCount        int                          `json:"tool_calls,omitempty"`
	ResponseCount        int                          `json:"responses,omitempty"`
	SubagentEventCount   int                          `json:"subagent_events,omitempty"`
	SubagentBranchCount  int                          `json:"subagent_branches,omitempty"`
	StatusEvents         []contract.TraceEvent        `json:"status_events,omitempty"`
	Models               map[string]UsageModelAccum   `json:"models,omitempty"`
	Harnesses            map[string]int64             `json:"harnesses,omitempty"`
	Tools                map[string]UsageToolAccum    `json:"tools,omitempty"`
	Apps                 map[string]int               `json:"apps,omitempty"`
	RawToolCalls         int                          `json:"raw_tool_calls,omitempty"`
	RawToolResults       int                          `json:"raw_tool_results,omitempty"`
	RawTools             map[string]RawToolUsageAccum `json:"raw_tools,omitempty"`
	FrameBranches        []string                     `json:"frame_branches,omitempty"`
	CmdBranches          []string                     `json:"cmd_branches,omitempty"`
	SessionStatuses      []contract.TraceEvent        `json:"session_statuses,omitempty"`
	LastSessionStatusIdx int                          `json:"last_session_status_idx,omitempty"`
	LastNonEmpty         *contract.TraceEvent         `json:"last_non_empty,omitempty"`
	LastNonEmptyIdx      int                          `json:"last_non_empty_idx,omitempty"`
	LatestCmdNS          int64                        `json:"latest_cmd_ns,omitempty"`
	MaxTraceTsUnix       int64                        `json:"max_trace_ts,omitempty"`
	MaxTraceID           string                       `json:"max_trace_id,omitempty"`
	IdHarnessTokens      map[string]int64             `json:"id_harness_tok,omitempty"`
	IdModelTokens        map[string]int64             `json:"id_model_tok,omitempty"`
	TopHarnessTok        int64                        `json:"top_harness_tok,omitempty"`
	TopModelTok          int64                        `json:"top_model_tok,omitempty"`
	CommitReady          bool                         `json:"commit_ready,omitempty"`
	CommitBranch         string                       `json:"commit_branch,omitempty"`
}

// CommitReadyState extracts the persisted agent-reported commit-ready flag and
// effective branch name from RunMeta without extra DB queries.
func (r RunMeta) CommitReadyState() (bool, string) {
	ready := false
	branch := ""
	if strings.Contains(r.UsageSummaryJSON, `"commit_ready":true`) {
		var us RunUsageSummary
		if json.Unmarshal([]byte(r.UsageSummaryJSON), &us) == nil && us.CommitReady {
			ready = true
			branch = contract.CleanCommitBranch(us.CommitBranch)
		}
	}
	if !ready && strings.TrimSpace(r.Description) != "" {
		if sig, ok := contract.ParseCommitReadyText(r.Description); ok && sig.Ready {
			ready = true
			branch = sig.Branch
		}
	}
	if !ready {
		return false, ""
	}
	if branch == "" {
		branch = contract.CleanCommitBranch(r.GitBranch)
	}
	return true, branch
}

// LatestForegroundRunIDs returns, for each non-empty session ID in sessionIDs,
// the ID of the newest non-background run in that session within orgID.
func (d *DB) LatestForegroundRunIDs(ctx context.Context, orgID string, sessionIDs []string) map[string]string {
	out := make(map[string]string)
	if d == nil || orgID == "" || len(sessionIDs) == 0 {
		return out
	}
	seen := make(map[string]struct{}, len(sessionIDs))
	uniq := make([]string, 0, len(sessionIDs))
	for _, raw := range sessionIDs {
		sid := strings.TrimSpace(raw)
		if sid == "" || strings.HasPrefix(sid, "run:") {
			continue
		}
		if _, dup := seen[sid]; dup {
			continue
		}
		seen[sid] = struct{}{}
		uniq = append(uniq, sid)
	}
	if len(uniq) == 0 {
		return out
	}
	inClause, inArgs := buildInClause(orgID, uniq)
	_ = d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT session_id, id
			FROM runs
			WHERE org_id = ? AND is_background = 0 AND session_id IN (`+inClause+`)
			ORDER BY created_unix DESC, id DESC`), inArgs...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var sid, rid string
			if rows.Scan(&sid, &rid) == nil && sid != "" && rid != "" {
				if _, exists := out[sid]; !exists {
					out[sid] = rid
				}
			}
		}
		return rows.Err()
	})
	return out
}

// RunManifestMeta stores finalized manifest outcome, timing, and chosen preview
// frame metadata on runs so cold list/session/dashboard loads do zero GCS reads.
type RunManifestMeta struct {
	FinalizedAt     string
	Outcome         string
	OutcomeDetail   string
	Killed          bool
	Hostname        string
	FrameCount      int
	MinFrameTS      string
	MaxFrameTS      string
	PreviewSeq      int
	PreviewBranch   string
	PreviewTrigger  string
	PreviewApp      string
	PreviewWindow   string
	PreviewHasThumb bool
	PreviewReady    bool
}

// RunPreviewSample holds only the short text samples needed to render a run's
// preview card on /app/runs or /app/sessions/{id}.
type RunPreviewSample struct {
	FirstCommand        string
	PromptSampleRaw     string
	ThoughtSampleRaw    string
	ToolName            string
	ToolResultSampleRaw string
	ToolStatus          string
	ResponseSampleRaw   string
	FallbackKind        string
	FallbackTextRaw     string
}

func (d *DB) nonEmptyColExpr(col string) string {
	if d.postgres {
		return `(CASE WHEN OCTET_LENGTH(` + col + `) > 64 THEN true ELSE BTRIM(` + col + `) <> '' END)`
	}
	return `(CASE WHEN LENGTH(` + col + `) > 64 THEN 1 ELSE TRIM(` + col + `) <> '' END) <> 0`
}

const waitingStatusSQLSet = `'waiting_for_user', 'awaiting_approval', 'awaiting_input', 'confirming', 'pending_confirmation', 'tool_permission', 'permission_required', 'permission_prompt', 'elicitation_dialog'`

func (d *DB) nonEmptySessionFlagExpr() string {
	cond := d.nonEmptyColExpr("te.text") + ` OR ` +
		d.nonEmptyColExpr("te.args") + ` OR ` +
		d.nonEmptyColExpr("te.result") + ` OR ` +
		d.nonEmptyColExpr("te.tool_name") + ` OR ` +
		`LOWER(TRIM(te.status)) IN (` + waitingStatusSQLSet + `)`
	return `CASE WHEN (` + cond + `) THEN 1 ELSE 0 END`
}

type recomputeAccum struct {
	createdUnix int64
	hostname    string

	frameCnt      int
	screenshotCnt int
	firstWinTitle string
	firstApp      string
	latestDesc    string

	cmdCnt       int
	failedCmdCnt int
	latestCmdNS  int64

	evCnt            int
	subEvCnt         int
	emptyHeartCnt    int
	toolErrCnt       int
	otherErrCnt      int
	inTok            int64
	outTok           int64
	cacheTok         int64
	totTok           int64
	resolvedTotTok   int64
	id               traceIdentityAccum

	minSpan time.Time
	maxSpan time.Time
	hasSpan bool

	lastActUnix int64

	usage           RunUsageSummary
	branches        map[string]struct{}
	frameBranches   map[string]struct{}
	cmdBranches     map[string]struct{}
	rawTools        map[string]rawToolAccum
	toolCallCnt     int
	toolResultCnt   int
	maxTraceTsUnix  int64
	maxTraceID      string
	sessionStatuses []indexedStatusEv
	lastNonEmpty    indexedStatusEv
	hasLastNonEmpty bool
}

func (a *recomputeAccum) observeSpan(ts string, durMS int64) {
	sp, ok := contract.EntrySpanFromTS(ts, durMS)
	if !ok || sp.Start.IsZero() {
		return
	}
	end := sp.End
	if end.Before(sp.Start) {
		end = sp.Start
	}
	if !a.hasSpan || sp.Start.Before(a.minSpan) {
		a.minSpan = sp.Start
	}
	if !a.hasSpan || end.After(a.maxSpan) {
		a.maxSpan = end
	}
	a.hasSpan = true
	if u := end.UnixNano(); u > a.lastActUnix {
		a.lastActUnix = u
	}
	if u := sp.Start.UnixNano(); u > a.lastActUnix {
		a.lastActUnix = u
	}
}

func (d *DB) recomputeRunSummaryTx(ctx context.Context, qx sqlExec, orgID, runID string) error {
	if orgID == "" || runID == "" {
		return nil
	}
	return d.recomputeRunSummariesTx(ctx, qx, orgID, []string{runID})
}

func (d *DB) recomputeRunSummariesTx(ctx context.Context, qx sqlExec, orgID string, runIDs []string) error {
	return d.recomputeRunSummariesWithOptionsTx(ctx, qx, orgID, runIDs, true)
}

func (d *DB) recomputeRunSummariesWithOptionsTx(ctx context.Context, qx sqlExec, orgID string, runIDs []string, recordHostHarness bool) error {
	if orgID == "" || len(runIDs) == 0 {
		return nil
	}
	accByID := make(map[string]*recomputeAccum, len(runIDs))
	ids := make([]string, 0, len(runIDs))
	for _, rawID := range runIDs {
		id := strings.TrimSpace(rawID)
		if id == "" || accByID[id] != nil {
			continue
		}
		accByID[id] = &recomputeAccum{}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil
	}

	const batchSize = 200
	for start := 0; start < len(ids); start += batchSize {
		end := start + batchSize
		if end > len(ids) {
			end = len(ids)
		}
		chunk := ids[start:end]
		if err := d.recomputeRunSummaryChunkTx(ctx, qx, orgID, chunk, recordHostHarness); err != nil {
			return err
		}
	}
	return nil
}

func (d *DB) recomputeRunSummaryChunkTx(ctx context.Context, qx sqlExec, orgID string, ids []string, recordHostHarness bool) error {
	inClause, inArgs := buildInClause(orgID, ids)
	accByID := make(map[string]*recomputeAccum, len(ids))

	rRows, err := qx.QueryContext(ctx, d.rebind(`
		SELECT id, created_at, created_unix, hostname
		FROM runs
		WHERE org_id = ? AND id IN (`+inClause+`)`), inArgs...)
	if err != nil {
		return err
	}
	presentIDs := make([]string, 0, len(ids))
	for rRows.Next() {
		var id, createdAt, host string
		var cUnix int64
		if err := rRows.Scan(&id, &createdAt, &cUnix, &host); err != nil {
			rRows.Close()
			return err
		}
		if cUnix <= 0 {
			cUnix = createdUnix(createdAt)
		}
		acc := &recomputeAccum{
			createdUnix: cUnix,
			hostname:    host,
			lastActUnix: cUnix,
		}
		accByID[id] = acc
		presentIDs = append(presentIDs, id)
	}
	if err := rRows.Err(); err != nil {
		rRows.Close()
		return err
	}
	rRows.Close()
	if len(presentIDs) == 0 {
		return nil
	}

	inClause, inArgs = buildInClause(orgID, presentIDs)

	// 1. Frame metadata scan.
	fRows, err := qx.QueryContext(ctx, d.rebind(`
		SELECT run_id, branch_id, seq, app, window_title, description, hostname
		FROM frame_meta
		WHERE org_id = ? AND run_id IN (`+inClause+`)
		ORDER BY run_id, seq ASC`), inArgs...)
	if err != nil {
		return err
	}
	for fRows.Next() {
		var runID, branchID, app, winTitle, desc, fmHost string
		var seq int
		if err := fRows.Scan(&runID, &branchID, &seq, &app, &winTitle, &desc, &fmHost); err != nil {
			fRows.Close()
			return err
		}
		ac := accByID[runID]
		if ac == nil {
			continue
		}
		if seq > 0 {
			ac.frameCnt++
			if !(branchID == "" && seq > contract.ArtifactSeqBase && app == "Artifact") {
				ac.screenshotCnt++
			}
		}
		if ac.firstWinTitle == "" && winTitle != "" {
			ac.firstWinTitle = winTitle
		}
		if ac.firstApp == "" && app != "" {
			ac.firstApp = app
		}
		if ac.hostname == "" && fmHost != "" {
			ac.hostname = fmHost
		}
		if desc != "" {
			ac.latestDesc = desc
		}
		if cleanApp := strings.TrimSpace(app); cleanApp != "" {
			if ac.usage.Apps == nil {
				ac.usage.Apps = make(map[string]int)
			}
			ac.usage.Apps[cleanApp]++
		}
		normBranch := contract.NormalizeBranch(branchID)
		if normBranch != "" && normBranch != "main" {
			if ac.branches == nil {
				ac.branches = make(map[string]struct{})
			}
			ac.branches[normBranch] = struct{}{}
			if ac.frameBranches == nil {
				ac.frameBranches = make(map[string]struct{})
			}
			ac.frameBranches[normBranch] = struct{}{}
		}
	}
	if err := fRows.Err(); err != nil {
		fRows.Close()
		return err
	}
	fRows.Close()

	// 2. Commands metadata scan (no command text detoast needed).
	cRows, err := qx.QueryContext(ctx, d.rebind(`
		SELECT run_id, started_at, received_at, duration_ms, exit_code, branch_id, hostname
		FROM commands
		WHERE org_id = ? AND run_id IN (`+inClause+`)
		ORDER BY run_id, started_at, seq`), inArgs...)
	if err != nil {
		return err
	}
	for cRows.Next() {
		var runID, startedAt, receivedAt, branchID, cmdHost string
		var dur, exitCode sql.NullInt64
		if err := cRows.Scan(&runID, &startedAt, &receivedAt, &dur, &exitCode, &branchID, &cmdHost); err != nil {
			cRows.Close()
			return err
		}
		ac := accByID[runID]
		if ac == nil {
			continue
		}
		ac.cmdCnt++
		if exitCode.Valid && exitCode.Int64 != 0 {
			ac.failedCmdCnt++
		}
		if ac.hostname == "" && cmdHost != "" {
			ac.hostname = cmdHost
		}
		durMS := int64(0)
		if dur.Valid {
			durMS = dur.Int64
		}
		ac.observeSpan(startedAt, durMS)
		if cmdT, ok := contract.ParseStepTime(startedAt); ok {
			if u := cmdT.UnixNano(); u > ac.latestCmdNS {
				ac.latestCmdNS = u
			}
		}
		if recT, ok := contract.ParseStepTime(receivedAt); ok {
			if u := recT.UnixNano(); u > ac.lastActUnix {
				ac.lastActUnix = u
			}
		}
		normBranch := contract.NormalizeBranch(branchID)
		if normBranch != "" && normBranch != "main" {
			if ac.branches == nil {
				ac.branches = make(map[string]struct{})
			}
			ac.branches[normBranch] = struct{}{}
			if ac.cmdBranches == nil {
				ac.cmdBranches = make(map[string]struct{})
			}
			ac.cmdBranches[normBranch] = struct{}{}
		}
	}
	if err := cRows.Err(); err != nil {
		cRows.Close()
		return err
	}
	fRows.Close()

	// 3. Trace events scan without decompressing TOASTed text/args/result on normal events.
	statusNeedsText := `te.kind = 'session' OR LOWER(TRIM(te.status)) NOT IN ('', 'ok', 'status_code_ok', 'status_code_unset')`
	askToolArgsExpr := `CASE WHEN (te.kind = 'tool_call' AND (LOWER(te.tool_name) LIKE '%question%' OR LOWER(te.tool_name) LIKE '%ask%' OR LOWER(te.tool_name) LIKE '%input%')) OR LOWER(TRIM(te.status)) IN (` + waitingStatusSQLSet + `) THEN SUBSTR(te.args, 1, 4096) ELSE '' END`
	commitTagExpr := `CASE WHEN te.kind IN ('thought', 'assistant_response', 'response') AND (LOWER(te.text) LIKE '%[commit%' OR LOWER(te.text) LIKE '%[ready%') THEN SUBSTR(te.text, 1, 8192) ELSE '' END`
	tRows, err := qx.QueryContext(ctx, d.rebind(`
		SELECT te.run_id, te.id, te.kind, te.ts, te.ts_unix, te.duration_ms,
		       te.tool_name, te.harness, te.model, te.hostname, te.status,
		       CASE WHEN `+statusNeedsText+` THEN SUBSTR(te.text, 1, 200) ELSE '' END,
		       `+askToolArgsExpr+`,
		       CASE WHEN `+statusNeedsText+` THEN SUBSTR(te.result, 1, 200) ELSE '' END,
		       `+commitTagExpr+`,
		       CASE WHEN te.kind = 'session' THEN (`+d.nonEmptySessionFlagExpr()+`) ELSE 1 END,
		       te.input_tokens, te.output_tokens, te.cache_read_tokens, te.total_tokens
		FROM trace_events te
		WHERE te.org_id = ? AND te.run_id IN (`+inClause+`)
		ORDER BY te.run_id, te.ts_unix, te.id`), inArgs...)
	if err != nil {
		return err
	}
	for tRows.Next() {
		var runID, evID, kind, ts, toolName, harness, model, teHost, status, statusText, askArgs, statusResult, commitText string
		var tsUnix, durMS int64
		var nonEmptySession int
		var inTok, outTok, cacheTok, totTok int64
		if err := tRows.Scan(
			&runID, &evID, &kind, &ts, &tsUnix, &durMS,
			&toolName, &harness, &model, &teHost, &status,
			&statusText, &askArgs, &statusResult, &commitText, &nonEmptySession,
			&inTok, &outTok, &cacheTok, &totTok,
		); err != nil {
			tRows.Close()
			return err
		}
		ac := accByID[runID]
		if ac == nil {
			continue
		}
		if commitText != "" {
			if sig, ok := contract.ParseCommitReadyText(commitText); ok {
				ac.usage.CommitReady = sig.Ready
				if sig.Ready {
					if sig.Branch != "" {
						ac.usage.CommitBranch = sig.Branch
					}
				} else {
					ac.usage.CommitBranch = ""
				}
			}
		}
		ac.maxTraceTsUnix = tsUnix
		ac.maxTraceID = evID
		if ac.hostname == "" && teHost != "" {
			ac.hostname = teHost
		}
		evIdx := ac.evCnt
		ac.evCnt++

		if contract.IsTraceErrorStatus(status) {
			if kind == "tool_call" || kind == "tool_result" {
				ac.toolErrCnt++
			} else {
				ac.otherErrCnt++
			}
		}

		resolvedTok := contract.ResolveTotalTokens(inTok, cacheTok, outTok, totTok)
		ac.inTok += inTok
		ac.outTok += outTok
		ac.cacheTok += cacheTok
		ac.totTok += totTok
		ac.resolvedTotTok += resolvedTok

		if kind == "session" && nonEmptySession == 0 && resolvedTok == 0 {
			ac.emptyHeartCnt++
		} else {
			ac.subEvCnt++
		}

		ac.observeSpan(ts, durMS)
		if tsUnix > 0 {
			endUnix := tsUnix
			if durMS > 0 {
				endUnix += durMS * 1_000_000
			}
			if endUnix > ac.lastActUnix {
				ac.lastActUnix = endUnix
			}
		}

		ac.id.observe(harness, model, summaryEntryTotalTokens(inTok, cacheTok, outTok, totTok))

		switch kind {
		case "user_prompt":
			ac.usage.PromptCount++
		case "thought":
			ac.usage.ThoughtCount++
		case "tool_call":
			ac.toolCallCnt++
		case "tool_result":
			ac.toolResultCnt++
		case "assistant_response":
			ac.usage.ResponseCount++
		case "subagent":
			ac.usage.SubagentEventCount++
		}

		cleanTool := strings.TrimSpace(toolName)
		if cleanTool != "" && (kind == "tool_call" || kind == "tool_result") {
			if ac.rawTools == nil {
				ac.rawTools = make(map[string]rawToolAccum)
			}
			rt := ac.rawTools[cleanTool]
			if kind == "tool_call" {
				rt.callCount++
				if durMS > 0 {
					rt.callDurMS += durMS
				}
			} else {
				rt.resultCount++
				if durMS > 0 {
					rt.resultDurMS += durMS
				}
			}
			if isToolFailureStatus(status) {
				rt.errCount++
			}
			ac.rawTools[cleanTool] = rt
		}

		if cleanModel := strings.TrimSpace(model); cleanModel != "" {
			if ac.usage.Models == nil {
				ac.usage.Models = make(map[string]UsageModelAccum)
			}
			mAcc := ac.usage.Models[cleanModel]
			if resolvedTok > 0 || kind == "assistant_response" {
				mAcc.Calls++
			}
			mAcc.InputTokens += inTok
			mAcc.OutputTokens += outTok
			mAcc.CacheReadTokens += cacheTok
			mAcc.TotalTokens += resolvedTok
			if durMS > 0 {
				mAcc.DurationMS += durMS
			}
			ac.usage.Models[cleanModel] = mAcc
		}

		if cleanHarness := strings.TrimSpace(harness); cleanHarness != "" {
			if ac.usage.Harnesses == nil {
				ac.usage.Harnesses = make(map[string]int64)
			}
			ac.usage.Harnesses[cleanHarness] += resolvedTok
		}

		trimmedStatus := strings.TrimSpace(status)
		trimmedText := strings.TrimSpace(statusText)
		if kind == "session" && !contract.IsWaitingForUserStatus(trimmedStatus) && (trimmedStatus != "" || trimmedText != "") {
			ac.sessionStatuses = append(ac.sessionStatuses, indexedStatusEv{
				idx: evIdx,
				ev:  contract.TraceEvent{Kind: kind, Status: status, Text: statusText, Result: statusResult},
			})
		}
		if !(kind == "session" && nonEmptySession == 0) {
			evArgs := ""
			if (kind == "tool_call" && contract.IsAskUserQuestionTool(toolName)) || contract.IsWaitingForUserStatus(status) {
				evArgs = askArgs
			}
			ac.lastNonEmpty = indexedStatusEv{
				idx: evIdx,
				ev:  contract.TraceEvent{Kind: kind, Ts: ts, ToolName: toolName, Status: status, Text: statusText, Args: evArgs, Result: statusResult},
			}
			ac.hasLastNonEmpty = true
		}
	}
	if err := tRows.Err(); err != nil {
		tRows.Close()
		return err
	}
	tRows.Close()

	for _, runID := range presentIDs {
		ac := accByID[runID]
		ac.usage.SummaryGen = currentSummaryGen
		ac.usage.RawToolCalls = ac.toolCallCnt
		ac.usage.RawToolResults = ac.toolResultCnt
		calls := ac.toolCallCnt
		if ac.toolResultCnt > calls {
			calls = ac.toolResultCnt
		}
		ac.usage.ToolCallCount = calls
		if len(ac.rawTools) > 0 {
			ac.usage.Tools = make(map[string]UsageToolAccum, len(ac.rawTools))
			ac.usage.RawTools = make(map[string]RawToolUsageAccum, len(ac.rawTools))
			for name, rt := range ac.rawTools {
				ac.usage.RawTools[name] = RawToolUsageAccum{
					CallCount:   rt.callCount,
					ResultCount: rt.resultCount,
					CallDurMS:   rt.callDurMS,
					ResultDurMS: rt.resultDurMS,
					ErrCount:    rt.errCount,
				}
				c := rt.callCount
				if rt.resultCount > c {
					c = rt.resultCount
				}
				dur := rt.callDurMS
				if rt.resultDurMS > dur {
					dur = rt.resultDurMS
				}
				errs := rt.errCount
				if errs > c && c > 0 {
					errs = c
				}
				ac.usage.Tools[name] = UsageToolAccum{
					Calls:      c,
					Errors:     errs,
					DurationMS: dur,
				}
			}
		}
		ac.usage.FrameBranches = sortedSetKeys(ac.frameBranches)
		ac.usage.CmdBranches = sortedSetKeys(ac.cmdBranches)
		ac.usage.SubagentBranchCount = len(ac.branches)
		if len(ac.sessionStatuses) > 0 {
			ac.usage.SessionStatuses = make([]contract.TraceEvent, len(ac.sessionStatuses))
			for i, item := range ac.sessionStatuses {
				ac.usage.SessionStatuses[i] = item.ev
			}
			ac.usage.LastSessionStatusIdx = ac.sessionStatuses[len(ac.sessionStatuses)-1].idx + 1
		}
		if ac.hasLastNonEmpty {
			cp := ac.lastNonEmpty.ev
			ac.usage.LastNonEmpty = &cp
			ac.usage.LastNonEmptyIdx = ac.lastNonEmpty.idx + 1
		}
		if len(ac.sessionStatuses) > 0 || ac.hasLastNonEmpty {
			evs := make([]contract.TraceEvent, 0, len(ac.sessionStatuses)+1)
			for _, item := range ac.sessionStatuses {
				evs = append(evs, item.ev)
			}
			if ac.hasLastNonEmpty && (len(ac.sessionStatuses) == 0 || ac.sessionStatuses[len(ac.sessionStatuses)-1].idx != ac.lastNonEmpty.idx) {
				evs = append(evs, ac.lastNonEmpty.ev)
			}
			ac.usage.StatusEvents = evs
		}
		ac.usage.LatestCmdNS = ac.latestCmdNS
		ac.usage.MaxTraceTsUnix = ac.maxTraceTsUnix
		ac.usage.MaxTraceID = ac.maxTraceID
		ac.usage.IdHarnessTokens = ac.id.harnessTokens
		ac.usage.IdModelTokens = ac.id.modelTokens
		ac.usage.TopHarnessTok = ac.id.topHarnessTok
		ac.usage.TopModelTok = ac.id.topModelTok

		usageBytes, _ := json.Marshal(ac.usage)
		var minSpanUnix, maxSpanUnix int64
		if ac.hasSpan {
			minSpanUnix = ac.minSpan.UnixNano()
			maxSpanUnix = ac.maxSpan.UnixNano()
		}
		if _, err := qx.ExecContext(ctx, d.rebind(`
			UPDATE runs SET
				summary_synced = 1,
				hostname = CASE WHEN hostname = '' THEN ? ELSE hostname END,
				frame_count = ?,
				screenshot_count = ?,
				command_count = ?,
				failed_command_count = ?,
				event_count = ?,
				substantive_event_count = ?,
				empty_heartbeat_count = ?,
				tool_error_count = ?,
				other_error_count = ?,
				input_tokens = ?,
				output_tokens = ?,
				cache_read_tokens = ?,
				total_tokens = ?,
				primary_harness = ?,
				primary_model = ?,
				first_window_title = ?,
				first_app = ?,
				latest_description = ?,
				min_span_unix = ?,
				max_span_unix = ?,
				last_activity_unix = CASE WHEN ? > last_activity_unix THEN ? ELSE last_activity_unix END,
				usage_summary = ?
			WHERE id = ? AND org_id = ?`),
			ac.hostname,
			ac.frameCnt, ac.screenshotCnt,
			ac.cmdCnt, ac.failedCmdCnt,
			ac.evCnt, ac.subEvCnt, ac.emptyHeartCnt,
			ac.toolErrCnt, ac.otherErrCnt,
			ac.inTok, ac.outTok, ac.cacheTok, ac.resolvedTotTok,
			ac.id.harness, ac.id.model,
			ac.firstWinTitle, ac.firstApp, ac.latestDesc,
			minSpanUnix, maxSpanUnix,
			ac.lastActUnix, ac.lastActUnix,
			string(usageBytes),
			runID, orgID,
		); err != nil {
			return err
		}
		if recordHostHarness && ac.id.harness != "" {
			d.syncRunHostHarnessTx(ctx, qx, orgID, runID, ac.id.harness, ac.id.model, ac.hostname)
		}
	}
	return nil
}

func sortedSetKeys(m map[string]struct{}) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		if k != "" {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

func countDistinctBranches(a, b []string) int {
	if len(a) == 0 && len(b) == 0 {
		return 0
	}
	seen := make(map[string]struct{}, len(a)+len(b))
	for _, k := range a {
		if k != "" {
			seen[k] = struct{}{}
		}
	}
	for _, k := range b {
		if k != "" {
			seen[k] = struct{}{}
		}
	}
	return len(seen)
}

func substrRunes(s string, maxRunes int) string {
	if len(s) <= maxRunes {
		return s
	}
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes])
}

func isStatusNeedsText(kind, status string) bool {
	if kind == "session" {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "", "ok", "status_code_ok", "status_code_unset":
		return false
	default:
		return true
	}
}

func isNonEmptyColVal(s string) bool {
	if len(s) > 64 {
		return true
	}
	return strings.TrimSpace(s) != ""
}

func isNonEmptySessionTrace(ev TraceEvent) bool {
	return isNonEmptyColVal(ev.Text) || isNonEmptyColVal(ev.Args) || isNonEmptyColVal(ev.Result) || isNonEmptyColVal(ev.ToolName) || contract.IsWaitingForUserStatus(ev.Status)
}

func mergeSpanBounds(curMin, curMax, curLastAct int64, ts string, durMS int64) (nextMin, nextMax, nextLastAct int64) {
	nextMin, nextMax, nextLastAct = curMin, curMax, curLastAct
	sp, ok := contract.EntrySpanFromTS(ts, durMS)
	if !ok || sp.Start.IsZero() {
		return nextMin, nextMax, nextLastAct
	}
	end := sp.End
	if end.Before(sp.Start) {
		end = sp.Start
	}
	sUnix := sp.Start.UnixNano()
	eUnix := end.UnixNano()
	if nextMin == 0 || sUnix < nextMin {
		nextMin = sUnix
	}
	if nextMax == 0 || eUnix > nextMax {
		nextMax = eUnix
	}
	if eUnix > nextLastAct {
		nextLastAct = eUnix
	}
	if sUnix > nextLastAct {
		nextLastAct = sUnix
	}
	return nextMin, nextMax, nextLastAct
}

func (d *DB) forUpdateClause() string {
	if d.postgres {
		return " FOR UPDATE"
	}
	return ""
}

// appendCommandSummaryTx updates runs rollups in O(1) when appending one command
// without rescanning frame_meta, commands, or trace_events.
func (d *DB) appendCommandSummaryTx(ctx context.Context, qx sqlExec, orgID, runID string, in CommandInput, receivedAt string) error {
	if orgID == "" || runID == "" {
		return nil
	}
	var sumSynced int
	var minSpan, maxSpan, lastAct int64
	var rawUsage string
	err := qx.QueryRowContext(ctx, d.rebind(`
		SELECT summary_synced, min_span_unix, max_span_unix, last_activity_unix, usage_summary
		FROM runs
		WHERE id = ? AND org_id = ?`+d.forUpdateClause()), runID, orgID,
	).Scan(&sumSynced, &minSpan, &maxSpan, &lastAct, &rawUsage)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil
		}
		return err
	}
	if sumSynced == 0 {
		return d.recomputeRunSummaryTx(ctx, qx, orgID, runID)
	}
	var us RunUsageSummary
	if rawUsage != "" && rawUsage != "{}" {
		if json.Unmarshal([]byte(rawUsage), &us) != nil || us.SummaryGen != currentSummaryGen {
			return d.recomputeRunSummaryTx(ctx, qx, orgID, runID)
		}
	} else {
		return d.recomputeRunSummaryTx(ctx, qx, orgID, runID)
	}

	failedInc := 0
	if in.ExitCode != nil && *in.ExitCode != 0 {
		failedInc = 1
	}
	durMS := int64(0)
	if in.DurationMS != nil {
		durMS = int64(*in.DurationMS)
	}
	minSpan, maxSpan, lastAct = mergeSpanBounds(minSpan, maxSpan, lastAct, in.StartedAt, durMS)
	if recT, ok := contract.ParseStepTime(receivedAt); ok {
		if u := recT.UnixNano(); u > lastAct {
			lastAct = u
		}
	}

	normBranch := contract.NormalizeBranch(in.Branch)
	usageChanged := false
	if cmdT, ok := contract.ParseStepTime(in.StartedAt); ok {
		if u := cmdT.UnixNano(); u > us.LatestCmdNS {
			us.LatestCmdNS = u
			usageChanged = true
		}
	}
	if normBranch != "" && normBranch != "main" {
		found := false
		for _, b := range us.CmdBranches {
			if b == normBranch {
				found = true
				break
			}
		}
		if !found {
			us.CmdBranches = append(us.CmdBranches, normBranch)
			sort.Strings(us.CmdBranches)
			us.SubagentBranchCount = countDistinctBranches(us.FrameBranches, us.CmdBranches)
			usageChanged = true
		}
	}

	if usageChanged {
		usageBytes, _ := json.Marshal(us)
		rawUsage = string(usageBytes)
	}
	_, err = qx.ExecContext(ctx, d.rebind(`
		UPDATE runs SET
			hostname = CASE WHEN hostname = '' AND ? <> '' THEN ? ELSE hostname END,
			command_count = command_count + 1,
			failed_command_count = failed_command_count + ?,
			min_span_unix = ?,
			max_span_unix = ?,
			last_activity_unix = CASE WHEN ? > last_activity_unix THEN ? ELSE last_activity_unix END,
			usage_summary = ?
		WHERE id = ? AND org_id = ?`),
		in.Hostname, in.Hostname,
		failedInc,
		minSpan, maxSpan,
		lastAct, lastAct,
		rawUsage,
		runID, orgID,
	)
	return err
}

// syncFrameSummaryTx updates frame-derived columns on runs by scanning only
// frame_meta for runID (never touching commands or trace_events).
func (d *DB) syncFrameSummaryTx(ctx context.Context, qx sqlExec, orgID, runID string) error {
	if orgID == "" || runID == "" {
		return nil
	}
	var sumSynced int
	var host, rawUsage string
	err := qx.QueryRowContext(ctx, d.rebind(`
		SELECT summary_synced, hostname, usage_summary
		FROM runs
		WHERE id = ? AND org_id = ?`+d.forUpdateClause()), runID, orgID,
	).Scan(&sumSynced, &host, &rawUsage)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil
		}
		return err
	}
	if sumSynced == 0 {
		return d.recomputeRunSummaryTx(ctx, qx, orgID, runID)
	}
	var us RunUsageSummary
	if rawUsage != "" && rawUsage != "{}" {
		if json.Unmarshal([]byte(rawUsage), &us) != nil || us.SummaryGen != currentSummaryGen {
			return d.recomputeRunSummaryTx(ctx, qx, orgID, runID)
		}
	} else {
		return d.recomputeRunSummaryTx(ctx, qx, orgID, runID)
	}

	fRows, err := qx.QueryContext(ctx, d.rebind(`
		SELECT branch_id, seq, app, window_title, description, hostname
		FROM frame_meta
		WHERE org_id = ? AND run_id = ?
		ORDER BY seq ASC`), orgID, runID)
	if err != nil {
		return err
	}
	var frameCnt, screenshotCnt int
	var firstWinTitle, firstApp, latestDesc string
	apps := make(map[string]int)
	frameBranches := make(map[string]struct{})
	for fRows.Next() {
		var branchID, app, winTitle, desc, fmHost string
		var seq int
		if err := fRows.Scan(&branchID, &seq, &app, &winTitle, &desc, &fmHost); err != nil {
			fRows.Close()
			return err
		}
		if seq > 0 {
			frameCnt++
			if !(branchID == "" && seq > contract.ArtifactSeqBase && app == "Artifact") {
				screenshotCnt++
			}
		}
		if firstWinTitle == "" && winTitle != "" {
			firstWinTitle = winTitle
		}
		if firstApp == "" && app != "" {
			firstApp = app
		}
		if host == "" && fmHost != "" {
			host = fmHost
		}
		if desc != "" {
			latestDesc = desc
		}
		if cleanApp := strings.TrimSpace(app); cleanApp != "" {
			apps[cleanApp]++
		}
		normBranch := contract.NormalizeBranch(branchID)
		if normBranch != "" && normBranch != "main" {
			frameBranches[normBranch] = struct{}{}
		}
	}
	if err := fRows.Err(); err != nil {
		fRows.Close()
		return err
	}
	fRows.Close()

	if len(apps) > 0 {
		us.Apps = apps
	} else {
		us.Apps = nil
	}
	if latestDesc != "" {
		if sig, ok := contract.ParseCommitReadyText(latestDesc); ok {
			us.CommitReady = sig.Ready
			if sig.Ready {
				if sig.Branch != "" {
					us.CommitBranch = sig.Branch
				}
			} else {
				us.CommitBranch = ""
			}
		}
	}
	us.FrameBranches = sortedSetKeys(frameBranches)
	us.SubagentBranchCount = countDistinctBranches(us.FrameBranches, us.CmdBranches)
	usageBytes, _ := json.Marshal(us)

	_, err = qx.ExecContext(ctx, d.rebind(`
		UPDATE runs SET
			hostname = CASE WHEN hostname = '' AND ? <> '' THEN ? ELSE hostname END,
			frame_count = ?,
			screenshot_count = ?,
			first_window_title = ?,
			first_app = ?,
			latest_description = ?,
			usage_summary = ?
		WHERE id = ? AND org_id = ?`),
		host, host,
		frameCnt, screenshotCnt,
		firstWinTitle, firstApp, latestDesc,
		string(usageBytes),
		runID, orgID,
	)
	return err
}

// appendTraceEventsSummaryTx updates trace-derived columns and usage_summary on
// runs in O(len(inserted)) without rescanning historical trace_events, commands, or frame_meta.
// Events in inserted must already be sorted by (ts_unix, id) ascending.
func (d *DB) appendTraceEventsSummaryTx(ctx context.Context, qx sqlExec, orgID, runID string, inserted []TraceEvent) error {
	if orgID == "" || runID == "" || len(inserted) == 0 {
		return nil
	}
	var sumSynced int
	var host, primaryHarness, primaryModel, rawUsage string
	var evCnt, subEvCnt, emptyHeartCnt, toolErrCnt, otherErrCnt int
	var inTok, outTok, cacheTok, totTok int64
	var minSpan, maxSpan, lastAct int64

	err := qx.QueryRowContext(ctx, d.rebind(`
		SELECT summary_synced, hostname,
		       event_count, substantive_event_count, empty_heartbeat_count,
		       tool_error_count, other_error_count,
		       input_tokens, output_tokens, cache_read_tokens, total_tokens,
		       primary_harness, primary_model,
		       min_span_unix, max_span_unix, last_activity_unix, usage_summary
		FROM runs
		WHERE id = ? AND org_id = ?`+d.forUpdateClause()), runID, orgID,
	).Scan(
		&sumSynced, &host,
		&evCnt, &subEvCnt, &emptyHeartCnt,
		&toolErrCnt, &otherErrCnt,
		&inTok, &outTok, &cacheTok, &totTok,
		&primaryHarness, &primaryModel,
		&minSpan, &maxSpan, &lastAct, &rawUsage,
	)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil
		}
		return err
	}
	if sumSynced == 0 {
		return d.recomputeRunSummaryTx(ctx, qx, orgID, runID)
	}
	var us RunUsageSummary
	if rawUsage != "" && rawUsage != "{}" {
		if json.Unmarshal([]byte(rawUsage), &us) != nil || us.SummaryGen != currentSummaryGen {
			return d.recomputeRunSummaryTx(ctx, qx, orgID, runID)
		}
	} else {
		return d.recomputeRunSummaryTx(ctx, qx, orgID, runID)
	}

	if evCnt > 0 {
		first := inserted[0]
		if first.TsUnix < us.MaxTraceTsUnix || (first.TsUnix == us.MaxTraceTsUnix && first.ID <= us.MaxTraceID) {
			return d.recomputeRunSummaryTx(ctx, qx, orgID, runID)
		}
	}

	idAcc := traceIdentityAccum{
		harness:       primaryHarness,
		model:         primaryModel,
		harnessTokens: us.IdHarnessTokens,
		modelTokens:   us.IdModelTokens,
		topHarnessTok: us.TopHarnessTok,
		topModelTok:   us.TopModelTok,
	}

	for _, ev := range inserted {
		if host == "" && ev.Hostname != "" {
			host = ev.Hostname
		}
		evIdx := evCnt
		evCnt++

		if contract.IsTraceErrorStatus(ev.Status) {
			if ev.Kind == "tool_call" || ev.Kind == "tool_result" {
				toolErrCnt++
			} else {
				otherErrCnt++
			}
		}

		resolvedTok := contract.ResolveTotalTokens(ev.InputTokens, ev.CacheReadTokens, ev.OutputTokens, ev.TotalTokens)
		inTok += ev.InputTokens
		outTok += ev.OutputTokens
		cacheTok += ev.CacheReadTokens
		totTok += resolvedTok

		nonEmptySession := true
		if ev.Kind == "session" {
			nonEmptySession = isNonEmptySessionTrace(ev)
		}
		if ev.Kind == "session" && !nonEmptySession && resolvedTok == 0 {
			emptyHeartCnt++
		} else {
			subEvCnt++
		}

		minSpan, maxSpan, lastAct = mergeSpanBounds(minSpan, maxSpan, lastAct, ev.Ts, ev.DurationMS)
		if ev.TsUnix > 0 {
			endUnix := ev.TsUnix
			if ev.DurationMS > 0 {
				endUnix += ev.DurationMS * 1_000_000
			}
			if endUnix > lastAct {
				lastAct = endUnix
			}
		}

		idAcc.observe(ev.Harness, ev.Model, summaryEntryTotalTokens(ev.InputTokens, ev.CacheReadTokens, ev.OutputTokens, ev.TotalTokens))

		switch ev.Kind {
		case "user_prompt":
			us.PromptCount++
		case "thought":
			us.ThoughtCount++
		case "tool_call":
			us.RawToolCalls++
		case "tool_result":
			us.RawToolResults++
		case "assistant_response":
			us.ResponseCount++
		case "subagent":
			us.SubagentEventCount++
		}
		if contract.IsCommitReadyTraceKind(ev.Kind) {
			if sig, ok := contract.ParseCommitReadyText(ev.Text); ok {
				us.CommitReady = sig.Ready
				if sig.Ready {
					if sig.Branch != "" {
						us.CommitBranch = sig.Branch
					}
				} else {
					us.CommitBranch = ""
				}
			}
		}

		cleanTool := strings.TrimSpace(ev.ToolName)
		if cleanTool != "" && (ev.Kind == "tool_call" || ev.Kind == "tool_result") {
			if us.RawTools == nil {
				us.RawTools = make(map[string]RawToolUsageAccum)
			}
			if us.Tools == nil {
				us.Tools = make(map[string]UsageToolAccum)
			}
			rt := us.RawTools[cleanTool]
			if ev.Kind == "tool_call" {
				rt.CallCount++
				if ev.DurationMS > 0 {
					rt.CallDurMS += ev.DurationMS
				}
			} else {
				rt.ResultCount++
				if ev.DurationMS > 0 {
					rt.ResultDurMS += ev.DurationMS
				}
			}
			if isToolFailureStatus(ev.Status) {
				rt.ErrCount++
			}
			us.RawTools[cleanTool] = rt

			c := rt.CallCount
			if rt.ResultCount > c {
				c = rt.ResultCount
			}
			dur := rt.CallDurMS
			if rt.ResultDurMS > dur {
				dur = rt.ResultDurMS
			}
			errs := rt.ErrCount
			if errs > c && c > 0 {
				errs = c
			}
			us.Tools[cleanTool] = UsageToolAccum{
				Calls:      c,
				Errors:     errs,
				DurationMS: dur,
			}
		}

		if cleanModel := strings.TrimSpace(ev.Model); cleanModel != "" {
			if us.Models == nil {
				us.Models = make(map[string]UsageModelAccum)
			}
			mAcc := us.Models[cleanModel]
			if resolvedTok > 0 || ev.Kind == "assistant_response" {
				mAcc.Calls++
			}
			mAcc.InputTokens += ev.InputTokens
			mAcc.OutputTokens += ev.OutputTokens
			mAcc.CacheReadTokens += ev.CacheReadTokens
			mAcc.TotalTokens += resolvedTok
			if ev.DurationMS > 0 {
				mAcc.DurationMS += ev.DurationMS
			}
			us.Models[cleanModel] = mAcc
		}

		if cleanHarness := strings.TrimSpace(ev.Harness); cleanHarness != "" {
			if us.Harnesses == nil {
				us.Harnesses = make(map[string]int64)
			}
			us.Harnesses[cleanHarness] += resolvedTok
		}

		var statusText, statusResult, statusArgs string
		if isStatusNeedsText(ev.Kind, ev.Status) {
			statusText = substrRunes(ev.Text, 200)
			statusResult = substrRunes(ev.Result, 200)
		}
		if (ev.Kind == "tool_call" && contract.IsAskUserQuestionTool(ev.ToolName)) || contract.IsWaitingForUserStatus(ev.Status) {
			statusArgs = substrRunes(ev.Args, 4096)
			if statusText == "" {
				statusText = substrRunes(ev.Text, 200)
			}
		}
		statusEv := contract.TraceEvent{
			Kind:     ev.Kind,
			Ts:       ev.Ts,
			ToolName: ev.ToolName,
			Status:   ev.Status,
			Text:     statusText,
			Args:     statusArgs,
			Result:   statusResult,
		}
		if ev.Kind == "session" && !contract.IsWaitingForUserStatus(ev.Status) && (strings.TrimSpace(ev.Status) != "" || strings.TrimSpace(statusText) != "") {
			us.SessionStatuses = append(us.SessionStatuses, statusEv)
			us.LastSessionStatusIdx = evIdx + 1
		}
		if !(ev.Kind == "session" && !nonEmptySession) {
			cp := statusEv
			us.LastNonEmpty = &cp
			us.LastNonEmptyIdx = evIdx + 1
		}

		us.MaxTraceTsUnix = ev.TsUnix
		us.MaxTraceID = ev.ID
	}

	calls := us.RawToolCalls
	if us.RawToolResults > calls {
		calls = us.RawToolResults
	}
	us.ToolCallCount = calls
	us.StatusEvents = nil
	if len(us.SessionStatuses) > 0 || us.LastNonEmpty != nil {
		evs := make([]contract.TraceEvent, 0, len(us.SessionStatuses)+1)
		evs = append(evs, us.SessionStatuses...)
		if us.LastNonEmpty != nil && (len(us.SessionStatuses) == 0 || us.LastSessionStatusIdx != us.LastNonEmptyIdx) {
			evs = append(evs, *us.LastNonEmpty)
		}
		us.StatusEvents = evs
	}
	us.IdHarnessTokens = idAcc.harnessTokens
	us.IdModelTokens = idAcc.modelTokens
	us.TopHarnessTok = idAcc.topHarnessTok
	us.TopModelTok = idAcc.topModelTok

	usageBytes, _ := json.Marshal(us)
	_, err = qx.ExecContext(ctx, d.rebind(`
		UPDATE runs SET
			summary_synced = 1,
			hostname = CASE WHEN hostname = '' AND ? <> '' THEN ? ELSE hostname END,
			event_count = ?,
			substantive_event_count = ?,
			empty_heartbeat_count = ?,
			tool_error_count = ?,
			other_error_count = ?,
			input_tokens = ?,
			output_tokens = ?,
			cache_read_tokens = ?,
			total_tokens = ?,
			primary_harness = ?,
			primary_model = ?,
			min_span_unix = ?,
			max_span_unix = ?,
			last_activity_unix = CASE WHEN ? > last_activity_unix THEN ? ELSE last_activity_unix END,
			usage_summary = ?
		WHERE id = ? AND org_id = ?`),
		host, host,
		evCnt, subEvCnt, emptyHeartCnt,
		toolErrCnt, otherErrCnt,
		inTok, outTok, cacheTok, totTok,
		idAcc.harness, idAcc.model,
		minSpan, maxSpan,
		lastAct, lastAct,
		string(usageBytes),
		runID, orgID,
	)
	if err == nil && idAcc.harness != "" {
		d.syncRunHostHarnessTx(ctx, qx, orgID, runID, idAcc.harness, idAcc.model, host)
	}
	return err
}

func (d *DB) backfillAllRunSummaries(ctx context.Context, qx sqlExec) error {
	rows, err := qx.QueryContext(ctx, `SELECT org_id, id FROM runs WHERE summary_synced = 0 ORDER BY org_id, created_unix ASC`)
	if err != nil {
		return err
	}
	byOrg := make(map[string][]string)
	var orgOrder []string
	for rows.Next() {
		var orgID, id string
		if serr := rows.Scan(&orgID, &id); serr != nil {
			rows.Close()
			return serr
		}
		if _, exists := byOrg[orgID]; !exists {
			orgOrder = append(orgOrder, orgID)
		}
		byOrg[orgID] = append(byOrg[orgID], id)
	}
	if rerr := rows.Err(); rerr != nil {
		rows.Close()
		return rerr
	}
	rows.Close()

	for _, orgID := range orgOrder {
		if err := d.recomputeRunSummariesWithOptionsTx(ctx, qx, orgID, byOrg[orgID], false); err != nil {
			return err
		}
	}
	return nil
}

// SaveRunManifestMeta persists finalized manifest fields and selected preview
// frame metadata directly onto the runs row so future list/session/dashboard
// reads require zero GCS manifest or object-size calls.
func (d *DB) SaveRunManifestMeta(ctx context.Context, orgID, runID string, m RunManifestMeta) error {
	if d == nil || orgID == "" || runID == "" {
		return nil
	}
	var finUnix int64
	if t, ok := contract.ParseStepTime(m.FinalizedAt); ok {
		finUnix = t.UnixNano()
	}
	if t, ok := contract.ParseStepTime(m.MaxFrameTS); ok && t.UnixNano() > finUnix {
		finUnix = t.UnixNano()
	}
	return d.execOrg(ctx, orgID, `
		UPDATE runs SET
			finalized = 1,
			manifest_synced = 1,
			finalized_at = ?,
			outcome = ?,
			outcome_detail = ?,
			killed = CASE WHEN ? = 1 THEN 1 ELSE killed END,
			hostname = CASE WHEN hostname = '' AND ? <> '' THEN ? ELSE hostname END,
			frame_count = CASE WHEN ? > frame_count THEN ? ELSE frame_count END,
			min_frame_ts = ?,
			max_frame_ts = ?,
			preview_seq = ?,
			preview_branch = ?,
			preview_trigger = ?,
			preview_app = ?,
			preview_window = ?,
			preview_has_thumb = ?,
			preview_ready = ?,
			last_activity_unix = CASE WHEN ? > last_activity_unix THEN ? ELSE last_activity_unix END
		WHERE id = ? AND org_id = ?`,
		m.FinalizedAt, m.Outcome, m.OutcomeDetail,
		boolInt(m.Killed),
		m.Hostname, m.Hostname,
		m.FrameCount, m.FrameCount,
		m.MinFrameTS, m.MaxFrameTS,
		m.PreviewSeq, m.PreviewBranch, m.PreviewTrigger, m.PreviewApp, m.PreviewWindow,
		boolInt(m.PreviewHasThumb), boolInt(m.PreviewReady),
		finUnix, finUnix,
		runID, orgID,
	)
}

// MarkRunPreviewReady stamps preview_ready = 1 when the run's chosen preview frame
// has confirmed image/thumbnail bytes in object storage.
func (d *DB) MarkRunPreviewReady(ctx context.Context, orgID, runID, branch string, seq int) error {
	if d == nil || orgID == "" || runID == "" || seq <= 0 {
		return nil
	}
	normBranch := contract.NormalizeBranch(branch)
	if normBranch == "main" {
		normBranch = ""
	}
	return d.execOrg(ctx, orgID, `
		UPDATE runs SET preview_ready = 1
		WHERE id = ? AND org_id = ? AND preview_seq = ?
		  AND (preview_branch = ? OR (preview_branch = 'main' AND ? = '') OR (preview_branch = '' AND ? = 'main'))
		  AND preview_ready = 0`,
		runID, orgID, seq, normBranch, normBranch, normBranch,
	)
}

// TouchRunLastActivity advances runs.last_activity_unix (e.g. from daemon heartbeats
// or frame sidecar timestamps) so stale-run candidate queries skip active runs without
// re-listing GCS sidecars.
func (d *DB) TouchRunLastActivity(ctx context.Context, orgID, runID string, actUnixNano int64) {
	if d == nil || orgID == "" || runID == "" || actUnixNano <= 0 {
		return
	}
	_ = d.execOrg(ctx, orgID, `
		UPDATE runs SET last_activity_unix = ?
		WHERE id = ? AND org_id = ? AND last_activity_unix < ?`,
		actUnixNano, runID, orgID, actUnixNano,
	)
}

// BatchRunPreviewSamples fetches only the short preview card snippets needed for
// displayed runs (<= 50 rows on /app/runs), using targeted DISTINCT ON index
// seeks on Postgres to avoid scanning all trace_events rows.
func (d *DB) BatchRunPreviewSamples(ctx context.Context, orgID string, runIDs []string) (map[string]*RunPreviewSample, error) {
	out := make(map[string]*RunPreviewSample, len(runIDs))
	if d == nil || orgID == "" || len(runIDs) == 0 {
		return out, nil
	}
	seen := make(map[string]*RunPreviewSample, len(runIDs))
	ids := make([]string, 0, len(runIDs))
	for _, raw := range runIDs {
		id := strings.TrimSpace(raw)
		if id == "" || seen[id] != nil {
			continue
		}
		s := &RunPreviewSample{}
		seen[id] = s
		out[id] = s
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return out, nil
	}

	if d.postgres {
		err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
			inClause, inArgs := buildInClause(orgID, ids)
			// 1. First shell command per run.
			cRows, err := qx.QueryContext(ctx, d.rebind(`
				SELECT DISTINCT ON (run_id) run_id, SUBSTR(command, 1, 360)
				FROM commands
				WHERE org_id = ? AND run_id IN (`+inClause+`) AND `+d.nonEmptyColExpr("command")+`
				ORDER BY run_id, started_at ASC, seq ASC`), inArgs...)
			if err != nil {
				return err
			}
			for cRows.Next() {
				var rid, cmd string
				if err := cRows.Scan(&rid, &cmd); err != nil {
					cRows.Close()
					return err
				}
				if s := seen[rid]; s != nil {
					s.FirstCommand = cmd
				}
			}
			if err := cRows.Err(); err != nil {
				cRows.Close()
				return err
			}
			cRows.Close()

			// 2. First user_prompt per run.
			pRows, err := qx.QueryContext(ctx, d.rebind(`
				SELECT DISTINCT ON (run_id) run_id, SUBSTR(text, 1, 600)
				FROM trace_events
				WHERE org_id = ? AND run_id IN (`+inClause+`) AND kind = 'user_prompt' AND `+d.nonEmptyColExpr("text")+`
				ORDER BY run_id, ts_unix ASC, id ASC`), inArgs...)
			if err != nil {
				return err
			}
			for pRows.Next() {
				var rid, txt string
				if err := pRows.Scan(&rid, &txt); err != nil {
					pRows.Close()
					return err
				}
				if s := seen[rid]; s != nil {
					s.PromptSampleRaw = txt
				}
			}
			if err := pRows.Err(); err != nil {
				pRows.Close()
				return err
			}
			pRows.Close()

			// 3. First thought per run.
			thRows, err := qx.QueryContext(ctx, d.rebind(`
				SELECT DISTINCT ON (run_id) run_id, SUBSTR(text, 1, 600)
				FROM trace_events
				WHERE org_id = ? AND run_id IN (`+inClause+`) AND kind = 'thought' AND `+d.nonEmptyColExpr("text")+`
				ORDER BY run_id, ts_unix ASC, id ASC`), inArgs...)
			if err != nil {
				return err
			}
			for thRows.Next() {
				var rid, txt string
				if err := thRows.Scan(&rid, &txt); err != nil {
					thRows.Close()
					return err
				}
				if s := seen[rid]; s != nil {
					s.ThoughtSampleRaw = txt
				}
			}
			if err := thRows.Err(); err != nil {
				thRows.Close()
				return err
			}
			thRows.Close()

			// 4. First non-empty tool_result per run.
			trCond := `(` + d.nonEmptyColExpr("tool_name") + ` OR ` + d.nonEmptyColExpr("result") + ` OR (` + d.nonEmptyColExpr("text") + ` AND BTRIM(SUBSTR(text, 1, 600)) <> BTRIM(tool_name)))`
			trRows, err := qx.QueryContext(ctx, d.rebind(`
				SELECT DISTINCT ON (run_id) run_id, tool_name, status, SUBSTR(result, 1, 600), SUBSTR(text, 1, 600)
				FROM trace_events
				WHERE org_id = ? AND run_id IN (`+inClause+`) AND kind = 'tool_result' AND `+trCond+`
				ORDER BY run_id, ts_unix ASC, id ASC`), inArgs...)
			if err != nil {
				return err
			}
			for trRows.Next() {
				var rid, tName, status, resTxt, txt string
				if err := trRows.Scan(&rid, &tName, &status, &resTxt, &txt); err != nil {
					trRows.Close()
					return err
				}
				if s := seen[rid]; s != nil {
					tName = strings.TrimSpace(tName)
					resTxt = strings.TrimSpace(resTxt)
					trimmedTxt := strings.TrimSpace(txt)
					if resTxt == "" && trimmedTxt != tName {
						resTxt = trimmedTxt
					}
					if tName != "" || resTxt != "" {
						s.ToolName = tName
						s.ToolResultSampleRaw = resTxt
						s.ToolStatus = status
					}
				}
			}
			if err := trRows.Err(); err != nil {
				trRows.Close()
				return err
			}
			trRows.Close()

			// 5. Latest assistant_response per run.
			arRows, err := qx.QueryContext(ctx, d.rebind(`
				SELECT DISTINCT ON (run_id) run_id, SUBSTR(text, 1, 600)
				FROM trace_events
				WHERE org_id = ? AND run_id IN (`+inClause+`) AND kind = 'assistant_response' AND `+d.nonEmptyColExpr("text")+`
				ORDER BY run_id, ts_unix DESC, id DESC`), inArgs...)
			if err != nil {
				return err
			}
			for arRows.Next() {
				var rid, txt string
				if err := arRows.Scan(&rid, &txt); err != nil {
					arRows.Close()
					return err
				}
				if s := seen[rid]; s != nil {
					s.ResponseSampleRaw = txt
				}
			}
			if err := arRows.Err(); err != nil {
				arRows.Close()
				return err
			}
			arRows.Close()

			// 6. Fallback text only for runs that still have zero samples at all.
			var needFallback []string
			for _, id := range ids {
				s := seen[id]
				if s.PromptSampleRaw == "" && s.ThoughtSampleRaw == "" && s.ToolName == "" && s.ToolResultSampleRaw == "" && s.ResponseSampleRaw == "" && s.FirstCommand == "" {
					needFallback = append(needFallback, id)
				}
			}
			if len(needFallback) > 0 {
				fbClause, fbArgs := buildInClause(orgID, needFallback)
				fbRows, err := qx.QueryContext(ctx, d.rebind(`
					SELECT DISTINCT ON (run_id) run_id, kind, SUBSTR(text, 1, 360)
					FROM trace_events
					WHERE org_id = ? AND run_id IN (`+fbClause+`) AND `+d.nonEmptyColExpr("text")+`
					ORDER BY run_id, ts_unix ASC, id ASC`), fbArgs...)
				if err != nil {
					return err
				}
				for fbRows.Next() {
					var rid, kind, txt string
					if err := fbRows.Scan(&rid, &kind, &txt); err != nil {
						fbRows.Close()
						return err
					}
					if s := seen[rid]; s != nil {
						s.FallbackKind = kind
						s.FallbackTextRaw = txt
					}
				}
				if err := fbRows.Err(); err != nil {
					fbRows.Close()
					return err
				}
				fbRows.Close()
			}
			return nil
		})
		return out, err
	}

	// SQLite path: fetch from BatchRunSummaries.
	sums, err := d.BatchRunSummaries(ctx, orgID, ids)
	if err != nil {
		return out, err
	}
	for id, sum := range sums {
		if s := seen[id]; s != nil && sum != nil {
			s.FirstCommand = sum.FirstCommand
			s.PromptSampleRaw = sum.PromptSampleRaw
			s.ThoughtSampleRaw = sum.ThoughtSampleRaw
			s.ToolName = sum.ToolName
			s.ToolResultSampleRaw = sum.ToolResultSampleRaw
			s.ToolStatus = sum.ToolStatus
			s.ResponseSampleRaw = sum.ResponseSampleRaw
			s.FallbackKind = sum.FallbackKind
			s.FallbackTextRaw = sum.FallbackTextRaw
		}
	}
	return out, nil
}
