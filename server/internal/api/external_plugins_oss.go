//go:build !ee

package api

import (
	"context"
	"time"

	"github.com/23Step/23step/server/internal/tenant"
)

func (s *Server) stepPluginCatalogIDs() []string {
	return []string{tenant.PluginLastLook}
}

func (s *Server) isCompiledStepPlugin(pluginID string) bool {
	return pluginID == tenant.PluginLastLook
}

func (s *Server) lookupCommercialStepPluginDoc(
	_ context.Context,
	_ tenant.Principal,
	_ bool,
	_ string,
	_ []string,
	_ string,
	_ bool,
	_ time.Time,
) (stepPluginLookupResult, stepPluginLookupResult) {
	return stepPluginLookupResult{}, stepPluginLookupResult{}
}

func (s *Server) upsertQueuedCommercialPluginDoc(
	_ context.Context,
	_, _, _ string,
	_ tenant.SessionGroup,
	_ int,
	_, _, _ string,
) {
}

func (s *Server) markQueuedCommercialPluginFailed(
	_ context.Context,
	_, _, _ string,
	_ tenant.SessionGroup,
	_, _, _, _ string,
) {
}
