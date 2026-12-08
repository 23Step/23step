"use strict";

const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");

const {
  OPENED_AT_LOGIN_FLAG,
  LINUX_AUTOSTART_FILENAME,
  MAC_LOGIN_ITEMS_SETTINGS_URL,
  detectPackagedOverlayForLogin,
  escapeDesktopString,
  quoteDesktopExecArg,
  resolveLinuxAutostartDir,
  resolveLinuxAutostartPath,
  resolveLinuxAutostartExecPath,
  renderLinuxAutostartDesktopEntry,
  parseLinuxAutostartDesktopEntry,
  createLoginItemManager,
} = require("../login-item");

function makeMacAppApi(initial = {}) {
  let state = {
    openAtLogin: false,
    wasOpenedAtLogin: false,
    status: "not-registered",
    ...initial,
  };
  const setCalls = [];
  let setBehavior = null;
  return {
    api: {
      getLoginItemSettings: () => ({ ...state }),
      setLoginItemSettings: (opts) => {
        setCalls.push(opts);
        if (typeof setBehavior === "function") {
          setBehavior(opts, (next) => {
            state = { ...state, ...next };
          });
          return;
        }
        state.openAtLogin = !!opts.openAtLogin;
        state.status = opts.openAtLogin ? "enabled" : "not-registered";
      },
    },
    getState: () => ({ ...state }),
    setState: (next) => {
      state = { ...state, ...next };
    },
    setBehavior: (fn) => {
      setBehavior = fn;
    },
    setCalls,
  };
}

test("login-item manager refuses to mutate OS state when unpackaged, isolated, or disabled by env", (t) => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "login-item-guard-"));
  t.after(() => fs.rmSync(tmp, { recursive: true, force: true }));

  const mac = makeMacAppApi();

  // Unpackaged source run — even if STEP23_OVERLAY_FORCE_UPDATER=1 is set in env.
  const prevForce = process.env.STEP23_OVERLAY_FORCE_UPDATER;
  process.env.STEP23_OVERLAY_FORCE_UPDATER = "1";
  t.after(() => {
    if (prevForce === undefined) delete process.env.STEP23_OVERLAY_FORCE_UPDATER;
    else process.env.STEP23_OVERLAY_FORCE_UPDATER = prevForce;
  });

  assert.equal(
    detectPackagedOverlayForLogin({
      isPackaged: false,
      appDir: tmp,
      execPath: path.join(tmp, "node_modules", "electron", "dist", "Electron.app", "Contents", "MacOS", "Electron"),
      platform: "darwin",
    }),
    false
  );

  const unpackaged = createLoginItemManager({
    platform: "darwin",
    isPackaged: false,
    appDir: tmp,
    execPath: path.join(tmp, "node_modules", "electron", "dist", "Electron.app", "Contents", "MacOS", "Electron"),
    hasUserDataDir: false,
    env: {},
    appApi: mac.api,
  });
  const unpkgRec = unpackaged.reconcileOnStartup({
    hasExplicitPref: false,
    desiredOpenAtLogin: true,
    appliedPath: "",
  });
  assert.equal(unpkgRec.state.supported, false);
  assert.equal(unpkgRec.state.reason, "unpackaged");
  assert.equal(unpkgRec.shouldSaveConfig, false);
  assert.equal(unpkgRec.openAtLogin, true);
  assert.equal(mac.setCalls.length, 0);

  // Isolated --user-data-dir (e.g. concurrent E2E launches).
  const customData = createLoginItemManager({
    platform: "darwin",
    isPackaged: true,
    appDir: tmp,
    execPath: "/Applications/23step Overlay.app/Contents/MacOS/23step Overlay",
    hasUserDataDir: true,
    env: {},
    appApi: mac.api,
  });
  assert.equal(customData.getSupport().supported, false);
  assert.equal(customData.getSupport().reason, "custom_user_data");
  assert.equal(customData.applySetting(true).supported, false);
  assert.equal(mac.setCalls.length, 0);

  // Explicit opt-out env var.
  for (const val of ["1", "true", "YES", "on"]) {
    const envOff = createLoginItemManager({
      platform: "linux",
      isPackaged: true,
      appDir: tmp,
      execPath: "/usr/bin/23step-overlay",
      env: { STEP23_NO_LOGIN_ITEM: val, XDG_CONFIG_HOME: tmp },
      homedir: tmp,
    });
    assert.equal(envOff.getSupport().supported, false);
    assert.equal(envOff.getSupport().reason, "env_disabled");
    envOff.reconcileOnStartup({ hasExplicitPref: false, desiredOpenAtLogin: true });
    assert.equal(fs.existsSync(path.join(tmp, "autostart", LINUX_AUTOSTART_FILENAME)), false);
  }
});

