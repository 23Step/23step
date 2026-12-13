package tenant

const sqliteSchema = `
CREATE TABLE IF NOT EXISTS orgs (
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
  auto_lastlook_count INTEGER NOT NULL DEFAULT 0,
  enterprise_seats INTEGER NOT NULL DEFAULT 0,
  enterprise_runs_per_month INTEGER NOT NULL DEFAULT 0,
  enterprise_ai_credits INTEGER NOT NULL DEFAULT 0,
  api_keys_disabled INTEGER NOT NULL DEFAULT 0,
  launches_disabled INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS members (
  org_id TEXT NOT NULL,
  email TEXT NOT NULL,
  role TEXT NOT NULL,
  enabled INTEGER NOT NULL DEFAULT 1,
  notify_squads INTEGER NOT NULL DEFAULT 1,
  notify_teams INTEGER NOT NULL DEFAULT 1,
  notify_background INTEGER NOT NULL DEFAULT 0,
  notify_plugins INTEGER NOT NULL DEFAULT 0,
  ui_prefs TEXT NOT NULL DEFAULT '',
  app_version TEXT NOT NULL DEFAULT '',
  app_commit TEXT NOT NULL DEFAULT '',
  app_revision TEXT NOT NULL DEFAULT '',
  app_version_at TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (org_id, email)
);
CREATE TABLE IF NOT EXISTS org_identities (
  provider TEXT NOT NULL,
  subject TEXT NOT NULL,
  org_id TEXT NOT NULL,
  domain TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  PRIMARY KEY (provider, subject)
);
CREATE INDEX IF NOT EXISTS org_identities_org ON org_identities(org_id);
CREATE INDEX IF NOT EXISTS org_identities_domain ON org_identities(domain);
CREATE TABLE IF NOT EXISTS teams (
  id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
  name TEXT NOT NULL,
  created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS teams_org ON teams(org_id);
CREATE TABLE IF NOT EXISTS team_members (
  org_id TEXT NOT NULL,
  team_id TEXT NOT NULL,
  email TEXT NOT NULL,
  role TEXT NOT NULL DEFAULT 'member',
  PRIMARY KEY (team_id, email)
);
CREATE INDEX IF NOT EXISTS team_members_org_email ON team_members(org_id, email);
CREATE TABLE IF NOT EXISTS squads (
  id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
  team_id TEXT NOT NULL,
  name TEXT NOT NULL,
  created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS squads_org ON squads(org_id);
CREATE INDEX IF NOT EXISTS squads_team ON squads(team_id);
CREATE TABLE IF NOT EXISTS squad_members (
  org_id TEXT NOT NULL,
  team_id TEXT NOT NULL,
  squad_id TEXT NOT NULL,
  email TEXT NOT NULL,
  PRIMARY KEY (squad_id, email)
);
CREATE INDEX IF NOT EXISTS squad_members_org_email ON squad_members(org_id, email);
CREATE INDEX IF NOT EXISTS squad_members_team_email ON squad_members(team_id, email);
CREATE TABLE IF NOT EXISTS api_keys (
  id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
  name TEXT NOT NULL,
  key_prefix TEXT NOT NULL,
  last4 TEXT NOT NULL,
  key_hash TEXT NOT NULL,
  scopes TEXT NOT NULL,
  created_at TEXT NOT NULL,
  revoked INTEGER NOT NULL DEFAULT 0,
  revoked_at TEXT NOT NULL DEFAULT '',
  legacy INTEGER NOT NULL DEFAULT 0,
  expires_at TEXT NOT NULL DEFAULT '',
  created_by_email TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS api_keys_prefix ON api_keys(key_prefix);
CREATE TABLE IF NOT EXISTS runs (
  id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
  owner_email TEXT NOT NULL DEFAULT '',
  name TEXT NOT NULL DEFAULT '',
  source TEXT NOT NULL DEFAULT '',
  visibility TEXT NOT NULL DEFAULT 'private',
  discoverability TEXT NOT NULL DEFAULT 'hidden',
  share_id TEXT NOT NULL DEFAULT '',
  screen_w INTEGER NOT NULL DEFAULT 0,
  screen_h INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL,
  created_unix BIGINT NOT NULL DEFAULT 0,
  finalized INTEGER NOT NULL DEFAULT 0,
  key_id TEXT NOT NULL DEFAULT '',
  correlation_id TEXT NOT NULL DEFAULT '',
  prompt TEXT NOT NULL DEFAULT '',
  prompt_redacted INTEGER NOT NULL DEFAULT 0,
  prompt_truncated INTEGER NOT NULL DEFAULT 0,
  session_id TEXT NOT NULL DEFAULT '',
  previous_run_id TEXT NOT NULL DEFAULT '',
  retention_days INTEGER,
  retention_forever INTEGER NOT NULL DEFAULT 0,
  is_background INTEGER NOT NULL DEFAULT 0,
  background_kind TEXT NOT NULL DEFAULT '',
  hostname TEXT NOT NULL DEFAULT '',
  conversation_id TEXT NOT NULL DEFAULT '',
  session_title TEXT NOT NULL DEFAULT '',
  agent_name TEXT NOT NULL DEFAULT '',
  agent_role TEXT NOT NULL DEFAULT '',
  killed INTEGER NOT NULL DEFAULT 0,
  git_repo TEXT NOT NULL DEFAULT '',
  git_branch TEXT NOT NULL DEFAULT '',
  workspace TEXT NOT NULL DEFAULT '',
  session_access_set INTEGER NOT NULL DEFAULT 0,
  summary_synced INTEGER NOT NULL DEFAULT 0,
  frame_count INTEGER NOT NULL DEFAULT 0,
  screenshot_count INTEGER NOT NULL DEFAULT 0,
  command_count INTEGER NOT NULL DEFAULT 0,
  failed_command_count INTEGER NOT NULL DEFAULT 0,
  event_count INTEGER NOT NULL DEFAULT 0,
  substantive_event_count INTEGER NOT NULL DEFAULT 0,
  empty_heartbeat_count INTEGER NOT NULL DEFAULT 0,
  tool_error_count INTEGER NOT NULL DEFAULT 0,
  other_error_count INTEGER NOT NULL DEFAULT 0,
  input_tokens BIGINT NOT NULL DEFAULT 0,
  output_tokens BIGINT NOT NULL DEFAULT 0,
  cache_read_tokens BIGINT NOT NULL DEFAULT 0,
  total_tokens BIGINT NOT NULL DEFAULT 0,
  primary_harness TEXT NOT NULL DEFAULT '',
  primary_model TEXT NOT NULL DEFAULT '',
  first_window_title TEXT NOT NULL DEFAULT '',
  first_app TEXT NOT NULL DEFAULT '',
  latest_description TEXT NOT NULL DEFAULT '',
  min_span_unix BIGINT NOT NULL DEFAULT 0,
  max_span_unix BIGINT NOT NULL DEFAULT 0,
  last_activity_unix BIGINT NOT NULL DEFAULT 0,
  usage_summary TEXT NOT NULL DEFAULT '',
  manifest_synced INTEGER NOT NULL DEFAULT 0,
  finalized_at TEXT NOT NULL DEFAULT '',
  outcome TEXT NOT NULL DEFAULT '',
  outcome_detail TEXT NOT NULL DEFAULT '',
  min_frame_ts TEXT NOT NULL DEFAULT '',
  max_frame_ts TEXT NOT NULL DEFAULT '',
  preview_seq INTEGER NOT NULL DEFAULT 0,
  preview_branch TEXT NOT NULL DEFAULT '',
  preview_trigger TEXT NOT NULL DEFAULT '',
  preview_app TEXT NOT NULL DEFAULT '',
  preview_window TEXT NOT NULL DEFAULT '',
  preview_has_thumb INTEGER NOT NULL DEFAULT 0,
  preview_ready INTEGER NOT NULL DEFAULT 0,
  feedback_seq BIGINT NOT NULL DEFAULT 0,
  media_purged_at TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS runs_org_created ON runs(org_id, created_unix, id);
CREATE INDEX IF NOT EXISTS runs_org_created_at ON runs(org_id, created_at);
CREATE INDEX IF NOT EXISTS runs_org_unfinalized ON runs(org_id, created_unix ASC, id ASC) WHERE finalized = 0;
CREATE INDEX IF NOT EXISTS runs_org_owner_created ON runs(org_id, lower(owner_email), created_unix DESC, id DESC);
CREATE INDEX IF NOT EXISTS runs_key_active ON runs(org_id, key_id, finalized, created_unix);
CREATE UNIQUE INDEX IF NOT EXISTS runs_org_correlation ON runs(org_id, correlation_id) WHERE correlation_id <> '';
CREATE INDEX IF NOT EXISTS runs_org_session ON runs(org_id, owner_email, session_id, created_unix, id);
CREATE INDEX IF NOT EXISTS runs_org_prev ON runs(org_id, previous_run_id);
CREATE INDEX IF NOT EXISTS runs_org_background ON runs(org_id, is_background, created_unix DESC, id DESC);
CREATE TABLE IF NOT EXISTS commands (
  id TEXT PRIMARY KEY,
  run_id TEXT NOT NULL,
  org_id TEXT NOT NULL,
  seq INTEGER NOT NULL,
  command TEXT NOT NULL,
  truncated INTEGER NOT NULL DEFAULT 0,
  redacted INTEGER NOT NULL DEFAULT 0,
  cwd TEXT NOT NULL DEFAULT '',
  shell TEXT NOT NULL DEFAULT '',
  exit_code INTEGER,
  started_at TEXT NOT NULL,
  duration_ms INTEGER,
  key_id TEXT NOT NULL DEFAULT '',
  note TEXT NOT NULL DEFAULT '',
  branch_id TEXT NOT NULL DEFAULT '',
  parent_branch_id TEXT NOT NULL DEFAULT '',
  fork_kind TEXT NOT NULL DEFAULT '',
  fork_seq INTEGER NOT NULL DEFAULT 0,
  fork_branch TEXT NOT NULL DEFAULT '',
  received_at TEXT NOT NULL DEFAULT '',
  joined INTEGER NOT NULL DEFAULT 0,
  hostname TEXT NOT NULL DEFAULT '',
  UNIQUE (run_id, branch_id, seq)
);
CREATE INDEX IF NOT EXISTS commands_org ON commands(org_id);
CREATE INDEX IF NOT EXISTS commands_run_time ON commands(run_id, started_at);
CREATE INDEX IF NOT EXISTS commands_org_run_time ON commands(org_id, run_id, started_at, seq);
CREATE TABLE IF NOT EXISTS frame_meta (
  run_id TEXT NOT NULL,
  org_id TEXT NOT NULL,
  branch_id TEXT NOT NULL DEFAULT '',
  seq INTEGER NOT NULL,
  app TEXT NOT NULL DEFAULT '',
  url TEXT NOT NULL DEFAULT '',
  window_title TEXT NOT NULL DEFAULT '',
  description TEXT NOT NULL DEFAULT '',
  description_source TEXT NOT NULL DEFAULT '',
  note_origin TEXT NOT NULL DEFAULT '',
  title TEXT NOT NULL DEFAULT '',
  hostname TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (run_id, branch_id, seq)
);
CREATE INDEX IF NOT EXISTS frame_meta_org ON frame_meta(org_id);
CREATE INDEX IF NOT EXISTS frame_meta_org_run_seq ON frame_meta(org_id, run_id, seq);
CREATE TABLE IF NOT EXISTS trace_events (
  id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
  run_id TEXT NOT NULL,
  kind TEXT NOT NULL,
  ts TEXT NOT NULL,
  ts_unix BIGINT NOT NULL DEFAULT 0,
  duration_ms INTEGER NOT NULL DEFAULT 0,
  tool_name TEXT NOT NULL DEFAULT '',
  harness TEXT NOT NULL DEFAULT '',
  model TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT '',
  text TEXT NOT NULL DEFAULT '',
  args TEXT NOT NULL DEFAULT '',
  result TEXT NOT NULL DEFAULT '',
  input_tokens BIGINT NOT NULL DEFAULT 0,
  output_tokens BIGINT NOT NULL DEFAULT 0,
  cache_read_tokens BIGINT NOT NULL DEFAULT 0,
  total_tokens BIGINT NOT NULL DEFAULT 0,
  truncated INTEGER NOT NULL DEFAULT 0,
  redacted INTEGER NOT NULL DEFAULT 0,
  span_id TEXT NOT NULL DEFAULT '',
  hostname TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS trace_events_run ON trace_events(org_id, run_id, ts_unix, id);
CREATE INDEX IF NOT EXISTS trace_events_run_kind ON trace_events(org_id, run_id, kind, ts_unix, id);
CREATE TABLE IF NOT EXISTS meters (
  org_id TEXT NOT NULL,
  key_id TEXT NOT NULL,
  meter TEXT NOT NULL,
  window_unix INTEGER NOT NULL,
  amount INTEGER NOT NULL,
  PRIMARY KEY (org_id, key_id, meter)
);
CREATE TABLE IF NOT EXISTS usage_events (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  org_id TEXT NOT NULL,
  key_id TEXT NOT NULL,
  meter TEXT NOT NULL,
  amount INTEGER NOT NULL,
  at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS usage_events_org_at ON usage_events(org_id, at);
CREATE TABLE IF NOT EXISTS audit_log (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  org_id TEXT NOT NULL,
  key_id TEXT NOT NULL,
  user_id TEXT NOT NULL,
  tool TEXT NOT NULL,
  step_id TEXT NOT NULL,
  bytes INTEGER NOT NULL,
  outcome TEXT NOT NULL DEFAULT '',
  at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS audit_log_org_tool_at ON audit_log(org_id, tool, at);
CREATE INDEX IF NOT EXISTS audit_log_org_at ON audit_log(org_id, at);
CREATE TABLE IF NOT EXISTS stripe_events (
  id TEXT PRIMARY KEY,
  seen_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS storage_gc (
  run_id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
  share_id TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS upload_tokens (
  id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
  run_id TEXT NOT NULL,
  token_hash TEXT NOT NULL UNIQUE,
  expires_at TEXT NOT NULL,
  created_by TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS upload_tokens_run ON upload_tokens(run_id);
CREATE TABLE IF NOT EXISTS org_plugin_subscriptions (
  org_id TEXT NOT NULL,
  plugin_id TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'active',
  enabled INTEGER NOT NULL DEFAULT 1,
  cancel_at_period_end INTEGER NOT NULL DEFAULT 0,
  current_period_end TEXT NOT NULL DEFAULT '',
  trigger_mode TEXT NOT NULL DEFAULT 'smart_auto',
  included_monthly_docs INTEGER NOT NULL DEFAULT 100,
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
CREATE INDEX IF NOT EXISTS org_plugin_subs_stripe_sub ON org_plugin_subscriptions(stripe_sub);
CREATE TABLE IF NOT EXISTS plugin_lastlook_links (
  share_id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
  session_id TEXT NOT NULL,
  created_at TEXT NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS plugin_lastlook_links_org_sess ON plugin_lastlook_links(org_id, session_id);
CREATE TABLE IF NOT EXISTS plugin_share_links (
  plugin_id TEXT NOT NULL,
  share_id TEXT NOT NULL,
  org_id TEXT NOT NULL,
  session_id TEXT NOT NULL,
  created_at TEXT NOT NULL,
  PRIMARY KEY (plugin_id, share_id)
);
CREATE UNIQUE INDEX IF NOT EXISTS plugin_share_links_org_plugin_sess ON plugin_share_links(org_id, plugin_id, session_id);
CREATE TABLE IF NOT EXISTS plugin_group_settings (
  org_id TEXT NOT NULL,
  plugin_id TEXT NOT NULL,
  scope_kind TEXT NOT NULL,
  scope_id TEXT NOT NULL,
  enabled INTEGER NOT NULL DEFAULT 1,
  updated_by TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL,
  PRIMARY KEY (org_id, plugin_id, scope_kind, scope_id)
);
CREATE INDEX IF NOT EXISTS plugin_group_settings_org_plugin ON plugin_group_settings(org_id, plugin_id);
CREATE TABLE IF NOT EXISTS session_publications (
  org_id TEXT NOT NULL,
  session_id TEXT NOT NULL,
  session_revision INTEGER NOT NULL DEFAULT 1,
  run_count INTEGER NOT NULL DEFAULT 0,
  latest_run_id TEXT NOT NULL DEFAULT '',
  last_finalized_unix BIGINT NOT NULL DEFAULT 0,
  published_at TEXT NOT NULL,
  PRIMARY KEY (org_id, session_id)
);
CREATE TABLE IF NOT EXISTS marketplace_outbox (
  id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
  topic TEXT NOT NULL,
  msg_key TEXT NOT NULL,
  headers_json TEXT NOT NULL DEFAULT '{}',
  payload_json TEXT NOT NULL DEFAULT '',
  overflow_key TEXT NOT NULL DEFAULT '',
  attempts INTEGER NOT NULL DEFAULT 0,
  next_attempt_unix BIGINT NOT NULL DEFAULT 0,
  last_error TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  published_at TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS marketplace_outbox_pending ON marketplace_outbox(published_at, next_attempt_unix);
CREATE TABLE IF NOT EXISTS plugin_lastlook_documents (
  org_id TEXT NOT NULL,
  session_id TEXT NOT NULL,
  session_revision INTEGER NOT NULL DEFAULT 1,
  status TEXT NOT NULL DEFAULT 'queued',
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
  run_count INTEGER NOT NULL DEFAULT 0,
  step_count INTEGER NOT NULL DEFAULT 0,
  screenshot_count INTEGER NOT NULL DEFAULT 0,
  verdict TEXT NOT NULL DEFAULT '',
  diff_triage TEXT NOT NULL DEFAULT '',
  tldr TEXT NOT NULL DEFAULT '',
  mermaid_diagram TEXT NOT NULL DEFAULT '',
  sections_json TEXT NOT NULL DEFAULT '{}',
  markdown TEXT NOT NULL DEFAULT '',
  vertex_model TEXT NOT NULL DEFAULT '',
  input_tokens BIGINT NOT NULL DEFAULT 0,
  output_tokens BIGINT NOT NULL DEFAULT 0,
  error_message TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  updated_unix BIGINT NOT NULL DEFAULT 0,
  PRIMARY KEY (org_id, session_id)
);
CREATE INDEX IF NOT EXISTS plugin_lastlook_docs_org_updated ON plugin_lastlook_documents(org_id, updated_unix DESC, session_id DESC);
CREATE INDEX IF NOT EXISTS plugin_lastlook_docs_share_id ON plugin_lastlook_documents(share_id);
CREATE TABLE IF NOT EXISTS plugin_lore_syncs (
  org_id TEXT NOT NULL,
  session_id TEXT NOT NULL,
  session_revision INTEGER NOT NULL DEFAULT 1,
  status TEXT NOT NULL DEFAULT 'queued',
  title TEXT NOT NULL DEFAULT '',
  owner_email TEXT NOT NULL DEFAULT '',
  visibility TEXT NOT NULL DEFAULT 'private',
  discoverability TEXT NOT NULL DEFAULT 'hidden',
  access_set INTEGER NOT NULL DEFAULT 0,
  share_id TEXT NOT NULL DEFAULT '',
  repo_key TEXT NOT NULL DEFAULT '',
  git_repo TEXT NOT NULL DEFAULT '',
  git_branch TEXT NOT NULL DEFAULT '',
  harness TEXT NOT NULL DEFAULT '',
  model_name TEXT NOT NULL DEFAULT '',
  run_count INTEGER NOT NULL DEFAULT 0,
  step_count INTEGER NOT NULL DEFAULT 0,
  screenshot_count INTEGER NOT NULL DEFAULT 0,
  pages_created INTEGER NOT NULL DEFAULT 0,
  pages_updated INTEGER NOT NULL DEFAULT 0,
  summary TEXT NOT NULL DEFAULT '',
  sync_json TEXT NOT NULL DEFAULT '{}',
  markdown TEXT NOT NULL DEFAULT '',
  vertex_model TEXT NOT NULL DEFAULT '',
  input_tokens BIGINT NOT NULL DEFAULT 0,
  output_tokens BIGINT NOT NULL DEFAULT 0,
  error_message TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  updated_unix BIGINT NOT NULL DEFAULT 0,
  PRIMARY KEY (org_id, session_id)
);
CREATE INDEX IF NOT EXISTS plugin_lore_syncs_org_updated ON plugin_lore_syncs(org_id, updated_unix DESC, session_id DESC);
CREATE INDEX IF NOT EXISTS plugin_lore_syncs_share_id ON plugin_lore_syncs(share_id);
CREATE TABLE IF NOT EXISTS plugin_lore_pages (
  org_id TEXT NOT NULL,
  repo_key TEXT NOT NULL,
  slug TEXT NOT NULL,
  share_id TEXT NOT NULL DEFAULT '',
  revision INTEGER NOT NULL DEFAULT 1,
  operation TEXT NOT NULL DEFAULT 'created',
  category TEXT NOT NULL DEFAULT 'Overview',
  title TEXT NOT NULL DEFAULT '',
  summary TEXT NOT NULL DEFAULT '',
  read_time TEXT NOT NULL DEFAULT '3 min read',
  owner_email TEXT NOT NULL DEFAULT '',
  visibility TEXT NOT NULL DEFAULT 'private',
  discoverability TEXT NOT NULL DEFAULT 'hidden',
  access_set INTEGER NOT NULL DEFAULT 0,
  last_session_id TEXT NOT NULL DEFAULT '',
  session_count INTEGER NOT NULL DEFAULT 1,
  page_json TEXT NOT NULL DEFAULT '{}',
  markdown TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  updated_unix BIGINT NOT NULL DEFAULT 0,
  PRIMARY KEY (org_id, repo_key, slug)
);
CREATE INDEX IF NOT EXISTS plugin_lore_pages_org_updated ON plugin_lore_pages(org_id, updated_unix DESC);
CREATE INDEX IF NOT EXISTS plugin_lore_pages_share_id ON plugin_lore_pages(share_id);
CREATE TABLE IF NOT EXISTS plugin_stride_documents (
  org_id TEXT NOT NULL,
  session_id TEXT NOT NULL,
  share_id TEXT NOT NULL DEFAULT '',
  session_revision INTEGER NOT NULL DEFAULT 1,
  status TEXT NOT NULL DEFAULT 'queued',
  title TEXT NOT NULL DEFAULT '',
  owner_email TEXT NOT NULL DEFAULT '',
  visibility TEXT NOT NULL DEFAULT 'private',
  discoverability TEXT NOT NULL DEFAULT 'hidden',
  access_set INTEGER NOT NULL DEFAULT 0,
  git_repo TEXT NOT NULL DEFAULT '',
  git_branch TEXT NOT NULL DEFAULT '',
  harness TEXT NOT NULL DEFAULT '',
  model_name TEXT NOT NULL DEFAULT '',
  run_count INTEGER NOT NULL DEFAULT 0,
  step_count INTEGER NOT NULL DEFAULT 0,
  screenshot_count INTEGER NOT NULL DEFAULT 0,
  score INTEGER NOT NULL DEFAULT 0,
  recoverable_seconds INTEGER NOT NULL DEFAULT 0,
  avoidable_calls INTEGER NOT NULL DEFAULT 0,
  verdict TEXT NOT NULL DEFAULT '',
  hotspots_json TEXT NOT NULL DEFAULT '[]',
  tldr TEXT NOT NULL DEFAULT '',
  mermaid_diagram TEXT NOT NULL DEFAULT '',
  sections_json TEXT NOT NULL DEFAULT '{}',
  markdown TEXT NOT NULL DEFAULT '',
  agents_md TEXT NOT NULL DEFAULT '',
  vertex_model TEXT NOT NULL DEFAULT '',
  input_tokens BIGINT NOT NULL DEFAULT 0,
  output_tokens BIGINT NOT NULL DEFAULT 0,
  error_message TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  updated_unix BIGINT NOT NULL DEFAULT 0,
  PRIMARY KEY (org_id, session_id)
);
CREATE INDEX IF NOT EXISTS plugin_stride_docs_org_updated ON plugin_stride_documents(org_id, updated_unix DESC, session_id DESC);
CREATE INDEX IF NOT EXISTS plugin_stride_docs_share_id ON plugin_stride_documents(share_id);
CREATE TABLE IF NOT EXISTS plugin_audit_documents (
  org_id TEXT NOT NULL,
  plugin_id TEXT NOT NULL,
  session_id TEXT NOT NULL,
  session_revision INTEGER NOT NULL DEFAULT 1,
  status TEXT NOT NULL DEFAULT 'queued',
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
  run_count INTEGER NOT NULL DEFAULT 0,
  step_count INTEGER NOT NULL DEFAULT 0,
  screenshot_count INTEGER NOT NULL DEFAULT 0,
  score INTEGER NOT NULL DEFAULT 0,
  verdict TEXT NOT NULL DEFAULT '',
  summary TEXT NOT NULL DEFAULT '',
  frameworks_json TEXT NOT NULL DEFAULT '[]',
  sections_json TEXT NOT NULL DEFAULT '{}',
  markdown TEXT NOT NULL DEFAULT '',
  attestation_json TEXT NOT NULL DEFAULT '{}',
  redacted_frames_json TEXT NOT NULL DEFAULT '{}',
  vertex_model TEXT NOT NULL DEFAULT '',
  input_tokens BIGINT NOT NULL DEFAULT 0,
  output_tokens BIGINT NOT NULL DEFAULT 0,
  error_message TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  updated_unix BIGINT NOT NULL DEFAULT 0,
  PRIMARY KEY (org_id, plugin_id, session_id)
);
CREATE INDEX IF NOT EXISTS plugin_audit_docs_org_plugin_updated ON plugin_audit_documents(org_id, plugin_id, updated_unix DESC, session_id DESC);
CREATE INDEX IF NOT EXISTS plugin_audit_docs_share_id ON plugin_audit_documents(plugin_id, share_id);
CREATE TABLE IF NOT EXISTS plugin_schemawatch_documents (
  org_id TEXT NOT NULL,
  session_id TEXT NOT NULL,
  share_id TEXT NOT NULL DEFAULT '',
  session_revision INTEGER NOT NULL DEFAULT 1,
  status TEXT NOT NULL DEFAULT 'queued',
  title TEXT NOT NULL DEFAULT '',
  owner_email TEXT NOT NULL DEFAULT '',
  visibility TEXT NOT NULL DEFAULT 'private',
  discoverability TEXT NOT NULL DEFAULT 'hidden',
  access_set INTEGER NOT NULL DEFAULT 0,
  git_repo TEXT NOT NULL DEFAULT '',
  git_branch TEXT NOT NULL DEFAULT '',
  harness TEXT NOT NULL DEFAULT '',
  model_name TEXT NOT NULL DEFAULT '',
  run_count INTEGER NOT NULL DEFAULT 0,
  step_count INTEGER NOT NULL DEFAULT 0,
  screenshot_count INTEGER NOT NULL DEFAULT 0,
  score INTEGER NOT NULL DEFAULT 0,
  breaking_count INTEGER NOT NULL DEFAULT 0,
  migration_count INTEGER NOT NULL DEFAULT 0,
  drift_count INTEGER NOT NULL DEFAULT 0,
  verdict TEXT NOT NULL DEFAULT '',
  surfaces_json TEXT NOT NULL DEFAULT '[]',
  tldr TEXT NOT NULL DEFAULT '',
  mermaid_diagram TEXT NOT NULL DEFAULT '',
  sections_json TEXT NOT NULL DEFAULT '{}',
  markdown TEXT NOT NULL DEFAULT '',
  upgrade_notes TEXT NOT NULL DEFAULT '',
  vertex_model TEXT NOT NULL DEFAULT '',
  input_tokens BIGINT NOT NULL DEFAULT 0,
  output_tokens BIGINT NOT NULL DEFAULT 0,
  error_message TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  updated_unix BIGINT NOT NULL DEFAULT 0,
  PRIMARY KEY (org_id, session_id)
);
CREATE INDEX IF NOT EXISTS plugin_schemawatch_docs_org_updated ON plugin_schemawatch_documents(org_id, updated_unix DESC, session_id DESC);
CREATE INDEX IF NOT EXISTS plugin_schemawatch_docs_share_id ON plugin_schemawatch_documents(share_id);
CREATE TABLE IF NOT EXISTS plugin_debtradar_documents (
  org_id TEXT NOT NULL,
  session_id TEXT NOT NULL,
  share_id TEXT NOT NULL DEFAULT '',
  session_revision INTEGER NOT NULL DEFAULT 1,
  status TEXT NOT NULL DEFAULT 'queued',
  title TEXT NOT NULL DEFAULT '',
  owner_email TEXT NOT NULL DEFAULT '',
  visibility TEXT NOT NULL DEFAULT 'private',
  discoverability TEXT NOT NULL DEFAULT 'hidden',
  access_set INTEGER NOT NULL DEFAULT 0,
  git_repo TEXT NOT NULL DEFAULT '',
  git_branch TEXT NOT NULL DEFAULT '',
  harness TEXT NOT NULL DEFAULT '',
  model_name TEXT NOT NULL DEFAULT '',
  run_count INTEGER NOT NULL DEFAULT 0,
  step_count INTEGER NOT NULL DEFAULT 0,
  screenshot_count INTEGER NOT NULL DEFAULT 0,
  score INTEGER NOT NULL DEFAULT 0,
  shortcut_count INTEGER NOT NULL DEFAULT 0,
  unlogged_count INTEGER NOT NULL DEFAULT 0,
  paydown_minutes INTEGER NOT NULL DEFAULT 0,
  verdict TEXT NOT NULL DEFAULT '',
  hotspots_json TEXT NOT NULL DEFAULT '[]',
  tldr TEXT NOT NULL DEFAULT '',
  mermaid_diagram TEXT NOT NULL DEFAULT '',
  sections_json TEXT NOT NULL DEFAULT '{}',
  markdown TEXT NOT NULL DEFAULT '',
  checklist_md TEXT NOT NULL DEFAULT '',
  vertex_model TEXT NOT NULL DEFAULT '',
  input_tokens BIGINT NOT NULL DEFAULT 0,
  output_tokens BIGINT NOT NULL DEFAULT 0,
  error_message TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  updated_unix BIGINT NOT NULL DEFAULT 0,
  PRIMARY KEY (org_id, session_id)
);
CREATE INDEX IF NOT EXISTS plugin_debtradar_docs_org_updated ON plugin_debtradar_documents(org_id, updated_unix DESC, session_id DESC);
CREATE INDEX IF NOT EXISTS plugin_debtradar_docs_share_id ON plugin_debtradar_documents(share_id);
CREATE TABLE IF NOT EXISTS plugin_polygraph_documents (
  org_id TEXT NOT NULL,
  session_id TEXT NOT NULL,
  share_id TEXT NOT NULL DEFAULT '',
  session_revision INTEGER NOT NULL DEFAULT 1,
  status TEXT NOT NULL DEFAULT 'queued',
  title TEXT NOT NULL DEFAULT '',
  owner_email TEXT NOT NULL DEFAULT '',
  visibility TEXT NOT NULL DEFAULT 'private',
  discoverability TEXT NOT NULL DEFAULT 'hidden',
  access_set INTEGER NOT NULL DEFAULT 0,
  git_repo TEXT NOT NULL DEFAULT '',
  git_branch TEXT NOT NULL DEFAULT '',
  harness TEXT NOT NULL DEFAULT '',
  model_name TEXT NOT NULL DEFAULT '',
  run_count INTEGER NOT NULL DEFAULT 0,
  step_count INTEGER NOT NULL DEFAULT 0,
  screenshot_count INTEGER NOT NULL DEFAULT 0,
  score INTEGER NOT NULL DEFAULT 0,
  anomaly_count INTEGER NOT NULL DEFAULT 0,
  contradiction_count INTEGER NOT NULL DEFAULT 0,
  tamper_count INTEGER NOT NULL DEFAULT 0,
  verdict TEXT NOT NULL DEFAULT '',
  hotspots_json TEXT NOT NULL DEFAULT '[]',
  tldr TEXT NOT NULL DEFAULT '',
  mermaid_diagram TEXT NOT NULL DEFAULT '',
  sections_json TEXT NOT NULL DEFAULT '{}',
  markdown TEXT NOT NULL DEFAULT '',
  checklist_md TEXT NOT NULL DEFAULT '',
  vertex_model TEXT NOT NULL DEFAULT '',
  input_tokens BIGINT NOT NULL DEFAULT 0,
  output_tokens BIGINT NOT NULL DEFAULT 0,
  error_message TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  updated_unix BIGINT NOT NULL DEFAULT 0,
  PRIMARY KEY (org_id, session_id)
);
CREATE INDEX IF NOT EXISTS plugin_polygraph_docs_org_updated ON plugin_polygraph_documents(org_id, updated_unix DESC, session_id DESC);
CREATE INDEX IF NOT EXISTS plugin_polygraph_docs_share_id ON plugin_polygraph_documents(share_id);
CREATE TABLE IF NOT EXISTS plugin_guidecraft_documents (
  org_id TEXT NOT NULL,
  session_id TEXT NOT NULL,
  share_id TEXT NOT NULL DEFAULT '',
  session_revision INTEGER NOT NULL DEFAULT 1,
  status TEXT NOT NULL DEFAULT 'queued',
  title TEXT NOT NULL DEFAULT '',
  owner_email TEXT NOT NULL DEFAULT '',
  visibility TEXT NOT NULL DEFAULT 'private',
  discoverability TEXT NOT NULL DEFAULT 'hidden',
  access_set INTEGER NOT NULL DEFAULT 0,
  git_repo TEXT NOT NULL DEFAULT '',
  git_branch TEXT NOT NULL DEFAULT '',
  harness TEXT NOT NULL DEFAULT '',
  model_name TEXT NOT NULL DEFAULT '',
  run_count INTEGER NOT NULL DEFAULT 0,
  step_count INTEGER NOT NULL DEFAULT 0,
  screenshot_count INTEGER NOT NULL DEFAULT 0,
  readiness_score INTEGER NOT NULL DEFAULT 0,
  guide_step_count INTEGER NOT NULL DEFAULT 0,
  audience TEXT NOT NULL DEFAULT '',
  verdict TEXT NOT NULL DEFAULT '',
  summary TEXT NOT NULL DEFAULT '',
  sections_json TEXT NOT NULL DEFAULT '{}',
  markdown TEXT NOT NULL DEFAULT '',
  embed_html TEXT NOT NULL DEFAULT '',
  redacted_frames_json TEXT NOT NULL DEFAULT '{}',
  vertex_model TEXT NOT NULL DEFAULT '',
  input_tokens BIGINT NOT NULL DEFAULT 0,
  output_tokens BIGINT NOT NULL DEFAULT 0,
  error_message TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  updated_unix BIGINT NOT NULL DEFAULT 0,
  PRIMARY KEY (org_id, session_id)
);
CREATE INDEX IF NOT EXISTS plugin_guidecraft_docs_org_updated ON plugin_guidecraft_documents(org_id, updated_unix DESC, session_id DESC);
CREATE INDEX IF NOT EXISTS plugin_guidecraft_docs_share_id ON plugin_guidecraft_documents(share_id);
CREATE TABLE IF NOT EXISTS plugin_shiplog_documents (
  org_id TEXT NOT NULL,
  session_id TEXT NOT NULL,
  share_id TEXT NOT NULL DEFAULT '',
  session_revision INTEGER NOT NULL DEFAULT 1,
  status TEXT NOT NULL DEFAULT 'queued',
  title TEXT NOT NULL DEFAULT '',
  release_headline TEXT NOT NULL DEFAULT '',
  version_tag TEXT NOT NULL DEFAULT '',
  change_kind TEXT NOT NULL DEFAULT 'feature',
  pushed_or_pr INTEGER NOT NULL DEFAULT 0,
  owner_email TEXT NOT NULL DEFAULT '',
  visibility TEXT NOT NULL DEFAULT 'private',
  discoverability TEXT NOT NULL DEFAULT 'hidden',
  access_set INTEGER NOT NULL DEFAULT 0,
  repo_key TEXT NOT NULL DEFAULT '',
  git_repo TEXT NOT NULL DEFAULT '',
  git_branch TEXT NOT NULL DEFAULT '',
  harness TEXT NOT NULL DEFAULT '',
  model_name TEXT NOT NULL DEFAULT '',
  run_count INTEGER NOT NULL DEFAULT 0,
  step_count INTEGER NOT NULL DEFAULT 0,
  screenshot_count INTEGER NOT NULL DEFAULT 0,
  highlight_count INTEGER NOT NULL DEFAULT 0,
  breaking_count INTEGER NOT NULL DEFAULT 0,
  summary TEXT NOT NULL DEFAULT '',
  mermaid_diagram TEXT NOT NULL DEFAULT '',
  sections_json TEXT NOT NULL DEFAULT '{}',
  customer_markdown TEXT NOT NULL DEFAULT '',
  enablement_markdown TEXT NOT NULL DEFAULT '',
  engineering_markdown TEXT NOT NULL DEFAULT '',
  markdown TEXT NOT NULL DEFAULT '',
  redacted_frames_json TEXT NOT NULL DEFAULT '{}',
  vertex_model TEXT NOT NULL DEFAULT '',
  input_tokens BIGINT NOT NULL DEFAULT 0,
  output_tokens BIGINT NOT NULL DEFAULT 0,
  error_message TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  updated_unix BIGINT NOT NULL DEFAULT 0,
  PRIMARY KEY (org_id, session_id)
);
CREATE INDEX IF NOT EXISTS plugin_shiplog_docs_org_updated ON plugin_shiplog_documents(org_id, updated_unix DESC, session_id DESC);
CREATE INDEX IF NOT EXISTS plugin_shiplog_docs_repo_updated ON plugin_shiplog_documents(org_id, repo_key, updated_unix DESC);
CREATE INDEX IF NOT EXISTS plugin_shiplog_docs_share_id ON plugin_shiplog_documents(share_id);
CREATE TABLE IF NOT EXISTS plugin_techradar_sweeps (
  org_id TEXT NOT NULL,
  session_id TEXT NOT NULL,
  share_id TEXT NOT NULL DEFAULT '',
  session_revision INTEGER NOT NULL DEFAULT 1,
  status TEXT NOT NULL DEFAULT 'queued',
  title TEXT NOT NULL DEFAULT '',
  owner_email TEXT NOT NULL DEFAULT '',
  visibility TEXT NOT NULL DEFAULT 'private',
  discoverability TEXT NOT NULL DEFAULT 'hidden',
  access_set INTEGER NOT NULL DEFAULT 0,
  repo_key TEXT NOT NULL DEFAULT '',
  git_repo TEXT NOT NULL DEFAULT '',
  git_branch TEXT NOT NULL DEFAULT '',
  harness TEXT NOT NULL DEFAULT '',
  model_name TEXT NOT NULL DEFAULT '',
  run_count INTEGER NOT NULL DEFAULT 0,
  step_count INTEGER NOT NULL DEFAULT 0,
  screenshot_count INTEGER NOT NULL DEFAULT 0,
  blips_created INTEGER NOT NULL DEFAULT 0,
  blips_moved INTEGER NOT NULL DEFAULT 0,
  blips_updated INTEGER NOT NULL DEFAULT 0,
  migrations_count INTEGER NOT NULL DEFAULT 0,
  summary TEXT NOT NULL DEFAULT '',
  sweep_json TEXT NOT NULL DEFAULT '{}',
  markdown TEXT NOT NULL DEFAULT '',
  vertex_model TEXT NOT NULL DEFAULT '',
  input_tokens BIGINT NOT NULL DEFAULT 0,
  output_tokens BIGINT NOT NULL DEFAULT 0,
  error_message TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  updated_unix BIGINT NOT NULL DEFAULT 0,
  PRIMARY KEY (org_id, session_id)
);
CREATE INDEX IF NOT EXISTS plugin_techradar_sweeps_org_updated ON plugin_techradar_sweeps(org_id, updated_unix DESC, session_id DESC);
CREATE INDEX IF NOT EXISTS plugin_techradar_sweeps_share_id ON plugin_techradar_sweeps(share_id);
CREATE TABLE IF NOT EXISTS plugin_techradar_blips (
  org_id TEXT NOT NULL,
  tech_key TEXT NOT NULL,
  share_id TEXT NOT NULL DEFAULT '',
  revision INTEGER NOT NULL DEFAULT 1,
  name TEXT NOT NULL DEFAULT '',
  quadrant TEXT NOT NULL DEFAULT 'languages_frameworks',
  ring TEXT NOT NULL DEFAULT 'prototyping',
  previous_ring TEXT NOT NULL DEFAULT '',
  movement TEXT NOT NULL DEFAULT 'new',
  confidence INTEGER NOT NULL DEFAULT 75,
  migrating_to TEXT NOT NULL DEFAULT '',
  version_hint TEXT NOT NULL DEFAULT '',
  summary TEXT NOT NULL DEFAULT '',
  owner_email TEXT NOT NULL DEFAULT '',
  visibility TEXT NOT NULL DEFAULT 'private',
  discoverability TEXT NOT NULL DEFAULT 'hidden',
  access_set INTEGER NOT NULL DEFAULT 0,
  first_session_id TEXT NOT NULL DEFAULT '',
  last_session_id TEXT NOT NULL DEFAULT '',
  last_repo_key TEXT NOT NULL DEFAULT '',
  session_count INTEGER NOT NULL DEFAULT 1,
  repo_count INTEGER NOT NULL DEFAULT 1,
  repos_json TEXT NOT NULL DEFAULT '[]',
  blip_json TEXT NOT NULL DEFAULT '{}',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  updated_unix BIGINT NOT NULL DEFAULT 0,
  PRIMARY KEY (org_id, tech_key)
);
CREATE INDEX IF NOT EXISTS plugin_techradar_blips_org_updated ON plugin_techradar_blips(org_id, updated_unix DESC);
CREATE INDEX IF NOT EXISTS plugin_techradar_blips_share_id ON plugin_techradar_blips(share_id);
CREATE TABLE IF NOT EXISTS plugin_testforge_documents (
  org_id TEXT NOT NULL,
  session_id TEXT NOT NULL,
  share_id TEXT NOT NULL DEFAULT '',
  session_revision INTEGER NOT NULL DEFAULT 1,
  status TEXT NOT NULL DEFAULT 'queued',
  title TEXT NOT NULL DEFAULT '',
  owner_email TEXT NOT NULL DEFAULT '',
  visibility TEXT NOT NULL DEFAULT 'private',
  discoverability TEXT NOT NULL DEFAULT 'hidden',
  access_set INTEGER NOT NULL DEFAULT 0,
  git_repo TEXT NOT NULL DEFAULT '',
  git_branch TEXT NOT NULL DEFAULT '',
  harness TEXT NOT NULL DEFAULT '',
  model_name TEXT NOT NULL DEFAULT '',
  run_count INTEGER NOT NULL DEFAULT 0,
  step_count INTEGER NOT NULL DEFAULT 0,
  screenshot_count INTEGER NOT NULL DEFAULT 0,
  score INTEGER NOT NULL DEFAULT 0,
  verdict TEXT NOT NULL DEFAULT '',
  e2e_count INTEGER NOT NULL DEFAULT 0,
  unit_count INTEGER NOT NULL DEFAULT 0,
  regression_count INTEGER NOT NULL DEFAULT 0,
  primary_stack TEXT NOT NULL DEFAULT '',
  tldr TEXT NOT NULL DEFAULT '',
  mermaid_diagram TEXT NOT NULL DEFAULT '',
  sections_json TEXT NOT NULL DEFAULT '{}',
  playwright_spec TEXT NOT NULL DEFAULT '',
  cypress_spec TEXT NOT NULL DEFAULT '',
  unit_test_code TEXT NOT NULL DEFAULT '',
  markdown TEXT NOT NULL DEFAULT '',
  vertex_model TEXT NOT NULL DEFAULT '',
  input_tokens BIGINT NOT NULL DEFAULT 0,
  output_tokens BIGINT NOT NULL DEFAULT 0,
  error_message TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  updated_unix BIGINT NOT NULL DEFAULT 0,
  PRIMARY KEY (org_id, session_id)
);
CREATE INDEX IF NOT EXISTS plugin_testforge_docs_org_updated ON plugin_testforge_documents(org_id, updated_unix DESC, session_id DESC);
CREATE INDEX IF NOT EXISTS plugin_testforge_docs_share_id ON plugin_testforge_documents(share_id);

CREATE TABLE IF NOT EXISTS plugin_comments (
  id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
  plugin_id TEXT NOT NULL,
  target_id TEXT NOT NULL,
  task_id TEXT NOT NULL DEFAULT '',
  anchor_kind TEXT NOT NULL DEFAULT '',
  anchor_id TEXT NOT NULL DEFAULT '',
  anchor_label TEXT NOT NULL DEFAULT '',
  selected_text TEXT NOT NULL DEFAULT '',
  selection_start INTEGER NOT NULL DEFAULT 0,
  selection_end INTEGER NOT NULL DEFAULT 0,
  anchor_x REAL NOT NULL DEFAULT 0,
  anchor_y REAL NOT NULL DEFAULT 0,
  author TEXT NOT NULL DEFAULT '',
  author_kind TEXT NOT NULL DEFAULT 'human',
  text TEXT NOT NULL,
  created_at TEXT NOT NULL,
  created_unix BIGINT NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS plugin_comments_org_target ON plugin_comments(org_id, plugin_id, target_id, created_unix ASC, id ASC);

CREATE TABLE IF NOT EXISTS plugin_media_annotations (
  org_id TEXT NOT NULL,
  plugin_id TEXT NOT NULL,
  target_id TEXT NOT NULL,
  media_key TEXT NOT NULL,
  media_label TEXT NOT NULL DEFAULT '',
  strokes_json TEXT NOT NULL DEFAULT '[]',
  version INTEGER NOT NULL DEFAULT 1,
  updated_by TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL,
  updated_unix BIGINT NOT NULL DEFAULT 0,
  PRIMARY KEY (org_id, plugin_id, target_id, media_key)
);
CREATE INDEX IF NOT EXISTS plugin_media_annotations_target ON plugin_media_annotations(org_id, plugin_id, target_id);

CREATE TABLE IF NOT EXISTS plugin_task_states (
  org_id TEXT NOT NULL,
  plugin_id TEXT NOT NULL,
  target_id TEXT NOT NULL,
  task_id TEXT NOT NULL,
  done INTEGER NOT NULL DEFAULT 0,
  resolution_note TEXT NOT NULL DEFAULT '',
  updated_by TEXT NOT NULL DEFAULT '',
  updated_by_kind TEXT NOT NULL DEFAULT 'human',
  updated_at TEXT NOT NULL,
  updated_unix BIGINT NOT NULL DEFAULT 0,
  PRIMARY KEY (org_id, plugin_id, target_id, task_id)
);
CREATE INDEX IF NOT EXISTS plugin_task_states_org_target ON plugin_task_states(org_id, plugin_id, target_id);

CREATE TABLE IF NOT EXISTS marketplace_runtime_leases (
  lease_key TEXT PRIMARY KEY,
  holder_id TEXT NOT NULL DEFAULT '',
  revision_name TEXT NOT NULL DEFAULT '',
  started_unix BIGINT NOT NULL DEFAULT 0,
  heartbeat_unix BIGINT NOT NULL DEFAULT 0,
  lease_until_unix BIGINT NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS oauth_clients (
  client_id TEXT PRIMARY KEY,
  client_name TEXT NOT NULL DEFAULT '',
  redirect_uris_json TEXT NOT NULL DEFAULT '[]',
  registration_kind TEXT NOT NULL DEFAULT 'dcr',
  created_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS oauth_codes (
  code_hash TEXT PRIMARY KEY,
  client_id TEXT NOT NULL,
  user_email TEXT NOT NULL,
  org_id TEXT NOT NULL,
  redirect_uri TEXT NOT NULL,
  resource TEXT NOT NULL DEFAULT '',
  scopes TEXT NOT NULL,
  code_challenge TEXT NOT NULL,
  code_challenge_method TEXT NOT NULL DEFAULT 'S256',
  expires_unix BIGINT NOT NULL,
  used INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL,
  label TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS oauth_codes_org ON oauth_codes(org_id, expires_unix);
CREATE TABLE IF NOT EXISTS oauth_tokens (
  id TEXT PRIMARY KEY,
  family_id TEXT NOT NULL,
  org_id TEXT NOT NULL,
  user_email TEXT NOT NULL,
  client_id TEXT NOT NULL,
  resource TEXT NOT NULL DEFAULT '',
  scopes TEXT NOT NULL,
  access_hash TEXT NOT NULL UNIQUE,
  refresh_hash TEXT NOT NULL UNIQUE,
  access_expires_unix BIGINT NOT NULL,
  refresh_expires_unix BIGINT NOT NULL,
  revoked INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL,
  last_used_at TEXT NOT NULL DEFAULT '',
  label TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS oauth_tokens_org ON oauth_tokens(org_id, revoked);
CREATE INDEX IF NOT EXISTS oauth_tokens_family ON oauth_tokens(family_id);
CREATE TABLE IF NOT EXISTS enterprise_inquiries (
  id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
  org_name TEXT NOT NULL DEFAULT '',
  submitted_by_email TEXT NOT NULL DEFAULT '',
  contact_name TEXT NOT NULL,
  work_email TEXT NOT NULL,
  company_name TEXT NOT NULL,
  role_title TEXT NOT NULL DEFAULT '',
  seats_needed TEXT NOT NULL,
  monthly_volume TEXT NOT NULL DEFAULT '',
  coding_agents_json TEXT NOT NULL DEFAULT '[]',
  capabilities_json TEXT NOT NULL DEFAULT '[]',
  retention_needs TEXT NOT NULL DEFAULT '',
  sso_provider TEXT NOT NULL DEFAULT '',
  deployment_model TEXT NOT NULL DEFAULT '',
  timeline TEXT NOT NULL,
  billing_preference TEXT NOT NULL DEFAULT '',
  notes TEXT NOT NULL DEFAULT '',
  snapshot_json TEXT NOT NULL DEFAULT '{}',
  status TEXT NOT NULL DEFAULT 'new',
  admin_notes TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS enterprise_inquiries_org_created ON enterprise_inquiries(org_id, created_at DESC);
CREATE INDEX IF NOT EXISTS enterprise_inquiries_created ON enterprise_inquiries(created_at DESC);

CREATE TABLE IF NOT EXISTS demo_requests (
  id TEXT PRIMARY KEY,
  contact_name TEXT NOT NULL,
  work_email TEXT NOT NULL DEFAULT '',
  company_name TEXT NOT NULL DEFAULT '',
  features_json TEXT NOT NULL DEFAULT '[]',
  features_other TEXT NOT NULL DEFAULT '',
  agents_json TEXT NOT NULL DEFAULT '[]',
  agents_other TEXT NOT NULL DEFAULT '',
  use_cases_json TEXT NOT NULL DEFAULT '[]',
  use_cases_other TEXT NOT NULL DEFAULT '',
  team_size TEXT NOT NULL DEFAULT '',
  notes TEXT NOT NULL DEFAULT '',
  org_id TEXT NOT NULL DEFAULT '',
  submitted_by_email TEXT NOT NULL DEFAULT '',
  source_referrer TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT 'new',
  admin_notes TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS demo_requests_created ON demo_requests(created_at DESC);
CREATE INDEX IF NOT EXISTS demo_requests_status_created ON demo_requests(status, created_at DESC);

CREATE TABLE IF NOT EXISTS plugin_skilled_documents (
  org_id TEXT NOT NULL,
  session_id TEXT NOT NULL,
  share_id TEXT NOT NULL DEFAULT '',
  source_session_ids_json TEXT NOT NULL DEFAULT '[]',
  source_session_count INTEGER NOT NULL DEFAULT 1,
  session_revision INTEGER NOT NULL DEFAULT 1,
  status TEXT NOT NULL DEFAULT 'queued',
  skill_name TEXT NOT NULL DEFAULT '',
  title TEXT NOT NULL DEFAULT '',
  description TEXT NOT NULL DEFAULT '',
  recommended_scope TEXT NOT NULL DEFAULT 'repository',
  custom_focus TEXT NOT NULL DEFAULT '',
  owner_email TEXT NOT NULL DEFAULT '',
  visibility TEXT NOT NULL DEFAULT 'private',
  discoverability TEXT NOT NULL DEFAULT 'hidden',
  access_set INTEGER NOT NULL DEFAULT 0,
  git_repo TEXT NOT NULL DEFAULT '',
  git_branch TEXT NOT NULL DEFAULT '',
  harness TEXT NOT NULL DEFAULT '',
  model_name TEXT NOT NULL DEFAULT '',
  run_count INTEGER NOT NULL DEFAULT 0,
  step_count INTEGER NOT NULL DEFAULT 0,
  quality_score INTEGER NOT NULL DEFAULT 0,
  skill_step_count INTEGER NOT NULL DEFAULT 0,
  guardrail_count INTEGER NOT NULL DEFAULT 0,
  verdict TEXT NOT NULL DEFAULT '',
  summary TEXT NOT NULL DEFAULT '',
  sections_json TEXT NOT NULL DEFAULT '{}',
  markdown TEXT NOT NULL DEFAULT '',
  vertex_model TEXT NOT NULL DEFAULT '',
  input_tokens BIGINT NOT NULL DEFAULT 0,
  output_tokens BIGINT NOT NULL DEFAULT 0,
  error_message TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  updated_unix BIGINT NOT NULL DEFAULT 0,
  PRIMARY KEY (org_id, session_id)
);
CREATE INDEX IF NOT EXISTS plugin_skilled_docs_org_updated ON plugin_skilled_documents(org_id, updated_unix DESC, session_id DESC);
CREATE INDEX IF NOT EXISTS plugin_skilled_docs_share_id ON plugin_skilled_documents(share_id);

CREATE TABLE IF NOT EXISTS memory_chunks (
  org_id TEXT NOT NULL,
  chunk_id TEXT NOT NULL,
  source_kind TEXT NOT NULL,
  source_id TEXT NOT NULL,
  run_id TEXT NOT NULL DEFAULT '',
  session_id TEXT NOT NULL DEFAULT '',
  share_id TEXT NOT NULL DEFAULT '',
  owner_email TEXT NOT NULL DEFAULT '',
  visibility TEXT NOT NULL DEFAULT 'private',
  discoverability TEXT NOT NULL DEFAULT 'hidden',
  git_repo TEXT NOT NULL DEFAULT '',
  git_branch TEXT NOT NULL DEFAULT '',
  harness TEXT NOT NULL DEFAULT '',
  model TEXT NOT NULL DEFAULT '',
  section TEXT NOT NULL DEFAULT '',
  title TEXT NOT NULL DEFAULT '',
  content TEXT NOT NULL DEFAULT '',
  content_hash TEXT NOT NULL DEFAULT '',
  step_href TEXT NOT NULL DEFAULT '',
  embedding_model TEXT NOT NULL DEFAULT '',
  embedding_dim INTEGER NOT NULL DEFAULT 0,
  embedding_blob BLOB,
  created_at TEXT NOT NULL,
  created_unix BIGINT NOT NULL DEFAULT 0,
  updated_unix BIGINT NOT NULL DEFAULT 0,
  PRIMARY KEY (org_id, chunk_id)
);
CREATE INDEX IF NOT EXISTS memory_chunks_org_source ON memory_chunks(org_id, source_kind, source_id);
CREATE INDEX IF NOT EXISTS memory_chunks_org_run ON memory_chunks(org_id, run_id);
CREATE INDEX IF NOT EXISTS memory_chunks_org_session ON memory_chunks(org_id, session_id);
CREATE INDEX IF NOT EXISTS memory_chunks_org_updated ON memory_chunks(org_id, updated_unix DESC, chunk_id DESC);

CREATE TABLE IF NOT EXISTS local_users (
  email TEXT PRIMARY KEY,
  org_id TEXT NOT NULL DEFAULT '',
  display_name TEXT NOT NULL DEFAULT '',
  password_hash TEXT NOT NULL,
  role TEXT NOT NULL DEFAULT 'member',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS relay_instances (
  id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
  name TEXT NOT NULL,
  base_url TEXT NOT NULL,
  key_prefix TEXT NOT NULL,
  last4 TEXT NOT NULL,
  key_hash TEXT NOT NULL UNIQUE,
  created_by_email TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  last_used_at TEXT NOT NULL DEFAULT '',
  revoked INTEGER NOT NULL DEFAULT 0,
  revoked_at TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS relay_instances_org_created ON relay_instances(org_id, created_at DESC);
CREATE INDEX IF NOT EXISTS relay_instances_prefix ON relay_instances(key_prefix);

CREATE TABLE IF NOT EXISTS relay_badges (
  id TEXT PRIMARY KEY,
  instance_id TEXT NOT NULL,
  org_id TEXT NOT NULL,
  kind TEXT NOT NULL DEFAULT 'lastlook',
  external_share_id TEXT NOT NULL,
  target_path TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'queued',
  verdict TEXT NOT NULL DEFAULT '',
  score INTEGER NOT NULL DEFAULT 0,
  score_set INTEGER NOT NULL DEFAULT 0,
  primary_count INTEGER NOT NULL DEFAULT 0,
  secondary_count INTEGER NOT NULL DEFAULT 0,
  tertiary_count INTEGER NOT NULL DEFAULT 0,
  updated_unix BIGINT NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  UNIQUE(instance_id, kind, external_share_id)
);
CREATE INDEX IF NOT EXISTS relay_badges_instance ON relay_badges(instance_id, updated_unix DESC);

CREATE INDEX IF NOT EXISTS members_email_lower ON members(lower(email));

CREATE TABLE IF NOT EXISTS org_invites (
  id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
  token TEXT NOT NULL DEFAULT '',
  token_hash TEXT NOT NULL UNIQUE,
  token_prefix TEXT NOT NULL DEFAULT '',
  label TEXT NOT NULL DEFAULT '',
  role TEXT NOT NULL DEFAULT 'member',
  max_uses INTEGER NOT NULL DEFAULT 0,
  uses_count INTEGER NOT NULL DEFAULT 0,
  expires_at TEXT NOT NULL DEFAULT '',
  created_by_email TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  revoked INTEGER NOT NULL DEFAULT 0,
  revoked_at TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS org_invites_org_created ON org_invites(org_id, created_at DESC);

CREATE TABLE IF NOT EXISTS oauth_device_codes (
  device_code_hash TEXT PRIMARY KEY,
  user_code_hash TEXT NOT NULL UNIQUE,
  user_code_display TEXT NOT NULL,
  client_id TEXT NOT NULL,
  resource TEXT NOT NULL DEFAULT '',
  scopes TEXT NOT NULL,
  label TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT 'pending',
  org_id TEXT NOT NULL DEFAULT '',
  user_email TEXT NOT NULL DEFAULT '',
  interval_sec INTEGER NOT NULL DEFAULT 5,
  last_poll_unix BIGINT NOT NULL DEFAULT 0,
  expires_unix BIGINT NOT NULL,
  created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS oauth_device_codes_expires ON oauth_device_codes(expires_unix);
CREATE INDEX IF NOT EXISTS oauth_device_codes_org ON oauth_device_codes(org_id, expires_unix);

CREATE TABLE IF NOT EXISTS user_host_harnesses (
  org_id TEXT NOT NULL,
  owner_email TEXT NOT NULL,
  host_key TEXT NOT NULL,
  hostname TEXT NOT NULL,
  harness TEXT NOT NULL,
  run_count INTEGER NOT NULL DEFAULT 1,
  first_seen_at TEXT NOT NULL DEFAULT '',
  last_seen_at TEXT NOT NULL DEFAULT '',
  last_seen_unix BIGINT NOT NULL DEFAULT 0,
  last_workspace TEXT NOT NULL DEFAULT '',
  last_model TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (org_id, owner_email, host_key, harness)
);
CREATE INDEX IF NOT EXISTS user_host_harnesses_owner ON user_host_harnesses(org_id, owner_email, last_seen_unix DESC);

CREATE TABLE IF NOT EXISTS user_host_daemons (
  org_id TEXT NOT NULL,
  owner_email TEXT NOT NULL,
  host_key TEXT NOT NULL,
  hostname TEXT NOT NULL,
  machine_id TEXT NOT NULL DEFAULT '',
  cli_version TEXT NOT NULL DEFAULT '',
  last_seen_at TEXT NOT NULL DEFAULT '',
  last_seen_unix BIGINT NOT NULL DEFAULT 0,
  sidecar_last_seen_at TEXT NOT NULL DEFAULT '',
  sidecar_last_seen_unix BIGINT NOT NULL DEFAULT 0,
  PRIMARY KEY (org_id, owner_email, host_key)
);

CREATE TABLE IF NOT EXISTS session_launch_requests (
  id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
  owner_email TEXT NOT NULL,
  host_key TEXT NOT NULL,
  hostname TEXT NOT NULL,
  harness TEXT NOT NULL,
  workspace TEXT NOT NULL DEFAULT '',
  model TEXT NOT NULL DEFAULT '',
  permission_mode TEXT NOT NULL DEFAULT 'default',
  prompt TEXT NOT NULL,
  effective_prompt TEXT NOT NULL,
  mode TEXT NOT NULL,
  mode_reason TEXT NOT NULL DEFAULT '',
  resume_session_id TEXT NOT NULL DEFAULT '',
  resume_conversation_id TEXT NOT NULL DEFAULT '',
  session_id TEXT NOT NULL DEFAULT '',
  run_id TEXT NOT NULL DEFAULT '',
  context_items_json TEXT NOT NULL DEFAULT '[]',
  command_preview TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT 'pending',
  pid INTEGER NOT NULL DEFAULT 0,
  log_path TEXT NOT NULL DEFAULT '',
  output_tail TEXT NOT NULL DEFAULT '',
  error TEXT NOT NULL DEFAULT '',
  claimed_by_host TEXT NOT NULL DEFAULT '',
  target_machine_id TEXT NOT NULL DEFAULT '',
  claimed_by_machine_id TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  created_unix BIGINT NOT NULL DEFAULT 0,
  claimed_at TEXT NOT NULL DEFAULT '',
  started_at TEXT NOT NULL DEFAULT '',
  finished_at TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL,
  updated_unix BIGINT NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS session_launch_requests_claim ON session_launch_requests(org_id, owner_email, host_key, status, created_unix ASC);
CREATE INDEX IF NOT EXISTS session_launch_requests_owner ON session_launch_requests(org_id, owner_email, created_unix DESC);

CREATE TABLE IF NOT EXISTS watchtower_org_configs (
  org_id TEXT PRIMARY KEY,
  policy_preset TEXT NOT NULL DEFAULT 'off',
  policy_yaml TEXT NOT NULL DEFAULT '',
  policy_updated_at TEXT NOT NULL DEFAULT '',
  policy_updated_by TEXT NOT NULL DEFAULT '',
  network_preset TEXT NOT NULL DEFAULT 'off',
  version BIGINT NOT NULL DEFAULT 1,
  updated_at TEXT NOT NULL DEFAULT '',
  updated_unix BIGINT NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS watchtower_network_files (
  org_id TEXT NOT NULL,
  name TEXT NOT NULL,
  kind TEXT NOT NULL DEFAULT 'domains',
  content TEXT NOT NULL DEFAULT '',
  version BIGINT NOT NULL DEFAULT 1,
  updated_at TEXT NOT NULL DEFAULT '',
  updated_by TEXT NOT NULL DEFAULT '',
  updated_unix BIGINT NOT NULL DEFAULT 0,
  PRIMARY KEY (org_id, name)
);
CREATE INDEX IF NOT EXISTS watchtower_network_files_org ON watchtower_network_files(org_id, name);

CREATE TABLE IF NOT EXISTS watchtower_inventory (
  id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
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
  call_count BIGINT NOT NULL DEFAULT 0,
  first_seen_at TEXT NOT NULL,
  first_seen_unix BIGINT NOT NULL DEFAULT 0,
  last_seen_at TEXT NOT NULL,
  last_seen_unix BIGINT NOT NULL DEFAULT 0,
  last_run_id TEXT NOT NULL DEFAULT '',
  last_share_id TEXT NOT NULL DEFAULT '',
  last_user_email TEXT NOT NULL DEFAULT '',
  metadata_json TEXT NOT NULL DEFAULT '{}',
  UNIQUE (org_id, kind, server_name, name)
);
CREATE INDEX IF NOT EXISTS watchtower_inventory_org_kind ON watchtower_inventory(org_id, kind, last_seen_unix DESC);

CREATE TABLE IF NOT EXISTS watchtower_alerts (
  id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
  run_id TEXT NOT NULL DEFAULT '',
  share_id TEXT NOT NULL DEFAULT '',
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
  user_email TEXT NOT NULL DEFAULT '',
  resolved_by TEXT NOT NULL DEFAULT '',
  resolved_at TEXT NOT NULL DEFAULT '',
  acknowledged INTEGER NOT NULL DEFAULT 0,
  taint_tags_json TEXT NOT NULL DEFAULT '[]',
  schema_hash TEXT NOT NULL DEFAULT '',
  prev_schema_hash TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  created_unix BIGINT NOT NULL DEFAULT 0,
  expires_at TEXT NOT NULL DEFAULT '',
  expires_unix BIGINT NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS watchtower_alerts_org_created ON watchtower_alerts(org_id, created_unix DESC);
CREATE INDEX IF NOT EXISTS watchtower_alerts_org_live ON watchtower_alerts(org_id, status, acknowledged, created_unix DESC);
CREATE INDEX IF NOT EXISTS watchtower_alerts_org_rule ON watchtower_alerts(org_id, source, config_file, rule_id, created_unix DESC);

CREATE TABLE IF NOT EXISTS watchtower_rule_votes (
  id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
  alert_id TEXT NOT NULL,
  source TEXT NOT NULL DEFAULT 'policy',
  config_file TEXT NOT NULL DEFAULT 'policy.yaml',
  rule_id TEXT NOT NULL,
  rule_name TEXT NOT NULL DEFAULT '',
  vote TEXT NOT NULL,
  user_email TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  created_unix BIGINT NOT NULL DEFAULT 0,
  UNIQUE (org_id, alert_id, user_email, vote)
);
CREATE INDEX IF NOT EXISTS watchtower_rule_votes_org_rule ON watchtower_rule_votes(org_id, source, config_file, rule_id, vote);

CREATE TABLE IF NOT EXISTS watchtower_step_flags (
  id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'open',
  severity TEXT NOT NULL DEFAULT 'medium',
  suggested_action TEXT NOT NULL DEFAULT 'deny',
  reason TEXT NOT NULL DEFAULT '',
  flagged_by TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  created_unix BIGINT NOT NULL DEFAULT 0,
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
  duration_ms BIGINT NOT NULL DEFAULT 0,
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
CREATE INDEX IF NOT EXISTS watchtower_step_flags_org_status ON watchtower_step_flags(org_id, status, created_unix DESC);
CREATE INDEX IF NOT EXISTS watchtower_step_flags_org_run ON watchtower_step_flags(org_id, run_id, created_unix DESC);

CREATE TABLE IF NOT EXISTS user_questions (
  id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
  run_id TEXT NOT NULL DEFAULT '',
  share_id TEXT NOT NULL DEFAULT '',
  session_id TEXT NOT NULL DEFAULT '',
  session_title TEXT NOT NULL DEFAULT '',
  harness TEXT NOT NULL DEFAULT '',
  repo TEXT NOT NULL DEFAULT '',
  hostname TEXT NOT NULL DEFAULT '',
  user_email TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT 'pending',
  title TEXT NOT NULL DEFAULT '',
  questions_json TEXT NOT NULL DEFAULT '[]',
  answers_json TEXT NOT NULL DEFAULT '[]',
  answered_by TEXT NOT NULL DEFAULT '',
  answered_at TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  created_unix BIGINT NOT NULL DEFAULT 0,
  expires_at TEXT NOT NULL DEFAULT '',
  expires_unix BIGINT NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS user_questions_org_live ON user_questions(org_id, status, created_unix DESC);
CREATE INDEX IF NOT EXISTS user_questions_org_run ON user_questions(org_id, run_id, created_unix DESC);
`

