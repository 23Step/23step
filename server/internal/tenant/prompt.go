package tenant

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/23Step/23step/cli/pkg/contract"
)

// resolvePromptLink picks the previous run in the same org and owner.
// An explicit previous step that is missing, owned by someone else, or in
// another session (for foreground prompts) is rejected. Background tasks may
// link across sessions to the parent step that spawned them. A foreground
// session step with no explicit previous links to the latest earlier
// non-background run in that session.
func (d *DB) resolvePromptLink(ctx context.Context, tx *sql.Tx, orgID, owner, sessionID, previousID, selfID string, createdUnix int64, isBackground bool) (string, string, error) {
	owner = strings.ToLower(strings.TrimSpace(owner))
	sessionID = strings.TrimSpace(sessionID)
	previousID = strings.TrimSpace(previousID)
	if previousID != "" {
		if previousID == selfID {
			return "", "", fmt.Errorf("%w: a step cannot follow itself", ErrLink)
		}
		var prevOwner, prevSession string
		err := tx.QueryRowContext(ctx, d.rebind(`SELECT owner_email, session_id FROM runs WHERE id = ? AND org_id = ?`), previousID, orgID).Scan(&prevOwner, &prevSession)
		if errors.Is(err, sql.ErrNoRows) {
			return "", "", fmt.Errorf("%w: previous step is not in this org", ErrLink)
		}
		if err != nil {
			return "", "", err
		}
		if owner == "" || !strings.EqualFold(owner, prevOwner) {
			return "", "", fmt.Errorf("%w: previous step belongs to another owner", ErrLink)
		}
		if !isBackground && sessionID != "" && prevSession != "" && sessionID != prevSession {
			return "", "", fmt.Errorf("%w: previous step is in another session", ErrLink)
		}
		if sessionID == "" {
			sessionID = prevSession
		}
		return sessionID, previousID, nil
	}
	if sessionID == "" || owner == "" {
		return sessionID, "", nil
	}
	var prev string
	var err error
	if isBackground {
		err = tx.QueryRowContext(ctx, d.rebind(`
			SELECT id FROM runs
			WHERE org_id = ? AND lower(owner_email) = ? AND session_id = ? AND id <> ?
			  AND (created_unix < ? OR (created_unix = ? AND id < ?))
			ORDER BY CASE WHEN is_background = 0 THEN 0 ELSE 1 END, created_unix DESC, id DESC
			LIMIT 1`), orgID, owner, sessionID, selfID, createdUnix, createdUnix, selfID).Scan(&prev)
	} else {
		err = tx.QueryRowContext(ctx, d.rebind(`
			SELECT id FROM runs
			WHERE org_id = ? AND lower(owner_email) = ? AND session_id = ? AND is_background = 0 AND id <> ?
			  AND (created_unix < ? OR (created_unix = ? AND id < ?))
			ORDER BY created_unix DESC, id DESC
			LIMIT 1`), orgID, owner, sessionID, selfID, createdUnix, createdUnix, selfID).Scan(&prev)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return sessionID, "", nil
	}
	if err != nil {
		return "", "", err
	}
	return sessionID, prev, nil
}

// PromptUpdate changes the stored prompt and the session link on one run.
type PromptUpdate struct {
	RunID          string
	Prompt         string
	Redacted       bool
	Truncated      bool
	SessionID      string
	PreviousRunID  string
	SetPrevious    bool
	IsBackground   bool
	SetBackground  bool
	BackgroundKind string
	Hostname       string
	ConversationID string
	SessionTitle   string
	AgentName      string
	AgentRole      string
	Killed         bool
	GitRepo        string
	GitBranch      string
	Workspace      string
}

