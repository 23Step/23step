"use strict";

/**
 * Cross-platform "Reopen after restart" (launch at OS login) manager for 23step Overlay.
 *
 * - macOS: Electron app.setLoginItemSettings / getLoginItemSettings (SMAppService on macOS 13+).
 * - Linux: Freedesktop XDG autostart entry at $XDG_CONFIG_HOME/autostart/23step-overlay.desktop
 *          (default ~/.config/autostart/23step-overlay.desktop), since Electron's login item API
 *          is a no-op on Linux.
 * - Windows: Electron app.setLoginItemSettings / getLoginItemSettings with --opened-at-login.
 *
 * Safety guards: never modifies OS login items when running unpackaged from source, when launched
 * with an isolated --user-data-dir profile (e.g. E2E runs), or when STEP23_NO_LOGIN_ITEM=1 is set.
 */

const crypto = require("crypto");
const fs = require("fs");
const os = require("os");
const path = require("path");

const OPENED_AT_LOGIN_FLAG = "--opened-at-login";
const LINUX_AUTOSTART_FILENAME = "23step-overlay.desktop";
const MAC_LOGIN_ITEMS_SETTINGS_URL =
  "x-apple.systempreferences:com.apple.LoginItems-Settings.extension";

function isTruthyEnv(raw) {
  return ["1", "true", "yes", "on"].includes(String(raw || "").trim().toLowerCase());
}

function hasControlChars(raw) {
  return /[\u0000-\u001f\u007f]/.test(String(raw || ""));
}

function normalizeMacStatus(raw) {
  const s = String(raw || "").trim().toLowerCase();
  if (
    s === "enabled" ||
    s === "not-registered" ||
    s === "requires-approval" ||
    s === "not-found"
  ) {
    return s;
  }
  return "";
}

/**
 * Returns true only for genuinely packaged 23step Overlay installs (intentionally ignoring
 * STEP23_OVERLAY_FORCE_UPDATER so updater test harnesses never mutate host login items).
 */
function detectPackagedOverlayForLogin({
  isPackaged = false,
  appDir = "",
  execPath = "",
  platform = process.platform,
  fsApi = fs,
} = {}) {
  if (isPackaged) return true;
  try {
    if (appDir && fsApi.existsSync(path.join(appDir, "build-info.json"))) {
      return true;
    }
  } catch (_e) {}
  if (platform === "darwin" && execPath) {
    const macBundle = path.resolve(execPath, "../../..");
    const normExec = String(execPath).replace(/\\/g, "/");
    try {
      if (
        macBundle.endsWith(".app") &&
        !normExec.includes("/node_modules/electron/") &&
        fsApi.existsSync(macBundle)
      ) {
        return true;
      }
    } catch (_e) {}
  }
  return false;
}

function escapeDesktopString(raw) {
  const s = String(raw || "");
  if (hasControlChars(s)) {
    throw new Error("Desktop entry value contains control characters");
  }
  return s.replace(/\\/g, "\\\\");
}

/**
 * Escapes and quotes a single Exec argument according to the Freedesktop Desktop Entry
 * Specification (field-code escaping, Exec quoting, then string-value backslash escaping).
 */
function quoteDesktopExecArg(raw) {
  const s = String(raw || "");
  if (hasControlChars(s)) {
    throw new Error("Desktop entry Exec argument contains control characters");
  }
  const pctEscaped = s.replace(/%/g, "%%");
  const needsQuote =
    pctEscaped.length === 0 || /[\s"'\\><~|&;$*?()#`]/.test(pctEscaped);
  const execToken = needsQuote
    ? `"${pctEscaped.replace(/([\\"`$])/g, "\\$1")}"`
    : pctEscaped;
  return escapeDesktopString(execToken);
}

function resolveLinuxAutostartDir({ env = process.env, homedir = os.homedir() } = {}) {
  const xdg = String((env && env.XDG_CONFIG_HOME) || "").trim();
  // Per XDG Base Directory Specification, relative XDG_CONFIG_HOME values must be ignored.
  if (xdg && xdg.startsWith("/") && !hasControlChars(xdg)) {
    return path.posix.join(xdg, "autostart");
  }
  const home = String(homedir || "").trim();
  if (home && home.startsWith("/") && !hasControlChars(home)) {
    return path.posix.join(home, ".config", "autostart");
  }
  return "";
}

