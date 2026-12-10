package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"html/template"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/23Step/23step/server/internal/billing"
	"github.com/23Step/23step/server/internal/lastlook"
	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/marketplace"
	"github.com/23Step/23step/server/internal/tenant"
)

type serverObjectReader struct {
	srv *Server
}

func (r serverObjectReader) ReadManifest(ctx context.Context, runID string) (contract.Manifest, bool) {
	if r.srv == nil || r.srv.store == nil {
		return contract.Manifest{}, false
	}
	man, err := r.srv.manifest(ctx, runID)
	if err != nil {
		return contract.Manifest{}, false
	}
	return man, true
}

func (r serverObjectReader) ReadThumbJPEG(ctx context.Context, runID, branch string, seq int) ([]byte, error) {
	if r.srv == nil || r.srv.store == nil {
		return nil, errNotFound
	}
	rc, err := r.srv.store.OpenThumb(ctx, runID, contract.NormalizeBranch(branch), seq)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(io.LimitReader(rc, 64<<10))
}

func (r serverObjectReader) ListAnnotations(ctx context.Context, runID string) (map[string][]byte, error) {
	if r.srv == nil || r.srv.store == nil {
		return nil, nil
	}
	bundle, err := r.srv.loadRunAnnotations(ctx, runID)
	if err != nil {
		return nil, err
	}
	return bundle.raw, nil
}

func (r serverObjectReader) PutOverflow(ctx context.Context, key string, data []byte) error {
	if r.srv == nil || r.srv.store == nil {
		return errNotFound
	}
	return r.srv.store.PutBytes(ctx, key, data)
}

func (r serverObjectReader) GetOverflow(ctx context.Context, key string) ([]byte, error) {
	if r.srv == nil || r.srv.store == nil {
		return nil, errNotFound
	}
	return r.srv.store.GetBytes(ctx, key)
}

func resolveSessionQuietWindow(explicit time.Duration, raw string) time.Duration {
	if explicit > 0 {
		return explicit
	}
	if s := strings.TrimSpace(raw); s != "" {
		if d, err := time.ParseDuration(s); err == nil && d > 0 {
			return d
		}
	}
	return marketplace.DefaultSessionQuietWindow
}

func (s *Server) initMarketplace(cfg Config) {
	objs := serverObjectReader{srv: s}
	quiet := resolveSessionQuietWindow(cfg.SessionCompleteQuiet, cfg.SessionCompleteQuietRaw)
	scanInt := 15 * time.Second
	if strings.TrimSpace(cfg.TemporalAddress) != "" && quiet >= time.Minute {
		// Temporal SessionLifecycleWorkflow already handles real-time quiet completion;
		// keep the fallback reconciliation sweep gentle on Postgres.
		scanInt = 60 * time.Second
	}
	if quiet < scanInt {
		scanInt = maxDuration(quiet, 200*time.Millisecond)
	}

	onOverage := func(ctx context.Context, sub tenant.PluginSubscription, sessionID string, revision int) error {
		spec, _ := s.plugins.Get(sub.PluginID)
		idem := fmt.Sprintf("plugin_%s_%s_%s_r%d", sub.PluginID, sub.OrgID, sessionID, revision)
		cusID := sub.StripeCustomer
		if cusID == "" {
			if org, err := s.accounts.Org(ctx, sub.OrgID); err == nil {
				cusID = org.StripeCustomer
			}
		}
		if err := billing.ReportPluginOverage(
			s.stripeHTTPClient(),
			s.stripeSecret,
			s.stripeAPI,
			cusID,
			sub.StripeMeterItem,
			spec.StripeMeterEvent,
			idem,
			time.Now().UTC(),
		); err != nil {
			log.Printf("plugin overage meter report (%s/%s): %v", sub.OrgID, sub.PluginID, err)
			return err
		}
		return nil
	}
	onNotify := func(orgID, kind, sessionID string) {
		s.notifyLive(orgID, kind, sessionID)
		if strings.HasPrefix(kind, "lastlook_") && !tenant.IsExternalSessionID(sessionID) {
			s.relayLastLookBadgeAsync(orgID, sessionID)
		}
		if strings.HasSuffix(kind, "_updated") && !tenant.IsExternalSessionID(sessionID) {
			pluginID := strings.TrimSuffix(kind, "_updated")
			s.enqueueMemoryPlugin(orgID, pluginID, sessionID)
		}
	}

	s.vertexDeepModel = strings.TrimSpace(cfg.VertexDeepModel)
	if s.vertexDeepModel == "" {
		s.vertexDeepModel = lastlook.DefaultDeepVertexModel
	}
	vCfg := lastlook.VertexConfig{
		ProjectID:     cfg.VertexProject,
		Location:      cfg.VertexLocation,
		Model:         cfg.VertexModel,
		DeepModel:     cfg.VertexDeepModel,
		ThinkingLevel: cfg.VertexThinkingLevel,
		Endpoint:      cfg.VertexEndpoint,
		APIKey:        cfg.VertexAPIKey,
	}
	lastlookCfg := vCfg
	if strings.TrimSpace(cfg.LLMProvider) != "" {
		lastlookCfg.Provider = strings.TrimSpace(cfg.LLMProvider)
	}
	if strings.TrimSpace(cfg.LLMAPIKey) != "" {
		lastlookCfg.APIKey = strings.TrimSpace(cfg.LLMAPIKey)
	}
	if strings.TrimSpace(cfg.LLMModel) != "" {
		lastlookCfg.Model = strings.TrimSpace(cfg.LLMModel)
	}
	if strings.TrimSpace(cfg.LLMDeepModel) != "" {
		lastlookCfg.DeepModel = strings.TrimSpace(cfg.LLMDeepModel)
	}
	if strings.TrimSpace(cfg.LLMBaseURL) != "" {
		lastlookCfg.BaseURL = strings.TrimSpace(cfg.LLMBaseURL)
	}
	s.lastlookGen = lastlook.NewGenerator(lastlookCfg)
	s.lastlookWorker = lastlook.NewWorker(s.accounts, objs, s.lastlookGen, lastlook.WorkerConfig{
		OnNotify:     onNotify,
		SelfHostBYOK: s.edition != "cloud",
	})
	s.initCommercialMarketplace(cfg, objs, vCfg, onNotify)

	tlsExplicit := strings.TrimSpace(cfg.TemporalTLS) != ""
	s.mpEngine = marketplace.NewEngine(s.accounts, objs, marketplace.EngineConfig{
		Temporal: marketplace.TemporalConfig{
			Address:               cfg.TemporalAddress,
			Namespace:             cfg.TemporalNamespace,
			TaskQueue:             cfg.TemporalTaskQueue,
			APIKey:                cfg.TemporalAPIKey,
			TLS:                   serveMCPEnabled(cfg.TemporalTLS),
			TLSExplicit:           tlsExplicit,
			DisableEmbeddedWorker: serveMCPEnabled(cfg.DisableEmbeddedTemporalWorker),
		},
		QuietWindow:  quiet,
		ScanInterval: scanInt,
		OnOverage:    onOverage,
		ServiceName:  strings.TrimSpace(os.Getenv("K_SERVICE")),
		RevisionName: strings.TrimSpace(os.Getenv("K_REVISION")),
		InstanceID:   s.instanceID,
	})
	s.mpEngine.RegisterPlugin(bundlePluginHandler{srv: s})
	s.mpEngine.RegisterPlugin(s.lastlookWorker)
	s.registerCommercialMarketplaceWorkers()
	s.mpEngine.Start()
}

func maxDuration(a, b time.Duration) time.Duration {
	if a > b {
		return a
	}
	return b
}

// RunTemporalWorker runs a consolidated Temporal worker polling all Session Marketplace plugins.
func (s *Server) RunTemporalWorker(ctx context.Context) error {
	if s.mpEngine == nil {
		return errors.New("marketplace temporal engine is not initialized")
	}
	return s.mpEngine.RunWorker(ctx)
}

func (s *Server) backfillPluginAsync(orgID, pluginID string) {
	if s.mpEngine == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		_, _ = s.mpEngine.BackfillSubscribedOrg(ctx, orgID, pluginID)
	}()
}

// handlePluginBillingWebhook intercepts Stripe webhook events belonging to Session Marketplace
// add-on subscriptions so base-plan state (orgs.plan / orgs.stripe_sub) is never overwritten.
func (s *Server) handlePluginBillingWebhook(ctx context.Context, body []byte) (bool, error) {
	subID := billing.ExtractEventSubscriptionID(body)
	var knownOrgID, knownPluginID string
	if subID != "" {
		if existing, err := s.accounts.PluginSubByStripeSub(ctx, subID); err == nil {
			knownOrgID = existing.OrgID
			knownPluginID = existing.PluginID
		}
	}
	change, isPlugin, err := billing.ApplyPluginEvent(body, s.plugins, knownOrgID, knownPluginID)
	if err != nil {
		return false, err
	}
	if !isPlugin {
		return false, nil
	}
	if change.OrgID == "" && change.Customer != "" {
		if org, oerr := s.accounts.OrgByStripeCustomer(ctx, change.Customer); oerr == nil {
			change.OrgID = org.ID
		}
	}
	if change.OrgID == "" {
		return true, nil
	}

	spec, _ := s.plugins.Resolve(change.PluginID)
	included := change.IncludedMonthlyDocs
	if included <= 0 {
		included = spec.IncludedMonthlyDocs
	}
	if included <= 0 {
		included = billing.StarterMonthlyDocs
	}

	cur, curErr := s.accounts.GetPluginSubscription(ctx, change.OrgID, change.PluginID)
	status := change.Status
	if status == "" {
		status = cur.Status
		if status == "" {
			status = "active"
		}
	}
	cancelEnd := cur.CancelAtPeriodEnd
	if change.CancelKnown {
		cancelEnd = change.CancelAtPeriodEnd
	}
	periodEnd := change.CurrentPeriodEnd
	if periodEnd == "" && status != "canceled" {
		periodEnd = cur.CurrentPeriodEnd
	}
	triggerMode := cur.TriggerMode
	if triggerMode == "" || cur.IsFreeTier() {
		triggerMode = tenant.TriggerModeSmartAuto
	}

	updated, uerr := s.applyPluginSubscriptionUpsert(ctx, spec, tenant.PluginSubscription{
		OrgID:               change.OrgID,
		PluginID:            change.PluginID,
		Status:              status,
		CancelAtPeriodEnd:   cancelEnd,
		CurrentPeriodEnd:    periodEnd,
		TriggerMode:         triggerMode,
		IncludedMonthlyDocs: included,
		StripeCustomer:      change.Customer,
		StripeSub:           change.Sub,
		SubscribedByEmail:   cur.SubscribedByEmail,
	})
	if uerr != nil {
		return true, uerr
	}

	// Link Stripe customer ID onto org if the org had none (e.g. Free-tier customer buying LastLook),
	// while keeping org.Plan, org.PlanStatus, and org.StripeSub untouched.
	if change.Customer != "" {
		if org, oerr := s.accounts.Org(ctx, change.OrgID); oerr == nil && org.StripeCustomer == "" {
			_ = s.accounts.SetPlan(ctx, org.ID, org.Plan, org.PlanStatus, change.Customer, org.StripeSub)
		}
	}

	if s.mpEngine != nil {
		_ = s.mpEngine.SyncOrgEntitlement(ctx, change.OrgID)
	}
	wasActive := curErr == nil && cur.Active(time.Now().UTC())
	if !wasActive && updated.Active(time.Now().UTC()) {
		s.backfillBundleOrPluginAsync(change.OrgID, spec)
	}
	s.notifyLive(change.OrgID, "plugin_updated", change.PluginID)
	return true, nil
}

func (s *Server) requireMarketplacePrincipal(w http.ResponseWriter, r *http.Request, returnPath string) (tenant.Principal, bool) {
	if s.checkDisabledSession(w, r) {
		return tenant.Principal{}, false
	}
	p, ok := s.optionalPrincipal(r)
	if !ok || (!p.Session && !p.Has(tenant.ScopeRead)) {
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			if s.beginBrowserLogin(w, r, accountReturnPath(r, returnPath)) {
				return tenant.Principal{}, false
			}
		}
		if wantsJSON(r) {
			writeErr(w, http.StatusUnauthorized, "sign in required")
			return tenant.Principal{}, false
		}
		s.writeGate(w, r, http.StatusUnauthorized, "Sign in to open Session Marketplace")
		return tenant.Principal{}, false
	}
	return p, true
}

// pluginsEntry implements GET /app/plugins:
//   - Redirects orgs with enabled plugins directly into their active plugin workspace (/app/marketplace/<plugin>).
//   - Renders a clean Plugins empty-state page when 0 plugins are currently active.
func (s *Server) pluginsEntry(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireMarketplacePrincipal(w, r, "/app/plugins")
	if !ok {
		return
	}
	now := time.Now().UTC()
	subs, _ := s.accounts.ListOrgPluginSubscriptions(r.Context(), p.OrgID)
	subs, subMap := s.syncSuiteChildrenForOrg(r.Context(), p.OrgID, subs, now)
	isEntAdmin := s.accounts.IsEnterpriseAdmin(r.Context(), p)
	codeStampAllowed := s.codeStampAllowedForOrg(r.Context(), p.OrgID)
	visibleSubs := make([]tenant.PluginSubscription, 0, len(subs))
	for _, sub := range subs {
		if spec, ok := s.plugins.Resolve(sub.PluginID); ok {
			if spec.EnterpriseAdminOnly && !isEntAdmin {
				continue
			}
			if spec.PaidPlanOnly && !codeStampAllowed {
				continue
			}
		}
		visibleSubs = append(visibleSubs, sub)
	}
	primaryOrder := []string{
		tenant.PluginPRSync,
		tenant.PluginLastLook,
		tenant.PluginAegis,
		tenant.PluginShipLog,
		tenant.PluginDebtRadar,
		tenant.PluginSchemaWatch,
		tenant.PluginStride,
		tenant.PluginTestForge,
		tenant.PluginPolygraph,
		tenant.PluginAttest,
		tenant.PluginGuideCraft,
		tenant.PluginLore,
		tenant.PluginTechRadar,
		tenant.PluginSkilled,
	}
	for _, pid := range primaryOrder {
		if spec, ok := s.plugins.Resolve(pid); ok {
			if spec.EnterpriseAdminOnly && !isEntAdmin {
				continue
			}
			if spec.PaidPlanOnly && !codeStampAllowed {
				continue
			}
		}
		if sub, ok := subMap[pid]; ok && sub.Active(now) {
			slug := billing.PluginSlug(sub.PluginID)
			if wantsJSON(r) {
				writeJSON(w, http.StatusOK, map[string]any{
					"active_plugin": sub.PluginID,
					"redirect":      "/app/marketplace/" + slug,
					"subscriptions": visibleSubs,
				})
				return
			}
			http.Redirect(w, r, "/app/marketplace/"+slug, http.StatusFound)
			return
		}
	}
	hasBundle := false
	for _, sub := range visibleSubs {
		if !sub.Active(now) {
			continue
		}
		if sub.PluginID == billing.PluginBundle {
			hasBundle = true
			continue
		}
		slug := billing.PluginSlug(sub.PluginID)
		if wantsJSON(r) {
			writeJSON(w, http.StatusOK, map[string]any{
				"active_plugin": sub.PluginID,
				"redirect":      "/app/marketplace/" + slug,
				"subscriptions": visibleSubs,
			})
			return
		}
		http.Redirect(w, r, "/app/marketplace/"+slug, http.StatusFound)
		return
	}
	if hasBundle {
		if wantsJSON(r) {
			writeJSON(w, http.StatusOK, map[string]any{
				"active_plugin": tenant.PluginLastLook,
				"redirect":      "/app/marketplace/lastlook",
				"subscriptions": visibleSubs,
			})
			return
		}
		http.Redirect(w, r, "/app/marketplace/lastlook", http.StatusFound)
		return
	}
	if wantsJSON(r) {
		writeJSON(w, http.StatusOK, map[string]any{
			"active_plugin": "",
			"subscriptions": visibleSubs,
			"marketplace":   "/app/marketplace",
		})
		return
	}
	s.renderPluginsEmpty(w, r, p)
}

func (s *Server) renderPluginsEmpty(w http.ResponseWriter, r *http.Request, p tenant.Principal) {
	now := time.Now().UTC()
	var (
		org        tenant.Org
		recentDocs []tenant.LastLookDocument
	)
	runConcurrent(
		func() { org, _ = s.accounts.Org(r.Context(), p.OrgID) },
		func() {
			recentDocs, _ = s.accounts.ListLastLookDocuments(r.Context(), p, tenant.LastLookFilter{Limit: 3})
		},
	)
	isEnterprise := org.EffectivePlanID() == "enterprise"
	orgPaid := org.Paid()
	starterIDs := []string{billing.PluginPRSync, billing.PluginLastLook, billing.PluginAegis, billing.PluginShipLog}
	var starters []catalogPluginCard
	for _, pid := range starterIDs {
		if spec, ok := s.plugins.Resolve(pid); ok && spec.Available {
			starters = append(starters, s.buildCatalogCardForSpec(spec, nil, orgPaid, isEnterprise, now))
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", accountPageCSP())
	compressHTML(w)
	if err := pluginsEmptyTmpl.Execute(w, map[string]any{
		"Org":        org,
		"Starters":   starters,
		"AutoDocs":   recentDocs,
		"CanBilling": p.Session,
		"Notice":     marketplaceNoticeText(r.URL.Query().Get("sub")),
		"Header":     s.pageHeader(r, "plugins"),
	}); err != nil {
		log.Printf("plugins empty page: %v", err)
	}
}

// marketplaceEntry implements GET /app/marketplace:
// Always renders the Marketplace storefront & AI credits hub (separate from the Plugins tab).
func (s *Server) marketplaceEntry(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireMarketplacePrincipal(w, r, "/app/marketplace")
	if !ok {
		return
	}
	s.renderMarketplaceCatalog(w, r, p)
}

func (s *Server) marketplaceCatalogPage(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireMarketplacePrincipal(w, r, "/app/marketplace/catalog")
	if !ok {
		return
	}
	s.renderMarketplaceCatalog(w, r, p)
}

type marketplaceSubbarTab struct {
	PluginID      string
	Name          string
	Icon          string
	IconSVG       template.HTML
	Tone          string
	IsChild       bool
	DividerBefore bool
	Href          string
	Active        bool
	Badge         string
	Cancels       bool
	Tooltip       string
}

type bundlePluginHandler struct {
	srv *Server
}

func (b bundlePluginHandler) PluginID() string { return billing.PluginBundle }

func (b bundlePluginHandler) HandleSession(ctx context.Context, env marketplace.SessionEnvelope) (marketplace.PluginTaskResult, error) {
	var firstErr error
	if b.srv != nil {
		if b.srv.lastlookWorker != nil {
			if _, err := b.srv.lastlookWorker.HandleSession(ctx, env); err != nil {
				log.Printf("bundle lastlook worker (%s/%s): %v", env.OrgID, env.SessionID, err)
				if firstErr == nil {
					firstErr = err
				}
			}
		}
		if err := b.srv.handleCommercialBundlePlugin(ctx, env); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return marketplace.PluginTaskResult{
		PluginID:        billing.PluginBundle,
		OrgID:           env.OrgID,
		SessionID:       env.SessionID,
		SessionRevision: env.SessionRevision,
		Processed:       firstErr == nil,
	}, firstErr
}

func isPrimarySuitePlugin(id string) bool {
	switch strings.ToLower(strings.TrimSpace(id)) {
	case billing.PluginLastLook, billing.PluginAegis, billing.PluginShipLog:
		return true
	default:
		return false
	}
}

func (s *Server) applyPluginSubscriptionUpsert(ctx context.Context, spec billing.PluginSpec, in tenant.PluginSubscription) (tenant.PluginSubscription, error) {
	out, err := s.accounts.UpsertPluginSubscription(ctx, in)
	if err != nil {
		return out, err
	}
	// Fan out included child plugins only for All-Access Bundle or paid Stripe suite subscriptions.
	// Individual 1st-party included plugins enable cleanly on their own without adding unexpected tabs.
	if !spec.IsBundle && strings.TrimSpace(in.StripeSub) == "" {
		return out, nil
	}
	org, _ := s.accounts.Org(ctx, in.OrgID)
	isEnterprise := org.EffectivePlanID() == "enterprise"
	children := s.plugins.IncludedPlugins(spec)
	for _, childID := range children {
		if childID == in.PluginID {
			continue
		}
		if cSpec, ok := s.plugins.Resolve(childID); ok && (cSpec.EnterpriseAdminOnly || (cSpec.EnterpriseOnly && !isEnterprise)) {
			continue
		}
		childIn := in
		childIn.PluginID = childID
		if !isPrimarySuitePlugin(childID) {
			// Included deep-dive plugins default to on-demand so enabling all plugins unlocks
			// every workspace without multiplying automatic per-session AI runs.
			childIn.TriggerMode = tenant.TriggerModeOnDemand
		}
		if ex, gerr := s.accounts.GetPluginSubscription(ctx, in.OrgID, childID); gerr == nil && !ex.IsFreeTier() && ex.TriggerMode != "" {
			childIn.TriggerMode = ex.TriggerMode
		}
		_, _ = s.accounts.UpsertPluginSubscription(ctx, childIn)
	}
	return out, nil
}

// syncSuiteChildrenForOrg ensures orgs that hold a paid Stripe suite/bundle subscription
// have included child plugin entitlements unlocked without resurrecting explicitly disabled plugins.
func (s *Server) syncSuiteChildrenForOrg(ctx context.Context, orgID string, subs []tenant.PluginSubscription, now time.Time) ([]tenant.PluginSubscription, map[string]tenant.PluginSubscription) {
	subMap := make(map[string]tenant.PluginSubscription, len(subs))
	for _, sub := range subs {
		subMap[sub.PluginID] = sub
	}
	if orgID == "" {
		return subs, subMap
	}
	org, _ := s.accounts.Org(ctx, orgID)
	isEnterprise := org.EffectivePlanID() == "enterprise"
	synced := false
	for _, parentID := range []string{billing.PluginBundle, billing.PluginLastLook, billing.PluginAegis, billing.PluginShipLog} {
		parentSub, has := subMap[parentID]
		if !has || !parentSub.Active(now) {
			continue
		}
		// Only auto-sync missing children for All-Access Bundle or paid Stripe suite subscriptions
		// (never auto-expand individual 1st-party included plugins or resurrect explicitly disabled plugins).
		if parentID != billing.PluginBundle && strings.TrimSpace(parentSub.StripeSub) == "" {
			continue
		}
		parentSpec, ok := s.plugins.Get(parentID)
		if !ok {
			continue
		}
		for _, childID := range s.plugins.IncludedPlugins(parentSpec) {
			if cSpec, cok := s.plugins.Resolve(childID); cok && (cSpec.EnterpriseAdminOnly || (cSpec.EnterpriseOnly && !isEnterprise)) {
				continue
			}
			curChild, exists := subMap[childID]
			if exists && (curChild.Status == "canceled" || (curChild.Active(now) && curChild.IncludedMonthlyDocs >= parentSub.IncludedMonthlyDocs)) {
				continue
			}
			trig := tenant.TriggerModeOnDemand
			if isPrimarySuitePlugin(childID) && !parentSub.IsFreeTier() {
				trig = parentSub.TriggerMode
				if trig == "" {
					trig = tenant.TriggerModeSmartAuto
				}
			}
			if exists && curChild.TriggerMode != "" && !curChild.IsFreeTier() {
				trig = curChild.TriggerMode
			}
			childCancel := !parentSpec.IsFirstParty() && parentSub.CancelAtPeriodEnd
			childPeriodEnd := parentSub.CurrentPeriodEnd
			childStripeCus := parentSub.StripeCustomer
			childStripeSub := parentSub.StripeSub
			if parentSpec.IsFirstParty() {
				childPeriodEnd = ""
				childStripeCus = ""
				childStripeSub = ""
			}
			childSub, uerr := s.accounts.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
				OrgID:               orgID,
				PluginID:            childID,
				Status:              parentSub.Status,
				Enabled:             parentSub.Enabled,
				EnabledSet:          true,
				CancelAtPeriodEnd:   childCancel,
				CurrentPeriodEnd:    childPeriodEnd,
				TriggerMode:         trig,
				IncludedMonthlyDocs: parentSub.IncludedMonthlyDocs,
				StripeCustomer:      childStripeCus,
				StripeSub:           childStripeSub,
				SubscribedByEmail:   parentSub.SubscribedByEmail,
				ClearBilling:        parentSpec.IsFirstParty(),
			})
			if uerr == nil {
				subMap[childID] = childSub
				synced = true
			}
		}
	}
	if synced {
		if refreshed, rerr := s.accounts.ListOrgPluginSubscriptions(ctx, orgID); rerr == nil {
			subs = refreshed
			subMap = make(map[string]tenant.PluginSubscription, len(subs))
			for _, sub := range subs {
				subMap[sub.PluginID] = sub
			}
		}
	}
	return subs, subMap
}

func (s *Server) backfillBundleOrPluginAsync(orgID string, spec billing.PluginSpec) {
	if spec.OnDemandOnly || tenant.IsOnDemandOnlyPlugin(spec.ID) {
		return
	}
	if spec.IsBundle {
		for _, pid := range spec.BundledPlugins {
			if tenant.IsOnDemandOnlyPlugin(pid) {
				continue
			}
			s.backfillPluginAsync(orgID, pid)
		}
		return
	}
	if spec.ID != "" && spec.TemporalWorkflow != "" {
		s.backfillPluginAsync(orgID, spec.ID)
	}
}

type marketplaceSubbarData struct {
	Tabs               []marketplaceSubbarTab
	CatalogActive      bool
	SettingsActive     bool
	SettingsHref       string
	CRBadgesActive     bool
	CodeStampAllowed   bool
	CRBadgesIconSVG    template.HTML
	UnitSingular       string
	UnitPlural         string
	OverageRateLabel   string
	TierBadge          string
	CreditCostLabel    string
	SupportsDeep       bool
	OnDemandOnly       bool
	AnalysisDepth      string
	StandardCredits    int
	DeepCredits        int
	EffectiveCredits   int
	IsIncludedPlugin   bool
	HasStripeSub       bool
	NextTierLabel      string
	UpgradeHref        string
	CurrentPlugin      *tenant.PluginSubscription
	CurrentSpec        billing.PluginSpec
	CurrentIconSVG     template.HTML
	CurrentTone        string
	HasCurrentPlugin   bool
	UsedDocs           int
	IncludedDocs       int
	ExtraCredits       int
	TotalRemaining     int
	QuotaPct           int
	QuotaExhausted     bool
	OverageCount       int
	PeriodEndFormatted string
	CanManageBilling   bool
	CanManageOrg       bool
	CanManagePlugin    bool
}

func effectiveLastLookSessionID(sessionID, runID string) string {
	sid := strings.TrimSpace(sessionID)
	if idx := strings.Index(sid, "-bg-task-"); idx > 0 {
		sid = sid[:idx]
	}
	if sid != "" {
		return sid
	}
	rid := strings.TrimSpace(runID)
	if rid == "" {
		return ""
	}
	return "run:" + rid
}

func triggerModeLabel(mode string) string {
	switch mode {
	case tenant.TriggerModePushOrPR:
		return "Push or PR only"
	case tenant.TriggerModeOnDemand:
		return "On-demand only"
	case tenant.TriggerModeAllSessions:
		return "All sessions"
	default:
		return "Smart Auto"
	}
}

func formatShortDate(rfc string) string {
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, strings.TrimSpace(rfc)); err == nil {
			return t.UTC().Format("2 Jan 2006")
		}
	}
	return rfc
}

func formatTierBadge(sub tenant.PluginSubscription, unit string) string {
	if unit == "" {
		unit = "analysis"
	}
	if sub.IsFreeTier() {
		return fmt.Sprintf("Free · %d/mo", sub.IncludedMonthlyDocs)
	}
	switch sub.Tier() {
	case billing.PluginTierScale:
		return fmt.Sprintf("Scale · %d/mo", sub.IncludedMonthlyDocs)
	case billing.PluginTierGrowth:
		return fmt.Sprintf("Growth · %d/mo", sub.IncludedMonthlyDocs)
	default:
		return fmt.Sprintf("Starter · %d/mo", sub.IncludedMonthlyDocs)
	}
}

func runConcurrent(fns ...func()) {
	var wg sync.WaitGroup
	for _, fn := range fns {
		if fn == nil {
			continue
		}
		f := fn
		wg.Add(1)
		go func() {
			defer wg.Done()
			f()
		}()
	}
	wg.Wait()
}

type pluginFeedExtras struct {
	sessionGroups []tenant.SessionGroup
	authors       []string
	org           tenant.Org
}

func (s *Server) fetchPluginFeedConcurrent(
	ctx context.Context,
	p tenant.Principal,
	pluginID string,
	wantCandidates bool,
	wantHTMLMeta bool,
	primaryFn func() error,
) (pluginFeedExtras, error) {
	var extras pluginFeedExtras
	var primaryErr error
	var fns []func()
	fns = append(fns, func() {
		primaryErr = primaryFn()
	})
	if wantCandidates {
		fns = append(fns, func() {
			if recentRuns, rerr := s.accounts.ListRecentCompletedSessionCandidates(ctx, p, 80); rerr == nil && len(recentRuns) > 0 {
				extras.sessionGroups = tenant.GroupRunsIntoSessions(recentRuns)
			}
		})
	}
	if wantHTMLMeta {
		if pluginID != "" {
			fns = append(fns, func() {
				extras.authors, _ = s.accounts.ListPluginDocumentAuthors(ctx, p, pluginID)
			})
		}
		fns = append(fns, func() {
			extras.org, _ = s.accounts.Org(ctx, p.OrgID)
		})
	}
	runConcurrent(fns...)
	return extras, primaryErr
}

func buildUnreviewedCandidates(groups []tenant.SessionGroup, existing map[string]bool) []unreviewedSessionCandidate {
	var candidates []unreviewedSessionCandidate
	for _, sg := range groups {
		if sg.Running || existing[sg.SessionID] {
			continue
		}
		candidates = append(candidates, unreviewedSessionCandidate{
			SessionID: sg.SessionID,
			Title:     sg.Title,
			RepoLabel: formatRepoBranch(sg.GitRepo, sg.GitBranch),
			RunCount:  sg.RunCount,
			UpdatedAt: formatShortDate(sg.UpdatedAt),
		})
		if len(candidates) >= 5 {
			break
		}
	}
	return candidates
}

func (s *Server) buildMarketplaceSubbar(ctx context.Context, p tenant.Principal, currentTab string) (marketplaceSubbarData, map[string]tenant.PluginSubscription) {
	now := time.Now().UTC()
	var rawSubs []tenant.PluginSubscription
	var canOrg bool
	var isEntAdmin bool
	if p.Session {
		runConcurrent(
			func() { rawSubs, _ = s.accounts.ListOrgPluginSubscriptions(ctx, p.OrgID) },
			func() { canOrg = s.accounts.CanManageOrg(ctx, p.OrgID, p.Email) },
			func() { isEntAdmin = s.accounts.IsEnterpriseAdmin(ctx, p) },
		)
	} else {
		runConcurrent(
			func() { rawSubs, _ = s.accounts.ListOrgPluginSubscriptions(ctx, p.OrgID) },
			func() { isEntAdmin = s.accounts.IsEnterpriseAdmin(ctx, p) },
		)
	}
	_, subMap := s.syncSuiteChildrenForOrg(ctx, p.OrgID, rawSubs, now)

	// Deterministic tab order: PR Sync first on the left, then primary suites and included tools in suite order.
	tabOrder := []string{
		billing.PluginPRSync,
		billing.PluginLastLook,
		billing.PluginAegis,
		billing.PluginShipLog,
		billing.PluginDebtRadar,
		billing.PluginSchemaWatch,
		billing.PluginStride,
		billing.PluginTestForge,
		billing.PluginPolygraph,
		billing.PluginAttest,
		billing.PluginGuideCraft,
		billing.PluginLore,
		billing.PluginTechRadar,
		billing.PluginSkilled,
	}
	seenTab := map[string]bool{}
	orderedIDs := make([]string, 0, len(subMap))
	for _, pid := range tabOrder {
		if _, ok := subMap[pid]; ok {
			orderedIDs = append(orderedIDs, pid)
			seenTab[pid] = true
		}
	}
	for pid := range subMap {
		if !seenTab[pid] {
			orderedIDs = append(orderedIDs, pid)
		}
	}

	var tabs []marketplaceSubbarTab
	var curSub *tenant.PluginSubscription
	var curSpec billing.PluginSpec
	codeStampAllowed := s.codeStampAllowedForOrg(ctx, p.OrgID)
	sawPrimarySuite := false
	addedDivider := false

	for _, pid := range orderedIDs {
		sub := subMap[pid]
		if !sub.Active(now) {
			continue
		}
		spec, ok := s.plugins.Resolve(sub.PluginID)
		if ok && spec.IsBundle {
			continue
		}
		if ok && spec.EnterpriseAdminOnly && !isEntAdmin {
			continue
		}
		if ok && spec.PaidPlanOnly && !codeStampAllowed {
			continue
		}
		name := sub.PluginID
		icon := "✦"
		tone := "review"
		isChild := false
		if ok {
			name = spec.Name
			if spec.Icon != "" {
				icon = spec.Icon
			}
			if spec.Tone != "" {
				tone = spec.Tone
			}
			isChild = spec.ParentSuiteID != ""
		}
		divBefore := false
		if !isChild {
			sawPrimarySuite = true
		} else if sawPrimarySuite && !addedDivider {
			divBefore = true
			addedDivider = true
		}
		badge := ""
		if ok && spec.Free {
			badge = "Free"
		}
		if !sub.Enabled {
			badge = "Off"
		}
		isThirdPartyStripeSub := (!ok || !spec.IsFirstParty()) && strings.TrimSpace(sub.StripeSub) != ""
		if isThirdPartyStripeSub && sub.CancelAtPeriodEnd {
			if sub.CurrentPeriodEnd != "" {
				badge = "Ends " + formatShortDate(sub.CurrentPeriodEnd)
			} else {
				badge = "Canceling"
			}
		}
		isPluginTab := currentTab == sub.PluginID || currentTab == sub.PluginID+"_settings"
		tip := name + " — Open plugin workspace"
		if ok && strings.TrimSpace(spec.Tagline) != "" {
			tip = name + " — " + strings.TrimSpace(spec.Tagline)
		}
		tabs = append(tabs, marketplaceSubbarTab{
			PluginID:      sub.PluginID,
			Name:          name,
			Icon:          icon,
			IconSVG:       pluginIconSVG(sub.PluginID),
			Tone:          tone,
			IsChild:       isChild,
			DividerBefore: divBefore,
			Href:          "/app/marketplace/" + billing.PluginSlug(sub.PluginID),
			Active:        currentTab == sub.PluginID,
			Badge:         badge,
			Cancels:       (isThirdPartyStripeSub && sub.CancelAtPeriodEnd) || !sub.Enabled,
			Tooltip:       tip,
		})
		if isPluginTab {
			cp := sub
			curSub = &cp
			curSpec = spec
		}
	}

	canPlugin := canOrg || (p.Session && s.accounts.CanManageAnyTeam(ctx, p.OrgID, p.Email))
	curTone := "review"
	var curIconSVG template.HTML
	if curSub != nil {
		curIconSVG = pluginIconSVG(curSub.PluginID)
		if curSpec.Tone != "" {
			curTone = curSpec.Tone
		}
	}
	crSub, hasCR := subMap[billing.PluginPRSync]
	crActive := codeStampAllowed && hasCR && crSub.Active(now)
	out := marketplaceSubbarData{
		Tabs:             tabs,
		CatalogActive:    currentTab == "catalog",
		SettingsActive:   strings.HasSuffix(currentTab, "_settings"),
		CRBadgesActive:   crActive,
		CodeStampAllowed: codeStampAllowed,
		CRBadgesIconSVG:  pluginIconSVG(billing.PluginPRSync),
		CurrentPlugin:    curSub,
		CurrentSpec:      curSpec,
		CurrentIconSVG:   curIconSVG,
		CurrentTone:      curTone,
		HasCurrentPlugin: curSub != nil,
		CanManageBilling: p.Session && canOrg,
		CanManageOrg:     canOrg,
		CanManagePlugin:  canPlugin,
	}
	if curSub != nil {
		unit := nonEmptyStr(curSpec.UnitLabel, "lastlook")
		out.UnitSingular = unit
		out.UnitPlural = pluralUnit(unit)
		out.HasStripeSub = !curSpec.IsFirstParty() && strings.TrimSpace(curSub.StripeSub) != ""
		out.IsIncludedPlugin = curSpec.IsFirstParty()
		out.OnDemandOnly = curSpec.OnDemandOnly || tenant.IsOnDemandOnlyPlugin(curSub.PluginID)
		out.OverageRateLabel = "shared monthly AI credits"
		if curSpec.Free {
			out.TierBadge = "Free · 0 credits"
			out.CreditCostLabel = "Free · 0 credits"
			out.OverageRateLabel = "free on every plan"
		} else if curSpec.PaidPlanOnly {
			out.TierBadge = "Included · 0 credits"
			out.CreditCostLabel = "Included · 0 credits"
			out.OverageRateLabel = "included on paid plans"
		} else if out.IsIncludedPlugin {
			depth := curSub.EffectiveAnalysisDepth()
			stdCost := tenant.PluginCreditCost(curSub.PluginID)
			if stdCost <= 0 {
				stdCost = 1
			}
			cost := tenant.PluginCreditCostForDepth(curSub.PluginID, depth)
			out.SupportsDeep = tenant.SupportsDeepAnalysis(curSub.PluginID)
			out.AnalysisDepth = depth
			out.StandardCredits = stdCost
			out.DeepCredits = tenant.PluginCreditCostForDepth(curSub.PluginID, tenant.AnalysisDepthDeep)
			out.EffectiveCredits = cost
			if depth == tenant.AnalysisDepthDeep {
				out.CreditCostLabel = fmt.Sprintf("Deep · %d credits / %s", cost, unit)
			} else if cost == 1 {
				out.CreditCostLabel = "1 credit / " + unit
			} else {
				out.CreditCostLabel = fmt.Sprintf("%d credits / %s", cost, unit)
			}
			out.TierBadge = out.CreditCostLabel
			out.OverageRateLabel = "shared monthly AI credits"
		} else {
			out.TierBadge = formatTierBadge(*curSub, unit)
			if next, hasNext := curSpec.NextTier(curSub.Tier()); hasNext {
				out.NextTierLabel = fmt.Sprintf("Upgrade to %s (%d/mo · $%d)", next.Name, next.IncludedMonthlyDocs, next.MonthlyUSD)
				out.UpgradeHref = "/app/marketplace#plugin-" + billing.PluginSlug(curSub.PluginID)
			}
		}
		out.SettingsHref = "/app/marketplace/" + billing.PluginSlug(curSub.PluginID) + "/settings"
		if org, oerr := s.accounts.Org(ctx, p.OrgID); oerr == nil {
			out.UsedDocs = org.EffectiveAICreditsUsed(now)
			out.IncludedDocs = org.PlanAICreditLimit()
			out.ExtraCredits = org.ExtraAICredits()
			out.TotalRemaining = org.TotalAICreditsRemaining(now)
			if !curSpec.Free && !curSpec.PaidPlanOnly {
				if out.IncludedDocs > 0 {
					out.QuotaPct = (out.UsedDocs * 100) / out.IncludedDocs
					if out.QuotaPct > 100 {
						out.QuotaPct = 100
					}
				}
				needCost := out.EffectiveCredits
				if needCost <= 0 {
					needCost = tenant.PluginCreditCost(curSub.PluginID)
				}
				out.QuotaExhausted = org.AICreditsExhausted(now, needCost)
			}
		}
		if out.HasStripeSub {
			out.PeriodEndFormatted = formatShortDate(curSub.CurrentPeriodEnd)
		}
	}
	return out, subMap
}

type catalogToolPill struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Icon    string `json:"icon"`
	Tone    string `json:"tone"`
	Active  bool   `json:"active"`
	Href    string `json:"href"`
	Tooltip string `json:"tooltip"`
}

type catalogPluginCard struct {
	Spec              billing.PluginSpec `json:"spec"`
	Slug              string             `json:"slug,omitempty"`
	BillingSpec       billing.PluginSpec `json:"-"`
	BillingPluginID   string             `json:"billing_plugin_id,omitempty"`
	ParentSuiteName   string             `json:"parent_suite_name,omitempty"`
	Subscribed        bool               `json:"subscribed"`
	IsFreeTier        bool               `json:"is_free_tier,omitempty"`
	TierID            string             `json:"tier_id,omitempty"`
	TierBadge         string             `json:"tier_badge,omitempty"`
	IncludedDocs        int                `json:"included_docs"`
	IsIncluded          bool               `json:"is_included,omitempty"`
	RequiresPaidUpgrade bool               `json:"requires_paid_upgrade,omitempty"`
	HasStripeSub        bool               `json:"has_stripe_sub,omitempty"`
	CreditCostLabel   string             `json:"credit_cost_label,omitempty"`
	CreditBadge       string             `json:"credit_badge,omitempty"`
	FreeEligible      bool               `json:"free_eligible,omitempty"`
	HasNextTier       bool               `json:"has_next_tier,omitempty"`
	NextTier          billing.PluginTier `json:"next_tier,omitempty"`
	CancelAtPeriodEnd bool               `json:"cancel_at_period_end,omitempty"`
	PeriodEndLabel    string             `json:"period_end_label,omitempty"`
	UsedDocs          int                `json:"used_docs"`
	OverageLabel      string             `json:"overage_label,omitempty"`
	OpenHref          string             `json:"open_href"`
	IncludedTools     []catalogToolPill  `json:"included_tools,omitempty"`
	CardHighlights    []string           `json:"-"`
	StarterUSD        int                `json:"starter_usd,omitempty"`
	GrowthUSD         int                `json:"growth_usd,omitempty"`
	ScaleUSD          int                `json:"scale_usd,omitempty"`
	SearchText        string             `json:"-"`
	CategoryKey       string             `json:"-"`
}

func (s *Server) buildCatalogCardForSpec(spec billing.PluginSpec, subMap map[string]tenant.PluginSubscription, orgPaid, isEnterprise bool, now time.Time) catalogPluginCard {
	billSpec := spec
	parentSuiteName := ""
	sub, has := subMap[spec.ID]
	paidAllowed := orgPaid || !s.codeStampRequiresPaidPlan()
	requiresPaidUpgrade := spec.PaidPlanOnly && !paidAllowed
	active := has && sub.Active(now) && !requiresPaidUpgrade

	isFirstParty := spec.IsFirstParty()
	isIncluded := spec.IncludedInPlan || (spec.PaidPlanOnly && paidAllowed) || (spec.EnterpriseOnly && isEnterprise)
	if spec.ParentSuiteID != "" {
		if ps, ok := s.plugins.Get(spec.ParentSuiteID); ok {
			parentSuiteName = ps.Name
			if !isFirstParty {
				psSub, hasPS := subMap[ps.ID]
				psStripeActive := hasPS && psSub.Active(now) && strings.TrimSpace(psSub.StripeSub) != ""
				if !isIncluded || psStripeActive {
					billSpec = ps
					if !active && psStripeActive && spec.Available && (!spec.EnterpriseOnly || isEnterprise) {
						sub = psSub
						active = true
					}
				}
			}
		}
	}
	billSub, hasBill := subMap[billSpec.ID]
	billActive := hasBill && billSub.Active(now)
	hasStripeSub := active && !isFirstParty && strings.TrimSpace(sub.StripeSub) != ""

	inc := billSpec.IncludedMonthlyDocs
	tierID := ""
	tierBadge := ""
	var nextTier billing.PluginTier
	hasNext := false
	if active {
		inc = sub.IncludedMonthlyDocs
		tierID = sub.Tier()
		if billSpec.Free {
			tierBadge = "Free"
			hasNext = false
		} else if billSpec.PaidPlanOnly {
			tierBadge = "Included · 0 cr"
			hasNext = false
		} else if isFirstParty {
			if spec.EnterpriseAdminOnly {
				tierBadge = "Enterprise Admin Only · shared AI credits"
			} else if spec.EnterpriseOnly {
				tierBadge = "Enterprise Governance · shared AI credits"
			} else {
				tierBadge = "Included · shared AI credits"
			}
			hasNext = false
		} else {
			tierBadge = formatTierBadge(sub, spec.UnitLabel)
			nextTier, hasNext = billSpec.NextTier(tierID)
		}
	}
	slug := billing.PluginSlug(spec.ID)
	openHref := "/app/marketplace/" + slug
	if spec.IsBundle {
		openHref = "/app/plugins"
	}
	creditCostLabel := ""
	creditBadge := ""
	if spec.Free {
		creditCostLabel = "0 AI credits · Free"
		creditBadge = "Free"
	} else if spec.PaidPlanOnly {
		if requiresPaidUpgrade {
			creditCostLabel = "Pro, Team & Enterprise · 0 AI credits"
			creditBadge = "Paid plans"
		} else {
			creditCostLabel = "0 AI credits · Included in plan"
			creditBadge = "Included · 0 cr"
		}
	} else if spec.IsBundle {
		creditCostLabel = "1–2 AI credits / run"
		creditBadge = "1–2 credits / run"
	} else if spec.CreditCost > 0 {
		unit := nonEmptyStr(spec.UnitLabel, "run")
		if spec.CreditCost == 1 {
			creditCostLabel = "1 AI credit / " + unit
			creditBadge = "1 credit / run"
		} else {
			creditCostLabel = fmt.Sprintf("%d AI credits / %s", spec.CreditCost, unit)
			creditBadge = fmt.Sprintf("%d credits / run", spec.CreditCost)
		}
	}
	capNote := "flat cap · zero overages"
	if billSpec.Free {
		capNote = "Free on every plan · 0 credits"
	} else if spec.PaidPlanOnly {
		if requiresPaidUpgrade {
			capNote = "Requires Pro, Team, or Enterprise plan · 0 credits"
		} else {
			capNote = "Included on Pro, Team & Enterprise · 0 credits"
		}
	} else if spec.EnterpriseAdminOnly {
		capNote = "Enterprise Admin Only · shared AI credits"
	} else if spec.EnterpriseOnly {
		capNote = "Enterprise Governance · shared AI credits"
	} else if isIncluded {
		capNote = "Included in plan · shared AI credits"
	} else if billSpec.MonthlyFreeDocs > 0 {
		capNote = fmt.Sprintf("%d free/mo on Pro & Team", billSpec.MonthlyFreeDocs)
	}

	var tools []catalogToolPill
	if spec.IsBundle {
		for _, pid := range s.plugins.IncludedPlugins(spec) {
			if pSpec, ok := s.plugins.Resolve(pid); ok {
				if pSpec.EnterpriseAdminOnly {
					continue
				}
				pSub, pHas := subMap[pid]
				pActive := pHas && pSub.Active(now)
				if pSpec.EnterpriseOnly && !isEnterprise && !pActive {
					continue
				}
				pSlug := billing.PluginSlug(pid)
				href := "#plugin-" + pSlug
				if pActive {
					href = "/app/marketplace/" + pSlug
				}
				tools = append(tools, catalogToolPill{
					ID:      pid,
					Name:    pSpec.Name,
					Icon:    nonEmptyStr(pSpec.Icon, "✦"),
					Tone:    pSpec.Tone,
					Active:  pActive,
					Href:    href,
					Tooltip: pSpec.Name + " — " + pSpec.Tagline,
				})
			}
		}
	}

	starterUSD := billSpec.MonthlyUSD
	growthUSD := billSpec.MonthlyUSD
	scaleUSD := billSpec.MonthlyUSD
	if t, ok := billSpec.Tier(billing.PluginTierStarter); ok {
		starterUSD = t.MonthlyUSD
	}
	if t, ok := billSpec.Tier(billing.PluginTierGrowth); ok {
		growthUSD = t.MonthlyUSD
	}
	if t, ok := billSpec.Tier(billing.PluginTierScale); ok {
		scaleUSD = t.MonthlyUSD
	}

	catKey := "docs"
	switch {
	case !spec.Available:
		catKey = "soon"
	case spec.Free || strings.EqualFold(spec.Category, "Workflows"):
		catKey = "workflows"
	case spec.Tone == "review":
		catKey = "review"
	case spec.Tone == "security":
		catKey = "security"
	}

	var cardHighlights []string
	for _, h := range spec.Highlights {
		if len(tools) > 0 && (strings.HasPrefix(h, "Includes ") || strings.HasPrefix(h, "All 11 plugins") || strings.HasPrefix(h, "All 12 plugins")) {
			continue
		}
		cardHighlights = append(cardHighlights, h)
		if len(cardHighlights) == 2 {
			break
		}
	}

	cancelAtEnd := active && hasStripeSub && sub.CancelAtPeriodEnd
	periodEndLabel := ""
	if hasStripeSub {
		periodEndLabel = formatShortDate(sub.CurrentPeriodEnd)
	}

	return catalogPluginCard{
		Spec:              spec,
		Slug:              slug,
		BillingSpec:       billSpec,
		BillingPluginID:   billSpec.ID,
		ParentSuiteName:   parentSuiteName,
		Subscribed:        active,
		IsFreeTier:        active && sub.IsFreeTier(),
		TierID:            tierID,
		TierBadge:         tierBadge,
		IncludedDocs:        inc,
		IsIncluded:          isIncluded || (isFirstParty && !spec.Free && !spec.PaidPlanOnly),
		RequiresPaidUpgrade: requiresPaidUpgrade,
		HasStripeSub:        hasStripeSub,
		CreditCostLabel:   creditCostLabel,
		CreditBadge:       creditBadge,
		FreeEligible:      !isFirstParty && orgPaid && billSpec.MonthlyFreeDocs > 0 && !billActive,
		HasNextTier:       hasNext,
		NextTier:          nextTier,
		CancelAtPeriodEnd: cancelAtEnd,
		PeriodEndLabel:    periodEndLabel,
		UsedDocs:          sub.EffectiveUsedDocs(now),
		OverageLabel:      capNote,
		OpenHref:          openHref,
		IncludedTools:     tools,
		CardHighlights:    cardHighlights,
		StarterUSD:        starterUSD,
		GrowthUSD:         growthUSD,
		ScaleUSD:          scaleUSD,
		SearchText:        strings.ToLower(spec.Name + " " + spec.Publisher + " " + spec.Category + " " + spec.Tagline + " " + spec.Description + " " + creditBadge),
		CategoryKey:       catKey,
	}
}

func (s *Server) renderMarketplaceCatalog(w http.ResponseWriter, r *http.Request, p tenant.Principal) {
	now := time.Now().UTC()
	var (
		org     tenant.Org
		err     error
		rawSubs []tenant.PluginSubscription
	)
	runConcurrent(
		func() { org, err = s.accounts.Org(r.Context(), p.OrgID) },
		func() { rawSubs, _ = s.accounts.ListOrgPluginSubscriptions(r.Context(), p.OrgID) },
	)
	if err != nil {
		s.failPage(w, r, err)
		return
	}
	_, subMap := s.syncSuiteChildrenForOrg(r.Context(), p.OrgID, rawSubs, now)

	orgPaid := org.Paid()
	planID := org.EffectivePlanID()
	isEnterprise := planID == "enterprise"
	isEnterpriseAdmin := isEnterprise && strings.TrimSpace(p.Email) != "" && s.accounts.CanManageOrg(r.Context(), p.OrgID, p.Email)
	plan := s.effectivePlan(org)
	aiCreditsUsed := org.EffectiveAICreditsUsed(now)
	aiCreditsLimit := plan.AICreditsPerMonth
	aiCreditsExtra := org.ExtraAICredits()
	aiCreditsUnlimited := aiCreditsLimit == 0
	aiCreditsMonthlyRemaining := 0
	aiCreditsRemaining := 0
	aiCreditsPct := 0
	aiCreditsLabel := fmt.Sprintf("%d / %d AI credits", aiCreditsUsed, aiCreditsLimit)
	if aiCreditsUnlimited {
		aiCreditsLabel = fmt.Sprintf("%d / unlimited AI credits", aiCreditsUsed)
	} else {
		aiCreditsMonthlyRemaining = aiCreditsLimit - aiCreditsUsed
		if aiCreditsMonthlyRemaining < 0 {
			aiCreditsMonthlyRemaining = 0
		}
		aiCreditsRemaining = aiCreditsMonthlyRemaining + aiCreditsExtra
		if aiCreditsLimit > 0 {
			aiCreditsPct = (aiCreditsUsed * 100) / aiCreditsLimit
			if aiCreditsPct > 100 {
				aiCreditsPct = 100
			}
		}
	}
	autoLastLookRemaining := 5 - org.AutoLastLookCount
	if autoLastLookRemaining < 0 {
		autoLastLookRemaining = 0
	}

	var suiteCards []catalogPluginCard
	for _, spec := range s.plugins.Ordered() {
		if !spec.Available || spec.Free || spec.PaidPlanOnly {
			continue
		}
		if spec.EnterpriseAdminOnly && !isEnterpriseAdmin {
			continue
		}
		if spec.EnterpriseOnly && !isEnterprise {
			if sub, has := subMap[spec.ID]; !has || !sub.Active(now) {
				continue
			}
		}
		suiteCards = append(suiteCards, s.buildCatalogCardForSpec(spec, subMap, orgPaid, isEnterprise, now))
	}

	var dirPlugins []catalogPluginCard
	var detailCards []catalogPluginCard
	seenDetail := map[string]bool{}
	availDirCount := 0
	activePluginCount := 0
	allAIEnabled := true
	for _, spec := range s.plugins.AllPlugins() {
		if spec.EnterpriseAdminOnly && !isEnterpriseAdmin {
			continue
		}
		if spec.EnterpriseOnly && !isEnterprise {
			if sub, has := subMap[spec.ID]; !has || !sub.Active(now) {
				continue
			}
		}
		c := s.buildCatalogCardForSpec(spec, subMap, orgPaid, isEnterprise, now)
		dirPlugins = append(dirPlugins, c)
		if spec.Available {
			availDirCount++
		}
		if c.Subscribed {
			activePluginCount++
		} else if spec.IncludedInPlan && !spec.Free && !spec.PaidPlanOnly {
			allAIEnabled = false
		}
		if !seenDetail[spec.ID] {
			detailCards = append(detailCards, c)
			seenDetail[spec.ID] = true
		}
	}
	// Also surface any dynamically registered 3rd-party plugins in the unified grid.
	for _, spec := range s.plugins.Ordered() {
		if spec.IsBundle || seenDetail[spec.ID] || !spec.Available {
			continue
		}
		c := s.buildCatalogCardForSpec(spec, subMap, orgPaid, isEnterprise, now)
		dirPlugins = append(dirPlugins, c)
		availDirCount++
		if c.Subscribed {
			activePluginCount++
		}
		detailCards = append(detailCards, c)
		seenDetail[spec.ID] = true
	}

	subCode := strings.TrimSpace(r.URL.Query().Get("sub"))
	notice := marketplaceNoticeText(subCode)
	noticeIsQuota := subCode == "quota_reached"
	quotaPluginID := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("plugin")))
	quotaPluginName := ""
	quotaDepth := tenant.AnalysisDepthStandard
	quotaRequiredCredits := 1
	if quotaPluginID != "" {
		if spec, ok := s.plugins.Resolve(quotaPluginID); ok && strings.TrimSpace(spec.Name) != "" {
			quotaPluginName = spec.Name
		}
		if sub, ok := subMap[quotaPluginID]; ok {
			quotaDepth = sub.EffectiveAnalysisDepth()
		}
		if reqDepth, ok := tenant.ValidAnalysisDepth(r.URL.Query().Get("depth")); ok {
			quotaDepth = tenant.ResolveAnalysisDepth(quotaPluginID, reqDepth, quotaDepth)
		}
		if c := tenant.PluginCreditCostForDepth(quotaPluginID, quotaDepth); c > 0 {
			quotaRequiredCredits = c
		}
	}
	aiCreditsExhausted := !aiCreditsUnlimited && aiCreditsRemaining == 0
	creditsResetDate := nextAICreditResetDate(now)

	if wantsJSON(r) {
		writeJSON(w, http.StatusOK, map[string]any{
			"org_plan":                     org.Plan,
			"org_paid":                     orgPaid,
			"ai_credits_used":              aiCreditsUsed,
			"ai_credits_limit":             aiCreditsLimit,
			"ai_credits_extra":             aiCreditsExtra,
			"ai_credits_monthly_remaining": aiCreditsMonthlyRemaining,
			"ai_credits_remaining":         aiCreditsRemaining,
			"credit_packs":                 s.creditPacks.Ordered(),
			"auto_lastlook_count":             org.AutoLastLookCount,
			"auto_lastlook_remaining":         autoLastLookRemaining,
			"active_plugin_count":          activePluginCount,
			"plugins":                      suiteCards,
			"directory":                    dirPlugins,
		})
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", accountPageCSP())
	compressHTML(w)
	if err := marketplaceCatalogTmpl.Execute(w, map[string]any{
		"Org":                       org,
		"OrgPaid":                   orgPaid,
		"IsEnterprise":              isEnterprise,
		"IsEnterpriseAdmin":         isEnterpriseAdmin,
		"PlanID":                    planID,
		"PlanName":                  plan.Name,
		"AICreditsUsed":             aiCreditsUsed,
		"AICreditsLimit":            aiCreditsLimit,
		"AICreditsExtra":            aiCreditsExtra,
		"AICreditsMonthlyRemaining": aiCreditsMonthlyRemaining,
		"AICreditsRemaining":        aiCreditsRemaining,
		"AICreditsPct":         aiCreditsPct,
		"AICreditsUnlimited":   aiCreditsUnlimited,
		"AICreditsExhausted":   aiCreditsExhausted,
		"AICreditsLabel":       aiCreditsLabel,
		"CreditsResetDate":     creditsResetDate,
		"AutoLastLookCount":       org.AutoLastLookCount,
		"AutoLastLookRemaining":   autoLastLookRemaining,
		"Directory":            dirPlugins,
		"Details":              detailCards,
		"AvailDirCount":        availDirCount,
		"ActivePluginCount":    activePluginCount,
		"AllAIEnabled":         allAIEnabled,
		"Notice":               notice,
		"NoticeIsQuota":        noticeIsQuota,
		"QuotaPluginName":      quotaPluginName,
		"QuotaDepth":           quotaDepth,
		"QuotaRequiredCredits": quotaRequiredCredits,
		"QuotaRequiredLabel":   formatCreditCost(quotaRequiredCredits),
		"CanBilling":           p.Session,
		"Header":               s.pageHeader(r, "marketplace"),
	}); err != nil {
		log.Printf("marketplace catalog: %v", err)
	}
}

func marketplaceNoticeText(code string) string {
	switch strings.TrimSpace(code) {
	case "enabled":
		return "Plugin enabled! Powered by your plan's shared monthly AI credits—completed sessions from the past 7 days are ready for synthesis."
	case "removed":
		return "Plugin disabled. Existing documents remain accessible, and your base 23step plan is unchanged."
	case "enterprise_only":
		return "Attest is part of the Enterprise Governance Suite. Email " + supportEmail + " to upgrade to Enterprise."
	case "codestamp_paid_only":
		return "CodeStamp requires a paid 23step Cloud plan (Pro, Team, or Enterprise). Upgrade in Billing to attach live CodeStamp cards to commits and pull requests."
	case "ok":
		return "Plugin subscription active! Completed sessions from the past 7 days are ready for synthesis."
	case "local_ok":
		return "Plugin tier activated for your workspace. Completed sessions from the past 7 days are ready for synthesis."
	case "upgraded":
		return "Subscription tier updated! Your higher monthly analysis limit is active immediately."
	case "quota_reached":
		return "You're out of AI credits for this month. Buy non-expiring extra credits, upgrade your plan in Billing, or wait for the 1st of next month (UTC)."
	case "cancel":
		return "Checkout canceled. Your subscriptions were not changed."
	case "unsubscribed":
		return "Subscription set to cancel at period end. Existing documents remain accessible, and your base 23step plan is unchanged."
	case "resumed":
		return "Plugin subscription resumed. Automatic session processing remains active."
	case "saved":
		return "Plugin settings updated."
	case "depth_saved":
		return "Analysis depth updated."
	case "scope_saved":
		return "Plugin enablement settings saved."
	case "role_saved":
		return "Team admin role updated."
	case "prsync_ok", "codestamp_ok":
		return "CodeStamp enabled! A single live CodeStamp card will attach to PRs and a 23step replay link will attach to commits."
	case "prsync_saved", "codestamp_saved":
		return "CodeStamp settings updated."
	case "personal_saved":
		return "Your personal CodeStamp preference was saved."
	case "unconfigured":
		return "Stripe price IDs for this plugin tier are not configured on this server yet."
	default:
		return ""
	}
}

type marketplaceToggleState struct {
	ActivePluginCount int
	AllAIEnabled      bool
	EnabledSlugs      []string
}

func (s *Server) computeMarketplaceToggleState(ctx context.Context, p tenant.Principal, now time.Time) marketplaceToggleState {
	org, _ := s.accounts.Org(ctx, p.OrgID)
	orgPaid := org.Paid()
	isEnterprise := org.EffectivePlanID() == "enterprise"
	isEnterpriseAdmin := isEnterprise && strings.TrimSpace(p.Email) != "" && s.accounts.CanManageOrg(ctx, p.OrgID, p.Email)
	rawSubs, _ := s.accounts.ListOrgPluginSubscriptions(ctx, p.OrgID)
	_, subMap := s.syncSuiteChildrenForOrg(ctx, p.OrgID, rawSubs, now)

	out := marketplaceToggleState{
		AllAIEnabled: true,
		EnabledSlugs: []string{},
	}
	seen := map[string]bool{}
	for _, spec := range s.plugins.AllPlugins() {
		if spec.EnterpriseAdminOnly && !isEnterpriseAdmin {
			continue
		}
		if spec.EnterpriseOnly && !isEnterprise {
			if sub, has := subMap[spec.ID]; !has || !sub.Active(now) {
				continue
			}
		}
		c := s.buildCatalogCardForSpec(spec, subMap, orgPaid, isEnterprise, now)
		if c.Subscribed {
			out.ActivePluginCount++
			out.EnabledSlugs = append(out.EnabledSlugs, c.Slug)
		} else if spec.IncludedInPlan && !spec.Free && !spec.PaidPlanOnly {
			out.AllAIEnabled = false
		}
		seen[spec.ID] = true
	}
	for _, spec := range s.plugins.Ordered() {
		if spec.IsBundle || seen[spec.ID] || !spec.Available {
			continue
		}
		c := s.buildCatalogCardForSpec(spec, subMap, orgPaid, isEnterprise, now)
		if c.Subscribed {
			out.ActivePluginCount++
			out.EnabledSlugs = append(out.EnabledSlugs, c.Slug)
		}
		seen[spec.ID] = true
	}
	return out
}

type pluginUnsubscribeResponse struct {
	tenant.PluginSubscription
	OK                bool     `json:"ok"`
	Plugin            string   `json:"plugin"`
	Slug              string   `json:"slug"`
	Active            bool     `json:"active"`
	ActivePluginCount int      `json:"active_plugin_count"`
	AllAIEnabled      bool     `json:"all_ai_enabled"`
	EnabledSlugs      []string `json:"enabled_slugs"`
}

func (s *Server) pluginScopeTogglePayload(ctx context.Context, p tenant.Principal, pluginID string, now time.Time) map[string]any {
	spec, _ := s.plugins.Resolve(pluginID)
	effMe, blockedReason := s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, pluginID, p.Email, now)
	activeLabel := "Enabled for your account"
	if pluginID == tenant.PluginPRSync {
		effMe, _, blockedReason = s.accounts.EffectivePRSyncForUser(ctx, p.OrgID, p.Email, now)
		activeLabel = "Active for your sessions"
	}
	sub, _ := s.accounts.GetPluginSubscription(ctx, p.OrgID, pluginID)
	teamsView, squadsView, _, _, _ := s.buildPluginScopeViews(ctx, p, pluginID, sub)
	teamStates := make(map[string]map[string]any, len(teamsView))
	for _, tv := range teamsView {
		teamStates[tv.ID] = map[string]any{
			"enabled":            tv.LastLookEnabled,
			"effective_enabled":  tv.EffectiveEnabled,
			"inherited_disabled": tv.InheritedDisabled,
		}
	}
	squadStates := make(map[string]map[string]any, len(squadsView))
	for _, sv := range squadsView {
		squadStates[sv.ID] = map[string]any{
			"enabled":            sv.LastLookEnabled,
			"effective_enabled":  sv.EffectiveEnabled,
			"inherited_disabled": sv.InheritedDisabled,
			"inherited_reason":   sv.InheritedReason,
		}
	}
	return map[string]any{
		"slug":             billing.PluginSlug(pluginID),
		"free":             spec.Free,
		"org_enabled":      sub.Enabled,
		"effective_for_me": effMe,
		"blocked_reason":   blockedReason,
		"active_label":     activeLabel,
		"teams":            teamStates,
		"squads":           squadStates,
	}
}

func (s *Server) pluginSubscribe(w http.ResponseWriter, r *http.Request) {
	p, ok := s.optionalPrincipal(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return
	}
	if !p.Session {
		writeErr(w, http.StatusForbidden, "a signed-in browser session is required to subscribe")
		return
	}
	if !sameSiteLogout(r) {
		writeErr(w, http.StatusForbidden, "cross-site subscription request blocked")
		return
	}
	pluginID := billing.CanonicalPluginID(r.PathValue("plugin"))
	spec, exists := s.plugins.Resolve(pluginID)
	if !exists || !spec.Available {
		writeErr(w, http.StatusBadRequest, "plugin is not available")
		return
	}
	if spec.Free || spec.PaidPlanOnly {
		org, err := s.accounts.Org(r.Context(), p.OrgID)
		if err != nil {
			s.fail(w, err)
			return
		}
		if spec.PaidPlanOnly && s.codeStampRequiresPaidPlan() && !org.Paid() {
			if wantsHTML(r) && !wantsJSON(r) {
				http.Redirect(w, r, "/app/marketplace/catalog?sub=codestamp_paid_only", http.StatusSeeOther)
				return
			}
			writeJSON(w, http.StatusPaymentRequired, map[string]any{
				"error":       "CodeStamp requires a paid 23step Cloud plan (Pro, Team, or Enterprise)",
				"upgrade_url": "/app/billing?plan=pro",
			})
			return
		}
		sub, err := s.accounts.UpsertPluginSubscription(r.Context(), tenant.PluginSubscription{
			OrgID:               org.ID,
			PluginID:            pluginID,
			Status:              "active",
			Enabled:             true,
			EnabledSet:          true,
			CancelAtPeriodEnd:   false,
			CurrentPeriodEnd:    "",
			TriggerMode:         tenant.TriggerModeAllSessions,
			IncludedMonthlyDocs: 0,
			SubscribedByEmail:   p.Email,
			ClearBilling:        true,
		})
		if err != nil {
			s.fail(w, err)
			return
		}
		s.notifyLive(org.ID, "plugin_updated", pluginID)
		openSuccessPath := "/app/marketplace/" + billing.PluginSlug(pluginID)
		mode := "included"
		if spec.Free {
			mode = "free"
		}
		if wantsJSON(r) {
			st := s.computeMarketplaceToggleState(r.Context(), p, time.Now().UTC())
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":                  true,
				"plugin":              pluginID,
				"slug":                billing.PluginSlug(pluginID),
				"enabled":             true,
				"url":                 openSuccessPath + "?sub=prsync_ok",
				"mode":                mode,
				"subscription":        sub,
				"active_plugin_count": st.ActivePluginCount,
				"all_ai_enabled":      st.AllAIEnabled,
				"enabled_slugs":       st.EnabledSlugs,
			})
			return
		}
		http.Redirect(w, r, openSuccessPath+"?sub=prsync_ok", http.StatusSeeOther)
		return
	}

	var requestedTier string
	if strings.Contains(strings.ToLower(r.Header.Get("Content-Type")), "json") {
		var body struct {
			Tier string `json:"tier"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 2048)).Decode(&body)
		requestedTier = strings.TrimSpace(body.Tier)
	} else {
		_ = r.ParseForm()
		requestedTier = strings.TrimSpace(r.FormValue("tier"))
	}

	org, err := s.accounts.Org(r.Context(), p.OrgID)
	if err != nil {
		s.fail(w, err)
		return
	}

	openSuccessPath := "/app/marketplace/" + billing.PluginSlug(pluginID)
	if spec.IsBundle {
		if strings.TrimSpace(r.FormValue("return_to")) == "marketplace" {
			openSuccessPath = "/app/marketplace"
		} else {
			openSuccessPath = "/app/marketplace/catalog"
		}
	}

	if spec.EnterpriseAdminOnly && !s.accounts.IsEnterpriseAdmin(r.Context(), p) {
		if wantsHTML(r) {
			http.Redirect(w, r, "/app/marketplace/catalog", http.StatusSeeOther)
			return
		}
		writeErr(w, http.StatusForbidden, "this plugin is restricted to Enterprise organization admins")
		return
	}
	if spec.EnterpriseOnly && org.EffectivePlanID() != "enterprise" {
		if wantsHTML(r) {
			http.Redirect(w, r, "/app/marketplace/catalog?sub=enterprise_only", http.StatusSeeOther)
			return
		}
		writeErr(w, http.StatusForbidden, "this plugin requires the Enterprise Governance plan")
		return
	}

	now := time.Now().UTC()
	cur, gerr := s.accounts.GetPluginSubscription(r.Context(), org.ID, pluginID)

	// All 1st-party plugins (and Enterprise Governance plugins on Enterprise orgs)
	// activate in 1 click from the org's shared monthly AI credit pool with zero Stripe subscriptions.
	if spec.IsFirstParty() {
		if !spec.IsBundle && gerr == nil && cur.Active(now) && !cur.IsFreeTier() && !cur.CancelAtPeriodEnd && strings.TrimSpace(cur.CurrentPeriodEnd) == "" && strings.TrimSpace(cur.StripeSub) == "" {
			if wantsJSON(r) {
				st := s.computeMarketplaceToggleState(r.Context(), p, now)
				writeJSON(w, http.StatusOK, map[string]any{
					"ok":                  true,
					"plugin":              pluginID,
					"slug":                billing.PluginSlug(pluginID),
					"enabled":             true,
					"status":              "already_active",
					"mode":                "included",
					"url":                 openSuccessPath,
					"active_plugin_count": st.ActivePluginCount,
					"all_ai_enabled":      st.AllAIEnabled,
					"enabled_slugs":       st.EnabledSlugs,
				})
				return
			}
			http.Redirect(w, r, openSuccessPath, http.StatusSeeOther)
			return
		}
		incDocs := org.PlanAICreditLimit()
		if incDocs <= 0 {
			incDocs = 100000
		}
		trig := tenant.TriggerModeSmartAuto
		if spec.OnDemandOnly || tenant.IsOnDemandOnlyPlugin(pluginID) {
			trig = tenant.TriggerModeOnDemand
		} else if gerr == nil && cur.TriggerMode != "" && !cur.IsFreeTier() {
			trig = cur.TriggerMode
		}
		sub, serr := s.applyPluginSubscriptionUpsert(r.Context(), spec, tenant.PluginSubscription{
			OrgID:               org.ID,
			PluginID:            pluginID,
			Status:              "active",
			Enabled:             true,
			EnabledSet:          true,
			CancelAtPeriodEnd:   false,
			CurrentPeriodEnd:    "",
			TriggerMode:         trig,
			IncludedMonthlyDocs: incDocs,
			SubscribedByEmail:   p.Email,
			ClearBilling:        true,
		})
		if serr != nil {
			s.fail(w, serr)
			return
		}
		if s.mpEngine != nil {
			_ = s.mpEngine.SyncOrgEntitlement(r.Context(), org.ID)
		}
		s.backfillBundleOrPluginAsync(org.ID, spec)
		s.notifyLive(org.ID, "plugin_updated", pluginID)
		if wantsJSON(r) {
			st := s.computeMarketplaceToggleState(r.Context(), p, now)
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":                  true,
				"plugin":              pluginID,
				"slug":                billing.PluginSlug(pluginID),
				"enabled":             true,
				"url":                 openSuccessPath + "?sub=enabled",
				"mode":                "included",
				"tier":                "included",
				"subscription":        sub,
				"active_plugin_count": st.ActivePluginCount,
				"all_ai_enabled":      st.AllAIEnabled,
				"enabled_slugs":       st.EnabledSlugs,
			})
			return
		}
		http.Redirect(w, r, openSuccessPath+"?sub=enabled", http.StatusSeeOther)
		return
	}

	targetTier, ok := spec.Tier(requestedTier)
	if !ok {
		writeErr(w, http.StatusBadRequest, "invalid subscription tier")
		return
	}
	priceID := strings.TrimSpace(targetTier.StripePriceID)
	if priceID == "" && targetTier.ID == billing.PluginTierStarter {
		priceID = strings.TrimSpace(spec.StripePriceID)
	}

	if gerr == nil && cur.Active(now) && !cur.IsFreeTier() {
		if cur.IncludedMonthlyDocs == targetTier.IncludedMonthlyDocs {
			if cur.CancelAtPeriodEnd {
				s.pluginResume(w, r)
				return
			}
			if wantsJSON(r) {
				writeJSON(w, http.StatusOK, map[string]any{"status": "already_active", "url": openSuccessPath})
				return
			}
			http.Redirect(w, r, openSuccessPath, http.StatusSeeOther)
			return
		}
		// Paid tier upgrade / switch (Starter <-> Growth <-> Scale)
		periodEnd := cur.CurrentPeriodEnd
		status := "active"
		if cur.StripeSub != "" && strings.TrimSpace(s.stripeSecret) != "" && priceID != "" {
			upRes, serr := billing.UpdatePluginSubscriptionPrice(s.stripeHTTPClient(), s.stripeSecret, s.stripeAPI, cur.StripeSub, priceID, targetTier.ID)
			if serr != nil {
				log.Printf("plugin tier update (%s/%s -> %s): %v", org.ID, pluginID, targetTier.ID, serr)
				writeErr(w, http.StatusBadGateway, "could not update stripe subscription tier")
				return
			}
			if upRes.CurrentPeriodEnd != "" {
				periodEnd = upRes.CurrentPeriodEnd
			}
			if upRes.Status != "" {
				status = upRes.Status
			}
		} else if s.environment == "prod" {
			writeErr(w, http.StatusServiceUnavailable, "stripe tier price is not configured")
			return
		}
		updated, uerr := s.applyPluginSubscriptionUpsert(r.Context(), spec, tenant.PluginSubscription{
			OrgID:               org.ID,
			PluginID:            pluginID,
			Status:              status,
			CancelAtPeriodEnd:   false,
			CurrentPeriodEnd:    periodEnd,
			TriggerMode:         cur.TriggerMode,
			IncludedMonthlyDocs: targetTier.IncludedMonthlyDocs,
			StripeCustomer:      cur.StripeCustomer,
			StripeSub:           cur.StripeSub,
			SubscribedByEmail:   p.Email,
		})
		if uerr != nil {
			s.fail(w, uerr)
			return
		}
		if s.mpEngine != nil {
			_ = s.mpEngine.SyncOrgEntitlement(r.Context(), org.ID)
		}
		s.notifyLive(org.ID, "plugin_updated", pluginID)
		if wantsJSON(r) {
			writeJSON(w, http.StatusOK, map[string]any{
				"url":          openSuccessPath + "?sub=upgraded",
				"mode":         "upgraded",
				"tier":         targetTier.ID,
				"subscription": updated,
			})
			return
		}
		http.Redirect(w, r, openSuccessPath+"?sub=upgraded", http.StatusSeeOther)
		return
	}

	if strings.TrimSpace(s.stripeSecret) != "" && priceID != "" {
		baseURL := strings.TrimRight(s.appBase(r), "/")
		cusEmail := org.OwnerEmail
		if cusEmail == "" {
			cusEmail = p.Email
		}
		checkoutURL, cerr := billing.PluginCheckoutSession(s.stripeHTTPClient(), billing.PluginCheckoutParams{
			Secret:        s.stripeSecret,
			APIBase:       s.stripeAPI,
			PluginID:      pluginID,
			TierID:        targetTier.ID,
			PriceID:       priceID,
			OrgID:         org.ID,
			CustomerID:    org.StripeCustomer,
			CustomerEmail: cusEmail,
			SuccessURL:    baseURL + openSuccessPath + "?sub=ok",
			CancelURL:     baseURL + "/app/marketplace/catalog?sub=cancel",
			AutomaticTax:  s.stripeAutoTax,
		})
		if cerr != nil {
			log.Printf("plugin checkout (%s/%s/%s): %v", org.ID, pluginID, targetTier.ID, cerr)
			writeErr(w, http.StatusServiceUnavailable, "plugin billing checkout failed")
			return
		}
		if wantsJSON(r) {
			writeJSON(w, http.StatusOK, map[string]string{"url": checkoutURL, "mode": "checkout", "plugin": pluginID, "tier": targetTier.ID})
			return
		}
		http.Redirect(w, r, checkoutURL, http.StatusSeeOther)
		return
	}

	if s.environment == "prod" {
		if wantsHTML(r) {
			http.Redirect(w, r, "/app/marketplace/catalog?sub=unconfigured", http.StatusSeeOther)
			return
		}
		writeErr(w, http.StatusServiceUnavailable, "plugin billing is not configured")
		return
	}

	periodEnd := now.AddDate(0, 1, 0).Format(time.RFC3339)
	sub, err := s.applyPluginSubscriptionUpsert(r.Context(), spec, tenant.PluginSubscription{
		OrgID:               org.ID,
		PluginID:            pluginID,
		Status:              "active",
		CancelAtPeriodEnd:   false,
		CurrentPeriodEnd:    periodEnd,
		TriggerMode:         tenant.TriggerModeSmartAuto,
		IncludedMonthlyDocs: targetTier.IncludedMonthlyDocs,
		SubscribedByEmail:   p.Email,
	})
	if err != nil {
		s.fail(w, err)
		return
	}
	if s.mpEngine != nil {
		_ = s.mpEngine.SyncOrgEntitlement(r.Context(), org.ID)
	}
	s.backfillBundleOrPluginAsync(org.ID, spec)
	s.notifyLive(org.ID, "plugin_updated", pluginID)

	if wantsJSON(r) {
		st := s.computeMarketplaceToggleState(r.Context(), p, now)
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":                  true,
			"plugin":              pluginID,
			"slug":                billing.PluginSlug(pluginID),
			"enabled":             true,
			"url":                 openSuccessPath + "?sub=local_ok",
			"mode":                "local",
			"tier":                targetTier.ID,
			"subscription":        sub,
			"active_plugin_count": st.ActivePluginCount,
			"all_ai_enabled":      st.AllAIEnabled,
			"enabled_slugs":       st.EnabledSlugs,
		})
		return
	}
	http.Redirect(w, r, openSuccessPath+"?sub=local_ok", http.StatusSeeOther)
}

func (s *Server) pluginUnsubscribe(w http.ResponseWriter, r *http.Request) {
	p, ok := s.optionalPrincipal(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return
	}
	if !p.Session {
		writeErr(w, http.StatusForbidden, "a signed-in browser session is required")
		return
	}
	if !sameSiteLogout(r) {
		writeErr(w, http.StatusForbidden, "cross-site request blocked")
		return
	}
	pluginID := billing.CanonicalPluginID(r.PathValue("plugin"))
	spec, _ := s.plugins.Resolve(pluginID)
	if spec.EnterpriseAdminOnly && !s.accounts.IsEnterpriseAdmin(r.Context(), p) {
		writeErr(w, http.StatusForbidden, "this plugin is restricted to Enterprise organization admins")
		return
	}
	cur, err := s.accounts.GetPluginSubscription(r.Context(), p.OrgID, pluginID)
	if err != nil {
		writeErr(w, http.StatusNotFound, "subscription not found")
		return
	}
	if cur.IsFreeTier() || spec.IsFirstParty() {
		updated, uerr := s.accounts.SetPluginCancelAtPeriodEnd(r.Context(), p.OrgID, pluginID, false, "", "canceled")
		if uerr != nil {
			s.fail(w, uerr)
			return
		}
		if spec.IsBundle {
			for _, childID := range s.plugins.IncludedPlugins(spec) {
				if cSub, gerr := s.accounts.GetPluginSubscription(r.Context(), p.OrgID, childID); gerr == nil && (cSub.IsFreeTier() || strings.TrimSpace(cSub.StripeSub) == "") {
					_, _ = s.accounts.SetPluginCancelAtPeriodEnd(r.Context(), p.OrgID, childID, false, "", "canceled")
				}
			}
		}
		if s.mpEngine != nil {
			_ = s.mpEngine.SyncOrgEntitlement(r.Context(), p.OrgID)
		}
		s.notifyLive(p.OrgID, "plugin_updated", pluginID)
		if wantsJSON(r) {
			now := time.Now().UTC()
			st := s.computeMarketplaceToggleState(r.Context(), p, now)
			writeJSON(w, http.StatusOK, pluginUnsubscribeResponse{
				PluginSubscription: updated,
				OK:                 true,
				Plugin:             pluginID,
				Slug:               billing.PluginSlug(pluginID),
				Active:             updated.Active(now),
				ActivePluginCount:  st.ActivePluginCount,
				AllAIEnabled:       st.AllAIEnabled,
				EnabledSlugs:       st.EnabledSlugs,
			})
			return
		}
		noticeCode := "removed"
		if cur.IsFreeTier() {
			noticeCode = "unsubscribed"
		}
		if strings.TrimSpace(r.FormValue("return_to")) == "marketplace" {
			http.Redirect(w, r, "/app/marketplace?sub="+noticeCode, http.StatusSeeOther)
			return
		}
		http.Redirect(w, r, "/app/marketplace/catalog?sub="+noticeCode, http.StatusSeeOther)
		return
	}

	periodEnd := cur.CurrentPeriodEnd
	status := cur.Status
	if cur.StripeSub != "" && strings.TrimSpace(s.stripeSecret) != "" {
		res, serr := billing.SetSubscriptionCancelAtPeriodEnd(s.stripeHTTPClient(), s.stripeSecret, s.stripeAPI, cur.StripeSub, true)
		if serr != nil {
			log.Printf("stripe plugin unsubscribe (%s/%s): %v", p.OrgID, pluginID, serr)
			writeErr(w, http.StatusBadGateway, "could not update stripe subscription")
			return
		}
		if res.CurrentPeriodEnd != "" {
			periodEnd = res.CurrentPeriodEnd
		}
		if res.Status != "" {
			status = res.Status
		}
	} else if periodEnd == "" {
		periodEnd = time.Now().UTC().AddDate(0, 1, 0).Format(time.RFC3339)
	}

	updated, err := s.accounts.SetPluginCancelAtPeriodEnd(r.Context(), p.OrgID, pluginID, true, periodEnd, status)
	if err != nil {
		s.fail(w, err)
		return
	}
	for _, childID := range s.plugins.IncludedPlugins(spec) {
		_, _ = s.accounts.SetPluginCancelAtPeriodEnd(r.Context(), p.OrgID, childID, true, periodEnd, status)
	}
	if s.mpEngine != nil {
		_ = s.mpEngine.SyncOrgEntitlement(r.Context(), p.OrgID)
	}
	s.notifyLive(p.OrgID, "plugin_updated", pluginID)

	if wantsJSON(r) {
		now := time.Now().UTC()
		st := s.computeMarketplaceToggleState(r.Context(), p, now)
		writeJSON(w, http.StatusOK, pluginUnsubscribeResponse{
			PluginSubscription: updated,
			OK:                 true,
			Plugin:             pluginID,
			Slug:               billing.PluginSlug(pluginID),
			Active:             updated.Active(now),
			ActivePluginCount:  st.ActivePluginCount,
			AllAIEnabled:       st.AllAIEnabled,
			EnabledSlugs:       st.EnabledSlugs,
		})
		return
	}
	returnTo := "/app/marketplace/" + pluginID + "?sub=unsubscribed"
	if spec.IsBundle || r.FormValue("return_to") == "catalog" {
		returnTo = "/app/marketplace/catalog?sub=unsubscribed"
	}
	http.Redirect(w, r, returnTo, http.StatusSeeOther)
}

func (s *Server) pluginResume(w http.ResponseWriter, r *http.Request) {
	p, ok := s.optionalPrincipal(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return
	}
	if !p.Session {
		writeErr(w, http.StatusForbidden, "a signed-in browser session is required")
		return
	}
	if !sameSiteLogout(r) {
		writeErr(w, http.StatusForbidden, "cross-site request blocked")
		return
	}
	pluginID := billing.CanonicalPluginID(r.PathValue("plugin"))
	spec, _ := s.plugins.Resolve(pluginID)
	if spec.EnterpriseAdminOnly && !s.accounts.IsEnterpriseAdmin(r.Context(), p) {
		writeErr(w, http.StatusForbidden, "this plugin is restricted to Enterprise organization admins")
		return
	}
	cur, err := s.accounts.GetPluginSubscription(r.Context(), p.OrgID, pluginID)
	if err != nil {
		writeErr(w, http.StatusNotFound, "subscription not found")
		return
	}
	if spec.IsFirstParty() {
		cur.Status = "active"
		cur.Enabled = true
		cur.EnabledSet = true
		cur.CancelAtPeriodEnd = false
		cur.CurrentPeriodEnd = ""
		cur.StripeSub = ""
		cur.StripeMeterItem = ""
		cur.ClearBilling = true
		updated, uerr := s.accounts.UpsertPluginSubscription(r.Context(), cur)
		if uerr != nil {
			s.fail(w, uerr)
			return
		}
		if s.mpEngine != nil {
			_ = s.mpEngine.SyncOrgEntitlement(r.Context(), p.OrgID)
		}
		s.notifyLive(p.OrgID, "plugin_updated", pluginID)
		if wantsJSON(r) {
			writeJSON(w, http.StatusOK, updated)
			return
		}
		http.Redirect(w, r, "/app/marketplace/"+billing.PluginSlug(pluginID)+"?sub=enabled", http.StatusSeeOther)
		return
	}
	periodEnd := cur.CurrentPeriodEnd
	status := "active"
	if cur.IsFreeTier() {
		status = tenant.PluginStatusFreeTier
	} else if cur.StripeSub != "" && strings.TrimSpace(s.stripeSecret) != "" {
		res, serr := billing.SetSubscriptionCancelAtPeriodEnd(s.stripeHTTPClient(), s.stripeSecret, s.stripeAPI, cur.StripeSub, false)
		if serr != nil {
			writeErr(w, http.StatusBadGateway, "could not resume stripe subscription")
			return
		}
		if res.CurrentPeriodEnd != "" {
			periodEnd = res.CurrentPeriodEnd
		}
		if res.Status != "" {
			status = res.Status
		}
	}

	updated, err := s.accounts.SetPluginCancelAtPeriodEnd(r.Context(), p.OrgID, pluginID, false, periodEnd, status)
	if err != nil {
		s.fail(w, err)
		return
	}
	for _, childID := range s.plugins.IncludedPlugins(spec) {
		_, _ = s.accounts.SetPluginCancelAtPeriodEnd(r.Context(), p.OrgID, childID, false, periodEnd, status)
	}
	if s.mpEngine != nil {
		_ = s.mpEngine.SyncOrgEntitlement(r.Context(), p.OrgID)
	}
	s.notifyLive(p.OrgID, "plugin_updated", pluginID)

	if wantsJSON(r) {
		writeJSON(w, http.StatusOK, updated)
		return
	}
	returnTo := "/app/marketplace/" + billing.PluginSlug(pluginID) + "?sub=resumed"
	if spec.IsBundle {
		returnTo = "/app/marketplace/catalog?sub=resumed"
	}
	http.Redirect(w, r, returnTo, http.StatusSeeOther)
}

func (s *Server) pluginSaveSettings(w http.ResponseWriter, r *http.Request) {
	p, ok := s.optionalPrincipal(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return
	}
	if !p.Session {
		writeErr(w, http.StatusForbidden, "a signed-in browser session is required")
		return
	}
	if !sameSiteLogout(r) {
		writeErr(w, http.StatusForbidden, "cross-site request blocked")
		return
	}
	pluginID := billing.CanonicalPluginID(r.PathValue("plugin"))
	if pluginID == "" {
		pluginID = tenant.PluginLastLook
	}
	if spec, ok := s.plugins.Resolve(pluginID); ok && spec.EnterpriseAdminOnly && !s.accounts.IsEnterpriseAdmin(r.Context(), p) {
		writeErr(w, http.StatusForbidden, "this plugin is restricted to Enterprise organization admins")
		return
	}
	if spec, ok := s.plugins.Resolve(pluginID); ok && spec.PaidPlanOnly && !s.codeStampAllowedForOrg(r.Context(), p.OrgID) {
		if wantsHTML(r) && !wantsJSON(r) {
			http.Redirect(w, r, "/app/marketplace/catalog?sub=codestamp_paid_only", http.StatusSeeOther)
			return
		}
		writeJSON(w, http.StatusPaymentRequired, map[string]any{
			"error":       "CodeStamp requires a paid 23step Cloud plan (Pro, Team, or Enterprise)",
			"upgrade_url": "/app/billing?plan=pro",
		})
		return
	}

	var req struct {
		Action            string `json:"action"`
		TriggerMode       string `json:"trigger_mode"`
		AnalysisDepth     string `json:"analysis_depth"`
		ScopeKind         string `json:"scope_kind"`
		ScopeID           string `json:"scope_id"`
		TeamID            string `json:"team_id"`
		SquadID           string `json:"squad_id"`
		Email             string `json:"email"`
		Role              string `json:"role"`
		Enabled           *bool  `json:"enabled"`
		IncludeCommits    *bool           `json:"include_commits"`
		IncludePRs        *bool           `json:"include_prs"`
		IncludeStepLink   *bool           `json:"include_step_link"`
		IncludeLastLookBadge *bool           `json:"include_lastlook_badge"`
		PluginBadges      map[string]bool `json:"plugin_badges"`
		IncludePRPreviews *bool           `json:"include_pr_previews"`
		PreviewHidePaths  *bool           `json:"preview_hide_paths"`
		PluginPreviews    map[string]bool `json:"plugin_previews"`
		ReturnTo          string          `json:"return_to"`
	}
	if strings.Contains(strings.ToLower(r.Header.Get("Content-Type")), "json") {
		_ = json.NewDecoder(io.LimitReader(r.Body, 8192)).Decode(&req)
	} else {
		_ = r.ParseForm()
		req.Action = strings.TrimSpace(r.FormValue("action"))
		req.TriggerMode = strings.TrimSpace(r.FormValue("trigger_mode"))
		req.AnalysisDepth = strings.TrimSpace(r.FormValue("analysis_depth"))
		req.ScopeKind = strings.TrimSpace(r.FormValue("scope_kind"))
		req.ScopeID = strings.TrimSpace(r.FormValue("scope_id"))
		req.TeamID = strings.TrimSpace(r.FormValue("team_id"))
		req.SquadID = strings.TrimSpace(r.FormValue("squad_id"))
		req.Email = strings.TrimSpace(r.FormValue("email"))
		req.Role = strings.TrimSpace(r.FormValue("role"))
		req.ReturnTo = strings.TrimSpace(r.FormValue("return_to"))
		if _, has := r.Form["enabled"]; has {
			v := strings.TrimSpace(r.FormValue("enabled"))
			en := v == "1" || strings.EqualFold(v, "true") || strings.EqualFold(v, "on")
			req.Enabled = &en
		}
		if strings.EqualFold(req.Action, "prsync_config") {
			parseChk := func(name string) *bool {
				v := strings.TrimSpace(r.FormValue(name))
				b := v == "1" || strings.EqualFold(v, "true") || strings.EqualFold(v, "on")
				return &b
			}
			req.IncludeCommits = parseChk("include_commits")
			req.IncludePRs = parseChk("include_prs")
			req.IncludeStepLink = parseChk("include_step_link")
			req.IncludeLastLookBadge = parseChk("include_lastlook_badge")
			req.IncludePRPreviews = parseChk("include_pr_previews")
			req.PreviewHidePaths = parseChk("preview_hide_paths")
			pBadges := map[string]bool{}
			pPreviews := map[string]bool{}
			for _, sp := range tenant.AllPRSyncPlugins() {
				if sp.ID != tenant.PluginLastLook {
					if _, present := r.Form["include_plugin_"+sp.ID+"_present"]; present {
						pBadges[sp.ID] = *parseChk("include_plugin_" + sp.ID)
					}
				}
				if _, present := r.Form["include_preview_"+sp.ID+"_present"]; present {
					pPreviews[sp.ID] = *parseChk("include_preview_" + sp.ID)
				}
			}
			if len(pBadges) > 0 {
				req.PluginBadges = pBadges
			}
			if len(pPreviews) > 0 {
				req.PluginPreviews = pPreviews
			}
		}
	}

	ctx := r.Context()
	action := strings.ToLower(strings.TrimSpace(req.Action))
	if action == "" && req.ScopeKind != "" {
		action = strings.ToLower(strings.TrimSpace(req.ScopeKind)) + "_toggle"
	}
	enVal := true
	if req.Enabled != nil {
		enVal = *req.Enabled
	}

	redirectTarget := func(subCode string) string {
		slug := billing.PluginSlug(pluginID)
		if req.ReturnTo == "settings" || strings.HasSuffix(r.Header.Get("Referer"), "/settings") {
			return "/app/marketplace/" + slug + "/settings?sub=" + subCode
		}
		return "/app/marketplace/" + slug + "?sub=" + subCode
	}

	switch action {
	case "org_toggle":
		updated, err := s.accounts.SetPluginOrgEnabled(ctx, p, pluginID, enVal)
		if err != nil {
			if errors.Is(err, tenant.ErrForbidden) {
				writeErr(w, http.StatusForbidden, "only organization admins can enable or disable LastLook for the organization")
				return
			}
			if errors.Is(err, tenant.ErrNotFound) {
				writeErr(w, http.StatusNotFound, "subscription not found")
				return
			}
			s.fail(w, err)
			return
		}
		s.notifyLive(p.OrgID, "plugin_updated", pluginID)
		if wantsJSON(r) {
			resp := s.pluginScopeTogglePayload(ctx, p, pluginID, time.Now().UTC())
			resp["ok"] = true
			resp["scope"] = "org"
			resp["enabled"] = updated.Enabled
			resp["subscription"] = updated
			writeJSON(w, http.StatusOK, resp)
			return
		}
		http.Redirect(w, r, redirectTarget("scope_saved"), http.StatusSeeOther)
		return

	case "team_toggle":
		tid := req.TeamID
		if tid == "" {
			tid = req.ScopeID
		}
		if err := s.accounts.SetPluginTeamEnabled(ctx, p, pluginID, tid, enVal); err != nil {
			switch {
			case errors.Is(err, tenant.ErrForbidden):
				writeErr(w, http.StatusForbidden, "only organization admins can enable or disable LastLook for teams")
			case errors.Is(err, tenant.ErrNotFound):
				writeErr(w, http.StatusNotFound, "team not found")
			default:
				writeErr(w, http.StatusBadRequest, err.Error())
			}
			return
		}
		s.notifyLive(p.OrgID, "plugin_updated", pluginID)
		if wantsJSON(r) {
			resp := s.pluginScopeTogglePayload(ctx, p, pluginID, time.Now().UTC())
			resp["ok"] = true
			resp["scope"] = "team"
			resp["team_id"] = tid
			resp["enabled"] = enVal
			writeJSON(w, http.StatusOK, resp)
			return
		}
		http.Redirect(w, r, redirectTarget("scope_saved"), http.StatusSeeOther)
		return

	case "squad_toggle":
		sid := req.SquadID
		if sid == "" {
			sid = req.ScopeID
		}
		if err := s.accounts.SetPluginSquadEnabled(ctx, p, pluginID, sid, enVal); err != nil {
			switch {
			case errors.Is(err, tenant.ErrForbidden):
				writeErr(w, http.StatusForbidden, "only organization admins or this squad's team admin can change squad LastLook settings")
			case errors.Is(err, tenant.ErrNotFound):
				writeErr(w, http.StatusNotFound, "squad not found")
			default:
				writeErr(w, http.StatusBadRequest, err.Error())
			}
			return
		}
		s.notifyLive(p.OrgID, "plugin_updated", pluginID)
		if wantsJSON(r) {
			resp := s.pluginScopeTogglePayload(ctx, p, pluginID, time.Now().UTC())
			resp["ok"] = true
			resp["scope"] = "squad"
			resp["squad_id"] = sid
			resp["enabled"] = enVal
			writeJSON(w, http.StatusOK, resp)
			return
		}
		http.Redirect(w, r, redirectTarget("scope_saved"), http.StatusSeeOther)
		return

	case "team_admin":
		if err := s.accounts.SetTeamMemberRole(ctx, p, req.TeamID, req.Email, req.Role); err != nil {
			switch {
			case errors.Is(err, tenant.ErrForbidden):
				writeErr(w, http.StatusForbidden, "only organization admins can assign team admins")
			case errors.Is(err, tenant.ErrNotFound):
				writeErr(w, http.StatusNotFound, "team member not found")
			default:
				writeErr(w, http.StatusBadRequest, err.Error())
			}
			return
		}
		if wantsJSON(r) {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "team_id": req.TeamID, "email": req.Email, "role": req.Role})
			return
		}
		http.Redirect(w, r, redirectTarget("role_saved"), http.StatusSeeOther)
		return

	case "prsync_config":
		if pluginID != tenant.PluginPRSync {
			writeErr(w, http.StatusBadRequest, "prsync_config is only supported for CodeStamp")
			return
		}
		curSub, gerr := s.accounts.GetPluginSubscription(ctx, p.OrgID, pluginID)
		if gerr != nil {
			writeErr(w, http.StatusNotFound, "CodeStamp is not enabled")
			return
		}
		cfg := tenant.ParsePRSyncConfig(curSub.ConfigJSON)
		if req.IncludeCommits != nil {
			cfg.IncludeCommits = *req.IncludeCommits
		}
		if req.IncludePRs != nil {
			cfg.IncludePRs = *req.IncludePRs
		}
		if req.IncludeStepLink != nil {
			cfg.IncludeStepLink = *req.IncludeStepLink
		}
		if req.IncludeLastLookBadge != nil {
			cfg.IncludeLastLookBadge = *req.IncludeLastLookBadge
			cfg.SetPluginBadge(tenant.PluginLastLook, *req.IncludeLastLookBadge)
			cfg.SetPluginPreview(tenant.PluginLastLook, *req.IncludeLastLookBadge)
		}
		isEntAdmin := s.accounts.IsEnterpriseAdmin(ctx, p)
		if len(req.PluginBadges) > 0 {
			for k, v := range req.PluginBadges {
				if sp, ok := tenant.PRSyncPluginByID(k); ok && sp.EnterpriseAdminOnly && !isEntAdmin {
					continue
				}
				cfg.SetPluginBadge(k, v)
				if len(req.PluginPreviews) == 0 {
					cfg.SetPluginPreview(k, v)
				}
			}
			if req.IncludeLastLookBadge != nil {
				cfg.SetPluginBadge(tenant.PluginLastLook, *req.IncludeLastLookBadge)
			}
		}
		if req.IncludePRPreviews != nil {
			cfg.IncludePRPreviews = *req.IncludePRPreviews
		}
		if req.PreviewHidePaths != nil {
			cfg.PreviewHidePaths = *req.PreviewHidePaths
		}
		if len(req.PluginPreviews) > 0 {
			for k, v := range req.PluginPreviews {
				if sp, ok := tenant.PRSyncPluginByID(k); ok && sp.EnterpriseAdminOnly && !isEntAdmin {
					continue
				}
				cfg.SetPluginPreview(k, v)
			}
		}
		updated, err := s.accounts.SetPluginConfigJSON(ctx, p, pluginID, cfg.Encode())
		if err != nil {
			if errors.Is(err, tenant.ErrForbidden) {
				writeErr(w, http.StatusForbidden, "only organization admins can change CodeStamp settings")
				return
			}
			s.fail(w, err)
			return
		}
		s.notifyLive(p.OrgID, "plugin_updated", pluginID)
		if wantsJSON(r) {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "config": cfg, "subscription": updated})
			return
		}
		http.Redirect(w, r, redirectTarget("prsync_saved"), http.StatusSeeOther)
		return

	case "prsync_member_toggle":
		if err := s.accounts.SetMemberPRSyncEnabled(ctx, p, enVal); err != nil {
			if errors.Is(err, tenant.ErrForbidden) {
				writeErr(w, http.StatusForbidden, "forbidden")
				return
			}
			s.fail(w, err)
			return
		}
		s.notifyLive(p.OrgID, "settings_changed", "")
		if wantsJSON(r) {
			resp := s.pluginScopeTogglePayload(ctx, p, tenant.PluginPRSync, time.Now().UTC())
			resp["ok"] = true
			resp["personal_enabled"] = enVal
			resp["enabled"] = enVal
			writeJSON(w, http.StatusOK, resp)
			return
		}
		http.Redirect(w, r, redirectTarget("personal_saved"), http.StatusSeeOther)
		return

	case "analysis_depth":
		updated, err := s.accounts.SetPluginAnalysisDepth(ctx, p, pluginID, req.AnalysisDepth)
		if err != nil {
			if errors.Is(err, tenant.ErrForbidden) {
				writeErr(w, http.StatusForbidden, "only organization admins can change plugin analysis depth")
				return
			}
			writeErr(w, http.StatusBadRequest, "invalid analysis_depth")
			return
		}
		s.notifyLive(p.OrgID, "plugin_updated", pluginID)
		effDepth := updated.EffectiveAnalysisDepth()
		if wantsJSON(r) {
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":             true,
				"plugin_id":      pluginID,
				"analysis_depth": effDepth,
				"credit_cost":    tenant.PluginCreditCostForDepth(pluginID, effDepth),
				"subscription":   updated,
			})
			return
		}
		http.Redirect(w, r, redirectTarget("depth_saved"), http.StatusSeeOther)
		return
	}

	if req.TriggerMode == "" && req.AnalysisDepth != "" {
		updated, err := s.accounts.SetPluginAnalysisDepth(ctx, p, pluginID, req.AnalysisDepth)
		if err != nil {
			if errors.Is(err, tenant.ErrForbidden) {
				writeErr(w, http.StatusForbidden, "only organization admins can change plugin analysis depth")
				return
			}
			writeErr(w, http.StatusBadRequest, "invalid analysis_depth")
			return
		}
		s.notifyLive(p.OrgID, "plugin_updated", pluginID)
		effDepth := updated.EffectiveAnalysisDepth()
		if wantsJSON(r) {
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":             true,
				"plugin_id":      pluginID,
				"analysis_depth": effDepth,
				"credit_cost":    tenant.PluginCreditCostForDepth(pluginID, effDepth),
				"subscription":   updated,
			})
			return
		}
		http.Redirect(w, r, redirectTarget("depth_saved"), http.StatusSeeOther)
		return
	}

	if !s.accounts.CanManageOrg(ctx, p.OrgID, p.Email) {
		writeErr(w, http.StatusForbidden, "only organization admins can change the plugin trigger mode")
		return
	}
	if tenant.IsOnDemandOnlyPlugin(pluginID) && !strings.EqualFold(strings.TrimSpace(req.TriggerMode), tenant.TriggerModeOnDemand) {
		writeErr(w, http.StatusBadRequest, "Skilled is on-demand only and cannot be set to automatic trigger modes")
		return
	}
	updated, err := s.accounts.SetPluginTriggerMode(ctx, p.OrgID, pluginID, req.TriggerMode)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid trigger_mode")
		return
	}
	s.notifyLive(p.OrgID, "plugin_updated", pluginID)
	if wantsJSON(r) {
		writeJSON(w, http.StatusOK, updated)
		return
	}
	http.Redirect(w, r, redirectTarget("saved"), http.StatusSeeOther)
}

type lastlookTeamSettingView struct {
	tenant.Team
	LastLookEnabled      bool `json:"lastlook_enabled"`
	EffectiveEnabled  bool `json:"effective_enabled"`
	CanToggle         bool `json:"can_toggle"`
	InheritedDisabled bool `json:"inherited_disabled"`
}

type lastlookSquadSettingView struct {
	tenant.Squad
	LastLookEnabled      bool   `json:"lastlook_enabled"`
	EffectiveEnabled  bool   `json:"effective_enabled"`
	CanToggle         bool   `json:"can_toggle"`
	InheritedDisabled bool   `json:"inherited_disabled"`
	InheritedReason   string `json:"inherited_reason,omitempty"`
}

func (s *Server) buildLastLookScopeViews(ctx context.Context, p tenant.Principal, sub tenant.PluginSubscription) (teamsOut []lastlookTeamSettingView, squadsOut []lastlookSquadSettingView, canManageOrg bool, isTeamAdmin bool, managedMap map[string]bool) {
	return s.buildPluginScopeViews(ctx, p, tenant.PluginLastLook, sub)
}

func (s *Server) buildPluginScopeViews(ctx context.Context, p tenant.Principal, pluginID string, sub tenant.PluginSubscription) (teamsOut []lastlookTeamSettingView, squadsOut []lastlookSquadSettingView, canManageOrg bool, isTeamAdmin bool, managedMap map[string]bool) {
	canManageOrg = s.accounts.CanManageOrg(ctx, p.OrgID, p.Email)
	managedIDs, _ := s.accounts.ManagedTeamIDs(ctx, p.OrgID, p.Email)
	managedMap = make(map[string]bool, len(managedIDs))
	for _, id := range managedIDs {
		managedMap[id] = true
	}
	isTeamAdmin = !canManageOrg && len(managedMap) > 0

	teams, _ := s.accounts.ListTeams(ctx, p.OrgID)
	squads, _ := s.accounts.ListSquads(ctx, p.OrgID)
	rules, _ := s.accounts.ListPluginGroupSettings(ctx, p.OrgID, pluginID)

	teamRule := map[string]bool{}
	squadRule := map[string]bool{}
	for _, r := range rules {
		switch r.ScopeKind {
		case tenant.PluginScopeTeam:
			teamRule[r.ScopeID] = r.Enabled
		case tenant.PluginScopeSquad:
			squadRule[r.ScopeID] = r.Enabled
		}
	}

	teamEnabled := func(tid string) bool {
		if v, ok := teamRule[tid]; ok {
			return v
		}
		return true
	}
	squadEnabled := func(sid string) bool {
		if v, ok := squadRule[sid]; ok {
			return v
		}
		return true
	}

	for _, t := range teams {
		if !canManageOrg && !managedMap[t.ID] {
			continue
		}
		ownEn := teamEnabled(t.ID)
		eff := sub.Enabled && ownEn
		teamsOut = append(teamsOut, lastlookTeamSettingView{
			Team:              t,
			LastLookEnabled:      ownEn,
			EffectiveEnabled:  eff,
			CanToggle:         canManageOrg,
			InheritedDisabled: !sub.Enabled,
		})
	}
	for _, sq := range squads {
		if !canManageOrg && !managedMap[sq.TeamID] {
			continue
		}
		tEn := teamEnabled(sq.TeamID)
		ownEn := squadEnabled(sq.ID)
		inh := !sub.Enabled || !tEn
		inhReason := ""
		if !sub.Enabled {
			inhReason = "Disabled for organization by org admin"
		} else if !tEn {
			inhReason = "Disabled for team " + sq.TeamName + " by org admin"
		}
		squadsOut = append(squadsOut, lastlookSquadSettingView{
			Squad:             sq,
			LastLookEnabled:      ownEn,
			EffectiveEnabled:  sub.Enabled && tEn && ownEn,
			CanToggle:         canManageOrg || managedMap[sq.TeamID],
			InheritedDisabled: inh,
			InheritedReason:   inhReason,
		})
	}
	return
}

func (s *Server) lastlookSettingsPage(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireMarketplacePrincipal(w, r, "/app/marketplace/lastlook/settings")
	if !ok {
		return
	}
	now := time.Now().UTC()
	subbar, subMap := s.buildMarketplaceSubbar(r.Context(), p, "lastlook_settings")
	lastlookSub, hasSub := subMap[tenant.PluginLastLook]
	if !hasSub || !lastlookSub.Active(now) {
		if wantsJSON(r) {
			writeErr(w, http.StatusPaymentRequired, "subscribe to LastLook in Session Marketplace to configure settings")
			return
		}
		http.Redirect(w, r, "/app/marketplace/catalog", http.StatusFound)
		return
	}

	teamsView, squadsView, canManageOrg, isTeamAdmin, _ := s.buildLastLookScopeViews(r.Context(), p, lastlookSub)
	effMe, blockedReason := s.accounts.IsPluginEnabledForUser(r.Context(), p.OrgID, tenant.PluginLastLook, p.Email, now)

	if wantsJSON(r) {
		effDepth := lastlookSub.EffectiveAnalysisDepth()
		writeJSON(w, http.StatusOK, map[string]any{
			"subscription":     lastlookSub,
			"org_enabled":      lastlookSub.Enabled,
			"trigger_mode":     lastlookSub.TriggerMode,
			"analysis_depth":   effDepth,
			"credit_cost":      tenant.PluginCreditCostForDepth(tenant.PluginLastLook, effDepth),
			"can_manage_org":   canManageOrg,
			"is_team_admin":    isTeamAdmin,
			"teams":            teamsView,
			"squads":           squadsView,
			"effective_for_me": effMe,
			"blocked_reason":   blockedReason,
		})
		return
	}

	org, _ := s.accounts.Org(r.Context(), p.OrgID)
	effDepth := lastlookSub.EffectiveAnalysisDepth()
	creditsRemaining := org.TotalAICreditsRemaining(now)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", accountPageCSP())
	compressHTML(w)
	if err := lastlookSettingsTmpl.Execute(w, map[string]any{
		"Org":                org,
		"PlanName":           s.effectivePlan(org).Name,
		"Subbar":             subbar,
		"CreditsRemaining":   creditsRemaining,
		"CreditsExtra":       org.ExtraAICredits(),
		"CreditsResetDate":   nextAICreditResetDate(now),
		"Sub":                lastlookSub,
		"TriggerModeLabel":   triggerModeLabel(lastlookSub.TriggerMode),
		"AnalysisDepth":      effDepth,
		"AnalysisDepthLabel": analysisDepthLabel(effDepth),
		"StandardCredits":    tenant.PluginCreditCost(tenant.PluginLastLook),
		"DeepCredits":        tenant.PluginCreditCostForDepth(tenant.PluginLastLook, tenant.AnalysisDepthDeep),
		"CanManageOrg":       canManageOrg,
		"IsTeamAdmin":        isTeamAdmin,
		"Teams":              teamsView,
		"Squads":             squadsView,
		"EffectiveForMe":     effMe,
		"BlockedReason":      blockedReason,
		"Notice":             marketplaceNoticeText(r.URL.Query().Get("sub")),
		"Header":             s.pageHeader(r, "plugins"),
	}); err != nil {
		log.Printf("lastlook settings page: %v", err)
	}
}

func (s *Server) populateListedSessionsLastLook(ctx context.Context, p tenant.Principal, sessions []listedSession, now time.Time) {
	if s == nil || s.accounts == nil || p.OrgID == "" || len(sessions) == 0 {
		return
	}
	lastlookSub, err := s.accounts.GetPluginSubscription(ctx, p.OrgID, tenant.PluginLastLook)
	if err != nil || !lastlookSub.Active(now) {
		return
	}
	sids := make([]string, len(sessions))
	for i := range sessions {
		sids[i] = sessions[i].SessionID
	}
	cMap := s.accounts.LastLookStatusMap(ctx, p, sids)
	callerAllowed := true
	if p.Email != "" && !s.accounts.CanManageAnyTeam(ctx, p.OrgID, p.Email) {
		callerAllowed, _ = s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, tenant.PluginLastLook, p.Email, now)
	}
	ownerCache := map[string]bool{}
	for i := range sessions {
		sid := sessions[i].SessionID
		owner := strings.ToLower(strings.TrimSpace(sessions[i].OwnerEmail))
		ownerEn, seen := ownerCache[owner]
		if !seen {
			ownerEn, _ = s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, tenant.PluginLastLook, owner, now)
			ownerCache[owner] = ownerEn
		}
		sessions[i].LastLookSubscribed = true
		sessions[i].LastLookEnabled = ownerEn && callerAllowed
		sessions[i].LastLookHref = "/app/marketplace/lastlook/" + url.PathEscape(sid)
		sessions[i].LastLookGenerateHref = "/app/marketplace/lastlook/" + url.PathEscape(sid) + "/generate"
		if doc, found := cMap[sid]; found {
			sessions[i].LastLookStatus = doc.Status
			sessions[i].LastLookVerdict = doc.Verdict
		}
	}
}

func (s *Server) populateListedStepsLastLook(ctx context.Context, p tenant.Principal, rows []listedStep, now time.Time) {
	if s == nil || s.accounts == nil || p.OrgID == "" || len(rows) == 0 {
		return
	}
	lastlookSub, err := s.accounts.GetPluginSubscription(ctx, p.OrgID, tenant.PluginLastLook)
	if err != nil || !lastlookSub.Active(now) {
		return
	}
	sids := make([]string, 0, len(rows))
	for i := range rows {
		csid := effectiveLastLookSessionID(rows[i].SessionID, rows[i].ID)
		rows[i].LastLookSessionID = csid
		if csid != "" {
			sids = append(sids, csid)
		}
	}
	cMap := s.accounts.LastLookStatusMap(ctx, p, sids)
	callerAllowed := true
	if p.Email != "" && !s.accounts.CanManageAnyTeam(ctx, p.OrgID, p.Email) {
		callerAllowed, _ = s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, tenant.PluginLastLook, p.Email, now)
	}
	ownerCache := map[string]bool{}
	for i := range rows {
		csid := rows[i].LastLookSessionID
		if csid == "" {
			continue
		}
		owner := strings.ToLower(strings.TrimSpace(rows[i].OwnerEmail))
		ownerEn, seen := ownerCache[owner]
		if !seen {
			ownerEn, _ = s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, tenant.PluginLastLook, owner, now)
			ownerCache[owner] = ownerEn
		}
		rows[i].LastLookSubscribed = true
		rows[i].LastLookEnabled = ownerEn && callerAllowed
		rows[i].LastLookHref = "/app/marketplace/lastlook/" + url.PathEscape(csid)
		if doc, found := cMap[csid]; found {
			rows[i].LastLookStatus = doc.Status
			rows[i].LastLookVerdict = doc.Verdict
		}
	}
}

type lastlookFeedItem struct {
	tenant.LastLookDocument
	Href           string
	ShareHref      string
	ShareURL       string
	SessionHref    string
	VerdictClass   string
	MustReadCount  int
	SkimCount      int
	RepoDisplay      string
	UpdatedDisplay   string
	CanManage        bool
	IsCreditLimitErr bool
}

type lastlookFilterState struct {
	View            string
	Query           string
	Visibility      string
	Discoverability string
	Author          string
}

func (f lastlookFilterState) Href() string {
	v := url.Values{}
	if f.View != "" {
		v.Set("view", f.View)
	}
	if f.Query != "" {
		v.Set("q", f.Query)
	}
	if f.Visibility != "" {
		v.Set("visibility", f.Visibility)
	}
	if f.Discoverability != "" {
		v.Set("discoverability", f.Discoverability)
	}
	if f.Author != "" {
		v.Set("author", f.Author)
	}
	if len(v) == 0 {
		return "/app/marketplace/lastlook"
	}
	return "/app/marketplace/lastlook?" + v.Encode()
}

func (f lastlookFilterState) WithView(v string) string {
	f.View = v
	if v == "mine" {
		f.Author = ""
	}
	return f.Href()
}

func (f lastlookFilterState) WithVisibility(vis string) string {
	if strings.EqualFold(f.Visibility, vis) {
		f.Visibility = ""
	} else {
		f.Visibility = vis
	}
	return f.Href()
}

func (f lastlookFilterState) WithDiscoverability(disc string) string {
	if strings.EqualFold(f.Discoverability, disc) {
		f.Discoverability = ""
	} else {
		f.Discoverability = disc
	}
	return f.Href()
}

func (f lastlookFilterState) WithoutQuery() string {
	f.Query = ""
	return f.Href()
}

func (f lastlookFilterState) WithoutAuthor() string {
	f.Author = ""
	if f.View == "shared" {
		f.View = "mine"
	}
	return f.Href()
}

func (f lastlookFilterState) HasActiveFilters() bool {
	return f.Query != "" || f.Visibility != "" || f.Discoverability != "" || f.Author != ""
}

func (f lastlookFilterState) Clear() string {
	nextView := f.View
	if nextView == "shared" || nextView == "" {
		nextView = "mine"
	}
	return (lastlookFilterState{View: nextView}).Href()
}

type unreviewedSessionCandidate struct {
	SessionID string
	Title     string
	RepoLabel string
	RunCount  int
	UpdatedAt string
}

func lastlookVerdictClass(verdict, status string) string {
	if status != tenant.LastLookStatusReady {
		if status == tenant.LastLookStatusFailed {
			return "is-blocked"
		}
		return "is-pending"
	}
	switch strings.ToLower(strings.TrimSpace(verdict)) {
	case "safe to merge":
		return "is-safe"
	case "blocked / failed":
		return "is-blocked"
	case "needs verification":
		return "is-warn"
	default:
		return "is-review"
	}
}

func lastlookSharePath(doc tenant.LastLookDocument) string {
	if strings.TrimSpace(doc.ShareID) != "" {
		return "/c/" + strings.TrimSpace(doc.ShareID)
	}
	return "/app/marketplace/lastlook/" + url.PathEscape(doc.SessionID)
}

func extractBranchQuery(rawPath string) string {
	idx := strings.Index(rawPath, "?")
	if idx < 0 {
		return ""
	}
	vals, err := url.ParseQuery(rawPath[idx+1:])
	if err != nil {
		return ""
	}
	b := contract.NormalizeBranch(vals.Get("branch"))
	if b == "" || b == "main" {
		return ""
	}
	return "?branch=" + url.QueryEscape(b)
}

func rewriteLastLookVisualProofURLs(doc tenant.LastLookDocument, sc *lastlook.StructuredLastLook) {
	if sc == nil || len(sc.VisualProof) == 0 {
		return
	}
	key := strings.TrimSpace(doc.ShareID)
	prefix := "/c/"
	if key == "" {
		key = url.PathEscape(doc.SessionID)
		prefix = "/app/marketplace/lastlook/"
	}
	if key == "" {
		return
	}
	for i := range sc.VisualProof {
		vp := &sc.VisualProof[i]
		if !contract.ValidRunID(vp.RunID) || vp.Seq < 1 {
			continue
		}
		bq := extractBranchQuery(vp.ThumbPath)
		if bq == "" {
			bq = extractBranchQuery(vp.FullPath)
		}
		vp.ThumbPath = fmt.Sprintf("%s%s/thumb/%s/%d%s", prefix, key, vp.RunID, vp.Seq, bq)
		vp.FullPath = fmt.Sprintf("%s%s/frames/%s/%d%s", prefix, key, vp.RunID, vp.Seq, bq)
	}
}

func lastlookDocAllowsFrame(sectionsJSON, runID string, seq int) bool {
	if !contract.ValidRunID(runID) || seq < 1 {
		return false
	}
	var sc lastlook.StructuredLastLook
	if err := json.Unmarshal([]byte(sectionsJSON), &sc); err != nil {
		return false
	}
	for _, vp := range sc.VisualProof {
		if vp.RunID == runID && vp.Seq == seq {
			return true
		}
	}
	return false
}

func (s *Server) lastlookFeedPage(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireMarketplacePrincipal(w, r, "/app/marketplace/lastlook")
	if !ok {
		return
	}
	now := time.Now().UTC()
	subbar, subMap := s.buildMarketplaceSubbar(r.Context(), p, tenant.PluginLastLook)
	lastlookSub, hasSub := subMap[tenant.PluginLastLook]
	if !hasSub || !lastlookSub.Active(now) {
		if wantsJSON(r) {
			writeErr(w, http.StatusPaymentRequired, "subscribe to LastLook in Session Marketplace to access this plugin")
			return
		}
		http.Redirect(w, r, "/app/marketplace/catalog", http.StatusFound)
		return
	}

	// Schedule a non-blocking org session check (synchronous single-org only in local tests).
	if s.mpEngine != nil {
		s.mpEngine.TriggerOrgScan(r.Context(), p.OrgID)
	}

	q := r.URL.Query()
	author := strings.TrimSpace(q.Get("author"))
	view := strings.ToLower(strings.TrimSpace(q.Get("view")))
	switch view {
	case "squad", "team", "org", "mine":
	default:
		if author != "" && !strings.EqualFold(author, strings.TrimSpace(p.Email)) {
			view = "shared"
		} else {
			view = "mine"
		}
	}
	query := strings.TrimSpace(q.Get("q"))
	visibility := normalizeStepVisibilityFilter(q.Get("visibility"))
	discoverability := normalizeStepDiscoverabilityFilter(q.Get("discoverability"))
	isJSON := wantsJSON(r)
	wantCandidates := view == "mine" && query == "" && visibility == "" && discoverability == "" && author == ""

	var docs []tenant.LastLookDocument
	extras, err := s.fetchPluginFeedConcurrent(r.Context(), p, billing.PluginLastLook, wantCandidates, !isJSON, func() error {
		var lerr error
		docs, lerr = s.accounts.ListLastLookDocuments(r.Context(), p, tenant.LastLookFilter{
			View:            view,
			Query:           query,
			Visibility:      visibility,
			Discoverability: discoverability,
			Author:          author,
			Limit:           80,
			SummaryOnly:     !isJSON,
		})
		return lerr
	})
	if err != nil {
		s.failPage(w, r, err)
		return
	}

	callerEmail := strings.ToLower(strings.TrimSpace(p.Email))
	canManageOrg := subbar.CanManageOrg
	baseURL := strings.TrimRight(s.base(r), "/")

	items := make([]lastlookFeedItem, 0, len(docs))
	docSessionSet := make(map[string]bool, len(docs))
	for i := range docs {
		docs[i] = s.failStalePendingLastLookDoc(r.Context(), docs[i], now)
		d := docs[i]
		docSessionSet[d.SessionID] = true
		var triage []lastlook.DiffTriageItem
		_ = json.Unmarshal([]byte(d.DiffTriage), &triage)
		mustCnt, skimCnt := 0, 0
		for _, ti := range triage {
			if ti.Tier == lastlook.TierMustRead {
				mustCnt++
			} else if ti.Tier == lastlook.TierSkim {
				skimCnt++
			}
		}
		shPath := lastlookSharePath(d)
		isCreditErr := d.Status == tenant.LastLookStatusFailed && isAICreditLimitError(d.ErrorMessage)
		vClass := lastlookVerdictClass(d.Verdict, d.Status)
		if isCreditErr {
			vClass = "is-credits"
		}
		items = append(items, lastlookFeedItem{
			LastLookDocument:    d,
			Href:             "/app/marketplace/lastlook/" + url.PathEscape(d.SessionID),
			ShareHref:        shPath,
			ShareURL:         baseURL + shPath,
			SessionHref:      tenant.SessionHrefForID(d.SessionID),
			VerdictClass:     vClass,
			MustReadCount:    mustCnt,
			SkimCount:        skimCnt,
			RepoDisplay:      formatRepoBranch(d.GitRepo, d.GitBranch),
			UpdatedDisplay:   formatShortDate(d.UpdatedAt),
			CanManage:        callerEmail != "" && (strings.EqualFold(callerEmail, d.OwnerEmail) || canManageOrg),
			IsCreditLimitErr: isCreditErr,
		})
	}

	var candidates []unreviewedSessionCandidate
	if wantCandidates {
		candidates = buildUnreviewedCandidates(extras.sessionGroups, docSessionSet)
	}

	if isJSON {
		writeJSON(w, http.StatusOK, map[string]any{
			"subscription":    lastlookSub,
			"view":            view,
			"visibility":      visibility,
			"discoverability": discoverability,
			"documents":       docs,
			"candidates":      candidates,
		})
		return
	}

	authors := extras.authors
	filter := lastlookFilterState{
		View:            view,
		Query:           query,
		Visibility:      visibility,
		Discoverability: discoverability,
		Author:          author,
	}

	org := extras.org
	creditsRemaining := org.TotalAICreditsRemaining(now)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", accountPageCSP())
	compressHTML(w)
	if err := lastlookFeedTmpl.Execute(w, map[string]any{
		"Org":              org,
		"PlanName":         s.effectivePlan(org).Name,
		"Subbar":           subbar,
		"CreditsRemaining": creditsRemaining,
		"CreditsExtra":     org.ExtraAICredits(),
		"CreditsResetDate": nextAICreditResetDate(now),
		"View":             view,
		"Query":            query,
		"Visibility":       visibility,
		"Discoverability":  discoverability,
		"Author":           author,
		"Authors":          authors,
		"Filter":           filter,
		"Items":            items,
		"Candidates":       candidates,
		"Notice":           marketplaceNoticeText(q.Get("sub")),
		"Header":           s.pageHeader(r, "plugins"),
	}); err != nil {
		log.Printf("lastlook feed page: %v", err)
	}
}

const (
	defaultLastLookStalePendingTimeout = 5 * time.Minute
	lastlookStalePendingReason         = "LastLook synthesis timed out before completing — click Regenerate to try again."
)

func (s *Server) effectiveLastLookStaleTimeout() time.Duration {
	if s != nil && s.lastlookStaleTimeout > 0 {
		return s.lastlookStaleTimeout
	}
	return defaultLastLookStalePendingTimeout
}

func (s *Server) failStalePendingLastLookDoc(ctx context.Context, doc tenant.LastLookDocument, now time.Time) tenant.LastLookDocument {
	if s == nil || s.accounts == nil || doc.OrgID == "" || doc.SessionID == "" {
		return doc
	}
	if doc.Status != tenant.LastLookStatusQueued && doc.Status != tenant.LastLookStatusProcessing {
		return doc
	}
	timeout := s.effectiveLastLookStaleTimeout()
	var updatedAt time.Time
	if doc.UpdatedUnix > 0 {
		updatedAt = time.Unix(0, doc.UpdatedUnix).UTC()
	} else if doc.UpdatedAt != "" {
		if t, ok := contract.ParseStepTime(doc.UpdatedAt); ok {
			updatedAt = t.UTC()
		}
	}
	if !updatedAt.IsZero() && now.Sub(updatedAt) < timeout {
		return doc
	}
	staleBefore := now.Add(-timeout).UnixNano()
	updated, err := s.accounts.MarkStaleLastLookFailed(ctx, doc.OrgID, doc.SessionID, staleBefore, lastlookStalePendingReason)
	if err != nil {
		log.Printf("lastlook mark stale %s failed (org=%s session=%s): %v", doc.Status, doc.OrgID, doc.SessionID, err)
		return doc
	}
	if updated {
		age := time.Duration(0)
		if !updatedAt.IsZero() {
			age = now.Sub(updatedAt).Round(time.Second)
		}
		log.Printf("lastlook read marked stale %s doc failed (org=%s session=%s age=%s)", doc.Status, doc.OrgID, doc.SessionID, age)
		s.notifyLive(doc.OrgID, "lastlook_failed", doc.SessionID)
		doc.Status = tenant.LastLookStatusFailed
		doc.ErrorMessage = lastlookStalePendingReason
		doc.UpdatedAt = now.Format(time.RFC3339Nano)
		doc.UpdatedUnix = now.UnixNano()
	}
	return doc
}

func (s *Server) resolveLastLookDocumentForRead(w http.ResponseWriter, r *http.Request, id string, isHTML bool) (doc tenant.LastLookDocument, p tenant.Principal, hasPrincipal bool, sameOrgSub bool, ok bool) {
	if s.checkDisabledSession(w, r) {
		return tenant.LastLookDocument{}, tenant.Principal{}, false, false, false
	}
	id = strings.TrimSpace(id)
	if id == "" || len(id) > 128 {
		http.NotFound(w, r)
		return tenant.LastLookDocument{}, tenant.Principal{}, false, false, false
	}

	now := time.Now().UTC()
	p, hasPrincipal = s.optionalPrincipal(r)
	if hasPrincipal && !p.Session && !p.Has(tenant.ScopeRead) {
		hasPrincipal = false
		p = tenant.Principal{}
	}

	if hasPrincipal && p.OrgID != "" {
		got, err := s.accounts.GetLastLookDocument(r.Context(), p, id)
		if err == nil {
			sub, serr := s.accounts.GetPluginSubscription(r.Context(), got.OrgID, tenant.PluginLastLook)
			subActive := serr == nil && sub.Active(now)
			if !subActive && got.Visibility != contract.VisPublic && !tenant.IsExternalSessionID(got.SessionID) {
				if isHTML && !wantsJSON(r) {
					http.Redirect(w, r, "/app/marketplace/catalog", http.StatusFound)
				} else {
					writeErr(w, http.StatusPaymentRequired, "subscribe to LastLook in Session Marketplace")
				}
				return tenant.LastLookDocument{}, tenant.Principal{}, false, false, false
			}
			got = s.failStalePendingLastLookDoc(r.Context(), got, now)
			return got, p, true, subActive, true
		}
		if errors.Is(err, tenant.ErrForbidden) {
			if !isHTML || wantsJSON(r) {
				writeErr(w, http.StatusForbidden, "forbidden")
			} else {
				s.writeGate(w, r, http.StatusForbidden, "This LastLook is not shared with you")
			}
			return tenant.LastLookDocument{}, tenant.Principal{}, false, false, false
		}
	}

	if pubDoc, perr := s.accounts.GetPublicLastLookDocument(r.Context(), id); perr == nil {
		sameOrg := false
		if hasPrincipal && p.OrgID == pubDoc.OrgID {
			if sub, serr := s.accounts.GetPluginSubscription(r.Context(), pubDoc.OrgID, tenant.PluginLastLook); serr == nil && sub.Active(now) {
				sameOrg = true
			}
		}
		pubDoc = s.failStalePendingLastLookDoc(r.Context(), pubDoc, now)
		return pubDoc, p, hasPrincipal, sameOrg, true
	}

	if !hasPrincipal {
		if s.sessionEmail(r) != "" {
			if !isHTML || wantsJSON(r) {
				writeErr(w, http.StatusForbidden, "forbidden")
			} else {
				s.writeGate(w, r, http.StatusForbidden, "This LastLook is not shared with you")
			}
			return tenant.LastLookDocument{}, tenant.Principal{}, false, false, false
		}
		if isHTML && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			if s.beginBrowserLogin(w, r, accountReturnPath(r, r.URL.Path)) {
				return tenant.LastLookDocument{}, tenant.Principal{}, false, false, false
			}
			s.writeGate(w, r, http.StatusUnauthorized, "Sign in to view this LastLook")
			return tenant.LastLookDocument{}, tenant.Principal{}, false, false, false
		}
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return tenant.LastLookDocument{}, tenant.Principal{}, false, false, false
	}

	sub, serr := s.accounts.GetPluginSubscription(r.Context(), p.OrgID, tenant.PluginLastLook)
	if serr != nil || !sub.Active(now) {
		if isHTML && !wantsJSON(r) {
			http.Redirect(w, r, "/app/marketplace/catalog", http.StatusFound)
		} else {
			writeErr(w, http.StatusPaymentRequired, "subscribe to LastLook in Session Marketplace")
		}
		return tenant.LastLookDocument{}, tenant.Principal{}, false, false, false
	}
	if s.accounts.LastLookDocExistsInOrg(r.Context(), p.OrgID, id) {
		if !isHTML || wantsJSON(r) {
			writeErr(w, http.StatusForbidden, "forbidden")
		} else {
			s.writeGate(w, r, http.StatusForbidden, "This LastLook is not shared with you")
		}
		return tenant.LastLookDocument{}, tenant.Principal{}, false, false, false
	}
	// If this is a reserved deterministic LastLook link (e.g. clicked from a PR badge
	// before LastLook synthesis finished), lazily queue LastLook on demand instead of 404.
	if lazyDoc, quotaMsg, lazyOK := s.tryLazyQueueLastLookForRead(r.Context(), p, id, now); lazyOK {
		return lazyDoc, p, true, true, true
	} else if quotaMsg != "" {
		s.writePluginQuotaExceeded(w, r, tenant.PluginLastLook, quotaMsg)
		return tenant.LastLookDocument{}, tenant.Principal{}, false, false, false
	}
	http.NotFound(w, r)
	return tenant.LastLookDocument{}, tenant.Principal{}, false, false, false
}

func (s *Server) tryLazyQueueLastLookForRead(ctx context.Context, p tenant.Principal, id string, now time.Time) (tenant.LastLookDocument, string, bool) {
	if s == nil || s.accounts == nil || p.OrgID == "" || id == "" {
		return tenant.LastLookDocument{}, "", false
	}
	sessionID := ""
	shareID := ""
	if link, err := s.accounts.LookupLastLookLink(ctx, id); err == nil && link.OrgID == p.OrgID && link.SessionID != "" {
		sessionID = link.SessionID
		shareID = link.ShareID
	} else {
		sessionID = effectiveLastLookSessionID(id, "")
	}
	if sessionID == "" {
		return tenant.LastLookDocument{}, "", false
	}
	runs, err := s.accounts.AllSessionRunsForOrg(ctx, p.OrgID, sessionID)
	if err != nil || len(runs) == 0 {
		return tenant.LastLookDocument{}, "", false
	}
	canView := false
	for _, rm := range runs {
		if s.accounts.CanViewPromptChain(ctx, p, rm) {
			canView = true
			break
		}
	}
	if !canView {
		return tenant.LastLookDocument{}, "", false
	}
	grouped := tenant.GroupRunsIntoSessions(runs)
	if len(grouped) == 0 {
		return tenant.LastLookDocument{}, "", false
	}
	sg := grouped[0]
	for _, g := range grouped {
		if g.SessionID == sessionID {
			sg = g
			break
		}
	}
	if allowed, _ := s.checkLastLookRequestAllowed(ctx, p, sg.OwnerEmail, now); !allowed {
		return tenant.LastLookDocument{}, "", false
	}
	effectiveDepth := tenant.AnalysisDepthStandard
	if sub, serr := s.accounts.GetPluginSubscription(ctx, p.OrgID, tenant.PluginLastLook); serr == nil {
		effectiveDepth = sub.EffectiveAnalysisDepth()
	}
	if okCredits, creditMsg := s.checkOrgAICreditsForDepth(ctx, p.OrgID, tenant.PluginLastLook, effectiveDepth, now); !okCredits {
		return tenant.LastLookDocument{}, creditMsg, false
	}
	if shareID == "" {
		shareID, _ = s.accounts.EnsureLastLookLink(ctx, p.OrgID, sessionID)
	}
	_ = s.accounts.UpsertLastLookDocument(ctx, tenant.LastLookDocument{
		OrgID:           p.OrgID,
		SessionID:       sessionID,
		ShareID:         shareID,
		Status:          tenant.LastLookStatusQueued,
		Title:           sg.Title,
		OwnerEmail:      sg.OwnerEmail,
		Visibility:      sg.Visibility,
		Discoverability: sg.Discoverability,
		GitRepo:         sg.GitRepo,
		GitBranch:       sg.GitBranch,
		Harness:         sg.Harness,
		ModelName:       sg.Model,
		RunCount:        len(runs),
	})
	s.notifyLive(p.OrgID, "lastlook_queued", sessionID)
	if s.mpEngine != nil {
		if _, dispatched, derr := s.mpEngine.DispatchSessionNow(ctx, p.OrgID, sessionID, marketplace.TriggerOnDemand, tenant.PluginLastLook, true); derr != nil || !dispatched {
			msg := "LastLook synthesis could not be dispatched."
			if derr != nil {
				log.Printf("lastlook lazy-queue dispatch (%s/%s): %v", p.OrgID, sessionID, derr)
				msg = "Failed to dispatch LastLook synthesis: " + derr.Error()
			} else {
				log.Printf("lastlook lazy-queue dispatch skipped (%s/%s): session was not published", p.OrgID, sessionID)
			}
			_, _ = s.accounts.MarkQueuedLastLookFailed(ctx, p.OrgID, sessionID, msg)
			s.notifyLive(p.OrgID, "lastlook_failed", sessionID)
		}
	}
	if doc, derr := s.accounts.GetLastLookDocument(ctx, p, sessionID); derr == nil {
		return doc, "", true
	}
	return tenant.LastLookDocument{}, "", false
}

func (s *Server) lastlookDocPage(w http.ResponseWriter, r *http.Request) {
	raw := strings.TrimSpace(r.PathValue("id"))
	format := "html"
	id := raw
	switch {
	case strings.HasSuffix(raw, ".json"):
		format = "json"
		id = strings.TrimSuffix(raw, ".json")
	case strings.HasSuffix(raw, ".md"):
		format = "md"
		id = strings.TrimSuffix(raw, ".md")
	case wantsJSON(r):
		format = "json"
	}

	doc, p, hasPrincipal, sameOrgSub, ok := s.resolveLastLookDocumentForRead(w, r, id, format == "html")
	if !ok {
		return
	}

	var sc lastlook.StructuredLastLook
	_ = json.Unmarshal([]byte(doc.SectionsJSON), &sc)
	rewriteLastLookVisualProofURLs(doc, &sc)
	diagramSVG := template.HTML(lastlook.RenderDiagramSVG(sc.Diagram))

	inSameOrg := hasPrincipal && p.OrgID != "" && p.OrgID == doc.OrgID
	canManage := inSameOrg && p.Email != "" && (strings.EqualFold(p.Email, doc.OwnerEmail) || s.accounts.CanManageOrg(r.Context(), doc.OrgID, p.Email))
	if inSameOrg && p.KeyID != "" && !p.Session && p.Email == "" && p.Has(tenant.ScopeWrite) {
		canManage = true
	}

	shPath := lastlookSharePath(doc)
	shareURL := strings.TrimRight(s.base(r), "/") + shPath
	collab, hyd := s.collabForLastLook(r, p, hasPrincipal, inSameOrg, doc)

	switch format {
	case "json":
		writeJSON(w, http.StatusOK, map[string]any{
			"document":        doc,
			"structured":      sc,
			"share_url":       shareURL,
			"can_manage":      canManage,
			"tasks":           hyd.Tasks,
			"open_task_count":   hyd.OpenTaskCount,
			"done_task_count":   hyd.DoneTaskCount,
			"comments":          hyd.Comments,
			"media_annotations": hyd.MediaAnnotations,
		})
		return
	case "md":
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, doc.Markdown)
		return
	}

	now := time.Now().UTC()
	var subbar marketplaceSubbarData
	var org tenant.Org
	planName := ""
	headerSection := ""
	if inSameOrg {
		org, _ = s.accounts.Org(r.Context(), p.OrgID)
		planName = s.effectivePlan(org).Name
	}
	if inSameOrg && sameOrgSub {
		subbar, _ = s.buildMarketplaceSubbar(r.Context(), p, tenant.PluginLastLook)
		headerSection = "plugins"
	}

	defaultDepth := tenant.AnalysisDepthStandard
	if subbar.CurrentPlugin != nil {
		defaultDepth = subbar.CurrentPlugin.EffectiveAnalysisDepth()
	}
	altDepth := tenant.AnalysisDepthDeep
	if defaultDepth == tenant.AnalysisDepthDeep {
		altDepth = tenant.AnalysisDepthStandard
	}
	defaultDepthCredits := tenant.PluginCreditCostForDepth(tenant.PluginLastLook, defaultDepth)
	if defaultDepthCredits <= 0 {
		defaultDepthCredits = 1
	}
	stdCredits := tenant.PluginCreditCost(tenant.PluginLastLook)
	if stdCredits <= 0 {
		stdCredits = 1
	}
	creditsUsed := org.EffectiveAICreditsUsed(now)
	creditsLimit := org.PlanAICreditLimit()
	creditsExtra := org.ExtraAICredits()
	creditsUnlimited := creditsLimit == 0
	creditsRemaining := 0
	creditsPct := 0
	if !creditsUnlimited {
		creditsRemaining = org.TotalAICreditsRemaining(now)
		if creditsLimit > 0 {
			creditsPct = (creditsUsed * 100) / creditsLimit
			if creditsPct > 100 {
				creditsPct = 100
			}
		}
	}
	isCreditLimitErr := doc.Status == tenant.LastLookStatusFailed && isAICreditLimitError(doc.ErrorMessage)
	stillOutOfCredits := inSameOrg && !creditsUnlimited && creditsRemaining < defaultDepthCredits
	canFallbackStandard := stillOutOfCredits && defaultDepth == tenant.AnalysisDepthDeep && creditsRemaining >= stdCredits && stdCredits > 0
	verdictClass := lastlookVerdictClass(doc.Verdict, doc.Status)
	if isCreditLimitErr {
		verdictClass = "is-credits"
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", accountPageCSP())
	compressHTML(w)
	if err := lastlookDocTmpl.Execute(w, map[string]any{
		"SEOHead":             buildPluginDocSEO(w, doc.Visibility, doc.Title, "LastLook", nonEmptyStr(sc.VerdictReason, doc.Verdict), shareURL),
		"Org":                 org,
		"PlanName":            planName,
		"ShowSubbar":          inSameOrg && sameOrgSub,
		"InSameOrg":           inSameOrg,
		"CanManage":           canManage,
		"Subbar":              subbar,
		"Collab":              collab,
		"Doc":                 doc,
		"DocIsDeep":           s.isDeepVertexModel(doc.VertexModel),
		"DefaultDepth":        defaultDepth,
		"DefaultDepthCredits": defaultDepthCredits,
		"DefaultDepthLabel":   formatCreditCost(defaultDepthCredits),
		"StandardCredits":     stdCredits,
		"AltDepth":            altDepth,
		"AltDepthCredits":     tenant.PluginCreditCostForDepth(tenant.PluginLastLook, altDepth),
		"IsCreditLimitErr":    isCreditLimitErr,
		"StillOutOfCredits":   stillOutOfCredits,
		"CanFallbackStandard": canFallbackStandard,
		"CreditsUsed":         creditsUsed,
		"CreditsLimit":        creditsLimit,
		"CreditsExtra":        creditsExtra,
		"CreditsRemaining":    creditsRemaining,
		"CreditsPct":          creditsPct,
		"CreditsUnlimited":    creditsUnlimited,
		"CreditsResetDate":    nextAICreditResetDate(now),
		"SC":                  sc,
		"DiagramSVG":          diagramSVG,
		"VerdictClass":        verdictClass,
		"RepoDisplay":         formatRepoBranch(doc.GitRepo, doc.GitBranch),
		"ShareURL":            shareURL,
		"SessionHref":         tenant.SessionHrefForID(doc.SessionID),
		"GenerateHref":        "/app/marketplace/lastlook/" + url.PathEscape(doc.SessionID) + "/generate",
		"Header":              s.publicPluginHeader(r, headerSection, tenant.PluginLastLook, doc.OrgID, doc.SessionID, doc.Visibility),
	}); err != nil {
		log.Printf("lastlook doc page: %v", err)
	}
}

func (s *Server) patchLastLookDoc(w http.ResponseWriter, r *http.Request) {
	if s.checkDisabledSession(w, r) {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" || len(id) > 128 {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	email := s.uiEmail(r)
	p, ok := s.optionalPrincipal(r)
	if email == "" && !ok {
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return
	}
	if !ok || (!p.Session && !p.Has(tenant.ScopeWrite)) {
		writeErr(w, http.StatusForbidden, "forbidden")
		return
	}
	if p.Session && !sameSiteLogout(r) {
		writeErr(w, http.StatusForbidden, "cross-site request blocked")
		return
	}
	var body struct {
		Visibility      string `json:"visibility"`
		Discoverability string `json:"discoverability"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<12)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	body.Visibility = strings.ToLower(strings.TrimSpace(body.Visibility))
	body.Discoverability = strings.ToLower(strings.TrimSpace(body.Discoverability))
	if body.Visibility == "" && body.Discoverability == "" {
		writeErr(w, http.StatusBadRequest, "visibility or discoverability is required")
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

	updated, err := s.accounts.SetLastLookAccess(r.Context(), p, id, body.Visibility, body.Discoverability, body.Visibility != "", body.Discoverability != "")
	if err != nil {
		switch {
		case errors.Is(err, tenant.ErrScope):
			writeErr(w, http.StatusBadRequest, "discoverability cannot exceed visibility")
		case errors.Is(err, tenant.ErrForbidden):
			writeErr(w, http.StatusForbidden, "forbidden")
		case errors.Is(err, tenant.ErrNotFound):
			writeErr(w, http.StatusNotFound, "not found")
		default:
			s.fail(w, err)
		}
		return
	}

	s.notifyLive(p.OrgID, "lastlook_updated", updated.SessionID)
	shPath := lastlookSharePath(updated)
	baseURL := strings.TrimRight(s.base(r), "/")
	writeJSON(w, http.StatusOK, map[string]any{
		"session_id":      updated.SessionID,
		"share_id":        updated.ShareID,
		"lastlook_url":       baseURL + "/app/marketplace/lastlook/" + url.PathEscape(updated.SessionID),
		"share_url":       baseURL + shPath,
		"visibility":      updated.Visibility,
		"discoverability": updated.Discoverability,
	})
}

func (s *Server) lastlookDocThumb(w http.ResponseWriter, r *http.Request) {
	doc, _, _, _, ok := s.resolveLastLookDocumentForRead(w, r, r.PathValue("id"), false)
	if !ok {
		return
	}
	runID := strings.TrimSpace(r.PathValue("run"))
	seq, err := strconv.Atoi(r.PathValue("seq"))
	if err != nil || seq < 1 || seq > contract.MaxSeq || !lastlookDocAllowsFrame(doc.SectionsJSON, runID, seq) {
		http.NotFound(w, r)
		return
	}
	if tenant.IsExternalSessionID(doc.SessionID) && !s.isExternalRunStillPublic(r.Context(), runID) {
		http.NotFound(w, r)
		return
	}
	body, mimeType, err := s.ensureFrameThumb(r.Context(), runID, r.URL.Query().Get("branch"), seq)
	if err != nil {
		if errors.Is(err, errNotFound) {
			http.NotFound(w, r)
			return
		}
		s.fail(w, err)
		return
	}
	if mimeType == "" {
		mimeType = contract.ThumbContentType
	}
	w.Header().Set("Content-Type", mimeType)
	w.Header().Set("Cache-Control", "private, max-age=300")
	_, _ = w.Write(body)
}

func (s *Server) lastlookDocFrame(w http.ResponseWriter, r *http.Request) {
	doc, _, _, _, ok := s.resolveLastLookDocumentForRead(w, r, r.PathValue("id"), false)
	if !ok {
		return
	}
	runID := strings.TrimSpace(r.PathValue("run"))
	seq, err := strconv.Atoi(r.PathValue("seq"))
	if err != nil || seq < 1 || seq > contract.MaxSeq || !lastlookDocAllowsFrame(doc.SectionsJSON, runID, seq) {
		http.NotFound(w, r)
		return
	}
	if tenant.IsExternalSessionID(doc.SessionID) && !s.isExternalRunStillPublic(r.Context(), runID) {
		http.NotFound(w, r)
		return
	}
	rc, err := s.openFrameResolved(r.Context(), runID, r.URL.Query().Get("branch"), seq)
	if err != nil {
		if errors.Is(err, errNotFound) {
			http.NotFound(w, r)
			return
		}
		s.fail(w, err)
		return
	}
	defer rc.Close()
	w.Header().Set("Content-Type", contract.ImageContentType)
	w.Header().Set("Cache-Control", "private, max-age=300")
	_, _ = io.Copy(w, rc)
}

func isAICreditLimitError(msg string) bool {
	low := strings.ToLower(strings.TrimSpace(msg))
	if low == "" {
		return false
	}
	return strings.Contains(low, "ai credit") ||
		strings.Contains(low, "out of credits") ||
		strings.Contains(low, "credit limit") ||
		strings.Contains(low, "credit cap")
}

func nextAICreditResetDate(now time.Time) string {
	u := now.UTC()
	next := time.Date(u.Year(), u.Month()+1, 1, 0, 0, 0, 0, time.UTC)
	return next.Format("January 2, 2006")
}

func formatCreditCost(cost int) string {
	if cost <= 1 {
		return "1 AI credit"
	}
	return fmt.Sprintf("%d AI credits", cost)
}

func (s *Server) checkOrgAICredits(ctx context.Context, orgID, pluginID string, now time.Time) (bool, string) {
	return s.checkOrgAICreditsForDepth(ctx, orgID, pluginID, tenant.AnalysisDepthStandard, now)
}

func (s *Server) checkOrgAICreditsForDepth(ctx context.Context, orgID, pluginID, depth string, now time.Time) (bool, string) {
	if s == nil || s.accounts == nil {
		return true, ""
	}
	exhausted, used, limit, cost, err := s.accounts.CheckOrgAICreditsForDepth(ctx, orgID, pluginID, depth, now)
	if err != nil || !exhausted {
		return true, ""
	}
	remaining := limit - used
	if remaining < 0 {
		remaining = 0
	}
	if org, oerr := s.accounts.Org(ctx, orgID); oerr == nil {
		remaining = org.TotalAICreditsRemaining(now)
	}
	pluginName := "this plugin"
	if spec, ok := s.plugins.Resolve(pluginID); ok && strings.TrimSpace(spec.Name) != "" {
		pluginName = spec.Name
	}
	if strings.EqualFold(strings.TrimSpace(depth), tenant.AnalysisDepthDeep) {
		pluginName += " (Deep)"
	}
	resetDate := nextAICreditResetDate(now)
	if remaining == 0 {
		return false, fmt.Sprintf("Out of AI credits (%d / %d used this month; %s requires %s) — buy extra credits, upgrade your plan in Billing, or wait until %s (UTC).", used, limit, pluginName, formatCreditCost(cost), resetDate)
	}
	return false, fmt.Sprintf("Not enough AI credits (%d left; %d / %d used this month; %s requires %s) — buy extra credits, upgrade your plan in Billing, or wait until %s (UTC).", remaining, used, limit, pluginName, formatCreditCost(cost), resetDate)
}

func isHTMLPluginDocumentGET(r *http.Request) bool {
	if r == nil || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
		return false
	}
	if !wantsHTML(r) || wantsJSON(r) {
		return false
	}
	p := strings.ToLower(strings.TrimSpace(r.URL.Path))
	if strings.HasSuffix(p, ".json") || strings.HasSuffix(p, ".md") || strings.HasSuffix(p, ".svg") {
		return false
	}
	if strings.Contains(p, "/thumb/") || strings.Contains(p, "/frames/") {
		return false
	}
	return true
}

func parseRequestedAnalysisDepth(r *http.Request) string {
	if r == nil {
		return ""
	}
	if q := strings.TrimSpace(r.URL.Query().Get("analysis_depth")); q != "" {
		if d, ok := tenant.ValidAnalysisDepth(q); ok {
			return d
		}
	}
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if strings.Contains(ct, "json") && r.Body != nil {
		var body struct {
			AnalysisDepth string `json:"analysis_depth"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err == nil {
			if d, ok := tenant.ValidAnalysisDepth(body.AnalysisDepth); ok {
				return d
			}
		}
		return ""
	}
	if v := strings.TrimSpace(r.FormValue("analysis_depth")); v != "" {
		if d, ok := tenant.ValidAnalysisDepth(v); ok {
			return d
		}
	}
	return ""
}

func analysisDepthLabel(depth string) string {
	if strings.EqualFold(strings.TrimSpace(depth), tenant.AnalysisDepthDeep) {
		return "Deep"
	}
	return "Standard"
}

func (s *Server) isDeepVertexModel(vertexModel string) bool {
	vm := strings.ToLower(strings.TrimSpace(vertexModel))
	if vm == "" {
		return false
	}
	deep := strings.ToLower(strings.TrimSpace(s.vertexDeepModel))
	if deep == "" {
		deep = strings.ToLower(lastlook.DefaultDeepVertexModel)
	}
	return vm == deep || strings.HasPrefix(vm, deep+" ") || strings.HasPrefix(vm, deep+"-")
}

func (s *Server) writePluginQuotaExceeded(w http.ResponseWriter, r *http.Request, pluginID, msg string) {
	pid := strings.ToLower(strings.TrimSpace(pluginID))
	if isHTMLPluginDocumentGET(r) {
		s.renderPluginQuotaExceededPage(w, r, pid, msg)
		return
	}
	if wantsHTML(r) && !wantsJSON(r) {
		q := url.Values{}
		q.Set("sub", "quota_reached")
		if pid != "" {
			q.Set("plugin", pid)
		}
		if reqDepth := parseRequestedAnalysisDepth(r); reqDepth != "" {
			q.Set("depth", reqDepth)
		} else if strings.Contains(strings.ToLower(msg), "(deep)") {
			q.Set("depth", tenant.AnalysisDepthDeep)
		}
		http.Redirect(w, r, "/app/marketplace/catalog?"+q.Encode(), http.StatusSeeOther)
		return
	}
	if strings.TrimSpace(msg) == "" {
		msg = "Out of AI credits for this month — buy extra credits, upgrade your plan in Billing, or wait until the 1st of next month (UTC)."
	}
	writeErr(w, http.StatusPaymentRequired, msg)
}

func (s *Server) renderPluginQuotaExceededPage(w http.ResponseWriter, r *http.Request, pluginID, msg string) {
	now := time.Now().UTC()
	pid := strings.ToLower(strings.TrimSpace(pluginID))
	spec, _ := s.plugins.Resolve(pid)
	pluginName := nonEmptyStr(spec.Name, "AI Plugin")
	pluginTone := nonEmptyStr(spec.Tone, "review")
	pluginHref := "/app/marketplace"
	if pid != "" {
		pluginHref = "/app/marketplace/" + url.PathEscape(pid)
	}

	var (
		subbar              marketplaceSubbarData
		showSubbar          bool
		headerSection       string
		planName            = "Free"
		creditsUsed         int
		creditsLimit        = 20
		creditsExtra        int
		creditsRemaining    int
		creditsPct          = 100
		effectiveDepth      = tenant.AnalysisDepthStandard
		requiredCredits     = tenant.PluginCreditCost(pid)
		stdCredits          = tenant.PluginCreditCost(pid)
		sessionID           string
		sessionTitle        string
		repoDisplay         string
		sessionHref         string
		generateHref        string
		canFallbackStandard bool
	)
	if requiredCredits <= 0 {
		requiredCredits = 1
	}
	if stdCredits <= 0 {
		stdCredits = 1
	}

	p, hasPrincipal := s.optionalPrincipal(r)
	if hasPrincipal && p.OrgID != "" && s.accounts != nil {
		if org, oerr := s.accounts.Org(r.Context(), p.OrgID); oerr == nil {
			planName = s.effectivePlan(org).Name
			creditsUsed = org.EffectiveAICreditsUsed(now)
			creditsLimit = org.PlanAICreditLimit()
			creditsExtra = org.ExtraAICredits()
			creditsRemaining = org.TotalAICreditsRemaining(now)
			if creditsLimit > 0 {
				creditsPct = (creditsUsed * 100) / creditsLimit
				if creditsPct > 100 {
					creditsPct = 100
				}
			}
		}
		if sub, serr := s.accounts.GetPluginSubscription(r.Context(), p.OrgID, pid); serr == nil && sub.Active(now) {
			effectiveDepth = sub.EffectiveAnalysisDepth()
			if c := tenant.PluginCreditCostForDepth(pid, effectiveDepth); c > 0 {
				requiredCredits = c
			}
			subbar, _ = s.buildMarketplaceSubbar(r.Context(), p, pid)
			showSubbar = true
			headerSection = "plugins"
		}
		rawID := strings.TrimSpace(r.PathValue("id"))
		if rawID != "" {
			if pid == tenant.PluginLastLook {
				if link, lerr := s.accounts.LookupLastLookLink(r.Context(), rawID); lerr == nil && link.OrgID == p.OrgID && link.SessionID != "" {
					sessionID = link.SessionID
				} else {
					sessionID = effectiveLastLookSessionID(rawID, "")
				}
			} else if link, lerr := s.accounts.LookupPluginLink(r.Context(), pid, rawID); lerr == nil && link.OrgID == p.OrgID && link.SessionID != "" {
				sessionID = link.SessionID
			} else {
				sessionID = rawID
			}
		}
		if sessionID != "" {
			if runs, rerr := s.accounts.AllSessionRunsForOrg(r.Context(), p.OrgID, sessionID); rerr == nil && len(runs) > 0 {
				canView := false
				for _, rm := range runs {
					if s.accounts.CanViewPromptChain(r.Context(), p, rm) {
						canView = true
						break
					}
				}
				if canView {
					grouped := tenant.GroupRunsIntoSessions(runs)
					if len(grouped) > 0 {
						sg := grouped[0]
						for _, g := range grouped {
							if g.SessionID == sessionID {
								sg = g
								break
							}
						}
						sessionTitle = strings.TrimSpace(sg.Title)
						repoDisplay = formatRepoBranch(sg.GitRepo, sg.GitBranch)
						sessionHref = "/app/sessions/" + url.PathEscape(sessionID)
						if pid != "" {
							generateHref = "/app/marketplace/" + url.PathEscape(pid) + "/" + url.PathEscape(sessionID) + "/generate"
						}
					}
				} else {
					sessionID = ""
				}
			} else {
				sessionID = ""
			}
		}
		canFallbackStandard = effectiveDepth == tenant.AnalysisDepthDeep &&
			tenant.SupportsDeepAnalysis(pid) &&
			creditsRemaining >= stdCredits &&
			generateHref != ""
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", accountPageCSP())
	w.WriteHeader(http.StatusPaymentRequired)
	if err := pluginQuotaExceededTmpl.Execute(w, map[string]any{
		"Header":              s.pageHeader(r, headerSection),
		"ShowSubbar":          showSubbar,
		"Subbar":              subbar,
		"PlanName":            planName,
		"PluginID":            pid,
		"PluginName":          pluginName,
		"PluginTone":          pluginTone,
		"PluginIconSVG":       pluginIconSVG(pid),
		"PluginHref":          pluginHref,
		"Depth":               effectiveDepth,
		"RequiredCredits":     requiredCredits,
		"RequiredCreditLabel": formatCreditCost(requiredCredits),
		"StandardCredits":     stdCredits,
		"CreditsUsed":         creditsUsed,
		"CreditsLimit":        creditsLimit,
		"CreditsExtra":        creditsExtra,
		"CreditsRemaining":    creditsRemaining,
		"CreditsPct":          creditsPct,
		"ResetDate":           nextAICreditResetDate(now),
		"SessionID":           sessionID,
		"SessionTitle":        sessionTitle,
		"RepoDisplay":         repoDisplay,
		"SessionHref":         sessionHref,
		"GenerateHref":        generateHref,
		"CanFallbackStandard": canFallbackStandard,
		"BuyCreditsHref":      "/app/billing?next=" + url.QueryEscape(r.URL.RequestURI()) + "#extra-credits",
		"ErrorDetail":         strings.TrimSpace(msg),
	}); err != nil {
		log.Printf("plugin quota exceeded page: %v", err)
	}
}

func (s *Server) checkLastLookRequestAllowed(ctx context.Context, p tenant.Principal, ownerEmail string, now time.Time) (bool, string) {
	en, reason := s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, tenant.PluginLastLook, ownerEmail, now)
	if !en {
		return false, reason
	}
	if p.Email != "" && !strings.EqualFold(p.Email, ownerEmail) && !s.accounts.CanManageAnyTeam(ctx, p.OrgID, p.Email) {
		if callerEn, callerReason := s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, tenant.PluginLastLook, p.Email, now); !callerEn {
			return false, callerReason
		}
	}
	return true, ""
}

// lastlookRequestOnDemand handles POST /app/marketplace/lastlook/request from the Session UI and Run UI,
// immediately marking the LastLook brief as queued ("ready soon"), broadcasting a live widget update,
// and running synthesis asynchronously so live widgets update when ready.
func (s *Server) lastlookRequestOnDemand(w http.ResponseWriter, r *http.Request) {
	p, ok := s.optionalPrincipal(r)
	if !ok || (!p.Session && !p.Has(tenant.ScopeWrite)) {
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return
	}
	if p.Session && !sameSiteLogout(r) {
		writeErr(w, http.StatusForbidden, "cross-site request blocked")
		return
	}
	var sessionID, runID, reqDepth string
	if strings.Contains(strings.ToLower(r.Header.Get("Content-Type")), "json") {
		var body struct {
			SessionID     string `json:"session_id"`
			RunID         string `json:"run_id"`
			AnalysisDepth string `json:"analysis_depth"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body)
		sessionID = strings.TrimSpace(body.SessionID)
		runID = strings.TrimSpace(body.RunID)
		reqDepth = strings.TrimSpace(body.AnalysisDepth)
	} else {
		_ = r.ParseForm()
		sessionID = strings.TrimSpace(r.FormValue("session_id"))
		runID = strings.TrimSpace(r.FormValue("run_id"))
		reqDepth = strings.TrimSpace(r.FormValue("analysis_depth"))
	}
	if reqDepth == "" {
		reqDepth = strings.TrimSpace(r.URL.Query().Get("analysis_depth"))
	}
	if tenant.IsExternalSessionID(sessionID) {
		s.handleExternalPluginGenerate(w, r, p, tenant.PluginLastLook, sessionID)
		return
	}

	now := time.Now().UTC()
	sub, err := s.accounts.GetPluginSubscription(r.Context(), p.OrgID, tenant.PluginLastLook)
	if err != nil || !sub.Active(now) {
		if wantsHTML(r) {
			http.Redirect(w, r, "/app/marketplace/catalog", http.StatusSeeOther)
			return
		}
		writeErr(w, http.StatusPaymentRequired, "LastLook subscription required")
		return
	}
	effectiveDepth := tenant.ResolveAnalysisDepth(tenant.PluginLastLook, reqDepth, sub.EffectiveAnalysisDepth())
	if okCredits, creditMsg := s.checkOrgAICreditsForDepth(r.Context(), p.OrgID, tenant.PluginLastLook, effectiveDepth, now); !okCredits {
		s.writePluginQuotaExceeded(w, r, tenant.PluginLastLook, creditMsg)
		return
	}

	if sessionID == "" && runID != "" {
		rm, rerr := s.accounts.GetRun(r.Context(), p, runID)
		if rerr != nil {
			writeErr(w, http.StatusNotFound, "run not found")
			return
		}
		sessionID = effectiveLastLookSessionID(rm.SessionID, rm.ID)
	} else {
		sessionID = effectiveLastLookSessionID(sessionID, runID)
	}
	if sessionID == "" {
		writeErr(w, http.StatusBadRequest, "session_id or run_id is required")
		return
	}

	runs, err := s.accounts.SessionRuns(r.Context(), p, sessionID)
	if err != nil || len(runs) == 0 {
		writeErr(w, http.StatusNotFound, "session not found")
		return
	}
	grouped := tenant.GroupRunsIntoSessions(runs)
	var sg tenant.SessionGroup
	if len(grouped) > 0 {
		sg = grouped[0]
	}
	if allowed, reason := s.checkLastLookRequestAllowed(r.Context(), p, sg.OwnerEmail, now); !allowed {
		writeErr(w, http.StatusForbidden, reason)
		return
	}

	_ = s.accounts.UpsertLastLookDocument(r.Context(), tenant.LastLookDocument{
		OrgID:           p.OrgID,
		SessionID:       sessionID,
		Status:          tenant.LastLookStatusQueued,
		Title:           sg.Title,
		OwnerEmail:      sg.OwnerEmail,
		Visibility:      sg.Visibility,
		Discoverability: sg.Discoverability,
		GitRepo:         sg.GitRepo,
		GitBranch:       sg.GitBranch,
		Harness:         sg.Harness,
		ModelName:       sg.Model,
		RunCount:        len(runs),
	})
	s.notifyLive(p.OrgID, "lastlook_queued", sessionID)

	orgID := p.OrgID
	sidCopy := sessionID
	depthCopy := effectiveDepth
	go func() {
		// Brief beat so immediate live widget snapshots observe the "ready soon" queued state before synthesis completes.
		time.Sleep(120 * time.Millisecond)
		bgCtx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		if s.mpEngine != nil {
			if _, dispatched, derr := s.mpEngine.DispatchSessionWithDepth(bgCtx, orgID, sidCopy, marketplace.TriggerOnDemand, tenant.PluginLastLook, depthCopy, true); derr != nil || !dispatched {
				msg := "LastLook synthesis could not be dispatched."
				if derr != nil {
					log.Printf("lastlook on-demand dispatch (%s/%s): %v", orgID, sidCopy, derr)
					msg = "Failed to dispatch LastLook synthesis: " + derr.Error()
				} else {
					log.Printf("lastlook on-demand dispatch skipped (%s/%s): session was not published", orgID, sidCopy)
				}
				_, _ = s.accounts.MarkQueuedLastLookFailed(bgCtx, orgID, sidCopy, msg)
				s.notifyLive(orgID, "lastlook_failed", sidCopy)
			}
		}
	}()

	targetHref := "/app/marketplace/lastlook/" + url.PathEscape(sessionID)
	if wantsJSON(r) {
		writeJSON(w, http.StatusAccepted, map[string]any{
			"ok":         true,
			"session_id": sessionID,
			"status":     tenant.LastLookStatusQueued,
			"url":        targetHref,
			"message":    "LastLook requested — it will be ready soon. Live widgets will update automatically.",
		})
		return
	}
	http.Redirect(w, r, targetHref, http.StatusSeeOther)
}

func (s *Server) lastlookGenerateNow(w http.ResponseWriter, r *http.Request) {
	sessionID := strings.TrimSpace(r.PathValue("id"))
	p, ok := s.optionalPrincipal(r)
	if !ok || (!p.Session && !p.Has(tenant.ScopeWrite)) {
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return
	}
	if p.Session && !sameSiteLogout(r) {
		writeErr(w, http.StatusForbidden, "cross-site request blocked")
		return
	}
	if s.handleExternalPluginGenerate(w, r, p, tenant.PluginLastLook, sessionID) {
		return
	}
	now := time.Now().UTC()
	sub, err := s.accounts.GetPluginSubscription(r.Context(), p.OrgID, tenant.PluginLastLook)
	if err != nil || !sub.Active(now) {
		if wantsHTML(r) {
			http.Redirect(w, r, "/app/marketplace/catalog", http.StatusSeeOther)
			return
		}
		writeErr(w, http.StatusPaymentRequired, "LastLook subscription required")
		return
	}
	effectiveDepth := tenant.ResolveAnalysisDepth(tenant.PluginLastLook, parseRequestedAnalysisDepth(r), sub.EffectiveAnalysisDepth())
	if okCredits, creditMsg := s.checkOrgAICreditsForDepth(r.Context(), p.OrgID, tenant.PluginLastLook, effectiveDepth, now); !okCredits {
		s.writePluginQuotaExceeded(w, r, tenant.PluginLastLook, creditMsg)
		return
	}

	runs, err := s.accounts.SessionRuns(r.Context(), p, sessionID)
	if err != nil || len(runs) == 0 {
		writeErr(w, http.StatusNotFound, "session not found")
		return
	}
	grouped := tenant.GroupRunsIntoSessions(runs)
	var sg tenant.SessionGroup
	if len(grouped) > 0 {
		sg = grouped[0]
	}
	if allowed, reason := s.checkLastLookRequestAllowed(r.Context(), p, sg.OwnerEmail, now); !allowed {
		writeErr(w, http.StatusForbidden, reason)
		return
	}

	_ = s.accounts.UpsertLastLookDocument(r.Context(), tenant.LastLookDocument{
		OrgID:           p.OrgID,
		SessionID:       sessionID,
		Status:          tenant.LastLookStatusQueued,
		Title:           sg.Title,
		OwnerEmail:      sg.OwnerEmail,
		Visibility:      sg.Visibility,
		Discoverability: sg.Discoverability,
		GitRepo:         sg.GitRepo,
		GitBranch:       sg.GitBranch,
		Harness:         sg.Harness,
		ModelName:       sg.Model,
		RunCount:        len(runs),
	})
	s.notifyLive(p.OrgID, "lastlook_queued", sessionID)

	rev, dispatched, err := s.mpEngine.DispatchSessionWithDepth(r.Context(), p.OrgID, sessionID, marketplace.TriggerOnDemand, tenant.PluginLastLook, effectiveDepth, true)
	if err != nil {
		_, _ = s.accounts.MarkQueuedLastLookFailed(r.Context(), p.OrgID, sessionID, "Failed to dispatch LastLook synthesis: "+err.Error())
		s.notifyLive(p.OrgID, "lastlook_failed", sessionID)
		s.fail(w, err)
		return
	}
	if !dispatched {
		_, _ = s.accounts.MarkQueuedLastLookFailed(r.Context(), p.OrgID, sessionID, "LastLook synthesis could not be dispatched.")
		s.notifyLive(p.OrgID, "lastlook_failed", sessionID)
	}

	// Wait briefly (up to 2s) if the embedded worker finishes synthesis right away so browser
	// redirects land directly on the rendered LastLook brief without needing an extra refresh.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if doc, derr := s.accounts.GetLastLookDocument(r.Context(), p, sessionID); derr == nil {
			if (doc.Status == tenant.LastLookStatusReady && doc.SessionRevision >= rev) || doc.Status == tenant.LastLookStatusFailed {
				break
			}
		}
		time.Sleep(40 * time.Millisecond)
	}

	targetHref := "/app/marketplace/lastlook/" + url.PathEscape(sessionID)
	if wantsJSON(r) {
		doc, _ := s.accounts.GetLastLookDocument(r.Context(), p, sessionID)
		writeJSON(w, http.StatusAccepted, map[string]any{
			"session_id": sessionID,
			"revision":   rev,
			"status":     doc.Status,
			"url":        targetHref,
		})
		return
	}
	http.Redirect(w, r, targetHref, http.StatusSeeOther)
}

func nonEmptyStr(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return strings.TrimSpace(a)
	}
	return b
}

func formatDiffHTML(hunk string) template.HTML {
	var b strings.Builder
	for _, line := range strings.Split(hunk, "\n") {
		esc := html.EscapeString(line)
		switch {
		case strings.HasPrefix(line, "--- ") || strings.HasPrefix(line, "+++ "):
			b.WriteString(`<span class="lastlook-diff-hdr">` + esc + "</span>\n")
		case strings.HasPrefix(line, "@@"):
			b.WriteString(`<span class="lastlook-diff-hunk">` + esc + "</span>\n")
		case strings.HasPrefix(line, "+"):
			b.WriteString(`<span class="lastlook-diff-add">` + esc + "</span>\n")
		case strings.HasPrefix(line, "-"):
			b.WriteString(`<span class="lastlook-diff-del">` + esc + "</span>\n")
		default:
			b.WriteString(esc + "\n")
		}
	}
	return template.HTML(b.String())
}

func pluralUnit(unit string) string {
	u := strings.TrimSpace(unit)
	if u == "" {
		return "analyses"
	}
	switch strings.ToLower(u) {
	case "analysis":
		return "analyses"
	case "review":
		return "reviews"
	}
	if strings.HasSuffix(u, "s") || strings.HasSuffix(u, "ch") || strings.HasSuffix(u, "sh") || strings.HasSuffix(u, "x") {
		return u + "es"
	}
	return u + "s"
}

var marketplaceFuncs = template.FuncMap{
	"formatDiff": formatDiffHTML,
	"upper":      strings.ToUpper,
	"add1":       func(i int) int { return i + 1 },
	"pluralUnit": pluralUnit,
	"tierLabel": func(t string) string {
		switch t {
		case lastlook.TierMustRead:
			return "Must read"
		case lastlook.TierSkim:
			return "Skim"
		case lastlook.TierSkipBoilerplate:
			return "Skip / boilerplate"
		default:
			return t
		}
	},
	"formatDocs": func(n int) string {
		if n >= 1000 {
			return fmt.Sprintf("%d,%03d", n/1000, n%1000)
		}
		return fmt.Sprintf("%d", n)
	},
	"pluginIconSVG": pluginIconSVG,
}

func pluginIconSVG(id string) template.HTML {
	var inner string
	switch billing.CanonicalPluginID(id) {
	case billing.PluginBundle:
		inner = `<path d="M10 2.5 17.5 6.5 10 10.5 2.5 6.5 10 2.5Z"/><path d="M2.5 10.2 10 14.2 17.5 10.2"/><path d="M2.5 13.8 10 17.8 17.5 13.8"/>`
	case billing.PluginLastLook:
		inner = `<path d="M10 2.5 11.9 7.6 17 9.5 11.9 11.4 10 16.5 8.1 11.4 3 9.5 8.1 7.6 10 2.5Z"/><path d="M15.8 3.2v2.4M14.6 4.4H17"/>`
	case billing.PluginDebtRadar:
		inner = `<circle cx="10" cy="10" r="6.8"/><circle cx="10" cy="10" r="3.4"/><path d="M10 10 14.8 5.2"/>`
	case billing.PluginPolygraph:
		inner = `<path d="M2.2 10.5h3.2l1.8-5.3 2.5 9.6 2.1-6.5 1.5 2.2h4.5"/><circle cx="15.2" cy="10.5" r="1.2" fill="currentColor"/>`
	case billing.PluginSchemaWatch:
		inner = `<ellipse cx="10" cy="5.2" rx="6" ry="2.5"/><path d="M4 5.2v9.6c0 1.4 2.7 2.5 6 2.5s6-1.1 6-2.5V5.2"/><path d="M4 10c0 1.4 2.7 2.5 6 2.5s6-1.1 6-2.5"/>`
	case billing.PluginStride:
		inner = `<path d="M11.2 2.4 4.6 11h5l-1 6.6 6.8-8.8h-5l.8-6.4Z"/>`
	case billing.PluginTestForge:
		inner = `<path d="M7.5 3h5"/><path d="M8.5 3v4.4L4.2 15a1.6 1.6 0 0 0 1.4 2.4h8.8a1.6 1.6 0 0 0 1.4-2.4l-4.3-7.6V3"/><path d="M6.4 12.6h7.2"/>`
	case billing.PluginAegis:
		inner = `<path d="M10 2.5 16.5 5v4.8c0 3.9-2.7 6.8-6.5 7.9-3.8-1.1-6.5-4-6.5-7.9V5L10 2.5Z"/><rect x="7.8" y="9.2" width="4.4" height="3.6" rx="0.8"/><path d="M8.6 9.2V8a1.4 1.4 0 0 1 2.8 0v1.2"/>`
	case billing.PluginAttest:
		inner = `<path d="M10 2.5 16.5 5v4.8c0 3.9-2.7 6.8-6.5 7.9-3.8-1.1-6.5-4-6.5-7.9V5L10 2.5Z"/><path d="m7.2 10.2 1.9 2 3.8-4"/>`
	case billing.PluginShipLog:
		inner = `<path d="M12.5 3.2c2.2-.4 4.1-.2 4.3 0 .2.2.4 2.1 0 4.3-.6 3.1-3.1 5.6-5.5 6.8l-3.6-3.6c1.2-2.4 3.7-4.9 6.8-5.5Z"/><path d="M7.7 10.7 4.4 11.4l-1.2 2.9 2.9-1.2.7-3.3"/><path d="M9.3 12.3 8.6 15.6l-2.9 1.2 1.2-2.9"/><circle cx="12.8" cy="7.2" r="1.2"/>`
	case billing.PluginGuideCraft:
		inner = `<circle cx="10" cy="10" r="7"/><polygon points="12.9 7.1 11.2 11.2 7.1 12.9 8.8 8.8 12.9 7.1"/>`
	case billing.PluginLore:
		inner = `<path d="M3.2 4.8h4.5c1.3 0 2.3.8 2.3 2v9.5c0-.9-.9-1.5-2.1-1.5H3.2V4.8Z"/><path d="M16.8 4.8h-4.5c-1.3 0-2.3.8-2.3 2v9.5c0-.9.9-1.5 2.1-1.5h4.7V4.8Z"/>`
	case billing.PluginTechRadar:
		inner = `<circle cx="10" cy="10" r="1.6"/><path d="M6.6 13.4a4.8 4.8 0 0 1 0-6.8"/><path d="M13.4 6.6a4.8 4.8 0 0 1 0 6.8"/><path d="M4.2 15.8a8.2 8.2 0 0 1 0-11.6"/><path d="M15.8 4.2a8.2 8.2 0 0 1 0 11.6"/>`
	case billing.PluginSkilled:
		inner = `<path d="M12.8 3.6a3.4 3.4 0 0 0-3.1 4.8L4.1 14a1.6 1.6 0 0 0 2.2 2.2l5.6-5.6a3.4 3.4 0 0 0 4.8-3.1l-2.1 2.1-1.9-1.9 2.1-2.1a3.5 3.5 0 0 0-2-2Z"/><path d="M5.2 4.4v2.2M4.1 5.5h2.2"/>`
	case billing.PluginPRSync:
		inner = `<circle cx="5.8" cy="5.2" r="2.1"/><circle cx="5.8" cy="14.8" r="2.1"/><circle cx="14.2" cy="14.8" r="2.1"/><path d="M5.8 7.3v5.4"/><path d="M14.2 12.7V8.6a3 3 0 0 0-3-3H9.5"/><path d="m11.4 3.6-2 2 2 2"/>`
	case "driftguard":
		inner = `<path d="M10 3.2 17 15.8H3L10 3.2Z"/><path d="M10 8.2v3.6"/><circle cx="10" cy="13.8" r="0.6" fill="currentColor"/>`
	case "costlens":
		inner = `<path d="M3.5 14.5 7.8 10.2 11 13.2 16.5 6.8"/><path d="M13.2 6.8h3.3v3.3"/>`
	default:
		inner = `<path d="M10 3 12 8 17 10 12 12 10 17 8 12 3 10 8 8 10 3Z"/>`
	}
	return template.HTML(`<svg viewBox="0 0 20 20" fill="none" stroke="currentColor" stroke-width="1.65" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">` + inner + `</svg>`)
}

const marketplaceSubbarPartial = `
<section class="mp-subbar card{{if .Subbar.HasCurrentPlugin}} has-controls{{end}}">
  <div class="mp-subbar-top">
    {{if .Subbar.Tabs}}
    <div class="mp-subbar-tabs" role="navigation" aria-label="Active Plugins">
      {{range .Subbar.Tabs}}
        {{if .DividerBefore}}<span class="mp-subbar-sep" aria-hidden="true"></span>{{end}}
        <a class="mp-tab{{if .Active}} is-active{{end}}" href="{{.Href}}" title="{{.Tooltip}}" data-plugin-tip="{{.Tooltip}}">
          <span class="mp-tab-spark is-{{.Tone}}" aria-hidden="true">{{if .IconSVG}}{{.IconSVG}}{{else}}✦{{end}}</span>
          <span>{{.Name}}</span>
          {{if .Badge}}<span class="mp-tab-pill{{if .Cancels}} is-canceling{{end}}">{{.Badge}}</span>{{else}}<span class="mp-tab-dot" aria-hidden="true"></span>{{end}}
        </a>
      {{end}}
    </div>
    {{end}}
    <a class="mp-tab mp-tab-browse" href="/app/marketplace" title="Marketplace — Enable or disable plugins and view AI credits" data-plugin-tip="Marketplace — Enable or disable plugins and view AI credits">
      <span>+ Marketplace</span>
    </a>
  </div>
  {{if .Subbar.HasCurrentPlugin}}
  <div class="mp-subbar-controls">
    <div class="mp-subbar-active-meta">
      <span class="mp-active-ws-tag">
        <span class="mp-tab-spark is-{{.Subbar.CurrentTone}}" aria-hidden="true">{{.Subbar.CurrentIconSVG}}</span>
        <strong>{{.Subbar.CurrentSpec.Name}}</strong>
        {{if .Subbar.HasStripeSub}}
          <span class="mp-active-tier-chip">{{.Subbar.TierBadge}}</span>
        {{else if .Subbar.CreditCostLabel}}
          <span class="mp-active-tier-chip{{if .Subbar.CurrentSpec.Free}} is-free{{end}}">{{.Subbar.CreditCostLabel}}</span>
        {{end}}
      </span>
      {{if and .Subbar.HasStripeSub (not .Subbar.CurrentSpec.Free)}}
      <div class="mp-quota-pill" title="Monthly included {{.Subbar.CurrentSpec.Name}} {{.Subbar.UnitPlural}} ({{.Subbar.UsedDocs}} of {{.Subbar.IncludedDocs}} used; {{.Subbar.OverageRateLabel}})">
        <span class="mp-quota-text"><strong>{{.Subbar.UsedDocs}}</strong> / {{.Subbar.IncludedDocs}} {{.Subbar.UnitPlural}}</span>
        <span class="mp-quota-track"><span class="mp-quota-fill" style="width:{{.Subbar.QuotaPct}}%"></span></span>
        {{if .Subbar.QuotaExhausted}}<span class="mp-overage-tag">Limit reached</span>{{end}}
      </div>
      {{if and .Subbar.QuotaExhausted .Subbar.UpgradeHref}}
        <a class="btn btn-xs" href="{{.Subbar.UpgradeHref}}" title="{{.Subbar.NextTierLabel}}" data-plugin-tip="{{.Subbar.NextTierLabel}}">{{.Subbar.NextTierLabel}}</a>
      {{end}}
      {{end}}
    </div>
    <div class="mp-subbar-actions">
      {{if and .Subbar.CanManageOrg (not .Subbar.CurrentSpec.Free)}}
      {{if .Subbar.OnDemandOnly}}
      <span class="ctrl-pill ctrl-pill-sm" title="{{.Subbar.CurrentSpec.Name}} is strictly on-demand only — it runs only when you explicitly choose sessions" data-plugin-tip="{{.Subbar.CurrentSpec.Name}} is strictly on-demand only — it runs only when you explicitly choose sessions"><span class="ctrl-label">Trigger</span><span>On-demand only</span></span>
      {{else}}
      <form class="mp-mode-form" method="POST" action="/app/marketplace/plugins/{{.Subbar.CurrentPlugin.PluginID}}/settings">
        <label class="ctrl-pill ctrl-pill-sm" title="Choose when completed sessions automatically run {{.Subbar.CurrentSpec.Name}}">
          <span class="ctrl-label">Trigger</span>
          <select name="trigger_mode" onchange="this.form.submit()" aria-label="Plugin trigger mode">
            <option value="smart_auto"{{if eq .Subbar.CurrentPlugin.TriggerMode "smart_auto"}} selected{{end}}>Smart Auto</option>
            <option value="push_or_pr"{{if eq .Subbar.CurrentPlugin.TriggerMode "push_or_pr"}} selected{{end}}>Push or PR only</option>
            <option value="on_demand"{{if eq .Subbar.CurrentPlugin.TriggerMode "on_demand"}} selected{{end}}>On-demand only</option>
            <option value="all_sessions"{{if eq .Subbar.CurrentPlugin.TriggerMode "all_sessions"}} selected{{end}}>All sessions</option>
          </select>
        </label>
      </form>
      {{end}}
      {{if .Subbar.SupportsDeep}}
      <form class="mp-mode-form" method="POST" action="/app/marketplace/plugins/{{.Subbar.CurrentPlugin.PluginID}}/settings">
        <input type="hidden" name="action" value="analysis_depth">
        <label class="ctrl-pill ctrl-pill-sm" title="Choose analysis depth for {{.Subbar.CurrentSpec.Name}} — Standard uses {{.Subbar.StandardCredits}} cr; Deep uses {{.Subbar.DeepCredits}} cr for deeper multi-file reasoning">
          <span class="ctrl-label">Depth</span>
          <select name="analysis_depth" onchange="this.form.submit()" aria-label="Plugin analysis depth">
            <option value="standard"{{if ne .Subbar.AnalysisDepth "deep"}} selected{{end}}>Standard ({{.Subbar.StandardCredits}} cr)</option>
            <option value="deep"{{if eq .Subbar.AnalysisDepth "deep"}} selected{{end}}>Deep ({{.Subbar.DeepCredits}} cr)</option>
          </select>
        </label>
      </form>
      {{end}}
      {{end}}
      {{if not .Subbar.CurrentSpec.Free}}
      <a class="ghost btn btn-xs" href="/app/keys/new?scopes=plugins%3Aread+plugins%3Acomment+plugins%3Atasks&amp;name=23step-{{.Subbar.CurrentPlugin.PluginID}}-mcp" title="Plugin MCP Key — Create a dedicated API key with plugins:read, plugins:comment, and plugins:tasks permissions" data-plugin-tip="Plugin MCP Key — Create a dedicated API key with plugins:read, plugins:comment, and plugins:tasks permissions">🔑 MCP Key</a>
      <a class="ghost btn btn-xs{{if .Subbar.SettingsActive}} is-on{{end}}" href="{{.Subbar.SettingsHref}}" title="{{.Subbar.CurrentSpec.Name}} Settings — Configure trigger rules and organization, team, or squad access" data-plugin-tip="{{.Subbar.CurrentSpec.Name}} Settings — Configure trigger rules and organization, team, or squad access">Settings</a>
      {{end}}
      {{if and .Subbar.CanManageBilling .Subbar.HasStripeSub}}
      {{if .Subbar.CurrentPlugin.CancelAtPeriodEnd}}
        <form method="POST" action="/app/marketplace/plugins/{{.Subbar.CurrentPlugin.PluginID}}/resume">
          <button class="btn btn-xs" type="submit" title="Resume {{.Subbar.CurrentSpec.Name}} — Keep automatic session processing active after period end" data-plugin-tip="Resume {{.Subbar.CurrentSpec.Name}} — Keep automatic session processing active after period end">Resume subscription</button>
        </form>
      {{else}}
        <button type="button" class="ghost btn btn-xs mp-unsub-open" data-open-unsub-modal="unsub-modal-{{.Subbar.CurrentPlugin.PluginID}}" title="Unsubscribe — Cancel {{.Subbar.CurrentSpec.Name}} add-on at period end without affecting your base plan" data-plugin-tip="Unsubscribe — Cancel {{.Subbar.CurrentSpec.Name}} add-on at period end without affecting your base plan">Unsubscribe</button>
        <dialog id="unsub-modal-{{.Subbar.CurrentPlugin.PluginID}}" class="mp-modal">
          <div class="mp-modal-box stack-sm">
            <span class="kicker">Add-on subscription</span>
            <h3>Unsubscribe from {{.Subbar.CurrentSpec.Name}}?</h3>
            <ul class="mp-modal-list">
              <li>Your base 23step plan (<strong>{{.PlanName}}</strong>) is <strong>not affected</strong>.</li>
              <li>{{.Subbar.CurrentSpec.Name}} stays active on your workspace until the end of your current billing period{{if .Subbar.PeriodEndFormatted}} (<strong>{{.Subbar.PeriodEndFormatted}}</strong>){{end}}.</li>
              <li>All previously generated {{.Subbar.CurrentSpec.Name}} content remains readable and you can resume in 1 click anytime.</li>
            </ul>
            <div class="row" style="justify-content:flex-end;margin-top:8px">
              <button type="button" class="ghost btn btn-sm" data-close-unsub-modal>Keep {{.Subbar.CurrentSpec.Name}}</button>
              <form method="POST" action="/app/marketplace/plugins/{{.Subbar.CurrentPlugin.PluginID}}/unsubscribe">
                <button type="submit" class="bad btn btn-sm">Cancel at period end</button>
              </form>
            </div>
          </div>
        </dialog>
      {{end}}
      {{end}}
    </div>
  </div>
  {{end}}
  {{if not .Subbar.CRBadgesActive}}
  <div class="mp-cr-nudge" data-codestamp-nudge>
    <div class="mp-cr-nudge-copy">
      <span class="mp-tab-spark is-review" aria-hidden="true">{{.Subbar.CRBadgesIconSVG}}</span>
      {{if .Subbar.CodeStampAllowed}}<span class="mp-recommended-pill">Included · 0 cr</span>{{else}}<span class="mp-recommended-pill">Pro, Team &amp; Enterprise</span>{{end}}
      <span class="mp-cr-nudge-text"><strong>CodeStamp</strong> stamps a single live review &amp; replay card onto pull requests so signed-in reviewers can open the step view and run plugins.</span>
    </div>
    <div class="mp-cr-nudge-actions">
      {{if not .Subbar.CodeStampAllowed}}
      <a class="btn btn-xs" href="/app/billing?plan=pro" title="Upgrade to Pro, Team, or Enterprise to enable CodeStamp" data-plugin-tip="Upgrade to Pro, Team, or Enterprise to enable CodeStamp">Upgrade to Pro →</a>
      {{else if .Subbar.CanManageBilling}}
      <form method="POST" action="/app/marketplace/plugins/codestamp/subscribe">
        <button class="btn btn-xs" type="submit" title="Enable CodeStamp (0 credits on paid plans) — Attach a single live CodeStamp card to PRs and replay links to commits" data-plugin-tip="Enable CodeStamp (0 credits on paid plans) — Attach a single live CodeStamp card to PRs and replay links to commits">Enable CodeStamp</button>
      </form>
      {{else}}
      <a class="btn btn-xs" href="/app/marketplace#plugin-codestamp" title="CodeStamp — Single live PR summary card and commit replay link (Pro, Team &amp; Enterprise)" data-plugin-tip="CodeStamp — Single live PR summary card and commit replay link (Pro, Team &amp; Enterprise)">Learn about CodeStamp →</a>
      {{end}}
    </div>
  </div>
  {{end}}
</section>`

const marketplaceModalScript = `<script>
(function () {
  var subbarTabs = document.querySelector(".mp-subbar-tabs");
  if (subbarTabs && subbarTabs.scrollWidth > subbarTabs.clientWidth) {
    var activeTab = subbarTabs.querySelector(".mp-tab.is-active");
    if (activeTab) {
      var target = activeTab.offsetLeft - subbarTabs.offsetLeft - 12;
      if (target > 0) subbarTabs.scrollLeft = target;
    }
  }
  document.querySelectorAll("[data-open-unsub-modal]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      var dlg = document.getElementById(btn.getAttribute("data-open-unsub-modal"));
      if (dlg && typeof dlg.showModal === "function") dlg.showModal();
      else if (dlg) dlg.setAttribute("open", "open");
    });
  });
  document.querySelectorAll("[data-close-unsub-modal]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      var dlg = btn.closest("dialog");
      if (dlg && typeof dlg.close === "function") dlg.close();
      else if (dlg) dlg.removeAttribute("open");
    });
  });
  function copyTextToClipboard(txt, onDone) {
    if (!txt) return;
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(txt).then(onDone).catch(function () {});
      return;
    }
    var ta = document.createElement("textarea");
    ta.value = txt;
    ta.style.position = "fixed";
    ta.style.opacity = "0";
    document.body.appendChild(ta);
    ta.select();
    try { document.execCommand("copy"); onDone(); } catch (e) {}
    document.body.removeChild(ta);
  }
  var copyBtn = document.getElementById("copy-lastlook-md-btn");
  var mdSrc = document.getElementById("lastlook-raw-markdown");
  if (copyBtn && mdSrc) {
    copyBtn.addEventListener("click", function () {
      var txt = mdSrc.value || mdSrc.textContent || "";
      copyTextToClipboard(txt, function () {
        copyBtn.textContent = "Copied Markdown!";
        setTimeout(function () { copyBtn.textContent = "Copy Markdown"; }, 1800);
      });
    });
  }
  document.querySelectorAll(".js-copy-lastlook-link").forEach(function (btn) {
    btn.addEventListener("click", function () {
      var orig = btn.getAttribute("data-orig-label") || btn.textContent;
      btn.setAttribute("data-orig-label", orig);
      var url = btn.getAttribute("data-share-url") || window.location.href;
      copyTextToClipboard(url, function () {
        btn.textContent = "Copied Link!";
        setTimeout(function () { btn.textContent = orig; }, 1800);
      });
    });
  });
  document.querySelectorAll("[data-lastlook-autosubmit]").forEach(function (sel) {
    sel.addEventListener("change", function () {
      if (!sel.form) return;
      if (typeof sel.form.requestSubmit === "function") sel.form.requestSubmit();
      else sel.form.submit();
    });
  });
  function visRank(v) {
    if (v === "squad") return 1;
    if (v === "team") return 2;
    if (v === "org") return 3;
    if (v === "public") return 4;
    return 0;
  }
  function discRank(d) {
    if (d === "squad") return 1;
    if (d === "team") return 2;
    if (d === "org") return 3;
    return 0;
  }
  function clampLastLookDisc(v, d) {
    var vr = visRank(v);
    if (discRank(d) <= vr) return d || "hidden";
    if (vr === 2) return "team";
    if (vr === 1) return "squad";
    return "hidden";
  }
  function syncLastLookDiscOptions(v, dSel) {
    if (!dSel) return;
    var vr = visRank(v);
    for (var i = 0; i < dSel.options.length; i++) {
      var opt = dSel.options[i];
      opt.disabled = discRank(opt.value) > vr;
    }
    var clamped = clampLastLookDisc(v, dSel.value);
    if (dSel.value !== clamped) dSel.value = clamped;
  }
  function updateLastLookAccessChips(scopeEl, nextV, nextD, shareURL) {
    if (!scopeEl) return;
    var vChip = scopeEl.querySelector("[data-lastlook-vis-chip]");
    if (vChip) {
      vChip.textContent = nextV;
      vChip.className = "chip chip-vis chip-vis-" + nextV;
    }
    var dChip = scopeEl.querySelector("[data-lastlook-disc-chip]");
    if (dChip) {
      dChip.textContent = nextD;
      dChip.hidden = !nextD;
    }
    if (shareURL) {
      scopeEl.querySelectorAll(".js-copy-lastlook-link").forEach(function (b) {
        b.setAttribute("data-share-url", shareURL);
      });
    }
  }
  function flashLastLookAccessNote(el, text, isErr) {
    if (!el) return;
    el.textContent = text;
    el.hidden = false;
    el.classList.toggle("is-err", !!isErr);
    if (el._hideTimer) clearTimeout(el._hideTimer);
    el._hideTimer = setTimeout(function () { el.hidden = true; }, 2000);
  }
  document.querySelectorAll("[data-lastlook-access]").forEach(function (box) {
    var cid = box.getAttribute("data-lastlook-access") || "";
    var vSel = box.querySelector(".js-lastlook-vis");
    var dSel = box.querySelector(".js-lastlook-disc");
    var noteEl = box.querySelector("[data-lastlook-access-status]");
    var cardOrHero = box.closest ? (box.closest(".mp-lastlook-card") || box.closest(".lastlook-hero") || box.parentElement) : box.parentElement;
    if (vSel) vSel.setAttribute("data-prev", vSel.value);
    if (dSel) {
      syncLastLookDiscOptions(vSel ? vSel.value : "private", dSel);
      dSel.setAttribute("data-prev", dSel.value);
    }
    function sendLastLookPatch(payload) {
      fetch("/app/marketplace/lastlook/" + encodeURIComponent(cid), {
        method: "PATCH",
        headers: {"Content-Type": "application/json", "Accept": "application/json"},
        body: JSON.stringify(payload)
      }).then(function (r) {
        if (!r.ok) throw new Error("status " + r.status);
        return r.json();
      }).then(function (resp) {
        if (window.__step23SoftNav && typeof window.__step23SoftNav.clearCache === "function") {
          window.__step23SoftNav.clearCache();
        }
        var nextV = resp.visibility || (vSel ? vSel.value : "private");
        var nextD = resp.discoverability || (dSel ? dSel.value : "hidden");
        if (vSel) {
          vSel.value = nextV;
          vSel.setAttribute("data-prev", nextV);
        }
        if (dSel) {
          syncLastLookDiscOptions(nextV, dSel);
          dSel.value = nextD;
          dSel.setAttribute("data-prev", nextD);
        }
        updateLastLookAccessChips(cardOrHero, nextV, nextD, resp.share_url || "");
        flashLastLookAccessNote(noteEl, "Saved", false);
      }).catch(function () {
        var prevV = vSel ? (vSel.getAttribute("data-prev") || "private") : "private";
        if (vSel) vSel.value = prevV;
        if (dSel) {
          dSel.value = dSel.getAttribute("data-prev") || "hidden";
          syncLastLookDiscOptions(prevV, dSel);
        }
        flashLastLookAccessNote(noteEl, "Failed", true);
      });
    }
    if (vSel) {
      vSel.addEventListener("change", function () {
        syncLastLookDiscOptions(vSel.value, dSel);
        sendLastLookPatch({visibility: vSel.value});
      });
    }
    if (dSel) {
      dSel.addEventListener("change", function () {
        sendLastLookPatch({discoverability: dSel.value});
      });
    }
  });
  if (window.__step23LastLookPollTimer) {
    clearTimeout(window.__step23LastLookPollTimer);
    window.__step23LastLookPollTimer = null;
  }
  var pollEl = document.querySelector("[data-lastlook-poll-status]");
  if (pollEl) {
    var st = pollEl.getAttribute("data-lastlook-poll-status");
    if (st === "queued" || st === "processing") {
      window.__step23LastLookPollTimer = setTimeout(function () {
        if (!pollEl.isConnected) return;
        if (window.__step23SoftNav && typeof window.__step23SoftNav.navigate === "function") {
          window.__step23SoftNav.navigate(window.location.href, {push: false, bypassCache: true});
        } else {
          window.location.reload();
        }
      }, 2500);
    }
  }

  function setSectionCollapsed(sec, collapsed) {
    if (!sec) return;
    sec.classList.toggle("is-collapsed", !!collapsed);
    var head = sec.querySelector("[data-sec-toggle]");
    if (head) head.setAttribute("aria-expanded", collapsed ? "false" : "true");
  }

  document.querySelectorAll("[data-sec-toggle]").forEach(function (head) {
    function toggle() {
      var sec = head.closest("[data-lastlook-sec]");
      if (!sec) return;
      setSectionCollapsed(sec, !sec.classList.contains("is-collapsed"));
    }
    head.addEventListener("click", toggle);
    head.addEventListener("keydown", function (ev) {
      if (ev.key === "Enter" || ev.key === " ") {
        ev.preventDefault();
        toggle();
      }
    });
  });

  var expandAllBtn = document.getElementById("lastlook-expand-all");
  var collapseAllBtn = document.getElementById("lastlook-collapse-all");
  if (expandAllBtn) {
    expandAllBtn.addEventListener("click", function () {
      document.querySelectorAll("[data-lastlook-sec]").forEach(function (s) { setSectionCollapsed(s, false); });
    });
  }
  if (collapseAllBtn) {
    collapseAllBtn.addEventListener("click", function () {
      document.querySelectorAll("[data-lastlook-sec]").forEach(function (s) { setSectionCollapsed(s, true); });
    });
  }

  document.querySelectorAll("[data-toc-link]").forEach(function (link) {
    link.addEventListener("click", function () {
      var id = link.getAttribute("data-toc-link");
      var sec = id ? document.getElementById(id) : null;
      if (sec) setSectionCollapsed(sec, false);
    });
  });

  if (typeof IntersectionObserver === "function") {
    var tocLinks = document.querySelectorAll("[data-toc-link]");
    if (tocLinks.length > 0) {
      var obs = new IntersectionObserver(function (entries) {
        entries.forEach(function (entry) {
          if (!entry.isIntersecting) return;
          var activeID = entry.target.id;
          tocLinks.forEach(function (a) {
            a.classList.toggle("is-active", a.getAttribute("data-toc-link") === activeID);
          });
        });
      }, {rootMargin: "-15% 0px -68% 0px", threshold: 0.05});
      document.querySelectorAll("[data-lastlook-sec]").forEach(function (sec) { obs.observe(sec); });
    }
  }

  // Section 2: Findings filter pills
  var findingBtns = document.querySelectorAll("[data-finding-filter]");
  findingBtns.forEach(function (btn) {
    btn.addEventListener("click", function () {
      var mode = btn.getAttribute("data-finding-filter") || "all";
      findingBtns.forEach(function (b) { b.classList.toggle("is-on", b === btn); });
      document.querySelectorAll("[data-finding-sev]").forEach(function (card) {
        var sev = (card.getAttribute("data-finding-sev") || "").toLowerCase();
        var show = mode === "all" || (mode === "verified" ? sev === "verified" : sev !== "verified");
        card.hidden = !show;
      });
    });
  });

  // Section 4: Visual Proof Slider, Before/After Curtain Compare & Fullscreen Lightbox
  document.querySelectorAll("[data-lastlook-visual]").forEach(function (widget) {
    var slides = widget.querySelectorAll(".lastlook-slide");
    var thumbs = widget.querySelectorAll("[data-slide-goto]");
    var counter = widget.querySelector("[data-slide-counter]");
    var total = slides.length;
    var curIdx = 0;

    function goToSlide(idx) {
      if (!total) return;
      curIdx = ((idx % total) + total) % total;
      for (var i = 0; i < total; i++) {
        slides[i].classList.toggle("is-active", i === curIdx);
        if (thumbs[i]) {
          thumbs[i].classList.toggle("is-active", i === curIdx);
          thumbs[i].setAttribute("aria-selected", i === curIdx ? "true" : "false");
        }
      }
      if (counter) counter.textContent = (curIdx + 1) + " / " + total;
      syncLightbox();
    }

    var prevBtn = widget.querySelector("[data-slide-prev]");
    var nextBtn = widget.querySelector("[data-slide-next]");
    if (prevBtn) prevBtn.addEventListener("click", function () { goToSlide(curIdx - 1); });
    if (nextBtn) nextBtn.addEventListener("click", function () { goToSlide(curIdx + 1); });
    thumbs.forEach(function (tb) {
      tb.addEventListener("click", function () {
        goToSlide(Number(tb.getAttribute("data-slide-goto") || "0"));
      });
    });

    var sliderPane = widget.querySelector('[data-visual-pane="slider"]');
    if (sliderPane) {
      sliderPane.addEventListener("keydown", function (ev) {
        if (ev.key === "ArrowLeft") { ev.preventDefault(); goToSlide(curIdx - 1); }
        else if (ev.key === "ArrowRight") { ev.preventDefault(); goToSlide(curIdx + 1); }
      });
    }

    var modeBtns = widget.querySelectorAll("[data-visual-mode]");
    var panes = widget.querySelectorAll("[data-visual-pane]");
    modeBtns.forEach(function (mb) {
      mb.addEventListener("click", function () {
        var target = mb.getAttribute("data-visual-mode");
        modeBtns.forEach(function (b) { b.classList.toggle("is-on", b === mb); });
        panes.forEach(function (p) { p.hidden = p.getAttribute("data-visual-pane") !== target; });
        if (counter) counter.hidden = target !== "slider";
      });
    });

    // Before / After split curtain slider
    var beforeSel = widget.querySelector("[data-compare-before]");
    var afterSel = widget.querySelector("[data-compare-after]");
    var beforeImg = widget.querySelector("[data-compare-before-img]");
    var afterImg = widget.querySelector("[data-compare-after-img]");
    var compRange = widget.querySelector("[data-compare-range]");
    var compStage = widget.querySelector(".lastlook-compare-stage");
    function syncCompareImages() {
      if (!beforeSel || !afterSel || !total) return;
      var bi = Math.max(0, Math.min(total - 1, Number(beforeSel.value || "0")));
      var ai = Math.max(0, Math.min(total - 1, Number(afterSel.value || String(total - 1))));
      if (beforeImg) beforeImg.src = slides[bi].getAttribute("data-thumb-src") || "";
      if (afterImg) afterImg.src = slides[ai].getAttribute("data-thumb-src") || "";
    }
    if (afterSel && total > 1) {
      afterSel.value = String(total - 1);
      syncCompareImages();
      beforeSel.addEventListener("change", syncCompareImages);
      afterSel.addEventListener("change", syncCompareImages);
    }
    if (compRange && compStage) {
      compRange.addEventListener("input", function () {
        compStage.style.setProperty("--split", compRange.value + "%");
      });
    }

    // Lightbox modal
    var lb = widget.querySelector("#lastlook-lightbox");
    var lbImg = lb ? lb.querySelector("[data-lb-img]") : null;
    var lbLabel = lb ? lb.querySelector("[data-lb-label]") : null;
    var lbCounter = lb ? lb.querySelector("[data-lb-counter]") : null;
    var lbObs = lb ? lb.querySelector("[data-lb-obs]") : null;
    var lbRaw = lb ? lb.querySelector("[data-lb-raw]") : null;

    function syncLightbox() {
      if (!lb || !total) return;
      var s = slides[curIdx];
      var full = s.getAttribute("data-full-src") || s.getAttribute("data-thumb-src") || "";
      if (lb.open && lbImg) lbImg.src = full;
      if (lbLabel) lbLabel.textContent = s.getAttribute("data-slide-label") || "";
      if (lbCounter) lbCounter.textContent = (curIdx + 1) + " / " + total;
      if (lbObs) lbObs.textContent = s.getAttribute("data-slide-obs") || "";
      if (lbRaw) lbRaw.href = full;
      window.dispatchEvent(new CustomEvent("step23:lastlook-media-sync", {
        detail: {
          slideIdx: curIdx,
          lightboxOpen: !!lb.open,
          mediaKey: s.getAttribute("data-media-key") || "",
          mediaLabel: s.getAttribute("data-slide-label") || ""
        }
      }));
    }
    function openLightboxAt(idx) {
      if (!lb || !total) return;
      curIdx = ((idx % total) + total) % total;
      if (typeof lb.showModal === "function") lb.showModal();
      else lb.setAttribute("open", "open");
      goToSlide(curIdx);
      syncLightbox();
    }
    window.__step23LastLookVisual = {
      goToMediaKey: function (mk) {
        if (!mk || !total) return false;
        for (var i = 0; i < total; i++) {
          if (slides[i].getAttribute("data-media-key") === mk) {
            var sliderBtn = widget.querySelector('[data-visual-mode="slider"]');
            if (sliderBtn && !sliderBtn.classList.contains("is-on")) sliderBtn.click();
            goToSlide(i);
            return true;
          }
        }
        return false;
      }
    };
    var openLbBtn = widget.querySelector("[data-open-lightbox]");
    if (openLbBtn) openLbBtn.addEventListener("click", function () { openLightboxAt(curIdx); });
    slides.forEach(function (s, idx) {
      var im = s.querySelector("img");
      if (im) {
        im.style.cursor = "zoom-in";
        im.addEventListener("click", function (ev) {
          if (window.__step23PluginAnnTool && window.__step23PluginAnnTool !== "select") return;
          if (ev.target && ev.target.closest && ev.target.closest(".entry-pin-dot, .inline-pin-pop, [data-stroke-idx]")) return;
          openLightboxAt(idx);
        });
      }
    });
    widget.querySelectorAll("[data-grid-open]").forEach(function (a) {
      a.addEventListener("click", function (ev) {
        ev.preventDefault();
        if (window.__step23PluginAnnTool && window.__step23PluginAnnTool !== "select") return;
        if (ev.target && ev.target.closest && ev.target.closest(".entry-pin-dot, .inline-pin-pop, [data-stroke-idx]")) return;
        openLightboxAt(Number(a.getAttribute("data-grid-open") || "0"));
      });
    });
    if (lb) {
      var lbPrev = lb.querySelector("[data-lb-prev]");
      var lbNext = lb.querySelector("[data-lb-next]");
      var lbClose = lb.querySelector("[data-lb-close]");
      if (lbPrev) lbPrev.addEventListener("click", function () { goToSlide(curIdx - 1); });
      if (lbNext) lbNext.addEventListener("click", function () { goToSlide(curIdx + 1); });
      if (lbClose) lbClose.addEventListener("click", function () {
        if (typeof lb.close === "function") lb.close();
        else lb.removeAttribute("open");
      });
      lb.addEventListener("click", function (ev) {
        if (ev.target === lb) {
          if (typeof lb.close === "function") lb.close();
          else lb.removeAttribute("open");
        }
      });
    }
  });

  // Section 5: Diagram zoom controls
  var diagScale = 1;
  var diagCanvas = document.querySelector("[data-diagram-canvas]");
  var diagReset = document.querySelector("[data-diag-reset]");
  function applyDiagZoom(next) {
    diagScale = Math.max(0.6, Math.min(2.2, Math.round(next * 100) / 100));
    if (diagCanvas) {
      diagCanvas.style.transform = diagScale === 1 ? "" : ("scale(" + diagScale + ")");
      diagCanvas.style.transformOrigin = "top left";
    }
    if (diagReset) diagReset.textContent = Math.round(diagScale * 100) + "%";
  }
  document.querySelectorAll("[data-diag-zoom]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      applyDiagZoom(diagScale + Number(btn.getAttribute("data-diag-zoom") || "0"));
    });
  });
  if (diagReset) diagReset.addEventListener("click", function () { applyDiagZoom(1); });

  // Section 6: Collapsible per-file diffs, tier filters & Diff Triage deep-jump
  function setDiffCollapsed(card, collapsed) {
    if (!card) return;
    card.classList.toggle("is-collapsed", !!collapsed);
    var head = card.querySelector("[data-diff-toggle]");
    if (head) head.setAttribute("aria-expanded", collapsed ? "false" : "true");
  }
  document.querySelectorAll("[data-stop-prop]").forEach(function (el) {
    el.addEventListener("click", function (ev) { ev.stopPropagation(); });
  });
  document.querySelectorAll("[data-diff-toggle]").forEach(function (head) {
    function toggle() {
      var card = head.closest("[data-diff-card]");
      if (card) setDiffCollapsed(card, !card.classList.contains("is-collapsed"));
    }
    head.addEventListener("click", toggle);
    head.addEventListener("keydown", function (ev) {
      if (ev.key === "Enter" || ev.key === " ") { ev.preventDefault(); toggle(); }
    });
  });
  var expDiffs = document.querySelector("[data-diffs-expand-all]");
  var colDiffs = document.querySelector("[data-diffs-collapse-all]");
  if (expDiffs) {
    expDiffs.addEventListener("click", function () {
      document.querySelectorAll("[data-diff-card]").forEach(function (c) { setDiffCollapsed(c, false); });
    });
  }
  if (colDiffs) {
    colDiffs.addEventListener("click", function () {
      document.querySelectorAll("[data-diff-card]").forEach(function (c) { setDiffCollapsed(c, true); });
    });
  }
  var diffFilterBtns = document.querySelectorAll("[data-diff-filter]");
  diffFilterBtns.forEach(function (btn) {
    btn.addEventListener("click", function () {
      var tier = btn.getAttribute("data-diff-filter") || "all";
      diffFilterBtns.forEach(function (b) { b.classList.toggle("is-on", b === btn); });
      document.querySelectorAll("[data-diff-card]").forEach(function (card) {
        var ct = card.getAttribute("data-diff-tier") || "";
        card.hidden = !(tier === "all" || ct === tier);
      });
    });
  });
  document.querySelectorAll("[data-jump-diff-file]").forEach(function (pill) {
    pill.addEventListener("click", function (ev) {
      var file = pill.getAttribute("data-jump-diff-file") || "";
      var codeSec = document.getElementById("sec-code-changes");
      if (codeSec) setSectionCollapsed(codeSec, false);
      var cards = document.querySelectorAll("[data-diff-card]");
      for (var i = 0; i < cards.length; i++) {
        if (cards[i].getAttribute("data-diff-file") === file) {
          ev.preventDefault();
          cards[i].hidden = false;
          setDiffCollapsed(cards[i], false);
          cards[i].scrollIntoView({behavior: "smooth", block: "center"});
          cards[i].classList.add("is-highlighted");
          (function (el) {
            setTimeout(function () { el.classList.remove("is-highlighted"); }, 1600);
          })(cards[i]);
          break;
        }
      }
    });
  });

  // Marketplace catalog modal detail overlay, global tier switcher, modal tier picker & plugin directory filters
  var detailBackdrop = document.querySelector("[data-plugin-detail-backdrop]");
  var detailPanels = document.querySelectorAll("[data-plugin-detail]");
  function closePluginDetail(push) {
    if (push) {
      history.pushState("", document.title, window.location.pathname + window.location.search);
    }
    syncPluginDetailFromHash();
  }
  function syncPluginDetailFromHash() {
    if (!detailPanels.length || !detailPanels[0].isConnected) {
      document.documentElement.classList.remove("has-mp-detail-modal");
      return;
    }
    var h = (window.location.hash || "").replace(/^#/, "");
    var activeId = h.indexOf("plugin-") === 0 ? h.slice(7) : "";
    if (activeId === "pr-sync") activeId = "codestamp";
    var anyOpen = false;
    var openedPanel = null;
    detailPanels.forEach(function (panel) {
      var match = !!(activeId && panel.getAttribute("data-plugin-detail") === activeId);
      panel.classList.toggle("is-open", match);
      if (match) {
        anyOpen = true;
        openedPanel = panel;
      }
    });
    if (detailBackdrop) {
      detailBackdrop.classList.toggle("is-open", anyOpen);
      detailBackdrop.setAttribute("aria-hidden", anyOpen ? "false" : "true");
    }
    document.documentElement.classList.toggle("has-mp-detail-modal", anyOpen);
    document.querySelectorAll("[data-plugin-card], [data-plugin-tile]").forEach(function (card) {
      var cid = card.getAttribute("data-plugin-card") || card.getAttribute("data-plugin-tile");
      card.classList.toggle("is-selected", !!(activeId && cid === activeId));
    });
    if (openedPanel) {
      openedPanel.focus({preventScroll: true});
    }
  }
  function openPluginDetail(pid) {
    var panel = pid ? document.getElementById("plugin-" + pid) : null;
    if (!panel) return;
    if (window.location.hash === "#plugin-" + pid) {
      closePluginDetail(true);
      return;
    }
    history.pushState("", document.title, "#plugin-" + pid);
    syncPluginDetailFromHash();
  }
  document.querySelectorAll("[data-open-plugin-detail]").forEach(function (link) {
    link.addEventListener("click", function (ev) {
      var pid = link.getAttribute("data-open-plugin-detail");
      if (!pid || !document.getElementById("plugin-" + pid)) return;
      ev.preventDefault();
      ev.stopPropagation();
      openPluginDetail(pid);
    });
  });
  document.querySelectorAll("[data-close-plugin-detail]").forEach(function (btn) {
    btn.addEventListener("click", function (ev) {
      ev.preventDefault();
      closePluginDetail(true);
    });
  });
  if (detailBackdrop) {
    detailBackdrop.addEventListener("click", function (ev) {
      if (ev.target === detailBackdrop) {
        closePluginDetail(true);
      }
    });
  }
  if (window.__step23MpKeyHandler) {
    document.removeEventListener("keydown", window.__step23MpKeyHandler);
  }
  window.__step23MpKeyHandler = function (ev) {
    if (ev.key === "Escape" && detailBackdrop && detailBackdrop.isConnected && detailBackdrop.classList.contains("is-open")) {
      closePluginDetail(true);
    }
  };
  document.addEventListener("keydown", window.__step23MpKeyHandler);
  document.querySelectorAll("[data-plugin-card], [data-plugin-tile]").forEach(function (card) {
    card.addEventListener("click", function (ev) {
      if (ev.target && ev.target.closest && ev.target.closest("a, button, form, input, select, label")) return;
      var pid = card.getAttribute("data-plugin-card") || card.getAttribute("data-plugin-tile");
      if (pid) openPluginDetail(pid);
    });
  });
  if (window.__step23MpHashHandler) {
    window.removeEventListener("hashchange", window.__step23MpHashHandler);
  }
  window.__step23MpHashHandler = syncPluginDetailFromHash;
  window.addEventListener("hashchange", syncPluginDetailFromHash);
  syncPluginDetailFromHash();

  // Global Starter / Growth / Scale tier switcher for Suite cards, Directory tiles & Subscribe Modals
  var tierBtns = document.querySelectorAll("[data-mp-tier-btn]");
  function selectModalTierOption(form, opt) {
    if (!form || !opt) return;
    var input = form.querySelector("[data-modal-tier-input]");
    var submitBtn = form.querySelector("[data-modal-tier-submit]");
    var isSwitch = form.getAttribute("data-modal-tier-mode") === "switch";
    var aside = form.closest(".mp-detail-aside");
    var asidePrice = aside ? aside.querySelector("[data-modal-aside-price]") : null;
    var opts = form.querySelectorAll("[data-modal-tier-opt]");
    var tid = opt.getAttribute("data-modal-tier-opt") || "starter";
    var tName = opt.getAttribute("data-tier-name") || "Starter";
    var tPrice = opt.getAttribute("data-tier-price") || "";
    opts.forEach(function (o) {
      var sel = o === opt;
      o.classList.toggle("is-selected", sel);
      o.setAttribute("aria-pressed", sel ? "true" : "false");
    });
    if (input) input.value = tid;
    if (asidePrice && tPrice) {
      asidePrice.innerHTML = "$" + tPrice + "<small>/mo</small>";
    }
    if (submitBtn && tPrice) {
      submitBtn.textContent = isSwitch ? ("Switch to " + tName + " · $" + tPrice + "/mo") : ("Subscribe · $" + tPrice + "/mo");
    }
  }
  function applyCatalogTier(tier) {
    var docsLabel = tier === "scale" ? "1,500" : (tier === "growth" ? "500" : "150");
    tierBtns.forEach(function (b) {
      var on = b.getAttribute("data-mp-tier-btn") === tier;
      b.classList.toggle("is-on", on);
      b.setAttribute("aria-pressed", on ? "true" : "false");
    });
    document.querySelectorAll("[data-plugin-card]").forEach(function (card) {
      var price = card.getAttribute("data-price-" + tier);
      if (!price) return;
      var unit = card.getAttribute("data-unit-plural") || "analyses";
      var priceEl = card.querySelector("[data-card-price]");
      if (priceEl) priceEl.innerHTML = "$" + price + "<small>/mo</small>";
      var capEl = card.querySelector("[data-card-cap]");
      if (capEl) capEl.textContent = docsLabel + " " + unit + " / mo";
      var hiddenInput = card.querySelector("[data-card-tier-input]");
      if (hiddenInput) hiddenInput.value = tier;
      var subBtn = card.querySelector("[data-card-sub-btn]");
      if (subBtn) subBtn.textContent = "Subscribe · $" + price + "/mo";
    });
    document.querySelectorAll("[data-plugin-tile]").forEach(function (tile) {
      var price = tile.getAttribute("data-price-" + tier);
      var tp = tile.querySelector("[data-tile-price]");
      if (price && tp) tp.textContent = "$" + price + "/mo";
    });
    document.querySelectorAll('[data-modal-tier-form][data-modal-tier-mode="subscribe"]').forEach(function (form) {
      var targetOpt = form.querySelector('[data-modal-tier-opt="' + tier + '"]');
      if (targetOpt) selectModalTierOption(form, targetOpt);
    });
  }
  tierBtns.forEach(function (b) {
    b.addEventListener("click", function () {
      applyCatalogTier(b.getAttribute("data-mp-tier-btn") || "starter");
    });
  });

  // Interactive clickable tier cards inside each detail modal
  document.querySelectorAll("[data-modal-tier-form]").forEach(function (form) {
    form.querySelectorAll("[data-modal-tier-opt]").forEach(function (opt) {
      opt.addEventListener("click", function () {
        selectModalTierOption(form, opt);
      });
    });
  });

  // Search & category filter for the All-11 Plugins Directory
  var dirSearch = document.getElementById("mp-dir-search");
  var dirCatBtns = document.querySelectorAll("[data-dir-filter]");
  var dirTiles = document.querySelectorAll("[data-plugin-tile]");
  var dirEmpty = document.getElementById("mp-dir-empty");
  var activeDirCat = "all";
  function filterDir() {
    if (!dirTiles.length) return;
    var q = (dirSearch ? dirSearch.value : "").trim().toLowerCase();
    var shown = 0;
    dirTiles.forEach(function (tile) {
      var cat = tile.getAttribute("data-dir-cat") || "";
      var hay = tile.getAttribute("data-dir-search") || "";
      var matchCat = activeDirCat === "all" || (activeDirCat === "available" ? cat !== "soon" : cat === activeDirCat);
      var matchQ = !q || hay.indexOf(q) >= 0;
      var show = matchCat && matchQ;
      tile.hidden = !show;
      if (show) shown++;
    });
    if (dirEmpty) dirEmpty.hidden = shown > 0;
  }
  dirCatBtns.forEach(function (btn) {
    btn.addEventListener("click", function () {
      activeDirCat = btn.getAttribute("data-dir-filter") || "all";
      dirCatBtns.forEach(function (b) { b.classList.toggle("is-on", b === btn); });
      filterDir();
    });
  });
  if (dirSearch) {
    dirSearch.addEventListener("input", filterDir);
  }
})();
</script>`

var pluginsEmptyTmpl = template.Must(template.New("plugins_empty").Funcs(marketplaceFuncs).Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>Plugins · 23step</title>
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap wide stack">
{{if .Notice}}<section class="card mp-notice"><p>{{.Notice}}</p></section>{{end}}

<section class="card mp-plugins-empty" data-mp-plugins-empty>
  <div class="mp-plugins-empty-copy">
    <span class="kicker">Plugins</span>
    <h1 data-mp-empty-title>No plugins enabled yet</h1>
    <p class="mp-hero-lede">Enable <strong>LastLook</strong> for pre-merge code reviews and pair it with <strong>CodeStamp</strong> (included on Pro, Team, and Enterprise plans at 0 AI credits; requires a 23step account to stamp and view) to attach a single live review &amp; replay card onto pull requests. Turn on any 23step plugin below or in the Marketplace.</p>
    <div class="mp-hero-actions" data-mp-empty-actions>
      <a class="btn btn-sm" href="/app/marketplace">Browse Marketplace →</a>
    </div>
  </div>
</section>

{{if .AutoDocs}}
<section class="card stack-sm">
  <div class="mp-section-head">
    <div>
      <h2>Recent Auto-LastLook Reviews</h2>
      <p class="muted">Generated automatically on your first pushed or PR sessions.</p>
    </div>
  </div>
  <div class="mp-candidates-list">
    {{range .AutoDocs}}
    <div class="mp-candidate-row">
      <div class="mp-candidate-info">
        <a href="/app/marketplace/lastlook/{{.SessionID}}"><strong>{{.Title}}</strong></a>
        <span class="muted"><code>{{.SessionID}}</code>{{if .Verdict}} · {{.Verdict}}{{end}}</span>
      </div>
      <a class="ghost btn btn-xs" href="/app/marketplace/lastlook/{{.SessionID}}">Open LastLook →</a>
    </div>
    {{end}}
  </div>
</section>
{{end}}

{{if .Starters}}
<section class="mp-section">
  <div class="mp-section-head">
    <div>
      <h2>Popular plugins to start with</h2>
      <p class="muted">Included in your plan — turn on in one click, or explore all plugins and AI credit details in <a href="/app/marketplace">Marketplace</a>.</p>
    </div>
  </div>
  <div class="mp-dir-grid mp-starters-grid">
    {{range .Starters}}
    <article class="card mp-dir-tile{{if eq .Slug "codestamp"}} is-recommended{{end}}"
      data-plugin-tile="{{.Slug}}"
      data-plugin-name="{{.Spec.Name}}"
      data-plugin-open-href="{{.OpenHref}}"
      data-plugin-free="{{if .Spec.Free}}1{{else}}0{{end}}"
      data-plugin-included="{{if .IsIncluded}}1{{else}}0{{end}}"
      data-plugin-credit-label="{{.CreditCostLabel}}"
      data-plugin-can-toggle="{{if and $.CanBilling .Spec.Available (not .RequiresPaidUpgrade) (or .Spec.Free .IsIncluded)}}1{{else}}0{{end}}">
      <div class="mp-dir-tile-top">
        <span class="mp-icon-badge mp-icon-sm is-{{.Spec.Tone}}" aria-hidden="true">{{pluginIconSVG .Spec.ID}}</span>
        <div class="mp-dir-tile-meta">
          <div class="mp-dir-name-row">
            <h3>{{.Spec.Name}}</h3>
            <span class="mp-cost-pill{{if .Spec.Free}} is-free{{end}}">{{.CreditBadge}}</span>
          </div>
          <div class="mp-dir-meta-sub">
            <span class="mp-dir-cat-label">{{.Spec.Category}}</span>
            {{if eq .Slug "codestamp"}}<span class="mp-recommended-pill">{{if .RequiresPaidUpgrade}}Paid plans{{else}}Start here{{end}}</span>{{end}}
          </div>
        </div>
      </div>
      <p class="mp-dir-desc">{{.Spec.Tagline}}</p>
      <div class="mp-dir-foot">
        {{if .RequiresPaidUpgrade}}
          <a class="btn btn-xs" href="/app/billing?plan=pro" title="CodeStamp requires a Pro, Team, or Enterprise plan" data-plugin-tip="CodeStamp requires a Pro, Team, or Enterprise plan">Upgrade to Pro →</a>
        {{else if $.CanBilling}}
        <form method="POST" action="/app/marketplace/plugins/{{.Slug}}/subscribe" data-plugin-toggle-form="{{.Slug}}" data-plugin-toggle-action="on">
          <button class="btn btn-xs" type="submit" title="Enable {{.Spec.Name}}{{if .Spec.Free}} (Free · 0 credits){{else if .Spec.PaidPlanOnly}} (Included on paid plans · 0 credits){{else}} — {{.CreditCostLabel}} from your shared monthly pool{{end}}" data-plugin-tip="Enable {{.Spec.Name}}{{if .Spec.Free}} (Free · 0 credits){{else if .Spec.PaidPlanOnly}} (Included on paid plans · 0 credits){{else}} — {{.CreditCostLabel}} from your shared monthly pool{{end}}">{{if .Spec.Free}}Enable free{{else}}Enable{{end}}</button>
        </form>
        {{end}}
        <a class="ghost btn btn-xs mp-details-btn" href="/app/marketplace#plugin-{{.Slug}}">Details</a>
      </div>
    </article>
    {{end}}
  </div>
</section>
{{end}}
</main>
</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))

var marketplaceCatalogTmpl = template.Must(template.New("mp_catalog").Funcs(marketplaceFuncs).Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>Marketplace · 23step</title>
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap wide stack">
{{if .NoticeIsQuota}}
<section class="card mp-notice is-credit-alert" role="alert" data-credit-alert>
  <div class="mp-credit-alert-row">
    <div class="mp-credit-alert-copy">
      <div class="mp-credit-alert-head">
        <span class="mp-credit-alert-pill">{{if eq .AICreditsRemaining 0}}Out of AI credits{{else}}Not enough AI credits{{end}}</span>
        <strong>{{if eq .AICreditsRemaining 0}}You're out of AI credits{{else}}Not enough AI credits{{if .QuotaPluginName}} to run {{.QuotaPluginName}}{{end}}{{end}}</strong>
      </div>
      <p>
        {{if .AICreditsUnlimited}}
          Your organization hit an AI credit check. Refresh or try running again.
        {{else if eq .AICreditsRemaining 0}}
          Your organization has used all <strong>{{.AICreditsUsed}} / {{.AICreditsLimit}} monthly AI credits</strong> on the <strong>{{.PlanName}}</strong> plan (<strong>0 left</strong>){{if .QuotaPluginName}}, so <strong>{{.QuotaPluginName}}</strong>{{if eq .QuotaDepth "deep"}} (Deep){{end}} ({{.QuotaRequiredLabel}}) couldn't run{{end}}. Credits reset on <strong>{{.CreditsResetDate}} (UTC)</strong>.
        {{else}}
          Your organization has <strong>{{.AICreditsRemaining}} AI credit{{if ne .AICreditsRemaining 1}}s{{end}} left</strong> ({{.AICreditsUsed}} / {{.AICreditsLimit}} used on the <strong>{{.PlanName}}</strong> plan){{if .QuotaPluginName}}, and <strong>{{.QuotaPluginName}}</strong>{{if eq .QuotaDepth "deep"}} (Deep){{end}} requires <strong>{{.QuotaRequiredLabel}}</strong>{{end}}. Credits reset on <strong>{{.CreditsResetDate}} (UTC)</strong>.
        {{end}}
      </p>
    </div>
    <div class="mp-credit-alert-actions">
      <a class="btn btn-sm" href="/app/billing#extra-credits">Buy extra credits →</a>
      <a class="ghost btn btn-sm" href="/app/billing">Upgrade plan in Billing →</a>
    </div>
  </div>
</section>
{{else if .Notice}}
<section class="card mp-notice"><p>{{.Notice}}</p></section>
{{end}}

<section class="card mp-hero">
  <div class="mp-hero-copy">
    <span class="kicker">23step Marketplace</span>
    <h1>Marketplace</h1>
    <p class="mp-hero-lede">All <strong>{{.AvailDirCount}} 1st-party plugins</strong> are built by 23step — AI review, security, and release plugins share your plan's monthly AI credits, and paid plans (Pro, Team, Enterprise) include <strong>CodeStamp</strong> live PR cards at 0 credits.</p>
    <div class="mp-hero-actions" data-mp-hero-actions data-can-billing="{{if $.CanBilling}}1{{else}}0{{end}}">
      {{if gt .ActivePluginCount 0}}
        <a class="btn btn-sm" href="/app/plugins" data-mp-open-plugins title="Plugins — Open your enabled plugin workspaces" data-plugin-tip="Plugins — Open your enabled plugin workspaces">Open Plugins ({{.ActivePluginCount}} active) →</a>
      {{end}}
      {{if and $.CanBilling (not .AllAIEnabled)}}
        <form method="POST" action="/app/marketplace/plugins/bundle/subscribe" data-mp-enable-all-form data-plugin-toggle-form="bundle" data-plugin-toggle-action="on">
          <input type="hidden" name="return_to" value="marketplace">
          <button class="ghost btn btn-sm" type="submit" data-enable-all-btn title="Enable all AI plugins in one click using your shared monthly credit pool" data-plugin-tip="Enable all AI plugins in one click using your shared monthly credit pool">Enable all AI plugins</button>
        </form>
      {{end}}
      <a class="ghost btn btn-sm" href="#how-credits-work" data-mp-credits-link>How credits work</a>
    </div>
  </div>
  <div class="mp-credits-card{{if .AICreditsExhausted}} is-exhausted{{end}}" aria-label="Monthly AI credits status">
    <div class="mp-credits-card-head">
      <span class="mp-tier-label">Your AI credits</span>
      <div class="mp-credits-head-pills">
        {{if .AICreditsExhausted}}<span class="mp-credits-exhausted-pill">Out of credits</span>{{end}}
        <span class="mp-plan-pill{{if .OrgPaid}} is-paid{{end}}">{{.PlanName}} plan</span>
      </div>
    </div>
    {{if .AICreditsUnlimited}}
      <div class="mp-credits-main"><strong>Unlimited</strong><span class="mp-credits-used">{{.AICreditsLabel}} used this month</span></div>
    {{else}}
      <div class="mp-credits-main"><strong>{{.AICreditsRemaining}} left</strong><span class="mp-credits-used">{{.AICreditsLabel}} used{{if gt .AICreditsExtra 0}} · +{{.AICreditsExtra}} extra{{else}} this month{{end}}</span></div>
      <div class="mp-credits-bar" role="progressbar" aria-valuenow="{{.AICreditsUsed}}" aria-valuemin="0" aria-valuemax="{{.AICreditsLimit}}"><span style="width:{{.AICreditsPct}}%"></span></div>
    {{end}}
    <div class="mp-credits-card-foot">
      <span>Resets {{.CreditsResetDate}} (UTC) · {{if gt .AICreditsExtra 0}}Extra credits never expire{{else}}Zero overages{{end}}</span>
      {{if .AICreditsUnlimited}}<a href="/app/billing">Billing &amp; plans →</a>{{else}}<a href="/app/billing#extra-credits">Buy extra credits →</a>{{end}}
    </div>
  </div>
</section>

<section class="card mp-credits-guide" id="how-credits-work">
  <div class="mp-credits-guide-head">
    <h2>How AI credits work</h2>
    <span class="muted">One simple monthly pool across all AI plugins — no per-plugin fees.</span>
  </div>
  <div class="mp-credits-steps">
    <div class="mp-credits-step">
      <span class="mp-step-num">1</span>
      <div>
        <strong>One shared monthly pool</strong>
        <p class="muted">Your organization shares one monthly credit balance across every enabled AI plugin:</p>
        <div class="mp-plan-strip">
          <a class="mp-plan-chip{{if eq .PlanID "free"}} is-current{{end}}" href="/app/billing"><span>Free</span><strong>20 / mo</strong></a>
          <a class="mp-plan-chip{{if eq .PlanID "pro"}} is-current{{end}}" href="/app/billing"><span>Pro · $20</span><strong>150 / mo</strong></a>
          <a class="mp-plan-chip{{if eq .PlanID "team"}} is-current{{end}}" href="/app/billing"><span>Team · $80</span><strong>600 / mo</strong></a>
          <a class="mp-plan-chip{{if eq .PlanID "enterprise"}} is-current{{end}}" href="/app/billing"><span>Enterprise</span><strong>{{if and (eq .PlanID "enterprise") (gt .AICreditsLimit 0)}}{{.AICreditsLimit}} / mo{{else}}Unlimited{{end}}</strong></a>
        </div>
      </div>
    </div>
    <div class="mp-credits-step">
      <span class="mp-step-num">2</span>
      <div>
        <strong>Simple cost per AI report</strong>
        <ul class="mp-cost-breakdown">
          <li><span class="mp-cost-tag is-free">0 cr</span><span>CodeStamp (Pro, Team &amp; Enterprise), turning plugins on/off, viewing &amp; sharing reports</span></li>
          <li><span class="mp-cost-tag">1 cr</span><span>LastLook, DebtRadar, Polygraph, SchemaWatch, Stride, ShipLog, GuideCraft, TechRadar</span></li>
          <li><span class="mp-cost-tag is-deep">2 cr</span><span>Aegis (security), TestForge (E2E suites), Skilled (reusable skills)</span></li>
          <li><span class="mp-cost-tag is-deep">2× cr</span><span>Optional Deep analysis mode on LastLook, Aegis, TestForge, ADR, and Skilled (switchable anytime)</span></li>
        </ul>
      </div>
    </div>
    <div class="mp-credits-step">
      <span class="mp-step-num">3</span>
      <div>
        <strong>Resets monthly, zero surprise bills</strong>
        <p class="muted">Monthly plan credits reset on the <strong>1st of every month (UTC)</strong>. If you hit 0, automatic runs pause cleanly with <strong>no overage charges</strong> and all existing reports stay readable. Need extra capacity without upgrading? <a href="/app/billing#extra-credits">Buy non-expiring extra credit packs</a> anytime (100 for $15, 300 for $40, or 1,000 for $120) — monthly credits burn first and extra credits roll over indefinitely.{{if gt .AutoLastLookRemaining 0}} New orgs also get up to 5 auto-LastLook runs on their first pushed/PR sessions.{{end}}</p>
      </div>
    </div>
  </div>
</section>

<section class="mp-section mp-directory" id="mp-directory">
  <div class="mp-dir-header">
    <div class="mp-dir-title-group" data-mp-dir-title-group>
      <h2>All Plugins</h2>
      <span class="count-pill">{{.AvailDirCount}}</span>
      {{if gt .ActivePluginCount 0}}<span class="mp-dir-active-pill" data-mp-active-pill>{{.ActivePluginCount}} enabled</span>{{end}}
    </div>
    <div class="mp-dir-controls">
      <div class="mp-dir-filters" role="group" aria-label="Filter plugins by category">
        <button type="button" class="mp-filter-pill is-on" data-dir-filter="all">All</button>
        <button type="button" class="mp-filter-pill" data-dir-filter="review">Review &amp; Quality</button>
        <button type="button" class="mp-filter-pill" data-dir-filter="security">Security</button>
        <button type="button" class="mp-filter-pill" data-dir-filter="docs">Docs &amp; Release</button>
        <button type="button" class="mp-filter-pill" data-dir-filter="workflows">Workflows</button>
      </div>
      <div class="mp-dir-search-box">
        <svg viewBox="0 0 16 16" aria-hidden="true"><circle cx="7" cy="7" r="4.5" fill="none" stroke="currentColor" stroke-width="1.4"/><path d="M10.4 10.4L13.5 13.5" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round"/></svg>
        <input id="mp-dir-search" type="search" placeholder="Search plugins…" autocomplete="off" aria-label="Search plugins">
      </div>
    </div>
  </div>

  <div class="mp-dir-grid">
    {{range .Directory}}
    <article class="card mp-dir-tile{{if .Subscribed}} is-subscribed{{end}}{{if eq .Slug "codestamp"}} is-recommended{{end}}{{if not .Spec.Available}} is-soon{{end}}"
      data-plugin-tile="{{.Slug}}"
      data-plugin-name="{{.Spec.Name}}"
      data-plugin-open-href="{{.OpenHref}}"
      data-plugin-free="{{if .Spec.Free}}1{{else}}0{{end}}"
      data-plugin-included="{{if .IsIncluded}}1{{else}}0{{end}}"
      data-plugin-credit-label="{{.CreditCostLabel}}"
      data-plugin-has-stripe="{{if .HasStripeSub}}1{{else}}0{{end}}"
      data-plugin-can-toggle="{{if and $.CanBilling .Spec.Available (not .RequiresPaidUpgrade) (or .Spec.Free .IsIncluded) (not .HasStripeSub)}}1{{else}}0{{end}}"
      data-dir-cat="{{.CategoryKey}}"
      data-dir-search="{{.SearchText}}">
      <div class="mp-dir-tile-top">
        <span class="mp-icon-badge mp-icon-sm is-{{.Spec.Tone}}" aria-hidden="true">{{pluginIconSVG .Spec.ID}}</span>
        <div class="mp-dir-tile-meta">
          <div class="mp-dir-name-row">
            <h3><a class="mp-card-title-link" href="#plugin-{{.Slug}}" data-open-plugin-detail="{{.Slug}}">{{.Spec.Name}}</a></h3>
            {{if .Spec.Free}}
              <span class="mp-cost-pill is-free">Free</span>
            {{else if .RequiresPaidUpgrade}}
              <span class="mp-cost-pill">Paid plans</span>
            {{else if .IsIncluded}}
              <span class="mp-cost-pill">{{.CreditBadge}}</span>
            {{else}}
              <span class="mp-cost-pill">${{.Spec.MonthlyUSD}}/mo</span>
            {{end}}
          </div>
          <div class="mp-dir-meta-sub">
            <span class="mp-dir-cat-label">{{.Spec.Category}}</span>
            {{if and .Spec.Publisher (ne .Spec.Publisher "Built by 23step")}}<span class="mp-publisher-pill">{{.Spec.Publisher}}</span>{{end}}
            {{if .Spec.EnterpriseAdminOnly}}<span class="mp-publisher-pill">Enterprise Admin</span>{{end}}
            {{if eq .Slug "codestamp"}}<span class="mp-recommended-pill">{{if .RequiresPaidUpgrade}}Paid plans{{else}}Start here{{end}}</span>{{end}}
            {{if .Subscribed}}<span class="mp-live-pill">Enabled</span>{{end}}
          </div>
        </div>
      </div>
      <p class="mp-dir-desc">{{.Spec.Tagline}}</p>
      <div class="mp-dir-foot">
        {{if .Subscribed}}
          <a class="btn btn-xs" href="{{.OpenHref}}" title="{{.Spec.Name}} — Open in Plugins" data-plugin-tip="{{.Spec.Name}} — Open in Plugins">Open →</a>
          {{if $.CanBilling}}
            {{if .CancelAtPeriodEnd}}
              <span class="mp-status-warn">Ends {{.PeriodEndLabel}}</span>
            {{else if not .HasStripeSub}}
              <form method="POST" action="/app/marketplace/plugins/{{.Slug}}/unsubscribe" data-plugin-toggle-form="{{.Slug}}" data-plugin-toggle-action="off">
                <input type="hidden" name="return_to" value="marketplace">
                <button class="ghost btn btn-xs mp-danger-ghost" type="submit" title="Turn off {{.Spec.Name}} — Existing reports stay readable" data-plugin-tip="Turn off {{.Spec.Name}} — Existing reports stay readable">Turn off</button>
              </form>
            {{end}}
          {{end}}
        {{else if .Spec.Available}}
          {{if .RequiresPaidUpgrade}}
            <a class="btn btn-xs" href="/app/billing?plan=pro" title="CodeStamp requires a Pro, Team, or Enterprise plan" data-plugin-tip="CodeStamp requires a Pro, Team, or Enterprise plan">Upgrade to Pro →</a>
          {{else if $.CanBilling}}
            {{if .Spec.Free}}
            <form method="POST" action="/app/marketplace/plugins/{{.Slug}}/subscribe" data-plugin-toggle-form="{{.Slug}}" data-plugin-toggle-action="on">
              <button class="btn btn-xs" type="submit" title="Enable {{.Spec.Name}} (Free · 0 credits)" data-plugin-tip="Enable {{.Spec.Name}} (Free · 0 credits)">Enable free</button>
            </form>
            {{else if .IsIncluded}}
            <form method="POST" action="/app/marketplace/plugins/{{.Slug}}/subscribe" data-plugin-toggle-form="{{.Slug}}" data-plugin-toggle-action="on">
              <button class="btn btn-xs" type="submit" title="Enable {{.Spec.Name}}{{if .Spec.PaidPlanOnly}} (Included on paid plans · 0 credits){{else}} — {{.CreditCostLabel}} from your shared monthly pool{{end}}" data-plugin-tip="Enable {{.Spec.Name}}{{if .Spec.PaidPlanOnly}} (Included on paid plans · 0 credits){{else}} — {{.CreditCostLabel}} from your shared monthly pool{{end}}">Enable</button>
            </form>
            {{else}}
            <form method="POST" action="/app/marketplace/plugins/{{.Slug}}/subscribe">
              <input type="hidden" name="tier" value="starter">
              <button class="btn btn-xs" type="submit">Subscribe · ${{.Spec.MonthlyUSD}}/mo</button>
            </form>
            {{end}}
          {{else}}
            <span class="mp-dir-unlock-note">Sign in to enable</span>
          {{end}}
        {{else}}
          <span class="mp-dir-unlock-note">Coming soon</span>
        {{end}}
        <a class="ghost btn btn-xs mp-details-btn" href="#plugin-{{.Slug}}" data-open-plugin-detail="{{.Slug}}" title="{{.Spec.Name}} Details — View full overview, use cases, and AI credit cost" data-plugin-tip="{{.Spec.Name}} Details — View full overview, use cases, and AI credit cost">Details</a>
      </div>
    </article>
    {{end}}
  </div>
  <p id="mp-dir-empty" class="muted mp-dir-empty" hidden>No plugins match that filter.</p>
</section>

<div class="mp-detail-backdrop" data-plugin-detail-backdrop aria-hidden="true">
  {{range .Details}}
  <section id="plugin-{{.Slug}}" class="card mp-plugin-detail"
    data-plugin-detail="{{.Slug}}"
    data-plugin-name="{{.Spec.Name}}"
    data-plugin-open-href="{{.OpenHref}}"
    data-plugin-free="{{if .Spec.Free}}1{{else}}0{{end}}"
    data-plugin-included="{{if .IsIncluded}}1{{else}}0{{end}}"
    data-plugin-credit-label="{{.CreditCostLabel}}"
    data-plugin-has-stripe="{{if .HasStripeSub}}1{{else}}0{{end}}"
    data-plugin-can-toggle="{{if and $.CanBilling .Spec.Available (not .RequiresPaidUpgrade) (or .Spec.Free .IsIncluded) (not .HasStripeSub)}}1{{else}}0{{end}}"
    role="dialog" aria-modal="true" aria-labelledby="modal-title-{{.Slug}}" tabindex="-1">
    <div class="mp-detail-topbar">
      <div class="mp-detail-crumb">
        <span class="mp-icon-badge mp-icon-xs is-{{.Spec.Tone}}" aria-hidden="true">{{pluginIconSVG .Spec.ID}}</span>
        <span class="mp-detail-kicker">{{.Spec.Category}}</span>
      </div>
      <button type="button" class="mp-modal-close-btn" data-close-plugin-detail aria-label="Close details"><svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" aria-hidden="true"><path d="M4 4l8 8M12 4l-8 8"/></svg></button>
    </div>
    <div class="mp-detail-body">
      <div class="mp-detail-main">
        <div class="mp-detail-head">
          <h2 id="modal-title-{{.Slug}}">{{.Spec.Name}}</h2>
          {{if .Spec.Publisher}}<span class="mp-publisher-pill">{{.Spec.Publisher}}</span>{{end}}
        </div>
        <p class="mp-tagline">{{.Spec.Tagline}}</p>
        <p class="muted mp-desc">{{.Spec.Description}}</p>

        {{if .Spec.UseCases}}
        <div class="mp-usecases">
          <span class="mp-usecases-kicker">Use cases</span>
          <ul class="mp-usecases-list">
            {{range .Spec.UseCases}}<li>{{.}}</li>{{end}}
          </ul>
        </div>
        {{end}}
        <div class="chips">
          {{range .Spec.Highlights}}<span class="chip">{{.}}</span>{{end}}
        </div>
      </div>

      <aside class="mp-detail-aside">
        {{if .Spec.Free}}
        <div class="mp-aside-head">
          <span class="mp-aside-kicker">Free Plugin</span>
          <div class="mp-aside-price">
            <span class="mp-price-main" data-modal-aside-price>Free</span>
            <span class="mp-price-sub">0 AI credits · Included on every plan</span>
          </div>
        </div>
        <ul class="mp-detail-facts">
          <li>Free on every plan — uses 0 AI credits</li>
          <li>Toggleable per org, team, squad, or individual in Settings</li>
        </ul>
        {{else if .Spec.PaidPlanOnly}}
        <div class="mp-aside-head">
          <span class="mp-aside-kicker">{{if .RequiresPaidUpgrade}}Paid Plan Plugin{{else}}Included in {{$.PlanName}} Plan{{end}}</span>
          <div class="mp-aside-price">
            <span class="mp-price-main" data-modal-aside-price>{{if .RequiresPaidUpgrade}}Pro+{{else}}Included{{end}}</span>
            <span class="mp-price-sub">0 AI credits · Pro, Team &amp; Enterprise</span>
          </div>
        </div>
        <ul class="mp-detail-facts">
          <li>Included on paid Cloud plans (Pro, Team, Enterprise) at 0 AI credits</li>
          <li>Requires a 23step account to create CodeStamps and to view clicked replay links</li>
          <li>Toggleable per org, team, squad, or individual in Settings</li>
        </ul>
        {{else if .IsIncluded}}
        <div class="mp-aside-head">
          <span class="mp-aside-kicker">{{if .Spec.EnterpriseAdminOnly}}Enterprise Admin Only{{else if .Spec.EnterpriseOnly}}Enterprise Governance{{else}}Included in {{$.PlanName}} Plan{{end}}</span>
          <div class="mp-aside-price">
            <span class="mp-price-main" data-modal-aside-price>{{if and .Spec.EnterpriseOnly (not $.IsEnterprise)}}Enterprise{{else}}Included{{end}}</span>
            <span class="mp-price-sub">{{.CreditCostLabel}}</span>
          </div>
        </div>
        {{if $.AICreditsExhausted}}
        <div class="mp-aside-credit-alert" role="alert">
          <strong>Out of AI credits</strong>
          <span>{{$.AICreditsLabel}} used (0 left). New runs are paused until {{$.CreditsResetDate}} (UTC).</span>
          <a href="/app/billing#extra-credits">Buy extra credits →</a>
          <a href="/app/billing">Upgrade plan in Billing →</a>
        </div>
        {{end}}
        <ul class="mp-detail-facts">
          <li><strong>{{$.AICreditsLabel}}</strong> used this month across your org</li>
          <li>Turning a plugin on or off costs 0 credits — credits are only used when generating a report</li>
          <li>No extra subscription or card required · <a href="/app/billing">Billing &amp; plans</a></li>
        </ul>
        {{else}}
        <div class="mp-aside-head">
          <span class="mp-aside-kicker">{{.BillingSpec.Name}} Pricing</span>
          <div class="mp-aside-price">
            <span class="mp-price-main" data-modal-aside-price>${{.BillingSpec.MonthlyUSD}}<small>/mo</small></span>
            <span class="mp-price-sub">Separate add-on subscription</span>
          </div>
        </div>
        <ul class="mp-detail-facts">
          <li>Flat monthly cap — zero metered overage fees</li>
          <li>Base <strong>{{$.PlanName}}</strong> plan stays unaffected</li>
        </ul>
        {{end}}

        <div class="mp-aside-actions" data-mp-aside-actions>
        {{if .Subscribed}}
          <a class="btn btn-sm" href="{{.OpenHref}}">Open {{.Spec.Name}} →</a>
          {{if .Spec.Free}}
            <span class="mp-sub-active-pill">✓ Free · Enabled</span>
            {{if $.CanBilling}}<form method="POST" action="/app/marketplace/plugins/{{.Slug}}/unsubscribe" data-plugin-toggle-form="{{.Slug}}" data-plugin-toggle-action="off"><input type="hidden" name="return_to" value="marketplace"><button class="ghost btn btn-xs mp-danger-ghost" type="submit">Turn off {{.Spec.Name}}</button></form>{{end}}
          {{else if .CancelAtPeriodEnd}}
            <span class="mp-status-warn">Cancels {{.PeriodEndLabel}}</span>
            {{if $.CanBilling}}<form method="POST" action="/app/marketplace/plugins/{{.BillingPluginID}}/resume"><button class="ghost btn btn-xs" type="submit">Resume subscription</button></form>{{end}}
          {{else if and .IsIncluded (not .HasStripeSub)}}
            <span class="mp-sub-active-pill">✓ Enabled · {{.CreditCostLabel}}</span>
            {{if $.CanBilling}}<form method="POST" action="/app/marketplace/plugins/{{.Slug}}/unsubscribe" data-plugin-toggle-form="{{.Slug}}" data-plugin-toggle-action="off"><input type="hidden" name="return_to" value="marketplace"><button class="ghost btn btn-xs mp-danger-ghost" type="submit">Turn off {{.Spec.Name}}</button></form>{{end}}
          {{else}}
            <span class="mp-sub-active-pill">✓ {{.TierBadge}} ({{.UsedDocs}}/{{.IncludedDocs}} used)</span>
            {{if and $.CanBilling .BillingSpec.Tiers}}
            <form method="POST" action="/app/marketplace/plugins/{{.BillingPluginID}}/subscribe" class="mp-tier-form" data-modal-tier-form data-modal-tier-mode="switch">
              <input type="hidden" name="tier" value="growth" data-modal-tier-input>
              <div class="mp-tier-picker" role="group" aria-label="Choose tier">
                {{range .BillingSpec.Tiers}}
                <button type="button" class="mp-tier-opt{{if eq .ID "growth"}} is-selected{{end}}" data-modal-tier-opt="{{.ID}}" data-tier-name="{{.Name}}" data-tier-price="{{.MonthlyUSD}}" aria-pressed="{{if eq .ID "growth"}}true{{else}}false{{end}}">
                  <span class="mp-tier-opt-name">{{.Name}}</span>
                  <span class="mp-tier-opt-cap">{{formatDocs .IncludedMonthlyDocs}}/mo</span>
                  <strong class="mp-tier-opt-price">${{.MonthlyUSD}}</strong>
                </button>
                {{end}}
              </div>
              <button class="btn btn-xs" type="submit" data-modal-tier-submit>Switch / Upgrade Tier</button>
            </form>
            {{end}}
            {{if $.CanBilling}}<form method="POST" action="/app/marketplace/plugins/{{.BillingPluginID}}/unsubscribe"><input type="hidden" name="return_to" value="marketplace"><button class="ghost btn btn-xs mp-danger-ghost" type="submit">Unsubscribe</button></form>{{end}}
          {{end}}
        {{else if .Spec.Available}}
          {{if .RequiresPaidUpgrade}}
            <a class="btn btn-sm" href="/app/billing?plan=pro">Upgrade to Pro →</a>
          {{else if $.CanBilling}}
            {{if .Spec.Free}}
            <form method="POST" action="/app/marketplace/plugins/{{.Slug}}/subscribe" data-plugin-toggle-form="{{.Slug}}" data-plugin-toggle-action="on">
              <button class="btn btn-sm" type="submit">Enable {{.Spec.Name}} (Free)</button>
            </form>
            {{else if .IsIncluded}}
            <form method="POST" action="/app/marketplace/plugins/{{.Slug}}/subscribe" data-plugin-toggle-form="{{.Slug}}" data-plugin-toggle-action="on">
              <button class="btn btn-sm" type="submit">Enable {{.Spec.Name}}</button>
            </form>
            {{else}}
              <form method="POST" action="/app/marketplace/plugins/{{.BillingPluginID}}/subscribe" class="mp-tier-form" data-modal-tier-form data-modal-tier-mode="subscribe">
                <input type="hidden" name="tier" value="starter" data-modal-tier-input>
                {{if .BillingSpec.Tiers}}
                <div class="mp-tier-picker" role="group" aria-label="Choose tier">
                  {{range .BillingSpec.Tiers}}
                  <button type="button" class="mp-tier-opt{{if eq .ID "starter"}} is-selected{{end}}" data-modal-tier-opt="{{.ID}}" data-tier-name="{{.Name}}" data-tier-price="{{.MonthlyUSD}}" aria-pressed="{{if eq .ID "starter"}}true{{else}}false{{end}}">
                    <span class="mp-tier-opt-name">{{.Name}}</span>
                    <span class="mp-tier-opt-cap">{{formatDocs .IncludedMonthlyDocs}}/mo</span>
                    <strong class="mp-tier-opt-price">${{.MonthlyUSD}}</strong>
                  </button>
                  {{end}}
                </div>
                {{end}}
                <button class="btn btn-sm" type="submit" data-modal-tier-submit>Subscribe · ${{.BillingSpec.MonthlyUSD}}/mo</button>
              </form>
            {{end}}
          {{else}}
            <span class="muted">Sign in to enable</span>
          {{end}}
        {{else}}
          <button class="ghost btn btn-sm" type="button" disabled>Coming soon</button>
        {{end}}
        </div>
      </aside>
    </div>
  </section>
  {{end}}
</div>

<section class="card mp-dev-callout">
  <div>
    <strong>Build your own plugin</strong>
    <p class="muted">External developers can build plugins using the 23step data stream and create their own billing models—free, flat-rate tiers, or custom enterprise plans.</p>
  </div>
  <a class="ghost btn btn-sm" href="https://23step.com/docs#plugins" target="_blank" rel="noopener">Developer docs →</a>
</section>
</main>
`+marketplaceModalScript+`</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))

var lastlookFeedTmpl = template.Must(template.New("lastlook_feed").Funcs(marketplaceFuncs).Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>LastLook · Plugins</title>
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap wide stack">
`+marketplaceSubbarPartial+`
{{if .Subbar.QuotaExhausted}}
<section class="card mp-notice is-credit-alert" role="alert" data-credit-alert>
  <div class="mp-credit-alert-row">
    <div class="mp-credit-alert-copy">
      <div class="mp-credit-alert-head">
        <span class="mp-credit-alert-pill">{{if eq .CreditsRemaining 0}}Out of AI credits{{else}}Not enough AI credits{{end}}</span>
        <strong>{{if eq .CreditsRemaining 0}}You're out of AI credits{{else}}Not enough AI credits for LastLook{{end}}</strong>
      </div>
      <p>Your organization has used <strong>{{.Subbar.UsedDocs}} / {{.Subbar.IncludedDocs}} monthly AI credits</strong> on the <strong>{{.PlanName}}</strong> plan (<strong>{{.CreditsRemaining}} left</strong>). New LastLook runs are paused until <strong>{{.CreditsResetDate}} (UTC)</strong> — existing reports remain readable.</p>
    </div>
    <div class="mp-credit-alert-actions">
      <a class="btn btn-sm" href="/app/billing#extra-credits">Buy extra credits →</a>
      <a class="ghost btn btn-sm" href="/app/billing">Upgrade plan in Billing →</a>
    </div>
  </div>
</section>
{{end}}
{{if .Notice}}<section class="card mp-notice"><p>{{.Notice}}</p></section>{{end}}
<section class="card steps-toolbar">
  <div class="steps-toolbar-top">
    <div class="steps-heading-group">
      <div class="steps-heading"><h1 class="mp-ws-h1"><span class="mp-icon-badge mp-icon-sm is-{{.Subbar.CurrentTone}}" aria-hidden="true">{{.Subbar.CurrentIconSVG}}</span><span>LastLook</span></h1>{{if .Items}}<span class="count-pill">{{len .Items}}</span>{{end}}</div>
      <div class="steps-scope-row">
        <span class="steps-scope-desc">{{if eq .View "squad"}}Shared LastLook reviews listed in your squads{{else if eq .View "team"}}Shared LastLook reviews listed in your teams{{else if eq .View "org"}}Shared LastLook reviews listed across your organization{{else if eq .View "shared"}}Shared LastLook reviews recorded by {{.Author}}{{else}}One last look before merge for completed 23step sessions — built by 23step.{{end}}</span>
        <details class="steps-guide">
          <summary>Filter &amp; sharing guide</summary>
          <div class="steps-guide-grid">
            <div class="guide-item"><strong>Feed (Mine / Squad / Team / Org)</strong><span>Chooses which LastLook feed you browse. <code>Mine</code> shows reviews you own; shared feeds show reviews listed for that group.</span></div>
            <div class="guide-item"><strong>Link access (Visibility)</strong><span>Controls who can open LastLook by URL: <code>private</code> (you), <code>squad</code>, <code>team</code>, <code>org</code>, or <code>public</code> (anyone with the link).</span></div>
            <div class="guide-item"><strong>Listed in (Discoverability)</strong><span>Controls whether a shared LastLook appears in Squad/Team/Org feeds &amp; search, or stays <code>hidden</code> (unlisted, direct-link only).</span></div>
            <div class="guide-item"><strong>Independent from raw runs</strong><span>Sharing a LastLook with Squad, Team, Org, or Public grants access to the synthesized review and its curated Visual Proof without exposing private raw session runs.</span></div>
          </div>
        </details>
      </div>
    </div>
    <nav class="steps-views" aria-label="LastLook feed scope">
      <div class="seg" role="group">
        <a class="seg-btn{{if eq .View "mine"}} is-on{{end}}" href="{{.Filter.WithView "mine"}}">Mine</a>
        <a class="seg-btn{{if eq .View "squad"}} is-on{{end}}" href="{{.Filter.WithView "squad"}}">Squad</a>
        <a class="seg-btn{{if eq .View "team"}} is-on{{end}}" href="{{.Filter.WithView "team"}}">Team</a>
        <a class="seg-btn{{if eq .View "org"}} is-on{{end}}" href="{{.Filter.WithView "org"}}">Org</a>
      </div>
    </nav>
  </div>
  <form id="lastlook-filter-form" class="steps-search" method="GET" action="/app/marketplace/lastlook" role="search">
    {{if ne .View "shared"}}<input type="hidden" name="view" value="{{.View}}">{{end}}
    <div class="steps-search-row">
      <div class="search-combo">
        <svg class="search-combo-icon" viewBox="0 0 16 16" aria-hidden="true"><circle cx="7" cy="7" r="4.5" fill="none" stroke="currentColor" stroke-width="1.4"/><path d="M10.4 10.4L13.5 13.5" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round"/></svg>
        <input class="input-search" type="search" name="q" value="{{.Query}}" placeholder="Search LastLook reviews by title, verdict, findings, repo, file diff, or session ID…" autocomplete="off">
        <button type="submit" class="btn-search-go">Search</button>
      </div>
      {{if .Filter.HasActiveFilters}}<a class="ghost btn btn-sm clear-all-link" href="{{.Filter.Clear}}">Clear</a>{{end}}
    </div>
    <div class="steps-facets-row">
      <label class="facet-pill{{if .Visibility}} is-active{{end}}" title="Link access (Visibility) — who can open LastLook"><span class="facet-kicker">Access</span><select class="input-visibility" name="visibility" data-lastlook-autosubmit="1" aria-label="Visibility"><option value=""{{if not .Visibility}} selected{{end}}>Any visibility</option><option value="private"{{if eq .Visibility "private"}} selected{{end}}>Private (owner only)</option><option value="squad"{{if eq .Visibility "squad"}} selected{{end}}>Squad members</option><option value="team"{{if eq .Visibility "team"}} selected{{end}}>Team members</option><option value="org"{{if eq .Visibility "org"}} selected{{end}}>Organization</option><option value="public"{{if eq .Visibility "public"}} selected{{end}}>Public (anyone w/ link)</option></select></label>
      <label class="facet-pill{{if .Discoverability}} is-active{{end}}" title="Discoverability — where LastLook is listed in shared feeds &amp; search"><span class="facet-kicker">Listed in</span><select class="input-discoverability" name="discoverability" data-lastlook-autosubmit="1" aria-label="Discoverability"><option value=""{{if not .Discoverability}} selected{{end}}>Any discoverability</option><option value="hidden"{{if eq .Discoverability "hidden"}} selected{{end}}>Unlisted (hidden)</option><option value="squad"{{if eq .Discoverability "squad"}} selected{{end}}>Squad feed</option><option value="team"{{if eq .Discoverability "team"}} selected{{end}}>Team feed</option><option value="org"{{if eq .Discoverability "org"}} selected{{end}}>Org feed</option></select></label>
      <label class="facet-pill facet-author{{if .Author}} is-active{{end}}" title="Filter by LastLook owner email"><span class="facet-kicker">Author</span><input class="input-author" name="author" value="{{.Author}}" list="lastlook-authors" placeholder="{{if ne .View "mine"}}Any member{{else}}Owner email{{end}}" autocomplete="off" aria-label="Author"></label>
      <datalist id="lastlook-authors">{{range .Authors}}<option value="{{.}}"></option>{{end}}</datalist>
    </div>
  </form>
  {{if .Filter.HasActiveFilters}}
  <div class="active-filter-strip">
    <div class="active-filter-pills">
      {{if .Query}}<a class="active-pill" href="{{.Filter.WithoutQuery}}"><span>Query: {{.Query}}</span><i aria-hidden="true">×</i></a>{{end}}
      {{if .Visibility}}<a class="active-pill" href="{{.Filter.WithVisibility .Visibility}}"><span>Access: {{.Visibility}}</span><i aria-hidden="true">×</i></a>{{end}}
      {{if .Discoverability}}<a class="active-pill" href="{{.Filter.WithDiscoverability .Discoverability}}"><span>Listed: {{.Discoverability}}</span><i aria-hidden="true">×</i></a>{{end}}
      {{if .Author}}<a class="active-pill" href="{{.Filter.WithoutAuthor}}"><span>Author: {{.Author}}</span><i aria-hidden="true">×</i></a>{{end}}
    </div>
  </div>
  {{end}}
</section>

{{if .Candidates}}
<section class="card mp-candidates-card">
  <div class="mp-candidates-head">
    <strong>Completed sessions ready to LastLook</strong>
    <span class="muted">Run LastLook on demand from your 7-day completed-session stream</span>
  </div>
  <div class="mp-candidates-list">
    {{range .Candidates}}
    <div class="mp-candidate-row">
      <div class="mp-candidate-info">
        <a href="/app/sessions/{{.SessionID}}"><strong>{{.Title}}</strong></a>
        <span class="muted"><code>{{.SessionID}}</code>{{if .RepoLabel}} · {{.RepoLabel}}{{end}} · {{.RunCount}} run(s) · {{.UpdatedAt}}</span>
      </div>
      <form method="POST" action="/app/marketplace/lastlook/{{.SessionID}}/generate">
        <button class="ghost btn btn-xs lastlook-trigger-btn" type="submit" title="LastLook — Find out one last look before merge: verdict, file-level diff triage, risk findings, and visual proof" data-plugin-tip="LastLook — Find out one last look before merge: verdict, file-level diff triage, risk findings, and visual proof">✦ LastLook session</button>
      </form>
    </div>
    {{end}}
  </div>
</section>
{{end}}

{{if not .Items}}
<section class="card empty">
  <h2>No LastLook reviews yet</h2>
  <p class="muted">Completed sessions appear here automatically based on your trigger mode, or click <strong>✦ LastLook session</strong> on any session in <a href="/app/sessions">Sessions</a>.</p>
</section>
{{else}}
<ul class="mp-lastlook-list">
  {{range .Items}}
  <li class="card mp-lastlook-card" data-session-id="{{.SessionID}}">
    <div class="mp-lastlook-card-head">
      <div>
        <div class="mp-lastlook-badges">
          <span class="lastlook-verdict-pill {{.VerdictClass}}">{{if eq .Status "ready"}}{{.Verdict}}{{else if .IsCreditLimitErr}}Out of AI credits{{else if eq .Status "failed"}}Synthesis failed{{else}}⟳ Synthesizing…{{end}}</span>
          {{if gt .MustReadCount 0}}<span class="chip chip-must-read">{{.MustReadCount}} must-read</span>{{end}}
          {{if gt .SkimCount 0}}<span class="chip">{{.SkimCount}} skim</span>{{end}}
          {{if .RepoDisplay}}<span class="chip chip-repo">{{.RepoDisplay}}</span>{{end}}
          <span class="chip">r{{.SessionRevision}} · {{.RunCount}} run(s) · {{.StepCount}} steps</span>
          <a class="chip chip-vis chip-vis-{{.Visibility}}" data-lastlook-vis-chip href="{{$.Filter.WithVisibility .Visibility}}" title="LastLook link access: {{.Visibility}}">{{.Visibility}}</a>
          <a class="chip chip-disc" data-lastlook-disc-chip href="{{$.Filter.WithDiscoverability .Discoverability}}" title="LastLook feed discoverability: {{.Discoverability}}">{{.Discoverability}}</a>
        </div>
        <h2 class="mp-lastlook-title"><a href="{{.Href}}">{{.Title}}</a></h2>
      </div>
      <div class="row lastlook-card-actions">
        {{if .CanManage}}
        <div class="session-access-controls lastlook-access-controls" data-lastlook-access="{{.SessionID}}">
          <label class="ctrl-pill ctrl-pill-sm" title="LastLook link access (Visibility) — private, squad, team, org, or public">
            <span class="ctrl-label">Visibility</span>
            <select class="js-lastlook-vis" data-lastlook-id="{{.SessionID}}" aria-label="LastLook visibility">
              <option value="private"{{if eq .Visibility "private"}} selected{{end}}>Private</option>
              <option value="squad"{{if eq .Visibility "squad"}} selected{{end}}>Squad only</option>
              <option value="team"{{if eq .Visibility "team"}} selected{{end}}>Team only</option>
              <option value="org"{{if eq .Visibility "org"}} selected{{end}}>Org only</option>
              <option value="public"{{if eq .Visibility "public"}} selected{{end}}>Public</option>
            </select>
          </label>
          <label class="ctrl-pill ctrl-pill-sm" title="LastLook feed listing (Discoverability) — hidden, squad, team, or org">
            <span class="ctrl-label">Discoverability</span>
            <select class="js-lastlook-disc" data-lastlook-id="{{.SessionID}}" aria-label="LastLook discoverability">
              <option value="hidden"{{if eq .Discoverability "hidden"}} selected{{end}}>Hidden</option>
              <option value="squad"{{if eq .Discoverability "squad"}} selected{{end}}>Squad</option>
              <option value="team"{{if eq .Discoverability "team"}} selected{{end}}>Team</option>
              <option value="org"{{if eq .Discoverability "org"}} selected{{end}}>Org</option>
            </select>
          </label>
          <span class="access-save-note" data-lastlook-access-status hidden></span>
        </div>
        {{end}}
        <button type="button" class="ghost btn btn-xs js-copy-lastlook-link" data-share-url="{{.ShareURL}}" title="Copy Link — Copy shareable LastLook link to clipboard" data-plugin-tip="Copy Link — Copy shareable LastLook link to clipboard">Copy Link</button>
        <a class="btn btn-xs" href="{{.Href}}" title="LastLook — Open pre-merge review with merge verdict, triaged diffs, risk findings, and visual proof" data-plugin-tip="LastLook — Open pre-merge review with merge verdict, triaged diffs, risk findings, and visual proof">Open LastLook →</a>
        <a class="ghost btn btn-xs" href="{{.SessionHref}}" title="Source Session — Open recorded 23step session runs and timeline" data-plugin-tip="Source Session — Open recorded 23step session runs and timeline">Session</a>
      </div>
    </div>
    {{if .TLDR}}<p class="mp-lastlook-tldr">{{.TLDR}}</p>{{end}}
    <p class="muted mp-lastlook-meta"><code>{{.SessionID}}</code> · {{.OwnerEmail}} · {{.Visibility}} / {{.Discoverability}} · {{.UpdatedDisplay}}</p>
  </li>
  {{end}}
</ul>
{{end}}
</main>
`+marketplaceModalScript+`</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))

var lastlookDocTmpl = template.Must(template.New("lastlook_doc").Funcs(marketplaceFuncs).Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>{{.Doc.Title}} · LastLook</title>{{.SEOHead}}
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap wide stack" data-lastlook-poll-status="{{.Doc.Status}}">
{{if .ShowSubbar}}`+marketplaceSubbarPartial+`{{end}}

<section class="card lastlook-hero">
  <div class="lastlook-hero-top">
    <div>
      <p class="muted" style="margin:0 0 6px;font-size:0.78rem">{{if .InSameOrg}}<a href="/app/marketplace/lastlook">← All LastLook reviews</a> · {{else}}<span>✦ 23step LastLook · </span>{{end}}<code>{{.Doc.SessionID}}</code> · revision r{{.Doc.SessionRevision}}</p>
      <div class="mp-lastlook-badges" style="margin-bottom:8px">
        <span class="lastlook-verdict-pill {{.VerdictClass}}">{{if eq .Doc.Status "ready"}}{{.Doc.Verdict}}{{else if .IsCreditLimitErr}}Out of AI credits{{else if eq .Doc.Status "failed"}}Synthesis failed{{else}}⟳ Synthesizing with AI…{{end}}</span>
        {{if and (eq .Doc.Status "ready") (gt .SC.Score 0)}}<span class="chip" data-lastlook-score="{{.SC.Score}}" title="Calibrated 0–100 LastLook Review Score">{{.SC.Score}} / 100</span>{{end}}
        {{if .RepoDisplay}}<span class="chip chip-repo">{{.RepoDisplay}}</span>{{end}}
        {{if .Doc.Harness}}<span class="chip chip-harness">{{.Doc.Harness}}</span>{{end}}
        {{if .Doc.ModelName}}<span class="chip chip-model">{{.Doc.ModelName}}</span>{{end}}
        <span class="chip">{{.Doc.RunCount}} run(s) · {{.Doc.StepCount}} steps · {{.Doc.ScreenshotCount}} frames</span>
        <span class="chip chip-vis chip-vis-{{.Doc.Visibility}}" data-lastlook-vis-chip title="LastLook link access: {{.Doc.Visibility}}">{{.Doc.Visibility}}</span>
        <span class="chip chip-disc" data-lastlook-disc-chip title="LastLook feed discoverability: {{.Doc.Discoverability}}">{{.Doc.Discoverability}}</span>
      </div>
      <h1 style="margin:0">{{.Doc.Title}}</h1>
      {{if .SC.VerdictReason}}<p class="lastlook-verdict-reason">{{.SC.VerdictReason}}</p>{{end}}
    </div>
    <div class="row lastlook-hero-actions">
      {{if .CanManage}}
      <div class="session-access-controls lastlook-access-controls" data-lastlook-access="{{.Doc.SessionID}}">
        <label class="ctrl-pill ctrl-pill-sm" title="LastLook link access (Visibility) — private, squad, team, org, or public">
          <span class="ctrl-label">Visibility</span>
          <select id="lastlook-visibility" class="js-lastlook-vis" data-lastlook-id="{{.Doc.SessionID}}" aria-label="LastLook visibility">
            <option value="private"{{if eq .Doc.Visibility "private"}} selected{{end}}>Private</option>
            <option value="squad"{{if eq .Doc.Visibility "squad"}} selected{{end}}>Squad only</option>
            <option value="team"{{if eq .Doc.Visibility "team"}} selected{{end}}>Team only</option>
            <option value="org"{{if eq .Doc.Visibility "org"}} selected{{end}}>Org only</option>
            <option value="public"{{if eq .Doc.Visibility "public"}} selected{{end}}>Public</option>
          </select>
        </label>
        <label class="ctrl-pill ctrl-pill-sm" title="LastLook feed listing (Discoverability) — hidden, squad, team, or org">
          <span class="ctrl-label">Discoverability</span>
          <select id="lastlook-discoverability" class="js-lastlook-disc" data-lastlook-id="{{.Doc.SessionID}}" aria-label="LastLook discoverability">
            <option value="hidden"{{if eq .Doc.Discoverability "hidden"}} selected{{end}}>Hidden</option>
            <option value="squad"{{if eq .Doc.Discoverability "squad"}} selected{{end}}>Squad</option>
            <option value="team"{{if eq .Doc.Discoverability "team"}} selected{{end}}>Team</option>
            <option value="org"{{if eq .Doc.Discoverability "org"}} selected{{end}}>Org</option>
          </select>
        </label>
        <span class="access-save-note" data-lastlook-access-status hidden></span>
      </div>
      {{end}}
      <button type="button" id="copy-lastlook-link-btn" class="ghost btn btn-sm js-copy-lastlook-link" data-share-url="{{.ShareURL}}" title="Copy Link — Copy shareable LastLook URL (shareable independently from raw runs)" data-plugin-tip="Copy Link — Copy shareable LastLook URL (shareable independently from raw runs)">Copy Link</button>
      <button type="button" id="copy-lastlook-md-btn" class="ghost btn btn-sm" title="Copy Markdown — Copy full LastLook as Markdown for pull requests or team handoffs" data-plugin-tip="Copy Markdown — Copy full LastLook as Markdown for pull requests or team handoffs">Copy Markdown</button>
      {{if .DocIsDeep}}<span class="badge" title="Generated with Deep analysis mode">✦ Deep</span>{{end}}
      {{if .InSameOrg}}
      <form method="POST" action="{{.GenerateHref}}">
        <button type="submit" class="ghost btn btn-sm" title="Regenerate — Re-run LastLook from the latest completed session runs ({{.DefaultDepthCredits}} cr)" data-plugin-tip="Regenerate — Re-run LastLook from the latest completed session runs ({{.DefaultDepthCredits}} cr)">↻ Regenerate</button>
      </form>
      <form method="POST" action="{{.GenerateHref}}">
        <input type="hidden" name="analysis_depth" value="{{.AltDepth}}">
        {{if eq .AltDepth "deep"}}
        <button type="submit" class="ghost btn btn-sm" title="Deep re-run — Re-run LastLook with deeper multi-file code reasoning ({{.AltDepthCredits}} credits)" data-plugin-tip="Deep re-run — Re-run LastLook with deeper multi-file code reasoning ({{.AltDepthCredits}} credits)">✦ Deep re-run ({{.AltDepthCredits}} cr)</button>
        {{else}}
        <button type="submit" class="ghost btn btn-sm" title="Standard re-run — Re-run LastLook in fast Standard mode ({{.AltDepthCredits}} credit)" data-plugin-tip="Standard re-run — Re-run LastLook in fast Standard mode ({{.AltDepthCredits}} credit)">Standard re-run ({{.AltDepthCredits}} cr)</button>
        {{end}}
      </form>
      <a class="btn btn-sm" href="{{.SessionHref}}" title="Session Replay — Open the underlying 23step session runs and timeline" data-plugin-tip="Session Replay — Open the underlying 23step session runs and timeline">Open Session Replay →</a>
      {{end}}
    </div>
  </div>
  {{if .SC.DiffTriage}}
  <div class="lastlook-triage-strip">
    <span class="lastlook-triage-kicker">Diff Triage</span>
    <div class="lastlook-triage-pills">
      {{range .SC.DiffTriage}}
      <a href="#sec-code-changes" class="lastlook-triage-pill is-{{.Tier}}" data-jump-diff-file="{{.File}}" title="{{.Rationale}}">
        <span class="triage-tier-tag">{{tierLabel .Tier}}</span>
        <code>{{.File}}</code>
        <span class="muted">+{{.LinesAdded}}/-{{.LinesRemoved}}</span>
      </a>
      {{end}}
    </div>
  </div>
  {{end}}
</section>

{{if ne .Doc.Status "ready"}}
{{if .IsCreditLimitErr}}
<section class="card mp-credit-wall" role="alert" data-credit-wall>
  <div class="mp-credit-wall-top">
    <span class="mp-credit-alert-pill">{{if .StillOutOfCredits}}{{if eq .CreditsRemaining 0}}Out of AI credits{{else}}Not enough AI credits{{end}}{{else}}Credits previously exhausted{{end}}</span>
    <span class="mp-credit-wall-plugin"><span class="mp-tab-spark is-review" aria-hidden="true">{{pluginIconSVG "lastlook"}}</span><strong>LastLook</strong><span>· {{.DefaultDepthLabel}}</span></span>
  </div>
  <h2>{{if .StillOutOfCredits}}{{if eq .CreditsRemaining 0}}You're out of AI credits{{else}}Not enough AI credits to run LastLook{{end}}{{else}}AI credits were exhausted when this LastLook ran{{end}}</h2>
  <p class="mp-credit-wall-lead">
    {{if .StillOutOfCredits}}
      {{if eq .CreditsRemaining 0}}
        This LastLook review couldn't be generated because your organization has used all <strong>{{.CreditsUsed}} / {{.CreditsLimit}} monthly AI credits</strong> on the <strong>{{.PlanName}}</strong> plan (<strong>0 left</strong>), and LastLook{{if eq .DefaultDepth "deep"}} (Deep){{end}} requires <strong>{{.DefaultDepthLabel}}</strong>.
      {{else}}
        This LastLook review couldn't be generated because LastLook{{if eq .DefaultDepth "deep"}} in Deep mode{{end}} requires <strong>{{.DefaultDepthLabel}}</strong>, and your organization has <strong>{{.CreditsRemaining}} AI credit{{if ne .CreditsRemaining 1}}s{{end}} left</strong> ({{.CreditsUsed}} / {{.CreditsLimit}} used on the <strong>{{.PlanName}}</strong> plan).
      {{end}}
    {{else}}
      This LastLook review stopped earlier when your organization ran out of AI credits. Your organization now has credits available — run LastLook again to generate this review.
    {{end}}
  </p>
  {{if and .InSameOrg (not .CreditsUnlimited)}}
  <div class="mp-credit-wall-meter{{if .StillOutOfCredits}} is-exhausted{{end}}">
    <div class="mp-credit-wall-meter-head">
      <span class="mp-plan-pill">{{.PlanName}} plan</span>
      <span class="mp-credit-wall-counts"><strong>{{.CreditsUsed}} / {{.CreditsLimit}}</strong> AI credits used · <strong class="mp-credit-wall-left">{{.CreditsRemaining}} left</strong></span>
    </div>
    <div class="mp-credits-bar" role="progressbar" aria-valuenow="{{.CreditsUsed}}" aria-valuemin="0" aria-valuemax="{{.CreditsLimit}}"><span style="width:{{.CreditsPct}}%"></span></div>
    <div class="mp-credit-wall-meter-foot">
      <span>Credits reset on <strong>{{.CreditsResetDate}} (UTC)</strong></span>
      <span>Zero overage charges</span>
    </div>
  </div>
  {{end}}
  <div class="mp-credit-wall-actions">
    {{if .StillOutOfCredits}}
      <a class="btn btn-sm" href="/app/billing#extra-credits">Buy extra credits →</a>
      <a class="ghost btn btn-sm" href="/app/billing">Upgrade plan in Billing →</a>
    {{else if .InSameOrg}}
      <form method="POST" action="{{.GenerateHref}}">
        <button type="submit" class="btn btn-sm">↻ Run LastLook now ({{.DefaultDepthCredits}} cr)</button>
      </form>
    {{end}}
    {{if .CanFallbackStandard}}
      <form method="POST" action="{{.GenerateHref}}">
        <input type="hidden" name="analysis_depth" value="standard">
        <button type="submit" class="ghost btn btn-sm">Run in Standard mode ({{.StandardCredits}} cr)</button>
      </form>
    {{end}}
    {{if .InSameOrg}}
      <a class="ghost btn btn-sm" href="{{.SessionHref}}">Open Session Replay →</a>
      <a class="ghost btn btn-sm" href="/app/marketplace#how-credits-work">View AI credits &amp; plans</a>
    {{end}}
  </div>
  <p class="muted mp-credit-wall-note">Existing LastLook reports stay readable. Once you buy extra credits, upgrade your plan, or your monthly credits reset, click <strong>↻ Regenerate</strong> or reload to run LastLook.</p>
</section>
{{else}}
<section class="card empty">
  {{if eq .Doc.Status "failed"}}
    <h2>LastLook synthesis failed</h2>
    <p class="muted">{{.Doc.ErrorMessage}}</p>
  {{else}}
    <h2>Running LastLook with AI…</h2>
    <p class="muted">Analyzing your completed 23step session. This page refreshes automatically.</p>
  {{end}}
</section>
{{end}}
{{else}}
<div class="lastlook-reader-layout">
  <aside class="lastlook-toc card" aria-label="LastLook sections">
    <div class="lastlook-toc-head">
      <span class="kicker">Contents</span>
      <div class="lastlook-toc-actions">
        <button type="button" class="lastlook-toc-ctrl" id="lastlook-expand-all" title="Expand all sections">Expand</button>
        <span class="muted" aria-hidden="true">·</span>
        <button type="button" class="lastlook-toc-ctrl" id="lastlook-collapse-all" title="Collapse all sections">Collapse</button>
      </div>
    </div>
    <a href="#sec-tldr" data-toc-link="sec-tldr"><span>1. TLDR</span></a>
    <a href="#sec-findings" data-toc-link="sec-findings"><span>2. What LastLook Flagged</span><small>{{len .SC.WhatLastLookCaught}}</small></a>
    <a href="#sec-decisions" data-toc-link="sec-decisions"><span>3. Decisions</span><small>{{len .SC.Decisions}}</small></a>
    <a href="#sec-visual" data-toc-link="sec-visual"><span>4. Visual Proof</span><small>{{len .SC.VisualProof}}</small></a>
    <a href="#sec-diagram" data-toc-link="sec-diagram"><span>5. Diagram</span></a>
    <a href="#sec-code-changes" data-toc-link="sec-code-changes"><span>6. Code Changes</span><small>{{len .SC.CodeChanges}}</small></a>
    <a href="#sec-background" data-toc-link="sec-background"><span>7. Background</span>{{if .SC.Walkthrough}}<small>{{len .SC.Walkthrough}}</small>{{end}}</a>
    <a href="#sec-datatable" data-toc-link="sec-datatable"><span>8. Data Table</span><small>{{len .SC.DataTable}}</small></a>
    <a href="#sec-appendix" data-toc-link="sec-appendix"><span>9. Appendix</span></a>
    {{if .Collab.Enabled}}<a href="#sec-plugin-collab" data-toc-link="sec-plugin-collab"><span>Tasks &amp; Discussion</span><small data-toc-collab-count>{{.Collab.CommentCount}}</small></a>{{end}}
  </aside>

  <div class="lastlook-sections stack">
    <section id="sec-tldr" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap">
          <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
          <h2>1. TLDR</h2>
        </div>
        <span class="lastlook-sec-summary">Executive summary</span>
      </div>
      <div class="lastlook-sec-body">
        <p class="lastlook-lead">{{.SC.TLDR}}</p>
      </div>
    </section>

    <section id="sec-findings" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap">
          <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
          <h2>2. What LastLook Flagged</h2>
        </div>
        <span class="lastlook-sec-summary">{{len .SC.WhatLastLookCaught}} finding{{if ne (len .SC.WhatLastLookCaught) 1}}s{{end}}</span>
      </div>
      <div class="lastlook-sec-body">
        {{if gt (len .SC.WhatLastLookCaught) 1}}
        <div class="lastlook-subtoolbar" role="group" aria-label="Filter findings">
          <button type="button" class="lastlook-pill-btn is-on" data-finding-filter="all">All ({{len .SC.WhatLastLookCaught}})</button>
          <button type="button" class="lastlook-pill-btn" data-finding-filter="risk">Risks &amp; Warnings</button>
          <button type="button" class="lastlook-pill-btn" data-finding-filter="verified">Verified</button>
        </div>
        {{end}}
        <div class="lastlook-findings-grid">
          {{range .SC.WhatLastLookCaught}}
          <div class="lastlook-finding-card is-{{.Severity}}" data-finding-sev="{{.Severity}}">
            <div class="lastlook-finding-head">
              <span class="lastlook-sev-badge">{{upper .Severity}}</span>
              <span class="lastlook-finding-cat">{{.Category}}</span>
            </div>
            <h3>{{.Title}}</h3>
            <p>{{.Evidence}}</p>
          </div>
          {{end}}
        </div>
      </div>
    </section>

    <section id="sec-decisions" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap">
          <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
          <h2>3. Decisions</h2>
        </div>
        <span class="lastlook-sec-summary">{{len .SC.Decisions}} decision{{if ne (len .SC.Decisions) 1}}s{{end}}</span>
      </div>
      <div class="lastlook-sec-body">
        {{if .SC.Decisions}}
        <div class="lastlook-table-wrap">
          <table class="lastlook-table">
            <thead><tr><th>Decision</th><th>Alternative Considered</th><th>Why Chosen</th></tr></thead>
            <tbody>
              {{range .SC.Decisions}}
              <tr><td><strong>{{.Decision}}</strong></td><td>{{.AlternativeConsidered}}</td><td>{{.WhyChosen}}</td></tr>
              {{end}}
            </tbody>
          </table>
        </div>
        {{else}}
        <p class="muted">No engineering decisions or trade-offs were recorded in this session.</p>
        {{end}}
      </div>
    </section>

    <section id="sec-visual" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap">
          <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
          <h2>4. Visual Proof</h2>
        </div>
        <span class="lastlook-sec-summary">{{if .SC.VisualProof}}{{len .SC.VisualProof}} keyframe{{if ne (len .SC.VisualProof) 1}}s{{end}}{{else}}CLI / trace only{{end}}</span>
      </div>
      <div class="lastlook-sec-body">
        {{if .SC.VisualProof}}
        {{$vpCount := len .SC.VisualProof}}
        <div class="lastlook-visual-widget" data-lastlook-visual>
          <div class="lastlook-subtoolbar lastlook-visual-toolbar">
            <div class="seg" role="group" aria-label="Visual proof layout">
              <button type="button" class="seg-btn is-on" data-visual-mode="slider">Slider</button>
              {{if gt $vpCount 1}}<button type="button" class="seg-btn" data-visual-mode="compare">Before / After</button>{{end}}
              {{if gt $vpCount 1}}<button type="button" class="seg-btn" data-visual-mode="grid">Grid ({{$vpCount}})</button>{{end}}
            </div>
            <div class="lastlook-visual-toolbar-right">
              <span class="lastlook-slide-counter" data-slide-counter>1 / {{$vpCount}}</span>
              <button type="button" class="ghost btn btn-xs" data-open-lightbox title="Inspect full-resolution screenshot">⤢ Inspect full size</button>
            </div>
          </div>

          <div class="lastlook-slider-view" data-visual-pane="slider" tabindex="0" aria-label="Keyframe image slider">
            <div class="lastlook-slider-stage">
              {{if gt $vpCount 1}}<button type="button" class="lastlook-slider-nav is-prev" data-slide-prev aria-label="Previous keyframe">‹</button>{{end}}
              <div class="lastlook-slider-track">
                {{range $i, $vp := .SC.VisualProof}}
                <figure class="lastlook-slide{{if eq $i 0}} is-active{{end}}" data-slide-idx="{{$i}}" data-media-key="vp:{{$vp.RunID}}:{{$vp.Seq}}" data-media-label="{{$vp.Label}}" data-full-src="{{$vp.FullPath}}" data-thumb-src="{{$vp.ThumbPath}}" data-slide-label="{{$vp.Label}}" data-slide-obs="{{$vp.Observation}}">
                  <div class="lastlook-slide-img-wrap">
                    <img src="{{$vp.ThumbPath}}" alt="{{$vp.Label}}" data-media-key="vp:{{$vp.RunID}}:{{$vp.Seq}}" data-media-label="{{$vp.Label}}" loading="{{if eq $i 0}}eager{{else}}lazy{{end}}" width="960">
                  </div>
                  <figcaption class="lastlook-slide-caption">
                    <div class="lastlook-slide-caption-top">
                      <strong>{{$vp.Label}}</strong>
                      <a class="ghost btn btn-xs" href="{{$vp.FullPath}}" target="_blank" rel="noopener">Open raw ↗</a>
                    </div>
                    <span>{{$vp.Observation}}</span>
                  </figcaption>
                </figure>
                {{end}}
              </div>
              {{if gt $vpCount 1}}<button type="button" class="lastlook-slider-nav is-next" data-slide-next aria-label="Next keyframe">›</button>{{end}}
            </div>
            {{if gt $vpCount 1}}
            <div class="lastlook-slider-thumbs" role="tablist" aria-label="Choose keyframe">
              {{range $i, $vp := .SC.VisualProof}}
              <button type="button" class="lastlook-thumb-btn{{if eq $i 0}} is-active{{end}}" data-slide-goto="{{$i}}" data-thumb-media-key="vp:{{$vp.RunID}}:{{$vp.Seq}}" role="tab" aria-selected="{{if eq $i 0}}true{{else}}false{{end}}" title="{{$vp.Label}}">
                <img src="{{$vp.ThumbPath}}" alt="{{$vp.Label}}" loading="lazy">
                <span>{{add1 $i}}. {{$vp.Label}}</span>
              </button>
              {{end}}
            </div>
            {{end}}
          </div>

          {{if gt $vpCount 1}}
          {{$firstVP := index .SC.VisualProof 0}}
          <div class="lastlook-compare-view" data-visual-pane="compare" hidden>
            <div class="lastlook-compare-pickers">
              <label class="ctrl-pill ctrl-pill-sm">
                <span class="ctrl-label">Before</span>
                <select data-compare-before aria-label="Before keyframe">
                  {{range $i, $vp := .SC.VisualProof}}<option value="{{$i}}"{{if eq $i 0}} selected{{end}}>{{add1 $i}}. {{$vp.Label}}</option>{{end}}
                </select>
              </label>
              <label class="ctrl-pill ctrl-pill-sm">
                <span class="ctrl-label">After</span>
                <select data-compare-after aria-label="After keyframe">
                  {{range $i, $vp := .SC.VisualProof}}<option value="{{$i}}">{{add1 $i}}. {{$vp.Label}}</option>{{end}}
                </select>
              </label>
              <span class="muted" style="font-size:0.76rem">Drag slider to compare states</span>
            </div>
            <div class="lastlook-compare-stage" style="--split:50%">
              <img class="lastlook-compare-after-img" data-compare-after-img src="{{$firstVP.ThumbPath}}" alt="After state">
              <div class="lastlook-compare-before-clip">
                <img class="lastlook-compare-before-img" data-compare-before-img src="{{$firstVP.ThumbPath}}" alt="Before state">
              </div>
              <div class="lastlook-compare-divider" aria-hidden="true"><span class="lastlook-compare-knob">‹ ›</span></div>
              <span class="lastlook-compare-tag is-before">Before</span>
              <span class="lastlook-compare-tag is-after">After</span>
              <input type="range" class="lastlook-compare-range" data-compare-range min="0" max="100" value="50" aria-label="Before and after split percentage">
            </div>
          </div>
          {{end}}

          <div class="lastlook-proof-grid" data-visual-pane="grid" hidden>
            {{range $i, $vp := .SC.VisualProof}}
            <figure class="lastlook-proof-card" data-grid-zoom="{{$i}}" data-media-key="vp:{{$vp.RunID}}:{{$vp.Seq}}" data-media-label="{{$vp.Label}}">
              <a href="{{$vp.FullPath}}" target="_blank" rel="noopener" data-grid-open="{{$i}}">
                <img src="{{$vp.ThumbPath}}" alt="{{$vp.Label}}" data-media-key="vp:{{$vp.RunID}}:{{$vp.Seq}}" data-media-label="{{$vp.Label}}" loading="lazy" width="640">
              </a>
              <figcaption>
                <strong>{{$vp.Label}}</strong>
                <span>{{$vp.Observation}}</span>
              </figcaption>
            </figure>
            {{end}}
          </div>

          <dialog class="lastlook-lightbox" id="lastlook-lightbox">
            <div class="lastlook-lightbox-box">
              <div class="lastlook-lightbox-head">
                <div>
                  <strong data-lb-label></strong>
                  <span class="muted" data-lb-counter style="margin-left:8px;font-size:0.78rem"></span>
                </div>
                <div class="row">
                  {{if gt $vpCount 1}}
                  <button type="button" class="ghost btn btn-xs" data-lb-prev>‹ Prev</button>
                  <button type="button" class="ghost btn btn-xs" data-lb-next>Next ›</button>
                  {{end}}
                  <a class="ghost btn btn-xs" data-lb-raw href="#" target="_blank" rel="noopener">Raw PNG ↗</a>
                  <button type="button" class="ghost btn btn-xs" data-lb-close>Close ✕</button>
                </div>
              </div>
              <div class="lastlook-lightbox-tools" data-lb-tools></div>
              <div class="lastlook-lightbox-stage">
                <img data-lb-img src="" alt="">
              </div>
              <p class="muted lastlook-lightbox-obs" data-lb-obs></p>
            </div>
          </dialog>
        </div>
        {{else}}
        <p class="muted">No visual keyframes were recorded in this session; verification relied on CLI &amp; OTLP trace telemetry.</p>
        {{end}}
      </div>
    </section>

    <section id="sec-diagram" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap">
          <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
          <h2>5. Diagram</h2>
        </div>
        <span class="lastlook-sec-summary">Architecture &amp; change flow</span>
      </div>
      <div class="lastlook-sec-body">
        <div class="lastlook-diagram-bar">
          {{if .SC.Diagram.Caption}}<p class="muted" style="margin:0">{{.SC.Diagram.Caption}}</p>{{else}}<span></span>{{end}}
          {{if .DiagramSVG}}
          <div class="lastlook-zoom-ctrls" role="group" aria-label="Diagram zoom">
            <button type="button" class="ghost btn btn-xs" data-diag-zoom="-0.2" title="Zoom out">−</button>
            <button type="button" class="ghost btn btn-xs" data-diag-reset title="Reset zoom">100%</button>
            <button type="button" class="ghost btn btn-xs" data-diag-zoom="0.2" title="Zoom in">+</button>
          </div>
          {{end}}
        </div>
        {{if .DiagramSVG}}
        <div class="lastlook-diagram-wrap" data-diagram-viewport><div class="lastlook-diagram-inner" data-diagram-canvas data-media-key="diagram" data-media-label="{{if .SC.Diagram.Title}}{{.SC.Diagram.Title}}{{else}}5. Diagram{{end}}">{{.DiagramSVG}}</div></div>
        {{end}}
        {{if .SC.Diagram.Mermaid}}
        <details class="lastlook-mermaid-details">
          <summary>View Mermaid source</summary>
          <pre class="ctx-code"><code>{{.SC.Diagram.Mermaid}}</code></pre>
        </details>
        {{end}}
      </div>
    </section>

    <section id="sec-code-changes" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap">
          <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
          <h2>6. Code Changes</h2>
        </div>
        <span class="lastlook-sec-summary">{{len .SC.CodeChanges}} file{{if ne (len .SC.CodeChanges) 1}}s{{end}}</span>
      </div>
      <div class="lastlook-sec-body">
        {{if .SC.CodeChanges}}
        <div class="lastlook-subtoolbar">
          <div class="lastlook-diff-filters" role="group" aria-label="Filter changed files">
            <button type="button" class="lastlook-pill-btn is-on" data-diff-filter="all">All files ({{len .SC.CodeChanges}})</button>
            <button type="button" class="lastlook-pill-btn" data-diff-filter="must_read">Must read</button>
            <button type="button" class="lastlook-pill-btn" data-diff-filter="skim">Skim</button>
            <button type="button" class="lastlook-pill-btn" data-diff-filter="skip_boilerplate">Boilerplate</button>
          </div>
          <div class="row">
            <button type="button" class="ghost btn btn-xs" data-diffs-expand-all>Expand all files</button>
            <button type="button" class="ghost btn btn-xs" data-diffs-collapse-all>Collapse all files</button>
          </div>
        </div>
        <div class="stack-sm" data-diff-list>
          {{range .SC.CodeChanges}}
          <div class="lastlook-diff-block{{if eq .Tier "skip_boilerplate"}} is-collapsed{{end}}" data-diff-card data-diff-tier="{{.Tier}}" data-diff-file="{{.File}}">
            <div class="lastlook-diff-filehead" data-diff-toggle role="button" tabindex="0" aria-expanded="{{if eq .Tier "skip_boilerplate"}}false{{else}}true{{end}}">
              <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
              <span class="triage-tier-tag is-{{.Tier}}">{{tierLabel .Tier}}</span>
              <code>{{.File}}</code>
              <span class="muted">{{.Summary}}</span>
              <div class="lastlook-diff-actions" style="margin-left:auto">
                {{if .StepHref}}<a class="ghost btn btn-xs" href="{{.StepHref}}" data-stop-prop>Step →</a>{{end}}
              </div>
            </div>
            {{if .DiffHunk}}<div class="lastlook-diff-body"><pre class="lastlook-diff-pre"><code>{{formatDiff .DiffHunk}}</code></pre></div>{{end}}
          </div>
          {{end}}
        </div>
        {{else}}
        <p class="muted">No file-mutation tool calls were recorded in 23step trace spans for this session.</p>
        {{end}}
      </div>
    </section>

    <section id="sec-background" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap">
          <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
          <h2>7. Background</h2>
        </div>
        <span class="lastlook-sec-summary">{{if .SC.Walkthrough}}{{len .SC.Walkthrough}} turn{{if ne (len .SC.Walkthrough) 1}}s{{end}}{{else}}Session context{{end}}</span>
      </div>
      <div class="lastlook-sec-body">
        {{if .SC.Background}}<p>{{.SC.Background}}</p>{{end}}
        {{if .SC.Walkthrough}}
        <h3{{if .SC.Background}} style="margin-top:16px"{{end}}>Turn-by-Turn Walkthrough</h3>
        <ol class="lastlook-walkthrough">
          {{range .SC.Walkthrough}}
          <li><strong>{{.Phase}}</strong> <span class="chip chip-compact">{{.Outcome}}</span> — {{.Summary}} {{if .StepRef}}<a href="{{.StepRef}}">Replay →</a>{{end}}</li>
          {{end}}
        </ol>
        {{end}}
        {{if and (not .SC.Background) (not .SC.Walkthrough)}}
        <p class="muted">No additional session background was recorded.</p>
        {{end}}
      </div>
    </section>

    <section id="sec-datatable" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap">
          <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
          <h2>8. Data Table</h2>
        </div>
        <span class="lastlook-sec-summary">{{len .SC.DataTable}} run{{if ne (len .SC.DataTable) 1}}s{{end}}</span>
      </div>
      <div class="lastlook-sec-body">
        <div class="lastlook-table-wrap">
          <table class="lastlook-table">
            <thead><tr><th>Run</th><th>Role</th><th>Model</th><th>Duration</th><th>Tokens</th><th>Cmds</th><th>Tests</th><th>Outcome</th></tr></thead>
            <tbody>
              {{range .SC.DataTable}}
              <tr>
                <td><a href="{{.StepHref}}"><strong>{{.RunLabel}}</strong></a></td>
                <td>{{.Role}}</td>
                <td><code>{{.Model}}</code></td>
                <td>{{.Duration}}</td>
                <td>{{.Tokens}}</td>
                <td>{{.Commands}}</td>
                <td>{{.TestsStatus}}</td>
                <td><code>{{.Outcome}}</code></td>
              </tr>
              {{end}}
            </tbody>
          </table>
        </div>
      </div>
    </section>

    <section id="sec-appendix" class="card lastlook-sec is-collapsed" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="false">
        <div class="lastlook-sec-title-wrap">
          <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
          <h2>9. Appendix</h2>
        </div>
        <span class="lastlook-sec-summary">Stats, commands &amp; run replays</span>
      </div>
      <div class="lastlook-sec-body">
        <div class="lastlook-appendix-stats">
          {{range .SC.Appendix.SessionStats}}
          <div class="session-stat-box"><span class="session-stat-kicker">{{.Label}}</span><span class="session-stat-val">{{.Value}}</span></div>
          {{end}}
        </div>
        {{if .SC.Appendix.KeyCommands}}
        <h3 style="margin-top:14px">Recorded Shell Commands</h3>
        <ul class="lastlook-cmd-list">{{range .SC.Appendix.KeyCommands}}<li>{{.}}</li>{{end}}</ul>
        {{end}}
        {{if .SC.Appendix.StepLinks}}
        <h3 style="margin-top:14px">23step Run Replays</h3>
        <ul class="lastlook-cmd-list">{{range .SC.Appendix.StepLinks}}<li><a href="{{.Href}}">{{.Label}}</a></li>{{end}}</ul>
        {{end}}
        <p class="muted" style="margin-top:12px;font-size:0.75rem">Synthesized with AI by LastLook (built by 23step) strictly from 23step session data.</p>
      </div>
    </section>
    `+pluginCollabSectionPartial+`
  </div>
</div>
<textarea id="lastlook-raw-markdown" hidden readonly>{{.Doc.Markdown}}</textarea>
{{end}}
</main>
`+marketplaceModalScript+pluginCollabScript+`</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))

var pluginQuotaExceededTmpl = template.Must(template.New("plugin_quota_exceeded").Funcs(marketplaceFuncs).Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>Out of AI credits · {{.PluginName}} · 23step</title>
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap wide stack">
{{if .ShowSubbar}}`+marketplaceSubbarPartial+`{{end}}
<section class="card mp-credit-wall" role="alert" data-credit-wall data-plugin-id="{{.PluginID}}">
  <div class="mp-credit-wall-top">
    <span class="mp-credit-alert-pill">{{if eq .CreditsRemaining 0}}Out of AI credits{{else}}Not enough AI credits{{end}}</span>
    <span class="mp-credit-wall-plugin"><span class="mp-tab-spark is-{{.PluginTone}}" aria-hidden="true">{{.PluginIconSVG}}</span><strong>{{.PluginName}}</strong><span>· {{if eq .Depth "deep"}}Deep · {{end}}{{.RequiredCreditLabel}}</span></span>
    {{if .RepoDisplay}}<span class="chip chip-repo">{{.RepoDisplay}}</span>{{end}}
  </div>
  <h1>{{if eq .CreditsRemaining 0}}You're out of AI credits{{else}}Not enough AI credits to run {{.PluginName}}{{end}}</h1>
  <p class="mp-credit-wall-lead">
    {{if eq .CreditsRemaining 0}}
      We couldn't generate this <strong>{{.PluginName}}</strong> report{{if .SessionTitle}} for <strong>{{.SessionTitle}}</strong>{{end}} because your organization has used all <strong>{{.CreditsUsed}} / {{.CreditsLimit}} monthly AI credits</strong> on the <strong>{{.PlanName}}</strong> plan (<strong>0 left</strong>). {{.PluginName}}{{if eq .Depth "deep"}} in Deep mode{{end}} requires <strong>{{.RequiredCreditLabel}}</strong>.
    {{else}}
      We couldn't generate this <strong>{{.PluginName}}</strong> report{{if .SessionTitle}} for <strong>{{.SessionTitle}}</strong>{{end}} because {{.PluginName}}{{if eq .Depth "deep"}} in Deep mode{{end}} requires <strong>{{.RequiredCreditLabel}}</strong>, and your organization has <strong>{{.CreditsRemaining}} AI credit{{if ne .CreditsRemaining 1}}s{{end}} left</strong> this month ({{.CreditsUsed}} / {{.CreditsLimit}} used on the <strong>{{.PlanName}}</strong> plan).
    {{end}}
  </p>
  {{if gt .CreditsLimit 0}}
  <div class="mp-credit-wall-meter is-exhausted">
    <div class="mp-credit-wall-meter-head">
      <span class="mp-plan-pill">{{.PlanName}} plan</span>
      <span class="mp-credit-wall-counts"><strong>{{.CreditsUsed}} / {{.CreditsLimit}}</strong> AI credits used · <strong class="mp-credit-wall-left">{{.CreditsRemaining}} left</strong></span>
    </div>
    <div class="mp-credits-bar" role="progressbar" aria-valuenow="{{.CreditsUsed}}" aria-valuemin="0" aria-valuemax="{{.CreditsLimit}}"><span style="width:{{.CreditsPct}}%"></span></div>
    <div class="mp-credit-wall-meter-foot">
      <span>Credits reset on <strong>{{.ResetDate}} (UTC)</strong></span>
      <span>Zero overage charges</span>
    </div>
  </div>
  {{end}}
  <div class="mp-credit-wall-actions">
    <a class="btn btn-sm" href="{{if .BuyCreditsHref}}{{.BuyCreditsHref}}{{else}}/app/billing#extra-credits{{end}}">Buy extra credits →</a>
    <a class="ghost btn btn-sm" href="/app/billing">Upgrade plan in Billing →</a>
    {{if .CanFallbackStandard}}
      <form method="POST" action="{{.GenerateHref}}">
        <input type="hidden" name="analysis_depth" value="standard">
        <button type="submit" class="ghost btn btn-sm">Run in Standard mode ({{.StandardCredits}} cr)</button>
      </form>
    {{end}}
    {{if .SessionHref}}
      <a class="ghost btn btn-sm" href="{{.SessionHref}}">Open Session Replay →</a>
    {{end}}
    <a class="ghost btn btn-sm" href="/app/marketplace#how-credits-work">View AI credits &amp; plans</a>
    <a class="ghost btn btn-sm" href="{{.PluginHref}}">← All {{.PluginName}}</a>
  </div>
  <p class="muted mp-credit-wall-note">Existing {{.PluginName}} reports remain readable. Once you buy extra credits, upgrade your plan, or your monthly credits reset, reload this link to generate this report automatically.</p>
</section>
</main>
`+marketplaceModalScript+`</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))

var lastlookSettingsTmpl = template.Must(template.New("lastlook_settings").Funcs(marketplaceFuncs).Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>LastLook Settings · Plugins</title>
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap wide stack">
`+marketplaceSubbarPartial+`
{{if .Subbar.QuotaExhausted}}
<section class="card mp-notice is-credit-alert" role="alert" data-credit-alert>
  <div class="mp-credit-alert-row">
    <div class="mp-credit-alert-copy">
      <div class="mp-credit-alert-head">
        <span class="mp-credit-alert-pill">{{if eq .CreditsRemaining 0}}Out of AI credits{{else}}Not enough AI credits{{end}}</span>
        <strong>{{if eq .CreditsRemaining 0}}You're out of AI credits{{else}}Not enough AI credits for LastLook{{end}}</strong>
      </div>
      <p>Your organization has used <strong>{{.Subbar.UsedDocs}} / {{.Subbar.IncludedDocs}} monthly AI credits</strong> on the <strong>{{.PlanName}}</strong> plan (<strong>{{.CreditsRemaining}} left</strong>). New LastLook runs are paused until <strong>{{.CreditsResetDate}} (UTC)</strong> — existing reports remain readable.</p>
    </div>
    <div class="mp-credit-alert-actions">
      <a class="btn btn-sm" href="/app/billing#extra-credits">Buy extra credits →</a>
      <a class="ghost btn btn-sm" href="/app/billing">Upgrade plan in Billing →</a>
    </div>
  </div>
</section>
{{end}}
{{if .Notice}}<section class="card mp-notice"><p>{{.Notice}}</p></section>{{end}}

<section class="card stack-sm">
  <div class="subgroup-head">
    <div>
      <p class="muted" style="margin:0 0 4px;font-size:0.78rem"><a href="/app/marketplace/lastlook">← Back to LastLook</a> · <a href="/app/settings">Organization Settings</a></p>
      <h1 class="mp-ws-h1"><span class="mp-icon-badge mp-icon-sm is-{{.Subbar.CurrentTone}}" aria-hidden="true">{{.Subbar.CurrentIconSVG}}</span><span>LastLook Plugin Settings</span></h1>
    </div>
    <div>
      {{if .EffectiveForMe}}
        <span class="lastlook-verdict-pill is-safe">Enabled for your account</span>
      {{else}}
        <span class="lastlook-verdict-pill is-warn">{{.BlockedReason}}</span>
      {{end}}
    </div>
  </div>
  <p class="muted" style="margin:0">Tune when LastLook automatically analyzes completed sessions, or switch to on-demand only. Organization admins control org, team, and squad enablement; team admins can disable or re-enable LastLook for squads in their team.</p>
</section>

<section class="card stack-sm" id="lastlook-trigger-settings">
  <div class="subgroup-head">
    <h2>Trigger Mode</h2>
    <span class="badge">Current: {{.TriggerModeLabel}}</span>
  </div>
  {{if .CanManageOrg}}
  <form method="POST" action="/app/marketplace/plugins/lastlook/settings" class="stack-sm">
    <input type="hidden" name="action" value="trigger_mode">
    <input type="hidden" name="return_to" value="settings">
    <div class="lastlook-mode-grid">
      <label class="lastlook-mode-card{{if eq .Sub.TriggerMode "smart_auto"}} is-selected{{end}}">
        <input type="radio" name="trigger_mode" value="smart_auto"{{if eq .Sub.TriggerMode "smart_auto"}} checked{{end}}>
        <div class="lastlook-mode-copy">
          <strong>Smart Auto</strong>
          <span>Automatically run LastLook on substantive completed sessions (multi-step runs, token usage, or captured screenshots).</span>
        </div>
      </label>
      <label class="lastlook-mode-card{{if eq .Sub.TriggerMode "push_or_pr"}} is-selected{{end}}">
        <input type="radio" name="trigger_mode" value="push_or_pr"{{if eq .Sub.TriggerMode "push_or_pr"}} checked{{end}}>
        <div class="lastlook-mode-copy">
          <strong>Push or Pull Request only</strong>
          <span>Only auto-trigger LastLook when a completed session's concluding run executes a <code>git push</code> or creates/merges a pull request.</span>
        </div>
      </label>
      <label class="lastlook-mode-card{{if eq .Sub.TriggerMode "on_demand"}} is-selected{{end}}">
        <input type="radio" name="trigger_mode" value="on_demand"{{if eq .Sub.TriggerMode "on_demand"}} checked{{end}}>
        <div class="lastlook-mode-copy">
          <strong>On-demand only (disable auto-triggering)</strong>
          <span>Never auto-trigger on session completion. LastLook runs only when requested from the Session UI or Run UI.</span>
        </div>
      </label>
      <label class="lastlook-mode-card{{if eq .Sub.TriggerMode "all_sessions"}} is-selected{{end}}">
        <input type="radio" name="trigger_mode" value="all_sessions"{{if eq .Sub.TriggerMode "all_sessions"}} checked{{end}}>
        <div class="lastlook-mode-copy">
          <strong>All sessions</strong>
          <span>Automatically run LastLook on every completed session routed to your organization.</span>
        </div>
      </label>
    </div>
    <div class="row"><button type="submit" class="btn btn-sm">Save trigger mode</button></div>
  </form>
  {{else}}
  <p class="muted">Trigger mode is currently set to <strong>{{.TriggerModeLabel}}</strong>. Only an organization admin can change the organization-wide trigger mode.</p>
  {{end}}
</section>

<section class="card stack-sm" id="lastlook-depth-settings">
  <div class="subgroup-head">
    <h2>Analysis Depth</h2>
    <span class="badge">Current: {{.AnalysisDepthLabel}}</span>
  </div>
  {{if .CanManageOrg}}
  <form method="POST" action="/app/marketplace/plugins/lastlook/settings" class="stack-sm">
    <input type="hidden" name="action" value="analysis_depth">
    <input type="hidden" name="return_to" value="settings">
    <div class="lastlook-mode-grid">
      <label class="lastlook-mode-card{{if ne .AnalysisDepth "deep"}} is-selected{{end}}">
        <input type="radio" name="analysis_depth" value="standard"{{if ne .AnalysisDepth "deep"}} checked{{end}}>
        <div class="lastlook-mode-copy">
          <strong>Standard ({{.StandardCredits}} credit / review)</strong>
          <span>Fast, balanced pre-merge reviews ideal for automatic PR checks and everyday sessions.</span>
        </div>
      </label>
      <label class="lastlook-mode-card{{if eq .AnalysisDepth "deep"}} is-selected{{end}}">
        <input type="radio" name="analysis_depth" value="deep"{{if eq .AnalysisDepth "deep"}} checked{{end}}>
        <div class="lastlook-mode-copy">
          <strong>Deep ({{.DeepCredits}} credits / review · 2× credits)</strong>
          <span>Deeper multi-file code reasoning for catching subtle edge cases, logic bugs, and architectural trade-offs.</span>
        </div>
      </label>
    </div>
    <div class="row"><button type="submit" class="btn btn-sm">Save analysis depth</button></div>
  </form>
  {{else}}
  <p class="muted">Analysis depth is currently set to <strong>{{.AnalysisDepthLabel}}</strong>. Only an organization admin can change the default depth; any member can still trigger a one-off Deep re-run from a LastLook report.</p>
  {{end}}
</section>

<section class="card stack-sm" id="lastlook-scope-settings">
  <div class="subgroup-head">
    <h2>Organization, Team &amp; Squad Enablement</h2>
    {{if .CanManageOrg}}<span class="badge">Organization Admin</span>{{else if .IsTeamAdmin}}<span class="badge">Team Admin</span>{{end}}
  </div>

  <div class="subgroup-card">
    <div class="subgroup-head">
      <div>
        <strong>Organization: {{.Org.Name}}</strong>
        <div class="muted" style="font-size:0.8rem">Master switch for auto-synthesis and on-demand LastLook requests across the entire organization.</div>
      </div>
      {{if .CanManageOrg}}
      <form method="POST" action="/app/marketplace/plugins/lastlook/settings" data-lastlook-org-toggle>
        <input type="hidden" name="action" value="org_toggle">
        <input type="hidden" name="return_to" value="settings">
        <input type="hidden" name="enabled" value="{{if .Sub.Enabled}}0{{else}}1{{end}}">
        <button type="submit" role="switch" aria-checked="{{if .Sub.Enabled}}true{{else}}false{{end}}" class="switch-btn {{if .Sub.Enabled}}is-on{{end}}">
          <span class="switch-track"><span class="switch-thumb"></span></span>
          <span class="switch-label">{{if .Sub.Enabled}}Org Enabled{{else}}Org Disabled{{end}}</span>
        </button>
      </form>
      {{else}}
      <span class="badge">{{if .Sub.Enabled}}Enabled{{else}}Disabled by org admin{{end}}</span>
      {{end}}
    </div>
  </div>

  {{if .Teams}}
  <div class="stack-sm" style="margin-top:8px">
    <h3 style="margin:4px 0 0">Teams ({{len .Teams}})</h3>
    {{range $t := .Teams}}
    <div class="subgroup-card" data-lastlook-team-row="{{$t.ID}}">
      <div class="subgroup-head">
        <div>
          <strong>{{$t.Name}}</strong> <span class="muted">({{len $t.Members}} member{{if ne (len $t.Members) 1}}s{{end}})</span>
          {{if $t.InheritedDisabled}}<span class="badge">Paused at org level</span>{{end}}
        </div>
        {{if $t.CanToggle}}
        <form method="POST" action="/app/marketplace/plugins/lastlook/settings" data-lastlook-team-toggle="{{$t.ID}}">
          <input type="hidden" name="action" value="team_toggle">
          <input type="hidden" name="team_id" value="{{$t.ID}}">
          <input type="hidden" name="return_to" value="settings">
          <input type="hidden" name="enabled" value="{{if $t.LastLookEnabled}}0{{else}}1{{end}}">
          <button type="submit" role="switch" aria-checked="{{if $t.LastLookEnabled}}true{{else}}false{{end}}" class="switch-btn {{if $t.LastLookEnabled}}is-on{{end}}">
            <span class="switch-track"><span class="switch-thumb"></span></span>
            <span class="switch-label">{{if $t.LastLookEnabled}}Team Enabled{{else}}Team Disabled{{end}}</span>
          </button>
        </form>
        {{else}}
        <span class="badge">{{if $t.EffectiveEnabled}}Team Enabled{{else}}Team Disabled{{end}}</span>
        {{end}}
      </div>
      {{if and $.CanManageOrg $t.Members}}
      <div class="muted" style="font-size:0.76rem;margin-top:4px">Team admins can disable or re-enable LastLook for squads within {{$t.Name}}:</div>
      <ul class="member-chips" style="margin-top:4px">
        {{range $em := $t.Members}}
        {{$isAdmin := $t.IsAdmin $em}}
        <li class="member-chip">
          <span>{{$em}}</span>
          {{if $isAdmin}}<span class="badge">Team Admin</span>{{end}}
          <form method="POST" action="/app/marketplace/plugins/lastlook/settings" style="display:inline">
            <input type="hidden" name="action" value="team_admin">
            <input type="hidden" name="team_id" value="{{$t.ID}}">
            <input type="hidden" name="email" value="{{$em}}">
            <input type="hidden" name="role" value="{{if $isAdmin}}member{{else}}admin{{end}}">
            <input type="hidden" name="return_to" value="settings">
            <button type="submit" class="ghost btn-xs">{{if $isAdmin}}Revoke admin{{else}}Make team admin{{end}}</button>
          </form>
        </li>
        {{end}}
      </ul>
      {{end}}
    </div>
    {{end}}
  </div>
  {{end}}

  {{if .Squads}}
  <div class="stack-sm" style="margin-top:8px">
    <h3 style="margin:4px 0 0">Squads ({{len .Squads}})</h3>
    {{range $sq := .Squads}}
    <div class="subgroup-card" data-lastlook-squad-row="{{$sq.ID}}">
      <div class="subgroup-head">
        <div>
          <strong>{{$sq.Name}}</strong> <span class="badge">Team: {{$sq.TeamName}}</span> <span class="muted">({{len $sq.Members}} member{{if ne (len $sq.Members) 1}}s{{end}})</span>
          {{if $sq.InheritedDisabled}}<span class="badge">{{$sq.InheritedReason}}</span>{{end}}
        </div>
        {{if $sq.CanToggle}}
        <form method="POST" action="/app/marketplace/plugins/lastlook/settings" data-lastlook-squad-toggle="{{$sq.ID}}">
          <input type="hidden" name="action" value="squad_toggle">
          <input type="hidden" name="squad_id" value="{{$sq.ID}}">
          <input type="hidden" name="return_to" value="settings">
          <input type="hidden" name="enabled" value="{{if $sq.LastLookEnabled}}0{{else}}1{{end}}">
          <button type="submit" role="switch" aria-checked="{{if $sq.LastLookEnabled}}true{{else}}false{{end}}" class="switch-btn {{if $sq.LastLookEnabled}}is-on{{end}}">
            <span class="switch-track"><span class="switch-thumb"></span></span>
            <span class="switch-label">{{if $sq.LastLookEnabled}}Squad Enabled{{else}}Squad Disabled{{end}}</span>
          </button>
        </form>
        {{else}}
        <span class="badge">{{if $sq.EffectiveEnabled}}Squad Enabled{{else}}Squad Disabled{{end}}</span>
        {{end}}
      </div>
    </div>
    {{end}}
  </div>
  {{else if or .CanManageOrg .IsTeamAdmin}}
  <p class="muted" style="margin-top:8px">No squads have been created yet. Create teams and squads in <a href="/app/organization">Organization</a> to manage per-squad LastLook access.</p>
  {{end}}
</section>
</main>
`+marketplaceModalScript+`</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))
