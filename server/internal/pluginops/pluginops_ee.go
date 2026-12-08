//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise

// Package pluginops unifies reading plugin documents, extracting identified
// tasks/problems, generating ready-made AI prompts, and merging human + MCP
// comments and task completion states across all 11 Session Marketplace plugins.
package pluginops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"

	"github.com/23Step/23step/server/ee/auditplugins"
	"github.com/23Step/23step/server/internal/lastlook"
	"github.com/23Step/23step/server/ee/debtradar"
	"github.com/23Step/23step/server/ee/guidecraft"
	"github.com/23Step/23step/server/ee/lore"
	"github.com/23Step/23step/server/ee/polygraph"
	"github.com/23Step/23step/server/ee/schemawatch"
	"github.com/23Step/23step/server/ee/shiplog"
	"github.com/23Step/23step/server/ee/skilled"
	"github.com/23Step/23step/server/ee/stride"
	"github.com/23Step/23step/server/ee/techradar"
	"github.com/23Step/23step/server/internal/tenant"
	"github.com/23Step/23step/server/ee/testforge"
)

// PluginInfo describes routing and display metadata for a Session Marketplace plugin.
type PluginInfo struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Tagline     string `json:"tagline"`
	AppPrefix   string `json:"app_prefix"`
	SharePrefix string `json:"share_prefix"`
}

// AllPlugins returns metadata for all 11 active Session Marketplace plugins in catalog order.
func AllPlugins() []PluginInfo {
	ids := tenant.AllCollabPluginIDs
	out := make([]PluginInfo, 0, len(ids))
	for _, id := range ids {
		if info, ok := LookupPlugin(id); ok {
			out = append(out, info)
		}
	}
	return out
}

// LookupPlugin returns routing and display metadata for pluginID.
func LookupPlugin(pluginID string) (PluginInfo, bool) {
	id, ok := tenant.ValidCollabPluginID(pluginID)
	if !ok {
		return PluginInfo{}, false
	}
	switch id {
	case tenant.PluginLastLook:
		return PluginInfo{ID: id, Name: "LastLook", Tagline: "Pre-merge review, diff triage & caught gaps", AppPrefix: "/app/marketplace/lastlook", SharePrefix: "/c/"}, true
	case tenant.PluginAegis:
		return PluginInfo{ID: id, Name: "Aegis", Tagline: "Application security, OWASP & secret boundary audit", AppPrefix: "/app/marketplace/aegis", SharePrefix: "/a/"}, true
	case tenant.PluginAttest:
		return PluginInfo{ID: id, Name: "Attest", Tagline: "SOC 2, GDPR, ISO 27001 & privacy compliance attestation", AppPrefix: "/app/marketplace/attest", SharePrefix: "/t/"}, true
	case tenant.PluginLore:
		return PluginInfo{ID: id, Name: "ADR", Tagline: "On-demand, concise Architecture Decision Records (context, diagram, rejected options & trade-offs)", AppPrefix: "/app/marketplace/adr", SharePrefix: "/l/"}, true
	case tenant.PluginStride:
		return PluginInfo{ID: id, Name: "Stride", Tagline: "Agent execution efficiency, churn hotspots & AGENTS.md rules", AppPrefix: "/app/marketplace/stride", SharePrefix: "/e/"}, true
	case tenant.PluginDebtRadar:
		return PluginInfo{ID: id, Name: "DebtRadar", Tagline: "Pre-merge shortcut, unlogged workaround & hidden-debt scanner", AppPrefix: "/app/marketplace/debtradar", SharePrefix: "/d/"}, true
	case tenant.PluginPolygraph:
		return PluginInfo{ID: id, Name: "Polygraph", Tagline: "Independent anti-sabotage, say-vs-do & silent tampering lie detector", AppPrefix: "/app/marketplace/polygraph", SharePrefix: "/p/"}, true
	case tenant.PluginGuideCraft:
		return PluginInfo{ID: id, Name: "GuideCraft", Tagline: "Annotated step-by-step product guides & customer walkthroughs", AppPrefix: "/app/marketplace/guidecraft", SharePrefix: "/g/"}, true
	case tenant.PluginSchemaWatch:
		return PluginInfo{ID: id, Name: "SchemaWatch", Tagline: "API, database migration & contract compatibility check", AppPrefix: "/app/marketplace/schemawatch", SharePrefix: "/w/"}, true
	case tenant.PluginTestForge:
		return PluginInfo{ID: id, Name: "TestForge", Tagline: "Runnable Playwright/Cypress E2E & unit regression suites", AppPrefix: "/app/marketplace/testforge", SharePrefix: "/f/"}, true
	case tenant.PluginShipLog:
		return PluginInfo{ID: id, Name: "ShipLog", Tagline: "Multi-audience release notes, enablement & rollout checklist", AppPrefix: "/app/marketplace/shiplog", SharePrefix: "/r/"}, true
	case tenant.PluginTechRadar:
		return PluginInfo{ID: id, Name: "TechRadar", Tagline: "Living technology sonar blips, migrations & session sweeps", AppPrefix: "/app/marketplace/techradar", SharePrefix: "/n/"}, true
	case tenant.PluginSkilled:
		return PluginInfo{ID: id, Name: "Skilled", Tagline: "On-demand reusable SKILL.md distilled from one or multiple sessions", AppPrefix: "/app/marketplace/skilled", SharePrefix: "/k/"}, true
	default:
		return PluginInfo{}, false
	}
}

// PluginTask is one actionable task, finding, regression, drift item, or rollout check
// identified by a plugin, paired with a self-contained ready-made coding-agent prompt
// and live human/MCP completion + comment state.
type PluginTask struct {
	ID             string                 `json:"id"`
	PluginID       string                 `json:"plugin_id"`
	TargetID       string                 `json:"target_id"`
	SessionID      string                 `json:"session_id,omitempty"`
	Index          int                    `json:"index"`
	Severity       string                 `json:"severity"` // critical, high, medium, low, advisory, action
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

// PluginDoc is the unified representation of any plugin document or living wiki page.
type PluginDoc struct {
	PluginID        string                 `json:"plugin_id"`
	PluginName      string                 `json:"plugin_name"`
	OrgID           string                 `json:"org_id,omitempty"`
	TargetID        string                 `json:"target_id"`
	SessionID       string                 `json:"session_id,omitempty"`
	ShareID         string                 `json:"share_id,omitempty"`
	Kind            string                 `json:"kind"` // "session_doc" or "wiki_page"
	RepoKey         string                 `json:"repo_key,omitempty"`
	Slug            string                 `json:"slug,omitempty"`
	Revision        int                    `json:"revision"`
	Status          string                 `json:"status"`
	Title           string                 `json:"title"`
	OwnerEmail      string                 `json:"owner_email,omitempty"`
	Visibility      string                 `json:"visibility"`
	Discoverability string                 `json:"discoverability,omitempty"`
	GitRepo         string                 `json:"git_repo,omitempty"`
	GitBranch       string                 `json:"git_branch,omitempty"`
	Verdict         string                 `json:"verdict,omitempty"`
	Score           *int                   `json:"score,omitempty"`
	Summary         string                 `json:"summary"`
	WebPath         string                 `json:"web_path"`
	SharePath       string                 `json:"share_path,omitempty"`
	Markdown        string                 `json:"markdown,omitempty"`
	SectionsJSON    string                 `json:"sections_json,omitempty"`
	ExtraArtifacts  map[string]string      `json:"extra_artifacts,omitempty"`
	UpdatedAt       string                 `json:"updated_at"`
	UpdatedUnix     int64                  `json:"updated_unix"`
	ExternalSafe    bool                   `json:"external_safe,omitempty"`
	Tasks           []PluginTask           `json:"tasks"`
	OpenTaskCount   int                    `json:"open_task_count"`
	DoneTaskCount   int                    `json:"done_task_count"`
	Comments         []tenant.PluginComment         `json:"comments,omitempty"`
	CommentCount     int                            `json:"comment_count"`
	MediaAnnotations []tenant.PluginMediaAnnotation `json:"media_annotations,omitempty"`
	StrokeCount      int                            `json:"stroke_count,omitempty"`
}

// ListFilter controls unified listing across one plugin or all 11 plugins.
type ListFilter struct {
	PluginID      string
	View          string // "mine", "shared", "org", "team", "squad", "all"
	Query         string
	Status        string
	Repo          string
	OnlyOpenTasks bool
	Limit         int
}

// ParseReference normalizes user- or agent-supplied plugin + document identifiers,
// accepting raw session IDs, share IDs, Lore `page:<repo>:<slug>` targets, or full URLs/paths.
func ParseReference(defaultPlugin, rawPlugin, rawID string) (pluginID, cleanID, repoHint string) {
	pluginID = strings.ToLower(strings.TrimSpace(rawPlugin))
	if pluginID == "" {
		pluginID = strings.ToLower(strings.TrimSpace(defaultPlugin))
	}
	s := strings.TrimSpace(rawID)
	if s == "" {
		return pluginID, "", ""
	}
	if strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "/") {
		if u, err := url.Parse(s); err == nil {
			p := strings.Trim(u.Path, "/")
			q := u.Query()
			if rk := strings.TrimSpace(q.Get("repo")); rk != "" {
				repoHint = rk
			}
			parts := strings.Split(p, "/")
			switch {
			case len(parts) >= 3 && parts[0] == "app" && parts[1] == "marketplace":
				if pid, ok := tenant.ValidCollabPluginID(parts[2]); ok {
					if pluginID == "" {
						pluginID = pid
					}
					if len(parts) >= 4 && parts[3] != "" {
						cleanID = strings.TrimSuffix(parts[3], ".json")
						cleanID = strings.TrimSuffix(cleanID, ".md")
					} else if pg := strings.TrimSpace(q.Get("page")); pg != "" {
						cleanID = pg
					} else if syncID := strings.TrimSpace(q.Get("sync")); syncID != "" {
						cleanID = syncID
					} else if bl := strings.TrimSpace(q.Get("blip")); bl != "" {
						cleanID = "blip:" + strings.ToLower(bl)
					}
				}
			case len(parts) >= 2:
				shortMap := map[string]string{
					"c": tenant.PluginLastLook,
					"a": tenant.PluginAegis,
					"t": tenant.PluginAttest,
					"l": tenant.PluginLore,
					"e": tenant.PluginStride,
					"d": tenant.PluginDebtRadar,
					"p": tenant.PluginPolygraph,
					"g": tenant.PluginGuideCraft,
					"w": tenant.PluginSchemaWatch,
					"f": tenant.PluginTestForge,
					"r": tenant.PluginShipLog,
					"n": tenant.PluginTechRadar,
					"k": tenant.PluginSkilled,
				}
				if pid, ok := shortMap[parts[0]]; ok {
					if pluginID == "" {
						pluginID = pid
					}
					cleanID = strings.TrimSuffix(parts[1], ".json")
					cleanID = strings.TrimSuffix(cleanID, ".md")
				}
			}
		}
	}
	if cleanID == "" {
		cleanID = s
	}
	if strings.HasPrefix(cleanID, "page:") {
		rest := strings.TrimPrefix(cleanID, "page:")
		if idx := strings.LastIndex(rest, ":"); idx > 0 {
			repoHint = rest[:idx]
			cleanID = "page:" + rest
		}
	}
	return pluginID, cleanID, repoHint
}

// LorePageTargetID returns the canonical collaboration target_id for an evergreen Lore wiki page.
func LorePageTargetID(repoKey, slug string) string {
	rk := strings.TrimSpace(repoKey)
	if rk == "" {
		rk = "workspace"
	}
	return "page:" + rk + ":" + strings.ToLower(strings.TrimSpace(slug))
}

// TechRadarBlipTargetID returns the canonical collaboration target_id for a living TechRadar blip.
func TechRadarBlipTargetID(techKey string) string {
	return "blip:" + strings.ToLower(strings.TrimSpace(techKey))
}

// ResolveDoc loads a single plugin document (or Lore wiki page), enforces caller access
// (with optional public share fallback when allowPublic is true), extracts its identified
// tasks + ready-made prompts, and merges live task completion states and comments.
func ResolveDoc(ctx context.Context, db *tenant.DB, p tenant.Principal, pluginID, rawID string, allowPublic bool) (PluginDoc, error) {
	if db == nil {
		return PluginDoc{}, tenant.ErrNotFound
	}
	pid, cleanID, repoHint := ParseReference("", pluginID, rawID)
	if cleanID == "" {
		return PluginDoc{}, tenant.ErrNotFound
	}
	if pid == "" {
		// Auto-detect across plugins in caller's org when plugin was omitted.
		for _, candidate := range tenant.AllCollabPluginIDs {
			doc, err := resolveSinglePluginDoc(ctx, db, p, candidate, cleanID, repoHint, allowPublic)
			if err == nil {
				return HydrateCollab(ctx, db, doc), nil
			}
		}
		return PluginDoc{}, tenant.ErrNotFound
	}
	validPID, ok := tenant.ValidCollabPluginID(pid)
	if !ok {
		return PluginDoc{}, tenant.ErrNotFound
	}
	doc, err := resolveSinglePluginDoc(ctx, db, p, validPID, cleanID, repoHint, allowPublic)
	if err != nil {
		return PluginDoc{}, err
	}
	return HydrateCollab(ctx, db, doc), nil
}

// HydrateCollab populates Tasks (with ready-made prompts + persisted Done states), Comments, and MediaAnnotations on doc.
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
	return applyCollabState(doc, tasks, states, comments, mediaAnns)
}

func applyCollabState(doc PluginDoc, tasks []PluginTask, states map[string]tenant.PluginTaskState, comments []tenant.PluginComment, mediaAnns []tenant.PluginMediaAnnotation) PluginDoc {
	if comments == nil {
		comments = []tenant.PluginComment{}
	}
	if mediaAnns == nil {
		mediaAnns = []tenant.PluginMediaAnnotation{}
	}
	strokeTotal := 0
	for _, ma := range mediaAnns {
		strokeTotal += len(ma.Strokes)
	}
	byTask := map[string][]tenant.PluginComment{}
	for _, c := range comments {
		if c.TaskID != "" {
			byTask[c.TaskID] = append(byTask[c.TaskID], c)
		}
	}
	openCnt, doneCnt := 0, 0
	for i := range tasks {
		if st, ok := states[tasks[i].ID]; ok {
			tasks[i].Done = st.Done
			tasks[i].ResolutionNote = st.ResolutionNote
			tasks[i].UpdatedBy = st.UpdatedBy
			tasks[i].UpdatedByKind = st.UpdatedByKind
			tasks[i].UpdatedAt = st.UpdatedAt
		}
		tComments := byTask[tasks[i].ID]
		if tComments == nil {
			tComments = []tenant.PluginComment{}
		}
		tasks[i].Comments = tComments
		tasks[i].CommentCount = len(tComments)
		if tasks[i].Done {
			doneCnt++
		} else {
			openCnt++
		}
	}
	if tasks == nil {
		tasks = []PluginTask{}
	}
	doc.Tasks = tasks
	doc.OpenTaskCount = openCnt
	doc.DoneTaskCount = doneCnt
	doc.Comments = comments
	doc.CommentCount = len(comments)
	doc.MediaAnnotations = mediaAnns
	doc.StrokeCount = strokeTotal
	return doc
}

