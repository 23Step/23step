//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise

package api

import (
	"context"
	"net/url"
	"time"

	"github.com/23Step/23step/server/internal/tenant"
)

func (s *Server) stepPluginCatalogIDs() []string {
	if s.edition == "oss" {
		return []string{tenant.PluginLastLook}
	}
	return tenant.ExternalStepPluginIDs
}

func (s *Server) isCompiledStepPlugin(pluginID string) bool {
	if s.edition == "oss" {
		return pluginID == tenant.PluginLastLook
	}
	return tenant.IsExternalStepPlugin(pluginID)
}

func (s *Server) lookupCommercialStepPluginDoc(
	ctx context.Context,
	p tenant.Principal,
	hasPrincipal bool,
	pluginID string,
	lookupIDs []string,
	authorSessionID string,
	checkAuthorPublic bool,
	now time.Time,
) (own stepPluginLookupResult, authorPub stepPluginLookupResult) {
	switch pluginID {
	case tenant.PluginAegis, tenant.PluginAttest:
		if hasPrincipal && p.OrgID != "" {
			for _, sid := range lookupIDs {
				if sid == "" {
					continue
				}
				if d, err := s.accounts.GetAuditDocument(ctx, p, pluginID, sid); err == nil {
					own = stepPluginLookupResult{
						Found:        true,
						SessionID:    d.SessionID,
						Status:       d.Status,
						Verdict:      d.Verdict,
						Score:        d.Score,
						HasScore:     d.Status == tenant.LastLookStatusReady,
						ErrorMessage: d.ErrorMessage,
						URL:          "/app/marketplace/" + pluginID + "/" + url.PathEscape(d.SessionID),
					}
					break
				}
			}
		}
		if checkAuthorPublic && authorSessionID != "" {
			if pub, err := s.accounts.GetPublicAuditDocument(ctx, pluginID, authorSessionID); err == nil && pub.Status == tenant.LastLookStatusReady {
				authorPub = stepPluginLookupResult{
					Found:     true,
					SessionID: pub.SessionID,
					Status:    pub.Status,
					Verdict:   pub.Verdict,
					Score:     pub.Score,
					HasScore:  true,
					URL:       auditSharePath(pub),
				}
			}
		}

	case tenant.PluginDebtRadar:
		if hasPrincipal && p.OrgID != "" {
			for _, sid := range lookupIDs {
				if sid == "" {
					continue
				}
				if d, err := s.accounts.GetDebtRadarDocument(ctx, p, sid); err == nil {
					own = stepPluginLookupResult{
						Found:        true,
						SessionID:    d.SessionID,
						Status:       d.Status,
						Verdict:      d.Verdict,
						Score:        d.Score,
						HasScore:     d.Status == tenant.DebtRadarStatusReady,
						ErrorMessage: d.ErrorMessage,
						URL:          "/app/marketplace/debtradar/" + url.PathEscape(d.SessionID),
					}
					break
				}
			}
		}
		if checkAuthorPublic && authorSessionID != "" {
			if pub, err := s.accounts.GetPublicDebtRadarDocument(ctx, authorSessionID); err == nil && pub.Status == tenant.DebtRadarStatusReady {
				authorPub = stepPluginLookupResult{
					Found:     true,
					SessionID: pub.SessionID,
					Status:    pub.Status,
					Verdict:   pub.Verdict,
					Score:     pub.Score,
					HasScore:  true,
					URL:       debtRadarSharePath(pub),
				}
			}
		}

	case tenant.PluginSchemaWatch:
		if hasPrincipal && p.OrgID != "" {
			for _, sid := range lookupIDs {
				if sid == "" {
					continue
				}
				if d, err := s.accounts.GetSchemaWatchDocument(ctx, p, sid); err == nil {
					own = stepPluginLookupResult{
						Found:        true,
						SessionID:    d.SessionID,
						Status:       d.Status,
						Verdict:      d.Verdict,
						Score:        d.Score,
						HasScore:     d.Status == tenant.SchemaWatchStatusReady,
						ErrorMessage: d.ErrorMessage,
						URL:          "/app/marketplace/schemawatch/" + url.PathEscape(d.SessionID),
					}
					break
				}
			}
		}
		if checkAuthorPublic && authorSessionID != "" {
			if pub, err := s.accounts.GetPublicSchemaWatchDocument(ctx, authorSessionID); err == nil && pub.Status == tenant.SchemaWatchStatusReady {
				authorPub = stepPluginLookupResult{
					Found:     true,
					SessionID: pub.SessionID,
					Status:    pub.Status,
					Verdict:   pub.Verdict,
					Score:     pub.Score,
					HasScore:  true,
					URL:       schemaWatchSharePath(pub),
				}
			}
		}

	case tenant.PluginPolygraph:
		if hasPrincipal && p.OrgID != "" {
			for _, sid := range lookupIDs {
				if sid == "" {
					continue
				}
				if d, err := s.accounts.GetPolygraphDocument(ctx, p, sid); err == nil {
					d = s.failStalePendingPolygraphDoc(ctx, d)
					own = stepPluginLookupResult{
						Found:        true,
						SessionID:    d.SessionID,
						Status:       d.Status,
						Verdict:      d.Verdict,
						Score:        d.Score,
						HasScore:     d.Status == tenant.PolygraphStatusReady,
						ErrorMessage: d.ErrorMessage,
						URL:          "/app/marketplace/polygraph/" + url.PathEscape(d.SessionID),
					}
					break
				}
			}
		}
		if checkAuthorPublic && authorSessionID != "" {
			if pub, err := s.accounts.GetPublicPolygraphDocument(ctx, authorSessionID); err == nil && pub.Status == tenant.PolygraphStatusReady {
				authorPub = stepPluginLookupResult{
					Found:     true,
					SessionID: pub.SessionID,
					Status:    pub.Status,
					Verdict:   pub.Verdict,
					Score:     pub.Score,
					HasScore:  true,
					URL:       polygraphSharePath(pub),
				}
			}
		}

	case tenant.PluginStride:
		if hasPrincipal && p.OrgID != "" {
			for _, sid := range lookupIDs {
				if sid == "" {
					continue
				}
				if d, err := s.accounts.GetStrideDocument(ctx, p, sid); err == nil {
					own = stepPluginLookupResult{
						Found:        true,
						SessionID:    d.SessionID,
						Status:       d.Status,
						Verdict:      d.Verdict,
						Score:        d.Score,
						HasScore:     d.Status == tenant.StrideStatusReady,
						ErrorMessage: d.ErrorMessage,
						URL:          "/app/marketplace/stride/" + url.PathEscape(d.SessionID),
					}
					break
				}
			}
		}
		if checkAuthorPublic && authorSessionID != "" {
			if pub, err := s.accounts.GetPublicStrideDocument(ctx, authorSessionID); err == nil && pub.Status == tenant.StrideStatusReady {
				authorPub = stepPluginLookupResult{
					Found:     true,
					SessionID: pub.SessionID,
					Status:    pub.Status,
					Verdict:   pub.Verdict,
					Score:     pub.Score,
					HasScore:  true,
					URL:       strideSharePath(pub),
				}
			}
		}

	case tenant.PluginTestForge:
		if hasPrincipal && p.OrgID != "" {
			for _, sid := range lookupIDs {
				if sid == "" {
					continue
				}
				if d, err := s.accounts.GetTestForgeDocument(ctx, p, sid); err == nil {
					own = stepPluginLookupResult{
						Found:        true,
						SessionID:    d.SessionID,
						Status:       d.Status,
						Verdict:      d.Verdict,
						Score:        d.Score,
						HasScore:     d.Status == tenant.TestForgeStatusReady,
						ErrorMessage: d.ErrorMessage,
						URL:          "/app/marketplace/testforge/" + url.PathEscape(d.SessionID),
					}
					break
				}
			}
		}
		if checkAuthorPublic && authorSessionID != "" {
			if pub, err := s.accounts.GetPublicTestForgeDocument(ctx, authorSessionID); err == nil && pub.Status == tenant.TestForgeStatusReady {
				authorPub = stepPluginLookupResult{
					Found:     true,
					SessionID: pub.SessionID,
					Status:    pub.Status,
					Verdict:   pub.Verdict,
					Score:     pub.Score,
					HasScore:  true,
					URL:       testforgeSharePath(pub),
				}
			}
		}

	case tenant.PluginGuideCraft:
		if hasPrincipal && p.OrgID != "" {
			for _, sid := range lookupIDs {
				if sid == "" {
					continue
				}
				if d, err := s.accounts.GetGuideCraftDocument(ctx, p, sid); err == nil {
					own = stepPluginLookupResult{
						Found:        true,
						SessionID:    d.SessionID,
						Status:       d.Status,
						Verdict:      d.Verdict,
						Score:        d.ReadinessScore,
						HasScore:     d.Status == tenant.GuideCraftStatusReady && d.ReadinessScore > 0,
						ErrorMessage: d.ErrorMessage,
						URL:          "/app/marketplace/guidecraft/" + url.PathEscape(d.SessionID),
					}
					break
				}
			}
		}
		if checkAuthorPublic && authorSessionID != "" {
			if pub, err := s.accounts.GetPublicGuideCraftDocument(ctx, authorSessionID); err == nil && pub.Status == tenant.GuideCraftStatusReady {
				authorPub = stepPluginLookupResult{
					Found:     true,
					SessionID: pub.SessionID,
					Status:    pub.Status,
					Verdict:   pub.Verdict,
					Score:     pub.ReadinessScore,
					HasScore:  pub.ReadinessScore > 0,
					URL:       guidecraftSharePath(pub),
				}
			}
		}

	case tenant.PluginShipLog:
		if hasPrincipal && p.OrgID != "" {
			for _, sid := range lookupIDs {
				if sid == "" {
					continue
				}
				if d, err := s.accounts.GetShipLogDocument(ctx, p, sid); err == nil {
					own = stepPluginLookupResult{
						Found:        true,
						SessionID:    d.SessionID,
						Status:       d.Status,
						Verdict:      d.ChangeKind,
						ErrorMessage: d.ErrorMessage,
						URL:          "/app/marketplace/shiplog/" + url.PathEscape(d.SessionID),
					}
					break
				}
			}
		}
		if checkAuthorPublic && authorSessionID != "" {
			if pub, err := s.accounts.GetPublicShipLogDocument(ctx, authorSessionID); err == nil && pub.Status == tenant.ShipLogStatusReady {
				authorPub = stepPluginLookupResult{
					Found:     true,
					SessionID: pub.SessionID,
					Status:    pub.Status,
					Verdict:   pub.ChangeKind,
					URL:       shiplogSharePath(pub),
				}
			}
		}

	case tenant.PluginLore:
		if hasPrincipal && p.OrgID != "" {
			for _, sid := range lookupIDs {
				if sid == "" {
					continue
				}
				if d, err := s.accounts.GetLoreSync(ctx, p, sid); err == nil {
					own = stepPluginLookupResult{
						Found:        true,
						SessionID:    d.SessionID,
						Status:       d.Status,
						ErrorMessage: d.ErrorMessage,
						URL:          "/app/marketplace/lore/" + url.PathEscape(d.SessionID),
					}
					break
				}
			}
		}
		if checkAuthorPublic && authorSessionID != "" {
			if pub, err := s.accounts.GetPublicLoreSync(ctx, authorSessionID); err == nil && pub.Status == tenant.LoreStatusReady {
				authorPub = stepPluginLookupResult{
					Found:     true,
					SessionID: pub.SessionID,
					Status:    pub.Status,
					URL:       loreSharePath(pub),
				}
			}
		}

	case tenant.PluginTechRadar:
		if hasPrincipal && p.OrgID != "" {
			for _, sid := range lookupIDs {
				if sid == "" {
					continue
				}
				if d, err := s.accounts.GetTechRadarSweep(ctx, p, sid); err == nil {
					own = stepPluginLookupResult{
						Found:        true,
						SessionID:    d.SessionID,
						Status:       d.Status,
						ErrorMessage: d.ErrorMessage,
						URL:          "/app/marketplace/techradar/" + url.PathEscape(d.SessionID),
					}
					break
				}
			}
		}
		if checkAuthorPublic && authorSessionID != "" {
			if pub, err := s.accounts.GetPublicTechRadarSweep(ctx, authorSessionID); err == nil && pub.Status == tenant.TechRadarStatusReady {
				authorPub = stepPluginLookupResult{
					Found:     true,
					SessionID: pub.SessionID,
					Status:    pub.Status,
					URL:       techRadarSharePath(pub),
				}
			}
		}

	case tenant.PluginSkilled:
		if hasPrincipal && p.OrgID != "" {
			for _, sid := range lookupIDs {
				if sid == "" {
					continue
				}
				if d, err := s.accounts.GetSkilledDocument(ctx, p, sid); err == nil {
					own = stepPluginLookupResult{
						Found:        true,
						SessionID:    d.SessionID,
						Status:       d.Status,
						Verdict:      d.SkillName,
						Score:        d.QualityScore,
						HasScore:     d.Status == tenant.SkilledStatusReady && d.QualityScore > 0,
						ErrorMessage: d.ErrorMessage,
						URL:          "/app/marketplace/skilled/" + url.PathEscape(d.SessionID),
					}
					break
				}
			}
		}
		if checkAuthorPublic && authorSessionID != "" {
			if pub, err := s.accounts.GetPublicSkilledDocument(ctx, authorSessionID); err == nil && pub.Status == tenant.SkilledStatusReady {
				authorPub = stepPluginLookupResult{
					Found:     true,
					SessionID: pub.SessionID,
					Status:    pub.Status,
					Verdict:   pub.SkillName,
					Score:     pub.QualityScore,
					HasScore:  pub.QualityScore > 0,
					URL:       skilledSharePath(pub),
				}
			}
		}
	}
	return own, authorPub
}

