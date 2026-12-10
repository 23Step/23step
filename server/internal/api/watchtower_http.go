package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	otelmap "github.com/23Step/23step/cli/pkg/otel"
	"github.com/23Step/23step/cli/pkg/viewer"
	"github.com/23Step/23step/cli/pkg/watchtower"
	"github.com/23Step/23step/server/internal/tenant"
)

func (s *Server) registerWatchtowerRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /app/watchtower", s.watchtowerPage)
	mux.HandleFunc("GET /api/watchtower/config", s.watchtowerGetConfig)
	mux.HandleFunc("PUT /api/watchtower/policy", s.watchtowerSavePolicy)
	mux.HandleFunc("POST /api/watchtower/policy/preset", s.watchtowerApplyPolicyPreset)
	mux.HandleFunc("PUT /api/watchtower/network/{name}", s.watchtowerSaveNetworkFile)
	mux.HandleFunc("DELETE /api/watchtower/network/{name}", s.watchtowerDeleteNetworkFile)
	mux.HandleFunc("POST /api/watchtower/network/preset", s.watchtowerApplyNetworkPreset)
	mux.HandleFunc("POST /api/watchtower/rule-action", s.watchtowerRuleAction)
	mux.HandleFunc("POST /api/watchtower/test", s.watchtowerTestEval)
	mux.HandleFunc("POST /api/watchtower/eval", s.watchtowerEval)
	mux.HandleFunc("GET /api/watchtower/inventory", s.watchtowerListInventory)
	mux.HandleFunc("POST /api/watchtower/inventory", s.watchtowerUpsertInventory)
	mux.HandleFunc("POST /api/watchtower/inventory/action", s.watchtowerInventoryAction)
	mux.HandleFunc("GET /api/watchtower/alerts", s.watchtowerListAlerts)
	mux.HandleFunc("POST /api/watchtower/alerts", s.watchtowerCreateAlert)
	mux.HandleFunc("GET /api/watchtower/alerts/{id}", s.watchtowerGetAlert)
	mux.HandleFunc("POST /api/watchtower/alerts/{id}/resolve", s.watchtowerResolveAlert)
	mux.HandleFunc("GET /api/watchtower/votes", s.watchtowerListVotes)
	mux.HandleFunc("GET /api/watchtower/flags", s.watchtowerListFlags)
	mux.HandleFunc("POST /api/watchtower/flags", s.watchtowerCreateFlag)
	mux.HandleFunc("GET /api/watchtower/flags/{id}", s.watchtowerGetFlag)
	mux.HandleFunc("POST /api/watchtower/flags/{id}/test", s.watchtowerTestFlagRule)
	mux.HandleFunc("POST /api/watchtower/flags/{id}/block", s.watchtowerBlockFlag)
	mux.HandleFunc("POST /api/watchtower/flags/{id}/resolve", s.watchtowerResolveFlag)
}

func (s *Server) watchtowerPage(w http.ResponseWriter, r *http.Request) {
	if s.checkDisabledSession(w, r) {
		return
	}
	p, ok := s.optionalPrincipal(r)
	if !ok {
		if s.beginBrowserLogin(w, r, accountReturnPath(r, "/app/watchtower")) {
			return
		}
		if wantsJSON(r) {
			writeErr(w, http.StatusUnauthorized, "sign in required")
			return
		}
		s.writeGate(w, r, http.StatusUnauthorized, "Sign in to open Watchtower")
		return
	}
	if !p.Session {
		if wantsJSON(r) {
			writeErr(w, http.StatusForbidden, "a signed-in session is required to open Watchtower")
			return
		}
		s.writeGate(w, r, http.StatusForbidden, s.humanSignInRequired("open Watchtower"))
		return
	}
	ctx := r.Context()
	org, err := s.accounts.Org(ctx, p.OrgID)
	if err != nil {
		s.fail(w, err)
		return
	}
	canManage := s.accounts.CanManageOrg(ctx, p.OrgID, p.Email)
	role, _ := s.accounts.MemberRole(ctx, p.OrgID, p.Email)
	csrfTok := s.csrfToken(p.Email)

	bootstrapJSON, _ := json.Marshal(map[string]any{
		"org_id":     org.ID,
		"org_name":   org.Name,
		"user_email": p.Email,
		"user_role":  role,
		"can_manage": canManage,
		"csrf":       csrfTok,
		"local_mode": false,
		"event_types": watchtower.AllEventTypes,
		"presets":    watchtower.ListPresetInfos(),
	})

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", appPageCSP())
	if err := watchtowerPageTmpl.Execute(w, map[string]any{
		"Header":        s.pageHeader(r, "watchtower"),
		"WatchtowerCSS": assetURL("watchtower.css"),
		"WatchtowerJS":  assetURL("watchtower.js"),
		"Body":          template.HTML(viewer.WatchtowerBodyHTML),
		"Bootstrap":     template.JS(strings.ReplaceAll(string(bootstrapJSON), "</", `<\/`)),
	}); err != nil {
		log.Printf("watchtower page: %v", err)
	}
}

var watchtowerPageTmpl = template.Must(template.New("watchtower").Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>Watchtower · 23step</title>
__APP_HEAD__<link rel="stylesheet" href="{{.WatchtowerCSS}}"></head><body>
{{.Header}}
{{.Body}}
<script id="watchtower-bootstrap" type="application/json">{{.Bootstrap}}</script>
<script src="{{.WatchtowerJS}}" defer></script>
</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))

func (s *Server) requireWatchtowerRead(w http.ResponseWriter, r *http.Request) (tenant.Principal, bool) {
	if !s.requireAny(w, r, tenant.ScopeRead, tenant.ScopeWrite) {
		return tenant.Principal{}, false
	}
	p := s.caller(r)
	if p.OrgID == "" {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return tenant.Principal{}, false
	}
	return p, true
}

func (s *Server) requireWatchtowerWrite(w http.ResponseWriter, r *http.Request) (tenant.Principal, bool) {
	if !s.requireAny(w, r, tenant.ScopeWrite) {
		return tenant.Principal{}, false
	}
	p := s.caller(r)
	if p.OrgID == "" {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return tenant.Principal{}, false
	}
	if p.Session {
		tok := strings.TrimSpace(r.Header.Get("X-CSRF-Token"))
		if !s.csrfOK(p.Email, tok) {
			writeErr(w, http.StatusForbidden, "invalid csrf")
			return tenant.Principal{}, false
		}
	}
	return p, true
}

func (s *Server) requireWatchtowerAdmin(w http.ResponseWriter, r *http.Request) (tenant.Principal, bool) {
	p, ok := s.optionalPrincipal(r)
	if !ok || p.OrgID == "" {
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return tenant.Principal{}, false
	}
	if p.Session {
		tok := strings.TrimSpace(r.Header.Get("X-CSRF-Token"))
		if !s.csrfOK(p.Email, tok) {
			writeErr(w, http.StatusForbidden, "invalid csrf")
			return tenant.Principal{}, false
		}
	} else {
		if !p.Has(tenant.ScopeWrite) {
			writeErr(w, http.StatusForbidden, "runs:write scope required")
			return tenant.Principal{}, false
		}
	}
	if p.Email == "" || !s.accounts.CanManageOrg(r.Context(), p.OrgID, p.Email) {
		writeErr(w, http.StatusForbidden, "organization admin role required to modify Watchtower configuration")
		return tenant.Principal{}, false
	}
	return p, true
}

