"use strict";

const {
  app,
  BrowserWindow,
  Tray,
  Menu,
  ipcMain,
  protocol,
  safeStorage,
  shell,
  screen,
  nativeImage,
  clipboard,
} = require("electron");
const fs = require("fs");
const os = require("os");
const path = require("path");
const http = require("http");
const https = require("https");
const zlib = require("zlib");
const { spawn } = require("child_process");
const {
  DEFAULT_UPDATE_URL,
  buildRelaunchArgs,
  shouldOpenSettingsOnLaunch,
  createOverlayUpdater,
  detectPackagedBundle,
  normalizeReleaseKey,
  updateInstalledCliBinary,
  computeStaleLocalServerState,
  restartLocalServicesViaCli,
  resolveLocalHostname,
} = require("./updater");
const {
  decryptToken,
  serializeConfig,
  isAllowedExternalUrl,
  isAllowedHarnessUrl,
  sanitizeHarnessCli,
  resolveDesktopHarnessCli,
  resolveDesktopAgentHarnessCli,
  buildDesktopHarnessCandidates,
  openUrlWithMacSpaceSwitch,
  isLoopbackHost,
  sanitizeDockEdge,
  clampDockOffsetPct,
  computeOverlayWindowBounds,
  sanitizeDockDisplayId,
  resolveOverlayDisplay,
  computeNextDisplayId,
} = require("./token-store");
const {
  readOAuthProfile,
  getFreshOAuthToken,
  startBrowserOAuthLogin,
} = require("./oauth-store");
const {
  OPENED_AT_LOGIN_FLAG,
  MAC_LOGIN_ITEMS_SETTINGS_URL,
  createLoginItemManager,
} = require("./login-item");

const IS_MAC = process.platform === "darwin";
const IS_LINUX = process.platform === "linux";

const DEFAULT_PANEL_WIDTH = 400;
const MIN_PANEL_WIDTH = 320;
const MAX_PANEL_WIDTH = 640;
const PANEL_CHROME_EXTRA = 64;
const RAIL_WIN_WIDTH = 50;

const DEFAULT_PREFERENCES = Object.freeze({
  hideOverlay: false,
  openAtLogin: true,
  enableRemoteLaunches: false,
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
  autoUpdate: true,
  skippedUpdateVersion: "",
});

protocol.registerSchemesAsPrivileged([
  {
    scheme: "step23-img",
    privileges: {
      standard: true,
      secure: true,
      supportFetchAPI: true,
      corsEnabled: true,
    },
  },
]);

function parseArgs(argv) {
  const out = {};
  const isPackagedRuntime = detectPackagedBundle({
    isPackaged: app.isPackaged,
    appDir: __dirname,
    execPath: process.execPath,
    platform: process.platform,
  });
  const allowRemoteDebug =
    !isPackagedRuntime || process.env.STEP23_ALLOW_REMOTE_DEBUGGING === "1";

  for (let i = 1; i < argv.length; i++) {
    const a = argv[i];
    if (a === "--api" && argv[i + 1]) {
      out.apiUrl = argv[++i];
    } else if (a.startsWith("--api=")) {
      out.apiUrl = a.slice("--api=".length);
    } else if (a === "--app-url" && argv[i + 1]) {
      out.appUrl = argv[++i];
    } else if (a.startsWith("--app-url=")) {
      out.appUrl = a.slice("--app-url=".length);
    } else if (a === "--token-file" && argv[i + 1]) {
      out.tokenFile = argv[++i];
    } else if (a.startsWith("--token-file=")) {
      out.tokenFile = a.slice("--token-file=".length);
    } else if (a === "--open-settings") {
      out.openSettings = true;
    } else if (a === "--relaunching") {
      out.relaunching = true;
    } else if (a === OPENED_AT_LOGIN_FLAG) {
      out.openedAtLogin = true;
    } else if (a.startsWith("--remote-debugging-port=")) {
      if (allowRemoteDebug) {
        const portVal = a.slice("--remote-debugging-port=".length).trim();
        if (/^\d+$/.test(portVal)) {
          app.commandLine.appendSwitch("remote-debugging-port", portVal);
        }
      }
    } else if (a.startsWith("--remote-debugging-address=")) {
      if (allowRemoteDebug) {
        const addrVal = a.slice("--remote-debugging-address=".length).trim();
        if (isLoopbackHost(addrVal)) {
          app.commandLine.appendSwitch("remote-debugging-address", addrVal);
        }
      }
    } else if (a.startsWith("--user-data-dir=")) {
      out.hasUserDataDir = true;
      app.setPath("userData", a.slice("--user-data-dir=".length));
    }
  }
  return out;
}

delete process.env.ELECTRON_RUN_AS_NODE;
const cliArgs = parseArgs(process.argv);
if (!cliArgs.hasUserDataDir) {
  try {
    app.setPath(
      "userData",
      path.join(app.getPath("appData"), "23step-desktop-overlay")
    );
  } catch (_e) {}
}

function clampNum(val, min, max, fallback) {
  const n = Number(val);
  if (!Number.isFinite(n)) return fallback;
  return Math.min(max, Math.max(min, n));
}

function sanitizePreferences(raw) {
  const src = raw && typeof raw === "object" ? raw : {};
  return {
    hideOverlay:
      typeof src.hideOverlay === "boolean"
        ? src.hideOverlay
        : DEFAULT_PREFERENCES.hideOverlay,
    openAtLogin:
      typeof src.openAtLogin === "boolean"
        ? src.openAtLogin
        : DEFAULT_PREFERENCES.openAtLogin,
    enableRemoteLaunches:
      typeof src.enableRemoteLaunches === "boolean"
        ? src.enableRemoteLaunches
        : DEFAULT_PREFERENCES.enableRemoteLaunches,
    showLogo:
      typeof src.showLogo === "boolean"
        ? src.showLogo
        : DEFAULT_PREFERENCES.showLogo,
    showProgressBar:
      typeof src.showProgressBar === "boolean"
        ? src.showProgressBar
        : DEFAULT_PREFERENCES.showProgressBar,
    askIn23step:
      typeof src.askIn23step === "boolean"
        ? src.askIn23step
        : DEFAULT_PREFERENCES.askIn23step,
    askIn23stepTimeoutSec: Math.round(
      clampNum(
        src.askIn23stepTimeoutSec,
        15,
        240,
        DEFAULT_PREFERENCES.askIn23stepTimeoutSec
      )
    ),
    commitReady:
      typeof src.commitReady === "boolean"
        ? src.commitReady
        : DEFAULT_PREFERENCES.commitReady,
    autoLaunchCommitActions:
      typeof src.autoLaunchCommitActions === "boolean"
        ? src.autoLaunchCommitActions
        : DEFAULT_PREFERENCES.autoLaunchCommitActions,
    panelWidthPx: Math.round(
      clampNum(
        src.panelWidthPx,
        MIN_PANEL_WIDTH,
        MAX_PANEL_WIDTH,
        DEFAULT_PREFERENCES.panelWidthPx
      )
    ),
    dockEdge: sanitizeDockEdge(src.dockEdge),
    dockOffsetPct: clampDockOffsetPct(
      src.dockOffsetPct,
      DEFAULT_PREFERENCES.dockOffsetPct
    ),
    dockLocked:
      typeof src.dockLocked === "boolean"
        ? src.dockLocked
        : DEFAULT_PREFERENCES.dockLocked,
    dockDisplayId: sanitizeDockDisplayId(src.dockDisplayId),
    notifyPrivate:
      typeof src.notifyPrivate === "boolean"
        ? src.notifyPrivate
        : DEFAULT_PREFERENCES.notifyPrivate,
    notifyBackground:
      typeof src.notifyBackground === "boolean"
        ? src.notifyBackground
        : DEFAULT_PREFERENCES.notifyBackground,
    notifyPlugins:
      typeof src.notifyPlugins === "boolean"
        ? src.notifyPlugins
        : DEFAULT_PREFERENCES.notifyPlugins,
    notifySquads:
      typeof src.notifySquads === "boolean"
        ? src.notifySquads
        : DEFAULT_PREFERENCES.notifySquads,
    notifyTeams:
      typeof src.notifyTeams === "boolean"
        ? src.notifyTeams
        : DEFAULT_PREFERENCES.notifyTeams,
    stagePulseEnabled:
      typeof src.stagePulseEnabled === "boolean"
        ? src.stagePulseEnabled
        : DEFAULT_PREFERENCES.stagePulseEnabled,
    stagePulseDurationSec:
      Math.round(
        clampNum(
          src.stagePulseDurationSec,
          0.6,
          6.0,
          DEFAULT_PREFERENCES.stagePulseDurationSec
        ) * 10
      ) / 10,
    blurRadiusPx: Math.round(
      clampNum(src.blurRadiusPx, 0, 16, DEFAULT_PREFERENCES.blurRadiusPx)
    ),
    startFlashEnabled:
      typeof src.startFlashEnabled === "boolean"
        ? src.startFlashEnabled
        : DEFAULT_PREFERENCES.startFlashEnabled,
    questionFlashEnabled:
      typeof src.questionFlashEnabled === "boolean"
        ? src.questionFlashEnabled
        : DEFAULT_PREFERENCES.questionFlashEnabled,
    questionSurfaceFlashEnabled:
      typeof src.questionSurfaceFlashEnabled === "boolean"
        ? src.questionSurfaceFlashEnabled
        : DEFAULT_PREFERENCES.questionSurfaceFlashEnabled,
    doneFlashEnabled:
      typeof src.doneFlashEnabled === "boolean"
        ? src.doneFlashEnabled
        : DEFAULT_PREFERENCES.doneFlashEnabled,
    flashCount: Math.round(
      clampNum(src.flashCount, 1, 8, DEFAULT_PREFERENCES.flashCount)
    ),
    flashSpeedMs: Math.round(
      clampNum(src.flashSpeedMs, 200, 1200, DEFAULT_PREFERENCES.flashSpeedMs)
    ),
    shotBlinkEnabled:
      typeof src.shotBlinkEnabled === "boolean"
        ? src.shotBlinkEnabled
        : DEFAULT_PREFERENCES.shotBlinkEnabled,
    shotPopupEnabled:
      typeof src.shotPopupEnabled === "boolean"
        ? src.shotPopupEnabled
        : DEFAULT_PREFERENCES.shotPopupEnabled,
    startPopupsEnabled:
      typeof src.startPopupsEnabled === "boolean"
        ? src.startPopupsEnabled
        : DEFAULT_PREFERENCES.startPopupsEnabled,
    questionPopupsEnabled:
      typeof src.questionPopupsEnabled === "boolean"
        ? src.questionPopupsEnabled
        : DEFAULT_PREFERENCES.questionPopupsEnabled,
    donePopupsEnabled:
      typeof src.donePopupsEnabled === "boolean"
        ? src.donePopupsEnabled
        : DEFAULT_PREFERENCES.donePopupsEnabled,
    screenshotPopupsEnabled:
      typeof src.screenshotPopupsEnabled === "boolean"
        ? src.screenshotPopupsEnabled
        : DEFAULT_PREFERENCES.screenshotPopupsEnabled,
    backgroundShotPopupEnabled:
      typeof src.backgroundShotPopupEnabled === "boolean"
        ? src.backgroundShotPopupEnabled
        : DEFAULT_PREFERENCES.backgroundShotPopupEnabled,
    shotPopupSec:
      Math.round(
        clampNum(src.shotPopupSec, 1.5, 12.0, DEFAULT_PREFERENCES.shotPopupSec) * 10
      ) / 10,
    donePopupSec:
      Math.round(
        clampNum(src.donePopupSec, 2.0, 60.0, DEFAULT_PREFERENCES.donePopupSec) * 10
      ) / 10,
    autoUpdate:
      typeof src.autoUpdate === "boolean"
        ? src.autoUpdate
        : DEFAULT_PREFERENCES.autoUpdate,
    skippedUpdateVersion:
      typeof src.skippedUpdateVersion === "string"
        ? normalizeReleaseKey(src.skippedUpdateVersion)
        : DEFAULT_PREFERENCES.skippedUpdateVersion,
  };
}

function normalizeBaseUrl(raw, fallback) {
  const trimmed = String(raw || "").trim().replace(/\/+$/, "");
  if (!trimmed) return fallback;
  try {
    const u = new URL(trimmed);
    if (u.protocol === "http:" || u.protocol === "https:") {
      return u.origin + u.pathname.replace(/\/+$/, "");
    }
  } catch (_e) {}
  return fallback;
}

function defaultAppUrlForApi(apiUrl) {
  if (apiUrl.includes("api.23step.com")) {
    return "https://app.23step.com";
  }
  return apiUrl;
}

function configFilePath() {
  return path.join(app.getPath("userData"), "config.json");
}

function readTokenFileSafe(filePath) {
  if (!filePath) return "";
  try {
    return fs.readFileSync(filePath, "utf8").trim();
  } catch (_e) {
    return "";
  }
}

function sharedPreferencesFilePath() {
  const explicit = String(process.env.STEP23_PREFS_FILE || "").trim();
  if (explicit) return explicit;
  if (!cliArgs.hasUserDataDir) {
    return path.join(os.homedir(), ".config", "23step", "preferences.json");
  }
  return "";
}

function extractSharedShowProgressBar(doc) {
  if (!doc || typeof doc !== "object") return undefined;
  for (const k of ["showProgressBar", "show_progress_bar", "progressBar", "progress_bar"]) {
    if (typeof doc[k] === "boolean") return doc[k];
  }
  return undefined;
}

function extractSharedAskIn23step(doc) {
  if (!doc || typeof doc !== "object") return undefined;
  for (const k of ["askIn23step", "ask_in_23step", "askUserIn23step", "ask_user_in_23step"]) {
    if (typeof doc[k] === "boolean") return doc[k];
  }
  return undefined;
}

function extractSharedAskIn23stepTimeoutSec(doc) {
  if (!doc || typeof doc !== "object") return undefined;
  for (const k of ["askIn23stepTimeoutSec", "ask_in_23step_timeout_sec"]) {
    const n = Number(doc[k]);
    if (Number.isFinite(n) && n > 0) {
      return Math.round(clampNum(n, 15, 240, DEFAULT_PREFERENCES.askIn23stepTimeoutSec));
    }
  }
  return undefined;
}

function extractSharedCommitReady(doc) {
  if (!doc || typeof doc !== "object") return undefined;
  for (const k of ["commitReady", "commit_ready", "detectCommitReady", "detect_commit_ready"]) {
    if (typeof doc[k] === "boolean") return doc[k];
  }
  return undefined;
}

function extractSharedAutoLaunchCommitActions(doc) {
  if (!doc || typeof doc !== "object") return undefined;
  for (const k of ["autoLaunchCommitActions", "auto_launch_commit_actions"]) {
    if (typeof doc[k] === "boolean") return doc[k];
  }
  return undefined;
}

function readSharedPreferencesWithMetaSafe() {
  const filePath = sharedPreferencesFilePath();
  if (!filePath) return { prefs: {}, mtimeMs: 0 };
  try {
    if (fs.existsSync(filePath)) {
      const stat = fs.statSync(filePath);
      const parsed = JSON.parse(fs.readFileSync(filePath, "utf8"));
      if (parsed && typeof parsed === "object") {
        return { prefs: parsed, mtimeMs: Number(stat.mtimeMs) || 0 };
      }
    }
  } catch (_e) {}
  return { prefs: {}, mtimeMs: 0 };
}

function writeSharedShowProgressBarSafe(enabled) {
  const filePath = sharedPreferencesFilePath();
  if (!filePath) return;
  try {
    let doc = {};
    if (fs.existsSync(filePath)) {
      try {
        const parsed = JSON.parse(fs.readFileSync(filePath, "utf8"));
        if (parsed && typeof parsed === "object" && !Array.isArray(parsed)) {
          doc = parsed;
        }
      } catch (_e) {}
    }
    doc.showProgressBar = !!enabled;
    const dir = path.dirname(filePath);
    fs.mkdirSync(dir, { recursive: true, mode: 0o700 });
    const tmp = path.join(dir, `.preferences-${process.pid}-${Date.now()}.tmp`);
    fs.writeFileSync(tmp, JSON.stringify(doc, null, 2) + "\n", { mode: 0o600 });
    fs.renameSync(tmp, filePath);
  } catch (_e) {}
}

function writeSharedAskIn23stepSafe(enabled) {
  writeSharedBoolPrefSafe("askIn23step", !!enabled);
}

function writeSharedAskIn23stepTimeoutSecSafe(sec) {
  const clean = Math.round(clampNum(sec, 15, 240, DEFAULT_PREFERENCES.askIn23stepTimeoutSec));
  writeSharedUpdatePrefsSafe({ askIn23stepTimeoutSec: clean });
}

function writeSharedCommitReadySafe(enabled) {
  writeSharedBoolPrefSafe("commitReady", !!enabled);
}

function writeSharedAutoLaunchCommitActionsSafe(enabled) {
  writeSharedBoolPrefSafe("autoLaunchCommitActions", !!enabled);
}

function writeSharedBoolPrefSafe(key, enabled) {
  const filePath = sharedPreferencesFilePath();
  if (!filePath || !key) return;
  try {
    let doc = {};
    if (fs.existsSync(filePath)) {
      try {
        const parsed = JSON.parse(fs.readFileSync(filePath, "utf8"));
        if (parsed && typeof parsed === "object" && !Array.isArray(parsed)) {
          doc = parsed;
        }
      } catch (_e) {}
    }
    doc[key] = !!enabled;
    const dir = path.dirname(filePath);
    fs.mkdirSync(dir, { recursive: true, mode: 0o700 });
    const tmp = path.join(dir, `.preferences-${process.pid}-${Date.now()}.tmp`);
    fs.writeFileSync(tmp, JSON.stringify(doc, null, 2) + "\n", { mode: 0o600 });
    fs.renameSync(tmp, filePath);
  } catch (_e) {}
}

