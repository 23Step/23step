package tenant

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
)

var (
	// ErrUserQuestionNotFound is returned when a user question record does not exist in the org.
	ErrUserQuestionNotFound = errors.New("question not found")
	// ErrUserQuestionResolved is returned when attempting to answer a question that is no longer pending.
	ErrUserQuestionResolved = errors.New("question is no longer pending")
)

func userQuestionURL(shareID, runID string) string {
	if s := strings.TrimSpace(shareID); s != "" {
		return "/s/" + s
	}
	if r := strings.TrimSpace(runID); r != "" {
		return "/runs/" + r + "/view"
	}
	return ""
}

// CreateUserQuestion persists a new pending user question prompt under the caller's org.
func (d *DB) CreateUserQuestion(ctx context.Context, rec contract.UserQuestionRecord) (contract.UserQuestionRecord, error) {
	now := time.Now().UTC()
	if strings.TrimSpace(rec.ID) == "" {
		rec.ID = contract.NewUserQuestionID()
	}
	if strings.TrimSpace(rec.Status) == "" {
		rec.Status = contract.UserQuestionStatusPending
	}
	if rec.CreatedAt == "" {
		rec.CreatedAt = now.Format(time.RFC3339)
	}
	if rec.CreatedUnix <= 0 {
		rec.CreatedUnix = now.Unix()
	}
	if rec.ExpiresUnix <= 0 {
		exp := now.Add(time.Duration(contract.DefaultUserQuestionExpirySeconds) * time.Second)
		rec.ExpiresUnix = exp.Unix()
		rec.ExpiresAt = exp.Format(time.RFC3339)
	} else if rec.ExpiresAt == "" {
		rec.ExpiresAt = time.Unix(rec.ExpiresUnix, 0).UTC().Format(time.RFC3339)
	}
	if rec.Questions == nil {
		rec.Questions = []contract.UserQuestionItem{}
	}
	if rec.Answers == nil {
		rec.Answers = []contract.UserQuestionAnswer{}
	}
	qJSON, err := json.Marshal(rec.Questions)
	if err != nil {
		return contract.UserQuestionRecord{}, err
	}
	aJSON, err := json.Marshal(rec.Answers)
	if err != nil {
		return contract.UserQuestionRecord{}, err
	}
	rec.OpenURL = userQuestionURL(rec.ShareID, rec.RunID)
	rec.StepURL = rec.OpenURL

	err = d.queryOrg(ctx, rec.OrgID, func(tx sqlExec) error {
		_, err := tx.ExecContext(ctx, d.rebind(`
			INSERT INTO user_questions (
				id, org_id, run_id, share_id, session_id, session_title,
				harness, repo, hostname, user_email, status, title,
				questions_json, answers_json, answered_by, answered_at,
				created_at, created_unix, expires_at, expires_unix
			) VALUES (
				?, ?, ?, ?, ?, ?,
				?, ?, ?, ?, ?, ?,
				?, ?, '', '',
				?, ?, ?, ?
			)`),
			rec.ID, rec.OrgID, truncStr(rec.RunID, 128), truncStr(rec.ShareID, 128),
			truncStr(rec.SessionID, 200), truncStr(rec.SessionTitle, 200),
			truncStr(rec.Harness, 64), truncStr(rec.Repo, 200), truncStr(rec.Hostname, 128),
			strings.ToLower(strings.TrimSpace(truncStr(rec.UserEmail, 200))),
			rec.Status, truncStr(rec.Title, 200),
			string(qJSON), string(aJSON),
			rec.CreatedAt, rec.CreatedUnix, rec.ExpiresAt, rec.ExpiresUnix)
		return err
	})
	return rec, err
}

func scanUserQuestionRow(scanner interface{ Scan(...any) error }) (contract.UserQuestionRecord, error) {
	var (
		rec   contract.UserQuestionRecord
		qJSON string
		aJSON string
	)
	if err := scanner.Scan(
		&rec.ID, &rec.OrgID, &rec.RunID, &rec.ShareID, &rec.SessionID, &rec.SessionTitle,
		&rec.Harness, &rec.Repo, &rec.Hostname, &rec.UserEmail, &rec.Status, &rec.Title,
		&qJSON, &aJSON, &rec.AnsweredBy, &rec.AnsweredAt,
		&rec.CreatedAt, &rec.CreatedUnix, &rec.ExpiresAt, &rec.ExpiresUnix,
	); err != nil {
		return contract.UserQuestionRecord{}, err
	}
	if strings.TrimSpace(qJSON) != "" {
		_ = json.Unmarshal([]byte(qJSON), &rec.Questions)
	}
	if rec.Questions == nil {
		rec.Questions = []contract.UserQuestionItem{}
	}
	if strings.TrimSpace(aJSON) != "" {
		_ = json.Unmarshal([]byte(aJSON), &rec.Answers)
	}
	rec.OpenURL = userQuestionURL(rec.ShareID, rec.RunID)
	rec.StepURL = rec.OpenURL
	return rec, nil
}

