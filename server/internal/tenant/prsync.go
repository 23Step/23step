package tenant

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// PRSyncPluginSpec describes one Session Marketplace plugin supported by PR Sync
// for deterministic links, commit trailers, and live 24px SVG status badges.
type PRSyncPluginSpec struct {
	ID                  string
	Name                string
	Label               string // SVG left-half label, e.g. "23step Aegis"
	ShortPrefix         string // URL prefix, e.g. "/a/"
	Trailer             string // Git commit trailer key, e.g. "23step-Aegis"
	DefaultAuto         bool   // Primary suite plugin (defaults to smart_auto on subscribe)
	EnterpriseOnly      bool
	EnterpriseAdminOnly bool
}

var allPRSyncPlugins = []PRSyncPluginSpec{
	{ID: PluginLastLook, Name: "LastLook", Label: "23step LastLook", ShortPrefix: "/c/", Trailer: "23step-LastLook", DefaultAuto: true},
	{ID: PluginDebtRadar, Name: "DebtRadar", Label: "23step DebtRadar", ShortPrefix: "/d/", Trailer: "23step-DebtRadar"},
	{ID: PluginPolygraph, Name: "Polygraph", Label: "23step Polygraph", ShortPrefix: "/p/", Trailer: "23step-Polygraph"},
	{ID: PluginSchemaWatch, Name: "SchemaWatch", Label: "23step SchemaWatch", ShortPrefix: "/w/", Trailer: "23step-SchemaWatch"},
	{ID: PluginStride, Name: "Stride", Label: "23step Stride", ShortPrefix: "/e/", Trailer: "23step-Stride"},
	{ID: PluginTestForge, Name: "TestForge", Label: "23step TestForge", ShortPrefix: "/f/", Trailer: "23step-TestForge"},
	{ID: PluginAegis, Name: "Aegis", Label: "23step Aegis", ShortPrefix: "/a/", Trailer: "23step-Aegis", DefaultAuto: true},
	{ID: PluginAttest, Name: "Attest", Label: "23step Attest", ShortPrefix: "/t/", Trailer: "23step-Attest", EnterpriseOnly: true},
	{ID: PluginShipLog, Name: "ShipLog", Label: "23step ShipLog", ShortPrefix: "/r/", Trailer: "23step-ShipLog", DefaultAuto: true},
	{ID: PluginGuideCraft, Name: "GuideCraft", Label: "23step GuideCraft", ShortPrefix: "/g/", Trailer: "23step-GuideCraft"},
	{ID: PluginLore, Name: "Lore", Label: "23step Lore", ShortPrefix: "/l/", Trailer: "23step-Lore"},
	{ID: PluginTechRadar, Name: "TechRadar", Label: "23step TechRadar", ShortPrefix: "/n/", Trailer: "23step-TechRadar"},
}

// AllPRSyncPlugins returns all session plugins supported by PR Sync in canonical order.
func AllPRSyncPlugins() []PRSyncPluginSpec {
	out := make([]PRSyncPluginSpec, len(allPRSyncPlugins))
	copy(out, allPRSyncPlugins)
	return out
}

// PRSyncPluginByID looks up PR Sync metadata for pluginID.
func PRSyncPluginByID(pluginID string) (PRSyncPluginSpec, bool) {
	want := strings.ToLower(strings.TrimSpace(pluginID))
	for _, sp := range allPRSyncPlugins {
		if sp.ID == want {
			return sp, true
		}
	}
	return PRSyncPluginSpec{}, false
}

// PRSyncConfig controls what the 23step agent notifier instructs coding agents
// to insert into git commit messages and pull/merge request descriptions.
type PRSyncConfig struct {
	IncludeCommits    bool            `json:"include_commits"`
	IncludePRs        bool            `json:"include_prs"`
	IncludeStepLink   bool            `json:"include_step_link"`
	IncludeLastLookBadge bool            `json:"include_lastlook_badge"`
	PluginBadges      map[string]bool `json:"plugin_badges,omitempty"`
	IncludePRPreviews bool            `json:"include_pr_previews"`
	PreviewHidePaths  bool            `json:"preview_hide_paths,omitempty"`
	PluginPreviews    map[string]bool `json:"plugin_previews,omitempty"`
}

// DefaultPRSyncConfig returns the default PR Sync configuration (everything on).
func DefaultPRSyncConfig() PRSyncConfig {
	return PRSyncConfig{
		IncludeCommits:    true,
		IncludePRs:        true,
		IncludeStepLink:   true,
		IncludeLastLookBadge: true,
		IncludePRPreviews: true,
	}
}

// ParsePRSyncConfig decodes PR Sync org configuration JSON, defaulting omitted
// core fields to true so newly enabled workspaces work out of the box.
func ParsePRSyncConfig(raw string) PRSyncConfig {
	out := DefaultPRSyncConfig()
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return out
	}
	var src struct {
		IncludeCommits       *bool           `json:"include_commits"`
		IncludePRs           *bool           `json:"include_prs"`
		IncludeStepLink      *bool           `json:"include_step_link"`
		IncludeLastLookBadge *bool           `json:"include_lastlook_badge"`
		LegacyCatchBadge     *bool           `json:"include_catch_badge"`
		PluginBadges         map[string]bool `json:"plugin_badges"`
		IncludePRPreviews    *bool           `json:"include_pr_previews"`
		PreviewHidePaths     *bool           `json:"preview_hide_paths"`
		PluginPreviews       map[string]bool `json:"plugin_previews"`
	}
	if json.Unmarshal([]byte(trimmed), &src) != nil {
		return out
	}
	if src.IncludeLastLookBadge == nil && src.LegacyCatchBadge != nil {
		src.IncludeLastLookBadge = src.LegacyCatchBadge
	}
	if src.IncludeCommits != nil {
		out.IncludeCommits = *src.IncludeCommits
	}
	if src.IncludePRs != nil {
		out.IncludePRs = *src.IncludePRs
	}
	if src.IncludeStepLink != nil {
		out.IncludeStepLink = *src.IncludeStepLink
	}
	if src.IncludeLastLookBadge != nil {
		out.IncludeLastLookBadge = *src.IncludeLastLookBadge
	}
	if src.IncludePRPreviews != nil {
		out.IncludePRPreviews = *src.IncludePRPreviews
	}
	if src.PreviewHidePaths != nil {
		out.PreviewHidePaths = *src.PreviewHidePaths
	}
	if len(src.PluginBadges) > 0 {
		clean := make(map[string]bool, len(src.PluginBadges))
		for k, v := range src.PluginBadges {
			if strings.EqualFold(strings.TrimSpace(k), "catch") {
				if _, exists := clean[PluginLastLook]; !exists {
					clean[PluginLastLook] = v
				}
				continue
			}
			if sp, ok := PRSyncPluginByID(k); ok {
				clean[sp.ID] = v
			}
		}
		if len(clean) > 0 {
			if v, ok := clean[PluginLastLook]; ok && src.IncludeLastLookBadge == nil {
				out.IncludeLastLookBadge = v
			}
			if src.IncludeLastLookBadge != nil {
				clean[PluginLastLook] = *src.IncludeLastLookBadge
			}
			out.PluginBadges = clean
		}
	}
	if len(src.PluginPreviews) > 0 {
		clean := make(map[string]bool, len(src.PluginPreviews))
		for k, v := range src.PluginPreviews {
			if strings.EqualFold(strings.TrimSpace(k), "catch") {
				if _, exists := clean[PluginLastLook]; !exists {
					clean[PluginLastLook] = v
				}
				continue
			}
			if sp, ok := PRSyncPluginByID(k); ok {
				clean[sp.ID] = v
			}
		}
		if len(clean) > 0 {
			out.PluginPreviews = clean
		}
	}
	return out
}

// PluginBadgePreference reports whether pluginID has an explicit admin toggle
// in PRSyncConfig. When explicit is false for a non-LastLook plugin, PR Sync
// automatically includes it whenever the plugin runs automatically (non-on_demand)
// or already has a document for the session.
func (c PRSyncConfig) PluginBadgePreference(pluginID string) (enabled bool, explicit bool) {
	pid := strings.ToLower(strings.TrimSpace(pluginID))
	if pid == PluginLastLook {
		return c.IncludeLastLookBadge, true
	}
	if c.PluginBadges != nil {
		if v, ok := c.PluginBadges[pid]; ok {
			return v, true
		}
	}
	return false, false
}

// SetPluginBadge sets an explicit toggle for pluginID in PRSyncConfig.
func (c *PRSyncConfig) SetPluginBadge(pluginID string, enabled bool) {
	if c == nil {
		return
	}
	sp, ok := PRSyncPluginByID(pluginID)
	if !ok {
		return
	}
	if sp.ID == PluginLastLook {
		c.IncludeLastLookBadge = enabled
	}
	if c.PluginBadges == nil {
		c.PluginBadges = map[string]bool{}
	}
	c.PluginBadges[sp.ID] = enabled
}