func (s *Server) upsertQueuedCommercialPluginDoc(
	ctx context.Context,
	orgID, pluginID, sessionID string,
	sg tenant.SessionGroup,
	runCount int,
	ownerEmail, visibility, discoverability string,
) {
	repoKey := tenant.NormalizeLoreRepoKey(sg.GitRepo, sg.Workspace)
	switch pluginID {
	case tenant.PluginAegis, tenant.PluginAttest:
		_ = s.accounts.UpsertAuditDocument(ctx, tenant.AuditDocument{
			OrgID:           orgID,
			PluginID:        pluginID,
			SessionID:       sessionID,
			Status:          tenant.LastLookStatusQueued,
			Title:           sg.Title,
			OwnerEmail:      ownerEmail,
			Visibility:      visibility,
			Discoverability: discoverability,
			GitRepo:         sg.GitRepo,
			GitBranch:       sg.GitBranch,
			Harness:         sg.Harness,
			ModelName:       sg.Model,
			RunCount:        runCount,
		})
	case tenant.PluginDebtRadar:
		_ = s.accounts.UpsertDebtRadarDocument(ctx, tenant.DebtRadarDocument{
			OrgID:           orgID,
			SessionID:       sessionID,
			Status:          tenant.DebtRadarStatusQueued,
			Title:           sg.Title,
			OwnerEmail:      ownerEmail,
			Visibility:      visibility,
			Discoverability: discoverability,
			GitRepo:         sg.GitRepo,
			GitBranch:       sg.GitBranch,
			Harness:         sg.Harness,
			ModelName:       sg.Model,
			RunCount:        runCount,
		})
	case tenant.PluginSchemaWatch:
		_ = s.accounts.UpsertSchemaWatchDocument(ctx, tenant.SchemaWatchDocument{
			OrgID:           orgID,
			SessionID:       sessionID,
			Status:          tenant.SchemaWatchStatusQueued,
			Title:           sg.Title,
			OwnerEmail:      ownerEmail,
			Visibility:      visibility,
			Discoverability: discoverability,
			GitRepo:         sg.GitRepo,
			GitBranch:       sg.GitBranch,
			Harness:         sg.Harness,
			ModelName:       sg.Model,
			RunCount:        runCount,
		})
	case tenant.PluginPolygraph:
		_ = s.accounts.UpsertPolygraphDocument(ctx, tenant.PolygraphDocument{
			OrgID:           orgID,
			SessionID:       sessionID,
			Status:          tenant.PolygraphStatusQueued,
			Title:           sg.Title,
			OwnerEmail:      ownerEmail,
			Visibility:      visibility,
			Discoverability: discoverability,
			GitRepo:         sg.GitRepo,
			GitBranch:       sg.GitBranch,
			Harness:         sg.Harness,
			ModelName:       sg.Model,
			RunCount:        runCount,
		})
	case tenant.PluginStride:
		_ = s.accounts.UpsertStrideDocument(ctx, tenant.StrideDocument{
			OrgID:           orgID,
			SessionID:       sessionID,
			Status:          tenant.StrideStatusQueued,
			Title:           sg.Title,
			OwnerEmail:      ownerEmail,
			Visibility:      visibility,
			Discoverability: discoverability,
			GitRepo:         sg.GitRepo,
			GitBranch:       sg.GitBranch,
			Harness:         sg.Harness,
			ModelName:       sg.Model,
			RunCount:        runCount,
		})
	case tenant.PluginTestForge:
		_ = s.accounts.UpsertTestForgeDocument(ctx, tenant.TestForgeDocument{
			OrgID:           orgID,
			SessionID:       sessionID,
			Status:          tenant.TestForgeStatusQueued,
			Title:           sg.Title,
			OwnerEmail:      ownerEmail,
			Visibility:      visibility,
			Discoverability: discoverability,
			GitRepo:         sg.GitRepo,
			GitBranch:       sg.GitBranch,
			Harness:         sg.Harness,
			ModelName:       sg.Model,
			RunCount:        runCount,
		})
	case tenant.PluginGuideCraft:
		_ = s.accounts.UpsertGuideCraftDocument(ctx, tenant.GuideCraftDocument{
			OrgID:           orgID,
			SessionID:       sessionID,
			Status:          tenant.GuideCraftStatusQueued,
			Title:           sg.Title,
			OwnerEmail:      ownerEmail,
			Visibility:      visibility,
			Discoverability: discoverability,
			GitRepo:         sg.GitRepo,
			GitBranch:       sg.GitBranch,
			Harness:         sg.Harness,
			ModelName:       sg.Model,
			RunCount:        runCount,
		})
	case tenant.PluginShipLog:
		_ = s.accounts.UpsertShipLogDocument(ctx, tenant.ShipLogDocument{
			OrgID:           orgID,
			SessionID:       sessionID,
			Status:          tenant.ShipLogStatusQueued,
			Title:           sg.Title,
			OwnerEmail:      ownerEmail,
			Visibility:      visibility,
			Discoverability: discoverability,
			RepoKey:         repoKey,
			GitRepo:         sg.GitRepo,
			GitBranch:       sg.GitBranch,
			Harness:         sg.Harness,
			ModelName:       sg.Model,
			RunCount:        runCount,
		})
	case tenant.PluginLore:
		_ = s.accounts.UpsertLoreSync(ctx, tenant.LoreSync{
			OrgID:           orgID,
			SessionID:       sessionID,
			Status:          tenant.LoreStatusQueued,
			Title:           sg.Title,
			OwnerEmail:      ownerEmail,
			Visibility:      visibility,
			Discoverability: discoverability,
			RepoKey:         repoKey,
			GitRepo:         sg.GitRepo,
			GitBranch:       sg.GitBranch,
			Harness:         sg.Harness,
			ModelName:       sg.Model,
			RunCount:        runCount,
		})
	case tenant.PluginTechRadar:
		_ = s.accounts.UpsertTechRadarSweep(ctx, tenant.TechRadarSweep{
			OrgID:           orgID,
			SessionID:       sessionID,
			Status:          tenant.TechRadarStatusQueued,
			Title:           sg.Title,
			OwnerEmail:      ownerEmail,
			Visibility:      visibility,
			Discoverability: discoverability,
			RepoKey:         repoKey,
			GitRepo:         sg.GitRepo,
			GitBranch:       sg.GitBranch,
			Harness:         sg.Harness,
			ModelName:       sg.Model,
			RunCount:        runCount,
		})
	case tenant.PluginSkilled:
		_ = s.accounts.UpsertSkilledDocument(ctx, tenant.SkilledDocument{
			OrgID:              orgID,
			SessionID:          sessionID,
			SourceSessionIDs:   []string{sessionID},
			SourceSessionCount: 1,
			Status:             tenant.SkilledStatusQueued,
			Title:              sg.Title,
			OwnerEmail:         ownerEmail,
			Visibility:         visibility,
			Discoverability:    discoverability,
			GitRepo:            sg.GitRepo,
			GitBranch:          sg.GitBranch,
			Harness:            sg.Harness,
			ModelName:          sg.Model,
			RunCount:           runCount,
		})
	}
}

