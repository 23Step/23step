package tenant

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/23Step/23step/cli/pkg/watchtower"
)

// ErrWatchtowerNotFound is returned when a requested Watchtower alert or file does not exist.
var ErrWatchtowerNotFound = errors.New("watchtower record not found")

// WatchtowerInventoryItem is a stored passive inventory entry for an org.
type WatchtowerInventoryItem struct {
	ID              string                        `json:"id"`
	OrgID           string                        `json:"org_id,omitempty"`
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
	FirstSeenUnix   int64                         `json:"first_seen_unix"`
	LastSeenAt      string                        `json:"last_seen_at"`
	LastSeenUnix    int64                         `json:"last_seen_unix"`
	LastRunID       string                        `json:"last_run_id,omitempty"`
	LastShareID     string                        `json:"last_share_id,omitempty"`
	LastStepURL     string                        `json:"last_step_url,omitempty"`
	LastUserEmail   string                        `json:"last_user_email,omitempty"`
	MetadataJSON    string                        `json:"metadata_json,omitempty"`
	Metadata        *watchtower.InventoryMetadata `json:"metadata,omitempty"`
	Posture         *watchtower.InventoryPosture  `json:"posture,omitempty"`
	Signals         []string                      `json:"signals,omitempty"`
}

// WatchtowerInventoryFilter narrows inventory queries.
type WatchtowerInventoryFilter struct {
	Kind        string
	Harness     string
	Repo        string
	Query       string
	DriftedOnly bool
	Limit       int
}

// WatchtowerAlertFilter narrows alert listing queries.
type WatchtowerAlertFilter struct {
	Status string
	Source string
	RuleID string
	Limit  int
}

func wtNewID(prefix string) string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return prefix + "_" + hex.EncodeToString(b[:])
}

func wtStepURL(shareID, eventID string) string {
	if shareID == "" {
		return ""
	}
	u := "/s/" + shareID
	if eventID != "" {
		u += "?event=" + eventID
	}
	return u
}

// WatchtowerConfigBundle returns the org's policy + modular network config files.
// Orgs without saved rows automatically receive the built-in "off" preset bundle.
func (d *DB) WatchtowerConfigBundle(ctx context.Context, orgID string) (watchtower.ConfigBundle, error) {
	def := watchtower.DefaultOffBundle(orgID)
	var (
		hasRow        bool
		policyPreset  string
		policyYAML    string
		policyUpdated string
		policyBy      string
		networkPreset string
		version       int64
		files         []watchtower.NetworkFileDoc
	)
	err := d.queryOrg(ctx, orgID, func(tx sqlExec) error {
		row := tx.QueryRowContext(ctx, d.rebind(`
			SELECT policy_preset, policy_yaml, policy_updated_at, policy_updated_by, network_preset, version
			FROM watchtower_org_configs
			WHERE org_id = ?`), orgID)
		if err := row.Scan(&policyPreset, &policyYAML, &policyUpdated, &policyBy, &networkPreset, &version); err != nil {
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		} else {
			hasRow = true
		}

		rows, err := tx.QueryContext(ctx, d.rebind(`
			SELECT name, kind, content, version, updated_at, updated_by
			FROM watchtower_network_files
			WHERE org_id = ?
			ORDER BY name ASC`), orgID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var f watchtower.NetworkFileDoc
			if err := rows.Scan(&f.Name, &f.Kind, &f.Content, &f.Version, &f.UpdatedAt, &f.UpdatedBy); err != nil {
				return err
			}
			files = append(files, f)
		}
		return rows.Err()
	})
	if err != nil {
		return watchtower.ConfigBundle{}, err
	}
	if !hasRow {
		if len(files) > 0 {
			def.NetworkFiles = mergeStandardNetworkFiles(def.NetworkFiles, files)
			def.ETag = watchtower.ComputeBundleETag(def.PolicyPreset, def.PolicyYAML, def.NetworkPreset, def.NetworkFiles)
		}
		return def, nil
	}
	if strings.TrimSpace(policyYAML) == "" {
		if presetRaw, err := watchtower.PolicyPresetYAML(policyPreset); err == nil {
			policyYAML = presetRaw
		} else {
			policyYAML = def.PolicyYAML
		}
	}
	if policyPreset == "" {
		policyPreset = watchtower.PresetOff
	}
	if networkPreset == "" {
		networkPreset = watchtower.PresetOff
	}
	baseNet, err := watchtower.NetworkPresetFiles(networkPreset)
	if err != nil {
		baseNet = def.NetworkFiles
	}
	mergedNet := mergeStandardNetworkFiles(baseNet, files)
	if version <= 0 {
		version = 1
	}
	b := watchtower.ConfigBundle{
		OrgID:         orgID,
		Version:       version,
		PolicyPreset:  policyPreset,
		PolicyYAML:    policyYAML,
		PolicyUpdated: policyUpdated,
		PolicyBy:      policyBy,
		NetworkPreset: networkPreset,
		NetworkFiles:  mergedNet,
		Presets:       watchtower.ListPresetInfos(),
		SyncedAt:      time.Now().UTC().Format(time.RFC3339),
	}
	b.ETag = watchtower.ComputeBundleETag(b.PolicyPreset, b.PolicyYAML, b.NetworkPreset, b.NetworkFiles)
	return b, nil
}