test("macOS login-item reconciles first launch, external toggles, bundle moves, update relaunch, and approval", () => {
  const mac = makeMacAppApi();
  const appExec = "/Applications/23step Overlay.app/Contents/MacOS/23step Overlay";
  const mgr = createLoginItemManager({
    platform: "darwin",
    isPackaged: true,
    execPath: appExec,
    env: {},
    appApi: mac.api,
  });

  // 1. First launch (no explicit pref yet, defaults on) registers once.
  const first = mgr.reconcileOnStartup({
    hasExplicitPref: false,
    desiredOpenAtLogin: true,
    appliedPath: "",
  });
  assert.equal(first.state.supported, true);
  assert.equal(first.state.enabled, true);
  assert.equal(first.state.status, "enabled");
  assert.equal(first.openAtLogin, true);
  assert.equal(first.loginItemAppliedPath, "/Applications/23step Overlay.app");
  assert.equal(first.shouldSaveConfig, true);
  assert.deepEqual(mac.setCalls, [{ openAtLogin: true }]);

  // 2. Normal relaunch when already registered is a complete no-op (no duplicate macOS banner).
  mac.setCalls.length = 0;
  const second = mgr.reconcileOnStartup({
    hasExplicitPref: true,
    desiredOpenAtLogin: true,
    appliedPath: "/Applications/23step Overlay.app",
  });
  assert.equal(second.openAtLogin, true);
  assert.equal(second.shouldSaveConfig, false);
  assert.equal(mac.setCalls.length, 0);

  // 3. User disables it in macOS System Settings -> respects OS choice and syncs preference off.
  mac.setState({ openAtLogin: false, status: "not-registered" });
  const extOff = mgr.reconcileOnStartup({
    hasExplicitPref: true,
    desiredOpenAtLogin: true,
    appliedPath: "/Applications/23step Overlay.app",
    relaunching: false,
  });
  assert.equal(extOff.openAtLogin, false);
  assert.equal(extOff.shouldSaveConfig, true);
  assert.equal(mac.setCalls.length, 0);

  // 4. Auto-update relaunch (--relaunching) after bundle swap re-registers if macOS cleared status.
  const updRel = mgr.reconcileOnStartup({
    hasExplicitPref: true,
    desiredOpenAtLogin: true,
    appliedPath: "/Applications/23step Overlay.app",
    relaunching: true,
  });
  assert.equal(updRel.openAtLogin, true);
  assert.equal(updRel.state.status, "enabled");
  assert.deepEqual(mac.setCalls, [{ openAtLogin: true }]);

  // 5. App moved from ~/Downloads to /Applications re-registers for the new bundle path.
  mac.setCalls.length = 0;
  mac.setState({ openAtLogin: false, status: "not-registered" });
  const moved = mgr.reconcileOnStartup({
    hasExplicitPref: true,
    desiredOpenAtLogin: true,
    appliedPath: "/Users/alice/Downloads/23step Overlay.app",
    relaunching: false,
  });
  assert.equal(moved.openAtLogin, true);
  assert.equal(moved.loginItemAppliedPath, "/Applications/23step Overlay.app");
  assert.deepEqual(mac.setCalls, [{ openAtLogin: true }]);

  // 6. User re-enables it in macOS System Settings while config had false -> syncs true.
  mac.setCalls.length = 0;
  mac.setState({ openAtLogin: true, status: "enabled" });
  const extOn = mgr.reconcileOnStartup({
    hasExplicitPref: true,
    desiredOpenAtLogin: false,
    appliedPath: "/Applications/23step Overlay.app",
  });
  assert.equal(extOn.openAtLogin, true);
  assert.equal(extOn.shouldSaveConfig, true);
  assert.equal(mac.setCalls.length, 0);

  // 7. requires-approval stays enabled without re-registering; refreshFromOS picks up approval.
  mac.setState({ openAtLogin: false, status: "requires-approval" });
  const pending = mgr.reconcileOnStartup({
    hasExplicitPref: true,
    desiredOpenAtLogin: true,
    appliedPath: "/Applications/23step Overlay.app",
  });
  assert.equal(pending.openAtLogin, true);
  assert.equal(pending.state.status, "requires-approval");
  assert.equal(pending.state.canOpenSystemSettings, true);
  assert.equal(mac.setCalls.length, 0);

  mac.setState({ openAtLogin: true, status: "enabled" });
  const refreshed = mgr.refreshFromOS({ currentOpenAtLogin: true });
  assert.equal(refreshed.state.status, "enabled");
  assert.equal(refreshed.prefChanged, false);

  // 8. Explicit toggle off unregisters cleanly.
  const off = mgr.applySetting(false);
  assert.equal(off.enabled, false);
  assert.equal(off.status, "not-registered");
  assert.equal(off.error, "");
  assert.deepEqual(mac.setCalls, [{ openAtLogin: false }]);

  // 9. Declined registration surfaces actionable error and keeps enabled=false.
  mac.setBehavior((_opts, update) => {
    update({ openAtLogin: false, status: "not-registered" });
  });
  const declined = mgr.applySetting(true);
  assert.equal(declined.enabled, false);
  assert.match(declined.error, /System Settings/i);

  // 10. Thrown exception is caught cleanly without throwing out of applySetting.
  mac.setBehavior(() => {
    throw new Error("SMAppService unavailable");
  });
  const boom = mgr.applySetting(true);
  assert.match(boom.error, /SMAppService unavailable/);

  // 11. wasOpenedAtLogin checks both macOS flag and CLI flag.
  mac.setState({ wasOpenedAtLogin: false });
  assert.equal(mgr.wasOpenedAtLogin(["23step Overlay"]), false);
  assert.equal(mgr.wasOpenedAtLogin(["23step Overlay", OPENED_AT_LOGIN_FLAG]), true);
  mac.setState({ wasOpenedAtLogin: true });
  assert.equal(mgr.wasOpenedAtLogin(["23step Overlay"]), true);

  assert.match(MAC_LOGIN_ITEMS_SETTINGS_URL, /^x-apple\.systempreferences:/);
});