func (s *Server) markQueuedCommercialPluginFailed(
	ctx context.Context,
	orgID, pluginID, sessionID string,
	sg tenant.SessionGroup,
	ownerEmail, visibility, discoverability, reason string,
) {
	repoKey := tenant.NormalizeLoreRepoKey(sg.GitRepo, sg.Workspace)
	switch pluginID {
	case tenant.PluginAegis, tenant.PluginAttest:
		_ = s.accounts.UpsertAuditDocument(ctx, tenant.AuditDocument{
			OrgID: orgID, PluginID: pluginID, SessionID: sessionID,
			Status: tenant.LastLookStatusFailed, Title: sg.Title, OwnerEmail: ownerEmail,
			Visibility: visibility, Discoverability: discoverability, ErrorMessage: reason,
		})
	case tenant.PluginDebtRadar:
		_ = s.accounts.UpsertDebtRadarDocument(ctx, tenant.DebtRadarDocument{
			OrgID: orgID, SessionID: sessionID, Status: tenant.DebtRadarStatusFailed,
			Title: sg.Title, OwnerEmail: ownerEmail, Visibility: visibility,
			Discoverability: discoverability, ErrorMessage: reason,
		})
	case tenant.PluginSchemaWatch:
		_ = s.accounts.UpsertSchemaWatchDocument(ctx, tenant.SchemaWatchDocument{
			OrgID: orgID, SessionID: sessionID, Status: tenant.SchemaWatchStatusFailed,
			Title: sg.Title, OwnerEmail: ownerEmail, Visibility: visibility,
			Discoverability: discoverability, ErrorMessage: reason,
		})
	case tenant.PluginPolygraph:
		_, _ = s.accounts.MarkQueuedPolygraphFailed(ctx, orgID, sessionID, reason)
	case tenant.PluginStride:
		_ = s.accounts.UpsertStrideDocument(ctx, tenant.StrideDocument{
			OrgID: orgID, SessionID: sessionID, Status: tenant.StrideStatusFailed,
			Title: sg.Title, OwnerEmail: ownerEmail, Visibility: visibility,
			Discoverability: discoverability, ErrorMessage: reason,
		})
	case tenant.PluginTestForge:
		_ = s.accounts.UpsertTestForgeDocument(ctx, tenant.TestForgeDocument{
			OrgID: orgID, SessionID: sessionID, Status: tenant.TestForgeStatusFailed,
			Title: sg.Title, OwnerEmail: ownerEmail, Visibility: visibility,
			Discoverability: discoverability, ErrorMessage: reason,
		})
	case tenant.PluginGuideCraft:
		_ = s.accounts.UpsertGuideCraftDocument(ctx, tenant.GuideCraftDocument{
			OrgID: orgID, SessionID: sessionID, Status: tenant.GuideCraftStatusFailed,
			Title: sg.Title, OwnerEmail: ownerEmail, Visibility: visibility,
			Discoverability: discoverability, ErrorMessage: reason,
		})
	case tenant.PluginShipLog:
		_ = s.accounts.UpsertShipLogDocument(ctx, tenant.ShipLogDocument{
			OrgID: orgID, SessionID: sessionID, Status: tenant.ShipLogStatusFailed,
			Title: sg.Title, OwnerEmail: ownerEmail, Visibility: visibility,
			Discoverability: discoverability, RepoKey: repoKey, ErrorMessage: reason,
		})
	case tenant.PluginLore:
		_ = s.accounts.UpsertLoreSync(ctx, tenant.LoreSync{
			OrgID: orgID, SessionID: sessionID, Status: tenant.LoreStatusFailed,
			Title: sg.Title, OwnerEmail: ownerEmail, Visibility: visibility,
			Discoverability: discoverability, RepoKey: repoKey, ErrorMessage: reason,
		})
	case tenant.PluginTechRadar:
		_ = s.accounts.UpsertTechRadarSweep(ctx, tenant.TechRadarSweep{
			OrgID: orgID, SessionID: sessionID, Status: tenant.TechRadarStatusFailed,
			Title: sg.Title, OwnerEmail: ownerEmail, Visibility: visibility,
			Discoverability: discoverability, RepoKey: repoKey, ErrorMessage: reason,
		})
	case tenant.PluginSkilled:
		_ = s.accounts.UpsertSkilledDocument(ctx, tenant.SkilledDocument{
			OrgID: orgID, SessionID: sessionID, SourceSessionIDs: []string{sessionID},
			SourceSessionCount: 1, Status: tenant.SkilledStatusFailed,
			Title: sg.Title, OwnerEmail: ownerEmail, Visibility: visibility,
			Discoverability: discoverability, ErrorMessage: reason,
		})
	}
}