func mergeStandardNetworkFiles(defaults, saved []watchtower.NetworkFileDoc) []watchtower.NetworkFileDoc {
	byName := make(map[string]watchtower.NetworkFileDoc, len(defaults)+len(saved))
	for _, f := range defaults {
		byName[f.Name] = f
	}
	for _, f := range saved {
		byName[f.Name] = f
	}
	order := map[string]int{
		watchtower.NetworkFileDomains: 1,
		watchtower.NetworkFileMCP:     2,
		watchtower.NetworkFileDLP:     3,
		watchtower.NetworkFileTaint:   4,
	}
	out := make([]watchtower.NetworkFileDoc, 0, len(byName))
	for _, f := range byName {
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

// SaveWatchtowerPolicy validates and persists the org's Watchtower policy.yaml.
func (d *DB) SaveWatchtowerPolicy(ctx context.Context, p Principal, preset, policyYAML string) (watchtower.ConfigBundle, error) {
	parsed, err := watchtower.ParsePolicy(policyYAML)
	if err != nil {
		return watchtower.ConfigBundle{}, err
	}
	normPreset := watchtower.NormalizePreset(preset)
	if normPreset == "" {
		normPreset = parsed.Mode
	}
	if normPreset == "" {
		normPreset = watchtower.PresetCustom
	}
	now := time.Now().UTC()
	ts := now.Format(time.RFC3339)
	unix := now.Unix()

	err = d.queryOrg(ctx, p.OrgID, func(tx sqlExec) error {
		_, err := tx.ExecContext(ctx, d.rebind(`
			INSERT INTO watchtower_org_configs (
				org_id, policy_preset, policy_yaml, policy_updated_at, policy_updated_by,
				network_preset, version, updated_at, updated_unix
			) VALUES (?, ?, ?, ?, ?, 'off', 1, ?, ?)
			ON CONFLICT (org_id) DO UPDATE SET
				policy_preset = excluded.policy_preset,
				policy_yaml = excluded.policy_yaml,
				policy_updated_at = excluded.policy_updated_at,
				policy_updated_by = excluded.policy_updated_by,
				version = watchtower_org_configs.version + 1,
				updated_at = excluded.updated_at,
				updated_unix = excluded.updated_unix`),
			p.OrgID, normPreset, policyYAML, ts, p.Email, ts, unix)
		return err
	})
	if err != nil {
		return watchtower.ConfigBundle{}, err
	}
	d.Audit(ctx, p, "watchtower_save_policy", normPreset, "ok", len(policyYAML))
	return d.WatchtowerConfigBundle(ctx, p.OrgID)
}

// ApplyWatchtowerNetworkPreset replaces the standard modular network configs with the selected preset.
func (d *DB) ApplyWatchtowerNetworkPreset(ctx context.Context, p Principal, preset string) (watchtower.ConfigBundle, error) {
	norm := watchtower.NormalizePreset(preset)
	if norm == "" || norm == watchtower.PresetCustom {
		return watchtower.ConfigBundle{}, fmt.Errorf("invalid network preset %q", preset)
	}
	files, err := watchtower.NetworkPresetFiles(norm)
	if err != nil {
		return watchtower.ConfigBundle{}, err
	}
	offPol, _ := watchtower.PolicyPresetYAML(watchtower.PresetOff)
	now := time.Now().UTC()
	ts := now.Format(time.RFC3339)
	unix := now.Unix()

	err = d.queryOrg(ctx, p.OrgID, func(tx sqlExec) error {
		if _, err := tx.ExecContext(ctx, d.rebind(`
			INSERT INTO watchtower_org_configs (
				org_id, policy_preset, policy_yaml, network_preset, version, updated_at, updated_unix
			) VALUES (?, 'off', ?, ?, 1, ?, ?)
			ON CONFLICT (org_id) DO UPDATE SET
				network_preset = excluded.network_preset,
				version = watchtower_org_configs.version + 1,
				updated_at = excluded.updated_at,
				updated_unix = excluded.updated_unix`),
			p.OrgID, offPol, norm, ts, unix); err != nil {
			return err
		}
		for _, f := range files {
			if _, err := tx.ExecContext(ctx, d.rebind(`
				INSERT INTO watchtower_network_files (org_id, name, kind, content, version, updated_at, updated_by, updated_unix)
				VALUES (?, ?, ?, ?, 1, ?, ?, ?)
				ON CONFLICT (org_id, name) DO UPDATE SET
					kind = excluded.kind,
					content = excluded.content,
					version = watchtower_network_files.version + 1,
					updated_at = excluded.updated_at,
					updated_by = excluded.updated_by,
					updated_unix = excluded.updated_unix`),
				p.OrgID, f.Name, f.Kind, f.Content, ts, p.Email, unix); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return watchtower.ConfigBundle{}, err
	}
	d.Audit(ctx, p, "watchtower_apply_network_preset", norm, "ok", len(files))
	return d.WatchtowerConfigBundle(ctx, p.OrgID)
}

// SaveWatchtowerNetworkFile validates and saves one named network config file (separate from policy.yaml).
func (d *DB) SaveWatchtowerNetworkFile(ctx context.Context, p Principal, name, kind, content string) (watchtower.ConfigBundle, error) {
	resolvedKind, err := watchtower.ValidateNetworkFile(name, kind, content)
	if err != nil {
		return watchtower.ConfigBundle{}, err
	}
	offPol, _ := watchtower.PolicyPresetYAML(watchtower.PresetOff)
	now := time.Now().UTC()
	ts := now.Format(time.RFC3339)
	unix := now.Unix()

	err = d.queryOrg(ctx, p.OrgID, func(tx sqlExec) error {
		if _, err := tx.ExecContext(ctx, d.rebind(`
			INSERT INTO watchtower_org_configs (
				org_id, policy_preset, policy_yaml, network_preset, version, updated_at, updated_unix
			) VALUES (?, 'off', ?, 'custom', 1, ?, ?)
			ON CONFLICT (org_id) DO UPDATE SET
				network_preset = CASE WHEN watchtower_org_configs.network_preset = 'off' THEN 'custom' ELSE 'custom' END,
				version = watchtower_org_configs.version + 1,
				updated_at = excluded.updated_at,
				updated_unix = excluded.updated_unix`),
			p.OrgID, offPol, ts, unix); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, d.rebind(`
			INSERT INTO watchtower_network_files (org_id, name, kind, content, version, updated_at, updated_by, updated_unix)
			VALUES (?, ?, ?, ?, 1, ?, ?, ?)
			ON CONFLICT (org_id, name) DO UPDATE SET
				kind = excluded.kind,
				content = excluded.content,
				version = watchtower_network_files.version + 1,
				updated_at = excluded.updated_at,
				updated_by = excluded.updated_by,
				updated_unix = excluded.updated_unix`),
			p.OrgID, name, resolvedKind, content, ts, p.Email, unix)
		return err
	})
	if err != nil {
		return watchtower.ConfigBundle{}, err
	}
	d.Audit(ctx, p, "watchtower_save_network_file", name, "ok", len(content))
	return d.WatchtowerConfigBundle(ctx, p.OrgID)
}

// DeleteWatchtowerNetworkFile deletes a custom (non-standard) network config file.
func (d *DB) DeleteWatchtowerNetworkFile(ctx context.Context, p Principal, name string) (watchtower.ConfigBundle, error) {
	for _, std := range watchtower.StandardNetworkFiles {
		if name == std {
			return watchtower.ConfigBundle{}, fmt.Errorf("cannot delete built-in network config %q (disable it or apply the 'off' preset instead)", name)
		}
	}
	if !watchtower.IsValidNetworkFileName(name) {
		return watchtower.ConfigBundle{}, fmt.Errorf("invalid network config filename %q", name)
	}
	now := time.Now().UTC()
	err := d.queryOrg(ctx, p.OrgID, func(tx sqlExec) error {
		res, err := tx.ExecContext(ctx, d.rebind(`DELETE FROM watchtower_network_files WHERE org_id = ? AND name = ?`), p.OrgID, name)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrWatchtowerNotFound
		}
		_, err = tx.ExecContext(ctx, d.rebind(`
			UPDATE watchtower_org_configs SET version = version + 1, updated_at = ?, updated_unix = ? WHERE org_id = ?`),
			now.Format(time.RFC3339), now.Unix(), p.OrgID)
		return err
	})
	if err != nil {
		return watchtower.ConfigBundle{}, err
	}
	d.Audit(ctx, p, "watchtower_delete_network_file", name, "ok", 0)
	return d.WatchtowerConfigBundle(ctx, p.OrgID)
}

// UpsertWatchtowerInventory records passively observed MCP servers, tools, skills, rule files, and hooks.
// Returns (upsertedCount, schemaDriftCount, error).
func (d *DB) UpsertWatchtowerInventory(ctx context.Context, orgID, userEmail string, items []watchtower.InventoryReportItem) (int, int, error) {
	if len(items) == 0 || orgID == "" {
		return 0, 0, nil
	}
	if len(items) > 250 {
		items = items[:250]
	}
	now := time.Now().UTC()
	upserted := 0
	drifted := 0

	err := d.queryOrg(ctx, orgID, func(tx sqlExec) error {
		for _, rawItem := range items {
			it := watchtower.NormalizeInventoryScope(rawItem)
			kind := it.Kind
			switch kind {
			case watchtower.InvMCPServer, watchtower.InvMCPTool, watchtower.InvTool, watchtower.InvSkill, watchtower.InvRuleFile, watchtower.InvHook:
			default:
				continue
			}
			name := it.Name
			if name == "" {
				continue
			}
			srv := it.ServerName
			tsUnix := it.ObservedAtUnix
			if tsUnix <= 0 {
				tsUnix = now.Unix()
			} else if tsUnix > 1e12 {
				// Convert nanoseconds to seconds when passed from trace events.
				tsUnix = tsUnix / 1e9
			}
			tsStr := time.Unix(tsUnix, 0).UTC().Format(time.RFC3339)
			inc := it.CallIncrement
			if inc < 0 {
				inc = 0
			}

			var existingHash, existingMeta string
			_ = tx.QueryRowContext(ctx, d.rebind(`
				SELECT schema_hash, metadata_json FROM watchtower_inventory
				WHERE org_id = ? AND kind = ? AND server_name = ? AND name = ?`),
				orgID, kind, srv, name).Scan(&existingHash, &existingMeta)
			itemDrifted := it.SchemaHash != "" && existingHash != "" && existingHash != it.SchemaHash
			if itemDrifted {
				drifted++
			}
			meta := watchtower.MergeInventoryMetadata(existingMeta, it.MetadataJSON, it.Repo, it.Harness, it.Hostname, userEmail, itemDrifted)

			_, err := tx.ExecContext(ctx, d.rebind(`
				INSERT INTO watchtower_inventory (
					id, org_id, kind, name, server_name, source_path, endpoint,
					schema_hash, prev_schema_hash, hash_change_count,
					harness, repo, hostname, call_count,
					first_seen_at, first_seen_unix, last_seen_at, last_seen_unix,
					last_run_id, last_share_id, last_user_email, metadata_json
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?, '', 0, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT (org_id, kind, server_name, name) DO UPDATE SET
					source_path = CASE WHEN excluded.source_path <> '' THEN excluded.source_path ELSE watchtower_inventory.source_path END,
					endpoint = CASE WHEN excluded.endpoint <> '' THEN excluded.endpoint ELSE watchtower_inventory.endpoint END,
					prev_schema_hash = CASE
						WHEN excluded.schema_hash <> '' AND watchtower_inventory.schema_hash <> '' AND excluded.schema_hash <> watchtower_inventory.schema_hash
						THEN watchtower_inventory.schema_hash
						ELSE watchtower_inventory.prev_schema_hash END,
					hash_change_count = CASE
						WHEN excluded.schema_hash <> '' AND watchtower_inventory.schema_hash <> '' AND excluded.schema_hash <> watchtower_inventory.schema_hash
						THEN watchtower_inventory.hash_change_count + 1
						ELSE watchtower_inventory.hash_change_count END,
					schema_hash = CASE WHEN excluded.schema_hash <> '' THEN excluded.schema_hash ELSE watchtower_inventory.schema_hash END,
					harness = CASE WHEN excluded.harness <> '' THEN excluded.harness ELSE watchtower_inventory.harness END,
					repo = CASE WHEN excluded.repo <> '' THEN excluded.repo ELSE watchtower_inventory.repo END,
					hostname = CASE WHEN excluded.hostname <> '' THEN excluded.hostname ELSE watchtower_inventory.hostname END,
					call_count = watchtower_inventory.call_count + excluded.call_count,
					last_seen_at = excluded.last_seen_at,
					last_seen_unix = CASE WHEN excluded.last_seen_unix > watchtower_inventory.last_seen_unix THEN excluded.last_seen_unix ELSE watchtower_inventory.last_seen_unix END,
					last_run_id = CASE WHEN excluded.last_run_id <> '' THEN excluded.last_run_id ELSE watchtower_inventory.last_run_id END,
					last_share_id = CASE WHEN excluded.last_share_id <> '' THEN excluded.last_share_id ELSE watchtower_inventory.last_share_id END,
					last_user_email = CASE WHEN excluded.last_user_email <> '' THEN excluded.last_user_email ELSE watchtower_inventory.last_user_email END,
					metadata_json = excluded.metadata_json`),
				wtNewID("wti"), orgID, kind, name, srv,
				truncStr(it.SourcePath, 300), truncStr(it.Endpoint, 300),
				truncStr(it.SchemaHash, 128),
				truncStr(it.Harness, 64), truncStr(it.Repo, 200), truncStr(it.Hostname, 128),
				inc, tsStr, tsUnix, tsStr, tsUnix,
				truncStr(it.RunID, 128), truncStr(it.ShareID, 128), truncStr(userEmail, 200), meta)
			if err != nil {
				return err
			}
			upserted++
		}
		return nil
	})
	return upserted, drifted, err
}

// AcknowledgeWatchtowerInventoryDrift resets hash_change_count to 0 for an inventory item
// and records who reviewed the schema drift inside metadata_json.
func (d *DB) AcknowledgeWatchtowerInventoryDrift(ctx context.Context, p Principal, id string) (WatchtowerInventoryItem, error) {
	id = strings.TrimSpace(id)
	if id == "" || p.OrgID == "" {
		return WatchtowerInventoryItem{}, ErrWatchtowerNotFound
	}
	var updated WatchtowerInventoryItem
	err := d.queryOrg(ctx, p.OrgID, func(tx sqlExec) error {
		var existingMeta string
		row := tx.QueryRowContext(ctx, d.rebind(`
			SELECT id, kind, name, server_name, source_path, endpoint,
			       schema_hash, prev_schema_hash, hash_change_count,
			       harness, repo, hostname, call_count,
			       first_seen_at, first_seen_unix, last_seen_at, last_seen_unix,
			       last_run_id, last_share_id, last_user_email, metadata_json
			FROM watchtower_inventory
			WHERE org_id = ? AND id = ?`), p.OrgID, id)
		if err := row.Scan(
			&updated.ID, &updated.Kind, &updated.Name, &updated.ServerName, &updated.SourcePath, &updated.Endpoint,
			&updated.SchemaHash, &updated.PrevSchemaHash, &updated.HashChangeCount,
			&updated.Harness, &updated.Repo, &updated.Hostname, &updated.CallCount,
			&updated.FirstSeenAt, &updated.FirstSeenUnix, &updated.LastSeenAt, &updated.LastSeenUnix,
			&updated.LastRunID, &updated.LastShareID, &updated.LastUserEmail, &existingMeta,
		); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrWatchtowerNotFound
			}
			return err
		}
		nextMeta := watchtower.AcknowledgeDriftMetadata(existingMeta, p.Email, time.Now().UTC())
		if _, err := tx.ExecContext(ctx, d.rebind(`
			UPDATE watchtower_inventory
			SET hash_change_count = 0, metadata_json = ?
			WHERE org_id = ? AND id = ?`), nextMeta, p.OrgID, id); err != nil {
			return err
		}
		updated.HashChangeCount = 0
		updated.MetadataJSON = nextMeta
		metaParsed := watchtower.ParseInventoryMetadata(nextMeta)
		updated.Metadata = &metaParsed
		updated.LastStepURL = wtStepURL(updated.LastShareID, "")
		return nil
	})
	if err != nil {
		return WatchtowerInventoryItem{}, err
	}
	d.Audit(ctx, p, "watchtower_ack_inventory_drift", id, "ok", 0)
	return updated, nil
}

