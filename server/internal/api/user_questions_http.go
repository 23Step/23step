package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func (s *Server) registerUserQuestionRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/questions", s.listUserQuestions)
	mux.HandleFunc("GET /api/questions/{id}", s.getUserQuestion)
	mux.HandleFunc("POST /api/questions/{id}/answer", s.answerUserQuestion)
}

func (s *Server) canViewUserQuestion(ctx context.Context, p tenant.Principal, q contract.UserQuestionRecord) bool {
	if p.OrgID == "" || (q.OrgID != "" && q.OrgID != p.OrgID) {
		return false
	}
	if strings.TrimSpace(q.UserEmail) == "" {
		return true
	}
	callerEmail := strings.TrimSpace(p.Email)
	if callerEmail == "" && !p.Session && s.accounts != nil {
		if org, err := s.cachedOrg(ctx, p.OrgID, time.Now().UTC()); err == nil {
			callerEmail = strings.TrimSpace(org.OwnerEmail)
		}
	}
	if callerEmail != "" && strings.EqualFold(q.UserEmail, callerEmail) {
		return true
	}
	return callerEmail != "" && s.accounts != nil && s.accounts.CanManageOrg(ctx, p.OrgID, callerEmail)
}

func (s *Server) collectLiveUserQuestions(ctx context.Context, p tenant.Principal, now time.Time) []contract.UserQuestionRecord {
	if s == nil || s.accounts == nil || p.OrgID == "" {
		return nil
	}
	var (
		items []contract.UserQuestionRecord
		hit   bool
		seq   uint64
	)
	if s.runCache != nil {
		seq = s.runCache.currentLiveGen(p.OrgID)
		items, hit = s.runCache.getLiveUserQuestions(p.OrgID, seq, now)
	}
	if !hit {
		var err error
		items, err = s.accounts.ListLiveUserQuestions(ctx, p.OrgID, now.Unix())
		if err != nil {
			return nil
		}
		if s.runCache != nil {
			s.runCache.putLiveUserQuestions(p.OrgID, items, seq, now)
		}
	}
	if len(items) == 0 {
		return nil
	}
	callerEmail := strings.TrimSpace(p.Email)
	if callerEmail == "" && !p.Session {
		if org, err := s.cachedOrg(ctx, p.OrgID, now); err == nil {
			callerEmail = strings.TrimSpace(org.OwnerEmail)
		}
	}
	nowUnix := now.Unix()
	out := make([]contract.UserQuestionRecord, 0, len(items))
	for _, q := range items {
		if q.Status != contract.UserQuestionStatusPending {
			continue
		}
		if q.ExpiresUnix > 0 && nowUnix >= q.ExpiresUnix {
			continue
		}
		// Only push a user's own pending questions (or ownerless key questions) to their live overlay.
		if q.UserEmail != "" && callerEmail != "" && !strings.EqualFold(q.UserEmail, callerEmail) {
			continue
		}
		out = append(out, q)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func decorateLiveAgentsWithUserQuestions(agents []LiveAgent, questions []contract.UserQuestionRecord) []LiveAgent {
	if len(agents) == 0 || len(questions) == 0 {
		return agents
	}
	byRun := make(map[string]contract.UserQuestionRecord, len(questions))
	for _, q := range questions {
		if q.Status == contract.UserQuestionStatusPending && q.RunID != "" {
			if _, exists := byRun[q.RunID]; !exists {
				byRun[q.RunID] = q
			}
		}
	}
	if len(byRun) == 0 {
		return agents
	}
	for i := range agents {
		q, ok := byRun[agents[i].RunID]
		if !ok {
			continue
		}
		summary := contract.SummarizeUserQuestion(q)
		agents[i].Status = contract.StepStatusWaitingForUser
		agents[i].StatusLabel = contract.FormatStepStatusLabel(contract.StepStatusWaitingForUser)
		if summary != "" {
			agents[i].StatusDetail = summary
			agents[i].Activity = summary
			agents[i].ActivityFull = summary
		}
		agents[i].Stage = contract.StepStatusWaitingForUser
		agents[i].StageLabel = "Waiting for user"
		agents[i].StageColor = "#ef4444"
	}
	return agents
}

func (s *Server) listUserQuestions(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireWatchtowerRead(w, r)
	if !ok {
		return
	}
	runID := strings.TrimSpace(r.URL.Query().Get("run_id"))
	var items []contract.UserQuestionRecord
	var err error
	if runID != "" {
		items, err = s.accounts.ListRunUserQuestions(r.Context(), p.OrgID, runID)
	} else {
		items, err = s.accounts.ListLiveUserQuestions(r.Context(), p.OrgID, time.Now().UTC().Unix())
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	visible := make([]contract.UserQuestionRecord, 0, len(items))
	for _, q := range items {
		if s.canViewUserQuestion(r.Context(), p, q) {
			visible = append(visible, q)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"questions": visible})
}

func (s *Server) getUserQuestion(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireWatchtowerRead(w, r)
	if !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if !contract.ValidUserQuestionID(id) {
		writeErr(w, http.StatusNotFound, "question not found")
		return
	}
	rec, err := s.accounts.GetUserQuestion(r.Context(), p.OrgID, id)
	if err != nil {
		if errors.Is(err, tenant.ErrUserQuestionNotFound) {
			writeErr(w, http.StatusNotFound, "question not found")
			return
		}
		s.fail(w, err)
		return
	}
	if !s.canViewUserQuestion(r.Context(), p, rec) {
		writeErr(w, http.StatusNotFound, "question not found")
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

func (s *Server) answerUserQuestion(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireWatchtowerRead(w, r)
	if !ok {
		return
	}
	if !p.Session && !p.Has(tenant.ScopeWrite) {
		writeErr(w, http.StatusForbidden, "runs:write scope required")
		return
	}
	if p.Session {
		tok := strings.TrimSpace(r.Header.Get("X-CSRF-Token"))
		if tok != "" {
			if !s.csrfOK(p.Email, tok) {
				writeErr(w, http.StatusForbidden, "invalid csrf")
				return
			}
		} else if !sameSiteLogout(r) {
			writeErr(w, http.StatusForbidden, "cross-site request rejected")
			return
		}
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if !contract.ValidUserQuestionID(id) {
		writeErr(w, http.StatusNotFound, "question not found")
		return
	}
	var req struct {
		Answers []contract.UserQuestionAnswer `json:"answers"`
		Cancel  bool                          `json:"cancel"`
	}
	if err := readLimitedJSON(r, 64*1024, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	existing, err := s.accounts.GetUserQuestion(r.Context(), p.OrgID, id)
	if err != nil {
		if errors.Is(err, tenant.ErrUserQuestionNotFound) {
			writeErr(w, http.StatusNotFound, "question not found")
			return
		}
		s.fail(w, err)
		return
	}
	if !s.canViewUserQuestion(r.Context(), p, existing) {
		writeErr(w, http.StatusForbidden, "only the question owner or an org admin can answer this question")
		return
	}
	rec, err := s.accounts.ResolveUserQuestion(r.Context(), p, id, req.Answers, req.Cancel)
	if err != nil {
		if errors.Is(err, tenant.ErrUserQuestionNotFound) {
			writeErr(w, http.StatusNotFound, "question not found")
			return
		}
		if errors.Is(err, tenant.ErrUserQuestionResolved) {
			writeErr(w, http.StatusConflict, err.Error())
			return
		}
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.notifyLiveTarget(p.OrgID, "user_question_answered", rec.RunID, rec.ID)
	writeJSON(w, http.StatusOK, rec)
}