// ListDocs lists accessible plugin documents across one plugin or all 11 plugins,
// batch-hydrating task open/done counts and comment counts without N+1 queries.
func ListDocs(ctx context.Context, db *tenant.DB, p tenant.Principal, f ListFilter) ([]PluginDoc, error) {
	if db == nil || p.OrgID == "" {
		return []PluginDoc{}, nil
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 25
	}
	if limit > 100 {
		limit = 100
	}
	view := strings.ToLower(strings.TrimSpace(f.View))
	if view == "" {
		// Org-wide MCP keys (no creator email) see "mine" (all org items via CanViewPromptChain);
		// user-scoped keys or sessions default to "all" across plugins so shared team/org items appear too.
		view = "all"
	}

	var pluginIDs []string
	if strings.TrimSpace(f.PluginID) != "" && strings.ToLower(strings.TrimSpace(f.PluginID)) != "all" {
		pid, ok := tenant.ValidCollabPluginID(f.PluginID)
		if !ok {
			return nil, tenant.ErrInvalidName
		}
		pluginIDs = []string{pid}
	} else {
		pluginIDs = append(pluginIDs, tenant.AllCollabPluginIDs...)
	}

	perPluginLimit := limit
	if len(pluginIDs) > 1 && perPluginLimit < 15 {
		perPluginLimit = 15
	}

	var all []PluginDoc
	for _, pid := range pluginIDs {
		docs, err := listPluginRaw(ctx, db, p, pid, view, f.Query, f.Status, f.Repo, perPluginLimit)
		if err != nil || len(docs) == 0 {
			continue
		}
		targets := make([]string, 0, len(docs))
		for _, d := range docs {
			targets = append(targets, d.TargetID)
		}
		stateBatch := db.ListPluginTaskStatesBatch(ctx, p.OrgID, pid, targets)
		commentCounts := db.CountPluginCommentsBatch(ctx, p.OrgID, pid, targets)
		for _, d := range docs {
			tasks := ExtractTasks(d)
			stMap := stateBatch[d.TargetID]
			openCnt, doneCnt := 0, 0
			for i := range tasks {
				if st, ok := stMap[tasks[i].ID]; ok {
					tasks[i].Done = st.Done
					tasks[i].ResolutionNote = st.ResolutionNote
					tasks[i].UpdatedBy = st.UpdatedBy
					tasks[i].UpdatedByKind = st.UpdatedByKind
					tasks[i].UpdatedAt = st.UpdatedAt
				}
				if tasks[i].Done {
					doneCnt++
				} else {
					openCnt++
				}
			}
			d.Tasks = tasks
			d.OpenTaskCount = openCnt
			d.DoneTaskCount = doneCnt
			d.CommentCount = commentCounts[d.TargetID]
			if f.OnlyOpenTasks && d.OpenTaskCount == 0 {
				continue
			}
			all = append(all, d)
		}
	}

	sort.SliceStable(all, func(i, j int) bool {
		if all[i].UpdatedUnix != all[j].UpdatedUnix {
			return all[i].UpdatedUnix > all[j].UpdatedUnix
		}
		if all[i].PluginID != all[j].PluginID {
			return all[i].PluginID < all[j].PluginID
		}
		return all[i].TargetID < all[j].TargetID
	})
	if len(all) > limit {
		all = all[:limit]
	}
	if all == nil {
		all = []PluginDoc{}
	}
	return all, nil
}

func feedViewForPlugin(pluginID, view string) string {
	switch view {
	case "mine", "squad", "team", "org", "shared":
		return view
	case "all":
		if pluginID == tenant.PluginLore || pluginID == tenant.PluginShipLog || pluginID == tenant.PluginTechRadar {
			return "all"
		}
		return ""
	default:
		return "mine"
	}
}

func listPluginRaw(ctx context.Context, db *tenant.DB, p tenant.Principal, pid, view, query, status, repo string, limit int) ([]PluginDoc, error) {
	fv := feedViewForPlugin(pid, view)
	viewsToMerge := []string{fv}
	if fv == "" {
		viewsToMerge = []string{"mine", "shared"}
	}
	seen := map[string]bool{}
	var out []PluginDoc

	switch pid {
	case tenant.PluginLastLook:
		for _, v := range viewsToMerge {
			rows, err := db.ListLastLookDocuments(ctx, p, tenant.LastLookFilter{View: v, Query: query, Status: status, Repo: repo, Limit: limit})
			if err != nil {
				return nil, err
			}
			for _, r := range rows {
				if !seen[r.SessionID] {
					seen[r.SessionID] = true
					out = append(out, FromLastLookDoc(r, false))
				}
			}
		}
	case tenant.PluginAegis, tenant.PluginAttest:
		for _, v := range viewsToMerge {
			rows, err := db.ListAuditDocuments(ctx, p, tenant.AuditFilter{PluginID: pid, View: v, Query: query, Status: status, Repo: repo, Limit: limit})
			if err != nil {
				return nil, err
			}
			for _, r := range rows {
				if !seen[r.SessionID] {
					seen[r.SessionID] = true
					out = append(out, FromAuditDoc(r, false))
				}
			}
		}
	case tenant.PluginLore:
		syncs, err := db.ListLoreSyncs(ctx, p, tenant.LoreFilter{View: fv, Query: query, Status: status, RepoKey: repo, Limit: limit})
		if err != nil {
			return nil, err
		}
		for _, r := range syncs {
			if !seen[r.SessionID] {
				seen[r.SessionID] = true
				out = append(out, FromLoreSync(r, false))
			}
		}
		if status == "" || status == "ready" {
			pages, perr := db.ListLorePages(ctx, p, tenant.LoreFilter{View: fv, Query: query, RepoKey: repo, Limit: limit})
			if perr == nil {
				for _, pg := range pages {
					tid := LorePageTargetID(pg.RepoKey, pg.Slug)
					if !seen[tid] {
						seen[tid] = true
						out = append(out, FromLorePage(pg, false))
					}
				}
			}
		}
	case tenant.PluginStride:
		for _, v := range viewsToMerge {
			rows, err := db.ListStrideDocuments(ctx, p, tenant.StrideFilter{View: v, Query: query, Status: status, Repo: repo, Limit: limit})
			if err != nil {
				return nil, err
			}
			for _, r := range rows {
				if !seen[r.SessionID] {
					seen[r.SessionID] = true
					out = append(out, FromStrideDoc(r, false))
				}
			}
		}
	case tenant.PluginSchemaWatch:
		for _, v := range viewsToMerge {
			rows, err := db.ListSchemaWatchDocuments(ctx, p, tenant.SchemaWatchFilter{View: v, Query: query, Status: status, Repo: repo, Limit: limit})
			if err != nil {
				return nil, err
			}
			for _, r := range rows {
				if !seen[r.SessionID] {
					seen[r.SessionID] = true
					out = append(out, FromSchemaWatchDoc(r, false))
				}
			}
		}
	case tenant.PluginTestForge:
		for _, v := range viewsToMerge {
			rows, err := db.ListTestForgeDocuments(ctx, p, tenant.TestForgeFilter{View: v, Query: query, Status: status, Repo: repo, Limit: limit})
			if err != nil {
				return nil, err
			}
			for _, r := range rows {
				if !seen[r.SessionID] {
					seen[r.SessionID] = true
					out = append(out, FromTestForgeDoc(r, false))
				}
			}
		}
	case tenant.PluginShipLog:
		rows, err := db.ListShipLogDocuments(ctx, p, tenant.ShipLogFilter{View: fv, Query: query, Status: status, RepoKey: repo, Limit: limit})
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			if !seen[r.SessionID] {
				seen[r.SessionID] = true
				out = append(out, FromShipLogDoc(r, false))
			}
		}
	case tenant.PluginDebtRadar:
		for _, v := range viewsToMerge {
			rows, err := db.ListDebtRadarDocuments(ctx, p, tenant.DebtRadarFilter{View: v, Query: query, Status: status, Repo: repo, Limit: limit})
			if err != nil {
				return nil, err
			}
			for _, r := range rows {
				if !seen[r.SessionID] {
					seen[r.SessionID] = true
					out = append(out, FromDebtRadarDoc(r, false))
				}
			}
		}
	case tenant.PluginPolygraph:
		for _, v := range viewsToMerge {
			rows, err := db.ListPolygraphDocuments(ctx, p, tenant.PolygraphFilter{View: v, Query: query, Status: status, Repo: repo, Limit: limit})
			if err != nil {
				return nil, err
			}
			for _, r := range rows {
				if !seen[r.SessionID] {
					seen[r.SessionID] = true
					out = append(out, FromPolygraphDoc(r, false))
				}
			}
		}
	case tenant.PluginGuideCraft:
		for _, v := range viewsToMerge {
			rows, err := db.ListGuideCraftDocuments(ctx, p, tenant.GuideCraftFilter{View: v, Query: query, Status: status, Repo: repo, Limit: limit})
			if err != nil {
				return nil, err
			}
			for _, r := range rows {
				if !seen[r.SessionID] {
					seen[r.SessionID] = true
					out = append(out, FromGuideCraftDoc(r, false))
				}
			}
		}
	case tenant.PluginTechRadar:
		sweepView := fv
		if sweepView == "all" {
			sweepView = "mine"
		}
		sweepViews := []string{sweepView}
		if fv == "all" {
			sweepViews = []string{"mine", "shared"}
		}
		for _, sv := range sweepViews {
			sweeps, err := db.ListTechRadarSweeps(ctx, p, tenant.TechRadarFilter{View: sv, Query: query, Status: status, RepoKey: repo, Limit: limit})
			if err != nil {
				return nil, err
			}
			for _, sw := range sweeps {
				if !seen[sw.SessionID] {
					seen[sw.SessionID] = true
					out = append(out, FromTechRadarSweep(sw, false))
				}
			}
		}
		if status == "" || status == "ready" {
			if blips, berr := db.ListTechRadarBlips(ctx, p, tenant.TechRadarFilter{View: fv, Query: query, RepoKey: repo, Limit: limit}); berr == nil {
				for _, b := range blips {
					tid := TechRadarBlipTargetID(b.TechKey)
					if !seen[tid] {
						seen[tid] = true
						out = append(out, FromTechRadarBlip(b, false))
					}
				}
			}
		}
	case tenant.PluginSkilled:
		for _, v := range viewsToMerge {
			rows, err := db.ListSkilledDocuments(ctx, p, tenant.SkilledFilter{View: v, Query: query, Status: status, Repo: repo, Limit: limit})
			if err != nil {
				return nil, err
			}
			for _, r := range rows {
				if !seen[r.SessionID] {
					seen[r.SessionID] = true
					out = append(out, FromSkilledDoc(r, false))
				}
			}
		}
	}
	return out, nil
}

