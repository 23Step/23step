//go:build !ee

// Package pluginops provides unified reading, task extraction, and collaboration
// hydration for LastLook in 23step OSS builds.
package pluginops

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"github.com/23Step/23step/server/internal/lastlook"
	"github.com/23Step/23step/server/internal/tenant"
)

type PluginInfo struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Tagline     string `json:"tagline"`
	AppPrefix   string `json:"app_prefix"`
	SharePrefix string `json:"share_prefix"`
}

func AllPlugins() []PluginInfo {
	return []PluginInfo{{
		ID:          tenant.PluginLastLook,
		Name:        "LastLook",
		Tagline:     "Pre-merge review, diff triage & caught gaps (BYOK in 23step OSS)",
		AppPrefix:   "/app/marketplace/lastlook",
		SharePrefix: "/c/",
	}}
}

func LookupPlugin(pluginID string) (PluginInfo, bool) {
	if strings.EqualFold(strings.TrimSpace(pluginID), tenant.PluginLastLook) {
		return AllPlugins()[0], true
	}
	return PluginInfo{}, false
}

type PluginTask struct {
	ID             string                 `json:"id"`
	PluginID       string                 `json:"plugin_id"`
	TargetID       string                 `json:"target_id"`
	SessionID      string                 `json:"session_id,omitempty"`
	Index          int                    `json:"index"`
	Severity       string                 `json:"severity"`
	Category       string                 `json:"category"`
	Title          string                 `json:"title"`
	Problem        string                 `json:"problem"`
	Evidence       string                 `json:"evidence,omitempty"`
	Remediation    string                 `json:"remediation,omitempty"`
	TargetFile     string                 `json:"target_file,omitempty"`
	Command        string                 `json:"command,omitempty"`
	StepRef        string                 `json:"step_ref,omitempty"`
	PromptName     string                 `json:"prompt_name"`
	Prompt         string                 `json:"prompt"`
	Done           bool                   `json:"done"`
	ResolutionNote string                 `json:"resolution_note,omitempty"`
	UpdatedBy      string                 `json:"updated_by,omitempty"`
	UpdatedByKind  string                 `json:"updated_by_kind,omitempty"`
	UpdatedAt      string                 `json:"updated_at,omitempty"`
	CommentCount   int                    `json:"comment_count"`
	Comments       []tenant.PluginComment `json:"comments,omitempty"`
}

type PluginDoc struct {
	PluginID         string                         `json:"plugin_id"`
	PluginName       string                         `json:"plugin_name"`
	OrgID            string                         `json:"org_id,omitempty"`
	TargetID         string                         `json:"target_id"`
	SessionID        string                         `json:"session_id,omitempty"`
	ShareID          string                         `json:"share_id,omitempty"`
	Kind             string                         `json:"kind"`
	RepoKey          string                         `json:"repo_key,omitempty"`
	Slug             string                         `json:"slug,omitempty"`
	Revision         int                            `json:"revision"`
	Status           string                         `json:"status"`
	Title            string                         `json:"title"`
	OwnerEmail       string                         `json:"owner_email,omitempty"`
	Visibility       string                         `json:"visibility"`
	Discoverability  string                         `json:"discoverability,omitempty"`
	GitRepo          string                         `json:"git_repo,omitempty"`
	GitBranch        string                         `json:"git_branch,omitempty"`
	Verdict          string                         `json:"verdict,omitempty"`
	Score            *int                           `json:"score,omitempty"`
	Summary          string                         `json:"summary"`
	WebPath          string                         `json:"web_path"`
	SharePath        string                         `json:"share_path,omitempty"`
	Markdown         string                         `json:"markdown,omitempty"`
	SectionsJSON     string                         `json:"sections_json,omitempty"`
	ExtraArtifacts   map[string]string              `json:"extra_artifacts,omitempty"`
	UpdatedAt        string                         `json:"updated_at"`
	UpdatedUnix      int64                          `json:"updated_unix"`
	ExternalSafe     bool                           `json:"external_safe,omitempty"`
	Tasks            []PluginTask                   `json:"tasks"`
	OpenTaskCount    int                            `json:"open_task_count"`
	DoneTaskCount    int                            `json:"done_task_count"`
	Comments         []tenant.PluginComment         `json:"comments,omitempty"`
	CommentCount     int                            `json:"comment_count"`
	MediaAnnotations []tenant.PluginMediaAnnotation `json:"media_annotations,omitempty"`
	StrokeCount      int                            `json:"stroke_count,omitempty"`
}

type ListFilter struct {
	PluginID      string
	View          string
	Query         string
	Status        string
	Repo          string
	OnlyOpenTasks bool
	Limit         int
}