// ListWatchtowerInventory lists passively discovered items and per-kind counts.
func (d *DB) ListWatchtowerInventory(ctx context.Context, orgID string, f WatchtowerInventoryFilter) ([]WatchtowerInventoryItem, map[string]int64, error) {
	limit := f.Limit
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	counts := map[string]int64{
		watchtower.InvMCPServer: 0,
		watchtower.InvMCPTool:   0,
		watchtower.InvTool:      0,
		watchtower.InvSkill:     0,
		watchtower.InvRuleFile:  0,
		watchtower.InvHook:      0,
		"drifted":               0,
		"risk":                  0,
		"unlisted":              0,
	}
	items := make([]WatchtowerInventoryItem, 0, 32)
	pinnedServers := make(map[string]bool)
	err := d.queryOrg(ctx, orgID, func(tx sqlExec) error {
		cRows, err := tx.QueryContext(ctx, d.rebind(`
			SELECT kind, server_name, schema_hash, hash_change_count, metadata_json
			FROM watchtower_inventory
			WHERE org_id = ?`), orgID)
		if err != nil {
			return err
		}
		for cRows.Next() {
			var k, srv, sh, metaRaw string
			var hc int
			if err := cRows.Scan(&k, &srv, &sh, &hc, &metaRaw); err != nil {
				cRows.Close()
				return err
			}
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
		}
		cRows.Close()

		conds := []string{"org_id = ?"}
		args := []any{orgID}
		if f.Kind != "" && f.Kind != "all" {
			conds = append(conds, "kind = ?")
			args = append(args, strings.ToLower(strings.TrimSpace(f.Kind)))
		}
		if f.DriftedOnly {
			conds = append(conds, "hash_change_count > 0")
		}
		if f.Harness != "" {
			conds = append(conds, "(LOWER(harness) = ? OR LOWER(metadata_json) LIKE ?)")
			lh := strings.ToLower(strings.TrimSpace(f.Harness))
			args = append(args, lh, "%"+lh+"%")
		}
		if f.Repo != "" {
			conds = append(conds, "(LOWER(repo) LIKE ? OR LOWER(metadata_json) LIKE ?)")
			lr := "%" + strings.ToLower(strings.TrimSpace(f.Repo)) + "%"
			args = append(args, lr, lr)
		}
		if q := strings.ToLower(strings.TrimSpace(f.Query)); q != "" {
			conds = append(conds, "(LOWER(name) LIKE ? OR LOWER(server_name) LIKE ? OR LOWER(source_path) LIKE ? OR LOWER(repo) LIKE ? OR LOWER(endpoint) LIKE ?)")
			like := "%" + q + "%"
			args = append(args, like, like, like, like, like)
		}
		args = append(args, limit)
		rows, err := tx.QueryContext(ctx, d.rebind(`
			SELECT id, kind, name, server_name, source_path, endpoint,
			       schema_hash, prev_schema_hash, hash_change_count,
			       harness, repo, hostname, call_count,
			       first_seen_at, first_seen_unix, last_seen_at, last_seen_unix,
			       last_run_id, last_share_id, last_user_email, metadata_json
			FROM watchtower_inventory
			WHERE `+strings.Join(conds, " AND ")+`
			ORDER BY hash_change_count DESC, last_seen_unix DESC, call_count DESC
			LIMIT ?`), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var it WatchtowerInventoryItem
			if err := rows.Scan(
				&it.ID, &it.Kind, &it.Name, &it.ServerName, &it.SourcePath, &it.Endpoint,
				&it.SchemaHash, &it.PrevSchemaHash, &it.HashChangeCount,
				&it.Harness, &it.Repo, &it.Hostname, &it.CallCount,
				&it.FirstSeenAt, &it.FirstSeenUnix, &it.LastSeenAt, &it.LastSeenUnix,
				&it.LastRunID, &it.LastShareID, &it.LastUserEmail, &it.MetadataJSON,
			); err != nil {
				return err
			}
			it.LastStepURL = wtStepURL(it.LastShareID, "")
			meta := watchtower.ParseInventoryMetadata(it.MetadataJSON)
			it.Metadata = &meta
			srvPinned := it.Kind == watchtower.InvMCPServer && pinnedServers[it.Name]
			it.Signals = watchtower.ComputeInventorySignals(it.Kind, it.SchemaHash, it.CallCount, meta, srvPinned)
			items = append(items, it)
		}
		return rows.Err()
	})
	return items, counts, err
}