// PluginPreviewPreference reports whether pluginID has an explicit admin toggle
// for rich PR preview SVG cards. When explicit is false, PR Sync attaches the
// preview card automatically when IncludePRPreviews is enabled and the plugin
// runs automatically (or already has a document for the session).
func (c PRSyncConfig) PluginPreviewPreference(pluginID string) (enabled bool, explicit bool) {
	pid := strings.ToLower(strings.TrimSpace(pluginID))
	if c.PluginPreviews != nil {
		if v, ok := c.PluginPreviews[pid]; ok {
			return v, true
		}
	}
	return false, false
}

// SetPluginPreview sets an explicit PR preview SVG toggle for pluginID in PRSyncConfig.
func (c *PRSyncConfig) SetPluginPreview(pluginID string, enabled bool) {
	if c == nil {
		return
	}
	sp, ok := PRSyncPluginByID(pluginID)
	if !ok {
		return
	}
	if c.PluginPreviews == nil {
		c.PluginPreviews = map[string]bool{}
	}
	c.PluginPreviews[sp.ID] = enabled
}

// Encode serializes PRSyncConfig into compact canonical JSON.
func (c PRSyncConfig) Encode() string {
	b, _ := json.Marshal(c)
	return string(b)
}

// Fingerprint returns a short deterministic digest of the active core toggles so
// changing PR Sync settings mid-session issues a fresh agent notification ID.
func (c PRSyncConfig) Fingerprint() string {
	var b strings.Builder
	flag := func(v bool) byte {
		if v {
			return '1'
		}
		return '0'
	}
	b.WriteByte(flag(c.IncludeCommits))
	b.WriteByte(flag(c.IncludePRs))
	b.WriteByte(flag(c.IncludeStepLink))
	b.WriteByte(flag(c.IncludeLastLookBadge))
	return b.String()
}

// AnyActive reports whether at least one target (commits or PRs) is enabled.
func (c PRSyncConfig) AnyActive() bool {
	return c.IncludeCommits || c.IncludePRs
}

// SetPluginConfigJSON saves plugin-specific configuration JSON on org_plugin_subscriptions.
// Only organization admins/owners may update org-wide plugin configuration.
func (d *DB) SetPluginConfigJSON(ctx context.Context, p Principal, pluginID, configJSON string) (PluginSubscription, error) {
	if !d.CanManageOrg(ctx, p.OrgID, p.Email) {
		return PluginSubscription{}, ErrForbidden
	}
	cur, err := d.GetPluginSubscription(ctx, p.OrgID, pluginID)
	if err != nil {
		return PluginSubscription{}, err
	}
	cur.ConfigJSON = strings.TrimSpace(configJSON)
	cur.ConfigJSONSet = true
	out, err := d.UpsertPluginSubscription(ctx, cur)
	if err != nil {
		return PluginSubscription{}, err
	}
	d.bumpPluginWriteSeq()
	_ = d.Audit(ctx, p, "plugin_config_update", strings.ToLower(strings.TrimSpace(pluginID)), p.OrgID, 0)
	return out, nil
}

// MemberPRSyncEnabled reports whether a member has personally enabled (or muted)
// PR Sync agent notifications in their user preferences (members.ui_prefs).
// Defaults to (true, false) when unset so org/team/squad policy governs.
func (d *DB) MemberPRSyncEnabled(ctx context.Context, orgID, email string) (enabled bool, explicit bool) {
	if d == nil || strings.TrimSpace(orgID) == "" || strings.TrimSpace(email) == "" {
		return true, false
	}
	raw, err := d.MemberUIPrefs(ctx, orgID, email)
	if err != nil || strings.TrimSpace(raw) == "" {
		return true, false
	}
	var parsed struct {
		PRSyncEnabled *bool `json:"prSyncEnabled"`
	}
	if json.Unmarshal([]byte(raw), &parsed) != nil || parsed.PRSyncEnabled == nil {
		return true, false
	}
	return *parsed.PRSyncEnabled, true
}

// SetMemberPRSyncEnabled updates the caller's personal PR Sync toggle inside
// members.ui_prefs without clobbering any other stored UI preferences.
func (d *DB) SetMemberPRSyncEnabled(ctx context.Context, p Principal, enabled bool) error {
	if d == nil || strings.TrimSpace(p.OrgID) == "" || strings.TrimSpace(p.Email) == "" {
		return ErrForbidden
	}
	existing, _ := d.MemberUIPrefs(ctx, p.OrgID, p.Email)
	m := make(map[string]any)
	if strings.TrimSpace(existing) != "" {
		_ = json.Unmarshal([]byte(existing), &m)
	}
	m["prSyncEnabled"] = enabled
	encoded, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return d.SetMemberUIPrefs(ctx, p, string(encoded))
}

// SetLastLookShareSecret configures the HMAC secret used to derive deterministic,
// unguessable 32-hex plugin share IDs for (orgID, pluginID, sessionID) tuples.
func (d *DB) SetLastLookShareSecret(secret []byte) {
	if d == nil {
		return
	}
	cp := make([]byte, len(secret))
	copy(cp, secret)
	d.lastlookShareSecret.Store(cp)
}

func (d *DB) lastlookShareKey() []byte {
	if d != nil {
		if v := d.lastlookShareSecret.Load(); v != nil {
			if b, ok := v.([]byte); ok && len(b) > 0 {
				return b
			}
		}
	}
	return []byte("step23-catch-share-default-v1")
}

func normalizeLastLookBaseSessionID(sessionID string) string {
	sid := strings.TrimSpace(sessionID)
	if idx := strings.Index(sid, "-bg-task-"); idx > 0 {
		sid = sid[:idx]
	}
	return sid
}

// DeterministicLastLookShareID derives a stable, unguessable 32-char lowercase hex
// LastLook share ID for (orgID, sessionID) so PR Sync can embed the final `/c/<id>`
// and `/c/<id>/badge.svg` URLs before LastLook synthesis has even started.
func (d *DB) DeterministicLastLookShareID(orgID, sessionID string) string {
	orgID = strings.TrimSpace(orgID)
	sid := normalizeLastLookBaseSessionID(sessionID)
	if orgID == "" || sid == "" {
		return ""
	}
	mac := hmac.New(sha256.New, d.lastlookShareKey())
	_, _ = mac.Write([]byte("step23-catch-share-v1\n"))
	_, _ = mac.Write([]byte(orgID))
	_, _ = mac.Write([]byte("\n"))
	_, _ = mac.Write([]byte(sid))
	sum := mac.Sum(nil)
	return hex.EncodeToString(sum[:16])
}

// DeterministicPluginShareID derives a stable, unguessable 32-char lowercase hex
// share ID for (orgID, pluginID, sessionID). For LastLook it delegates directly to
// DeterministicLastLookShareID so existing LastLook URLs remain identical.
func (d *DB) DeterministicPluginShareID(orgID, pluginID, sessionID string) string {
	pid := strings.ToLower(strings.TrimSpace(pluginID))
	if pid == PluginLastLook {
		return d.DeterministicLastLookShareID(orgID, sessionID)
	}
	if _, ok := PRSyncPluginByID(pid); !ok {
		return ""
	}
	orgID = strings.TrimSpace(orgID)
	sid := normalizeLastLookBaseSessionID(sessionID)
	if orgID == "" || sid == "" {
		return ""
	}
	mac := hmac.New(sha256.New, d.lastlookShareKey())
	_, _ = mac.Write([]byte("step23-plugin-share-v1\n"))
	_, _ = mac.Write([]byte(pid))
	_, _ = mac.Write([]byte("\n"))
	_, _ = mac.Write([]byte(orgID))
	_, _ = mac.Write([]byte("\n"))
	_, _ = mac.Write([]byte(sid))
	sum := mac.Sum(nil)
	return hex.EncodeToString(sum[:16])
}

// LastLookLink maps a deterministic LastLook share_id to its owning (org_id, session_id)
// before a plugin_lastlook_documents row exists.
type LastLookLink struct {
	ShareID   string
	OrgID     string
	SessionID string
	CreatedAt string
}

// PluginShareLink maps a deterministic plugin share_id to its owning
// (plugin_id, org_id, session_id) before a plugin document row exists.
type PluginShareLink struct {
	PluginID  string
	ShareID   string
	OrgID     string
	SessionID string
	CreatedAt string
}