// postgresSchema is applied by the migrator role under an advisory lock.
// stripe_events is the only table without row-level security: it stores
// webhook idempotency keys and no tenant data.
const postgresSchema = `
CREATE TABLE IF NOT EXISTS schema_migrations (
  version INTEGER PRIMARY KEY,
  applied_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS orgs (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  owner_email TEXT NOT NULL,
  plan TEXT NOT NULL DEFAULT 'free',
  plan_status TEXT NOT NULL DEFAULT 'active',
  stripe_customer TEXT NOT NULL DEFAULT '',
  stripe_sub TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS members (
  org_id TEXT NOT NULL,
  email TEXT NOT NULL,
  role TEXT NOT NULL,
  PRIMARY KEY (org_id, email)
);
CREATE TABLE IF NOT EXISTS api_keys (
  id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
  name TEXT NOT NULL,
  key_prefix TEXT NOT NULL,
  last4 TEXT NOT NULL,
  key_hash TEXT NOT NULL,
  scopes TEXT NOT NULL,
  created_at TEXT NOT NULL,
  revoked INTEGER NOT NULL DEFAULT 0,
  legacy INTEGER NOT NULL DEFAULT 0,
  expires_at TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS api_keys_prefix ON api_keys(key_prefix);
CREATE TABLE IF NOT EXISTS runs (
  id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
  owner_email TEXT NOT NULL DEFAULT '',
  name TEXT NOT NULL DEFAULT '',
  source TEXT NOT NULL DEFAULT '',
  visibility TEXT NOT NULL DEFAULT 'private',
  share_id TEXT NOT NULL DEFAULT '',
  screen_w INTEGER NOT NULL DEFAULT 0,
  screen_h INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL,
  created_unix BIGINT NOT NULL DEFAULT 0,
  finalized INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS runs_org_created ON runs(org_id, created_unix, id);
CREATE TABLE IF NOT EXISTS frame_meta (
  run_id TEXT NOT NULL,
  org_id TEXT NOT NULL,
  seq INTEGER NOT NULL,
  app TEXT NOT NULL DEFAULT '',
  url TEXT NOT NULL DEFAULT '',
  window_title TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (run_id, seq)
);
CREATE INDEX IF NOT EXISTS frame_meta_org ON frame_meta(org_id);
CREATE INDEX IF NOT EXISTS frame_meta_org_run_seq ON frame_meta(org_id, run_id, seq);
CREATE TABLE IF NOT EXISTS meters (
  org_id TEXT NOT NULL,
  key_id TEXT NOT NULL,
  meter TEXT NOT NULL,
  window_unix BIGINT NOT NULL,
  amount BIGINT NOT NULL,
  PRIMARY KEY (org_id, key_id, meter)
);
CREATE TABLE IF NOT EXISTS usage_events (
  id BIGSERIAL PRIMARY KEY,
  org_id TEXT NOT NULL,
  key_id TEXT NOT NULL,
  meter TEXT NOT NULL,
  amount BIGINT NOT NULL,
  at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS audit_log (
  id BIGSERIAL PRIMARY KEY,
  org_id TEXT NOT NULL,
  key_id TEXT NOT NULL,
  user_id TEXT NOT NULL,
  tool TEXT NOT NULL,
  step_id TEXT NOT NULL,
  bytes INTEGER NOT NULL,
  outcome TEXT NOT NULL DEFAULT '',
  at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS stripe_events (
  id TEXT PRIMARY KEY,
  seen_at TEXT NOT NULL
);
ALTER TABLE orgs ENABLE ROW LEVEL SECURITY;
ALTER TABLE orgs FORCE ROW LEVEL SECURITY;
ALTER TABLE members ENABLE ROW LEVEL SECURITY;
ALTER TABLE members FORCE ROW LEVEL SECURITY;
ALTER TABLE api_keys ENABLE ROW LEVEL SECURITY;
ALTER TABLE api_keys FORCE ROW LEVEL SECURITY;
ALTER TABLE runs ENABLE ROW LEVEL SECURITY;
ALTER TABLE runs FORCE ROW LEVEL SECURITY;
ALTER TABLE frame_meta ENABLE ROW LEVEL SECURITY;
ALTER TABLE frame_meta FORCE ROW LEVEL SECURITY;
ALTER TABLE meters ENABLE ROW LEVEL SECURITY;
ALTER TABLE meters FORCE ROW LEVEL SECURITY;
ALTER TABLE usage_events ENABLE ROW LEVEL SECURITY;
ALTER TABLE usage_events FORCE ROW LEVEL SECURITY;
ALTER TABLE audit_log ENABLE ROW LEVEL SECURITY;
ALTER TABLE audit_log FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS orgs_self ON orgs;
CREATE POLICY orgs_self ON orgs
  USING (id = current_setting('app.org_id', true))
  WITH CHECK (id = current_setting('app.org_id', true));
DROP POLICY IF EXISTS members_org ON members;
CREATE POLICY members_org ON members
  USING (org_id = current_setting('app.org_id', true) OR current_setting('app.member_lookup', true) = '1')
  WITH CHECK (org_id = current_setting('app.org_id', true));
DROP POLICY IF EXISTS api_keys_org ON api_keys;
CREATE POLICY api_keys_org ON api_keys
  USING (org_id = current_setting('app.org_id', true) OR current_setting('app.key_lookup', true) = '1')
  WITH CHECK (org_id = current_setting('app.org_id', true));
DROP POLICY IF EXISTS runs_org ON runs;
DROP POLICY IF EXISTS runs_select ON runs;
DROP POLICY IF EXISTS runs_insert ON runs;
DROP POLICY IF EXISTS runs_update ON runs;
DROP POLICY IF EXISTS runs_delete ON runs;
CREATE POLICY runs_select ON runs FOR SELECT
  USING (org_id = current_setting('app.org_id', true) OR visibility = 'public');
CREATE POLICY runs_insert ON runs FOR INSERT
  WITH CHECK (org_id = current_setting('app.org_id', true));
CREATE POLICY runs_update ON runs FOR UPDATE
  USING (org_id = current_setting('app.org_id', true))
  WITH CHECK (org_id = current_setting('app.org_id', true));
CREATE POLICY runs_delete ON runs FOR DELETE
  USING (org_id = current_setting('app.org_id', true));
DROP POLICY IF EXISTS frame_meta_select ON frame_meta;
DROP POLICY IF EXISTS frame_meta_insert ON frame_meta;
DROP POLICY IF EXISTS frame_meta_update ON frame_meta;
DROP POLICY IF EXISTS frame_meta_delete ON frame_meta;
CREATE POLICY frame_meta_select ON frame_meta FOR SELECT
  USING (
    org_id = current_setting('app.org_id', true)
    OR EXISTS (SELECT 1 FROM runs r WHERE r.id = frame_meta.run_id AND r.visibility = 'public')
  );
CREATE POLICY frame_meta_insert ON frame_meta FOR INSERT
  WITH CHECK (
    org_id = current_setting('app.org_id', true)
    AND EXISTS (
      SELECT 1 FROM runs r
      WHERE r.id = frame_meta.run_id AND r.org_id = current_setting('app.org_id', true)
    )
  );
CREATE POLICY frame_meta_update ON frame_meta FOR UPDATE
  USING (org_id = current_setting('app.org_id', true))
  WITH CHECK (org_id = current_setting('app.org_id', true));
CREATE POLICY frame_meta_delete ON frame_meta FOR DELETE
  USING (org_id = current_setting('app.org_id', true));
DROP POLICY IF EXISTS meters_org ON meters;
CREATE POLICY meters_org ON meters
  USING (org_id = current_setting('app.org_id', true))
  WITH CHECK (org_id = current_setting('app.org_id', true));
DROP POLICY IF EXISTS usage_select ON usage_events;
DROP POLICY IF EXISTS usage_insert ON usage_events;
CREATE POLICY usage_select ON usage_events FOR SELECT
  USING (org_id = current_setting('app.org_id', true));
CREATE POLICY usage_insert ON usage_events FOR INSERT
  WITH CHECK (org_id = current_setting('app.org_id', true));
DROP POLICY IF EXISTS audit_org ON audit_log;
DROP POLICY IF EXISTS audit_select ON audit_log;
DROP POLICY IF EXISTS audit_insert ON audit_log;
CREATE POLICY audit_select ON audit_log FOR SELECT
  USING (org_id = current_setting('app.org_id', true));
CREATE POLICY audit_insert ON audit_log FOR INSERT
  WITH CHECK (org_id = current_setting('app.org_id', true));
`