function writeSharedUpdatePrefsSafe(patch) {
  const filePath = sharedPreferencesFilePath();
  if (!filePath || !patch || typeof patch !== "object") return;
  try {
    let doc = {};
    if (fs.existsSync(filePath)) {
      try {
        const parsed = JSON.parse(fs.readFileSync(filePath, "utf8"));
        if (parsed && typeof parsed === "object" && !Array.isArray(parsed)) {
          doc = parsed;
        }
      } catch (_e) {}
    }
    if (typeof patch.autoUpdate === "boolean") {
      doc.auto_update = patch.autoUpdate;
      delete doc.autoUpdate;
    }
    if (typeof patch.skippedUpdateVersion === "string") {
      const clean = normalizeReleaseKey(patch.skippedUpdateVersion);
      if (clean) {
        doc.skipped_update_version = clean;
      } else {
        delete doc.skipped_update_version;
      }
      delete doc.skippedUpdateVersion;
    }
    const dir = path.dirname(filePath);
    fs.mkdirSync(dir, { recursive: true, mode: 0o700 });
    const tmp = path.join(dir, `.preferences-${process.pid}-${Date.now()}.tmp`);
    fs.writeFileSync(tmp, JSON.stringify(doc, null, 2) + "\n", { mode: 0o600 });
    fs.renameSync(tmp, filePath);
  } catch (_e) {}
}

function loadConfig() {
  let stored = {};
  let configMtimeMs = 0;
  const candidates = [configFilePath()];
  try {
    candidates.push(path.join(app.getPath("appData"), "23step Overlay", "config.json"));
  } catch (_e) {}
  for (const cand of candidates) {
    try {
      if (fs.existsSync(cand)) {
        const stat = fs.statSync(cand);
        const raw = fs.readFileSync(cand, "utf8");
        stored = JSON.parse(raw) || {};
        configMtimeMs = Number(stat.mtimeMs) || 0;
        break;
      }
    } catch (_e) {}
  }

  const { prefs: sharedPrefs, mtimeMs: sharedMtimeMs } = readSharedPreferencesWithMetaSafe();
  const sharedShowProg = extractSharedShowProgressBar(sharedPrefs);
  const sharedAskIn23step = extractSharedAskIn23step(sharedPrefs);
  const sharedAskIn23stepTimeoutSec = extractSharedAskIn23stepTimeoutSec(sharedPrefs);
  const sharedCommitReady = extractSharedCommitReady(sharedPrefs);
  const sharedAutoLaunchCommit = extractSharedAutoLaunchCommitActions(sharedPrefs);
  const rawPrefs =
    stored.preferences && typeof stored.preferences === "object"
      ? { ...stored.preferences }
      : {};
  let hasLocalShowProgressBar =
    typeof stored.showProgressBarExplicit === "boolean"
      ? stored.showProgressBarExplicit
      : rawPrefs.showProgressBar === true;
  if (typeof sharedShowProg === "boolean") {
    if (!hasLocalShowProgressBar || (sharedMtimeMs > 0 && sharedMtimeMs > configMtimeMs)) {
      rawPrefs.showProgressBar = sharedShowProg;
      if (sharedMtimeMs > 0 && sharedMtimeMs > configMtimeMs) {
        hasLocalShowProgressBar = false;
      }
    }
  }
  let hasLocalAskIn23step =
    typeof stored.askIn23stepExplicit === "boolean"
      ? stored.askIn23stepExplicit
      : rawPrefs.askIn23step === true;
  if (typeof sharedAskIn23step === "boolean") {
    if (!hasLocalAskIn23step || (sharedMtimeMs > 0 && sharedMtimeMs > configMtimeMs)) {
      rawPrefs.askIn23step = sharedAskIn23step;
      if (sharedMtimeMs > 0 && sharedMtimeMs > configMtimeMs) {
        hasLocalAskIn23step = false;
      }
    }
  }
  if (typeof sharedAskIn23stepTimeoutSec === "number") {
    if (
      typeof rawPrefs.askIn23stepTimeoutSec !== "number" ||
      (sharedMtimeMs > 0 && sharedMtimeMs > configMtimeMs)
    ) {
      rawPrefs.askIn23stepTimeoutSec = sharedAskIn23stepTimeoutSec;
    }
  }
  let hasLocalCommitReady =
    typeof stored.commitReadyExplicit === "boolean"
      ? stored.commitReadyExplicit
      : rawPrefs.commitReady === true;
  if (typeof sharedCommitReady === "boolean") {
    if (!hasLocalCommitReady || (sharedMtimeMs > 0 && sharedMtimeMs > configMtimeMs)) {
      rawPrefs.commitReady = sharedCommitReady;
      if (sharedMtimeMs > 0 && sharedMtimeMs > configMtimeMs) {
        hasLocalCommitReady = false;
      }
    }
  }
  let hasLocalAutoLaunchCommitActions =
    typeof stored.autoLaunchCommitActionsExplicit === "boolean"
      ? stored.autoLaunchCommitActionsExplicit
      : rawPrefs.autoLaunchCommitActions === true;
  if (typeof sharedAutoLaunchCommit === "boolean") {
    if (!hasLocalAutoLaunchCommitActions || (sharedMtimeMs > 0 && sharedMtimeMs > configMtimeMs)) {
      rawPrefs.autoLaunchCommitActions = sharedAutoLaunchCommit;
      if (sharedMtimeMs > 0 && sharedMtimeMs > configMtimeMs) {
        hasLocalAutoLaunchCommitActions = false;
      }
    }
  }

  const envApi = process.env.STEP23_API || process.env.STEP23_OTEL_ENDPOINT || "";
  const envApp = process.env.STEP23_APP_URL || "";
  const apiUrl = normalizeBaseUrl(
    cliArgs.apiUrl || stored.apiUrl || envApi,
    "https://api.23step.com"
  );
  const appUrl = normalizeBaseUrl(
    cliArgs.appUrl || stored.appUrl || envApp,
    defaultAppUrlForApi(apiUrl)
  );
  const dec = decryptToken(stored, safeStorage);
  const explicitToken =
    readTokenFileSafe(cliArgs.tokenFile) ||
    (process.env.STEP23_TOKEN || "").trim() ||
    (process.env.STEP23_OTEL_KEY || "").trim() ||
    String(dec.token || "").trim();
  const oauthProf = explicitToken ? null : readOAuthProfile(apiUrl);
  const fallbackFileToken =
    explicitToken || oauthProf
      ? ""
      : readTokenFileSafe(path.join(os.homedir(), ".config", "23step-otel-key")) ||
        readTokenFileSafe(path.join(os.homedir(), ".config", "23step", "token"));

  const authKind = oauthProf ? "oauth" : (explicitToken || fallbackFileToken ? "api_key" : "none");
  const authEmail = oauthProf ? String(oauthProf.email || "").trim() : "";
  const token = String(
    explicitToken || (oauthProf && oauthProf.access_token) || fallbackFileToken || ""
  ).trim();
  const hasExplicitOpenAtLogin = typeof rawPrefs.openAtLogin === "boolean";
  const loginItemAppliedPath =
    typeof stored.loginItemAppliedPath === "string"
      ? stored.loginItemAppliedPath.trim()
      : "";
  const preferences = sanitizePreferences(rawPrefs);

  const loaded = {
    apiUrl,
    appUrl,
    token,
    authKind,
    authEmail,
    preferences,
    hasLocalShowProgressBar,
    hasLocalAskIn23step,
    hasLocalCommitReady,
    hasLocalAutoLaunchCommitActions,
    hasExplicitOpenAtLogin,
    loginItemAppliedPath,
  };
  if (dec.shouldMigrate && dec.token) {
    try {
      saveConfigToDisk(loaded);
    } catch (_e) {}
  }
  return loaded;
}

function saveConfigToDisk(next) {
  const apiUrl = normalizeBaseUrl(next.apiUrl, "https://api.23step.com");
  const appUrl = normalizeBaseUrl(next.appUrl, defaultAppUrlForApi(apiUrl));
  const authKind = next.authKind || (next.token && !String(next.token).startsWith("sto_") ? "api_key" : "none");
  const authEmail = String(next.authEmail || "").trim();
  // Never persist short-lived OAuth access tokens into config.json (they live in ~/.config/23step/credentials.json).
  const staticTokenToPersist =
    authKind === "oauth" ? "" : String(next.token || "").trim();
  const preferences = sanitizePreferences(next.preferences);
  const hasLocalShowProgressBar =
    typeof next.hasLocalShowProgressBar === "boolean"
      ? next.hasLocalShowProgressBar
      : false;
  const hasLocalAskIn23step =
    typeof next.hasLocalAskIn23step === "boolean"
      ? next.hasLocalAskIn23step
      : !!(currentConfig && currentConfig.hasLocalAskIn23step);
  const hasLocalCommitReady =
    typeof next.hasLocalCommitReady === "boolean"
      ? next.hasLocalCommitReady
      : !!(currentConfig && currentConfig.hasLocalCommitReady);
  const hasLocalAutoLaunchCommitActions =
    typeof next.hasLocalAutoLaunchCommitActions === "boolean"
      ? next.hasLocalAutoLaunchCommitActions
      : !!(currentConfig && currentConfig.hasLocalAutoLaunchCommitActions);
  const loginItemAppliedPath =
    typeof next.loginItemAppliedPath === "string"
      ? next.loginItemAppliedPath.trim()
      : currentConfig && typeof currentConfig.loginItemAppliedPath === "string"
        ? currentConfig.loginItemAppliedPath
        : "";
  const dir = path.dirname(configFilePath());
  fs.mkdirSync(dir, { recursive: true, mode: 0o700 });
  const serialized = serializeConfig(
    {
      apiUrl,
      appUrl,
      token: staticTokenToPersist,
      preferences,
      showProgressBarExplicit: hasLocalShowProgressBar,
      askIn23stepExplicit: hasLocalAskIn23step,
      commitReadyExplicit: hasLocalCommitReady,
      autoLaunchCommitActionsExplicit: hasLocalAutoLaunchCommitActions,
      loginItemAppliedPath,
    },
    safeStorage
  );
  const payload = JSON.stringify(serialized, null, 2);
  fs.writeFileSync(configFilePath(), payload, { mode: 0o600 });
  return {
    apiUrl,
    appUrl,
    token: String(next.token || "").trim(),
    authKind,
    authEmail,
    preferences,
    hasLocalShowProgressBar,
    hasLocalAskIn23step,
    hasLocalCommitReady,
    hasLocalAutoLaunchCommitActions,
    hasExplicitOpenAtLogin: true,
    loginItemAppliedPath,
  };
}

// Pure-JS PNG generator for the 23step stepping-stairs silhouette (4 treads, 3 risers, rounded caps/joins).
function distToSegment(px, py, x1, y1, x2, y2) {
  const vx = x2 - x1;
  const vy = y2 - y1;
  const lenSq = vx * vx + vy * vy;
  if (lenSq === 0) return Math.hypot(px - x1, py - y1);
  let t = ((px - x1) * vx + (py - y1) * vy) / lenSq;
  if (t < 0) t = 0;
  else if (t > 1) t = 1;
  return Math.hypot(px - (x1 + t * vx), py - (y1 + t * vy));
}

function makeTrayPngBuffer(size, templateDark) {
  const raw = Buffer.alloc(size * (size * 4 + 1));
  const pts = [
    [0.11, 0.74],
    [0.305, 0.74],
    [0.305, 0.58],
    [0.5, 0.58],
    [0.5, 0.42],
    [0.695, 0.42],
    [0.695, 0.26],
    [0.89, 0.26],
  ].map(([nx, ny]) => [nx * (size - 1), ny * (size - 1)]);

  const strokeRadius = Math.max(0.95, size * 0.068);

  for (let y = 0; y < size; y++) {
    const rowStart = y * (size * 4 + 1);
    raw[rowStart] = 0;
    for (let x = 0; x < size; x++) {
      let minDist = Infinity;
      for (let i = 0; i < pts.length - 1; i++) {
        const d = distToSegment(
          x,
          y,
          pts[i][0],
          pts[i][1],
          pts[i + 1][0],
          pts[i + 1][1]
        );
        if (d < minDist) minDist = d;
      }

      const alpha = Math.max(0, Math.min(1, strokeRadius + 0.55 - minDist));
      const px = rowStart + 1 + x * 4;
      if (templateDark) {
        raw[px] = 0;
        raw[px + 1] = 0;
        raw[px + 2] = 0;
      } else {
        raw[px] = 255;
        raw[px + 1] = 255;
        raw[px + 2] = 255;
      }
      raw[px + 3] = Math.round(alpha * 255);
    }
  }

  function crc32(buf) {
    let c = 0xffffffff;
    for (let i = 0; i < buf.length; i++) {
      c ^= buf[i];
      for (let k = 0; k < 8; k++) {
        c = c & 1 ? 0xedb88320 ^ (c >>> 1) : c >>> 1;
      }
    }
    return (c ^ 0xffffffff) >>> 0;
  }

  function chunk(type, data) {
    const tBuf = Buffer.from(type, "ascii");
    const len = Buffer.alloc(4);
    len.writeUInt32BE(data.length, 0);
    const crcBuf = Buffer.alloc(4);
    crcBuf.writeUInt32BE(crc32(Buffer.concat([tBuf, data])), 0);
    return Buffer.concat([len, tBuf, data, crcBuf]);
  }

  const sig = Buffer.from([137, 80, 78, 71, 13, 10, 26, 10]);
  const ihdr = Buffer.alloc(13);
  ihdr.writeUInt32BE(size, 0);
  ihdr.writeUInt32BE(size, 4);
  ihdr[8] = 8;
  ihdr[9] = 6;
  const idat = zlib.deflateSync(raw);

  return Buffer.concat([
    sig,
    chunk("IHDR", ihdr),
    chunk("IDAT", idat),
    chunk("IEND", Buffer.alloc(0)),
  ]);
}

function createTrayImage() {
  if (!IS_MAC) {
    const iconPath = path.join(__dirname, "assets", "icon.png");
    if (fs.existsSync(iconPath)) {
      const full = nativeImage.createFromPath(iconPath);
      if (!full.isEmpty()) {
        return full.resize({ width: 22, height: 22, quality: "best" });
      }
    }
  }
  const img = nativeImage.createEmpty();
  img.addRepresentation({
    scaleFactor: 1.0,
    width: 18,
    height: 18,
    buffer: makeTrayPngBuffer(18, IS_MAC),
  });
  img.addRepresentation({
    scaleFactor: 2.0,
    width: 36,
    height: 36,
    buffer: makeTrayPngBuffer(36, IS_MAC),
  });
  if (IS_MAC) {
    img.setTemplateImage(true);
  }
  return img;
}

let currentConfig = null;
let mainWindow = null;
let overlayTempFocusable = false;
let settingsWindow = null;
let updatePromptWindow = null;
let dismissedUpdatePromptKey = "";
let tray = null;
let overlayUpdater = null;
let loginItemManager = null;
let loginItemState = null;
let launchedAtLogin = false;
let currentLayout = { expanded: false, popover: false, flash: false, resizing: false, dragging: false };

let activeStreamReq = null;
let reconnectTimer = null;
let fallbackPollTimer = null;
let backoffMs = 1500;
let connectionStatus = { state: "idle", detail: "" };
let runningCount = 0;
let waitingCount = 0;
let securityAlertCount = 0;
let lastTransformedPayload = null;

function desiredPanelWidth() {
  const w =
    currentConfig && currentConfig.preferences
      ? currentConfig.preferences.panelWidthPx
      : DEFAULT_PANEL_WIDTH;
  return Math.round(
    clampNum(w, MIN_PANEL_WIDTH, MAX_PANEL_WIDTH, DEFAULT_PANEL_WIDTH)
  );
}

let lastActiveDisplayId = "";

function resolveOverlayDisplayState() {
  let allDisplays = [];
  let primary = null;
  try {
    allDisplays = screen.getAllDisplays() || [];
  } catch (_e) {}
  try {
    primary = screen.getPrimaryDisplay() || null;
  } catch (_e) {}
  const selectedId =
    currentConfig && currentConfig.preferences
      ? currentConfig.preferences.dockDisplayId
      : DEFAULT_PREFERENCES.dockDisplayId;
  return resolveOverlayDisplay(allDisplays, primary, selectedId);
}

function targetWorkArea(displayState) {
  const state = displayState || resolveOverlayDisplayState();
  if (state && state.activeDisplay && state.activeDisplay.workArea) {
    return state.activeDisplay.workArea;
  }
  return { x: 0, y: 0, width: 1280, height: 800 };
}

function computeWindowBounds(displayState) {
  const dockEdge =
    currentConfig && currentConfig.preferences
      ? currentConfig.preferences.dockEdge
      : DEFAULT_PREFERENCES.dockEdge;
  return computeOverlayWindowBounds({
    workArea: targetWorkArea(displayState),
    dockEdge,
    panelWidthPx: desiredPanelWidth(),
    minPanelWidth: MIN_PANEL_WIDTH,
    maxPanelWidth: MAX_PANEL_WIDTH,
    panelChromeExtra: PANEL_CHROME_EXTRA,
    railWinSize: RAIL_WIN_WIDTH,
    layout: currentLayout,
    isLinux: IS_LINUX,
  });
}

function updateWindowGeometry() {
  if (!mainWindow || mainWindow.isDestroyed()) return;
  const displayState = resolveOverlayDisplayState();
  const bounds = computeWindowBounds(displayState);
  const nextActiveId = displayState ? String(displayState.activeDisplayId || "") : "";
  const displayChanged =
    nextActiveId !== "" && lastActiveDisplayId !== "" && nextActiveId !== lastActiveDisplayId;
  lastActiveDisplayId = nextActiveId;
  mainWindow.setBounds(bounds, false);
  if (displayChanged) {
    // Re-apply bounds if DPI scale factor differences between monitors shifted window dimensions.
    try {
      const actual = mainWindow.getBounds();
      if (
        actual.x !== bounds.x ||
        actual.y !== bounds.y ||
        actual.width !== bounds.width ||
        actual.height !== bounds.height
      ) {
        mainWindow.setBounds(bounds, false);
      }
    } catch (_e) {}
    if (IS_MAC) {
      try {
        mainWindow.setVisibleOnAllWorkspaces(true, { visibleOnFullScreen: true });
        mainWindow.setAlwaysOnTop(true, "floating", 1);
      } catch (_e) {}
    }
  }
}

