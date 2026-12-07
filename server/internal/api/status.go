package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"html/template"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	statusOperational = "operational"
	statusDegraded    = "degraded"
	statusOutage      = "outage"

	statusCacheTTL           = 15 * time.Second
	statusRefreshMinInterval = 5 * time.Second
	statusProbeTimeout       = 2500 * time.Millisecond
	statusSlowThresholdMs    = 1500
	statusMaxHistory         = 30
	statusMaxProbeBodyBytes  = 8 << 10
)

type statusComponent struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Group       string `json:"group"`
	Host        string `json:"host,omitempty"`
	Description string `json:"description"`
	Status      string `json:"status"`
	LatencyMs   *int64 `json:"latency_ms,omitempty"`
	Detail      string `json:"detail"`
	Critical    bool   `json:"-"`
}

type statusHistoryPoint struct {
	CheckedAt string `json:"checked_at"`
	Status    string `json:"status"`
	Healthy   int    `json:"healthy"`
	Total     int    `json:"total"`
}

type statusSnapshot struct {
	OK             bool                 `json:"ok"`
	Status         string               `json:"status"`
	Headline       string               `json:"headline"`
	Summary        string               `json:"summary"`
	Environment    string               `json:"environment,omitempty"`
	Topology       string               `json:"topology"`
	Version        string               `json:"version"`
	Commit         string               `json:"commit,omitempty"`
	BuiltAt        string               `json:"built_at,omitempty"`
	RolloutActive  bool                 `json:"rollout_active,omitempty"`
	RolloutPercent int                  `json:"rollout_percent,omitempty"`
	CheckedAt      string               `json:"checked_at"`
	UptimeSeconds  int64                `json:"uptime_seconds"`
	HealthyCount   int                  `json:"healthy_count"`
	TotalCount     int                  `json:"total_count"`
	AvgLatencyMs   int64                `json:"avg_latency_ms"`
	Components     []statusComponent    `json:"components"`
	RecentChecks   []statusHistoryPoint `json:"recent_checks,omitempty"`
}

type statusCache struct {
	evalMu  sync.Mutex
	mu      sync.Mutex
	snap    statusSnapshot
	at      time.Time
	history []statusHistoryPoint
}

func (c *statusCache) reset() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.snap = statusSnapshot{}
	c.at = time.Time{}
	c.history = nil
}

type healthChecker interface {
	CheckHealth(ctx context.Context) error
}

func defaultStatusHTTPClient() *http.Client {
	return &http.Client{
		Timeout: statusProbeTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 2 {
				return errors.New("too many redirects")
			}
			if len(via) > 0 && !sameProbeHost(via[0].URL.Hostname(), req.URL.Hostname()) {
				return errors.New("cross-host redirect blocked")
			}
			return nil
		},
	}
}

func sameProbeHost(a, b string) bool {
	na := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(a)), "www.")
	nb := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(b)), "www.")
	return na != "" && na == nb
}

func (s *Server) statusHTTPClient() *http.Client {
	if s != nil && s.statusClient != nil {
		return s.statusClient
	}
	return defaultStatusHTTPClient()
}

func (s *Server) isSplitStatusTopology() bool {
	if s.statusAPIURL != "" || s.statusMCPURL != "" || s.statusSiteURL != "" {
		return true
	}
	return s.envName() == "prod" && !(s.serveApp && s.serveMCP)
}

func (s *Server) statusPage(w http.ResponseWriter, r *http.Request) {
	forceRefresh := r.URL.Query().Get("refresh") == "1"
	snap := s.getStatusSnapshot(r.Context(), r, forceRefresh)

	if wantsJSON(r) || strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("format")), "json") {
		s.writeStatusJSON(w, r, snap)
		return
	}

	s.writeStatusHTML(w, r, snap)
}

func (s *Server) statusJSON(w http.ResponseWriter, r *http.Request) {
	forceRefresh := r.URL.Query().Get("refresh") == "1"
	snap := s.getStatusSnapshot(r.Context(), r, forceRefresh)
	s.writeStatusJSON(w, r, snap)
}

func (s *Server) appStatusRedirect(w http.ResponseWriter, r *http.Request) {
	target := "/status"
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	http.Redirect(w, r, target, http.StatusFound)
}

func (s *Server) statusPreflight(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, HEAD, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Accept")
	w.Header().Set("Access-Control-Max-Age", "3600")
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) writeStatusJSON(w http.ResponseWriter, r *http.Request, snap statusSnapshot) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	writeJSON(w, http.StatusOK, snap)
}

func statusPageCSP() string {
	return viewCSP()
}

func (s *Server) statusPublicHeader() template.HTML {
	body := `<a class="brand" href="https://23step.com" aria-label="23step"><img class="mark" src="/app/mark.png" width="32" height="32" alt="23step"></a>` +
		`<nav class="site-nav" aria-label="Primary">` +
		`<a href="/status" aria-current="page">Status</a>` +
		`<a href="https://23step.com">Home</a>` +
		`<a href="https://23step.com/docs">Docs</a>` +
		`<a href="https://23step.com/security">Security</a>` +
		`</nav>` +
		`<div class="account"><a class="btn btn-sm" href="/app">Sign in</a></div>`
	return template.HTML(`<header class="topbar">` + body + `</header>`)
}