// postgresV2 is the additive upgrade from schema version 1. The migrate job
// applies it inside one transaction. Services never do. Row-level security
// stays enabled. The migrator reaches the rows through the migrator_all
// policy, which is created for current_user before this script runs.
// ADD COLUMN IF NOT EXISTS is a no-op when a fresh postgresSchema already
// created the column, and the title backfill still runs.
const postgresV2 = `
ALTER TABLE runs ADD COLUMN IF NOT EXISTS discoverability TEXT NOT NULL DEFAULT 'hidden';
ALTER TABLE frame_meta ADD COLUMN IF NOT EXISTS description TEXT NOT NULL DEFAULT '';
ALTER TABLE frame_meta ADD COLUMN IF NOT EXISTS description_source TEXT NOT NULL DEFAULT '';
ALTER TABLE frame_meta ADD COLUMN IF NOT EXISTS note_origin TEXT NOT NULL DEFAULT '';
ALTER TABLE frame_meta ADD COLUMN IF NOT EXISTS title TEXT NOT NULL DEFAULT '';
UPDATE frame_meta AS fm
SET title = r.name
FROM runs r
WHERE r.id = fm.run_id AND fm.title = '';
ALTER TABLE frame_meta ADD COLUMN IF NOT EXISTS search_tsv tsvector
  GENERATED ALWAYS AS (
    to_tsvector('simple',
      coalesce(description, '') || ' ' || coalesce(title, '') || ' ' ||
      coalesce(app, '') || ' ' || coalesce(window_title, '') || ' ' || coalesce(url, '')
    )
  ) STORED;
CREATE INDEX IF NOT EXISTS frame_meta_search ON frame_meta USING gin (search_tsv);
`

// v2PolicyTables are the tables version 2 reads or writes while row-level
// security is on. schema_migrations has no tenant rows; the policy is what
// lets the migrator record the version in the same transaction.
var v2PolicyTables = []string{"runs", "frame_meta", "schema_migrations"}

// postgresV3 adds command timeline rows and the key that created a run.
// There is no row backfill: key_id defaults to empty, and commands start empty.
// Row-level security is forced on commands. The migrator_all policy exists so
// the migrator can record the version in the same transaction if schema_migrations
// is locked down, and so a later backfill can see the new table.
const postgresV3 = `
ALTER TABLE runs ADD COLUMN IF NOT EXISTS key_id TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS runs_key_active ON runs (org_id, key_id, finalized, created_unix);
CREATE TABLE IF NOT EXISTS commands (
  id TEXT PRIMARY KEY,
  run_id TEXT NOT NULL,
  org_id TEXT NOT NULL,
  seq INTEGER NOT NULL,
  command TEXT NOT NULL,
  truncated INTEGER NOT NULL DEFAULT 0,
  redacted INTEGER NOT NULL DEFAULT 0,
  cwd TEXT NOT NULL DEFAULT '',
  shell TEXT NOT NULL DEFAULT '',
  exit_code INTEGER,
  started_at TEXT NOT NULL,
  duration_ms INTEGER,
  key_id TEXT NOT NULL DEFAULT '',
  note TEXT NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX IF NOT EXISTS commands_run_seq ON commands (run_id, seq);
CREATE INDEX IF NOT EXISTS commands_org ON commands (org_id);
CREATE INDEX IF NOT EXISTS commands_run_time ON commands (run_id, started_at);
ALTER TABLE commands ADD COLUMN IF NOT EXISTS search_tsv tsvector
  GENERATED ALWAYS AS (
    to_tsvector('simple',
      coalesce(command, '') || ' ' || coalesce(cwd, '') || ' ' ||
      coalesce(shell, '') || ' ' || coalesce(note, '')
    )
  ) STORED;
CREATE INDEX IF NOT EXISTS commands_search ON commands USING gin (search_tsv);
ALTER TABLE commands ENABLE ROW LEVEL SECURITY;
ALTER TABLE commands FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS commands_select ON commands;
DROP POLICY IF EXISTS commands_insert ON commands;
DROP POLICY IF EXISTS commands_update ON commands;
DROP POLICY IF EXISTS commands_delete ON commands;
CREATE POLICY commands_select ON commands FOR SELECT
  USING (
    org_id = current_setting('app.org_id', true)
    OR EXISTS (SELECT 1 FROM runs r WHERE r.id = commands.run_id AND r.visibility = 'public')
  );
CREATE POLICY commands_insert ON commands FOR INSERT
  WITH CHECK (
    org_id = current_setting('app.org_id', true)
    AND EXISTS (
      SELECT 1 FROM runs r
      WHERE r.id = commands.run_id AND r.org_id = current_setting('app.org_id', true)
    )
  );
CREATE POLICY commands_update ON commands FOR UPDATE
  USING (org_id = current_setting('app.org_id', true))
  WITH CHECK (org_id = current_setting('app.org_id', true));
CREATE POLICY commands_delete ON commands FOR DELETE
  USING (org_id = current_setting('app.org_id', true));
`

// v3PolicyTables are touched while row-level security is on. commands is new.
// runs is altered. schema_migrations records the version.
var v3PolicyTables = []string{"commands", "runs", "schema_migrations"}

const postgresV2Check = `
ALTER TABLE runs DROP CONSTRAINT IF EXISTS runs_discoverability_chk;
ALTER TABLE runs ADD CONSTRAINT runs_discoverability_chk CHECK (
  discoverability IN ('hidden', 'team')
  AND (discoverability = 'hidden' OR visibility IN ('team', 'public'))
);
`

// postgresV4 records who minted an API key and fills empty run owners.
// Existing keys have no creator, so the first update is a no-op for them.
// A run whose owner is still empty then takes the org's email only when
// that org has exactly one member with role owner. Share files live in
// object storage and are not rewritten here. The viewer reads the run row.
const ownerBackfill = `
UPDATE runs
SET owner_email = (
  SELECT k.created_by_email FROM api_keys k
  WHERE k.id = runs.key_id AND k.created_by_email <> ''
)
WHERE runs.owner_email = ''
  AND runs.key_id <> ''
  AND EXISTS (
    SELECT 1 FROM api_keys k
    WHERE k.id = runs.key_id AND k.created_by_email <> ''
  );
UPDATE runs
SET owner_email = (
  SELECT m.email FROM members m
  WHERE m.org_id = runs.org_id AND m.role = 'owner'
)
WHERE runs.owner_email = ''
  AND (
    SELECT COUNT(*) FROM members m
    WHERE m.org_id = runs.org_id AND m.role = 'owner'
  ) = 1;
`

const postgresV4 = `
ALTER TABLE api_keys ADD COLUMN IF NOT EXISTS created_by_email TEXT NOT NULL DEFAULT '';
` + ownerBackfill

// v4PolicyTables are read or written by the owner backfill while row-level
// security is on. The migrator_all policy is limited to the migrator role.
var v4PolicyTables = []string{"runs", "api_keys", "members", "schema_migrations"}

// postgresV5 records runs whose bucket objects still need to be removed
// after the database row is gone.
const postgresV5 = `
CREATE TABLE IF NOT EXISTS storage_gc (
  run_id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
  share_id TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL
);
ALTER TABLE storage_gc ENABLE ROW LEVEL SECURITY;
ALTER TABLE storage_gc FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS storage_gc_select ON storage_gc;
DROP POLICY IF EXISTS storage_gc_insert ON storage_gc;
DROP POLICY IF EXISTS storage_gc_delete ON storage_gc;
CREATE POLICY storage_gc_select ON storage_gc FOR SELECT
  USING (org_id = current_setting('app.org_id', true));
CREATE POLICY storage_gc_insert ON storage_gc FOR INSERT
  WITH CHECK (org_id = current_setting('app.org_id', true));
CREATE POLICY storage_gc_delete ON storage_gc FOR DELETE
  USING (org_id = current_setting('app.org_id', true));
`

// postgresV6 adds correlation groups, per-branch sequences, and upload tokens.
const postgresV6 = `
ALTER TABLE runs ADD COLUMN IF NOT EXISTS correlation_id TEXT NOT NULL DEFAULT '';
CREATE UNIQUE INDEX IF NOT EXISTS runs_org_correlation ON runs (org_id, correlation_id) WHERE correlation_id <> '';
ALTER TABLE commands ADD COLUMN IF NOT EXISTS branch_id TEXT NOT NULL DEFAULT '';
ALTER TABLE commands ADD COLUMN IF NOT EXISTS parent_branch_id TEXT NOT NULL DEFAULT '';
ALTER TABLE commands ADD COLUMN IF NOT EXISTS fork_kind TEXT NOT NULL DEFAULT '';
ALTER TABLE commands ADD COLUMN IF NOT EXISTS fork_seq INTEGER NOT NULL DEFAULT 0;
ALTER TABLE commands ADD COLUMN IF NOT EXISTS fork_branch TEXT NOT NULL DEFAULT '';
ALTER TABLE commands ADD COLUMN IF NOT EXISTS received_at TEXT NOT NULL DEFAULT '';
ALTER TABLE commands ADD COLUMN IF NOT EXISTS joined INTEGER NOT NULL DEFAULT 0;
ALTER TABLE commands DROP CONSTRAINT IF EXISTS commands_run_id_seq_key;
DROP INDEX IF EXISTS commands_run_seq;
CREATE UNIQUE INDEX IF NOT EXISTS commands_run_branch_seq ON commands (run_id, branch_id, seq);
ALTER TABLE frame_meta ADD COLUMN IF NOT EXISTS branch_id TEXT NOT NULL DEFAULT '';
ALTER TABLE frame_meta DROP CONSTRAINT IF EXISTS frame_meta_pkey;
ALTER TABLE frame_meta ADD PRIMARY KEY (run_id, branch_id, seq);
CREATE TABLE IF NOT EXISTS upload_tokens (
  id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
  run_id TEXT NOT NULL,
  token_hash TEXT NOT NULL UNIQUE,
  expires_at TEXT NOT NULL,
  created_by TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS upload_tokens_run ON upload_tokens(run_id);
ALTER TABLE upload_tokens ENABLE ROW LEVEL SECURITY;
ALTER TABLE upload_tokens FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS upload_tokens_all ON upload_tokens;
CREATE POLICY upload_tokens_all ON upload_tokens FOR ALL
  USING (org_id = current_setting('app.org_id', true) OR current_setting('app.token_lookup', true) = '1')
  WITH CHECK (org_id = current_setting('app.org_id', true));
`

// postgresV7 stores the per-org retention period. NULL retention_days means a
// paid org keeps steps forever after the owner saves that choice. The column
// default is 30 days. retention_confirmed stays 0 until a paid owner saves,
// so paid orgs are not purged on deploy. Free orgs are fixed at 7 days.
// retention_downgraded_at starts the 7-day grace: nothing is purged until
// seven days after a downgrade, or after this migration for orgs that are
// already free. Version 7's bulk UPDATE did not see those rows: the migrator
// has no BYPASSRLS and orgs_self requires app.org_id, so it matched zero orgs.
// Version 8 stamps them one org at a time. The list policy matches ListRetentionOrgs.
const postgresV7 = `
ALTER TABLE orgs ADD COLUMN IF NOT EXISTS retention_days INTEGER DEFAULT 30;
ALTER TABLE orgs ADD COLUMN IF NOT EXISTS retention_confirmed INTEGER NOT NULL DEFAULT 0;
ALTER TABLE orgs ADD COLUMN IF NOT EXISTS retention_downgraded_at TEXT NOT NULL DEFAULT '';
ALTER TABLE orgs DROP CONSTRAINT IF EXISTS orgs_retention_days_chk;
ALTER TABLE orgs ADD CONSTRAINT orgs_retention_days_chk CHECK (
  retention_days IS NULL OR (retention_days >= 1 AND retention_days <= 365)
);
DROP POLICY IF EXISTS orgs_retain_list ON orgs;
CREATE POLICY orgs_retain_list ON orgs FOR SELECT
  USING (
    current_setting('app.retention_sweep', true) = '1'
    AND (
      (plan <> 'free' AND plan_status NOT IN ('canceled', 'unpaid', 'incomplete_expired', 'incomplete') AND retention_confirmed = 1 AND retention_days IS NOT NULL)
      OR plan = 'free' OR plan_status IN ('canceled', 'unpaid', 'incomplete_expired', 'incomplete')
    )
  );
`

// postgresV9 stores the user prompt that started a run and the session that
// chains successive prompts. correlation_id is unchanged: it still groups
// subagent branches inside one run. These columns are empty until a client
// sends them. The ALTER does not update existing rows.
const postgresV9 = `
ALTER TABLE runs ADD COLUMN IF NOT EXISTS prompt TEXT NOT NULL DEFAULT '';
ALTER TABLE runs ADD COLUMN IF NOT EXISTS prompt_redacted INTEGER NOT NULL DEFAULT 0;
ALTER TABLE runs ADD COLUMN IF NOT EXISTS prompt_truncated INTEGER NOT NULL DEFAULT 0;
ALTER TABLE runs ADD COLUMN IF NOT EXISTS session_id TEXT NOT NULL DEFAULT '';
ALTER TABLE runs ADD COLUMN IF NOT EXISTS previous_run_id TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS runs_org_session ON runs (org_id, owner_email, session_id, created_unix, id);
`

// postgresV10 stores agent trace events (prompts, responses, thoughts, tool
// calls) on the run they belong to. Deleting the run deletes the events.
const postgresV10 = `
CREATE TABLE IF NOT EXISTS trace_events (
  id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
  run_id TEXT NOT NULL,
  kind TEXT NOT NULL,
  ts TEXT NOT NULL,
  ts_unix BIGINT NOT NULL DEFAULT 0,
  duration_ms INTEGER NOT NULL DEFAULT 0,
  tool_name TEXT NOT NULL DEFAULT '',
  harness TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT '',
  text TEXT NOT NULL DEFAULT '',
  args TEXT NOT NULL DEFAULT '',
  result TEXT NOT NULL DEFAULT '',
  truncated INTEGER NOT NULL DEFAULT 0,
  redacted INTEGER NOT NULL DEFAULT 0,
  span_id TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS trace_events_run ON trace_events (org_id, run_id, ts_unix, id);
ALTER TABLE trace_events ENABLE ROW LEVEL SECURITY;
ALTER TABLE trace_events FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS trace_events_select ON trace_events;
DROP POLICY IF EXISTS trace_events_insert ON trace_events;
DROP POLICY IF EXISTS trace_events_delete ON trace_events;
CREATE POLICY trace_events_select ON trace_events FOR SELECT
  USING (
    org_id = current_setting('app.org_id', true)
    OR EXISTS (SELECT 1 FROM runs r WHERE r.id = trace_events.run_id AND r.visibility = 'public')
  );
CREATE POLICY trace_events_insert ON trace_events FOR INSERT
  WITH CHECK (
    org_id = current_setting('app.org_id', true)
    AND EXISTS (
      SELECT 1 FROM runs r
      WHERE r.id = trace_events.run_id AND r.org_id = current_setting('app.org_id', true)
    )
  );
CREATE POLICY trace_events_delete ON trace_events FOR DELETE
  USING (org_id = current_setting('app.org_id', true));
`