// EnrichWatchtowerInventoryPosture compiles bundle and annotates each item with its live
// Watchtower policy posture, updating counts["unlisted"] accurately across the org.
func (d *DB) EnrichWatchtowerInventoryPosture(ctx context.Context, orgID string, bundle watchtower.ConfigBundle, items []WatchtowerInventoryItem, counts map[string]int64) {
	eng := watchtower.NewEngine()
	if err := eng.CompileBundle(bundle); err != nil {
		return
	}
	pinnedServers := make(map[string]bool)
	unlisted := int64(0)
	_ = d.queryOrg(ctx, orgID, func(tx sqlExec) error {
		rows, err := tx.QueryContext(ctx, d.rebind(`
			SELECT kind, server_name, name, schema_hash
			FROM watchtower_inventory
			WHERE org_id = ? AND kind IN ('mcp_server', 'mcp_tool')`), orgID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var k, srv, nm, sh string
			if rows.Scan(&k, &srv, &nm, &sh) == nil {
				if k == watchtower.InvMCPTool && sh != "" && srv != "" {
					pinnedServers[srv] = true
				}
				if eng.EvaluateInventoryPosture(k, srv, nm, sh).Status == "unlisted" {
					unlisted++
				}
			}
		}
		return rows.Err()
	})
	for i := range items {
		p := eng.EvaluateInventoryPosture(items[i].Kind, items[i].ServerName, items[i].Name, items[i].SchemaHash)
		if items[i].Kind == watchtower.InvMCPServer && pinnedServers[items[i].Name] {
			p.Pinned = true
		}
		items[i].Posture = &p
	}
	if counts != nil {
		counts["unlisted"] = unlisted
	}
}

// CreateWatchtowerAlert persists a new ASK/DENY/alert record for an org.
func (d *DB) CreateWatchtowerAlert(ctx context.Context, rec watchtower.AlertRecord) (watchtower.AlertRecord, error) {
	now := time.Now().UTC()
	if rec.ID == "" {
		rec.ID = wtNewID("wta")
	}
	if rec.Source == "" {
		rec.Source = watchtower.SourcePolicy
	}
	if rec.ConfigFile == "" {
		rec.ConfigFile = "policy.yaml"
	}
	if rec.Severity == "" {
		rec.Severity = watchtower.SeverityMedium
	}
	if rec.Status == "" {
		switch rec.Action {
		case watchtower.ActionAsk:
			rec.Status = watchtower.StatusPending
		case watchtower.ActionAlert:
			rec.Status = watchtower.StatusAlertOnly
		default:
			rec.Status = watchtower.StatusDenied
		}
	}
	rec.CreatedAt = now.Format(time.RFC3339)
	rec.CreatedAtUnix = now.Unix()
	if rec.Action == watchtower.ActionAsk && rec.ExpiresAtUnix <= 0 {
		exp := now.Add(time.Duration(watchtower.DefaultAskTimeoutSeconds) * time.Second)
		rec.ExpiresAt = exp.Format(time.RFC3339)
		rec.ExpiresAtUnix = exp.Unix()
	} else if rec.ExpiresAtUnix > 0 && rec.ExpiresAt == "" {
		rec.ExpiresAt = time.Unix(rec.ExpiresAtUnix, 0).UTC().Format(time.RFC3339)
	}
	rec.StepURL = wtStepURL(rec.ShareID, rec.TraceEventID)
	taintJSON := "[]"
	if len(rec.TaintTags) > 0 {
		if b, err := json.Marshal(rec.TaintTags); err == nil {
			taintJSON = string(b)
		}
	}
	ackInt := 0
	if rec.Acknowledged {
		ackInt = 1
	}

	err := d.queryOrg(ctx, rec.OrgID, func(tx sqlExec) error {
		_, err := tx.ExecContext(ctx, d.rebind(`
			INSERT INTO watchtower_alerts (
				id, org_id, run_id, share_id, trace_event_id, session_id,
				source, config_file, rule_id, rule_name, action, status,
				event_type, tool_name, target, severity, category, message,
				match_preview, pattern, harness, repo, hostname, user_email,
				resolved_by, resolved_at, acknowledged, taint_tags_json,
				schema_hash, prev_schema_hash, created_at, created_unix, expires_at, expires_unix
			) VALUES (
				?, ?, ?, ?, ?, ?,
				?, ?, ?, ?, ?, ?,
				?, ?, ?, ?, ?, ?,
				?, ?, ?, ?, ?, ?,
				'', '', ?, ?,
				?, ?, ?, ?, ?, ?
			)`),
			rec.ID, rec.OrgID, rec.RunID, rec.ShareID, rec.TraceEventID, rec.SessionID,
			rec.Source, rec.ConfigFile, rec.RuleID, truncStr(rec.RuleName, 200), rec.Action, rec.Status,
			truncStr(rec.EventType, 64), truncStr(rec.ToolName, 160), truncStr(rec.Target, 300),
			rec.Severity, truncStr(rec.Category, 64), truncStr(rec.Message, 500),
			watchtower.SafeMatchPreview(rec.MatchPreview, 240), truncStr(rec.Pattern, 512),
			truncStr(rec.Harness, 64), truncStr(rec.Repo, 200), truncStr(rec.Hostname, 128), truncStr(rec.UserEmail, 200),
			ackInt, taintJSON,
			truncStr(rec.SchemaHash, 128), truncStr(rec.PrevSchemaHash, 128),
			rec.CreatedAt, rec.CreatedAtUnix, rec.ExpiresAt, rec.ExpiresAtUnix)
		if err != nil {
			return err
		}
		rec.Downvotes, rec.Upvotes = queryRuleVoteCounts(ctx, d, tx, rec.OrgID, rec.Source, rec.ConfigFile, rec.RuleID)
		return nil
	})
	return rec, err
}