// GetUserQuestion loads one question by ID and automatically transitions expired pending rows to timed_out.
func (d *DB) GetUserQuestion(ctx context.Context, orgID, id string) (contract.UserQuestionRecord, error) {
	var rec contract.UserQuestionRecord
	nowUnix := time.Now().UTC().Unix()
	err := d.queryOrg(ctx, orgID, func(tx sqlExec) error {
		row := tx.QueryRowContext(ctx, d.rebind(`
			SELECT id, org_id, run_id, share_id, session_id, session_title,
			       harness, repo, hostname, user_email, status, title,
			       questions_json, answers_json, answered_by, answered_at,
			       created_at, created_unix, expires_at, expires_unix
			FROM user_questions
			WHERE org_id = ? AND id = ?`), orgID, id)
		var err error
		rec, err = scanUserQuestionRow(row)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrUserQuestionNotFound
			}
			return err
		}
		if rec.Status == contract.UserQuestionStatusPending && rec.ExpiresUnix > 0 && nowUnix >= rec.ExpiresUnix {
			rec.Status = contract.UserQuestionStatusTimedOut
			_, _ = tx.ExecContext(ctx, d.rebind(`
				UPDATE user_questions SET status = ?
				WHERE org_id = ? AND id = ? AND status = 'pending'`),
				rec.Status, orgID, id)
		}
		return nil
	})
	return rec, err
}

// ListLiveUserQuestions returns active pending questions for the org (visible in Live Widget & Overlay).
// Pure read-only query: expired rows are filtered by expires_unix rather than issuing a write-on-read UPDATE.
func (d *DB) ListLiveUserQuestions(ctx context.Context, orgID string, nowUnix int64) ([]contract.UserQuestionRecord, error) {
	if nowUnix <= 0 {
		nowUnix = time.Now().UTC().Unix()
	}
	var out []contract.UserQuestionRecord
	err := d.queryOrg(ctx, orgID, func(tx sqlExec) error {
		rows, err := tx.QueryContext(ctx, d.rebind(`
			SELECT id, org_id, run_id, share_id, session_id, session_title,
			       harness, repo, hostname, user_email, status, title,
			       questions_json, answers_json, answered_by, answered_at,
			       created_at, created_unix, expires_at, expires_unix
			FROM user_questions
			WHERE org_id = ? AND status = 'pending' AND (expires_unix = 0 OR expires_unix > ?)
			ORDER BY created_unix DESC
			LIMIT 50`), orgID, nowUnix)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			rec, err := scanUserQuestionRow(rows)
			if err != nil {
				return err
			}
			out = append(out, rec)
		}
		return rows.Err()
	})
	return out, err
}

// ListRunUserQuestions returns all questions (pending and answered) linked to runID in chronological order.
// Pure read-only query: expired pending rows are reflected as timed_out in memory without a write-on-read UPDATE.
func (d *DB) ListRunUserQuestions(ctx context.Context, orgID, runID string) ([]contract.UserQuestionRecord, error) {
	if strings.TrimSpace(orgID) == "" || strings.TrimSpace(runID) == "" {
		return nil, nil
	}
	nowUnix := time.Now().UTC().Unix()
	var out []contract.UserQuestionRecord
	err := d.queryOrg(ctx, orgID, func(tx sqlExec) error {
		rows, err := tx.QueryContext(ctx, d.rebind(`
			SELECT id, org_id, run_id, share_id, session_id, session_title,
			       harness, repo, hostname, user_email, status, title,
			       questions_json, answers_json, answered_by, answered_at,
			       created_at, created_unix, expires_at, expires_unix
			FROM user_questions
			WHERE org_id = ? AND run_id = ?
			ORDER BY created_unix ASC
			LIMIT 50`), orgID, runID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			rec, err := scanUserQuestionRow(rows)
			if err != nil {
				return err
			}
			if rec.Status == contract.UserQuestionStatusPending && rec.ExpiresUnix > 0 && nowUnix >= rec.ExpiresUnix {
				rec.Status = contract.UserQuestionStatusTimedOut
			}
			out = append(out, rec)
		}
		return rows.Err()
	})
	return out, err
}