// EnsureLastLookLink computes and idempotently records the deterministic LastLook
// share ID for (orgID, sessionID) in plugin_lastlook_links. If an existing LastLook
// document already has a share_id (e.g. legacy random ID), that share_id wins.
func (d *DB) EnsureLastLookLink(ctx context.Context, orgID, sessionID string) (string, error) {
	if d == nil {
		return "", ErrNotFound
	}
	orgID = strings.TrimSpace(orgID)
	sid := normalizeLastLookBaseSessionID(sessionID)
	if orgID == "" || sid == "" {
		return "", ErrInvalidName
	}

	var existingShareID string
	_ = d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		return qx.QueryRowContext(ctx, d.rebind(`SELECT share_id FROM plugin_lastlook_documents WHERE org_id = ? AND session_id = ? LIMIT 1`), orgID, sid).Scan(&existingShareID)
	})
	shareID := strings.TrimSpace(existingShareID)
	if shareID == "" {
		shareID = d.DeterministicLastLookShareID(orgID, sid)
	}
	if shareID == "" {
		return "", ErrInvalidName
	}
	now := time.Now().UTC().Format(time.RFC3339)
	err := d.execOrg(ctx, orgID, `
		INSERT INTO plugin_lastlook_links (share_id, org_id, session_id, created_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT (share_id) DO NOTHING`,
		shareID, orgID, sid, now,
	)
	return shareID, err
}

// LookupLastLookLink resolves a reserved deterministic LastLook share_id across orgs.
func (d *DB) LookupLastLookLink(ctx context.Context, shareID string) (LastLookLink, error) {
	if d == nil {
		return LastLookLink{}, ErrNotFound
	}
	shareID = strings.TrimSpace(shareID)
	if shareID == "" {
		return LastLookLink{}, ErrNotFound
	}
	var out LastLookLink
	err := d.execWorker(ctx, func(qx sqlExec) error {
		row := qx.QueryRowContext(ctx, d.rebind(`
			SELECT share_id, org_id, session_id, created_at
			FROM plugin_lastlook_links
			WHERE share_id = ?
			LIMIT 1`), shareID)
		err := row.Scan(&out.ShareID, &out.OrgID, &out.SessionID, &out.CreatedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	})
	return out, err
}

func pluginDocShareIDQuery(pluginID string) (query string, withPluginArg bool) {
	switch pluginID {
	case PluginLastLook:
		return `SELECT share_id FROM plugin_lastlook_documents WHERE org_id = ? AND session_id = ? LIMIT 1`, false
	case PluginDebtRadar:
		return `SELECT share_id FROM plugin_debtradar_documents WHERE org_id = ? AND session_id = ? LIMIT 1`, false
	case PluginPolygraph:
		return `SELECT share_id FROM plugin_polygraph_documents WHERE org_id = ? AND session_id = ? LIMIT 1`, false
	case PluginSchemaWatch:
		return `SELECT share_id FROM plugin_schemawatch_documents WHERE org_id = ? AND session_id = ? LIMIT 1`, false
	case PluginStride:
		return `SELECT share_id FROM plugin_stride_documents WHERE org_id = ? AND session_id = ? LIMIT 1`, false
	case PluginTestForge:
		return `SELECT share_id FROM plugin_testforge_documents WHERE org_id = ? AND session_id = ? LIMIT 1`, false
	case PluginAegis, PluginAttest:
		return `SELECT share_id FROM plugin_audit_documents WHERE org_id = ? AND plugin_id = ? AND session_id = ? LIMIT 1`, true
	case PluginShipLog:
		return `SELECT share_id FROM plugin_shiplog_documents WHERE org_id = ? AND session_id = ? LIMIT 1`, false
	case PluginGuideCraft:
		return `SELECT share_id FROM plugin_guidecraft_documents WHERE org_id = ? AND session_id = ? LIMIT 1`, false
	case PluginLore:
		return `SELECT share_id FROM plugin_lore_syncs WHERE org_id = ? AND session_id = ? LIMIT 1`, false
	case PluginTechRadar:
		return `SELECT share_id FROM plugin_techradar_sweeps WHERE org_id = ? AND session_id = ? LIMIT 1`, false
	default:
		return "", false
	}
}

// EnsurePluginLink computes and idempotently records a deterministic share_id
// for (orgID, pluginID, sessionID). Existing document share_ids win so older
// random links are preserved.
func (d *DB) EnsurePluginLink(ctx context.Context, orgID, pluginID, sessionID string) (string, error) {
	if d == nil {
		return "", ErrNotFound
	}
	pid := strings.ToLower(strings.TrimSpace(pluginID))
	if pid == PluginLastLook {
		return d.EnsureLastLookLink(ctx, orgID, sessionID)
	}
	if _, ok := PRSyncPluginByID(pid); !ok {
		return "", ErrInvalidName
	}
	orgID = strings.TrimSpace(orgID)
	sid := normalizeLastLookBaseSessionID(sessionID)
	if orgID == "" || sid == "" {
		return "", ErrInvalidName
	}

	var existingShareID string
	if q, withPid := pluginDocShareIDQuery(pid); q != "" {
		_ = d.queryOrg(ctx, orgID, func(qx sqlExec) error {
			if withPid {
				return qx.QueryRowContext(ctx, d.rebind(q), orgID, pid, sid).Scan(&existingShareID)
			}
			return qx.QueryRowContext(ctx, d.rebind(q), orgID, sid).Scan(&existingShareID)
		})
	}
	shareID := strings.TrimSpace(existingShareID)
	if shareID == "" {
		shareID = d.DeterministicPluginShareID(orgID, pid, sid)
	}
	if shareID == "" {
		return "", ErrInvalidName
	}
	now := time.Now().UTC().Format(time.RFC3339)
	err := d.execOrg(ctx, orgID, `
		INSERT INTO plugin_share_links (plugin_id, share_id, org_id, session_id, created_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (plugin_id, share_id) DO NOTHING`,
		pid, shareID, orgID, sid, now,
	)
	return shareID, err
}

// LookupPluginLink resolves a reserved deterministic plugin share_id across orgs.
func (d *DB) LookupPluginLink(ctx context.Context, pluginID, shareID string) (PluginShareLink, error) {
	if d == nil {
		return PluginShareLink{}, ErrNotFound
	}
	pid := strings.ToLower(strings.TrimSpace(pluginID))
	shareID = strings.TrimSpace(shareID)
	if pid == "" || shareID == "" {
		return PluginShareLink{}, ErrNotFound
	}
	if pid == PluginLastLook {
		cl, err := d.LookupLastLookLink(ctx, shareID)
		if err != nil {
			return PluginShareLink{}, err
		}
		return PluginShareLink{
			PluginID:  PluginLastLook,
			ShareID:   cl.ShareID,
			OrgID:     cl.OrgID,
			SessionID: cl.SessionID,
			CreatedAt: cl.CreatedAt,
		}, nil
	}
	var out PluginShareLink
	err := d.execWorker(ctx, func(qx sqlExec) error {
		row := qx.QueryRowContext(ctx, d.rebind(`
			SELECT plugin_id, share_id, org_id, session_id, created_at
			FROM plugin_share_links
			WHERE plugin_id = ? AND share_id = ?
			LIMIT 1`), pid, shareID)
		err := row.Scan(&out.PluginID, &out.ShareID, &out.OrgID, &out.SessionID, &out.CreatedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	})
	return out, err
}

// SessionHasPluginDoc reports whether a document row already exists for
// (orgID, pluginID, sessionID) in any status.
func (d *DB) SessionHasPluginDoc(ctx context.Context, orgID, pluginID, sessionID string) bool {
	if d == nil {
		return false
	}
	pid := strings.ToLower(strings.TrimSpace(pluginID))
	orgID = strings.TrimSpace(orgID)
	sid := normalizeLastLookBaseSessionID(sessionID)
	if orgID == "" || sid == "" {
		return false
	}
	q, withPid := pluginDocShareIDQuery(pid)
	if q == "" {
		return false
	}
	var dummy string
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		if withPid {
			return qx.QueryRowContext(ctx, d.rebind(q), orgID, pid, sid).Scan(&dummy)
		}
		return qx.QueryRowContext(ctx, d.rebind(q), orgID, sid).Scan(&dummy)
	})
	return err == nil
}

// LastLookBadgeMeta holds the minimal, non-PII status metadata needed to render
// GET /c/{id}/badge.svg without exposing prompts, diffs, repo names, or emails.
// ErrorMessage is used strictly for internal status classification (e.g. out of credits)
// and must never be rendered into SVG output.
type LastLookBadgeMeta struct {
	OrgID           string
	SessionID       string
	ShareID         string
	Status          string
	Verdict         string
	ErrorMessage    string
	SectionsJSON    string
	SessionRevision int
	UpdatedUnix     int64
	FoundDoc        bool
	FoundLink       bool
}

