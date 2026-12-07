package api

import (
	"context"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/23Step/23step/server/internal/tenant"
)

func shipLogKindBadge(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "fix":
		return "Fix & Reliability"
	case "improvement":
		return "Product Enhancement"
	case "breaking":
		return "Breaking & Migration"
	case "ops":
		return "Platform & Delivery"
	default:
		return "Feature Launch"
	}
}

// populateListedSessionsPlugins loads all org plugin subscriptions, group overrides,
// and relevant member memberships in one DB transaction, then fetches active plugin
// status maps concurrently before populating every listedSession.
func (s *Server) populateListedSessionsPlugins(ctx context.Context, p tenant.Principal, sessions []listedSession, now time.Time) *tenant.PluginAccessEvaluator {
	if s == nil || s.accounts == nil || p.OrgID == "" || len(sessions) == 0 {
		return nil
	}
	sids := make([]string, len(sessions))
	owners := make([]string, len(sessions))
	for i := range sessions {
		sids[i] = sessions[i].SessionID
		owners[i] = sessions[i].OwnerEmail
	}
	eval := s.accounts.LoadPluginAccessEvaluator(ctx, p.OrgID, p.Email, owners, now)
	if !eval.HasAnyActive() {
		return eval
	}

	var (
		cMap      map[string]tenant.LastLookDocument
		slMap     map[string]tenant.ShipLogDocument
		lMap      map[string]tenant.LoreSync
		sMap      map[string]tenant.StrideDocument
		drMap     map[string]tenant.DebtRadarDocument
		pgMap     map[string]tenant.PolygraphDocument
		aegisMap  map[string]tenant.AuditDocument
		attestMap map[string]tenant.AuditDocument
		swMap     map[string]tenant.SchemaWatchDocument
		tfMap     map[string]tenant.TestForgeDocument
		gcMap      map[string]tenant.GuideCraftDocument
		trMap      map[string]tenant.TechRadarSweep
		skilledMap map[string]tenant.SkilledDocument
	)

	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	run := func(fn func()) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			fn()
		}()
	}

	lastlookActive := eval.Active(tenant.PluginLastLook)
	shipLogActive := eval.Active(tenant.PluginShipLog)
	loreActive := eval.Active(tenant.PluginLore)
	strideActive := eval.Active(tenant.PluginStride)
	debtRadarActive := eval.Active(tenant.PluginDebtRadar)
	polygraphActive := eval.Active(tenant.PluginPolygraph)
	aegisActive := eval.Active(tenant.PluginAegis)
	attestActive := eval.Active(tenant.PluginAttest)
	schemaWatchActive := eval.Active(tenant.PluginSchemaWatch)
	testForgeActive := eval.Active(tenant.PluginTestForge)
	guideCraftActive := eval.Active(tenant.PluginGuideCraft)
	techRadarActive := eval.Active(tenant.PluginTechRadar)
	skilledActive := eval.Active(tenant.PluginSkilled)

	if lastlookActive {
		run(func() { cMap = s.accounts.LastLookStatusMap(ctx, p, sids) })
	}
	if shipLogActive {
		run(func() { slMap = s.accounts.ShipLogStatusMap(ctx, p, sids) })
	}
	if loreActive {
		run(func() { lMap = s.accounts.LoreStatusMap(ctx, p, sids) })
	}
	if strideActive {
		run(func() { sMap = s.accounts.StrideStatusMap(ctx, p, sids) })
	}
	if debtRadarActive {
		run(func() { drMap = s.accounts.DebtRadarStatusMap(ctx, p, sids) })
	}
	if polygraphActive {
		run(func() { pgMap = s.accounts.PolygraphStatusMap(ctx, p, sids) })
	}
	if aegisActive {
		run(func() { aegisMap = s.accounts.AuditStatusMap(ctx, p, tenant.PluginAegis, sids) })
	}
	if attestActive {
		run(func() { attestMap = s.accounts.AuditStatusMap(ctx, p, tenant.PluginAttest, sids) })
	}
	if schemaWatchActive {
		run(func() { swMap = s.accounts.SchemaWatchStatusMap(ctx, p, sids) })
	}
	if testForgeActive {
		run(func() { tfMap = s.accounts.TestForgeStatusMap(ctx, p, sids) })
	}
	if guideCraftActive {
		run(func() { gcMap = s.accounts.GuideCraftStatusMap(ctx, p, sids) })
	}
	if techRadarActive {
		run(func() { trMap = s.accounts.TechRadarStatusMap(ctx, p, sids) })
	}
	if skilledActive {
		run(func() { skilledMap = s.accounts.SkilledStatusMap(ctx, p, sids) })
	}
	wg.Wait()

	for i := range sessions {
		sid := sessions[i].SessionID
		esc := url.PathEscape(sid)
		owner := sessions[i].OwnerEmail

		if lastlookActive {
			sessions[i].LastLookSubscribed = true
			sessions[i].LastLookEnabled = eval.EnabledForSession(tenant.PluginLastLook, owner)
			sessions[i].LastLookHref = "/app/marketplace/lastlook/" + esc
			sessions[i].LastLookGenerateHref = "/app/marketplace/lastlook/" + esc + "/generate"
			if doc, found := cMap[sid]; found {
				sessions[i].LastLookStatus = doc.Status
				sessions[i].LastLookVerdict = doc.Verdict
			}
		}
		if shipLogActive {
			sessions[i].ShipLogSubscribed = true
			sessions[i].ShipLogEnabled = eval.EnabledForSession(tenant.PluginShipLog, owner)
			sessions[i].ShipLogHref = "/app/marketplace/shiplog/" + esc
			if doc, found := slMap[sid]; found {
				sessions[i].ShipLogStatus = doc.Status
				sessions[i].ShipLogKind = shipLogKindBadge(doc.ChangeKind)
			}
		}
		if loreActive {
			sessions[i].LoreSubscribed = true
			sessions[i].LoreEnabled = eval.EnabledForSession(tenant.PluginLore, owner)
			sessions[i].LoreHref = "/app/marketplace/lore/" + esc
			sessions[i].LoreGenerateHref = "/app/marketplace/lore/" + esc + "/generate"
			if doc, found := lMap[sid]; found {
				sessions[i].LoreStatus = doc.Status
			}
		}
		if strideActive {
			sessions[i].StrideSubscribed = true
			sessions[i].StrideEnabled = eval.EnabledForSession(tenant.PluginStride, owner)
			sessions[i].StrideHref = "/app/marketplace/stride/" + esc
			if doc, found := sMap[sid]; found {
				sessions[i].StrideStatus = doc.Status
				sessions[i].StrideScore = doc.Score
				sessions[i].StrideVerdict = doc.Verdict
			}
		}
		if debtRadarActive {
			sessions[i].DebtRadarSubscribed = true
			sessions[i].DebtRadarEnabled = eval.EnabledForSession(tenant.PluginDebtRadar, owner)
			sessions[i].DebtRadarHref = "/app/marketplace/debtradar/" + esc
			if doc, found := drMap[sid]; found {
				sessions[i].DebtRadarStatus = doc.Status
				sessions[i].DebtRadarScore = doc.Score
				sessions[i].DebtRadarShortcuts = doc.ShortcutCount
				sessions[i].DebtRadarVerdict = doc.Verdict
			}
		}
		if polygraphActive {
			sessions[i].PolygraphSubscribed = true
			sessions[i].PolygraphEnabled = eval.EnabledForSession(tenant.PluginPolygraph, owner)
			sessions[i].PolygraphHref = "/app/marketplace/polygraph/" + esc
			if doc, found := pgMap[sid]; found {
				sessions[i].PolygraphStatus = doc.Status
				sessions[i].PolygraphScore = doc.Score
				sessions[i].PolygraphAnomalies = doc.AnomalyCount
				sessions[i].PolygraphVerdict = doc.Verdict
			}
		}
		if aegisActive {
			sessions[i].AegisSubscribed = true
			sessions[i].AegisEnabled = eval.EnabledForSession(tenant.PluginAegis, owner)
			sessions[i].AegisHref = "/app/marketplace/aegis/" + esc
			if doc, found := aegisMap[sid]; found {
				sessions[i].AegisStatus = doc.Status
				sessions[i].AegisVerdict = doc.Verdict
				sessions[i].AegisScore = doc.Score
			}
		}
		if attestActive {
			sessions[i].AttestSubscribed = true
			sessions[i].AttestEnabled = eval.EnabledForSession(tenant.PluginAttest, owner)
			sessions[i].AttestHref = "/app/marketplace/attest/" + esc
			if doc, found := attestMap[sid]; found {
				sessions[i].AttestStatus = doc.Status
				sessions[i].AttestVerdict = doc.Verdict
				sessions[i].AttestScore = doc.Score
			}
		}
		if schemaWatchActive {
			sessions[i].SchemaWatchSubscribed = true
			sessions[i].SchemaWatchEnabled = eval.EnabledForSession(tenant.PluginSchemaWatch, owner)
			sessions[i].SchemaWatchHref = "/app/marketplace/schemawatch/" + esc
			if doc, found := swMap[sid]; found {
				sessions[i].SchemaWatchStatus = doc.Status
				sessions[i].SchemaWatchScore = doc.Score
				sessions[i].SchemaWatchBreaking = doc.BreakingCount
				sessions[i].SchemaWatchVerdict = doc.Verdict
			}
		}
		if testForgeActive {
			sessions[i].TestForgeSubscribed = true
			sessions[i].TestForgeEnabled = eval.EnabledForSession(tenant.PluginTestForge, owner)
			sessions[i].TestForgeHref = "/app/marketplace/testforge/" + esc
			if doc, found := tfMap[sid]; found {
				sessions[i].TestForgeStatus = doc.Status
				sessions[i].TestForgeScore = doc.Score
				sessions[i].TestForgeVerdict = doc.Verdict
				sessions[i].TestForgeE2ECount = doc.E2ECount
				sessions[i].TestForgeUnitCount = doc.UnitCount
			}
		}
		if guideCraftActive {
			sessions[i].GuideCraftSubscribed = true
			sessions[i].GuideCraftEnabled = eval.EnabledForSession(tenant.PluginGuideCraft, owner)
			sessions[i].GuideCraftHref = "/app/marketplace/guidecraft/" + esc
			if doc, found := gcMap[sid]; found {
				sessions[i].GuideCraftStatus = doc.Status
				sessions[i].GuideCraftVerdict = doc.Verdict
				sessions[i].GuideCraftScore = doc.ReadinessScore
				sessions[i].GuideCraftStepCount = doc.GuideStepCount
			}
		}
		if techRadarActive {
			sessions[i].TechRadarSubscribed = true
			sessions[i].TechRadarEnabled = eval.EnabledForSession(tenant.PluginTechRadar, owner)
			sessions[i].TechRadarHref = "/app/marketplace/techradar/" + esc
			sessions[i].TechRadarGenerateHref = "/app/marketplace/techradar/" + esc + "/generate"
			if doc, found := trMap[sid]; found {
				sessions[i].TechRadarStatus = doc.Status
				sessions[i].TechRadarBlips = doc.BlipsCreated + doc.BlipsMoved + doc.BlipsUpdated
			}
		}
		if skilledActive {
			sessions[i].SkilledSubscribed = true
			sessions[i].SkilledEnabled = eval.EnabledForSession(tenant.PluginSkilled, owner)
			sessions[i].SkilledHref = "/app/marketplace/skilled/" + esc
			if doc, found := skilledMap[sid]; found {
				sessions[i].SkilledStatus = doc.Status
				sessions[i].SkilledName = doc.SkillName
				sessions[i].SkilledScore = doc.QualityScore
				sessions[i].SkilledVerdict = doc.Verdict
			}
		}
	}
	return eval
}