func readLimitedJSON(r *http.Request, maxBytes int64, dst any) error {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBytes+1))
	if err != nil {
		return err
	}
	if int64(len(body)) > maxBytes {
		return fmt.Errorf("request body too large")
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return fmt.Errorf("empty JSON body")
	}
	return json.Unmarshal(body, dst)
}

type watchtowerConfigResponse struct {
	watchtower.ConfigBundle
	ParsedPolicy *watchtower.PolicyFile `json:"parsed_policy,omitempty"`
}

func withParsedPolicy(b watchtower.ConfigBundle) watchtowerConfigResponse {
	resp := watchtowerConfigResponse{ConfigBundle: b}
	if p, err := watchtower.ParsePolicy(b.PolicyYAML); err == nil {
		resp.ParsedPolicy = &p
	}
	return resp
}

func (s *Server) watchtowerGetConfig(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireWatchtowerRead(w, r)
	if !ok {
		return
	}
	b, err := s.accounts.WatchtowerConfigBundle(r.Context(), p.OrgID)
	if err != nil {
		s.fail(w, err)
		return
	}
	b.CanManage = p.Email != "" && s.accounts.CanManageOrg(r.Context(), p.OrgID, p.Email)
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("ETag", b.ETag)
	if inm := strings.TrimSpace(r.Header.Get("If-None-Match")); inm != "" && inm == b.ETag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	writeJSON(w, http.StatusOK, withParsedPolicy(b))
}

