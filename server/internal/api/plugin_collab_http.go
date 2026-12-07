package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/pluginops"
	"github.com/23Step/23step/server/internal/tenant"
)

type pluginCollabTaskView struct {
	pluginops.PluginTask
	SeverityUpper string
	SeverityClass string
	PromptDOMID   string
	UpdatedLabel  string
}

type pluginCollabCommentView struct {
	tenant.PluginComment
	AuthorBadge    string `json:"author_badge"`
	AuthorPillCls  string `json:"author_pill_cls"`
	CreatedDisplay string `json:"created_display"`
	CanDelete      bool   `json:"can_delete"`
}

type pluginCollabView struct {
	Enabled          bool
	PluginID         string
	PluginName       string
	TargetID         string
	SafePathID       string
	APIBase          string
	OpenCount        int
	DoneCount        int
	TotalCount       int
	CommentCount     int
	StrokeCount      int
	CanComment       bool
	CanToggleTasks   bool
	CanCreateKey     bool
	SignInHref       string
	MCPKeyHref       string
	MCPEndpoint      string
	Tasks            []pluginCollabTaskView
	Comments         []pluginCollabCommentView
	MediaAnnotations []tenant.PluginMediaAnnotation
	StateJSON        string
}

func collabSeverityClass(sev string) string {
	switch strings.ToLower(strings.TrimSpace(sev)) {
	case "critical", "high":
		return "is-high"
	case "medium":
		return "is-med"
	default:
		return "is-low"
	}
}

func (s *Server) buildPluginCollabView(ctx context.Context, r *http.Request, p tenant.Principal, hasPrincipal bool, pdoc pluginops.PluginDoc) pluginCollabView {
	if pdoc.PluginID == "" || pdoc.TargetID == "" {
		return pluginCollabView{}
	}
	hydrated := pluginops.HydrateCollab(ctx, s.accounts, pdoc)
	if hydrated.Status != "" && hydrated.Status != "ready" && len(hydrated.Comments) == 0 && hydrated.StrokeCount == 0 {
		return pluginCollabView{}
	}

	inSameOrg := hasPrincipal && p.OrgID != "" && p.OrgID == hydrated.OrgID
	canComment := hasPrincipal && (p.Session || p.Has(tenant.ScopeUI) || p.Has(tenant.ScopePluginsComment))
	canToggle := inSameOrg && (p.Session || p.Has(tenant.ScopeUI) || p.Has(tenant.ScopePluginsTasks))
	canModerate := inSameOrg && p.Email != "" && s.accounts != nil && s.accounts.CanManageOrg(ctx, hydrated.OrgID, p.Email)
	humanActor, _ := tenant.PluginActorLabel(p, false)
	mcpActor, _ := tenant.PluginActorLabel(p, true)
	callerEmail := strings.ToLower(strings.TrimSpace(p.Email))

	taskViews := make([]pluginCollabTaskView, 0, len(hydrated.Tasks))
	for i, t := range hydrated.Tasks {
		updLbl := ""
		if t.Done && t.UpdatedBy != "" {
			kindTag := "Human"
			if t.UpdatedByKind == tenant.PluginAuthorMCP {
				kindTag = "MCP"
			}
			updLbl = fmt.Sprintf("Completed by %s (%s)", t.UpdatedBy, kindTag)
			if t.UpdatedAt != "" {
				updLbl += " · " + formatShortDate(t.UpdatedAt)
			}
		}
		taskViews = append(taskViews, pluginCollabTaskView{
			PluginTask:    t,
			SeverityUpper: strings.ToUpper(t.Severity),
			SeverityClass: collabSeverityClass(t.Severity),
			PromptDOMID:   fmt.Sprintf("plugin-prompt-%d", i+1),
			UpdatedLabel:  updLbl,
		})
	}

	commentViews := make([]pluginCollabCommentView, 0, len(hydrated.Comments))
	for _, c := range hydrated.Comments {
		badge := "Human"
		pillCls := "is-human"
		if c.AuthorKind == tenant.PluginAuthorMCP {
			badge = "MCP"
			pillCls = "is-mcp"
		}
		canDel := canModerate
		if !canDel && hasPrincipal {
			if strings.EqualFold(c.Author, humanActor) || strings.EqualFold(c.Author, mcpActor) {
				canDel = true
			} else if callerEmail != "" && (strings.EqualFold(c.Author, callerEmail) || strings.HasPrefix(strings.ToLower(c.Author), callerEmail+" (")) {
				canDel = true
			}
		}
		commentViews = append(commentViews, pluginCollabCommentView{
			PluginComment:  c,
			AuthorBadge:    badge,
			AuthorPillCls:  pillCls,
			CreatedDisplay: formatShortDate(c.CreatedAt),
			CanDelete:      canDel,
		})
	}

	mediaAnns := hydrated.MediaAnnotations
	if mediaAnns == nil {
		mediaAnns = []tenant.PluginMediaAnnotation{}
	}

	safePathID := hydrated.SessionID
	if hydrated.Kind == "wiki_page" || hydrated.Kind == "radar_blip" || safePathID == "" || strings.ContainsAny(hydrated.TargetID, "/:") {
		safePathID = "target"
	}
	apiBase := "/app/marketplace/plugins/" + url.PathEscape(hydrated.PluginID) + "/docs/" + url.PathEscape(safePathID)

	signInNext := "/app/marketplace/" + hydrated.PluginID
	if r != nil && r.URL != nil && r.URL.Path != "" {
		cand := r.URL.Path
		if r.URL.RawQuery != "" {
			cand += "?" + r.URL.RawQuery
		}
		if okNext, valid := safeNext(cand); valid {
			signInNext = okNext
		}
	}
	signInHref := "/auth/start?next=" + url.QueryEscape(signInNext)
	appBaseURL := strings.TrimRight(s.appBase(r), "/")
	mcpKeyName := "23step-" + hydrated.PluginID + "-mcp"
	mcpKeyHref := "/app/keys/new?scopes=" + url.QueryEscape("plugins:read plugins:comment plugins:tasks") + "&name=" + url.QueryEscape(mcpKeyName)

	statePayload := map[string]any{
		"plugin_id":         hydrated.PluginID,
		"plugin_name":       hydrated.PluginName,
		"target_id":         hydrated.TargetID,
		"api_base":          apiBase,
		"can_comment":       canComment,
		"can_toggle_tasks":  canToggle,
		"can_moderate":      canModerate,
		"sign_in_href":      signInHref,
		"viewer":            callerEmail,
		"comments":          commentViews,
		"media_annotations": mediaAnns,
	}
	stateRaw, _ := json.Marshal(statePayload)

	return pluginCollabView{
		Enabled:          true,
		PluginID:         hydrated.PluginID,
		PluginName:       hydrated.PluginName,
		TargetID:         hydrated.TargetID,
		SafePathID:       safePathID,
		APIBase:          apiBase,
		OpenCount:        hydrated.OpenTaskCount,
		DoneCount:        hydrated.DoneTaskCount,
		TotalCount:       len(taskViews),
		CommentCount:     len(commentViews),
		StrokeCount:      hydrated.StrokeCount,
		CanComment:       canComment,
		CanToggleTasks:   canToggle,
		CanCreateKey:     inSameOrg,
		SignInHref:       signInHref,
		MCPKeyHref:       mcpKeyHref,
		MCPEndpoint:      appBaseURL + "/mcp/plugins/" + hydrated.PluginID,
		Tasks:            taskViews,
		Comments:         commentViews,
		MediaAnnotations: mediaAnns,
		StateJSON:        string(stateRaw),
	}
}