// populateListedStepsPlugins populates LastLook, Stride, SchemaWatch, TestForge, and
// (optionally) DebtRadar badges on listedStep rows using a single PluginAccessEvaluator
// and concurrent status lookups.
func (s *Server) populateListedStepsPlugins(ctx context.Context, p tenant.Principal, rows []listedStep, now time.Time, eval *tenant.PluginAccessEvaluator, includeDebtRadar bool) {
	if s == nil || s.accounts == nil || p.OrgID == "" || len(rows) == 0 {
		return
	}
	if eval == nil {
		owners := make([]string, len(rows))
		for i := range rows {
			owners[i] = rows[i].OwnerEmail
		}
		eval = s.accounts.LoadPluginAccessEvaluator(ctx, p.OrgID, p.Email, owners, now)
	}
	lastlookActive := eval.Active(tenant.PluginLastLook)
	strideActive := eval.Active(tenant.PluginStride)
	schemaWatchActive := eval.Active(tenant.PluginSchemaWatch)
	testForgeActive := eval.Active(tenant.PluginTestForge)
	debtRadarActive := includeDebtRadar && eval.Active(tenant.PluginDebtRadar)
	polygraphActive := includeDebtRadar && eval.Active(tenant.PluginPolygraph)
	if !lastlookActive && !strideActive && !schemaWatchActive && !testForgeActive && !debtRadarActive && !polygraphActive {
		return
	}

	effSIDs := make([]string, len(rows))
	seen := make(map[string]bool, len(rows))
	sids := make([]string, 0, len(rows))
	for i := range rows {
		csid := effectiveLastLookSessionID(rows[i].SessionID, rows[i].ID)
		effSIDs[i] = csid
		if lastlookActive {
			rows[i].LastLookSessionID = csid
		}
		if strideActive {
			rows[i].StrideSessionID = csid
		}
		if schemaWatchActive {
			rows[i].SchemaWatchSessionID = csid
		}
		if testForgeActive {
			rows[i].TestForgeSessionID = csid
		}
		if debtRadarActive {
			rows[i].DebtRadarSessionID = csid
		}
		if polygraphActive {
			rows[i].PolygraphSessionID = csid
		}
		if csid != "" && !seen[csid] {
			seen[csid] = true
			sids = append(sids, csid)
		}
	}

	var (
		cMap  map[string]tenant.LastLookDocument
		sMap  map[string]tenant.StrideDocument
		swMap map[string]tenant.SchemaWatchDocument
		tfMap map[string]tenant.TestForgeDocument
		drMap map[string]tenant.DebtRadarDocument
		pgMap map[string]tenant.PolygraphDocument
	)
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	run := func(fn func()) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			fn()
		}()
	}
	if lastlookActive {
		run(func() { cMap = s.accounts.LastLookStatusMap(ctx, p, sids) })
	}
	if strideActive {
		run(func() { sMap = s.accounts.StrideStatusMap(ctx, p, sids) })
	}
	if schemaWatchActive {
		run(func() { swMap = s.accounts.SchemaWatchStatusMap(ctx, p, sids) })
	}
	if testForgeActive {
		run(func() { tfMap = s.accounts.TestForgeStatusMap(ctx, p, sids) })
	}
	if debtRadarActive {
		run(func() { drMap = s.accounts.DebtRadarStatusMap(ctx, p, sids) })
	}
	if polygraphActive {
		run(func() { pgMap = s.accounts.PolygraphStatusMap(ctx, p, sids) })
	}
	wg.Wait()

	for i := range rows {
		csid := effSIDs[i]
		if csid == "" {
			continue
		}
		esc := url.PathEscape(csid)
		owner := strings.ToLower(strings.TrimSpace(rows[i].OwnerEmail))

		if lastlookActive {
			rows[i].LastLookSubscribed = true
			rows[i].LastLookEnabled = eval.EnabledForSession(tenant.PluginLastLook, owner)
			rows[i].LastLookHref = "/app/marketplace/lastlook/" + esc
			if doc, found := cMap[csid]; found {
				rows[i].LastLookStatus = doc.Status
				rows[i].LastLookVerdict = doc.Verdict
			}
		}
		if strideActive {
			rows[i].StrideSubscribed = true
			rows[i].StrideEnabled = eval.EnabledForSession(tenant.PluginStride, owner)
			rows[i].StrideHref = "/app/marketplace/stride/" + esc
			if doc, found := sMap[csid]; found {
				rows[i].StrideStatus = doc.Status
				rows[i].StrideScore = doc.Score
				rows[i].StrideVerdict = doc.Verdict
			}
		}
		if schemaWatchActive {
			rows[i].SchemaWatchSubscribed = true
			rows[i].SchemaWatchEnabled = eval.EnabledForSession(tenant.PluginSchemaWatch, owner)
			rows[i].SchemaWatchHref = "/app/marketplace/schemawatch/" + esc
			if doc, found := swMap[csid]; found {
				rows[i].SchemaWatchStatus = doc.Status
				rows[i].SchemaWatchScore = doc.Score
				rows[i].SchemaWatchBreaking = doc.BreakingCount
				rows[i].SchemaWatchVerdict = doc.Verdict
			}
		}
		if testForgeActive {
			rows[i].TestForgeSubscribed = true
			rows[i].TestForgeEnabled = eval.EnabledForSession(tenant.PluginTestForge, owner)
			rows[i].TestForgeHref = "/app/marketplace/testforge/" + esc
			if doc, found := tfMap[csid]; found {
				rows[i].TestForgeStatus = doc.Status
				rows[i].TestForgeScore = doc.Score
				rows[i].TestForgeVerdict = doc.Verdict
			}
		}
		if debtRadarActive {
			rows[i].DebtRadarSubscribed = true
			rows[i].DebtRadarEnabled = eval.EnabledForSession(tenant.PluginDebtRadar, owner)
			rows[i].DebtRadarHref = "/app/marketplace/debtradar/" + esc
			if doc, found := drMap[csid]; found {
				rows[i].DebtRadarStatus = doc.Status
				rows[i].DebtRadarScore = doc.Score
				rows[i].DebtRadarShortcuts = doc.ShortcutCount
				rows[i].DebtRadarVerdict = doc.Verdict
			}
		}
		if polygraphActive {
			rows[i].PolygraphSubscribed = true
			rows[i].PolygraphEnabled = eval.EnabledForSession(tenant.PluginPolygraph, owner)
			rows[i].PolygraphHref = "/app/marketplace/polygraph/" + esc
			if doc, found := pgMap[csid]; found {
				rows[i].PolygraphStatus = doc.Status
				rows[i].PolygraphScore = doc.Score
				rows[i].PolygraphAnomalies = doc.AnomalyCount
				rows[i].PolygraphVerdict = doc.Verdict
			}
		}
	}
}
