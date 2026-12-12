//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise

package api

import (
	"context"
	"html"
	"log"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/server/ee/auditplugins"
	"github.com/23Step/23step/server/ee/debtradar"
	"github.com/23Step/23step/server/ee/guidecraft"
	"github.com/23Step/23step/server/ee/licensing"
	"github.com/23Step/23step/server/ee/lore"
	"github.com/23Step/23step/server/ee/memory"
	"github.com/23Step/23step/server/ee/polygraph"
	"github.com/23Step/23step/server/ee/schemawatch"
	"github.com/23Step/23step/server/ee/shiplog"
	"github.com/23Step/23step/server/ee/skilled"
	"github.com/23Step/23step/server/ee/stride"
	"github.com/23Step/23step/server/ee/support"
	"github.com/23Step/23step/server/ee/techradar"
	"github.com/23Step/23step/server/ee/testforge"
	"github.com/23Step/23step/server/internal/lastlook"
	"github.com/23Step/23step/server/internal/marketplace"
	"github.com/23Step/23step/server/internal/mcp"
)

// BuildEdition identifies the compiled distribution ("cloud" for -tags ee builds,
// "oss" for default pure AGPL-3.0 open-source builds).
const BuildEdition = "cloud"

type commercialFields struct {
	licenseState          licensing.State
	licenseTestBypass     bool
	loreGen               *lore.Generator
	loreWorker            *lore.Worker
	strideGen             *stride.Generator
	strideWorker          *stride.Worker
	aegisGen              *auditplugins.Generator
	aegisWorker           *auditplugins.Worker
	attestGen             *auditplugins.Generator
	attestWorker          *auditplugins.Worker
	schemaWatchGen        *schemawatch.Generator
	schemaWatchWorker     *schemawatch.Worker
	testforgeGen          *testforge.Generator
	testforgeWorker       *testforge.Worker
	debtradarGen          *debtradar.Generator
	debtradarWorker       *debtradar.Worker
	polygraphGen          *polygraph.Generator
	polygraphWorker       *polygraph.Worker
	guidecraftGen         *guidecraft.Generator
	guidecraftWorker      *guidecraft.Worker
	shiplogGen            *shiplog.Generator
	shiplogWorker         *shiplog.Worker
	techradarGen          *techradar.Generator
	techradarWorker       *techradar.Worker
	skilledGen            *skilled.Generator
	skilledWorker         *skilled.Worker
	memory                *memory.Service
	supportBot            *support.Bot
	supportLimit          *annLimiter
	supportGlobalLimit    *annLimiter
	supportAllowedOrigins []string
	demoLimit             *annLimiter
	demoGlobalLimit       *annLimiter
}

func (s *Server) initLicense(cfg Config) {
	if s.edition == "oss" {
		return
	}
	if testing.Testing() && !cfg.RequireLicense && strings.TrimSpace(cfg.LicenseKey) == "" && strings.TrimSpace(cfg.LicenseKeyFile) == "" {
		s.licenseTestBypass = true
		return
	}
	st := licensing.Resolve(cfg.LicenseKey, cfg.LicenseKeyFile, cfg.LicensePubKey, time.Now().UTC())
	s.licenseState = st
	switch {
	case st.Active && st.InGrace:
		log.Printf("23step-ee: WARNING license in grace period — %s (renew at https://23step.com/pricing)", st.Summary())
	case st.Active:
		log.Printf("23step-ee: license %s", st.Summary())
	default:
		log.Printf("23step-ee: Enterprise features disabled (%s) — running in AGPL-3.0 OSS mode with unlimited local users; set STEP23_LICENSE_KEY to unlock Enterprise SSO, AI Marketplace plugins, and Shared Team Brain (see COMMERCIAL_LICENSE.md)", st.Summary())
	}
}

func (s *Server) applyDBSelfHost() {
	if s == nil || s.accounts == nil {
		return
	}
	switch s.edition {
	case "oss":
		s.accounts.SetSelfHost(true, false, 0)
	case "enterprise":
		licensed := s.licenseTestBypass || s.licenseState.Active
		maxSeats := 0
		if licensed {
			maxSeats = s.licenseState.MaxSeats()
		}
		s.accounts.SetSelfHost(true, licensed, maxSeats)
	}
}