// PluginBadgeMeta holds the minimal, zero-PII status, numeric score, verdict,
// and count metadata needed to render live SVG badges for any session plugin.
// ErrorMessage is used strictly for internal status classification (e.g. out of credits)
// and must never be rendered into SVG output.
type PluginBadgeMeta struct {
	PluginID        string
	OrgID           string
	SessionID       string
	ShareID         string
	Status          string
	Verdict         string
	ErrorMessage    string
	Score           int
	ScoreSet        bool
	PrimaryCount    int
	SecondaryCount  int
	TertiaryCount   int
	SectionsJSON    string
	SessionRevision int
	UpdatedUnix     int64
	FoundDoc        bool
	FoundLink       bool
}

// GetLastLookDocumentForBadge looks up a LastLook document (or reserved deterministic
// LastLook link) by share_id or session_id for SVG badge rendering.
func (d *DB) GetLastLookDocumentForBadge(ctx context.Context, idOrShareID string) (LastLookBadgeMeta, error) {
	if d == nil {
		return LastLookBadgeMeta{}, ErrNotFound
	}
	id := strings.TrimSpace(idOrShareID)
	if id == "" {
		return LastLookBadgeMeta{}, ErrNotFound
	}
	var out LastLookBadgeMeta
	err := d.execWorker(ctx, func(qx sqlExec) error {
		row := qx.QueryRowContext(ctx, d.rebind(`
			SELECT org_id, session_id, share_id, status, verdict, error_message, sections_json, session_revision, updated_unix
			FROM plugin_lastlook_documents
			WHERE share_id = ? OR session_id = ?
			ORDER BY updated_unix DESC
			LIMIT 1`), id, id)
		err := row.Scan(
			&out.OrgID, &out.SessionID, &out.ShareID, &out.Status,
			&out.Verdict, &out.ErrorMessage, &out.SectionsJSON, &out.SessionRevision, &out.UpdatedUnix,
		)
		if err == nil {
			out.FoundDoc = true
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}

		// Fall back to reserved deterministic LastLook link before LastLook has run.
		var createdAt string
		lerr := qx.QueryRowContext(ctx, d.rebind(`
			SELECT share_id, org_id, session_id, created_at
			FROM plugin_lastlook_links
			WHERE share_id = ? OR session_id = ?
			LIMIT 1`), id, id).Scan(&out.ShareID, &out.OrgID, &out.SessionID, &createdAt)
		if errors.Is(lerr, sql.ErrNoRows) {
			return ErrNotFound
		}
		if lerr != nil {
			return lerr
		}
		out.FoundLink = true
		// Check once more if a LastLook doc now exists under the resolved (org_id, session_id).
		derr := qx.QueryRowContext(ctx, d.rebind(`
			SELECT status, verdict, error_message, sections_json, session_revision, updated_unix
			FROM plugin_lastlook_documents
			WHERE org_id = ? AND session_id = ?
			LIMIT 1`), out.OrgID, out.SessionID).Scan(
			&out.Status, &out.Verdict, &out.ErrorMessage, &out.SectionsJSON, &out.SessionRevision, &out.UpdatedUnix,
		)
		if derr == nil {
			out.FoundDoc = true
		}
		return nil
	})
	return out, err
}

// GetPluginBadgeMeta looks up non-PII status, score, verdict, and counts for
// any supported session plugin by share_id or session_id, falling back to its
// reserved deterministic link in plugin_share_links before synthesis finishes.
func (d *DB) GetPluginBadgeMeta(ctx context.Context, pluginID, idOrShareID string) (PluginBadgeMeta, error) {
	if d == nil {
		return PluginBadgeMeta{}, ErrNotFound
	}
	pid := strings.ToLower(strings.TrimSpace(pluginID))
	id := strings.TrimSpace(idOrShareID)
	if pid == "" || id == "" {
		return PluginBadgeMeta{}, ErrNotFound
	}
	if pid == PluginLastLook {
		cm, err := d.GetLastLookDocumentForBadge(ctx, id)
		if err != nil {
			return PluginBadgeMeta{}, err
		}
		return PluginBadgeMeta{
			PluginID:        PluginLastLook,
			OrgID:           cm.OrgID,
			SessionID:       cm.SessionID,
			ShareID:         cm.ShareID,
			Status:          cm.Status,
			Verdict:         cm.Verdict,
			ErrorMessage:    cm.ErrorMessage,
			SectionsJSON:    cm.SectionsJSON,
			SessionRevision: cm.SessionRevision,
			UpdatedUnix:     cm.UpdatedUnix,
			FoundDoc:        cm.FoundDoc,
			FoundLink:       cm.FoundLink,
		}, nil
	}
	if _, ok := PRSyncPluginByID(pid); !ok {
		return PluginBadgeMeta{}, ErrNotFound
	}

	var out PluginBadgeMeta
	out.PluginID = pid
	err := d.execWorker(ctx, func(qx sqlExec) error {
		found, qerr := d.scanPluginBadgeRow(ctx, qx, pid, "", "", id, &out)
		if qerr != nil {
			return qerr
		}
		if found {
			out.FoundDoc = true
			return nil
		}

		// Fall back to reserved deterministic link before plugin synthesis finishes.
		var createdAt string
		lerr := qx.QueryRowContext(ctx, d.rebind(`
			SELECT share_id, org_id, session_id, created_at
			FROM plugin_share_links
			WHERE plugin_id = ? AND (share_id = ? OR session_id = ?)
			LIMIT 1`), pid, id, id).Scan(&out.ShareID, &out.OrgID, &out.SessionID, &createdAt)
		if errors.Is(lerr, sql.ErrNoRows) {
			return ErrNotFound
		}
		if lerr != nil {
			return lerr
		}
		out.FoundLink = true
		// Re-check doc table by resolved (org_id, session_id) in case doc was created under a legacy share_id.
		found2, qerr2 := d.scanPluginBadgeRow(ctx, qx, pid, out.OrgID, out.SessionID, "", &out)
		if qerr2 == nil && found2 {
			out.FoundDoc = true
		}
		return nil
	})
	return out, err
}