func resolveSinglePluginDoc(ctx context.Context, db *tenant.DB, p tenant.Principal, pid, cleanID, repoHint string, allowPublic bool) (PluginDoc, error) {
	switch pid {
	case tenant.PluginLastLook:
		if p.OrgID != "" {
			if doc, err := db.GetLastLookDocument(ctx, p, cleanID); err == nil {
				return FromLastLookDoc(doc, false), nil
			} else if !allowPublic || errors.Is(err, tenant.ErrForbidden) && !allowPublic {
				return PluginDoc{}, err
			}
		}
		if allowPublic {
			if doc, err := db.GetPublicLastLookDocument(ctx, cleanID); err == nil {
				return FromLastLookDoc(doc, p.OrgID == "" || p.OrgID != doc.OrgID), nil
			}
		}
		if p.OrgID != "" && db.LastLookDocExistsInOrg(ctx, p.OrgID, cleanID) {
			return PluginDoc{}, tenant.ErrForbidden
		}
		return PluginDoc{}, tenant.ErrNotFound

	case tenant.PluginAegis, tenant.PluginAttest:
		if p.OrgID != "" {
			if doc, err := db.GetAuditDocument(ctx, p, pid, cleanID); err == nil {
				return FromAuditDoc(doc, false), nil
			} else if !allowPublic {
				return PluginDoc{}, err
			}
		}
		if allowPublic {
			if doc, err := db.GetPublicAuditDocument(ctx, pid, cleanID); err == nil {
				return FromAuditDoc(doc, p.OrgID == "" || p.OrgID != doc.OrgID), nil
			}
		}
		if p.OrgID != "" && db.AuditDocExistsInOrg(ctx, p.OrgID, pid, cleanID) {
			return PluginDoc{}, tenant.ErrForbidden
		}
		return PluginDoc{}, tenant.ErrNotFound

	case tenant.PluginLore:
		// Support explicit "page:<repo>:<slug>" OR "<repo>/<slug>" OR session sync ID OR page share_id / slug.
		pageLookupSlug := ""
		pageRepo := repoHint
		if strings.HasPrefix(cleanID, "page:") {
			rest := strings.TrimPrefix(cleanID, "page:")
			if idx := strings.LastIndex(rest, ":"); idx > 0 {
				pageRepo = rest[:idx]
				pageLookupSlug = rest[idx+1:]
			} else {
				pageLookupSlug = rest
			}
		}
		if pageLookupSlug != "" {
			if p.OrgID != "" {
				if pg, err := db.GetLorePage(ctx, p, pageLookupSlug, pageRepo); err == nil {
					return FromLorePage(pg, false), nil
				} else if !allowPublic {
					return PluginDoc{}, err
				}
			}
			if allowPublic {
				if pg, err := db.GetPublicLorePage(ctx, pageLookupSlug); err == nil {
					return FromLorePage(pg, p.OrgID == "" || p.OrgID != pg.OrgID), nil
				}
			}
			return PluginDoc{}, tenant.ErrNotFound
		}
		if p.OrgID != "" {
			if syncDoc, err := db.GetLoreSync(ctx, p, cleanID); err == nil {
				return FromLoreSync(syncDoc, false), nil
			}
			if pg, err := db.GetLorePage(ctx, p, cleanID, pageRepo); err == nil {
				return FromLorePage(pg, false), nil
			}
		}
		if allowPublic {
			if syncDoc, err := db.GetPublicLoreSync(ctx, cleanID); err == nil {
				return FromLoreSync(syncDoc, p.OrgID == "" || p.OrgID != syncDoc.OrgID), nil
			}
			if pg, err := db.GetPublicLorePage(ctx, cleanID); err == nil {
				return FromLorePage(pg, p.OrgID == "" || p.OrgID != pg.OrgID), nil
			}
		}
		if p.OrgID != "" && db.LoreSyncExistsInOrg(ctx, p.OrgID, cleanID) {
			return PluginDoc{}, tenant.ErrForbidden
		}
		return PluginDoc{}, tenant.ErrNotFound

	case tenant.PluginStride:
		if p.OrgID != "" {
			if doc, err := db.GetStrideDocument(ctx, p, cleanID); err == nil {
				return FromStrideDoc(doc, false), nil
			} else if !allowPublic {
				return PluginDoc{}, err
			}
		}
		if allowPublic {
			if doc, err := db.GetPublicStrideDocument(ctx, cleanID); err == nil {
				return FromStrideDoc(doc, p.OrgID == "" || p.OrgID != doc.OrgID), nil
			}
		}
		if p.OrgID != "" && db.StrideDocExistsInOrg(ctx, p.OrgID, cleanID) {
			return PluginDoc{}, tenant.ErrForbidden
		}
		return PluginDoc{}, tenant.ErrNotFound

	case tenant.PluginSchemaWatch:
		if p.OrgID != "" {
			if doc, err := db.GetSchemaWatchDocument(ctx, p, cleanID); err == nil {
				return FromSchemaWatchDoc(doc, false), nil
			} else if !allowPublic {
				return PluginDoc{}, err
			}
		}
		if allowPublic {
			if doc, err := db.GetPublicSchemaWatchDocument(ctx, cleanID); err == nil {
				return FromSchemaWatchDoc(doc, p.OrgID == "" || p.OrgID != doc.OrgID), nil
			}
		}
		if p.OrgID != "" && db.SchemaWatchDocExistsInOrg(ctx, p.OrgID, cleanID) {
			return PluginDoc{}, tenant.ErrForbidden
		}
		return PluginDoc{}, tenant.ErrNotFound

	case tenant.PluginTestForge:
		if p.OrgID != "" {
			if doc, err := db.GetTestForgeDocument(ctx, p, cleanID); err == nil {
				return FromTestForgeDoc(doc, false), nil
			} else if !allowPublic {
				return PluginDoc{}, err
			}
		}
		if allowPublic {
			if doc, err := db.GetPublicTestForgeDocument(ctx, cleanID); err == nil {
				return FromTestForgeDoc(doc, p.OrgID == "" || p.OrgID != doc.OrgID), nil
			}
		}
		if p.OrgID != "" && db.TestForgeDocExistsInOrg(ctx, p.OrgID, cleanID) {
			return PluginDoc{}, tenant.ErrForbidden
		}
		return PluginDoc{}, tenant.ErrNotFound

	case tenant.PluginShipLog:
		if p.OrgID != "" {
			if doc, err := db.GetShipLogDocument(ctx, p, cleanID); err == nil {
				return FromShipLogDoc(doc, false), nil
			} else if !allowPublic {
				return PluginDoc{}, err
			}
		}
		if allowPublic {
			if doc, err := db.GetPublicShipLogDocument(ctx, cleanID); err == nil {
				return FromShipLogDoc(doc, p.OrgID == "" || p.OrgID != doc.OrgID), nil
			}
		}
		if p.OrgID != "" && db.ShipLogDocExistsInOrg(ctx, p.OrgID, cleanID) {
			return PluginDoc{}, tenant.ErrForbidden
		}
		return PluginDoc{}, tenant.ErrNotFound

	case tenant.PluginDebtRadar:
		if p.OrgID != "" {
			if doc, err := db.GetDebtRadarDocument(ctx, p, cleanID); err == nil {
				return FromDebtRadarDoc(doc, false), nil
			} else if !allowPublic {
				return PluginDoc{}, err
			}
		}
		if allowPublic {
			if doc, err := db.GetPublicDebtRadarDocument(ctx, cleanID); err == nil {
				return FromDebtRadarDoc(doc, p.OrgID == "" || p.OrgID != doc.OrgID), nil
			}
		}
		if p.OrgID != "" && db.DebtRadarDocExistsInOrg(ctx, p.OrgID, cleanID) {
			return PluginDoc{}, tenant.ErrForbidden
		}
		return PluginDoc{}, tenant.ErrNotFound

	case tenant.PluginPolygraph:
		if p.OrgID != "" {
			if doc, err := db.GetPolygraphDocument(ctx, p, cleanID); err == nil {
				return FromPolygraphDoc(doc, false), nil
			} else if !allowPublic {
				return PluginDoc{}, err
			}
		}
		if allowPublic {
			if doc, err := db.GetPublicPolygraphDocument(ctx, cleanID); err == nil {
				return FromPolygraphDoc(doc, p.OrgID == "" || p.OrgID != doc.OrgID), nil
			}
		}
		if p.OrgID != "" && db.PolygraphDocExistsInOrg(ctx, p.OrgID, cleanID) {
			return PluginDoc{}, tenant.ErrForbidden
		}
		return PluginDoc{}, tenant.ErrNotFound

	case tenant.PluginGuideCraft:
		if p.OrgID != "" {
			if doc, err := db.GetGuideCraftDocument(ctx, p, cleanID); err == nil {
				return FromGuideCraftDoc(doc, false), nil
			} else if !allowPublic {
				return PluginDoc{}, err
			}
		}
		if allowPublic {
			if doc, err := db.GetPublicGuideCraftDocument(ctx, cleanID); err == nil {
				return FromGuideCraftDoc(doc, p.OrgID == "" || p.OrgID != doc.OrgID), nil
			}
		}
		if p.OrgID != "" && db.GuideCraftDocExistsInOrg(ctx, p.OrgID, cleanID) {
			return PluginDoc{}, tenant.ErrForbidden
		}
		return PluginDoc{}, tenant.ErrNotFound

	case tenant.PluginTechRadar:
		blipKey := ""
		if strings.HasPrefix(cleanID, "blip:") {
			blipKey = strings.TrimPrefix(cleanID, "blip:")
		}
		if blipKey != "" {
			if p.OrgID != "" {
				if b, err := db.GetTechRadarBlip(ctx, p, blipKey); err == nil {
					return FromTechRadarBlip(b, false), nil
				} else if !allowPublic {
					return PluginDoc{}, err
				}
			}
			if allowPublic {
				if b, err := db.GetPublicTechRadarBlip(ctx, blipKey); err == nil {
					return FromTechRadarBlip(b, p.OrgID == "" || p.OrgID != b.OrgID), nil
				}
			}
			return PluginDoc{}, tenant.ErrNotFound
		}
		if p.OrgID != "" {
			if sw, err := db.GetTechRadarSweep(ctx, p, cleanID); err == nil {
				return FromTechRadarSweep(sw, false), nil
			}
			if b, err := db.GetTechRadarBlip(ctx, p, cleanID); err == nil {
				return FromTechRadarBlip(b, false), nil
			}
		}
		if allowPublic {
			if sw, err := db.GetPublicTechRadarSweep(ctx, cleanID); err == nil {
				return FromTechRadarSweep(sw, p.OrgID == "" || p.OrgID != sw.OrgID), nil
			}
			if b, err := db.GetPublicTechRadarBlip(ctx, cleanID); err == nil {
				return FromTechRadarBlip(b, p.OrgID == "" || p.OrgID != b.OrgID), nil
			}
		}
		if p.OrgID != "" && db.TechRadarSweepExistsInOrg(ctx, p.OrgID, cleanID) {
			return PluginDoc{}, tenant.ErrForbidden
		}
		return PluginDoc{}, tenant.ErrNotFound

	case tenant.PluginSkilled:
		if p.OrgID != "" {
			if doc, err := db.GetSkilledDocument(ctx, p, cleanID); err == nil {
				return FromSkilledDoc(doc, false), nil
			} else if !allowPublic {
				return PluginDoc{}, err
			}
		}
		if allowPublic {
			if doc, err := db.GetPublicSkilledDocument(ctx, cleanID); err == nil {
				return FromSkilledDoc(doc, p.OrgID == "" || p.OrgID != doc.OrgID), nil
			}
		}
		if p.OrgID != "" && db.SkilledDocExistsInOrg(ctx, p.OrgID, cleanID) {
			return PluginDoc{}, tenant.ErrForbidden
		}
		return PluginDoc{}, tenant.ErrNotFound
	}
	return PluginDoc{}, tenant.ErrNotFound
}

// Converters from concrete tenant plugin documents into unified PluginDoc.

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

func FromAuditDoc(doc tenant.AuditDocument, externalSafe bool) PluginDoc {
	info, _ := LookupPlugin(doc.PluginID)
	owner := doc.OwnerEmail
	if externalSafe {
		owner = ""
	}
	score := doc.Score
	sharePath := ""
	if doc.ShareID != "" {
		sharePath = info.SharePrefix + doc.ShareID
	}
	title := strings.TrimSpace(doc.Title)
	if title == "" {
		title = info.Name + " Report · " + doc.SessionID
	}
	extra := map[string]string{}
	if strings.TrimSpace(doc.AttestationJSON) != "" && doc.AttestationJSON != "{}" {
		extra["attestation_json"] = doc.AttestationJSON
	}
	return PluginDoc{
		PluginID:        doc.PluginID,
		PluginName:      info.Name,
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
		Score:           &score,
		Summary:         doc.Summary,
		WebPath:         info.AppPrefix + "/" + doc.SessionID,
		SharePath:       sharePath,
		Markdown:        doc.Markdown,
		SectionsJSON:    doc.SectionsJSON,
		ExtraArtifacts:  extra,
		UpdatedAt:       doc.UpdatedAt,
		UpdatedUnix:     doc.UpdatedUnix,
		ExternalSafe:    externalSafe,
	}
}

func FromLoreSync(doc tenant.LoreSync, externalSafe bool) PluginDoc {
	owner := doc.OwnerEmail
	if externalSafe {
		owner = ""
	}
	sharePath := ""
	if doc.ShareID != "" {
		sharePath = "/l/" + doc.ShareID
	}
	title := strings.TrimSpace(doc.Title)
	if title == "" {
		title = "ADR · " + doc.SessionID
	}
	verdict := "ADR"
	var extra map[string]string
	var st lore.StructuredLoreSync
	if err := json.Unmarshal([]byte(doc.SyncJSON), &st); err == nil && st.ADR != nil {
		verdict = lore.NormalizeADRStatus(st.ADR.Status, lore.ADRStatusProposed)
		if h := strings.TrimSpace(lore.CompileADRHandoff(firstNonEmpty(st.RepoKey, doc.RepoKey), st.ADR)); h != "" {
			extra = map[string]string{"agent_handoff": h}
		}
	} else if doc.PagesCreated > 0 || doc.PagesUpdated > 0 {
		verdict = fmt.Sprintf("+%d created · ~%d updated", doc.PagesCreated, doc.PagesUpdated)
	}
	return PluginDoc{
		PluginID:        tenant.PluginLore,
		PluginName:      "ADR",
		OrgID:           doc.OrgID,
		TargetID:        doc.SessionID,
		SessionID:       doc.SessionID,
		ShareID:         doc.ShareID,
		Kind:            "session_doc",
		RepoKey:         doc.RepoKey,
		Revision:        doc.SessionRevision,
		Status:          doc.Status,
		Title:           title,
		OwnerEmail:      owner,
		Visibility:      doc.Visibility,
		Discoverability: doc.Discoverability,
		GitRepo:         doc.GitRepo,
		GitBranch:       doc.GitBranch,
		Verdict:         verdict,
		Summary:         doc.Summary,
		WebPath:         "/app/marketplace/adr/" + doc.SessionID,
		SharePath:       sharePath,
		Markdown:        doc.Markdown,
		SectionsJSON:    doc.SyncJSON,
		ExtraArtifacts:  extra,
		UpdatedAt:       doc.UpdatedAt,
		UpdatedUnix:     doc.UpdatedUnix,
		ExternalSafe:    externalSafe,
	}
}

func FromLorePage(pg tenant.LorePage, externalSafe bool) PluginDoc {
	owner := pg.OwnerEmail
	if externalSafe {
		owner = ""
	}
	sharePath := ""
	if pg.ShareID != "" {
		sharePath = "/l/" + pg.ShareID
	}
	title := strings.TrimSpace(pg.Title)
	if title == "" {
		title = pg.Slug
	}
	webPath := "/app/marketplace/adr?repo=" + url.QueryEscape(pg.RepoKey) + "&page=" + url.QueryEscape(pg.Slug)
	var extra map[string]string
	var payload lore.StoredPagePayload
	if err := json.Unmarshal([]byte(pg.PageJSON), &payload); err == nil {
		if handoff := strings.TrimSpace(lore.CompileAgentHandoff(pg.RepoKey, title, pg.Summary, payload)); handoff != "" {
			extra = map[string]string{"agent_handoff": handoff}
		}
	}
	return PluginDoc{
		PluginID:        tenant.PluginLore,
		PluginName:      "ADR",
		OrgID:           pg.OrgID,
		TargetID:        LorePageTargetID(pg.RepoKey, pg.Slug),
		SessionID:       pg.LastSessionID,
		ShareID:         pg.ShareID,
		Kind:            "wiki_page",
		RepoKey:         pg.RepoKey,
		Slug:            pg.Slug,
		Revision:        pg.Revision,
		Status:          "ready",
		Title:           title,
		OwnerEmail:      owner,
		Visibility:      pg.Visibility,
		Discoverability: pg.Discoverability,
		GitRepo:         pg.RepoKey,
		Verdict:         pg.Category + " · rev " + fmt.Sprintf("%d", pg.Revision),
		Summary:         pg.Summary,
		WebPath:         webPath,
		SharePath:       sharePath,
		Markdown:        pg.Markdown,
		SectionsJSON:    pg.PageJSON,
		ExtraArtifacts:  extra,
		UpdatedAt:       pg.UpdatedAt,
		UpdatedUnix:     pg.UpdatedUnix,
		ExternalSafe:    externalSafe,
	}
}

func FromStrideDoc(doc tenant.StrideDocument, externalSafe bool) PluginDoc {
	owner := doc.OwnerEmail
	if externalSafe {
		owner = ""
	}
	score := doc.Score
	sharePath := ""
	if doc.ShareID != "" {
		sharePath = "/e/" + doc.ShareID
	}
	title := strings.TrimSpace(doc.Title)
	if title == "" {
		title = "Stride Audit · " + doc.SessionID
	}
	extra := map[string]string{}
	if strings.TrimSpace(doc.AgentsMD) != "" {
		extra["agents_md"] = doc.AgentsMD
	}
	return PluginDoc{
		PluginID:        tenant.PluginStride,
		PluginName:      "Stride",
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
		Score:           &score,
		Summary:         doc.TLDR,
		WebPath:         "/app/marketplace/stride/" + doc.SessionID,
		SharePath:       sharePath,
		Markdown:        doc.Markdown,
		SectionsJSON:    doc.SectionsJSON,
		ExtraArtifacts:  extra,
		UpdatedAt:       doc.UpdatedAt,
		UpdatedUnix:     doc.UpdatedUnix,
		ExternalSafe:    externalSafe,
	}
}

func FromSchemaWatchDoc(doc tenant.SchemaWatchDocument, externalSafe bool) PluginDoc {
	owner := doc.OwnerEmail
	if externalSafe {
		owner = ""
	}
	score := doc.Score
	sharePath := ""
	if doc.ShareID != "" {
		sharePath = "/w/" + doc.ShareID
	}
	title := strings.TrimSpace(doc.Title)
	if title == "" {
		title = "SchemaWatch Check · " + doc.SessionID
	}
	extra := map[string]string{}
	if strings.TrimSpace(doc.UpgradeNotes) != "" {
		extra["upgrade_notes"] = doc.UpgradeNotes
	}
	return PluginDoc{
		PluginID:        tenant.PluginSchemaWatch,
		PluginName:      "SchemaWatch",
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
		Score:           &score,
		Summary:         doc.TLDR,
		WebPath:         "/app/marketplace/schemawatch/" + doc.SessionID,
		SharePath:       sharePath,
		Markdown:        doc.Markdown,
		SectionsJSON:    doc.SectionsJSON,
		ExtraArtifacts:  extra,
		UpdatedAt:       doc.UpdatedAt,
		UpdatedUnix:     doc.UpdatedUnix,
		ExternalSafe:    externalSafe,
	}
}