function setDockDisplayId(nextId) {
  if (!currentConfig) return;
  const mergedPrefs = sanitizePreferences({
    ...currentConfig.preferences,
    dockDisplayId: sanitizeDockDisplayId(nextId),
  });
  currentConfig = saveConfigToDisk({
    ...currentConfig,
    preferences: mergedPrefs,
    hasLocalShowProgressBar: !!currentConfig.hasLocalShowProgressBar,
  });
  broadcastSettings();
}

function applyOverlayVisibility() {
  if (!mainWindow || mainWindow.isDestroyed() || !currentConfig) return;
  if (currentConfig.preferences.hideOverlay) {
    mainWindow.hide();
  } else {
    mainWindow.showInactive();
  }
}

function buildLoginItemStatus() {
  if (!loginItemState) {
    return {
      supported: false,
      reason: "unpackaged",
      platform: process.platform,
      enabled: false,
      status: "unsupported",
      canOpenSystemSettings: IS_MAC,
      error: "",
    };
  }
  return {
    supported: !!loginItemState.supported,
    reason: String(loginItemState.reason || ""),
    platform: String(loginItemState.platform || process.platform),
    enabled: !!loginItemState.enabled,
    status: String(loginItemState.status || "not-registered"),
    canOpenSystemSettings: !!loginItemState.canOpenSystemSettings,
    error: String(loginItemState.error || ""),
  };
}

function setOpenAtLogin(enabled) {
  if (!currentConfig || !loginItemManager || !loginItemState || !loginItemState.supported) {
    return false;
  }
  const res = loginItemManager.applySetting(!!enabled);
  loginItemState = res;
  const mergedPrefs = sanitizePreferences({
    ...currentConfig.preferences,
    openAtLogin: !!res.enabled,
  });
  currentConfig = saveConfigToDisk({
    ...currentConfig,
    preferences: mergedPrefs,
    hasLocalShowProgressBar: !!currentConfig.hasLocalShowProgressBar,
    loginItemAppliedPath: res.installIdentity || currentConfig.loginItemAppliedPath || "",
  });
  broadcastSettings();
  return !res.error && !!res.enabled === !!enabled;
}

function refreshLoginItemFromOS() {
  if (!currentConfig || !loginItemManager) return;
  const prevStatus = loginItemState ? String(loginItemState.status || "") : "";
  const prevEnabled = !!(loginItemState && loginItemState.enabled);
  const prevError = loginItemState ? String(loginItemState.error || "") : "";
  const res = loginItemManager.refreshFromOS({
    currentOpenAtLogin: !!currentConfig.preferences.openAtLogin,
  });
  if (!res.state || !res.state.supported) return;
  loginItemState = res.state;
  if (res.prefChanged) {
    currentConfig = saveConfigToDisk({
      ...currentConfig,
      preferences: sanitizePreferences({
        ...currentConfig.preferences,
        openAtLogin: !!res.openAtLogin,
      }),
      hasLocalShowProgressBar: !!currentConfig.hasLocalShowProgressBar,
      loginItemAppliedPath: res.state.installIdentity || currentConfig.loginItemAppliedPath || "",
    });
    broadcastSettings();
  } else if (
    String(res.state.status || "") !== prevStatus ||
    !!res.state.enabled !== prevEnabled ||
    String(res.state.error || "") !== prevError
  ) {
    broadcastSettings();
  }
}

function openMacLoginItemsSettings() {
  if (!IS_MAC) return Promise.resolve(false);
  return shell
    .openExternal(MAC_LOGIN_ITEMS_SETTINGS_URL)
    .then(() => true)
    .catch(() => false);
}

function buildSettingsSnapshot() {
  const displayState = resolveOverlayDisplayState();
  return {
    apiUrl: currentConfig.apiUrl,
    appUrl: currentConfig.appUrl,
    isLoopbackApi: isLoopbackApiUrl(currentConfig.apiUrl),
    hostname: resolveLocalHostname(),
    workArea: targetWorkArea(displayState),
    displays: displayState.displays,
    primaryDisplayId: displayState.primaryDisplayId,
    activeDisplayId: displayState.activeDisplayId,
    isSelectedDisplayDisconnected: displayState.isSelectedDisconnected,
    hasToken: !!currentConfig.token,
    staleServer: staleLocalServer,
    authKind: currentConfig.authKind || "none",
    authEmail: currentConfig.authEmail || "",
    tokenPreview: currentConfig.token
      ? currentConfig.token.slice(0, 5) + "…" + currentConfig.token.slice(-4)
      : "",
    state: connectionStatus.state,
    detail: connectionStatus.detail,
    preferences: currentConfig.preferences,
    hasLocalShowProgressBar: !!currentConfig.hasLocalShowProgressBar,
    hasLocalAskIn23step: !!currentConfig.hasLocalAskIn23step,
    defaults: DEFAULT_PREFERENCES,
    loginItemStatus: buildLoginItemStatus(),
    updateStatus: overlayUpdater ? overlayUpdater.getSnapshot() : null,
  };
}

function broadcastUpdateState(snap) {
  if (settingsWindow && !settingsWindow.isDestroyed()) {
    settingsWindow.webContents.send("update-state", snap);
  }
  if (updatePromptWindow && !updatePromptWindow.isDestroyed()) {
    updatePromptWindow.webContents.send("update-state", snap);
  }
}

function broadcastSettings() {
  const snap = buildSettingsSnapshot();
  if (mainWindow && !mainWindow.isDestroyed()) {
    mainWindow.webContents.send("settings-updated", {
      ...snap.preferences,
      hasLocalShowProgressBar: snap.hasLocalShowProgressBar,
      hasLocalAskIn23step: snap.hasLocalAskIn23step,
      workArea: snap.workArea,
      displays: snap.displays,
      activeDisplayId: snap.activeDisplayId,
    });
  }
  if (settingsWindow && !settingsWindow.isDestroyed()) {
    settingsWindow.webContents.send("settings-updated", snap);
  }
  updateWindowGeometry();
  applyOverlayVisibility();
  rebuildTrayMenu();
}

function broadcastConnectionState() {
  const apiUrl = currentConfig ? currentConfig.apiUrl : "";
  const displayState = resolveOverlayDisplayState();
  const info = {
    ...connectionStatus,
    hostname: resolveLocalHostname(),
    workArea: targetWorkArea(displayState),
    displays: displayState.displays,
    activeDisplayId: displayState.activeDisplayId,
    hasToken: !!(currentConfig && currentConfig.token),
    apiUrl,
    appUrl: currentConfig ? currentConfig.appUrl : "",
    isLoopbackApi: isLoopbackApiUrl(apiUrl),
    staleServer: staleLocalServer,
  };
  if (mainWindow && !mainWindow.isDestroyed()) {
    mainWindow.webContents.send("connection-state", info);
  }
  if (settingsWindow && !settingsWindow.isDestroyed()) {
    settingsWindow.webContents.send("connection-state", info);
  }
  rebuildTrayMenu();
}

function setConnectionState(state, detail) {
  connectionStatus = { state, detail: detail || "" };
  broadcastConnectionState();
}

function resolveExternalStepUrl(agent) {
  if (
    agent &&
    typeof agent.web_url === "string" &&
    /^https?:\/\//i.test(agent.web_url)
  ) {
    return agent.web_url;
  }
  const stepPath =
    agent && typeof agent.step_url === "string" && agent.step_url.startsWith("/")
      ? agent.step_url
      : "/app/steps";
  const base =
    (currentConfig && currentConfig.appUrl) || "https://app.23step.com";
  return base.replace(/\/+$/, "") + stepPath;
}

const VALID_WATCHTOWER_DECISIONS = new Set([
  "approve",
  "deny",
  "downvote",
  "upvote",
  "dismiss",
]);

function validateWatchtowerResolvePayload(payload) {
  const src = payload && typeof payload === "object" ? payload : {};
  const id = typeof src.id === "string" ? src.id.trim() : "";
  const decision =
    typeof src.decision === "string" ? src.decision.trim().toLowerCase() : "";
  if (!id || id.length > 256 || /[\u0000-\u001f\u007f/\\]/.test(id)) {
    return { ok: false, error: "invalid alert id" };
  }
  if (!VALID_WATCHTOWER_DECISIONS.has(decision)) {
    return { ok: false, error: "invalid decision" };
  }
  return { ok: true, id, decision };
}

function validateUserQuestionAnswerPayload(payload) {
  const src = payload && typeof payload === "object" ? payload : {};
  const id = typeof src.id === "string" ? src.id.trim() : "";
  if (!id || id.length > 64 || !/^[a-zA-Z0-9_-]{4,64}$/.test(id)) {
    return { ok: false, error: "invalid question id" };
  }
  const cancel = src.cancel === true;
  if (cancel) {
    return { ok: true, id, cancel: true, answers: [] };
  }
  const rawAnswers = Array.isArray(src.answers) ? src.answers : [];
  if (rawAnswers.length === 0 || rawAnswers.length > 16) {
    return { ok: false, error: "answers must contain 1 to 16 entries" };
  }
  const answers = [];
  for (let i = 0; i < rawAnswers.length; i++) {
    const a = rawAnswers[i];
    if (!a || typeof a !== "object") {
      return { ok: false, error: "invalid answer entry" };
    }
    const qid = typeof a.question_id === "string" ? a.question_id.trim() : "";
    if (!qid || qid.length > 64) {
      return { ok: false, error: "invalid answer question_id" };
    }
    const selected = [];
    if (Array.isArray(a.selected)) {
      for (let j = 0; j < Math.min(a.selected.length, 32); j++) {
        const s = typeof a.selected[j] === "string" ? a.selected[j].trim() : "";
        if (s) selected.push(s.slice(0, 200));
      }
    }
    const other = typeof a.other === "string" ? a.other.trim().slice(0, 4000) : "";
    if (selected.length === 0 && !other) {
      return { ok: false, error: "answer requires selected option or text" };
    }
    answers.push({ question_id: qid, selected, other });
  }
  return { ok: true, id, cancel: false, answers };
}