function resolveLinuxAutostartPath(opts = {}) {
  const dir = resolveLinuxAutostartDir(opts);
  return dir ? path.posix.join(dir, LINUX_AUTOSTART_FILENAME) : "";
}

function sameRealFile(candPath, targetPath, fsApi = fs) {
  if (!candPath || !targetPath) return false;
  try {
    const a = fsApi.realpathSync(candPath);
    const b = fsApi.realpathSync(targetPath);
    return !!a && a === b;
  } catch (_e) {
    return false;
  }
}

function resolveLinuxAutostartExecPath({
  execPath = process.execPath,
  env = process.env,
  homedir = os.homedir(),
  fsApi = fs,
} = {}) {
  const appImage = String((env && env.APPIMAGE) || "").trim();
  if (appImage && appImage.startsWith("/") && !hasControlChars(appImage)) {
    try {
      if (fsApi.statSync(appImage).isFile()) {
        return appImage;
      }
    } catch (_e) {}
  }

  const cleanExec = String(execPath || "").trim();
  if (!cleanExec || !cleanExec.startsWith("/") || hasControlChars(cleanExec)) {
    return "";
  }

  const home = String(homedir || "").trim();
  const preferredLinks = [
    "/usr/bin/23step-overlay",
    home && home.startsWith("/") && !hasControlChars(home)
      ? path.posix.join(home, ".local", "bin", "23step-overlay")
      : "",
  ];
  for (const linkPath of preferredLinks) {
    if (!linkPath) continue;
    if (linkPath === cleanExec) return linkPath;
    if (sameRealFile(linkPath, cleanExec, fsApi)) {
      return linkPath;
    }
  }
  return cleanExec;
}

function resolveLinuxAutostartIcon(execPath, fsApi = fs) {
  try {
    if (fsApi.existsSync("/usr/share/icons/hicolor/512x512/apps/23step-overlay.png")) {
      return "23step-overlay";
    }
  } catch (_e) {}

  const candidates = [];
  const cleanExec = String(execPath || "").trim();
  if (cleanExec) {
    candidates.push(path.posix.join(path.posix.dirname(cleanExec), "icon.png"));
    try {
      const real = fsApi.realpathSync(cleanExec);
      if (real && real !== cleanExec) {
        candidates.push(path.posix.join(path.posix.dirname(real), "icon.png"));
      }
    } catch (_e) {}
  }
  for (const iconPath of candidates) {
    if (!iconPath || hasControlChars(iconPath)) continue;
    try {
      if (fsApi.existsSync(iconPath)) {
        return iconPath;
      }
    } catch (_e) {}
  }
  return "23step-overlay";
}

function buildLinuxExecLine(execPath, args = [OPENED_AT_LOGIN_FLAG]) {
  const tokens = [quoteDesktopExecArg(execPath)];
  if (Array.isArray(args)) {
    for (const arg of args) {
      const s = String(arg || "");
      if (s) tokens.push(quoteDesktopExecArg(s));
    }
  }
  return tokens.join(" ");
}

function renderLinuxAutostartDesktopEntry({
  execPath,
  icon = "23step-overlay",
  args = [OPENED_AT_LOGIN_FLAG],
}) {
  const cleanExec = String(execPath || "").trim();
  if (!cleanExec || !cleanExec.startsWith("/") || hasControlChars(cleanExec)) {
    throw new Error("Invalid Linux executable path for autostart entry");
  }
  const cleanIcon = String(icon || "23step-overlay").trim() || "23step-overlay";
  const execLine = buildLinuxExecLine(cleanExec, args);
  return [
    "[Desktop Entry]",
    "Type=Application",
    "Version=1.0",
    "Name=23step Overlay",
    "Comment=Floating desktop HUD for live 23step cloud and local AI coding agents",
    `TryExec=${escapeDesktopString(cleanExec)}`,
    `Exec=${execLine}`,
    `Icon=${escapeDesktopString(cleanIcon)}`,
    "Terminal=false",
    "Categories=Development;Utility;",
    "StartupWMClass=23step Overlay",
    "X-GNOME-Autostart-enabled=true",
    "",
  ].join("\n");
}