func (d *DB) scanPluginBadgeRow(ctx context.Context, qx sqlExec, pid, orgID, sessionID, idOrShare string, out *PluginBadgeMeta) (bool, error) {
	byOrgSess := orgID != "" && sessionID != ""
	var row *sql.Row
	switch pid {
	case PluginDebtRadar:
		if byOrgSess {
			row = qx.QueryRowContext(ctx, d.rebind(`SELECT org_id, session_id, share_id, status, verdict, error_message, score, shortcut_count, unlogged_count, session_revision, updated_unix FROM plugin_debtradar_documents WHERE org_id = ? AND session_id = ? LIMIT 1`), orgID, sessionID)
		} else {
			row = qx.QueryRowContext(ctx, d.rebind(`SELECT org_id, session_id, share_id, status, verdict, error_message, score, shortcut_count, unlogged_count, session_revision, updated_unix FROM plugin_debtradar_documents WHERE share_id = ? OR session_id = ? ORDER BY updated_unix DESC LIMIT 1`), idOrShare, idOrShare)
		}
		err := row.Scan(&out.OrgID, &out.SessionID, &out.ShareID, &out.Status, &out.Verdict, &out.ErrorMessage, &out.Score, &out.PrimaryCount, &out.SecondaryCount, &out.SessionRevision, &out.UpdatedUnix)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err == nil {
			out.ScoreSet = out.Status == DebtRadarStatusReady
		}
		return err == nil, err

	case PluginPolygraph:
		if byOrgSess {
			row = qx.QueryRowContext(ctx, d.rebind(`SELECT org_id, session_id, share_id, status, verdict, error_message, score, anomaly_count, contradiction_count, tamper_count, session_revision, updated_unix FROM plugin_polygraph_documents WHERE org_id = ? AND session_id = ? LIMIT 1`), orgID, sessionID)
		} else {
			row = qx.QueryRowContext(ctx, d.rebind(`SELECT org_id, session_id, share_id, status, verdict, error_message, score, anomaly_count, contradiction_count, tamper_count, session_revision, updated_unix FROM plugin_polygraph_documents WHERE share_id = ? OR session_id = ? ORDER BY updated_unix DESC LIMIT 1`), idOrShare, idOrShare)
		}
		err := row.Scan(&out.OrgID, &out.SessionID, &out.ShareID, &out.Status, &out.Verdict, &out.ErrorMessage, &out.Score, &out.PrimaryCount, &out.SecondaryCount, &out.TertiaryCount, &out.SessionRevision, &out.UpdatedUnix)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err == nil {
			out.ScoreSet = out.Status == PolygraphStatusReady
		}
		return err == nil, err

	case PluginSchemaWatch:
		if byOrgSess {
			row = qx.QueryRowContext(ctx, d.rebind(`SELECT org_id, session_id, share_id, status, verdict, error_message, score, breaking_count, migration_count, drift_count, session_revision, updated_unix FROM plugin_schemawatch_documents WHERE org_id = ? AND session_id = ? LIMIT 1`), orgID, sessionID)
		} else {
			row = qx.QueryRowContext(ctx, d.rebind(`SELECT org_id, session_id, share_id, status, verdict, error_message, score, breaking_count, migration_count, drift_count, session_revision, updated_unix FROM plugin_schemawatch_documents WHERE share_id = ? OR session_id = ? ORDER BY updated_unix DESC LIMIT 1`), idOrShare, idOrShare)
		}
		err := row.Scan(&out.OrgID, &out.SessionID, &out.ShareID, &out.Status, &out.Verdict, &out.ErrorMessage, &out.Score, &out.PrimaryCount, &out.SecondaryCount, &out.TertiaryCount, &out.SessionRevision, &out.UpdatedUnix)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err == nil {
			out.ScoreSet = out.Status == SchemaWatchStatusReady
		}
		return err == nil, err

	case PluginStride:
		if byOrgSess {
			row = qx.QueryRowContext(ctx, d.rebind(`SELECT org_id, session_id, share_id, status, verdict, error_message, score, avoidable_calls, recoverable_seconds, session_revision, updated_unix FROM plugin_stride_documents WHERE org_id = ? AND session_id = ? LIMIT 1`), orgID, sessionID)
		} else {
			row = qx.QueryRowContext(ctx, d.rebind(`SELECT org_id, session_id, share_id, status, verdict, error_message, score, avoidable_calls, recoverable_seconds, session_revision, updated_unix FROM plugin_stride_documents WHERE share_id = ? OR session_id = ? ORDER BY updated_unix DESC LIMIT 1`), idOrShare, idOrShare)
		}
		err := row.Scan(&out.OrgID, &out.SessionID, &out.ShareID, &out.Status, &out.Verdict, &out.ErrorMessage, &out.Score, &out.PrimaryCount, &out.SecondaryCount, &out.SessionRevision, &out.UpdatedUnix)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err == nil {
			out.ScoreSet = out.Status == StrideStatusReady
		}
		return err == nil, err

	case PluginTestForge:
		var e2eCnt, unitCnt, regCnt int
		if byOrgSess {
			row = qx.QueryRowContext(ctx, d.rebind(`SELECT org_id, session_id, share_id, status, verdict, error_message, score, e2e_count, unit_count, regression_count, session_revision, updated_unix FROM plugin_testforge_documents WHERE org_id = ? AND session_id = ? LIMIT 1`), orgID, sessionID)
		} else {
			row = qx.QueryRowContext(ctx, d.rebind(`SELECT org_id, session_id, share_id, status, verdict, error_message, score, e2e_count, unit_count, regression_count, session_revision, updated_unix FROM plugin_testforge_documents WHERE share_id = ? OR session_id = ? ORDER BY updated_unix DESC LIMIT 1`), idOrShare, idOrShare)
		}
		err := row.Scan(&out.OrgID, &out.SessionID, &out.ShareID, &out.Status, &out.Verdict, &out.ErrorMessage, &out.Score, &e2eCnt, &unitCnt, &regCnt, &out.SessionRevision, &out.UpdatedUnix)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err == nil {
			out.PrimaryCount = e2eCnt + unitCnt + regCnt
			out.ScoreSet = out.Status == TestForgeStatusReady
		}
		return err == nil, err

	case PluginAegis, PluginAttest:
		if byOrgSess {
			row = qx.QueryRowContext(ctx, d.rebind(`SELECT org_id, session_id, share_id, status, verdict, error_message, score, session_revision, updated_unix FROM plugin_audit_documents WHERE org_id = ? AND plugin_id = ? AND session_id = ? LIMIT 1`), orgID, pid, sessionID)
		} else {
			row = qx.QueryRowContext(ctx, d.rebind(`SELECT org_id, session_id, share_id, status, verdict, error_message, score, session_revision, updated_unix FROM plugin_audit_documents WHERE plugin_id = ? AND (share_id = ? OR session_id = ?) ORDER BY updated_unix DESC LIMIT 1`), pid, idOrShare, idOrShare)
		}
		err := row.Scan(&out.OrgID, &out.SessionID, &out.ShareID, &out.Status, &out.Verdict, &out.ErrorMessage, &out.Score, &out.SessionRevision, &out.UpdatedUnix)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err == nil {
			out.ScoreSet = out.Status == LastLookStatusReady
		}
		return err == nil, err

	case PluginShipLog:
		if byOrgSess {
			row = qx.QueryRowContext(ctx, d.rebind(`SELECT org_id, session_id, share_id, status, change_kind, error_message, highlight_count, breaking_count, session_revision, updated_unix FROM plugin_shiplog_documents WHERE org_id = ? AND session_id = ? LIMIT 1`), orgID, sessionID)
		} else {
			row = qx.QueryRowContext(ctx, d.rebind(`SELECT org_id, session_id, share_id, status, change_kind, error_message, highlight_count, breaking_count, session_revision, updated_unix FROM plugin_shiplog_documents WHERE share_id = ? OR session_id = ? ORDER BY updated_unix DESC LIMIT 1`), idOrShare, idOrShare)
		}
		err := row.Scan(&out.OrgID, &out.SessionID, &out.ShareID, &out.Status, &out.Verdict, &out.ErrorMessage, &out.PrimaryCount, &out.SecondaryCount, &out.SessionRevision, &out.UpdatedUnix)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return err == nil, err

	case PluginGuideCraft:
		if byOrgSess {
			row = qx.QueryRowContext(ctx, d.rebind(`SELECT org_id, session_id, share_id, status, verdict, error_message, readiness_score, guide_step_count, session_revision, updated_unix FROM plugin_guidecraft_documents WHERE org_id = ? AND session_id = ? LIMIT 1`), orgID, sessionID)
		} else {
			row = qx.QueryRowContext(ctx, d.rebind(`SELECT org_id, session_id, share_id, status, verdict, error_message, readiness_score, guide_step_count, session_revision, updated_unix FROM plugin_guidecraft_documents WHERE share_id = ? OR session_id = ? ORDER BY updated_unix DESC LIMIT 1`), idOrShare, idOrShare)
		}
		err := row.Scan(&out.OrgID, &out.SessionID, &out.ShareID, &out.Status, &out.Verdict, &out.ErrorMessage, &out.Score, &out.PrimaryCount, &out.SessionRevision, &out.UpdatedUnix)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err == nil {
			out.ScoreSet = out.Status == GuideCraftStatusReady
		}
		return err == nil, err

	case PluginLore:
		if byOrgSess {
			row = qx.QueryRowContext(ctx, d.rebind(`SELECT org_id, session_id, share_id, status, error_message, pages_created, pages_updated, session_revision, updated_unix FROM plugin_lore_syncs WHERE org_id = ? AND session_id = ? LIMIT 1`), orgID, sessionID)
		} else {
			row = qx.QueryRowContext(ctx, d.rebind(`SELECT org_id, session_id, share_id, status, error_message, pages_created, pages_updated, session_revision, updated_unix FROM plugin_lore_syncs WHERE share_id = ? OR session_id = ? ORDER BY updated_unix DESC LIMIT 1`), idOrShare, idOrShare)
		}
		err := row.Scan(&out.OrgID, &out.SessionID, &out.ShareID, &out.Status, &out.ErrorMessage, &out.PrimaryCount, &out.SecondaryCount, &out.SessionRevision, &out.UpdatedUnix)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return err == nil, err

	case PluginTechRadar:
		var blipsCreated, blipsUpdated int
		if byOrgSess {
			row = qx.QueryRowContext(ctx, d.rebind(`SELECT org_id, session_id, share_id, status, error_message, blips_created, blips_updated, blips_moved, migrations_count, session_revision, updated_unix FROM plugin_techradar_sweeps WHERE org_id = ? AND session_id = ? LIMIT 1`), orgID, sessionID)
		} else {
			row = qx.QueryRowContext(ctx, d.rebind(`SELECT org_id, session_id, share_id, status, error_message, blips_created, blips_updated, blips_moved, migrations_count, session_revision, updated_unix FROM plugin_techradar_sweeps WHERE share_id = ? OR session_id = ? ORDER BY updated_unix DESC LIMIT 1`), idOrShare, idOrShare)
		}
		err := row.Scan(&out.OrgID, &out.SessionID, &out.ShareID, &out.Status, &out.ErrorMessage, &blipsCreated, &blipsUpdated, &out.TertiaryCount, &out.SecondaryCount, &out.SessionRevision, &out.UpdatedUnix)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err == nil {
			out.PrimaryCount = blipsCreated + blipsUpdated
		}
		return err == nil, err
	}
	return false, nil
}

