package viewer

// WatchtowerBodyHTML is the shared open-source Watchtower security tab body
// rendered by both the Go server (Cloud / Self-Hosted) and `23step serve --open`.
// All dynamic values are rendered safely via watchtower.js using textContent.
const WatchtowerBodyHTML = `<main class="wrap stack wt-page" data-wt-root>
  <section class="card wt-hero">
    <div class="wt-hero-head">
      <div>
        <span class="kicker">Open-source agentic security</span>
        <h1 class="wt-title">Watchtower</h1>
        <p class="muted wt-subtitle">Passive MCP, tool &amp; skill inventory, org-level <code>ASK</code> / <code>DENY</code> policy files, and modular daemon network proxy configs.</p>
      </div>
      <div class="wt-hero-meta">
        <span class="wt-badge" data-wt-policy-badge>Policy: off</span>
        <span class="wt-badge" data-wt-network-badge>Network proxy: off</span>
        <span class="wt-badge wt-badge-role" data-wt-role-badge>Loading…</span>
      </div>
    </div>
    <div class="wt-banner wt-banner-info" data-wt-readonly-banner hidden>
      <strong>Read-only view:</strong> All organization members can inspect Watchtower inventory, policy files, network proxy configs, rule votes, and flag steps for review. Only an <strong>org admin</strong> can modify policies, configs, or block/dismiss flagged steps.
    </div>
    <div class="wt-banner" data-wt-toast hidden role="status"></div>
    <div class="wt-kpis" data-wt-kpis>
      <div class="wt-kpi"><span class="wt-kpi-label">MCP servers</span><strong data-kpi="mcp_server">0</strong></div>
      <div class="wt-kpi"><span class="wt-kpi-label">MCP tools</span><strong data-kpi="mcp_tool">0</strong></div>
      <div class="wt-kpi"><span class="wt-kpi-label">Built-in tools</span><strong data-kpi="tool">0</strong></div>
      <div class="wt-kpi"><span class="wt-kpi-label">Skills &amp; rules</span><strong data-kpi="skills_rules">0</strong></div>
      <button type="button" class="wt-kpi wt-kpi-btn" data-wt-kpi-filter="drifted"><span class="wt-kpi-label">Schema drifts</span><strong data-kpi="drifted">0</strong></button>
      <button type="button" class="wt-kpi wt-kpi-btn" data-wt-kpi-filter="risk"><span class="wt-kpi-label">Risk flags</span><strong data-kpi="risk">0</strong></button>
      <button type="button" class="wt-kpi wt-kpi-btn" data-wt-kpi-tab="alerts"><span class="wt-kpi-label">Pending ASK</span><strong data-kpi="pending_ask">0</strong></button>
      <button type="button" class="wt-kpi wt-kpi-btn" data-wt-kpi-tab="flagged"><span class="wt-kpi-label">Flagged steps</span><strong data-kpi="open_flags">0</strong></button>
    </div>
    <div class="wt-tabs" role="tablist" aria-label="Watchtower sections">
      <button type="button" class="wt-tab is-active" role="tab" aria-selected="true" data-wt-tab="inventory">Inventory</button>
      <button type="button" class="wt-tab" role="tab" aria-selected="false" data-wt-tab="policy">Policy File <span class="wt-tab-pill" data-wt-tab-policy-count>0</span></button>
      <button type="button" class="wt-tab" role="tab" aria-selected="false" data-wt-tab="network">Network Proxy Configs <span class="wt-tab-pill" data-wt-tab-network-count>4</span></button>
      <button type="button" class="wt-tab" role="tab" aria-selected="false" data-wt-tab="alerts">Alerts &amp; Decisions <span class="wt-tab-pill wt-tab-pill-alert" data-wt-tab-alert-count hidden>0</span></button>
      <button type="button" class="wt-tab" role="tab" aria-selected="false" data-wt-tab="flagged">Flagged Steps <span class="wt-tab-pill wt-tab-pill-flag" data-wt-tab-flag-count hidden>0</span></button>
    </div>
  </section>

  <!-- TAB 1: PASSIVE INVENTORY -->
  <section class="stack" data-wt-panel="inventory">
    <div class="card stack">
      <div class="wt-section-head">
        <div>
          <h2>Passive MCP, Tool &amp; Skill Inventory</h2>
          <p class="muted">Populated passively from trace ingestion, local hook discovery, and Watchtower MCP proxy <code>tools/list</code> schema hashing—with live policy posture and 1-click governance.</p>
        </div>
        <div class="wt-actions">
          <button type="button" class="btn ghost" data-wt-refresh-inv>Refresh</button>
          <button type="button" class="btn ghost" data-wt-export-json>Export JSON</button>
          <button type="button" class="btn ghost" data-wt-export-csv>Export CSV</button>
          <a class="btn ghost" href="https://github.com/23Step/23step-scanner" target="_blank" rel="noopener noreferrer">23step-scanner skill ↗</a>
        </div>
      </div>
      <div class="wt-filters">
        <select data-wt-inv-kind aria-label="Filter by kind">
          <option value="all">All kinds</option>
          <option value="mcp_server">MCP servers</option>
          <option value="mcp_tool">MCP tools</option>
          <option value="tool">Built-in tools</option>
          <option value="skill">Skills (SKILL.md)</option>
          <option value="rule_file">Rule files (AGENTS.md / CLAUDE.md)</option>
          <option value="hook">Hooks</option>
        </select>
        <input type="search" placeholder="Search name, MCP server, path, repo, endpoint…" data-wt-inv-search />
      </div>
      <div class="wt-chip-bar" role="group" aria-label="Quick inventory filters">
        <button type="button" class="wt-chip is-active" data-wt-inv-chip="all">All</button>
        <button type="button" class="wt-chip" data-wt-inv-chip="drifted">Drifted <span class="wt-chip-count" data-wt-chip-count="drifted" hidden>0</span></button>
        <button type="button" class="wt-chip" data-wt-inv-chip="risk">Risk flags <span class="wt-chip-count" data-wt-chip-count="risk" hidden>0</span></button>
        <button type="button" class="wt-chip" data-wt-inv-chip="unlisted">Unlisted <span class="wt-chip-count" data-wt-chip-count="unlisted" hidden>0</span></button>
        <button type="button" class="wt-chip" data-wt-inv-chip="shadow">Shadow</button>
        <button type="button" class="wt-chip" data-wt-inv-chip="unused">Unused</button>
        <button type="button" class="wt-chip" data-wt-inv-chip="unwrapped">Unwrapped</button>
      </div>
      <div class="wt-table-wrap">
        <table class="wt-table">
          <thead>
            <tr>
              <th>Kind</th>
              <th>Name &amp; Details</th>
              <th>Scope / Path</th>
              <th>Posture &amp; Hash</th>
              <th>Reach</th>
              <th>Activity</th>
              <th>Actions</th>
            </tr>
          </thead>
          <tbody data-wt-inv-tbody>
            <tr><td colspan="7" class="muted">Loading inventory…</td></tr>
          </tbody>
        </table>
      </div>
    </div>
  </section>

  <!-- TAB 2: ORG POLICY FILE (policy.yaml) -->
  <section class="stack" data-wt-panel="policy" hidden>
    <div class="card stack">
      <div class="wt-section-head">
        <div>
          <h2>Policy Safety Preset (<code>policy.yaml</code>)</h2>
          <p class="muted">Synced automatically into the local <code>23step</code> daemon. Select a built-in open-source safety level or turn enforcement <strong>Off</strong>.</p>
        </div>
        <div class="wt-meta-right">
          <span class="muted" data-wt-policy-meta></span>
        </div>
      </div>
      <div class="wt-preset-grid" data-wt-policy-presets></div>
    </div>

    <div class="card stack">
      <div class="wt-section-head">
        <div>
          <h2>Configured Rules &amp; Developer Votes</h2>
          <p class="muted"><strong>Downvotes</strong> on <code>ASK</code> rules indicate developers want the rule removed. <strong>Upvotes</strong> on <code>DENY</code> rules indicate developers want it relaxed to <code>ASK</code>.</p>
        </div>
        <button type="button" class="btn ghost" data-wt-toggle-add-rule data-wt-admin-only>+ Add rule</button>
      </div>

      <form class="wt-rule-form" data-wt-add-rule-form hidden>
        <div class="wt-form-grid">
          <label>Rule ID<input name="id" required placeholder="wt-custom-rule" pattern="^[a-zA-Z0-9][a-zA-Z0-9._:-]{0,95}$" /></label>
          <label>Name<input name="name" required placeholder="Block prod deploy flag" /></label>
          <label>Action
            <select name="action">
              <option value="ask">ASK (prompt via live widget)</option>
              <option value="deny">DENY (block immediately)</option>
            </select>
          </label>
          <label>Severity
            <select name="severity">
              <option value="low">low</option>
              <option value="medium" selected>medium</option>
              <option value="high">high</option>
              <option value="critical">critical</option>
            </select>
          </label>
        </div>
        <div class="wt-type-checks" data-wt-type-checks></div>
        <div class="wt-form-grid">
          <label>Regex Pattern (RE2)<input name="pattern" required placeholder="\bprod-secret\b" class="wt-mono" /></label>
          <label>Tool Name Pattern (optional)<input name="tool_pattern" placeholder="^(?:Bash|run_command)$" class="wt-mono" /></label>
        </div>
        <label>Message shown on match<input name="message" placeholder="Explain why this action requires review or is blocked." /></label>
        <div class="wt-actions">
          <button type="submit" class="btn">Append &amp; save rule</button>
          <button type="button" class="btn ghost" data-wt-cancel-add-rule>Cancel</button>
        </div>
      </form>

      <div class="wt-table-wrap">
        <table class="wt-table">
          <thead>
            <tr>
              <th>Action</th>
              <th>Rule</th>
              <th>Types</th>
              <th>Regex Pattern</th>
              <th>Severity</th>
              <th>Hits &amp; Votes</th>
              <th>Latest Step</th>
              <th data-wt-admin-only>Admin</th>
            </tr>
          </thead>
          <tbody data-wt-policy-rules-tbody>
            <tr><td colspan="8" class="muted">No rules configured (mode: off).</td></tr>
          </tbody>
        </table>
      </div>
    </div>

    <div class="card stack">
      <div class="wt-section-head">
        <div>
          <h2>Raw <code>policy.yaml</code></h2>
          <p class="muted">Supports YAML or JSON. All regexes are validated with Go RE2 (ReDoS-safe) before saving. Open-source presets live in <code>security/policies/presets/</code>.</p>
        </div>
        <div class="wt-actions">
          <button type="button" class="btn" data-wt-save-policy data-wt-admin-only>Save policy.yaml</button>
        </div>
      </div>
      <textarea class="wt-editor wt-mono" rows="18" spellcheck="false" data-wt-policy-editor aria-label="policy.yaml editor"></textarea>
    </div>

    <div class="card stack">
      <h2>Dry-Run Policy Tester</h2>
      <div class="wt-form-grid">
        <label>Event type
          <select data-wt-test-type>
            <option value="shell_commands">shell_commands</option>
            <option value="prompts">prompts</option>
            <option value="thoughts">thoughts</option>
            <option value="tool_calls">tool_calls</option>
            <option value="tool_results">tool_results</option>
            <option value="file_reads">file_reads</option>
            <option value="file_edits">file_edits</option>
            <option value="mcp_calls">mcp_calls</option>
            <option value="mcp_results">mcp_results</option>
          </select>
        </label>
        <label>Tool name (optional)<input type="text" data-wt-test-tool placeholder="Bash" /></label>
      </div>
      <label>Sample input<textarea rows="3" class="wt-mono" data-wt-test-input placeholder="git push --force origin main"></textarea></label>
      <div class="wt-actions">
        <button type="button" class="btn ghost" data-wt-run-test>Test against draft policy</button>
        <span class="wt-test-result" data-wt-test-result></span>
      </div>
    </div>
  </section>

  <!-- TAB 3: SEPARATE MODULAR NETWORK PROXY CONFIG FILES -->
  <section class="stack" data-wt-panel="network" hidden>
    <div class="card stack">
      <div class="wt-section-head">
        <div>
          <h2>Network Proxy Safety Preset</h2>
          <p class="muted">Managed separately from <code>policy.yaml</code>. Controls the daemon's local explicit HTTP/HTTPS <code>CONNECT</code> forward proxy, MCP <code>stdio</code>/HTTP proxy, DLP/entropy scanner, and stateful lethal-trifecta taint tracker. Uses the same live widget approval alerts.</p>
        </div>
      </div>
      <div class="wt-preset-grid" data-wt-network-presets></div>
      <div class="wt-cli-hint">
        <code>23step watchtower proxy --listen 127.0.0.1:18787</code>
        <span class="muted">· Wrap local stdio MCP:</span>
        <code>23step watchtower mcp-wrap --server github -- npx -y @modelcontextprotocol/server-github@0.6.2</code>
      </div>
    </div>

    <div class="wt-net-layout">
      <aside class="card stack wt-net-sidebar">
        <div class="wt-section-head">
          <h3>Config Files</h3>
          <button type="button" class="btn ghost wt-btn-sm" data-wt-new-net-file data-wt-admin-only>+ New</button>
        </div>
        <ul class="wt-file-list" data-wt-net-file-list></ul>
        <form class="stack wt-new-file-form" data-wt-new-net-form hidden>
          <input name="name" placeholder="domains-team.yaml" required class="wt-mono" />
          <select name="kind">
            <option value="domains">domains</option>
            <option value="mcp">mcp</option>
            <option value="dlp">dlp</option>
            <option value="taint">taint</option>
          </select>
          <div class="wt-actions">
            <button type="submit" class="btn wt-btn-sm">Create</button>
            <button type="button" class="btn ghost wt-btn-sm" data-wt-cancel-net-file>Cancel</button>
          </div>
        </form>
      </aside>

      <div class="card stack wt-net-main">
        <div class="wt-section-head">
          <div>
            <h2 class="wt-mono" data-wt-net-active-name>domains.yaml</h2>
            <p class="muted" data-wt-net-active-meta></p>
          </div>
          <div class="wt-actions">
            <button type="button" class="btn ghost wt-btn-danger" data-wt-delete-net-file data-wt-admin-only hidden>Delete</button>
            <button type="button" class="btn" data-wt-save-net-file data-wt-admin-only>Save file</button>
          </div>
        </div>
        <textarea class="wt-editor wt-mono" rows="20" spellcheck="false" data-wt-net-editor aria-label="Network config YAML editor"></textarea>
        <div class="stack" data-wt-net-votes-wrap hidden>
          <h3>Rule Hits &amp; Votes in <span class="wt-mono" data-wt-net-votes-file></span></h3>
          <div class="wt-table-wrap">
            <table class="wt-table">
              <thead>
                <tr>
                  <th>Rule</th>
                  <th>Hits</th>
                  <th>Downvotes (ASK)</th>
                  <th>Upvotes (DENY → ASK)</th>
                  <th>Latest Step</th>
                  <th data-wt-admin-only>Admin</th>
                </tr>
              </thead>
              <tbody data-wt-net-votes-tbody></tbody>
            </table>
          </div>
        </div>
      </div>
    </div>
  </section>

  <!-- TAB 4: LIVE ALERTS & DECISIONS -->
  <section class="stack" data-wt-panel="alerts" hidden>
    <div class="card stack">
      <div class="wt-section-head">
        <div>
          <h2>Security Gate Alerts &amp; Decisions</h2>
          <p class="muted">Every <code>ASK</code> and <code>DENY</code> trigger records a <code>security_gate</code> step linked below for full run context.</p>
        </div>
        <div class="wt-actions">
          <select data-wt-alert-source aria-label="Filter by source">
            <option value="all">All sources</option>
            <option value="policy">Policy (policy.yaml)</option>
            <option value="network">Network proxy configs</option>
          </select>
          <select data-wt-alert-status aria-label="Filter by status">
            <option value="all">All statuses</option>
            <option value="pending">Pending ASK</option>
            <option value="approved">Approved</option>
            <option value="approved_downvoted">Approved + Downvoted</option>
            <option value="denied">Denied</option>
            <option value="upvoted">Upvoted (DENY → ASK)</option>
            <option value="timed_out">Timed out</option>
          </select>
          <button type="button" class="btn ghost" data-wt-refresh-alerts>Refresh</button>
        </div>
      </div>
      <div class="wt-table-wrap">
        <table class="wt-table">
          <thead>
            <tr>
              <th>Time</th>
              <th>Source / File</th>
              <th>Action / Status</th>
              <th>Rule</th>
              <th>Type / Target</th>
              <th>Preview</th>
              <th>Votes</th>
              <th>Actions &amp; Step</th>
            </tr>
          </thead>
          <tbody data-wt-alerts-tbody>
            <tr><td colspan="8" class="muted">No Watchtower alerts recorded yet.</td></tr>
          </tbody>
        </table>
      </div>
    </div>
  </section>

  <!-- TAB 5: FLAGGED STEPS REVIEW QUEUE -->
  <section class="stack" data-wt-panel="flagged" hidden>
    <div class="card stack">
      <div class="wt-section-head">
        <div>
          <h2>Flagged Steps Review Queue</h2>
          <p class="muted">Steps flagged from replays include the full run prompt, exact tool/command payload, inline screenshot, surrounding timeline steps, and current policy coverage so admins can block or gate them without opening the replay.</p>
        </div>
        <div class="wt-actions">
          <button type="button" class="btn ghost" data-wt-toggle-add-flag>+ Flag step</button>
          <button type="button" class="btn ghost" data-wt-refresh-flags>Refresh</button>
        </div>
      </div>

      <form class="wt-rule-form" data-wt-add-flag-form hidden>
        <div class="wt-form-grid">
          <label>Step URL or Share ID
            <input name="step_url" required placeholder="/s/sh_abc123?step=5 or full replay URL" class="wt-mono" />
          </label>
          <label>Suggested Action
            <select name="suggested_action">
              <option value="deny" selected>DENY (Block in config)</option>
              <option value="ask">ASK (Prompt via live widget)</option>
            </select>
          </label>
          <label>Severity
            <select name="severity">
              <option value="low">low</option>
              <option value="medium">medium</option>
              <option value="high" selected>high</option>
              <option value="critical">critical</option>
            </select>
          </label>
        </div>
        <label>Reason / context for admin review
          <textarea name="reason" rows="2" placeholder="Explain what looks risky and why it should be blocked or gated in Watchtower config…"></textarea>
        </label>
        <div class="wt-actions">
          <button type="submit" class="btn">Flag step</button>
          <button type="button" class="btn ghost" data-wt-cancel-add-flag>Cancel</button>
        </div>
      </form>

      <div class="wt-filters">
        <select data-wt-flag-status aria-label="Filter flagged steps by status">
          <option value="open" selected>Open (needs review)</option>
          <option value="all">All statuses</option>
          <option value="blocked">Blocked in config</option>
          <option value="dismissed">Dismissed</option>
        </select>
        <select data-wt-flag-type aria-label="Filter flagged steps by event type">
          <option value="all">All step types</option>
          <option value="shell_commands">shell_commands</option>
          <option value="mcp_calls">mcp_calls</option>
          <option value="file_reads">file_reads</option>
          <option value="file_edits">file_edits</option>
          <option value="tool_calls">tool_calls</option>
          <option value="tool_results">tool_results</option>
          <option value="prompts">prompts</option>
          <option value="thoughts">thoughts</option>
          <option value="screenshot">screenshot</option>
        </select>
        <input type="search" placeholder="Search reason, tool, command, prompt, repo, reporter…" data-wt-flag-search />
      </div>

      <div class="wt-flag-list" data-wt-flags-list>
        <p class="muted">Loading flagged steps…</p>
      </div>
    </div>
  </section>
</main>`