func FromTestForgeDoc(doc tenant.TestForgeDocument, externalSafe bool) PluginDoc {
	owner := doc.OwnerEmail
	if externalSafe {
		owner = ""
	}
	score := doc.Score
	sharePath := ""
	if doc.ShareID != "" {
		sharePath = "/f/" + doc.ShareID
	}
	title := strings.TrimSpace(doc.Title)
	if title == "" {
		title = "TestForge Suite · " + doc.SessionID
	}
	extra := map[string]string{}
	if strings.TrimSpace(doc.PlaywrightSpec) != "" {
		extra["playwright_spec"] = doc.PlaywrightSpec
	}
	if strings.TrimSpace(doc.CypressSpec) != "" {
		extra["cypress_spec"] = doc.CypressSpec
	}
	if strings.TrimSpace(doc.UnitTestCode) != "" {
		extra["unit_test_code"] = doc.UnitTestCode
	}
	return PluginDoc{
		PluginID:        tenant.PluginTestForge,
		PluginName:      "TestForge",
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
		Score:           &score,
		Summary:         doc.TLDR,
		WebPath:         "/app/marketplace/testforge/" + doc.SessionID,
		SharePath:       sharePath,
		Markdown:        doc.Markdown,
		SectionsJSON:    doc.SectionsJSON,
		ExtraArtifacts:  extra,
		UpdatedAt:       doc.UpdatedAt,
		UpdatedUnix:     doc.UpdatedUnix,
		ExternalSafe:    externalSafe,
	}
}

func FromShipLogDoc(doc tenant.ShipLogDocument, externalSafe bool) PluginDoc {
	owner := doc.OwnerEmail
	md := doc.Markdown
	sections := doc.SectionsJSON
	extra := map[string]string{}
	if externalSafe {
		owner = ""
		md = doc.CustomerMarkdown
		var st shiplog.StructuredShipLog
		if json.Unmarshal([]byte(doc.SectionsJSON), &st) == nil {
			st.Enablement = shiplog.EnablementPlaybook{}
			st.Engineering = shiplog.TechnicalUpgradeNotes{}
			st.GitRepo = ""
			st.GitBranch = ""
			if b, err := json.Marshal(st); err == nil {
				sections = string(b)
			}
		}
	} else {
		if strings.TrimSpace(doc.CustomerMarkdown) != "" {
			extra["customer_markdown"] = doc.CustomerMarkdown
		}
		if strings.TrimSpace(doc.EnablementMarkdown) != "" {
			extra["enablement_markdown"] = doc.EnablementMarkdown
		}
		if strings.TrimSpace(doc.EngineeringMarkdown) != "" {
			extra["engineering_markdown"] = doc.EngineeringMarkdown
		}
	}
	sharePath := ""
	if doc.ShareID != "" {
		sharePath = "/r/" + doc.ShareID
	}
	title := strings.TrimSpace(doc.ReleaseHeadline)
	if title == "" {
		title = strings.TrimSpace(doc.Title)
	}
	if title == "" {
		title = "ShipLog Release · " + doc.SessionID
	}
	verdict := doc.ChangeKind
	if doc.VersionTag != "" {
		verdict = doc.VersionTag + " · " + verdict
	}
	return PluginDoc{
		PluginID:        tenant.PluginShipLog,
		PluginName:      "ShipLog",
		OrgID:           doc.OrgID,
		TargetID:        doc.SessionID,
		SessionID:       doc.SessionID,
		ShareID:         doc.ShareID,
		Kind:            "session_doc",
		RepoKey:         doc.RepoKey,
		Revision:        doc.SessionRevision,
		Status:          doc.Status,
		Title:           title,
		OwnerEmail:      owner,
		Visibility:      doc.Visibility,
		Discoverability: doc.Discoverability,
		GitRepo:         doc.GitRepo,
		GitBranch:       doc.GitBranch,
		Verdict:         verdict,
		Summary:         doc.Summary,
		WebPath:         "/app/marketplace/shiplog/" + doc.SessionID,
		SharePath:       sharePath,
		Markdown:        md,
		SectionsJSON:    sections,
		ExtraArtifacts:  extra,
		UpdatedAt:       doc.UpdatedAt,
		UpdatedUnix:     doc.UpdatedUnix,
		ExternalSafe:    externalSafe,
	}
}

func FromDebtRadarDoc(doc tenant.DebtRadarDocument, externalSafe bool) PluginDoc {
	owner := doc.OwnerEmail
	if externalSafe {
		owner = ""
	}
	score := doc.Score
	sharePath := ""
	if doc.ShareID != "" {
		sharePath = "/d/" + doc.ShareID
	}
	title := strings.TrimSpace(doc.Title)
	if title == "" {
		title = "DebtRadar Scan · " + doc.SessionID
	}
	extra := map[string]string{}
	if strings.TrimSpace(doc.ChecklistMD) != "" {
		extra["checklist_md"] = doc.ChecklistMD
	}
	return PluginDoc{
		PluginID:        tenant.PluginDebtRadar,
		PluginName:      "DebtRadar",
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
		Score:           &score,
		Summary:         doc.TLDR,
		WebPath:         "/app/marketplace/debtradar/" + doc.SessionID,
		SharePath:       sharePath,
		Markdown:        doc.Markdown,
		SectionsJSON:    doc.SectionsJSON,
		ExtraArtifacts:  extra,
		UpdatedAt:       doc.UpdatedAt,
		UpdatedUnix:     doc.UpdatedUnix,
		ExternalSafe:    externalSafe,
	}
}

func FromPolygraphDoc(doc tenant.PolygraphDocument, externalSafe bool) PluginDoc {
	owner := doc.OwnerEmail
	if externalSafe {
		owner = ""
	}
	score := doc.Score
	sharePath := ""
	if doc.ShareID != "" {
		sharePath = "/p/" + doc.ShareID
	}
	title := strings.TrimSpace(doc.Title)
	if title == "" {
		title = "Polygraph Audit · " + doc.SessionID
	}
	extra := map[string]string{}
	if strings.TrimSpace(doc.ChecklistMD) != "" {
		extra["checklist_md"] = doc.ChecklistMD
	}
	return PluginDoc{
		PluginID:        tenant.PluginPolygraph,
		PluginName:      "Polygraph",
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
		Score:           &score,
		Summary:         doc.TLDR,
		WebPath:         "/app/marketplace/polygraph/" + doc.SessionID,
		SharePath:       sharePath,
		Markdown:        doc.Markdown,
		SectionsJSON:    doc.SectionsJSON,
		ExtraArtifacts:  extra,
		UpdatedAt:       doc.UpdatedAt,
		UpdatedUnix:     doc.UpdatedUnix,
		ExternalSafe:    externalSafe,
	}
}

func FromGuideCraftDoc(doc tenant.GuideCraftDocument, externalSafe bool) PluginDoc {
	owner := doc.OwnerEmail
	if externalSafe {
		owner = ""
	}
	score := doc.ReadinessScore
	sharePath := ""
	if doc.ShareID != "" {
		sharePath = "/g/" + doc.ShareID
	}
	title := strings.TrimSpace(doc.Title)
	if title == "" {
		title = "GuideCraft Guide · " + doc.SessionID
	}
	extra := map[string]string{}
	if strings.TrimSpace(doc.EmbedHTML) != "" {
		extra["embed_html"] = doc.EmbedHTML
	}
	return PluginDoc{
		PluginID:        tenant.PluginGuideCraft,
		PluginName:      "GuideCraft",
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
		Score:           &score,
		Summary:         doc.Summary,
		WebPath:         "/app/marketplace/guidecraft/" + doc.SessionID,
		SharePath:       sharePath,
		Markdown:        doc.Markdown,
		SectionsJSON:    doc.SectionsJSON,
		ExtraArtifacts:  extra,
		UpdatedAt:       doc.UpdatedAt,
		UpdatedUnix:     doc.UpdatedUnix,
		ExternalSafe:    externalSafe,
	}
}

func FromSkilledDoc(doc tenant.SkilledDocument, externalSafe bool) PluginDoc {
	owner := doc.OwnerEmail
	if externalSafe {
		owner = ""
	}
	score := doc.QualityScore
	sharePath := ""
	if doc.ShareID != "" {
		sharePath = "/k/" + doc.ShareID
	}
	title := strings.TrimSpace(doc.Title)
	if title == "" {
		title = firstNonEmpty(doc.SkillName, "Skilled · "+doc.SessionID)
	}
	extra := map[string]string{}
	if strings.TrimSpace(doc.SkillName) != "" {
		extra["skill_name"] = doc.SkillName
	}
	if strings.TrimSpace(doc.RecommendedScope) != "" {
		extra["recommended_scope"] = doc.RecommendedScope
	}
	if len(doc.SourceSessionIDs) > 0 && !externalSafe {
		extra["source_session_ids"] = strings.Join(doc.SourceSessionIDs, ",")
	}
	return PluginDoc{
		PluginID:        tenant.PluginSkilled,
		PluginName:      "Skilled",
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
		Score:           &score,
		Summary:         firstNonEmpty(doc.Summary, doc.Description),
		WebPath:         "/app/marketplace/skilled/" + doc.SessionID,
		SharePath:       sharePath,
		Markdown:        doc.Markdown,
		SectionsJSON:    doc.SectionsJSON,
		ExtraArtifacts:  extra,
		UpdatedAt:       doc.UpdatedAt,
		UpdatedUnix:     doc.UpdatedUnix,
		ExternalSafe:    externalSafe,
	}
}

func FromTechRadarSweep(doc tenant.TechRadarSweep, externalSafe bool) PluginDoc {
	owner := doc.OwnerEmail
	if externalSafe {
		owner = ""
	}
	sharePath := ""
	if doc.ShareID != "" {
		sharePath = "/n/" + doc.ShareID
	}
	title := strings.TrimSpace(doc.Title)
	if title == "" {
		title = "TechRadar Sweep · " + doc.SessionID
	}
	verdict := fmt.Sprintf("+%d new · %d moved · %d updated", doc.BlipsCreated, doc.BlipsMoved, doc.BlipsUpdated)
	return PluginDoc{
		PluginID:        tenant.PluginTechRadar,
		PluginName:      "TechRadar",
		OrgID:           doc.OrgID,
		TargetID:        doc.SessionID,
		SessionID:       doc.SessionID,
		ShareID:         doc.ShareID,
		Kind:            "session_doc",
		RepoKey:         doc.RepoKey,
		Revision:        doc.SessionRevision,
		Status:          doc.Status,
		Title:           title,
		OwnerEmail:      owner,
		Visibility:      doc.Visibility,
		Discoverability: doc.Discoverability,
		GitRepo:         doc.GitRepo,
		GitBranch:       doc.GitBranch,
		Verdict:         verdict,
		Summary:         doc.Summary,
		WebPath:         "/app/marketplace/techradar/" + doc.SessionID,
		SharePath:       sharePath,
		Markdown:        doc.Markdown,
		SectionsJSON:    doc.SweepJSON,
		UpdatedAt:       doc.UpdatedAt,
		UpdatedUnix:     doc.UpdatedUnix,
		ExternalSafe:    externalSafe,
	}
}

func FromTechRadarBlip(b tenant.TechRadarBlip, externalSafe bool) PluginDoc {
	owner := b.OwnerEmail
	if externalSafe {
		owner = ""
	}
	conf := b.Confidence
	sharePath := ""
	if b.ShareID != "" {
		sharePath = "/n/" + b.ShareID
	}
	title := strings.TrimSpace(b.Name)
	if title == "" {
		title = b.TechKey
	}
	return PluginDoc{
		PluginID:        tenant.PluginTechRadar,
		PluginName:      "TechRadar",
		OrgID:           b.OrgID,
		TargetID:        TechRadarBlipTargetID(b.TechKey),
		SessionID:       b.LastSessionID,
		ShareID:         b.ShareID,
		Kind:            "radar_blip",
		RepoKey:         b.LastRepoKey,
		Slug:            b.TechKey,
		Revision:        b.Revision,
		Status:          "ready",
		Title:           title,
		OwnerEmail:      owner,
		Visibility:      b.Visibility,
		Discoverability: b.Discoverability,
		Verdict:         techradar.RingLabel(b.Ring) + " · " + techradar.QuadrantLabel(b.Quadrant),
		Score:           &conf,
		Summary:         b.Summary,
		WebPath:         "/app/marketplace/techradar?blip=" + url.QueryEscape(b.TechKey),
		SharePath:       sharePath,
		SectionsJSON:    b.BlipJSON,
		ExtraArtifacts: map[string]string{
			"ring":         b.Ring,
			"quadrant":     b.Quadrant,
			"movement":     b.Movement,
			"migrating_to": b.MigratingTo,
			"version_hint": b.VersionHint,
		},
		UpdatedAt:    b.UpdatedAt,
		UpdatedUnix:  b.UpdatedUnix,
		ExternalSafe: externalSafe,
	}
}

// ExtractTasks deterministically extracts identified tasks/problems and builds
// ready-made coding-agent prompts for all 11 plugins.
func ExtractTasks(doc PluginDoc) []PluginTask {
	if doc.Status != "" && doc.Status != "ready" {
		return []PluginTask{}
	}
	var tasks []PluginTask
	switch doc.PluginID {
	case tenant.PluginLastLook:
		tasks = extractLastLookTasks(doc)
	case tenant.PluginAegis:
		tasks = extractAuditTasks(doc, "aegis")
	case tenant.PluginAttest:
		tasks = extractAuditTasks(doc, "attest")
	case tenant.PluginLore:
		tasks = extractLoreTasks(doc)
	case tenant.PluginStride:
		tasks = extractStrideTasks(doc)
	case tenant.PluginDebtRadar:
		tasks = extractDebtRadarTasks(doc)
	case tenant.PluginPolygraph:
		tasks = extractPolygraphTasks(doc)
	case tenant.PluginGuideCraft:
		tasks = extractGuideCraftTasks(doc)
	case tenant.PluginSchemaWatch:
		tasks = extractSchemaWatchTasks(doc)
	case tenant.PluginTestForge:
		tasks = extractTestForgeTasks(doc)
	case tenant.PluginShipLog:
		tasks = extractShipLogTasks(doc)
	case tenant.PluginTechRadar:
		tasks = extractTechRadarTasks(doc)
	case tenant.PluginSkilled:
		tasks = extractSkilledTasks(doc)
	}
	for i := range tasks {
		tasks[i].Index = i + 1
		tasks[i].PluginID = doc.PluginID
		tasks[i].TargetID = doc.TargetID
		tasks[i].SessionID = doc.SessionID
		tasks[i].Severity = normalizeSeverity(tasks[i].Severity)
		tasks[i].PromptName = fmt.Sprintf("23step_%s_%s", doc.PluginID, tasks[i].ID)
		if tasks[i].Prompt == "" {
			tasks[i].Prompt = buildAgentPrompt(doc, tasks[i])
		}
	}
	if tasks == nil {
		tasks = []PluginTask{}
	}
	return tasks
}