// GetWatchtowerAlert fetches one alert by ID, automatically expiring overdue pending ASK alerts.
func (d *DB) GetWatchtowerAlert(ctx context.Context, orgID, id string) (watchtower.AlertRecord, error) {
	var rec watchtower.AlertRecord
	nowUnix := time.Now().UTC().Unix()
	err := d.queryOrg(ctx, orgID, func(tx sqlExec) error {
		row := tx.QueryRowContext(ctx, d.rebind(`
			SELECT id, org_id, run_id, share_id, trace_event_id, session_id,
			       source, config_file, rule_id, rule_name, action, status,
			       event_type, tool_name, target, severity, category, message,
			       match_preview, pattern, harness, repo, hostname, user_email,
			       resolved_by, resolved_at, acknowledged, taint_tags_json,
			       schema_hash, prev_schema_hash, created_at, created_unix, expires_at, expires_unix
			FROM watchtower_alerts
			WHERE org_id = ? AND id = ?`), orgID, id)
		var err error
		rec, err = scanAlertRow(row)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrWatchtowerNotFound
			}
			return err
		}
		if rec.Status == watchtower.StatusPending && rec.ExpiresAtUnix > 0 && nowUnix >= rec.ExpiresAtUnix {
			rec.Status = watchtower.StatusTimedOut
			rec.Acknowledged = true
			rec.ResolvedAt = time.Unix(nowUnix, 0).UTC().Format(time.RFC3339)
			_, _ = tx.ExecContext(ctx, d.rebind(`
				UPDATE watchtower_alerts SET status = ?, acknowledged = 1, resolved_at = ?
				WHERE org_id = ? AND id = ? AND status = 'pending'`),
				rec.Status, rec.ResolvedAt, orgID, id)
		}
		rec.Downvotes, rec.Upvotes = queryRuleVoteCounts(ctx, d, tx, orgID, rec.Source, rec.ConfigFile, rec.RuleID)
		return nil
	})
	return rec, err
}

// ResolveWatchtowerAlert applies "approve", "deny", "downvote", "upvote", or "dismiss" to an alert,
// records rule votes, and updates any linked security_gate trace event.
func (d *DB) ResolveWatchtowerAlert(ctx context.Context, p Principal, id, decision string) (watchtower.AlertRecord, error) {
	dec := strings.ToLower(strings.TrimSpace(decision))
	switch dec {
	case "approve", "deny", "downvote", "upvote", "dismiss":
	default:
		return watchtower.AlertRecord{}, fmt.Errorf("invalid decision %q", decision)
	}
	now := time.Now().UTC()
	ts := now.Format(time.RFC3339)
	unix := now.Unix()
	var rec watchtower.AlertRecord

	err := d.queryOrg(ctx, p.OrgID, func(tx sqlExec) error {
		row := tx.QueryRowContext(ctx, d.rebind(`
			SELECT id, org_id, run_id, share_id, trace_event_id, session_id,
			       source, config_file, rule_id, rule_name, action, status,
			       event_type, tool_name, target, severity, category, message,
			       match_preview, pattern, harness, repo, hostname, user_email,
			       resolved_by, resolved_at, acknowledged, taint_tags_json,
			       schema_hash, prev_schema_hash, created_at, created_unix, expires_at, expires_unix
			FROM watchtower_alerts
			WHERE org_id = ? AND id = ?`), p.OrgID, id)
		var err error
		rec, err = scanAlertRow(row)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrWatchtowerNotFound
			}
			return err
		}

		if rec.Status == watchtower.StatusPending && rec.ExpiresAtUnix > 0 && unix >= rec.ExpiresAtUnix {
			rec.Status = watchtower.StatusTimedOut
		}

		nextStatus := rec.Status
		resolvedBy := rec.ResolvedBy
		resolvedAt := rec.ResolvedAt
		voteKind := ""
		switch dec {
		case "approve":
			if rec.Status == watchtower.StatusPending {
				nextStatus = watchtower.StatusApproved
				resolvedBy = p.Email
				resolvedAt = ts
			}
		case "deny":
			if rec.Status == watchtower.StatusPending {
				nextStatus = watchtower.StatusDenied
				resolvedBy = p.Email
				resolvedAt = ts
			}
		case "downvote":
			// Per spec: Downvote records a vote to remove the ASK rule AND approves the call once.
			if rec.Action == watchtower.ActionAsk {
				voteKind = watchtower.VoteDownvote
				if rec.Status == watchtower.StatusPending {
					nextStatus = watchtower.StatusApprovedDownvoted
					resolvedBy = p.Email
					resolvedAt = ts
				}
			}
		case "upvote":
			// Per spec: Upvote records a vote to relax the DENY rule to ASK.
			if rec.Action == watchtower.ActionDeny {
				voteKind = watchtower.VoteUpvote
				if rec.Status == watchtower.StatusDenied {
					nextStatus = watchtower.StatusUpvoted
				}
				if resolvedBy == "" {
					resolvedBy = p.Email
					resolvedAt = ts
				}
			}
		case "dismiss":
			// Marks unacknowledged deny/alert acknowledged without altering vote or verdict.
		}

		if voteKind != "" {
			voter := p.Email
			if voter == "" {
				voter = "api-key"
			}
			_, err = tx.ExecContext(ctx, d.rebind(`
				INSERT INTO watchtower_rule_votes (
					id, org_id, alert_id, source, config_file, rule_id, rule_name, vote, user_email, created_at, created_unix
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT (org_id, alert_id, user_email, vote) DO NOTHING`),
				wtNewID("wtv"), p.OrgID, rec.ID, rec.Source, rec.ConfigFile, rec.RuleID, rec.RuleName, voteKind, voter, ts, unix)
			if err != nil {
				return err
			}
		}

		_, err = tx.ExecContext(ctx, d.rebind(`
			UPDATE watchtower_alerts
			SET status = ?, resolved_by = ?, resolved_at = ?, acknowledged = 1
			WHERE org_id = ? AND id = ?`),
			nextStatus, resolvedBy, resolvedAt, p.OrgID, rec.ID)
		if err != nil {
			return err
		}
		rec.Status = nextStatus
		rec.ResolvedBy = resolvedBy
		rec.ResolvedAt = resolvedAt
		rec.Acknowledged = true
		rec.Downvotes, rec.Upvotes = queryRuleVoteCounts(ctx, d, tx, p.OrgID, rec.Source, rec.ConfigFile, rec.RuleID)

		if rec.TraceEventID != "" && rec.RunID != "" {
			resJSON, _ := json.Marshal(map[string]any{
				"status":      rec.Status,
				"decision":    dec,
				"resolved_by": rec.ResolvedBy,
				"resolved_at": rec.ResolvedAt,
				"downvotes":   rec.Downvotes,
				"upvotes":     rec.Upvotes,
			})
			_, _ = tx.ExecContext(ctx, d.rebind(`
				UPDATE trace_events SET status = ?, result = ?
				WHERE org_id = ? AND run_id = ? AND id = ? AND kind = 'security_gate'`),
				rec.Status, string(resJSON), p.OrgID, rec.RunID, rec.TraceEventID)
		}
		return nil
	})
	if err != nil {
		return watchtower.AlertRecord{}, err
	}
	d.Audit(ctx, p, "watchtower_alert_"+dec, rec.RuleID, rec.Status, 0)
	return rec, nil
}

