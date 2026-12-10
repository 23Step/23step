"use strict";

const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const DESKTOP_DIR = path.resolve(__dirname, "..");

function extractFn(src, name) {
  const asyncIdx = src.indexOf(`async function ${name}(`);
  const syncIdx = src.indexOf(`function ${name}(`);
  const start = asyncIdx >= 0 && (syncIdx < 0 || asyncIdx < syncIdx) ? asyncIdx : syncIdx;
  assert.ok(start >= 0, `missing function ${name}`);
  const braceStart = src.indexOf("{", start);
  assert.ok(braceStart >= 0, `missing body for ${name}`);
  let depth = 0;
  let inSingle = false;
  let inDouble = false;
  let inTemplate = false;
  let escaped = false;
  for (let i = braceStart; i < src.length; i++) {
    const ch = src[i];
    if (escaped) {
      escaped = false;
      continue;
    }
    if (inSingle) {
      if (ch === "\\") escaped = true;
      else if (ch === "'") inSingle = false;
      continue;
    }
    if (inDouble) {
      if (ch === "\\") escaped = true;
      else if (ch === '"') inDouble = false;
      continue;
    }
    if (inTemplate) {
      if (ch === "\\") escaped = true;
      else if (ch === "`") inTemplate = false;
      continue;
    }
    if (ch === "'") inSingle = true;
    else if (ch === '"') inDouble = true;
    else if (ch === "`") inTemplate = true;
    else if (ch === "{") depth++;
    else if (ch === "}") {
      depth--;
      if (depth === 0) return src.slice(start, i + 1);
    }
  }
  throw new Error(`unterminated function ${name}`);
}

function createFakeDocument() {
  class FakeElement {
    constructor(tagName, ns = "") {
      this.tagName = String(tagName || "").toUpperCase();
      this.namespaceURI = ns;
      this.attrs = Object.create(null);
      this.children = [];
      this.listeners = Object.create(null);
      this._textContent = "";
      this._innerHTMLWrites = 0;
      this.className = "";
      this.title = "";
      this.type = "";
      this.disabled = false;
      this.hidden = false;
      this.style = {
        props: Object.create(null),
        setProperty: (k, v) => {
          this.style.props[k] = String(v);
        },
        getPropertyValue: (k) => this.style.props[k] || "",
      };
      this.classList = {
        contains: (c) => this.className.split(/\s+/).filter(Boolean).includes(c),
        add: (...cs) => {
          const set = new Set(this.className.split(/\s+/).filter(Boolean));
          for (const c of cs) if (c) set.add(c);
          this.className = Array.from(set).join(" ");
        },
        remove: (...cs) => {
          const drop = new Set(cs);
          this.className = this.className
            .split(/\s+/)
            .filter((x) => x && !drop.has(x))
            .join(" ");
        },
        toggle: (c, force) => {
          const has = this.classList.contains(c);
          const want = force === undefined ? !has : !!force;
          if (want) this.classList.add(c);
          else this.classList.remove(c);
          return want;
        },
      };
    }
    get firstChild() {
      return this.children[0] || null;
    }
    get textContent() {
      if (this.children.length === 0) return this._textContent;
      return this.children.map((c) => c.textContent).join("");
    }
    set textContent(v) {
      this._textContent = String(v == null ? "" : v);
      this.children = [];
    }
    get innerHTML() {
      throw new Error("innerHTML must not be used in Watchtower alert rendering");
    }
    set innerHTML(_v) {
      this._innerHTMLWrites++;
      throw new Error("innerHTML must not be used in Watchtower alert rendering");
    }
    setAttribute(k, v) {
      const val = String(v);
      this.attrs[k] = val;
      if (k === "class") this.className = val;
      if (k === "title") this.title = val;
    }
    getAttribute(k) {
      if (k === "class") return this.className;
      return Object.prototype.hasOwnProperty.call(this.attrs, k) ? this.attrs[k] : null;
    }
    removeAttribute(k) {
      delete this.attrs[k];
    }
    appendChild(child) {
      this.children.push(child);
      return child;
    }
    removeChild(child) {
      const idx = this.children.indexOf(child);
      if (idx >= 0) this.children.splice(idx, 1);
      return child;
    }
    addEventListener(type, fn) {
      if (!this.listeners[type]) this.listeners[type] = [];
      this.listeners[type].push(fn);
    }
    click() {
      let stopped = false;
      let prevented = false;
      const ev = {
        preventDefault: () => {
          prevented = true;
        },
        stopPropagation: () => {
          stopped = true;
        },
      };
      for (const fn of this.listeners.click || []) {
        fn(ev);
      }
      return { stopped, prevented };
    }
    findAll(pred, out = []) {
      if (pred(this)) out.push(this);
      for (const ch of this.children) ch.findAll(pred, out);
      return out;
    }
    findOne(pred) {
      if (pred(this)) return this;
      for (const ch of this.children) {
        const hit = ch.findOne(pred);
        if (hit) return hit;
      }
      return null;
    }
  }
  return {
    createElement: (tag) => new FakeElement(tag),
    createElementNS: (ns, tag) => new FakeElement(tag, ns),
  };
}

