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
    <p>You&rsquo;re running 23step locally at <code>{{.BaseURL}}</code> &mdash; traces, screenshots, and MCP stay 100% on this machine. Connect <strong>23step Cloud</strong> for the full managed AI plugin suite, or <strong>Self-Host</strong> <code>23step</code> in Docker to run LastLook reviews and PR badges inside your own VPC.</p>
  </section>

  <section class="local-plugins-grid" aria-label="23step Cloud and Self-Host options">
    <article class="card local-plugins-tier is-cloud" data-plugins-tier="cloud">
      <div class="local-plugins-tier-body">
        <div class="local-plugins-tier-head">
          <h2>23step Cloud</h2>
          <span class="local-plugins-tag">Managed · Fastest setup</span>
        </div>
        <p class="local-plugins-sub">Hosted multi-tenant workspaces at <code>app.23step.com</code> &mdash; zero infrastructure to manage.</p>
        <ul class="local-plugins-list">
          <li><strong>All 11+ automated AI plugins</strong> &mdash; LastLook pre-merge reviews, security &amp; compliance audits, architecture wiki sync, efficiency coaching, test synthesis, and changelogs.</li>
          <li><strong>Shared Team Brain</strong> &mdash; hybrid semantic + keyword engineering RAG across teammates over hosted OAuth 2.1 MCP (<code>mcp.23step.com</code>).</li>
          <li><strong>Free CodeStamp &amp; LastLook PR badges</strong> &mdash; live GitHub &amp; GitLab review badges included on every plan.</li>
          <li><strong>Team workspaces &amp; SSO</strong> &mdash; org/team/squad sharing, RBAC, encrypted media, and live AI spend analytics.</li>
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
        <p class="local-plugins-note">Free tier included &mdash; upgrade only when your team scales.</p>
      </div>
    </article>

    <article class="card local-plugins-tier is-selfhost" data-plugins-tier="selfhost">
      <div class="local-plugins-tier-body">
        <div class="local-plugins-tier-head">
          <h2>Self-Host 23step Server</h2>
          <span class="local-plugins-tag">AGPLv3 · Free forever · Docker</span>
        </div>
        <p class="local-plugins-sub">Deploy inside your own Docker host, VPN, or private VPC with zero vendor lock-in.</p>
        <ul class="local-plugins-list">
          <li><strong>1-container SQLite or Postgres 16 RLS</strong> &mdash; boots immediately with zero required env vars; scale to Postgres 16 with forced Row-Level Security anytime.</li>
          <li><strong>In-process LastLook (BYOK) plugin</strong> &mdash; run automated pre-merge reviews with your own Gemini, OpenAI, Anthropic, or local Ollama/vLLM key.</li>
          <li><strong>Unlimited local users &amp; Enterprise SSO</strong> &mdash; local email/password auth included in AGPL-3.0 OSS; Generic OIDC, Microsoft Entra ID, and fail-closed Trusted Auth Proxy in Enterprise.</li>
          <li><strong>CodeStamp PR badges &amp; Enterprise Badge Relay</strong> &mdash; direct SVG PR badges included free; zero-PII Cloud Badge Relay for firewalled VPCs on Enterprise.</li>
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
          <a class="btn local-btn-selfhost" data-plugins-cta="selfhost" href="https://open.23step.com/#self-host" target="_blank" rel="noopener">Self-Host Docker Guide &rarr;</a>
          <a class="btn ghost" href="https://github.com/23Step/23step" target="_blank" rel="noopener">23step on GitHub &nearr;</a>
        </div>
        <p class="local-plugins-note">Exact same <code>23step</code> CLI, hooks, OTLP ingest, and Overlay app.</p>
      </div>
    </article>
  </section>

  <section class="card local-plugins-stay">
    <div>
      <h2>Prefer staying 100% local?</h2>
      <p>Local mode stays free and offline forever &mdash; full replay, multi-harness search, screenshots, annotations, and keyless local MCP keep working on this machine with zero account required.</p>
    </div>
    <div class="row">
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
