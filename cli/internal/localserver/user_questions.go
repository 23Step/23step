package localserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
)

const localUserQuestionsDDL = `
CREATE TABLE IF NOT EXISTS user_questions (
	id TEXT PRIMARY KEY,
	run_id TEXT NOT NULL DEFAULT '',
	session_id TEXT NOT NULL DEFAULT '',
	session_title TEXT NOT NULL DEFAULT '',
	harness TEXT NOT NULL DEFAULT '',
	repo TEXT NOT NULL DEFAULT '',
	hostname TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT 'pending',
	title TEXT NOT NULL DEFAULT '',
	questions_json TEXT NOT NULL DEFAULT '[]',
	answers_json TEXT NOT NULL DEFAULT '[]',
	answered_by TEXT NOT NULL DEFAULT '',
	answered_at TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	created_unix INTEGER NOT NULL DEFAULT 0,
	expires_at TEXT NOT NULL DEFAULT '',
	expires_unix INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_user_questions_live ON user_questions(status, created_unix DESC);
CREATE INDEX IF NOT EXISTS idx_user_questions_run ON user_questions(run_id, created_unix ASC);
`

var ErrQuestionResolved = errors.New("question is no longer pending")

func localQuestionOpenURL(runID string) string {
	if r := strings.TrimSpace(runID); r != "" {
		return "/s/" + r
	}
	return ""
}

// CreateUserQuestion inserts a pending interactive question in the local SQLite store.
func (st *Store) CreateUserQuestion(ctx context.Context, rec contract.UserQuestionRecord) (contract.UserQuestionRecord, error) {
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
	rec.ShareID = rec.RunID
	rec.OpenURL = localQuestionOpenURL(rec.RunID)
	rec.StepURL = rec.OpenURL

	_, err = st.db.ExecContext(ctx, `
		INSERT INTO user_questions (
			id, run_id, session_id, session_title, harness, repo, hostname,
			status, title, questions_json, answers_json, answered_by, answered_at,
			created_at, created_unix, expires_at, expires_unix
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', '', ?, ?, ?, ?)`,
		rec.ID, rec.RunID, rec.SessionID, rec.SessionTitle, rec.Harness, rec.Repo, rec.Hostname,
		rec.Status, rec.Title, string(qJSON), string(aJSON),
		rec.CreatedAt, rec.CreatedUnix, rec.ExpiresAt, rec.ExpiresUnix)
	return rec, err
}

func scanLocalUserQuestionRow(scanner interface{ Scan(...any) error }) (contract.UserQuestionRecord, error) {
	var (
		rec   contract.UserQuestionRecord
		qJSON string
		aJSON string
	)
	if err := scanner.Scan(
		&rec.ID, &rec.RunID, &rec.SessionID, &rec.SessionTitle, &rec.Harness, &rec.Repo, &rec.Hostname,
		&rec.Status, &rec.Title, &qJSON, &aJSON, &rec.AnsweredBy, &rec.AnsweredAt,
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
	rec.ShareID = rec.RunID
	rec.OpenURL = localQuestionOpenURL(rec.RunID)
	rec.StepURL = rec.OpenURL
	return rec, nil
}

// GetUserQuestion loads one local question by ID, expiring overdue pending rows.
func (st *Store) GetUserQuestion(ctx context.Context, id string) (contract.UserQuestionRecord, error) {
	nowUnix := time.Now().UTC().Unix()
	row := st.db.QueryRowContext(ctx, `
		SELECT id, run_id, session_id, session_title, harness, repo, hostname,
		       status, title, questions_json, answers_json, answered_by, answered_at,
		       created_at, created_unix, expires_at, expires_unix
		FROM user_questions WHERE id = ?`, id)
	rec, err := scanLocalUserQuestionRow(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return contract.UserQuestionRecord{}, ErrNotFound
		}
		return contract.UserQuestionRecord{}, err
	}
	if rec.Status == contract.UserQuestionStatusPending && rec.ExpiresUnix > 0 && nowUnix >= rec.ExpiresUnix {
		rec.Status = contract.UserQuestionStatusTimedOut
		_, _ = st.db.ExecContext(ctx, `UPDATE user_questions SET status = 'timed_out' WHERE id = ? AND status = 'pending'`, id)
	}
	return rec, nil
}