func (s *Server) collabForDoc(r *http.Request, p tenant.Principal, hasPrincipal bool, pdoc pluginops.PluginDoc) (pluginCollabView, pluginops.PluginDoc) {
	cv := s.buildPluginCollabView(r.Context(), r, p, hasPrincipal, pdoc)
	hyd := pluginops.HydrateCollab(r.Context(), s.accounts, pdoc)
	return cv, hyd
}

func (s *Server) collabForLastLook(r *http.Request, p tenant.Principal, hasPrincipal, inSameOrg bool, doc tenant.LastLookDocument) (pluginCollabView, pluginops.PluginDoc) {
	return s.collabForDoc(r, p, hasPrincipal, pluginops.FromLastLookDoc(doc, !inSameOrg))
}

func resolveCollabTargetID(r *http.Request, bodyTargetID string) string {
	if strings.TrimSpace(bodyTargetID) != "" {
		return strings.TrimSpace(bodyTargetID)
	}
	if q := strings.TrimSpace(r.URL.Query().Get("target_id")); q != "" {
		return q
	}
	if q := strings.TrimSpace(r.URL.Query().Get("id")); q != "" {
		return q
	}
	pathID := strings.TrimSpace(r.PathValue("id"))
	if pathID == "target" {
		return ""
	}
	return pathID
}