func (s *Server) eeHas(feature string) bool {
	if s == nil || s.edition == "oss" {
		return false
	}
	if s.licenseTestBypass {
		return true
	}
	return s.licenseState.Has(feature)
}

func (s *Server) eeLicenseRequired(w http.ResponseWriter, r *http.Request, featureLabel string) {
	if wantsJSON(r) || r.Header.Get("Authorization") != "" {
		writeErr(w, http.StatusPaymentRequired, featureLabel+" requires a valid 23step Enterprise license (set STEP23_LICENSE_KEY; see COMMERCIAL_LICENSE.md)")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusPaymentRequired)
	safe := html.EscapeString(featureLabel)
	_, _ = w.Write([]byte(`<!DOCTYPE html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>23step Enterprise License Required</title>` +
		appHeadLinks + `</head><body>` + string(s.pageHeader(r, "marketplace")) +
		`<main class="wrap stack"><section class="card"><span class="kicker">23step Enterprise</span><h1>` + safe + ` requires an Enterprise license</h1>` +
		`<p class="muted">Core replay, Watchtower org security, unlimited local users, OAuth 2.1 MCP, direct CodeStamp badges, and BYOK <strong>LastLook</strong> are active under AGPL-3.0. Configure a signed <code>STEP23_LICENSE_KEY</code> to enable Enterprise SSO, Cloud Badge Relay, Shared Team Brain, and the full AI Marketplace suite — see <a href="https://23step.com/pricing">23step.com/pricing</a>.</p>` +
		`<p><a class="btn" href="/app/marketplace/lastlook">Open LastLook (BYOK)</a> <a class="btn ghost" href="/app/sessions">Back to Sessions</a></p></section></main></body></html>`))
}

func (s *Server) mcpMemoryProvider() mcp.MemoryProvider {
	if !s.eeHas(licensing.FeatureMemory) {
		return nil
	}
	return s.memory
}

func (s *Server) closeCommercial() {
	if s.memory != nil {
		s.memory.Close()
	}
}

func (s *Server) enqueueMemoryRun(orgID, runID string) {
	if s.memory != nil {
		s.memory.EnqueueRun(orgID, runID)
	}
}

func (s *Server) enqueueMemoryPlugin(orgID, pluginID, sessionID string) {
	if s.memory != nil {
		s.memory.EnqueuePlugin(orgID, pluginID, sessionID)
	}
}

