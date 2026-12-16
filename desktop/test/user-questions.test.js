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
