package mcp

import (
	"context"
	"fmt"
	"strings"

	"github.com/23Step/23step/server/internal/tenant"
)

func (s *Server) listWatchtowerInventory(ctx context.Context, p tenant.Principal, args map[string]any) (toolResult, error) {
	kind := strArg(args, "kind")
	q := strArg(args, "q")
	repo := strArg(args, "repo")
	postureFilter := strings.ToLower(strings.TrimSpace(strArg(args, "posture")))
	driftedOnly := boolArg(args, "drifted") || boolArg(args, "drifted_only")
	riskOnly := boolArg(args, "risk") || boolArg(args, "risk_only")
	limit := intArg(args, "limit", 50)
	if limit < 1 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}

	items, counts, err := s.DB.ListWatchtowerInventory(ctx, p.OrgID, tenant.WatchtowerInventoryFilter{
		Kind:        kind,
		Repo:        repo,
		Query:       q,
		DriftedOnly: driftedOnly,
		Limit:       limit,
	})
	if err != nil {
		return toolResult{}, err
	}
	if bundle, berr := s.DB.WatchtowerConfigBundle(ctx, p.OrgID); berr == nil {
		s.DB.EnrichWatchtowerInventoryPosture(ctx, p.OrgID, bundle, items, counts)
	}
	if riskOnly || postureFilter != "" {
		filtered := make([]tenant.WatchtowerInventoryItem, 0, len(items))
		for _, it := range items {
			if riskOnly && (it.Metadata == nil || len(it.Metadata.RiskFlags) == 0) {
				continue
			}
			if postureFilter != "" && (it.Posture == nil || !strings.EqualFold(it.Posture.Status, postureFilter)) {
				continue
			}
			filtered = append(filtered, it)
		}
		items = filtered
	}
	if err := s.DB.Audit(ctx, p, "list_watchtower_inventory", "", "ok", 0); err != nil {
		return toolResult{}, err
	}

	var tb strings.Builder
	fmt.Fprintf(&tb, "Watchtower inventory: %d items (mcp_servers=%d, mcp_tools=%d, tools=%d, skills=%d, rules=%d, hooks=%d, drifted=%d, risk=%d, unlisted=%d)\n",
		len(items),
		counts["mcp_server"], counts["mcp_tool"], counts["tool"],
		counts["skill"], counts["rule_file"], counts["hook"],
		counts["drifted"], counts["risk"], counts["unlisted"],
	)
	for _, it := range items {
		posture := "off"
		if it.Posture != nil && it.Posture.Status != "" {
			posture = it.Posture.Status
		}
		flags := ""
		if it.Metadata != nil && len(it.Metadata.RiskFlags) > 0 {
			flags = " risk=[" + strings.Join(it.Metadata.RiskFlags, ",") + "]"
		}
		drift := ""
		if it.HashChangeCount > 0 {
			drift = fmt.Sprintf(" DRIFTx%d", it.HashChangeCount)
			if it.Metadata != nil && it.Metadata.DriftSummary != "" {
				drift += "(" + it.Metadata.DriftSummary + ")"
			}
		}
		loc := it.ServerName
		if loc == "" {
			loc = it.SourcePath
		}
		if loc == "" {
			loc = it.Endpoint
		}
		fmt.Fprintf(&tb, "- [%s] %s (%s) posture=%s calls=%d%s%s\n",
			it.Kind, it.Name, loc, posture, it.CallCount, drift, flags)
	}
	body := map[string]any{
		"counts": counts,
		"items":  items,
	}
	return toolResult{
		Content:           []any{map[string]any{"type": "text", "text": s.fence("watchtower_inventory", strings.TrimRight(tb.String(), "\n"))}},
		StructuredContent: body,
	}, nil
}