// ListLiveUserQuestions returns pending local questions for the Live Widget & Overlay.
// Pure read-only query to avoid SQLite write-lock contention on hot live snapshot reads.
func (st *Store) ListLiveUserQuestions(ctx context.Context, nowUnix int64) []contract.UserQuestionRecord {
	if nowUnix <= 0 {
		nowUnix = time.Now().UTC().Unix()
	}
	rows, err := st.db.QueryContext(ctx, `
		SELECT id, run_id, session_id, session_title, harness, repo, hostname,
		       status, title, questions_json, answers_json, answered_by, answered_at,
		       created_at, created_unix, expires_at, expires_unix
		FROM user_questions
		WHERE status = 'pending' AND (expires_unix = 0 OR expires_unix > ?)
		ORDER BY created_unix DESC
		LIMIT 50`, nowUnix)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []contract.UserQuestionRecord
	for rows.Next() {
		rec, err := scanLocalUserQuestionRow(rows)
		if err == nil {
			out = append(out, rec)
		}
	}
	return out
}

// ListRunUserQuestions returns all questions linked to a local run.
func (st *Store) ListRunUserQuestions(ctx context.Context, runID string) []contract.UserQuestionRecord {
	if strings.TrimSpace(runID) == "" {
		return nil
	}
	nowUnix := time.Now().UTC().Unix()
	rows, err := st.db.QueryContext(ctx, `
		SELECT id, run_id, session_id, session_title, harness, repo, hostname,
		       status, title, questions_json, answers_json, answered_by, answered_at,
		       created_at, created_unix, expires_at, expires_unix
		FROM user_questions
		WHERE run_id = ?
		ORDER BY created_unix ASC
		LIMIT 50`, runID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []contract.UserQuestionRecord
	for rows.Next() {
		rec, err := scanLocalUserQuestionRow(rows)
		if err == nil {
			if rec.Status == contract.UserQuestionStatusPending && rec.ExpiresUnix > 0 && nowUnix >= rec.ExpiresUnix {
				rec.Status = contract.UserQuestionStatusTimedOut
			}
			out = append(out, rec)
		}
	}
	return out
}

// ResolveUserQuestion atomically answers or cancels a pending local question.
func (st *Store) ResolveUserQuestion(ctx context.Context, id string, answers []contract.UserQuestionAnswer, cancel bool, answeredBy string) (contract.UserQuestionRecord, error) {
	rec, err := st.GetUserQuestion(ctx, id)
	if err != nil {
		return contract.UserQuestionRecord{}, err
	}
	if rec.Status != contract.UserQuestionStatusPending {
		return rec, ErrQuestionResolved
	}
	nextStatus := contract.UserQuestionStatusAnswered
	var normAnswers []contract.UserQuestionAnswer
	if cancel {
		nextStatus = contract.UserQuestionStatusCanceled
		normAnswers = []contract.UserQuestionAnswer{}
	} else {
		normAnswers, err = contract.NormalizeUserQuestionAnswers(rec.Questions, answers)
		if err != nil {
			return contract.UserQuestionRecord{}, err
		}
	}
	aJSON, err := json.Marshal(normAnswers)
	if err != nil {
		return contract.UserQuestionRecord{}, err
	}
	if strings.TrimSpace(answeredBy) == "" {
		answeredBy = "local"
	}
	ts := time.Now().UTC().Format(time.RFC3339)
	res, err := st.db.ExecContext(ctx, `
		UPDATE user_questions
		SET status = ?, answers_json = ?, answered_by = ?, answered_at = ?
		WHERE id = ? AND status = 'pending'`,
		nextStatus, string(aJSON), answeredBy, ts, id)
	if err != nil {
		return contract.UserQuestionRecord{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return rec, ErrQuestionResolved
	}
	rec.Status = nextStatus
	rec.Answers = normAnswers
	rec.AnsweredBy = answeredBy
	rec.AnsweredAt = ts
	return rec, nil
}

// ExpireUserQuestion atomically transitions a still-pending local question to timed_out.
// If the user answered or canceled concurrently, it returns the latest resolved record with transitioned=false.
func (st *Store) ExpireUserQuestion(ctx context.Context, id string) (contract.UserQuestionRecord, bool, error) {
	res, err := st.db.ExecContext(ctx, `
		UPDATE user_questions
		SET status = 'timed_out'
		WHERE id = ? AND status = 'pending'`, id)
	if err != nil {
		return contract.UserQuestionRecord{}, false, err
	}
	n, _ := res.RowsAffected()
	rec, err := st.GetUserQuestion(ctx, id)
	if err != nil {
		return contract.UserQuestionRecord{}, false, err
	}
	return rec, n > 0, nil
}

// Local HTTP handlers for GET /api/questions, GET /api/questions/{id}, POST /api/questions/{id}/answer.
func (s *Server) registerLocalQuestionRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/questions", s.handleLocalListQuestions)
	mux.HandleFunc("GET /api/questions/{id}", s.handleLocalGetQuestion)
	mux.HandleFunc("POST /api/questions/{id}/answer", s.handleLocalAnswerQuestion)
}

func (s *Server) handleLocalListQuestions(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	runID := strings.TrimSpace(r.URL.Query().Get("run_id"))
	var items []contract.UserQuestionRecord
	if runID != "" {
		items = s.store.ListRunUserQuestions(r.Context(), runID)
	} else {
		items = s.store.ListLiveUserQuestions(r.Context(), time.Now().UTC().Unix())
	}
	if items == nil {
		items = []contract.UserQuestionRecord{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"questions": items})
}

func (s *Server) handleLocalGetQuestion(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if !contract.ValidUserQuestionID(id) {
		writeJSONErr(w, http.StatusNotFound, "question not found")
		return
	}
	rec, err := s.store.GetUserQuestion(r.Context(), id)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			writeJSONErr(w, http.StatusNotFound, "question not found")
			return
		}
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

func (s *Server) handleLocalAnswerQuestion(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if !contract.ValidUserQuestionID(id) {
		writeJSONErr(w, http.StatusNotFound, "question not found")
		return
	}
	var req struct {
		Answers []contract.UserQuestionAnswer `json:"answers"`
		Cancel  bool                          `json:"cancel"`
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	if err != nil {
		writeJSONErr(w, http.StatusBadRequest, "failed to read request body")
		return
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		writeJSONErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	rec, err := s.store.ResolveUserQuestion(r.Context(), id, req.Answers, req.Cancel, "local")
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			writeJSONErr(w, http.StatusNotFound, "question not found")
			return
		}
		if errors.Is(err, ErrQuestionResolved) {
			writeJSONErr(w, http.StatusConflict, err.Error())
			return
		}
		writeJSONErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.notifyLocalQuestionWaiters(rec.ID)
	s.hub.notifyReason("user_question_answered")
	writeJSON(w, http.StatusOK, rec)
}

func (s *Server) registerLocalQuestionWaiter(id string) (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	s.uqWaitMu.Lock()
	if s.uqWaiters == nil {
		s.uqWaiters = map[string]map[chan struct{}]struct{}{}
	}
	if s.uqWaiters[id] == nil {
		s.uqWaiters[id] = map[chan struct{}]struct{}{}
	}
	s.uqWaiters[id][ch] = struct{}{}
	s.uqWaitMu.Unlock()
	return ch, func() {
		s.uqWaitMu.Lock()
		if set := s.uqWaiters[id]; set != nil {
			delete(set, ch)
			if len(set) == 0 {
				delete(s.uqWaiters, id)
			}
		}
		s.uqWaitMu.Unlock()
	}
}

func (s *Server) notifyLocalQuestionWaiters(id string) {
	s.uqWaitMu.Lock()
	set := s.uqWaiters[id]
	for ch := range set {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	s.uqWaitMu.Unlock()
}

func localMCPRequestHasAskOptIn(r *http.Request) bool {
	if r == nil {
		return false
	}
	for _, h := range []string{r.Header.Get("X-23step-Ask"), r.Header.Get("X-Step23-Ask")} {
		switch strings.ToLower(strings.TrimSpace(h)) {
		case "1", "true", "yes", "on":
			return true
		}
	}
	if r.URL != nil {
		q := r.URL.Query()
		for _, k := range []string{"ask", "ask_in_23step", "ask_user"} {
			switch strings.ToLower(strings.TrimSpace(q.Get(k))) {
			case "1", "true", "yes", "on":
				return true
			}
		}
	}
	return false
}

func parseLocalMCPAskWait(params json.RawMessage, defaultSec int) (time.Duration, bool) {
	var in struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}
	if len(params) == 0 || json.Unmarshal(params, &in) != nil {
		return 0, false
	}
	if in.Name != "ask_user_in_23step" {
		return 0, false
	}
	sec := defaultSec
	if sec <= 0 {
		sec = contract.DefaultUserQuestionWaitSeconds
	}
	if in.Arguments != nil {
		for _, k := range []string{"timeout_seconds", "wait_seconds"} {
			if raw, ok := in.Arguments[k]; ok {
				switch v := raw.(type) {
				case float64:
					sec = int(v)
				case int:
					sec = v
				}
				break
			}
		}
	}
	if sec < contract.MinUserQuestionWaitSeconds {
		sec = contract.MinUserQuestionWaitSeconds
	}
	if sec > contract.MaxUserQuestionWaitSeconds {
		sec = contract.MaxUserQuestionWaitSeconds
	}
	return time.Duration(sec) * time.Second, true
}

func localMCPAskUserToolDef() map[string]any {
	return map[string]any{
		"name":        "ask_user_in_23step",
		"description": "Ask the user one or more questions directly in the 23step Web UI and Desktop Overlay and wait for their clicked selection or custom answer (opt-in). If dismissed or timed out, closes the card and returns fallback_to_harness=true so you can immediately re-ask in the user's harness. Supports resuming a pending question via question_id when keep_pending=true.",
		"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": false},
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"title": map[string]any{"type": "string", "description": "Optional short heading for the question card."},
				"questions": map[string]any{
					"type":        "array",
					"description": "One or more questions to display in 23step UI / Overlay.",
					"items": map[string]any{
						"type":     "object",
						"required": []string{"question"},
						"properties": map[string]any{
							"id":           map[string]any{"type": "string", "description": "Optional stable question ID (defaults to q1, q2, ...)."},
							"header":       map[string]any{"type": "string", "description": "Optional short category/header pill."},
							"question":     map[string]any{"type": "string", "description": "The question to ask the user."},
							"options":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional selectable choices shown as clickable buttons."},
							"multi_select": map[string]any{"type": "boolean", "description": "Allow selecting multiple options (default false)."},
							"allow_other":  map[string]any{"type": "boolean", "description": "Allow typing a custom free-text response (default true)."},
							"placeholder":  map[string]any{"type": "string", "description": "Optional placeholder text for custom free-text input."},
						},
					},
				},
				"question":        map[string]any{"type": "string", "description": "Shorthand for a single question when questions[] is omitted."},
				"options":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Shorthand choices for a single question."},
				"multi_select":    map[string]any{"type": "boolean", "description": "Shorthand multi_select for a single question."},
				"allow_other":     map[string]any{"type": "boolean", "description": "Shorthand allow_other for a single question (default true)."},
				"run_id":          map[string]any{"type": "string", "description": "Optional active local run ID or /s/<id> URL to link this question to."},
				"session_id":      map[string]any{"type": "string", "description": "Optional active session ID."},
				"question_id":     map[string]any{"type": "string", "description": "Resume waiting on an existing pending question ID instead of creating a new one."},
				"timeout_seconds": map[string]any{"type": "integer", "minimum": contract.MinUserQuestionWaitSeconds, "maximum": contract.MaxUserQuestionWaitSeconds, "description": "Seconds to wait for the user's answer in 23step UI before closing and falling back to the harness (defaults to the user's Settings timeout, 60s by default)."},
				"keep_pending":    map[string]any{"type": "boolean", "description": "Keep the question open in 23step UI on timeout instead of closing it for harness fallback (default false)."},
			},
		},
	}
}

