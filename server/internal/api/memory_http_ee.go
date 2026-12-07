//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"log"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/ee/licensing"
	"github.com/23Step/23step/server/ee/memory"
	"github.com/23Step/23step/server/internal/tenant"
)

func (s *Server) initMemory(cfg Config) {
	if s.accounts == nil || !s.eeHas(licensing.FeatureMemory) {
		return
	}
	// When a caller overrides VertexEndpoint (e.g. a Gemini :generateContent test mock)
	// without explicitly setting VertexEmbedEndpoint or VertexEmbedModel, keep embeddings
	// on the local deterministic embedder so background indexing does not send unexpected
	// :predict requests to Gemini-only mocks.
	disableRemoteEmbed := strings.TrimSpace(cfg.VertexEndpoint) != "" &&
		strings.TrimSpace(cfg.VertexEmbedEndpoint) == "" &&
		strings.TrimSpace(cfg.VertexEmbedModel) == ""
	s.memory = memory.NewService(s.accounts, memory.Config{
		Vertex: memory.VertexConfig{
			ProjectID:          cfg.VertexProject,
			Location:           cfg.VertexLocation,
			EmbedLocation:      cfg.VertexEmbedLocation,
			EmbedModel:         cfg.VertexEmbedModel,
			AskModel:           cfg.VertexModel,
			Endpoint:           cfg.VertexEndpoint,
			EmbedEndpoint:      cfg.VertexEmbedEndpoint,
			DisableRemoteEmbed: disableRemoteEmbed,
			APIKey:             cfg.VertexAPIKey,
		},
		CommentsLoader: func(ctx context.Context, runID string) ([]contract.Comment, error) {
			thread, err := s.readThread(ctx, runID)
			if err != nil {
				return nil, err
			}
			return thread.Comments, nil
		},
		Workers: 2,
	})
}

func (s *Server) requireBrainPrincipal(w http.ResponseWriter, r *http.Request, jsonEndpoint bool) (tenant.Principal, bool) {
	if s.checkDisabledSession(w, r) {
		return tenant.Principal{}, false
	}
	p, ok := s.optionalPrincipal(r)
	if !ok {
		if !jsonEndpoint && !wantsJSON(r) {
			next := "/app/brain"
			if r.URL.RawQuery != "" {
				next += "?" + r.URL.RawQuery
			}
			if s.beginBrowserLogin(w, r, next) {
				return tenant.Principal{}, false
			}
		}
		if jsonEndpoint || wantsJSON(r) {
			writeErr(w, http.StatusUnauthorized, "unauthorized")
			return tenant.Principal{}, false
		}
		s.writeGate(w, r, http.StatusUnauthorized, "Sign in to open Team Brain")
		return tenant.Principal{}, false
	}
	if !p.Session && !p.Has(tenant.ScopeRead) && !p.Has(tenant.ScopeUI) {
		writeErr(w, http.StatusForbidden, "missing scope")
		return tenant.Principal{}, false
	}
	return p, true
}

// apiMemoryRecall implements GET/POST /api/memory/recall (and /app/brain/recall).
func (s *Server) apiMemoryRecall(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireBrainPrincipal(w, r, true)
	if !ok {
		return
	}
	if s.memory == nil {
		writeErr(w, http.StatusServiceUnavailable, "memory index unavailable")
		return
	}
	var req memory.RecallRequest
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid json")
			return
		}
	} else {
		q := r.URL.Query()
		req.Query = q.Get("q")
		req.Mode = q.Get("mode")
		req.Repo = q.Get("repo")
		req.SourceKind = q.Get("source")
		req.SessionID = q.Get("session_id")
		req.Mine = q.Get("mine") == "1" || strings.EqualFold(q.Get("mine"), "true")
		if n, err := strconv.Atoi(q.Get("limit")); err == nil && n > 0 {
			req.Limit = n
		}
	}
	if strings.TrimSpace(req.Query) == "" {
		writeErr(w, http.StatusBadRequest, "q is required")
		return
	}
	res, err := s.memory.Recall(r.Context(), p, req)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// apiMemoryAsk implements POST /api/memory/ask (and /app/brain/ask).