// postgresV11 stores model and token usage counters per trace event.
const postgresV11 = `
ALTER TABLE trace_events ADD COLUMN IF NOT EXISTS model TEXT NOT NULL DEFAULT '';
ALTER TABLE trace_events ADD COLUMN IF NOT EXISTS input_tokens BIGINT NOT NULL DEFAULT 0;
ALTER TABLE trace_events ADD COLUMN IF NOT EXISTS output_tokens BIGINT NOT NULL DEFAULT 0;
ALTER TABLE trace_events ADD COLUMN IF NOT EXISTS cache_read_tokens BIGINT NOT NULL DEFAULT 0;
ALTER TABLE trace_events ADD COLUMN IF NOT EXISTS total_tokens BIGINT NOT NULL DEFAULT 0;
`

// postgresV12 indexes every step text for search. runs and trace_events get
// stored tsvector columns with GIN indexes, and the frame_meta and commands
// vectors are rebuilt the same way. Each vector holds the text as the parser
// sees it plus a copy with punctuation turned into spaces, so a word inside a
// path, URL, or snake_case name is found. The two expression indexes serve
// the prompts-only search. Adding a stored generated column rewrites the
// table once.
var postgresV12 = `
ALTER TABLE runs ADD COLUMN IF NOT EXISTS search_tsv tsvector
  GENERATED ALWAYS AS (` + pgVectorExpr("", []string{"name", "prompt", "source"}) + `) STORED;
CREATE INDEX IF NOT EXISTS runs_search ON runs USING gin (search_tsv);
CREATE INDEX IF NOT EXISTS runs_prompt_search ON runs USING gin ((` + pgVectorExpr("", []string{"prompt"}) + `));
ALTER TABLE trace_events ADD COLUMN IF NOT EXISTS search_tsv tsvector
  GENERATED ALWAYS AS (` + pgVectorExpr("", []string{"text", "tool_name", "args", "result"}) + `) STORED;
CREATE INDEX IF NOT EXISTS trace_events_search ON trace_events USING gin (search_tsv);
CREATE INDEX IF NOT EXISTS trace_events_prompt_search ON trace_events USING gin ((` + pgVectorExpr("", []string{"text"}) + `))
  WHERE kind = 'user_prompt';
ALTER TABLE frame_meta DROP COLUMN IF EXISTS search_tsv;
ALTER TABLE frame_meta ADD COLUMN search_tsv tsvector
  GENERATED ALWAYS AS (` + pgVectorExpr("", []string{"description", "title", "app", "window_title", "url"}) + `) STORED;
CREATE INDEX IF NOT EXISTS frame_meta_search ON frame_meta USING gin (search_tsv);
ALTER TABLE commands DROP COLUMN IF EXISTS search_tsv;
ALTER TABLE commands ADD COLUMN search_tsv tsvector
  GENERATED ALWAYS AS (` + pgVectorExpr("", []string{"command", "cwd", "shell", "note"}) + `) STORED;
CREATE INDEX IF NOT EXISTS commands_search ON commands USING gin (search_tsv);
`

// postgresV13 stores the per-org default visibility for new runs.
const postgresV13 = `
ALTER TABLE orgs ADD COLUMN IF NOT EXISTS default_visibility TEXT NOT NULL DEFAULT 'private';
ALTER TABLE orgs DROP CONSTRAINT IF EXISTS orgs_default_visibility_chk;
ALTER TABLE orgs ADD CONSTRAINT orgs_default_visibility_chk CHECK (default_visibility IN ('private', 'team'));
`

// postgresV14 adds teams (designated from orgs), squads (designated from teams),
// squad/team/org visibility & discoverability constraints, and per-member
// squad/team live notification preferences.
const postgresV14 = `
ALTER TABLE orgs DROP CONSTRAINT IF EXISTS orgs_default_visibility_chk;
ALTER TABLE orgs ADD CONSTRAINT orgs_default_visibility_chk CHECK (
  default_visibility IN ('private', 'squad', 'team', 'org')
);
ALTER TABLE runs DROP CONSTRAINT IF EXISTS runs_discoverability_chk;
ALTER TABLE runs ADD CONSTRAINT runs_discoverability_chk CHECK (
  discoverability IN ('hidden', 'squad', 'team', 'org')
  AND (
    discoverability = 'hidden'
    OR (discoverability = 'squad' AND visibility IN ('squad', 'team', 'org', 'public'))
    OR (discoverability = 'team' AND visibility IN ('team', 'org', 'public'))
    OR (discoverability = 'org' AND visibility IN ('org', 'public'))
  )
);
ALTER TABLE members ADD COLUMN IF NOT EXISTS notify_squads INTEGER NOT NULL DEFAULT 1;
ALTER TABLE members ADD COLUMN IF NOT EXISTS notify_teams INTEGER NOT NULL DEFAULT 1;
CREATE TABLE IF NOT EXISTS teams (
  id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
  name TEXT NOT NULL,
  created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS teams_org ON teams (org_id);
ALTER TABLE teams ENABLE ROW LEVEL SECURITY;
ALTER TABLE teams FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS teams_org_policy ON teams;
CREATE POLICY teams_org_policy ON teams FOR ALL
  USING (org_id = current_setting('app.org_id', true))
  WITH CHECK (org_id = current_setting('app.org_id', true));

CREATE TABLE IF NOT EXISTS team_members (
  org_id TEXT NOT NULL,
  team_id TEXT NOT NULL,
  email TEXT NOT NULL,
  role TEXT NOT NULL DEFAULT 'member',
  PRIMARY KEY (team_id, email)
);
CREATE INDEX IF NOT EXISTS team_members_org_email ON team_members (org_id, email);
ALTER TABLE team_members ENABLE ROW LEVEL SECURITY;
ALTER TABLE team_members FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS team_members_org_policy ON team_members;
CREATE POLICY team_members_org_policy ON team_members FOR ALL
  USING (org_id = current_setting('app.org_id', true))
  WITH CHECK (org_id = current_setting('app.org_id', true));

CREATE TABLE IF NOT EXISTS squads (
  id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
  team_id TEXT NOT NULL,
  name TEXT NOT NULL,
  created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS squads_org ON squads (org_id);
CREATE INDEX IF NOT EXISTS squads_team ON squads (team_id);
ALTER TABLE squads ENABLE ROW LEVEL SECURITY;
ALTER TABLE squads FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS squads_org_policy ON squads;
CREATE POLICY squads_org_policy ON squads FOR ALL
  USING (org_id = current_setting('app.org_id', true))
  WITH CHECK (org_id = current_setting('app.org_id', true));

CREATE TABLE IF NOT EXISTS squad_members (
  org_id TEXT NOT NULL,
  team_id TEXT NOT NULL,
  squad_id TEXT NOT NULL,
  email TEXT NOT NULL,
  PRIMARY KEY (squad_id, email)
);
CREATE INDEX IF NOT EXISTS squad_members_org_email ON squad_members (org_id, email);
CREATE INDEX IF NOT EXISTS squad_members_team_email ON squad_members (team_id, email);
CREATE INDEX IF NOT EXISTS squad_members_org_lower_email ON squad_members (org_id, lower(email), squad_id);
CREATE INDEX IF NOT EXISTS team_members_org_lower_email ON team_members (org_id, lower(email), team_id);
CREATE INDEX IF NOT EXISTS runs_org_owner_created ON runs (org_id, lower(owner_email), created_unix DESC, id DESC);
CREATE INDEX IF NOT EXISTS commands_org_run_time ON commands (org_id, run_id, started_at, seq);
CREATE INDEX IF NOT EXISTS frame_meta_org_run_seq ON frame_meta (org_id, run_id, seq);
ALTER TABLE squad_members ENABLE ROW LEVEL SECURITY;
ALTER TABLE squad_members FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS squad_members_org_policy ON squad_members;
CREATE POLICY squad_members_org_policy ON squad_members FOR ALL
  USING (org_id = current_setting('app.org_id', true))
  WITH CHECK (org_id = current_setting('app.org_id', true));
`

// postgresV15 adds automatic organization identity bindings (Google Workspace hd,
// Microsoft Entra ID tid, Okta org issuer, and verified domains), domain-wide
// auto-enable ("All") and onboarding state on orgs, and per-member enabled toggles.
const postgresV15 = `
ALTER TABLE orgs ADD COLUMN IF NOT EXISTS primary_domain TEXT NOT NULL DEFAULT '';
ALTER TABLE orgs ADD COLUMN IF NOT EXISTS auto_enable_domain INTEGER NOT NULL DEFAULT 0;
ALTER TABLE orgs ADD COLUMN IF NOT EXISTS onboarding_completed INTEGER NOT NULL DEFAULT 1;
ALTER TABLE members ADD COLUMN IF NOT EXISTS enabled INTEGER NOT NULL DEFAULT 1;
CREATE INDEX IF NOT EXISTS members_lower_email ON members (lower(email));

CREATE TABLE IF NOT EXISTS org_identities (
  provider TEXT NOT NULL,
  subject TEXT NOT NULL,
  org_id TEXT NOT NULL,
  domain TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  PRIMARY KEY (provider, subject)
);
CREATE INDEX IF NOT EXISTS org_identities_org ON org_identities (org_id);
CREATE INDEX IF NOT EXISTS org_identities_domain ON org_identities (domain) WHERE domain <> '';
ALTER TABLE org_identities ENABLE ROW LEVEL SECURITY;
ALTER TABLE org_identities FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS org_identities_policy ON org_identities;
CREATE POLICY org_identities_policy ON org_identities FOR ALL
  USING (org_id = current_setting('app.org_id', true) OR current_setting('app.identity_lookup', true) = '1')
  WITH CHECK (org_id = current_setting('app.org_id', true));
`

// postgresV16 adds per-step retention overrides (1–365 days or keep forever) on runs
// and widens orgs_retain_list so paid orgs with per-step finite overrides are visited
// by the retention sweeper even when the org default is unconfirmed or forever.
const postgresV16 = `
ALTER TABLE runs ADD COLUMN IF NOT EXISTS retention_days INTEGER;
ALTER TABLE runs ADD COLUMN IF NOT EXISTS retention_forever INTEGER NOT NULL DEFAULT 0;
ALTER TABLE runs DROP CONSTRAINT IF EXISTS runs_retention_chk;
ALTER TABLE runs ADD CONSTRAINT runs_retention_chk CHECK (
  retention_forever IN (0, 1)
  AND (retention_days IS NULL OR (retention_days >= 1 AND retention_days <= 365))
  AND NOT (retention_forever = 1 AND retention_days IS NOT NULL)
);
DROP POLICY IF EXISTS orgs_retain_list ON orgs;
CREATE POLICY orgs_retain_list ON orgs FOR SELECT
  USING (current_setting('app.retention_sweep', true) = '1');
`

// postgresV17 adds transaction-scoped admin_access RLS policies so authenticated
// @23step platform admins and Stripe customer/subscription webhook lookups can
// query and manage tenant rows without granting BYPASSRLS to the runtime role.
const postgresV17 = `
CREATE INDEX IF NOT EXISTS orgs_stripe_customer ON orgs (stripe_customer) WHERE stripe_customer <> '';
CREATE INDEX IF NOT EXISTS orgs_stripe_sub ON orgs (stripe_sub) WHERE stripe_sub <> '';

DROP POLICY IF EXISTS admin_all ON orgs;
CREATE POLICY admin_all ON orgs FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');

DROP POLICY IF EXISTS admin_all ON members;
CREATE POLICY admin_all ON members FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');

DROP POLICY IF EXISTS admin_all ON org_identities;
CREATE POLICY admin_all ON org_identities FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');

DROP POLICY IF EXISTS admin_all ON teams;
CREATE POLICY admin_all ON teams FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');

DROP POLICY IF EXISTS admin_all ON team_members;
CREATE POLICY admin_all ON team_members FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');

DROP POLICY IF EXISTS admin_all ON squads;
CREATE POLICY admin_all ON squads FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');

DROP POLICY IF EXISTS admin_all ON squad_members;
CREATE POLICY admin_all ON squad_members FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');

DROP POLICY IF EXISTS admin_all ON api_keys;
CREATE POLICY admin_all ON api_keys FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');

DROP POLICY IF EXISTS admin_all ON runs;
CREATE POLICY admin_all ON runs FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');

DROP POLICY IF EXISTS admin_all ON commands;
CREATE POLICY admin_all ON commands FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');

DROP POLICY IF EXISTS admin_all ON frame_meta;
CREATE POLICY admin_all ON frame_meta FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');

DROP POLICY IF EXISTS admin_all ON trace_events;
CREATE POLICY admin_all ON trace_events FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');

DROP POLICY IF EXISTS admin_all ON meters;
CREATE POLICY admin_all ON meters FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');

DROP POLICY IF EXISTS admin_all ON storage_gc;
CREATE POLICY admin_all ON storage_gc FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');

DROP POLICY IF EXISTS admin_all ON upload_tokens;
CREATE POLICY admin_all ON upload_tokens FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');

DROP POLICY IF EXISTS admin_select ON usage_events;
CREATE POLICY admin_select ON usage_events FOR SELECT
  USING (current_setting('app.admin_access', true) = '1');

DROP POLICY IF EXISTS admin_select ON audit_log;
CREATE POLICY admin_select ON audit_log FOR SELECT
  USING (current_setting('app.admin_access', true) = '1');

DROP POLICY IF EXISTS admin_insert ON audit_log;
CREATE POLICY admin_insert ON audit_log FOR INSERT
  WITH CHECK (current_setting('app.admin_access', true) = '1');
`

// postgresV18 adds background task flags, kind labels, and parent-link/filter indexes on runs.
const postgresV18 = `
ALTER TABLE runs ADD COLUMN IF NOT EXISTS is_background INTEGER NOT NULL DEFAULT 0;
ALTER TABLE runs ADD COLUMN IF NOT EXISTS background_kind TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS runs_org_prev ON runs (org_id, previous_run_id);
CREATE INDEX IF NOT EXISTS runs_org_background ON runs (org_id, is_background, created_unix DESC, id DESC);
`

// postgresV19 adds machine hostname columns across runs, commands, frame_meta,
// and trace_events and rebuilds stored full-text search vectors to include hostname.
var postgresV19 = `
ALTER TABLE runs ADD COLUMN IF NOT EXISTS hostname TEXT NOT NULL DEFAULT '';
ALTER TABLE commands ADD COLUMN IF NOT EXISTS hostname TEXT NOT NULL DEFAULT '';
ALTER TABLE frame_meta ADD COLUMN IF NOT EXISTS hostname TEXT NOT NULL DEFAULT '';
ALTER TABLE trace_events ADD COLUMN IF NOT EXISTS hostname TEXT NOT NULL DEFAULT '';
ALTER TABLE runs DROP COLUMN IF EXISTS search_tsv;
ALTER TABLE runs ADD COLUMN search_tsv tsvector
  GENERATED ALWAYS AS (` + pgVectorExpr("", []string{"name", "prompt", "source", "hostname"}) + `) STORED;
CREATE INDEX IF NOT EXISTS runs_search ON runs USING gin (search_tsv);
ALTER TABLE trace_events DROP COLUMN IF EXISTS search_tsv;
ALTER TABLE trace_events ADD COLUMN search_tsv tsvector
  GENERATED ALWAYS AS (` + pgVectorExpr("", searchTraces.cols) + `) STORED;
CREATE INDEX IF NOT EXISTS trace_events_search ON trace_events USING gin (search_tsv);
ALTER TABLE frame_meta DROP COLUMN IF EXISTS search_tsv;
ALTER TABLE frame_meta ADD COLUMN search_tsv tsvector
  GENERATED ALWAYS AS (` + pgVectorExpr("", searchFrames.cols) + `) STORED;
CREATE INDEX IF NOT EXISTS frame_meta_search ON frame_meta USING gin (search_tsv);
ALTER TABLE commands DROP COLUMN IF EXISTS search_tsv;
ALTER TABLE commands ADD COLUMN search_tsv tsvector
  GENERATED ALWAYS AS (` + pgVectorExpr("", searchCommands.cols) + `) STORED;
CREATE INDEX IF NOT EXISTS commands_search ON commands USING gin (search_tsv);
`

// postgresV20 adds per-member background agent notification toggle (defaulting
// to off) and serialized live widget UI tuning preferences.
const postgresV20 = `
ALTER TABLE members ADD COLUMN IF NOT EXISTS notify_background INTEGER NOT NULL DEFAULT 0;
ALTER TABLE members ADD COLUMN IF NOT EXISTS ui_prefs TEXT NOT NULL DEFAULT '';
`

// postgresV21 adds per-member web app version, commit, revision tag, and timestamp
// tracking so gradual production rollouts and Admin Perspective view can resolve
// and load the exact web app version a customer is using.
const postgresV21 = `
ALTER TABLE members ADD COLUMN IF NOT EXISTS app_version TEXT NOT NULL DEFAULT '';
ALTER TABLE members ADD COLUMN IF NOT EXISTS app_commit TEXT NOT NULL DEFAULT '';
ALTER TABLE members ADD COLUMN IF NOT EXISTS app_revision TEXT NOT NULL DEFAULT '';
ALTER TABLE members ADD COLUMN IF NOT EXISTS app_version_at TEXT NOT NULL DEFAULT '';
`

// postgresV22 adds session and agent metadata columns on runs (conversation_id,
// session_title, agent_name, agent_role, killed, git_repo, git_branch, workspace)
// and rebuilds runs.search_tsv to index them.
var postgresV22 = `
ALTER TABLE runs ADD COLUMN IF NOT EXISTS conversation_id TEXT NOT NULL DEFAULT '';
ALTER TABLE runs ADD COLUMN IF NOT EXISTS session_title TEXT NOT NULL DEFAULT '';
ALTER TABLE runs ADD COLUMN IF NOT EXISTS agent_name TEXT NOT NULL DEFAULT '';
ALTER TABLE runs ADD COLUMN IF NOT EXISTS agent_role TEXT NOT NULL DEFAULT '';
ALTER TABLE runs ADD COLUMN IF NOT EXISTS killed INTEGER NOT NULL DEFAULT 0;
ALTER TABLE runs ADD COLUMN IF NOT EXISTS git_repo TEXT NOT NULL DEFAULT '';
ALTER TABLE runs ADD COLUMN IF NOT EXISTS git_branch TEXT NOT NULL DEFAULT '';
ALTER TABLE runs ADD COLUMN IF NOT EXISTS workspace TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS runs_org_conv ON runs (org_id, conversation_id) WHERE conversation_id <> '';
ALTER TABLE runs DROP COLUMN IF EXISTS search_tsv;
ALTER TABLE runs ADD COLUMN search_tsv tsvector
  GENERATED ALWAYS AS (` + pgVectorExpr("", searchRuns.cols) + `) STORED;
CREATE INDEX IF NOT EXISTS runs_search ON runs USING gin (search_tsv);
`

// postgresV23 records whether session-wide visibility/discoverability has been
// explicitly applied so subsequent runs and subagents in that session inherit it.
const postgresV23 = `
ALTER TABLE runs ADD COLUMN IF NOT EXISTS session_access_set INTEGER NOT NULL DEFAULT 0;
`

// postgresV24 ensures every run without a human prompt is marked as a background task,
// backfilling runs.prompt from any existing user_prompt trace event first and keeping
// foreground prompt chains intact past newly converted promptless background runs.
const postgresV24 = `
UPDATE runs
SET prompt = COALESCE((
  SELECT te.text FROM trace_events te
  WHERE te.org_id = runs.org_id
    AND te.run_id = runs.id
    AND te.kind = 'user_prompt'
    AND btrim(te.text) <> ''
  ORDER BY te.ts_unix ASC, te.id ASC
  LIMIT 1
), '')
WHERE is_background = 0
  AND btrim(prompt) = ''
  AND EXISTS (
    SELECT 1 FROM trace_events te
    WHERE te.org_id = runs.org_id
      AND te.run_id = runs.id
      AND te.kind = 'user_prompt'
      AND btrim(te.text) <> ''
  );

UPDATE runs
SET is_background = 1
WHERE is_background = 0
  AND (
    btrim(prompt) = ''
    OR (
      btrim(prompt) NOT LIKE '%<USER_REQUEST>%'
      AND (
        btrim(prompt) LIKE '<SYSTEM_MESSAGE>%'
        OR btrim(prompt) LIKE 'The following is a <SYSTEM_MESSAGE> not actually sent by the user.%'
        OR btrim(prompt) LIKE '<task-notification>%'
        OR btrim(prompt) LIKE '<task_notification>%'
        OR btrim(prompt) LIKE '<local-command-%'
        OR btrim(prompt) LIKE '<command-name>/clear%'
        OR btrim(prompt) LIKE 'Caveat: The messages below were generated by the user while running local commands%'
      )
    )
  );

UPDATE runs AS fg
SET previous_run_id = bg.previous_run_id
FROM runs AS bg
WHERE fg.org_id = bg.org_id
  AND fg.is_background = 0
  AND fg.previous_run_id = bg.id
  AND bg.is_background = 1
  AND bg.background_kind = '';
`

// postgresV25 adds pre-aggregated run summary, manifest outcome, and preview
// metadata columns onto runs, plus missing composite indexes on usage_events,
// audit_log, unfinalized runs, and trace_events(org_id, run_id, kind) so
// /app/dashboard, /app/sessions, and /app/runs render in a single indexed pass.
const postgresV25 = `
ALTER TABLE runs ADD COLUMN IF NOT EXISTS summary_synced INTEGER NOT NULL DEFAULT 0;
ALTER TABLE runs ADD COLUMN IF NOT EXISTS frame_count INTEGER NOT NULL DEFAULT 0;
ALTER TABLE runs ADD COLUMN IF NOT EXISTS screenshot_count INTEGER NOT NULL DEFAULT 0;
ALTER TABLE runs ADD COLUMN IF NOT EXISTS command_count INTEGER NOT NULL DEFAULT 0;
ALTER TABLE runs ADD COLUMN IF NOT EXISTS failed_command_count INTEGER NOT NULL DEFAULT 0;
ALTER TABLE runs ADD COLUMN IF NOT EXISTS event_count INTEGER NOT NULL DEFAULT 0;
ALTER TABLE runs ADD COLUMN IF NOT EXISTS substantive_event_count INTEGER NOT NULL DEFAULT 0;
ALTER TABLE runs ADD COLUMN IF NOT EXISTS empty_heartbeat_count INTEGER NOT NULL DEFAULT 0;
ALTER TABLE runs ADD COLUMN IF NOT EXISTS tool_error_count INTEGER NOT NULL DEFAULT 0;
ALTER TABLE runs ADD COLUMN IF NOT EXISTS other_error_count INTEGER NOT NULL DEFAULT 0;
ALTER TABLE runs ADD COLUMN IF NOT EXISTS input_tokens BIGINT NOT NULL DEFAULT 0;
ALTER TABLE runs ADD COLUMN IF NOT EXISTS output_tokens BIGINT NOT NULL DEFAULT 0;
ALTER TABLE runs ADD COLUMN IF NOT EXISTS cache_read_tokens BIGINT NOT NULL DEFAULT 0;
ALTER TABLE runs ADD COLUMN IF NOT EXISTS total_tokens BIGINT NOT NULL DEFAULT 0;
ALTER TABLE runs ADD COLUMN IF NOT EXISTS primary_harness TEXT NOT NULL DEFAULT '';
ALTER TABLE runs ADD COLUMN IF NOT EXISTS primary_model TEXT NOT NULL DEFAULT '';
ALTER TABLE runs ADD COLUMN IF NOT EXISTS first_window_title TEXT NOT NULL DEFAULT '';
ALTER TABLE runs ADD COLUMN IF NOT EXISTS first_app TEXT NOT NULL DEFAULT '';
ALTER TABLE runs ADD COLUMN IF NOT EXISTS latest_description TEXT NOT NULL DEFAULT '';
ALTER TABLE runs ADD COLUMN IF NOT EXISTS min_span_unix BIGINT NOT NULL DEFAULT 0;
ALTER TABLE runs ADD COLUMN IF NOT EXISTS max_span_unix BIGINT NOT NULL DEFAULT 0;
ALTER TABLE runs ADD COLUMN IF NOT EXISTS last_activity_unix BIGINT NOT NULL DEFAULT 0;
ALTER TABLE runs ADD COLUMN IF NOT EXISTS usage_summary TEXT NOT NULL DEFAULT '';
ALTER TABLE runs ADD COLUMN IF NOT EXISTS manifest_synced INTEGER NOT NULL DEFAULT 0;
ALTER TABLE runs ADD COLUMN IF NOT EXISTS finalized_at TEXT NOT NULL DEFAULT '';
ALTER TABLE runs ADD COLUMN IF NOT EXISTS outcome TEXT NOT NULL DEFAULT '';
ALTER TABLE runs ADD COLUMN IF NOT EXISTS outcome_detail TEXT NOT NULL DEFAULT '';
ALTER TABLE runs ADD COLUMN IF NOT EXISTS min_frame_ts TEXT NOT NULL DEFAULT '';
ALTER TABLE runs ADD COLUMN IF NOT EXISTS max_frame_ts TEXT NOT NULL DEFAULT '';
ALTER TABLE runs ADD COLUMN IF NOT EXISTS preview_seq INTEGER NOT NULL DEFAULT 0;
ALTER TABLE runs ADD COLUMN IF NOT EXISTS preview_branch TEXT NOT NULL DEFAULT '';
ALTER TABLE runs ADD COLUMN IF NOT EXISTS preview_trigger TEXT NOT NULL DEFAULT '';
ALTER TABLE runs ADD COLUMN IF NOT EXISTS preview_app TEXT NOT NULL DEFAULT '';
ALTER TABLE runs ADD COLUMN IF NOT EXISTS preview_window TEXT NOT NULL DEFAULT '';
ALTER TABLE runs ADD COLUMN IF NOT EXISTS preview_has_thumb INTEGER NOT NULL DEFAULT 0;
ALTER TABLE runs ADD COLUMN IF NOT EXISTS preview_ready INTEGER NOT NULL DEFAULT 0;

CREATE INDEX IF NOT EXISTS usage_events_org_at ON usage_events (org_id, at);
CREATE INDEX IF NOT EXISTS audit_log_org_tool_at ON audit_log (org_id, tool, at);
CREATE INDEX IF NOT EXISTS audit_log_org_at ON audit_log (org_id, at);
CREATE INDEX IF NOT EXISTS runs_org_created_at ON runs (org_id, created_at);
CREATE INDEX IF NOT EXISTS runs_org_unfinalized ON runs (org_id, created_unix ASC, id ASC) WHERE finalized = 0;
CREATE INDEX IF NOT EXISTS runs_org_last_act ON runs (org_id, last_activity_unix DESC, id DESC);
CREATE INDEX IF NOT EXISTS runs_org_tokens ON runs (org_id, total_tokens DESC, created_unix DESC, id DESC);
CREATE INDEX IF NOT EXISTS runs_org_harness ON runs (org_id, lower(primary_harness), created_unix DESC, id DESC) WHERE primary_harness <> '';
CREATE INDEX IF NOT EXISTS runs_org_model ON runs (org_id, lower(primary_model), created_unix DESC, id DESC) WHERE primary_model <> '';
CREATE INDEX IF NOT EXISTS trace_events_run_kind ON trace_events (org_id, run_id, kind, ts_unix, id);
`

// postgresV26 adds org-level PII redaction control (enabled by default).
const postgresV26 = `
ALTER TABLE orgs ADD COLUMN IF NOT EXISTS redact_pii INTEGER NOT NULL DEFAULT 1;
`

// postgresV27 widens orgs and runs retention_days CHECK constraints to support
// Enterprise 365+ day retention (up to 3650 days, plus NULL / forever) and
// normalizes legacy enterprise_custom plan rows to enterprise.
const postgresV27 = `
ALTER TABLE orgs DROP CONSTRAINT IF EXISTS orgs_retention_days_chk;
ALTER TABLE orgs ADD CONSTRAINT orgs_retention_days_chk CHECK (
  retention_days IS NULL OR (retention_days >= 1 AND retention_days <= 3650)
);
ALTER TABLE runs DROP CONSTRAINT IF EXISTS runs_retention_chk;
ALTER TABLE runs ADD CONSTRAINT runs_retention_chk CHECK (
  retention_forever IN (0, 1)
  AND (retention_days IS NULL OR (retention_days >= 1 AND retention_days <= 3650))
  AND NOT (retention_forever = 1 AND retention_days IS NOT NULL)
);
SELECT set_config('app.admin_access', '1', true);
UPDATE orgs SET plan = 'enterprise' WHERE plan = 'enterprise_custom';
`