// SetStepPrompt stores a redacted prompt and links the run inside its session.
func (d *DB) SetStepPrompt(ctx context.Context, p Principal, in PromptUpdate) (RunMeta, error) {
	if err := d.OwnRun(ctx, p, in.RunID); err != nil {
		return RunMeta{}, err
	}
	redactPII := d.OrgRedactPII(ctx, p.OrgID)
	tx, err := d.begin(ctx, p.OrgID)
	if err != nil {
		return RunMeta{}, err
	}
	defer tx.Rollback()
	current, err := scanOne(tx.QueryRowContext(ctx, d.rebind(`SELECT `+runSelect+` FROM runs WHERE id = ? AND org_id = ?`), in.RunID, p.OrgID).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return RunMeta{}, ErrNotFound
	}
	if err != nil {
		return RunMeta{}, err
	}
	sessionID := current.SessionID
	if strings.TrimSpace(in.SessionID) != "" {
		sessionID = strings.TrimSpace(in.SessionID)
	}
	wasPromptlessBg := current.IsBackground && current.BackgroundKind == "" && !contract.HasHumanPrompt(current.Prompt)
	hasHuman := contract.HasHumanPrompt(in.Prompt)
	isBg := current.IsBackground
	if in.SetBackground {
		isBg = in.IsBackground
	} else if wasPromptlessBg && hasHuman {
		isBg = false
	}
	if !hasHuman {
		isBg = true
	}
	bgKind := current.BackgroundKind
	if !isBg {
		bgKind = ""
	} else if cleaned := cleanBackgroundKind(in.BackgroundKind); cleaned != "" {
		bgKind = cleaned
	} else if in.SetBackground && in.IsBackground && bgKind == "" {
		bgKind = "background"
	} else if hasHuman && bgKind == "" {
		bgKind = "background"
	}
	previousID := current.PreviousRunID
	if in.SetPrevious {
		previousID = strings.TrimSpace(in.PreviousRunID)
	} else if wasPromptlessBg && !isBg && previousID != "" {
		var prevSession string
		var prevBg int
		if qerr := tx.QueryRowContext(ctx, d.rebind(`SELECT session_id, is_background FROM runs WHERE id = ? AND org_id = ?`), previousID, p.OrgID).Scan(&prevSession, &prevBg); qerr != nil || prevBg != 0 || (sessionID != "" && prevSession != "" && sessionID != prevSession) {
			previousID = ""
		}
	}
	sessionID, previousID, err = d.resolvePromptLink(ctx, tx, p.OrgID, current.OwnerEmail, sessionID, previousID, current.ID, current.CreatedUnix, isBg)
	if err != nil {
		return RunMeta{}, err
	}
	name := current.Name
	if (name == "" || PrefersPromptText(in.Prompt, current.Prompt)) && strings.TrimSpace(in.Prompt) != "" {
		name = contract.PromptTitle(in.Prompt)
	}
	host := contract.CleanHostname(in.Hostname)
	convID := contract.CleanMetaText(in.ConversationID, 128)
	sessTitle := contract.CleanSessionTitlePII(in.SessionTitle, redactPII)
	agentName := contract.CleanMetaText(in.AgentName, 80)
	agentRole := contract.CleanMetaText(in.AgentRole, 120)
	gitRepo := contract.CleanMetaText(in.GitRepo, 200)
	gitBranch := contract.CleanMetaText(in.GitBranch, 120)
	workspace := contract.CleanMetaText(in.Workspace, 300)
	killed := current.Killed || in.Killed
	if _, err := tx.ExecContext(ctx, d.rebind(`
		UPDATE runs SET name = ?, prompt = ?, prompt_redacted = ?, prompt_truncated = ?, session_id = ?, previous_run_id = ?, is_background = ?, background_kind = ?,
		hostname = CASE WHEN runs.hostname = '' AND ? <> '' THEN ? ELSE runs.hostname END,
		conversation_id = CASE WHEN ? <> '' THEN ? ELSE runs.conversation_id END,
		session_title = CASE WHEN ? <> '' THEN ? ELSE runs.session_title END,
		agent_name = CASE WHEN ? <> '' THEN ? ELSE runs.agent_name END,
		agent_role = CASE WHEN ? <> '' THEN ? ELSE runs.agent_role END,
		killed = ?,
		git_repo = CASE WHEN ? <> '' THEN ? ELSE runs.git_repo END,
		git_branch = CASE WHEN ? <> '' THEN ? ELSE runs.git_branch END,
		workspace = CASE WHEN ? <> '' THEN ? ELSE runs.workspace END
		WHERE id = ? AND org_id = ?`),
		name, in.Prompt, boolInt(in.Redacted), boolInt(in.Truncated), sessionID, previousID, boolInt(isBg), bgKind,
		host, host, convID, convID, sessTitle, sessTitle, agentName, agentName, agentRole, agentRole, boolInt(killed),
		gitRepo, gitRepo, gitBranch, gitBranch, workspace, workspace, current.ID, p.OrgID); err != nil {
		return RunMeta{}, err
	}
	if sessTitle != "" && sessionID != "" {
		_, _ = tx.ExecContext(ctx, d.rebind(`UPDATE runs SET session_title = ? WHERE org_id = ? AND session_id = ? AND session_title <> ?`), sessTitle, p.OrgID, sessionID, sessTitle)
	}
	if err := tx.Commit(); err != nil {
		return RunMeta{}, err
	}
	return d.GetRun(ctx, p, current.ID)
}