// pluginCollabOverview handles GET /app/marketplace/plugins/{plugin}/collab
// returning a fast JSON feed of plugin documents (or one specific ?id=...) with tasks, prompts, and comments.
func (s *Server) pluginCollabOverview(w http.ResponseWriter, r *http.Request) {
	if s.checkDisabledSession(w, r) {
		return
	}
	pluginID, ok := tenant.ValidCollabPluginID(r.PathValue("plugin"))
	if !ok {
		writeErr(w, http.StatusNotFound, "unknown plugin")
		return
	}
	p, hasP := s.optionalPrincipal(r)
	if !hasP {
		writeErr(w, http.StatusUnauthorized, "sign in or plugin API key required")
		return
	}
	if !p.Session && !p.Has(tenant.ScopeUI) && !p.Has(tenant.ScopePluginsRead) && !p.Has(tenant.ScopeRead) {
		writeErr(w, http.StatusForbidden, "plugins:read scope is required")
		return
	}
	q := r.URL.Query()
	if singleID := strings.TrimSpace(q.Get("id")); singleID != "" {
		doc, err := pluginops.ResolveDoc(r.Context(), s.accounts, p, pluginID, singleID, false)
		if err != nil {
			s.writeCollabLookupErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, doc)
		return
	}
	onlyOpen := q.Get("only_open_tasks") == "1" || strings.EqualFold(q.Get("only_open_tasks"), "true")
	docs, err := pluginops.ListDocs(r.Context(), s.accounts, p, pluginops.ListFilter{
		PluginID:      pluginID,
		Query:         q.Get("q"),
		Status:        q.Get("status"),
		Repo:          q.Get("repo"),
		OnlyOpenTasks: onlyOpen,
		Limit:         25,
	})
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"plugin": pluginID,
		"count":  len(docs),
		"items":  docs,
	})
}

// pluginDocTasksGET handles GET /app/marketplace/plugins/{plugin}/docs/{id}/tasks
func (s *Server) pluginDocTasksGET(w http.ResponseWriter, r *http.Request) {
	if s.checkDisabledSession(w, r) {
		return
	}
	pluginID, ok := tenant.ValidCollabPluginID(r.PathValue("plugin"))
	if !ok {
		writeErr(w, http.StatusNotFound, "unknown plugin")
		return
	}
	targetID := resolveCollabTargetID(r, "")
	if targetID == "" {
		writeErr(w, http.StatusBadRequest, "document id or target_id is required")
		return
	}
	p, hasP := s.optionalPrincipal(r)
	if hasP && !p.Session && !p.Has(tenant.ScopeUI) && !p.Has(tenant.ScopePluginsRead) && !p.Has(tenant.ScopeRead) {
		writeErr(w, http.StatusForbidden, "plugins:read scope is required")
		return
	}
	doc, err := pluginops.ResolveDoc(r.Context(), s.accounts, p, pluginID, targetID, true)
	if err != nil {
		if !hasP {
			writeErr(w, http.StatusUnauthorized, "sign in required")
			return
		}
		s.writeCollabLookupErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"plugin":            doc.PluginID,
		"id":                doc.TargetID,
		"session_id":        doc.SessionID,
		"title":             doc.Title,
		"open_tasks":        doc.OpenTaskCount,
		"done_tasks":        doc.DoneTaskCount,
		"tasks":             doc.Tasks,
		"comments":          doc.Comments,
		"media_annotations": doc.MediaAnnotations,
	})
}

// pluginAnnotationsGET handles GET /app/marketplace/plugins/{plugin}/docs/{id}/annotations
func (s *Server) pluginAnnotationsGET(w http.ResponseWriter, r *http.Request) {
	if s.checkDisabledSession(w, r) {
		return
	}
	pluginID, ok := tenant.ValidCollabPluginID(r.PathValue("plugin"))
	if !ok {
		writeErr(w, http.StatusNotFound, "unknown plugin")
		return
	}
	targetID := resolveCollabTargetID(r, "")
	if targetID == "" {
		writeErr(w, http.StatusBadRequest, "document id or target_id is required")
		return
	}
	p, hasP := s.optionalPrincipal(r)
	if hasP && !p.Session && !p.Has(tenant.ScopeUI) && !p.Has(tenant.ScopePluginsRead) && !p.Has(tenant.ScopeRead) {
		writeErr(w, http.StatusForbidden, "plugins:read scope is required")
		return
	}
	doc, err := pluginops.ResolveDoc(r.Context(), s.accounts, p, pluginID, targetID, true)
	if err != nil {
		if !hasP {
			writeErr(w, http.StatusUnauthorized, "sign in required")
			return
		}
		s.writeCollabLookupErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"plugin":            doc.PluginID,
		"id":                doc.TargetID,
		"comment_count":     doc.CommentCount,
		"stroke_count":      doc.StrokeCount,
		"comments":          doc.Comments,
		"media_annotations": doc.MediaAnnotations,
	})
}

