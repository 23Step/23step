"use strict";

const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const DESKTOP_DIR = path.resolve(__dirname, "..");
const { serializeConfig } = require("../token-store");

function extractFn(src, name) {
  const asyncIdx = src.indexOf(`async function ${name}(`);
  const syncIdx = src.indexOf(`function ${name}(`);
  const start = asyncIdx >= 0 && (syncIdx < 0 || asyncIdx < syncIdx) ? asyncIdx : syncIdx;
  assert.ok(start >= 0, `missing function ${name}`);
  const braceStart = src.indexOf("{", start);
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

function createFakeDOM() {
  class FakeElement {
    constructor(tagName) {
      this.tagName = String(tagName || "").toUpperCase();
      this.attrs = Object.create(null);
      this.children = [];
      this.listeners = Object.create(null);
      this._textContent = "";
      this._innerHTMLWrites = 0;
      this.className = "";
      this.title = "";
      this.type = "";
      this.value = "";
      this.placeholder = "";
      this.disabled = false;
      this.hidden = false;
      this.classList = {
        contains: (c) => this.className.split(/\s+/).filter(Boolean).includes(c),
        add: (...cs) => {
          const set = new Set(this.className.split(/\s+/).filter(Boolean));
          for (const c of cs) if (c) set.add(c);
          this.className = Array.from(set).join(" ");
        },
        remove: (...cs) => {
          const drop = new Set(cs);
          this.className = this.className.split(/\s+/).filter((x) => x && !drop.has(x)).join(" ");
        },
        toggle: (c, force) => {
          const has = this.classList.contains(c);
          const next = typeof force === "boolean" ? force : !has;
          if (next) this.classList.add(c);
          else this.classList.remove(c);
          return next;
        },
      };
    }
    get childNodes() {
      return this.children;
    }
    set textContent(v) {
      this._textContent = String(v ?? "");
      this.children = [];
    }
    get textContent() {
      return this._textContent + this.children.map((c) => c.textContent).join("");
    }
    set innerHTML(_v) {
      this._innerHTMLWrites++;
      throw new Error("innerHTML must not be used in interactive question cards");
    }
    setAttribute(k, v) {
      this.attrs[k] = String(v);
    }
    getAttribute(k) {
      return Object.prototype.hasOwnProperty.call(this.attrs, k) ? this.attrs[k] : null;
    }
    removeAttribute(k) {
      delete this.attrs[k];
    }
    appendChild(child) {
      this.children.push(child);
      return child;
    }
    addEventListener(type, fn) {
      if (!this.listeners[type]) this.listeners[type] = [];
      this.listeners[type].push(fn);
    }
    dispatch(type, ev = {}) {
      const e = { preventDefault() {}, stopPropagation() {}, ...ev };
      for (const fn of this.listeners[type] || []) fn(e);
    }
    focus() {
      doc.activeElement = this;
      this.dispatch("focus");
    }
    blur() {
      if (doc.activeElement === this) doc.activeElement = null;
      this.dispatch("blur");
    }
    querySelectorAll(sel) {
      const out = [];
      const walk = (node) => {
        for (const c of node.children) {
          if (sel.startsWith(".") && c.classList.contains(sel.slice(1))) out.push(c);
          else if (sel.startsWith("[") && sel.endsWith("]")) {
            const attr = sel.slice(1, -1);
            if (c.getAttribute(attr) !== null) out.push(c);
          } else if (c.tagName === sel.toUpperCase()) out.push(c);
          walk(c);
        }
      };
      walk(this);
      return out;
    }
    contains(target) {
      if (target === this) return true;
      for (const c of this.children) {
        if (c.contains(target)) return true;
      }
      return false;
    }
  }
  const doc = {
    activeElement: null,
    createElement: (tag) => new FakeElement(tag),
  };
  return doc;
}

test("preload.js, main.js, settings.html, and index.html wire ask_user_in_23step IPC and opt-in UI", () => {
  const preloadSrc = fs.readFileSync(path.join(DESKTOP_DIR, "preload.js"), "utf8");
  const mainSrc = fs.readFileSync(path.join(DESKTOP_DIR, "main.js"), "utf8");
  const indexHtml = fs.readFileSync(path.join(DESKTOP_DIR, "index.html"), "utf8");
  const settingsHtml = fs.readFileSync(path.join(DESKTOP_DIR, "settings.html"), "utf8");
  const settingsJs = fs.readFileSync(path.join(DESKTOP_DIR, "settings.js"), "utf8");

  assert.match(preloadSrc, /answerUserQuestion:\s*\(payload\)\s*=>\s*ipcRenderer\.invoke\("answer-user-question",\s*payload\)/);
  assert.match(preloadSrc, /setFocusable:\s*\(focusable\)\s*=>\s*ipcRenderer\.send\("set-focusable",\s*!!focusable\)/);
  assert.match(mainSrc, /askIn23step:\s*false,/);
  assert.match(mainSrc, /askIn23stepTimeoutSec:\s*60,/);
  assert.match(mainSrc, /ipcMain\.handle\("answer-user-question"/);
  assert.match(mainSrc, /ipcMain\.on\("set-focusable"/);
  assert.match(indexHtml, /data-shot-question/);
  assert.match(indexHtml, /data-questions-section/);
  assert.match(settingsHtml, /id="pref-ask-in-23step"/);
  assert.match(settingsHtml, /id="pref-ask-in-23step-timeout"/);
  assert.match(settingsJs, /pref-ask-in-23step/);
  assert.match(settingsJs, /pref-ask-in-23step-timeout/);

  const serialized = serializeConfig(
    {
      apiUrl: "https://api.23step.com",
      appUrl: "https://app.23step.com",
      token: "",
      preferences: { askIn23step: true },
      askIn23stepExplicit: true,
    },
    null
  );
  assert.equal(serialized.askIn23stepExplicit, true);
  assert.equal(serialized.preferences.askIn23step, true);
});

test("validateUserQuestionAnswerPayload rejects invalid IDs and empty answers, accepts valid answers and cancel", () => {
  const mainSrc = fs.readFileSync(path.join(DESKTOP_DIR, "main.js"), "utf8");
  const ctx = vm.createContext({});
  vm.runInContext(extractFn(mainSrc, "validateUserQuestionAnswerPayload"), ctx);
  const validate = ctx.validateUserQuestionAnswerPayload;

  assert.equal(validate({ id: "../bad", cancel: true }).ok, false);
  assert.equal(validate({ id: "uq_12345", answers: [] }).ok, false);
  assert.equal(validate({ id: "uq_12345", answers: [{ question_id: "q1", selected: [], other: "   " }] }).ok, false);

  const okAns = validate({
    id: "uq_abc12345",
    answers: [{ question_id: "q1", selected: ["Option 2"], other: "custom" }],
  });
  assert.equal(okAns.ok, true);
  assert.equal(okAns.cancel, false);
  assert.deepEqual(JSON.parse(JSON.stringify(okAns.answers)), [
    { question_id: "q1", selected: ["Option 2"], other: "custom" },
  ]);

  const okCancel = validate({ id: "uq_abc12345", cancel: true });
  assert.equal(okCancel.ok, true);
  assert.equal(okCancel.cancel, true);
  assert.deepEqual(JSON.parse(JSON.stringify(okCancel.answers)), []);
});

test("renderUserQuestionCard supports 1-click single select, custom text focus toggle, and safe DOM construction", async () => {
  const rendererSrc = fs.readFileSync(path.join(DESKTOP_DIR, "renderer.js"), "utf8");
  const doc = createFakeDOM();
  const submitted = [];
  const focusEvents = [];
  const interactiveEvents = [];

  const ctx = vm.createContext({
    document: doc,
    setTimeout: (fn) => fn(),
    Date,
    bridge: {
      answerUserQuestion: async (payload) => {
        submitted.push(payload);
        return { ok: true };
      },
      setFocusable: (v) => focusEvents.push(v),
      setInteractive: (v) => interactiveEvents.push(v),
      openExternal: () => {},
    },
    userQuestions: [],
    userQuestionsByID: {},
    pendingUserQuestionSubmits: {},
    userQuestionErrors: {},
    optimisticResolvedQuestions: {},
    userQuestionDrafts: {},
    flashQuestionID: "",
    renderAll: () => {},
    syncOpenUserQuestionShotPop: () => {},
    hideShotPop: () => {},
  });

  vm.runInContext(
    [
      extractFn(rendererSrc, "getUserQuestionDraft"),
      extractFn(rendererSrc, "setOverlayInputFocusable"),
      extractFn(rendererSrc, "submitUserQuestionAnswer"),
      extractFn(rendererSrc, "renderUserQuestionCard"),
    ].join("\n"),
    ctx
  );

  const q = {
    id: "uq_test_01",
    title: "Choose approach",
    harness: "claude-code",
    repo: "23Step/23step",
    open_url: "http://127.0.0.1:8787/s/share1",
    questions: [
      {
        id: "q1",
        question: "Which option should we implement?",
        options: ["Option 1", "Option 2"],
        multi_select: false,
        allow_other: true,
      },
    ],
  };

  const card = ctx.renderUserQuestionCard(q, { context: "shot-pop" });
  const optionBtns = card.querySelectorAll(".uq-opt-btn");
  assert.equal(optionBtns.length, 2);
  assert.equal(optionBtns[1].textContent, "Option 2");

  // Focusing the custom-answer input temporarily enables overlay focusability; blur restores it.
  const inputs = card.querySelectorAll(".uq-other-input");
  assert.equal(inputs.length, 1);
  inputs[0].focus();
  assert.equal(focusEvents[focusEvents.length - 1], true);
  assert.equal(interactiveEvents[interactiveEvents.length - 1], true);
  inputs[0].blur();
  assert.equal(focusEvents[focusEvents.length - 1], false);

  // Clicking Option 2 immediately submits in single-question single-select mode.
  optionBtns[1].dispatch("click");
  await new Promise((r) => setImmediate(r));
  assert.equal(submitted.length, 1);
  assert.deepEqual(JSON.parse(JSON.stringify(submitted[0])), {
    id: "uq_test_01",
    cancel: false,
    answers: [{ question_id: "q1", selected: ["Option 2"], other: "" }],
  });

  // Footer includes an explicit "Answer in Claude Code" harness fallback button and × dismiss clarifies handoff.
  const dismissBtns = card.querySelectorAll(".uq-dismiss-btn");
  assert.equal(dismissBtns.length, 1);
  assert.match(dismissBtns[0].title, /harness/i);

  const fallbackBtns = card.querySelectorAll(".uq-harness-btn");
  assert.equal(fallbackBtns.length, 1);
  assert.equal(fallbackBtns[0].textContent, "Answer in Claude Code");
  assert.equal(fallbackBtns[0].getAttribute("data-uq-fallback"), "uq_test_01");
  fallbackBtns[0].dispatch("click");
  await new Promise((r) => setImmediate(r));
  assert.equal(submitted.length, 2);
  assert.deepEqual(JSON.parse(JSON.stringify(submitted[1])), {
    id: "uq_test_01",
    cancel: true,
    answers: [],
  });
});

test("renderer.js shows View (with waiting step deep link) when askIn23step is disabled and Answer when enabled or active question exists", () => {
  const rendererSrc = fs.readFileSync(path.join(DESKTOP_DIR, "renderer.js"), "utf8");
  const ctx = vm.createContext({
    URL,
    prefs: { askIn23step: false },
    hasLocalAskIn23step: false,
    serverAskIn23step: false,
    userQuestions: [],
    optimisticResolvedQuestions: {},
    Date,
  });

  vm.runInContext(
    [
      extractFn(rendererSrc, "isAskIn23stepEnabled"),
      extractFn(rendererSrc, "isUserQuestionActive"),
      extractFn(rendererSrc, "hasActiveUserQuestionForRun"),
      extractFn(rendererSrc, "canAnswerAgentIn23step"),
      extractFn(rendererSrc, "questionActionLabel"),
      extractFn(rendererSrc, "appendStepQueryParams"),
      extractFn(rendererSrc, "resolveAgentStepURL"),
    ].join("\n"),
    ctx
  );

  const waitingAgent = {
    run_id: "run_wait_1",
    share_id: "shr_wait_1",
    open_url: "http://127.0.0.1:8787/s/shr_wait_1",
    waiting_event_id: "ev_ask_42",
    status: "waiting_for_user",
  };

  // Disabled & no pending interactive user_question -> View + focus/event deep link.
  assert.equal(ctx.questionActionLabel(waitingAgent), "View \u2192");
  assert.equal(
    ctx.resolveAgentStepURL(waitingAgent, true),
    "http://127.0.0.1:8787/s/shr_wait_1?focus=question&event=ev_ask_42"
  );
  assert.equal(
    ctx.resolveAgentStepURL({ run_id: "r2", open_url: "https://app.23step.com/s/shr_2" }, true),
    "https://app.23step.com/s/shr_2?focus=question"
  );
  assert.equal(
    ctx.resolveAgentStepURL(waitingAgent, false),
    "http://127.0.0.1:8787/s/shr_wait_1"
  );

  // Active pending ask_user_in_23step question for this run -> Answer even before pref flips.
  ctx.userQuestions = [{ id: "uq_1", run_id: "run_wait_1", status: "pending" }];
  assert.equal(ctx.questionActionLabel(waitingAgent), "Answer \u2192");

  // No pending question, but user enabled askIn23step -> Answer.
  ctx.userQuestions = [];
  ctx.serverAskIn23step = true;
  assert.equal(ctx.questionActionLabel(waitingAgent), "Answer \u2192");
});

test("Answer in Antigravity cancels question and focuses Antigravity conversation while dismiss button only cancels", async () => {
  const rendererSrc = fs.readFileSync(path.join(DESKTOP_DIR, "renderer.js"), "utf8");
  const doc = createFakeDOM();
  const submitted = [];
  const openedHarnesses = [];

  const ctx = vm.createContext({
    document: doc,
    setTimeout: (fn) => fn(),
    Date,
    encodeURIComponent,
    bridge: {
      answerUserQuestion: async (payload) => {
        submitted.push(payload);
        return { ok: true };
      },
      openHarness: async (target) => {
        openedHarnesses.push(target);
        return { ok: true, method: "uri" };
      },
      setFocusable: () => {},
      setInteractive: () => {},
      openExternal: () => {},
    },
    localHostname: "mac-1.home",
    agentsByID: {},
    doneByID: {},
    pluginsRunningByID: {},
    pluginsDoneByID: {},
    userQuestions: [],
    userQuestionsByID: {},
    pendingUserQuestionSubmits: {},
    userQuestionErrors: {},
    optimisticResolvedQuestions: {},
    userQuestionDrafts: {},
    flashQuestionID: "",
    renderAll: () => {},
    syncOpenUserQuestionShotPop: () => {},
    hideShotPop: () => {},
  });

  vm.runInContext(
    [
      extractFn(rendererSrc, "normalizeHostName"),
      extractFn(rendererSrc, "compactHarnessLabel"),
      extractFn(rendererSrc, "sanitizeCopyCli"),
      extractFn(rendererSrc, "resolveAgentHarnessAction"),
      extractFn(rendererSrc, "flashButtonCopied"),
      extractFn(rendererSrc, "triggerHarnessAction"),
      extractFn(rendererSrc, "getUserQuestionDraft"),
      extractFn(rendererSrc, "setOverlayInputFocusable"),
      extractFn(rendererSrc, "extractQuestionConversationID"),
      extractFn(rendererSrc, "findAgentForUserQuestion"),
      extractFn(rendererSrc, "resolveUserQuestionHarnessAction"),
      extractFn(rendererSrc, "submitUserQuestionAnswer"),
      extractFn(rendererSrc, "renderUserQuestionCard"),
    ].join("\n"),
    ctx
  );

  const q = {
    id: "uq_agy_01",
    run_id: "run_agy_1",
    session_id: "gemini-agent-7023f546-057c-49fb-9b08-97b507a5f112",
    harness: "antigravity-app",
    hostname: "mac-1.home",
    title: "Design check",
    questions: [{ id: "q1", question: "Continue?", options: ["Yes", "No"], allow_other: true }],
  };

  const card = ctx.renderUserQuestionCard(q, { context: "shot-pop" });
  const fallbackBtn = card.querySelectorAll(".uq-harness-btn")[0];
  assert.equal(fallbackBtn.textContent, "Answer in Antigravity");
  fallbackBtn.dispatch("click");
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));

  assert.equal(submitted.length, 1);
  assert.deepEqual(JSON.parse(JSON.stringify(submitted[0])), {
    id: "uq_agy_01",
    cancel: true,
    answers: [],
  });
  assert.equal(openedHarnesses.length, 1);
  assert.equal(openedHarnesses[0].id, "antigravity");
  assert.equal(
    openedHarnesses[0].url,
    "antigravity://c/7023f546-057c-49fb-9b08-97b507a5f112"
  );
  assert.equal(
    openedHarnesses[0].sessionId,
    "gemini-agent-7023f546-057c-49fb-9b08-97b507a5f112"
  );

  // Clicking × dismiss cancels without forcing a window switch.
  const q2 = { ...q, id: "uq_agy_02" };
  const card2 = ctx.renderUserQuestionCard(q2, { context: "panel" });
  const dismissBtn = card2.querySelectorAll(".uq-dismiss-btn")[0];
  dismissBtn.dispatch("click");
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(submitted.length, 2);
  assert.equal(submitted[1].cancel, true);
  assert.equal(openedHarnesses.length, 1);
});

test("computeStaleLocalServerState detects older loopback 23step serve versions", () => {
  const { computeStaleLocalServerState } = require("../updater");
  const stale = computeStaleLocalServerState({
    serverVersion: "0.4.24",
    overlayVersion: "0.4.25",
    isLoopback: true,
  });
  assert.ok(stale);
  assert.equal(stale.runningVersion, "0.4.24");
  assert.equal(stale.expectedVersion, "0.4.25");
  assert.match(stale.detail, /v0\.4\.24/);
  assert.match(stale.detail, /v0\.4\.25/);

  assert.equal(
    computeStaleLocalServerState({
      serverVersion: "0.4.25",
      overlayVersion: "0.4.25",
      isLoopback: true,
    }),
    null
  );
  assert.equal(
    computeStaleLocalServerState({
      serverVersion: "0.4.24",
      overlayVersion: "0.4.25",
      isLoopback: false,
    }),
    null
  );
  assert.equal(
    computeStaleLocalServerState({
      serverVersion: "dev",
      overlayVersion: "0.4.25",
      isLoopback: true,
    }),
    null
  );
});

test("renderer.js suppresses fallback question re-popup after timeout/dismiss and respects expiry + open user_question guards", async () => {
  const rendererSrc = fs.readFileSync(path.join(DESKTOP_DIR, "renderer.js"), "utf8");
  const doc = createFakeDOM();
  const shotPop = doc.createElement("div");
  const shotDot = doc.createElement("span");
  const shotTitle = doc.createElement("div");
  const shotTitleExpand = doc.createElement("button");
  const shotHead = doc.createElement("div");
  const shotThumbWrap = doc.createElement("div");
  const shotFoot = doc.createElement("div");
  const shotActionsEl = doc.createElement("div");
  const shotWatchtowerEl = doc.createElement("div");
  const shotQuestionEl = doc.createElement("div");
  const shotTokens = doc.createElement("span");
  const shotLinkBtn = doc.createElement("button");
  const shotCaption = doc.createElement("div");
  const shotCaptionExpand = doc.createElement("button");
  shotPop.hidden = true;

  let fakeNow = 1_700_000_000_000;
  class FakeDate extends Date {
    static now() {
      return fakeNow;
    }
  }

  let renderCardCalls = 0;
  let hideCalls = 0;
  let scheduledTimers = [];
  let flashPopCalls = [];

  const ctx = vm.createContext({
    document: doc,
    Date: FakeDate,
    Number,
    String,
    Array,
    Object,
    setTimeout: (fn, ms) => {
      const id = scheduledTimers.length + 1;
      scheduledTimers.push({ id, fn, ms, cleared: false });
      return id;
    },
    clearTimeout: (id) => {
      const entry = scheduledTimers.find((t) => t.id === id);
      if (entry) entry.cleared = true;
    },
    bridge: {
      answerUserQuestion: async () => ({ ok: true }),
      setFocusable: () => {},
      setInteractive: () => {},
      openExternal: () => {},
    },
    prefs: {
      shotPopupEnabled: true,
      questionPopupsEnabled: true,
      questionSurfaceFlashEnabled: true,
      startPopupsEnabled: true,
      donePopupsEnabled: true,
    },
    shotPop,
    shotDot,
    shotTitle,
    shotTitleExpand,
    shotHead,
    shotThumbWrap,
    shotFoot,
    shotActionsEl,
    shotWatchtowerEl,
    shotQuestionEl,
    shotTokens,
    shotLinkBtn,
    shotCaption,
    shotCaptionExpand,
    shotHarnessBtn: null,
    shotHarnessCliBtn: null,
    flashHideTimer: null,
    flashHovered: false,
    flashRunID: "",
    flashAlertID: "",
    flashQuestionID: "",
    flashQuestionRenderSig: "",
    flashOpenUrl: "",
    flashHarnessAction: null,
    serverClockOffsetMs: 0,
    QUESTION_HANDOFF_SUPPRESS_MS: 90000,
    QUESTION_ANSWERED_TRACK_MS: 60000,
    userQuestions: [],
    userQuestionsByID: {},
    seenUserQuestionIDs: {},
    pendingUserQuestionSubmits: {},
    userQuestionErrors: {},
    optimisticResolvedQuestions: {},
    userQuestionDrafts: {},
    handedOffQuestionRuns: {},
    answeredUserQuestionIDs: {},
    clientExpiredUserQuestionIDs: {},
    animByID: {},
    agentsByID: {},
    doneByID: {},
    canShowQuestionPopup: () => true,
    isShowingActiveSecurityAskPop: () => false,
    isShotPopTextExpanded: () => false,
    popupDurationMs: () => 4800,
    isPrivatePopupMuted: () => false,
    isPluginQuiet: () => false,
    pluginItemKey: (p) => p.id,
    cancelShotFullUpgrade: () => {},
    clearPopToneTransition: () => {},
    clearDotToneTransition: () => {},
    applyHarnessButton: () => {},
    applyHarnessCliCopyBtn: () => {},
    configureExpandableText: (el, _exp, _host, cfg) => {
      el.textContent = cfg.collapsedText;
    },
    setDotStyle: () => {},
    syncExpandButtons: () => {},
    reportLayoutState: () => {},
    renderAll: () => {},
    setOverlayInputFocusable: () => {},
    lookupAgent: (id) => ctx.agentsByID[id] || null,
    isAgentWaitingForUser: (a) => !!(a && a.status === "waiting_for_user"),
    ensureAnim: (id) => {
      if (!ctx.animByID[id]) ctx.animByID[id] = { lastPoppedWaitingEventID: "" };
      return ctx.animByID[id];
    },
    resolveDotTone: () => "active",
    applyDotClasses: () => {
      throw new Error("applyDotClasses must not run over an open user_question popup");
    },
    isWaitingSurfaceFlashActive: () => false,
    triggerPopToneTransition: () => {},
    expandedPromptTitle: (l) => l,
    agentPromptTooltipText: () => "",
    resolveAgentStepURL: () => "/s/run_1",
    resolveAgentHarnessAction: () => null,
    questionActionLabel: () => "Answer \u2192",
    activityExpandText: (a) => a.activity || "",
    activityExpandNoun: () => "details",
    formatStartCaption: () => "Working",
    formatStartCaptionFull: () => "Working",
    canShowDonePopupForAgent: () => true,
    canShowStartPopup: () => true,
    renderUserQuestionCard: (q) => {
      renderCardCalls++;
      const card = doc.createElement("div");
      card.className = "uq-card";
      card.textContent = q.title || q.id;
      return card;
    },
    hideShotPop: () => {
      hideCalls++;
      shotPop.hidden = true;
      ctx.flashRunID = "";
      ctx.flashQuestionID = "";
      ctx.flashQuestionRenderSig = "";
    },
    showFlashPop: (agent, kind) => {
      flashPopCalls.push({ run_id: agent.run_id, kind });
    },
  });

  vm.runInContext(
    [
      extractFn(rendererSrc, "isUserQuestionExpired"),
      extractFn(rendererSrc, "isUserQuestionActive"),
      extractFn(rendererSrc, "isShowingActiveUserQuestionPop"),
      extractFn(rendererSrc, "questionRunHandoffKeys"),
      extractFn(rendererSrc, "markQuestionRunHandedOff"),
      extractFn(rendererSrc, "clearQuestionRunHandedOff"),
      extractFn(rendererSrc, "isQuestionRunHandedOff"),
      extractFn(rendererSrc, "hasActiveUserQuestionForAgent"),
      extractFn(rendererSrc, "submitUserQuestionAnswer"),
      extractFn(rendererSrc, "userQuestionCardRenderSig"),
      extractFn(rendererSrc, "showUserQuestionFlashPop"),
      extractFn(rendererSrc, "syncOpenUserQuestionShotPop"),
      extractFn(rendererSrc, "ingestUserQuestions"),
      extractFn(rendererSrc, "notifyNewUserQuestions"),
      extractFn(rendererSrc, "syncShotPopDot"),
      extractFn(rendererSrc, "syncOpenFlashPopDot"),
      extractFn(rendererSrc, "scheduleShotPopHide"),
      extractFn(rendererSrc, "syncOpenPluginFlashPop"),
      extractFn(rendererSrc, "syncOpenFlashPop"),
    ].join("\n"),
    ctx
  );

  // 1. Active question arrives and opens popup; repeated snapshots do NOT clobber or rebuild DOM.
  const q1 = {
    id: "uq_timeout_01",
    run_id: "run_1",
    share_id: "shr_1",
    session_id: "sess_1",
    status: "pending",
    title: "Clarify behavior",
    expires_unix: Math.floor((fakeNow + 75_000) / 1000),
    questions: [{ id: "q1", question: "Pick one?", options: ["A", "B"], allow_other: true }],
  };
  ctx.agentsByID.run_1 = {
    run_id: "run_1",
    share_id: "shr_1",
    session_id: "sess_1",
    label: "Run 1",
    running: true,
    status: "running",
  };
  ctx.ingestUserQuestions([q1], fakeNow);
  ctx.notifyNewUserQuestions(true, fakeNow);
  assert.equal(shotPop.hidden, false);
  assert.equal(shotPop.getAttribute("data-flash-kind"), "user_question");
  assert.equal(ctx.flashQuestionID, "uq_timeout_01");
  assert.equal(renderCardCalls, 1);
  assert.equal(ctx.hasActiveUserQuestionForAgent(ctx.agentsByID.run_1, fakeNow), true);

  // Calling syncOpenFlashPop, syncShotPopDot, syncOpenFlashPopDot, syncOpenPluginFlashPop, and scheduleShotPopHide must be no-ops.
  ctx.syncOpenFlashPop(ctx.agentsByID.run_1);
  ctx.syncShotPopDot(ctx.agentsByID.run_1, fakeNow, { opening: false });
  ctx.syncOpenFlashPopDot(fakeNow);
  ctx.syncOpenPluginFlashPop({ id: "p1", status: "ready" }, fakeNow);
  ctx.scheduleShotPopHide();
  assert.equal(scheduledTimers.length, 0, "scheduleShotPopHide must not schedule auto-hide for active user_question");
  assert.equal(shotTitle.textContent, "Clarify behavior", "syncOpenFlashPop must not clobber user_question title");

  // Unchanged syncOpenUserQuestionShotPop must skip DOM teardown/rebuild.
  ctx.syncOpenUserQuestionShotPop();
  ctx.showUserQuestionFlashPop(q1);
  assert.equal(renderCardCalls, 1, "unchanged user_question card must not rebuild DOM");

  // 2. Question times out and disappears from payload.user_questions -> popup hides AND run is marked handed off.
  fakeNow += 60_000;
  ctx.ingestUserQuestions([], fakeNow);
  ctx.notifyNewUserQuestions(true, fakeNow);
  assert.equal(shotPop.hidden, true);
  assert.equal(hideCalls, 1);
  assert.equal(
    ctx.isQuestionRunHandedOff({ run_id: "run_1", share_id: "shr_1", session_id: "sess_1" }, fakeNow),
    true,
    "timed-out question must suppress fallback question popup on the same run"
  );
  // Sibling run in the same session must NOT be suppressed when run_id was known.
  assert.equal(
    ctx.isQuestionRunHandedOff({ run_id: "run_sibling", share_id: "shr_sib", session_id: "sess_1" }, fakeNow),
    false
  );

  // 3. Brand-new interactive user_question on the same run clears handoff and pops normally.
  const q2 = {
    ...q1,
    id: "uq_second_02",
    expires_unix: Math.floor((fakeNow + 75_000) / 1000),
  };
  ctx.ingestUserQuestions([q2], fakeNow);
  ctx.notifyNewUserQuestions(true, fakeNow);
  assert.equal(shotPop.hidden, false);
  assert.equal(ctx.flashQuestionID, "uq_second_02");
  assert.equal(ctx.isQuestionRunHandedOff({ run_id: "run_1" }, fakeNow), false);

  // 4. Client-side expires_unix (with serverClockOffsetMs) immediately marks question inactive and closes popup.
  ctx.serverClockOffsetMs = 10_000; // server is 10s ahead of local clock
  fakeNow += 66_000; // local +66s + 10s offset = +76s >= +75s expiry
  assert.equal(ctx.isUserQuestionExpired(q2, fakeNow), true);
  assert.equal(ctx.isUserQuestionActive(q2, fakeNow), false);
  ctx.syncOpenUserQuestionShotPop();
  assert.equal(shotPop.hidden, true, "expired user_question popup must close immediately");

  // 5. Locally answering a question (cancel=false) must NOT mark the run handed off when it leaves snapshot.
  ctx.serverClockOffsetMs = 0;
  const q3 = {
    ...q1,
    id: "uq_answered_03",
    run_id: "run_3",
    share_id: "shr_3",
    expires_unix: Math.floor((fakeNow + 75_000) / 1000),
  };
  ctx.ingestUserQuestions([q3], fakeNow);
  ctx.submitUserQuestionAnswer(q3, [{ question_id: "q1", selected: ["A"], other: "" }], false);
  await new Promise((r) => setImmediate(r));
  ctx.ingestUserQuestions([], fakeNow + 500);
  assert.equal(ctx.isQuestionRunHandedOff({ run_id: "run_3" }, fakeNow + 500), false);

  // 6. Verify applyPayload guards fallback re-popups and waiting_event_id duplicates in renderer.js.
  assert.match(rendererSrc, /const sameWaitingEvent = !!\(\s*waitingEvID && anim\.lastPoppedWaitingEventID === waitingEvID/);
  assert.match(rendererSrc, /const willPopQuestion =\s*justAskedQuestion &&\s*!hasActiveUQ &&\s*!handedOffToHarness &&\s*!sameWaitingEvent/);
});

test("viewer nav.js and step.js enforce user_question expiry, handoff suppression, and popup guards", () => {
  const navSrc = fs.readFileSync(
    path.join(DESKTOP_DIR, "..", "cli", "pkg", "viewer", "assets", "nav.js"),
    "utf8"
  );
  const stepSrc = fs.readFileSync(
    path.join(DESKTOP_DIR, "..", "cli", "pkg", "viewer", "assets", "step.js"),
    "utf8"
  );

  // Verify nav.js runtime helpers in VM match desktop overlay behavior.
  const doc = createFakeDOM();
  const shotPop = doc.createElement("div");
  const shotDot = doc.createElement("span");
  const shotTitle = doc.createElement("div");
  const shotTitleExpand = doc.createElement("button");
  const shotHead = doc.createElement("div");
  const shotThumbLink = doc.createElement("a");
  const shotFoot = doc.createElement("div");
  const shotActionsEl = doc.createElement("div");
  const shotQuestionEl = doc.createElement("div");
  shotPop.hidden = true;

  let fakeNow = 1_700_000_500_000;
  class FakeDate extends Date {
    static now() {
      return fakeNow;
    }
  }
  let renderCardCalls = 0;
  let scheduledTimers = [];

  const ctx = vm.createContext({
    document: doc,
    Date: FakeDate,
    Number,
    String,
    Array,
    Object,
    isFinite,
    setTimeout: (fn, ms) => {
      scheduledTimers.push({ fn, ms });
      return scheduledTimers.length;
    },
    clearTimeout: () => {},
    prefs: {
      shotPopupEnabled: true,
      questionPopupsEnabled: true,
      questionSurfaceFlashEnabled: true,
      startPopupsEnabled: true,
      donePopupsEnabled: true,
    },
    shotPop,
    shotDot,
    shotTitle,
    shotTitleExpand,
    shotHead,
    shotThumbLink,
    shotFoot,
    shotActionsEl,
    shotQuestionEl,
    flashHideTimer: null,
    flashHovered: false,
    flashRunID: "",
    flashQuestionID: "",
    flashQuestionRenderSig: "",
    serverClockOffsetMs: 0,
    QUESTION_HANDOFF_SUPPRESS_MS: 90000,
    QUESTION_ANSWERED_TRACK_MS: 60000,
    userQuestions: [],
    userQuestionsByID: {},
    seenUserQuestionIDs: {},
    pendingUserQuestionSubmits: {},
    userQuestionErrors: {},
    optimisticResolvedQuestions: {},
    userQuestionDrafts: {},
    handedOffQuestionRuns: {},
    answeredUserQuestionIDs: {},
    clientExpiredUserQuestionIDs: {},
    animByID: {},
    agentsByID: {},
    canShowQuestionPopup: () => true,
    isShotPopTextExpanded: () => false,
    popupDurationMs: () => 4800,
    isPrivatePopupMuted: () => false,
    isPluginQuiet: () => false,
    cancelShotFullUpgrade: () => {},
    clearPopToneTransition: () => {},
    clearDotToneTransition: () => {},
    configureExpandableText: (el, _exp, _host, cfg) => {
      el.textContent = cfg.collapsedText;
    },
    setDotStyle: () => {},
    syncExpandButtons: () => {},
    lookupAgent: (id) => ctx.agentsByID[id] || null,
    renderUserQuestionCard: (q) => {
      renderCardCalls++;
      const card = doc.createElement("div");
      card.textContent = q.title || q.id;
      return card;
    },
    hideShotPop: () => {
      shotPop.hidden = true;
      ctx.flashRunID = "";
      ctx.flashQuestionID = "";
      ctx.flashQuestionRenderSig = "";
    },
  });

  vm.runInContext(
    [
      extractFn(navSrc, "isUserQuestionExpired"),
      extractFn(navSrc, "isUserQuestionActive"),
      extractFn(navSrc, "isShowingActiveUserQuestionPop"),
      extractFn(navSrc, "questionRunHandoffKeys"),
      extractFn(navSrc, "markQuestionRunHandedOff"),
      extractFn(navSrc, "clearQuestionRunHandedOff"),
      extractFn(navSrc, "isQuestionRunHandedOff"),
      extractFn(navSrc, "hasActiveUserQuestionForAgent"),
      extractFn(navSrc, "userQuestionCardRenderSig"),
      extractFn(navSrc, "showUserQuestionFlashPop"),
      extractFn(navSrc, "syncOpenUserQuestionShotPop"),
      extractFn(navSrc, "ingestUserQuestions"),
      extractFn(navSrc, "notifyNewUserQuestions"),
      extractFn(navSrc, "scheduleShotPopHide"),
      extractFn(navSrc, "showFlashPop"),
      extractFn(navSrc, "showPluginFlashPop"),
      extractFn(navSrc, "showQuotaFlashPop"),
      extractFn(navSrc, "syncOpenFlashPop"),
      extractFn(navSrc, "syncOpenPluginFlashPop"),
      extractFn(navSrc, "syncShotPopDot"),
      extractFn(navSrc, "syncOpenFlashPopDot"),
    ].join("\n"),
    ctx
  );

  const q1 = {
    id: "uq_web_01",
    run_id: "run_web_1",
    status: "pending",
    title: "Web question",
    expires_unix: Math.floor((fakeNow + 75_000) / 1000),
    questions: [{ id: "q1", question: "Continue?", options: ["Yes", "No"], allow_other: true }],
  };
  ctx.agentsByID.run_web_1 = { run_id: "run_web_1", label: "Web Run", running: true, status: "running" };
  ctx.ingestUserQuestions([q1], fakeNow);
  ctx.notifyNewUserQuestions(true, fakeNow);
  assert.equal(shotPop.hidden, false);
  assert.equal(shotPop.getAttribute("data-pop-tone"), "waiting");
  assert.equal(renderCardCalls, 1);

  // Other popups & sync helpers must NOT clobber or auto-hide an active user_question popup.
  ctx.showFlashPop(ctx.agentsByID.run_web_1, "question", null);
  ctx.showPluginFlashPop({ id: "p1", status: "ready" });
  ctx.showQuotaFlashPop({ monthly_runs: 10, monthly_limit: 10 });
  ctx.syncOpenFlashPop(ctx.agentsByID.run_web_1);
  ctx.syncOpenPluginFlashPop({ id: "p1", status: "ready" }, fakeNow);
  ctx.syncShotPopDot(ctx.agentsByID.run_web_1, fakeNow, { opening: false });
  ctx.syncOpenFlashPopDot(fakeNow);
  ctx.scheduleShotPopHide();
  assert.equal(scheduledTimers.length, 0);
  assert.equal(ctx.flashQuestionID, "uq_web_01");
  assert.equal(renderCardCalls, 1);

  // Timeout removes question -> popup hides & run is handed off.
  fakeNow += 60_000;
  ctx.ingestUserQuestions([], fakeNow);
  ctx.notifyNewUserQuestions(true, fakeNow);
  assert.equal(shotPop.hidden, true);
  assert.equal(ctx.isQuestionRunHandedOff({ run_id: "run_web_1" }, fakeNow), true);

  // Verify waiting_event_id dedupe and handoff suppression in nav.js applyPayload, and step.js resolution trigger.
  assert.match(navSrc, /var sameWaitingEvent = !!\(waitingEvID && anim\.lastPoppedWaitingEventID === waitingEvID\)/);
  assert.match(navSrc, /var willPopQuestion = justAskedQuestion && !hasActiveUQ && !handedOffToHarness && !sameWaitingEvent/);
  assert.match(stepSrc, /pendingUQResolved = true/);
  assert.match(stepSrc, /"uq:resolved:" \+ exUQ\.id/);
});