// PluginPreviewMeta holds structured document metadata and sections JSON for
// rendering rich live PR preview SVG cards across all 12 session plugins.
type PluginPreviewMeta struct {
	PluginID        string
	OrgID           string
	SessionID       string
	ShareID         string
	Status          string
	Title           string
	Subtitle        string
	Verdict         string
	Score           int
	ScoreSet        bool
	RunCount        int
	StepCount       int
	ScreenshotCount int
	PrimaryCount    int
	SecondaryCount  int
	TertiaryCount   int
	ExtraCount      int
	Summary         string
	SectionsJSON    string
	ErrorMessage    string
	SessionRevision int
	UpdatedUnix     int64
	FoundDoc        bool
	FoundLink       bool
}

// GetPluginPreviewMeta looks up structured document metadata for any supported
// session plugin by share_id or session_id, falling back to reserved links in
// plugin_lastlook_links / plugin_share_links before synthesis completes.
func (d *DB) GetPluginPreviewMeta(ctx context.Context, pluginID, idOrShareID string) (PluginPreviewMeta, error) {
	if d == nil {
		return PluginPreviewMeta{}, ErrNotFound
	}
	pid := strings.ToLower(strings.TrimSpace(pluginID))
	id := strings.TrimSpace(idOrShareID)
	if pid == "" || id == "" {
		return PluginPreviewMeta{}, ErrNotFound
	}
	if _, ok := PRSyncPluginByID(pid); !ok {
		return PluginPreviewMeta{}, ErrNotFound
	}

	var out PluginPreviewMeta
	out.PluginID = pid
	err := d.execWorker(ctx, func(qx sqlExec) error {
		found, qerr := d.scanPluginPreviewRow(ctx, qx, pid, "", "", id, &out)
		if qerr != nil {
			return qerr
		}
		if found {
			out.FoundDoc = true
			return nil
		}

		// Fall back to reserved deterministic link before plugin synthesis finishes.
		var createdAt string
		var lerr error
		if pid == PluginLastLook {
			lerr = qx.QueryRowContext(ctx, d.rebind(`
				SELECT share_id, org_id, session_id, created_at
				FROM plugin_lastlook_links
				WHERE share_id = ? OR session_id = ?
				LIMIT 1`), id, id).Scan(&out.ShareID, &out.OrgID, &out.SessionID, &createdAt)
		} else {
			lerr = qx.QueryRowContext(ctx, d.rebind(`
				SELECT share_id, org_id, session_id, created_at
				FROM plugin_share_links
				WHERE plugin_id = ? AND (share_id = ? OR session_id = ?)
				LIMIT 1`), pid, id, id).Scan(&out.ShareID, &out.OrgID, &out.SessionID, &createdAt)
		}
		if errors.Is(lerr, sql.ErrNoRows) {
			return ErrNotFound
		}
		if lerr != nil {
			return lerr
		}
		out.FoundLink = true
		found2, qerr2 := d.scanPluginPreviewRow(ctx, qx, pid, out.OrgID, out.SessionID, "", &out)
		if qerr2 == nil && found2 {
			out.FoundDoc = true
		}
		return nil
	})
	return out, err
}

// GetPluginPreviewMetaForSession looks up structured plugin document metadata
// strictly scoped to (orgID, pluginID, sessionID) for rendering the unified
// single-SVG CodeStamp card (/s/{id}/codestamp.svg) without cross-org collisions.
func (d *DB) GetPluginPreviewMetaForSession(ctx context.Context, orgID, pluginID, sessionID string) (PluginPreviewMeta, bool, error) {
	if d == nil {
		return PluginPreviewMeta{}, false, ErrNotFound
	}
	orgID = strings.TrimSpace(orgID)
	pid := strings.ToLower(strings.TrimSpace(pluginID))
	sid := normalizeLastLookBaseSessionID(sessionID)
	if orgID == "" || pid == "" || sid == "" {
		return PluginPreviewMeta{}, false, nil
	}
	if _, ok := PRSyncPluginByID(pid); !ok {
		return PluginPreviewMeta{}, false, nil
	}
	var out PluginPreviewMeta
	out.PluginID = pid
	var found bool
	err := d.execWorker(ctx, func(qx sqlExec) error {
		var qerr error
		found, qerr = d.scanPluginPreviewRow(ctx, qx, pid, orgID, sid, "", &out)
		if qerr != nil {
			return qerr
		}
		if found {
			out.FoundDoc = true
		}
		return nil
	})
	return out, found, err
}