// postgresV28 adds Session Marketplace add-on subscriptions, completed-session
// publication watermarks, legacy outbox rows, and Vertex AI Catch
// plugin documents, all under forced Row-Level Security.
var postgresV28 = `
CREATE TABLE IF NOT EXISTS org_plugin_subscriptions (
  org_id TEXT NOT NULL,
  plugin_id TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'active',
  cancel_at_period_end INTEGER NOT NULL DEFAULT 0,
  current_period_end TEXT NOT NULL DEFAULT '',
  trigger_mode TEXT NOT NULL DEFAULT 'smart_auto',
  included_monthly_docs INTEGER NOT NULL DEFAULT 100,
  used_docs_month TEXT NOT NULL DEFAULT '',
  used_docs_count INTEGER NOT NULL DEFAULT 0,
  stripe_customer TEXT NOT NULL DEFAULT '',
  stripe_sub TEXT NOT NULL DEFAULT '',
  stripe_meter_item TEXT NOT NULL DEFAULT '',
  subscribed_by_email TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  PRIMARY KEY (org_id, plugin_id)
);
CREATE INDEX IF NOT EXISTS org_plugin_subs_stripe_sub ON org_plugin_subscriptions (stripe_sub) WHERE stripe_sub <> '';
ALTER TABLE org_plugin_subscriptions ENABLE ROW LEVEL SECURITY;
ALTER TABLE org_plugin_subscriptions FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS org_plugin_subs_org ON org_plugin_subscriptions;
CREATE POLICY org_plugin_subs_org ON org_plugin_subscriptions FOR ALL
  USING (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1')
  WITH CHECK (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1');
DROP POLICY IF EXISTS admin_all ON org_plugin_subscriptions;
CREATE POLICY admin_all ON org_plugin_subscriptions FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');

CREATE TABLE IF NOT EXISTS session_publications (
  org_id TEXT NOT NULL,
  session_id TEXT NOT NULL,
  session_revision INTEGER NOT NULL DEFAULT 1,
  run_count INTEGER NOT NULL DEFAULT 0,
  latest_run_id TEXT NOT NULL DEFAULT '',
  last_finalized_unix BIGINT NOT NULL DEFAULT 0,
  published_at TEXT NOT NULL,
  PRIMARY KEY (org_id, session_id)
);
ALTER TABLE session_publications ENABLE ROW LEVEL SECURITY;
ALTER TABLE session_publications FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS session_publications_org ON session_publications;
CREATE POLICY session_publications_org ON session_publications FOR ALL
  USING (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1')
  WITH CHECK (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1');
DROP POLICY IF EXISTS admin_all ON session_publications;
CREATE POLICY admin_all ON session_publications FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');

CREATE TABLE IF NOT EXISTS marketplace_outbox (
  id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
  topic TEXT NOT NULL,
  msg_key TEXT NOT NULL,
  headers_json TEXT NOT NULL DEFAULT '{}',
  payload_json TEXT NOT NULL DEFAULT '',
  overflow_key TEXT NOT NULL DEFAULT '',
  attempts INTEGER NOT NULL DEFAULT 0,
  next_attempt_unix BIGINT NOT NULL DEFAULT 0,
  last_error TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  published_at TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS marketplace_outbox_pending ON marketplace_outbox (next_attempt_unix, created_at) WHERE published_at = '';
ALTER TABLE marketplace_outbox ENABLE ROW LEVEL SECURITY;
ALTER TABLE marketplace_outbox FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS marketplace_outbox_org ON marketplace_outbox;
CREATE POLICY marketplace_outbox_org ON marketplace_outbox FOR ALL
  USING (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1')
  WITH CHECK (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1');
DROP POLICY IF EXISTS admin_all ON marketplace_outbox;
CREATE POLICY admin_all ON marketplace_outbox FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');

CREATE TABLE IF NOT EXISTS plugin_catch_documents (
  org_id TEXT NOT NULL,
  session_id TEXT NOT NULL,
  session_revision INTEGER NOT NULL DEFAULT 1,
  status TEXT NOT NULL DEFAULT 'queued',
  title TEXT NOT NULL DEFAULT '',
  owner_email TEXT NOT NULL DEFAULT '',
  visibility TEXT NOT NULL DEFAULT 'private',
  discoverability TEXT NOT NULL DEFAULT 'hidden',
  git_repo TEXT NOT NULL DEFAULT '',
  git_branch TEXT NOT NULL DEFAULT '',
  harness TEXT NOT NULL DEFAULT '',
  model_name TEXT NOT NULL DEFAULT '',
  run_count INTEGER NOT NULL DEFAULT 0,
  step_count INTEGER NOT NULL DEFAULT 0,
  screenshot_count INTEGER NOT NULL DEFAULT 0,
  verdict TEXT NOT NULL DEFAULT '',
  diff_triage TEXT NOT NULL DEFAULT '',
  tldr TEXT NOT NULL DEFAULT '',
  mermaid_diagram TEXT NOT NULL DEFAULT '',
  sections_json TEXT NOT NULL DEFAULT '{}',
  markdown TEXT NOT NULL DEFAULT '',
  vertex_model TEXT NOT NULL DEFAULT '',
  input_tokens BIGINT NOT NULL DEFAULT 0,
  output_tokens BIGINT NOT NULL DEFAULT 0,
  error_message TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  updated_unix BIGINT NOT NULL DEFAULT 0,
  search_tsv tsvector GENERATED ALWAYS AS (` + pgVectorExpr("", []string{"title", "tldr", "verdict", "markdown", "git_repo", "session_id"}) + `) STORED,
  PRIMARY KEY (org_id, session_id)
);
CREATE INDEX IF NOT EXISTS plugin_catch_docs_org_updated ON plugin_catch_documents (org_id, updated_unix DESC, session_id DESC);
CREATE INDEX IF NOT EXISTS plugin_catch_docs_search ON plugin_catch_documents USING gin (search_tsv);
ALTER TABLE plugin_catch_documents ENABLE ROW LEVEL SECURITY;
ALTER TABLE plugin_catch_documents FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS plugin_catch_docs_select ON plugin_catch_documents;
CREATE POLICY plugin_catch_docs_select ON plugin_catch_documents FOR SELECT
  USING (org_id = current_setting('app.org_id', true) OR visibility = 'public' OR current_setting('app.marketplace_worker', true) = '1');
DROP POLICY IF EXISTS plugin_catch_docs_write ON plugin_catch_documents;
CREATE POLICY plugin_catch_docs_write ON plugin_catch_documents FOR ALL
  USING (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1')
  WITH CHECK (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1');
DROP POLICY IF EXISTS admin_all ON plugin_catch_documents;
CREATE POLICY admin_all ON plugin_catch_documents FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');
`

var v28Tables = []string{"org_plugin_subscriptions", "session_publications", "marketplace_outbox", "plugin_catch_documents"}

// postgresV29 adds team_members.role ('member' | 'admin'), org-wide plugin
// enablement (org_plugin_subscriptions.enabled), hierarchical team/squad
// plugin enablement rules (plugin_group_settings), and explicit Catch sharing
// columns/constraints (access_set, share_id) under forced RLS.
const postgresV29 = `
ALTER TABLE team_members ADD COLUMN IF NOT EXISTS role TEXT NOT NULL DEFAULT 'member';
ALTER TABLE org_plugin_subscriptions ADD COLUMN IF NOT EXISTS enabled INTEGER NOT NULL DEFAULT 1;
ALTER TABLE plugin_catch_documents ADD COLUMN IF NOT EXISTS access_set INTEGER NOT NULL DEFAULT 0;
ALTER TABLE plugin_catch_documents ADD COLUMN IF NOT EXISTS share_id TEXT NOT NULL DEFAULT '';
ALTER TABLE plugin_catch_documents DROP CONSTRAINT IF EXISTS plugin_catch_docs_access_chk;
ALTER TABLE plugin_catch_documents ADD CONSTRAINT plugin_catch_docs_access_chk CHECK (
  visibility IN ('private', 'squad', 'team', 'org', 'public')
  AND discoverability IN ('hidden', 'squad', 'team', 'org')
  AND (
    discoverability = 'hidden'
    OR (discoverability = 'squad' AND visibility IN ('squad', 'team', 'org', 'public'))
    OR (discoverability = 'team' AND visibility IN ('team', 'org', 'public'))
    OR (discoverability = 'org' AND visibility IN ('org', 'public'))
  )
);
CREATE INDEX IF NOT EXISTS plugin_catch_docs_share_id ON plugin_catch_documents (share_id) WHERE share_id <> '';
CREATE INDEX IF NOT EXISTS plugin_catch_docs_public_sess ON plugin_catch_documents (session_id) WHERE visibility = 'public';

CREATE TABLE IF NOT EXISTS plugin_group_settings (
  org_id TEXT NOT NULL,
  plugin_id TEXT NOT NULL,
  scope_kind TEXT NOT NULL,
  scope_id TEXT NOT NULL,
  enabled INTEGER NOT NULL DEFAULT 1,
  updated_by TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL,
  PRIMARY KEY (org_id, plugin_id, scope_kind, scope_id),
  CONSTRAINT plugin_group_settings_scope_chk CHECK (scope_kind IN ('team', 'squad'))
);
CREATE INDEX IF NOT EXISTS plugin_group_settings_org_plugin ON plugin_group_settings (org_id, plugin_id);
ALTER TABLE plugin_group_settings ENABLE ROW LEVEL SECURITY;
ALTER TABLE plugin_group_settings FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS plugin_group_settings_org ON plugin_group_settings;
CREATE POLICY plugin_group_settings_org ON plugin_group_settings FOR ALL
  USING (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1')
  WITH CHECK (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1');
DROP POLICY IF EXISTS admin_all ON plugin_group_settings;
CREATE POLICY admin_all ON plugin_group_settings FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');
`

var v29Tables = []string{"plugin_group_settings"}

// postgresV30 adds plugin_lore_syncs and plugin_lore_pages for the Lore living
// engineering wiki Session Marketplace plugin under forced Row-Level Security.
var postgresV30 = `
CREATE TABLE IF NOT EXISTS plugin_lore_syncs (
  org_id TEXT NOT NULL,
  session_id TEXT NOT NULL,
  session_revision INTEGER NOT NULL DEFAULT 1,
  status TEXT NOT NULL DEFAULT 'queued',
  title TEXT NOT NULL DEFAULT '',
  owner_email TEXT NOT NULL DEFAULT '',
  visibility TEXT NOT NULL DEFAULT 'private',
  discoverability TEXT NOT NULL DEFAULT 'hidden',
  access_set INTEGER NOT NULL DEFAULT 0,
  share_id TEXT NOT NULL DEFAULT '',
  repo_key TEXT NOT NULL DEFAULT '',
  git_repo TEXT NOT NULL DEFAULT '',
  git_branch TEXT NOT NULL DEFAULT '',
  harness TEXT NOT NULL DEFAULT '',
  model_name TEXT NOT NULL DEFAULT '',
  run_count INTEGER NOT NULL DEFAULT 0,
  step_count INTEGER NOT NULL DEFAULT 0,
  screenshot_count INTEGER NOT NULL DEFAULT 0,
  pages_created INTEGER NOT NULL DEFAULT 0,
  pages_updated INTEGER NOT NULL DEFAULT 0,
  summary TEXT NOT NULL DEFAULT '',
  sync_json TEXT NOT NULL DEFAULT '{}',
  markdown TEXT NOT NULL DEFAULT '',
  vertex_model TEXT NOT NULL DEFAULT '',
  input_tokens BIGINT NOT NULL DEFAULT 0,
  output_tokens BIGINT NOT NULL DEFAULT 0,
  error_message TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  updated_unix BIGINT NOT NULL DEFAULT 0,
  search_tsv tsvector GENERATED ALWAYS AS (` + pgVectorExpr("", []string{"title", "summary", "markdown", "repo_key", "git_repo", "session_id"}) + `) STORED,
  PRIMARY KEY (org_id, session_id),
  CONSTRAINT plugin_lore_syncs_access_chk CHECK (
    visibility IN ('private', 'squad', 'team', 'org', 'public')
    AND discoverability IN ('hidden', 'squad', 'team', 'org')
    AND (
      discoverability = 'hidden'
      OR (discoverability = 'squad' AND visibility IN ('squad', 'team', 'org', 'public'))
      OR (discoverability = 'team' AND visibility IN ('team', 'org', 'public'))
      OR (discoverability = 'org' AND visibility IN ('org', 'public'))
    )
  )
);
CREATE INDEX IF NOT EXISTS plugin_lore_syncs_org_updated ON plugin_lore_syncs (org_id, updated_unix DESC, session_id DESC);
CREATE INDEX IF NOT EXISTS plugin_lore_syncs_search ON plugin_lore_syncs USING gin (search_tsv);
CREATE INDEX IF NOT EXISTS plugin_lore_syncs_share_id ON plugin_lore_syncs (share_id) WHERE share_id <> '';
CREATE INDEX IF NOT EXISTS plugin_lore_syncs_public_sess ON plugin_lore_syncs (session_id) WHERE visibility = 'public';
ALTER TABLE plugin_lore_syncs ENABLE ROW LEVEL SECURITY;
ALTER TABLE plugin_lore_syncs FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS plugin_lore_syncs_select ON plugin_lore_syncs;
CREATE POLICY plugin_lore_syncs_select ON plugin_lore_syncs FOR SELECT
  USING (org_id = current_setting('app.org_id', true) OR visibility = 'public' OR current_setting('app.marketplace_worker', true) = '1');
DROP POLICY IF EXISTS plugin_lore_syncs_write ON plugin_lore_syncs;
CREATE POLICY plugin_lore_syncs_write ON plugin_lore_syncs FOR ALL
  USING (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1')
  WITH CHECK (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1');
DROP POLICY IF EXISTS admin_all ON plugin_lore_syncs;
CREATE POLICY admin_all ON plugin_lore_syncs FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');

CREATE TABLE IF NOT EXISTS plugin_lore_pages (
  org_id TEXT NOT NULL,
  repo_key TEXT NOT NULL,
  slug TEXT NOT NULL,
  share_id TEXT NOT NULL DEFAULT '',
  revision INTEGER NOT NULL DEFAULT 1,
  operation TEXT NOT NULL DEFAULT 'created',
  category TEXT NOT NULL DEFAULT 'Overview',
  title TEXT NOT NULL DEFAULT '',
  summary TEXT NOT NULL DEFAULT '',
  read_time TEXT NOT NULL DEFAULT '3 min read',
  owner_email TEXT NOT NULL DEFAULT '',
  visibility TEXT NOT NULL DEFAULT 'private',
  discoverability TEXT NOT NULL DEFAULT 'hidden',
  access_set INTEGER NOT NULL DEFAULT 0,
  last_session_id TEXT NOT NULL DEFAULT '',
  session_count INTEGER NOT NULL DEFAULT 1,
  page_json TEXT NOT NULL DEFAULT '{}',
  markdown TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  updated_unix BIGINT NOT NULL DEFAULT 0,
  search_tsv tsvector GENERATED ALWAYS AS (` + pgVectorExpr("", []string{"title", "summary", "category", "markdown", "repo_key", "slug"}) + `) STORED,
  PRIMARY KEY (org_id, repo_key, slug),
  CONSTRAINT plugin_lore_pages_access_chk CHECK (
    visibility IN ('private', 'squad', 'team', 'org', 'public')
    AND discoverability IN ('hidden', 'squad', 'team', 'org')
    AND (
      discoverability = 'hidden'
      OR (discoverability = 'squad' AND visibility IN ('squad', 'team', 'org', 'public'))
      OR (discoverability = 'team' AND visibility IN ('team', 'org', 'public'))
      OR (discoverability = 'org' AND visibility IN ('org', 'public'))
    )
  )
);
CREATE INDEX IF NOT EXISTS plugin_lore_pages_org_updated ON plugin_lore_pages (org_id, updated_unix DESC);
CREATE INDEX IF NOT EXISTS plugin_lore_pages_search ON plugin_lore_pages USING gin (search_tsv);
CREATE INDEX IF NOT EXISTS plugin_lore_pages_share_id ON plugin_lore_pages (share_id) WHERE share_id <> '';
ALTER TABLE plugin_lore_pages ENABLE ROW LEVEL SECURITY;
ALTER TABLE plugin_lore_pages FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS plugin_lore_pages_select ON plugin_lore_pages;
CREATE POLICY plugin_lore_pages_select ON plugin_lore_pages FOR SELECT
  USING (org_id = current_setting('app.org_id', true) OR visibility = 'public' OR current_setting('app.marketplace_worker', true) = '1');
DROP POLICY IF EXISTS plugin_lore_pages_write ON plugin_lore_pages;
CREATE POLICY plugin_lore_pages_write ON plugin_lore_pages FOR ALL
  USING (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1')
  WITH CHECK (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1');
DROP POLICY IF EXISTS admin_all ON plugin_lore_pages;
CREATE POLICY admin_all ON plugin_lore_pages FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');
`

var v30Tables = []string{"plugin_lore_syncs", "plugin_lore_pages"}

// postgresV31 adds Stride session efficiency & shorter-path audit documents
// (plugin_stride_documents) under forced Row-Level Security.
var postgresV31 = `
CREATE TABLE IF NOT EXISTS plugin_stride_documents (
  org_id TEXT NOT NULL,
  session_id TEXT NOT NULL,
  share_id TEXT NOT NULL DEFAULT '',
  session_revision INTEGER NOT NULL DEFAULT 1,
  status TEXT NOT NULL DEFAULT 'queued',
  title TEXT NOT NULL DEFAULT '',
  owner_email TEXT NOT NULL DEFAULT '',
  visibility TEXT NOT NULL DEFAULT 'private',
  discoverability TEXT NOT NULL DEFAULT 'hidden',
  access_set INTEGER NOT NULL DEFAULT 0,
  git_repo TEXT NOT NULL DEFAULT '',
  git_branch TEXT NOT NULL DEFAULT '',
  harness TEXT NOT NULL DEFAULT '',
  model_name TEXT NOT NULL DEFAULT '',
  run_count INTEGER NOT NULL DEFAULT 0,
  step_count INTEGER NOT NULL DEFAULT 0,
  screenshot_count INTEGER NOT NULL DEFAULT 0,
  score INTEGER NOT NULL DEFAULT 0,
  recoverable_seconds INTEGER NOT NULL DEFAULT 0,
  avoidable_calls INTEGER NOT NULL DEFAULT 0,
  verdict TEXT NOT NULL DEFAULT '',
  hotspots_json TEXT NOT NULL DEFAULT '[]',
  tldr TEXT NOT NULL DEFAULT '',
  mermaid_diagram TEXT NOT NULL DEFAULT '',
  sections_json TEXT NOT NULL DEFAULT '{}',
  markdown TEXT NOT NULL DEFAULT '',
  agents_md TEXT NOT NULL DEFAULT '',
  vertex_model TEXT NOT NULL DEFAULT '',
  input_tokens BIGINT NOT NULL DEFAULT 0,
  output_tokens BIGINT NOT NULL DEFAULT 0,
  error_message TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  updated_unix BIGINT NOT NULL DEFAULT 0,
  search_tsv tsvector GENERATED ALWAYS AS (` + pgVectorExpr("", []string{"title", "tldr", "verdict", "markdown", "agents_md", "git_repo", "session_id"}) + `) STORED,
  PRIMARY KEY (org_id, session_id),
  CONSTRAINT plugin_stride_docs_score_chk CHECK (score >= 0 AND score <= 100),
  CONSTRAINT plugin_stride_docs_access_chk CHECK (
    visibility IN ('private', 'squad', 'team', 'org', 'public')
    AND discoverability IN ('hidden', 'squad', 'team', 'org')
    AND (
      discoverability = 'hidden'
      OR (discoverability = 'squad' AND visibility IN ('squad', 'team', 'org', 'public'))
      OR (discoverability = 'team' AND visibility IN ('team', 'org', 'public'))
      OR (discoverability = 'org' AND visibility IN ('org', 'public'))
    )
  )
);
CREATE INDEX IF NOT EXISTS plugin_stride_docs_org_updated ON plugin_stride_documents (org_id, updated_unix DESC, session_id DESC);
CREATE INDEX IF NOT EXISTS plugin_stride_docs_share_id ON plugin_stride_documents (share_id) WHERE share_id <> '';
CREATE INDEX IF NOT EXISTS plugin_stride_docs_public_sess ON plugin_stride_documents (session_id) WHERE visibility = 'public';
CREATE INDEX IF NOT EXISTS plugin_stride_docs_search ON plugin_stride_documents USING gin (search_tsv);
ALTER TABLE plugin_stride_documents ENABLE ROW LEVEL SECURITY;
ALTER TABLE plugin_stride_documents FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS plugin_stride_docs_select ON plugin_stride_documents;
CREATE POLICY plugin_stride_docs_select ON plugin_stride_documents FOR SELECT
  USING (org_id = current_setting('app.org_id', true) OR visibility = 'public' OR current_setting('app.marketplace_worker', true) = '1');
DROP POLICY IF EXISTS plugin_stride_docs_write ON plugin_stride_documents;
CREATE POLICY plugin_stride_docs_write ON plugin_stride_documents FOR ALL
  USING (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1')
  WITH CHECK (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1');
DROP POLICY IF EXISTS admin_all ON plugin_stride_documents;
CREATE POLICY admin_all ON plugin_stride_documents FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');
`

var v31Tables = []string{"plugin_stride_documents"}

// postgresV32 adds plugin_audit_documents for Session Marketplace Security (Aegis)
// and Compliance (Attest) plugins with 0-100 numeric scores, framework mappings,
// baked PII-redacted frame manifests, and forced Row-Level Security.
var postgresV32 = `
CREATE TABLE IF NOT EXISTS plugin_audit_documents (
  org_id TEXT NOT NULL,
  plugin_id TEXT NOT NULL,
  session_id TEXT NOT NULL,
  session_revision INTEGER NOT NULL DEFAULT 1,
  status TEXT NOT NULL DEFAULT 'queued',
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
  run_count INTEGER NOT NULL DEFAULT 0,
  step_count INTEGER NOT NULL DEFAULT 0,
  screenshot_count INTEGER NOT NULL DEFAULT 0,
  score INTEGER NOT NULL DEFAULT 0,
  verdict TEXT NOT NULL DEFAULT '',
  summary TEXT NOT NULL DEFAULT '',
  frameworks_json TEXT NOT NULL DEFAULT '[]',
  sections_json TEXT NOT NULL DEFAULT '{}',
  markdown TEXT NOT NULL DEFAULT '',
  attestation_json TEXT NOT NULL DEFAULT '{}',
  redacted_frames_json TEXT NOT NULL DEFAULT '{}',
  vertex_model TEXT NOT NULL DEFAULT '',
  input_tokens BIGINT NOT NULL DEFAULT 0,
  output_tokens BIGINT NOT NULL DEFAULT 0,
  error_message TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  updated_unix BIGINT NOT NULL DEFAULT 0,
  search_tsv tsvector GENERATED ALWAYS AS (` + pgVectorExpr("", []string{"title", "summary", "verdict", "markdown", "git_repo", "session_id"}) + `) STORED,
  PRIMARY KEY (org_id, plugin_id, session_id),
  CONSTRAINT plugin_audit_docs_plugin_chk CHECK (plugin_id IN ('aegis', 'attest')),
  CONSTRAINT plugin_audit_docs_score_chk CHECK (score >= 0 AND score <= 100),
  CONSTRAINT plugin_audit_docs_access_chk CHECK (
    visibility IN ('private', 'squad', 'team', 'org', 'public')
    AND discoverability IN ('hidden', 'squad', 'team', 'org')
    AND (
      discoverability = 'hidden'
      OR (discoverability = 'squad' AND visibility IN ('squad', 'team', 'org', 'public'))
      OR (discoverability = 'team' AND visibility IN ('team', 'org', 'public'))
      OR (discoverability = 'org' AND visibility IN ('org', 'public'))
    )
  )
);
CREATE INDEX IF NOT EXISTS plugin_audit_docs_org_plugin_updated ON plugin_audit_documents (org_id, plugin_id, updated_unix DESC, session_id DESC);
CREATE INDEX IF NOT EXISTS plugin_audit_docs_share_id ON plugin_audit_documents (plugin_id, share_id) WHERE share_id <> '';
CREATE INDEX IF NOT EXISTS plugin_audit_docs_public_sess ON plugin_audit_documents (plugin_id, session_id) WHERE visibility = 'public';
CREATE INDEX IF NOT EXISTS plugin_audit_docs_search ON plugin_audit_documents USING gin (search_tsv);
ALTER TABLE plugin_audit_documents ENABLE ROW LEVEL SECURITY;
ALTER TABLE plugin_audit_documents FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS plugin_audit_docs_select ON plugin_audit_documents;
CREATE POLICY plugin_audit_docs_select ON plugin_audit_documents FOR SELECT
  USING (org_id = current_setting('app.org_id', true) OR visibility = 'public' OR current_setting('app.marketplace_worker', true) = '1');
DROP POLICY IF EXISTS plugin_audit_docs_write ON plugin_audit_documents;
CREATE POLICY plugin_audit_docs_write ON plugin_audit_documents FOR ALL
  USING (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1')
  WITH CHECK (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1');
DROP POLICY IF EXISTS admin_all ON plugin_audit_documents;
CREATE POLICY admin_all ON plugin_audit_documents FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');
`

var v32Tables = []string{"plugin_audit_documents"}

// postgresV33 adds SchemaWatch API, database migration, and contract compatibility
// documents (plugin_schemawatch_documents) under forced Row-Level Security.
var postgresV33 = `
CREATE TABLE IF NOT EXISTS plugin_schemawatch_documents (
  org_id TEXT NOT NULL,
  session_id TEXT NOT NULL,
  share_id TEXT NOT NULL DEFAULT '',
  session_revision INTEGER NOT NULL DEFAULT 1,
  status TEXT NOT NULL DEFAULT 'queued',
  title TEXT NOT NULL DEFAULT '',
  owner_email TEXT NOT NULL DEFAULT '',
  visibility TEXT NOT NULL DEFAULT 'private',
  discoverability TEXT NOT NULL DEFAULT 'hidden',
  access_set INTEGER NOT NULL DEFAULT 0,
  git_repo TEXT NOT NULL DEFAULT '',
  git_branch TEXT NOT NULL DEFAULT '',
  harness TEXT NOT NULL DEFAULT '',
  model_name TEXT NOT NULL DEFAULT '',
  run_count INTEGER NOT NULL DEFAULT 0,
  step_count INTEGER NOT NULL DEFAULT 0,
  screenshot_count INTEGER NOT NULL DEFAULT 0,
  score INTEGER NOT NULL DEFAULT 0,
  breaking_count INTEGER NOT NULL DEFAULT 0,
  migration_count INTEGER NOT NULL DEFAULT 0,
  drift_count INTEGER NOT NULL DEFAULT 0,
  verdict TEXT NOT NULL DEFAULT '',
  surfaces_json TEXT NOT NULL DEFAULT '[]',
  tldr TEXT NOT NULL DEFAULT '',
  mermaid_diagram TEXT NOT NULL DEFAULT '',
  sections_json TEXT NOT NULL DEFAULT '{}',
  markdown TEXT NOT NULL DEFAULT '',
  upgrade_notes TEXT NOT NULL DEFAULT '',
  vertex_model TEXT NOT NULL DEFAULT '',
  input_tokens BIGINT NOT NULL DEFAULT 0,
  output_tokens BIGINT NOT NULL DEFAULT 0,
  error_message TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  updated_unix BIGINT NOT NULL DEFAULT 0,
  search_tsv tsvector GENERATED ALWAYS AS (` + pgVectorExpr("", []string{"title", "tldr", "verdict", "markdown", "upgrade_notes", "git_repo", "session_id"}) + `) STORED,
  PRIMARY KEY (org_id, session_id),
  CONSTRAINT plugin_schemawatch_docs_score_chk CHECK (score >= 0 AND score <= 100),
  CONSTRAINT plugin_schemawatch_docs_access_chk CHECK (
    visibility IN ('private', 'squad', 'team', 'org', 'public')
    AND discoverability IN ('hidden', 'squad', 'team', 'org')
    AND (
      discoverability = 'hidden'
      OR (discoverability = 'squad' AND visibility IN ('squad', 'team', 'org', 'public'))
      OR (discoverability = 'team' AND visibility IN ('team', 'org', 'public'))
      OR (discoverability = 'org' AND visibility IN ('org', 'public'))
    )
  )
);
CREATE INDEX IF NOT EXISTS plugin_schemawatch_docs_org_updated ON plugin_schemawatch_documents (org_id, updated_unix DESC, session_id DESC);
CREATE INDEX IF NOT EXISTS plugin_schemawatch_docs_share_id ON plugin_schemawatch_documents (share_id) WHERE share_id <> '';
CREATE INDEX IF NOT EXISTS plugin_schemawatch_docs_public_sess ON plugin_schemawatch_documents (session_id) WHERE visibility = 'public';
CREATE INDEX IF NOT EXISTS plugin_schemawatch_docs_search ON plugin_schemawatch_documents USING gin (search_tsv);
ALTER TABLE plugin_schemawatch_documents ENABLE ROW LEVEL SECURITY;
ALTER TABLE plugin_schemawatch_documents FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS plugin_schemawatch_docs_select ON plugin_schemawatch_documents;
CREATE POLICY plugin_schemawatch_docs_select ON plugin_schemawatch_documents FOR SELECT
  USING (org_id = current_setting('app.org_id', true) OR visibility = 'public' OR current_setting('app.marketplace_worker', true) = '1');
DROP POLICY IF EXISTS plugin_schemawatch_docs_write ON plugin_schemawatch_documents;
CREATE POLICY plugin_schemawatch_docs_write ON plugin_schemawatch_documents FOR ALL
  USING (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1')
  WITH CHECK (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1');
DROP POLICY IF EXISTS admin_all ON plugin_schemawatch_documents;
CREATE POLICY admin_all ON plugin_schemawatch_documents FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');
`

var v33Tables = []string{"plugin_schemawatch_documents"}