test("Linux XDG autostart resolves paths, escapes Exec args safely, and manages .desktop lifecycle", (t) => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "login-item-linux-"));
  t.after(() => fs.rmSync(tmp, { recursive: true, force: true }));

  // Relative XDG_CONFIG_HOME is ignored per XDG Base Directory Specification.
  assert.equal(
    resolveLinuxAutostartDir({ env: { XDG_CONFIG_HOME: "relative/dir" }, homedir: "/home/alice" }),
    "/home/alice/.config/autostart"
  );
  assert.equal(
    resolveLinuxAutostartPath({ env: { XDG_CONFIG_HOME: "/xdg/cfg" }, homedir: "/home/alice" }),
    "/xdg/cfg/autostart/23step-overlay.desktop"
  );

  // Desktop Entry quoting/escaping handles reserved chars and field codes, rejects control chars.
  assert.equal(quoteDesktopExecArg("/usr/bin/23step-overlay"), "/usr/bin/23step-overlay");
  assert.equal(
    quoteDesktopExecArg("/home/alice/My Apps/23step-overlay"),
    '"/home/alice/My Apps/23step-overlay"'
  );
  assert.equal(
    quoteDesktopExecArg("/home/alice/100%/23step-overlay"),
    "/home/alice/100%%/23step-overlay"
  );
  assert.equal(
    quoteDesktopExecArg('/home/alice/$a"b/23step-overlay'),
    '"/home/alice/\\\\$a\\\\"b/23step-overlay"'
  );
  assert.throws(() => quoteDesktopExecArg("/tmp/bad\npath"), /control characters/i);
  assert.throws(() => escapeDesktopString("/tmp/bad\rpath"), /control characters/i);

  // Symlink resolution maps ~/.local/opt/23step-overlay/23step-overlay -> ~/.local/bin/23step-overlay.
  const homeDir = path.join(tmp, "home");
  const optDir = path.join(homeDir, ".local", "opt", "23step-overlay");
  const binDir = path.join(homeDir, ".local", "bin");
  fs.mkdirSync(optDir, { recursive: true });
  fs.mkdirSync(binDir, { recursive: true });
  const realBin = path.join(optDir, "23step-overlay");
  const iconPng = path.join(optDir, "icon.png");
  const linkBin = path.join(binDir, "23step-overlay");
  fs.writeFileSync(realBin, "#!/bin/sh\n", { mode: 0o755 });
  fs.writeFileSync(iconPng, "PNG");
  fs.symlinkSync(realBin, linkBin);

  assert.equal(
    resolveLinuxAutostartExecPath({ execPath: realBin, env: {}, homedir: homeDir }),
    linkBin
  );

  // APPIMAGE takes precedence when set to an existing file.
  const appImagePath = path.join(tmp, "23step-Overlay.AppImage");
  fs.writeFileSync(appImagePath, "APPIMAGE", { mode: 0o755 });
  assert.equal(
    resolveLinuxAutostartExecPath({
      execPath: "/tmp/.mount_xyz/23step-overlay",
      env: { APPIMAGE: appImagePath },
      homedir: homeDir,
    }),
    appImagePath
  );

  // Parser ignores keys outside [Desktop Entry].
  const multiSection = [
    "[Desktop Entry]",
    "Type=Application",
    "Name=23step Overlay",
    "Exec=/usr/bin/23step-overlay --opened-at-login",
    "[Desktop Action Hide]",
    "Hidden=true",
    "X-GNOME-Autostart-enabled=false",
  ].join("\n");
  assert.equal(parseLinuxAutostartDesktopEntry(multiSection).enabled, true);
  assert.equal(parseLinuxAutostartDesktopEntry(multiSection).disabledInFile, false);

  // First launch writes ~/.config/autostart/23step-overlay.desktop cleanly.
  const xdgDir = path.join(tmp, "xdg-config");
  const mgr = createLoginItemManager({
    platform: "linux",
    isPackaged: true,
    execPath: realBin,
    env: { XDG_CONFIG_HOME: xdgDir },
    homedir: homeDir,
  });
  const desktopFile = path.join(xdgDir, "autostart", LINUX_AUTOSTART_FILENAME);

  const first = mgr.reconcileOnStartup({
    hasExplicitPref: false,
    desiredOpenAtLogin: true,
    appliedPath: "",
  });
  assert.equal(first.openAtLogin, true);
  assert.equal(first.state.status, "enabled");
  assert.equal(first.loginItemAppliedPath, linkBin);
  assert.equal(fs.existsSync(desktopFile), true);
  const written = fs.readFileSync(desktopFile, "utf8");
  assert.match(written, new RegExp(`^TryExec=${linkBin.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}$`, "m"));
  assert.match(written, new RegExp(`^Exec=${linkBin.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")} --opened-at-login$`, "m"));
  assert.match(written, /^X-GNOME-Autostart-enabled=true$/m);
  if (!fs.existsSync("/usr/share/icons/hicolor/512x512/apps/23step-overlay.png")) {
    const realIconPng = fs.realpathSync(iconPng);
    assert.match(written, new RegExp(`^Icon=${realIconPng.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}$`, "m"));
  }

  // Stale Exec line is refreshed automatically on startup when enabled.
  fs.writeFileSync(
    desktopFile,
    renderLinuxAutostartDesktopEntry({ execPath: "/old/path/23step-overlay", args: [] }),
    "utf8"
  );
  const refreshed = mgr.reconcileOnStartup({
    hasExplicitPref: true,
    desiredOpenAtLogin: true,
    appliedPath: linkBin,
  });
  assert.equal(refreshed.openAtLogin, true);
  assert.match(fs.readFileSync(desktopFile, "utf8"), /--opened-at-login/);
  assert.doesNotMatch(fs.readFileSync(desktopFile, "utf8"), /\/old\/path\/23step-overlay/);

  // User disabling via X-GNOME-Autostart-enabled=false is respected on startup.
  fs.writeFileSync(
    desktopFile,
    written.replace("X-GNOME-Autostart-enabled=true", "X-GNOME-Autostart-enabled=false"),
    "utf8"
  );
  const disabledByDe = mgr.reconcileOnStartup({
    hasExplicitPref: true,
    desiredOpenAtLogin: true,
    appliedPath: linkBin,
  });
  assert.equal(disabledByDe.openAtLogin, false);
  assert.equal(disabledByDe.shouldSaveConfig, true);

  // First-run also respects a pre-existing Hidden=true entry.
  fs.writeFileSync(desktopFile, written + "Hidden=true\n", "utf8");
  const preHidden = mgr.reconcileOnStartup({
    hasExplicitPref: false,
    desiredOpenAtLogin: true,
    appliedPath: "",
  });
  assert.equal(preHidden.openAtLogin, false);

  // Explicit enable overwrites disabled file; explicit disable removes file.
  const reEnabled = mgr.applySetting(true);
  assert.equal(reEnabled.enabled, true);
  assert.equal(parseLinuxAutostartDesktopEntry(fs.readFileSync(desktopFile, "utf8")).enabled, true);

  const removed = mgr.applySetting(false);
  assert.equal(removed.enabled, false);
  assert.equal(fs.existsSync(desktopFile), false);

  // External file deletion syncs preference off on normal launch, but recreates on --relaunching.
  const extDeleted = mgr.reconcileOnStartup({
    hasExplicitPref: true,
    desiredOpenAtLogin: true,
    appliedPath: linkBin,
    relaunching: false,
  });
  assert.equal(extDeleted.openAtLogin, false);
  assert.equal(fs.existsSync(desktopFile), false);

  const relCreated = mgr.reconcileOnStartup({
    hasExplicitPref: true,
    desiredOpenAtLogin: true,
    appliedPath: linkBin,
    relaunching: true,
  });
  assert.equal(relCreated.openAtLogin, true);
  assert.equal(fs.existsSync(desktopFile), true);

  // Failed rename cleans up temporary file and returns error cleanly.
  const failDir = path.join(tmp, "xdg-fail");
  const failFs = {
    existsSync: (...a) => fs.existsSync(...a),
    readFileSync: (...a) => fs.readFileSync(...a),
    statSync: (...a) => fs.statSync(...a),
    realpathSync: (...a) => fs.realpathSync(...a),
    mkdirSync: (...a) => fs.mkdirSync(...a),
    writeFileSync: (...a) => fs.writeFileSync(...a),
    rmSync: (...a) => fs.rmSync(...a),
    renameSync: () => {
      throw new Error("EACCES rename failed");
    },
  };
  const failMgr = createLoginItemManager({
    platform: "linux",
    isPackaged: true,
    execPath: realBin,
    env: { XDG_CONFIG_HOME: failDir },
    homedir: homeDir,
    fsApi: failFs,
  });
  const failRes = failMgr.applySetting(true);
  assert.equal(failRes.enabled, false);
  assert.match(failRes.error, /EACCES rename failed/);
  assert.deepEqual(fs.readdirSync(path.join(failDir, "autostart")), []);
});

