package api

import (
	"context"
	"errors"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"strings"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func (s *Server) deleteRun(w http.ResponseWriter, r *http.Request) {
	p := s.caller(r)
	id := r.PathValue("id")
	run, ok := s.ownedRun(w, r, p, id)
	if !ok {
		return
	}
	if err := s.removeRun(r.Context(), p, run); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) deleteSession(w http.ResponseWriter, r *http.Request) {
	if s.checkDisabledSession(w, r) {
		return
	}
	if !s.requireAny(w, r, tenant.ScopeWrite, tenant.ScopeUI) {
		return
	}
	p := s.caller(r)
	sessionID := strings.TrimSpace(r.PathValue("id"))
	if sessionID == "" || len(sessionID) > 128 {
		http.NotFound(w, r)
		return
	}
	runs, err := s.accounts.DeletableSessionRuns(r.Context(), p, sessionID)
	if err != nil {
		switch {
		case errors.Is(err, tenant.ErrNotFound):
			http.NotFound(w, r)
		case errors.Is(err, tenant.ErrForbidden):
			writeErr(w, http.StatusForbidden, "forbidden")
		default:
			s.fail(w, err)
		}
		return
	}
	for i := len(runs) - 1; i >= 0; i-- {
		if err := s.removeRun(r.Context(), p, runs[i]); err != nil {
			s.fail(w, err)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) deleteSteps(w http.ResponseWriter, r *http.Request) {
	p, ok := s.optionalPrincipal(r)
	if !ok {
		s.writeGate(w, r, http.StatusUnauthorized, "Sign in to delete a run")
		return
	}
	if !p.Session && !p.Has(tenant.ScopeUI) && !p.Has(tenant.ScopeWrite) {
		writeErr(w, http.StatusForbidden, "missing scope")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseForm(); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid form")
		return
	}
	ids := uniqueIDs(r.Form["id"])
	returnTo := safeStepsReturnHref(r.FormValue("return_to"))
	if len(ids) == 0 {
		s.writeDeleteConfirm(w, r, nil, "Choose a run to delete.", returnTo)
		return
	}
	if len(ids) > 50 {
		writeErr(w, http.StatusBadRequest, "too many runs")
		return
	}
	var owned []tenant.RunMeta
	for _, id := range ids {
		run, err := s.accounts.GetRun(r.Context(), p, id)
		if err != nil || !s.mayDelete(r.Context(), p, run) {
			continue
		}
		owned = append(owned, run)
	}
	if len(owned) == 0 {
		writeErr(w, http.StatusForbidden, "forbidden")
		return
	}
	if r.FormValue("confirm") != "yes" {
		s.writeDeleteConfirm(w, r, owned, "", returnTo)
		return
	}
	for _, run := range owned {
		if err := s.removeRun(r.Context(), p, run); err != nil {
			s.fail(w, err)
			return
		}
	}
	if sessionOpenPath(returnTo) {
		sid := sessionIDFromOpenPath(returnTo)
		if sid == "" || !s.accounts.SessionHasAnyRun(r.Context(), p.OrgID, sid) {
			returnTo = "/app/sessions"
		}
	}
	http.Redirect(w, r, returnTo, http.StatusSeeOther)
}

type deleteSessionItem struct {
	SessionID     string
	Title         string
	RunCount      int
	RunCountLabel string
	Runs          []tenant.RunMeta
}

func (s *Server) deleteSessions(w http.ResponseWriter, r *http.Request) {
	if s.checkDisabledSession(w, r) {
		return
	}
	p, ok := s.optionalPrincipal(r)
	if !ok {
		s.writeGate(w, r, http.StatusUnauthorized, "Sign in to delete a session")
		return
	}
	if !p.Session && !p.Has(tenant.ScopeUI) && !p.Has(tenant.ScopeWrite) {
		writeErr(w, http.StatusForbidden, "missing scope")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseForm(); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid form")
		return
	}
	rawIDs := r.Form["id"]
	if len(rawIDs) == 0 {
		rawIDs = r.Form["session_id"]
	}
	sessionIDs := uniqueSessionIDs(rawIDs)
	returnTo := safeSessionsReturnHref(r.FormValue("return_to"))
	if len(sessionIDs) == 0 {
		s.writeDeleteSessionConfirm(w, r, nil, "Choose a session to delete.", returnTo)
		return
	}
	if len(sessionIDs) > 50 {
		writeErr(w, http.StatusBadRequest, "too many sessions")
		return
	}
	var owned []deleteSessionItem
	for _, sid := range sessionIDs {
		runs, err := s.accounts.DeletableSessionRuns(r.Context(), p, sid)
		if err != nil || len(runs) == 0 {
			continue
		}
		title := sid
		if grouped := tenant.GroupRunsIntoSessions(runs); len(grouped) > 0 && strings.TrimSpace(grouped[0].Title) != "" {
			title = grouped[0].Title
		}
		owned = append(owned, deleteSessionItem{
			SessionID:     sid,
			Title:         title,
			RunCount:      len(runs),
			RunCountLabel: runCountLabel(len(runs)),
			Runs:          runs,
		})
	}
	if len(owned) == 0 {
		writeErr(w, http.StatusForbidden, "forbidden")
		return
	}
	if r.FormValue("confirm") != "yes" {
		s.writeDeleteSessionConfirm(w, r, owned, "", returnTo)
		return
	}
	seenRun := map[string]bool{}
	var flat []tenant.RunMeta
	deletedSess := make(map[string]bool, len(owned))
	for _, item := range owned {
		deletedSess[item.SessionID] = true
		for _, run := range item.Runs {
			if seenRun[run.ID] {
				continue
			}
			seenRun[run.ID] = true
			flat = append(flat, run)
		}
	}
	for i := len(flat) - 1; i >= 0; i-- {
		if err := s.removeRun(r.Context(), p, flat[i]); err != nil {
			s.fail(w, err)
			return
		}
	}
	if sessionOpenPath(returnTo) {
		sid := sessionIDFromOpenPath(returnTo)
		if sid == "" || deletedSess[sid] || !s.accounts.SessionHasAnyRun(r.Context(), p.OrgID, sid) {
			returnTo = "/app/sessions"
		}
	}
	http.Redirect(w, r, returnTo, http.StatusSeeOther)
}

func (s *Server) ownedRun(w http.ResponseWriter, r *http.Request, p tenant.Principal, id string) (tenant.RunMeta, bool) {
	if !contract.ValidRunID(id) {
		http.NotFound(w, r)
		return tenant.RunMeta{}, false
	}
	run, err := s.accounts.GetRun(r.Context(), p, id)
	if err != nil {
		if errors.Is(err, tenant.ErrNotFound) {
			http.NotFound(w, r)
			return tenant.RunMeta{}, false
		}
		s.fail(w, err)
		return tenant.RunMeta{}, false
	}
	if !s.mayDelete(r.Context(), p, run) {
		writeErr(w, http.StatusForbidden, "forbidden")
		return tenant.RunMeta{}, false
	}
	return run, true
}

func (s *Server) mayDelete(ctx context.Context, p tenant.Principal, run tenant.RunMeta) bool {
	return s.accounts.MayDelete(ctx, p, run)
}

func (s *Server) removeRun(ctx context.Context, p tenant.Principal, run tenant.RunMeta) error {
	s.sweepGC(ctx, run.OrgID)
	if err := s.accounts.DeleteRun(ctx, p, run); err != nil {
		return err
	}
	s.evictRunCache(run.ID)
	s.notifyLive(run.OrgID, "run_deleted", run.ID)
	if err := s.store.DeleteTree(ctx, run.ID, run.ShareID); err != nil {
		log.Printf("storage cleanup %s: %v", run.ID, err)
		return nil
	}
	return s.accounts.FinishCleanup(ctx, run.OrgID, run.ID)
}

func (s *Server) sweepGC(ctx context.Context, orgID string) {
	if orgID == "" {
		return
	}
	rows, err := s.accounts.ListCleanup(ctx, orgID)
	if err != nil {
		log.Printf("cleanup list %s: %v", orgID, err)
		return
	}
	for _, row := range rows {
		s.evictRunCache(row.RunID)
		if err := s.store.DeleteTree(ctx, row.RunID, row.ShareID); err != nil {
			log.Printf("storage cleanup %s: %v", row.RunID, err)
			continue
		}
		if err := s.accounts.FinishCleanup(ctx, orgID, row.RunID); err != nil {
			log.Printf("cleanup drop %s: %v", row.RunID, err)
		}
	}
}

func uniqueIDs(ids []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] || !contract.ValidRunID(id) {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

func uniqueSessionIDs(ids []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || len(id) > 128 || strings.ContainsAny(id, "\r\n\t\\/") || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

func sessionIDFromOpenPath(raw string) string {
	const prefix = "/app/sessions/"
	if !strings.HasPrefix(raw, prefix) {
		return ""
	}
	id := strings.TrimPrefix(raw, prefix)
	if unesc, err := url.PathUnescape(id); err == nil {
		id = unesc
	}
	return strings.TrimSpace(id)
}

type deleteName struct {
	Label string
	ID    string
}

func safeStepsReturnHref(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.ContainsAny(raw, "\r\n\t\\") || strings.HasPrefix(raw, "//") {
		return "/app/runs"
	}
	if raw == "/app/runs" || strings.HasPrefix(raw, "/app/runs?") || raw == "/app/steps" || strings.HasPrefix(raw, "/app/steps?") || raw == "/app/sessions" || strings.HasPrefix(raw, "/app/sessions?") || sessionOpenPath(raw) {
		return raw
	}
	return "/app/runs"
}

func safeSessionsReturnHref(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.ContainsAny(raw, "\r\n\t\\") || strings.HasPrefix(raw, "//") {
		return "/app/sessions"
	}
	if raw == "/app/sessions" || strings.HasPrefix(raw, "/app/sessions?") || sessionOpenPath(raw) {
		return raw
	}
	return "/app/sessions"
}

func (s *Server) writeDeleteConfirm(w http.ResponseWriter, r *http.Request, runs []tenant.RunMeta, note, returnTo string) {
	returnTo = safeStepsReturnHref(returnTo)
	names := make([]deleteName, 0, len(runs))
	for _, run := range runs {
		label := strings.TrimSpace(run.Name)
		if label == "" {
			label = contract.PromptTitle(run.Prompt)
		}
		if label == "" {
			label = run.ID
		}
		names = append(names, deleteName{Label: label, ID: run.ID})
	}
	title := "Delete this run?"
	if len(names) > 1 {
		title = "Delete these runs?"
	}
	if note != "" {
		title = note
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", stepsPageCSP())
	if err := deleteConfirmTmpl.Execute(w, map[string]any{
		"Title": title, "Runs": names, "Note": note, "ReturnTo": returnTo,
		"Header": s.pageHeader(r, "runs"),
	}); err != nil {
		log.Printf("delete confirm: %v", err)
	}
}

func (s *Server) writeDeleteSessionConfirm(w http.ResponseWriter, r *http.Request, sessions []deleteSessionItem, note, returnTo string) {
	returnTo = safeSessionsReturnHref(returnTo)
	seenRun := map[string]bool{}
	totalRuns := 0
	for _, sess := range sessions {
		for _, run := range sess.Runs {
			if !seenRun[run.ID] {
				seenRun[run.ID] = true
				totalRuns++
			}
		}
	}
	title := "Delete this session?"
	if len(sessions) > 1 {
		title = "Delete these sessions?"
	}
	if note != "" {
		title = note
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", stepsPageCSP())
	if err := deleteSessionConfirmTmpl.Execute(w, map[string]any{
		"Title":          title,
		"Sessions":       sessions,
		"TotalRunsLabel": runCountLabel(totalRuns),
		"Note":           note,
		"ReturnTo":       returnTo,
		"Header":         s.pageHeader(r, "sessions"),
	}); err != nil {
		log.Printf("delete session confirm: %v", err)
	}
}

var deleteConfirmTmpl = template.Must(template.New("delete").Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>Delete run</title>
__APP_HEAD__</head><body>
{{.Header}}
<div class="veil"></div>
<dialog class="confirm" open>
<div class="confirm-head"><span class="confirm-icon" aria-hidden="true"><svg viewBox="0 0 16 16"><path d="M5.5 2.75h5M2.75 4.25h10.5M12 4.25l-.55 8.1a1.25 1.25 0 0 1-1.25 1.15H5.8a1.25 1.25 0 0 1-1.25-1.15L4 4.25M6.75 7v4M9.25 7v4" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" stroke-linejoin="round"/></svg></span><div><h1>{{.Title}}</h1>{{if .Runs}}<p class="muted confirm-sub">This permanently deletes {{if eq (len .Runs) 1}}the selected run{{else}}{{len .Runs}} selected runs{{end}}, including captured screenshots, shell commands, and trace events.</p>{{end}}</div></div>
{{if .Runs}}<ul class="confirm-list">{{range .Runs}}<li><span class="confirm-item-title">{{.Label}}</span><code class="confirm-item-id">{{.ID}}</code><input type="hidden" name="id" value="{{.ID}}" form="confirm-delete"></li>{{end}}</ul>
<form id="confirm-delete" class="confirm-actions" method="POST" action="/app/runs/delete">
<input type="hidden" name="confirm" value="yes">
{{if ne .ReturnTo "/app/runs"}}<input type="hidden" name="return_to" value="{{.ReturnTo}}">{{end}}
<a class="ghost btn" href="{{.ReturnTo}}">Cancel</a>
<button class="bad btn-confirm-del" type="submit"><svg class="del-icon" viewBox="0 0 16 16" aria-hidden="true"><path d="M5.5 2.75h5M2.75 4.25h10.5M12 4.25l-.55 8.1a1.25 1.25 0 0 1-1.25 1.15H5.8a1.25 1.25 0 0 1-1.25-1.15L4 4.25M6.75 7v4M9.25 7v4" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" stroke-linejoin="round"/></svg><span>Delete</span></button>
</form>
{{else}}<p><a class="btn" href="{{.ReturnTo}}">Back to runs</a></p>{{end}}
</dialog>
</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))

var deleteSessionConfirmTmpl = template.Must(template.New("delete_session").Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>Delete session</title>
__APP_HEAD__</head><body>
{{.Header}}
<div class="veil"></div>
<dialog class="confirm" open>
<div class="confirm-head"><span class="confirm-icon" aria-hidden="true"><svg viewBox="0 0 16 16"><path d="M5.5 2.75h5M2.75 4.25h10.5M12 4.25l-.55 8.1a1.25 1.25 0 0 1-1.25 1.15H5.8a1.25 1.25 0 0 1-1.25-1.15L4 4.25M6.75 7v4M9.25 7v4" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" stroke-linejoin="round"/></svg></span><div><h1>{{.Title}}</h1>{{if .Sessions}}<p class="muted confirm-sub">This permanently deletes {{if eq (len .Sessions) 1}}the selected session ({{.TotalRunsLabel}}){{else}}{{len .Sessions}} selected sessions ({{.TotalRunsLabel}}){{end}}, including all linked subagent runs, captured screenshots, shell commands, and trace events.</p>{{end}}</div></div>
{{if .Sessions}}<ul class="confirm-list">{{range .Sessions}}<li><span class="confirm-item-title">{{.Title}}</span><span class="confirm-item-meta"><span class="confirm-item-count">{{.RunCountLabel}}</span><code class="confirm-item-id">{{.SessionID}}</code></span><input type="hidden" name="id" value="{{.SessionID}}" form="confirm-delete"></li>{{end}}</ul>
<form id="confirm-delete" class="confirm-actions" method="POST" action="/app/sessions/delete">
<input type="hidden" name="confirm" value="yes">
{{if ne .ReturnTo "/app/sessions"}}<input type="hidden" name="return_to" value="{{.ReturnTo}}">{{end}}
<a class="ghost btn" href="{{.ReturnTo}}">Cancel</a>
<button class="bad btn-confirm-del" type="submit"><svg class="del-icon" viewBox="0 0 16 16" aria-hidden="true"><path d="M5.5 2.75h5M2.75 4.25h10.5M12 4.25l-.55 8.1a1.25 1.25 0 0 1-1.25 1.15H5.8a1.25 1.25 0 0 1-1.25-1.15L4 4.25M6.75 7v4M9.25 7v4" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" stroke-linejoin="round"/></svg><span>Delete</span></button>
</form>
{{else}}<p><a class="btn" href="{{.ReturnTo}}">Back to sessions</a></p>{{end}}
</dialog>
</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))