// ListWatchtowerAlerts returns recent Watchtower alerts for the org.
func (d *DB) ListWatchtowerAlerts(ctx context.Context, orgID string, f WatchtowerAlertFilter) ([]watchtower.AlertRecord, error) {
	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	nowUnix := time.Now().UTC().Unix()
	out := make([]watchtower.AlertRecord, 0, 16)
	err := d.queryOrg(ctx, orgID, func(tx sqlExec) error {
		// Expire stale pending ASK alerts before returning.
		_, _ = tx.ExecContext(ctx, d.rebind(`
			UPDATE watchtower_alerts
			SET status = 'timed_out', acknowledged = 1, resolved_at = ?
			WHERE org_id = ? AND status = 'pending' AND expires_unix > 0 AND expires_unix <= ?`),
			time.Unix(nowUnix, 0).UTC().Format(time.RFC3339), orgID, nowUnix)

		conds := []string{"org_id = ?"}
		args := []any{orgID}
		if f.Status != "" && f.Status != "all" {
			conds = append(conds, "status = ?")
			args = append(args, f.Status)
		}
		if f.Source != "" && f.Source != "all" {
			conds = append(conds, "source = ?")
			args = append(args, f.Source)
		}
		if f.RuleID != "" {
			conds = append(conds, "rule_id = ?")
			args = append(args, f.RuleID)
		}
		args = append(args, limit)
		rows, err := tx.QueryContext(ctx, d.rebind(`
			SELECT id, org_id, run_id, share_id, trace_event_id, session_id,
			       source, config_file, rule_id, rule_name, action, status,
			       event_type, tool_name, target, severity, category, message,
			       match_preview, pattern, harness, repo, hostname, user_email,
			       resolved_by, resolved_at, acknowledged, taint_tags_json,
			       schema_hash, prev_schema_hash, created_at, created_unix, expires_at, expires_unix
			FROM watchtower_alerts
			WHERE `+strings.Join(conds, " AND ")+`
			ORDER BY created_unix DESC
			LIMIT ?`), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			rec, err := scanAlertRow(rows)
			if err != nil {
				return err
			}
			out = append(out, rec)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		voteMap := loadAllVoteCounts(ctx, d, tx, orgID)
		for i := range out {
			k := voteKey(out[i].Source, out[i].ConfigFile, out[i].RuleID)
			out[i].Downvotes = voteMap[k].down
			out[i].Upvotes = voteMap[k].up
		}
		return nil
	})
	return out, err
}

// ListLiveWatchtowerAlerts returns pending ASK alerts and unacknowledged recent DENY/alert records
// to embed in GET /app/live/events and GET /app/live/snapshot.
func (d *DB) ListLiveWatchtowerAlerts(ctx context.Context, orgID string, cutoffUnix int64) ([]watchtower.AlertRecord, error) {
	nowUnix := time.Now().UTC().Unix()
	if cutoffUnix <= 0 {
		cutoffUnix = nowUnix - 15*60
	}
	out := make([]watchtower.AlertRecord, 0, 8)
	err := d.queryOrg(ctx, orgID, func(tx sqlExec) error {
		_, _ = tx.ExecContext(ctx, d.rebind(`
			UPDATE watchtower_alerts
			SET status = 'timed_out', acknowledged = 1, resolved_at = ?
			WHERE org_id = ? AND status = 'pending' AND expires_unix > 0 AND expires_unix <= ?`),
			time.Unix(nowUnix, 0).UTC().Format(time.RFC3339), orgID, nowUnix)

		rows, err := tx.QueryContext(ctx, d.rebind(`
			SELECT id, org_id, run_id, share_id, trace_event_id, session_id,
			       source, config_file, rule_id, rule_name, action, status,
			       event_type, tool_name, target, severity, category, message,
			       match_preview, pattern, harness, repo, hostname, user_email,
			       resolved_by, resolved_at, acknowledged, taint_tags_json,
			       schema_hash, prev_schema_hash, created_at, created_unix, expires_at, expires_unix
			FROM watchtower_alerts
			WHERE org_id = ?
			  AND (status = 'pending' OR (acknowledged = 0 AND created_unix >= ?))
			ORDER BY CASE WHEN status = 'pending' THEN 0 ELSE 1 END ASC, created_unix DESC
			LIMIT 50`), orgID, cutoffUnix)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			rec, err := scanAlertRow(rows)
			if err != nil {
				return err
			}
			out = append(out, rec)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if len(out) > 0 {
			vm := loadAllVoteCounts(ctx, d, tx, orgID)
			for i := range out {
				k := voteKey(out[i].Source, out[i].ConfigFile, out[i].RuleID)
				out[i].Downvotes = vm[k].down
				out[i].Upvotes = vm[k].up
			}
		}
		return nil
	})
	return out, err
}

// ListWatchtowerRuleVotes returns aggregated downvote/upvote counts, total hits,
// and latest linked step context per rule for org admin review.
func (d *DB) ListWatchtowerRuleVotes(ctx context.Context, orgID string) ([]watchtower.RuleVoteSummary, error) {
	byKey := make(map[string]*watchtower.RuleVoteSummary)
	err := d.queryOrg(ctx, orgID, func(tx sqlExec) error {
		vRows, err := tx.QueryContext(ctx, d.rebind(`
			SELECT source, config_file, rule_id, MAX(rule_name), vote, COUNT(*)
			FROM watchtower_rule_votes
			WHERE org_id = ?
			GROUP BY source, config_file, rule_id, vote`), orgID)
		if err != nil {
			return err
		}
		for vRows.Next() {
			var src, cf, rid, rname, vote string
			var n int64
			if err := vRows.Scan(&src, &cf, &rid, &rname, &vote, &n); err != nil {
				vRows.Close()
				return err
			}
			k := voteKey(src, cf, rid)
			s := byKey[k]
			if s == nil {
				s = &watchtower.RuleVoteSummary{Source: src, ConfigFile: cf, RuleID: rid, RuleName: rname}
				byKey[k] = s
			}
			if vote == watchtower.VoteDownvote {
				s.Downvotes = n
			} else if vote == watchtower.VoteUpvote {
				s.Upvotes = n
			}
		}
		vRows.Close()

		aRows, err := tx.QueryContext(ctx, d.rebind(`
			SELECT source, config_file, rule_id, rule_name, id, run_id, share_id, trace_event_id, match_preview, created_at
			FROM watchtower_alerts
			WHERE org_id = ?
			ORDER BY created_unix DESC
			LIMIT 1000`), orgID)
		if err != nil {
			return err
		}
		defer aRows.Close()
		for aRows.Next() {
			var src, cf, rid, rname, aid, runID, shareID, evID, preview, createdAt string
			if err := aRows.Scan(&src, &cf, &rid, &rname, &aid, &runID, &shareID, &evID, &preview, &createdAt); err != nil {
				return err
			}
			k := voteKey(src, cf, rid)
			s := byKey[k]
			if s == nil {
				s = &watchtower.RuleVoteSummary{Source: src, ConfigFile: cf, RuleID: rid, RuleName: rname}
				byKey[k] = s
			}
			s.HitCount++
			if s.LastAlertID == "" {
				s.LastAlertID = aid
				s.LastHitAt = createdAt
				s.LastRunID = runID
				s.LastShareID = shareID
				s.LastEventID = evID
				s.LastStepURL = wtStepURL(shareID, evID)
				s.LastMatchBrief = preview
			}
		}
		return aRows.Err()
	})
	if err != nil {
		return nil, err
	}
	out := make([]watchtower.RuleVoteSummary, 0, len(byKey))
	for _, s := range byKey {
		out = append(out, *s)
	}
	sort.Slice(out, func(i, j int) bool {
		vi := out[i].Downvotes + out[i].Upvotes
		vj := out[j].Downvotes + out[j].Upvotes
		if vi != vj {
			return vi > vj
		}
		if out[i].HitCount != out[j].HitCount {
			return out[i].HitCount > out[j].HitCount
		}
		return out[i].RuleID < out[j].RuleID
	})
	return out, nil
}

// LatestRunForSession resolves the most recent run_id and share_id for a session in orgID.
func (d *DB) LatestRunForSession(ctx context.Context, orgID, sessionID string) (runID, shareID string) {
	if orgID == "" || sessionID == "" {
		return "", ""
	}
	_ = d.queryOrg(ctx, orgID, func(tx sqlExec) error {
		return tx.QueryRowContext(ctx, d.rebind(`
			SELECT id, COALESCE(share_id, '')
			FROM runs
			WHERE org_id = ? AND session_id = ?
			ORDER BY created_unix DESC
			LIMIT 1`), orgID, sessionID).Scan(&runID, &shareID)
	})
	return runID, shareID
}

// ShareIDForRun resolves the share_id of a run within orgID.
func (d *DB) ShareIDForRun(ctx context.Context, orgID, runID string) string {
	if orgID == "" || runID == "" {
		return ""
	}
	var sid string
	_ = d.queryOrg(ctx, orgID, func(tx sqlExec) error {
		return tx.QueryRowContext(ctx, d.rebind(`
			SELECT COALESCE(share_id, '') FROM runs WHERE org_id = ? AND id = ?`), orgID, runID).Scan(&sid)
	})
	return sid
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanAlertRow(row rowScanner) (watchtower.AlertRecord, error) {
	var rec watchtower.AlertRecord
	var ack int
	var taintJSON string
	err := row.Scan(
		&rec.ID, &rec.OrgID, &rec.RunID, &rec.ShareID, &rec.TraceEventID, &rec.SessionID,
		&rec.Source, &rec.ConfigFile, &rec.RuleID, &rec.RuleName, &rec.Action, &rec.Status,
		&rec.EventType, &rec.ToolName, &rec.Target, &rec.Severity, &rec.Category, &rec.Message,
		&rec.MatchPreview, &rec.Pattern, &rec.Harness, &rec.Repo, &rec.Hostname, &rec.UserEmail,
		&rec.ResolvedBy, &rec.ResolvedAt, &ack, &taintJSON,
		&rec.SchemaHash, &rec.PrevSchemaHash, &rec.CreatedAt, &rec.CreatedAtUnix, &rec.ExpiresAt, &rec.ExpiresAtUnix,
	)
	if err != nil {
		return watchtower.AlertRecord{}, err
	}
	rec.Acknowledged = ack != 0
	rec.StepURL = wtStepURL(rec.ShareID, rec.TraceEventID)
	if taintJSON != "" && taintJSON != "[]" {
		_ = json.Unmarshal([]byte(taintJSON), &rec.TaintTags)
	}
	return rec, nil
}

type votePair struct {
	down int64
	up   int64
}

func voteKey(source, configFile, ruleID string) string {
	return source + "\x00" + configFile + "\x00" + ruleID
}

func queryRuleVoteCounts(ctx context.Context, d *DB, tx sqlExec, orgID, source, configFile, ruleID string) (down, up int64) {
	rows, err := tx.QueryContext(ctx, d.rebind(`
		SELECT vote, COUNT(*) FROM watchtower_rule_votes
		WHERE org_id = ? AND source = ? AND config_file = ? AND rule_id = ?
		GROUP BY vote`), orgID, source, configFile, ruleID)
	if err != nil {
		return 0, 0
	}
	defer rows.Close()
	for rows.Next() {
		var v string
		var n int64
		if rows.Scan(&v, &n) == nil {
			if v == watchtower.VoteDownvote {
				down = n
			} else if v == watchtower.VoteUpvote {
				up = n
			}
		}
	}
	return down, up
}

func loadAllVoteCounts(ctx context.Context, d *DB, tx sqlExec, orgID string) map[string]votePair {
	m := make(map[string]votePair)
	rows, err := tx.QueryContext(ctx, d.rebind(`
		SELECT source, config_file, rule_id, vote, COUNT(*)
		FROM watchtower_rule_votes
		WHERE org_id = ?
		GROUP BY source, config_file, rule_id, vote`), orgID)
	if err != nil {
		return m
	}
	defer rows.Close()
	for rows.Next() {
		var src, cf, rid, v string
		var n int64
		if rows.Scan(&src, &cf, &rid, &v, &n) == nil {
			k := voteKey(src, cf, rid)
			vp := m[k]
			if v == watchtower.VoteDownvote {
				vp.down = n
			} else if v == watchtower.VoteUpvote {
				vp.up = n
			}
			m[k] = vp
		}
	}
	return m
}

func truncStr(s string, max int) string {
	s = strings.TrimSpace(s)
	if max > 0 && len(s) > max {
		return s[:max]
	}
	return s
}

// WatchtowerFlagFilter narrows flagged-step queries for the Watchtower Flagged Steps tab.
type WatchtowerFlagFilter struct {
	Status    string
	EventType string
	RunID     string
	Query     string
	Limit     int
}

const watchtowerStepFlagColumns = `
	id, org_id, status, severity, suggested_action, reason, flagged_by, created_at, created_unix,
	run_id, share_id, session_id, session_title, run_name, run_prompt, run_owner, run_status,
	harness, model, repo, git_branch, hostname, workspace,
	step_index, total_steps, step_kind, event_kind, event_id, frame_seq, branch,
	step_url, step_ts, step_status, duration_ms,
	watchtower_event_type, tool_name, mcp_server, target, command, cwd, shell,
	has_exit_code, exit_code, url, app, window_title, image_url, thumb_url,
	step_text, step_args, step_result, context_before_json, context_after_json,
	resolved_by, resolved_at, resolution_note,
	created_rule_source, created_config_file, created_rule_id, created_rule_action`

// RunBelongsToOrg reports whether runID exists inside orgID.
func (d *DB) RunBelongsToOrg(ctx context.Context, orgID, runID string) bool {
	if orgID == "" || runID == "" {
		return false
	}
	var found int
	_ = d.queryOrg(ctx, orgID, func(tx sqlExec) error {
		return tx.QueryRowContext(ctx, d.rebind(`SELECT 1 FROM runs WHERE org_id = ? AND id = ? LIMIT 1`), orgID, runID).Scan(&found)
	})
	return found == 1
}

// CreateWatchtowerStepFlag persists a flagged replay step with full run intent,
// payload, and surrounding step context for Watchtower admin review.
func (d *DB) CreateWatchtowerStepFlag(ctx context.Context, p Principal, rec watchtower.StepFlagRecord) (watchtower.StepFlagRecord, error) {
	now := time.Now().UTC()
	if rec.ID == "" {
		rec.ID = wtNewID("wtf")
	}
	rec.OrgID = p.OrgID
	if rec.Status == "" {
		rec.Status = watchtower.FlagStatusOpen
	}
	rec.Severity = watchtower.NormalizeFlagSeverity(rec.Severity)
	rec.SuggestedAction = watchtower.NormalizeSuggestedAction(rec.SuggestedAction)
	rec.Reason = truncStr(rec.Reason, watchtower.MaxFlagReasonBytes)
	if rec.FlaggedBy == "" {
		rec.FlaggedBy = truncStr(p.Email, 200)
	}
	rec.CreatedAt = now.Format(time.RFC3339)
	rec.CreatedAtUnix = now.Unix()
	if rec.StepKind == "" {
		rec.StepKind = "telemetry"
	}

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

	err := d.queryOrg(ctx, p.OrgID, func(tx sqlExec) error {
		_, err := tx.ExecContext(ctx, d.rebind(`
			INSERT INTO watchtower_step_flags (`+watchtowerStepFlagColumns+`)
			VALUES (
				?, ?, ?, ?, ?, ?, ?, ?, ?,
				?, ?, ?, ?, ?, ?, ?, ?,
				?, ?, ?, ?, ?, ?,
				?, ?, ?, ?, ?, ?, ?,
				?, ?, ?, ?,
				?, ?, ?, ?, ?, ?, ?,
				?, ?, ?, ?, ?, ?, ?,
				?, ?, ?, ?, ?,
				'', '', '',
				'', '', '', ''
			)`),
			rec.ID, rec.OrgID, rec.Status, rec.Severity, rec.SuggestedAction, rec.Reason, rec.FlaggedBy, rec.CreatedAt, rec.CreatedAtUnix,
			truncStr(rec.RunID, 128), truncStr(rec.ShareID, 128), truncStr(rec.SessionID, 128),
			truncStr(rec.SessionTitle, 240), truncStr(rec.RunName, 240), truncStr(rec.RunPrompt, watchtower.MaxFlagPromptBytes),
			truncStr(rec.RunOwner, 200), truncStr(rec.RunStatus, 64),
			truncStr(rec.Harness, 64), truncStr(rec.Model, 120), truncStr(rec.Repo, 200),
			truncStr(rec.GitBranch, 120), truncStr(rec.Hostname, 128), truncStr(rec.Workspace, 300),
			rec.StepIndex, rec.TotalSteps, truncStr(rec.StepKind, 32), truncStr(rec.EventKind, 64),
			truncStr(rec.EventID, 160), rec.FrameSeq, truncStr(rec.Branch, 128),
			truncStr(rec.StepURL, 512), truncStr(rec.StepTs, 64), truncStr(rec.StepStatus, 64), rec.DurationMS,
			truncStr(rec.WatchtowerEventType, 64), truncStr(rec.ToolName, 180), truncStr(rec.MCPServer, 120),
			truncStr(rec.Target, 300), truncStr(rec.Command, watchtower.MaxFlagFieldBytes),
			truncStr(rec.Cwd, 400), truncStr(rec.Shell, 64),
			hasExit, exitCode, truncStr(rec.URL, 1000), truncStr(rec.App, 160), truncStr(rec.WindowTitle, 300),
			truncStr(rec.ImageURL, 512), truncStr(rec.ThumbURL, 512),
			truncStr(rec.StepText, watchtower.MaxFlagFieldBytes), truncStr(rec.StepArgs, watchtower.MaxFlagFieldBytes),
			truncStr(rec.StepResult, watchtower.MaxFlagFieldBytes), beforeJSON, afterJSON)
		return err
	})
	if err != nil {
		return watchtower.StepFlagRecord{}, err
	}
	rec.SuggestedRule = watchtower.SuggestRuleForFlag(rec)
	d.Audit(ctx, p, "watchtower_flag_step", rec.RunID, rec.ID, rec.StepIndex)
	return rec, nil
}

// GetWatchtowerStepFlag fetches one flagged step record within orgID.
func (d *DB) GetWatchtowerStepFlag(ctx context.Context, orgID, id string) (watchtower.StepFlagRecord, error) {
	var rec watchtower.StepFlagRecord
	err := d.queryOrg(ctx, orgID, func(tx sqlExec) error {
		row := tx.QueryRowContext(ctx, d.rebind(`
			SELECT `+watchtowerStepFlagColumns+`
			FROM watchtower_step_flags
			WHERE org_id = ? AND id = ?`), orgID, id)
		var err error
		rec, err = scanStepFlagRow(row)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrWatchtowerNotFound
		}
		return err
	})
	return rec, err
}

// ListWatchtowerStepFlags returns filtered flagged steps and per-status counts for orgID.
func (d *DB) ListWatchtowerStepFlags(ctx context.Context, orgID string, f WatchtowerFlagFilter) ([]watchtower.StepFlagRecord, watchtower.StepFlagCounts, error) {
	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var counts watchtower.StepFlagCounts
	out := make([]watchtower.StepFlagRecord, 0, 16)
	err := d.queryOrg(ctx, orgID, func(tx sqlExec) error {
		cRows, err := tx.QueryContext(ctx, d.rebind(`
			SELECT status, COUNT(*)
			FROM watchtower_step_flags
			WHERE org_id = ?
			GROUP BY status`), orgID)
		if err != nil {
			return err
		}
		for cRows.Next() {
			var st string
			var n int64
			if err := cRows.Scan(&st, &n); err != nil {
				cRows.Close()
				return err
			}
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
		cRows.Close()

		conds := []string{"org_id = ?"}
		args := []any{orgID}
		if st := strings.ToLower(strings.TrimSpace(f.Status)); st != "" && st != "all" {
			conds = append(conds, "status = ?")
			args = append(args, st)
		}
		if et := strings.ToLower(strings.TrimSpace(f.EventType)); et != "" && et != "all" {
			conds = append(conds, "(LOWER(watchtower_event_type) = ? OR LOWER(event_kind) = ? OR LOWER(step_kind) = ?)")
			args = append(args, et, et, et)
		}
		if rid := strings.TrimSpace(f.RunID); rid != "" {
			conds = append(conds, "run_id = ?")
			args = append(args, rid)
		}
		if q := strings.ToLower(strings.TrimSpace(f.Query)); q != "" {
			like := "%" + q + "%"
			conds = append(conds, `(LOWER(reason) LIKE ? OR LOWER(tool_name) LIKE ? OR LOWER(command) LIKE ? OR LOWER(target) LIKE ? OR LOWER(run_prompt) LIKE ? OR LOWER(step_text) LIKE ? OR LOWER(repo) LIKE ? OR LOWER(flagged_by) LIKE ? OR LOWER(mcp_server) LIKE ?)`)
			args = append(args, like, like, like, like, like, like, like, like, like)
		}
		args = append(args, limit)
		rows, err := tx.QueryContext(ctx, d.rebind(`
			SELECT `+watchtowerStepFlagColumns+`
			FROM watchtower_step_flags
			WHERE `+strings.Join(conds, " AND ")+`
			ORDER BY CASE WHEN status = 'open' THEN 0 ELSE 1 END ASC, created_unix DESC
			LIMIT ?`), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			rec, err := scanStepFlagRow(rows)
			if err != nil {
				return err
			}
			out = append(out, rec)
		}
		return rows.Err()
	})
	return out, counts, err
}

// UpdateWatchtowerStepFlagResolution marks a flagged step blocked, dismissed, or reopened.
func (d *DB) UpdateWatchtowerStepFlagResolution(ctx context.Context, p Principal, id, status, note, ruleSource, configFile, ruleID, ruleAction string) (watchtower.StepFlagRecord, error) {
	norm := watchtower.NormalizeFlagStatus(status)
	if norm == "" {
		return watchtower.StepFlagRecord{}, fmt.Errorf("invalid flag status %q", status)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	resolvedBy := truncStr(p.Email, 200)
	resolvedAt := now
	resNote := truncStr(note, watchtower.MaxFlagReasonBytes)
	if norm == watchtower.FlagStatusOpen {
		resolvedBy = ""
		resolvedAt = ""
		resNote = ""
		ruleSource = ""
		configFile = ""
		ruleID = ""
		ruleAction = ""
	}
	var rec watchtower.StepFlagRecord
	err := d.queryOrg(ctx, p.OrgID, func(tx sqlExec) error {
		res, err := tx.ExecContext(ctx, d.rebind(`
			UPDATE watchtower_step_flags
			SET status = ?,
			    resolved_by = ?,
			    resolved_at = ?,
			    resolution_note = ?,
			    created_rule_source = ?,
			    created_config_file = ?,
			    created_rule_id = ?,
			    created_rule_action = ?
			WHERE org_id = ? AND id = ?`),
			norm, resolvedBy, resolvedAt, resNote,
			truncStr(ruleSource, 32), truncStr(configFile, 128), truncStr(ruleID, 128), truncStr(ruleAction, 32),
			p.OrgID, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrWatchtowerNotFound
		}
		row := tx.QueryRowContext(ctx, d.rebind(`
			SELECT `+watchtowerStepFlagColumns+`
			FROM watchtower_step_flags
			WHERE org_id = ? AND id = ?`), p.OrgID, id)
		rec, err = scanStepFlagRow(row)
		return err
	})
	if err != nil {
		return watchtower.StepFlagRecord{}, err
	}
	d.Audit(ctx, p, "watchtower_flag_"+norm, id, ruleID, 0)
	return rec, nil
}

func scanStepFlagRow(row rowScanner) (watchtower.StepFlagRecord, error) {
	var rec watchtower.StepFlagRecord
	var hasExit, exitCode int
	var beforeJSON, afterJSON string
	err := row.Scan(
		&rec.ID, &rec.OrgID, &rec.Status, &rec.Severity, &rec.SuggestedAction, &rec.Reason, &rec.FlaggedBy, &rec.CreatedAt, &rec.CreatedAtUnix,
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
