package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

const (
	freeRetentionReason    = "Free plans keep screenshots for 14 days and step text for 30 days. Upgrade to a paid plan to change retention."
	signInRetentionReason  = "Sign in as the step owner to change retention."
	notOwnerRetentionReason = "Only the step owner can change retention."
)

func (s *Server) stepRetentionAccess(ctx context.Context, org tenant.Org, orgID, email string, manage bool) (bool, string) {
	if !org.Paid() {
		return false, freeRetentionReason
	}
	canEdit := manage || (email != "" && orgID != "" && s.accounts != nil && s.accounts.IsMember(ctx, orgID, email) && s.accounts.CanManageOrg(ctx, orgID, email))
	if canEdit {
		return true, ""
	}
	if email == "" {
		return false, signInRetentionReason
	}
	return false, notOwnerRetentionReason
}

func (s *Server) patchStep(w http.ResponseWriter, r *http.Request) {
	share, err := s.shareByID(r.Context(), r.PathValue("id"))
	if err != nil {
		if errors.Is(err, errNotFound) {
			writeErr(w, http.StatusNotFound, "not found")
			return
		}
		s.fail(w, err)
		return
	}
	email, _, _, manage := s.access(r.Context(), r, share)
	if email == "" {
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return
	}
	var body struct {
		Visibility      string `json:"visibility"`
		Discoverability string `json:"discoverability"`
		ApplyToSession  bool   `json:"apply_to_session"`
		RetentionMode   string `json:"retention_mode"`
		RetentionDays   *int   `json:"retention_days"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<12)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	retMode := strings.TrimSpace(body.RetentionMode)
	if retMode == "" && body.RetentionDays != nil {
		retMode = contract.RetentionModeDays
	}
	hasAccessUpdate := body.Visibility != "" || body.Discoverability != ""
	hasRetentionUpdate := retMode != ""
	if !hasAccessUpdate && !hasRetentionUpdate {
		writeErr(w, http.StatusBadRequest, "visibility, discoverability, or retention_mode is required")
		return
	}
	if hasAccessUpdate && !manage {
		writeErr(w, http.StatusForbidden, "forbidden")
		return
	}
	if body.Visibility != "" && !contract.ValidVisibility(body.Visibility) {
		writeErr(w, http.StatusBadRequest, "visibility must be private, squad, team, org, or public")
		return
	}
	if body.Discoverability != "" && !contract.ValidDiscoverability(body.Discoverability) {
		writeErr(w, http.StatusBadRequest, "discoverability must be hidden, squad, team, or org")
		return
	}
	share = s.effectiveShare(r.Context(), share)
	caller := s.caller(r)
	runOrgID := s.resolveShareOrg(r.Context(), r, share.RunID)
	if runOrgID != "" && caller.OrgID != runOrgID && s.accounts.IsMember(r.Context(), runOrgID, email) {
		caller.OrgID = runOrgID
	}
	if caller.Email == "" {
		caller.Email = email
	}
	if hasRetentionUpdate {
		hasWriteScope := caller.Session || caller.Has(tenant.ScopeWrite)
		canEditRet := hasWriteScope && (manage || (caller.OrgID != "" && s.accounts.IsMember(r.Context(), caller.OrgID, email) && s.accounts.CanManageOrg(r.Context(), caller.OrgID, email)))
		if !canEditRet {
			writeErr(w, http.StatusForbidden, "forbidden")
			return
		}
		org, err := s.accounts.Org(r.Context(), caller.OrgID)
		if err != nil {
			if errors.Is(err, tenant.ErrNotFound) {
				writeErr(w, http.StatusNotFound, "not found")
				return
			}
			s.fail(w, err)
			return
		}
		if !org.Paid() {
			writeErr(w, http.StatusForbidden, "free plans cannot change retention")
			return
		}
		_, maxRetDays, _, allowForever := org.PlanRetentionLimits()
		switch retMode {
		case contract.RetentionModeDefault:
		case contract.RetentionModeForever:
			if !allowForever {
				writeErr(w, http.StatusBadRequest, fmt.Sprintf("plan %s allows retention up to %d days; upgrade to Enterprise for 365+ days or forever", org.PlanDisplayName(), maxRetDays))
				return
			}
		case contract.RetentionModeDays:
			if body.RetentionDays == nil || *body.RetentionDays < tenant.RetentionMin || *body.RetentionDays > maxRetDays {
				writeErr(w, http.StatusBadRequest, fmt.Sprintf("plan %s allows retention from %d to %d days", org.PlanDisplayName(), tenant.RetentionMin, maxRetDays))
				return
			}
		default:
			writeErr(w, http.StatusBadRequest, "retention_mode must be default, days, or forever")
			return
		}
	}

	var run tenant.RunMeta
	var appliedSessionID string
	var updatedRunCount int
	if hasAccessUpdate {
		if body.ApplyToSession {
			updatedRuns, rootSessionID, serr := s.accounts.SetSessionAccessForRun(r.Context(), caller, share.RunID, body.Visibility, body.Discoverability, body.Visibility != "", body.Discoverability != "")
			if serr != nil {
				switch {
				case errors.Is(serr, tenant.ErrScope):
					writeErr(w, http.StatusBadRequest, "discoverability cannot exceed visibility")
				case errors.Is(serr, tenant.ErrForbidden):
					writeErr(w, http.StatusForbidden, "forbidden")
				case errors.Is(serr, tenant.ErrNotFound):
					writeErr(w, http.StatusNotFound, "not found")
				default:
					s.fail(w, serr)
				}
				return
			}
			if err := s.syncUpdatedSessionShares(r.Context(), caller, updatedRuns, body.Visibility != ""); err != nil {
				s.fail(w, err)
				return
			}
			appliedSessionID = rootSessionID
			updatedRunCount = len(updatedRuns)
			for _, ur := range updatedRuns {
				if ur.ID == share.RunID {
					run = ur
					break
				}
			}
			if run.ID == "" {
				run, _ = s.accounts.GetRun(r.Context(), caller, share.RunID)
			}
			if run.Visibility != "" {
				share.Visibility = run.Visibility
			}
		} else {
			run, err = s.accounts.SetStepAccess(r.Context(), caller, share.RunID, body.Visibility, body.Discoverability, body.Visibility != "", body.Discoverability != "")
			if err != nil {
				if errors.Is(err, tenant.ErrScope) {
					writeErr(w, http.StatusBadRequest, "discoverability cannot exceed visibility")
					return
				}
				if errors.Is(err, tenant.ErrNotFound) {
					writeErr(w, http.StatusNotFound, "not found")
					return
				}
				s.fail(w, err)
				return
			}
			if body.Visibility != "" {
				share.Visibility = run.Visibility
				if err := s.saveShare(r.Context(), share); err != nil {
					s.fail(w, err)
					return
				}
				s.notifyLive(caller.OrgID, "visibility_changed", share.RunID)
			}
		}
	}
	if hasRetentionUpdate {
		run, err = s.accounts.SetStepRetention(r.Context(), caller, share.RunID, retMode, body.RetentionDays)
		if err != nil {
			if errors.Is(err, tenant.ErrRetention) {
				writeErr(w, http.StatusBadRequest, "retention exceeds active plan limit")
				return
			}
			if errors.Is(err, tenant.ErrNotFound) {
				writeErr(w, http.StatusNotFound, "not found")
				return
			}
			s.fail(w, err)
			return
		}
	}
	disc := run.Discoverability
	if disc == "" {
		disc = contract.DiscHidden
	}
	vis := run.Visibility
	if vis == "" {
		vis = share.Visibility
	}
	resp := contract.ShareResponse{
		ShareID:         share.ShareID,
		RunURL:          s.base(r) + "/s/" + share.ShareID,
		StepURL:         s.base(r) + "/s/" + share.ShareID,
		Visibility:      vis,
		Discoverability: disc,
		Owner:           share.OwnerEmail,
		SessionID:       appliedSessionID,
		UpdatedRuns:     updatedRunCount,
	}
	if org, err := s.accounts.Org(r.Context(), run.OrgID); err == nil {
		resp.RetentionMode, resp.RetentionDays = org.StepRetentionMode(run)
		if label, at, left, ok := org.RunExpiry(run, time.Now()); ok {
			resp.ExpiresLabel = label
			resp.ExpiresAt = at
			n := left
			resp.ExpiresInDays = &n
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) syncUpdatedSessionShares(ctx context.Context, caller tenant.Principal, runs []tenant.RunMeta, notifyVis bool) error {
	for i := range runs {
		r := &runs[i]
		vis := r.Visibility
		if !contract.ValidVisibility(vis) {
			vis = contract.VisPrivate
		}
		sh, err := s.ensureShare(ctx, r.ID, r.OwnerEmail, vis)
		if err != nil {
			return err
		}
		sh.Visibility = vis
		if err := s.saveShare(ctx, sh); err != nil {
			return err
		}
		if err := s.accounts.BindShare(ctx, caller, r.ID, sh.ShareID, vis); err != nil {
			return err
		}
		r.ShareID = sh.ShareID
		if notifyVis {
			s.notifyLive(caller.OrgID, "visibility_changed", r.ID)
		}
	}
	return nil
}

func (s *Server) saveShare(ctx context.Context, share contract.Share) error {
	raw, err := json.Marshal(share)
	if err != nil {
		return err
	}
	if err := s.store.PutBytes(ctx, contract.ShareKey(share.ShareID), raw); err != nil {
		return err
	}
	if err := s.store.PutBytes(ctx, contract.RunShareKey(share.RunID), raw); err != nil {
		return err
	}
	if s.runCache != nil {
		s.runCache.putShare(share)
	}
	return nil
}

func (s *Server) postStepComment(w http.ResponseWriter, r *http.Request) {
	share, email, ok := s.permit(w, r, r.PathValue("id"), true, false)
	if !ok {
		return
	}
	if !s.annLimit.allow(share.ShareID, time.Now()) {
		w.Header().Set("Retry-After", "1")
		writeErr(w, http.StatusTooManyRequests, "too many writes for this step link")
		return
	}
	var body struct {
		Text string `json:"text"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	text := contract.CleanNote(body.Text)
	if text == "" {
		writeErr(w, http.StatusBadRequest, "comment is empty")
		return
	}
	unlockAnn := s.annMu.lock(share.RunID)
	defer unlockAnn()
	thread, err := s.readThread(r.Context(), share.RunID)
	if err != nil {
		s.fail(w, err)
		return
	}
	if len(thread.Comments) >= 200 {
		writeErr(w, http.StatusBadRequest, "too many comments")
		return
	}
	id, err := contract.NewObjectID()
	if err != nil {
		s.fail(w, err)
		return
	}
	cmt := contract.Comment{
		ID:        id,
		Author:    email,
		Text:      text,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}
	thread.Comments = append(thread.Comments, cmt)
	thread.Version++
	if err := s.writeThread(r.Context(), share.RunID, thread); err != nil {
		s.fail(w, err)
		return
	}
	s.bumpAndNotifyFeedback(r.Context(), r, share.RunID)
	if orgID := s.resolveShareOrg(r.Context(), r, share.RunID); orgID != "" {
		s.enqueueMemoryRun(orgID, share.RunID)
	}
	writeJSON(w, http.StatusOK, map[string]any{"comment": cmt, "comments": thread.Comments})
}

func (s *Server) deleteStepComment(w http.ResponseWriter, r *http.Request) {
	share, email, ok := s.permit(w, r, r.PathValue("id"), true, false)
	if !ok {
		return
	}
	cid := r.PathValue("cid")
	if !contract.ValidObjectID(cid) {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	_, _, _, manage := s.access(r.Context(), r, share)
	unlockAnn := s.annMu.lock(share.RunID)
	defer unlockAnn()
	thread, err := s.readThread(r.Context(), share.RunID)
	if err != nil {
		s.fail(w, err)
		return
	}
	next := thread.Comments[:0]
	found := false
	for _, c := range thread.Comments {
		if c.ID != cid {
			next = append(next, c)
			continue
		}
		found = true
		if c.Author != email && !manage {
			writeErr(w, http.StatusForbidden, "forbidden")
			return
		}
	}
	if !found {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	if next == nil {
		next = []contract.Comment{}
	}
	thread.Comments = next
	thread.Version++
	if err := s.writeThread(r.Context(), share.RunID, thread); err != nil {
		s.fail(w, err)
		return
	}
	s.bumpAndNotifyFeedback(r.Context(), r, share.RunID)
	writeJSON(w, http.StatusOK, map[string]any{"comments": thread.Comments})
}

func (s *Server) readThread(ctx context.Context, runID string) (contract.Thread, error) {
	var thread contract.Thread
	b, err := s.store.GetBytes(ctx, contract.CommentsKey(runID))
	if errors.Is(err, errNotFound) {
		thread.Comments = []contract.Comment{}
		return thread, nil
	}
	if err != nil {
		return thread, err
	}
	if err := json.Unmarshal(b, &thread); err != nil {
		return thread, err
	}
	if thread.Comments == nil {
		thread.Comments = []contract.Comment{}
	}
	return thread, nil
}

func (s *Server) writeThread(ctx context.Context, runID string, thread contract.Thread) error {
	raw, err := json.Marshal(thread)
	if err != nil {
		return err
	}
	if err := s.store.PutBytes(ctx, contract.CommentsKey(runID), raw); err != nil {
		return err
	}
	s.invalidateRunAnnotationsCache(runID)
	return nil
}
