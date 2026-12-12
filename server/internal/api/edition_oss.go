//go:build !ee

package api

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/23Step/23step/server/internal/lastlook"
	"github.com/23Step/23step/server/internal/marketplace"
	"github.com/23Step/23step/server/internal/mcp"
)

// BuildEdition identifies the default pure AGPL-3.0 open-source self-hosted build.
const BuildEdition = "oss"

type commercialFields struct{}

func (s *Server) initLicense(_ Config) {}

func (s *Server) applyDBSelfHost() {
	if s == nil || s.accounts == nil {
		return
	}
	if s.edition == "oss" || s.edition == "enterprise" {
		s.accounts.SetSelfHost(true, false, 0)
	}
}
func (s *Server) mcpMemoryProvider() mcp.MemoryProvider { return nil }
func (s *Server) initMemory(cfg Config)                 {}
func (s *Server) initSupportChat(cfg Config)            {}
func (s *Server) closeCommercial()                      {}
func (s *Server) enqueueMemoryRun(orgID, runID string)  {}
func (s *Server) enqueueMemoryPlugin(orgID, pluginID, sessionID string) {
}
func (s *Server) initCommercialMarketplace(
	cfg Config,
	objs marketplace.ObjectReader,
	vCfg lastlook.VertexConfig,
	onNotify func(orgID, kind, sessionID string),
) {
}

const (
	polygraphStalePendingAfter = 5 * time.Minute
)

func (s *Server) handleCommercialBundlePlugin(ctx context.Context, env marketplace.SessionEnvelope) error {
	return nil
}

func (s *Server) registerCommercialMarketplaceWorkers() {}

func (s *Server) ossCommercialUpgrade(w http.ResponseWriter, r *http.Request) {
	if wantsJSON(r) || r.Header.Get("Authorization") != "" {
		writeErr(w, http.StatusNotImplemented, "this feature is available in 23step Cloud & Enterprise (23step OSS includes core replay, Watchtower security, MCP, CodeStamp, and BYOK LastLook)")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`<!DOCTYPE html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>23step Cloud &amp; Enterprise</title>` +
		appHeadLinks + `</head><body>` + string(s.pageHeader(r, "marketplace")) +
		`<main class="wrap stack"><section class="card"><span class="kicker">23step OSS (AGPLv3)</span><h1>Available in 23step Cloud &amp; Enterprise</h1>` +
		`<p class="muted">Your self-hosted 23step OSS (AGPL-3.0) instance includes unlimited local users, full capture, visual replay, Watchtower org security, search, OAuth 2.1 MCP, direct CodeStamp badges, and the BYOK <strong>LastLook</strong> review plugin. Enterprise SSO (OIDC, Trusted Auth Proxy, Microsoft Entra ID), Cloud Badge Relay, Shared Team Brain, and additional AI Marketplace suites (DebtRadar, SchemaWatch, Stride, TestForge, Aegis, Polygraph, Attest, ShipLog, GuideCraft, ADR, TechRadar, Skilled) are available on <a href="https://23step.com/pricing">23step Cloud &amp; Enterprise</a>.</p>` +
		`<p><a class="btn" href="/app/marketplace/lastlook">Open LastLook (BYOK)</a> <a class="btn ghost" href="/app/sessions">Back to Sessions</a></p></section></main></body></html>`))
}

func (s *Server) registerCommercialRoutes(mux *http.ServeMux) {
	for _, p := range []string{
		"/app/marketplace/adr", "/app/marketplace/lore", "/app/marketplace/stride", "/app/marketplace/debtradar",
		"/app/marketplace/polygraph", "/app/marketplace/aegis",
		"/app/marketplace/attest", "/app/marketplace/schemawatch", "/app/marketplace/guidecraft",
		"/app/marketplace/shiplog", "/app/marketplace/techradar", "/app/marketplace/testforge",
		"/app/marketplace/skilled", "/app/brain",
	} {
		mux.HandleFunc("GET "+p, s.ossCommercialUpgrade)
	}
	mux.HandleFunc("POST /api/support/chat", func(w http.ResponseWriter, r *http.Request) {
		writeErr(w, http.StatusNotFound, "support chat is disabled in 23step OSS")
	})
}

func demoOptionLabel(kind, val string) string {
	val = strings.TrimSpace(val)
	if val == "" {
		return "—"
	}
	return val
}

func demoOptionLabelsJoin(kind string, vals []string, other string) string {
	out := make([]string, 0, len(vals)+1)
	for _, v := range vals {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	if other = strings.TrimSpace(other); other != "" {
		out = append(out, "Other: "+other)
	}
	if len(out) == 0 {
		return "—"
	}
	return strings.Join(out, ", ")
}