func ParseReference(defaultPlugin, rawPlugin, rawID string) (pluginID, cleanID, repoHint string) {
	pluginID = strings.ToLower(strings.TrimSpace(rawPlugin))
	if pluginID == "" {
		pluginID = strings.ToLower(strings.TrimSpace(defaultPlugin))
	}
	cleanID = strings.TrimSpace(rawID)
	if strings.HasPrefix(cleanID, "http://") || strings.HasPrefix(cleanID, "https://") {
		if u, err := url.Parse(cleanID); err == nil {
			cleanID = u.Path
		}
	}
	cleanID = strings.TrimPrefix(cleanID, "/c/")
	cleanID = strings.TrimPrefix(cleanID, "/app/marketplace/lastlook/")
	cleanID = strings.Trim(cleanID, "/")
	if pluginID == "" {
		pluginID = tenant.PluginLastLook
	}
	return pluginID, cleanID, ""
}

func LorePageTargetID(repoKey, slug string) string {
	return "page:" + strings.TrimSpace(repoKey) + ":" + strings.TrimSpace(slug)
}

func TechRadarBlipTargetID(techKey string) string {
	return "blip:" + strings.TrimSpace(techKey)
}

func ResolveDoc(ctx context.Context, db *tenant.DB, p tenant.Principal, pluginID, rawID string, allowPublic bool) (PluginDoc, error) {
	if db == nil {
		return PluginDoc{}, tenant.ErrNotFound
	}
	pid, cleanID, _ := ParseReference(pluginID, pluginID, rawID)
	if pid != tenant.PluginLastLook {
		return PluginDoc{}, tenant.ErrNotFound
	}
	if p.OrgID != "" {
		if doc, err := db.GetLastLookDocument(ctx, p, cleanID); err == nil {
			return HydrateCollab(ctx, db, FromLastLookDoc(doc, false)), nil
		} else if !allowPublic {
			return PluginDoc{}, err
		}
	}
	if allowPublic {
		if doc, err := db.GetPublicLastLookDocument(ctx, cleanID); err == nil {
			return HydrateCollab(ctx, db, FromLastLookDoc(doc, p.OrgID == "" || p.OrgID != doc.OrgID)), nil
		}
	}
	if p.OrgID != "" && db.LastLookDocExistsInOrg(ctx, p.OrgID, cleanID) {
		return PluginDoc{}, tenant.ErrForbidden
	}
	return PluginDoc{}, tenant.ErrNotFound
}

func ListDocs(ctx context.Context, db *tenant.DB, p tenant.Principal, f ListFilter) ([]PluginDoc, error) {
	if db == nil {
		return nil, nil
	}
	if f.PluginID != "" && !strings.EqualFold(f.PluginID, tenant.PluginLastLook) {
		return nil, nil
	}
	limit := f.Limit
	if limit <= 0 || limit > 100 {
		limit = 25
	}
	view := strings.ToLower(strings.TrimSpace(f.View))
	if view == "" || view == "all" {
		view = "mine"
	}
	docs, err := db.ListLastLookDocuments(ctx, p, tenant.LastLookFilter{
		View:   view,
		Query:  f.Query,
		Status: f.Status,
		Repo:   f.Repo,
		Limit:  limit,
	})
	if err != nil {
		return nil, err
	}
	out := make([]PluginDoc, 0, len(docs))
	for _, d := range docs {
		pd := HydrateCollab(ctx, db, FromLastLookDoc(d, false))
		if f.OnlyOpenTasks && pd.OpenTaskCount == 0 {
			continue
		}
		out = append(out, pd)
	}
	return out, nil
}

func FromLastLookDoc(doc tenant.LastLookDocument, externalSafe bool) PluginDoc {
	owner := doc.OwnerEmail
	if externalSafe {
		owner = ""
	}
	sharePath := ""
	if doc.ShareID != "" {
		sharePath = "/c/" + doc.ShareID
	}
	title := strings.TrimSpace(doc.Title)
	if title == "" {
		title = "LastLook · " + doc.SessionID
	}
	return PluginDoc{
		PluginID:        tenant.PluginLastLook,
		PluginName:      "LastLook",
		OrgID:           doc.OrgID,
		TargetID:        doc.SessionID,
		SessionID:       doc.SessionID,
		ShareID:         doc.ShareID,
		Kind:            "session_doc",
		Revision:        doc.SessionRevision,
		Status:          doc.Status,
		Title:           title,
		OwnerEmail:      owner,
		Visibility:      doc.Visibility,
		Discoverability: doc.Discoverability,
		GitRepo:         doc.GitRepo,
		GitBranch:       doc.GitBranch,
		Verdict:         doc.Verdict,
		Summary:         doc.TLDR,
		WebPath:         "/app/marketplace/lastlook/" + doc.SessionID,
		SharePath:       sharePath,
		Markdown:        doc.Markdown,
		SectionsJSON:    doc.SectionsJSON,
		UpdatedAt:       doc.UpdatedAt,
		UpdatedUnix:     doc.UpdatedUnix,
		ExternalSafe:    externalSafe,
	}
}