func (s *Server) watchtowerSavePolicy(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireWatchtowerAdmin(w, r)
	if !ok {
		return
	}
	var req struct {
		Preset     string `json:"preset"`
		PolicyYAML string `json:"policy_yaml"`
	}
	if err := readLimitedJSON(r, watchtower.MaxConfigBytes+8192, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	// If the caller sent JSON from the quick-add UI rule builder, normalize cleanly to YAML.
	trimmed := strings.TrimSpace(req.PolicyYAML)
	if strings.HasPrefix(trimmed, "{") {
		if parsed, err := watchtower.ParsePolicy(trimmed); err == nil {
			if y, yerr := watchtower.MarshalPolicyYAML(parsed); yerr == nil {
				req.PolicyYAML = y
			}
		}
	}
	b, err := s.accounts.SaveWatchtowerPolicy(r.Context(), p, req.Preset, req.PolicyYAML)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	b.CanManage = true
	w.Header().Set("ETag", b.ETag)
	writeJSON(w, http.StatusOK, withParsedPolicy(b))
}

func (s *Server) watchtowerApplyPolicyPreset(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireWatchtowerAdmin(w, r)
	if !ok {
		return
	}
	var req struct {
		Preset string `json:"preset"`
	}
	if err := readLimitedJSON(r, 8192, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	norm := watchtower.NormalizePreset(req.Preset)
	raw, err := watchtower.PolicyPresetYAML(norm)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	b, err := s.accounts.SaveWatchtowerPolicy(r.Context(), p, norm, raw)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	b.CanManage = true
	w.Header().Set("ETag", b.ETag)
	writeJSON(w, http.StatusOK, withParsedPolicy(b))
}

func (s *Server) watchtowerSaveNetworkFile(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireWatchtowerAdmin(w, r)
	if !ok {
		return
	}
	name := strings.TrimSpace(r.PathValue("name"))
	var req struct {
		Kind    string `json:"kind"`
		Content string `json:"content"`
	}
	if err := readLimitedJSON(r, watchtower.MaxConfigBytes+8192, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	b, err := s.accounts.SaveWatchtowerNetworkFile(r.Context(), p, name, req.Kind, req.Content)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	b.CanManage = true
	w.Header().Set("ETag", b.ETag)
	writeJSON(w, http.StatusOK, withParsedPolicy(b))
}

func (s *Server) watchtowerDeleteNetworkFile(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireWatchtowerAdmin(w, r)
	if !ok {
		return
	}
	name := strings.TrimSpace(r.PathValue("name"))
	b, err := s.accounts.DeleteWatchtowerNetworkFile(r.Context(), p, name)
	if err != nil {
		if errors.Is(err, tenant.ErrWatchtowerNotFound) {
			writeErr(w, http.StatusNotFound, "network config file not found")
			return
		}
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	b.CanManage = true
	writeJSON(w, http.StatusOK, withParsedPolicy(b))
}

func (s *Server) watchtowerApplyNetworkPreset(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireWatchtowerAdmin(w, r)
	if !ok {
		return
	}
	var req struct {
		Preset string `json:"preset"`
	}
	if err := readLimitedJSON(r, 8192, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	b, err := s.accounts.ApplyWatchtowerNetworkPreset(r.Context(), p, req.Preset)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	b.CanManage = true
	w.Header().Set("ETag", b.ETag)
	writeJSON(w, http.StatusOK, withParsedPolicy(b))
}

func (s *Server) watchtowerRuleAction(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireWatchtowerAdmin(w, r)
	if !ok {
		return
	}
	var req struct {
		Source     string `json:"source"`
		ConfigFile string `json:"config_file"`
		RuleID     string `json:"rule_id"`
		Action     string `json:"action"`
	}
	if err := readLimitedJSON(r, 8192, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	bundle, err := s.accounts.WatchtowerConfigBundle(r.Context(), p.OrgID)
	if err != nil {
		s.fail(w, err)
		return
	}
	if req.Source == "" || req.Source == watchtower.SourcePolicy || req.ConfigFile == "policy.yaml" {
		updated, err := watchtower.MutatePolicyRule(bundle.PolicyYAML, req.RuleID, req.Action)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		next, err := s.accounts.SaveWatchtowerPolicy(r.Context(), p, watchtower.PresetCustom, updated)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		next.CanManage = true
		writeJSON(w, http.StatusOK, withParsedPolicy(next))
		return
	}
	for _, f := range bundle.NetworkFiles {
		if f.Name == req.ConfigFile {
			updated, err := watchtower.MutateNetworkRule(f.Kind, f.Content, req.RuleID, req.Action)
			if err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			next, err := s.accounts.SaveWatchtowerNetworkFile(r.Context(), p, f.Name, f.Kind, updated)
			if err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			next.CanManage = true
			writeJSON(w, http.StatusOK, withParsedPolicy(next))
			return
		}
	}
	writeErr(w, http.StatusNotFound, "config file not found")
}

func (s *Server) watchtowerTestEval(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireWatchtowerRead(w, r)
	if !ok {
		return
	}
	if p.Session {
		tok := strings.TrimSpace(r.Header.Get("X-CSRF-Token"))
		if !s.csrfOK(p.Email, tok) {
			writeErr(w, http.StatusForbidden, "invalid csrf")
			return
		}
	}
	var req struct {
		Mode       string `json:"mode"` // policy | domain | mcp | dlp
		EventType  string `json:"event_type"`
		ToolName   string `json:"tool_name"`
		Text       string `json:"text"`
		Target     string `json:"target"`
		Host       string `json:"host"`
		Method     string `json:"method"`
		Path       string `json:"path"`
		Server     string `json:"server"`
		Args       string `json:"args"`
		Response   string `json:"response"`
		Direction  string `json:"direction"`
		PolicyYAML string `json:"policy_yaml"`
		NetName    string `json:"network_file"`
		NetContent string `json:"network_content"`
	}
	if err := readLimitedJSON(r, watchtower.MaxConfigBytes+65536, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	bundle, err := s.accounts.WatchtowerConfigBundle(r.Context(), p.OrgID)
	if err != nil {
		s.fail(w, err)
		return
	}
	if strings.TrimSpace(req.PolicyYAML) != "" {
		bundle.PolicyYAML = req.PolicyYAML
		bundle.PolicyPreset = watchtower.PresetCustom
	}
	if req.NetName != "" && strings.TrimSpace(req.NetContent) != "" {
		replaced := false
		for i := range bundle.NetworkFiles {
			if bundle.NetworkFiles[i].Name == req.NetName {
				bundle.NetworkFiles[i].Content = req.NetContent
				replaced = true
			}
		}
		if !replaced {
			bundle.NetworkFiles = append(bundle.NetworkFiles, watchtower.NetworkFileDoc{
				Name:    req.NetName,
				Kind:    watchtower.InferNetworkFileKind(req.NetName),
				Content: req.NetContent,
			})
		}
		if bundle.NetworkPreset == watchtower.PresetOff {
			bundle.NetworkPreset = watchtower.PresetCustom
		}
	}
	eng := watchtower.NewEngine()
	if err := eng.CompileBundle(bundle); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	var m watchtower.EvalMatch
	switch strings.ToLower(strings.TrimSpace(req.Mode)) {
	case "domain":
		m = eng.EvaluateDomain("dry-run", req.Method, req.Host, req.Path)
	case "mcp":
		m = eng.EvaluateMCPCall(req.Server, req.ToolName, req.Args, req.Response)
	case "dlp":
		dir := req.Direction
		if dir == "" {
			dir = "request"
		}
		m = eng.EvaluateDLP(dir, req.Target, req.Text, false)
	default:
		m = eng.EvaluateEvent(watchtower.EvalInput{
			SessionID: "dry-run",
			EventType: req.EventType,
			ToolName:  req.ToolName,
			Text:      req.Text,
			Target:    req.Target,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"match": m})
}

func (s *Server) watchtowerListInventory(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireWatchtowerRead(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	driftedOnly := q.Get("drifted") == "1" || strings.EqualFold(q.Get("drifted"), "true")
	riskOnly := q.Get("risk") == "1" || strings.EqualFold(q.Get("risk"), "true")
	postureFilter := strings.ToLower(strings.TrimSpace(q.Get("posture")))
	signalFilter := strings.ToLower(strings.TrimSpace(q.Get("signal")))

	items, counts, err := s.accounts.ListWatchtowerInventory(r.Context(), p.OrgID, tenant.WatchtowerInventoryFilter{
		Kind:        q.Get("kind"),
		Harness:     q.Get("harness"),
		Repo:        q.Get("repo"),
		Query:       q.Get("q"),
		DriftedOnly: driftedOnly,
		Limit:       limit,
	})
	if err != nil {
		s.fail(w, err)
		return
	}
	if bundle, berr := s.accounts.WatchtowerConfigBundle(r.Context(), p.OrgID); berr == nil {
		s.accounts.EnrichWatchtowerInventoryPosture(r.Context(), p.OrgID, bundle, items, counts)
	}
	if riskOnly || postureFilter != "" || signalFilter != "" {
		filtered := make([]tenant.WatchtowerInventoryItem, 0, len(items))
		for _, it := range items {
			if riskOnly && (it.Metadata == nil || len(it.Metadata.RiskFlags) == 0) {
				continue
			}
			if postureFilter != "" && (it.Posture == nil || !strings.EqualFold(it.Posture.Status, postureFilter)) {
				continue
			}
			if signalFilter != "" {
				matchedSig := false
				for _, sig := range it.Signals {
					if strings.EqualFold(sig, signalFilter) {
						matchedSig = true
						break
					}
				}
				if !matchedSig {
					continue
				}
			}
			filtered = append(filtered, it)
		}
		items = filtered
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items":  items,
		"counts": counts,
	})
}

func (s *Server) watchtowerInventoryAction(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireWatchtowerAdmin(w, r)
	if !ok {
		return
	}
	var req struct {
		ID         string `json:"id"`
		Kind       string `json:"kind"`
		ServerName string `json:"server_name"`
		Name       string `json:"name"`
		Action     string `json:"action"` // allow | ask | deny | reset | ack_drift
	}
	if err := readLimitedJSON(r, 8192, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	act := strings.ToLower(strings.TrimSpace(req.Action))
	if act == "ack_drift" {
		item, err := s.accounts.AcknowledgeWatchtowerInventoryDrift(r.Context(), p, req.ID)
		if err != nil {
			if errors.Is(err, tenant.ErrWatchtowerNotFound) {
				writeErr(w, http.StatusNotFound, "inventory item not found")
				return
			}
			s.fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "item": item})
		return
	}

	bundle, err := s.accounts.WatchtowerConfigBundle(r.Context(), p.OrgID)
	if err != nil {
		s.fail(w, err)
		return
	}
	mcpYAML := ""
	for _, f := range bundle.NetworkFiles {
		if f.Name == watchtower.NetworkFileMCP {
			mcpYAML = f.Content
			break
		}
	}
	updatedYAML, err := watchtower.MutateMCPInventoryPolicy(mcpYAML, req.Kind, req.ServerName, req.Name, act)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	next, err := s.accounts.SaveWatchtowerNetworkFile(r.Context(), p, watchtower.NetworkFileMCP, "mcp", updatedYAML)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	next.CanManage = true
	w.Header().Set("ETag", next.ETag)
	writeJSON(w, http.StatusOK, withParsedPolicy(next))
}

func (s *Server) watchtowerUpsertInventory(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireWatchtowerWrite(w, r)
	if !ok {
		return
	}
	var req struct {
		Items []watchtower.InventoryReportItem `json:"items"`
	}
	if err := readLimitedJSON(r, 512*1024, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	upserted, drifted, err := s.accounts.UpsertWatchtowerInventory(r.Context(), p.OrgID, p.Email, req.Items)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"upserted": upserted,
		"drifted":  drifted,
	})
}

func (s *Server) watchtowerListAlerts(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireWatchtowerRead(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	alerts, err := s.accounts.ListWatchtowerAlerts(r.Context(), p.OrgID, tenant.WatchtowerAlertFilter{
		Status: q.Get("status"),
		Source: q.Get("source"),
		RuleID: q.Get("rule_id"),
		Limit:  limit,
	})
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"alerts": alerts})
}

type cachedOrgWatchtowerEngine struct {
	etag   string
	bundle watchtower.ConfigBundle
	engine *watchtower.Engine
}

type watchtowerCreateAlertReq struct {
	RunID          string   `json:"run_id"`
	SessionID      string   `json:"session_id"`
	Source         string   `json:"source"`
	ConfigFile     string   `json:"config_file"`
	RuleID         string   `json:"rule_id"`
	RuleName       string   `json:"rule_name"`
	Action         string   `json:"action"`
	EventType      string   `json:"event_type"`
	ToolName       string   `json:"tool_name"`
	Target         string   `json:"target"`
	Severity       string   `json:"severity"`
	Category       string   `json:"category"`
	Message        string   `json:"message"`
	MatchPreview   string   `json:"match_preview"`
	Pattern        string   `json:"pattern"`
	Harness        string   `json:"harness"`
	Repo           string   `json:"repo"`
	Hostname       string   `json:"hostname"`
	TimeoutSeconds int      `json:"timeout_seconds"`
	TaintTags      []string `json:"taint_tags"`
	SchemaHash     string   `json:"schema_hash"`
	PrevSchemaHash string   `json:"prev_schema_hash"`
}

func (s *Server) watchtowerEngineForOrg(ctx context.Context, orgID string) (*watchtower.Engine, watchtower.ConfigBundle, error) {
	bundle, err := s.accounts.WatchtowerConfigBundle(ctx, orgID)
	if err != nil {
		return nil, bundle, err
	}
	s.wtEnginesMu.Lock()
	defer s.wtEnginesMu.Unlock()
	if s.wtEngines == nil {
		s.wtEngines = make(map[string]*cachedOrgWatchtowerEngine)
	}
	entry := s.wtEngines[orgID]
	if entry != nil && entry.engine != nil && entry.etag == bundle.ETag {
		return entry.engine, entry.bundle, nil
	}
	if entry == nil || entry.engine == nil {
		entry = &cachedOrgWatchtowerEngine{engine: watchtower.NewEngine()}
		s.wtEngines[orgID] = entry
	}
	if err := entry.engine.CompileBundle(bundle); err != nil {
		return entry.engine, bundle, err
	}
	entry.etag = bundle.ETag
	entry.bundle = bundle
	return entry.engine, bundle, nil
}

func (s *Server) createWatchtowerAlertRecord(ctx context.Context, p tenant.Principal, req watchtowerCreateAlertReq) (watchtower.AlertRecord, error) {
	req.RuleID = strings.TrimSpace(req.RuleID)
	req.Action = strings.ToLower(strings.TrimSpace(req.Action))
	if req.Source == "" {
		req.Source = watchtower.SourcePolicy
	}
	if req.ConfigFile == "" {
		req.ConfigFile = "policy.yaml"
	}
	if req.RuleName == "" {
		req.RuleName = req.RuleID
	}

	now := time.Now().UTC()
	var rb [10]byte
	_, _ = rand.Read(rb[:])
	alertID := "wta_" + hex.EncodeToString(rb[:])

	status := watchtower.StatusDenied
	if req.Action == watchtower.ActionAsk {
		status = watchtower.StatusPending
	} else if req.Action == watchtower.ActionAlert {
		status = watchtower.StatusAlertOnly
	}

	// Ensure every Watchtower alert links to a real step & security_gate trace event.
	runID := strings.TrimSpace(req.RunID)
	shareID := ""
	if runID != "" && contract.ValidRunID(runID) {
		shareID = s.accounts.ShareIDForRun(ctx, p.OrgID, runID)
	} else {
		runID = ""
	}
	if runID == "" && req.SessionID != "" {
		runID, shareID = s.accounts.LatestRunForSession(ctx, p.OrgID, req.SessionID)
	}
	if runID == "" {
		owner := p.Email
		if owner == "" {
			if org, err := s.accounts.Org(ctx, p.OrgID); err == nil {
				owner = org.OwnerEmail
			}
		}
		sessID := strings.TrimSpace(req.SessionID)
		if !contract.ValidSessionID(sessID) {
			sessID = "watchtower-" + alertID
		}
		createdRun, err := s.createWatchtowerRun(ctx, p, owner, sessID, req.Harness, req.Hostname, req.Repo, req.RuleName, now)
		if err == nil {
			runID = createdRun.ID
			shareID = createdRun.ShareID
			if shareID == "" {
				shareID = s.accounts.ShareIDForRun(ctx, p.OrgID, runID)
			}
		}
	}

	safePreview := watchtower.SafeMatchPreview(req.MatchPreview, 240)
	traceEventID := ""
	if runID != "" {
		traceEventID = "sg_" + hex.EncodeToString(rb[:])
		gateArgs := watchtower.SecurityGateEventArgs{
			AlertID:        alertID,
			Source:         req.Source,
			ConfigFile:     req.ConfigFile,
			RuleID:         req.RuleID,
			RuleName:       req.RuleName,
			Action:         req.Action,
			Status:         status,
			EventType:      req.EventType,
			ToolName:       req.ToolName,
			Target:         req.Target,
			Severity:       req.Severity,
			Category:       req.Category,
			Message:        req.Message,
			MatchPreview:   safePreview,
			Pattern:        req.Pattern,
			TaintTags:      req.TaintTags,
			SchemaHash:     req.SchemaHash,
			PrevSchemaHash: req.PrevSchemaHash,
			Timestamp:      now.Format(time.RFC3339),
		}
		argsJSON, _ := json.Marshal(gateArgs)
		summary := fmt.Sprintf("[%s] %s", strings.ToUpper(req.Action), req.RuleName)
		if req.Message != "" {
			summary += " — " + req.Message
		}
		ev := tenant.TraceEvent{
			ID:       traceEventID,
			OrgID:    p.OrgID,
			RunID:    runID,
			Kind:     "security_gate",
			Ts:       now.Format(time.RFC3339Nano),
			TsUnix:   now.UnixNano(),
			ToolName: req.RuleID,
			Harness:  req.Harness,
			Hostname: req.Hostname,
			Status:   status,
			Text:     summary,
			Args:     string(argsJSON),
			SpanID:   alertID,
		}
		if err := s.accounts.InsertTraceEvents(ctx, p, []tenant.TraceEvent{ev}); err != nil {
			log.Printf("watchtower insert security_gate event: %v", err)
			traceEventID = ""
		}
	}

	var expUnix int64
	if req.Action == watchtower.ActionAsk {
		sec := req.TimeoutSeconds
		if sec <= 0 {
			sec = watchtower.DefaultAskTimeoutSeconds
		}
		if sec > 600 {
			sec = 600
		}
		expUnix = now.Add(time.Duration(sec) * time.Second).Unix()
	}

	rec, err := s.accounts.CreateWatchtowerAlert(ctx, watchtower.AlertRecord{
		ID:             alertID,
		OrgID:          p.OrgID,
		RunID:          runID,
		ShareID:        shareID,
		TraceEventID:   traceEventID,
		SessionID:      req.SessionID,
		Source:         req.Source,
		ConfigFile:     req.ConfigFile,
		RuleID:         req.RuleID,
		RuleName:       req.RuleName,
		Action:         req.Action,
		Status:         status,
		EventType:      req.EventType,
		ToolName:       req.ToolName,
		Target:         req.Target,
		Severity:       req.Severity,
		Category:       req.Category,
		Message:        req.Message,
		MatchPreview:   safePreview,
		Pattern:        req.Pattern,
		Harness:        req.Harness,
		Repo:           req.Repo,
		Hostname:       req.Hostname,
		UserEmail:      p.Email,
		TaintTags:      req.TaintTags,
		SchemaHash:     req.SchemaHash,
		PrevSchemaHash: req.PrevSchemaHash,
		ExpiresAtUnix:  expUnix,
	})
	if err != nil {
		return watchtower.AlertRecord{}, err
	}
	if s.live != nil {
		s.live.notify(p.OrgID, "watchtower_alert", runID)
	}
	return rec, nil
}

func (s *Server) watchtowerEval(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireWatchtowerWrite(w, r)
	if !ok {
		return
	}
	var req struct {
		Input       watchtower.EvalInput `json:"input"`
		Wait        *bool                `json:"wait"`
		CreateAlert *bool                `json:"create_alert"`
	}
	if err := readLimitedJSON(r, watchtower.MaxConfigBytes+65536, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	wait := true
	if req.Wait != nil {
		wait = *req.Wait
	}
	createAlert := true
	if req.CreateAlert != nil {
		createAlert = *req.CreateAlert
	}
	eng, bundle, err := s.watchtowerEngineForOrg(r.Context(), p.OrgID)
	if err != nil {
		s.fail(w, err)
		return
	}
	type evalResp struct {
		OK            bool                 `json:"ok"`
		Decision      string               `json:"decision"`
		Status        string               `json:"status,omitempty"`
		Match         watchtower.EvalMatch `json:"match"`
		AlertID       string               `json:"alert_id,omitempty"`
		StepURL       string               `json:"step_url,omitempty"`
		Message       string               `json:"message,omitempty"`
		PolicyPreset  string               `json:"policy_preset,omitempty"`
		NetworkPreset string               `json:"network_preset,omitempty"`
	}
	match := eng.EvaluateEvent(req.Input)
	if !match.Matched || match.Action == watchtower.ActionAllow {
		writeJSON(w, http.StatusOK, evalResp{
			OK:            true,
			Decision:      watchtower.ActionAllow,
			Match:         match,
			PolicyPreset:  bundle.PolicyPreset,
			NetworkPreset: bundle.NetworkPreset,
		})
		return
	}

	alertReq := watchtowerCreateAlertReq{
		RunID:          req.Input.RunID,
		SessionID:      req.Input.SessionID,
		Source:         match.Source,
		ConfigFile:     match.ConfigFile,
		RuleID:         match.RuleID,
		RuleName:       match.RuleName,
		Action:         match.Action,
		EventType:      match.EventType,
		ToolName:       match.ToolName,
		Target:         match.Target,
		Severity:       match.Severity,
		Category:       match.Category,
		Message:        match.Message,
		MatchPreview:   match.MatchPreview,
		Pattern:        match.Pattern,
		Harness:        req.Input.Harness,
		Repo:           req.Input.Repo,
		Hostname:       req.Input.Hostname,
		TimeoutSeconds: match.TimeoutSeconds,
		TaintTags:      match.TaintTags,
		SchemaHash:     match.SchemaHash,
		PrevSchemaHash: match.PrevSchemaHash,
	}

	switch match.Action {
	case watchtower.ActionDeny, watchtower.ActionAlert:
		status := watchtower.StatusDenied
		if match.Action == watchtower.ActionAlert {
			status = watchtower.StatusAlertOnly
		}
		resp := evalResp{
			OK:            true,
			Decision:      match.Action,
			Status:        status,
			Match:         match,
			Message:       match.Message,
			PolicyPreset:  bundle.PolicyPreset,
			NetworkPreset: bundle.NetworkPreset,
		}
		if createAlert {
			if rec, cerr := s.createWatchtowerAlertRecord(r.Context(), p, alertReq); cerr == nil {
				resp.AlertID = rec.ID
				resp.StepURL = rec.StepURL
				if rec.Status != "" {
					resp.Status = rec.Status
				}
			}
		}
		writeJSON(w, http.StatusOK, resp)
		return

	case watchtower.ActionAsk:
		if !createAlert {
			writeJSON(w, http.StatusOK, evalResp{
				OK:            true,
				Decision:      watchtower.ActionAsk,
				Status:        watchtower.StatusPending,
				Match:         match,
				Message:       match.Message,
				PolicyPreset:  bundle.PolicyPreset,
				NetworkPreset: bundle.NetworkPreset,
			})
			return
		}
		rec, cerr := s.createWatchtowerAlertRecord(r.Context(), p, alertReq)
		if cerr != nil {
			s.fail(w, cerr)
			return
		}
		if !wait {
			writeJSON(w, http.StatusOK, evalResp{
				OK:            true,
				Decision:      watchtower.ActionAsk,
				Status:        rec.Status,
				Match:         match,
				AlertID:       rec.ID,
				StepURL:       rec.StepURL,
				Message:       match.Message,
				PolicyPreset:  bundle.PolicyPreset,
				NetworkPreset: bundle.NetworkPreset,
			})
			return
		}
		onTimeout := watchtower.ActionDeny
		if match.OnTimeout == watchtower.ActionAllow {
			onTimeout = watchtower.ActionAllow
		}
		timeoutSec := match.TimeoutSeconds
		if timeoutSec <= 0 {
			timeoutSec = watchtower.DefaultAskTimeoutSeconds
		}
		if timeoutSec > 600 {
			timeoutSec = 600
		}
		waitCtx, cancel := context.WithTimeout(r.Context(), time.Duration(timeoutSec)*time.Second)
		defer cancel()
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		for {
			latest, gerr := s.accounts.GetWatchtowerAlert(waitCtx, p.OrgID, rec.ID)
			if gerr == nil {
				switch latest.Status {
				case watchtower.StatusApproved, watchtower.StatusApprovedDownvoted:
					writeJSON(w, http.StatusOK, evalResp{
						OK:            true,
						Decision:      watchtower.ActionAllow,
						Status:        latest.Status,
						Match:         match,
						AlertID:       latest.ID,
						StepURL:       latest.StepURL,
						Message:       match.Message,
						PolicyPreset:  bundle.PolicyPreset,
						NetworkPreset: bundle.NetworkPreset,
					})
					return
				case watchtower.StatusDenied:
					msg := match.Message
					if msg == "" {
						msg = "Denied in Watchtower live approval."
					}
					writeJSON(w, http.StatusOK, evalResp{
						OK:            true,
						Decision:      watchtower.ActionDeny,
						Status:        watchtower.StatusDenied,
						Match:         match,
						AlertID:       latest.ID,
						StepURL:       latest.StepURL,
						Message:       msg,
						PolicyPreset:  bundle.PolicyPreset,
						NetworkPreset: bundle.NetworkPreset,
					})
					return
				case watchtower.StatusTimedOut:
					msg := match.Message
					if msg == "" {
						msg = fmt.Sprintf("Approval timed out (%s).", onTimeout)
					}
					writeJSON(w, http.StatusOK, evalResp{
						OK:            true,
						Decision:      onTimeout,
						Status:        watchtower.StatusTimedOut,
						Match:         match,
						AlertID:       latest.ID,
						StepURL:       latest.StepURL,
						Message:       msg,
						PolicyPreset:  bundle.PolicyPreset,
						NetworkPreset: bundle.NetworkPreset,
					})
					return
				}
			}
			select {
			case <-waitCtx.Done():
				msg := match.Message
				if msg == "" {
					msg = fmt.Sprintf("Approval timed out after %ds (%s).", timeoutSec, onTimeout)
				}
				writeJSON(w, http.StatusOK, evalResp{
					OK:            true,
					Decision:      onTimeout,
					Status:        watchtower.StatusTimedOut,
					Match:         match,
					AlertID:       rec.ID,
					StepURL:       rec.StepURL,
					Message:       msg,
					PolicyPreset:  bundle.PolicyPreset,
					NetworkPreset: bundle.NetworkPreset,
				})
				return
			case <-ticker.C:
			}
		}
	default:
		writeJSON(w, http.StatusOK, evalResp{
			OK:            true,
			Decision:      watchtower.ActionAllow,
			Match:         match,
			PolicyPreset:  bundle.PolicyPreset,
			NetworkPreset: bundle.NetworkPreset,
		})
	}
}

func (s *Server) watchtowerCreateAlert(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireWatchtowerWrite(w, r)
	if !ok {
		return
	}
	var req watchtowerCreateAlertReq
	if err := readLimitedJSON(r, 128*1024, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	req.RuleID = strings.TrimSpace(req.RuleID)
	req.Action = strings.ToLower(strings.TrimSpace(req.Action))
	if req.RuleID == "" {
		writeErr(w, http.StatusBadRequest, "rule_id is required")
		return
	}
	if req.Action != watchtower.ActionAsk && req.Action != watchtower.ActionDeny && req.Action != watchtower.ActionAlert {
		writeErr(w, http.StatusBadRequest, "action must be ask, deny, or alert")
		return
	}
	rec, err := s.createWatchtowerAlertRecord(r.Context(), p, req)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, rec)
}

func (s *Server) createWatchtowerRun(ctx context.Context, p tenant.Principal, owner, sessionID, harness, hostname, repo, ruleName string, now time.Time) (tenant.RunMeta, error) {
	ev := otelmap.Event{
		Kind:      "security_gate",
		Ts:        now.Format(time.RFC3339Nano),
		TsUnix:    now.UnixNano(),
		ToolName:  ruleName,
		Harness:   harness,
		Hostname:  hostname,
		SessionID: sessionID,
		GitRepo:   repo,
		Text:      "Watchtower: " + ruleName,
	}
	if harness == "" {
		ev.Harness = "watchtower"
	}
	return s.createTraceRun(ctx, p, owner, ev, true)
}

func (s *Server) watchtowerGetAlert(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireWatchtowerRead(w, r)
	if !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	rec, err := s.accounts.GetWatchtowerAlert(r.Context(), p.OrgID, id)
	if err != nil {
		if errors.Is(err, tenant.ErrWatchtowerNotFound) {
			writeErr(w, http.StatusNotFound, "alert not found")
			return
		}
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

func (s *Server) watchtowerResolveAlert(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireWatchtowerRead(w, r)
	if !ok {
		return
	}
	if !p.Session && !p.Has(tenant.ScopeWrite) {
		writeErr(w, http.StatusForbidden, "runs:write scope required")
		return
	}
	if p.Session {
		tok := strings.TrimSpace(r.Header.Get("X-CSRF-Token"))
		if tok != "" {
			if !s.csrfOK(p.Email, tok) {
				writeErr(w, http.StatusForbidden, "invalid csrf")
				return
			}
		} else if !sameSiteLogout(r) {
			writeErr(w, http.StatusForbidden, "cross-site request rejected")
			return
		}
	}
	id := strings.TrimSpace(r.PathValue("id"))
	var req struct {
		Decision string `json:"decision"`
	}
	if err := readLimitedJSON(r, 8192, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	// Only the alert owner, org admin, or same-org desktop/API user key (when user_email unset) may resolve.
	// Any authenticated org member may cast an "upvote" on a DENY alert to request admin relaxation to ASK.
	existing, err := s.accounts.GetWatchtowerAlert(r.Context(), p.OrgID, id)
	if err != nil {
		if errors.Is(err, tenant.ErrWatchtowerNotFound) {
			writeErr(w, http.StatusNotFound, "alert not found")
			return
		}
		s.fail(w, err)
		return
	}
	isAdmin := p.Email != "" && s.accounts.CanManageOrg(r.Context(), p.OrgID, p.Email)
	isOwner := existing.UserEmail == "" || p.Email == "" || strings.EqualFold(existing.UserEmail, p.Email)
	isDenyUpvote := strings.EqualFold(strings.TrimSpace(req.Decision), "upvote") && existing.Action == watchtower.ActionDeny
	if !isAdmin && !isOwner && !isDenyUpvote {
		writeErr(w, http.StatusForbidden, "only the session owner or an org admin can resolve this alert")
		return
	}

	rec, err := s.accounts.ResolveWatchtowerAlert(r.Context(), p, id, req.Decision)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if s.live != nil {
		s.live.notify(p.OrgID, "watchtower_resolved", rec.RunID)
	}
	writeJSON(w, http.StatusOK, rec)
}

func (s *Server) watchtowerListVotes(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireWatchtowerRead(w, r)
	if !ok {
		return
	}
	votes, err := s.accounts.ListWatchtowerRuleVotes(r.Context(), p.OrgID)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"votes": votes})
}

func (s *Server) collectLiveWatchtowerAlerts(ctx context.Context, orgID string, now time.Time) []watchtower.AlertRecord {
	if s == nil || s.accounts == nil || orgID == "" {
		return nil
	}
	alerts, err := s.accounts.ListLiveWatchtowerAlerts(ctx, orgID, now.Add(-15*time.Minute).Unix())
	if err != nil || len(alerts) == 0 {
		return nil
	}
	return alerts
}

// recordPassiveInventoryFromTraceEvents extracts MCP servers, MCP tools, built-in
// tools, skills, and rule files from ingested trace events without failing ingestion.
func (s *Server) recordPassiveInventoryFromTraceEvents(ctx context.Context, orgID, userEmail string, run tenant.RunMeta, evs []tenant.TraceEvent) {
	if s == nil || s.accounts == nil || orgID == "" || len(evs) == 0 {
		return
	}
	var items []watchtower.InventoryReportItem
	for _, ev := range evs {
		extracted := watchtower.ExtractInventoryFromEvent(
			ev.Kind, ev.ToolName, ev.Text, ev.Args,
			ev.Harness, run.GitRepo, ev.Hostname, run.ID, run.ShareID, ev.TsUnix,
		)
		if len(extracted) > 0 {
			items = append(items, extracted...)
		}
	}
	if len(items) == 0 {
		return
	}
	_, _, _ = s.accounts.UpsertWatchtowerInventory(ctx, orgID, userEmail, items)
}

func (s *Server) compiledWatchtowerEngine(ctx context.Context, orgID string) *watchtower.Engine {
	bundle, err := s.accounts.WatchtowerConfigBundle(ctx, orgID)
	if err != nil {
		return nil
	}
	eng := watchtower.NewEngine()
	if err := eng.CompileBundle(bundle); err != nil {
		return nil
	}
	return eng
}

func (s *Server) watchtowerListFlags(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireWatchtowerRead(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	flags, counts, err := s.accounts.ListWatchtowerStepFlags(r.Context(), p.OrgID, tenant.WatchtowerFlagFilter{
		Status:    q.Get("status"),
		EventType: q.Get("event_type"),
		RunID:     q.Get("run_id"),
		Query:     q.Get("q"),
		Limit:     limit,
	})
	if err != nil {
		s.fail(w, err)
		return
	}
	if eng := s.compiledWatchtowerEngine(r.Context(), p.OrgID); eng != nil {
		for i := range flags {
			flags[i].CurrentMatch = watchtower.EvaluateFlagCoverage(eng, flags[i])
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"flags":  flags,
		"counts": counts,
	})
}

func (s *Server) watchtowerGetFlag(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireWatchtowerRead(w, r)
	if !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	rec, err := s.accounts.GetWatchtowerStepFlag(r.Context(), p.OrgID, id)
	if err != nil {
		if errors.Is(err, tenant.ErrWatchtowerNotFound) {
			writeErr(w, http.StatusNotFound, "flagged step not found")
			return
		}
		s.fail(w, err)
		return
	}
	if eng := s.compiledWatchtowerEngine(r.Context(), p.OrgID); eng != nil {
		rec.CurrentMatch = watchtower.EvaluateFlagCoverage(eng, rec)
	}
	writeJSON(w, http.StatusOK, rec)
}

func (s *Server) watchtowerCreateFlag(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireWatchtowerRead(w, r)
	if !ok {
		return
	}
	if !p.Session && !p.Has(tenant.ScopeWrite) {
		writeErr(w, http.StatusForbidden, "runs:write scope required")
		return
	}
	if p.Session {
		tok := strings.TrimSpace(r.Header.Get("X-CSRF-Token"))
		if tok != "" {
			if !s.csrfOK(p.Email, tok) {
				writeErr(w, http.StatusForbidden, "invalid csrf")
				return
			}
		} else if !sameSiteLogout(r) {
			writeErr(w, http.StatusForbidden, "cross-site request rejected")
			return
		}
	}
	var req struct {
		StepURL         string `json:"step_url"`
		ShareID         string `json:"share_id"`
		RunID           string `json:"run_id"`
		StepIndex       int    `json:"step_index"`
		StepKind        string `json:"step_kind"`
		EventID         string `json:"event_id"`
		FrameSeq        int    `json:"frame_seq"`
		Branch          string `json:"branch"`
		Reason          string `json:"reason"`
		Severity        string `json:"severity"`
		SuggestedAction string `json:"suggested_action"`
	}
	if err := readLimitedJSON(r, 32*1024, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	shareID := strings.TrimSpace(req.ShareID)
	runID := strings.TrimSpace(req.RunID)
	stepIdx := req.StepIndex
	eventID := strings.TrimSpace(req.EventID)
	if rawURL := strings.TrimSpace(req.StepURL); rawURL != "" {
		parsedID, parsedIdx, parsedEv, ok := watchtower.ParseStepURLRef(rawURL)
		if !ok {
			writeErr(w, http.StatusBadRequest, "invalid step_url (expected /s/<share_id>?step=N or share/run ID)")
			return
		}
		if shareID == "" && runID == "" {
			if contract.ValidShareID(parsedID) {
				shareID = parsedID
			} else if contract.ValidRunID(parsedID) {
				runID = parsedID
			} else {
				shareID = parsedID
			}
		}
		if stepIdx <= 0 && parsedIdx > 0 {
			stepIdx = parsedIdx
		}
		if eventID == "" && parsedEv != "" {
			eventID = parsedEv
		}
	}

	ctx := r.Context()
	var share contract.Share
	var err error
	if shareID != "" && contract.ValidShareID(shareID) {
		share, err = s.shareByID(ctx, shareID)
		if err != nil {
			if errors.Is(err, errNotFound) {
				writeErr(w, http.StatusNotFound, "step not found")
				return
			}
			s.fail(w, err)
			return
		}
	} else if runID != "" && contract.ValidRunID(runID) {
		if !s.accounts.RunBelongsToOrg(ctx, p.OrgID, runID) {
			writeErr(w, http.StatusNotFound, "step not found in your organization")
			return
		}
		if sid := s.accounts.ShareIDForRun(ctx, p.OrgID, runID); sid != "" {
			share, err = s.shareByID(ctx, sid)
		} else {
			share, err = s.ensureShare(ctx, runID, p.Email, contract.VisOrg)
		}
		if err != nil {
			if errors.Is(err, errNotFound) {
				writeErr(w, http.StatusNotFound, "step not found")
				return
			}
			s.fail(w, err)
			return
		}
	} else {
		writeErr(w, http.StatusBadRequest, "share_id, run_id, or step_url is required")
		return
	}

	if !s.accounts.RunBelongsToOrg(ctx, p.OrgID, share.RunID) {
		writeErr(w, http.StatusNotFound, "step not found in your organization")
		return
	}
	share = s.effectiveShare(ctx, share)
	_, canView, _, _ := s.accessEffectiveForStep(ctx, r, share, true)
	isAdmin := p.Email != "" && s.accounts.CanManageOrg(ctx, p.OrgID, p.Email)
	if !canView && !isAdmin {
		writeErr(w, http.StatusForbidden, "you do not have permission to view or flag this step")
		return
	}

	doc, err := s.stepDocumentResolvedWithOptions(r, share, p.Email, false, isAdmin, false)
	if err != nil {
		if errors.Is(err, errNotFound) {
			writeErr(w, http.StatusNotFound, "step not found")
			return
		}
		s.fail(w, err)
		return
	}

	rec, err := watchtower.ExtractStepFlagFromDocument(doc, watchtower.StepFlagSelector{
		StepIndex: stepIdx,
		StepKind:  strings.ToLower(strings.TrimSpace(req.StepKind)),
		EventID:   eventID,
		FrameSeq:  req.FrameSeq,
		Branch:    strings.TrimSpace(req.Branch),
	})
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	rec.Reason = strings.TrimSpace(req.Reason)
	rec.Severity = watchtower.NormalizeFlagSeverity(req.Severity)
	rec.SuggestedAction = watchtower.NormalizeSuggestedAction(req.SuggestedAction)
	rec.FlaggedBy = p.Email
	if rec.FlaggedBy == "" {
		rec.FlaggedBy = "api-key"
	}

	created, err := s.accounts.CreateWatchtowerStepFlag(ctx, p, rec)
	if err != nil {
		s.fail(w, err)
		return
	}
	if eng := s.compiledWatchtowerEngine(ctx, p.OrgID); eng != nil {
		created.CurrentMatch = watchtower.EvaluateFlagCoverage(eng, created)
	}
	writeJSON(w, http.StatusCreated, created)
}

func (s *Server) watchtowerTestFlagRule(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireWatchtowerRead(w, r)
	if !ok {
		return
	}
	if p.Session {
		tok := strings.TrimSpace(r.Header.Get("X-CSRF-Token"))
		if !s.csrfOK(p.Email, tok) {
			writeErr(w, http.StatusForbidden, "invalid csrf")
			return
		}
	}
	id := strings.TrimSpace(r.PathValue("id"))
	flag, err := s.accounts.GetWatchtowerStepFlag(r.Context(), p.OrgID, id)
	if err != nil {
		if errors.Is(err, tenant.ErrWatchtowerNotFound) {
			writeErr(w, http.StatusNotFound, "flagged step not found")
			return
		}
		s.fail(w, err)
		return
	}
	var req watchtower.BlockFlagRuleRequest
	if err := readLimitedJSON(r, 32*1024, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	bundle, err := s.accounts.WatchtowerConfigBundle(r.Context(), p.OrgID)
	if err != nil {
		s.fail(w, err)
		return
	}
	// Validate against the org's actual bundle (checks duplicate rule IDs & RE2 syntax).
	if _, _, _, _, _, _, err := watchtower.AppendRuleToBundle(bundle, req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	// Test specifically whether THIS draft rule matches the flagged step.
	isolated := watchtower.DefaultOffBundle(p.OrgID)
	src, cfgFile, _, _, _, updatedYAML, err := watchtower.AppendRuleToBundle(isolated, req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if src == watchtower.SourcePolicy {
		isolated.PolicyPreset = watchtower.PresetCustom
		isolated.PolicyYAML = updatedYAML
	} else {
		isolated.NetworkPreset = watchtower.PresetCustom
		replaced := false
		for i := range isolated.NetworkFiles {
			if isolated.NetworkFiles[i].Name == cfgFile {
				isolated.NetworkFiles[i].Content = updatedYAML
				replaced = true
			}
		}
		if !replaced {
			isolated.NetworkFiles = append(isolated.NetworkFiles, watchtower.NetworkFileDoc{
				Name:    cfgFile,
				Kind:    watchtower.InferNetworkFileKind(cfgFile),
				Content: updatedYAML,
			})
		}
	}
	eng := watchtower.NewEngine()
	if err := eng.CompileBundle(isolated); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	match := watchtower.EvaluateFlagCoverage(eng, flag)
	writeJSON(w, http.StatusOK, map[string]any{
		"valid":   true,
		"matched": match != nil && match.Matched,
		"match":   match,
	})
}

func (s *Server) watchtowerBlockFlag(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireWatchtowerAdmin(w, r)
	if !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	ctx := r.Context()
	if _, err := s.accounts.GetWatchtowerStepFlag(ctx, p.OrgID, id); err != nil {
		if errors.Is(err, tenant.ErrWatchtowerNotFound) {
			writeErr(w, http.StatusNotFound, "flagged step not found")
			return
		}
		s.fail(w, err)
		return
	}
	var req watchtower.BlockFlagRuleRequest
	if err := readLimitedJSON(r, 32*1024, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	bundle, err := s.accounts.WatchtowerConfigBundle(ctx, p.OrgID)
	if err != nil {
		s.fail(w, err)
		return
	}
	src, cfgFile, kind, ruleID, action, updatedYAML, err := watchtower.AppendRuleToBundle(bundle, req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	var nextBundle watchtower.ConfigBundle
	if src == watchtower.SourcePolicy {
		nextBundle, err = s.accounts.SaveWatchtowerPolicy(ctx, p, watchtower.PresetCustom, updatedYAML)
	} else {
		nextBundle, err = s.accounts.SaveWatchtowerNetworkFile(ctx, p, cfgFile, kind, updatedYAML)
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	nextBundle.CanManage = true

	note := strings.TrimSpace(req.ResolutionNote)
	if note == "" {
		note = fmt.Sprintf("Added %s rule %s to %s", strings.ToUpper(action), ruleID, cfgFile)
	}
	updatedFlag, err := s.accounts.UpdateWatchtowerStepFlagResolution(ctx, p, id, watchtower.FlagStatusBlocked, note, src, cfgFile, ruleID, action)
	if err != nil {
		s.fail(w, err)
		return
	}
	eng := watchtower.NewEngine()
	if eng.CompileBundle(nextBundle) == nil {
		updatedFlag.CurrentMatch = watchtower.EvaluateFlagCoverage(eng, updatedFlag)
	}
	w.Header().Set("ETag", nextBundle.ETag)
	writeJSON(w, http.StatusOK, map[string]any{
		"flag":   updatedFlag,
		"config": withParsedPolicy(nextBundle),
	})
}

func (s *Server) watchtowerResolveFlag(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireWatchtowerAdmin(w, r)
	if !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	var req struct {
		Status         string `json:"status"`
		ResolutionNote string `json:"resolution_note"`
	}
	if err := readLimitedJSON(r, 8192, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	st := strings.ToLower(strings.TrimSpace(req.Status))
	if st != watchtower.FlagStatusDismissed && st != watchtower.FlagStatusOpen {
		writeErr(w, http.StatusBadRequest, "status must be 'dismissed' or 'open'")
		return
	}
	updated, err := s.accounts.UpdateWatchtowerStepFlagResolution(r.Context(), p, id, st, req.ResolutionNote, "", "", "", "")
	if err != nil {
		if errors.Is(err, tenant.ErrWatchtowerNotFound) {
			writeErr(w, http.StatusNotFound, "flagged step not found")
			return
		}
		s.fail(w, err)
		return
	}
	if eng := s.compiledWatchtowerEngine(r.Context(), p.OrgID); eng != nil {
		updated.CurrentMatch = watchtower.EvaluateFlagCoverage(eng, updated)
	}
	writeJSON(w, http.StatusOK, updated)
}