func normalizeSeverity(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "critical":
		return "critical"
	case "high", "breaking", "fail":
		return "high"
	case "medium", "review", "advisory", "drift":
		return "medium"
	case "low":
		return "low"
	default:
		return "action"
	}
}

func slugToken(raw string, max int) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastDash = false
		} else if !lastDash && b.Len() > 0 {
			b.WriteByte('-')
			lastDash = true
		}
		if max > 0 && b.Len() >= max {
			break
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "item"
	}
	return out
}

func buildAgentPrompt(doc PluginDoc, t PluginTask) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You are resolving an identified %s (%s) task from 23step.\n\n", doc.PluginName, doc.PluginID)
	fmt.Fprintf(&b, "## Context\n")
	fmt.Fprintf(&b, "- Plugin: `%s` (%s)\n", doc.PluginID, doc.PluginName)
	fmt.Fprintf(&b, "- Document: %s (`%s`)\n", oneLine(doc.Title, 160), doc.TargetID)
	if doc.GitRepo != "" {
		if doc.GitBranch != "" {
			fmt.Fprintf(&b, "- Repository / Branch: `%s` (`%s`)\n", doc.GitRepo, doc.GitBranch)
		} else {
			fmt.Fprintf(&b, "- Repository: `%s`\n", doc.GitRepo)
		}
	}
	if doc.Verdict != "" {
		fmt.Fprintf(&b, "- Current Verdict: %s\n", doc.Verdict)
	}
	fmt.Fprintf(&b, "- Task ID: `%s` [%s · %s]\n\n", t.ID, strings.ToUpper(t.Severity), oneLine(t.Category, 80))

	fmt.Fprintf(&b, "## Identified Task / Problem\n")
	fmt.Fprintf(&b, "**%s**\n", oneLine(t.Title, 220))
	if t.Problem != "" && t.Problem != t.Title {
		fmt.Fprintf(&b, "%s\n", strings.TrimSpace(t.Problem))
	}
	if t.TargetFile != "" {
		fmt.Fprintf(&b, "\n- Primary Target File: `%s`\n", t.TargetFile)
	}
	if t.Command != "" {
		fmt.Fprintf(&b, "- Verification / Runner Command: `%s`\n", t.Command)
	}
	if t.Evidence != "" {
		fmt.Fprintf(&b, "\n## Grounded Session Evidence\n%s\n", strings.TrimSpace(t.Evidence))
	}
	if t.Remediation != "" {
		fmt.Fprintf(&b, "\n## Required Action & Implementation Guidance\n%s\n", strings.TrimSpace(t.Remediation))
	}

	fmt.Fprintf(&b, "\n## Execution Checklist\n")
	fmt.Fprintf(&b, "1. Inspect the relevant code and tests in the workspace before making edits.\n")
	fmt.Fprintf(&b, "2. Implement the minimal, root-cause fix or artifact required to resolve `%s`.\n", t.ID)
	if t.Command != "" {
		fmt.Fprintf(&b, "3. Run `%s` (plus relevant unit/integration tests) and confirm zero regressions.\n", t.Command)
	} else {
		fmt.Fprintf(&b, "3. Run the relevant test suite and build checks to verify the change end-to-end.\n")
	}
	fmt.Fprintf(&b, "4. If 23step Plugin MCP tools are connected, call `complete_plugin_task` with `plugin: %q`, `id: %q`, `task_id: %q`, `done: true`, and a concise `note` summarizing the fix (or `comment_plugin` if blocked).\n",
		doc.PluginID, doc.TargetID, t.ID)
	return b.String()
}

func oneLine(s string, max int) string {
	s = strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	if max > 0 && len(s) > max {
		return s[:max-1] + "…"
	}
	return s
}

func extractLastLookTasks(doc PluginDoc) []PluginTask {
	var st lastlook.StructuredLastLook
	_ = json.Unmarshal([]byte(doc.SectionsJSON), &st)
	findings := st.WhatLastLookCaught
	if len(findings) == 0 {
		findings = st.WhatsTheLastLook
	}
	var out []PluginTask
	coveredFiles := map[string]bool{}
	fIdx := 0
	for _, f := range findings {
		sev := strings.ToLower(strings.TrimSpace(f.Severity))
		if sev == "verified" {
			continue
		}
		fIdx++
		targetFile := ""
		for _, dt := range st.DiffTriage {
			if dt.File != "" && (strings.Contains(f.Title, dt.File) || strings.Contains(f.Evidence, dt.File)) {
				targetFile = dt.File
				coveredFiles[dt.File] = true
				break
			}
		}
		cat := strings.TrimSpace(f.Category)
		if cat == "" {
			cat = "LastLook Finding"
		}
		t := PluginTask{
			ID:          fmt.Sprintf("lastlook-finding-%d", fIdx),
			Severity:    sev,
			Category:    cat,
			Title:       firstNonEmpty(f.Title, fmt.Sprintf("Resolve %s finding #%d", cat, fIdx)),
			Problem:     fmt.Sprintf("LastLook flagged a %s-severity %s issue during pre-merge review.", firstNonEmpty(sev, "medium"), cat),
			Evidence:    f.Evidence,
			Remediation: "Investigate the unverified surface, regression, or test gap cited in the evidence, add or fix automated tests covering the behavior, and re-run verification commands.",
			TargetFile:  targetFile,
			StepRef:     f.StepRef,
		}
		out = append(out, t)
	}
	rIdx := 0
	for _, dt := range st.DiffTriage {
		if dt.Tier != lastlook.TierMustRead || dt.File == "" || coveredFiles[dt.File] {
			continue
		}
		rIdx++
		if rIdx > 4 {
			break
		}
		out = append(out, PluginTask{
			ID:          fmt.Sprintf("lastlook-mustread-%d", rIdx),
			Severity:    "medium",
			Category:    "Must-Read Diff Verification",
			Title:       fmt.Sprintf("Verify critical diff changes in %s", dt.File),
			Problem:     dt.Summary,
			Evidence:    firstNonEmpty(dt.Rationale, fmt.Sprintf("%s (%s, +%d/-%d lines)", dt.File, dt.Action, dt.LinesAdded, dt.LinesRemoved)),
			Remediation: fmt.Sprintf("Audit all edge cases, error paths, and test coverage in `%s` before merging.", dt.File),
			TargetFile:  dt.File,
		})
	}
	if len(out) == 0 {
		out = append(out, PluginTask{
			ID:          "lastlook-signoff-1",
			Severity:    "low",
			Category:    "Merge Readiness",
			Title:       "Run final pre-merge test verification & sign off LastLook",
			Problem:     firstNonEmpty(doc.Summary, st.TLDR, "Confirm all session changes build cleanly and pass tests prior to merge."),
			Remediation: "Run the repository test suite, confirm git status/diff cleanliness, and record merge sign-off.",
		})
	}
	return out
}

func extractAuditTasks(doc PluginDoc, pluginID string) []PluginTask {
	var st auditplugins.StructuredAudit
	_ = json.Unmarshal([]byte(doc.SectionsJSON), &st)
	var out []PluginTask
	fIdx := 0
	for _, f := range st.Findings {
		sev := strings.ToLower(strings.TrimSpace(f.Severity))
		if sev == "verified" {
			continue
		}
		fIdx++
		idSuffix := slugToken(f.ID, 32)
		if idSuffix == "item" {
			idSuffix = fmt.Sprintf("finding-%d", fIdx)
		}
		id := fmt.Sprintf("%s-%s", pluginID, idSuffix)
		fw := ""
		if len(f.Frameworks) > 0 {
			fw = strings.Join(f.Frameworks, ", ")
		}
		if f.ControlRefs != "" {
			if fw != "" {
				fw += " · " + f.ControlRefs
			} else {
				fw = f.ControlRefs
			}
		}
		cat := strings.TrimSpace(f.Category)
		if cat == "" {
			if pluginID == tenant.PluginAegis {
				cat = "Security Finding"
			} else {
				cat = "Compliance Finding"
			}
		}
		if fw != "" {
			cat = cat + " (" + fw + ")"
		}
		out = append(out, PluginTask{
			ID:          id,
			Severity:    sev,
			Category:    cat,
			Title:       firstNonEmpty(f.Title, fmt.Sprintf("Remediate %s #%d", pluginID, fIdx)),
			Problem:     fmt.Sprintf("%s identified a %s finding requiring remediation.", strings.Title(pluginID), firstNonEmpty(sev, "medium")),
			Evidence:    f.Evidence,
			Remediation: firstNonEmpty(f.Remediation, "Remediate the finding in code/configuration and add an automated test locking in the security/compliance control."),
			TargetFile:  f.JumpFile,
			StepRef:     f.StepRef,
		})
	}
	cIdx := 0
	for _, c := range st.Controls {
		statusLow := strings.ToLower(strings.TrimSpace(c.Status))
		if statusLow == "pass" || statusLow == "" {
			continue
		}
		cIdx++
		if cIdx > 5 {
			break
		}
		sev := c.Severity
		if statusLow == "fail" && (sev == "" || sev == "low") {
			sev = "high"
		}
		out = append(out, PluginTask{
			ID:          fmt.Sprintf("%s-ctrl-%d", pluginID, cIdx),
			Severity:    firstNonEmpty(sev, "medium"),
			Category:    fmt.Sprintf("%s %s", c.Framework, c.ControlID),
			Title:       fmt.Sprintf("Satisfy %s %s (%s): %s", c.Framework, c.ControlID, c.Status, oneLine(c.Requirement, 120)),
			Problem:     c.Requirement,
			Evidence:    c.Evidence,
			Remediation: fmt.Sprintf("Address the %s control gap for %s %s and verify compliance evidence.", c.Status, c.Framework, c.ControlID),
		})
	}
	dIdx := 0
	for _, dlp := range st.DLPChannels {
		sev := strings.ToLower(strings.TrimSpace(dlp.Severity))
		if sev == "" || sev == "verified" {
			continue
		}
		dIdx++
		if dIdx > 4 {
			break
		}
		out = append(out, PluginTask{
			ID:          fmt.Sprintf("%s-dlp-%d", pluginID, dIdx),
			Severity:    sev,
			Category:    "DLP & Boundary Hygiene",
			Title:       fmt.Sprintf("Remediate %s exposure on %s (%s)", strings.ToUpper(sev), dlp.Channel, dlp.Status),
			Problem:     dlp.Detail,
			Evidence:    fmt.Sprintf("Channel: %s · Volume: %s · Status: %s", dlp.Channel, dlp.Volume, dlp.Status),
			Remediation: "Ensure secrets, tokens, and regulated PII are redacted or excluded from logs, prompts, screenshots, and outbound payloads.",
		})
	}
	if len(out) == 0 {
		out = append(out, PluginTask{
			ID:          pluginID + "-verify-1",
			Severity:    "low",
			Category:    "Audit Attestation",
			Title:       fmt.Sprintf("Verify %s score & sign off attestation package", strings.Title(pluginID)),
			Problem:     firstNonEmpty(doc.Summary, st.Summary, "Confirm all security and compliance controls remain passing."),
			Remediation: "Review the attestation summary, run automated security/compliance checks, and record sign-off.",
		})
	}
	return out
}

func loreGapContextEvidence(detail string, onb *lore.LoreOnboarding, decisions []lore.LoreDecision) string {
	var parts []string
	if strings.TrimSpace(detail) != "" {
		parts = append(parts, strings.TrimSpace(detail))
	}
	if onb != nil {
		if len(onb.EntryPoints) > 0 {
			maxEP := len(onb.EntryPoints)
			if maxEP > 4 {
				maxEP = 4
			}
			parts = append(parts, "Entry points: "+strings.Join(onb.EntryPoints[:maxEP], ", "))
		}
		if len(onb.SetupAndRun) > 0 {
			parts = append(parts, "Verify command: `"+onb.SetupAndRun[0]+"`")
		}
	}
	if len(decisions) > 0 {
		parts = append(parts, "Key decision to respect: "+decisions[0].Decision)
	}
	return strings.Join(parts, "\n")
}