// pluginPostComment handles POST /app/marketplace/plugins/{plugin}/docs/{id}/comments
func (s *Server) pluginPostComment(w http.ResponseWriter, r *http.Request) {
	if s.checkDisabledSession(w, r) {
		return
	}
	pluginID, ok := tenant.ValidCollabPluginID(r.PathValue("plugin"))
	if !ok {
		writeErr(w, http.StatusNotFound, "unknown plugin")
		return
	}
	p, hasP := s.optionalPrincipal(r)
	if !hasP {
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return
	}
	if p.Session && !sameSiteLogout(r) {
		writeErr(w, http.StatusForbidden, "cross-site request blocked")
		return
	}
	if !p.Session && !p.Has(tenant.ScopeUI) && !p.Has(tenant.ScopePluginsComment) {
		writeErr(w, http.StatusForbidden, "plugins:comment scope is required")
		return
	}

	var body struct {
		TargetID       string  `json:"target_id"`
		TaskID         string  `json:"task_id"`
		Text           string  `json:"text"`
		AnchorKind     string  `json:"anchor_kind"`
		AnchorID       string  `json:"anchor_id"`
		AnchorLabel    string  `json:"anchor_label"`
		SelectedText   string  `json:"selected_text"`
		SelectionStart int     `json:"selection_start"`
		SelectionEnd   int     `json:"selection_end"`
		X              float64 `json:"x"`
		Y              float64 `json:"y"`
	}
	if strings.Contains(strings.ToLower(r.Header.Get("Content-Type")), "json") {
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&body); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid json")
			return
		}
	} else {
		_ = r.ParseForm()
		body.TargetID = r.FormValue("target_id")
		body.TaskID = r.FormValue("task_id")
		body.Text = r.FormValue("text")
		body.AnchorKind = r.FormValue("anchor_kind")
		body.AnchorID = r.FormValue("anchor_id")
		body.AnchorLabel = r.FormValue("anchor_label")
		body.SelectedText = r.FormValue("selected_text")
		if v, err := strconv.Atoi(strings.TrimSpace(r.FormValue("selection_start"))); err == nil {
			body.SelectionStart = v
		}
		if v, err := strconv.Atoi(strings.TrimSpace(r.FormValue("selection_end"))); err == nil {
			body.SelectionEnd = v
		}
		if v, err := strconv.ParseFloat(strings.TrimSpace(r.FormValue("x")), 64); err == nil {
			body.X = v
		}
		if v, err := strconv.ParseFloat(strings.TrimSpace(r.FormValue("y")), 64); err == nil {
			body.Y = v
		}
	}

	targetID := resolveCollabTargetID(r, body.TargetID)
	if targetID == "" {
		writeErr(w, http.StatusBadRequest, "target_id is required")
		return
	}
	allowPublic := p.Session || p.Has(tenant.ScopeUI)
	doc, err := pluginops.ResolveDoc(r.Context(), s.accounts, p, pluginID, targetID, allowPublic)
	if err != nil {
		s.writeCollabLookupErr(w, err)
		return
	}

	taskID := strings.TrimSpace(body.TaskID)
	if taskID != "" {
		matched := ""
		for _, t := range doc.Tasks {
			if strings.EqualFold(t.ID, taskID) {
				matched = t.ID
				break
			}
		}
		if matched == "" {
			writeErr(w, http.StatusBadRequest, "unknown task_id on this document")
			return
		}
		taskID = matched
	}

	anchor := tenant.PluginCommentAnchor{
		Kind:           body.AnchorKind,
		ID:             body.AnchorID,
		Label:          body.AnchorLabel,
		SelectedText:   body.SelectedText,
		SelectionStart: body.SelectionStart,
		SelectionEnd:   body.SelectionEnd,
		X:              body.X,
		Y:              body.Y,
	}

	viaMCP := !p.Session && !p.Has(tenant.ScopeUI)
	saved, err := s.accounts.AddPluginCommentAnchored(r.Context(), doc.OrgID, p, doc.PluginID, doc.TargetID, taskID, body.Text, anchor, viaMCP)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.notifyLive(doc.OrgID, doc.PluginID+"_comment", doc.TargetID)
	badge := "Human"
	pillCls := "is-human"
	if saved.AuthorKind == tenant.PluginAuthorMCP {
		badge = "MCP"
		pillCls = "is-mcp"
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"ok":              true,
		"comment":         saved,
		"author_badge":    badge,
		"author_pill_cls": pillCls,
		"created_display": formatShortDate(saved.CreatedAt),
		"can_delete":      true,
	})
}

