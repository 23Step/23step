package localserver

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	otelmap "github.com/23Step/23step/cli/pkg/otel"
	"github.com/23Step/23step/cli/pkg/viewer"
	"github.com/23Step/23step/cli/pkg/watchtower"
)

const localWatchtowerDDL = `
CREATE TABLE IF NOT EXISTS watchtower_config (
	id INTEGER PRIMARY KEY CHECK (id = 1),
	policy_preset TEXT NOT NULL DEFAULT 'off',
	policy_yaml TEXT NOT NULL DEFAULT '',
	policy_updated_at TEXT NOT NULL DEFAULT '',
	network_preset TEXT NOT NULL DEFAULT 'off',
	version INTEGER NOT NULL DEFAULT 1,
	updated_at TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS watchtower_network_files (
	name TEXT PRIMARY KEY,
	kind TEXT NOT NULL DEFAULT 'domains',
	content TEXT NOT NULL DEFAULT '',
	version INTEGER NOT NULL DEFAULT 1,
	updated_at TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS watchtower_inventory (
	id TEXT PRIMARY KEY,
	kind TEXT NOT NULL,
	name TEXT NOT NULL,
	server_name TEXT NOT NULL DEFAULT '',
	source_path TEXT NOT NULL DEFAULT '',
	endpoint TEXT NOT NULL DEFAULT '',
	schema_hash TEXT NOT NULL DEFAULT '',
	prev_schema_hash TEXT NOT NULL DEFAULT '',
	hash_change_count INTEGER NOT NULL DEFAULT 0,
	harness TEXT NOT NULL DEFAULT '',
	repo TEXT NOT NULL DEFAULT '',
	hostname TEXT NOT NULL DEFAULT '',
	call_count INTEGER NOT NULL DEFAULT 0,
	first_seen_at TEXT NOT NULL,
	first_seen_unix INTEGER NOT NULL DEFAULT 0,
	last_seen_at TEXT NOT NULL,
	last_seen_unix INTEGER NOT NULL DEFAULT 0,
	last_run_id TEXT NOT NULL DEFAULT '',
	metadata_json TEXT NOT NULL DEFAULT '{}',
	UNIQUE (kind, server_name, name)
);
CREATE TABLE IF NOT EXISTS watchtower_alerts (
	id TEXT PRIMARY KEY,
	run_id TEXT NOT NULL DEFAULT '',
	trace_event_id TEXT NOT NULL DEFAULT '',
	session_id TEXT NOT NULL DEFAULT '',
	source TEXT NOT NULL DEFAULT 'policy',
	config_file TEXT NOT NULL DEFAULT 'policy.yaml',
	rule_id TEXT NOT NULL,
	rule_name TEXT NOT NULL DEFAULT '',
	action TEXT NOT NULL,
	status TEXT NOT NULL DEFAULT 'pending',
	event_type TEXT NOT NULL DEFAULT '',
	tool_name TEXT NOT NULL DEFAULT '',
	target TEXT NOT NULL DEFAULT '',
	severity TEXT NOT NULL DEFAULT 'medium',
	category TEXT NOT NULL DEFAULT '',
	message TEXT NOT NULL DEFAULT '',
	match_preview TEXT NOT NULL DEFAULT '',
	pattern TEXT NOT NULL DEFAULT '',
	harness TEXT NOT NULL DEFAULT '',
	repo TEXT NOT NULL DEFAULT '',
	hostname TEXT NOT NULL DEFAULT '',
	resolved_by TEXT NOT NULL DEFAULT '',
	resolved_at TEXT NOT NULL DEFAULT '',
	acknowledged INTEGER NOT NULL DEFAULT 0,
	taint_tags_json TEXT NOT NULL DEFAULT '[]',
	schema_hash TEXT NOT NULL DEFAULT '',
	prev_schema_hash TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	created_unix INTEGER NOT NULL DEFAULT 0,
	expires_at TEXT NOT NULL DEFAULT '',
	expires_unix INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_wt_alerts_created ON watchtower_alerts(created_unix DESC);
CREATE TABLE IF NOT EXISTS watchtower_rule_votes (
	id TEXT PRIMARY KEY,
	alert_id TEXT NOT NULL,
	source TEXT NOT NULL DEFAULT 'policy',
	config_file TEXT NOT NULL DEFAULT 'policy.yaml',
	rule_id TEXT NOT NULL,
	rule_name TEXT NOT NULL DEFAULT '',
	vote TEXT NOT NULL,
	created_at TEXT NOT NULL,
	created_unix INTEGER NOT NULL DEFAULT 0,
	UNIQUE (alert_id, vote)
);
CREATE TABLE IF NOT EXISTS watchtower_step_flags (
	id TEXT PRIMARY KEY,
	status TEXT NOT NULL DEFAULT 'open',
	severity TEXT NOT NULL DEFAULT 'medium',
	suggested_action TEXT NOT NULL DEFAULT 'deny',
	reason TEXT NOT NULL DEFAULT '',
	flagged_by TEXT NOT NULL DEFAULT 'local',
	created_at TEXT NOT NULL,
	created_unix INTEGER NOT NULL DEFAULT 0,
	run_id TEXT NOT NULL DEFAULT '',
	share_id TEXT NOT NULL DEFAULT '',
	session_id TEXT NOT NULL DEFAULT '',
	session_title TEXT NOT NULL DEFAULT '',
	run_name TEXT NOT NULL DEFAULT '',
	run_prompt TEXT NOT NULL DEFAULT '',
	run_owner TEXT NOT NULL DEFAULT '',
	run_status TEXT NOT NULL DEFAULT '',
	harness TEXT NOT NULL DEFAULT '',
	model TEXT NOT NULL DEFAULT '',
	repo TEXT NOT NULL DEFAULT '',
	git_branch TEXT NOT NULL DEFAULT '',
	hostname TEXT NOT NULL DEFAULT '',
	workspace TEXT NOT NULL DEFAULT '',
	step_index INTEGER NOT NULL DEFAULT 0,
	total_steps INTEGER NOT NULL DEFAULT 0,
	step_kind TEXT NOT NULL DEFAULT 'telemetry',
	event_kind TEXT NOT NULL DEFAULT '',
	event_id TEXT NOT NULL DEFAULT '',
	frame_seq INTEGER NOT NULL DEFAULT 0,
	branch TEXT NOT NULL DEFAULT '',
	step_url TEXT NOT NULL DEFAULT '',
	step_ts TEXT NOT NULL DEFAULT '',
	step_status TEXT NOT NULL DEFAULT '',
	duration_ms INTEGER NOT NULL DEFAULT 0,
	watchtower_event_type TEXT NOT NULL DEFAULT '',
	tool_name TEXT NOT NULL DEFAULT '',
	mcp_server TEXT NOT NULL DEFAULT '',
	target TEXT NOT NULL DEFAULT '',
	command TEXT NOT NULL DEFAULT '',
	cwd TEXT NOT NULL DEFAULT '',
	shell TEXT NOT NULL DEFAULT '',
	has_exit_code INTEGER NOT NULL DEFAULT 0,
	exit_code INTEGER NOT NULL DEFAULT 0,
	url TEXT NOT NULL DEFAULT '',
	app TEXT NOT NULL DEFAULT '',
	window_title TEXT NOT NULL DEFAULT '',
	image_url TEXT NOT NULL DEFAULT '',
	thumb_url TEXT NOT NULL DEFAULT '',
	step_text TEXT NOT NULL DEFAULT '',
	step_args TEXT NOT NULL DEFAULT '',
	step_result TEXT NOT NULL DEFAULT '',
	context_before_json TEXT NOT NULL DEFAULT '[]',
	context_after_json TEXT NOT NULL DEFAULT '[]',
	resolved_by TEXT NOT NULL DEFAULT '',
	resolved_at TEXT NOT NULL DEFAULT '',
	resolution_note TEXT NOT NULL DEFAULT '',
	created_rule_source TEXT NOT NULL DEFAULT '',
	created_config_file TEXT NOT NULL DEFAULT '',
	created_rule_id TEXT NOT NULL DEFAULT '',
	created_rule_action TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_wt_flags_status ON watchtower_step_flags(status, created_unix DESC);
CREATE INDEX IF NOT EXISTS idx_wt_flags_run ON watchtower_step_flags(run_id, created_unix DESC);
`

func localWTID(prefix string) string {
	var b [10]byte
	_, _ = rand.Read(b[:])
	return prefix + "_" + hex.EncodeToString(b[:])
}

func (s *Server) registerLocalWatchtowerRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /app/watchtower", s.handleLocalWatchtowerPage)
	m.HandleFunc("GET /api/watchtower/config", s.handleLocalWTGetConfig)
	m.HandleFunc("PUT /api/watchtower/policy", s.handleLocalWTSavePolicy)
	m.HandleFunc("POST /api/watchtower/policy/preset", s.handleLocalWTApplyPolicyPreset)
	m.HandleFunc("PUT /api/watchtower/network/{name}", s.handleLocalWTSaveNetworkFile)
	m.HandleFunc("DELETE /api/watchtower/network/{name}", s.handleLocalWTDeleteNetworkFile)
	m.HandleFunc("POST /api/watchtower/network/preset", s.handleLocalWTApplyNetworkPreset)
	m.HandleFunc("POST /api/watchtower/rule-action", s.handleLocalWTRuleAction)
	m.HandleFunc("POST /api/watchtower/test", s.handleLocalWTTestEval)
	m.HandleFunc("POST /api/watchtower/eval", s.handleLocalWTEval)
	m.HandleFunc("GET /api/watchtower/inventory", s.handleLocalWTListInventory)
	m.HandleFunc("POST /api/watchtower/inventory", s.handleLocalWTUpsertInventory)
	m.HandleFunc("POST /api/watchtower/inventory/action", s.handleLocalWTInventoryAction)
	m.HandleFunc("GET /api/watchtower/alerts", s.handleLocalWTListAlerts)
	m.HandleFunc("POST /api/watchtower/alerts", s.handleLocalWTCreateAlert)
	m.HandleFunc("GET /api/watchtower/alerts/{id}", s.handleLocalWTGetAlert)
	m.HandleFunc("POST /api/watchtower/alerts/{id}/resolve", s.handleLocalWTResolveAlert)
	m.HandleFunc("GET /api/watchtower/votes", s.handleLocalWTListVotes)
	m.HandleFunc("GET /api/watchtower/flags", s.handleLocalWTListFlags)
	m.HandleFunc("POST /api/watchtower/flags", s.handleLocalWTCreateFlag)
	m.HandleFunc("GET /api/watchtower/flags/{id}", s.handleLocalWTGetFlag)
	m.HandleFunc("POST /api/watchtower/flags/{id}/test", s.handleLocalWTTestFlagRule)
	m.HandleFunc("POST /api/watchtower/flags/{id}/block", s.handleLocalWTBlockFlag)
	m.HandleFunc("POST /api/watchtower/flags/{id}/resolve", s.handleLocalWTResolveFlag)
}

