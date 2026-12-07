package tenant

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

func TestSQLiteLegacyCatchToLastLookMigration(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "legacy_catch.db")

	raw, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	seed := `
CREATE TABLE orgs (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  owner_email TEXT NOT NULL,
  plan TEXT NOT NULL DEFAULT 'free',
  plan_status TEXT NOT NULL DEFAULT 'active',
  stripe_customer TEXT NOT NULL DEFAULT '',
  stripe_sub TEXT NOT NULL DEFAULT '',
  retention_days INTEGER DEFAULT 30,
  retention_confirmed INTEGER NOT NULL DEFAULT 0,
  retention_downgraded_at TEXT NOT NULL DEFAULT '',
  default_visibility TEXT NOT NULL DEFAULT 'private',
  primary_domain TEXT NOT NULL DEFAULT '',
  auto_enable_domain INTEGER NOT NULL DEFAULT 0,
  onboarding_completed INTEGER NOT NULL DEFAULT 1,
  redact_pii INTEGER NOT NULL DEFAULT 1,
  ai_credits_month TEXT NOT NULL DEFAULT '',
  ai_credits_used INTEGER NOT NULL DEFAULT 0,
  ai_credits_extra INTEGER NOT NULL DEFAULT 0,
  auto_catch_count INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL DEFAULT '2026-01-01T00:00:00Z'
);
INSERT INTO orgs (id, name, owner_email, auto_catch_count) VALUES ('org_1', 'Acme', 'a@acme.test', 3);

CREATE TABLE org_plugin_subscriptions (
  org_id TEXT NOT NULL,
  plugin_id TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'active',
  enabled INTEGER NOT NULL DEFAULT 1,
  cancel_at_period_end INTEGER NOT NULL DEFAULT 0,
  current_period_end TEXT NOT NULL DEFAULT '',
  trigger_mode TEXT NOT NULL DEFAULT 'smart_auto',
  included_monthly_docs INTEGER NOT NULL DEFAULT 150,
  used_docs_month TEXT NOT NULL DEFAULT '',
  used_docs_count INTEGER NOT NULL DEFAULT 0,
  stripe_customer TEXT NOT NULL DEFAULT '',
  stripe_sub TEXT NOT NULL DEFAULT '',
  stripe_meter_item TEXT NOT NULL DEFAULT '',
  subscribed_by_email TEXT NOT NULL DEFAULT '',
  config_json TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  PRIMARY KEY (org_id, plugin_id)
);
INSERT INTO org_plugin_subscriptions (org_id, plugin_id, created_at, updated_at)
VALUES ('org_1', 'catch', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');

CREATE TABLE plugin_catch_links (
  share_id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
  session_id TEXT NOT NULL,
  created_at TEXT NOT NULL
);
CREATE UNIQUE INDEX plugin_catch_links_org_sess ON plugin_catch_links(org_id, session_id);
INSERT INTO plugin_catch_links (share_id, org_id, session_id, created_at)
VALUES ('share_abc', 'org_1', 'sess_1', '2026-01-01T00:00:00Z');

CREATE TABLE plugin_catch_documents (
  org_id TEXT NOT NULL,
  session_id TEXT NOT NULL,
  session_revision INTEGER NOT NULL DEFAULT 1,
  status TEXT NOT NULL DEFAULT 'ready',
  title TEXT NOT NULL DEFAULT '',
  owner_email TEXT NOT NULL DEFAULT '',
  visibility TEXT NOT NULL DEFAULT 'private',
  discoverability TEXT NOT NULL DEFAULT 'hidden',
  access_set INTEGER NOT NULL DEFAULT 0,
  share_id TEXT NOT NULL DEFAULT '',
  git_repo TEXT NOT NULL DEFAULT '',
  git_branch TEXT NOT NULL DEFAULT '',
  harness TEXT NOT NULL DEFAULT '',
  model_name TEXT NOT NULL DEFAULT '',
  run_count INTEGER NOT NULL DEFAULT 1,
  step_count INTEGER NOT NULL DEFAULT 1,
  screenshot_count INTEGER NOT NULL DEFAULT 0,
  verdict TEXT NOT NULL DEFAULT 'Safe to merge',
  diff_triage TEXT NOT NULL DEFAULT '[]',
  tldr TEXT NOT NULL DEFAULT 'legacy summary',
  mermaid_diagram TEXT NOT NULL DEFAULT '',
  sections_json TEXT NOT NULL DEFAULT '{}',
  markdown TEXT NOT NULL DEFAULT '',
  vertex_model TEXT NOT NULL DEFAULT '',
  input_tokens BIGINT NOT NULL DEFAULT 0,
  output_tokens BIGINT NOT NULL DEFAULT 0,
  error_message TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  updated_unix BIGINT NOT NULL DEFAULT 1,
  PRIMARY KEY (org_id, session_id)
);
CREATE INDEX plugin_catch_docs_org_updated ON plugin_catch_documents(org_id, updated_unix DESC, session_id DESC);
CREATE INDEX plugin_catch_docs_share_id ON plugin_catch_documents(share_id);
INSERT INTO plugin_catch_documents (org_id, session_id, title, owner_email, share_id, created_at, updated_at)
VALUES ('org_1', 'sess_1', 'Legacy Doc', 'a@acme.test', 'share_abc', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');
`
	if _, err := raw.ExecContext(ctx, seed); err != nil {
		raw.Close()
		t.Fatalf("seed legacy schema: %v", err)
	}
	raw.Close()

	db, err := Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("Open migrated db: %v", err)
	}
	defer db.Close()

	org, err := db.Org(ctx, "org_1")
	if err != nil {
		t.Fatalf("Org: %v", err)
	}
	if org.AutoLastLookCount != 3 {
		t.Fatalf("AutoLastLookCount = %d, want 3", org.AutoLastLookCount)
	}

	sub, err := db.GetPluginSubscription(ctx, "org_1", PluginLastLook)
	if err != nil || sub.PluginID != PluginLastLook {
		t.Fatalf("expected migrated lastlook subscription, got %+v err=%v", sub, err)
	}

	link, err := db.LookupLastLookLink(ctx, "share_abc")
	if err != nil || link.SessionID != "sess_1" {
		t.Fatalf("expected migrated lastlook link, got %+v err=%v", link, err)
	}

	p := Principal{OrgID: "org_1", Email: "a@acme.test", Scopes: map[string]bool{ScopeRead: true}}
	doc, err := db.GetLastLookDocument(ctx, p, "sess_1")
	if err != nil || doc.Title != "Legacy Doc" {
		t.Fatalf("expected migrated lastlook doc, got %+v err=%v", doc, err)
	}
}