// pluginPutMediaAnnotations handles PUT and POST /app/marketplace/plugins/{plugin}/docs/{id}/media-annotations
func (s *Server) pluginPutMediaAnnotations(w http.ResponseWriter, r *http.Request) {
	if s.checkDisabledSession(w, r) {
		return
	}
	pluginID, ok := tenant.ValidCollabPluginID(r.PathValue("plugin"))
	if !ok {
		writeErr(w, http.StatusNotFound, "unknown plugin")
		return
	}
	p, hasP := s.optionalPrincipal(r)
	if !hasP {
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return
	}
	if p.Session && !sameSiteLogout(r) {
		writeErr(w, http.StatusForbidden, "cross-site request blocked")
		return
	}
	if !p.Session && !p.Has(tenant.ScopeUI) && !p.Has(tenant.ScopePluginsComment) {
		writeErr(w, http.StatusForbidden, "plugins:comment scope is required")
		return
	}

	rawBody, err := io.ReadAll(io.LimitReader(r.Body, contract.MaxAnnotationBytes+4097))
	if err != nil {
		s.fail(w, err)
		return
	}
	if len(rawBody) > contract.MaxAnnotationBytes+4096 {
		writeErr(w, http.StatusRequestEntityTooLarge, "annotation is too large")
		return
	}

	var body struct {
		TargetID   string            `json:"target_id"`
		MediaKey   string            `json:"media_key"`
		MediaLabel string            `json:"media_label"`
		Strokes    []contract.Stroke `json:"strokes"`
		Version    *int              `json:"version"`
	}
	if err := json.Unmarshal(rawBody, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}

	targetID := resolveCollabTargetID(r, body.TargetID)
	if targetID == "" {
		writeErr(w, http.StatusBadRequest, "target_id is required")
		return
	}
	mediaKey := strings.TrimSpace(body.MediaKey)
	if mediaKey == "" {
		writeErr(w, http.StatusBadRequest, "media_key is required")
		return
	}

	expectedVer := -1
	if hdr := strings.TrimSpace(r.Header.Get("If-Match")); hdr != "" {
		mv, valid := parseMatch(hdr)
		if !valid {
			writeErr(w, http.StatusBadRequest, "invalid If-Match header")
			return
		}
		expectedVer = mv
	} else if body.Version != nil && *body.Version >= 0 {
		expectedVer = *body.Version
	}

	allowPublic := p.Session || p.Has(tenant.ScopeUI)
	doc, err := pluginops.ResolveDoc(r.Context(), s.accounts, p, pluginID, targetID, allowPublic)
	if err != nil {
		s.writeCollabLookupErr(w, err)
		return
	}

	viaMCP := !p.Session && !p.Has(tenant.ScopeUI)
	saved, err := s.accounts.SavePluginMediaAnnotation(
		r.Context(), doc.OrgID, p, doc.PluginID, doc.TargetID,
		mediaKey, body.MediaLabel, body.Strokes, expectedVer, viaMCP,
	)
	if err != nil {
		if errors.Is(err, tenant.ErrConflict) {
			writeJSON(w, http.StatusPreconditionFailed, saved)
			return
		}
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	s.notifyLive(doc.OrgID, doc.PluginID+"_annotation", doc.TargetID)
	w.Header().Set("ETag", strconv.Itoa(saved.Version))
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"annotation": saved,
	})
}

