package localserver

import (
	"bytes"
	"html/template"
	"net/http"
	"strings"
)

type localPluginsPageData struct {
	Header  template.HTML
	BaseURL string
	Version string
}

var localPluginsPageTmpl = template.Must(template.New("local_plugins").Parse(
	strings.Replace(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>Plugins — 23step Local</title>
<link rel="icon" href="/favicon.ico">
__LOCAL_HEAD__
</head>
<body>
{{.Header}}
<main class="wrap stack" data-local-plugins-page="1">
  <section class="card local-plugins-hero">
    <span class="local-plugins-kicker">Local Mode · Plugins</span>
    <h1>Run AI review plugins on every session</h1>
    <p>You&rsquo;re running <strong>23step Open</strong> locally at <code>{{.BaseURL}}</code> &mdash; traces, screenshots, <strong>Watchtower</strong> security, and keyless MCP stay 100% on this machine. Connect <strong>23step Cloud</strong> for all 12 managed AI plugins, or <strong>Self-Host</strong> <code>23step</code> in Docker or Kubernetes for Watchtower org policies, BYOK LastLook reviews, and PR badges inside your own VPC.</p>
  </section>

  <section class="local-plugins-grid" aria-label="23step Cloud and Self-Host options">
    <article class="card local-plugins-tier is-cloud" data-plugins-tier="cloud">
      <div class="local-plugins-tier-body">
        <div class="local-plugins-tier-head">
          <h2>23step Cloud</h2>
          <span class="local-plugins-tag">Managed · Shared AI credits</span>
        </div>
        <p class="local-plugins-sub">Hosted multi-tenant workspaces at <code>app.23step.com</code> &mdash; zero infrastructure to manage.</p>
        <ul class="local-plugins-list">
          <li><strong>All 12 live 1st-party AI plugins</strong> &mdash; shared monthly AI credits (Free 20 &middot; Pro 150 &middot; Team 600 &middot; Enterprise unlimited) with zero per-plugin paywalls; first 5 pushed or PR sessions auto-run <strong>LastLook</strong> free.</li>
          <li><strong>CodeStamp PR badges (Pro, Team &amp; Enterprise) &amp; external audits</strong> &mdash; single live-updating SVG verdict badge across GitHub, GitLab, Bitbucket, Azure DevOps, Gerrit &amp; self-hosted Git (0 AI credits on paid Cloud plans; requires a 23step account to stamp and view replays), plus signed-in external reviewers can run their own plugin audits on shared links.</li>
          <li><strong>Org-synced Watchtower security (0 credits)</strong> &mdash; fleet-wide passive MCP/tool/skill inventory, read-for-all / admin-write YAML policies, separate modular network &amp; MCP proxy configs, and live Overlay approval/vote gates.</li>
          <li><strong>Shared Team Brain &amp; hosted MCP</strong> &mdash; hybrid semantic + keyword engineering RAG across teammates over hosted OAuth 2.1 MCP (<code>mcp.23step.com/mcp</code> &amp; <code>/mcp/plugins</code>) with org read audit logs.</li>
          <li><strong>Team workspaces, SSO &amp; FinOps</strong> &mdash; org/team/squad sharing, Google &amp; Microsoft Entra SSO, RBAC, encrypted media, AI spend &amp; prompt-cache analytics, and Enterprise <strong>Attest</strong> custody packages.</li>
        </ul>
        <div class="local-plugins-snippet">
          <div class="local-plugins-snippet-head">
            <span>Switch CLI &amp; Overlay to Cloud</span>
            <button type="button" class="btn ghost btn-xs" data-copy-snippet="cloud">Copy</button>
          </div>
          <pre id="snippet-cloud">23step login</pre>
        </div>
      </div>
      <div class="local-plugins-tier-foot">
        <div class="row">
          <a class="btn" data-plugins-cta="cloud" href="https://app.23step.com/auth/start" target="_blank" rel="noopener">Start free on 23step Cloud &rarr;</a>
          <a class="btn ghost" href="https://23step.com/pricing" target="_blank" rel="noopener">View Cloud plans &nearr;</a>
        </div>
        <p class="local-plugins-note">Free tier includes 20 shared AI credits/mo &mdash; upgrade to Pro, Team, or Enterprise to unlock CodeStamp PR cards and higher scale.</p>
      </div>
    </article>

    <article class="card local-plugins-tier is-selfhost" data-plugins-tier="selfhost">
      <div class="local-plugins-tier-body">
        <div class="local-plugins-tier-head">
          <h2>Self-Host 23step Server</h2>
          <span class="local-plugins-tag">AGPL-3.0 · Docker &amp; K8s</span>
        </div>
        <p class="local-plugins-sub">Deploy inside your own Docker host, Kubernetes cluster, VPN, or private VPC with zero vendor lock-in.</p>
        <ul class="local-plugins-list">
          <li><strong>1-container SQLite, Postgres 16 RLS, or Kubernetes</strong> &mdash; boots immediately with zero required env vars (<code>ghcr.io/23step/23step</code>), scales to Postgres 16 with forced Row-Level Security, and supports Kubernetes Kustomize deploys.</li>
          <li><strong>AGPL-3.0 Watchtower org console</strong> &mdash; read-for-all / admin-write org ASK/DENY policies, separate modular network &amp; MCP proxy configs (<code>domains</code>, <code>mcp</code>, <code>dlp</code>, <code>taint</code>), fleet MCP/skill inventory, and live Overlay approval/vote gates linked to <code>security_gate</code> steps.</li>
          <li><strong>In-process LastLook (BYOK) &amp; direct CodeStamp badges</strong> &mdash; run automated pre-merge reviews with your own Gemini, OpenAI, Anthropic, or local Ollama/vLLM key (no Temporal cluster or Cloud credit limits), plus direct SVG PR badges on every Git host (requires a self-hosted account to stamp and view replays).</li>
          <li><strong>Unlimited local users in OSS; Enterprise Edition (<code>server/ee/</code>)</strong> &mdash; local email/password auth (<code>/auth/local/setup</code>) and OAuth 2.1 MCP are free forever under AGPL-3.0; <code>ghcr.io/23step/23step-ee</code> (offline Ed25519 <code>STEP23_LICENSE_KEY</code>) unlocks OIDC, Microsoft Entra ID &amp; Trusted Auth Proxy SSO, zero-PII <strong>Cloud Badge Relay</strong> for firewalled VPCs, Shared Team Brain, Attest, and all commercial AI plugins.</li>
        </ul>
        <div class="local-plugins-snippet">
          <div class="local-plugins-snippet-head">
            <span>1-Container Docker Quickstart</span>
            <button type="button" class="btn ghost btn-xs" data-copy-snippet="selfhost">Copy</button>
          </div>
          <pre id="snippet-selfhost">docker run -d --name 23step -p 8080:8080 \
  -v step23_data:/data ghcr.io/23step/23step:latest
23step login --api http://localhost:8080</pre>
        </div>
      </div>
      <div class="local-plugins-tier-foot">
        <div class="row">
          <a class="btn local-btn-selfhost" data-plugins-cta="selfhost" href="https://open.23step.com/#self-host" target="_blank" rel="noopener">Self-Host Docker &amp; K8s Guide &rarr;</a>
          <a class="btn ghost" href="https://github.com/23Step/23step" target="_blank" rel="noopener">23step on GitHub &nearr;</a>
        </div>
        <p class="local-plugins-note">Exact same <code>23step</code> CLI, hooks, OTLP ingest, Watchtower presets, and Overlay app.</p>
      </div>
    </article>
  </section>

  <section class="card local-plugins-catalog" data-plugins-catalog="1" aria-label="1st-party plugin catalog">
    <div class="local-plugins-catalog-head">
      <div>
        <h2>1st-party plugin catalog</h2>
        <p class="local-plugins-sub">Free core tools cost 0 credits; AI plugins draw from your plan&rsquo;s shared monthly pool (1&ndash;2 cr standard, optional Deep mode 2&times;).</p>
      </div>
      <a class="btn ghost btn-xs" href="https://23step.com/marketplace" target="_blank" rel="noopener">Full Marketplace &nearr;</a>
    </div>
    <div class="local-plugins-suites">
      <div class="local-plugins-suite">
        <h3>Review &amp; Quality</h3>
        <ul class="local-plugins-items">
          <li><div><strong>LastLook</strong> <span class="local-plugins-pill is-oss">1 cr &middot; BYOK in OSS</span></div><p>0&ndash;100 Review Score, merge verdict, and must-read file diffs.</p></li>
          <li><div><strong>DebtRadar</strong> <span class="local-plugins-pill">1 cr</span></div><p>Catches silent workarounds, weakened tests, and shortcuts.</p></li>
          <li><div><strong>SchemaWatch</strong> <span class="local-plugins-pill">1 cr</span></div><p>Flags breaking HTTP routes, JSON wire diffs, and risky SQL migrations.</p></li>
          <li><div><strong>Stride</strong> <span class="local-plugins-pill">1 cr</span></div><p>Scores execution efficiency and drafts repo <code>AGENTS.md</code> rules.</p></li>
          <li><div><strong>TestForge</strong> <span class="local-plugins-pill">2 cr</span></div><p>Synthesizes Playwright, Cypress, and failure-grounded regression suites.</p></li>
        </ul>
      </div>
      <div class="local-plugins-suite">
        <h3>Security &amp; Governance</h3>
        <ul class="local-plugins-items">
          <li><div><strong>Watchtower</strong> <span class="local-plugins-pill is-free">Free &middot; Local, OSS &amp; Cloud</span></div><p>Passive MCP/skill inventory, RE2 YAML policies, local proxy &amp; live Overlay gates.</p></li>
          <li><div><strong>Aegis</strong> <span class="local-plugins-pill">2 cr</span></div><p>AppSec scan, credential guard &amp; OWASP / SOC 2 / GDPR / ISO 27001 matrix.</p></li>
          <li><div><strong>Polygraph</strong> <span class="local-plugins-pill">1 cr</span></div><p>Cross-model audit for say-vs-do contradictions and eval tampering.</p></li>
          <li><div><strong>Attest</strong> <span class="local-plugins-pill is-ee">Enterprise &middot; 2 cr</span></div><p>Auditor-ready custody packages with baked pixel PII masking &amp; SHA-256 digests.</p></li>
        </ul>
      </div>
      <div class="local-plugins-suite">
        <h3>Delivery, Docs &amp; Workflows</h3>
        <ul class="local-plugins-items">
          <li><div><strong>CodeStamp</strong> <span class="local-plugins-pill">Paid plans &middot; 0 cr</span></div><p>Single live-updating PR verdict SVG across every Git host; requires an account to stamp &amp; view (direct in AGPL-3.0 Self-Host; Relay on Enterprise).</p></li>
          <li><div><strong>ADR</strong> <span class="local-plugins-pill">1 cr &middot; On-demand</span></div><p>Concise Architecture Decision Records with SVG/Mermaid diagrams &amp; rejected options.</p></li>
          <li><div><strong>ShipLog</strong> <span class="local-plugins-pill">1 cr</span> &amp; <strong>GuideCraft</strong> <span class="local-plugins-pill">1 cr</span></div><p>Release changelogs and annotated click-by-click walkthrough guides.</p></li>
          <li><div><strong>TechRadar</strong> <span class="local-plugins-pill">1 cr</span></div><p>Live 5-ring technology sonar mapping stack adoption and migrations.</p></li>
          <li><div><strong>Skilled</strong> <span class="local-plugins-pill">2 cr &middot; On-demand</span></div><p>Distills one or multiple sessions into a reusable cross-harness <code>SKILL.md</code>.</p></li>
        </ul>
      </div>
    </div>
  </section>

  <section class="card local-plugins-stay">
    <div>
      <h2>Prefer staying 100% local?</h2>
      <p>Local mode stays free and offline forever &mdash; full visual replay, cross-harness semantic search, <strong>Watchtower</strong> security &amp; passive MCP inventory, <strong>Session Launch</strong>, screenshots, annotations, and keyless local MCP keep working on this machine with zero account required.</p>
    </div>
    <div class="row">
      <a class="btn ghost btn-sm" href="/app/watchtower">Open Watchtower</a>
      <a class="btn ghost btn-sm" href="/app/sessions">Back to Sessions</a>
      <a class="btn ghost btn-sm" href="/app/settings">Local Settings</a>
    </div>
  </section>
</main>
<script>
(function () {
  var btns = document.querySelectorAll("[data-copy-snippet]");
  for (var i = 0; i < btns.length; i++) {
    (function (btn) {
      if (btn.getAttribute("data-copy-bound") === "1") return;
      btn.setAttribute("data-copy-bound", "1");
      btn.addEventListener("click", function () {
        var key = btn.getAttribute("data-copy-snippet") || "";
        var pre = document.getElementById("snippet-" + key);
        if (!pre) return;
        var text = (pre.textContent || "").trim();
        if (!text) return;
        function flashCopied() {
          var prev = btn.textContent;
          btn.textContent = "Copied";
          setTimeout(function () { btn.textContent = prev || "Copy"; }, 1600);
        }
        if (navigator.clipboard && typeof navigator.clipboard.writeText === "function") {
          navigator.clipboard.writeText(text).then(flashCopied, function () {});
        }
      });
    })(btns[i]);
  }
})();
</script>
</body>
</html>`, "__LOCAL_HEAD__", localHeadLinks, 1)))

func (s *Server) handlePluginsPage(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	var buf bytes.Buffer
	err := localPluginsPageTmpl.Execute(&buf, localPluginsPageData{
		Header:  s.localPageHeader(r.Context(), "plugins"),
		BaseURL: s.baseURL(r),
		Version: firstNonEmpty(s.cfg.Version, "dev"),
	})
	if err != nil {
		http.Error(w, "render error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(buf.Bytes())
}