var localWatchtowerPageTmpl = template.Must(template.New("local_watchtower").Parse(
	strings.Replace(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>Watchtower — 23step Local</title>
<link rel="icon" href="/favicon.ico">
__LOCAL_HEAD__
<link rel="stylesheet" href="{{.WatchtowerCSS}}">
</head>
<body>
{{.Header}}
{{.Body}}
<script id="watchtower-bootstrap" type="application/json">{{.Bootstrap}}</script>
<script src="{{.WatchtowerJS}}" defer></script>
</body>
</html>`, "__LOCAL_HEAD__", localHeadLinks, 1)))

const localWatchtowerCSP = "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; font-src 'self'; img-src 'self' data: blob:; connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'; object-src 'none'"

// checkLocalWTMutation guards mutating local Watchtower endpoints against cross-site
// browser CSRF and DNS rebinding while preserving keyless CLI/hook/desktop loopback callers.
func (s *Server) checkLocalWTMutation(w http.ResponseWriter, r *http.Request, requireBrowserCSRF bool) bool {
	if !s.checkAuth(w, r) {
		return false
	}
	if strings.TrimSpace(s.cfg.Token) != "" {
		return true
	}
	if isLoopbackRemoteAddr(r.RemoteAddr) && !isLoopbackHostHeader(r.Host) {
		writeJSONErr(w, http.StatusForbidden, "non-loopback Host header rejected")
		return false
	}
	sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")))
	if sfs != "" && sfs != "same-origin" && sfs != "none" {
		writeJSONErr(w, http.StatusForbidden, "cross-site watchtower request rejected")
		return false
	}
	orig := strings.TrimSpace(r.Header.Get("Origin"))
	if orig != "" {
		u, err := url.Parse(orig)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || !strings.EqualFold(u.Host, strings.TrimSpace(r.Host)) || !isLoopbackHostHeader(u.Host) {
			writeJSONErr(w, http.StatusForbidden, "cross-origin watchtower request rejected")
			return false
		}
	}
	csrfHdr := strings.TrimSpace(r.Header.Get("X-CSRF-Token"))
	isBrowserReq := orig != "" || sfs != ""
	if csrfHdr != "" {
		if subtle.ConstantTimeCompare([]byte(csrfHdr), []byte(s.launchCSRF)) != 1 {
			writeJSONErr(w, http.StatusForbidden, "invalid csrf")
			return false
		}
	} else if requireBrowserCSRF && isBrowserReq {
		writeJSONErr(w, http.StatusForbidden, "missing csrf token")
		return false
	}
	return true
}

func (s *Server) handleLocalWatchtowerPage(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	boot, _ := json.Marshal(map[string]any{
		"org_id":      "local",
		"org_name":    "23step Local",
		"user_email":  "local",
		"user_role":   "owner",
		"can_manage":  true,
		"csrf":        s.LaunchCSRFToken(),
		"local_mode":  true,
		"event_types": watchtower.AllEventTypes,
		"presets":     watchtower.ListPresetInfos(),
	})
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", localWatchtowerCSP)
	_ = localWatchtowerPageTmpl.Execute(w, map[string]any{
		"Header":        s.localPageHeader(r.Context(), "watchtower"),
		"WatchtowerCSS": localAssetURL("watchtower.css"),
		"WatchtowerJS":  localAssetURL("watchtower.js"),
		"Body":          template.HTML(viewer.WatchtowerBodyHTML),
		"Bootstrap":     template.JS(strings.ReplaceAll(string(boot), "</", `<\/`)),
	})
}

type localWTConfigResp struct {
	watchtower.ConfigBundle
	ParsedPolicy *watchtower.PolicyFile `json:"parsed_policy,omitempty"`
}

func wrapLocalWTConfig(b watchtower.ConfigBundle) localWTConfigResp {
	b.CanManage = true
	resp := localWTConfigResp{ConfigBundle: b}
	if p, err := watchtower.ParsePolicy(b.PolicyYAML); err == nil {
		resp.ParsedPolicy = &p
	}
	return resp
}

func (st *Store) WatchtowerConfig(ctx context.Context) (watchtower.ConfigBundle, error) {
	def := watchtower.DefaultOffBundle("local")
	var polPreset, polYAML, polUpd, netPreset string
	var ver int64
	hasRow := true
	if err := st.db.QueryRowContext(ctx, `SELECT policy_preset, policy_yaml, policy_updated_at, network_preset, version FROM watchtower_config WHERE id = 1`).Scan(&polPreset, &polYAML, &polUpd, &netPreset, &ver); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			hasRow = false
		} else {
			return def, err
		}
	}
	rows, err := st.db.QueryContext(ctx, `SELECT name, kind, content, version, updated_at FROM watchtower_network_files ORDER BY name ASC`)
	if err != nil {
		return def, err
	}
	defer rows.Close()
	var saved []watchtower.NetworkFileDoc
	for rows.Next() {
		var f watchtower.NetworkFileDoc
		if rows.Scan(&f.Name, &f.Kind, &f.Content, &f.Version, &f.UpdatedAt) == nil {
			saved = append(saved, f)
		}
	}
	if !hasRow {
		if len(saved) > 0 {
			def.NetworkFiles = mergeLocalNetFiles(def.NetworkFiles, saved)
			def.ETag = watchtower.ComputeBundleETag(def.PolicyPreset, def.PolicyYAML, def.NetworkPreset, def.NetworkFiles)
		}
		return def, nil
	}
	if strings.TrimSpace(polYAML) == "" {
		polYAML = def.PolicyYAML
	}
	baseNet, err := watchtower.NetworkPresetFiles(netPreset)
	if err != nil {
		baseNet = def.NetworkFiles
	}
	b := watchtower.ConfigBundle{
		OrgID:         "local",
		Version:       max(ver, 1),
		PolicyPreset:  polPreset,
		PolicyYAML:    polYAML,
		PolicyUpdated: polUpd,
		NetworkPreset: netPreset,
		NetworkFiles:  mergeLocalNetFiles(baseNet, saved),
		CanManage:     true,
		Presets:       watchtower.ListPresetInfos(),
		SyncedAt:      time.Now().UTC().Format(time.RFC3339),
	}
	b.ETag = watchtower.ComputeBundleETag(b.PolicyPreset, b.PolicyYAML, b.NetworkPreset, b.NetworkFiles)
	return b, nil
}

func mergeLocalNetFiles(defaults, saved []watchtower.NetworkFileDoc) []watchtower.NetworkFileDoc {
	m := make(map[string]watchtower.NetworkFileDoc, len(defaults)+len(saved))
	for _, f := range defaults {
		m[f.Name] = f
	}
	for _, f := range saved {
		m[f.Name] = f
	}
	order := map[string]int{"domains.yaml": 1, "mcp.yaml": 2, "dlp.yaml": 3, "taint.yaml": 4}
	out := make([]watchtower.NetworkFileDoc, 0, len(m))
	for _, f := range m {
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool {
		oi, oki := order[out[i].Name]
		oj, okj := order[out[j].Name]
		if oki && okj {
			return oi < oj
		}
		if oki != okj {
			return oki
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func readLocalJSON(r *http.Request, limit int64, dst any) error {
	raw, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		return err
	}
	if int64(len(raw)) > limit {
		return fmt.Errorf("request body too large")
	}
	return json.Unmarshal(raw, dst)
}

func (s *Server) handleLocalWTGetConfig(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	b, err := s.store.WatchtowerConfig(r.Context())
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("ETag", b.ETag)
	if inm := strings.TrimSpace(r.Header.Get("If-None-Match")); inm != "" && inm == b.ETag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	writeJSON(w, http.StatusOK, wrapLocalWTConfig(b))
}

func (s *Server) handleLocalWTSavePolicy(w http.ResponseWriter, r *http.Request) {
	if !s.checkLocalWTMutation(w, r, true) {
		return
	}
	var req struct {
		Preset     string `json:"preset"`
		PolicyYAML string `json:"policy_yaml"`
	}
	if err := readLocalJSON(r, watchtower.MaxConfigBytes+8192, &req); err != nil {
		writeJSONErr(w, http.StatusBadRequest, err.Error())
		return
	}
	parsed, err := watchtower.ParsePolicy(req.PolicyYAML)
	if err != nil {
		writeJSONErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if strings.HasPrefix(strings.TrimSpace(req.PolicyYAML), "{") {
		if y, yerr := watchtower.MarshalPolicyYAML(parsed); yerr == nil {
			req.PolicyYAML = y
		}
	}
	preset := watchtower.NormalizePreset(req.Preset)
	if preset == "" {
		preset = parsed.Mode
	}
	ts := time.Now().UTC().Format(time.RFC3339)
	_, err = s.store.db.ExecContext(r.Context(), `
		INSERT INTO watchtower_config (id, policy_preset, policy_yaml, policy_updated_at, network_preset, version, updated_at)
		VALUES (1, ?, ?, ?, 'off', 1, ?)
		ON CONFLICT(id) DO UPDATE SET
			policy_preset = excluded.policy_preset,
			policy_yaml = excluded.policy_yaml,
			policy_updated_at = excluded.policy_updated_at,
			version = watchtower_config.version + 1,
			updated_at = excluded.updated_at`, preset, req.PolicyYAML, ts, ts)
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	b, _ := s.store.WatchtowerConfig(r.Context())
	writeJSON(w, http.StatusOK, wrapLocalWTConfig(b))
}

func (s *Server) handleLocalWTApplyPolicyPreset(w http.ResponseWriter, r *http.Request) {
	if !s.checkLocalWTMutation(w, r, true) {
		return
	}
	var req struct{ Preset string `json:"preset"` }
	if err := readLocalJSON(r, 8192, &req); err != nil {
		writeJSONErr(w, http.StatusBadRequest, err.Error())
		return
	}
	norm := watchtower.NormalizePreset(req.Preset)
	raw, err := watchtower.PolicyPresetYAML(norm)
	if err != nil {
		writeJSONErr(w, http.StatusBadRequest, err.Error())
		return
	}
	ts := time.Now().UTC().Format(time.RFC3339)
	_, err = s.store.db.ExecContext(r.Context(), `
		INSERT INTO watchtower_config (id, policy_preset, policy_yaml, policy_updated_at, network_preset, version, updated_at)
		VALUES (1, ?, ?, ?, 'off', 1, ?)
		ON CONFLICT(id) DO UPDATE SET
			policy_preset = excluded.policy_preset,
			policy_yaml = excluded.policy_yaml,
			policy_updated_at = excluded.policy_updated_at,
			version = watchtower_config.version + 1,
			updated_at = excluded.updated_at`, norm, raw, ts, ts)
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	b, _ := s.store.WatchtowerConfig(r.Context())
	writeJSON(w, http.StatusOK, wrapLocalWTConfig(b))
}

func (s *Server) handleLocalWTSaveNetworkFile(w http.ResponseWriter, r *http.Request) {
	if !s.checkLocalWTMutation(w, r, true) {
		return
	}
	name := strings.TrimSpace(r.PathValue("name"))
	var req struct {
		Kind    string `json:"kind"`
		Content string `json:"content"`
	}
	if err := readLocalJSON(r, watchtower.MaxConfigBytes+8192, &req); err != nil {
		writeJSONErr(w, http.StatusBadRequest, err.Error())
		return
	}
	kind, err := watchtower.ValidateNetworkFile(name, req.Kind, req.Content)
	if err != nil {
		writeJSONErr(w, http.StatusBadRequest, err.Error())
		return
	}
	offPol, _ := watchtower.PolicyPresetYAML(watchtower.PresetOff)
	ts := time.Now().UTC().Format(time.RFC3339)
	_, _ = s.store.db.ExecContext(r.Context(), `
		INSERT INTO watchtower_config (id, policy_preset, policy_yaml, network_preset, version, updated_at)
		VALUES (1, 'off', ?, 'custom', 1, ?)
		ON CONFLICT(id) DO UPDATE SET network_preset = 'custom', version = watchtower_config.version + 1, updated_at = excluded.updated_at`, offPol, ts)
	_, err = s.store.db.ExecContext(r.Context(), `
		INSERT INTO watchtower_network_files (name, kind, content, version, updated_at)
		VALUES (?, ?, ?, 1, ?)
		ON CONFLICT(name) DO UPDATE SET kind = excluded.kind, content = excluded.content, version = watchtower_network_files.version + 1, updated_at = excluded.updated_at`,
		name, kind, req.Content, ts)
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	b, _ := s.store.WatchtowerConfig(r.Context())
	writeJSON(w, http.StatusOK, wrapLocalWTConfig(b))
}

func (s *Server) handleLocalWTDeleteNetworkFile(w http.ResponseWriter, r *http.Request) {
	if !s.checkLocalWTMutation(w, r, true) {
		return
	}
	name := strings.TrimSpace(r.PathValue("name"))
	for _, std := range watchtower.StandardNetworkFiles {
		if name == std {
			writeJSONErr(w, http.StatusBadRequest, "cannot delete built-in network config")
			return
		}
	}
	res, err := s.store.db.ExecContext(r.Context(), `DELETE FROM watchtower_network_files WHERE name = ?`, name)
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeJSONErr(w, http.StatusNotFound, "not found")
		return
	}
	b, _ := s.store.WatchtowerConfig(r.Context())
	writeJSON(w, http.StatusOK, wrapLocalWTConfig(b))
}

func (s *Server) handleLocalWTApplyNetworkPreset(w http.ResponseWriter, r *http.Request) {
	if !s.checkLocalWTMutation(w, r, true) {
		return
	}
	var req struct{ Preset string `json:"preset"` }
	if err := readLocalJSON(r, 8192, &req); err != nil {
		writeJSONErr(w, http.StatusBadRequest, err.Error())
		return
	}
	norm := watchtower.NormalizePreset(req.Preset)
	files, err := watchtower.NetworkPresetFiles(norm)
	if err != nil {
		writeJSONErr(w, http.StatusBadRequest, err.Error())
		return
	}
	offPol, _ := watchtower.PolicyPresetYAML(watchtower.PresetOff)
	ts := time.Now().UTC().Format(time.RFC3339)
	_, _ = s.store.db.ExecContext(r.Context(), `
		INSERT INTO watchtower_config (id, policy_preset, policy_yaml, network_preset, version, updated_at)
		VALUES (1, 'off', ?, ?, 1, ?)
		ON CONFLICT(id) DO UPDATE SET network_preset = excluded.network_preset, version = watchtower_config.version + 1, updated_at = excluded.updated_at`, offPol, norm, ts)
	for _, f := range files {
		_, _ = s.store.db.ExecContext(r.Context(), `
			INSERT INTO watchtower_network_files (name, kind, content, version, updated_at)
			VALUES (?, ?, ?, 1, ?)
			ON CONFLICT(name) DO UPDATE SET kind = excluded.kind, content = excluded.content, version = watchtower_network_files.version + 1, updated_at = excluded.updated_at`,
			f.Name, f.Kind, f.Content, ts)
	}
	b, _ := s.store.WatchtowerConfig(r.Context())
	writeJSON(w, http.StatusOK, wrapLocalWTConfig(b))
}

func (s *Server) handleLocalWTRuleAction(w http.ResponseWriter, r *http.Request) {
	if !s.checkLocalWTMutation(w, r, true) {
		return
	}
	var req struct {
		Source     string `json:"source"`
		ConfigFile string `json:"config_file"`
		RuleID     string `json:"rule_id"`
		Action     string `json:"action"`
	}
	if err := readLocalJSON(r, 8192, &req); err != nil {
		writeJSONErr(w, http.StatusBadRequest, err.Error())
		return
	}
	b, err := s.store.WatchtowerConfig(r.Context())
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	ts := time.Now().UTC().Format(time.RFC3339)
	if req.Source == "" || req.Source == watchtower.SourcePolicy || req.ConfigFile == "policy.yaml" {
		updated, err := watchtower.MutatePolicyRule(b.PolicyYAML, req.RuleID, req.Action)
		if err != nil {
			writeJSONErr(w, http.StatusBadRequest, err.Error())
			return
		}
		_, _ = s.store.db.ExecContext(r.Context(), `
			INSERT INTO watchtower_config (id, policy_preset, policy_yaml, policy_updated_at, network_preset, version, updated_at)
			VALUES (1, 'custom', ?, ?, 'off', 1, ?)
			ON CONFLICT(id) DO UPDATE SET policy_preset = 'custom', policy_yaml = excluded.policy_yaml, policy_updated_at = excluded.policy_updated_at, version = watchtower_config.version + 1, updated_at = excluded.updated_at`, updated, ts, ts)
		next, _ := s.store.WatchtowerConfig(r.Context())
		writeJSON(w, http.StatusOK, wrapLocalWTConfig(next))
		return
	}
	for _, f := range b.NetworkFiles {
		if f.Name == req.ConfigFile {
			updated, err := watchtower.MutateNetworkRule(f.Kind, f.Content, req.RuleID, req.Action)
			if err != nil {
				writeJSONErr(w, http.StatusBadRequest, err.Error())
				return
			}
			_, _ = s.store.db.ExecContext(r.Context(), `
				INSERT INTO watchtower_network_files (name, kind, content, version, updated_at)
				VALUES (?, ?, ?, 1, ?)
				ON CONFLICT(name) DO UPDATE SET content = excluded.content, version = watchtower_network_files.version + 1, updated_at = excluded.updated_at`, f.Name, f.Kind, updated, ts)
			next, _ := s.store.WatchtowerConfig(r.Context())
			writeJSON(w, http.StatusOK, wrapLocalWTConfig(next))
			return
		}
	}
	writeJSONErr(w, http.StatusNotFound, "config file not found")
}

func (s *Server) handleLocalWTTestEval(w http.ResponseWriter, r *http.Request) {
	if !s.checkLocalWTMutation(w, r, false) {
		return
	}
	var req struct {
		Mode       string `json:"mode"`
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
	if err := readLocalJSON(r, watchtower.MaxConfigBytes+65536, &req); err != nil {
		writeJSONErr(w, http.StatusBadRequest, err.Error())
		return
	}
	b, _ := s.store.WatchtowerConfig(r.Context())
	if strings.TrimSpace(req.PolicyYAML) != "" {
		b.PolicyYAML = req.PolicyYAML
		b.PolicyPreset = watchtower.PresetCustom
	}
	if req.NetName != "" && strings.TrimSpace(req.NetContent) != "" {
		replaced := false
		for i := range b.NetworkFiles {
			if b.NetworkFiles[i].Name == req.NetName {
				b.NetworkFiles[i].Content = req.NetContent
				replaced = true
			}
		}
		if !replaced {
			b.NetworkFiles = append(b.NetworkFiles, watchtower.NetworkFileDoc{
				Name:    req.NetName,
				Kind:    watchtower.InferNetworkFileKind(req.NetName),
				Content: req.NetContent,
			})
		}
		if b.NetworkPreset == watchtower.PresetOff {
			b.NetworkPreset = watchtower.PresetCustom
		}
	}
	eng := watchtower.NewEngine()
	if err := eng.CompileBundle(b); err != nil {
		writeJSONErr(w, http.StatusBadRequest, err.Error())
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
		m = eng.EvaluateEvent(watchtower.EvalInput{SessionID: "dry-run", EventType: req.EventType, ToolName: req.ToolName, Text: req.Text, Target: req.Target})
	}
	writeJSON(w, http.StatusOK, map[string]any{"match": m})
}

func (st *Store) UpsertWatchtowerInventory(ctx context.Context, items []watchtower.InventoryReportItem) (int, int) {
	now := time.Now().UTC()
	up, dr := 0, 0
	for _, rawItem := range items {
		it := watchtower.NormalizeInventoryScope(rawItem)
		if it.Name == "" || it.Kind == "" {
			continue
		}
		tsUnix := it.ObservedAtUnix
		if tsUnix <= 0 {
			tsUnix = now.Unix()
		} else if tsUnix > 1e12 {
			tsUnix = tsUnix / 1e9
		}
		ts := time.Unix(tsUnix, 0).UTC().Format(time.RFC3339)

		var prevHash, prevMeta string
		_ = st.db.QueryRowContext(ctx, `SELECT schema_hash, metadata_json FROM watchtower_inventory WHERE kind=? AND server_name=? AND name=?`, it.Kind, it.ServerName, it.Name).Scan(&prevHash, &prevMeta)
		itemDrifted := it.SchemaHash != "" && prevHash != "" && prevHash != it.SchemaHash
		if itemDrifted {
			dr++
		}
		meta := watchtower.MergeInventoryMetadata(prevMeta, it.MetadataJSON, it.Repo, it.Harness, it.Hostname, "", itemDrifted)

		_, err := st.db.ExecContext(ctx, `
			INSERT INTO watchtower_inventory (
				id, kind, name, server_name, source_path, endpoint, schema_hash, prev_schema_hash, hash_change_count,
				harness, repo, hostname, call_count, first_seen_at, first_seen_unix, last_seen_at, last_seen_unix, last_run_id, metadata_json
			) VALUES (?, ?, ?, ?, ?, ?, ?, '', 0, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(kind, server_name, name) DO UPDATE SET
				source_path = CASE WHEN excluded.source_path <> '' THEN excluded.source_path ELSE watchtower_inventory.source_path END,
				endpoint = CASE WHEN excluded.endpoint <> '' THEN excluded.endpoint ELSE watchtower_inventory.endpoint END,
				prev_schema_hash = CASE WHEN excluded.schema_hash <> '' AND watchtower_inventory.schema_hash <> '' AND excluded.schema_hash <> watchtower_inventory.schema_hash THEN watchtower_inventory.schema_hash ELSE watchtower_inventory.prev_schema_hash END,
				hash_change_count = CASE WHEN excluded.schema_hash <> '' AND watchtower_inventory.schema_hash <> '' AND excluded.schema_hash <> watchtower_inventory.schema_hash THEN watchtower_inventory.hash_change_count + 1 ELSE watchtower_inventory.hash_change_count END,
				schema_hash = CASE WHEN excluded.schema_hash <> '' THEN excluded.schema_hash ELSE watchtower_inventory.schema_hash END,
				harness = CASE WHEN excluded.harness <> '' THEN excluded.harness ELSE watchtower_inventory.harness END,
				repo = CASE WHEN excluded.repo <> '' THEN excluded.repo ELSE watchtower_inventory.repo END,
				hostname = CASE WHEN excluded.hostname <> '' THEN excluded.hostname ELSE watchtower_inventory.hostname END,
				call_count = watchtower_inventory.call_count + excluded.call_count,
				last_seen_at = excluded.last_seen_at,
				last_seen_unix = MAX(watchtower_inventory.last_seen_unix, excluded.last_seen_unix),
				last_run_id = CASE WHEN excluded.last_run_id <> '' THEN excluded.last_run_id ELSE watchtower_inventory.last_run_id END,
				metadata_json = excluded.metadata_json`,
			localWTID("wti"), it.Kind, it.Name, it.ServerName, it.SourcePath, it.Endpoint, it.SchemaHash,
			it.Harness, it.Repo, it.Hostname, max(it.CallIncrement, 0), ts, tsUnix, ts, tsUnix, it.RunID, meta)
		if err == nil {
			up++
		}
	}
	return up, dr
}

func (s *Server) recordLocalPassiveInventory(ctx context.Context, events []otelmap.Event, runID string) {
	var items []watchtower.InventoryReportItem
	for _, ev := range events {
		items = append(items, watchtower.ExtractInventoryFromEvent(ev.Kind, ev.ToolName, ev.Text, ev.Args, ev.Harness, ev.GitRepo, ev.Hostname, runID, runID, ev.TsUnix)...)
	}
	if len(items) > 0 {
		s.store.UpsertWatchtowerInventory(ctx, items)
	}
}

type localWTInventoryItem struct {
	ID              string                        `json:"id"`
	Kind            string                        `json:"kind"`
	Name            string                        `json:"name"`
	ServerName      string                        `json:"server_name,omitempty"`
	SourcePath      string                        `json:"source_path,omitempty"`
	Endpoint        string                        `json:"endpoint,omitempty"`
	SchemaHash      string                        `json:"schema_hash,omitempty"`
	PrevSchemaHash  string                        `json:"prev_schema_hash,omitempty"`
	HashChangeCount int                           `json:"hash_change_count,omitempty"`
	Harness         string                        `json:"harness,omitempty"`
	Repo            string                        `json:"repo,omitempty"`
	Hostname        string                        `json:"hostname,omitempty"`
	CallCount       int64                         `json:"call_count"`
	FirstSeenAt     string                        `json:"first_seen_at"`
	LastSeenAt      string                        `json:"last_seen_at"`
	LastRunID       string                        `json:"last_run_id,omitempty"`
	LastStepURL     string                        `json:"last_step_url,omitempty"`
	MetadataJSON    string                        `json:"metadata_json,omitempty"`
	Metadata        *watchtower.InventoryMetadata `json:"metadata,omitempty"`
	Posture         *watchtower.InventoryPosture  `json:"posture,omitempty"`
	Signals         []string                      `json:"signals,omitempty"`
}

type localWTInventoryFilter struct {
	Kind        string
	Repo        string
	Query       string
	DriftedOnly bool
	RiskOnly    bool
	Posture     string
	Signal      string
	Limit       int
}

func (s *Server) listLocalWatchtowerInventory(ctx context.Context, f localWTInventoryFilter) ([]localWTInventoryItem, map[string]int64, error) {
	counts := map[string]int64{
		"mcp_server": 0, "mcp_tool": 0, "tool": 0, "skill": 0, "rule_file": 0, "hook": 0,
		"drifted": 0, "risk": 0, "unlisted": 0,
	}
	eng := watchtower.NewEngine()
	if b, berr := s.store.WatchtowerConfig(ctx); berr == nil {
		_ = eng.CompileBundle(b)
	}

	pinnedServers := map[string]bool{}
	if cRows, err := s.store.db.QueryContext(ctx, `SELECT kind, server_name, name, schema_hash, hash_change_count, metadata_json FROM watchtower_inventory`); err == nil {
		for cRows.Next() {
			var k, srv, nm, sh, metaRaw string
			var hc int
			if cRows.Scan(&k, &srv, &nm, &sh, &hc, &metaRaw) == nil {
				counts[k]++
				if hc > 0 {
					counts["drifted"]++
				}
				if k == watchtower.InvMCPTool && sh != "" && srv != "" {
					pinnedServers[srv] = true
				}
				if len(watchtower.ParseInventoryMetadata(metaRaw).RiskFlags) > 0 {
					counts["risk"]++
				}
				if (k == watchtower.InvMCPServer || k == watchtower.InvMCPTool) && eng.EvaluateInventoryPosture(k, srv, nm, sh).Status == "unlisted" {
					counts["unlisted"]++
				}
			}
		}
		cRows.Close()
	}

	limit := f.Limit
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	conds := []string{"1=1"}
	var args []any
	if k := strings.ToLower(strings.TrimSpace(f.Kind)); k != "" && k != "all" {
		conds = append(conds, "kind = ?")
		args = append(args, k)
	}
	if f.DriftedOnly {
		conds = append(conds, "hash_change_count > 0")
	}
	if repo := strings.ToLower(strings.TrimSpace(f.Repo)); repo != "" {
		like := "%" + repo + "%"
		conds = append(conds, "(LOWER(repo) LIKE ? OR LOWER(metadata_json) LIKE ?)")
		args = append(args, like, like)
	}
	if search := strings.ToLower(strings.TrimSpace(f.Query)); search != "" {
		like := "%" + search + "%"
		conds = append(conds, "(LOWER(name) LIKE ? OR LOWER(server_name) LIKE ? OR LOWER(source_path) LIKE ? OR LOWER(repo) LIKE ? OR LOWER(endpoint) LIKE ?)")
		args = append(args, like, like, like, like, like)
	}
	args = append(args, limit)
	rows, err := s.store.db.QueryContext(ctx, `
		SELECT id, kind, name, server_name, source_path, endpoint, schema_hash, prev_schema_hash, hash_change_count,
		       harness, repo, hostname, call_count, first_seen_at, last_seen_at, last_run_id, metadata_json
		FROM watchtower_inventory WHERE `+strings.Join(conds, " AND ")+` ORDER BY hash_change_count DESC, last_seen_unix DESC, call_count DESC LIMIT ?`, args...)
	if err != nil {
		return nil, counts, err
	}
	defer rows.Close()

	items := make([]localWTInventoryItem, 0, 32)
	for rows.Next() {
		var it localWTInventoryItem
		if rows.Scan(
			&it.ID, &it.Kind, &it.Name, &it.ServerName, &it.SourcePath, &it.Endpoint,
			&it.SchemaHash, &it.PrevSchemaHash, &it.HashChangeCount,
			&it.Harness, &it.Repo, &it.Hostname, &it.CallCount,
			&it.FirstSeenAt, &it.LastSeenAt, &it.LastRunID, &it.MetadataJSON,
		) == nil {
			if it.LastRunID != "" {
				it.LastStepURL = "/s/" + it.LastRunID
			}
			meta := watchtower.ParseInventoryMetadata(it.MetadataJSON)
			it.Metadata = &meta
			srvPinned := it.Kind == watchtower.InvMCPServer && pinnedServers[it.Name]
			it.Signals = watchtower.ComputeInventorySignals(it.Kind, it.SchemaHash, it.CallCount, meta, srvPinned)
			posture := eng.EvaluateInventoryPosture(it.Kind, it.ServerName, it.Name, it.SchemaHash)
			if srvPinned {
				posture.Pinned = true
			}
			it.Posture = &posture
			if f.RiskOnly && len(meta.RiskFlags) == 0 {
				continue
			}
			if f.Posture != "" && !strings.EqualFold(posture.Status, f.Posture) {
				continue
			}
			if f.Signal != "" {
				matched := false
				for _, sig := range it.Signals {
					if strings.EqualFold(sig, f.Signal) {
						matched = true
						break
					}
				}
				if !matched {
					continue
				}
			}
			items = append(items, it)
		}
	}
	return items, counts, nil
}

func (s *Server) handleLocalWTListInventory(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	items, counts, err := s.listLocalWatchtowerInventory(r.Context(), localWTInventoryFilter{
		Kind:        q.Get("kind"),
		Repo:        q.Get("repo"),
		Query:       q.Get("q"),
		DriftedOnly: q.Get("drifted") == "1" || strings.EqualFold(q.Get("drifted"), "true"),
		RiskOnly:    q.Get("risk") == "1" || strings.EqualFold(q.Get("risk"), "true"),
		Posture:     strings.ToLower(strings.TrimSpace(q.Get("posture"))),
		Signal:      strings.ToLower(strings.TrimSpace(q.Get("signal"))),
		Limit:       limit,
	})
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "counts": counts})
}

func (s *Server) handleLocalWTInventoryAction(w http.ResponseWriter, r *http.Request) {
	if !s.checkLocalWTMutation(w, r, true) {
		return
	}
	var req struct {
		ID         string `json:"id"`
		Kind       string `json:"kind"`
		ServerName string `json:"server_name"`
		Name       string `json:"name"`
		Action     string `json:"action"` // allow | ask | deny | reset | ack_drift
	}
	if err := readLocalJSON(r, 8192, &req); err != nil {
		writeJSONErr(w, http.StatusBadRequest, err.Error())
		return
	}
	act := strings.ToLower(strings.TrimSpace(req.Action))
	if act == "ack_drift" {
		id := strings.TrimSpace(req.ID)
		var existingMeta string
		if err := s.store.db.QueryRowContext(r.Context(), `SELECT metadata_json FROM watchtower_inventory WHERE id = ?`, id).Scan(&existingMeta); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				writeJSONErr(w, http.StatusNotFound, "inventory item not found")
				return
			}
			writeJSONErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		nextMeta := watchtower.AcknowledgeDriftMetadata(existingMeta, "local", time.Now().UTC())
		if _, err := s.store.db.ExecContext(r.Context(), `UPDATE watchtower_inventory SET hash_change_count = 0, metadata_json = ? WHERE id = ?`, nextMeta, id); err != nil {
			writeJSONErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id})
		return
	}

	b, err := s.store.WatchtowerConfig(r.Context())
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	mcpYAML := ""
	for _, f := range b.NetworkFiles {
		if f.Name == watchtower.NetworkFileMCP {
			mcpYAML = f.Content
			break
		}
	}
	updatedYAML, err := watchtower.MutateMCPInventoryPolicy(mcpYAML, req.Kind, req.ServerName, req.Name, act)
	if err != nil {
		writeJSONErr(w, http.StatusBadRequest, err.Error())
		return
	}
	offPol, _ := watchtower.PolicyPresetYAML(watchtower.PresetOff)
	ts := time.Now().UTC().Format(time.RFC3339)
	_, _ = s.store.db.ExecContext(r.Context(), `
		INSERT INTO watchtower_config (id, policy_preset, policy_yaml, network_preset, version, updated_at)
		VALUES (1, 'off', ?, 'custom', 1, ?)
		ON CONFLICT(id) DO UPDATE SET network_preset = 'custom', version = watchtower_config.version + 1, updated_at = excluded.updated_at`, offPol, ts)
	if _, err := s.store.db.ExecContext(r.Context(), `
		INSERT INTO watchtower_network_files (name, kind, content, version, updated_at)
		VALUES (?, 'mcp', ?, 1, ?)
		ON CONFLICT(name) DO UPDATE SET kind = 'mcp', content = excluded.content, version = watchtower_network_files.version + 1, updated_at = excluded.updated_at`,
		watchtower.NetworkFileMCP, updatedYAML, ts); err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	next, _ := s.store.WatchtowerConfig(r.Context())
	writeJSON(w, http.StatusOK, wrapLocalWTConfig(next))
}

func (s *Server) handleLocalWTUpsertInventory(w http.ResponseWriter, r *http.Request) {
	if !s.checkLocalWTMutation(w, r, false) {
		return
	}
	var req struct{ Items []watchtower.InventoryReportItem `json:"items"` }
	if err := readLocalJSON(r, 512*1024, &req); err != nil {
		writeJSONErr(w, http.StatusBadRequest, err.Error())
		return
	}
	up, dr := s.store.UpsertWatchtowerInventory(r.Context(), req.Items)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "upserted": up, "drifted": dr})
}

type localWTCreateAlertReq struct {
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

func (s *Server) watchtowerEngine(ctx context.Context) (*watchtower.Engine, watchtower.ConfigBundle, error) {
	b, err := s.store.WatchtowerConfig(ctx)
	if err != nil {
		return nil, b, err
	}
	s.wtMu.Lock()
	defer s.wtMu.Unlock()
	if s.wtEngine != nil && s.wtEngineETag == b.ETag {
		return s.wtEngine, s.wtBundle, nil
	}
	if s.wtEngine == nil {
		s.wtEngine = watchtower.NewEngine()
	}
	if err := s.wtEngine.CompileBundle(b); err != nil {
		return s.wtEngine, b, err
	}
	s.wtEngineETag = b.ETag
	s.wtBundle = b
	return s.wtEngine, b, nil
}

func (s *Server) createLocalWTAlertRecord(ctx context.Context, req localWTCreateAlertReq) (watchtower.AlertRecord, error) {
	now := time.Now().UTC()
	id := localWTID("wta")
	evID := "sg_" + strings.TrimPrefix(id, "wta_")
	if req.Source == "" {
		req.Source = watchtower.SourcePolicy
	}
	if req.ConfigFile == "" {
		req.ConfigFile = "policy.yaml"
	}
	if req.RuleName == "" {
		req.RuleName = req.RuleID
	}
	status := watchtower.StatusDenied
	if req.Action == watchtower.ActionAsk {
		status = watchtower.StatusPending
	} else if req.Action == watchtower.ActionAlert {
		status = watchtower.StatusAlertOnly
	}
	var expUnix int64
	var expStr string
	if req.Action == watchtower.ActionAsk {
		sec := req.TimeoutSeconds
		if sec <= 0 {
			sec = watchtower.DefaultAskTimeoutSeconds
		}
		if sec > 600 {
			sec = 600
		}
		exp := now.Add(time.Duration(sec) * time.Second)
		expUnix = exp.Unix()
		expStr = exp.Format(time.RFC3339)
	}
	preview := watchtower.SafeMatchPreview(req.MatchPreview, 240)
	argsJSON, _ := json.Marshal(watchtower.SecurityGateEventArgs{
		AlertID: id, Source: req.Source, ConfigFile: req.ConfigFile, RuleID: req.RuleID, RuleName: req.RuleName,
		Action: req.Action, Status: status, EventType: req.EventType, ToolName: req.ToolName, Target: req.Target,
		Severity: req.Severity, Category: req.Category, Message: req.Message, MatchPreview: preview, Pattern: req.Pattern,
		TaintTags: req.TaintTags, SchemaHash: req.SchemaHash, PrevSchemaHash: req.PrevSchemaHash, Timestamp: now.Format(time.RFC3339),
	})
	sessID := req.SessionID
	if sessID == "" {
		sessID = "watchtower-" + id
	}
	_, runID, _ := s.store.StoreTraceEvents(ctx, []otelmap.Event{{
		Kind: "security_gate", Ts: now.Format(time.RFC3339Nano), TsUnix: now.UnixNano(),
		ToolName: req.RuleID, Harness: req.Harness, Hostname: req.Hostname, Status: status,
		Text: fmt.Sprintf("[%s] %s — %s", strings.ToUpper(req.Action), req.RuleName, req.Message),
		Args: string(argsJSON), SpanID: id, SessionID: sessID, RunID: req.RunID, GitRepo: req.Repo,
	}}, s.cfg.RedactPII)
	if runID == "" {
		runID = req.RunID
	}
	if runID != "" {
		evID = otelmap.EventID(runID, id, "security_gate", now.Format(time.RFC3339Nano))
	} else {
		evID = ""
	}
	taintJSON, _ := json.Marshal(req.TaintTags)
	if len(req.TaintTags) == 0 {
		taintJSON = []byte("[]")
	}
	_, err := s.store.db.ExecContext(ctx, `
		INSERT INTO watchtower_alerts (
			id, run_id, trace_event_id, session_id, source, config_file, rule_id, rule_name, action, status,
			event_type, tool_name, target, severity, category, message, match_preview, pattern, harness, repo, hostname,
			acknowledged, taint_tags_json, schema_hash, prev_schema_hash, created_at, created_unix, expires_at, expires_unix
		) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,0,?,?,?,?,?,?,?)`,
		id, runID, evID, req.SessionID, req.Source, req.ConfigFile, req.RuleID, req.RuleName, req.Action, status,
		req.EventType, req.ToolName, req.Target, req.Severity, req.Category, req.Message, preview, req.Pattern,
		req.Harness, req.Repo, req.Hostname, string(taintJSON), req.SchemaHash, req.PrevSchemaHash,
		now.Format(time.RFC3339), now.Unix(), expStr, expUnix)
	if err != nil {
		return watchtower.AlertRecord{}, err
	}
	s.hub.notify()
	return s.store.getLocalWTAlert(ctx, id)
}

func (s *Server) handleLocalWTEval(w http.ResponseWriter, r *http.Request) {
	if !s.checkLocalWTMutation(w, r, false) {
		return
	}
	var req struct {
		Input       watchtower.EvalInput `json:"input"`
		Wait        *bool                `json:"wait"`
		CreateAlert *bool                `json:"create_alert"`
	}
	if err := readLocalJSON(r, watchtower.MaxConfigBytes+65536, &req); err != nil {
		writeJSONErr(w, http.StatusBadRequest, err.Error())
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
	eng, bundle, err := s.watchtowerEngine(r.Context())
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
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

	alertReq := localWTCreateAlertReq{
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
			if rec, cerr := s.createLocalWTAlertRecord(r.Context(), alertReq); cerr == nil {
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
		rec, cerr := s.createLocalWTAlertRecord(r.Context(), alertReq)
		if cerr != nil {
			writeJSONErr(w, http.StatusInternalServerError, cerr.Error())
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
		ticker := time.NewTicker(150 * time.Millisecond)
		defer ticker.Stop()
		for {
			latest, gerr := s.store.getLocalWTAlert(waitCtx, rec.ID)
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

func (s *Server) handleLocalWTCreateAlert(w http.ResponseWriter, r *http.Request) {
	if !s.checkLocalWTMutation(w, r, false) {
		return
	}
	var req localWTCreateAlertReq
	if err := readLocalJSON(r, 128*1024, &req); err != nil {
		writeJSONErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.RuleID == "" {
		writeJSONErr(w, http.StatusBadRequest, "rule_id is required")
		return
	}
	rec, err := s.createLocalWTAlertRecord(r.Context(), req)
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, rec)
}

func (st *Store) getLocalWTAlert(ctx context.Context, id string) (watchtower.AlertRecord, error) {
	nowUnix := time.Now().UTC().Unix()
	var rec watchtower.AlertRecord
	var ack int
	var tj string
	err := st.db.QueryRowContext(ctx, `
		SELECT id, run_id, trace_event_id, session_id, source, config_file, rule_id, rule_name, action, status,
		       event_type, tool_name, target, severity, category, message, match_preview, pattern, harness, repo, hostname,
		       resolved_by, resolved_at, acknowledged, taint_tags_json, schema_hash, prev_schema_hash,
		       created_at, created_unix, expires_at, expires_unix
		FROM watchtower_alerts WHERE id = ?`, id).Scan(
		&rec.ID, &rec.RunID, &rec.TraceEventID, &rec.SessionID, &rec.Source, &rec.ConfigFile, &rec.RuleID, &rec.RuleName,
		&rec.Action, &rec.Status, &rec.EventType, &rec.ToolName, &rec.Target, &rec.Severity, &rec.Category,
		&rec.Message, &rec.MatchPreview, &rec.Pattern, &rec.Harness, &rec.Repo, &rec.Hostname,
		&rec.ResolvedBy, &rec.ResolvedAt, &ack, &tj, &rec.SchemaHash, &rec.PrevSchemaHash,
		&rec.CreatedAt, &rec.CreatedAtUnix, &rec.ExpiresAt, &rec.ExpiresAtUnix)
	if err != nil {
		return rec, err
	}
	rec.ShareID = rec.RunID
	if rec.RunID != "" {
		rec.StepURL = "/s/" + rec.RunID
		if rec.TraceEventID != "" {
			rec.StepURL += "?event=" + rec.TraceEventID
		}
	}
	rec.Acknowledged = ack != 0
	if tj != "" && tj != "[]" {
		_ = json.Unmarshal([]byte(tj), &rec.TaintTags)
	}
	if rec.Status == watchtower.StatusPending && rec.ExpiresAtUnix > 0 && nowUnix >= rec.ExpiresAtUnix {
		rec.Status = watchtower.StatusTimedOut
		rec.Acknowledged = true
		_, _ = st.db.ExecContext(ctx, `UPDATE watchtower_alerts SET status='timed_out', acknowledged=1 WHERE id=? AND status='pending'`, id)
	}
	_ = st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM watchtower_rule_votes WHERE source=? AND config_file=? AND rule_id=? AND vote='downvote'`, rec.Source, rec.ConfigFile, rec.RuleID).Scan(&rec.Downvotes)
	_ = st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM watchtower_rule_votes WHERE source=? AND config_file=? AND rule_id=? AND vote='upvote'`, rec.Source, rec.ConfigFile, rec.RuleID).Scan(&rec.Upvotes)
	return rec, nil
}

func (st *Store) ListLiveWatchtowerAlerts(ctx context.Context, cutoffUnix int64) []watchtower.AlertRecord {
	nowUnix := time.Now().UTC().Unix()
	_, _ = st.db.ExecContext(ctx, `UPDATE watchtower_alerts SET status='timed_out', acknowledged=1 WHERE status='pending' AND expires_unix>0 AND expires_unix<=?`, nowUnix)
	rows, err := st.db.QueryContext(ctx, `SELECT id FROM watchtower_alerts WHERE status='pending' OR (acknowledged=0 AND created_unix>=?) ORDER BY created_unix DESC LIMIT 50`, cutoffUnix)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	var out []watchtower.AlertRecord
	for _, id := range ids {
		if rec, err := st.getLocalWTAlert(ctx, id); err == nil {
			out = append(out, rec)
		}
	}
	return out
}

func (s *Server) handleLocalWTGetAlert(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	rec, err := s.store.getLocalWTAlert(r.Context(), r.PathValue("id"))
	if err != nil {
		writeJSONErr(w, http.StatusNotFound, "alert not found")
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

func (s *Server) handleLocalWTListAlerts(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	conds := []string{"1=1"}
	var args []any
	if st := q.Get("status"); st != "" && st != "all" {
		conds = append(conds, "status = ?")
		args = append(args, st)
	}
	if src := q.Get("source"); src != "" && src != "all" {
		conds = append(conds, "source = ?")
		args = append(args, src)
	}
	args = append(args, limit)
	rows, err := s.store.db.QueryContext(r.Context(), `SELECT id FROM watchtower_alerts WHERE `+strings.Join(conds, " AND ")+` ORDER BY created_unix DESC LIMIT ?`, args...)
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	var ids []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	alerts := make([]watchtower.AlertRecord, 0, len(ids))
	for _, id := range ids {
		if rec, err := s.store.getLocalWTAlert(r.Context(), id); err == nil {
			alerts = append(alerts, rec)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"alerts": alerts})
}

func (s *Server) handleLocalWTResolveAlert(w http.ResponseWriter, r *http.Request) {
	if !s.checkLocalWTMutation(w, r, true) {
		return
	}
	id := r.PathValue("id")
	var req struct{ Decision string `json:"decision"` }
	if err := readLocalJSON(r, 8192, &req); err != nil {
		writeJSONErr(w, http.StatusBadRequest, err.Error())
		return
	}
	rec, err := s.store.getLocalWTAlert(r.Context(), id)
	if err != nil {
		writeJSONErr(w, http.StatusNotFound, "alert not found")
		return
	}
	now := time.Now().UTC()
	ts := now.Format(time.RFC3339)
	nextStatus := rec.Status
	resolvedBy := rec.ResolvedBy
	resolvedAt := rec.ResolvedAt
	voteKind := ""
	switch strings.ToLower(strings.TrimSpace(req.Decision)) {
	case "approve":
		if rec.Status == watchtower.StatusPending {
			nextStatus = watchtower.StatusApproved
			resolvedBy = "local"
			resolvedAt = ts
		}
	case "deny":
		if rec.Status == watchtower.StatusPending {
			nextStatus = watchtower.StatusDenied
			resolvedBy = "local"
			resolvedAt = ts
		}
	case "downvote":
		if rec.Action == watchtower.ActionAsk {
			voteKind = watchtower.VoteDownvote
			if rec.Status == watchtower.StatusPending {
				nextStatus = watchtower.StatusApprovedDownvoted
				resolvedBy = "local"
				resolvedAt = ts
			}
		}
	case "upvote":
		if rec.Action == watchtower.ActionDeny {
			voteKind = watchtower.VoteUpvote
			if rec.Status == watchtower.StatusDenied {
				nextStatus = watchtower.StatusUpvoted
			}
			if resolvedBy == "" {
				resolvedBy = "local"
				resolvedAt = ts
			}
		}
	case "dismiss":
	default:
		writeJSONErr(w, http.StatusBadRequest, "invalid decision")
		return
	}
	if voteKind != "" {
		_, _ = s.store.db.ExecContext(r.Context(), `
			INSERT OR IGNORE INTO watchtower_rule_votes (id, alert_id, source, config_file, rule_id, rule_name, vote, created_at, created_unix)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			localWTID("wtv"), rec.ID, rec.Source, rec.ConfigFile, rec.RuleID, rec.RuleName, voteKind, ts, now.Unix())
	}
	_, _ = s.store.db.ExecContext(r.Context(), `UPDATE watchtower_alerts SET status=?, resolved_by=?, resolved_at=?, acknowledged=1 WHERE id=?`, nextStatus, resolvedBy, resolvedAt, id)
	updated, _ := s.store.getLocalWTAlert(r.Context(), id)
	if updated.TraceEventID != "" && updated.RunID != "" {
		resJSON, _ := json.Marshal(map[string]any{"status": updated.Status, "resolved_by": "local", "resolved_at": ts, "downvotes": updated.Downvotes, "upvotes": updated.Upvotes})
		_, _ = s.store.db.ExecContext(r.Context(), `UPDATE trace_events SET status=?, result=? WHERE run_id=? AND id=? AND kind='security_gate'`, updated.Status, string(resJSON), updated.RunID, updated.TraceEventID)
	}
	s.hub.notify()
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleLocalWTListVotes(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	byKey := map[string]*watchtower.RuleVoteSummary{}
	if vr, err := s.store.db.QueryContext(r.Context(), `SELECT source, config_file, rule_id, MAX(rule_name), vote, COUNT(*) FROM watchtower_rule_votes GROUP BY source, config_file, rule_id, vote`); err == nil {
		for vr.Next() {
			var src, cf, rid, rn, v string
			var n int64
			if vr.Scan(&src, &cf, &rid, &rn, &v, &n) == nil {
				k := src + "\x00" + cf + "\x00" + rid
				item := byKey[k]
				if item == nil {
					item = &watchtower.RuleVoteSummary{Source: src, ConfigFile: cf, RuleID: rid, RuleName: rn}
					byKey[k] = item
				}
				if v == "downvote" {
					item.Downvotes = n
				} else if v == "upvote" {
					item.Upvotes = n
				}
			}
		}
		vr.Close()
	}
	if ar, err := s.store.db.QueryContext(r.Context(), `SELECT source, config_file, rule_id, rule_name, id, run_id, trace_event_id, match_preview, created_at FROM watchtower_alerts ORDER BY created_unix DESC LIMIT 500`); err == nil {
		for ar.Next() {
			var src, cf, rid, rn, aid, runID, evID, prev, ca string
			if ar.Scan(&src, &cf, &rid, &rn, &aid, &runID, &evID, &prev, &ca) == nil {
				k := src + "\x00" + cf + "\x00" + rid
				item := byKey[k]
				if item == nil {
					item = &watchtower.RuleVoteSummary{Source: src, ConfigFile: cf, RuleID: rid, RuleName: rn}
					byKey[k] = item
				}
				item.HitCount++
				if item.LastAlertID == "" {
					item.LastAlertID = aid
					item.LastHitAt = ca
					item.LastRunID = runID
					item.LastShareID = runID
					item.LastEventID = evID
					if runID != "" {
						item.LastStepURL = "/s/" + runID
						if evID != "" {
							item.LastStepURL += "?event=" + evID
						}
					}
					item.LastMatchBrief = prev
				}
			}
		}
		ar.Close()
	}
	out := make([]watchtower.RuleVoteSummary, 0, len(byKey))
	for _, v := range byKey {
		out = append(out, *v)
	}
	writeJSON(w, http.StatusOK, map[string]any{"votes": out})
}