// postgresV34 adds plugin_debtradar_documents for Session Marketplace DebtRadar
// pre-merge shortcut & hidden-debt scans under forced Row-Level Security.
var postgresV34 = `
CREATE TABLE IF NOT EXISTS plugin_debtradar_documents (
  org_id TEXT NOT NULL,
  session_id TEXT NOT NULL,
  share_id TEXT NOT NULL DEFAULT '',
  session_revision INTEGER NOT NULL DEFAULT 1,
  status TEXT NOT NULL DEFAULT 'queued',
  title TEXT NOT NULL DEFAULT '',
  owner_email TEXT NOT NULL DEFAULT '',
  visibility TEXT NOT NULL DEFAULT 'private',
  discoverability TEXT NOT NULL DEFAULT 'hidden',
  access_set INTEGER NOT NULL DEFAULT 0,
  git_repo TEXT NOT NULL DEFAULT '',
  git_branch TEXT NOT NULL DEFAULT '',
  harness TEXT NOT NULL DEFAULT '',
  model_name TEXT NOT NULL DEFAULT '',
  run_count INTEGER NOT NULL DEFAULT 0,
  step_count INTEGER NOT NULL DEFAULT 0,
  screenshot_count INTEGER NOT NULL DEFAULT 0,
  score INTEGER NOT NULL DEFAULT 0,
  shortcut_count INTEGER NOT NULL DEFAULT 0,
  unlogged_count INTEGER NOT NULL DEFAULT 0,
  paydown_minutes INTEGER NOT NULL DEFAULT 0,
  verdict TEXT NOT NULL DEFAULT '',
  hotspots_json TEXT NOT NULL DEFAULT '[]',
  tldr TEXT NOT NULL DEFAULT '',
  mermaid_diagram TEXT NOT NULL DEFAULT '',
  sections_json TEXT NOT NULL DEFAULT '{}',
  markdown TEXT NOT NULL DEFAULT '',
  checklist_md TEXT NOT NULL DEFAULT '',
  vertex_model TEXT NOT NULL DEFAULT '',
  input_tokens BIGINT NOT NULL DEFAULT 0,
  output_tokens BIGINT NOT NULL DEFAULT 0,
  error_message TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  updated_unix BIGINT NOT NULL DEFAULT 0,
  search_tsv tsvector GENERATED ALWAYS AS (` + pgVectorExpr("", []string{"title", "tldr", "verdict", "markdown", "checklist_md", "git_repo", "session_id"}) + `) STORED,
  PRIMARY KEY (org_id, session_id),
  CONSTRAINT plugin_debtradar_docs_score_chk CHECK (score >= 0 AND score <= 100),
  CONSTRAINT plugin_debtradar_docs_access_chk CHECK (
    visibility IN ('private', 'squad', 'team', 'org', 'public')
    AND discoverability IN ('hidden', 'squad', 'team', 'org')
    AND (
      discoverability = 'hidden'
      OR (discoverability = 'squad' AND visibility IN ('squad', 'team', 'org', 'public'))
      OR (discoverability = 'team' AND visibility IN ('team', 'org', 'public'))
      OR (discoverability = 'org' AND visibility IN ('org', 'public'))
    )
  )
);
CREATE INDEX IF NOT EXISTS plugin_debtradar_docs_org_updated ON plugin_debtradar_documents (org_id, updated_unix DESC, session_id DESC);
CREATE INDEX IF NOT EXISTS plugin_debtradar_docs_share_id ON plugin_debtradar_documents (share_id) WHERE share_id <> '';
CREATE INDEX IF NOT EXISTS plugin_debtradar_docs_public_sess ON plugin_debtradar_documents (session_id) WHERE visibility = 'public';
CREATE INDEX IF NOT EXISTS plugin_debtradar_docs_search ON plugin_debtradar_documents USING gin (search_tsv);
ALTER TABLE plugin_debtradar_documents ENABLE ROW LEVEL SECURITY;
ALTER TABLE plugin_debtradar_documents FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS plugin_debtradar_docs_select ON plugin_debtradar_documents;
CREATE POLICY plugin_debtradar_docs_select ON plugin_debtradar_documents FOR SELECT
  USING (org_id = current_setting('app.org_id', true) OR visibility = 'public' OR current_setting('app.marketplace_worker', true) = '1');
DROP POLICY IF EXISTS plugin_debtradar_docs_write ON plugin_debtradar_documents;
CREATE POLICY plugin_debtradar_docs_write ON plugin_debtradar_documents FOR ALL
  USING (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1')
  WITH CHECK (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1');
DROP POLICY IF EXISTS admin_all ON plugin_debtradar_documents;
CREATE POLICY admin_all ON plugin_debtradar_documents FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');
`

var v34Tables = []string{"plugin_debtradar_documents"}

// postgresV35 adds plugin_guidecraft_documents for the GuideCraft step-by-step
// product guide & walkthrough plugin under forced Row-Level Security.
var postgresV35 = `
CREATE TABLE IF NOT EXISTS plugin_guidecraft_documents (
  org_id TEXT NOT NULL,
  session_id TEXT NOT NULL,
  share_id TEXT NOT NULL DEFAULT '',
  session_revision INTEGER NOT NULL DEFAULT 1,
  status TEXT NOT NULL DEFAULT 'queued',
  title TEXT NOT NULL DEFAULT '',
  owner_email TEXT NOT NULL DEFAULT '',
  visibility TEXT NOT NULL DEFAULT 'private',
  discoverability TEXT NOT NULL DEFAULT 'hidden',
  access_set INTEGER NOT NULL DEFAULT 0,
  git_repo TEXT NOT NULL DEFAULT '',
  git_branch TEXT NOT NULL DEFAULT '',
  harness TEXT NOT NULL DEFAULT '',
  model_name TEXT NOT NULL DEFAULT '',
  run_count INTEGER NOT NULL DEFAULT 0,
  step_count INTEGER NOT NULL DEFAULT 0,
  screenshot_count INTEGER NOT NULL DEFAULT 0,
  readiness_score INTEGER NOT NULL DEFAULT 0,
  guide_step_count INTEGER NOT NULL DEFAULT 0,
  audience TEXT NOT NULL DEFAULT '',
  verdict TEXT NOT NULL DEFAULT '',
  summary TEXT NOT NULL DEFAULT '',
  sections_json TEXT NOT NULL DEFAULT '{}',
  markdown TEXT NOT NULL DEFAULT '',
  embed_html TEXT NOT NULL DEFAULT '',
  redacted_frames_json TEXT NOT NULL DEFAULT '{}',
  vertex_model TEXT NOT NULL DEFAULT '',
  input_tokens BIGINT NOT NULL DEFAULT 0,
  output_tokens BIGINT NOT NULL DEFAULT 0,
  error_message TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  updated_unix BIGINT NOT NULL DEFAULT 0,
  search_tsv tsvector GENERATED ALWAYS AS (` + pgVectorExpr("", []string{"title", "summary", "verdict", "audience", "markdown", "git_repo", "session_id"}) + `) STORED,
  PRIMARY KEY (org_id, session_id),
  CONSTRAINT plugin_guidecraft_docs_score_chk CHECK (readiness_score >= 0 AND readiness_score <= 100),
  CONSTRAINT plugin_guidecraft_docs_access_chk CHECK (
    visibility IN ('private', 'squad', 'team', 'org', 'public')
    AND discoverability IN ('hidden', 'squad', 'team', 'org')
    AND (
      discoverability = 'hidden'
      OR (discoverability = 'squad' AND visibility IN ('squad', 'team', 'org', 'public'))
      OR (discoverability = 'team' AND visibility IN ('team', 'org', 'public'))
      OR (discoverability = 'org' AND visibility IN ('org', 'public'))
    )
  )
);
CREATE INDEX IF NOT EXISTS plugin_guidecraft_docs_org_updated ON plugin_guidecraft_documents (org_id, updated_unix DESC, session_id DESC);
CREATE INDEX IF NOT EXISTS plugin_guidecraft_docs_share_id ON plugin_guidecraft_documents (share_id) WHERE share_id <> '';
CREATE INDEX IF NOT EXISTS plugin_guidecraft_docs_public_sess ON plugin_guidecraft_documents (session_id) WHERE visibility = 'public';
CREATE INDEX IF NOT EXISTS plugin_guidecraft_docs_search ON plugin_guidecraft_documents USING gin (search_tsv);
ALTER TABLE plugin_guidecraft_documents ENABLE ROW LEVEL SECURITY;
ALTER TABLE plugin_guidecraft_documents FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS plugin_guidecraft_docs_select ON plugin_guidecraft_documents;
CREATE POLICY plugin_guidecraft_docs_select ON plugin_guidecraft_documents FOR SELECT
  USING (org_id = current_setting('app.org_id', true) OR visibility = 'public' OR current_setting('app.marketplace_worker', true) = '1');
DROP POLICY IF EXISTS plugin_guidecraft_docs_write ON plugin_guidecraft_documents;
CREATE POLICY plugin_guidecraft_docs_write ON plugin_guidecraft_documents FOR ALL
  USING (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1')
  WITH CHECK (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1');
DROP POLICY IF EXISTS admin_all ON plugin_guidecraft_documents;
CREATE POLICY admin_all ON plugin_guidecraft_documents FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');
`

var v35Tables = []string{"plugin_guidecraft_documents"}

// postgresV36 adds ShipLog multi-audience release notes & changelog documents
// (plugin_shiplog_documents) with baked share-safe frame manifests under forced Row-Level Security.
var postgresV36 = `
CREATE TABLE IF NOT EXISTS plugin_shiplog_documents (
  org_id TEXT NOT NULL,
  session_id TEXT NOT NULL,
  share_id TEXT NOT NULL DEFAULT '',
  session_revision INTEGER NOT NULL DEFAULT 1,
  status TEXT NOT NULL DEFAULT 'queued',
  title TEXT NOT NULL DEFAULT '',
  release_headline TEXT NOT NULL DEFAULT '',
  version_tag TEXT NOT NULL DEFAULT '',
  change_kind TEXT NOT NULL DEFAULT 'feature',
  pushed_or_pr INTEGER NOT NULL DEFAULT 0,
  owner_email TEXT NOT NULL DEFAULT '',
  visibility TEXT NOT NULL DEFAULT 'private',
  discoverability TEXT NOT NULL DEFAULT 'hidden',
  access_set INTEGER NOT NULL DEFAULT 0,
  repo_key TEXT NOT NULL DEFAULT '',
  git_repo TEXT NOT NULL DEFAULT '',
  git_branch TEXT NOT NULL DEFAULT '',
  harness TEXT NOT NULL DEFAULT '',
  model_name TEXT NOT NULL DEFAULT '',
  run_count INTEGER NOT NULL DEFAULT 0,
  step_count INTEGER NOT NULL DEFAULT 0,
  screenshot_count INTEGER NOT NULL DEFAULT 0,
  highlight_count INTEGER NOT NULL DEFAULT 0,
  breaking_count INTEGER NOT NULL DEFAULT 0,
  summary TEXT NOT NULL DEFAULT '',
  mermaid_diagram TEXT NOT NULL DEFAULT '',
  sections_json TEXT NOT NULL DEFAULT '{}',
  customer_markdown TEXT NOT NULL DEFAULT '',
  enablement_markdown TEXT NOT NULL DEFAULT '',
  engineering_markdown TEXT NOT NULL DEFAULT '',
  markdown TEXT NOT NULL DEFAULT '',
  redacted_frames_json TEXT NOT NULL DEFAULT '{}',
  vertex_model TEXT NOT NULL DEFAULT '',
  input_tokens BIGINT NOT NULL DEFAULT 0,
  output_tokens BIGINT NOT NULL DEFAULT 0,
  error_message TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  updated_unix BIGINT NOT NULL DEFAULT 0,
  search_tsv tsvector GENERATED ALWAYS AS (` + pgVectorExpr("", []string{"title", "release_headline", "summary", "customer_markdown", "enablement_markdown", "engineering_markdown", "git_repo", "git_branch", "session_id"}) + `) STORED,
  PRIMARY KEY (org_id, session_id),
  CONSTRAINT plugin_shiplog_docs_access_chk CHECK (
    visibility IN ('private', 'squad', 'team', 'org', 'public')
    AND discoverability IN ('hidden', 'squad', 'team', 'org')
    AND (
      discoverability = 'hidden'
      OR (discoverability = 'squad' AND visibility IN ('squad', 'team', 'org', 'public'))
      OR (discoverability = 'team' AND visibility IN ('team', 'org', 'public'))
      OR (discoverability = 'org' AND visibility IN ('org', 'public'))
    )
  )
);
CREATE INDEX IF NOT EXISTS plugin_shiplog_docs_org_updated ON plugin_shiplog_documents (org_id, updated_unix DESC, session_id DESC);
CREATE INDEX IF NOT EXISTS plugin_shiplog_docs_repo_updated ON plugin_shiplog_documents (org_id, repo_key, updated_unix DESC);
CREATE INDEX IF NOT EXISTS plugin_shiplog_docs_share_id ON plugin_shiplog_documents (share_id) WHERE share_id <> '';
CREATE INDEX IF NOT EXISTS plugin_shiplog_docs_public_sess ON plugin_shiplog_documents (session_id) WHERE visibility = 'public';
CREATE INDEX IF NOT EXISTS plugin_shiplog_docs_search ON plugin_shiplog_documents USING gin (search_tsv);
ALTER TABLE plugin_shiplog_documents ENABLE ROW LEVEL SECURITY;
ALTER TABLE plugin_shiplog_documents FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS plugin_shiplog_docs_select ON plugin_shiplog_documents;
CREATE POLICY plugin_shiplog_docs_select ON plugin_shiplog_documents FOR SELECT
  USING (org_id = current_setting('app.org_id', true) OR visibility = 'public' OR current_setting('app.marketplace_worker', true) = '1');
DROP POLICY IF EXISTS plugin_shiplog_docs_write ON plugin_shiplog_documents;
CREATE POLICY plugin_shiplog_docs_write ON plugin_shiplog_documents FOR ALL
  USING (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1')
  WITH CHECK (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1');
DROP POLICY IF EXISTS admin_all ON plugin_shiplog_documents;
CREATE POLICY admin_all ON plugin_shiplog_documents FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');
`

var v36Tables = []string{"plugin_shiplog_documents"}

// postgresV37 adds plugin_techradar_sweeps and plugin_techradar_blips for the
// TechRadar living sonar radar Session Marketplace plugin under forced RLS.
var postgresV37 = `
CREATE TABLE IF NOT EXISTS plugin_techradar_sweeps (
  org_id TEXT NOT NULL,
  session_id TEXT NOT NULL,
  share_id TEXT NOT NULL DEFAULT '',
  session_revision INTEGER NOT NULL DEFAULT 1,
  status TEXT NOT NULL DEFAULT 'queued',
  title TEXT NOT NULL DEFAULT '',
  owner_email TEXT NOT NULL DEFAULT '',
  visibility TEXT NOT NULL DEFAULT 'private',
  discoverability TEXT NOT NULL DEFAULT 'hidden',
  access_set INTEGER NOT NULL DEFAULT 0,
  repo_key TEXT NOT NULL DEFAULT '',
  git_repo TEXT NOT NULL DEFAULT '',
  git_branch TEXT NOT NULL DEFAULT '',
  harness TEXT NOT NULL DEFAULT '',
  model_name TEXT NOT NULL DEFAULT '',
  run_count INTEGER NOT NULL DEFAULT 0,
  step_count INTEGER NOT NULL DEFAULT 0,
  screenshot_count INTEGER NOT NULL DEFAULT 0,
  blips_created INTEGER NOT NULL DEFAULT 0,
  blips_moved INTEGER NOT NULL DEFAULT 0,
  blips_updated INTEGER NOT NULL DEFAULT 0,
  migrations_count INTEGER NOT NULL DEFAULT 0,
  summary TEXT NOT NULL DEFAULT '',
  sweep_json TEXT NOT NULL DEFAULT '{}',
  markdown TEXT NOT NULL DEFAULT '',
  vertex_model TEXT NOT NULL DEFAULT '',
  input_tokens BIGINT NOT NULL DEFAULT 0,
  output_tokens BIGINT NOT NULL DEFAULT 0,
  error_message TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  updated_unix BIGINT NOT NULL DEFAULT 0,
  search_tsv tsvector GENERATED ALWAYS AS (` + pgVectorExpr("", []string{"title", "summary", "markdown", "repo_key", "git_repo", "session_id"}) + `) STORED,
  PRIMARY KEY (org_id, session_id),
  CONSTRAINT plugin_techradar_sweeps_access_chk CHECK (
    visibility IN ('private', 'squad', 'team', 'org', 'public')
    AND discoverability IN ('hidden', 'squad', 'team', 'org')
    AND (
      discoverability = 'hidden'
      OR (discoverability = 'squad' AND visibility IN ('squad', 'team', 'org', 'public'))
      OR (discoverability = 'team' AND visibility IN ('team', 'org', 'public'))
      OR (discoverability = 'org' AND visibility IN ('org', 'public'))
    )
  )
);
CREATE INDEX IF NOT EXISTS plugin_techradar_sweeps_org_updated ON plugin_techradar_sweeps (org_id, updated_unix DESC, session_id DESC);
CREATE INDEX IF NOT EXISTS plugin_techradar_sweeps_search ON plugin_techradar_sweeps USING gin (search_tsv);
CREATE INDEX IF NOT EXISTS plugin_techradar_sweeps_share_id ON plugin_techradar_sweeps (share_id) WHERE share_id <> '';
CREATE INDEX IF NOT EXISTS plugin_techradar_sweeps_public_sess ON plugin_techradar_sweeps (session_id) WHERE visibility = 'public';
ALTER TABLE plugin_techradar_sweeps ENABLE ROW LEVEL SECURITY;
ALTER TABLE plugin_techradar_sweeps FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS plugin_techradar_sweeps_select ON plugin_techradar_sweeps;
CREATE POLICY plugin_techradar_sweeps_select ON plugin_techradar_sweeps FOR SELECT
  USING (org_id = current_setting('app.org_id', true) OR visibility = 'public' OR current_setting('app.marketplace_worker', true) = '1');
DROP POLICY IF EXISTS plugin_techradar_sweeps_write ON plugin_techradar_sweeps;
CREATE POLICY plugin_techradar_sweeps_write ON plugin_techradar_sweeps FOR ALL
  USING (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1')
  WITH CHECK (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1');
DROP POLICY IF EXISTS admin_all ON plugin_techradar_sweeps;
CREATE POLICY admin_all ON plugin_techradar_sweeps FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');

CREATE TABLE IF NOT EXISTS plugin_techradar_blips (
  org_id TEXT NOT NULL,
  tech_key TEXT NOT NULL,
  share_id TEXT NOT NULL DEFAULT '',
  revision INTEGER NOT NULL DEFAULT 1,
  name TEXT NOT NULL DEFAULT '',
  quadrant TEXT NOT NULL DEFAULT 'languages_frameworks',
  ring TEXT NOT NULL DEFAULT 'prototyping',
  previous_ring TEXT NOT NULL DEFAULT '',
  movement TEXT NOT NULL DEFAULT 'new',
  confidence INTEGER NOT NULL DEFAULT 75,
  migrating_to TEXT NOT NULL DEFAULT '',
  version_hint TEXT NOT NULL DEFAULT '',
  summary TEXT NOT NULL DEFAULT '',
  owner_email TEXT NOT NULL DEFAULT '',
  visibility TEXT NOT NULL DEFAULT 'private',
  discoverability TEXT NOT NULL DEFAULT 'hidden',
  access_set INTEGER NOT NULL DEFAULT 0,
  first_session_id TEXT NOT NULL DEFAULT '',
  last_session_id TEXT NOT NULL DEFAULT '',
  last_repo_key TEXT NOT NULL DEFAULT '',
  session_count INTEGER NOT NULL DEFAULT 1,
  repo_count INTEGER NOT NULL DEFAULT 1,
  repos_json TEXT NOT NULL DEFAULT '[]',
  blip_json TEXT NOT NULL DEFAULT '{}',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  updated_unix BIGINT NOT NULL DEFAULT 0,
  search_tsv tsvector GENERATED ALWAYS AS (` + pgVectorExpr("", []string{"name", "tech_key", "summary", "quadrant", "ring", "migrating_to", "last_repo_key", "repos_json"}) + `) STORED,
  PRIMARY KEY (org_id, tech_key),
  CONSTRAINT plugin_techradar_blips_ring_chk CHECK (ring IN ('adopted', 'testing', 'prototyping', 'migrating', 'hold')),
  CONSTRAINT plugin_techradar_blips_conf_chk CHECK (confidence >= 0 AND confidence <= 100),
  CONSTRAINT plugin_techradar_blips_access_chk CHECK (
    visibility IN ('private', 'squad', 'team', 'org', 'public')
    AND discoverability IN ('hidden', 'squad', 'team', 'org')
    AND (
      discoverability = 'hidden'
      OR (discoverability = 'squad' AND visibility IN ('squad', 'team', 'org', 'public'))
      OR (discoverability = 'team' AND visibility IN ('team', 'org', 'public'))
      OR (discoverability = 'org' AND visibility IN ('org', 'public'))
    )
  )
);
CREATE INDEX IF NOT EXISTS plugin_techradar_blips_org_updated ON plugin_techradar_blips (org_id, updated_unix DESC);
CREATE INDEX IF NOT EXISTS plugin_techradar_blips_search ON plugin_techradar_blips USING gin (search_tsv);
CREATE INDEX IF NOT EXISTS plugin_techradar_blips_share_id ON plugin_techradar_blips (share_id) WHERE share_id <> '';
ALTER TABLE plugin_techradar_blips ENABLE ROW LEVEL SECURITY;
ALTER TABLE plugin_techradar_blips FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS plugin_techradar_blips_select ON plugin_techradar_blips;
CREATE POLICY plugin_techradar_blips_select ON plugin_techradar_blips FOR SELECT
  USING (org_id = current_setting('app.org_id', true) OR visibility = 'public' OR current_setting('app.marketplace_worker', true) = '1');
DROP POLICY IF EXISTS plugin_techradar_blips_write ON plugin_techradar_blips;
CREATE POLICY plugin_techradar_blips_write ON plugin_techradar_blips FOR ALL
  USING (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1')
  WITH CHECK (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1');
DROP POLICY IF EXISTS admin_all ON plugin_techradar_blips;
CREATE POLICY admin_all ON plugin_techradar_blips FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');
`

var v37Tables = []string{"plugin_techradar_sweeps", "plugin_techradar_blips"}

// postgresV38 adds per-member plugin notification toggle (defaulting off = 0) on members.
const postgresV38 = `
ALTER TABLE members ADD COLUMN IF NOT EXISTS notify_plugins INTEGER NOT NULL DEFAULT 0;
`

// postgresV39 adds TestForge runnable E2E + unit/regression test suite documents
// (plugin_testforge_documents) under forced Row-Level Security.
var postgresV39 = `
CREATE TABLE IF NOT EXISTS plugin_testforge_documents (
  org_id TEXT NOT NULL,
  session_id TEXT NOT NULL,
  share_id TEXT NOT NULL DEFAULT '',
  session_revision INTEGER NOT NULL DEFAULT 1,
  status TEXT NOT NULL DEFAULT 'queued',
  title TEXT NOT NULL DEFAULT '',
  owner_email TEXT NOT NULL DEFAULT '',
  visibility TEXT NOT NULL DEFAULT 'private',
  discoverability TEXT NOT NULL DEFAULT 'hidden',
  access_set INTEGER NOT NULL DEFAULT 0,
  git_repo TEXT NOT NULL DEFAULT '',
  git_branch TEXT NOT NULL DEFAULT '',
  harness TEXT NOT NULL DEFAULT '',
  model_name TEXT NOT NULL DEFAULT '',
  run_count INTEGER NOT NULL DEFAULT 0,
  step_count INTEGER NOT NULL DEFAULT 0,
  screenshot_count INTEGER NOT NULL DEFAULT 0,
  score INTEGER NOT NULL DEFAULT 0,
  verdict TEXT NOT NULL DEFAULT '',
  e2e_count INTEGER NOT NULL DEFAULT 0,
  unit_count INTEGER NOT NULL DEFAULT 0,
  regression_count INTEGER NOT NULL DEFAULT 0,
  primary_stack TEXT NOT NULL DEFAULT '',
  tldr TEXT NOT NULL DEFAULT '',
  mermaid_diagram TEXT NOT NULL DEFAULT '',
  sections_json TEXT NOT NULL DEFAULT '{}',
  playwright_spec TEXT NOT NULL DEFAULT '',
  cypress_spec TEXT NOT NULL DEFAULT '',
  unit_test_code TEXT NOT NULL DEFAULT '',
  markdown TEXT NOT NULL DEFAULT '',
  vertex_model TEXT NOT NULL DEFAULT '',
  input_tokens BIGINT NOT NULL DEFAULT 0,
  output_tokens BIGINT NOT NULL DEFAULT 0,
  error_message TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  updated_unix BIGINT NOT NULL DEFAULT 0,
  search_tsv tsvector GENERATED ALWAYS AS (` + pgVectorExpr("", []string{"title", "tldr", "verdict", "primary_stack", "markdown", "playwright_spec", "unit_test_code", "git_repo", "git_branch", "session_id"}) + `) STORED,
  PRIMARY KEY (org_id, session_id),
  CONSTRAINT plugin_testforge_docs_score_chk CHECK (score >= 0 AND score <= 100),
  CONSTRAINT plugin_testforge_docs_access_chk CHECK (
    visibility IN ('private', 'squad', 'team', 'org', 'public')
    AND discoverability IN ('hidden', 'squad', 'team', 'org')
    AND (
      discoverability = 'hidden'
      OR (discoverability = 'squad' AND visibility IN ('squad', 'team', 'org', 'public'))
      OR (discoverability = 'team' AND visibility IN ('team', 'org', 'public'))
      OR (discoverability = 'org' AND visibility IN ('org', 'public'))
    )
  )
);
CREATE INDEX IF NOT EXISTS plugin_testforge_docs_org_updated ON plugin_testforge_documents (org_id, updated_unix DESC, session_id DESC);
CREATE INDEX IF NOT EXISTS plugin_testforge_docs_share_id ON plugin_testforge_documents (share_id) WHERE share_id <> '';
CREATE INDEX IF NOT EXISTS plugin_testforge_docs_public_sess ON plugin_testforge_documents (session_id) WHERE visibility = 'public';
CREATE INDEX IF NOT EXISTS plugin_testforge_docs_search ON plugin_testforge_documents USING gin (search_tsv);
ALTER TABLE plugin_testforge_documents ENABLE ROW LEVEL SECURITY;
ALTER TABLE plugin_testforge_documents FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS plugin_testforge_docs_select ON plugin_testforge_documents;
CREATE POLICY plugin_testforge_docs_select ON plugin_testforge_documents FOR SELECT
  USING (org_id = current_setting('app.org_id', true) OR visibility = 'public' OR current_setting('app.marketplace_worker', true) = '1');
DROP POLICY IF EXISTS plugin_testforge_docs_write ON plugin_testforge_documents;
CREATE POLICY plugin_testforge_docs_write ON plugin_testforge_documents FOR ALL
  USING (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1')
  WITH CHECK (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1');
DROP POLICY IF EXISTS admin_all ON plugin_testforge_documents;
CREATE POLICY admin_all ON plugin_testforge_documents FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');
`

var v39Tables = []string{"plugin_testforge_documents"}

// postgresV40 adds shared human + MCP collaboration tables (plugin_comments and
// plugin_task_states) across all 11 Session Marketplace plugins under forced Row-Level Security.
var postgresV40 = `
CREATE TABLE IF NOT EXISTS plugin_comments (
  id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
  plugin_id TEXT NOT NULL,
  target_id TEXT NOT NULL,
  task_id TEXT NOT NULL DEFAULT '',
  author TEXT NOT NULL DEFAULT '',
  author_kind TEXT NOT NULL DEFAULT 'human',
  text TEXT NOT NULL,
  created_at TEXT NOT NULL,
  created_unix BIGINT NOT NULL DEFAULT 0,
  CONSTRAINT plugin_comments_author_kind_chk CHECK (author_kind IN ('human', 'mcp'))
);
CREATE INDEX IF NOT EXISTS plugin_comments_org_target ON plugin_comments (org_id, plugin_id, target_id, created_unix ASC, id ASC);
ALTER TABLE plugin_comments ENABLE ROW LEVEL SECURITY;
ALTER TABLE plugin_comments FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS plugin_comments_org ON plugin_comments;
CREATE POLICY plugin_comments_org ON plugin_comments FOR ALL
  USING (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1')
  WITH CHECK (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1');
DROP POLICY IF EXISTS admin_all ON plugin_comments;
CREATE POLICY admin_all ON plugin_comments FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');

CREATE TABLE IF NOT EXISTS plugin_task_states (
  org_id TEXT NOT NULL,
  plugin_id TEXT NOT NULL,
  target_id TEXT NOT NULL,
  task_id TEXT NOT NULL,
  done INTEGER NOT NULL DEFAULT 0,
  resolution_note TEXT NOT NULL DEFAULT '',
  updated_by TEXT NOT NULL DEFAULT '',
  updated_by_kind TEXT NOT NULL DEFAULT 'human',
  updated_at TEXT NOT NULL,
  updated_unix BIGINT NOT NULL DEFAULT 0,
  PRIMARY KEY (org_id, plugin_id, target_id, task_id),
  CONSTRAINT plugin_task_states_done_chk CHECK (done IN (0, 1)),
  CONSTRAINT plugin_task_states_kind_chk CHECK (updated_by_kind IN ('human', 'mcp'))
);
CREATE INDEX IF NOT EXISTS plugin_task_states_org_target ON plugin_task_states (org_id, plugin_id, target_id);
ALTER TABLE plugin_task_states ENABLE ROW LEVEL SECURITY;
ALTER TABLE plugin_task_states FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS plugin_task_states_org ON plugin_task_states;
CREATE POLICY plugin_task_states_org ON plugin_task_states FOR ALL
  USING (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1')
  WITH CHECK (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1');
DROP POLICY IF EXISTS admin_all ON plugin_task_states;
CREATE POLICY admin_all ON plugin_task_states FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');
`

var v40Tables = []string{"plugin_comments", "plugin_task_states"}

// postgresV41 adds a monotonic per-run feedback_seq counter so hooks and daemons
// can skip redundant GET /runs/{id}/feedback polls when nothing changed, and
// rebuilds trace_events.search_tsv with bounded text/args/result slices to cut
// GIN index size and write amplification.
var postgresV41 = `
ALTER TABLE runs ADD COLUMN IF NOT EXISTS feedback_seq BIGINT NOT NULL DEFAULT 0;
ALTER TABLE trace_events DROP COLUMN IF EXISTS search_tsv;
ALTER TABLE trace_events ADD COLUMN search_tsv tsvector
  GENERATED ALWAYS AS (` + pgTraceVectorExpr("") + `) STORED;
CREATE INDEX IF NOT EXISTS trace_events_search ON trace_events USING gin (search_tsv);
`

// postgresV42 adds org_plugin_subscriptions.config_json for per-plugin settings
// (such as PR Sync toggles) and plugin_catch_links to map deterministic Catch
// share IDs to (org_id, session_id) before Catch synthesis completes.
const postgresV42 = `
ALTER TABLE org_plugin_subscriptions ADD COLUMN IF NOT EXISTS config_json TEXT NOT NULL DEFAULT '';

CREATE TABLE IF NOT EXISTS plugin_catch_links (
  share_id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
  session_id TEXT NOT NULL,
  created_at TEXT NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS plugin_catch_links_org_sess ON plugin_catch_links (org_id, session_id);
ALTER TABLE plugin_catch_links ENABLE ROW LEVEL SECURITY;
ALTER TABLE plugin_catch_links FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS plugin_catch_links_org ON plugin_catch_links;
CREATE POLICY plugin_catch_links_org ON plugin_catch_links FOR ALL
  USING (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1')
  WITH CHECK (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1');
DROP POLICY IF EXISTS admin_all ON plugin_catch_links;
CREATE POLICY admin_all ON plugin_catch_links FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');
`

