//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise

package api

import (
	"net/http"

	"github.com/23Step/23step/server/internal/pluginops"
	"github.com/23Step/23step/server/internal/tenant"
)

func (s *Server) collabForAudit(r *http.Request, p tenant.Principal, hasPrincipal, inSameOrg bool, doc tenant.AuditDocument) (pluginCollabView, pluginops.PluginDoc) {
	return s.collabForDoc(r, p, hasPrincipal, pluginops.FromAuditDoc(doc, !inSameOrg))
}

func (s *Server) collabForLoreSync(r *http.Request, p tenant.Principal, hasPrincipal, inSameOrg bool, doc tenant.LoreSync) (pluginCollabView, pluginops.PluginDoc) {
	return s.collabForDoc(r, p, hasPrincipal, pluginops.FromLoreSync(doc, !inSameOrg))
}

func (s *Server) collabForLorePage(r *http.Request, p tenant.Principal, hasPrincipal, inSameOrg bool, pg tenant.LorePage) (pluginCollabView, pluginops.PluginDoc) {
	return s.collabForDoc(r, p, hasPrincipal, pluginops.FromLorePage(pg, !inSameOrg))
}

func (s *Server) collabForStride(r *http.Request, p tenant.Principal, hasPrincipal, inSameOrg bool, doc tenant.StrideDocument) (pluginCollabView, pluginops.PluginDoc) {
	return s.collabForDoc(r, p, hasPrincipal, pluginops.FromStrideDoc(doc, !inSameOrg))
}

func (s *Server) collabForDebtRadar(r *http.Request, p tenant.Principal, hasPrincipal, inSameOrg bool, doc tenant.DebtRadarDocument) (pluginCollabView, pluginops.PluginDoc) {
	return s.collabForDoc(r, p, hasPrincipal, pluginops.FromDebtRadarDoc(doc, !inSameOrg))
}

func (s *Server) collabForPolygraph(r *http.Request, p tenant.Principal, hasPrincipal, inSameOrg bool, doc tenant.PolygraphDocument) (pluginCollabView, pluginops.PluginDoc) {
	return s.collabForDoc(r, p, hasPrincipal, pluginops.FromPolygraphDoc(doc, !inSameOrg))
}

func (s *Server) collabForGuideCraft(r *http.Request, p tenant.Principal, hasPrincipal, inSameOrg bool, doc tenant.GuideCraftDocument) (pluginCollabView, pluginops.PluginDoc) {
	return s.collabForDoc(r, p, hasPrincipal, pluginops.FromGuideCraftDoc(doc, !inSameOrg))
}

func (s *Server) collabForSchemaWatch(r *http.Request, p tenant.Principal, hasPrincipal, inSameOrg bool, doc tenant.SchemaWatchDocument) (pluginCollabView, pluginops.PluginDoc) {
	return s.collabForDoc(r, p, hasPrincipal, pluginops.FromSchemaWatchDoc(doc, !inSameOrg))
}

func (s *Server) collabForTestForge(r *http.Request, p tenant.Principal, hasPrincipal, inSameOrg bool, doc tenant.TestForgeDocument) (pluginCollabView, pluginops.PluginDoc) {
	return s.collabForDoc(r, p, hasPrincipal, pluginops.FromTestForgeDoc(doc, !inSameOrg))
}

func (s *Server) collabForShipLog(r *http.Request, p tenant.Principal, hasPrincipal, inSameOrg bool, doc tenant.ShipLogDocument) (pluginCollabView, pluginops.PluginDoc) {
	return s.collabForDoc(r, p, hasPrincipal, pluginops.FromShipLogDoc(doc, !inSameOrg))
}

func (s *Server) collabForTechRadarSweep(r *http.Request, p tenant.Principal, hasPrincipal, inSameOrg bool, doc tenant.TechRadarSweep) (pluginCollabView, pluginops.PluginDoc) {
	return s.collabForDoc(r, p, hasPrincipal, pluginops.FromTechRadarSweep(doc, !inSameOrg))
}

func (s *Server) collabForTechRadarBlip(r *http.Request, p tenant.Principal, hasPrincipal, inSameOrg bool, b tenant.TechRadarBlip) (pluginCollabView, pluginops.PluginDoc) {
	return s.collabForDoc(r, p, hasPrincipal, pluginops.FromTechRadarBlip(b, !inSameOrg))
}

func (s *Server) collabForSkilled(r *http.Request, p tenant.Principal, hasPrincipal, inSameOrg bool, doc tenant.SkilledDocument) (pluginCollabView, pluginops.PluginDoc) {
	return s.collabForDoc(r, p, hasPrincipal, pluginops.FromSkilledDoc(doc, !inSameOrg))
}