function resolveExternalUserQuestionUrl(q) {
  if (!q || typeof q !== "object") return "";
  const raw = typeof q.open_url === "string" ? q.open_url.trim() : "";
  const base =
    ((currentConfig && currentConfig.appUrl) || "https://app.23step.com").replace(/\/+$/, "");
  if (raw) {
    if (/^https?:\/\//i.test(raw)) return raw;
    if (raw.startsWith("/")) return base + raw;
  }
  if (typeof q.share_id === "string" && q.share_id.trim()) {
    return base + "/s/" + encodeURIComponent(q.share_id.trim());
  }
  return base + "/app/runs";
}

function isActiveWatchtowerAlert(alert) {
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

function resolveExternalWatchtowerAlertUrl(alert) {
  if (!alert || typeof alert !== "object") return "";
  const traceEventId =
    typeof alert.trace_event_id === "string"
      ? alert.trace_event_id.trim()
      : typeof alert.trace_event_id === "number" &&
          Number.isFinite(alert.trace_event_id)
        ? String(alert.trace_event_id)
        : "";
  const withEventParam = (rawUrl) => {
    if (!rawUrl || !traceEventId) return rawUrl;
    try {
      const u = new URL(rawUrl, "https://placeholder.invalid");
      if (!u.searchParams.has("event")) {
        u.searchParams.set("event", traceEventId);
      }
      return /^https?:\/\//i.test(rawUrl)
        ? u.toString()
        : u.pathname + u.search + u.hash;
    } catch (_e) {
      if (/[?&]event=/.test(rawUrl)) return rawUrl;
      const sep = rawUrl.includes("?") ? "&" : "?";
      return rawUrl + sep + "event=" + encodeURIComponent(traceEventId);
    }
  };
  if (
    typeof alert.web_url === "string" &&
    /^https?:\/\//i.test(alert.web_url.trim())
  ) {
    return resolveExternalStepUrl({
      web_url: withEventParam(alert.web_url.trim()),
    });
  }
  const rawStep =
    typeof alert.step_url === "string" ? alert.step_url.trim() : "";
  if (rawStep && /^https?:\/\//i.test(rawStep)) {
    return resolveExternalStepUrl({ web_url: withEventParam(rawStep) });
  }
  if (rawStep && rawStep.startsWith("/") && !rawStep.startsWith("//")) {
    return resolveExternalStepUrl({ step_url: withEventParam(rawStep) });
  }
  const shareId =
    typeof alert.share_id === "string" ? alert.share_id.trim() : "";
  if (shareId) {
    return resolveExternalStepUrl({
      step_url: withEventParam("/s/" + encodeURIComponent(shareId)),
    });
  }
  return "";
}

function resolveExternalSessionUrl(agent) {
  if (
    agent &&
    typeof agent.session_web_url === "string" &&
    /^https?:\/\//i.test(agent.session_web_url)
  ) {
    return agent.session_web_url;
  }
  let sessPath = "";
  if (
    agent &&
    typeof agent.session_url === "string" &&
    agent.session_url.startsWith("/")
  ) {
    sessPath = agent.session_url;
  } else if (agent && agent.run_id) {
    const sid = String(agent.session_id || "").trim() || "run:" + agent.run_id;
    sessPath = "/app/sessions/" + encodeURIComponent(sid);
  } else {
    sessPath = "/app/sessions";
  }
  const base =
    (currentConfig && currentConfig.appUrl) || "https://app.23step.com";
  return base.replace(/\/+$/, "") + sessPath;
}

const thumbMemCache = new Map();
const thumbInFlight = new Map();
const MAX_THUMB_CACHE = 48;

function isThumbApiPath(apiPath) {
  return typeof apiPath === "string" && /^\/(runs|s)\/[^/]+\/thumb\//.test(apiPath);
}

function fetchThumbCached(apiPath) {
  const hit = thumbMemCache.get(apiPath);
  if (hit) {
    thumbMemCache.delete(apiPath);
    thumbMemCache.set(apiPath, hit);
    return Promise.resolve(hit);
  }
  const inflight = thumbInFlight.get(apiPath);
  if (inflight) return inflight;
  const p = requestApiBuffer(apiPath, 10000)
    .then((res) => {
      thumbInFlight.delete(apiPath);
      if (res.status >= 200 && res.status < 300 && res.body && res.body.length > 0) {
        if (thumbMemCache.size >= MAX_THUMB_CACHE) {
          const oldest = thumbMemCache.keys().next().value;
          if (oldest !== undefined) thumbMemCache.delete(oldest);
        }
        thumbMemCache.set(apiPath, res);
      }
      return res;
    })
    .catch((err) => {
      thumbInFlight.delete(apiPath);
      throw err;
    });
  thumbInFlight.set(apiPath, p);
  return p;
}

function toProtocolImgUrl(rawPath) {
  if (typeof rawPath !== "string" || !rawPath.startsWith("/")) return "";
  if (!/^\/(runs|s|media)\//.test(rawPath)) return "";
  return "step23-img://api" + rawPath;
}

function resolveExternalPluginUrl(item) {
  if (
    item &&
    typeof item.plugin_web_url === "string" &&
    /^https?:\/\//i.test(item.plugin_web_url)
  ) {
    return item.plugin_web_url;
  }
  const pid =
    item && typeof item.plugin_id === "string" && item.plugin_id.trim()
      ? item.plugin_id.trim().toLowerCase()
      : "lastlook";
  const pluginPath =
    item && typeof item.plugin_url === "string" && item.plugin_url.startsWith("/")
      ? item.plugin_url
      : item && item.session_id
        ? "/app/marketplace/" + encodeURIComponent(pid) + "/" + encodeURIComponent(String(item.session_id))
        : "/app/marketplace/" + encodeURIComponent(pid);
  const base =
    (currentConfig && currentConfig.appUrl) || "https://app.23step.com";
  return base.replace(/\/+$/, "") + pluginPath;
}

function resolveExternalLastLookUrl(item) {
  if (
    item &&
    typeof item.lastlook_web_url === "string" &&
    /^https?:\/\//i.test(item.lastlook_web_url)
  ) {
    return item.lastlook_web_url;
  }
  const lastlookPath =
    item && typeof item.lastlook_url === "string" && item.lastlook_url.startsWith("/")
      ? item.lastlook_url
      : item && item.session_id
        ? "/app/marketplace/lastlook/" + encodeURIComponent(String(item.session_id))
        : "/app/marketplace/lastlook";
  const base =
    (currentConfig && currentConfig.appUrl) || "https://app.23step.com";
  return base.replace(/\/+$/, "") + lastlookPath;
}

function transformPayload(payload) {
  if (!payload || !Array.isArray(payload.agents)) return payload;
  const localHost = resolveLocalHostname();
  const agents = payload.agents.map((a) => {
    const copy = { ...a };
    copy.open_url = resolveExternalStepUrl(a);
    copy.session_open_url = resolveExternalSessionUrl(a);
    if (a.harness_cli) {
      copy.harness_cli = resolveDesktopAgentHarnessCli(a, { localHostname: localHost });
    }
    if (a.lastlook_status) {
      copy.lastlook_open_url = resolveExternalLastLookUrl(a);
    }
    if (a.commit_actions && Array.isArray(a.commit_actions.options) && a.commit_actions.options.length > 0) {
      const appBase = String((currentConfig && (currentConfig.appUrl || currentConfig.apiUrl)) || "https://app.23step.com").replace(/\/+$/, "");
      copy.commit_actions = {
        ...a.commit_actions,
        options: a.commit_actions.options.map((opt) => ({
          ...opt,
          open_url:
            opt && typeof opt.href === "string" && opt.href.startsWith("/")
              ? appBase + opt.href
              : (opt && opt.href) || "",
        })),
      };
    }
    if (a.followup && a.followup.available) {
      const appBase = String((currentConfig && (currentConfig.appUrl || currentConfig.apiUrl)) || "https://app.23step.com").replace(/\/+$/, "");
      const rawHref = typeof a.followup.launch_href === "string" ? a.followup.launch_href : "/app/launch";
      copy.followup = {
        ...a.followup,
        launch_open_url: rawHref.startsWith("/") ? appBase + rawHref : rawHref,
      };
    }
    if (a.latest_shot) {
      const rawThumb = a.latest_shot.thumb_url || a.latest_shot.image_url;
      if (isThumbApiPath(rawThumb)) {
        fetchThumbCached(rawThumb).catch(() => {});
      }
      const protoThumb = toProtocolImgUrl(rawThumb);
      copy.latest_shot = {
        ...a.latest_shot,
        image_url: protoThumb,
        thumb_url: protoThumb,
        full_url: toProtocolImgUrl(a.latest_shot.full_url),
      };
    }
    return copy;
  });
  const bgOn = !!(
    currentConfig && currentConfig.preferences.notifyBackground === true
  );
  const squadsOn =
    (!currentConfig || currentConfig.preferences.notifySquads !== false) &&
    payload.notify_squads !== false;
  const teamsOn =
    (!currentConfig || currentConfig.preferences.notifyTeams !== false) &&
    payload.notify_teams !== false;
  const visibleActive = agents.filter((a) => {
    if (!a || !a.running) return false;
    if (a.is_background && !bgOn) return false;
    if (!a.is_mine) {
      if (a.visibility === "squad" && !squadsOn) return false;
      if (a.visibility === "team" && !teamsOn) return false;
    }
    return true;
  });
  runningCount = visibleActive.length;
  waitingCount = visibleActive.filter(
    (a) => a.status === "waiting_for_user" || a.stage === "waiting_for_user"
  ).length;
  const lastlooks = Array.isArray(payload.lastlooks)
    ? payload.lastlooks.map((c) => ({
        ...c,
        open_url: resolveExternalLastLookUrl(c),
        session_open_url: resolveExternalSessionUrl(c),
      }))
    : [];
  const plugins = Array.isArray(payload.plugins)
    ? payload.plugins.map((p) => ({
        ...p,
        open_url: resolveExternalPluginUrl(p),
        session_open_url: resolveExternalSessionUrl(p),
      }))
    : [];
  const watchtowerAlerts = Array.isArray(payload.watchtower_alerts)
    ? payload.watchtower_alerts
        .filter((a) => a && typeof a === "object" && a.id)
        .map((a) => ({
          ...a,
          open_url: resolveExternalWatchtowerAlertUrl(a),
        }))
    : [];
  const userQuestions = Array.isArray(payload.user_questions)
    ? payload.user_questions
        .filter((q) => q && typeof q === "object" && q.id)
        .map((q) => ({
          ...q,
          open_url: resolveExternalUserQuestionUrl(q),
        }))
    : [];
  securityAlertCount = watchtowerAlerts.filter(isActiveWatchtowerAlert).length;
  const out = {
    ...payload,
    agents,
    lastlooks,
    plugins,
    watchtower_alerts: watchtowerAlerts,
    user_questions: userQuestions,
  };
  const isLocalPayload =
    typeof payload.mode === "string" &&
    payload.mode.trim().toLowerCase() === "local";
  if (isLocalPayload) {
    cachedFallbackQuota = null;
    delete out.quota;
    if (currentConfig && isLoopbackApiUrl(currentConfig.apiUrl)) {
      if (typeof payload.server_version === "string" && payload.server_version.trim()) {
        updateLocalServerVersion(payload.server_version.trim());
      } else if (!localServerVersion || Date.now() - localServerHealthProbedAt > 30000) {
        probeLocalServerHealthVersion().catch(() => {});
      }
    } else {
      updateLocalServerVersion("");
    }
  } else {
    updateLocalServerVersion("");
    const rawQuota =
      (payload.quota && typeof payload.quota === "object" && payload.quota) ||
      cachedFallbackQuota;
    if (rawQuota) {
      const base =
        (currentConfig && currentConfig.appUrl) || "https://app.23step.com";
      const upPath =
        typeof rawQuota.upgrade_url === "string" &&
        rawQuota.upgrade_url.startsWith("/")
          ? rawQuota.upgrade_url
          : "/app/billing";
      out.quota = {
        ...rawQuota,
        open_url: base.replace(/\/+$/, "") + upPath,
      };
    }
    if (!payload.quota) {
      maybeRefreshFallbackQuota(payload.reason === "run_started");
    } else {
      cachedFallbackQuota = null;
    }
  }
  lastTransformedPayload = out;
  if (typeof payload.launch_csrf === "string" && payload.launch_csrf.trim()) {
    lastLocalLaunchCSRF = payload.launch_csrf.trim();
  }
  if (typeof payload.show_progress_bar === "boolean" && currentConfig) {
    const serverProg = payload.show_progress_bar;
    const serverProgChanged =
      lastServerShowProgressBar !== null &&
      serverProg !== lastServerShowProgressBar;
    lastServerShowProgressBar = serverProg;
    if (
      Date.now() >= localShowProgressMutatedUntil &&
      (payload.reason === "settings_changed" ||
        serverProgChanged ||
        !currentConfig.hasLocalShowProgressBar)
    ) {
      if (currentConfig.preferences.showProgressBar !== serverProg) {
        currentConfig = saveConfigToDisk({
          ...currentConfig,
          preferences: {
            ...currentConfig.preferences,
            showProgressBar: serverProg,
          },
          hasLocalShowProgressBar: !!currentConfig.hasLocalShowProgressBar,
          hasLocalAskIn23step: !!currentConfig.hasLocalAskIn23step,
        });
        broadcastSettings();
      }
    }
  }
  if (typeof payload.ask_in_23step === "boolean" && currentConfig) {
    const serverAsk = payload.ask_in_23step;
    const serverAskChanged =
      lastServerAskIn23step !== null &&
      serverAsk !== lastServerAskIn23step;
    lastServerAskIn23step = serverAsk;
    if (
      Date.now() >= localAskIn23stepMutatedUntil &&
      (payload.reason === "settings_changed" ||
        serverAskChanged ||
        !currentConfig.hasLocalAskIn23step)
    ) {
      if (currentConfig.preferences.askIn23step !== serverAsk) {
        currentConfig = saveConfigToDisk({
          ...currentConfig,
          preferences: {
            ...currentConfig.preferences,
            askIn23step: serverAsk,
          },
          hasLocalShowProgressBar: !!currentConfig.hasLocalShowProgressBar,
          hasLocalAskIn23step: !!currentConfig.hasLocalAskIn23step,
        });
        broadcastSettings();
      }
    }
  }
  if (typeof payload.ask_in_23step_timeout_sec === "number" && payload.ask_in_23step_timeout_sec > 0 && currentConfig) {
    const serverAskSec = Math.round(
      clampNum(payload.ask_in_23step_timeout_sec, 15, 240, DEFAULT_PREFERENCES.askIn23stepTimeoutSec)
    );
    if (
      Date.now() >= localAskIn23stepMutatedUntil &&
      currentConfig.preferences.askIn23stepTimeoutSec !== serverAskSec
    ) {
      currentConfig = saveConfigToDisk({
        ...currentConfig,
        preferences: {
          ...currentConfig.preferences,
          askIn23stepTimeoutSec: serverAskSec,
        },
        hasLocalShowProgressBar: !!currentConfig.hasLocalShowProgressBar,
        hasLocalAskIn23step: !!currentConfig.hasLocalAskIn23step,
        hasLocalCommitReady: !!currentConfig.hasLocalCommitReady,
        hasLocalAutoLaunchCommitActions: !!currentConfig.hasLocalAutoLaunchCommitActions,
      });
      broadcastSettings();
    }
  }
  if (typeof payload.commit_ready === "boolean" && currentConfig) {
    const serverCR = payload.commit_ready;
    const serverCRChanged =
      lastServerCommitReady !== null &&
      serverCR !== lastServerCommitReady;
    lastServerCommitReady = serverCR;
    if (
      Date.now() >= localCommitReadyMutatedUntil &&
      (payload.reason === "settings_changed" ||
        serverCRChanged ||
        !currentConfig.hasLocalCommitReady)
    ) {
      if (currentConfig.preferences.commitReady !== serverCR) {
        currentConfig = saveConfigToDisk({
          ...currentConfig,
          preferences: {
            ...currentConfig.preferences,
            commitReady: serverCR,
          },
          hasLocalShowProgressBar: !!currentConfig.hasLocalShowProgressBar,
          hasLocalAskIn23step: !!currentConfig.hasLocalAskIn23step,
          hasLocalCommitReady: !!currentConfig.hasLocalCommitReady,
          hasLocalAutoLaunchCommitActions: !!currentConfig.hasLocalAutoLaunchCommitActions,
        });
        writeSharedCommitReadySafe(serverCR);
        broadcastSettings();
      }
    }
  }
  if (typeof payload.auto_launch_commit_actions === "boolean" && currentConfig) {
    const serverAuto = payload.auto_launch_commit_actions;
    const serverAutoChanged =
      lastServerAutoLaunchCommit !== null &&
      serverAuto !== lastServerAutoLaunchCommit;
    lastServerAutoLaunchCommit = serverAuto;
    if (
      Date.now() >= localAutoLaunchCommitMutatedUntil &&
      (payload.reason === "settings_changed" ||
        serverAutoChanged ||
        !currentConfig.hasLocalAutoLaunchCommitActions)
    ) {
      if (currentConfig.preferences.autoLaunchCommitActions !== serverAuto) {
        currentConfig = saveConfigToDisk({
          ...currentConfig,
          preferences: {
            ...currentConfig.preferences,
            autoLaunchCommitActions: serverAuto,
          },
          hasLocalShowProgressBar: !!currentConfig.hasLocalShowProgressBar,
          hasLocalAskIn23step: !!currentConfig.hasLocalAskIn23step,
          hasLocalCommitReady: !!currentConfig.hasLocalCommitReady,
          hasLocalAutoLaunchCommitActions: !!currentConfig.hasLocalAutoLaunchCommitActions,
        });
        writeSharedAutoLaunchCommitActionsSafe(serverAuto);
        broadcastSettings();
      }
    }
  }
  rebuildTrayMenu();
  notifyReconcilerActivity(runningCount, payload.reason);
  if (overlayUpdater && runningCount === 0 && securityAlertCount === 0) {
    overlayUpdater.notifyIdleStateChanged();
  }
  return out;
}

let lastServerShowProgressBar = null;
let localShowProgressMutatedUntil = 0;
let lastServerAskIn23step = null;
let localAskIn23stepMutatedUntil = 0;
let lastServerCommitReady = null;
let localCommitReadyMutatedUntil = 0;
let lastServerAutoLaunchCommit = null;
let localAutoLaunchCommitMutatedUntil = 0;
let lastLocalLaunchCSRF = "";
let localServerVersion = "";
let localServerHealthProbedAt = 0;
let localServerHealthInFlight = null;
let staleLocalServer = null;

function getCurrentOverlaySemver() {
  const updSnap = overlayUpdater ? overlayUpdater.getSnapshot() : null;
  if (updSnap && typeof updSnap.currentVersion === "string" && updSnap.currentVersion.trim()) {
    return updSnap.currentVersion.trim();
  }
  try {
    return typeof app.getVersion === "function" ? String(app.getVersion() || "").trim() : "";
  } catch (_e) {
    return "";
  }
}

function updateLocalServerVersion(ver) {
  const clean = typeof ver === "string" ? ver.trim() : "";
  localServerVersion = clean;
  const isLoopback = !!(currentConfig && isLoopbackApiUrl(currentConfig.apiUrl));
  const nextStale = computeStaleLocalServerState({
    serverVersion: clean,
    overlayVersion: getCurrentOverlaySemver(),
    isLoopback,
  });
  const prevKey = staleLocalServer
    ? `${staleLocalServer.runningVersion}|${staleLocalServer.expectedVersion}`
    : "";
  const nextKey = nextStale
    ? `${nextStale.runningVersion}|${nextStale.expectedVersion}`
    : "";
  staleLocalServer = nextStale;
  if (prevKey !== nextKey) {
    broadcastConnectionState();
  }
}

async function probeLocalServerHealthVersion() {
  if (!currentConfig || !currentConfig.apiUrl || !isLoopbackApiUrl(currentConfig.apiUrl)) {
    updateLocalServerVersion("");
    return "";
  }
  if (localServerHealthInFlight) return localServerHealthInFlight;
  localServerHealthProbedAt = Date.now();
  localServerHealthInFlight = (async () => {
    try {
      const target = new URL("/health", currentConfig.apiUrl.replace(/\/+$/, "") + "/");
      const mod = target.protocol === "https:" ? https : http;
      const body = await new Promise((resolve) => {
        const req = mod.request(
          target,
          { method: "GET", headers: { Accept: "application/json" }, timeout: 2500 },
          (res) => {
            if (res.statusCode !== 200) {
              res.resume();
              resolve(null);
              return;
            }
            let txt = "";
            res.setEncoding("utf8");
            res.on("data", (chunk) => {
              if (txt.length < 4096) txt += chunk;
            });
            res.on("end", () => {
              try {
                resolve(JSON.parse(txt));
              } catch (_e) {
                resolve(null);
              }
            });
          }
        );
        req.on("timeout", () => {
          req.destroy();
          resolve(null);
        });
        req.on("error", () => resolve(null));
        req.end();
      });
      if (body && body.ok && body.mode === "local" && typeof body.version === "string") {
        updateLocalServerVersion(body.version);
        return body.version;
      }
      return "";
    } catch (_e) {
      return "";
    } finally {
      localServerHealthInFlight = null;
    }
  })();
  return localServerHealthInFlight;
}

async function syncLivePreferenceToServer(bodyObj) {
  if (!currentConfig || !currentConfig.apiUrl) return;
  const allowLocalNoAuth = isLoopbackApiUrl(currentConfig.apiUrl);
  const bearer = await ensureFreshOverlayToken(false);
  if (!bearer && !allowLocalNoAuth) return;
  let target;
  try {
    target = new URL(
      "/app/live/preferences",
      currentConfig.apiUrl.replace(/\/+$/, "") + "/"
    );
  } catch (_e) {
    return;
  }
  const bodyBuf = Buffer.from(JSON.stringify(bodyObj || {}), "utf8");
  const mod = target.protocol === "https:" ? https : http;
  const headers = {
    "Content-Type": "application/json",
    "Content-Length": String(bodyBuf.length),
    Accept: "application/json",
  };
  if (bearer) {
    headers.Authorization = "Bearer " + bearer;
  }
  await new Promise((resolve) => {
    const req = mod.request(
      target,
      { method: "POST", headers, timeout: 5000 },
      (res) => {
        res.resume();
        res.on("end", resolve);
      }
    );
    req.on("error", resolve);
    req.on("timeout", () => {
      req.destroy();
      resolve();
    });
    req.write(bodyBuf);
    req.end();
  });
}

async function syncAskIn23stepToServer(enabled) {
  return syncLivePreferenceToServer({ ask_in_23step: !!enabled });
}

async function syncAskIn23stepTimeoutSecToServer(sec) {
  const clean = Math.round(clampNum(sec, 15, 240, DEFAULT_PREFERENCES.askIn23stepTimeoutSec));
  return syncLivePreferenceToServer({ ui_prefs: { askIn23stepTimeoutSec: clean } });
}

async function syncCommitReadyToServer(enabled) {
  return syncLivePreferenceToServer({ commit_ready: !!enabled });
}

async function syncAutoLaunchCommitActionsToServer(enabled) {
  return syncLivePreferenceToServer({ auto_launch_commit_actions: !!enabled });
}

async function syncShowProgressBarToServer(enabled) {
  if (!currentConfig || !currentConfig.apiUrl) return;
  const allowLocalNoAuth = isLoopbackApiUrl(currentConfig.apiUrl);
  const bearer = await ensureFreshOverlayToken(false);
  if (!bearer && !allowLocalNoAuth) return;
  let target;
  try {
    target = new URL(
      "/app/live/preferences",
      currentConfig.apiUrl.replace(/\/+$/, "") + "/"
    );
  } catch (_e) {
    return;
  }
  const bodyBuf = Buffer.from(
    JSON.stringify({ show_progress_bar: !!enabled }),
    "utf8"
  );
  const mod = target.protocol === "https:" ? https : http;
  const headers = {
    "Content-Type": "application/json",
    "Content-Length": String(bodyBuf.length),
    Accept: "application/json",
  };
  if (bearer) {
    headers.Authorization = "Bearer " + bearer;
  }
  await new Promise((resolve) => {
    const req = mod.request(
      target,
      { method: "POST", headers, timeout: 5000 },
      (res) => {
        res.resume();
        res.on("end", resolve);
      }
    );
    req.on("timeout", () => {
      req.destroy();
      resolve();
    });
    req.on("error", () => resolve());
    req.write(bodyBuf);
    req.end();
  });
}

let cachedFallbackQuota = null;
let fallbackQuotaFetchedAt = 0;
let fallbackQuotaInFlight = false;

async function maybeRefreshFallbackQuota(force) {
  if (!currentConfig || !currentConfig.token || fallbackQuotaInFlight) return;
  const now = Date.now();
  if (!force && cachedFallbackQuota && now - fallbackQuotaFetchedAt < 45000) {
    return;
  }
  fallbackQuotaInFlight = true;
  try {
    const res = await requestApiBuffer("/app/dashboard?format=json&range=24h", 8000);
    if (res.status >= 200 && res.status < 300) {
      const doc = JSON.parse(res.body.toString("utf8"));
      const pq = doc && doc.plan_quota;
      if (pq && typeof pq === "object") {
        const runs = Number(pq.monthly_runs) || 0;
        const limit = Number(pq.monthly_limit) || 0;
        const pct =
          limit > 0
            ? Math.min(100, Math.round((runs * 100) / limit))
            : 0;
        const limitReached = limit > 0 && runs >= limit;
        const nearLimit = !limitReached && limit > 0 && pct >= 80;
        cachedFallbackQuota = {
          plan_id: pq.plan_id || "free",
          plan_name: pq.plan_name || "Free",
          monthly_runs: runs,
          monthly_limit: limit,
          remaining_runs: limit > 0 ? Math.max(0, limit - runs) : -1,
          monthly_pct: pct,
          seat_limit: Number(pq.seat_limit) || 0,
          near_limit: nearLimit,
          limit_reached: limitReached,
          upgrade_url: "/app/billing",
        };
        fallbackQuotaFetchedAt = Date.now();
        if (lastTransformedPayload && !lastTransformedPayload.quota) {
          const base =
            (currentConfig && currentConfig.appUrl) || "https://app.23step.com";
          lastTransformedPayload = {
            ...lastTransformedPayload,
            quota: {
              ...cachedFallbackQuota,
              open_url: base.replace(/\/+$/, "") + "/app/billing",
            },
          };
          rebuildTrayMenu();
          if (mainWindow && !mainWindow.isDestroyed()) {
            mainWindow.webContents.send("live-payload", lastTransformedPayload);
          }
        }
      }
    }
  } catch (_e) {
  } finally {
    fallbackQuotaInFlight = false;
  }
}

async function ensureFreshOverlayToken(forceRefresh = false) {
  if (!currentConfig || !currentConfig.apiUrl) return "";
  if (currentConfig.authKind !== "oauth") {
    return currentConfig.token || "";
  }
  try {
    const fresh = await getFreshOAuthToken(currentConfig.apiUrl, {
      cliBin: resolveStep23CliBin(),
      forceRefresh,
    });
    if (fresh && fresh.token) {
      currentConfig.token = fresh.token;
      if (fresh.profile && fresh.profile.email) {
        currentConfig.authEmail = fresh.profile.email;
      }
      return fresh.token;
    }
  } catch (_e) {}
  return currentConfig.token || "";
}

async function requestApiBuffer(urlPath, timeoutMs = 10000, allowRefreshRetry = true) {
  if (!currentConfig || !currentConfig.apiUrl) {
    throw new Error("missing api url");
  }
  const token = await ensureFreshOverlayToken(false);
  const doOnce = (bearer) =>
    new Promise((resolve, reject) => {
      let target;
      try {
        target = new URL(
          urlPath,
          currentConfig.apiUrl.replace(/\/+$/, "") + "/"
        );
      } catch (err) {
        reject(err);
        return;
      }
      const mod = target.protocol === "https:" ? https : http;
      const headers = { Accept: "*/*" };
      if (bearer) {
        headers.Authorization = "Bearer " + bearer;
      }
      const req = mod.request(
        target,
        { method: "GET", headers, timeout: timeoutMs },
        (res) => {
          const chunks = [];
          res.on("data", (chunk) => chunks.push(chunk));
          res.on("end", () => {
            resolve({
              status: res.statusCode || 500,
              contentType:
                res.headers["content-type"] || "application/octet-stream",
              body: Buffer.concat(chunks),
            });
          });
        }
      );
      req.on("timeout", () => {
        req.destroy(new Error("timeout"));
      });
      req.on("error", reject);
      req.end();
    });

  const first = await doOnce(token);
  if (first.status === 401 && allowRefreshRetry && currentConfig.authKind === "oauth") {
    const refreshed = await ensureFreshOverlayToken(true);
    if (refreshed && refreshed !== token) {
      return doOnce(refreshed);
    }
  }
  return first;
}

async function postApiJson(urlPath, bodyObj, timeoutMs = 8000, allowRefreshRetry = true, extraHeaders = null) {
  if (!currentConfig || !currentConfig.apiUrl) {
    return { ok: false, status: 0, error: "missing api url" };
  }
  const allowLocalNoAuth = isLoopbackApiUrl(currentConfig.apiUrl);
  const token = await ensureFreshOverlayToken(false);
  if (!token && !allowLocalNoAuth) {
    return { ok: false, status: 401, error: "not authenticated" };
  }
  const bodyBuf = Buffer.from(JSON.stringify(bodyObj || {}), "utf8");
  const doOnce = (bearer) =>
    new Promise((resolve) => {
      let target;
      try {
        target = new URL(
          urlPath,
          currentConfig.apiUrl.replace(/\/+$/, "") + "/"
        );
      } catch (err) {
        resolve({ ok: false, status: 0, error: (err && err.message) || "invalid url" });
        return;
      }
      const mod = target.protocol === "https:" ? https : http;
      const headers = {
        "Content-Type": "application/json",
        "Content-Length": String(bodyBuf.length),
        Accept: "application/json",
      };
      if (extraHeaders && typeof extraHeaders === "object") {
        for (const [hk, hv] of Object.entries(extraHeaders)) {
          if (hv) headers[hk] = String(hv);
        }
      }
      if (bearer) {
        headers.Authorization = "Bearer " + bearer;
      }
      const req = mod.request(
        target,
        { method: "POST", headers, timeout: timeoutMs },
        (res) => {
          const chunks = [];
          res.on("data", (chunk) => chunks.push(chunk));
          res.on("end", () => {
            const status = res.statusCode || 500;
            const rawText = Buffer.concat(chunks).toString("utf8");
            let data = null;
            try {
              data = rawText ? JSON.parse(rawText) : null;
            } catch (_e) {}
            let errMsg = (data && data.error) || "";
            if (!errMsg && !(status >= 200 && status < 300)) {
              errMsg =
                status === 404
                  ? "Not supported by server (404 — update or restart server)"
                  : "Request failed (" + status + ")";
            }
            resolve({
              ok: status >= 200 && status < 300,
              status,
              data,
              error: errMsg,
            });
          });
        }
      );
      req.on("timeout", () => {
        req.destroy();
        resolve({ ok: false, status: 0, error: "request timed out" });
      });
      req.on("error", (err) => {
        resolve({ ok: false, status: 0, error: (err && err.message) || "network error" });
      });
      req.write(bodyBuf);
      req.end();
    });

  const first = await doOnce(token);
  if (first.status === 401 && allowRefreshRetry && currentConfig.authKind === "oauth") {
    const refreshed = await ensureFreshOverlayToken(true);
    if (refreshed && refreshed !== token) {
      return doOnce(refreshed);
    }
  }
  return first;
}

function stopLiveStream() {
  if (reconnectTimer) {
    clearTimeout(reconnectTimer);
    reconnectTimer = null;
  }
  if (fallbackPollTimer) {
    clearInterval(fallbackPollTimer);
    fallbackPollTimer = null;
  }
  if (activeStreamReq) {
    try {
      activeStreamReq.destroy();
    } catch (_e) {}
    activeStreamReq = null;
  }
}

function isLoopbackApiUrl(rawUrl) {
  try {
    const u = new URL(String(rawUrl || "").trim());
    return (u.protocol === "http:" || u.protocol === "https:") && isLoopbackHost(u.hostname);
  } catch (_e) {
    return false;
  }
}

async function pollSnapshotOnce() {
  if (!currentConfig || (!currentConfig.token && !isLoopbackApiUrl(currentConfig.apiUrl))) return;
  try {
    const res = await requestApiBuffer("/app/live/snapshot", 8000);
    if (res.status === 401 || res.status === 403) {
      setConnectionState("unauthorized", "API key rejected (401/403)");
      return;
    }
    if (res.status >= 200 && res.status < 300) {
      const parsed = JSON.parse(res.body.toString("utf8"));
      setConnectionState("live", "");
      if (mainWindow && !mainWindow.isDestroyed()) {
        mainWindow.webContents.send("live-payload", transformPayload(parsed));
      }
    }
  } catch (_e) {}
}

function scheduleReconnect() {
  if (reconnectTimer) return;
  const delay = backoffMs;
  backoffMs = Math.min(15000, Math.round(backoffMs * 1.7));
  reconnectTimer = setTimeout(() => {
    reconnectTimer = null;
    startLiveStream();
  }, delay);
}

async function startLiveStream(retriedRefresh = false) {
  stopLiveStream();
  const allowLocalNoAuth = !!(currentConfig && isLoopbackApiUrl(currentConfig.apiUrl));
  if (!currentConfig || (!currentConfig.token && !allowLocalNoAuth)) {
    setConnectionState(
      "needs_token",
      "Sign in with Browser (OAuth), configure an API key, or point at 23step serve (127.0.0.1:8787)"
    );
    return;
  }

  const bearer = await ensureFreshOverlayToken(false);
  if (!bearer && !allowLocalNoAuth) {
    setConnectionState(
      "unauthorized",
      "OAuth session expired — sign in again in Settings"
    );
    return;
  }

  let target;
  try {
    target = new URL(
      "/app/live/events",
      currentConfig.apiUrl.replace(/\/+$/, "") + "/"
    );
  } catch (_e) {
    setConnectionState("error", "Invalid API URL");
    return;
  }

  setConnectionState("connecting", "Connecting to " + currentConfig.apiUrl);
  const mod = target.protocol === "https:" ? https : http;
  const reqHeaders = {
    Accept: "text/event-stream",
    "Cache-Control": "no-cache",
  };
  if (bearer) {
    reqHeaders.Authorization = "Bearer " + bearer;
  }
  const req = mod.request(
    target,
    {
      method: "GET",
      headers: reqHeaders,
    },
    (res) => {
      if (res.statusCode === 401 && currentConfig.authKind === "oauth" && !retriedRefresh) {
        res.resume();
        ensureFreshOverlayToken(true).then((nextTok) => {
          if (nextTok && nextTok !== bearer) {
            startLiveStream(true);
          } else {
            setConnectionState(
              "unauthorized",
              "OAuth session expired — sign in again in Settings"
            );
          }
        });
        return;
      }
      if (res.statusCode === 401 || res.statusCode === 403) {
        res.resume();
        setConnectionState(
          "unauthorized",
          currentConfig.authKind === "oauth"
            ? "OAuth session rejected — sign in again in Settings"
            : "API key rejected — sign in with OAuth or check runs:read scope"
        );
        return;
      }
      if (res.statusCode !== 200) {
        res.resume();
        setConnectionState("reconnecting", "HTTP " + res.statusCode);
        scheduleReconnect();
        return;
      }

      backoffMs = 1500;
      setConnectionState("live", "");
      res.setEncoding("utf8");

      let buffer = "";
      let dataLines = [];

      res.on("data", (chunk) => {
        buffer += chunk;
        let nl;
        while ((nl = buffer.indexOf("\n")) >= 0) {
          const line = buffer.slice(0, nl).replace(/\r$/, "");
          buffer = buffer.slice(nl + 1);

          if (line === "") {
            if (dataLines.length > 0) {
              const rawJson = dataLines.join("\n");
              dataLines = [];
              try {
                const parsed = JSON.parse(rawJson);
                if (mainWindow && !mainWindow.isDestroyed()) {
                  mainWindow.webContents.send(
                    "live-payload",
                    transformPayload(parsed)
                  );
                }
              } catch (_e) {}
            }
            continue;
          }
          if (line.startsWith(":")) continue;
          if (line.startsWith("data:")) {
            dataLines.push(line.slice(5).trimStart());
          }
        }
      });

      res.on("end", () => {
        if (activeStreamReq === req) {
          activeStreamReq = null;
          setConnectionState("reconnecting", "Stream closed — reconnecting");
          scheduleReconnect();
        }
      });

      res.on("error", () => {
        if (activeStreamReq === req) {
          activeStreamReq = null;
          setConnectionState("reconnecting", "Connection interrupted");
          scheduleReconnect();
        }
      });
    }
  );

  req.on("error", (err) => {
    if (activeStreamReq === req) {
      activeStreamReq = null;
      setConnectionState("reconnecting", err.message || "Network error");
      scheduleReconnect();
    }
  });

  activeStreamReq = req;
  req.end();

  fallbackPollTimer = setInterval(() => {
    if (connectionStatus.state !== "live") {
      pollSnapshotOnce();
    }
  }, 12000);
}

function hardenWebContents(wc) {
  if (!wc) return;
  wc.setWindowOpenHandler(() => ({ action: "deny" }));
  wc.on("will-navigate", (ev, navUrl) => {
    if (!String(navUrl || "").startsWith("file://")) {
      ev.preventDefault();
    }
  });
}

const VALID_SETTINGS_TABS = new Set([
  "general",
  "notifications",
  "animations",
  "connection",
  "updates",
]);

function sanitizeSettingsTab(raw) {
  const s = String(raw || "").trim().toLowerCase();
  if (s === "popups") return "notifications";
  return VALID_SETTINGS_TABS.has(s) ? s : "";
}

function openSettingsWindow(initialTab) {
  const targetTab = sanitizeSettingsTab(initialTab);
  refreshLoginItemFromOS();
  if (overlayUpdater && typeof overlayUpdater.checkExternalDiskUpdate === "function") {
    try {
      overlayUpdater.checkExternalDiskUpdate();
    } catch (_e) {}
  }
  if (settingsWindow && !settingsWindow.isDestroyed()) {
    settingsWindow.show();
    settingsWindow.focus();
    if (targetTab) {
      settingsWindow.webContents.send("select-settings-tab", targetTab);
    }
    return;
  }

  const wa = targetWorkArea();
  const winW = 588;
  const winH = 700;
  const x = Math.round(wa.x + Math.max(0, (wa.width - winW) / 2));
  const y = Math.round(wa.y + Math.max(0, (wa.height - winH) / 2));

  settingsWindow = new BrowserWindow({
    width: winW,
    height: winH,
    x,
    y,
    minWidth: 500,
    minHeight: 520,
    title: "23step Overlay Settings",
    backgroundColor: "#0b0f17",
    titleBarStyle: IS_MAC ? "hiddenInset" : "default",
    autoHideMenuBar: true,
    alwaysOnTop: true,
    icon: path.join(__dirname, "assets", "icon.png"),
    webPreferences: {
      preload: path.join(__dirname, "preload.js"),
      contextIsolation: true,
      nodeIntegration: false,
      sandbox: true,
    },
  });

  hardenWebContents(settingsWindow.webContents);
  settingsWindow.loadFile(
    path.join(__dirname, "settings.html"),
    targetTab ? { hash: targetTab } : undefined
  );
  settingsWindow.on("focus", () => {
    refreshLoginItemFromOS();
    if (overlayUpdater && typeof overlayUpdater.checkExternalDiskUpdate === "function") {
      try {
        overlayUpdater.checkExternalDiskUpdate();
      } catch (_e) {}
    }
  });
  settingsWindow.on("closed", () => {
    settingsWindow = null;
    if (overlayUpdater) {
      overlayUpdater.notifyIdleStateChanged();
    }
  });
}

function isAutoUpdateEnvDisabled() {
  return ["1", "true", "yes", "on"].includes(
    String(process.env.STEP23_NO_AUTO_UPDATE || "").trim().toLowerCase()
  );
}

function closeUpdatePromptWindow() {
  if (updatePromptWindow && !updatePromptWindow.isDestroyed()) {
    updatePromptWindow.close();
  }
}

function openUpdatePromptWindow() {
  if (updatePromptWindow && !updatePromptWindow.isDestroyed()) {
    updatePromptWindow.show();
    updatePromptWindow.focus();
    const snap = overlayUpdater ? overlayUpdater.getSnapshot() : null;
    if (snap) {
      updatePromptWindow.webContents.send("update-state", snap);
    }
    return;
  }

  const wa = targetWorkArea();
  const winW = 436;
  const winH = 292;
  const x = Math.round(wa.x + (wa.width - winW) / 2);
  const y = Math.round(wa.y + Math.max(40, (wa.height - winH) / 3));

  updatePromptWindow = new BrowserWindow({
    width: winW,
    height: winH,
    x,
    y,
    resizable: false,
    minimizable: false,
    maximizable: false,
    fullscreenable: false,
    title: "23step Update Available",
    backgroundColor: "#0b0f17",
    titleBarStyle: IS_MAC ? "hiddenInset" : "default",
    autoHideMenuBar: true,
    alwaysOnTop: true,
    icon: path.join(__dirname, "assets", "icon.png"),
    webPreferences: {
      preload: path.join(__dirname, "preload.js"),
      contextIsolation: true,
      nodeIntegration: false,
      sandbox: true,
    },
  });

  hardenWebContents(updatePromptWindow.webContents);
  updatePromptWindow.loadFile(path.join(__dirname, "update-prompt.html"));
  updatePromptWindow.on("closed", () => {
    const snap = overlayUpdater ? overlayUpdater.getSnapshot() : null;
    if (snap && (snap.state === "ready" || snap.state === "available")) {
      const key =
        String(snap.releaseKey || "").trim() ||
        normalizeReleaseKey(snap.availableVersion, snap.availableCommit);
      if (key) {
        dismissedUpdatePromptKey = key;
      }
    }
    updatePromptWindow = null;
  });
}

function isAutoUpdatePrefEnabled() {
  return !currentConfig || currentConfig.preferences.autoUpdate !== false;
}

function isAutoUpdateActive() {
  return isAutoUpdatePrefEnabled() && !isAutoUpdateEnvDisabled();
}

function canAutoRestartOverlayNow() {
  return (
    !currentLayout.expanded &&
    !currentLayout.popover &&
    !currentLayout.dragging &&
    !currentLayout.resizing
  );
}

function clearSkippedUpdateIfMatched(rawKey) {
  const key = normalizeReleaseKey(rawKey);
  if (
    !key ||
    !currentConfig ||
    !currentConfig.preferences ||
    currentConfig.preferences.skippedUpdateVersion !== key
  ) {
    return;
  }
  currentConfig = saveConfigToDisk({
    ...currentConfig,
    preferences: sanitizePreferences({
      ...currentConfig.preferences,
      skippedUpdateVersion: "",
    }),
    hasLocalShowProgressBar: !!currentConfig.hasLocalShowProgressBar,
  });
  writeSharedUpdatePrefsSafe({ skippedUpdateVersion: "" });
  broadcastSettings();
}

let applyUpdatePromise = null;
let pendingForceApply = false;
let cliSyncedReleaseKey = "";

async function syncInstalledCliUpdate() {
  if (isAutoUpdateEnvDisabled()) return { ok: false, skipped: true };
  const cliBin = resolveStep23CliBin();
  if (!cliBin) return { ok: false, skipped: true };
  const snap = overlayUpdater ? overlayUpdater.getSnapshot() : null;
  if (snap) {
    broadcastUpdateState({
      ...snap,
      cliUpdating: true,
      detail: "Updating 23step CLI and restarting services…",
    });
  }
  const updateUrl =
    String(process.env.STEP23_UPDATE_URL || "").trim() || DEFAULT_UPDATE_URL;
  return updateInstalledCliBinary({ cliBin, updateUrl, timeoutMs: 25000 });
}

async function applyUpdateWithCli({ requireIdle = false } = {}) {
  if (!overlayUpdater || !overlayUpdater.hasStagedUpdate()) return false;
  if (!requireIdle) {
    pendingForceApply = true;
  }
  if (applyUpdatePromise) {
    return applyUpdatePromise;
  }
  applyUpdatePromise = (async () => {
    try {
      const snap = overlayUpdater.getSnapshot();
      const releaseKey =
        snap && typeof snap.releaseKey === "string" ? snap.releaseKey.trim() : "";
      const key =
        releaseKey ||
        normalizeReleaseKey(snap && snap.availableVersion, snap && snap.availableCommit);
      if (releaseKey && cliSyncedReleaseKey !== releaseKey) {
        const res = await syncInstalledCliUpdate().catch(() => null);
        if (res && (res.ok || res.skipped)) {
          cliSyncedReleaseKey = releaseKey;
        }
      }
      if (!overlayUpdater || !overlayUpdater.hasStagedUpdate()) return false;
      if (requireIdle && !pendingForceApply) {
        if (!isAutoUpdateActive() || !canAutoRestartOverlayNow()) {
          broadcastUpdateState(overlayUpdater.getSnapshot());
          return false;
        }
      }
      clearSkippedUpdateIfMatched(key);
      closeUpdatePromptWindow();
      return overlayUpdater.applyStagedUpdate({ relaunch: true });
    } catch (err) {
      if (overlayUpdater) {
        broadcastUpdateState({
          ...overlayUpdater.getSnapshot(),
          state: "error",
          cliUpdating: false,
          detail: err && err.message ? err.message : "Failed to apply update",
        });
      }
      throw err;
    } finally {
      applyUpdatePromise = null;
      pendingForceApply = false;
    }
  })();
  return applyUpdatePromise;
}

async function runInteractiveUpdateCheck({ fromSettings = false } = {}) {
  if (!overlayUpdater) return null;
  dismissedUpdatePromptKey = "";
  const autoPrefOn = isAutoUpdatePrefEnabled();
  const envDisabled = isAutoUpdateEnvDisabled();
  const autoOn = autoPrefOn && !envDisabled;
  const snap = await overlayUpdater.checkForUpdates({
    download: autoOn,
    applyNow: false,
    interactive: true,
  });
  if (autoOn && snap && snap.state === "ready" && overlayUpdater.hasStagedUpdate()) {
    try {
      await applyUpdateWithCli();
      return overlayUpdater.getSnapshot();
    } catch (err) {
      return {
        ...overlayUpdater.getSnapshot(),
        state: "error",
        cliUpdating: false,
        detail: err && err.message ? err.message : "Failed to apply update",
      };
    }
  }
  if (autoOn && snap && snap.state === "up_to_date") {
    // Keep the installed 23step CLI + running serve/reconcile daemons in sync
    // even when the Overlay bundle itself is already up to date.
    syncInstalledCliUpdate()
      .catch(() => {})
      .finally(() => {
        if (overlayUpdater) {
          broadcastUpdateState(overlayUpdater.getSnapshot());
        }
      });
  } else if (
    !envDisabled &&
    !autoPrefOn &&
    snap &&
    (snap.state === "ready" || snap.state === "available")
  ) {
    openUpdatePromptWindow();
  } else if (
    !fromSettings &&
    snap &&
    snap.state === "available" &&
    snap.managedBy &&
    snap.upgradeCommand
  ) {
    openUpdatePromptWindow();
  }
  return snap;
}

function rebuildTrayMenu() {
  if (!tray) return;
  let statusLabel = "23step Overlay";
  if (currentConfig && currentConfig.preferences.hideOverlay) {
    statusLabel = "Overlay Hidden";
  } else if (connectionStatus.state === "live") {
    if (runningCount > 0 && waitingCount > 0) {
      const execCount = runningCount - waitingCount;
      statusLabel =
        execCount > 0
          ? `Live · ${execCount} running · ${waitingCount} waiting`
          : `Live · ${waitingCount} waiting for user`;
    } else if (runningCount > 0) {
      statusLabel = `Live · ${runningCount} running`;
    } else if (securityAlertCount > 0) {
      statusLabel = `Live · ${securityAlertCount} security ${securityAlertCount === 1 ? "alert" : "alerts"}`;
    } else {
      statusLabel = "Live · Idle";
    }
    if (runningCount > 0 && securityAlertCount > 0) {
      statusLabel += ` · ${securityAlertCount} security ${securityAlertCount === 1 ? "alert" : "alerts"}`;
    }
  } else if (connectionStatus.state === "needs_token") {
    statusLabel = "API Key Required";
  } else if (connectionStatus.state === "unauthorized") {
    statusLabel = "API Key Unauthorized";
  } else if (
    connectionStatus.state === "connecting" ||
    connectionStatus.state === "reconnecting"
  ) {
    statusLabel = "Reconnecting…";
  }

  const updSnap = overlayUpdater ? overlayUpdater.getSnapshot() : null;
  const verSuffix =
    updSnap && updSnap.currentVersion ? `v${updSnap.currentVersion}` : `v${app.getVersion()}`;
  const availTag =
    updSnap && updSnap.availableVersion && updSnap.availableCommit
      ? `${updSnap.availableVersion} · ${updSnap.availableCommit}`
      : (updSnap && (updSnap.availableVersion || updSnap.availableCommit)) || "latest";
  const updateMenuItem =
    updSnap && updSnap.state === "ready"
      ? {
          label: `Restart to Apply (${availTag})`,
          click: () => {
            applyUpdateWithCli().catch(() => {});
          },
        }
      : updSnap && (updSnap.state === "available" || updSnap.state === "skipped")
        ? {
            label:
              updSnap.state === "skipped"
                ? `Update Available (${availTag}, skipped)…`
                : `Update Available (${availTag})…`,
            click: () => {
              dismissedUpdatePromptKey = "";
              if ((updSnap.managedBy && updSnap.upgradeCommand) || !isAutoUpdateActive()) {
                openUpdatePromptWindow();
              } else {
                runInteractiveUpdateCheck({ fromSettings: false }).catch(() => {});
              }
            },
          }
        : {
            label:
              updSnap && updSnap.state === "checking"
                ? "Checking for Updates…"
                : updSnap && updSnap.state === "downloading"
                  ? "Downloading Update…"
                  : "Check for Updates…",
            enabled: !updSnap || (updSnap.state !== "checking" && updSnap.state !== "downloading"),
            click: () => {
              runInteractiveUpdateCheck({ fromSettings: false }).catch(() => {});
            },
          };

  const quota =
    lastTransformedPayload && lastTransformedPayload.quota
      ? lastTransformedPayload.quota
      : null;
  let quotaMenuItem = null;
  if (quota && typeof quota === "object") {
    const pName = quota.plan_name || "Free";
    const used = Number(quota.monthly_runs) || 0;
    const limit = Number(quota.monthly_limit) || 0;
    let qLabel = "";
    if (limit === 0) {
      qLabel = `Quota: ${used} steps · Unlimited (${pName})`;
    } else if (quota.limit_reached) {
      qLabel = `Plan Limit Reached: ${used} / ${limit} steps (${pName}) — Upgrade…`;
    } else {
      qLabel = `Quota: ${used} / ${limit} steps (${pName})`;
    }
    const qUrl =
      quota.open_url ||
      ((currentConfig && currentConfig.appUrl) || "https://app.23step.com").replace(
        /\/+$/,
        ""
      ) + "/app/billing";
    quotaMenuItem = {
      label: qLabel,
      click: () => shell.openExternal(qUrl).catch(() => {}),
    };
  }

  const template = [
    { label: `${statusLabel} (${verSuffix})`, enabled: false },
  ];
  if (securityAlertCount > 0) {
    const alertWord =
      securityAlertCount === 1 ? "security alert" : "security alerts";
    template.push({
      label: `⚠ ${securityAlertCount} pending ${alertWord}`,
      enabled: !(currentConfig && currentConfig.preferences.hideOverlay),
      click: () => {
        if (mainWindow && !mainWindow.isDestroyed()) {
          mainWindow.showInactive();
          if (!currentLayout.expanded) {
            mainWindow.webContents.send("toggle-expand");
          }
        }
      },
    });
  }
  if (quotaMenuItem) {
    template.push(quotaMenuItem);
  }
  const displayState = resolveOverlayDisplayState();
  const selectedDisplayId = displayState.selectedDisplayId;
  const monitorSubmenu = [
    {
      label: "Primary Display (Auto)",
      type: "radio",
      checked: !selectedDisplayId,
      click: () => setDockDisplayId(""),
    },
  ];
  if (displayState.displays.length > 0) {
    monitorSubmenu.push({ type: "separator" });
    for (const d of displayState.displays) {
      monitorSubmenu.push({
        label: d.label,
        type: "radio",
        checked: selectedDisplayId === d.id,
        click: () => setDockDisplayId(d.id),
      });
    }
  }
  if (displayState.isSelectedDisconnected) {
    monitorSubmenu.push(
      { type: "separator" },
      { label: "Saved monitor disconnected (using Primary)", enabled: false }
    );
  }
  if (displayState.displays.length > 1) {
    monitorSubmenu.push(
      { type: "separator" },
      {
        label: "Move to Next Monitor",
        click: () => {
          const latest = resolveOverlayDisplayState();
          const nextId = computeNextDisplayId(latest.displays, latest.activeDisplayId);
          if (nextId) setDockDisplayId(nextId);
        },
      }
    );
  }

  template.push(
    { type: "separator" },
    {
      label: "Expand / Collapse Panel",
      enabled: !(currentConfig && currentConfig.preferences.hideOverlay),
      click: () => {
        if (mainWindow && !mainWindow.isDestroyed()) {
          mainWindow.webContents.send("toggle-expand");
        }
      },
    },
    {
      label: "Monitor",
      submenu: monitorSubmenu,
    },
    {
      label: "Lock Widget Position",
      type: "checkbox",
      checked: !!(currentConfig && currentConfig.preferences.dockLocked),
      click: (item) => {
        if (!currentConfig) return;
        const mergedPrefs = sanitizePreferences({
          ...currentConfig.preferences,
          dockLocked: !!item.checked,
        });
        currentConfig = saveConfigToDisk({
          ...currentConfig,
          preferences: mergedPrefs,
          hasLocalShowProgressBar: !!currentConfig.hasLocalShowProgressBar,
        });
        broadcastSettings();
      },
    },
    {
      label: "Reopen After Restart",
      type: "checkbox",
      enabled: !!(loginItemState && loginItemState.supported),
      checked: !!(
        loginItemState &&
        loginItemState.supported &&
        currentConfig &&
        currentConfig.preferences.openAtLogin
      ),
      click: (item) => {
        setOpenAtLogin(!!item.checked);
      },
    },
    ...(IS_MAC &&
    loginItemState &&
    loginItemState.supported &&
    loginItemState.status === "requires-approval"
      ? [
          {
            label: "Approve in Login Items…",
            click: () => {
              openMacLoginItemsSettings();
            },
          },
        ]
      : []),
    {
      label: "Settings…",
      accelerator: "CommandOrControl+,",
      click: () => openSettingsWindow(),
    },
    updateMenuItem,
    {
      label: "Open 23step in Browser",
      click: () => {
        const appUrl =
          (currentConfig && currentConfig.appUrl) || "https://app.23step.com";
        shell.openExternal(appUrl.replace(/\/+$/, "") + "/app/dashboard");
      },
    },
    { type: "separator" },
    {
      label: "Quit 23step Overlay",
      accelerator: "CommandOrControl+Q",
      click: () => app.quit(),
    }
  );
  const menu = Menu.buildFromTemplate(template);

  tray.setToolTip(`23step — ${statusLabel}`);
  tray.setContextMenu(menu);
}

function setupAppMenu() {
  const appSubmenu = [
    { label: "About 23step Overlay", role: "about" },
    { type: "separator" },
    {
      label: "Settings…",
      accelerator: "CommandOrControl+,",
      click: () => openSettingsWindow(),
    },
    { type: "separator" },
    { role: "quit" },
  ];
  const template = [
    ...(IS_MAC ? [{ label: "23step Overlay", submenu: appSubmenu }] : []),
    { role: "editMenu" },
  ];
  Menu.setApplicationMenu(Menu.buildFromTemplate(template));
}

function createOverlayWindow() {
  const displayState = resolveOverlayDisplayState();
  lastActiveDisplayId = String(displayState.activeDisplayId || "");
  const bounds = computeWindowBounds(displayState);
  const winOpts = {
    x: bounds.x,
    y: bounds.y,
    width: bounds.width,
    height: bounds.height,
    show: !currentConfig.preferences.hideOverlay,
    frame: false,
    transparent: true,
    hasShadow: false,
    resizable: false,
    movable: false,
    minimizable: false,
    maximizable: false,
    fullscreenable: false,
    skipTaskbar: true,
    alwaysOnTop: true,
    focusable: false,
    icon: path.join(__dirname, "assets", "icon.png"),
    backgroundColor: "#00000000",
    webPreferences: {
      preload: path.join(__dirname, "preload.js"),
      contextIsolation: true,
      nodeIntegration: false,
      sandbox: true,
    },
  };
  if (IS_MAC) {
    winOpts.type = "panel";
  }

  mainWindow = new BrowserWindow(winOpts);
  hardenWebContents(mainWindow.webContents);

  mainWindow.on("blur", () => {
    if (overlayTempFocusable) {
      overlayTempFocusable = false;
      try {
        if (mainWindow && !mainWindow.isDestroyed()) {
          mainWindow.setFocusable(false);
        }
      } catch (_e) {}
    }
  });

  if (IS_MAC) {
    mainWindow.setVisibleOnAllWorkspaces(true, { visibleOnFullScreen: true });
    mainWindow.setAlwaysOnTop(true, "floating", 1);
    mainWindow.setIgnoreMouseEvents(true, { forward: true });
  } else {
    mainWindow.setAlwaysOnTop(true);
  }

  mainWindow.loadFile(path.join(__dirname, "index.html"));

  mainWindow.webContents.on("did-finish-load", () => {
    const snap = buildSettingsSnapshot();
    mainWindow.webContents.send("settings-updated", {
      ...snap.preferences,
      hasLocalShowProgressBar: snap.hasLocalShowProgressBar,
      hasLocalAskIn23step: snap.hasLocalAskIn23step,
      workArea: snap.workArea,
      displays: snap.displays,
      activeDisplayId: snap.activeDisplayId,
    });
    broadcastConnectionState();
    if (lastTransformedPayload) {
      mainWindow.webContents.send("live-payload", lastTransformedPayload);
    }
    startLiveStream();
    if (
      shouldOpenSettingsOnLaunch({
        token: currentConfig.token,
        allowLocalNoAuth: isLoopbackApiUrl(currentConfig.apiUrl),
        openSettings: cliArgs.openSettings,
        relaunching: cliArgs.relaunching,
        openedAtLogin: launchedAtLogin,
      })
    ) {
      openSettingsWindow();
    }
  });
}

async function acquireSingleInstance() {
  if (app.requestSingleInstanceLock()) {
    return true;
  }
  if (!cliArgs.relaunching) {
    return false;
  }
  for (let i = 0; i < 20; i++) {
    await new Promise((r) => setTimeout(r, 150));
    if (app.requestSingleInstanceLock()) {
      return true;
    }
  }
  return false;
}

app.on("second-instance", (_event, commandLine) => {
  if (
    Array.isArray(commandLine) &&
    (commandLine.includes("--relaunching") || commandLine.includes(OPENED_AT_LOGIN_FLAG))
  ) {
    return;
  }
  if (Array.isArray(commandLine) && commandLine.includes("--open-settings")) {
    openSettingsWindow();
    return;
  }
  if (currentConfig && currentConfig.preferences.hideOverlay) {
    openSettingsWindow();
  } else if (mainWindow && !mainWindow.isDestroyed()) {
    mainWindow.showInactive();
  }
});

app.whenReady().then(async () => {
  const gotLock = await acquireSingleInstance();
  if (!gotLock) {
    app.quit();
    return;
  }

  const appIconPath = path.join(__dirname, "assets", "icon.png");
  if (IS_MAC && app.dock) {
    if (fs.existsSync(appIconPath)) {
      try {
        app.dock.setIcon(appIconPath);
      } catch (_e) {}
    }
    app.dock.hide();
  }
  if (fs.existsSync(appIconPath)) {
    try {
      app.setAboutPanelOptions({
        applicationName: "23step Overlay",
        applicationVersion: app.getVersion(),
        iconPath: appIconPath,
      });
    } catch (_e) {}
  }

  currentConfig = loadConfig();
  loginItemManager = createLoginItemManager({
    platform: process.platform,
    isPackaged: app.isPackaged,
    appDir: __dirname,
    execPath: process.execPath,
    hasUserDataDir: !!cliArgs.hasUserDataDir,
    env: process.env,
    homedir: os.homedir(),
    appApi: app,
  });
  launchedAtLogin =
    !!cliArgs.openedAtLogin || loginItemManager.wasOpenedAtLogin(process.argv);
  const loginReconcile = loginItemManager.reconcileOnStartup({
    hasExplicitPref: !!currentConfig.hasExplicitOpenAtLogin,
    desiredOpenAtLogin: currentConfig.preferences.openAtLogin,
    appliedPath: currentConfig.loginItemAppliedPath,
    relaunching: !!cliArgs.relaunching,
  });
  loginItemState = loginReconcile.state;
  if (loginReconcile.shouldSaveConfig) {
    currentConfig = saveConfigToDisk({
      ...currentConfig,
      preferences: sanitizePreferences({
        ...currentConfig.preferences,
        openAtLogin: !!loginReconcile.openAtLogin,
      }),
      hasLocalShowProgressBar: !!currentConfig.hasLocalShowProgressBar,
      loginItemAppliedPath: loginReconcile.loginItemAppliedPath,
    });
  }
  overlayUpdater = createOverlayUpdater({
    appDir: __dirname,
    userDataDir: app.getPath("userData"),
    isPackaged: app.isPackaged,
    execPath: process.execPath,
    resourcesPath: process.resourcesPath || "",
    getUpdateUrl: () =>
      String(process.env.STEP23_UPDATE_URL || "").trim() || DEFAULT_UPDATE_URL,
    isAutoUpdateEnabled: isAutoUpdatePrefEnabled,
    getSkippedVersion: () =>
      (currentConfig &&
        currentConfig.preferences &&
        currentConfig.preferences.skippedUpdateVersion) ||
      "",
    promptBeforeRestart: false,
    canAutoRestartNow: canAutoRestartOverlayNow,
    onAutoApply: () => applyUpdateWithCli({ requireIdle: true }),
    onRelaunch: (plan) => {
      stopBackgroundReconciler();
      stopLiveStream();
      delete process.env.ELECTRON_RUN_AS_NODE;
      const forwardArgs = buildRelaunchArgs(process.argv);
      const relaunchOpts = { args: forwardArgs };
      if (
        IS_MAC &&
        plan &&
        (plan.kind === "full_bundle" || plan.kind === "external_restart") &&
        plan.bundleTargetDir
      ) {
        const nextExe = path.join(
          plan.bundleTargetDir,
          "Contents",
          "MacOS",
          "23step Overlay"
        );
        if (fs.existsSync(nextExe)) {
          relaunchOpts.execPath = nextExe;
        }
      }
      app.releaseSingleInstanceLock();
      app.relaunch(relaunchOpts);
      app.exit(0);
    },
    onStatusChange: (snap) => {
      broadcastUpdateState(snap);
      rebuildTrayMenu();
    },
  });
  setupAppMenu();

  protocol.handle("step23-img", async (request) => {
    try {
      const parsed = new URL(request.url);
      const apiPath = parsed.pathname + (parsed.search || "");
      if (!/^\/(runs|s|media)\//.test(apiPath)) {
        return new Response("Forbidden", { status: 403 });
      }
      const isThumb = isThumbApiPath(apiPath);
      const isImmutableImg =
        isThumb ||
        (typeof apiPath === "string" && /^\/(runs|s)\/[^/]+\/frames\//.test(apiPath));
      const upstream = isThumb
        ? await fetchThumbCached(apiPath)
        : await requestApiBuffer(apiPath, 10000);
      return new Response(upstream.body, {
        status: upstream.status,
        headers: {
          "Content-Type": upstream.contentType,
          "Cache-Control":
            isImmutableImg && upstream.status === 200 ? "private, max-age=3600" : "no-store",
        },
      });
    } catch (_e) {
      return new Response("Not found", { status: 404 });
    }
  });

  ipcMain.handle("get-settings", () => buildSettingsSnapshot());

  ipcMain.handle("update-settings", (_ev, patch) => {
    const prevShowProg = !!(
      currentConfig &&
      currentConfig.preferences &&
      currentConfig.preferences.showProgressBar
    );
    const progressBarChanged = !!(
      patch &&
      typeof patch.showProgressBar === "boolean" &&
      patch.showProgressBar !== prevShowProg
    );
    const prevAskIn23step = !!(
      currentConfig &&
      currentConfig.preferences &&
      currentConfig.preferences.askIn23step
    );
    const askIn23stepChanged = !!(
      patch &&
      typeof patch.askIn23step === "boolean" &&
      patch.askIn23step !== prevAskIn23step
    );
    const prevAskTimeoutSec = Math.round(
      clampNum(
        currentConfig &&
          currentConfig.preferences &&
          currentConfig.preferences.askIn23stepTimeoutSec,
        15,
        240,
        DEFAULT_PREFERENCES.askIn23stepTimeoutSec
      )
    );
    const nextAskTimeoutPatch =
      patch && patch.askIn23stepTimeoutSec !== undefined
        ? Math.round(
            clampNum(
              patch.askIn23stepTimeoutSec,
              15,
              240,
              DEFAULT_PREFERENCES.askIn23stepTimeoutSec
            )
          )
        : prevAskTimeoutSec;
    const askIn23stepTimeoutChanged = nextAskTimeoutPatch !== prevAskTimeoutSec;
    const prevCommitReady = !!(
      currentConfig &&
      currentConfig.preferences &&
      currentConfig.preferences.commitReady
    );
    const commitReadyChanged = !!(
      patch &&
      typeof patch.commitReady === "boolean" &&
      patch.commitReady !== prevCommitReady
    );
    const prevAutoLaunchCommit = !!(
      currentConfig &&
      currentConfig.preferences &&
      currentConfig.preferences.autoLaunchCommitActions
    );
    const autoLaunchCommitChanged = !!(
      patch &&
      typeof patch.autoLaunchCommitActions === "boolean" &&
      patch.autoLaunchCommitActions !== prevAutoLaunchCommit
    );
    const prevAutoUpdate = !(
      currentConfig &&
      currentConfig.preferences &&
      currentConfig.preferences.autoUpdate === false
    );
    const autoUpdateChanged = !!(
      patch &&
      typeof patch.autoUpdate === "boolean" &&
      patch.autoUpdate !== prevAutoUpdate
    );
    const prevOpenAtLogin = !!(
      currentConfig &&
      currentConfig.preferences &&
      currentConfig.preferences.openAtLogin
    );
    const loginSupported = !!(
      loginItemManager &&
      loginItemState &&
      loginItemState.supported
    );
    const openAtLoginChanged = !!(
      loginSupported &&
      patch &&
      typeof patch.openAtLogin === "boolean" &&
      patch.openAtLogin !== prevOpenAtLogin
    );
    const nextHasLocalProg =
      progressBarChanged || !!currentConfig.hasLocalShowProgressBar;
    const nextHasLocalAsk =
      askIn23stepChanged || !!currentConfig.hasLocalAskIn23step;
    const nextHasLocalCR =
      commitReadyChanged || !!currentConfig.hasLocalCommitReady;
    const nextHasLocalAutoLaunch =
      autoLaunchCommitChanged || !!currentConfig.hasLocalAutoLaunchCommitActions;
    const mergedPrefs = sanitizePreferences({
      ...currentConfig.preferences,
      ...(patch || {}),
    });
    let nextLoginItemAppliedPath = currentConfig.loginItemAppliedPath || "";
    if (!loginSupported) {
      mergedPrefs.openAtLogin = prevOpenAtLogin;
    } else if (openAtLoginChanged) {
      const loginRes = loginItemManager.applySetting(mergedPrefs.openAtLogin);
      loginItemState = loginRes;
      mergedPrefs.openAtLogin = !!loginRes.enabled;
      nextLoginItemAppliedPath =
        loginRes.installIdentity || nextLoginItemAppliedPath;
    }
    currentConfig = saveConfigToDisk({
      ...currentConfig,
      preferences: mergedPrefs,
      hasLocalShowProgressBar: nextHasLocalProg,
      hasLocalAskIn23step: nextHasLocalAsk,
      hasLocalCommitReady: nextHasLocalCR,
      hasLocalAutoLaunchCommitActions: nextHasLocalAutoLaunch,
      loginItemAppliedPath: nextLoginItemAppliedPath,
    });
    if (progressBarChanged) {
      localShowProgressMutatedUntil = Date.now() + 3000;
      lastServerShowProgressBar = mergedPrefs.showProgressBar;
      writeSharedShowProgressBarSafe(mergedPrefs.showProgressBar);
      syncShowProgressBarToServer(mergedPrefs.showProgressBar)
        .then(() => pollSnapshotOnce())
        .catch(() => {});
    }
    if (askIn23stepChanged) {
      localAskIn23stepMutatedUntil = Date.now() + 3000;
      lastServerAskIn23step = mergedPrefs.askIn23step;
      writeSharedAskIn23stepSafe(mergedPrefs.askIn23step);
      syncAskIn23stepToServer(mergedPrefs.askIn23step)
        .then(() => pollSnapshotOnce())
        .catch(() => {});
    }
    if (askIn23stepTimeoutChanged) {
      localAskIn23stepMutatedUntil = Date.now() + 3000;
      writeSharedAskIn23stepTimeoutSecSafe(mergedPrefs.askIn23stepTimeoutSec);
      syncAskIn23stepTimeoutSecToServer(mergedPrefs.askIn23stepTimeoutSec)
        .then(() => pollSnapshotOnce())
        .catch(() => {});
    }
    if (commitReadyChanged) {
      localCommitReadyMutatedUntil = Date.now() + 3000;
      lastServerCommitReady = mergedPrefs.commitReady;
      writeSharedCommitReadySafe(mergedPrefs.commitReady);
      syncCommitReadyToServer(mergedPrefs.commitReady)
        .then(() => pollSnapshotOnce())
        .catch(() => {});
    }
    if (autoLaunchCommitChanged) {
      localAutoLaunchCommitMutatedUntil = Date.now() + 3000;
      lastServerAutoLaunchCommit = mergedPrefs.autoLaunchCommitActions;
      writeSharedAutoLaunchCommitActionsSafe(mergedPrefs.autoLaunchCommitActions);
      syncAutoLaunchCommitActionsToServer(mergedPrefs.autoLaunchCommitActions)
        .then(() => pollSnapshotOnce())
        .catch(() => {});
    }
    if (autoUpdateChanged) {
      writeSharedUpdatePrefsSafe({ autoUpdate: mergedPrefs.autoUpdate });
      if (mergedPrefs.autoUpdate) {
        closeUpdatePromptWindow();
        if (overlayUpdater && overlayUpdater.hasStagedUpdate()) {
          overlayUpdater.notifyIdleStateChanged();
        } else if (overlayUpdater && !isAutoUpdateEnvDisabled()) {
          overlayUpdater.checkForUpdates({ download: true }).catch(() => {});
        }
      } else if (overlayUpdater) {
        overlayUpdater.notifyIdleStateChanged();
      }
    }
    broadcastSettings();
    return buildSettingsSnapshot();
  });

  ipcMain.handle("reset-blink-settings", () => {
    const mergedPrefs = sanitizePreferences({
      ...DEFAULT_PREFERENCES,
      hideOverlay: currentConfig.preferences.hideOverlay,
      openAtLogin: currentConfig.preferences.openAtLogin,
      showLogo: currentConfig.preferences.showLogo,
      showProgressBar: currentConfig.preferences.showProgressBar,
      askIn23step: currentConfig.preferences.askIn23step,
      commitReady: currentConfig.preferences.commitReady,
      autoLaunchCommitActions: currentConfig.preferences.autoLaunchCommitActions,
      enableRemoteLaunches: currentConfig.preferences.enableRemoteLaunches,
      panelWidthPx: currentConfig.preferences.panelWidthPx,
      dockEdge: currentConfig.preferences.dockEdge,
      dockOffsetPct: currentConfig.preferences.dockOffsetPct,
      dockLocked: currentConfig.preferences.dockLocked,
      dockDisplayId: currentConfig.preferences.dockDisplayId,
      notifyPrivate: currentConfig.preferences.notifyPrivate,
      notifyBackground: currentConfig.preferences.notifyBackground,
      notifyPlugins: currentConfig.preferences.notifyPlugins,
      notifySquads: currentConfig.preferences.notifySquads,
      notifyTeams: currentConfig.preferences.notifyTeams,
      autoUpdate: currentConfig.preferences.autoUpdate,
      skippedUpdateVersion: currentConfig.preferences.skippedUpdateVersion,
    });
    currentConfig = saveConfigToDisk({
      ...currentConfig,
      preferences: mergedPrefs,
      hasLocalShowProgressBar: !!currentConfig.hasLocalShowProgressBar,
    });
    broadcastSettings();
    return buildSettingsSnapshot();
  });

  ipcMain.handle("get-update-state", () => ({
    updateStatus: overlayUpdater ? overlayUpdater.getSnapshot() : null,
    skippedUpdateVersion:
      (currentConfig &&
        currentConfig.preferences &&
        currentConfig.preferences.skippedUpdateVersion) ||
      "",
    autoUpdate: isAutoUpdatePrefEnabled(),
    hasCliBinary: !!resolveStep23CliBin(),
  }));

  ipcMain.handle("check-for-updates", async () => {
    return runInteractiveUpdateCheck({ fromSettings: true });
  });

  ipcMain.handle("apply-update", async () => {
    return applyUpdateWithCli();
  });

  ipcMain.handle("install-update-now", async () => {
    if (!overlayUpdater) return { ok: false, applied: false };
    const snap = overlayUpdater.getSnapshot();
    const key =
      (snap && snap.releaseKey) ||
      normalizeReleaseKey(snap && snap.availableVersion, snap && snap.availableCommit);
    clearSkippedUpdateIfMatched(key);
    if (overlayUpdater.hasStagedUpdate()) {
      const applied = await applyUpdateWithCli();
      return { ok: applied, applied };
    }
    const nextSnap = await overlayUpdater.checkForUpdates({
      download: true,
      applyNow: false,
      interactive: true,
    });
    if (nextSnap && nextSnap.state === "ready" && overlayUpdater.hasStagedUpdate()) {
      const applied = await applyUpdateWithCli();
      return { ok: applied, applied, status: nextSnap };
    }
    return {
      ok: nextSnap && nextSnap.state !== "error",
      applied: !!(nextSnap && nextSnap.state === "up_to_date"),
      status: nextSnap,
    };
  });

  ipcMain.handle("defer-update", () => {
    const snap = overlayUpdater ? overlayUpdater.getSnapshot() : null;
    const key =
      (snap && snap.releaseKey) ||
      normalizeReleaseKey(snap && snap.availableVersion, snap && snap.availableCommit);
    if (key) {
      dismissedUpdatePromptKey = key;
    }
    closeUpdatePromptWindow();
    return true;
  });

  ipcMain.handle("skip-update-version", (_ev, rawVersion) => {
    const snap = overlayUpdater ? overlayUpdater.getSnapshot() : null;
    const key =
      normalizeReleaseKey(rawVersion) ||
      (snap && snap.releaseKey) ||
      normalizeReleaseKey(snap && snap.availableVersion, snap && snap.availableCommit);
    if (key && currentConfig) {
      const mergedPrefs = sanitizePreferences({
        ...currentConfig.preferences,
        skippedUpdateVersion: key,
      });
      currentConfig = saveConfigToDisk({
        ...currentConfig,
        preferences: mergedPrefs,
        hasLocalShowProgressBar: !!currentConfig.hasLocalShowProgressBar,
      });
      writeSharedUpdatePrefsSafe({ skippedUpdateVersion: key });
      dismissedUpdatePromptKey = key;
      if (overlayUpdater) {
        overlayUpdater.discardStagedUpdate({ reason: "skipped", skippedVersion: key });
      }
      broadcastSettings();
    }
    closeUpdatePromptWindow();
    return buildSettingsSnapshot();
  });

  ipcMain.handle("clear-skipped-update", async () => {
    if (currentConfig) {
      const mergedPrefs = sanitizePreferences({
        ...currentConfig.preferences,
        skippedUpdateVersion: "",
      });
      currentConfig = saveConfigToDisk({
        ...currentConfig,
        preferences: mergedPrefs,
        hasLocalShowProgressBar: !!currentConfig.hasLocalShowProgressBar,
      });
      writeSharedUpdatePrefsSafe({ skippedUpdateVersion: "" });
      dismissedUpdatePromptKey = "";
      broadcastSettings();
    }
    if (!overlayUpdater) return buildSettingsSnapshot();
    await runInteractiveUpdateCheck({ fromSettings: true });
    return buildSettingsSnapshot();
  });

  ipcMain.handle("copy-upgrade-command", () => {
    const snap = overlayUpdater ? overlayUpdater.getSnapshot() : null;
    const cmd = snap && typeof snap.upgradeCommand === "string" ? snap.upgradeCommand.trim() : "";
    if (!cmd) return false;
    clipboard.writeText(cmd);
    return true;
  });

  ipcMain.handle("restart-local-server", async () => {
    const cliBin = resolveStep23CliBin();
    if (!cliBin) {
      return { ok: false, error: "23step CLI not found — restart `23step serve` manually" };
    }
    const res = await restartLocalServicesViaCli({ cliBin, timeoutMs: 15000 });
    localServerHealthProbedAt = 0;
    await probeLocalServerHealthVersion().catch(() => {});
    pollSnapshotOnce().catch(() => {});
    return {
      ok: !!res.ok,
      error: res.error || "",
      services: res.services || [],
      staleServer: staleLocalServer,
    };
  });

  ipcMain.handle("save-connection", (_ev, incoming) => {
    const newStaticToken =
      incoming && typeof incoming.token === "string" ? incoming.token.trim() : "";
    const nextApiUrl = normalizeBaseUrl(
      incoming && incoming.apiUrl ? incoming.apiUrl : currentConfig.apiUrl,
      "https://api.23step.com"
    );
    const nextAppUrl = incoming && incoming.appUrl ? incoming.appUrl : "";
    let nextToken = newStaticToken || currentConfig.token;
    let nextAuthKind = newStaticToken ? "api_key" : currentConfig.authKind;
    let nextAuthEmail = newStaticToken ? "" : currentConfig.authEmail;
    if (!newStaticToken && nextApiUrl !== currentConfig.apiUrl) {
      if (currentConfig.authKind === "oauth" || !currentConfig.token) {
        const oauthProf = readOAuthProfile(nextApiUrl);
        if (oauthProf && oauthProf.access_token) {
          nextToken = String(oauthProf.access_token).trim();
          nextAuthKind = "oauth";
          nextAuthEmail = String(oauthProf.email || "").trim();
        } else if (currentConfig.authKind === "oauth") {
          nextToken = "";
          nextAuthKind = "none";
          nextAuthEmail = "";
        }
      }
    }
    const merged = {
      apiUrl: nextApiUrl,
      appUrl: nextAppUrl,
      token: nextToken,
      authKind: nextAuthKind,
      authEmail: nextAuthEmail,
      preferences: currentConfig.preferences,
      hasLocalShowProgressBar: !!currentConfig.hasLocalShowProgressBar,
      loginItemAppliedPath: currentConfig.loginItemAppliedPath || "",
    };
    currentConfig = saveConfigToDisk(merged);
    lastServerShowProgressBar = null;
    cachedFallbackQuota = null;
    fallbackQuotaFetchedAt = 0;
    localServerHealthProbedAt = 0;
    updateLocalServerVersion("");
    backoffMs = 1500;
    startLiveStream();
    triggerBackgroundReconcileOnce();
    broadcastSettings();
    broadcastConnectionState();
    if (overlayUpdater && (!currentConfig || currentConfig.preferences.autoUpdate !== false)) {
      overlayUpdater.checkForUpdates({ download: true }).catch(() => {});
    }
    return buildSettingsSnapshot();
  });

  ipcMain.handle("oauth-login", async (_ev, incoming) => {
    const targetApi = normalizeBaseUrl(
      incoming && incoming.apiUrl ? incoming.apiUrl : currentConfig.apiUrl,
      "https://api.23step.com"
    );
    const targetApp = normalizeBaseUrl(
      incoming && incoming.appUrl ? incoming.appUrl : currentConfig.appUrl,
      defaultAppUrlForApi(targetApi)
    );
    try {
      const saved = await startBrowserOAuthLogin({
        apiUrl: targetApi,
        appUrl: targetApp,
        openExternal: async (url) => {
          const safe = isAllowedExternalUrl(url, targetApp);
          if (!safe) throw new Error("unsafe authorization URL");
          await shell.openExternal(safe);
        },
      });
      currentConfig = saveConfigToDisk({
        apiUrl: targetApi,
        appUrl: targetApp,
        token: saved.access_token,
        authKind: "oauth",
        authEmail: saved.email || "",
        preferences: currentConfig.preferences,
        hasLocalShowProgressBar: !!currentConfig.hasLocalShowProgressBar,
        loginItemAppliedPath: currentConfig.loginItemAppliedPath || "",
      });
      lastServerShowProgressBar = null;
      cachedFallbackQuota = null;
      fallbackQuotaFetchedAt = 0;
      backoffMs = 1500;
      startLiveStream();
      triggerBackgroundReconcileOnce();
      broadcastSettings();
      broadcastConnectionState();
      return buildSettingsSnapshot();
    } catch (err) {
      return {
        ...buildSettingsSnapshot(),
        error: err && err.message ? err.message : String(err),
      };
    }
  });

  ipcMain.handle("open-settings-window", (_ev, tab) => {
    openSettingsWindow(tab);
    return true;
  });

  ipcMain.handle("open-login-items-settings", () => openMacLoginItemsSettings());

  ipcMain.handle("preview-effect", (_ev, kind) => {
    if (
      mainWindow &&
      !mainWindow.isDestroyed() &&
      !currentConfig.preferences.hideOverlay
    ) {
      mainWindow.webContents.send("preview-effect", String(kind || "start"));
    }
    return true;
  });

  const blurOverlayForExternalSwitch = () => {
    if (IS_MAC && mainWindow && !mainWindow.isDestroyed()) {
      try {
        mainWindow.blur();
      } catch (_e) {}
    }
  };

  ipcMain.handle("open-external", async (_ev, rawUrl) => {
    const base =
      (currentConfig && currentConfig.appUrl) || "https://app.23step.com";
    const safeUrl = isAllowedExternalUrl(rawUrl, base);
    if (!safeUrl) return false;
    await openUrlWithMacSpaceSwitch(safeUrl, {
      openExternal: (u, o) => shell.openExternal(u, o),
      beforeOpen: blurOverlayForExternalSwitch,
    });
    return true;
  });

  ipcMain.handle("open-harness", async (_ev, target) => {
    const src = target && typeof target === "object" ? target : {};
    const cli = resolveDesktopHarnessCli(src);
    if (src.mode === "copy") {
      if (!cli) return { ok: false };
      try {
        clipboard.writeText(cli);
        return { ok: true, method: "copied", command: cli };
      } catch (_e) {
        return { ok: false };
      }
    }
    const candidates = buildDesktopHarnessCandidates(src);
    for (const cand of candidates) {
      const safe = isAllowedHarnessUrl(cand);
      if (!safe) continue;
      try {
        await openUrlWithMacSpaceSwitch(safe, {
          openExternal: (u, o) => shell.openExternal(u, o),
          beforeOpen: blurOverlayForExternalSwitch,
        });
        return { ok: true, method: "uri", url: safe };
      } catch (_e) {}
    }
    if (cli) {
      try {
        clipboard.writeText(cli);
        return { ok: true, method: "copied", command: cli };
      } catch (_e) {}
    }
    return { ok: false };
  });

  ipcMain.handle("complete-live-session", async (_ev, payload) => {
    const src = payload && typeof payload === "object" ? payload : {};
    const sessionID = typeof src.session_id === "string" ? src.session_id.trim().slice(0, 128) : "";
    const runIDs = Array.isArray(src.run_ids)
      ? src.run_ids
          .map((x) => (typeof x === "string" ? x.trim() : ""))
          .filter(Boolean)
          .slice(0, 100)
      : [];
    if (!sessionID && runIDs.length === 0) {
      return { ok: false, status: 400, error: "session_id or run_ids is required" };
    }
    const res = await postApiJson("/app/live/sessions/complete", {
      session_id: sessionID,
      run_ids: runIDs,
    });
    if (res.ok) {
      pollSnapshotOnce().catch(() => {});
    }
    return res;
  });

  ipcMain.handle("set-live-session-background", async (_ev, payload) => {
    const src = payload && typeof payload === "object" ? payload : {};
    const sessionID = typeof src.session_id === "string" ? src.session_id.trim().slice(0, 128) : "";
    const runIDs = Array.isArray(src.run_ids)
      ? src.run_ids
          .map((x) => (typeof x === "string" ? x.trim() : ""))
          .filter(Boolean)
          .slice(0, 100)
      : [];
    if (!sessionID && runIDs.length === 0) {
      return { ok: false, status: 400, error: "session_id or run_ids is required" };
    }
    const background = src.background !== false;
    const res = await postApiJson("/app/live/sessions/background", {
      session_id: sessionID,
      run_ids: runIDs,
      background,
    });
    if (res.ok) {
      pollSnapshotOnce().catch(() => {});
    }
    return res;
  });

  ipcMain.handle("resolve-watchtower-alert", async (_ev, payload) => {
    const validated = validateWatchtowerResolvePayload(payload);
    if (!validated.ok) {
      return { ok: false, status: 400, error: validated.error };
    }
    const res = await postApiJson(
      `/api/watchtower/alerts/${encodeURIComponent(validated.id)}/resolve`,
      { decision: validated.decision }
    );
    if (res.ok) {
      pollSnapshotOnce().catch(() => {});
    }
    return res;
  });

  ipcMain.handle("answer-user-question", async (_ev, payload) => {
    const validated = validateUserQuestionAnswerPayload(payload);
    if (!validated.ok) {
      return { ok: false, status: 400, error: validated.error };
    }
    const res = await postApiJson(
      `/api/questions/${encodeURIComponent(validated.id)}/answer`,
      { answers: validated.answers, cancel: validated.cancel }
    );
    if (res.ok) {
      pollSnapshotOnce().catch(() => {});
    }
    return res;
  });

  ipcMain.handle("quick-launch-commit-action", async (_ev, payload) => {
    if (!payload || typeof payload !== "object") {
      return { ok: false, status: 400, error: "invalid payload" };
    }
    const preset = String(payload.preset || "").trim();
    if (!["push_commit", "create_pr", "push_and_merge"].includes(preset)) {
      return { ok: false, status: 400, error: "invalid commit action preset" };
    }
    const sid = String(payload.session_id || "").trim();
    const rid = String(payload.run_id || "").trim();
    if (!sid && !rid) {
      return { ok: false, status: 400, error: "session_id or run_id is required" };
    }
    const body = {
      preset,
      branch: String(payload.branch || "").trim(),
      hostname: String(payload.hostname || "").trim(),
      harness: String(payload.harness || "").trim(),
      workspace: String(payload.workspace || "").trim(),
      auto_resolve_target: true,
    };
    if (sid && !sid.startsWith("run:")) {
      body.context_sessions = [sid];
    } else if (rid) {
      body.context_runs = [rid];
    }
    const extraHeaders = {};
    if (lastLocalLaunchCSRF && currentConfig && isLoopbackApiUrl(currentConfig.apiUrl)) {
      extraHeaders["X-Step23-CSRF"] = lastLocalLaunchCSRF;
    }
    const res = await postApiJson("/app/launch", body, 12000, true, extraHeaders);
    if (res.ok) {
      pollSnapshotOnce().catch(() => {});
    }
    return res;
  });

  ipcMain.handle("quick-launch-followup", async (_ev, payload) => {
    if (!payload || typeof payload !== "object") {
      return { ok: false, status: 400, error: "invalid payload" };
    }
    const prompt = String(payload.prompt || "").trim();
    if (!prompt) {
      return { ok: false, status: 400, error: "follow-up prompt is required" };
    }
    if (prompt.length > 32768) {
      return { ok: false, status: 400, error: "follow-up prompt is too long" };
    }
    const sid = String(payload.session_id || "").trim();
    const rid = String(payload.run_id || "").trim();
    if (!sid && !rid) {
      return { ok: false, status: 400, error: "session_id or run_id is required" };
    }
    const body = {
      prompt,
      hostname: String(payload.hostname || "").trim(),
      harness: String(payload.harness || "").trim(),
      workspace: String(payload.workspace || "").trim(),
      auto_resolve_target: true,
      prefer_sidecar: payload.prefer_sidecar === true,
    };
    if (sid && !sid.startsWith("run:")) {
      body.context_sessions = [sid];
    } else if (rid) {
      body.context_runs = [rid];
    }
    const extraHeaders = {};
    if (lastLocalLaunchCSRF && currentConfig && isLoopbackApiUrl(currentConfig.apiUrl)) {
      extraHeaders["X-Step23-CSRF"] = lastLocalLaunchCSRF;
    }
    const res = await postApiJson("/app/launch", body, 12000, true, extraHeaders);
    if (res.ok) {
      pollSnapshotOnce().catch(() => {});
      if (
        !body.prefer_sidecar &&
        currentConfig &&
        currentConfig.preferences &&
        currentConfig.preferences.enableRemoteLaunches === true
      ) {
        triggerBackgroundReconcileOnce();
      }
    }
    return res;
  });

  ipcMain.on("set-interactive", (_ev, interactive) => {
    if (!mainWindow || mainWindow.isDestroyed()) return;
    if (IS_MAC) {
      if (interactive) {
        mainWindow.setIgnoreMouseEvents(false);
      } else {
        mainWindow.setIgnoreMouseEvents(true, { forward: true });
      }
    }
  });

  ipcMain.on("set-focusable", (_ev, focusable) => {
    if (!mainWindow || mainWindow.isDestroyed()) return;
    const next = !!focusable;
    if (next === overlayTempFocusable) return;
    overlayTempFocusable = next;
    try {
      mainWindow.setFocusable(next);
      if (next) {
        mainWindow.focus();
      }
    } catch (_e) {}
  });

  ipcMain.on("set-layout-state", (_ev, layout) => {
    if (!layout || typeof layout !== "object") return;
    const prevResizing = !!currentLayout.resizing;
    const prevDragging = !!currentLayout.dragging;
    currentLayout = {
      expanded: !!layout.expanded,
      popover: !!layout.popover,
      flash: !!layout.flash,
      resizing: !!layout.resizing,
      dragging: !!layout.dragging,
    };
    if (
      IS_LINUX ||
      prevResizing !== currentLayout.resizing ||
      prevDragging !== currentLayout.dragging
    ) {
      updateWindowGeometry();
    }
    if (overlayUpdater) {
      overlayUpdater.notifyIdleStateChanged();
    }
  });

  tray = new Tray(createTrayImage());
  createOverlayWindow();
  rebuildTrayMenu();
  if (overlayUpdater) {
    overlayUpdater.startBackgroundLoop();
  }
  startBackgroundReconciler();

  const onDisplayChanged = () => {
    updateWindowGeometry();
    broadcastConnectionState();
    if (settingsWindow && !settingsWindow.isDestroyed()) {
      settingsWindow.webContents.send("settings-updated", buildSettingsSnapshot());
    }
  };
  screen.on("display-metrics-changed", onDisplayChanged);
  screen.on("display-added", onDisplayChanged);
  screen.on("display-removed", onDisplayChanged);
});

const RECONCILE_ACTIVE_MS = 20000;
const RECONCILE_MAX_IDLE_MS = 120000;
let reconcileNextTimer = null;
let reconcileChildProc = null;
let reconcileRunning = false;
let reconcileCurrentDelayMs = RECONCILE_ACTIVE_MS;
let reconcileActiveAgents = false;
let reconcileScheduledAtMs = 0;

function resolveStep23CliBin() {
  const home = os.homedir();
  const ext = process.platform === "win32" ? ".exe" : "";
  const candidates = [
    (process.env.STEP23_BIN || "").trim(),
    home ? path.join(home, ".local", "bin", "23step" + ext) : "",
    home ? path.join(home, ".cache", "23step", "bin", "23step" + ext) : "",
    "/usr/local/bin/23step",
    "/opt/homebrew/bin/23step",
    path.resolve(__dirname, "..", "web-app", "bin", "23step" + ext),
  ];
  for (const cand of candidates) {
    if (!cand) continue;
    try {
      const st = fs.statSync(cand);
      if (st.isFile()) return cand;
    } catch (_e) {}
  }
  return "";
}

function triggerBackgroundReconcileOnce() {
  if (
    reconcileChildProc ||
    String(process.env.STEP23_DISABLE_RECONCILER || "").trim() === "1" ||
    !currentConfig ||
    !currentConfig.token ||
    !currentConfig.apiUrl
  ) {
    return;
  }
  const bin = resolveStep23CliBin();
  if (!bin) return;
  try {
    const childEnv = {
      ...process.env,
    };
    if (
      currentConfig.authKind !== "oauth" &&
      currentConfig.token &&
      !currentConfig.token.startsWith("sto_")
    ) {
      childEnv.STEP23_TOKEN = currentConfig.token;
    } else {
      delete childEnv.STEP23_TOKEN;
    }
    delete childEnv.ELECTRON_RUN_AS_NODE;
    const launchesEnabled = !!(
      currentConfig.preferences &&
      currentConfig.preferences.enableRemoteLaunches === true
    );
    const reconcileArgs = [
      "reconcile",
      "--api",
      currentConfig.apiUrl,
      launchesEnabled ? "--enable-launches" : "--no-launches",
    ];
    const proc = spawn(bin, reconcileArgs, {
      env: childEnv,
      stdio: "ignore",
      windowsHide: true,
    });
    reconcileChildProc = proc;
    const clearProc = () => {
      if (reconcileChildProc === proc) {
        reconcileChildProc = null;
      }
    };
    proc.on("error", clearProc);
    proc.on("close", clearProc);
  } catch (_e) {
    reconcileChildProc = null;
  }
}

function scheduleNextBackgroundReconcile(delayMs) {
  if (!reconcileRunning) return;
  if (reconcileNextTimer) {
    clearTimeout(reconcileNextTimer);
    reconcileNextTimer = null;
  }
  const waitMs = Math.max(2500, Math.min(delayMs, RECONCILE_MAX_IDLE_MS));
  reconcileScheduledAtMs = Date.now() + waitMs;
  reconcileNextTimer = setTimeout(() => {
    reconcileNextTimer = null;
    reconcileScheduledAtMs = 0;
    if (!reconcileRunning) return;
    triggerBackgroundReconcileOnce();
    if (runningCount > 0) {
      reconcileCurrentDelayMs = RECONCILE_ACTIVE_MS;
    } else {
      reconcileCurrentDelayMs = Math.min(
        reconcileCurrentDelayMs * 2,
        RECONCILE_MAX_IDLE_MS
      );
    }
    scheduleNextBackgroundReconcile(reconcileCurrentDelayMs);
  }, waitMs);
  if (reconcileNextTimer.unref) reconcileNextTimer.unref();
}

function notifyReconcilerActivity(nowRunningCount, reason) {
  const isNowActive = nowRunningCount > 0;
  const becameActive = isNowActive && !reconcileActiveAgents;
  const lifecycleTransition =
    reason === "run_started" || reason === "run_completed";
  reconcileActiveAgents = isNowActive;
  if (!reconcileRunning) return;
  if (isNowActive || lifecycleTransition) {
    reconcileCurrentDelayMs = RECONCILE_ACTIVE_MS;
    if (
      (becameActive || lifecycleTransition) &&
      reconcileScheduledAtMs > Date.now() + RECONCILE_ACTIVE_MS
    ) {
      scheduleNextBackgroundReconcile(RECONCILE_ACTIVE_MS);
    }
  }
}

function startBackgroundReconciler() {
  stopBackgroundReconciler();
  if (String(process.env.STEP23_DISABLE_RECONCILER || "").trim() === "1") {
    return;
  }
  reconcileRunning = true;
  reconcileCurrentDelayMs = RECONCILE_ACTIVE_MS;
  scheduleNextBackgroundReconcile(2500);
}

function stopBackgroundReconciler() {
  reconcileRunning = false;
  reconcileScheduledAtMs = 0;
  if (reconcileNextTimer) {
    clearTimeout(reconcileNextTimer);
    reconcileNextTimer = null;
  }
  if (reconcileChildProc) {
    try {
      reconcileChildProc.kill("SIGTERM");
    } catch (_e) {}
    reconcileChildProc = null;
  }
}

app.on("window-all-closed", (e) => {
  e.preventDefault();
});

app.on("before-quit", () => {
  stopBackgroundReconciler();
  if (overlayUpdater) {
    overlayUpdater.stopBackgroundLoop();
    if (
      overlayUpdater.hasStagedUpdate() &&
      (!currentConfig || currentConfig.preferences.autoUpdate !== false)
    ) {
      try {
        overlayUpdater.applyStagedUpdate({ relaunch: false });
      } catch (_e) {}
    }
  }
  stopLiveStream();
});