var v42Tables = []string{"plugin_catch_links"}

// postgresV43 adds MCP OAuth 2.1 tables (oauth_clients, oauth_codes, oauth_tokens under forced RLS),
// decoupled screenshot/media purge tracking (runs.media_purged_at), and shared monthly AI plugin
// credit / free auto-Catch counters on orgs.
const postgresV43 = `
ALTER TABLE orgs ADD COLUMN IF NOT EXISTS ai_credits_month TEXT NOT NULL DEFAULT '';
ALTER TABLE orgs ADD COLUMN IF NOT EXISTS ai_credits_used INTEGER NOT NULL DEFAULT 0;
ALTER TABLE orgs ADD COLUMN IF NOT EXISTS auto_catch_count INTEGER NOT NULL DEFAULT 0;
ALTER TABLE runs ADD COLUMN IF NOT EXISTS media_purged_at TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS runs_org_media_purge ON runs (org_id, created_unix, id) WHERE media_purged_at = '';

CREATE TABLE IF NOT EXISTS oauth_clients (
  client_id TEXT PRIMARY KEY,
  client_name TEXT NOT NULL DEFAULT '',
  redirect_uris_json TEXT NOT NULL DEFAULT '[]',
  registration_kind TEXT NOT NULL DEFAULT 'dcr',
  created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS oauth_codes (
  code_hash TEXT PRIMARY KEY,
  client_id TEXT NOT NULL,
  user_email TEXT NOT NULL,
  org_id TEXT NOT NULL,
  redirect_uri TEXT NOT NULL,
  resource TEXT NOT NULL DEFAULT '',
  scopes TEXT NOT NULL,
  code_challenge TEXT NOT NULL,
  code_challenge_method TEXT NOT NULL DEFAULT 'S256',
  expires_unix BIGINT NOT NULL,
  used INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS oauth_codes_org ON oauth_codes (org_id, expires_unix);
ALTER TABLE oauth_codes ENABLE ROW LEVEL SECURITY;
ALTER TABLE oauth_codes FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS oauth_codes_org ON oauth_codes;
CREATE POLICY oauth_codes_org ON oauth_codes FOR ALL
  USING (org_id = current_setting('app.org_id', true) OR current_setting('app.oauth_lookup', true) = '1')
  WITH CHECK (org_id = current_setting('app.org_id', true) OR current_setting('app.oauth_lookup', true) = '1');
DROP POLICY IF EXISTS admin_all ON oauth_codes;
CREATE POLICY admin_all ON oauth_codes FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');

CREATE TABLE IF NOT EXISTS oauth_tokens (
  id TEXT PRIMARY KEY,
  family_id TEXT NOT NULL,
  org_id TEXT NOT NULL,
  user_email TEXT NOT NULL,
  client_id TEXT NOT NULL,
  resource TEXT NOT NULL DEFAULT '',
  scopes TEXT NOT NULL,
  access_hash TEXT NOT NULL UNIQUE,
  refresh_hash TEXT NOT NULL UNIQUE,
  access_expires_unix BIGINT NOT NULL,
  refresh_expires_unix BIGINT NOT NULL,
  revoked INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL,
  last_used_at TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS oauth_tokens_org ON oauth_tokens (org_id, revoked);
CREATE INDEX IF NOT EXISTS oauth_tokens_family ON oauth_tokens (family_id);
ALTER TABLE oauth_tokens ENABLE ROW LEVEL SECURITY;
ALTER TABLE oauth_tokens FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS oauth_tokens_org ON oauth_tokens;
CREATE POLICY oauth_tokens_org ON oauth_tokens FOR ALL
  USING (org_id = current_setting('app.org_id', true) OR current_setting('app.oauth_lookup', true) = '1')
  WITH CHECK (org_id = current_setting('app.org_id', true) OR current_setting('app.oauth_lookup', true) = '1');
DROP POLICY IF EXISTS admin_all ON oauth_tokens;
CREATE POLICY admin_all ON oauth_tokens FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');
`

var v43Tables = []string{"oauth_codes", "oauth_tokens"}

// postgresV44 extends plugin_comments with inline text-selection and image/diagram
// pin anchor metadata, and adds plugin_media_annotations for freehand/shape strokes
// on plugin images and diagrams under forced Row-Level Security.
const postgresV44 = `
ALTER TABLE plugin_comments ADD COLUMN IF NOT EXISTS anchor_kind TEXT NOT NULL DEFAULT '';
ALTER TABLE plugin_comments ADD COLUMN IF NOT EXISTS anchor_id TEXT NOT NULL DEFAULT '';
ALTER TABLE plugin_comments ADD COLUMN IF NOT EXISTS anchor_label TEXT NOT NULL DEFAULT '';
ALTER TABLE plugin_comments ADD COLUMN IF NOT EXISTS selected_text TEXT NOT NULL DEFAULT '';
ALTER TABLE plugin_comments ADD COLUMN IF NOT EXISTS selection_start INTEGER NOT NULL DEFAULT 0;
ALTER TABLE plugin_comments ADD COLUMN IF NOT EXISTS selection_end INTEGER NOT NULL DEFAULT 0;
ALTER TABLE plugin_comments ADD COLUMN IF NOT EXISTS anchor_x DOUBLE PRECISION NOT NULL DEFAULT 0;
ALTER TABLE plugin_comments ADD COLUMN IF NOT EXISTS anchor_y DOUBLE PRECISION NOT NULL DEFAULT 0;

CREATE TABLE IF NOT EXISTS plugin_media_annotations (
  org_id TEXT NOT NULL,
  plugin_id TEXT NOT NULL,
  target_id TEXT NOT NULL,
  media_key TEXT NOT NULL,
  media_label TEXT NOT NULL DEFAULT '',
  strokes_json TEXT NOT NULL DEFAULT '[]',
  version INTEGER NOT NULL DEFAULT 1,
  updated_by TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL,
  updated_unix BIGINT NOT NULL DEFAULT 0,
  PRIMARY KEY (org_id, plugin_id, target_id, media_key)
);
CREATE INDEX IF NOT EXISTS plugin_media_annotations_target ON plugin_media_annotations (org_id, plugin_id, target_id);
ALTER TABLE plugin_media_annotations ENABLE ROW LEVEL SECURITY;
ALTER TABLE plugin_media_annotations FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS plugin_media_annotations_org ON plugin_media_annotations;
CREATE POLICY plugin_media_annotations_org ON plugin_media_annotations FOR ALL
  USING (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1')
  WITH CHECK (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1');
DROP POLICY IF EXISTS admin_all ON plugin_media_annotations;
CREATE POLICY admin_all ON plugin_media_annotations FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');
`

var v44Tables = []string{"plugin_media_annotations"}

// postgresV45 records when an API key was revoked so the Account page can
// display both creation and revocation timestamps.
const postgresV45 = `
ALTER TABLE api_keys ADD COLUMN IF NOT EXISTS revoked_at TEXT NOT NULL DEFAULT '';
`

// postgresV46 clears legacy pre-V2 per-plugin subscription period-end and cancel flags
// from 1st-party 23step plugins (now covered by shared monthly AI credits, with no
// separate plugin subscriptions). Third-party paid plugins with a Stripe sub are untouched.
const postgresV46 = `
UPDATE org_plugin_subscriptions
SET cancel_at_period_end = 0,
    current_period_end = '',
    stripe_meter_item = ''
WHERE stripe_sub = ''
  AND plugin_id IN (
    'bundle', 'catch', 'aegis', 'attest', 'shiplog', 'pr-sync',
    'debtradar', 'schemawatch', 'stride', 'testforge', 'guidecraft', 'lore', 'techradar'
  );
`

// postgresV47 adds marketplace_runtime_leases for active-revision Temporal worker
// fencing and single-leader background session scan coordination under forced RLS.
const postgresV47 = `
CREATE TABLE IF NOT EXISTS marketplace_runtime_leases (
  lease_key TEXT PRIMARY KEY,
  holder_id TEXT NOT NULL DEFAULT '',
  revision_name TEXT NOT NULL DEFAULT '',
  started_unix BIGINT NOT NULL DEFAULT 0,
  heartbeat_unix BIGINT NOT NULL DEFAULT 0,
  lease_until_unix BIGINT NOT NULL DEFAULT 0
);
ALTER TABLE marketplace_runtime_leases ENABLE ROW LEVEL SECURITY;
ALTER TABLE marketplace_runtime_leases FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS marketplace_runtime_leases_worker ON marketplace_runtime_leases;
CREATE POLICY marketplace_runtime_leases_worker ON marketplace_runtime_leases FOR ALL
  USING (current_setting('app.marketplace_worker', true) = '1' OR current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.marketplace_worker', true) = '1' OR current_setting('app.admin_access', true) = '1');
`

var v47Tables = []string{"marketplace_runtime_leases"}

// postgresV48 adds plugin_polygraph_documents for the Polygraph anti-sabotage
// and say-vs-do fidelity audit plugin under forced Row-Level Security.
var postgresV48 = `
CREATE TABLE IF NOT EXISTS plugin_polygraph_documents (
  org_id TEXT NOT NULL,
  session_id TEXT NOT NULL,
  share_id TEXT NOT NULL DEFAULT '',
  session_revision INTEGER NOT NULL DEFAULT 1,
  status TEXT NOT NULL DEFAULT 'queued',
  title TEXT NOT NULL DEFAULT '',
  owner_email TEXT NOT NULL DEFAULT '',
  visibility TEXT NOT NULL DEFAULT 'private',
  discoverability TEXT NOT NULL DEFAULT 'hidden',
  access_set INTEGER NOT NULL DEFAULT 0,
  git_repo TEXT NOT NULL DEFAULT '',
  git_branch TEXT NOT NULL DEFAULT '',
  harness TEXT NOT NULL DEFAULT '',
  model_name TEXT NOT NULL DEFAULT '',
  run_count INTEGER NOT NULL DEFAULT 0,
  step_count INTEGER NOT NULL DEFAULT 0,
  screenshot_count INTEGER NOT NULL DEFAULT 0,
  score INTEGER NOT NULL DEFAULT 0,
  anomaly_count INTEGER NOT NULL DEFAULT 0,
  contradiction_count INTEGER NOT NULL DEFAULT 0,
  tamper_count INTEGER NOT NULL DEFAULT 0,
  verdict TEXT NOT NULL DEFAULT '',
  hotspots_json TEXT NOT NULL DEFAULT '[]',
  tldr TEXT NOT NULL DEFAULT '',
  mermaid_diagram TEXT NOT NULL DEFAULT '',
  sections_json TEXT NOT NULL DEFAULT '{}',
  markdown TEXT NOT NULL DEFAULT '',
  checklist_md TEXT NOT NULL DEFAULT '',
  vertex_model TEXT NOT NULL DEFAULT '',
  input_tokens BIGINT NOT NULL DEFAULT 0,
  output_tokens BIGINT NOT NULL DEFAULT 0,
  error_message TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  updated_unix BIGINT NOT NULL DEFAULT 0,
  search_tsv tsvector GENERATED ALWAYS AS (` + pgVectorExpr("", []string{"title", "tldr", "verdict", "markdown", "checklist_md", "git_repo", "git_branch", "session_id"}) + `) STORED,
  PRIMARY KEY (org_id, session_id),
  CONSTRAINT plugin_polygraph_docs_score_chk CHECK (score >= 0 AND score <= 100),
  CONSTRAINT plugin_polygraph_docs_access_chk CHECK (
    visibility IN ('private', 'squad', 'team', 'org', 'public')
    AND discoverability IN ('hidden', 'squad', 'team', 'org')
    AND (
      discoverability = 'hidden'
      OR (discoverability = 'squad' AND visibility IN ('squad', 'team', 'org', 'public'))
      OR (discoverability = 'team' AND visibility IN ('team', 'org', 'public'))
      OR (discoverability = 'org' AND visibility IN ('org', 'public'))
    )
  )
);
CREATE INDEX IF NOT EXISTS plugin_polygraph_docs_org_updated ON plugin_polygraph_documents (org_id, updated_unix DESC, session_id DESC);
CREATE INDEX IF NOT EXISTS plugin_polygraph_docs_share_id ON plugin_polygraph_documents (share_id) WHERE share_id <> '';
CREATE INDEX IF NOT EXISTS plugin_polygraph_docs_public_sess ON plugin_polygraph_documents (session_id) WHERE visibility = 'public';
CREATE INDEX IF NOT EXISTS plugin_polygraph_docs_search ON plugin_polygraph_documents USING gin (search_tsv);
ALTER TABLE plugin_polygraph_documents ENABLE ROW LEVEL SECURITY;
ALTER TABLE plugin_polygraph_documents FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS plugin_polygraph_docs_select ON plugin_polygraph_documents;
CREATE POLICY plugin_polygraph_docs_select ON plugin_polygraph_documents FOR SELECT
  USING (org_id = current_setting('app.org_id', true) OR visibility = 'public' OR current_setting('app.marketplace_worker', true) = '1');
DROP POLICY IF EXISTS plugin_polygraph_docs_write ON plugin_polygraph_documents;
CREATE POLICY plugin_polygraph_docs_write ON plugin_polygraph_documents FOR ALL
  USING (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1')
  WITH CHECK (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1');
DROP POLICY IF EXISTS admin_all ON plugin_polygraph_documents;
CREATE POLICY admin_all ON plugin_polygraph_documents FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');
`

var v48Tables = []string{"plugin_polygraph_documents"}

// postgresV49 adds plugin_share_links (under forced Row-Level Security) so PR Sync
// can reserve deterministic share IDs and live SVG badge endpoints for all session
// plugins before synthesis completes.
const postgresV49 = `
CREATE TABLE IF NOT EXISTS plugin_share_links (
  plugin_id TEXT NOT NULL,
  share_id TEXT NOT NULL,
  org_id TEXT NOT NULL,
  session_id TEXT NOT NULL,
  created_at TEXT NOT NULL,
  PRIMARY KEY (plugin_id, share_id)
);
CREATE UNIQUE INDEX IF NOT EXISTS plugin_share_links_org_plugin_sess ON plugin_share_links (org_id, plugin_id, session_id);
ALTER TABLE plugin_share_links ENABLE ROW LEVEL SECURITY;
ALTER TABLE plugin_share_links FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS plugin_share_links_org ON plugin_share_links;
CREATE POLICY plugin_share_links_org ON plugin_share_links FOR ALL
  USING (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1')
  WITH CHECK (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1');
DROP POLICY IF EXISTS admin_all ON plugin_share_links;
CREATE POLICY admin_all ON plugin_share_links FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');
`

var v49Tables = []string{"plugin_share_links"}

// postgresV50 adds enterprise_inquiries (under forced Row-Level Security) to store
// prefilled Enterprise plan requests submitted from /app/billing/enterprise and
// surface them in the platform admin dashboard.
const postgresV50 = `
CREATE TABLE IF NOT EXISTS enterprise_inquiries (
  id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
  org_name TEXT NOT NULL DEFAULT '',
  submitted_by_email TEXT NOT NULL DEFAULT '',
  contact_name TEXT NOT NULL,
  work_email TEXT NOT NULL,
  company_name TEXT NOT NULL,
  role_title TEXT NOT NULL DEFAULT '',
  seats_needed TEXT NOT NULL,
  monthly_volume TEXT NOT NULL DEFAULT '',
  coding_agents_json TEXT NOT NULL DEFAULT '[]',
  capabilities_json TEXT NOT NULL DEFAULT '[]',
  retention_needs TEXT NOT NULL DEFAULT '',
  sso_provider TEXT NOT NULL DEFAULT '',
  deployment_model TEXT NOT NULL DEFAULT '',
  timeline TEXT NOT NULL,
  billing_preference TEXT NOT NULL DEFAULT '',
  notes TEXT NOT NULL DEFAULT '',
  snapshot_json TEXT NOT NULL DEFAULT '{}',
  status TEXT NOT NULL DEFAULT 'new',
  admin_notes TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS enterprise_inquiries_org_created ON enterprise_inquiries (org_id, created_at DESC);
CREATE INDEX IF NOT EXISTS enterprise_inquiries_created ON enterprise_inquiries (created_at DESC);
ALTER TABLE enterprise_inquiries ENABLE ROW LEVEL SECURITY;
ALTER TABLE enterprise_inquiries FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS enterprise_inquiries_org ON enterprise_inquiries;
CREATE POLICY enterprise_inquiries_org ON enterprise_inquiries FOR ALL
  USING (org_id = current_setting('app.org_id', true))
  WITH CHECK (org_id = current_setting('app.org_id', true));
DROP POLICY IF EXISTS admin_all ON enterprise_inquiries;
CREATE POLICY admin_all ON enterprise_inquiries FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');
`

var v50Tables = []string{"enterprise_inquiries"}

// postgresV51 adds orgs.ai_credits_extra (non-expiring purchased extra AI credit balance)
// and org_credit_purchases (under forced Row-Level Security) for idempotent Stripe
// credit-pack fulfillment and admin credit adjustments.
const postgresV51 = `
ALTER TABLE orgs ADD COLUMN IF NOT EXISTS ai_credits_extra INTEGER NOT NULL DEFAULT 0;

CREATE TABLE IF NOT EXISTS org_credit_purchases (
  id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
  pack_id TEXT NOT NULL DEFAULT '',
  credits INTEGER NOT NULL,
  amount_cents INTEGER NOT NULL DEFAULT 0,
  currency TEXT NOT NULL DEFAULT 'usd',
  source TEXT NOT NULL DEFAULT 'stripe',
  stripe_session_id TEXT NOT NULL DEFAULT '',
  stripe_payment_intent TEXT NOT NULL DEFAULT '',
  stripe_event_id TEXT NOT NULL DEFAULT '',
  purchased_by TEXT NOT NULL DEFAULT '',
  note TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  created_unix BIGINT NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS org_credit_purchases_org ON org_credit_purchases (org_id, created_unix DESC, id DESC);
CREATE UNIQUE INDEX IF NOT EXISTS org_credit_purchases_stripe_session ON org_credit_purchases (stripe_session_id) WHERE stripe_session_id <> '';
ALTER TABLE org_credit_purchases ENABLE ROW LEVEL SECURITY;
ALTER TABLE org_credit_purchases FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS org_credit_purchases_org ON org_credit_purchases;
CREATE POLICY org_credit_purchases_org ON org_credit_purchases FOR ALL
  USING (org_id = current_setting('app.org_id', true))
  WITH CHECK (org_id = current_setting('app.org_id', true));
DROP POLICY IF EXISTS admin_all ON org_credit_purchases;
CREATE POLICY admin_all ON org_credit_purchases FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');
`

var v51Tables = []string{"org_credit_purchases"}

// postgresV52 adds per-organization Enterprise plan custom limit columns
// (seats, monthly runs, and monthly AI credits; 0 = unlimited).
const postgresV52 = `
ALTER TABLE orgs ADD COLUMN IF NOT EXISTS enterprise_seats INTEGER NOT NULL DEFAULT 0;
ALTER TABLE orgs ADD COLUMN IF NOT EXISTS enterprise_runs_per_month INTEGER NOT NULL DEFAULT 0;
ALTER TABLE orgs ADD COLUMN IF NOT EXISTS enterprise_ai_credits INTEGER NOT NULL DEFAULT 0;
`

// postgresV53 adds plugin_skilled_documents for the Skilled on-demand single- and
// multi-session skill distillation plugin under forced Row-Level Security.
var postgresV53 = `
CREATE TABLE IF NOT EXISTS plugin_skilled_documents (
  org_id TEXT NOT NULL,
  session_id TEXT NOT NULL,
  share_id TEXT NOT NULL DEFAULT '',
  source_session_ids_json TEXT NOT NULL DEFAULT '[]',
  source_session_count INTEGER NOT NULL DEFAULT 1,
  session_revision INTEGER NOT NULL DEFAULT 1,
  status TEXT NOT NULL DEFAULT 'queued',
  skill_name TEXT NOT NULL DEFAULT '',
  title TEXT NOT NULL DEFAULT '',
  description TEXT NOT NULL DEFAULT '',
  recommended_scope TEXT NOT NULL DEFAULT 'repository',
  custom_focus TEXT NOT NULL DEFAULT '',
  owner_email TEXT NOT NULL DEFAULT '',
  visibility TEXT NOT NULL DEFAULT 'private',
  discoverability TEXT NOT NULL DEFAULT 'hidden',
  access_set INTEGER NOT NULL DEFAULT 0,
  git_repo TEXT NOT NULL DEFAULT '',
  git_branch TEXT NOT NULL DEFAULT '',
  harness TEXT NOT NULL DEFAULT '',
  model_name TEXT NOT NULL DEFAULT '',
  run_count INTEGER NOT NULL DEFAULT 0,
  step_count INTEGER NOT NULL DEFAULT 0,
  quality_score INTEGER NOT NULL DEFAULT 0,
  skill_step_count INTEGER NOT NULL DEFAULT 0,
  guardrail_count INTEGER NOT NULL DEFAULT 0,
  verdict TEXT NOT NULL DEFAULT '',
  summary TEXT NOT NULL DEFAULT '',
  sections_json TEXT NOT NULL DEFAULT '{}',
  markdown TEXT NOT NULL DEFAULT '',
  vertex_model TEXT NOT NULL DEFAULT '',
  input_tokens BIGINT NOT NULL DEFAULT 0,
  output_tokens BIGINT NOT NULL DEFAULT 0,
  error_message TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  updated_unix BIGINT NOT NULL DEFAULT 0,
  search_tsv tsvector GENERATED ALWAYS AS (` + pgVectorExpr("", []string{"skill_name", "title", "description", "summary", "verdict", "markdown", "git_repo", "session_id"}) + `) STORED,
  PRIMARY KEY (org_id, session_id),
  CONSTRAINT plugin_skilled_docs_score_chk CHECK (quality_score >= 0 AND quality_score <= 100),
  CONSTRAINT plugin_skilled_docs_access_chk CHECK (
    visibility IN ('private', 'squad', 'team', 'org', 'public')
    AND discoverability IN ('hidden', 'squad', 'team', 'org')
    AND (
      discoverability = 'hidden'
      OR (discoverability = 'squad' AND visibility IN ('squad', 'team', 'org', 'public'))
      OR (discoverability = 'team' AND visibility IN ('team', 'org', 'public'))
      OR (discoverability = 'org' AND visibility IN ('org', 'public'))
    )
  )
);
CREATE INDEX IF NOT EXISTS plugin_skilled_docs_org_updated ON plugin_skilled_documents (org_id, updated_unix DESC, session_id DESC);
CREATE INDEX IF NOT EXISTS plugin_skilled_docs_share_id ON plugin_skilled_documents (share_id) WHERE share_id <> '';
CREATE INDEX IF NOT EXISTS plugin_skilled_docs_public_sess ON plugin_skilled_documents (session_id) WHERE visibility = 'public';
CREATE INDEX IF NOT EXISTS plugin_skilled_docs_search ON plugin_skilled_documents USING gin (search_tsv);
ALTER TABLE plugin_skilled_documents ENABLE ROW LEVEL SECURITY;
ALTER TABLE plugin_skilled_documents FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS plugin_skilled_docs_select ON plugin_skilled_documents;
CREATE POLICY plugin_skilled_docs_select ON plugin_skilled_documents FOR SELECT
  USING (org_id = current_setting('app.org_id', true) OR visibility = 'public' OR current_setting('app.marketplace_worker', true) = '1');
DROP POLICY IF EXISTS plugin_skilled_docs_write ON plugin_skilled_documents;
CREATE POLICY plugin_skilled_docs_write ON plugin_skilled_documents FOR ALL
  USING (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1')
  WITH CHECK (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1');
DROP POLICY IF EXISTS admin_all ON plugin_skilled_documents;
CREATE POLICY admin_all ON plugin_skilled_documents FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');
`

var v53Tables = []string{"plugin_skilled_documents"}

// postgresV54 adds org-level static API key enforcement (orgs.api_keys_disabled)
// and device/session labels on OAuth 2.1 authorization codes and tokens.
const postgresV54 = `
ALTER TABLE orgs ADD COLUMN IF NOT EXISTS api_keys_disabled INTEGER NOT NULL DEFAULT 0;
ALTER TABLE oauth_codes ADD COLUMN IF NOT EXISTS label TEXT NOT NULL DEFAULT '';
ALTER TABLE oauth_tokens ADD COLUMN IF NOT EXISTS label TEXT NOT NULL DEFAULT '';
`

// postgresV55 adds memory_chunks for the Shared Team Brain hybrid RAG index
// (selective high-signal run & plugin summaries with tsvector GIN + optional pgvector
// halfvec(768) HNSW cosine index under forced Row-Level Security).
var postgresV55 = `
CREATE TABLE IF NOT EXISTS memory_chunks (
  org_id TEXT NOT NULL,
  chunk_id TEXT NOT NULL,
  source_kind TEXT NOT NULL,
  source_id TEXT NOT NULL,
  run_id TEXT NOT NULL DEFAULT '',
  session_id TEXT NOT NULL DEFAULT '',
  share_id TEXT NOT NULL DEFAULT '',
  owner_email TEXT NOT NULL DEFAULT '',
  visibility TEXT NOT NULL DEFAULT 'private',
  discoverability TEXT NOT NULL DEFAULT 'hidden',
  git_repo TEXT NOT NULL DEFAULT '',
  git_branch TEXT NOT NULL DEFAULT '',
  harness TEXT NOT NULL DEFAULT '',
  model TEXT NOT NULL DEFAULT '',
  section TEXT NOT NULL DEFAULT '',
  title TEXT NOT NULL DEFAULT '',
  content TEXT NOT NULL DEFAULT '',
  content_hash TEXT NOT NULL DEFAULT '',
  step_href TEXT NOT NULL DEFAULT '',
  embedding_model TEXT NOT NULL DEFAULT '',
  embedding_dim INTEGER NOT NULL DEFAULT 0,
  embedding_blob BYTEA,
  created_at TEXT NOT NULL,
  created_unix BIGINT NOT NULL DEFAULT 0,
  updated_unix BIGINT NOT NULL DEFAULT 0,
  search_tsv tsvector GENERATED ALWAYS AS (` + pgVectorExpr("", []string{"title", "section", "content", "git_repo", "git_branch", "harness", "model", "source_kind"}) + `) STORED,
  PRIMARY KEY (org_id, chunk_id)
);
CREATE INDEX IF NOT EXISTS memory_chunks_org_source ON memory_chunks (org_id, source_kind, source_id);
CREATE INDEX IF NOT EXISTS memory_chunks_org_run ON memory_chunks (org_id, run_id) WHERE run_id <> '';
CREATE INDEX IF NOT EXISTS memory_chunks_org_session ON memory_chunks (org_id, session_id) WHERE session_id <> '';
CREATE INDEX IF NOT EXISTS memory_chunks_org_updated ON memory_chunks (org_id, updated_unix DESC, chunk_id DESC);
CREATE INDEX IF NOT EXISTS memory_chunks_search ON memory_chunks USING gin (search_tsv);
ALTER TABLE memory_chunks ENABLE ROW LEVEL SECURITY;
ALTER TABLE memory_chunks FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS memory_chunks_select ON memory_chunks;
CREATE POLICY memory_chunks_select ON memory_chunks FOR SELECT
  USING (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1');
DROP POLICY IF EXISTS memory_chunks_write ON memory_chunks;
CREATE POLICY memory_chunks_write ON memory_chunks FOR ALL
  USING (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1')
  WITH CHECK (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1');
DROP POLICY IF EXISTS admin_all ON memory_chunks;
CREATE POLICY admin_all ON memory_chunks FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');
`

var v55Tables = []string{"memory_chunks"}

// v56 previously provisioned a removed plugin table; applyV56 is a no-op so
// historical migrations advance monotonically without recreating the table.

// postgresV57 adds demo_requests (under forced Row-Level Security) to store
// unauthenticated product demo questionnaires submitted from /demo.
const postgresV57 = `
CREATE TABLE IF NOT EXISTS demo_requests (
  id TEXT PRIMARY KEY,
  contact_name TEXT NOT NULL,
  work_email TEXT NOT NULL DEFAULT '',
  company_name TEXT NOT NULL DEFAULT '',
  features_json TEXT NOT NULL DEFAULT '[]',
  features_other TEXT NOT NULL DEFAULT '',
  agents_json TEXT NOT NULL DEFAULT '[]',
  agents_other TEXT NOT NULL DEFAULT '',
  use_cases_json TEXT NOT NULL DEFAULT '[]',
  use_cases_other TEXT NOT NULL DEFAULT '',
  team_size TEXT NOT NULL DEFAULT '',
  notes TEXT NOT NULL DEFAULT '',
  org_id TEXT NOT NULL DEFAULT '',
  submitted_by_email TEXT NOT NULL DEFAULT '',
  source_referrer TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT 'new',
  admin_notes TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS demo_requests_created ON demo_requests (created_at DESC);
CREATE INDEX IF NOT EXISTS demo_requests_status_created ON demo_requests (status, created_at DESC);
ALTER TABLE demo_requests ENABLE ROW LEVEL SECURITY;
ALTER TABLE demo_requests FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS demo_requests_public_insert ON demo_requests;
CREATE POLICY demo_requests_public_insert ON demo_requests FOR INSERT
  WITH CHECK (current_setting('app.public_demo_submit', true) = '1');
DROP POLICY IF EXISTS admin_all ON demo_requests;
CREATE POLICY admin_all ON demo_requests FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');
`

var v57Tables = []string{"demo_requests"}