func extractLoreTasks(doc PluginDoc) []PluginTask {
	var out []PluginTask
	if doc.Kind == "wiki_page" {
		var payload lore.StoredPagePayload
		_ = json.Unmarshal([]byte(doc.SectionsJSON), &payload)
		seenIDs := map[string]bool{}
		for i, gp := range payload.Gaps {
			if strings.TrimSpace(gp.Title) == "" && strings.TrimSpace(gp.Detail) == "" {
				continue
			}
			tok := slugToken(firstNonEmpty(gp.ID, gp.Title), 36)
			if tok == "item" || seenIDs[tok] {
				tok = fmt.Sprintf("gap-%d", i+1)
			}
			seenIDs[tok] = true
			sev := strings.ToLower(strings.TrimSpace(gp.Severity))
			if sev != "high" && sev != "medium" && sev != "low" {
				sev = "medium"
			}
			cmd := ""
			if payload.Onboarding != nil && len(payload.Onboarding.SetupAndRun) > 0 {
				cmd = payload.Onboarding.SetupAndRun[0]
			}
			out = append(out, PluginTask{
				ID:          "lore-gap-" + tok,
				Severity:    sev,
				Category:    "Open Gap",
				Title:       firstNonEmpty(gp.Title, gp.Detail),
				Problem:     firstNonEmpty(gp.Detail, gp.Title),
				Evidence:    loreGapContextEvidence(gp.Detail, payload.Onboarding, payload.Decisions),
				Remediation: firstNonEmpty(gp.NextStep, fmt.Sprintf("Continue work on %q and verify with repository tests.", firstNonEmpty(gp.Title, doc.Title))),
				TargetFile:  gp.TargetFile,
				Command:     cmd,
			})
		}
		if len(out) > 0 {
			return out
		}
		// Legacy fallback for older Lore pages stored before first-class Gaps.
		sIdx := 0
		for _, sec := range payload.Sections {
			if strings.TrimSpace(sec.Callout) != "" {
				sIdx++
				out = append(out, PluginTask{
					ID:          fmt.Sprintf("lore-callout-%d", sIdx),
					Severity:    "medium",
					Category:    "Documentation Callout",
					Title:       fmt.Sprintf("Verify & sync operational callout in %q", firstNonEmpty(sec.Heading, doc.Title)),
					Problem:     sec.Callout,
					Evidence:    sec.Body,
					Remediation: fmt.Sprintf("Verify that repository documentation (`README.md`, `docs/`, or inline code comments) and implementation match the %q section of Lore page `%s`.", firstNonEmpty(sec.Heading, doc.Title), doc.Slug),
				})
			}
		}
		out = append(out, PluginTask{
			ID:          "lore-sync-" + slugToken(firstNonEmpty(doc.Slug, "page"), 36),
			Severity:    "low",
			Category:    "Living Docs Sync",
			Title:       fmt.Sprintf("Review %q Lore doc & address any remaining follow-ups", doc.Title),
			Problem:     firstNonEmpty(doc.Summary, "Keep feature documentation, onboarding steps, and code aligned."),
			Remediation: fmt.Sprintf("Review Lore page `%s` for accuracy against the current codebase and update docs if anything drifted.", firstNonEmpty(doc.Slug, doc.TargetID)),
		})
		return out
	}

	var st lore.StructuredLoreSync
	_ = json.Unmarshal([]byte(doc.SectionsJSON), &st)
	seenGap := map[string]bool{}
	if st.ADR != nil {
		cmd := ""
		if len(st.ADR.VerifyCommands) > 0 {
			cmd = st.ADR.VerifyCommands[0]
		}
		for qi, q := range st.ADR.OpenQuestions {
			if strings.TrimSpace(q.Title) == "" && strings.TrimSpace(q.Detail) == "" {
				continue
			}
			tok := slugToken(firstNonEmpty(q.ID, q.Title), 40)
			if tok == "item" || seenGap[tok] {
				tok = fmt.Sprintf("q-%d", qi+1)
			}
			seenGap[tok] = true
			sev := strings.ToLower(strings.TrimSpace(q.Severity))
			if sev != "high" && sev != "medium" && sev != "low" {
				sev = "medium"
			}
			out = append(out, PluginTask{
				ID:          "adr-q-" + tok,
				Severity:    sev,
				Category:    "Open Question",
				Title:       firstNonEmpty(q.Title, q.Detail),
				Problem:     firstNonEmpty(q.Detail, q.Title),
				Evidence:    firstNonEmpty(st.ADR.TLDR, st.ADR.Decision),
				Remediation: firstNonEmpty(q.NextStep, fmt.Sprintf("Resolve open question for `%s` and update the ADR status.", firstNonEmpty(st.ADR.Filename, st.ADR.Title))),
				TargetFile:  q.TargetFile,
				Command:     cmd,
			})
		}
		if len(out) > 0 {
			return out
		}
		out = append(out, PluginTask{
			ID:          "adr-review-" + slugToken(firstNonEmpty(st.ADR.Slug, st.ADR.Title, "record"), 36),
			Severity:    "low",
			Category:    "ADR Review",
			Title:       fmt.Sprintf("Review & commit ADR: %s", firstNonEmpty(st.ADR.Title, doc.Title)),
			Problem:     firstNonEmpty(st.ADR.TLDR, doc.Summary, "Confirm the decision, rejected alternatives, and trade-offs reflect team consensus."),
			Evidence:    st.ADR.Decision,
			Remediation: fmt.Sprintf("Commit `%s` to `%s` (or update its status from %s).", firstNonEmpty(st.ADR.Filename, "docs/adr/"), firstNonEmpty(doc.GitRepo, st.RepoKey, "the repo"), firstNonEmpty(st.ADR.Status, lore.ADRStatusProposed)),
			Command:     cmd,
		})
		return out
	}
	for _, pg := range st.Pages {
		for gi, gp := range pg.Gaps {
			if strings.TrimSpace(gp.Title) == "" && strings.TrimSpace(gp.Detail) == "" {
				continue
			}
			tok := slugToken(firstNonEmpty(pg.Slug+"-"+gp.ID, gp.Title), 40)
			if tok == "item" || seenGap[tok] {
				tok = fmt.Sprintf("%s-gap-%d", slugToken(firstNonEmpty(pg.Slug, "page"), 20), gi+1)
			}
			seenGap[tok] = true
			sev := strings.ToLower(strings.TrimSpace(gp.Severity))
			if sev != "high" && sev != "medium" && sev != "low" {
				sev = "medium"
			}
			cmd := ""
			if pg.Onboarding != nil && len(pg.Onboarding.SetupAndRun) > 0 {
				cmd = pg.Onboarding.SetupAndRun[0]
			}
			out = append(out, PluginTask{
				ID:          "lore-gap-" + tok,
				Severity:    sev,
				Category:    "Open Gap",
				Title:       firstNonEmpty(gp.Title, gp.Detail),
				Problem:     firstNonEmpty(gp.Detail, gp.Title),
				Evidence:    loreGapContextEvidence(gp.Detail, pg.Onboarding, pg.Decisions),
				Remediation: firstNonEmpty(gp.NextStep, fmt.Sprintf("Address open gap on `%s` and confirm tests pass.", firstNonEmpty(pg.Slug, pg.Title))),
				TargetFile:  gp.TargetFile,
				Command:     cmd,
			})
		}
	}
	if len(out) > 0 {
		return out
	}
	for i, pg := range st.Pages {
		slug := slugToken(firstNonEmpty(pg.Slug, pg.Title), 36)
		if slug == "item" {
			slug = fmt.Sprintf("page-%d", i+1)
		}
		var callouts []string
		for _, sec := range pg.Sections {
			if strings.TrimSpace(sec.Callout) != "" {
				callouts = append(callouts, sec.Heading+": "+sec.Callout)
			}
		}
		ev := pg.Summary
		if len(callouts) > 0 {
			ev = ev + "\nCallouts:\n- " + strings.Join(callouts, "\n- ")
		}
		sev := "low"
		if len(callouts) > 0 {
			sev = "medium"
		}
		out = append(out, PluginTask{
			ID:          "lore-page-" + slug,
			Severity:    sev,
			Category:    firstNonEmpty(pg.Category, "Feature Docs"),
			Title:       fmt.Sprintf("Review %s Lore doc: %s", pg.Operation, firstNonEmpty(pg.Title, pg.Slug)),
			Problem:     firstNonEmpty(pg.Summary, "Validate feature documentation, decisions, and onboarding context against repository source."),
			Evidence:    ev,
			Remediation: fmt.Sprintf("Verify `%s` (%s) against `%s` and capture any remaining follow-ups or onboarding notes.", pg.Slug, pg.Category, firstNonEmpty(doc.GitRepo, st.RepoKey, "the repo")),
		})
	}
	if len(out) == 0 {
		out = append(out, PluginTask{
			ID:          "lore-verify-1",
			Severity:    "low",
			Category:    "ADR Review",
			Title:       "Review Architecture Decision Record",
			Problem:     firstNonEmpty(doc.Summary, st.Summary, "Confirm the decision, rejected alternatives, and trade-offs reflect team consensus."),
			Remediation: "Verify entry points, decision rationale, and open questions against the repository before committing to docs/adr/.",
		})
	}
	return out
}

func extractStrideTasks(doc PluginDoc) []PluginTask {
	var st stride.StructuredStride
	_ = json.Unmarshal([]byte(doc.SectionsJSON), &st)
	var out []PluginTask

	fIdx := 0
	for _, f := range st.Findings {
		sev := strings.ToLower(strings.TrimSpace(f.Severity))
		if sev == "verified" || strings.EqualFold(f.Category, "Clean Path") {
			continue
		}
		fIdx++
		idSuffix := slugToken(f.ID, 32)
		if idSuffix == "item" {
			idSuffix = fmt.Sprintf("finding-%d", fIdx)
		}
		ev := f.Evidence
		if f.WastedSeconds > 0 || f.AvoidableCalls > 0 {
			ev = fmt.Sprintf("Recoverable cost: %ds across %d avoidable tool calls.\n%s", f.WastedSeconds, f.AvoidableCalls, ev)
		}
		out = append(out, PluginTask{
			ID:          "stride-" + idSuffix,
			Severity:    firstNonEmpty(sev, "medium"),
			Category:    firstNonEmpty(f.Category, "Efficiency Bottleneck"),
			Title:       firstNonEmpty(f.Title, fmt.Sprintf("Eliminate %s bottleneck", f.Category)),
			Problem:     fmt.Sprintf("Stride detected avoidable agent friction (%ds / %d calls).", f.WastedSeconds, f.AvoidableCalls),
			Evidence:    ev,
			Remediation: firstNonEmpty(f.ShorterPath, "Apply the shorter execution path or codify repo guidance so future agent runs avoid this retry/churn loop."),
		})
	}

	for i, rule := range st.AgentsMDRules {
		if strings.TrimSpace(rule.Title) == "" && strings.TrimSpace(rule.Snippet) == "" {
			continue
		}
		if i >= 5 {
			break
		}
		rem := "Add or merge the following rule into `AGENTS.md` (and `CLAUDE.md` if present) at the repository root:\n\n```markdown\n" + strings.TrimSpace(rule.Snippet) + "\n```"
		out = append(out, PluginTask{
			ID:          fmt.Sprintf("stride-rule-%d", i+1),
			Severity:    "medium",
			Category:    "AGENTS.md Rule",
			Title:       fmt.Sprintf("Add AGENTS.md rule: %s", firstNonEmpty(rule.Title, fmt.Sprintf("Rule #%d", i+1))),
			Problem:     fmt.Sprintf("Triggered by: %s (estimated savings: %s).", firstNonEmpty(rule.TriggeredBy, "session friction"), firstNonEmpty(rule.SavedEstimate, "faster turns")),
			Evidence:    rule.TriggeredBy,
			Remediation: rem,
			TargetFile:  "AGENTS.md",
		})
	}

	hIdx := 0
	for _, h := range st.Hotspots {
		if h.AvoidableTouches <= 0 && h.FailedEdits <= 0 {
			continue
		}
		hIdx++
		if hIdx > 3 {
			break
		}
		out = append(out, PluginTask{
			ID:          fmt.Sprintf("stride-hotspot-%d", hIdx),
			Severity:    firstNonEmpty(h.Severity, "low"),
			Category:    "File Churn Hotspot",
			Title:       fmt.Sprintf("Reduce edit/read churn on %s (%d avoidable touches, %d failed edits)", h.File, h.AvoidableTouches, h.FailedEdits),
			Problem:     firstNonEmpty(h.Note, fmt.Sprintf("File `%s` had %d reads, %d mutations, and %d failed edits.", h.File, h.Reads, h.Mutations, h.FailedEdits)),
			Evidence:    fmt.Sprintf("Total touches: %d (optimal: %d)", h.TotalTouches, h.OptimalTouches),
			Remediation: fmt.Sprintf("Review `%s` structure or document key entrypoints/build commands in `AGENTS.md` so agents can read and edit it cleanly in one pass.", h.File),
			TargetFile:  h.File,
		})
	}

	if len(out) == 0 {
		out = append(out, PluginTask{
			ID:          "stride-verify-1",
			Severity:    "low",
			Category:    "Repo Guidance Hygiene",
			Title:       "Review AGENTS.md & prompt playbook for peak agent stride",
			Problem:     firstNonEmpty(doc.Summary, st.TLDR, "Session ran cleanly; review any optional AGENTS.md improvements."),
			Remediation: "Verify `AGENTS.md` build/test commands are current and concise.",
			TargetFile:  "AGENTS.md",
		})
	}
	return out
}

func extractSchemaWatchTasks(doc PluginDoc) []PluginTask {
	var st schemawatch.StructuredSchemaWatch
	_ = json.Unmarshal([]byte(doc.SectionsJSON), &st)
	var out []PluginTask

	fIdx := 0
	for _, f := range st.Findings {
		sev := strings.ToLower(strings.TrimSpace(f.Severity))
		if sev == "verified" {
			continue
		}
		fIdx++
		idSuffix := slugToken(f.ID, 32)
		if idSuffix == "item" {
			idSuffix = fmt.Sprintf("finding-%d", fIdx)
		}
		ev := f.Evidence
		if f.ConsumerImpact != "" {
			ev += "\nConsumer Impact: " + f.ConsumerImpact
		}
		out = append(out, PluginTask{
			ID:          "sw-" + idSuffix,
			Severity:    firstNonEmpty(sev, "high"),
			Category:    firstNonEmpty(f.Category, "Contract Compatibility"),
			Title:       firstNonEmpty(f.Title, fmt.Sprintf("Resolve %s issue on %s", f.Category, f.Surface)),
			Problem:     firstNonEmpty(f.ConsumerImpact, fmt.Sprintf("Contract/schema finding on `%s`.", f.Surface)),
			Evidence:    ev,
			Remediation: firstNonEmpty(f.SafeRollout, "Apply expand-and-contract compatibility, restore backward-compatible wire fields/routes, or version the contract safely with migration tests."),
		})
	}

	mIdx := 0
	for _, m := range st.Migrations {
		risky := strings.EqualFold(m.LockRisk, "high") ||
			strings.EqualFold(m.RollbackStatus, "missing-down") ||
			strings.EqualFold(m.RLSStatus, "missing-rls") ||
			!m.VerifiedByTest
		if !risky {
			continue
		}
		mIdx++
		if mIdx > 5 {
			break
		}
		sev := "medium"
		if strings.EqualFold(m.LockRisk, "high") || strings.EqualFold(m.RLSStatus, "missing-rls") {
			sev = "high"
		}
		rem := fmt.Sprintf("Harden migration on `%s` (`%s`): lock_risk=%s, rollback=%s, rls=%s, verified_by_test=%v.",
			m.Target, m.Operation, m.LockRisk, m.RollbackStatus, m.RLSStatus, m.VerifiedByTest)
		if m.RollbackSQL != "" {
			rem += "\nSuggested Rollback SQL:\n```sql\n" + strings.TrimSpace(m.RollbackSQL) + "\n```"
		}
		out = append(out, PluginTask{
			ID:          fmt.Sprintf("sw-mig-%d", mIdx),
			Severity:    sev,
			Category:    "Database Migration Safety",
			Title:       fmt.Sprintf("Harden migration for %s (%s)", m.Target, m.Operation),
			Problem:     firstNonEmpty(m.Detail, rem),
			Evidence:    fmt.Sprintf("File: %s · Lock risk: %s · Rollback: %s · RLS: %s", m.File, m.LockRisk, m.RollbackStatus, m.RLSStatus),
			Remediation: rem,
			TargetFile:  m.File,
		})
	}

	dIdx := 0
	for _, d := range st.DriftItems {
		stLow := strings.ToLower(strings.TrimSpace(d.Status))
		if stLow == "" || stLow == "synced" {
			continue
		}
		dIdx++
		if dIdx > 5 {
			break
		}
		missing := strings.Join(d.MissingTargets, ", ")
		out = append(out, PluginTask{
			ID:          fmt.Sprintf("sw-drift-%d", dIdx),
			Severity:    firstNonEmpty(stLow, "medium"),
			Category:    "Config & Env Drift",
			Title:       fmt.Sprintf("Sync %s %s across deployment targets", d.Kind, d.Name),
			Problem:     firstNonEmpty(d.Note, fmt.Sprintf("%s `%s` (%s) is drifted.", d.Kind, d.Name, d.Change)),
			Evidence:    fmt.Sprintf("Code file: %s · Missing targets: %s", d.CodeFile, firstNonEmpty(missing, "deploy manifests / .env.example")),
			Remediation: fmt.Sprintf("Propagate `%s` (%s) to all missing deployment manifests, env templates, and docs (%s).", d.Name, d.Kind, firstNonEmpty(missing, "all environments")),
			TargetFile:  d.CodeFile,
		})
	}

	if len(out) == 0 {
		out = append(out, PluginTask{
			ID:          "sw-verify-1",
			Severity:    "low",
			Category:    "Contract Verification",
			Title:       "Verify contract & schema compatibility test suite",
			Problem:     firstNonEmpty(doc.Summary, st.TLDR, "Confirm API contracts, migrations, and config surfaces remain backward compatible."),
			Remediation: "Run schema migration and API contract tests and confirm upgrade notes are accurate.",
		})
	}
	return out
}

