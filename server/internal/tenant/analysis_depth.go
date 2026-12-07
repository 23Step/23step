package tenant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
)

const (
	AnalysisDepthStandard = "standard"
	AnalysisDepthDeep     = "deep"
)

// SupportsDeepAnalysis reports whether pluginID offers an optional Deep analysis mode
// (2x credits) for deeper multi-file code, security, test, or architecture reasoning.
func SupportsDeepAnalysis(pluginID string) bool {
	switch strings.ToLower(strings.TrimSpace(pluginID)) {
	case PluginLastLook, PluginAegis, PluginAttest, PluginTestForge, PluginLore, PluginSkilled:
		return true
	default:
		return false
	}
}

// ValidAnalysisDepth validates and normalizes an analysis depth value ("standard" or "deep").
func ValidAnalysisDepth(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case AnalysisDepthStandard:
		return AnalysisDepthStandard, true
	case AnalysisDepthDeep:
		return AnalysisDepthDeep, true
	default:
		return "", false
	}
}

// NormalizeAnalysisDepth returns AnalysisDepthDeep only when pluginID supports deep analysis
// and raw requests deep mode; otherwise it returns AnalysisDepthStandard.
func NormalizeAnalysisDepth(pluginID, raw string) string {
	if SupportsDeepAnalysis(pluginID) && strings.EqualFold(strings.TrimSpace(raw), AnalysisDepthDeep) {
		return AnalysisDepthDeep
	}
	return AnalysisDepthStandard
}

// ResolveAnalysisDepth applies an explicit per-run override when valid, falling back to
// fallbackDepth, and clamps to AnalysisDepthStandard for plugins without deep mode.
func ResolveAnalysisDepth(pluginID, override, fallbackDepth string) string {
	if d, ok := ValidAnalysisDepth(override); ok {
		return NormalizeAnalysisDepth(pluginID, d)
	}
	return NormalizeAnalysisDepth(pluginID, fallbackDepth)
}

// EffectiveAnalysisDepth returns the configured analysis depth stored in ConfigJSON for s,
// defaulting to AnalysisDepthStandard.
func (s PluginSubscription) EffectiveAnalysisDepth() string {
	if !SupportsDeepAnalysis(s.PluginID) || strings.TrimSpace(s.ConfigJSON) == "" {
		return AnalysisDepthStandard
	}
	var parsed struct {
		AnalysisDepth string `json:"analysis_depth"`
	}
	if err := json.Unmarshal([]byte(s.ConfigJSON), &parsed); err != nil {
		return AnalysisDepthStandard
	}
	return NormalizeAnalysisDepth(s.PluginID, parsed.AnalysisDepth)
}

// SetPluginAnalysisDepth updates the org-wide default analysis depth ("standard" or "deep")
// inside org_plugin_subscriptions.config_json without clobbering other config keys.
// Only organization admins/owners may change plugin analysis depth.
func (d *DB) SetPluginAnalysisDepth(ctx context.Context, p Principal, pluginID, depth string) (PluginSubscription, error) {
	if !d.CanManageOrg(ctx, p.OrgID, p.Email) {
		return PluginSubscription{}, ErrForbidden
	}
	pid := strings.ToLower(strings.TrimSpace(pluginID))
	if !SupportsDeepAnalysis(pid) {
		return PluginSubscription{}, ErrInvalidName
	}
	normDepth, ok := ValidAnalysisDepth(depth)
	if !ok {
		return PluginSubscription{}, errors.New("invalid analysis_depth")
	}
	cur, err := d.GetPluginSubscription(ctx, p.OrgID, pid)
	if err != nil {
		return PluginSubscription{}, err
	}
	cfgMap := map[string]any{}
	if strings.TrimSpace(cur.ConfigJSON) != "" {
		_ = json.Unmarshal([]byte(cur.ConfigJSON), &cfgMap)
		if cfgMap == nil {
			cfgMap = map[string]any{}
		}
	}
	cfgMap["analysis_depth"] = normDepth
	encoded, err := json.Marshal(cfgMap)
	if err != nil {
		return PluginSubscription{}, err
	}
	cur.ConfigJSON = string(encoded)
	cur.ConfigJSONSet = true
	out, err := d.UpsertPluginSubscription(ctx, cur)
	if err != nil {
		return PluginSubscription{}, err
	}
	d.bumpPluginWriteSeq()
	_ = d.Audit(ctx, p, "plugin_analysis_depth_update", pid+":"+normDepth, p.OrgID, 0)
	return out, nil
}