func (s *Server) handleCommercialBundlePlugin(ctx context.Context, env marketplace.SessionEnvelope) error {
	var firstErr error
	if s.aegisWorker != nil {
		if _, err := s.aegisWorker.HandleSession(ctx, env); err != nil {
			log.Printf("bundle aegis worker (%s/%s): %v", env.OrgID, env.SessionID, err)
			firstErr = err
		}
	}
	if s.shiplogWorker != nil {
		if _, err := s.shiplogWorker.HandleSession(ctx, env); err != nil {
			log.Printf("bundle shiplog worker (%s/%s): %v", env.OrgID, env.SessionID, err)
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

func (s *Server) initCommercialMarketplace(
	cfg Config,
	objs marketplace.ObjectReader,
	vCfg lastlook.VertexConfig,
	onNotify func(orgID, kind, sessionID string),
) {
	if !s.eeHas(licensing.FeaturePlugins) && !s.eeHas(licensing.FeatureAttest) {
		return
	}
	if s.eeHas(licensing.FeaturePlugins) {
		s.loreGen = lore.NewGenerator(vCfg)
		s.loreWorker = lore.NewWorker(s.accounts, objs, s.loreGen, lore.WorkerConfig{
			OnNotify: onNotify,
		})
		s.strideGen = stride.NewGenerator(stride.VertexConfig{
			ProjectID:     cfg.VertexProject,
			Location:      cfg.VertexLocation,
			Model:         cfg.VertexModel,
			ThinkingLevel: cfg.VertexThinkingLevel,
			Endpoint:      cfg.VertexEndpoint,
			APIKey:        cfg.VertexAPIKey,
		})
		s.strideWorker = stride.NewWorker(s.accounts, objs, s.strideGen, stride.WorkerConfig{
			OnNotify: onNotify,
		})
		s.debtradarGen = debtradar.NewGenerator(debtradar.VertexConfig{
			ProjectID:     cfg.VertexProject,
			Location:      cfg.VertexLocation,
			Model:         cfg.VertexModel,
			ThinkingLevel: cfg.VertexThinkingLevel,
			Endpoint:      cfg.VertexEndpoint,
			APIKey:        cfg.VertexAPIKey,
		})
		s.debtradarWorker = debtradar.NewWorker(s.accounts, objs, s.debtradarGen, debtradar.WorkerConfig{
			OnNotify: onNotify,
		})
		s.polygraphGen = polygraph.NewGenerator(polygraph.VertexConfig{
			ProjectID:     cfg.VertexProject,
			Location:      cfg.VertexLocation,
			Model:         cfg.VertexModel,
			ThinkingLevel: cfg.VertexThinkingLevel,
			Endpoint:      cfg.VertexEndpoint,
			APIKey:        cfg.VertexAPIKey,
		})
		s.polygraphWorker = polygraph.NewWorker(s.accounts, objs, s.polygraphGen, polygraph.WorkerConfig{
			OnNotify: onNotify,
		})
		auditVertexCfg := auditplugins.VertexConfig{
			ProjectID:     cfg.VertexProject,
			Location:      cfg.VertexLocation,
			Model:         cfg.VertexModel,
			DeepModel:     cfg.VertexDeepModel,
			ThinkingLevel: cfg.VertexThinkingLevel,
			Endpoint:      cfg.VertexEndpoint,
			APIKey:        cfg.VertexAPIKey,
		}
		s.aegisGen = auditplugins.NewGenerator(auditplugins.PluginAegis, auditVertexCfg)
		s.aegisWorker = auditplugins.NewWorker(auditplugins.PluginAegis, s.accounts, objs, s.aegisGen, auditplugins.WorkerConfig{
			OnNotify: onNotify,
		})
	}
	if s.eeHas(licensing.FeaturePlugins) || s.eeHas(licensing.FeatureAttest) {
		attestVertexCfg := auditplugins.VertexConfig{
			ProjectID:     cfg.VertexProject,
			Location:      cfg.VertexLocation,
			Model:         cfg.VertexModel,
			DeepModel:     cfg.VertexDeepModel,
			ThinkingLevel: cfg.VertexThinkingLevel,
			Endpoint:      cfg.VertexEndpoint,
			APIKey:        cfg.VertexAPIKey,
		}
		s.attestGen = auditplugins.NewGenerator(auditplugins.PluginAttest, attestVertexCfg)
		s.attestWorker = auditplugins.NewWorker(auditplugins.PluginAttest, s.accounts, objs, s.attestGen, auditplugins.WorkerConfig{
			OnNotify: onNotify,
		})
	}
	if !s.eeHas(licensing.FeaturePlugins) {
		return
	}
	s.schemaWatchGen = schemawatch.NewGenerator(schemawatch.VertexConfig{
		ProjectID:     cfg.VertexProject,
		Location:      cfg.VertexLocation,
		Model:         cfg.VertexModel,
		ThinkingLevel: cfg.VertexThinkingLevel,
		Endpoint:      cfg.VertexEndpoint,
		APIKey:        cfg.VertexAPIKey,
	})
	s.schemaWatchWorker = schemawatch.NewWorker(s.accounts, objs, s.schemaWatchGen, schemawatch.WorkerConfig{
		OnNotify: onNotify,
	})
	s.testforgeGen = testforge.NewGenerator(testforge.VertexConfig{
		ProjectID:     cfg.VertexProject,
		Location:      cfg.VertexLocation,
		Model:         cfg.VertexModel,
		DeepModel:     cfg.VertexDeepModel,
		ThinkingLevel: cfg.VertexThinkingLevel,
		Endpoint:      cfg.VertexEndpoint,
		APIKey:        cfg.VertexAPIKey,
	})
	s.testforgeWorker = testforge.NewWorker(s.accounts, objs, s.testforgeGen, testforge.WorkerConfig{
		OnNotify: onNotify,
	})
	s.guidecraftGen = guidecraft.NewGenerator(guidecraft.VertexConfig{
		ProjectID:     cfg.VertexProject,
		Location:      cfg.VertexLocation,
		Model:         cfg.VertexModel,
		ThinkingLevel: cfg.VertexThinkingLevel,
		Endpoint:      cfg.VertexEndpoint,
		APIKey:        cfg.VertexAPIKey,
	})
	s.guidecraftWorker = guidecraft.NewWorker(s.accounts, objs, s.guidecraftGen, guidecraft.WorkerConfig{
		OnNotify: onNotify,
	})
	s.techradarGen = techradar.NewGenerator(vCfg)
	s.techradarWorker = techradar.NewWorker(s.accounts, objs, s.techradarGen, techradar.WorkerConfig{
		OnNotify: onNotify,
	})
	s.shiplogGen = shiplog.NewGenerator(shiplog.VertexConfig{
		ProjectID:     cfg.VertexProject,
		Location:      cfg.VertexLocation,
		Model:         cfg.VertexModel,
		ThinkingLevel: cfg.VertexThinkingLevel,
		Endpoint:      cfg.VertexEndpoint,
		APIKey:        cfg.VertexAPIKey,
	})
	s.shiplogWorker = shiplog.NewWorker(s.accounts, objs, s.shiplogGen, shiplog.WorkerConfig{
		OnNotify: onNotify,
	})
	s.skilledGen = skilled.NewGenerator(skilled.VertexConfig{
		ProjectID:     cfg.VertexProject,
		Location:      cfg.VertexLocation,
		Model:         cfg.VertexModel,
		DeepModel:     cfg.VertexDeepModel,
		ThinkingLevel: cfg.VertexThinkingLevel,
		Endpoint:      cfg.VertexEndpoint,
		APIKey:        cfg.VertexAPIKey,
	})
	s.skilledWorker = skilled.NewWorker(s.accounts, objs, s.skilledGen, skilled.WorkerConfig{
		OnNotify: onNotify,
	})
}

func (s *Server) registerCommercialMarketplaceWorkers() {
	if s.mpEngine == nil || (!s.eeHas(licensing.FeaturePlugins) && !s.eeHas(licensing.FeatureAttest)) {
		return
	}
	if s.loreWorker != nil {
		s.mpEngine.RegisterPlugin(s.loreWorker)
	}
	if s.strideWorker != nil {
		s.mpEngine.RegisterPlugin(s.strideWorker)
	}
	if s.debtradarWorker != nil {
		s.mpEngine.RegisterPlugin(s.debtradarWorker)
	}
	if s.polygraphWorker != nil {
		s.mpEngine.RegisterPlugin(s.polygraphWorker)
	}
	if s.aegisWorker != nil {
		s.mpEngine.RegisterPlugin(s.aegisWorker)
	}
	if s.attestWorker != nil {
		s.mpEngine.RegisterPlugin(s.attestWorker)
	}
	if s.schemaWatchWorker != nil {
		s.mpEngine.RegisterPlugin(s.schemaWatchWorker)
	}
	if s.guidecraftWorker != nil {
		s.mpEngine.RegisterPlugin(s.guidecraftWorker)
	}
	if s.shiplogWorker != nil {
		s.mpEngine.RegisterPlugin(s.shiplogWorker)
	}
	if s.techradarWorker != nil {
		s.mpEngine.RegisterPlugin(s.techradarWorker)
	}
	if s.testforgeWorker != nil {
		s.mpEngine.RegisterPlugin(s.testforgeWorker)
	}
	if s.skilledWorker != nil {
		s.mpEngine.RegisterPlugin(s.skilledWorker)
	}
}

func (s *Server) registerCommercialRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /demo", s.demoPage)
	mux.HandleFunc("GET /demo/{$}", s.demoRedirect)
	mux.HandleFunc("POST /demo", s.demoSubmit)
	mux.HandleFunc("GET /request-demo", s.demoRedirect)
	mux.HandleFunc("GET /book-demo", s.demoRedirect)
	mux.HandleFunc("POST /api/support/chat", s.postSupportChat)
	mux.HandleFunc("OPTIONS /api/support/chat", s.supportChatPreflight)
	pluginsGated := !s.eeHas(licensing.FeaturePlugins)
	attestGated := !s.eeHas(licensing.FeaturePlugins) && !s.eeHas(licensing.FeatureAttest)
	memoryGated := !s.eeHas(licensing.FeatureMemory)
	if pluginsGated {
		for _, p := range []string{
			"/app/marketplace/adr", "/app/marketplace/lore", "/app/marketplace/stride", "/app/marketplace/debtradar",
			"/app/marketplace/polygraph", "/app/marketplace/aegis",
			"/app/marketplace/schemawatch", "/app/marketplace/guidecraft",
			"/app/marketplace/shiplog", "/app/marketplace/techradar", "/app/marketplace/testforge",
			"/app/marketplace/skilled",
		} {
			mux.HandleFunc("GET "+p, func(w http.ResponseWriter, r *http.Request) {
				s.eeLicenseRequired(w, r, "AI Marketplace Plugins")
			})
			mux.HandleFunc("POST "+p+"/request", func(w http.ResponseWriter, r *http.Request) {
				s.eeLicenseRequired(w, r, "AI Marketplace Plugins")
			})
		}
	}
	if attestGated {
		mux.HandleFunc("GET /app/marketplace/attest", func(w http.ResponseWriter, r *http.Request) {
			s.eeLicenseRequired(w, r, "Enterprise Attest Governance")
		})
		mux.HandleFunc("POST /app/marketplace/attest/request", func(w http.ResponseWriter, r *http.Request) {
			s.eeLicenseRequired(w, r, "Enterprise Attest Governance")
		})
	}
	if !pluginsGated {
		for _, pfx := range []string{"/app/marketplace/adr", "/app/marketplace/lore"} {
			mux.HandleFunc("GET "+pfx, s.loreHomePage)
			mux.HandleFunc("GET "+pfx+"/settings", s.loreSettingsPage)
			mux.HandleFunc("POST "+pfx+"/request", s.loreRequestOnDemand)
			mux.HandleFunc("GET "+pfx+"/{id}", s.loreDocPage)
			mux.HandleFunc("GET "+pfx+"/{id}/download", s.loreDownloadMarkdown)
			mux.HandleFunc("PATCH "+pfx+"/{id}", s.patchLoreDoc)
			mux.HandleFunc("DELETE "+pfx+"/{id}", s.deleteLoreDoc)
			mux.HandleFunc("GET "+pfx+"/{id}/thumb/{run}/{seq}", s.loreDocThumb)
			mux.HandleFunc("GET "+pfx+"/{id}/frames/{run}/{seq}", s.loreDocFrame)
			mux.HandleFunc("POST "+pfx+"/{id}/generate", s.loreGenerateNow)
		}
		mux.HandleFunc("GET /l/{id}", s.loreDocPage)
		mux.HandleFunc("GET /l/{id}/download", s.loreDownloadMarkdown)
		mux.HandleFunc("PATCH /l/{id}", s.patchLoreDoc)
		mux.HandleFunc("DELETE /l/{id}", s.deleteLoreDoc)
		mux.HandleFunc("GET /l/{id}/thumb/{run}/{seq}", s.loreDocThumb)
		mux.HandleFunc("GET /l/{id}/frames/{run}/{seq}", s.loreDocFrame)
		mux.HandleFunc("GET /app/marketplace/stride", s.strideFeedPage)
		mux.HandleFunc("GET /app/marketplace/stride/settings", s.strideSettingsPage)
		mux.HandleFunc("POST /app/marketplace/stride/request", s.strideRequestOnDemand)
		mux.HandleFunc("GET /app/marketplace/stride/{id}", s.strideDocPage)
		mux.HandleFunc("PATCH /app/marketplace/stride/{id}", s.patchStrideDoc)
		mux.HandleFunc("POST /app/marketplace/stride/{id}/generate", s.strideGenerateNow)
		mux.HandleFunc("GET /e/{id}", s.strideDocPage)
		mux.HandleFunc("PATCH /e/{id}", s.patchStrideDoc)
		mux.HandleFunc("GET /app/marketplace/debtradar", s.debtradarFeedPage)
		mux.HandleFunc("GET /app/marketplace/debtradar/settings", s.debtradarSettingsPage)
		mux.HandleFunc("POST /app/marketplace/debtradar/request", s.debtradarRequestOnDemand)
		mux.HandleFunc("GET /app/marketplace/debtradar/{id}", s.debtradarDocPage)
		mux.HandleFunc("PATCH /app/marketplace/debtradar/{id}", s.patchDebtRadarDoc)
		mux.HandleFunc("POST /app/marketplace/debtradar/{id}/generate", s.debtradarGenerateNow)
		mux.HandleFunc("GET /d/{id}", s.debtradarDocPage)
		mux.HandleFunc("PATCH /d/{id}", s.patchDebtRadarDoc)
		mux.HandleFunc("GET /app/marketplace/polygraph", s.polygraphFeedPage)
		mux.HandleFunc("GET /app/marketplace/polygraph/settings", s.polygraphSettingsPage)
		mux.HandleFunc("POST /app/marketplace/polygraph/request", s.polygraphRequestOnDemand)
		mux.HandleFunc("GET /app/marketplace/polygraph/{id}", s.polygraphDocPage)
		mux.HandleFunc("PATCH /app/marketplace/polygraph/{id}", s.patchPolygraphDoc)
		mux.HandleFunc("POST /app/marketplace/polygraph/{id}/generate", s.polygraphGenerateNow)
		mux.HandleFunc("GET /p/{id}", s.polygraphDocPage)
		mux.HandleFunc("PATCH /p/{id}", s.patchPolygraphDoc)
		mux.HandleFunc("GET /app/marketplace/aegis", s.aegisFeedPage)
		mux.HandleFunc("GET /app/marketplace/aegis/settings", s.aegisSettingsPage)
		mux.HandleFunc("POST /app/marketplace/aegis/request", s.aegisRequestOnDemand)
		mux.HandleFunc("GET /app/marketplace/aegis/{id}", s.aegisDocPage)
		mux.HandleFunc("PATCH /app/marketplace/aegis/{id}", s.patchAegisDoc)
		mux.HandleFunc("GET /app/marketplace/aegis/{id}/thumb/{run}/{seq}", s.aegisDocThumb)
		mux.HandleFunc("GET /app/marketplace/aegis/{id}/frames/{run}/{seq}", s.aegisDocFrame)
		mux.HandleFunc("POST /app/marketplace/aegis/{id}/generate", s.aegisGenerateNow)
		mux.HandleFunc("GET /a/{id}", s.aegisDocPage)
		mux.HandleFunc("PATCH /a/{id}", s.patchAegisDoc)
		mux.HandleFunc("GET /a/{id}/thumb/{run}/{seq}", s.aegisDocThumb)
		mux.HandleFunc("GET /a/{id}/frames/{run}/{seq}", s.aegisDocFrame)
	}
	if !attestGated {
		mux.HandleFunc("GET /app/marketplace/attest", s.attestFeedPage)
		mux.HandleFunc("GET /app/marketplace/attest/settings", s.attestSettingsPage)
		mux.HandleFunc("POST /app/marketplace/attest/request", s.attestRequestOnDemand)
		mux.HandleFunc("GET /app/marketplace/attest/{id}", s.attestDocPage)
		mux.HandleFunc("PATCH /app/marketplace/attest/{id}", s.patchAttestDoc)
		mux.HandleFunc("GET /app/marketplace/attest/{id}/thumb/{run}/{seq}", s.attestDocThumb)
		mux.HandleFunc("GET /app/marketplace/attest/{id}/frames/{run}/{seq}", s.attestDocFrame)
		mux.HandleFunc("POST /app/marketplace/attest/{id}/generate", s.attestGenerateNow)
		mux.HandleFunc("GET /t/{id}", s.attestDocPage)
		mux.HandleFunc("PATCH /t/{id}", s.patchAttestDoc)
		mux.HandleFunc("GET /t/{id}/thumb/{run}/{seq}", s.attestDocThumb)
		mux.HandleFunc("GET /t/{id}/frames/{run}/{seq}", s.attestDocFrame)
	}
	if !pluginsGated {
		mux.HandleFunc("GET /app/marketplace/schemawatch", s.schemaWatchFeedPage)
		mux.HandleFunc("GET /app/marketplace/schemawatch/settings", s.schemaWatchSettingsPage)
		mux.HandleFunc("POST /app/marketplace/schemawatch/request", s.schemaWatchRequestOnDemand)
		mux.HandleFunc("GET /app/marketplace/schemawatch/{id}", s.schemaWatchDocPage)
		mux.HandleFunc("PATCH /app/marketplace/schemawatch/{id}", s.patchSchemaWatchDoc)
		mux.HandleFunc("POST /app/marketplace/schemawatch/{id}/generate", s.schemaWatchGenerateNow)
		mux.HandleFunc("GET /w/{id}", s.schemaWatchDocPage)
		mux.HandleFunc("PATCH /w/{id}", s.patchSchemaWatchDoc)
		mux.HandleFunc("GET /app/marketplace/guidecraft", s.guidecraftFeedPage)
		mux.HandleFunc("GET /app/marketplace/guidecraft/settings", s.guidecraftSettingsPage)
		mux.HandleFunc("POST /app/marketplace/guidecraft/request", s.guidecraftRequestOnDemand)
		mux.HandleFunc("GET /app/marketplace/guidecraft/{id}", s.guidecraftDocPage)
		mux.HandleFunc("PATCH /app/marketplace/guidecraft/{id}", s.patchGuidecraftDoc)
		mux.HandleFunc("GET /app/marketplace/guidecraft/{id}/thumb/{run}/{seq}", s.guidecraftDocThumb)
		mux.HandleFunc("GET /app/marketplace/guidecraft/{id}/frames/{run}/{seq}", s.guidecraftDocFrame)
		mux.HandleFunc("POST /app/marketplace/guidecraft/{id}/generate", s.guidecraftGenerateNow)
		mux.HandleFunc("GET /g/{id}", s.guidecraftDocPage)
		mux.HandleFunc("PATCH /g/{id}", s.patchGuidecraftDoc)
		mux.HandleFunc("GET /g/{id}/thumb/{run}/{seq}", s.guidecraftDocThumb)
		mux.HandleFunc("GET /g/{id}/frames/{run}/{seq}", s.guidecraftDocFrame)
		mux.HandleFunc("GET /app/marketplace/shiplog", s.shiplogHomePage)
		mux.HandleFunc("GET /app/marketplace/shiplog/rollup.md", s.shiplogRollupMarkdown)
		mux.HandleFunc("GET /app/marketplace/shiplog/settings", s.shiplogSettingsPage)
		mux.HandleFunc("POST /app/marketplace/shiplog/request", s.shiplogRequestOnDemand)
		mux.HandleFunc("GET /app/marketplace/shiplog/{id}", s.shiplogDocPage)
		mux.HandleFunc("PATCH /app/marketplace/shiplog/{id}", s.patchShipLogDoc)
		mux.HandleFunc("GET /app/marketplace/shiplog/{id}/thumb/{run}/{seq}", s.shiplogDocThumb)
		mux.HandleFunc("GET /app/marketplace/shiplog/{id}/frames/{run}/{seq}", s.shiplogDocFrame)
		mux.HandleFunc("POST /app/marketplace/shiplog/{id}/generate", s.shiplogGenerateNow)
		mux.HandleFunc("GET /r/{id}", s.shiplogDocPage)
		mux.HandleFunc("PATCH /r/{id}", s.patchShipLogDoc)
		mux.HandleFunc("GET /r/{id}/thumb/{run}/{seq}", s.shiplogDocThumb)
		mux.HandleFunc("GET /r/{id}/frames/{run}/{seq}", s.shiplogDocFrame)
		mux.HandleFunc("GET /app/marketplace/techradar", s.techradarHomePage)
		mux.HandleFunc("GET /app/marketplace/techradar/settings", s.techradarSettingsPage)
		mux.HandleFunc("POST /app/marketplace/techradar/request", s.techradarRequestOnDemand)
		mux.HandleFunc("GET /app/marketplace/techradar/{id}", s.techradarDocPage)
		mux.HandleFunc("PATCH /app/marketplace/techradar/{id}", s.patchTechRadarDoc)
		mux.HandleFunc("GET /app/marketplace/techradar/{id}/thumb/{run}/{seq}", s.techradarDocThumb)
		mux.HandleFunc("GET /app/marketplace/techradar/{id}/frames/{run}/{seq}", s.techradarDocFrame)
		mux.HandleFunc("POST /app/marketplace/techradar/{id}/generate", s.techradarGenerateNow)
		mux.HandleFunc("GET /n/{id}", s.techradarDocPage)
		mux.HandleFunc("PATCH /n/{id}", s.patchTechRadarDoc)
		mux.HandleFunc("GET /n/{id}/thumb/{run}/{seq}", s.techradarDocThumb)
		mux.HandleFunc("GET /n/{id}/frames/{run}/{seq}", s.techradarDocFrame)
		mux.HandleFunc("GET /app/marketplace/testforge", s.testforgeFeedPage)
		mux.HandleFunc("GET /app/marketplace/testforge/settings", s.testforgeSettingsPage)
		mux.HandleFunc("POST /app/marketplace/testforge/request", s.testforgeRequestOnDemand)
		mux.HandleFunc("GET /app/marketplace/testforge/{id}", s.testforgeDocPage)
		mux.HandleFunc("PATCH /app/marketplace/testforge/{id}", s.patchTestForgeDoc)
		mux.HandleFunc("GET /app/marketplace/testforge/{id}/thumb/{run}/{seq}", s.testforgeDocThumb)
		mux.HandleFunc("GET /app/marketplace/testforge/{id}/frames/{run}/{seq}", s.testforgeDocFrame)
		mux.HandleFunc("POST /app/marketplace/testforge/{id}/generate", s.testforgeGenerateNow)
		mux.HandleFunc("GET /f/{id}", s.testforgeDocPage)
		mux.HandleFunc("PATCH /f/{id}", s.patchTestForgeDoc)
		mux.HandleFunc("GET /f/{id}/thumb/{run}/{seq}", s.testforgeDocThumb)
		mux.HandleFunc("GET /f/{id}/frames/{run}/{seq}", s.testforgeDocFrame)
		mux.HandleFunc("GET /app/marketplace/skilled", s.skilledFeedPage)
		mux.HandleFunc("GET /app/marketplace/skilled/settings", s.skilledSettingsPage)
		mux.HandleFunc("POST /app/marketplace/skilled/request", s.skilledRequestOnDemand)
		mux.HandleFunc("GET /app/marketplace/skilled/{id}", s.skilledDocPage)
		mux.HandleFunc("PATCH /app/marketplace/skilled/{id}", s.patchSkilledDoc)
		mux.HandleFunc("DELETE /app/marketplace/skilled/{id}", s.deleteSkilledDoc)
		mux.HandleFunc("POST /app/marketplace/skilled/{id}/generate", s.skilledGenerateNow)
		mux.HandleFunc("GET /k/{id}", s.skilledDocPage)
		mux.HandleFunc("PATCH /k/{id}", s.patchSkilledDoc)
	}
	if memoryGated {
		for _, spec := range []string{
			"GET /app/brain", "GET /app/brain/recall", "POST /app/brain/recall",
			"POST /app/brain/ask", "POST /app/brain/sync",
			"GET /api/memory/recall", "POST /api/memory/recall",
			"POST /api/memory/ask", "POST /api/memory/reindex",
		} {
			mux.HandleFunc(spec, func(w http.ResponseWriter, r *http.Request) {
				s.eeLicenseRequired(w, r, "Shared Team Brain")
			})
		}
		return
	}
	mux.HandleFunc("GET /app/brain", s.brainPage)
	mux.HandleFunc("GET /app/brain/recall", s.apiMemoryRecall)
	mux.HandleFunc("POST /app/brain/recall", s.apiMemoryRecall)
	mux.HandleFunc("POST /app/brain/ask", s.apiMemoryAsk)
	mux.HandleFunc("POST /app/brain/sync", s.apiMemoryReindex)
	mux.HandleFunc("GET /api/memory/recall", s.apiMemoryRecall)
	mux.HandleFunc("POST /api/memory/recall", s.apiMemoryRecall)
	mux.HandleFunc("POST /api/memory/ask", s.apiMemoryAsk)
	mux.HandleFunc("POST /api/memory/reindex", s.apiMemoryReindex)
}
