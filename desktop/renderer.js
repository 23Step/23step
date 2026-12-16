"use strict";

(function () {
  const bridge = window.step23Desktop;
  if (!bridge) return;

  let prefs = {
    hideOverlay: false,
    showLogo: true,
    showProgressBar: false,
    askIn23step: false,
    commitReady: false,
    autoLaunchCommitActions: false,
    panelWidthPx: 400,
    dockEdge: "right",
    dockOffsetPct: 50,
    dockLocked: false,
    dockDisplayId: "",
    notifyPrivate: true,
    notifyBackground: false,
    notifyPlugins: false,
    notifySquads: true,
    notifyTeams: true,
    stagePulseEnabled: true,
    stagePulseDurationSec: 2.3,
    blurRadiusPx: 6,
    startFlashEnabled: true,
    questionFlashEnabled: true,
    questionSurfaceFlashEnabled: false,
    doneFlashEnabled: true,
    flashCount: 3,
    flashSpeedMs: 560,
    shotBlinkEnabled: true,
    shotPopupEnabled: true,
    startPopupsEnabled: false,
    questionPopupsEnabled: true,
    donePopupsEnabled: false,
    screenshotPopupsEnabled: true,
    backgroundShotPopupEnabled: true,
    shotPopupSec: 4.8,
    donePopupSec: 12.0,
  };

  const NOTIFICATION_PRESETS = {
    all: {
      shotPopupEnabled: true,
      startPopupsEnabled: true,
      questionPopupsEnabled: true,
      donePopupsEnabled: true,
      screenshotPopupsEnabled: true,
      startFlashEnabled: true,
      questionFlashEnabled: true,
      doneFlashEnabled: true,
      shotBlinkEnabled: true,
    },
    question_shot: {
      shotPopupEnabled: true,
      startPopupsEnabled: false,
      questionPopupsEnabled: true,
      donePopupsEnabled: false,
      screenshotPopupsEnabled: true,
      startFlashEnabled: false,
      questionFlashEnabled: true,
      doneFlashEnabled: false,
      shotBlinkEnabled: true,
    },
    quiet: {
      shotPopupEnabled: false,
      startPopupsEnabled: false,
      questionPopupsEnabled: false,
      donePopupsEnabled: false,
      screenshotPopupsEnabled: false,
      startFlashEnabled: false,
      questionFlashEnabled: false,
      doneFlashEnabled: false,
      shotBlinkEnabled: false,
    },
  };

  let hasLocalShowProgressBar = false;
  let serverShowProgressBar = null;
  let hasLocalAskIn23step = false;
  let serverAskIn23step = null;

  function isAccurateProgressEnabled() {
    if (hasLocalShowProgressBar) {
      return prefs.showProgressBar === true;
    }
    if (typeof serverShowProgressBar === "boolean") {
      return serverShowProgressBar;
    }
    return prefs.showProgressBar === true;
  }

  function isAskIn23stepEnabled() {
    if (hasLocalAskIn23step) {
      return prefs.askIn23step === true;
    }
    if (typeof serverAskIn23step === "boolean") {
      return serverAskIn23step;
    }
    return prefs.askIn23step === true;
  }

  function appendStepQueryParams(rawUrl, params) {
    const base = typeof rawUrl === "string" && rawUrl.trim() ? rawUrl.trim() : "/app/runs";
    if (!params || !/\/(s|app\/runs|app\/steps)\/[^/?#]+/.test(base)) return base;
    try {
      const hasScheme = /^https?:\/\//i.test(base);
      const u = new URL(base, hasScheme ? undefined : "http://127.0.0.1");
      for (const k of Object.keys(params)) {
        if (params[k]) u.searchParams.set(k, String(params[k]));
      }
      return hasScheme ? u.toString() : u.pathname + (u.search || "") + (u.hash || "");
    } catch (_e) {
      return base;
    }
  }

  function hasActiveUserQuestionForRun(runID) {
    if (!runID) return false;
    for (let i = 0; i < userQuestions.length; i++) {
      const q = userQuestions[i];
      if (!isUserQuestionActive(q)) continue;
      if (q.run_id === runID || q.share_id === runID) return true;
    }
    return false;
  }

  function canAnswerAgentIn23step(agent) {
    if (isAskIn23stepEnabled()) return true;
    if (!agent) return false;
    return hasActiveUserQuestionForRun(agent.run_id || agent.share_id || "");
  }

  function questionActionLabel(agent) {
    return canAnswerAgentIn23step(agent) ? "Answer \u2192" : "View \u2192";
  }

  function resolveAgentStepURL(agent, forQuestion) {
    const base =
      (agent && (agent.open_url || agent.web_url || agent.run_url || agent.step_url)) ||
      "/app/runs";
    if (!forQuestion || !agent || agent.is_preview) return base;
    const q = { focus: "question" };
    if (agent.waiting_event_id) q.event = String(agent.waiting_event_id);
    return appendStepQueryParams(base, q);
  }

  function flashYellowMs() {
    return prefs.startFlashEnabled
      ? prefs.flashCount * prefs.flashSpeedMs + 160
      : 0;
  }
  function flashBlueMs() {
    return prefs.doneFlashEnabled ? DONE_RAIL_LINGER_MS : 0;
  }
  function shotBlinkMs() {
    return prefs.shotBlinkEnabled ? 980 : 0;
  }
  const DEFAULT_PANEL_WIDTH = 400;
  const MIN_PANEL_WIDTH = 320;
  const MAX_PANEL_WIDTH = 640;

  function clampPanelWidth(val) {
    const n = Number(val);
    if (!Number.isFinite(n)) return DEFAULT_PANEL_WIDTH;
    return Math.round(Math.min(MAX_PANEL_WIDTH, Math.max(MIN_PANEL_WIDTH, n)));
  }

  const VALID_DOCK_EDGES = { right: true, left: true, top: true, bottom: true };
  function sanitizeDockEdge(raw) {
    const s = String(raw || "").trim().toLowerCase();
    return VALID_DOCK_EDGES[s] ? s : "right";
  }

  function clampDockOffsetPct(raw, fallback) {
    const fb = typeof fallback === "number" ? fallback : 50;
    const n = Number(raw);
    if (!Number.isFinite(n)) return fb;
    return Math.round(Math.min(100, Math.max(0, n)) * 10) / 10;
  }

  function computeDockDragPlacement(relX, relY, currentEdge) {
    const edgeNow = sanitizeDockEdge(currentEdge);
    const x = Math.min(1, Math.max(0, Number.isFinite(Number(relX)) ? Number(relX) : 1));
    const y = Math.min(1, Math.max(0, Number.isFinite(Number(relY)) ? Number(relY) : 0.5));
    const distByEdge = {
      left: x,
      right: 1 - x,
      top: y,
      bottom: 1 - y,
    };
    let dockEdge = edgeNow;
    if (distByEdge[edgeNow] > 0.14) {
      let bestEdge = edgeNow;
      let bestDist = Infinity;
      const cands = ["right", "left", "top", "bottom"];
      for (let i = 0; i < cands.length; i++) {
        if (distByEdge[cands[i]] < bestDist) {
          bestDist = distByEdge[cands[i]];
          bestEdge = cands[i];
        }
      }
      dockEdge = bestEdge;
    }
    const rawPct = dockEdge === "top" || dockEdge === "bottom" ? x * 100 : y * 100;
    return {
      dockEdge,
      dockOffsetPct: clampDockOffsetPct(rawPct, 50),
    };
  }

  function shotPopMs() {
    return Math.max(1500, Math.round((prefs.shotPopupSec || 4.8) * 1000));
  }
  function donePopMs() {
    return Math.max(2000, Math.round((prefs.donePopupSec || 12.0) * 1000));
  }
  function popupDurationMs(kind) {
    const k = kind || (shotPop && shotPop.getAttribute("data-flash-kind")) || "";
    if (k === "security") return Math.max(donePopMs(), 12000);
    if (k === "done") return donePopMs();
    return shotPopMs();
  }
  function canShowStartPopup() {
    return !!prefs.shotPopupEnabled && prefs.startPopupsEnabled === true;
  }
  function canShowQuestionPopup() {
    return !!prefs.shotPopupEnabled && prefs.questionPopupsEnabled !== false;
  }
  function canShowDonePopup() {
    return !!prefs.shotPopupEnabled && prefs.donePopupsEnabled === true;
  }
  function isPrivateNotifEnabled() {
    return prefs.notifyPrivate !== false;
  }
  function isPrivateVisibility(item) {
    if (!item || item.is_preview) return false;
    const vis = String(item.visibility || "private").toLowerCase();
    return vis === "private";
  }
  function isPrivatePopupMuted(item) {
    return !isPrivateNotifEnabled() && isPrivateVisibility(item);
  }
  function canShowStartPopupForAgent(agent) {
    return canShowStartPopup() && !isPrivatePopupMuted(agent);
  }
  function canShowQuestionPopupForAgent(agent) {
    return canShowQuestionPopup() && !isPrivatePopupMuted(agent);
  }
  function canShowDonePopupForAgent(agent) {
    return canShowDonePopup() && !isPrivatePopupMuted(agent);
  }

  function detectNotificationPreset(p) {
    const src = p || prefs;
    const popMaster = src.shotPopupEnabled !== false;
    const sp = popMaster && src.startPopupsEnabled === true;
    const qp = popMaster && src.questionPopupsEnabled !== false;
    const dp = popMaster && src.donePopupsEnabled === true;
    const shp = popMaster && src.screenshotPopupsEnabled !== false;
    const sf = src.startFlashEnabled !== false;
    const qf = src.questionFlashEnabled !== false;
    const df = src.doneFlashEnabled !== false;
    const shf = src.shotBlinkEnabled !== false;
    if (!sp && !qp && !dp && !shp && !sf && !qf && !df && !shf) return "quiet";
    if (sp && qp && dp && shp && sf && qf && df && shf) return "all";
    if (!sp && qp && !dp && shp && !sf && qf && !df && shf) return "question_shot";
    return "custom";
  }

  function formatNotificationSummary(p) {
    const src = p || prefs;
    const preset = detectNotificationPreset(src);
    if (preset === "all") return "All";
    if (preset === "question_shot") return "Questions & Screenshots";
    if (preset === "quiet") return "Quiet";
    const popMaster = src.shotPopupEnabled !== false;
    const sp = popMaster && src.startPopupsEnabled === true;
    const qp = popMaster && src.questionPopupsEnabled !== false;
    const dp = popMaster && src.donePopupsEnabled === true;
    const shp = popMaster && src.screenshotPopupsEnabled !== false;
    const sf = src.startFlashEnabled !== false;
    const qf = src.questionFlashEnabled !== false;
    const df = src.doneFlashEnabled !== false;
    const shf = src.shotBlinkEnabled !== false;
    if (!sp && qp && !dp && shp && sf && qf && df && shf) return "Default";
    const anyPop = sp || qp || dp || shp;
    const anyFlash = sf || qf || df || shf;
    if (!anyPop && anyFlash) return "Blinks only";
    if (anyPop && !anyFlash) return "Popups only";
    const active = [];
    if (sp || sf) active.push("Start");
    if (qp || qf) active.push("Questions");
    if (dp || df) active.push("Done");
    if (shp || shf) active.push("Shots");
    return active.length > 0 ? active.join(", ") : "Quiet";
  }

  function applyDockPositionToDom() {
    const edge = sanitizeDockEdge(prefs.dockEdge);
    const pct = clampDockOffsetPct(prefs.dockOffsetPct, 50);
    const locked = prefs.dockLocked === true;
    prefs.dockEdge = edge;
    prefs.dockOffsetPct = pct;
    prefs.dockLocked = locked;
    if (dock) {
      dock.setAttribute("data-dock-edge", edge);
      dock.setAttribute("data-dock-locked", locked ? "true" : "false");
      dock.style.setProperty("--dock-before", String(pct));
      dock.style.setProperty("--dock-after", String(Math.round((100 - pct) * 10) / 10));
    }
    if (dockDragGrip) {
      dockDragGrip.title = locked
        ? "Widget position is locked (unlock in Settings)"
        : "Drag to move or dock to another edge (double-click to center)";
    }
    if (dotPopover && !dotPopover.hidden && activeAnchorEl) {
      positionDotPopover(activeAnchorEl);
    }
  }

  function applyPreferencesToDom(next) {
    if (next && typeof next === "object") {
      prefs = { ...prefs, ...next };
    }
    const root = document.documentElement;
    const radius = Number(prefs.blurRadiusPx) || 0;
    const scale = (1.15 + (radius / 16) * 0.65).toFixed(2);
    root.style.setProperty("--dot-blur-radius", radius + "px");
    root.style.setProperty("--dot-blur-scale", scale);
    root.style.setProperty(
      "--stage-pulse-duration",
      (Number(prefs.stagePulseDurationSec) || 2.3) + "s"
    );
    root.style.setProperty(
      "--flash-step-duration",
      (Number(prefs.flashSpeedMs) || 560) + "ms"
    );
    root.style.setProperty(
      "--flash-iterations",
      String(Math.max(1, Math.round(Number(prefs.flashCount) || 3)))
    );
    const panelW = clampPanelWidth(prefs.panelWidthPx);
    prefs.panelWidthPx = panelW;
    root.style.setProperty("--dock-panel-width", panelW + "px");
    dock.setAttribute("data-show-logo", prefs.showLogo ? "true" : "false");
    dock.setAttribute(
      "data-stage-pulse",
      prefs.stagePulseEnabled ? "true" : "false"
    );
    dock.setAttribute(
      "data-question-surface-flash",
      prefs.questionSurfaceFlashEnabled === true ? "true" : "false"
    );
    applyDockPositionToDom();
    syncNotifDrawerUi();
    syncDesktopCommitAutoLaunchCheckboxes();
    reconcileOpenShotPopWithPrefs();
  }

  function syncDesktopCommitAutoLaunchCheckboxes() {
    const on = prefs.autoLaunchCommitActions === true;
    document.querySelectorAll("input[data-commit-auto-launch]").forEach((cb) => {
      cb.checked = on;
    });
  }

  const openFollowUpKeys = Object.create(null);
  const followUpDrafts = Object.create(null);
  const followUpPending = Object.create(null);
  const followUpStatus = Object.create(null);
  let forceFollowUpRender = false;

  function isOverlayTextInput(el) {
    return !!(
      el &&
      el.classList &&
      (el.classList.contains("uq-other-input") || el.classList.contains("fu-input"))
    );
  }

  function isFocusedInFollowUp(root) {
    if (!root) return false;
    const ae = document.activeElement;
    return !!(ae && root.contains(ae) && ae.classList && ae.classList.contains("fu-input"));
  }

  function buildDesktopFollowUpLaunchUrl(fu, draftText) {
    const base = String((fu && (fu.launch_open_url || fu.launch_href)) || "").trim();
    if (!base) return "";
    const text = String(draftText || "").trim();
    if (!text) return base;
    const sep = base.indexOf("?") >= 0 ? "&" : "?";
    return base + sep + "prompt=" + encodeURIComponent(text);
  }

  function rerenderDesktopFollowUpUI(focusKey) {
    forceFollowUpRender = true;
    try {
      renderAll(true);
    } finally {
      forceFollowUpRender = false;
    }
    reportLayoutState();
    if (focusKey) {
      const selectorKey = String(focusKey).replace(/\\/g, "\\\\").replace(/"/g, '\\"');
      const inputs = document.querySelectorAll('.fu-input[data-followup-input="' + selectorKey + '"]');
      for (let i = 0; i < inputs.length; i++) {
        const inp = inputs[i];
        if (inp && inp.offsetParent !== null) {
          setOverlayInputFocusable(true);
          try {
            inp.focus();
            const len = inp.value.length;
            inp.setSelectionRange(len, len);
          } catch (_e) {}
          break;
        }
      }
    }
  }

  function toggleDesktopFollowUpComposer(key, fu) {
    if (!key) return;
    if (openFollowUpKeys[key]) {
      delete openFollowUpKeys[key];
      setOverlayInputFocusable(false);
      rerenderDesktopFollowUpUI("");
      return;
    }
    openFollowUpKeys[key] = true;
    const st = followUpStatus[key];
    if (st && st.until && st.until <= Date.now()) {
      delete followUpStatus[key];
    }
    rerenderDesktopFollowUpUI(key);
  }

  async function submitDesktopFollowUp(key, fu) {
    if (!key || !fu || followUpPending[key]) return;
    const prompt = String(followUpDrafts[key] || "").trim();
    if (!prompt) {
      followUpStatus[key] = { kind: "err", text: "Write a follow-up prompt first.", until: Date.now() + 5000 };
      rerenderDesktopFollowUpUI(key);
      return;
    }
    if (!bridge || typeof bridge.quickLaunchFollowUp !== "function") {
      followUpStatus[key] = { kind: "err", text: "Follow-up unavailable in this build.", until: Date.now() + 8000 };
      rerenderDesktopFollowUpUI("");
      return;
    }
    followUpPending[key] = true;
    delete followUpStatus[key];
    rerenderDesktopFollowUpUI("");

    try {
      const res = await bridge.quickLaunchFollowUp({
        prompt,
        session_id: String(fu.session_id || "").trim(),
        run_id: String(fu.run_id || "").trim(),
        hostname: String(fu.hostname || "").trim(),
        harness: String(fu.harness || "").trim(),
        workspace: String(fu.workspace || "").trim(),
        prefer_sidecar: fu.transport === "sidecar",
      });
      delete followUpPending[key];
      if (res && res.ok) {
        delete followUpDrafts[key];
        const launchObj = res.data && res.data.launch ? res.data.launch : null;
        const isSidecar = launchObj
          ? launchObj.mode === "sidecar"
          : fu.transport === "sidecar";
        followUpStatus[key] = {
          kind: "ok",
          text: isSidecar ? "Sent to Antigravity App \u2713" : "Launched follow-up \u2713",
          until: Date.now() + 2600,
        };
        setOverlayInputFocusable(false);
        rerenderDesktopFollowUpUI("");
        setTimeout(() => {
          if (!followUpPending[key] && !String(followUpDrafts[key] || "").trim()) {
            delete openFollowUpKeys[key];
            delete followUpStatus[key];
            rerenderDesktopFollowUpUI("");
          }
        }, 2400);
        return;
      }
      const errMsg =
        (res && (res.error || (res.data && (res.data.error || res.data.message)))) ||
        "Could not send follow-up.";
      followUpStatus[key] = { kind: "err", text: errMsg, until: Date.now() + 12000 };
      rerenderDesktopFollowUpUI(key);
    } catch (_e) {
      delete followUpPending[key];
      followUpStatus[key] = { kind: "err", text: "Error sending follow-up.", until: Date.now() + 12000 };
      rerenderDesktopFollowUpUI(key);
    }
  }

  function createDesktopFollowUpToggleButton(key, fu) {
    if (!key || !fu || !fu.available) return null;
    const isOpen = !!openFollowUpKeys[key];
    const btn = document.createElement("button");
    btn.type = "button";
    btn.className = "agent-followup-btn" + (isOpen ? " is-open" : "");
    btn.setAttribute("data-followup-toggle", "1");
    btn.setAttribute("data-followup-key", key);
    btn.setAttribute("aria-expanded", isOpen ? "true" : "false");
    btn.title = fu.badge ? ("Follow up \u00b7 " + fu.badge) : "Send a follow-up prompt";
    btn.textContent = "Follow up";
    btn.addEventListener("click", (ev) => {
      ev.preventDefault();
      ev.stopPropagation();
      toggleDesktopFollowUpComposer(key, fu);
    });
    return btn;
  }

  function renderDesktopFollowUpComposer(key, fu) {
    if (!key || !fu || !fu.available || !openFollowUpKeys[key]) return null;
    const wrap = document.createElement("div");
    wrap.className = "fu-composer";
    wrap.setAttribute("data-followup-composer", key);
    wrap.addEventListener("click", (ev) => ev.stopPropagation());
    wrap.addEventListener("pointerdown", (ev) => ev.stopPropagation());

    const head = document.createElement("div");
    head.className = "fu-head";

    const badge = document.createElement("span");
    const isOfflineSidecar =
      fu.transport === "sidecar" && fu.sidecar_online === false && !!fu.sidecar_setup_hint;
    const badgeCls = isOfflineSidecar
      ? "is-offline"
      : fu.transport === "sidecar"
        ? "is-sidecar"
        : fu.native_resume
          ? "is-native"
          : "is-mcp";
    badge.className = "fu-badge " + badgeCls;
    badge.textContent = fu.badge || "Follow up";
    if (fu.hint) badge.title = fu.hint;
    head.appendChild(badge);

    const headActions = document.createElement("div");
    headActions.className = "fu-head-actions";

    const launchBtn = document.createElement("button");
    launchBtn.type = "button";
    launchBtn.className = "fu-launch-link";
    launchBtn.textContent = "Launch \u2197";
    launchBtn.title = "Customize harness, model, or workspace in Launch";
    launchBtn.addEventListener("click", (ev) => {
      ev.preventDefault();
      ev.stopPropagation();
      const targetUrl = buildDesktopFollowUpLaunchUrl(fu, followUpDrafts[key] || "");
      if (targetUrl && bridge && typeof bridge.openExternal === "function") {
        bridge.openExternal(targetUrl);
      }
    });
    headActions.appendChild(launchBtn);

    const closeBtn = document.createElement("button");
    closeBtn.type = "button";
    closeBtn.className = "fu-close-btn";
    closeBtn.setAttribute("aria-label", "Close follow-up prompt");
    closeBtn.textContent = "\u00d7";
    closeBtn.addEventListener("click", (ev) => {
      ev.preventDefault();
      ev.stopPropagation();
      delete openFollowUpKeys[key];
      setOverlayInputFocusable(false);
      rerenderDesktopFollowUpUI("");
    });
    headActions.appendChild(closeBtn);

    head.appendChild(headActions);
    wrap.appendChild(head);

    if (!fu.sidecar_online && (fu.sidecar_setup_cmd || fu.sidecar_setup_hint)) {
      const scNote = document.createElement("div");
      scNote.className = "fu-sidecar-note" + (isOfflineSidecar ? " is-warn" : "");
      if (fu.sidecar_installed && fu.sidecar_enabled) {
        scNote.textContent = "Sidecar installed but offline \u2014 restart Antigravity App for native delivery.";
      } else if (fu.sidecar_setup_cmd) {
        scNote.appendChild(document.createTextNode("Native Antigravity App delivery: run "));
        const scCode = document.createElement("code");
        scCode.textContent = fu.sidecar_setup_cmd;
        scNote.appendChild(scCode);
        scNote.appendChild(document.createTextNode(" & restart Antigravity App."));
      } else {
        scNote.textContent = fu.sidecar_setup_hint;
      }
      wrap.appendChild(scNote);
    }

    const isBusy = !!followUpPending[key];
    const ta = document.createElement("textarea");
    ta.className = "fu-input";
    ta.rows = 2;
    ta.setAttribute("data-followup-input", key);
    ta.setAttribute("aria-label", "Follow-up prompt");
    ta.placeholder =
      fu.transport === "sidecar"
        ? "Follow up in Antigravity App\u2026"
        : "Write a follow-up prompt\u2026";
    ta.value = followUpDrafts[key] || "";
    ta.disabled = isBusy;
    ta.addEventListener("pointerdown", () => {
      setOverlayInputFocusable(true);
    });
    ta.addEventListener("focus", () => {
      setOverlayInputFocusable(true);
    });
    ta.addEventListener("blur", () => {
      setTimeout(() => {
        const ae = document.activeElement;
        if (!isOverlayTextInput(ae)) {
          setOverlayInputFocusable(false);
        }
      }, 50);
    });
    ta.addEventListener("input", () => {
      followUpDrafts[key] = ta.value;
      ta.style.height = "auto";
      ta.style.height = Math.min(140, Math.max(46, ta.scrollHeight)) + "px";
    });
    ta.addEventListener("keydown", (ev) => {
      ev.stopPropagation();
      if (ev.key === "Escape") {
        ev.preventDefault();
        ta.blur();
        delete openFollowUpKeys[key];
        setOverlayInputFocusable(false);
        rerenderDesktopFollowUpUI("");
        return;
      }
      if (ev.key === "Enter" && (ev.metaKey || ev.ctrlKey)) {
        ev.preventDefault();
        submitDesktopFollowUp(key, fu);
      }
    });
    wrap.appendChild(ta);

    const foot = document.createElement("div");
    foot.className = "fu-foot";

    const st = followUpStatus[key];
    const statusEl = document.createElement("span");
    if (st && (!st.until || st.until > Date.now())) {
      statusEl.className = "fu-status " + (st.kind === "ok" ? "is-ok" : "is-err");
      statusEl.textContent = st.text;
    } else {
      statusEl.className = "fu-hint";
      statusEl.textContent = "\u2318/Ctrl+Enter to send";
    }
    foot.appendChild(statusEl);

    const sendBtn = document.createElement("button");
    sendBtn.type = "button";
    sendBtn.className = "fu-send-btn";
    sendBtn.disabled = isBusy;
    sendBtn.textContent = isBusy ? "Sending\u2026" : "Send";
    sendBtn.addEventListener("click", (ev) => {
      ev.preventDefault();
      ev.stopPropagation();
      submitDesktopFollowUp(key, fu);
    });
    foot.appendChild(sendBtn);

    wrap.appendChild(foot);
    return wrap;
  }

  function createDesktopCommitReadyMenu(actions) {
    if (
      !actions ||
      !actions.ready ||
      !Array.isArray(actions.options) ||
      !actions.options.length
    ) {
      return null;
    }
    const menu = document.createElement("details");
    menu.className = "agent-commit-ready-menu";
    menu.setAttribute("data-commit-ready-menu", "");
    menu.addEventListener("click", (ev) => ev.stopPropagation());
    menu.addEventListener("toggle", () => {
      if (!menu.open) return;
      document
        .querySelectorAll("details.agent-commit-ready-menu[open]")
        .forEach((other) => {
          if (other !== menu) other.open = false;
        });
    });

    const summary = document.createElement("summary");
    summary.className = "agent-commit-ready-trigger";
    const branch = String(actions.branch || "").trim();
    summary.title = branch
      ? "Commit ready on " + branch + " — Push commit, Create PR, or Push and Merge"
      : "Commit ready — Push commit, Create PR, or Push and Merge";

    const icon = document.createElementNS("http://www.w3.org/2000/svg", "svg");
    icon.setAttribute("class", "agent-commit-ready-icon");
    icon.setAttribute("viewBox", "0 0 16 16");
    icon.setAttribute("aria-hidden", "true");
    const circle = document.createElementNS("http://www.w3.org/2000/svg", "circle");
    circle.setAttribute("cx", "8");
    circle.setAttribute("cy", "8");
    circle.setAttribute("r", "3");
    circle.setAttribute("fill", "none");
    circle.setAttribute("stroke", "currentColor");
    circle.setAttribute("stroke-width", "1.6");
    const line = document.createElementNS("http://www.w3.org/2000/svg", "path");
    line.setAttribute("d", "M1.5 8h3.5M11 8h3.5");
    line.setAttribute("fill", "none");
    line.setAttribute("stroke", "currentColor");
    line.setAttribute("stroke-width", "1.6");
    line.setAttribute("stroke-linecap", "round");
    icon.appendChild(circle);
    icon.appendChild(line);

    const labelSpan = document.createElement("span");
    labelSpan.setAttribute("data-commit-ready-label", "");
    labelSpan.textContent = "Commit ready";

    const caret = document.createElement("span");
    caret.className = "agent-commit-ready-caret";
    caret.setAttribute("aria-hidden", "true");
    caret.textContent = "\u25BE";

    summary.appendChild(icon);
    summary.appendChild(labelSpan);
    summary.appendChild(caret);
    menu.appendChild(summary);

    const panel = document.createElement("div");
    panel.className = "agent-commit-ready-panel";
    panel.setAttribute("role", "menu");

    for (const opt of actions.options) {
      if (!opt || !opt.id || !opt.label || !opt.open_url) continue;
      const btn = document.createElement("button");
      btn.type = "button";
      btn.className = "agent-commit-ready-opt";
      btn.setAttribute("role", "menuitem");
      btn.setAttribute("data-commit-preset", opt.id);
      btn.textContent = opt.label;
      btn.addEventListener("click", (ev) => {
        ev.preventDefault();
        ev.stopPropagation();
        menu.open = false;
        const autoLaunch = prefs.autoLaunchCommitActions === true;
        if (
          autoLaunch &&
          bridge &&
          typeof bridge.quickLaunchCommitAction === "function"
        ) {
          menu.classList.add("is-launching");
          const prevText = labelSpan.textContent;
          labelSpan.textContent = "Launching\u2026";
          bridge
            .quickLaunchCommitAction({
              preset: opt.id,
              session_id: actions.session_id || "",
              run_id: actions.run_id || "",
              hostname: actions.hostname || "",
              harness: actions.harness || "",
              workspace: actions.workspace || "",
              branch: actions.branch || "",
            })
            .then((res) => {
              menu.classList.remove("is-launching");
              if (res && res.ok) {
                menu.classList.add("is-launched");
                labelSpan.textContent = "Launched \u2713";
                setTimeout(() => {
                  menu.classList.remove("is-launched");
                  labelSpan.textContent = prevText || "Commit ready";
                }, 2200);
                return;
              }
              labelSpan.textContent = prevText || "Commit ready";
              if (bridge && typeof bridge.openExternal === "function") {
                bridge.openExternal(opt.open_url);
              }
            })
            .catch(() => {
              menu.classList.remove("is-launching");
              labelSpan.textContent = prevText || "Commit ready";
              if (bridge && typeof bridge.openExternal === "function") {
                bridge.openExternal(opt.open_url);
              }
            });
          return;
        }
        if (bridge && typeof bridge.openExternal === "function") {
          bridge.openExternal(opt.open_url);
        }
      });
      panel.appendChild(btn);
    }

    const sep = document.createElement("div");
    sep.className = "agent-commit-ready-sep";
    panel.appendChild(sep);

    const autoLabel = document.createElement("label");
    autoLabel.className = "agent-commit-ready-auto";
    autoLabel.title = "Immediately launch the commit action without opening the Launch tab";
    const cb = document.createElement("input");
    cb.type = "checkbox";
    cb.setAttribute("data-commit-auto-launch", "");
    cb.checked = prefs.autoLaunchCommitActions === true;
    cb.addEventListener("click", (ev) => ev.stopPropagation());
    cb.addEventListener("change", (ev) => {
      ev.stopPropagation();
      const nextVal = !!cb.checked;
      prefs.autoLaunchCommitActions = nextVal;
      syncDesktopCommitAutoLaunchCheckboxes();
      if (bridge && typeof bridge.updateSettings === "function") {
        bridge.updateSettings({ autoLaunchCommitActions: nextVal });
      }
    });
    const autoText = document.createElement("span");
    autoText.textContent = "Auto-launch without opening UI";
    autoLabel.appendChild(cb);
    autoLabel.appendChild(autoText);
    panel.appendChild(autoLabel);

    menu.appendChild(panel);
    return menu;
  }

  function pad2(n) {
    return n < 10 ? "0" + n : String(n);
  }

  function formatLiveDuration(ms, running) {
    if (!(ms > 0)) ms = 0;
    if (!running && ms > 0 && ms < 1000) return "<1s";
    const sec = Math.floor(ms / 1000);
    if (sec < 60) return sec + "s";
    if (sec < 3600) return Math.floor(sec / 60) + "m " + pad2(sec % 60) + "s";
    const h = Math.floor(sec / 3600);
    const m = Math.floor((sec % 3600) / 60);
    return running
      ? h + "h " + pad2(m) + "m " + pad2(sec % 60) + "s"
      : h + "h " + pad2(m) + "m";
  }

  const dock = document.querySelector("[data-agent-dock]");
  const shotPop = document.querySelector("[data-shot-pop]");
  const shotHead = shotPop ? shotPop.querySelector(".agent-shot-head") : null;
  const shotDot = document.querySelector("[data-shot-dot]");
  const shotTitle = document.querySelector("[data-shot-title]");
  const shotTitleExpand = document.querySelector("[data-shot-title-expand]");
  const shotHarnessBtn = document.querySelector("[data-shot-harness]");
  const shotHarnessCliBtn = document.querySelector("[data-shot-harness-cli]");
  const shotLinkBtn = document.querySelector("[data-shot-link]");
  const shotClose = document.querySelector("[data-shot-close]");
  const shotWatchtowerEl = document.querySelector("[data-shot-watchtower]");
  const shotQuestionEl = document.querySelector("[data-shot-question]");
  const shotThumbWrap = document.querySelector("[data-shot-thumb-wrap]");
  const shotImg = document.querySelector("[data-shot-img]");
  const shotSeq = document.querySelector("[data-shot-seq]");
  const shotFoot = shotPop ? shotPop.querySelector(".agent-shot-foot") : null;
  const shotActionsEl = shotPop ? shotPop.querySelector(".agent-shot-actions") : null;
  const shotCaption = document.querySelector("[data-shot-caption]");
  const shotCaptionExpand = document.querySelector("[data-shot-caption-expand]");
  const shotTokens = document.querySelector("[data-shot-tokens]");

  const dotPopover = document.querySelector("[data-dot-popover]");
  const popSessionList = document.querySelector("[data-pop-session-list]");
  const expandedTextMap = Object.create(null);
  const promptTooltip = document.querySelector("[data-prompt-tooltip]");

  const panel = document.querySelector("[data-dock-panel]");
  const panelResizeHandle = document.querySelector("[data-panel-resize]");
  const panelBody = document.querySelector("[data-panel-body]");
  const dockTabs = document.querySelector("[data-dock-tabs]");
  const tabLiveBtn = document.querySelector('[data-dock-tab="live"]');
  const tabBgBtn = document.querySelector('[data-dock-tab="background"]');
  const tabPluginsBtn = document.querySelector('[data-dock-tab="plugins"]');
  const tabMutedBtn = document.querySelector('[data-dock-tab="muted"]');
  const tabLiveCount = document.querySelector("[data-tab-live-count]");
  const tabBgCount = document.querySelector("[data-tab-bg-count]");
  const tabPluginsCount = document.querySelector("[data-tab-plugins-count]");
  const tabMutedCount = document.querySelector("[data-tab-muted-count]");
  const livePip = document.querySelector("[data-live-pip]");
  const panelCounts = document.querySelector("[data-panel-counts]");
  const notifToggleBtn = document.querySelector("[data-notif-toggle]");
  const notifDrawer = document.querySelector("[data-notif-drawer]");
  const notifSummaryEl = document.querySelector("[data-notif-summary]");
  const notifPresetBtns = Array.from(document.querySelectorAll("[data-notif-preset]"));
  const notifStageInputs = Array.from(document.querySelectorAll("[data-notif-stage]"));
  const notifSurfaceFlashInput = document.querySelector('[data-notif-option="question_surface_flash"]');
  const notifOpenSettingsBtn = document.querySelector("[data-notif-open-settings]");
  const nextDisplayBtn = document.querySelector("[data-next-display]");
  const openSettingsBtn = document.querySelector("[data-open-settings]");
  const collapseBtn = document.querySelector("[data-dock-collapse]");
  const statusBanner = document.querySelector("[data-status-banner]");
  const statusText = document.querySelector("[data-status-text]");
  const bannerCfgBtn = document.querySelector("[data-banner-cfg]");
  const staleServerBanner = document.querySelector("[data-stale-server-banner]");
  const staleServerText = document.querySelector("[data-stale-server-text]");
  const restartServerBtn = document.querySelector("[data-restart-server-btn]");
  const questionsSection = document.querySelector("[data-questions-section]");
  const questionsList = document.querySelector("[data-questions-list]");
  const questionsCount = document.querySelector("[data-questions-count]");
  const watchtowerSection = document.querySelector("[data-watchtower-section]");
  const watchtowerList = document.querySelector("[data-watchtower-list]");
  const watchtowerCount = document.querySelector("[data-watchtower-count]");
  const runningSection = document.querySelector("[data-running-section]");
  const runningList = document.querySelector("[data-running-list]");
  const doneSection = document.querySelector("[data-done-section]");
  const doneList = document.querySelector("[data-done-list]");
  const clearDoneBtn = document.querySelector("[data-clear-done]");
  const pluginsUpsellEl = document.querySelector("[data-plugins-upsell]");
  const upsellCloudBtn = document.querySelector("[data-upsell-cloud]");
  const upsellSelfHostBtn = document.querySelector("[data-upsell-selfhost]");
  const upsellSettingsBtn = document.querySelector("[data-upsell-settings]");
  const emptyEl = document.querySelector("[data-dock-empty]");
  const toggleBtn = document.querySelector("[data-dock-toggle]");
  const dockRail = document.querySelector("[data-dock-rail]");
  const dockDragGrip = document.querySelector("[data-dock-drag]");
  const panelHead = panel ? panel.querySelector(".agent-panel-head") : null;
  const railDoneCount = document.querySelector("[data-rail-done-count]");
  const railWarn = document.querySelector("[data-rail-warn]");
  const railQuota = document.querySelector("[data-rail-quota]");
  const railDots = document.querySelector("[data-rail-dots]");
  const quotaBanner = document.querySelector("[data-quota-banner]");
  const quotaBannerTitle = document.querySelector("[data-quota-banner-title]");
  const quotaBannerDetail = document.querySelector("[data-quota-banner-detail]");
  const quotaBannerCTA = document.querySelector("[data-quota-banner-cta]");
  const dockQuota = document.querySelector("[data-dock-quota]");
  const quotaPlan = document.querySelector("[data-quota-plan]");
  const quotaNums = document.querySelector("[data-quota-nums]");
  const quotaLink = document.querySelector("[data-quota-link]");
  const quotaTrack = document.querySelector("[data-quota-track]");
  const quotaFill = document.querySelector("[data-quota-fill]");

  let expanded = false;
  let notifDrawerOpen = false;
  let initialized = false;
  const bootTimeMs = Date.now();
  let serverNotifySquads = true;
  let serverNotifyTeams = true;
  let activeTab = "live";
  let serverMode = "";
  let hasReceivedPayload = false;
  let connectedApiUrl = "";
  let connectedHasToken = false;
  let connectedIsLoopbackApi = false;
  let currentQuota = null;
  let quotaPulseUntil = 0;
  let agentsByID = {};
  let runningOrder = [];
  let doneOrder = [];
  let doneByID = {};
  let pluginsRunningByID = {};
  let pluginsRunningOrder = [];
  let pluginsDoneByID = {};
  let pluginsDoneOrder = [];
  let watchtowerAlerts = [];
  let watchtowerAlertsByID = {};
  const seenWatchtowerAlertIDs = {};
  const pendingWatchtowerActions = {};
  const watchtowerActionErrors = {};
  const optimisticResolvedWatchtower = {};
  let userQuestions = [];
  let userQuestionsByID = {};
  const seenUserQuestionIDs = {};
  const pendingUserQuestionSubmits = {};
  const userQuestionErrors = {};
  const optimisticResolvedQuestions = {};
  const userQuestionDrafts = {};
  const QUESTION_HANDOFF_SUPPRESS_MS = 90000;
  const QUESTION_ANSWERED_TRACK_MS = 60000;
  let serverClockOffsetMs = 0;
  const handedOffQuestionRuns = {};
  const answeredUserQuestionIDs = {};
  const clientExpiredUserQuestionIDs = {};
  let flashQuestionID = "";
  let flashQuestionRenderSig = "";
  const animByID = {};
  const clearedDoneIDs = {};
  const clearedDonePluginIDs = {};
  const expandedSessions = {};
  const pendingSessionActions = {};
  const sessionActionErrors = {};
  const manualMovedIDs = {};
  const manualBgOverrides = {};
  let panelPointerDown = false;
  let panelPointerHoldTimer = null;
  let panelPointerFlushTimer = null;
  let deferredRenderPending = false;
  let previewAgent = null;
  let previewExpireTimer = null;
  let previewStageTimer = null;

  function clearPanelPointerHold() {
    panelPointerDown = false;
    if (panelPointerHoldTimer) {
      clearTimeout(panelPointerHoldTimer);
      panelPointerHoldTimer = null;
    }
    if (panelPointerFlushTimer) {
      clearTimeout(panelPointerFlushTimer);
      panelPointerFlushTimer = null;
    }
  }

  function schedulePanelPointerRelease() {
    if (!panelPointerDown) return;
    if (panelPointerHoldTimer) {
      clearTimeout(panelPointerHoldTimer);
      panelPointerHoldTimer = null;
    }
    if (panelPointerFlushTimer) return;
    panelPointerFlushTimer = setTimeout(() => {
      panelPointerFlushTimer = null;
      panelPointerDown = false;
      if (deferredRenderPending) {
        deferredRenderPending = false;
        renderAll(true);
      }
    }, 0);
  }

  function sessionStateKey(sessionKey, tab) {
    return (tab || activeTab) + ":" + String(sessionKey || "");
  }

  function isSessionExpanded(sessionKey, tab) {
    return !!expandedSessions[sessionStateKey(sessionKey, tab)];
  }

  function setSessionExpandedState(sessionKey, on, tab) {
    if (!sessionKey) return;
    const k = sessionStateKey(sessionKey, tab);
    if (on) expandedSessions[k] = true;
    else delete expandedSessions[k];
    renderAll(true);
    if (!dotPopover.hidden) reportLayoutState();
  }

  function toggleSessionExpandedState(sessionKey, tab) {
    if (!sessionKey) return;
    setSessionExpandedState(sessionKey, !isSessionExpanded(sessionKey, tab), tab);
  }

  let activeHoverRunID = "";
  let activeAnchorEl = null;
  let hoverCloseTimer = null;
  let localHostname = "";

  let flashRunID = "";
  let flashAlertID = "";
  let flashOpenUrl = "";
  let flashHarnessAction = null;
  let flashHideTimer = null;
  let flashHovered = false;
  let popTransitionTimer = null;

  let tipRunID = "";
  let tipSlot = "";
  let tipAnchorEl = null;
  let tipCloseTimer = null;

  function normalizeHostName(raw) {
    return String(raw || "")
      .trim()
      .toLowerCase()
      .replace(/\.+$/, "")
      .replace(/\.local$/i, "");
  }

  function compactHarnessLabel(label) {
    const s = String(label || "").trim();
    if (!s) return "Harness";
    if (s === "Claude Code") return "Claude";
    if (s === "VS Code Insiders") return "VS Code";
    if (s === "Antigravity IDE") return "Antigravity";
    return s;
  }

  function sanitizeCopyCli(raw) {
    const s = String(raw || "").trim();
    if (!s || s.length > 512 || /[\u0000-\u001f\u007f]/.test(s)) return "";
    return s;
  }

  function resolveAgentHarnessAction(agent) {
    if (!agent || agent.is_preview) return null;
    const id = String(agent.harness_id || "").trim().toLowerCase();
    const label = String(agent.harness_label || "").trim();
    const url = String(agent.harness_url || "").trim();
    const webUrl = String(agent.harness_web_url || "").trim();
    const cli = sanitizeCopyCli(agent.harness_cli);
    const scope = String(agent.harness_scope || "local").trim().toLowerCase();
    if (!url && !webUrl && !cli) return null;

    const displayLabel = label || (id ? id[0].toUpperCase() + id.slice(1) : "Harness");
    const shortLabel = compactHarnessLabel(displayLabel);
    const agentHost = normalizeHostName(agent.hostname);
    const myHost = normalizeHostName(localHostname);
    const remoteHost = scope === "local" && !!agentHost && !!myHost && agentHost !== myHost;

    if (remoteHost) {
      if (!cli) return null;
      return {
        id,
        label: displayLabel,
        shortText: shortLabel + " \u29c9",
        buttonText: "Copy " + shortLabel,
        title: "Running on " + agent.hostname + " \u2014 copy resume command: " + cli,
        copyTip: "Copy " + displayLabel + " resume command (on " + agent.hostname + ") \u2014 " + cli,
        mode: "copy",
        url: "",
        webUrl: "",
        cli,
        workspace: String(agent.workspace || ""),
        conversationId: String(agent.conversation_id || ""),
        sessionId: String(agent.session_id || ""),
        scope,
      };
    }

    if (!url && !webUrl) {
      return {
        id,
        label: displayLabel,
        shortText: shortLabel + " \u29c9",
        buttonText: "Copy " + shortLabel,
        title: "Copy resume command for " + displayLabel + ": " + cli,
        copyTip: "Copy " + displayLabel + " resume command \u2014 " + cli,
        mode: "copy",
        url: "",
        webUrl: "",
        cli,
        workspace: String(agent.workspace || ""),
        conversationId: String(agent.conversation_id || ""),
        sessionId: String(agent.session_id || ""),
        scope,
      };
    }

    const detail = agent.workspace || (scope === "cloud" ? agent.conversation_id : "") || "";
    const title = "Open in " + displayLabel + (detail ? " \u00b7 " + detail : "") + (cli ? " (Alt-click to copy CLI)" : "");
    return {
      id,
      label: displayLabel,
      shortText: shortLabel + " \u2197",
      buttonText: shortLabel + " \u2197",
      title,
      copyTip: cli ? "Copy " + displayLabel + " resume command \u2014 " + cli : "",
      mode: "open",
      url,
      webUrl,
      cli,
      workspace: String(agent.workspace || ""),
      conversationId: String(agent.conversation_id || ""),
      sessionId: String(agent.session_id || ""),
      scope,
    };
  }

  function harnessActionSignature(action) {
    if (!action) return "";
    return [action.id, action.mode, action.url, action.webUrl, action.cli].join("|");
  }

  function flashButtonCopied(btnEl, restoreText, copiedText) {
    if (!btnEl) return;
    const orig = restoreText || btnEl.getAttribute("data-orig-label") || btnEl.textContent || "";
    btnEl.setAttribute("data-orig-label", orig);
    btnEl.classList.add("is-copied");
    btnEl.textContent = copiedText || "Copied cmd \u2713";
    if (btnEl._copyTimer) clearTimeout(btnEl._copyTimer);
    btnEl._copyTimer = setTimeout(() => {
      btnEl.classList.remove("is-copied");
      btnEl.textContent = orig;
      btnEl._copyTimer = null;
    }, 1800);
  }

  async function triggerHarnessAction(action, btnEl, opts) {
    if (!action || !bridge || typeof bridge.openHarness !== "function") return;
    const cli = sanitizeCopyCli(action.cli);
    const forceCopy = !!(opts && opts.forceCopy);
    if (forceCopy && !cli) return;
    if (!forceCopy && action.mode === "copy" && !cli) return;
    const copiedText = (opts && opts.copiedText) || "";
    const orig = btnEl ? btnEl.getAttribute("data-orig-label") || btnEl.textContent : "";
    try {
      const res = await bridge.openHarness({
        id: action.id,
        url: forceCopy ? "" : action.url,
        webUrl: forceCopy ? "" : action.webUrl,
        cli,
        workspace: action.workspace,
        conversationId: action.conversationId,
        sessionId: action.sessionId,
        mode: forceCopy ? "copy" : action.mode,
      });
      if (res && res.ok && res.method === "copied") {
        flashButtonCopied(btnEl, orig, copiedText);
      }
    } catch (_e) {}
  }

  function applyHarnessCliCopyBtn(btnEl, action) {
    if (!btnEl) return;
    const cli = action && action.mode === "open" ? sanitizeCopyCli(action.cli) : "";
    if (!cli) {
      btnEl.hidden = true;
      btnEl.removeAttribute("data-harness-id");
      btnEl.removeAttribute("data-harness-cli");
      btnEl.removeAttribute("data-copy-tip");
      btnEl.removeAttribute("title");
      btnEl.removeAttribute("aria-label");
      if (tipAnchorEl === btnEl) hidePromptTooltip(true);
      return;
    }
    const tip = action.copyTip || "Copy " + action.label + " resume command \u2014 " + cli;
    btnEl.setAttribute("data-orig-label", "\u29c9");
    if (!btnEl.classList.contains("is-copied")) {
      btnEl.textContent = "\u29c9";
    }
    btnEl.title = tip;
    btnEl.setAttribute("aria-label", tip);
    btnEl.setAttribute("data-copy-tip", tip);
    btnEl.setAttribute("data-harness-id", action.id || "");
    btnEl.setAttribute("data-harness-cli", cli);
    btnEl.hidden = false;
  }

  function applyHarnessButton(btnEl, action, useButtonText) {
    if (!btnEl) return;
    if (!action) {
      btnEl.hidden = true;
      btnEl.removeAttribute("data-harness-id");
      btnEl.removeAttribute("data-harness-url");
      btnEl.removeAttribute("data-harness-mode");
      btnEl.removeAttribute("data-copy-tip");
      btnEl.removeAttribute("title");
      btnEl.removeAttribute("aria-label");
      if (tipAnchorEl === btnEl) hidePromptTooltip(true);
      return;
    }
    const labelTxt = useButtonText ? action.buttonText : action.shortText;
    btnEl.setAttribute("data-orig-label", labelTxt);
    if (!btnEl.classList.contains("is-copied")) {
      btnEl.textContent = labelTxt;
    }
    btnEl.title = action.title;
    btnEl.setAttribute("aria-label", action.title);
    btnEl.setAttribute("data-harness-id", action.id || "");
    btnEl.setAttribute("data-harness-url", action.url || action.webUrl || "");
    btnEl.setAttribute("data-harness-mode", action.mode || "open");
    const copyTip = action.mode === "copy" && sanitizeCopyCli(action.cli) ? (action.copyTip || action.title) : "";
    if (copyTip) {
      btnEl.setAttribute("data-copy-tip", copyTip);
    } else {
      btnEl.removeAttribute("data-copy-tip");
      if (tipAnchorEl === btnEl) hidePromptTooltip(true);
    }
    btnEl.hidden = false;
  }

  let isResizingPanel = false;
  let isDraggingDock = false;
  let screenWorkArea = null;
  let connectedDisplays = [];
  let activeDisplayId = "";
  let suppressNextClickUntil = 0;

  function updateScreenWorkArea(wa) {
    if (
      wa &&
      typeof wa === "object" &&
      Number.isFinite(Number(wa.width)) &&
      Number.isFinite(Number(wa.height)) &&
      Number(wa.width) > 0 &&
      Number(wa.height) > 0
    ) {
      screenWorkArea = {
        x: Number(wa.x) || 0,
        y: Number(wa.y) || 0,
        width: Number(wa.width),
        height: Number(wa.height),
      };
    }
  }

  function findNextDisplayTarget() {
    if (!Array.isArray(connectedDisplays) || connectedDisplays.length <= 1) return null;
    const curId = String(activeDisplayId || "");
    const idx = connectedDisplays.findIndex((d) => d && String(d.id) === curId);
    const nextIdx = idx >= 0 ? (idx + 1) % connectedDisplays.length : 0;
    return connectedDisplays[nextIdx] || null;
  }

  function updateDisplayMeta(meta) {
    if (!meta || typeof meta !== "object") return;
    if (meta.workArea) updateScreenWorkArea(meta.workArea);
    if (Array.isArray(meta.displays)) {
      connectedDisplays = meta.displays;
    }
    if (typeof meta.activeDisplayId === "string") {
      activeDisplayId = meta.activeDisplayId;
    }
    if (nextDisplayBtn) {
      const next = findNextDisplayTarget();
      if (next) {
        const label = next.shortLabel || next.name || "next monitor";
        nextDisplayBtn.hidden = false;
        nextDisplayBtn.title = `Move to ${label}`;
        nextDisplayBtn.setAttribute("aria-label", `Move to ${label}`);
      } else {
        nextDisplayBtn.hidden = true;
      }
    }
  }

  function pointerToNormalizedWorkArea(ev) {
    const wa = screenWorkArea;
    const sx = Number(ev.screenX);
    const sy = Number(ev.screenY);
    const cx = Number(ev.clientX);
    const cy = Number(ev.clientY);
    const hasScreenCoords =
      wa &&
      Number.isFinite(sx) &&
      Number.isFinite(sy) &&
      (sx !== 0 || sy !== 0 || (cx === 0 && cy === 0));
    if (hasScreenCoords) {
      return {
        relX: (sx - wa.x) / wa.width,
        relY: (sy - wa.y) / wa.height,
      };
    }
    const vw = Math.max(1, window.innerWidth || 1280);
    const vh = Math.max(1, window.innerHeight || 800);
    return {
      relX: (Number.isFinite(cx) ? cx : 0) / vw,
      relY: (Number.isFinite(cy) ? cy : 0) / vh,
    };
  }

  function reportLayoutState() {
    bridge.setLayoutState({
      expanded: expanded,
      popover: !dotPopover.hidden,
      flash: !shotPop.hidden,
      resizing: isResizingPanel,
      dragging: isDraggingDock,
    });
  }

  if (panelResizeHandle && panel) {
    let resizeStartScreenX = 0;
    let resizeStartWidth = DEFAULT_PANEL_WIDTH;
    let resizeCurrentWidth = DEFAULT_PANEL_WIDTH;

    panelResizeHandle.addEventListener("pointerdown", (ev) => {
      if (ev.button !== 0) return;
      ev.preventDefault();
      ev.stopPropagation();
      resizeStartScreenX = ev.screenX;
      resizeStartWidth = clampPanelWidth(prefs.panelWidthPx);
      resizeCurrentWidth = resizeStartWidth;
      isResizingPanel = true;
      panel.classList.add("is-resizing");
      if (typeof panelResizeHandle.setPointerCapture === "function") {
        try {
          panelResizeHandle.setPointerCapture(ev.pointerId);
        } catch (_e) {}
      }
      lastInteractive = true;
      bridge.setInteractive(true);
      reportLayoutState();
    });

    panelResizeHandle.addEventListener("pointermove", (ev) => {
      if (!isResizingPanel) return;
      const edge = sanitizeDockEdge(prefs.dockEdge);
      const delta =
        edge === "right"
          ? resizeStartScreenX - ev.screenX
          : ev.screenX - resizeStartScreenX;
      const nextW = clampPanelWidth(resizeStartWidth + delta);
      if (nextW !== resizeCurrentWidth) {
        resizeCurrentWidth = nextW;
        prefs.panelWidthPx = nextW;
        document.documentElement.style.setProperty("--dock-panel-width", nextW + "px");
      }
    });

    const finishPanelResize = (ev) => {
      if (!isResizingPanel) return;
      isResizingPanel = false;
      panel.classList.remove("is-resizing");
      if (ev && typeof panelResizeHandle.releasePointerCapture === "function") {
        try {
          panelResizeHandle.releasePointerCapture(ev.pointerId);
        } catch (_e) {}
      }
      const finalW = clampPanelWidth(resizeCurrentWidth);
      prefs.panelWidthPx = finalW;
      document.documentElement.style.setProperty("--dock-panel-width", finalW + "px");
      if (bridge && typeof bridge.updateSettings === "function") {
        bridge.updateSettings({ panelWidthPx: finalW });
      }
      reportLayoutState();
      if (ev && typeof ev.clientX === "number" && typeof ev.clientY === "number") {
        const hit = checkInteractiveAt(ev.clientX, ev.clientY);
        lastInteractive = hit;
        bridge.setInteractive(hit);
      }
    };

    panelResizeHandle.addEventListener("pointerup", finishPanelResize);
    panelResizeHandle.addEventListener("pointercancel", finishPanelResize);
    panelResizeHandle.addEventListener("dblclick", (ev) => {
      ev.preventDefault();
      ev.stopPropagation();
      prefs.panelWidthPx = DEFAULT_PANEL_WIDTH;
      document.documentElement.style.setProperty("--dock-panel-width", DEFAULT_PANEL_WIDTH + "px");
      if (bridge && typeof bridge.updateSettings === "function") {
        bridge.updateSettings({ panelWidthPx: DEFAULT_PANEL_WIDTH });
      }
    });
  }

  // Drag-move widget along the current edge or snap to any screen edge (right | left | top | bottom)
  {
    const DRAG_THRESHOLD_PX = 5;
    let dragPending = false;
    let dragMoved = false;
    let dragStartClientX = 0;
    let dragStartClientY = 0;
    let dragPointerId = null;
    let dragCaptureEl = null;

    const canStartDockDrag = (ev) => {
      if (ev.button !== 0 || prefs.dockLocked === true || isResizingPanel) return false;
      const target = ev.target;
      if (!target || typeof target.closest !== "function") return false;
      if (target.closest("[data-dock-drag]")) return true;
      if (target.closest("button, a, input, select, textarea, [data-rail-warn], [data-panel-resize]")) {
        return false;
      }
      return !!(target.closest("[data-dock-rail]") || target.closest(".agent-panel-head"));
    };

    const onDockDragMove = (ev) => {
      if (!dragPending) return;
      if (dragPointerId != null && ev.pointerId != null && ev.pointerId !== dragPointerId) return;
      if (!dragMoved) {
        const dist = Math.hypot(
          (Number(ev.clientX) || 0) - dragStartClientX,
          (Number(ev.clientY) || 0) - dragStartClientY
        );
        if (dist < DRAG_THRESHOLD_PX) return;
        dragMoved = true;
        isDraggingDock = true;
        if (dock) dock.classList.add("is-dragging");
        hideDotPopover(true);
        hidePromptTooltip(true);
        if (dragCaptureEl && dragPointerId != null && typeof dragCaptureEl.setPointerCapture === "function") {
          try {
            dragCaptureEl.setPointerCapture(dragPointerId);
          } catch (_e) {}
        }
        lastInteractive = true;
        bridge.setInteractive(true);
        reportLayoutState();
      }
      const norm = pointerToNormalizedWorkArea(ev);
      const next = computeDockDragPlacement(norm.relX, norm.relY, prefs.dockEdge);
      if (next.dockEdge !== prefs.dockEdge || next.dockOffsetPct !== prefs.dockOffsetPct) {
        prefs.dockEdge = next.dockEdge;
        prefs.dockOffsetPct = next.dockOffsetPct;
        applyDockPositionToDom();
      }
    };

    const finishDockDrag = (ev) => {
      if (!dragPending) return;
      if (ev && dragPointerId != null && ev.pointerId != null && ev.pointerId !== dragPointerId) return;
      const wasDragging = isDraggingDock;
      dragPending = false;
      dragMoved = false;
      window.removeEventListener("pointermove", onDockDragMove);
      window.removeEventListener("pointerup", finishDockDrag);
      window.removeEventListener("pointercancel", finishDockDrag);
      if (dragCaptureEl && dragPointerId != null && typeof dragCaptureEl.releasePointerCapture === "function") {
        try {
          dragCaptureEl.releasePointerCapture(dragPointerId);
        } catch (_e) {}
      }
      dragPointerId = null;
      dragCaptureEl = null;
      if (!wasDragging) return;
      isDraggingDock = false;
      if (dock) dock.classList.remove("is-dragging");
      suppressNextClickUntil = Date.now() + 250;
      const finalEdge = sanitizeDockEdge(prefs.dockEdge);
      const finalOffset = clampDockOffsetPct(prefs.dockOffsetPct, 50);
      prefs.dockEdge = finalEdge;
      prefs.dockOffsetPct = finalOffset;
      applyDockPositionToDom();
      if (bridge && typeof bridge.updateSettings === "function") {
        bridge.updateSettings({ dockEdge: finalEdge, dockOffsetPct: finalOffset });
      }
      reportLayoutState();
      if (ev && typeof ev.clientX === "number" && typeof ev.clientY === "number") {
        const hit = checkInteractiveAt(ev.clientX, ev.clientY);
        lastInteractive = hit;
        bridge.setInteractive(hit);
      }
    };

    const onDockDragStart = (ev) => {
      if (!canStartDockDrag(ev)) return;
      if (ev.target && ev.target.closest("[data-dock-drag]")) {
        ev.preventDefault();
      }
      dragPending = true;
      dragMoved = false;
      dragStartClientX = Number(ev.clientX) || 0;
      dragStartClientY = Number(ev.clientY) || 0;
      dragPointerId = ev.pointerId != null ? ev.pointerId : null;
      dragCaptureEl = ev.currentTarget;
      window.addEventListener("pointermove", onDockDragMove);
      window.addEventListener("pointerup", finishDockDrag);
      window.addEventListener("pointercancel", finishDockDrag);
    };

    if (dockRail) dockRail.addEventListener("pointerdown", onDockDragStart);
    if (panelHead) panelHead.addEventListener("pointerdown", onDockDragStart);
    if (dockDragGrip) {
      dockDragGrip.addEventListener("dblclick", (ev) => {
        if (prefs.dockLocked === true) return;
        ev.preventDefault();
        ev.stopPropagation();
        prefs.dockOffsetPct = 50;
        applyDockPositionToDom();
        if (bridge && typeof bridge.updateSettings === "function") {
          bridge.updateSettings({ dockOffsetPct: 50 });
        }
      });
    }
    if (dock) {
      dock.addEventListener(
        "click",
        (ev) => {
          if (Date.now() < suppressNextClickUntil) {
            ev.preventDefault();
            ev.stopPropagation();
          }
        },
        true
      );
    }
  }

  function openAgentStep(agent) {
    if (!agent || agent.is_preview) return;
    const url = resolveAgentStepURL(agent, isAgentWaitingForUser(agent));
    bridge.openExternal(url);
  }

  function openAgentSession(group) {
    if (!group || group.isPreview) return;
    bridge.openExternal(group.openUrl || "/app/sessions");
  }

  function setExpanded(next) {
    expanded = !!next;
    dock.setAttribute("data-expanded", expanded ? "true" : "false");
    toggleBtn.setAttribute("aria-expanded", expanded ? "true" : "false");
    panel.hidden = !expanded;
    if (expanded) {
      hideDotPopover(true);
      syncExpandButtons(panel);
    } else if (
      tipSlot === "action-tip" ||
      tipSlot === "plugin-tip" ||
      (tipSlot === "copy-tip" &&
        (String(tipRunID).startsWith("copy:session-") ||
          String(tipRunID).startsWith("copy:row-")))
    ) {
      hidePromptTooltip(true);
    }
    reportLayoutState();
  }

  function setNotifDrawerOpen(next) {
    notifDrawerOpen = !!next;
    if (notifDrawer) notifDrawer.hidden = !notifDrawerOpen;
    if (notifToggleBtn) {
      notifToggleBtn.classList.toggle("is-open", notifDrawerOpen);
      notifToggleBtn.setAttribute("aria-expanded", notifDrawerOpen ? "true" : "false");
    }
  }

  function syncNotifDrawerUi() {
    const preset = detectNotificationPreset(prefs);
    const summary = formatNotificationSummary(prefs);
    const filtered = preset !== "all" && summary !== "Default";
    if (notifSummaryEl) notifSummaryEl.textContent = summary;
    if (notifToggleBtn) {
      notifToggleBtn.title = filtered
        ? "Tune live notifications (" + summary + ")"
        : "Tune live notifications";
    }
    for (const btn of notifPresetBtns) {
      const name = btn.getAttribute("data-notif-preset");
      const isAct = name === preset;
      btn.classList.toggle("is-active", isAct);
      btn.setAttribute("aria-pressed", isAct ? "true" : "false");
    }
    const popMaster = prefs.shotPopupEnabled !== false;
    const stageState = {
      start: (popMaster && prefs.startPopupsEnabled === true) || prefs.startFlashEnabled !== false,
      question: (popMaster && prefs.questionPopupsEnabled !== false) || prefs.questionFlashEnabled !== false,
      done: (popMaster && prefs.donePopupsEnabled === true) || prefs.doneFlashEnabled !== false,
      shot: (popMaster && prefs.screenshotPopupsEnabled !== false) || prefs.shotBlinkEnabled !== false,
    };
    for (const inp of notifStageInputs) {
      const stage = inp.getAttribute("data-notif-stage");
      if (stage && Object.prototype.hasOwnProperty.call(stageState, stage)) {
        inp.checked = !!stageState[stage];
      }
    }
    if (notifSurfaceFlashInput) {
      notifSurfaceFlashInput.checked = prefs.questionSurfaceFlashEnabled === true;
    }
  }

  function pushQuickNotifPatch(patch) {
    if (!patch || typeof patch !== "object") return;
    applyPreferencesToDom(patch);
    renderAll();
    if (bridge && typeof bridge.updateSettings === "function") {
      bridge.updateSettings(patch);
    }
  }

  if (notifToggleBtn) {
    notifToggleBtn.addEventListener("click", () => {
      setNotifDrawerOpen(!notifDrawerOpen);
    });
  }
  if (notifOpenSettingsBtn) {
    notifOpenSettingsBtn.addEventListener("click", () => bridge.openSettingsWindow("notifications"));
  }
  for (const btn of notifPresetBtns) {
    btn.addEventListener("click", () => {
      const name = btn.getAttribute("data-notif-preset");
      const preset = NOTIFICATION_PRESETS[name];
      if (!preset) return;
      pushQuickNotifPatch({ ...preset });
    });
  }
  for (const inp of notifStageInputs) {
    inp.addEventListener("change", () => {
      const stage = inp.getAttribute("data-notif-stage");
      const on = !!inp.checked;
      const patch = {};
      if (stage === "start") {
        patch.startPopupsEnabled = on;
        patch.startFlashEnabled = on;
      } else if (stage === "question") {
        patch.questionPopupsEnabled = on;
        patch.questionFlashEnabled = on;
      } else if (stage === "done") {
        patch.donePopupsEnabled = on;
        patch.doneFlashEnabled = on;
      } else if (stage === "shot") {
        patch.screenshotPopupsEnabled = on;
        patch.shotBlinkEnabled = on;
      } else {
        return;
      }
      if (on && !prefs.shotPopupEnabled) {
        patch.startPopupsEnabled = stage === "start";
        patch.questionPopupsEnabled = stage === "question";
        patch.donePopupsEnabled = stage === "done";
        patch.screenshotPopupsEnabled = stage === "shot";
        patch.shotPopupEnabled = true;
      }
      pushQuickNotifPatch(patch);
    });
  }
  if (notifSurfaceFlashInput) {
    notifSurfaceFlashInput.addEventListener("change", () => {
      pushQuickNotifPatch({
        questionSurfaceFlashEnabled: !!notifSurfaceFlashInput.checked,
      });
    });
  }

  toggleBtn.addEventListener("click", () => setExpanded(!expanded));
  collapseBtn.addEventListener("click", () => setExpanded(false));
  if (nextDisplayBtn) {
    nextDisplayBtn.addEventListener("click", () => {
      const next = findNextDisplayTarget();
      if (!next || !bridge || typeof bridge.updateSettings !== "function") return;
      bridge.updateSettings({ dockDisplayId: String(next.id) });
    });
  }
  openSettingsBtn.addEventListener("click", () => bridge.openSettingsWindow());
  bannerCfgBtn.addEventListener("click", () => bridge.openSettingsWindow());
  let restartingLocalServer = false;
  function applyStaleServerBanner(stale) {
    if (!staleServerBanner || !staleServerText || !restartServerBtn) return;
    if (stale && stale.runningVersion && stale.expectedVersion) {
      staleServerText.textContent =
        stale.detail ||
        `Local 23step serve is v${stale.runningVersion} (Overlay is v${stale.expectedVersion}). Restart it so new features work.`;
      restartServerBtn.disabled = restartingLocalServer;
      restartServerBtn.textContent = restartingLocalServer ? "Restarting\u2026" : "Restart server";
      staleServerBanner.hidden = false;
    } else {
      restartingLocalServer = false;
      staleServerBanner.hidden = true;
    }
  }
  if (restartServerBtn) {
    restartServerBtn.addEventListener("click", () => {
      if (restartingLocalServer || !bridge || typeof bridge.restartLocalServer !== "function") return;
      restartingLocalServer = true;
      restartServerBtn.disabled = true;
      restartServerBtn.textContent = "Restarting\u2026";
      bridge
        .restartLocalServer()
        .then((res) => {
          restartingLocalServer = false;
          if (res && res.ok) {
            applyStaleServerBanner(res.staleServer || null);
          } else {
            restartServerBtn.disabled = false;
            restartServerBtn.textContent = "Restart server";
            if (staleServerText && res && res.error) {
              staleServerText.textContent = `Could not restart 23step serve: ${res.error}`;
            }
          }
        })
        .catch(() => {
          restartingLocalServer = false;
          restartServerBtn.disabled = false;
          restartServerBtn.textContent = "Restart server";
        });
    });
  }
  railWarn.addEventListener("click", () => bridge.openSettingsWindow());
  if (railQuota) {
    railQuota.addEventListener("click", () => setExpanded(true));
  }
  function openQuotaUpgrade() {
    const url =
      (currentQuota && (currentQuota.open_url || currentQuota.upgrade_url)) ||
      "/app/billing";
    bridge.openExternal(url);
  }
  if (quotaBannerCTA) {
    quotaBannerCTA.addEventListener("click", openQuotaUpgrade);
  }
  if (quotaLink) {
    quotaLink.addEventListener("click", openQuotaUpgrade);
  }

  function isSquadsNotifEnabled() {
    return prefs.notifySquads !== false && serverNotifySquads !== false;
  }
  function isTeamsNotifEnabled() {
    return prefs.notifyTeams !== false && serverNotifyTeams !== false;
  }
  function isBackgroundNotifEnabled() {
    return prefs.notifyBackground === true;
  }
  function isPluginsNotifEnabled() {
    return prefs.notifyPlugins === true;
  }
  function isScopeMuted(agent) {
    if (!agent || agent.is_preview || agent.is_mine) return false;
    const vis = agent.visibility || "private";
    if (vis === "squad" && !isSquadsNotifEnabled()) return true;
    if (vis === "team" && !isTeamsNotifEnabled()) return true;
    return false;
  }
  function agentTabFor(agent) {
    if (!agent || agent.is_preview) return "live";
    if (isScopeMuted(agent)) return "muted";
    if (agent.is_background) return "background";
    return "live";
  }
  function isAgentQuiet(agent) {
    if (!agent || agent.is_preview) return false;
    if (isScopeMuted(agent)) return true;
    if (agent.is_background && !isBackgroundNotifEnabled()) return true;
    return false;
  }
  function canShowShotPopupForAgent(agent) {
    if (!agent) return false;
    if (!prefs.shotPopupEnabled) return false;
    if (prefs.screenshotPopupsEnabled === false) return false;
    if (agent.is_preview) return true;
    if (isScopeMuted(agent)) return false;
    if (isPrivatePopupMuted(agent)) return false;
    if (agent.is_background && prefs.backgroundShotPopupEnabled === false) return false;
    return true;
  }
  function reconcileOpenShotPopWithPrefs() {
    for (const id of Object.keys(animByID)) {
      if (!animByID[id] || !animByID[id].pendingStartPopUntil) continue;
      if (!canShowStartPopup() || (agentsByID[id] && isPrivatePopupMuted(agentsByID[id]))) {
        animByID[id].pendingStartPopUntil = 0;
      }
    }
    if (dotPopover && !dotPopover.hidden && activeHoverRunID) {
      const hoverAg = lookupAgent(activeHoverRunID);
      if (hoverAg) renderDotPopoverContent(hoverAg);
    }
    if (!shotPop || shotPop.hidden) return;
    const curKind = shotPop.getAttribute("data-flash-kind");
    if (curKind === "security") {
      shotPop.classList.toggle("is-flash-red", prefs.questionSurfaceFlashEnabled === true);
      return;
    }
    if (curKind === "user_question") {
      if (!canShowQuestionPopup()) {
        hideShotPop();
        return;
      }
      shotPop.classList.toggle("is-flash-red", prefs.questionSurfaceFlashEnabled === true);
      return;
    }
    if (!prefs.shotPopupEnabled) {
      hideShotPop();
      return;
    }
    const curAgent = flashRunID ? lookupAgent(flashRunID) : null;
    if (curAgent && isPrivatePopupMuted(curAgent)) {
      hideShotPop();
      return;
    }
    if (curKind === "start" && !canShowStartPopup()) {
      hideShotPop();
      return;
    }
    if (curKind === "question" && !canShowQuestionPopup()) {
      hideShotPop();
      return;
    }
    if (curKind === "done" && !canShowDonePopup()) {
      hideShotPop();
      return;
    }
    if (curKind === "shot") {
      if (
        prefs.screenshotPopupsEnabled === false ||
        (curAgent && !canShowShotPopupForAgent(curAgent))
      ) {
        hideShotPop();
        return;
      }
      if (curAgent) syncShotPopDot(curAgent, Date.now(), { opening: false });
      return;
    }
    if (curAgent) {
      syncShotPopDot(curAgent, Date.now(), { opening: false });
      if (curKind === "question") {
        shotLinkBtn.textContent = questionActionLabel(curAgent);
        flashOpenUrl = curAgent.is_preview ? "" : resolveAgentStepURL(curAgent, true);
      }
    }
    if (
      curAgent &&
      shotThumbWrap &&
      !shotThumbWrap.hidden &&
      !canShowShotPopupForAgent(curAgent)
    ) {
      cancelShotFullUpgrade();
      shotThumbWrap.hidden = true;
    }
  }
  function formatBackgroundBadge(agent) {
    if (!agent || !agent.is_background) return "";
    const k = String(agent.background_kind || "").toLowerCase();
    if (k === "subagent") return "Subagent";
    if (k === "command") return "Bg cmd";
    if (k === "schedule") return "Scheduled";
    if (k === "workflow") return "Workflow";
    if (k === "swarm") return "Swarm";
    if (k === "wakeup") return "Wakeup";
    return "Background";
  }
  function setActiveTab(tab) {
    const nextTab =
      tab === "background" || tab === "plugins" || tab === "muted"
        ? tab
        : "live";
    if (
      nextTab !== activeTab &&
      !promptTooltip.hidden &&
      (tipSlot === "action-tip" ||
        (tipSlot === "plugin-tip" && !String(tipRunID).startsWith("tab:")) ||
        (tipSlot === "copy-tip" &&
          (String(tipRunID).startsWith("copy:session-") ||
            String(tipRunID).startsWith("copy:row-"))))
    ) {
      hidePromptTooltip(true);
    }
    activeTab = nextTab;
    renderAll(true);
  }
  if (tabLiveBtn) {
    tabLiveBtn.addEventListener("click", () => setActiveTab("live"));
  }
  if (tabBgBtn) {
    tabBgBtn.addEventListener("click", () => setActiveTab("background"));
  }
  if (tabPluginsBtn) {
    tabPluginsBtn.addEventListener("click", () => setActiveTab("plugins"));
  }
  if (tabMutedBtn) {
    tabMutedBtn.addEventListener("click", () => setActiveTab("muted"));
  }
  if (upsellCloudBtn) {
    upsellCloudBtn.addEventListener("click", () => {
      bridge.openExternal("https://23step.com");
    });
  }
  if (upsellSelfHostBtn) {
    upsellSelfHostBtn.addEventListener("click", () => {
      bridge.openExternal("https://open.23step.com/#self-host");
    });
  }
  if (upsellSettingsBtn) {
    upsellSettingsBtn.addEventListener("click", () => {
      bridge.openSettingsWindow();
    });
  }

  function isLoopbackUrlString(rawUrl) {
    try {
      const u = new URL(String(rawUrl || "").trim());
      if (u.protocol !== "http:" && u.protocol !== "https:") return false;
      const host = String(u.hostname || "").trim().toLowerCase().replace(/^\[|\]$/g, "");
      return host === "localhost" || host === "127.0.0.1" || host === "::1";
    } catch (_e) {
      return false;
    }
  }

  function isLocalServerMode() {
    if (serverMode === "local") return true;
    if (hasReceivedPayload) return false;
    return connectedIsLoopbackApi && !connectedHasToken;
  }

  function applyConnectionMeta(meta) {
    if (!meta || typeof meta !== "object") return false;
    let changed = false;
    if (typeof meta.apiUrl === "string") {
      const nextApi = meta.apiUrl.trim();
      if (nextApi !== connectedApiUrl) {
        connectedApiUrl = nextApi;
        hasReceivedPayload = false;
        serverMode = "";
        currentQuota = null;
        pluginsRunningByID = {};
        pluginsRunningOrder = [];
        pluginsDoneByID = {};
        pluginsDoneOrder = [];
        watchtowerAlerts = [];
        watchtowerAlertsByID = {};
        for (const k of Object.keys(seenWatchtowerAlertIDs)) delete seenWatchtowerAlertIDs[k];
        for (const k of Object.keys(pendingWatchtowerActions)) delete pendingWatchtowerActions[k];
        for (const k of Object.keys(watchtowerActionErrors)) delete watchtowerActionErrors[k];
        for (const k of Object.keys(optimisticResolvedWatchtower)) delete optimisticResolvedWatchtower[k];
        userQuestions = [];
        userQuestionsByID = {};
        serverClockOffsetMs = 0;
        flashQuestionRenderSig = "";
        for (const k of Object.keys(seenUserQuestionIDs)) delete seenUserQuestionIDs[k];
        for (const k of Object.keys(pendingUserQuestionSubmits)) delete pendingUserQuestionSubmits[k];
        for (const k of Object.keys(userQuestionErrors)) delete userQuestionErrors[k];
        for (const k of Object.keys(optimisticResolvedQuestions)) delete optimisticResolvedQuestions[k];
        for (const k of Object.keys(userQuestionDrafts)) delete userQuestionDrafts[k];
        for (const k of Object.keys(handedOffQuestionRuns)) delete handedOffQuestionRuns[k];
        for (const k of Object.keys(answeredUserQuestionIDs)) delete answeredUserQuestionIDs[k];
        for (const k of Object.keys(clientExpiredUserQuestionIDs)) delete clientExpiredUserQuestionIDs[k];
        if (flashAlertID || flashQuestionID) hideShotPop();
        changed = true;
      }
      const nextLoopback =
        typeof meta.isLoopbackApi === "boolean"
          ? meta.isLoopbackApi
          : isLoopbackUrlString(nextApi);
      if (nextLoopback !== connectedIsLoopbackApi) {
        connectedIsLoopbackApi = nextLoopback;
        changed = true;
      }
    } else if (typeof meta.isLoopbackApi === "boolean") {
      if (meta.isLoopbackApi !== connectedIsLoopbackApi) {
        connectedIsLoopbackApi = meta.isLoopbackApi;
        changed = true;
      }
    }
    if (typeof meta.hasToken === "boolean" && meta.hasToken !== connectedHasToken) {
      connectedHasToken = meta.hasToken;
      changed = true;
    }
    return changed;
  }

  clearDoneBtn.addEventListener("click", () => {
    if (activeTab === "plugins" || activeTab === "muted") {
      const runningPluginSessions = {};
      for (const pID of pluginsRunningOrder) {
        const rp = pluginsRunningByID[pID];
        if (rp && pluginTabFor(rp) === activeTab) {
          runningPluginSessions[rp.session_id] = true;
        }
      }
      const nextPluginDoneOrder = [];
      for (const dID of pluginsDoneOrder) {
        const dp = pluginsDoneByID[dID];
        if (!dp) continue;
        if (pluginTabFor(dp) === activeTab && !runningPluginSessions[dp.session_id]) {
          clearedDonePluginIDs[dID] = Number(dp.updated_unix_ms) || Date.now();
          delete pluginsDoneByID[dID];
          delete expandedSessions[sessionStateKey(dp.session_id)];
          delete expandedTextMap["session-title:" + sessionStateKey(dp.session_id)];
          const pAn = animByID["plugin:" + dID];
          if (pAn) {
            pAn.flashBlueUntil = 0;
            pAn.doneFlashAcked = false;
            pAn.railDoneUntil = 0;
          }
        } else {
          nextPluginDoneOrder.push(dID);
        }
      }
      pluginsDoneOrder = nextPluginDoneOrder;
      if (activeTab === "plugins") {
        renderAll();
        return;
      }
    }
    const allByID = buildAllKnownAgentsMap();
    const runningSessionKeys = buildRunningSessionKeys(allByID);
    const nextOrder = [];
    for (let i = 0; i < doneOrder.length; i++) {
      const id = doneOrder[i];
      const dAgent = doneByID[id];
      if (!dAgent) continue;
      const sk = effectiveSessionKey(dAgent, allByID);
      if (agentTabFor(dAgent) === activeTab && !runningSessionKeys[sk]) {
        clearedDoneIDs[id] = true;
        delete doneByID[id];
        delete expandedSessions[sessionStateKey(sk)];
        delete expandedTextMap["session-title:" + sessionStateKey(sk)];
        delete expandedTextMap["item-title:" + id];
        delete expandedTextMap["item-activity:" + id];
        const dAn = animByID[id];
        if (dAn) {
          dAn.flashBlueUntil = 0;
          dAn.doneFlashAcked = false;
          dAn.railDoneUntil = 0;
        }
      } else {
        nextOrder.push(id);
      }
    }
    doneOrder = nextOrder;
    renderAll();
  });

  document.addEventListener("click", (e) => {
    const inside = e.target && e.target.closest ? e.target.closest("details.agent-commit-ready-menu") : null;
    if (!inside) {
      document.querySelectorAll("details.agent-commit-ready-menu[open]").forEach((m) => {
        m.open = false;
      });
    }
  });

  document.addEventListener("keydown", (e) => {
    if (e.key !== "Escape") return;
    const openCommitMenus = document.querySelectorAll("details.agent-commit-ready-menu[open]");
    if (openCommitMenus.length > 0) {
      openCommitMenus.forEach((m) => {
        m.open = false;
      });
      return;
    }
    if (!promptTooltip.hidden) {
      hidePromptTooltip(true);
      return;
    }
    if (!dotPopover.hidden) {
      hideDotPopover(true);
      return;
    }
    if (!shotPop.hidden) {
      hideShotPop();
      return;
    }
    if (expanded) {
      setExpanded(false);
    }
  });

  // Transparent click-through hit-testing on macOS
  let lastInteractive = false;
  function checkInteractiveAt(x, y) {
    const el = document.elementFromPoint(x, y);
    if (!el) return false;
    return !!(
      el.closest("[data-dock-rail]") ||
      el.closest("[data-dock-panel]:not([hidden])") ||
      el.closest("[data-dot-popover]:not([hidden])") ||
      el.closest("[data-shot-pop]:not([hidden])") ||
      el.closest("[data-prompt-tooltip]:not([hidden])") ||
      el.closest(".agent-commit-ready-panel")
    );
  }

  window.addEventListener("mousemove", (e) => {
    if (isResizingPanel || isDraggingDock) return;
    const hit = checkInteractiveAt(e.clientX, e.clientY);
    if (hit !== lastInteractive) {
      lastInteractive = hit;
      bridge.setInteractive(hit);
    }
  });

  window.addEventListener("mouseleave", () => {
    if (isResizingPanel || isDraggingDock) return;
    if (lastInteractive) {
      lastInteractive = false;
      bridge.setInteractive(false);
    }
  });

  const START_POP_WAIT_MS = 3500;
  const DONE_RAIL_LINGER_MS = 30000;

  function ensureAnim(id) {
    if (!animByID[id]) {
      animByID[id] = {
        flashYellowUntil: 0,
        waitingFlashAcked: false,
        doneFlashAcked: false,
        flashBlueUntil: 0,
        railDoneUntil: 0,
        shotBlinkUntil: 0,
        pendingStartPopUntil: 0,
        startUpgraded: false,
        maxProgress: 0,
        anchorProgress: 0,
        anchorCeiling: 0,
        anchorAtMs: 0,
        lastShotSeq: 0,
        lastPoppedWaitingEventID: "",
      };
    }
    return animByID[id];
  }

  function isAgentWaitingForUser(agent) {
    return !!(
      agent &&
      (agent.status === "waiting_for_user" ||
        agent.stage === "waiting_for_user" ||
        agent.status === "waiting_for_question" ||
        agent.stage === "waiting_for_question")
    );
  }

  function isAgentError(agent) {
    if (!agent) return false;
    const st = String(agent.status || "").toLowerCase();
    const stage = String(agent.stage || "").toLowerCase();
    return (
      st === "error" ||
      st === "failed" ||
      st === "quota_exceeded" ||
      stage === "error" ||
      stage === "failed" ||
      stage === "quota"
    );
  }

  function isAgentStarting(agent) {
    if (!agent || agent.finalized) return false;
    const stage = String(agent.stage || "").toLowerCase().trim();
    return stage === "starting";
  }

  const NETWORK_CONFIG_FILES = {
    "domains.yaml": true,
    "mcp.yaml": true,
    "dlp.yaml": true,
    "taint.yaml": true,
  };

  function normalizeWatchtowerAlert(raw) {
    if (!raw || typeof raw !== "object" || !raw.id) return null;
    const id = String(raw.id).trim();
    if (!id) return null;
    const rawConfigFile = String(raw.config_file || "").trim();
    const rawSource = String(raw.source || "").trim().toLowerCase();
    const source =
      rawSource === "network" || rawSource === "policy"
        ? rawSource
        : NETWORK_CONFIG_FILES[rawConfigFile.toLowerCase()]
          ? "network"
          : "policy";
    const configFile =
      rawConfigFile || (source === "network" ? "domains.yaml" : "policy.yaml");
    const rawAction = String(raw.action || "").trim().toLowerCase();
    const rawStatus = String(raw.status || "").trim().toLowerCase();
    const action =
      rawAction === "ask" || rawAction === "deny" || rawAction === "alert"
        ? rawAction
        : rawStatus === "pending"
          ? "ask"
          : "deny";
    const status =
      rawStatus ||
      (action === "ask" ? "pending" : action === "alert" ? "alert" : "denied");
    const rawOpenUrl = String(raw.open_url || "").trim();
    return {
      id,
      run_id: String(raw.run_id || "").trim(),
      share_id: String(raw.share_id || "").trim(),
      step_url: String(raw.step_url || "").trim(),
      open_url: rawOpenUrl,
      trace_event_id: String(
        raw.trace_event_id == null ? "" : raw.trace_event_id
      ).trim(),
      session_id: String(raw.session_id || "").trim(),
      source,
      config_file: configFile,
      rule_id: String(raw.rule_id || "").trim(),
      rule_name: String(raw.rule_name || "").trim(),
      action,
      status,
      event_type: String(raw.event_type || "").trim(),
      tool_name: String(raw.tool_name || "").trim(),
      target: String(raw.target || "").trim(),
      severity: String(raw.severity || "").trim().toLowerCase(),
      category: String(raw.category || "").trim(),
      message: String(raw.message || "").trim(),
      match_preview: String(raw.match_preview || "").trim(),
      harness: String(raw.harness || "").trim(),
      repo: String(raw.repo || "").trim(),
      created_at_unix: Number(raw.created_at_unix) || 0,
      expires_at_unix: Number(raw.expires_at_unix) || 0,
      downvotes: Math.max(0, Math.round(Number(raw.downvotes) || 0)),
      upvotes: Math.max(0, Math.round(Number(raw.upvotes) || 0)),
      acknowledged: raw.acknowledged === true,
    };
  }

  function isWatchtowerAlertActive(alert) {
    if (!alert || typeof alert !== "object") return false;
    const action = String(alert.action || "").trim().toLowerCase();
    const status = String(alert.status || "").trim().toLowerCase();
    if (action === "ask") {
      return status === "pending";
    }
    if (action === "deny" || action === "alert") {
      if (alert.acknowledged === true) return false;
      if (
        status === "upvoted" ||
        status === "approved" ||
        status === "approved_downvoted"
      ) {
        return false;
      }
      return true;
    }
    return status === "pending" && alert.acknowledged !== true;
  }

  function formatWatchtowerSourcePill(alert) {
    if (!alert) return "POLICY · policy.yaml";
    const isNet = alert.source === "network";
    const file = alert.config_file || (isNet ? "domains.yaml" : "policy.yaml");
    return (isNet ? "NETWORK" : "POLICY") + " · " + file;
  }

  function getActiveWatchtowerAlerts() {
    const out = [];
    for (let i = 0; i < watchtowerAlerts.length; i++) {
      const al = watchtowerAlerts[i];
      if (isWatchtowerAlertActive(al)) out.push(al);
    }
    return out;
  }

  function watchtowerAlertMatchesAgent(alert, agent) {
    if (!alert || !agent) return false;
    if (agent.is_preview || agent.is_plugin_item) return false;
    if (agent.is_watchtower_synthetic) {
      return (
        agent.watchtower_alert_id === alert.id ||
        agent.run_id === "wt:" + alert.id
      );
    }
    const aRun = String(alert.run_id || "").trim();
    const gRun = String(agent.run_id || "").trim();
    if (aRun && gRun && aRun === gRun) return true;
    const aSess = String(alert.session_id || "").trim();
    const gSess = String(agent.session_id || "").trim();
    if (aSess && gSess && aSess === gSess) {
      if (aRun && gRun && aRun !== gRun) {
        if ((agentsByID && agentsByID[aRun]) || (doneByID && doneByID[aRun])) {
          return false;
        }
      }
      return true;
    }
    return false;
  }

  function getActiveWatchtowerAlertsForAgent(agent) {
    if (!agent || agent.is_preview || agent.is_plugin_item) return [];
    const out = [];
    for (let i = 0; i < watchtowerAlerts.length; i++) {
      const al = watchtowerAlerts[i];
      if (isWatchtowerAlertActive(al) && watchtowerAlertMatchesAgent(al, agent)) {
        out.push(al);
      }
    }
    return out;
  }

  function hasActiveWatchtowerAlertForAgent(agent) {
    if (!agent) return false;
    if (agent.has_security_alert && !agent.is_watchtower_synthetic) return true;
    return getActiveWatchtowerAlertsForAgent(agent).length > 0;
  }

  function hasActiveWatchtowerAskForAgent(agent) {
    const alerts = getActiveWatchtowerAlertsForAgent(agent);
    for (let i = 0; i < alerts.length; i++) {
      if (alerts[i].action === "ask" && alerts[i].status === "pending") {
        return true;
      }
    }
    return false;
  }

  function getActiveWatchtowerAlertsForSession(group) {
    if (!group || group.isPreview) return [];
    if (group.isWatchtowerSynthetic && group.watchtowerAlert) {
      return isWatchtowerAlertActive(group.watchtowerAlert)
        ? [group.watchtowerAlert]
        : [];
    }
    const seen = {};
    const out = [];
    const runs = (group.runningRuns || []).concat(group.doneRuns || []);
    const groupKey = String(group.key || "").trim();
    for (let i = 0; i < watchtowerAlerts.length; i++) {
      const al = watchtowerAlerts[i];
      if (!isWatchtowerAlertActive(al) || seen[al.id]) continue;
      let matched = false;
      for (let r = 0; r < runs.length; r++) {
        if (watchtowerAlertMatchesAgent(al, runs[r])) {
          matched = true;
          break;
        }
      }
      if (!matched && groupKey && al.session_id && al.session_id === groupKey) {
        matched = true;
      }
      if (matched) {
        seen[al.id] = true;
        out.push(al);
      }
    }
    return out;
  }

  function watchtowerAlertToRailAgent(alert) {
    if (!alert) return null;
    const isAsk = alert.action === "ask";
    const isAlertOnly = alert.action === "alert";
    const title = alert.rule_name || alert.rule_id || "Watchtower alert";
    const badge = isAsk ? "ASK" : isAlertOnly ? "ALERT" : "DENIED";
    const srcLabel = formatWatchtowerSourcePill(alert);
    const createdMs =
      alert.created_at_unix > 0 ? alert.created_at_unix * 1000 : Date.now();
    return {
      run_id: "wt:" + alert.id,
      is_watchtower_synthetic: true,
      watchtower_alert_id: alert.id,
      has_security_alert: isWatchtowerAlertActive(alert),
      session_id: alert.session_id || "wt:" + alert.id,
      session_title: "Watchtower · " + title,
      label: badge + " · " + title,
      prompt: alert.message || title,
      open_url: alert.open_url || "",
      web_url: "",
      run_url: alert.step_url || "",
      step_url: alert.step_url || "",
      visibility: "private",
      is_mine: true,
      running: true,
      finalized: false,
      status: "security_alert",
      status_label: isAsk
        ? "Approval required"
        : isAlertOnly
          ? "Security alert"
          : "Denied",
      stage: "security_alert",
      stage_label: srcLabel,
      stage_color: "#ef4444",
      thinking_level: "high",
      thinking_label: badge,
      progress: 100,
      progress_ceiling: 100,
      activity: alert.message || alert.target || "",
      created_unix_ms: createdMs,
      live_start_ms: createdMs,
      duration_ms: 0,
      duration_label: "now",
      token_summary: srcLabel,
      token_detail: "",
      harness_label: alert.harness || "",
      repo: alert.repo || "",
    };
  }

  function isShowingActiveSecurityAskPop() {
    if (!shotPop || shotPop.hidden) return false;
    if (shotPop.getAttribute("data-flash-kind") !== "security") return false;
    if (!flashAlertID) return false;
    const al = watchtowerAlertsByID[flashAlertID];
    return !!(al && al.action === "ask" && isWatchtowerAlertActive(al));
  }

  function watchtowerLoadingLabel(decision) {
    if (decision === "approve") return "Approving\u2026";
    if (decision === "deny") return "Denying\u2026";
    if (decision === "downvote" || decision === "upvote") return "Voting\u2026";
    if (decision === "dismiss") return "Dismissing\u2026";
    return "Saving\u2026";
  }

  function findWatchtowerActionBtnAnchor(tipKey) {
    if (!tipKey) return null;
    const safeKey = String(tipKey).replace(/"/g, "");
    const roots = [];
    if (shotPop && !shotPop.hidden) roots.push(shotPop);
    if (dotPopover && !dotPopover.hidden) roots.push(dotPopover);
    if (panel && !panel.hidden) roots.push(panel);
    for (const root of roots) {
      const btn = root.querySelector(`[data-wt-tip-id="${safeKey}"]`);
      if (btn && !btn.hidden) return btn;
    }
    return null;
  }

  async function handleWatchtowerDecision(alert, decision) {
    if (!alert || !alert.id) return;
    const id = alert.id;
    if (pendingWatchtowerActions[id]) return;
    if (!bridge || typeof bridge.resolveWatchtowerAlert !== "function") return;
    const allowed = {
      approve: true,
      deny: true,
      downvote: true,
      upvote: true,
      dismiss: true,
    };
    if (!allowed[decision]) return;

    pendingWatchtowerActions[id] = decision;
    delete watchtowerActionErrors[id];
    renderAll(true);
    syncOpenWatchtowerShotPop();

    let res = null;
    try {
      res = await bridge.resolveWatchtowerAlert({ id, decision });
    } catch (err) {
      res = { ok: false, error: (err && err.message) || "Request failed" };
    }
    delete pendingWatchtowerActions[id];

    if (!res || !res.ok) {
      watchtowerActionErrors[id] = {
        msg: (res && res.error) || "Could not resolve security alert",
        until: Date.now() + 8000,
      };
      renderAll(true);
      syncOpenWatchtowerShotPop();
      return;
    }

    const nextStatus =
      decision === "approve"
        ? "approved"
        : decision === "deny"
          ? "denied"
          : decision === "downvote"
            ? "approved_downvoted"
            : decision === "upvote"
              ? "upvoted"
              : alert.status;
    const nextDown =
      decision === "downvote" ? (alert.downvotes || 0) + 1 : alert.downvotes || 0;
    const nextUp =
      decision === "upvote" ? (alert.upvotes || 0) + 1 : alert.upvotes || 0;
    optimisticResolvedWatchtower[id] = {
      decision,
      status: nextStatus,
      acknowledged: true,
      downvotes: nextDown,
      upvotes: nextUp,
      until: Date.now() + 10000,
    };
    const stored = watchtowerAlertsByID[id];
    if (stored) {
      stored.status = nextStatus;
      stored.acknowledged = true;
      stored.downvotes = nextDown;
      stored.upvotes = nextUp;
    }
    if (tipSlot === "action-tip" && String(tipRunID).endsWith(":" + id)) {
      hidePromptTooltip(true);
    }
    if (flashAlertID === id) {
      hideShotPop();
    }
    if (activeHoverRunID === "wt:" + id) {
      hideDotPopover(true);
    }
    renderAll(true);
    reportLayoutState();
  }

  function renderWatchtowerAlertCard(alert, opts) {
    const context = (opts && opts.context) || "panel";
    const now = Date.now();
    const isAsk = alert.action === "ask";
    const isAlertOnly = alert.action === "alert";
    const pendingDecision = pendingWatchtowerActions[alert.id] || "";
    const isBusy = !!pendingDecision;
    const errObj = watchtowerActionErrors[alert.id];
    const errMsg = errObj && errObj.until > now ? errObj.msg : "";

    const card = document.createElement("div");
    card.className =
      "wt-alert-card " +
      (isAsk ? "is-ask" : isAlertOnly ? "is-alert" : "is-deny") +
      " is-source-" +
      (alert.source === "network" ? "network" : "policy") +
      (isBusy ? " is-busy" : "");
    card.setAttribute("data-wt-alert-card", alert.id);
    card.setAttribute("data-wt-action", alert.action);
    card.setAttribute("data-wt-source", alert.source);
    card.setAttribute("data-wt-config", alert.config_file);
    card.setAttribute("data-wt-context", context);

    const head = document.createElement("div");
    head.className = "wt-alert-head";

    const badges = document.createElement("div");
    badges.className = "wt-alert-badges";

    const actionBadge = document.createElement("span");
    actionBadge.className =
      "wt-action-badge " +
      (isAsk ? "is-ask" : isAlertOnly ? "is-alert" : "is-deny");
    actionBadge.setAttribute(
      "data-wt-badge",
      isAsk ? "ask" : isAlertOnly ? "alert" : "deny"
    );
    actionBadge.textContent = isAsk ? "ASK" : isAlertOnly ? "ALERT" : "DENIED";
    badges.appendChild(actionBadge);

    const srcPill = document.createElement("span");
    srcPill.className =
      "wt-source-pill " +
      (alert.source === "network" ? "is-network" : "is-policy");
    srcPill.setAttribute("data-wt-source-pill", alert.source);
    srcPill.setAttribute("data-wt-config-file", alert.config_file);
    srcPill.textContent = formatWatchtowerSourcePill(alert);
    badges.appendChild(srcPill);

    if (alert.severity) {
      const sevPill = document.createElement("span");
      sevPill.className = "wt-sev-pill";
      sevPill.setAttribute("data-severity", alert.severity);
      sevPill.textContent = alert.severity.toUpperCase();
      badges.appendChild(sevPill);
    }

    if (isAsk && alert.downvotes > 0) {
      const votePill = document.createElement("span");
      votePill.className = "wt-vote-pill is-down";
      votePill.setAttribute("data-wt-downvotes", String(alert.downvotes));
      votePill.title = alert.downvotes + " downvote" + (alert.downvotes === 1 ? "" : "s") + " to remove this ASK rule";
      votePill.textContent = "\uD83D\uDC4E " + String(alert.downvotes);
      badges.appendChild(votePill);
    } else if (!isAsk && alert.upvotes > 0) {
      const votePill = document.createElement("span");
      votePill.className = "wt-vote-pill is-up";
      votePill.setAttribute("data-wt-upvotes", String(alert.upvotes));
      votePill.title = alert.upvotes + " upvote" + (alert.upvotes === 1 ? "" : "s") + " to relax this DENY rule to ASK";
      votePill.textContent = "\uD83D\uDC4D " + String(alert.upvotes);
      badges.appendChild(votePill);
    }

    head.appendChild(badges);

    if (!isAsk) {
      const dismissBtn = document.createElement("button");
      dismissBtn.type = "button";
      dismissBtn.className = "wt-dismiss-btn";
      dismissBtn.setAttribute("data-wt-decision", "dismiss");
      dismissBtn.setAttribute("data-wt-alert-id", alert.id);
      dismissBtn.setAttribute("aria-label", "Dismiss security alert");
      dismissBtn.title = "Dismiss alert";
      dismissBtn.disabled = isBusy;
      dismissBtn.textContent = "\u00d7";
      dismissBtn.addEventListener("click", (ev) => {
        ev.preventDefault();
        ev.stopPropagation();
        handleWatchtowerDecision(alert, "dismiss");
      });
      head.appendChild(dismissBtn);
    }

    card.appendChild(head);

    const ruleName = alert.rule_name || alert.rule_id || "Security rule triggered";
    const ruleRow = document.createElement("div");
    ruleRow.className = "wt-rule-row";

    const ruleNameEl = document.createElement("span");
    ruleNameEl.className = "wt-rule-name";
    ruleNameEl.textContent = ruleName;
    ruleRow.appendChild(ruleNameEl);

    if (alert.rule_id && alert.rule_id !== ruleName) {
      const ruleIdEl = document.createElement("code");
      ruleIdEl.className = "wt-rule-id";
      ruleIdEl.textContent = alert.rule_id;
      ruleRow.appendChild(ruleIdEl);
    }
    card.appendChild(ruleRow);

    const metaParts = [];
    if (alert.event_type) metaParts.push(alert.event_type);
    if (alert.tool_name && alert.tool_name !== alert.event_type) {
      metaParts.push(alert.tool_name);
    }
    if (metaParts.length > 0 || alert.target) {
      const ctxRow = document.createElement("div");
      ctxRow.className = "wt-context-row";
      if (metaParts.length > 0) {
        const metaSpan = document.createElement("span");
        metaSpan.className = "wt-context-kind";
        metaSpan.textContent = metaParts.join(" · ");
        ctxRow.appendChild(metaSpan);
      }
      if (alert.target) {
        const targetEl = document.createElement("code");
        targetEl.className = "wt-context-target";
        targetEl.textContent = alert.target;
        targetEl.title = alert.target;
        ctxRow.appendChild(targetEl);
      }
      card.appendChild(ctxRow);
    }

    if (alert.message) {
      const msgEl = document.createElement("p");
      msgEl.className = "wt-message";
      msgEl.textContent = alert.message;
      card.appendChild(msgEl);
    }

    if (alert.match_preview) {
      const previewEl = document.createElement("pre");
      previewEl.className = "wt-match-preview";
      previewEl.textContent = alert.match_preview;
      card.appendChild(previewEl);
    }

    if (alert.harness || alert.repo) {
      const originParts = [];
      if (alert.harness) originParts.push(alert.harness);
      if (alert.repo) originParts.push(alert.repo);
      const originEl = document.createElement("div");
      originEl.className = "wt-origin-meta";
      originEl.textContent = originParts.join(" · ");
      card.appendChild(originEl);
    }

    const actions = document.createElement("div");
    actions.className = "wt-actions";
    actions.setAttribute("data-wt-actions", alert.id);

    if (isAsk) {
      const approveBtn = document.createElement("button");
      approveBtn.type = "button";
      approveBtn.className =
        "wt-btn is-approve" + (pendingDecision === "approve" ? " is-loading" : "");
      approveBtn.setAttribute("data-wt-decision", "approve");
      approveBtn.setAttribute("data-wt-alert-id", alert.id);
      approveBtn.disabled = isBusy;
      approveBtn.textContent =
        pendingDecision === "approve" ? watchtowerLoadingLabel("approve") : "Approve";
      approveBtn.addEventListener("click", (ev) => {
        ev.preventDefault();
        ev.stopPropagation();
        handleWatchtowerDecision(alert, "approve");
      });
      actions.appendChild(approveBtn);

      const denyBtn = document.createElement("button");
      denyBtn.type = "button";
      denyBtn.className =
        "wt-btn is-deny" + (pendingDecision === "deny" ? " is-loading" : "");
      denyBtn.setAttribute("data-wt-decision", "deny");
      denyBtn.setAttribute("data-wt-alert-id", alert.id);
      denyBtn.disabled = isBusy;
      denyBtn.textContent =
        pendingDecision === "deny" ? watchtowerLoadingLabel("deny") : "Deny";
      denyBtn.addEventListener("click", (ev) => {
        ev.preventDefault();
        ev.stopPropagation();
        handleWatchtowerDecision(alert, "deny");
      });
      actions.appendChild(denyBtn);

      const downTip = "Approve once & vote to remove this ASK rule";
      const downTipID = "wt:" + context + ":downvote:" + alert.id;
      const downBtn = document.createElement("button");
      downBtn.type = "button";
      downBtn.className =
        "wt-btn is-downvote" + (pendingDecision === "downvote" ? " is-loading" : "");
      downBtn.setAttribute("data-wt-decision", "downvote");
      downBtn.setAttribute("data-wt-alert-id", alert.id);
      downBtn.setAttribute("data-wt-tip-id", downTipID);
      downBtn.setAttribute("data-action-tip", downTip);
      downBtn.title = downTip;
      downBtn.setAttribute("aria-label", "Downvote — " + downTip);
      downBtn.disabled = isBusy;
      downBtn.textContent =
        pendingDecision === "downvote"
          ? watchtowerLoadingLabel("downvote")
          : "\uD83D\uDC4E Downvote";
      bindPromptTooltipTarget(downBtn, downTipID, "action-tip");
      downBtn.addEventListener("click", (ev) => {
        ev.preventDefault();
        ev.stopPropagation();
        handleWatchtowerDecision(alert, "downvote");
      });
      actions.appendChild(downBtn);

      if (alert.open_url) {
        const viewLink = document.createElement("button");
        viewLink.type = "button";
        viewLink.className = "wt-view-link";
        viewLink.setAttribute("data-wt-view-link", alert.id);
        viewLink.textContent = "View \u2192";
        viewLink.title = "Open traced event in browser";
        viewLink.addEventListener("click", (ev) => {
          ev.preventDefault();
          ev.stopPropagation();
          if (bridge && typeof bridge.openExternal === "function") {
            bridge.openExternal(alert.open_url);
          }
        });
        actions.appendChild(viewLink);
      }
    } else {
      const viewBtn = document.createElement("button");
      viewBtn.type = "button";
      viewBtn.className =
        "wt-btn is-view" + (pendingDecision === "dismiss" ? " is-loading" : "");
      viewBtn.setAttribute("data-wt-decision", "view");
      viewBtn.setAttribute("data-wt-alert-id", alert.id);
      viewBtn.disabled = isBusy;
      viewBtn.textContent =
        pendingDecision === "dismiss"
          ? watchtowerLoadingLabel("dismiss")
          : alert.open_url
            ? "View \u2192"
            : "Dismiss";
      viewBtn.title = alert.open_url
        ? "Open blocked event in browser and acknowledge alert"
        : "Acknowledge alert";
      viewBtn.addEventListener("click", (ev) => {
        ev.preventDefault();
        ev.stopPropagation();
        if (alert.open_url && bridge && typeof bridge.openExternal === "function") {
          bridge.openExternal(alert.open_url);
        }
        handleWatchtowerDecision(alert, "dismiss");
      });
      actions.appendChild(viewBtn);

      const upTip = "Vote to relax this DENY rule to ASK";
      const upTipID = "wt:" + context + ":upvote:" + alert.id;
      const upBtn = document.createElement("button");
      upBtn.type = "button";
      upBtn.className =
        "wt-btn is-upvote" + (pendingDecision === "upvote" ? " is-loading" : "");
      upBtn.setAttribute("data-wt-decision", "upvote");
      upBtn.setAttribute("data-wt-alert-id", alert.id);
      upBtn.setAttribute("data-wt-tip-id", upTipID);
      upBtn.setAttribute("data-action-tip", upTip);
      upBtn.title = upTip;
      upBtn.setAttribute("aria-label", "Upvote — " + upTip);
      upBtn.disabled = isBusy;
      upBtn.textContent =
        pendingDecision === "upvote"
          ? watchtowerLoadingLabel("upvote")
          : "\uD83D\uDC4D Upvote";
      bindPromptTooltipTarget(upBtn, upTipID, "action-tip");
      upBtn.addEventListener("click", (ev) => {
        ev.preventDefault();
        ev.stopPropagation();
        handleWatchtowerDecision(alert, "upvote");
      });
      actions.appendChild(upBtn);
    }

    card.appendChild(actions);

    if (errMsg) {
      const errEl = document.createElement("div");
      errEl.className = "wt-error";
      errEl.setAttribute("data-wt-error", alert.id);
      errEl.setAttribute("role", "alert");
      errEl.textContent = errMsg;
      card.appendChild(errEl);
    }

    return card;
  }

  function showWatchtowerFlashPop(alert) {
    if (!alert || !shotPop || !shotWatchtowerEl) return;
    cancelShotFullUpgrade();
    clearPopToneTransition();
    clearDotToneTransition(shotDot);
    if (shotDot) shotDot.setAttribute("data-dot-tone", "security");
    if (flashHideTimer) {
      clearTimeout(flashHideTimer);
      flashHideTimer = null;
    }
    const nextRunID = alert.run_id || "wt:" + alert.id;
    if (flashRunID !== nextRunID || flashAlertID !== alert.id) {
      clearShotPopExpanded();
    }
    flashAlertID = alert.id;
    flashQuestionID = "";
    flashQuestionRenderSig = "";
    if (shotQuestionEl) {
      shotQuestionEl.textContent = "";
      shotQuestionEl.hidden = true;
    }
    if (bridge && typeof bridge.setFocusable === "function") {
      bridge.setFocusable(false);
    }
    flashRunID = nextRunID;
    flashOpenUrl = alert.open_url || "";
    flashHarnessAction = null;
    applyHarnessButton(shotHarnessBtn, null, true);
    applyHarnessCliCopyBtn(shotHarnessCliBtn, null);

    const isAsk = alert.action === "ask";
    const isAlertOnly = alert.action === "alert";
    shotPop.setAttribute("data-flash-kind", "security");
    shotPop.setAttribute("data-pop-tone", "security");
    shotPop.setAttribute("data-wt-action", alert.action);
    shotPop.classList.toggle(
      "is-flash-red",
      prefs.questionSurfaceFlashEnabled === true
    );
    const headTitle =
      (isAsk
        ? "Watchtower · Approval required"
        : isAlertOnly
          ? "Watchtower · Security alert"
          : "Watchtower · Action denied") +
      (alert.repo ? " · " + alert.repo : "");
    shotTitle.removeAttribute("data-full-prompt");
    configureExpandableText(shotTitle, shotTitleExpand, shotHead, {
      key: "shot-title:wt:" + alert.id,
      collapsedText: headTitle,
      fullText: headTitle,
      noun: "title",
      slot: "shot-title",
      isCommand: false,
    });
    shotDot.className = "agent-dot is-security-alert is-flash-red";
    setDotStyle(shotDot, "#ef4444", 100);

    shotThumbWrap.hidden = true;
    if (shotFoot) shotFoot.hidden = true;
    if (shotActionsEl) shotActionsEl.hidden = true;
    shotWatchtowerEl.textContent = "";
    shotWatchtowerEl.appendChild(
      renderWatchtowerAlertCard(alert, { context: "shot-pop" })
    );
    shotWatchtowerEl.hidden = false;

    shotPop.hidden = false;
    syncExpandButtons(shotPop);
    reportLayoutState();
    if (!isAsk) {
      scheduleShotPopHide("security");
    }
  }

  function syncOpenWatchtowerShotPop() {
    if (
      !shotPop ||
      shotPop.hidden ||
      shotPop.getAttribute("data-flash-kind") !== "security" ||
      !flashAlertID
    ) {
      return;
    }
    const al = watchtowerAlertsByID[flashAlertID];
    if (!al || !isWatchtowerAlertActive(al)) {
      hideShotPop();
      return;
    }
    if (shotWatchtowerEl) {
      shotWatchtowerEl.textContent = "";
      shotWatchtowerEl.appendChild(
        renderWatchtowerAlertCard(al, { context: "shot-pop" })
      );
      shotWatchtowerEl.hidden = false;
    }
    shotDot.className = "agent-dot is-security-alert is-flash-red";
    shotDot.setAttribute("data-dot-tone", "security");
    shotPop.setAttribute("data-pop-tone", "security");
    setDotStyle(shotDot, "#ef4444", 100);
    reportLayoutState();
  }

  function ingestWatchtowerAlerts(rawList, now) {
    const incoming = Array.isArray(rawList) ? rawList : [];
    const nextList = [];
    const nextByID = {};
    const presentIDs = {};
    for (let i = 0; i < incoming.length; i++) {
      const norm = normalizeWatchtowerAlert(incoming[i]);
      if (!norm || presentIDs[norm.id]) continue;
      presentIDs[norm.id] = true;
      const opt = optimisticResolvedWatchtower[norm.id];
      if (opt) {
        if (!isWatchtowerAlertActive(norm) || opt.until <= now) {
          delete optimisticResolvedWatchtower[norm.id];
        } else {
          norm.status = opt.status;
          norm.acknowledged = true;
          if (opt.downvotes > norm.downvotes) norm.downvotes = opt.downvotes;
          if (opt.upvotes > norm.upvotes) norm.upvotes = opt.upvotes;
        }
      }
      nextByID[norm.id] = norm;
      nextList.push(norm);
    }
    nextList.sort((a, b) => {
      const aAct = isWatchtowerAlertActive(a) ? 1 : 0;
      const bAct = isWatchtowerAlertActive(b) ? 1 : 0;
      if (aAct !== bAct) return bAct - aAct;
      const aAsk = a.action === "ask" ? 1 : 0;
      const bAsk = b.action === "ask" ? 1 : 0;
      if (aAsk !== bAsk) return bAsk - aAsk;
      return (b.created_at_unix || 0) - (a.created_at_unix || 0);
    });
    for (const id of Object.keys(optimisticResolvedWatchtower)) {
      if (!presentIDs[id]) delete optimisticResolvedWatchtower[id];
    }
    for (const id of Object.keys(watchtowerActionErrors)) {
      if (!presentIDs[id]) delete watchtowerActionErrors[id];
    }
    watchtowerAlerts = nextList;
    watchtowerAlertsByID = nextByID;
  }

  function notifyNewWatchtowerAlerts(wasInitialized, now) {
    let alertToPop = null;
    for (let i = 0; i < watchtowerAlerts.length; i++) {
      const al = watchtowerAlerts[i];
      if (!isWatchtowerAlertActive(al)) {
        seenWatchtowerAlertIDs[al.id] = true;
        continue;
      }
      if (seenWatchtowerAlertIDs[al.id]) continue;
      seenWatchtowerAlertIDs[al.id] = true;
      const isRecentInitial =
        al.action === "ask" ||
        (al.created_at_unix > 0 && now - al.created_at_unix * 1000 < 15000);
      if (wasInitialized || isRecentInitial) {
        if (!alertToPop || (al.action === "ask" && alertToPop.action !== "ask")) {
          alertToPop = al;
        }
      }
    }
    if (alertToPop) {
      showWatchtowerFlashPop(alertToPop);
    } else {
      syncOpenWatchtowerShotPop();
    }
  }

  function isUserQuestionExpired(q, now) {
    if (!q) return false;
    const expSec = Number(q.expires_unix);
    if (!Number.isFinite(expSec) || expSec <= 0) return false;
    const t = typeof now === "number" ? now : Date.now();
    const offset =
      typeof serverClockOffsetMs === "number" && Number.isFinite(serverClockOffsetMs)
        ? serverClockOffsetMs
        : 0;
    return t + offset >= expSec * 1000;
  }

  function isUserQuestionActive(q, now) {
    if (!q || !q.id) return false;
    const t = typeof now === "number" ? now : Date.now();
    const opt = optimisticResolvedQuestions[q.id];
    if (opt && opt.until > t) return false;
    if (q.status !== "pending") return false;
    if (typeof isUserQuestionExpired === "function" && isUserQuestionExpired(q, t)) {
      return false;
    }
    return true;
  }

  function questionRunHandoffKeys(item) {
    if (!item || typeof item !== "object") return [];
    const keys = [];
    const rid = String(item.run_id || "").trim();
    const sid = String(item.share_id || "").trim();
    if (rid) keys.push("run:" + rid);
    if (sid && sid !== rid) keys.push("run:" + sid);
    if (keys.length === 0) {
      const sess = String(item.session_id || "").trim();
      if (sess) keys.push("sess:" + sess);
    }
    return keys;
  }

  function markQuestionRunHandedOff(item, now) {
    if (typeof handedOffQuestionRuns !== "object" || !handedOffQuestionRuns) return;
    const t = typeof now === "number" ? now : Date.now();
    const suppressMs =
      typeof QUESTION_HANDOFF_SUPPRESS_MS === "number"
        ? QUESTION_HANDOFF_SUPPRESS_MS
        : 90000;
    const until = t + suppressMs;
    const keys = questionRunHandoffKeys(item);
    for (let i = 0; i < keys.length; i++) {
      handedOffQuestionRuns[keys[i]] = until;
    }
  }

  function clearQuestionRunHandedOff(item) {
    if (typeof handedOffQuestionRuns !== "object" || !handedOffQuestionRuns || !item) return;
    const rid = String(item.run_id || "").trim();
    const sid = String(item.share_id || "").trim();
    const sess = String(item.session_id || "").trim();
    if (rid) delete handedOffQuestionRuns["run:" + rid];
    if (sid) delete handedOffQuestionRuns["run:" + sid];
    if (sess) delete handedOffQuestionRuns["sess:" + sess];
  }

  function isQuestionRunHandedOff(agent, now) {
    if (typeof handedOffQuestionRuns !== "object" || !handedOffQuestionRuns || !agent) return false;
    const t = typeof now === "number" ? now : Date.now();
    const checks = [];
    const rid = String(agent.run_id || "").trim();
    const sid = String(agent.share_id || "").trim();
    const sess = String(agent.session_id || "").trim();
    if (rid) checks.push("run:" + rid);
    if (sid && sid !== rid) checks.push("run:" + sid);
    if (sess) checks.push("sess:" + sess);
    for (let i = 0; i < checks.length; i++) {
      const until = handedOffQuestionRuns[checks[i]];
      if (until && until > t) return true;
      if (until && until <= t) delete handedOffQuestionRuns[checks[i]];
    }
    return false;
  }

  function hasActiveUserQuestionForAgent(agent, now) {
    if (!agent) return false;
    const t = typeof now === "number" ? now : Date.now();
    const rid = String(agent.run_id || "").trim();
    const sid = String(agent.share_id || "").trim();
    const sess = String(agent.session_id || "").trim();
    for (let i = 0; i < userQuestions.length; i++) {
      const q = userQuestions[i];
      if (!isUserQuestionActive(q, t)) continue;
      if (rid && (q.run_id === rid || q.share_id === rid)) return true;
      if (sid && (q.run_id === sid || q.share_id === sid)) return true;
      if (!q.run_id && !q.share_id && sess && q.session_id === sess) return true;
    }
    return false;
  }

  function getActiveUserQuestions() {
    const out = [];
    for (let i = 0; i < userQuestions.length; i++) {
      if (isUserQuestionActive(userQuestions[i])) out.push(userQuestions[i]);
    }
    return out;
  }

  function userQuestionToRailAgent(q) {
    const firstQ =
      q && Array.isArray(q.questions) && q.questions[0] && q.questions[0].question
        ? q.questions[0].question
        : (q && q.title) || "Question waiting for your answer";
    return {
      run_id: "uq:" + q.id,
      is_user_question_synthetic: true,
      user_question_id: q.id,
      session_id: q.session_id || "uq:" + q.id,
      session_title: q.session_title || q.title || "Agent question",
      label: q.title || q.session_title || "Question from agent",
      prompt: firstQ,
      activity: firstQ,
      activity_full: firstQ,
      visibility: "private",
      is_mine: true,
      running: true,
      finalized: false,
      status: "waiting_for_user",
      status_label: "Waiting for user",
      status_detail: firstQ,
      stage: "waiting_for_user",
      stage_label: "Waiting for user",
      stage_color: "#ef4444",
      open_url: q.open_url || "",
      step_url: q.open_url || "/app/runs",
      run_url: q.open_url || "/app/runs",
      harness: q.harness || "",
      git_repo: q.repo || "",
      hostname: q.hostname || "",
      progress: 0,
      token_summary: "",
    };
  }

  function isShowingActiveUserQuestionPop() {
    if (!shotPop || shotPop.hidden) return false;
    if (shotPop.getAttribute("data-flash-kind") !== "user_question") return false;
    if (!flashQuestionID) return false;
    const q = userQuestionsByID[flashQuestionID];
    return !!(q && isUserQuestionActive(q));
  }

  function getUserQuestionDraft(qid) {
    if (!userQuestionDrafts[qid]) {
      userQuestionDrafts[qid] = { selected: {}, other: {} };
    }
    return userQuestionDrafts[qid];
  }

  function setOverlayInputFocusable(enable) {
    if (!bridge || typeof bridge.setFocusable !== "function") return;
    if (enable && typeof bridge.setInteractive === "function") {
      bridge.setInteractive(true);
    }
    bridge.setFocusable(!!enable);
  }

  function extractQuestionConversationID(sessionId) {
    const sid = String(sessionId || "").trim();
    if (!sid) return "";
    const low = sid.toLowerCase();
    for (const pfx of [
      "cursor-agent-",
      "codex-agent-",
      "claude-agent-",
      "gemini-agent-",
      "openrouter-agent-",
      "grok-agent-",
      "grok-cloud-",
    ]) {
      if (low.startsWith(pfx) && sid.length > pfx.length) {
        const rest = sid.slice(pfx.length).trim();
        return /^[A-Za-z0-9._-]{3,128}$/.test(rest) ? rest : "";
      }
    }
    return "";
  }

  function findAgentForUserQuestion(q) {
    if (!q) return null;
    const runID = String(q.run_id || q.share_id || "").trim();
    const maps = [];
    if (typeof agentsByID === "object" && agentsByID) maps.push(agentsByID);
    if (typeof doneByID === "object" && doneByID) maps.push(doneByID);
    if (typeof pluginsRunningByID === "object" && pluginsRunningByID) maps.push(pluginsRunningByID);
    if (typeof pluginsDoneByID === "object" && pluginsDoneByID) maps.push(pluginsDoneByID);
    if (runID) {
      for (let i = 0; i < maps.length; i++) {
        if (maps[i][runID]) return maps[i][runID];
      }
    }
    const sid = String(q.session_id || "").trim();
    if (sid) {
      let best = null;
      let bestTs = -1;
      for (let i = 0; i < maps.length; i++) {
        const vals = Object.values(maps[i]);
        for (let j = 0; j < vals.length; j++) {
          const a = vals[j];
          if (!a || a.session_id !== sid) continue;
          const ts = Number(a.created_unix_ms || a.live_start_ms || 0);
          if (!best || (a.running && !best.running) || ts >= bestTs) {
            best = a;
            bestTs = ts;
          }
        }
      }
      if (best) return best;
    }
    return null;
  }

  function resolveUserQuestionHarnessAction(q) {
    if (!q) return null;
    if (typeof resolveAgentHarnessAction === "function") {
      const linked = findAgentForUserQuestion(q);
      if (linked) {
        const action = resolveAgentHarnessAction(linked);
        if (action && action.mode === "open" && (action.url || action.webUrl)) {
          return action;
        }
      }
    }
    const qHost = typeof normalizeHostName === "function" ? normalizeHostName(q.hostname) : "";
    const myHost =
      typeof normalizeHostName === "function" && typeof localHostname === "string"
        ? normalizeHostName(localHostname)
        : "";
    if (qHost && myHost && qHost !== myHost) return null;

    const h = String(q.harness || "").trim().toLowerCase();
    const sid = String(q.session_id || "").trim();
    const sidLow = sid.toLowerCase();
    const convId = extractQuestionConversationID(sid);
    if (!h && !sidLow) return null;
    if (h.includes("antigravity-cli") || h === "agy-cli" || h === "agy") return null;
    if (h.includes("gemini-cli") || h.includes("geminicli") || h.includes("copilot")) return null;

    if (h.includes("antigravity-ide")) {
      return {
        id: "antigravity",
        label: "Antigravity IDE",
        mode: "open",
        url: convId
          ? "antigravity-ide://google.google-antigravity/open-conversation?cascadeId=" +
            encodeURIComponent(convId) +
            "&path=" +
            encodeURIComponent("/c/" + convId)
          : "antigravity-ide://",
        webUrl: "",
        cli: "",
        workspace: "",
        conversationId: convId,
        sessionId: sid,
        scope: "local",
      };
    }
    if (h.includes("antigravity") || (!h && sidLow.startsWith("gemini-agent-"))) {
      return {
        id: "antigravity",
        label: "Antigravity",
        mode: "open",
        url: convId ? "antigravity://c/" + encodeURIComponent(convId) : "antigravity://",
        webUrl: "",
        cli: "",
        workspace: "",
        conversationId: convId,
        sessionId: sid,
        scope: "local",
      };
    }
    if (h.includes("cursor") || sidLow.startsWith("cursor-agent-")) {
      return {
        id: "cursor",
        label: "Cursor",
        mode: "open",
        url: "cursor://",
        webUrl: "",
        cli: "",
        workspace: "",
        conversationId: convId,
        sessionId: sid,
        scope: "local",
      };
    }
    if (h.includes("codex") || sidLow.startsWith("codex-agent-")) {
      return {
        id: "codex",
        label: "Codex",
        mode: "open",
        url: convId ? "codex://threads/" + encodeURIComponent(convId) : "codex://",
        webUrl: "",
        cli: "",
        workspace: "",
        conversationId: convId,
        sessionId: sid,
        scope: "local",
      };
    }
    if (h === "claude-desktop") {
      return {
        id: "claude",
        label: "Claude",
        mode: "open",
        url: "claude://",
        webUrl: "",
        cli: "",
        workspace: "",
        conversationId: convId,
        sessionId: sid,
        scope: "local",
      };
    }
    if (h.includes("cline") || sidLow.startsWith("openrouter-agent-")) {
      return {
        id: "cline",
        label: "Cline",
        mode: "open",
        url: "vscode://saoudrizwan.claude-dev",
        webUrl: "",
        cli: "",
        workspace: "",
        conversationId: convId,
        sessionId: sid,
        scope: "local",
      };
    }
    if (h.includes("vscode") || h === "vs-code" || h === "code") {
      return {
        id: "vscode",
        label: "VS Code",
        mode: "open",
        url: "vscode://",
        webUrl: "",
        cli: "",
        workspace: "",
        conversationId: convId,
        sessionId: sid,
        scope: "local",
      };
    }
    return null;
  }

  function submitUserQuestionAnswer(q, answers, cancel, opts) {
    if (!q || !q.id) return;
    const qid = q.id;
    if (pendingUserQuestionSubmits[qid]) return;
    if (!bridge || typeof bridge.answerUserQuestion !== "function") return;
    const shouldOpenHarness = !!(cancel && opts && opts.openHarness);
    const harnessAction =
      shouldOpenHarness && typeof resolveUserQuestionHarnessAction === "function"
        ? resolveUserQuestionHarnessAction(q)
        : null;
    setOverlayInputFocusable(false);
    pendingUserQuestionSubmits[qid] = cancel ? "cancel" : "submit";
    delete userQuestionErrors[qid];
    renderAll(true);
    syncOpenUserQuestionShotPop();

    bridge
      .answerUserQuestion({
        id: qid,
        answers: answers || [],
        cancel: !!cancel,
      })
      .then((res) => {
        delete pendingUserQuestionSubmits[qid];
        if (!res || res.ok === false) {
          userQuestionErrors[qid] = {
            msg: (res && res.error) || "Could not submit answer",
            until: Date.now() + 8000,
          };
          renderAll(true);
          syncOpenUserQuestionShotPop();
          return;
        }
        delete userQuestionDrafts[qid];
        const resolvedAt = Date.now();
        optimisticResolvedQuestions[qid] = { until: resolvedAt + 12000 };
        if (cancel) {
          if (typeof markQuestionRunHandedOff === "function") {
            markQuestionRunHandedOff(q, resolvedAt);
          }
        } else {
          if (typeof answeredUserQuestionIDs === "object" && answeredUserQuestionIDs) {
            const trackMs =
              typeof QUESTION_ANSWERED_TRACK_MS === "number"
                ? QUESTION_ANSWERED_TRACK_MS
                : 60000;
            answeredUserQuestionIDs[qid] = { until: resolvedAt + trackMs };
          }
          if (typeof clearQuestionRunHandedOff === "function") {
            clearQuestionRunHandedOff(q);
          }
        }
        if (userQuestionsByID[qid]) {
          userQuestionsByID[qid].status = cancel ? "canceled" : "answered";
        }
        if (flashQuestionID === qid) hideShotPop();
        renderAll(true);
        if (
          shouldOpenHarness &&
          harnessAction &&
          harnessAction.mode === "open" &&
          typeof triggerHarnessAction === "function"
        ) {
          triggerHarnessAction(harnessAction, null);
        }
      })
      .catch((err) => {
        delete pendingUserQuestionSubmits[qid];
        userQuestionErrors[qid] = {
          msg: (err && err.message) || "Could not submit answer",
          until: Date.now() + 8000,
        };
        renderAll(true);
        syncOpenUserQuestionShotPop();
      });
  }

  function renderUserQuestionCard(q, opts) {
    const context = (opts && opts.context) || "panel";
    const now = Date.now();
    const qid = q.id;
    const items = Array.isArray(q.questions) ? q.questions : [];
    const draft = getUserQuestionDraft(qid);
    const busyMode = pendingUserQuestionSubmits[qid] || "";
    const isBusy = !!busyMode;
    const errObj = userQuestionErrors[qid];
    const errMsg = errObj && errObj.until > now ? errObj.msg : "";
    const singleQuickClick =
      items.length === 1 &&
      !items[0].multi_select &&
      Array.isArray(items[0].options) &&
      items[0].options.length > 0;

    const card = document.createElement("div");
    card.className = "uq-card" + (isBusy ? " is-busy" : "");
    card.setAttribute("data-uq-card", qid);
    card.setAttribute("data-uq-context", context);

    const head = document.createElement("div");
    head.className = "uq-head";
    const badges = document.createElement("div");
    badges.className = "uq-badges";

    const pill = document.createElement("span");
    pill.className = "uq-pill";
    pill.textContent = "QUESTION";
    badges.appendChild(pill);

    if (q.harness) {
      const hPill = document.createElement("span");
      hPill.className = "uq-meta-pill";
      hPill.textContent = q.harness;
      badges.appendChild(hPill);
    }
    if (q.repo) {
      const rPill = document.createElement("span");
      rPill.className = "uq-meta-pill";
      rPill.textContent = q.repo;
      badges.appendChild(rPill);
    }
    head.appendChild(badges);

    const dismissBtn = document.createElement("button");
    dismissBtn.type = "button";
    dismissBtn.className = "uq-dismiss-btn";
    dismissBtn.setAttribute("data-uq-cancel", qid);
    dismissBtn.title = "Dismiss and answer in harness";
    dismissBtn.setAttribute("aria-label", "Dismiss and answer in harness");
    dismissBtn.disabled = isBusy;
    dismissBtn.textContent = "\u00d7";
    dismissBtn.addEventListener("click", (ev) => {
      ev.preventDefault();
      ev.stopPropagation();
      submitUserQuestionAnswer(q, [], true);
    });
    head.appendChild(dismissBtn);
    card.appendChild(head);

    if (q.title) {
      const titleEl = document.createElement("div");
      titleEl.className = "uq-title";
      titleEl.textContent = q.title;
      card.appendChild(titleEl);
    }

    const collectAnswers = () => {
      const out = [];
      for (let ii = 0; ii < items.length; ii++) {
        const it = items[ii];
        const selMap = draft.selected[it.id] || {};
        const selList = [];
        if (Array.isArray(it.options)) {
          for (let oi = 0; oi < it.options.length; oi++) {
            if (selMap[it.options[oi]]) selList.push(it.options[oi]);
          }
        }
        const otherVal = String(draft.other[it.id] || "").trim();
        if (selList.length > 0 || otherVal) {
          out.push({ question_id: it.id, selected: selList, other: otherVal });
        }
      }
      return out;
    };

    for (let qi = 0; qi < items.length; qi++) {
      const item = items[qi];
      const itemEl = document.createElement("div");
      itemEl.className = "uq-item";
      itemEl.setAttribute("data-uq-item", item.id);

      if (item.header) {
        const hdr = document.createElement("div");
        hdr.className = "uq-item-header";
        hdr.textContent = item.header;
        itemEl.appendChild(hdr);
      }

      const promptEl = document.createElement("p");
      promptEl.className = "uq-question-text";
      promptEl.textContent = item.question;
      itemEl.appendChild(promptEl);

      const optsList = Array.isArray(item.options) ? item.options : [];
      if (optsList.length > 0) {
        const optsWrap = document.createElement("div");
        optsWrap.className = "uq-options";
        if (!draft.selected[item.id]) draft.selected[item.id] = {};

        for (let oi = 0; oi < optsList.length; oi++) {
          const optLabel = optsList[oi];
          const btn = document.createElement("button");
          btn.type = "button";
          const isSel = !!draft.selected[item.id][optLabel];
          btn.className =
            "uq-opt-btn" +
            (isSel ? " is-selected" : "") +
            (item.multi_select ? " is-multi" : "");
          btn.setAttribute("data-uq-option", optLabel);
          btn.setAttribute("aria-pressed", isSel ? "true" : "false");
          btn.disabled = isBusy;
          btn.textContent = optLabel;
          btn.addEventListener("click", (ev) => {
            ev.preventDefault();
            ev.stopPropagation();
            if (isBusy) return;
            if (singleQuickClick) {
              draft.selected[item.id] = {};
              draft.selected[item.id][optLabel] = true;
              submitUserQuestionAnswer(
                q,
                [
                  {
                    question_id: item.id,
                    selected: [optLabel],
                    other: String(draft.other[item.id] || "").trim(),
                  },
                ],
                false
              );
              return;
            }
            if (item.multi_select) {
              draft.selected[item.id][optLabel] = !draft.selected[item.id][optLabel];
            } else {
              draft.selected[item.id] = {};
              draft.selected[item.id][optLabel] = true;
            }
            btn.classList.toggle("is-selected", !!draft.selected[item.id][optLabel]);
            btn.setAttribute(
              "aria-pressed",
              draft.selected[item.id][optLabel] ? "true" : "false"
            );
            if (!item.multi_select) {
              const sibs = optsWrap.querySelectorAll(".uq-opt-btn");
              for (let si = 0; si < sibs.length; si++) {
                if (sibs[si] !== btn) {
                  sibs[si].classList.remove("is-selected");
                  sibs[si].setAttribute("aria-pressed", "false");
                }
              }
            }
          });
          optsWrap.appendChild(btn);
        }
        itemEl.appendChild(optsWrap);
      }

      if (item.allow_other !== false || optsList.length === 0) {
        const otherRow = document.createElement("div");
        otherRow.className = "uq-other-row";
        const input = document.createElement("input");
        input.type = "text";
        input.className = "uq-other-input";
        input.setAttribute("data-uq-other", item.id);
        input.placeholder =
          item.placeholder ||
          (optsList.length > 0 ? "Or type a custom answer\u2026" : "Type your answer\u2026");
        input.value = draft.other[item.id] || "";
        input.disabled = isBusy;
        input.addEventListener("pointerdown", () => {
          setOverlayInputFocusable(true);
        });
        input.addEventListener("focus", () => {
          setOverlayInputFocusable(true);
        });
        input.addEventListener("blur", () => {
          setTimeout(() => {
            const ae = document.activeElement;
            const keepFocusable = !!(
              ae &&
              ae.classList &&
              (ae.classList.contains("uq-other-input") || ae.classList.contains("fu-input"))
            );
            if (!keepFocusable) {
              setOverlayInputFocusable(false);
            }
          }, 50);
        });
        input.addEventListener("input", () => {
          draft.other[item.id] = input.value;
        });
        input.addEventListener("keydown", (ev) => {
          if (ev.key === "Enter" && !ev.shiftKey) {
            ev.preventDefault();
            ev.stopPropagation();
            const ans = collectAnswers();
            if (ans.length > 0) submitUserQuestionAnswer(q, ans, false);
          } else if (ev.key === "Escape") {
            input.blur();
            setOverlayInputFocusable(false);
          }
        });
        otherRow.appendChild(input);

        if (singleQuickClick || (items.length === 1 && optsList.length === 0)) {
          const sendBtn = document.createElement("button");
          sendBtn.type = "button";
          sendBtn.className = "uq-send-btn";
          sendBtn.setAttribute("data-uq-submit", qid);
          sendBtn.disabled = isBusy;
          sendBtn.textContent = busyMode === "submit" ? "Sending\u2026" : "Send";
          sendBtn.addEventListener("click", (ev) => {
            ev.preventDefault();
            ev.stopPropagation();
            const ans = collectAnswers();
            if (ans.length === 0) {
              setOverlayInputFocusable(true);
              input.focus();
              return;
            }
            submitUserQuestionAnswer(q, ans, false);
          });
          otherRow.appendChild(sendBtn);
        }
        itemEl.appendChild(otherRow);
      }

      card.appendChild(itemEl);
    }

    const footer = document.createElement("div");
    footer.className = "uq-footer";
    if (!singleQuickClick && !(items.length === 1 && (!items[0].options || items[0].options.length === 0))) {
      const submitAllBtn = document.createElement("button");
      submitAllBtn.type = "button";
      submitAllBtn.className = "uq-submit-btn";
      submitAllBtn.setAttribute("data-uq-submit", qid);
      submitAllBtn.disabled = isBusy;
      submitAllBtn.textContent =
        busyMode === "submit"
          ? "Sending\u2026"
          : items.length > 1
            ? "Send answers"
            : "Send answer";
      submitAllBtn.addEventListener("click", (ev) => {
        ev.preventDefault();
        ev.stopPropagation();
        const ans = collectAnswers();
        if (ans.length === 0) {
          userQuestionErrors[qid] = {
            msg: "Select an option or enter a response first.",
            until: Date.now() + 5000,
          };
          renderAll(true);
          syncOpenUserQuestionShotPop();
          return;
        }
        submitUserQuestionAnswer(q, ans, false);
      });
      footer.appendChild(submitAllBtn);
    }
    const harnessFallbackLabel = ((raw) => {
      const h = String(raw || "").trim().toLowerCase();
      if (!h) return "Answer in harness";
      if (h.includes("antigravity")) return "Answer in Antigravity";
      if (h.includes("claude")) return "Answer in Claude Code";
      if (h.includes("cursor")) return "Answer in Cursor";
      if (h.includes("codex")) return "Answer in Codex";
      if (h.includes("gemini")) return "Answer in Gemini CLI";
      if (h.includes("copilot")) return "Answer in Copilot";
      if (h.includes("cline")) return "Answer in Cline";
      return "Answer in harness";
    })(q.harness);
    const harnessBtn = document.createElement("button");
    harnessBtn.type = "button";
    harnessBtn.className = "uq-harness-btn";
    harnessBtn.setAttribute("data-uq-fallback", qid);
    harnessBtn.disabled = isBusy;
    harnessBtn.title = "Close here, switch to your coding harness, and re-ask directly there";
    harnessBtn.textContent = busyMode === "cancel" ? "Moving\u2026" : harnessFallbackLabel;
    harnessBtn.addEventListener("click", (ev) => {
      ev.preventDefault();
      ev.stopPropagation();
      submitUserQuestionAnswer(q, [], true, { openHarness: true });
    });
    footer.appendChild(harnessBtn);
    if (q.open_url) {
      const openBtn = document.createElement("button");
      openBtn.type = "button";
      openBtn.className = "uq-open-link";
      openBtn.textContent = "Open run \u2192";
      openBtn.addEventListener("click", (ev) => {
        ev.preventDefault();
        ev.stopPropagation();
        if (bridge && typeof bridge.openExternal === "function") {
          bridge.openExternal(q.open_url);
        }
      });
      footer.appendChild(openBtn);
    }
    if (footer.childNodes.length > 0) {
      card.appendChild(footer);
    }

    if (errMsg) {
      const errEl = document.createElement("div");
      errEl.className = "uq-error";
      errEl.setAttribute("role", "alert");
      errEl.textContent = errMsg;
      card.appendChild(errEl);
    }

    return card;
  }

  function userQuestionCardRenderSig(q, now) {
    if (!q || !q.id) return "";
    const t = typeof now === "number" ? now : Date.now();
    const busyMode = pendingUserQuestionSubmits[q.id] || "";
    const errObj = userQuestionErrors[q.id];
    const errMsg = errObj && errObj.until > t ? errObj.msg : "";
    const items = Array.isArray(q.questions) ? q.questions : [];
    const qParts = items.map((item) =>
      [
        item && item.id,
        item && item.header,
        item && item.question,
        item && item.multi_select ? "1" : "0",
        item && item.allow_other === false ? "0" : "1",
        item && item.placeholder,
        Array.isArray(item && item.options) ? item.options.join("\x1f") : "",
      ].join("\x1e")
    );
    return [
      q.id,
      q.status || "",
      q.title || "",
      q.session_title || "",
      q.harness || "",
      q.repo || "",
      q.open_url || "",
      busyMode,
      errMsg,
      qParts.join("\x1d"),
    ].join("|");
  }

  function showUserQuestionFlashPop(q) {
    if (!q || !shotPop || !shotQuestionEl) return;
    if (!canShowQuestionPopup()) return;
    if (!isUserQuestionActive(q)) return;
    if (isShowingActiveSecurityAskPop()) return;
    if (
      !shotPop.hidden &&
      shotPop.getAttribute("data-flash-kind") === "user_question" &&
      flashQuestionID === q.id
    ) {
      syncOpenUserQuestionShotPop();
      return;
    }
    cancelShotFullUpgrade();
    clearPopToneTransition();
    clearDotToneTransition(shotDot);
    if (shotDot) shotDot.setAttribute("data-dot-tone", "question");
    if (flashHideTimer) {
      clearTimeout(flashHideTimer);
      flashHideTimer = null;
    }
    flashAlertID = "";
    if (shotWatchtowerEl) {
      shotWatchtowerEl.textContent = "";
      shotWatchtowerEl.hidden = true;
    }
    flashQuestionID = q.id;
    flashRunID = q.run_id || "uq:" + q.id;
    flashOpenUrl = q.open_url || "";
    flashHarnessAction = null;
    applyHarnessButton(shotHarnessBtn, null, true);
    applyHarnessCliCopyBtn(shotHarnessCliBtn, null);

    shotPop.removeAttribute("data-wt-action");
    shotPop.setAttribute("data-flash-kind", "user_question");
    shotPop.setAttribute("data-pop-tone", "waiting");
    shotPop.classList.toggle("is-flash-red", prefs.questionSurfaceFlashEnabled === true);

    const headTitle = q.title || q.session_title || "Agent is asking a question";
    shotTitle.removeAttribute("data-full-prompt");
    configureExpandableText(shotTitle, shotTitleExpand, shotHead, {
      key: "shot-title:uq:" + q.id,
      collapsedText: headTitle,
      fullText: headTitle,
      noun: "title",
      slot: "shot-title",
      isCommand: false,
    });
    shotDot.className = "agent-dot is-waiting is-flash-red";
    setDotStyle(shotDot, "#ef4444", 100);

    shotThumbWrap.hidden = true;
    if (shotFoot) shotFoot.hidden = true;
    if (shotActionsEl) shotActionsEl.hidden = true;
    shotQuestionEl.textContent = "";
    shotQuestionEl.appendChild(renderUserQuestionCard(q, { context: "shot-pop" }));
    shotQuestionEl.hidden = false;
    flashQuestionRenderSig = userQuestionCardRenderSig(q, Date.now());

    shotPop.hidden = false;
    syncExpandButtons(shotPop);
    reportLayoutState();
  }

  function syncOpenUserQuestionShotPop() {
    if (
      !shotPop ||
      shotPop.hidden ||
      shotPop.getAttribute("data-flash-kind") !== "user_question" ||
      !flashQuestionID
    ) {
      return;
    }
    const now = Date.now();
    const q = userQuestionsByID[flashQuestionID];
    if (!q || !isUserQuestionActive(q, now)) {
      hideShotPop();
      return;
    }
    const nextSig = userQuestionCardRenderSig(q, now);
    if (
      nextSig &&
      nextSig === flashQuestionRenderSig &&
      shotQuestionEl &&
      !shotQuestionEl.hidden &&
      shotQuestionEl.childNodes.length > 0
    ) {
      return;
    }
    const active = document.activeElement;
    if (active && shotQuestionEl && shotQuestionEl.contains(active) && active.tagName === "INPUT") {
      return;
    }
    if (shotQuestionEl) {
      shotQuestionEl.textContent = "";
      shotQuestionEl.appendChild(renderUserQuestionCard(q, { context: "shot-pop" }));
      shotQuestionEl.hidden = false;
      flashQuestionRenderSig = nextSig;
    }
    reportLayoutState();
  }

  function ingestUserQuestions(rawList, now) {
    const t = typeof now === "number" ? now : Date.now();
    const prevList = Array.isArray(userQuestions) ? userQuestions : [];
    const list = Array.isArray(rawList) ? rawList : [];
    const nextList = [];
    const nextByID = {};
    const presentIDs = {};
    for (let i = 0; i < list.length; i++) {
      const item = list[i];
      if (!item || !item.id) continue;
      presentIDs[item.id] = true;
      nextList.push(item);
      nextByID[item.id] = item;
    }
    for (let i = 0; i < prevList.length; i++) {
      const prevQ = prevList[i];
      if (!prevQ || !prevQ.id || prevQ.status !== "pending") continue;
      const nextQ = nextByID[prevQ.id];
      const wasLocallyAnswered = !!(
        answeredUserQuestionIDs[prevQ.id] && answeredUserQuestionIDs[prevQ.id].until > t
      );
      const becameInactive =
        !nextQ || nextQ.status !== "pending" || isUserQuestionExpired(nextQ, t);
      if (becameInactive && !wasLocallyAnswered && (!nextQ || nextQ.status !== "answered")) {
        markQuestionRunHandedOff(prevQ, t);
      }
    }
    for (const id of Object.keys(optimisticResolvedQuestions)) {
      const opt = optimisticResolvedQuestions[id];
      if (!presentIDs[id] || (opt && opt.until <= t)) {
        delete optimisticResolvedQuestions[id];
      }
    }
    for (const id of Object.keys(answeredUserQuestionIDs)) {
      const ans = answeredUserQuestionIDs[id];
      if (!ans || ans.until <= t) delete answeredUserQuestionIDs[id];
    }
    for (const id of Object.keys(clientExpiredUserQuestionIDs)) {
      if (!presentIDs[id]) delete clientExpiredUserQuestionIDs[id];
    }
    for (const k of Object.keys(handedOffQuestionRuns)) {
      if (handedOffQuestionRuns[k] <= t) delete handedOffQuestionRuns[k];
    }
    for (const id of Object.keys(userQuestionErrors)) {
      if (!presentIDs[id]) delete userQuestionErrors[id];
    }
    for (const id of Object.keys(userQuestionDrafts)) {
      if (!presentIDs[id]) delete userQuestionDrafts[id];
    }
    userQuestions = nextList;
    userQuestionsByID = nextByID;
  }

  function notifyNewUserQuestions(wasInitialized, now) {
    const t = typeof now === "number" ? now : Date.now();
    let qToPop = null;
    for (let i = 0; i < userQuestions.length; i++) {
      const q = userQuestions[i];
      if (!isUserQuestionActive(q, t)) {
        seenUserQuestionIDs[q.id] = true;
        continue;
      }
      if (seenUserQuestionIDs[q.id]) continue;
      seenUserQuestionIDs[q.id] = true;
      if (wasInitialized || !qToPop) {
        qToPop = q;
      }
    }
    if (qToPop && !isShowingActiveSecurityAskPop()) {
      clearQuestionRunHandedOff(qToPop);
      if (qToPop.run_id && animByID[qToPop.run_id]) {
        animByID[qToPop.run_id].lastPoppedWaitingEventID = "";
      }
      showUserQuestionFlashPop(qToPop);
    } else {
      syncOpenUserQuestionShotPop();
    }
  }

  function progressDotColor(pct) {
    const p = Number(pct);
    if (Number.isFinite(p) && p >= 100) return "#38bdf8";
    return "#34d399";
  }

  function resolveDotIconKind(el) {
    if (!el || !el.classList) return "";
    if (el.classList.contains("is-security-alert")) {
      return "security";
    }
    if (
      el.classList.contains("is-waiting") ||
      el.classList.contains("is-flash-red") ||
      el.classList.contains("is-red")
    ) {
      return "waiting";
    }
    if (el.classList.contains("is-error") || el.classList.contains("is-quota")) {
      return "error";
    }
    if (
      el.classList.contains("is-done") ||
      el.classList.contains("is-flash-blue") ||
      el.classList.contains("is-blue")
    ) {
      return "done";
    }
    return "";
  }

  function makeDotStatusIconSVG(kind) {
    const ns = "http://www.w3.org/2000/svg";
    const svg = document.createElementNS(ns, "svg");
    svg.setAttribute("class", "dot-status-icon");
    svg.setAttribute("viewBox", "0 0 14 14");
    svg.setAttribute("width", "14");
    svg.setAttribute("height", "14");
    svg.setAttribute("aria-hidden", "true");
    svg.setAttribute("focusable", "false");
    const path = document.createElementNS(ns, "path");
    path.setAttribute("fill", "none");
    path.setAttribute("stroke", "currentColor");
    path.setAttribute("stroke-linecap", "round");
    if (kind === "done") {
      path.setAttribute("d", "M3.8 7.3L5.95 9.45L10.35 4.75");
      path.setAttribute("stroke-width", "1.9");
      path.setAttribute("stroke-linejoin", "round");
      svg.appendChild(path);
    } else if (kind === "waiting") {
      path.setAttribute("d", "M5.35 4.95a1.65 1.65 0 1 1 2.55 1.38c-.58.39-.9.72-.9 1.22");
      path.setAttribute("stroke-width", "1.6");
      svg.appendChild(path);
      const dot = document.createElementNS(ns, "circle");
      dot.setAttribute("cx", "7");
      dot.setAttribute("cy", "10.45");
      dot.setAttribute("r", "0.95");
      dot.setAttribute("fill", "currentColor");
      svg.appendChild(dot);
    } else if (kind === "security") {
      path.setAttribute("d", "M7 3.35V7.75");
      path.setAttribute("stroke-width", "1.95");
      svg.appendChild(path);
      const dot = document.createElementNS(ns, "circle");
      dot.setAttribute("cx", "7");
      dot.setAttribute("cy", "10.55");
      dot.setAttribute("r", "1.0");
      dot.setAttribute("fill", "currentColor");
      svg.appendChild(dot);
    } else if (kind === "error") {
      path.setAttribute("d", "M4.45 4.45L9.55 9.55M9.55 4.45L4.45 9.55");
      path.setAttribute("stroke-width", "1.9");
      svg.appendChild(path);
    }
    return svg;
  }

  function syncDotIcon(el) {
    if (!el || !el.classList || typeof document === "undefined") return;
    const kind = resolveDotIconKind(el);
    const prev = el.getAttribute("data-dot-icon") || "";
    if (!kind) {
      if (prev) el.removeAttribute("data-dot-icon");
      while (el.firstChild) el.removeChild(el.firstChild);
      return;
    }
    if (prev === kind && el.firstChild) return;
    el.setAttribute("data-dot-icon", kind);
    while (el.firstChild) el.removeChild(el.firstChild);
    el.appendChild(makeDotStatusIconSVG(kind));
  }

  function setDotStyle(el, color, pct) {
    if (!el) return;
    const raw = Number(pct);
    const clamped = Number.isFinite(raw) ? Math.max(0, Math.min(100, raw)) : 0;
    el.style.setProperty("--dot-color", color);
    el.style.setProperty("--dot-progress", clamped.toFixed(1));
    syncDotIcon(el);
  }

  function resolveAgentDotColor(agent, anim, now, pctOverride) {
    if (
      (agent && agent.has_security_alert) ||
      (typeof hasActiveWatchtowerAlertForAgent === "function" &&
        hasActiveWatchtowerAlertForAgent(agent))
    ) {
      return "#ef4444";
    }
    if (isAgentWaitingForUser(agent)) return "#ef4444";
    if (isAgentError(agent)) return "#f87171";
    if (agent && (agent.finalized || agent.running === false)) return "#38bdf8";
    if (isAgentStarting(agent)) return "#facc15";
    if (agent && agent.running) return "#34d399";
    const pct =
      typeof pctOverride === "number" && Number.isFinite(pctOverride)
        ? pctOverride
        : computeLiveProgressPct(agent, anim, now || Date.now());
    return progressDotColor(pct);
  }

  function resolveDotTone(agent, anim, now) {
    if (!agent) return "active";
    const t = typeof now === "number" ? now : Date.now();
    if (
      (agent && agent.has_security_alert) ||
      (typeof hasActiveWatchtowerAlertForAgent === "function" &&
        hasActiveWatchtowerAlertForAgent(agent))
    ) {
      return "security";
    }
    if (isWaitingFlashActive(agent, anim) || isAgentWaitingForUser(agent)) return "waiting";
    if (isAgentError(agent)) return "error";
    if (anim && anim.flashYellowUntil > t && prefs.startFlashEnabled) return "starting";
    if (isDoneFlashActive(agent, anim, t) || agent.finalized || agent.running === false) return "done";
    if (isAgentStarting(agent)) return "starting";
    return "active";
  }

  function clearDotToneTransition(dotEl) {
    if (!dotEl) return;
    if (dotEl._dotTransTimer) {
      clearTimeout(dotEl._dotTransTimer);
      dotEl._dotTransTimer = null;
    }
    dotEl.removeAttribute("data-dot-transition");
  }

  function triggerDotToneTransition(dotEl, prevTone, nextTone) {
    if (!dotEl || !prevTone || prevTone === nextTone) return;
    let trans = "";
    if (prevTone === "starting" && nextTone === "active") {
      trans = "starting-to-active";
    } else if (nextTone === "active") {
      trans = "to-active";
    }
    if (!trans) {
      clearDotToneTransition(dotEl);
      return;
    }
    if (dotEl._dotTransTimer) {
      clearTimeout(dotEl._dotTransTimer);
      dotEl._dotTransTimer = null;
    }
    if (dotEl.hasAttribute("data-dot-transition")) {
      dotEl.removeAttribute("data-dot-transition");
      void dotEl.offsetWidth;
    }
    dotEl.setAttribute("data-dot-transition", trans);
    dotEl._dotTransTimer = setTimeout(() => {
      dotEl._dotTransTimer = null;
      dotEl.removeAttribute("data-dot-transition");
    }, 760);
  }

  function clearPopToneTransition() {
    if (popTransitionTimer) {
      clearTimeout(popTransitionTimer);
      popTransitionTimer = null;
    }
    if (shotPop) shotPop.removeAttribute("data-pop-transition");
  }

  function triggerPopToneTransition(prevTone, nextTone) {
    if (!shotPop || !prevTone || prevTone === nextTone) return;
    const trans =
      prevTone === "starting" && nextTone === "active"
        ? "starting-to-active"
        : "to-" + nextTone;
    if (popTransitionTimer) {
      clearTimeout(popTransitionTimer);
      popTransitionTimer = null;
    }
    if (shotPop.hasAttribute("data-pop-transition")) {
      shotPop.removeAttribute("data-pop-transition");
      void shotPop.offsetWidth;
    }
    shotPop.setAttribute("data-pop-transition", trans);
    popTransitionTimer = setTimeout(() => {
      popTransitionTimer = null;
      shotPop.removeAttribute("data-pop-transition");
    }, 880);
  }

  function syncShotPopDot(agent, now, opts) {
    if (!shotPop || !shotDot || !agent) return;
    const opening = !!(opts && opts.opening);
    if (!opening && shotPop.hidden) return;
    const curKind = shotPop.getAttribute("data-flash-kind");
    if (curKind === "quota" || curKind === "security" || curKind === "user_question") return;
    const t = typeof now === "number" ? now : Date.now();
    const anim = ensureAnim(agent.run_id);
    const prevTone = opening ? "" : shotPop.getAttribute("data-pop-tone") || "";
    const nextTone = resolveDotTone(agent, anim, t);
    applyDotClasses(shotDot, agent, anim, t, { resetTransition: opening });
    shotPop.classList.toggle("is-flash-red", isWaitingSurfaceFlashActive(agent, anim));
    shotPop.setAttribute("data-pop-tone", nextTone);
    if (opening) {
      clearPopToneTransition();
    } else if (prevTone && prevTone !== nextTone) {
      triggerPopToneTransition(prevTone, nextTone);
    }
  }

  function syncOpenFlashPopDot(now) {
    if (!shotPop || shotPop.hidden || !flashRunID) return;
    const curKind = shotPop.getAttribute("data-flash-kind");
    if (curKind === "quota" || curKind === "security" || curKind === "user_question") return;
    const ag = lookupAgent(flashRunID);
    if (!ag) return;
    syncShotPopDot(ag, now, { opening: false });
  }

  function resolvePluginDotProgress(p) {
    if (!p) return 0;
    if (p.status === "failed") return 100;
    if (isPluginRunning(p)) return p.status === "queued" ? 15 : 55;
    return 100;
  }

  function resolvePluginDotColor(p) {
    if (!p) return "#34d399";
    if (p.status === "failed") return "#f87171";
    if (isPluginRunning(p)) {
      if (p.status === "queued") return "#facc15";
      return progressDotColor(resolvePluginDotProgress(p));
    }
    return "#38bdf8";
  }

  function isWaitingFlashActive(agent, anim) {
    if (!agent || !agent.running || agent.finalized) return false;
    if (!isAgentWaitingForUser(agent)) return false;
    if (isAgentQuiet(agent)) return false;
    if (prefs.questionFlashEnabled === false) return false;
    if (anim && anim.waitingFlashAcked) return false;
    return true;
  }

  function isWaitingSurfaceFlashActive(agent, anim) {
    return isWaitingFlashActive(agent, anim) && prefs.questionSurfaceFlashEnabled === true;
  }

  function clearWaitingAck(runID) {
    if (!runID || !animByID[runID]) return;
    animByID[runID].waitingFlashAcked = false;
  }

  function syncDockRailWaitingFlash(now) {
    if (!dockRail) return;
    const ids = buildRailItemIDs(now);
    let anyFlash = false;
    let anySecurity = false;
    for (let i = 0; i < ids.length; i++) {
      const ag = lookupAgent(ids[i]);
      if (!ag) continue;
      if (hasActiveWatchtowerAlertForAgent(ag)) {
        anySecurity = true;
        if (prefs.questionSurfaceFlashEnabled === true) anyFlash = true;
      }
      if (isWaitingSurfaceFlashActive(ag, animByID[ids[i]])) {
        anyFlash = true;
      }
    }
    dockRail.classList.toggle("has-security-alert", anySecurity);
    dockRail.classList.toggle("is-flash-red", anyFlash);
  }

  function syncWaitingFlashClassesInPlace(runID) {
    const safeSel = String(runID || "").replace(/"/g, "");
    if (!safeSel) return;
    const now = Date.now();
    const ag = lookupAgent(runID);
    const anim = ensureAnim(runID);
    const rDot = railDots.querySelector(`[data-run-id="${safeSel}"] .agent-dot`);
    if (rDot && ag) {
      applyDotClasses(rDot, ag, anim, now);
    }
    syncDockRailWaitingFlash(now);
    const roots = [panel];
    if (dotPopover && !dotPopover.hidden) roots.push(dotPopover);
    for (const root of roots) {
      if (!root) continue;
      const rowEl = root.querySelector(`[data-agent-row="${safeSel}"]`);
      if (rowEl) {
        const secSurface =
          hasActiveWatchtowerAlertForAgent(ag) &&
          prefs.questionSurfaceFlashEnabled === true;
        rowEl.classList.toggle("is-flash-red", isWaitingSurfaceFlashActive(ag, anim) || secSurface);
        const rowDot = rowEl.querySelector(".agent-dot");
        if (rowDot && ag) {
          applyDotClasses(rowDot, ag, anim, now);
        }
        const sessEl = rowEl.closest("[data-session-card]");
        if (sessEl) {
          const sessFlashRed = !!sessEl.querySelector(".agent-item.is-flash-red");
          sessEl.classList.toggle("is-flash-red", sessFlashRed);
          if (root === dotPopover) {
            dotPopover.classList.toggle("is-flash-red", sessFlashRed);
          }
        }
      }
    }
    if (!shotPop.hidden && flashRunID === runID && ag) {
      syncShotPopDot(ag, now, { opening: false });
    }
  }

  function acknowledgeWaitingFlash(runID) {
    if (!runID) return;
    const ag = lookupAgent(runID);
    if (!ag || !isAgentWaitingForUser(ag)) return;
    const anim = ensureAnim(runID);
    if (anim.waitingFlashAcked) return;
    anim.waitingFlashAcked = true;
    syncWaitingFlashClassesInPlace(runID);
  }

  function acknowledgeAllWaitingFlashes() {
    const ackedIDs = [];
    const seen = {};
    const tryAck = (ag) => {
      if (!ag || !ag.run_id || seen[ag.run_id]) return;
      seen[ag.run_id] = true;
      if (!isAgentWaitingForUser(ag)) return;
      const anim = ensureAnim(ag.run_id);
      if (anim.waitingFlashAcked) return;
      anim.waitingFlashAcked = true;
      ackedIDs.push(ag.run_id);
    };
    if (previewAgent) tryAck(previewAgent);
    for (const id of Object.keys(agentsByID)) {
      tryAck(agentsByID[id]);
    }
    for (const id of Object.keys(doneByID)) {
      tryAck(doneByID[id]);
    }
    if (flashRunID) {
      tryAck(lookupAgent(flashRunID));
    }
    for (const id of ackedIDs) {
      syncWaitingFlashClassesInPlace(id);
    }
    if (ackedIDs.length > 0) {
      syncDockRailWaitingFlash(Date.now());
    }
  }

  function isDoneFlashActive(agent, anim, now) {
    if (!agent || !agent.finalized || agent.running) return false;
    if (isAgentError(agent)) return false;
    if (!agent.is_plugin_item && isAgentQuiet(agent)) return false;
    if (prefs.doneFlashEnabled === false) return false;
    if (!anim || anim.doneFlashAcked) return false;
    const t = typeof now === "number" ? now : Date.now();
    return anim.flashBlueUntil > t;
  }

  function isPluginDoneFlashActive(p, anim, now) {
    if (!p || isPluginRunning(p) || p.status === "failed") return false;
    if (isPluginQuiet(p)) return false;
    if (prefs.doneFlashEnabled === false) return false;
    if (!anim || anim.doneFlashAcked) return false;
    const t = typeof now === "number" ? now : Date.now();
    return anim.flashBlueUntil > t;
  }

  function syncDoneFlashClassesInPlace(runID) {
    const safeSel = String(runID || "").replace(/"/g, "");
    if (!safeSel) return;
    const now = Date.now();
    const ag = lookupAgent(runID);
    const anim = ensureAnim(runID);
    const rDot = railDots.querySelector(`[data-run-id="${safeSel}"] .agent-dot`);
    if (rDot && ag) {
      applyDotClasses(rDot, ag, anim, now);
    }
    const roots = [panel];
    if (dotPopover && !dotPopover.hidden) roots.push(dotPopover);
    if (safeSel.startsWith("plugin:")) {
      const pKey = safeSel.slice("plugin:".length);
      const pObj = pluginsDoneByID[pKey] || pluginsRunningByID[pKey];
      const pFlash = isPluginDoneFlashActive(pObj, anim, now);
      const pSessKey = pObj && pObj.session_id ? String(pObj.session_id).replace(/"/g, "") : "";
      for (const root of roots) {
        if (!root) continue;
        const pRow = root.querySelector(`[data-plugin-row="${pKey}"]`);
        if (pRow) {
          pRow.classList.toggle("is-flash-blue", pFlash);
          const pDot = pRow.querySelector(".agent-dot");
          if (pDot && pObj && pObj.status !== "failed" && !isPluginRunning(pObj)) {
            pDot.classList.toggle("is-flash-blue", pFlash);
            pDot.classList.toggle("is-done", !pFlash);
            syncDotIcon(pDot);
          }
        }
        if (pSessKey) {
          const pSess = root.querySelector(`[data-plugin-session-card="${pSessKey}"]`);
          if (pSess && !pFlash) {
            let anyPlugBlue = !!pSess.querySelector(".agent-item.is-flash-blue");
            if (!anyPlugBlue) {
              for (const spKey of pluginsDoneOrder) {
                const spObj = pluginsDoneByID[spKey];
                if (
                  spObj &&
                  String(spObj.session_id || "").replace(/"/g, "") === pSessKey &&
                  isPluginDoneFlashActive(spObj, animByID["plugin:" + spKey], now)
                ) {
                  anyPlugBlue = true;
                  break;
                }
              }
            }
            if (!anyPlugBlue) {
              pSess.classList.remove("is-flash-blue");
              if (root === dotPopover) dotPopover.classList.remove("is-flash-blue");
              const pHeadDot = pSess.querySelector(".agent-session-head .agent-dot");
              if (pHeadDot && pHeadDot.classList.contains("is-flash-blue")) {
                pHeadDot.classList.remove("is-flash-blue");
                pHeadDot.classList.add("is-done");
                syncDotIcon(pHeadDot);
              }
            }
          }
        }
      }
    } else {
      const dFlash = isDoneFlashActive(ag, anim, now);
      const allRunsMap = { ...agentsByID, ...doneByID };
      const targetSessKey = ag ? effectiveSessionKey(ag, allRunsMap) : "";
      for (const root of roots) {
        if (!root) continue;
        const rowEl = root.querySelector(`[data-agent-row="${safeSel}"]`);
        if (rowEl) {
          rowEl.classList.toggle("is-flash-blue", dFlash);
          const rowDot = rowEl.querySelector(".agent-dot");
          if (rowDot && ag) {
            applyDotClasses(rowDot, ag, anim, now);
          }
        }
        const sessEl = rowEl
          ? rowEl.closest("[data-session-card]")
          : targetSessKey
            ? root.querySelector(`[data-session-card="${String(targetSessKey).replace(/"/g, "")}"]`)
            : null;
        if (sessEl && !dFlash) {
          let anySessBlue = !!sessEl.querySelector(".agent-item.is-flash-blue");
          if (!anySessBlue && targetSessKey) {
            for (const sdID of doneOrder) {
              const sdAg = doneByID[sdID];
              if (
                sdAg &&
                effectiveSessionKey(sdAg, allRunsMap) === targetSessKey &&
                isDoneFlashActive(sdAg, animByID[sdID], now)
              ) {
                anySessBlue = true;
                break;
              }
            }
          }
          if (!anySessBlue) {
            sessEl.classList.remove("is-flash-blue");
            if (root === dotPopover) dotPopover.classList.remove("is-flash-blue");
            const hd = sessEl.querySelector(".agent-session-head .agent-dot");
            if (hd && hd.classList.contains("is-flash-blue")) {
              hd.classList.remove("is-flash-blue");
              hd.classList.add("is-done");
              syncDotIcon(hd);
            }
          }
        }
      }
    }
    if (!shotPop.hidden && flashRunID === runID && ag) {
      syncShotPopDot(ag, now, { opening: false });
    }
  }

  function acknowledgeDoneFlash(runID) {
    if (!runID) return;
    const anim = animByID[runID];
    if (!anim || anim.doneFlashAcked || !(anim.flashBlueUntil > 0)) return;
    anim.doneFlashAcked = true;
    anim.flashBlueUntil = 0;
    syncDoneFlashClassesInPlace(runID);
  }

  function acknowledgeAllDoneFlashes() {
    for (const id of Object.keys(animByID)) {
      const an = animByID[id];
      if (!an || an.doneFlashAcked || !(an.flashBlueUntil > 0)) continue;
      an.doneFlashAcked = true;
      an.flashBlueUntil = 0;
      syncDoneFlashClassesInPlace(id);
    }
  }

  function acknowledgeTransientDotBlink(runID) {
    if (!runID) return;
    const anim = animByID[runID];
    if (!anim) return;
    const hadYellow = anim.flashYellowUntil > 0;
    const hadShot = anim.shotBlinkUntil > 0;
    if (!hadYellow && !hadShot) return;
    anim.flashYellowUntil = 0;
    anim.shotBlinkUntil = 0;
    const safeSel = String(runID || "").replace(/"/g, "");
    if (!safeSel) return;
    const now = Date.now();
    const ag = lookupAgent(runID);
    const rDot = railDots.querySelector(`[data-run-id="${safeSel}"] .agent-dot`);
    if (rDot && ag) {
      applyDotClasses(rDot, ag, anim, now);
    }
    const roots = [panel];
    if (dotPopover && !dotPopover.hidden) roots.push(dotPopover);
    if (safeSel.startsWith("plugin:")) {
      const pKey = safeSel.slice("plugin:".length);
      const pObj = pluginsRunningByID[pKey] || pluginsDoneByID[pKey];
      const pSessKey = pObj && pObj.session_id ? String(pObj.session_id).replace(/"/g, "") : "";
      for (const root of roots) {
        if (!root) continue;
        const pRow = root.querySelector(`[data-plugin-row="${pKey}"]`);
        if (pRow) {
          pRow.classList.remove("is-flash-yellow");
          const pDot = pRow.querySelector(".agent-dot");
          if (pDot) pDot.classList.remove("is-flash-yellow", "is-shot-blink");
        }
        if (pSessKey) {
          const pSess = root.querySelector(`[data-plugin-session-card="${pSessKey}"]`);
          if (pSess && !pSess.querySelector(".agent-item.is-flash-yellow")) {
            pSess.classList.remove("is-flash-yellow");
            if (root === dotPopover) dotPopover.classList.remove("is-flash-yellow");
          }
        }
      }
    } else {
      for (const root of roots) {
        if (!root) continue;
        const rowEl = root.querySelector(`[data-agent-row="${safeSel}"]`);
        if (rowEl) {
          rowEl.classList.remove("is-flash-yellow");
          const rowDot = rowEl.querySelector(".agent-dot");
          if (rowDot && ag) {
            applyDotClasses(rowDot, ag, anim, now);
          }
          const sessEl = rowEl.closest("[data-session-card]");
          if (sessEl && !sessEl.querySelector(".agent-item.is-flash-yellow")) {
            sessEl.classList.remove("is-flash-yellow");
            if (root === dotPopover) dotPopover.classList.remove("is-flash-yellow");
          }
        }
      }
    }
    if (!shotPop.hidden && flashRunID === runID && ag) {
      syncShotPopDot(ag, now, { opening: false });
    }
  }

  function acknowledgeDotBlink(runID) {
    if (!runID) return;
    acknowledgeWaitingFlash(runID);
    acknowledgeDoneFlash(runID);
    acknowledgeTransientDotBlink(runID);
  }

  function acknowledgeSessionDoneFlashes(group) {
    if (!group || !Array.isArray(group.doneRuns)) return;
    for (const ag of group.doneRuns) {
      if (ag && ag.run_id) acknowledgeDotBlink(ag.run_id);
    }
  }

  if (dock) {
    dock.addEventListener(
      "pointerdown",
      (ev) => {
        if (ev.button === 0) {
          acknowledgeAllWaitingFlashes();
          acknowledgeAllDoneFlashes();
        }
      },
      true
    );
    dock.addEventListener(
      "click",
      () => {
        acknowledgeAllWaitingFlashes();
        acknowledgeAllDoneFlashes();
      },
      true
    );
  }

  function acknowledgeSessionWaitingFlashes(group) {
    if (!group || !Array.isArray(group.runningRuns)) return;
    const ackedIDs = [];
    for (const ag of group.runningRuns) {
      if (!ag || !isAgentWaitingForUser(ag)) continue;
      const anim = ensureAnim(ag.run_id);
      if (anim.waitingFlashAcked) continue;
      anim.waitingFlashAcked = true;
      ackedIDs.push(ag.run_id);
    }
    for (const id of ackedIDs) {
      syncWaitingFlashClassesInPlace(id);
    }
  }

  function computeLiveProgressPct(agent, anim, now) {
    if (!agent) return 0;
    if (!agent.running || agent.finalized) return 100;
    const base =
      anim && anim.anchorProgress > 0
        ? anim.anchorProgress
        : Number(agent.progress) || 8;
    if (isAgentWaitingForUser(agent)) {
      const cappedPrev = anim ? Math.min(96, Number(anim.maxProgress) || 0) : 0;
      const paused = Math.min(96, Math.max(base, cappedPrev));
      if (anim) anim.maxProgress = paused;
      return paused;
    }
    let ceil =
      anim && anim.anchorCeiling > 0
        ? anim.anchorCeiling
        : Number(agent.progress_ceiling) || Math.min(95, base + 6);
    if (ceil < base) ceil = base;
    const extraMs =
      anim && anim.anchorAtMs > 0 ? Math.max(0, now - anim.anchorAtMs) : 0;
    const expMs = Math.max(20000, Number(agent.expected_ms) || 65000);
    const tau = Math.max(9000, expMs * 0.24);
    const glide = (ceil - base) * (1 - Math.exp(-extraMs / tau)) * 0.88;
    let val = Math.min(96, base + glide);
    if (anim) {
      const cappedMax = Math.min(96, Number(anim.maxProgress) || 0);
      if (anim.maxProgress > 96) anim.maxProgress = cappedMax;
      if (val < cappedMax) val = cappedMax;
      else anim.maxProgress = val;
    }
    return Math.min(96, val);
  }

  function progressSourceBadgeText(src) {
    if (src === "ai_plan") return "AI plan";
    if (src === "ai_estimate") return "AI est";
    if (src === "dashboard") return "Dashboard";
    return "Rough est";
  }

  function formatLiveETACompact(secs) {
    if (!(secs >= 8)) return "";
    if (secs < 60) {
      let r5 = Math.round(secs / 5) * 5;
      if (r5 < 10) r5 = 10;
      return "~" + r5 + "s left";
    }
    const mins = Math.floor(secs / 60);
    const rem = Math.floor((secs % 60) / 15) * 15;
    if (mins >= 5 || rem === 0) return "~" + mins + "m left";
    return "~" + mins + "m " + rem + "s left";
  }

  function formatLiveProgressLabel(agent, now) {
    if (!agent) return "";
    const raw = String(agent.progress_label || "").trim();
    if (!agent.running || agent.finalized) return raw;
    if (isAgentWaitingForUser(agent)) return raw || "Waiting for your answer";
    if (
      !(agent.expected_ms > 0) ||
      !(agent.live_start_ms > 0) ||
      agent.stage === "responding"
    ) {
      return raw;
    }
    const basePart = raw.replace(/\s*\u00b7\s*~[0-9msh\s]+left$/i, "");
    const elapsedMs = Math.max(
      Number(agent.duration_ms) || 0,
      now - agent.live_start_ms
    );
    const remSec = Math.round((Number(agent.expected_ms) - elapsedMs) / 1000);
    const etaStr = formatLiveETACompact(remSec);
    if (etaStr) {
      return basePart ? basePart + " \u00b7 " + etaStr : etaStr;
    }
    return basePart;
  }

  function syncProgressTicks(trackEl, planTotal) {
    if (!trackEl) return;
    const count = Number(planTotal) || 0;
    const existing = trackEl.querySelector(".agent-progress-ticks");
    if (count < 2 || count > 12) {
      trackEl.removeAttribute("data-plan-steps");
      if (existing) existing.remove();
      return;
    }
    if (trackEl.getAttribute("data-plan-steps") === String(count) && existing) {
      return;
    }
    trackEl.setAttribute("data-plan-steps", String(count));
    if (existing) existing.remove();
    const wrap = document.createElement("span");
    wrap.className = "agent-progress-ticks";
    wrap.setAttribute("aria-hidden", "true");
    for (let k = 1; k < count; k++) {
      const tick = document.createElement("span");
      tick.className = "agent-progress-tick";
      tick.style.left = ((k * 100) / count).toFixed(2) + "%";
      wrap.appendChild(tick);
    }
    trackEl.appendChild(wrap);
  }

  function hasStartContext(agent) {
    if (!agent) return false;
    if (agent.is_preview) return true;
    if (agent.latest_shot && (agent.latest_shot.thumb_url || agent.latest_shot.image_url)) {
      return true;
    }
    const label = String(agent.label || "").trim();
    if (label && label !== "Agent run" && label !== "Agent step") return true;
    const activity = String(agent.activity || "").trim();
    if (activity) return true;
    const stage = String(agent.stage || "").trim();
    if (stage && stage !== "starting") return true;
    if ((Number(agent.total_tokens) || 0) > 0) return true;
    if ((Number(agent.command_count) || 0) > 0) return true;
    if ((Number(agent.frame_count) || 0) > 0) return true;
    return false;
  }

  function normalizeCompareText(s) {
    return String(s || "")
      .replace(/\u2026|\.\.\.$/g, "")
      .trim()
      .toLowerCase();
  }

  function formatStartCaption(agent) {
    const stageLabel = (agent && agent.stage_label) || "Starting";
    const activity = String((agent && agent.activity) || "").trim();
    const label = String((agent && agent.label) || "").trim();
    const normAct = normalizeCompareText(activity);
    const normLbl = normalizeCompareText(label);
    const distinctActivity =
      activity &&
      (!normLbl ||
        (normAct !== normLbl &&
          !normAct.startsWith(normLbl) &&
          !normLbl.startsWith(normAct)));

    if (distinctActivity) {
      if (stageLabel && stageLabel !== "Starting" && !activity.startsWith(stageLabel)) {
        return stageLabel + " · " + activity;
      }
      return activity;
    }
    if (agent && agent.model) {
      return stageLabel + " · " + agent.model;
    }
    if (activity && normAct.length > normLbl.length + 6) {
      return activity;
    }
    if (stageLabel && stageLabel !== "Starting") {
      return "Agent started · " + stageLabel;
    }
    return "Agent started · Waiting for first action…";
  }

  function formatStartCaptionFull(agent, shortCap) {
    const base = String(shortCap || "");
    const activity = String((agent && agent.activity) || "").trim();
    if (!activity) return base;
    const fullAct = activityExpandText(agent);
    if (!fullAct || fullAct === activity) return base;
    const idx = base.lastIndexOf(activity);
    if (idx >= 0) {
      return base.slice(0, idx) + fullAct + base.slice(idx + activity.length);
    }
    return base;
  }

  function isShotPopTextExpanded() {
    if (!flashRunID) return false;
    return !!(
      expandedTextMap["shot-title:" + flashRunID] ||
      expandedTextMap["shot-caption:" + flashRunID]
    );
  }

  function clearExpandedKeysWithPrefix(prefix) {
    for (const k of Object.keys(expandedTextMap)) {
      if (k.startsWith(prefix)) delete expandedTextMap[k];
    }
  }

  function clearShotPopExpanded() {
    clearExpandedKeysWithPrefix("shot-title:");
    clearExpandedKeysWithPrefix("shot-caption:");
  }

  function clearDotPopoverExpanded() {
    clearExpandedKeysWithPrefix("pop:");
  }

  function scheduleShotPopHide(kind) {
    if (flashHideTimer) clearTimeout(flashHideTimer);
    if (isShowingActiveSecurityAskPop() || isShowingActiveUserQuestionPop()) return;
    if (flashHovered || isShotPopTextExpanded()) return;
    flashHideTimer = setTimeout(() => {
      if (
        !flashHovered &&
        !isShotPopTextExpanded() &&
        !isShowingActiveSecurityAskPop() &&
        !isShowingActiveUserQuestionPop()
      ) {
        hideShotPop();
      }
    }, popupDurationMs(kind));
  }

  let shotUpgradeTimer = null;
  let shotFullProbe = null;
  let shotWatchSeq = 0;
  const SHOT_FULL_DWELL_MS = 500;

  function cancelShotFullUpgrade() {
    shotWatchSeq++;
    if (shotUpgradeTimer) {
      clearTimeout(shotUpgradeTimer);
      shotUpgradeTimer = null;
    }
    if (shotFullProbe) {
      shotFullProbe.onload = null;
      shotFullProbe.onerror = null;
      shotFullProbe.src = "";
      shotFullProbe = null;
    }
  }

  function scheduleShotFullUpgrade(runID, fullSrc) {
    cancelShotFullUpgrade();
    if (!fullSrc) return;
    const token = shotWatchSeq;
    const beginDwell = () => {
      if (token !== shotWatchSeq) return;
      if (
        shotPop.hidden ||
        shotThumbWrap.hidden ||
        flashRunID !== runID ||
        document.visibilityState === "hidden"
      ) {
        return;
      }
      if (shotImg.getAttribute("src") === fullSrc) return;
      shotUpgradeTimer = setTimeout(() => {
        shotUpgradeTimer = null;
        if (token !== shotWatchSeq) return;
        if (
          shotPop.hidden ||
          shotThumbWrap.hidden ||
          flashRunID !== runID ||
          document.visibilityState === "hidden"
        ) {
          return;
        }
        const probe = new Image();
        probe.decoding = "async";
        shotFullProbe = probe;
        const applyFull = () => {
          if (token !== shotWatchSeq || shotFullProbe !== probe) return;
          shotFullProbe = null;
          if (
            shotPop.hidden ||
            shotThumbWrap.hidden ||
            flashRunID !== runID ||
            document.visibilityState === "hidden"
          ) {
            return;
          }
          shotImg.setAttribute("data-upgraded", "1");
          shotImg.src = fullSrc;
        };
        probe.onload = () => {
          if (probe.decode) probe.decode().then(applyFull, applyFull);
          else applyFull();
        };
        probe.onerror = () => {
          if (shotFullProbe === probe) shotFullProbe = null;
        };
        probe.src = fullSrc;
      }, SHOT_FULL_DWELL_MS);
    };
    if (shotImg.complete && shotImg.naturalWidth > 0) {
      beginDwell();
    } else {
      const onThumbReady = () => {
        shotImg.removeEventListener("load", onThumbReady);
        beginDwell();
      };
      shotImg.addEventListener("load", onThumbReady);
    }
  }

  function hideShotPop() {
    cancelShotFullUpgrade();
    clearPopToneTransition();
    clearDotToneTransition(shotDot);
    if (shotDot) shotDot.removeAttribute("data-dot-tone");
    if (flashHideTimer) {
      clearTimeout(flashHideTimer);
      flashHideTimer = null;
    }
    if (
      (tipSlot === "copy-tip" && String(tipRunID).startsWith("copy:shot-")) ||
      (tipSlot === "action-tip" && String(tipRunID).startsWith("wt:shot-pop:"))
    ) {
      hidePromptTooltip(true);
    }
    clearShotPopExpanded();
    flashHovered = false;
    flashRunID = "";
    flashAlertID = "";
    flashQuestionID = "";
    flashQuestionRenderSig = "";
    flashOpenUrl = "";
    flashHarnessAction = null;
    applyHarnessButton(shotHarnessBtn, null, true);
    applyHarnessCliCopyBtn(shotHarnessCliBtn, null);
    if (shotWatchtowerEl) {
      shotWatchtowerEl.textContent = "";
      shotWatchtowerEl.hidden = true;
    }
    if (shotQuestionEl) {
      shotQuestionEl.textContent = "";
      shotQuestionEl.hidden = true;
    }
    setOverlayInputFocusable(false);
    if (shotFoot) shotFoot.hidden = false;
    if (shotActionsEl) shotActionsEl.hidden = false;
    shotPop.removeAttribute("data-wt-action");
    shotPop.removeAttribute("data-pop-tone");
    shotPop.classList.remove("is-flash-red");
    shotPop.hidden = true;
    reportLayoutState();
  }

  shotClose.addEventListener("click", () => {
    if (flashRunID) acknowledgeWaitingFlash(flashRunID);
    hideShotPop();
  });
  shotPop.addEventListener("click", () => {
    if (flashRunID) acknowledgeWaitingFlash(flashRunID);
  });
  if (shotHarnessBtn) {
    shotHarnessBtn.addEventListener("click", (ev) => {
      if (flashRunID) acknowledgeWaitingFlash(flashRunID);
      if (flashHarnessAction) triggerHarnessAction(flashHarnessAction, shotHarnessBtn, { forceCopy: !!ev.altKey });
    });
  }
  if (shotHarnessCliBtn) {
    shotHarnessCliBtn.addEventListener("click", (ev) => {
      ev.stopPropagation();
      if (flashRunID) acknowledgeWaitingFlash(flashRunID);
      if (flashHarnessAction && flashHarnessAction.cli) {
        triggerHarnessAction(flashHarnessAction, shotHarnessCliBtn, { forceCopy: true, copiedText: "\u2713" });
      }
    });
  }
  shotLinkBtn.addEventListener("click", () => {
    if (flashRunID) acknowledgeWaitingFlash(flashRunID);
    if (flashOpenUrl) bridge.openExternal(flashOpenUrl);
  });
  shotThumbWrap.addEventListener("click", () => {
    if (flashRunID) acknowledgeWaitingFlash(flashRunID);
    if (flashOpenUrl) bridge.openExternal(flashOpenUrl);
  });
  shotPop.addEventListener("mouseenter", () => {
    flashHovered = true;
    if (flashHideTimer) {
      clearTimeout(flashHideTimer);
      flashHideTimer = null;
    }
  });
  shotPop.addEventListener("mouseleave", () => {
    flashHovered = false;
    if (!shotPop.hidden) scheduleShotPopHide();
  });
  if (shotDot) {
    shotDot.addEventListener("mouseenter", () => {
      if (flashRunID && flashRunID !== "__quota__") {
        acknowledgeDotBlink(flashRunID);
      }
      shotDot.classList.remove("is-flash-yellow", "is-shot-blink");
    });
  }

  shotImg.addEventListener("error", () => {
    const fallback = shotImg.getAttribute("data-fallback-src");
    if (fallback && shotImg.src !== fallback) {
      shotImg.src = fallback;
    }
  });

  function showFlashPop(agent, kind, shot) {
    if (!agent || !prefs.shotPopupEnabled) return;
    if (isShowingActiveSecurityAskPop() || isShowingActiveUserQuestionPop()) return;
    if (isPrivatePopupMuted(agent)) return;
    if (kind === "shot" && !canShowShotPopupForAgent(agent)) return;
    if (kind === "start" && !canShowStartPopup()) return;
    if (kind === "question" && !canShowQuestionPopup()) return;
    if (kind === "done" && !canShowDonePopup()) return;
    flashAlertID = "";
    flashQuestionID = "";
    flashQuestionRenderSig = "";
    if (shotWatchtowerEl) {
      shotWatchtowerEl.textContent = "";
      shotWatchtowerEl.hidden = true;
    }
    if (shotQuestionEl) {
      shotQuestionEl.textContent = "";
      shotQuestionEl.hidden = true;
    }
    if (shotFoot) shotFoot.hidden = false;
    if (shotActionsEl) shotActionsEl.hidden = false;
    shotPop.removeAttribute("data-wt-action");
    const sameOpenRun = !shotPop.hidden && flashRunID === agent.run_id;
    if (flashRunID !== agent.run_id) {
      clearShotPopExpanded();
    }
    flashRunID = agent.run_id;
    flashOpenUrl = agent.is_preview
      ? ""
      : resolveAgentStepURL(agent, kind === "question" || isAgentWaitingForUser(agent));
    shotPop.setAttribute("data-flash-kind", kind || "shot");
    const shotShortTitle = expandedPromptTitle(agent.label, agent.prompt) || "Agent run";
    const shotPromptTxt = agentPromptTooltipText(agent);
    if (shotPromptTxt) shotTitle.setAttribute("data-full-prompt", shotPromptTxt);
    else shotTitle.removeAttribute("data-full-prompt");
    configureExpandableText(shotTitle, shotTitleExpand, shotHead, {
      key: "shot-title:" + agent.run_id,
      collapsedText: shotShortTitle,
      fullText: shotPromptTxt || shotShortTitle,
      noun: "prompt",
      slot: "shot-title",
      isCommand: false,
    });
    shotLinkBtn.textContent = kind === "question" ? questionActionLabel(agent) : "Open run \u2192";
    shotLinkBtn.hidden = !!agent.is_preview;
    flashHarnessAction = resolveAgentHarnessAction(agent);
    applyHarnessButton(shotHarnessBtn, flashHarnessAction, true);
    applyHarnessCliCopyBtn(shotHarnessCliBtn, flashHarnessAction);

    syncShotPopDot(agent, Date.now(), { opening: !sameOpenRun });

    const effectiveShot = canShowShotPopupForAgent(agent) ? shot : null;
    const shotPrimary = effectiveShot ? effectiveShot.thumb_url || effectiveShot.image_url : "";
    if (effectiveShot && shotPrimary) {
      shotThumbWrap.hidden = false;
      const sep = shotPrimary.includes("?") ? "&" : "?";
      const primarySrc =
        shotPrimary.startsWith("data:") || shotPrimary.includes("/thumb/")
          ? shotPrimary
          : shotPrimary + sep + "v=" + encodeURIComponent(String(effectiveShot.seq || 1));
      const fullSrc = effectiveShot.full_url || "";
      shotImg.removeAttribute("data-upgraded");
      shotImg.setAttribute("data-thumb-src", primarySrc);
      shotImg.setAttribute("data-fallback-src", fullSrc);
      shotImg.src = primarySrc;
      if (fullSrc && fullSrc !== primarySrc) {
        scheduleShotFullUpgrade(agent.run_id, fullSrc);
      } else {
        cancelShotFullUpgrade();
      }
      shotSeq.textContent = "#" + String(effectiveShot.seq || 1);
      let shortShotCap = "";
      let fullShotCap = "";
      if (kind === "question") {
        if (agent.activity) {
          shortShotCap = "Waiting for user · " + agent.activity;
          fullShotCap = "Waiting for user · " + (activityExpandText(agent) || agent.activity);
        } else {
          shortShotCap = "Waiting for user · " + (effectiveShot.caption || "Question asked");
          fullShotCap = shortShotCap;
        }
      } else {
        shortShotCap =
          effectiveShot.caption || agent.activity || agent.stage_label || "Captured screenshot";
        fullShotCap = effectiveShot.caption
          ? shortShotCap
          : activityExpandText(agent) || shortShotCap;
      }
      configureExpandableText(shotCaption, shotCaptionExpand, shotFoot, {
        key: "shot-caption:" + agent.run_id,
        collapsedText: shortShotCap,
        fullText: fullShotCap,
        noun: effectiveShot.caption ? "details" : activityExpandNoun(agent),
        slot: "shot-caption",
        isCommand: !effectiveShot.caption && agent.stage === "command",
      });
    } else {
      cancelShotFullUpgrade();
      shotThumbWrap.hidden = true;
      let shortNoShotCap = "";
      let fullNoShotCap = "";
      if (kind === "question") {
        if (agent.activity) {
          shortNoShotCap = "Waiting for user · " + agent.activity;
          fullNoShotCap = "Waiting for user · " + (activityExpandText(agent) || agent.activity);
        } else {
          shortNoShotCap = "Agent asked a question — waiting for your answer";
          fullNoShotCap = shortNoShotCap;
        }
      } else if (kind === "start") {
        shortNoShotCap = formatStartCaption(agent);
        fullNoShotCap = formatStartCaptionFull(agent, shortNoShotCap);
      } else if (kind === "done") {
        shortNoShotCap =
          (agent.status_label || "Completed") + " in " + (agent.duration_label || "0s");
        fullNoShotCap = shortNoShotCap;
      } else {
        shortNoShotCap = agent.activity || agent.stage_label || "Working";
        fullNoShotCap = agent.activity
          ? activityExpandText(agent) || shortNoShotCap
          : shortNoShotCap;
      }
      configureExpandableText(shotCaption, shotCaptionExpand, shotFoot, {
        key: "shot-caption:" + agent.run_id,
        collapsedText: shortNoShotCap,
        fullText: fullNoShotCap,
        noun: kind === "done" ? "details" : activityExpandNoun(agent),
        slot: "shot-caption",
        isCommand: kind !== "done" && agent.stage === "command" && !!agent.activity,
      });
    }
    shotCaption.removeAttribute("title");

    shotTokens.textContent = agent.token_summary || "0 tokens";
    shotTokens.title = agent.token_detail || "";

    shotPop.hidden = false;
    syncExpandButtons(shotPop);
    reportLayoutState();
    scheduleShotPopHide();
  }

  let lastlooksBySession = {};
  let lastlooksOrder = [];
  const seenPluginStatus = {};

  const PLUGIN_META_FALLBACK = {
    lastlook: { name: "LastLook", icon: "✦", unit: "brief", verb: "Synthesizing" },
    aegis: { name: "Aegis", icon: "🛡", unit: "scan", verb: "Scanning" },
    attest: { name: "Attest", icon: "✓", unit: "attestation", verb: "Auditing" },
    lore: { name: "ADR", icon: "⚖", unit: "record", verb: "Drafting" },
    adr: { name: "ADR", icon: "⚖", unit: "record", verb: "Drafting" },
    stride: { name: "Stride", icon: "⚡", unit: "audit", verb: "Auditing" },
    schemawatch: { name: "SchemaWatch", icon: "◇", unit: "check", verb: "Checking" },
    debtradar: { name: "DebtRadar", icon: "📡", unit: "scan", verb: "Scanning" },
    polygraph: { name: "Polygraph", icon: "📈", unit: "audit", verb: "Auditing" },
    guidecraft: { name: "GuideCraft", icon: "📖", unit: "guide", verb: "Crafting" },
    shiplog: { name: "ShipLog", icon: "🚀", unit: "release", verb: "Drafting" },
    skilled: { name: "Skilled", icon: "🛠", unit: "skill", verb: "Distilling" },
  };

  function pluginItemKey(p) {
    if (!p) return "";
    if (p.id) return String(p.id);
    return String(p.plugin_id || "lastlook").toLowerCase() + ":" + String(p.session_id || "");
  }

  function isPluginRunning(p) {
    return !!(p && (p.status === "queued" || p.status === "processing"));
  }

  function isPluginHiddenByScope(p) {
    if (!p || !p.session_id) return true;
    if (p.is_mine) return false;
    const vis = String(p.visibility || "private").toLowerCase();
    return vis === "org" || vis === "public";
  }

  function isPluginScopeMuted(p) {
    if (!p || p.is_mine) return false;
    const vis = String(p.visibility || "private").toLowerCase();
    if (vis === "squad" && !isSquadsNotifEnabled()) return true;
    if (vis === "team" && !isTeamsNotifEnabled()) return true;
    return false;
  }

  function pluginTabFor(p) {
    if (!p) return "plugins";
    if (isPluginScopeMuted(p)) return "muted";
    return "plugins";
  }

  function isPluginQuiet(p) {
    if (!p || isPluginHiddenByScope(p)) return true;
    if (isPluginScopeMuted(p)) return true;
    if (!isPluginsNotifEnabled()) return true;
    return false;
  }

  function normalizePluginItem(raw) {
    if (!raw || !raw.session_id) return null;
    const pid = String(raw.plugin_id || "lastlook").toLowerCase();
    const fb = PLUGIN_META_FALLBACK[pid] || {
      name: raw.plugin_name || pid,
      icon: raw.plugin_icon || "✦",
      unit: raw.unit_label || "report",
      verb: "Processing",
    };
    const st = String(raw.status || "ready").toLowerCase();
    const isPend = st === "queued" || st === "processing";
    const stageLbl =
      raw.stage_label ||
      (st === "queued"
        ? "Queued"
        : isPend
          ? fb.verb
          : st === "failed"
            ? "Failed"
            : fb.name + " ready");
    const statusLbl =
      raw.status_label ||
      (isPend ? fb.verb : st === "failed" ? "Failed" : fb.name + " ready");
    const pUrl =
      raw.plugin_url ||
      raw.lastlook_url ||
      "/app/marketplace/" + encodeURIComponent(pid) + "/" + encodeURIComponent(raw.session_id);
    const sUrl =
      raw.session_url || "/app/sessions/" + encodeURIComponent(raw.session_id);
    return {
      id: raw.id || pid + ":" + raw.session_id,
      plugin_id: pid,
      plugin_name: raw.plugin_name || fb.name,
      plugin_icon: raw.plugin_icon || fb.icon,
      unit_label: raw.unit_label || fb.unit,
      session_id: raw.session_id,
      title: raw.title || raw.session_id,
      status: st,
      status_label: statusLbl,
      stage_label: stageLbl,
      score: Number(raw.score) || 0,
      has_score: !!raw.has_score,
      verdict: raw.verdict || "",
      summary: raw.summary || raw.tldr || "",
      plugin_url: pUrl,
      plugin_web_url: raw.plugin_web_url || raw.lastlook_web_url || "",
      open_url: raw.open_url || raw.plugin_web_url || raw.lastlook_web_url || pUrl,
      session_url: sUrl,
      session_web_url: raw.session_web_url || "",
      session_open_url: raw.session_open_url || raw.session_web_url || sUrl,
      visibility: String(raw.visibility || "private").toLowerCase(),
      is_mine: !!raw.is_mine,
      owner_email: raw.owner_email || "",
      updated_at: raw.updated_at || "",
      updated_unix_ms: Number(raw.updated_unix_ms) || 0,
    };
  }

  function normalizeIncomingPlugins(payload) {
    if (Array.isArray(payload.plugins) && (payload.plugins.length > 0 || !Array.isArray(payload.lastlooks) || payload.lastlooks.length === 0)) {
      const out = [];
      for (const raw of payload.plugins) {
        const norm = normalizePluginItem(raw);
        if (norm && !isPluginHiddenByScope(norm)) out.push(norm);
      }
      return out;
    }
    if (Array.isArray(payload.lastlooks)) {
      const out = [];
      for (const c of payload.lastlooks) {
        const norm = normalizePluginItem({ ...c, plugin_id: "lastlook" });
        if (norm && !isPluginHiddenByScope(norm)) out.push(norm);
      }
      return out;
    }
    return [];
  }

  function formatPluginVerdictSummary(p) {
    if (!p) return "";
    const parts = [];
    if (p.has_score && p.status === "ready") parts.push(p.score + "/100");
    if (p.verdict) parts.push(p.verdict);
    return parts.join(" · ");
  }

  const PLUGIN_PURPOSE_BY_ID = {
    lastlook: "Synthesizes AI engineering briefs with merge verdict, triaged diffs, risk findings, and visual proof",
    lore: "Drafts concise, illustrative Architecture Decision Records on demand (context, diagram, rejected options, trade-offs)",
    adr: "Drafts concise, illustrative Architecture Decision Records on demand (context, diagram, rejected options, trade-offs)",
    stride: "Scores session execution efficiency (0–100), spots retry loops & file churn, and generates AGENTS.md rules",
    debtradar: "Scans reasoning traces and diffs for silent workarounds, weakened tests, and hidden pre-merge shortcuts",
    aegis: "Audits application security, secret leaks, and attack surface across OWASP ASVS & ISO 27001:2022",
    attest: "Evaluates SOC 2 Type II, GDPR, ISO 27001:2022 & OWASP ASVS compliance controls and PII boundaries",
    schemawatch: "Flags breaking API routes, wire schema changes, unsafe SQL migrations, and env/CLI config drift",
    guidecraft: "Converts verified browser and app sessions into annotated step-by-step product guides",
    shiplog: "Drafts customer changelogs, sales & support demo guides, and technical upgrade notes",
    techradar: "Sweeps session languages, frameworks, tools, and migrations onto your living company technology sonar",
    testforge: "Synthesizes runnable Playwright & Cypress E2E specs plus unit and failure-grounded regression tests",
    skilled: "Distills one or more completed sessions on demand into a reusable SKILL.md skill with harness install guides",
  };

  function pluginTooltipForItem(p) {
    if (!p) return "";
    const name = p.plugin_name || p.plugin_id || "Plugin";
    const purpose =
      PLUGIN_PURPOSE_BY_ID[String(p.plugin_id || "").toLowerCase()] ||
      "Post-session Marketplace plugin";
    if (isPluginRunning(p)) {
      return name + " (Running) — " + purpose;
    }
    const vs = formatPluginVerdictSummary(p);
    const head = vs ? name + " (" + vs + ")" : name;
    return head + " — Open result · " + purpose;
  }

  function pluginPillBadgeTooltip(p) {
    if (!p) return "";
    const name = p.plugin_name || p.plugin_id || "Plugin";
    const purpose =
      PLUGIN_PURPOSE_BY_ID[String(p.plugin_id || "").toLowerCase()] ||
      "Post-session Marketplace plugin";
    return name + " — " + purpose;
  }

  function formatPluginActionPillText(p, includeName) {
    if (!p) return "Open \u2192";
    if (isPluginRunning(p)) return "⟳ Ready soon\u2026";
    if (p.status === "failed") return "Failed \u2192";
    const icon = p.plugin_icon || "✦";
    const scorePart = p.has_score ? " · " + p.score : "";
    if (includeName) {
      return icon + " " + p.plugin_name + scorePart + " \u2192";
    }
    return icon + (p.has_score ? " " + p.score + "/100" : " Open") + " \u2192";
  }

  function pluginToRailAgent(p) {
    if (!p) return null;
    const isPend = isPluginRunning(p);
    const isErr = p.status === "failed";
    const vs = formatPluginVerdictSummary(p);
    return {
      run_id: "plugin:" + pluginItemKey(p),
      is_plugin_item: true,
      session_id: p.session_id,
      label: (p.plugin_icon || "✦") + " " + p.plugin_name + " · " + (p.title || p.session_id),
      prompt: p.summary || p.title || p.session_id,
      open_url: p.open_url || p.plugin_web_url || p.plugin_url,
      web_url: p.plugin_web_url || "",
      run_url: p.plugin_url,
      step_url: p.plugin_url,
      visibility: p.visibility || "private",
      is_mine: !!p.is_mine,
      running: isPend,
      finalized: !isPend,
      status: isPend ? "running" : isErr ? "error" : "completed",
      status_label: p.status_label || (isPend ? "Processing" : "Ready"),
      stage: p.status === "queued" ? "starting" : isPend ? "responding" : isErr ? "error" : "completed",
      stage_label: p.stage_label || p.plugin_name,
      stage_color: resolvePluginDotColor(p),
      thinking_level: "medium",
      thinking_label: p.plugin_name,
      progress: isPend ? (p.status === "queued" ? 15 : 55) : 100,
      progress_ceiling: isPend ? (p.status === "queued" ? 40 : 85) : 100,
      activity: p.summary || vs || "",
      duration_label: isPend ? "Active" : "Ready",
      token_summary: vs || p.plugin_name,
      token_detail: "",
    };
  }

  function showPluginFlashPop(p) {
    if (!p || !prefs.shotPopupEnabled || isPluginQuiet(p) || isPrivatePopupMuted(p)) return;
    if (isShowingActiveSecurityAskPop()) return;
    const isReady = p.status === "ready";
    const isErr = p.status === "failed";
    if (isReady || isErr) {
      if (!canShowDonePopup()) return;
    } else if (!canShowStartPopup()) {
      return;
    }
    cancelShotFullUpgrade();
    if (isShowingActiveUserQuestionPop()) return;
    flashAlertID = "";
    flashQuestionID = "";
    flashQuestionRenderSig = "";
    if (shotWatchtowerEl) {
      shotWatchtowerEl.textContent = "";
      shotWatchtowerEl.hidden = true;
    }
    if (shotQuestionEl) {
      shotQuestionEl.textContent = "";
      shotQuestionEl.hidden = true;
    }
    if (shotFoot) shotFoot.hidden = false;
    if (shotActionsEl) shotActionsEl.hidden = false;
    shotPop.removeAttribute("data-wt-action");
    const nextPluginFlashID = "plugin:" + pluginItemKey(p);
    const sameOpenPlugin = !shotPop.hidden && flashRunID === nextPluginFlashID;
    if (flashRunID !== nextPluginFlashID) clearShotPopExpanded();
    flashRunID = nextPluginFlashID;
    flashOpenUrl =
      p.open_url || p.plugin_web_url || p.plugin_url || "/app/marketplace";
    flashHarnessAction = null;
    applyHarnessButton(shotHarnessBtn, null, true);
    applyHarnessCliCopyBtn(shotHarnessCliBtn, null);
    shotPop.classList.remove("is-flash-red");
    shotPop.setAttribute("data-flash-kind", isReady || isErr ? "done" : "start");
    const pTitleText =
      (isReady
        ? (p.plugin_icon || "✦") + " " + p.plugin_name + " ready: "
        : isErr
          ? (p.plugin_icon || "✦") + " " + p.plugin_name + " failed: "
          : "⟳ " + p.plugin_name + " requested: ") + (p.title || p.session_id);
    shotTitle.removeAttribute("data-full-prompt");
    configureExpandableText(shotTitle, shotTitleExpand, shotHead, {
      key: "shot-title:" + nextPluginFlashID,
      collapsedText: pTitleText,
      fullText: pTitleText,
      noun: "title",
      slot: "shot-title",
      isCommand: false,
    });
    shotLinkBtn.textContent = isReady
      ? p.plugin_name + " \u2192"
      : isErr
        ? "Inspect \u2192"
        : "Ready soon\u2026";
    shotLinkBtn.hidden = false;
    syncShotPopDot(pluginToRailAgent(p), Date.now(), { opening: !sameOpenPlugin });
    shotThumbWrap.hidden = true;
    const vs = formatPluginVerdictSummary(p);
    const pCapText = isReady
      ? (vs ? vs + (p.summary ? " · " : "") : "") +
        (p.summary || p.plugin_name + " " + (p.unit_label || "report") + " is ready to review")
      : isErr
        ? p.summary || p.plugin_name + " failed"
        : p.stage_label + " — it will be ready soon";
    configureExpandableText(shotCaption, shotCaptionExpand, shotFoot, {
      key: "shot-caption:" + nextPluginFlashID,
      collapsedText: pCapText,
      fullText: pCapText,
      noun: "details",
      slot: "shot-caption",
      isCommand: false,
    });
    shotCaption.removeAttribute("title");
    shotTokens.textContent = isReady ? vs || p.plugin_name : p.stage_label;
    shotTokens.title = "";
    shotPop.hidden = false;
    syncExpandButtons(shotPop);
    reportLayoutState();
    scheduleShotPopHide();
  }

  function syncOpenPluginFlashPop(p, now) {
    if (!p || !shotPop || shotPop.hidden) return;
    const curKind = shotPop.getAttribute("data-flash-kind");
    if (curKind === "security" || curKind === "user_question") return;
    const railID = "plugin:" + pluginItemKey(p);
    if (flashRunID !== railID) return;
    if (isPluginQuiet(p) || isPrivatePopupMuted(p)) {
      hideShotPop();
      return;
    }
    const isReady = p.status === "ready";
    const isErr = p.status === "failed";
    if (shotPop.getAttribute("data-flash-kind") === "done" && isPluginRunning(p)) {
      hideShotPop();
      return;
    }
    flashOpenUrl =
      p.open_url || p.plugin_web_url || p.plugin_url || "/app/marketplace";
    shotLinkBtn.textContent = isReady
      ? p.plugin_name + " \u2192"
      : isErr
        ? "Inspect \u2192"
        : "Ready soon\u2026";
    const vs = formatPluginVerdictSummary(p);
    const pCapText = isReady
      ? (vs ? vs + (p.summary ? " · " : "") : "") +
        (p.summary || p.plugin_name + " " + (p.unit_label || "report") + " is ready to review")
      : isErr
        ? p.summary || p.plugin_name + " failed"
        : p.stage_label + " — it will be ready soon";
    configureExpandableText(shotCaption, shotCaptionExpand, shotFoot, {
      key: "shot-caption:" + railID,
      collapsedText: pCapText,
      fullText: pCapText,
      noun: "details",
      slot: "shot-caption",
      isCommand: false,
    });
    shotCaption.removeAttribute("title");
    shotTokens.textContent = isReady ? vs || p.plugin_name : p.stage_label;
    shotTokens.title = "";
    syncShotPopDot(pluginToRailAgent(p), now, { opening: false });
    syncExpandButtons(shotPop);
  }

  function showQuotaFlashPop(quota) {
    if (!quota) return;
    if (isShowingActiveSecurityAskPop() || isShowingActiveUserQuestionPop()) return;
    cancelShotFullUpgrade();
    clearPopToneTransition();
    clearDotToneTransition(shotDot);
    if (shotDot) shotDot.removeAttribute("data-dot-tone");
    flashAlertID = "";
    flashQuestionID = "";
    flashQuestionRenderSig = "";
    if (shotWatchtowerEl) {
      shotWatchtowerEl.textContent = "";
      shotWatchtowerEl.hidden = true;
    }
    if (shotQuestionEl) {
      shotQuestionEl.textContent = "";
      shotQuestionEl.hidden = true;
    }
    if (shotFoot) shotFoot.hidden = false;
    if (shotActionsEl) shotActionsEl.hidden = false;
    shotPop.removeAttribute("data-wt-action");
    shotPop.removeAttribute("data-pop-tone");
    if (flashRunID !== "__quota__") clearShotPopExpanded();
    flashRunID = "__quota__";
    flashOpenUrl = quota.open_url || quota.upgrade_url || "/app/billing";
    flashHarnessAction = null;
    applyHarnessButton(shotHarnessBtn, null, true);
    applyHarnessCliCopyBtn(shotHarnessCliBtn, null);
    shotPop.classList.remove("is-flash-red");
    shotPop.setAttribute("data-flash-kind", "quota");
    const qTitleText = quota.blocked_label
      ? "Run paused · " + quota.blocked_label
      : "Monthly run limit reached";
    shotTitle.removeAttribute("data-full-prompt");
    configureExpandableText(shotTitle, shotTitleExpand, shotHead, {
      key: "shot-title:__quota__",
      collapsedText: qTitleText,
      fullText: qTitleText,
      noun: "title",
      slot: "shot-title",
      isCommand: false,
    });
    shotLinkBtn.textContent = "Upgrade \u2192";
    shotLinkBtn.hidden = false;
    shotDot.className = "agent-dot is-error";
    setDotStyle(shotDot, "#f87171", 100);
    shotThumbWrap.hidden = true;
    const qCapText =
      String(quota.monthly_runs || 0) +
      " / " +
      String(quota.monthly_limit || 0) +
      " monthly runs used on " +
      (quota.plan_name || "Free");
    configureExpandableText(shotCaption, shotCaptionExpand, shotFoot, {
      key: "shot-caption:__quota__",
      collapsedText: qCapText,
      fullText: qCapText,
      noun: "details",
      slot: "shot-caption",
      isCommand: false,
    });
    shotCaption.removeAttribute("title");
    shotTokens.textContent = "0 runs left";
    shotTokens.title = "";
    shotPop.hidden = false;
    syncExpandButtons(shotPop);
    reportLayoutState();
    scheduleShotPopHide();
  }

  function syncOpenFlashPop(agent) {
    if (shotPop.hidden || !agent || flashRunID !== agent.run_id) return;
    const curKind = shotPop.getAttribute("data-flash-kind");
    if (curKind === "security" || curKind === "user_question") return;
    if (isPrivatePopupMuted(agent)) {
      hideShotPop();
      return;
    }
    shotTokens.textContent = agent.token_summary || "0 tokens";
    shotTokens.title = agent.token_detail || "";
    if (!agent.is_preview) {
      const nextShotShort = expandedPromptTitle(agent.label, agent.prompt) || "Agent run";
      const nextShotPrompt = agentPromptTooltipText(agent);
      if (nextShotPrompt) shotTitle.setAttribute("data-full-prompt", nextShotPrompt);
      else shotTitle.removeAttribute("data-full-prompt");
      configureExpandableText(shotTitle, shotTitleExpand, shotHead, {
        key: "shot-title:" + agent.run_id,
        collapsedText: nextShotShort,
        fullText: nextShotPrompt || nextShotShort,
        noun: "prompt",
        slot: "shot-title",
        isCommand: false,
      });
      flashOpenUrl = resolveAgentStepURL(agent, isAgentWaitingForUser(agent));
      flashHarnessAction = resolveAgentHarnessAction(agent);
      applyHarnessButton(shotHarnessBtn, flashHarnessAction, true);
      applyHarnessCliCopyBtn(shotHarnessCliBtn, flashHarnessAction);
    }
    const syncNow = Date.now();
    const curFlashKind = shotPop.getAttribute("data-flash-kind");
    if (curFlashKind === "done" && agent.running && !agent.finalized) {
      hideShotPop();
      return;
    }
    syncShotPopDot(agent, syncNow, { opening: false });
    if (curFlashKind === "question") {
      if (isAgentWaitingForUser(agent)) {
        shotLinkBtn.textContent = questionActionLabel(agent);
        const qCap = agent.activity
          ? "Waiting for user · " + agent.activity
          : "Agent asked a question — waiting for your answer";
        const qCapFull = agent.activity
          ? "Waiting for user · " + (activityExpandText(agent) || agent.activity)
          : qCap;
        configureExpandableText(shotCaption, shotCaptionExpand, shotFoot, {
          key: "shot-caption:" + agent.run_id,
          collapsedText: qCap,
          fullText: qCapFull,
          noun: "question",
          slot: "shot-caption",
          isCommand: false,
        });
        shotCaption.removeAttribute("title");
      } else {
        shotPop.classList.remove("is-flash-red");
        if (agent.finalized) {
          if (canShowDonePopupForAgent(agent)) {
            shotPop.setAttribute("data-flash-kind", "done");
          } else if (!canShowStartPopup()) {
            hideShotPop();
            return;
          }
          shotLinkBtn.textContent = "Open run \u2192";
          const doneFromQCap =
            (agent.status_label || "Completed") + " in " + (agent.duration_label || "0s");
          configureExpandableText(shotCaption, shotCaptionExpand, shotFoot, {
            key: "shot-caption:" + agent.run_id,
            collapsedText: doneFromQCap,
            fullText: doneFromQCap,
            noun: "details",
            slot: "shot-caption",
            isCommand: false,
          });
          shotCaption.removeAttribute("title");
          scheduleShotPopHide();
        } else {
          if (!canShowStartPopup()) {
            hideShotPop();
            return;
          }
          shotPop.setAttribute("data-flash-kind", "start");
          shotLinkBtn.textContent = "Open run \u2192";
          const startCap = formatStartCaption(agent);
          configureExpandableText(shotCaption, shotCaptionExpand, shotFoot, {
            key: "shot-caption:" + agent.run_id,
            collapsedText: startCap,
            fullText: formatStartCaptionFull(agent, startCap),
            noun: activityExpandNoun(agent),
            slot: "shot-caption",
            isCommand: agent.stage === "command" && !!agent.activity,
          });
          shotCaption.removeAttribute("title");
          scheduleShotPopHide();
        }
      }
    } else if (curFlashKind === "start" && shotThumbWrap.hidden) {
      if (isAgentWaitingForUser(agent)) {
        if (
          canShowQuestionPopup() &&
          !hasActiveUserQuestionForAgent(agent, syncNow) &&
          !isQuestionRunHandedOff(agent, syncNow)
        ) {
          shotPop.setAttribute("data-flash-kind", "question");
          shotLinkBtn.textContent = questionActionLabel(agent);
          flashOpenUrl = agent.is_preview ? "" : resolveAgentStepURL(agent, true);
          const upCap = agent.activity
            ? "Waiting for user · " + agent.activity
            : "Agent asked a question — waiting for your answer";
          const upCapFull = agent.activity
            ? "Waiting for user · " + (activityExpandText(agent) || agent.activity)
            : upCap;
          configureExpandableText(shotCaption, shotCaptionExpand, shotFoot, {
            key: "shot-caption:" + agent.run_id,
            collapsedText: upCap,
            fullText: upCapFull,
            noun: "question",
            slot: "shot-caption",
            isCommand: false,
          });
          shotCaption.removeAttribute("title");
          scheduleShotPopHide();
        }
      } else if (agent.finalized) {
        const finCap =
          (agent.status_label || "Completed") + " in " + (agent.duration_label || "0s");
        configureExpandableText(shotCaption, shotCaptionExpand, shotFoot, {
          key: "shot-caption:" + agent.run_id,
          collapsedText: finCap,
          fullText: finCap,
          noun: "details",
          slot: "shot-caption",
          isCommand: false,
        });
        shotCaption.removeAttribute("title");
      } else {
        const prevCfg = shotCaption._expandCfg;
        const prevCap = prevCfg ? prevCfg.collapsedText : shotCaption.textContent || "";
        const prevCapFull = prevCfg ? prevCfg.fullText : prevCap;
        const nextCap = formatStartCaption(agent);
        const nextCapFull = formatStartCaptionFull(agent, nextCap);
        if (nextCap && (nextCap !== prevCap || nextCapFull !== prevCapFull)) {
          configureExpandableText(shotCaption, shotCaptionExpand, shotFoot, {
            key: "shot-caption:" + agent.run_id,
            collapsedText: nextCap,
            fullText: nextCapFull,
            noun: activityExpandNoun(agent),
            slot: "shot-caption",
            isCommand: agent.stage === "command" && !!agent.activity,
          });
          shotCaption.removeAttribute("title");
          const anim = ensureAnim(agent.run_id);
          if (
            !anim.startUpgraded &&
            agent.stage &&
            agent.stage !== "starting" &&
            agent.stage !== "planning"
          ) {
            anim.startUpgraded = true;
            scheduleShotPopHide();
          }
        }
      }
    }
    syncExpandButtons(shotPop);
  }

  function lookupAgent(runID) {
    if (previewAgent && previewAgent.run_id === runID) return previewAgent;
    if (typeof runID === "string" && runID.startsWith("wt:")) {
      const aID = runID.slice("wt:".length);
      const al = watchtowerAlertsByID[aID];
      return al && isWatchtowerAlertActive(al) ? watchtowerAlertToRailAgent(al) : null;
    }
    if (typeof runID === "string" && runID.startsWith("uq:")) {
      const qID = runID.slice("uq:".length);
      const q = userQuestionsByID[qID];
      return q && isUserQuestionActive(q) ? userQuestionToRailAgent(q) : null;
    }
    if (typeof runID === "string" && runID.startsWith("plugin:")) {
      const pKey = runID.slice("plugin:".length);
      const pItem = pluginsRunningByID[pKey] || pluginsDoneByID[pKey];
      return pItem ? pluginToRailAgent(pItem) : null;
    }
    return agentsByID[runID] || doneByID[runID] || null;
  }

  function positionDotPopover(anchor) {
    if (!anchor || dotPopover.hidden) return;
    const edge = sanitizeDockEdge(prefs.dockEdge);
    const rect = anchor.getBoundingClientRect();
    const railRect = dockRail ? dockRail.getBoundingClientRect() : rect;
    const popW = dotPopover.offsetWidth || 320;
    const popH = dotPopover.offsetHeight || 156;
    const margin = 12;

    if (edge === "top" || edge === "bottom") {
      const centerX = rect.left + rect.width / 2;
      let left = Math.round(centerX - popW / 2);
      const maxLeft = Math.max(margin, window.innerWidth - popW - margin);
      if (left < margin) left = margin;
      if (left > maxLeft) left = maxLeft;
      dotPopover.style.left = left + "px";
      dotPopover.style.right = "auto";
      if (edge === "top") {
        const top = Math.min(
          Math.max(margin, Math.round(railRect.bottom + 8)),
          Math.max(margin, window.innerHeight - popH - margin)
        );
        dotPopover.style.top = top + "px";
        dotPopover.style.bottom = "auto";
      } else {
        const bottom = Math.min(
          Math.max(margin, Math.round(window.innerHeight - railRect.top + 8)),
          Math.max(margin, window.innerHeight - popH - margin)
        );
        dotPopover.style.top = "auto";
        dotPopover.style.bottom = bottom + "px";
      }
      return;
    }

    dotPopover.style.bottom = "auto";
    if (edge === "left") {
      dotPopover.style.left = Math.max(42, Math.round(railRect.right + 8)) + "px";
      dotPopover.style.right = "auto";
    } else {
      dotPopover.style.right = Math.max(42, Math.round(window.innerWidth - railRect.left + 8)) + "px";
      dotPopover.style.left = "auto";
    }
    const centerY = rect.top + rect.height / 2;
    let top = Math.round(centerY - popH / 2);
    const minTop = 16;
    const maxTop = Math.max(minTop, window.innerHeight - popH - 16);
    if (top < minTop) top = minTop;
    if (top > maxTop) top = maxTop;
    dotPopover.style.top = top + "px";
  }

  function isTooltipInPopover() {
    if (tipAnchorEl && dotPopover && dotPopover.contains(tipAnchorEl)) return true;
    const rid = String(tipRunID || "");
    if (rid.startsWith("copy:pop-")) return true;
    if (dotPopover && !dotPopover.hidden && panel && panel.hidden) {
      if (tipSlot === "action-tip" && (rid.startsWith("bg:") || rid.startsWith("wt:popover:"))) {
        return true;
      }
      if (tipSlot === "plugin-tip" && (rid.startsWith("pill:") || rid.startsWith("row-title:") || rid.startsWith("badge:"))) {
        return true;
      }
    }
    return false;
  }

  function resolvePopoverSession(runID, agent) {
    if (typeof runID === "string" && runID.startsWith("wt:")) {
      const aID = runID.slice("wt:".length);
      const al = watchtowerAlertsByID[aID];
      if (!al || !isWatchtowerAlertActive(al)) return null;
      const synAgent = agent || watchtowerAlertToRailAgent(al);
      const synTitle = "Watchtower · " + (al.rule_name || al.rule_id || "Security alert");
      return {
        kind: "agent",
        tab: "live",
        group: {
          key: runID,
          title: synTitle,
          tooltip: al.message || synTitle,
          openUrl: al.open_url || "",
          harnessAction: null,
          isPreview: false,
          isWatchtowerSynthetic: true,
          watchtowerAlert: al,
          runningRuns: synAgent ? [synAgent] : [],
          doneRuns: [],
        },
      };
    }
    const allByID = buildAllKnownAgentsMap();
    if (typeof runID === "string" && runID.startsWith("plugin:")) {
      const pKey = runID.slice("plugin:".length);
      const pItem = pluginsRunningByID[pKey] || pluginsDoneByID[pKey];
      if (!pItem) return null;
      const tab = pluginTabFor(pItem);
      const pRunning = [];
      const pDone = [];
      let sawTarget = false;
      for (const id of pluginsRunningOrder) {
        const rp = pluginsRunningByID[id];
        if (!rp || pluginTabFor(rp) !== tab) continue;
        if (id === pKey) sawTarget = true;
        pRunning.push(rp);
      }
      for (const id of pluginsDoneOrder) {
        const dp = pluginsDoneByID[id];
        if (!dp || pluginTabFor(dp) !== tab) continue;
        if (id === pKey) sawTarget = true;
        pDone.push(dp);
      }
      if (!sawTarget) {
        if (isPluginRunning(pItem)) pRunning.push(pItem);
        else pDone.push(pItem);
      }
      const grouped = groupPluginsIntoSessions(pRunning, pDone, allByID);
      const targetKey = pItem.session_id;
      const allGroups = grouped.runningGroups.concat(grouped.doneGroups);
      let match = null;
      for (const g of allGroups) {
        if (g.key === targetKey) {
          match = g;
          break;
        }
      }
      return match ? { kind: "plugin", tab, group: match, pluginKey: pKey } : null;
    }
    if (!agent) return null;
    if (agent.run_id && !allByID[agent.run_id]) allByID[agent.run_id] = agent;
    const tab = agentTabFor(agent);
    const tabRunning = [];
    const tabDone = [];
    let sawTarget = false;
    if (previewAgent && tab === "live") {
      if (previewAgent.run_id === agent.run_id) sawTarget = true;
      if (previewAgent.running) tabRunning.push(previewAgent);
      else if (previewAgent.finalized) tabDone.push(previewAgent);
    }
    for (const rID of runningOrder) {
      const ra = agentsByID[rID];
      if (!ra || agentTabFor(ra) !== tab) continue;
      if (rID === agent.run_id) sawTarget = true;
      tabRunning.push(ra);
    }
    for (const dID of doneOrder) {
      const da = doneByID[dID];
      if (!da || agentTabFor(da) !== tab) continue;
      if (dID === agent.run_id) sawTarget = true;
      tabDone.push(da);
    }
    if (!sawTarget) {
      if (agent.running && !agent.finalized) tabRunning.push(agent);
      else tabDone.push(agent);
    }
    const grouped = groupTabRunsIntoSessions(tabRunning, tabDone, allByID);
    const targetKey = effectiveSessionKey(agent, allByID);
    const allGroups = grouped.runningGroups.concat(grouped.doneGroups);
    let match = null;
    for (const g of allGroups) {
      if (g.key === targetKey) {
        match = g;
        break;
      }
    }
    return match ? { kind: "agent", tab, group: match } : null;
  }

  function tagPopoverCompatAttrs(sessLi, runID, resolved) {
    if (!sessLi || !resolved) return;
    const tag = (el, attr) => {
      if (el) el.setAttribute(attr, "");
    };
    const isPlugin = resolved.kind === "plugin";
    const safeTarget = String(isPlugin ? resolved.pluginKey : runID || "").replace(/"/g, "");
    const hoveredRow = safeTarget
      ? sessLi.querySelector(
          isPlugin ? `[data-plugin-row="${safeTarget}"]` : `[data-agent-row="${safeTarget}"]`
        )
      : null;
    const sessHarnessEl = sessLi.querySelector(".agent-session-actions [data-harness-link]");
    const sessHarnessCliEl = sessLi.querySelector(".agent-session-actions .agent-harness-copy-btn");

    if (hoveredRow) {
      if (sessLi.querySelectorAll(".agent-item").length > 1) {
        hoveredRow.classList.add("is-popover-hovered");
        hoveredRow.setAttribute("data-pop-active-row", "true");
      }
      tag(hoveredRow.querySelector(".agent-dot"), "data-pop-dot");
      tag(hoveredRow.querySelector(".agent-item-title"), "data-pop-title");
      tag(hoveredRow.querySelector('[data-expand-btn="item-title"]'), "data-pop-title-expand");
      tag(hoveredRow.querySelector(".agent-stage-text"), "data-pop-stage");
      tag(hoveredRow.querySelector(".agent-pct"), "data-pop-pct");
      tag(hoveredRow.querySelector(".agent-thinking-pill"), "data-pop-thinking");
      tag(hoveredRow.querySelector(".agent-progress-track"), "data-pop-track");
      tag(hoveredRow.querySelector(".agent-progress-fill"), "data-pop-bar");
      tag(hoveredRow.querySelector(".agent-progress-meta"), "data-pop-prog-meta");
      tag(hoveredRow.querySelector(".agent-progress-source"), "data-pop-prog-source");
      tag(hoveredRow.querySelector(".agent-progress-label"), "data-pop-prog-label");
      tag(hoveredRow.querySelector(".agent-item-activity"), "data-pop-activity");
      tag(hoveredRow.querySelector('[data-expand-btn="item-activity"]'), "data-pop-activity-expand");
      tag(hoveredRow.querySelector("[data-agent-dur]"), "data-pop-duration");
      tag(hoveredRow.querySelector("[data-agent-tokens]"), "data-pop-tokens");
      tag(
        hoveredRow.querySelector(".agent-step-link") ||
          hoveredRow.querySelector(".agent-open-btn") ||
          sessLi.querySelector(".agent-session-link"),
        "data-pop-open"
      );
      tag(hoveredRow.querySelector("[data-harness-link]") || sessHarnessEl, "data-pop-harness");
      tag(
        hoveredRow.querySelector(".agent-harness-copy-btn") || sessHarnessCliEl,
        "data-pop-harness-cli"
      );
    } else {
      tag(sessLi.querySelector(".agent-session-head .agent-dot"), "data-pop-dot");
      tag(sessLi.querySelector(".agent-session-title"), "data-pop-title");
      tag(
        sessLi.querySelector('.agent-session-head > [data-expand-btn="session-title"]'),
        "data-pop-title-expand"
      );
      const footStatus = sessLi.querySelector(".agent-session-foot > span:first-child");
      tag(footStatus, "data-pop-stage");
      tag(footStatus, "data-pop-duration");
      tag(sessLi.querySelector("[data-session-tokens]"), "data-pop-tokens");
      tag(sessLi.querySelector(".agent-session-link"), "data-pop-open");
      tag(sessHarnessEl, "data-pop-harness");
      tag(sessHarnessCliEl, "data-pop-harness-cli");
    }
  }

  function clearDotPopoverDOM() {
    if (popSessionList) {
      popSessionList.textContent = "";
      popSessionList.scrollTop = 0;
    }
    dotPopover.removeAttribute("data-pop-session-key");
    dotPopover.classList.remove("is-waiting", "is-security-alert", "is-flash-red", "is-flash-blue", "is-flash-yellow");
  }

  function renderDotPopoverContent(agent) {
    if (!agent || !popSessionList) return;
    if (!forceFollowUpRender && isFocusedInFollowUp(dotPopover)) return;
    const runID = activeHoverRunID || agent.run_id;
    const resolved = resolvePopoverSession(runID, agent);
    if (!resolved) {
      clearDotPopoverDOM();
      return;
    }
    const now = Date.now();
    const sessKeyAttr = resolved.tab + ":" + resolved.group.key;
    const prevKeyAttr = dotPopover.getAttribute("data-pop-session-key") || "";
    const prevScrollTop = prevKeyAttr === sessKeyAttr ? popSessionList.scrollTop : 0;

    const popOpts = {
      tab: resolved.tab,
      keyPrefix: "pop:",
      inPopover: true,
      onTextExpandToggle: () => {
        if (!dotPopover.hidden && activeAnchorEl) positionDotPopover(activeAnchorEl);
        reportLayoutState();
      },
    };
    const sessLi =
      resolved.kind === "plugin"
        ? renderPluginSessionGroup(resolved.group, now, popOpts)
        : renderSessionGroup(resolved.group, now, popOpts);

    tagPopoverCompatAttrs(sessLi, runID, resolved);

    dotPopover.setAttribute("data-pop-session-key", sessKeyAttr);
    dotPopover.classList.toggle("is-waiting", sessLi.classList.contains("is-waiting"));
    dotPopover.classList.toggle("is-security-alert", sessLi.classList.contains("is-security-alert"));
    dotPopover.classList.toggle("is-flash-red", sessLi.classList.contains("is-flash-red"));
    dotPopover.classList.toggle("is-flash-blue", sessLi.classList.contains("is-flash-blue"));
    dotPopover.classList.toggle("is-flash-yellow", sessLi.classList.contains("is-flash-yellow"));

    popSessionList.textContent = "";
    popSessionList.appendChild(sessLi);
    if (prevScrollTop > 0) popSessionList.scrollTop = prevScrollTop;

    if (!dotPopover.hidden) {
      syncExpandButtons(dotPopover);
      if (activeAnchorEl) positionDotPopover(activeAnchorEl);
    }
  }

  dotPopover.addEventListener("click", () => {
    if (activeHoverRunID) acknowledgeDotBlink(activeHoverRunID);
  });

  function showDotPopover(runID, anchor) {
    const agent = lookupAgent(runID);
    if (!agent) return;
    if (hoverCloseTimer) {
      clearTimeout(hoverCloseTimer);
      hoverCloseTimer = null;
    }
    if (activeHoverRunID && activeHoverRunID !== runID) {
      clearDotPopoverExpanded();
      if (popSessionList) popSessionList.scrollTop = 0;
    }
    activeHoverRunID = runID;
    activeAnchorEl = anchor || activeAnchorEl;
    renderDotPopoverContent(agent);
    dotPopover.hidden = false;
    syncExpandButtons(dotPopover);
    positionDotPopover(activeAnchorEl);
    reportLayoutState();
  }

  function hideDotPopover(immediate) {
    if (hoverCloseTimer) {
      clearTimeout(hoverCloseTimer);
      hoverCloseTimer = null;
    }
    const doHide = () => {
      if (isTooltipInPopover()) {
        hidePromptTooltip(true);
      }
      clearDotPopoverExpanded();
      activeHoverRunID = "";
      activeAnchorEl = null;
      clearDotPopoverDOM();
      dotPopover.hidden = true;
      reportLayoutState();
    };
    if (immediate) {
      doHide();
      return;
    }
    hoverCloseTimer = setTimeout(doHide, 200);
  }

  dotPopover.addEventListener("mouseenter", () => {
    if (hoverCloseTimer) {
      clearTimeout(hoverCloseTimer);
      hoverCloseTimer = null;
    }
    if (activeHoverRunID) acknowledgeDotBlink(activeHoverRunID);
  });
  dotPopover.addEventListener("mouseleave", () => {
    if (isFocusedInFollowUp(dotPopover)) return;
    hideDotPopover(false);
  });

  function agentPromptTooltipText(agent) {
    if (!agent) return "";
    const p = String(agent.prompt || "").trim();
    if (p) return p;
    const l = String(agent.label || "").trim();
    if (l && l !== "Agent run" && l !== "Agent step") return l;
    return "";
  }

  function isPromptActivity(agent) {
    if (!agent) return false;
    const st = String(agent.stage || "");
    if (
      st === "starting" ||
      st === "planning" ||
      st === "reading_prompt" ||
      st === "error" ||
      st === "stopped" ||
      st === "quota"
    ) {
      return !!String(agent.prompt || "").trim();
    }
    const actNorm = normalizeCompareText(agent.activity);
    const prNorm = normalizeCompareText(agent.prompt);
    return !!(actNorm && prNorm && prNorm.startsWith(actNorm));
  }

  function activityExpandText(agent) {
    if (!agent) return "";
    if (isPromptActivity(agent)) {
      const pr = agentPromptTooltipText(agent);
      if (pr) return pr;
    }
    const full = String(agent.activity_full || "").trim();
    if (full) return full;
    return String(agent.activity || "").trim();
  }

  function activityExpandNoun(agent) {
    if (!agent) return "activity";
    if (agent.stage === "command") return "command";
    if (agent.stage === "waiting_for_user") return "question";
    if (isPromptActivity(agent)) return "prompt";
    return "activity";
  }

  function isTextExpanded(key) {
    return !!(key && expandedTextMap[key]);
  }

  function makeTextExpandChevronSVG() {
    const ns = "http://www.w3.org/2000/svg";
    const svg = document.createElementNS(ns, "svg");
    svg.setAttribute("class", "agent-text-expand-icon");
    svg.setAttribute("viewBox", "0 0 16 16");
    svg.setAttribute("aria-hidden", "true");
    const path = document.createElementNS(ns, "path");
    path.setAttribute("d", "M4 6.25L8 10.25 12 6.25");
    path.setAttribute("fill", "none");
    path.setAttribute("stroke", "currentColor");
    path.setAttribute("stroke-width", "1.8");
    path.setAttribute("stroke-linecap", "round");
    path.setAttribute("stroke-linejoin", "round");
    svg.appendChild(path);
    return svg;
  }

  function hasMoreExpandableText(cfg) {
    if (!cfg) return false;
    const c = String(cfg.collapsedText || "").trim();
    const f = String(cfg.fullText || "").trim();
    return !!(f && f !== c);
  }

  function applyExpandableTextDOM(textEl) {
    const cfg = textEl && textEl._expandCfg;
    if (!cfg) return;
    const open = isTextExpanded(cfg.key);
    const noun = cfg.noun || "text";
    textEl.textContent = open
      ? cfg.fullText || cfg.collapsedText || ""
      : cfg.collapsedText || "";
    textEl.classList.toggle("is-expanded", open);
    textEl.classList.toggle("is-command", !!cfg.isCommand);
    if (cfg.rowEl) cfg.rowEl.classList.toggle("is-text-expanded", open);
    if (cfg.btnEl) {
      cfg.btnEl.classList.toggle("is-expanded", open);
      cfg.btnEl.setAttribute("aria-expanded", open ? "true" : "false");
      cfg.btnEl.setAttribute("aria-label", (open ? "Collapse " : "Expand ") + noun);
      if (cfg.slot) cfg.btnEl.setAttribute("data-expand-btn", cfg.slot);
      if (cfg.key) cfg.btnEl.setAttribute("data-expand-key", cfg.key);
      cfg.btnEl.hidden = !(open || hasMoreExpandableText(cfg));
    }
  }

  function configureExpandableText(textEl, btnEl, rowEl, opts) {
    if (!textEl) return;
    const o = opts || {};
    textEl.setAttribute("data-expandable-text", "1");
    textEl._expandCfg = {
      btnEl: btnEl || null,
      rowEl: rowEl || null,
      key: String(o.key || ""),
      collapsedText: String(o.collapsedText || ""),
      fullText: String(o.fullText || ""),
      noun: String(o.noun || "text"),
      slot: String(o.slot || ""),
      isCommand: !!o.isCommand,
    };
    applyExpandableTextDOM(textEl);
  }

  function syncExpandButtons(root) {
    if (!root || root.hidden) return;
    const nodes = root.querySelectorAll('[data-expandable-text="1"]');
    if (!nodes || !nodes.length) return;
    const candidates = [];
    for (const el of nodes) {
      const cfg = el._expandCfg;
      if (!cfg || !cfg.btnEl) continue;
      if (el.hidden || (cfg.rowEl && cfg.rowEl.hidden)) {
        cfg.btnEl.hidden = true;
        continue;
      }
      if (isTextExpanded(cfg.key) || hasMoreExpandableText(cfg)) {
        cfg.btnEl.hidden = false;
        continue;
      }
      cfg.btnEl.hidden = true;
      candidates.push(el);
    }
    if (!candidates.length) return;
    const results = candidates.map((cel) => {
      const cw = cel.clientWidth;
      return cw > 0 && cel.scrollWidth > cw + 1;
    });
    for (let i = 0; i < candidates.length; i++) {
      const ccfg = candidates[i]._expandCfg;
      if (ccfg && ccfg.btnEl) {
        ccfg.btnEl.hidden = !results[i];
      }
    }
  }

  function toggleExpandableText(textEl, onToggle) {
    const cfg = textEl && textEl._expandCfg;
    if (!cfg || !cfg.key) return;
    const next = !isTextExpanded(cfg.key);
    if (next) {
      expandedTextMap[cfg.key] = true;
    } else {
      delete expandedTextMap[cfg.key];
    }
    applyExpandableTextDOM(textEl);
    if (!next && cfg.rowEl) {
      syncExpandButtons(cfg.rowEl);
    }
    if (typeof onToggle === "function") onToggle(next);
  }

  function createTextExpandButton(textEl, slot, noun, onToggle) {
    const btn = document.createElement("button");
    btn.type = "button";
    btn.className = "agent-text-expand-btn";
    btn.setAttribute("data-expand-btn", slot || "text");
    btn.setAttribute("aria-expanded", "false");
    btn.setAttribute("aria-label", "Expand " + (noun || "text"));
    btn.hidden = true;
    btn.appendChild(makeTextExpandChevronSVG());
    btn.addEventListener("click", (ev) => {
      ev.preventDefault();
      ev.stopPropagation();
      toggleExpandableText(textEl, onToggle);
    });
    return btn;
  }

  if (shotTitleExpand) {
    shotTitleExpand.addEventListener("click", (ev) => {
      ev.preventDefault();
      ev.stopPropagation();
      toggleExpandableText(shotTitle, () => {
        reportLayoutState();
        if (!shotPop.hidden) scheduleShotPopHide();
      });
    });
  }
  if (shotCaptionExpand) {
    shotCaptionExpand.addEventListener("click", (ev) => {
      ev.preventDefault();
      ev.stopPropagation();
      toggleExpandableText(shotCaption, () => {
        reportLayoutState();
        if (!shotPop.hidden) scheduleShotPopHide();
      });
    });
  }

  if (typeof ResizeObserver === "function" && panel) {
    try {
      let lastExpandPanelW = 0;
      const expandResizeObs = new ResizeObserver(() => {
        if (panel.hidden) return;
        const w = Math.round(panel.getBoundingClientRect().width);
        if (w > 0 && w !== lastExpandPanelW) {
          lastExpandPanelW = w;
          syncExpandButtons(panel);
        }
      });
      expandResizeObs.observe(panel);
    } catch {}
  }
  window.addEventListener(
    "resize",
    () => {
      if (!panel.hidden) syncExpandButtons(panel);
      if (!dotPopover.hidden) syncExpandButtons(dotPopover);
      if (!shotPop.hidden) syncExpandButtons(shotPop);
    },
    { passive: true }
  );
  if (document.fonts && document.fonts.ready && typeof document.fonts.ready.then === "function") {
    document.fonts.ready.then(() => {
      if (!panel.hidden) syncExpandButtons(panel);
      if (!dotPopover.hidden) syncExpandButtons(dotPopover);
      if (!shotPop.hidden) syncExpandButtons(shotPop);
    });
  }

  function positionPromptTooltip(anchor) {
    if (!anchor || promptTooltip.hidden) return;
    const rect = anchor.getBoundingClientRect();
    if (rect.width === 0 && rect.height === 0) {
      hidePromptTooltip(true);
      return;
    }
    const vw = window.innerWidth || document.documentElement.clientWidth || 360;
    const vh = window.innerHeight || document.documentElement.clientHeight || 600;
    const margin = 8;
    promptTooltip.style.left = margin + "px";
    promptTooltip.style.top = margin + "px";
    const tipW = promptTooltip.offsetWidth || 220;
    const tipH = promptTooltip.offsetHeight || 44;

    let left = Math.round(rect.left);
    if (left + tipW > vw - margin) {
      left = Math.max(margin, vw - tipW - margin);
    }
    if (left < margin) left = margin;

    const gap = 6;
    const belowTop = Math.round(rect.bottom + gap);
    const aboveTop = Math.round(rect.top - tipH - gap);
    let top = belowTop;
    if (belowTop + tipH > vh - margin && aboveTop >= margin) {
      top = aboveTop;
    } else if (belowTop + tipH > vh - margin && vh - rect.bottom < rect.top) {
      top = Math.max(margin, aboveTop);
    }
    if (top + tipH > vh - margin) {
      top = Math.max(margin, vh - tipH - margin);
    }
    promptTooltip.style.left = left + "px";
    promptTooltip.style.top = top + "px";
  }

  function restoreAnchorSavedTitle(anchor) {
    if (!anchor) return;
    const saved = anchor.getAttribute("data-saved-title");
    if (saved !== null) {
      if (!anchor.hasAttribute("title")) {
        anchor.setAttribute("title", saved);
      }
      anchor.removeAttribute("data-saved-title");
    }
  }

  function renderPromptTooltipContent(text, isCopyTip) {
    if (!isCopyTip) {
      promptTooltip.classList.remove("is-copy-tip");
      if (promptTooltip.textContent !== text || promptTooltip.childElementCount > 0) {
        promptTooltip.textContent = text;
      }
      return;
    }
    promptTooltip.classList.add("is-copy-tip");
    if (promptTooltip.getAttribute("data-rendered-copy-tip") === text) return;
    promptTooltip.setAttribute("data-rendered-copy-tip", text);
    while (promptTooltip.firstChild) promptTooltip.removeChild(promptTooltip.firstChild);
    const sepIdx = text.indexOf(" \u2014 ");
    if (sepIdx > 0) {
      const head = document.createElement("span");
      head.className = "agent-tip-head";
      head.textContent = text.slice(0, sepIdx);
      const cmd = document.createElement("code");
      cmd.className = "agent-tip-cmd";
      cmd.textContent = text.slice(sepIdx + 3);
      promptTooltip.appendChild(head);
      promptTooltip.appendChild(cmd);
    } else {
      promptTooltip.textContent = text;
    }
  }

  function showPromptTooltip(runID, slot, anchor) {
    if (!runID || runID === "__quota__" || !anchor) return;
    let text = "";
    if (slot === "copy-tip") {
      if (anchor.hidden) return;
      text = String(anchor.getAttribute("data-copy-tip") || "").trim();
    } else if (slot === "plugin-tip") {
      text = String(anchor.getAttribute("data-plugin-tip") || "").trim();
    } else if (slot === "action-tip") {
      text = String(anchor.getAttribute("data-action-tip") || "").trim();
    }
    if (!text) return;
    if (tipCloseTimer) {
      clearTimeout(tipCloseTimer);
      tipCloseTimer = null;
    }
    if (tipAnchorEl && tipAnchorEl !== anchor) {
      tipAnchorEl.removeAttribute("aria-describedby");
      restoreAnchorSavedTitle(tipAnchorEl);
    }
    if (anchor.hasAttribute("title")) {
      anchor.setAttribute("data-saved-title", anchor.getAttribute("title") || "");
      anchor.removeAttribute("title");
    }
    tipRunID = runID;
    tipSlot = slot;
    tipAnchorEl = anchor;
    anchor.setAttribute("aria-describedby", "agent-prompt-tooltip");
    if (slot !== "copy-tip") {
      promptTooltip.removeAttribute("data-rendered-copy-tip");
    }
    renderPromptTooltipContent(text, slot === "copy-tip");
    promptTooltip.hidden = false;
    positionPromptTooltip(anchor);
  }

  function hidePromptTooltip(immediate) {
    if (tipCloseTimer) {
      clearTimeout(tipCloseTimer);
      tipCloseTimer = null;
    }
    if (immediate) {
      if (tipAnchorEl) {
        tipAnchorEl.removeAttribute("aria-describedby");
        restoreAnchorSavedTitle(tipAnchorEl);
      }
      tipRunID = "";
      tipSlot = "";
      tipAnchorEl = null;
      promptTooltip.removeAttribute("data-rendered-copy-tip");
      promptTooltip.classList.remove("is-copy-tip");
      promptTooltip.hidden = true;
      return;
    }
    tipCloseTimer = setTimeout(() => {
      if (tipAnchorEl) {
        tipAnchorEl.removeAttribute("aria-describedby");
        restoreAnchorSavedTitle(tipAnchorEl);
      }
      tipRunID = "";
      tipSlot = "";
      tipAnchorEl = null;
      promptTooltip.removeAttribute("data-rendered-copy-tip");
      promptTooltip.classList.remove("is-copy-tip");
      promptTooltip.hidden = true;
    }, 120);
  }

  function syncOpenPromptTooltip() {
    if (promptTooltip.hidden || !tipRunID) return;
    let nextAnchor = null;
    let text = "";
    const activeSearchRoot =
      !dotPopover.hidden && panel.hidden
        ? dotPopover
        : !panel.hidden
          ? panel
          : !dotPopover.hidden
            ? dotPopover
            : null;
    if (tipSlot === "copy-tip") {
      if (tipRunID === "copy:shot-cli") {
        if (!shotPop.hidden && shotHarnessCliBtn && !shotHarnessCliBtn.hidden) nextAnchor = shotHarnessCliBtn;
      } else if (tipRunID === "copy:shot-btn") {
        if (!shotPop.hidden && shotHarnessBtn && !shotHarnessBtn.hidden) nextAnchor = shotHarnessBtn;
      } else if (tipAnchorEl && tipAnchorEl.isConnected && !tipAnchorEl.hidden) {
        nextAnchor = tipAnchorEl;
      } else {
        const safeC = String(tipRunID).replace(/"/g, "");
        const copyRoot = String(tipRunID).startsWith("copy:pop-")
          ? !dotPopover.hidden
            ? dotPopover
            : null
          : !panel.hidden
            ? panel
            : null;
        if (copyRoot) {
          const cand = copyRoot.querySelector(`[data-copy-tip-id="${safeC}"]`);
          if (cand && !cand.hidden) nextAnchor = cand;
        }
      }
      if (!nextAnchor) {
        hidePromptTooltip(true);
        return;
      }
      text = String(nextAnchor.getAttribute("data-copy-tip") || "").trim();
    } else if (tipSlot === "plugin-tip") {
      if (tipAnchorEl && tipAnchorEl.isConnected) {
        nextAnchor = tipAnchorEl;
      } else if (activeSearchRoot && tipRunID.startsWith("pill:")) {
        const safeP = tipRunID.slice(5).replace(/"/g, "");
        nextAnchor = activeSearchRoot.querySelector(`[data-dock-plugin="${safeP}"]`);
      } else if (activeSearchRoot && tipRunID.startsWith("row-title:")) {
        const safeR = tipRunID.slice(10).replace(/"/g, "");
        nextAnchor = activeSearchRoot.querySelector(`[data-plugin-row="${safeR}"] .agent-item-title`);
      } else if (!panel.hidden && tipRunID.startsWith("tab:")) {
        const safeT = tipRunID.slice(4).replace(/"/g, "");
        nextAnchor = dockTabs ? dockTabs.querySelector(`[data-dock-tab="${safeT}"]`) : null;
      }
      if (!nextAnchor) {
        hidePromptTooltip(true);
        return;
      }
      text = String(nextAnchor.getAttribute("data-plugin-tip") || "").trim();
    } else if (tipSlot === "action-tip") {
      if (tipAnchorEl && tipAnchorEl.isConnected && !tipAnchorEl.hidden) {
        nextAnchor = tipAnchorEl;
      } else if (tipRunID.startsWith("bg:")) {
        nextAnchor = findSessionBgBtnAnchor(tipRunID.slice(3));
      } else if (tipRunID.startsWith("wt:")) {
        nextAnchor = findWatchtowerActionBtnAnchor(tipRunID);
      }
      if (!nextAnchor) {
        hidePromptTooltip(true);
        return;
      }
      text = String(nextAnchor.getAttribute("data-action-tip") || "").trim();
    } else {
      hidePromptTooltip(true);
      return;
    }
    const scrollHost =
      dotPopover && dotPopover.contains(nextAnchor)
        ? popSessionList
        : panelBody && panelBody.contains(nextAnchor)
          ? panelBody
          : null;
    if (
      scrollHost &&
      (tipSlot === "action-tip" ||
        (tipSlot === "copy-tip" &&
          (String(tipRunID).startsWith("copy:session-") ||
            String(tipRunID).startsWith("copy:row-") ||
            String(tipRunID).startsWith("copy:pop-"))))
    ) {
      const shRect = scrollHost.getBoundingClientRect();
      const aRect = nextAnchor.getBoundingClientRect();
      if (shRect.height > 0 && (aRect.bottom <= shRect.top || aRect.top >= shRect.bottom)) {
        hidePromptTooltip(true);
        return;
      }
    }
    if (!text) {
      hidePromptTooltip(true);
      return;
    }
    if (tipAnchorEl && tipAnchorEl !== nextAnchor) {
      tipAnchorEl.removeAttribute("aria-describedby");
    }
    tipAnchorEl = nextAnchor;
    tipAnchorEl.setAttribute("aria-describedby", "agent-prompt-tooltip");
    renderPromptTooltipContent(text, tipSlot === "copy-tip");
    positionPromptTooltip(tipAnchorEl);
  }

  function bindPromptTooltipTarget(el, getRunID, slot) {
    if (!el) return;
    el.addEventListener("mouseenter", () => {
      const id = typeof getRunID === "function" ? getRunID() : getRunID;
      showPromptTooltip(id, slot, el);
    });
    el.addEventListener("mouseleave", () => hidePromptTooltip(false));
    el.addEventListener("focus", () => {
      const id = typeof getRunID === "function" ? getRunID() : getRunID;
      showPromptTooltip(id, slot, el);
    });
    el.addEventListener("blur", (ev) => {
      if (ev && ev.relatedTarget && promptTooltip.contains(ev.relatedTarget)) return;
      hidePromptTooltip(false);
    });
  }

  function bindPluginTipElement(el, tipID, tipText) {
    if (!el || !tipText) return;
    el.title = tipText;
    el.setAttribute("data-plugin-tip", tipText);
    bindPromptTooltipTarget(el, tipID, "plugin-tip");
  }

  const CLOUD_PLUGINS_TAB_TIP =
    (tabPluginsBtn && tabPluginsBtn.getAttribute("data-plugin-tip")) ||
    "Plugins — View live and completed Session Marketplace plugin runs";
  const LOCAL_PLUGINS_TAB_TIP =
    "Plugins — Connect 23step Cloud or Self-Host to run automated AI review plugins and PR badges";

  function syncPluginsTabTooltip() {
    if (!tabPluginsBtn) return;
    const tip = isLocalServerMode() ? LOCAL_PLUGINS_TAB_TIP : CLOUD_PLUGINS_TAB_TIP;
    if (tabPluginsBtn.getAttribute("data-plugin-tip") !== tip) {
      tabPluginsBtn.setAttribute("data-plugin-tip", tip);
      tabPluginsBtn.title = tip;
    }
  }

  if (tabPluginsBtn) {
    bindPromptTooltipTarget(tabPluginsBtn, "tab:plugins", "plugin-tip");
    syncPluginsTabTooltip();
  }

  promptTooltip.addEventListener("mouseenter", () => {
    if (tipCloseTimer) {
      clearTimeout(tipCloseTimer);
      tipCloseTimer = null;
    }
    if (isTooltipInPopover() && hoverCloseTimer) {
      clearTimeout(hoverCloseTimer);
      hoverCloseTimer = null;
    }
    if (
      (tipSlot === "copy-tip" && String(tipRunID).startsWith("copy:shot-")) ||
      (tipSlot === "action-tip" && String(tipRunID).startsWith("wt:shot-pop:"))
    ) {
      flashHovered = true;
      if (flashHideTimer) {
        clearTimeout(flashHideTimer);
        flashHideTimer = null;
      }
    }
  });
  promptTooltip.addEventListener("mouseleave", () => {
    const prevSlot = tipSlot;
    const prevRunID = tipRunID;
    const wasInPopover = isTooltipInPopover();
    hidePromptTooltip(false);
    if (wasInPopover) {
      hideDotPopover(false);
    } else if (
      (prevSlot === "copy-tip" && String(prevRunID).startsWith("copy:shot-")) ||
      (prevSlot === "action-tip" && String(prevRunID).startsWith("wt:shot-pop:"))
    ) {
      flashHovered = false;
      if (!shotPop.hidden) scheduleShotPopHide();
    }
  });

  // Fallback dismissal when a live DOM re-render replaces tipAnchorEl underneath a stationary cursor.
  document.addEventListener(
    "mousemove",
    (e) => {
      if (promptTooltip.hidden || !tipAnchorEl || tipCloseTimer) return;
      const target = e && e.target;
      if (!target || !target.nodeType) return;
      if (tipAnchorEl.contains(target) || promptTooltip.contains(target)) return;
      hidePromptTooltip(false);
    },
    { passive: true }
  );

  bindPromptTooltipTarget(shotHarnessCliBtn, "copy:shot-cli", "copy-tip");
  bindPromptTooltipTarget(shotHarnessBtn, "copy:shot-btn", "copy-tip");

  function findSessionBgBtnAnchor(sessionKey) {
    if (!sessionKey) return null;
    const roots = [];
    if (panel && !panel.hidden) roots.push(panel);
    if (dotPopover && !dotPopover.hidden) roots.push(dotPopover);
    for (const root of roots) {
      const btns = root.querySelectorAll("[data-session-bg-btn]");
      for (const btn of btns) {
        if (btn.getAttribute("data-session-bg-btn") === sessionKey && !btn.hidden) {
          return btn;
        }
      }
    }
    return null;
  }

  function attachPointerHoldGuard(container) {
    if (!container) return;
    container.addEventListener(
      "pointerdown",
      (ev) => {
        if (ev.button !== 0) return;
        if (panelPointerFlushTimer) {
          clearTimeout(panelPointerFlushTimer);
          panelPointerFlushTimer = null;
        }
        panelPointerDown = true;
        if (panelPointerHoldTimer) clearTimeout(panelPointerHoldTimer);
        panelPointerHoldTimer = setTimeout(() => {
          panelPointerHoldTimer = null;
          panelPointerDown = false;
          if (deferredRenderPending) {
            deferredRenderPending = false;
            renderAll(true);
          }
        }, 1200);
      },
      true
    );
  }

  if (panelBody || dotPopover) {
    attachPointerHoldGuard(panelBody);
    attachPointerHoldGuard(dotPopover);
    window.addEventListener("pointerup", schedulePanelPointerRelease, true);
    window.addEventListener("pointercancel", schedulePanelPointerRelease, true);
    window.addEventListener("blur", schedulePanelPointerRelease);
    const onScrollSyncTip = () => {
      if (
        !promptTooltip.hidden &&
        (tipSlot === "action-tip" || tipSlot === "copy-tip" || tipSlot === "plugin-tip")
      ) {
        syncOpenPromptTooltip();
      }
    };
    if (panelBody) panelBody.addEventListener("scroll", onScrollSyncTip, { passive: true });
    if (popSessionList) popSessionList.addEventListener("scroll", onScrollSyncTip, { passive: true });
  }

  function addOrUpdateDone(agent, appendToEnd) {
    if (!agent || !agent.run_id || clearedDoneIDs[agent.run_id]) return;
    const existed = !!doneByID[agent.run_id];
    doneByID[agent.run_id] = agent;
    if (!existed) {
      if (appendToEnd) doneOrder.push(agent.run_id);
      else doneOrder.unshift(agent.run_id);
      if (doneOrder.length > 48) {
        const tab = agentTabFor(agent);
        let evictIdx = -1;
        let sameTabCount = 0;
        for (let i = 0; i < doneOrder.length; i++) {
          const cand = doneByID[doneOrder[i]];
          if (cand && agentTabFor(cand) === tab) {
            sameTabCount++;
            evictIdx = i;
          }
        }
        if (sameTabCount > 32 && evictIdx >= 0) {
          const removed = doneOrder.splice(evictIdx, 1)[0];
          delete doneByID[removed];
        } else if (doneOrder.length > 64) {
          const dropped = doneOrder.pop();
          delete doneByID[dropped];
        }
      }
    }
  }

  function applyPayload(payload) {
    if (!payload || !Array.isArray(payload.agents)) return;
    hasReceivedPayload = true;
    serverMode =
      typeof payload.mode === "string"
        ? payload.mode.trim().toLowerCase()
        : "";
    if (serverMode === "local") {
      currentQuota = null;
      pluginsRunningByID = {};
      pluginsRunningOrder = [];
      pluginsDoneByID = {};
      pluginsDoneOrder = [];
    }
    if (typeof payload.notify_squads === "boolean") {
      serverNotifySquads = payload.notify_squads;
    }
    if (typeof payload.notify_teams === "boolean") {
      serverNotifyTeams = payload.notify_teams;
    }
    if (typeof payload.show_progress_bar === "boolean") {
      const prevServerProg = serverShowProgressBar;
      serverShowProgressBar = payload.show_progress_bar;
      if (
        payload.reason === "settings_changed" ||
        (prevServerProg !== null && serverShowProgressBar !== prevServerProg)
      ) {
        prefs.showProgressBar = serverShowProgressBar;
      }
    }
    if (typeof payload.ask_in_23step === "boolean") {
      const prevServerAsk = serverAskIn23step;
      serverAskIn23step = payload.ask_in_23step;
      if (
        !hasLocalAskIn23step ||
        payload.reason === "settings_changed" ||
        (prevServerAsk !== null && serverAskIn23step !== prevServerAsk)
      ) {
        prefs.askIn23step = serverAskIn23step;
      }
    }
    if (typeof payload.commit_ready === "boolean") {
      prefs.commitReady = payload.commit_ready;
    }
    if (typeof payload.auto_launch_commit_actions === "boolean") {
      prefs.autoLaunchCommitActions = payload.auto_launch_commit_actions;
      syncDesktopCommitAutoLaunchCheckboxes();
    }
    if (payload.quota && typeof payload.quota === "object") {
      currentQuota = payload.quota;
    }
    const incoming = payload.agents;
    const reason = payload.reason || "";
    const targetRunID = payload.run_id || "";
    const now = Date.now();
    if (
      typeof payload.server_time_ms === "number" &&
      Number.isFinite(payload.server_time_ms) &&
      payload.server_time_ms > 0
    ) {
      serverClockOffsetMs = payload.server_time_ms - now;
    }
    const wasInitialized = initialized;
    ingestWatchtowerAlerts(payload.watchtower_alerts, now);
    ingestUserQuestions(payload.user_questions, now);
    const yMs = flashYellowMs();
    if (reason === "quota_exceeded" && currentQuota) {
      quotaPulseUntil = now + Math.max(1200, yMs);
      showQuotaFlashPop(currentQuota);
    } else if (
      currentQuota &&
      !currentQuota.limit_reached &&
      flashRunID === "__quota__"
    ) {
      hideShotPop();
    }
    const bMs = flashBlueMs();
    const sMs = shotBlinkMs();

    const prevAgents = agentsByID;
    const nextByID = {};
    const nextRunning = [];

    for (let i = 0; i < incoming.length; i++) {
      const a = incoming[i];
      if (!a || !a.run_id) continue;
      const bgOv = manualBgOverrides[a.run_id];
      if (bgOv) {
        if (bgOv.until <= now || !!a.is_background === bgOv.bg) {
          delete manualBgOverrides[a.run_id];
        } else {
          a.is_background = bgOv.bg;
          if (bgOv.bg) {
            if (!a.background_kind) a.background_kind = "background";
          } else {
            const ovKind = String(a.background_kind || "").toLowerCase();
            if (!ovKind || ovKind === "background") a.background_kind = "";
          }
        }
      }
      const prev = prevAgents[a.run_id];
      const anim = ensureAnim(a.run_id);
      const quiet = isAgentQuiet(a);

      if (a.running && !a.finalized) {
        const reopened =
          !!(prev && (!prev.running || prev.finalized)) ||
          !!doneByID[a.run_id] ||
          anim.maxProgress >= 100 ||
          anim.railDoneUntil > 0 ||
          anim.flashBlueUntil > 0;
        let prog = Math.min(96, Math.max(0, Number(a.progress) || 8));
        const ceil = Math.max(
          prog,
          Math.min(96, Number(a.progress_ceiling) || prog + 6)
        );
        const curAccurateMode = isAccurateProgressEnabled();
        const modeChanged =
          typeof anim.accurateMode === "boolean" &&
          anim.accurateMode !== curAccurateMode;
        anim.accurateMode = curAccurateMode;
        const curSrc = a.progress_source || "telemetry";
        const prevSrc = anim.lastProgressSource || "";
        const wasAgentSrc = prevSrc === "ai_plan" || prevSrc === "ai_estimate";
        const isAgentSrc = curSrc === "ai_plan" || curSrc === "ai_estimate";
        const reanchor =
          modeChanged ||
          (wasAgentSrc && !isAgentSrc) ||
          (reason === "settings_changed" &&
            prevSrc !== "" &&
            wasAgentSrc !== isAgentSrc);
        anim.lastProgressSource = curSrc;
        const prevSnapshotProg = anim.anchorProgress || 0;
        anim.anchorProgress = prog;
        anim.anchorCeiling = ceil;
        if (reopened || reanchor || !anim.anchorAtMs || prog !== prevSnapshotProg) {
          anim.anchorAtMs = now;
        }
        if (reopened) {
          anim.maxProgress = prog;
          anim.flashBlueUntil = 0;
          if (
            !shotPop.hidden &&
            flashRunID === a.run_id &&
            shotPop.getAttribute("data-flash-kind") === "done"
          ) {
            hideShotPop();
          }
        } else if (reanchor) {
          anim.maxProgress = prog;
        } else if (prog < anim.maxProgress) {
          prog = Math.min(96, Math.round(anim.maxProgress));
        } else {
          anim.maxProgress = prog;
        }
        a.progress = prog;
        delete clearedDoneIDs[a.run_id];
        anim.flashBlueUntil = 0;
        anim.doneFlashAcked = false;
        anim.railDoneUntil = 0;
        if (doneByID[a.run_id]) {
          delete doneByID[a.run_id];
          const dIdx = doneOrder.indexOf(a.run_id);
          if (dIdx >= 0) doneOrder.splice(dIdx, 1);
        }
        nextRunning.push(a.run_id);
      } else {
        a.progress = 100;
        anim.maxProgress = 100;
        anim.anchorProgress = 100;
        anim.anchorCeiling = 100;
      }

      const shotSeqVal =
        a.latest_shot && a.latest_shot.seq ? Number(a.latest_shot.seq) : 0;
      const bgShotAllowed = !!(
        a.is_background &&
        !isScopeMuted(a) &&
        canShowShotPopupForAgent(a)
      );

      if (quiet) {
        anim.flashYellowUntil = 0;
        anim.flashBlueUntil = 0;
        anim.doneFlashAcked = false;
        anim.railDoneUntil = 0;
        anim.pendingStartPopUntil = 0;
        if (!a.running || a.finalized || !isAgentWaitingForUser(a)) {
          clearWaitingAck(a.run_id);
        }
        if (!a.running || a.finalized) {
          anim.lastPoppedWaitingEventID = "";
          clearQuestionRunHandedOff(a);
        }
        if (!initialized) {
          anim.shotBlinkUntil = 0;
          anim.lastShotSeq = shotSeqVal;
          if (a.finalized) addOrUpdateDone(a, true);
        } else if (bgShotAllowed) {
          const stalePreBoot =
            !prev &&
            !a.running &&
            a.finalized &&
            a.created_unix_ms > 0 &&
            a.created_unix_ms < bootTimeMs - 1000;
          const newBgShot =
            !stalePreBoot &&
            shotSeqVal > 0 &&
            (shotSeqVal > anim.lastShotSeq ||
              (reason === "screenshot" &&
                targetRunID === a.run_id &&
                shotSeqVal >= anim.lastShotSeq &&
                anim.shotBlinkUntil < now));
          if (newBgShot) {
            anim.lastShotSeq = shotSeqVal;
            if (sMs > 0) anim.shotBlinkUntil = now + sMs;
            showFlashPop(a, "shot", a.latest_shot);
          } else {
            if (shotSeqVal > anim.lastShotSeq) anim.lastShotSeq = shotSeqVal;
            if (flashRunID === a.run_id) {
              const fk = shotPop.getAttribute("data-flash-kind");
              if (fk === "shot") {
                syncOpenFlashPop(a);
              } else if (fk !== "security" && fk !== "user_question") {
                hideShotPop();
              }
            }
          }
          if (a.finalized) addOrUpdateDone(a, !(prev && prev.running));
        } else {
          anim.shotBlinkUntil = 0;
          if (shotSeqVal > anim.lastShotSeq) anim.lastShotSeq = shotSeqVal;
          if (a.finalized) addOrUpdateDone(a, !(prev && prev.running));
          if (flashRunID === a.run_id) {
            const fk = shotPop.getAttribute("data-flash-kind");
            if (fk !== "security" && fk !== "user_question") hideShotPop();
          }
        }
      } else if (!initialized) {
        anim.lastShotSeq = shotSeqVal;
        if (!a.running || a.finalized || !isAgentWaitingForUser(a)) {
          clearWaitingAck(a.run_id);
        }
        if (a.running && isAgentWaitingForUser(a) && a.waiting_event_id) {
          anim.lastPoppedWaitingEventID = String(a.waiting_event_id);
        }
        if (
          a.running &&
          !isAgentWaitingForUser(a) &&
          a.created_unix_ms > 0 &&
          now - a.created_unix_ms < 7000
        ) {
          if (yMs > 0) anim.flashYellowUntil = now + yMs;
        }
        if (a.finalized) {
          addOrUpdateDone(a, true);
        }
      } else {
        const wasQuiet = prev ? isAgentQuiet(prev) : false;
        const fastCompleted =
          !prev &&
          !doneByID[a.run_id] &&
          !clearedDoneIDs[a.run_id] &&
          a.finalized &&
          a.created_unix_ms > 0 &&
          a.created_unix_ms >= bootTimeMs - 1000;
        const justStarted =
          ((!prev || wasQuiet) && a.running) ||
          (reason === "run_started" && targetRunID === a.run_id && a.running);
        const waitingEvID = a.waiting_event_id ? String(a.waiting_event_id) : "";
        const sameWaitingEvent = !!(
          waitingEvID && anim.lastPoppedWaitingEventID === waitingEvID
        );
        const hasActiveUQ = hasActiveUserQuestionForAgent(a, now);
        const handedOffToHarness = isQuestionRunHandedOff(a, now);
        const justAskedQuestion =
          a.running &&
          isAgentWaitingForUser(a) &&
          (!prev || wasQuiet || !isAgentWaitingForUser(prev));
        const justFinished =
          (prev && prev.running && a.finalized) ||
          fastCompleted ||
          (reason === "run_completed" &&
            targetRunID === a.run_id &&
            a.finalized &&
            !doneByID[a.run_id] &&
            !clearedDoneIDs[a.run_id]);
        const newShot =
          shotSeqVal > 0 &&
          (shotSeqVal > anim.lastShotSeq ||
            (reason === "screenshot" &&
              targetRunID === a.run_id &&
              shotSeqVal >= anim.lastShotSeq &&
              anim.shotBlinkUntil < now));
        const willPopShot = newShot && canShowShotPopupForAgent(a);
        const willPopQuestion =
          justAskedQuestion &&
          !hasActiveUQ &&
          !handedOffToHarness &&
          !sameWaitingEvent &&
          canShowQuestionPopupForAgent(a);

        const manualMoved = !!(manualMovedIDs[a.run_id] && manualMovedIDs[a.run_id] > now);
        const manualDone =
          String(a.status_detail || "").trim().toLowerCase() === "completed manually";

        if (justAskedQuestion) {
          anim.pendingStartPopUntil = 0;
          anim.flashYellowUntil = 0;
          if (waitingEvID) anim.lastPoppedWaitingEventID = waitingEvID;
          if (!handedOffToHarness && !sameWaitingEvent) {
            clearWaitingAck(a.run_id);
          }
          if (willPopQuestion && !manualMoved) {
            showFlashPop(a, "question", a.latest_shot || null);
          }
        } else if (justStarted) {
          anim.startUpgraded = false;
          if (!manualMoved) {
            if (yMs > 0) anim.flashYellowUntil = now + yMs;
            if (!willPopShot && canShowStartPopupForAgent(a)) {
              if (hasStartContext(a)) {
                anim.pendingStartPopUntil = 0;
                showFlashPop(a, "start", a.latest_shot || null);
              } else {
                anim.pendingStartPopUntil = now + START_POP_WAIT_MS;
              }
            }
          }
        } else if (anim.pendingStartPopUntil > 0) {
          if (!a.running || justFinished || willPopShot || !canShowStartPopupForAgent(a)) {
            anim.pendingStartPopUntil = 0;
          } else if (hasStartContext(a) || now >= anim.pendingStartPopUntil) {
            anim.pendingStartPopUntil = 0;
            showFlashPop(a, "start", a.latest_shot || null);
          }
        }

        if (newShot) {
          if (willPopShot) anim.pendingStartPopUntil = 0;
          anim.lastShotSeq = shotSeqVal;
          if (sMs > 0) anim.shotBlinkUntil = now + sMs;
          if (willPopShot && !willPopQuestion) {
            showFlashPop(a, "shot", a.latest_shot);
          }
        } else if (shotSeqVal > anim.lastShotSeq) {
          anim.lastShotSeq = shotSeqVal;
        }

        if (!isAgentWaitingForUser(a) || !a.running || a.finalized) {
          clearWaitingAck(a.run_id);
        }
        if (justFinished) {
          anim.pendingStartPopUntil = 0;
          anim.flashYellowUntil = 0;
          anim.lastPoppedWaitingEventID = "";
          clearQuestionRunHandedOff(a);
          clearWaitingAck(a.run_id);
          anim.doneFlashAcked = false;
          if (!manualDone && !isAgentError(a) && bMs > 0) anim.flashBlueUntil = now + bMs;
          anim.railDoneUntil = manualDone ? 0 : now + DONE_RAIL_LINGER_MS;
          addOrUpdateDone(a, false);
          if (manualDone) {
            if (flashRunID === a.run_id) hideShotPop();
          } else if (!willPopShot && canShowDonePopupForAgent(a)) {
            showFlashPop(a, "done", a.latest_shot || null);
          }
        } else if (a.finalized) {
          anim.pendingStartPopUntil = 0;
          anim.flashYellowUntil = 0;
          anim.lastPoppedWaitingEventID = "";
          clearQuestionRunHandedOff(a);
          clearWaitingAck(a.run_id);
          addOrUpdateDone(a, true);
        }

        syncOpenFlashPop(a);
      }

      nextByID[a.run_id] = a;
    }

    if (initialized && reason !== "visibility_changed") {
      for (const oldID of Object.keys(prevAgents)) {
        const oldAgent = prevAgents[oldID];
        if (oldAgent && oldAgent.running && !nextByID[oldID] && !doneByID[oldID]) {
          oldAgent.running = false;
          oldAgent.finalized = true;
          oldAgent.progress = 100;
          oldAgent.status = "completed";
          oldAgent.status_label = "Completed";
          oldAgent.stage = "completed";
          oldAgent.stage_label = "Completed";
          oldAgent.stage_color = "#38bdf8";
          const oldAnim = ensureAnim(oldID);
          clearWaitingAck(oldID);
          oldAnim.lastPoppedWaitingEventID = "";
          clearQuestionRunHandedOff(oldAgent);
          oldAnim.flashYellowUntil = 0;
          oldAnim.doneFlashAcked = false;
          if (!isAgentQuiet(oldAgent)) {
            if (bMs > 0) oldAnim.flashBlueUntil = now + bMs;
            oldAnim.railDoneUntil = now + DONE_RAIL_LINGER_MS;
          }
          addOrUpdateDone(oldAgent);
          if (!shotPop.hidden && flashRunID === oldID) {
            syncOpenFlashPop(oldAgent);
          }
        }
      }
    }

    const incomingLastLooks = Array.isArray(payload.lastlooks) ? payload.lastlooks : [];
    const nextLastLooksBySess = {};
    const nextLastLooksOrd = [];
    for (const cObj of incomingLastLooks) {
      if (!cObj || !cObj.session_id) continue;
      nextLastLooksBySess[cObj.session_id] = cObj;
      nextLastLooksOrd.push(cObj.session_id);
    }
    lastlooksBySession = nextLastLooksBySess;
    lastlooksOrder = nextLastLooksOrd;

    const incomingPlugins = normalizeIncomingPlugins(payload);
    const nextPlugRunByID = {};
    const nextPlugRunOrd = [];
    for (const pObj of incomingPlugins) {
      const pKey = pluginItemKey(pObj);
      if (!pKey) continue;
      const railID = "plugin:" + pKey;
      const pAnim = ensureAnim(railID);
      const prevSt = seenPluginStatus[pKey] || "";
      const pQuiet = isPluginQuiet(pObj);

      if (isPluginRunning(pObj)) {
        delete clearedDonePluginIDs[pKey];
        pAnim.flashBlueUntil = 0;
        pAnim.doneFlashAcked = false;
        pAnim.railDoneUntil = 0;
        if (
          !shotPop.hidden &&
          flashRunID === railID &&
          shotPop.getAttribute("data-flash-kind") === "done"
        ) {
          hideShotPop();
        }
        if (pluginsDoneByID[pKey]) {
          delete pluginsDoneByID[pKey];
          const pdIdx = pluginsDoneOrder.indexOf(pKey);
          if (pdIdx >= 0) pluginsDoneOrder.splice(pdIdx, 1);
        }
        nextPlugRunByID[pKey] = pObj;
        nextPlugRunOrd.push(pKey);
      } else {
        const clearedTs = clearedDonePluginIDs[pKey] || 0;
        if (!clearedTs || (pObj.updated_unix_ms > 0 && pObj.updated_unix_ms > clearedTs)) {
          delete clearedDonePluginIDs[pKey];
          const existedDone = !!pluginsDoneByID[pKey];
          pluginsDoneByID[pKey] = pObj;
          if (!existedDone) {
            if (!initialized || prevSt === "") pluginsDoneOrder.push(pKey);
            else pluginsDoneOrder.unshift(pKey);
          }
        }
      }

      if (!initialized) {
        seenPluginStatus[pKey] = pObj.status;
      } else if (pObj.status !== prevSt) {
        seenPluginStatus[pKey] = pObj.status;
        if (pQuiet) {
          pAnim.flashYellowUntil = 0;
          pAnim.flashBlueUntil = 0;
          pAnim.doneFlashAcked = false;
          pAnim.railDoneUntil = 0;
          if (flashRunID === railID) hideShotPop();
        } else if (isPluginRunning(pObj) && prevSt !== "queued" && prevSt !== "processing") {
          if (yMs > 0) pAnim.flashYellowUntil = now + yMs;
          if (canShowStartPopup()) showPluginFlashPop(pObj);
        } else if (pObj.status === "ready" || pObj.status === "failed") {
          pAnim.flashYellowUntil = 0;
          pAnim.doneFlashAcked = false;
          if (pObj.status === "ready" && bMs > 0) pAnim.flashBlueUntil = now + bMs;
          pAnim.railDoneUntil = now + DONE_RAIL_LINGER_MS;
          if (canShowDonePopup()) showPluginFlashPop(pObj);
        }
        syncOpenPluginFlashPop(pObj, now);
      } else if (pQuiet && flashRunID === railID) {
        hideShotPop();
      } else if (!pQuiet && flashRunID === railID) {
        syncOpenPluginFlashPop(pObj, now);
      }
    }
    pluginsRunningByID = nextPlugRunByID;
    pluginsRunningOrder = nextPlugRunOrd;

    agentsByID = nextByID;
    runningOrder = nextRunning;
    clearLingeringDoneForActiveSessions();
    initialized = true;
    notifyNewWatchtowerAlerts(wasInitialized, now);
    notifyNewUserQuestions(wasInitialized, now);
    renderAll();
  }

  function triggerPreviewEffect(kind) {
    const now = Date.now();
    const id = "__preview__";
    if (previewExpireTimer) clearTimeout(previewExpireTimer);
    if (previewStageTimer) {
      clearTimeout(previewStageTimer);
      previewStageTimer = null;
    }

    const anim = ensureAnim(id);
    anim.flashYellowUntil = 0;
    anim.waitingFlashAcked = false;
    anim.doneFlashAcked = false;
    anim.flashBlueUntil = 0;
    anim.railDoneUntil = 0;
    anim.shotBlinkUntil = 0;

    previewAgent = {
      run_id: id,
      is_preview: true,
      session_id: "__preview_session__",
      session_title: "Preview Session",
      label: "Preview Agent",
      prompt: "Previewing live widget blink settings and full prompt tooltip on hover",
      running: kind !== "done",
      finalized: kind === "done",
      status: kind === "question" ? "waiting_for_user" : kind === "done" ? "completed" : "running",
      status_label: kind === "question" ? "Waiting for user" : kind === "done" ? "Completed" : "Running",
      duration_label: "4s",
      live_start_ms: now - 4000,
      duration_ms: 4000,
      stage:
        kind === "question"
          ? "waiting_for_user"
          : kind === "done"
            ? "completed"
            : kind === "start"
              ? "starting"
              : "thinking",
      stage_label:
        kind === "start"
          ? "Starting"
          : kind === "question"
            ? "Waiting for user"
            : kind === "shot"
              ? "Capturing screen"
              : kind === "done"
                ? "Completed"
                : "Thinking",
      stage_color:
        kind === "question"
          ? "#ef4444"
          : kind === "start"
            ? "#facc15"
            : progressDotColor(
                kind === "done"
                  ? 100
                  : kind === "shot"
                    ? 58
                    : 42
              ),
      thinking_level: "high",
      thinking_label: "High",
      progress:
        kind === "done"
          ? 100
          : kind === "start"
            ? 10
            : kind === "shot"
              ? 58
              : 42,
      progress_ceiling:
        kind === "done"
          ? 100
          : kind === "start"
            ? 20
            : kind === "shot"
              ? 68
              : 54,
      progress_source: isAccurateProgressEnabled() ? "ai_plan" : "telemetry",
      progress_label:
        kind === "question"
          ? "Waiting for your answer"
          : kind === "done"
            ? "Completed"
            : isAccurateProgressEnabled()
              ? "Step 3/5 · ~20s left"
              : "4 / ~10 steps · ~20s left",
      progress_detail: isAccurateProgressEnabled()
        ? "AI checklist: 2 of 5 steps completed (preview)"
        : "Rough estimate from high thinking profile (preview)",
      plan_done: isAccurateProgressEnabled() ? (kind === "done" ? 5 : 2) : 0,
      plan_total: isAccurateProgressEnabled() ? 5 : 0,
      expected_ms: 24000,
      activity:
        kind === "question"
          ? "Which deployment environment should we target?"
          : "Previewing blink settings live",
      token_summary: "12.4k tokens",
      token_detail: "12,400 tokens (preview)",
    };

    let holdMs = 3200;
    if (kind === "start") {
      const dur = Math.max(1200, flashYellowMs());
      if (prefs.startFlashEnabled) anim.flashYellowUntil = now + dur;
      holdMs = dur + 1600;
      showFlashPop(previewAgent, "start", null);
      previewStageTimer = setTimeout(() => {
        previewStageTimer = null;
        if (!previewAgent || previewAgent.run_id !== id) return;
        anim.flashYellowUntil = 0;
        previewAgent.stage = "thinking";
        previewAgent.stage_label = "Thinking";
        previewAgent.stage_color = "#34d399";
        previewAgent.progress = 34;
        previewAgent.progress_ceiling = 48;
        syncOpenFlashPop(previewAgent);
        renderAll();
      }, dur);
    } else if (kind === "question") {
      const dur = Math.max(2400, (prefs.flashCount || 3) * (prefs.flashSpeedMs || 560) + 400);
      anim.waitingFlashAcked = false;
      holdMs = dur + 600;
      showFlashPop(previewAgent, "question", null);
    } else if (kind === "done") {
      const dur = Math.max(2400, (prefs.flashCount || 3) * (prefs.flashSpeedMs || 560) + 400);
      anim.doneFlashAcked = false;
      if (prefs.doneFlashEnabled) anim.flashBlueUntil = now + dur;
      holdMs = dur + 600;
      showFlashPop(previewAgent, "done", null);
    } else if (kind === "shot") {
      if (prefs.shotBlinkEnabled) anim.shotBlinkUntil = now + 980;
      holdMs = Math.max(2500, shotPopMs());
      const svgShot =
        "data:image/svg+xml;utf8," +
        encodeURIComponent(
          '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 320 200"><defs><linearGradient id="g" x1="0" y1="0" x2="1" y2="1"><stop offset="0%" stop-color="#1d2468"/><stop offset="100%" stop-color="#0d6878"/></linearGradient></defs><rect width="320" height="200" fill="url(#g)"/><polyline points="92,138 128,138 128,112 164,112 164,86 200,86 200,60 236,60" fill="none" stroke="#fff" stroke-width="11" stroke-linecap="round" stroke-linejoin="round"/></svg>'
        );
      showFlashPop(previewAgent, "shot", {
        seq: 1,
        image_url: svgShot,
        caption: "Preview · Captured screenshot",
      });
    } else {
      holdMs = Math.max(3000, Math.round((prefs.stagePulseDurationSec || 2.3) * 2000));
    }

    // Remove existing button so CSS keyframe restarts cleanly on repeated clicks.
    const oldBtn = railDots.querySelector('[data-run-id="__preview__"]');
    if (oldBtn && oldBtn.parentNode) oldBtn.parentNode.removeChild(oldBtn);

    renderAll();
    previewExpireTimer = setTimeout(() => {
      previewAgent = null;
      renderAll();
    }, holdMs);
  }

  const RAIL_SECTIONS = [
    { key: "private", shortLabel: "", label: "Private runs" },
    { key: "team", shortLabel: "Team", label: "Team runs" },
    { key: "org", shortLabel: "Org", label: "Org runs" },
  ];

  function railSectionForAgent(agent) {
    if (!agent) return "private";
    const vis = String(agent.visibility || "private").trim().toLowerCase();
    if (vis === "org" || vis === "public") return "org";
    if (vis === "team" || vis === "squad") return "team";
    return "private";
  }

  function buildRailItemIDs(now) {
    const out = [];
    const seen = {};
    const allByID =
      typeof buildAllKnownAgentsMap === "function"
        ? buildAllKnownAgentsMap()
        : null;
    const resolveRailSessionKey = (ag) => {
      if (!ag) return "";
      if (typeof effectiveSessionKey === "function") {
        return effectiveSessionKey(ag, allByID);
      }
      const sid = String(ag.session_id || "").trim();
      return sid || (ag.run_id ? "run:" + ag.run_id : "");
    };
    const activeSessionKeys = {};
    if (previewAgent) {
      seen[previewAgent.run_id] = true;
      out.push(previewAgent.run_id);
      if (previewAgent.running) {
        const pk = resolveRailSessionKey(previewAgent);
        if (pk) activeSessionKeys[pk] = true;
      }
    }
    for (let i = 0; i < runningOrder.length; i++) {
      const id = runningOrder[i];
      const rAgent = agentsByID[id];
      const rSessKey = resolveRailSessionKey(rAgent);
      if (rSessKey) activeSessionKeys[rSessKey] = true;
      if (isAgentQuiet(rAgent)) continue;
      if (!seen[id]) {
        seen[id] = true;
        out.push(id);
      }
    }
    const seenDoneSessionKeys = {};
    for (let j = 0; j < doneOrder.length; j++) {
      const dID = doneOrder[j];
      const dAgent = doneByID[dID];
      if (isAgentQuiet(dAgent)) continue;
      const dSessKey = resolveRailSessionKey(dAgent);
      if (dSessKey && (activeSessionKeys[dSessKey] || seenDoneSessionKeys[dSessKey])) {
        continue;
      }
      const anim = animByID[dID];
      if (!seen[dID] && anim && (anim.flashBlueUntil > now || anim.railDoneUntil > now)) {
        seen[dID] = true;
        if (dSessKey) seenDoneSessionKeys[dSessKey] = true;
        out.push(dID);
      }
    }
    for (const pKey of pluginsRunningOrder) {
      const rp = pluginsRunningByID[pKey];
      if (!rp || isPluginQuiet(rp)) continue;
      const rKey = "plugin:" + pKey;
      if (!seen[rKey]) {
        seen[rKey] = true;
        out.push(rKey);
      }
    }
    for (const dpKey of pluginsDoneOrder) {
      const dp = pluginsDoneByID[dpKey];
      if (!dp || isPluginQuiet(dp)) continue;
      const rKey = "plugin:" + dpKey;
      const pAnim = animByID[rKey];
      if (!seen[rKey] && pAnim && (pAnim.flashBlueUntil > now || pAnim.railDoneUntil > now)) {
        seen[rKey] = true;
        out.push(rKey);
      }
    }
    const activeAlerts = getActiveWatchtowerAlerts();
    if (activeAlerts.length > 0) {
      const syntheticIDs = [];
      for (let ai = 0; ai < activeAlerts.length; ai++) {
        const al = activeAlerts[ai];
        let matchedVisible = false;
        for (let oi = 0; oi < out.length; oi++) {
          const visAg = lookupAgent(out[oi]);
          if (visAg && watchtowerAlertMatchesAgent(al, visAg)) {
            matchedVisible = true;
            break;
          }
        }
        if (!matchedVisible) {
          const synID = "wt:" + al.id;
          if (!seen[synID]) {
            seen[synID] = true;
            syntheticIDs.push(synID);
          }
        }
      }
      if (syntheticIDs.length > 0) {
        const insertAt = previewAgent && out[0] === previewAgent.run_id ? 1 : 0;
        out.splice(insertAt, 0, ...syntheticIDs);
      }
    }
    const activeUQs =
      typeof getActiveUserQuestions === "function" ? getActiveUserQuestions() : [];
    if (activeUQs.length > 0) {
      const synUQIDs = [];
      for (let ui = 0; ui < activeUQs.length; ui++) {
        const q = activeUQs[ui];
        let matchedVisible = false;
        if (q.run_id && seen[q.run_id]) matchedVisible = true;
        if (!matchedVisible) {
          const synID = "uq:" + q.id;
          if (!seen[synID]) {
            seen[synID] = true;
            synUQIDs.push(synID);
          }
        }
      }
      if (synUQIDs.length > 0) {
        const insertAt = previewAgent && out[0] === previewAgent.run_id ? 1 : 0;
        out.splice(insertAt, 0, ...synUQIDs);
      }
    }
    return out;
  }

  function applyDotClasses(dotEl, agent, anim, now, opts) {
    let cls = "agent-dot";
    const securityAlert = hasActiveWatchtowerAlertForAgent(agent);
    const waitFlash = isWaitingFlashActive(agent, anim);
    if (securityAlert) {
      cls += " is-security-alert is-flash-red";
    } else if (waitFlash) {
      cls += " is-waiting is-flash-red";
    } else if (isAgentWaitingForUser(agent)) {
      cls += " is-waiting";
    } else if (isAgentError(agent)) {
      cls += " is-error";
    } else if (anim && anim.flashYellowUntil > now && prefs.startFlashEnabled) {
      cls += " is-flash-yellow";
    } else if (isDoneFlashActive(agent, anim, now)) {
      cls += " is-flash-blue";
    } else if (agent.finalized) {
      cls += " is-done";
    }
    if (!securityAlert && anim && anim.shotBlinkUntil > now && prefs.shotBlinkEnabled) {
      cls += " is-shot-blink";
    }
    if (dotEl.className !== cls) {
      dotEl.className = cls;
    }
    const dotPct = computeLiveProgressPct(agent, anim, now);
    setDotStyle(dotEl, resolveAgentDotColor(agent, anim, now, dotPct), dotPct);
    const resetTrans = !!(opts && opts.resetTransition);
    const prevTone = resetTrans ? "" : dotEl.getAttribute("data-dot-tone") || "";
    const nextTone = resolveDotTone(agent, anim, now);
    dotEl.setAttribute("data-dot-tone", nextTone);
    if (resetTrans) {
      clearDotToneTransition(dotEl);
    } else if (prevTone && prevTone !== nextTone) {
      triggerDotToneTransition(dotEl, prevTone, nextTone);
    }
  }

  function renderRail(now) {
    const ids = buildRailItemIDs(now);
    const buckets = { private: [], team: [], org: [] };
    const validIDSet = {};
    for (let i = 0; i < ids.length; i++) {
      const id = ids[i];
      const agent = lookupAgent(id);
      if (!agent) continue;
      validIDSet[id] = true;
      buckets[railSectionForAgent(agent)].push({ id, agent });
    }

    const existingBtns = {};
    const prevBtns = Array.from(railDots.querySelectorAll("[data-run-id]"));
    for (const ch of prevBtns) {
      const cid = ch.getAttribute("data-run-id");
      if (!cid || !validIDSet[cid]) {
        if (activeHoverRunID === cid) hideDotPopover(true);
        if (ch.parentNode) ch.parentNode.removeChild(ch);
      } else {
        existingBtns[cid] = ch;
      }
    }

    const existingSections = {};
    for (const ch of Array.from(railDots.children)) {
      const sk = ch.getAttribute("data-rail-section");
      if (sk) {
        existingSections[sk] = ch;
      } else {
        railDots.removeChild(ch);
      }
    }

    let secIdx = 0;
    for (let s = 0; s < RAIL_SECTIONS.length; s++) {
      const def = RAIL_SECTIONS[s];
      const items = buckets[def.key];
      let secEl = existingSections[def.key];
      if (!items || items.length === 0) {
        if (secEl && secEl.parentNode === railDots) {
          railDots.removeChild(secEl);
        }
        continue;
      }
      let dotsWrap;
      if (!secEl) {
        secEl = document.createElement("div");
        secEl.className = "agent-rail-section";
        secEl.setAttribute("data-rail-section", def.key);
        secEl.setAttribute("role", "group");
        secEl.setAttribute("aria-label", def.label);
        secEl.title = def.label;

        if (def.shortLabel) {
          const lblEl = document.createElement("span");
          lblEl.className = "agent-rail-section-label";
          lblEl.setAttribute("aria-hidden", "true");
          lblEl.textContent = def.shortLabel;
          secEl.appendChild(lblEl);
        }

        dotsWrap = document.createElement("div");
        dotsWrap.className = "agent-rail-section-dots";
        dotsWrap.setAttribute("data-rail-section-dots", def.key);
        dotsWrap.setAttribute("role", "list");
        dotsWrap.setAttribute("aria-label", def.label);
        secEl.appendChild(dotsWrap);
      } else {
        dotsWrap = secEl.querySelector("[data-rail-section-dots]");
      }

      for (let i = 0; i < items.length; i++) {
        const id = items[i].id;
        const agent = items[i].agent;
        const anim = ensureAnim(id);
        let btn = existingBtns[id];
        let dotSpan;
        if (!btn) {
          btn = document.createElement("button");
          btn.type = "button";
          btn.className = "agent-dot-btn";
          btn.setAttribute("role", "listitem");
          btn.setAttribute("data-run-id", id);
          dotSpan = document.createElement("span");
          dotSpan.className = "agent-dot";
          btn.appendChild(dotSpan);

          btn.addEventListener("mouseenter", () => {
            acknowledgeDotBlink(id);
            if (!expanded) showDotPopover(id, btn);
          });
          btn.addEventListener("mousemove", () => {
            acknowledgeDotBlink(id);
          });
          btn.addEventListener("mouseleave", () => hideDotPopover(false));
          btn.addEventListener("focus", () => {
            if (!expanded) showDotPopover(id, btn);
          });
          btn.addEventListener("click", () => {
            acknowledgeDotBlink(id);
            const cur = lookupAgent(id);
            const keepPopoverForSecurity = !!(
              cur &&
              (cur.is_watchtower_synthetic ||
                hasActiveWatchtowerAskForAgent(cur) ||
                hasActiveWatchtowerAlertForAgent(cur))
            );
            if (!dotPopover.hidden && activeHoverRunID === id && !keepPopoverForSecurity) {
              if (cur) openAgentStep(cur);
            } else {
              showDotPopover(id, btn);
            }
          });
        } else {
          dotSpan = btn.firstChild;
        }

        const hasSecDot = hasActiveWatchtowerAlertForAgent(agent);
        btn.setAttribute(
          "aria-label",
          hasSecDot
            ? `Security alert: ${agent.label || "Agent"} — ${agent.stage_label || "Watchtower"}`
            : `${agent.label || "Agent"} — ${agent.stage_label || "Running"} (${agent.token_summary || "0 tokens"})`
        );
        applyDotClasses(dotSpan, agent, anim, now);

        if (dotsWrap.children[i] !== btn) {
          dotsWrap.insertBefore(btn, dotsWrap.children[i] || null);
        }
      }

      if (railDots.children[secIdx] !== secEl) {
        railDots.insertBefore(secEl, railDots.children[secIdx] || null);
      }
      secIdx++;
    }

    syncDockRailWaitingFlash(now);

    const railAllByID = buildAllKnownAgentsMap();
    const railActiveSessions = buildRunningSessionKeys(railAllByID);
    const railDoneSessions = {};
    let unmutedDoneCount = 0;
    for (let dc = 0; dc < doneOrder.length; dc++) {
      const doneAg = doneByID[doneOrder[dc]];
      if (!doneAg || isAgentQuiet(doneAg)) continue;
      const doneSessKey = effectiveSessionKey(doneAg, railAllByID);
      if (doneSessKey && (railActiveSessions[doneSessKey] || railDoneSessions[doneSessKey])) {
        continue;
      }
      if (doneSessKey) railDoneSessions[doneSessKey] = true;
      unmutedDoneCount++;
    }
    if (ids.length === 0 && unmutedDoneCount > 0) {
      railDoneCount.textContent = String(unmutedDoneCount);
      railDoneCount.hidden = false;
    } else {
      railDoneCount.hidden = true;
    }
  }

  function cleanHumanPromptText(raw) {
    let s = String(raw || "").trim();
    if (!s) return "";
    const urStart = s.indexOf("<USER_REQUEST>");
    if (urStart >= 0) {
      const rest = s.slice(urStart + 14);
      const urEnd = rest.indexOf("</USER_REQUEST>");
      if (urEnd >= 0) s = rest.slice(0, urEnd).trim();
    }
    if (!s) return "";
    if (
      s.startsWith("<SYSTEM_MESSAGE>") ||
      s.startsWith("The following is a <SYSTEM_MESSAGE> not actually sent by the user.") ||
      s.startsWith("<task-notification>") ||
      s.startsWith("<task_notification>") ||
      s.startsWith("<local-command-") ||
      s.startsWith("<command-name>/clear") ||
      s.startsWith("Caveat: The messages below were generated by the user while running local commands")
    ) {
      return "";
    }
    if (s.startsWith("[Request interrupted by user") && s.endsWith("]") && !s.includes("\n")) {
      return "";
    }
    return s;
  }

  function firstLinePrompt(raw) {
    let s = cleanHumanPromptText(raw);
    if (!s) return "";
    const nl = s.search(/[\r\n]/);
    if (nl >= 0) s = s.slice(0, nl).trim();
    if (!s) return "";
    const chars = Array.from(s);
    if (chars.length > 180) {
      return chars.slice(0, 180).join("") + "\u2026";
    }
    return s;
  }

  function expandedPromptTitle(label, prompt) {
    const lbl = String(label || "").trim();
    const pr = firstLinePrompt(prompt);
    if (!lbl) return pr;
    if (pr && pr.length > lbl.length && lbl.endsWith("\u2026")) {
      const stem = lbl.slice(0, -1).trim();
      if (stem && pr.startsWith(stem)) return pr;
    }
    return lbl;
  }

  function agentRunPromptLabel(agent) {
    if (!agent) return "Agent run";
    if (agent.is_background) {
      return String(agent.label || "").trim() || firstLinePrompt(agent.prompt) || "Background task";
    }
    const pTitle = firstLinePrompt(agent.prompt);
    if (pTitle) return pTitle;
    const lbl = String(agent.label || "").trim();
    return lbl || "Agent run";
  }

  function formatCompactTokenTotal(total) {
    if (!(total > 0)) return "0 tokens";
    if (total === 1) return "1 token";
    if (total < 1000) return Math.round(total) + " tokens";
    if (total < 1000000) return (total / 1000).toFixed(1).replace(/\.0$/, "") + "k tokens";
    return (total / 1000000).toFixed(1).replace(/\.0$/, "") + "M tokens";
  }

  function buildAllKnownAgentsMap() {
    const map = {};
    for (const dKey of Object.keys(doneByID)) {
      if (doneByID[dKey]) map[dKey] = doneByID[dKey];
    }
    for (const aKey of Object.keys(agentsByID)) {
      if (agentsByID[aKey]) map[aKey] = agentsByID[aKey];
    }
    if (previewAgent && previewAgent.run_id) {
      map[previewAgent.run_id] = previewAgent;
    }
    return map;
  }

  function stripSyntheticChildSessionSuffix(sid, bgKind) {
    const s = String(sid || "").trim();
    if (!s) return "";
    let cut = -1;
    for (const marker of ["-wakeup-", "-bg-task-"]) {
      const idx = s.indexOf(marker);
      if (idx > 0 && (cut < 0 || idx < cut)) cut = idx;
    }
    if (cut > 0) return s.slice(0, cut);
    const k = String(bgKind || "").trim().toLowerCase();
    if (k === "command" || k === "schedule" || k === "wakeup" || k === "workflow") {
      const bgIdx = s.indexOf("-bg-");
      if (bgIdx > 0) return s.slice(0, bgIdx);
    }
    return s;
  }

  function effectiveSessionKey(agent, allByID) {
    if (!agent) return "";
    if (agent.is_preview) return "__preview_session__";
    const directSid = String(agent.session_id || "").trim();
    if (directSid && !agent.is_background) return directSid;
    if (agent.previous_run_id && allByID) {
      let cur = agent;
      const seen = { [cur.run_id]: true };
      for (let d = 0; d < 16 && cur.previous_run_id; d++) {
        const pid = cur.previous_run_id;
        if (seen[pid]) break;
        seen[pid] = true;
        const par = allByID[pid];
        if (!par) break;
        cur = par;
        const cSid = String(cur.session_id || "").trim();
        if (!cur.is_background && cSid) return cSid;
      }
      const endSid = String(cur.session_id || "").trim();
      if (endSid) {
        if (cur.is_background || agent.is_background) {
          const strippedEnd = stripSyntheticChildSessionSuffix(
            endSid,
            cur.background_kind || agent.background_kind
          );
          if (strippedEnd) return strippedEnd;
        }
        return endSid;
      }
      if (cur && cur.run_id) return "run:" + cur.run_id;
    }
    if (directSid) {
      if (agent.is_background) {
        const strippedDirect = stripSyntheticChildSessionSuffix(
          directSid,
          agent.background_kind
        );
        if (strippedDirect) return strippedDirect;
      }
      return directSid;
    }
    return "run:" + agent.run_id;
  }

  function buildRunningSessionKeys(allByID) {
    const keys = {};
    const map = allByID || buildAllKnownAgentsMap();
    if (previewAgent && previewAgent.running) {
      const pk = effectiveSessionKey(previewAgent, map);
      if (pk) keys[pk] = true;
    }
    for (let i = 0; i < runningOrder.length; i++) {
      const ra = agentsByID[runningOrder[i]];
      if (!ra) continue;
      const k = effectiveSessionKey(ra, map);
      if (k) keys[k] = true;
    }
    return keys;
  }

  function clearLingeringDoneForActiveSessions() {
    if (runningOrder.length === 0 && !(previewAgent && previewAgent.running)) return;
    const allByID = buildAllKnownAgentsMap();
    const activeKeys = buildRunningSessionKeys(allByID);
    for (let i = 0; i < doneOrder.length; i++) {
      const dID = doneOrder[i];
      const dAg = doneByID[dID];
      if (!dAg) continue;
      const sk = effectiveSessionKey(dAg, allByID);
      if (!sk || !activeKeys[sk]) continue;
      const dAnim = animByID[dID];
      if (dAnim) {
        dAnim.flashBlueUntil = 0;
        dAnim.railDoneUntil = 0;
        dAnim.doneFlashAcked = true;
      }
      if (
        !shotPop.hidden &&
        flashRunID === dID &&
        shotPop.getAttribute("data-flash-kind") === "done"
      ) {
        hideShotPop();
      }
    }
  }

  function resolveSessionMeta(sessionKey, allByID) {
    if (sessionKey === "__preview_session__") {
      const prevTitle = (previewAgent && previewAgent.session_title) || "Preview Session";
      return {
        title: prevTitle,
        tooltip: prevTitle,
        openUrl: "",
        isPreview: true,
      };
    }
    const members = [];
    for (const id of Object.keys(allByID)) {
      const cand = allByID[id];
      if (cand && effectiveSessionKey(cand, allByID) === sessionKey) {
        members.push(cand);
      }
    }
    members.sort((a, b) => {
      const ta = Number(a.created_unix_ms) || 0;
      const tb = Number(b.created_unix_ms) || 0;
      if (ta !== tb) return ta - tb;
      return String(a.run_id || "").localeCompare(String(b.run_id || ""));
    });

    let title = "";
    let tooltip = "";
    let openUrl = "";
    let harnessAction = null;
    for (const m of members) {
      if (!m.is_background && m.session_title && String(m.session_title).trim()) {
        title = String(m.session_title).trim();
        tooltip = title;
      }
      if (!openUrl && (m.session_open_url || m.session_web_url || m.session_url)) {
        openUrl = m.session_open_url || m.session_web_url || m.session_url;
      }
      if (!m.is_background) {
        const ha = resolveAgentHarnessAction(m);
        if (ha) harnessAction = ha;
      }
    }
    if (!harnessAction) {
      for (const m of members) {
        const ha = resolveAgentHarnessAction(m);
        if (ha) harnessAction = ha;
      }
    }
    if (!title) {
      for (const m of members) {
        if (m.session_title && String(m.session_title).trim()) {
          title = String(m.session_title).trim();
          tooltip = title;
        }
      }
    }
    if (!title) {
      for (const fg of members) {
        if (!fg.is_background) {
          const fgLbl = String(fg.label || "").trim();
          if (fgLbl && fgLbl !== "Agent run" && fgLbl !== "Agent step") {
            title = expandedPromptTitle(fgLbl, fg.prompt);
            tooltip = agentPromptTooltipText(fg) || title;
            break;
          }
          const fgPr = firstLinePrompt(fg.prompt);
          if (fgPr) {
            title = fgPr;
            tooltip = agentPromptTooltipText(fg) || fgPr;
            break;
          }
        }
      }
    }
    if (!title && members.length > 0) {
      const r0 = members[0];
      const r0Lbl = String(r0.label || "").trim();
      title =
        r0Lbl && r0Lbl !== "Agent run" && r0Lbl !== "Agent step"
          ? expandedPromptTitle(r0Lbl, r0.prompt)
          : firstLinePrompt(r0.prompt);
      tooltip = agentPromptTooltipText(r0) || title;
    }
    if (!title) {
      title = sessionKey.startsWith("run:") ? "Agent session" : sessionKey;
    }
    if (!tooltip) {
      tooltip = title;
    }
    if (!openUrl) {
      openUrl = "/app/sessions/" + encodeURIComponent(sessionKey);
    }
    return {
      title,
      tooltip,
      openUrl,
      harnessAction,
      isPreview: false,
    };
  }

  function groupTabRunsIntoSessions(runningItems, doneItems, allByID, activeSessionKeys) {
    const byKey = {};
    const runningGroups = [];
    const doneGroups = [];

    function ensureGroup(agent) {
      const key = effectiveSessionKey(agent, allByID);
      let g = byKey[key];
      if (!g) {
        const meta = resolveSessionMeta(key, allByID);
        g = {
          key,
          title: meta.title,
          tooltip: meta.tooltip || meta.title,
          openUrl: meta.openUrl,
          harnessAction: meta.harnessAction || null,
          isPreview: meta.isPreview,
          runningRuns: [],
          doneRuns: [],
        };
        byKey[key] = g;
      }
      return g;
    }

    for (const ra of runningItems) {
      if (!ra) continue;
      const rg = ensureGroup(ra);
      if (rg.runningRuns.length === 0) runningGroups.push(rg);
      rg.runningRuns.push(ra);
    }

    for (const da of doneItems) {
      if (!da) continue;
      const dKey = effectiveSessionKey(da, allByID);
      const existing = byKey[dKey];
      if (existing && existing.runningRuns.length > 0) {
        existing.doneRuns.push(da);
        continue;
      }
      if (activeSessionKeys && activeSessionKeys[dKey]) {
        continue;
      }
      const dg = ensureGroup(da);
      if (dg.runningRuns.length === 0 && dg.doneRuns.length === 0) {
        doneGroups.push(dg);
      }
      dg.doneRuns.push(da);
    }

    function isAncestorRun(ancID, desc, map) {
      let cur = desc;
      const seen = {};
      for (let step = 0; step < 16 && cur && cur.previous_run_id; step++) {
        const pid = cur.previous_run_id;
        if (pid === ancID) return true;
        if (seen[pid]) break;
        seen[pid] = true;
        cur = map[pid];
      }
      return false;
    }

    function sortDoneNewestFirst(arr) {
      if (arr.length <= 1) return;
      arr.sort((a, b) => {
        if (isAncestorRun(a.run_id, b, allByID)) return 1;
        if (isAncestorRun(b.run_id, a, allByID)) return -1;
        const ta = Number(a.created_unix_ms) || 0;
        const tb = Number(b.created_unix_ms) || 0;
        if (ta > 0 && tb > 0 && ta !== tb) return tb - ta;
        return 0;
      });
    }

    for (const rg of runningGroups) sortDoneNewestFirst(rg.doneRuns);
    for (const dg of doneGroups) sortDoneNewestFirst(dg.doneRuns);

    return { runningGroups, doneGroups };
  }

  function makeSessionChevronSVG() {
    const ns = "http://www.w3.org/2000/svg";
    const svg = document.createElementNS(ns, "svg");
    svg.setAttribute("class", "agent-session-chevron");
    svg.setAttribute("viewBox", "0 0 16 16");
    svg.setAttribute("aria-hidden", "true");
    const path = document.createElementNS(ns, "path");
    path.setAttribute("d", "M6 3.75L10.25 8 6 12.25");
    path.setAttribute("fill", "none");
    path.setAttribute("stroke", "currentColor");
    path.setAttribute("stroke-width", "1.8");
    path.setAttribute("stroke-linecap", "round");
    path.setAttribute("stroke-linejoin", "round");
    svg.appendChild(path);
    return svg;
  }

  function makeSessionIconSVG() {
    const ns = "http://www.w3.org/2000/svg";
    const svg = document.createElementNS(ns, "svg");
    svg.setAttribute("class", "agent-session-icon");
    svg.setAttribute("viewBox", "0 0 16 16");
    svg.setAttribute("aria-hidden", "true");
    const rect = document.createElementNS(ns, "rect");
    rect.setAttribute("x", "2.25");
    rect.setAttribute("y", "3");
    rect.setAttribute("width", "11.5");
    rect.setAttribute("height", "8.5");
    rect.setAttribute("rx", "2");
    rect.setAttribute("fill", "none");
    rect.setAttribute("stroke", "currentColor");
    rect.setAttribute("stroke-width", "1.5");
    const tail = document.createElementNS(ns, "path");
    tail.setAttribute("d", "M5.5 13.5h5");
    tail.setAttribute("fill", "none");
    tail.setAttribute("stroke", "currentColor");
    tail.setAttribute("stroke-width", "1.5");
    tail.setAttribute("stroke-linecap", "round");
    svg.appendChild(rect);
    svg.appendChild(tail);
    return svg;
  }

  function makeSessionRestoreLiveIconSVG() {
    const ns = "http://www.w3.org/2000/svg";
    const svg = document.createElementNS(ns, "svg");
    svg.setAttribute("viewBox", "0 0 16 16");
    svg.setAttribute("aria-hidden", "true");
    const arrow = document.createElementNS(ns, "path");
    arrow.setAttribute("d", "M8 9.75v-6.5M5.25 5.75L8 3 10.75 5.75");
    arrow.setAttribute("fill", "none");
    arrow.setAttribute("stroke", "currentColor");
    arrow.setAttribute("stroke-width", "1.7");
    arrow.setAttribute("stroke-linecap", "round");
    arrow.setAttribute("stroke-linejoin", "round");
    const tray = document.createElementNS(ns, "path");
    tray.setAttribute("d", "M3 12.25h10");
    tray.setAttribute("fill", "none");
    tray.setAttribute("stroke", "currentColor");
    tray.setAttribute("stroke-width", "1.7");
    tray.setAttribute("stroke-linecap", "round");
    svg.appendChild(arrow);
    svg.appendChild(tray);
    return svg;
  }

  function makeSessionDismissIconSVG() {
    const ns = "http://www.w3.org/2000/svg";
    const svg = document.createElementNS(ns, "svg");
    svg.setAttribute("viewBox", "0 0 16 16");
    svg.setAttribute("aria-hidden", "true");
    const path = document.createElementNS(ns, "path");
    path.setAttribute("d", "M4.25 4.25l7.5 7.5M11.75 4.25l-7.5 7.5");
    path.setAttribute("fill", "none");
    path.setAttribute("stroke", "currentColor");
    path.setAttribute("stroke-width", "1.8");
    path.setAttribute("stroke-linecap", "round");
    svg.appendChild(path);
    return svg;
  }

  async function moveSessionBackground(group, targetBg) {
    if (!group || !group.key || group.isPreview || pendingSessionActions[group.key]) return;
    if (!bridge || typeof bridge.setLiveSessionBackground !== "function") return;
    const allMap = buildAllKnownAgentsMap();
    const targetIDs = [];
    const seen = {};
    const addID = (r) => {
      if (r && r.run_id && r.is_mine && !seen[r.run_id]) {
        seen[r.run_id] = true;
        targetIDs.push(r.run_id);
      }
    };
    for (const r of group.runningRuns || []) addID(r);
    for (const d of group.doneRuns || []) addID(d);
    for (const id of Object.keys(allMap)) {
      const cand = allMap[id];
      if (cand && cand.is_mine && effectiveSessionKey(cand, allMap) === group.key) {
        addID(cand);
      }
    }
    if (targetIDs.length === 0) return;

    pendingSessionActions[group.key] = "backgrounding";
    delete sessionActionErrors[group.key];
    renderAll(true);

    let res = null;
    try {
      res = await bridge.setLiveSessionBackground({
        session_id: group.key,
        run_ids: targetIDs,
        background: !!targetBg,
      });
    } catch (err) {
      res = { ok: false, error: (err && err.message) || "Request failed" };
    }
    delete pendingSessionActions[group.key];
    if (!res || !res.ok) {
      sessionActionErrors[group.key] = {
        msg:
          (res && res.error) ||
          (targetBg ? "Could not move session to background" : "Could not move session to Live"),
        until: Date.now() + 6000,
      };
      renderAll(true);
      const errBtn = findSessionBgBtnAnchor(group.key);
      if (errBtn) {
        showPromptTooltip("bg:" + group.key, "action-tip", errBtn);
      }
      return;
    }

    const returnedIDs =
      res && res.data && Array.isArray(res.data.run_ids) ? res.data.run_ids : [];
    for (const rid of returnedIDs) {
      if (typeof rid === "string" && rid && !seen[rid]) {
        seen[rid] = true;
        targetIDs.push(rid);
      }
    }

    const nowMs = Date.now();
    for (const id of targetIDs) {
      manualMovedIDs[id] = nowMs + 15000;
      manualBgOverrides[id] = { bg: !!targetBg, until: nowMs + 5000 };
      if (targetBg) {
        if (flashRunID === id) hideShotPop();
        if (activeHoverRunID === id) hideDotPopover(true);
      }
      const candidates = [agentsByID[id], doneByID[id]];
      for (const ag of candidates) {
        if (!ag) continue;
        if (targetBg) {
          ag.is_background = true;
          if (!ag.background_kind) ag.background_kind = "background";
        } else {
          const k = String(ag.background_kind || "").toLowerCase();
          if (!k || k === "background") {
            ag.is_background = false;
            ag.background_kind = "";
          }
        }
      }
    }
    if (tipSlot === "action-tip" && tipRunID === "bg:" + group.key) {
      hidePromptTooltip(true);
    }
    renderAll(true);
  }

  function renderAgentRow(agent, isRunning, now, sessionHarnessSig, opts) {
    const textKeyPrefix = (opts && opts.keyPrefix) || "";
    const inPopover = !!(opts && opts.inPopover);
    const onTextExpandToggle = (opts && opts.onTextExpandToggle) || null;
    const anim = ensureAnim(agent.run_id);
    const quiet = isAgentQuiet(agent);
    const waitingForUser = isAgentWaitingForUser(agent);
    const waitSurfaceFlash = isWaitingSurfaceFlashActive(agent, anim);
    const rowAlerts = getActiveWatchtowerAlertsForAgent(agent);
    const hasSecurityAlert = rowAlerts.length > 0;
    const li = document.createElement("li");
    let rowCls = "agent-item";
    if (hasSecurityAlert) rowCls += " is-security-alert";
    if (waitingForUser) rowCls += " is-waiting";
    if (hasSecurityAlert && prefs.questionSurfaceFlashEnabled === true) {
      rowCls += " is-flash-red";
    } else if (!quiet) {
      if (waitSurfaceFlash) {
        rowCls += " is-flash-red";
      } else if (anim.flashYellowUntil > now && prefs.startFlashEnabled) {
        rowCls += " is-flash-yellow";
      } else if (isDoneFlashActive(agent, anim, now)) {
        rowCls += " is-flash-blue";
      }
    }
    li.className = rowCls;
    li.setAttribute("data-agent-row", agent.run_id);
    if (hasSecurityAlert) {
      li.setAttribute("data-security-alert", "true");
    }
    if (waitingForUser) {
      li.setAttribute("data-waiting-for-user", "true");
      li.addEventListener("click", () => acknowledgeWaitingFlash(agent.run_id));
    }
    if (agent.is_background) {
      li.setAttribute("data-background", "true");
    }

    const top = document.createElement("div");
    top.className = "agent-item-top";

    const dot = document.createElement("span");
    applyDotClasses(dot, agent, anim, now);
    dot.addEventListener("mouseenter", () => acknowledgeDotBlink(agent.run_id));
    top.appendChild(dot);

    const rowLabel = agentRunPromptLabel(agent);
    const titleBtn = document.createElement("button");
    titleBtn.type = "button";
    titleBtn.className = "agent-item-title";
    const fullPrompt = agentPromptTooltipText(agent);
    if (fullPrompt) titleBtn.setAttribute("data-full-prompt", fullPrompt);
    const rowTitleIsCmd =
      agent.is_background && String(agent.background_kind || "").toLowerCase() === "command";
    const rowTitleNoun = rowTitleIsCmd ? "command" : "prompt";
    const titleExpandBtn = createTextExpandButton(
      titleBtn,
      "item-title",
      rowTitleNoun,
      onTextExpandToggle
    );
    configureExpandableText(titleBtn, titleExpandBtn, top, {
      key: textKeyPrefix + "item-title:" + agent.run_id,
      collapsedText: rowLabel,
      fullText: fullPrompt || rowLabel,
      noun: rowTitleNoun,
      slot: "item-title",
      isCommand: rowTitleIsCmd,
    });
    titleBtn.addEventListener("click", () => openAgentStep(agent));
    top.appendChild(titleBtn);
    top.appendChild(titleExpandBtn);

    li.appendChild(top);

    if (isRunning) {
      const stageRow = document.createElement("div");
      stageRow.className = "agent-item-stage";

      const stageTxt = document.createElement("span");
      stageTxt.className = "agent-stage-text";
      stageTxt.textContent = agent.stage_label || "Running";
      stageRow.appendChild(stageTxt);

      const thinkPill = document.createElement("span");
      thinkPill.className = "agent-thinking-pill";
      thinkPill.setAttribute("data-level", agent.thinking_level || "medium");
      thinkPill.textContent = "Thinking · " + (agent.thinking_label || "Medium");
      stageRow.appendChild(thinkPill);
      li.appendChild(stageRow);

      {
        const livePct = computeLiveProgressPct(agent, anim, now);
        const roundedPct = Math.round(livePct);

        const progRow = document.createElement("div");
        progRow.className = "agent-progress-row";
        if (agent.progress_detail) progRow.title = agent.progress_detail;

        const track = document.createElement("div");
        track.className = "agent-progress-track";
        track.setAttribute("role", "progressbar");
        track.setAttribute("aria-valuemin", "0");
        track.setAttribute("aria-valuemax", "100");
        track.setAttribute("aria-valuenow", String(roundedPct));
        track.setAttribute("data-agent-bar-track", agent.run_id);

        const fill = document.createElement("div");
        fill.className =
          "agent-progress-fill " + (waitingForUser ? "is-waiting" : "is-running");
        fill.setAttribute("data-agent-bar-fill", agent.run_id);
        fill.style.width = livePct.toFixed(1) + "%";
        fill.style.setProperty("--bar-color", resolveAgentDotColor(agent, anim, now, livePct));
        track.appendChild(fill);
        syncProgressTicks(track, agent.plan_total);
        progRow.appendChild(track);

        const pct = document.createElement("span");
        pct.className = "agent-pct";
        pct.setAttribute("data-agent-pct", agent.run_id);
        pct.textContent = String(roundedPct) + "%";
        progRow.appendChild(pct);
        li.appendChild(progRow);

        const progLblText = formatLiveProgressLabel(agent, now);
        if (progLblText || agent.progress_source) {
          const progMeta = document.createElement("div");
          progMeta.className = "agent-progress-meta";
          if (agent.progress_detail) progMeta.title = agent.progress_detail;

          const srcPill = document.createElement("span");
          const srcVal = agent.progress_source || "telemetry";
          srcPill.className = "agent-progress-source";
          srcPill.setAttribute("data-source", srcVal);
          srcPill.textContent = progressSourceBadgeText(srcVal);
          progMeta.appendChild(srcPill);

          const progLblEl = document.createElement("span");
          progLblEl.className = "agent-progress-label";
          progLblEl.setAttribute("data-agent-prog-label", agent.run_id);
          progLblEl.textContent = progLblText;
          progMeta.appendChild(progLblEl);
          li.appendChild(progMeta);
        }
      }

      if (agent.activity) {
        const actRow = document.createElement("div");
        actRow.className = "agent-activity-row";
        const act = document.createElement("p");
        act.className = "agent-item-activity";
        const actNoun = activityExpandNoun(agent);
        const actExpandBtn = createTextExpandButton(
          act,
          "item-activity",
          actNoun,
          onTextExpandToggle
        );
        configureExpandableText(act, actExpandBtn, actRow, {
          key: textKeyPrefix + "item-activity:" + agent.run_id,
          collapsedText: agent.activity,
          fullText: activityExpandText(agent) || agent.activity,
          noun: actNoun,
          slot: "item-activity",
          isCommand: agent.stage === "command",
        });
        actRow.appendChild(act);
        actRow.appendChild(actExpandBtn);
        li.appendChild(actRow);
      }
    }

    const foot = document.createElement("div");
    foot.className = "agent-item-foot";

    const durSpan = document.createElement("span");
    durSpan.setAttribute("data-agent-dur", agent.run_id);
    if (isRunning && agent.live_start_ms > 0) {
      durSpan.textContent = formatLiveDuration(
        Math.max(agent.duration_ms || 0, now - agent.live_start_ms),
        true
      );
    } else {
      durSpan.textContent =
        (agent.status_label || "Completed") + " · " + (agent.duration_label || "0s");
    }
    foot.appendChild(durSpan);

    const rightMeta = document.createElement("span");
    rightMeta.className = "agent-item-meta";

    if (agent.hostname) {
      const hostSpan = document.createElement("span");
      hostSpan.className = "agent-item-tokens";
      hostSpan.textContent = agent.hostname;
      hostSpan.title = "Machine hostname: " + agent.hostname;
      rightMeta.appendChild(hostSpan);
    }

    const bgBadge = formatBackgroundBadge(agent);
    if (bgBadge) {
      const bgSpan = document.createElement("span");
      bgSpan.className = "agent-bg-pill";
      bgSpan.textContent = bgBadge;
      rightMeta.appendChild(bgSpan);
    }

    const scope = agent.is_preview ? "preview" : agent.visibility || "private";
    const scopeSpan = document.createElement("span");
    scopeSpan.className = "agent-scope-pill";
    scopeSpan.setAttribute("data-scope", scope);
    scopeSpan.textContent = scope;
    rightMeta.appendChild(scopeSpan);

    const tokSpan = document.createElement("span");
    tokSpan.className = "agent-item-tokens";
    tokSpan.setAttribute("data-agent-tokens", "");
    tokSpan.textContent = agent.token_summary || "0 tokens";
    tokSpan.title = agent.token_detail || "";
    rightMeta.appendChild(tokSpan);

    foot.appendChild(rightMeta);

    li.appendChild(foot);

    if (rowAlerts.length > 0) {
      const wtStack = document.createElement("div");
      wtStack.className = "wt-alert-stack";
      const renderedMap = opts && opts.renderedAlertIDs;
      const panelRenderedMap = opts && opts.panelRenderedAlertIDs;
      for (let wi = 0; wi < rowAlerts.length; wi++) {
        const al = rowAlerts[wi];
        if (renderedMap) renderedMap[al.id] = true;
        if (panelRenderedMap) panelRenderedMap[al.id] = true;
        wtStack.appendChild(
          renderWatchtowerAlertCard(al, { context: inPopover ? "popover" : "panel" })
        );
      }
      li.appendChild(wtStack);
    }

    if (!agent.is_preview) {
      const rowActions = document.createElement("div");
      rowActions.className = "agent-pop-actions agent-item-actions";
      const stepBtn = document.createElement("button");
      stepBtn.type = "button";
      stepBtn.className = "agent-open-btn agent-step-link";
      stepBtn.textContent = waitingForUser
        ? questionActionLabel(agent)
        : isRunning
          ? "Live \u2192"
          : "Open run \u2192";
      stepBtn.addEventListener("click", () => openAgentStep(agent));
      rowActions.appendChild(stepBtn);

      let rowFuKey = "";
      if (!isRunning && !(opts && opts.sessionRunning) && agent.followup && agent.followup.available) {
        rowFuKey = (opts && opts.keyPrefix ? opts.keyPrefix : "") + "run:" + agent.run_id;
        const rowFuBtn = createDesktopFollowUpToggleButton(rowFuKey, agent.followup);
        if (rowFuBtn) rowActions.appendChild(rowFuBtn);
      }

      if (!isRunning && !(opts && opts.sessionRunning) && agent.commit_actions && agent.commit_actions.ready) {
        const commitMenu = createDesktopCommitReadyMenu(agent.commit_actions);
        if (commitMenu) rowActions.appendChild(commitMenu);
      }

      const rowHarness = resolveAgentHarnessAction(agent);
      if (rowHarness && harnessActionSignature(rowHarness) !== (sessionHarnessSig || "")) {
        const hBtn = document.createElement("button");
        hBtn.type = "button";
        hBtn.className = "agent-harness-btn agent-harness-link";
        hBtn.setAttribute("data-harness-link", "");
        applyHarnessButton(hBtn, rowHarness, true);
        if (rowHarness.mode === "copy" && sanitizeCopyCli(rowHarness.cli)) {
          const rowBtnTipId = (inPopover ? "copy:pop-row-btn:" : "copy:row-btn:") + agent.run_id;
          hBtn.setAttribute("data-copy-tip-id", rowBtnTipId);
          bindPromptTooltipTarget(hBtn, rowBtnTipId, "copy-tip");
        }
        hBtn.addEventListener("click", (ev) => {
          ev.stopPropagation();
          acknowledgeWaitingFlash(agent.run_id);
          triggerHarnessAction(rowHarness, hBtn, { forceCopy: !!ev.altKey });
        });
        rowActions.appendChild(hBtn);
        if (rowHarness.mode === "open" && sanitizeCopyCli(rowHarness.cli)) {
          const cliBtn = document.createElement("button");
          cliBtn.type = "button";
          cliBtn.className = "agent-harness-copy-btn";
          const rowCliTipId = (inPopover ? "copy:pop-row-cli:" : "copy:row-cli:") + agent.run_id;
          cliBtn.setAttribute("data-copy-tip-id", rowCliTipId);
          applyHarnessCliCopyBtn(cliBtn, rowHarness);
          bindPromptTooltipTarget(cliBtn, rowCliTipId, "copy-tip");
          cliBtn.addEventListener("click", (ev) => {
            ev.stopPropagation();
            acknowledgeWaitingFlash(agent.run_id);
            triggerHarnessAction(rowHarness, cliBtn, { forceCopy: true, copiedText: "\u2713" });
          });
          rowActions.appendChild(cliBtn);
        }
      }
      li.appendChild(rowActions);
      if (rowFuKey && openFollowUpKeys[rowFuKey]) {
        const rowFuComposer = renderDesktopFollowUpComposer(rowFuKey, agent.followup);
        if (rowFuComposer) li.appendChild(rowFuComposer);
      }
    }

    return li;
  }

  function renderSessionGroup(group, now, opts) {
    const stateTab = (opts && opts.tab) || activeTab;
    const textKeyPrefix = (opts && opts.keyPrefix) || "";
    const inPopover = !!(opts && opts.inPopover);
    const onTextExpandToggle = (opts && opts.onTextExpandToggle) || null;
    if (group.isWatchtowerSynthetic && group.watchtowerAlert) {
      const synAlert = group.watchtowerAlert;
      const synLi = document.createElement("li");
      synLi.className =
        "agent-session is-running is-security-alert is-watchtower-synthetic" +
        (prefs.questionSurfaceFlashEnabled === true ? " is-flash-red" : "");
      synLi.setAttribute("data-session-card", group.key);
      synLi.setAttribute("data-session-expanded", "true");
      const synHead = document.createElement("div");
      synHead.className = "agent-session-head";
      const synDot = document.createElement("span");
      synDot.className = "agent-dot is-security-alert is-flash-red";
      setDotStyle(synDot, "#ef4444", 100);
      synHead.appendChild(synDot);
      const synTitle = document.createElement("span");
      synTitle.className = "agent-session-title";
      synTitle.textContent =
        synAlert.action === "ask"
          ? "Watchtower · Approval required"
          : synAlert.action === "alert"
            ? "Watchtower · Security alert"
            : "Watchtower · Action denied";
      synHead.appendChild(synTitle);
      synLi.appendChild(synHead);
      const synStack = document.createElement("div");
      synStack.className = "wt-alert-stack is-session-level";
      synStack.appendChild(
        renderWatchtowerAlertCard(synAlert, { context: inPopover ? "popover" : "panel" })
      );
      synLi.appendChild(synStack);
      if (opts && opts.panelRenderedAlertIDs) {
        opts.panelRenderedAlertIDs[synAlert.id] = true;
      }
      return synLi;
    }
    const isRunningSess = group.runningRuns.length > 0;
    const hasDone = group.doneRuns.length > 0;
    const sessExpanded = hasDone && isSessionExpanded(group.key, stateTab);
    const sessAlerts = getActiveWatchtowerAlertsForSession(group);
    const hasSecuritySess = sessAlerts.length > 0;
    const renderedAlertIDs = {};
    const rowOpts = opts
      ? { ...opts, renderedAlertIDs, sessionRunning: isRunningSess }
      : { renderedAlertIDs, sessionRunning: isRunningSess };

    let flashYellow = false;
    let flashRed = hasSecuritySess && prefs.questionSurfaceFlashEnabled === true;
    let flashBlue = false;
    let hasWaitingSess = false;
    for (const rAg of group.runningRuns) {
      const rAnim = ensureAnim(rAg.run_id);
      if (isAgentWaitingForUser(rAg)) hasWaitingSess = true;
      if (!isAgentQuiet(rAg)) {
        if (isWaitingSurfaceFlashActive(rAg, rAnim)) flashRed = true;
        else if (rAnim.flashYellowUntil > now && prefs.startFlashEnabled) {
          flashYellow = true;
        }
      }
    }
    for (let di = 0; di < group.doneRuns.length; di++) {
      const dAg = group.doneRuns[di];
      const dAnim = ensureAnim(dAg.run_id);
      if (!isRunningSess && di === 0 && isAgentWaitingForUser(dAg)) {
        hasWaitingSess = true;
      }
      if (!isAgentQuiet(dAg) && isDoneFlashActive(dAg, dAnim, now)) {
        flashBlue = true;
      }
    }

    const sessLi = document.createElement("li");
    let sessCls = "agent-session " + (isRunningSess ? "is-running" : "is-done");
    if (hasSecuritySess) sessCls += " is-security-alert";
    if (hasWaitingSess) sessCls += " is-waiting";
    if (sessExpanded) sessCls += " is-expanded";
    if ((isRunningSess || hasSecuritySess) && flashRed) sessCls += " is-flash-red";
    else if (!isRunningSess && flashBlue && !hasSecuritySess) sessCls += " is-flash-blue";
    else if (isRunningSess && flashYellow && !hasSecuritySess) sessCls += " is-flash-yellow";
    sessLi.className = sessCls;
    sessLi.setAttribute("data-session-card", group.key);
    sessLi.setAttribute("data-session-expanded", sessExpanded ? "true" : "false");

    const head = document.createElement("div");
    head.className = "agent-session-head";
    if (hasWaitingSess) {
      head.addEventListener("click", () => acknowledgeSessionWaitingFlashes(group));
    }

    const titleSpan = document.createElement("span");
    titleSpan.className = "agent-session-title";
    const sessTooltip = String(group.tooltip || group.title || "").trim();
    if (sessTooltip) titleSpan.setAttribute("data-full-prompt", sessTooltip);
    const sessTitleExpandBtn = createTextExpandButton(
      titleSpan,
      "session-title",
      "session title",
      onTextExpandToggle
    );
    configureExpandableText(titleSpan, sessTitleExpandBtn, head, {
      key: textKeyPrefix + "session-title:" + sessionStateKey(group.key, stateTab),
      collapsedText: group.title,
      fullText: sessTooltip || group.title,
      noun: "session title",
      slot: "session-title",
      isCommand: false,
    });

    if (hasDone) {
      const toggle = document.createElement("button");
      toggle.type = "button";
      toggle.className = "agent-session-toggle";
      toggle.setAttribute("data-session-toggle", group.key);
      toggle.setAttribute("aria-expanded", sessExpanded ? "true" : "false");
      toggle.appendChild(makeSessionChevronSVG());

      if (!isRunningSess && group.doneRuns.length > 0) {
        const repDone = group.doneRuns[0];
        const repAnim = ensureAnim(repDone.run_id);
        const headDot = document.createElement("span");
        if (hasSecuritySess) {
          headDot.className = "agent-dot is-security-alert is-flash-red";
          setDotStyle(headDot, "#ef4444", 100);
        } else {
          applyDotClasses(
            headDot,
            repDone,
            flashBlue ? { flashBlueUntil: now + 1000, doneFlashAcked: false } : repAnim,
            now
          );
          headDot.addEventListener("mouseenter", () => acknowledgeSessionDoneFlashes(group));
        }
        toggle.appendChild(headDot);
      }

      toggle.appendChild(titleSpan);

      const countBadge = document.createElement("span");
      countBadge.className = "agent-session-count";
      countBadge.setAttribute("data-session-done-count", String(group.doneRuns.length));
      countBadge.textContent = isRunningSess
        ? group.doneRuns.length + " done"
        : group.doneRuns.length === 1
          ? "1 run"
          : group.doneRuns.length + " runs";
      toggle.appendChild(countBadge);

      toggle.addEventListener("click", () => {
        toggleSessionExpandedState(group.key, stateTab);
      });
      head.appendChild(toggle);
    } else if (group.isPreview) {
      const lblSpan = document.createElement("span");
      lblSpan.className = "agent-session-label-link";
      lblSpan.appendChild(makeSessionIconSVG());
      lblSpan.appendChild(titleSpan);
      head.appendChild(lblSpan);
    } else {
      const lblBtn = document.createElement("button");
      lblBtn.type = "button";
      lblBtn.className = "agent-session-label-link";
      lblBtn.appendChild(makeSessionIconSVG());
      lblBtn.appendChild(titleSpan);
      lblBtn.addEventListener("click", () => openAgentSession(group));
      head.appendChild(lblBtn);
    }
    head.appendChild(sessTitleExpandBtn);

    const allGroupRuns = (group.runningRuns || []).concat(group.doneRuns || []);
    const canManageSess =
      !group.isPreview &&
      allGroupRuns.length > 0 &&
      allGroupRuns.some((r) => r && !!r.is_mine);
    const hasForegroundRun = allGroupRuns.some((r) => r && !r.is_background);
    const canMoveToBg = canManageSess && hasForegroundRun;
    const canMoveToLive =
      canManageSess &&
      !hasForegroundRun &&
      allGroupRuns.some((r) => {
        if (!r || !r.is_background) return false;
        const k = String(r.background_kind || "").toLowerCase();
        return k === "background" || (k === "" && !!String(r.prompt || "").trim());
      });
    if (canMoveToBg || canMoveToLive) {
      const headActions = document.createElement("div");
      headActions.className = "agent-session-head-actions";
      const pendingKind = pendingSessionActions[group.key] || "";
      const errObj = sessionActionErrors[group.key];
      const errMsg = errObj && errObj.until > now ? errObj.msg : "";

      const toBg = canMoveToBg;
      const bgBtn = document.createElement("button");
      bgBtn.type = "button";
      bgBtn.className =
        "agent-session-head-btn agent-session-bg-btn" +
        (toBg ? " is-to-bg" : " is-to-live") +
        (pendingKind === "backgrounding" ? " is-busy" : "") +
        (errMsg ? " is-error" : "");
      bgBtn.setAttribute("data-session-bg-btn", group.key);
      bgBtn.setAttribute("data-target-background", toBg ? "true" : "false");
      const bgLabel = toBg ? "Move session to background" : "Move session back to Live";
      const bgTip = errMsg ? bgLabel + " (" + errMsg + ")" : bgLabel;
      bgBtn.title = bgTip;
      bgBtn.setAttribute("aria-label", bgLabel);
      bgBtn.setAttribute("data-action-tip", bgTip);
      bgBtn.disabled = !!pendingKind;
      if (toBg) {
        bgBtn.appendChild(makeSessionDismissIconSVG());
      } else {
        bgBtn.appendChild(makeSessionRestoreLiveIconSVG());
        const bgTxt = document.createElement("span");
        bgTxt.textContent = "Live";
        bgBtn.appendChild(bgTxt);
      }
      bindPromptTooltipTarget(bgBtn, "bg:" + group.key, "action-tip");
      bgBtn.addEventListener("click", (ev) => {
        ev.stopPropagation();
        moveSessionBackground(group, toBg);
      });
      headActions.appendChild(bgBtn);
      head.appendChild(headActions);
    }

    const sessHarness = !group.isPreview ? group.harnessAction : null;
    const sessHarnessSig = harnessActionSignature(sessHarness);

    sessLi.appendChild(head);

    if (!isRunningSess && group.doneRuns.length > 0) {
      const latestDone = group.doneRuns[0];
      let sumDurMs = 0;
      let sumTok = 0;
      let hostVal = "";
      let statusLabel = latestDone.status_label || "Completed";
      for (const dr of group.doneRuns) {
        if (dr.duration_ms > 0) sumDurMs += Number(dr.duration_ms) || 0;
        if (dr.total_tokens > 0) sumTok += Number(dr.total_tokens) || 0;
        if (!hostVal && dr.hostname) hostVal = dr.hostname;
        if (dr.stage === "error") statusLabel = dr.status_label || "Error";
      }
      const durText =
        sumDurMs > 0
          ? formatLiveDuration(sumDurMs, false)
          : latestDone.duration_label || "0s";
      const tokText =
        group.doneRuns.length === 1 && !(sumTok > 0) && latestDone.token_summary
          ? latestDone.token_summary
          : formatCompactTokenTotal(sumTok);

      const sFoot = document.createElement("div");
      sFoot.className = "agent-session-foot";
      const sDur = document.createElement("span");
      sDur.textContent = statusLabel + " · " + durText;
      sFoot.appendChild(sDur);

      const sMeta = document.createElement("span");
      sMeta.className = "agent-item-meta";
      if (hostVal) {
        const sHost = document.createElement("span");
        sHost.className = "agent-item-tokens";
        sHost.textContent = hostVal;
        sHost.title = "Machine hostname: " + hostVal;
        sMeta.appendChild(sHost);
      }
      const sBg = formatBackgroundBadge(latestDone);
      if (sBg) {
        const sBgSpan = document.createElement("span");
        sBgSpan.className = "agent-bg-pill";
        sBgSpan.textContent = sBg;
        sMeta.appendChild(sBgSpan);
      }
      const sScope = latestDone.is_preview ? "preview" : latestDone.visibility || "private";
      const sScopeSpan = document.createElement("span");
      sScopeSpan.className = "agent-scope-pill";
      sScopeSpan.setAttribute("data-scope", sScope);
      sScopeSpan.textContent = sScope;
      sMeta.appendChild(sScopeSpan);

      const sTokSpan = document.createElement("span");
      sTokSpan.className = "agent-item-tokens";
      sTokSpan.setAttribute("data-session-tokens", "");
      sTokSpan.textContent = tokText;
      sMeta.appendChild(sTokSpan);

      sFoot.appendChild(sMeta);
      sessLi.appendChild(sFoot);
    }

    if (!group.isPreview) {
      const sessActions = document.createElement("div");
      sessActions.className = "agent-pop-actions agent-session-actions";
      const sessBtn = document.createElement("button");
      sessBtn.type = "button";
      sessBtn.className = "agent-open-btn agent-session-link";
      sessBtn.textContent = "Session \u2192";
      sessBtn.addEventListener("click", () => openAgentSession(group));
      sessActions.appendChild(sessBtn);
      let sessFuKey = "";
      let sessFuAction = null;
      if (!isRunningSess && group.doneRuns && group.doneRuns.length > 0) {
        const fuRun = group.doneRuns.find(
          (r) => r && !r.is_background && r.followup && r.followup.available
        );
        if (fuRun) {
          sessFuAction = fuRun.followup;
          sessFuKey = (opts && opts.keyPrefix ? opts.keyPrefix : "") + "sess:" + group.key;
          const sessFuBtn = createDesktopFollowUpToggleButton(sessFuKey, sessFuAction);
          if (sessFuBtn) sessActions.appendChild(sessFuBtn);
        }
        const readyRun = group.doneRuns.find(
          (r) => r && !r.is_background && r.commit_actions && r.commit_actions.ready
        );
        if (readyRun) {
          const sessCommitMenu = createDesktopCommitReadyMenu(readyRun.commit_actions);
          if (sessCommitMenu) sessActions.appendChild(sessCommitMenu);
        }
      }
      if (sessHarness) {
        const hBtn = document.createElement("button");
        hBtn.type = "button";
        hBtn.className = "agent-harness-btn agent-harness-link";
        hBtn.setAttribute("data-harness-link", "");
        applyHarnessButton(hBtn, sessHarness, true);
        if (sessHarness.mode === "copy" && sanitizeCopyCli(sessHarness.cli)) {
          const sessBtnTipId =
            (inPopover ? "copy:pop-session-btn:" : "copy:session-btn:") + group.key;
          hBtn.setAttribute("data-copy-tip-id", sessBtnTipId);
          bindPromptTooltipTarget(hBtn, sessBtnTipId, "copy-tip");
        }
        hBtn.addEventListener("click", (ev) => {
          ev.stopPropagation();
          acknowledgeSessionWaitingFlashes(group);
          triggerHarnessAction(sessHarness, hBtn, { forceCopy: !!ev.altKey });
        });
        sessActions.appendChild(hBtn);
        if (sessHarness.mode === "open" && sanitizeCopyCli(sessHarness.cli)) {
          const cliBtn = document.createElement("button");
          cliBtn.type = "button";
          cliBtn.className = "agent-harness-copy-btn";
          const sessCliTipId =
            (inPopover ? "copy:pop-session-cli:" : "copy:session-cli:") + group.key;
          cliBtn.setAttribute("data-copy-tip-id", sessCliTipId);
          applyHarnessCliCopyBtn(cliBtn, sessHarness);
          bindPromptTooltipTarget(cliBtn, sessCliTipId, "copy-tip");
          cliBtn.addEventListener("click", (ev) => {
            ev.stopPropagation();
            acknowledgeSessionWaitingFlashes(group);
            triggerHarnessAction(sessHarness, cliBtn, { forceCopy: true, copiedText: "\u2713" });
          });
          sessActions.appendChild(cliBtn);
        }
      }
      sessLi.appendChild(sessActions);
      if (sessFuKey && sessFuAction && openFollowUpKeys[sessFuKey]) {
        const sessFuComposer = renderDesktopFollowUpComposer(sessFuKey, sessFuAction);
        if (sessFuComposer) sessLi.appendChild(sessFuComposer);
      }
    }

    if (isRunningSess) {
      const runUl = document.createElement("ul");
      runUl.className = "agent-session-runs";
      runUl.setAttribute("data-session-running-list", group.key);
      for (const ra of group.runningRuns) {
        runUl.appendChild(renderAgentRow(ra, true, now, sessHarnessSig, rowOpts));
      }
      sessLi.appendChild(runUl);
    }

    if (hasDone && sessExpanded) {
      const doneWrap = document.createElement("div");
      doneWrap.className = "agent-session-done-wrap";
      doneWrap.setAttribute("data-session-done-wrap", group.key);
      if (isRunningSess) {
        const subhead = document.createElement("div");
        subhead.className = "agent-session-subhead";
        subhead.textContent = "Completed in session (" + group.doneRuns.length + ")";
        doneWrap.appendChild(subhead);
      }
      const doneUl = document.createElement("ul");
      doneUl.className = "agent-session-runs agent-session-done-list";
      doneUl.setAttribute("data-session-done-list", group.key);
      for (const da of group.doneRuns) {
        doneUl.appendChild(renderAgentRow(da, false, now, sessHarnessSig, rowOpts));
      }
      doneWrap.appendChild(doneUl);
      sessLi.appendChild(doneWrap);
    }

    if (hasSecuritySess) {
      const unrenderedSessAlerts = sessAlerts.filter((al) => !renderedAlertIDs[al.id]);
      if (unrenderedSessAlerts.length > 0) {
        const sessWtStack = document.createElement("div");
        sessWtStack.className = "wt-alert-stack is-session-level";
        const panelRenderedMap = opts && opts.panelRenderedAlertIDs;
        for (let si = 0; si < unrenderedSessAlerts.length; si++) {
          const al = unrenderedSessAlerts[si];
          renderedAlertIDs[al.id] = true;
          if (panelRenderedMap) panelRenderedMap[al.id] = true;
          sessWtStack.appendChild(
            renderWatchtowerAlertCard(al, { context: inPopover ? "popover" : "panel" })
          );
        }
        sessLi.appendChild(sessWtStack);
      }
    }

    return sessLi;
  }

  function openPluginItem(p) {
    if (!p) return;
    bridge.openExternal(
      p.open_url || p.plugin_web_url || p.plugin_url || "/app/marketplace"
    );
  }

  function groupPluginsIntoSessions(runningPlugins, donePlugins, allByID) {
    const byKey = {};
    const runningGroups = [];
    const doneGroups = [];

    function ensureGroup(p) {
      const key = p.session_id;
      let g = byKey[key];
      if (!g) {
        let hasAgentMember = false;
        for (const id of Object.keys(allByID)) {
          if (allByID[id] && effectiveSessionKey(allByID[id], allByID) === key) {
            hasAgentMember = true;
            break;
          }
        }
        const meta = hasAgentMember ? resolveSessionMeta(key, allByID) : null;
        const fallbackTitle = String(p.title || key).trim() || "Agent session";
        g = {
          key,
          title: (meta && meta.title) || fallbackTitle,
          tooltip: (meta && meta.tooltip) || fallbackTitle,
          openUrl:
            (meta && meta.openUrl) ||
            p.session_open_url ||
            p.session_web_url ||
            p.session_url ||
            "/app/sessions/" + encodeURIComponent(key),
          isPreview: false,
          runningPlugins: [],
          donePlugins: [],
        };
        byKey[key] = g;
      }
      return g;
    }

    for (const rp of runningPlugins) {
      if (!rp) continue;
      const rg = ensureGroup(rp);
      if (rg.runningPlugins.length === 0) runningGroups.push(rg);
      rg.runningPlugins.push(rp);
    }

    for (const dp of donePlugins) {
      if (!dp) continue;
      const dg = ensureGroup(dp);
      if (dg.runningPlugins.length === 0 && dg.donePlugins.length === 0) {
        doneGroups.push(dg);
      }
      dg.donePlugins.push(dp);
    }

    return { runningGroups, doneGroups };
  }

  function renderPluginRow(p, isRunning, now) {
    const pKey = pluginItemKey(p);
    const railID = "plugin:" + pKey;
    const anim = ensureAnim(railID);
    const quiet = isPluginQuiet(p);
    const isErr = p.status === "failed";
    const li = document.createElement("li");
    let rowCls = "agent-item";
    if (!quiet) {
      if (anim.flashYellowUntil > now && prefs.startFlashEnabled) {
        rowCls += " is-flash-yellow";
      } else if (isPluginDoneFlashActive(p, anim, now)) {
        rowCls += " is-flash-blue";
      }
    }
    li.className = rowCls;
    li.setAttribute("data-plugin-row", pKey);
    li.setAttribute("data-plugin-id", p.plugin_id);

    const top = document.createElement("div");
    top.className = "agent-item-top";

    const dot = document.createElement("span");
    let dotCls = "agent-dot";
    if (isErr) {
      dotCls += " is-error";
    } else if (!quiet && anim.flashYellowUntil > now && prefs.startFlashEnabled) {
      dotCls += " is-flash-yellow";
    } else if (!quiet && isPluginDoneFlashActive(p, anim, now)) {
      dotCls += " is-flash-blue";
    } else if (!isRunning) {
      dotCls += " is-done";
    }
    dot.className = dotCls;
    setDotStyle(dot, resolvePluginDotColor(p), resolvePluginDotProgress(p));
    dot.addEventListener("mouseenter", () => acknowledgeDotBlink(railID));
    top.appendChild(dot);

    const rowTip = pluginTooltipForItem(p);
    const titleBtn = document.createElement("button");
    titleBtn.type = "button";
    titleBtn.className = "agent-item-title";
    titleBtn.textContent =
      (p.plugin_icon || "✦") +
      " " +
      p.plugin_name +
      (p.unit_label ? " " + p.unit_label : "");
    bindPluginTipElement(titleBtn, "row-title:" + pKey, rowTip);
    titleBtn.addEventListener("click", () => openPluginItem(p));
    top.appendChild(titleBtn);

    const pillBtn = document.createElement("button");
    pillBtn.type = "button";
    pillBtn.className =
      "agent-lastlook-pill " + (isRunning ? "is-pending" : "is-ready");
    pillBtn.setAttribute("data-dock-plugin", pKey);
    pillBtn.setAttribute("data-plugin-status", p.status);
    if (p.plugin_id === "lastlook") {
      pillBtn.setAttribute("data-dock-lastlook", p.session_id);
      pillBtn.setAttribute("data-lastlook-status", p.status);
    }
    pillBtn.textContent = formatPluginActionPillText(p, false);
    bindPluginTipElement(pillBtn, "pill:" + pKey, rowTip);
    pillBtn.addEventListener("click", () => openPluginItem(p));
    top.appendChild(pillBtn);

    li.appendChild(top);

    if (isRunning) {
      const stageRow = document.createElement("div");
      stageRow.className = "agent-item-stage";
      const stageTxt = document.createElement("span");
      stageTxt.className = "agent-stage-text";
      stageTxt.textContent = p.stage_label || "Synthesizing";
      stageRow.appendChild(stageTxt);
      li.appendChild(stageRow);
    } else if (p.summary) {
      const act = document.createElement("p");
      act.className = "agent-item-activity";
      act.textContent = p.summary;
      li.appendChild(act);
    }

    const foot = document.createElement("div");
    foot.className = "agent-item-foot";

    const stSpan = document.createElement("span");
    const vs = formatPluginVerdictSummary(p);
    stSpan.textContent = isRunning
      ? (p.status_label || "Synthesizing") + " · Ready soon"
      : (p.status_label || p.plugin_name) + (vs ? " · " + vs : "");
    foot.appendChild(stSpan);

    const rightMeta = document.createElement("span");
    rightMeta.className = "agent-item-meta";

    const plugPill = document.createElement("span");
    plugPill.className = "agent-plugin-pill";
    plugPill.textContent = p.plugin_name;
    bindPluginTipElement(plugPill, "badge:" + pKey, pluginPillBadgeTooltip(p));
    rightMeta.appendChild(plugPill);

    const scope = p.visibility || "private";
    const scopeSpan = document.createElement("span");
    scopeSpan.className = "agent-scope-pill";
    scopeSpan.setAttribute("data-scope", scope);
    scopeSpan.textContent = scope;
    rightMeta.appendChild(scopeSpan);

    foot.appendChild(rightMeta);
    li.appendChild(foot);
    return li;
  }

  function renderPluginSessionGroup(group, now, opts) {
    const stateTab = (opts && opts.tab) || activeTab;
    const textKeyPrefix = (opts && opts.keyPrefix) || "";
    const onTextExpandToggle = (opts && opts.onTextExpandToggle) || null;
    const isRunningSess = group.runningPlugins.length > 0;
    const hasDone = group.donePlugins.length > 0;
    const sessExpanded = hasDone && isSessionExpanded(group.key, stateTab);

    let flashYellow = false;
    let flashBlue = false;
    for (const rp of group.runningPlugins) {
      const rAnim = ensureAnim("plugin:" + pluginItemKey(rp));
      if (!isPluginQuiet(rp) && rAnim.flashYellowUntil > now && prefs.startFlashEnabled) {
        flashYellow = true;
      }
    }
    for (const dp of group.donePlugins) {
      const dAnim = ensureAnim("plugin:" + pluginItemKey(dp));
      if (!isPluginQuiet(dp) && isPluginDoneFlashActive(dp, dAnim, now)) {
        flashBlue = true;
      }
    }

    const sessLi = document.createElement("li");
    let sessCls = "agent-session " + (isRunningSess ? "is-running" : "is-done");
    if (sessExpanded) sessCls += " is-expanded";
    if (!isRunningSess && flashBlue) sessCls += " is-flash-blue";
    else if (isRunningSess && flashYellow) sessCls += " is-flash-yellow";
    sessLi.className = sessCls;
    sessLi.setAttribute("data-session-card", group.key);
    sessLi.setAttribute("data-plugin-session-card", group.key);
    sessLi.setAttribute("data-session-expanded", sessExpanded ? "true" : "false");

    const head = document.createElement("div");
    head.className = "agent-session-head";

    const titleSpan = document.createElement("span");
    titleSpan.className = "agent-session-title";
    const sessTooltip = String(group.tooltip || group.title || "").trim();
    if (sessTooltip) titleSpan.setAttribute("data-full-prompt", sessTooltip);
    const sessTitleExpandBtn = createTextExpandButton(
      titleSpan,
      "session-title",
      "session title",
      onTextExpandToggle
    );
    configureExpandableText(titleSpan, sessTitleExpandBtn, head, {
      key: textKeyPrefix + "session-title:" + sessionStateKey(group.key, stateTab),
      collapsedText: group.title,
      fullText: sessTooltip || group.title,
      noun: "session title",
      slot: "session-title",
      isCommand: false,
    });

    if (hasDone) {
      const toggle = document.createElement("button");
      toggle.type = "button";
      toggle.className = "agent-session-toggle";
      toggle.setAttribute("data-session-toggle", group.key);
      toggle.setAttribute("aria-expanded", sessExpanded ? "true" : "false");
      toggle.appendChild(makeSessionChevronSVG());

      if (!isRunningSess && group.donePlugins.length > 0) {
        const repDone = group.donePlugins[0];
        const headDot = document.createElement("span");
        const repErr = repDone.status === "failed";
        headDot.className =
          "agent-dot " + (repErr ? "is-error" : flashBlue ? "is-flash-blue" : "is-done");
        setDotStyle(headDot, resolvePluginDotColor(repDone), resolvePluginDotProgress(repDone));
        headDot.addEventListener("mouseenter", () => {
          for (const dp of group.donePlugins) {
            if (dp) acknowledgeDotBlink("plugin:" + pluginItemKey(dp));
          }
        });
        toggle.appendChild(headDot);
      }

      toggle.appendChild(titleSpan);

      const countBadge = document.createElement("span");
      countBadge.className = "agent-session-count";
      countBadge.setAttribute("data-session-done-count", String(group.donePlugins.length));
      countBadge.textContent = isRunningSess
        ? group.donePlugins.length + " done"
        : group.donePlugins.length === 1
          ? "1 plugin"
          : group.donePlugins.length + " plugins";
      toggle.appendChild(countBadge);

      toggle.addEventListener("click", () => {
        toggleSessionExpandedState(group.key, stateTab);
      });
      head.appendChild(toggle);
    } else {
      const lblBtn = document.createElement("button");
      lblBtn.type = "button";
      lblBtn.className = "agent-session-label-link";
      lblBtn.appendChild(makeSessionIconSVG());
      lblBtn.appendChild(titleSpan);
      lblBtn.addEventListener("click", () => openAgentSession(group));
      head.appendChild(lblBtn);
    }
    head.appendChild(sessTitleExpandBtn);

    sessLi.appendChild(head);

    if (!isRunningSess && group.donePlugins.length > 0) {
      const latestDone = group.donePlugins[0];
      const vs = formatPluginVerdictSummary(latestDone);
      const sFoot = document.createElement("div");
      sFoot.className = "agent-session-foot";
      const sStatus = document.createElement("span");
      sStatus.textContent =
        (latestDone.status_label || latestDone.plugin_name) +
        (vs ? " · " + vs : "");
      sFoot.appendChild(sStatus);

      const sMeta = document.createElement("span");
      sMeta.className = "agent-item-meta";

      const seenPlugNames = {};
      for (const dp of group.donePlugins) {
        if (!dp || seenPlugNames[dp.plugin_name]) continue;
        seenPlugNames[dp.plugin_name] = true;
        const pPill = document.createElement("span");
        pPill.className = "agent-plugin-pill";
        pPill.textContent = dp.plugin_name;
        bindPluginTipElement(
          pPill,
          "badge:" + pluginItemKey(dp),
          pluginPillBadgeTooltip(dp)
        );
        sMeta.appendChild(pPill);
      }

      const sScope = latestDone.visibility || "private";
      const sScopeSpan = document.createElement("span");
      sScopeSpan.className = "agent-scope-pill";
      sScopeSpan.setAttribute("data-scope", sScope);
      sScopeSpan.textContent = sScope;
      sMeta.appendChild(sScopeSpan);

      sFoot.appendChild(sMeta);
      sessLi.appendChild(sFoot);
    }

    const pluginSessActions = document.createElement("div");
    pluginSessActions.className = "agent-pop-actions agent-session-actions";
    const sessBtn = document.createElement("button");
    sessBtn.type = "button";
    sessBtn.className = "agent-open-btn agent-session-link";
    sessBtn.textContent = "Session \u2192";
    sessBtn.addEventListener("click", () => openAgentSession(group));
    pluginSessActions.appendChild(sessBtn);
    if (!isRunningSess && group.donePlugins.length > 0) {
      const rep = group.donePlugins[0];
      const repKey = pluginItemKey(rep);
      const quickBtn = document.createElement("button");
      quickBtn.type = "button";
      quickBtn.className = "agent-lastlook-pill is-ready";
      quickBtn.setAttribute("data-dock-plugin", repKey);
      quickBtn.setAttribute("data-plugin-status", rep.status);
      if (rep.plugin_id === "lastlook") {
        quickBtn.setAttribute("data-dock-lastlook", rep.session_id);
        quickBtn.setAttribute("data-lastlook-status", rep.status);
      }
      quickBtn.textContent = formatPluginActionPillText(rep, true);
      bindPluginTipElement(quickBtn, "pill:" + repKey, pluginTooltipForItem(rep));
      quickBtn.addEventListener("click", () => openPluginItem(rep));
      pluginSessActions.appendChild(quickBtn);
    }
    sessLi.appendChild(pluginSessActions);

    if (isRunningSess) {
      const runUl = document.createElement("ul");
      runUl.className = "agent-session-runs";
      runUl.setAttribute("data-session-running-list", group.key);
      for (const rp of group.runningPlugins) {
        runUl.appendChild(renderPluginRow(rp, true, now));
      }
      sessLi.appendChild(runUl);
    }

    if (hasDone && sessExpanded) {
      const doneWrap = document.createElement("div");
      doneWrap.className = "agent-session-done-wrap";
      doneWrap.setAttribute("data-session-done-wrap", group.key);
      if (isRunningSess) {
        const subhead = document.createElement("div");
        subhead.className = "agent-session-subhead";
        subhead.textContent = "Completed plugins (" + group.donePlugins.length + ")";
        doneWrap.appendChild(subhead);
      }
      const doneUl = document.createElement("ul");
      doneUl.className = "agent-session-runs agent-session-done-list";
      doneUl.setAttribute("data-session-done-list", group.key);
      for (const dp of group.donePlugins) {
        doneUl.appendChild(renderPluginRow(dp, false, now));
      }
      doneWrap.appendChild(doneUl);
      sessLi.appendChild(doneWrap);
    }

    return sessLi;
  }

  function renderPanel(now) {
    const liveRunning = [];
    const bgRunning = [];
    const mutedRunning = [];
    if (previewAgent && previewAgent.running) liveRunning.push(previewAgent);
    for (const rID of runningOrder) {
      const ra = agentsByID[rID];
      if (!ra) continue;
      const rTab = agentTabFor(ra);
      if (rTab === "muted") mutedRunning.push(ra);
      else if (rTab === "background") bgRunning.push(ra);
      else liveRunning.push(ra);
    }

    const liveDone = [];
    const bgDone = [];
    const mutedDone = [];
    if (previewAgent && previewAgent.finalized) liveDone.push(previewAgent);
    for (const dID of doneOrder) {
      const da = doneByID[dID];
      if (!da) continue;
      const dTab = agentTabFor(da);
      if (dTab === "muted") mutedDone.push(da);
      else if (dTab === "background") bgDone.push(da);
      else liveDone.push(da);
    }

    const pluginsRunning = [];
    const mutedPluginsRunning = [];
    for (const pID of pluginsRunningOrder) {
      const rp = pluginsRunningByID[pID];
      if (!rp) continue;
      if (pluginTabFor(rp) === "muted") mutedPluginsRunning.push(rp);
      else pluginsRunning.push(rp);
    }

    const pluginsDone = [];
    const mutedPluginsDone = [];
    for (const dpID of pluginsDoneOrder) {
      const dp = pluginsDoneByID[dpID];
      if (!dp) continue;
      if (pluginTabFor(dp) === "muted") mutedPluginsDone.push(dp);
      else pluginsDone.push(dp);
    }

    const mutedTotal =
      mutedRunning.length +
      mutedDone.length +
      mutedPluginsRunning.length +
      mutedPluginsDone.length;
    const showMutedTab =
      !isSquadsNotifEnabled() || !isTeamsNotifEnabled() || mutedTotal > 0;
    if (dockTabs) {
      dockTabs.hidden = false;
      if (!showMutedTab && activeTab === "muted") activeTab = "live";
      if (tabLiveCount) tabLiveCount.textContent = String(liveRunning.length);
      if (tabBgCount) tabBgCount.textContent = String(bgRunning.length);
      if (tabPluginsCount) tabPluginsCount.textContent = String(pluginsRunning.length);
      if (tabMutedCount) {
        tabMutedCount.textContent = String(
          mutedRunning.length + mutedPluginsRunning.length
        );
      }
      if (tabLiveBtn) {
        tabLiveBtn.classList.toggle("is-active", activeTab === "live");
        tabLiveBtn.setAttribute("aria-selected", activeTab === "live" ? "true" : "false");
      }
      if (tabBgBtn) {
        tabBgBtn.classList.toggle("is-active", activeTab === "background");
        tabBgBtn.setAttribute("aria-selected", activeTab === "background" ? "true" : "false");
      }
      if (tabPluginsBtn) {
        tabPluginsBtn.classList.toggle("is-active", activeTab === "plugins");
        tabPluginsBtn.setAttribute("aria-selected", activeTab === "plugins" ? "true" : "false");
      }
      if (tabMutedBtn) {
        tabMutedBtn.hidden = !showMutedTab;
        tabMutedBtn.classList.toggle("is-active", activeTab === "muted");
        tabMutedBtn.setAttribute("aria-selected", activeTab === "muted" ? "true" : "false");
      }
    }

    const allByID = buildAllKnownAgentsMap();
    const allRunningSessionKeys = buildRunningSessionKeys(allByID);
    let runningGroups = [];
    let doneGroups = [];
    let runningPluginGroups = [];
    let donePluginGroups = [];
    let liveGrouped = null;

    if (activeTab === "plugins") {
      const pGrouped = groupPluginsIntoSessions(pluginsRunning, pluginsDone, allByID);
      runningPluginGroups = pGrouped.runningGroups;
      donePluginGroups = pGrouped.doneGroups;
    } else if (activeTab === "muted") {
      const aGrouped = groupTabRunsIntoSessions(
        mutedRunning,
        mutedDone,
        allByID,
        allRunningSessionKeys
      );
      runningGroups = aGrouped.runningGroups;
      doneGroups = aGrouped.doneGroups;
      const mpGrouped = groupPluginsIntoSessions(mutedPluginsRunning, mutedPluginsDone, allByID);
      runningPluginGroups = mpGrouped.runningGroups;
      donePluginGroups = mpGrouped.doneGroups;
    } else {
      const runningItems = activeTab === "background" ? bgRunning : liveRunning;
      const doneItems = activeTab === "background" ? bgDone : liveDone;
      const aGrouped = groupTabRunsIntoSessions(
        runningItems,
        doneItems,
        allByID,
        allRunningSessionKeys
      );
      runningGroups = aGrouped.runningGroups;
      doneGroups = aGrouped.doneGroups;
      if (activeTab === "live") liveGrouped = aGrouped;
    }

    if (!liveGrouped) {
      liveGrouped = groupTabRunsIntoSessions(
        liveRunning,
        liveDone,
        allByID,
        allRunningSessionKeys
      );
    }
    const liveDoneSessionCount = liveGrouped.doneGroups.length;

    let waitingLiveCount = 0;
    for (const lr of liveRunning) {
      if (isAgentWaitingForUser(lr)) waitingLiveCount++;
    }
    const activeWtAlerts = getActiveWatchtowerAlerts();
    const countParts = [];
    if (activeWtAlerts.length > 0) {
      countParts.push(
        activeWtAlerts.length +
          (activeWtAlerts.length === 1 ? " alert" : " alerts")
      );
    }
    if (liveRunning.length > 0) {
      const activeExecCount = liveRunning.length - waitingLiveCount;
      if (activeExecCount > 0) countParts.push(activeExecCount + " running");
      if (waitingLiveCount > 0) countParts.push(waitingLiveCount + " waiting");
    }
    if (bgRunning.length > 0) countParts.push(bgRunning.length + " bg");
    if (pluginsRunning.length > 0) {
      countParts.push(
        pluginsRunning.length +
          (pluginsRunning.length === 1 ? " plugin" : " plugins")
      );
    }
    if (liveDoneSessionCount > 0) {
      countParts.push(liveDoneSessionCount + " done");
    }
    if (mutedTotal > 0) countParts.push(mutedTotal + " muted");
    panelCounts.textContent = countParts.join(" · ");

    const prevPanelTop = panelBody ? panelBody.scrollTop : 0;
    const panelRenderedAlertIDs = {};
    const panelRenderOpts = { panelRenderedAlertIDs };
    if (!forceFollowUpRender && isFocusedInFollowUp(runningList)) {
      // Preserve live typing focus inside follow-up textarea.
    } else {
      const runningFrag = document.createDocumentFragment();
      if (runningGroups.length + runningPluginGroups.length > 0) {
        for (const rg of runningGroups) {
          runningFrag.appendChild(renderSessionGroup(rg, now, panelRenderOpts));
        }
        for (const rpg of runningPluginGroups) {
          runningFrag.appendChild(renderPluginSessionGroup(rpg, now));
        }
        runningSection.hidden = false;
      } else {
        runningSection.hidden = true;
      }
      runningList.replaceChildren(runningFrag);
    }

    if (!forceFollowUpRender && isFocusedInFollowUp(doneList)) {
      // Preserve live typing focus inside follow-up textarea.
    } else {
      const doneFrag = document.createDocumentFragment();
      if (doneGroups.length + donePluginGroups.length > 0) {
        for (const dg of doneGroups) {
          doneFrag.appendChild(renderSessionGroup(dg, now, panelRenderOpts));
        }
        for (const dpg of donePluginGroups) {
          doneFrag.appendChild(renderPluginSessionGroup(dpg, now));
        }
        doneSection.hidden = false;
        clearDoneBtn.hidden = false;
      } else {
        doneSection.hidden = true;
        clearDoneBtn.hidden = true;
      }
      doneList.replaceChildren(doneFrag);
    }

    const activeUQs =
      typeof getActiveUserQuestions === "function" ? getActiveUserQuestions() : [];
    if (questionsSection && questionsList) {
      const activeInput = document.activeElement;
      const typingInPanelQuestions =
        activeInput &&
        questionsList.contains(activeInput) &&
        activeInput.tagName === "INPUT";
      if (activeUQs.length > 0) {
        if (!typingInPanelQuestions) {
          const uqFrag = document.createDocumentFragment();
          for (let qi = 0; qi < activeUQs.length; qi++) {
            uqFrag.appendChild(
              renderUserQuestionCard(activeUQs[qi], { context: "panel" })
            );
          }
          questionsList.replaceChildren(uqFrag);
        }
        if (questionsCount) {
          questionsCount.textContent = String(activeUQs.length);
        }
        questionsSection.hidden = false;
      } else {
        questionsList.textContent = "";
        if (questionsCount) questionsCount.textContent = "";
        questionsSection.hidden = true;
      }
    }

    const standaloneWtAlerts = activeWtAlerts.filter(
      (al) => !panelRenderedAlertIDs[al.id]
    );
    if (watchtowerSection && watchtowerList) {
      if (standaloneWtAlerts.length > 0) {
        const wtFrag = document.createDocumentFragment();
        for (let wi = 0; wi < standaloneWtAlerts.length; wi++) {
          wtFrag.appendChild(
            renderWatchtowerAlertCard(standaloneWtAlerts[wi], { context: "panel" })
          );
        }
        watchtowerList.replaceChildren(wtFrag);
        if (watchtowerCount) {
          watchtowerCount.textContent = String(standaloneWtAlerts.length);
        }
        watchtowerSection.hidden = false;
      } else {
        watchtowerList.textContent = "";
        if (watchtowerCount) watchtowerCount.textContent = "";
        watchtowerSection.hidden = true;
      }
    }
    if (panelBody && prevPanelTop > 0) panelBody.scrollTop = prevPanelTop;

    syncPluginsTabTooltip();
    const hasVisibleItems =
      activeUQs.length +
        standaloneWtAlerts.length +
        runningGroups.length +
        doneGroups.length +
        runningPluginGroups.length +
        donePluginGroups.length >
      0;
    const showPluginsUpsell =
      activeTab === "plugins" && isLocalServerMode() && !hasVisibleItems;
    if (pluginsUpsellEl) {
      pluginsUpsellEl.hidden = !showPluginsUpsell;
    }
    emptyEl.textContent =
      activeTab === "muted"
        ? "No muted squad or team runs right now."
        : activeTab === "background"
          ? "No background agents right now. Subagents and background tasks appear here."
          : activeTab === "plugins"
            ? "No plugin activity right now. LastLook, Aegis, Attest, ADR, Stride, SchemaWatch, TestForge, and ShipLog runs appear here."
            : "No active agents right now. Cloud & local runs flash here live.";
    emptyEl.hidden = hasVisibleItems || showPluginsUpsell;
    if (!panel.hidden) {
      syncExpandButtons(panel);
    }
  }

  function renderQuota(now) {
    const q = currentQuota;
    if (!q || typeof q !== "object") {
      if (dockQuota) dockQuota.hidden = true;
      if (quotaBanner) quotaBanner.hidden = true;
      if (railQuota) railQuota.hidden = true;
      return;
    }
    const planName = q.plan_name || "Free";
    const used = Number(q.monthly_runs) || 0;
    const limit = Number(q.monthly_limit) || 0;
    let pct = Number(q.monthly_pct) || 0;
    if (pct < 0) pct = 0;
    if (pct > 100) pct = 100;
    const isFree = (q.plan_id || "free") === "free";
    const limitReached = !!q.limit_reached;
    const nearLimit = !limitReached && !!q.near_limit;
    const state =
      limit === 0
        ? "unlimited"
        : limitReached
          ? "limit"
          : nearLimit
            ? "warn"
            : "ok";

    if (dockQuota) {
      dockQuota.hidden = false;
      dockQuota.setAttribute("data-quota-state", state);
      if (quotaPlan) quotaPlan.textContent = planName;
      if (quotaNums) {
        if (limit === 0) {
          quotaNums.textContent =
            used + (used === 1 ? " run" : " runs") + " · unlimited";
        } else if (limitReached) {
          quotaNums.textContent = used + " / " + limit + " runs · Full";
        } else if (nearLimit) {
          const rem = Math.max(0, limit - used);
          quotaNums.textContent = used + " / " + limit + " · " + rem + " left";
        } else {
          quotaNums.textContent = used + " / " + limit + " runs";
        }
      }
      if (quotaLink) {
        quotaLink.textContent =
          isFree || limitReached || nearLimit ? "Upgrade \u2192" : "Manage";
      }
      if (quotaTrack) {
        quotaTrack.hidden = limit === 0;
      }
      if (quotaFill && limit > 0) {
        quotaFill.style.width = String(pct) + "%";
      }
    }

    if (quotaBanner) {
      if (limitReached && limit > 0) {
        quotaBanner.hidden = false;
        if (quotaBannerTitle) {
          quotaBannerTitle.textContent = q.blocked_label
            ? "Paused: " + q.blocked_label
            : "Monthly run limit reached";
        }
        if (quotaBannerDetail) {
          quotaBannerDetail.textContent =
            used +
            " / " +
            limit +
            " monthly runs used on " +
            planName +
            ". New runs are paused.";
        }
      } else {
        quotaBanner.hidden = true;
      }
    }

    if (railQuota) {
      if (limit > 0 && (limitReached || nearLimit)) {
        railQuota.hidden = false;
        railQuota.setAttribute("data-quota-state", state);
        if (quotaPulseUntil > now) railQuota.classList.add("is-pulse");
        else railQuota.classList.remove("is-pulse");
        const remCount = Math.max(0, limit - used);
        railQuota.textContent = limitReached
          ? "!"
          : remCount <= 9
            ? String(remCount)
            : "!";
        railQuota.title = limitReached
          ? planName +
            " limit reached (" +
            used +
            " / " +
            limit +
            " steps) — click to view or upgrade"
          : planName +
            " quota: " +
            used +
            " / " +
            limit +
            " steps (" +
            remCount +
            " left)";
      } else {
        railQuota.hidden = true;
        railQuota.classList.remove("is-pulse");
      }
    }
  }

  function renderAll(force) {
    if (force) {
      clearPanelPointerHold();
      deferredRenderPending = false;
    } else if (panelPointerDown) {
      deferredRenderPending = true;
      return;
    }
    const now = Date.now();
    renderRail(now);
    syncOpenFlashPopDot(now);
    renderPanel(now);
    renderQuota(now);
    if (!dotPopover.hidden && activeHoverRunID) {
      const hovered = lookupAgent(activeHoverRunID);
      if (hovered) {
        renderDotPopoverContent(hovered);
        syncExpandButtons(dotPopover);
        positionDotPopover(activeAnchorEl);
      } else {
        hideDotPopover(true);
      }
    }
    syncOpenPromptTooltip();
  }

  setInterval(() => {
    const now = Date.now();
    let needsRefresh = false;
    if (quotaPulseUntil > 0 && quotaPulseUntil <= now) {
      quotaPulseUntil = 0;
      needsRefresh = true;
    }
    for (const errKey of Object.keys(sessionActionErrors)) {
      const errObj = sessionActionErrors[errKey];
      if (!errObj || errObj.until <= now) {
        delete sessionActionErrors[errKey];
        needsRefresh = true;
      }
    }
    for (const wtErrKey of Object.keys(watchtowerActionErrors)) {
      const wtErrObj = watchtowerActionErrors[wtErrKey];
      if (!wtErrObj || wtErrObj.until <= now) {
        delete watchtowerActionErrors[wtErrKey];
        needsRefresh = true;
      }
    }
    for (const wtOptKey of Object.keys(optimisticResolvedWatchtower)) {
      const wtOptObj = optimisticResolvedWatchtower[wtOptKey];
      if (!wtOptObj || wtOptObj.until <= now) {
        delete optimisticResolvedWatchtower[wtOptKey];
      }
    }
    for (const uqErrKey of Object.keys(userQuestionErrors)) {
      const uqErrObj = userQuestionErrors[uqErrKey];
      if (!uqErrObj || uqErrObj.until <= now) {
        delete userQuestionErrors[uqErrKey];
        needsRefresh = true;
      }
    }
    for (const uqOptKey of Object.keys(optimisticResolvedQuestions)) {
      const uqOptObj = optimisticResolvedQuestions[uqOptKey];
      if (!uqOptObj || uqOptObj.until <= now) {
        delete optimisticResolvedQuestions[uqOptKey];
      }
    }
    for (const ansKey of Object.keys(answeredUserQuestionIDs)) {
      const ansObj = answeredUserQuestionIDs[ansKey];
      if (!ansObj || ansObj.until <= now) {
        delete answeredUserQuestionIDs[ansKey];
      }
    }
    for (const hoKey of Object.keys(handedOffQuestionRuns)) {
      if (handedOffQuestionRuns[hoKey] <= now) {
        delete handedOffQuestionRuns[hoKey];
      }
    }
    for (let qi = 0; qi < userQuestions.length; qi++) {
      const uq = userQuestions[qi];
      if (!uq || !uq.id || uq.status !== "pending") continue;
      if (!clientExpiredUserQuestionIDs[uq.id] && isUserQuestionExpired(uq, now)) {
        clientExpiredUserQuestionIDs[uq.id] = true;
        const wasAnswered = !!(
          answeredUserQuestionIDs[uq.id] && answeredUserQuestionIDs[uq.id].until > now
        );
        if (!wasAnswered) markQuestionRunHandedOff(uq, now);
        needsRefresh = true;
      }
    }
    for (const id of Object.keys(animByID)) {
      const an = animByID[id];
      if (an.pendingStartPopUntil > 0 && an.pendingStartPopUntil <= now) {
        an.pendingStartPopUntil = 0;
        const pendingAgent = agentsByID[id];
        if (
          pendingAgent &&
          pendingAgent.running &&
          !isAgentQuiet(pendingAgent) &&
          canShowStartPopupForAgent(pendingAgent)
        ) {
          showFlashPop(pendingAgent, "start", pendingAgent.latest_shot || null);
        }
      }
      if (
        (an.flashYellowUntil > 0 && an.flashYellowUntil <= now) ||
        (an.flashBlueUntil > 0 && an.flashBlueUntil <= now) ||
        (an.railDoneUntil > 0 && an.railDoneUntil <= now) ||
        (an.shotBlinkUntil > 0 && an.shotBlinkUntil <= now)
      ) {
        if (an.flashYellowUntil <= now) an.flashYellowUntil = 0;
        if (an.flashBlueUntil <= now) an.flashBlueUntil = 0;
        if (an.railDoneUntil <= now) an.railDoneUntil = 0;
        if (an.shotBlinkUntil <= now) an.shotBlinkUntil = 0;
        needsRefresh = true;
      }
    }
    if (needsRefresh) {
      renderAll();
      syncOpenWatchtowerShotPop();
      syncOpenUserQuestionShotPop();
      return;
    }
    if (runningOrder.length > 0) {
      for (const rID of runningOrder) {
        const ra = agentsByID[rID];
        if (!ra) continue;
        const safeSel = rID.replace(/"/g, "");
        const rAnim = ensureAnim(rID);
        const tickPct = computeLiveProgressPct(ra, rAnim, now);
        const tickDotColor = resolveAgentDotColor(ra, rAnim, now, tickPct);
        const rDotEl = railDots.querySelector(`[data-run-id="${safeSel}"] .agent-dot`);
        if (rDotEl) setDotStyle(rDotEl, tickDotColor, tickPct);
        const tickAgentRowInContainer = (root) => {
          if (!root) return;
          const rowDotEl = root.querySelector(`[data-agent-row="${safeSel}"] .agent-dot`);
          if (rowDotEl) setDotStyle(rowDotEl, tickDotColor, tickPct);
          if (ra.live_start_ms > 0) {
            const el = root.querySelector(`[data-agent-dur="${safeSel}"]`);
            if (el) {
              el.textContent = formatLiveDuration(
                Math.max(ra.duration_ms || 0, now - ra.live_start_ms),
                true
              );
            }
          }
          const tickRound = Math.round(tickPct);
          const fillEl = root.querySelector(`[data-agent-bar-fill="${safeSel}"]`);
          if (fillEl) {
            fillEl.style.width = tickPct.toFixed(1) + "%";
            fillEl.style.setProperty("--bar-color", tickDotColor);
          }
          const trackEl = root.querySelector(`[data-agent-bar-track="${safeSel}"]`);
          if (trackEl) trackEl.setAttribute("aria-valuenow", String(tickRound));
          const pctEl = root.querySelector(`[data-agent-pct="${safeSel}"]`);
          if (pctEl) pctEl.textContent = String(tickRound) + "%";
          const lblEl = root.querySelector(`[data-agent-prog-label="${safeSel}"]`);
          if (lblEl) lblEl.textContent = formatLiveProgressLabel(ra, now);
        };
        if (expanded) tickAgentRowInContainer(panel);
        if (!dotPopover.hidden) tickAgentRowInContainer(dotPopover);
      }
    }
    syncOpenFlashPopDot(now);
    if (
      flashQuestionID &&
      shotPop &&
      !shotPop.hidden &&
      shotPop.getAttribute("data-flash-kind") === "user_question"
    ) {
      syncOpenUserQuestionShotPop();
    }
  }, 450);

  bridge.onPayload((payload) => {
    applyPayload(payload);
  });

  bridge.onSettingsUpdated((incomingPrefs) => {
    let cleanPrefs = incomingPrefs;
    if (incomingPrefs && typeof incomingPrefs === "object") {
      updateDisplayMeta(incomingPrefs);
      if (typeof incomingPrefs.hasLocalShowProgressBar === "boolean") {
        hasLocalShowProgressBar = incomingPrefs.hasLocalShowProgressBar;
      } else if (typeof incomingPrefs.showProgressBar === "boolean") {
        hasLocalShowProgressBar = true;
      }
      if (typeof incomingPrefs.hasLocalAskIn23step === "boolean") {
        hasLocalAskIn23step = incomingPrefs.hasLocalAskIn23step;
      } else if (typeof incomingPrefs.askIn23step === "boolean") {
        hasLocalAskIn23step = true;
      }
      const {
        hasLocalShowProgressBar: _hl,
        hasLocalAskIn23step: _ha,
        workArea: _wa,
        displays: _ds,
        activeDisplayId: _ad,
        ...rest
      } = incomingPrefs;
      cleanPrefs = rest;
    }
    applyPreferencesToDom(cleanPrefs);
    renderAll();
  });

  bridge.onPreviewEffect((kind) => {
    triggerPreviewEffect(kind);
  });

  bridge.onConnectionState((info) => {
    if (!info) return;
    updateDisplayMeta(info);
    let shouldRender = applyConnectionMeta(info);
    if (typeof info.hostname === "string" && info.hostname.trim()) {
      const nextHost = info.hostname.trim();
      if (nextHost !== localHostname) {
        localHostname = nextHost;
        shouldRender = true;
      }
    }
    if (shouldRender) {
      renderAll();
    }
    if ("staleServer" in info) {
      applyStaleServerBanner(info.staleServer);
    }
    if (info.state === "live") {
      livePip.removeAttribute("data-state");
      statusBanner.hidden = true;
      railWarn.hidden = true;
    } else {
      livePip.setAttribute("data-state", info.state || "reconnecting");
      if (
        info.state === "needs_token" ||
        info.state === "unauthorized" ||
        info.state === "error"
      ) {
        statusText.textContent = info.detail || "API configuration needed";
        statusBanner.hidden = false;
        railWarn.hidden = false;
      } else {
        statusBanner.hidden = true;
        railWarn.hidden = true;
      }
    }
  });

  bridge.onToggleExpand(() => setExpanded(!expanded));

  applyDockPositionToDom();

  bridge.getSettings().then((snap) => {
    applyConnectionMeta(snap);
    updateDisplayMeta(snap);
    if (snap && typeof snap.hostname === "string" && snap.hostname.trim()) {
      localHostname = snap.hostname.trim();
    }
    if (snap && typeof snap.hasLocalShowProgressBar === "boolean") {
      hasLocalShowProgressBar = snap.hasLocalShowProgressBar;
    }
    if (snap && snap.preferences) {
      applyPreferencesToDom(snap.preferences);
    }
    if (snap && "staleServer" in snap) {
      applyStaleServerBanner(snap.staleServer);
    }
    renderAll();
  });

  window.__desktopOverlay = {
    expand: () => setExpanded(true),
    collapse: () => setExpanded(false),
    getTab: () => activeTab,
    setTab: (tab) => setActiveTab(tab),
    isLocalMode: () => isLocalServerMode(),
    isSessionExpanded: (sessionKey, tab) => isSessionExpanded(sessionKey, tab),
    setSessionExpanded: (sessionKey, on, tab) =>
      setSessionExpandedState(sessionKey, on, tab),
    toggleSession: (sessionKey, tab) =>
      toggleSessionExpandedState(sessionKey, tab),
    getQuota: () => (currentQuota ? { ...currentQuota } : null),
    getPlugins: () => {
      const out = [];
      for (const id of pluginsRunningOrder) {
        if (pluginsRunningByID[id]) out.push({ ...pluginsRunningByID[id] });
      }
      for (const id of pluginsDoneOrder) {
        if (pluginsDoneByID[id]) out.push({ ...pluginsDoneByID[id] });
      }
      return out;
    },
    getWatchtowerAlerts: () => watchtowerAlerts.map((a) => ({ ...a })),
    getPrefs: () => ({ ...prefs }),
    getNotifPreset: () => detectNotificationPreset(prefs),
    isNotifDrawerOpen: () => notifDrawerOpen,
    setNotifDrawerOpen: (open) => setNotifDrawerOpen(open),
    hoverDot: (runID) => {
      const btn = railDots.querySelector(
        `[data-run-id="${String(runID).replace(/"/g, "")}"]`
      );
      acknowledgeDotBlink(runID);
      showDotPopover(runID, btn);
    },
  };
})();