func (s *Server) mcpAskUserIn23step(ctx context.Context, baseURL string, args map[string]any) (localMCPToolResult, error) {
	waitSec := s.localAskIn23stepTimeoutSeconds(ctx)
	if _, ok := args["timeout_seconds"]; ok {
		waitSec = mcpIntArg(args, "timeout_seconds", waitSec)
	} else if _, ok := args["wait_seconds"]; ok {
		waitSec = mcpIntArg(args, "wait_seconds", waitSec)
	}
	if waitSec < contract.MinUserQuestionWaitSeconds {
		waitSec = contract.MinUserQuestionWaitSeconds
	}
	if waitSec > contract.MaxUserQuestionWaitSeconds {
		waitSec = contract.MaxUserQuestionWaitSeconds
	}
	waitDur := time.Duration(waitSec) * time.Second
	keepPending := mcpBoolArg(args, "keep_pending") || mcpBoolArg(args, "keep_pending_on_timeout")

	var (
		rec contract.UserQuestionRecord
		err error
	)
	resumeID := strings.TrimSpace(mcpStrArg(args, "question_id"))
	if resumeID != "" {
		if !contract.ValidUserQuestionID(resumeID) {
			return localMCPToolError("invalid question_id"), nil
		}
		rec, err = s.store.GetUserQuestion(ctx, resumeID)
		if err != nil {
			return localMCPToolResult{}, err
		}
	} else {
		title, items, perr := contract.ParseUserQuestionArgs(args)
		if perr != nil {
			return localMCPToolError(perr.Error()), nil
		}
		var linkedRun RunRecord
		hasRun := false
		if rawRef := mcpFirstArgStr(args, "run_id", "run", "step_id", "step"); rawRef != "" {
			ref := parseLocalMCPRef(rawRef)
			if ref.RunID != "" {
				if r, rerr := s.store.GetRun(ctx, ref.RunID); rerr == nil {
					linkedRun = r
					hasRun = true
				}
			}
		}
		if !hasRun {
			if openRuns, oerr := s.store.ListRuns(ctx, ListFilter{Status: "running", Limit: 5}); oerr == nil && len(openRuns) > 0 {
				reqSID := strings.TrimSpace(mcpStrArg(args, "session_id"))
				for _, r := range openRuns {
					if reqSID != "" && r.SessionID == reqSID {
						linkedRun = r
						hasRun = true
						break
					}
				}
				if !hasRun {
					linkedRun = openRuns[0]
					hasRun = true
				}
			}
		}

		now := time.Now().UTC()
		expSec := waitSec + 15
		if keepPending {
			expSec = contract.DefaultUserQuestionExpirySeconds
			if waitSec+120 > expSec {
				expSec = waitSec + 120
			}
		}
		expAt := now.Add(time.Duration(expSec) * time.Second)
		inRec := contract.UserQuestionRecord{
			ID:          contract.NewUserQuestionID(),
			SessionID:   strings.TrimSpace(mcpStrArg(args, "session_id")),
			Status:      contract.UserQuestionStatusPending,
			Title:       title,
			Questions:   items,
			CreatedAt:   now.Format(time.RFC3339),
			CreatedUnix: now.Unix(),
			ExpiresAt:   expAt.Format(time.RFC3339),
			ExpiresUnix: expAt.Unix(),
		}
		if hasRun {
			inRec.RunID = linkedRun.ID
			inRec.ShareID = linkedRun.ID
			if inRec.SessionID == "" {
				inRec.SessionID = linkedRun.SessionID
			}
			inRec.SessionTitle = linkedRun.SessionTitle
			inRec.Harness = linkedRun.Harness
			inRec.Repo = linkedRun.GitRepo
			inRec.Hostname = linkedRun.Hostname
		}
		rec, err = s.store.CreateUserQuestion(ctx, inRec)
		if err != nil {
			return localMCPToolResult{}, err
		}
		s.hub.notifyReason("user_question_created")
	}

	if rec.Status == contract.UserQuestionStatusPending {
		ch, unsub := s.registerLocalQuestionWaiter(rec.ID)
		defer unsub()
		waitCtx, cancel := context.WithTimeout(ctx, waitDur)
		defer cancel()
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()

	waitLoop:
		for {
			latest, gerr := s.store.GetUserQuestion(waitCtx, rec.ID)
			if gerr == nil {
				rec = latest
				if rec.Status != contract.UserQuestionStatusPending {
					break waitLoop
				}
			}
			select {
			case <-waitCtx.Done():
				break waitLoop
			case <-ch:
			case <-ticker.C:
			}
		}
	}

	if rec.Status == contract.UserQuestionStatusPending && !keepPending {
		expCtx, expCancel := context.WithTimeout(context.Background(), 3*time.Second)
		latest, transitioned, eerr := s.store.ExpireUserQuestion(expCtx, rec.ID)
		expCancel()
		if eerr == nil {
			rec = latest
			if transitioned {
				s.hub.notifyReason("user_question_answered")
			}
		}
	}

	answerURL := strings.TrimRight(baseURL, "/") + "/app/runs"
	if rec.OpenURL != "" {
		answerURL = strings.TrimRight(baseURL, "/") + rec.OpenURL
	}
	structured := map[string]any{
		"question_id": rec.ID,
		"status":      rec.Status,
		"run_id":      rec.RunID,
		"session_id":  rec.SessionID,
		"answer_url":  answerURL,
		"questions":   rec.Questions,
	}

	switch rec.Status {
	case contract.UserQuestionStatusAnswered:
		structured["answered_by"] = rec.AnsweredBy
		structured["answered_at"] = rec.AnsweredAt
		structured["answers"] = rec.Answers
		body := contract.FormatUserQuestionAnswerText(rec)
		return localMCPToolResult{
			Content: []any{map[string]any{
				"type": "text",
				"text": "User answered in 23step UI:\n" + s.mcpFenceStr("uq:"+rec.ID, body),
			}},
			StructuredContent: structured,
		}, nil
	case contract.UserQuestionStatusCanceled:
		structured["answered_by"] = rec.AnsweredBy
		structured["answered_at"] = rec.AnsweredAt
		structured["fallback_to_harness"] = true
		structured["fallback_reason"] = "dismissed"
		return localMCPToolResult{
			Content: []any{map[string]any{
				"type": "text",
				"text": contract.FormatUserQuestionFallbackText(rec, "dismissed"),
			}},
			StructuredContent: structured,
		}, nil
	case contract.UserQuestionStatusTimedOut:
		structured["fallback_to_harness"] = true
		structured["fallback_reason"] = "timeout"
		return localMCPToolResult{
			Content: []any{map[string]any{
				"type": "text",
				"text": contract.FormatUserQuestionFallbackText(rec, "timeout"),
			}},
			StructuredContent: structured,
		}, nil
	default:
		return localMCPToolResult{
			Content: []any{map[string]any{
				"type": "text",
				"text": "Still waiting for user answer in 23step UI (" + answerURL + "). Call ask_user_in_23step(question_id=\"" + rec.ID + "\") to keep waiting without re-posting the question, or re-ask directly in your harness.",
			}},
			StructuredContent: structured,
		}, nil
	}
}