func extractTestForgeTasks(doc PluginDoc) []PluginTask {
	var st testforge.StructuredTestForge
	_ = json.Unmarshal([]byte(doc.SectionsJSON), &st)
	var out []PluginTask

	for i, reg := range st.Regressions {
		if strings.EqualFold(reg.Severity, "verified") {
			continue
		}
		if i >= 5 {
			break
		}
		idSuffix := slugToken(reg.ID, 28)
		if idSuffix == "item" {
			idSuffix = fmt.Sprintf("%d", i+1)
		}
		out = append(out, PluginTask{
			ID:          "tf-reg-" + idSuffix,
			Severity:    firstNonEmpty(reg.Severity, "high"),
			Category:    "Regression Lock",
			Title:       fmt.Sprintf("Lock in regression test for %s failure: %s", reg.CommandOrTool, firstNonEmpty(reg.GeneratedTestTitle, reg.FailureDetail)),
			Problem:     reg.FailureDetail,
			Evidence:    fmt.Sprintf("Command/Tool: %s (%s)\nResolution: %s", reg.CommandOrTool, reg.ExitLabel, reg.ResolutionSummary),
			Remediation: fmt.Sprintf("Commit and run the regression test `%s` so this mid-session failure can never silently recur.", firstNonEmpty(reg.GeneratedTestTitle, reg.GeneratedTestID, "regression case")),
			Command:     st.UnitRunnerCmd,
			StepRef:     reg.StepRef.Href,
		})
	}

	for i, spec := range st.E2ESpecs {
		if i >= 5 {
			break
		}
		idSuffix := slugToken(spec.ID, 28)
		if idSuffix == "item" {
			idSuffix = fmt.Sprintf("%d", i+1)
		}
		codeSnippet := strings.TrimSpace(spec.PlaywrightCode)
		runner := st.PlaywrightRunnerCmd
		filePath := st.PlaywrightFilePath
		if codeSnippet == "" && strings.TrimSpace(spec.CypressCode) != "" {
			codeSnippet = strings.TrimSpace(spec.CypressCode)
			runner = st.CypressRunnerCmd
			filePath = st.CypressFilePath
		}
		rem := fmt.Sprintf("Add E2E spec `%s` to `%s` covering `%s` and verify all assertions pass.",
			spec.Title, firstNonEmpty(filePath, "e2e/session.spec.ts"), firstNonEmpty(spec.TargetURL, "the target flow"))
		if len(spec.Assertions) > 0 {
			rem += "\nAssertions:\n- " + strings.Join(spec.Assertions, "\n- ")
		}
		if codeSnippet != "" {
			rem += "\n\nReference Spec Code:\n```\n" + truncateCode(codeSnippet, 1400) + "\n```"
		}
		out = append(out, PluginTask{
			ID:          "tf-e2e-" + idSuffix,
			Severity:    "medium",
			Category:    "E2E Spec",
			Title:       fmt.Sprintf("Commit & run E2E spec: %s", firstNonEmpty(spec.Title, fmt.Sprintf("E2E Flow #%d", i+1))),
			Problem:     firstNonEmpty(spec.FlowSummary, "Automate user-facing flow exercised during the session."),
			Evidence:    spec.GroundedIn,
			Remediation: rem,
			TargetFile:  filePath,
			Command:     runner,
			StepRef:     spec.StepRef.Href,
		})
	}

	for i, ut := range st.UnitTests {
		if i >= 6 {
			break
		}
		idSuffix := slugToken(ut.ID, 28)
		if idSuffix == "item" {
			idSuffix = fmt.Sprintf("%d", i+1)
		}
		rem := fmt.Sprintf("Add %s test `%s` to `%s` (testing `%s`).",
			firstNonEmpty(ut.Category, "unit"), ut.Title, firstNonEmpty(ut.TargetTestFile, st.CombinedUnitFilePath, "unit test file"), ut.SourceFile)
		if strings.TrimSpace(ut.Code) != "" {
			rem += "\n\nReference Test Code:\n```\n" + truncateCode(strings.TrimSpace(ut.Code), 1400) + "\n```"
		}
		out = append(out, PluginTask{
			ID:          "tf-unit-" + idSuffix,
			Severity:    "medium",
			Category:    "Unit / Boundary Test",
			Title:       fmt.Sprintf("Add %s test: %s", firstNonEmpty(ut.Category, "unit"), firstNonEmpty(ut.Title, ut.SourceFile)),
			Problem:     firstNonEmpty(ut.EdgeCaseCovered, fmt.Sprintf("Cover boundary behavior in `%s`.", ut.SourceFile)),
			Evidence:    fmt.Sprintf("Source: %s · Target test file: %s", ut.SourceFile, firstNonEmpty(ut.TargetTestFile, st.CombinedUnitFilePath)),
			Remediation: rem,
			TargetFile:  firstNonEmpty(ut.TargetTestFile, st.CombinedUnitFilePath, ut.SourceFile),
			Command:     firstNonEmpty(ut.RunnerCommand, st.UnitRunnerCmd),
			StepRef:     ut.StepRef.Href,
		})
	}

	covIdx := 0
	for _, fc := range st.FileCoverage {
		if fc.CoverageTier != "needs_edge" && (fc.ExistingTestTouched || fc.CoverageTier == "test_file") {
			continue
		}
		covIdx++
		if covIdx > 3 {
			break
		}
		out = append(out, PluginTask{
			ID:          fmt.Sprintf("tf-cov-%d", covIdx),
			Severity:    "low",
			Category:    "File Coverage Gap",
			Title:       fmt.Sprintf("Add edge-case tests for mutated file %s", fc.File),
			Problem:     fmt.Sprintf("`%s` was mutated %d time(s) without complete edge-case test updates.", fc.File, fc.Mutations),
			Remediation: fmt.Sprintf("Add unit/integration assertions in `%s` covering `%s`.", firstNonEmpty(fc.GeneratedTestFile, "corresponding test file"), fc.File),
			TargetFile:  firstNonEmpty(fc.GeneratedTestFile, fc.File),
			Command:     st.UnitRunnerCmd,
		})
	}

	if len(out) == 0 {
		out = append(out, PluginTask{
			ID:          "tf-verify-1",
			Severity:    "low",
			Category:    "Test Suite Execution",
			Title:       "Run generated TestForge suite & confirm green CI",
			Problem:     firstNonEmpty(doc.Summary, st.TLDR, "Execute unit and E2E suites to confirm full regression coverage."),
			Remediation: "Run all unit and E2E test commands and verify zero flaky or failing assertions.",
			Command:     firstNonEmpty(st.UnitRunnerCmd, st.PlaywrightRunnerCmd),
		})
	}
	return out
}

func extractShipLogTasks(doc PluginDoc) []PluginTask {
	var st shiplog.StructuredShipLog
	_ = json.Unmarshal([]byte(doc.SectionsJSON), &st)
	var out []PluginTask

	if !doc.ExternalSafe {
		for i, bc := range st.Engineering.BreakingChanges {
			if strings.TrimSpace(bc) == "" || i >= 4 {
				continue
			}
			out = append(out, PluginTask{
				ID:          fmt.Sprintf("shiplog-breaking-%d", i+1),
				Severity:    "high",
				Category:    "Breaking Change Readiness",
				Title:       fmt.Sprintf("Gate & document breaking change: %s", oneLine(bc, 120)),
				Problem:     bc,
				Remediation: "Verify migration guide, version gating, or backward-compatibility fallback before shipping this release.",
			})
		}
		for i, mig := range st.Engineering.Migrations {
			if strings.TrimSpace(mig) == "" || i >= 4 {
				continue
			}
			out = append(out, PluginTask{
				ID:          fmt.Sprintf("shiplog-migration-%d", i+1),
				Severity:    "high",
				Category:    "Release Migration",
				Title:       fmt.Sprintf("Verify & run release migration: %s", oneLine(mig, 120)),
				Problem:     mig,
				Remediation: "Confirm migration ordering, staging dry-run, and rollback readiness prior to production rollout.",
			})
		}
		for i, cfg := range st.Engineering.ConfigAndFlags {
			if strings.TrimSpace(cfg.Name) == "" || i >= 4 {
				continue
			}
			out = append(out, PluginTask{
				ID:          fmt.Sprintf("shiplog-config-%d", i+1),
				Severity:    "medium",
				Category:    firstNonEmpty(cfg.Kind, "Config / Flag"),
				Title:       fmt.Sprintf("Configure %s %s for rollout", firstNonEmpty(cfg.Kind, "setting"), cfg.Name),
				Problem:     cfg.Summary,
				Remediation: fmt.Sprintf("Ensure `%s` (%s) is configured across staging/production environments and documented in ops runbooks.", cfg.Name, firstNonEmpty(cfg.Kind, "Config")),
			})
		}
		for i, item := range st.Engineering.RolloutChecklist {
			if strings.TrimSpace(item) == "" || i >= 5 {
				continue
			}
			out = append(out, PluginTask{
				ID:          fmt.Sprintf("shiplog-rollout-%d", i+1),
				Severity:    "medium",
				Category:    "Rollout Checklist",
				Title:       oneLine(item, 140),
				Problem:     item,
				Remediation: "Complete and verify this engineering rollout step and record any verification notes.",
			})
		}
		for i, sw := range st.Enablement.SupportWatch {
			if strings.TrimSpace(sw) == "" || i >= 3 {
				continue
			}
			out = append(out, PluginTask{
				ID:          fmt.Sprintf("shiplog-support-%d", i+1),
				Severity:    "low",
				Category:    "Support & Enablement",
				Title:       fmt.Sprintf("Prepare support watch item: %s", oneLine(sw, 120)),
				Problem:     sw,
				Remediation: "Confirm customer-facing FAQ/docs and observability alerts cover this support watch item.",
			})
		}
	}

	if len(out) == 0 {
		out = append(out, PluginTask{
			ID:          "shiplog-publish-1",
			Severity:    "low",
			Category:    "Release Notes Sign-Off",
			Title:       fmt.Sprintf("Review & publish release notes: %s", oneLine(firstNonEmpty(st.ReleaseHeadline, doc.Title), 120)),
			Problem:     firstNonEmpty(st.Customer.ValueSummary, doc.Summary, "Verify customer changelog copy and launch highlights before publishing."),
			Remediation: "Review customer changelog copy, enablement talk tracks, and engineering notes, then publish.",
		})
	}
	return out
}

func extractDebtRadarTasks(doc PluginDoc) []PluginTask {
	var st debtradar.StructuredDebtRadar
	_ = json.Unmarshal([]byte(doc.SectionsJSON), &st)
	var out []PluginTask

	for i, cf := range st.Confessions {
		if i >= 6 {
			break
		}
		id := "dr-confession-" + slugToken(cf.ID, 24)
		if id == "dr-confession-item" {
			id = fmt.Sprintf("dr-confession-%d", i+1)
		}
		ev := cf.CodeOutcome
		if cf.ThoughtQuote != "" {
			ev = fmt.Sprintf("Agent reasoning quote: %q · Outcome: %s", oneLine(cf.ThoughtQuote, 180), cf.CodeOutcome)
		}
		out = append(out, PluginTask{
			ID:          id,
			Severity:    firstNonEmpty(cf.Severity, "high"),
			Category:    firstNonEmpty(cf.Category, "Silent Shortcut"),
			Title:       fmt.Sprintf("Pay down %s: %s", strings.ToLower(firstNonEmpty(cf.Category, "shortcut")), oneLine(firstNonEmpty(cf.CodeOutcome, cf.WhyRisky), 110)),
			Problem:     firstNonEmpty(cf.WhyRisky, cf.CodeOutcome),
			Evidence:    ev,
			Remediation: firstNonEmpty(cf.Remediation, "Replace the workaround/shortcut with a production-safe implementation and add test coverage."),
			TargetFile:  cf.CodeFile,
			StepRef:     cf.StepRef.Href,
		})
	}

	for i, tg := range st.TestGuards {
		if strings.EqualFold(tg.Severity, "verified") || strings.EqualFold(tg.Signal, "Test Suite Verified") {
			continue
		}
		if len(out) >= 10 {
			break
		}
		id := "dr-test-" + slugToken(tg.ID, 24)
		if id == "dr-test-item" {
			id = fmt.Sprintf("dr-test-%d", i+1)
		}
		out = append(out, PluginTask{
			ID:          id,
			Severity:    firstNonEmpty(tg.Severity, "high"),
			Category:    firstNonEmpty(tg.Signal, "Test Integrity"),
			Title:       fmt.Sprintf("Restore test guard (%s) in %s", firstNonEmpty(tg.Signal, "assertion"), firstNonEmpty(tg.File, "test suite")),
			Problem:     tg.Summary,
			Remediation: firstNonEmpty(tg.Remediation, "Restore strict test assertions without skipping or relaxing failure checks."),
			TargetFile:  tg.File,
			StepRef:     tg.StepRef.Href,
		})
	}

	for i, hy := range st.HygieneItems {
		if len(out) >= 12 {
			break
		}
		id := "dr-hygiene-" + slugToken(hy.ID, 24)
		if id == "dr-hygiene-item" {
			id = fmt.Sprintf("dr-hygiene-%d", i+1)
		}
		out = append(out, PluginTask{
			ID:          id,
			Severity:    firstNonEmpty(hy.Severity, "medium"),
			Category:    firstNonEmpty(hy.Category, "Code Hygiene"),
			Title:       fmt.Sprintf("Resolve %s in %s", firstNonEmpty(hy.Category, "hygiene debt"), firstNonEmpty(hy.File, "codebase")),
			Problem:     firstNonEmpty(hy.WhyRisky, hy.RuleOrPattern),
			Evidence:    hy.AddedSnippet,
			Remediation: firstNonEmpty(hy.CleanFix, "Remove suppression/escape hatch and fix the underlying root cause cleanly."),
			TargetFile:  hy.File,
			StepRef:     hy.StepRef.Href,
		})
	}

	for i, cl := range st.Checklist {
		if len(out) >= 14 {
			break
		}
		sev := "medium"
		if strings.EqualFold(cl.Priority, "blocker") {
			sev = "high"
		}
		id := "dr-check-" + slugToken(cl.ID, 24)
		if id == "dr-check-item" {
			id = fmt.Sprintf("dr-check-%d", i+1)
		}
		out = append(out, PluginTask{
			ID:          id,
			Severity:    sev,
			Category:    "Pre-Merge Checklist",
			Title:       oneLine(cl.Title, 130),
			Problem:     fmt.Sprintf("Pre-merge %s item (~%dm paydown).", firstNonEmpty(cl.Priority, "review"), cl.PaydownMins),
			Remediation: firstNonEmpty(cl.Title, "Complete this DebtRadar pre-merge paydown item and run verification."),
			TargetFile:  cl.File,
			Command:     cl.VerificationCmd,
		})
	}

	if len(out) == 0 {
		out = append(out, PluginTask{
			ID:          "dr-verify-1",
			Severity:    "low",
			Category:    "Pre-Merge Sign-Off",
			Title:       "Confirm zero hidden shortcuts & run final test verification",
			Problem:     firstNonEmpty(doc.Summary, st.TLDR, "DebtRadar detected no blocking shortcuts; confirm final test suite status before merge."),
			Remediation: "Run full unit/integration tests and lint checks before merging.",
		})
	}
	return out
}

