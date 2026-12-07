package tenant

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
)

// UsageModelAccum holds per-run token and latency counters for one LLM model.
type UsageModelAccum struct {
	Calls           int   `json:"calls,omitempty"`
	InputTokens     int64 `json:"in_tok,omitempty"`
	OutputTokens    int64 `json:"out_tok,omitempty"`
	CacheReadTokens int64 `json:"cache_tok,omitempty"`
	TotalTokens     int64 `json:"total_tok,omitempty"`
	DurationMS      int64 `json:"dur_ms,omitempty"`
}

// UsageToolAccum holds per-run invocation, failure, and duration counters for one tool.
type UsageToolAccum struct {
	Calls      int   `json:"calls,omitempty"`
	Errors     int   `json:"errors,omitempty"`
	DurationMS int64 `json:"dur_ms,omitempty"`
}

// UsageRunRecord holds compact run metadata and pre-aggregated command, frame,
// and trace counters so /app/dashboard can slice across org, teams, squads, and
// individuals in memory without detoasting large text blobs or scanning child tables.
type UsageRunRecord struct {
	ID              string
	OwnerEmail      string
	Name            string
	Hostname        string
	Source          string
	Visibility      string
	Discoverability string
	ShareID         string
	CreatedAt       string
	CreatedUnix     int64
	Finalized       bool
	Killed          bool
	CorrelationID   string
	SessionID       string
	PreviousRunID   string
	IsBackground    bool
	BackgroundKind  string
	ConversationID  string
	SessionTitle    string
	AgentName       string
	AgentRole       string
	GitRepo         string
	GitBranch       string
	Workspace       string
	PromptTitle     string
	CallerCanView   bool

	ManifestSynced bool
	FinalizedAt    string
	Outcome        string
	OutcomeDetail  string
	MinFrameTS     string
	MaxFrameTS     string

	FrameCount           int
	ScreenshotCount      int
	CommandCount         int
	FailedCommandCount   int
	TraceCount           int
	SubstantiveTraceCnt  int
	EmptySessionHeartCnt int
	PromptCount          int
	ThoughtCount         int
	ToolCallCount        int
	ToolErrorCount       int
	ResponseCount        int
	SubagentEventCount   int
	SubagentBranchCount  int
	InputTokens          int64
	OutputTokens         int64
	CacheReadTokens      int64
	TotalTokens          int64
	PrimaryModel         string
	PrimaryHarness       string

	MinSpanStart time.Time
	MaxSpanEnd   time.Time
	HasSpan      bool

	StatusEvents []contract.TraceEvent
	LatestCmdNS  int64
	Models       map[string]UsageModelAccum
	Harnesses    map[string]int64
	Tools        map[string]UsageToolAccum
	Apps         map[string]int
}

// OrgUsageSnapshot holds all run-level usage records and org-wide meter totals
// for a requested dashboard window.
type OrgUsageSnapshot struct {
	Runs            []UsageRunRecord
	MonthlyRunCount int
	MCPRequests     int64
	MCPMediaBytes   int64
	AuditReadOps    int
}

type rawToolAccum struct {
	callCount   int
	resultCount int
	callDurMS   int64
	resultDurMS int64
	errCount    int
}

func isToolFailureStatus(status string) bool {
	st := strings.ToLower(strings.TrimSpace(status))
	if st == "" {
		return false
	}
	return strings.Contains(st, "err") || strings.Contains(st, "fail") || strings.Contains(st, "deny")
}

