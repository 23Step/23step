"use strict";

const { contextBridge, ipcRenderer } = require("electron");

contextBridge.exposeInMainWorld("step23Desktop", {
  onPayload: (cb) => {
    const listener = (_ev, payload) => cb(payload);
    ipcRenderer.on("live-payload", listener);
    return () => ipcRenderer.removeListener("live-payload", listener);
  },
  onConnectionState: (cb) => {
    const listener = (_ev, info) => cb(info);
    ipcRenderer.on("connection-state", listener);
    return () => ipcRenderer.removeListener("connection-state", listener);
  },
  onSettingsUpdated: (cb) => {
    const listener = (_ev, prefs) => cb(prefs);
    ipcRenderer.on("settings-updated", listener);
    return () => ipcRenderer.removeListener("settings-updated", listener);
  },
  onUpdateState: (cb) => {
    const listener = (_ev, snap) => cb(snap);
    ipcRenderer.on("update-state", listener);
    return () => ipcRenderer.removeListener("update-state", listener);
  },
  onPreviewEffect: (cb) => {
    const listener = (_ev, kind) => cb(kind);
    ipcRenderer.on("preview-effect", listener);
    return () => ipcRenderer.removeListener("preview-effect", listener);
  },
  onToggleExpand: (cb) => {
    const listener = () => cb();
    ipcRenderer.on("toggle-expand", listener);
    return () => ipcRenderer.removeListener("toggle-expand", listener);
  },
  onSelectTab: (cb) => {
    const listener = (_ev, tab) => cb(tab);
    ipcRenderer.on("select-settings-tab", listener);
    return () => ipcRenderer.removeListener("select-settings-tab", listener);
  },
  getSettings: () => ipcRenderer.invoke("get-settings"),
  updateSettings: (patch) => ipcRenderer.invoke("update-settings", patch),
  resetBlinkSettings: () => ipcRenderer.invoke("reset-blink-settings"),
  saveConnection: (cfg) => ipcRenderer.invoke("save-connection", cfg),
  oauthLogin: (cfg) => ipcRenderer.invoke("oauth-login", cfg),
  getUpdateState: () => ipcRenderer.invoke("get-update-state"),
  checkForUpdates: () => ipcRenderer.invoke("check-for-updates"),
  applyUpdate: () => ipcRenderer.invoke("apply-update"),
  installUpdateNow: () => ipcRenderer.invoke("install-update-now"),
  deferUpdate: () => ipcRenderer.invoke("defer-update"),
  skipUpdateVersion: (version) => ipcRenderer.invoke("skip-update-version", version),
  clearSkippedUpdate: () => ipcRenderer.invoke("clear-skipped-update"),
  copyUpgradeCommand: () => ipcRenderer.invoke("copy-upgrade-command"),
  restartLocalServer: () => ipcRenderer.invoke("restart-local-server"),
  openSettingsWindow: (tab) =>
    ipcRenderer.invoke("open-settings-window", typeof tab === "string" ? tab : ""),
  openLoginItemsSettings: () => ipcRenderer.invoke("open-login-items-settings"),
  previewEffect: (kind) => ipcRenderer.invoke("preview-effect", kind),
  openExternal: (url) => ipcRenderer.invoke("open-external", url),
  openHarness: (target) => ipcRenderer.invoke("open-harness", target),
  completeLiveSession: (payload) => ipcRenderer.invoke("complete-live-session", payload),
  setLiveSessionBackground: (payload) => ipcRenderer.invoke("set-live-session-background", payload),
  resolveWatchtowerAlert: (payload) => ipcRenderer.invoke("resolve-watchtower-alert", payload),
  answerUserQuestion: (payload) => ipcRenderer.invoke("answer-user-question", payload),
  quickLaunchCommitAction: (payload) => ipcRenderer.invoke("quick-launch-commit-action", payload),
  quickLaunchFollowUp: (payload) => ipcRenderer.invoke("quick-launch-followup", payload),
  setInteractive: (interactive) => ipcRenderer.send("set-interactive", !!interactive),
  setFocusable: (focusable) => ipcRenderer.send("set-focusable", !!focusable),
  setLayoutState: (layout) => ipcRenderer.send("set-layout-state", layout),
});