func HydrateCollab(ctx context.Context, db *tenant.DB, doc PluginDoc) PluginDoc {
	tasks := ExtractTasks(doc)
	var states map[string]tenant.PluginTaskState
	var comments []tenant.PluginComment
	var mediaAnns []tenant.PluginMediaAnnotation
	if db != nil && doc.OrgID != "" && doc.TargetID != "" {
		states, _ = db.ListPluginTaskStates(ctx, doc.OrgID, doc.PluginID, doc.TargetID)
		comments, _ = db.ListPluginComments(ctx, doc.OrgID, doc.PluginID, doc.TargetID)
		mediaAnns, _ = db.ListPluginMediaAnnotations(ctx, doc.OrgID, doc.PluginID, doc.TargetID)
	}
	byTask := map[string][]tenant.PluginComment{}
	var docComments []tenant.PluginComment
	for _, c := range comments {
		if strings.TrimSpace(c.TaskID) != "" {
			byTask[c.TaskID] = append(byTask[c.TaskID], c)
		} else {
			docComments = append(docComments, c)
		}
	}
	openCount, doneCount := 0, 0
	for i := range tasks {
		tasks[i].Index = i + 1
		tasks[i].PluginID = doc.PluginID
		tasks[i].TargetID = doc.TargetID
		tasks[i].SessionID = doc.SessionID
		if st, ok := states[tasks[i].ID]; ok {
			tasks[i].Done = st.Done
			tasks[i].ResolutionNote = st.ResolutionNote
			tasks[i].UpdatedBy = st.UpdatedBy
			tasks[i].UpdatedByKind = st.UpdatedByKind
			tasks[i].UpdatedAt = st.UpdatedAt
		}
		if tc := byTask[tasks[i].ID]; len(tc) > 0 {
			tasks[i].Comments = tc
			tasks[i].CommentCount = len(tc)
		}
		if tasks[i].Done {
			doneCount++
		} else {
			openCount++
		}
	}
	doc.Tasks = tasks
	doc.OpenTaskCount = openCount
	doc.DoneTaskCount = doneCount
	doc.Comments = docComments
	doc.CommentCount = len(comments)
	doc.MediaAnnotations = mediaAnns
	return doc
}

func ExtractTasks(doc PluginDoc) []PluginTask {
	if doc.PluginID != tenant.PluginLastLook {
		return nil
	}
	var st lastlook.StructuredLastLook
	_ = json.Unmarshal([]byte(doc.SectionsJSON), &st)
	findings := st.WhatLastLookCaught
	if len(findings) == 0 {
		findings = st.WhatsTheLastLook
	}
	var out []PluginTask
	for i, f := range findings {
		sev := strings.ToLower(strings.TrimSpace(f.Severity))
		if sev == "verified" {
			continue
		}
		title := strings.TrimSpace(f.Title)
		if title == "" {
			title = fmt.Sprintf("Resolve LastLook finding #%d", i+1)
		}
		out = append(out, PluginTask{
			ID:          fmt.Sprintf("lastlook-finding-%d", len(out)+1),
			Severity:    sev,
			Category:    strings.TrimSpace(f.Category),
			Title:       title,
			Problem:     fmt.Sprintf("LastLook flagged a %s-severity finding during pre-merge review.", sev),
			Evidence:    f.Evidence,
			Remediation: "Investigate the finding, add or fix automated tests, and re-run verification commands.",
			StepRef:     f.StepRef,
			PromptName:  fmt.Sprintf("fix-lastlook-%d", len(out)+1),
			Prompt:      fmt.Sprintf("Resolve LastLook finding %q: %s", title, f.Evidence),
		})
	}
	if len(out) == 0 {
		out = append(out, PluginTask{
			ID:          "lastlook-signoff-1",
			Severity:    "low",
			Category:    "Merge Readiness",
			Title:       "Run final pre-merge test verification & sign off LastLook",
			Problem:     "Confirm all session changes build cleanly and pass tests prior to merge.",
			Remediation: "Run the repository test suite and record merge sign-off.",
			PromptName:  "lastlook-signoff-1",
			Prompt:      "Run the repository test suite and verify the session changes are ready to merge.",
		})
	}
	return out
}