function parseLinuxAutostartDesktopEntry(rawContent) {
  const lines = String(rawContent || "").split(/\r?\n/);
  let inDesktopEntry = false;
  let execLine = "";
  let hidden = false;
  let gnomeEnabled = true;
  let mateEnabled = true;

  for (const rawLine of lines) {
    const line = rawLine.trim();
    if (!line || line.startsWith("#")) continue;
    if (line.startsWith("[") && line.endsWith("]")) {
      inDesktopEntry = line === "[Desktop Entry]";
      continue;
    }
    if (!inDesktopEntry) continue;
    const eq = line.indexOf("=");
    if (eq <= 0) continue;
    const key = line.slice(0, eq).trim();
    const val = line.slice(eq + 1).trim();
    if (key === "Exec") {
      execLine = val;
    } else if (key === "Hidden") {
      hidden = val.toLowerCase() === "true";
    } else if (key === "X-GNOME-Autostart-enabled") {
      gnomeEnabled = val.toLowerCase() !== "false";
    } else if (key === "X-MATE-Autostart-enabled") {
      mateEnabled = val.toLowerCase() !== "false";
    }
  }

  const disabledInFile = hidden || !gnomeEnabled || !mateEnabled;
  const enabled = !disabledInFile && execLine.length > 0;
  return {
    exists: true,
    enabled,
    disabledInFile,
    execLine,
  };
}

function resolveInstallIdentity({
  platform = process.platform,
  execPath = process.execPath,
  env = process.env,
  homedir = os.homedir(),
  fsApi = fs,
} = {}) {
  const cleanExec = String(execPath || "").trim();
  if (platform === "darwin") {
    if (!cleanExec) return "";
    const macBundle = path.resolve(cleanExec, "../../..");
    return macBundle.endsWith(".app") ? macBundle : path.resolve(cleanExec);
  }
  if (platform === "linux") {
    return resolveLinuxAutostartExecPath({ execPath: cleanExec, env, homedir, fsApi });
  }
  if (platform === "win32") {
    return cleanExec ? path.resolve(cleanExec) : "";
  }
  return "";
}