test("Windows login-item passes matching path and --opened-at-login args", () => {
  const winExec = "C:\\Program Files\\23step Overlay\\23step Overlay.exe";
  const getCalls = [];
  const setCalls = [];
  let registered = false;
  const appApi = {
    getLoginItemSettings: (opts) => {
      getCalls.push(opts);
      return { openAtLogin: registered };
    },
    setLoginItemSettings: (opts) => {
      setCalls.push(opts);
      registered = !!opts.openAtLogin;
    },
  };
  const mgr = createLoginItemManager({
    platform: "win32",
    isPackaged: true,
    execPath: winExec,
    env: {},
    appApi,
  });

  const on = mgr.applySetting(true);
  assert.equal(on.enabled, true);
  assert.equal(on.status, "enabled");
  assert.equal(on.canOpenSystemSettings, false);
  assert.equal(setCalls.length, 1);
  assert.deepEqual(setCalls[0].args, [OPENED_AT_LOGIN_FLAG]);
  assert.equal(setCalls[0].openAtLogin, true);
  assert.deepEqual(getCalls[0], { path: setCalls[0].path, args: [OPENED_AT_LOGIN_FLAG] });

  const off = mgr.applySetting(false);
  assert.equal(off.enabled, false);
  assert.equal(setCalls[1].openAtLogin, false);
});