// CollectOrgUsage gathers run, trace, command, frame, visibility, and meter
// usage for p.OrgID in a single RLS-scoped transaction directly from indexed
// tables without scanning trace_events, commands, or frame_meta.
func (d *DB) CollectOrgUsage(ctx context.Context, p Principal, sinceUnixNano int64, sinceISO, monthStartISO string) (OrgUsageSnapshot, error) {
	var snap OrgUsageSnapshot
	if d == nil || p.OrgID == "" {
		return snap, nil
	}

	err := d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		// 1. Monthly run count for plan quota health (uses runs_org_created_at index).
		if monthStartISO != "" {
			if err := qx.QueryRowContext(ctx, d.rebind(
				`SELECT COUNT(1) FROM runs WHERE org_id = ? AND created_at >= ?`),
				p.OrgID, monthStartISO,
			).Scan(&snap.MonthlyRunCount); err != nil {
				return err
			}
		}

		// 2. Metered API & MCP bandwidth usage in the selected window (uses usage_events_org_at index).
		meterQuery := `SELECT meter, CAST(COALESCE(SUM(amount), 0) AS BIGINT) FROM usage_events WHERE org_id = ?`
		meterArgs := []any{p.OrgID}
		if sinceISO != "" {
			meterQuery += ` AND at >= ?`
			meterArgs = append(meterArgs, sinceISO)
		}
		meterQuery += ` GROUP BY meter`
		mRows, err := qx.QueryContext(ctx, d.rebind(meterQuery), meterArgs...)
		if err != nil {
			return err
		}
		for mRows.Next() {
			var meter string
			var amt int64
			if err := mRows.Scan(&meter, &amt); err != nil {
				mRows.Close()
				return err
			}
			switch meter {
			case "rpm_org":
				snap.MCPRequests += amt
			case "bytes_org":
				snap.MCPMediaBytes += amt
			}
		}
		if err := mRows.Err(); err != nil {
			mRows.Close()
			return err
		}
		mRows.Close()

		// 3. Audit read operations count (uses audit_log_org_tool_at index).
		auditQuery := `SELECT COUNT(1) FROM audit_log WHERE org_id = ? AND tool IN ('get_run_summary', 'inspect_step', 'search_run_logs', 'get_step_image', 'get_frame', 'get_step_sheet', 'resources/list', 'resources/read', 'list_steps', 'get_step', 'search_steps', 'media')`
		auditArgs := []any{p.OrgID}
		if sinceISO != "" {
			auditQuery += ` AND at >= ?`
			auditArgs = append(auditArgs, sinceISO)
		}
		if err := qx.QueryRowContext(ctx, d.rebind(auditQuery), auditArgs...).Scan(&snap.AuditReadOps); err != nil {
			return err
		}

		// 4. Lazily sync any legacy/raw-inserted runs in the window that have summary_synced = 0.
		unsyncQuery := `SELECT id FROM runs WHERE org_id = ? AND summary_synced = 0`
		unsyncArgs := []any{p.OrgID}
		if sinceUnixNano > 0 {
			unsyncQuery += ` AND created_unix >= ?`
			unsyncArgs = append(unsyncArgs, sinceUnixNano)
		}
		uRows, err := qx.QueryContext(ctx, d.rebind(unsyncQuery), unsyncArgs...)
		if err != nil {
			return err
		}
		var unsyncedIDs []string
		for uRows.Next() {
			var id string
			if err := uRows.Scan(&id); err != nil {
				uRows.Close()
				return err
			}
			unsyncedIDs = append(unsyncedIDs, id)
		}
		if err := uRows.Err(); err != nil {
			uRows.Close()
			return err
		}
		uRows.Close()
		if len(unsyncedIDs) > 0 {
			if err := d.recomputeRunSummariesTx(ctx, qx, p.OrgID, unsyncedIDs); err != nil {
				return err
			}
		}

		// 5. Read pre-aggregated run records + caller visibility in one single indexed scan on runs!
		visClause, visClauseArgs := visibleSteps(p, StepFilter{IncludeEmpty: true})
		promptSliceExpr := `CASE WHEN ` + d.nonEmptyColExpr("runs.prompt") + ` THEN SUBSTR(runs.prompt, 1, 240) ELSE '' END`
		runQuery := `
			SELECT runs.id, runs.owner_email, runs.name, runs.hostname, runs.source,
			       runs.visibility, runs.discoverability, runs.share_id,
			       runs.created_at, runs.created_unix, runs.finalized, runs.killed,
			       runs.correlation_id, runs.session_id, runs.previous_run_id,
			       runs.is_background, runs.background_kind, runs.conversation_id, runs.session_title,
			       runs.agent_name, runs.agent_role, runs.git_repo, runs.git_branch, runs.workspace,
			       ` + promptSliceExpr + `,
			       CASE WHEN (` + visClause + `) THEN 1 ELSE 0 END,
			       runs.frame_count, runs.screenshot_count, runs.command_count, runs.failed_command_count,
			       runs.event_count, runs.substantive_event_count, runs.empty_heartbeat_count,
			       runs.tool_error_count, runs.input_tokens, runs.output_tokens, runs.cache_read_tokens, runs.total_tokens,
			       runs.primary_harness, runs.primary_model,
			       runs.min_span_unix, runs.max_span_unix, runs.usage_summary,
			       runs.manifest_synced, runs.finalized_at, runs.outcome, runs.outcome_detail,
			       runs.min_frame_ts, runs.max_frame_ts
			FROM runs
			WHERE runs.org_id = ?`
		runArgs := make([]any, 0, len(visClauseArgs)+2)
		runArgs = append(runArgs, visClauseArgs...)
		runArgs = append(runArgs, p.OrgID)
		if sinceUnixNano > 0 {
			runQuery += ` AND runs.created_unix >= ?`
			runArgs = append(runArgs, sinceUnixNano)
		}
		runQuery += ` ORDER BY runs.created_unix DESC, runs.id DESC`

		rRows, err := qx.QueryContext(ctx, d.rebind(runQuery), runArgs...)
		if err != nil {
			return err
		}
		defer rRows.Close()

		for rRows.Next() {
			var rec UsageRunRecord
			var fin, killed, isBg, canView, manSynced int
			var promptSample, usageJSON string
			var minSpanUnix, maxSpanUnix int64
			if err := rRows.Scan(
				&rec.ID, &rec.OwnerEmail, &rec.Name, &rec.Hostname, &rec.Source,
				&rec.Visibility, &rec.Discoverability, &rec.ShareID,
				&rec.CreatedAt, &rec.CreatedUnix, &fin, &killed,
				&rec.CorrelationID, &rec.SessionID, &rec.PreviousRunID,
				&isBg, &rec.BackgroundKind, &rec.ConversationID, &rec.SessionTitle,
				&rec.AgentName, &rec.AgentRole, &rec.GitRepo, &rec.GitBranch, &rec.Workspace,
				&promptSample,
				&canView,
				&rec.FrameCount, &rec.ScreenshotCount, &rec.CommandCount, &rec.FailedCommandCount,
				&rec.TraceCount, &rec.SubstantiveTraceCnt, &rec.EmptySessionHeartCnt,
				&rec.ToolErrorCount, &rec.InputTokens, &rec.OutputTokens, &rec.CacheReadTokens, &rec.TotalTokens,
				&rec.PrimaryHarness, &rec.PrimaryModel,
				&minSpanUnix, &maxSpanUnix, &usageJSON,
				&manSynced, &rec.FinalizedAt, &rec.Outcome, &rec.OutcomeDetail,
				&rec.MinFrameTS, &rec.MaxFrameTS,
			); err != nil {
				return err
			}
			rec.Finalized = fin != 0
			rec.Killed = killed != 0
			rec.IsBackground = isBg != 0
			rec.CallerCanView = canView != 0
			rec.ManifestSynced = manSynced != 0
			rec.PromptTitle = contract.PromptTitle(promptSample)
			rec.TotalTokens = contract.ResolveTotalTokens(rec.InputTokens, rec.CacheReadTokens, rec.OutputTokens, rec.TotalTokens)
			if minSpanUnix > 0 && maxSpanUnix > 0 {
				rec.MinSpanStart = time.Unix(0, minSpanUnix).UTC()
				rec.MaxSpanEnd = time.Unix(0, maxSpanUnix).UTC()
				rec.HasSpan = true
			}
			if usageJSON != "" && usageJSON != "{}" {
				var us RunUsageSummary
				if json.Unmarshal([]byte(usageJSON), &us) == nil {
					rec.PromptCount = us.PromptCount
					rec.ThoughtCount = us.ThoughtCount
					rec.ToolCallCount = us.ToolCallCount
					if rec.ToolErrorCount > rec.ToolCallCount && rec.ToolCallCount > 0 {
						rec.ToolErrorCount = rec.ToolCallCount
					}
					rec.ResponseCount = us.ResponseCount
					rec.SubagentEventCount = us.SubagentEventCount
					rec.SubagentBranchCount = us.SubagentBranchCount
					rec.StatusEvents = us.StatusEvents
					rec.LatestCmdNS = us.LatestCmdNS
					rec.Models = us.Models
					rec.Harnesses = us.Harnesses
					rec.Tools = us.Tools
					rec.Apps = us.Apps
				}
			}
			snap.Runs = append(snap.Runs, rec)
		}
		return rRows.Err()
	})
	return snap, err
}
