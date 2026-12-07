package mcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/url"
	"strconv"
	"strings"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/pluginops"
	"github.com/23Step/23step/server/internal/tenant"
)

type resourceTemplateDef struct {
	URITemplate string `json:"uriTemplate"`
	Name        string `json:"name"`
	Description string `json:"description"`
	MIMEType    string `json:"mimeType"`
}

type resourceDef struct {
	URI         string `json:"uri"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	MIMEType    string `json:"mimeType"`
}

var runResourceTemplateDefs = []resourceTemplateDef{
	{
		URITemplate: "23step://runs/{run_id}/summary",
		Name:        "Run Summary Manifest",
		Description: "Compact run manifest with step index, exit codes, and modified files.",
		MIMEType:    "application/json",
	},
	{
		URITemplate: "23step://runs/{run_id}/steps/{step}/screenshot",
		Name:        "Step Screenshot",
		Description: "Downscaled WebP/JPEG screenshot for a 1-based visual step.",
		MIMEType:    "image/webp",
	},
	{
		URITemplate: "23step://runs/{run_id}/steps/{step}/dom",
		Name:        "Step DOM/UI Snapshot",
		Description: "Compact accessibility and DOM text fallback for a 1-based visual step.",
		MIMEType:    "text/plain",
	},
}

var pluginResourceTemplateDefs = []resourceTemplateDef{
	{
		URITemplate: "23step://plugins/{plugin}/{id}/summary",
		Name:        "Plugin Document Summary",
		Description: "Compact plugin summary with verdict, score, task counts, and comments.",
		MIMEType:    "application/json",
	},
	{
		URITemplate: "23step://plugins/{plugin}/{id}/tasks",
		Name:        "Plugin Tasks & Ready-Made Prompts",
		Description: "Identified plugin tasks/problems with ready-made AI prompts and completion status.",
		MIMEType:    "application/json",
	},
}

var (
	premarshaledResourceTemplates       = mustMarshalRaw(map[string]any{"resourceTemplates": runResourceTemplateDefs})
	premarshaledPluginResourceTemplates = mustMarshalRaw(map[string]any{"resourceTemplates": pluginResourceTemplateDefs})
	premarshaledAllResourceTemplates    = mustMarshalRaw(map[string]any{"resourceTemplates": append(append([]resourceTemplateDef{}, runResourceTemplateDefs...), pluginResourceTemplateDefs...)})
	premarshaledEmptyResourceTemplates  = mustMarshalRaw(map[string]any{"resourceTemplates": []resourceTemplateDef{}})
)

func (s *Server) listResourceTemplates(p tenant.Principal, pluginsOnly bool) json.RawMessage {
	hasRun := !pluginsOnly && p.Has(tenant.ScopeRead)
	hasPlug := p.Has(tenant.ScopePluginsRead)
	switch {
	case hasRun && !hasPlug:
		return premarshaledResourceTemplates
	case !hasRun && hasPlug:
		return premarshaledPluginResourceTemplates
	case hasRun && hasPlug:
		return premarshaledAllResourceTemplates
	default:
		return premarshaledEmptyResourceTemplates
	}
}

func (s *Server) listResources(ctx context.Context, p tenant.Principal, pluginsOnly bool) (any, any) {
	org, err := s.DB.Org(ctx, p.OrgID)
	if err != nil {
		return nil, map[string]any{"code": -32603, "message": "unavailable"}
	}
	plan := s.Plans.Get(org.Plan)
	retry, err := s.DB.Allow(ctx, p, 1, 0, plan.KeyRPM, plan.OrgRPM, plan.DailyImageBytes)
	if err != nil {
		if errors.Is(err, tenant.ErrLimited) {
			return nil, map[string]any{"code": -32000, "message": fmt.Sprintf("rate limit exceeded; retry after %ds", maxInt(1, retry))}
		}
		return nil, map[string]any{"code": -32603, "message": "unavailable"}
	}
	items := make([]resourceDef, 0, 24)
	if !pluginsOnly && p.Has(tenant.ScopeRead) {
		runs, err := s.DB.ListSteps(ctx, p, tenant.StepFilter{Limit: 20})
		if err != nil {
			return nil, map[string]any{"code": -32603, "message": "unavailable"}
		}
		for _, r := range runs {
			title := singleLine(firstNonEmptyStr(r.Name, contract.PromptTitle(r.Prompt), r.ID), 64)
			items = append(items, resourceDef{
				URI:         "23step://runs/" + r.ID + "/summary",
				Name:        title,
				Description: "Run " + r.ID + " (" + r.CreatedAt + ")",
				MIMEType:    "application/json",
			})
		}
	}
	if p.Has(tenant.ScopePluginsRead) {
		rm := getMCPRouteMeta(ctx)
		docs, _ := pluginops.ListDocs(ctx, s.DB, p, pluginops.ListFilter{PluginID: rm.pinnedPlugin, Limit: 16})
		for _, d := range docs {
			items = append(items, resourceDef{
				URI:         "23step://plugins/" + d.PluginID + "/" + url.PathEscape(d.TargetID) + "/summary",
				Name:        "[" + d.PluginName + "] " + singleLine(d.Title, 56),
				Description: fmt.Sprintf("%s · %d open tasks · %d comments", firstNonEmptyStr(d.Verdict, d.Status), d.OpenTaskCount, d.CommentCount),
				MIMEType:    "application/json",
			})
		}
	}
	_ = s.DB.Audit(ctx, p, "resources/list", "", "ok", 0)
	return map[string]any{"resources": items}, nil
}

func (s *Server) readResource(ctx context.Context, p tenant.Principal, raw json.RawMessage) (any, any) {
	var in struct {
		URI string `json:"uri"`
	}
	if err := json.Unmarshal(raw, &in); err != nil || strings.TrimSpace(in.URI) == "" {
		return nil, map[string]any{"code": -32602, "message": "invalid uri"}
	}

	if plugID, targetID, plugSub, pok := parsePluginResourceURI(in.URI); pok {
		if !p.Has(tenant.ScopePluginsRead) {
			_ = s.DB.Audit(ctx, p, "resources/read", plugID+":"+targetID, "denied", 0)
			return nil, map[string]any{"code": -32001, "message": "plugins:read scope is required"}
		}
		org, err := s.DB.Org(ctx, p.OrgID)
		if err != nil {
			return nil, map[string]any{"code": -32603, "message": "unavailable"}
		}
		plan := s.Plans.Get(org.Plan)
		retry, err := s.DB.Allow(ctx, p, 1, 0, plan.KeyRPM, plan.OrgRPM, plan.DailyImageBytes)
		if err != nil {
			if errors.Is(err, tenant.ErrLimited) {
				return nil, map[string]any{"code": -32000, "message": fmt.Sprintf("rate limit exceeded; retry after %ds", maxInt(1, retry))}
			}
			return nil, map[string]any{"code": -32603, "message": "unavailable"}
		}
		var res toolResult
		if plugSub == "tasks" {
			res, err = s.inspectPluginDoc(ctx, p, map[string]any{"plugin": plugID, "id": targetID, "section": "tasks"}, "")
		} else {
			res, err = s.getPluginSummary(ctx, p, map[string]any{"plugin": plugID, "id": targetID}, "")
		}
		if err != nil {
			if errors.Is(err, tenant.ErrNotFound) {
				return nil, map[string]any{"code": -32002, "message": "not found"}
			}
			if errors.Is(err, tenant.ErrForbidden) || errors.Is(err, tenant.ErrScope) {
				return nil, map[string]any{"code": -32001, "message": "forbidden"}
			}
			return nil, map[string]any{"code": -32603, "message": "unavailable"}
		}
		bodyBytes, _ := json.Marshal(res.StructuredContent)
		return map[string]any{
			"contents": []any{
				map[string]any{
					"uri":      in.URI,
					"mimeType": "application/json",
					"text":     s.fence("res:plugin:"+plugID+":"+targetID, string(bodyBytes)),
				},
			},
		}, nil
	}

	stepRef, momentIdx, subkind, queryArgs, ok := parseStepResourceURI(in.URI)
	if !ok {
		return nil, map[string]any{"code": -32602, "message": "unsupported resource uri"}
	}
	if !p.Has(tenant.ScopeRead) {
		_ = s.DB.Audit(ctx, p, "resources/read", stepRef, "denied", 0)
		return nil, map[string]any{"code": -32001, "message": "runs:read scope is required"}
	}

	org, err := s.DB.Org(ctx, p.OrgID)
	if err != nil {
		return nil, map[string]any{"code": -32603, "message": "unavailable"}
	}
	plan := s.Plans.Get(org.Plan)
	retry, err := s.DB.Allow(ctx, p, 1, 0, plan.KeyRPM, plan.OrgRPM, plan.DailyImageBytes)
	if err != nil {
		if errors.Is(err, tenant.ErrLimited) {
			_ = s.DB.Audit(ctx, p, "resources/read", stepRef, "limited", 0)
			return nil, map[string]any{"code": -32000, "message": fmt.Sprintf("rate limit exceeded; retry after %ds", maxInt(1, retry))}
		}
		return nil, map[string]any{"code": -32603, "message": "unavailable"}
	}

	run, err := s.resolve(ctx, p, stepRef)
	if err != nil {
		if errors.Is(err, tenant.ErrNotFound) {
			_ = s.DB.Audit(ctx, p, "resources/read", "", "not_found", 0)
			return nil, map[string]any{"code": -32002, "message": "not found"}
		}
		log.Printf("mcp resources/read resolve: %v", err)
		return nil, map[string]any{"code": -32603, "message": "unavailable"}
	}

	switch subkind {
	case "summary":
		res, err := s.getStepSummary(ctx, p, map[string]any{"step_id": run.ID})
		if err != nil || res.IsError {
			return nil, map[string]any{"code": -32603, "message": "unavailable"}
		}
		bodyBytes, _ := json.Marshal(res.StructuredContent)
		return map[string]any{
			"contents": []any{
				map[string]any{
					"uri":      in.URI,
					"mimeType": "application/json",
					"text":     s.fence("res:summary:"+run.ID, string(bodyBytes)),
				},
			},
		}, nil

	case "dom":
		tl, err := s.resolveTimeline(ctx, p, run, strArg(queryArgs, "branch"))
		if err != nil {
			return nil, map[string]any{"code": -32603, "message": "unavailable"}
		}
		if momentIdx < 1 || momentIdx > len(tl.Moments) {
			return nil, map[string]any{"code": -32002, "message": "moment not found"}
		}
		m := tl.Moments[momentIdx-1]
		domText := m.DOMSnapshot
		if domText == "" {
			domText = m.Summary
		}
		_ = s.DB.Audit(ctx, p, "resources/read", run.ID, "ok", len(domText))
		return map[string]any{
			"contents": []any{
				map[string]any{
					"uri":      in.URI,
					"mimeType": "text/plain",
					"text":     s.fence(fmt.Sprintf("res:dom:%s:%d", run.ID, momentIdx), domText),
				},
			},
		}, nil

	case "screenshot":
		tl, err := s.resolveTimeline(ctx, p, run, strArg(queryArgs, "branch"))
		if err != nil {
			return nil, map[string]any{"code": -32603, "message": "unavailable"}
		}
		if momentIdx < 1 || momentIdx > len(tl.Moments) {
			return nil, map[string]any{"code": -32002, "message": "moment not found"}
		}
		target := tl.Moments[momentIdx-1]
		if !target.HasScreenshot || target.Frame == nil {
			return nil, map[string]any{"code": -32602, "message": "moment has no screenshot"}
		}
		encoded, mime, _, _, _, _, _, err := s.renderMomentScreenshot(ctx, p, run, target, queryArgs, plan)
		if err != nil {
			if errors.Is(err, tenant.ErrLimited) {
				return nil, map[string]any{"code": -32000, "message": fmt.Sprintf("rate limit exceeded; retry after %ds", retryFrom(err))}
			}
			if errors.Is(err, tenant.ErrNotFound) {
				return nil, map[string]any{"code": -32002, "message": "not found"}
			}
			return nil, map[string]any{"code": -32603, "message": "unavailable"}
		}
		_ = s.DB.Audit(ctx, p, "resources/read", run.ID, "ok", len(encoded))
		return map[string]any{
			"contents": []any{
				map[string]any{
					"uri":      in.URI,
					"mimeType": mime,
					"blob":     base64.StdEncoding.EncodeToString(encoded),
				},
			},
		}, nil
	}

	return nil, map[string]any{"code": -32602, "message": "unsupported resource uri"}
}

func parseStepResourceURI(rawURI string) (stepID string, moment int, subkind string, queryArgs map[string]any, ok bool) {
	trimmed := strings.TrimSpace(rawURI)
	const schemePrefix = "23step://"
	if len(trimmed) <= len(schemePrefix) || !strings.EqualFold(trimmed[:len(schemePrefix)], schemePrefix) {
		return "", 0, "", nil, false
	}
	// RFC 3986 schemes start with ALPHA, so url.Parse rejects "23step://"; parse with a synthetic https:// scheme.
	u, err := url.Parse("https://" + trimmed[len(schemePrefix):])
	if err != nil || (!strings.EqualFold(u.Host, "runs") && !strings.EqualFold(u.Host, "steps")) {
		return "", 0, "", nil, false
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	queryArgs = map[string]any{}
	for k, vals := range u.Query() {
		if len(vals) > 0 {
			if n, err := strconv.Atoi(vals[0]); err == nil && (k == "max_edge" || k == "quality") {
				queryArgs[k] = n
			} else {
				queryArgs[k] = vals[0]
			}
		}
	}
	// 23step://runs/{run_id}/summary or 23step://steps/{step_id}/summary
	if len(parts) == 2 && parts[0] != "" {
		if parts[1] == "summary" {
			return parts[0], 0, parts[1], queryArgs, true
		}
	}
	// 23step://runs/{run_id}/steps/{step}/screenshot (and legacy 23step://steps/{step_id}/moments/{moment}/...)
	if len(parts) == 4 && parts[0] != "" && (parts[1] == "steps" || parts[1] == "moments") {
		m, err := strconv.Atoi(parts[2])
		if err != nil || m < 1 {
			return "", 0, "", nil, false
		}
		switch parts[3] {
		case "screenshot", "image":
			return parts[0], m, "screenshot", queryArgs, true
		case "dom", "text":
			return parts[0], m, "dom", queryArgs, true
		}
	}
	return "", 0, "", nil, false
}

func mustMarshalRaw(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return json.RawMessage(b)
}