// SetRunBackground marks an existing run as a background task and optionally links it to a parent run.
func (d *DB) SetRunBackground(ctx context.Context, p Principal, runID string, isBackground bool, backgroundKind, previousRunID string) (RunMeta, error) {
	if err := d.OwnRun(ctx, p, runID); err != nil {
		return RunMeta{}, err
	}
	tx, err := d.begin(ctx, p.OrgID)
	if err != nil {
		return RunMeta{}, err
	}
	defer tx.Rollback()
	current, err := scanOne(tx.QueryRowContext(ctx, d.rebind(`SELECT `+runSelect+` FROM runs WHERE id = ? AND org_id = ?`), runID, p.OrgID).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return RunMeta{}, ErrNotFound
	}
	if err != nil {
		return RunMeta{}, err
	}
	isBg := current.IsBackground || isBackground || !contract.HasHumanPrompt(current.Prompt)
	bgKind := current.BackgroundKind
	if cleaned := cleanBackgroundKind(backgroundKind); cleaned != "" {
		bgKind = cleaned
	} else if isBackground && bgKind == "" {
		bgKind = "background"
	}
	prevID := current.PreviousRunID
	if prevID == "" && strings.TrimSpace(previousRunID) != "" {
		if _, resolvedPrev, lerr := d.resolvePromptLink(ctx, tx, p.OrgID, current.OwnerEmail, current.SessionID, previousRunID, current.ID, current.CreatedUnix, isBg); lerr == nil {
			prevID = resolvedPrev
		}
	}
	if _, err := tx.ExecContext(ctx, d.rebind(`
		UPDATE runs SET is_background = ?, background_kind = ?, previous_run_id = ?
		WHERE id = ? AND org_id = ?`),
		boolInt(isBg), bgKind, prevID, current.ID, p.OrgID); err != nil {
		return RunMeta{}, err
	}
	if err := tx.Commit(); err != nil {
		return RunMeta{}, err
	}
	return d.GetRun(ctx, p, current.ID)
}

