package tenant

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
)

// ExternalSessionPrefix namespaces plugin documents synthesized by a viewer
// outside the step's owning organization against a public shared step (/s/<share_id>).
const ExternalSessionPrefix = "ext:"

// ExternalStepPluginIDs lists the AI Marketplace plugins that a viewer can run
// on-demand against a public shared step using their own organization's AI credits,
// ordered with the highest-signal code review plugins first.
var ExternalStepPluginIDs = []string{
	PluginLastLook,
	PluginDebtRadar,
	PluginSchemaWatch,
	PluginAegis,
	PluginPolygraph,
	PluginStride,
	PluginTestForge,
	PluginGuideCraft,
	PluginShipLog,
	PluginLore,
	PluginTechRadar,
	PluginSkilled,
	PluginAttest,
}

// ExternalSessionID returns the canonical plugin document session_id key for an
// external review of public shareID (e.g. "ext:<share_id>").
func ExternalSessionID(shareID string) string {
	shareID = strings.TrimSpace(shareID)
	if !contract.ValidShareID(shareID) {
		return ""
	}
	return ExternalSessionPrefix + shareID
}

// ParseExternalShareID extracts the source step share ID from an external plugin
// session_id ("ext:<share_id>").
func ParseExternalShareID(sessionID string) (string, bool) {
	sid := strings.TrimSpace(sessionID)
	if !strings.HasPrefix(sid, ExternalSessionPrefix) {
		return "", false
	}
	shareID := strings.TrimPrefix(sid, ExternalSessionPrefix)
	if !contract.ValidShareID(shareID) {
		return "", false
	}
	return shareID, true
}

// IsExternalSessionID reports whether sessionID identifies an external public-step
// plugin review document ("ext:<share_id>").
func IsExternalSessionID(sessionID string) bool {
	_, ok := ParseExternalShareID(sessionID)
	return ok
}

// SessionHrefForID returns the canonical replay href for a plugin document's
// SessionID: "/s/<share_id>" for external public-step reviews, and
// "/app/sessions/<session_id>" for same-org sessions.
func SessionHrefForID(sessionID string) string {
	if shareID, ok := ParseExternalShareID(sessionID); ok {
		return "/s/" + url.PathEscape(shareID)
	}
	return "/app/sessions/" + url.PathEscape(strings.TrimSpace(sessionID))
}

// IsExternalStepPlugin reports whether pluginID may be executed on-demand against
// a public shared step by a viewer outside the step's owning organization.
func IsExternalStepPlugin(pluginID string) bool {
	switch strings.ToLower(strings.TrimSpace(pluginID)) {
	case PluginLastLook,
		PluginDebtRadar,
		PluginSchemaWatch,
		PluginAegis,
		PluginPolygraph,
		PluginStride,
		PluginTestForge,
		PluginGuideCraft,
		PluginShipLog,
		PluginLore,
		PluginTechRadar,
		PluginSkilled,
		PluginAttest:
		return true
	default:
		return false
	}
}

// IsExternalPluginReviewAllowed reports whether userEmail in orgID may run pluginID
// on-demand against an external public step using orgID's own AI credits.
//
// Unlike IsPluginEnabledForUser (which requires an active org subscription row for
// automatic background runs), external on-demand reviews are allowed for any first-party
// plugin that orgID has not explicitly paused (at org, team, or squad scope), while
// enforcing Enterprise plan gates for Enterprise-only plugins like Attest.
func (d *DB) IsExternalPluginReviewAllowed(ctx context.Context, orgID, pluginID, userEmail string, now time.Time) (bool, string) {
	if d == nil {
		return false, "Plugin store unavailable"
	}
	orgID = strings.TrimSpace(orgID)
	pluginID = strings.ToLower(strings.TrimSpace(pluginID))
	if orgID == "" {
		return false, "Organization required"
	}
	if !IsExternalStepPlugin(pluginID) {
		return false, "This plugin cannot be run on external shared steps"
	}
	if pluginID == PluginAttest && !d.IsEnterpriseOrg(ctx, orgID) {
		return false, "Attest requires an Enterprise Governance plan"
	}
	sub, err := d.GetPluginSubscription(ctx, orgID, pluginID)
	if err != nil {
		if !errors.Is(err, ErrNotFound) {
			return false, "Plugin store unavailable"
		}
	} else if !sub.Enabled {
		return false, "Disabled for organization by admin"
	}
	return d.checkPluginGroupRulesForUser(ctx, orgID, pluginID, userEmail)
}