// pluginDeleteComment handles DELETE /app/marketplace/plugins/{plugin}/docs/{id}/comments/{cid}
func (s *Server) pluginDeleteComment(w http.ResponseWriter, r *http.Request) {
	if s.checkDisabledSession(w, r) {
		return
	}
	pluginID, ok := tenant.ValidCollabPluginID(r.PathValue("plugin"))
	if !ok {
		writeErr(w, http.StatusNotFound, "unknown plugin")
		return
	}
	cid := strings.TrimSpace(r.PathValue("cid"))
	if cid == "" {
		writeErr(w, http.StatusBadRequest, "comment id is required")
		return
	}
	p, hasP := s.optionalPrincipal(r)
	if !hasP {
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return
	}
	if p.Session && !sameSiteLogout(r) {
		writeErr(w, http.StatusForbidden, "cross-site request blocked")
		return
	}
	if !p.Session && !p.Has(tenant.ScopeUI) && !p.Has(tenant.ScopePluginsComment) {
		writeErr(w, http.StatusForbidden, "plugins:comment scope is required")
		return
	}

	targetID := resolveCollabTargetID(r, "")
	if targetID == "" {
		writeErr(w, http.StatusBadRequest, "target_id is required")
		return
	}
	allowPublic := p.Session || p.Has(tenant.ScopeUI)
	doc, err := pluginops.ResolveDoc(r.Context(), s.accounts, p, pluginID, targetID, allowPublic)
	if err != nil {
		s.writeCollabLookupErr(w, err)
		return
	}
	if err := s.accounts.DeletePluginComment(r.Context(), doc.OrgID, p, doc.PluginID, doc.TargetID, cid); err != nil {
		s.writeCollabLookupErr(w, err)
		return
	}
	s.notifyLive(doc.OrgID, doc.PluginID+"_comment", doc.TargetID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted_id": cid})
}

// pluginToggleTask handles POST and PATCH /app/marketplace/plugins/{plugin}/docs/{id}/tasks/{task_id}
func (s *Server) pluginToggleTask(w http.ResponseWriter, r *http.Request) {
	if s.checkDisabledSession(w, r) {
		return
	}
	pluginID, ok := tenant.ValidCollabPluginID(r.PathValue("plugin"))
	if !ok {
		writeErr(w, http.StatusNotFound, "unknown plugin")
		return
	}
	rawTaskID := strings.TrimSpace(r.PathValue("task_id"))
	if rawTaskID == "" {
		writeErr(w, http.StatusBadRequest, "task_id is required")
		return
	}
	p, hasP := s.optionalPrincipal(r)
	if !hasP {
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return
	}
	if p.Session && !sameSiteLogout(r) {
		writeErr(w, http.StatusForbidden, "cross-site request blocked")
		return
	}
	if !p.Session && !p.Has(tenant.ScopeUI) && !p.Has(tenant.ScopePluginsTasks) {
		writeErr(w, http.StatusForbidden, "plugins:tasks scope is required")
		return
	}

	var body struct {
		TargetID       string `json:"target_id"`
		Done           *bool  `json:"done"`
		Note           string `json:"note"`
		ResolutionNote string `json:"resolution_note"`
	}
	if strings.Contains(strings.ToLower(r.Header.Get("Content-Type")), "json") {
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<14)).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
			writeErr(w, http.StatusBadRequest, "invalid json")
			return
		}
	} else {
		_ = r.ParseForm()
		body.TargetID = r.FormValue("target_id")
		if v := strings.TrimSpace(r.FormValue("done")); v != "" {
			b := v == "1" || strings.EqualFold(v, "true") || strings.EqualFold(v, "yes")
			body.Done = &b
		}
		body.Note = r.FormValue("note")
		body.ResolutionNote = r.FormValue("resolution_note")
	}

	targetID := resolveCollabTargetID(r, body.TargetID)
	if targetID == "" {
		writeErr(w, http.StatusBadRequest, "target_id is required")
		return
	}
	doc, err := pluginops.ResolveDoc(r.Context(), s.accounts, p, pluginID, targetID, false)
	if err != nil {
		s.writeCollabLookupErr(w, err)
		return
	}

	matchedTaskID := ""
	for _, t := range doc.Tasks {
		if strings.EqualFold(t.ID, rawTaskID) {
			matchedTaskID = t.ID
			break
		}
	}
	if matchedTaskID == "" {
		writeErr(w, http.StatusBadRequest, "unknown task_id on this document")
		return
	}

	doneVal := true
	if body.Done != nil {
		doneVal = *body.Done
	}
	note := strings.TrimSpace(body.Note)
	if note == "" {
		note = strings.TrimSpace(body.ResolutionNote)
	}

	viaMCP := !p.Session && !p.Has(tenant.ScopeUI)
	state, err := s.accounts.SetPluginTaskState(r.Context(), doc.OrgID, p, doc.PluginID, doc.TargetID, matchedTaskID, doneVal, note, viaMCP)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.notifyLive(doc.OrgID, doc.PluginID+"_task", doc.TargetID)
	updated := pluginops.HydrateCollab(r.Context(), s.accounts, doc)

	updLbl := ""
	if state.Done && state.UpdatedBy != "" {
		kindTag := "Human"
		if state.UpdatedByKind == tenant.PluginAuthorMCP {
			kindTag = "MCP"
		}
		updLbl = fmt.Sprintf("Completed by %s (%s) · %s", state.UpdatedBy, kindTag, formatShortDate(state.UpdatedAt))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"plugin":        doc.PluginID,
		"id":            doc.TargetID,
		"task_id":       matchedTaskID,
		"done":          state.Done,
		"open_tasks":    updated.OpenTaskCount,
		"done_tasks":    updated.DoneTaskCount,
		"total_tasks":   len(updated.Tasks),
		"state":         state,
		"updated_label": updLbl,
	})
}

