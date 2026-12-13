(function () {
  if (typeof window === "undefined" || typeof document === "undefined") return;
  if (window.__step23Wizard) return;

  var SESSION_STATE_KEY = "step23_onboarding_wizard_active_v1";
  var LOCAL_DONE_PREFIX = "step23_onboarding_wizard_done_v1:";
  var DEMO_DONE_KEY = "step23_demo_wizard_done_v1";
  var DEMO_JUMP_KEY = "step23_demo_wizard_jump_v1";
  var DEFAULT_PR_SHOT_URL = "/app/pr-lastlook-preview.webp";
  var DEFAULT_TECHRADAR_URL = "https://app.23step.com/n/21759acbeabb6410f5b375301a907a51";
  var DEFAULT_LASTLOOK_URL = "https://app.23step.com/c/b2f7dd99ee3e33513fa550974af66ff7";

  var DEMO_PLUGIN_LABELS = {
    lastlook: { name: "LastLook", icon: "\u2726", blurb: "Pre-merge review verdict, risk findings, diff triage, and before/after visual proof." },
    techradar: { name: "TechRadar", icon: "\ud83d\udce1", blurb: "Living company technology sonar sweeping stack adoption, trials, and active migrations." },
    debtradar: { name: "DebtRadar", icon: "\ud83c\udfaf", blurb: "Pre-merge shortcut, weakened-test, and swallowed-error scan with paydown checklist." },
    aegis: { name: "Aegis", icon: "\ud83d\udee1", blurb: "Application security, secret-leak, and OWASP ASVS / ISO 27001:2022 control audit." },
    attest: { name: "Attest", icon: "\u2713", blurb: "SOC 2 Type II, GDPR, ISO 27001:2022, and PII boundary compliance attestation." },
    stride: { name: "Stride", icon: "\u26a1", blurb: "Execution efficiency score, retry-loop detection, file churn, and copy-ready AGENTS.md rules." },
    guidecraft: { name: "GuideCraft", icon: "\ud83e\udded", blurb: "Annotated step-by-step product guide crafted from verified UI screenshots." },
    lore: { name: "ADR", icon: "\u2696", blurb: "On-demand, concise Architecture Decision Records with diagrams, rejected options, and docs/adr/ export." },
    shiplog: { name: "ShipLog", icon: "\ud83d\ude80", blurb: "Customer changelog, sales/support walkthrough, and technical upgrade notes." },
    schemawatch: { name: "SchemaWatch", icon: "\u25c7", blurb: "API contract, wire schema, SQL migration safety, and config drift check." },
    testforge: { name: "TestForge", icon: "\ud83e\uddea", blurb: "Runnable Playwright & Cypress E2E specs plus unit and regression tests." },
    polygraph: { name: "Polygraph", icon: "\ud83d\udcc8", blurb: "Independent anti-sabotage, say-vs-do contradiction, and silent tampering audit." },
    skilled: { name: "Skilled", icon: "\ud83d\udee0", blurb: "Reusable SKILL.md skill distilled from recorded workflows with harness install guides." }
  };

  function isPluginWorkspacePath(p) {
    if (!p) return false;
    if (p === "/app/plugins") return true;
    if (p.indexOf("/app/marketplace/") === 0) {
      var rest = p.slice("/app/marketplace/".length);
      return rest.length > 0 && rest !== "catalog" && rest.indexOf("plugins/") !== 0;
    }
    return false;
  }

  function isPrimaryTabPath(p) {
    if (!p) return false;
    return (
      p === "/app" ||
      p === "/app/dashboard" ||
      p === "/app/sessions" ||
      p === "/app/runs" ||
      p === "/app/steps" ||
      p === "/app/launch" ||
      p === "/app/brain" ||
      p === "/app/watchtower" ||
      p === "/app/plugins" ||
      p === "/app/marketplace" ||
      p === "/app/marketplace/catalog" ||
      p === "/app/organization" ||
      p === "/app/settings" ||
      isPluginWorkspacePath(p)
    );
  }

  function isVisibleEl(el) {
    if (!el || !el.isConnected) return false;
    if (el.hidden) return false;
    var cs = null;
    try { cs = window.getComputedStyle(el); } catch (e) {}
    if (cs && (cs.display === "none" || cs.visibility === "hidden")) return false;
    var r = el.getBoundingClientRect();
    return r.width > 0 && r.height > 0;
  }

  function isFixedEl(el) {
    var cur = el;
    while (cur && cur.nodeType === 1 && cur !== document.documentElement) {
      try {
        if (window.getComputedStyle(cur).position === "fixed") return true;
      } catch (e) {}
      cur = cur.parentElement;
    }
    return false;
  }

  function queryFirstVisible(selectors) {
    if (!selectors || !selectors.length) return null;
    for (var i = 0; i < selectors.length; i++) {
      var el = null;
      try { el = document.querySelector(selectors[i]); } catch (e) { el = null; }
      if (isVisibleEl(el)) return el;
    }
    return null;
  }

  function stepTargets(step) {
    if (!step) return [];
    if (step.centered) return [];
    return typeof step.resolveTargets === "function" ? step.resolveTargets() : (step.targets || []);
  }

  function currentUserEmail() {
    var prof = document.querySelector("[data-profile]");
    if (!prof) return "";
    return (prof.getAttribute("data-sl-email") || "").trim().toLowerCase();
  }

  function readDemoPayload() {
    var el = document.getElementById("step23-demo-wizard-data");
    if (!el) return null;
    try {
      var parsed = JSON.parse(el.textContent || "");
      if (!parsed || typeof parsed !== "object") return null;
      return parsed;
    } catch (e) {
      return null;
    }
  }

  function withTourQuery(urlStr) {
    if (!urlStr) return "";
    try {
      var u = new URL(urlStr, window.location.origin);
      if (u.searchParams.get("tour") !== "1") {
        u.searchParams.set("tour", "1");
      }
      if (u.origin === window.location.origin) {
        return u.pathname + u.search + u.hash;
      }
      return u.toString();
    } catch (e) {
      return urlStr.indexOf("?") >= 0 ? (urlStr + "&tour=1") : (urlStr + "?tour=1");
    }
  }

  var wizardMode = "app"; // "app" | "demo"
  var demoData = null;

  function doneStorageKey() {
    if (wizardMode === "demo") return DEMO_DONE_KEY;
    var em = currentUserEmail();
    return LOCAL_DONE_PREFIX + (em || "default");
  }

  function isLocallyDone() {
    try { return localStorage.getItem(doneStorageKey()) === "1"; } catch (e) { return false; }
  }

  function setLocallyDone(done) {
    try {
      if (done) localStorage.setItem(doneStorageKey(), "1");
      else localStorage.removeItem(doneStorageKey());
    } catch (e) {}
  }

  function readSessionState() {
    try {
      var raw = sessionStorage.getItem(SESSION_STATE_KEY);
      if (!raw) return null;
      var parsed = JSON.parse(raw);
      if (!parsed || !parsed.active) return null;
      return parsed;
    } catch (e) {
      return null;
    }
  }

  function writeSessionState(stepIdx) {
    if (wizardMode !== "app") return;
    try {
      sessionStorage.setItem(SESSION_STATE_KEY, JSON.stringify({
        active: true,
        step: stepIdx,
        ts: Date.now()
      }));
    } catch (e) {}
  }

  function clearSessionState() {
    try { sessionStorage.removeItem(SESSION_STATE_KEY); } catch (e) {}
  }

  function consumeDemoJumpFlag() {
    try {
      var v = sessionStorage.getItem(DEMO_JUMP_KEY);
      if (v === "1") {
        sessionStorage.removeItem(DEMO_JUMP_KEY);
        return true;
      }
    } catch (e) {}
    return false;
  }

  function markDemoJumpFlag() {
    try { sessionStorage.setItem(DEMO_JUMP_KEY, "1"); } catch (e) {}
  }

  function buildDemoPluginLinks(data, includeNavViews) {
    var plugins = (data && Array.isArray(data.plugins)) ? data.plugins : [];
    var pageKind = (data && data.pageKind) ? String(data.pageKind) : "step";
    var featured = null;
    var chips = [];

    for (var i = 0; i < plugins.length; i++) {
      var p = plugins[i];
      if (!p || !p.url) continue;
      if (p.current) continue;
      var href = p.sameOrigin ? p.url : withTourQuery(p.url);
      var item = {
        id: p.id || "",
        name: p.name || p.id,
        icon: p.icon || "\u2726",
        tagline: p.tagline || "",
        href: href,
        external: !p.sameOrigin,
        demoJump: true
      };
      if (!featured && p.id === "techradar") {
        item.highlight = "Looks cool \u00b7 Live sonar";
        featured = item;
      } else {
        chips.push(item);
      }
    }

    if (!featured && pageKind !== "techradar") {
      featured = {
        id: "techradar",
        name: "TechRadar",
        icon: "\ud83d\udce1",
        tagline: "Living stack sonar",
        highlight: "Looks cool \u00b7 Live sonar",
        href: withTourQuery(DEFAULT_TECHRADAR_URL),
        external: true,
        demoJump: true
      };
    }

    // When already viewing TechRadar, highlight LastLook as the featured companion report.
    if (!featured && chips.length) {
      for (var c = 0; c < chips.length; c++) {
        if (chips[c].id === "lastlook") {
          featured = chips.splice(c, 1)[0];
          featured.highlight = "Pre-merge review";
          break;
        }
      }
    }

    if (includeNavViews) {
      if (pageKind !== "step" && data && data.stepUrl) {
        chips.unshift({
          id: "step-replay",
          name: "Run Replay",
          icon: "\u25b6",
          tagline: "Visual timeline",
          href: data.stepUrl,
          external: false,
          demoJump: true
        });
      }
      if (pageKind !== "session" && data && data.sessionUrl) {
        chips.push({
          id: "session-view",
          name: "Full Session",
          icon: "\u2630",
          tagline: "All runs",
          href: data.sessionUrl,
          external: false,
          demoJump: true
        });
      }
    }

    return {
      featured: featured,
      chips: chips
    };
  }

  function findTechRadarLink(data) {
    var plugins = (data && Array.isArray(data.plugins)) ? data.plugins : [];
    for (var i = 0; i < plugins.length; i++) {
      if (plugins[i] && plugins[i].id === "techradar" && plugins[i].url) {
        return {
          href: plugins[i].sameOrigin ? plugins[i].url : withTourQuery(plugins[i].url),
          external: !plugins[i].sameOrigin
        };
      }
    }
    return {
      href: withTourQuery(DEFAULT_TECHRADAR_URL),
      external: true
    };
  }

  function makePRLastLookBadgeDemoStep(data, extraJumpStepId) {
    var shotUrl = (data && data.prScreenshotUrl) ? data.prScreenshotUrl : DEFAULT_PR_SHOT_URL;
    var linkBundle = buildDemoPluginLinks(data, true);
    var stepLinks = [];
    if (extraJumpStepId) {
      stepLinks.push({
        label: "Next: TechRadar & Plugins \u2192",
        gotoStepId: extraJumpStepId
      });
    }
    return {
      id: "demo-pr-lastlook-badge",
      tab: "CodeStamp",
      kicker: "CodeStamp \u00b7 Auto-Stamped on PRs",
      title: "Every PR Gets a Single Live CodeStamp",
      body: "With CodeStamp enabled on a paid Cloud plan (Pro, Team, or Enterprise) or self-hosted server, any Pull Request or Merge Request your coding agent opens gets a single live 23step CodeStamp SVG stamped right into the PR description\u2014linking straight to the step view where signed-in reviewers can view reports or run plugins with their own credits.",
      badges: ["Pro, Team & Enterprise", "Account required to view", "Single live SVG"],
      centered: true,
      wide: true,
      media: {
        src: shotUrl,
        alt: "GitHub pull request description showing the auto-stamped 23step CodeStamp SVG summary card linking to the step view.",
        caption: "How a PR description looks with CodeStamp stamped automatically"
      },
      pluginLinksTitle: "Explore other live pop-ups & plugins",
      featuredPlugin: linkBundle.featured,
      pluginChips: linkBundle.chips,
      stepLinks: stepLinks,
      matchPath: function () { return true; },
      resolveRoute: function () { return location.pathname; },
      targets: []
    };
  }

  function buildDemoSteps(data) {
    var kind = (data && data.pageKind) ? String(data.pageKind).toLowerCase() : "step";
    var trLink = findTechRadarLink(data);
    var prLastLookStep = makePRLastLookBadgeDemoStep(data, kind === "step" ? "demo-watchtower" : "");

    if (kind === "step") {
      return [
        {
          id: "demo-welcome",
          tab: "Live Demo",
          kicker: "Live Demo \u00b7 Interactive Tour",
          title: "Welcome to the 23step Live Demo",
          body: "You\u2019re inspecting a real multi-run AI coding session\u2014no sign-in needed. Start here to read the original user prompt, resolved thinking effort levels, click any run in the dependency graph (or open Fullscreen with minimap), and jump between turns across Claude Code, Codex, Cursor, Copilot CLI, Antigravity, and Gemini CLI.",
          badges: ["Public demo \u00b7 No sign-in", "Real agent session"],
          matchPath: function () { return true; },
          resolveRoute: function () { return location.pathname; },
          targets: ["#sessiongraphwrap", "#promptcard", ".stage-wrap"]
        },
        {
          id: "demo-replay",
          tab: "Visual Replay",
          kicker: "Visual Replay & Search",
          title: "Timeline Replay, Context View & Search",
          body: "Scrub through visual screenshots, shell commands, agent reasoning, and tool calls step by step\u2014Play automatically skips filtered frames. Switch between Context view, Raw view, and Preview mode, or press / to search every step.",
          badges: ["Screenshots + Traces"],
          matchPath: function () { return true; },
          resolveRoute: function () { return location.pathname; },
          targets: ["#viewbar", "#stage", ".transport", "#contextview"]
        },
        {
          id: "demo-inspector",
          tab: "Inspector",
          kicker: "Step Inspector, Plugins & Graph",
          title: "Step Details, Plugin Bar & Network/Shell Graph",
          body: "Inspect run metadata, token usage, annotations, the in-page Step Plugin Bar (where any reviewer can open reports or run plugins with their own credits), and the Network & Shell graph of every command and URL touched. On live runs, comments here even steer running agents in real time.",
          badges: ["Live steering", "Step plugin bar", "Network & shell graph"],
          matchPath: function () { return true; },
          resolveRoute: function () { return location.pathname; },
          targets: ["#toolgraphsec", "#step-plugin-bar", "aside.card", "#public-demo-banner"]
        },
        prLastLookStep,
        {
          id: "demo-watchtower",
          tab: "Watchtower",
          kicker: "Watchtower \u00b7 Runtime Security",
          title: "\ud83d\udee1 Watchtower \u2014 Guard Commands, MCP & Network",
          body: "Passively inventory every MCP server, tool, SKILL.md, rule file, and hook across your harnesses, then enforce open-source ASK / DENY RE2 policies and modular loopback network & MCP proxy configs\u2014included free on every plan (0 AI credits) and off by default.",
          badges: ["Free \u00b7 0 AI credits", "Off by default", "RE2 YAML + MCP Proxy"],
          centered: true,
          howToTitle: "What Watchtower protects",
          howTo: [
            "Live Overlay ASK / DENY approval gates (Approve, Deny, Downvote, or Upvote) linked directly to security_gate steps in replay timelines.",
            "Loopback HTTP/HTTPS proxy & stdio MCP wrapper with SHA-256 rug-pull schema pinning, secret DLP, and lethal-trifecta taint tracking.",
            "Flag any suspicious step from a replay into your team\u2019s Watchtower review queue for 1-click blocking."
          ],
          ctaLinks: [
            {
              label: "Watchtower overview \u2197",
              href: "https://23step.com/deep-dive#watchtower",
              external: true,
              primary: false
            }
          ],
          matchPath: function () { return true; },
          resolveRoute: function () { return location.pathname; },
          targets: []
        },
        {
          id: "demo-launch",
          tab: "Launch",
          kicker: "Launch \u00b7 Start & Resume Agents",
          title: "\ud83d\ude80 Launch & Resume Agent Sessions Anywhere",
          body: "Start a new coding agent or continue any recorded Session, Run, or pinned /s/\u2026 replay step on your connected hosts\u2014using native CLI resume or cross-harness 23step MCP handoff across Claude Code, Codex, Cursor, Antigravity, Gemini CLI, and OpenCode.",
          badges: ["Prompt-first @mentions", "Allowlisted exec \u00b7 No shell", "Cross-harness handoff"],
          centered: true,
          howToTitle: "How Launch works",
          howTo: [
            "Type @ in the Launch composer to attach past sessions or runs, or paste any /s/\u2026 replay URL to pin an exact step.",
            "Runs only hardcoded allowlisted CLIs directly via exec (never through a shell) on hosts that opt in with --enable-launches.",
            "Launches link straight back to their recorded Session and Run replays, with optional 1-click Commit ready actions (Push, Create PR, or Merge)."
          ],
          ctaLinks: [
            {
              label: "Start free \u2192",
              href: "/auth/start",
              external: false,
              primary: true
            }
          ],
          matchPath: function () { return true; },
          resolveRoute: function () { return location.pathname; },
          targets: []
        },
        {
          id: "demo-techradar-plugins",
          tab: "TechRadar & Free Tier",
          kicker: "TechRadar & 12+ Plugins",
          title: "Explore TechRadar Sonar & Start Free",
          body: "Every recorded session also powers TechRadar (living company stack sonar), LastLook pre-merge reviews, DebtRadar, Aegis, Polygraph, Stride, GuideCraft, ADR, ShipLog, and Skilled (reusable SKILL.md distillation). Open the live TechRadar sonar, start free on Cloud, or self-host AGPL-3.0 23step in Docker.",
          badges: ["Free tier \u00b7 No card", "First 5 PR LastLook reviews free"],
          ctaLinks: [
            {
              label: "\ud83d\udce1 Open live TechRadar \u2192",
              href: trLink.href,
              external: trLink.external,
              demoJump: true,
              pluginId: "techradar",
              primary: false
            },
            {
              label: "Start free \u2192",
              href: "/auth/start",
              external: false,
              primary: true
            }
          ],
          matchPath: function () { return true; },
          resolveRoute: function () { return location.pathname; },
          targets: [".public-start-free", "#public-demo-banner", ".public-topbar"]
        }
      ];
    }

    if (kind === "techradar") {
      return [
        {
          id: "demo-techradar-sonar",
          tab: "TechRadar",
          kicker: "TechRadar \u00b7 Living Sonar",
          title: "\ud83d\udce1 TechRadar \u2014 Living Company Stack Sonar",
          body: "TechRadar automatically sweeps every language, framework, tool, and active migration detected in recorded coding sessions onto concentric sonar rings (Adopted, Testing, Prototyping, Migrating, Hold). Click any glowing blip to inspect its evidence!",
          badges: ["Interactive sonar", "Auto-swept from sessions"],
          matchPath: function () { return true; },
          resolveRoute: function () { return location.pathname; },
          targets: [".tr-sonar-canvas-wrap", "#tr-sonar-stage", ".tr-hero", "main section.card"]
        },
        {
          id: "demo-techradar-dossier",
          tab: "Blip Dossier",
          kicker: "TechRadar \u00b7 Evidence",
          title: "Session-Cited Blip Dossier & Migrations",
          body: "Inspect confidence scores, ring movements, active stack migrations, and exact citations back to the recorded 23step runs where each technology appeared.",
          badges: ["Step-cited evidence"],
          matchPath: function () { return true; },
          resolveRoute: function () { return location.pathname; },
          targets: ["#tr-dossier-root", ".tr-matrix", ".tr-hero", "main section.card"]
        },
        prLastLookStep,
        {
          id: "demo-start-free",
          tab: "Start Free",
          kicker: "Try 23step Free",
          title: "Auto-Stamp PRs & Build Your Own Radar",
          body: "Connect your coding agents in 30 seconds to continuously update your team\u2019s TechRadar on the free tier, or upgrade to Pro, Team, or Enterprise to auto-stamp live CodeStamp cards on every PR.",
          badges: ["Free tier \u00b7 No card", "CodeStamp on paid plans"],
          ctaLinks: [
            { label: "Start free \u2192", href: "/auth/start", external: false, primary: true }
          ],
          matchPath: function () { return true; },
          resolveRoute: function () { return location.pathname; },
          targets: [".public-start-free", "#public-demo-banner", ".public-topbar"]
        }
      ];
    }

    if (kind === "lastlook") {
      return [
        {
          id: "demo-lastlook-hero",
          tab: "LastLook Report",
          kicker: "LastLook \u00b7 Pre-Merge Review",
          title: "\u2726 LastLook \u2014 One Last Look Before Merge",
          body: "LastLook reviews completed agent sessions before merge\u2014producing a calibrated 0\u2013100 Review Score, clear merge verdict (Safe to merge, Verify, or Blocked), and must-read file triage pills.",
          badges: ["0\u2013100 Review Score", "Must-read diff triage"],
          matchPath: function () { return true; },
          resolveRoute: function () { return location.pathname; },
          targets: [".lastlook-hero", "main section.card"]
        },
        {
          id: "demo-lastlook-findings",
          tab: "Risks & Proof",
          kicker: "LastLook \u00b7 Findings",
          title: "Caught Risks & Before/After Visual Proof",
          body: "Drill into flagged regressions, unverified edits, and interactive Before/After visual proof sliders captured straight from the agent\u2019s browser session.",
          badges: ["Visual proof slider"],
          matchPath: function () { return true; },
          resolveRoute: function () { return location.pathname; },
          targets: ["#sec-findings", "#sec-visual", ".lastlook-sections", "main section.card"]
        },
        prLastLookStep,
        {
          id: "demo-start-free",
          tab: "Start Free",
          kicker: "Try 23step Free",
          title: "Get Your First 5 PR LastLook Reviews Free",
          body: "Pair LastLook with CodeStamp (included on Pro, Team, and Enterprise plans) so every PR displays a single live CodeStamp card, and unlock TechRadar, DebtRadar, Aegis, Polygraph, Skilled, and more via shared credits.",
          badges: ["First 5 PR LastLook reviews free", "No card required"],
          ctaLinks: [
            {
              label: "\ud83d\udce1 Open live TechRadar \u2192",
              href: trLink.href,
              external: trLink.external,
              demoJump: true,
              pluginId: "techradar",
              primary: false
            },
            { label: "Start free \u2192", href: "/auth/start", external: false, primary: true }
          ],
          matchPath: function () { return true; },
          resolveRoute: function () { return location.pathname; },
          targets: [".public-start-free", "#public-demo-banner", ".public-topbar"]
        }
      ];
    }

    if (kind === "session") {
      return [
        {
          id: "demo-session-hero",
          tab: "Live Session",
          kicker: "Live Demo \u00b7 Session",
          title: "Multi-Turn AI Coding Session",
          body: "Every prompt, subagent, and background task from a coding conversation is grouped into one searchable session here—with status, repo, harness, model, and token totals.",
          badges: ["Public demo \u00b7 No sign-in"],
          matchPath: function () { return true; },
          resolveRoute: function () { return location.pathname; },
          targets: ["[data-session-detail-hero]", "main section.card"]
        },
        {
          id: "demo-session-runs",
          tab: "Run Cards",
          kicker: "Live Demo \u00b7 Runs",
          title: "Inspect Any Run\u2019s Timeline & Screenshots",
          body: "Each card previews the prompt, reasoning, tool errors, and captured screenshot. Click any run to step through its full visual replay.",
          badges: ["Visual previews"],
          matchPath: function () { return true; },
          resolveRoute: function () { return location.pathname; },
          targets: [".steps .step-card", ".steps", "main section.card"]
        },
        prLastLookStep,
        {
          id: "demo-start-free",
          tab: "Start Free",
          kicker: "Try 23step Free",
          title: "Record Sessions & Review Agent Work Free",
          body: "Start free with zero credit card to record your coding agents, explore TechRadar, Skilled, and all 12+ AI plugins, and upgrade to Pro, Team, or Enterprise anytime for automatic PR CodeStamps.",
          badges: ["Free tier \u00b7 No card"],
          ctaLinks: [
            {
              label: "\ud83d\udce1 Open live TechRadar \u2192",
              href: trLink.href,
              external: trLink.external,
              demoJump: true,
              pluginId: "techradar",
              primary: false
            },
            { label: "Start free \u2192", href: "/auth/start", external: false, primary: true }
          ],
          matchPath: function () { return true; },
          resolveRoute: function () { return location.pathname; },
          targets: [".public-start-free", "#public-demo-banner", ".public-topbar"]
        }
      ];
    }

    var meta = DEMO_PLUGIN_LABELS[kind] || {
      name: "Plugin Report",
      icon: "\u2726",
      blurb: "Automated post-run analysis generated directly from a recorded 23step coding session."
    };
    return [
      {
        id: "demo-plugin-hero",
        tab: meta.name,
        kicker: "Live Plugin Report",
        title: meta.icon + " " + meta.name + " \u2014 Live Automated Report",
        body: meta.blurb + " Everything on this page was synthesized automatically from the recorded coding session with zero manual write-up.",
        badges: ["Public demo \u00b7 No sign-in"],
        matchPath: function () { return true; },
        resolveRoute: function () { return location.pathname; },
        targets: ["main section.card", ".card"]
      },
      prLastLookStep,
      {
        id: "demo-start-free",
        tab: "Start Free",
        kicker: "Try 23step Free",
        title: "Automate Reviews & Agent Replay Free",
        body: "Start free to record your coding agents and generate TechRadar, DebtRadar, Aegis, Skilled, and more from every session—or upgrade to Pro, Team, or Enterprise for automatic live PR CodeStamps.",
        badges: ["Free tier \u00b7 No card"],
        ctaLinks: [
          {
            label: "\ud83d\udce1 Open live TechRadar \u2192",
            href: trLink.href,
            external: trLink.external,
            demoJump: true,
            pluginId: "techradar",
            primary: false
          },
          { label: "Start free \u2192", href: "/auth/start", external: false, primary: true }
        ],
        matchPath: function () { return true; },
        resolveRoute: function () { return location.pathname; },
        targets: [".public-start-free", "#public-demo-banner", ".public-topbar"]
      }
    ];
  }

  var APP_STEPS = [
    {
      id: "dashboard",
      tab: "Dashboard",
      navHref: "/app/dashboard",
      kicker: "Dashboard",
      title: "Welcome to 23step \u2014 Usage Dashboard",
      body: "Track tokens, coding sessions, runs, model latency, thinking effort levels, and run duration across your organization, teams, and personal activity. Switch workspaces or create a new org from the top-bar org switcher, filter time ranges here, or export CSV reports anytime.",
      badges: ["Org, Team & Personal", "Multi-org switcher"],
      matchPath: function (p) { return p === "/app/dashboard" || p === "/app"; },
      resolveRoute: function () { return "/app/dashboard"; },
      targets: [".dash-toolbar", ".usage-tier-grid", '.site-nav a[href="/app/dashboard"]']
    },
    {
      id: "sessions",
      tab: "Sessions",
      navHref: "/app/sessions",
      kicker: "Sessions",
      title: "Multi-Turn Coding Sessions",
      body: "Every coding conversation across Claude Code, Codex, Cursor, GitHub Copilot CLI, Antigravity (App, CLI & IDE), Gemini CLI, Cline, and Grok Bot\u2014including subagents and background tasks\u2014is grouped into a session here. Search prompts, commands, and tools, manage link visibility, and trigger plugins directly.",
      badges: ["Grouped conversations", "Multi-harness"],
      matchPath: function (p) { return p === "/app/sessions"; },
      resolveRoute: function () { return "/app/sessions"; },
      targets: [".steps-toolbar", "main .card", '.site-nav a[href="/app/sessions"]']
    },
    {
      id: "runs",
      tab: "Runs",
      navHref: "/app/runs",
      kicker: "Runs",
      title: "Runs, Visual Replay & Step Plugin Bar",
      body: "Inspect individual agent runs in Cards or List view, filter to runs with errors or captured screenshots, and open any run (starts on the latest frame; Play skips filtered frames) to step through commands, diffs, thinking effort tags, Run Graph, and Network & Shell graph. Use the in-page Step Plugin Bar so teammates or external reviewers can open or run plugins right on any step.",
      badges: ["Timeline & screenshots", "Step plugin bar"],
      matchPath: function (p) { return p === "/app/runs" || p === "/app/steps"; },
      resolveRoute: function () { return "/app/runs"; },
      targets: [".steps-toolbar", "main .card", '.site-nav a[href="/app/runs"]']
    },
    {
      id: "launch",
      tab: "Launch",
      navHref: "/app/launch",
      kicker: "Launch",
      title: "Launch & Resume Agent Sessions",
      body: "Start a new agent session or jump in via Resume / Continue or Commit ready links. Type @ to attach sessions or runs, paste any /s/\u2026 URL to pin a step, and open recorded sessions straight from Launches.",
      badges: ["Prompt-first composer", "Allowlisted exec \u00b7 No shell"],
      howToTitle: "Quick tips",
      howTo: [
        { text: "Choose a host, allowlisted harness (agy, claude, codex, cursor-agent, gemini, or opencode), workspace, model, and permission mode." },
        { text: "Pick one compatible session for native CLI resume, or attach multiple items for 23step MCP handoff (Claude Code also supports Open in Claude UI)." },
        { text: "Opt in per host (org admins can govern in Settings): ", code: "23step reconcile --watch --enable-launches --idle-exit 0" }
      ],
      matchPath: function (p) { return p === "/app/launch"; },
      resolveRoute: function () { return "/app/launch"; },
      targets: [".launch-top", 'section.launch-composer[aria-label="Session launch composer"]', ".launch-col", '.site-nav a[href="/app/launch"]']
    },
    {
      id: "brain",
      tab: "Brain",
      navHref: "/app/brain",
      kicker: "Brain",
      title: "Shared Team Brain",
      body: "Ask natural-language questions across past sessions, error fixes, and plugin reports (including Skilled docs) using hybrid semantic + keyword search. Your coding agents can query the same memory over OAuth 2.1 MCP via recall_memory.",
      badges: ["Hybrid RAG", "MCP recall_memory"],
      matchPath: function (p) { return p === "/app/brain"; },
      resolveRoute: function () { return "/app/brain"; },
      targets: [".brain-form", ".brain-hero", "main section.card", '.site-nav a[href="/app/brain"]']
    },
    {
      id: "watchtower",
      tab: "Watchtower",
      navHref: "/app/watchtower",
      kicker: "Watchtower \u00b7 Runtime Security",
      title: "Watchtower \u2014 Agentic Security & Guardrails",
      body: "Passively inventory MCP servers, tools, SKILL.md, rule files, and hooks across your org\u2014then enforce ASK / DENY policies, modular network & MCP proxies, Overlay gates, and Flagged Step reviews at 0 AI credits.",
      badges: ["Free \u00b7 0 AI credits", "Off by default \u00b7 RE2 YAML"],
      howToTitle: "Five security workspaces",
      howTo: [
        { text: "Inventory & Policy File: track MCP schema drifts, compare Off / Relaxed / Balanced / Strict presets, dry-run RE2 rules, and view Downvote / Upvote signals." },
        { text: "Network Proxy Configs: sync domains, mcp, dlp, and taint YAML files to daemons (members inspect; org admins edit)." },
        { text: "Alerts & Flagged Steps: resolve live ASK / DENY gates or flag replay steps. Proxy: ", code: "23step watchtower proxy --listen 127.0.0.1:18787" }
      ],
      matchPath: function (p) { return p === "/app/watchtower"; },
      resolveRoute: function () { return "/app/watchtower"; },
      targets: [".wt-hero-head", ".wt-tabs", ".wt-hero-shell", '.site-nav a[href="/app/watchtower"]']
    },
    {
      id: "plugins",
      tab: "Plugins",
      navHref: "/app/plugins",
      kicker: "Plugins",
      title: "Your Plugins Workspace",
      body: "Enabled session plugins appear here\u2014turning recorded coding sessions into live CodeStamps, pre-merge reviews, security & anti-sabotage audits, stack radars, reusable SKILL.md skills, changelogs, and docs with inline comments, diagram drawing, and tasks. Next, let\u2019s highlight the two best plugins to start with: CodeStamp and LastLook.",
      badges: ["Automated workflows", "Inline collaboration"],
      matchPath: function (p) { return isPluginWorkspacePath(p); },
      resolveRoute: function () { return "/app/plugins"; },
      targets: ["[data-mp-plugins-empty]", ".mp-subbar", '.site-nav a[href="/app/plugins"]']
    },
    {
      id: "plugins-codestamp",
      tab: "Plugins",
      navHref: "/app/plugins",
      kicker: "Plugins \u00b7 Start Here",
      title: "CodeStamp \u2014 Single Live Card on Every PR",
      body: "CodeStamp is included on paid Cloud plans (Pro, Team, and Enterprise; 0 AI credits) and self-hosted servers. Any Pull Request your agent opens automatically gets a single live CodeStamp SVG card stamped into the description\u2014reviewers sign in with a 23step account to open the replay, inspect reports, or run plugins with their own credits.",
      badges: ["Pro, Team & Enterprise", "Account required to view"],
      wide: true,
      media: {
        src: DEFAULT_PR_SHOT_URL,
        alt: "GitHub pull request description showing the auto-stamped 23step CodeStamp SVG summary card.",
        caption: "How any PR description looks with CodeStamp stamped automatically"
      },
      pluginLinksTitle: "Also explore other cool plugins & pop-ups",
      featuredPlugin: {
        id: "techradar",
        name: "TechRadar",
        icon: "\ud83d\udce1",
        tagline: "Living stack sonar",
        highlight: "Looks cool \u00b7 Live sonar",
        href: DEFAULT_TECHRADAR_URL,
        external: true
      },
      pluginChips: [
        { id: "lastlook", name: "LastLook", icon: "\u2726", tagline: "Next step", gotoStepId: "plugins-lastlook" },
        { id: "marketplace", name: "All Plugins", icon: "\u2728", tagline: "Marketplace", gotoStepId: "marketplace" }
      ],
      howToTitle: "How to use CodeStamp",
      howTo: [
        "On Pro, Team, Enterprise, or self-hosted, click Enable on the CodeStamp card (0 AI credits, zero setup).",
        "Keep coding normally\u2014your agent automatically stamps one live CodeStamp card onto every PR description and a single replay link onto commits.",
        "Reviewers sign in with a 23step account to view the clicked replay or run plugins. Open the CodeStamp tab anytime to preview live plugin examples, choose active plugins, toggle compact mode, or pause on your own runs."
      ],
      matchPath: function (p) {
        if (p === "/app/plugins") return true;
        if (p === "/app/marketplace/codestamp") return true;
        if (isPluginWorkspacePath(p)) {
          return !document.querySelector('.mp-subbar-tabs a[href="/app/marketplace/codestamp"]');
        }
        return false;
      },
      resolveRoute: function () {
        if (location.pathname === "/app/plugins" && document.querySelector('[data-plugin-tile="codestamp"]')) {
          return "/app/plugins";
        }
        if (document.querySelector('.mp-subbar-tabs a[href="/app/marketplace/codestamp"]')) {
          return "/app/marketplace/codestamp";
        }
        if (isPluginWorkspacePath(location.pathname) && document.querySelector("[data-codestamp-nudge]")) {
          return location.pathname;
        }
        return "/app/plugins";
      },
      targets: [
        '[data-plugin-tile="codestamp"]',
        "[data-codestamp-nudge]",
        "#prsync-content-settings",
        '.mp-subbar-tabs a[href="/app/marketplace/codestamp"]',
        '.site-nav a[href="/app/plugins"]'
      ]
    },
    {
      id: "plugins-lastlook",
      tab: "Plugins",
      navHref: "/app/plugins",
      kicker: "Plugins \u00b7 Pre-Merge Review",
      title: "LastLook \u2014 One Last Look Before Merge",
      body: "LastLook analyzes completed sessions before merge\u2014delivering a calibrated 0\u2013100 Review Score, merge verdict, breaking-change & shortcut warnings, must-read file diffs, and before/after visual proof (also available with BYOK LLM keys on self-hosted AGPL-3.0 OSS).",
      badges: ["First 5 PR sessions free", "1 AI credit / review"],
      howToTitle: "How to use LastLook",
      howTo: [
        "Click Enable on LastLook (your first 5 pushed or PR sessions auto-run free; 1 shared AI credit per review after).",
        "Pair LastLook with CodeStamp so every PR displays live LastLook scores inside your single CodeStamp card.",
        "Or select LastLook from any Step Plugin Bar or Sessions page to run a pre-merge review on demand."
      ],
      matchPath: function (p) {
        if (p === "/app/plugins") return true;
        if (p === "/app/marketplace/lastlook") return true;
        if (isPluginWorkspacePath(p)) {
          return !document.querySelector('.mp-subbar-tabs a[href="/app/marketplace/lastlook"]');
        }
        return false;
      },
      resolveRoute: function () {
        if (location.pathname === "/app/plugins" && document.querySelector('[data-plugin-tile="lastlook"]')) {
          return "/app/plugins";
        }
        if (document.querySelector('.mp-subbar-tabs a[href="/app/marketplace/lastlook"]')) {
          return "/app/marketplace/lastlook";
        }
        if (isPluginWorkspacePath(location.pathname)) {
          return location.pathname;
        }
        return "/app/plugins";
      },
      resolveTargets: function () {
        if (location.pathname === "/app/marketplace/lastlook") {
          return [
            ".steps-toolbar",
            '.mp-subbar-tabs a[href="/app/marketplace/lastlook"]',
            ".mp-subbar",
            '.site-nav a[href="/app/plugins"]'
          ];
        }
        return [
          '[data-plugin-tile="lastlook"]',
          '[data-prsync-plugin-row="lastlook"]',
          '.mp-subbar-tabs a[href="/app/marketplace/lastlook"]',
          ".mp-tab-browse",
          '.site-nav a[href="/app/plugins"]'
        ];
      }
    },
    {
      id: "marketplace",
      tab: "Marketplace",
      navHref: "/app/marketplace",
      kicker: "Marketplace",
      title: "Marketplace \u2014 CodeStamp First & Shared Credits",
      body: "All 1st-party AI plugins toggle on in place with zero per-plugin fees via one shared monthly AI credit pool. CodeStamp is pinned first (included on Pro, Team & Enterprise plans at 0 AI credits; account required to stamp and view), ahead of LastLook, Aegis, ShipLog, DebtRadar, SchemaWatch, Stride, TestForge, Polygraph, GuideCraft, ADR, TechRadar, and Skilled (multi-session SKILL.md generator).",
      badges: ["CodeStamp \u00b7 Paid plans", "1-click enable"],
      matchPath: function (p) { return p === "/app/marketplace" || p === "/app/marketplace/catalog"; },
      resolveRoute: function () { return "/app/marketplace"; },
      targets: ['[data-plugin-tile="codestamp"]', ".mp-hero", ".avatar-btn"]
    },
    {
      id: "organization",
      tab: "Organization",
      navHref: "/app/organization",
      kicker: "Profile Menu \u00b7 Organization",
      title: "Organizations, Teams, Squads & Invites",
      body: "Open Organization from your profile menu (alongside Marketplace and Settings) to create or switch workspaces, manage members, share invite links, and organize Teams & Squads\u2014or switch orgs anytime from the top-bar switcher.",
      badges: ["Self-serve orgs", "Shareable invites"],
      matchPath: function (p) { return p === "/app/organization"; },
      resolveRoute: function () { return "/app/organization"; },
      targets: ["#your-organizations", "#org-section", "main section.card", ".avatar-btn"]
    },
    {
      id: "live-dock",
      tab: "Live Overlay",
      navHref: "/app/settings",
      kicker: "Settings \u00b7 Live Overlay",
      title: "Live Agent Dock & Desktop Overlay",
      body: "Watch your own and your team\u2019s agents pulse in real time from this floating dock (grouped into Private, Team, and Org rail sections) or the native macOS & Linux Overlay app. Dots flash yellow on start, turn green with a conic progress ring while running, blink solid blue with \u2713 on finish (30s linger), and show solid red ! (Watchtower gate), ? (waiting), or \u00d7 (error/quota).",
      badges: ["Real-time SSE", "Status icons & ring", "Desktop HUD"],
      preferPlacement: "left",
      howToTitle: "Quick tips",
      howTo: [
        { text: "Expand the dock for inline prompt & command expand buttons, 1-click open-in-harness links, Watchtower Approve/Deny actions, or \u00d7 to move a run to Background. Drag the dock to any edge or resize its width." },
        { text: "Progress bars use a fast rough estimate by default\u2014opt in to accurate progress bars, interactive questions, or Commit ready actions in the Agents tab." },
        { text: "Tune Display, Notifications (All, Questions & Screenshots, or Quiet presets + scope toggles), Agents, and Animations below, or install the auto-updating desktop HUD: ", code: "brew install --cask 23step/tap/23step-overlay" }
      ],
      matchPath: function (p) { return p === "/app/settings"; },
      resolveRoute: function () { return "/app/settings"; },
      targets: ["[data-dock-rail]", "#live-overlay-settings", "main section.card", ".avatar-btn"]
    },
    {
      id: "settings",
      tab: "Settings",
      navHref: "/app/settings",
      kicker: "Profile Menu \u00b7 Settings",
      title: "Workspace Settings & Auth Controls",
      body: "Manage screenshot & text retention, default visibility, PII redaction, OAuth 2.1 CLI login & RFC 8628 Device Flow (plus optional OAuth-only enforcement), live notifications, and CodeStamp controls. Replay this tour anytime from your profile menu\u2014or open Ask AI for help.",
      badges: ["OAuth 2.1 & Device Flow", "Retention & Privacy"],
      howToTitle: "Quick CLI login",
      howTo: [
        { text: "Interactive browser login: ", code: "23step login" },
        { text: "Headless remote VM or SSH login (RFC 8628): ", code: "23step login --device" }
      ],
      matchPath: function (p) { return p === "/app/settings"; },
      resolveRoute: function () { return "/app/settings"; },
      targets: ["main section.card", "#settings-auth-policy", ".avatar-btn"]
    }
  ];

  var STEPS = APP_STEPS;
  var active = false;
  var stepIndex = 0;
  var transitionSeq = 0;
  var currentTarget = null;
  var currentNavHighlight = null;
  var rootEl = null;
  var scrimTop = null;
  var scrimBottom = null;
  var scrimLeft = null;
  var scrimRight = null;
  var spotlightEl = null;
  var tooltipEl = null;
  var arrowEl = null;
  var lightboxEl = null;
  var rafId = 0;
  var mutObs = null;

  function stepIndexById(id) {
    if (!id) return -1;
    for (var i = 0; i < STEPS.length; i++) {
      if (STEPS[i] && STEPS[i].id === id) return i;
    }
    return -1;
  }

  function persistServerState(action) {
    if (wizardMode !== "app") return;
    try {
      fetch("/app/onboarding/wizard", {
        method: "POST",
        credentials: "same-origin",
        headers: {
          "Content-Type": "application/json",
          "Accept": "application/json"
        },
        body: JSON.stringify({ action: action })
      }).catch(function () {});
    } catch (e) {}
  }

  function closeLightbox() {
    if (lightboxEl && !lightboxEl.hidden) {
      lightboxEl.hidden = true;
      return true;
    }
    return false;
  }

  function openLightbox(src, alt, caption) {
    ensureDOM();
    if (!lightboxEl || !src) return;
    var img = lightboxEl.querySelector("[data-wizard-lb-img]");
    var cap = lightboxEl.querySelector("[data-wizard-lb-caption]");
    if (img) {
      img.src = src;
      img.alt = alt || "";
    }
    if (cap) {
      cap.textContent = caption || "";
      cap.hidden = !caption;
    }
    lightboxEl.hidden = false;
    var closeBtn = lightboxEl.querySelector("[data-wizard-lb-close]");
    if (closeBtn) {
      try { closeBtn.focus({ preventScroll: true }); } catch (e) {}
    }
  }

  function closeMenusAndModals() {
    closeLightbox();
    var menu = document.getElementById("account-menu");
    var avatarBtn = document.querySelector(".avatar-btn");
    if (menu && !menu.hidden) {
      menu.hidden = true;
      if (avatarBtn) avatarBtn.setAttribute("aria-expanded", "false");
    }
    var tip = document.getElementById("plugin-btn-tooltip");
    if (tip) tip.hidden = true;
    var backdrop = document.querySelector("[data-plugin-detail-backdrop]");
    if (backdrop && backdrop.classList.contains("is-open")) {
      backdrop.classList.remove("is-open");
      backdrop.setAttribute("aria-hidden", "true");
      document.documentElement.classList.remove("has-mp-detail-modal");
      var panels = document.querySelectorAll("[data-plugin-detail].is-open");
      for (var i = 0; i < panels.length; i++) panels[i].classList.remove("is-open");
    }
  }

  function clearNavHighlight() {
    if (currentNavHighlight) {
      currentNavHighlight.classList.remove("is-wizard-tab");
      currentNavHighlight = null;
    }
  }

  function applyNavHighlight(step) {
    clearNavHighlight();
    if (!step || !step.navHref) return;
    var link = document.querySelector('.site-nav a[href="' + step.navHref + '"]');
    if (!link && document.querySelector('#account-menu a[href="' + step.navHref + '"]')) {
      link = document.querySelector(".avatar-btn");
    }
    if (link) {
      link.classList.add("is-wizard-tab");
      currentNavHighlight = link;
    }
  }

  function ensureDOM() {
    if (rootEl && rootEl.isConnected) return rootEl;
    if (!document.body) return null;

    rootEl = document.createElement("div");
    rootEl.id = "step23-onboarding-wizard";
    rootEl.className = "wizard-root";
    rootEl.setAttribute("data-onboarding-wizard", "1");
    rootEl.setAttribute("data-wizard-mode", wizardMode);
    rootEl.hidden = true;

    scrimTop = document.createElement("div");
    scrimTop.className = "wizard-scrim wizard-scrim-top";
    scrimBottom = document.createElement("div");
    scrimBottom.className = "wizard-scrim wizard-scrim-bottom";
    scrimLeft = document.createElement("div");
    scrimLeft.className = "wizard-scrim wizard-scrim-left";
    scrimRight = document.createElement("div");
    scrimRight.className = "wizard-scrim wizard-scrim-right";

    spotlightEl = document.createElement("div");
    spotlightEl.className = "wizard-spotlight";
    spotlightEl.setAttribute("data-wizard-spotlight", "1");
    spotlightEl.setAttribute("aria-hidden", "true");

    tooltipEl = document.createElement("section");
    tooltipEl.className = "wizard-tooltip";
    tooltipEl.setAttribute("data-wizard-tooltip", "1");
    tooltipEl.setAttribute("role", "dialog");
    tooltipEl.setAttribute("aria-modal", "false");
    tooltipEl.setAttribute("aria-labelledby", "wizard-step-title");
    tooltipEl.setAttribute("tabindex", "-1");

    arrowEl = document.createElement("div");
    arrowEl.className = "wizard-arrow";
    arrowEl.setAttribute("aria-hidden", "true");

    tooltipEl.innerHTML =
      '<div class="wizard-scroll" data-wizard-scroll>' +
        '<div class="wizard-head">' +
          '<div class="wizard-meta">' +
            '<span class="wizard-step-pill" data-wizard-counter></span>' +
            '<span class="wizard-kicker" data-wizard-kicker></span>' +
          '</div>' +
          '<button type="button" class="wizard-close" data-wizard-close aria-label="Close product tour">\u00d7</button>' +
        '</div>' +
        '<div class="wizard-dots" data-wizard-dots role="tablist" aria-label="Tour steps"></div>' +
        '<h3 id="wizard-step-title" class="wizard-title" data-wizard-title></h3>' +
        '<div class="wizard-badges" data-wizard-badges hidden></div>' +
        '<p class="wizard-body" data-wizard-body></p>' +
        '<figure class="wizard-media" data-wizard-media hidden>' +
          '<button type="button" class="wizard-media-btn" data-wizard-media-zoom aria-label="Expand pull request CodeStamp card screenshot">' +
            '<img class="wizard-media-img" data-wizard-media-img alt="" decoding="async">' +
            '<span class="wizard-media-zoom-pill">\u2922 Click to zoom</span>' +
          '</button>' +
          '<figcaption class="wizard-media-cap" data-wizard-media-cap></figcaption>' +
        '</figure>' +
        '<div class="wizard-links" data-wizard-links hidden>' +
          '<span class="wizard-links-label" data-wizard-links-label></span>' +
          '<div class="wizard-featured-slot" data-wizard-featured-slot hidden></div>' +
          '<div class="wizard-plugin-chips" data-wizard-plugin-chips hidden></div>' +
        '</div>' +
        '<div class="wizard-cta-row" data-wizard-cta-row hidden></div>' +
        '<div class="wizard-howto" data-wizard-howto hidden>' +
          '<span class="wizard-howto-label" data-wizard-howto-label></span>' +
          '<ol class="wizard-howto-list" data-wizard-howto-list></ol>' +
        '</div>' +
        '<div class="wizard-foot">' +
          '<button type="button" class="wizard-skip" data-wizard-skip>Skip tour</button>' +
          '<div class="wizard-nav-btns">' +
            '<button type="button" class="ghost btn btn-xs wizard-prev" data-wizard-prev>\u2190 Previous</button>' +
            '<button type="button" class="btn btn-xs wizard-next" data-wizard-next>Next \u2192</button>' +
          '</div>' +
        '</div>' +
      '</div>';
    tooltipEl.appendChild(arrowEl);

    lightboxEl = document.createElement("div");
    lightboxEl.id = "step23-wizard-lightbox";
    lightboxEl.className = "wizard-lightbox";
    lightboxEl.setAttribute("role", "dialog");
    lightboxEl.setAttribute("aria-modal", "true");
    lightboxEl.setAttribute("aria-label", "Pull request CodeStamp card screenshot preview");
    lightboxEl.hidden = true;
    lightboxEl.innerHTML =
      '<div class="wizard-lightbox-box">' +
        '<div class="wizard-lightbox-head">' +
          '<span class="wizard-lightbox-cap" data-wizard-lb-caption></span>' +
          '<button type="button" class="ghost btn btn-xs" data-wizard-lb-close>Close \u2715</button>' +
        '</div>' +
        '<div class="wizard-lightbox-stage">' +
          '<img class="wizard-lightbox-img" data-wizard-lb-img alt="">' +
        '</div>' +
      '</div>';

    rootEl.appendChild(scrimTop);
    rootEl.appendChild(scrimBottom);
    rootEl.appendChild(scrimLeft);
    rootEl.appendChild(scrimRight);
    rootEl.appendChild(spotlightEl);
    rootEl.appendChild(tooltipEl);
    rootEl.appendChild(lightboxEl);
    document.body.appendChild(rootEl);

    tooltipEl.querySelector("[data-wizard-close]").addEventListener("click", function () {
      closeWizard("skip");
    });
    tooltipEl.querySelector("[data-wizard-skip]").addEventListener("click", function () {
      closeWizard("skip");
    });
    tooltipEl.querySelector("[data-wizard-prev]").addEventListener("click", function () {
      goToStep(stepIndex - 1);
    });
    tooltipEl.querySelector("[data-wizard-next]").addEventListener("click", function () {
      if (stepIndex >= STEPS.length - 1) {
        closeWizard("complete");
      } else {
        goToStep(stepIndex + 1);
      }
    });
    tooltipEl.querySelector("[data-wizard-media-zoom]").addEventListener("click", function () {
      var step = STEPS[stepIndex];
      if (step && step.media && step.media.src) {
        openLightbox(step.media.src, step.media.alt, step.media.caption);
      }
    });
    var mediaImg = tooltipEl.querySelector("[data-wizard-media-img]");
    if (mediaImg) {
      mediaImg.addEventListener("load", function () {
        if (active) scheduleLayout();
      });
    }
    lightboxEl.addEventListener("click", function (ev) {
      if (ev.target === lightboxEl) closeLightbox();
    });
    lightboxEl.querySelector("[data-wizard-lb-close]").addEventListener("click", function () {
      closeLightbox();
    });

    return rootEl;
  }

  function makeLinkElement(item, isFeatured) {
    var el;
    if (item.gotoStepId) {
      el = document.createElement("button");
      el.type = "button";
      el.setAttribute("data-wizard-goto", item.gotoStepId);
      el.addEventListener("click", function () {
        var targetIdx = stepIndexById(item.gotoStepId);
        if (targetIdx >= 0) goToStep(targetIdx);
      });
    } else {
      el = document.createElement("a");
      el.href = item.href || "#";
      if (item.external) {
        el.target = "_blank";
        el.rel = "noopener";
      }
      if (item.demoJump && !item.external) {
        el.addEventListener("click", function () {
          markDemoJumpFlag();
        });
      }
    }
    if (item.id) {
      el.setAttribute("data-wizard-plugin-link", item.id);
    }

    if (isFeatured) {
      el.className = "wizard-featured-link";
      var left = document.createElement("span");
      left.className = "wizard-featured-main";
      var iconSpan = document.createElement("span");
      iconSpan.className = "wizard-featured-icon";
      iconSpan.setAttribute("aria-hidden", "true");
      iconSpan.textContent = item.icon || "\ud83d\udce1";
      var textWrap = document.createElement("span");
      textWrap.className = "wizard-featured-text";
      var nameRow = document.createElement("span");
      nameRow.className = "wizard-featured-name-row";
      var nameEl = document.createElement("strong");
      nameEl.textContent = item.name || "";
      nameRow.appendChild(nameEl);
      if (item.highlight) {
        var pill = document.createElement("span");
        pill.className = "wizard-featured-pill";
        pill.textContent = item.highlight;
        nameRow.appendChild(pill);
      }
      textWrap.appendChild(nameRow);
      if (item.tagline) {
        var sub = document.createElement("span");
        sub.className = "wizard-featured-sub";
        sub.textContent = item.tagline;
        textWrap.appendChild(sub);
      }
      left.appendChild(iconSpan);
      left.appendChild(textWrap);
      var arrow = document.createElement("span");
      arrow.className = "wizard-featured-arrow";
      arrow.setAttribute("aria-hidden", "true");
      arrow.textContent = item.external ? "\u2197" : "\u2192";
      el.appendChild(left);
      el.appendChild(arrow);
    } else {
      el.className = "wizard-plugin-chip";
      var ic = document.createElement("span");
      ic.setAttribute("aria-hidden", "true");
      ic.textContent = item.icon || "\u2726";
      var nm = document.createElement("span");
      nm.textContent = item.name || "";
      el.appendChild(ic);
      el.appendChild(nm);
      if (item.tagline) {
        el.title = (item.name || "") + " \u2014 " + item.tagline;
      }
    }
    return el;
  }

  function renderTooltipContent(step, idx) {
    if (!tooltipEl) return;
    tooltipEl.setAttribute("data-wizard-step-id", step.id);
    tooltipEl.setAttribute("data-wizard-step-index", String(idx));
    tooltipEl.classList.toggle("is-wide", !!step.wide);

    var counterEl = tooltipEl.querySelector("[data-wizard-counter]");
    var kickerEl = tooltipEl.querySelector("[data-wizard-kicker]");
    var titleEl = tooltipEl.querySelector("[data-wizard-title]");
    var bodyEl = tooltipEl.querySelector("[data-wizard-body]");
    var badgesEl = tooltipEl.querySelector("[data-wizard-badges]");
    var mediaWrap = tooltipEl.querySelector("[data-wizard-media]");
    var mediaImg = tooltipEl.querySelector("[data-wizard-media-img]");
    var mediaCap = tooltipEl.querySelector("[data-wizard-media-cap]");
    var linksWrap = tooltipEl.querySelector("[data-wizard-links]");
    var linksLabel = tooltipEl.querySelector("[data-wizard-links-label]");
    var featuredSlot = tooltipEl.querySelector("[data-wizard-featured-slot]");
    var chipsSlot = tooltipEl.querySelector("[data-wizard-plugin-chips]");
    var ctaRow = tooltipEl.querySelector("[data-wizard-cta-row]");
    var howToWrap = tooltipEl.querySelector("[data-wizard-howto]");
    var howToLabel = tooltipEl.querySelector("[data-wizard-howto-label]");
    var howToList = tooltipEl.querySelector("[data-wizard-howto-list]");
    var dotsEl = tooltipEl.querySelector("[data-wizard-dots]");
    var prevBtn = tooltipEl.querySelector("[data-wizard-prev]");
    var nextBtn = tooltipEl.querySelector("[data-wizard-next]");

    if (counterEl) counterEl.textContent = (idx + 1) + " / " + STEPS.length;
    if (kickerEl) kickerEl.textContent = step.kicker || step.tab;
    if (titleEl) titleEl.textContent = step.title;
    if (bodyEl) bodyEl.textContent = step.body;

    if (badgesEl) {
      while (badgesEl.firstChild) badgesEl.removeChild(badgesEl.firstChild);
      if (step.badges && step.badges.length) {
        for (var b = 0; b < step.badges.length; b++) {
          var chip = document.createElement("span");
          var isFreeChip = b === 0 && (String(step.badges[b]).toLowerCase().indexOf("free") >= 0);
          chip.className = "wizard-badge" + (isFreeChip ? " is-free" : "");
          chip.textContent = step.badges[b];
          badgesEl.appendChild(chip);
        }
        badgesEl.hidden = false;
      } else {
        badgesEl.hidden = true;
      }
    }

    if (mediaWrap && mediaImg && mediaCap) {
      if (step.media && step.media.src) {
        if (mediaImg.getAttribute("src") !== step.media.src) {
          mediaImg.src = step.media.src;
        }
        mediaImg.alt = step.media.alt || "";
        mediaCap.textContent = step.media.caption || "";
        mediaCap.hidden = !step.media.caption;
        mediaWrap.hidden = false;
      } else {
        mediaWrap.hidden = true;
      }
    }

    if (linksWrap && linksLabel && featuredSlot && chipsSlot) {
      while (featuredSlot.firstChild) featuredSlot.removeChild(featuredSlot.firstChild);
      while (chipsSlot.firstChild) chipsSlot.removeChild(chipsSlot.firstChild);
      var hasFeatured = !!(step.featuredPlugin && (step.featuredPlugin.href || step.featuredPlugin.gotoStepId));
      var hasChips = !!(step.pluginChips && step.pluginChips.length);
      if (hasFeatured || hasChips) {
        linksLabel.textContent = step.pluginLinksTitle || "Explore more live plugins";
        if (hasFeatured) {
          featuredSlot.appendChild(makeLinkElement(step.featuredPlugin, true));
          featuredSlot.hidden = false;
        } else {
          featuredSlot.hidden = true;
        }
        if (hasChips) {
          for (var pc = 0; pc < step.pluginChips.length; pc++) {
            chipsSlot.appendChild(makeLinkElement(step.pluginChips[pc], false));
          }
          chipsSlot.hidden = false;
        } else {
          chipsSlot.hidden = true;
        }
        linksWrap.hidden = false;
      } else {
        linksWrap.hidden = true;
      }
    }

    if (ctaRow) {
      while (ctaRow.firstChild) ctaRow.removeChild(ctaRow.firstChild);
      if (step.ctaLinks && step.ctaLinks.length) {
        for (var ci = 0; ci < step.ctaLinks.length; ci++) {
          (function (cta) {
            var a = document.createElement("a");
            a.className = (cta.primary ? "btn btn-xs public-start-free" : "ghost btn btn-xs") + " wizard-cta-link";
            a.href = cta.href || "#";
            a.textContent = cta.label || "";
            if (cta.pluginId) a.setAttribute("data-wizard-plugin-link", cta.pluginId);
            if (cta.external) {
              a.target = "_blank";
              a.rel = "noopener";
            }
            if (cta.demoJump && !cta.external) {
              a.addEventListener("click", function () {
                markDemoJumpFlag();
              });
            }
            ctaRow.appendChild(a);
          })(step.ctaLinks[ci]);
        }
        ctaRow.hidden = false;
      } else {
        ctaRow.hidden = true;
      }
    }

    if (howToWrap && howToList && howToLabel) {
      while (howToList.firstChild) howToList.removeChild(howToList.firstChild);
      if (step.howTo && step.howTo.length) {
        howToLabel.textContent = step.howToTitle || "How to use it";
        for (var h = 0; h < step.howTo.length; h++) {
          var item = step.howTo[h];
          var li = document.createElement("li");
          if (typeof item === "string") {
            li.textContent = item;
          } else {
            if (item.text) li.appendChild(document.createTextNode(item.text));
            if (item.code) {
              var codeEl = document.createElement("code");
              codeEl.textContent = item.code;
              li.appendChild(codeEl);
            }
          }
          howToList.appendChild(li);
        }
        howToWrap.hidden = false;
      } else {
        howToWrap.hidden = true;
      }
    }

    if (dotsEl) {
      while (dotsEl.firstChild) dotsEl.removeChild(dotsEl.firstChild);
      for (var i = 0; i < STEPS.length; i++) {
        (function (dotIdx) {
          var dot = document.createElement("button");
          dot.type = "button";
          dot.className = "wizard-dot" + (dotIdx === idx ? " is-current" : (dotIdx < idx ? " is-done" : ""));
          dot.setAttribute("role", "tab");
          dot.setAttribute("aria-selected", dotIdx === idx ? "true" : "false");
          dot.setAttribute("aria-label", "Step " + (dotIdx + 1) + ": " + STEPS[dotIdx].title);
          dot.setAttribute("title", (dotIdx + 1) + ". " + STEPS[dotIdx].tab + " \u2014 " + STEPS[dotIdx].title);
          dot.addEventListener("click", function () {
            if (dotIdx !== stepIndex) goToStep(dotIdx);
          });
          dotsEl.appendChild(dot);
        })(i);
      }
    }

    if (prevBtn) {
      prevBtn.disabled = idx <= 0;
      prevBtn.hidden = idx <= 0;
    }
    if (nextBtn) {
      var isLast = idx >= STEPS.length - 1;
      nextBtn.textContent = isLast ? "Finish tour \u2713" : "Next \u2192";
      nextBtn.setAttribute("data-wizard-last", isLast ? "1" : "0");
    }
    var scrollEl = tooltipEl.querySelector("[data-wizard-scroll]");
    if (scrollEl) scrollEl.scrollTop = 0;
  }

  function layoutOverlay() {
    if (!active || !rootEl || rootEl.hidden || !tooltipEl) return;

    var vw = window.innerWidth || document.documentElement.clientWidth || 360;
    var vh = window.innerHeight || document.documentElement.clientHeight || 640;
    var margin = 12;
    var gap = 14;
    var step = STEPS[stepIndex];

    if (step && step.centered) {
      currentTarget = null;
    } else if (!currentTarget || !isVisibleEl(currentTarget)) {
      currentTarget = step ? queryFirstVisible(stepTargets(step)) : null;
    }

    var spot = null;
    if (currentTarget && isVisibleEl(currentTarget)) {
      var r = currentTarget.getBoundingClientRect();
      var pad = 6;
      var sLeft = Math.max(4, Math.round(r.left - pad));
      var sTop = Math.max(4, Math.round(r.top - pad));
      var sRight = Math.min(vw - 4, Math.round(r.right + pad));
      var sBottom = Math.min(vh - 4, Math.round(r.bottom + pad));
      if (sRight > sLeft + 4 && sBottom > sTop + 4) {
        spot = {
          left: sLeft,
          top: sTop,
          right: sRight,
          bottom: sBottom,
          width: sRight - sLeft,
          height: sBottom - sTop
        };
      }
    }

    if (spot) {
      spotlightEl.hidden = false;
      spotlightEl.style.left = spot.left + "px";
      spotlightEl.style.top = spot.top + "px";
      spotlightEl.style.width = spot.width + "px";
      spotlightEl.style.height = spot.height + "px";

      scrimTop.style.left = "0px";
      scrimTop.style.top = "0px";
      scrimTop.style.width = vw + "px";
      scrimTop.style.height = Math.max(0, spot.top) + "px";

      scrimBottom.style.left = "0px";
      scrimBottom.style.top = spot.bottom + "px";
      scrimBottom.style.width = vw + "px";
      scrimBottom.style.height = Math.max(0, vh - spot.bottom) + "px";

      scrimLeft.style.left = "0px";
      scrimLeft.style.top = spot.top + "px";
      scrimLeft.style.width = Math.max(0, spot.left) + "px";
      scrimLeft.style.height = spot.height + "px";

      scrimRight.style.left = spot.right + "px";
      scrimRight.style.top = spot.top + "px";
      scrimRight.style.width = Math.max(0, vw - spot.right) + "px";
      scrimRight.style.height = spot.height + "px";
    } else {
      spotlightEl.hidden = true;
      scrimTop.style.left = "0px";
      scrimTop.style.top = "0px";
      scrimTop.style.width = vw + "px";
      scrimTop.style.height = vh + "px";
      scrimBottom.style.height = "0px";
      scrimLeft.style.width = "0px";
      scrimRight.style.width = "0px";
    }

    // Measure tooltip dimensions (wider for rich media showcase steps)
    var baseMaxW = (step && step.wide) ? 560 : 400;
    var maxW = Math.min(baseMaxW, vw - margin * 2);
    var maxH = Math.max(200, vh - margin * 2);
    tooltipEl.style.maxWidth = maxW + "px";
    tooltipEl.style.maxHeight = maxH + "px";
    var tw = Math.min(tooltipEl.offsetWidth || maxW, maxW);
    var th = Math.min(tooltipEl.offsetHeight || 220, maxH);

    var left = Math.round((vw - tw) / 2);
    var top = Math.round(Math.max(margin, (vh - th) / 2));
    var placement = "none";

    if (spot) {
      var spaceBelow = vh - spot.bottom - margin;
      var spaceAbove = spot.top - margin;
      var spaceRight = vw - spot.right - margin;
      var spaceLeft = spot.left - margin;
      var spotCenterX = spot.left + spot.width / 2;
      var spotCenterY = spot.top + spot.height / 2;
      var pref = step && step.preferPlacement ? step.preferPlacement : "";

      if (pref === "left" && vw >= 520 && spaceLeft >= tw + gap) {
        placement = "left";
        left = Math.round(spot.left - tw - gap);
        top = Math.round(spotCenterY - th / 2);
      } else if (pref === "right" && vw >= 520 && spaceRight >= tw + gap) {
        placement = "right";
        left = Math.round(spot.right + gap);
        top = Math.round(spotCenterY - th / 2);
      } else if (spaceBelow >= th + gap) {
        placement = "bottom";
        top = Math.round(spot.bottom + gap);
        left = Math.round(spotCenterX - tw / 2);
      } else if (spaceAbove >= th + gap) {
        placement = "top";
        top = Math.round(spot.top - th - gap);
        left = Math.round(spotCenterX - tw / 2);
      } else if (vw >= 820 && spaceRight >= tw + gap) {
        placement = "right";
        left = Math.round(spot.right + gap);
        top = Math.round(spotCenterY - th / 2);
      } else if (vw >= 820 && spaceLeft >= tw + gap) {
        placement = "left";
        left = Math.round(spot.left - tw - gap);
        top = Math.round(spotCenterY - th / 2);
      } else {
        placement = "none";
        left = Math.round((vw - tw) / 2);
        top = Math.max(margin, vh - th - margin);
      }

      if (left < margin) left = margin;
      if (left + tw > vw - margin) left = Math.max(margin, vw - tw - margin);
      if (top < margin) top = margin;
      if (top + th > vh - margin) top = Math.max(margin, vh - th - margin);

      if (arrowEl) {
        arrowEl.setAttribute("data-placement", placement);
        if (placement === "bottom" || placement === "top") {
          var arrowX = Math.max(20, Math.min(tw - 20, Math.round(spotCenterX - left)));
          arrowEl.style.left = arrowX + "px";
          arrowEl.style.top = "";
        } else if (placement === "left" || placement === "right") {
          var arrowY = Math.max(20, Math.min(th - 20, Math.round(spotCenterY - top)));
          arrowEl.style.top = arrowY + "px";
          arrowEl.style.left = "";
        } else {
          arrowEl.style.left = "";
          arrowEl.style.top = "";
        }
      }
    } else if (arrowEl) {
      arrowEl.setAttribute("data-placement", "none");
    }

    tooltipEl.style.left = left + "px";
    tooltipEl.style.top = top + "px";
  }

  function scheduleLayout() {
    if (!active) return;
    if (rafId && typeof cancelAnimationFrame === "function") {
      cancelAnimationFrame(rafId);
    }
    if (typeof requestAnimationFrame === "function") {
      rafId = requestAnimationFrame(function () {
        rafId = 0;
        layoutOverlay();
      });
    } else {
      layoutOverlay();
    }
  }

  function scrollTargetIntoViewIfNeeded(el) {
    if (!el || !el.getBoundingClientRect || isFixedEl(el)) return;
    var r = el.getBoundingClientRect();
    var vw = window.innerWidth || document.documentElement.clientWidth || 360;
    var vh = window.innerHeight || document.documentElement.clientHeight || 640;
    var tb = document.querySelector(".topbar");
    var topbarH = tb ? Math.max(56, Math.round(tb.getBoundingClientRect().height)) : 68;
    var tipH = (tooltipEl && tooltipEl.offsetHeight) ? tooltipEl.offsetHeight : 320;
    var hasSideRoom = vw >= 820 && (vw - r.right >= 426 || r.left >= 426);
    var fitsBelow = (vh - r.bottom - 12) >= (tipH + 14);
    var fitsAbove = (r.top - topbarH) >= (tipH + 14);
    var outOfView = r.top < topbarH + 8 || r.bottom > vh - 36;
    if (!outOfView && (fitsBelow || fitsAbove || hasSideRoom)) return;
    try {
      var docY = (window.scrollY || window.pageYOffset || 0) + r.top;
      if (r.height > vh * 0.55 || (!hasSideRoom && !fitsBelow && !fitsAbove && r.height < vh - topbarH - 120)) {
        window.scrollTo({ top: Math.max(0, Math.round(docY - topbarH - 10)), behavior: "smooth" });
      } else {
        el.scrollIntoView({ behavior: "smooth", block: "center" });
      }
    } catch (e) {
      try { el.scrollIntoView(); } catch (e2) {}
    }
    setTimeout(scheduleLayout, 180);
    setTimeout(scheduleLayout, 420);
  }

  function navigateToRoute(dest) {
    if (!dest) return Promise.resolve(false);
    if (window.__step23SoftNav && typeof window.__step23SoftNav.navigate === "function") {
      return window.__step23SoftNav.navigate(dest, { push: true, scrollTop: true, bypassCache: false }).then(
        function (ok) { return !!ok; },
        function () {
          location.assign(dest);
          return false;
        }
      );
    }
    location.assign(dest);
    return Promise.resolve(false);
  }

  function mountCurrentStep(seq) {
    if (!active || seq !== transitionSeq) return;
    var step = STEPS[stepIndex];
    if (!step) return;
    ensureDOM();
    if (!rootEl) return;

    closeMenusAndModals();
    applyNavHighlight(step);
    renderTooltipContent(step, stepIndex);

    currentTarget = step.centered ? null : queryFirstVisible(stepTargets(step));
    rootEl.hidden = false;
    document.documentElement.classList.add("has-onboarding-wizard");

    layoutOverlay();
    if (currentTarget) {
      scrollTargetIntoViewIfNeeded(currentTarget);
    }
    if (tooltipEl && (!document.activeElement || !tooltipEl.contains(document.activeElement))) {
      try { tooltipEl.focus({ preventScroll: true }); } catch (e) {}
    }
    setTimeout(function () {
      if (active && seq === transitionSeq) {
        currentTarget = step.centered ? null : queryFirstVisible(stepTargets(step));
        layoutOverlay();
      }
    }, 120);
    if (wizardMode === "demo") {
      setTimeout(function () {
        if (active && seq === transitionSeq) {
          currentTarget = step.centered ? null : queryFirstVisible(stepTargets(step));
          layoutOverlay();
        }
      }, 420);
    }
  }

  function goToStep(nextIdx) {
    if (nextIdx < 0) nextIdx = 0;
    if (nextIdx >= STEPS.length) {
      closeWizard("complete");
      return Promise.resolve(false);
    }
    active = true;
    stepIndex = nextIdx;
    writeSessionState(stepIndex);
    var seq = ++transitionSeq;
    var step = STEPS[stepIndex];

    var onExpectedPage = step.matchPath(location.pathname);
    if (!onExpectedPage) {
      var dest = step.resolveRoute();
      if (dest && dest !== location.pathname) {
        if (rootEl) rootEl.classList.add("is-transitioning");
        return navigateToRoute(dest).then(function (swapped) {
          if (rootEl) rootEl.classList.remove("is-transitioning");
          if (!active || seq !== transitionSeq) return false;
          if (!swapped) return false;
          mountCurrentStep(seq);
          return true;
        });
      }
    }

    mountCurrentStep(seq);
    return Promise.resolve(true);
  }

  function startObserver() {
    if (mutObs || typeof MutationObserver !== "function") return;
    mutObs = new MutationObserver(function () {
      if (active) scheduleLayout();
    });
    if (document.body) {
      mutObs.observe(document.body, { childList: true, subtree: true, attributes: true, attributeFilter: ["class", "hidden"] });
    }
  }

  function stopObserver() {
    if (mutObs) {
      try { mutObs.disconnect(); } catch (e) {}
      mutObs = null;
    }
  }

  function startWizard(initialStep) {
    var idx = typeof initialStep === "number" && initialStep >= 0 && initialStep < STEPS.length ? initialStep : 0;
    ensureDOM();
    if (!rootEl) return;
    active = true;
    startObserver();
    goToStep(idx);
  }

  function closeWizard(action) {
    var act = action || "complete";
    active = false;
    transitionSeq++;
    currentTarget = null;
    clearNavHighlight();
    clearSessionState();
    stopObserver();
    closeLightbox();

    if (rootEl) {
      rootEl.hidden = true;
      rootEl.classList.remove("is-transitioning");
    }
    document.documentElement.classList.remove("has-onboarding-wizard");

    var prof = document.querySelector("[data-profile]");
    if (prof) prof.removeAttribute("data-wizard-auto");

    setLocallyDone(true);
    if (wizardMode === "app") {
      if (window.__step23SoftNav && typeof window.__step23SoftNav.clearCache === "function") {
        window.__step23SoftNav.clearCache();
      }
      persistServerState(act);
    }
  }

  // Event listeners
  window.addEventListener("resize", function () {
    if (!active) return;
    if (currentTarget && isVisibleEl(currentTarget)) {
      scrollTargetIntoViewIfNeeded(currentTarget);
    }
    scheduleLayout();
  }, { passive: true });
  window.addEventListener("scroll", scheduleLayout, { capture: true, passive: true });

  window.addEventListener("step23:navigated", function () {
    if (!active) return;
    var step = STEPS[stepIndex];
    if (!step) return;
    currentTarget = step.centered ? null : queryFirstVisible(stepTargets(step));
    applyNavHighlight(step);
    scheduleLayout();
  });

  document.addEventListener("keydown", function (ev) {
    if (ev.key === "Escape" && closeLightbox()) {
      ev.preventDefault();
      return;
    }
    if (!active) return;
    if (ev.key === "Escape") {
      ev.preventDefault();
      closeWizard("skip");
      return;
    }
    var ae = document.activeElement;
    var tag = ae && ae.tagName ? ae.tagName.toLowerCase() : "";
    if (tag === "input" || tag === "textarea" || tag === "select") return;
    if (ev.key === "ArrowRight") {
      ev.preventDefault();
      if (stepIndex >= STEPS.length - 1) closeWizard("complete");
      else goToStep(stepIndex + 1);
    } else if (ev.key === "ArrowLeft") {
      if (stepIndex > 0) {
        ev.preventDefault();
        goToStep(stepIndex - 1);
      }
    }
  });

  document.addEventListener("click", function (ev) {
    var target = ev.target;
    if (!target || typeof target.closest !== "function") return;
    var dismissBanner = target.closest("#public-demo-dismiss");
    if (dismissBanner) {
      var banner = document.getElementById("public-demo-banner");
      if (banner) banner.hidden = true;
      return;
    }
    var startBtn = target.closest("[data-start-tour]");
    if (startBtn) {
      ev.preventDefault();
      closeMenusAndModals();
      setLocallyDone(false);
      startWizard(0);
    }
  });

  function bootWizard() {
    var prof = document.querySelector("[data-profile]");
    if (prof) {
      wizardMode = "app";
      STEPS = APP_STEPS;

      // 1. Resume an active tour across full-page navigations or reloads.
      var saved = readSessionState();
      if (saved && typeof saved.step === "number" && saved.step >= 0 && saved.step < STEPS.length) {
        startWizard(saved.step);
        return;
      }

      // 2. Explicit ?tour=1 launch parameter.
      try {
        var params = new URLSearchParams(location.search || "");
        if (params.get("tour") === "1") {
          params.delete("tour");
          var cleanSearch = params.toString();
          var cleanURL = location.pathname + (cleanSearch ? "?" + cleanSearch : "") + (location.hash || "");
          try { history.replaceState(history.state, "", cleanURL); } catch (e) {}
          setLocallyDone(false);
          startWizard(0);
          return;
        }
      } catch (e) {}

      // 3. Auto-launch on first login when landing on a primary workspace tab.
      if (prof.getAttribute("data-wizard-auto") === "1" && !isLocallyDone() && isPrimaryTabPath(location.pathname)) {
        startWizard(0);
      }
      return;
    }

    // Signed-out public live demo mode
    demoData = readDemoPayload();
    if (!demoData) return;
    wizardMode = "demo";
    STEPS = buildDemoSteps(demoData);

    // 1. Cross-page plugin link jump (e.g. clicking TechRadar inside the PR LastLook Badge pop-up)
    if (consumeDemoJumpFlag()) {
      startWizard(0);
      return;
    }

    // 2. Explicit ?tour=1 launch parameter
    try {
      var demoParams = new URLSearchParams(location.search || "");
      if (demoParams.get("tour") === "1") {
        demoParams.delete("tour");
        var cleanDemoSearch = demoParams.toString();
        var cleanDemoURL = location.pathname + (cleanDemoSearch ? "?" + cleanDemoSearch : "") + (location.hash || "");
        try { history.replaceState(history.state, "", cleanDemoURL); } catch (e) {}
        setLocallyDone(false);
        startWizard(0);
        return;
      }
    } catch (e) {}

    // 3. Auto-launch on first visit to the live demo
    if (demoData.autoStart !== false && !isLocallyDone()) {
      startWizard(0);
    }
  }

  window.__step23Wizard = {
    start: function (idx) {
      setLocallyDone(false);
      startWizard(typeof idx === "number" ? idx : 0);
    },
    next: function () { return goToStep(stepIndex + 1); },
    prev: function () { return goToStep(stepIndex - 1); },
    goTo: function (idx) { return goToStep(idx); },
    goToId: function (id) {
      var idx = stepIndexById(id);
      if (idx >= 0) return goToStep(idx);
      return Promise.resolve(false);
    },
    close: function (action) { closeWizard(action || "skip"); },
    reset: function () {
      setLocallyDone(false);
      clearSessionState();
      persistServerState("reset");
    },
    steps: function () {
      return STEPS.map(function (s) {
        return { id: s.id, tab: s.tab, title: s.title, navHref: s.navHref || "" };
      });
    },
    state: function () {
      var step = STEPS[stepIndex] || null;
      return {
        mode: wizardMode,
        pageKind: demoData ? (demoData.pageKind || "") : "",
        active: active,
        stepIndex: stepIndex,
        stepId: step ? step.id : "",
        tab: step ? step.tab : "",
        title: step ? step.title : "",
        totalSteps: STEPS.length,
        targetFound: !!(step && (step.centered || (currentTarget && isVisibleEl(currentTarget)))),
        hasPRScreenshot: !!(step && step.media && step.media.src),
        hasTechRadarLink: !!(tooltipEl && tooltipEl.querySelector('[data-wizard-plugin-link="techradar"]'))
      };
    }
  };

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", bootWizard);
  } else {
    bootWizard();
  }
})();