// postgresV58 adds local_users (for self-hosted email/password sign-in) plus
// relay_instances and relay_badges (for self-hosted Catch SVG badge relay &
// enterprise redirect links) under forced Row-Level Security.
const postgresV58 = `
CREATE TABLE IF NOT EXISTS local_users (
  email TEXT PRIMARY KEY,
  org_id TEXT NOT NULL DEFAULT '',
  display_name TEXT NOT NULL DEFAULT '',
  password_hash TEXT NOT NULL,
  role TEXT NOT NULL DEFAULT 'member',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
ALTER TABLE local_users ENABLE ROW LEVEL SECURITY;
ALTER TABLE local_users FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS local_users_select ON local_users;
CREATE POLICY local_users_select ON local_users FOR SELECT
  USING (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1' OR current_setting('app.admin_access', true) = '1');
DROP POLICY IF EXISTS local_users_write ON local_users;
CREATE POLICY local_users_write ON local_users FOR ALL
  USING (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1' OR current_setting('app.admin_access', true) = '1')
  WITH CHECK (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1' OR current_setting('app.admin_access', true) = '1');

CREATE TABLE IF NOT EXISTS relay_instances (
  id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
  name TEXT NOT NULL,
  base_url TEXT NOT NULL,
  key_prefix TEXT NOT NULL,
  last4 TEXT NOT NULL,
  key_hash TEXT NOT NULL UNIQUE,
  created_by_email TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  last_used_at TEXT NOT NULL DEFAULT '',
  revoked INTEGER NOT NULL DEFAULT 0,
  revoked_at TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS relay_instances_org_created ON relay_instances (org_id, created_at DESC);
CREATE INDEX IF NOT EXISTS relay_instances_prefix ON relay_instances (key_prefix);
ALTER TABLE relay_instances ENABLE ROW LEVEL SECURITY;
ALTER TABLE relay_instances FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS relay_instances_select ON relay_instances;
CREATE POLICY relay_instances_select ON relay_instances FOR SELECT
  USING (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1' OR current_setting('app.admin_access', true) = '1');
DROP POLICY IF EXISTS relay_instances_write ON relay_instances;
CREATE POLICY relay_instances_write ON relay_instances FOR ALL
  USING (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1' OR current_setting('app.admin_access', true) = '1')
  WITH CHECK (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1' OR current_setting('app.admin_access', true) = '1');

CREATE TABLE IF NOT EXISTS relay_badges (
  id TEXT PRIMARY KEY,
  instance_id TEXT NOT NULL REFERENCES relay_instances(id) ON DELETE CASCADE,
  org_id TEXT NOT NULL,
  kind TEXT NOT NULL DEFAULT 'catch',
  external_share_id TEXT NOT NULL,
  target_path TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'queued',
  verdict TEXT NOT NULL DEFAULT '',
  score INTEGER NOT NULL DEFAULT 0,
  score_set INTEGER NOT NULL DEFAULT 0,
  primary_count INTEGER NOT NULL DEFAULT 0,
  secondary_count INTEGER NOT NULL DEFAULT 0,
  tertiary_count INTEGER NOT NULL DEFAULT 0,
  updated_unix BIGINT NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  UNIQUE(instance_id, kind, external_share_id)
);
CREATE INDEX IF NOT EXISTS relay_badges_instance ON relay_badges (instance_id, updated_unix DESC);
ALTER TABLE relay_badges ENABLE ROW LEVEL SECURITY;
ALTER TABLE relay_badges FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS relay_badges_select ON relay_badges;
CREATE POLICY relay_badges_select ON relay_badges FOR SELECT
  USING (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1' OR current_setting('app.admin_access', true) = '1');
DROP POLICY IF EXISTS relay_badges_write ON relay_badges;
CREATE POLICY relay_badges_write ON relay_badges FOR ALL
  USING (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1' OR current_setting('app.admin_access', true) = '1')
  WITH CHECK (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1' OR current_setting('app.admin_access', true) = '1');
`

var v58Tables = []string{"local_users", "relay_instances", "relay_badges"}

// postgresV59 removes the retired plugin_robocop_documents table and any residual
// rows referencing the removed plugin.
const postgresV59 = `
DROP TABLE IF EXISTS plugin_robocop_documents;
DELETE FROM org_plugin_subscriptions WHERE plugin_id = 'robocop';
DELETE FROM plugin_share_links WHERE plugin_id = 'robocop';
DELETE FROM plugin_group_settings WHERE plugin_id = 'robocop';
DELETE FROM plugin_comments WHERE plugin_id = 'robocop';
DELETE FROM plugin_task_states WHERE plugin_id = 'robocop';
DELETE FROM plugin_media_annotations WHERE plugin_id = 'robocop';
`

// postgresV60 adds shareable organization invite links (org_invites under forced RLS),
// an index on lower(members.email), and a scoped member-lookup read policy on orgs
// so multi-org users can list and switch organizations cleanly under RLS.
const postgresV60 = `
CREATE INDEX IF NOT EXISTS members_email_lower ON members (lower(email));

DROP POLICY IF EXISTS orgs_member_lookup ON orgs;
CREATE POLICY orgs_member_lookup ON orgs FOR SELECT
  USING (
    current_setting('app.member_lookup', true) = '1'
    AND current_setting('app.member_email', true) <> ''
    AND EXISTS (
      SELECT 1 FROM members m
      WHERE m.org_id = orgs.id AND lower(m.email) = lower(current_setting('app.member_email', true))
    )
  );

CREATE TABLE IF NOT EXISTS org_invites (
  id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
  token TEXT NOT NULL DEFAULT '',
  token_hash TEXT NOT NULL UNIQUE,
  token_prefix TEXT NOT NULL DEFAULT '',
  label TEXT NOT NULL DEFAULT '',
  role TEXT NOT NULL DEFAULT 'member',
  max_uses INTEGER NOT NULL DEFAULT 0,
  uses_count INTEGER NOT NULL DEFAULT 0,
  expires_at TEXT NOT NULL DEFAULT '',
  created_by_email TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  revoked INTEGER NOT NULL DEFAULT 0,
  revoked_at TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS org_invites_org_created ON org_invites (org_id, created_at DESC);
ALTER TABLE org_invites ENABLE ROW LEVEL SECURITY;
ALTER TABLE org_invites FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS org_invites_select ON org_invites;
CREATE POLICY org_invites_select ON org_invites FOR SELECT
  USING (
    org_id = current_setting('app.org_id', true)
    OR current_setting('app.invite_lookup', true) = '1'
    OR current_setting('app.admin_access', true) = '1'
  );
DROP POLICY IF EXISTS org_invites_write ON org_invites;
CREATE POLICY org_invites_write ON org_invites FOR ALL
  USING (
    org_id = current_setting('app.org_id', true)
    OR current_setting('app.admin_access', true) = '1'
  )
  WITH CHECK (
    org_id = current_setting('app.org_id', true)
    OR current_setting('app.admin_access', true) = '1'
  );
`

var v60Tables = []string{"org_invites"}

// postgresV61 adds oauth_device_codes under forced RLS for RFC 8628 OAuth 2.0
// Device Authorization Grant (headless / remote CLI sign-in).
const postgresV61 = `
CREATE TABLE IF NOT EXISTS oauth_device_codes (
  device_code_hash TEXT PRIMARY KEY,
  user_code_hash TEXT NOT NULL UNIQUE,
  user_code_display TEXT NOT NULL,
  client_id TEXT NOT NULL,
  resource TEXT NOT NULL DEFAULT '',
  scopes TEXT NOT NULL,
  label TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT 'pending',
  org_id TEXT NOT NULL DEFAULT '',
  user_email TEXT NOT NULL DEFAULT '',
  interval_sec INTEGER NOT NULL DEFAULT 5,
  last_poll_unix BIGINT NOT NULL DEFAULT 0,
  expires_unix BIGINT NOT NULL,
  created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS oauth_device_codes_expires ON oauth_device_codes (expires_unix);
CREATE INDEX IF NOT EXISTS oauth_device_codes_org ON oauth_device_codes (org_id, expires_unix);
ALTER TABLE oauth_device_codes ENABLE ROW LEVEL SECURITY;
ALTER TABLE oauth_device_codes FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS oauth_device_codes_org ON oauth_device_codes;
CREATE POLICY oauth_device_codes_org ON oauth_device_codes FOR ALL
  USING (org_id = current_setting('app.org_id', true) OR current_setting('app.oauth_lookup', true) = '1')
  WITH CHECK (org_id = current_setting('app.org_id', true) OR current_setting('app.oauth_lookup', true) = '1');
DROP POLICY IF EXISTS admin_all ON oauth_device_codes;
CREATE POLICY admin_all ON oauth_device_codes FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');
`

var v61Tables = []string{"oauth_device_codes"}

// postgresV62 renames the Catch plugin tables, column, indexes, constraints,
// RLS policies, and persisted plugin_id/kind/source_kind rows to LastLook.
const postgresV62 = `
ALTER TABLE IF EXISTS plugin_catch_documents RENAME TO plugin_lastlook_documents;
ALTER INDEX IF EXISTS plugin_catch_docs_org_updated RENAME TO plugin_lastlook_docs_org_updated;
ALTER INDEX IF EXISTS plugin_catch_docs_search RENAME TO plugin_lastlook_docs_search;
ALTER INDEX IF EXISTS plugin_catch_docs_share_id RENAME TO plugin_lastlook_docs_share_id;
ALTER INDEX IF EXISTS plugin_catch_docs_public_sess RENAME TO plugin_lastlook_docs_public_sess;
DO $$
BEGIN
  IF EXISTS (
    SELECT 1 FROM pg_constraint
    WHERE conname = 'plugin_catch_docs_access_chk'
      AND conrelid = 'plugin_lastlook_documents'::regclass
  ) THEN
    ALTER TABLE plugin_lastlook_documents
      RENAME CONSTRAINT plugin_catch_docs_access_chk TO plugin_lastlook_docs_access_chk;
  END IF;
END $$;
DROP POLICY IF EXISTS plugin_catch_docs_select ON plugin_lastlook_documents;
DROP POLICY IF EXISTS plugin_lastlook_docs_select ON plugin_lastlook_documents;
CREATE POLICY plugin_lastlook_docs_select ON plugin_lastlook_documents FOR SELECT
  USING (org_id = current_setting('app.org_id', true) OR visibility = 'public' OR current_setting('app.marketplace_worker', true) = '1');
DROP POLICY IF EXISTS plugin_catch_docs_write ON plugin_lastlook_documents;
DROP POLICY IF EXISTS plugin_lastlook_docs_write ON plugin_lastlook_documents;
CREATE POLICY plugin_lastlook_docs_write ON plugin_lastlook_documents FOR ALL
  USING (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1')
  WITH CHECK (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1');

ALTER TABLE IF EXISTS plugin_catch_links RENAME TO plugin_lastlook_links;
ALTER INDEX IF EXISTS plugin_catch_links_org_sess RENAME TO plugin_lastlook_links_org_sess;
DROP POLICY IF EXISTS plugin_catch_links_org ON plugin_lastlook_links;
DROP POLICY IF EXISTS plugin_lastlook_links_org ON plugin_lastlook_links;
CREATE POLICY plugin_lastlook_links_org ON plugin_lastlook_links FOR ALL
  USING (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1')
  WITH CHECK (org_id = current_setting('app.org_id', true) OR current_setting('app.marketplace_worker', true) = '1');

DO $$
BEGIN
  IF EXISTS (
    SELECT 1 FROM information_schema.columns
    WHERE table_schema = current_schema() AND table_name = 'orgs' AND column_name = 'auto_catch_count'
  ) THEN
    ALTER TABLE orgs RENAME COLUMN auto_catch_count TO auto_lastlook_count;
  END IF;
END $$;

DELETE FROM org_plugin_subscriptions a
  USING org_plugin_subscriptions b
  WHERE a.plugin_id = 'catch' AND b.plugin_id = 'lastlook' AND a.org_id = b.org_id;
UPDATE org_plugin_subscriptions SET plugin_id = 'lastlook' WHERE plugin_id = 'catch';

DELETE FROM plugin_share_links a
  USING plugin_share_links b
  WHERE a.plugin_id = 'catch' AND b.plugin_id = 'lastlook'
    AND (a.share_id = b.share_id OR (a.org_id = b.org_id AND a.session_id = b.session_id));
UPDATE plugin_share_links SET plugin_id = 'lastlook' WHERE plugin_id = 'catch';

DELETE FROM plugin_group_settings a
  USING plugin_group_settings b
  WHERE a.plugin_id = 'catch' AND b.plugin_id = 'lastlook'
    AND a.org_id = b.org_id AND a.scope_kind = b.scope_kind AND a.scope_id = b.scope_id;
UPDATE plugin_group_settings SET plugin_id = 'lastlook' WHERE plugin_id = 'catch';

UPDATE plugin_comments SET plugin_id = 'lastlook' WHERE plugin_id = 'catch';

DELETE FROM plugin_task_states a
  USING plugin_task_states b
  WHERE a.plugin_id = 'catch' AND b.plugin_id = 'lastlook'
    AND a.org_id = b.org_id AND a.target_id = b.target_id AND a.task_id = b.task_id;
UPDATE plugin_task_states SET plugin_id = 'lastlook' WHERE plugin_id = 'catch';

DELETE FROM plugin_media_annotations a
  USING plugin_media_annotations b
  WHERE a.plugin_id = 'catch' AND b.plugin_id = 'lastlook'
    AND a.org_id = b.org_id AND a.target_id = b.target_id AND a.media_key = b.media_key;
UPDATE plugin_media_annotations SET plugin_id = 'lastlook' WHERE plugin_id = 'catch';

ALTER TABLE relay_badges ALTER COLUMN kind SET DEFAULT 'lastlook';
UPDATE relay_badges SET kind = 'lastlook' WHERE kind = 'catch';

UPDATE memory_chunks
SET source_kind = 'lastlook',
    step_href = replace(step_href, '/app/marketplace/catch/', '/app/marketplace/lastlook/')
WHERE source_kind = 'catch';
`

var v62Tables = []string{"plugin_lastlook_documents", "plugin_lastlook_links"}

// postgresV63 adds per-user host/harness tracking, daemon heartbeat tracking,
// and the remote CLI session launch queue under forced row-level security.
const postgresV63 = `
CREATE TABLE IF NOT EXISTS user_host_harnesses (
  org_id TEXT NOT NULL,
  owner_email TEXT NOT NULL,
  host_key TEXT NOT NULL,
  hostname TEXT NOT NULL,
  harness TEXT NOT NULL,
  run_count INTEGER NOT NULL DEFAULT 1,
  first_seen_at TEXT NOT NULL DEFAULT '',
  last_seen_at TEXT NOT NULL DEFAULT '',
  last_seen_unix BIGINT NOT NULL DEFAULT 0,
  last_workspace TEXT NOT NULL DEFAULT '',
  last_model TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (org_id, owner_email, host_key, harness)
);
CREATE INDEX IF NOT EXISTS user_host_harnesses_owner ON user_host_harnesses (org_id, owner_email, last_seen_unix DESC);
ALTER TABLE user_host_harnesses ENABLE ROW LEVEL SECURITY;
ALTER TABLE user_host_harnesses FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS user_host_harnesses_org ON user_host_harnesses;
CREATE POLICY user_host_harnesses_org ON user_host_harnesses FOR ALL
  USING (org_id = current_setting('app.org_id', true))
  WITH CHECK (org_id = current_setting('app.org_id', true));
DROP POLICY IF EXISTS admin_all ON user_host_harnesses;
CREATE POLICY admin_all ON user_host_harnesses FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');

CREATE TABLE IF NOT EXISTS user_host_daemons (
  org_id TEXT NOT NULL,
  owner_email TEXT NOT NULL,
  host_key TEXT NOT NULL,
  hostname TEXT NOT NULL,
  cli_version TEXT NOT NULL DEFAULT '',
  last_seen_at TEXT NOT NULL DEFAULT '',
  last_seen_unix BIGINT NOT NULL DEFAULT 0,
  PRIMARY KEY (org_id, owner_email, host_key)
);
ALTER TABLE user_host_daemons ENABLE ROW LEVEL SECURITY;
ALTER TABLE user_host_daemons FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS user_host_daemons_org ON user_host_daemons;
CREATE POLICY user_host_daemons_org ON user_host_daemons FOR ALL
  USING (org_id = current_setting('app.org_id', true))
  WITH CHECK (org_id = current_setting('app.org_id', true));
DROP POLICY IF EXISTS admin_all ON user_host_daemons;
CREATE POLICY admin_all ON user_host_daemons FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');

CREATE TABLE IF NOT EXISTS session_launch_requests (
  id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
  owner_email TEXT NOT NULL,
  host_key TEXT NOT NULL,
  hostname TEXT NOT NULL,
  harness TEXT NOT NULL,
  workspace TEXT NOT NULL DEFAULT '',
  model TEXT NOT NULL DEFAULT '',
  permission_mode TEXT NOT NULL DEFAULT 'default',
  prompt TEXT NOT NULL,
  effective_prompt TEXT NOT NULL,
  mode TEXT NOT NULL,
  mode_reason TEXT NOT NULL DEFAULT '',
  resume_session_id TEXT NOT NULL DEFAULT '',
  resume_conversation_id TEXT NOT NULL DEFAULT '',
  context_items_json TEXT NOT NULL DEFAULT '[]',
  command_preview TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT 'pending',
  pid INTEGER NOT NULL DEFAULT 0,
  log_path TEXT NOT NULL DEFAULT '',
  output_tail TEXT NOT NULL DEFAULT '',
  error TEXT NOT NULL DEFAULT '',
  claimed_by_host TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  created_unix BIGINT NOT NULL DEFAULT 0,
  claimed_at TEXT NOT NULL DEFAULT '',
  started_at TEXT NOT NULL DEFAULT '',
  finished_at TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL,
  updated_unix BIGINT NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS session_launch_requests_claim ON session_launch_requests (org_id, owner_email, host_key, status, created_unix ASC);
CREATE INDEX IF NOT EXISTS session_launch_requests_owner ON session_launch_requests (org_id, owner_email, created_unix DESC);
ALTER TABLE session_launch_requests ENABLE ROW LEVEL SECURITY;
ALTER TABLE session_launch_requests FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS session_launch_requests_org ON session_launch_requests;
CREATE POLICY session_launch_requests_org ON session_launch_requests FOR ALL
  USING (org_id = current_setting('app.org_id', true))
  WITH CHECK (org_id = current_setting('app.org_id', true));
DROP POLICY IF EXISTS admin_all ON session_launch_requests;
CREATE POLICY admin_all ON session_launch_requests FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');
`

var v63Tables = []string{"user_host_harnesses", "user_host_daemons", "session_launch_requests"}

// postgresV64 adds org-level remote session launch disablement (orgs.launches_disabled)
// and per-machine daemon identity binding for session launch jobs.
const postgresV64 = `
ALTER TABLE orgs ADD COLUMN IF NOT EXISTS launches_disabled INTEGER NOT NULL DEFAULT 0;
ALTER TABLE user_host_daemons ADD COLUMN IF NOT EXISTS machine_id TEXT NOT NULL DEFAULT '';
ALTER TABLE session_launch_requests ADD COLUMN IF NOT EXISTS target_machine_id TEXT NOT NULL DEFAULT '';
ALTER TABLE session_launch_requests ADD COLUMN IF NOT EXISTS claimed_by_machine_id TEXT NOT NULL DEFAULT '';
`

// postgresV65 adds Watchtower org security policy configs, modular network proxy
// config files, passive MCP/tool/skill inventory, inline ASK/DENY alerts, rule
// votes (downvotes on ASK, upvotes on DENY), and security_gate trace_events update RLS.
const postgresV65 = `
CREATE TABLE IF NOT EXISTS watchtower_org_configs (
  org_id TEXT PRIMARY KEY,
  policy_preset TEXT NOT NULL DEFAULT 'off',
  policy_yaml TEXT NOT NULL DEFAULT '',
  policy_updated_at TEXT NOT NULL DEFAULT '',
  policy_updated_by TEXT NOT NULL DEFAULT '',
  network_preset TEXT NOT NULL DEFAULT 'off',
  version BIGINT NOT NULL DEFAULT 1,
  updated_at TEXT NOT NULL DEFAULT '',
  updated_unix BIGINT NOT NULL DEFAULT 0
);
ALTER TABLE watchtower_org_configs ENABLE ROW LEVEL SECURITY;
ALTER TABLE watchtower_org_configs FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS watchtower_org_configs_org ON watchtower_org_configs;
CREATE POLICY watchtower_org_configs_org ON watchtower_org_configs FOR ALL
  USING (org_id = current_setting('app.org_id', true))
  WITH CHECK (org_id = current_setting('app.org_id', true));
DROP POLICY IF EXISTS admin_all ON watchtower_org_configs;
CREATE POLICY admin_all ON watchtower_org_configs FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');

CREATE TABLE IF NOT EXISTS watchtower_network_files (
  org_id TEXT NOT NULL,
  name TEXT NOT NULL,
  kind TEXT NOT NULL DEFAULT 'domains',
  content TEXT NOT NULL DEFAULT '',
  version BIGINT NOT NULL DEFAULT 1,
  updated_at TEXT NOT NULL DEFAULT '',
  updated_by TEXT NOT NULL DEFAULT '',
  updated_unix BIGINT NOT NULL DEFAULT 0,
  PRIMARY KEY (org_id, name)
);
CREATE INDEX IF NOT EXISTS watchtower_network_files_org ON watchtower_network_files (org_id, name);
ALTER TABLE watchtower_network_files ENABLE ROW LEVEL SECURITY;
ALTER TABLE watchtower_network_files FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS watchtower_network_files_org ON watchtower_network_files;
CREATE POLICY watchtower_network_files_org ON watchtower_network_files FOR ALL
  USING (org_id = current_setting('app.org_id', true))
  WITH CHECK (org_id = current_setting('app.org_id', true));
DROP POLICY IF EXISTS admin_all ON watchtower_network_files;
CREATE POLICY admin_all ON watchtower_network_files FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');

CREATE TABLE IF NOT EXISTS watchtower_inventory (
  id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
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
  call_count BIGINT NOT NULL DEFAULT 0,
  first_seen_at TEXT NOT NULL,
  first_seen_unix BIGINT NOT NULL DEFAULT 0,
  last_seen_at TEXT NOT NULL,
  last_seen_unix BIGINT NOT NULL DEFAULT 0,
  last_run_id TEXT NOT NULL DEFAULT '',
  last_share_id TEXT NOT NULL DEFAULT '',
  last_user_email TEXT NOT NULL DEFAULT '',
  metadata_json TEXT NOT NULL DEFAULT '{}',
  UNIQUE (org_id, kind, server_name, name)
);
CREATE INDEX IF NOT EXISTS watchtower_inventory_org_kind ON watchtower_inventory (org_id, kind, last_seen_unix DESC);
ALTER TABLE watchtower_inventory ENABLE ROW LEVEL SECURITY;
ALTER TABLE watchtower_inventory FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS watchtower_inventory_org ON watchtower_inventory;
CREATE POLICY watchtower_inventory_org ON watchtower_inventory FOR ALL
  USING (org_id = current_setting('app.org_id', true))
  WITH CHECK (org_id = current_setting('app.org_id', true));
DROP POLICY IF EXISTS admin_all ON watchtower_inventory;
CREATE POLICY admin_all ON watchtower_inventory FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');

CREATE TABLE IF NOT EXISTS watchtower_alerts (
  id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
  run_id TEXT NOT NULL DEFAULT '',
  share_id TEXT NOT NULL DEFAULT '',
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
  user_email TEXT NOT NULL DEFAULT '',
  resolved_by TEXT NOT NULL DEFAULT '',
  resolved_at TEXT NOT NULL DEFAULT '',
  acknowledged INTEGER NOT NULL DEFAULT 0,
  taint_tags_json TEXT NOT NULL DEFAULT '[]',
  schema_hash TEXT NOT NULL DEFAULT '',
  prev_schema_hash TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  created_unix BIGINT NOT NULL DEFAULT 0,
  expires_at TEXT NOT NULL DEFAULT '',
  expires_unix BIGINT NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS watchtower_alerts_org_created ON watchtower_alerts (org_id, created_unix DESC);
CREATE INDEX IF NOT EXISTS watchtower_alerts_org_live ON watchtower_alerts (org_id, status, acknowledged, created_unix DESC);
CREATE INDEX IF NOT EXISTS watchtower_alerts_org_rule ON watchtower_alerts (org_id, source, config_file, rule_id, created_unix DESC);
ALTER TABLE watchtower_alerts ENABLE ROW LEVEL SECURITY;
ALTER TABLE watchtower_alerts FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS watchtower_alerts_org ON watchtower_alerts;
CREATE POLICY watchtower_alerts_org ON watchtower_alerts FOR ALL
  USING (org_id = current_setting('app.org_id', true))
  WITH CHECK (org_id = current_setting('app.org_id', true));
DROP POLICY IF EXISTS admin_all ON watchtower_alerts;
CREATE POLICY admin_all ON watchtower_alerts FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');

CREATE TABLE IF NOT EXISTS watchtower_rule_votes (
  id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
  alert_id TEXT NOT NULL,
  source TEXT NOT NULL DEFAULT 'policy',
  config_file TEXT NOT NULL DEFAULT 'policy.yaml',
  rule_id TEXT NOT NULL,
  rule_name TEXT NOT NULL DEFAULT '',
  vote TEXT NOT NULL,
  user_email TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  created_unix BIGINT NOT NULL DEFAULT 0,
  UNIQUE (org_id, alert_id, user_email, vote)
);
CREATE INDEX IF NOT EXISTS watchtower_rule_votes_org_rule ON watchtower_rule_votes (org_id, source, config_file, rule_id, vote);
ALTER TABLE watchtower_rule_votes ENABLE ROW LEVEL SECURITY;
ALTER TABLE watchtower_rule_votes FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS watchtower_rule_votes_org ON watchtower_rule_votes;
CREATE POLICY watchtower_rule_votes_org ON watchtower_rule_votes FOR ALL
  USING (org_id = current_setting('app.org_id', true))
  WITH CHECK (org_id = current_setting('app.org_id', true));
DROP POLICY IF EXISTS admin_all ON watchtower_rule_votes;
CREATE POLICY admin_all ON watchtower_rule_votes FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');

DROP POLICY IF EXISTS trace_events_update_security_gate ON trace_events;
CREATE POLICY trace_events_update_security_gate ON trace_events FOR UPDATE
  USING (org_id = current_setting('app.org_id', true) AND kind = 'security_gate')
  WITH CHECK (org_id = current_setting('app.org_id', true) AND kind = 'security_gate');
`

var v65Tables = []string{
	"watchtower_org_configs",
	"watchtower_network_files",
	"watchtower_inventory",
	"watchtower_alerts",
	"watchtower_rule_votes",
}

// postgresV66 adds watchtower_step_flags under forced Row-Level Security so org
// members can flag replay steps with full prompt, step payload, and surrounding
// step context for Watchtower admin triage and one-click rule creation.
const postgresV66 = `
CREATE TABLE IF NOT EXISTS watchtower_step_flags (
  id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'open',
  severity TEXT NOT NULL DEFAULT 'medium',
  suggested_action TEXT NOT NULL DEFAULT 'deny',
  reason TEXT NOT NULL DEFAULT '',
  flagged_by TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  created_unix BIGINT NOT NULL DEFAULT 0,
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
  duration_ms BIGINT NOT NULL DEFAULT 0,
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
CREATE INDEX IF NOT EXISTS watchtower_step_flags_org_status ON watchtower_step_flags (org_id, status, created_unix DESC);
CREATE INDEX IF NOT EXISTS watchtower_step_flags_org_run ON watchtower_step_flags (org_id, run_id, created_unix DESC);
ALTER TABLE watchtower_step_flags ENABLE ROW LEVEL SECURITY;
ALTER TABLE watchtower_step_flags FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS watchtower_step_flags_org ON watchtower_step_flags;
CREATE POLICY watchtower_step_flags_org ON watchtower_step_flags FOR ALL
  USING (org_id = current_setting('app.org_id', true))
  WITH CHECK (org_id = current_setting('app.org_id', true));
DROP POLICY IF EXISTS admin_all ON watchtower_step_flags;
CREATE POLICY admin_all ON watchtower_step_flags FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');
`

var v66Tables = []string{
	"watchtower_step_flags",
}

// postgresV67 adds user_questions under forced Row-Level Security for the opt-in
// ask_user_in_23step MCP tool so coding agents can present interactive questions
// in the 23step Web UI, Step Viewer, and Desktop Overlay and await human answers.
const postgresV67 = `
CREATE TABLE IF NOT EXISTS user_questions (
  id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
  run_id TEXT NOT NULL DEFAULT '',
  share_id TEXT NOT NULL DEFAULT '',
  session_id TEXT NOT NULL DEFAULT '',
  session_title TEXT NOT NULL DEFAULT '',
  harness TEXT NOT NULL DEFAULT '',
  repo TEXT NOT NULL DEFAULT '',
  hostname TEXT NOT NULL DEFAULT '',
  user_email TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT 'pending',
  title TEXT NOT NULL DEFAULT '',
  questions_json TEXT NOT NULL DEFAULT '[]',
  answers_json TEXT NOT NULL DEFAULT '[]',
  answered_by TEXT NOT NULL DEFAULT '',
  answered_at TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  created_unix BIGINT NOT NULL DEFAULT 0,
  expires_at TEXT NOT NULL DEFAULT '',
  expires_unix BIGINT NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS user_questions_org_live ON user_questions (org_id, status, created_unix DESC);
CREATE INDEX IF NOT EXISTS user_questions_org_run ON user_questions (org_id, run_id, created_unix DESC);
ALTER TABLE user_questions ENABLE ROW LEVEL SECURITY;
ALTER TABLE user_questions FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS user_questions_org ON user_questions;
CREATE POLICY user_questions_org ON user_questions FOR ALL
  USING (org_id = current_setting('app.org_id', true))
  WITH CHECK (org_id = current_setting('app.org_id', true));
DROP POLICY IF EXISTS admin_all ON user_questions;
CREATE POLICY admin_all ON user_questions FOR ALL
  USING (current_setting('app.admin_access', true) = '1')
  WITH CHECK (current_setting('app.admin_access', true) = '1');
`

var v67Tables = []string{
	"user_questions",
}

// postgresV68 adds linked session_id and run_id columns to session_launch_requests
// so Launch rows link directly to the recorded session and run.
const postgresV68 = `
ALTER TABLE session_launch_requests ADD COLUMN IF NOT EXISTS session_id TEXT NOT NULL DEFAULT '';
ALTER TABLE session_launch_requests ADD COLUMN IF NOT EXISTS run_id TEXT NOT NULL DEFAULT '';
`

// postgresV69 adds separate Antigravity App sidecar heartbeat columns to
// user_host_daemons so sidecar availability is tracked independently from the
// regular CLI launch daemon.
const postgresV69 = `
ALTER TABLE user_host_daemons ADD COLUMN IF NOT EXISTS sidecar_last_seen_at TEXT NOT NULL DEFAULT '';
ALTER TABLE user_host_daemons ADD COLUMN IF NOT EXISTS sidecar_last_seen_unix BIGINT NOT NULL DEFAULT 0;
`