// PromptChain returns the runs in this prompt session plus any linked background
// tasks (and ancestor prompts when viewing a background task), oldest first.
// Executes all graph traversal queries inside a single RLS transaction.
func (d *DB) PromptChain(ctx context.Context, run RunMeta) ([]RunMeta, error) {
	const maxNodes = 64
	owner := strings.ToLower(strings.TrimSpace(run.OwnerEmail))
	if owner == "" || run.OrgID == "" {
		return []RunMeta{run}, nil
	}

	byID := map[string]RunMeta{run.ID: run}
	sessions := map[string]bool{}
	if s := strings.TrimSpace(run.SessionID); s != "" {
		sessions[s] = true
	}

	queryRunsTx := func(qx sqlExec, q string, args ...any) ([]RunMeta, error) {
		rows, err := qx.QueryContext(ctx, d.rebind(q), args...)
		if err != nil {
			return nil, err
		}
		var out []RunMeta
		for rows.Next() {
			rm, serr := scanBaseRun(rows.Scan)
			if serr != nil {
				rows.Close()
				return nil, serr
			}
			out = append(out, rm)
		}
		if rerr := rows.Err(); rerr != nil {
			rows.Close()
			return nil, rerr
		}
		rows.Close()
		var unsyncedIdx []int
		var unsyncedIDs []string
		for i := range out {
			if !out[i].SummarySynced {
				unsyncedIdx = append(unsyncedIdx, i)
				unsyncedIDs = append(unsyncedIDs, out[i].ID)
			}
		}
		if len(unsyncedIdx) > 0 {
			unsyncedSlice := make([]RunMeta, len(unsyncedIdx))
			for k, idx := range unsyncedIdx {
				unsyncedSlice[k] = out[idx]
			}
			if herr := d.hydrateRunMetas(ctx, qx, run.OrgID, unsyncedSlice); herr == nil {
				for k, idx := range unsyncedIdx {
					out[idx] = unsyncedSlice[k]
				}
				_ = d.recomputeRunSummariesTx(ctx, qx, run.OrgID, unsyncedIDs)
			}
		}
		return out, nil
	}

	_ = d.queryOrg(ctx, run.OrgID, func(qx sqlExec) error {
		// 1. Walk ancestors via previous_run_id to reach the originating step & session.
		cur := run
		for i := 0; i < 32 && cur.PreviousRunID != ""; i++ {
			if _, seen := byID[cur.PreviousRunID]; seen {
				break
			}
			prevRows, err := queryRunsTx(qx, `SELECT `+runBaseSelect+` FROM runs WHERE runs.org_id = ? AND runs.id = ? LIMIT 1`, run.OrgID, cur.PreviousRunID)
			if err != nil || len(prevRows) == 0 {
				break
			}
			prev := prevRows[0]
			if prev.OrgID != run.OrgID || !strings.EqualFold(prev.OwnerEmail, run.OwnerEmail) {
				break
			}
			byID[prev.ID] = prev
			if s := strings.TrimSpace(prev.SessionID); s != "" {
				sessions[s] = true
			}
			cur = prev
		}

		// 2. Include all runs in the discovered session(s).
		for sess := range sessions {
			if len(byID) >= maxNodes {
				break
			}
			sessRuns, err := queryRunsTx(qx, `SELECT `+runBaseSelect+` FROM runs WHERE runs.org_id = ? AND runs.session_id = ? AND lower(runs.owner_email) = ? ORDER BY runs.created_unix, runs.id LIMIT 64`, run.OrgID, sess, owner)
			if err != nil {
				continue
			}
			for _, sr := range sessRuns {
				if len(byID) >= maxNodes {
					break
				}
				byID[sr.ID] = sr
			}
		}

		// 3. Expand downward along previous_run_id to include all linked background tasks & child prompts.
		frontier := make([]string, 0, len(byID))
		for id := range byID {
			frontier = append(frontier, id)
		}
		for depth := 0; depth < 8 && len(frontier) > 0 && len(byID) < maxNodes; depth++ {
			inClause, inArgs := buildInClause(run.OrgID, frontier)
			inArgs = append(inArgs, owner)
			q := `SELECT ` + runBaseSelect + ` FROM runs WHERE runs.org_id = ? AND runs.previous_run_id IN (` + inClause + `) AND lower(runs.owner_email) = ? ORDER BY runs.created_unix, runs.id LIMIT 64`
			children, err := queryRunsTx(qx, q, inArgs...)
			if err != nil || len(children) == 0 {
				break
			}
			var nextFrontier []string
			for _, ch := range children {
				if _, seen := byID[ch.ID]; seen {
					continue
				}
				if len(byID) >= maxNodes {
					break
				}
				byID[ch.ID] = ch
				nextFrontier = append(nextFrontier, ch.ID)
			}
			frontier = nextFrontier
		}
		return nil
	})

	chain := make([]RunMeta, 0, len(byID))
	for _, item := range byID {
		chain = append(chain, item)
	}
	sort.Slice(chain, func(i, j int) bool {
		if chain[i].CreatedUnix != chain[j].CreatedUnix {
			return chain[i].CreatedUnix < chain[j].CreatedUnix
		}
		return chain[i].ID < chain[j].ID
	})
	return chain, nil
}
