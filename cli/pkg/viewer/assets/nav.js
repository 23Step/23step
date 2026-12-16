(function () {
  function syncNavFade(navEl) {
    if (!navEl) return;
    var overflow = navEl.scrollWidth > navEl.clientWidth + 2;
    if (!overflow) {
      navEl.removeAttribute("data-fade-left");
      navEl.removeAttribute("data-fade-right");
      return;
    }
    if (navEl.scrollLeft > 4) navEl.setAttribute("data-fade-left", "true");
    else navEl.removeAttribute("data-fade-left");
    if (navEl.scrollLeft + navEl.clientWidth < navEl.scrollWidth - 4) navEl.setAttribute("data-fade-right", "true");
    else navEl.removeAttribute("data-fade-right");
  }
  function scrollCurrentNav(navEl) {
    if (!navEl) return;
    var cur = navEl.querySelector('a[aria-current="page"]');
    if (cur && navEl.scrollWidth > navEl.clientWidth + 2) {
      var relLeft = cur.offsetLeft - navEl.offsetLeft;
      var target = relLeft - Math.max(20, (navEl.clientWidth - cur.offsetWidth) / 2);
      navEl.scrollLeft = Math.max(0, Math.min(navEl.scrollWidth - navEl.clientWidth, target));
    }
    syncNavFade(navEl);
  }
  function bindNavFade(navEl) {
    if (!navEl) return;
    if (!navEl.__step23FadeBound) {
      navEl.__step23FadeBound = true;
      navEl.addEventListener("scroll", function () { syncNavFade(navEl); }, { passive: true });
    }
    syncNavFade(navEl);
  }
  window.__step23SyncNavFade = function (navEl, centerActive) {
    var el = navEl || document.querySelector(".topbar .site-nav");
    if (!el) return;
    bindNavFade(el);
    if (centerActive) scrollCurrentNav(el);
  };
  var initNav = document.querySelector(".topbar .site-nav");
  if (initNav) {
    bindNavFade(initNav);
    scrollCurrentNav(initNav);
    window.addEventListener("resize", function () {
      var el = document.querySelector(".topbar .site-nav");
      if (el) syncNavFade(el);
    }, { passive: true });
  }
})();

(function () {
  if (typeof document === "undefined" || window.__step23PluginTipReady) return;
  window.__step23PluginTipReady = true;

  var tipEl = null;
  var activeAnchor = null;
  var lastTipText = "";

  function ensureTipEl() {
    if (tipEl && tipEl.isConnected) return tipEl;
    if (!document.body) return null;
    tipEl = document.getElementById("plugin-btn-tooltip");
    if (!tipEl) {
      tipEl = document.createElement("div");
      tipEl.id = "plugin-btn-tooltip";
      tipEl.className = "plugin-btn-tooltip";
      tipEl.setAttribute("data-plugin-tooltip", "");
      tipEl.setAttribute("role", "tooltip");
      tipEl.hidden = true;
      document.body.appendChild(tipEl);
    }
    return tipEl;
  }

  function renderTipContent(el, text, isMono) {
    var cacheKey = (isMono ? "1|" : "0|") + text;
    if (lastTipText === cacheKey && el.childNodes.length > 0) return;
    lastTipText = cacheKey;
    el.classList.toggle("is-copy-tip", !!isMono);
    while (el.firstChild) el.removeChild(el.firstChild);
    var sepIdx = text.indexOf(" \u2014 ");
    if (sepIdx > 0) {
      var head = document.createElement("strong");
      head.className = "plugin-tip-head";
      head.textContent = text.slice(0, sepIdx);
      if (isMono) {
        var cmd = document.createElement("code");
        cmd.className = "plugin-tip-cmd";
        cmd.textContent = text.slice(sepIdx + 3);
        el.appendChild(head);
        el.appendChild(cmd);
      } else {
        var sep = document.createElement("span");
        sep.className = "plugin-tip-sep";
        sep.textContent = " \u2014 ";
        var body = document.createElement("span");
        body.className = "plugin-tip-body";
        body.textContent = text.slice(sepIdx + 3);
        el.appendChild(head);
        el.appendChild(sep);
        el.appendChild(body);
      }
    } else {
      el.textContent = text;
    }
  }

  function restoreAnchorTitle(anchor) {
    if (!anchor) return;
    if (anchor.getAttribute("aria-describedby") === "plugin-btn-tooltip") {
      anchor.removeAttribute("aria-describedby");
    }
    var saved = anchor.getAttribute("data-saved-title");
    if (saved !== null) {
      if (!anchor.hasAttribute("title")) {
        anchor.setAttribute("title", saved);
      }
      anchor.removeAttribute("data-saved-title");
    }
  }

  function positionTip(anchor) {
    if (!tipEl || tipEl.hidden || !anchor || !anchor.isConnected) {
      hideTip();
      return;
    }
    var rect = anchor.getBoundingClientRect();
    if (rect.width === 0 && rect.height === 0) {
      hideTip();
      return;
    }
    var vw = window.innerWidth || document.documentElement.clientWidth || 360;
    var vh = window.innerHeight || document.documentElement.clientHeight || 600;
    var margin = 8;
    tipEl.style.left = margin + "px";
    tipEl.style.top = margin + "px";
    var w = tipEl.offsetWidth || 220;
    var h = tipEl.offsetHeight || 40;
    var left = Math.round(rect.left + (rect.width - w) / 2);
    if (left + w > vw - margin) left = Math.max(margin, vw - w - margin);
    if (left < margin) left = margin;
    var gap = 7;
    var aboveTop = Math.round(rect.top - h - gap);
    var belowTop = Math.round(rect.bottom + gap);
    var top = aboveTop >= margin ? aboveTop : belowTop;
    if (top + h > vh - margin && aboveTop >= 0) {
      top = Math.max(margin, aboveTop);
    }
    tipEl.style.left = left + "px";
    tipEl.style.top = top + "px";
  }

  function showTipFor(anchor) {
    if (!anchor || !anchor.isConnected || anchor.hidden) {
      hideTip();
      return;
    }
    var text = String(anchor.getAttribute("data-plugin-tip") || "").trim();
    if (!text) {
      hideTip();
      return;
    }
    var el = ensureTipEl();
    if (!el) return;
    if (activeAnchor && activeAnchor !== anchor) {
      restoreAnchorTitle(activeAnchor);
    }
    activeAnchor = anchor;
    if (anchor.hasAttribute("title")) {
      anchor.setAttribute("data-saved-title", anchor.getAttribute("title") || "");
      anchor.removeAttribute("title");
    }
    anchor.setAttribute("aria-describedby", "plugin-btn-tooltip");
    renderTipContent(el, text, anchor.getAttribute("data-tip-mono") === "1");
    el.hidden = false;
    positionTip(anchor);
  }

  function hideTip() {
    if (activeAnchor) {
      restoreAnchorTitle(activeAnchor);
      activeAnchor = null;
    }
    if (tipEl) {
      tipEl.hidden = true;
    }
  }

  function findTipAnchor(target) {
    if (!target || typeof target.closest !== "function") return null;
    return target.closest("[data-plugin-tip]");
  }

  document.addEventListener("mouseover", function (ev) {
    var anchor = findTipAnchor(ev.target);
    if (!anchor) {
      if (activeAnchor) hideTip();
      return;
    }
    showTipFor(anchor);
  });

  document.addEventListener("mouseout", function (ev) {
    if (!activeAnchor) return;
    var rel = ev.relatedTarget;
    if (rel && activeAnchor.contains(rel)) return;
    var nextAnchor = findTipAnchor(rel);
    if (nextAnchor) {
      showTipFor(nextAnchor);
      return;
    }
    hideTip();
  });

  document.addEventListener("focusin", function (ev) {
    var anchor = findTipAnchor(ev.target);
    if (anchor) showTipFor(anchor);
  });

  document.addEventListener("focusout", function (ev) {
    if (!activeAnchor) return;
    if (ev.relatedTarget && activeAnchor.contains(ev.relatedTarget)) return;
    hideTip();
  });

  document.addEventListener("pointerdown", function () {
    if (activeAnchor) hideTip();
  }, { passive: true });

  document.addEventListener("keydown", function (ev) {
    if (ev.key === "Escape" && activeAnchor) hideTip();
  });

  window.addEventListener("scroll", function () {
    if (!activeAnchor) return;
    if (!activeAnchor.isConnected) {
      hideTip();
      return;
    }
    positionTip(activeAnchor);
  }, { capture: true, passive: true });

  window.addEventListener("resize", function () {
    if (activeAnchor) positionTip(activeAnchor);
  }, { passive: true });

  window.addEventListener("step23:live", function () {
    if (!activeAnchor) return;
    if (!activeAnchor.isConnected || activeAnchor.hidden) {
      hideTip();
      return;
    }
    showTipFor(activeAnchor);
  });
})();


(function () {
  var STORAGE_OVERLAY_OFF = "step23_web_overlay_off_v1";
  var STORAGE_UI_PREFS = "step23_web_ui_prefs_v1";
  var STORAGE_LOCAL_HOST = "step23_web_local_host_v1";
  var STORAGE_EXPANDED = "step23_dock_expanded_v1";
  var STORAGE_DONE = "step23_done_agents_v1";
  var STORAGE_DONE_PLUGINS = "step23_done_plugins_v1";
  var STORAGE_EXPANDED_SESSIONS = "step23_expanded_sessions_v1";
  var STORAGE_WAITING_ACK = "step23_waiting_flash_acked_v1";

  var MIN_PANEL_WIDTH = 320;
  var MAX_PANEL_WIDTH = 640;
  var DEFAULT_PANEL_WIDTH = 400;

  var DEFAULT_UI_PREFS = {
    showLogo: true,
    showProgressBar: false,
    askIn23step: false,
    askIn23stepTimeoutSec: 60,
    commitReady: false,
    autoLaunchCommitActions: false,
    panelWidthPx: DEFAULT_PANEL_WIDTH,
    dockEdge: "right",
    dockOffsetPct: 50,
    dockLocked: false,
    notifyPrivate: true,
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
    donePopupSec: 12.0
  };

  var NOTIFICATION_PRESETS = {
    all: {
      shotPopupEnabled: true,
      startPopupsEnabled: true,
      questionPopupsEnabled: true,
      donePopupsEnabled: true,
      screenshotPopupsEnabled: true,
      startFlashEnabled: true,
      questionFlashEnabled: true,
      doneFlashEnabled: true,
      shotBlinkEnabled: true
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
      shotBlinkEnabled: true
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
      shotBlinkEnabled: false
    }
  };

  function detectNotificationPreset(p) {
    var src = p || DEFAULT_UI_PREFS;
    var popMaster = src.shotPopupEnabled !== false;
    var sp = popMaster && src.startPopupsEnabled === true;
    var qp = popMaster && src.questionPopupsEnabled !== false;
    var dp = popMaster && src.donePopupsEnabled === true;
    var shp = popMaster && src.screenshotPopupsEnabled !== false;
    var sf = src.startFlashEnabled !== false;
    var qf = src.questionFlashEnabled !== false;
    var df = src.doneFlashEnabled !== false;
    var shf = src.shotBlinkEnabled !== false;
    if (!sp && !qp && !dp && !shp && !sf && !qf && !df && !shf) return "quiet";
    if (sp && qp && dp && shp && sf && qf && df && shf) return "all";
    if (!sp && qp && !dp && shp && !sf && qf && !df && shf) return "question_shot";
    return "custom";
  }

  function formatNotificationSummary(p) {
    var src = p || DEFAULT_UI_PREFS;
    var preset = detectNotificationPreset(src);
    if (preset === "all") return "All";
    if (preset === "question_shot") return "Questions & Screenshots";
    if (preset === "quiet") return "Quiet";
    var popMaster = src.shotPopupEnabled !== false;
    var sp = popMaster && src.startPopupsEnabled === true;
    var qp = popMaster && src.questionPopupsEnabled !== false;
    var dp = popMaster && src.donePopupsEnabled === true;
    var shp = popMaster && src.screenshotPopupsEnabled !== false;
    var sf = src.startFlashEnabled !== false;
    var qf = src.questionFlashEnabled !== false;
    var df = src.doneFlashEnabled !== false;
    var shf = src.shotBlinkEnabled !== false;
    if (!sp && qp && !dp && shp && sf && qf && df && shf) return "Default";
    var anyPop = sp || qp || dp || shp;
    var anyFlash = sf || qf || df || shf;
    if (!anyPop && anyFlash) return "Blinks only";
    if (anyPop && !anyFlash) return "Popups only";
    var active = [];
    if (sp || sf) active.push("Start");
    if (qp || qf) active.push("Questions");
    if (dp || df) active.push("Done");
    if (shp || shf) active.push("Shots");
    return active.length > 0 ? active.join(", ") : "Quiet";
  }

  var hasLocalShowProgressBar = false;
  var lastServerShowProgressBar = null;
  var localShowProgressMutatedUntil = 0;
  var localAskIn23stepMutatedUntil = 0;

  function persistLocalUIPrefs() {
    try {
      var doc = sanitizeUIPrefs(prefs);
      if (hasLocalShowProgressBar) {
        doc.showProgressBarExplicit = true;
      }
      localStorage.setItem(STORAGE_UI_PREFS, JSON.stringify(doc));
    } catch (e) {}
  }

  function clampNum(val, min, max, fallback) {
    var n = Number(val);
    if (!isFinite(n)) return fallback;
    return Math.min(max, Math.max(min, n));
  }

  function sanitizeDockEdge(raw) {
    var s = String(raw || "").trim().toLowerCase();
    return (s === "left" || s === "top" || s === "bottom") ? s : "right";
  }

  function computeDockDragPlacement(relX, relY, currentEdge) {
    var edgeNow = sanitizeDockEdge(currentEdge);
    var x = Math.min(1, Math.max(0, isFinite(Number(relX)) ? Number(relX) : 1));
    var y = Math.min(1, Math.max(0, isFinite(Number(relY)) ? Number(relY) : 0.5));
    var distByEdge = {
      left: x,
      right: 1 - x,
      top: y,
      bottom: 1 - y
    };
    var dockEdge = edgeNow;
    if (distByEdge[edgeNow] > 0.14) {
      var bestEdge = edgeNow;
      var bestDist = Infinity;
      var cands = ["right", "left", "top", "bottom"];
      for (var i = 0; i < cands.length; i++) {
        if (distByEdge[cands[i]] < bestDist) {
          bestDist = distByEdge[cands[i]];
          bestEdge = cands[i];
        }
      }
      dockEdge = bestEdge;
    }
    var rawPct = (dockEdge === "top" || dockEdge === "bottom") ? (x * 100) : (y * 100);
    return {
      dockEdge: dockEdge,
      dockOffsetPct: Math.round(clampNum(rawPct, 0, 100, 50) * 10) / 10
    };
  }

  function sanitizeUIPrefs(raw) {
    var src = (raw && typeof raw === "object") ? raw : {};
    return {
      showLogo: typeof src.showLogo === "boolean" ? src.showLogo : DEFAULT_UI_PREFS.showLogo,
      showProgressBar: typeof src.showProgressBar === "boolean" ? src.showProgressBar : DEFAULT_UI_PREFS.showProgressBar,
      askIn23step: typeof src.askIn23step === "boolean" ? src.askIn23step : DEFAULT_UI_PREFS.askIn23step,
      askIn23stepTimeoutSec: Math.round(clampNum(src.askIn23stepTimeoutSec, 15, 240, DEFAULT_UI_PREFS.askIn23stepTimeoutSec)),
      commitReady: typeof src.commitReady === "boolean" ? src.commitReady : DEFAULT_UI_PREFS.commitReady,
      autoLaunchCommitActions: typeof src.autoLaunchCommitActions === "boolean" ? src.autoLaunchCommitActions : DEFAULT_UI_PREFS.autoLaunchCommitActions,
      panelWidthPx: Math.round(clampNum(src.panelWidthPx, MIN_PANEL_WIDTH, MAX_PANEL_WIDTH, DEFAULT_UI_PREFS.panelWidthPx)),
      dockEdge: sanitizeDockEdge(src.dockEdge),
      dockOffsetPct: Math.round(clampNum(src.dockOffsetPct, 0, 100, DEFAULT_UI_PREFS.dockOffsetPct) * 10) / 10,
      dockLocked: typeof src.dockLocked === "boolean" ? src.dockLocked : DEFAULT_UI_PREFS.dockLocked,
      notifyPrivate: typeof src.notifyPrivate === "boolean" ? src.notifyPrivate : DEFAULT_UI_PREFS.notifyPrivate,
      stagePulseEnabled: typeof src.stagePulseEnabled === "boolean" ? src.stagePulseEnabled : DEFAULT_UI_PREFS.stagePulseEnabled,
      stagePulseDurationSec: Math.round(clampNum(src.stagePulseDurationSec, 0.6, 6.0, DEFAULT_UI_PREFS.stagePulseDurationSec) * 10) / 10,
      blurRadiusPx: Math.round(clampNum(src.blurRadiusPx, 0, 16, DEFAULT_UI_PREFS.blurRadiusPx)),
      startFlashEnabled: typeof src.startFlashEnabled === "boolean" ? src.startFlashEnabled : DEFAULT_UI_PREFS.startFlashEnabled,
      questionFlashEnabled: typeof src.questionFlashEnabled === "boolean" ? src.questionFlashEnabled : DEFAULT_UI_PREFS.questionFlashEnabled,
      questionSurfaceFlashEnabled: typeof src.questionSurfaceFlashEnabled === "boolean" ? src.questionSurfaceFlashEnabled : DEFAULT_UI_PREFS.questionSurfaceFlashEnabled,
      doneFlashEnabled: typeof src.doneFlashEnabled === "boolean" ? src.doneFlashEnabled : DEFAULT_UI_PREFS.doneFlashEnabled,
      flashCount: Math.round(clampNum(src.flashCount, 1, 8, DEFAULT_UI_PREFS.flashCount)),
      flashSpeedMs: Math.round(clampNum(src.flashSpeedMs, 200, 1200, DEFAULT_UI_PREFS.flashSpeedMs)),
      shotBlinkEnabled: typeof src.shotBlinkEnabled === "boolean" ? src.shotBlinkEnabled : DEFAULT_UI_PREFS.shotBlinkEnabled,
      shotPopupEnabled: typeof src.shotPopupEnabled === "boolean" ? src.shotPopupEnabled : DEFAULT_UI_PREFS.shotPopupEnabled,
      startPopupsEnabled: typeof src.startPopupsEnabled === "boolean" ? src.startPopupsEnabled : DEFAULT_UI_PREFS.startPopupsEnabled,
      questionPopupsEnabled: typeof src.questionPopupsEnabled === "boolean" ? src.questionPopupsEnabled : DEFAULT_UI_PREFS.questionPopupsEnabled,
      donePopupsEnabled: typeof src.donePopupsEnabled === "boolean" ? src.donePopupsEnabled : DEFAULT_UI_PREFS.donePopupsEnabled,
      screenshotPopupsEnabled: typeof src.screenshotPopupsEnabled === "boolean" ? src.screenshotPopupsEnabled : DEFAULT_UI_PREFS.screenshotPopupsEnabled,
      backgroundShotPopupEnabled: typeof src.backgroundShotPopupEnabled === "boolean" ? src.backgroundShotPopupEnabled : DEFAULT_UI_PREFS.backgroundShotPopupEnabled,
      shotPopupSec: Math.round(clampNum(src.shotPopupSec, 1.5, 12.0, DEFAULT_UI_PREFS.shotPopupSec) * 10) / 10,
      donePopupSec: Math.round(clampNum(src.donePopupSec, 2.0, 60.0, DEFAULT_UI_PREFS.donePopupSec) * 10) / 10
    };
  }

  function loadStoredUIPrefs() {
    try {
      var raw = localStorage.getItem(STORAGE_UI_PREFS);
      if (raw) {
        var parsedLocal = JSON.parse(raw);
        if (parsedLocal && typeof parsedLocal === "object") {
          if (typeof parsedLocal.showProgressBarExplicit === "boolean") {
            hasLocalShowProgressBar = parsedLocal.showProgressBarExplicit;
          } else if (parsedLocal.showProgressBar === true) {
            hasLocalShowProgressBar = true;
          }
        }
        return sanitizeUIPrefs(parsedLocal);
      }
    } catch (e) {}
    var serverCard = typeof document !== "undefined" ? document.getElementById("live-overlay-settings") : null;
    var serverRaw = serverCard ? serverCard.getAttribute("data-server-ui-prefs") : "";
    if (serverRaw) {
      try {
        var parsedServer = JSON.parse(serverRaw);
        if (parsedServer && parsedServer.showProgressBar === true) {
          hasLocalShowProgressBar = true;
        }
        var parsed = sanitizeUIPrefs(parsedServer);
        var toStore = sanitizeUIPrefs(parsed);
        if (hasLocalShowProgressBar) toStore.showProgressBarExplicit = true;
        localStorage.setItem(STORAGE_UI_PREFS, JSON.stringify(toStore));
        return parsed;
      } catch (e) {}
    }
    return sanitizeUIPrefs(DEFAULT_UI_PREFS);
  }

  function isOverlayEnabled() {
    try {
      return localStorage.getItem(STORAGE_OVERLAY_OFF) !== "1";
    } catch (e) {
      return true;
    }
  }

  // Shared active-tab live snapshot bus used by BOTH the Web UI Overlay and the Step Viewer (/s/...).
  // Browser tabs never hold open SSE EventSource connections and only poll while visible/active.
  var streamSubs = [];
  var lastLivePayload = null;
  var lastSnapshotFP = "";
  var streamPollTimer = null;
  var streamAbort = null;
  var streamInflight = false;
  var streamConnected = false;
  var streamUnauthed = false;
  var hasRunningInSnap = false;
  var lastUserActAt = Date.now();
  var lastLiveFetchDoneAt = 0;
  var onStreamStateChange = null;

  function isBrowserTabActive() {
    return typeof document !== "undefined" && document.visibilityState !== "hidden";
  }

  function computeLivePayloadFP(body) {
    if (!body || typeof body !== "object") return "";
    var q = body.quota || {};
    var parts = [
      String(!!body.notify_squads),
      String(!!body.notify_teams),
      String(!!body.notify_background),
      String(!!body.notify_plugins),
      typeof body.show_progress_bar === "boolean" ? String(body.show_progress_bar) : "",
      typeof body.ask_in_23step === "boolean" ? String(body.ask_in_23step) : "",
      typeof body.ask_in_23step_timeout_sec === "number" ? String(body.ask_in_23step_timeout_sec) : "",
      body.local_hostname || "",
      [q.plan_id || "", q.monthly_runs || 0, q.monthly_limit || 0, q.blocked_at || "", q.blocked_label || ""].join(":")
    ];
    var ags = Array.isArray(body.agents) ? body.agents : [];
    for (var i = 0; i < ags.length; i++) {
      var a = ags[i];
      if (!a) continue;
      var shotSeq = (a.latest_shot && a.latest_shot.seq) ? a.latest_shot.seq : 0;
      parts.push([
        a.run_id || "", a.share_id || "", a.session_id || "", a.session_title || "",
        a.previous_run_id || "", a.visibility || "", a.is_mine ? 1 : 0, a.hostname || "",
        a.is_background ? 1 : 0, a.background_kind || "",
        a.finalized ? 1 : 0, a.running ? 1 : 0,
        a.status || "", a.stage || "", a.progress || 0,
        a.progress_source || "", a.plan_done || 0, a.plan_total || 0, a.progress_label || "",
        a.total_tokens || 0, a.frame_count || 0, a.event_count || 0, a.command_count || 0, a.error_count || 0,
        shotSeq, a.activity || "", a.activity_full || "", a.waiting_event_id || "", a.label || "", a.prompt || "", a.lastlook_status || "", a.lastlook_verdict || "",
        a.harness_id || "", a.harness_url || "", a.harness_web_url || "", a.harness_cli || "",
        a.commit_ready ? 1 : 0, a.commit_branch || ""
      ].join("|"));
    }
    var pls = Array.isArray(body.plugins) ? body.plugins : [];
    for (var pi = 0; pi < pls.length; pi++) {
      var p = pls[pi];
      if (!p) continue;
      parts.push(["P", p.id || "", p.plugin_id || "", p.session_id || "", p.status || "", p.score || 0, p.verdict || "", p.summary || "", p.updated_unix_ms || 0].join("|"));
    }
    var cts = Array.isArray(body.lastlooks) ? body.lastlooks : [];
    for (var ci = 0; ci < cts.length; ci++) {
      var c = cts[ci];
      if (!c) continue;
      parts.push(["C", c.session_id || "", c.status || "", c.verdict || "", c.updated_unix_ms || 0].join("|"));
    }
    var uqs = Array.isArray(body.user_questions) ? body.user_questions : [];
    for (var ui = 0; ui < uqs.length; ui++) {
      var uq = uqs[ui];
      if (!uq) continue;
      parts.push(["Q", uq.id || "", uq.status || "", uq.run_id || "", uq.created_unix || 0, uq.expires_unix || 0].join("|"));
    }
    return parts.join("\n");
  }

  function nextLivePollDelayMs() {
    if (hasRunningInSnap) return 1500;
    if (Date.now() - lastUserActAt < 20000) return 3500;
    return 8000;
  }

  function clearStreamTimerAndAbort() {
    if (streamPollTimer) {
      clearTimeout(streamPollTimer);
      streamPollTimer = null;
    }
    if (streamAbort) {
      try { streamAbort.abort(); } catch (e) {}
      streamAbort = null;
    }
    streamInflight = false;
  }

  function notifyStreamSubs(payload) {
    lastLivePayload = payload;
    for (var i = 0; i < streamSubs.length; i++) {
      try { streamSubs[i](payload); } catch (e) {}
    }
    try {
      window.dispatchEvent(new CustomEvent("step23:live", {detail: payload}));
    } catch (e) {}
  }

  function scheduleNextLivePoll(delayMs) {
    if (streamPollTimer) {
      clearTimeout(streamPollTimer);
      streamPollTimer = null;
    }
    if (!streamConnected || streamSubs.length === 0 || streamUnauthed || !isBrowserTabActive()) {
      return;
    }
    streamPollTimer = setTimeout(function () {
      streamPollTimer = null;
      fetchSharedSnapshotOnce(false);
    }, delayMs);
  }

  function fetchSharedSnapshotOnce(forceDeliver) {
    if (!streamConnected || streamSubs.length === 0 || streamUnauthed || !isBrowserTabActive()) {
      return;
    }
    if (streamInflight) return;
    if (!forceDeliver && window.__step23NavInflight) {
      scheduleNextLivePoll(400);
      return;
    }
    streamInflight = true;
    var controller = typeof AbortController === "function" ? new AbortController() : null;
    streamAbort = controller;
    fetch("/app/live/snapshot", {
      credentials: "same-origin",
      cache: "no-store",
      signal: controller ? controller.signal : undefined
    })
      .then(function (r) {
        if (r.status === 401 || r.status === 403) {
          streamUnauthed = true;
          return null;
        }
        if (!r.ok) {
          if (onStreamStateChange) onStreamStateChange("reconnecting");
          return null;
        }
        return r.json();
      })
      .then(function (body) {
        streamInflight = false;
        streamAbort = null;
        lastLiveFetchDoneAt = Date.now();
        if (!streamConnected || streamSubs.length === 0 || !isBrowserTabActive()) {
          return;
        }
        if (body && typeof body === "object") {
          var ags = Array.isArray(body.agents) ? body.agents : [];
          var pls = Array.isArray(body.plugins) ? body.plugins : [];
          var cts = Array.isArray(body.lastlooks) ? body.lastlooks : [];
          var runningAny = false;
          for (var i = 0; i < ags.length; i++) {
            if (ags[i] && ags[i].running) {
              runningAny = true;
              break;
            }
          }
          if (!runningAny) {
            for (var pi = 0; pi < pls.length; pi++) {
              if (pls[pi] && (pls[pi].status === "queued" || pls[pi].status === "processing")) {
                runningAny = true;
                break;
              }
            }
          }
          if (!runningAny) {
            for (var ci = 0; ci < cts.length; ci++) {
              if (cts[ci] && (cts[ci].status === "queued" || cts[ci].status === "processing")) {
                runningAny = true;
                break;
              }
            }
          }
          hasRunningInSnap = runningAny;
          var fp = computeLivePayloadFP(body);
          if (onStreamStateChange) onStreamStateChange("live");
          if (lastSnapshotFP === "") {
            lastSnapshotFP = fp;
            body.reason = body.reason || "snapshot";
            notifyStreamSubs(body);
          } else if (fp !== lastSnapshotFP || forceDeliver) {
            var changed = fp !== lastSnapshotFP;
            lastSnapshotFP = fp;
            if (changed && (!body.reason || body.reason === "snapshot")) {
              body.reason = "run_updated";
            }
            notifyStreamSubs(body);
          }
        }
        if (!streamUnauthed) {
          scheduleNextLivePoll(nextLivePollDelayMs());
        }
      })
      .catch(function (err) {
        streamInflight = false;
        streamAbort = null;
        if (err && err.name === "AbortError") return;
        if (onStreamStateChange) onStreamStateChange("reconnecting");
        if (streamConnected && streamSubs.length > 0 && isBrowserTabActive() && !streamUnauthed) {
          scheduleNextLivePoll(3500);
        }
      });
  }

  function stopSharedStream() {
    streamConnected = false;
    clearStreamTimerAndAbort();
  }

  function ensureSharedStream() {
    if (streamSubs.length === 0) return;
    streamConnected = true;
    streamUnauthed = false;
    if (!isBrowserTabActive()) return;
    if (!streamInflight && !streamPollTimer) {
      fetchSharedSnapshotOnce(false);
    }
  }

  function markTabActiveAndSync(fromFocus) {
    lastUserActAt = Date.now();
    if (!streamConnected || streamSubs.length === 0 || streamUnauthed) return;
    if (!isBrowserTabActive()) {
      clearStreamTimerAndAbort();
      return;
    }
    if (fromFocus && lastLiveFetchDoneAt > 0 && (Date.now() - lastLiveFetchDoneAt) < 1500) {
      return;
    }
    if (streamPollTimer) {
      clearTimeout(streamPollTimer);
      streamPollTimer = null;
    }
    fetchSharedSnapshotOnce(false);
  }

  if (!window.__step23Live) {
    window.__step23Live = {
      subscribe: function (fn) {
        if (typeof fn !== "function") return function () {};
        streamSubs.push(fn);
        if (lastLivePayload) {
          try { fn(lastLivePayload); } catch (e) {}
        }
        ensureSharedStream();
        return function () {
          var idx = streamSubs.indexOf(fn);
          if (idx >= 0) streamSubs.splice(idx, 1);
          if (streamSubs.length === 0) stopSharedStream();
        };
      },
      refresh: function () {
        lastUserActAt = Date.now();
        if (!streamConnected || streamSubs.length === 0 || !isBrowserTabActive()) return;
        if (streamPollTimer) {
          clearTimeout(streamPollTimer);
          streamPollTimer = null;
        }
        fetchSharedSnapshotOnce(true);
      }
    };
    if (typeof document !== "undefined") {
      document.addEventListener("visibilitychange", function () {
        if (!isBrowserTabActive()) {
          clearStreamTimerAndAbort();
        } else {
          markTabActiveAndSync(false);
        }
      });
      document.addEventListener("pointerdown", function () { lastUserActAt = Date.now(); }, {passive: true});
      document.addEventListener("keydown", function () { lastUserActAt = Date.now(); }, {passive: true});
    }
    window.addEventListener("focus", function () { markTabActiveAndSync(true); });
    window.addEventListener("pageshow", function () { markTabActiveAndSync(false); });
    window.addEventListener("pagehide", stopSharedStream);
  }

  function bootLiveDock() {
  if (typeof document === "undefined" || !document.body) return;
  if (document.querySelector("[data-agent-dock]")) return;

  var prefs = loadStoredUIPrefs();

  function flashYellowMs() {
    return prefs.startFlashEnabled ? (prefs.flashCount * prefs.flashSpeedMs + 160) : 0;
  }
  function flashBlueMs() {
    return prefs.doneFlashEnabled ? DONE_RAIL_LINGER_MS : 0;
  }
  function shotBlinkMs() {
    return prefs.shotBlinkEnabled ? 980 : 0;
  }
  function shotPopMs() {
    return Math.max(1500, Math.round((prefs.shotPopupSec || 4.8) * 1000));
  }
  function donePopMs() {
    return Math.max(2000, Math.round((prefs.donePopupSec || 12.0) * 1000));
  }
  function popupDurationMs(kind) {
    return kind === "done" ? donePopMs() : shotPopMs();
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
    var vis = String(item.visibility || "private").toLowerCase();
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

  function safeHref(u) {
    if (typeof u !== "string") return "/app/runs";
    if (/^\/(s|app|runs)\//.test(u)) return u;
    return "/app/runs";
  }

  function appendStepQueryParams(rawHref, params) {
    var base = safeHref(rawHref);
    if (!params || !/^\/(s|app\/runs|app\/steps)\/[^/?#]+/.test(base)) return base;
    try {
      var u = new URL(base, location.origin);
      for (var k in params) {
        if (Object.prototype.hasOwnProperty.call(params, k) && params[k]) {
          u.searchParams.set(k, String(params[k]));
        }
      }
      return u.pathname + (u.search || "") + (u.hash || "");
    } catch (e) {
      return base;
    }
  }

  function hasActiveUserQuestionForRun(runID) {
    if (!runID) return false;
    for (var i = 0; i < userQuestions.length; i++) {
      var q = userQuestions[i];
      if (!isUserQuestionActive(q)) continue;
      if (q.run_id === runID || q.share_id === runID) return true;
    }
    return false;
  }

  function canAnswerAgentIn23step(agent) {
    if (prefs && prefs.askIn23step === true) return true;
    if (!agent) return false;
    return hasActiveUserQuestionForRun(agent.run_id || agent.share_id || "");
  }

  function questionActionLabel(agent) {
    return canAnswerAgentIn23step(agent) ? "Answer \u2192" : "View \u2192";
  }

  function resolveAgentStepHref(agent, forQuestion) {
    var base = safeHref(agent && (agent.run_url || agent.step_url));
    if (!forQuestion || !agent || agent.is_preview) return base;
    var q = { focus: "question" };
    if (agent.waiting_event_id) q.event = String(agent.waiting_event_id);
    return appendStepQueryParams(base, q);
  }

  var ALLOWED_HARNESS_SCHEMES = {
    "cursor:": true,
    "codex:": true,
    "claude:": true,
    "claude-cli:": true,
    "antigravity:": true,
    "antigravity-ide:": true,
    "vscode:": true,
    "vscode-insiders:": true,
    "vscodium:": true,
    "windsurf:": true,
    "zed:": true,
    "grokbot:": true
  };

  function safeHarnessHref(u) {
    if (typeof u !== "string") return "";
    var s = u.trim();
    if (!s || s.length > 2048 || /[\u0000-\u001f\u007f]/.test(s)) return "";
    var parsed;
    try {
      parsed = new URL(s);
    } catch (e) {
      return "";
    }
    var proto = String(parsed.protocol || "").toLowerCase();
    if (ALLOWED_HARNESS_SCHEMES[proto]) return s;
    if (proto === "https:") {
      var host = String(parsed.hostname || "").toLowerCase();
      if (host === "cursor.com" && parsed.pathname.indexOf("/agents/") === 0) return parsed.toString();
      if (host === "claude.ai" && parsed.pathname.indexOf("/code/") === 0) return parsed.toString();
    }
    return "";
  }

  function compactHarnessLabel(label) {
    var s = String(label || "").trim();
    if (!s) return "Harness";
    if (s === "Claude Code") return "Claude";
    if (s === "VS Code Insiders") return "VS Code";
    if (s === "Antigravity IDE") return "Antigravity";
    return s;
  }

  function normalizeHostName(raw) {
    var s = String(raw || "").trim();
    if (!s || s.length > 255 || /[\u0000-\u001f\u007f]/.test(s)) return "";
    return s.toLowerCase().replace(/\.+$/, "").replace(/\.local$/i, "");
  }

  function sanitizeHostDisplay(raw) {
    var s = String(raw || "").trim();
    if (!s || s.length > 255 || /[\u0000-\u001f\u007f]/.test(s)) return "";
    return s;
  }

  function isLoopbackPageHost() {
    try {
      var h = String((window.location && window.location.hostname) || "").trim().toLowerCase().replace(/^\[|\]$/g, "");
      return h === "localhost" || h === "127.0.0.1" || h === "::1";
    } catch (e) {
      return false;
    }
  }

  function loadManualLocalHostname() {
    try {
      return sanitizeHostDisplay(localStorage.getItem(STORAGE_LOCAL_HOST) || "");
    } catch (e) {
      return "";
    }
  }

  var manualLocalHostname = loadManualLocalHostname();
  var detectedLocalHostname = "";
  var liveServerMode = "";
  var knownMineHosts = [];

  function effectiveLocalHostname() {
    return manualLocalHostname || detectedLocalHostname || "";
  }

  function sanitizeCopyCli(raw) {
    var s = String(raw || "").trim();
    if (!s || s.length > 512 || /[\u0000-\u001f\u007f]/.test(s)) return "";
    return s;
  }

  function resolveWebHarnessAction(agent) {
    if (!agent || agent.is_preview) return null;
    var id = String(agent.harness_id || "").trim().toLowerCase();
    var label = String(agent.harness_label || "").trim();
    var webHref = safeHarnessHref(agent.harness_web_url);
    var uriHref = safeHarnessHref(agent.harness_url);
    var cli = sanitizeCopyCli(agent.harness_cli);
    if (!webHref && !uriHref && !cli) return null;

    var displayLabel = label || (id ? (id.charAt(0).toUpperCase() + id.slice(1)) : "Harness");
    var shortLabel = compactHarnessLabel(displayLabel);
    var scope = String(agent.harness_scope || "local").trim().toLowerCase();
    var agentHost = normalizeHostName(agent.hostname);
    var myHost = normalizeHostName(effectiveLocalHostname());
    var remoteHost = scope === "local" && !!agentHost && !!myHost && agentHost !== myHost;

    if (remoteHost) {
      if (!cli) return null;
      return {
        id: id,
        label: displayLabel,
        shortText: shortLabel + " \u29c9",
        buttonText: "Copy " + shortLabel,
        title: "Running on " + agent.hostname + " \u2014 copy resume command: " + cli,
        copyTip: "Copy " + displayLabel + " resume command (on " + agent.hostname + ") \u2014 " + cli,
        mode: "copy",
        href: "",
        newTab: false,
        cli: cli
      };
    }

    if (webHref || uriHref) {
      var useWeb = !!webHref;
      var href = useWeb ? webHref : uriHref;
      var detail = agent.workspace || (scope === "cloud" ? agent.conversation_id : "") || "";
      var title = "Open in " + displayLabel + (detail ? (" \u00b7 " + detail) : "") + (cli ? " (Alt-click to copy CLI)" : "");
      return {
        id: id,
        label: displayLabel,
        shortText: shortLabel + " \u2197",
        buttonText: shortLabel + " \u2197",
        title: title,
        copyTip: cli ? ("Copy " + displayLabel + " resume command \u2014 " + cli) : "",
        mode: "open",
        href: href,
        newTab: useWeb,
        cli: cli
      };
    }

    return {
      id: id,
      label: displayLabel,
      shortText: shortLabel + " \u29c9",
      buttonText: "Copy " + shortLabel,
      title: "Copy resume command for " + displayLabel + ": " + cli,
      copyTip: "Copy " + displayLabel + " resume command \u2014 " + cli,
      mode: "copy",
      href: "",
      newTab: false,
      cli: cli
    };
  }

  function harnessActionSignature(action) {
    if (!action) return "";
    return [action.id, action.mode, action.href, action.cli].join("|");
  }

  function copyHarnessCliText(text) {
    if (!text) return;
    if (navigator.clipboard && typeof navigator.clipboard.writeText === "function") {
      navigator.clipboard.writeText(text).catch(function () {});
      return;
    }
    try {
      var ta = document.createElement("textarea");
      ta.value = text;
      ta.setAttribute("readonly", "");
      ta.style.position = "fixed";
      ta.style.opacity = "0";
      document.body.appendChild(ta);
      ta.select();
      document.execCommand("copy");
      document.body.removeChild(ta);
    } catch (e) {}
  }

  function flashHarnessCopied(el, origText, copiedText) {
    if (!el) return;
    var orig = origText || el.getAttribute("data-orig-label") || el.textContent || "";
    el.setAttribute("data-orig-label", orig);
    el.classList.add("is-copied");
    el.textContent = copiedText || "Copied cmd \u2713";
    if (el._copyTimer) clearTimeout(el._copyTimer);
    el._copyTimer = setTimeout(function () {
      el.classList.remove("is-copied");
      el.textContent = orig;
      el._copyTimer = null;
    }, 1800);
  }

  function applyWebHarnessAnchor(el, action, useButtonText) {
    if (!el) return;
    if (!action) {
      el.hidden = true;
      el.removeAttribute("href");
      el.removeAttribute("target");
      el.removeAttribute("rel");
      el.removeAttribute("data-harness-id");
      el.removeAttribute("data-harness-mode");
      el.removeAttribute("data-harness-cli");
      el.removeAttribute("data-plugin-tip");
      el.removeAttribute("data-tip-mono");
      el.removeAttribute("title");
      el.removeAttribute("aria-label");
      return;
    }
    var txt = useButtonText ? action.buttonText : action.shortText;
    el.setAttribute("data-orig-label", txt);
    if (!el.classList.contains("is-copied")) {
      el.textContent = txt;
    }
    el.title = action.title;
    el.setAttribute("aria-label", action.title);
    el.setAttribute("data-harness-id", action.id || "");
    el.setAttribute("data-harness-mode", action.mode || "open");
    var safeCli = sanitizeCopyCli(action.cli);
    if (safeCli) {
      el.setAttribute("data-harness-cli", safeCli);
    } else {
      el.removeAttribute("data-harness-cli");
    }
    if (action.mode === "copy" && safeCli) {
      el.setAttribute("data-plugin-tip", action.copyTip || action.title);
      el.setAttribute("data-tip-mono", "1");
    } else {
      el.removeAttribute("data-plugin-tip");
      el.removeAttribute("data-tip-mono");
    }
    if (action.mode === "copy") {
      el.href = "#";
      el.removeAttribute("target");
      el.removeAttribute("rel");
    } else {
      el.href = action.href;
      if (action.newTab) {
        el.target = "_blank";
        el.rel = "noopener noreferrer";
      } else {
        el.removeAttribute("target");
        el.removeAttribute("rel");
      }
    }
    el.hidden = false;
  }

  function applyWebHarnessCliCopyBtn(el, action) {
    if (!el) return;
    var cli = action && action.mode === "open" ? sanitizeCopyCli(action.cli) : "";
    if (!cli) {
      el.hidden = true;
      el.removeAttribute("data-harness-cli");
      el.removeAttribute("data-harness-id");
      el.removeAttribute("data-plugin-tip");
      el.removeAttribute("data-tip-mono");
      el.removeAttribute("title");
      el.removeAttribute("aria-label");
      return;
    }
    var tip = action.copyTip || ("Copy " + action.label + " resume command \u2014 " + cli);
    el.setAttribute("data-orig-label", "\u29c9");
    if (!el.classList.contains("is-copied")) {
      el.textContent = "\u29c9";
    }
    el.title = tip;
    el.setAttribute("aria-label", tip);
    el.setAttribute("data-plugin-tip", tip);
    el.setAttribute("data-tip-mono", "1");
    el.setAttribute("data-harness-id", action.id || "");
    el.setAttribute("data-harness-cli", cli);
    el.hidden = false;
  }

  function tryOpenLocalServerHarness(href) {
    if (liveServerMode !== "local" || !isLoopbackPageHost() || typeof fetch !== "function") {
      return false;
    }
    var safe = safeHarnessHref(href);
    if (!safe || safe.indexOf("https://") === 0) return false;
    fetch("/app/live/open-harness", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      credentials: "same-origin",
      body: JSON.stringify({ url: safe })
    }).then(function (r) {
      if (!r || !r.ok) {
        try { window.location.href = safe; } catch (e) {}
      }
    }).catch(function () {
      try { window.location.href = safe; } catch (e) {}
    });
    return true;
  }

  function bindWebHarnessAnchorClick(el, onClick) {
    if (!el) return;
    el.addEventListener("click", function (ev) {
      if (typeof onClick === "function") onClick();
      var cmd = el.getAttribute("data-harness-cli") || "";
      if (el.getAttribute("data-harness-mode") === "copy" || (ev.altKey && cmd)) {
        ev.preventDefault();
        ev.stopPropagation();
        if (cmd) {
          copyHarnessCliText(cmd);
          flashHarnessCopied(el, el.getAttribute("data-orig-label") || "");
        }
        return;
      }
      if (tryOpenLocalServerHarness(el.getAttribute("href") || "")) {
        ev.preventDefault();
        ev.stopPropagation();
      }
    });
  }

  function createWebHarnessControl(action, clsName, onClick, useFullLabel) {
    if (!action) return null;
    var labelTxt = useFullLabel ? (action.buttonText || action.shortText) : action.shortText;
    if (action.mode === "copy") {
      var cli = sanitizeCopyCli(action.cli);
      if (!cli) return null;
      var btn = document.createElement("button");
      btn.type = "button";
      btn.className = clsName;
      btn.setAttribute("data-harness-link", "");
      btn.setAttribute("data-harness-id", action.id || "");
      btn.setAttribute("data-harness-mode", "copy");
      btn.setAttribute("data-harness-cli", cli);
      btn.setAttribute("data-plugin-tip", action.copyTip || action.title);
      btn.setAttribute("data-tip-mono", "1");
      btn.setAttribute("data-orig-label", labelTxt);
      btn.textContent = labelTxt;
      btn.title = action.title;
      btn.setAttribute("aria-label", action.title);
      btn.addEventListener("click", function (ev) {
        if (typeof onClick === "function") onClick();
        ev.preventDefault();
        ev.stopPropagation();
        copyHarnessCliText(cli);
        flashHarnessCopied(btn, labelTxt);
      });
      return btn;
    }
    var a = document.createElement("a");
    a.className = clsName;
    a.setAttribute("data-harness-link", "");
    applyWebHarnessAnchor(a, action, !!useFullLabel);
    a.addEventListener("click", function (ev) {
      if (typeof onClick === "function") onClick();
      ev.stopPropagation();
      if (ev.altKey && action.cli) {
        ev.preventDefault();
        copyHarnessCliText(action.cli);
        flashHarnessCopied(a, a.getAttribute("data-orig-label") || "");
        return;
      }
      if (!action.newTab && tryOpenLocalServerHarness(action.href)) {
        ev.preventDefault();
      }
    });
    return a;
  }

  function createWebHarnessCliCopyBtn(action, onClick) {
    var cli = action && action.mode === "open" ? sanitizeCopyCli(action.cli) : "";
    if (!cli) return null;
    var btn = document.createElement("button");
    btn.type = "button";
    btn.className = "agent-harness-copy-btn";
    applyWebHarnessCliCopyBtn(btn, action);
    btn.addEventListener("click", function (ev) {
      ev.preventDefault();
      ev.stopPropagation();
      if (typeof onClick === "function") onClick();
      copyHarnessCliText(cli);
      flashHarnessCopied(btn, "\u29c9", "\u2713");
    });
    return btn;
  }

  function safeImgSrc(u) {
    if (typeof u !== "string" || !u) return "";
    if (u === "/app/mark.png") return "/app/mark.png";
    if (/^\/(?:s|runs|media|app)\/[A-Za-z0-9._~/?&=%+-]+$/.test(u) && u.indexOf("..") === -1) return u;
    return "";
  }

  function pad2(n) { return n < 10 ? "0" + n : String(n); }
  function formatLiveDuration(ms, running) {
    if (!(ms > 0)) ms = 0;
    if (!running && ms > 0 && ms < 1000) return "<1s";
    var sec = Math.floor(ms / 1000);
    if (sec < 60) return sec + "s";
    if (sec < 3600) return Math.floor(sec / 60) + "m " + pad2(sec % 60) + "s";
    var h = Math.floor(sec / 3600);
    var m = Math.floor((sec % 3600) / 60);
    return running ? (h + "h " + pad2(m) + "m " + pad2(sec % 60) + "s") : (h + "h " + pad2(m) + "m");
  }

  function loadSessionJSON(key, fallback) {
    try {
      var raw = sessionStorage.getItem(key);
      if (!raw) return fallback;
      var parsed = JSON.parse(raw);
      return parsed || fallback;
    } catch (e) {
      return fallback;
    }
  }

  function saveSessionJSON(key, val) {
    try {
      sessionStorage.setItem(key, JSON.stringify(val));
    } catch (e) {}
  }

  var expanded = false;
  try {
    if ((window.innerWidth || 1024) > 640) {
      expanded = sessionStorage.getItem(STORAGE_EXPANDED) === "1";
    }
  } catch (e) {}

  var isCloudPluginsEnabled = !!(window.__step23CloudNav && window.__step23CloudNav.enablePluginsTab);
  var pluginsTabTipText = (window.__step23CloudNav && window.__step23CloudNav.pluginsTabTitle)
    || "Plugins \u2014 Connect 23step Cloud or Self-Host to run automated AI review plugins and PR badges";
  var dockSettingsHref = (window.__step23CloudNav && typeof window.__step23CloudNav.settingsHref === "string")
    ? window.__step23CloudNav.settingsHref
    : "/app/settings#live-overlay-settings";
  var dock = document.createElement("div");
  dock.className = "agent-dock";
  dock.setAttribute("role", "region");
  dock.setAttribute("aria-label", "Live agents");
  dock.setAttribute("data-agent-dock", "1");
  dock.setAttribute("data-expanded", expanded ? "true" : "false");
  dock.setAttribute("data-show-logo", prefs.showLogo ? "true" : "false");
  dock.setAttribute("data-stage-pulse", prefs.stagePulseEnabled ? "true" : "false");
  dock.setAttribute("data-dock-edge", sanitizeDockEdge(prefs.dockEdge));
  dock.setAttribute("data-dock-locked", prefs.dockLocked === true ? "true" : "false");

  dock.innerHTML =
    '<div class="agent-dot-popover" data-dot-popover hidden>' +
      '<ul class="agent-list agent-dot-popover-list" data-pop-session-list></ul>' +
    '</div>' +
    '<div class="agent-prompt-tooltip" id="agent-prompt-tooltip" data-prompt-tooltip role="tooltip" hidden></div>' +
    '<div class="agent-dock-stack" data-dock-stack>' +
      '<div class="agent-shot-pop" data-shot-pop hidden>' +
        '<div class="agent-shot-head">' +
          '<span class="agent-dot" data-shot-dot></span>' +
          '<span class="agent-shot-title" data-shot-title></span>' +
          '<button type="button" class="agent-text-expand-btn" data-shot-title-expand data-expand-btn="shot-title" aria-expanded="false" aria-label="Expand prompt" hidden>' +
            '<svg class="agent-text-expand-icon" viewBox="0 0 16 16" aria-hidden="true"><path d="M4 6.25L8 10.25 12 6.25" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"/></svg>' +
          '</button>' +
          '<button type="button" class="agent-shot-close" data-shot-close aria-label="Dismiss notification">\u00d7</button>' +
        '</div>' +
        '<div class="agent-shot-question" data-shot-question hidden></div>' +
        '<a class="agent-shot-thumb-wrap" data-shot-thumb-link href="/app/runs" hidden>' +
          '<img class="agent-shot-img" data-shot-img alt="" decoding="async">' +
          '<span class="agent-shot-seq" data-shot-seq></span>' +
        '</a>' +
        '<div class="agent-shot-foot">' +
          '<span class="agent-shot-caption" data-shot-caption></span>' +
          '<button type="button" class="agent-text-expand-btn" data-shot-caption-expand data-expand-btn="shot-caption" aria-expanded="false" aria-label="Expand details" hidden>' +
            '<svg class="agent-text-expand-icon" viewBox="0 0 16 16" aria-hidden="true"><path d="M4 6.25L8 10.25 12 6.25" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"/></svg>' +
          '</button>' +
          '<span class="agent-shot-tokens" data-shot-tokens>0 tokens</span>' +
        '</div>' +
        '<div class="agent-pop-actions agent-shot-actions">' +
          '<a class="agent-open-btn agent-shot-open" data-shot-link href="/app/runs">Open run \u2192</a>' +
          '<a class="agent-harness-btn agent-harness-link agent-shot-harness" data-shot-harness hidden></a>' +
          '<button type="button" class="agent-harness-copy-btn" data-shot-harness-cli hidden aria-label="Copy resume command">\u29c9</button>' +
        '</div>' +
      '</div>' +
      '<div class="agent-dock-main">' +
      '<section class="agent-dock-panel" id="agent-dock-panel" data-dock-panel' + (expanded ? '' : ' hidden') + '>' +
        '<div class="agent-panel-resize" data-panel-resize role="separator" aria-orientation="vertical" aria-label="Resize live agents panel" title="Drag to resize width (double-click to reset)"></div>' +
        '<header class="agent-panel-head">' +
          '<div class="agent-panel-title-wrap">' +
            '<img class="agent-brand-mark" src="/app/mark.png" width="20" height="20" alt="">' +
            '<span class="agent-live-pip" data-live-pip></span>' +
            '<h2 class="agent-panel-title">Live Agents</h2>' +
            '<span class="agent-panel-counts" data-panel-counts></span>' +
          '</div>' +
          '<div class="agent-panel-actions">' +
            '<button type="button" class="agent-icon-btn agent-notif-btn" data-notif-toggle aria-expanded="false" aria-controls="agent-notif-drawer" title="Tune live notifications" aria-label="Tune live notifications">' +
              '<svg viewBox="0 0 16 16" width="13" height="13" aria-hidden="true"><path d="M8 2a3.5 3.5 0 0 0-3.5 3.5v2.2c0 .6-.22 1.18-.62 1.63L3 10.3h10l-.88-.97a2.4 2.4 0 0 1-.62-1.63V5.5A3.5 3.5 0 0 0 8 2Zm-1.4 9.6a1.55 1.55 0 0 0 2.8 0" fill="none" stroke="currentColor" stroke-width="1.35" stroke-linecap="round" stroke-linejoin="round"/></svg>' +
            '</button>' +
            (dockSettingsHref ? ('<a class="agent-icon-btn" data-open-settings href="' + dockSettingsHref + '" title="Live widget settings" aria-label="Live widget settings">\u2699</a>') : '') +
            '<button type="button" class="agent-clear-btn" data-dock-disable title="Turn off web overlay (re-enable in Settings)">Turn off</button>' +
            '<button type="button" class="agent-panel-collapse" data-dock-collapse aria-label="Collapse live agents">\u203a</button>' +
          '</div>' +
        '</header>' +
        '<div class="agent-panel-tabs" data-dock-tabs role="tablist" aria-label="Live agent tabs">' +
          '<button type="button" class="agent-tab-btn is-active" role="tab" aria-selected="true" data-dock-tab="live" title="Live \u2014 Foreground user-prompted agent runs"><span>Live</span><span class="agent-tab-count" data-tab-live-count>0</span></button>' +
          '<button type="button" class="agent-tab-btn" role="tab" aria-selected="false" data-dock-tab="background" title="Background \u2014 Subagents, background commands, schedules, and workflows"><span>Background</span><span class="agent-tab-count" data-tab-bg-count>0</span></button>' +
          '<button type="button" class="agent-tab-btn" role="tab" aria-selected="false" data-dock-tab="plugins" title="' + pluginsTabTipText + '" data-plugin-tip="' + pluginsTabTipText + '"><span>Plugins</span><span class="agent-tab-count" data-tab-plugins-count>0</span></button>' +
          ((window.__step23CloudNav && window.__step23CloudNav.enableMutedTab) ? '<button type="button" class="agent-tab-btn" role="tab" aria-selected="false" data-dock-tab="muted" title="Muted \u2014 Shared runs with live notifications muted" hidden><span>Muted</span><span class="agent-tab-count" data-tab-muted-count>0</span></button>' : '') +
        '</div>' +
        '<div class="agent-notif-drawer" id="agent-notif-drawer" data-notif-drawer hidden>' +
          '<div class="agent-notif-head">' +
            '<span class="agent-notif-heading">Notify on</span>' +
            '<span class="agent-notif-summary" data-notif-summary>Default</span>' +
          '</div>' +
          '<div class="agent-notif-presets" role="group" aria-label="Notification presets">' +
            '<button type="button" class="agent-notif-preset" data-notif-preset="all">All</button>' +
            '<button type="button" class="agent-notif-preset" data-notif-preset="question_shot">Questions &amp; Screenshots</button>' +
            '<button type="button" class="agent-notif-preset" data-notif-preset="quiet">Quiet</button>' +
          '</div>' +
          '<div class="agent-notif-stages">' +
            '<label class="agent-notif-stage">' +
              '<span class="agent-notif-stage-label"><span class="agent-notif-dot is-start"></span>Run started</span>' +
              '<input type="checkbox" data-notif-stage="start" checked>' +
            '</label>' +
            '<label class="agent-notif-stage">' +
              '<span class="agent-notif-stage-label"><span class="agent-notif-dot is-question"></span>Ask a question</span>' +
              '<input type="checkbox" data-notif-stage="question" checked>' +
            '</label>' +
            '<label class="agent-notif-stage">' +
              '<span class="agent-notif-stage-label"><span class="agent-notif-dot is-done"></span>Completed</span>' +
              '<input type="checkbox" data-notif-stage="done" checked>' +
            '</label>' +
            '<label class="agent-notif-stage">' +
              '<span class="agent-notif-stage-label"><span class="agent-notif-dot is-shot"></span>Screenshots</span>' +
              '<input type="checkbox" data-notif-stage="shot" checked>' +
            '</label>' +
            '<label class="agent-notif-stage agent-notif-stage-full" title="Also flash the rail, cards, and popups red while waiting (off = blink only the red light)">' +
              '<span class="agent-notif-stage-label"><span class="agent-notif-dot is-question"></span>Flash whole widget red</span>' +
              '<input type="checkbox" data-notif-option="question_surface_flash">' +
            '</label>' +
          '</div>' +
          (dockSettingsHref ? ('<div class="agent-notif-foot"><a class="agent-notif-more" href="' + dockSettingsHref + '">Fine-tune popups &amp; blinks in Settings \u2192</a></div>') : '') +
        '</div>' +
        '<div class="agent-panel-body" data-panel-body>' +
          ((window.__step23CloudNav && window.__step23CloudNav.billingUrl) ? ('<div class="agent-quota-banner" data-quota-banner hidden><div class="agent-quota-banner-copy"><strong data-quota-banner-title>Plan limit reached</strong><span data-quota-banner-detail></span></div><a class="agent-quota-upgrade" data-quota-banner-cta href="' + window.__step23CloudNav.billingUrl + '">Upgrade \u2192</a></div>') : '') +
          '<div class="agent-section agent-questions-section" data-questions-section hidden>' +
            '<div class="agent-section-head">' +
              '<span class="agent-section-label uq-section-label">Questions Waiting</span>' +
              '<span class="uq-section-count" data-questions-count></span>' +
            '</div>' +
            '<div class="uq-stack" data-questions-list></div>' +
          '</div>' +
          '<div class="agent-section" data-running-section hidden>' +
            '<div class="agent-section-label">Running</div>' +
            '<ul class="agent-list" data-running-list></ul>' +
          '</div>' +
          '<div class="agent-section" data-done-section hidden>' +
            '<div class="agent-section-head">' +
              '<span class="agent-section-label">Completed</span>' +
              '<button type="button" class="agent-clear-btn" data-clear-done hidden>Clear</button>' +
            '</div>' +
            '<ul class="agent-list" data-done-list></ul>' +
          '</div>' +
          '<div class="agent-plugins-upsell" data-plugins-upsell hidden>' +
            '<div class="agent-upsell-head">' +
              '<span class="agent-upsell-kicker">Local mode \u00b7 Plugins</span>' +
              '<h3 class="agent-upsell-title">Run AI plugins on every session</h3>' +
              '<p class="agent-upsell-copy">Local mode keeps traces and Watchtower strictly on this machine. Connect 23step Cloud or a Self-Hosted server for AI reviews and PR badges.</p>' +
            '</div>' +
            '<div class="agent-upsell-options">' +
              '<div class="agent-upsell-option is-cloud">' +
                '<div class="agent-upsell-opt-head">' +
                  '<strong>23step Cloud</strong>' +
                  '<span class="agent-upsell-tag">Managed</span>' +
                '</div>' +
                '<p>12 AI plugins (shared credits), org Watchtower, Team Brain &amp; CodeStamp PR badges (Pro+).</p>' +
                '<a class="agent-upsell-btn is-cloud" data-upsell-cloud href="https://23step.com" target="_blank" rel="noopener">Try 23step Cloud \u2192</a>' +
              '</div>' +
              '<div class="agent-upsell-option is-selfhost">' +
                '<div class="agent-upsell-opt-head">' +
                  '<strong>Self-Host</strong>' +
                  '<span class="agent-upsell-tag">AGPL-3.0 \u00b7 Docker &amp; K8s</span>' +
                '</div>' +
                '<p>Docker &amp; K8s server in your VPC with Watchtower org console, unlimited local users, LastLook (BYOK) &amp; optional Enterprise SSO + Badge Relay.</p>' +
                '<a class="agent-upsell-btn is-selfhost" data-upsell-selfhost href="https://open.23step.com/#self-host" target="_blank" rel="noopener">Self-Host Guide \u2192</a>' +
              '</div>' +
            '</div>' +
            '<div class="agent-upsell-foot">' +
              '<span>Compare options?</span>' +
              '<a class="agent-upsell-link" data-upsell-compare href="/app/plugins">Open Plugins \u2192</a>' +
            '</div>' +
          '</div>' +
          '<p class="agent-empty" data-dock-empty>No active agents right now. New runs flash here in real time.</p>' +
        '</div>' +
        ((window.__step23CloudNav && window.__step23CloudNav.billingUrl) ? ('<footer class="agent-quota-bar" data-dock-quota hidden><div class="agent-quota-row"><span class="agent-quota-plan" data-quota-plan></span><span class="agent-quota-nums" data-quota-nums></span><a class="agent-quota-link" data-quota-link href="' + window.__step23CloudNav.billingUrl + '">Upgrade \u2192</a></div><div class="agent-quota-track" data-quota-track><div class="agent-quota-fill" data-quota-fill></div></div></footer>') : '') +
      '</section>' +
      '<div class="agent-dock-rail" data-dock-rail>' +
        '<div class="agent-rail-grip" data-dock-drag title="Drag to move or dock to another edge (double-click to center)" aria-hidden="true"><span></span><span></span><span></span><span></span><span></span><span></span></div>' +
        '<img class="agent-rail-logo" src="/app/mark.png" width="20" height="20" alt="">' +
        '<button type="button" class="agent-dock-arrow" data-dock-toggle aria-expanded="' + (expanded ? 'true' : 'false') + '" aria-controls="agent-dock-panel" aria-label="Toggle live agents" title="Live agents">' +
          '<svg class="agent-arrow-svg" viewBox="0 0 16 16" width="14" height="14" aria-hidden="true">' +
            '<path d="M10.25 3.5L5.75 8l4.5 4.5" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"/>' +
          '</svg>' +
          '<span class="agent-done-count" data-rail-done-count hidden></span>' +
        '</button>' +
        ((window.__step23CloudNav && window.__step23CloudNav.billingUrl) ? '<button type="button" class="agent-rail-quota" data-rail-quota hidden aria-label="Plan quota warning">!</button>' : '') +
        '<div class="agent-rail-dots" data-rail-dots role="group" aria-label="Running agents"></div>' +
      '</div>' +
    '</div>' +
  '</div>';

  document.body.appendChild(dock);

  var shotPop = dock.querySelector("[data-shot-pop]");
  var shotHead = dock.querySelector(".agent-shot-head");
  var shotDot = dock.querySelector("[data-shot-dot]");
  var shotTitle = dock.querySelector("[data-shot-title]");
  var shotTitleExpand = dock.querySelector("[data-shot-title-expand]");
  var shotHarness = dock.querySelector("[data-shot-harness]");
  var shotHarnessCli = dock.querySelector("[data-shot-harness-cli]");
  var shotLink = dock.querySelector("[data-shot-link]");
  var shotClose = dock.querySelector("[data-shot-close]");
  var shotQuestionEl = dock.querySelector("[data-shot-question]");
  var shotActionsEl = dock.querySelector(".agent-shot-actions");
  var shotThumbLink = dock.querySelector("[data-shot-thumb-link]");
  var shotImg = dock.querySelector("[data-shot-img]");
  var shotSeq = dock.querySelector("[data-shot-seq]");
  var shotFoot = dock.querySelector(".agent-shot-foot");
  var shotCaption = dock.querySelector("[data-shot-caption]");
  var shotCaptionExpand = dock.querySelector("[data-shot-caption-expand]");
  var shotTokens = dock.querySelector("[data-shot-tokens]");

  var dotPopover = dock.querySelector("[data-dot-popover]");
  var popSessionList = dock.querySelector("[data-pop-session-list]");

  function isAccurateProgressEnabled() {
    return prefs.showProgressBar === true;
  }
  var promptTooltip = dock.querySelector("[data-prompt-tooltip]");
  bindWebHarnessAnchorClick(shotHarness, function () {
    if (flashRunID) acknowledgeWaitingFlash(flashRunID);
  });
  if (shotHarnessCli) {
    shotHarnessCli.addEventListener("click", function (ev) {
      ev.preventDefault();
      ev.stopPropagation();
      if (flashRunID) acknowledgeWaitingFlash(flashRunID);
      var cmd = shotHarnessCli.getAttribute("data-harness-cli") || "";
      if (cmd) {
        copyHarnessCliText(cmd);
        flashHarnessCopied(shotHarnessCli, "\u29c9", "\u2713");
      }
    });
  }

  var panel = dock.querySelector("[data-dock-panel]");
  var panelResizeHandle = dock.querySelector("[data-panel-resize]");
  if (panelResizeHandle && panel) {
    var resizeActive = false;
    var resizeStartScreenX = 0;
    var resizeStartWidth = DEFAULT_PANEL_WIDTH;
    var resizeCurrentWidth = DEFAULT_PANEL_WIDTH;

    var finishPanelResize = function (commit) {
      if (!resizeActive) return;
      resizeActive = false;
      panel.classList.remove("is-resizing");
      window.removeEventListener("pointermove", onPanelResizeMove);
      window.removeEventListener("pointerup", onPanelResizeEnd);
      window.removeEventListener("pointercancel", onPanelResizeCancel);
      if (commit) {
        updateUIPrefs({ panelWidthPx: resizeCurrentWidth }, true);
      }
    };

    var onPanelResizeMove = function (ev) {
      if (!resizeActive) return;
      var edge = sanitizeDockEdge(prefs.dockEdge);
      var dx = edge === "right" ? (resizeStartScreenX - ev.screenX) : (ev.screenX - resizeStartScreenX);
      var maxAllowed = Math.min(MAX_PANEL_WIDTH, Math.max(MIN_PANEL_WIDTH, (window.innerWidth || 1024) - 54));
      resizeCurrentWidth = Math.round(clampNum(resizeStartWidth + dx, MIN_PANEL_WIDTH, maxAllowed, DEFAULT_PANEL_WIDTH));
      document.documentElement.style.setProperty("--dock-panel-width", resizeCurrentWidth + "px");
      var d = getSettingsDom();
      if (d.panelWidthEl) d.panelWidthEl.value = String(resizeCurrentWidth);
      if (d.valPanelWidth) d.valPanelWidth.textContent = resizeCurrentWidth + "px";
    };

    var onPanelResizeEnd = function () {
      finishPanelResize(true);
    };

    var onPanelResizeCancel = function () {
      finishPanelResize(false);
    };

    panelResizeHandle.addEventListener("pointerdown", function (ev) {
      if (ev.button !== 0) return;
      ev.preventDefault();
      ev.stopPropagation();
      resizeActive = true;
      resizeStartScreenX = ev.screenX;
      resizeStartWidth = Math.round(panel.getBoundingClientRect().width) || prefs.panelWidthPx || DEFAULT_PANEL_WIDTH;
      resizeCurrentWidth = resizeStartWidth;
      panel.classList.add("is-resizing");
      if (panelResizeHandle.setPointerCapture) {
        try { panelResizeHandle.setPointerCapture(ev.pointerId); } catch (e) {}
      }
      window.addEventListener("pointermove", onPanelResizeMove);
      window.addEventListener("pointerup", onPanelResizeEnd);
      window.addEventListener("pointercancel", onPanelResizeCancel);
    });

    panelResizeHandle.addEventListener("dblclick", function (ev) {
      ev.preventDefault();
      ev.stopPropagation();
      updateUIPrefs({ panelWidthPx: DEFAULT_PANEL_WIDTH }, true);
    });
  }
  var panelBody = dock.querySelector("[data-panel-body]");
  var dockTabs = dock.querySelector("[data-dock-tabs]");
  var tabLiveBtn = dock.querySelector('[data-dock-tab="live"]');
  var tabBgBtn = dock.querySelector('[data-dock-tab="background"]');
  var tabPluginsBtn = dock.querySelector('[data-dock-tab="plugins"]');
  var tabMutedBtn = dock.querySelector('[data-dock-tab="muted"]');
  var tabLiveCount = dock.querySelector("[data-tab-live-count]");
  var tabBgCount = dock.querySelector("[data-tab-bg-count]");
  var tabPluginsCount = dock.querySelector("[data-tab-plugins-count]");
  var tabMutedCount = dock.querySelector("[data-tab-muted-count]");
  var livePip = dock.querySelector("[data-live-pip]");
  var panelCounts = dock.querySelector("[data-panel-counts]");
  var notifToggleBtn = dock.querySelector("[data-notif-toggle]");
  var notifDrawer = dock.querySelector("[data-notif-drawer]");
  var notifSummaryEl = dock.querySelector("[data-notif-summary]");
  var notifPresetBtns = Array.prototype.slice.call(dock.querySelectorAll("[data-notif-preset]"));
  var notifStageInputs = Array.prototype.slice.call(dock.querySelectorAll("[data-notif-stage]"));
  var notifSurfaceFlashInput = dock.querySelector('[data-notif-option="question_surface_flash"]');
  var notifDrawerOpen = false;
  var disableBtn = dock.querySelector("[data-dock-disable]");
  var collapseBtn = dock.querySelector("[data-dock-collapse]");
  var questionsSection = dock.querySelector("[data-questions-section]");
  var questionsList = dock.querySelector("[data-questions-list]");
  var questionsCount = dock.querySelector("[data-questions-count]");
  var runningSection = dock.querySelector("[data-running-section]");
  var runningList = dock.querySelector("[data-running-list]");
  var doneSection = dock.querySelector("[data-done-section]");
  var doneList = dock.querySelector("[data-done-list]");
  var clearDoneBtn = dock.querySelector("[data-clear-done]");
  var pluginsUpsellEl = dock.querySelector("[data-plugins-upsell]");
  var emptyEl = dock.querySelector("[data-dock-empty]");
  var toggleBtn = dock.querySelector("[data-dock-toggle]");
  var dockRail = dock.querySelector("[data-dock-rail]");
  var dockDragGrip = dock.querySelector("[data-dock-drag]");
  var panelHead = panel ? panel.querySelector(".agent-panel-head") : null;
  var railDoneCount = dock.querySelector("[data-rail-done-count]");
  var railQuota = dock.querySelector("[data-rail-quota]");
  var railDots = dock.querySelector("[data-rail-dots]");
  var quotaBanner = dock.querySelector("[data-quota-banner]");
  var quotaBannerTitle = dock.querySelector("[data-quota-banner-title]");
  var quotaBannerDetail = dock.querySelector("[data-quota-banner-detail]");
  var quotaBannerCTA = dock.querySelector("[data-quota-banner-cta]");
  var dockQuota = dock.querySelector("[data-dock-quota]");
  var quotaPlan = dock.querySelector("[data-quota-plan]");
  var quotaNums = dock.querySelector("[data-quota-nums]");
  var quotaLink = dock.querySelector("[data-quota-link]");
  var quotaTrack = dock.querySelector("[data-quota-track]");
  var quotaFill = dock.querySelector("[data-quota-fill]");

  function setNotifDrawerOpen(next) {
    notifDrawerOpen = !!next;
    if (notifDrawer) notifDrawer.hidden = !notifDrawerOpen;
    if (notifToggleBtn) {
      notifToggleBtn.classList.toggle("is-open", notifDrawerOpen);
      notifToggleBtn.setAttribute("aria-expanded", notifDrawerOpen ? "true" : "false");
    }
  }

  function syncNotifDrawerUi() {
    var preset = detectNotificationPreset(prefs);
    var summary = formatNotificationSummary(prefs);
    var filtered = preset !== "all" && summary !== "Default";
    if (notifSummaryEl) notifSummaryEl.textContent = summary;
    if (notifToggleBtn) {
      notifToggleBtn.title = filtered ? ("Tune live notifications (" + summary + ")") : "Tune live notifications";
    }
    for (var pb = 0; pb < notifPresetBtns.length; pb++) {
      var btn = notifPresetBtns[pb];
      var isAct = btn.getAttribute("data-notif-preset") === preset;
      btn.classList.toggle("is-active", isAct);
      btn.setAttribute("aria-pressed", isAct ? "true" : "false");
    }
    var popMaster = prefs.shotPopupEnabled !== false;
    var stageState = {
      start: (popMaster && prefs.startPopupsEnabled === true) || prefs.startFlashEnabled !== false,
      question: (popMaster && prefs.questionPopupsEnabled !== false) || prefs.questionFlashEnabled !== false,
      done: (popMaster && prefs.donePopupsEnabled === true) || prefs.doneFlashEnabled !== false,
      shot: (popMaster && prefs.screenshotPopupsEnabled !== false) || prefs.shotBlinkEnabled !== false
    };
    for (var si = 0; si < notifStageInputs.length; si++) {
      var inp = notifStageInputs[si];
      var st = inp.getAttribute("data-notif-stage");
      if (st && Object.prototype.hasOwnProperty.call(stageState, st)) {
        inp.checked = !!stageState[st];
      }
    }
    if (notifSurfaceFlashInput) {
      notifSurfaceFlashInput.checked = prefs.questionSurfaceFlashEnabled === true;
    }
  }

  if (notifToggleBtn) {
    notifToggleBtn.addEventListener("click", function () {
      setNotifDrawerOpen(!notifDrawerOpen);
    });
  }
  for (var npIdx = 0; npIdx < notifPresetBtns.length; npIdx++) {
    (function (btn) {
      btn.addEventListener("click", function () {
        var name = btn.getAttribute("data-notif-preset");
        var preset = NOTIFICATION_PRESETS[name];
        if (!preset) return;
        updateUIPrefs(preset, true);
      });
    })(notifPresetBtns[npIdx]);
  }
  for (var nsIdx = 0; nsIdx < notifStageInputs.length; nsIdx++) {
    (function (inp) {
      inp.addEventListener("change", function () {
        var stage = inp.getAttribute("data-notif-stage");
        var on = !!inp.checked;
        var patch = {};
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
        updateUIPrefs(patch, true);
      });
    })(notifStageInputs[nsIdx]);
  }
  if (notifSurfaceFlashInput) {
    notifSurfaceFlashInput.addEventListener("change", function () {
      updateUIPrefs({ questionSurfaceFlashEnabled: !!notifSurfaceFlashInput.checked }, true);
    });
  }

  function applyDockPositionToDom() {
    var edge = sanitizeDockEdge(prefs.dockEdge);
    var pct = Math.round(clampNum(prefs.dockOffsetPct, 0, 100, DEFAULT_UI_PREFS.dockOffsetPct) * 10) / 10;
    var locked = prefs.dockLocked === true;
    prefs.dockEdge = edge;
    prefs.dockOffsetPct = pct;
    prefs.dockLocked = locked;
    dock.setAttribute("data-dock-edge", edge);
    dock.setAttribute("data-dock-locked", locked ? "true" : "false");
    dock.style.setProperty("--dock-before", String(pct));
    dock.style.setProperty("--dock-after", String(Math.round((100 - pct) * 10) / 10));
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
      prefs = sanitizeUIPrefs(next);
    }
    var root = document.documentElement;
    var radius = Number(prefs.blurRadiusPx) || 0;
    var scale = (1.15 + (radius / 16) * 0.65).toFixed(2);
    root.style.setProperty("--dot-blur-radius", radius + "px");
    root.style.setProperty("--dot-blur-scale", scale);
    root.style.setProperty("--stage-pulse-duration", (Number(prefs.stagePulseDurationSec) || 2.3) + "s");
    root.style.setProperty("--flash-step-duration", (Number(prefs.flashSpeedMs) || 560) + "ms");
    root.style.setProperty("--flash-iterations", String(Math.max(1, Math.round(Number(prefs.flashCount) || 3))));
    var panelW = Math.round(clampNum(prefs.panelWidthPx, MIN_PANEL_WIDTH, MAX_PANEL_WIDTH, DEFAULT_PANEL_WIDTH));
    prefs.panelWidthPx = panelW;
    root.style.setProperty("--dock-panel-width", panelW + "px");
    dock.setAttribute("data-show-logo", prefs.showLogo ? "true" : "false");
    dock.setAttribute("data-stage-pulse", prefs.stagePulseEnabled ? "true" : "false");
    dock.setAttribute("data-question-surface-flash", prefs.questionSurfaceFlashEnabled === true ? "true" : "false");
    applyDockPositionToDom();
    syncNotifDrawerUi();
    reconcileOpenShotPopWithPrefs();
  }
  applyPreferencesToDom(prefs);

  // Drag-move web live widget along the current edge or snap to any viewport edge
  (function () {
    var DRAG_THRESHOLD_PX = 5;
    var dragPending = false;
    var dragMoved = false;
    var dragStartClientX = 0;
    var dragStartClientY = 0;
    var dragPointerId = null;
    var dragCaptureEl = null;
    var suppressNextClickUntil = 0;

    function canStartDockDrag(ev) {
      if (ev.button !== 0 || prefs.dockLocked === true) return false;
      var target = ev.target;
      if (!target || typeof target.closest !== "function") return false;
      if (target.closest("[data-dock-drag]")) return true;
      if (target.closest("button, a, input, select, textarea, [data-panel-resize]")) {
        return false;
      }
      return !!(target.closest("[data-dock-rail]") || target.closest(".agent-panel-head"));
    }

    function onDockDragMove(ev) {
      if (!dragPending) return;
      if (dragPointerId != null && ev.pointerId != null && ev.pointerId !== dragPointerId) return;
      var cx = Number(ev.clientX) || 0;
      var cy = Number(ev.clientY) || 0;
      if (!dragMoved) {
        var dist = Math.hypot(cx - dragStartClientX, cy - dragStartClientY);
        if (dist < DRAG_THRESHOLD_PX) return;
        dragMoved = true;
        dock.classList.add("is-dragging");
        hideDotPopover(true);
        hidePromptTooltip(true);
        if (dragCaptureEl && dragPointerId != null && dragCaptureEl.setPointerCapture) {
          try { dragCaptureEl.setPointerCapture(dragPointerId); } catch (e) {}
        }
      }
      var vw = Math.max(1, window.innerWidth || 1280);
      var vh = Math.max(1, window.innerHeight || 800);
      var next = computeDockDragPlacement(cx / vw, cy / vh, prefs.dockEdge);
      if (next.dockEdge !== prefs.dockEdge || next.dockOffsetPct !== prefs.dockOffsetPct) {
        prefs.dockEdge = next.dockEdge;
        prefs.dockOffsetPct = next.dockOffsetPct;
        applyDockPositionToDom();
      }
    }

    function finishDockDrag(ev) {
      if (!dragPending) return;
      if (ev && dragPointerId != null && ev.pointerId != null && ev.pointerId !== dragPointerId) return;
      var wasMoved = dragMoved;
      dragPending = false;
      dragMoved = false;
      window.removeEventListener("pointermove", onDockDragMove);
      window.removeEventListener("pointerup", finishDockDrag);
      window.removeEventListener("pointercancel", finishDockDrag);
      if (dragCaptureEl && dragPointerId != null && dragCaptureEl.releasePointerCapture) {
        try { dragCaptureEl.releasePointerCapture(dragPointerId); } catch (e) {}
      }
      dragPointerId = null;
      dragCaptureEl = null;
      if (!wasMoved) return;
      dock.classList.remove("is-dragging");
      suppressNextClickUntil = Date.now() + 250;
      updateUIPrefs({
        dockEdge: sanitizeDockEdge(prefs.dockEdge),
        dockOffsetPct: Math.round(clampNum(prefs.dockOffsetPct, 0, 100, 50) * 10) / 10
      }, true);
    }

    function onDockDragStart(ev) {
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
    }

    if (dockRail) dockRail.addEventListener("pointerdown", onDockDragStart);
    if (panelHead) panelHead.addEventListener("pointerdown", onDockDragStart);
    if (dockDragGrip) {
      dockDragGrip.addEventListener("dblclick", function (ev) {
        if (prefs.dockLocked === true) return;
        ev.preventDefault();
        ev.stopPropagation();
        updateUIPrefs({ dockOffsetPct: 50 }, true);
      });
    }
    dock.addEventListener("click", function (ev) {
      if (Date.now() < suppressNextClickUntil) {
        ev.preventDefault();
        ev.stopPropagation();
      }
    }, true);
  })();

  var initialized = false;
  var bootTimeMs = Date.now();
  var lastQuotaBlockedAt = "";
  var notifySquads = true;
  var notifyTeams = true;
  var notifyBackground = false;
  var notifyPlugins = false;
  var activeTab = "live";
  var currentQuota = null;
  var quotaPulseUntil = 0;
  var agentsByID = {};
  var runningOrder = [];
  var animByID = {};
  var clearedDoneIDs = {};
  var clearedDonePluginIDs = {};
  var previewAgent = null;
  var previewExpireTimer = null;
  var previewStageTimer = null;

  var initSquadChk = document.getElementById("pref-notify-squads");
  var initTeamChk = document.getElementById("pref-notify-teams");
  var initBgChk = document.getElementById("pref-notify-background");
  var initPluginsChk = document.getElementById("pref-notify-plugins");
  if (initSquadChk) notifySquads = !!initSquadChk.checked;
  if (initTeamChk) notifyTeams = !!initTeamChk.checked;
  if (initBgChk) notifyBackground = !!initBgChk.checked;
  if (initPluginsChk) notifyPlugins = !!initPluginsChk.checked;

  function isScopeMuted(agent) {
    if (!agent || agent.is_preview || agent.is_mine) return false;
    var vis = agent.visibility || "private";
    if (vis === "squad" && !notifySquads) return true;
    if (vis === "team" && !notifyTeams) return true;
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
    if (agent.is_background && !notifyBackground) return true;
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
    if (animByID) {
      for (var aid in animByID) {
        if (Object.prototype.hasOwnProperty.call(animByID, aid) && animByID[aid] && animByID[aid].pendingStartPopUntil) {
          if (!canShowStartPopup() || (agentsByID && agentsByID[aid] && isPrivatePopupMuted(agentsByID[aid]))) {
            animByID[aid].pendingStartPopUntil = 0;
          }
        }
      }
    }
    if (dotPopover && !dotPopover.hidden && activeHoverRunID) {
      var hoverAg = lookupAgent(activeHoverRunID);
      if (hoverAg) renderDotPopoverContent(hoverAg);
    }
    if (!shotPop || shotPop.hidden) return;
    var curKind = shotPop.getAttribute("data-flash-kind");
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
    var curAgent = flashRunID ? lookupAgent(flashRunID) : null;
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
      if (prefs.screenshotPopupsEnabled === false || (curAgent && !canShowShotPopupForAgent(curAgent))) {
        hideShotPop();
        return;
      }
      if (curAgent) syncShotPopDot(curAgent, Date.now(), { opening: false });
      return;
    }
    if (curAgent) {
      syncShotPopDot(curAgent, Date.now(), { opening: false });
      if (curKind === "question") {
        shotLink.textContent = questionActionLabel(curAgent);
        shotLink.href = resolveAgentStepHref(curAgent, true);
      }
    }
    if (curAgent && shotThumbLink && !shotThumbLink.hidden && !canShowShotPopupForAgent(curAgent)) {
      cancelShotFullUpgrade();
      shotThumbLink.hidden = true;
    }
  }

  function formatBackgroundBadge(agent) {
    if (!agent || !agent.is_background) return "";
    var k = String(agent.background_kind || "").toLowerCase();
    if (k === "subagent") return "Subagent";
    if (k === "command") return "Bg cmd";
    if (k === "schedule") return "Scheduled";
    if (k === "workflow") return "Workflow";
    if (k === "swarm") return "Swarm";
    if (k === "wakeup") return "Wakeup";
    return "Background";
  }

  var serverMode = "";
  function isLocalPluginsUpsell() {
    return !isCloudPluginsEnabled || serverMode === "local";
  }

  function setActiveTab(tab) {
    var nextTab = (tab === "background" || tab === "plugins" || tab === "muted") ? tab : "live";
    if (nextTab !== activeTab && !promptTooltip.hidden && tipSlot === "action-tip") {
      hidePromptTooltip(true);
    }
    activeTab = nextTab;
    renderAll(true);
  }

  if (tabLiveBtn) {
    tabLiveBtn.addEventListener("click", function () { setActiveTab("live"); });
  }
  if (tabBgBtn) {
    tabBgBtn.addEventListener("click", function () { setActiveTab("background"); });
  }
  if (tabPluginsBtn) {
    tabPluginsBtn.addEventListener("click", function () { setActiveTab("plugins"); });
  }
  if (tabMutedBtn) {
    tabMutedBtn.addEventListener("click", function () { setActiveTab("muted"); });
  }

  var savedDone = loadSessionJSON(STORAGE_DONE, []);
  var doneOrder = [];
  var doneByID = {};
  if (Array.isArray(savedDone)) {
    for (var s = 0; s < savedDone.length; s++) {
      var dItem = savedDone[s];
      if (dItem && dItem.run_id && !doneByID[dItem.run_id]) {
        doneByID[dItem.run_id] = dItem;
        doneOrder.push(dItem.run_id);
      }
    }
  }

  var pluginsRunningByID = {};
  var pluginsRunningOrder = [];
  var savedDonePlugins = loadSessionJSON(STORAGE_DONE_PLUGINS, []);
  var pluginsDoneOrder = [];
  var pluginsDoneByID = {};
  if (Array.isArray(savedDonePlugins)) {
    for (var spIdx = 0; spIdx < savedDonePlugins.length; spIdx++) {
      var dpItem = savedDonePlugins[spIdx];
      var dpKey = dpItem && (dpItem.id || ((dpItem.plugin_id || "lastlook") + ":" + dpItem.session_id));
      if (dpItem && dpItem.session_id && dpKey && !pluginsDoneByID[dpKey]) {
        dpItem.id = dpKey;
        pluginsDoneByID[dpKey] = dpItem;
        pluginsDoneOrder.push(dpKey);
      }
    }
  }

  function persistDonePlugins() {
    var list = [];
    for (var i = 0; i < pluginsDoneOrder.length && list.length < 48; i++) {
      var pItem = pluginsDoneByID[pluginsDoneOrder[i]];
      if (pItem) list.push(pItem);
    }
    saveSessionJSON(STORAGE_DONE_PLUGINS, list);
  }

  var savedExpandedSessions = loadSessionJSON(STORAGE_EXPANDED_SESSIONS, {});
  var expandedSessions = (savedExpandedSessions && typeof savedExpandedSessions === "object" && !Array.isArray(savedExpandedSessions))
    ? savedExpandedSessions
    : {};

  var savedAckedWaiting = loadSessionJSON(STORAGE_WAITING_ACK, {});
  var ackedWaitingIDs = (savedAckedWaiting && typeof savedAckedWaiting === "object" && !Array.isArray(savedAckedWaiting))
    ? savedAckedWaiting
    : {};
  var pendingSessionActions = {};
  var sessionActionErrors = {};
  var manualMovedIDs = {};
  var manualBgOverrides = {};
  var panelPointerDown = false;
  var panelPointerHoldTimer = null;
  var panelPointerFlushTimer = null;
  var deferredRenderPending = false;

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
    panelPointerFlushTimer = setTimeout(function () {
      panelPointerFlushTimer = null;
      panelPointerDown = false;
      if (deferredRenderPending) {
        deferredRenderPending = false;
        renderAll(true);
      }
    }, 0);
  }

  function persistAckedWaiting() {
    var keys = Object.keys(ackedWaitingIDs);
    if (keys.length > 128) {
      var trimmed = {};
      for (var i = keys.length - 128; i < keys.length; i++) {
        trimmed[keys[i]] = true;
      }
      ackedWaitingIDs = trimmed;
    }
    saveSessionJSON(STORAGE_WAITING_ACK, ackedWaitingIDs);
  }

  function sessionStateKey(sessionKey, tab) {
    return (tab || activeTab) + ":" + String(sessionKey || "");
  }

  function persistExpandedSessions() {
    saveSessionJSON(STORAGE_EXPANDED_SESSIONS, expandedSessions);
  }

  function isSessionExpanded(sessionKey, tab) {
    return !!expandedSessions[sessionStateKey(sessionKey, tab)];
  }

  function setSessionExpandedState(sessionKey, on, tab) {
    if (!sessionKey) return;
    var k = sessionStateKey(sessionKey, tab);
    if (on) expandedSessions[k] = true;
    else delete expandedSessions[k];
    persistExpandedSessions();
    renderAll(true);
  }

  function toggleSessionExpandedState(sessionKey, tab) {
    if (!sessionKey) return;
    setSessionExpandedState(sessionKey, !isSessionExpanded(sessionKey, tab), tab);
  }

  var activeHoverRunID = "";
  var activeAnchorEl = null;
  var hoverCloseTimer = null;

  var flashRunID = "";
  var flashHideTimer = null;
  var flashHovered = false;
  var popTransitionTimer = null;

  var tipRunID = "";
  var tipSlot = "";
  var tipAnchorEl = null;
  var tipCloseTimer = null;

  function setExpanded(next) {
    expanded = !!next;
    dock.setAttribute("data-expanded", expanded ? "true" : "false");
    toggleBtn.setAttribute("aria-expanded", expanded ? "true" : "false");
    toggleBtn.setAttribute("aria-label", expanded ? "Collapse live agents" : "Expand live agents");
    panel.hidden = !expanded;
    if (expanded) {
      hideDotPopover(true);
      syncExpandButtons(panel);
    } else if (tipSlot === "action-tip") {
      hidePromptTooltip(true);
    }
    try {
      sessionStorage.setItem(STORAGE_EXPANDED, expanded ? "1" : "0");
    } catch (e) {}
  }

  toggleBtn.addEventListener("click", function () {
    setExpanded(!expanded);
  });
  collapseBtn.addEventListener("click", function () {
    setExpanded(false);
  });

  clearDoneBtn.addEventListener("click", function () {
    if (activeTab === "plugins" || activeTab === "muted") {
      var runningPlugSessions = {};
      for (var pr = 0; pr < pluginsRunningOrder.length; pr++) {
        var rpItem = pluginsRunningByID[pluginsRunningOrder[pr]];
        if (rpItem && pluginTabFor(rpItem) === activeTab) {
          runningPlugSessions[rpItem.session_id] = true;
        }
      }
      var nextPlugDoneOrd = [];
      for (var pd = 0; pd < pluginsDoneOrder.length; pd++) {
        var pKey = pluginsDoneOrder[pd];
        var dpObj = pluginsDoneByID[pKey];
        if (!dpObj) continue;
        if (pluginTabFor(dpObj) === activeTab && !runningPlugSessions[dpObj.session_id]) {
          clearedDonePluginIDs[pKey] = Number(dpObj.updated_unix_ms) || Date.now();
          delete pluginsDoneByID[pKey];
          delete expandedSessions[sessionStateKey(dpObj.session_id)];
          delete expandedTextMap["session-title:" + sessionStateKey(dpObj.session_id)];
          var pAn = animByID["plugin:" + pKey];
          if (pAn) {
            pAn.flashBlueUntil = 0;
            pAn.doneFlashAcked = false;
            pAn.railDoneUntil = 0;
          }
        } else {
          nextPlugDoneOrd.push(pKey);
        }
      }
      pluginsDoneOrder = nextPlugDoneOrd;
      persistDonePlugins();
      if (activeTab === "plugins") {
        persistExpandedSessions();
        renderAll();
        return;
      }
    }
    var allByID = buildAllKnownAgentsMap();
    var runningSessionKeys = buildRunningSessionKeys(allByID);
    var nextOrder = [];
    for (var i = 0; i < doneOrder.length; i++) {
      var id = doneOrder[i];
      var dAgent = doneByID[id];
      if (!dAgent) continue;
      var sk = effectiveSessionKey(dAgent, allByID);
      if (agentTabFor(dAgent) === activeTab && !runningSessionKeys[sk]) {
        clearedDoneIDs[id] = true;
        delete doneByID[id];
        delete expandedSessions[sessionStateKey(sk)];
        delete expandedTextMap["session-title:" + sessionStateKey(sk)];
        delete expandedTextMap["item-title:" + id];
        delete expandedTextMap["item-activity:" + id];
        var dAn = animByID[id];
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
    persistDone();
    persistExpandedSessions();
    renderAll();
  });

  document.addEventListener("keydown", function (e) {
    if (e.key !== "Escape") return;
    var acctMenu = document.querySelector("[role='menu']");
    if (acctMenu && !acctMenu.hidden) return;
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

  document.addEventListener("pointerdown", function (e) {
    if (!e || !e.target || dock.contains(e.target)) return;
    if (!promptTooltip.hidden) hidePromptTooltip(true);
    if (!dotPopover.hidden) hideDotPopover(true);
    if (expanded && (window.innerWidth || 1024) <= 640) {
      setExpanded(false);
    }
  });

  var START_POP_WAIT_MS = 3500;
  var DONE_RAIL_LINGER_MS = 30000;

  function ensureAnim(id) {
    if (!animByID[id]) {
      animByID[id] = {
        flashYellowUntil: 0,
        waitingFlashAcked: !!(id && id !== "__preview__" && ackedWaitingIDs[id]),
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
        lastPoppedWaitingEventID: ""
      };
    }
    return animByID[id];
  }

  function isAgentWaitingForUser(agent) {
    return !!(agent && (
      agent.status === "waiting_for_user" ||
      agent.stage === "waiting_for_user" ||
      agent.status === "waiting_for_question" ||
      agent.stage === "waiting_for_question"
    ));
  }

  function isAgentError(agent) {
    if (!agent) return false;
    var st = String(agent.status || "").toLowerCase();
    var stage = String(agent.stage || "").toLowerCase();
    return st === "error" || st === "failed" || st === "quota_exceeded" ||
      stage === "error" || stage === "failed" || stage === "quota";
  }

  function isAgentStarting(agent) {
    if (!agent || agent.finalized) return false;
    var stage = String(agent.stage || "").toLowerCase().trim();
    return stage === "starting";
  }

  function progressDotColor(pct) {
    var p = Number(pct);
    if (isFinite(p) && p >= 100) return "#38bdf8";
    return "#34d399";
  }

  function resolveDotIconKind(el) {
    if (!el || !el.classList) return "";
    if (el.classList.contains("is-waiting") || el.classList.contains("is-flash-red") || el.classList.contains("is-red")) return "waiting";
    if (el.classList.contains("is-error") || el.classList.contains("is-quota")) return "error";
    if (el.classList.contains("is-done") || el.classList.contains("is-flash-blue") || el.classList.contains("is-blue")) return "done";
    return "";
  }

  function makeDotStatusIconSVG(kind) {
    var ns = "http://www.w3.org/2000/svg";
    var svg = document.createElementNS(ns, "svg");
    svg.setAttribute("class", "dot-status-icon");
    svg.setAttribute("viewBox", "0 0 14 14");
    svg.setAttribute("width", "14");
    svg.setAttribute("height", "14");
    svg.setAttribute("aria-hidden", "true");
    svg.setAttribute("focusable", "false");
    var path = document.createElementNS(ns, "path");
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
      var dot = document.createElementNS(ns, "circle");
      dot.setAttribute("cx", "7");
      dot.setAttribute("cy", "10.45");
      dot.setAttribute("r", "0.95");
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
    var kind = resolveDotIconKind(el);
    var prev = el.getAttribute("data-dot-icon") || "";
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
    var raw = Number(pct);
    var clamped = isFinite(raw) ? Math.max(0, Math.min(100, raw)) : 0;
    el.style.setProperty("--dot-color", color);
    el.style.setProperty("--dot-progress", clamped.toFixed(1));
    syncDotIcon(el);
  }

  function resolveAgentDotColor(agent, anim, now, pctOverride) {
    if (isAgentWaitingForUser(agent)) return "#ef4444";
    if (isAgentError(agent)) return "#f87171";
    if (agent && (agent.finalized || agent.running === false)) return "#38bdf8";
    if (isAgentStarting(agent)) return "#facc15";
    if (agent && agent.running) return "#34d399";
    var pct = (typeof pctOverride === "number" && isFinite(pctOverride))
      ? pctOverride
      : computeLiveProgressPct(agent, anim, now || Date.now());
    return progressDotColor(pct);
  }

  function resolveDotTone(agent, anim, now) {
    if (!agent) return "active";
    var t = typeof now === "number" ? now : Date.now();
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
    var trans = "";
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
    dotEl._dotTransTimer = setTimeout(function () {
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
    var trans = (prevTone === "starting" && nextTone === "active")
      ? "starting-to-active"
      : ("to-" + nextTone);
    if (popTransitionTimer) {
      clearTimeout(popTransitionTimer);
      popTransitionTimer = null;
    }
    if (shotPop.hasAttribute("data-pop-transition")) {
      shotPop.removeAttribute("data-pop-transition");
      void shotPop.offsetWidth;
    }
    shotPop.setAttribute("data-pop-transition", trans);
    popTransitionTimer = setTimeout(function () {
      popTransitionTimer = null;
      shotPop.removeAttribute("data-pop-transition");
    }, 880);
  }

  function syncShotPopDot(agent, now, opts) {
    if (!shotPop || !shotDot || !agent) return;
    var opening = !!(opts && opts.opening);
    if (!opening && shotPop.hidden) return;
    var curKind = shotPop.getAttribute("data-flash-kind");
    if (curKind === "quota" || curKind === "user_question") return;
    var t = typeof now === "number" ? now : Date.now();
    var anim = ensureAnim(agent.run_id);
    var prevTone = opening ? "" : (shotPop.getAttribute("data-pop-tone") || "");
    var nextTone = resolveDotTone(agent, anim, t);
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
    var curKind = shotPop.getAttribute("data-flash-kind");
    if (curKind === "quota" || curKind === "user_question") return;
    var ag = lookupAgent(flashRunID);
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

  function isDoneFlashActive(agent, anim, now) {
    if (!agent || !agent.finalized || agent.running) return false;
    if (isAgentError(agent)) return false;
    if (!agent.is_plugin_item && isAgentQuiet(agent)) return false;
    if (prefs.doneFlashEnabled === false) return false;
    if (!anim || anim.doneFlashAcked) return false;
    var t = typeof now === "number" ? now : Date.now();
    return anim.flashBlueUntil > t;
  }

  function isPluginDoneFlashActive(p, anim, now) {
    if (!p || isPluginRunning(p) || p.status === "failed") return false;
    if (isPluginQuiet(p)) return false;
    if (prefs.doneFlashEnabled === false) return false;
    if (!anim || anim.doneFlashAcked) return false;
    var t = typeof now === "number" ? now : Date.now();
    return anim.flashBlueUntil > t;
  }

  function syncDoneFlashClassesInPlace(runID) {
    var safeSel = String(runID || "").replace(/"/g, "");
    if (!safeSel) return;
    var now = Date.now();
    var ag = lookupAgent(runID);
    var anim = ensureAnim(runID);
    var rDot = railDots.querySelector('[data-run-id="' + safeSel + '"] .agent-dot');
    if (rDot && ag) {
      applyDotClasses(rDot, ag, anim, now);
    }
    var isPlug = safeSel.indexOf("plugin:") === 0;
    var roots = [panel];
    if (dotPopover && !dotPopover.hidden) roots.push(dotPopover);
    if (isPlug) {
      var pKey = safeSel.slice("plugin:".length);
      var pObj = pluginsDoneByID[pKey] || pluginsRunningByID[pKey];
      var pFlash = isPluginDoneFlashActive(pObj, anim, now);
      var pSessKey = pObj && pObj.session_id ? String(pObj.session_id).replace(/"/g, "") : "";
      for (var pri = 0; pri < roots.length; pri++) {
        var pRoot = roots[pri];
        if (!pRoot) continue;
        var pRow = pRoot.querySelector('[data-plugin-row="' + pKey + '"]');
        if (pRow) {
          pRow.classList.toggle("is-flash-blue", pFlash);
          var pDot = pRow.querySelector(".agent-dot");
          if (pDot && pObj && pObj.status !== "failed" && !isPluginRunning(pObj)) {
            pDot.classList.toggle("is-flash-blue", pFlash);
            pDot.classList.toggle("is-done", !pFlash);
            syncDotIcon(pDot);
          }
        }
        if (pSessKey) {
          var pSess = pRoot.querySelector('[data-plugin-session-card="' + pSessKey + '"]');
          if (pSess && !pFlash) {
            var anyPlugBlue = !!pSess.querySelector(".agent-item.is-flash-blue");
            if (!anyPlugBlue) {
              for (var spi = 0; spi < pluginsDoneOrder.length; spi++) {
                var spKey = pluginsDoneOrder[spi];
                var spObj = pluginsDoneByID[spKey];
                if (spObj && String(spObj.session_id || "").replace(/"/g, "") === pSessKey && isPluginDoneFlashActive(spObj, animByID["plugin:" + spKey], now)) {
                  anyPlugBlue = true;
                  break;
                }
              }
            }
            if (!anyPlugBlue) {
              pSess.classList.remove("is-flash-blue");
              if (pRoot === dotPopover) dotPopover.classList.remove("is-flash-blue");
              var pHeadDot = pSess.querySelector(".agent-session-head .agent-dot");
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
      var dFlash = isDoneFlashActive(ag, anim, now);
      var targetSessKey = "";
      var allRunsMap = {};
      if (ag) {
        for (var ak in agentsByID) { if (Object.prototype.hasOwnProperty.call(agentsByID, ak)) allRunsMap[ak] = agentsByID[ak]; }
        for (var dk in doneByID) { if (Object.prototype.hasOwnProperty.call(doneByID, dk)) allRunsMap[dk] = doneByID[dk]; }
        targetSessKey = effectiveSessionKey(ag, allRunsMap);
      }
      for (var ari = 0; ari < roots.length; ari++) {
        var aRoot = roots[ari];
        if (!aRoot) continue;
        var rowEl = aRoot.querySelector('[data-agent-row="' + safeSel + '"]');
        if (rowEl) {
          rowEl.classList.toggle("is-flash-blue", dFlash);
          var rowDot = rowEl.querySelector(".agent-dot");
          if (rowDot && ag) {
            applyDotClasses(rowDot, ag, anim, now);
          }
        }
        var sessEl = rowEl ? rowEl.closest("[data-session-card]") : (targetSessKey ? aRoot.querySelector('[data-session-card="' + String(targetSessKey).replace(/"/g, "") + '"]') : null);
        if (sessEl && !dFlash) {
          var anySessBlue = !!sessEl.querySelector(".agent-item.is-flash-blue");
          if (!anySessBlue && targetSessKey) {
            for (var sdi = 0; sdi < doneOrder.length; sdi++) {
              var sdID = doneOrder[sdi];
              var sdAg = doneByID[sdID];
              if (sdAg && effectiveSessionKey(sdAg, allRunsMap) === targetSessKey && isDoneFlashActive(sdAg, animByID[sdID], now)) {
                anySessBlue = true;
                break;
              }
            }
          }
          if (!anySessBlue) {
            sessEl.classList.remove("is-flash-blue");
            if (aRoot === dotPopover) dotPopover.classList.remove("is-flash-blue");
            var hd = sessEl.querySelector(".agent-session-head .agent-dot");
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
    var anim = animByID[runID];
    if (!anim || anim.doneFlashAcked || !(anim.flashBlueUntil > 0)) return;
    anim.doneFlashAcked = true;
    anim.flashBlueUntil = 0;
    syncDoneFlashClassesInPlace(runID);
  }

  function acknowledgeAllDoneFlashes() {
    var ids = Object.keys(animByID);
    for (var i = 0; i < ids.length; i++) {
      var id = ids[i];
      var an = animByID[id];
      if (!an || an.doneFlashAcked || !(an.flashBlueUntil > 0)) continue;
      an.doneFlashAcked = true;
      an.flashBlueUntil = 0;
      syncDoneFlashClassesInPlace(id);
    }
  }

  function acknowledgeTransientDotBlink(runID) {
    if (!runID) return;
    var anim = animByID[runID];
    if (!anim) return;
    var hadYellow = anim.flashYellowUntil > 0;
    var hadShot = anim.shotBlinkUntil > 0;
    if (!hadYellow && !hadShot) return;
    anim.flashYellowUntil = 0;
    anim.shotBlinkUntil = 0;
    var safeSel = String(runID || "").replace(/"/g, "");
    if (!safeSel) return;
    var now = Date.now();
    var ag = lookupAgent(runID);
    var rDot = railDots.querySelector('[data-run-id="' + safeSel + '"] .agent-dot');
    if (rDot && ag) {
      applyDotClasses(rDot, ag, anim, now);
    }
    var roots = [panel];
    if (dotPopover && !dotPopover.hidden) roots.push(dotPopover);
    if (safeSel.indexOf("plugin:") === 0) {
      var pKey = safeSel.slice("plugin:".length);
      var pObj = pluginsRunningByID[pKey] || pluginsDoneByID[pKey];
      var pSessKey = pObj && pObj.session_id ? String(pObj.session_id).replace(/"/g, "") : "";
      for (var pri = 0; pri < roots.length; pri++) {
        var pRoot = roots[pri];
        if (!pRoot) continue;
        var pRow = pRoot.querySelector('[data-plugin-row="' + pKey + '"]');
        if (pRow) {
          pRow.classList.remove("is-flash-yellow");
          var pDot = pRow.querySelector(".agent-dot");
          if (pDot) {
            pDot.classList.remove("is-flash-yellow");
            pDot.classList.remove("is-shot-blink");
          }
        }
        if (pSessKey) {
          var pSess = pRoot.querySelector('[data-plugin-session-card="' + pSessKey + '"]');
          if (pSess && !pSess.querySelector(".agent-item.is-flash-yellow")) {
            pSess.classList.remove("is-flash-yellow");
            if (pRoot === dotPopover) dotPopover.classList.remove("is-flash-yellow");
          }
        }
      }
    } else {
      for (var ari = 0; ari < roots.length; ari++) {
        var aRoot = roots[ari];
        if (!aRoot) continue;
        var rowEl = aRoot.querySelector('[data-agent-row="' + safeSel + '"]');
        if (rowEl) {
          rowEl.classList.remove("is-flash-yellow");
          var rowDot = rowEl.querySelector(".agent-dot");
          if (rowDot && ag) {
            applyDotClasses(rowDot, ag, anim, now);
          }
          var sessEl = rowEl.closest("[data-session-card]");
          if (sessEl && !sessEl.querySelector(".agent-item.is-flash-yellow")) {
            sessEl.classList.remove("is-flash-yellow");
            if (aRoot === dotPopover) dotPopover.classList.remove("is-flash-yellow");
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
    for (var i = 0; i < group.doneRuns.length; i++) {
      var ag = group.doneRuns[i];
      if (ag && ag.run_id) acknowledgeDotBlink(ag.run_id);
    }
  }

  function clearWaitingAck(runID) {
    if (!runID) return;
    if (animByID[runID]) animByID[runID].waitingFlashAcked = false;
    if (ackedWaitingIDs[runID]) {
      delete ackedWaitingIDs[runID];
      persistAckedWaiting();
    }
  }

  function syncDockRailWaitingFlash(now) {
    if (!dockRail) return;
    var ids = buildRailItemIDs(now);
    var anyFlash = false;
    for (var i = 0; i < ids.length; i++) {
      var ag = lookupAgent(ids[i]);
      if (ag && isWaitingSurfaceFlashActive(ag, animByID[ids[i]])) {
        anyFlash = true;
        break;
      }
    }
    dockRail.classList.toggle("is-flash-red", anyFlash);
  }

  function syncWaitingFlashClassesInPlace(runID) {
    var safeSel = String(runID || "").replace(/"/g, "");
    if (!safeSel) return;
    var now = Date.now();
    var ag = lookupAgent(runID);
    var anim = ensureAnim(runID);
    var rDot = railDots.querySelector('[data-run-id="' + safeSel + '"] .agent-dot');
    if (rDot && ag) {
      applyDotClasses(rDot, ag, anim, now);
    }
    syncDockRailWaitingFlash(now);
    var roots = [panel];
    if (dotPopover && !dotPopover.hidden) roots.push(dotPopover);
    for (var ri = 0; ri < roots.length; ri++) {
      var root = roots[ri];
      if (!root) continue;
      var rowEl = root.querySelector('[data-agent-row="' + safeSel + '"]');
      if (rowEl) {
        rowEl.classList.toggle("is-flash-red", isWaitingSurfaceFlashActive(ag, anim));
        var rowDot = rowEl.querySelector(".agent-dot");
        if (rowDot && ag) {
          applyDotClasses(rowDot, ag, anim, now);
        }
        var sessEl = rowEl.closest("[data-session-card]");
        if (sessEl) {
          var sessFlashRed = !!sessEl.querySelector(".agent-item.is-flash-red");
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
    var ag = lookupAgent(runID);
    if (!ag || !isAgentWaitingForUser(ag)) return;
    var anim = ensureAnim(runID);
    if (anim.waitingFlashAcked) return;
    anim.waitingFlashAcked = true;
    if (runID !== "__preview__") {
      ackedWaitingIDs[runID] = true;
      persistAckedWaiting();
    }
    syncWaitingFlashClassesInPlace(runID);
  }

  function acknowledgeAllWaitingFlashes() {
    var ackedIDs = [];
    var seen = {};
    var persistedAny = false;
    function tryAck(ag) {
      if (!ag || !ag.run_id || seen[ag.run_id]) return;
      seen[ag.run_id] = true;
      if (!isAgentWaitingForUser(ag)) return;
      var anim = ensureAnim(ag.run_id);
      if (anim.waitingFlashAcked) return;
      anim.waitingFlashAcked = true;
      if (ag.run_id !== "__preview__") {
        ackedWaitingIDs[ag.run_id] = true;
        persistedAny = true;
      }
      ackedIDs.push(ag.run_id);
    }
    if (previewAgent) tryAck(previewAgent);
    var agentKeys = Object.keys(agentsByID);
    for (var ai = 0; ai < agentKeys.length; ai++) {
      tryAck(agentsByID[agentKeys[ai]]);
    }
    var doneKeys = Object.keys(doneByID);
    for (var di = 0; di < doneKeys.length; di++) {
      tryAck(doneByID[doneKeys[di]]);
    }
    if (flashRunID) {
      tryAck(lookupAgent(flashRunID));
    }
    if (persistedAny) {
      persistAckedWaiting();
    }
    for (var k = 0; k < ackedIDs.length; k++) {
      syncWaitingFlashClassesInPlace(ackedIDs[k]);
    }
    if (ackedIDs.length > 0) {
      syncDockRailWaitingFlash(Date.now());
    }
  }

  dock.addEventListener("pointerdown", function (ev) {
    if (ev.button === 0) {
      acknowledgeAllWaitingFlashes();
      acknowledgeAllDoneFlashes();
    }
  }, true);
  dock.addEventListener("click", function () {
    acknowledgeAllWaitingFlashes();
    acknowledgeAllDoneFlashes();
  }, true);

  function acknowledgeSessionWaitingFlashes(group) {
    if (!group || !Array.isArray(group.runningRuns)) return;
    var ackedIDs = [];
    for (var i = 0; i < group.runningRuns.length; i++) {
      var ag = group.runningRuns[i];
      if (!ag || !isAgentWaitingForUser(ag)) continue;
      var anim = ensureAnim(ag.run_id);
      if (anim.waitingFlashAcked) continue;
      anim.waitingFlashAcked = true;
      if (ag.run_id !== "__preview__") {
        ackedWaitingIDs[ag.run_id] = true;
      }
      ackedIDs.push(ag.run_id);
    }
    if (ackedIDs.length > 0) {
      persistAckedWaiting();
      for (var k = 0; k < ackedIDs.length; k++) {
        syncWaitingFlashClassesInPlace(ackedIDs[k]);
      }
    }
  }

  function computeLiveProgressPct(agent, anim, now) {
    if (!agent) return 0;
    if (!agent.running || agent.finalized) return 100;
    var base = (anim && anim.anchorProgress > 0) ? anim.anchorProgress : (Number(agent.progress) || 8);
    if (isAgentWaitingForUser(agent)) {
      var cappedPrev = anim ? Math.min(96, Number(anim.maxProgress) || 0) : 0;
      var paused = Math.min(96, Math.max(base, cappedPrev));
      if (anim) anim.maxProgress = paused;
      return paused;
    }
    var ceil = (anim && anim.anchorCeiling > 0) ? anim.anchorCeiling : (Number(agent.progress_ceiling) || Math.min(95, base + 6));
    if (ceil < base) ceil = base;
    var extraMs = (anim && anim.anchorAtMs > 0) ? Math.max(0, now - anim.anchorAtMs) : 0;
    var expMs = Math.max(20000, Number(agent.expected_ms) || 65000);
    var tau = Math.max(9000, expMs * 0.24);
    var glide = (ceil - base) * (1 - Math.exp(-extraMs / tau)) * 0.88;
    var val = Math.min(96, base + glide);
    if (anim) {
      var cappedMax = Math.min(96, Number(anim.maxProgress) || 0);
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
      var r5 = Math.round(secs / 5) * 5;
      if (r5 < 10) r5 = 10;
      return "~" + r5 + "s left";
    }
    var mins = Math.floor(secs / 60);
    var rem = Math.floor((secs % 60) / 15) * 15;
    if (mins >= 5 || rem === 0) return "~" + mins + "m left";
    return "~" + mins + "m " + rem + "s left";
  }

  function formatLiveProgressLabel(agent, now) {
    if (!agent) return "";
    var raw = String(agent.progress_label || "").trim();
    if (!agent.running || agent.finalized) return raw;
    if (isAgentWaitingForUser(agent)) return raw || "Waiting for your answer";
    if (!(agent.expected_ms > 0) || !(agent.live_start_ms > 0) || agent.stage === "responding") {
      return raw;
    }
    var basePart = raw.replace(/\s*\u00b7\s*~[0-9msh\s]+left$/i, "");
    var elapsedMs = Math.max(Number(agent.duration_ms) || 0, now - agent.live_start_ms);
    var remSec = Math.round((Number(agent.expected_ms) - elapsedMs) / 1000);
    var etaStr = formatLiveETACompact(remSec);
    if (etaStr) {
      return basePart ? (basePart + " \u00b7 " + etaStr) : etaStr;
    }
    return basePart;
  }

  function syncProgressTicks(trackEl, planTotal) {
    if (!trackEl) return;
    var count = Number(planTotal) || 0;
    var existing = trackEl.querySelector(".agent-progress-ticks");
    if (count < 2 || count > 12) {
      trackEl.removeAttribute("data-plan-steps");
      if (existing && existing.parentNode) existing.parentNode.removeChild(existing);
      return;
    }
    if (trackEl.getAttribute("data-plan-steps") === String(count) && existing) {
      return;
    }
    trackEl.setAttribute("data-plan-steps", String(count));
    if (existing && existing.parentNode) existing.parentNode.removeChild(existing);
    var wrap = document.createElement("span");
    wrap.className = "agent-progress-ticks";
    wrap.setAttribute("aria-hidden", "true");
    for (var k = 1; k < count; k++) {
      var tick = document.createElement("span");
      tick.className = "agent-progress-tick";
      tick.style.left = ((k * 100) / count).toFixed(2) + "%";
      wrap.appendChild(tick);
    }
    trackEl.appendChild(wrap);
  }

  function hasStartContext(agent) {
    if (!agent) return false;
    if (agent.latest_shot && (agent.latest_shot.thumb_url || agent.latest_shot.image_url)) return true;
    var label = String(agent.label || "").trim();
    if (label && label !== "Agent run" && label !== "Agent step") return true;
    var activity = String(agent.activity || "").trim();
    if (activity) return true;
    var stage = String(agent.stage || "").trim();
    if (stage && stage !== "starting") return true;
    if ((Number(agent.total_tokens) || 0) > 0) return true;
    if ((Number(agent.command_count) || 0) > 0) return true;
    if ((Number(agent.frame_count) || 0) > 0) return true;
    return false;
  }

  function normalizeCompareText(s) {
    return String(s || "").replace(/\u2026|\.\.\.$/g, "").trim().toLowerCase();
  }

  function formatStartCaption(agent) {
    var stageLabel = (agent && agent.stage_label) || "Starting";
    var activity = String((agent && agent.activity) || "").trim();
    var label = String((agent && agent.label) || "").trim();
    var normAct = normalizeCompareText(activity);
    var normLbl = normalizeCompareText(label);
    var distinctActivity = activity && (
      !normLbl ||
      (normAct !== normLbl && normAct.indexOf(normLbl) !== 0 && normLbl.indexOf(normAct) !== 0)
    );

    if (distinctActivity) {
      if (stageLabel && stageLabel !== "Starting" && activity.indexOf(stageLabel) !== 0) {
        return stageLabel + " \u00b7 " + activity;
      }
      return activity;
    }
    if (agent && agent.model) {
      return stageLabel + " \u00b7 " + agent.model;
    }
    if (activity && normAct.length > normLbl.length + 6) {
      return activity;
    }
    if (stageLabel && stageLabel !== "Starting") {
      return "Agent started \u00b7 " + stageLabel;
    }
    return "Agent started \u00b7 Waiting for first action\u2026";
  }

  function formatStartCaptionFull(agent, shortCap) {
    var base = String(shortCap || "");
    var activity = String((agent && agent.activity) || "").trim();
    if (!activity) return base;
    var fullAct = activityExpandText(agent);
    if (!fullAct || fullAct === activity) return base;
    var idx = base.lastIndexOf(activity);
    if (idx >= 0) {
      return base.slice(0, idx) + fullAct + base.slice(idx + activity.length);
    }
    return base;
  }

  function isShotPopTextExpanded() {
    if (!flashRunID) return false;
    return !!(expandedTextMap["shot-title:" + flashRunID] || expandedTextMap["shot-caption:" + flashRunID]);
  }

  function clearExpandedKeysWithPrefix(prefix) {
    for (var k in expandedTextMap) {
      if (Object.prototype.hasOwnProperty.call(expandedTextMap, k) && k.indexOf(prefix) === 0) {
        delete expandedTextMap[k];
      }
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
    if (isShowingActiveUserQuestionPop()) return;
    if (flashHovered || isShotPopTextExpanded()) return;
    var effectiveKind = kind || shotPop.getAttribute("data-flash-kind") || "shot";
    if (effectiveKind === "user_question") return;
    flashHideTimer = setTimeout(function () {
      if (!flashHovered && !isShotPopTextExpanded() && !isShowingActiveUserQuestionPop()) hideShotPop();
    }, popupDurationMs(effectiveKind));
  }

  var shotUpgradeTimer = null;
  var shotFullProbe = null;
  var shotWatchSeq = 0;
  var SHOT_FULL_DWELL_MS = 500;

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
    var token = shotWatchSeq;
    function beginDwell() {
      if (token !== shotWatchSeq) return;
      if (shotPop.hidden || shotThumbLink.hidden || flashRunID !== runID || document.visibilityState === "hidden") return;
      if (shotImg.getAttribute("src") === fullSrc) return;
      shotUpgradeTimer = setTimeout(function () {
        shotUpgradeTimer = null;
        if (token !== shotWatchSeq) return;
        if (shotPop.hidden || shotThumbLink.hidden || flashRunID !== runID || document.visibilityState === "hidden") return;
        var probe = new Image();
        probe.decoding = "async";
        shotFullProbe = probe;
        var applyFull = function () {
          if (token !== shotWatchSeq || shotFullProbe !== probe) return;
          shotFullProbe = null;
          if (shotPop.hidden || shotThumbLink.hidden || flashRunID !== runID || document.visibilityState === "hidden") return;
          shotImg.setAttribute("data-upgraded", "1");
          shotImg.src = fullSrc;
        };
        probe.onload = function () {
          if (probe.decode) probe.decode().then(applyFull, applyFull);
          else applyFull();
        };
        probe.onerror = function () {
          if (shotFullProbe === probe) shotFullProbe = null;
        };
        probe.src = fullSrc;
      }, SHOT_FULL_DWELL_MS);
    }
    if (shotImg.complete && shotImg.naturalWidth > 0) {
      beginDwell();
    } else {
      shotImg.addEventListener("load", function onThumbReady() {
        shotImg.removeEventListener("load", onThumbReady);
        beginDwell();
      });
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
    clearShotPopExpanded();
    flashHovered = false;
    flashRunID = "";
    flashQuestionID = "";
    flashQuestionRenderSig = "";
    if (shotQuestionEl) {
      shotQuestionEl.textContent = "";
      shotQuestionEl.hidden = true;
    }
    if (shotFoot) shotFoot.hidden = false;
    if (shotActionsEl) shotActionsEl.hidden = false;
    applyWebHarnessAnchor(shotHarness, null, true);
    applyWebHarnessCliCopyBtn(shotHarnessCli, null);
    shotPop.classList.remove("is-flash-red");
    shotPop.removeAttribute("data-pop-tone");
    shotPop.hidden = true;
  }

  shotClose.addEventListener("click", function () {
    if (flashRunID) acknowledgeWaitingFlash(flashRunID);
    hideShotPop();
  });
  shotPop.addEventListener("click", function () {
    if (flashRunID) acknowledgeWaitingFlash(flashRunID);
  });
  shotPop.addEventListener("mouseenter", function () {
    flashHovered = true;
    if (flashHideTimer) {
      clearTimeout(flashHideTimer);
      flashHideTimer = null;
    }
  });
  shotPop.addEventListener("mouseleave", function () {
    flashHovered = false;
    if (!shotPop.hidden) scheduleShotPopHide();
  });
  if (shotDot) {
    shotDot.addEventListener("mouseenter", function () {
      if (flashRunID && flashRunID !== "__quota__") {
        acknowledgeDotBlink(flashRunID);
      }
      shotDot.classList.remove("is-flash-yellow");
      shotDot.classList.remove("is-shot-blink");
    });
  }

  shotImg.addEventListener("error", function () {
    var fallback = safeImgSrc(shotImg.getAttribute("data-fallback-src"));
    if (fallback && shotImg.src.indexOf(fallback) === -1) {
      shotImg.src = fallback;
    }
  });

  function showFlashPop(agent, kind, shot) {
    if (!agent || !prefs.shotPopupEnabled) return;
    if (isShowingActiveUserQuestionPop()) return;
    if (isPrivatePopupMuted(agent)) return;
    if (kind === "shot" && !canShowShotPopupForAgent(agent)) return;
    if (kind === "start" && !canShowStartPopup()) return;
    if (kind === "question" && !canShowQuestionPopup()) return;
    if (kind === "done" && !canShowDonePopup()) return;
    var sameOpenRun = !shotPop.hidden && flashRunID === agent.run_id;
    if (flashRunID !== agent.run_id) {
      clearShotPopExpanded();
    }
    flashRunID = agent.run_id;
    flashQuestionID = "";
    flashQuestionRenderSig = "";
    if (shotQuestionEl) {
      shotQuestionEl.textContent = "";
      shotQuestionEl.hidden = true;
    }
    if (shotFoot) shotFoot.hidden = false;
    if (shotActionsEl) shotActionsEl.hidden = false;
    shotPop.setAttribute("data-flash-kind", kind || "shot");
    var href = resolveAgentStepHref(agent, kind === "question" || isAgentWaitingForUser(agent));
    var shotShortTitle = expandedPromptTitle(agent.label, agent.prompt) || "Agent run";
    var shotPromptTxt = agentPromptTooltipText(agent);
    if (shotPromptTxt) shotTitle.setAttribute("data-full-prompt", shotPromptTxt);
    else shotTitle.removeAttribute("data-full-prompt");
    configureExpandableText(shotTitle, shotTitleExpand, shotHead, {
      key: "shot-title:" + agent.run_id,
      collapsedText: shotShortTitle,
      fullText: shotPromptTxt || shotShortTitle,
      noun: "prompt",
      slot: "shot-title",
      isCommand: false
    });
    shotLink.textContent = kind === "question" ? questionActionLabel(agent) : "Open run \u2192";
    shotLink.href = href;
    shotLink.hidden = !!agent.is_preview;
    var shotAction = resolveWebHarnessAction(agent);
    applyWebHarnessAnchor(shotHarness, shotAction, true);
    applyWebHarnessCliCopyBtn(shotHarnessCli, shotAction);

    syncShotPopDot(agent, Date.now(), { opening: !sameOpenRun });

    var effectiveShot = canShowShotPopupForAgent(agent) ? shot : null;
    var primary = effectiveShot ? safeImgSrc(effectiveShot.thumb_url || effectiveShot.image_url) : "";
    if (effectiveShot && primary) {
      shotThumbLink.href = href;
      shotThumbLink.hidden = false;
      var fallback = safeImgSrc(effectiveShot.full_url);
      var primarySrc = primary.indexOf("/thumb/") >= 0
        ? primary
        : primary + (primary.indexOf("?") >= 0 ? "&" : "?") + "v=" + encodeURIComponent(String(effectiveShot.seq || 1));
      shotImg.removeAttribute("data-upgraded");
      shotImg.setAttribute("data-thumb-src", primarySrc);
      shotImg.setAttribute("data-fallback-src", fallback || "");
      shotImg.src = primarySrc;
      if (fallback && fallback !== primarySrc) {
        scheduleShotFullUpgrade(agent.run_id, fallback);
      } else {
        cancelShotFullUpgrade();
      }
      shotSeq.textContent = "#" + String(effectiveShot.seq || 1);
      var shortShotCap = "";
      var fullShotCap = "";
      if (kind === "question") {
        if (agent.activity) {
          shortShotCap = "Waiting for user \u00b7 " + agent.activity;
          fullShotCap = "Waiting for user \u00b7 " + (activityExpandText(agent) || agent.activity);
        } else {
          shortShotCap = "Waiting for user \u00b7 " + (effectiveShot.caption || "Question asked");
          fullShotCap = shortShotCap;
        }
      } else {
        shortShotCap = effectiveShot.caption || agent.activity || agent.stage_label || "Captured screenshot";
        fullShotCap = effectiveShot.caption ? shortShotCap : (activityExpandText(agent) || shortShotCap);
      }
      configureExpandableText(shotCaption, shotCaptionExpand, shotFoot, {
        key: "shot-caption:" + agent.run_id,
        collapsedText: shortShotCap,
        fullText: fullShotCap,
        noun: effectiveShot.caption ? "details" : activityExpandNoun(agent),
        slot: "shot-caption",
        isCommand: !effectiveShot.caption && agent.stage === "command"
      });
    } else {
      cancelShotFullUpgrade();
      shotThumbLink.hidden = true;
      var shortNoShotCap = "";
      var fullNoShotCap = "";
      if (kind === "question") {
        if (agent.activity) {
          shortNoShotCap = "Waiting for user \u00b7 " + agent.activity;
          fullNoShotCap = "Waiting for user \u00b7 " + (activityExpandText(agent) || agent.activity);
        } else {
          shortNoShotCap = "Agent asked a question \u2014 waiting for your answer";
          fullNoShotCap = shortNoShotCap;
        }
      } else if (kind === "start") {
        shortNoShotCap = formatStartCaption(agent);
        fullNoShotCap = formatStartCaptionFull(agent, shortNoShotCap);
      } else if (kind === "done") {
        shortNoShotCap = (agent.status_label || "Completed") + " in " + (agent.duration_label || "0s");
        fullNoShotCap = shortNoShotCap;
      } else {
        shortNoShotCap = agent.activity || agent.stage_label || "Working";
        fullNoShotCap = agent.activity ? (activityExpandText(agent) || shortNoShotCap) : shortNoShotCap;
      }
      configureExpandableText(shotCaption, shotCaptionExpand, shotFoot, {
        key: "shot-caption:" + agent.run_id,
        collapsedText: shortNoShotCap,
        fullText: fullNoShotCap,
        noun: (kind === "done") ? "details" : activityExpandNoun(agent),
        slot: "shot-caption",
        isCommand: kind !== "done" && agent.stage === "command" && !!agent.activity
      });
    }
    shotCaption.removeAttribute("title");

    shotTokens.textContent = agent.token_summary || "0 tokens";
    shotTokens.title = agent.token_detail || "";

    shotPop.hidden = false;
    syncExpandButtons(shotPop);
    scheduleShotPopHide(kind || "shot");
  }

  var userQuestions = [];
  var userQuestionsByID = {};
  var seenUserQuestionIDs = {};
  var pendingUserQuestionSubmits = {};
  var userQuestionErrors = {};
  var optimisticResolvedQuestions = {};
  var userQuestionDrafts = {};
  var QUESTION_HANDOFF_SUPPRESS_MS = 90000;
  var QUESTION_ANSWERED_TRACK_MS = 60000;
  var serverClockOffsetMs = 0;
  var handedOffQuestionRuns = {};
  var answeredUserQuestionIDs = {};
  var clientExpiredUserQuestionIDs = {};
  var flashQuestionID = "";
  var flashQuestionRenderSig = "";

  function isUserQuestionExpired(q, now) {
    if (!q) return false;
    var expSec = Number(q.expires_unix);
    if (!isFinite(expSec) || expSec <= 0) return false;
    var t = typeof now === "number" ? now : Date.now();
    var offset = (typeof serverClockOffsetMs === "number" && isFinite(serverClockOffsetMs)) ? serverClockOffsetMs : 0;
    return (t + offset) >= (expSec * 1000);
  }

  function isUserQuestionActive(q, now) {
    if (!q || !q.id) return false;
    var t = typeof now === "number" ? now : Date.now();
    var opt = optimisticResolvedQuestions[q.id];
    if (opt && opt.until > t) return false;
    if (q.status !== "pending") return false;
    if (typeof isUserQuestionExpired === "function" && isUserQuestionExpired(q, t)) return false;
    return true;
  }

  function isShowingActiveUserQuestionPop() {
    if (!shotPop || shotPop.hidden) return false;
    if (shotPop.getAttribute("data-flash-kind") !== "user_question") return false;
    if (!flashQuestionID) return false;
    var q = userQuestionsByID[flashQuestionID];
    return !!(q && isUserQuestionActive(q));
  }

  function questionRunHandoffKeys(item) {
    if (!item || typeof item !== "object") return [];
    var keys = [];
    var rid = String(item.run_id || "").trim();
    var sid = String(item.share_id || "").trim();
    if (rid) keys.push("run:" + rid);
    if (sid && sid !== rid) keys.push("run:" + sid);
    if (keys.length === 0) {
      var sess = String(item.session_id || "").trim();
      if (sess) keys.push("sess:" + sess);
    }
    return keys;
  }

  function markQuestionRunHandedOff(item, now) {
    if (typeof handedOffQuestionRuns !== "object" || !handedOffQuestionRuns) return;
    var t = typeof now === "number" ? now : Date.now();
    var suppressMs = typeof QUESTION_HANDOFF_SUPPRESS_MS === "number" ? QUESTION_HANDOFF_SUPPRESS_MS : 90000;
    var until = t + suppressMs;
    var keys = questionRunHandoffKeys(item);
    for (var i = 0; i < keys.length; i++) {
      handedOffQuestionRuns[keys[i]] = until;
    }
  }

  function clearQuestionRunHandedOff(item) {
    if (typeof handedOffQuestionRuns !== "object" || !handedOffQuestionRuns || !item) return;
    var rid = String(item.run_id || "").trim();
    var sid = String(item.share_id || "").trim();
    var sess = String(item.session_id || "").trim();
    if (rid) delete handedOffQuestionRuns["run:" + rid];
    if (sid) delete handedOffQuestionRuns["run:" + sid];
    if (sess) delete handedOffQuestionRuns["sess:" + sess];
  }

  function isQuestionRunHandedOff(agent, now) {
    if (typeof handedOffQuestionRuns !== "object" || !handedOffQuestionRuns || !agent) return false;
    var t = typeof now === "number" ? now : Date.now();
    var checks = [];
    var rid = String(agent.run_id || "").trim();
    var sid = String(agent.share_id || "").trim();
    var sess = String(agent.session_id || "").trim();
    if (rid) checks.push("run:" + rid);
    if (sid && sid !== rid) checks.push("run:" + sid);
    if (sess) checks.push("sess:" + sess);
    for (var i = 0; i < checks.length; i++) {
      var until = handedOffQuestionRuns[checks[i]];
      if (until && until > t) return true;
      if (until && until <= t) delete handedOffQuestionRuns[checks[i]];
    }
    return false;
  }

  function hasActiveUserQuestionForAgent(agent, now) {
    if (!agent) return false;
    var t = typeof now === "number" ? now : Date.now();
    var rid = String(agent.run_id || "").trim();
    var sid = String(agent.share_id || "").trim();
    var sess = String(agent.session_id || "").trim();
    for (var i = 0; i < userQuestions.length; i++) {
      var q = userQuestions[i];
      if (!isUserQuestionActive(q, t)) continue;
      if (rid && (q.run_id === rid || q.share_id === rid)) return true;
      if (sid && (q.run_id === sid || q.share_id === sid)) return true;
      if (!q.run_id && !q.share_id && sess && q.session_id === sess) return true;
    }
    return false;
  }

  function getActiveUserQuestions() {
    var out = [];
    for (var i = 0; i < userQuestions.length; i++) {
      if (isUserQuestionActive(userQuestions[i])) out.push(userQuestions[i]);
    }
    return out;
  }

  function userQuestionToRailAgent(q) {
    var firstQ = (q && Array.isArray(q.questions) && q.questions[0] && q.questions[0].question) ? q.questions[0].question : (q && q.title) || "Question waiting for your answer";
    return {
      run_id: "uq:" + q.id,
      is_user_question_synthetic: true,
      user_question_id: q.id,
      session_id: q.session_id || ("uq:" + q.id),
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
      step_url: q.open_url || "/app/runs",
      run_url: q.open_url || "/app/runs",
      harness: q.harness || "",
      git_repo: q.repo || "",
      hostname: q.hostname || "",
      progress: 0,
      token_summary: ""
    };
  }

  function getUserQuestionDraft(qid) {
    if (!userQuestionDrafts[qid]) {
      userQuestionDrafts[qid] = { selected: {}, other: {} };
    }
    return userQuestionDrafts[qid];
  }

  function getPageCSRFToken() {
    var el = document.getElementById("live-notif-csrf");
    if (el && el.value) return el.value;
    var card = document.getElementById("live-overlay-settings");
    if (card && card.getAttribute("data-ui-csrf")) return card.getAttribute("data-ui-csrf");
    return "";
  }

  function extractQuestionConversationID(sessionId) {
    var sid = String(sessionId || "").trim();
    if (!sid) return "";
    var low = sid.toLowerCase();
    var prefixes = [
      "cursor-agent-",
      "codex-agent-",
      "claude-agent-",
      "gemini-agent-",
      "openrouter-agent-",
      "grok-agent-",
      "grok-cloud-"
    ];
    for (var i = 0; i < prefixes.length; i++) {
      var pfx = prefixes[i];
      if (low.indexOf(pfx) === 0 && sid.length > pfx.length) {
        var rest = sid.slice(pfx.length).trim();
        return /^[A-Za-z0-9._-]{3,128}$/.test(rest) ? rest : "";
      }
    }
    return "";
  }

  function findAgentForUserQuestion(q) {
    if (!q) return null;
    var runID = String(q.run_id || q.share_id || "").trim();
    var maps = [agentsByID, doneByID, pluginsRunningByID, pluginsDoneByID];
    var i, k;
    if (runID) {
      for (i = 0; i < maps.length; i++) {
        if (maps[i] && maps[i][runID]) return maps[i][runID];
      }
    }
    var sid = String(q.session_id || "").trim();
    if (sid) {
      var best = null;
      var bestTs = -1;
      for (i = 0; i < maps.length; i++) {
        var mp = maps[i];
        if (!mp) continue;
        for (k in mp) {
          if (!Object.prototype.hasOwnProperty.call(mp, k)) continue;
          var a = mp[k];
          if (!a || a.session_id !== sid) continue;
          var ts = Number(a.created_unix_ms || a.live_start_ms || 0);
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
    var linked = findAgentForUserQuestion(q);
    if (linked) {
      var linkedAct = resolveWebHarnessAction(linked);
      if (linkedAct && linkedAct.mode === "open" && linkedAct.href) {
        return linkedAct;
      }
    }
    var qHost = normalizeHostName(q.hostname);
    var myHost = normalizeHostName(effectiveLocalHostname());
    if (qHost && myHost && qHost !== myHost) return null;

    var h = String(q.harness || "").trim().toLowerCase();
    var sid = String(q.session_id || "").trim();
    var sidLow = sid.toLowerCase();
    var convId = extractQuestionConversationID(sid);
    if (!h && !sidLow) return null;
    if (h.indexOf("antigravity-cli") !== -1 || h === "agy-cli" || h === "agy") return null;
    if (h.indexOf("gemini-cli") !== -1 || h.indexOf("geminicli") !== -1 || h.indexOf("copilot") !== -1) return null;

    var href = "";
    if (h.indexOf("antigravity-ide") !== -1) {
      href = convId
        ? ("antigravity-ide://google.google-antigravity/open-conversation?cascadeId=" + encodeURIComponent(convId) + "&path=" + encodeURIComponent("/c/" + convId))
        : "antigravity-ide://";
    } else if (h.indexOf("antigravity") !== -1 || (!h && sidLow.indexOf("gemini-agent-") === 0)) {
      href = convId ? ("antigravity://c/" + encodeURIComponent(convId)) : "antigravity://";
    } else if (h.indexOf("cursor") !== -1 || sidLow.indexOf("cursor-agent-") === 0) {
      href = "cursor://";
    } else if (h.indexOf("codex") !== -1 || sidLow.indexOf("codex-agent-") === 0) {
      href = convId ? ("codex://threads/" + encodeURIComponent(convId)) : "codex://";
    } else if (h === "claude-desktop") {
      href = "claude://";
    } else if (h.indexOf("cline") !== -1 || sidLow.indexOf("openrouter-agent-") === 0) {
      href = "vscode://saoudrizwan.claude-dev";
    } else if (h.indexOf("vscode") !== -1 || h === "vs-code" || h === "code") {
      href = "vscode://";
    }
    var safe = safeHarnessHref(href);
    if (!safe) return null;
    return { mode: "open", href: safe, newTab: false };
  }

  function openResolvedUserQuestionHarness(action) {
    if (!action || action.mode !== "open" || !action.href) return;
    var safe = safeHarnessHref(action.href);
    if (!safe) return;
    if (action.newTab || safe.indexOf("https://") === 0) {
      try { window.open(safe, "_blank", "noopener,noreferrer"); } catch (e) {}
      return;
    }
    if (!tryOpenLocalServerHarness(safe)) {
      try { window.location.href = safe; } catch (e) {}
    }
  }

  function submitUserQuestionAnswer(q, answers, cancel, opts) {
    if (!q || !q.id) return;
    var qid = q.id;
    if (pendingUserQuestionSubmits[qid]) return;
    var shouldOpenHarness = !!(cancel && opts && opts.openHarness);
    var openAction = shouldOpenHarness ? resolveUserQuestionHarnessAction(q) : null;
    pendingUserQuestionSubmits[qid] = cancel ? "cancel" : "submit";
    delete userQuestionErrors[qid];
    renderAll(true);
    syncOpenUserQuestionShotPop();

    var headers = { "Content-Type": "application/json", "Accept": "application/json" };
    var csrf = getPageCSRFToken();
    if (csrf) headers["X-CSRF-Token"] = csrf;

    fetch("/api/questions/" + encodeURIComponent(qid) + "/answer", {
      method: "POST",
      credentials: "same-origin",
      headers: headers,
      body: JSON.stringify({ answers: answers || [], cancel: !!cancel })
    })
      .then(function (res) {
        return res.text().then(function (txt) {
          var body = null;
          try { body = txt ? JSON.parse(txt) : null; } catch (e) {}
          if (!res.ok) throw new Error((body && (body.error || body.message)) || ("HTTP " + res.status));
          return body;
        });
      })
      .then(function () {
        delete pendingUserQuestionSubmits[qid];
        delete userQuestionDrafts[qid];
        var resolvedAt = Date.now();
        optimisticResolvedQuestions[qid] = { until: resolvedAt + 12000 };
        if (cancel) {
          if (typeof markQuestionRunHandedOff === "function") {
            markQuestionRunHandedOff(q, resolvedAt);
          }
        } else {
          if (typeof answeredUserQuestionIDs === "object" && answeredUserQuestionIDs) {
            var trackMs = typeof QUESTION_ANSWERED_TRACK_MS === "number" ? QUESTION_ANSWERED_TRACK_MS : 60000;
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
        if (shouldOpenHarness && openAction) {
          openResolvedUserQuestionHarness(openAction);
        }
        if (typeof window !== "undefined" && typeof window.dispatchEvent === "function") {
          try { window.dispatchEvent(new CustomEvent("step23:question-answered", { detail: { id: qid, cancel: !!cancel } })); } catch (e) {}
        }
      })
      .catch(function (err) {
        delete pendingUserQuestionSubmits[qid];
        userQuestionErrors[qid] = {
          msg: (err && err.message) || "Could not submit answer",
          until: Date.now() + 8000
        };
        renderAll(true);
        syncOpenUserQuestionShotPop();
      });
  }

  function renderUserQuestionCard(q, opts) {
    var context = (opts && opts.context) || "panel";
    var now = Date.now();
    var qid = q.id;
    var items = Array.isArray(q.questions) ? q.questions : [];
    var draft = getUserQuestionDraft(qid);
    var busyMode = pendingUserQuestionSubmits[qid] || "";
    var isBusy = !!busyMode;
    var errObj = userQuestionErrors[qid];
    var errMsg = (errObj && errObj.until > now) ? errObj.msg : "";
    var singleQuickClick = items.length === 1 && !items[0].multi_select && Array.isArray(items[0].options) && items[0].options.length > 0;

    var card = document.createElement("div");
    card.className = "uq-card" + (isBusy ? " is-busy" : "");
    card.setAttribute("data-uq-card", qid);
    card.setAttribute("data-uq-context", context);

    var head = document.createElement("div");
    head.className = "uq-head";
    var badges = document.createElement("div");
    badges.className = "uq-badges";

    var pill = document.createElement("span");
    pill.className = "uq-pill";
    pill.textContent = "QUESTION";
    badges.appendChild(pill);

    if (q.harness) {
      var hPill = document.createElement("span");
      hPill.className = "uq-meta-pill";
      hPill.textContent = q.harness;
      badges.appendChild(hPill);
    }
    if (q.repo) {
      var rPill = document.createElement("span");
      rPill.className = "uq-meta-pill";
      rPill.textContent = q.repo;
      badges.appendChild(rPill);
    }
    head.appendChild(badges);

    var dismissBtn = document.createElement("button");
    dismissBtn.type = "button";
    dismissBtn.className = "uq-dismiss-btn";
    dismissBtn.setAttribute("data-uq-cancel", qid);
    dismissBtn.title = "Dismiss and answer in harness";
    dismissBtn.setAttribute("aria-label", "Dismiss and answer in harness");
    dismissBtn.disabled = isBusy;
    dismissBtn.textContent = "\u00d7";
    dismissBtn.addEventListener("click", function (ev) {
      ev.preventDefault();
      ev.stopPropagation();
      submitUserQuestionAnswer(q, [], true);
    });
    head.appendChild(dismissBtn);
    card.appendChild(head);

    if (q.title) {
      var titleEl = document.createElement("div");
      titleEl.className = "uq-title";
      titleEl.textContent = q.title;
      card.appendChild(titleEl);
    }

    var collectAnswers = function () {
      var out = [];
      for (var ii = 0; ii < items.length; ii++) {
        var it = items[ii];
        var selMap = draft.selected[it.id] || {};
        var selList = [];
        if (Array.isArray(it.options)) {
          for (var oi = 0; oi < it.options.length; oi++) {
            if (selMap[it.options[oi]]) selList.push(it.options[oi]);
          }
        }
        var otherVal = String(draft.other[it.id] || "").trim();
        if (selList.length > 0 || otherVal) {
          out.push({ question_id: it.id, selected: selList, other: otherVal });
        }
      }
      return out;
    };

    for (var qi = 0; qi < items.length; qi++) {
      (function (item) {
        var itemEl = document.createElement("div");
        itemEl.className = "uq-item";
        itemEl.setAttribute("data-uq-item", item.id);

        if (item.header) {
          var hdr = document.createElement("div");
          hdr.className = "uq-item-header";
          hdr.textContent = item.header;
          itemEl.appendChild(hdr);
        }

        var promptEl = document.createElement("p");
        promptEl.className = "uq-question-text";
        promptEl.textContent = item.question;
        itemEl.appendChild(promptEl);

        var optsList = Array.isArray(item.options) ? item.options : [];
        if (optsList.length > 0) {
          var optsWrap = document.createElement("div");
          optsWrap.className = "uq-options";
          if (!draft.selected[item.id]) draft.selected[item.id] = {};

          for (var oi = 0; oi < optsList.length; oi++) {
            (function (optLabel) {
              var btn = document.createElement("button");
              btn.type = "button";
              var isSel = !!draft.selected[item.id][optLabel];
              btn.className = "uq-opt-btn" + (isSel ? " is-selected" : "") + (item.multi_select ? " is-multi" : "");
              btn.setAttribute("data-uq-option", optLabel);
              btn.setAttribute("aria-pressed", isSel ? "true" : "false");
              btn.disabled = isBusy;
              btn.textContent = optLabel;
              btn.addEventListener("click", function (ev) {
                ev.preventDefault();
                ev.stopPropagation();
                if (isBusy) return;
                if (singleQuickClick) {
                  draft.selected[item.id] = {};
                  draft.selected[item.id][optLabel] = true;
                  submitUserQuestionAnswer(q, [{ question_id: item.id, selected: [optLabel], other: String(draft.other[item.id] || "").trim() }], false);
                  return;
                }
                if (item.multi_select) {
                  draft.selected[item.id][optLabel] = !draft.selected[item.id][optLabel];
                } else {
                  draft.selected[item.id] = {};
                  draft.selected[item.id][optLabel] = true;
                }
                btn.classList.toggle("is-selected", !!draft.selected[item.id][optLabel]);
                btn.setAttribute("aria-pressed", draft.selected[item.id][optLabel] ? "true" : "false");
                if (!item.multi_select) {
                  var sibs = optsWrap.querySelectorAll(".uq-opt-btn");
                  for (var si = 0; si < sibs.length; si++) {
                    if (sibs[si] !== btn) {
                      sibs[si].classList.remove("is-selected");
                      sibs[si].setAttribute("aria-pressed", "false");
                    }
                  }
                }
              });
              optsWrap.appendChild(btn);
            })(optsList[oi]);
          }
          itemEl.appendChild(optsWrap);
        }

        if (item.allow_other !== false || optsList.length === 0) {
          var otherRow = document.createElement("div");
          otherRow.className = "uq-other-row";
          var input = document.createElement("input");
          input.type = "text";
          input.className = "uq-other-input";
          input.setAttribute("data-uq-other", item.id);
          input.placeholder = item.placeholder || (optsList.length > 0 ? "Or type a custom answer\u2026" : "Type your answer\u2026");
          input.value = draft.other[item.id] || "";
          input.disabled = isBusy;
          input.addEventListener("input", function () {
            draft.other[item.id] = input.value;
          });
          input.addEventListener("keydown", function (ev) {
            if (ev.key === "Enter" && !ev.shiftKey) {
              ev.preventDefault();
              ev.stopPropagation();
              var ans = collectAnswers();
              if (ans.length > 0) submitUserQuestionAnswer(q, ans, false);
            }
          });
          otherRow.appendChild(input);

          if (singleQuickClick || (items.length === 1 && optsList.length === 0)) {
            var sendBtn = document.createElement("button");
            sendBtn.type = "button";
            sendBtn.className = "uq-send-btn";
            sendBtn.setAttribute("data-uq-submit", qid);
            sendBtn.disabled = isBusy;
            sendBtn.textContent = busyMode === "submit" ? "Sending\u2026" : "Send";
            sendBtn.addEventListener("click", function (ev) {
              ev.preventDefault();
              ev.stopPropagation();
              var ans = collectAnswers();
              if (ans.length === 0) {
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
      })(items[qi]);
    }

    var footer = document.createElement("div");
    footer.className = "uq-footer";
    if (!singleQuickClick && !(items.length === 1 && (!items[0].options || items[0].options.length === 0))) {
      var submitAllBtn = document.createElement("button");
      submitAllBtn.type = "button";
      submitAllBtn.className = "uq-submit-btn";
      submitAllBtn.setAttribute("data-uq-submit", qid);
      submitAllBtn.disabled = isBusy;
      submitAllBtn.textContent = busyMode === "submit" ? "Sending\u2026" : (items.length > 1 ? "Send answers" : "Send answer");
      submitAllBtn.addEventListener("click", function (ev) {
        ev.preventDefault();
        ev.stopPropagation();
        var ans = collectAnswers();
        if (ans.length === 0) {
          userQuestionErrors[qid] = { msg: "Select an option or enter a response first.", until: Date.now() + 5000 };
          renderAll(true);
          syncOpenUserQuestionShotPop();
          return;
        }
        submitUserQuestionAnswer(q, ans, false);
      });
      footer.appendChild(submitAllBtn);
    }
    var harnessFallbackLabel = (function (raw) {
      var h = String(raw || "").trim().toLowerCase();
      if (!h) return "Answer in harness";
      if (h.indexOf("antigravity") !== -1) return "Answer in Antigravity";
      if (h.indexOf("claude") !== -1) return "Answer in Claude Code";
      if (h.indexOf("cursor") !== -1) return "Answer in Cursor";
      if (h.indexOf("codex") !== -1) return "Answer in Codex";
      if (h.indexOf("gemini") !== -1) return "Answer in Gemini CLI";
      if (h.indexOf("copilot") !== -1) return "Answer in Copilot";
      if (h.indexOf("cline") !== -1) return "Answer in Cline";
      return "Answer in harness";
    })(q.harness);
    var harnessBtn = document.createElement("button");
    harnessBtn.type = "button";
    harnessBtn.className = "uq-harness-btn";
    harnessBtn.setAttribute("data-uq-fallback", qid);
    harnessBtn.disabled = isBusy;
    harnessBtn.title = "Close here, switch to your coding harness, and re-ask directly there";
    harnessBtn.textContent = busyMode === "cancel" ? "Moving\u2026" : harnessFallbackLabel;
    harnessBtn.addEventListener("click", function (ev) {
      ev.preventDefault();
      ev.stopPropagation();
      submitUserQuestionAnswer(q, [], true, { openHarness: true });
    });
    footer.appendChild(harnessBtn);
    if (q.open_url) {
      var openLink = document.createElement("a");
      openLink.className = "uq-open-link";
      openLink.href = safeHref(q.open_url);
      openLink.textContent = "Open run \u2192";
      footer.appendChild(openLink);
    }
    if (footer.childNodes.length > 0) {
      card.appendChild(footer);
    }

    if (errMsg) {
      var errEl = document.createElement("div");
      errEl.className = "uq-error";
      errEl.setAttribute("role", "alert");
      errEl.textContent = errMsg;
      card.appendChild(errEl);
    }

    return card;
  }

  function userQuestionCardRenderSig(q, now) {
    if (!q || !q.id) return "";
    var t = typeof now === "number" ? now : Date.now();
    var busyMode = pendingUserQuestionSubmits[q.id] || "";
    var errObj = userQuestionErrors[q.id];
    var errMsg = (errObj && errObj.until > t) ? errObj.msg : "";
    var items = Array.isArray(q.questions) ? q.questions : [];
    var qParts = [];
    for (var i = 0; i < items.length; i++) {
      var item = items[i];
      qParts.push([
        item && item.id,
        item && item.header,
        item && item.question,
        item && item.multi_select ? "1" : "0",
        item && item.allow_other === false ? "0" : "1",
        item && item.placeholder,
        Array.isArray(item && item.options) ? item.options.join("\x1f") : ""
      ].join("\x1e"));
    }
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
      qParts.join("\x1d")
    ].join("|");
  }

  function showUserQuestionFlashPop(q) {
    if (!q || !shotPop || !shotQuestionEl) return;
    if (!canShowQuestionPopup()) return;
    if (!isUserQuestionActive(q)) return;
    if (!shotPop.hidden && shotPop.getAttribute("data-flash-kind") === "user_question" && flashQuestionID === q.id) {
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
    flashQuestionID = q.id;
    flashRunID = q.run_id || ("uq:" + q.id);
    shotPop.setAttribute("data-flash-kind", "user_question");
    shotPop.setAttribute("data-pop-tone", "waiting");
    shotPop.classList.toggle("is-flash-red", prefs.questionSurfaceFlashEnabled === true);
    var headTitle = q.title || q.session_title || "Agent is asking a question";
    shotTitle.removeAttribute("data-full-prompt");
    configureExpandableText(shotTitle, shotTitleExpand, shotHead, {
      key: "shot-title:uq:" + q.id,
      collapsedText: headTitle,
      fullText: headTitle,
      noun: "title",
      slot: "shot-title",
      isCommand: false
    });
    shotDot.className = "agent-dot is-waiting is-flash-red";
    setDotStyle(shotDot, "#ef4444", 100);
    shotThumbLink.hidden = true;
    if (shotFoot) shotFoot.hidden = true;
    if (shotActionsEl) shotActionsEl.hidden = true;
    shotQuestionEl.textContent = "";
    shotQuestionEl.appendChild(renderUserQuestionCard(q, { context: "shot-pop" }));
    shotQuestionEl.hidden = false;
    flashQuestionRenderSig = userQuestionCardRenderSig(q, Date.now());
    shotPop.hidden = false;
    syncExpandButtons(shotPop);
  }

  function syncOpenUserQuestionShotPop() {
    if (!shotPop || shotPop.hidden || shotPop.getAttribute("data-flash-kind") !== "user_question" || !flashQuestionID) return;
    var now = Date.now();
    var q = userQuestionsByID[flashQuestionID];
    if (!q || !isUserQuestionActive(q, now)) {
      hideShotPop();
      return;
    }
    var nextSig = userQuestionCardRenderSig(q, now);
    if (nextSig && nextSig === flashQuestionRenderSig && shotQuestionEl && !shotQuestionEl.hidden && shotQuestionEl.childNodes.length > 0) {
      return;
    }
    // Preserve active input focus if the user is typing in the popup.
    var active = document.activeElement;
    if (active && shotQuestionEl && shotQuestionEl.contains(active) && active.tagName === "INPUT") {
      return;
    }
    if (shotQuestionEl) {
      shotQuestionEl.textContent = "";
      shotQuestionEl.appendChild(renderUserQuestionCard(q, { context: "shot-pop" }));
      shotQuestionEl.hidden = false;
      flashQuestionRenderSig = nextSig;
    }
  }

  if (typeof window !== "undefined" && typeof window.addEventListener === "function") {
    window.addEventListener("step23:question-answered", function (ev) {
      var det = ev && ev.detail;
      if (!det || !det.id) return;
      var qid = det.id;
      var resolvedAt = Date.now();
      optimisticResolvedQuestions[qid] = { until: resolvedAt + 12000 };
      delete userQuestionDrafts[qid];
      var existingQ = userQuestionsByID[qid] || (det.record && det.record.id ? det.record : null);
      if (det.cancel) {
        if (existingQ) markQuestionRunHandedOff(existingQ, resolvedAt);
      } else {
        answeredUserQuestionIDs[qid] = { until: resolvedAt + QUESTION_ANSWERED_TRACK_MS };
        if (existingQ) clearQuestionRunHandedOff(existingQ);
      }
      if (userQuestionsByID[qid]) {
        userQuestionsByID[qid].status = det.cancel ? "canceled" : "answered";
      }
      if (flashQuestionID === qid) hideShotPop();
      renderAll(true);
    });
    window.addEventListener("step23:ask-in-23step-changed", function (ev) {
      var det = ev && ev.detail;
      if (!det || typeof det.enabled !== "boolean" || det.source === "nav") return;
      localAskIn23stepMutatedUntil = Date.now() + 3000;
      var nextPrefs = {};
      for (var k in prefs) {
        if (Object.prototype.hasOwnProperty.call(prefs, k)) nextPrefs[k] = prefs[k];
      }
      nextPrefs.askIn23step = det.enabled;
      applyPreferencesToDom(nextPrefs);
      persistLocalUIPrefs();
      syncUISettingsInputs();
      renderAll(true);
    });
  }

  function ingestUserQuestions(rawList, now) {
    var t = typeof now === "number" ? now : Date.now();
    var prevList = Array.isArray(userQuestions) ? userQuestions : [];
    var list = Array.isArray(rawList) ? rawList : [];
    var nextList = [];
    var nextByID = {};
    var presentIDs = {};
    for (var i = 0; i < list.length; i++) {
      var item = list[i];
      if (!item || !item.id) continue;
      presentIDs[item.id] = true;
      nextList.push(item);
      nextByID[item.id] = item;
    }
    for (var pi = 0; pi < prevList.length; pi++) {
      var prevQ = prevList[pi];
      if (!prevQ || !prevQ.id || prevQ.status !== "pending") continue;
      var nextQ = nextByID[prevQ.id];
      var wasLocallyAnswered = !!(answeredUserQuestionIDs[prevQ.id] && answeredUserQuestionIDs[prevQ.id].until > t);
      var becameInactive = !nextQ || nextQ.status !== "pending" || isUserQuestionExpired(nextQ, t);
      if (becameInactive && !wasLocallyAnswered && (!nextQ || nextQ.status !== "answered")) {
        markQuestionRunHandedOff(prevQ, t);
      }
    }
    for (var ok in optimisticResolvedQuestions) {
      if (Object.prototype.hasOwnProperty.call(optimisticResolvedQuestions, ok)) {
        var opt = optimisticResolvedQuestions[ok];
        if (!presentIDs[ok] || (opt && opt.until <= t)) delete optimisticResolvedQuestions[ok];
      }
    }
    for (var ak in answeredUserQuestionIDs) {
      if (Object.prototype.hasOwnProperty.call(answeredUserQuestionIDs, ak)) {
        var ans = answeredUserQuestionIDs[ak];
        if (!ans || ans.until <= t) delete answeredUserQuestionIDs[ak];
      }
    }
    for (var ek in clientExpiredUserQuestionIDs) {
      if (Object.prototype.hasOwnProperty.call(clientExpiredUserQuestionIDs, ek) && !presentIDs[ek]) {
        delete clientExpiredUserQuestionIDs[ek];
      }
    }
    for (var hk in handedOffQuestionRuns) {
      if (Object.prototype.hasOwnProperty.call(handedOffQuestionRuns, hk) && handedOffQuestionRuns[hk] <= t) {
        delete handedOffQuestionRuns[hk];
      }
    }
    for (var k in userQuestionErrors) {
      if (Object.prototype.hasOwnProperty.call(userQuestionErrors, k) && !presentIDs[k]) {
        delete userQuestionErrors[k];
      }
    }
    for (var dk in userQuestionDrafts) {
      if (Object.prototype.hasOwnProperty.call(userQuestionDrafts, dk) && !presentIDs[dk]) {
        delete userQuestionDrafts[dk];
      }
    }
    userQuestions = nextList;
    userQuestionsByID = nextByID;
  }

  function notifyNewUserQuestions(wasInitialized, now) {
    var t = typeof now === "number" ? now : Date.now();
    var qToPop = null;
    for (var i = 0; i < userQuestions.length; i++) {
      var q = userQuestions[i];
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
    if (qToPop) {
      clearQuestionRunHandedOff(qToPop);
      if (qToPop.run_id && animByID[qToPop.run_id]) {
        animByID[qToPop.run_id].lastPoppedWaitingEventID = "";
      }
      showUserQuestionFlashPop(qToPop);
    } else {
      syncOpenUserQuestionShotPop();
    }
  }

  var lastlooksBySession = {};
  var lastlooksOrder = [];
  var seenPluginStatus = {};

  var PLUGIN_META_FALLBACK = (window.__step23CloudNav && window.__step23CloudNav.pluginMeta) || {};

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
    var vis = String(p.visibility || "private").toLowerCase();
    return vis === "org" || vis === "public";
  }

  function isPluginScopeMuted(p) {
    if (!p || p.is_mine) return false;
    var vis = String(p.visibility || "private").toLowerCase();
    if (vis === "squad" && !notifySquads) return true;
    if (vis === "team" && !notifyTeams) return true;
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
    if (!notifyPlugins) return true;
    return false;
  }

  function normalizePluginItem(raw) {
    if (!raw || !raw.session_id) return null;
    var pid = String(raw.plugin_id || "lastlook").toLowerCase();
    var fb = PLUGIN_META_FALLBACK[pid] || {
      name: raw.plugin_name || pid,
      icon: raw.plugin_icon || "\u2726",
      unit: raw.unit_label || "report",
      verb: "Processing"
    };
    var st = String(raw.status || "ready").toLowerCase();
    var isPend = st === "queued" || st === "processing";
    var stageLbl = raw.stage_label || (st === "queued" ? "Queued" : (isPend ? fb.verb : (st === "failed" ? "Failed" : (fb.name + " ready"))));
    var statusLbl = raw.status_label || (isPend ? fb.verb : (st === "failed" ? "Failed" : (fb.name + " ready")));
    var pBase = (window.__step23CloudNav && window.__step23CloudNav.pluginPathPrefix) || "/app/sessions/";
    var pUrl = raw.plugin_url || raw.lastlook_url || (pBase + encodeURIComponent(pid) + "/" + encodeURIComponent(raw.session_id));
    var sUrl = raw.session_url || ("/app/sessions/" + encodeURIComponent(raw.session_id));
    return {
      id: raw.id || (pid + ":" + raw.session_id),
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
      session_url: sUrl,
      visibility: String(raw.visibility || "private").toLowerCase(),
      is_mine: !!raw.is_mine,
      owner_email: raw.owner_email || "",
      updated_at: raw.updated_at || "",
      updated_unix_ms: Number(raw.updated_unix_ms) || 0
    };
  }

  function normalizeIncomingPlugins(payload) {
    var out = [];
    var i, norm;
    if (Array.isArray(payload.plugins) && (payload.plugins.length > 0 || !Array.isArray(payload.lastlooks) || payload.lastlooks.length === 0)) {
      for (i = 0; i < payload.plugins.length; i++) {
        norm = normalizePluginItem(payload.plugins[i]);
        if (norm && !isPluginHiddenByScope(norm)) out.push(norm);
      }
      return out;
    }
    if (Array.isArray(payload.lastlooks)) {
      for (i = 0; i < payload.lastlooks.length; i++) {
        var c = payload.lastlooks[i];
        if (!c) continue;
        norm = normalizePluginItem({
          id: "lastlook:" + c.session_id,
          plugin_id: "lastlook",
          session_id: c.session_id,
          title: c.title,
          status: c.status,
          verdict: c.verdict,
          tldr: c.tldr,
          lastlook_url: c.lastlook_url,
          session_url: c.session_url,
          visibility: c.visibility,
          is_mine: c.is_mine,
          owner_email: c.owner_email,
          updated_at: c.updated_at,
          updated_unix_ms: c.updated_unix_ms
        });
        if (norm && !isPluginHiddenByScope(norm)) out.push(norm);
      }
    }
    return out;
  }

  function formatPluginVerdictSummary(p) {
    if (!p) return "";
    var parts = [];
    if (p.has_score && p.status === "ready") parts.push(p.score + "/100");
    if (p.verdict) parts.push(p.verdict);
    return parts.join(" \u00b7 ");
  }

  var PLUGIN_PURPOSE_BY_ID = (window.__step23CloudNav && window.__step23CloudNav.pluginPurpose) || {};

  function pluginTooltipForItem(p) {
    if (!p) return "";
    var name = p.plugin_name || p.plugin_id || "Plugin";
    var purpose = PLUGIN_PURPOSE_BY_ID[String(p.plugin_id || "").toLowerCase()] || "Post-session plugin";
    if (isPluginRunning(p)) {
      return name + " (Running) \u2014 " + purpose;
    }
    var vs = formatPluginVerdictSummary(p);
    var head = vs ? (name + " (" + vs + ")") : name;
    return head + " \u2014 Open result \u00b7 " + purpose;
  }

  function pluginPillBadgeTooltip(p) {
    if (!p) return "";
    var name = p.plugin_name || p.plugin_id || "Plugin";
    var purpose = PLUGIN_PURPOSE_BY_ID[String(p.plugin_id || "").toLowerCase()] || "Post-session Marketplace plugin";
    return name + " \u2014 " + purpose;
  }

  function formatPluginActionPillText(p, includeName) {
    if (!p) return "Open \u2192";
    if (isPluginRunning(p)) return "\u27f3 Ready soon\u2026";
    if (p.status === "failed") return "Failed \u2192";
    var icon = p.plugin_icon || "\u2726";
    var scorePart = p.has_score ? (" \u00b7 " + p.score) : "";
    if (includeName) {
      return icon + " " + p.plugin_name + scorePart + " \u2192";
    }
    return icon + (p.has_score ? (" " + p.score + "/100") : " Open") + " \u2192";
  }

  function pluginToRailAgent(p) {
    if (!p) return null;
    var isPend = isPluginRunning(p);
    var isErr = p.status === "failed";
    var vs = formatPluginVerdictSummary(p);
    var href = safeHref(p.plugin_url);
    return {
      run_id: "plugin:" + pluginItemKey(p),
      is_plugin_item: true,
      session_id: p.session_id,
      label: (p.plugin_icon || "\u2726") + " " + p.plugin_name + " \u00b7 " + (p.title || p.session_id),
      prompt: p.summary || p.title || p.session_id,
      run_url: href,
      step_url: href,
      visibility: p.visibility || "private",
      is_mine: !!p.is_mine,
      running: isPend,
      finalized: !isPend,
      status: isPend ? "running" : (isErr ? "error" : "completed"),
      status_label: p.status_label || (isPend ? "Processing" : "Ready"),
      stage: p.status === "queued" ? "starting" : (isPend ? "responding" : (isErr ? "error" : "completed")),
      stage_label: p.stage_label || p.plugin_name,
      stage_color: resolvePluginDotColor(p),
      thinking_level: "medium",
      thinking_label: p.plugin_name,
      progress: isPend ? (p.status === "queued" ? 15 : 55) : 100,
      progress_ceiling: isPend ? (p.status === "queued" ? 40 : 85) : 100,
      activity: p.summary || vs || "",
      duration_label: isPend ? "Active" : "Ready",
      token_summary: vs || p.plugin_name,
      token_detail: ""
    };
  }

  function showPluginFlashPop(p) {
    if (!p || !prefs.shotPopupEnabled || isPluginQuiet(p) || isPrivatePopupMuted(p)) return;
    if (isShowingActiveUserQuestionPop()) return;
    var isReady = p.status === "ready";
    var isErr = p.status === "failed";
    if (isReady || isErr) {
      if (!canShowDonePopup()) return;
    } else if (!canShowStartPopup()) {
      return;
    }
    cancelShotFullUpgrade();
    flashQuestionID = "";
    flashQuestionRenderSig = "";
    if (shotQuestionEl) {
      shotQuestionEl.textContent = "";
      shotQuestionEl.hidden = true;
    }
    if (shotFoot) shotFoot.hidden = false;
    if (shotActionsEl) shotActionsEl.hidden = false;
    var nextPluginFlashID = "plugin:" + pluginItemKey(p);
    var sameOpenPlugin = !shotPop.hidden && flashRunID === nextPluginFlashID;
    if (flashRunID !== nextPluginFlashID) clearShotPopExpanded();
    flashRunID = nextPluginFlashID;
    shotPop.classList.remove("is-flash-red");
    shotPop.setAttribute("data-flash-kind", (isReady || isErr) ? "done" : "start");
    var href = safeHref(p.plugin_url);
    var pTitleText = (isReady
      ? ((p.plugin_icon || "\u2726") + " " + p.plugin_name + " ready: ")
      : (isErr
        ? ((p.plugin_icon || "\u2726") + " " + p.plugin_name + " failed: ")
        : ("\u27f3 " + p.plugin_name + " requested: "))) + (p.title || p.session_id);
    shotTitle.removeAttribute("data-full-prompt");
    configureExpandableText(shotTitle, shotTitleExpand, shotHead, {
      key: "shot-title:" + nextPluginFlashID,
      collapsedText: pTitleText,
      fullText: pTitleText,
      noun: "title",
      slot: "shot-title",
      isCommand: false
    });
    shotLink.textContent = isReady ? (p.plugin_name + " \u2192") : (isErr ? "Inspect \u2192" : "Ready soon\u2026");
    shotLink.href = href;
    shotLink.hidden = false;
    applyWebHarnessAnchor(shotHarness, null, true);
    applyWebHarnessCliCopyBtn(shotHarnessCli, null);
    syncShotPopDot(pluginToRailAgent(p), Date.now(), { opening: !sameOpenPlugin });
    shotThumbLink.hidden = true;
    var vs = formatPluginVerdictSummary(p);
    var pCapText = isReady
      ? ((vs ? (vs + (p.summary ? " \u00b7 " : "")) : "") + (p.summary || (p.plugin_name + " " + (p.unit_label || "report") + " is ready to review")))
      : (isErr ? (p.summary || (p.plugin_name + " failed")) : (p.stage_label + " \u2014 it will be ready soon"));
    configureExpandableText(shotCaption, shotCaptionExpand, shotFoot, {
      key: "shot-caption:" + nextPluginFlashID,
      collapsedText: pCapText,
      fullText: pCapText,
      noun: "details",
      slot: "shot-caption",
      isCommand: false
    });
    shotCaption.removeAttribute("title");
    shotTokens.textContent = isReady ? (vs || p.plugin_name) : p.stage_label;
    shotTokens.title = "";
    shotPop.hidden = false;
    syncExpandButtons(shotPop);
    scheduleShotPopHide((isReady || isErr) ? "done" : "start");
  }

  function syncOpenPluginFlashPop(p, now) {
    if (!p || !shotPop || shotPop.hidden) return;
    if (shotPop.getAttribute("data-flash-kind") === "user_question") return;
    var railID = "plugin:" + pluginItemKey(p);
    if (flashRunID !== railID) return;
    if (isPluginQuiet(p) || isPrivatePopupMuted(p)) {
      hideShotPop();
      return;
    }
    var isReady = p.status === "ready";
    var isErr = p.status === "failed";
    if (shotPop.getAttribute("data-flash-kind") === "done" && isPluginRunning(p)) {
      hideShotPop();
      return;
    }
    var href = safeHref(p.plugin_url);
    shotLink.href = href;
    shotLink.textContent = isReady ? (p.plugin_name + " \u2192") : (isErr ? "Inspect \u2192" : "Ready soon\u2026");
    var vs = formatPluginVerdictSummary(p);
    var pCapText = isReady
      ? ((vs ? (vs + (p.summary ? " \u00b7 " : "")) : "") + (p.summary || (p.plugin_name + " " + (p.unit_label || "report") + " is ready to review")))
      : (isErr ? (p.summary || (p.plugin_name + " failed")) : (p.stage_label + " \u2014 it will be ready soon"));
    configureExpandableText(shotCaption, shotCaptionExpand, shotFoot, {
      key: "shot-caption:" + railID,
      collapsedText: pCapText,
      fullText: pCapText,
      noun: "details",
      slot: "shot-caption",
      isCommand: false
    });
    shotCaption.removeAttribute("title");
    shotTokens.textContent = isReady ? (vs || p.plugin_name) : p.stage_label;
    shotTokens.title = "";
    syncShotPopDot(pluginToRailAgent(p), now, { opening: false });
    syncExpandButtons(shotPop);
  }

  function showQuotaFlashPop(quota) {
    if (!quota) return;
    if (isShowingActiveUserQuestionPop()) return;
    cancelShotFullUpgrade();
    clearPopToneTransition();
    clearDotToneTransition(shotDot);
    if (shotDot) shotDot.removeAttribute("data-dot-tone");
    flashQuestionID = "";
    flashQuestionRenderSig = "";
    if (shotQuestionEl) {
      shotQuestionEl.textContent = "";
      shotQuestionEl.hidden = true;
    }
    if (shotFoot) shotFoot.hidden = false;
    if (shotActionsEl) shotActionsEl.hidden = false;
    if (flashRunID !== "__quota__") clearShotPopExpanded();
    flashRunID = "__quota__";
    shotPop.classList.remove("is-flash-red");
    shotPop.removeAttribute("data-pop-tone");
    shotPop.setAttribute("data-flash-kind", "quota");
    var href = safeHref(quota.upgrade_url || (window.__step23CloudNav && window.__step23CloudNav.billingUrl) || "/app/runs");
    var qTitleText = quota.blocked_label ? ("Run paused \u00b7 " + quota.blocked_label) : "Monthly run limit reached";
    shotTitle.removeAttribute("data-full-prompt");
    configureExpandableText(shotTitle, shotTitleExpand, shotHead, {
      key: "shot-title:__quota__",
      collapsedText: qTitleText,
      fullText: qTitleText,
      noun: "title",
      slot: "shot-title",
      isCommand: false
    });
    shotLink.textContent = "Upgrade \u2192";
    shotLink.href = href;
    shotLink.hidden = false;
    applyWebHarnessAnchor(shotHarness, null, true);
    applyWebHarnessCliCopyBtn(shotHarnessCli, null);
    shotDot.className = "agent-dot is-error";
    setDotStyle(shotDot, "#f87171", 100);
    shotThumbLink.hidden = true;
    var qCapText = String(quota.monthly_runs || 0) + " / " + String(quota.monthly_limit || 0) + " monthly runs used on " + (quota.plan_name || "Free");
    configureExpandableText(shotCaption, shotCaptionExpand, shotFoot, {
      key: "shot-caption:__quota__",
      collapsedText: qCapText,
      fullText: qCapText,
      noun: "details",
      slot: "shot-caption",
      isCommand: false
    });
    shotCaption.removeAttribute("title");
    shotTokens.textContent = "0 runs left";
    shotTokens.title = "";
    shotPop.hidden = false;
    syncExpandButtons(shotPop);
    scheduleShotPopHide("quota");
  }

  function syncOpenFlashPop(agent) {
    if (shotPop.hidden || !agent || flashRunID !== agent.run_id) return;
    if (shotPop.getAttribute("data-flash-kind") === "user_question") return;
    if (isPrivatePopupMuted(agent)) {
      hideShotPop();
      return;
    }
    shotTokens.textContent = agent.token_summary || "0 tokens";
    shotTokens.title = agent.token_detail || "";
    var nextShotShort = expandedPromptTitle(agent.label, agent.prompt) || "Agent run";
    var nextShotPrompt = agentPromptTooltipText(agent);
    if (nextShotPrompt) shotTitle.setAttribute("data-full-prompt", nextShotPrompt);
    else shotTitle.removeAttribute("data-full-prompt");
    configureExpandableText(shotTitle, shotTitleExpand, shotHead, {
      key: "shot-title:" + agent.run_id,
      collapsedText: nextShotShort,
      fullText: nextShotPrompt || nextShotShort,
      noun: "prompt",
      slot: "shot-title",
      isCommand: false
    });
    var href = resolveAgentStepHref(agent, isAgentWaitingForUser(agent));
    shotLink.href = href;
    var syncAction = resolveWebHarnessAction(agent);
    applyWebHarnessAnchor(shotHarness, syncAction, true);
    applyWebHarnessCliCopyBtn(shotHarnessCli, syncAction);
    if (!shotThumbLink.hidden) shotThumbLink.href = href;
    var syncNow = Date.now();
    var curFlashKind = shotPop.getAttribute("data-flash-kind");
    if (curFlashKind === "done" && agent.running && !agent.finalized) {
      hideShotPop();
      return;
    }
    syncShotPopDot(agent, syncNow, { opening: false });
    if (curFlashKind === "question") {
      if (isAgentWaitingForUser(agent)) {
        shotLink.textContent = questionActionLabel(agent);
        var qCap = agent.activity
          ? ("Waiting for user \u00b7 " + agent.activity)
          : "Agent asked a question \u2014 waiting for your answer";
        var qCapFull = agent.activity
          ? ("Waiting for user \u00b7 " + (activityExpandText(agent) || agent.activity))
          : qCap;
        configureExpandableText(shotCaption, shotCaptionExpand, shotFoot, {
          key: "shot-caption:" + agent.run_id,
          collapsedText: qCap,
          fullText: qCapFull,
          noun: "question",
          slot: "shot-caption",
          isCommand: false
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
          shotLink.textContent = "Open run \u2192";
          var doneFromQCap = (agent.status_label || "Completed") + " in " + (agent.duration_label || "0s");
          configureExpandableText(shotCaption, shotCaptionExpand, shotFoot, {
            key: "shot-caption:" + agent.run_id,
            collapsedText: doneFromQCap,
            fullText: doneFromQCap,
            noun: "details",
            slot: "shot-caption",
            isCommand: false
          });
          shotCaption.removeAttribute("title");
          scheduleShotPopHide(shotPop.getAttribute("data-flash-kind"));
        } else {
          if (!canShowStartPopup()) {
            hideShotPop();
            return;
          }
          shotPop.setAttribute("data-flash-kind", "start");
          shotLink.textContent = "Open run \u2192";
          var startCap = formatStartCaption(agent);
          configureExpandableText(shotCaption, shotCaptionExpand, shotFoot, {
            key: "shot-caption:" + agent.run_id,
            collapsedText: startCap,
            fullText: formatStartCaptionFull(agent, startCap),
            noun: activityExpandNoun(agent),
            slot: "shot-caption",
            isCommand: agent.stage === "command" && !!agent.activity
          });
          shotCaption.removeAttribute("title");
          scheduleShotPopHide("start");
        }
      }
    } else if (curFlashKind === "start" && shotThumbLink.hidden) {
      if (isAgentWaitingForUser(agent)) {
        if (canShowQuestionPopup() && !hasActiveUserQuestionForAgent(agent, syncNow) && !isQuestionRunHandedOff(agent, syncNow)) {
          shotPop.setAttribute("data-flash-kind", "question");
          shotLink.textContent = questionActionLabel(agent);
          shotLink.href = resolveAgentStepHref(agent, true);
          var upCap = agent.activity
            ? ("Waiting for user \u00b7 " + agent.activity)
            : "Agent asked a question \u2014 waiting for your answer";
          var upCapFull = agent.activity
            ? ("Waiting for user \u00b7 " + (activityExpandText(agent) || agent.activity))
            : upCap;
          configureExpandableText(shotCaption, shotCaptionExpand, shotFoot, {
            key: "shot-caption:" + agent.run_id,
            collapsedText: upCap,
            fullText: upCapFull,
            noun: "question",
            slot: "shot-caption",
            isCommand: false
          });
          shotCaption.removeAttribute("title");
          scheduleShotPopHide();
        }
      } else if (agent.finalized) {
        var finCap = (agent.status_label || "Completed") + " in " + (agent.duration_label || "0s");
        configureExpandableText(shotCaption, shotCaptionExpand, shotFoot, {
          key: "shot-caption:" + agent.run_id,
          collapsedText: finCap,
          fullText: finCap,
          noun: "details",
          slot: "shot-caption",
          isCommand: false
        });
        shotCaption.removeAttribute("title");
      } else {
        var prevCfg = shotCaption._expandCfg;
        var prevCap = prevCfg ? prevCfg.collapsedText : (shotCaption.textContent || "");
        var prevCapFull = prevCfg ? prevCfg.fullText : prevCap;
        var nextCap = formatStartCaption(agent);
        var nextCapFull = formatStartCaptionFull(agent, nextCap);
        if (nextCap && (nextCap !== prevCap || nextCapFull !== prevCapFull)) {
          configureExpandableText(shotCaption, shotCaptionExpand, shotFoot, {
            key: "shot-caption:" + agent.run_id,
            collapsedText: nextCap,
            fullText: nextCapFull,
            noun: activityExpandNoun(agent),
            slot: "shot-caption",
            isCommand: agent.stage === "command" && !!agent.activity
          });
          shotCaption.removeAttribute("title");
          var anim = ensureAnim(agent.run_id);
          if (!anim.startUpgraded && agent.stage && agent.stage !== "starting" && agent.stage !== "planning") {
            anim.startUpgraded = true;
            scheduleShotPopHide();
          }
        }
      }
    }
    syncExpandButtons(shotPop);
  }

  function positionDotPopover(anchor) {
    if (!anchor || dotPopover.hidden) return;
    var edge = sanitizeDockEdge(prefs.dockEdge);
    var rect = anchor.getBoundingClientRect();
    var railRect = dockRail ? dockRail.getBoundingClientRect() : rect;
    var popW = dotPopover.offsetWidth || 320;
    var popH = dotPopover.offsetHeight || 156;
    var margin = 12;

    if (edge === "top" || edge === "bottom") {
      var centerX = rect.left + rect.width / 2;
      var left = Math.round(centerX - popW / 2);
      var maxLeft = Math.max(margin, window.innerWidth - popW - margin);
      if (left < margin) left = margin;
      if (left > maxLeft) left = maxLeft;
      dotPopover.style.left = left + "px";
      dotPopover.style.right = "auto";
      if (edge === "top") {
        var topPos = Math.min(
          Math.max(margin, Math.round(railRect.bottom + 8)),
          Math.max(margin, window.innerHeight - popH - margin)
        );
        dotPopover.style.top = topPos + "px";
        dotPopover.style.bottom = "auto";
      } else {
        var bottomPos = Math.min(
          Math.max(margin, Math.round(window.innerHeight - railRect.top + 8)),
          Math.max(margin, window.innerHeight - popH - margin)
        );
        dotPopover.style.top = "auto";
        dotPopover.style.bottom = bottomPos + "px";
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
    var centerY = rect.top + rect.height / 2;
    var top = Math.round(centerY - popH / 2);
    var minTop = 64;
    var maxTop = Math.max(minTop, window.innerHeight - popH - 12);
    if (top < minTop) top = minTop;
    if (top > maxTop) top = maxTop;
    dotPopover.style.top = top + "px";
  }

  function lookupAgent(runID) {
    if (previewAgent && previewAgent.run_id === runID) return previewAgent;
    if (typeof runID === "string" && runID.indexOf("uq:") === 0) {
      var uqID = runID.slice("uq:".length);
      var uqItem = userQuestionsByID[uqID];
      return (uqItem && isUserQuestionActive(uqItem)) ? userQuestionToRailAgent(uqItem) : null;
    }
    if (typeof runID === "string" && runID.indexOf("plugin:") === 0) {
      var pKey = runID.slice("plugin:".length);
      var pItem = pluginsRunningByID[pKey] || pluginsDoneByID[pKey];
      return pItem ? pluginToRailAgent(pItem) : null;
    }
    return agentsByID[runID] || doneByID[runID] || null;
  }

  function isTooltipInPopover() {
    if (tipAnchorEl && dotPopover && dotPopover.contains(tipAnchorEl)) return true;
    var rid = String(tipRunID || "");
    if (dotPopover && !dotPopover.hidden && panel && panel.hidden && tipSlot === "action-tip" && rid.indexOf("bg:") === 0) {
      return true;
    }
    return false;
  }

  function resolvePopoverSession(runID, agent) {
    var allByID = buildAllKnownAgentsMap();
    if (typeof runID === "string" && runID.indexOf("plugin:") === 0) {
      var pKey = runID.slice("plugin:".length);
      var pItem = pluginsRunningByID[pKey] || pluginsDoneByID[pKey];
      if (!pItem) return null;
      var pTab = pluginTabFor(pItem);
      var pRunning = [];
      var pDone = [];
      var sawPlug = false;
      for (var pri = 0; pri < pluginsRunningOrder.length; pri++) {
        var prID = pluginsRunningOrder[pri];
        var rp = pluginsRunningByID[prID];
        if (!rp || pluginTabFor(rp) !== pTab) continue;
        if (prID === pKey) sawPlug = true;
        pRunning.push(rp);
      }
      for (var pdi = 0; pdi < pluginsDoneOrder.length; pdi++) {
        var pdID = pluginsDoneOrder[pdi];
        var dp = pluginsDoneByID[pdID];
        if (!dp || pluginTabFor(dp) !== pTab) continue;
        if (pdID === pKey) sawPlug = true;
        pDone.push(dp);
      }
      if (!sawPlug) {
        if (isPluginRunning(pItem)) pRunning.push(pItem);
        else pDone.push(pItem);
      }
      var pGrouped = groupPluginsIntoSessions(pRunning, pDone, allByID);
      var pAllGroups = pGrouped.runningGroups.concat(pGrouped.doneGroups);
      for (var pgi = 0; pgi < pAllGroups.length; pgi++) {
        if (pAllGroups[pgi].key === pItem.session_id) {
          return { kind: "plugin", tab: pTab, group: pAllGroups[pgi], pluginKey: pKey };
        }
      }
      return null;
    }
    if (!agent) return null;
    if (agent.run_id && !allByID[agent.run_id]) allByID[agent.run_id] = agent;
    var tab = agentTabFor(agent);
    var tabRunning = [];
    var tabDone = [];
    var sawTarget = false;
    if (previewAgent && tab === "live") {
      if (previewAgent.run_id === agent.run_id) sawTarget = true;
      if (previewAgent.running) tabRunning.push(previewAgent);
      else if (previewAgent.finalized) tabDone.push(previewAgent);
    }
    for (var ri = 0; ri < runningOrder.length; ri++) {
      var rID = runningOrder[ri];
      var ra = agentsByID[rID];
      if (!ra || agentTabFor(ra) !== tab) continue;
      if (rID === agent.run_id) sawTarget = true;
      tabRunning.push(ra);
    }
    for (var di = 0; di < doneOrder.length; di++) {
      var dID = doneOrder[di];
      var da = doneByID[dID];
      if (!da || agentTabFor(da) !== tab) continue;
      if (dID === agent.run_id) sawTarget = true;
      tabDone.push(da);
    }
    if (!sawTarget) {
      if (agent.running && !agent.finalized) tabRunning.push(agent);
      else tabDone.push(agent);
    }
    var grouped = groupTabRunsIntoSessions(tabRunning, tabDone, allByID);
    var targetKey = effectiveSessionKey(agent, allByID);
    var allGroups = grouped.runningGroups.concat(grouped.doneGroups);
    for (var gi = 0; gi < allGroups.length; gi++) {
      if (allGroups[gi].key === targetKey) {
        return { kind: "agent", tab: tab, group: allGroups[gi] };
      }
    }
    return null;
  }

  function tagPopoverCompatAttrs(sessLi, runID, resolved) {
    if (!sessLi || !resolved) return;
    function tag(el, attr) {
      if (el) el.setAttribute(attr, "");
    }
    var isPlugin = resolved.kind === "plugin";
    var safeTarget = String(isPlugin ? resolved.pluginKey : (runID || "")).replace(/"/g, "");
    var hoveredRow = safeTarget
      ? sessLi.querySelector(isPlugin ? ('[data-plugin-row="' + safeTarget + '"]') : ('[data-agent-row="' + safeTarget + '"]'))
      : null;
    var sessHarnessEl = sessLi.querySelector(".agent-session-actions [data-harness-link]");
    var sessHarnessCliEl = sessLi.querySelector(".agent-session-actions .agent-harness-copy-btn");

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
      tag(hoveredRow.querySelector(".agent-harness-copy-btn") || sessHarnessCliEl, "data-pop-harness-cli");
    } else {
      tag(sessLi.querySelector(".agent-session-head .agent-dot"), "data-pop-dot");
      tag(sessLi.querySelector(".agent-session-title"), "data-pop-title");
      tag(sessLi.querySelector('.agent-session-head > [data-expand-btn="session-title"]'), "data-pop-title-expand");
      var footStatus = sessLi.querySelector(".agent-session-foot > span:first-child");
      tag(footStatus, "data-pop-stage");
      tag(footStatus, "data-pop-duration");
      tag(sessLi.querySelector("[data-session-tokens]"), "data-pop-tokens");
      tag(sessLi.querySelector(".agent-session-link"), "data-pop-open");
      tag(sessHarnessEl, "data-pop-harness");
      tag(sessHarnessCliEl, "data-pop-harness-cli");
    }
  }

  function clearDotPopoverDOM() {
    var pTip = document.getElementById("plugin-btn-tooltip");
    if (pTip && !pTip.hidden && dotPopover.querySelector('[aria-describedby="plugin-btn-tooltip"]')) {
      pTip.hidden = true;
    }
    if (popSessionList) {
      popSessionList.textContent = "";
      popSessionList.scrollTop = 0;
    }
    dotPopover.removeAttribute("data-pop-session-key");
    dotPopover.classList.remove("is-waiting", "is-flash-red", "is-flash-blue", "is-flash-yellow");
  }

  function renderDotPopoverContent(agent) {
    if (!agent || !popSessionList) return;
    if (!forceFollowUpRender && isFocusedInFollowUp(dotPopover)) return;
    var runID = activeHoverRunID || agent.run_id;
    var resolved = resolvePopoverSession(runID, agent);
    if (!resolved) {
      clearDotPopoverDOM();
      return;
    }
    var now = Date.now();
    var sessKeyAttr = resolved.tab + ":" + resolved.group.key;
    var prevKeyAttr = dotPopover.getAttribute("data-pop-session-key") || "";
    var prevScrollTop = prevKeyAttr === sessKeyAttr ? popSessionList.scrollTop : 0;

    var popOpts = {
      tab: resolved.tab,
      keyPrefix: "pop:",
      inPopover: true,
      onTextExpandToggle: function () {
        if (!dotPopover.hidden && activeAnchorEl) positionDotPopover(activeAnchorEl);
      }
    };
    var sessLi = resolved.kind === "plugin"
      ? renderPluginSessionGroup(resolved.group, now, popOpts)
      : renderSessionGroup(resolved.group, now, popOpts);

    tagPopoverCompatAttrs(sessLi, runID, resolved);

    dotPopover.setAttribute("data-pop-session-key", sessKeyAttr);
    dotPopover.classList.toggle("is-waiting", sessLi.classList.contains("is-waiting"));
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

  function showDotPopover(runID, anchor) {
    var agent = lookupAgent(runID);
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
  }

  function hideDotPopover(immediate) {
    if (hoverCloseTimer) {
      clearTimeout(hoverCloseTimer);
      hoverCloseTimer = null;
    }
    function doHide() {
      if (isTooltipInPopover()) {
        hidePromptTooltip(true);
      }
      clearDotPopoverExpanded();
      activeHoverRunID = "";
      activeAnchorEl = null;
      clearDotPopoverDOM();
      dotPopover.hidden = true;
    }
    if (immediate) {
      doHide();
      return;
    }
    hoverCloseTimer = setTimeout(doHide, 200);
  }

  dotPopover.addEventListener("click", function () {
    if (activeHoverRunID) acknowledgeDotBlink(activeHoverRunID);
  });
  dotPopover.addEventListener("mouseenter", function () {
    if (hoverCloseTimer) {
      clearTimeout(hoverCloseTimer);
      hoverCloseTimer = null;
    }
    if (activeHoverRunID) acknowledgeDotBlink(activeHoverRunID);
  });
  dotPopover.addEventListener("mouseleave", function () {
    if (isFocusedInFollowUp(dotPopover)) return;
    hideDotPopover(false);
  });

  function agentPromptTooltipText(agent) {
    if (!agent) return "";
    var p = String(agent.prompt || "").trim();
    if (p) return p;
    var l = String(agent.label || "").trim();
    if (l && l !== "Agent run" && l !== "Agent step") return l;
    return "";
  }

  function isPromptActivity(agent) {
    if (!agent) return false;
    var st = String(agent.stage || "");
    if (st === "starting" || st === "planning" || st === "reading_prompt" || st === "error" || st === "stopped" || st === "quota") {
      return !!String(agent.prompt || "").trim();
    }
    var actNorm = normalizeCompareText(agent.activity);
    var prNorm = normalizeCompareText(agent.prompt);
    return !!(actNorm && prNorm && prNorm.indexOf(actNorm) === 0);
  }

  function activityExpandText(agent) {
    if (!agent) return "";
    if (isPromptActivity(agent)) {
      var pr = agentPromptTooltipText(agent);
      if (pr) return pr;
    }
    var full = String(agent.activity_full || "").trim();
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

  var expandedTextMap = {};

  function isTextExpanded(key) {
    return !!(key && expandedTextMap[key]);
  }

  function makeTextExpandChevronSVG() {
    var ns = "http://www.w3.org/2000/svg";
    var svg = document.createElementNS(ns, "svg");
    svg.setAttribute("class", "agent-text-expand-icon");
    svg.setAttribute("viewBox", "0 0 16 16");
    svg.setAttribute("aria-hidden", "true");
    var path = document.createElementNS(ns, "path");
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
    var c = String(cfg.collapsedText || "").trim();
    var f = String(cfg.fullText || "").trim();
    return !!(f && f !== c);
  }

  function applyExpandableTextDOM(textEl) {
    var cfg = textEl && textEl._expandCfg;
    if (!cfg) return;
    var open = isTextExpanded(cfg.key);
    var noun = cfg.noun || "text";
    textEl.textContent = open ? (cfg.fullText || cfg.collapsedText || "") : (cfg.collapsedText || "");
    textEl.classList.toggle("is-expanded", open);
    textEl.classList.toggle("is-command", !!cfg.isCommand);
    if (cfg.rowEl) cfg.rowEl.classList.toggle("is-text-expanded", open);
    if (cfg.btnEl) {
      cfg.btnEl.classList.toggle("is-expanded", open);
      cfg.btnEl.setAttribute("aria-expanded", open ? "true" : "false");
      cfg.btnEl.setAttribute("aria-label", (open ? "Collapse " : "Expand ") + noun);
      if (cfg.slot) cfg.btnEl.setAttribute("data-expand-btn", cfg.slot);
      if (cfg.key) cfg.btnEl.setAttribute("data-expand-key", cfg.key);
      if (open || hasMoreExpandableText(cfg)) {
        cfg.btnEl.hidden = false;
      } else {
        cfg.btnEl.hidden = true;
      }
    }
  }

  function configureExpandableText(textEl, btnEl, rowEl, opts) {
    if (!textEl) return;
    opts = opts || {};
    textEl.setAttribute("data-expandable-text", "1");
    textEl._expandCfg = {
      btnEl: btnEl || null,
      rowEl: rowEl || null,
      key: String(opts.key || ""),
      collapsedText: String(opts.collapsedText || ""),
      fullText: String(opts.fullText || ""),
      noun: String(opts.noun || "text"),
      slot: String(opts.slot || ""),
      isCommand: !!opts.isCommand
    };
    applyExpandableTextDOM(textEl);
  }

  function syncExpandButtons(root) {
    if (!root || root.hidden) return;
    var nodes = root.querySelectorAll('[data-expandable-text="1"]');
    if (!nodes || !nodes.length) return;
    var candidates = [];
    for (var i = 0; i < nodes.length; i++) {
      var el = nodes[i];
      var cfg = el._expandCfg;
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
    var results = [];
    for (var j = 0; j < candidates.length; j++) {
      var cel = candidates[j];
      var cw = cel.clientWidth;
      results.push(cw > 0 && cel.scrollWidth > cw + 1);
    }
    for (var k = 0; k < candidates.length; k++) {
      var ccfg = candidates[k]._expandCfg;
      if (ccfg && ccfg.btnEl) {
        ccfg.btnEl.hidden = !results[k];
      }
    }
  }

  function toggleExpandableText(textEl, onToggle) {
    var cfg = textEl && textEl._expandCfg;
    if (!cfg || !cfg.key) return;
    var next = !isTextExpanded(cfg.key);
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
    var btn = document.createElement("button");
    btn.type = "button";
    btn.className = "agent-text-expand-btn";
    btn.setAttribute("data-expand-btn", slot || "text");
    btn.setAttribute("aria-expanded", "false");
    btn.setAttribute("aria-label", "Expand " + (noun || "text"));
    btn.hidden = true;
    btn.appendChild(makeTextExpandChevronSVG());
    btn.addEventListener("click", function (ev) {
      ev.preventDefault();
      ev.stopPropagation();
      toggleExpandableText(textEl, onToggle);
    });
    return btn;
  }

  if (shotTitleExpand) {
    shotTitleExpand.addEventListener("click", function (ev) {
      ev.preventDefault();
      ev.stopPropagation();
      toggleExpandableText(shotTitle, function () {
        if (!shotPop.hidden) scheduleShotPopHide();
      });
    });
  }
  if (shotCaptionExpand) {
    shotCaptionExpand.addEventListener("click", function (ev) {
      ev.preventDefault();
      ev.stopPropagation();
      toggleExpandableText(shotCaption, function () {
        if (!shotPop.hidden) scheduleShotPopHide();
      });
    });
  }

  if (typeof ResizeObserver === "function" && panel) {
    try {
      var lastExpandPanelW = 0;
      var expandResizeObs = new ResizeObserver(function () {
        if (panel.hidden) return;
        var w = Math.round(panel.getBoundingClientRect().width);
        if (w > 0 && w !== lastExpandPanelW) {
          lastExpandPanelW = w;
          syncExpandButtons(panel);
        }
      });
      expandResizeObs.observe(panel);
    } catch (e) {}
  }
  window.addEventListener("resize", function () {
    if (!panel.hidden) syncExpandButtons(panel);
    if (!dotPopover.hidden) syncExpandButtons(dotPopover);
    if (!shotPop.hidden) syncExpandButtons(shotPop);
  }, { passive: true });
  if (document.fonts && document.fonts.ready && typeof document.fonts.ready.then === "function") {
    document.fonts.ready.then(function () {
      if (!panel.hidden) syncExpandButtons(panel);
      if (!dotPopover.hidden) syncExpandButtons(dotPopover);
      if (!shotPop.hidden) syncExpandButtons(shotPop);
    });
  }

  function positionPromptTooltip(anchor) {
    if (!anchor || promptTooltip.hidden) return;
    var rect = anchor.getBoundingClientRect();
    if (rect.width === 0 && rect.height === 0) {
      hidePromptTooltip(true);
      return;
    }
    var vw = window.innerWidth || document.documentElement.clientWidth || 360;
    var vh = window.innerHeight || document.documentElement.clientHeight || 600;
    var margin = 8;
    promptTooltip.style.left = margin + "px";
    promptTooltip.style.top = margin + "px";
    var tipW = promptTooltip.offsetWidth || 220;
    var tipH = promptTooltip.offsetHeight || 44;

    var left = Math.round(rect.left);
    if (left + tipW > vw - margin) {
      left = Math.max(margin, vw - tipW - margin);
    }
    if (left < margin) left = margin;

    var gap = 6;
    var belowTop = Math.round(rect.bottom + gap);
    var aboveTop = Math.round(rect.top - tipH - gap);
    var top = belowTop;
    if (belowTop + tipH > vh - margin && aboveTop >= margin) {
      top = aboveTop;
    } else if (belowTop + tipH > vh - margin && (vh - rect.bottom) < rect.top) {
      top = Math.max(margin, aboveTop);
    }
    if (top + tipH > vh - margin) {
      top = Math.max(margin, vh - tipH - margin);
    }
    promptTooltip.style.left = left + "px";
    promptTooltip.style.top = top + "px";
  }

  function findSessionBgBtnAnchor(sessionKey) {
    if (!sessionKey) return null;
    var roots = [];
    if (panel && !panel.hidden) roots.push(panel);
    if (dotPopover && !dotPopover.hidden) roots.push(dotPopover);
    for (var ri = 0; ri < roots.length; ri++) {
      var btns = roots[ri].querySelectorAll("[data-session-bg-btn]");
      for (var i = 0; i < btns.length; i++) {
        if (btns[i].getAttribute("data-session-bg-btn") === sessionKey && !btns[i].hidden) {
          return btns[i];
        }
      }
    }
    return null;
  }

  function restoreAnchorSavedTitle(anchor) {
    if (!anchor) return;
    var saved = anchor.getAttribute("data-saved-title");
    if (saved !== null) {
      if (!anchor.hasAttribute("title")) {
        anchor.setAttribute("title", saved);
      }
      anchor.removeAttribute("data-saved-title");
    }
  }

  function showPromptTooltip(runID, slot, anchor) {
    if (!runID || runID === "__quota__" || !anchor) return;
    var text = "";
    if (slot === "action-tip") {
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
    promptTooltip.textContent = text;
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
      promptTooltip.hidden = true;
      return;
    }
    tipCloseTimer = setTimeout(function () {
      if (tipAnchorEl) {
        tipAnchorEl.removeAttribute("aria-describedby");
        restoreAnchorSavedTitle(tipAnchorEl);
      }
      tipRunID = "";
      tipSlot = "";
      tipAnchorEl = null;
      promptTooltip.hidden = true;
    }, 120);
  }

  function syncOpenPromptTooltip() {
    if (promptTooltip.hidden || !tipRunID) return;
    var nextAnchor = null;
    var text = "";
    if (tipSlot === "action-tip") {
      if (tipAnchorEl && tipAnchorEl.isConnected && !tipAnchorEl.hidden) {
        nextAnchor = tipAnchorEl;
      } else if (String(tipRunID).indexOf("bg:") === 0) {
        nextAnchor = findSessionBgBtnAnchor(String(tipRunID).slice(3));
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
    var scrollHost = (dotPopover && dotPopover.contains(nextAnchor))
      ? popSessionList
      : ((panelBody && panelBody.contains(nextAnchor)) ? panelBody : null);
    if (tipSlot === "action-tip" && scrollHost) {
      var shRect = scrollHost.getBoundingClientRect();
      var aRect = nextAnchor.getBoundingClientRect();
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
    if (promptTooltip.textContent !== text) {
      promptTooltip.textContent = text;
    }
    positionPromptTooltip(tipAnchorEl);
  }

  function bindPromptTooltipTarget(el, getRunID, slot) {
    if (!el) return;
    el.addEventListener("mouseenter", function () {
      var id = typeof getRunID === "function" ? getRunID() : getRunID;
      showPromptTooltip(id, slot, el);
    });
    el.addEventListener("mouseleave", function () {
      hidePromptTooltip(false);
    });
    el.addEventListener("focus", function () {
      var id = typeof getRunID === "function" ? getRunID() : getRunID;
      showPromptTooltip(id, slot, el);
    });
    el.addEventListener("blur", function (ev) {
      if (ev && ev.relatedTarget && promptTooltip.contains(ev.relatedTarget)) return;
      hidePromptTooltip(false);
    });
  }

  promptTooltip.addEventListener("mouseenter", function () {
    if (tipCloseTimer) {
      clearTimeout(tipCloseTimer);
      tipCloseTimer = null;
    }
    if (isTooltipInPopover() && hoverCloseTimer) {
      clearTimeout(hoverCloseTimer);
      hoverCloseTimer = null;
    }
  });
  promptTooltip.addEventListener("mouseleave", function () {
    var wasInPopover = isTooltipInPopover();
    hidePromptTooltip(false);
    if (wasInPopover) hideDotPopover(false);
  });

  // Fallback dismissal when a live DOM re-render replaces tipAnchorEl underneath a stationary cursor:
  // detached nodes do not fire mouseleave and the replacement node may not have been mouse-entered yet.
  document.addEventListener("mousemove", function (e) {
    if (promptTooltip.hidden || !tipAnchorEl || tipCloseTimer) return;
    var target = e && e.target;
    if (!target || !target.nodeType) return;
    if (tipAnchorEl.contains(target) || promptTooltip.contains(target)) return;
    hidePromptTooltip(false);
  }, { passive: true });

  function attachPointerHoldGuard(container) {
    if (!container) return;
    container.addEventListener("pointerdown", function (ev) {
      if (ev.button !== 0) return;
      if (panelPointerFlushTimer) {
        clearTimeout(panelPointerFlushTimer);
        panelPointerFlushTimer = null;
      }
      panelPointerDown = true;
      if (panelPointerHoldTimer) clearTimeout(panelPointerHoldTimer);
      panelPointerHoldTimer = setTimeout(function () {
        panelPointerHoldTimer = null;
        panelPointerDown = false;
        if (deferredRenderPending) {
          deferredRenderPending = false;
          renderAll(true);
        }
      }, 1200);
    }, true);
  }

  if (panelBody || dotPopover) {
    attachPointerHoldGuard(panelBody);
    attachPointerHoldGuard(dotPopover);
    window.addEventListener("pointerup", schedulePanelPointerRelease, true);
    window.addEventListener("pointercancel", schedulePanelPointerRelease, true);
    window.addEventListener("blur", schedulePanelPointerRelease);
    var onScrollSyncTip = function () {
      if (!promptTooltip.hidden && tipSlot === "action-tip") {
        syncOpenPromptTooltip();
      }
    };
    if (panelBody) panelBody.addEventListener("scroll", onScrollSyncTip, { passive: true });
    if (popSessionList) popSessionList.addEventListener("scroll", onScrollSyncTip, { passive: true });
  }

  function persistDone() {
    var list = [];
    for (var i = 0; i < doneOrder.length && list.length < 48; i++) {
      var item = doneByID[doneOrder[i]];
      if (item) list.push(item);
    }
    saveSessionJSON(STORAGE_DONE, list);
  }

  function addOrUpdateDone(agent, appendToEnd) {
    if (!agent || !agent.run_id || clearedDoneIDs[agent.run_id]) return;
    var existed = !!doneByID[agent.run_id];
    doneByID[agent.run_id] = agent;
    if (!existed) {
      if (appendToEnd) doneOrder.push(agent.run_id);
      else doneOrder.unshift(agent.run_id);
      if (doneOrder.length > 48) {
        var tab = agentTabFor(agent);
        var evictIdx = -1;
        var sameTabCount = 0;
        for (var i = 0; i < doneOrder.length; i++) {
          var cand = doneByID[doneOrder[i]];
          if (cand && agentTabFor(cand) === tab) {
            sameTabCount++;
            evictIdx = i;
          }
        }
        if (sameTabCount > 32 && evictIdx >= 0) {
          var removed = doneOrder.splice(evictIdx, 1)[0];
          delete doneByID[removed];
        } else if (doneOrder.length > 64) {
          var dropped = doneOrder.pop();
          delete doneByID[dropped];
        }
      }
    }
  }

  function syncStepsPageCards(agents) {
    if (!agents || !agents.length) return;
    for (var i = 0; i < agents.length; i++) {
      var a = agents[i];
      if (!a || !a.run_id) continue;
      var safeRunSel = a.run_id.replace(/"/g, "");
      var card = document.querySelector('li.step-card[data-run-id="' + safeRunSel + '"]');
      var listRowOnly = !card ? document.querySelector('tr.step-row[data-run-id="' + safeRunSel + '"]') : null;
      if (!card && !listRowOnly) continue;
      if (!card && listRowOnly) {
        card = listRowOnly;
      }

      var chips = card.querySelector(".chips");
      if (typeof a.error_count === "number") {
        var errCnt = a.error_count > 0 ? a.error_count : 0;
        card.setAttribute("data-error-count", String(errCnt));
        var errChip = chips ? chips.querySelector("[data-step-errors]") : null;
        if (errChip) {
          errChip.setAttribute("data-step-errors", String(errCnt));
          errChip.classList.toggle("has-errors", errCnt > 0);
          errChip.title = a.error_detail || (errCnt > 0 ? (errCnt === 1 ? "1 error in this run" : (errCnt + " errors in this run")) : "No errors recorded in this run");
          var errIcon = errChip.querySelector(".chip-icon");
          if (errCnt > 0 && !errIcon) {
            var ns = "http://www.w3.org/2000/svg";
            var svg = document.createElementNS(ns, "svg");
            svg.setAttribute("class", "chip-icon");
            svg.setAttribute("viewBox", "0 0 16 16");
            svg.setAttribute("aria-hidden", "true");
            var c1 = document.createElementNS(ns, "circle");
            c1.setAttribute("cx", "8"); c1.setAttribute("cy", "8"); c1.setAttribute("r", "6.25");
            c1.setAttribute("fill", "none"); c1.setAttribute("stroke", "currentColor"); c1.setAttribute("stroke-width", "1.5");
            var p1 = document.createElementNS(ns, "path");
            p1.setAttribute("d", "M8 4.85v3.6");
            p1.setAttribute("fill", "none"); p1.setAttribute("stroke", "currentColor"); p1.setAttribute("stroke-width", "1.5"); p1.setAttribute("stroke-linecap", "round");
            var c2 = document.createElementNS(ns, "circle");
            c2.setAttribute("cx", "8"); c2.setAttribute("cy", "11.15"); c2.setAttribute("r", "0.85"); c2.setAttribute("fill", "currentColor");
            svg.appendChild(c1); svg.appendChild(p1); svg.appendChild(c2);
            errChip.insertBefore(svg, errChip.firstChild);
          } else if (errCnt === 0 && errIcon && errIcon.parentNode) {
            errIcon.parentNode.removeChild(errIcon);
          }
          var errLbl = errChip.querySelector("[data-step-error-label]");
          if (errLbl) {
            errLbl.textContent = a.error_summary || (errCnt === 1 ? "1 error" : (errCnt + " errors"));
          }
        }
      }
      if (chips && a.total_tokens > 0) {
        var tokChip = chips.querySelector(".chip-tokens");
        if (!tokChip) {
          tokChip = document.createElement("span");
          tokChip.className = "chip chip-tokens";
          chips.appendChild(tokChip);
        }
        tokChip.textContent = a.token_summary;
        tokChip.title = a.token_detail || "";
      }

      var cardThumb = a.latest_shot ? safeImgSrc(a.latest_shot.thumb_url || a.latest_shot.image_url) : "";
      var cardFull = a.latest_shot ? safeImgSrc(a.latest_shot.full_url) : "";
      if (cardThumb) {
        var pvCard = card.querySelector("a.sheet-card.preview-card.no-shot");
        if (pvCard && !pvCard.querySelector(".pv-shot")) {
          pvCard.classList.remove("no-shot");
          pvCard.classList.add("has-shot");
          var pvShot = document.createElement("div");
          pvShot.className = "pv-shot";
          var pvHead = document.createElement("div");
          pvHead.className = "pv-shot-head";
          var pvBadge = document.createElement("span");
          pvBadge.className = "pv-badge";
          pvBadge.textContent = (a.latest_shot.trigger === "artifact" ? "ARTIFACT #" : "SCREENSHOT #") + String(a.latest_shot.seq || 1);
          pvHead.appendChild(pvBadge);
          if (a.latest_shot.caption) {
            var pvMeta = document.createElement("span");
            pvMeta.className = "pv-meta";
            pvMeta.textContent = a.latest_shot.caption;
            pvHead.appendChild(pvMeta);
          }
          var pvImg = document.createElement("img");
          pvImg.alt = "";
          pvImg.loading = "lazy";
          pvImg.decoding = "async";
          pvImg.width = 720;
          pvImg.src = cardThumb;
          pvImg.setAttribute("data-thumb-src", cardThumb);
          if (cardFull && cardFull !== cardThumb) {
            pvImg.setAttribute("data-full-src", cardFull);
          }
          pvShot.appendChild(pvHead);
          pvShot.appendChild(pvImg);
          var noShotEl = pvCard.querySelector(".pv-no-shot");
          pvCard.insertBefore(pvShot, noShotEl || null);
          if (noShotEl && noShotEl.parentNode) noShotEl.parentNode.removeChild(noShotEl);
          if (window.__step23WatchImage) window.__step23WatchImage(pvImg);
        }
      }

      var syncStatusBadgeOnEl = function (rootEl) {
        if (!rootEl) return;
        var stCode = a.status || (a.finalized ? "completed" : "running");
        var isWait = stCode === "waiting_for_user";
        rootEl.classList.toggle("is-running", !a.finalized);
        rootEl.classList.toggle("is-waiting", isWait);
        if (rootEl.hasAttribute("data-step-status")) {
          rootEl.setAttribute("data-step-status", stCode);
        }
        var statusChip = rootEl.querySelector("[data-step-status]");
        if (!statusChip) return;
        var prevSt = statusChip.getAttribute("data-step-status") || "";
        var isCompact = statusChip.classList.contains("chip-compact");
        var isActive = statusChip.classList.contains("is-active");
        var isKilled = statusChip.classList.contains("is-killed") || !!a.killed;
        if (!a.finalized && prevSt === stCode) return;
        if (a.finalized && prevSt === stCode && !statusChip.hasAttribute("role")) return;

        var stateCls = isKilled
          ? "is-killed"
          : (stCode === "waiting_for_user"
            ? "is-waiting"
            : (stCode === "running"
              ? "is-running"
              : (stCode === "error"
                ? "is-error"
                : (stCode === "quota_exceeded"
                  ? "is-quota"
                  : (stCode === "stopped_by_user" ? "is-stopped" : "is-completed")))));
        statusChip.className = "chip chip-duration" + (isCompact ? " chip-compact" : "") + " " + stateCls + (isActive ? " is-active" : "");
        statusChip.setAttribute("data-step-status", stCode);
        if (!a.finalized) statusChip.setAttribute("role", "status");
        else statusChip.removeAttribute("role");

        if (isWait) {
          statusChip.title = (a.status_detail ? ("Waiting for user: " + a.status_detail) : "Agent asked a question and is waiting for your answer") + " \u2014 click to filter";
        }
        var lbl = statusChip.querySelector("[data-step-status-label]");
        if (lbl) lbl.textContent = a.status_label || (isWait ? "Waiting for user" : (a.finalized ? "Completed" : "Running"));

        var oldDot = statusChip.querySelector(".run-dot");
        var oldIcon = statusChip.querySelector("svg.chip-icon");
        if (stCode === "running" && !a.finalized) {
          if (oldIcon && oldIcon.parentNode) oldIcon.parentNode.removeChild(oldIcon);
          if (!oldDot) {
            var dotI = document.createElement("i");
            dotI.className = "run-dot";
            dotI.setAttribute("aria-hidden", "true");
            statusChip.insertBefore(dotI, statusChip.firstChild);
          }
        } else if (isWait) {
          if (oldDot && oldDot.parentNode) oldDot.parentNode.removeChild(oldDot);
          if (!oldIcon) {
            var wNs = "http://www.w3.org/2000/svg";
            var wSvg = document.createElementNS(wNs, "svg");
            wSvg.setAttribute("class", "chip-icon");
            wSvg.setAttribute("viewBox", "0 0 16 16");
            wSvg.setAttribute("aria-hidden", "true");
            var wc1 = document.createElementNS(wNs, "circle");
            wc1.setAttribute("cx", "8"); wc1.setAttribute("cy", "8"); wc1.setAttribute("r", "6.25");
            wc1.setAttribute("fill", "none"); wc1.setAttribute("stroke", "currentColor"); wc1.setAttribute("stroke-width", "1.5");
            var wp1 = document.createElementNS(wNs, "path");
            wp1.setAttribute("d", "M6.35 6.2a1.75 1.75 0 1 1 2.55 1.55c-.55.3-.9.68-.9 1.25v.2");
            wp1.setAttribute("fill", "none"); wp1.setAttribute("stroke", "currentColor"); wp1.setAttribute("stroke-width", "1.5"); wp1.setAttribute("stroke-linecap", "round");
            var wc2 = document.createElementNS(wNs, "circle");
            wc2.setAttribute("cx", "8"); wc2.setAttribute("cy", "11.55"); wc2.setAttribute("r", "0.85"); wc2.setAttribute("fill", "currentColor");
            wSvg.appendChild(wc1); wSvg.appendChild(wp1); wSvg.appendChild(wc2);
            statusChip.insertBefore(wSvg, statusChip.firstChild);
          }
        } else if (a.finalized) {
          if (oldDot && oldDot.parentNode) oldDot.parentNode.removeChild(oldDot);
        }

        var dur = statusChip.querySelector("[data-step-duration]") || rootEl.querySelector("[data-step-duration]");
        if (dur && a.finalized) {
          dur.removeAttribute("data-live-start");
          dur.textContent = a.duration_label || "0s";
        }
      };

      syncStatusBadgeOnEl(card);
      var listRow = document.querySelector('tr.step-row[data-run-id="' + a.run_id.replace(/"/g, "") + '"]');
      if (listRow) syncStatusBadgeOnEl(listRow);
    }
  }

  function applyPayload(payload) {
    if (!payload || !Array.isArray(payload.agents)) return;
    if (typeof payload.mode === "string") {
      serverMode = payload.mode.trim().toLowerCase();
    }
    if (typeof payload.notify_squads === "boolean") notifySquads = payload.notify_squads;
    if (typeof payload.notify_teams === "boolean") notifyTeams = payload.notify_teams;
    if (typeof payload.notify_background === "boolean") {
      notifyBackground = payload.notify_background;
      var liveBgChk = document.getElementById("pref-notify-background");
      if (liveBgChk) liveBgChk.checked = notifyBackground;
    }
    if (typeof payload.notify_plugins === "boolean") notifyPlugins = payload.notify_plugins;
    if (payload.ui_prefs && typeof payload.ui_prefs === "object" && Object.keys(payload.ui_prefs).length > 0) {
      var hasStoredUIPrefs = false;
      try { hasStoredUIPrefs = !!localStorage.getItem(STORAGE_UI_PREFS); } catch (e) {}
      if (!hasStoredUIPrefs || payload.reason === "settings_changed") {
        if (payload.ui_prefs.showProgressBar === true) {
          hasLocalShowProgressBar = true;
        }
        applyPreferencesToDom(payload.ui_prefs);
        persistLocalUIPrefs();
        syncUISettingsInputs();
      }
    }
    if (typeof payload.show_progress_bar === "boolean") {
      var serverProg = payload.show_progress_bar;
      var serverProgChanged = lastServerShowProgressBar !== null && serverProg !== lastServerShowProgressBar;
      lastServerShowProgressBar = serverProg;
      if (Date.now() >= localShowProgressMutatedUntil && (!hasLocalShowProgressBar || payload.reason === "settings_changed" || serverProgChanged)) {
        prefs.showProgressBar = serverProg;
        if (payload.reason === "settings_changed" || serverProgChanged) {
          hasLocalShowProgressBar = true;
          persistLocalUIPrefs();
        }
        syncUISettingsInputs();
      }
    }
    if (typeof payload.ask_in_23step === "boolean") {
      if (Date.now() >= localAskIn23stepMutatedUntil && prefs.askIn23step !== payload.ask_in_23step) {
        prefs.askIn23step = payload.ask_in_23step;
        persistLocalUIPrefs();
        syncUISettingsInputs();
        reconcileOpenShotPopWithPrefs();
      }
    }
    if (typeof payload.ask_in_23step_timeout_sec === "number" && payload.ask_in_23step_timeout_sec > 0) {
      var nextAskSec = Math.round(clampNum(payload.ask_in_23step_timeout_sec, 15, 240, DEFAULT_UI_PREFS.askIn23stepTimeoutSec));
      if (Date.now() >= localAskIn23stepMutatedUntil && prefs.askIn23stepTimeoutSec !== nextAskSec) {
        prefs.askIn23stepTimeoutSec = nextAskSec;
        persistLocalUIPrefs();
        syncUISettingsInputs();
      }
    }
    if (typeof payload.commit_ready === "boolean") {
      if (prefs.commitReady !== payload.commit_ready && payload.reason === "settings_changed") {
        prefs.commitReady = payload.commit_ready;
        persistLocalUIPrefs();
        syncUISettingsInputs();
      }
    }
    if (typeof payload.auto_launch_commit_actions === "boolean") {
      if (prefs.autoLaunchCommitActions !== payload.auto_launch_commit_actions && payload.reason === "settings_changed") {
        prefs.autoLaunchCommitActions = payload.auto_launch_commit_actions;
        persistLocalUIPrefs();
        syncUISettingsInputs();
        syncCommitAutoLaunchCheckboxes();
      }
    }
    if (typeof payload.launch_csrf === "string" && payload.launch_csrf) {
      localLaunchCSRF = payload.launch_csrf;
      window.__step23LaunchCSRF = localLaunchCSRF;
    }
    var now = Date.now();
    if (typeof payload.server_time_ms === "number" && isFinite(payload.server_time_ms) && payload.server_time_ms > 0) {
      serverClockOffsetMs = payload.server_time_ms - now;
    }
    var wasInitBeforeUQ = initialized;
    ingestUserQuestions(payload.user_questions, now);
    if (payload.quota && typeof payload.quota === "object") {
      currentQuota = payload.quota;
    }
    if (typeof payload.mode === "string" && payload.mode) {
      liveServerMode = payload.mode;
    }
    if (typeof payload.local_hostname === "string" && isLoopbackPageHost()) {
      detectedLocalHostname = sanitizeHostDisplay(payload.local_hostname);
    }
    var incoming = payload.agents;
    updateKnownMineHosts(incoming);
    syncLocalHostnameControls();
    var reason = payload.reason || "";
    var targetRunID = payload.run_id || "";
    var yMs = flashYellowMs();
    var bMs = flashBlueMs();
    var sMs = shotBlinkMs();
    var blockedAt = (currentQuota && currentQuota.limit_reached && currentQuota.blocked_at) ? String(currentQuota.blocked_at) : "";
    if (!initialized) {
      lastQuotaBlockedAt = blockedAt;
    } else if ((reason === "quota_exceeded" || (blockedAt && blockedAt !== lastQuotaBlockedAt)) && currentQuota) {
      lastQuotaBlockedAt = blockedAt || String(now);
      quotaPulseUntil = now + Math.max(1200, yMs);
      showQuotaFlashPop(currentQuota);
    } else if (currentQuota && !currentQuota.limit_reached) {
      lastQuotaBlockedAt = "";
      if (flashRunID === "__quota__") {
        hideShotPop();
      }
    }

    var prevAgents = agentsByID;
    var nextByID = {};
    var nextRunning = [];

    for (var i = 0; i < incoming.length; i++) {
      var a = incoming[i];
      if (!a || !a.run_id) continue;
      var bgOv = manualBgOverrides[a.run_id];
      if (bgOv) {
        if (bgOv.until <= now || !!a.is_background === bgOv.bg) {
          delete manualBgOverrides[a.run_id];
        } else {
          a.is_background = bgOv.bg;
          if (bgOv.bg) {
            if (!a.background_kind) a.background_kind = "background";
          } else {
            var ovKind = String(a.background_kind || "").toLowerCase();
            if (!ovKind || ovKind === "background") a.background_kind = "";
          }
        }
      }
      var prev = prevAgents[a.run_id];
      var anim = ensureAnim(a.run_id);
      var quiet = isAgentQuiet(a);

      if (a.running && !a.finalized) {
        var reopened =
          !!(prev && (!prev.running || prev.finalized)) ||
          !!doneByID[a.run_id] ||
          anim.maxProgress >= 100 ||
          anim.railDoneUntil > 0 ||
          anim.flashBlueUntil > 0;
        var prog = Math.min(96, Math.max(0, Number(a.progress) || 8));
        var ceil = Math.max(prog, Math.min(96, Number(a.progress_ceiling) || (prog + 6)));
        var curAccurateMode = isAccurateProgressEnabled();
        var modeChanged = typeof anim.accurateMode === "boolean" && anim.accurateMode !== curAccurateMode;
        anim.accurateMode = curAccurateMode;
        var curSrc = a.progress_source || "telemetry";
        var prevSrc = anim.lastProgressSource || "";
        var wasAgentSrc = prevSrc === "ai_plan" || prevSrc === "ai_estimate";
        var isAgentSrc = curSrc === "ai_plan" || curSrc === "ai_estimate";
        var reanchor = modeChanged || (wasAgentSrc && !isAgentSrc) || (reason === "settings_changed" && prevSrc !== "" && wasAgentSrc !== isAgentSrc);
        anim.lastProgressSource = curSrc;
        var prevSnapshotProg = anim.anchorProgress || 0;
        anim.anchorProgress = prog;
        anim.anchorCeiling = ceil;
        if (reopened || reanchor || !anim.anchorAtMs || prog !== prevSnapshotProg) {
          anim.anchorAtMs = now;
        }
        if (reopened) {
          anim.maxProgress = prog;
          anim.flashBlueUntil = 0;
          if (!shotPop.hidden && flashRunID === a.run_id && shotPop.getAttribute("data-flash-kind") === "done") {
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
          var dIdx = doneOrder.indexOf(a.run_id);
          if (dIdx >= 0) doneOrder.splice(dIdx, 1);
        }
        nextRunning.push(a.run_id);
      } else {
        a.progress = 100;
        anim.maxProgress = 100;
        anim.anchorProgress = 100;
        anim.anchorCeiling = 100;
      }

      var shotSeqVal = (a.latest_shot && a.latest_shot.seq) ? Number(a.latest_shot.seq) : 0;
      var bgShotAllowed = !!(a.is_background && !isScopeMuted(a) && canShowShotPopupForAgent(a));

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
          var stalePreBoot = !prev && !a.running && a.finalized && a.created_unix_ms > 0 && a.created_unix_ms < bootTimeMs - 1000;
          var newBgShot = !stalePreBoot && shotSeqVal > 0 && (shotSeqVal > anim.lastShotSeq || (reason === "screenshot" && targetRunID === a.run_id && shotSeqVal >= anim.lastShotSeq && anim.shotBlinkUntil < now));
          if (newBgShot) {
            anim.lastShotSeq = shotSeqVal;
            if (sMs > 0) anim.shotBlinkUntil = now + sMs;
            showFlashPop(a, "shot", a.latest_shot);
          } else {
            if (shotSeqVal > anim.lastShotSeq) anim.lastShotSeq = shotSeqVal;
            if (flashRunID === a.run_id) {
              var fk = shotPop.getAttribute("data-flash-kind");
              if (fk === "shot") {
                syncOpenFlashPop(a);
              } else if (fk !== "user_question") {
                hideShotPop();
              }
            }
          }
          if (a.finalized) addOrUpdateDone(a, !(prev && prev.running));
        } else {
          anim.shotBlinkUntil = 0;
          if (shotSeqVal > anim.lastShotSeq) anim.lastShotSeq = shotSeqVal;
          if (a.finalized) addOrUpdateDone(a, !(prev && prev.running));
          if (flashRunID === a.run_id && shotPop.getAttribute("data-flash-kind") !== "user_question") hideShotPop();
        }
      } else if (!initialized) {
        anim.lastShotSeq = shotSeqVal;
        if (!a.running || a.finalized || !isAgentWaitingForUser(a)) {
          clearWaitingAck(a.run_id);
        }
        if (a.running && isAgentWaitingForUser(a) && a.waiting_event_id) {
          anim.lastPoppedWaitingEventID = String(a.waiting_event_id);
        }
        if (a.running && !isAgentWaitingForUser(a) && a.created_unix_ms > 0 && (now - a.created_unix_ms) < 7000) {
          if (yMs > 0) anim.flashYellowUntil = now + yMs;
        }
        if (a.finalized) {
          addOrUpdateDone(a, true);
        }
      } else {
        var wasQuiet = prev ? isAgentQuiet(prev) : false;
        var fastCompleted = !prev && !doneByID[a.run_id] && !clearedDoneIDs[a.run_id] && a.finalized && a.created_unix_ms > 0 && a.created_unix_ms >= bootTimeMs - 1000;
        var justStarted = ((!prev || wasQuiet) && a.running) || (reason === "run_started" && targetRunID === a.run_id && a.running);
        var waitingEvID = a.waiting_event_id ? String(a.waiting_event_id) : "";
        var sameWaitingEvent = !!(waitingEvID && anim.lastPoppedWaitingEventID === waitingEvID);
        var hasActiveUQ = hasActiveUserQuestionForAgent(a, now);
        var handedOffToHarness = isQuestionRunHandedOff(a, now);
        var justAskedQuestion = a.running && isAgentWaitingForUser(a) && (!prev || wasQuiet || !isAgentWaitingForUser(prev));
        var justFinished = (prev && prev.running && a.finalized) || fastCompleted || (reason === "run_completed" && targetRunID === a.run_id && a.finalized && !doneByID[a.run_id] && !clearedDoneIDs[a.run_id]);
        var newShot = shotSeqVal > 0 && (shotSeqVal > anim.lastShotSeq || (reason === "screenshot" && targetRunID === a.run_id && shotSeqVal >= anim.lastShotSeq && anim.shotBlinkUntil < now));
        var willPopShot = newShot && canShowShotPopupForAgent(a);
        var willPopQuestion = justAskedQuestion && !hasActiveUQ && !handedOffToHarness && !sameWaitingEvent && canShowQuestionPopupForAgent(a);

        var manualMoved = !!(manualMovedIDs[a.run_id] && manualMovedIDs[a.run_id] > now);
        var manualDone = String(a.status_detail || "").trim().toLowerCase() === "completed manually";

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
          anim.railDoneUntil = manualDone ? 0 : (now + DONE_RAIL_LINGER_MS);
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

    // Check if any previously running agent disappeared from incoming list because it finished.
    if (initialized && reason !== "visibility_changed") {
      for (var oldID in prevAgents) {
        if (!Object.prototype.hasOwnProperty.call(prevAgents, oldID)) continue;
        var oldAgent = prevAgents[oldID];
        if (oldAgent && oldAgent.running && !nextByID[oldID] && !doneByID[oldID]) {
          oldAgent.running = false;
          oldAgent.finalized = true;
          oldAgent.progress = 100;
          oldAgent.status = "completed";
          oldAgent.status_label = "Completed";
          oldAgent.stage = "completed";
          oldAgent.stage_label = "Completed";
          oldAgent.stage_color = "#38bdf8";
          var oldAnim = ensureAnim(oldID);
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

    agentsByID = nextByID;
    runningOrder = nextRunning;
    clearLingeringDoneForActiveSessions();

    var incomingLastLooks = Array.isArray(payload.lastlooks) ? payload.lastlooks : [];
    var nextLastLooksBySess = {};
    var nextLastLooksOrd = [];
    for (var ci = 0; ci < incomingLastLooks.length; ci++) {
      var cObj = incomingLastLooks[ci];
      if (!cObj || !cObj.session_id) continue;
      nextLastLooksBySess[cObj.session_id] = cObj;
      nextLastLooksOrd.push(cObj.session_id);
    }
    lastlooksBySession = nextLastLooksBySess;
    lastlooksOrder = nextLastLooksOrd;

    var incomingPlugins = normalizeIncomingPlugins(payload);
    var nextPlugRunByID = {};
    var nextPlugRunOrd = [];
    for (var pi = 0; pi < incomingPlugins.length; pi++) {
      var pObj = incomingPlugins[pi];
      var pKey = pluginItemKey(pObj);
      if (!pKey) continue;
      var railID = "plugin:" + pKey;
      var pAnim = ensureAnim(railID);
      var prevSt = seenPluginStatus[pKey] || "";
      var pQuiet = isPluginQuiet(pObj);

      if (isPluginRunning(pObj)) {
        delete clearedDonePluginIDs[pKey];
        pAnim.flashBlueUntil = 0;
        pAnim.doneFlashAcked = false;
        pAnim.railDoneUntil = 0;
        if (!shotPop.hidden && flashRunID === railID && shotPop.getAttribute("data-flash-kind") === "done") {
          hideShotPop();
        }
        if (pluginsDoneByID[pKey]) {
          delete pluginsDoneByID[pKey];
          var pdIdx = pluginsDoneOrder.indexOf(pKey);
          if (pdIdx >= 0) pluginsDoneOrder.splice(pdIdx, 1);
        }
        nextPlugRunByID[pKey] = pObj;
        nextPlugRunOrd.push(pKey);
      } else {
        var clearedTs = clearedDonePluginIDs[pKey] || 0;
        if (!clearedTs || (pObj.updated_unix_ms > 0 && pObj.updated_unix_ms > clearedTs)) {
          delete clearedDonePluginIDs[pKey];
          var existedDone = !!pluginsDoneByID[pKey];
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

    initialized = true;
    persistDone();
    persistDonePlugins();
    notifyNewUserQuestions(wasInitBeforeUQ, now);
    syncStepsPageCards(incoming);
    renderAll();
  }

  function triggerPreviewEffect(kind) {
    if (!overlayEnabled) return;
    var now = Date.now();
    var id = "__preview__";
    if (previewExpireTimer) clearTimeout(previewExpireTimer);
    if (previewStageTimer) {
      clearTimeout(previewStageTimer);
      previewStageTimer = null;
    }

    var anim = ensureAnim(id);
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
      status: kind === "question" ? "waiting_for_user" : (kind === "done" ? "completed" : "running"),
      status_label: kind === "question" ? "Waiting for user" : (kind === "done" ? "Completed" : "Running"),
      duration_label: "4s",
      live_start_ms: now - 4000,
      duration_ms: 4000,
      stage: kind === "question" ? "waiting_for_user" : (kind === "done" ? "completed" : (kind === "start" ? "starting" : "thinking")),
      stage_label: kind === "start" ? "Starting" : (kind === "question" ? "Waiting for user" : (kind === "shot" ? "Capturing screen" : (kind === "done" ? "Completed" : "Thinking"))),
      stage_color: kind === "question" ? "#ef4444" : (kind === "start" ? "#facc15" : progressDotColor(kind === "done" ? 100 : (kind === "shot" ? 58 : 42))),
      thinking_level: "high",
      thinking_label: "High",
      progress: kind === "done" ? 100 : (kind === "start" ? 10 : (kind === "shot" ? 58 : 42)),
      progress_ceiling: kind === "done" ? 100 : (kind === "start" ? 20 : (kind === "shot" ? 68 : 54)),
      progress_source: isAccurateProgressEnabled() ? "ai_plan" : "telemetry",
      progress_label: kind === "question" ? "Waiting for your answer" : (kind === "done" ? "Completed" : (isAccurateProgressEnabled() ? "Step 3/5 \u00b7 ~20s left" : "4 / ~10 steps \u00b7 ~20s left")),
      progress_detail: isAccurateProgressEnabled() ? "AI checklist: 2 of 5 steps completed (preview)" : "Rough estimate from high thinking profile (preview)",
      plan_done: isAccurateProgressEnabled() ? (kind === "done" ? 5 : 2) : 0,
      plan_total: isAccurateProgressEnabled() ? 5 : 0,
      expected_ms: 24000,
      activity: kind === "question" ? "Which deployment environment should we target?" : "Previewing blink settings live",
      token_summary: "12.4k tokens",
      token_detail: "12,400 tokens (preview)"
    };

    var holdMs = 3200;
    if (kind === "start") {
      var yDur = Math.max(1200, flashYellowMs());
      if (prefs.startFlashEnabled) anim.flashYellowUntil = now + yDur;
      holdMs = yDur + 1600;
      showFlashPop(previewAgent, "start", null);
      previewStageTimer = setTimeout(function () {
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
      }, yDur);
    } else if (kind === "question") {
      var qDur = Math.max(2400, (prefs.flashCount || 3) * (prefs.flashSpeedMs || 560) + 400);
      anim.waitingFlashAcked = false;
      holdMs = qDur + 600;
      showFlashPop(previewAgent, "question", null);
    } else if (kind === "done") {
      var bDur = Math.max(2400, (prefs.flashCount || 3) * (prefs.flashSpeedMs || 560) + 400);
      anim.doneFlashAcked = false;
      if (prefs.doneFlashEnabled) anim.flashBlueUntil = now + bDur;
      holdMs = bDur + 600;
      showFlashPop(previewAgent, "done", null);
    } else if (kind === "shot") {
      if (prefs.shotBlinkEnabled) anim.shotBlinkUntil = now + 980;
      holdMs = Math.max(2500, shotPopMs());
      showFlashPop(previewAgent, "shot", {
        seq: 1,
        image_url: "/app/mark.png",
        caption: "Preview \u00b7 Captured screenshot"
      });
    } else {
      holdMs = Math.max(3000, Math.round((prefs.stagePulseDurationSec || 2.3) * 2000));
    }

    var oldBtn = railDots.querySelector('[data-run-id="__preview__"]');
    if (oldBtn && oldBtn.parentNode) oldBtn.parentNode.removeChild(oldBtn);

    renderAll();
    previewExpireTimer = setTimeout(function () {
      previewAgent = null;
      renderAll();
    }, holdMs);
  }

  var RAIL_SECTIONS = [
    { key: "private", shortLabel: "", label: "Private runs" },
    { key: "team", shortLabel: "Team", label: "Team runs" },
    { key: "org", shortLabel: "Org", label: "Org runs" }
  ];

  function railSectionForAgent(agent) {
    if (!agent) return "private";
    var vis = String(agent.visibility || "private").trim().toLowerCase();
    if (vis === "org" || vis === "public") return "org";
    if (vis === "team" || vis === "squad") return "team";
    return "private";
  }

  function buildRailItemIDs(now) {
    var out = [];
    var seen = {};
    var allByID = typeof buildAllKnownAgentsMap === "function" ? buildAllKnownAgentsMap() : null;
    function resolveRailSessionKey(ag) {
      if (!ag) return "";
      if (typeof effectiveSessionKey === "function") return effectiveSessionKey(ag, allByID);
      var sid = String(ag.session_id || "").trim();
      return sid || (ag.run_id ? "run:" + ag.run_id : "");
    }
    var activeSessionKeys = {};
    if (previewAgent) {
      seen[previewAgent.run_id] = true;
      out.push(previewAgent.run_id);
      if (previewAgent.running) {
        var pk = resolveRailSessionKey(previewAgent);
        if (pk) activeSessionKeys[pk] = true;
      }
    }
    for (var i = 0; i < runningOrder.length; i++) {
      var rID = runningOrder[i];
      var rAgent = agentsByID[rID];
      var rSessKey = resolveRailSessionKey(rAgent);
      if (rSessKey) activeSessionKeys[rSessKey] = true;
      if (isAgentQuiet(rAgent)) continue;
      if (!seen[rID]) {
        seen[rID] = true;
        out.push(rID);
      }
    }
    // Keep newly finished agents on the rail for DONE_RAIL_LINGER_MS (30s) or while their blue blink plays,
    // but suppress lingering completed dots once any run in the same session is active (and at most one
    // completed dot per session).
    var seenDoneSessionKeys = {};
    for (var j = 0; j < doneOrder.length; j++) {
      var dID = doneOrder[j];
      var dAgent = doneByID[dID];
      if (isAgentQuiet(dAgent)) continue;
      var dSessKey = resolveRailSessionKey(dAgent);
      if (dSessKey && (activeSessionKeys[dSessKey] || seenDoneSessionKeys[dSessKey])) continue;
      var anim = animByID[dID];
      if (!seen[dID] && anim && (anim.flashBlueUntil > now || anim.railDoneUntil > now)) {
        seen[dID] = true;
        if (dSessKey) seenDoneSessionKeys[dSessKey] = true;
        out.push(dID);
      }
    }
    for (var pi = 0; pi < pluginsRunningOrder.length; pi++) {
      var pKey = pluginsRunningOrder[pi];
      var rp = pluginsRunningByID[pKey];
      if (!rp || isPluginQuiet(rp)) continue;
      var rKey = "plugin:" + pKey;
      if (!seen[rKey]) {
        seen[rKey] = true;
        out.push(rKey);
      }
    }
    for (var dpi = 0; dpi < pluginsDoneOrder.length; dpi++) {
      var dpKey = pluginsDoneOrder[dpi];
      var dp = pluginsDoneByID[dpKey];
      if (!dp || isPluginQuiet(dp)) continue;
      var drKey = "plugin:" + dpKey;
      var pAnim = animByID[drKey];
      if (!seen[drKey] && pAnim && (pAnim.flashBlueUntil > now || pAnim.railDoneUntil > now)) {
        seen[drKey] = true;
        out.push(drKey);
      }
    }
    var activeUQs = typeof getActiveUserQuestions === "function" ? getActiveUserQuestions() : [];
    for (var uqi = 0; uqi < activeUQs.length; uqi++) {
      var uq = activeUQs[uqi];
      if (uq.run_id && seen[uq.run_id]) continue;
      var uqRailID = "uq:" + uq.id;
      if (!seen[uqRailID]) {
        seen[uqRailID] = true;
        out.push(uqRailID);
      }
    }
    return out;
  }

  function applyDotClasses(dotEl, agent, anim, now, opts) {
    var cls = "agent-dot";
    var waitFlash = isWaitingFlashActive(agent, anim);
    if (waitFlash) {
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
    if (anim && anim.shotBlinkUntil > now && prefs.shotBlinkEnabled) {
      cls += " is-shot-blink";
    }
    if (dotEl.className !== cls) {
      dotEl.className = cls;
    }
    var dotPct = computeLiveProgressPct(agent, anim, now);
    setDotStyle(dotEl, resolveAgentDotColor(agent, anim, now, dotPct), dotPct);
    var resetTrans = !!(opts && opts.resetTransition);
    var prevTone = resetTrans ? "" : (dotEl.getAttribute("data-dot-tone") || "");
    var nextTone = resolveDotTone(agent, anim, now);
    dotEl.setAttribute("data-dot-tone", nextTone);
    if (resetTrans) {
      clearDotToneTransition(dotEl);
    } else if (prevTone && prevTone !== nextTone) {
      triggerDotToneTransition(dotEl, prevTone, nextTone);
    }
  }

  function renderRail(now) {
    var ids = buildRailItemIDs(now);
    var buckets = { private: [], team: [], org: [] };
    var validIDSet = {};
    for (var b = 0; b < ids.length; b++) {
      var bID = ids[b];
      var bAgent = lookupAgent(bID);
      if (!bAgent) continue;
      validIDSet[bID] = true;
      buckets[railSectionForAgent(bAgent)].push({ id: bID, agent: bAgent });
    }

    var existingBtns = {};
    var prevBtns = Array.prototype.slice.call(railDots.querySelectorAll("[data-run-id]"));
    for (var c = 0; c < prevBtns.length; c++) {
      var cid = prevBtns[c].getAttribute("data-run-id");
      if (!cid || !validIDSet[cid]) {
        if (activeHoverRunID === cid) hideDotPopover(true);
        if (prevBtns[c].parentNode) prevBtns[c].parentNode.removeChild(prevBtns[c]);
      } else {
        existingBtns[cid] = prevBtns[c];
      }
    }

    var existingSections = {};
    var prevChildren = Array.prototype.slice.call(railDots.children);
    for (var sc = 0; sc < prevChildren.length; sc++) {
      var sk = prevChildren[sc].getAttribute("data-rail-section");
      if (sk) {
        existingSections[sk] = prevChildren[sc];
      } else {
        railDots.removeChild(prevChildren[sc]);
      }
    }

    var secIdx = 0;
    for (var s = 0; s < RAIL_SECTIONS.length; s++) {
      var def = RAIL_SECTIONS[s];
      var items = buckets[def.key];
      var secEl = existingSections[def.key];
      if (!items || items.length === 0) {
        if (secEl && secEl.parentNode === railDots) {
          railDots.removeChild(secEl);
        }
        continue;
      }
      var dotsWrap;
      if (!secEl) {
        secEl = document.createElement("div");
        secEl.className = "agent-rail-section";
        secEl.setAttribute("data-rail-section", def.key);
        secEl.setAttribute("role", "group");
        secEl.setAttribute("aria-label", def.label);
        secEl.title = def.label;

        if (def.shortLabel) {
          var lblEl = document.createElement("span");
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

      for (var i = 0; i < items.length; i++) {
        var id = items[i].id;
        var agent = items[i].agent;
        var anim = ensureAnim(id);
        var btn = existingBtns[id];
        var dotSpan;
        if (!btn) {
          btn = document.createElement("button");
          btn.type = "button";
          btn.className = "agent-dot-btn";
          btn.setAttribute("role", "listitem");
          btn.setAttribute("data-run-id", id);
          dotSpan = document.createElement("span");
          dotSpan.className = "agent-dot";
          btn.appendChild(dotSpan);

          (function (boundID, boundBtn) {
            var lastTouchAt = 0;
            boundBtn.addEventListener("touchstart", function () {
              lastTouchAt = Date.now();
            }, {passive: true});
            boundBtn.addEventListener("mouseenter", function () {
              if (Date.now() - lastTouchAt < 700) return;
              acknowledgeDotBlink(boundID);
              if (!expanded) showDotPopover(boundID, boundBtn);
            });
            boundBtn.addEventListener("mousemove", function () {
              if (Date.now() - lastTouchAt < 700) return;
              acknowledgeDotBlink(boundID);
            });
            boundBtn.addEventListener("mouseleave", function () {
              if (Date.now() - lastTouchAt < 700) return;
              hideDotPopover(false);
            });
            boundBtn.addEventListener("focus", function () {
              if (Date.now() - lastTouchAt < 700) return;
              if (!expanded) showDotPopover(boundID, boundBtn);
            });
            boundBtn.addEventListener("blur", function (ev) {
              if (ev.relatedTarget && dotPopover.contains(ev.relatedTarget)) return;
              hideDotPopover(false);
            });
            boundBtn.addEventListener("click", function () {
              acknowledgeDotBlink(boundID);
              if (!dotPopover.hidden && activeHoverRunID === boundID) {
                var cur = lookupAgent(boundID);
                if (cur && !cur.is_preview && cur.step_url) {
                  var nextHref = safeHref(cur.step_url);
                  if (window.__step23SoftNav && typeof window.__step23SoftNav.navigate === "function") {
                    window.__step23SoftNav.navigate(nextHref);
                  } else {
                    location.href = nextHref;
                  }
                }
              } else {
                showDotPopover(boundID, boundBtn);
              }
            });
          })(id, btn);
        } else {
          dotSpan = btn.firstChild;
        }

        btn.setAttribute("aria-label", (agent.label || "Agent") + " \u2014 " + (agent.stage_label || "Running") + " (" + (agent.token_summary || "0 tokens") + ")");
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

    var railAllByID = buildAllKnownAgentsMap();
    var railActiveSessions = buildRunningSessionKeys(railAllByID);
    var railDoneSessions = {};
    var unmutedDoneCount = 0;
    for (var dc = 0; dc < doneOrder.length; dc++) {
      var doneAg = doneByID[doneOrder[dc]];
      if (!doneAg || isAgentQuiet(doneAg)) continue;
      var doneSessKey = effectiveSessionKey(doneAg, railAllByID);
      if (doneSessKey && (railActiveSessions[doneSessKey] || railDoneSessions[doneSessKey])) continue;
      if (doneSessKey) railDoneSessions[doneSessKey] = true;
      unmutedDoneCount++;
    }
    for (var pdc = 0; pdc < pluginsDoneOrder.length; pdc++) {
      if (!isPluginQuiet(pluginsDoneByID[pluginsDoneOrder[pdc]])) unmutedDoneCount++;
    }
    if (ids.length === 0 && unmutedDoneCount > 0) {
      railDoneCount.textContent = String(unmutedDoneCount);
      railDoneCount.hidden = false;
    } else {
      railDoneCount.hidden = true;
    }
  }

  function cleanHumanPromptText(raw) {
    var s = String(raw || "").trim();
    if (!s) return "";
    var urStart = s.indexOf("<USER_REQUEST>");
    if (urStart >= 0) {
      var rest = s.slice(urStart + 14);
      var urEnd = rest.indexOf("</USER_REQUEST>");
      if (urEnd >= 0) s = rest.slice(0, urEnd).trim();
    }
    if (!s) return "";
    if (
      s.indexOf("<SYSTEM_MESSAGE>") === 0 ||
      s.indexOf("The following is a <SYSTEM_MESSAGE> not actually sent by the user.") === 0 ||
      s.indexOf("<task-notification>") === 0 ||
      s.indexOf("<task_notification>") === 0 ||
      s.indexOf("<local-command-") === 0 ||
      s.indexOf("<command-name>/clear") === 0 ||
      s.indexOf("Caveat: The messages below were generated by the user while running local commands") === 0
    ) {
      return "";
    }
    if (s.indexOf("[Request interrupted by user") === 0 && s.charAt(s.length - 1) === "]" && s.indexOf("\n") === -1) {
      return "";
    }
    return s;
  }

  function firstLinePrompt(raw) {
    var s = cleanHumanPromptText(raw);
    if (!s) return "";
    var nl = s.search(/[\r\n]/);
    if (nl >= 0) s = s.slice(0, nl).trim();
    if (!s) return "";
    var chars = typeof Array.from === "function" ? Array.from(s) : s.split("");
    if (chars.length > 180) {
      return chars.slice(0, 180).join("") + "\u2026";
    }
    return s;
  }

  function expandedPromptTitle(label, prompt) {
    var lbl = String(label || "").trim();
    var pr = firstLinePrompt(prompt);
    if (!lbl) return pr;
    if (pr && pr.length > lbl.length && lbl.slice(-1) === "\u2026") {
      var stem = lbl.slice(0, -1).trim();
      if (stem && pr.indexOf(stem) === 0) return pr;
    }
    return lbl;
  }

  function agentRunPromptLabel(agent) {
    if (!agent) return "Agent run";
    if (agent.is_background) {
      return String(agent.label || "").trim() || firstLinePrompt(agent.prompt) || "Background task";
    }
    var pTitle = firstLinePrompt(agent.prompt);
    if (pTitle) return pTitle;
    var lbl = String(agent.label || "").trim();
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
    var map = {};
    for (var dKey in doneByID) {
      if (Object.prototype.hasOwnProperty.call(doneByID, dKey) && doneByID[dKey]) {
        map[dKey] = doneByID[dKey];
      }
    }
    for (var aKey in agentsByID) {
      if (Object.prototype.hasOwnProperty.call(agentsByID, aKey) && agentsByID[aKey]) {
        map[aKey] = agentsByID[aKey];
      }
    }
    if (previewAgent && previewAgent.run_id) {
      map[previewAgent.run_id] = previewAgent;
    }
    return map;
  }

  function stripSyntheticChildSessionSuffix(sid, bgKind) {
    var s = String(sid || "").trim();
    if (!s) return "";
    var cut = -1;
    var markers = ["-wakeup-", "-bg-task-"];
    for (var i = 0; i < markers.length; i++) {
      var idx = s.indexOf(markers[i]);
      if (idx > 0 && (cut < 0 || idx < cut)) cut = idx;
    }
    if (cut > 0) return s.slice(0, cut);
    var k = String(bgKind || "").trim().toLowerCase();
    if (k === "command" || k === "schedule" || k === "wakeup" || k === "workflow") {
      var bgIdx = s.indexOf("-bg-");
      if (bgIdx > 0) return s.slice(0, bgIdx);
    }
    return s;
  }

  function effectiveSessionKey(agent, allByID) {
    if (!agent) return "";
    if (agent.is_preview) return "__preview_session__";
    var directSid = String(agent.session_id || "").trim();
    if (directSid && !agent.is_background) return directSid;
    if (agent.previous_run_id && allByID) {
      var cur = agent;
      var seen = {};
      seen[cur.run_id] = true;
      for (var d = 0; d < 16 && cur.previous_run_id; d++) {
        var pid = cur.previous_run_id;
        if (seen[pid]) break;
        seen[pid] = true;
        var par = allByID[pid];
        if (!par) break;
        cur = par;
        var cSid = String(cur.session_id || "").trim();
        if (!cur.is_background && cSid) return cSid;
      }
      var endSid = String(cur.session_id || "").trim();
      if (endSid) {
        if (cur.is_background || agent.is_background) {
          var strippedEnd = stripSyntheticChildSessionSuffix(endSid, cur.background_kind || agent.background_kind);
          if (strippedEnd) return strippedEnd;
        }
        return endSid;
      }
      if (cur && cur.run_id) return "run:" + cur.run_id;
    }
    if (directSid) {
      if (agent.is_background) {
        var strippedDirect = stripSyntheticChildSessionSuffix(directSid, agent.background_kind);
        if (strippedDirect) return strippedDirect;
      }
      return directSid;
    }
    return "run:" + agent.run_id;
  }

  function buildRunningSessionKeys(allByID) {
    var keys = {};
    var map = allByID || buildAllKnownAgentsMap();
    if (previewAgent && previewAgent.running) {
      var pk = effectiveSessionKey(previewAgent, map);
      if (pk) keys[pk] = true;
    }
    for (var i = 0; i < runningOrder.length; i++) {
      var ra = agentsByID[runningOrder[i]];
      if (!ra) continue;
      var k = effectiveSessionKey(ra, map);
      if (k) keys[k] = true;
    }
    return keys;
  }

  function clearLingeringDoneForActiveSessions() {
    if (runningOrder.length === 0 && !(previewAgent && previewAgent.running)) return;
    var allByID = buildAllKnownAgentsMap();
    var activeKeys = buildRunningSessionKeys(allByID);
    for (var i = 0; i < doneOrder.length; i++) {
      var dID = doneOrder[i];
      var dAg = doneByID[dID];
      if (!dAg) continue;
      var sk = effectiveSessionKey(dAg, allByID);
      if (!sk || !activeKeys[sk]) continue;
      var dAnim = animByID[dID];
      if (dAnim) {
        dAnim.flashBlueUntil = 0;
        dAnim.railDoneUntil = 0;
        dAnim.doneFlashAcked = true;
      }
      if (!shotPop.hidden && flashRunID === dID && shotPop.getAttribute("data-flash-kind") === "done") {
        hideShotPop();
      }
    }
  }

  function resolveSessionMeta(sessionKey, allByID) {
    if (sessionKey === "__preview_session__") {
      var prevTitle = (previewAgent && previewAgent.session_title) || "Preview Session";
      return {
        title: prevTitle,
        tooltip: prevTitle,
        href: "/app/sessions",
        isPreview: true
      };
    }
    var members = [];
    for (var id in allByID) {
      if (!Object.prototype.hasOwnProperty.call(allByID, id)) continue;
      var cand = allByID[id];
      if (cand && effectiveSessionKey(cand, allByID) === sessionKey) {
        members.push(cand);
      }
    }
    members.sort(function (a, b) {
      var ta = Number(a.created_unix_ms) || 0;
      var tb = Number(b.created_unix_ms) || 0;
      if (ta !== tb) return ta - tb;
      return String(a.run_id || "").localeCompare(String(b.run_id || ""));
    });

    var title = "";
    var tooltip = "";
    var href = "";
    var harnessAction = null;
    for (var i = 0; i < members.length; i++) {
      var m = members[i];
      if (!m.is_background && m.session_title && String(m.session_title).trim()) {
        title = String(m.session_title).trim();
        tooltip = title;
      }
      if (!href && m.session_url) href = m.session_url;
      if (!m.is_background) {
        var ha = resolveWebHarnessAction(m);
        if (ha) harnessAction = ha;
      }
    }
    if (!harnessAction) {
      for (var hi = 0; hi < members.length; hi++) {
        var ha2 = resolveWebHarnessAction(members[hi]);
        if (ha2) harnessAction = ha2;
      }
    }
    if (!title) {
      for (var j = 0; j < members.length; j++) {
        if (members[j].session_title && String(members[j].session_title).trim()) {
          title = String(members[j].session_title).trim();
          tooltip = title;
        }
      }
    }
    if (!title) {
      for (var k = 0; k < members.length; k++) {
        var fg = members[k];
        if (!fg.is_background) {
          var fgLbl = String(fg.label || "").trim();
          if (fgLbl && fgLbl !== "Agent run" && fgLbl !== "Agent step") {
            title = expandedPromptTitle(fgLbl, fg.prompt);
            tooltip = agentPromptTooltipText(fg) || title;
            break;
          }
          var fgPr = firstLinePrompt(fg.prompt);
          if (fgPr) {
            title = fgPr;
            tooltip = agentPromptTooltipText(fg) || fgPr;
            break;
          }
        }
      }
    }
    if (!title && members.length > 0) {
      var r0 = members[0];
      var r0Lbl = String(r0.label || "").trim();
      title = (r0Lbl && r0Lbl !== "Agent run" && r0Lbl !== "Agent step") ? expandedPromptTitle(r0Lbl, r0.prompt) : firstLinePrompt(r0.prompt);
      tooltip = agentPromptTooltipText(r0) || title;
    }
    if (!title) {
      title = sessionKey.indexOf("run:") === 0 ? "Agent session" : sessionKey;
    }
    if (!tooltip) {
      tooltip = title;
    }
    if (!href) {
      href = "/app/sessions/" + encodeURIComponent(sessionKey);
    }
    return {
      title: title,
      tooltip: tooltip,
      href: safeHref(href),
      harnessAction: harnessAction,
      isPreview: false
    };
  }

  function groupTabRunsIntoSessions(runningItems, doneItems, allByID, activeSessionKeys) {
    var byKey = {};
    var runningGroups = [];
    var doneGroups = [];

    function ensureGroup(agent) {
      var key = effectiveSessionKey(agent, allByID);
      var g = byKey[key];
      if (!g) {
        var meta = resolveSessionMeta(key, allByID);
        g = {
          key: key,
          title: meta.title,
          tooltip: meta.tooltip || meta.title,
          href: meta.href,
          harnessAction: meta.harnessAction || null,
          isPreview: meta.isPreview,
          runningRuns: [],
          doneRuns: []
        };
        byKey[key] = g;
      }
      return g;
    }

    for (var i = 0; i < runningItems.length; i++) {
      var ra = runningItems[i];
      if (!ra) continue;
      var rg = ensureGroup(ra);
      if (rg.runningRuns.length === 0) runningGroups.push(rg);
      rg.runningRuns.push(ra);
    }

    for (var j = 0; j < doneItems.length; j++) {
      var da = doneItems[j];
      if (!da) continue;
      var dKey = effectiveSessionKey(da, allByID);
      var existing = byKey[dKey];
      if (existing && existing.runningRuns.length > 0) {
        existing.doneRuns.push(da);
        continue;
      }
      if (activeSessionKeys && activeSessionKeys[dKey]) {
        continue;
      }
      var dg = ensureGroup(da);
      if (dg.runningRuns.length === 0 && dg.doneRuns.length === 0) {
        doneGroups.push(dg);
      }
      dg.doneRuns.push(da);
    }

    function isAncestorRun(ancID, desc, map) {
      var cur = desc;
      var seen = {};
      for (var step = 0; step < 16 && cur && cur.previous_run_id; step++) {
        var pid = cur.previous_run_id;
        if (pid === ancID) return true;
        if (seen[pid]) break;
        seen[pid] = true;
        cur = map[pid];
      }
      return false;
    }

    function sortDoneNewestFirst(arr) {
      if (arr.length <= 1) return;
      arr.sort(function (a, b) {
        if (isAncestorRun(a.run_id, b, allByID)) return 1;
        if (isAncestorRun(b.run_id, a, allByID)) return -1;
        var ta = Number(a.created_unix_ms) || 0;
        var tb = Number(b.created_unix_ms) || 0;
        if (ta > 0 && tb > 0 && ta !== tb) return tb - ta;
        return 0;
      });
    }

    for (var rgIdx = 0; rgIdx < runningGroups.length; rgIdx++) {
      sortDoneNewestFirst(runningGroups[rgIdx].doneRuns);
    }
    for (var dgIdx = 0; dgIdx < doneGroups.length; dgIdx++) {
      sortDoneNewestFirst(doneGroups[dgIdx].doneRuns);
    }

    return { runningGroups: runningGroups, doneGroups: doneGroups };
  }

  function makeSessionChevronSVG() {
    var ns = "http://www.w3.org/2000/svg";
    var svg = document.createElementNS(ns, "svg");
    svg.setAttribute("class", "agent-session-chevron");
    svg.setAttribute("viewBox", "0 0 16 16");
    svg.setAttribute("aria-hidden", "true");
    var path = document.createElementNS(ns, "path");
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
    var ns = "http://www.w3.org/2000/svg";
    var svg = document.createElementNS(ns, "svg");
    svg.setAttribute("class", "agent-session-icon");
    svg.setAttribute("viewBox", "0 0 16 16");
    svg.setAttribute("aria-hidden", "true");
    var rect = document.createElementNS(ns, "rect");
    rect.setAttribute("x", "2.25");
    rect.setAttribute("y", "3");
    rect.setAttribute("width", "11.5");
    rect.setAttribute("height", "8.5");
    rect.setAttribute("rx", "2");
    rect.setAttribute("fill", "none");
    rect.setAttribute("stroke", "currentColor");
    rect.setAttribute("stroke-width", "1.5");
    var tail = document.createElementNS(ns, "path");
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
    var ns = "http://www.w3.org/2000/svg";
    var svg = document.createElementNS(ns, "svg");
    svg.setAttribute("viewBox", "0 0 16 16");
    svg.setAttribute("aria-hidden", "true");
    var arrow = document.createElementNS(ns, "path");
    arrow.setAttribute("d", "M8 9.75v-6.5M5.25 5.75L8 3 10.75 5.75");
    arrow.setAttribute("fill", "none");
    arrow.setAttribute("stroke", "currentColor");
    arrow.setAttribute("stroke-width", "1.7");
    arrow.setAttribute("stroke-linecap", "round");
    arrow.setAttribute("stroke-linejoin", "round");
    var tray = document.createElementNS(ns, "path");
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
    var ns = "http://www.w3.org/2000/svg";
    var svg = document.createElementNS(ns, "svg");
    svg.setAttribute("viewBox", "0 0 16 16");
    svg.setAttribute("aria-hidden", "true");
    var path = document.createElementNS(ns, "path");
    path.setAttribute("d", "M4.25 4.25l7.5 7.5M11.75 4.25l-7.5 7.5");
    path.setAttribute("fill", "none");
    path.setAttribute("stroke", "currentColor");
    path.setAttribute("stroke-width", "1.8");
    path.setAttribute("stroke-linecap", "round");
    svg.appendChild(path);
    return svg;
  }

  function postLiveSessionAction(endpoint, body) {
    return fetch(endpoint, {
      method: "POST",
      credentials: "same-origin",
      headers: {
        "Content-Type": "application/json",
        "Accept": "application/json"
      },
      body: JSON.stringify(body || {})
    }).then(function (res) {
      return res.json().catch(function () { return {}; }).then(function (data) {
        if (!res.ok) {
          var errMsg = (data && data.error) || "";
          if (!errMsg) {
            errMsg = res.status === 404
              ? "Not supported by server (404 \u2014 update or restart server)"
              : ("Request failed (" + res.status + ")");
          }
          return {
            ok: false,
            status: res.status,
            error: errMsg
          };
        }
        return { ok: true, status: res.status, data: data || {} };
      });
    }).catch(function (err) {
      return { ok: false, status: 0, error: (err && err.message) || "Network error" };
    });
  }

  function moveSessionBackground(group, targetBg) {
    if (!group || !group.key || group.isPreview || pendingSessionActions[group.key]) return;
    var allMap = buildAllKnownAgentsMap();
    var targetIDs = [];
    var seen = {};
    function addID(item) {
      if (item && item.run_id && item.is_mine && !seen[item.run_id]) {
        seen[item.run_id] = true;
        targetIDs.push(item.run_id);
      }
    }
    var i;
    for (i = 0; i < (group.runningRuns || []).length; i++) addID(group.runningRuns[i]);
    for (i = 0; i < (group.doneRuns || []).length; i++) addID(group.doneRuns[i]);
    for (var id in allMap) {
      if (!Object.prototype.hasOwnProperty.call(allMap, id)) continue;
      var cand = allMap[id];
      if (cand && cand.is_mine && effectiveSessionKey(cand, allMap) === group.key) {
        addID(cand);
      }
    }
    if (targetIDs.length === 0) return;

    var key = group.key;
    pendingSessionActions[key] = "backgrounding";
    delete sessionActionErrors[key];
    renderAll(true);

    postLiveSessionAction("/app/live/sessions/background", {
      session_id: key,
      run_ids: targetIDs,
      background: !!targetBg
    }).then(function (res) {
      delete pendingSessionActions[key];
      if (!res || !res.ok) {
        sessionActionErrors[key] = {
          msg: (res && res.error) || (targetBg ? "Could not move session to background" : "Could not move session to Live"),
          until: Date.now() + 6000
        };
        renderAll(true);
        var errBtn = findSessionBgBtnAnchor(key);
        if (errBtn) {
          showPromptTooltip("bg:" + key, "action-tip", errBtn);
        }
        return;
      }
      var returnedIDs = (res && res.data && Array.isArray(res.data.run_ids)) ? res.data.run_ids : [];
      for (var ri = 0; ri < returnedIDs.length; ri++) {
        var rID = returnedIDs[ri];
        if (typeof rID === "string" && rID && !seen[rID]) {
          seen[rID] = true;
          targetIDs.push(rID);
        }
      }
      var nowMs = Date.now();
      for (var k = 0; k < targetIDs.length; k++) {
        var rid = targetIDs[k];
        manualMovedIDs[rid] = nowMs + 15000;
        manualBgOverrides[rid] = { bg: !!targetBg, until: nowMs + 5000 };
        if (targetBg) {
          if (flashRunID === rid) hideShotPop();
          if (activeHoverRunID === rid) hideDotPopover(true);
        }
        var cands = [agentsByID[rid], doneByID[rid]];
        for (var ci = 0; ci < cands.length; ci++) {
          var ag = cands[ci];
          if (!ag) continue;
          if (targetBg) {
            ag.is_background = true;
            if (!ag.background_kind) ag.background_kind = "background";
          } else {
            var bgk = String(ag.background_kind || "").toLowerCase();
            if (!bgk || bgk === "background") {
              ag.is_background = false;
              ag.background_kind = "";
            }
          }
        }
      }
      if (tipSlot === "action-tip" && tipRunID === "bg:" + key) {
        hidePromptTooltip(true);
      }
      persistDone();
      renderAll(true);
      if (window.__step23SoftNav && typeof window.__step23SoftNav.clearCache === "function") {
        window.__step23SoftNav.clearCache();
      }
      if (window.__step23Live && typeof window.__step23Live.refresh === "function") {
        window.__step23Live.refresh();
      }
    });
  }

  function renderAgentRow(agent, isRunning, now, sessionHarnessSig, opts) {
    var textKeyPrefix = (opts && opts.keyPrefix) || "";
    var onTextExpandToggle = (opts && opts.onTextExpandToggle) || null;
    var anim = ensureAnim(agent.run_id);
    var quiet = isAgentQuiet(agent);
    var waitingForUser = isAgentWaitingForUser(agent);
    var waitSurfaceFlash = isWaitingSurfaceFlashActive(agent, anim);
    var li = document.createElement("li");
    var rowCls = "agent-item";
    if (waitingForUser) rowCls += " is-waiting";
    if (!quiet) {
      if (waitSurfaceFlash) rowCls += " is-flash-red";
      else if (anim.flashYellowUntil > now && prefs.startFlashEnabled) rowCls += " is-flash-yellow";
      else if (isDoneFlashActive(agent, anim, now)) rowCls += " is-flash-blue";
    }
    li.className = rowCls;
    li.setAttribute("data-agent-row", agent.run_id);
    if (waitingForUser) {
      li.setAttribute("data-waiting-for-user", "true");
      (function (boundRunID) {
        li.addEventListener("click", function () {
          acknowledgeWaitingFlash(boundRunID);
        });
      })(agent.run_id);
    }
    if (agent.is_background) {
      li.setAttribute("data-background", "true");
    }

    var top = document.createElement("div");
    top.className = "agent-item-top";

    var dot = document.createElement("span");
    applyDotClasses(dot, agent, anim, now);
    (function (boundDotRunID) {
      dot.addEventListener("mouseenter", function () {
        acknowledgeDotBlink(boundDotRunID);
      });
    })(agent.run_id);
    top.appendChild(dot);

    var rowLabel = agentRunPromptLabel(agent);
    var fullPrompt = agentPromptTooltipText(agent);
    var rowTitleNoun = (agent.is_background && String(agent.background_kind || "").toLowerCase() === "command") ? "command" : "prompt";
    var rowTitleIsCmd = (agent.is_background && String(agent.background_kind || "").toLowerCase() === "command");
    var titleEl;
    if (agent.is_preview) {
      titleEl = document.createElement("span");
      titleEl.className = "agent-item-title";
      rowLabel = rowLabel || "Preview Agent";
    } else {
      titleEl = document.createElement("a");
      titleEl.className = "agent-item-title";
      titleEl.href = safeHref(agent.run_url || agent.step_url);
    }
    if (fullPrompt) titleEl.setAttribute("data-full-prompt", fullPrompt);
    var titleExpandBtn = createTextExpandButton(titleEl, "item-title", rowTitleNoun, onTextExpandToggle);
    configureExpandableText(titleEl, titleExpandBtn, top, {
      key: textKeyPrefix + "item-title:" + agent.run_id,
      collapsedText: rowLabel,
      fullText: fullPrompt || rowLabel,
      noun: rowTitleNoun,
      slot: "item-title",
      isCommand: rowTitleIsCmd
    });
    top.appendChild(titleEl);
    top.appendChild(titleExpandBtn);
    li.appendChild(top);

    if (isRunning) {
      var stageRow = document.createElement("div");
      stageRow.className = "agent-item-stage";

      var stageTxt = document.createElement("span");
      stageTxt.className = "agent-stage-text";
      stageTxt.textContent = agent.stage_label || "Running";
      stageRow.appendChild(stageTxt);

      var thinkPill = document.createElement("span");
      thinkPill.className = "agent-thinking-pill";
      thinkPill.setAttribute("data-level", agent.thinking_level || "medium");
      thinkPill.textContent = "Thinking \u00b7 " + (agent.thinking_label || "Medium");
      stageRow.appendChild(thinkPill);
      li.appendChild(stageRow);

      var livePct = computeLiveProgressPct(agent, anim, now);
      var roundedPct = Math.round(livePct);

      var progRow = document.createElement("div");
      progRow.className = "agent-progress-row";
      if (agent.progress_detail) progRow.title = agent.progress_detail;

      var track = document.createElement("div");
      track.className = "agent-progress-track";
      track.setAttribute("role", "progressbar");
      track.setAttribute("aria-valuemin", "0");
      track.setAttribute("aria-valuemax", "100");
      track.setAttribute("aria-valuenow", String(roundedPct));
      track.setAttribute("data-agent-bar-track", agent.run_id);

      var fill = document.createElement("div");
      fill.className = "agent-progress-fill " + (waitingForUser ? "is-waiting" : "is-running");
      fill.setAttribute("data-agent-bar-fill", agent.run_id);
      fill.style.width = livePct.toFixed(1) + "%";
      fill.style.setProperty("--bar-color", resolveAgentDotColor(agent, anim, now, livePct));
      track.appendChild(fill);
      syncProgressTicks(track, agent.plan_total);
      progRow.appendChild(track);

      var pct = document.createElement("span");
      pct.className = "agent-pct";
      pct.setAttribute("data-agent-pct", agent.run_id);
      pct.textContent = String(roundedPct) + "%";
      progRow.appendChild(pct);
      li.appendChild(progRow);

      var progLblText = formatLiveProgressLabel(agent, now);
      if (progLblText || agent.progress_source) {
        var progMeta = document.createElement("div");
        progMeta.className = "agent-progress-meta";
        if (agent.progress_detail) progMeta.title = agent.progress_detail;

        var srcPill = document.createElement("span");
        var srcVal = agent.progress_source || "telemetry";
        srcPill.className = "agent-progress-source";
        srcPill.setAttribute("data-source", srcVal);
        srcPill.textContent = progressSourceBadgeText(srcVal);
        progMeta.appendChild(srcPill);

        var progLblEl = document.createElement("span");
        progLblEl.className = "agent-progress-label";
        progLblEl.setAttribute("data-agent-prog-label", agent.run_id);
        progLblEl.textContent = progLblText;
        progMeta.appendChild(progLblEl);
        li.appendChild(progMeta);
      }

      if (agent.activity) {
        var actRow = document.createElement("div");
        actRow.className = "agent-activity-row";
        var act = document.createElement("p");
        act.className = "agent-item-activity";
        var actNoun = activityExpandNoun(agent);
        var actExpandBtn = createTextExpandButton(act, "item-activity", actNoun, onTextExpandToggle);
        configureExpandableText(act, actExpandBtn, actRow, {
          key: textKeyPrefix + "item-activity:" + agent.run_id,
          collapsedText: agent.activity,
          fullText: activityExpandText(agent) || agent.activity,
          noun: actNoun,
          slot: "item-activity",
          isCommand: agent.stage === "command"
        });
        actRow.appendChild(act);
        actRow.appendChild(actExpandBtn);
        li.appendChild(actRow);
      }
    }

    var foot = document.createElement("div");
    foot.className = "agent-item-foot";

    var durSpan = document.createElement("span");
    durSpan.setAttribute("data-agent-dur", agent.run_id);
    if (isRunning && agent.live_start_ms > 0) {
      durSpan.textContent = formatLiveDuration(Math.max(agent.duration_ms || 0, now - agent.live_start_ms), true);
    } else {
      durSpan.textContent = (agent.status_label || "Completed") + " \u00b7 " + (agent.duration_label || "0s");
    }
    foot.appendChild(durSpan);

    var rightMeta = document.createElement("span");
    rightMeta.className = "agent-item-meta";

    if (agent.hostname) {
      var hostSpan = document.createElement("span");
      hostSpan.className = "agent-item-tokens";
      hostSpan.textContent = agent.hostname;
      hostSpan.title = "Machine hostname: " + agent.hostname;
      rightMeta.appendChild(hostSpan);
    }

    var bgBadge = formatBackgroundBadge(agent);
    if (bgBadge) {
      var bgSpan = document.createElement("span");
      bgSpan.className = "agent-bg-pill";
      bgSpan.textContent = bgBadge;
      rightMeta.appendChild(bgSpan);
    }

    var scope = agent.is_preview ? "preview" : (agent.visibility || "private");
    var scopeSpan = document.createElement("span");
    scopeSpan.className = "agent-scope-pill";
    scopeSpan.setAttribute("data-scope", scope);
    scopeSpan.textContent = scope;
    rightMeta.appendChild(scopeSpan);

    var tokSpan = document.createElement("span");
    tokSpan.className = "agent-item-tokens";
    tokSpan.setAttribute("data-agent-tokens", "");
    tokSpan.textContent = agent.token_summary || "0 tokens";
    tokSpan.title = agent.token_detail || "";
    rightMeta.appendChild(tokSpan);

    foot.appendChild(rightMeta);

    li.appendChild(foot);

    if (!agent.is_preview) {
      var rowActions = document.createElement("div");
      rowActions.className = "agent-pop-actions agent-item-actions";

      var stepLink = document.createElement("a");
      stepLink.className = "agent-open-btn agent-step-link";
      stepLink.href = resolveAgentStepHref(agent, waitingForUser);
      stepLink.textContent = waitingForUser ? questionActionLabel(agent) : (isRunning ? "Open live \u2192" : "Open run \u2192");
      rowActions.appendChild(stepLink);

      var rowHarness = resolveWebHarnessAction(agent);
      if (rowHarness && harnessActionSignature(rowHarness) !== (sessionHarnessSig || "")) {
        var rowHarnessEl = createWebHarnessControl(rowHarness, "agent-harness-btn agent-harness-link", function () {
          acknowledgeWaitingFlash(agent.run_id);
        }, true);
        if (rowHarnessEl) rowActions.appendChild(rowHarnessEl);
        var rowHarnessCliEl = createWebHarnessCliCopyBtn(rowHarness, function () {
          acknowledgeWaitingFlash(agent.run_id);
        });
        if (rowHarnessCliEl) rowActions.appendChild(rowHarnessCliEl);
      }

      var rowFuKey = "";
      if (!isRunning && agent.followup && agent.followup.available) {
        rowFuKey = (opts && opts.keyPrefix ? opts.keyPrefix : "") + "run:" + agent.run_id;
        var rowFuBtn = createFollowUpToggleButton(rowFuKey, agent.followup);
        if (rowFuBtn) rowActions.appendChild(rowFuBtn);
      }

      if (!isRunning && agent.commit_ready && agent.commit_actions) {
        var rowCommitMenu = createCommitReadyDropdown(agent.commit_actions, true);
        if (rowCommitMenu) rowActions.appendChild(rowCommitMenu);
      }

      li.appendChild(rowActions);
      if (rowFuKey && openFollowUpKeys[rowFuKey]) {
        var rowFuComposer = renderFollowUpComposer(rowFuKey, agent.followup);
        if (rowFuComposer) li.appendChild(rowFuComposer);
      }
    }
    return li;
  }

  function renderSessionGroup(group, now, opts) {
    var stateTab = (opts && opts.tab) || activeTab;
    var textKeyPrefix = (opts && opts.keyPrefix) || "";
    var onTextExpandToggle = (opts && opts.onTextExpandToggle) || null;
    var isRunningSess = group.runningRuns.length > 0;
    var hasDone = group.doneRuns.length > 0;
    var sessExpanded = hasDone && isSessionExpanded(group.key, stateTab);

    var flashYellow = false;
    var flashRed = false;
    var flashBlue = false;
    var hasWaitingSess = false;
    for (var fi = 0; fi < group.runningRuns.length; fi++) {
      var rAg = group.runningRuns[fi];
      var rAnim = ensureAnim(rAg.run_id);
      if (isAgentWaitingForUser(rAg)) hasWaitingSess = true;
      if (!isAgentQuiet(rAg)) {
        if (isWaitingSurfaceFlashActive(rAg, rAnim)) flashRed = true;
        else if (rAnim.flashYellowUntil > now && prefs.startFlashEnabled) flashYellow = true;
      }
    }
    for (var di = 0; di < group.doneRuns.length; di++) {
      var dAg = group.doneRuns[di];
      var dAnim = ensureAnim(dAg.run_id);
      if (!isRunningSess && di === 0 && isAgentWaitingForUser(dAg)) hasWaitingSess = true;
      if (!isAgentQuiet(dAg) && isDoneFlashActive(dAg, dAnim, now)) {
        flashBlue = true;
      }
    }

    var sessLi = document.createElement("li");
    var sessCls = "agent-session " + (isRunningSess ? "is-running" : "is-done");
    if (hasWaitingSess) sessCls += " is-waiting";
    if (sessExpanded) sessCls += " is-expanded";
    if (isRunningSess && flashRed) sessCls += " is-flash-red";
    else if (!isRunningSess && flashBlue) sessCls += " is-flash-blue";
    else if (isRunningSess && flashYellow) sessCls += " is-flash-yellow";
    sessLi.className = sessCls;
    sessLi.setAttribute("data-session-card", group.key);
    sessLi.setAttribute("data-session-expanded", sessExpanded ? "true" : "false");

    var head = document.createElement("div");
    head.className = "agent-session-head";
    if (hasWaitingSess) {
      head.addEventListener("click", function () {
        acknowledgeSessionWaitingFlashes(group);
      });
    }

    var titleSpan = document.createElement("span");
    titleSpan.className = "agent-session-title";
    var sessTooltip = String(group.tooltip || group.title || "").trim();
    if (sessTooltip) titleSpan.setAttribute("data-full-prompt", sessTooltip);
    var sessTitleExpandBtn = createTextExpandButton(titleSpan, "session-title", "session title", onTextExpandToggle);
    configureExpandableText(titleSpan, sessTitleExpandBtn, head, {
      key: textKeyPrefix + "session-title:" + sessionStateKey(group.key, stateTab),
      collapsedText: group.title,
      fullText: sessTooltip || group.title,
      noun: "session title",
      slot: "session-title",
      isCommand: false
    });

    if (hasDone) {
      var toggle = document.createElement("button");
      toggle.type = "button";
      toggle.className = "agent-session-toggle";
      toggle.setAttribute("data-session-toggle", group.key);
      toggle.setAttribute("aria-expanded", sessExpanded ? "true" : "false");
      toggle.appendChild(makeSessionChevronSVG());

      if (!isRunningSess && group.doneRuns.length > 0) {
        var repDone = group.doneRuns[0];
        var repAnim = ensureAnim(repDone.run_id);
        var headDot = document.createElement("span");
        applyDotClasses(headDot, repDone, flashBlue ? { flashBlueUntil: now + 1000, doneFlashAcked: false } : repAnim, now);
        headDot.addEventListener("mouseenter", function () {
          acknowledgeSessionDoneFlashes(group);
        });
        toggle.appendChild(headDot);
      }

      toggle.appendChild(titleSpan);

      var countBadge = document.createElement("span");
      countBadge.className = "agent-session-count";
      countBadge.setAttribute("data-session-done-count", String(group.doneRuns.length));
      if (isRunningSess) {
        countBadge.textContent = group.doneRuns.length + " done";
      } else {
        countBadge.textContent = group.doneRuns.length === 1 ? "1 run" : (group.doneRuns.length + " runs");
      }
      toggle.appendChild(countBadge);

      (function (boundKey, boundTab) {
        toggle.addEventListener("click", function () {
          toggleSessionExpandedState(boundKey, boundTab);
        });
      })(group.key, stateTab);
      head.appendChild(toggle);
    } else if (group.isPreview) {
      var lblSpan = document.createElement("span");
      lblSpan.className = "agent-session-label-link";
      lblSpan.appendChild(makeSessionIconSVG());
      lblSpan.appendChild(titleSpan);
      head.appendChild(lblSpan);
    } else {
      var lblLink = document.createElement("a");
      lblLink.className = "agent-session-label-link";
      lblLink.href = group.href;
      lblLink.appendChild(makeSessionIconSVG());
      lblLink.appendChild(titleSpan);
      head.appendChild(lblLink);
    }
    head.appendChild(sessTitleExpandBtn);

    var allGroupRuns = (group.runningRuns || []).concat(group.doneRuns || []);
    var canManageSess = false;
    var hasForegroundRun = false;
    var hasMovableBgRun = false;
    for (var gi = 0; gi < allGroupRuns.length; gi++) {
      var gr = allGroupRuns[gi];
      if (!gr) continue;
      if (gr.is_mine) canManageSess = true;
      if (!gr.is_background) {
        hasForegroundRun = true;
      } else {
        var grKind = String(gr.background_kind || "").toLowerCase();
        if (grKind === "background" || (grKind === "" && !!String(gr.prompt || "").trim())) {
          hasMovableBgRun = true;
        }
      }
    }
    canManageSess = !group.isPreview && canManageSess;
    var canMoveToBg = canManageSess && hasForegroundRun;
    var canMoveToLive = canManageSess && !hasForegroundRun && hasMovableBgRun;

    if (canMoveToBg || canMoveToLive) {
      var headActions = document.createElement("div");
      headActions.className = "agent-session-head-actions";
      var pendingKind = pendingSessionActions[group.key] || "";
      var errObj = sessionActionErrors[group.key];
      var errMsg = (errObj && errObj.until > now) ? errObj.msg : "";

      var toBg = canMoveToBg;
      var bgBtn = document.createElement("button");
      bgBtn.type = "button";
      bgBtn.className = "agent-session-head-btn agent-session-bg-btn" +
        (toBg ? " is-to-bg" : " is-to-live") +
        (pendingKind === "backgrounding" ? " is-busy" : "") +
        (errMsg ? " is-error" : "");
      bgBtn.setAttribute("data-session-bg-btn", group.key);
      bgBtn.setAttribute("data-target-background", toBg ? "true" : "false");
      var bgLabel = toBg ? "Move session to background" : "Move session back to Live";
      var bgTip = errMsg ? (bgLabel + " (" + errMsg + ")") : bgLabel;
      bgBtn.title = bgTip;
      bgBtn.setAttribute("aria-label", bgLabel);
      bgBtn.setAttribute("data-action-tip", bgTip);
      bgBtn.disabled = !!pendingKind;
      if (toBg) {
        bgBtn.appendChild(makeSessionDismissIconSVG());
      } else {
        bgBtn.appendChild(makeSessionRestoreLiveIconSVG());
        var bgTxt = document.createElement("span");
        bgTxt.textContent = "Live";
        bgBtn.appendChild(bgTxt);
      }
      bindPromptTooltipTarget(bgBtn, "bg:" + group.key, "action-tip");
      (function (boundGroup, boundToBg) {
        bgBtn.addEventListener("click", function (ev) {
          ev.stopPropagation();
          moveSessionBackground(boundGroup, boundToBg);
        });
      })(group, toBg);
      headActions.appendChild(bgBtn);
      head.appendChild(headActions);
    }

    var sessHarness = !group.isPreview ? group.harnessAction : null;
    var sessHarnessSig = harnessActionSignature(sessHarness);
    var sessActions = null;
    if (!group.isPreview) {
      sessActions = document.createElement("div");
      sessActions.className = "agent-pop-actions agent-session-actions";
      var sessLink = document.createElement("a");
      sessLink.className = "agent-open-btn agent-session-link";
      sessLink.href = group.href;
      sessLink.textContent = "Open session \u2192";
      sessActions.appendChild(sessLink);
      if (sessHarness) {
        var sessHarnessEl = createWebHarnessControl(sessHarness, "agent-harness-btn agent-harness-link", function () {
          acknowledgeSessionWaitingFlashes(group);
        }, true);
        if (sessHarnessEl) sessActions.appendChild(sessHarnessEl);
        var sessHarnessCliEl = createWebHarnessCliCopyBtn(sessHarness, function () {
          acknowledgeSessionWaitingFlashes(group);
        });
        if (sessHarnessCliEl) sessActions.appendChild(sessHarnessCliEl);
      }
      var sessFuKey = "";
      var sessFuAction = (!isRunningSess && group.doneRuns && group.doneRuns.length > 0 && group.doneRuns[0].followup && group.doneRuns[0].followup.available)
        ? group.doneRuns[0].followup
        : null;
      if (sessFuAction) {
        sessFuKey = (opts && opts.keyPrefix ? opts.keyPrefix : "") + "sess:" + group.key;
        var sessFuBtn = createFollowUpToggleButton(sessFuKey, sessFuAction);
        if (sessFuBtn) sessActions.appendChild(sessFuBtn);
      }
      if (!isRunningSess && group.doneRuns && group.doneRuns.length > 0 && group.doneRuns[0].commit_ready && group.doneRuns[0].commit_actions) {
        var sessCommitMenu = createCommitReadyDropdown(group.doneRuns[0].commit_actions, true);
        if (sessCommitMenu) sessActions.appendChild(sessCommitMenu);
      }
    }

    sessLi.appendChild(head);
    if (sessActions && isRunningSess) {
      sessLi.appendChild(sessActions);
    }

    if (!isRunningSess && group.doneRuns.length > 0) {
      var latestDone = group.doneRuns[0];
      var sumDurMs = 0;
      var sumTok = 0;
      var hostVal = "";
      var statusLabel = latestDone.status_label || "Completed";
      for (var sIdx = 0; sIdx < group.doneRuns.length; sIdx++) {
        var dr = group.doneRuns[sIdx];
        if (dr.duration_ms > 0) sumDurMs += Number(dr.duration_ms) || 0;
        if (dr.total_tokens > 0) sumTok += Number(dr.total_tokens) || 0;
        if (!hostVal && dr.hostname) hostVal = dr.hostname;
        if (dr.stage === "error") statusLabel = dr.status_label || "Error";
      }
      var durText = sumDurMs > 0
        ? formatLiveDuration(sumDurMs, false)
        : (latestDone.duration_label || "0s");
      var tokText = (group.doneRuns.length === 1 && !(sumTok > 0) && latestDone.token_summary)
        ? latestDone.token_summary
        : formatCompactTokenTotal(sumTok);

      var sFoot = document.createElement("div");
      sFoot.className = "agent-session-foot";
      var sDur = document.createElement("span");
      sDur.textContent = statusLabel + " \u00b7 " + durText;
      sFoot.appendChild(sDur);

      var sMeta = document.createElement("span");
      sMeta.className = "agent-item-meta";
      if (hostVal) {
        var sHost = document.createElement("span");
        sHost.className = "agent-item-tokens";
        sHost.textContent = hostVal;
        sHost.title = "Machine hostname: " + hostVal;
        sMeta.appendChild(sHost);
      }
      var sBg = formatBackgroundBadge(latestDone);
      if (sBg) {
        var sBgSpan = document.createElement("span");
        sBgSpan.className = "agent-bg-pill";
        sBgSpan.textContent = sBg;
        sMeta.appendChild(sBgSpan);
      }
      var sScope = latestDone.is_preview ? "preview" : (latestDone.visibility || "private");
      var sScopeSpan = document.createElement("span");
      sScopeSpan.className = "agent-scope-pill";
      sScopeSpan.setAttribute("data-scope", sScope);
      sScopeSpan.textContent = sScope;
      sMeta.appendChild(sScopeSpan);

      var sTokSpan = document.createElement("span");
      sTokSpan.className = "agent-item-tokens";
      sTokSpan.setAttribute("data-session-tokens", "");
      sTokSpan.textContent = tokText;
      sMeta.appendChild(sTokSpan);

      sFoot.appendChild(sMeta);
      sessLi.appendChild(sFoot);
    }

    if (sessActions && !isRunningSess) {
      sessLi.appendChild(sessActions);
      if (sessFuKey && sessFuAction && openFollowUpKeys[sessFuKey]) {
        var sessFuComposer = renderFollowUpComposer(sessFuKey, sessFuAction);
        if (sessFuComposer) sessLi.appendChild(sessFuComposer);
      }
    }

    if (isRunningSess) {
      var runUl = document.createElement("ul");
      runUl.className = "agent-session-runs";
      runUl.setAttribute("data-session-running-list", group.key);
      for (var ri = 0; ri < group.runningRuns.length; ri++) {
        runUl.appendChild(renderAgentRow(group.runningRuns[ri], true, now, sessHarnessSig, opts));
      }
      sessLi.appendChild(runUl);
    }

    if (hasDone && sessExpanded) {
      var doneWrap = document.createElement("div");
      doneWrap.className = "agent-session-done-wrap";
      doneWrap.setAttribute("data-session-done-wrap", group.key);
      if (isRunningSess) {
        var subhead = document.createElement("div");
        subhead.className = "agent-session-subhead";
        subhead.textContent = "Completed in session (" + group.doneRuns.length + ")";
        doneWrap.appendChild(subhead);
      }
      var doneUl = document.createElement("ul");
      doneUl.className = "agent-session-runs agent-session-done-list";
      doneUl.setAttribute("data-session-done-list", group.key);
      for (var dIdx = 0; dIdx < group.doneRuns.length; dIdx++) {
        doneUl.appendChild(renderAgentRow(group.doneRuns[dIdx], false, now, sessHarnessSig, opts));
      }
      doneWrap.appendChild(doneUl);
      sessLi.appendChild(doneWrap);
    }

    return sessLi;
  }

  function groupPluginsIntoSessions(runningPlugins, donePlugins, allByID) {
    var byKey = {};
    var runningGroups = [];
    var doneGroups = [];

    function ensureGroup(p) {
      var key = p.session_id;
      var g = byKey[key];
      if (!g) {
        var hasAgentMember = false;
        for (var id in allByID) {
          if (Object.prototype.hasOwnProperty.call(allByID, id) && allByID[id] && effectiveSessionKey(allByID[id], allByID) === key) {
            hasAgentMember = true;
            break;
          }
        }
        var meta = hasAgentMember ? resolveSessionMeta(key, allByID) : null;
        var fallbackTitle = String(p.title || key).trim() || "Agent session";
        g = {
          key: key,
          title: (meta && meta.title) || fallbackTitle,
          tooltip: (meta && meta.tooltip) || fallbackTitle,
          href: (meta && meta.href) || safeHref(p.session_url || ("/app/sessions/" + encodeURIComponent(key))),
          isPreview: false,
          runningPlugins: [],
          donePlugins: []
        };
        byKey[key] = g;
      }
      return g;
    }

    for (var i = 0; i < runningPlugins.length; i++) {
      var rp = runningPlugins[i];
      if (!rp) continue;
      var rg = ensureGroup(rp);
      if (rg.runningPlugins.length === 0) runningGroups.push(rg);
      rg.runningPlugins.push(rp);
    }

    for (var j = 0; j < donePlugins.length; j++) {
      var dp = donePlugins[j];
      if (!dp) continue;
      var dg = ensureGroup(dp);
      if (dg.runningPlugins.length === 0 && dg.donePlugins.length === 0) {
        doneGroups.push(dg);
      }
      dg.donePlugins.push(dp);
    }

    return { runningGroups: runningGroups, doneGroups: doneGroups };
  }

  function renderPluginRow(p, isRunning, now) {
    var pKey = pluginItemKey(p);
    var railID = "plugin:" + pKey;
    var anim = ensureAnim(railID);
    var quiet = isPluginQuiet(p);
    var isErr = p.status === "failed";
    var li = document.createElement("li");
    var rowCls = "agent-item";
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

    var top = document.createElement("div");
    top.className = "agent-item-top";

    var dot = document.createElement("span");
    var dotCls = "agent-dot";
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
    dot.addEventListener("mouseenter", function () {
      acknowledgeDotBlink(railID);
    });
    top.appendChild(dot);

    var href = safeHref(p.plugin_url);
    var rowTip = pluginTooltipForItem(p);
    var titleLink = document.createElement("a");
    titleLink.className = "agent-item-title";
    titleLink.href = href;
    titleLink.textContent = (p.plugin_icon || "\u2726") + " " + p.plugin_name + (p.unit_label ? (" " + p.unit_label) : "");
    if (rowTip) {
      titleLink.title = rowTip;
      titleLink.setAttribute("data-plugin-tip", rowTip);
    }
    top.appendChild(titleLink);
    li.appendChild(top);

    if (isRunning) {
      var stageRow = document.createElement("div");
      stageRow.className = "agent-item-stage";
      var stageTxt = document.createElement("span");
      stageTxt.className = "agent-stage-text";
      stageTxt.textContent = p.stage_label || "Synthesizing";
      stageRow.appendChild(stageTxt);
      li.appendChild(stageRow);
    } else if (p.summary) {
      var act = document.createElement("p");
      act.className = "agent-item-activity";
      act.textContent = p.summary;
      li.appendChild(act);
    }

    var foot = document.createElement("div");
    foot.className = "agent-item-foot";

    var stSpan = document.createElement("span");
    var vs = formatPluginVerdictSummary(p);
    stSpan.textContent = isRunning
      ? ((p.status_label || "Synthesizing") + " \u00b7 Ready soon")
      : ((p.status_label || p.plugin_name) + (vs ? (" \u00b7 " + vs) : ""));
    foot.appendChild(stSpan);

    var rightMeta = document.createElement("span");
    rightMeta.className = "agent-item-meta";

    var plugPill = document.createElement("span");
    plugPill.className = "agent-plugin-pill";
    plugPill.textContent = p.plugin_name;
    var badgeTip = pluginPillBadgeTooltip(p);
    if (badgeTip) {
      plugPill.title = badgeTip;
      plugPill.setAttribute("data-plugin-tip", badgeTip);
    }
    rightMeta.appendChild(plugPill);

    var scope = p.visibility || "private";
    var scopeSpan = document.createElement("span");
    scopeSpan.className = "agent-scope-pill";
    scopeSpan.setAttribute("data-scope", scope);
    scopeSpan.textContent = scope;
    rightMeta.appendChild(scopeSpan);

    foot.appendChild(rightMeta);
    li.appendChild(foot);

    var rowActions = document.createElement("div");
    rowActions.className = "agent-pop-actions agent-item-actions";
    var pillLink = document.createElement("a");
    pillLink.className = "agent-lastlook-pill " + (isRunning ? "is-pending" : "is-ready");
    pillLink.setAttribute("data-dock-plugin", pKey);
    pillLink.setAttribute("data-plugin-status", p.status);
    if (p.plugin_id === "lastlook") {
      pillLink.setAttribute("data-dock-lastlook", p.session_id);
      pillLink.setAttribute("data-lastlook-status", p.status);
    }
    pillLink.href = href;
    pillLink.textContent = formatPluginActionPillText(p, false);
    if (rowTip) {
      pillLink.title = rowTip;
      pillLink.setAttribute("data-plugin-tip", rowTip);
    }
    rowActions.appendChild(pillLink);
    li.appendChild(rowActions);
    return li;
  }

  function renderPluginSessionGroup(group, now, opts) {
    var stateTab = (opts && opts.tab) || activeTab;
    var textKeyPrefix = (opts && opts.keyPrefix) || "";
    var onTextExpandToggle = (opts && opts.onTextExpandToggle) || null;
    var isRunningSess = group.runningPlugins.length > 0;
    var hasDone = group.donePlugins.length > 0;
    var sessExpanded = hasDone && isSessionExpanded(group.key, stateTab);

    var flashYellow = false;
    var flashBlue = false;
    for (var ri = 0; ri < group.runningPlugins.length; ri++) {
      var rp = group.runningPlugins[ri];
      var rAnim = ensureAnim("plugin:" + pluginItemKey(rp));
      if (!isPluginQuiet(rp) && rAnim.flashYellowUntil > now && prefs.startFlashEnabled) {
        flashYellow = true;
      }
    }
    for (var di = 0; di < group.donePlugins.length; di++) {
      var dp = group.donePlugins[di];
      var dAnim = ensureAnim("plugin:" + pluginItemKey(dp));
      if (!isPluginQuiet(dp) && isPluginDoneFlashActive(dp, dAnim, now)) {
        flashBlue = true;
      }
    }

    var sessLi = document.createElement("li");
    var sessCls = "agent-session " + (isRunningSess ? "is-running" : "is-done");
    if (sessExpanded) sessCls += " is-expanded";
    if (!isRunningSess && flashBlue) sessCls += " is-flash-blue";
    else if (isRunningSess && flashYellow) sessCls += " is-flash-yellow";
    sessLi.className = sessCls;
    sessLi.setAttribute("data-session-card", group.key);
    sessLi.setAttribute("data-plugin-session-card", group.key);
    sessLi.setAttribute("data-session-expanded", sessExpanded ? "true" : "false");

    var head = document.createElement("div");
    head.className = "agent-session-head";

    var titleSpan = document.createElement("span");
    titleSpan.className = "agent-session-title";
    var sessTooltip = String(group.tooltip || group.title || "").trim();
    if (sessTooltip) titleSpan.setAttribute("data-full-prompt", sessTooltip);
    var sessTitleExpandBtn = createTextExpandButton(titleSpan, "session-title", "session title", onTextExpandToggle);
    configureExpandableText(titleSpan, sessTitleExpandBtn, head, {
      key: textKeyPrefix + "session-title:" + sessionStateKey(group.key, stateTab),
      collapsedText: group.title,
      fullText: sessTooltip || group.title,
      noun: "session title",
      slot: "session-title",
      isCommand: false
    });

    if (hasDone) {
      var toggle = document.createElement("button");
      toggle.type = "button";
      toggle.className = "agent-session-toggle";
      toggle.setAttribute("data-session-toggle", group.key);
      toggle.setAttribute("aria-expanded", sessExpanded ? "true" : "false");
      toggle.appendChild(makeSessionChevronSVG());

      if (!isRunningSess && group.donePlugins.length > 0) {
        var repDone = group.donePlugins[0];
        var headDot = document.createElement("span");
        var repErr = repDone.status === "failed";
        headDot.className = "agent-dot " + (repErr ? "is-error" : (flashBlue ? "is-flash-blue" : "is-done"));
        setDotStyle(headDot, resolvePluginDotColor(repDone), resolvePluginDotProgress(repDone));
        headDot.addEventListener("mouseenter", function () {
          for (var dpi = 0; dpi < group.donePlugins.length; dpi++) {
            var dp = group.donePlugins[dpi];
            if (dp) acknowledgeDotBlink("plugin:" + pluginItemKey(dp));
          }
        });
        toggle.appendChild(headDot);
      }

      toggle.appendChild(titleSpan);

      var countBadge = document.createElement("span");
      countBadge.className = "agent-session-count";
      countBadge.setAttribute("data-session-done-count", String(group.donePlugins.length));
      countBadge.textContent = isRunningSess
        ? (group.donePlugins.length + " done")
        : (group.donePlugins.length === 1 ? "1 plugin" : (group.donePlugins.length + " plugins"));
      toggle.appendChild(countBadge);

      (function (boundKey, boundTab) {
        toggle.addEventListener("click", function () {
          toggleSessionExpandedState(boundKey, boundTab);
        });
      })(group.key, stateTab);
      head.appendChild(toggle);
    } else {
      var lblLink = document.createElement("a");
      lblLink.className = "agent-session-label-link";
      lblLink.href = group.href;
      lblLink.appendChild(makeSessionIconSVG());
      lblLink.appendChild(titleSpan);
      head.appendChild(lblLink);
    }
    head.appendChild(sessTitleExpandBtn);

    var sessActions = document.createElement("div");
    sessActions.className = "agent-pop-actions agent-session-actions";

    if (!isRunningSess && group.donePlugins.length > 0) {
      var rep = group.donePlugins[0];
      var repKey = pluginItemKey(rep);
      var repTip = pluginTooltipForItem(rep);
      var quickLink = document.createElement("a");
      quickLink.className = "agent-lastlook-pill is-ready";
      quickLink.setAttribute("data-dock-plugin", repKey);
      quickLink.setAttribute("data-plugin-status", rep.status);
      if (rep.plugin_id === "lastlook") {
        quickLink.setAttribute("data-dock-lastlook", rep.session_id);
        quickLink.setAttribute("data-lastlook-status", rep.status);
      }
      quickLink.href = safeHref(rep.plugin_url);
      quickLink.textContent = formatPluginActionPillText(rep, true);
      if (repTip) {
        quickLink.title = repTip;
        quickLink.setAttribute("data-plugin-tip", repTip);
      }
      sessActions.appendChild(quickLink);
    }

    var sessLink = document.createElement("a");
    sessLink.className = "agent-open-btn agent-session-link";
    sessLink.href = group.href;
    sessLink.textContent = "Open session \u2192";
    sessActions.appendChild(sessLink);

    sessLi.appendChild(head);
    if (isRunningSess) {
      sessLi.appendChild(sessActions);
    }

    if (!isRunningSess && group.donePlugins.length > 0) {
      var latestDone = group.donePlugins[0];
      var vs = formatPluginVerdictSummary(latestDone);
      var sFoot = document.createElement("div");
      sFoot.className = "agent-session-foot";
      var sStatus = document.createElement("span");
      sStatus.textContent = (latestDone.status_label || latestDone.plugin_name) + (vs ? (" \u00b7 " + vs) : "");
      sFoot.appendChild(sStatus);

      var sMeta = document.createElement("span");
      sMeta.className = "agent-item-meta";

      var seenPlugNames = {};
      for (var pn = 0; pn < group.donePlugins.length; pn++) {
        var dpItem = group.donePlugins[pn];
        if (!dpItem || seenPlugNames[dpItem.plugin_name]) continue;
        seenPlugNames[dpItem.plugin_name] = true;
        var pPill = document.createElement("span");
        pPill.className = "agent-plugin-pill";
        pPill.textContent = dpItem.plugin_name;
        var pBadgeTip = pluginPillBadgeTooltip(dpItem);
        if (pBadgeTip) {
          pPill.title = pBadgeTip;
          pPill.setAttribute("data-plugin-tip", pBadgeTip);
        }
        sMeta.appendChild(pPill);
      }

      var sScope = latestDone.visibility || "private";
      var sScopeSpan = document.createElement("span");
      sScopeSpan.className = "agent-scope-pill";
      sScopeSpan.setAttribute("data-scope", sScope);
      sScopeSpan.textContent = sScope;
      sMeta.appendChild(sScopeSpan);

      sFoot.appendChild(sMeta);
      sessLi.appendChild(sFoot);
    }

    if (sessActions && !isRunningSess) {
      sessLi.appendChild(sessActions);
    }

    if (isRunningSess) {
      var runUl = document.createElement("ul");
      runUl.className = "agent-session-runs";
      runUl.setAttribute("data-session-running-list", group.key);
      for (var rIdx = 0; rIdx < group.runningPlugins.length; rIdx++) {
        runUl.appendChild(renderPluginRow(group.runningPlugins[rIdx], true, now));
      }
      sessLi.appendChild(runUl);
    }

    if (hasDone && sessExpanded) {
      var doneWrap = document.createElement("div");
      doneWrap.className = "agent-session-done-wrap";
      doneWrap.setAttribute("data-session-done-wrap", group.key);
      if (isRunningSess) {
        var subhead = document.createElement("div");
        subhead.className = "agent-session-subhead";
        subhead.textContent = "Completed plugins (" + group.donePlugins.length + ")";
        doneWrap.appendChild(subhead);
      }
      var doneUl = document.createElement("ul");
      doneUl.className = "agent-session-runs agent-session-done-list";
      doneUl.setAttribute("data-session-done-list", group.key);
      for (var dIdx = 0; dIdx < group.donePlugins.length; dIdx++) {
        doneUl.appendChild(renderPluginRow(group.donePlugins[dIdx], false, now));
      }
      doneWrap.appendChild(doneUl);
      sessLi.appendChild(doneWrap);
    }

    return sessLi;
  }

  function renderPanel(now) {
    var liveRunning = [];
    var bgRunning = [];
    var mutedRunning = [];
    if (previewAgent && previewAgent.running) liveRunning.push(previewAgent);
    for (var i = 0; i < runningOrder.length; i++) {
      var rObj = agentsByID[runningOrder[i]];
      if (!rObj) continue;
      var rTab = agentTabFor(rObj);
      if (rTab === "muted") mutedRunning.push(rObj);
      else if (rTab === "background") bgRunning.push(rObj);
      else liveRunning.push(rObj);
    }

    var liveDone = [];
    var bgDone = [];
    var mutedDone = [];
    if (previewAgent && previewAgent.finalized) liveDone.push(previewAgent);
    for (var j = 0; j < doneOrder.length; j++) {
      var dObj = doneByID[doneOrder[j]];
      if (!dObj) continue;
      var dTab = agentTabFor(dObj);
      if (dTab === "muted") mutedDone.push(dObj);
      else if (dTab === "background") bgDone.push(dObj);
      else liveDone.push(dObj);
    }

    var pluginsRunning = [];
    var mutedPluginsRunning = [];
    for (var pi = 0; pi < pluginsRunningOrder.length; pi++) {
      var rpObj = pluginsRunningByID[pluginsRunningOrder[pi]];
      if (!rpObj) continue;
      if (pluginTabFor(rpObj) === "muted") mutedPluginsRunning.push(rpObj);
      else pluginsRunning.push(rpObj);
    }

    var pluginsDone = [];
    var mutedPluginsDone = [];
    for (var dpi = 0; dpi < pluginsDoneOrder.length; dpi++) {
      var dpObj = pluginsDoneByID[pluginsDoneOrder[dpi]];
      if (!dpObj) continue;
      if (pluginTabFor(dpObj) === "muted") mutedPluginsDone.push(dpObj);
      else pluginsDone.push(dpObj);
    }

    var mutedTotal = mutedRunning.length + mutedDone.length + mutedPluginsRunning.length + mutedPluginsDone.length;
    var showMutedTab = !notifySquads || !notifyTeams || mutedTotal > 0;
    if (dockTabs) {
      dockTabs.hidden = false;
      if (!showMutedTab && activeTab === "muted") activeTab = "live";
      if (tabLiveCount) tabLiveCount.textContent = String(liveRunning.length);
      if (tabBgCount) tabBgCount.textContent = String(bgRunning.length);
      if (tabPluginsCount) tabPluginsCount.textContent = String(pluginsRunning.length);
      if (tabMutedCount) tabMutedCount.textContent = String(mutedRunning.length + mutedPluginsRunning.length);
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

    var allByID = buildAllKnownAgentsMap();
    var allRunningSessionKeys = buildRunningSessionKeys(allByID);
    var runningGroups = [];
    var doneGroups = [];
    var runningPluginGroups = [];
    var donePluginGroups = [];
    var liveGrouped = null;

    if (activeTab === "plugins") {
      var pGrouped = groupPluginsIntoSessions(pluginsRunning, pluginsDone, allByID);
      runningPluginGroups = pGrouped.runningGroups;
      donePluginGroups = pGrouped.doneGroups;
    } else if (activeTab === "muted") {
      var mGrouped = groupTabRunsIntoSessions(mutedRunning, mutedDone, allByID, allRunningSessionKeys);
      runningGroups = mGrouped.runningGroups;
      doneGroups = mGrouped.doneGroups;
      var mpGrouped = groupPluginsIntoSessions(mutedPluginsRunning, mutedPluginsDone, allByID);
      runningPluginGroups = mpGrouped.runningGroups;
      donePluginGroups = mpGrouped.doneGroups;
    } else {
      var shownRunning = activeTab === "background" ? bgRunning : liveRunning;
      var shownDone = activeTab === "background" ? bgDone : liveDone;
      var grouped = groupTabRunsIntoSessions(shownRunning, shownDone, allByID, allRunningSessionKeys);
      runningGroups = grouped.runningGroups;
      doneGroups = grouped.doneGroups;
      if (activeTab === "live") liveGrouped = grouped;
    }

    if (!liveGrouped) {
      liveGrouped = groupTabRunsIntoSessions(liveRunning, liveDone, allByID, allRunningSessionKeys);
    }
    var liveDoneSessionCount = liveGrouped.doneGroups.length;

    var waitingLiveCount = 0;
    for (var wi = 0; wi < liveRunning.length; wi++) {
      if (isAgentWaitingForUser(liveRunning[wi])) waitingLiveCount++;
    }
    var countParts = [];
    if (liveRunning.length > 0) {
      var activeExecCount = liveRunning.length - waitingLiveCount;
      if (activeExecCount > 0) countParts.push(activeExecCount + " running");
      if (waitingLiveCount > 0) countParts.push(waitingLiveCount + " waiting");
    }
    if (bgRunning.length > 0) countParts.push(bgRunning.length + " bg");
    if (pluginsRunning.length > 0) countParts.push(pluginsRunning.length + (pluginsRunning.length === 1 ? " plugin" : " plugins"));
    if (liveDoneSessionCount > 0) countParts.push(liveDoneSessionCount + " done");
    if (mutedTotal > 0) countParts.push(mutedTotal + " muted");
    panelCounts.textContent = countParts.join(" \u00b7 ");

    var prevPanelTop = panelBody ? panelBody.scrollTop : 0;
    var typingInRunningFU = !forceFollowUpRender && isFocusedInFollowUp(runningList);
    if (!typingInRunningFU) {
      var runningFrag = document.createDocumentFragment();
      if (runningGroups.length + runningPluginGroups.length > 0) {
        for (var r = 0; r < runningGroups.length; r++) {
          runningFrag.appendChild(renderSessionGroup(runningGroups[r], now));
        }
        for (var rp = 0; rp < runningPluginGroups.length; rp++) {
          runningFrag.appendChild(renderPluginSessionGroup(runningPluginGroups[rp], now));
        }
        runningSection.hidden = false;
      } else {
        runningSection.hidden = true;
      }
      if (typeof runningList.replaceChildren === "function") runningList.replaceChildren(runningFrag);
      else { runningList.textContent = ""; runningList.appendChild(runningFrag); }
    }

    var typingInDoneFU = !forceFollowUpRender && isFocusedInFollowUp(doneList);
    if (!typingInDoneFU) {
      var doneFrag = document.createDocumentFragment();
      if (doneGroups.length + donePluginGroups.length > 0) {
        for (var d = 0; d < doneGroups.length; d++) {
          doneFrag.appendChild(renderSessionGroup(doneGroups[d], now));
        }
        for (var dp = 0; dp < donePluginGroups.length; dp++) {
          doneFrag.appendChild(renderPluginSessionGroup(donePluginGroups[dp], now));
        }
        doneSection.hidden = false;
        clearDoneBtn.hidden = false;
      } else {
        doneSection.hidden = true;
        clearDoneBtn.hidden = true;
      }
      if (typeof doneList.replaceChildren === "function") doneList.replaceChildren(doneFrag);
      else { doneList.textContent = ""; doneList.appendChild(doneFrag); }
    }
    if (panelBody && prevPanelTop > 0) panelBody.scrollTop = prevPanelTop;

    var activePanelUQs = getActiveUserQuestions();
    if (questionsSection && questionsList) {
      var activeElInQ = document.activeElement;
      var typingInQuestions = activeElInQ && questionsSection.contains(activeElInQ) && activeElInQ.tagName === "INPUT";
      if (activePanelUQs.length > 0 && activeTab === "live") {
        if (questionsCount) questionsCount.textContent = String(activePanelUQs.length);
        if (!typingInQuestions) {
          var qFrag = document.createDocumentFragment();
          for (var uqp = 0; uqp < activePanelUQs.length; uqp++) {
            qFrag.appendChild(renderUserQuestionCard(activePanelUQs[uqp], { context: "panel" }));
          }
          if (typeof questionsList.replaceChildren === "function") questionsList.replaceChildren(qFrag);
          else { questionsList.textContent = ""; questionsList.appendChild(qFrag); }
        }
        questionsSection.hidden = false;
      } else {
        questionsSection.hidden = true;
        if (!typingInQuestions) questionsList.textContent = "";
      }
    }

    var hasVisibleItems = (runningGroups.length + doneGroups.length + runningPluginGroups.length + donePluginGroups.length + (activeTab === "live" ? activePanelUQs.length : 0)) > 0;
    var showPluginsUpsell = (activeTab === "plugins" && isLocalPluginsUpsell() && !hasVisibleItems);
    if (pluginsUpsellEl) {
      pluginsUpsellEl.hidden = !showPluginsUpsell;
    }
    if (activeTab === "muted") {
      emptyEl.textContent = "No muted squad or team runs right now.";
    } else if (activeTab === "background") {
      emptyEl.textContent = "No background agents right now. Subagents and background tasks appear here.";
    } else if (activeTab === "plugins") {
      emptyEl.textContent = (window.__step23CloudNav && window.__step23CloudNav.pluginsEmptyText) || "No plugin activity right now.";
    } else {
      emptyEl.textContent = "No active agents right now. New runs flash here in real time.";
    }
    emptyEl.hidden = hasVisibleItems || showPluginsUpsell;
    if (!panel.hidden) {
      syncExpandButtons(panel);
    }
  }

  if (railQuota) {
    railQuota.addEventListener("click", function () {
      setExpanded(true);
    });
  }

  function renderQuota(now) {
    var q = currentQuota;
    if (!q || typeof q !== "object") {
      if (dockQuota) dockQuota.hidden = true;
      if (quotaBanner) quotaBanner.hidden = true;
      if (railQuota) railQuota.hidden = true;
      return;
    }
    var planName = q.plan_name || "Free";
    var used = Number(q.monthly_runs) || 0;
    var limit = Number(q.monthly_limit) || 0;
    var pct = Number(q.monthly_pct) || 0;
    if (pct < 0) pct = 0;
    if (pct > 100) pct = 100;
    var upgradeHref = safeHref(q.upgrade_url || (window.__step23CloudNav && window.__step23CloudNav.billingUrl) || "/app/runs");
    var isFree = (q.plan_id || "free") === "free";
    var limitReached = !!q.limit_reached;
    var nearLimit = !limitReached && !!q.near_limit;
    var state = limit === 0 ? "unlimited" : (limitReached ? "limit" : (nearLimit ? "warn" : "ok"));

    if (dockQuota) {
      dockQuota.hidden = false;
      dockQuota.setAttribute("data-quota-state", state);
      if (quotaPlan) quotaPlan.textContent = planName;
      if (quotaNums) {
        if (limit === 0) {
          quotaNums.textContent = used + (used === 1 ? " run" : " runs") + " \u00b7 unlimited";
        } else if (limitReached) {
          quotaNums.textContent = used + " / " + limit + " runs \u00b7 Full";
        } else if (nearLimit) {
          var rem = Math.max(0, limit - used);
          quotaNums.textContent = used + " / " + limit + " \u00b7 " + rem + " left";
        } else {
          quotaNums.textContent = used + " / " + limit + " runs";
        }
      }
      if (quotaLink) {
        quotaLink.href = upgradeHref;
        quotaLink.textContent = (isFree || limitReached || nearLimit) ? "Upgrade \u2192" : "Manage";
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
          quotaBannerTitle.textContent = q.blocked_label ? ("Paused: " + q.blocked_label) : "Monthly run limit reached";
        }
        if (quotaBannerDetail) {
          quotaBannerDetail.textContent = used + " / " + limit + " monthly runs used on " + planName + ". New runs are paused.";
        }
        if (quotaBannerCTA) {
          quotaBannerCTA.href = upgradeHref;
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
        var remCount = Math.max(0, limit - used);
        railQuota.textContent = limitReached ? "!" : (remCount <= 9 ? String(remCount) : "!");
        railQuota.title = limitReached
          ? (planName + " limit reached (" + used + " / " + limit + " runs) \u2014 click to view or upgrade")
          : (planName + " quota: " + used + " / " + limit + " runs (" + remCount + " left)");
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
    var now = Date.now();
    renderRail(now);
    syncOpenFlashPopDot(now);
    renderPanel(now);
    renderQuota(now);
    if (!dotPopover.hidden && activeHoverRunID) {
      var hovered = lookupAgent(activeHoverRunID);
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

  // 1-second ticker for smooth live elapsed time & retiring completed 3-blink blue rail dots (active tab only).
  setInterval(function () {
    if (!isBrowserTabActive()) return;
    var now = Date.now();
    var needsRailRefresh = false;
    if (quotaPulseUntil > 0 && quotaPulseUntil <= now) {
      quotaPulseUntil = 0;
      needsRailRefresh = true;
    }
    for (var errKey in sessionActionErrors) {
      if (!Object.prototype.hasOwnProperty.call(sessionActionErrors, errKey)) continue;
      var errObj = sessionActionErrors[errKey];
      if (!errObj || errObj.until <= now) {
        delete sessionActionErrors[errKey];
        needsRailRefresh = true;
      }
    }
    for (var uqErrKey in userQuestionErrors) {
      if (!Object.prototype.hasOwnProperty.call(userQuestionErrors, uqErrKey)) continue;
      var uqErrObj = userQuestionErrors[uqErrKey];
      if (!uqErrObj || uqErrObj.until <= now) {
        delete userQuestionErrors[uqErrKey];
        needsRailRefresh = true;
      }
    }
    for (var uqOptKey in optimisticResolvedQuestions) {
      if (!Object.prototype.hasOwnProperty.call(optimisticResolvedQuestions, uqOptKey)) continue;
      var uqOptObj = optimisticResolvedQuestions[uqOptKey];
      if (!uqOptObj || uqOptObj.until <= now) delete optimisticResolvedQuestions[uqOptKey];
    }
    for (var uqAnsKey in answeredUserQuestionIDs) {
      if (!Object.prototype.hasOwnProperty.call(answeredUserQuestionIDs, uqAnsKey)) continue;
      var uqAnsObj = answeredUserQuestionIDs[uqAnsKey];
      if (!uqAnsObj || uqAnsObj.until <= now) delete answeredUserQuestionIDs[uqAnsKey];
    }
    for (var uqHoKey in handedOffQuestionRuns) {
      if (!Object.prototype.hasOwnProperty.call(handedOffQuestionRuns, uqHoKey)) continue;
      if (handedOffQuestionRuns[uqHoKey] <= now) delete handedOffQuestionRuns[uqHoKey];
    }
    for (var qi = 0; qi < userQuestions.length; qi++) {
      var uqItem = userQuestions[qi];
      if (!uqItem || !uqItem.id || uqItem.status !== "pending") continue;
      if (!clientExpiredUserQuestionIDs[uqItem.id] && isUserQuestionExpired(uqItem, now)) {
        clientExpiredUserQuestionIDs[uqItem.id] = true;
        var uqAnswered = !!(answeredUserQuestionIDs[uqItem.id] && answeredUserQuestionIDs[uqItem.id].until > now);
        if (!uqAnswered) markQuestionRunHandedOff(uqItem, now);
        needsRailRefresh = true;
      }
    }
    for (var id in animByID) {
      if (!Object.prototype.hasOwnProperty.call(animByID, id)) continue;
      var an = animByID[id];
      if (an.pendingStartPopUntil > 0 && an.pendingStartPopUntil <= now) {
        an.pendingStartPopUntil = 0;
        var pendingAgent = agentsByID[id];
        if (pendingAgent && pendingAgent.running && !isAgentQuiet(pendingAgent) && canShowStartPopupForAgent(pendingAgent)) {
          showFlashPop(pendingAgent, "start", pendingAgent.latest_shot || null);
        }
      }
      if ((an.flashYellowUntil > 0 && an.flashYellowUntil <= now) ||
          (an.flashBlueUntil > 0 && an.flashBlueUntil <= now) ||
          (an.railDoneUntil > 0 && an.railDoneUntil <= now) ||
          (an.shotBlinkUntil > 0 && an.shotBlinkUntil <= now)) {
        if (an.flashYellowUntil <= now) an.flashYellowUntil = 0;
        if (an.flashBlueUntil <= now) an.flashBlueUntil = 0;
        if (an.railDoneUntil <= now) an.railDoneUntil = 0;
        if (an.shotBlinkUntil <= now) an.shotBlinkUntil = 0;
        needsRailRefresh = true;
      }
    }
    if (needsRailRefresh) {
      renderAll();
      syncOpenUserQuestionShotPop();
      return;
    }
    if (runningOrder.length > 0) {
      for (var i = 0; i < runningOrder.length; i++) {
        var rID = runningOrder[i];
        var ra = agentsByID[rID];
        if (!ra) continue;
        var safeSel = rID.replace(/"/g, "");
        var rAnim = ensureAnim(rID);
        var tickPct = computeLiveProgressPct(ra, rAnim, now);
        var tickDotColor = resolveAgentDotColor(ra, rAnim, now, tickPct);
        var rDotEl = railDots.querySelector('[data-run-id="' + safeSel + '"] .agent-dot');
        if (rDotEl) setDotStyle(rDotEl, tickDotColor, tickPct);
        var tickAgentRowInContainer = function (root) {
          if (!root) return;
          var rowDotEl = root.querySelector('[data-agent-row="' + safeSel + '"] .agent-dot');
          if (rowDotEl) setDotStyle(rowDotEl, tickDotColor, tickPct);
          if (ra.live_start_ms > 0) {
            var el = root.querySelector('[data-agent-dur="' + safeSel + '"]');
            if (el) el.textContent = formatLiveDuration(Math.max(ra.duration_ms || 0, now - ra.live_start_ms), true);
          }
          var tickRound = Math.round(tickPct);
          var fillEl = root.querySelector('[data-agent-bar-fill="' + safeSel + '"]');
          if (fillEl) {
            fillEl.style.width = tickPct.toFixed(1) + "%";
            fillEl.style.setProperty("--bar-color", tickDotColor);
          }
          var trackEl = root.querySelector('[data-agent-bar-track="' + safeSel + '"]');
          if (trackEl) trackEl.setAttribute("aria-valuenow", String(tickRound));
          var pctEl = root.querySelector('[data-agent-pct="' + safeSel + '"]');
          if (pctEl) pctEl.textContent = String(tickRound) + "%";
          var lblEl = root.querySelector('[data-agent-prog-label="' + safeSel + '"]');
          if (lblEl) lblEl.textContent = formatLiveProgressLabel(ra, now);
        };
        if (expanded) tickAgentRowInContainer(panel);
        if (!dotPopover.hidden) tickAgentRowInContainer(dotPopover);
      }
    }
    syncOpenFlashPopDot(now);
    if (flashQuestionID && shotPop && !shotPop.hidden && shotPop.getAttribute("data-flash-kind") === "user_question") {
      syncOpenUserQuestionShotPop();
    }
  }, 450);

  onStreamStateChange = function (state) {
    if (state === "reconnecting") livePip.setAttribute("data-state", "reconnecting");
    else livePip.removeAttribute("data-state");
  };

  var overlayEnabled = isOverlayEnabled();
  var unsubDock = null;

  function syncSettingsControl() {
    var chk = document.getElementById("web-overlay-toggle");
    var stateTxt = document.getElementById("web-overlay-status");
    if (chk) chk.checked = overlayEnabled;
    if (stateTxt) stateTxt.textContent = overlayEnabled ? "Enabled on web pages" : "Turned off (re-enable anytime)";
  }

  function setOverlayEnabled(next) {
    overlayEnabled = !!next;
    try {
      if (overlayEnabled) localStorage.removeItem(STORAGE_OVERLAY_OFF);
      else localStorage.setItem(STORAGE_OVERLAY_OFF, "1");
    } catch (e) {}
    dock.hidden = !overlayEnabled;
    if (!overlayEnabled) {
      hidePromptTooltip(true);
      hideDotPopover(true);
      hideShotPop();
      if (unsubDock) {
        unsubDock();
        unsubDock = null;
      }
    } else if (!unsubDock && window.__step23Live) {
      unsubDock = window.__step23Live.subscribe(applyPayload);
    }
    syncSettingsControl();
  }

  if (disableBtn) {
    disableBtn.addEventListener("click", function () {
      setOverlayEnabled(false);
    });
  }

  var uiSaveTimer = null;
  var localPreviewTimer = null;
  var localLaunchCSRF = "";
  var openFollowUpKeys = Object.create(null);
  var followUpDrafts = Object.create(null);
  var followUpPending = Object.create(null);
  var followUpStatus = Object.create(null);
  var forceFollowUpRender = false;

  function isFocusedInFollowUp(root) {
    if (!root) return false;
    var ae = document.activeElement;
    return !!(ae && root.contains(ae) && ae.classList && ae.classList.contains("fu-input"));
  }

  function buildFollowUpLaunchHref(fu, draftText) {
    var base = (fu && fu.launch_href) ? String(fu.launch_href) : "/app/launch";
    var text = String(draftText || "").trim();
    if (text) {
      var sep = base.indexOf("?") >= 0 ? "&" : "?";
      base += sep + "prompt=" + encodeURIComponent(text);
    }
    return safeHref(base);
  }

  function rerenderFollowUpUI(focusKey) {
    forceFollowUpRender = true;
    try {
      renderAll(true);
    } finally {
      forceFollowUpRender = false;
    }
    if (focusKey) {
      var selectorKey = String(focusKey).replace(/\\/g, "\\\\").replace(/"/g, '\\"');
      var inputs = document.querySelectorAll('.fu-input[data-followup-input="' + selectorKey + '"]');
      for (var i = 0; i < inputs.length; i++) {
        var inp = inputs[i];
        if (inp && inp.offsetParent !== null) {
          try {
            inp.focus();
            var len = inp.value.length;
            inp.setSelectionRange(len, len);
          } catch (e) {}
          break;
        }
      }
    }
  }

  function toggleFollowUpComposer(key, fu) {
    if (!key) return;
    if (openFollowUpKeys[key]) {
      delete openFollowUpKeys[key];
      rerenderFollowUpUI("");
      return;
    }
    openFollowUpKeys[key] = true;
    var st = followUpStatus[key];
    if (st && st.until && st.until <= Date.now()) {
      delete followUpStatus[key];
    }
    rerenderFollowUpUI(key);
  }

  function submitWebFollowUp(key, fu) {
    if (!key || !fu || followUpPending[key]) return;
    var prompt = String(followUpDrafts[key] || "").trim();
    if (!prompt) {
      followUpStatus[key] = { kind: "err", text: "Write a follow-up prompt first.", until: Date.now() + 5000 };
      rerenderFollowUpUI(key);
      return;
    }
    followUpPending[key] = true;
    delete followUpStatus[key];
    rerenderFollowUpUI("");

    var body = {
      prompt: prompt,
      hostname: String(fu.hostname || "").trim(),
      harness: String(fu.harness || "").trim(),
      workspace: String(fu.workspace || "").trim(),
      auto_resolve_target: true,
      prefer_sidecar: fu.transport === "sidecar"
    };
    var sid = String(fu.session_id || "").trim();
    var rid = String(fu.run_id || "").trim();
    if (sid && sid.indexOf("run:") !== 0) {
      body.context_sessions = [sid];
    } else if (rid) {
      body.context_runs = [rid];
    }

    var headers = { "Content-Type": "application/json", "Accept": "application/json" };
    var csrf = readPageLaunchCSRF();
    if (csrf) headers["X-Step23-CSRF"] = csrf;

    fetch("/app/launch", {
      method: "POST",
      headers: headers,
      credentials: "same-origin",
      body: JSON.stringify(body)
    }).then(function (resp) {
      return resp.json().catch(function () { return {}; }).then(function (data) {
        return { ok: resp.ok, status: resp.status, data: data };
      });
    }).then(function (res) {
      delete followUpPending[key];
      if (res.ok) {
        delete followUpDrafts[key];
        var launchObj = res.data && res.data.launch ? res.data.launch : null;
        var isSidecar = launchObj ? (launchObj.mode === "sidecar") : (fu.transport === "sidecar");
        followUpStatus[key] = {
          kind: "ok",
          text: isSidecar ? "Sent to Antigravity App \u2713" : "Launched follow-up \u2713",
          until: Date.now() + 2600
        };
        rerenderFollowUpUI("");
        if (window.__step23Live && typeof window.__step23Live.refresh === "function") {
          window.__step23Live.refresh();
        }
        setTimeout(function () {
          if (!followUpPending[key] && !String(followUpDrafts[key] || "").trim()) {
            delete openFollowUpKeys[key];
            delete followUpStatus[key];
            rerenderFollowUpUI("");
          }
        }, 2400);
        return;
      }
      var errMsg = (res.data && (res.data.error || res.data.message)) || ("Could not send follow-up (HTTP " + res.status + ")");
      followUpStatus[key] = { kind: "err", text: errMsg, until: Date.now() + 12000 };
      rerenderFollowUpUI(key);
    }).catch(function () {
      delete followUpPending[key];
      followUpStatus[key] = { kind: "err", text: "Network error sending follow-up.", until: Date.now() + 12000 };
      rerenderFollowUpUI(key);
    });
  }

  function createFollowUpToggleButton(key, fu) {
    if (!key || !fu || !fu.available) return null;
    var isOpen = !!openFollowUpKeys[key];
    var btn = document.createElement("button");
    btn.type = "button";
    btn.className = "agent-followup-btn" + (isOpen ? " is-open" : "");
    btn.setAttribute("data-followup-toggle", "1");
    btn.setAttribute("data-followup-key", key);
    btn.setAttribute("aria-expanded", isOpen ? "true" : "false");
    btn.title = fu.badge ? ("Follow up \u00b7 " + fu.badge) : "Send a follow-up prompt";
    btn.textContent = "Follow up";
    btn.addEventListener("click", function (ev) {
      ev.preventDefault();
      ev.stopPropagation();
      toggleFollowUpComposer(key, fu);
    });
    return btn;
  }

  function renderFollowUpComposer(key, fu) {
    if (!key || !fu || !fu.available || !openFollowUpKeys[key]) return null;
    var wrap = document.createElement("div");
    wrap.className = "fu-composer";
    wrap.setAttribute("data-followup-composer", key);
    wrap.addEventListener("click", function (ev) { ev.stopPropagation(); });
    wrap.addEventListener("pointerdown", function (ev) { ev.stopPropagation(); });

    var head = document.createElement("div");
    head.className = "fu-head";

    var badge = document.createElement("span");
    var isOfflineSidecar = fu.transport === "sidecar" && fu.sidecar_online === false && !!fu.sidecar_setup_hint;
    var badgeCls = isOfflineSidecar ? "is-offline" : (fu.transport === "sidecar" ? "is-sidecar" : (fu.native_resume ? "is-native" : "is-mcp"));
    badge.className = "fu-badge " + badgeCls;
    badge.textContent = fu.badge || "Follow up";
    if (fu.hint) badge.title = fu.hint;
    head.appendChild(badge);

    var headActions = document.createElement("div");
    headActions.className = "fu-head-actions";

    var launchLink = document.createElement("a");
    launchLink.className = "fu-launch-link";
    launchLink.href = buildFollowUpLaunchHref(fu, followUpDrafts[key] || "");
    launchLink.textContent = "Launch \u2197";
    launchLink.title = "Customize harness, model, or workspace in Launch";
    headActions.appendChild(launchLink);

    var closeBtn = document.createElement("button");
    closeBtn.type = "button";
    closeBtn.className = "fu-close-btn";
    closeBtn.setAttribute("aria-label", "Close follow-up prompt");
    closeBtn.textContent = "\u00d7";
    closeBtn.addEventListener("click", function (ev) {
      ev.preventDefault();
      ev.stopPropagation();
      delete openFollowUpKeys[key];
      rerenderFollowUpUI("");
    });
    headActions.appendChild(closeBtn);

    head.appendChild(headActions);
    wrap.appendChild(head);

    if (!fu.sidecar_online && (fu.sidecar_setup_cmd || fu.sidecar_setup_hint)) {
      var scNote = document.createElement("div");
      scNote.className = "fu-sidecar-note" + (isOfflineSidecar ? " is-warn" : "");
      if (fu.sidecar_installed && fu.sidecar_enabled) {
        scNote.textContent = "Sidecar installed but offline \u2014 restart Antigravity App for native delivery.";
      } else if (fu.sidecar_setup_cmd) {
        scNote.appendChild(document.createTextNode("Native Antigravity App delivery: run "));
        var scCode = document.createElement("code");
        scCode.textContent = fu.sidecar_setup_cmd;
        scNote.appendChild(scCode);
        scNote.appendChild(document.createTextNode(" & restart Antigravity App."));
      } else {
        scNote.textContent = fu.sidecar_setup_hint;
      }
      wrap.appendChild(scNote);
    }

    var isBusy = !!followUpPending[key];
    var ta = document.createElement("textarea");
    ta.className = "fu-input";
    ta.rows = 2;
    ta.setAttribute("data-followup-input", key);
    ta.setAttribute("aria-label", "Follow-up prompt");
    ta.placeholder = fu.transport === "sidecar"
      ? "Follow up in Antigravity App\u2026"
      : "Write a follow-up prompt\u2026";
    ta.value = followUpDrafts[key] || "";
    ta.disabled = isBusy;
    ta.addEventListener("input", function () {
      followUpDrafts[key] = ta.value;
      launchLink.href = buildFollowUpLaunchHref(fu, ta.value);
      ta.style.height = "auto";
      ta.style.height = Math.min(140, Math.max(48, ta.scrollHeight)) + "px";
    });
    ta.addEventListener("keydown", function (ev) {
      ev.stopPropagation();
      if (ev.key === "Escape") {
        ev.preventDefault();
        delete openFollowUpKeys[key];
        rerenderFollowUpUI("");
        return;
      }
      if (ev.key === "Enter" && (ev.metaKey || ev.ctrlKey)) {
        ev.preventDefault();
        submitWebFollowUp(key, fu);
      }
    });
    wrap.appendChild(ta);

    var foot = document.createElement("div");
    foot.className = "fu-foot";

    var st = followUpStatus[key];
    var statusEl = document.createElement("span");
    if (st && (!st.until || st.until > Date.now())) {
      statusEl.className = "fu-status " + (st.kind === "ok" ? "is-ok" : "is-err");
      statusEl.textContent = st.text;
    } else {
      statusEl.className = "fu-hint";
      statusEl.textContent = "\u2318/Ctrl+Enter to send";
    }
    foot.appendChild(statusEl);

    var sendBtn = document.createElement("button");
    sendBtn.type = "button";
    sendBtn.className = "fu-send-btn";
    sendBtn.disabled = isBusy;
    sendBtn.textContent = isBusy ? "Sending\u2026" : "Send";
    sendBtn.addEventListener("click", function (ev) {
      ev.preventDefault();
      ev.stopPropagation();
      submitWebFollowUp(key, fu);
    });
    foot.appendChild(sendBtn);

    wrap.appendChild(foot);
    return wrap;
  }

  function readPageLaunchCSRF() {
    if (localLaunchCSRF) return localLaunchCSRF;
    var meta = document.querySelector('meta[name="step23-launch-csrf"]');
    if (meta) {
      var val = String(meta.getAttribute("content") || "").trim();
      if (val) return val;
    }
    var hdr = document.querySelector("[data-launch-csrf]");
    if (hdr) {
      var hVal = String(hdr.getAttribute("data-launch-csrf") || "").trim();
      if (hVal) return hVal;
    }
    return "";
  }

  function syncCommitAutoLaunchCheckboxes() {
    var on = prefs.autoLaunchCommitActions === true;
    var boxes = document.querySelectorAll("[data-commit-auto-launch]");
    for (var i = 0; i < boxes.length; i++) {
      boxes[i].checked = on;
    }
  }

  function createCommitReadyDropdown(actions, compact) {
    if (!actions || !actions.ready || !Array.isArray(actions.options) || actions.options.length === 0) {
      return null;
    }
    var det = document.createElement("details");
    det.className = "commit-ready-menu" + (compact ? " is-compact" : "");
    det.setAttribute("data-commit-ready-menu", "");
    if (actions.session_id) det.setAttribute("data-session-id", actions.session_id);
    if (actions.run_id) det.setAttribute("data-run-id", actions.run_id);
    if (actions.hostname) det.setAttribute("data-hostname", actions.hostname);
    if (actions.harness) det.setAttribute("data-harness", actions.harness);
    if (actions.workspace) det.setAttribute("data-workspace", actions.workspace);
    if (actions.branch) det.setAttribute("data-branch", actions.branch);

    var sum = document.createElement("summary");
    sum.className = compact ? "agent-commit-btn commit-ready-trigger" : "ghost btn btn-xs commit-ready-trigger";
    sum.title = actions.branch ? ("Commit ready on " + actions.branch) : "Commit ready for push, PR, or merge";
    sum.innerHTML = '<svg class="commit-ready-icon" viewBox="0 0 16 16" aria-hidden="true"><circle cx="8" cy="8" r="3" fill="none" stroke="currentColor" stroke-width="1.6"/><path d="M1.5 8h3.5M11 8h3.5" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round"/></svg><span class="commit-ready-label">Commit ready</span><span class="commit-ready-caret" aria-hidden="true">\u25be</span>';
    det.appendChild(sum);

    var pop = document.createElement("div");
    pop.className = "commit-ready-pop";
    pop.setAttribute("role", "menu");
    for (var i = 0; i < actions.options.length; i++) {
      var opt = actions.options[i];
      if (!opt || !opt.href) continue;
      var a = document.createElement("a");
      a.className = "commit-ready-opt";
      a.setAttribute("role", "menuitem");
      a.setAttribute("data-commit-action", opt.id || "");
      a.href = safeHref(opt.href);
      a.textContent = opt.label || opt.id;
      pop.appendChild(a);
    }
    var sep = document.createElement("div");
    sep.className = "commit-ready-sep";
    pop.appendChild(sep);

    var foot = document.createElement("label");
    foot.className = "commit-ready-auto";
    foot.title = "Immediately launch this action in the background instead of opening /app/launch";
    var chk = document.createElement("input");
    chk.type = "checkbox";
    chk.setAttribute("data-commit-auto-launch", "");
    chk.checked = prefs.autoLaunchCommitActions === true;
    var span = document.createElement("span");
    span.textContent = "Auto-launch without opening UI";
    foot.appendChild(chk);
    foot.appendChild(span);
    pop.appendChild(foot);

    det.appendChild(pop);
    return det;
  }

  function triggerQuickLaunchCommitAction(menuEl, linkEl, preset) {
    if (!menuEl || !preset) return;
    var fallbackHref = (linkEl && linkEl.getAttribute("href")) || "";
    var labelEl = menuEl.querySelector(".commit-ready-label");
    var origLabel = (labelEl && labelEl.getAttribute("data-orig-label")) || (labelEl ? labelEl.textContent : "Commit ready");
    if (labelEl && !labelEl.getAttribute("data-orig-label")) {
      labelEl.setAttribute("data-orig-label", origLabel);
    }
    menuEl.open = false;
    menuEl.classList.add("is-launching");
    if (labelEl) labelEl.textContent = "Launching\u2026";

    var sid = String(menuEl.getAttribute("data-session-id") || "").trim();
    var rid = String(menuEl.getAttribute("data-run-id") || "").trim();
    var body = {
      preset: preset,
      branch: String(menuEl.getAttribute("data-branch") || "").trim(),
      hostname: String(menuEl.getAttribute("data-hostname") || "").trim(),
      harness: String(menuEl.getAttribute("data-harness") || "").trim(),
      workspace: String(menuEl.getAttribute("data-workspace") || "").trim(),
      auto_resolve_target: true
    };
    if (sid && sid.indexOf("run:") !== 0) {
      body.context_sessions = [sid];
    } else if (rid) {
      body.context_runs = [rid];
    }

    var headers = { "Content-Type": "application/json", "Accept": "application/json" };
    var csrf = readPageLaunchCSRF();
    if (csrf) headers["X-Step23-CSRF"] = csrf;

    fetch("/app/launch", {
      method: "POST",
      headers: headers,
      credentials: "same-origin",
      body: JSON.stringify(body)
    }).then(function (resp) {
      return resp.json().catch(function () { return {}; }).then(function (data) {
        return { ok: resp.ok, status: resp.status, data: data };
      });
    }).then(function (res) {
      menuEl.classList.remove("is-launching");
      if (res.ok) {
        menuEl.classList.add("is-launched");
        if (labelEl) labelEl.textContent = "Launched \u2713";
        setTimeout(function () {
          menuEl.classList.remove("is-launched");
          if (labelEl) labelEl.textContent = origLabel;
        }, 3200);
        return;
      }
      if (labelEl) labelEl.textContent = origLabel;
      if (fallbackHref) {
        window.location.href = fallbackHref;
      }
    }).catch(function () {
      menuEl.classList.remove("is-launching");
      if (labelEl) labelEl.textContent = origLabel;
      if (fallbackHref) {
        window.location.href = fallbackHref;
      }
    });
  }

  document.addEventListener("change", function (ev) {
    var t = ev && ev.target;
    if (!t || !t.matches || !t.matches("[data-commit-auto-launch]")) return;
    ev.stopPropagation();
    updateUIPrefs({ autoLaunchCommitActions: !!t.checked }, true);
    syncCommitAutoLaunchCheckboxes();
  });

  document.addEventListener("click", function (ev) {
    var t = ev && ev.target;
    if (!t || !t.closest) return;
    var autoLabel = t.closest(".commit-ready-auto");
    if (autoLabel) {
      ev.stopPropagation();
      return;
    }
    var opt = t.closest("[data-commit-action]");
    if (opt) {
      var menu = opt.closest("[data-commit-ready-menu]");
      ev.stopPropagation();
      if (prefs.autoLaunchCommitActions === true && menu) {
        ev.preventDefault();
        triggerQuickLaunchCommitAction(menu, opt, opt.getAttribute("data-commit-action"));
      } else if (menu) {
        menu.open = false;
      }
      return;
    }
    var curMenu = t.closest("[data-commit-ready-menu]");
    var allOpen = document.querySelectorAll("details[data-commit-ready-menu][open]");
    for (var i = 0; i < allOpen.length; i++) {
      if (allOpen[i] !== curMenu) {
        allOpen[i].open = false;
      }
    }
  });

  document.addEventListener("keydown", function (ev) {
    if (ev.key !== "Escape") return;
    var allOpen = document.querySelectorAll("details[data-commit-ready-menu][open]");
    for (var i = 0; i < allOpen.length; i++) {
      allOpen[i].open = false;
    }
  });

  function getSettingsDom() {
    return {
      settingsChk: document.getElementById("web-overlay-toggle"),
      uiSettingsCard: document.getElementById("live-overlay-settings"),
      showLogoEl: document.getElementById("pref-show-logo"),
      showProgressEl: document.getElementById("pref-show-progress"),
      askIn23stepEl: document.getElementById("pref-ask-in-23step"),
      askIn23stepTimeoutEl: document.getElementById("pref-ask-in-23step-timeout"),
      valAskIn23stepTimeout: document.getElementById("val-ask-in-23step-timeout"),
      commitReadyEl: document.getElementById("pref-commit-ready"),
      autoLaunchCommitEl: document.getElementById("pref-auto-launch-commit-actions"),
      panelWidthEl: document.getElementById("pref-panel-width"),
      valPanelWidth: document.getElementById("val-panel-width"),
      dockLockedEl: document.getElementById("pref-dock-locked"),
      notifyPrivateEl: document.getElementById("pref-notify-private"),
      modeNotifyStartEl: document.getElementById("mode-notify-start"),
      modeNotifyQuestionEl: document.getElementById("mode-notify-question"),
      modeNotifyDoneEl: document.getElementById("mode-notify-done"),
      modeNotifyScreenshotsEl: document.getElementById("mode-notify-screenshots"),
      resetDockPosBtn: document.getElementById("btn-reset-dock-pos"),
      localHostEl: document.getElementById("pref-local-hostname"),
      localHostListEl: document.getElementById("pref-local-hostname-list"),
      localHostClearBtn: document.getElementById("pref-local-hostname-clear"),
      localHostStatusEl: document.getElementById("local-hostname-status"),
      stagePulseEl: document.getElementById("pref-stage-pulse"),
      pulseDurEl: document.getElementById("pref-pulse-dur"),
      valPulseDur: document.getElementById("val-pulse-dur"),
      blurRadiusEl: document.getElementById("pref-blur-radius"),
      valBlurRadius: document.getElementById("val-blur-radius"),
      startFlashEl: document.getElementById("pref-start-flash"),
      questionFlashEl: document.getElementById("pref-question-flash"),
      questionSurfaceFlashEl: document.getElementById("pref-question-surface-flash"),
      doneFlashEl: document.getElementById("pref-done-flash"),
      flashCountEl: document.getElementById("pref-flash-count"),
      valFlashCount: document.getElementById("val-flash-count"),
      flashSpeedEl: document.getElementById("pref-flash-speed"),
      valFlashSpeed: document.getElementById("val-flash-speed"),
      shotBlinkEl: document.getElementById("pref-shot-blink"),
      shotPopupEl: document.getElementById("pref-shot-popup"),
      startPopupsEl: document.getElementById("pref-start-popups"),
      questionPopupsEl: document.getElementById("pref-question-popups"),
      donePopupsEl: document.getElementById("pref-done-popups"),
      screenshotPopupsEl: document.getElementById("pref-screenshot-popups"),
      bgShotPopupEl: document.getElementById("pref-bg-shot-popup"),
      shotSecEl: document.getElementById("pref-shot-sec"),
      valShotSec: document.getElementById("val-shot-sec"),
      doneSecEl: document.getElementById("pref-done-sec"),
      valDoneSec: document.getElementById("val-done-sec"),
      presetSummaryEl: document.getElementById("notif-preset-summary"),
      resetBlinkBtn: document.getElementById("btn-reset-blink"),
      previewDot: document.getElementById("preview-dot"),
      previewCaption: document.getElementById("preview-caption"),
      uiPrefsStatus: document.getElementById("ui-prefs-status"),
      notifForm: document.getElementById("live-notif-form"),
      squadChk: document.getElementById("pref-notify-squads"),
      teamChk: document.getElementById("pref-notify-teams"),
      bgChk: document.getElementById("pref-notify-background"),
      pluginsChk: document.getElementById("pref-notify-plugins"),
      notifCSRF: document.getElementById("live-notif-csrf"),
      notifStatus: document.getElementById("live-notif-status")
    };
  }

  function updateKnownMineHosts(agentsList) {
    var byNorm = {};
    var order = [];
    var addHost = function (raw) {
      var clean = sanitizeHostDisplay(raw);
      var norm = normalizeHostName(clean);
      if (!clean || !norm || byNorm[norm]) return;
      byNorm[norm] = clean;
      order.push(clean);
    };
    if (detectedLocalHostname) addHost(detectedLocalHostname);
    if (manualLocalHostname) addHost(manualLocalHostname);
    if (Array.isArray(agentsList)) {
      for (var i = 0; i < agentsList.length; i++) {
        var a = agentsList[i];
        if (a && a.is_mine && a.hostname) addHost(a.hostname);
      }
    }
    order.sort(function (a, b) {
      return a.toLowerCase().localeCompare(b.toLowerCase());
    });
    knownMineHosts = order;
  }

  function syncLocalHostnameControls() {
    var dom = getSettingsDom();
    if (!dom.localHostEl && !dom.localHostListEl && !dom.localHostStatusEl) return;
    if (dom.localHostEl) {
      if (document.activeElement !== dom.localHostEl) {
        dom.localHostEl.value = manualLocalHostname;
      }
      dom.localHostEl.placeholder = detectedLocalHostname
        ? ("Auto: " + detectedLocalHostname)
        : "All your machines";
    }
    if (dom.localHostClearBtn) {
      dom.localHostClearBtn.hidden = !manualLocalHostname;
    }
    if (dom.localHostListEl) {
      var curOpts = [];
      for (var oi = 0; oi < dom.localHostListEl.options.length; oi++) {
        curOpts.push(dom.localHostListEl.options[oi].value);
      }
      if (curOpts.join("\n") !== knownMineHosts.join("\n")) {
        dom.localHostListEl.textContent = "";
        for (var hi = 0; hi < knownMineHosts.length; hi++) {
          var opt = document.createElement("option");
          opt.value = knownMineHosts[hi];
          dom.localHostListEl.appendChild(opt);
        }
      }
    }
    if (dom.localHostStatusEl) {
      if (manualLocalHostname) {
        dom.localHostStatusEl.textContent = "Scoped to " + manualLocalHostname + ".";
      } else if (detectedLocalHostname) {
        dom.localHostStatusEl.textContent = "Auto-detected: " + detectedLocalHostname + ".";
      } else {
        dom.localHostStatusEl.textContent = "Currently enabled for all your machines.";
      }
    }
  }

  function setManualLocalHostname(raw) {
    var next = sanitizeHostDisplay(raw);
    manualLocalHostname = next;
    try {
      if (next) localStorage.setItem(STORAGE_LOCAL_HOST, next);
      else localStorage.removeItem(STORAGE_LOCAL_HOST);
    } catch (e) {}
    updateKnownMineHosts(Object.keys(agentsByID).map(function (k) { return agentsByID[k]; }));
    syncLocalHostnameControls();
    renderAll();
    if (!dotPopover.hidden && activeHoverRunID) {
      var hov = lookupAgent(activeHoverRunID);
      if (hov) renderDotPopoverContent(hov);
    }
    if (!shotPop.hidden && flashRunID && flashRunID !== "__quota__" && flashRunID.indexOf("plugin:") !== 0) {
      var fl = lookupAgent(flashRunID);
      if (fl) {
        var flAct = resolveWebHarnessAction(fl);
        applyWebHarnessAnchor(shotHarness, flAct, true);
        applyWebHarnessCliCopyBtn(shotHarnessCli, flAct);
      }
    }
  }

  function syncUISettingsInputs() {
    var dom = getSettingsDom();
    if (!dom.uiSettingsCard) return;
    if (dom.showLogoEl) dom.showLogoEl.checked = prefs.showLogo !== false;
    if (dom.showProgressEl) dom.showProgressEl.checked = prefs.showProgressBar === true;
    if (dom.askIn23stepEl) dom.askIn23stepEl.checked = prefs.askIn23step === true;
    if (dom.askIn23stepTimeoutEl) dom.askIn23stepTimeoutEl.value = String(prefs.askIn23stepTimeoutSec || DEFAULT_UI_PREFS.askIn23stepTimeoutSec);
    if (dom.valAskIn23stepTimeout) dom.valAskIn23stepTimeout.textContent = String(Math.round(prefs.askIn23stepTimeoutSec || DEFAULT_UI_PREFS.askIn23stepTimeoutSec)) + "s";
    var askDep = dom.uiSettingsCard.querySelectorAll("[data-ask-in-23step-dependent]");
    for (var adi = 0; adi < askDep.length; adi++) {
      askDep[adi].classList.toggle("is-popups-muted", prefs.askIn23step !== true);
    }
    if (dom.commitReadyEl) dom.commitReadyEl.checked = prefs.commitReady === true;
    if (dom.autoLaunchCommitEl) dom.autoLaunchCommitEl.checked = prefs.autoLaunchCommitActions === true;
    syncCommitAutoLaunchCheckboxes();
    if (dom.panelWidthEl) dom.panelWidthEl.value = String(prefs.panelWidthPx);
    if (dom.valPanelWidth) dom.valPanelWidth.textContent = String(Math.round(prefs.panelWidthPx)) + "px";
    if (dom.dockLockedEl) dom.dockLockedEl.checked = prefs.dockLocked === true;
    if (dom.notifyPrivateEl) dom.notifyPrivateEl.checked = prefs.notifyPrivate !== false;
    var updateOverlayModeBadge = function (el, popOn, flashOn) {
      if (!el) return;
      if (popOn && flashOn) {
        el.textContent = "Popups & blinks";
        el.classList.remove("is-partial", "is-off");
      } else if (popOn) {
        el.textContent = "Popups only";
        el.classList.add("is-partial");
        el.classList.remove("is-off");
      } else if (flashOn) {
        el.textContent = "Blinks only";
        el.classList.add("is-partial");
        el.classList.remove("is-off");
      } else {
        el.textContent = "Off";
        el.classList.add("is-off");
        el.classList.remove("is-partial");
      }
    };
    var ovPopMaster = prefs.shotPopupEnabled !== false;
    var ovSp = ovPopMaster && prefs.startPopupsEnabled === true;
    var ovSf = prefs.startFlashEnabled !== false;
    updateOverlayModeBadge(dom.modeNotifyStartEl, ovSp, ovSf);
    var ovQp = ovPopMaster && prefs.questionPopupsEnabled !== false;
    var ovQf = prefs.questionFlashEnabled !== false;
    updateOverlayModeBadge(dom.modeNotifyQuestionEl, ovQp, ovQf);
    var ovDp = ovPopMaster && prefs.donePopupsEnabled === true;
    var ovDf = prefs.doneFlashEnabled !== false;
    updateOverlayModeBadge(dom.modeNotifyDoneEl, ovDp, ovDf);
    var ovShp = ovPopMaster && prefs.screenshotPopupsEnabled !== false;
    var ovShf = prefs.shotBlinkEnabled !== false;
    updateOverlayModeBadge(dom.modeNotifyScreenshotsEl, ovShp, ovShf);
    var ovPopDep = dom.uiSettingsCard.querySelectorAll("[data-popup-dependent]");
    for (var pdi = 0; pdi < ovPopDep.length; pdi++) {
      ovPopDep[pdi].classList.toggle("is-popups-muted", !ovPopMaster);
    }
    var ovShotDep = dom.uiSettingsCard.querySelectorAll("[data-shot-popup-dependent]");
    for (var sdi = 0; sdi < ovShotDep.length; sdi++) {
      ovShotDep[sdi].classList.toggle("is-popups-muted", !ovShp);
    }
    var edgeBtns = dom.uiSettingsCard.querySelectorAll("[data-dock-edge-btn]");
    var activeEdge = sanitizeDockEdge(prefs.dockEdge);
    for (var ebi = 0; ebi < edgeBtns.length; ebi++) {
      var eBtn = edgeBtns[ebi];
      var eAct = eBtn.getAttribute("data-dock-edge-btn") === activeEdge;
      eBtn.classList.toggle("is-active", eAct);
      eBtn.setAttribute("aria-pressed", eAct ? "true" : "false");
    }
    syncLocalHostnameControls();
    if (dom.stagePulseEl) dom.stagePulseEl.checked = prefs.stagePulseEnabled !== false;
    if (dom.pulseDurEl) dom.pulseDurEl.value = String(prefs.stagePulseDurationSec);
    if (dom.valPulseDur) dom.valPulseDur.textContent = Number(prefs.stagePulseDurationSec).toFixed(1) + "s";
    if (dom.blurRadiusEl) dom.blurRadiusEl.value = String(prefs.blurRadiusPx);
    if (dom.valBlurRadius) dom.valBlurRadius.textContent = String(prefs.blurRadiusPx) + "px";
    if (dom.startFlashEl) dom.startFlashEl.checked = prefs.startFlashEnabled !== false;
    if (dom.questionFlashEl) dom.questionFlashEl.checked = prefs.questionFlashEnabled !== false;
    if (dom.questionSurfaceFlashEl) dom.questionSurfaceFlashEl.checked = prefs.questionSurfaceFlashEnabled === true;
    if (dom.doneFlashEl) dom.doneFlashEl.checked = prefs.doneFlashEnabled !== false;
    if (dom.flashCountEl) dom.flashCountEl.value = String(prefs.flashCount);
    if (dom.valFlashCount) dom.valFlashCount.textContent = String(prefs.flashCount) + "\u00d7";
    if (dom.flashSpeedEl) dom.flashSpeedEl.value = String(prefs.flashSpeedMs);
    if (dom.valFlashSpeed) dom.valFlashSpeed.textContent = String(prefs.flashSpeedMs) + "ms";
    if (dom.shotBlinkEl) dom.shotBlinkEl.checked = prefs.shotBlinkEnabled !== false;
    if (dom.shotPopupEl) dom.shotPopupEl.checked = prefs.shotPopupEnabled !== false;
    if (dom.startPopupsEl) dom.startPopupsEl.checked = prefs.startPopupsEnabled === true;
    if (dom.questionPopupsEl) dom.questionPopupsEl.checked = prefs.questionPopupsEnabled !== false;
    if (dom.donePopupsEl) dom.donePopupsEl.checked = prefs.donePopupsEnabled === true;
    if (dom.screenshotPopupsEl) dom.screenshotPopupsEl.checked = prefs.screenshotPopupsEnabled !== false;
    if (dom.bgShotPopupEl) dom.bgShotPopupEl.checked = prefs.backgroundShotPopupEnabled !== false;
    if (dom.shotSecEl) dom.shotSecEl.value = String(prefs.shotPopupSec);
    if (dom.valShotSec) dom.valShotSec.textContent = Number(prefs.shotPopupSec).toFixed(1) + "s";
    if (dom.doneSecEl) dom.doneSecEl.value = String(prefs.donePopupSec);
    if (dom.valDoneSec) dom.valDoneSec.textContent = Number(prefs.donePopupSec).toFixed(1) + "s";
    if (dom.previewDot) dom.previewDot.classList.toggle("no-pulse", !prefs.stagePulseEnabled);
    var activePreset = detectNotificationPreset(prefs);
    if (dom.presetSummaryEl) dom.presetSummaryEl.textContent = formatNotificationSummary(prefs);
    var presetChips = dom.uiSettingsCard.querySelectorAll("[data-notif-preset]");
    for (var pi = 0; pi < presetChips.length; pi++) {
      var chip = presetChips[pi];
      var isAct = chip.getAttribute("data-notif-preset") === activePreset;
      chip.classList.toggle("is-active", isAct);
      chip.setAttribute("aria-pressed", isAct ? "true" : "false");
    }
  }

  function saveUIPrefsServer() {
    if (typeof fetch !== "function") return;
    var dom = getSettingsDom();
    if (dom.uiSettingsCard) {
      var csrf = dom.uiSettingsCard.getAttribute("data-ui-csrf") || (dom.notifCSRF ? dom.notifCSRF.value : "");
      var endpoint = dom.uiSettingsCard.getAttribute("data-ui-endpoint") || (csrf ? "/app/settings" : "/app/live/preferences");
      if (endpoint === "/app/settings" && !csrf) return;
      var bodyPayload = endpoint === "/app/settings"
        ? { action: "ui_prefs", ui_prefs: prefs, csrf: csrf }
        : { ui_prefs: prefs };
      fetch(endpoint, {
        method: "POST",
        headers: {"Content-Type": "application/json"},
        credentials: "same-origin",
        body: JSON.stringify(bodyPayload)
      }).then(function (r) {
        var curStatus = document.getElementById("ui-prefs-status");
        if (curStatus) {
          curStatus.textContent = r.ok ? "Saved" : "";
          setTimeout(function () { if (curStatus.textContent === "Saved") curStatus.textContent = ""; }, 1800);
        }
      }).catch(function () {});
      return;
    }
    fetch("/app/live/preferences", {
      method: "POST",
      headers: {"Content-Type": "application/json"},
      credentials: "same-origin",
      body: JSON.stringify({ ui_prefs: prefs })
    }).catch(function () {});
  }

  function updateUIPrefs(patch, immediateServer) {
    var prevProg = prefs.showProgressBar === true;
    var prevAsk = prefs.askIn23step === true;
    var merged = {};
    for (var k in prefs) {
      if (Object.prototype.hasOwnProperty.call(prefs, k)) merged[k] = prefs[k];
    }
    var progExplicit = false;
    var askExplicit = false;
    if (patch && typeof patch === "object") {
      if (typeof patch.showProgressBar === "boolean") {
        var patchKeys = Object.keys(patch);
        if (patch.showProgressBar !== prevProg || patchKeys.length === 1) {
          hasLocalShowProgressBar = true;
          progExplicit = true;
        }
      }
      if (typeof patch.askIn23step === "boolean" && patch.askIn23step !== prevAsk) {
        askExplicit = true;
      }
      if (typeof patch.askIn23stepTimeoutSec === "number" && patch.askIn23stepTimeoutSec !== prefs.askIn23stepTimeoutSec) {
        localAskIn23stepMutatedUntil = Date.now() + 3000;
      }
      for (var pk in patch) {
        if (Object.prototype.hasOwnProperty.call(patch, pk)) merged[pk] = patch[pk];
      }
    }
    applyPreferencesToDom(merged);
    if (progExplicit) {
      localShowProgressMutatedUntil = Date.now() + 3000;
      lastServerShowProgressBar = prefs.showProgressBar === true;
    }
    if (askExplicit) {
      localAskIn23stepMutatedUntil = Date.now() + 3000;
      try {
        window.dispatchEvent(new CustomEvent("step23:ask-in-23step-changed", { detail: { enabled: prefs.askIn23step === true, source: "nav" } }));
      } catch (e) {}
    }
    persistLocalUIPrefs();
    syncUISettingsInputs();
    renderAll();
    if (uiSaveTimer) clearTimeout(uiSaveTimer);
    if (immediateServer) {
      saveUIPrefsServer();
    } else {
      uiSaveTimer = setTimeout(saveUIPrefsServer, 120);
    }
  }

  if (typeof window !== "undefined" && typeof window.addEventListener === "function") {
    window.addEventListener("storage", function (ev) {
      if (!ev || ev.key !== STORAGE_UI_PREFS || !ev.newValue) return;
      try {
        var parsed = JSON.parse(ev.newValue);
        if (!parsed || typeof parsed !== "object") return;
        if (typeof parsed.showProgressBarExplicit === "boolean") {
          hasLocalShowProgressBar = parsed.showProgressBarExplicit;
        } else if (parsed.showProgressBar === true) {
          hasLocalShowProgressBar = true;
        }
        applyPreferencesToDom(parsed);
        syncUISettingsInputs();
        syncCommitAutoLaunchCheckboxes();
        renderAll();
      } catch (e) {}
    });
  }

  function bindSettingsPageControls() {
    syncCommitAutoLaunchCheckboxes();
    var dom = getSettingsDom();
    if (dom.settingsChk && dom.settingsChk.getAttribute("data-dock-bound") !== "1") {
      dom.settingsChk.setAttribute("data-dock-bound", "1");
      dom.settingsChk.addEventListener("change", function () {
        setOverlayEnabled(!!dom.settingsChk.checked);
      });
    }

    if (dom.uiSettingsCard) {
      var hasLocalPrefs = false;
      try { hasLocalPrefs = !!localStorage.getItem(STORAGE_UI_PREFS); } catch (e) {}
      if (!hasLocalPrefs) {
        var serverRawAttr = dom.uiSettingsCard.getAttribute("data-server-ui-prefs") || "";
        if (serverRawAttr) {
          try {
            var parsedServerAttr = JSON.parse(serverRawAttr);
            if (parsedServerAttr && typeof parsedServerAttr === "object") {
              if (parsedServerAttr.showProgressBar === true) {
                hasLocalShowProgressBar = true;
              }
              applyPreferencesToDom(parsedServerAttr);
              persistLocalUIPrefs();
            }
          } catch (e) {}
        }
      }
      syncUISettingsInputs();
      if (dom.uiSettingsCard.getAttribute("data-dock-bound") !== "1") {
        dom.uiSettingsCard.setAttribute("data-dock-bound", "1");

        var overlayTabBtns = Array.prototype.slice.call(dom.uiSettingsCard.querySelectorAll("[data-overlay-tab]"));
        var overlayTabPanels = Array.prototype.slice.call(dom.uiSettingsCard.querySelectorAll("[data-overlay-panel]"));
        if (overlayTabBtns.length > 0 && overlayTabPanels.length > 0) {
          var setOverlaySettingsTab = function (name) {
            var normalized = name === "popups" ? "notifications" : name;
            var valid = false;
            for (var vi = 0; vi < overlayTabBtns.length; vi++) {
              if (overlayTabBtns[vi].getAttribute("data-overlay-tab") === normalized) {
                valid = true;
                break;
              }
            }
            var target = valid ? normalized : overlayTabBtns[0].getAttribute("data-overlay-tab");
            for (var bi = 0; bi < overlayTabBtns.length; bi++) {
              var b = overlayTabBtns[bi];
              var isAct = b.getAttribute("data-overlay-tab") === target;
              b.classList.toggle("is-active", isAct);
              b.setAttribute("aria-selected", isAct ? "true" : "false");
              b.tabIndex = isAct ? 0 : -1;
            }
            for (var pi = 0; pi < overlayTabPanels.length; pi++) {
              var p = overlayTabPanels[pi];
              p.hidden = p.getAttribute("data-overlay-panel") !== target;
            }
          };
          for (var oti = 0; oti < overlayTabBtns.length; oti++) {
            (function (btn, idx) {
              btn.addEventListener("click", function () {
                var name = btn.getAttribute("data-overlay-tab");
                if (name) setOverlaySettingsTab(name);
              });
              btn.addEventListener("keydown", function (ev) {
                var nextIdx = -1;
                if (ev.key === "ArrowRight") nextIdx = (idx + 1) % overlayTabBtns.length;
                else if (ev.key === "ArrowLeft") nextIdx = (idx - 1 + overlayTabBtns.length) % overlayTabBtns.length;
                else if (ev.key === "Home") nextIdx = 0;
                else if (ev.key === "End") nextIdx = overlayTabBtns.length - 1;
                if (nextIdx >= 0) {
                  ev.preventDefault();
                  var nextBtn = overlayTabBtns[nextIdx];
                  var nextName = nextBtn && nextBtn.getAttribute("data-overlay-tab");
                  if (nextName) {
                    setOverlaySettingsTab(nextName);
                    nextBtn.focus();
                  }
                }
              });
            })(overlayTabBtns[oti], oti);
          }
          var overlayJumpBtns = dom.uiSettingsCard.querySelectorAll("[data-overlay-jump-tab]");
          for (var oji = 0; oji < overlayJumpBtns.length; oji++) {
            (function (jBtn) {
              jBtn.addEventListener("click", function () {
                var jTarget = jBtn.getAttribute("data-overlay-jump-tab");
                if (jTarget) setOverlaySettingsTab(jTarget);
              });
            })(overlayJumpBtns[oji]);
          }
          setOverlaySettingsTab(overlayTabBtns[0].getAttribute("data-overlay-tab"));
        }

        var collectUIPrefsFromInputs = function () {
          var d = getSettingsDom();
          return {
            showLogo: d.showLogoEl ? !!d.showLogoEl.checked : true,
            showProgressBar: d.showProgressEl ? !!d.showProgressEl.checked : prefs.showProgressBar,
            askIn23step: d.askIn23stepEl ? !!d.askIn23stepEl.checked : prefs.askIn23step,
            askIn23stepTimeoutSec: d.askIn23stepTimeoutEl ? Number(d.askIn23stepTimeoutEl.value) : prefs.askIn23stepTimeoutSec,
            commitReady: d.commitReadyEl ? !!d.commitReadyEl.checked : prefs.commitReady,
            autoLaunchCommitActions: d.autoLaunchCommitEl ? !!d.autoLaunchCommitEl.checked : prefs.autoLaunchCommitActions,
            panelWidthPx: d.panelWidthEl ? Number(d.panelWidthEl.value) : prefs.panelWidthPx,
            dockEdge: sanitizeDockEdge(prefs.dockEdge),
            dockOffsetPct: Math.round(clampNum(prefs.dockOffsetPct, 0, 100, DEFAULT_UI_PREFS.dockOffsetPct) * 10) / 10,
            dockLocked: d.dockLockedEl ? !!d.dockLockedEl.checked : prefs.dockLocked,
            notifyPrivate: d.notifyPrivateEl ? !!d.notifyPrivateEl.checked : prefs.notifyPrivate !== false,
            stagePulseEnabled: d.stagePulseEl ? !!d.stagePulseEl.checked : true,
            stagePulseDurationSec: d.pulseDurEl ? Number(d.pulseDurEl.value) : 2.3,
            blurRadiusPx: d.blurRadiusEl ? Number(d.blurRadiusEl.value) : 6,
            startFlashEnabled: d.startFlashEl ? !!d.startFlashEl.checked : true,
            questionFlashEnabled: d.questionFlashEl ? !!d.questionFlashEl.checked : true,
            questionSurfaceFlashEnabled: d.questionSurfaceFlashEl ? !!d.questionSurfaceFlashEl.checked : false,
            doneFlashEnabled: d.doneFlashEl ? !!d.doneFlashEl.checked : true,
            flashCount: d.flashCountEl ? Number(d.flashCountEl.value) : 3,
            flashSpeedMs: d.flashSpeedEl ? Number(d.flashSpeedEl.value) : 560,
            shotBlinkEnabled: d.shotBlinkEl ? !!d.shotBlinkEl.checked : true,
            shotPopupEnabled: d.shotPopupEl ? !!d.shotPopupEl.checked : true,
            startPopupsEnabled: d.startPopupsEl ? !!d.startPopupsEl.checked : false,
            questionPopupsEnabled: d.questionPopupsEl ? !!d.questionPopupsEl.checked : true,
            donePopupsEnabled: d.donePopupsEl ? !!d.donePopupsEl.checked : false,
            screenshotPopupsEnabled: d.screenshotPopupsEl ? !!d.screenshotPopupsEl.checked : true,
            backgroundShotPopupEnabled: d.bgShotPopupEl ? !!d.bgShotPopupEl.checked : true,
            shotPopupSec: d.shotSecEl ? Number(d.shotSecEl.value) : 4.8,
            donePopupSec: d.doneSecEl ? Number(d.doneSecEl.value) : prefs.donePopupSec
          };
        };

        var toggleInputs = [dom.showLogoEl, dom.showProgressEl, dom.askIn23stepEl, dom.commitReadyEl, dom.autoLaunchCommitEl, dom.dockLockedEl, dom.notifyPrivateEl, dom.stagePulseEl, dom.startFlashEl, dom.questionFlashEl, dom.questionSurfaceFlashEl, dom.doneFlashEl, dom.shotBlinkEl, dom.shotPopupEl, dom.bgShotPopupEl];
        for (var ti = 0; ti < toggleInputs.length; ti++) {
          if (toggleInputs[ti]) {
            toggleInputs[ti].addEventListener("change", function () {
              updateUIPrefs(collectUIPrefsFromInputs(), true);
            });
          }
        }
        var eventPopupInputs = [dom.startPopupsEl, dom.questionPopupsEl, dom.donePopupsEl, dom.screenshotPopupsEl];
        for (var epi = 0; epi < eventPopupInputs.length; epi++) {
          (function (el) {
            if (!el) return;
            el.addEventListener("change", function () {
              var d = getSettingsDom();
              if (el.checked && d.shotPopupEl && !d.shotPopupEl.checked) {
                var othersOn = false;
                var allPop = [d.startPopupsEl, d.questionPopupsEl, d.donePopupsEl, d.screenshotPopupsEl];
                for (var oi = 0; oi < allPop.length; oi++) {
                  if (allPop[oi] && allPop[oi] !== el && allPop[oi].checked) {
                    othersOn = true;
                    break;
                  }
                }
                if (!othersOn) d.shotPopupEl.checked = true;
              }
              updateUIPrefs(collectUIPrefsFromInputs(), true);
            });
          })(eventPopupInputs[epi]);
        }
        var dockEdgeBtns = dom.uiSettingsCard.querySelectorAll("[data-dock-edge-btn]");
        for (var deb = 0; deb < dockEdgeBtns.length; deb++) {
          (function (btn) {
            btn.addEventListener("click", function () {
              var edge = sanitizeDockEdge(btn.getAttribute("data-dock-edge-btn"));
              updateUIPrefs({ dockEdge: edge }, true);
            });
          })(dockEdgeBtns[deb]);
        }
        if (dom.resetDockPosBtn) {
          dom.resetDockPosBtn.addEventListener("click", function () {
            updateUIPrefs({ dockEdge: "right", dockOffsetPct: 50 }, true);
          });
        }
        var settingsPresetBtns = dom.uiSettingsCard.querySelectorAll("[data-notif-preset]");
        for (var spb = 0; spb < settingsPresetBtns.length; spb++) {
          (function (btn) {
            btn.addEventListener("click", function () {
              var name = btn.getAttribute("data-notif-preset");
              var preset = NOTIFICATION_PRESETS[name];
              if (!preset) return;
              updateUIPrefs(preset, true);
            });
          })(settingsPresetBtns[spb]);
        }
        var rangeInputs = [dom.askIn23stepTimeoutEl, dom.panelWidthEl, dom.pulseDurEl, dom.blurRadiusEl, dom.flashCountEl, dom.flashSpeedEl, dom.shotSecEl, dom.doneSecEl];
        for (var ri = 0; ri < rangeInputs.length; ri++) {
          if (rangeInputs[ri]) {
            rangeInputs[ri].addEventListener("input", function () {
              updateUIPrefs(collectUIPrefsFromInputs(), false);
            });
            rangeInputs[ri].addEventListener("change", function () {
              updateUIPrefs(collectUIPrefsFromInputs(), true);
            });
          }
        }
        if (dom.localHostEl) {
          var commitLocalHost = function () {
            setManualLocalHostname(dom.localHostEl.value);
          };
          dom.localHostEl.addEventListener("change", commitLocalHost);
          dom.localHostEl.addEventListener("keydown", function (ev) {
            if (ev.key === "Enter") {
              ev.preventDefault();
              commitLocalHost();
              dom.localHostEl.blur();
            }
          });
        }
        if (dom.localHostClearBtn) {
          dom.localHostClearBtn.addEventListener("click", function () {
            setManualLocalHostname("");
          });
        }
        if (dom.resetBlinkBtn) {
          dom.resetBlinkBtn.addEventListener("click", function () {
            updateUIPrefs({
              showLogo: prefs.showLogo,
              showProgressBar: prefs.showProgressBar,
              askIn23step: prefs.askIn23step,
              commitReady: prefs.commitReady,
              autoLaunchCommitActions: prefs.autoLaunchCommitActions,
              panelWidthPx: prefs.panelWidthPx,
              dockEdge: prefs.dockEdge,
              dockOffsetPct: prefs.dockOffsetPct,
              dockLocked: prefs.dockLocked,
              notifyPrivate: prefs.notifyPrivate,
              stagePulseEnabled: DEFAULT_UI_PREFS.stagePulseEnabled,
              stagePulseDurationSec: DEFAULT_UI_PREFS.stagePulseDurationSec,
              blurRadiusPx: DEFAULT_UI_PREFS.blurRadiusPx,
              startFlashEnabled: DEFAULT_UI_PREFS.startFlashEnabled,
              questionFlashEnabled: DEFAULT_UI_PREFS.questionFlashEnabled,
              questionSurfaceFlashEnabled: DEFAULT_UI_PREFS.questionSurfaceFlashEnabled,
              doneFlashEnabled: DEFAULT_UI_PREFS.doneFlashEnabled,
              flashCount: DEFAULT_UI_PREFS.flashCount,
              flashSpeedMs: DEFAULT_UI_PREFS.flashSpeedMs,
              shotBlinkEnabled: DEFAULT_UI_PREFS.shotBlinkEnabled,
              shotPopupEnabled: DEFAULT_UI_PREFS.shotPopupEnabled,
              startPopupsEnabled: DEFAULT_UI_PREFS.startPopupsEnabled,
              questionPopupsEnabled: DEFAULT_UI_PREFS.questionPopupsEnabled,
              donePopupsEnabled: DEFAULT_UI_PREFS.donePopupsEnabled,
              screenshotPopupsEnabled: DEFAULT_UI_PREFS.screenshotPopupsEnabled,
              backgroundShotPopupEnabled: DEFAULT_UI_PREFS.backgroundShotPopupEnabled,
              shotPopupSec: DEFAULT_UI_PREFS.shotPopupSec,
              donePopupSec: DEFAULT_UI_PREFS.donePopupSec
            }, true);
          });
        }

        var playLocalDotPreview = function (kind) {
          var d = getSettingsDom();
          if (!d.previewDot || !d.previewCaption) return;
          if (localPreviewTimer) clearTimeout(localPreviewTimer);
          d.previewDot.className = "p-dot" + (prefs.stagePulseEnabled ? "" : " no-pulse");
          syncDotIcon(d.previewDot);
          void d.previewDot.offsetWidth;
          var count = prefs.flashCount || 3;
          var speed = prefs.flashSpeedMs || 560;
          if (kind === "start") {
            d.previewCaption.textContent = prefs.startFlashEnabled ? ("Start blink (" + count + "\u00d7 yellow)") : "Start blink disabled";
            if (prefs.startFlashEnabled) d.previewDot.classList.add("is-yellow");
            localPreviewTimer = setTimeout(function () {
              d.previewDot.classList.remove("is-yellow");
              d.previewCaption.textContent = "Live dot preview";
            }, count * speed + 200);
          } else if (kind === "question") {
            var qFlashOn = prefs.questionFlashEnabled !== false;
            var qSurfOn = qFlashOn && prefs.questionSurfaceFlashEnabled === true;
            d.previewCaption.textContent = qFlashOn
              ? (qSurfOn ? "Waiting flash (whole widget red until hovered/clicked/resumed)" : "Waiting light blink (red dot until hovered/clicked/resumed)")
              : "Waiting blink disabled";
            if (qFlashOn) d.previewDot.classList.add("is-red");
            syncDotIcon(d.previewDot);
            localPreviewTimer = setTimeout(function () {
              d.previewDot.classList.remove("is-red");
              syncDotIcon(d.previewDot);
              d.previewCaption.textContent = "Live dot preview";
            }, Math.max(2400, count * speed + 400));
          } else if (kind === "done") {
            d.previewCaption.textContent = prefs.doneFlashEnabled ? "Done blink (blue dot for 30s until hovered or clicked)" : "Done blink disabled";
            if (prefs.doneFlashEnabled) d.previewDot.classList.add("is-blue");
            syncDotIcon(d.previewDot);
            localPreviewTimer = setTimeout(function () {
              d.previewDot.classList.remove("is-blue");
              syncDotIcon(d.previewDot);
              d.previewCaption.textContent = "Live dot preview";
            }, Math.max(2400, count * speed + 400));
          } else if (kind === "shot") {
            d.previewCaption.textContent = prefs.shotBlinkEnabled ? "Screenshot shutter blink" : "Screenshot blink disabled";
            if (prefs.shotBlinkEnabled) d.previewDot.classList.add("is-shot");
            localPreviewTimer = setTimeout(function () {
              d.previewDot.classList.remove("is-shot");
              d.previewCaption.textContent = "Live dot preview";
            }, 1050);
          } else {
            d.previewCaption.textContent = prefs.stagePulseEnabled
              ? ("Stage blur (" + Number(prefs.stagePulseDurationSec).toFixed(1) + "s, " + prefs.blurRadiusPx + "px)")
              : "Stage blur pulse paused";
          }
        };

        var testBtns = dom.uiSettingsCard.querySelectorAll("[data-test]");
        for (var tb = 0; tb < testBtns.length; tb++) {
          (function (btn) {
            btn.addEventListener("click", function () {
              var kind = btn.getAttribute("data-test") || "start";
              playLocalDotPreview(kind);
              triggerPreviewEffect(kind);
            });
          })(testBtns[tb]);
        }
      }
    }

    var notifBindAnchor = dom.notifForm || dom.bgChk || dom.squadChk || dom.teamChk || dom.pluginsChk;
    if (notifBindAnchor && (dom.squadChk || dom.teamChk || dom.bgChk || dom.pluginsChk) && notifBindAnchor.getAttribute("data-dock-bound") !== "1") {
      notifBindAnchor.setAttribute("data-dock-bound", "1");
      if (dom.squadChk) notifySquads = !!dom.squadChk.checked;
      if (dom.teamChk) notifyTeams = !!dom.teamChk.checked;
      if (dom.bgChk) notifyBackground = !!dom.bgChk.checked;
      if (dom.pluginsChk) notifyPlugins = !!dom.pluginsChk.checked;
      var pushNotifPrefs = function () {
        var d = getSettingsDom();
        if (d.squadChk) notifySquads = !!d.squadChk.checked;
        if (d.teamChk) notifyTeams = !!d.teamChk.checked;
        if (d.bgChk) notifyBackground = !!d.bgChk.checked;
        if (d.pluginsChk) notifyPlugins = !!d.pluginsChk.checked;
        renderAll();
        if (typeof fetch !== "function") return;
        var csrfVal = d.notifCSRF ? d.notifCSRF.value : "";
        var notifEndpoint = (d.notifForm && d.notifForm.getAttribute("data-notif-endpoint")) || (csrfVal ? "/app/settings" : "/app/live/preferences");
        if (notifEndpoint === "/app/settings" && !csrfVal) return;
        var notifBody = notifEndpoint === "/app/settings"
          ? {
              action: "notifications",
              notify_squads: notifySquads,
              notify_teams: notifyTeams,
              notify_background: notifyBackground,
              notify_plugins: notifyPlugins,
              csrf: csrfVal
            }
          : { notify_background: notifyBackground };
        if (d.notifStatus) d.notifStatus.textContent = "Saving\u2026";
        fetch(notifEndpoint, {
          method: "POST",
          headers: {"Content-Type": "application/json"},
          credentials: "same-origin",
          body: JSON.stringify(notifBody)
        }).then(function (r) {
          if (d.notifStatus) {
            d.notifStatus.textContent = r.ok ? "Saved" : "Error saving";
            if (r.ok && notifEndpoint !== "/app/settings") {
              setTimeout(function () { if (d.notifStatus && d.notifStatus.textContent === "Saved") d.notifStatus.textContent = ""; }, 1800);
            }
          }
          if (r.ok && window.__step23Live && typeof window.__step23Live.refresh === "function") {
            window.__step23Live.refresh();
          }
        }).catch(function () {
          if (d.notifStatus) d.notifStatus.textContent = "Error saving";
        });
      };
      if (dom.squadChk) dom.squadChk.addEventListener("change", pushNotifPrefs);
      if (dom.teamChk) dom.teamChk.addEventListener("change", pushNotifPrefs);
      if (dom.bgChk) dom.bgChk.addEventListener("change", pushNotifPrefs);
      if (dom.pluginsChk) dom.pluginsChk.addEventListener("change", pushNotifPrefs);
      if (dom.notifForm) {
        dom.notifForm.addEventListener("submit", function (ev) {
          if (typeof fetch === "function") {
            var hasEndpoint = !!(dom.notifForm.getAttribute("data-notif-endpoint") || (dom.notifCSRF && dom.notifCSRF.value));
            if (hasEndpoint) {
              ev.preventDefault();
              pushNotifPrefs();
            }
          }
        });
      }
    }
  }

  bindSettingsPageControls();

  window.addEventListener("storage", function (ev) {
    if (!ev) return;
    if (ev.key === STORAGE_UI_PREFS && ev.newValue) {
      try {
        applyPreferencesToDom(JSON.parse(ev.newValue));
        syncUISettingsInputs();
        renderAll();
      } catch (e) {}
    } else if (ev.key === STORAGE_OVERLAY_OFF) {
      setOverlayEnabled(ev.newValue !== "1");
    } else if (ev.key === STORAGE_LOCAL_HOST) {
      manualLocalHostname = loadManualLocalHostname();
      syncLocalHostnameControls();
      renderAll();
      if (!dotPopover.hidden && activeHoverRunID) {
        var hov = lookupAgent(activeHoverRunID);
        if (hov) renderDotPopoverContent(hov);
      }
      if (!shotPop.hidden && flashRunID && flashRunID !== "__quota__" && flashRunID.indexOf("plugin:") !== 0) {
        var fl = lookupAgent(flashRunID);
        if (fl) {
          var flAct = resolveWebHarnessAction(fl);
          applyWebHarnessAnchor(shotHarness, flAct, true);
          applyWebHarnessCliCopyBtn(shotHarnessCli, flAct);
        }
      }
    }
  });

  dock.hidden = !overlayEnabled;
  syncSettingsControl();
  renderAll();
  if (overlayEnabled && window.__step23Live) {
    unsubDock = window.__step23Live.subscribe(applyPayload);
  }

  window.__agentDock = {
    expand: function () { setExpanded(true); },
    collapse: function () { setExpanded(false); },
    isExpanded: function () { return expanded; },
    isInitialized: function () { return initialized; },
    isEnabled: function () { return overlayEnabled; },
    setEnabled: function (on) { setOverlayEnabled(on); },
    getTab: function () { return activeTab; },
    setTab: function (tab) { setActiveTab(tab); },
    isSessionExpanded: function (sessionKey, tab) { return isSessionExpanded(sessionKey, tab); },
    setSessionExpanded: function (sessionKey, on, tab) { setSessionExpandedState(sessionKey, on, tab); },
    toggleSession: function (sessionKey, tab) { toggleSessionExpandedState(sessionKey, tab); },
    getQuota: function () { return currentQuota; },
    getPrefs: function () { return sanitizeUIPrefs(prefs); },
    updatePrefs: function (patch) { updateUIPrefs(patch, true); },
    getLocalHostname: function () { return effectiveLocalHostname(); },
    getManualLocalHostname: function () { return manualLocalHostname; },
    setLocalHostname: function (host) { setManualLocalHostname(host); },
    getNotifPreset: function () { return detectNotificationPreset(prefs); },
    isNotifDrawerOpen: function () { return notifDrawerOpen; },
    setNotifDrawerOpen: function (open) { setNotifDrawerOpen(open); },
    getLastLooks: function () {
      var out = [];
      for (var i = 0; i < lastlooksOrder.length; i++) {
        if (lastlooksBySession[lastlooksOrder[i]]) out.push(lastlooksBySession[lastlooksOrder[i]]);
      }
      return out;
    },
    getPlugins: function () {
      var out = [];
      for (var i = 0; i < pluginsRunningOrder.length; i++) {
        if (pluginsRunningByID[pluginsRunningOrder[i]]) out.push(pluginsRunningByID[pluginsRunningOrder[i]]);
      }
      for (var j = 0; j < pluginsDoneOrder.length; j++) {
        if (pluginsDoneByID[pluginsDoneOrder[j]]) out.push(pluginsDoneByID[pluginsDoneOrder[j]]);
      }
      return out;
    },
    getPrefs: function () { return sanitizeUIPrefs(prefs); },
    updatePrefs: function (patch) { updateUIPrefs(patch, true); },
    previewEffect: function (kind) { triggerPreviewEffect(kind); },
    apply: applyPayload,
    rebindPage: function () {
      syncSettingsControl();
      bindSettingsPageControls();
      if (lastLivePayload && Array.isArray(lastLivePayload.agents)) {
        syncStepsPageCards(lastLivePayload.agents);
      }
    },
    hoverDot: function (runID) {
      var btn = railDots.querySelector('[data-run-id="' + String(runID).replace(/"/g, "") + '"]');
      acknowledgeDotBlink(runID);
      showDotPopover(runID, btn);
    }
  };
  }
  if (typeof document !== "undefined") {
    if (document.readyState === "loading") {
      document.addEventListener("DOMContentLoaded", bootLiveDock);
    } else {
      bootLiveDock();
    }
  }
})();

(function () {
  if (typeof window === "undefined" || typeof document === "undefined" || typeof fetch !== "function" || typeof DOMParser !== "function" || !window.history || typeof window.history.pushState !== "function") {
    return;
  }
  if (window.__step23SoftNav) return;

  var CACHE_MAX = 16;
  var CACHE_MAX_HTML_BYTES = 524288;
  var CACHE_TTL_MS = 45000;
  var CACHE_FRESH_MS = 10000;
  var PREFETCH_DWELL_MS = 120;

  var softCacheKeys = [];
  var softCacheMap = Object.create(null);
  var inflightPrefetches = Object.create(null);
  var loadedExternalScripts = Object.create(null);
  var activeAbort = null;
  var activeRevalidateAbort = null;
  var navSeq = 0;
  var hoverTimer = null;
  var hoverAnchor = null;
  var renderedKey = "";
  var softStats = {swaps: 0, cacheHits: 0, prefetches: 0, prefetchJoins: 0, abortedPrefetches: 0, revalidations: 0};

  var STORAGE_NAV_TRANSFER = "step23_nav_transfer_at";
  var loaderBarWrap = null;
  var loaderBarFill = null;
  var loaderPill = null;
  var loaderPillLabel = null;
  var loaderState = "idle";
  var loaderProgress = 0;
  var loaderRunID = 0;
  var loaderTrickleTimer = null;
  var loaderPillTimer = null;
  var loaderHideTimer = null;
  var loaderSafetyTimer = null;
  var loaderRAF = 0;

  function pageLoadLabel(pathname) {
    var p = String(pathname || "");
    if (window.__step23CloudNav && typeof window.__step23CloudNav.pageLoadLabel === "function") {
      var cl = window.__step23CloudNav.pageLoadLabel(p);
      if (cl) return cl;
    }
    if (p === "/" || p === "/app" || p === "/app/dashboard") return "Loading Dashboard\u2026";
    if (p === "/app/sessions") return "Loading Sessions\u2026";
    if (p.indexOf("/app/sessions/") === 0) return "Loading Session\u2026";
    if (p === "/app/runs" || p === "/app/steps") return "Loading Runs\u2026";
    if (p === "/app/launch") return "Loading Launch\u2026";
    if (p === "/app/watchtower") return "Loading Watchtower\u2026";
    if (p === "/app/plugins") return "Loading Plugins\u2026";
    if (p === "/app/settings") return "Loading Settings\u2026";
    if (isStepViewerPath(p) || p.indexOf("/app/runs/") === 0 || p.indexOf("/app/steps/") === 0 || (p.indexOf("/runs/") === 0 && p.slice(-5) === "/view")) {
      return "Loading Run\u2026";
    }
    return "Loading page\u2026";
  }

  function ensureLoaderDOM() {
    if (!document.body) return false;
    if (!loaderBarWrap || !loaderBarWrap.isConnected) {
      loaderBarWrap = document.getElementById("step23-page-loader");
      if (!loaderBarWrap) {
        loaderBarWrap = document.createElement("div");
        loaderBarWrap.id = "step23-page-loader";
        loaderBarWrap.className = "page-nav-loader";
        loaderBarWrap.setAttribute("data-page-loader", "1");
        loaderBarWrap.setAttribute("data-state", "idle");
        loaderBarWrap.setAttribute("aria-hidden", "true");
        loaderBarWrap.innerHTML = '<div class="page-nav-loader-bar" data-page-loader-bar></div>';
        document.body.appendChild(loaderBarWrap);
      }
      loaderBarFill = loaderBarWrap.querySelector("[data-page-loader-bar]");
    }
    if (!loaderPill || !loaderPill.isConnected) {
      loaderPill = document.getElementById("step23-page-loader-pill");
      if (!loaderPill) {
        loaderPill = document.createElement("div");
        loaderPill.id = "step23-page-loader-pill";
        loaderPill.className = "page-nav-pill";
        loaderPill.setAttribute("data-page-loader-pill", "1");
        loaderPill.setAttribute("data-visible", "false");
        loaderPill.setAttribute("role", "status");
        loaderPill.setAttribute("aria-live", "polite");
        loaderPill.setAttribute("aria-atomic", "true");
        loaderPill.innerHTML =
          '<span class="page-nav-spinner" aria-hidden="true">' +
            '<span class="page-nav-spinner-ring"></span>' +
            '<span class="page-nav-spinner-core"></span>' +
          '</span>' +
          '<span class="page-nav-pill-text" data-page-loader-label>Loading\u2026</span>';
        document.body.appendChild(loaderPill);
      }
      loaderPillLabel = loaderPill.querySelector("[data-page-loader-label]");
    }
    return !!(loaderBarWrap && loaderBarFill && loaderPill);
  }

  function clearLoaderTimers() {
    if (loaderTrickleTimer) { clearInterval(loaderTrickleTimer); loaderTrickleTimer = null; }
    if (loaderPillTimer) { clearTimeout(loaderPillTimer); loaderPillTimer = null; }
    if (loaderHideTimer) { clearTimeout(loaderHideTimer); loaderHideTimer = null; }
    if (loaderSafetyTimer) { clearTimeout(loaderSafetyTimer); loaderSafetyTimer = null; }
    if (loaderRAF && typeof cancelAnimationFrame === "function") {
      cancelAnimationFrame(loaderRAF);
      loaderRAF = 0;
    }
  }

  function setLoaderProgress(val, instant) {
    loaderProgress = Math.max(0, Math.min(1, Number(val) || 0));
    if (!loaderBarFill) return;
    if (instant) {
      loaderBarFill.classList.add("is-reset");
      loaderBarFill.style.setProperty("--nav-progress", loaderProgress.toFixed(4));
      void loaderBarFill.offsetWidth;
      loaderBarFill.classList.remove("is-reset");
    } else {
      loaderBarFill.style.setProperty("--nav-progress", loaderProgress.toFixed(4));
    }
  }

  function positionLoaderPill() {
    if (!loaderPill) return;
    var anchorEl = document.querySelector(".perspective-banner") || document.querySelector("header.topbar");
    var topPx = 68;
    if (anchorEl && typeof anchorEl.getBoundingClientRect === "function") {
      var rect = anchorEl.getBoundingClientRect();
      if (rect.bottom > 0 && rect.bottom < 220) {
        topPx = Math.round(rect.bottom + 12);
      }
    }
    loaderPill.style.top = Math.max(14, Math.min(160, topPx)) + "px";
  }

  function markNavTransfer() {
    try { sessionStorage.setItem(STORAGE_NAV_TRANSFER, String(Date.now())); } catch (e) {}
  }

  function scheduleRAF(fn) {
    if (typeof requestAnimationFrame === "function") {
      loaderRAF = requestAnimationFrame(function () {
        loaderRAF = 0;
        fn();
      });
    } else {
      fn();
    }
  }

  var pageLoader = {
    start: function (pathname, opts) {
      if (!ensureLoaderDOM()) return;
      var o = opts || {};
      var wasLoading = (loaderState === "loading");
      clearLoaderTimers();
      var runID = ++loaderRunID;
      loaderState = "loading";
      loaderBarWrap.setAttribute("data-state", "loading");
      if (document.body) document.body.setAttribute("data-nav-loading", "1");

      var label = o.label || pageLoadLabel(pathname);
      if (loaderPillLabel) loaderPillLabel.textContent = label;

      if (!wasLoading) {
        setLoaderProgress(0.14, true);
        scheduleRAF(function () {
          if (runID !== loaderRunID || loaderState !== "loading") return;
          setLoaderProgress(0.32, false);
        });
      } else {
        setLoaderProgress(Math.max(loaderProgress, 0.28), false);
      }

      loaderTrickleTimer = setInterval(function () {
        if (runID !== loaderRunID || loaderState !== "loading") {
          clearInterval(loaderTrickleTimer);
          loaderTrickleTimer = null;
          return;
        }
        var next = loaderProgress + (0.91 - loaderProgress) * 0.16;
        setLoaderProgress(next, false);
      }, 220);

      if (o.showPill === false) {
        loaderPill.setAttribute("data-visible", "false");
      } else if (loaderPill.getAttribute("data-visible") === "true") {
        positionLoaderPill();
      } else {
        var delayMs = typeof o.pillDelayMs === "number" ? o.pillDelayMs : 85;
        loaderPillTimer = setTimeout(function () {
          loaderPillTimer = null;
          if (runID !== loaderRunID || loaderState !== "loading") return;
          positionLoaderPill();
          loaderPill.setAttribute("data-visible", "true");
        }, delayMs);
      }

      if (o.hard) {
        loaderSafetyTimer = setTimeout(function () {
          loaderSafetyTimer = null;
          if (runID === loaderRunID) pageLoader.cancel();
        }, 15000);
      }
    },
    pulse: function (pathname) {
      if (!ensureLoaderDOM()) return;
      clearLoaderTimers();
      var runID = ++loaderRunID;
      loaderState = "loading";
      if (document.body) document.body.removeAttribute("data-nav-loading");
      loaderPill.setAttribute("data-visible", "false");
      loaderBarWrap.setAttribute("data-state", "loading");
      setLoaderProgress(0.22, true);
      scheduleRAF(function () {
        if (runID !== loaderRunID) return;
        pageLoader.done();
      });
    },
    completeArrival: function () {
      if (!ensureLoaderDOM()) return;
      clearLoaderTimers();
      var runID = ++loaderRunID;
      loaderState = "loading";
      loaderBarWrap.setAttribute("data-state", "loading");
      setLoaderProgress(0.76, true);
      scheduleRAF(function () {
        if (runID !== loaderRunID) return;
        pageLoader.done();
      });
    },
    done: function () {
      clearLoaderTimers();
      if (document.body) document.body.removeAttribute("data-nav-loading");
      if (loaderPill) loaderPill.setAttribute("data-visible", "false");
      if (!loaderBarWrap || loaderState === "idle") return;
      var runID = ++loaderRunID;
      loaderState = "finishing";
      loaderBarWrap.setAttribute("data-state", "finishing");
      setLoaderProgress(1, false);
      loaderHideTimer = setTimeout(function () {
        loaderHideTimer = null;
        if (runID !== loaderRunID) return;
        loaderState = "idle";
        loaderBarWrap.setAttribute("data-state", "idle");
        setLoaderProgress(0, true);
      }, 390);
    },
    cancel: function () {
      clearLoaderTimers();
      ++loaderRunID;
      loaderState = "idle";
      if (document.body) document.body.removeAttribute("data-nav-loading");
      if (loaderPill) loaderPill.setAttribute("data-visible", "false");
      if (loaderBarWrap) loaderBarWrap.setAttribute("data-state", "idle");
      setLoaderProgress(0, true);
    },
    state: function () {
      return {
        state: loaderState,
        progress: loaderProgress,
        pillVisible: !!(loaderPill && loaderPill.getAttribute("data-visible") === "true"),
        label: loaderPillLabel ? (loaderPillLabel.textContent || "") : ""
      };
    }
  };

  function animateMainEnter(mainEl) {
    if (!mainEl || !mainEl.classList) return;
    mainEl.classList.add("is-page-entering");
    var cleaned = false;
    function cleanup() {
      if (cleaned) return;
      cleaned = true;
      mainEl.classList.remove("is-page-entering");
      mainEl.removeEventListener("animationend", onEnd);
    }
    function onEnd(ev) {
      if (ev && ev.target !== mainEl) return;
      cleanup();
    }
    mainEl.addEventListener("animationend", onEnd);
    setTimeout(cleanup, 300);
  }

  function isStepViewerPath(pathname) {
    if (!pathname || pathname.indexOf("/s/") !== 0) return false;
    var id = pathname.slice(3);
    if (!id || id.indexOf("/") >= 0) return false;
    var low = id.toLowerCase();
    if (low.slice(-5) === ".json" || low.slice(-3) === ".md") return false;
    return true;
  }

  function isSoftNavPath(pathname) {
    if (!pathname) return false;
    if (pathname === "/" || pathname === "/app/dashboard" || pathname === "/app/runs" || pathname === "/app/steps" || pathname === "/app/sessions" || pathname === "/app/plugins" || pathname === "/app/settings") {
      return true;
    }
    if (pathname.indexOf("/app/sessions/") === 0) {
      var rest = pathname.slice("/app/sessions/".length);
      return rest.length > 0 && rest !== "delete" && rest.indexOf("/") < 0;
    }
    if (isStepViewerPath(pathname)) return true;
    if (window.__step23CloudNav && typeof window.__step23CloudNav.isExtraSoftNavPath === "function" && window.__step23CloudNav.isExtraSoftNavPath(pathname)) {
      return true;
    }
    return false;
  }

  function isSoftNavRedirectOnlyPath(pathname) {
    if (!pathname) return false;
    if (pathname === "/app") return true;
    if (window.__step23CloudNav && typeof window.__step23CloudNav.isExtraRedirectPath === "function" && window.__step23CloudNav.isExtraRedirectPath(pathname)) return true;
    if (pathname.indexOf("/app/runs/") === 0) {
      var runRest = pathname.slice("/app/runs/".length);
      return runRest.length > 0 && runRest !== "delete" && runRest.indexOf("/") < 0;
    }
    if (pathname.indexOf("/app/steps/") === 0) {
      var stepRest = pathname.slice("/app/steps/".length);
      return stepRest.length > 0 && stepRest !== "delete" && stepRest.indexOf("/") < 0;
    }
    if (pathname.indexOf("/runs/") === 0 && pathname.slice(-5) === "/view") {
      var mid = pathname.slice("/runs/".length, pathname.length - 5);
      return mid.length > 0 && mid.indexOf("/") < 0;
    }
    return false;
  }

  function isSoftNavShareMintPath(pathname) {
    if (!pathname) return false;
    return pathname.indexOf("/app/runs/") === 0 || pathname.indexOf("/app/steps/") === 0 || pathname.indexOf("/runs/") === 0;
  }

  function isSoftNavURLObj(u) {
    if (!u || u.origin !== location.origin) return false;
    if (!isSoftNavPath(u.pathname)) return false;
    var fmt = u.searchParams ? (u.searchParams.get("format") || "").toLowerCase() : "";
    if (fmt === "csv" || fmt === "json") return false;
    return true;
  }

  function isSoftNavTargetURLObj(u) {
    if (!u || u.origin !== location.origin) return false;
    if (!isSoftNavPath(u.pathname) && !isSoftNavRedirectOnlyPath(u.pathname)) return false;
    var fmt = u.searchParams ? (u.searchParams.get("format") || "").toLowerCase() : "";
    if (fmt === "csv" || fmt === "json") return false;
    return true;
  }

  function withPreservedHash(finalURL, requestedHash) {
    if (!requestedHash) return finalURL;
    try {
      var fu = new URL(finalURL, location.origin);
      if (!fu.hash) fu.hash = requestedHash;
      return fu.href;
    } catch (e) {
      return finalURL;
    }
  }

  function normalizeCacheKey(rawURL) {
    try {
      var u = new URL(rawURL, location.origin);
      return u.pathname + u.search;
    } catch (e) {
      return "";
    }
  }

  function clearSoftCache() {
    softCacheKeys = [];
    softCacheMap = Object.create(null);
  }

  function isLiveDynamicSoftPath(pathname) {
    if (!pathname) return false;
    if (
      pathname === "/" ||
      pathname === "/app/dashboard" ||
      pathname === "/app/runs" ||
      pathname === "/app/steps" ||
      pathname === "/app/sessions" ||
      pathname.indexOf("/app/sessions/") === 0
    ) {
      return true;
    }
    if (window.__step23CloudNav && typeof window.__step23CloudNav.isExtraDynamicPath === "function" && window.__step23CloudNav.isExtraDynamicPath(pathname)) {
      return true;
    }
    return false;
  }

  function markDynamicSoftCacheStale() {
    var staleTS = Date.now() - CACHE_FRESH_MS - 1;
    for (var i = 0; i < softCacheKeys.length; i++) {
      var k = softCacheKeys[i];
      var entry = softCacheMap[k];
      if (!entry) continue;
      var path = "";
      try { path = new URL(entry.finalURL || k, location.origin).pathname; } catch (e) {}
      if (isLiveDynamicSoftPath(path) && entry.ts > staleTS) {
        entry.ts = staleTS;
      }
    }
  }

  function putSoftCache(rawURL, finalURL, html) {
    if (!html || html.length > CACHE_MAX_HTML_BYTES) return;
    var rawPath = "";
    try { rawPath = new URL(rawURL, location.origin).pathname; } catch (e) {}
    var key = (!rawPath || isSoftNavShareMintPath(rawPath) || isSoftNavRedirectOnlyPath(rawPath)) ? "" : normalizeCacheKey(rawURL);
    if (key) {
      var existingIdx = softCacheKeys.indexOf(key);
      if (existingIdx >= 0) softCacheKeys.splice(existingIdx, 1);
      softCacheKeys.push(key);
      softCacheMap[key] = {html: html, finalURL: finalURL || rawURL, ts: Date.now()};
    }
    var finalKey = normalizeCacheKey(finalURL);
    if (finalKey && finalKey !== key) {
      var fIdx = softCacheKeys.indexOf(finalKey);
      if (fIdx >= 0) softCacheKeys.splice(fIdx, 1);
      softCacheKeys.push(finalKey);
      softCacheMap[finalKey] = {html: html, finalURL: finalURL, ts: Date.now()};
    }
    while (softCacheKeys.length > CACHE_MAX) {
      var oldest = softCacheKeys.shift();
      delete softCacheMap[oldest];
    }
  }

  function getSoftCache(rawURL) {
    var key = normalizeCacheKey(rawURL);
    if (!key) return null;
    var entry = softCacheMap[key];
    if (!entry) return null;
    if (Date.now() - entry.ts > CACHE_TTL_MS) {
      delete softCacheMap[key];
      var idx = softCacheKeys.indexOf(key);
      if (idx >= 0) softCacheKeys.splice(idx, 1);
      return null;
    }
    return entry;
  }

  function recordKnownExternalScripts() {
    var scripts = document.querySelectorAll("script[src]");
    for (var i = 0; i < scripts.length; i++) {
      try {
        var u = new URL(scripts[i].getAttribute("src"), location.origin);
        loadedExternalScripts[u.pathname] = true;
      } catch (e) {}
    }
  }

  function ensureExternalScripts(nextDoc) {
    recordKnownExternalScripts();
    var tags = nextDoc.querySelectorAll("script[src]");
    var pending = [];
    for (var i = 0; i < tags.length; i++) {
      var rawSrc = tags[i].getAttribute("src") || "";
      if (!rawSrc) continue;
      var parsedURL = null;
      try { parsedURL = new URL(rawSrc, location.origin); } catch (e) { parsedURL = null; }
      if (!parsedURL || parsedURL.origin !== location.origin) continue;
      var assetDir = "/app/" + "assets/";
      if (parsedURL.pathname.indexOf(assetDir) !== 0) continue;
      if (loadedExternalScripts[parsedURL.pathname]) continue;
      loadedExternalScripts[parsedURL.pathname] = true;
      pending.push(new Promise(function (resolve) {
        var el = document.createElement("script");
        el.src = parsedURL.pathname + parsedURL.search;
        el.defer = true;
        el.onload = function () { resolve(); };
        el.onerror = function () { resolve(); };
        document.head.appendChild(el);
      }));
    }
    return pending.length ? Promise.all(pending) : Promise.resolve();
  }

  function syncTopbarState(nextDoc, targetPathname) {
    var curHeader = document.querySelector("header.topbar");
    var nextHeader = nextDoc ? nextDoc.querySelector("header.topbar") : null;
    if (!curHeader) return;

    if (nextHeader) {
      if (curHeader.className !== nextHeader.className) {
        curHeader.className = nextHeader.className;
      }
      var curSiteNav = curHeader.querySelector(".site-nav");
      var nextSiteNav = nextHeader.querySelector(".site-nav");
      if (curSiteNav && nextSiteNav && curSiteNav.querySelectorAll("a").length !== nextSiteNav.querySelectorAll("a").length) {
        curSiteNav.parentNode.replaceChild(document.importNode(nextSiteNav, true), curSiteNav);
      }
      var curShareCtrls = curHeader.querySelector(".share-controls");
      if (curShareCtrls && curShareCtrls.parentNode) {
        curShareCtrls.parentNode.removeChild(curShareCtrls);
      }
      var nextShareCtrls = nextHeader.querySelector(".share-controls");
      if (nextShareCtrls) {
        var importedShareCtrls = document.importNode(nextShareCtrls, true);
        var profileAnchor = curHeader.querySelector("[data-profile], #account");
        curHeader.insertBefore(importedShareCtrls, profileAnchor || null);
      }
      var curBanner = document.querySelector(".perspective-banner");
      var nextBanner = nextDoc.querySelector(".perspective-banner");
      if (curBanner && !nextBanner) {
        if (curBanner.parentNode) curBanner.parentNode.removeChild(curBanner);
      } else if (nextBanner) {
        var importedBanner = document.importNode(nextBanner, true);
        if (curBanner && curBanner.parentNode) {
          curBanner.parentNode.replaceChild(importedBanner, curBanner);
        } else if (curHeader.parentNode) {
          curHeader.parentNode.insertBefore(importedBanner, curHeader.nextSibling);
        }
      }
    }

    var activeNavHref = "";
    if (window.__step23CloudNav && typeof window.__step23CloudNav.activeNavHref === "function") {
      activeNavHref = window.__step23CloudNav.activeNavHref(targetPathname) || "";
    }
    if (!activeNavHref) {
      if (targetPathname === "/" || targetPathname === "/app" || targetPathname === "/app/dashboard") activeNavHref = "/app/dashboard";
      else if (targetPathname === "/app/sessions" || targetPathname.indexOf("/app/sessions/") === 0) activeNavHref = "/app/sessions";
      else if (targetPathname === "/app/runs" || targetPathname === "/app/steps") activeNavHref = "/app/runs";
      else if (targetPathname === "/app/plugins") activeNavHref = "/app/plugins";
      else if (targetPathname === "/app/settings") activeNavHref = "/app/settings";
    }

    var navLinks = curHeader.querySelectorAll(".site-nav a");
    for (var i = 0; i < navLinks.length; i++) {
      var href = navLinks[i].getAttribute("href") || "";
      var isCur = false;
      if (nextHeader) {
        var matchNext = nextHeader.querySelector('.site-nav a[href="' + href.replace(/"/g, "") + '"]');
        isCur = !!(matchNext && matchNext.getAttribute("aria-current") === "page");
      } else {
        isCur = href === activeNavHref;
      }
      if (isCur) navLinks[i].setAttribute("aria-current", "page");
      else navLinks[i].removeAttribute("aria-current");
    }
    var curNavLink = curHeader.querySelector('.site-nav a[aria-current="page"]');
    var activeNavEl = (curNavLink && curNavLink.parentElement) || curHeader.querySelector(".site-nav");
    if (activeNavEl && typeof window.__step23SyncNavFade === "function") {
      window.__step23SyncNavFade(activeNavEl, true);
    }

    var menu = curHeader.querySelector("#account-menu");
    var avatarBtn = curHeader.querySelector(".avatar-btn");
    if (menu && !menu.hidden) {
      menu.hidden = true;
      if (avatarBtn) avatarBtn.setAttribute("aria-expanded", "false");
    }
    if (menu && nextHeader) {
      var nextMenu = nextHeader.querySelector("#account-menu");
      if (nextMenu) {
        var curItems = menu.querySelectorAll("a[role='menuitem']");
        for (var m = 0; m < curItems.length; m++) {
          var mHref = curItems[m].getAttribute("href") || "";
          var nxtItem = nextMenu.querySelector('a[role="menuitem"][href="' + mHref.replace(/"/g, "") + '"]');
          if (nxtItem && nxtItem.getAttribute("aria-current") === "page") {
            curItems[m].setAttribute("aria-current", "page");
          } else {
            curItems[m].removeAttribute("aria-current");
          }
        }
      }
    }
    if (nextHeader) {
      var curProf = curHeader.querySelector("[data-profile]");
      var nextProf = nextHeader.querySelector("[data-profile]");
      if (curProf && nextProf) {
        var nextEmail = nextProf.getAttribute("data-sl-email") || "";
        var nextName = nextProf.getAttribute("data-sl-name") || "";
        if (nextEmail) curProf.setAttribute("data-sl-email", nextEmail);
        if (nextName) curProf.setAttribute("data-sl-name", nextName);
        else curProf.removeAttribute("data-sl-name");
      }
      if (typeof window.__step23CloudOnSwap === "function") {
        window.__step23CloudOnSwap(nextDoc);
      }
    }
  }

  function isJSONDataScriptTag(scriptEl) {
    if (!scriptEl) return false;
    var stype = (scriptEl.getAttribute("type") || "").toLowerCase().replace(/^\s+|\s+$/g, "");
    if (!stype) return false;
    return stype !== "text/javascript" && stype !== "application/javascript";
  }

  function runBodyInlineScripts(nextDoc) {
    if (!nextDoc || !nextDoc.body) return;
    var scripts = nextDoc.body.querySelectorAll("script");
    for (var i = 0; i < scripts.length; i++) {
      if (scripts[i].getAttribute("src") || isJSONDataScriptTag(scripts[i])) continue;
      var code = scripts[i].textContent || "";
      if (!code) continue;
      if (window.__step23CloudNav && typeof window.__step23CloudNav.skipInlineScript === "function" && window.__step23CloudNav.skipInlineScript(code)) continue;
      if (code.indexOf("var STORAGE_OVERLAY_OFF = ") >= 0 && window.__step23SoftNav) continue;
      if (code.indexOf("window.__step23InitRunsPage = ") >= 0 && window.__step23InitRunsPage) continue;
      if (code.indexOf("window.__step23InitStepPage = ") >= 0 && window.__step23InitStepPage) continue;
      var s = document.createElement("script");
      s.textContent = code;
      document.body.appendChild(s);
      if (s.parentNode) s.parentNode.removeChild(s);
    }
  }

  function userEditingMain() {
    var ae = document.activeElement;
    if (!ae || !ae.closest || !ae.closest("main")) return false;
    var tag = (ae.tagName || "").toLowerCase();
    return tag === "input" || tag === "textarea" || tag === "select";
  }

  function swapDocumentMain(htmlText, finalURL, opts) {
    var parser = new DOMParser();
    var nextDoc = parser.parseFromString(htmlText, "text/html");
    var curMain = document.querySelector("main");
    var nextMain = nextDoc ? nextDoc.querySelector("main") : null;
    var curHeader = document.querySelector("header.topbar");
    var nextHeader = nextDoc ? nextDoc.querySelector("header.topbar") : null;
    if (!curMain || !nextMain || !curHeader || !nextHeader || nextDoc.querySelector("main.gate")) {
      markNavTransfer();
      pageLoader.start("", {hard: true});
      location.assign(finalURL);
      return Promise.resolve(false);
    }
    if (curHeader.querySelector("[data-profile]") && !nextHeader.querySelector("[data-profile]")) {
      markNavTransfer();
      pageLoader.start("", {hard: true});
      location.assign(finalURL);
      return Promise.resolve(false);
    }

    var curFooter = document.querySelector("footer.site-footer");
    var nextFooter = nextDoc.querySelector("footer.site-footer");
    if (curFooter && nextFooter) {
      var curVer = curFooter.getAttribute("data-app-version") || "";
      var nextVer = nextFooter.getAttribute("data-app-version") || "";
      if (curVer && nextVer && curVer !== nextVer) {
        markNavTransfer();
        pageLoader.start("", {hard: true});
        location.assign(finalURL);
        return Promise.resolve(false);
      }
    }

    if (opts && opts.isBackgroundRevalidate && userEditingMain()) {
      return Promise.resolve(false);
    }

    if (typeof window.__step23TeardownStepPage === "function") {
      window.__step23TeardownStepPage();
    }

    var importedMain = document.importNode(nextMain, true);
    var inertScripts = importedMain.querySelectorAll("script");
    for (var sIdx = 0; sIdx < inertScripts.length; sIdx++) {
      if (isJSONDataScriptTag(inertScripts[sIdx])) continue;
      if (inertScripts[sIdx].parentNode) inertScripts[sIdx].parentNode.removeChild(inertScripts[sIdx]);
    }

    var stepCompanionIDs = ["text-sel-pop", "text-pin-hint", "sessiongraph-modal", "step-data"];
    for (var sc = 0; sc < stepCompanionIDs.length; sc++) {
      var oldComp = document.getElementById(stepCompanionIDs[sc]);
      if (oldComp && oldComp.parentNode) oldComp.parentNode.removeChild(oldComp);
    }

    if (nextDoc.title) {
      document.title = nextDoc.title;
    }

    var targetU = null;
    try { targetU = new URL(finalURL, location.origin); } catch (e) {}
    syncTopbarState(nextDoc, targetU ? targetU.pathname : location.pathname);

    curMain.parentNode.replaceChild(importedMain, curMain);
    if (!(opts && opts.isBackgroundRevalidate)) {
      animateMainEnter(importedMain);
    }
    var insertAfterNode = importedMain;
    for (var nc = 0; nc < stepCompanionIDs.length; nc++) {
      var nextComp = nextDoc.getElementById(stepCompanionIDs[nc]);
      if (nextComp && !importedMain.contains(nextComp)) {
        var impComp = document.importNode(nextComp, true);
        importedMain.parentNode.insertBefore(impComp, insertAfterNode.nextSibling);
        insertAfterNode = impComp;
      }
    }
    if (!importedMain.querySelector("#lore-prov-toggle") && document.body) {
      document.body.classList.remove("lore-show-prov");
    }
    if (!importedMain.querySelector("[data-plugin-detail]") && document.documentElement) {
      document.documentElement.classList.remove("has-mp-detail-modal");
    }
    if (!document.getElementById("sessiongraph-modal")) {
      if (document.body) document.body.classList.remove("is-sg-fullscreen");
      if (document.documentElement) document.documentElement.classList.remove("is-sg-fullscreen");
    }
    renderedKey = normalizeCacheKey(finalURL) || normalizeCacheKey(location.href);

    return ensureExternalScripts(nextDoc).then(function () {
      runBodyInlineScripts(nextDoc);
      if (typeof window.__step23InitRunsPage === "function") {
        window.__step23InitRunsPage();
      }
      if (typeof window.__step23InitStepPage === "function") {
        window.__step23InitStepPage();
      }
      if (window.__agentDock && typeof window.__agentDock.rebindPage === "function") {
        window.__agentDock.rebindPage();
      }
      var hashFrag = (opts && opts.hash) || (targetU ? targetU.hash : "");
      if (opts && opts.restoreScroll) {
        window.scrollTo(opts.scrollX || 0, opts.scrollY || 0);
      } else if (hashFrag && hashFrag.length > 1) {
        var hashEl = null;
        try { hashEl = document.getElementById(decodeURIComponent(hashFrag.slice(1))); } catch (e) {}
        if (hashEl && typeof hashEl.scrollIntoView === "function") {
          hashEl.scrollIntoView();
        } else if (opts && opts.scrollTop) {
          window.scrollTo(0, 0);
        }
      } else if (window.__step && typeof window.__step.hasFocusedTarget === "function" && window.__step.hasFocusedTarget()) {
        if (typeof window.__step.scrollFocusedIntoView === "function") {
          window.__step.scrollFocusedIntoView();
        }
      } else if (opts && opts.scrollTop) {
        window.scrollTo(0, 0);
      }
      softStats.swaps++;
      try {
        window.dispatchEvent(new CustomEvent("step23:navigated", {detail: {url: finalURL}}));
      } catch (e) {}
      return true;
    });
  }

  function saveCurrentScrollInHistory() {
    if (!isSoftNavPath(location.pathname)) return;
    try {
      var prev = (history.state && typeof history.state === "object") ? history.state : {};
      var nextState = {};
      for (var k in prev) {
        if (Object.prototype.hasOwnProperty.call(prev, k)) nextState[k] = prev[k];
      }
      nextState.__step23Soft = 1;
      nextState.scrollX = window.scrollX || window.pageXOffset || 0;
      nextState.scrollY = window.scrollY || window.pageYOffset || 0;
      history.replaceState(nextState, "", location.href);
    } catch (e) {}
  }

  function fetchHTMLPage(targetHref, signal) {
    return fetch(targetHref, {
      method: "GET",
      credentials: "same-origin",
      headers: {"Accept": "text/html", "X-Step23-Soft-Nav": "1"},
      signal: signal
    }).then(function (res) {
      var finalURL = res.url || targetHref;
      var parsedFinal = null;
      try { parsedFinal = new URL(finalURL, location.origin); } catch (e) {}
      var ctype = (res.headers.get("Content-Type") || "").toLowerCase();
      if (!res.ok || ctype.indexOf("text/html") < 0 || !isSoftNavURLObj(parsedFinal)) {
        return {hardRedirect: finalURL};
      }
      return res.text().then(function (html) {
        putSoftCache(targetHref, finalURL, html);
        return {html: html, finalURL: finalURL};
      });
    });
  }

  function abortPrefetchKey(key, onlyHover) {
    if (!key) return;
    var entry = inflightPrefetches[key];
    if (!entry || entry.promoted) return;
    if (onlyHover && entry.source !== "hover") return;
    delete inflightPrefetches[key];
    if (entry.controller) {
      try { entry.controller.abort(); } catch (e) {}
      softStats.abortedPrefetches++;
    }
  }

  function abortOtherPrefetches(keepKey, onlyHover) {
    for (var k in inflightPrefetches) {
      if (k === keepKey) continue;
      abortPrefetchKey(k, onlyHover);
    }
  }

  function prefetchSoftURL(rawHref, source) {
    if (navigator.connection && (navigator.connection.saveData || /2g/.test(navigator.connection.effectiveType || ""))) {
      return;
    }
    var u = null;
    try { u = new URL(rawHref, location.origin); } catch (e) {}
    if (!isSoftNavTargetURLObj(u) || isSoftNavShareMintPath(u.pathname)) return;
    if (u.pathname === location.pathname && u.search === location.search) return;
    var key = normalizeCacheKey(u.href);
    if (!key || getSoftCache(u.href)) return;
    var src = source || "manual";
    var existing = inflightPrefetches[key];
    if (existing) {
      if (src === "pointerdown" && existing.source === "hover") {
        existing.source = "pointerdown";
      }
      return;
    }
    if (src === "hover") {
      abortOtherPrefetches(key, true);
    }
    softStats.prefetches++;
    var ctrl = typeof AbortController === "function" ? new AbortController() : null;
    var entry = {
      controller: ctrl,
      source: src,
      promoted: false,
      promise: null
    };
    entry.promise = fetchHTMLPage(u.href, ctrl ? ctrl.signal : undefined).then(
      function (res) {
        if (inflightPrefetches[key] === entry) delete inflightPrefetches[key];
        return {ok: true, value: res};
      },
      function (err) {
        if (inflightPrefetches[key] === entry) delete inflightPrefetches[key];
        return {ok: false, error: err};
      }
    );
    inflightPrefetches[key] = entry;
  }

  function softNavigate(rawHref, options) {
    var opts = options || {};
    var u = null;
    try { u = new URL(rawHref, location.origin); } catch (e) {}
    if (!isSoftNavTargetURLObj(u) || !isSoftNavPath(location.pathname)) {
      markNavTransfer();
      pageLoader.start(u ? u.pathname : "", {hard: true});
      location.assign(rawHref);
      return Promise.resolve(false);
    }

    var targetKey = normalizeCacheKey(u.href);
    if (opts.fromPopState && targetKey === renderedKey) {
      syncTopbarState(null, u.pathname);
      if (opts.restoreScroll) {
        window.scrollTo(opts.scrollX || 0, opts.scrollY || 0);
      }
      return Promise.resolve(true);
    }

    if (activeAbort) {
      try { activeAbort.abort(); } catch (e) {}
      activeAbort = null;
    }
    if (activeRevalidateAbort) {
      try { activeRevalidateAbort.abort(); } catch (e) {}
      activeRevalidateAbort = null;
    }
    var curSeq = ++navSeq;
    var sameURL = !opts.fromPopState && (u.pathname === location.pathname && u.search === location.search);
    var shouldPush = opts.push !== false && !sameURL;

    if (shouldPush) {
      saveCurrentScrollInHistory();
    }

    syncTopbarState(null, u.pathname);

    var canUseCache = !opts.bypassCache && (opts.fromPopState ? (targetKey !== renderedKey) : !sameURL);
    abortOtherPrefetches(canUseCache ? targetKey : "", false);
    var cached = canUseCache ? getSoftCache(u.href) : null;
    if (cached) {
      window.__step23NavInflight = false;
      var mCached = document.querySelector("main");
      if (mCached) {
        mCached.removeAttribute("data-soft-loading");
        mCached.removeAttribute("aria-busy");
      }
      softStats.cacheHits++;
      var cachedFinalWithHash = withPreservedHash(cached.finalURL, u.hash);
      var cachedFinalPath = "";
      try { cachedFinalPath = new URL(cachedFinalWithHash, location.origin).pathname; } catch (e) {}
      pageLoader.pulse(cachedFinalPath || u.pathname);
      if (shouldPush) {
        try { history.pushState({__step23Soft: 1, scrollX: 0, scrollY: 0}, "", cachedFinalWithHash); } catch (e) {}
      }
      var swapPromise = swapDocumentMain(cached.html, cachedFinalWithHash, {
        scrollTop: shouldPush && !opts.restoreScroll,
        restoreScroll: !!opts.restoreScroll,
        scrollX: opts.scrollX || 0,
        scrollY: opts.scrollY || 0,
        hash: u.hash
      });
      if (Date.now() - cached.ts > CACHE_FRESH_MS && !isStepViewerPath(cachedFinalPath)) {
        var revalTarget = cached.finalURL;
        var revalKey = normalizeCacheKey(revalTarget);
        if (!inflightPrefetches[revalKey]) {
          softStats.revalidations++;
          var revalCtrl = typeof AbortController === "function" ? new AbortController() : null;
          activeRevalidateAbort = revalCtrl;
          fetchHTMLPage(revalTarget, revalCtrl ? revalCtrl.signal : undefined).then(function (fresh) {
            if (activeRevalidateAbort === revalCtrl) activeRevalidateAbort = null;
            if (curSeq !== navSeq || !fresh || fresh.hardRedirect || !fresh.html) return;
            if (fresh.html === cached.html) return;
            swapDocumentMain(fresh.html, withPreservedHash(fresh.finalURL, u.hash), {isBackgroundRevalidate: true});
          }).catch(function () {
            if (activeRevalidateAbort === revalCtrl) activeRevalidateAbort = null;
          });
        }
      }
      return swapPromise;
    }

    var curMain = document.querySelector("main");
    if (curMain) {
      curMain.classList.remove("is-page-entering");
      curMain.setAttribute("data-soft-loading", "1");
      curMain.setAttribute("aria-busy", "true");
    }
    window.__step23NavInflight = true;
    pageLoader.start(u.pathname);

    var fetchOutcomePromise = null;
    var pendingPrefetch = canUseCache ? inflightPrefetches[targetKey] : null;
    if (pendingPrefetch && (!pendingPrefetch.controller || !pendingPrefetch.controller.signal || !pendingPrefetch.controller.signal.aborted)) {
      pendingPrefetch.promoted = true;
      activeAbort = pendingPrefetch.controller;
      softStats.prefetchJoins++;
      fetchOutcomePromise = pendingPrefetch.promise;
    } else {
      if (inflightPrefetches[targetKey]) {
        abortPrefetchKey(targetKey, false);
      }
      var controller = typeof AbortController === "function" ? new AbortController() : null;
      activeAbort = controller;
      fetchOutcomePromise = fetchHTMLPage(u.href, controller ? controller.signal : undefined).then(
        function (res) { return {ok: true, value: res}; },
        function (err) { return {ok: false, error: err}; }
      );
    }

    return fetchOutcomePromise.then(function (outcome) {
      if (curSeq !== navSeq) return false;
      activeAbort = null;
      window.__step23NavInflight = false;
      var m = document.querySelector("main");
      if (m) {
        m.removeAttribute("data-soft-loading");
        m.removeAttribute("aria-busy");
      }
      if (!outcome || !outcome.ok) {
        var err = outcome && outcome.error;
        if (err && err.name === "AbortError") {
          pageLoader.cancel();
          return false;
        }
        markNavTransfer();
        pageLoader.start(u.pathname, {hard: true});
        location.assign(u.href);
        return false;
      }
      var result = outcome.value;
      if (!result || result.hardRedirect) {
        markNavTransfer();
        pageLoader.start(u.pathname, {hard: true});
        location.assign((result && result.hardRedirect) || u.href);
        return false;
      }
      var landedURL = withPreservedHash(result.finalURL, u.hash);
      if (shouldPush) {
        try { history.pushState({__step23Soft: 1, scrollX: 0, scrollY: 0}, "", landedURL); } catch (e) {}
      } else if (sameURL && landedURL !== location.href) {
        try { history.replaceState(history.state, "", landedURL); } catch (e) {}
      }
      return swapDocumentMain(result.html, landedURL, {
        scrollTop: (shouldPush || !!opts.scrollTop) && !opts.restoreScroll,
        restoreScroll: !!opts.restoreScroll,
        scrollX: opts.scrollX || 0,
        scrollY: opts.scrollY || 0,
        hash: u.hash
      }).then(function (swapped) {
        if (curSeq === navSeq && swapped) {
          pageLoader.done();
        }
        return swapped;
      });
    });
  }

  function findHardNavAnchor(target) {
    if (!target || !target.closest) return null;
    var a = target.closest("a[href]");
    if (!a) return null;
    if (a.hasAttribute("download")) return null;
    var tgt = a.getAttribute("target");
    if (tgt && tgt !== "_self") return null;
    var rawHref = (a.getAttribute("href") || "").trim();
    if (!rawHref || rawHref.charAt(0) === "#") return null;
    if (/^(javascript|mailto|tel|blob|data):/i.test(rawHref)) return null;
    var u = null;
    try { u = new URL(a.href, location.origin); } catch (e) {}
    if (!u || u.origin !== location.origin) return null;
    if (u.searchParams && (u.searchParams.get("format") || "").toLowerCase() === "csv") return null;
    if (u.pathname === location.pathname && u.search === location.search && u.hash) return null;
    return {el: a, url: u};
  }

  function findEligibleAnchor(target) {
    if (!target || !target.closest) return null;
    var a = target.closest("a[href]");
    if (!a) return null;
    if (a.hasAttribute("download") || a.getAttribute("data-no-soft-nav") === "1") return null;
    var tgt = a.getAttribute("target");
    if (tgt && tgt !== "_self") return null;
    var rawHref = a.getAttribute("href") || "";
    if (!rawHref || rawHref.charAt(0) === "#") return null;
    var u = null;
    try { u = new URL(a.href, location.origin); } catch (e) {}
    if (!isSoftNavTargetURLObj(u)) return null;
    if (u.pathname === location.pathname && u.search === location.search && u.hash) return null;
    return a;
  }

  document.addEventListener("click", function (ev) {
    if (ev.defaultPrevented || ev.button !== 0 || ev.metaKey || ev.ctrlKey || ev.shiftKey || ev.altKey) return;
    if (isSoftNavPath(location.pathname)) {
      var a = findEligibleAnchor(ev.target);
      if (a) {
        ev.preventDefault();
        var sameURL = false;
        var sameStepPage = false;
        try {
          var u = new URL(a.href, location.origin);
          sameURL = (u.pathname === location.pathname && u.search === location.search);
          sameStepPage = isStepViewerPath(u.pathname) && u.pathname === location.pathname && window.__step && typeof window.__step.syncFromURL === "function";
        } catch (e) {}
        if (sameStepPage) {
          try {
            if (!sameURL) history.pushState({__step23Soft: 1, scrollX: 0, scrollY: 0}, "", a.href);
          } catch (e) {}
          window.__step.syncFromURL({ scrollIntoView: true });
          return;
        }
        softNavigate(a.href, {push: !sameURL, bypassCache: sameURL, scrollTop: !sameURL});
        return;
      }
    }
    var hard = findHardNavAnchor(ev.target);
    if (!hard) return;
    var hardPath = hard.url.pathname;
    Promise.resolve().then(function () {
      if (ev.defaultPrevented) return;
      markNavTransfer();
      pageLoader.start(hardPath, {hard: true});
    });
  });

  document.addEventListener("mouseover", function (ev) {
    if (!isSoftNavPath(location.pathname)) return;
    var a = findEligibleAnchor(ev.target);
    if (a === hoverAnchor) return;
    if (hoverTimer) {
      clearTimeout(hoverTimer);
      hoverTimer = null;
    }
    if (hoverAnchor) {
      abortPrefetchKey(normalizeCacheKey(hoverAnchor.href), true);
    }
    hoverAnchor = a;
    if (!a) return;
    hoverTimer = setTimeout(function () {
      hoverTimer = null;
      if (hoverAnchor === a) prefetchSoftURL(a.href, "hover");
    }, PREFETCH_DWELL_MS);
  });

  document.addEventListener("pointerdown", function (ev) {
    if (ev.button !== 0 || ev.metaKey || ev.ctrlKey || ev.shiftKey || ev.altKey) return;
    if (!isSoftNavPath(location.pathname)) return;
    var a = findEligibleAnchor(ev.target);
    if (a) prefetchSoftURL(a.href, "pointerdown");
  });

  document.addEventListener("submit", function (ev) {
    if (ev.defaultPrevented) return;
    var form = ev.target;
    if (!form || !form.tagName || form.tagName.toLowerCase() !== "form") return;
    var method = (form.getAttribute("method") || "get").toLowerCase();
    if (method !== "get") {
      clearSoftCache();
      var postTarget = form.getAttribute("target");
      if (!postTarget || postTarget === "_self") {
        var postAct = form.getAttribute("action") || location.pathname;
        var postPath = location.pathname;
        try { postPath = new URL(postAct, location.origin).pathname; } catch (e) {}
        Promise.resolve().then(function () {
          if (ev.defaultPrevented) return;
          markNavTransfer();
          pageLoader.start(postPath, {hard: true});
        });
      }
      return;
    }
    if (!isSoftNavPath(location.pathname)) return;
    var actionRaw = form.getAttribute("action") || location.pathname;
    var actionURL = null;
    try { actionURL = new URL(actionRaw, location.origin); } catch (e) {}
    if (!actionURL || actionURL.origin !== location.origin || !isSoftNavPath(actionURL.pathname)) return;

    var fd = null;
    try {
      fd = ev.submitter ? new FormData(form, ev.submitter) : new FormData(form);
    } catch (e) {
      fd = new FormData(form);
      if (ev.submitter && ev.submitter.name) {
        fd.append(ev.submitter.name, ev.submitter.value || "");
      }
    }
    var params = new URLSearchParams();
    fd.forEach(function (val, key) {
      if (typeof val === "string") params.append(key, val);
    });
    if ((params.get("format") || "").toLowerCase() === "csv") return;

    actionURL.search = params.toString();
    ev.preventDefault();
    var sameTarget = (actionURL.pathname === location.pathname && actionURL.search === location.search);
    softNavigate(actionURL.href, {push: !sameTarget, bypassCache: true, scrollTop: true});
  });

  window.addEventListener("popstate", function (ev) {
    if (!isSoftNavPath(location.pathname)) return;
    if (isStepViewerPath(location.pathname) && window.__step && window.__step.shareID === location.pathname.slice(3) && typeof window.__step.syncFromURL === "function") {
      renderedKey = normalizeCacheKey(location.href);
      window.__step.syncFromURL();
      return;
    }
    var st = (ev && ev.state && typeof ev.state === "object") ? ev.state : null;
    softNavigate(location.href, {
      push: false,
      fromPopState: true,
      restoreScroll: !!st,
      scrollX: st ? (st.scrollX || 0) : 0,
      scrollY: st ? (st.scrollY || 0) : 0
    });
  });

  window.addEventListener("step23:live", function (ev) {
    var d = ev && ev.detail;
    if (d && d.reason && d.reason !== "snapshot") {
      markDynamicSoftCacheStale();
    }
  });

  window.addEventListener("pageshow", function (ev) {
    if (ev && ev.persisted) {
      pageLoader.cancel();
      var m = document.querySelector("main");
      if (m) {
        m.removeAttribute("data-soft-loading");
        m.removeAttribute("aria-busy");
      }
    }
  });

  if (isSoftNavPath(location.pathname)) {
    renderedKey = normalizeCacheKey(location.href);
    putSoftCache(location.href, location.href, "<!DOCTYPE html>" + document.documentElement.outerHTML);
    saveCurrentScrollInHistory();
  }

  (function () {
    try {
      var rawTs = sessionStorage.getItem(STORAGE_NAV_TRANSFER);
      if (rawTs) {
        sessionStorage.removeItem(STORAGE_NAV_TRANSFER);
        var age = Date.now() - Number(rawTs);
        if (age >= 0 && age < 4000) {
          pageLoader.completeArrival();
        }
      }
    } catch (e) {}
  })();

  window.__step23PageLoader = pageLoader;

  window.__step23SoftNav = {
    navigate: softNavigate,
    prefetch: prefetchSoftURL,
    clearCache: clearSoftCache,
    isSoftNavPath: isSoftNavPath,
    stats: function () {
      return {
        swaps: softStats.swaps,
        cacheHits: softStats.cacheHits,
        prefetches: softStats.prefetches,
        prefetchJoins: softStats.prefetchJoins,
        abortedPrefetches: softStats.abortedPrefetches,
        revalidations: softStats.revalidations
      };
    }
  };

})();
