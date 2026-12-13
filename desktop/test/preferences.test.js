"use strict";

const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const DESKTOP_DIR = path.resolve(__dirname, "..");

test("desktop overlay JS files parse cleanly and default background notifications to off with separate Background tab", () => {
  for (const rel of ["main.js", "preload.js", "renderer.js", "settings.js", "update-prompt.js", "updater.js", "token-store.js", "login-item.js"]) {
    const src = fs.readFileSync(path.join(DESKTOP_DIR, rel), "utf8");
    assert.doesNotThrow(() => new vm.Script(src, { filename: rel }), `${rel} must be valid JS`);
  }

  const mainSrc = fs.readFileSync(path.join(DESKTOP_DIR, "main.js"), "utf8");
  assert.match(mainSrc, /skippedUpdateVersion:\s*""/, "DEFAULT_PREFERENCES must include skippedUpdateVersion");
  assert.match(mainSrc, /promptBeforeRestart:\s*false/, "main.js must apply auto-updates without prompting");
  assert.match(mainSrc, /canAutoRestartNow:\s*canAutoRestartOverlayNow/, "main.js must auto-restart when overlay is idle");
  assert.match(
    mainSrc,
    /onAutoApply:\s*\(\)\s*=>\s*applyUpdateWithCli\(\{\s*requireIdle:\s*true\s*\}\)/,
    "main.js must sync CLI and apply updates automatically when idle"
  );
  assert.doesNotMatch(
    mainSrc,
    /maybeOpenUpdatePrompt/,
    "main.js must not open an update prompt automatically on background status changes"
  );
  assert.match(mainSrc, /function openUpdatePromptWindow\(/);
  assert.match(mainSrc, /async function runInteractiveUpdateCheck\(/);
  assert.match(mainSrc, /ipcMain\.handle\("skip-update-version"/);
  assert.match(mainSrc, /ipcMain\.handle\("defer-update"/);
  assert.match(mainSrc, /ipcMain\.handle\("install-update-now"/);
  assert.match(mainSrc, /ipcMain\.handle\("clear-skipped-update"/);
  assert.match(mainSrc, /updateInstalledCliBinary/);
  assert.match(mainSrc, /writeSharedUpdatePrefsSafe\(/);
  assert.match(mainSrc, /async function applyUpdateWithCli\(/);
  assert.ok(
    mainSrc.indexOf("async function applyUpdateWithCli(") < mainSrc.indexOf("function rebuildTrayMenu("),
    "applyUpdateWithCli must be defined at module scope before rebuildTrayMenu"
  );
  assert.match(mainSrc, /hasCliBinary:/);

  const updatePromptHtml = fs.readFileSync(path.join(DESKTOP_DIR, "update-prompt.html"), "utf8");
  for (const id of [
    "upd-prompt-title",
    "upd-ver-current",
    "upd-ver-next",
    "upd-prompt-detail",
    "upd-cmd-box",
    "btn-release-notes",
    "btn-skip-version",
    "btn-later",
    "btn-install-now",
  ]) {
    assert.ok(updatePromptHtml.includes(`id="${id}"`), `update-prompt.html must include #${id}`);
  }
  assert.match(updatePromptHtml, /Content-Security-Policy/);
  assert.match(mainSrc, /openAtLogin:\s*true/, "DEFAULT_PREFERENCES must default openAtLogin to true");
  assert.match(mainSrc, /createLoginItemManager\(/, "main.js must initialize loginItemManager");
  assert.match(mainSrc, /reconcileOnStartup\(/, "main.js must reconcile login item settings on startup");
  assert.match(mainSrc, /refreshLoginItemFromOS\(/, "main.js must refresh login item state when Settings opens/focuses");
  assert.match(mainSrc, /label:\s*"Reopen After Restart"/, "tray menu must include Reopen After Restart checkbox");
  assert.match(mainSrc, /ipcMain\.handle\("open-login-items-settings"/, "main.js must handle open-login-items-settings IPC");
  assert.match(mainSrc, /openAtLogin:\s*currentConfig\.preferences\.openAtLogin/, "reset-blink-settings must preserve openAtLogin");
  assert.match(mainSrc, /openedAtLogin:\s*launchedAtLogin/, "main.js must pass openedAtLogin to shouldOpenSettingsOnLaunch");
  assert.match(mainSrc, /showProgressBar:\s*false/, "DEFAULT_PREFERENCES must have showProgressBar: false (opt-in)");
  assert.match(mainSrc, /panelWidthPx:\s*DEFAULT_PANEL_WIDTH/, "DEFAULT_PREFERENCES must include panelWidthPx");
  assert.match(mainSrc, /dockEdge:\s*"right"/, "DEFAULT_PREFERENCES must default dockEdge to right");
  assert.match(mainSrc, /dockOffsetPct:\s*50/, "DEFAULT_PREFERENCES must default dockOffsetPct to 50");
  assert.match(mainSrc, /dockLocked:\s*false/, "DEFAULT_PREFERENCES must default dockLocked to false");
  assert.match(mainSrc, /dockDisplayId:\s*""/, "DEFAULT_PREFERENCES must default dockDisplayId to empty (primary)");
  assert.match(mainSrc, /resolveOverlayDisplay\(/, "main.js must resolve target monitor via resolveOverlayDisplay");
  assert.match(mainSrc, /label:\s*"Monitor"/, "tray menu must include Monitor submenu");
  assert.match(mainSrc, /Move to Next Monitor/, "tray menu must include Move to Next Monitor item");
  assert.match(mainSrc, /dockDisplayId:\s*currentConfig\.preferences\.dockDisplayId/, "reset-blink-settings must preserve dockDisplayId");
  assert.match(mainSrc, /notifyPrivate:\s*currentConfig\.preferences\.notifyPrivate/, "reset-blink-settings must preserve notifyPrivate");
  assert.match(mainSrc, /donePopupSec:\s*12\.0/, "DEFAULT_PREFERENCES must default donePopupSec to 12.0s");
  assert.match(mainSrc, /notifyPrivate:\s*true/, "DEFAULT_PREFERENCES must have notifyPrivate: true");
  assert.match(mainSrc, /notifyBackground:\s*false/, "DEFAULT_PREFERENCES must have notifyBackground: false");
  assert.match(mainSrc, /notifyPlugins:\s*false/, "DEFAULT_PREFERENCES must have notifyPlugins: false");
  assert.match(mainSrc, /notifySquads:\s*true/, "DEFAULT_PREFERENCES must have notifySquads: true");
  assert.match(mainSrc, /notifyTeams:\s*true/, "DEFAULT_PREFERENCES must have notifyTeams: true");
  assert.match(mainSrc, /questionFlashEnabled:\s*true/, "DEFAULT_PREFERENCES must have questionFlashEnabled: true");
  assert.match(mainSrc, /questionSurfaceFlashEnabled:\s*false/, "DEFAULT_PREFERENCES must have questionSurfaceFlashEnabled: false (opt-in)");
  assert.match(mainSrc, /startPopupsEnabled:\s*false/, "DEFAULT_PREFERENCES must have startPopupsEnabled: false");
  assert.match(mainSrc, /questionPopupsEnabled:\s*true/, "DEFAULT_PREFERENCES must have questionPopupsEnabled: true");
  assert.match(mainSrc, /donePopupsEnabled:\s*false/, "DEFAULT_PREFERENCES must have donePopupsEnabled: false");
  assert.match(mainSrc, /screenshotPopupsEnabled:\s*true/, "DEFAULT_PREFERENCES must have screenshotPopupsEnabled: true");
  assert.match(mainSrc, /backgroundShotPopupEnabled:\s*true/, "DEFAULT_PREFERENCES must have backgroundShotPopupEnabled: true");

  const indexHtml = fs.readFileSync(path.join(DESKTOP_DIR, "index.html"), "utf8");
  assert.match(indexHtml, /data-dock-tab="live"/);
  assert.match(indexHtml, /data-dock-tab="background"/);
  assert.match(indexHtml, /data-dock-tab="plugins"[^>]*data-plugin-tip=/);
  assert.match(indexHtml, /data-dock-tab="muted"/);
  assert.match(indexHtml, /data-tab-bg-count/);
  assert.match(indexHtml, /data-tab-plugins-count/);
  assert.match(indexHtml, /data-plugins-upsell/);
  assert.match(indexHtml, /data-upsell-cloud/);
  assert.match(indexHtml, /data-upsell-selfhost/);
  assert.match(indexHtml, /data-upsell-settings/);
  assert.match(indexHtml, /12 AI plugins/);
  assert.match(indexHtml, /Watchtower org console/);
  assert.match(indexHtml, /optional Enterprise SSO \+ Badge Relay/);
  assert.doesNotMatch(indexHtml, /11\+ AI plugins/, "index.html upsell must not reference stale 11+ plugin count");
  assert.doesNotMatch(indexHtml, /OIDC\/SSO &amp; free Badge Relay/, "index.html upsell must not claim Enterprise SSO/Badge Relay are free in AGPL OSS");
  assert.match(indexHtml, /data-prompt-tooltip/);
  assert.match(indexHtml, /data-pop-session-list/);
  assert.doesNotMatch(indexHtml, /data-pop-title-expand/, "static index.html uses dynamic session cards in dot popover");
  assert.doesNotMatch(indexHtml, /data-pop-activity-expand/, "static index.html uses dynamic session cards in dot popover");
  assert.match(indexHtml, /data-shot-title-expand/);
  assert.match(indexHtml, /data-shot-caption-expand/);
  assert.match(indexHtml, /data-notif-toggle/);
  assert.match(indexHtml, /data-notif-drawer/);
  assert.match(indexHtml, /data-notif-preset="all"/);
  assert.match(indexHtml, /data-notif-preset="question_shot"/);
  assert.match(indexHtml, /data-notif-preset="quiet"/);
  for (const removedPreset of ["question", "done", "shot", "question_done"]) {
    assert.ok(!indexHtml.includes(`data-notif-preset="${removedPreset}"`), `index.html must omit removed preset ${removedPreset}`);
  }
  assert.match(indexHtml, /data-notif-stage="question"/);
  assert.match(indexHtml, /data-notif-option="question_surface_flash"/);
  assert.doesNotMatch(indexHtml, /data-pop-track/, "static index.html must omit progress bar markup by default");
  assert.doesNotMatch(indexHtml, /data-pop-prog-meta/, "static index.html must omit progress meta markup by default");

  const rendererSrc = fs.readFileSync(path.join(DESKTOP_DIR, "renderer.js"), "utf8");
  assert.match(rendererSrc, /PLUGIN_PURPOSE_BY_ID/);
  assert.match(rendererSrc, /pluginTooltipForItem\(/);
  assert.match(rendererSrc, /bindPluginTipElement\(/);
  assert.match(rendererSrc, /tabLiveCount\.textContent\s*=\s*String\(liveRunning\.length\)/);
  assert.match(rendererSrc, /tabBgCount\.textContent\s*=\s*String\(bgRunning\.length\)/);
  assert.match(rendererSrc, /tabPluginsCount\.textContent\s*=\s*String\(pluginsRunning\.length\)/);
  assert.match(rendererSrc, /tabMutedCount\.textContent\s*=\s*String\(/);
  assert.match(rendererSrc, /showPromptTooltip\(/);
  assert.match(rendererSrc, /configureExpandableText\(/);
  assert.match(rendererSrc, /syncExpandButtons\(/);
  assert.match(rendererSrc, /activityExpandText\(/);
  assert.match(rendererSrc, /data-expand-btn/);
  assert.match(rendererSrc, /"session-title"/);
  assert.match(rendererSrc, /data-full-prompt/);
  assert.doesNotMatch(rendererSrc, /sessionTooltipText\(/, "session titles must use expand buttons, not tooltips");
  assert.doesNotMatch(rendererSrc, /tooltipTextForSlot\(/, "prompts and commands must use expand buttons, not tooltips");
  assert.doesNotMatch(rendererSrc, /bindSessionControlFocusTooltip\(/, "session controls must not bind hover/focus tooltips");
  assert.doesNotMatch(rendererSrc, /shotCaption\.title\s*=/, "flash popup caption must use expand button instead of native title tooltip");
  assert.match(rendererSrc, /scheduleShotFullUpgrade\(/);
  assert.match(rendererSrc, /cancelShotFullUpgrade\(/);
  assert.match(rendererSrc, /canShowShotPopupForAgent\(/);
  assert.match(rendererSrc, /reconcileOpenShotPopWithPrefs\(/);
  assert.match(rendererSrc, /groupTabRunsIntoSessions\(/);
  assert.match(rendererSrc, /renderSessionGroup\(/);
  assert.match(rendererSrc, /data-session-card/);
  assert.match(rendererSrc, /data-session-toggle/);
  assert.doesNotMatch(rendererSrc, /data-session-complete-btn/);
  assert.doesNotMatch(rendererSrc, /forceCompleteSession\(/);
  assert.match(rendererSrc, /data-session-bg-btn/);
  assert.match(rendererSrc, /data-action-tip/);
  assert.match(rendererSrc, /makeSessionDismissIconSVG\(/);
  assert.match(rendererSrc, /makeSessionRestoreLiveIconSVG\(/);
  assert.match(rendererSrc, /moveSessionBackground\(/);
  assert.match(rendererSrc, /manualBgOverrides/);
  assert.match(rendererSrc, /panelPointerDown/);
  assert.match(mainSrc, /complete-live-session/);
  assert.match(mainSrc, /set-live-session-background/);
  assert.match(mainSrc, /\/app\/live\/sessions\/complete/);
  assert.match(mainSrc, /\/app\/live\/sessions\/background/);
  assert.match(mainSrc, /Not supported by server \(404/);
  assert.match(rendererSrc, /isSessionExpanded\(/);
  assert.match(rendererSrc, /isAccurateProgressEnabled\(/);
  assert.doesNotMatch(rendererSrc, /if\s*\(\s*isProgressBarEnabled\(/);
  assert.match(rendererSrc, /return "Rough est";/);
  assert.match(rendererSrc, /isLocalServerMode\(/);
  assert.match(rendererSrc, /https:\/\/23step\.com/);
  assert.match(rendererSrc, /https:\/\/open\.23step\.com\/#self-host/);
  assert.match(rendererSrc, /computeLiveProgressPct\(/);
  assert.match(rendererSrc, /syncProgressTicks\(/);
  assert.match(rendererSrc, /data-pop-prog-meta/);
  assert.match(mainSrc, /resolveExternalSessionUrl\(/);
  assert.match(mainSrc, /isLoopbackApi:\s*isLoopbackApiUrl\(/);
  assert.match(mainSrc, /isImmutableImg/);

  const settingsHtml = fs.readFileSync(path.join(DESKTOP_DIR, "settings.html"), "utf8");
  const privMatch = settingsHtml.match(/<input[^>]*id="pref-notify-private"[^>]*>/);
  assert.ok(privMatch, "settings.html must include #pref-notify-private");
  assert.ok(/\bchecked\b/i.test(privMatch[0]), "#pref-notify-private must be checked (on) by default");

  const bgMatch = settingsHtml.match(/<input[^>]*id="pref-notify-background"[^>]*>/);
  assert.ok(bgMatch, "settings.html must include #pref-notify-background");
  assert.ok(!/\bchecked\b/i.test(bgMatch[0]), "#pref-notify-background must be unchecked (off) by default");

  const plugMatch = settingsHtml.match(/<input[^>]*id="pref-notify-plugins"[^>]*>/);
  assert.ok(plugMatch, "settings.html must include #pref-notify-plugins");
  assert.ok(!/\bchecked\b/i.test(plugMatch[0]), "#pref-notify-plugins must be unchecked (off) by default");

  const progMatch = settingsHtml.match(/<input[^>]*id="pref-show-progress"[^>]*>/);
  assert.ok(progMatch, "settings.html must include #pref-show-progress");
  assert.ok(!/\bchecked\b/i.test(progMatch[0]), "#pref-show-progress must be unchecked (opt-in) by default");
  assert.match(settingsHtml, /Use accurate progress bar/);
  assert.doesNotMatch(settingsHtml, /Show live progress bar/);

  const surfaceFlashMatch = settingsHtml.match(/<input[^>]*id="pref-question-surface-flash"[^>]*>/);
  assert.ok(surfaceFlashMatch, "settings.html must include #pref-question-surface-flash");
  assert.ok(!/\bchecked\b/i.test(surfaceFlashMatch[0]), "#pref-question-surface-flash must be unchecked (opt-in) by default");

  const shotPopsMatch = settingsHtml.match(/<input[^>]*id="pref-screenshot-popups"[^>]*>/);
  assert.ok(shotPopsMatch, "settings.html must include #pref-screenshot-popups");
  assert.ok(/\bchecked\b/i.test(shotPopsMatch[0]), "#pref-screenshot-popups must be checked by default");

  const bgShotMatch = settingsHtml.match(/<input[^>]*id="pref-bg-shot-popup"[^>]*>/);
  assert.ok(bgShotMatch, "settings.html must include #pref-bg-shot-popup");
  assert.ok(/\bchecked\b/i.test(bgShotMatch[0]), "#pref-bg-shot-popup must be checked by default");

  const openAtLoginMatch = settingsHtml.match(/<input[^>]*id="pref-open-at-login"[^>]*>/);
  assert.ok(openAtLoginMatch, "settings.html must include #pref-open-at-login");
  assert.ok(/\bchecked\b/i.test(openAtLoginMatch[0]), "#pref-open-at-login must be checked (on) by default");
  assert.match(settingsHtml, /Reopen after restart/);

  const remoteLaunchMatch = settingsHtml.match(/<input[^>]*id="pref-enable-remote-launches"[^>]*>/);
  assert.ok(remoteLaunchMatch, "settings.html must include #pref-enable-remote-launches");
  assert.ok(!/\bchecked\b/i.test(remoteLaunchMatch[0]), "#pref-enable-remote-launches must be unchecked (opt-in off) by default");
  for (const bin of ["agy", "claude", "codex", "cursor-agent", "gemini", "opencode"]) {
    assert.ok(settingsHtml.includes(`<code>${bin}</code>`), `settings.html must explicitly list allowed binary ${bin}`);
  }

  const dockLockMatch = settingsHtml.match(/<input[^>]*id="pref-dock-locked"[^>]*>/);
  assert.ok(dockLockMatch, "settings.html must include #pref-dock-locked");
  assert.ok(!/\bchecked\b/i.test(dockLockMatch[0]), "#pref-dock-locked must be unchecked (unlocked) by default");

  for (const id of [
    "pref-notify-private",
    "mode-notify-start",
    "mode-notify-question",
    "mode-notify-done",
    "mode-notify-screenshots",
    "btn-reset-notifs",
    "pref-open-at-login",
    "pref-enable-remote-launches",
    "open-at-login-desc",
    "btn-open-login-items",
    "pref-show-logo",
    "pref-show-progress",
    "pref-panel-width",
    "val-panel-width",
    "pref-dock-display",
    "dock-display-desc",
    "btn-next-display",
    "display-map",
    "btn-reset-dock-pos",
    "pref-dock-locked",
    "pref-stage-pulse",
    "pref-pulse-dur",
    "pref-blur-radius",
    "pref-start-flash",
    "pref-question-flash",
    "pref-question-surface-flash",
    "pref-done-flash",
    "pref-flash-count",
    "pref-flash-speed",
    "pref-shot-blink",
    "pref-shot-popup",
    "pref-start-popups",
    "pref-question-popups",
    "pref-done-popups",
    "pref-screenshot-popups",
    "pref-bg-shot-popup",
    "pref-shot-sec",
    "pref-done-sec",
    "val-done-sec",
    "notif-preset-summary",
    "btn-reset-blink",
    "btn-use-local-server",
    "btn-use-cloud-server",
    "btn-restart-apply",
    "btn-check-updates",
    "upd-skipped-row",
    "btn-clear-skip",
    "tab-updates-dot",
  ]) {
    assert.ok(settingsHtml.includes(`id="${id}"`), `settings.html must include UI tuning control #${id}`);
  }
  assert.ok(
    settingsHtml.indexOf('id="btn-use-local-server"') < settingsHtml.indexOf('id="btn-use-cloud-server"'),
    "settings.html must place #btn-use-cloud-server after #btn-use-local-server"
  );
  assert.match(settingsHtml, /id="btn-use-cloud-server"[^>]*>23step Cloud</);
  assert.match(settingsHtml, /Automatically install updates/);
  assert.doesNotMatch(settingsHtml, /show an update prompt before restarting/i);
  const settingsSrc = fs.readFileSync(path.join(DESKTOP_DIR, "settings.js"), "utf8");
  assert.match(settingsSrc, /btn-use-cloud-server/);
  assert.match(settingsSrc, /apiUrl:\s*"https:\/\/api\.23step\.com"/);
  assert.match(settingsSrc, /appUrl:\s*"https:\/\/app\.23step\.com"/);
  for (const tab of ["general", "notifications", "animations", "connection", "updates"]) {
    assert.ok(settingsHtml.includes(`data-settings-tab="${tab}"`), `settings.html must include menu tab ${tab}`);
    assert.ok(settingsHtml.includes(`data-settings-panel="${tab}"`), `settings.html must include menu tab panel ${tab}`);
  }
  assert.ok(!settingsHtml.includes('data-settings-tab="popups"'), "Popups tab must be merged into Notifications");
  assert.ok(!settingsHtml.includes('data-settings-panel="popups"'), "panel-popups must be merged into panel-notifications");
  const notifPanelStart = settingsHtml.indexOf('id="panel-notifications"');
  const animPanelStart = settingsHtml.indexOf('id="panel-animations"');
  assert.ok(notifPanelStart > 0 && animPanelStart > notifPanelStart, "panel-notifications must precede panel-animations");
  const notifPanelHtml = settingsHtml.slice(notifPanelStart, animPanelStart);
  for (const id of [
    "notif-preset-summary",
    "notif-events-matrix",
    "pref-start-popups",
    "pref-question-popups",
    "pref-done-popups",
    "pref-screenshot-popups",
    "pref-notify-private",
    "pref-notify-background",
    "pref-bg-shot-popup",
    "pref-notify-plugins",
    "pref-notify-squads",
    "pref-notify-teams",
    "pref-shot-popup",
    "pref-done-sec",
    "pref-shot-sec",
  ]) {
    assert.ok(notifPanelHtml.includes(`id="${id}"`), `panel-notifications must contain #${id}`);
  }
  assert.ok(notifPanelHtml.includes('id="notif-preset-summary">Default<'), "settings.html default preset summary must be Default");
  assert.doesNotMatch(notifPanelHtml, /id="pref-start-popups"[^>]*\bchecked\b/, "settings.html must leave #pref-start-popups unchecked by default");
  assert.match(notifPanelHtml, /id="pref-question-popups"[^>]*\bchecked\b/, "settings.html must check #pref-question-popups by default");
  assert.doesNotMatch(notifPanelHtml, /id="pref-done-popups"[^>]*\bchecked\b/, "settings.html must leave #pref-done-popups unchecked by default");
  assert.match(notifPanelHtml, /id="pref-screenshot-popups"[^>]*\bchecked\b/, "settings.html must check #pref-screenshot-popups by default");
  assert.ok(indexHtml.includes('data-notif-summary>Default<'), "index.html default notification summary must be Default");
  for (const removedId of [
    "pref-notify-start",
    "pref-notify-question",
    "pref-notify-done",
    "pref-notify-screenshots",
  ]) {
    assert.ok(!settingsHtml.includes(`id="${removedId}"`), `settings.html must omit removed All-column switch #${removedId}`);
  }
  assert.ok(!notifPanelHtml.includes('<span class="notif-matrix-col">All</span>'), "notif-events-matrix must omit the removed All column header");
  assert.ok(
    notifPanelHtml.indexOf('id="pref-notify-background"') < notifPanelHtml.indexOf('id="pref-bg-shot-popup"') &&
      notifPanelHtml.indexOf('id="pref-bg-shot-popup"') < notifPanelHtml.indexOf('id="pref-notify-plugins"'),
    "#pref-bg-shot-popup must be nested right below #pref-notify-background inside Sources"
  );
  const generalPanelHtml = settingsHtml.slice(settingsHtml.indexOf('id="panel-general"'), notifPanelStart);
  assert.ok(!generalPanelHtml.includes('id="pref-notify-squads"'), "Notification Sources must move out of General into Notifications tab");
  assert.match(rendererSrc, /isPrivatePopupMuted\(/);
  assert.match(rendererSrc, /canShowStartPopupForAgent\(/);
  assert.match(rendererSrc, /canShowQuestionPopupForAgent\(/);
  assert.match(rendererSrc, /canShowDonePopupForAgent\(/);
  assert.match(mainSrc, /select-settings-tab/);
  for (const preset of ["all", "question_shot", "quiet"]) {
    assert.ok(settingsHtml.includes(`data-notif-preset="${preset}"`), `settings.html must include preset button ${preset}`);
  }
  for (const removedPreset of ["question", "done", "shot", "question_done"]) {
    assert.ok(!settingsHtml.includes(`data-notif-preset="${removedPreset}"`), `settings.html must omit removed preset button ${removedPreset}`);
  }
  assert.ok(settingsHtml.includes(`data-test="question"`), "settings.html must include Test Question preview button");

  assert.match(indexHtml, /data-panel-resize/);
  assert.match(indexHtml, /data-dock-drag/);
  assert.match(indexHtml, /data-next-display/);
  assert.match(indexHtml, /data-dock-stack/);
  assert.match(indexHtml, /data-dock-edge="right"/);
  assert.match(indexHtml, /data-dock-locked="false"/);
  for (const edge of ["right", "left", "top", "bottom"]) {
    assert.ok(settingsHtml.includes(`data-dock-edge-btn="${edge}"`), `settings.html must include edge button ${edge}`);
  }
  assert.match(settingsSrc, /renderLoginItemStatus\(/);
  assert.match(settingsSrc, /pref-open-at-login/);
  assert.match(settingsSrc, /btn-open-login-items/);
  assert.match(settingsSrc, /pref-dock-display/);
  assert.match(settingsSrc, /btn-next-display/);
  assert.match(settingsSrc, /display-map/);
  assert.match(settingsSrc, /renderDisplayPicker\(/);
  assert.match(settingsSrc, /pref-dock-locked/);
  assert.match(settingsSrc, /btn-reset-dock-pos/);
  assert.match(rendererSrc, /updateDisplayMeta\(/);
  assert.match(rendererSrc, /findNextDisplayTarget\(/);
  assert.match(rendererSrc, /computeDockDragPlacement\(/);
  assert.match(rendererSrc, /applyDockPositionToDom\(/);
  assert.match(indexHtml, /data-shot-harness-cli/);
  assert.match(indexHtml, /agent-pop-actions agent-shot-actions/);
  assert.match(rendererSrc, /donePopMs\(/);
  assert.match(rendererSrc, /popupDurationMs\(/);
  assert.match(rendererSrc, /expandedPromptTitle\(/);
  assert.match(rendererSrc, /--dock-panel-width/);
  assert.match(rendererSrc, /agent-open-btn agent-step-link/);
  assert.match(rendererSrc, /agent-open-btn agent-session-link/);
  assert.match(rendererSrc, /agent-harness-btn agent-harness-link/);
  assert.match(rendererSrc, /isWaitingFlashActive\(/);
  assert.match(rendererSrc, /isWaitingSurfaceFlashActive\(/);
  assert.match(rendererSrc, /acknowledgeWaitingFlash\(/);
  assert.match(rendererSrc, /acknowledgeAllWaitingFlashes\(/);
  assert.match(rendererSrc, /canShowStartPopup\(/);
  assert.match(rendererSrc, /canShowQuestionPopup\(/);
  assert.match(rendererSrc, /canShowDonePopup\(/);
  assert.match(rendererSrc, /detectNotificationPreset\(/);
  assert.match(rendererSrc, /syncNotifDrawerUi\(/);
  assert.match(rendererSrc, /isAgentWaitingForUser\(/);
  assert.match(rendererSrc, /waiting_for_user/);
  assert.match(rendererSrc, /is-waiting/);
  assert.match(rendererSrc, /is-flash-red/);
  assert.match(mainSrc, /waiting_for_user/);
  assert.match(mainSrc, /waiting for user/);
  assert.match(indexHtml, /data-shot-harness/);
  assert.match(rendererSrc, /resolvePopoverSession\(/);
  assert.match(rendererSrc, /tagPopoverCompatAttrs\(/);
  assert.match(rendererSrc, /data-pop-harness/);
  assert.match(rendererSrc, /data-pop-harness-cli/);
  assert.match(rendererSrc, /data-pop-title-expand/);
  assert.match(rendererSrc, /data-pop-activity-expand/);
  assert.match(mainSrc, /ipcMain\.handle\("open-harness"/);
  assert.match(mainSrc, /buildDesktopHarnessCandidates/);
  assert.match(mainSrc, /resolveDesktopAgentHarnessCli/);
  assert.match(rendererSrc, /resolveAgentHarnessAction\(/);
  assert.match(rendererSrc, /sanitizeCopyCli\(/);
  assert.match(rendererSrc, /data-copy-tip/);
  assert.match(rendererSrc, /"copy-tip"/);
  assert.match(rendererSrc, /triggerHarnessAction\(/);
  assert.match(rendererSrc, /applyHarnessCliCopyBtn\(/);
  const stylesCss = fs.readFileSync(path.join(DESKTOP_DIR, "styles.css"), "utf8");
  assert.match(stylesCss, /\.agent-dot-popover-list/);
  assert.match(stylesCss, /\.agent-dot-popover-list \.agent-item\.is-popover-hovered/);
  assert.match(stylesCss, /button\.agent-harness-copy-btn/);
  assert.match(stylesCss, /\.agent-tip-cmd/);
  assert.match(stylesCss, /\.agent-rail-grip/);
  assert.match(stylesCss, /\[data-dock-edge="left"\]/);
  assert.match(stylesCss, /\[data-dock-edge="top"\]/);
  assert.match(stylesCss, /\[data-dock-edge="bottom"\]/);
  assert.match(stylesCss, /\[data-dock-locked="true"\]/);
  assert.match(stylesCss, /\.agent-session-head-actions/);
  assert.doesNotMatch(stylesCss, /button\.agent-session-complete-btn/);
  assert.match(stylesCss, /button\.agent-session-bg-btn\.is-to-bg/);
  assert.match(stylesCss, /button\.agent-session-bg-btn\.is-to-live/);
  assert.match(stylesCss, /button\.agent-text-expand-btn/);
  assert.match(stylesCss, /\.agent-activity-row/);
  const preloadSrc = fs.readFileSync(path.join(DESKTOP_DIR, "preload.js"), "utf8");
  assert.match(preloadSrc, /onSelectTab:/);
  assert.match(preloadSrc, /openLoginItemsSettings:/);
  assert.match(preloadSrc, /openHarness:/);
  assert.match(preloadSrc, /completeLiveSession:/);
  assert.match(preloadSrc, /setLiveSessionBackground:/);
  assert.match(preloadSrc, /skipUpdateVersion:/);
  assert.match(preloadSrc, /deferUpdate:/);
  assert.match(preloadSrc, /installUpdateNow:/);
  assert.match(preloadSrc, /clearSkippedUpdate:/);

  // Progress bar opt-in preference stays synced across Desktop Overlay, shared preferences.json, and live server.
  assert.match(mainSrc, /writeSharedShowProgressBarSafe\(/);
  assert.match(mainSrc, /syncShowProgressBarToServer\(/);
  assert.match(mainSrc, /showProgressBarExplicit/);
  assert.match(mainSrc, /progressBarChanged/);
  assert.match(mainSrc, /payload\.reason === "settings_changed"/);
  assert.match(rendererSrc, /payload\.reason === "settings_changed"/);

  const navSrc = fs.readFileSync(path.resolve(DESKTOP_DIR, "..", "cli", "pkg", "viewer", "assets", "nav.js"), "utf8");
  assert.doesNotThrow(() => new vm.Script(navSrc, { filename: "nav.js" }), "nav.js must be valid JS");
  assert.match(navSrc, /lastServerShowProgressBar/);
  assert.match(navSrc, /showProgressBarExplicit/);
  assert.match(navSrc, /addEventListener\("storage"/);

  // Live widget dots render a conic progress ring driven by --dot-progress: yellow (#facc15) while starting,
  // emerald green (#34d399) while active, and sky blue (#38bdf8, blinking until hovered or clicked during the 30s rail linger)
  // when complete, preserving red for error and waiting states.
  for (const [name, src] of [["renderer.js", rendererSrc], ["nav.js", navSrc]]) {
    assert.match(src, /function progressDotColor\(/, `${name} must define progressDotColor`);
    assert.match(src, /function setDotStyle\(/, `${name} must define setDotStyle`);
    assert.match(src, /function resolveDotIconKind\(/, `${name} must define resolveDotIconKind`);
    assert.match(src, /function makeDotStatusIconSVG\(/, `${name} must define makeDotStatusIconSVG`);
    assert.match(src, /function syncDotIcon\(/, `${name} must define syncDotIcon`);
    assert.match(src, /function resolveAgentDotColor\(/, `${name} must define resolveAgentDotColor`);
    assert.match(src, /function resolveDotTone\(/, `${name} must define resolveDotTone`);
    assert.match(src, /function syncShotPopDot\(/, `${name} must define syncShotPopDot`);
    assert.match(src, /function syncOpenFlashPopDot\(/, `${name} must define syncOpenFlashPopDot`);
    assert.match(src, /function triggerPopToneTransition\(/, `${name} must define triggerPopToneTransition`);
    assert.match(src, /function triggerDotToneTransition\(/, `${name} must define triggerDotToneTransition`);
    assert.match(src, /function resolvePluginDotProgress\(/, `${name} must define resolvePluginDotProgress`);
    assert.match(src, /function isAgentError\(/, `${name} must define isAgentError`);
    assert.match(src, /--dot-progress/, `${name} must update --dot-progress for conic progress ring`);
    assert.match(src, /waiting_for_question/, `${name} must recognize waiting_for_question`);
  }
  assert.match(stylesCss, /--dot-color:\s*#34d399;/);
  assert.match(stylesCss, /\.agent-dot\s*>\s*\.dot-status-icon\s*\{[^}]*width:\s*14px;[^}]*height:\s*14px;/);
  assert.match(stylesCss, /\.agent-dot\.is-done\s*\{[^}]*--dot-color:\s*#38bdf8;/);
  assert.match(stylesCss, /\.agent-dot\.is-done::after\s*\{[^}]*background:\s*var\(--dot-color\);[^}]*mask:\s*none;/);
  assert.match(stylesCss, /\.agent-dot\.is-error::after\s*\{[^}]*background:\s*var\(--dot-color\);[^}]*mask:\s*none;/);
  assert.match(stylesCss, /\.agent-dot\.is-quota::after\s*\{[^}]*background:\s*var\(--dot-color\);[^}]*mask:\s*none;/);
  assert.match(stylesCss, /\.agent-dot\.is-waiting::after\s*\{[^}]*background:\s*#ef4444;[^}]*mask:\s*none;/);
  assert.match(stylesCss, /\.agent-dot\.is-flash-red::after\s*\{[^}]*background-image:\s*none;[^}]*mask:\s*none;/);
  assert.match(stylesCss, /\.agent-dot\.is-flash-yellow\b/);
  assert.match(stylesCss, /\.agent-dot\.is-flash-blue\s*\{[^}]*infinite\s*!important/);
  assert.match(stylesCss, /\.agent-dot\.is-flash-blue::after\s*\{[^}]*background-image:\s*none;[^}]*mask:\s*none;/);
  assert.doesNotMatch(stylesCss, /agent-waiting-ring/);
  assert.doesNotMatch(stylesCss, /\.agent-dot\.is-flash-green\b/);
  assert.doesNotMatch(stylesCss, /button\.agent-notif-btn\.is-filtered\b/);
  assert.doesNotMatch(stylesCss, /\.agent-notif-badge\b/);
  assert.doesNotMatch(indexHtml, /data-notif-badge/);
  assert.doesNotMatch(rendererSrc, /data-notif-badge|is-filtered/);
  assert.match(stylesCss, /\.agent-shot-pop\[data-flash-kind="start"\]\s*\{[^}]*rgb\(250 204 21/);
  assert.match(stylesCss, /\.agent-shot-pop\[data-flash-kind="done"\]\s*\{[^}]*rgb\(56 189 248/);
  assert.match(stylesCss, /\.agent-shot-pop\[data-pop-tone="active"\]\s*\{[^}]*rgb\(52 211 153/);
  assert.match(stylesCss, /\.agent-shot-pop\[data-pop-transition="starting-to-active"\]/);
  assert.match(stylesCss, /\.agent-dot\[data-dot-transition="starting-to-active"\]/);
  assert.match(stylesCss, /@keyframes agent-dot-ignite-active\b/);
  assert.match(stylesCss, /@keyframes agent-pop-tone-sweep\b/);
  assert.match(stylesCss, /@keyframes agent-pop-tone-beam\b/);
  assert.match(stylesCss, /\.agent-rail-section\b/);
  assert.match(stylesCss, /\.agent-rail-section-label\b/);
  assert.match(stylesCss, /\.agent-rail-section-dots\b/);
  assert.match(stylesCss, /conic-gradient\(/);
  assert.match(stylesCss, /--dot-progress/);
  const settingsCss = fs.readFileSync(path.join(DESKTOP_DIR, "settings.css"), "utf8");
  assert.match(settingsCss, /--dot-color:\s*#34d399;/);
  assert.match(settingsCss, /\.p-dot\s*>\s*\.dot-status-icon\s*\{[^}]*width:\s*14px;[^}]*height:\s*14px;/);
  assert.match(settingsCss, /\.p-dot\.is-yellow\b/);
  assert.match(settingsCss, /\.p-dot\.is-red::after\s*\{[^}]*background-image:\s*none;[^}]*mask:\s*none;/);
  assert.match(settingsCss, /\.p-dot\.is-blue\s*\{[^}]*infinite/);
  assert.match(settingsCss, /\.p-dot\.is-blue::after\s*\{[^}]*background-image:\s*none;[^}]*mask:\s*none;/);
  assert.match(settingsSrc, /function resolveDotIconKind\(/);
  assert.match(settingsSrc, /function syncDotIcon\(/);
  assert.doesNotMatch(settingsCss, /\.p-dot\.is-green\b/);
  assert.match(settingsCss, /conic-gradient\(/);
  assert.match(settingsHtml, /Yellow blink when agent starts/);
  assert.match(settingsHtml, /Blue blink when agent finishes/);
  assert.doesNotMatch(settingsHtml, /Green blink/i);
  assert.match(settingsSrc, /× yellow\)/);
  assert.match(settingsSrc, /blue dot for 30s until hovered or clicked/);
  assert.match(settingsHtml, /until hovered, clicked, or resumed/);
  assert.match(settingsHtml, /until hovered or clicked/);
  assert.doesNotMatch(settingsSrc, /is-green/);
  for (const [name, src] of [["renderer.js", rendererSrc], ["nav.js", navSrc]]) {
    assert.match(src, /DONE_RAIL_LINGER_MS\s*=\s*30000/, `${name} must linger finished rail dots for 30s`);
    assert.match(src, /function isDoneFlashActive\(/, `${name} must define isDoneFlashActive`);
    assert.match(src, /function acknowledgeAllDoneFlashes\(/, `${name} must define acknowledgeAllDoneFlashes`);
    assert.match(src, /function acknowledgeTransientDotBlink\(/, `${name} must define acknowledgeTransientDotBlink`);
    assert.match(src, /function acknowledgeDotBlink\(/, `${name} must define acknowledgeDotBlink`);
    assert.match(src, /function acknowledgeSessionDoneFlashes\(/, `${name} must define acknowledgeSessionDoneFlashes`);
    assert.match(src, /addEventListener\("mouseenter",\s*(?:\(\)\s*=>|function\s*\(\))\s*\{[^}]*acknowledgeDotBlink\(/, `${name} must stop blinking dot on mouseenter`);
    assert.match(src, /function railSectionForAgent\(/, `${name} must group rail dots via railSectionForAgent`);
    assert.match(src, /function isAgentStarting\(/, `${name} must define isAgentStarting for yellow starting dots`);
    assert.match(src, /data-rail-section/, `${name} must render data-rail-section wrappers`);
    assert.match(src, /key:\s*"private",\s*shortLabel:\s*""/, `${name} must omit visible shortLabel for private rail section`);
    assert.match(src, /if\s*\(def\.shortLabel\)/, `${name} must skip empty rail section label elements`);
    assert.doesNotMatch(src, /shortLabel:\s*"Priv"/, `${name} must not display "Priv" rail label`);
    assert.match(src, /is-flash-yellow/, `${name} must use yellow start flash class`);
    assert.match(src, /is-flash-blue/, `${name} must use blue done flash class`);
    assert.doesNotMatch(src, /is-flash-green/, `${name} must not use legacy green done flash class`);
  }
});

test("serializeConfig preserves explicit showProgressBarExplicit flag only when boolean", () => {
  const { serializeConfig } = require(path.join(DESKTOP_DIR, "token-store.js"));
  const withoutFlag = serializeConfig({
    apiUrl: "http://127.0.0.1:8787",
    appUrl: "http://127.0.0.1:8787",
    token: "",
    preferences: { showProgressBar: false },
  });
  assert.equal("showProgressBarExplicit" in withoutFlag, false);

  const withFalse = serializeConfig({
    apiUrl: "http://127.0.0.1:8787",
    appUrl: "http://127.0.0.1:8787",
    token: "",
    preferences: { showProgressBar: false },
    showProgressBarExplicit: false,
  });
  assert.equal(withFalse.showProgressBarExplicit, false);

  const withTrue = serializeConfig({
    apiUrl: "http://127.0.0.1:8787",
    appUrl: "http://127.0.0.1:8787",
    token: "",
    preferences: { showProgressBar: true },
    showProgressBarExplicit: true,
  });
  assert.equal(withTrue.showProgressBarExplicit, true);

  assert.equal("loginItemAppliedPath" in withoutFlag, false);
  const withLoginPath = serializeConfig({
    apiUrl: "http://127.0.0.1:8787",
    appUrl: "http://127.0.0.1:8787",
    token: "",
    preferences: { openAtLogin: true },
    loginItemAppliedPath: "  /Applications/23step Overlay.app  ",
  });
  assert.equal(withLoginPath.loginItemAppliedPath, "/Applications/23step Overlay.app");
});

test("reopened running runs clamp progress <= 96, clear blue done flash, and stay green in renderer.js and nav.js", () => {
  const extractFn = (src, name) => {
    const start = src.indexOf(`function ${name}(`);
    assert.ok(start >= 0, `missing function ${name}`);
    const braceStart = src.indexOf("{", start);
    let depth = 0;
    for (let i = braceStart; i < src.length; i++) {
      if (src[i] === "{") depth++;
      else if (src[i] === "}") {
        depth--;
        if (depth === 0) return src.slice(start, i + 1);
      }
    }
    throw new Error(`unterminated function ${name}`);
  };

  const targets = [
    ["renderer.js", fs.readFileSync(path.join(DESKTOP_DIR, "renderer.js"), "utf8")],
    ["nav.js", fs.readFileSync(path.resolve(DESKTOP_DIR, "..", "cli", "pkg", "viewer", "assets", "nav.js"), "utf8")],
  ];

  for (const [name, src] of targets) {
    assert.doesNotThrow(() => new vm.Script(src, { filename: name }), `${name} must parse cleanly`);

    const fns = [
      "isAgentStarting",
      "progressDotColor",
      "resolveAgentDotColor",
      "computeLiveProgressPct",
      "resolveDotIconKind",
    ]
      .map((fn) => extractFn(src, fn))
      .join("\n");

    const ctx = vm.createContext({
      isAgentWaitingForUser: (a) => !!(a && a.stage === "waiting_for_user"),
      isAgentError: (a) => !!(a && a.stage === "error"),
      Number,
      Math,
      Date,
      String,
      isFinite,
    });
    vm.runInContext(
      `${fns}\nthis.api = { resolveAgentDotColor, computeLiveProgressPct, progressDotColor, resolveDotIconKind };`,
      ctx
    );
    const { resolveAgentDotColor, computeLiveProgressPct, progressDotColor, resolveDotIconKind } = ctx.api;

    const fakeDot = (...classes) => ({ classList: { contains: (c) => classes.includes(c) } });
    assert.equal(resolveDotIconKind(fakeDot("agent-dot")), "", `${name}: running dot should have no icon`);
    assert.equal(resolveDotIconKind(fakeDot("agent-dot", "is-flash-yellow")), "", `${name}: starting dot should have no icon`);
    assert.equal(resolveDotIconKind(fakeDot("agent-dot", "is-done")), "done", `${name}: steady blue dot should show checkmark`);
    assert.equal(resolveDotIconKind(fakeDot("agent-dot", "is-flash-blue")), "done", `${name}: blinking blue dot should show checkmark`);
    assert.equal(resolveDotIconKind(fakeDot("p-dot", "is-blue")), "done", `${name}: blue preview dot should show checkmark`);
    assert.equal(resolveDotIconKind(fakeDot("agent-dot", "is-waiting")), "waiting", `${name}: steady red waiting dot should show question mark`);
    assert.equal(resolveDotIconKind(fakeDot("agent-dot", "is-waiting", "is-flash-red")), "waiting", `${name}: blinking red waiting dot should show question mark`);
    assert.equal(resolveDotIconKind(fakeDot("p-dot", "is-red")), "waiting", `${name}: red preview dot should show question mark`);
    assert.equal(resolveDotIconKind(fakeDot("agent-dot", "is-error")), "error", `${name}: red error dot should show cross`);
    assert.equal(resolveDotIconKind(fakeDot("agent-dot", "is-quota")), "error", `${name}: red quota dot should show cross`);

    // A previously finalized run with latched maxProgress=100 reopened to running must clamp <= 96 and stay green.
    const now = 1_700_000_000_000;
    const staleAnim = { maxProgress: 100, anchorProgress: 72, anchorCeiling: 84, anchorAtMs: now };
    const reopenedRun = { running: true, finalized: false, stage: "running_tool", progress: 72, expected_ms: 60000 };
    const pct = computeLiveProgressPct(reopenedRun, staleAnim, now);
    assert.ok(pct <= 96, `${name}: expected running progress <= 96 after stale maxProgress=100, got ${pct}`);
    assert.ok(staleAnim.maxProgress <= 96, `${name}: expected anim.maxProgress clamped <= 96, got ${staleAnim.maxProgress}`);
    assert.equal(
      resolveAgentDotColor(reopenedRun, staleAnim, now, 100),
      "#34d399",
      `${name}: running unfinalized run must never turn blue even with pctOverride=100`
    );

    // Waiting-for-user reopened after maxProgress=100 also clamps anim.maxProgress <= 96 and stays red.
    const waitAnim = { maxProgress: 100, anchorProgress: 55, anchorCeiling: 55, anchorAtMs: now };
    const waitRun = { running: true, finalized: false, stage: "waiting_for_user", progress: 55 };
    assert.ok(computeLiveProgressPct(waitRun, waitAnim, now) <= 96);
    assert.ok(waitAnim.maxProgress <= 96);
    assert.equal(resolveAgentDotColor(waitRun, waitAnim, now, 100), "#ef4444");

    // Starting stays yellow; finalized/stopped stays blue; raw progressDotColor(100) remains blue.
    assert.equal(
      resolveAgentDotColor({ running: true, finalized: false, stage: "starting", progress: 10 }, null, now, 100),
      "#facc15"
    );
    assert.equal(
      resolveAgentDotColor({ running: false, finalized: true, stage: "completed", progress: 100 }, null, now, 100),
      "#38bdf8"
    );
    assert.equal(
      resolveAgentDotColor({ running: false, finalized: false, stage: "completed", progress: 80 }, null, now, 80),
      "#38bdf8"
    );
    assert.equal(progressDotColor(100), "#38bdf8");

    // Apply() reopen cleanup and running guards must exist in both widgets.
    assert.match(src, /if\s*\(a\.running && !a\.finalized\)/, `${name} must guard running branch with !a.finalized`);
    assert.match(src, /anim\.maxProgress = prog;\s*anim\.flashBlueUntil = 0;/, `${name} must reset maxProgress and flashBlueUntil on reopen`);
    assert.match(src, /curFlashKind === "done" && agent\.running && !agent\.finalized/, `${name} must dismiss done flash popup when reopened`);
    assert.match(src, /pAnim\.flashBlueUntil = 0;\s*pAnim\.doneFlashAcked = false;\s*pAnim\.railDoneUntil = 0;/, `${name} must clear plugin flashBlueUntil when running again`);
  }
});

test("popup dot tone stays synced with collapsed rail dot and triggers transitions in renderer.js and nav.js", () => {
  const extractFn = (src, name) => {
    const start = src.indexOf(`function ${name}(`);
    assert.ok(start >= 0, `missing function ${name}`);
    const braceStart = src.indexOf("{", start);
    let depth = 0;
    for (let i = braceStart; i < src.length; i++) {
      if (src[i] === "{") depth++;
      else if (src[i] === "}") {
        depth--;
        if (depth === 0) return src.slice(start, i + 1);
      }
    }
    throw new Error(`unterminated function ${name}`);
  };

  const makeEl = () => {
    const attrs = new Map();
    const styles = new Map();
    const el = {
      className: "",
      hidden: false,
      firstChild: null,
      offsetWidth: 10,
      style: {
        setProperty: (k, v) => styles.set(k, String(v)),
        getPropertyValue: (k) => styles.get(k) || "",
      },
      classList: {
        contains: (c) => el.className.split(/\s+/).filter(Boolean).includes(c),
        add: (...cs) => {
          const cur = new Set(el.className.split(/\s+/).filter(Boolean));
          for (const c of cs) cur.add(c);
          el.className = Array.from(cur).join(" ");
        },
        remove: (...cs) => {
          const cur = new Set(el.className.split(/\s+/).filter(Boolean));
          for (const c of cs) cur.delete(c);
          el.className = Array.from(cur).join(" ");
        },
        toggle: (c, force) => {
          const has = el.classList.contains(c);
          const on = typeof force === "boolean" ? force : !has;
          if (on) el.classList.add(c);
          else el.classList.remove(c);
          return on;
        },
      },
      setAttribute: (k, v) => attrs.set(k, String(v)),
      getAttribute: (k) => (attrs.has(k) ? attrs.get(k) : null),
      hasAttribute: (k) => attrs.has(k),
      removeAttribute: (k) => attrs.delete(k),
      appendChild: (c) => { el.firstChild = c; return c; },
      removeChild: () => { el.firstChild = null; },
    };
    return el;
  };

  const targets = [
    ["renderer.js", fs.readFileSync(path.join(DESKTOP_DIR, "renderer.js"), "utf8")],
    ["nav.js", fs.readFileSync(path.resolve(DESKTOP_DIR, "..", "cli", "pkg", "viewer", "assets", "nav.js"), "utf8")],
  ];

  for (const [name, src] of targets) {
    const shotPop = makeEl();
    const shotDot = makeEl();
    const railDot = makeEl();
    const animByID = {};
    const timers = [];

    const fns = [
      "isAgentStarting",
      "isAgentWaitingForUser",
      "isAgentError",
      "progressDotColor",
      "computeLiveProgressPct",
      "resolveAgentDotColor",
      "resolveDotTone",
      "resolveDotIconKind",
      "setDotStyle",
      "clearDotToneTransition",
      "triggerDotToneTransition",
      "clearPopToneTransition",
      "triggerPopToneTransition",
      "applyDotClasses",
      "syncShotPopDot",
    ]
      .map((fn) => extractFn(src, fn))
      .join("\n");

    const ctx = vm.createContext({
      shotPop,
      shotDot,
      popTransitionTimer: null,
      prefs: {
        startFlashEnabled: true,
        doneFlashEnabled: true,
        questionFlashEnabled: true,
        questionSurfaceFlashEnabled: false,
        shotBlinkEnabled: true,
      },
      ensureAnim: (id) => {
        if (!animByID[id]) {
          animByID[id] = {
            flashYellowUntil: 0,
            flashBlueUntil: 0,
            shotBlinkUntil: 0,
            waitingFlashAcked: false,
            doneFlashAcked: false,
            maxProgress: 0,
            anchorProgress: 0,
            anchorCeiling: 0,
            anchorAtMs: 0,
          };
        }
        return animByID[id];
      },
      hasActiveWatchtowerAlertForAgent: () => false,
      isWaitingFlashActive: (ag, an) => !!(ag && ag.running && !ag.finalized && (ag.status === "waiting_for_user" || ag.stage === "waiting_for_user") && !(an && an.waitingFlashAcked)),
      isWaitingSurfaceFlashActive: () => false,
      isDoneFlashActive: (ag, an, now) => !!(ag && ag.finalized && !ag.running && ag.stage !== "error" && !(an && an.doneFlashAcked) && an && an.flashBlueUntil > now),
      syncDotIcon: (el) => {
        const k = ctx.api.resolveDotIconKind(el);
        if (k) el.setAttribute("data-dot-icon", k);
        else el.removeAttribute("data-dot-icon");
      },
      setTimeout: (fn) => {
        const id = timers.length + 1;
        timers.push({ id, fn, cleared: false });
        return id;
      },
      clearTimeout: (id) => {
        const t = timers.find((x) => x.id === id);
        if (t) t.cleared = true;
      },
      Number,
      Math,
      Date,
      String,
      isFinite,
    });
    vm.runInContext(
      `${fns}\nthis.api = { resolveDotTone, resolveDotIconKind, applyDotClasses, syncShotPopDot };`,
      ctx
    );

    const now = 1_700_000_000_000;
    const anim = ctx.ensureAnim("r1");
    anim.flashYellowUntil = now + 1840;
    const agent = { run_id: "r1", running: true, finalized: false, stage: "thinking", progress: 18 };

    // 1. Start opens synced yellow on both collapsed rail dot and popup dot (no stale transition).
    shotPop.setAttribute("data-flash-kind", "start");
    ctx.api.applyDotClasses(railDot, agent, anim, now);
    ctx.api.syncShotPopDot(agent, now, { opening: true });
    assert.equal(shotDot.className, railDot.className, `${name}: initial start dot classes must match rail`);
    assert.equal(shotDot.getAttribute("data-dot-tone"), "starting");
    assert.equal(shotPop.getAttribute("data-pop-tone"), "starting");
    assert.equal(shotPop.getAttribute("data-pop-transition"), null);
    assert.equal(shotDot.getAttribute("data-dot-transition"), null);

    // 2. Yellow blink expires -> BOTH dots and popup transition yellow -> green with starting-to-active animation!
    const tActive = now + 2200;
    anim.flashYellowUntil = 0;
    ctx.api.applyDotClasses(railDot, agent, anim, tActive);
    ctx.api.syncShotPopDot(agent, tActive, { opening: false });
    assert.equal(shotDot.className, railDot.className, `${name}: active dot classes must match rail`);
    assert.equal(shotDot.style.getPropertyValue("--dot-color"), "#34d399");
    assert.equal(railDot.style.getPropertyValue("--dot-color"), "#34d399");
    assert.equal(shotDot.getAttribute("data-dot-tone"), "active");
    assert.equal(shotDot.getAttribute("data-dot-transition"), "starting-to-active");
    assert.equal(railDot.getAttribute("data-dot-transition"), "starting-to-active");
    assert.equal(shotPop.getAttribute("data-pop-tone"), "active");
    assert.equal(shotPop.getAttribute("data-pop-transition"), "starting-to-active");

    // 3. Agent finishes while start popup is still open -> BOTH dots sync to blinking blue checkmark + to-done sweep!
    const tDone = tActive + 1500;
    agent.running = false;
    agent.finalized = true;
    agent.stage = "completed";
    anim.flashBlueUntil = tDone + 30000;
    ctx.api.applyDotClasses(railDot, agent, anim, tDone);
    ctx.api.syncShotPopDot(agent, tDone, { opening: false });
    assert.equal(shotDot.className, railDot.className, `${name}: done dot classes must match rail`);
    assert.equal(shotDot.getAttribute("data-dot-icon"), "done");
    assert.equal(shotPop.getAttribute("data-pop-tone"), "done");
    assert.equal(shotPop.getAttribute("data-pop-transition"), "to-done");

    // 4. Acking blue flash keeps tone="done" (no spurious transition) and drops is-flash-blue on both dots!
    anim.doneFlashAcked = true;
    anim.flashBlueUntil = 0;
    shotPop.removeAttribute("data-pop-transition");
    ctx.api.applyDotClasses(railDot, agent, anim, tDone + 100);
    ctx.api.syncShotPopDot(agent, tDone + 100, { opening: false });
    assert.equal(shotDot.className, railDot.className, `${name}: acked done dot classes must match rail`);
    assert.ok(shotDot.classList.contains("is-done") && !shotDot.classList.contains("is-flash-blue"));
    assert.equal(shotPop.getAttribute("data-pop-transition"), null);
  }
});

test("session status stays unified across Live/Background tabs, header counts, and collapsed rail in renderer.js and nav.js", () => {
  const rendererSrc = fs.readFileSync(path.join(DESKTOP_DIR, "renderer.js"), "utf8");
  const navSrc = fs.readFileSync(
    path.join(DESKTOP_DIR, "..", "cli", "pkg", "viewer", "assets", "nav.js"),
    "utf8"
  );

  function extractFn(src, name) {
    const start = src.indexOf(`function ${name}(`);
    assert.ok(start >= 0, `expected function ${name}`);
    const bodyStart = src.indexOf("{", start);
    let depth = 0;
    for (let i = bodyStart; i < src.length; i++) {
      if (src[i] === "{") depth++;
      else if (src[i] === "}") {
        depth--;
        if (depth === 0) return src.slice(start, i + 1);
      }
    }
    throw new Error(`unterminated function ${name}`);
  }

  for (const [name, src] of [
    ["renderer.js", rendererSrc],
    ["nav.js", navSrc],
  ]) {
    const fns = [
      "stripSyntheticChildSessionSuffix",
      "buildAllKnownAgentsMap",
      "effectiveSessionKey",
      "buildRunningSessionKeys",
      "clearLingeringDoneForActiveSessions",
      "groupTabRunsIntoSessions",
      "buildRailItemIDs",
    ]
      .map((fn) => extractFn(src, fn))
      .join("\n");

    let shotPopHidden = false;
    let shotPopKind = "done";
    let hideShotPopCalls = 0;
    const state = {
      previewAgent: null,
      agentsByID: {},
      doneByID: {},
      runningOrder: [],
      doneOrder: [],
      pluginsRunningOrder: [],
      pluginsRunningByID: {},
      pluginsDoneOrder: [],
      pluginsDoneByID: {},
      animByID: {},
      flashRunID: "",
      shotPop: {
        get hidden() {
          return shotPopHidden;
        },
        getAttribute(attr) {
          return attr === "data-flash-kind" ? shotPopKind : null;
        },
      },
      hideShotPop() {
        hideShotPopCalls++;
        shotPopHidden = true;
      },
      resolveSessionMeta: (key) => ({
        title: key,
        tooltip: key,
        href: "/app/sessions/" + key,
        openUrl: "/app/sessions/" + key,
        harnessAction: null,
        isPreview: false,
      }),
      isAgentQuiet: (a) => !!(a && a.is_background),
      isPluginQuiet: () => true,
      getActiveWatchtowerAlerts: () => [],
      lookupAgent: (id) => state.agentsByID[id] || state.doneByID[id] || null,
      watchtowerAlertMatchesAgent: () => false,
      Number,
      String,
      Array,
      Object,
      Date,
    };

    const ctx = vm.createContext(state);
    vm.runInContext(
      `${fns}\nthis.api = { stripSyntheticChildSessionSuffix, buildAllKnownAgentsMap, effectiveSessionKey, buildRunningSessionKeys, clearLingeringDoneForActiveSessions, groupTabRunsIntoSessions, buildRailItemIDs };`,
      ctx
    );

    const now = 1_796_919_650_000;

    // 1. stripSyntheticChildSessionSuffix handles wakeups/bg-tasks and preserves user session names with -bg-.
    assert.equal(
      ctx.api.stripSyntheticChildSessionSuffix(
        "gemini-agent-14f9e769-wakeup-next-120-1796919595",
        "wakeup"
      ),
      "gemini-agent-14f9e769",
      `${name}: wakeup suffix stripped`
    );
    assert.equal(
      ctx.api.stripSyntheticChildSessionSuffix("sess-parent-bg-task-42", "command"),
      "sess-parent",
      `${name}: bg-task suffix stripped`
    );
    assert.equal(
      ctx.api.stripSyntheticChildSessionSuffix("my-bg-feature", ""),
      "my-bg-feature",
      `${name}: non-synthetic -bg- preserved when kind is empty`
    );

    // 2. Cross-tab Direction 1: foreground running in Live + prior foreground done + 2 done wakeups (one out-of-window).
    const fgRunning = {
      run_id: "r-cut",
      session_id: "sess-merge",
      previous_run_id: "r-prev",
      running: true,
      finalized: false,
      is_background: false,
      created_unix_ms: now - 5000,
    };
    const fgDone = {
      run_id: "r-prev",
      session_id: "sess-merge",
      running: false,
      finalized: true,
      is_background: false,
      created_unix_ms: now - 60000,
    };
    const bgWakeup1 = {
      run_id: "r-w1",
      session_id: "sess-merge-wakeup-next-120-1796919595",
      previous_run_id: "r-prev",
      running: false,
      finalized: true,
      is_background: true,
      background_kind: "wakeup",
      created_unix_ms: now - 20000,
    };
    const bgWakeupOrphan = {
      run_id: "r-w2",
      session_id: "sess-merge-wakeup-next-99-1796917000",
      previous_run_id: "r-evicted-ancestor",
      running: false,
      finalized: true,
      is_background: true,
      background_kind: "wakeup",
      created_unix_ms: now - 40000,
    };
    const bgOnlyDone = {
      run_id: "r-xconn",
      session_id: "sess-xconn",
      running: false,
      finalized: true,
      is_background: true,
      background_kind: "background",
      created_unix_ms: now - 30000,
    };

    ctx.agentsByID = { "r-cut": fgRunning };
    ctx.runningOrder = ["r-cut"];
    ctx.doneByID = {
      "r-prev": fgDone,
      "r-w1": bgWakeup1,
      "r-w2": bgWakeupOrphan,
      "r-xconn": bgOnlyDone,
    };
    ctx.doneOrder = ["r-w1", "r-xconn", "r-w2", "r-prev"];

    const allByID = ctx.api.buildAllKnownAgentsMap();
    const activeKeys = ctx.api.buildRunningSessionKeys(allByID);
    assert.equal(activeKeys["sess-merge"], true, `${name}: sess-merge must be active`);
    assert.equal(
      ctx.api.effectiveSessionKey(bgWakeupOrphan, allByID),
      "sess-merge",
      `${name}: out-of-window wakeup resolves to parent session`
    );

    const liveGrouped = ctx.api.groupTabRunsIntoSessions([fgRunning], [fgDone], allByID, activeKeys);
    assert.equal(liveGrouped.runningGroups.length, 1, `${name}: Live has 1 running session`);
    assert.equal(liveGrouped.runningGroups[0].doneRuns.length, 1, `${name}: prior turn folded into running session`);
    assert.equal(liveGrouped.doneGroups.length, 0, `${name}: Live has 0 completed top-level sessions`);

    const bgGrouped = ctx.api.groupTabRunsIntoSessions(
      [],
      [bgWakeup1, bgWakeupOrphan, bgOnlyDone],
      allByID,
      activeKeys
    );
    assert.equal(bgGrouped.runningGroups.length, 0);
    assert.deepEqual(
      Array.from(bgGrouped.doneGroups.map((g) => g.key)),
      ["sess-xconn"],
      `${name}: Background COMPLETED must omit sess-merge while running in Live`
    );

    // 3. Cross-tab Direction 2: foreground done in Live while background subagent is still running.
    const bgSubRunning = {
      run_id: "r-sub",
      session_id: "sess-merge-bg-task-5",
      previous_run_id: "r-prev",
      running: true,
      finalized: false,
      is_background: true,
      background_kind: "subagent",
      created_unix_ms: now - 3000,
    };
    ctx.agentsByID = { "r-sub": bgSubRunning };
    ctx.runningOrder = ["r-sub"];
    ctx.doneByID = { "r-prev": fgDone, "r-w1": bgWakeup1 };
    ctx.doneOrder = ["r-prev", "r-w1"];

    const allByID2 = ctx.api.buildAllKnownAgentsMap();
    const activeKeys2 = ctx.api.buildRunningSessionKeys(allByID2);
    const liveGrouped2 = ctx.api.groupTabRunsIntoSessions([], [fgDone], allByID2, activeKeys2);
    assert.equal(
      liveGrouped2.doneGroups.length,
      0,
      `${name}: Live COMPLETED must omit sess-merge while subagent runs in Background`
    );
    const bgGrouped2 = ctx.api.groupTabRunsIntoSessions([bgSubRunning], [bgWakeup1], allByID2, activeKeys2);
    assert.equal(bgGrouped2.runningGroups.length, 1);
    assert.equal(bgGrouped2.runningGroups[0].doneRuns.length, 1);

    // 4. Collapsed rail: active follow-up turn suppresses lingering done dot & clears its done popup/flash,
    //    while preserving another completed session's lingering dot; completed sessions emit at most 1 rail dot.
    const otherDone = {
      run_id: "r-other",
      session_id: "sess-other",
      running: false,
      finalized: true,
      is_background: false,
    };
    ctx.agentsByID = { "r-cut": fgRunning };
    ctx.runningOrder = ["r-cut"];
    ctx.doneByID = { "r-prev": fgDone, "r-other": otherDone };
    ctx.doneOrder = ["r-prev", "r-other"];
    ctx.animByID = {
      "r-prev": { flashBlueUntil: now + 20000, railDoneUntil: now + 20000, doneFlashAcked: false },
      "r-other": { flashBlueUntil: now + 20000, railDoneUntil: now + 20000, doneFlashAcked: false },
    };
    ctx.flashRunID = "r-prev";
    shotPopHidden = false;
    shotPopKind = "done";
    hideShotPopCalls = 0;

    assert.deepEqual(
      Array.from(ctx.api.buildRailItemIDs(now)),
      ["r-cut", "r-other"],
      `${name}: buildRailItemIDs suppresses lingering done dot for active session`
    );
    ctx.api.clearLingeringDoneForActiveSessions();
    assert.equal(ctx.animByID["r-prev"].railDoneUntil, 0, `${name}: cleared prior turn railDoneUntil`);
    assert.equal(ctx.animByID["r-prev"].flashBlueUntil, 0, `${name}: cleared prior turn flashBlueUntil`);
    assert.equal(hideShotPopCalls, 1, `${name}: closed stale done popup for active session`);
    assert.ok(ctx.animByID["r-other"].railDoneUntil > now, `${name}: unrelated completed session preserved`);

    // Two completed turns finishing within 30s in the same completed session emit only 1 rail dot.
    const fgDone2 = {
      run_id: "r-cut",
      session_id: "sess-merge",
      previous_run_id: "r-prev",
      running: false,
      finalized: true,
      is_background: false,
    };
    ctx.agentsByID = {};
    ctx.runningOrder = [];
    ctx.doneByID = { "r-cut": fgDone2, "r-prev": fgDone };
    ctx.doneOrder = ["r-cut", "r-prev"];
    ctx.animByID = {
      "r-cut": { flashBlueUntil: now + 25000, railDoneUntil: now + 25000, doneFlashAcked: false },
      "r-prev": { flashBlueUntil: now + 10000, railDoneUntil: now + 10000, doneFlashAcked: false },
    };
    assert.deepEqual(
      Array.from(ctx.api.buildRailItemIDs(now)),
      ["r-cut"],
      `${name}: completed session emits at most one lingering rail dot`
    );
  }
});

test("default live widget popups disable start and completion while keeping questions, screenshots, and blinks enabled in renderer.js and nav.js", () => {
  const files = [
    { name: "desktop/renderer.js", file: path.join(DESKTOP_DIR, "renderer.js"), prefsVar: "prefs" },
    { name: "cli/pkg/viewer/assets/nav.js", file: path.join(DESKTOP_DIR, "..", "cli", "pkg", "viewer", "assets", "nav.js"), prefsVar: "DEFAULT_UI_PREFS" },
  ];

  for (const { name, file, prefsVar } of files) {
    const src = fs.readFileSync(file, "utf8");
    const prefsMatch = src.match(new RegExp(`(?:let|var)\\s+${prefsVar}\\s*=\\s*\\{[\\s\\S]*?\\n  \\};`));
    assert.ok(prefsMatch, `${name}: could not find ${prefsVar} block`);
    const canShowMatch = src.match(
      /function canShowStartPopup\(\)[\s\S]*?function canShowDonePopup\(\)\s*\{[\s\S]*?\n  \}/
    );
    assert.ok(canShowMatch, `${name}: could not find canShow*Popup block`);
    const presetMatch = src.match(
      /function detectNotificationPreset\(p\)[\s\S]*?function formatNotificationSummary\(p\)\s*\{[\s\S]*?\n  \}/
    );
    assert.ok(presetMatch, `${name}: could not find notification preset helper block`);

    const snippet = `
      ${prefsMatch[0]}
      ${prefsVar === "prefs" ? "" : `var prefs = ${prefsVar};`}
      ${canShowMatch[0]}
      ${presetMatch[0]}
      ({
        prefs: prefs,
        canShowStartPopup: canShowStartPopup,
        canShowQuestionPopup: canShowQuestionPopup,
        canShowDonePopup: canShowDonePopup,
        detectNotificationPreset: detectNotificationPreset,
        formatNotificationSummary: formatNotificationSummary
      })
    `;
    const api = vm.runInNewContext(snippet, { DEFAULT_PANEL_WIDTH: 400 });
    assert.equal(api.prefs.shotPopupEnabled, true, `${name}: shotPopupEnabled default`);
    assert.equal(api.prefs.startPopupsEnabled, false, `${name}: startPopupsEnabled default`);
    assert.equal(api.prefs.questionPopupsEnabled, true, `${name}: questionPopupsEnabled default`);
    assert.equal(api.prefs.donePopupsEnabled, false, `${name}: donePopupsEnabled default`);
    assert.equal(api.prefs.screenshotPopupsEnabled, true, `${name}: screenshotPopupsEnabled default`);
    assert.equal(api.prefs.startFlashEnabled, true, `${name}: startFlashEnabled default`);
    assert.equal(api.prefs.questionFlashEnabled, true, `${name}: questionFlashEnabled default`);
    assert.equal(api.prefs.doneFlashEnabled, true, `${name}: doneFlashEnabled default`);
    assert.equal(api.prefs.shotBlinkEnabled, true, `${name}: shotBlinkEnabled default`);

    assert.equal(api.canShowStartPopup(), false, `${name}: start popup suppressed by default`);
    assert.equal(api.canShowQuestionPopup(), true, `${name}: question popup enabled by default`);
    assert.equal(api.canShowDonePopup(), false, `${name}: done popup suppressed by default`);
    assert.equal(api.detectNotificationPreset(api.prefs), "custom", `${name}: default is distinct from all/question_shot/quiet`);
    assert.equal(api.formatNotificationSummary(api.prefs), "Default", `${name}: default summary reads Default`);
    // Missing startPopupsEnabled / donePopupsEnabled keys in partial objects must stay off by default.
    assert.equal(api.formatNotificationSummary({}), "Default", `${name}: empty partial prefs resolve to Default`);
    assert.equal(
      api.detectNotificationPreset({
        shotPopupEnabled: true,
        startPopupsEnabled: true,
        questionPopupsEnabled: true,
        donePopupsEnabled: true,
        screenshotPopupsEnabled: true,
        startFlashEnabled: true,
        questionFlashEnabled: true,
        doneFlashEnabled: true,
        shotBlinkEnabled: true,
      }),
      "all",
      `${name}: explicit all flags detect all preset`
    );
  }
});

test("Agents settings tab groups opt-ins and Commit Ready dropdown + auto-launch are wired across desktop files", () => {
  const settingsHtml = fs.readFileSync(path.join(DESKTOP_DIR, "settings.html"), "utf8");
  const agentsTabBtn = settingsHtml.match(/<button[^>]*data-settings-tab="agents"[^>]*>/);
  assert.ok(agentsTabBtn, "desktop settings.html must include Agents tab button");

  const agentsPanelIdx = settingsHtml.indexOf('id="panel-agents"');
  const notifPanelIdx = settingsHtml.indexOf('id="panel-notifications"');
  assert.ok(agentsPanelIdx > 0 && notifPanelIdx > agentsPanelIdx, "panel-agents must appear before panel-notifications");

  for (const id of [
    "pref-enable-remote-launches",
    "pref-show-progress",
    "pref-ask-in-23step",
    "pref-commit-ready",
    "pref-auto-launch-commit-actions",
  ]) {
    const idx = settingsHtml.indexOf(`id="${id}"`);
    assert.ok(idx > agentsPanelIdx && idx < notifPanelIdx, `#${id} must be inside #panel-agents`);
  }
  for (const optInId of ["pref-commit-ready", "pref-auto-launch-commit-actions"]) {
    const m = settingsHtml.match(new RegExp(`<input[^>]*id="${optInId}"[^>]*>`));
    assert.ok(m, `settings.html must include #${optInId}`);
    assert.ok(!/\bchecked\b/i.test(m[0]), `#${optInId} must default to unchecked (opt-in)`);
  }

  const mainSrc = fs.readFileSync(path.join(DESKTOP_DIR, "main.js"), "utf8");
  assert.match(mainSrc, /commitReady:\s*false/, "DEFAULT_PREFERENCES must default commitReady to false");
  assert.match(mainSrc, /autoLaunchCommitActions:\s*false/, "DEFAULT_PREFERENCES must default autoLaunchCommitActions to false");
  assert.match(mainSrc, /ipcMain\.handle\("quick-launch-commit-action"/, "main.js must handle quick-launch-commit-action IPC");
  assert.match(mainSrc, /commit_ready:/, "main.js must sync commit_ready with server");
  assert.match(mainSrc, /auto_launch_commit_actions:/, "main.js must sync auto_launch_commit_actions with server");

  const preloadSrc = fs.readFileSync(path.join(DESKTOP_DIR, "preload.js"), "utf8");
  assert.match(preloadSrc, /quickLaunchCommitAction:/, "preload.js must expose quickLaunchCommitAction");

  const rendererSrc = fs.readFileSync(path.join(DESKTOP_DIR, "renderer.js"), "utf8");
  assert.match(rendererSrc, /createDesktopCommitReadyMenu\(/, "renderer.js must define createDesktopCommitReadyMenu");
  assert.match(rendererSrc, /data-commit-ready-menu/, "renderer.js must render data-commit-ready-menu");
  assert.match(rendererSrc, /data-commit-auto-launch/, "renderer.js must render auto-launch checkbox inside menu");
  assert.match(rendererSrc, /quickLaunchCommitAction\(/, "renderer.js must call quickLaunchCommitAction when auto-launch is checked");

  const tokenStore = require(path.join(DESKTOP_DIR, "token-store.js"));
  const serialized = tokenStore.serializeConfig({
    apiUrl: "http://127.0.0.1:8787",
    appUrl: "http://127.0.0.1:8787",
    preferences: {
      commitReady: true,
      autoLaunchCommitActions: true,
    },
  });
  assert.equal(serialized.preferences.commitReady, true, "serializeConfig must preserve commitReady");
  assert.equal(serialized.preferences.autoLaunchCommitActions, true, "serializeConfig must preserve autoLaunchCommitActions");
});

test("Inline Follow-Up composer and quick-launch-followup IPC are wired across desktop and web assets", () => {
  const preloadSrc = fs.readFileSync(path.join(DESKTOP_DIR, "preload.js"), "utf8");
  assert.match(preloadSrc, /quickLaunchFollowUp:/, "preload.js must expose quickLaunchFollowUp");

  const mainSrc = fs.readFileSync(path.join(DESKTOP_DIR, "main.js"), "utf8");
  assert.match(mainSrc, /ipcMain\.handle\("quick-launch-followup"/, "main.js must handle quick-launch-followup IPC");
  assert.match(mainSrc, /launch_open_url:/, "main.js transformPayload must hydrate followup.launch_open_url");
  assert.match(mainSrc, /prefer_sidecar:\s*payload\.prefer_sidecar === true/, "main.js must forward prefer_sidecar boolean");

  const rendererSrc = fs.readFileSync(path.join(DESKTOP_DIR, "renderer.js"), "utf8");
  assert.match(rendererSrc, /createDesktopFollowUpToggleButton\(/, "renderer.js must define createDesktopFollowUpToggleButton");
  assert.match(rendererSrc, /renderDesktopFollowUpComposer\(/, "renderer.js must define renderDesktopFollowUpComposer");
  assert.match(rendererSrc, /quickLaunchFollowUp\(/, "renderer.js must invoke quickLaunchFollowUp");
  assert.match(rendererSrc, /isFocusedInFollowUp\(/, "renderer.js must guard re-renders while typing in follow-up textarea");
  assert.match(rendererSrc, /classList\.contains\("fu-input"\)/, "renderer.js must keep overlay focusable while typing in .fu-input");

  const stylesSrc = fs.readFileSync(path.join(DESKTOP_DIR, "styles.css"), "utf8");
  assert.match(stylesSrc, /\.fu-composer\b/, "desktop/styles.css must style .fu-composer");
  assert.match(stylesSrc, /\.fu-badge\.is-sidecar\b/, "desktop/styles.css must style .fu-badge.is-sidecar");
  assert.match(stylesSrc, /\.fu-badge\.is-offline\b/, "desktop/styles.css must style .fu-badge.is-offline");
  assert.match(stylesSrc, /\.fu-sidecar-note\b/, "desktop/styles.css must style .fu-sidecar-note");
  assert.match(rendererSrc, /fu\.sidecar_setup_cmd/, "renderer.js must surface sidecar_setup_cmd when sidecar is offline");

  const navSrc = fs.readFileSync(path.join(DESKTOP_DIR, "..", "cli", "pkg", "viewer", "assets", "nav.js"), "utf8");
  assert.match(navSrc, /createFollowUpToggleButton\(/, "nav.js must define createFollowUpToggleButton");
  assert.match(navSrc, /renderFollowUpComposer\(/, "nav.js must define renderFollowUpComposer");
  assert.match(navSrc, /prefer_sidecar:\s*fu\.transport === "sidecar"/, "nav.js must pass prefer_sidecar only for sidecar transport");
  assert.match(navSrc, /isFocusedInFollowUp\(/, "nav.js must guard re-renders while typing in follow-up textarea");
  assert.match(navSrc, /fu\.sidecar_setup_cmd/, "nav.js must surface sidecar_setup_cmd when sidecar is offline");

  const stepSrc = fs.readFileSync(path.join(DESKTOP_DIR, "..", "cli", "pkg", "viewer", "assets", "step.js"), "utf8");
  assert.match(stepSrc, /function renderStepFollowUp\(/, "step.js must define renderStepFollowUp");
  assert.match(stepSrc, /data-step-followup/, "step.js must render Replay UI follow-up composer");
  assert.match(stepSrc, /prefer_sidecar:\s*fu\.transport === "sidecar"/, "step.js must pass prefer_sidecar only for sidecar transport");
  assert.match(stepSrc, /fu\.sidecar_setup_cmd/, "step.js must render dynamic sidecar_setup_cmd rather than hardcoded cloud-only command");
});