func TestParsePRSyncConfigLegacyCatchKeys(t *testing.T) {
	cfg := ParsePRSyncConfig(`{"include_catch_badge":false,"plugin_badges":{"catch":false,"aegis":true},"plugin_previews":{"catch":false}}`)
	if cfg.IncludeLastLookBadge {
		t.Fatalf("expected legacy include_catch_badge=false to apply")
	}
	if v, ok := cfg.PluginBadges[PluginLastLook]; !ok || v {
		t.Fatalf("expected plugin_badges[lastlook]=false, got %+v", cfg.PluginBadges)
	}
	if v, ok := cfg.PluginPreviews[PluginLastLook]; !ok || v {
		t.Fatalf("expected plugin_previews[lastlook]=false, got %+v", cfg.PluginPreviews)
	}

	// Canonical keys must win over legacy keys regardless of map iteration order.
	for i := 0; i < 16; i++ {
		both := ParsePRSyncConfig(`{"include_lastlook_badge":true,"include_catch_badge":false,"plugin_badges":{"catch":false,"lastlook":true},"plugin_previews":{"catch":false,"lastlook":true}}`)
		if !both.IncludeLastLookBadge || !both.PluginBadges[PluginLastLook] || !both.PluginPreviews[PluginLastLook] {
			t.Fatalf("canonical lastlook keys should override legacy catch keys, got %+v", both)
		}
	}
}