func (d *DB) scanPluginPreviewRow(ctx context.Context, qx sqlExec, pid, orgID, sessionID, idOrShare string, out *PluginPreviewMeta) (bool, error) {
	byOrgSess := orgID != "" && sessionID != ""
	var row *sql.Row
	switch pid {
	case PluginLastLook:
		if byOrgSess {
			row = qx.QueryRowContext(ctx, d.rebind(`SELECT org_id, session_id, share_id, status, title, verdict, run_count, step_count, screenshot_count, tldr, sections_json, error_message, session_revision, updated_unix FROM plugin_lastlook_documents WHERE org_id = ? AND session_id = ? LIMIT 1`), orgID, sessionID)
		} else {
			row = qx.QueryRowContext(ctx, d.rebind(`SELECT org_id, session_id, share_id, status, title, verdict, run_count, step_count, screenshot_count, tldr, sections_json, error_message, session_revision, updated_unix FROM plugin_lastlook_documents WHERE share_id = ? OR session_id = ? ORDER BY updated_unix DESC LIMIT 1`), idOrShare, idOrShare)
		}
		err := row.Scan(&out.OrgID, &out.SessionID, &out.ShareID, &out.Status, &out.Title, &out.Verdict, &out.RunCount, &out.StepCount, &out.ScreenshotCount, &out.Summary, &out.SectionsJSON, &out.ErrorMessage, &out.SessionRevision, &out.UpdatedUnix)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return err == nil, err

	case PluginDebtRadar:
		if byOrgSess {
			row = qx.QueryRowContext(ctx, d.rebind(`SELECT org_id, session_id, share_id, status, title, verdict, score, shortcut_count, unlogged_count, paydown_minutes, run_count, step_count, screenshot_count, tldr, sections_json, error_message, session_revision, updated_unix FROM plugin_debtradar_documents WHERE org_id = ? AND session_id = ? LIMIT 1`), orgID, sessionID)
		} else {
			row = qx.QueryRowContext(ctx, d.rebind(`SELECT org_id, session_id, share_id, status, title, verdict, score, shortcut_count, unlogged_count, paydown_minutes, run_count, step_count, screenshot_count, tldr, sections_json, error_message, session_revision, updated_unix FROM plugin_debtradar_documents WHERE share_id = ? OR session_id = ? ORDER BY updated_unix DESC LIMIT 1`), idOrShare, idOrShare)
		}
		err := row.Scan(&out.OrgID, &out.SessionID, &out.ShareID, &out.Status, &out.Title, &out.Verdict, &out.Score, &out.PrimaryCount, &out.SecondaryCount, &out.ExtraCount, &out.RunCount, &out.StepCount, &out.ScreenshotCount, &out.Summary, &out.SectionsJSON, &out.ErrorMessage, &out.SessionRevision, &out.UpdatedUnix)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err == nil {
			out.ScoreSet = out.Status == DebtRadarStatusReady
		}
		return err == nil, err

	case PluginPolygraph:
		if byOrgSess {
			row = qx.QueryRowContext(ctx, d.rebind(`SELECT org_id, session_id, share_id, status, title, verdict, score, anomaly_count, contradiction_count, tamper_count, run_count, step_count, screenshot_count, tldr, sections_json, error_message, session_revision, updated_unix FROM plugin_polygraph_documents WHERE org_id = ? AND session_id = ? LIMIT 1`), orgID, sessionID)
		} else {
			row = qx.QueryRowContext(ctx, d.rebind(`SELECT org_id, session_id, share_id, status, title, verdict, score, anomaly_count, contradiction_count, tamper_count, run_count, step_count, screenshot_count, tldr, sections_json, error_message, session_revision, updated_unix FROM plugin_polygraph_documents WHERE share_id = ? OR session_id = ? ORDER BY updated_unix DESC LIMIT 1`), idOrShare, idOrShare)
		}
		err := row.Scan(&out.OrgID, &out.SessionID, &out.ShareID, &out.Status, &out.Title, &out.Verdict, &out.Score, &out.PrimaryCount, &out.SecondaryCount, &out.TertiaryCount, &out.RunCount, &out.StepCount, &out.ScreenshotCount, &out.Summary, &out.SectionsJSON, &out.ErrorMessage, &out.SessionRevision, &out.UpdatedUnix)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err == nil {
			out.ScoreSet = out.Status == PolygraphStatusReady
		}
		return err == nil, err

	case PluginSchemaWatch:
		if byOrgSess {
			row = qx.QueryRowContext(ctx, d.rebind(`SELECT org_id, session_id, share_id, status, title, verdict, score, breaking_count, migration_count, drift_count, run_count, step_count, screenshot_count, tldr, sections_json, error_message, session_revision, updated_unix FROM plugin_schemawatch_documents WHERE org_id = ? AND session_id = ? LIMIT 1`), orgID, sessionID)
		} else {
			row = qx.QueryRowContext(ctx, d.rebind(`SELECT org_id, session_id, share_id, status, title, verdict, score, breaking_count, migration_count, drift_count, run_count, step_count, screenshot_count, tldr, sections_json, error_message, session_revision, updated_unix FROM plugin_schemawatch_documents WHERE share_id = ? OR session_id = ? ORDER BY updated_unix DESC LIMIT 1`), idOrShare, idOrShare)
		}
		err := row.Scan(&out.OrgID, &out.SessionID, &out.ShareID, &out.Status, &out.Title, &out.Verdict, &out.Score, &out.PrimaryCount, &out.SecondaryCount, &out.TertiaryCount, &out.RunCount, &out.StepCount, &out.ScreenshotCount, &out.Summary, &out.SectionsJSON, &out.ErrorMessage, &out.SessionRevision, &out.UpdatedUnix)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err == nil {
			out.ScoreSet = out.Status == SchemaWatchStatusReady
		}
		return err == nil, err

	case PluginStride:
		if byOrgSess {
			row = qx.QueryRowContext(ctx, d.rebind(`SELECT org_id, session_id, share_id, status, title, verdict, score, avoidable_calls, recoverable_seconds, run_count, step_count, screenshot_count, tldr, sections_json, error_message, session_revision, updated_unix FROM plugin_stride_documents WHERE org_id = ? AND session_id = ? LIMIT 1`), orgID, sessionID)
		} else {
			row = qx.QueryRowContext(ctx, d.rebind(`SELECT org_id, session_id, share_id, status, title, verdict, score, avoidable_calls, recoverable_seconds, run_count, step_count, screenshot_count, tldr, sections_json, error_message, session_revision, updated_unix FROM plugin_stride_documents WHERE share_id = ? OR session_id = ? ORDER BY updated_unix DESC LIMIT 1`), idOrShare, idOrShare)
		}
		err := row.Scan(&out.OrgID, &out.SessionID, &out.ShareID, &out.Status, &out.Title, &out.Verdict, &out.Score, &out.PrimaryCount, &out.SecondaryCount, &out.RunCount, &out.StepCount, &out.ScreenshotCount, &out.Summary, &out.SectionsJSON, &out.ErrorMessage, &out.SessionRevision, &out.UpdatedUnix)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err == nil {
			out.ScoreSet = out.Status == StrideStatusReady
		}
		return err == nil, err

	case PluginTestForge:
		if byOrgSess {
			row = qx.QueryRowContext(ctx, d.rebind(`SELECT org_id, session_id, share_id, status, title, verdict, score, e2e_count, unit_count, regression_count, run_count, step_count, screenshot_count, tldr, sections_json, error_message, session_revision, updated_unix FROM plugin_testforge_documents WHERE org_id = ? AND session_id = ? LIMIT 1`), orgID, sessionID)
		} else {
			row = qx.QueryRowContext(ctx, d.rebind(`SELECT org_id, session_id, share_id, status, title, verdict, score, e2e_count, unit_count, regression_count, run_count, step_count, screenshot_count, tldr, sections_json, error_message, session_revision, updated_unix FROM plugin_testforge_documents WHERE share_id = ? OR session_id = ? ORDER BY updated_unix DESC LIMIT 1`), idOrShare, idOrShare)
		}
		err := row.Scan(&out.OrgID, &out.SessionID, &out.ShareID, &out.Status, &out.Title, &out.Verdict, &out.Score, &out.PrimaryCount, &out.SecondaryCount, &out.TertiaryCount, &out.RunCount, &out.StepCount, &out.ScreenshotCount, &out.Summary, &out.SectionsJSON, &out.ErrorMessage, &out.SessionRevision, &out.UpdatedUnix)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err == nil {
			out.ScoreSet = out.Status == TestForgeStatusReady
		}
		return err == nil, err

	case PluginAegis, PluginAttest:
		if byOrgSess {
			row = qx.QueryRowContext(ctx, d.rebind(`SELECT org_id, session_id, share_id, status, title, verdict, score, run_count, step_count, screenshot_count, summary, sections_json, error_message, session_revision, updated_unix FROM plugin_audit_documents WHERE org_id = ? AND plugin_id = ? AND session_id = ? LIMIT 1`), orgID, pid, sessionID)
		} else {
			row = qx.QueryRowContext(ctx, d.rebind(`SELECT org_id, session_id, share_id, status, title, verdict, score, run_count, step_count, screenshot_count, summary, sections_json, error_message, session_revision, updated_unix FROM plugin_audit_documents WHERE plugin_id = ? AND (share_id = ? OR session_id = ?) ORDER BY updated_unix DESC LIMIT 1`), pid, idOrShare, idOrShare)
		}
		err := row.Scan(&out.OrgID, &out.SessionID, &out.ShareID, &out.Status, &out.Title, &out.Verdict, &out.Score, &out.RunCount, &out.StepCount, &out.ScreenshotCount, &out.Summary, &out.SectionsJSON, &out.ErrorMessage, &out.SessionRevision, &out.UpdatedUnix)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err == nil {
			out.ScoreSet = out.Status == LastLookStatusReady
		}
		return err == nil, err

	case PluginShipLog:
		if byOrgSess {
			row = qx.QueryRowContext(ctx, d.rebind(`SELECT org_id, session_id, share_id, status, title, release_headline, change_kind, highlight_count, breaking_count, run_count, step_count, screenshot_count, summary, sections_json, error_message, session_revision, updated_unix FROM plugin_shiplog_documents WHERE org_id = ? AND session_id = ? LIMIT 1`), orgID, sessionID)
		} else {
			row = qx.QueryRowContext(ctx, d.rebind(`SELECT org_id, session_id, share_id, status, title, release_headline, change_kind, highlight_count, breaking_count, run_count, step_count, screenshot_count, summary, sections_json, error_message, session_revision, updated_unix FROM plugin_shiplog_documents WHERE share_id = ? OR session_id = ? ORDER BY updated_unix DESC LIMIT 1`), idOrShare, idOrShare)
		}
		err := row.Scan(&out.OrgID, &out.SessionID, &out.ShareID, &out.Status, &out.Title, &out.Subtitle, &out.Verdict, &out.PrimaryCount, &out.SecondaryCount, &out.RunCount, &out.StepCount, &out.ScreenshotCount, &out.Summary, &out.SectionsJSON, &out.ErrorMessage, &out.SessionRevision, &out.UpdatedUnix)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return err == nil, err

	case PluginGuideCraft:
		if byOrgSess {
			row = qx.QueryRowContext(ctx, d.rebind(`SELECT org_id, session_id, share_id, status, title, audience, verdict, readiness_score, guide_step_count, run_count, step_count, screenshot_count, summary, sections_json, error_message, session_revision, updated_unix FROM plugin_guidecraft_documents WHERE org_id = ? AND session_id = ? LIMIT 1`), orgID, sessionID)
		} else {
			row = qx.QueryRowContext(ctx, d.rebind(`SELECT org_id, session_id, share_id, status, title, audience, verdict, readiness_score, guide_step_count, run_count, step_count, screenshot_count, summary, sections_json, error_message, session_revision, updated_unix FROM plugin_guidecraft_documents WHERE share_id = ? OR session_id = ? ORDER BY updated_unix DESC LIMIT 1`), idOrShare, idOrShare)
		}
		err := row.Scan(&out.OrgID, &out.SessionID, &out.ShareID, &out.Status, &out.Title, &out.Subtitle, &out.Verdict, &out.Score, &out.PrimaryCount, &out.RunCount, &out.StepCount, &out.ScreenshotCount, &out.Summary, &out.SectionsJSON, &out.ErrorMessage, &out.SessionRevision, &out.UpdatedUnix)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err == nil {
			out.ScoreSet = out.Status == GuideCraftStatusReady
		}
		return err == nil, err

	case PluginLore:
		if byOrgSess {
			row = qx.QueryRowContext(ctx, d.rebind(`SELECT org_id, session_id, share_id, status, title, pages_created, pages_updated, run_count, step_count, screenshot_count, summary, sync_json, error_message, session_revision, updated_unix FROM plugin_lore_syncs WHERE org_id = ? AND session_id = ? LIMIT 1`), orgID, sessionID)
		} else {
			row = qx.QueryRowContext(ctx, d.rebind(`SELECT org_id, session_id, share_id, status, title, pages_created, pages_updated, run_count, step_count, screenshot_count, summary, sync_json, error_message, session_revision, updated_unix FROM plugin_lore_syncs WHERE share_id = ? OR session_id = ? ORDER BY updated_unix DESC LIMIT 1`), idOrShare, idOrShare)
		}
		err := row.Scan(&out.OrgID, &out.SessionID, &out.ShareID, &out.Status, &out.Title, &out.PrimaryCount, &out.SecondaryCount, &out.RunCount, &out.StepCount, &out.ScreenshotCount, &out.Summary, &out.SectionsJSON, &out.ErrorMessage, &out.SessionRevision, &out.UpdatedUnix)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return err == nil, err

	case PluginTechRadar:
		var blipsCreated, blipsUpdated int
		if byOrgSess {
			row = qx.QueryRowContext(ctx, d.rebind(`SELECT org_id, session_id, share_id, status, title, blips_created, blips_updated, blips_moved, migrations_count, run_count, step_count, screenshot_count, summary, sweep_json, error_message, session_revision, updated_unix FROM plugin_techradar_sweeps WHERE org_id = ? AND session_id = ? LIMIT 1`), orgID, sessionID)
		} else {
			row = qx.QueryRowContext(ctx, d.rebind(`SELECT org_id, session_id, share_id, status, title, blips_created, blips_updated, blips_moved, migrations_count, run_count, step_count, screenshot_count, summary, sweep_json, error_message, session_revision, updated_unix FROM plugin_techradar_sweeps WHERE share_id = ? OR session_id = ? ORDER BY updated_unix DESC LIMIT 1`), idOrShare, idOrShare)
		}
		err := row.Scan(&out.OrgID, &out.SessionID, &out.ShareID, &out.Status, &out.Title, &blipsCreated, &blipsUpdated, &out.TertiaryCount, &out.SecondaryCount, &out.RunCount, &out.StepCount, &out.ScreenshotCount, &out.Summary, &out.SectionsJSON, &out.ErrorMessage, &out.SessionRevision, &out.UpdatedUnix)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err == nil {
			out.PrimaryCount = blipsCreated + blipsUpdated
		}
		return err == nil, err
	}
	return false, nil
}