func (s *Server) writeCollabLookupErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, tenant.ErrForbidden), errors.Is(err, tenant.ErrScope):
		writeErr(w, http.StatusForbidden, "forbidden")
	case errors.Is(err, tenant.ErrNotFound):
		writeErr(w, http.StatusNotFound, "not found")
	default:
		s.fail(w, err)
	}
}

const pluginCollabSectionPartial = `
{{if .Collab.Enabled}}
<section id="sec-plugin-collab" class="card plugin-collab-card stack-sm" data-plugin-collab data-plugin-id="{{.Collab.PluginID}}" data-target-id="{{.Collab.TargetID}}" data-api-base="{{.Collab.APIBase}}">
  <textarea hidden readonly data-plugin-collab-data>{{.Collab.StateJSON}}</textarea>
  <div class="plugin-collab-head">
    <div>
      <span class="kicker">Actionable Tasks · Inline Annotations · Human + MCP Collaboration</span>
      <h2 style="margin:2px 0 0">Identified Tasks &amp; Discussion</h2>
    </div>
    <div class="plugin-collab-head-actions">
      <span class="chip is-safe" data-collab-progress>{{.Collab.DoneCount}} / {{.Collab.TotalCount}} tasks done</span>
      <span class="chip" data-collab-comment-count>{{.Collab.CommentCount}} comments</span>
      <span class="chip" data-collab-shape-count{{if eq .Collab.StrokeCount 0}} hidden{{end}}>{{.Collab.StrokeCount}} drawings</span>
      {{if .Collab.CanCreateKey}}
      <a class="ghost btn btn-xs" href="{{.Collab.MCPKeyHref}}" title="Create a dedicated API key with plugins:read, plugins:comment, and plugins:tasks permissions">🔑 Plugin MCP Key</a>
      {{end}}
    </div>
  </div>

  {{if .Collab.CanCreateKey}}
  <details class="plugin-mcp-connect">
    <summary>Connect an AI agent over MCP (<code>{{.Collab.MCPEndpoint}}</code>)</summary>
    <div class="plugin-mcp-connect-body">
      <p class="muted" style="margin:0;font-size:0.79rem">Use a separate Plugin MCP API key (<a href="{{.Collab.MCPKeyHref}}">mint key</a>) with <code>plugins:read</code>, <code>plugins:comment</code>, and/or <code>plugins:tasks</code>. Available MCP tools: <code>get_plugin_summary</code>, <code>inspect_plugin_doc</code>, <code>comment_plugin</code>, and <code>complete_plugin_task</code> (plus native MCP <code>prompts/list</code> &amp; <code>prompts/get</code>).</p>
    </div>
  </details>
  {{end}}

  {{if .Collab.Tasks}}
  <div class="plugin-task-list" role="list" aria-label="Identified tasks and ready-made prompts">
    {{range .Collab.Tasks}}
    <article class="plugin-task-card{{if .Done}} is-done{{end}}" data-collab-task="{{.ID}}" role="listitem">
      <div class="plugin-task-top">
        <div class="plugin-task-check-wrap">
          {{if $.Collab.CanToggleTasks}}
          <button type="button" class="plugin-task-toggle{{if .Done}} is-done{{end}}" data-task-toggle="{{.ID}}" data-task-done="{{if .Done}}1{{else}}0{{end}}" aria-pressed="{{if .Done}}true{{else}}false{{end}}">
            <span class="plugin-task-check-icon" aria-hidden="true">{{if .Done}}✓{{else}}○{{end}}</span>
            <span data-task-toggle-label>{{if .Done}}Done{{else}}Mark done{{end}}</span>
          </button>
          {{else}}
          <span class="plugin-task-status-readonly{{if .Done}} is-done{{end}}">{{if .Done}}✓ Done{{else}}Open{{end}}</span>
          {{end}}
        </div>

        <div class="plugin-task-main">
          <div class="plugin-task-badges">
            <span class="lastlook-sev {{.SeverityClass}}">{{.SeverityUpper}}</span>
            <span class="chip">{{.Category}}</span>
            <code>{{.ID}}</code>
            {{if .TargetFile}}<code class="plugin-task-file">{{.TargetFile}}</code>{{end}}
          </div>
          <h3 class="plugin-task-title">{{.Title}}</h3>
          {{if .Problem}}<p class="plugin-task-problem">{{.Problem}}</p>{{end}}
          <p class="plugin-task-meta" data-task-updated-meta="{{.ID}}"{{if not .UpdatedLabel}} hidden{{end}}>{{.UpdatedLabel}}{{if .ResolutionNote}} — <em>{{.ResolutionNote}}</em>{{end}}</p>
        </div>

        <div class="plugin-task-actions">
          <button type="button" class="btn btn-xs js-copy-task-prompt" data-copy-prompt-id="{{.PromptDOMID}}">Copy Prompt</button>
          {{if $.Collab.CanComment}}
          <button type="button" class="ghost btn btn-xs js-reply-task" data-reply-task="{{.ID}}">Comment</button>
          {{end}}
        </div>
      </div>

      <details class="plugin-prompt-details">
        <summary>Ready-made AI prompt for <code>{{.ID}}</code></summary>
        <div class="plugin-prompt-box">
          <pre class="plugin-prompt-pre"><code>{{.Prompt}}</code></pre>
          <textarea id="{{.PromptDOMID}}" hidden readonly>{{.Prompt}}</textarea>
        </div>
      </details>
    </article>
    {{end}}
  </div>
  {{end}}

  <div class="plugin-comments-block">
    <div class="subgroup-head">
      <h3 style="margin:0;font-size:0.95rem">Discussion Thread (Humans &amp; MCP Agents)</h3>
    </div>

    <div class="plugin-comments-list" data-collab-comments-list>
      {{if .Collab.Comments}}
        {{range .Collab.Comments}}
        <div class="plugin-comment-item" data-comment-id="{{.ID}}"{{if .AnchorKind}} data-anchor-kind="{{.AnchorKind}}"{{end}}>
          <div class="plugin-comment-head">
            <div class="plugin-comment-author-row">
              <strong>{{.Author}}</strong>
              <span class="plugin-author-pill {{.AuthorPillCls}}">{{.AuthorBadge}}</span>
              {{if .TaskID}}<span class="plugin-comment-task-ref">#{{.TaskID}}</span>{{end}}
              {{if eq .AnchorKind "text"}}<span class="plugin-comment-anchor-pill">¶ {{if .AnchorLabel}}{{.AnchorLabel}}{{else}}Text selection{{end}}</span>{{end}}
              {{if eq .AnchorKind "media"}}<span class="plugin-comment-anchor-pill">📍 {{if .AnchorLabel}}{{.AnchorLabel}}{{else}}{{.AnchorID}}{{end}}</span>{{end}}
              <span class="muted">{{.CreatedDisplay}}</span>
            </div>
            {{if .CanDelete}}
            <button type="button" class="ghost btn btn-xs js-delete-plugin-comment" data-delete-comment="{{.ID}}">Delete</button>
            {{end}}
          </div>
          {{if and (eq .AnchorKind "text") .SelectedText}}
          <div class="pin-quote-chip">“{{.SelectedText}}”</div>
          {{end}}
          <p class="plugin-comment-body">{{.Text}}</p>
        </div>
        {{end}}
      {{else}}
        <p class="muted plugin-comments-empty" data-collab-comments-empty style="margin:0;font-size:0.84rem">No comments yet. Highlight any text, pin or draw on any image or diagram, or leave a note below (also shared with MCP via <code>comment_plugin</code>).</p>
      {{end}}
    </div>

    {{if .Collab.CanComment}}
    <form class="plugin-comment-form stack-xs" data-plugin-comment-form>
      <div class="plugin-comment-form-top">
        <label class="muted" for="collab-task-select" style="font-size:0.78rem">Scope:</label>
        <select id="collab-task-select" name="task_id" class="plugin-comment-task-select" data-comment-task-select aria-label="Attach comment to task">
          <option value="">General document comment</option>
          {{range .Collab.Tasks}}
          <option value="{{.ID}}">{{.ID}} — {{.Title}}</option>
          {{end}}
        </select>
      </div>
      <textarea name="text" rows="3" maxlength="4000" required placeholder="Add a human comment, review note, or guidance for MCP agents…" data-comment-input aria-label="Comment text"></textarea>
      <div class="row" style="justify-content:space-between;align-items:center">
        <span class="muted" data-comment-status style="font-size:0.78rem">Shared live across Web UI and Plugin MCP.</span>
        <button type="submit" class="btn btn-sm" data-comment-submit>Post Comment</button>
      </div>
    </form>
    {{else}}
    <p class="muted" style="margin:6px 0 0;font-size:0.84rem"><a href="{{.Collab.SignInHref}}">Sign in</a> to comment on text, draw on images, or mark tasks done.</p>
    {{end}}
  </div>
</section>
{{end}}
`

var pluginCollabScript = pluginCollabAssetScript + `<script>(function(){if(window.__step23InitPluginCollab)window.__step23InitPluginCollab();})();</script>`