func (s *Server) apiMemoryAsk(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireBrainPrincipal(w, r, true)
	if !ok {
		return
	}
	if s.memory == nil {
		writeErr(w, http.StatusServiceUnavailable, "memory index unavailable")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	var req memory.AskRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	if strings.TrimSpace(req.Question) == "" {
		writeErr(w, http.StatusBadRequest, "q is required")
		return
	}
	res, err := s.memory.Ask(r.Context(), p, req)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// apiMemoryReindex implements POST /api/memory/reindex and POST /app/brain/sync.
func (s *Server) apiMemoryReindex(w http.ResponseWriter, r *http.Request) {
	isForm := r.URL.Path == "/app/brain/sync" && !wantsJSON(r)
	p, ok := s.requireBrainPrincipal(w, r, !isForm)
	if !ok {
		return
	}
	if !p.Session && !p.Has(tenant.ScopeWrite) && !p.Has(tenant.ScopeUI) {
		writeErr(w, http.StatusForbidden, "missing write scope")
		return
	}
	if s.memory == nil {
		writeErr(w, http.StatusServiceUnavailable, "memory index unavailable")
		return
	}
	res, err := s.memory.ReindexOrg(r.Context(), p.OrgID, 150)
	if err != nil {
		s.fail(w, err)
		return
	}
	if isForm {
		notice := fmt.Sprintf("Synced %d run(s) and %d plugin doc(s) (%d new/updated memory chunks).", res.RunsScanned, res.PluginsScanned, res.ChunksIndexed)
		q := url.Values{"notice": {notice}}
		if prev := strings.TrimSpace(r.FormValue("q")); prev != "" {
			q.Set("q", prev)
		}
		http.Redirect(w, r, "/app/brain?"+q.Encode(), http.StatusSeeOther)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

type brainHitView struct {
	Index           int
	SourceKind      string
	SourceLabel     string
	Title           string
	Section         string
	Snippet         string
	ScorePct        int
	MatchMode       string
	MatchModeLabel  string
	GitRepo         string
	GitBranch       string
	Harness         string
	OwnerEmail      string
	Visibility      string
	CreatedLabel    string
	Href            string
}

// brainPage implements GET /app/brain — the Shared Team Brain hybrid search & grounded Q&A workspace.
func (s *Server) brainPage(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireBrainPrincipal(w, r, false)
	if !ok {
		return
	}
	if s.memory == nil {
		http.Error(w, "Shared Team Brain is unavailable", http.StatusServiceUnavailable)
		return
	}
	qv := r.URL.Query()
	query := strings.TrimSpace(qv.Get("q"))
	action := strings.ToLower(strings.TrimSpace(qv.Get("action")))
	if action != "search" {
		action = "ask"
	}
	mode := strings.ToLower(strings.TrimSpace(qv.Get("mode")))
	switch mode {
	case "semantic", "lexical":
	default:
		mode = "hybrid"
	}
	source := strings.ToLower(strings.TrimSpace(qv.Get("source")))
	repo := strings.TrimSpace(qv.Get("repo"))
	mine := qv.Get("mine") == "1"
	notice := strings.TrimSpace(qv.Get("notice"))

	stats, _ := s.accounts.MemoryStatsForOrg(r.Context(), p)
	org, _ := s.accounts.Org(r.Context(), p.OrgID)

	var (
		answerText string
		answerMeta string
		hitViews   []brainHitView
	)

	if query != "" {
		if action == "ask" {
			askRes, err := s.memory.Ask(r.Context(), p, memory.AskRequest{
				Question:   query,
				Repo:       repo,
				SourceKind: source,
				Mine:       mine,
				Limit:      8,
			})
			if err != nil {
				log.Printf("brain ask: %v", err)
			} else {
				answerText = askRes.Answer
				answerMeta = fmt.Sprintf("Grounded in %d visible memories", len(askRes.Citations))
				stats = askRes.Stats
				for _, c := range askRes.Citations {
					hitViews = append(hitViews, brainHitView{
						Index:          c.Index,
						SourceKind:     c.SourceKind,
						SourceLabel:    c.SourceLabel,
						Title:          c.Title,
						Section:        humanSectionLabel(c.Section),
						Snippet:        c.Snippet,
						ScorePct:       clampPct(c.Score),
						MatchMode:      c.MatchMode,
						MatchModeLabel: matchModeLabel(c.MatchMode),
						GitRepo:        c.GitRepo,
						GitBranch:      c.GitBranch,
						OwnerEmail:     c.OwnerEmail,
						CreatedLabel:   shortBrainDate(c.CreatedAt),
						Href:           c.Href,
					})
				}
			}
		} else {
			recRes, err := s.memory.Recall(r.Context(), p, memory.RecallRequest{
				Query:      query,
				Mode:       mode,
				Repo:       repo,
				SourceKind: source,
				Mine:       mine,
				Limit:      15,
			})
			if err != nil {
				log.Printf("brain recall: %v", err)
			} else {
				stats = recRes.Stats
				for i, h := range recRes.Hits {
					hitViews = append(hitViews, brainHitView{
						Index:          i + 1,
						SourceKind:     h.SourceKind,
						SourceLabel:    h.SourceLabel,
						Title:          h.Title,
						Section:        humanSectionLabel(h.Section),
						Snippet:        h.Snippet,
						ScorePct:       clampPct(h.Score),
						MatchMode:      h.MatchMode,
						MatchModeLabel: matchModeLabel(h.MatchMode),
						GitRepo:        h.GitRepo,
						GitBranch:      h.GitBranch,
						Harness:        h.Harness,
						OwnerEmail:     h.OwnerEmail,
						Visibility:     h.Visibility,
						CreatedLabel:   shortBrainDate(h.CreatedAt),
						Href:           h.Href,
					})
				}
			}
		}
	}

	if wantsJSON(r) {
		writeJSON(w, http.StatusOK, map[string]any{
			"q":       query,
			"action":  action,
			"mode":    mode,
			"answer":  answerText,
			"hits":    hitViews,
			"stats":   stats,
			"org":     org.Name,
		})
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", accountPageCSP())
	if err := brainPageTmpl.Execute(w, map[string]any{
		"Header":     s.pageHeader(r, "brain"),
		"OrgName":    org.Name,
		"Query":      query,
		"Action":     action,
		"Mode":       mode,
		"Source":     source,
		"Repo":       repo,
		"Mine":       mine,
		"Notice":     notice,
		"Stats":      stats,
		"Answer":     answerText,
		"AnswerMeta": answerMeta,
		"Hits":       hitViews,
		"HasQuery":   query != "",
	}); err != nil {
		log.Printf("brain page: %v", err)
	}
}

func clampPct(score float64) int {
	p := int(math.Round(score * 100))
	if p < 1 {
		p = 1
	}
	if p > 100 {
		p = 100
	}
	return p
}

func matchModeLabel(m string) string {
	switch m {
	case "hybrid":
		return "Hybrid match"
	case "semantic":
		return "Semantic match"
	case "lexical":
		return "Keyword match"
	default:
		return "Match"
	}
}

func humanSectionLabel(sec string) string {
	switch sec {
	case "summary":
		return "Summary & prompt"
	case "errors_fixes":
		return "Errors & fixes"
	case "decisions_diffs":
		return "Decisions & files"
	case "notes":
		return "Review notes"
	case "overview":
		return "Overview"
	case "details":
		return "Details"
	default:
		return sec
	}
}

func shortBrainDate(raw string) string {
	if len(raw) >= 10 {
		return raw[:10]
	}
	return raw
}

var brainPageTmpl = template.Must(template.New("brain").Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>Team Brain · 23step</title>
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap stack">
<section class="card brain-hero">
<div class="steps-toolbar-top">
<div>
<p class="brain-kicker">Shared Team Brain · Hybrid Semantic + Keyword RAG</p>
<h1>Ask your team’s engineering memory</h1>
<p class="muted">Search and synthesize past coding sessions, error-to-fix paths, review notes, Lore wiki pages, LastLook verdicts, DebtRadar shortcuts, and Stride lessons across every agent harness—enforcing org, team, squad, and private visibility.</p>
</div>
<div class="brain-actions">
<form method="POST" action="/app/brain/sync">
<input type="hidden" name="q" value="{{.Query}}">
<button type="submit" class="ghost">Sync memory</button>
</form>
</div>
</div>

{{if .Notice}}<p class="billing-notice" role="status">{{.Notice}}</p>{{end}}

<div class="brain-stats" aria-label="Indexed memory statistics">
<div class="brain-stat"><span class="brain-stat-label">Indexed memories</span><strong class="brain-stat-val">{{.Stats.TotalChunks}}</strong></div>
<div class="brain-stat"><span class="brain-stat-label">Sessions / runs</span><strong class="brain-stat-val">{{.Stats.IndexedRuns}}</strong></div>
<div class="brain-stat"><span class="brain-stat-label">Plugin docs</span><strong class="brain-stat-val">{{.Stats.IndexedDocs}}</strong></div>
<div class="brain-stat"><span class="brain-stat-label">MCP tool</span><strong class="brain-stat-val"><code>recall_memory</code></strong></div>
</div>

<form class="brain-form" method="GET" action="/app/brain" role="search">
<div class="brain-query-row">
<input class="input-search brain-input" type="search" name="q" value="{{.Query}}" placeholder="Ask anything: e.g. “How did we fix the OAuth redirect loop on staging?” or “What shortcuts did DebtRadar flag in billing?”" autocomplete="off" autofocus>
<button type="submit" name="action" value="ask" class="btn-search-go">Ask Brain</button>
<button type="submit" name="action" value="search" class="ghost">Hybrid search</button>
</div>
<div class="brain-filters">
<label class="brain-filter"><span>Source</span>
<select name="source">
<option value=""{{if eq .Source ""}} selected{{end}}>All memory</option>
<option value="run"{{if eq .Source "run"}} selected{{end}}>Runs &amp; sessions</option>
<option value="plugin"{{if eq .Source "plugin"}} selected{{end}}>All plugin docs</option>
<option value="lore"{{if eq .Source "lore"}} selected{{end}}>Lore wiki</option>
<option value="lastlook"{{if eq .Source "lastlook"}} selected{{end}}>LastLook reviews</option>
<option value="debtradar"{{if eq .Source "debtradar"}} selected{{end}}>DebtRadar</option>
<option value="stride"{{if eq .Source "stride"}} selected{{end}}>Stride</option>
<option value="schemawatch"{{if eq .Source "schemawatch"}} selected{{end}}>SchemaWatch</option>
<option value="aegis"{{if eq .Source "aegis"}} selected{{end}}>Aegis</option>
<option value="shiplog"{{if eq .Source "shiplog"}} selected{{end}}>ShipLog</option>
</select>
</label>
<label class="brain-filter"><span>Mode</span>
<select name="mode">
<option value="hybrid"{{if eq .Mode "hybrid"}} selected{{end}}>Hybrid (Semantic + Keyword)</option>
<option value="semantic"{{if eq .Mode "semantic"}} selected{{end}}>Semantic only</option>
<option value="lexical"{{if eq .Mode "lexical"}} selected{{end}}>Keyword only</option>
</select>
</label>
{{if .Stats.Repos}}
<label class="brain-filter"><span>Repository</span>
<select name="repo">
<option value=""{{if eq .Repo ""}} selected{{end}}>All repositories</option>
{{range .Stats.Repos}}<option value="{{.}}"{{if eq $.Repo .}} selected{{end}}>{{.}}</option>{{end}}
</select>
</label>
{{end}}
<label class="brain-check"><input type="checkbox" name="mine" value="1"{{if .Mine}} checked{{end}}> My runs only</label>
</div>
</form>
</section>

{{if .HasQuery}}
{{if .Answer}}
<section class="card brain-answer" aria-labelledby="brain-answer-title">
<div class="brain-answer-head">
<h2 id="brain-answer-title">Answer</h2>
<span class="brain-meta-pill">{{.AnswerMeta}}</span>
</div>
<div class="brain-answer-body">{{.Answer}}</div>
</section>
{{end}}

<section class="card" aria-labelledby="brain-sources-title">
<div class="brain-answer-head">
<h2 id="brain-sources-title">{{if .Answer}}Cited sources ({{len .Hits}}){{else}}Memory matches ({{len .Hits}}){{end}}</h2>
<span class="muted">Scoped strictly to runs &amp; docs visible to you</span>
</div>
{{if .Hits}}
<ol class="brain-hits">
{{range .Hits}}
<li class="brain-hit">
<div class="brain-hit-top">
<span class="brain-cite-num">[{{.Index}}]</span>
<a class="brain-hit-title" href="{{.Href}}">{{.Title}}</a>
<span class="brain-pill is-{{.MatchMode}}">{{.MatchModeLabel}} · {{.ScorePct}}%</span>
<span class="brain-pill">{{.SourceLabel}} · {{.Section}}</span>
</div>
<p class="brain-hit-snippet">{{.Snippet}}</p>
<div class="brain-hit-meta">
{{if .GitRepo}}<span>Repo: <code>{{.GitRepo}}{{if .GitBranch}}@{{.GitBranch}}{{end}}</code></span>{{end}}
{{if .Harness}}<span>Agent: {{.Harness}}</span>{{end}}
{{if .OwnerEmail}}<span>Author: {{.OwnerEmail}}</span>{{end}}
{{if .CreatedLabel}}<span>{{.CreatedLabel}}</span>{{end}}
<a href="{{.Href}}">Open source →</a>
</div>
</li>
{{end}}
</ol>
{{else}}
<p class="muted">No matching memories found for <strong>{{.Query}}</strong>. Try switching filters to All memory or click <strong>Sync memory</strong> above to index recent runs and plugin docs.</p>
{{end}}
</section>
{{else}}
<section class="card brain-empty">
<h2>How your agents and team use Team Brain</h2>
<div class="brain-pillars">
<div class="brain-pillar">
<h3>1. Selective, zero-noise indexing</h3>
<p class="muted">As runs finish and plugins complete, 23step selectively indexes prompts, outcomes, error-to-fix paths, modified files, review notes, Lore wikis, and LastLook/DebtRadar/Stride findings—never raw stdout floods.</p>
</div>
<div class="brain-pillar">
<h3>2. Instant MCP recall for every coding agent</h3>
<p class="muted">Claude Code, Cursor, Codex, Antigravity, and Gemini CLI call <code>recall_memory</code> over MCP to ask natural-language questions across months of teammate runs before starting a refactor or debugging an outage.</p>
</div>
<div class="brain-pillar">
<h3>3. Strict visibility &amp; retention boundaries</h3>
<p class="muted">Every vector and full-text query enforces org Row-Level Security and private, squad, team, and org visibility. Deleting or expiring a run removes its memories in the same transaction.</p>
</div>
</div>
</section>
{{end}}
</main>
</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))