test("preload.js and main.js wire resolve-watchtower-alert IPC contract and decision allowlist", () => {
  const preloadSrc = fs.readFileSync(path.join(DESKTOP_DIR, "preload.js"), "utf8");
  const mainSrc = fs.readFileSync(path.join(DESKTOP_DIR, "main.js"), "utf8");
  assert.doesNotThrow(() => new vm.Script(preloadSrc, { filename: "preload.js" }));
  assert.doesNotThrow(() => new vm.Script(mainSrc, { filename: "main.js" }));

  assert.match(
    preloadSrc,
    /resolveWatchtowerAlert:\s*\(payload\)\s*=>\s*ipcRenderer\.invoke\("resolve-watchtower-alert",\s*payload\)/
  );
  assert.match(mainSrc, /ipcMain\.handle\("resolve-watchtower-alert"/);
  assert.match(
    mainSrc,
    /postApiJson\(\s*`\/api\/watchtower\/alerts\/\$\{encodeURIComponent\(validated\.id\)\}\/resolve`,\s*\{\s*decision:\s*validated\.decision\s*\}\s*\)/
  );
  assert.match(mainSrc, /watchtower_alerts:\s*watchtowerAlerts/);
  assert.match(mainSrc, /securityAlertCount\s*>\s*0/);
  assert.match(mainSrc, /pending \$\{alertWord\}/);

  const ctx = vm.createContext({
    Set,
    String,
    Number,
    URL,
    encodeURIComponent,
    currentConfig: { appUrl: "https://app.23step.com" },
  });
  const mainSnippet = [
    'const VALID_WATCHTOWER_DECISIONS = new Set(["approve", "deny", "downvote", "upvote", "dismiss"]);',
    extractFn(mainSrc, "validateWatchtowerResolvePayload"),
    extractFn(mainSrc, "isActiveWatchtowerAlert"),
    extractFn(mainSrc, "resolveExternalStepUrl"),
    extractFn(mainSrc, "resolveExternalWatchtowerAlertUrl"),
    "this.api = { validateWatchtowerResolvePayload, isActiveWatchtowerAlert, resolveExternalWatchtowerAlertUrl };",
  ].join("\n");
  vm.runInContext(mainSnippet, ctx);
  const {
    validateWatchtowerResolvePayload,
    isActiveWatchtowerAlert,
    resolveExternalWatchtowerAlertUrl,
  } = ctx.api;

  for (const dec of ["approve", "deny", "downvote", "upvote", "dismiss"]) {
    const res = validateWatchtowerResolvePayload({ id: "wt_alert-123", decision: dec });
    assert.deepEqual({ ...res }, { ok: true, id: "wt_alert-123", decision: dec });
  }
  assert.deepEqual(
    { ...validateWatchtowerResolvePayload({ id: "  alert:42  ", decision: "  APPROVE " }) },
    { ok: true, id: "alert:42", decision: "approve" }
  );

  for (const bad of [
    null,
    {},
    { id: "", decision: "approve" },
    { id: "   ", decision: "approve" },
    { id: "../escape", decision: "approve" },
    { id: "a/b", decision: "deny" },
    { id: "a\\b", decision: "deny" },
    { id: "bad\nid", decision: "approve" },
    { id: "x".repeat(257), decision: "approve" },
    { id: "wt_1", decision: "allow" },
    { id: "wt_1", decision: "delete" },
    { id: "wt_1", decision: "" },
    { id: "wt_1", decision: 123 },
  ]) {
    const res = validateWatchtowerResolvePayload(bad);
    assert.equal(res.ok, false, `expected invalid payload rejected: ${JSON.stringify(bad)}`);
  }

  // Active status rules
  assert.equal(isActiveWatchtowerAlert({ action: "ask", status: "pending" }), true);
  assert.equal(isActiveWatchtowerAlert({ action: "ask", status: "approved" }), false);
  assert.equal(isActiveWatchtowerAlert({ action: "ask", status: "denied" }), false);
  assert.equal(isActiveWatchtowerAlert({ action: "ask", status: "approved_downvoted" }), false);
  assert.equal(isActiveWatchtowerAlert({ action: "ask", status: "timed_out" }), false);
  assert.equal(isActiveWatchtowerAlert({ action: "deny", status: "denied", acknowledged: false }), true);
  assert.equal(isActiveWatchtowerAlert({ action: "deny", status: "denied", acknowledged: true }), false);
  assert.equal(isActiveWatchtowerAlert({ action: "deny", status: "upvoted", acknowledged: false }), false);
  assert.equal(isActiveWatchtowerAlert({ action: "alert", status: "alert", acknowledged: false }), true);
  assert.equal(isActiveWatchtowerAlert({ action: "alert", status: "alert", acknowledged: true }), false);

  // URL normalization with step_url, share_id, and trace_event_id preserved
  assert.equal(
    resolveExternalWatchtowerAlertUrl({
      step_url: "/s/share123?event=ev_9",
      trace_event_id: "ev_9",
    }),
    "https://app.23step.com/s/share123?event=ev_9"
  );
  assert.equal(
    resolveExternalWatchtowerAlertUrl({
      step_url: "/s/share123",
      trace_event_id: "ev_42",
    }),
    "https://app.23step.com/s/share123?event=ev_42"
  );
  assert.equal(
    resolveExternalWatchtowerAlertUrl({
      step_url: "/s/share123?tab=trace#top",
      trace_event_id: "ev_7",
    }),
    "https://app.23step.com/s/share123?tab=trace&event=ev_7#top"
  );
  assert.equal(
    resolveExternalWatchtowerAlertUrl({
      share_id: "shr_abc",
      trace_event_id: "ev_100",
    }),
    "https://app.23step.com/s/shr_abc?event=ev_100"
  );
  assert.equal(
    resolveExternalWatchtowerAlertUrl({
      step_url: "//evil.example.com/phish",
      share_id: "safe_share",
      trace_event_id: "ev_1",
    }),
    "https://app.23step.com/s/safe_share?event=ev_1"
  );
  assert.equal(
    resolveExternalWatchtowerAlertUrl({ id: "standalone_1", step_url: "", share_id: "" }),
    ""
  );

  ctx.currentConfig = { appUrl: "http://127.0.0.1:8787/" };
  assert.equal(
    resolveExternalWatchtowerAlertUrl({ share_id: "local_1", trace_event_id: "ev_5" }),
    "http://127.0.0.1:8787/s/local_1?event=ev_5"
  );
});

test("renderer.js prioritizes security dot icon (!), red dot color (#ef4444), and synthetic wt: rail items", () => {
  const rendererSrc = fs.readFileSync(path.join(DESKTOP_DIR, "renderer.js"), "utf8");
  assert.doesNotThrow(() => new vm.Script(rendererSrc, { filename: "renderer.js" }));
  assert.doesNotMatch(
    rendererSrc,
    /\.innerHTML\s*=/,
    "renderer.js must not assign innerHTML anywhere"
  );

  const fakeDoc = createFakeDocument();
  const state = {
    watchtowerAlerts: [],
    watchtowerAlertsByID: {},
    agentsByID: {},
    doneByID: {},
    runningOrder: [],
    doneOrder: [],
    pluginsRunningOrder: [],
    pluginsRunningByID: {},
    pluginsDoneOrder: [],
    pluginsDoneByID: {},
    animByID: {},
    previewAgent: null,
    prefs: {
      startFlashEnabled: true,
      doneFlashEnabled: true,
      questionFlashEnabled: true,
      shotBlinkEnabled: true,
    },
  };

  const fns = [
    'const NETWORK_CONFIG_FILES = { "domains.yaml": true, "mcp.yaml": true, "dlp.yaml": true, "taint.yaml": true };',
    extractFn(rendererSrc, "isAgentWaitingForUser"),
    extractFn(rendererSrc, "isAgentError"),
    extractFn(rendererSrc, "isAgentStarting"),
    extractFn(rendererSrc, "progressDotColor"),
    extractFn(rendererSrc, "normalizeWatchtowerAlert"),
    extractFn(rendererSrc, "isWatchtowerAlertActive"),
    extractFn(rendererSrc, "formatWatchtowerSourcePill"),
    extractFn(rendererSrc, "getActiveWatchtowerAlerts"),
    extractFn(rendererSrc, "watchtowerAlertMatchesAgent"),
    extractFn(rendererSrc, "getActiveWatchtowerAlertsForAgent"),
    extractFn(rendererSrc, "hasActiveWatchtowerAlertForAgent"),
    extractFn(rendererSrc, "watchtowerAlertToRailAgent"),
    extractFn(rendererSrc, "resolveDotIconKind"),
    extractFn(rendererSrc, "makeDotStatusIconSVG"),
    extractFn(rendererSrc, "syncDotIcon"),
    extractFn(rendererSrc, "setDotStyle"),
    extractFn(rendererSrc, "computeLiveProgressPct"),
    extractFn(rendererSrc, "resolveAgentDotColor"),
    extractFn(rendererSrc, "resolveDotTone"),
    extractFn(rendererSrc, "clearDotToneTransition"),
    extractFn(rendererSrc, "triggerDotToneTransition"),
    extractFn(rendererSrc, "railSectionForAgent"),
    extractFn(rendererSrc, "buildRailItemIDs"),
    extractFn(rendererSrc, "applyDotClasses"),
    extractFn(rendererSrc, "lookupAgent"),
    `this.setAlerts = (list) => {
      watchtowerAlerts = list.map(normalizeWatchtowerAlert).filter(Boolean);
      watchtowerAlertsByID = {};
      for (const a of watchtowerAlerts) watchtowerAlertsByID[a.id] = a;
    };`,
    `this.api = {
      resolveDotIconKind,
      makeDotStatusIconSVG,
      resolveAgentDotColor,
      applyDotClasses,
      buildRailItemIDs,
      railSectionForAgent,
      watchtowerAlertToRailAgent,
      watchtowerAlertMatchesAgent,
      lookupAgent,
      formatWatchtowerSourcePill,
    };`,
  ].join("\n");

  const ctx = vm.createContext({
    ...state,
    document: fakeDoc,
    isAgentQuiet: (a) => !!(a && a.is_background),
    isPluginQuiet: () => true,
    isWaitingFlashActive: (a) => !!(a && a.stage === "waiting_for_user"),
    isDoneFlashActive: (a, anim, now) => !!(a && a.finalized && anim && anim.flashBlueUntil > now),
    pluginToRailAgent: () => null,
    Number,
    Math,
    Date,
    String,
    Array,
    Object,
    isFinite,
    setTimeout,
    clearTimeout,
  });
  vm.runInContext(fns, ctx);
  const {
    resolveDotIconKind,
    makeDotStatusIconSVG,
    resolveAgentDotColor,
    applyDotClasses,
    buildRailItemIDs,
    railSectionForAgent,
    watchtowerAlertToRailAgent,
    watchtowerAlertMatchesAgent,
    lookupAgent,
    formatWatchtowerSourcePill,
  } = ctx.api;

  // Icon priority: security (!) beats waiting (?), error (×), and done (✓).
  const fakeDot = (...classes) => ({ classList: { contains: (c) => classes.includes(c) } });
  assert.equal(resolveDotIconKind(fakeDot("agent-dot", "is-security-alert")), "security");
  assert.equal(resolveDotIconKind(fakeDot("agent-dot", "is-security-alert", "is-flash-red")), "security");
  assert.equal(resolveDotIconKind(fakeDot("agent-dot", "is-security-alert", "is-waiting", "is-flash-red")), "security");
  assert.equal(resolveDotIconKind(fakeDot("agent-dot", "is-security-alert", "is-error")), "security");
  assert.equal(resolveDotIconKind(fakeDot("agent-dot", "is-security-alert", "is-done")), "security");
  assert.equal(resolveDotIconKind(fakeDot("agent-dot", "is-waiting", "is-flash-red")), "waiting");
  assert.equal(resolveDotIconKind(fakeDot("agent-dot", "is-error")), "error");
  assert.equal(resolveDotIconKind(fakeDot("agent-dot", "is-done")), "done");

  // Exclamation SVG has vertical line path + circle dot, distinct from waiting/error/done.
  const secSvg = makeDotStatusIconSVG("security");
  const waitSvg = makeDotStatusIconSVG("waiting");
  const secPath = secSvg.findOne((n) => n.tagName === "PATH");
  const secCircle = secSvg.findOne((n) => n.tagName === "CIRCLE");
  const waitPath = waitSvg.findOne((n) => n.tagName === "PATH");
  assert.ok(secPath && secCircle, "security SVG must render exclamation stem and dot");
  assert.notEqual(secPath.getAttribute("d"), waitPath.getAttribute("d"));

  // Dot color priority over running green, starting yellow, done blue, error salmon, waiting red.
  const now = 1_700_000_000_000;
  ctx.agentsByID = {
    run_1: { run_id: "run_1", session_id: "sess_1", running: true, finalized: false, stage: "running_tool", progress: 45 },
    run_2: { run_id: "run_2", session_id: "sess_1", running: true, finalized: false, stage: "starting", progress: 10 },
    run_bg: { run_id: "run_bg", session_id: "sess_bg", running: true, finalized: false, is_background: true, stage: "running_tool", progress: 30 },
  };
  ctx.doneByID = {
    run_done: { run_id: "run_done", session_id: "sess_done", running: false, finalized: true, stage: "completed", progress: 100 },
  };
  ctx.runningOrder = ["run_1", "run_2", "run_bg"];
  ctx.doneOrder = ["run_done"];

  ctx.setAlerts([
    {
      id: "al_run1",
      run_id: "run_1",
      session_id: "sess_1",
      source: "policy",
      config_file: "policy.yaml",
      action: "ask",
      status: "pending",
      rule_id: "rm_rf",
      rule_name: "Block recursive delete",
    },
    {
      id: "al_bg",
      run_id: "run_bg",
      session_id: "sess_bg",
      source: "network",
      config_file: "mcp.yaml",
      action: "deny",
      status: "denied",
      acknowledged: false,
      rule_id: "mcp_untrusted",
      rule_name: "Untrusted MCP tool",
    },
    {
      id: "al_standalone",
      source: "network",
      config_file: "domains.yaml",
      action: "deny",
      status: "denied",
      acknowledged: false,
      rule_id: "exfil_domain",
      rule_name: "Blocked egress host",
    },
    {
      id: "al_done_resolved",
      run_id: "run_done",
      source: "policy",
      config_file: "policy.yaml",
      action: "ask",
      status: "approved",
      rule_id: "ok",
    },
    {
      id: "al_done_acked",
      run_id: "run_done",
      source: "network",
      config_file: "dlp.yaml",
      action: "deny",
      status: "denied",
      acknowledged: true,
      rule_id: "ok2",
    },
  ]);

  assert.equal(resolveAgentDotColor(ctx.agentsByID.run_1, null, now, 45), "#ef4444");
  assert.equal(resolveAgentDotColor(ctx.agentsByID.run_2, null, now, 10), "#facc15", "alert with explicit known run_id must not stain sibling run");
  assert.equal(resolveAgentDotColor({ run_id: "x", running: false, finalized: true, has_security_alert: true }, null, now, 100), "#ef4444");
  assert.equal(resolveAgentDotColor({ run_id: "y", running: true, finalized: false, stage: "error", has_security_alert: true }, null, now, 50), "#ef4444");

  // applyDotClasses applies is-security-alert + is-flash-red and suppresses is-shot-blink.
  const dotEl = fakeDoc.createElement("span");
  applyDotClasses(dotEl, ctx.agentsByID.run_1, { shotBlinkUntil: now + 5000, flashYellowUntil: now + 5000 }, now);
  assert.ok(dotEl.classList.contains("is-security-alert"));
  assert.ok(dotEl.classList.contains("is-flash-red"));
  assert.ok(!dotEl.classList.contains("is-shot-blink"));
  assert.equal(dotEl.getAttribute("data-dot-icon"), "security");
  assert.equal(dotEl.getAttribute("data-dot-tone"), "security");
  assert.equal(dotEl.style.getPropertyValue("--dot-color"), "#ef4444");

  // Rail item synthesis: run_1 is visible so NO wt:al_run1; run_bg is quiet so YES wt:al_bg; standalone -> YES wt:al_standalone; resolved/acked -> NO wt:*.
  const railIDs = buildRailItemIDs(now);
  assert.ok(railIDs.includes("run_1"));
  assert.ok(!railIDs.includes("wt:al_run1"), "visible matched run must not duplicate synthetic wt: dot");
  assert.ok(railIDs.includes("wt:al_bg"), "quiet background agent alert must synthesize wt: rail dot");
  assert.ok(railIDs.includes("wt:al_standalone"), "standalone daemon alert must synthesize wt: rail dot");
  assert.ok(!railIDs.includes("wt:al_done_resolved"));
  assert.ok(!railIDs.includes("wt:al_done_acked"));

  // Synthetic wt: rail item belongs in the private rail section.
  const syn = lookupAgent("wt:al_standalone");
  assert.ok(syn);
  assert.equal(syn.run_id, "wt:al_standalone");
  assert.equal(railSectionForAgent(syn), "private");
  assert.equal(watchtowerAlertMatchesAgent(ctx.watchtowerAlertsByID.al_standalone, syn), true);
  assert.equal(formatWatchtowerSourcePill(ctx.watchtowerAlertsByID.al_run1), "POLICY · policy.yaml");
  assert.equal(formatWatchtowerSourcePill(ctx.watchtowerAlertsByID.al_bg), "NETWORK · mcp.yaml");
  assert.equal(formatWatchtowerSourcePill(ctx.watchtowerAlertsByID.al_standalone), "NETWORK · domains.yaml");
  assert.equal(
    formatWatchtowerSourcePill(watchtowerAlertToRailAgent ? { source: "network", config_file: "taint.yaml" } : null),
    "NETWORK · taint.yaml"
  );
});

test("renderWatchtowerAlertCard renders ASK (Approve/Deny/Downvote) and DENY (View/Upvote/Dismiss) safely without innerHTML", async () => {
  const rendererSrc = fs.readFileSync(path.join(DESKTOP_DIR, "renderer.js"), "utf8");
  const fakeDoc = createFakeDocument();
  const resolveCalls = [];
  const externalCalls = [];
  let nextResolveDeferred = null;
  let renderCount = 0;
  let layoutReportCount = 0;

  const snippet = [
    'const NETWORK_CONFIG_FILES = { "domains.yaml": true, "mcp.yaml": true, "dlp.yaml": true, "taint.yaml": true };',
    "let watchtowerAlerts = [];",
    "let watchtowerAlertsByID = {};",
    "const pendingWatchtowerActions = {};",
    "const watchtowerActionErrors = {};",
    "const optimisticResolvedWatchtower = {};",
    'let tipSlot = ""; let tipRunID = ""; let flashAlertID = ""; let activeHoverRunID = "";',
    extractFn(rendererSrc, "normalizeWatchtowerAlert"),
    extractFn(rendererSrc, "isWatchtowerAlertActive"),
    extractFn(rendererSrc, "formatWatchtowerSourcePill"),
    extractFn(rendererSrc, "watchtowerLoadingLabel"),
    extractFn(rendererSrc, "handleWatchtowerDecision"),
    extractFn(rendererSrc, "renderWatchtowerAlertCard"),
    `this.setAlerts = (arr) => {
      watchtowerAlerts = arr.map(normalizeWatchtowerAlert).filter(Boolean);
      watchtowerAlertsByID = {};
      for (const a of watchtowerAlerts) watchtowerAlertsByID[a.id] = a;
    };`,
    `this.getAlert = (id) => watchtowerAlertsByID[id];`,
    `this.getPending = (id) => pendingWatchtowerActions[id] || "";`,
    `this.getError = (id) => watchtowerActionErrors[id] ? watchtowerActionErrors[id].msg : "";`,
    `this.api = { renderWatchtowerAlertCard, handleWatchtowerDecision, isWatchtowerAlertActive };`,
  ].join("\n");

  const ctx = vm.createContext({
    document: fakeDoc,
    bridge: {
      resolveWatchtowerAlert: (payload) => {
        resolveCalls.push(payload);
        if (nextResolveDeferred) {
          const p = nextResolveDeferred.promise;
          nextResolveDeferred = null;
          return p;
        }
        return Promise.resolve({ ok: true });
      },
      openExternal: (url) => externalCalls.push(url),
    },
    bindPromptTooltipTarget: () => {},
    hidePromptTooltip: () => {},
    hideShotPop: () => {},
    hideDotPopover: () => {},
    renderAll: () => {
      renderCount++;
    },
    syncOpenWatchtowerShotPop: () => {},
    reportLayoutState: () => {
      layoutReportCount++;
    },
    Date,
    Math,
    Number,
    String,
    Object,
  });
  vm.runInContext(snippet, ctx);

  const xssPayload = `<img src=x onerror="alert(1)"><script>evil()</script>`;
  ctx.setAlerts([
    {
      id: "ask_1",
      run_id: "r1",
      source: "policy",
      config_file: "policy.yaml",
      rule_id: "shell_danger",
      rule_name: "Confirm dangerous shell " + xssPayload,
      action: "ask",
      status: "pending",
      event_type: "tool_call",
      tool_name: "bash",
      target: "rm -rf ./tmp",
      severity: "high",
      message: "Agent wants to run " + xssPayload,
      match_preview: "rm -rf ./tmp # " + xssPayload,
      open_url: "https://app.23step.com/s/sh1?event=ev1",
      downvotes: 3,
      upvotes: 0,
      acknowledged: false,
    },
    {
      id: "deny_1",
      run_id: "r2",
      source: "network",
      config_file: "dlp.yaml",
      rule_id: "aws_key_egress",
      rule_name: "Block AWS key exfiltration",
      action: "deny",
      status: "denied",
      event_type: "http_request",
      target: "https://evil.example/upload",
      message: "Blocked outbound secret",
      match_preview: "AKIA************1234",
      open_url: "https://app.23step.com/s/sh2?event=ev2",
      downvotes: 0,
      upvotes: 2,
      acknowledged: false,
    },
  ]);

  // 1. ASK card markup & buttons
  const askCard = ctx.api.renderWatchtowerAlertCard(ctx.getAlert("ask_1"), { context: "popover" });
  assert.equal(askCard.findOne((n) => n.getAttribute("data-wt-badge") === "ask").textContent, "ASK");
  assert.equal(askCard.findOne((n) => n.getAttribute("data-wt-source-pill") === "policy").textContent, "POLICY · policy.yaml");
  assert.equal(askCard.findOne((n) => n.getAttribute("data-wt-downvotes") === "3").textContent, "\uD83D\uDC4E 3");
  assert.ok(askCard.findOne((n) => n.className === "wt-rule-name").textContent.includes(xssPayload));
  assert.ok(askCard.findOne((n) => n.className === "wt-message").textContent.includes(xssPayload));
  assert.ok(askCard.findOne((n) => n.className === "wt-match-preview").textContent.includes(xssPayload));

  const approveBtn = askCard.findOne((n) => n.getAttribute("data-wt-decision") === "approve");
  const denyBtn = askCard.findOne((n) => n.getAttribute("data-wt-decision") === "deny");
  const downBtn = askCard.findOne((n) => n.getAttribute("data-wt-decision") === "downvote");
  const askViewLink = askCard.findOne((n) => n.getAttribute("data-wt-view-link") === "ask_1");
  assert.ok(approveBtn && denyBtn && downBtn && askViewLink);
  assert.equal(downBtn.title, "Approve once & vote to remove this ASK rule");

  // View link on ASK opens URL WITHOUT resolving/clearing the ASK alert.
  askViewLink.click();
  assert.deepEqual(externalCalls, ["https://app.23step.com/s/sh1?event=ev1"]);
  assert.equal(resolveCalls.length, 0);

  // Loading state + inline error on failed Downvote
  let finishErr;
  nextResolveDeferred = { promise: new Promise((r) => { finishErr = r; }) };
  downBtn.click();
  assert.equal(ctx.getPending("ask_1"), "downvote");
  const busyCard = ctx.api.renderWatchtowerAlertCard(ctx.getAlert("ask_1"), { context: "popover" });
  assert.equal(busyCard.findOne((n) => n.getAttribute("data-wt-decision") === "approve").disabled, true);
  assert.equal(busyCard.findOne((n) => n.getAttribute("data-wt-decision") === "deny").disabled, true);
  assert.equal(busyCard.findOne((n) => n.getAttribute("data-wt-decision") === "downvote").disabled, true);
  assert.match(busyCard.findOne((n) => n.getAttribute("data-wt-decision") === "downvote").textContent, /Voting/);

  finishErr({ ok: false, error: "Server busy (503)" });
  await new Promise((r) => setImmediate(r));
  assert.equal(ctx.getPending("ask_1"), "");
  assert.equal(ctx.getError("ask_1"), "Server busy (503)");
  const errCard = ctx.api.renderWatchtowerAlertCard(ctx.getAlert("ask_1"), { context: "popover" });
  assert.equal(errCard.findOne((n) => n.getAttribute("data-wt-error") === "ask_1").textContent, "Server busy (503)");
  assert.equal(ctx.api.isWatchtowerAlertActive(ctx.getAlert("ask_1")), true);

  // Successful Approve optimistically clears pending status
  approveBtn.click();
  await new Promise((r) => setImmediate(r));
  assert.deepEqual({ ...resolveCalls[resolveCalls.length - 1] }, { id: "ask_1", decision: "approve" });
  assert.equal(ctx.api.isWatchtowerAlertActive(ctx.getAlert("ask_1")), false);
  assert.ok(renderCount > 0 && layoutReportCount > 0);

  // ASK without open_url omits View link; clicking Deny sends decision "deny".
  ctx.setAlerts([
    {
      id: "ask_2",
      source: "network",
      config_file: "mcp.yaml",
      rule_id: "mcp_write",
      rule_name: "Confirm MCP write",
      action: "ask",
      status: "pending",
      open_url: "",
    },
  ]);
  const askCard2 = ctx.api.renderWatchtowerAlertCard(ctx.getAlert("ask_2"), { context: "panel" });
  assert.equal(askCard2.findOne((n) => n.getAttribute("data-wt-view-link") === "ask_2"), null);
  askCard2.findOne((n) => n.getAttribute("data-wt-decision") === "deny").click();
  await new Promise((r) => setImmediate(r));
  assert.deepEqual({ ...resolveCalls[resolveCalls.length - 1] }, { id: "ask_2", decision: "deny" });
  assert.equal(ctx.api.isWatchtowerAlertActive(ctx.getAlert("ask_2")), false);

  // 2. DENY card markup & View / Upvote / Dismiss
  ctx.setAlerts([
    {
      id: "deny_1",
      run_id: "r2",
      source: "network",
      config_file: "dlp.yaml",
      rule_id: "aws_key_egress",
      rule_name: "Block AWS key exfiltration",
      action: "deny",
      status: "denied",
      event_type: "http_request",
      target: "https://evil.example/upload",
      message: "Blocked outbound secret",
      match_preview: "AKIA************1234",
      open_url: "https://app.23step.com/s/sh2?event=ev2",
      downvotes: 0,
      upvotes: 2,
      acknowledged: false,
    },
  ]);
  const denyCard = ctx.api.renderWatchtowerAlertCard(ctx.getAlert("deny_1"), { context: "shot-pop" });
  assert.equal(denyCard.findOne((n) => n.getAttribute("data-wt-badge") === "deny").textContent, "DENIED");
  const netPill = denyCard.findOne((n) => n.getAttribute("data-wt-source-pill") === "network");
  assert.equal(netPill.textContent, "NETWORK · dlp.yaml");
  assert.equal(netPill.getAttribute("data-wt-config-file"), "dlp.yaml");
  assert.equal(denyCard.findOne((n) => n.getAttribute("data-wt-upvotes") === "2").textContent, "\uD83D\uDC4D 2");

  const viewBtn = denyCard.findOne((n) => n.getAttribute("data-wt-decision") === "view");
  const upBtn = denyCard.findOne((n) => n.getAttribute("data-wt-decision") === "upvote");
  const dismissBtn = denyCard.findOne((n) => n.getAttribute("data-wt-decision") === "dismiss");
  assert.ok(viewBtn && upBtn && dismissBtn);
  assert.equal(upBtn.title, "Vote to relax this DENY rule to ASK");

  // View opens external URL AND sends dismiss to stop blinking.
  viewBtn.click();
  await new Promise((r) => setImmediate(r));
  assert.equal(externalCalls[externalCalls.length - 1], "https://app.23step.com/s/sh2?event=ev2");
  assert.deepEqual({ ...resolveCalls[resolveCalls.length - 1] }, { id: "deny_1", decision: "dismiss" });
  assert.equal(ctx.api.isWatchtowerAlertActive(ctx.getAlert("deny_1")), false);

  // Upvote sends upvote and increments optimistic upvotes count
  ctx.setAlerts([
    {
      id: "deny_2",
      source: "network",
      config_file: "taint.yaml",
      rule_id: "taint_sink",
      rule_name: "Tainted data sink",
      action: "deny",
      status: "denied",
      upvotes: 1,
      acknowledged: false,
    },
  ]);
  const denyCard2 = ctx.api.renderWatchtowerAlertCard(ctx.getAlert("deny_2"), { context: "panel" });
  denyCard2.findOne((n) => n.getAttribute("data-wt-decision") === "upvote").click();
  await new Promise((r) => setImmediate(r));
  assert.deepEqual({ ...resolveCalls[resolveCalls.length - 1] }, { id: "deny_2", decision: "upvote" });
  assert.equal(ctx.getAlert("deny_2").upvotes, 2);
  assert.equal(ctx.api.isWatchtowerAlertActive(ctx.getAlert("deny_2")), false);

  // Dismiss × button on DENY sends dismiss without opening external URL
  const prevExtLen = externalCalls.length;
  ctx.setAlerts([
    {
      id: "deny_3",
      source: "network",
      config_file: "domains.yaml",
      rule_id: "blocked_host",
      rule_name: "Blocked host",
      action: "deny",
      status: "denied",
      open_url: "https://app.23step.com/s/sh3",
      acknowledged: false,
    },
  ]);
  const denyCard3 = ctx.api.renderWatchtowerAlertCard(ctx.getAlert("deny_3"), { context: "popover" });
  denyCard3.findOne((n) => n.getAttribute("data-wt-decision") === "dismiss").click();
  await new Promise((r) => setImmediate(r));
  assert.equal(externalCalls.length, prevExtLen);
  assert.deepEqual({ ...resolveCalls[resolveCalls.length - 1] }, { id: "deny_3", decision: "dismiss" });
  assert.equal(ctx.api.isWatchtowerAlertActive(ctx.getAlert("deny_3")), false);
});

test("overlay markup, styles, click-through containers, and __desktopOverlay hook are wired cleanly", () => {
  const indexHtml = fs.readFileSync(path.join(DESKTOP_DIR, "index.html"), "utf8");
  const rendererSrc = fs.readFileSync(path.join(DESKTOP_DIR, "renderer.js"), "utf8");
  const stylesCss = fs.readFileSync(path.join(DESKTOP_DIR, "styles.css"), "utf8");

  // data-shot-watchtower must sit inside data-shot-pop
  const shotStart = indexHtml.indexOf("data-shot-pop");
  const shotWt = indexHtml.indexOf("data-shot-watchtower");
  const dockMain = indexHtml.indexOf("agent-dock-main");
  assert.ok(shotStart > 0 && shotWt > shotStart && shotWt < dockMain);

  // data-watchtower-section must sit inside data-dock-panel
  const panelStart = indexHtml.indexOf("data-dock-panel");
  const wtSec = indexHtml.indexOf("data-watchtower-section");
  const runSec = indexHtml.indexOf("data-running-section");
  assert.ok(panelStart > 0 && wtSec > panelStart && wtSec < runSec);

  assert.match(rendererSrc, /getWatchtowerAlerts:\s*\(\)\s*=>/);
  assert.match(rendererSrc, /el\.closest\("\[data-dot-popover\]:not\(\[hidden\]\)"\)/);
  assert.match(rendererSrc, /el\.closest\("\[data-dock-panel\]:not\(\[hidden\]\)"\)/);
  assert.match(rendererSrc, /el\.closest\("\[data-shot-pop\]:not\(\[hidden\]\)"\)/);
  assert.match(rendererSrc, /showWatchtowerFlashPop\(/);
  assert.match(rendererSrc, /syncOpenWatchtowerShotPop\(/);

  for (const sel of [
    /\.agent-dot\.is-security-alert\b/,
    /\.agent-dot\.is-security-alert\.is-flash-red\b/,
    /\.agent-shot-pop\[data-flash-kind="security"\]/,
    /\.wt-source-pill\.is-policy\b/,
    /\.wt-source-pill\.is-network\b/,
    /data-wt-config-file="mcp\.yaml"/,
    /data-wt-config-file="dlp\.yaml"/,
    /data-wt-config-file="taint\.yaml"/,
    /button\.wt-btn\.is-approve\b/,
    /button\.wt-btn\.is-deny\b/,
    /button\.wt-btn\.is-downvote\b/,
    /button\.wt-btn\.is-view\b/,
    /button\.wt-btn\.is-upvote\b/,
  ]) {
    assert.match(stylesCss, sel, `styles.css must define ${sel}`);
  }
});

test("desktop Watchtower IPC validation + live HTTP resolve round-trip, error recovery, and unsafe URL guard", async () => {
  const http = require("node:http");
  const mainSrc = fs.readFileSync(path.join(DESKTOP_DIR, "main.js"), "utf8");
  const rendererSrc = fs.readFileSync(path.join(DESKTOP_DIR, "renderer.js"), "utf8");

  const receivedRequests = [];
  let failNextWith403 = false;
  const server = http.createServer((req, res) => {
    let raw = "";
    req.on("data", (chunk) => {
      raw += chunk;
    });
    req.on("end", () => {
      let body = {};
      try {
        body = JSON.parse(raw || "{}");
      } catch {}
      receivedRequests.push({ method: req.method, url: req.url, body });
      if (failNextWith403) {
        failNextWith403 = false;
        res.writeHead(403, { "Content-Type": "application/json" });
        res.end(JSON.stringify({ error: "only the session owner or an org admin can resolve this alert" }));
        return;
      }
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(JSON.stringify({ ok: true, id: req.url.split("/")[4], decision: body.decision }));
    });
  });

  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  const { port } = server.address();
  const baseUrl = `http://127.0.0.1:${port}`;

  try {
    const mainCtx = vm.createContext({
      URL,
      currentConfig: { appUrl: baseUrl },
      DEFAULT_APP_URL: "https://app.23step.com",
    });
    vm.runInContext(
      [
        'const VALID_WATCHTOWER_DECISIONS = new Set(["approve", "deny", "downvote", "upvote", "dismiss"]);',
        extractFn(mainSrc, "validateWatchtowerResolvePayload"),
        extractFn(mainSrc, "resolveExternalStepUrl"),
        extractFn(mainSrc, "resolveExternalWatchtowerAlertUrl"),
        "this.api = { validateWatchtowerResolvePayload, resolveExternalWatchtowerAlertUrl };",
      ].join("\n"),
      mainCtx
    );
    const { validateWatchtowerResolvePayload, resolveExternalWatchtowerAlertUrl } = mainCtx.api;

    // Unsafe URLs must never resolve to executable or protocol-relative external targets.
    for (const badURL of ["javascript:alert(1)", "data:text/html,<script>alert(1)</script>", "//evil.example/phish"]) {
      const resolved = resolveExternalWatchtowerAlertUrl({ step_url: badURL, share_id: "" });
      assert.equal(resolved, "", `unsafe step_url ${badURL} must be rejected, got ${resolved}`);
    }

    // Wire renderer card directly to main validator + live HTTP server (simulating real IPC -> postApiJson).
    const fakeDoc = createFakeDocument();
    const externalOpened = [];
    const snippet = [
      'const NETWORK_CONFIG_FILES = { "domains.yaml": true, "mcp.yaml": true, "dlp.yaml": true, "taint.yaml": true };',
      "let watchtowerAlerts = [];",
      "let watchtowerAlertsByID = {};",
      "const pendingWatchtowerActions = {};",
      "const watchtowerActionErrors = {};",
      "const optimisticResolvedWatchtower = {};",
      'let tipSlot = ""; let tipRunID = ""; let flashAlertID = ""; let activeHoverRunID = "";',
      extractFn(rendererSrc, "normalizeWatchtowerAlert"),
      extractFn(rendererSrc, "isWatchtowerAlertActive"),
      extractFn(rendererSrc, "formatWatchtowerSourcePill"),
      extractFn(rendererSrc, "watchtowerLoadingLabel"),
      extractFn(rendererSrc, "handleWatchtowerDecision"),
      extractFn(rendererSrc, "renderWatchtowerAlertCard"),
      `this.setAlerts = (arr) => {
        watchtowerAlerts = arr.map(normalizeWatchtowerAlert).filter(Boolean);
        watchtowerAlertsByID = {};
        for (const a of watchtowerAlerts) watchtowerAlertsByID[a.id] = a;
      };`,
      `this.getAlert = (id) => watchtowerAlertsByID[id];`,
      `this.getError = (id) => watchtowerActionErrors[id] ? watchtowerActionErrors[id].msg : "";`,
      `this.api = { renderWatchtowerAlertCard, handleWatchtowerDecision, isWatchtowerAlertActive };`,
    ].join("\n");

    const rCtx = vm.createContext({
      document: fakeDoc,
      bridge: {
        resolveWatchtowerAlert: async (payload) => {
          const v = validateWatchtowerResolvePayload(payload);
          if (!v.ok) return { ok: false, error: v.error || "invalid payload" };
          const resp = await fetch(`${baseUrl}/api/watchtower/alerts/${encodeURIComponent(v.id)}/resolve`, {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify({ decision: v.decision }),
          });
          const data = await resp.json();
          if (!resp.ok) return { ok: false, error: data.error || `HTTP ${resp.status}` };
          return { ok: true, data };
        },
        openExternal: (u) => externalOpened.push(u),
      },
      bindPromptTooltipTarget: () => {},
      hidePromptTooltip: () => {},
      hideShotPop: () => {},
      hideDotPopover: () => {},
      renderAll: () => {},
      syncOpenWatchtowerShotPop: () => {},
      reportLayoutState: () => {},
      Date,
      Math,
      Number,
      String,
      Object,
    });
    vm.runInContext(snippet, rCtx);

    const waitFor = async (pred, timeoutMs = 2000) => {
      const deadline = Date.now() + timeoutMs;
      while (Date.now() < deadline) {
        if (pred()) return;
        await new Promise((r) => setTimeout(r, 10));
      }
    };

    // 1. Live HTTP 403 error recovery: card shows error via textContent and stays active for retry.
    rCtx.setAlerts([
      {
        id: "wta_live_1",
        source: "network",
        config_file: "domains.yaml",
        rule_id: "wt-net-default-domain",
        rule_name: "Unlisted external host <svg onload=alert(1)>",
        action: "ask",
        status: "pending",
        target: "unlisted.example",
        acknowledged: false,
      },
    ]);
    failNextWith403 = true;
    const card1 = rCtx.api.renderWatchtowerAlertCard(rCtx.getAlert("wta_live_1"), { context: "panel" });
    card1.findOne((n) => n.getAttribute("data-wt-decision") === "approve").click();
    await waitFor(() => Boolean(rCtx.getError("wta_live_1")));
    assert.match(rCtx.getError("wta_live_1"), /session owner or an org admin/);
    assert.equal(rCtx.api.isWatchtowerAlertActive(rCtx.getAlert("wta_live_1")), true);

    // 2. Retry Approve succeeds over live HTTP and resolves alert cleanly!
    const cardRetry = rCtx.api.renderWatchtowerAlertCard(rCtx.getAlert("wta_live_1"), { context: "panel" });
    cardRetry.findOne((n) => n.getAttribute("data-wt-decision") === "approve").click();
    await waitFor(() => !rCtx.api.isWatchtowerAlertActive(rCtx.getAlert("wta_live_1")));
    assert.equal(rCtx.api.isWatchtowerAlertActive(rCtx.getAlert("wta_live_1")), false);
    assert.equal(receivedRequests.length, 2);
    assert.equal(receivedRequests[1].url, "/api/watchtower/alerts/wta_live_1/resolve");
    assert.equal(receivedRequests[1].body.decision, "approve");

    // 3. Path traversal ID is rejected by validator BEFORE any HTTP call hits the server.
    const countBefore = receivedRequests.length;
    const badRes = await rCtx.bridge.resolveWatchtowerAlert({ id: "../policy/preset", decision: "approve" });
    assert.equal(badRes.ok, false);
    assert.equal(receivedRequests.length, countBefore);
  } finally {
    await new Promise((r) => server.close(r));
  }
});