// ResolveUserQuestion atomically answers or cancels a pending user question.
func (d *DB) ResolveUserQuestion(ctx context.Context, p Principal, id string, answers []contract.UserQuestionAnswer, cancel bool) (contract.UserQuestionRecord, error) {
	now := time.Now().UTC()
	ts := now.Format(time.RFC3339)
	nowUnix := now.Unix()
	var rec contract.UserQuestionRecord

	err := d.queryOrg(ctx, p.OrgID, func(tx sqlExec) error {
		row := tx.QueryRowContext(ctx, d.rebind(`
			SELECT id, org_id, run_id, share_id, session_id, session_title,
			       harness, repo, hostname, user_email, status, title,
			       questions_json, answers_json, answered_by, answered_at,
			       created_at, created_unix, expires_at, expires_unix
			FROM user_questions
			WHERE org_id = ? AND id = ?`), p.OrgID, id)
		var err error
		rec, err = scanUserQuestionRow(row)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrUserQuestionNotFound
			}
			return err
		}
		if rec.Status == contract.UserQuestionStatusPending && rec.ExpiresUnix > 0 && nowUnix >= rec.ExpiresUnix {
			rec.Status = contract.UserQuestionStatusTimedOut
			_, _ = tx.ExecContext(ctx, d.rebind(`
				UPDATE user_questions SET status = 'timed_out'
				WHERE org_id = ? AND id = ? AND status = 'pending'`), p.OrgID, id)
		}
		if rec.Status != contract.UserQuestionStatusPending {
			return ErrUserQuestionResolved
		}

		nextStatus := contract.UserQuestionStatusAnswered
		var normAnswers []contract.UserQuestionAnswer
		if cancel {
			nextStatus = contract.UserQuestionStatusCanceled
			normAnswers = []contract.UserQuestionAnswer{}
		} else {
			normAnswers, err = contract.NormalizeUserQuestionAnswers(rec.Questions, answers)
			if err != nil {
				return err
			}
		}
		aJSON, err := json.Marshal(normAnswers)
		if err != nil {
			return err
		}
		answeredBy := strings.ToLower(strings.TrimSpace(p.Email))
		if answeredBy == "" {
			answeredBy = "user"
		}
		res, err := tx.ExecContext(ctx, d.rebind(`
			UPDATE user_questions
			SET status = ?, answers_json = ?, answered_by = ?, answered_at = ?
			WHERE org_id = ? AND id = ? AND status = 'pending'`),
			nextStatus, string(aJSON), truncStr(answeredBy, 200), ts, p.OrgID, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrUserQuestionResolved
		}
		rec.Status = nextStatus
		rec.Answers = normAnswers
		rec.AnsweredBy = answeredBy
		rec.AnsweredAt = ts
		return nil
	})
	return rec, err
}

// ExpireUserQuestion atomically transitions a still-pending question to timed_out.
// If the user answered or canceled concurrently, it returns the latest resolved record with transitioned=false.
func (d *DB) ExpireUserQuestion(ctx context.Context, orgID, id string) (contract.UserQuestionRecord, bool, error) {
	var transitioned bool
	err := d.queryOrg(ctx, orgID, func(tx sqlExec) error {
		res, err := tx.ExecContext(ctx, d.rebind(`
			UPDATE user_questions
			SET status = 'timed_out'
			WHERE org_id = ? AND id = ? AND status = 'pending'`), orgID, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			transitioned = true
		}
		return nil
	})
	if err != nil {
		return contract.UserQuestionRecord{}, false, err
	}
	rec, err := d.GetUserQuestion(ctx, orgID, id)
	if err != nil {
		return contract.UserQuestionRecord{}, false, err
	}
	return rec, transitioned, nil
}

// PruneOldUserQuestions deletes resolved or expired interactive questions older
// than cutoffUnix for orgID so the user_questions table stays bounded.
func (d *DB) PruneOldUserQuestions(ctx context.Context, orgID string, cutoffUnix int64) (int64, error) {
	if d == nil || strings.TrimSpace(orgID) == "" || cutoffUnix <= 0 {
		return 0, nil
	}
	nowUnix := time.Now().UTC().Unix()
	var deleted int64
	err := d.queryOrg(ctx, orgID, func(tx sqlExec) error {
		res, err := tx.ExecContext(ctx, d.rebind(`
			DELETE FROM user_questions
			WHERE org_id = ?
			  AND created_unix > 0
			  AND created_unix < ?
			  AND (status <> 'pending' OR (expires_unix > 0 AND expires_unix <= ?))`),
			orgID, cutoffUnix, nowUnix)
		if err != nil {
			return err
		}
		deleted, _ = res.RowsAffected()
		return nil
	})
	return deleted, err
}

// UserAskIn23stepEnabled reports whether email has opted in to ask_user_in_23step in orgID.
func (d *DB) UserAskIn23stepEnabled(ctx context.Context, orgID, email string) bool {
	if d == nil || strings.TrimSpace(orgID) == "" || strings.TrimSpace(email) == "" {
		return false
	}
	prefs, err := d.MemberNotifications(ctx, orgID, email)
	if err != nil {
		return false
	}
	return prefs.AskIn23step
}

// UserAskIn23stepTimeoutSeconds returns the user's configured ask_user_in_23step
// wait timeout in seconds, defaulting to contract.DefaultUserQuestionWaitSeconds.
func (d *DB) UserAskIn23stepTimeoutSeconds(ctx context.Context, orgID, email string) int {
	if d == nil || strings.TrimSpace(orgID) == "" || strings.TrimSpace(email) == "" {
		return contract.DefaultUserQuestionWaitSeconds
	}
	prefs, err := d.MemberNotifications(ctx, orgID, email)
	if err != nil || !prefs.HasAskIn23stepTimeoutSec || prefs.AskIn23stepTimeoutSec <= 0 {
		return contract.DefaultUserQuestionWaitSeconds
	}
	return contract.ClampUserQuestionPrefTimeoutSeconds(prefs.AskIn23stepTimeoutSec)
}
