(function () {
  "use strict";

  var root = document.querySelector("[data-wt-root]");
  if (!root) return;

  var bootstrap = {};
  try {
    var el = document.getElementById("watchtower-bootstrap");
    if (el && el.textContent) bootstrap = JSON.parse(el.textContent);
  } catch (_) {}

  var STANDARD_NET_FILES = ["domains.yaml", "mcp.yaml", "dlp.yaml", "taint.yaml"];
  var EVENT_TYPES = bootstrap.event_types || [
    "prompts", "thoughts", "tool_calls", "tool_results",
    "shell_commands", "file_reads", "file_edits", "mcp_calls", "mcp_results", "all"
  ];
  var TAB_ORDER = ["inventory", "policy", "network", "alerts", "flagged"];

  var KIND_META = {
    mcp_server: { label: "MCP Server", cls: "wt-badge-mcp" },
    mcp_tool: { label: "MCP Tool", cls: "wt-badge-domains" },
    tool: { label: "Built-in Tool", cls: "" },
    skill: { label: "Skill", cls: "wt-badge-active" },
    rule_file: { label: "Rule File", cls: "wt-badge-pol" },
    hook: { label: "Hook", cls: "wt-badge-ask" }
  };

  var NET_FILE_DESCS = {
    "domains.yaml": "Outbound HTTP/HTTPS host & path rules",
    "mcp.yaml": "MCP server allowlist & schema pinning",
    "dlp.yaml": "Secret, PII & entropy payload scanning",
    "taint.yaml": "Lethal-trifecta stateful flow tracking"
  };

  var ALERT_STATUS_LABELS = {
    pending: "Pending ASK",
    approved: "Approved",
    approved_downvoted: "Approved · Downvoted",
    denied: "Denied",
    upvoted: "Upvoted → ASK",
    timed_out: "Timed out",
    alert: "Alert only"
  };

  var state = {
    canManage: !!bootstrap.can_manage,
    csrf: bootstrap.csrf || "",
    localMode: !!bootstrap.local_mode,
    tab: "inventory",
    bundle: null,
    parsedPolicy: null,
    activeNetFile: "domains.yaml",
    inventory: [],
    invCounts: {},
    invChip: "all",
    ruleFilter: "all",
    ruleSearch: "",
    alerts: [],
    votes: [],
    voteMap: {},
    flags: [],
    flagCounts: { open: 0, blocked: 0, dismissed: 0, total: 0 },
    openFlagComposers: {},
    quickstartDismissed: false,
    toastTimer: null
  };

  try {
    state.quickstartDismissed = sessionStorage.getItem("wt_quickstart_dismissed") === "1";
  } catch (_) {}

  function qs(sel) { return root.querySelector(sel); }
  function qsa(sel) { return Array.prototype.slice.call(root.querySelectorAll(sel)); }

  function h(tag, attrs, children) {
    var node = document.createElement(tag);
    if (attrs) {
      Object.keys(attrs).forEach(function (k) {
        var v = attrs[k];
        if (v === null || v === undefined || v === false) return;
        if (k === "class") node.className = v;
        else if (k === "text") node.textContent = String(v);
        else if (k === "onClick") node.addEventListener("click", v);
        else if (k === "disabled" && v === true) node.disabled = true;
        else if (k === "hidden" && v === true) node.hidden = true;
        else node.setAttribute(k, String(v));
      });
    }
    if (children) {
      (Array.isArray(children) ? children : [children]).forEach(function (c) {
        if (c === null || c === undefined || c === false) return;
        node.appendChild(typeof c === "string" ? document.createTextNode(c) : c);
      });
    }
    return node;
  }

  function svgEl(paths) {
    var ns = "http://www.w3.org/2000/svg";
    var svg = document.createElementNS(ns, "svg");
    svg.setAttribute("viewBox", "0 0 24 24");
    svg.setAttribute("fill", "none");
    svg.setAttribute("stroke", "currentColor");
    svg.setAttribute("stroke-width", "1.75");
    svg.setAttribute("stroke-linecap", "round");
    svg.setAttribute("stroke-linejoin", "round");
    svg.setAttribute("aria-hidden", "true");
    paths.forEach(function (d) {
      var p = document.createElementNS(ns, "path");
      p.setAttribute("d", d);
      svg.appendChild(p);
    });
    return svg;
  }

  function clearNode(node) {
    while (node && node.firstChild) node.removeChild(node.firstChild);
  }

  function countLines(text) {
    if (!text) return 0;
    return String(text).split(/\r?\n/).length;
  }

  function showToast(msg, kind) {
    var banner = qs("[data-wt-toast]");
    if (!banner) return;
    var msgEl = qs("[data-wt-toast-msg]");
    if (msgEl) msgEl.textContent = msg;
    else banner.textContent = msg;
    banner.className = "wt-toast " + (kind === "err" ? "wt-banner-err" : "wt-banner-ok");
    banner.hidden = false;
    if (state.toastTimer) clearTimeout(state.toastTimer);
    state.toastTimer = setTimeout(function () { banner.hidden = true; }, 5200);
  }

  /* Accessible in-app modal dialog replacing native confirm() / prompt() */
  var activeModalResolve = null;
  function closeModal(result) {
    var backdrop = qs("[data-wt-modal]");
    if (backdrop) backdrop.hidden = true;
    var cb = activeModalResolve;
    activeModalResolve = null;
    if (cb) cb(result);
  }

  function openModal(opts) {
    var backdrop = qs("[data-wt-modal]");
    if (!backdrop) {
      if (opts && opts.withInput) {
        var r = window.prompt(opts.body || opts.title || "", opts.initialValue || "");
        return Promise.resolve(r === null ? { confirmed: false, value: "" } : { confirmed: true, value: r });
      }
      return Promise.resolve({ confirmed: window.confirm(opts.body || opts.title || ""), value: "" });
    }
    var titleEl = qs("[data-wt-modal-title]");
    var bodyEl = qs("[data-wt-modal-body]");
    var inWrap = qs("[data-wt-modal-input-wrap]");
    var inLabel = qs("[data-wt-modal-input-label]");
    var inputEl = qs("[data-wt-modal-input]");
    var confirmBtn = qs("[data-wt-modal-confirm]");
    var cancelBtn = qs("[data-wt-modal-cancel]");

    if (titleEl) titleEl.textContent = opts.title || "Confirm action";
    if (bodyEl) bodyEl.textContent = opts.body || "";
    if (inWrap) inWrap.hidden = !opts.withInput;
    if (inLabel && opts.inputLabel) inLabel.textContent = opts.inputLabel;
    if (inputEl) {
      inputEl.value = opts.initialValue || "";
      inputEl.placeholder = opts.inputPlaceholder || "Optional note…";
    }
    if (confirmBtn) {
      confirmBtn.textContent = opts.confirmLabel || "Confirm";
      confirmBtn.className = "btn btn-sm" + (opts.danger ? " wt-btn-block" : "");
    }
    if (cancelBtn) cancelBtn.textContent = opts.cancelLabel || "Cancel";

    backdrop.hidden = false;
    setTimeout(function () {
      if (opts.withInput && inputEl) inputEl.focus();
      else if (confirmBtn) confirmBtn.focus();
    }, 10);

    return new Promise(function (resolve) {
      activeModalResolve = resolve;
    });
  }

  function apiFetch(url, opts) {
    opts = opts || {};
    var headers = Object.assign({ "Accept": "application/json" }, opts.headers || {});
    if (opts.body !== undefined && !headers["Content-Type"]) {
      headers["Content-Type"] = "application/json";
    }
    if (state.csrf && opts.method && opts.method !== "GET") {
      headers["X-CSRF-Token"] = state.csrf;
    }
    return fetch(url, Object.assign({ credentials: "same-origin" }, opts, { headers: headers }))
      .then(function (res) {
        return res.text().then(function (txt) {
          var data = null;
          try { data = txt ? JSON.parse(txt) : null; } catch (_) {}
          if (!res.ok) {
            var errMsg = (data && (data.error || data.message)) || txt || ("HTTP " + res.status);
            throw new Error(errMsg);
          }
          return data;
        });
      });
  }

  function voteKey(source, file, ruleID) {
    return (source || "policy") + "\x00" + (file || "policy.yaml") + "\x00" + (ruleID || "");
  }

  function fmtTime(iso) {
    if (!iso) return "—";
    try {
      var d = new Date(iso);
      if (isNaN(d.getTime())) return iso;
      var diff = Math.floor((Date.now() - d.getTime()) / 1000);
      if (diff < 60) return diff <= 1 ? "just now" : diff + "s ago";
      if (diff < 3600) return Math.floor(diff / 60) + "m ago";
      if (diff < 86400) return Math.floor(diff / 3600) + "h ago";
      return d.toISOString().slice(0, 16).replace("T", " ") + "Z";
    } catch (_) {
      return iso;
    }
  }

  function netKindBadgeClass(kindOrFile) {
    var s = String(kindOrFile || "").toLowerCase();
    if (s.indexOf("mcp") !== -1) return "wt-badge-mcp";
    if (s.indexOf("dlp") !== -1) return "wt-badge-dlp";
    if (s.indexOf("taint") !== -1) return "wt-badge-taint";
    if (s.indexOf("domain") !== -1) return "wt-badge-domains";
    return "wt-badge-net";
  }

  function parseNetSummary(file) {
    var txt = (file && file.content) || "";
    var stats = [];
    var enabledMatch = txt.match(/^\s*enabled\s*:\s*(true|false)/m);
    var isEnabled = enabledMatch ? enabledMatch[1] === "true" : false;
    stats.push({ label: isEnabled ? "Enabled" : "Disabled", tone: isEnabled ? "is-on" : "is-off" });

    var defAct = txt.match(/^\s*default_action\s*:\s*([a-zA-Z_]+)/m);
    if (defAct) stats.push({ key: "Default", val: defAct[1].toUpperCase() });

    var pinMatch = txt.match(/^\s*pin_schemas\s*:\s*(true|false)/m);
    if (pinMatch) stats.push({ key: "Schema pin", val: pinMatch[1] === "true" ? "ON" : "OFF" });

    var lanMatch = txt.match(/^\s*block_lan_bind\s*:\s*(true|false)/m);
    if (lanMatch && lanMatch[1] === "true") stats.push({ key: "0.0.0.0 bind", val: "BLOCKED" });

    var dlpSec = txt.match(/^\s*use_builtin_secret_rules\s*:\s*(true|false)/m);
    if (dlpSec && dlpSec[1] === "true") {
      var dlpAct = txt.match(/^\s*builtin_secret_action\s*:\s*([a-zA-Z_]+)/m);
      stats.push({ key: "Built-in secrets", val: dlpAct ? dlpAct[1].toUpperCase() : "ON" });
    }
    var entMatch = txt.match(/^\s*entropy_enabled\s*:\s*(true|false)/m);
    if (entMatch && entMatch[1] === "true") stats.push({ key: "Entropy scan", val: "ON" });

    var redMatch = txt.match(/^\s*redact_responses\s*:\s*(true|false)/m);
    if (redMatch && redMatch[1] === "true") stats.push({ key: "Response redaction", val: "ON" });

    var ttlMatch = txt.match(/^\s*ttl_minutes\s*:\s*(\d+)/m);
    if (ttlMatch) stats.push({ key: "Taint TTL", val: ttlMatch[1] + "m" });

    var idMatches = txt.match(/^\s*-\s*id\s*:/gm);
    if (idMatches && idMatches.length) {
      stats.push({ key: file.kind === "taint" ? "Sources & flows" : "Rules", val: String(idMatches.length) });
    }
    return { enabled: isEnabled, stats: stats };
  }

  function applyRoleVisibility() {
    var roleBadge = qs("[data-wt-role-badge]");
    var roBanner = qs("[data-wt-readonly-banner]");
    if (roleBadge) {
      if (state.localMode) {
        roleBadge.textContent = "Local mode (admin)";
      } else {
        var r = bootstrap.user_role || (state.canManage ? "admin" : "member");
        roleBadge.textContent = state.canManage ? ("Role: " + r + " (read/write)") : ("Role: " + r + " (read-only)");
      }
    }
    if (roBanner) roBanner.hidden = state.canManage;
    qsa("[data-wt-admin-only]").forEach(function (el) { el.hidden = !state.canManage; });
    var pEd = qs("[data-wt-policy-editor]");
    var nEd = qs("[data-wt-net-editor]");
    if (pEd) pEd.readOnly = !state.canManage;
    if (nEd) nEd.readOnly = !state.canManage;
    syncQuickstartBanner();
  }

  function syncQuickstartBanner() {
    var banner = qs("[data-wt-quickstart]");
    if (!banner) return;
    var b = state.bundle;
    var bothOff = b && (b.policy_preset || "off") === "off" && (b.network_preset || "off") === "off";
    banner.hidden = !(bothOff && state.canManage && !state.quickstartDismissed);
  }

  function setTab(next) {
    if (TAB_ORDER.indexOf(next) === -1) next = "inventory";
    var changed = state.tab !== next;
    state.tab = next;
    qsa("[data-wt-tab]").forEach(function (btn) {
      var active = btn.getAttribute("data-wt-tab") === next;
      btn.classList.toggle("is-active", active);
      btn.setAttribute("aria-selected", active ? "true" : "false");
    });
    qsa("[data-wt-panel]").forEach(function (panel) {
      panel.hidden = panel.getAttribute("data-wt-panel") !== next;
    });
    if (changed && next === "inventory") {
      loadInventory().catch(function () {});
    }
    if (next === "flagged" && !Object.keys(state.openFlagComposers).length) {
      loadFlags().catch(function () {});
    }
    try {
      if (window.location.hash !== "#" + next) {
        history.replaceState(null, "", "#" + next);
      }
    } catch (_) {}
  }

  function renderHeaderBadges() {
    var b = state.bundle;
    if (!b) return;
    var pb = qs("[data-wt-policy-badge]");
    var pbTxt = qs("[data-wt-policy-badge-text]");
    var nb = qs("[data-wt-network-badge]");
    var nbTxt = qs("[data-wt-network-badge-text]");
    var polPreset = b.policy_preset || "off";
    var netPreset = b.network_preset || "off";

    if (pb) {
      if (pbTxt) pbTxt.textContent = "Policy: " + polPreset;
      else pb.textContent = "Policy: " + polPreset;
      pb.className = "wt-status-pill wt-badge " + (polPreset === "off" ? "wt-badge-off" : (polPreset === "strict" ? "wt-badge-strict" : "wt-badge-active"));
    }
    if (nb) {
      if (nbTxt) nbTxt.textContent = "Network proxy: " + netPreset;
      else nb.textContent = "Network proxy: " + netPreset;
      nb.className = "wt-status-pill wt-badge " + (netPreset === "off" ? "wt-badge-off" : (netPreset === "strict" ? "wt-badge-strict" : "wt-badge-net"));
    }
    var customBadge = qs("[data-wt-policy-custom-badge]");
    if (customBadge) customBadge.hidden = polPreset !== "custom";

    var rules = (state.parsedPolicy && state.parsedPolicy.rules) || [];
    var pc = qs("[data-wt-tab-policy-count]");
    if (pc) pc.textContent = String(rules.length);
    var nc = qs("[data-wt-tab-network-count]");
    if (nc) nc.textContent = String((b.network_files || []).length);
    var pm = qs("[data-wt-policy-meta]");
    if (pm) {
      var bits = ["v" + (b.version || 1)];
      if (b.policy_updated_at) bits.push("updated " + fmtTime(b.policy_updated_at));
      if (b.policy_updated_by) bits.push("by " + b.policy_updated_by);
      pm.textContent = bits.join(" · ");
    }
    syncQuickstartBanner();
  }

  function renderKPIs() {
    var c = state.invCounts || {};
    var set = function (k, val) {
      var n = val || 0;
      var el = qs('[data-kpi="' + k + '"]');
      if (el) {
        el.textContent = String(n);
        var card = el.closest(".wt-kpi");
        if (card) card.classList.toggle("is-nonzero", n > 0);
      }
    };
    var mcpSrv = c.mcp_server || 0;
    var mcpTool = c.mcp_tool || 0;
    var builtIn = c.tool || 0;
    var skillsRules = (c.skill || 0) + (c.rule_file || 0) + (c.hook || 0);
    set("mcp_server", mcpSrv);
    set("mcp_tool", mcpTool);
    set("tool", builtIn);
    set("skills_rules", skillsRules);
    set("drifted", c.drifted || 0);
    set("risk", c.risk || 0);

    var totalInv = mcpSrv + mcpTool + builtIn + skillsRules;
    var invPill = qs("[data-wt-tab-inv-count]");
    if (invPill) {
      invPill.textContent = String(totalInv);
      invPill.hidden = totalInv === 0;
    }

    ["drifted", "risk", "unlisted"].forEach(function (k) {
      var badge = qs('[data-wt-chip-count="' + k + '"]');
      if (badge) {
        var n = c[k] || 0;
        badge.textContent = String(n);
        badge.hidden = n === 0;
      }
    });

    var pending = 0;
    var pendingUpvoted = 0;
    (state.alerts || []).forEach(function (a) {
      if (a.status === "pending") pending++;
      else if (a.action === "deny" && a.status === "upvoted") {
        var curR = findCurrentRuleState(a.source, a.config_file, a.rule_id);
        if (!curR || (curR.exists && curR.action === "deny" && curR.enabled !== false)) pendingUpvoted++;
      }
    });
    set("pending_ask", pending);
    var pill = qs("[data-wt-tab-alert-count]");
    if (pill) {
      var alertBadgeCount = pending + pendingUpvoted;
      pill.textContent = String(alertBadgeCount);
      pill.hidden = alertBadgeCount === 0;
    }

    var fc = state.flagCounts || { open: 0, blocked: 0, dismissed: 0, total: 0 };
    var openFlags = fc.open || 0;
    set("open_flags", openFlags);
    var flagPill = qs("[data-wt-tab-flag-count]");
    if (flagPill) {
      flagPill.textContent = String(openFlags);
      flagPill.hidden = openFlags === 0;
    }
    ["open", "blocked", "dismissed", "total"].forEach(function (k) {
      var cntEl = qs('[data-wt-flag-cnt="' + k + '"]');
      if (cntEl) cntEl.textContent = String(fc[k] || 0);
    });
  }

  var RISK_LABELS = {
    unpinned_npx: "unpinned npx",
    unpinned_uvx: "unpinned uvx",
    plaintext_http: "plaintext http",
    lan_bind: "0.0.0.0 bind",
    wildcard_auto_approve: "wildcard autoApprove"
  };

  function parseInvMeta(it) {
    if (it && it.metadata && typeof it.metadata === "object") return it.metadata;
    if (it && it.metadata_json) {
      try { return JSON.parse(it.metadata_json) || {}; } catch (_) {}
    }
    return {};
  }

  function runInventoryAction(payload, okMsg) {
    if (!state.canManage) return;
    apiFetch("/api/watchtower/inventory/action", {
      method: "POST",
      body: JSON.stringify(payload)
    })
      .then(function (data) {
        if (data && data.network_files) {
          applyConfigResponse(data);
        }
        return loadInventory().then(function () {
          showToast(okMsg, "ok");
        });
      })
      .catch(function (err) { showToast(err.message, "err"); });
  }

  function copyTextToClipboard(text, okMsg) {
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(text)
        .then(function () { showToast(okMsg, "ok"); })
        .catch(function () { showToast(text, "ok"); });
      return;
    }
    showToast(text, "ok");
  }

  function safeStepHref(raw) {
    if (!raw || typeof raw !== "string") return "";
    var s = raw.trim();
    if (!s) return "";
    if (s.charAt(0) === "/" && s.charAt(1) !== "/") return s;
    if (/^https?:\/\//i.test(s)) return s;
    return "";
  }

  function buildMCPWrapSnippet(it, meta) {
    var srv = it.server_name || it.name || "server";
    var cmd = (meta && meta.command) || it.endpoint || "npx";
    return "23step watchtower mcp-wrap --server-name " + srv + " -- " + cmd;
  }

  function buildPostureBadge(posture) {
    var st = (posture && posture.status) || "off";
    var cls = "wt-badge ";
    var label = st;
    if (st === "allowed") { cls += "wt-badge-active"; label = "Allowed"; }
    else if (st === "ask") { cls += "wt-badge-ask"; label = "ASK"; }
    else if (st === "deny") { cls += "wt-badge-deny"; label = "DENY"; }
    else if (st === "unlisted") { cls += "wt-badge-unlisted"; label = "Unlisted"; }
    else { cls += "wt-badge-off"; label = "Off"; }
    var tip = [];
    if (posture && posture.rule_name) tip.push(posture.rule_name);
    if (posture && posture.config_file) tip.push(posture.config_file);
    return h("span", { class: cls, title: tip.join(" · "), text: label });
  }

  function buildReachCell(it, meta) {
    var users = (meta && meta.users) || [];
    var repos = (meta && meta.repos) || [];
    var hosts = (meta && meta.hosts) || [];
    var harnesses = (meta && meta.harnesses) || [];
    if (!repos.length && it.repo) repos = [it.repo];
    if (!harnesses.length && it.harness) harnesses = [it.harness];
    if (!hosts.length && it.hostname) hosts = [it.hostname];

    var summaryParts = [];
    if (users.length > 0) summaryParts.push(users.length + (users.length === 1 ? " dev" : " devs"));
    if (repos.length > 1) summaryParts.push(repos.length + " repos");
    else if (repos.length === 1) summaryParts.push(repos[0]);
    if (hosts.length > 1) summaryParts.push(hosts.length + " hosts");

    var tipParts = [];
    if (users.length) tipParts.push("Users: " + users.join(", "));
    if (repos.length) tipParts.push("Repos: " + repos.join(", "));
    if (hosts.length) tipParts.push("Hosts: " + hosts.join(", "));
    if (harnesses.length) tipParts.push("Harnesses: " + harnesses.join(", "));

    var nodes = [];
    if (summaryParts.length) {
      nodes.push(h("div", { class: "wt-nowrap", text: summaryParts.join(" · ") }));
    }
    if (harnesses.length) {
      nodes.push(h("div", { class: "wt-cell-row" }, harnesses.slice(0, 4).map(function (hn) {
        return h("span", { class: "wt-code-chip wt-mono", text: hn });
      })));
    }
    if (!nodes.length) {
      return h("td", { class: "muted", text: "—" });
    }
    return h("td", { title: tipParts.join("\n") }, h("div", { class: "wt-cell-stack" }, nodes));
  }

  function buildEmptyState(title, desc, extraNodes) {
    var box = h("div", { class: "wt-empty-box" }, [
      h("div", { class: "wt-empty-ico" }, [
        svgEl(["M12 2.5 4.5 5.6v5.7c0 4.9 3.2 9.2 7.5 10.7 4.3-1.5 7.5-5.8 7.5-10.7V5.6L12 2.5Z", "M9.2 12.2 11.1 14.1 15.2 10"])
      ]),
      h("div", { class: "wt-empty-title", text: title }),
      h("div", { class: "wt-empty-desc", text: desc })
    ]);
    (extraNodes || []).forEach(function (n) { if (n) box.appendChild(n); });
    return box;
  }

  function hasActiveInventoryFilter() {
    var kind = (qs("[data-wt-inv-kind]") || {}).value || "all";
    var q = ((qs("[data-wt-inv-search]") || {}).value || "").trim();
    return kind !== "all" || q !== "" || state.invChip !== "all";
  }

  function resetInventoryFilters() {
    var kindSel = qs("[data-wt-inv-kind]");
    var searchIn = qs("[data-wt-inv-search]");
    if (kindSel) kindSel.value = "all";
    if (searchIn) searchIn.value = "";
    setInvChip("all");
  }

  function renderInventory() {
    var tbody = qs("[data-wt-inv-tbody]");
    if (!tbody) return;
    clearNode(tbody);

    var filtered = hasActiveInventoryFilter();
    var sumEl = qs("[data-wt-inv-summary]");
    var resetBtn = qs("[data-wt-inv-reset]");
    if (sumEl) {
      sumEl.textContent = state.inventory.length + (state.inventory.length === 1 ? " item" : " items");
    }
    if (resetBtn) resetBtn.hidden = !filtered;

    if (!state.inventory.length) {
      var emptyBox;
      if (filtered) {
        emptyBox = buildEmptyState(
          "No matching inventory items",
          "Try widening your search query or clearing the active kind and risk filter chips.",
          [h("button", { type: "button", class: "btn ghost btn-sm", text: "Reset filters", onClick: resetInventoryFilters })]
        );
      } else {
        var scanCmd = "23step watchtower scan-local";
        emptyBox = buildEmptyState(
          "No MCP servers, tools, or skills discovered yet",
          "Inventory fills automatically as agents run with 23step hooks—or run a quick local scan from your terminal to discover installed MCP configs and skills right now.",
          [h("div", { class: "wt-empty-cmd" }, [
            h("span", { text: "$ " + scanCmd }),
            h("button", {
              type: "button",
              class: "wt-copy-mini",
              text: "Copy",
              onClick: function () { copyTextToClipboard(scanCmd, "Copied scan-local command."); }
            })
          ])]
        );
      }
      tbody.appendChild(h("tr", null, h("td", { colspan: "7" }, emptyBox)));
      return;
    }

    state.inventory.forEach(function (it) {
      var meta = parseInvMeta(it);
      var posture = it.posture || null;
      var signals = it.signals || [];
      var riskFlags = meta.risk_flags || [];

      var km = KIND_META[it.kind] || { label: it.kind, cls: "" };
      var kindNodes = [h("span", { class: "wt-badge " + km.cls, text: km.label, title: it.kind })];
      if (signals.length) {
        kindNodes.push(h("div", { class: "wt-cell-row" }, signals.map(function (sig) {
          var sCls = "wt-badge wt-badge-sig" + (sig === "shadow" ? " wt-badge-sig-shadow" : "");
          return h("span", { class: sCls, text: sig });
        })));
      }

      var nameNodes = [h("div", { class: "wt-mono wt-item-name wt-nowrap", text: it.name })];
      var subBits = [];
      if (meta.transport) subBits.push(meta.transport);
      if (meta.command) subBits.push(meta.command);
      if (meta.events && meta.events.length) {
        var evPreview = meta.events.slice(0, 3).join(", ");
        if (meta.events.length > 3) evPreview += " +" + (meta.events.length - 3);
        subBits.push("events: " + evPreview);
      }
      if (subBits.length) {
        nameNodes.push(h("div", { class: "wt-sub wt-mono", text: subBits.join(" · ") }));
      }
      if (riskFlags.length) {
        nameNodes.push(h("div", { class: "wt-cell-row" }, riskFlags.map(function (rf) {
          return h("span", { class: "wt-badge wt-badge-risk", title: "Static hygiene risk flag: " + rf, text: RISK_LABELS[rf] || rf });
        })));
      }

      var scopeVal = it.source_path || it.server_name || it.endpoint || "—";
      var scopeNodes = [h("span", { class: "wt-code-chip wt-mono", title: scopeVal, text: scopeVal })];
      if (it.kind === "mcp_tool" && it.server_name && it.source_path) {
        scopeNodes.unshift(h("span", { class: "wt-code-chip wt-mono", text: it.server_name }));
      } else if (it.kind === "mcp_server" && it.endpoint && it.endpoint !== scopeVal) {
        scopeNodes.push(h("span", { class: "wt-sub wt-mono", text: it.endpoint }));
      }

      var postureNodes = [];
      var topRow = [];
      if (it.kind === "mcp_server" || it.kind === "mcp_tool" || it.kind === "tool") {
        topRow.push(buildPostureBadge(posture));
      }
      if (posture && posture.pinned) {
        topRow.push(h("span", { class: "wt-badge wt-badge-pinned", title: "Protected by Watchtower tools/list SHA-256 schema pin", text: "Pinned" }));
      }
      if (topRow.length) postureNodes.push(h("div", { class: "wt-cell-row" }, topRow));

      if (it.schema_hash) {
        var hashChip = h("code", {
          class: "wt-code-chip wt-mono is-copyable",
          title: "Click to copy SHA-256: " + it.schema_hash,
          text: it.schema_hash.slice(0, 12),
          onClick: function () { copyTextToClipboard(it.schema_hash, "Copied schema hash for " + it.name + "."); }
        });
        var hRow = [hashChip];
        if (it.hash_change_count > 0) {
          hRow.push(h("span", {
            class: "wt-badge wt-badge-drift",
            text: "drifted ×" + it.hash_change_count,
            title: "Previous hash: " + (it.prev_schema_hash || "")
          }));
        }
        postureNodes.push(h("div", { class: "wt-cell-row" }, hRow));
      }
      if (it.hash_change_count > 0 && meta.drift_summary) {
        postureNodes.push(h("div", { class: "wt-drift-note", text: meta.drift_summary }));
      } else if (meta.drift_ack_at) {
        postureNodes.push(h("div", { class: "wt-sub", text: "drift ack " + fmtTime(meta.drift_ack_at) }));
      }
      if (!postureNodes.length) {
        postureNodes.push(h("span", { class: "muted", text: "—" }));
      }

      var reachCell = buildReachCell(it, meta);
      var actCell = h("td", { title: it.last_seen_at || "" }, h("div", { class: "wt-cell-stack" }, [
        h("div", { class: "wt-nowrap", text: String(it.call_count || 0) + (it.call_count === 1 ? " call" : " calls") }),
        h("div", { class: "wt-sub wt-nowrap", text: fmtTime(it.last_seen_at) })
      ]));

      var govBtns = [];
      var extraBtns = [];
      if (state.canManage && (it.kind === "mcp_server" || it.kind === "mcp_tool")) {
        var curSt = (posture && posture.status) || "off";
        var srvName = it.kind === "mcp_server" ? (it.server_name || it.name) : it.server_name;
        [
          { act: "allow", label: "Allow", match: "allowed", cls: "wt-gov-allow" },
          { act: "ask", label: "ASK", match: "ask", cls: "wt-gov-ask" },
          { act: "deny", label: "Deny", match: "deny", cls: "wt-gov-deny" }
        ].forEach(function (spec) {
          var isCur = curSt === spec.match && posture && posture.enforced;
          govBtns.push(h("button", {
            type: "button",
            class: "wt-gov-btn " + spec.cls + (isCur ? " wt-btn-is-active" : ""),
            title: "Set " + it.name + " to " + spec.label + " in mcp.yaml",
            text: spec.label,
            onClick: function () {
              runInventoryAction(
                { kind: it.kind, server_name: srvName, name: it.name, action: spec.act },
                "Updated mcp.yaml: " + it.name + " → " + spec.label + "."
              );
            }
          }));
        });
      }
      if (it.kind === "mcp_server" && meta.transport === "stdio" && signals.indexOf("unwrapped") !== -1) {
        extraBtns.push(h("button", {
          type: "button",
          class: "btn ghost wt-btn-sm",
          title: "Copy Watchtower mcp-wrap wrapper command",
          text: "Copy wrap",
          onClick: function () {
            copyTextToClipboard(buildMCPWrapSnippet(it, meta), "Copied mcp-wrap command for " + it.name + ".");
          }
        }));
      }
      if (state.canManage && it.hash_change_count > 0) {
        extraBtns.push(h("button", {
          type: "button",
          class: "btn ghost wt-btn-sm wt-btn-approve",
          title: "Mark schema drift as reviewed and clear drift count",
          text: "Ack drift",
          onClick: function () {
            runInventoryAction(
              { id: it.id, action: "ack_drift" },
              "Acknowledged schema drift for " + it.name + "."
            );
          }
        }));
      }
      var invStepHref = safeStepHref(it.last_step_url);
      if (invStepHref) {
        extraBtns.push(h("a", { class: "btn ghost wt-btn-sm", href: invStepHref, text: "Step →" }));
      }
      var actRows = [];
      if (govBtns.length) actRows.push(h("div", { class: "wt-gov-seg", role: "group", "aria-label": "Governance posture" }, govBtns));
      if (extraBtns.length) actRows.push(h("div", { class: "wt-inv-actions" }, extraBtns));
      var actionsCell = actRows.length
        ? h("td", null, h("div", { class: "wt-inv-actions-stack" }, actRows))
        : h("td", { class: "muted", text: "—" });

      var rowCls = it.hash_change_count > 0 ? "wt-row-drift" : (riskFlags.length ? "wt-row-risk" : "");
      tbody.appendChild(h("tr", { class: rowCls }, [
        h("td", null, h("div", { class: "wt-cell-stack" }, kindNodes)),
        h("td", null, h("div", { class: "wt-cell-stack" }, nameNodes)),
        h("td", null, h("div", { class: "wt-cell-stack" }, scopeNodes)),
        h("td", null, h("div", { class: "wt-cell-stack" }, postureNodes)),
        reachCell,
        actCell,
        actionsCell
      ]));
    });
  }

  function triggerDownload(filename, mime, content) {
    var blob = new Blob([content], { type: mime });
    var url = URL.createObjectURL(blob);
    var a = document.createElement("a");
    a.href = url;
    a.download = filename;
    document.body.appendChild(a);
    a.click();
    document.body.removeChild(a);
    setTimeout(function () { URL.revokeObjectURL(url); }, 1000);
  }

  function csvCell(v) {
    var s = v === null || v === undefined ? "" : String(v);
    if (/^[=+\-@\t\r]/.test(s)) s = "'" + s;
    if (/[",\r\n]/.test(s)) return '"' + s.replace(/"/g, '""') + '"';
    return s;
  }

  function exportInventoryJSON() {
    var payload = {
      exported_at: new Date().toISOString(),
      counts: state.invCounts,
      items: state.inventory
    };
    triggerDownload("watchtower-inventory.json", "application/json;charset=utf-8", JSON.stringify(payload, null, 2));
    showToast("Exported " + state.inventory.length + " inventory items as JSON.", "ok");
  }

  function exportInventoryCSV() {
    var headers = ["kind", "name", "server_name", "source_path", "endpoint", "posture", "pinned", "schema_hash", "hash_change_count", "drift_summary", "risk_flags", "signals", "repos", "harnesses", "hosts", "users", "call_count", "last_seen_at"];
    var lines = [headers.join(",")];
    state.inventory.forEach(function (it) {
      var meta = parseInvMeta(it);
      var posture = it.posture || {};
      lines.push([
        it.kind, it.name, it.server_name || "", it.source_path || "", it.endpoint || "",
        posture.status || "", posture.pinned ? "true" : "false",
        it.schema_hash || "", it.hash_change_count || 0, meta.drift_summary || "",
        (meta.risk_flags || []).join(";"), (it.signals || []).join(";"),
        (meta.repos || []).join(";"), (meta.harnesses || []).join(";"),
        (meta.hosts || []).join(";"), (meta.users || []).join(";"),
        it.call_count || 0, it.last_seen_at || ""
      ].map(csvCell).join(","));
    });
    triggerDownload("watchtower-inventory.csv", "text/csv;charset=utf-8", lines.join("\n") + "\n");
    showToast("Exported " + state.inventory.length + " inventory items as CSV.", "ok");
  }

  function renderPresetCards(containerSel, activePreset, isNetwork) {
    var box = qs(containerSel);
    if (!box) return;
    clearNode(box);
    var presets = (state.bundle && state.bundle.presets) || bootstrap.presets || [];
    presets.forEach(function (p) {
      var selected = activePreset === p.id;
      var sub = isNetwork
        ? p.network_mode
        : (p.id === "off" ? "0 active rules · passive only" : (p.policy_rules + " rules (" + p.ask_rules + " ASK · " + p.deny_rules + " DENY)"));

      var meter = null;
      if (!isNetwork && p.policy_rules > 0) {
        var askPct = Math.round((p.ask_rules / p.policy_rules) * 100);
        var denyPct = Math.max(0, 100 - askPct);
        var askBar = h("span", { class: "wt-preset-meter-ask" });
        var denyBar = h("span", { class: "wt-preset-meter-deny" });
        askBar.style.flex = String(askPct);
        denyBar.style.flex = String(denyPct);
        meter = h("div", { class: "wt-preset-meter", title: p.ask_rules + " ASK / " + p.deny_rules + " DENY" }, [
          askPct > 0 ? askBar : null,
          denyPct > 0 ? denyBar : null
        ]);
      }

      var rightBadge = selected
        ? h("span", { class: "wt-badge wt-badge-active", text: "Active" })
        : (p.id === "balanced" ? h("span", { class: "wt-badge wt-badge-recommended", text: "Recommended" }) : null);

      var btn = h("button", {
        type: "button",
        class: "wt-preset-card" + (selected ? " is-selected" : ""),
        "data-preset-id": p.id,
        disabled: !state.canManage,
        onClick: function () {
          if (!state.canManage) return;
          var label = isNetwork ? "network proxy" : "policy";
          var impact = isNetwork
            ? ("This updates domains.yaml, mcp.yaml, dlp.yaml, and taint.yaml to the '" + p.label + "' baseline (" + p.network_mode + ") and syncs automatically to connected daemons.")
            : ("This replaces policy.yaml with the '" + p.label + "' preset (" + sub + ") and syncs automatically to connected daemons.");
          openModal({
            title: "Apply " + p.label + " " + label + " preset?",
            body: impact,
            confirmLabel: "Apply " + p.label,
            danger: p.id === "strict"
          }).then(function (res) {
            if (!res.confirmed) return;
            var url = isNetwork ? "/api/watchtower/network/preset" : "/api/watchtower/policy/preset";
            apiFetch(url, { method: "POST", body: JSON.stringify({ preset: p.id }) })
              .then(function (data) {
                applyConfigResponse(data);
                showToast("Applied '" + p.label + "' " + label + " preset.", "ok");
              })
              .catch(function (err) { showToast(err.message, "err"); });
          });
        }
      }, [
        h("div", { class: "wt-preset-top" }, [
          h("span", { class: "wt-preset-name" }, [
            h("span", { class: "wt-preset-dot", "aria-hidden": "true" }),
            document.createTextNode(p.label)
          ]),
          rightBadge
        ]),
        h("div", { class: "wt-preset-desc", text: p.description }),
        h("div", { class: "wt-preset-foot" }, [
          meter,
          h("div", { class: "wt-preset-counts", text: sub })
        ])
      ]);
      box.appendChild(btn);
    });
  }

  function findCurrentRuleState(source, configFile, ruleID) {
    if (!ruleID) return null;
    if (!source || source === "policy" || configFile === "policy.yaml") {
      var rules = (state.parsedPolicy && state.parsedPolicy.rules) || [];
      if (!state.parsedPolicy) return null;
      for (var i = 0; i < rules.length; i++) {
        if (rules[i] && rules[i].id === ruleID) {
          return { exists: true, action: (rules[i].action || "").toLowerCase(), enabled: rules[i].enabled !== false };
        }
      }
      return { exists: false, action: "", enabled: false };
    }
    return null;
  }

  function runRuleAction(source, configFile, ruleID, action, confirmOpts) {
    if (!state.canManage) return;
    var exec = function () {
      apiFetch("/api/watchtower/rule-action", {
        method: "POST",
        body: JSON.stringify({ source: source, config_file: configFile, rule_id: ruleID, action: action })
      })
        .then(function (data) {
          applyConfigResponse(data);
          showToast("Updated rule " + ruleID + " (" + action.replace(/_/g, " ") + ").", "ok");
          return Promise.all([loadAlerts(), loadVotes()]).catch(function () {});
        })
        .catch(function (err) { showToast(err.message, "err"); });
    };
    if (confirmOpts) {
      openModal(confirmOpts).then(function (res) { if (res.confirmed) exec(); });
    } else {
      exec();
    }
  }

  function syncPolicyEditorMeta() {
    var editor = qs("[data-wt-policy-editor]");
    var linesEl = qs("[data-wt-policy-lines]");
    var dirtyEl = qs("[data-wt-policy-dirty]");
    var resetBtn = qs("[data-wt-reset-policy]");
    if (!editor) return;
    var saved = (state.bundle && state.bundle.policy_yaml) || "";
    var dirty = editor.value !== saved;
    if (linesEl) linesEl.textContent = countLines(editor.value) + " lines";
    if (dirtyEl) dirtyEl.hidden = !dirty;
    if (resetBtn) resetBtn.hidden = !dirty || !state.canManage;
  }

  function syncNetEditorMeta() {
    var editor = qs("[data-wt-net-editor]");
    var linesEl = qs("[data-wt-net-lines]");
    var dirtyEl = qs("[data-wt-net-dirty]");
    var resetBtn = qs("[data-wt-reset-net-file]");
    if (!editor) return;
    var files = (state.bundle && state.bundle.network_files) || [];
    var active = files.find(function (f) { return f.name === state.activeNetFile; });
    var saved = (active && active.content) || "";
    var dirty = editor.value !== saved;
    if (linesEl) linesEl.textContent = countLines(editor.value) + " lines";
    if (dirtyEl) dirtyEl.hidden = !dirty;
    if (resetBtn) resetBtn.hidden = !dirty || !state.canManage;
  }

  function renderPolicyTab() {
    if (!state.bundle) return;
    renderPresetCards("[data-wt-policy-presets]", state.bundle.policy_preset, false);
    var editor = qs("[data-wt-policy-editor]");
    if (editor && editor.value !== state.bundle.policy_yaml) {
      editor.value = state.bundle.policy_yaml || "";
    }
    syncPolicyEditorMeta();

    var tbody = qs("[data-wt-policy-rules-tbody]");
    if (!tbody) return;
    clearNode(tbody);

    var allRules = (state.parsedPolicy && state.parsedPolicy.rules) || [];
    var hasVotes = allRules.some(function (r) {
      var vs = state.voteMap[voteKey("policy", "policy.yaml", r.id)] || {};
      return (vs.downvotes || 0) > 0 || (vs.upvotes || 0) > 0;
    });
    var votedBtn = qs("[data-wt-rule-voted-btn]");
    if (votedBtn) votedBtn.hidden = !hasVotes;

    var q = (state.ruleSearch || "").trim().toLowerCase();
    var filtered = allRules.filter(function (r) {
      if (state.ruleFilter === "ask" && r.action !== "ask") return false;
      if (state.ruleFilter === "deny" && r.action !== "deny") return false;
      if (state.ruleFilter === "disabled" && r.enabled) return false;
      if (state.ruleFilter === "voted") {
        var vs = state.voteMap[voteKey("policy", "policy.yaml", r.id)] || {};
        if (!((vs.downvotes || 0) > 0 || (vs.upvotes || 0) > 0)) return false;
      }
      if (q) {
        var hay = [r.id, r.name, r.message, r.pattern, (r.types || []).join(" "), r.severity].join(" ").toLowerCase();
        if (hay.indexOf(q) === -1) return false;
      }
      return true;
    });

    var countEl = qs("[data-wt-rule-count]");
    if (countEl) {
      countEl.textContent = allRules.length === filtered.length
        ? (allRules.length + (allRules.length === 1 ? " rule" : " rules"))
        : ("Showing " + filtered.length + " of " + allRules.length);
    }

    if (!allRules.length) {
      tbody.appendChild(h("tr", null, h("td", { colspan: state.canManage ? "8" : "7" },
        buildEmptyState(
          "No policy rules active",
          "Choose a safety preset above (Relaxed, Balanced, or Strict) to turn on battle-tested RE2 guardrails, or click + Add rule to craft a custom rule."
        )
      )));
      return;
    }

    if (!filtered.length) {
      tbody.appendChild(h("tr", null, h("td", { colspan: state.canManage ? "8" : "7", class: "wt-table-loading muted", text: "No rules match the current filter." })));
      return;
    }

    filtered.forEach(function (r) {
      var vs = state.voteMap[voteKey("policy", "policy.yaml", r.id)] || {};
      var actBadge = h("span", {
        class: "wt-badge " + (r.action === "deny" ? "wt-badge-deny" : "wt-badge-ask"),
        text: (r.action || "ask").toUpperCase()
      });
      var typeChips = h("div", { class: "wt-cell-row" }, (r.types || []).map(function (t) {
        return h("span", { class: "wt-code-chip wt-mono", text: t });
      }));
      var voteNodes = [];
      if (vs.hit_count > 0) voteNodes.push(h("span", { class: "wt-code-chip wt-mono", text: vs.hit_count + (vs.hit_count === 1 ? " hit" : " hits") }));
      if (r.action === "ask" && vs.downvotes > 0) {
        voteNodes.push(h("span", {
          class: "wt-badge wt-badge-vote-down",
          title: "Developers downvoted this ASK rule suggesting removal",
          text: "👎 " + vs.downvotes + " remove"
        }));
      }
      if (r.action === "deny" && vs.upvotes > 0) {
        voteNodes.push(h("span", {
          class: "wt-badge wt-badge-vote-up",
          title: "Developers upvoted this DENY rule suggesting relaxing to ASK",
          text: "👍 " + vs.upvotes + " → ASK"
        }));
      }
      if (!voteNodes.length) voteNodes.push(h("span", { class: "muted", text: "—" }));

      var sev = (r.severity || "medium").toLowerCase();
      var sevBadge = h("span", { class: "wt-badge wt-badge-sev-" + sev, text: sev.toUpperCase() });

      var patChip = h("code", {
        class: "wt-code-chip wt-mono is-copyable",
        title: "Click to copy regex: " + r.pattern,
        text: r.pattern,
        onClick: function () { copyTextToClipboard(r.pattern, "Copied regex for " + r.id + "."); }
      });

      var voteStepHref = safeStepHref(vs.last_step_url);
      var stepCell = voteStepHref
        ? h("td", null, h("a", { class: "btn ghost wt-btn-sm", href: voteStepHref, text: "Step →", title: vs.last_match_brief || "" }))
        : h("td", { class: "muted", text: "—" });

      var cols = [
        h("td", null, actBadge),
        h("td", null, h("div", { class: "wt-cell-stack" }, [
          h("strong", { class: "wt-item-name", text: r.name || r.id }),
          h("div", { class: "wt-mono wt-sub", text: r.id }),
          r.message ? h("div", { class: "wt-sub", text: r.message }) : null
        ])),
        h("td", null, typeChips),
        h("td", null, patChip),
        h("td", null, sevBadge),
        h("td", null, h("div", { class: "wt-cell-row" }, voteNodes)),
        stepCell
      ];
      if (state.canManage) {
        var btns = [];
        if (r.action === "deny") {
          btns.push(h("button", {
            type: "button", class: "btn ghost wt-btn-sm", text: "→ ASK",
            title: "Relax this rule from DENY to ASK",
            onClick: function () { runRuleAction("policy", "policy.yaml", r.id, "change_to_ask"); }
          }));
        } else {
          btns.push(h("button", {
            type: "button", class: "btn ghost wt-btn-sm", text: "→ DENY",
            title: "Tighten this rule from ASK to DENY",
            onClick: function () { runRuleAction("policy", "policy.yaml", r.id, "change_to_deny"); }
          }));
        }
        btns.push(h("button", {
          type: "button", class: "btn ghost wt-btn-sm", text: r.enabled ? "Disable" : "Enable",
          onClick: function () { runRuleAction("policy", "policy.yaml", r.id, r.enabled ? "disable_rule" : "enable_rule"); }
        }));
        btns.push(h("button", {
          type: "button", class: "btn ghost wt-btn-sm wt-btn-danger", text: "Remove",
          onClick: function () {
            runRuleAction("policy", "policy.yaml", r.id, "remove_rule", {
              title: "Remove policy rule?",
              body: "Remove rule '" + (r.name || r.id) + "' (" + r.id + ") from policy.yaml? Connected daemons will sync automatically.",
              confirmLabel: "Remove rule",
              danger: true
            });
          }
        }));
        cols.push(h("td", null, h("div", { class: "wt-actions" }, btns)));
      }
      tbody.appendChild(h("tr", { class: r.enabled ? "" : "is-disabled" }, cols));
    });
  }

  function renderNetSummaryBar(activeFile) {
    var box = qs("[data-wt-net-summary]");
    if (!box) return;
    clearNode(box);
    if (!activeFile) return;
    var parsed = parseNetSummary(activeFile);
    parsed.stats.forEach(function (st) {
      if (st.label) {
        box.appendChild(h("span", { class: "wt-net-stat " + (st.tone || "") }, [
          h("span", { class: "wt-file-dot" + (st.tone === "is-on" ? " is-on" : ""), "aria-hidden": "true" }),
          document.createTextNode(st.label)
        ]));
      } else {
        box.appendChild(h("span", { class: "wt-net-stat" }, [
          document.createTextNode(st.key + ": "),
          h("strong", { text: st.val })
        ]));
      }
    });
  }

  function renderNetworkTab() {
    if (!state.bundle) return;
    renderPresetCards("[data-wt-network-presets]", state.bundle.network_preset, true);
    var files = state.bundle.network_files || [];
    var active = files.find(function (f) { return f.name === state.activeNetFile; }) || files[0];
    if (active) state.activeNetFile = active.name;

    var listEl = qs("[data-wt-net-file-list]");
    if (listEl) {
      clearNode(listEl);
      files.forEach(function (f) {
        var voteCount = 0;
        (state.votes || []).forEach(function (v) {
          if (v.source === "network" && v.config_file === f.name) voteCount += (v.downvotes || 0) + (v.upvotes || 0);
        });
        var summary = parseNetSummary(f);
        var desc = NET_FILE_DESCS[f.name] || ("Custom " + f.kind + " config");
        listEl.appendChild(h("li", null, h("button", {
          type: "button",
          class: "wt-file-btn" + (active && active.name === f.name ? " is-active" : ""),
          onClick: function () {
            state.activeNetFile = f.name;
            renderNetworkTab();
          }
        }, [
          h("div", { class: "wt-file-btn-top" }, [
            h("span", { class: "wt-file-name-wrap" }, [
              h("span", { class: "wt-file-dot" + (summary.enabled ? " is-on" : ""), "aria-hidden": "true" }),
              h("span", { class: "wt-mono", text: f.name })
            ]),
            voteCount > 0
              ? h("span", { class: "wt-tab-pill wt-tab-pill-flag", text: String(voteCount) })
              : h("span", { class: "wt-badge " + netKindBadgeClass(f.kind), text: f.kind })
          ]),
          h("span", { class: "wt-file-desc", text: desc })
        ])));
      });
    }

    if (active) {
      var nameEl = qs("[data-wt-net-active-name]");
      var barNameEl = qs("[data-wt-net-bar-name]");
      var kindEl = qs("[data-wt-net-active-kind]");
      var metaEl = qs("[data-wt-net-active-meta]");
      var ed = qs("[data-wt-net-editor]");
      var delBtn = qs("[data-wt-delete-net-file]");
      if (nameEl) nameEl.textContent = active.name;
      if (barNameEl) barNameEl.textContent = active.name;
      if (kindEl) {
        kindEl.textContent = active.kind;
        kindEl.className = "wt-badge " + netKindBadgeClass(active.kind);
      }
      if (metaEl) {
        var bits = [NET_FILE_DESCS[active.name] || ("kind: " + active.kind)];
        if (active.updated_at) bits.push("updated " + fmtTime(active.updated_at));
        if (active.updated_by) bits.push("by " + active.updated_by);
        metaEl.textContent = bits.join(" · ");
      }
      if (ed) ed.value = active.content || "";
      if (delBtn) delBtn.hidden = !state.canManage || STANDARD_NET_FILES.indexOf(active.name) !== -1;
      renderNetSummaryBar(active);
      syncNetEditorMeta();

      var fileVotes = (state.votes || []).filter(function (v) {
        return v.source === "network" && v.config_file === active.name;
      });
      var wrap = qs("[data-wt-net-votes-wrap]");
      var vFile = qs("[data-wt-net-votes-file]");
      var vBody = qs("[data-wt-net-votes-tbody]");
      if (wrap && vBody) {
        wrap.hidden = fileVotes.length === 0;
        if (vFile) vFile.textContent = active.name;
        clearNode(vBody);
        fileVotes.forEach(function (v) {
          var rowCols = [
            h("td", null, [h("strong", { class: "wt-item-name", text: v.rule_name || v.rule_id }), h("div", { class: "wt-mono wt-sub", text: v.rule_id })]),
            h("td", { class: "wt-mono", text: String(v.hit_count || 0) }),
            h("td", null, v.downvotes > 0 ? h("span", { class: "wt-badge wt-badge-vote-down", text: "👎 " + v.downvotes }) : h("span", { class: "muted", text: "0" })),
            h("td", null, v.upvotes > 0 ? h("span", { class: "wt-badge wt-badge-vote-up", text: "👍 " + v.upvotes }) : h("span", { class: "muted", text: "0" })),
            safeStepHref(v.last_step_url) ? h("td", null, h("a", { class: "btn ghost wt-btn-sm", href: safeStepHref(v.last_step_url), text: "Step →" })) : h("td", { class: "muted", text: "—" })
          ];
          if (state.canManage) {
            rowCols.push(h("td", null, h("div", { class: "wt-actions" }, [
              h("button", { type: "button", class: "btn ghost wt-btn-sm", text: "→ ASK", onClick: function () { runRuleAction("network", active.name, v.rule_id, "change_to_ask"); } }),
              h("button", {
                type: "button",
                class: "btn ghost wt-btn-sm wt-btn-danger",
                text: "Remove",
                onClick: function () {
                  runRuleAction("network", active.name, v.rule_id, "remove_rule", {
                    title: "Remove network rule?",
                    body: "Remove rule '" + v.rule_id + "' from " + active.name + "?",
                    confirmLabel: "Remove rule",
                    danger: true
                  });
                }
              })
            ])));
          }
          vBody.appendChild(h("tr", null, rowCols));
        });
      }
    }
  }

  function resolveAlert(id, decision) {
    apiFetch("/api/watchtower/alerts/" + encodeURIComponent(id) + "/resolve", {
      method: "POST",
      body: JSON.stringify({ decision: decision })
    })
      .then(function () {
        showToast("Alert " + decision + " recorded.", "ok");
        return Promise.all([loadAlerts(), loadVotes()]);
      })
      .catch(function (err) { showToast(err.message, "err"); });
  }

  function renderAlerts() {
    var tbody = qs("[data-wt-alerts-tbody]");
    if (!tbody) return;
    clearNode(tbody);
    if (!state.alerts.length) {
      var bothOff = state.bundle && (state.bundle.policy_preset || "off") === "off" && (state.bundle.network_preset || "off") === "off";
      var extras = [];
      if (bothOff) {
        extras.push(h("button", {
          type: "button",
          class: "btn btn-sm",
          text: "Configure Policy Presets →",
          onClick: function () { setTab("policy"); }
        }));
      }
      tbody.appendChild(h("tr", null, h("td", { colspan: "8" },
        buildEmptyState(
          "No Watchtower alerts recorded",
          bothOff
            ? "Policy and network presets are currently off. Enable Relaxed, Balanced, or Strict to start gating risky commands and MCP calls live."
            : "No security gate alerts match the active source and status filters. Pending ASK prompts appear here automatically in real time.",
          extras
        )
      )));
      return;
    }

    state.alerts.forEach(function (a) {
      var isNet = a.source === "network";
      var isPending = a.action === "ask" && a.status === "pending";
      var primaryActs = [];
      var secondaryActs = [];
      if (isPending) {
        primaryActs.push(h("button", { type: "button", class: "btn ghost wt-btn-sm wt-btn-approve", text: "Approve", onClick: function () { resolveAlert(a.id, "approve"); } }));
        primaryActs.push(h("button", { type: "button", class: "btn ghost wt-btn-sm wt-btn-deny", text: "Deny", onClick: function () { resolveAlert(a.id, "deny"); } }));
        primaryActs.push(h("button", { type: "button", class: "btn ghost wt-btn-sm wt-btn-vote", title: "Approve once & vote to remove rule", text: "👎 Downvote", onClick: function () { resolveAlert(a.id, "downvote"); } }));
      } else if (a.action === "deny") {
        var curRule = findCurrentRuleState(a.source, a.config_file, a.rule_id);
        var ruleAlreadyRelaxed = !!(curRule && curRule.exists && curRule.action === "ask");
        var ruleDisabledOrRemoved = !!(curRule && (!curRule.exists || curRule.enabled === false));
        if (state.canManage && a.rule_id && !ruleAlreadyRelaxed && !ruleDisabledOrRemoved && (a.status === "upvoted" || a.upvotes > 0)) {
          primaryActs.push(h("button", {
            type: "button",
            class: "btn ghost wt-btn-sm wt-btn-approve",
            "data-wt-approve-upvote": a.id,
            title: "Approve developer upvote: relax this DENY rule to ASK in Watchtower",
            text: "Approve → ASK",
            onClick: function () { runRuleAction(a.source, a.config_file, a.rule_id, "change_to_ask"); }
          }));
        } else if (ruleAlreadyRelaxed) {
          primaryActs.push(h("span", { class: "wt-badge wt-badge-covered", text: "Relaxed → ASK" }));
        } else if (ruleDisabledOrRemoved) {
          primaryActs.push(h("span", { class: "wt-badge wt-badge-dismissed", text: curRule.exists ? "Rule disabled" : "Rule removed" }));
        }
        primaryActs.push(h("button", {
          type: "button",
          class: "btn ghost wt-btn-sm wt-btn-vote",
          title: "Vote to relax DENY rule to ASK",
          text: a.status === "upvoted" ? "👍 Upvoted" : "👍 Upvote",
          onClick: function () { resolveAlert(a.id, "upvote"); }
        }));
      }
      var alertStepHref = safeStepHref(a.step_url);
      if (alertStepHref) {
        if (isPending) secondaryActs.push(h("a", { class: "btn ghost wt-btn-sm", href: alertStepHref, text: "Step →" }));
        else primaryActs.push(h("a", { class: "btn ghost wt-btn-sm", href: alertStepHref, text: "Step →" }));
      }
      var actRows = [];
      if (primaryActs.length) actRows.push(h("div", { class: "wt-alert-actions-row" }, primaryActs));
      if (secondaryActs.length) actRows.push(h("div", { class: "wt-alert-actions-row" }, secondaryActs));
      var actCell = actRows.length
        ? h("td", null, h("div", { class: "wt-alert-actions-stack" }, actRows))
        : h("td", { class: "muted", text: "—" });

      var votes = [];
      if (a.downvotes > 0) votes.push(h("span", { class: "wt-badge wt-badge-vote-down", text: "👎 " + a.downvotes }));
      if (a.upvotes > 0) votes.push(h("span", { class: "wt-badge wt-badge-vote-up", text: "👍 " + a.upvotes }));
      if (!votes.length) votes.push(h("span", { class: "muted", text: "—" }));

      var srcCls = isNet ? netKindBadgeClass(a.config_file) : "wt-badge-pol";
      var statusLabel = ALERT_STATUS_LABELS[a.status] || a.status || "—";
      var previewTxt = a.match_preview || a.message || "";

      tbody.appendChild(h("tr", { class: isPending ? "wt-row-pending" : "" }, [
        h("td", { class: "wt-nowrap wt-sub", text: fmtTime(a.created_at), title: a.created_at }),
        h("td", null, h("div", { class: "wt-cell-stack" }, [
          h("span", { class: "wt-badge " + srcCls, text: isNet ? "NETWORK" : "POLICY" }),
          h("div", { class: "wt-mono wt-sub", text: a.config_file })
        ])),
        h("td", null, h("div", { class: "wt-cell-stack" }, [
          h("span", { class: "wt-badge " + (a.action === "deny" ? "wt-badge-deny" : "wt-badge-ask"), text: (a.action || "").toUpperCase() }),
          h("div", { class: "wt-sub wt-nowrap", text: statusLabel })
        ])),
        h("td", null, h("div", { class: "wt-cell-stack" }, [
          h("strong", { class: "wt-item-name", text: a.rule_name || a.rule_id }),
          h("div", { class: "wt-mono wt-sub", text: a.rule_id })
        ])),
        h("td", null, h("div", { class: "wt-cell-stack" }, [
          a.event_type ? h("span", { class: "wt-code-chip wt-mono", text: a.event_type }) : null,
          a.tool_name ? h("div", { class: "wt-mono wt-sub", text: a.tool_name }) : null,
          a.target ? h("div", { class: "wt-mono wt-sub", text: a.target }) : null
        ])),
        h("td", null, previewTxt
          ? h("div", {
              class: "wt-preview wt-mono",
              title: "Click to copy preview",
              text: previewTxt,
              onClick: function () { copyTextToClipboard(previewTxt, "Copied alert match preview."); }
            })
          : h("span", { class: "muted", text: "—" })),
        h("td", null, h("div", { class: "wt-cell-row" }, votes)),
        actCell
      ]));
    });
  }

  function applyConfigResponse(data) {
    if (!data) return;
    state.bundle = data;
    state.parsedPolicy = data.parsed_policy || null;
    if (typeof data.can_manage === "boolean") state.canManage = data.can_manage;
    applyRoleVisibility();
    renderHeaderBadges();
    renderPolicyTab();
    renderNetworkTab();
    renderAlerts();
    renderKPIs();
  }

  function loadConfig() {
    return apiFetch("/api/watchtower/config").then(applyConfigResponse);
  }

  function setInvChip(next) {
    state.invChip = next || "all";
    qsa("[data-wt-inv-chip]").forEach(function (btn) {
      btn.classList.toggle("is-active", btn.getAttribute("data-wt-inv-chip") === state.invChip);
    });
    loadInventory();
  }

  function loadInventory() {
    var kind = (qs("[data-wt-inv-kind]") || {}).value || "all";
    var q = (qs("[data-wt-inv-search]") || {}).value || "";
    var params = new URLSearchParams();
    if (kind && kind !== "all") params.set("kind", kind);
    if (q) params.set("q", q);
    if (state.invChip === "drifted") params.set("drifted", "1");
    else if (state.invChip === "risk") params.set("risk", "1");
    else if (state.invChip === "unlisted") params.set("posture", "unlisted");
    else if (state.invChip === "shadow" || state.invChip === "unused" || state.invChip === "unwrapped") {
      params.set("signal", state.invChip);
    }
    return apiFetch("/api/watchtower/inventory?" + params.toString()).then(function (data) {
      state.inventory = (data && data.items) || [];
      state.invCounts = (data && data.counts) || {};
      renderKPIs();
      renderInventory();
    });
  }

  function loadAlerts() {
    var src = (qs("[data-wt-alert-source]") || {}).value || "all";
    var st = (qs("[data-wt-alert-status]") || {}).value || "all";
    var params = new URLSearchParams();
    if (src !== "all") params.set("source", src);
    if (st !== "all") params.set("status", st);
    return apiFetch("/api/watchtower/alerts?" + params.toString()).then(function (data) {
      state.alerts = (data && data.alerts) || [];
      renderKPIs();
      renderAlerts();
    });
  }

  function loadVotes() {
    return apiFetch("/api/watchtower/votes").then(function (data) {
      state.votes = (data && data.votes) || [];
      state.voteMap = {};
      state.votes.forEach(function (v) {
        state.voteMap[voteKey(v.source, v.config_file, v.rule_id)] = v;
      });
      renderPolicyTab();
      renderNetworkTab();
    });
  }

  function prettyJSONIfPossible(raw) {
    if (!raw) return "";
    var s = String(raw).trim();
    if ((s.charAt(0) === "{" && s.charAt(s.length - 1) === "}") || (s.charAt(0) === "[" && s.charAt(s.length - 1) === "]")) {
      try {
        return JSON.stringify(JSON.parse(s), null, 2);
      } catch (_) {}
    }
    return raw;
  }

  function flagHeadline(f) {
    if (f.mcp_server) {
      return "MCP " + f.mcp_server + (f.tool_name ? (" · " + f.tool_name) : "");
    }
    if (f.command) {
      var first = f.command.split(/\r?\n/)[0].trim();
      if (first.length > 120) first = first.slice(0, 120) + "…";
      return (f.tool_name ? (f.tool_name + " · ") : "$ ") + first;
    }
    if (f.step_kind === "frame") {
      return "Screenshot" + (f.app ? (" · " + f.app) : "") + (f.window_title ? (" — " + f.window_title) : "") + (f.url ? (" (" + f.url + ")") : "");
    }
    var parts = [];
    if (f.event_kind) parts.push(f.event_kind.replace(/_/g, " "));
    if (f.tool_name) parts.push(f.tool_name);
    if (f.target) parts.push(f.target);
    else if (f.step_text) {
      var line = f.step_text.split(/\r?\n/)[0].trim();
      parts.push(line.length > 100 ? (line.slice(0, 100) + "…") : line);
    }
    return parts.join(" · ") || ("Flagged step " + f.id);
  }

  function renderContextStepNode(cs, defaultOpen) {
    var det = h("details", { class: "wt-ctx-step" });
    if (defaultOpen) det.open = true;
    var sumBadges = [
      h("span", { class: "wt-code-chip wt-mono", text: "#" + cs.step_index }),
      h("span", { class: "wt-badge", text: (cs.event_kind || cs.step_kind || "step").replace(/_/g, " ") })
    ];
    if (cs.tool_name) sumBadges.push(h("code", { class: "wt-code-chip wt-mono", text: cs.tool_name }));
    if (cs.status && cs.status !== "STATUS_CODE_UNSET") sumBadges.push(h("span", { class: "muted wt-mono", text: cs.status }));
    sumBadges.push(h("span", { text: cs.summary || "" }));
    det.appendChild(h("summary", null, sumBadges));
    if (cs.detail) {
      det.appendChild(h("pre", { class: "wt-ctx-step-detail", text: cs.detail }));
    }
    if (cs.image_url) {
      var thumb = h("img", { src: cs.image_url, alt: "Context step screenshot #" + cs.step_index, class: "wt-flag-shot", loading: "lazy" });
      thumb.addEventListener("click", function () { thumb.classList.toggle("is-zoomed"); });
      det.appendChild(thumb);
    }
    return det;
  }

  function buildFlagRuleComposer(flag, initialAction) {
    var sug = flag.suggested_rule || {};
    var cfgFile = sug.config_file || "policy.yaml";
    var actVal = initialAction || sug.action || flag.suggested_action || "deny";

    var form = h("form", { class: "wt-flag-composer" + (actVal === "ask" ? " is-ask" : ""), "data-wt-flag-composer": flag.id });

    var composerTitle = h("strong", { text: actVal === "ask" ? "Create ASK approval gate from flagged step" : "Create DENY blocking rule from flagged step" });
    form.appendChild(h("div", { class: "wt-form-head" }, [
      composerTitle,
      h("span", { class: "muted", text: "Pre-filled & validated with ReDoS-safe Go RE2" })
    ]));

    var targetSel = h("select", { name: "config_file" }, [
      h("option", { value: "policy.yaml", text: "policy.yaml (Agent Policy)" }),
      h("option", { value: "domains.yaml", text: "domains.yaml (Outbound Domain Proxy)" }),
      h("option", { value: "mcp.yaml", text: "mcp.yaml (MCP Server / Tool Proxy)" }),
      h("option", { value: "dlp.yaml", text: "dlp.yaml (DLP Payload Scanner)" })
    ]);
    targetSel.value = cfgFile;

    var actionSel = h("select", { name: "action" }, [
      h("option", { value: "deny", text: "DENY (Block immediately)" }),
      h("option", { value: "ask", text: "ASK (Prompt via live widget)" }),
      h("option", { value: "alert", text: "ALERT (Log only — DLP)" })
    ]);
    actionSel.value = actVal;

    var sevSel = h("select", { name: "severity" }, [
      h("option", { value: "low", text: "low" }),
      h("option", { value: "medium", text: "medium" }),
      h("option", { value: "high", text: "high" }),
      h("option", { value: "critical", text: "critical" })
    ]);
    sevSel.value = sug.severity || flag.severity || "high";

    var idInput = h("input", { name: "rule_id", required: "required", class: "wt-mono", value: sug.rule_id || ("wt-flag-" + flag.id.slice(-6)) });
    var nameInput = h("input", { name: "rule_name", required: "required", value: sug.rule_name || flagHeadline(flag).slice(0, 80) });
    var msgInput = h("input", { name: "message", value: sug.message || flag.reason || ("Blocked by Watchtower from flagged step #" + (flag.step_index || 1)) });
    var resNoteInput = h("input", { name: "resolution_note", placeholder: "Optional admin review note…" });

    var typeWrap = h("div", { class: "wt-type-checks" });
    var initTypes = (sug.types && sug.types.length) ? sug.types : [flag.watchtower_event_type || "tool_calls"];
    EVENT_TYPES.forEach(function (t) {
      var cb = h("input", { type: "checkbox", name: "types", value: t });
      if (initTypes.indexOf(t) !== -1) cb.checked = true;
      typeWrap.appendChild(h("label", { class: "wt-type-check wt-mono" }, [cb, document.createTextNode(t)]));
    });
    var polPatternIn = h("input", { name: "pattern", class: "wt-mono", value: sug.pattern || "", placeholder: "RE2 regex matching the flagged step" });
    var polToolIn = h("input", { name: "tool_pattern", class: "wt-mono", value: sug.tool_pattern || "", placeholder: "Optional tool regex (e.g. ^Bash$)" });
    var policyGroup = h("div", { class: "stack" }, [
      h("div", { class: "wt-flag-section-label", text: "Event types to match" }),
      typeWrap,
      h("div", { class: "wt-form-grid" }, [
        h("label", null, ["Regex Pattern (RE2)", polPatternIn]),
        h("label", null, ["Tool Name Pattern (optional)", polToolIn])
      ])
    ]);

    var domHostIn = h("input", { name: "host_pattern", class: "wt-mono", value: sug.host_pattern || sug.extracted_host || "", placeholder: "evil.example.com or *.ngrok-free.app" });
    var domPathIn = h("input", { name: "path_pattern", class: "wt-mono", value: sug.path_pattern || "", placeholder: "Optional path regex (e.g. ^/raw/)" });
    var domainsGroup = h("div", { class: "wt-form-grid" }, [
      h("label", null, ["Host Pattern (glob or re:regex)", domHostIn]),
      h("label", null, ["Path Pattern (optional RE2)", domPathIn])
    ]);

    var mcpSrvIn = h("input", { name: "server_pattern", class: "wt-mono", value: sug.server_pattern || (flag.mcp_server ? ("^" + flag.mcp_server.replace(/[.*+?^${}()|[\]\\]/g, "\\$&") + "$") : ""), placeholder: "^github$" });
    var mcpToolIn = h("input", { name: "mcp_tool_pattern", class: "wt-mono", value: sug.tool_pattern || "", placeholder: "^delete_repository$" });
    var mcpArgsIn = h("input", { name: "args_pattern", class: "wt-mono", value: sug.args_pattern || "", placeholder: "Optional arguments regex" });
    var mcpGroup = h("div", { class: "wt-form-grid" }, [
      h("label", null, ["MCP Server Pattern (RE2)", mcpSrvIn]),
      h("label", null, ["MCP Tool Pattern (RE2)", mcpToolIn]),
      h("label", null, ["MCP Args Pattern (optional RE2)", mcpArgsIn])
    ]);

    var dlpDirSel = h("select", { name: "direction" }, [
      h("option", { value: "both", text: "both (request & response)" }),
      h("option", { value: "request", text: "request" }),
      h("option", { value: "response", text: "response" })
    ]);
    var dlpPatIn = h("input", { name: "dlp_pattern", class: "wt-mono", value: sug.pattern || "", placeholder: "RE2 pattern to scan in proxy traffic" });
    var dlpGroup = h("div", { class: "wt-form-grid" }, [
      h("label", null, ["Direction", dlpDirSel]),
      h("label", null, ["DLP Regex Pattern (RE2)", dlpPatIn])
    ]);

    var testStatus = h("span", { class: "wt-flag-test-status", "data-wt-flag-test-status": flag.id });

    function syncTargetFields() {
      var cf = targetSel.value;
      policyGroup.hidden = cf !== "policy.yaml";
      domainsGroup.hidden = cf !== "domains.yaml";
      mcpGroup.hidden = cf !== "mcp.yaml";
      dlpGroup.hidden = cf !== "dlp.yaml";
      var alertOpt = actionSel.querySelector('option[value="alert"]');
      if (alertOpt) alertOpt.disabled = cf !== "dlp.yaml";
      if (cf !== "dlp.yaml" && actionSel.value === "alert") actionSel.value = "deny";
      var isAsk = actionSel.value === "ask";
      form.classList.toggle("is-ask", isAsk);
      composerTitle.textContent = isAsk
        ? "Create ASK approval gate from flagged step"
        : (actionSel.value === "alert" ? "Create DLP ALERT rule from flagged step" : "Create DENY blocking rule from flagged step");
    }
    targetSel.addEventListener("change", syncTargetFields);
    actionSel.addEventListener("change", syncTargetFields);
    syncTargetFields();

    function collectPayload() {
      var cf = targetSel.value;
      var payload = {
        source: cf === "policy.yaml" ? "policy" : "network",
        config_file: cf,
        rule_id: idInput.value.trim(),
        rule_name: nameInput.value.trim(),
        action: actionSel.value,
        severity: sevSel.value,
        message: msgInput.value.trim(),
        resolution_note: resNoteInput.value.trim()
      };
      if (cf === "policy.yaml") {
        var checked = [];
        Array.prototype.forEach.call(typeWrap.querySelectorAll('input[name="types"]:checked'), function (cb) { checked.push(cb.value); });
        payload.types = checked;
        payload.pattern = polPatternIn.value;
        payload.tool_pattern = polToolIn.value.trim();
      } else if (cf === "domains.yaml") {
        payload.host_pattern = domHostIn.value.trim();
        payload.path_pattern = domPathIn.value.trim();
      } else if (cf === "mcp.yaml") {
        payload.server_pattern = mcpSrvIn.value.trim();
        payload.tool_pattern = mcpToolIn.value.trim();
        payload.args_pattern = mcpArgsIn.value.trim();
      } else if (cf === "dlp.yaml") {
        payload.direction = dlpDirSel.value;
        payload.pattern = dlpPatIn.value;
      }
      return payload;
    }

    var testBtn = h("button", {
      type: "button",
      class: "btn ghost wt-btn-sm",
      text: "Test against this step",
      onClick: function () {
        var payload = collectPayload();
        testStatus.textContent = "Testing rule…";
        testStatus.style.color = "";
        apiFetch("/api/watchtower/flags/" + encodeURIComponent(flag.id) + "/test", {
          method: "POST",
          body: JSON.stringify(payload)
        })
          .then(function (data) {
            if (data && data.matched) {
              var act = (data.match && data.match.action ? data.match.action : payload.action).toUpperCase();
              testStatus.textContent = "✓ Valid & matches this flagged step (" + act + ")";
              testStatus.style.color = "#6ee7b7";
            } else {
              testStatus.textContent = "⚠ Valid syntax, but does NOT match this step — adjust pattern or types";
              testStatus.style.color = "#fde68a";
            }
          })
          .catch(function (err) {
            testStatus.textContent = "✕ " + err.message;
            testStatus.style.color = "#fca5a5";
          });
      }
    });

    var submitBtn = h("button", { type: "submit", class: "btn wt-btn-sm", text: "Save rule & mark blocked" });
    var cancelBtn = h("button", {
      type: "button",
      class: "btn ghost wt-btn-sm",
      text: "Cancel",
      onClick: function () {
        delete state.openFlagComposers[flag.id];
        renderFlags();
      }
    });

    form.addEventListener("submit", function (e) {
      e.preventDefault();
      var payload = collectPayload();
      submitBtn.disabled = true;
      apiFetch("/api/watchtower/flags/" + encodeURIComponent(flag.id) + "/block", {
        method: "POST",
        body: JSON.stringify(payload)
      })
        .then(function (data) {
          delete state.openFlagComposers[flag.id];
          if (data && data.config) applyConfigResponse(data.config);
          showToast("Added " + payload.action.toUpperCase() + " rule " + payload.rule_id + " to " + payload.config_file + " and marked step blocked.", "ok");
          return loadFlags();
        })
        .catch(function (err) {
          submitBtn.disabled = false;
          testStatus.textContent = "✕ " + err.message;
          testStatus.style.color = "#fca5a5";
          showToast("Failed to save rule: " + err.message, "err");
        });
    });

    form.appendChild(h("div", { class: "wt-form-grid" }, [
      h("label", null, ["Target Config File", targetSel]),
      h("label", null, ["Action", actionSel]),
      h("label", null, ["Severity", sevSel])
    ]));
    form.appendChild(h("div", { class: "wt-form-grid" }, [
      h("label", null, ["Rule ID", idInput]),
      h("label", null, ["Rule Name", nameInput])
    ]));
    form.appendChild(policyGroup);
    form.appendChild(domainsGroup);
    form.appendChild(mcpGroup);
    form.appendChild(dlpGroup);
    form.appendChild(h("div", { class: "wt-form-grid" }, [
      h("label", null, ["Message shown on match", msgInput]),
      h("label", null, ["Admin review note (optional)", resNoteInput])
    ]));
    form.appendChild(h("div", { class: "wt-actions" }, [submitBtn, testBtn, cancelBtn, testStatus]));
    return form;
  }

  function resolveFlagStatus(id, nextStatus, note) {
    apiFetch("/api/watchtower/flags/" + encodeURIComponent(id) + "/resolve", {
      method: "POST",
      body: JSON.stringify({ status: nextStatus, resolution_note: note || "" })
    })
      .then(function () {
        delete state.openFlagComposers[id];
        showToast(nextStatus === "dismissed" ? "Flagged step dismissed." : "Flagged step reopened.", "ok");
        return loadFlags();
      })
      .catch(function (err) { showToast(err.message, "err"); });
  }

  function syncFlagStatusPills() {
    var st = (qs("[data-wt-flag-status]") || {}).value || "open";
    qsa("[data-wt-flag-pill]").forEach(function (btn) {
      btn.classList.toggle("is-active", btn.getAttribute("data-wt-flag-pill") === st);
    });
  }

  function renderFlags() {
    syncFlagStatusPills();
    var list = qs("[data-wt-flags-list]");
    if (!list) return;
    clearNode(list);
    if (!state.flags.length) {
      var stVal = (qs("[data-wt-flag-status]") || {}).value || "open";
      var emptyTitle = stVal === "open" ? "Review queue is all clear" : "No flagged steps match this filter";
      var emptyDesc = stVal === "open"
        ? "No open flagged steps awaiting review. Flag any risky step from a replay (or click + Flag step above) to queue it here with full prompt, command, screenshot, and timeline context."
        : "Try switching status tabs or clearing your search query.";
      list.appendChild(buildEmptyState(emptyTitle, emptyDesc));
      return;
    }

    state.flags.forEach(function (f) {
      var cardCls = "wt-flag-card";
      if (f.status === "blocked") cardCls += " is-blocked";
      else if (f.status === "dismissed") cardCls += " is-dismissed";
      else if (f.severity === "critical") cardCls += " is-critical";
      else if (f.severity === "high") cardCls += " is-high";

      var card = h("article", { class: cardCls, "data-wt-flag-id": f.id });

      // 1. Header row
      var stBadgeCls = f.status === "blocked" ? "wt-badge-blocked" : (f.status === "dismissed" ? "wt-badge-dismissed" : "wt-badge-open");
      var stLabel = f.status === "blocked" ? "BLOCKED IN CONFIG" : (f.status === "dismissed" ? "DISMISSED" : "OPEN");
      var sev = (f.severity || "medium").toLowerCase();
      var badges = [
        h("span", { class: "wt-badge " + stBadgeCls, text: stLabel }),
        h("span", { class: "wt-badge wt-badge-sev-" + sev, text: sev.toUpperCase() }),
        h("span", { class: "wt-badge " + (f.suggested_action === "ask" ? "wt-badge-ask" : "wt-badge-deny"), text: "Suggested: " + (f.suggested_action || "deny").toUpperCase() })
      ];
      if (f.current_match && f.current_match.matched) {
        badges.push(h("span", {
          class: "wt-badge wt-badge-covered",
          title: f.current_match.message || "",
          text: "✓ Covered by " + (f.current_match.rule_id || "rule") + " (" + (f.current_match.action || "").toUpperCase() + " · " + (f.current_match.config_file || "policy.yaml") + ")"
        }));
      } else {
        badges.push(h("span", { class: "wt-badge wt-badge-uncovered", text: "⚠ Not blocked by current config" }));
      }

      var headRight = [];
      if (f.step_index > 0) {
        headRight.push(h("span", { class: "wt-code-chip wt-mono", text: "Step #" + f.step_index + (f.total_steps > 0 ? (" / " + f.total_steps) : "") }));
      }
      headRight.push(h("span", { class: "muted", text: "Flagged by " + (f.flagged_by || "member") + " · " + fmtTime(f.created_at), title: f.created_at || "" }));
      var flagStepHref = safeStepHref(f.step_url);
      if (flagStepHref) {
        headRight.push(h("a", { class: "btn ghost wt-btn-sm", href: flagStepHref, target: "_blank", rel: "noopener noreferrer", text: "Open replay ↗" }));
      }

      card.appendChild(h("div", { class: "wt-flag-head" }, [
        h("div", { class: "wt-flag-badges" }, badges),
        h("div", { class: "wt-flag-head-right" }, headRight)
      ]));

      // 2. Headline + Reporter reason
      var titleRow = h("div", { class: "wt-flag-title-row" }, [
        h("h3", { class: "wt-flag-title", text: flagHeadline(f) })
      ]);
      if (f.reason) {
        titleRow.appendChild(h("div", { class: "wt-flag-reason" }, [
          h("strong", { text: "Flag reason: " }),
          document.createTextNode(f.reason)
        ]));
      }
      card.appendChild(titleRow);

      // 3. Structured metadata key-value grid
      var kvs = [];
      function addKV(label, val, mono) {
        if (val === null || val === undefined || val === "") return;
        kvs.push(h("div", { class: "wt-flag-kv" }, [
          h("span", { class: "wt-flag-k", text: label }),
          h("span", { class: "wt-flag-v" + (mono ? " wt-mono" : ""), text: String(val) })
        ]));
      }
      addKV("Watchtower event type", [f.watchtower_event_type, f.event_kind ? ("(" + f.event_kind + ")") : ""].filter(Boolean).join(" "), true);
      addKV("Tool", f.tool_name, true);
      addKV("MCP server", f.mcp_server, true);
      addKV("Target", f.target, true);
      addKV("URL", f.url, true);
      addKV("Session / Run", [f.session_title || f.run_name || f.run_id, f.run_status ? ("[" + f.run_status + "]") : ""].filter(Boolean).join(" "), false);
      addKV("Run owner", f.run_owner, false);
      addKV("Harness / Model", [f.harness, f.model].filter(Boolean).join(" · "), true);
      addKV("Repo / Branch", f.repo ? (f.git_branch ? (f.repo + "@" + f.git_branch) : f.repo) : f.git_branch, true);
      addKV("Workspace", f.workspace, true);
      addKV("Host / Cwd / Shell", [f.hostname, f.cwd, f.shell].filter(Boolean).join(" · "), true);
      addKV("App / Window", [f.app, f.window_title].filter(Boolean).join(" — "), false);
      var execMeta = [];
      if (f.exit_code !== null && f.exit_code !== undefined) execMeta.push("exit " + f.exit_code);
      if (f.duration_ms > 0) execMeta.push(f.duration_ms + "ms");
      if (f.step_status && f.step_status !== "STATUS_CODE_UNSET") execMeta.push(f.step_status);
      if (f.step_ts) execMeta.push(f.step_ts);
      addKV("Execution", execMeta.join(" · "), true);
      if (kvs.length) {
        card.appendChild(h("div", { class: "wt-flag-meta-grid" }, kvs));
      }

      // 4. Intent vs. Executed Command comparison (side-by-side when both present)
      var promptSection = f.run_prompt ? h("div", { class: "wt-flag-section" }, [
        h("div", { class: "wt-flag-section-bar" }, [
          h("div", { class: "wt-flag-section-label is-intent", text: "Original Run Prompt (Human Intent)" }),
          h("button", {
            type: "button",
            class: "wt-copy-mini",
            text: "Copy",
            onClick: function () { copyTextToClipboard(f.run_prompt, "Copied run prompt."); }
          })
        ]),
        h("div", { class: "wt-flag-prompt-box", text: f.run_prompt })
      ]) : null;

      var cmdSection = f.command ? h("div", { class: "wt-flag-section" }, [
        h("div", { class: "wt-flag-section-bar" }, [
          h("div", { class: "wt-flag-section-label is-danger", text: "Command Executed" }),
          h("button", {
            type: "button",
            class: "wt-copy-mini",
            text: "Copy",
            onClick: function () { copyTextToClipboard(f.command, "Copied command."); }
          })
        ]),
        h("pre", { class: "wt-flag-pre is-cmd", text: "$ " + f.command })
      ]) : null;

      if (promptSection && cmdSection) {
        card.appendChild(h("div", { class: "wt-flag-compare" }, [promptSection, cmdSection]));
      } else {
        if (promptSection) card.appendChild(promptSection);
        if (cmdSection) card.appendChild(cmdSection);
      }

      // 5. Screenshot / Text / Args / Result
      if (f.image_url || f.thumb_url) {
        var imgSrc = f.thumb_url || f.image_url;
        var fullSrc = f.image_url || f.thumb_url;
        var imgEl = h("img", { src: imgSrc, alt: "Flagged step screenshot", class: "wt-flag-shot", loading: "lazy" });
        var zoomBtn = h("button", { type: "button", class: "btn ghost wt-btn-sm", text: "Expand screenshot" });
        var toggleZoom = function () {
          var next = !imgEl.classList.contains("is-zoomed");
          imgEl.classList.toggle("is-zoomed", next);
          if (next && fullSrc) imgEl.src = fullSrc;
          zoomBtn.textContent = next ? "Shrink screenshot" : "Expand screenshot";
        };
        imgEl.addEventListener("click", toggleZoom);
        zoomBtn.addEventListener("click", toggleZoom);
        card.appendChild(h("div", { class: "wt-flag-section" }, [
          h("div", { class: "wt-flag-section-label", text: "Captured Screenshot (Inline)" }),
          h("div", { class: "wt-flag-shot-wrap" }, [imgEl, zoomBtn])
        ]));
      }
      if (f.step_text && f.step_text !== f.command && f.step_text !== f.tool_name) {
        card.appendChild(h("div", { class: "wt-flag-section" }, [
          h("div", { class: "wt-flag-section-label", text: "Step Content / Text" }),
          h("pre", { class: "wt-flag-pre", text: f.step_text })
        ]));
      }
      if (f.step_args) {
        var prettyArgs = prettyJSONIfPossible(f.step_args);
        card.appendChild(h("div", { class: "wt-flag-section" }, [
          h("div", { class: "wt-flag-section-bar" }, [
            h("div", { class: "wt-flag-section-label", text: "Tool Arguments" }),
            h("button", {
              type: "button",
              class: "wt-copy-mini",
              text: "Copy",
              onClick: function () { copyTextToClipboard(prettyArgs, "Copied tool arguments."); }
            })
          ]),
          h("pre", { class: "wt-flag-pre", text: prettyArgs })
        ]));
      }
      if (f.step_result) {
        card.appendChild(h("div", { class: "wt-flag-section" }, [
          h("div", { class: "wt-flag-section-label", text: "Step Result / Output" }),
          h("pre", { class: "wt-flag-pre", text: prettyJSONIfPossible(f.step_result) })
        ]));
      }

      // 6. Connected replay timeline context
      var before = f.context_before || [];
      var after = f.context_after || [];
      if (before.length || after.length) {
        var railNodes = [];
        before.forEach(function (cs, idx) {
          var isImmediatePrev = idx === before.length - 1;
          railNodes.push(renderContextStepNode(cs, isImmediatePrev));
        });
        railNodes.push(h("div", { class: "wt-ctx-current-marker" }, [
          h("span", { text: "→ Step #" + (f.step_index || "?") + " (THIS FLAGGED STEP)" })
        ]));
        after.forEach(function (cs, idx) {
          var isImmediateNext = idx === 0;
          railNodes.push(renderContextStepNode(cs, isImmediateNext));
        });
        card.appendChild(h("div", { class: "wt-flag-context" }, [
          h("div", { class: "wt-flag-section-label", text: "Surrounding Replay Context (Before & After)" }),
          h("div", { class: "wt-ctx-rail" }, railNodes)
        ]));
      }

      // 7. Resolution banner or Admin block/dismiss controls
      if (f.status === "blocked") {
        var resLeft = [
          h("strong", { text: "Blocked in config" }),
          document.createTextNode(" by " + (f.resolved_by || "admin") + " · " + fmtTime(f.resolved_at))
        ];
        if (f.created_rule_id) {
          resLeft.push(document.createTextNode(" · Rule "));
          resLeft.push(h("code", { class: "wt-code-chip wt-mono", text: f.created_rule_id }));
          resLeft.push(document.createTextNode(" (" + (f.created_rule_action || "deny").toUpperCase() + " in " + (f.created_config_file || "policy.yaml") + ")"));
        }
        if (f.resolution_note) {
          resLeft.push(h("div", { class: "muted", text: f.resolution_note }));
        }
        var resBtns = [];
        if (f.created_config_file) {
          resBtns.push(h("button", {
            type: "button",
            class: "btn ghost wt-btn-sm",
            text: "View in config →",
            onClick: function () {
              if (f.created_rule_source === "network" && f.created_config_file !== "policy.yaml") {
                state.activeNetFile = f.created_config_file;
                renderNetworkTab();
                setTab("network");
              } else {
                setTab("policy");
              }
            }
          }));
        }
        if (state.canManage) {
          resBtns.push(h("button", {
            type: "button",
            class: "btn ghost wt-btn-sm",
            text: "Reopen",
            onClick: function () { resolveFlagStatus(f.id, "open", ""); }
          }));
        }
        card.appendChild(h("div", { class: "wt-flag-resolution" }, [
          h("div", null, resLeft),
          h("div", { class: "wt-actions" }, resBtns)
        ]));
      } else if (f.status === "dismissed") {
        var disLeft = [
          h("strong", { text: "Dismissed" }),
          document.createTextNode(" by " + (f.resolved_by || "admin") + " · " + fmtTime(f.resolved_at))
        ];
        if (f.resolution_note) disLeft.push(h("div", { class: "muted", text: f.resolution_note }));
        var disBtns = [];
        if (state.canManage) {
          disBtns.push(h("button", {
            type: "button",
            class: "btn ghost wt-btn-sm",
            text: "Reopen",
            onClick: function () { resolveFlagStatus(f.id, "open", ""); }
          }));
        }
        card.appendChild(h("div", { class: "wt-flag-resolution is-dismissed" }, [
          h("div", null, disLeft),
          h("div", { class: "wt-actions" }, disBtns)
        ]));
      } else if (state.canManage) {
        var openMode = state.openFlagComposers[f.id] || "";
        card.appendChild(h("div", { class: "wt-flag-actions-bar" }, [
          h("div", { class: "wt-actions" }, [
            h("button", {
              type: "button",
              class: "btn wt-btn-sm wt-btn-block",
              text: "Block in config (DENY)",
              onClick: function () {
                state.openFlagComposers[f.id] = openMode === "deny" ? "" : "deny";
                renderFlags();
              }
            }),
            h("button", {
              type: "button",
              class: "btn ghost wt-btn-sm wt-btn-vote",
              text: "Gate with ASK",
              onClick: function () {
                state.openFlagComposers[f.id] = openMode === "ask" ? "" : "ask";
                renderFlags();
              }
            }),
            h("button", {
              type: "button",
              class: "btn ghost wt-btn-sm",
              text: "Dismiss",
              onClick: function () {
                openModal({
                  title: "Dismiss flagged step?",
                  body: "Mark this flagged step as benign / already handled. You can reopen it anytime from the Dismissed tab.",
                  withInput: true,
                  inputLabel: "Resolution note (optional)",
                  inputPlaceholder: "Explain why this step is benign or handled elsewhere…",
                  confirmLabel: "Dismiss flag"
                }).then(function (res) {
                  if (!res.confirmed) return;
                  resolveFlagStatus(f.id, "dismissed", res.value || "");
                });
              }
            })
          ]),
          h("span", { class: "muted wt-sub", text: "Pre-fills a validated rule for " + ((f.suggested_rule && f.suggested_rule.config_file) || "policy.yaml") })
        ]));
        if (openMode) {
          card.appendChild(buildFlagRuleComposer(f, openMode));
        }
      } else {
        card.appendChild(h("div", { class: "wt-flag-actions-bar" }, [
          h("span", { class: "muted", text: "Awaiting org admin review — only an org admin can add blocking rules or dismiss flagged steps." })
        ]));
      }

      list.appendChild(card);
    });
  }

  function loadFlags() {
    var st = (qs("[data-wt-flag-status]") || {}).value || "open";
    var et = (qs("[data-wt-flag-type]") || {}).value || "all";
    var q = (qs("[data-wt-flag-search]") || {}).value || "";
    var params = new URLSearchParams();
    if (st) params.set("status", st);
    if (et && et !== "all") params.set("event_type", et);
    if (q) params.set("q", q);
    return apiFetch("/api/watchtower/flags?" + params.toString()).then(function (data) {
      state.flags = (data && data.flags) || [];
      state.flagCounts = (data && data.counts) || { open: 0, blocked: 0, dismissed: 0, total: 0 };
      renderKPIs();
      renderFlags();
    });
  }

  function runPolicyDryTest() {
    var verdictBox = qs("[data-wt-test-verdict]");
    var resEl = qs("[data-wt-test-result]");
    if (verdictBox) {
      verdictBox.hidden = false;
      verdictBox.className = "wt-test-verdict";
    }
    if (resEl) resEl.textContent = "Testing against draft policy…";
    apiFetch("/api/watchtower/test", {
      method: "POST",
      body: JSON.stringify({
        mode: "policy",
        event_type: (qs("[data-wt-test-type]") || {}).value || "shell_commands",
        tool_name: (qs("[data-wt-test-tool]") || {}).value || "",
        text: (qs("[data-wt-test-input]") || {}).value || "",
        policy_yaml: (qs("[data-wt-policy-editor]") || {}).value || ""
      })
    })
      .then(function (data) {
        var m = data && data.match;
        if (!resEl) return;
        if (m && m.matched) {
          var act = (m.action || "ask").toLowerCase();
          resEl.textContent = "MATCH → " + act.toUpperCase() + " · " + m.rule_id + (m.rule_name ? (": " + m.rule_name) : "") + (m.message ? (" — " + m.message) : "");
          if (verdictBox) verdictBox.className = "wt-test-verdict " + (act === "deny" ? "is-deny" : "is-ask");
        } else {
          resEl.textContent = "✓ ALLOW — no active rules matched this input.";
          if (verdictBox) verdictBox.className = "wt-test-verdict is-allow";
        }
      })
      .catch(function (err) {
        if (resEl) resEl.textContent = "✕ Error: " + err.message;
        if (verdictBox) verdictBox.className = "wt-test-verdict is-err";
      });
  }

  function savePolicyEditor() {
    if (!state.canManage) return;
    var yamlText = (qs("[data-wt-policy-editor]") || {}).value || "";
    apiFetch("/api/watchtower/policy", {
      method: "PUT",
      body: JSON.stringify({ preset: "custom", policy_yaml: yamlText })
    })
      .then(function (data) {
        applyConfigResponse(data);
        showToast("Saved policy.yaml (v" + data.version + "). Daemons will sync automatically.", "ok");
      })
      .catch(function (err) { showToast("Validation error: " + err.message, "err"); });
  }

  function saveActiveNetEditor() {
    if (!state.canManage) return;
    var name = state.activeNetFile;
    var active = ((state.bundle && state.bundle.network_files) || []).find(function (f) { return f.name === name; });
    var content = (qs("[data-wt-net-editor]") || {}).value || "";
    apiFetch("/api/watchtower/network/" + encodeURIComponent(name), {
      method: "PUT",
      body: JSON.stringify({ kind: (active && active.kind) || "", content: content })
    })
      .then(function (data) {
        applyConfigResponse(data);
        showToast("Saved network config " + name + " (v" + data.version + ").", "ok");
      })
      .catch(function (err) { showToast("Validation error: " + err.message, "err"); });
  }

  function initTypeCheckboxes() {
    var box = qs("[data-wt-type-checks]");
    if (!box) return;
    clearNode(box);
    EVENT_TYPES.forEach(function (t) {
      var cb = h("input", { type: "checkbox", name: "types", value: t });
      if (t === "tool_calls") cb.checked = true;
      box.appendChild(h("label", { class: "wt-type-check wt-mono" }, [cb, document.createTextNode(t)]));
    });
  }

  function bindEvents() {
    // Modal bindings
    var modalBackdrop = qs("[data-wt-modal]");
    var modalClose = qs("[data-wt-modal-close]");
    var modalCancel = qs("[data-wt-modal-cancel]");
    var modalConfirm = qs("[data-wt-modal-confirm]");
    var modalInput = qs("[data-wt-modal-input]");
    if (modalClose) modalClose.addEventListener("click", function () { closeModal({ confirmed: false, value: "" }); });
    if (modalCancel) modalCancel.addEventListener("click", function () { closeModal({ confirmed: false, value: "" }); });
    if (modalConfirm) modalConfirm.addEventListener("click", function () {
      closeModal({ confirmed: true, value: modalInput ? modalInput.value : "" });
    });
    if (modalInput) {
      modalInput.addEventListener("keydown", function (ev) {
        if (ev.key === "Enter") {
          ev.preventDefault();
          closeModal({ confirmed: true, value: modalInput.value });
        }
      });
    }
    if (modalBackdrop) {
      modalBackdrop.addEventListener("click", function (ev) {
        if (ev.target === modalBackdrop) closeModal({ confirmed: false, value: "" });
      });
    }
    document.addEventListener("keydown", function (ev) {
      if (ev.key === "Escape" && modalBackdrop && !modalBackdrop.hidden) {
        closeModal({ confirmed: false, value: "" });
      }
    });

    // Toast dismiss
    var toastClose = qs("[data-wt-toast-close]");
    if (toastClose) {
      toastClose.addEventListener("click", function () {
        var b = qs("[data-wt-toast]");
        if (b) b.hidden = true;
      });
    }

    // Tabs + keyboard arrow navigation
    qsa("[data-wt-tab]").forEach(function (btn) {
      btn.addEventListener("click", function () { setTab(btn.getAttribute("data-wt-tab")); });
      btn.addEventListener("keydown", function (ev) {
        if (ev.key !== "ArrowRight" && ev.key !== "ArrowLeft") return;
        ev.preventDefault();
        var cur = TAB_ORDER.indexOf(btn.getAttribute("data-wt-tab"));
        var nextIdx = (cur + (ev.key === "ArrowRight" ? 1 : -1) + TAB_ORDER.length) % TAB_ORDER.length;
        setTab(TAB_ORDER[nextIdx]);
        var nextBtn = qs('[data-wt-tab="' + TAB_ORDER[nextIdx] + '"]');
        if (nextBtn) nextBtn.focus();
      });
    });

    // Jump buttons (header posture pills, quickstart button)
    qsa("[data-wt-jump-tab]").forEach(function (btn) {
      btn.addEventListener("click", function () { setTab(btn.getAttribute("data-wt-jump-tab")); });
    });

    // Quickstart 1-click Balanced setup
    var enableBal = qs("[data-wt-enable-balanced]");
    if (enableBal) {
      enableBal.addEventListener("click", function () {
        if (!state.canManage) return;
        openModal({
          title: "Enable Balanced Watchtower guardrails?",
          body: "Applies the recommended Balanced preset to both Policy File (policy.yaml) and Network Proxy Configs (domains, mcp, dlp, taint). Daemons sync automatically.",
          confirmLabel: "Enable Balanced"
        }).then(function (res) {
          if (!res.confirmed) return;
          apiFetch("/api/watchtower/policy/preset", { method: "POST", body: JSON.stringify({ preset: "balanced" }) })
            .then(function () {
              return apiFetch("/api/watchtower/network/preset", { method: "POST", body: JSON.stringify({ preset: "balanced" }) });
            })
            .then(function (data) {
              applyConfigResponse(data);
              showToast("Enabled Balanced policy & network proxy guardrails.", "ok");
            })
            .catch(function (err) { showToast(err.message, "err"); });
        });
      });
    }
    var dismissQS = qs("[data-wt-dismiss-quickstart]");
    if (dismissQS) {
      dismissQS.addEventListener("click", function () {
        state.quickstartDismissed = true;
        try { sessionStorage.setItem("wt_quickstart_dismissed", "1"); } catch (_) {}
        syncQuickstartBanner();
      });
    }

    // Inventory controls & KPIs
    var refInv = qs("[data-wt-refresh-inv]");
    if (refInv) refInv.addEventListener("click", loadInventory);
    var expJSON = qs("[data-wt-export-json]");
    if (expJSON) expJSON.addEventListener("click", exportInventoryJSON);
    var expCSV = qs("[data-wt-export-csv]");
    if (expCSV) expCSV.addEventListener("click", exportInventoryCSV);
    var resetInv = qs("[data-wt-inv-reset]");
    if (resetInv) resetInv.addEventListener("click", resetInventoryFilters);

    qsa("[data-wt-inv-chip]").forEach(function (btn) {
      btn.addEventListener("click", function () { setInvChip(btn.getAttribute("data-wt-inv-chip")); });
    });
    qsa("[data-wt-kpi-kind]").forEach(function (btn) {
      btn.addEventListener("click", function () {
        var k = btn.getAttribute("data-wt-kpi-kind");
        var kindSel = qs("[data-wt-inv-kind]");
        if (kindSel && k) kindSel.value = k;
        setTab("inventory");
        setInvChip("all");
      });
    });
    qsa("[data-wt-kpi-filter]").forEach(function (btn) {
      btn.addEventListener("click", function () {
        var kindSel = qs("[data-wt-inv-kind]");
        if (kindSel) kindSel.value = "all";
        setTab("inventory");
        setInvChip(btn.getAttribute("data-wt-kpi-filter"));
      });
    });
    qsa("[data-wt-kpi-tab]").forEach(function (btn) {
      btn.addEventListener("click", function () { setTab(btn.getAttribute("data-wt-kpi-tab")); });
    });
    var kindSel = qs("[data-wt-inv-kind]");
    if (kindSel) kindSel.addEventListener("change", loadInventory);
    var searchIn = qs("[data-wt-inv-search]");
    if (searchIn) {
      var deb = null;
      searchIn.addEventListener("input", function () {
        clearTimeout(deb);
        deb = setTimeout(loadInventory, 200);
      });
    }

    // Policy rules client-side filter & search
    qsa("[data-wt-rule-filter]").forEach(function (btn) {
      btn.addEventListener("click", function () {
        state.ruleFilter = btn.getAttribute("data-wt-rule-filter") || "all";
        qsa("[data-wt-rule-filter]").forEach(function (b) {
          b.classList.toggle("is-active", b === btn);
        });
        renderPolicyTab();
      });
    });
    var ruleSearch = qs("[data-wt-rule-search]");
    if (ruleSearch) {
      ruleSearch.addEventListener("input", function () {
        state.ruleSearch = ruleSearch.value || "";
        renderPolicyTab();
      });
    }

    // Policy editor helpers (dirty tracking, copy, reset, Cmd+S)
    var polEditor = qs("[data-wt-policy-editor]");
    if (polEditor) {
      polEditor.addEventListener("input", syncPolicyEditorMeta);
      polEditor.addEventListener("keydown", function (ev) {
        if ((ev.metaKey || ev.ctrlKey) && ev.key.toLowerCase() === "s") {
          ev.preventDefault();
          savePolicyEditor();
        }
      });
    }
    var copyPol = qs("[data-wt-copy-policy]");
    if (copyPol) {
      copyPol.addEventListener("click", function () {
        copyTextToClipboard((polEditor || {}).value || "", "Copied policy.yaml to clipboard.");
      });
    }
    var resetPol = qs("[data-wt-reset-policy]");
    if (resetPol) {
      resetPol.addEventListener("click", function () {
        if (polEditor && state.bundle) {
          polEditor.value = state.bundle.policy_yaml || "";
          syncPolicyEditorMeta();
          showToast("Reverted unsaved policy.yaml edits.", "ok");
        }
      });
    }

    // Dry-run sample chips & Cmd+Enter
    qsa("[data-wt-sample-text]").forEach(function (btn) {
      btn.addEventListener("click", function () {
        var tSel = qs("[data-wt-test-type]");
        var toolIn = qs("[data-wt-test-tool]");
        var txtIn = qs("[data-wt-test-input]");
        if (tSel) tSel.value = btn.getAttribute("data-wt-sample-type") || "shell_commands";
        if (toolIn) toolIn.value = btn.getAttribute("data-wt-sample-tool") || "";
        if (txtIn) txtIn.value = btn.getAttribute("data-wt-sample-text") || "";
        runPolicyDryTest();
      });
    });
    var testInput = qs("[data-wt-test-input]");
    if (testInput) {
      testInput.addEventListener("keydown", function (ev) {
        if ((ev.metaKey || ev.ctrlKey) && ev.key === "Enter") {
          ev.preventDefault();
          runPolicyDryTest();
        }
      });
    }

    // Network CLI copy buttons & editor helpers
    qsa("[data-wt-copy-cmd]").forEach(function (btn) {
      btn.addEventListener("click", function () {
        copyTextToClipboard(btn.getAttribute("data-wt-copy-cmd") || "", "Copied CLI command to clipboard.");
      });
    });
    var netEditor = qs("[data-wt-net-editor]");
    if (netEditor) {
      netEditor.addEventListener("input", function () {
        syncNetEditorMeta();
        renderNetSummaryBar({ name: state.activeNetFile, content: netEditor.value });
      });
      netEditor.addEventListener("keydown", function (ev) {
        if ((ev.metaKey || ev.ctrlKey) && ev.key.toLowerCase() === "s") {
          ev.preventDefault();
          saveActiveNetEditor();
        }
      });
    }
    var copyNet = qs("[data-wt-copy-net-file]");
    if (copyNet) {
      copyNet.addEventListener("click", function () {
        copyTextToClipboard((netEditor || {}).value || "", "Copied " + state.activeNetFile + " to clipboard.");
      });
    }
    var resetNet = qs("[data-wt-reset-net-file]");
    if (resetNet) {
      resetNet.addEventListener("click", function () {
        var files = (state.bundle && state.bundle.network_files) || [];
        var active = files.find(function (f) { return f.name === state.activeNetFile; });
        if (netEditor && active) {
          netEditor.value = active.content || "";
          renderNetSummaryBar(active);
          syncNetEditorMeta();
          showToast("Reverted unsaved edits to " + active.name + ".", "ok");
        }
      });
    }

    // Alerts filters
    var refAl = qs("[data-wt-refresh-alerts]");
    if (refAl) refAl.addEventListener("click", function () { loadAlerts(); loadVotes(); });
    var alSrc = qs("[data-wt-alert-source]");
    if (alSrc) alSrc.addEventListener("change", loadAlerts);
    var alSt = qs("[data-wt-alert-status]");
    if (alSt) alSt.addEventListener("change", loadAlerts);

    // Flagged steps controls (pills synced with <select data-wt-flag-status>)
    var refFlags = qs("[data-wt-refresh-flags]");
    if (refFlags) refFlags.addEventListener("click", loadFlags);
    var flSt = qs("[data-wt-flag-status]");
    if (flSt) {
      flSt.addEventListener("change", function () {
        syncFlagStatusPills();
        loadFlags();
      });
    }
    qsa("[data-wt-flag-pill]").forEach(function (btn) {
      btn.addEventListener("click", function () {
        var val = btn.getAttribute("data-wt-flag-pill") || "open";
        if (flSt) flSt.value = val;
        syncFlagStatusPills();
        loadFlags();
      });
    });
    var flType = qs("[data-wt-flag-type]");
    if (flType) flType.addEventListener("change", loadFlags);
    var flSearch = qs("[data-wt-flag-search]");
    if (flSearch) {
      var flDeb = null;
      flSearch.addEventListener("input", function () {
        clearTimeout(flDeb);
        flDeb = setTimeout(loadFlags, 200);
      });
    }
    var toggleAddFlag = qs("[data-wt-toggle-add-flag]");
    var addFlagForm = qs("[data-wt-add-flag-form]");
    var cancelAddFlag = qs("[data-wt-cancel-add-flag]");
    if (toggleAddFlag && addFlagForm) toggleAddFlag.addEventListener("click", function () { addFlagForm.hidden = !addFlagForm.hidden; });
    if (cancelAddFlag && addFlagForm) cancelAddFlag.addEventListener("click", function () { addFlagForm.hidden = true; });
    if (addFlagForm) {
      addFlagForm.addEventListener("submit", function (e) {
        e.preventDefault();
        var fd = new FormData(addFlagForm);
        apiFetch("/api/watchtower/flags", {
          method: "POST",
          body: JSON.stringify({
            step_url: String(fd.get("step_url") || "").trim(),
            suggested_action: String(fd.get("suggested_action") || "deny"),
            severity: String(fd.get("severity") || "high"),
            reason: String(fd.get("reason") || "").trim()
          })
        })
          .then(function () {
            addFlagForm.reset();
            addFlagForm.hidden = true;
            if (flSt && flSt.value !== "open" && flSt.value !== "all") flSt.value = "open";
            syncFlagStatusPills();
            showToast("Step flagged for Watchtower review.", "ok");
            return loadFlags();
          })
          .catch(function (err) { showToast("Could not flag step: " + err.message, "err"); });
      });
    }

    var savePol = qs("[data-wt-save-policy]");
    if (savePol) savePol.addEventListener("click", savePolicyEditor);

    var toggleAdd = qs("[data-wt-toggle-add-rule]");
    var addForm = qs("[data-wt-add-rule-form]");
    var cancelAdd = qs("[data-wt-cancel-add-rule]");
    if (toggleAdd && addForm) toggleAdd.addEventListener("click", function () { addForm.hidden = !addForm.hidden; });
    if (cancelAdd && addForm) cancelAdd.addEventListener("click", function () { addForm.hidden = true; });
    if (addForm) {
      addForm.addEventListener("submit", function (e) {
        e.preventDefault();
        var fd = new FormData(addForm);
        var types = fd.getAll("types");
        if (!types.length) { showToast("Select at least one event type.", "err"); return; }
        var base = Object.assign({
          version: 1,
          mode: "custom",
          ask_timeout_seconds: 120,
          on_timeout: "deny",
          rules: []
        }, state.parsedPolicy || {});
        if (base.mode === "off") base.mode = "custom";
        base.rules = (base.rules || []).concat([{
          id: String(fd.get("id") || "").trim(),
          name: String(fd.get("name") || "").trim(),
          enabled: true,
          action: String(fd.get("action") || "ask"),
          types: types,
          pattern: String(fd.get("pattern") || ""),
          tool_pattern: String(fd.get("tool_pattern") || "").trim(),
          severity: String(fd.get("severity") || "medium"),
          message: String(fd.get("message") || "").trim()
        }]);
        apiFetch("/api/watchtower/policy", {
          method: "PUT",
          body: JSON.stringify({ preset: "custom", policy_yaml: JSON.stringify(base, null, 2) })
        })
          .then(function (data) {
            applyConfigResponse(data);
            addForm.reset();
            initTypeCheckboxes();
            addForm.hidden = true;
            showToast("Added rule and saved org policy.", "ok");
          })
          .catch(function (err) { showToast("Rule error: " + err.message, "err"); });
      });
    }

    var testBtn = qs("[data-wt-run-test]");
    if (testBtn) testBtn.addEventListener("click", runPolicyDryTest);

    var saveNet = qs("[data-wt-save-net-file]");
    if (saveNet) saveNet.addEventListener("click", saveActiveNetEditor);

    var delNet = qs("[data-wt-delete-net-file]");
    if (delNet) {
      delNet.addEventListener("click", function () {
        var name = state.activeNetFile;
        openModal({
          title: "Delete network config file?",
          body: "Delete custom network proxy config '" + name + "'? Connected daemons will sync automatically.",
          confirmLabel: "Delete file",
          danger: true
        }).then(function (res) {
          if (!res.confirmed) return;
          apiFetch("/api/watchtower/network/" + encodeURIComponent(name), { method: "DELETE" })
            .then(function (data) {
              state.activeNetFile = "domains.yaml";
              applyConfigResponse(data);
              showToast("Deleted " + name + ".", "ok");
            })
            .catch(function (err) { showToast(err.message, "err"); });
        });
      });
    }

    var newNetBtn = qs("[data-wt-new-net-file]");
    var newNetForm = qs("[data-wt-new-net-form]");
    var cancelNet = qs("[data-wt-cancel-net-file]");
    if (newNetBtn && newNetForm) newNetBtn.addEventListener("click", function () { newNetForm.hidden = !newNetForm.hidden; });
    if (cancelNet && newNetForm) cancelNet.addEventListener("click", function () { newNetForm.hidden = true; });
    if (newNetForm) {
      newNetForm.addEventListener("submit", function (e) {
        e.preventDefault();
        var fd = new FormData(newNetForm);
        var name = String(fd.get("name") || "").trim().toLowerCase();
        var kind = String(fd.get("kind") || "domains");
        var starter = kind === "taint"
          ? "version: 1\nenabled: true\nttl_minutes: 60\nsensitive_sources: []\nuntrusted_sources: []\nflows: []\n"
          : "version: 1\nenabled: true\nrules: []\n";
        apiFetch("/api/watchtower/network/" + encodeURIComponent(name), {
          method: "PUT",
          body: JSON.stringify({ kind: kind, content: starter })
        })
          .then(function (data) {
            state.activeNetFile = name;
            newNetForm.reset();
            newNetForm.hidden = true;
            applyConfigResponse(data);
            showToast("Created network config " + name + ".", "ok");
          })
          .catch(function (err) { showToast(err.message, "err"); });
      });
    }
  }

  initTypeCheckboxes();
  applyRoleVisibility();
  bindEvents();
  var initialHash = (window.location.hash || "").replace(/^#/, "");
  if (initialHash) setTab(initialHash);

  Promise.all([loadConfig(), loadInventory(), loadAlerts(), loadVotes(), loadFlags()])
    .catch(function (err) { showToast("Failed to load Watchtower: " + err.message, "err"); });

  setInterval(function () {
    if (document.hidden) return;
    loadAlerts().catch(function () {});
    if (state.tab === "flagged" && !Object.keys(state.openFlagComposers).length) {
      loadFlags().catch(function () {});
    }
  }, 5000);
})();
