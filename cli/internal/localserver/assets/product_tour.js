(function () {
  if (typeof window === "undefined" || typeof document === "undefined") return;
  if (window.__step23Wizard) return;

  var SESSION_STATE_KEY = "step23_local_tour_active_v1";
  var LOCAL_DONE_KEY = "step23_local_tour_done_v1";

  function isPrimaryTabPath(p) {
    if (!p) return false;
    return (
      p === "/" ||
      p === "/app" ||
      p === "/app/dashboard" ||
      p === "/app/sessions" ||
      p === "/app/runs" ||
      p === "/app/steps" ||
      p === "/app/launch" ||
      p === "/app/watchtower" ||
      p === "/app/plugins" ||
      p === "/app/settings"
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

  function isLocallyDone() {
    try { return localStorage.getItem(LOCAL_DONE_KEY) === "1"; } catch (e) { return false; }
  }

  function setLocallyDone(done) {
    try {
      if (done) localStorage.setItem(LOCAL_DONE_KEY, "1");
      else localStorage.removeItem(LOCAL_DONE_KEY);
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

  function persistServerState(action) {
    try {
      fetch("/app/tour", {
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

  var STEPS = [
    {
      id: "dashboard",
      tab: "Dashboard",
      navHref: "/app/dashboard",
      kicker: "Dashboard",
      title: "Welcome to 23step Local \u2014 Usage Dashboard",
      body: "Track tokens, coding sessions, runs, model latency, thinking effort levels, and captured apps directly on this machine. Filter by time range, harness, model, or repository, or export CSV reports anytime\u2014all traces and screenshots stay in your local SQLite store.",
      badges: ["100% Local \u00b7 Offline", "Zero account required"],
      matchPath: function (p) { return p === "/" || p === "/app" || p === "/app/dashboard"; },
      resolveRoute: function () { return "/app/dashboard"; },
      targets: [".dash-toolbar", ".usage-kpi-grid", '.site-nav a[href="/app/dashboard"]']
    },
    {
      id: "sessions",
      tab: "Sessions",
      navHref: "/app/sessions",
      kicker: "Sessions",
      title: "Multi-Turn Coding Sessions",
      body: "Every coding conversation across Claude Code, Codex, Cursor, GitHub Copilot CLI, Antigravity (App, CLI & IDE), Gemini CLI, Cline, and Grok Bot\u2014including subagents and background tasks\u2014is grouped into one searchable session here. Filter by prompt, tool, error, harness, host, or repo.",
      badges: ["Grouped conversations", "Multi-harness"],
      matchPath: function (p) { return p === "/app/sessions"; },
      resolveRoute: function () { return "/app/sessions"; },
      targets: [".steps-toolbar", ".sessions-list", "main .card", '.site-nav a[href="/app/sessions"]']
    },
    {
      id: "runs",
      tab: "Runs",
      navHref: "/app/runs",
      kicker: "Runs",
      title: "Runs, Visual Replay & Live Steering",
      body: "Inspect individual runs in Cards or List view, filter to runs with errors or captured screenshots, and open any run (starts on the latest frame; Play skips filtered frames) to scrub its timeline, thinking effort tags, Run Graph, and Network & Shell graph. Annotate screenshots or leave a note on a live run to steer your agent on its next turn.",
      badges: ["Screenshots + Traces", "Mid-run feedback"],
      matchPath: function (p) { return p === "/app/runs" || p === "/app/steps"; },
      resolveRoute: function () { return "/app/runs"; },
      targets: [".steps-toolbar", "#steps-with-screenshots", "main .card", '.site-nav a[href="/app/runs"]']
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
        { text: "Pick a host, allowlisted harness (agy, claude, codex, cursor-agent, gemini, or opencode), workspace, model, and permission mode." },
        { text: "Choose one compatible session for native CLI resume, or attach multiple items for 23step MCP handoff (Claude Code also supports Open in Claude UI)." },
        { text: "Enable remote launches per host: ", code: "23step reconcile --watch --enable-launches --idle-exit 0" }
      ],
      matchPath: function (p) { return p === "/app/launch"; },
      resolveRoute: function () { return "/app/launch"; },
      targets: [".launch-top", 'section.launch-composer[aria-label="Session launch composer"]', ".launch-col", '.site-nav a[href="/app/launch"]']
    },
    {
      id: "watchtower",
      tab: "Watchtower",
      navHref: "/app/watchtower",
      kicker: "Watchtower \u00b7 Security",
      title: "Watchtower \u2014 Agentic Security & Guardrails",
      body: "Passively inventory MCP servers, tools, SKILL.md, rule files, and hooks across local harnesses\u2014then enable ASK / DENY policies, loopback network & MCP proxies, Overlay gates, and Flagged Step reviews anytime.",
      badges: ["Open-source \u00b7 Offline", "Off by default \u00b7 RE2 YAML"],
      howToTitle: "Five security workspaces",
      howTo: [
        { text: "Inventory & Policy File: inspect MCP schema drifts, compare Off / Relaxed / Balanced / Strict presets, and dry-run RE2 rules." },
        { text: "Network Proxy Configs: edit domains, mcp, dlp, and taint files\u2014run locally via ", code: "23step watchtower proxy --listen 127.0.0.1:18787" },
        { text: "Alerts & Flagged Steps: resolve live ASK / DENY Overlay gates (Approve, Deny, Downvote, Upvote) or flag risky replay steps for 1-click blocking." }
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
      title: "Optional AI Plugins \u2014 Cloud or Self-Host",
      body: "Local mode keeps full replay, Watchtower security, semantic search, Launch, screenshots, annotations, and keyless MCP free and offline forever. Whenever you want CodeStamp PR badges (paid Cloud plans or self-hosted, with account sign-in to view), BYOK LastLook pre-merge reviews, org-synced Watchtower, or all 12 AI plugins (including on-demand ADR, DebtRadar, Aegis, Polygraph, and Skilled), connect 23step Cloud or self-host AGPL-3.0 23step in Docker or Kubernetes.",
      badges: ["Local stays free forever", "Cloud or AGPL-3.0 Docker & K8s"],
      matchPath: function (p) { return p === "/app/plugins"; },
      resolveRoute: function () { return "/app/plugins"; },
      targets: [".local-plugins-hero", ".local-plugins-grid", '.site-nav a[href="/app/plugins"]']
    },
    {
      id: "live-dock",
      tab: "Live Overlay",
      navHref: "/app/settings",
      kicker: "Settings \u00b7 Live Overlay",
      title: "Live Agent Dock & Desktop Overlay",
      body: "Watch active agents in real time from this floating dock or the native macOS & Linux Overlay app. Dots flash yellow on start, turn green with a conic progress ring while running, blink solid blue with \u2713 on completion (30s linger), and show solid red ! (Watchtower gate), ? (waiting for you), or \u00d7 (error/quota).",
      badges: ["Real-time SSE", "Status icons & ring", "Desktop HUD"],
      preferPlacement: "left",
      howToTitle: "Quick tips",
      howTo: [
        { text: "Expand the dock for inline prompt & command expand buttons, 1-click open-in-harness links, Watchtower Approve/Deny actions, or \u00d7 to move a run to Background. Drag the dock to any edge or resize its left border." },
        { text: "Progress bars use a fast rough estimate by default\u2014opt in to accurate progress bars, interactive questions, or Commit ready actions in the Agents tab." },
        { text: "Tune Display, Notifications (All, Questions & Screenshots, or Quiet presets + private/screenshot toggles), Agents, and Animations below, or pick a monitor in the auto-updating desktop HUD: ", code: "brew install --cask 23step/tap/23step-overlay" }
      ],
      matchPath: function (p) { return p === "/app/settings"; },
      resolveRoute: function () { return "/app/settings"; },
      targets: ["[data-dock-rail]", "#live-overlay-settings", "main section.card", '.site-nav a[href="/app/settings"]']
    },
    {
      id: "settings-mcp",
      tab: "Settings",
      navHref: "/app/settings",
      kicker: "Settings \u00b7 Local MCP & Privacy",
      title: "Local MCP Context Sharing & Privacy",
      body: "Share past runs, screenshots, and error traces across all your local coding harnesses (including GitHub Copilot CLI) over Streamable HTTP MCP and OTLP ingest\u2014with built-in PII & secret redaction and optional disk or retention caps. Replay this tour anytime from Product tour in the top bar.",
      badges: ["Keyless /mcp", "PII redaction", "OTLP /v1/traces"],
      howToTitle: "Connect your harnesses",
      howTo: [
        { text: "Install local capture hooks: ", code: "23step hooks install --global --local-server all" },
        { text: "Wire local MCP: ", code: "23step mcp install --global --local all" },
        { text: "Connecting to Cloud or self-hosted from SSH / remote VMs? Sign in via RFC 8628 Device Flow: ", code: "23step login --device" }
      ],
      matchPath: function (p) { return p === "/app/settings"; },
      resolveRoute: function () { return "/app/settings"; },
      targets: ["#local-server-mcp", "main section.card", '.site-nav a[href="/app/settings"]']
    }
  ];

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
  var rafId = 0;
  var mutObs = null;

  function stepIndexById(id) {
    if (!id) return -1;
    for (var i = 0; i < STEPS.length; i++) {
      if (STEPS[i] && STEPS[i].id === id) return i;
    }
    return -1;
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
    if (link) {
      link.classList.add("is-wizard-tab");
      currentNavHighlight = link;
    }
  }

  function ensureDOM() {
    if (rootEl && rootEl.isConnected) return rootEl;
    if (!document.body) return null;

    rootEl = document.createElement("div");
    rootEl.id = "step23-local-tour";
    rootEl.className = "wizard-root";
    rootEl.setAttribute("data-local-tour-overlay", "1");
    rootEl.setAttribute("data-wizard-mode", "local");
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

    rootEl.appendChild(scrimTop);
    rootEl.appendChild(scrimBottom);
    rootEl.appendChild(scrimLeft);
    rootEl.appendChild(scrimRight);
    rootEl.appendChild(spotlightEl);
    rootEl.appendChild(tooltipEl);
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

    return rootEl;
  }

  function renderTooltipContent(step, idx) {
    if (!tooltipEl) return;
    tooltipEl.setAttribute("data-wizard-step-id", step.id);
    tooltipEl.setAttribute("data-wizard-step-index", String(idx));

    var counterEl = tooltipEl.querySelector("[data-wizard-counter]");
    var kickerEl = tooltipEl.querySelector("[data-wizard-kicker]");
    var titleEl = tooltipEl.querySelector("[data-wizard-title]");
    var bodyEl = tooltipEl.querySelector("[data-wizard-body]");
    var badgesEl = tooltipEl.querySelector("[data-wizard-badges]");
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
          chip.className = "wizard-badge" + (b === 0 ? " is-accent" : "");
          chip.textContent = step.badges[b];
          badgesEl.appendChild(chip);
        }
        badgesEl.hidden = false;
      } else {
        badgesEl.hidden = true;
      }
    }

    if (howToWrap && howToList && howToLabel) {
      while (howToList.firstChild) howToList.removeChild(howToList.firstChild);
      if (step.howTo && step.howTo.length) {
        howToLabel.textContent = step.howToTitle || "Quick tips";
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

    var maxW = Math.min(410, vw - margin * 2);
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
    var tipH = (tooltipEl && tooltipEl.offsetHeight) ? tooltipEl.offsetHeight : 300;
    var hasSideRoom = vw >= 820 && (vw - r.right >= 436 || r.left >= 436);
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

    applyNavHighlight(step);
    renderTooltipContent(step, stepIndex);

    currentTarget = step.centered ? null : queryFirstVisible(stepTargets(step));
    rootEl.hidden = false;
    document.documentElement.classList.add("has-local-tour");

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

    if (rootEl) {
      rootEl.hidden = true;
      rootEl.classList.remove("is-transitioning");
    }
    document.documentElement.classList.remove("has-local-tour");

    var host = document.querySelector("[data-local-tour]");
    if (host) host.removeAttribute("data-tour-auto");

    setLocallyDone(true);
    if (window.__step23SoftNav && typeof window.__step23SoftNav.clearCache === "function") {
      window.__step23SoftNav.clearCache();
    }
    persistServerState(act);
  }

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
    var startBtn = target.closest("[data-start-tour]");
    if (startBtn) {
      ev.preventDefault();
      setLocallyDone(false);
      startWizard(0);
    }
  });

  function bootTour() {
    var host = document.querySelector("[data-local-tour]");
    if (!host) return;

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

    // 3. Auto-launch on first visit when landing on a primary local tab.
    if (host.getAttribute("data-tour-auto") === "1" && !isLocallyDone() && isPrimaryTabPath(location.pathname)) {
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
        mode: "local",
        active: active,
        stepIndex: stepIndex,
        stepId: step ? step.id : "",
        tab: step ? step.tab : "",
        title: step ? step.title : "",
        totalSteps: STEPS.length,
        targetFound: !!(step && (step.centered || (currentTarget && isVisibleEl(currentTarget))))
      };
    }
  };

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", bootTour);
  } else {
    bootTour();
  }
})();