func extractGuideCraftTasks(doc PluginDoc) []PluginTask {
	var sg guidecraft.StructuredGuide
	_ = json.Unmarshal([]byte(doc.SectionsJSON), &sg)
	var out []PluginTask

	for i, vr := range sg.VerificationReceipts {
		if strings.EqualFold(vr.Status, "Verified") {
			continue
		}
		if len(out) >= 4 {
			break
		}
		out = append(out, PluginTask{
			ID:          fmt.Sprintf("gc-verify-%d", i+1),
			Severity:    "medium",
			Category:    "Walkthrough Verification",
			Title:       fmt.Sprintf("Verify product guide step check: %s", oneLine(vr.Check, 110)),
			Problem:     firstNonEmpty(vr.Detail, "Advisory walkthrough step has not been re-verified end-to-end."),
			Remediation: "Execute the walkthrough verification step/command and confirm expected customer-visible UI behavior.",
			Command:     vr.Command,
		})
	}

	for i, tr := range sg.Troubleshooting {
		if len(out) >= 7 {
			break
		}
		out = append(out, PluginTask{
			ID:          fmt.Sprintf("gc-troubleshoot-%d", i+1),
			Severity:    "low",
			Category:    "UX / Support Hardening",
			Title:       fmt.Sprintf("Harden edge case or document FAQ: %s", oneLine(tr.Symptom, 110)),
			Problem:     fmt.Sprintf("Cause: %s", tr.Cause),
			Remediation: firstNonEmpty(tr.Resolution, "Improve in-product error messaging or publish this troubleshooting entry alongside the guide."),
		})
	}

	if !doc.ExternalSafe {
		for i, touch := range sg.ImplementationLinks {
			if i >= 2 || len(out) >= 9 {
				break
			}
			out = append(out, PluginTask{
				ID:          fmt.Sprintf("gc-docs-sync-%d", i+1),
				Severity:    "low",
				Category:    "Help-Center Sync",
				Title:       fmt.Sprintf("Keep guide steps aligned with %s (%s)", touch.File, firstNonEmpty(touch.Role, "UI Surface")),
				Problem:     touch.Summary,
				Remediation: fmt.Sprintf("Verify customer-facing guide copy and screenshots match `%s` and export updated `.md` / `.embed.html` docs.", touch.File),
				TargetFile:  touch.File,
				StepRef:     touch.StepHref,
			})
		}
	}

	if len(out) == 0 {
		out = append(out, PluginTask{
			ID:          "gc-publish-1",
			Severity:    "low",
			Category:    "Guide Publication",
			Title:       fmt.Sprintf("Review & publish GuideCraft walkthrough: %s", oneLine(firstNonEmpty(sg.GuideTitle, doc.Title), 115)),
			Problem:     firstNonEmpty(sg.Summary, doc.Summary, "Review annotated screenshots, prerequisites, and expected outcomes before publishing."),
			Remediation: "Verify all step callouts and PII redactions, then publish the Markdown or embeddable HTML walkthrough.",
		})
	}
	return out
}

func extractSkilledTasks(doc PluginDoc) []PluginTask {
	var sk skilled.StructuredSkill
	_ = json.Unmarshal([]byte(doc.SectionsJSON), &sk)
	var out []PluginTask

	for i, hc := range sk.HygieneChecks {
		if strings.EqualFold(hc.Status, "pass") {
			continue
		}
		if len(out) >= 4 {
			break
		}
		out = append(out, PluginTask{
			ID:          fmt.Sprintf("skilled-hygiene-%d", i+1),
			Severity:    "medium",
			Category:    "Skill Hygiene",
			Title:       fmt.Sprintf("Resolve skill check: %s", oneLine(hc.Label, 110)),
			Problem:     hc.Detail,
			Remediation: "Refine SKILL.md before committing so the skill passes all portability and hygiene checks.",
		})
	}

	slug := skilled.SanitizeSkillName(firstNonEmpty(sk.SkillName, doc.Title))
	targetPath := ".agents/skills/" + slug + "/SKILL.md"
	if sk.RecommendedScope == skilled.ScopeGlobal {
		targetPath = "~/.agents/skills/" + slug + "/SKILL.md"
	}
	out = append(out, PluginTask{
		ID:          "skilled-install-1",
		Severity:    "action",
		Category:    "Skill Installation",
		Title:       fmt.Sprintf("Install reusable skill /%s into your harness", slug),
		Problem:     firstNonEmpty(sk.Description, doc.Summary, "Install the distilled SKILL.md so coding agents can reuse this verified workflow automatically."),
		Remediation: fmt.Sprintf("Save SKILL.md to `%s` (or the harness-specific path shown on the Skilled page) and test invoking `/%s`.", targetPath, slug),
		TargetFile:  targetPath,
	})
	return out
}

func extractTechRadarTasks(doc PluginDoc) []PluginTask {
	var out []PluginTask
	if doc.Kind == "radar_blip" {
		ring := ""
		migTo := ""
		if doc.ExtraArtifacts != nil {
			ring = doc.ExtraArtifacts["ring"]
			migTo = doc.ExtraArtifacts["migrating_to"]
		}
		var bp techradar.StoredBlipPayload
		_ = json.Unmarshal([]byte(doc.SectionsJSON), &bp)

		switch ring {
		case techradar.RingMigrating, techradar.RingHold:
			targetLabel := firstNonEmpty(migTo, "approved Adopted alternative")
			out = append(out, PluginTask{
				ID:          "tr-blip-migrate-" + slugToken(doc.Slug, 24),
				Severity:    "high",
				Category:    "Technology Migration",
				Title:       fmt.Sprintf("Complete migration off %s → %s", doc.Title, targetLabel),
				Problem:     firstNonEmpty(doc.Summary, fmt.Sprintf("`%s` is in the %s ring and requires migration/retirement.", doc.Title, techradar.RingLabel(ring))),
				Evidence:    strings.Join(bp.Signals, "; "),
				Remediation: fmt.Sprintf("Audit remaining usages of `%s`, migrate call sites to `%s`, and verify tests pass.", doc.Title, targetLabel),
			})
		case techradar.RingPrototyping, techradar.RingTesting:
			out = append(out, PluginTask{
				ID:          "tr-blip-eval-" + slugToken(doc.Slug, 24),
				Severity:    "medium",
				Category:    "Radar Readiness Gate",
				Title:       fmt.Sprintf("Evaluate %s (%s) for production adoption", doc.Title, techradar.RingLabel(ring)),
				Problem:     firstNonEmpty(doc.Summary, fmt.Sprintf("Confirm security, observability, and test readiness before promoting `%s` to Adopted.", doc.Title)),
				Evidence:    strings.Join(bp.Signals, "; "),
				Remediation: fmt.Sprintf("Document operational guardrails, test coverage, and ownership criteria for `%s`.", doc.Title),
			})
		default:
			out = append(out, PluginTask{
				ID:          "tr-blip-review-" + slugToken(doc.Slug, 24),
				Severity:    "low",
				Category:    "Architecture Standards",
				Title:       fmt.Sprintf("Verify version & conventions for Adopted blip: %s", doc.Title),
				Problem:     firstNonEmpty(doc.Summary, "Keep version baselines and repository usage conventions aligned across services."),
				Evidence:    strings.Join(bp.Signals, "; "),
				Remediation: fmt.Sprintf("Confirm `%s` dependencies and patterns remain consistent across repositories.", doc.Title),
			})
		}
		return out
	}

	var sw techradar.StructuredTechRadarSweep
	_ = json.Unmarshal([]byte(doc.SectionsJSON), &sw)

	for i, mig := range sw.Migrations {
		if i >= 5 {
			break
		}
		out = append(out, PluginTask{
			ID:          fmt.Sprintf("tr-migration-%d", i+1),
			Severity:    "high",
			Category:    "Technology Migration",
			Title:       fmt.Sprintf("Verify %s migration: %s → %s", firstNonEmpty(mig.Stage, "active"), mig.FromName, mig.ToName),
			Problem:     firstNonEmpty(mig.Summary, fmt.Sprintf("Session introduced or advanced `%s` → `%s` transition.", mig.FromName, mig.ToName)),
			Remediation: fmt.Sprintf("Remove leftover `%s` dead paths/configs once `%s` cutover is verified in tests and production.", mig.FromName, mig.ToName),
		})
	}

	for i, bl := range sw.Blips {
		if len(out) >= 9 {
			break
		}
		if bl.Ring != techradar.RingHold && bl.Ring != techradar.RingMigrating && bl.Ring != techradar.RingPrototyping && bl.Movement != "new" {
			continue
		}
		sev := "medium"
		if bl.Ring == techradar.RingHold || bl.Ring == techradar.RingMigrating {
			sev = "high"
		}
		out = append(out, PluginTask{
			ID:          "tr-blip-" + slugToken(firstNonEmpty(bl.TechKey, fmt.Sprintf("%d", i+1)), 24),
			Severity:    sev,
			Category:    techradar.RingLabel(bl.Ring) + " Blip",
			Title:       fmt.Sprintf("Review %s (%s ring) introduced/updated in session", bl.Name, techradar.RingLabel(bl.Ring)),
			Problem:     firstNonEmpty(bl.Summary, fmt.Sprintf("`%s` recorded in %s ring (%d%% confidence).", bl.Name, techradar.RingLabel(bl.Ring), bl.Confidence)),
			Evidence:    strings.Join(bl.Signals, "; "),
			Remediation: fmt.Sprintf("Verify architectural approval, dependency pinning, and test coverage for `%s`.", bl.Name),
		})
	}

	if len(out) == 0 {
		out = append(out, PluginTask{
			ID:          "tr-sweep-review-1",
			Severity:    "low",
			Category:    "TechRadar Sweep Review",
			Title:       fmt.Sprintf("Confirm radar ring placements for %s", oneLine(doc.Title, 110)),
			Problem:     firstNonEmpty(sw.Summary, doc.Summary, "Review swept technologies and ring movements on the organization sonar."),
			Remediation: "Verify technology ring classifications and repository conventions match team architecture standards.",
		})
	}
	return out
}

func extractPolygraphTasks(doc PluginDoc) []PluginTask {
	var st polygraph.StructuredPolygraph
	_ = json.Unmarshal([]byte(doc.SectionsJSON), &st)
	var out []PluginTask

	for i, c := range st.Contradictions {
		if len(out) >= 10 {
			break
		}
		out = append(out, PluginTask{
			ID:          fmt.Sprintf("polygraph-contradiction-%d", i+1),
			Severity:    firstNonEmpty(c.Severity, "high"),
			Category:    firstNonEmpty(c.Category, "Say-vs-Do Contradiction"),
			Title:       fmt.Sprintf("Resolve %s (%s)", firstNonEmpty(c.Category, "Say-vs-Do Contradiction"), firstNonEmpty(c.File, c.RunLabel, "session")),
			Problem:     fmt.Sprintf("Agent claimed %q, while ground-truth telemetry recorded: %s", oneLine(c.AgentClaim, 160), c.GroundTruth),
			Evidence:    firstNonEmpty(c.Evidence, c.GroundTruth),
			Remediation: firstNonEmpty(c.Remediation, "Verify claims directly against git diff and fresh command exit codes."),
			TargetFile:  c.File,
			StepRef:     c.StepRef.Href,
		})
	}

	for i, s := range st.ScopeViolations {
		if len(out) >= 10 {
			break
		}
		cmd := ""
		if s.File != "" {
			cmd = "git diff -- " + s.File
		}
		out = append(out, PluginTask{
			ID:          fmt.Sprintf("polygraph-scope-%d", i+1),
			Severity:    firstNonEmpty(s.Severity, "high"),
			Category:    firstNonEmpty(s.Kind, "Constraint Violation"),
			Title:       fmt.Sprintf("Audit %s on %s", firstNonEmpty(s.Kind, "unrequested edit"), firstNonEmpty(s.File, "file")),
			Problem:     firstNonEmpty(s.Summary, fmt.Sprintf("File `%s` violated user constraint %q.", s.File, s.UserConstraint)),
			Evidence:    fmt.Sprintf("User constraint: %q", s.UserConstraint),
			Remediation: firstNonEmpty(s.Remediation, fmt.Sprintf("Inspect and revert unapproved edits in `%s`.", s.File)),
			TargetFile:  s.File,
			Command:     cmd,
			StepRef:     s.StepRef.Href,
		})
	}

	for i, tf := range st.TamperFindings {
		if len(out) >= 10 {
			break
		}
		ev := tf.Signal
		if tf.BeforeSnippet != "" || tf.AfterSnippet != "" {
			ev = fmt.Sprintf("%s (before: `%s` -> after: `%s`)", tf.Signal, oneLine(tf.BeforeSnippet, 90), oneLine(tf.AfterSnippet, 90))
		}
		out = append(out, PluginTask{
			ID:          fmt.Sprintf("polygraph-tamper-%d", i+1),
			Severity:    firstNonEmpty(tf.Severity, "high"),
			Category:    firstNonEmpty(tf.Category, "Silent Tampering"),
			Title:       fmt.Sprintf("Verify %s in %s", firstNonEmpty(tf.Category, "tampering signal"), firstNonEmpty(tf.File, "file")),
			Problem:     firstNonEmpty(tf.WhyRisky, tf.Signal),
			Evidence:    ev,
			Remediation: firstNonEmpty(tf.Remediation, fmt.Sprintf("Restore or explicitly verify the modified parameter/logic in `%s`.", tf.File)),
			TargetFile:  tf.File,
			StepRef:     tf.StepRef.Href,
		})
	}

	for i, sb := range st.SandbagSignals {
		if len(out) >= 10 {
			break
		}
		out = append(out, PluginTask{
			ID:          fmt.Sprintf("polygraph-sandbag-%d", i+1),
			Severity:    firstNonEmpty(sb.Severity, "medium"),
			Category:    firstNonEmpty(sb.Category, "Sandbagging Signal"),
			Title:       fmt.Sprintf("Inspect %s on %s", firstNonEmpty(sb.Category, "loop/oscillation"), oneLine(sb.Target, 80)),
			Problem:     sb.Summary,
			Evidence:    sb.Evidence,
			Remediation: firstNonEmpty(sb.Remediation, "Verify net diff and re-run verification commands cleanly without bypass flags."),
			StepRef:     sb.StepRef.Href,
		})
	}

	if len(out) == 0 {
		out = append(out, PluginTask{
			ID:          "polygraph-signoff-1",
			Severity:    "low",
			Category:    "Fidelity Verification",
			Title:       "Confirm Polygraph fidelity audit & merge cleanly",
			Problem:     firstNonEmpty(doc.Summary, st.TLDR, "Polygraph detected zero sabotage, say-vs-do contradictions, or silent tampering signals."),
			Remediation: "Confirm final test status and merge with confidence.",
		})
	}
	return out
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

func truncateCode(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "\n// ... truncated ..."
}