func (s *Server) mcpListWatchtowerInventory(ctx context.Context, args map[string]any) (localMCPToolResult, error) {
	limit := mcpIntArg(args, "limit", 50)
	if limit < 1 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	items, counts, err := s.listLocalWatchtowerInventory(ctx, localWTInventoryFilter{
		Kind:        mcpStrArg(args, "kind"),
		Repo:        mcpStrArg(args, "repo"),
		Query:       mcpStrArg(args, "q"),
		DriftedOnly: mcpBoolArg(args, "drifted") || mcpBoolArg(args, "drifted_only"),
		RiskOnly:    mcpBoolArg(args, "risk") || mcpBoolArg(args, "risk_only"),
		Posture:     strings.ToLower(strings.TrimSpace(mcpStrArg(args, "posture"))),
		Limit:       limit,
	})
	if err != nil {
		return localMCPToolResult{}, err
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
	return localMCPToolResult{
		Content: []any{map[string]any{
			"type": "text",
			"text": s.mcpFenceStr("watchtower_inventory", strings.TrimRight(tb.String(), "\n")),
		}},
		StructuredContent: map[string]any{
			"counts": counts,
			"items":  items,
		},
	}, nil
}

const localWTFlagColumns = `
	id, status, severity, suggested_action, reason, flagged_by, created_at, created_unix,
	run_id, share_id, session_id, session_title, run_name, run_prompt, run_owner, run_status,
	harness, model, repo, git_branch, hostname, workspace,
	step_index, total_steps, step_kind, event_kind, event_id, frame_seq, branch,
	step_url, step_ts, step_status, duration_ms,
	watchtower_event_type, tool_name, mcp_server, target, command, cwd, shell,
	has_exit_code, exit_code, url, app, window_title, image_url, thumb_url,
	step_text, step_args, step_result, context_before_json, context_after_json,
	resolved_by, resolved_at, resolution_note,
	created_rule_source, created_config_file, created_rule_id, created_rule_action`

type localRowScanner interface {
	Scan(dest ...any) error
}

func scanLocalWTFlagRow(row localRowScanner) (watchtower.StepFlagRecord, error) {
	var rec watchtower.StepFlagRecord
	var hasExit, exitCode int
	var beforeJSON, afterJSON string
	err := row.Scan(
		&rec.ID, &rec.Status, &rec.Severity, &rec.SuggestedAction, &rec.Reason, &rec.FlaggedBy, &rec.CreatedAt, &rec.CreatedAtUnix,
		&rec.RunID, &rec.ShareID, &rec.SessionID, &rec.SessionTitle, &rec.RunName, &rec.RunPrompt, &rec.RunOwner, &rec.RunStatus,
		&rec.Harness, &rec.Model, &rec.Repo, &rec.GitBranch, &rec.Hostname, &rec.Workspace,
		&rec.StepIndex, &rec.TotalSteps, &rec.StepKind, &rec.EventKind, &rec.EventID, &rec.FrameSeq, &rec.Branch,
		&rec.StepURL, &rec.StepTs, &rec.StepStatus, &rec.DurationMS,
		&rec.WatchtowerEventType, &rec.ToolName, &rec.MCPServer, &rec.Target, &rec.Command, &rec.Cwd, &rec.Shell,
		&hasExit, &exitCode, &rec.URL, &rec.App, &rec.WindowTitle, &rec.ImageURL, &rec.ThumbURL,
		&rec.StepText, &rec.StepArgs, &rec.StepResult, &beforeJSON, &afterJSON,
		&rec.ResolvedBy, &rec.ResolvedAt, &rec.ResolutionNote,
		&rec.CreatedRuleSource, &rec.CreatedConfigFile, &rec.CreatedRuleID, &rec.CreatedRuleAction,
	)
	if err != nil {
		return watchtower.StepFlagRecord{}, err
	}
	rec.OrgID = "local"
	if hasExit != 0 {
		v := exitCode
		rec.ExitCode = &v
	}
	if beforeJSON != "" && beforeJSON != "[]" {
		_ = json.Unmarshal([]byte(beforeJSON), &rec.ContextBefore)
	}
	if afterJSON != "" && afterJSON != "[]" {
		_ = json.Unmarshal([]byte(afterJSON), &rec.ContextAfter)
	}
	rec.SuggestedRule = watchtower.SuggestRuleForFlag(rec)
	return rec, nil
}

func (s *Server) localCompiledWTEngine(ctx context.Context) *watchtower.Engine {
	b, err := s.store.WatchtowerConfig(ctx)
	if err != nil {
		return nil
	}
	eng := watchtower.NewEngine()
	if err := eng.CompileBundle(b); err != nil {
		return nil
	}
	return eng
}

func (st *Store) getLocalWTFlag(ctx context.Context, id string) (watchtower.StepFlagRecord, error) {
	row := st.db.QueryRowContext(ctx, `SELECT `+localWTFlagColumns+` FROM watchtower_step_flags WHERE id = ?`, id)
	return scanLocalWTFlagRow(row)
}

func (s *Server) handleLocalWTListFlags(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	var counts watchtower.StepFlagCounts
	if cRows, err := s.store.db.QueryContext(r.Context(), `SELECT status, COUNT(*) FROM watchtower_step_flags GROUP BY status`); err == nil {
		for cRows.Next() {
			var st string
			var n int64
			if cRows.Scan(&st, &n) == nil {
				counts.Total += n
				switch st {
				case watchtower.FlagStatusOpen:
					counts.Open = n
				case watchtower.FlagStatusBlocked:
					counts.Blocked = n
				case watchtower.FlagStatusDismissed:
					counts.Dismissed = n
				}
			}
		}
		cRows.Close()
	}

	q := r.URL.Query()
	conds := []string{"1=1"}
	var args []any
	if st := strings.ToLower(strings.TrimSpace(q.Get("status"))); st != "" && st != "all" {
		conds = append(conds, "status = ?")
		args = append(args, st)
	}
	if et := strings.ToLower(strings.TrimSpace(q.Get("event_type"))); et != "" && et != "all" {
		conds = append(conds, "(LOWER(watchtower_event_type) = ? OR LOWER(event_kind) = ? OR LOWER(step_kind) = ?)")
		args = append(args, et, et, et)
	}
	if rid := strings.TrimSpace(q.Get("run_id")); rid != "" {
		conds = append(conds, "run_id = ?")
		args = append(args, rid)
	}
	if search := strings.ToLower(strings.TrimSpace(q.Get("q"))); search != "" {
		like := "%" + search + "%"
		conds = append(conds, `(LOWER(reason) LIKE ? OR LOWER(tool_name) LIKE ? OR LOWER(command) LIKE ? OR LOWER(target) LIKE ? OR LOWER(run_prompt) LIKE ? OR LOWER(step_text) LIKE ? OR LOWER(repo) LIKE ? OR LOWER(flagged_by) LIKE ? OR LOWER(mcp_server) LIKE ?)`)
		args = append(args, like, like, like, like, like, like, like, like, like)
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	args = append(args, limit)
	rows, err := s.store.db.QueryContext(r.Context(), `
		SELECT `+localWTFlagColumns+`
		FROM watchtower_step_flags
		WHERE `+strings.Join(conds, " AND ")+`
		ORDER BY CASE WHEN status = 'open' THEN 0 ELSE 1 END ASC, created_unix DESC
		LIMIT ?`, args...)
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	flags := make([]watchtower.StepFlagRecord, 0, 16)
	for rows.Next() {
		rec, err := scanLocalWTFlagRow(rows)
		if err != nil {
			writeJSONErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		flags = append(flags, rec)
	}
	if eng := s.localCompiledWTEngine(r.Context()); eng != nil {
		for i := range flags {
			flags[i].CurrentMatch = watchtower.EvaluateFlagCoverage(eng, flags[i])
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"flags":  flags,
		"counts": counts,
	})
}

func (s *Server) handleLocalWTGetFlag(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	rec, err := s.store.getLocalWTFlag(r.Context(), strings.TrimSpace(r.PathValue("id")))
	if err != nil {
		writeJSONErr(w, http.StatusNotFound, "flagged step not found")
		return
	}
	if eng := s.localCompiledWTEngine(r.Context()); eng != nil {
		rec.CurrentMatch = watchtower.EvaluateFlagCoverage(eng, rec)
	}
	writeJSON(w, http.StatusOK, rec)
}

func (s *Server) handleLocalWTCreateFlag(w http.ResponseWriter, r *http.Request) {
	if !s.checkLocalWTMutation(w, r, false) {
		return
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
	if err := readLocalJSON(r, 32*1024, &req); err != nil {
		writeJSONErr(w, http.StatusBadRequest, err.Error())
		return
	}
	targetID := strings.TrimSpace(req.RunID)
	if targetID == "" {
		targetID = strings.TrimSpace(req.ShareID)
	}
	stepIdx := req.StepIndex
	eventID := strings.TrimSpace(req.EventID)
	if rawURL := strings.TrimSpace(req.StepURL); rawURL != "" {
		parsedID, parsedIdx, parsedEv, ok := watchtower.ParseStepURLRef(rawURL)
		if !ok {
			writeJSONErr(w, http.StatusBadRequest, "invalid step_url")
			return
		}
		if targetID == "" {
			targetID = parsedID
		}
		if stepIdx <= 0 && parsedIdx > 0 {
			stepIdx = parsedIdx
		}
		if eventID == "" && parsedEv != "" {
			eventID = parsedEv
		}
	}
	if targetID == "" {
		writeJSONErr(w, http.StatusBadRequest, "run_id, share_id, or step_url is required")
		return
	}
	doc, _, err := s.buildStepDocument(r.Context(), "", targetID)
	if err != nil {
		writeJSONErr(w, http.StatusNotFound, "step not found")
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
		writeJSONErr(w, http.StatusBadRequest, err.Error())
		return
	}
	now := time.Now().UTC()
	rec.ID = localWTID("wtf")
	rec.OrgID = "local"
	rec.Status = watchtower.FlagStatusOpen
	rec.Reason = strings.TrimSpace(req.Reason)
	if len(rec.Reason) > watchtower.MaxFlagReasonBytes {
		rec.Reason = rec.Reason[:watchtower.MaxFlagReasonBytes]
	}
	rec.Severity = watchtower.NormalizeFlagSeverity(req.Severity)
	rec.SuggestedAction = watchtower.NormalizeSuggestedAction(req.SuggestedAction)
	rec.FlaggedBy = "local"
	rec.CreatedAt = now.Format(time.RFC3339)
	rec.CreatedAtUnix = now.Unix()

	hasExit, exitCode := 0, 0
	if rec.ExitCode != nil {
		hasExit = 1
		exitCode = *rec.ExitCode
	}
	beforeJSON := "[]"
	if len(rec.ContextBefore) > 0 {
		if b, err := json.Marshal(rec.ContextBefore); err == nil {
			beforeJSON = string(b)
		}
	}
	afterJSON := "[]"
	if len(rec.ContextAfter) > 0 {
		if b, err := json.Marshal(rec.ContextAfter); err == nil {
			afterJSON = string(b)
		}
	}
	_, err = s.store.db.ExecContext(r.Context(), `
		INSERT INTO watchtower_step_flags (`+localWTFlagColumns+`)
		VALUES (
			?, ?, ?, ?, ?, ?, ?, ?,
			?, ?, ?, ?, ?, ?, ?, ?,
			?, ?, ?, ?, ?, ?,
			?, ?, ?, ?, ?, ?, ?,
			?, ?, ?, ?,
			?, ?, ?, ?, ?, ?, ?,
			?, ?, ?, ?, ?, ?, ?,
			?, ?, ?, ?, ?,
			'', '', '',
			'', '', '', ''
		)`,
		rec.ID, rec.Status, rec.Severity, rec.SuggestedAction, rec.Reason, rec.FlaggedBy, rec.CreatedAt, rec.CreatedAtUnix,
		rec.RunID, rec.ShareID, rec.SessionID, rec.SessionTitle, rec.RunName, rec.RunPrompt, rec.RunOwner, rec.RunStatus,
		rec.Harness, rec.Model, rec.Repo, rec.GitBranch, rec.Hostname, rec.Workspace,
		rec.StepIndex, rec.TotalSteps, rec.StepKind, rec.EventKind, rec.EventID, rec.FrameSeq, rec.Branch,
		rec.StepURL, rec.StepTs, rec.StepStatus, rec.DurationMS,
		rec.WatchtowerEventType, rec.ToolName, rec.MCPServer, rec.Target, rec.Command, rec.Cwd, rec.Shell,
		hasExit, exitCode, rec.URL, rec.App, rec.WindowTitle, rec.ImageURL, rec.ThumbURL,
		rec.StepText, rec.StepArgs, rec.StepResult, beforeJSON, afterJSON)
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	rec.SuggestedRule = watchtower.SuggestRuleForFlag(rec)
	if eng := s.localCompiledWTEngine(r.Context()); eng != nil {
		rec.CurrentMatch = watchtower.EvaluateFlagCoverage(eng, rec)
	}
	writeJSON(w, http.StatusCreated, rec)
}

func (s *Server) handleLocalWTTestFlagRule(w http.ResponseWriter, r *http.Request) {
	if !s.checkLocalWTMutation(w, r, false) {
		return
	}
	flag, err := s.store.getLocalWTFlag(r.Context(), strings.TrimSpace(r.PathValue("id")))
	if err != nil {
		writeJSONErr(w, http.StatusNotFound, "flagged step not found")
		return
	}
	var req watchtower.BlockFlagRuleRequest
	if err := readLocalJSON(r, 32*1024, &req); err != nil {
		writeJSONErr(w, http.StatusBadRequest, err.Error())
		return
	}
	bundle, _ := s.store.WatchtowerConfig(r.Context())
	if _, _, _, _, _, _, err := watchtower.AppendRuleToBundle(bundle, req); err != nil {
		writeJSONErr(w, http.StatusBadRequest, err.Error())
		return
	}
	isolated := watchtower.DefaultOffBundle("local")
	src, cfgFile, _, _, _, updatedYAML, err := watchtower.AppendRuleToBundle(isolated, req)
	if err != nil {
		writeJSONErr(w, http.StatusBadRequest, err.Error())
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
		writeJSONErr(w, http.StatusBadRequest, err.Error())
		return
	}
	match := watchtower.EvaluateFlagCoverage(eng, flag)
	writeJSON(w, http.StatusOK, map[string]any{
		"valid":   true,
		"matched": match != nil && match.Matched,
		"match":   match,
	})
}

func (s *Server) handleLocalWTBlockFlag(w http.ResponseWriter, r *http.Request) {
	if !s.checkLocalWTMutation(w, r, true) {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if _, err := s.store.getLocalWTFlag(r.Context(), id); err != nil {
		writeJSONErr(w, http.StatusNotFound, "flagged step not found")
		return
	}
	var req watchtower.BlockFlagRuleRequest
	if err := readLocalJSON(r, 32*1024, &req); err != nil {
		writeJSONErr(w, http.StatusBadRequest, err.Error())
		return
	}
	bundle, err := s.store.WatchtowerConfig(r.Context())
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	src, cfgFile, kind, ruleID, action, updatedYAML, err := watchtower.AppendRuleToBundle(bundle, req)
	if err != nil {
		writeJSONErr(w, http.StatusBadRequest, err.Error())
		return
	}
	ts := time.Now().UTC().Format(time.RFC3339)
	if src == watchtower.SourcePolicy {
		_, err = s.store.db.ExecContext(r.Context(), `
			INSERT INTO watchtower_config (id, policy_preset, policy_yaml, policy_updated_at, network_preset, version, updated_at)
			VALUES (1, 'custom', ?, ?, 'off', 1, ?)
			ON CONFLICT(id) DO UPDATE SET
				policy_preset = 'custom',
				policy_yaml = excluded.policy_yaml,
				policy_updated_at = excluded.policy_updated_at,
				version = watchtower_config.version + 1,
				updated_at = excluded.updated_at`, updatedYAML, ts, ts)
	} else {
		offPol, _ := watchtower.PolicyPresetYAML(watchtower.PresetOff)
		_, _ = s.store.db.ExecContext(r.Context(), `
			INSERT INTO watchtower_config (id, policy_preset, policy_yaml, network_preset, version, updated_at)
			VALUES (1, 'off', ?, 'custom', 1, ?)
			ON CONFLICT(id) DO UPDATE SET network_preset = 'custom', version = watchtower_config.version + 1, updated_at = excluded.updated_at`, offPol, ts)
		_, err = s.store.db.ExecContext(r.Context(), `
			INSERT INTO watchtower_network_files (name, kind, content, version, updated_at)
			VALUES (?, ?, ?, 1, ?)
			ON CONFLICT(name) DO UPDATE SET kind = excluded.kind, content = excluded.content, version = watchtower_network_files.version + 1, updated_at = excluded.updated_at`,
			cfgFile, kind, updatedYAML, ts)
	}
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	note := strings.TrimSpace(req.ResolutionNote)
	if note == "" {
		note = fmt.Sprintf("Added %s rule %s to %s", strings.ToUpper(action), ruleID, cfgFile)
	}
	_, err = s.store.db.ExecContext(r.Context(), `
		UPDATE watchtower_step_flags
		SET status = 'blocked', resolved_by = 'local', resolved_at = ?, resolution_note = ?,
		    created_rule_source = ?, created_config_file = ?, created_rule_id = ?, created_rule_action = ?
		WHERE id = ?`, ts, note, src, cfgFile, ruleID, action, id)
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	nextBundle, _ := s.store.WatchtowerConfig(r.Context())
	updatedFlag, _ := s.store.getLocalWTFlag(r.Context(), id)
	eng := watchtower.NewEngine()
	if eng.CompileBundle(nextBundle) == nil {
		updatedFlag.CurrentMatch = watchtower.EvaluateFlagCoverage(eng, updatedFlag)
	}
	w.Header().Set("ETag", nextBundle.ETag)
	writeJSON(w, http.StatusOK, map[string]any{
		"flag":   updatedFlag,
		"config": wrapLocalWTConfig(nextBundle),
	})
}

func (s *Server) handleLocalWTResolveFlag(w http.ResponseWriter, r *http.Request) {
	if !s.checkLocalWTMutation(w, r, true) {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	var req struct {
		Status         string `json:"status"`
		ResolutionNote string `json:"resolution_note"`
	}
	if err := readLocalJSON(r, 8192, &req); err != nil {
		writeJSONErr(w, http.StatusBadRequest, err.Error())
		return
	}
	st := strings.ToLower(strings.TrimSpace(req.Status))
	if st != watchtower.FlagStatusDismissed && st != watchtower.FlagStatusOpen {
		writeJSONErr(w, http.StatusBadRequest, "status must be 'dismissed' or 'open'")
		return
	}
	ts := time.Now().UTC().Format(time.RFC3339)
	resBy, resAt, resNote := "local", ts, strings.TrimSpace(req.ResolutionNote)
	if st == watchtower.FlagStatusOpen {
		resBy, resAt, resNote = "", "", ""
	}
	res, err := s.store.db.ExecContext(r.Context(), `
		UPDATE watchtower_step_flags
		SET status = ?, resolved_by = ?, resolved_at = ?, resolution_note = ?,
		    created_rule_source = CASE WHEN ? = 'open' THEN '' ELSE created_rule_source END,
		    created_config_file = CASE WHEN ? = 'open' THEN '' ELSE created_config_file END,
		    created_rule_id = CASE WHEN ? = 'open' THEN '' ELSE created_rule_id END,
		    created_rule_action = CASE WHEN ? = 'open' THEN '' ELSE created_rule_action END
		WHERE id = ?`, st, resBy, resAt, resNote, st, st, st, st, id)
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeJSONErr(w, http.StatusNotFound, "flagged step not found")
		return
	}
	updated, _ := s.store.getLocalWTFlag(r.Context(), id)
	if eng := s.localCompiledWTEngine(r.Context()); eng != nil {
		updated.CurrentMatch = watchtower.EvaluateFlagCoverage(eng, updated)
	}
	writeJSON(w, http.StatusOK, updated)
}