function createLoginItemManager({
  platform = process.platform,
  isPackaged = false,
  appDir = "",
  execPath = process.execPath,
  hasUserDataDir = false,
  env = process.env,
  homedir = os.homedir(),
  appApi = null,
  fsApi = fs,
} = {}) {
  const autostartPath =
    platform === "linux" ? resolveLinuxAutostartPath({ env, homedir }) : "";
  const installIdentity = resolveInstallIdentity({
    platform,
    execPath,
    env,
    homedir,
    fsApi,
  });
  const canOpenSystemSettings = platform === "darwin";

  function getSupport() {
    if (isTruthyEnv(env && env.STEP23_NO_LOGIN_ITEM)) {
      return {
        supported: false,
        reason: "env_disabled",
        platform,
        installIdentity,
        autostartPath,
        canOpenSystemSettings,
      };
    }
    if (hasUserDataDir) {
      return {
        supported: false,
        reason: "custom_user_data",
        platform,
        installIdentity,
        autostartPath,
        canOpenSystemSettings,
      };
    }
    if (!detectPackagedOverlayForLogin({ isPackaged, appDir, execPath, platform, fsApi })) {
      return {
        supported: false,
        reason: "unpackaged",
        platform,
        installIdentity,
        autostartPath,
        canOpenSystemSettings,
      };
    }
    if (platform === "darwin" || platform === "win32") {
      if (
        !appApi ||
        typeof appApi.getLoginItemSettings !== "function" ||
        typeof appApi.setLoginItemSettings !== "function"
      ) {
        return {
          supported: false,
          reason: "unsupported_platform",
          platform,
          installIdentity,
          autostartPath,
          canOpenSystemSettings,
        };
      }
      if (platform === "win32" && !installIdentity) {
        return {
          supported: false,
          reason: "missing_exec_path",
          platform,
          installIdentity,
          autostartPath,
          canOpenSystemSettings,
        };
      }
      return {
        supported: true,
        reason: "",
        platform,
        installIdentity,
        autostartPath,
        canOpenSystemSettings,
      };
    }
    if (platform === "linux") {
      if (!autostartPath || !installIdentity) {
        return {
          supported: false,
          reason: "missing_exec_path",
          platform,
          installIdentity,
          autostartPath,
          canOpenSystemSettings,
        };
      }
      return {
        supported: true,
        reason: "",
        platform,
        installIdentity,
        autostartPath,
        canOpenSystemSettings,
      };
    }
    return {
      supported: false,
      reason: "unsupported_platform",
      platform,
      installIdentity,
      autostartPath,
      canOpenSystemSettings,
    };
  }

  function makeState(base, overrides = {}) {
    return {
      supported: base.supported,
      reason: base.reason,
      platform: base.platform,
      enabled: false,
      status: base.supported ? "not-registered" : "unsupported",
      installIdentity: base.installIdentity,
      autostartPath: base.autostartPath,
      canOpenSystemSettings: base.canOpenSystemSettings,
      error: "",
      ...overrides,
    };
  }

  function readState() {
    const sup = getSupport();
    if (!sup.supported) {
      return makeState(sup);
    }

    if (platform === "darwin") {
      try {
        const raw = appApi.getLoginItemSettings() || {};
        const status =
          normalizeMacStatus(raw.status) ||
          (raw.openAtLogin ? "enabled" : "not-registered");
        const enabled = status === "enabled" || status === "requires-approval" || !!raw.openAtLogin;
        return makeState(sup, {
          enabled,
          status,
          wasOpenedAtLogin: !!raw.wasOpenedAtLogin,
        });
      } catch (err) {
        return makeState(sup, {
          enabled: false,
          status: "error",
          error: (err && err.message) || "Failed to read macOS login item status",
        });
      }
    }

    if (platform === "win32") {
      try {
        const raw =
          appApi.getLoginItemSettings({
            path: installIdentity,
            args: [OPENED_AT_LOGIN_FLAG],
          }) || {};
        const enabled = !!raw.openAtLogin;
        return makeState(sup, {
          enabled,
          status: enabled ? "enabled" : "not-registered",
        });
      } catch (err) {
        return makeState(sup, {
          enabled: false,
          status: "error",
          error: (err && err.message) || "Failed to read Windows login item status",
        });
      }
    }

    if (platform === "linux") {
      try {
        if (!fsApi.existsSync(autostartPath)) {
          return makeState(sup, {
            enabled: false,
            status: "not-registered",
            exists: false,
            disabledInFile: false,
            needsExecRefresh: false,
          });
        }
        const raw = fsApi.readFileSync(autostartPath, "utf8");
        const parsed = parseLinuxAutostartDesktopEntry(raw);
        const expectedExec = buildLinuxExecLine(installIdentity, [OPENED_AT_LOGIN_FLAG]);
        return makeState(sup, {
          enabled: parsed.enabled,
          status: parsed.enabled ? "enabled" : "not-registered",
          exists: true,
          disabledInFile: parsed.disabledInFile,
          execLine: parsed.execLine,
          needsExecRefresh: parsed.enabled && parsed.execLine !== expectedExec,
        });
      } catch (err) {
        return makeState(sup, {
          enabled: false,
          status: "error",
          error: (err && err.message) || "Failed to read Linux autostart entry",
        });
      }
    }

    return makeState(sup);
  }

  function applySetting(desiredEnabled) {
    const want = !!desiredEnabled;
    const sup = getSupport();
    if (!sup.supported) {
      return makeState(sup);
    }

    if (platform === "darwin") {
      try {
        appApi.setLoginItemSettings({ openAtLogin: want });
      } catch (err) {
        const current = readState();
        return {
          ...current,
          error: (err && err.message) || "Failed to update macOS login item",
        };
      }
      const after = readState();
      if (after.error) return after;
      if (want && !after.enabled) {
        return {
          ...after,
          error:
            after.status === "not-found"
              ? "macOS could not register this app bundle as a login item. Move 23step Overlay to Applications and try again."
              : "macOS declined login item registration. Enable 23step Overlay in System Settings → General → Login Items.",
        };
      }
      return after;
    }

    if (platform === "win32") {
      try {
        appApi.setLoginItemSettings({
          openAtLogin: want,
          path: installIdentity,
          args: [OPENED_AT_LOGIN_FLAG],
        });
      } catch (err) {
        const current = readState();
        return {
          ...current,
          error: (err && err.message) || "Failed to update Windows startup item",
        };
      }
      const after = readState();
      if (after.error) return after;
      if (want && !after.enabled) {
        return {
          ...after,
          error: "Windows declined startup registration. Check Startup Apps in Settings.",
        };
      }
      return after;
    }

    if (platform === "linux") {
      try {
        if (!want) {
          fsApi.rmSync(autostartPath, { force: true });
          return makeState(sup, {
            enabled: false,
            status: "not-registered",
            exists: false,
            disabledInFile: false,
            needsExecRefresh: false,
          });
        }
        const dir = path.posix.dirname(autostartPath);
        fsApi.mkdirSync(dir, { recursive: true });
        const icon = resolveLinuxAutostartIcon(installIdentity, fsApi);
        const content = renderLinuxAutostartDesktopEntry({
          execPath: installIdentity,
          icon,
          args: [OPENED_AT_LOGIN_FLAG],
        });
        const tmpName = `.23step-overlay-${process.pid}-${crypto.randomBytes(4).toString("hex")}.desktop.tmp`;
        const tmpPath = path.posix.join(dir, tmpName);
        try {
          fsApi.writeFileSync(tmpPath, content, { mode: 0o644 });
          fsApi.renameSync(tmpPath, autostartPath);
        } catch (writeErr) {
          try {
            fsApi.rmSync(tmpPath, { force: true });
          } catch (_rmErr) {}
          throw writeErr;
        }
        return makeState(sup, {
          enabled: true,
          status: "enabled",
          exists: true,
          disabledInFile: false,
          execLine: buildLinuxExecLine(installIdentity, [OPENED_AT_LOGIN_FLAG]),
          needsExecRefresh: false,
        });
      } catch (err) {
        const current = readState();
        return {
          ...current,
          error: (err && err.message) || "Failed to update Linux autostart entry",
        };
      }
    }

    return makeState(sup);
  }

  function wasOpenedAtLogin(argv = process.argv) {
    if (Array.isArray(argv) && argv.includes(OPENED_AT_LOGIN_FLAG)) {
      return true;
    }
    const sup = getSupport();
    if (platform === "darwin" && sup.supported) {
      try {
        return !!(appApi.getLoginItemSettings() || {}).wasOpenedAtLogin;
      } catch (_e) {
        return false;
      }
    }
    return false;
  }

  /**
   * Synchronizes the stored preference with the OS login item on app launch without
   * overriding changes the user explicitly made in macOS System Settings or Linux
   * Startup Applications, while still re-registering if the app moved or restarted
   * directly after a self-update (--relaunching).
   */
  function reconcileOnStartup({
    hasExplicitPref = false,
    desiredOpenAtLogin = true,
    appliedPath = "",
    relaunching = false,
  } = {}) {
    const want = !!desiredOpenAtLogin;
    const prevApplied = String(appliedPath || "").trim();
    const sup = getSupport();
    if (!sup.supported) {
      return {
        state: makeState(sup),
        openAtLogin: want,
        loginItemAppliedPath: prevApplied,
        shouldSaveConfig: false,
      };
    }

    const current = readState();
    if (current.error) {
      return {
        state: current,
        openAtLogin: want,
        loginItemAppliedPath: prevApplied,
        shouldSaveConfig: false,
      };
    }

    const target = sup.installIdentity;
    const pathChanged = !prevApplied || prevApplied !== target;

    // 1. First launch / upgrade from a version before openAtLogin existed.
    if (!hasExplicitPref) {
      if (want) {
        if (current.exists && current.disabledInFile) {
          return {
            state: current,
            openAtLogin: false,
            loginItemAppliedPath: target,
            shouldSaveConfig: true,
          };
        }
        if (current.enabled && !current.needsExecRefresh) {
          return {
            state: current,
            openAtLogin: true,
            loginItemAppliedPath: target,
            shouldSaveConfig: true,
          };
        }
        const applied = applySetting(true);
        return {
          state: applied,
          openAtLogin: !!applied.enabled,
          loginItemAppliedPath: target,
          shouldSaveConfig: true,
        };
      }
      if (current.enabled) {
        const applied = applySetting(false);
        return {
          state: applied,
          openAtLogin: !!applied.enabled,
          loginItemAppliedPath: target,
          shouldSaveConfig: true,
        };
      }
      return {
        state: current,
        openAtLogin: false,
        loginItemAppliedPath: target,
        shouldSaveConfig: true,
      };
    }

    // 2. Stored preference is enabled.
    if (want) {
      if (current.enabled) {
        if (current.needsExecRefresh) {
          const refreshed = applySetting(true);
          return {
            state: refreshed,
            openAtLogin: !!refreshed.enabled,
            loginItemAppliedPath: target,
            shouldSaveConfig: prevApplied !== target || refreshed.enabled !== want,
          };
        }
        return {
          state: current,
          openAtLogin: true,
          loginItemAppliedPath: target,
          shouldSaveConfig: prevApplied !== target,
        };
      }
      // App moved to a new path, config had no appliedPath yet, or self-update just swapped the bundle.
      if (pathChanged || relaunching) {
        if (current.exists && current.disabledInFile && !relaunching) {
          return {
            state: current,
            openAtLogin: false,
            loginItemAppliedPath: target,
            shouldSaveConfig: true,
          };
        }
        const applied = applySetting(true);
        return {
          state: applied,
          openAtLogin: !!applied.enabled,
          loginItemAppliedPath: target,
          shouldSaveConfig: true,
        };
      }
      // Same install path, normal launch, OS reports disabled -> user turned it off in OS settings.
      return {
        state: current,
        openAtLogin: false,
        loginItemAppliedPath: target,
        shouldSaveConfig: true,
      };
    }

    // 3. Stored preference is disabled.
    if (!current.enabled) {
      return {
        state: current,
        openAtLogin: false,
        loginItemAppliedPath: target,
        shouldSaveConfig: prevApplied !== target,
      };
    }
    if (pathChanged) {
      const applied = applySetting(false);
      return {
        state: applied,
        openAtLogin: !!applied.enabled,
        loginItemAppliedPath: target,
        shouldSaveConfig: true,
      };
    }
    // Same install path, user re-enabled it in macOS Login Items / Linux Startup Applications.
    return {
      state: current,
      openAtLogin: true,
      loginItemAppliedPath: target,
      shouldSaveConfig: true,
    };
  }

  function refreshFromOS({ currentOpenAtLogin = false } = {}) {
    const sup = getSupport();
    if (!sup.supported) {
      return {
        state: makeState(sup),
        openAtLogin: !!currentOpenAtLogin,
        prefChanged: false,
      };
    }
    const latest = readState();
    if (latest.error) {
      return {
        state: latest,
        openAtLogin: !!currentOpenAtLogin,
        prefChanged: false,
      };
    }
    const nextOpenAtLogin = !!latest.enabled;
    return {
      state: latest,
      openAtLogin: nextOpenAtLogin,
      prefChanged: nextOpenAtLogin !== !!currentOpenAtLogin,
    };
  }

  return {
    getSupport,
    readState,
    applySetting,
    wasOpenedAtLogin,
    reconcileOnStartup,
    refreshFromOS,
  };
}

module.exports = {
  OPENED_AT_LOGIN_FLAG,
  LINUX_AUTOSTART_FILENAME,
  MAC_LOGIN_ITEMS_SETTINGS_URL,
  detectPackagedOverlayForLogin,
  escapeDesktopString,
  quoteDesktopExecArg,
  resolveLinuxAutostartDir,
  resolveLinuxAutostartPath,
  resolveLinuxAutostartExecPath,
  resolveLinuxAutostartIcon,
  buildLinuxExecLine,
  renderLinuxAutostartDesktopEntry,
  parseLinuxAutostartDesktopEntry,
  resolveInstallIdentity,
  createLoginItemManager,
};