func (s *Server) statusPageHeader(r *http.Request) template.HTML {
	email, _, _, _, ok := s.uiSessionParts(r)
	if ok && strings.TrimSpace(email) != "" {
		return s.pageHeader(r, "")
	}
	return s.statusPublicHeader()
}

func (s *Server) writeStatusHTML(w http.ResponseWriter, r *http.Request, snap statusSnapshot) {
	base := strings.TrimRight(s.base(r), "/")
	canonical := ""
	if base != "" {
		canonical = base + "/status"
	}
	seoDesc := fmt.Sprintf("Live operational status for 23step web app, ingest API, MCP server, database, storage, and AI plugins. Current state: %s.", snap.Headline)
	seoHead := renderShareSEOHead(shareSEOMeta{
		Title:       "Status · 23step",
		Description: seoDesc,
		Canonical:   canonical,
		ImageURL:    defaultSocialOGImageURL,
		ImageAlt:    "23step System Status",
		Public:      !s.isPreprod(),
	})

	var coreComps, infraComps []statusComponent
	for _, c := range snap.Components {
		if c.Group == "core" {
			coreComps = append(coreComps, c)
		} else {
			infraComps = append(infraComps, c)
		}
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, max-age=0")
	w.Header().Set("Content-Security-Policy", statusPageCSP())
	compressHTML(w)
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	_ = statusPageTmpl.Execute(w, map[string]any{
		"Header":       s.statusPageHeader(r),
		"SEOHead":      seoHead,
		"Snap":         snap,
		"Core":         coreComps,
		"Infra":        infraComps,
		"EmptySlots":   make([]struct{}, max(0, statusMaxHistory-len(snap.RecentChecks))),
		"StatusLabel":  statusDisplayLabel(snap.Status),
		"UptimeLabel":  formatStatusUptime(snap.UptimeSeconds),
		"ShowEnvBadge": snap.Environment != "" && snap.Environment != "prod",
	})
}

func (s *Server) getStatusSnapshot(ctx context.Context, r *http.Request, forceRefresh bool) statusSnapshot {
	if s.statusCache == nil {
		return s.evaluateStatus(ctx, r)
	}
	now := time.Now().UTC()
	if snap, ok := s.cachedStatusIfFresh(now, forceRefresh); ok {
		return snap
	}

	s.statusCache.evalMu.Lock()
	defer s.statusCache.evalMu.Unlock()

	now = time.Now().UTC()
	if snap, ok := s.cachedStatusIfFresh(now, forceRefresh); ok {
		return snap
	}

	evalCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	snap := s.evaluateStatus(evalCtx, r)

	s.statusCache.mu.Lock()
	defer s.statusCache.mu.Unlock()
	pt := statusHistoryPoint{
		CheckedAt: snap.CheckedAt,
		Status:    snap.Status,
		Healthy:   snap.HealthyCount,
		Total:     snap.TotalCount,
	}
	s.statusCache.history = append(s.statusCache.history, pt)
	if len(s.statusCache.history) > statusMaxHistory {
		s.statusCache.history = append([]statusHistoryPoint(nil), s.statusCache.history[len(s.statusCache.history)-statusMaxHistory:]...)
	}
	snap.RecentChecks = append([]statusHistoryPoint(nil), s.statusCache.history...)
	s.statusCache.snap = snap
	s.statusCache.at = time.Now().UTC()
	return cloneStatusSnapshot(snap)
}

func (s *Server) cachedStatusIfFresh(now time.Time, forceRefresh bool) (statusSnapshot, bool) {
	s.statusCache.mu.Lock()
	defer s.statusCache.mu.Unlock()
	if s.statusCache.at.IsZero() {
		return statusSnapshot{}, false
	}
	age := now.Sub(s.statusCache.at)
	if forceRefresh {
		if age < statusRefreshMinInterval {
			return cloneStatusSnapshot(s.statusCache.snap), true
		}
		return statusSnapshot{}, false
	}
	if age < statusCacheTTL {
		return cloneStatusSnapshot(s.statusCache.snap), true
	}
	return statusSnapshot{}, false
}

func cloneStatusSnapshot(in statusSnapshot) statusSnapshot {
	out := in
	if len(in.Components) > 0 {
		out.Components = make([]statusComponent, len(in.Components))
		for i, c := range in.Components {
			if c.LatencyMs != nil {
				v := *c.LatencyMs
				c.LatencyMs = &v
			}
			out.Components[i] = c
		}
	}
	if len(in.RecentChecks) > 0 {
		out.RecentChecks = append([]statusHistoryPoint(nil), in.RecentChecks...)
	}
	return out
}

func (s *Server) evaluateStatus(ctx context.Context, r *http.Request) statusSnapshot {
	now := time.Now().UTC()
	split := s.isSplitStatusTopology()
	topology := "unified"
	if split {
		topology = "split"
	}

	reqHost := ""
	if r != nil {
		reqHost = requestHostname(r)
	}
	selfHost := publicDisplayHost(s.appURL, s.publicBase, reqHost)
	selfIsApp := s.serveApp
	selfIsMCP := s.serveMCP && !s.serveApp
	selfIsAPI := !s.serveApp && !s.serveMCP

	type probeTask struct {
		idx int
		fn  func() statusComponent
	}

	var tasks []probeTask
	add := func(fn func() statusComponent) {
		tasks = append(tasks, probeTask{idx: len(tasks), fn: fn})
	}

	if split {
		appTarget := s.resolveStatusTarget(s.appURL, "https://app.23step.com")
		apiTarget := s.resolveStatusTarget(s.statusAPIURL, "https://api.23step.com")
		mcpTarget := s.resolveStatusTarget(s.statusMCPURL, "https://mcp.23step.com")
		siteTarget := s.resolveStatusTarget(s.statusSiteURL, "https://23step.com")

		if selfIsApp {
			add(func() statusComponent {
				return statusComponent{
					ID:          "web-app",
					Name:        "Web App & Viewer",
					Group:       "core",
					Host:        publicDisplayHost(appTarget, selfHost),
					Description: "Dashboard, interactive step replay viewer, settings, and authentication",
					Status:      statusOperational,
					Detail:      "Serving web requests normally",
					Critical:    true,
				}
			})
		} else if appTarget != "" {
			add(func() statusComponent {
				return s.probeHealthService(ctx, "web-app", "Web App & Viewer", "core",
					"Dashboard, interactive step replay viewer, settings, and authentication",
					appTarget, true)
			})
		}

		if selfIsAPI {
			add(func() statusComponent {
				return statusComponent{
					ID:          "api",
					Name:        "Capture & Ingest API",
					Group:       "core",
					Host:        publicDisplayHost(apiTarget, selfHost),
					Description: "Agent run ingest, OTLP traces & logs, and signed media uploads",
					Status:      statusOperational,
					Detail:      "Serving API requests normally",
					Critical:    true,
				}
			})
		} else if apiTarget != "" {
			add(func() statusComponent {
				return s.probeHealthService(ctx, "api", "Capture & Ingest API", "core",
					"Agent run ingest, OTLP traces & logs, and signed media uploads",
					apiTarget, true)
			})
		}

		if selfIsMCP {
			add(func() statusComponent {
				return statusComponent{
					ID:          "mcp",
					Name:        "MCP Server",
					Group:       "core",
					Host:        publicDisplayHost(mcpTarget, selfHost),
					Description: "Model Context Protocol endpoint and OAuth 2.1 metadata",
					Status:      statusOperational,
					Detail:      "Serving MCP requests normally",
					Critical:    false,
				}
			})
		} else if mcpTarget != "" {
			add(func() statusComponent {
				return s.probeHealthService(ctx, "mcp", "MCP Server", "core",
					"Model Context Protocol endpoint and OAuth 2.1 metadata",
					mcpTarget, false)
			})
		}

		if siteTarget != "" {
			add(func() statusComponent {
				return s.probeHTTPWebsite(ctx, "website", "Marketing & Docs", "core",
					"Public website, setup guides, developer documentation, and installers",
					siteTarget)
			})
		}
	} else {
		add(func() statusComponent {
			return statusComponent{
				ID:          "web-app",
				Name:        "Web App & Viewer",
				Group:       "core",
				Host:        selfHost,
				Description: "Dashboard, interactive step replay viewer, settings, and authentication",
				Status:      statusOperational,
				Detail:      "Serving web requests normally",
				Critical:    true,
			}
		})
		add(func() statusComponent {
			return statusComponent{
				ID:          "api",
				Name:        "Capture & Ingest API",
				Group:       "core",
				Host:        selfHost,
				Description: "Agent run ingest, OTLP traces & logs, and signed media uploads",
				Status:      statusOperational,
				Detail:      "Co-hosted on this service",
				Critical:    true,
			}
		})
		if s.serveMCP {
			add(func() statusComponent {
				return statusComponent{
					ID:          "mcp",
					Name:        "MCP Server",
					Group:       "core",
					Host:        selfHost,
					Description: "Model Context Protocol endpoint and OAuth 2.1 metadata",
					Status:      statusOperational,
					Detail:      "Co-hosted on this service",
					Critical:    false,
				}
			})
		}
	}

	add(func() statusComponent {
		return s.probeDatabase(ctx)
	})
	add(func() statusComponent {
		return s.probeStorage(ctx)
	})
	add(func() statusComponent {
		return s.probeMarketplace(ctx)
	})

	components := make([]statusComponent, len(tasks))
	var wg sync.WaitGroup
	wg.Add(len(tasks))
	for _, t := range tasks {
		task := t
		go func() {
			defer wg.Done()
			components[task.idx] = task.fn()
		}()
	}
	wg.Wait()

	healthy := 0
	var latencySum int64
	var latencyCount int64
	criticalOutage := 0
	nonCriticalOutage := 0
	degradedCount := 0

	for _, c := range components {
		if c.LatencyMs != nil && *c.LatencyMs >= 0 {
			latencySum += *c.LatencyMs
			latencyCount++
		}
		switch c.Status {
		case statusOperational:
			healthy++
		case statusDegraded:
			degradedCount++
		case statusOutage:
			if c.Critical {
				criticalOutage++
			} else {
				nonCriticalOutage++
			}
		}
	}

	overall := statusOperational
	headline := "All systems operational"
	summary := fmt.Sprintf("All %d monitored services and infrastructure components are healthy.", len(components))
	switch {
	case criticalOutage > 0:
		overall = statusOutage
		headline = "Service disruption detected"
		summary = fmt.Sprintf("%d of %d components are operational. Core platform services are currently impacted.", healthy, len(components))
	case nonCriticalOutage > 0 || degradedCount > 0:
		overall = statusDegraded
		headline = "Partial system degradation"
		summary = fmt.Sprintf("%d of %d components are operating normally. Some services are degraded or unreachable.", healthy, len(components))
	}

	var avgLatency int64
	if latencyCount > 0 {
		avgLatency = latencySum / latencyCount
	}

	var uptimeSec int64
	if !s.startedAt.IsZero() {
		if d := now.Sub(s.startedAt); d > 0 {
			uptimeSec = int64(d / time.Second)
		}
	}

	rolloutActive := false
	rolloutPct := 0
	if s.serveApp && !s.rolloutDisabled() && s.revisionTag != "" {
		if st := s.currentRollout(ctx); st.inProgress() {
			rolloutActive = true
			rolloutPct = st.pct
		}
	}

	return statusSnapshot{
		OK:             overall == statusOperational,
		Status:         overall,
		Headline:       headline,
		Summary:        summary,
		Environment:    s.envName(),
		Topology:       topology,
		Version:        s.displayVersion(),
		Commit:         s.appCommit,
		BuiltAt:        s.appBuiltAt,
		RolloutActive:  rolloutActive,
		RolloutPercent: rolloutPct,
		CheckedAt:      now.Format(time.RFC3339),
		UptimeSeconds:  uptimeSec,
		HealthyCount:   healthy,
		TotalCount:     len(components),
		AvgLatencyMs:   avgLatency,
		Components:     components,
	}
}

func (s *Server) resolveStatusTarget(explicit, prodDefault string) string {
	v := strings.TrimRight(strings.TrimSpace(explicit), "/")
	if v != "" {
		return v
	}
	if s.envName() == "prod" {
		return strings.TrimRight(prodDefault, "/")
	}
	return ""
}

func (s *Server) probeHealthService(ctx context.Context, id, name, group, desc, baseURL string, critical bool) statusComponent {
	comp := statusComponent{
		ID:          id,
		Name:        name,
		Group:       group,
		Host:        publicDisplayHost(baseURL),
		Description: desc,
		Status:      statusOutage,
		Detail:      "Health check failed",
		Critical:    critical,
	}
	if baseURL == "" {
		comp.Status = statusDegraded
		comp.Detail = "Endpoint not configured"
		return comp
	}

	start := time.Now()
	pctx, cancel := context.WithTimeout(ctx, statusProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(pctx, http.MethodGet, baseURL+"/health", nil)
	if err != nil {
		return comp
	}
	req.Header.Set("User-Agent", "23step-status-probe/1.0")
	req.Header.Set("Accept", "application/json")

	res, err := s.statusHTTPClient().Do(req)
	ms := time.Since(start).Milliseconds()
	comp.LatencyMs = &ms
	if err != nil {
		comp.Detail = "Service unreachable or timed out"
		return comp
	}
	defer res.Body.Close()

	body, err := io.ReadAll(io.LimitReader(res.Body, statusMaxProbeBodyBytes))
	if err != nil {
		comp.Detail = "Unable to read health response"
		return comp
	}
	if res.StatusCode != http.StatusOK {
		comp.Detail = fmt.Sprintf("Unexpected HTTP %d from /health", res.StatusCode)
		return comp
	}
	var payload struct {
		OK bool `json:"ok"`
	}
	if err := json.Unmarshal(body, &payload); err != nil || !payload.OK {
		comp.Detail = "Health check reported unhealthy"
		return comp
	}
	if ms >= statusSlowThresholdMs {
		comp.Status = statusDegraded
		comp.Detail = "Responding with elevated latency"
		return comp
	}
	comp.Status = statusOperational
	comp.Detail = "Responding normally"
	return comp
}

func (s *Server) probeHTTPWebsite(ctx context.Context, id, name, group, desc, baseURL string) statusComponent {
	comp := statusComponent{
		ID:          id,
		Name:        name,
		Group:       group,
		Host:        publicDisplayHost(baseURL),
		Description: desc,
		Status:      statusOutage,
		Detail:      "Site check failed",
		Critical:    false,
	}
	start := time.Now()
	pctx, cancel := context.WithTimeout(ctx, statusProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(pctx, http.MethodGet, baseURL+"/", nil)
	if err != nil {
		return comp
	}
	req.Header.Set("User-Agent", "23step-status-probe/1.0")

	res, err := s.statusHTTPClient().Do(req)
	ms := time.Since(start).Milliseconds()
	comp.LatencyMs = &ms
	if err != nil {
		comp.Detail = "Website unreachable or timed out"
		return comp
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, statusMaxProbeBodyBytes))

	if res.StatusCode < 200 || res.StatusCode >= 300 {
		comp.Detail = fmt.Sprintf("Unexpected HTTP %d response", res.StatusCode)
		return comp
	}
	if ms >= statusSlowThresholdMs {
		comp.Status = statusDegraded
		comp.Detail = "Responding with elevated latency"
		return comp
	}
	comp.Status = statusOperational
	comp.Detail = "Serving documentation and installers"
	return comp
}

func (s *Server) probeDatabase(ctx context.Context) statusComponent {
	name := "Database"
	desc := "Tenant metadata, API keys, sessions, and audit log"
	if s.accounts != nil && s.accounts.IsPostgres() {
		name = "PostgreSQL Database"
		desc = "Cloud SQL PostgreSQL metadata, RLS-enforced workspaces, and audit log"
	} else {
		name = "SQLite Database"
	}
	comp := statusComponent{
		ID:          "database",
		Name:        name,
		Group:       "infrastructure",
		Description: desc,
		Status:      statusOutage,
		Detail:      "Database connection unavailable",
		Critical:    true,
	}
	if s.accounts == nil {
		return comp
	}
	start := time.Now()
	pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	err := s.accounts.Ping(pctx)
	ms := time.Since(start).Milliseconds()
	comp.LatencyMs = &ms
	if err != nil {
		comp.Detail = "Database ping failed"
		return comp
	}
	if ms >= statusSlowThresholdMs {
		comp.Status = statusDegraded
		comp.Detail = "Database responding with elevated latency"
		return comp
	}
	comp.Status = statusOperational
	comp.Detail = "Connected and responding normally"
	return comp
}

func (s *Server) probeStorage(ctx context.Context) statusComponent {
	name := "Object Storage"
	desc := "Captured frames, thumbnails, manifests, and release binaries"
	if _, ok := s.store.(*gcsStore); ok {
		name = "Cloud Object Storage"
		desc = "Google Cloud Storage frames, thumbnails, manifests, and dist artifacts"
	}
	comp := statusComponent{
		ID:          "storage",
		Name:        name,
		Group:       "infrastructure",
		Description: desc,
		Status:      statusOutage,
		Detail:      "Object storage unavailable",
		Critical:    true,
	}
	if s.store == nil {
		return comp
	}
	start := time.Now()
	pctx, cancel := context.WithTimeout(ctx, statusProbeTimeout)
	defer cancel()
	var err error
	if hc, ok := s.store.(healthChecker); ok {
		err = hc.CheckHealth(pctx)
	}
	ms := time.Since(start).Milliseconds()
	comp.LatencyMs = &ms
	if err != nil {
		comp.Detail = "Storage reachability check failed"
		return comp
	}
	if ms >= statusSlowThresholdMs {
		comp.Status = statusDegraded
		comp.Detail = "Storage responding with elevated latency"
		return comp
	}
	comp.Status = statusOperational
	comp.Detail = "Reachable and serving media normally"
	return comp
}

func (s *Server) probeMarketplace(ctx context.Context) statusComponent {
	comp := statusComponent{
		ID:          "marketplace",
		Name:        "AI Plugins & Workflows",
		Group:       "infrastructure",
		Description: "Session Marketplace orchestration for LastLook, Aegis, Lore, Stride, and sibling plugins",
		Status:      statusOperational,
		Detail:      "Plugin workflows ready",
		Critical:    false,
	}
	if s.mpEngine == nil {
		comp.Status = statusDegraded
		comp.Detail = "Marketplace engine not initialized"
		return comp
	}
	pluginCount := len(s.mpEngine.RegisteredPlugins())
	if !s.mpEngine.TemporalConfigured() {
		comp.Status = statusOperational
		if pluginCount > 0 {
			comp.Detail = fmt.Sprintf("In-process runner active · %d plugins registered", pluginCount)
		} else {
			comp.Detail = "In-process runner active"
		}
		return comp
	}

	start := time.Now()
	pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	err := s.mpEngine.CheckTemporalHealth(pctx)
	ms := time.Since(start).Milliseconds()
	comp.LatencyMs = &ms
	if err != nil {
		comp.Status = statusDegraded
		comp.Detail = "Workflow orchestrator disconnected; fallback runner active"
		return comp
	}
	if !s.mpEngine.EmbeddedWorkerDisabled() && !s.mpEngine.WorkerStarted() {
		comp.Status = statusDegraded
		comp.Detail = "Connected to Temporal; background worker restarting"
		return comp
	}
	if ms >= statusSlowThresholdMs {
		comp.Status = statusDegraded
		comp.Detail = "Workflow orchestrator responding with elevated latency"
		return comp
	}
	comp.Status = statusOperational
	if pluginCount > 0 {
		comp.Detail = fmt.Sprintf("Temporal connected · %d plugins active", pluginCount)
	} else {
		comp.Detail = "Temporal connected and healthy"
	}
	return comp
}

func publicDisplayHost(candidates ...string) string {
	for _, raw := range candidates {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		host := raw
		if strings.Contains(raw, "://") {
			if u, err := url.Parse(raw); err == nil && u.Hostname() != "" {
				host = u.Hostname()
			}
		} else if h, _, err := net.SplitHostPort(raw); err == nil && h != "" {
			host = h
		}
		host = strings.ToLower(strings.TrimSpace(host))
		if host == "" || host == "localhost" || net.ParseIP(host) != nil {
			continue
		}
		if strings.HasSuffix(host, ".run.app") {
			continue
		}
		return host
	}
	return ""
}

func statusDisplayLabel(st string) string {
	switch st {
	case statusOperational:
		return "Operational"
	case statusDegraded:
		return "Degraded"
	case statusOutage:
		return "Outage"
	default:
		return "Unknown"
	}
}

func formatStatusUptime(sec int64) string {
	if sec < 60 {
		return fmt.Sprintf("%ds", sec)
	}
	mins := sec / 60
	if mins < 60 {
		return fmt.Sprintf("%dm", mins)
	}
	hours := mins / 60
	remMins := mins % 60
	if hours < 24 {
		if remMins == 0 {
			return fmt.Sprintf("%dh", hours)
		}
		return fmt.Sprintf("%dh %dm", hours, remMins)
	}
	days := hours / 24
	remHours := hours % 24
	if remHours == 0 {
		return fmt.Sprintf("%dd", days)
	}
	return fmt.Sprintf("%dd %dh", days, remHours)
}

var statusTmplFuncs = template.FuncMap{
	"statusLabel": statusDisplayLabel,
	"formatMs": func(p *int64) string {
		if p == nil {
			return ""
		}
		if *p <= 0 {
			return "<1 ms"
		}
		return fmt.Sprintf("%d ms", *p)
	},
	"formatAvgMs": func(ms int64) string {
		if ms <= 0 {
			return "<1 ms"
		}
		return fmt.Sprintf("%d ms", ms)
	},
	"escapeAttr": html.EscapeString,
}

var statusPageTmpl = template.Must(template.New("status-page").Funcs(statusTmplFuncs).Parse(
	insertSmartlook(strings.Replace(statusPageHTML, "__APP_HEAD__", appHeadLinks, 1)),
))

const statusPageHTML = `<!DOCTYPE html>
<html lang="en">
<head>
__SMARTLOOK__
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png">
<title>Status · 23step</title>
{{.SEOHead}}
__APP_HEAD__
</head>
<body class="status-page">
{{.Header}}
<main class="wrap status-wrap" data-status-page data-overall-status="{{.Snap.Status}}">
  <section class="status-hero is-{{.Snap.Status}}" aria-live="polite" data-status-hero>
    <div class="status-hero-main">
      <div class="status-hero-eyebrow">
        <span class="kicker">23step live status</span>
        {{if .ShowEnvBadge}}<span class="badge site-footer-env">{{.Snap.Environment}}</span>{{end}}
      </div>
      <div class="status-hero-title-row">
        <span class="status-dot is-{{.Snap.Status}}" aria-hidden="true" data-status-dot></span>
        <h1 data-status-headline>{{.Snap.Headline}}</h1>
      </div>
      <p class="muted status-hero-sub" data-status-summary>{{.Snap.Summary}}</p>
    </div>
    <div class="status-hero-actions">
      <div class="status-checked-meta">
        <span class="status-checked-label">Last checked</span>
        <time class="localtime" datetime="{{.Snap.CheckedAt}}" data-status-checked>{{.Snap.CheckedAt}}</time>
      </div>
      <div class="status-action-row">
        <button type="button" class="btn btn-sm ghost" data-status-refresh>Refresh</button>
        <a class="btn btn-sm ghost" href="/status.json">JSON</a>
      </div>
    </div>
  </section>

  {{if .Snap.RolloutActive}}
  <div class="status-rollout-banner" role="status" data-status-rollout>
    <span class="status-dot is-operational" aria-hidden="true"></span>
    <span>Gradual production release rollout is currently in progress (<strong>{{.Snap.RolloutPercent}}%</strong> traffic shifted).</span>
  </div>
  {{end}}

  <section class="status-kpi-grid" aria-label="Status overview">
    <div class="status-kpi">
      <span class="status-kpi-label">Services Healthy</span>
      <strong class="status-kpi-value" data-status-healthy>{{.Snap.HealthyCount}} / {{.Snap.TotalCount}}</strong>
      <span class="status-kpi-sub">Active live checks</span>
    </div>
    <div class="status-kpi">
      <span class="status-kpi-label">Avg Probe Latency</span>
      <strong class="status-kpi-value" data-status-latency>{{formatAvgMs .Snap.AvgLatencyMs}}</strong>
      <span class="status-kpi-sub">Across monitored components</span>
    </div>
    <div class="status-kpi">
      <span class="status-kpi-label">Current State</span>
      <strong class="status-kpi-value is-{{.Snap.Status}}" data-status-state>{{.StatusLabel}}</strong>
      <span class="status-kpi-sub" data-status-topology>{{.Snap.Topology}} topology</span>
    </div>
    <div class="status-kpi">
      <span class="status-kpi-label">Running Build</span>
      <strong class="status-kpi-value status-kpi-mono" data-status-version>{{.Snap.Version}}</strong>
      <span class="status-kpi-sub" data-status-uptime>Instance uptime {{.UptimeLabel}}</span>
    </div>
  </section>

  <section class="card status-group" aria-labelledby="status-core-heading">
    <div class="status-group-head">
      <div>
        <h2 id="status-core-heading">Core Services</h2>
        <p class="muted status-group-sub">Public endpoints serving the web dashboard, agent ingest, MCP server, and docs.</p>
      </div>
    </div>
    <ul class="status-list" data-status-group="core">
      {{range .Core}}
      <li class="status-row" data-component-id="{{.ID}}">
        <div class="status-row-left">
          <span class="status-dot is-{{.Status}}" aria-hidden="true" data-comp-dot></span>
          <div class="status-row-info">
            <div class="status-row-title">
              <strong>{{.Name}}</strong>
              {{if .Host}}<code class="status-host">{{.Host}}</code>{{end}}
            </div>
            <p class="status-row-desc">{{.Description}}</p>
            <p class="status-row-detail" data-comp-detail>{{.Detail}}</p>
          </div>
        </div>
        <div class="status-row-right">
          {{if .LatencyMs}}<span class="status-latency" data-comp-latency>{{formatMs .LatencyMs}}</span>{{else}}<span class="status-latency" data-comp-latency hidden></span>{{end}}
          <span class="status-pill is-{{.Status}}" data-comp-badge>{{statusLabel .Status}}</span>
        </div>
      </li>
      {{end}}
    </ul>
  </section>

  <section class="card status-group" aria-labelledby="status-infra-heading">
    <div class="status-group-head">
      <div>
        <h2 id="status-infra-heading">Infrastructure &amp; Workers</h2>
        <p class="muted status-group-sub">Storage, relational data layer, and background AI plugin workflow orchestration.</p>
      </div>
    </div>
    <ul class="status-list" data-status-group="infrastructure">
      {{range .Infra}}
      <li class="status-row" data-component-id="{{.ID}}">
        <div class="status-row-left">
          <span class="status-dot is-{{.Status}}" aria-hidden="true" data-comp-dot></span>
          <div class="status-row-info">
            <div class="status-row-title">
              <strong>{{.Name}}</strong>
              {{if .Host}}<code class="status-host">{{.Host}}</code>{{end}}
            </div>
            <p class="status-row-desc">{{.Description}}</p>
            <p class="status-row-detail" data-comp-detail>{{.Detail}}</p>
          </div>
        </div>
        <div class="status-row-right">
          {{if .LatencyMs}}<span class="status-latency" data-comp-latency>{{formatMs .LatencyMs}}</span>{{else}}<span class="status-latency" data-comp-latency hidden></span>{{end}}
          <span class="status-pill is-{{.Status}}" data-comp-badge>{{statusLabel .Status}}</span>
        </div>
      </li>
      {{end}}
    </ul>
  </section>

  <section class="card status-history-card" aria-labelledby="status-history-heading">
    <div class="status-group-head">
      <div>
        <h2 id="status-history-heading">Recent Live Probes</h2>
        <p class="muted status-group-sub">Samples recorded by this running instance. Auto-refreshes every 30 seconds while this tab is active.</p>
      </div>
      <span class="status-history-legend" aria-hidden="true">
        <span><i class="status-dot is-operational"></i> Operational</span>
        <span><i class="status-dot is-degraded"></i> Degraded</span>
        <span><i class="status-dot is-outage"></i> Outage</span>
      </span>
    </div>
    <div class="status-bars" role="list" aria-label="Recent status checks" data-status-bars>
      {{range .EmptySlots}}
      <span class="status-bar is-empty" aria-hidden="true"></span>
      {{end}}
      {{range .Snap.RecentChecks}}
      <span class="status-bar is-{{.Status}}" role="listitem" title="{{.CheckedAt}} · {{statusLabel .Status}} ({{.Healthy}}/{{.Total}} healthy)"></span>
      {{end}}
    </div>
  </section>

  <section class="status-meta-bar" aria-label="Status resources">
    <div class="status-meta-links">
      <a href="/status.json">Machine-readable JSON (<code>/status.json</code>)</a>
      <span class="dot-sep" aria-hidden="true">·</span>
      <a href="/health">Service liveness (<code>/health</code>)</a>
      <span class="dot-sep" aria-hidden="true">·</span>
      <a href="https://23step.com/security">Security &amp; Trust</a>
      <span class="dot-sep" aria-hidden="true">·</span>
      <a href="mailto:support@23step.com">Report an issue (support@23step.com)</a>
    </div>
  </section>
</main>
<script>
(function () {
  var root = document.querySelector("[data-status-page]");
  if (!root) return;

  var labels = { operational: "Operational", degraded: "Degraded", outage: "Outage" };
  function statusLabel(s) { return labels[s] || "Unknown"; }

  function formatTime(iso) {
    var d = new Date(iso);
    if (isNaN(d.getTime())) return iso || "";
    return d.toLocaleString(undefined, {
      month: "short", day: "numeric", hour: "2-digit", minute: "2-digit", second: "2-digit"
    });
  }

  function formatUptime(sec) {
    sec = Number(sec) || 0;
    if (sec < 60) return sec + "s";
    var m = Math.floor(sec / 60);
    if (m < 60) return m + "m";
    var h = Math.floor(m / 60);
    var rm = m % 60;
    if (h < 24) return rm ? (h + "h " + rm + "m") : (h + "h");
    var d = Math.floor(h / 24);
    var rh = h % 24;
    return rh ? (d + "d " + rh + "h") : (d + "d");
  }

  function setStatusClass(el, st) {
    if (!el) return;
    el.classList.remove("is-operational", "is-degraded", "is-outage");
    if (st === "operational" || st === "degraded" || st === "outage") {
      el.classList.add("is-" + st);
    }
  }

  var checkedEl = root.querySelector("[data-status-checked]");
  if (checkedEl) {
    var initialIso = checkedEl.getAttribute("datetime");
    if (initialIso) checkedEl.textContent = formatTime(initialIso);
  }

  function applySnapshot(data) {
    if (!data || !Array.isArray(data.components)) return;
    root.setAttribute("data-overall-status", data.status || "operational");
    setStatusClass(root.querySelector("[data-status-hero]"), data.status);
    setStatusClass(root.querySelector("[data-status-dot]"), data.status);
    var hl = root.querySelector("[data-status-headline]");
    if (hl && data.headline) hl.textContent = data.headline;
    var sum = root.querySelector("[data-status-summary]");
    if (sum && data.summary) sum.textContent = data.summary;
    if (checkedEl && data.checked_at) {
      checkedEl.setAttribute("datetime", data.checked_at);
      checkedEl.textContent = formatTime(data.checked_at);
    }
    var healthy = root.querySelector("[data-status-healthy]");
    if (healthy) healthy.textContent = String(data.healthy_count) + " / " + String(data.total_count);
    var lat = root.querySelector("[data-status-latency]");
    if (lat) {
      var avg = Number(data.avg_latency_ms) || 0;
      lat.textContent = avg <= 0 ? "<1 ms" : (String(avg) + " ms");
    }
    var stateEl = root.querySelector("[data-status-state]");
    if (stateEl) {
      stateEl.textContent = statusLabel(data.status);
      setStatusClass(stateEl, data.status);
    }
    var verEl = root.querySelector("[data-status-version]");
    if (verEl && data.version) verEl.textContent = data.version;
    var upEl = root.querySelector("[data-status-uptime]");
    if (upEl && typeof data.uptime_seconds === "number") {
      upEl.textContent = "Instance uptime " + formatUptime(data.uptime_seconds);
    }

    for (var i = 0; i < data.components.length; i++) {
      var c = data.components[i];
      var row = root.querySelector('[data-component-id="' + c.id + '"]');
      if (!row) continue;
      setStatusClass(row.querySelector("[data-comp-dot]"), c.status);
      var det = row.querySelector("[data-comp-detail]");
      if (det && c.detail) det.textContent = c.detail;
      var latEl = row.querySelector("[data-comp-latency]");
      if (latEl) {
        if (typeof c.latency_ms === "number") {
          latEl.textContent = c.latency_ms <= 0 ? "<1 ms" : (String(c.latency_ms) + " ms");
          latEl.hidden = false;
        } else {
          latEl.hidden = true;
        }
      }
      var badge = row.querySelector("[data-comp-badge]");
      if (badge) {
        badge.textContent = statusLabel(c.status);
        setStatusClass(badge, c.status);
      }
    }

    var barsEl = root.querySelector("[data-status-bars]");
    if (barsEl && Array.isArray(data.recent_checks)) {
      while (barsEl.firstChild) barsEl.removeChild(barsEl.firstChild);
      var emptyCount = Math.max(0, 30 - data.recent_checks.length);
      for (var e = 0; e < emptyCount; e++) {
        var emptyBar = document.createElement("span");
        emptyBar.className = "status-bar is-empty";
        emptyBar.setAttribute("aria-hidden", "true");
        barsEl.appendChild(emptyBar);
      }
      for (var j = 0; j < data.recent_checks.length; j++) {
        var pt = data.recent_checks[j];
        var span = document.createElement("span");
        span.className = "status-bar is-" + (pt.status || "operational");
        span.setAttribute("role", "listitem");
        span.setAttribute("title", formatTime(pt.checked_at) + " · " + statusLabel(pt.status) + " (" + pt.healthy + "/" + pt.total + " healthy)");
        barsEl.appendChild(span);
      }
    }
  }

  var refreshBtn = root.querySelector("[data-status-refresh]");
  var inFlight = false;
  function poll(force) {
    if (!document.body.contains(root)) return;
    if (inFlight) return;
    inFlight = true;
    if (refreshBtn && force) {
      refreshBtn.disabled = true;
      refreshBtn.setAttribute("aria-busy", "true");
    }
    var url = force ? "/status.json?refresh=1" : "/status.json";
    fetch(url, { credentials: "omit", headers: { "Accept": "application/json" } })
      .then(function (r) { return r.ok ? r.json() : null; })
      .then(function (data) { if (data) applySnapshot(data); })
      .catch(function () {})
      .then(function () {
        inFlight = false;
        if (refreshBtn && force) {
          refreshBtn.disabled = false;
          refreshBtn.removeAttribute("aria-busy");
        }
      });
  }

  if (refreshBtn) {
    refreshBtn.addEventListener("click", function () { poll(true); });
  }

  var timer = window.setInterval(function () {
    if (!document.body.contains(root)) {
      window.clearInterval(timer);
      return;
    }
    if (document.visibilityState === "visible") {
      poll(false);
    }
  }, 30000);
})();
</script>
</body>
</html>
`
