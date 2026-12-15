"use strict";

(function () {
  const bridge = window.step23Desktop;
  if (!bridge) return;

  const connPill = document.getElementById("conn-pill");
  const connLabel = document.getElementById("conn-label");

  const hideOverlayEl = document.getElementById("pref-hide-overlay");
  const openAtLoginEl = document.getElementById("pref-open-at-login");
  const enableRemoteLaunchesEl = document.getElementById("pref-enable-remote-launches");
  const openAtLoginDescEl = document.getElementById("open-at-login-desc");
  const openLoginItemsBtn = document.getElementById("btn-open-login-items");
  const showLogoEl = document.getElementById("pref-show-logo");
  const showProgressEl = document.getElementById("pref-show-progress");
  const askIn23stepEl = document.getElementById("pref-ask-in-23step");
  const askIn23stepTimeoutEl = document.getElementById("pref-ask-in-23step-timeout");
  const valAskIn23stepTimeout = document.getElementById("val-ask-in-23step-timeout");
  const askIn23stepDependentEls = Array.from(document.querySelectorAll("[data-ask-in-23step-dependent]"));
  const commitReadyEl = document.getElementById("pref-commit-ready");
  const autoLaunchCommitEl = document.getElementById("pref-auto-launch-commit-actions");
  const panelWidthEl = document.getElementById("pref-panel-width");
  const valPanelWidth = document.getElementById("val-panel-width");
  const dockDisplayEl = document.getElementById("pref-dock-display");
  const dockDisplayDesc = document.getElementById("dock-display-desc");
  const nextDisplayBtn = document.getElementById("btn-next-display");
  const displayMapEl = document.getElementById("display-map");
  const dockEdgeButtons = Array.from(document.querySelectorAll("[data-dock-edge-btn]"));
  const resetDockPosBtn = document.getElementById("btn-reset-dock-pos");
  const dockLockedEl = document.getElementById("pref-dock-locked");
  const notifyPrivateEl = document.getElementById("pref-notify-private");
  const notifyBackgroundEl = document.getElementById("pref-notify-background");
  const notifyPluginsEl = document.getElementById("pref-notify-plugins");
  const notifySquadsEl = document.getElementById("pref-notify-squads");
  const notifyTeamsEl = document.getElementById("pref-notify-teams");
  const modeNotifyStartEl = document.getElementById("mode-notify-start");
  const modeNotifyQuestionEl = document.getElementById("mode-notify-question");
  const modeNotifyDoneEl = document.getElementById("mode-notify-done");
  const modeNotifyScreenshotsEl = document.getElementById("mode-notify-screenshots");
  const stagePulseEl = document.getElementById("pref-stage-pulse");
  const pulseDurEl = document.getElementById("pref-pulse-dur");
  const valPulseDur = document.getElementById("val-pulse-dur");
  const blurRadiusEl = document.getElementById("pref-blur-radius");
  const valBlurRadius = document.getElementById("val-blur-radius");
  const startFlashEl = document.getElementById("pref-start-flash");
  const questionFlashEl = document.getElementById("pref-question-flash");
  const questionSurfaceFlashEl = document.getElementById("pref-question-surface-flash");
  const doneFlashEl = document.getElementById("pref-done-flash");
  const flashCountEl = document.getElementById("pref-flash-count");
  const valFlashCount = document.getElementById("val-flash-count");
  const flashSpeedEl = document.getElementById("pref-flash-speed");
  const valFlashSpeed = document.getElementById("val-flash-speed");
  const shotBlinkEl = document.getElementById("pref-shot-blink");
  const shotPopupEl = document.getElementById("pref-shot-popup");
  const startPopupsEl = document.getElementById("pref-start-popups");
  const questionPopupsEl = document.getElementById("pref-question-popups");
  const donePopupsEl = document.getElementById("pref-done-popups");
  const screenshotPopupsEl = document.getElementById("pref-screenshot-popups");
  const bgShotPopupEl = document.getElementById("pref-bg-shot-popup");
  const shotSecEl = document.getElementById("pref-shot-sec");
  const valShotSec = document.getElementById("val-shot-sec");
  const doneSecEl = document.getElementById("pref-done-sec");
  const valDoneSec = document.getElementById("val-done-sec");
  const presetSummaryEl = document.getElementById("notif-preset-summary");
  const presetButtons = Array.from(document.querySelectorAll("[data-notif-preset]"));
  const autoUpdateEl = document.getElementById("pref-auto-update");
  const resetBlinkBtns = Array.from(document.querySelectorAll("[data-reset-blink], #btn-reset-blink"));
  const tabButtons = Array.from(document.querySelectorAll("[data-settings-tab]"));
  const tabPanels = Array.from(document.querySelectorAll("[data-settings-panel]"));
  const jumpTabButtons = Array.from(document.querySelectorAll("[data-jump-tab]"));
  const popupDependentEls = Array.from(document.querySelectorAll("[data-popup-dependent]"));
  const shotPopupDependentEls = Array.from(document.querySelectorAll("[data-shot-popup-dependent]"));
  const tabUpdatesDot = document.getElementById("tab-updates-dot");
  const updVersionBadge = document.getElementById("upd-version-badge");
  const updStatusText = document.getElementById("upd-status-text");
  const updSkippedRow = document.getElementById("upd-skipped-row");
  const updSkippedText = document.getElementById("upd-skipped-text");
  const clearSkipBtn = document.getElementById("btn-clear-skip");
  const restartApplyBtn = document.getElementById("btn-restart-apply");
  const checkUpdatesBtn = document.getElementById("btn-check-updates");

  const previewDot = document.getElementById("preview-dot");
  const previewCaption = document.getElementById("preview-caption");

  const connForm = document.getElementById("conn-form");
  const cfgApi = document.getElementById("cfg-api");
  const cfgApp = document.getElementById("cfg-app");
  const cfgToken = document.getElementById("cfg-token");
  const createKeyBtn = document.getElementById("btn-create-key");
  const oauthLoginBtn = document.getElementById("btn-oauth-login");
  const oauthStatusDesc = document.getElementById("oauth-status-desc");
  const cfgHostnameBadge = document.getElementById("cfg-hostname-badge");
  const connSavedNote = document.getElementById("conn-saved-note");

  let activeTabName = "general";
  let userSelectedTab = false;
  let initialTabAutoApplied = false;
  let currentDockEdge = "right";
  let currentDockOffsetPct = 50;
  let currentDockDisplayId = "";
  let currentDisplays = [];
  let currentActiveDisplayId = "";
  let currentDisplayDisconnected = false;
  let currentLoginItemSupported = true;

  function sanitizeDockDisplayId(raw) {
    if (raw === null || raw === undefined) return "";
    if (typeof raw === "number") {
      if (!Number.isFinite(raw)) return "";
      const s = String(Math.trunc(raw));
      return /^-?\d{1,24}$/.test(s) ? s : "";
    }
    const s = String(raw).trim();
    if (!s) return "";
    const low = s.toLowerCase();
    if (low === "primary" || low === "auto") return "";
    return /^-?\d{1,24}$/.test(s) ? s : "";
  }

  function computeDisplayMapTiles(displays) {
    if (!Array.isArray(displays) || displays.length === 0) return [];
    const canvasW = 440;
    const canvasH = 108;
    const pad = 10;
    let minX = Infinity;
    let minY = Infinity;
    let maxX = -Infinity;
    let maxY = -Infinity;
    for (let i = 0; i < displays.length; i++) {
      const d = displays[i];
      const b = (d && d.bounds) || (d && d.workArea) || { x: 0, y: 0, width: 1280, height: 800 };
      if (b.x < minX) minX = b.x;
      if (b.y < minY) minY = b.y;
      if (b.x + b.width > maxX) maxX = b.x + b.width;
      if (b.y + b.height > maxY) maxY = b.y + b.height;
    }
    const totalW = Math.max(1, maxX - minX);
    const totalH = Math.max(1, maxY - minY);
    const scale = Math.min((canvasW - pad * 2) / totalW, (canvasH - pad * 2) / totalH);
    const offX = (canvasW - totalW * scale) / 2;
    const offY = (canvasH - totalH * scale) / 2;
    return displays.map((d) => {
      const b = (d && d.bounds) || (d && d.workArea) || { x: 0, y: 0, width: 1280, height: 800 };
      const xPx = offX + (b.x - minX) * scale;
      const yPx = offY + (b.y - minY) * scale;
      const wPx = Math.max(24, b.width * scale);
      const hPx = Math.max(24, b.height * scale);
      return {
        ...d,
        leftPct: Math.round((xPx / canvasW) * 10000) / 100,
        topPct: Math.round((yPx / canvasH) * 10000) / 100,
        widthPct: Math.round((wPx / canvasW) * 10000) / 100,
        heightPct: Math.round((hPx / canvasH) * 10000) / 100,
      };
    });
  }

  function resolveActiveDisplayIdForSelection() {
    if (!Array.isArray(currentDisplays) || currentDisplays.length === 0) {
      return currentActiveDisplayId || "";
    }
    if (currentDockDisplayId) {
      const match = currentDisplays.find((d) => String(d.id) === currentDockDisplayId);
      if (match) return String(match.id);
    }
    const primary = currentDisplays.find((d) => d.isPrimary) || currentDisplays[0];
    return primary ? String(primary.id) : "";
  }

  function renderDisplayPicker() {
    const displays = Array.isArray(currentDisplays) ? currentDisplays : [];
    const activeId = resolveActiveDisplayIdForSelection();
    currentActiveDisplayId = activeId;
    const isDisconnected =
      !!currentDockDisplayId &&
      displays.length > 0 &&
      !displays.some((d) => String(d.id) === currentDockDisplayId);
    currentDisplayDisconnected = isDisconnected;

    if (dockDisplayEl) {
      dockDisplayEl.innerHTML = "";
      const autoOpt = document.createElement("option");
      autoOpt.value = "";
      autoOpt.textContent = "Primary display (Auto)";
      dockDisplayEl.appendChild(autoOpt);

      for (let i = 0; i < displays.length; i++) {
        const d = displays[i];
        const opt = document.createElement("option");
        opt.value = String(d.id);
        opt.textContent = d.label || d.shortLabel || `Display ${i + 1}`;
        dockDisplayEl.appendChild(opt);
      }

      if (isDisconnected) {
        const offOpt = document.createElement("option");
        offOpt.value = currentDockDisplayId;
        offOpt.textContent = "Saved monitor (disconnected — using Primary)";
        dockDisplayEl.appendChild(offOpt);
      }

      dockDisplayEl.value = currentDockDisplayId;
    }

    if (nextDisplayBtn) {
      nextDisplayBtn.hidden = displays.length <= 1;
    }

    if (dockDisplayDesc) {
      if (isDisconnected) {
        dockDisplayDesc.textContent =
          "Your saved monitor is disconnected — temporarily showing on Primary. It will move back automatically when reconnected.";
      } else if (displays.length > 1) {
        dockDisplayDesc.textContent =
          "Choose which monitor displays the floating overlay, or click a screen below.";
      } else if (displays.length === 1) {
        const d0 = displays[0];
        const info = d0.name
          ? `${d0.name}${d0.resolution ? ` (${d0.resolution})` : ""}`
          : "Primary display";
        dockDisplayDesc.textContent = `Showing on ${info}. Connect another monitor to move the widget.`;
      } else {
        dockDisplayDesc.textContent = "Choose which monitor displays the floating overlay.";
      }
    }

    if (displayMapEl) {
      if (displays.length <= 1) {
        displayMapEl.hidden = true;
        displayMapEl.innerHTML = "";
      } else {
        displayMapEl.hidden = false;
        displayMapEl.innerHTML = "";
        const tiles = computeDisplayMapTiles(displays);
        for (let i = 0; i < tiles.length; i++) {
          const t = tiles[i];
          const isAct = String(t.id) === activeId;
          const btn = document.createElement("button");
          btn.type = "button";
          btn.className = "display-tile" + (isAct ? " is-active" : "");
          btn.setAttribute("data-display-tile-id", String(t.id));
          btn.setAttribute("aria-pressed", isAct ? "true" : "false");
          btn.title = t.label || t.shortLabel || `Display ${t.index || i + 1}`;
          btn.style.setProperty("--tile-x", t.leftPct + "%");
          btn.style.setProperty("--tile-y", t.topPct + "%");
          btn.style.setProperty("--tile-w", t.widthPct + "%");
          btn.style.setProperty("--tile-h", t.heightPct + "%");

          const head = document.createElement("div");
          head.className = "display-tile-head";
          const idxEl = document.createElement("span");
          idxEl.className = "display-tile-idx";
          idxEl.textContent = String(t.index || i + 1);
          head.appendChild(idxEl);
          if (t.isPrimary) {
            const tag = document.createElement("span");
            tag.className = "display-tile-tag";
            tag.textContent = "Primary";
            head.appendChild(tag);
          }
          btn.appendChild(head);

          const nameEl = document.createElement("span");
          nameEl.className = "display-tile-name";
          nameEl.textContent = t.name || `Display ${t.index || i + 1}`;
          btn.appendChild(nameEl);

          if (t.resolution) {
            const resEl = document.createElement("span");
            resEl.className = "display-tile-res";
            resEl.textContent = t.resolution;
            btn.appendChild(resEl);
          }

          if (isAct) {
            const dockBar = document.createElement("span");
            dockBar.className = "display-tile-dock-bar";
            dockBar.setAttribute("data-edge", sanitizeDockEdge(currentDockEdge));
            dockBar.setAttribute("aria-hidden", "true");
            btn.appendChild(dockBar);
          }

          btn.addEventListener("click", () => {
            currentDockDisplayId = sanitizeDockDisplayId(t.id);
            renderDisplayPicker();
            pushPreferenceUpdate(true);
          });

          displayMapEl.appendChild(btn);
        }
      }
    }
  }

  function sanitizeDockEdge(raw) {
    const s = String(raw || "").trim().toLowerCase();
    return s === "left" || s === "top" || s === "bottom" ? s : "right";
  }

  function clampDockOffsetPct(raw, fallback) {
    const fb = typeof fallback === "number" ? fallback : 50;
    const n = Number(raw);
    if (!Number.isFinite(n)) return fb;
    return Math.round(Math.min(100, Math.max(0, n)) * 10) / 10;
  }

  function syncDockEdgeButtons(edge) {
    const target = sanitizeDockEdge(edge);
    dockEdgeButtons.forEach((btn) => {
      const isAct = btn.getAttribute("data-dock-edge-btn") === target;
      btn.classList.toggle("is-active", isAct);
      btn.setAttribute("aria-pressed", isAct ? "true" : "false");
    });
  }

  function setActiveTab(name, opts) {
    const normalized = String(name || "").trim().toLowerCase() === "popups" ? "notifications" : name;
    const valid = tabButtons.some((btn) => btn.getAttribute("data-settings-tab") === normalized);
    const target = valid ? normalized : "general";
    activeTabName = target;
    if (opts && opts.userInitiated) {
      userSelectedTab = true;
    }
    tabButtons.forEach((btn) => {
      const isAct = btn.getAttribute("data-settings-tab") === target;
      btn.classList.toggle("is-active", isAct);
      btn.setAttribute("aria-selected", isAct ? "true" : "false");
      btn.tabIndex = isAct ? 0 : -1;
    });
    tabPanels.forEach((panel) => {
      const isAct = panel.getAttribute("data-settings-panel") === target;
      panel.hidden = !isAct;
    });
  }

  tabButtons.forEach((btn, idx) => {
    btn.addEventListener("click", () => {
      const name = btn.getAttribute("data-settings-tab");
      if (name) setActiveTab(name, { userInitiated: true });
    });
    btn.addEventListener("keydown", (e) => {
      let nextIdx = -1;
      if (e.key === "ArrowRight") nextIdx = (idx + 1) % tabButtons.length;
      else if (e.key === "ArrowLeft") nextIdx = (idx - 1 + tabButtons.length) % tabButtons.length;
      else if (e.key === "Home") nextIdx = 0;
      else if (e.key === "End") nextIdx = tabButtons.length - 1;
      if (nextIdx >= 0) {
        e.preventDefault();
        const nextBtn = tabButtons[nextIdx];
        const nextName = nextBtn && nextBtn.getAttribute("data-settings-tab");
        if (nextName) {
          setActiveTab(nextName, { userInitiated: true });
          nextBtn.focus();
        }
      }
    });
  });

  jumpTabButtons.forEach((btn) => {
    btn.addEventListener("click", () => {
      const target = btn.getAttribute("data-jump-tab");
      if (target) setActiveTab(target, { userInitiated: true });
    });
  });

  if (tabButtons.length > 0) {
    const rawHashTab = String(window.location.hash || "").replace(/^#/, "").trim().toLowerCase();
    const hashTab = rawHashTab === "popups" ? "notifications" : rawHashTab;
    const hasHashTab =
      !!hashTab && tabButtons.some((btn) => btn.getAttribute("data-settings-tab") === hashTab);
    setActiveTab(hasHashTab ? hashTab : activeTabName, hasHashTab ? { userInitiated: true } : undefined);
  }

  function renderConnBadge(state, detail) {
    connPill.setAttribute("data-state", state || "idle");
    if (state === "live") {
      connLabel.textContent = "Connected · Live";
    } else if (state === "needs_token") {
      connLabel.textContent = "API Key Required";
    } else if (state === "unauthorized") {
      connLabel.textContent = "Unauthorized";
    } else if (state === "connecting" || state === "reconnecting") {
      connLabel.textContent = "Reconnecting…";
    } else {
      connLabel.textContent = detail || "Disconnected";
    }
  }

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

  function detectNotificationPreset(p) {
    const popMaster = p.shotPopupEnabled !== false;
    const sp = popMaster && p.startPopupsEnabled === true;
    const qp = popMaster && p.questionPopupsEnabled !== false;
    const dp = popMaster && p.donePopupsEnabled === true;
    const shp = popMaster && p.screenshotPopupsEnabled !== false;
    const sf = p.startFlashEnabled !== false;
    const qf = p.questionFlashEnabled !== false;
    const df = p.doneFlashEnabled !== false;
    const shf = p.shotBlinkEnabled !== false;
    if (!sp && !qp && !dp && !shp && !sf && !qf && !df && !shf) return "quiet";
    if (sp && qp && dp && shp && sf && qf && df && shf) return "all";
    if (!sp && qp && !dp && shp && !sf && qf && !df && shf) return "question_shot";
    return "custom";
  }

  function formatNotificationSummary(p) {
    const preset = detectNotificationPreset(p);
    if (preset === "all") return "All";
    if (preset === "question_shot") return "Questions & Screenshots";
    if (preset === "quiet") return "Quiet";
    const popMaster = p.shotPopupEnabled !== false;
    const sp = popMaster && p.startPopupsEnabled === true;
    const qp = popMaster && p.questionPopupsEnabled !== false;
    const dp = popMaster && p.donePopupsEnabled === true;
    const shp = popMaster && p.screenshotPopupsEnabled !== false;
    const sf = p.startFlashEnabled !== false;
    const qf = p.questionFlashEnabled !== false;
    const df = p.doneFlashEnabled !== false;
    const shf = p.shotBlinkEnabled !== false;
    if (!sp && qp && !dp && shp && sf && qf && df && shf) return "Default";
    const anyPop = sp || qp || dp || shp;
    const anyFlash = sf || qf || df || shf;
    if (!anyPop && anyFlash) return "Custom · Blinks only";
    if (anyPop && !anyFlash) return "Custom · Popups only";
    const active = [];
    if (sp || sf) active.push("Start");
    if (qp || qf) active.push("Questions");
    if (dp || df) active.push("Done");
    if (shp || shf) active.push("Shots");
    return active.length > 0 ? "Custom · " + active.join(", ") : "Quiet";
  }

  function updateEventModeBadge(el, popOn, flashOn) {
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
  }

  function syncEventNotifToggles(p) {
    const popMaster = p.shotPopupEnabled !== false;
    const sp = popMaster && p.startPopupsEnabled === true;
    const sf = p.startFlashEnabled !== false;
    updateEventModeBadge(modeNotifyStartEl, sp, sf);

    const qp = popMaster && p.questionPopupsEnabled !== false;
    const qf = p.questionFlashEnabled !== false;
    updateEventModeBadge(modeNotifyQuestionEl, qp, qf);

    const dp = popMaster && p.donePopupsEnabled === true;
    const df = p.doneFlashEnabled !== false;
    updateEventModeBadge(modeNotifyDoneEl, dp, df);

    const shp = popMaster && p.screenshotPopupsEnabled !== false;
    const shf = p.shotBlinkEnabled !== false;
    updateEventModeBadge(modeNotifyScreenshotsEl, shp, shf);

    popupDependentEls.forEach((el) => {
      el.classList.toggle("is-popups-muted", !popMaster);
    });
    shotPopupDependentEls.forEach((el) => {
      el.classList.toggle("is-popups-muted", !shp);
    });
  }

  function syncPresetChips(p) {
    const activePreset = detectNotificationPreset(p);
    presetButtons.forEach((btn) => {
      const name = btn.getAttribute("data-notif-preset");
      const isAct = name === activePreset;
      btn.classList.toggle("is-active", isAct);
      btn.setAttribute("aria-pressed", isAct ? "true" : "false");
    });
    if (presetSummaryEl) {
      presetSummaryEl.textContent = formatNotificationSummary(p);
    }
    syncEventNotifToggles(p);
  }

  function applyPreviewCssVars(p) {
    const root = document.documentElement;
    const radius = Number(p.blurRadiusPx) || 0;
    const scale = (1.15 + (radius / 16) * 0.65).toFixed(2);
    root.style.setProperty("--dot-blur-radius", radius + "px");
    root.style.setProperty("--dot-blur-scale", scale);
    root.style.setProperty("--stage-pulse-duration", (Number(p.stagePulseDurationSec) || 2.3) + "s");
    root.style.setProperty("--flash-step-duration", (Number(p.flashSpeedMs) || 560) + "ms");
    root.style.setProperty("--flash-iterations", String(p.flashCount || 3));
    previewDot.classList.toggle("no-pulse", !p.stagePulseEnabled);
  }

  function populateForm(snap) {
    if (!snap) return;
    renderConnBadge(snap.state, snap.detail);

    if (cfgHostnameBadge) {
      if (snap.hostname) {
        cfgHostnameBadge.textContent = snap.hostname;
        cfgHostnameBadge.title = "Local machine hostname: " + snap.hostname;
        cfgHostnameBadge.hidden = false;
      } else {
        cfgHostnameBadge.hidden = true;
      }
    }
    if (document.activeElement !== cfgApi) {
      cfgApi.value = snap.apiUrl || "https://api.23step.com";
    }
    if (document.activeElement !== cfgApp) {
      cfgApp.value = snap.appUrl || "https://app.23step.com";
    }
    if (oauthStatusDesc) {
      if (snap.authKind === "oauth") {
        const who = snap.authEmail ? `Signed in as ${snap.authEmail} via OAuth 2.1.` : "Signed in via OAuth 2.1 (auto-refreshing).";
        oauthStatusDesc.textContent = who + " Click to re-authenticate or switch accounts.";
      } else {
        oauthStatusDesc.textContent = "Recommended — uses short-lived, auto-refreshing OAuth tokens shared with 23step login (no static API key needed).";
      }
    }
    cfgToken.placeholder = snap.hasToken
      ? snap.authKind === "oauth"
        ? "Using OAuth 2.1 session — paste static st_ key only to override"
        : `Saved (${snap.tokenPreview}) — paste new key to replace`
      : "st_... (optional fallback)";

    const p = snap.preferences || {};
    hideOverlayEl.checked = !!p.hideOverlay;
    renderLoginItemStatus(snap.loginItemStatus, p.openAtLogin !== false);
    if (enableRemoteLaunchesEl) enableRemoteLaunchesEl.checked = p.enableRemoteLaunches === true;
    showLogoEl.checked = p.showLogo !== false;
    if (showProgressEl) showProgressEl.checked = !!p.showProgressBar;
    if (askIn23stepEl) askIn23stepEl.checked = !!p.askIn23step;
    if (askIn23stepTimeoutEl) {
      const askSec = Math.round(Number(p.askIn23stepTimeoutSec ?? 60));
      askIn23stepTimeoutEl.value = String(askSec);
      if (valAskIn23stepTimeout) valAskIn23stepTimeout.textContent = askSec + "s";
    }
    askIn23stepDependentEls.forEach((el) => {
      el.classList.toggle("is-popups-muted", !p.askIn23step);
    });
    if (commitReadyEl) commitReadyEl.checked = !!p.commitReady;
    if (autoLaunchCommitEl) autoLaunchCommitEl.checked = !!p.autoLaunchCommitActions;
    if (panelWidthEl) {
      const pw = Number(p.panelWidthPx ?? 400);
      panelWidthEl.value = String(pw);
      if (valPanelWidth) valPanelWidth.textContent = Math.round(pw) + "px";
    }
    currentDockEdge = sanitizeDockEdge(p.dockEdge);
    currentDockOffsetPct = clampDockOffsetPct(p.dockOffsetPct, 50);
    currentDockDisplayId = sanitizeDockDisplayId(p.dockDisplayId);
    if (Array.isArray(snap.displays)) {
      currentDisplays = snap.displays;
    }
    if (typeof snap.activeDisplayId === "string") {
      currentActiveDisplayId = snap.activeDisplayId;
    }
    if (typeof snap.isSelectedDisplayDisconnected === "boolean") {
      currentDisplayDisconnected = snap.isSelectedDisplayDisconnected;
    }
    renderDisplayPicker();
    syncDockEdgeButtons(currentDockEdge);
    if (dockLockedEl) dockLockedEl.checked = p.dockLocked === true;
    if (notifyPrivateEl) notifyPrivateEl.checked = p.notifyPrivate !== false;
    if (notifyBackgroundEl) notifyBackgroundEl.checked = !!p.notifyBackground;
    if (notifyPluginsEl) notifyPluginsEl.checked = !!p.notifyPlugins;
    notifySquadsEl.checked = p.notifySquads !== false;
    notifyTeamsEl.checked = p.notifyTeams !== false;
    stagePulseEl.checked = p.stagePulseEnabled !== false;
    pulseDurEl.value = String(p.stagePulseDurationSec ?? 2.3);
    valPulseDur.textContent = Number(p.stagePulseDurationSec ?? 2.3).toFixed(1) + "s";
    blurRadiusEl.value = String(p.blurRadiusPx ?? 6);
    valBlurRadius.textContent = String(p.blurRadiusPx ?? 6) + "px";

    startFlashEl.checked = p.startFlashEnabled !== false;
    if (questionFlashEl) questionFlashEl.checked = p.questionFlashEnabled !== false;
    if (questionSurfaceFlashEl) questionSurfaceFlashEl.checked = p.questionSurfaceFlashEnabled === true;
    doneFlashEl.checked = p.doneFlashEnabled !== false;
    flashCountEl.value = String(p.flashCount ?? 3);
    valFlashCount.textContent = String(p.flashCount ?? 3) + "×";
    flashSpeedEl.value = String(p.flashSpeedMs ?? 560);
    valFlashSpeed.textContent = String(p.flashSpeedMs ?? 560) + "ms";

    shotBlinkEl.checked = p.shotBlinkEnabled !== false;
    shotPopupEl.checked = p.shotPopupEnabled !== false;
    if (startPopupsEl) startPopupsEl.checked = p.startPopupsEnabled === true;
    if (questionPopupsEl) questionPopupsEl.checked = p.questionPopupsEnabled !== false;
    if (donePopupsEl) donePopupsEl.checked = p.donePopupsEnabled === true;
    if (screenshotPopupsEl) screenshotPopupsEl.checked = p.screenshotPopupsEnabled !== false;
    if (bgShotPopupEl) bgShotPopupEl.checked = p.backgroundShotPopupEnabled !== false;
    shotSecEl.value = String(p.shotPopupSec ?? 4.8);
    valShotSec.textContent = Number(p.shotPopupSec ?? 4.8).toFixed(1) + "s";
    if (doneSecEl) {
      const ds = Number(p.donePopupSec ?? 12.0);
      doneSecEl.value = String(ds);
      if (valDoneSec) valDoneSec.textContent = ds.toFixed(1) + "s";
    }
    if (autoUpdateEl) {
      autoUpdateEl.checked = p.autoUpdate !== false;
    }
    renderSkippedUpdate(p.skippedUpdateVersion || "");
    if (snap.updateStatus) {
      renderUpdateStatus(snap.updateStatus);
    }

    if (!initialTabAutoApplied && !userSelectedTab && tabButtons.length > 0) {
      initialTabAutoApplied = true;
      const needsAuth =
        snap.state === "needs_token" ||
        snap.state === "unauthorized" ||
        (!snap.hasToken && !isLocalApiUrl(snap.apiUrl));
      if (needsAuth) {
        setActiveTab("connection");
      }
    }

    syncPresetChips(p);
    applyPreviewCssVars(p);
  }

  function isLocalApiUrl(raw) {
    try {
      const u = new URL(raw || "");
      return u.hostname === "127.0.0.1" || u.hostname === "localhost" || u.hostname === "::1";
    } catch (_e) {
      return false;
    }
  }

  function renderLoginItemStatus(status, prefEnabled) {
    if (!openAtLoginEl) return;
    const supported = !status || status.supported !== false;
    currentLoginItemSupported = supported;
    openAtLoginEl.disabled = !supported;
    openAtLoginEl.checked = supported ? !!prefEnabled : false;
    if (openAtLoginDescEl) {
      openAtLoginDescEl.classList.remove("is-warn", "is-err");
      if (!supported) {
        const reason = status && status.reason ? String(status.reason) : "";
        if (reason === "env_disabled") {
          openAtLoginDescEl.textContent = "Disabled by STEP23_NO_LOGIN_ITEM=1.";
        } else if (reason === "custom_user_data") {
          openAtLoginDescEl.textContent =
            "Disabled when launched with a custom --user-data-dir profile.";
        } else if (reason === "unpackaged") {
          openAtLoginDescEl.textContent =
            "Available in packaged 23step Overlay installs (disabled when running from source).";
        } else if (reason === "missing_exec_path") {
          openAtLoginDescEl.textContent =
            "Unavailable because the overlay executable path could not be resolved.";
        } else {
          openAtLoginDescEl.textContent =
            "Automatic reopen after restart is not supported on this platform.";
        }
      } else if (status && status.error) {
        openAtLoginDescEl.textContent = String(status.error);
        openAtLoginDescEl.classList.add("is-err");
      } else if (status && status.status === "requires-approval") {
        openAtLoginDescEl.textContent =
          "Pending approval in macOS System Settings → General → Login Items.";
        openAtLoginDescEl.classList.add("is-warn");
      } else if (status && status.platform === "linux") {
        openAtLoginDescEl.textContent =
          "Automatically reopen 23step Overlay when you log in after restarting (managed via ~/.config/autostart/23step-overlay.desktop).";
      } else {
        openAtLoginDescEl.textContent =
          "Automatically reopen 23step Overlay when you log in after restarting your computer.";
      }
    }
    if (openLoginItemsBtn) {
      const showBtn = !!(
        supported &&
        status &&
        status.canOpenSystemSettings &&
        (status.status === "requires-approval" || status.error)
      );
      openLoginItemsBtn.hidden = !showBtn;
    }
  }

  function renderSkippedUpdate(skippedVer) {
    const clean = String(skippedVer || "").trim();
    if (!updSkippedRow) return;
    if (clean) {
      const label = clean.startsWith("v") ? clean : `v${clean}`;
      if (updSkippedText) {
        const autoOn = !autoUpdateEl || !!autoUpdateEl.checked;
        updSkippedText.textContent = autoOn
          ? `Skipped release ${label} — newer releases will still update automatically.`
          : `Skipped release ${label} — newer releases will still appear when checking.`;
      }
      updSkippedRow.hidden = false;
    } else {
      updSkippedRow.hidden = true;
    }
  }

  function renderUpdateStatus(u) {
    if (!u) return;
    if (tabUpdatesDot) {
      tabUpdatesDot.hidden = u.state !== "ready" && u.state !== "available";
    }
    if (u.state === "skipped" && u.skippedVersion) {
      renderSkippedUpdate(u.skippedVersion);
    } else if (u.state === "up_to_date") {
      renderSkippedUpdate("");
    }
    if (updVersionBadge) {
      const commitPart =
        u.currentCommit && u.currentCommit !== "dev"
          ? ` (${u.currentCommit})`
          : "";
      updVersionBadge.textContent = u.currentVersion
        ? `v${u.currentVersion}${commitPart}`
        : "dev";
    }
    if (updStatusText) {
      updStatusText.textContent = u.detail || "Up to date";
    }
    const availLabel =
      u.availableVersion && u.availableCommit
        ? `${u.availableVersion} · ${u.availableCommit}`
        : u.availableVersion || u.availableCommit || "latest";
    if (restartApplyBtn) {
      if (u.state === "ready") {
        restartApplyBtn.textContent = `Restart to Apply (${availLabel})`;
        restartApplyBtn.hidden = false;
        restartApplyBtn.disabled = false;
      } else {
        restartApplyBtn.hidden = true;
        restartApplyBtn.disabled = false;
      }
    }
    if (checkUpdatesBtn) {
      if (u.state === "checking" || u.state === "downloading") {
        checkUpdatesBtn.textContent =
          u.state === "checking" ? "Checking…" : "Downloading…";
        checkUpdatesBtn.disabled = true;
      } else {
        checkUpdatesBtn.textContent = "Check for Updates";
        checkUpdatesBtn.disabled = false;
      }
    }
  }

  function collectPreferencesFromInputs() {
    const out = {
      hideOverlay: !!hideOverlayEl.checked,
      enableRemoteLaunches: enableRemoteLaunchesEl ? !!enableRemoteLaunchesEl.checked : false,
      showLogo: !!showLogoEl.checked,
      showProgressBar: showProgressEl ? !!showProgressEl.checked : false,
      askIn23step: askIn23stepEl ? !!askIn23stepEl.checked : false,
      askIn23stepTimeoutSec: askIn23stepTimeoutEl ? Math.round(Number(askIn23stepTimeoutEl.value)) : 60,
      commitReady: commitReadyEl ? !!commitReadyEl.checked : false,
      autoLaunchCommitActions: autoLaunchCommitEl ? !!autoLaunchCommitEl.checked : false,
      panelWidthPx: panelWidthEl ? Number(panelWidthEl.value) : 400,
      dockEdge: currentDockEdge,
      dockOffsetPct: currentDockOffsetPct,
      dockLocked: dockLockedEl ? !!dockLockedEl.checked : false,
      dockDisplayId: currentDockDisplayId,
      notifyPrivate: notifyPrivateEl ? !!notifyPrivateEl.checked : true,
      notifyBackground: notifyBackgroundEl ? !!notifyBackgroundEl.checked : false,
      notifyPlugins: notifyPluginsEl ? !!notifyPluginsEl.checked : false,
      notifySquads: !!notifySquadsEl.checked,
      notifyTeams: !!notifyTeamsEl.checked,
      stagePulseEnabled: !!stagePulseEl.checked,
      stagePulseDurationSec: Number(pulseDurEl.value),
      blurRadiusPx: Number(blurRadiusEl.value),
      startFlashEnabled: !!startFlashEl.checked,
      questionFlashEnabled: questionFlashEl ? !!questionFlashEl.checked : true,
      questionSurfaceFlashEnabled: questionSurfaceFlashEl ? !!questionSurfaceFlashEl.checked : false,
      doneFlashEnabled: !!doneFlashEl.checked,
      flashCount: Number(flashCountEl.value),
      flashSpeedMs: Number(flashSpeedEl.value),
      shotBlinkEnabled: !!shotBlinkEl.checked,
      shotPopupEnabled: !!shotPopupEl.checked,
      startPopupsEnabled: startPopupsEl ? !!startPopupsEl.checked : false,
      questionPopupsEnabled: questionPopupsEl ? !!questionPopupsEl.checked : true,
      donePopupsEnabled: donePopupsEl ? !!donePopupsEl.checked : false,
      screenshotPopupsEnabled: screenshotPopupsEl ? !!screenshotPopupsEl.checked : true,
      backgroundShotPopupEnabled: bgShotPopupEl ? !!bgShotPopupEl.checked : true,
      shotPopupSec: Number(shotSecEl.value),
      donePopupSec: doneSecEl ? Number(doneSecEl.value) : 12.0,
      autoUpdate: autoUpdateEl ? !!autoUpdateEl.checked : true,
    };
    if (openAtLoginEl && currentLoginItemSupported) {
      out.openAtLogin = !!openAtLoginEl.checked;
    }
    return out;
  }

  let saveTimer = null;
  function pushPreferenceUpdate(immediate) {
    const prefs = collectPreferencesFromInputs();
    if (valAskIn23stepTimeout) valAskIn23stepTimeout.textContent = Math.round(prefs.askIn23stepTimeoutSec) + "s";
    askIn23stepDependentEls.forEach((el) => {
      el.classList.toggle("is-popups-muted", !prefs.askIn23step);
    });
    if (valPanelWidth) valPanelWidth.textContent = Math.round(prefs.panelWidthPx) + "px";
    valPulseDur.textContent = prefs.stagePulseDurationSec.toFixed(1) + "s";
    valBlurRadius.textContent = prefs.blurRadiusPx + "px";
    valFlashCount.textContent = prefs.flashCount + "×";
    valFlashSpeed.textContent = prefs.flashSpeedMs + "ms";
    valShotSec.textContent = prefs.shotPopupSec.toFixed(1) + "s";
    if (valDoneSec) valDoneSec.textContent = prefs.donePopupSec.toFixed(1) + "s";
    syncPresetChips(prefs);
    applyPreviewCssVars(prefs);

    if (saveTimer) clearTimeout(saveTimer);
    if (immediate) {
      bridge.updateSettings(prefs);
    } else {
      saveTimer = setTimeout(() => {
        bridge.updateSettings(prefs);
      }, 60);
    }
  }

  [
    hideOverlayEl,
    openAtLoginEl,
    enableRemoteLaunchesEl,
    showLogoEl,
    showProgressEl,
    askIn23stepEl,
    commitReadyEl,
    autoLaunchCommitEl,
    dockLockedEl,
    notifyPrivateEl,
    notifyBackgroundEl,
    notifyPluginsEl,
    notifySquadsEl,
    notifyTeamsEl,
    stagePulseEl,
    startFlashEl,
    questionFlashEl,
    questionSurfaceFlashEl,
    doneFlashEl,
    shotBlinkEl,
    shotPopupEl,
    bgShotPopupEl,
    autoUpdateEl,
  ]
    .filter(Boolean)
    .forEach((el) => {
      el.addEventListener("change", () => pushPreferenceUpdate(true));
    });

  if (openLoginItemsBtn && bridge.openLoginItemsSettings) {
    openLoginItemsBtn.addEventListener("click", () => {
      bridge.openLoginItemsSettings();
    });
  }

  const eventPopupEls = [startPopupsEl, questionPopupsEl, donePopupsEl, screenshotPopupsEl].filter(Boolean);
  eventPopupEls.forEach((el) => {
    el.addEventListener("change", () => {
      if (
        el.checked &&
        shotPopupEl &&
        !shotPopupEl.checked &&
        eventPopupEls.every((other) => other === el || !other.checked)
      ) {
        shotPopupEl.checked = true;
      }
      pushPreferenceUpdate(true);
    });
  });

  if (dockDisplayEl) {
    dockDisplayEl.addEventListener("change", () => {
      currentDockDisplayId = sanitizeDockDisplayId(dockDisplayEl.value);
      renderDisplayPicker();
      pushPreferenceUpdate(true);
    });
  }

  if (nextDisplayBtn) {
    nextDisplayBtn.addEventListener("click", () => {
      if (!Array.isArray(currentDisplays) || currentDisplays.length <= 1) return;
      const activeId = resolveActiveDisplayIdForSelection();
      const idx = currentDisplays.findIndex((d) => String(d.id) === activeId);
      const nextIdx = idx >= 0 ? (idx + 1) % currentDisplays.length : 0;
      currentDockDisplayId = sanitizeDockDisplayId(currentDisplays[nextIdx].id);
      renderDisplayPicker();
      pushPreferenceUpdate(true);
    });
  }

  dockEdgeButtons.forEach((btn) => {
    btn.addEventListener("click", () => {
      const edge = sanitizeDockEdge(btn.getAttribute("data-dock-edge-btn"));
      currentDockEdge = edge;
      syncDockEdgeButtons(edge);
      renderDisplayPicker();
      pushPreferenceUpdate(true);
    });
  });

  if (resetDockPosBtn) {
    resetDockPosBtn.addEventListener("click", () => {
      currentDockEdge = "right";
      currentDockOffsetPct = 50;
      syncDockEdgeButtons(currentDockEdge);
      renderDisplayPicker();
      pushPreferenceUpdate(true);
    });
  }

  presetButtons.forEach((btn) => {
    btn.addEventListener("click", () => {
      const name = btn.getAttribute("data-notif-preset");
      const preset = NOTIFICATION_PRESETS[name];
      if (!preset) return;
      shotPopupEl.checked = preset.shotPopupEnabled;
      if (startPopupsEl) startPopupsEl.checked = preset.startPopupsEnabled;
      if (questionPopupsEl) questionPopupsEl.checked = preset.questionPopupsEnabled;
      if (donePopupsEl) donePopupsEl.checked = preset.donePopupsEnabled;
      if (screenshotPopupsEl) screenshotPopupsEl.checked = preset.screenshotPopupsEnabled;
      startFlashEl.checked = preset.startFlashEnabled;
      if (questionFlashEl) questionFlashEl.checked = preset.questionFlashEnabled;
      doneFlashEl.checked = preset.doneFlashEnabled;
      shotBlinkEl.checked = preset.shotBlinkEnabled;
      pushPreferenceUpdate(true);
    });
  });

  [askIn23stepTimeoutEl, panelWidthEl, pulseDurEl, blurRadiusEl, flashCountEl, flashSpeedEl, shotSecEl, doneSecEl]
    .filter(Boolean)
    .forEach((el) => {
      el.addEventListener("input", () => pushPreferenceUpdate(false));
      el.addEventListener("change", () => pushPreferenceUpdate(true));
    });

  resetBlinkBtns.forEach((btn) => {
    btn.addEventListener("click", async () => {
      const snap = await bridge.resetBlinkSettings();
      populateForm(snap);
    });
  });

  function resolveDotIconKind(el) {
    if (!el || !el.classList) return "";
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

  let localAnimTimer = null;
  function playLocalDotPreview(kind) {
    if (localAnimTimer) clearTimeout(localAnimTimer);
    previewDot.className = "p-dot" + (stagePulseEl.checked ? "" : " no-pulse");
    syncDotIcon(previewDot);
    // Force reflow so repeated clicks re-trigger keyframe animation
    void previewDot.offsetWidth;

    const count = Number(flashCountEl.value) || 3;
    const speed = Number(flashSpeedEl.value) || 560;

    if (kind === "start") {
      previewCaption.textContent = startFlashEl.checked
        ? `Start blink (${count}× yellow)`
        : "Start blink disabled";
      if (startFlashEl.checked) previewDot.classList.add("is-yellow");
      localAnimTimer = setTimeout(() => {
        previewDot.classList.remove("is-yellow");
        previewCaption.textContent = "Live dot preview";
      }, count * speed + 200);
    } else if (kind === "question") {
      const qFlashOn = questionFlashEl ? questionFlashEl.checked : true;
      const qSurfOn = qFlashOn && questionSurfaceFlashEl ? questionSurfaceFlashEl.checked : false;
      previewCaption.textContent = qFlashOn
        ? qSurfOn
          ? "Waiting flash (whole widget red until hovered/clicked/resumed)"
          : "Waiting light blink (red dot until hovered/clicked/resumed)"
        : "Waiting blink disabled";
      if (qFlashOn) previewDot.classList.add("is-red");
      syncDotIcon(previewDot);
      localAnimTimer = setTimeout(() => {
        previewDot.classList.remove("is-red");
        syncDotIcon(previewDot);
        previewCaption.textContent = "Live dot preview";
      }, Math.max(2400, count * speed + 400));
    } else if (kind === "done") {
      previewCaption.textContent = doneFlashEl.checked
        ? "Done blink (blue dot for 30s until hovered or clicked)"
        : "Done blink disabled";
      if (doneFlashEl.checked) previewDot.classList.add("is-blue");
      syncDotIcon(previewDot);
      localAnimTimer = setTimeout(() => {
        previewDot.classList.remove("is-blue");
        syncDotIcon(previewDot);
        previewCaption.textContent = "Live dot preview";
      }, Math.max(2400, count * speed + 400));
    } else if (kind === "shot") {
      previewCaption.textContent = shotBlinkEl.checked
        ? "Screenshot shutter blink"
        : "Screenshot blink disabled";
      if (shotBlinkEl.checked) previewDot.classList.add("is-shot");
      localAnimTimer = setTimeout(() => {
        previewDot.classList.remove("is-shot");
        previewCaption.textContent = "Live dot preview";
      }, 1050);
    } else {
      previewCaption.textContent = stagePulseEl.checked
        ? `Stage blur (${Number(pulseDurEl.value).toFixed(1)}s, ${blurRadiusEl.value}px)`
        : "Stage blur pulse paused";
    }
  }

  document.querySelectorAll("[data-test]").forEach((btn) => {
    btn.addEventListener("click", () => {
      const kind = btn.getAttribute("data-test");
      playLocalDotPreview(kind);
      bridge.previewEffect(kind);
    });
  });

  if (oauthLoginBtn && bridge.oauthLogin) {
    oauthLoginBtn.addEventListener("click", async () => {
      oauthLoginBtn.disabled = true;
      connSavedNote.textContent = "Opening browser to sign in…";
      try {
        const snap = await bridge.oauthLogin({
          apiUrl: cfgApi.value.trim(),
          appUrl: cfgApp.value.trim(),
        });
        if (snap && snap.error) {
          connSavedNote.textContent = "Sign-in failed: " + snap.error;
        } else {
          populateForm(snap);
          connSavedNote.textContent = "Signed in via OAuth 2.1!";
          setTimeout(() => {
            connSavedNote.textContent = "";
          }, 3000);
        }
      } catch (err) {
        connSavedNote.textContent = "Sign-in failed: " + (err && err.message ? err.message : String(err));
      } finally {
        oauthLoginBtn.disabled = false;
      }
    });
  }

  if (createKeyBtn) {
    createKeyBtn.addEventListener("click", () => {
      const appBase = (cfgApp.value || "https://app.23step.com").trim().replace(/\/+$/, "") || "https://app.23step.com";
      bridge.openExternal(`${appBase}/app/account?create=1&scopes=runs%3Aread+runs%3Awrite&name=23step-overlay`);
    });
  }

  const useLocalBtn = document.getElementById("btn-use-local-server");
  if (useLocalBtn) {
    useLocalBtn.addEventListener("click", async () => {
      cfgApi.value = "http://127.0.0.1:8787";
      cfgApp.value = "http://127.0.0.1:8787";
      cfgToken.value = "";
      const snap = await bridge.saveConnection({
        apiUrl: "http://127.0.0.1:8787",
        appUrl: "http://127.0.0.1:8787",
        token: "",
      });
      populateForm(snap);
      connSavedNote.textContent = "Switched to local 23step serve (127.0.0.1:8787)";
      setTimeout(() => {
        connSavedNote.textContent = "";
      }, 3000);
    });
  }

  const useCloudBtn = document.getElementById("btn-use-cloud-server");
  if (useCloudBtn) {
    useCloudBtn.addEventListener("click", async () => {
      cfgApi.value = "https://api.23step.com";
      cfgApp.value = "https://app.23step.com";
      cfgToken.value = "";
      const snap = await bridge.saveConnection({
        apiUrl: "https://api.23step.com",
        appUrl: "https://app.23step.com",
        token: "",
      });
      populateForm(snap);
      connSavedNote.textContent = "Switched to 23step Cloud (https://api.23step.com)";
      setTimeout(() => {
        connSavedNote.textContent = "";
      }, 3000);
    });
  }

  connForm.addEventListener("submit", async (e) => {
    e.preventDefault();
    const snap = await bridge.saveConnection({
      apiUrl: cfgApi.value.trim(),
      appUrl: cfgApp.value.trim(),
      token: cfgToken.value.trim(),
    });
    cfgToken.value = "";
    populateForm(snap);
    connSavedNote.textContent = "Saved & reconnecting…";
    setTimeout(() => {
      connSavedNote.textContent = "";
    }, 2500);
  });

  if (restartApplyBtn) {
    restartApplyBtn.addEventListener("click", async () => {
      restartApplyBtn.disabled = true;
      restartApplyBtn.textContent = "Restarting…";
      try {
        await bridge.applyUpdate();
      } catch (_e) {
        restartApplyBtn.disabled = false;
      }
    });
  }

  if (checkUpdatesBtn) {
    checkUpdatesBtn.addEventListener("click", async () => {
      const snap = await bridge.checkForUpdates();
      if (snap) renderUpdateStatus(snap);
    });
  }

  if (clearSkipBtn && bridge.clearSkippedUpdate) {
    clearSkipBtn.addEventListener("click", async () => {
      clearSkipBtn.disabled = true;
      try {
        const snap = await bridge.clearSkippedUpdate();
        if (snap && snap.preferences) populateForm(snap);
      } finally {
        clearSkipBtn.disabled = false;
      }
    });
  }

  const copySupportBtn = document.getElementById("btn-copy-support");
  if (copySupportBtn) {
    copySupportBtn.addEventListener("click", async () => {
      try {
        await navigator.clipboard.writeText("support@23step.com");
        copySupportBtn.textContent = "Copied";
        setTimeout(() => {
          copySupportBtn.textContent = "Copy email";
        }, 1600);
      } catch (_e) {}
    });
  }

  bridge.onSettingsUpdated((snap) => {
    if (snap && snap.preferences) populateForm(snap);
  });

  if (bridge.onSelectTab) {
    bridge.onSelectTab((tab) => {
      if (tab) setActiveTab(String(tab), { userInitiated: true });
    });
  }

  if (bridge.onUpdateState) {
    bridge.onUpdateState((snap) => {
      if (snap) renderUpdateStatus(snap);
    });
  }

  bridge.onConnectionState((info) => {
    if (!info) return;
    renderConnBadge(info.state, info.detail);
    if (Array.isArray(info.displays)) {
      currentDisplays = info.displays;
      if (typeof info.activeDisplayId === "string") {
        currentActiveDisplayId = info.activeDisplayId;
      }
      renderDisplayPicker();
    }
  });

  bridge.getSettings().then(populateForm);
})();