// EffectivePRSyncForUser evaluates org/team/squad CodeStamp enablement, the org's
// PRSyncConfig, and the member's personal user-settings toggle in one helper.
func (d *DB) EffectivePRSyncForUser(ctx context.Context, orgID, email string, now time.Time) (enabled bool, cfg PRSyncConfig, reason string) {
	if d == nil || strings.TrimSpace(orgID) == "" {
		return false, DefaultPRSyncConfig(), "CodeStamp unavailable"
	}
	sub, err := d.GetPluginSubscription(ctx, orgID, PluginPRSync)
	if err != nil || !sub.Active(now) {
		return false, DefaultPRSyncConfig(), "CodeStamp is not enabled"
	}
	cfg = ParsePRSyncConfig(sub.ConfigJSON)
	ok, blockedReason := d.IsPluginEnabledForUser(ctx, orgID, PluginPRSync, email, now)
	if !ok {
		return false, cfg, blockedReason
	}
	if !cfg.AnyActive() {
		return false, cfg, "All CodeStamp targets are turned off"
	}
	if email != "" {
		if memberOn, _ := d.MemberPRSyncEnabled(ctx, orgID, email); !memberOn {
			return false, cfg, "Muted in your personal Settings"
		}
	}
	return true, cfg, ""
}

// PublicSessionPluginLinks returns a map of pluginID -> shareID for all public,
// ready plugin reports attached to (orgID, sessionID). Only explicitly public
// ready documents with a non-empty share_id are returned.
func (d *DB) PublicSessionPluginLinks(ctx context.Context, orgID, sessionID string) (map[string]string, error) {
	orgID = strings.TrimSpace(orgID)
	sessionID = strings.TrimSpace(sessionID)
	if d == nil || orgID == "" || sessionID == "" {
		return nil, nil
	}
	const q = `
		SELECT 'techradar', share_id FROM plugin_techradar_sweeps WHERE org_id = ? AND session_id = ? AND visibility = 'public' AND status = 'ready' AND share_id != ''
		UNION ALL
		SELECT 'lastlook', share_id FROM plugin_lastlook_documents WHERE org_id = ? AND session_id = ? AND visibility = 'public' AND status = 'ready' AND share_id != ''
		UNION ALL
		SELECT 'debtradar', share_id FROM plugin_debtradar_documents WHERE org_id = ? AND session_id = ? AND visibility = 'public' AND status = 'ready' AND share_id != ''
		UNION ALL
		SELECT 'aegis', share_id FROM plugin_audit_documents WHERE org_id = ? AND plugin_id = 'aegis' AND session_id = ? AND visibility = 'public' AND status = 'ready' AND share_id != ''
		UNION ALL
		SELECT 'attest', share_id FROM plugin_audit_documents WHERE org_id = ? AND plugin_id = 'attest' AND session_id = ? AND visibility = 'public' AND status = 'ready' AND share_id != ''
		UNION ALL
		SELECT 'stride', share_id FROM plugin_stride_documents WHERE org_id = ? AND session_id = ? AND visibility = 'public' AND status = 'ready' AND share_id != ''
		UNION ALL
		SELECT 'guidecraft', share_id FROM plugin_guidecraft_documents WHERE org_id = ? AND session_id = ? AND visibility = 'public' AND status = 'ready' AND share_id != ''
		UNION ALL
		SELECT 'lore', share_id FROM plugin_lore_syncs WHERE org_id = ? AND session_id = ? AND visibility = 'public' AND status = 'ready' AND share_id != ''
		UNION ALL
		SELECT 'shiplog', share_id FROM plugin_shiplog_documents WHERE org_id = ? AND session_id = ? AND visibility = 'public' AND status = 'ready' AND share_id != ''
		UNION ALL
		SELECT 'schemawatch', share_id FROM plugin_schemawatch_documents WHERE org_id = ? AND session_id = ? AND visibility = 'public' AND status = 'ready' AND share_id != ''
		UNION ALL
		SELECT 'testforge', share_id FROM plugin_testforge_documents WHERE org_id = ? AND session_id = ? AND visibility = 'public' AND status = 'ready' AND share_id != ''
		UNION ALL
		SELECT 'polygraph', share_id FROM plugin_polygraph_documents WHERE org_id = ? AND session_id = ? AND visibility = 'public' AND status = 'ready' AND share_id != ''
		UNION ALL
		SELECT 'skilled', share_id FROM plugin_skilled_documents WHERE org_id = ? AND session_id = ? AND visibility = 'public' AND status = 'ready' AND share_id != ''
	`
	args := []any{
		orgID, sessionID,
		orgID, sessionID,
		orgID, sessionID,
		orgID, sessionID,
		orgID, sessionID,
		orgID, sessionID,
		orgID, sessionID,
		orgID, sessionID,
		orgID, sessionID,
		orgID, sessionID,
		orgID, sessionID,
		orgID, sessionID,
		orgID, sessionID,
	}
	out := make(map[string]string)
	err := d.execWorker(ctx, func(qx sqlExec) error {
		rows, qerr := qx.QueryContext(ctx, d.rebind(q), args...)
		if qerr != nil {
			return qerr
		}
		defer rows.Close()
		for rows.Next() {
			var pid, sid string
			if serr := rows.Scan(&pid, &sid); serr != nil {
				return serr
			}
			pid = strings.TrimSpace(pid)
			sid = strings.TrimSpace(sid)
			if pid != "" && sid != "" {
				out[pid] = sid
			}
		}
		return rows.Err()
	})
	return out, err
}

// PublicSessionFirstStepShareID returns the share_id of the earliest public run
// belonging to (orgID, sessionID), or "" when none exists.
func (d *DB) PublicSessionFirstStepShareID(ctx context.Context, orgID, sessionID string) string {
	orgID = strings.TrimSpace(orgID)
	sessionID = strings.TrimSpace(sessionID)
	if d == nil || orgID == "" || sessionID == "" {
		return ""
	}
	var shareID string
	_ = d.execWorker(ctx, func(qx sqlExec) error {
		return qx.QueryRowContext(ctx, d.rebind(`
			SELECT share_id FROM runs
			WHERE org_id = ? AND session_id = ? AND visibility = 'public' AND share_id != ''
			ORDER BY created_unix ASC, id ASC
			LIMIT 1`), orgID, sessionID).Scan(&shareID)
	})
	return strings.TrimSpace(shareID)
}
