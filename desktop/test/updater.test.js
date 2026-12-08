"use strict";

const test = require("node:test");
const assert = require("node:assert/strict");
const crypto = require("node:crypto");
const fs = require("node:fs");
const http = require("node:http");
const os = require("node:os");
const path = require("node:path");
const { execFileSync } = require("node:child_process");

const {
  createOverlayUpdater,
  detectPackagedBundle,
  APP_PAYLOAD_ASSET,
  DEFAULT_UPDATE_URL,
  resolveUpdateFeedUrls,
  resolveAssetDownloadUrl,
  readOnDiskBuildInfo,
  isNewerOnDiskInstall,
  compareSemver,
  normalizeReleaseKey,
  buildReleaseNotesUrl,
  buildRelaunchArgs,
  shouldOpenSettingsOnLaunch,
  shouldPromptForUpdate,
  updateInstalledCliBinary,
  cleanHostname,
  resolveLocalHostname,
  withNoAsar,
} = require("../updater");
const { createAsarFromDir, readAsarFile } = require("../scripts/asar-pack");

function sha256Hex(buf) {
  return crypto.createHash("sha256").update(buf).digest("hex");
}

function makeAppTarGz(tmpRoot, version, commit) {
  const stage = path.join(tmpRoot, `stage-${version}-${commit}`);
  const appDir = path.join(stage, "app");
  fs.mkdirSync(appDir, { recursive: true });
  fs.writeFileSync(
    path.join(appDir, "package.json"),
    JSON.stringify({ name: "23step-desktop-overlay", version }, null, 2)
  );
  fs.writeFileSync(
    path.join(appDir, "build-info.json"),
    JSON.stringify(
      {
        version,
        commit,
        electron_version: "35.7.5",
      },
      null,
      2
    )
  );
  fs.writeFileSync(path.join(appDir, "main.js"), `// version ${version} (${commit})\n`);
  const tgz = path.join(tmpRoot, `${APP_PAYLOAD_ASSET}.${commit}`);
  execFileSync("tar", ["-czf", tgz, "-C", stage, "app"]);
  return fs.readFileSync(tgz);
}

test("desktop updater stages verified app payload, rejects bad checksums, and atomically applies", async (t) => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "overlay-upd-test-"));
  t.after(() => fs.rmSync(tmp, { recursive: true, force: true }));

  const installedAppDir = path.join(tmp, "Resources", "app");
  fs.mkdirSync(installedAppDir, { recursive: true });
  fs.writeFileSync(
    path.join(installedAppDir, "package.json"),
    JSON.stringify({ name: "23step-desktop-overlay", version: "0.1.0" })
  );
  fs.writeFileSync(
    path.join(installedAppDir, "build-info.json"),
    JSON.stringify({ version: "0.1.0", commit: "1111111", electron_version: "35.7.5" })
  );
  fs.writeFileSync(path.join(installedAppDir, "main.js"), "// v1\n");

  const tgzBytes = makeAppTarGz(tmp, "0.2.0", "2222222");
  const goodSha = sha256Hex(tgzBytes);
  let corruptDownload = false;

  const server = http.createServer((req, res) => {
    if (req.url === "/dist/manifest.json") {
      res.setHeader("Content-Type", "application/json");
      res.end(
        JSON.stringify({
          version: "0.2.0",
          commit: "2222222",
          electron_version: "35.7.5",
          assets: {
            [APP_PAYLOAD_ASSET]: {
              sha256: goodSha,
              size: tgzBytes.length,
              version: "0.2.0",
              commit: "2222222",
              electron_version: "35.7.5",
              url: `/dist/${APP_PAYLOAD_ASSET}`,
            },
          },
        })
      );
      return;
    }
    if (req.url === `/dist/${APP_PAYLOAD_ASSET}.sha256`) {
      res.end(`${goodSha}  ${APP_PAYLOAD_ASSET}\n`);
      return;
    }
    if (req.url === `/dist/${APP_PAYLOAD_ASSET}`) {
      res.end(corruptDownload ? Buffer.from("tampered-bytes") : tgzBytes);
      return;
    }
    res.statusCode = 404;
    res.end("not found");
  });

  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  t.after(() => server.close());
  const apiUrl = `http://127.0.0.1:${server.address().port}`;

  let relaunched = false;
  const prevTarget = process.env.STEP23_OVERLAY_APP_TARGET;
  process.env.STEP23_OVERLAY_APP_TARGET = installedAppDir;
  t.after(() => {
    if (prevTarget === undefined) delete process.env.STEP23_OVERLAY_APP_TARGET;
    else process.env.STEP23_OVERLAY_APP_TARGET = prevTarget;
  });

  const updater = createOverlayUpdater({
    appDir: installedAppDir,
    userDataDir: path.join(tmp, "userdata"),
    isPackaged: true,
    platform: "linux",
    arch: "x64",
    getApiUrl: () => apiUrl,
    isAutoUpdateEnabled: () => true,
    canAutoRestartNow: () => false,
    onRelaunch: () => {
      relaunched = true;
    },
  });

  // 1. Tampered payload fails closed and keeps v1 intact.
  corruptDownload = true;
  const badSnap = await updater.checkForUpdates({ download: true });
  assert.equal(badSnap.state, "error");
  assert.match(badSnap.detail, /Checksum mismatch/i);
  assert.equal(fs.readFileSync(path.join(installedAppDir, "main.js"), "utf8"), "// v1\n");

  // 2. Valid payload downloads, verifies SHA-256, stages, and applies atomically.
  corruptDownload = false;
  const readySnap = await updater.checkForUpdates({ download: true });
  assert.equal(readySnap.state, "ready");
  assert.equal(readySnap.availableVersion, "0.2.0");
  assert.equal(updater.hasStagedUpdate(), true);

  const applied = updater.applyStagedUpdate({ relaunch: true });
  assert.equal(applied, true);
  assert.equal(relaunched, true);
  assert.match(
    fs.readFileSync(path.join(installedAppDir, "main.js"), "utf8"),
    /version 0\.2\.0 \(2222222\)/
  );

  // 3. Subsequent check sees the updated commit and reports up_to_date.
  const afterSnap = await updater.checkForUpdates({ download: true });
  assert.equal(afterSnap.state, "up_to_date");

  // 4. applyNow: true stages and immediately applies + relaunches in a single call.
  const tgzV3 = makeAppTarGz(tmp, "0.2.0", "3333333");
  const shaV3 = sha256Hex(tgzV3);
  server.removeAllListeners("request");
  server.on("request", (req, res) => {
    if (req.url === "/dist/manifest.json") {
      res.setHeader("Content-Type", "application/json");
      res.end(
        JSON.stringify({
          version: "0.2.0",
          commit: "3333333",
          electron_version: "35.7.5",
          assets: {
            [APP_PAYLOAD_ASSET]: {
              sha256: shaV3,
              size: tgzV3.length,
              version: "0.2.0",
              commit: "3333333",
              electron_version: "35.7.5",
              url: `/dist/${APP_PAYLOAD_ASSET}`,
            },
          },
        })
      );
      return;
    }
    if (req.url === `/dist/${APP_PAYLOAD_ASSET}.sha256`) {
      res.end(`${shaV3}  ${APP_PAYLOAD_ASSET}\n`);
      return;
    }
    if (req.url === `/dist/${APP_PAYLOAD_ASSET}`) {
      res.end(tgzV3);
      return;
    }
    res.statusCode = 404;
    res.end("not found");
  });
  relaunched = false;
  const appliedNowSnap = await updater.checkForUpdates({ download: true, applyNow: true });
  assert.equal(appliedNowSnap.state, "up_to_date");
  assert.equal(relaunched, true);
  assert.match(
    fs.readFileSync(path.join(installedAppDir, "main.js"), "utf8"),
    /version 0\.2\.0 \(3333333\)/
  );
});

test("resolveLocalHostname sanitizes and falls back to os.hostname()", () => {
  assert.equal(cleanHostname("  macbook-pro.local.  "), "macbook-pro.local");
  assert.equal(cleanHostname("host\nwith\tctrl"), "host with ctrl");
  assert.equal(cleanHostname(""), "");
  assert.equal(cleanHostname("h".repeat(300)).length, 255);

  assert.equal(
    resolveLocalHostname({ STEP23_HOSTNAME: "  override-host.example. " }),
    "override-host.example"
  );
  const autoHost = resolveLocalHostname({});
  assert.equal(typeof autoHost, "string");
  if (os.hostname()) {
    assert.ok(autoHost.length > 0);
  }
});

test("detectPackagedBundle handles macOS .app bundles even when Electron app.isPackaged is false", (t) => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "overlay-pkg-detect-"));
  t.after(() => fs.rmSync(tmp, { recursive: true, force: true }));

  const macApp = path.join(tmp, "23step Overlay.app");
  const macExe = path.join(macApp, "Contents", "MacOS", "Electron");
  const resApp = path.join(macApp, "Contents", "Resources", "app");
  fs.mkdirSync(path.dirname(macExe), { recursive: true });
  fs.mkdirSync(resApp, { recursive: true });
  fs.writeFileSync(macExe, "");

  // 1. Installed .app bundle without build-info.json is still recognized via bundle path.
  assert.equal(
    detectPackagedBundle({
      isPackaged: false,
      appDir: resApp,
      execPath: macExe,
      platform: "darwin",
    }),
    true
  );

  // 2. node_modules/electron dev binary without build-info.json stays dev mode.
  const devDir = path.join(tmp, "desktop");
  fs.mkdirSync(devDir, { recursive: true });
  assert.equal(
    detectPackagedBundle({
      isPackaged: false,
      appDir: devDir,
      execPath: "/repo/desktop/node_modules/electron/dist/Electron.app/Contents/MacOS/Electron",
      platform: "darwin",
    }),
    false
  );

  // 3. Presence of build-info.json marks directory as packaged on any platform.
  fs.writeFileSync(path.join(devDir, "build-info.json"), JSON.stringify({ version: "0.2.0", commit: "abc1234" }));
  assert.equal(
    detectPackagedBundle({
      isPackaged: false,
      appDir: devDir,
      execPath: "/usr/bin/electron",
      platform: "linux",
    }),
    true
  );
});

test("dev_mode detects local source changes on disk and stages restart", async (t) => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "overlay-dev-reload-"));
  t.after(() => fs.rmSync(tmp, { recursive: true, force: true }));

  fs.writeFileSync(
    path.join(tmp, "package.json"),
    JSON.stringify({ name: "23step-desktop-overlay", version: "0.2.0" })
  );
  fs.writeFileSync(path.join(tmp, "main.js"), "// v1\n");
  fs.writeFileSync(path.join(tmp, "renderer.js"), "// r1\n");

  let relaunched = false;
  const updater = createOverlayUpdater({
    appDir: tmp,
    userDataDir: path.join(tmp, "userdata"),
    isPackaged: false,
    platform: "darwin",
    arch: "arm64",
    execPath: "/repo/desktop/node_modules/electron/dist/Electron.app/Contents/MacOS/Electron",
    getApiUrl: () => "http://127.0.0.1:9",
    isAutoUpdateEnabled: () => true,
    canAutoRestartNow: () => false,
    onRelaunch: () => {
      relaunched = true;
    },
  });

  // Mutate source file after boot
  fs.writeFileSync(path.join(tmp, "renderer.js"), "// r2 updated\n");
  const snap = await updater.checkForUpdates({ download: true });
  assert.equal(snap.state, "ready");
  assert.match(snap.detail, /Local source updated/i);
  assert.equal(updater.applyStagedUpdate({ relaunch: true }), true);
  assert.equal(relaunched, true);
});

function findAsarInTree(targetPath) {
  if (!fs.existsSync(targetPath)) return "";
  if (targetPath.endsWith(".asar")) return targetPath;
  const st = fs.lstatSync(targetPath);
  if (!st.isDirectory()) return "";
  for (const entry of fs.readdirSync(targetPath)) {
    const found = findAsarInTree(path.join(targetPath, entry));
    if (found) return found;
  }
  return "";
}

function makeElectronAsarGuardedFs() {
  const stats = {
    rmSyncWithNoAsar: 0,
    renameSyncWithNoAsar: 0,
    asarTouchesWithNoAsar: 0,
  };
  const assertNoAsarFor = (op, targetPath) => {
    const asarHit =
      op === "rmSync"
        ? findAsarInTree(targetPath)
        : String(targetPath || "").endsWith(".asar")
          ? String(targetPath)
          : "";
    if (!asarHit) return;
    if (process.noAsar !== true) {
      const err = new Error(`ENOTDIR: not a directory, rmdir '${asarHit}'`);
      err.code = "ENOTDIR";
      throw err;
    }
    stats.asarTouchesWithNoAsar += 1;
  };
  return {
    stats,
    diskFs: {
      constants: fs.constants,
      rmSync(targetPath, opts) {
        assertNoAsarFor("rmSync", targetPath);
        if (process.noAsar === true) stats.rmSyncWithNoAsar += 1;
        return fs.rmSync(targetPath, opts);
      },
      renameSync(oldPath, newPath) {
        assertNoAsarFor("renameSync", oldPath);
        assertNoAsarFor("renameSync", newPath);
        if (process.noAsar === true) stats.renameSyncWithNoAsar += 1;
        return fs.renameSync(oldPath, newPath);
      },
      existsSync(targetPath) {
        assertNoAsarFor("existsSync", targetPath);
        return fs.existsSync(targetPath);
      },
      unlinkSync(targetPath) {
        assertNoAsarFor("unlinkSync", targetPath);
        return fs.unlinkSync(targetPath);
      },
      mkdirSync(targetPath, opts) {
        return fs.mkdirSync(targetPath, opts);
      },
      accessSync(targetPath, mode) {
        return fs.accessSync(targetPath, mode);
      },
      readFileSync(targetPath, enc) {
        return fs.readFileSync(targetPath, enc);
      },
      writeFileSync(targetPath, data, enc) {
        return fs.writeFileSync(targetPath, data, enc);
      },
      createWriteStream(targetPath, opts) {
        return fs.createWriteStream(targetPath, opts);
      },
    },
  };
}

test("macOS full-bundle update removes stale workRoot and old bundle containing app.asar without ENOTDIR", async (t) => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "overlay-mac-asar-rm-test-"));
  t.after(() => fs.rmSync(tmp, { recursive: true, force: true }));

  const macApp = path.join(tmp, "23step Overlay.app");
  const resDir = path.join(macApp, "Contents", "Resources");
  const macExe = path.join(macApp, "Contents", "MacOS", "23step Overlay");
  fs.mkdirSync(path.dirname(macExe), { recursive: true });
  fs.mkdirSync(path.join(resDir, "app"), { recursive: true });
  fs.writeFileSync(macExe, "");
  fs.writeFileSync(
    path.join(macApp, "Contents", "Info.plist"),
    "<plist><dict><key>CFBundleIdentifier</key><string>com.23step.overlay</string></dict></plist>"
  );
  fs.writeFileSync(path.join(resDir, "app", "package.json"), JSON.stringify({ version: "0.1.0" }));
  fs.writeFileSync(
    path.join(resDir, "app", "build-info.json"),
    JSON.stringify({ version: "0.1.0", commit: "1111111", electron_version: "45.5.0" })
  );
  fs.writeFileSync(path.join(resDir, "app", "main.js"), "// v1\n");
  createAsarFromDir(path.join(resDir, "app"), path.join(resDir, "app.asar"));

  // Build incoming macOS .zip bundle containing Contents/Resources/app.asar.
  const zipStage = path.join(tmp, "zip-stage");
  const incomingApp = path.join(zipStage, "23step Overlay.app");
  const incomingSrc = path.join(tmp, "incoming-app-src");
  fs.mkdirSync(path.join(incomingApp, "Contents", "MacOS"), { recursive: true });
  fs.mkdirSync(path.join(incomingApp, "Contents", "Resources"), { recursive: true });
  fs.mkdirSync(incomingSrc, { recursive: true });
  fs.writeFileSync(path.join(incomingApp, "Contents", "MacOS", "23step Overlay"), "");
  fs.writeFileSync(
    path.join(incomingApp, "Contents", "Info.plist"),
    "<plist><dict><key>CFBundleIdentifier</key><string>com.23step.overlay</string></dict></plist>"
  );
  fs.writeFileSync(path.join(incomingSrc, "package.json"), JSON.stringify({ version: "0.2.0" }));
  fs.writeFileSync(
    path.join(incomingSrc, "build-info.json"),
    JSON.stringify({ version: "0.2.0", commit: "2222222", electron_version: "45.5.0" })
  );
  fs.writeFileSync(path.join(incomingSrc, "main.js"), "// v2-asar\n");
  createAsarFromDir(incomingSrc, path.join(incomingApp, "Contents", "Resources", "app.asar"));

  const zipPath = path.join(tmp, "23step-overlay-darwin-arm64.zip");
  if (process.platform === "darwin" && fs.existsSync("/usr/bin/ditto")) {
    execFileSync("/usr/bin/ditto", ["-c", "-k", "--keepParent", incomingApp, zipPath]);
  } else {
    execFileSync("zip", ["-rq", zipPath, "23step Overlay.app"], { cwd: zipStage });
  }
  const zipBytes = fs.readFileSync(zipPath);
  const zipSha = sha256Hex(zipBytes);

  const server = http.createServer((req, res) => {
    if (req.url === "/dist/manifest.json") {
      res.setHeader("Content-Type", "application/json");
      res.end(
        JSON.stringify({
          version: "0.2.0",
          commit: "2222222",
          electron_version: "45.5.0",
          assets: {
            "23step-overlay-darwin-arm64.zip": {
              sha256: zipSha,
              size: zipBytes.length,
              version: "0.2.0",
              commit: "2222222",
              electron_version: "45.5.0",
              signed: true,
              url: "/dist/23step-overlay-darwin-arm64.zip",
            },
          },
        })
      );
      return;
    }
    if (req.url === "/dist/23step-overlay-darwin-arm64.zip.sha256") {
      res.end(`${zipSha}  23step-overlay-darwin-arm64.zip\n`);
      return;
    }
    if (req.url === "/dist/23step-overlay-darwin-arm64.zip") {
      res.end(zipBytes);
      return;
    }
    res.statusCode = 404;
    res.end("not found");
  });

  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  t.after(() => server.close());
  const apiUrl = `http://127.0.0.1:${server.address().port}`;

  const { diskFs, stats } = makeElectronAsarGuardedFs();
  let incomingSig = "adhoc";
  let relaunched = false;

  const updater = createOverlayUpdater({
    appDir: path.join(resDir, "app"),
    resourcesPath: resDir,
    userDataDir: path.join(tmp, "userdata"),
    isPackaged: true,
    platform: "darwin",
    arch: "arm64",
    execPath: macExe,
    diskFs,
    getApiUrl: () => apiUrl,
    isAutoUpdateEnabled: () => true,
    inspectMacBundleSignature: (bundlePath) =>
      bundlePath === macApp ? "developer_id" : incomingSig,
    verifyMacBundleSignature: () => {},
    onRelaunch: () => {
      relaunched = true;
    },
  });

  const staleWorkRoot = path.join(tmp, `.step23-update-${process.pid}`);
  const staleAsar = path.join(
    staleWorkRoot,
    "extracted",
    "23step Overlay.app",
    "Contents",
    "Resources",
    "app.asar"
  );

  // 1. Failed update check cleans up extracted workRoot containing app.asar.
  incomingSig = "adhoc";
  const failedSnap = await updater.checkForUpdates({ download: true });
  assert.equal(failedSnap.state, "error");
  assert.equal(fs.existsSync(staleWorkRoot), false, "failed check must remove staging workRoot");
  assert.equal(process.noAsar, undefined);

  // 2. Pre-existing stale staging dir containing extracted app.asar is removed cleanly
  //    and full-bundle atomic swap replaces installed app.asar + removes .prev backup.
  fs.mkdirSync(path.dirname(staleAsar), { recursive: true });
  fs.copyFileSync(path.join(resDir, "app.asar"), staleAsar);
  assert.equal(fs.existsSync(staleAsar), true);

  incomingSig = "developer_id";
  const okSnap = await updater.checkForUpdates({ download: true, applyNow: true });
  assert.equal(okSnap.state, "up_to_date");
  assert.equal(relaunched, true);
  assert.equal(fs.existsSync(staleWorkRoot), false);
  assert.equal(fs.existsSync(`${macApp}.prev-${process.pid}`), false);
  assert.equal(
    readAsarFile(path.join(macApp, "Contents", "Resources", "app.asar"), "main.js").toString("utf8"),
    "// v2-asar\n"
  );
  assert.ok(stats.asarTouchesWithNoAsar >= 3, "expected ASAR-safe disk ops during cleanup and swap");
  assert.ok(stats.rmSyncWithNoAsar >= 3);
  assert.equal(process.noAsar, undefined);
});

test("Linux ASAR app_payload update swaps app.asar and removes extracted workRoot with process.noAsar enabled", async (t) => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "overlay-linux-asar-swap-test-"));
  t.after(() => fs.rmSync(tmp, { recursive: true, force: true }));

  const bundleDir = path.join(tmp, "23step-overlay");
  const resDir = path.join(bundleDir, "resources");
  const appMetaDir = path.join(tmp, "running-meta");
  fs.mkdirSync(resDir, { recursive: true });
  fs.mkdirSync(appMetaDir, { recursive: true });
  fs.writeFileSync(path.join(bundleDir, "23step-overlay"), "");
  fs.writeFileSync(path.join(appMetaDir, "package.json"), JSON.stringify({ version: "0.1.0" }));
  fs.writeFileSync(
    path.join(appMetaDir, "build-info.json"),
    JSON.stringify({ version: "0.1.0", commit: "1111111", electron_version: "45.5.0" })
  );
  fs.writeFileSync(path.join(appMetaDir, "main.js"), "// linux v1\n");
  const installedAsar = path.join(resDir, "app.asar");
  createAsarFromDir(appMetaDir, installedAsar);

  // Build delta tarball containing both app/ and app.asar (matching scripts/package-dist.js).
  const payloadStage = path.join(tmp, "payload-stage");
  const nextAppDir = path.join(payloadStage, "app");
  fs.mkdirSync(nextAppDir, { recursive: true });
  fs.writeFileSync(path.join(nextAppDir, "package.json"), JSON.stringify({ version: "0.2.0" }));
  fs.writeFileSync(
    path.join(nextAppDir, "build-info.json"),
    JSON.stringify({ version: "0.2.0", commit: "2222222", electron_version: "45.5.0" })
  );
  fs.writeFileSync(path.join(nextAppDir, "main.js"), "// linux v2-asar\n");
  createAsarFromDir(nextAppDir, path.join(payloadStage, "app.asar"));
  const tgzPath = path.join(tmp, APP_PAYLOAD_ASSET);
  execFileSync("tar", ["-czf", tgzPath, "-C", payloadStage, "app", "app.asar"]);
  const tgzBytes = fs.readFileSync(tgzPath);
  const tgzSha = sha256Hex(tgzBytes);

  const server = http.createServer((req, res) => {
    if (req.url === "/dist/manifest.json") {
      res.setHeader("Content-Type", "application/json");
      res.end(
        JSON.stringify({
          version: "0.2.0",
          commit: "2222222",
          electron_version: "45.5.0",
          assets: {
            [APP_PAYLOAD_ASSET]: {
              sha256: tgzSha,
              size: tgzBytes.length,
              version: "0.2.0",
              commit: "2222222",
              electron_version: "45.5.0",
              url: `/dist/${APP_PAYLOAD_ASSET}`,
            },
          },
        })
      );
      return;
    }
    if (req.url === `/dist/${APP_PAYLOAD_ASSET}.sha256`) {
      res.end(`${tgzSha}  ${APP_PAYLOAD_ASSET}\n`);
      return;
    }
    if (req.url === `/dist/${APP_PAYLOAD_ASSET}`) {
      res.end(tgzBytes);
      return;
    }
    res.statusCode = 404;
    res.end("not found");
  });

  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  t.after(() => server.close());
  const apiUrl = `http://127.0.0.1:${server.address().port}`;

  const { diskFs, stats } = makeElectronAsarGuardedFs();
  let relaunched = false;
  const updater = createOverlayUpdater({
    appDir: appMetaDir,
    resourcesPath: resDir,
    execPath: path.join(bundleDir, "23step-overlay"),
    userDataDir: path.join(tmp, "userdata"),
    isPackaged: true,
    platform: "linux",
    arch: "x64",
    diskFs,
    getApiUrl: () => apiUrl,
    isAutoUpdateEnabled: () => true,
    onRelaunch: () => {
      relaunched = true;
    },
  });

  const snap = await updater.checkForUpdates({ download: true, applyNow: true });
  assert.equal(snap.state, "up_to_date");
  assert.equal(relaunched, true);
  assert.equal(fs.existsSync(`${installedAsar}.prev-${process.pid}`), false);
  assert.equal(fs.existsSync(path.join(resDir, `.step23-update-${process.pid}`)), false);
  assert.equal(readAsarFile(installedAsar, "main.js").toString("utf8"), "// linux v2-asar\n");
  assert.ok(stats.asarTouchesWithNoAsar >= 4);
  assert.ok(stats.renameSyncWithNoAsar >= 2);
  assert.equal(process.noAsar, undefined);
});

test("withNoAsar restores prior process.noAsar value on return and throw", () => {
  const prev = process.noAsar;
  try {
    delete process.noAsar;
    assert.equal(
      withNoAsar(() => {
        assert.equal(process.noAsar, true);
        return "ok";
      }),
      "ok"
    );
    assert.equal("noAsar" in process, false);

    process.noAsar = false;
    assert.throws(
      () =>
        withNoAsar(() => {
          assert.equal(process.noAsar, true);
          throw new Error("boom");
        }),
      /boom/
    );
    assert.equal(process.noAsar, false);

    process.noAsar = true;
    withNoAsar(() => {
      assert.equal(process.noAsar, true);
    });
    assert.equal(process.noAsar, true);
  } finally {
    if (prev === undefined) delete process.noAsar;
    else process.noAsar = prev;
  }
});

test("compareSemver orders stable, prerelease, and build-metadata versions", () => {
  assert.equal(compareSemver("0.3.2", "0.2.0"), 1);
  assert.equal(compareSemver("v0.3.2", "0.2.0+c0c4d90"), 1);
  assert.equal(compareSemver("0.2.0", "0.2.0+c0c4d90"), 0);
  assert.equal(compareSemver("0.3.2", "0.3.2-rc.1"), 1);
  assert.equal(compareSemver("0.3.2-rc.1", "0.3.2-rc.2"), -1);
  assert.equal(compareSemver("0.2.0", "0.3.2"), -1);
  assert.equal(compareSemver("dev", "0.3.2"), null);
});

test("updater does not downgrade a newer tagged release to an older manifest version", async (t) => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "step23-nodowngrade-"));
  t.after(() => fs.rmSync(tmp, { recursive: true, force: true }));

  const appDir = path.join(tmp, "installed", "resources", "app");
  fs.mkdirSync(appDir, { recursive: true });
  fs.writeFileSync(
    path.join(appDir, "package.json"),
    JSON.stringify({ name: "23step-desktop-overlay", version: "0.3.2" })
  );
  fs.writeFileSync(
    path.join(appDir, "build-info.json"),
    JSON.stringify({
      version: "0.3.2",
      commit: "abcdef1",
      electron_version: "45.5.0",
      app_sha256: "a".repeat(64),
    })
  );

  let downloadRequests = 0;
  const server = http.createServer((req, res) => {
    if (req.url === "/dist/manifest.json") {
      res.setHeader("Content-Type", "application/json");
      res.end(
        JSON.stringify({
          version: "0.2.0+c0c4d90",
          commit: "c0c4d90",
          electron_version: "45.5.0",
          assets: {
            [APP_PAYLOAD_ASSET]: {
              version: "0.2.0",
              commit: "c0c4d90",
              electron_version: "45.5.0",
              sha256: "b".repeat(64),
              url: `/dist/${APP_PAYLOAD_ASSET}`,
            },
          },
        })
      );
      return;
    }
    downloadRequests++;
    res.statusCode = 404;
    res.end("unexpected download");
  });

  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  t.after(() => server.close());
  const apiUrl = `http://127.0.0.1:${server.address().port}`;

  const updater = createOverlayUpdater({
    appDir,
    resourcesPath: path.dirname(appDir),
    execPath: path.join(tmp, "installed", "23step-overlay"),
    userDataDir: path.join(tmp, "userdata"),
    isPackaged: true,
    platform: "linux",
    arch: "x64",
    getApiUrl: () => apiUrl,
    isAutoUpdateEnabled: () => true,
  });

  const snap = await updater.checkForUpdates({ download: true, applyNow: true });
  assert.equal(snap.state, "up_to_date");
  assert.equal(downloadRequests, 0);
});

test("resolveUpdateFeedUrls and resolveAssetDownloadUrl handle GitHub Releases, /dist, and direct manifests", () => {
  assert.equal(
    DEFAULT_UPDATE_URL,
    "https://github.com/23Step/23step/releases/latest/download"
  );

  const gh = resolveUpdateFeedUrls();
  assert.equal(gh.isLegacyDist, false);
  assert.equal(
    gh.manifestUrl,
    "https://github.com/23Step/23step/releases/latest/download/manifest.json"
  );
  assert.equal(
    gh.signatureUrl,
    "https://github.com/23Step/23step/releases/latest/download/manifest.json.sig"
  );

  const tagged = resolveUpdateFeedUrls("https://github.com/23Step/23step/releases/download/v0.3.3/");
  assert.equal(tagged.isLegacyDist, false);
  assert.equal(
    tagged.manifestUrl,
    "https://github.com/23Step/23step/releases/download/v0.3.3/manifest.json"
  );

  const legacyOrigin = resolveUpdateFeedUrls("https://dev.23step.com/");
  assert.equal(legacyOrigin.isLegacyDist, true);
  assert.equal(legacyOrigin.manifestUrl, "https://dev.23step.com/dist/manifest.json");

  const direct = resolveUpdateFeedUrls("https://mirror.example.com/23step/manifest.json");
  assert.equal(direct.isLegacyDist, false);
  assert.equal(direct.manifestUrl, "https://mirror.example.com/23step/manifest.json");
  assert.equal(direct.signatureUrl, "https://mirror.example.com/23step/manifest.json.sig");

  assert.equal(
    resolveAssetDownloadUrl(
      tagged.manifestUrl,
      { url: "https://github.com/23Step/23step/releases/download/v0.3.3/23step-overlay_0.3.3_darwin_arm64.zip" },
      "23step-overlay-darwin-arm64.zip",
      tagged.feedBase
    ),
    "https://github.com/23Step/23step/releases/download/v0.3.3/23step-overlay_0.3.3_darwin_arm64.zip"
  );
  assert.throws(
    () =>
      resolveAssetDownloadUrl(
        tagged.manifestUrl,
        { url: "http://evil.example.com/23step.zip" },
        "23step-overlay-darwin-arm64.zip",
        tagged.feedBase
      ),
    /Refusing insecure update URL/i
  );
});

test("updater follows GitHub Releases latest redirects, pins sig to resolved tag, and skips .sha256 sidecar", async (t) => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "overlay-gh-release-test-"));
  t.after(() => fs.rmSync(tmp, { recursive: true, force: true }));

  const { publicKey, privateKey } = crypto.generateKeyPairSync("ed25519");
  const pubHex = publicKey.export({ format: "der", type: "spki" }).subarray(-32).toString("hex");

  const installedAppDir = path.join(tmp, "Resources", "app");
  fs.mkdirSync(installedAppDir, { recursive: true });
  fs.writeFileSync(
    path.join(installedAppDir, "package.json"),
    JSON.stringify({ name: "23step-desktop-overlay", version: "0.3.2" })
  );
  fs.writeFileSync(
    path.join(installedAppDir, "build-info.json"),
    JSON.stringify({
      version: "0.3.2",
      commit: "cc8faaa",
      electron_version: "45.5.0",
      manifest_public_key: pubHex,
    })
  );
  fs.writeFileSync(path.join(installedAppDir, "main.js"), "// v0.3.2\n");

  const tgzBytes = makeAppTarGz(tmp, "0.3.3", "9999999");
  // Align electron_version in tgz build-info to match running 45.5.0
  const stageV3 = path.join(tmp, "stage-0.3.3");
  const appV3 = path.join(stageV3, "app");
  fs.mkdirSync(appV3, { recursive: true });
  fs.writeFileSync(path.join(appV3, "package.json"), JSON.stringify({ name: "23step-desktop-overlay", version: "0.3.3" }));
  fs.writeFileSync(
    path.join(appV3, "build-info.json"),
    JSON.stringify({ version: "0.3.3", commit: "9999999", electron_version: "45.5.0", manifest_public_key: pubHex })
  );
  fs.writeFileSync(path.join(appV3, "main.js"), "// v0.3.3 from github\n");
  const versionedTgzPath = path.join(tmp, "23step-overlay_0.3.3_app.tar.gz");
  execFileSync("tar", ["-czf", versionedTgzPath, "-C", stageV3, "app"]);
  const versionedBytes = fs.readFileSync(versionedTgzPath);
  const versionedSha = sha256Hex(versionedBytes);
  assert.ok(tgzBytes.length > 0);

  const requestedPaths = [];
  let serverPort = 0;

  const server = http.createServer((req, res) => {
    requestedPaths.push(req.url);
    const origin = `http://127.0.0.1:${serverPort}`;
    const manifestBody = Buffer.from(
      JSON.stringify({
        version: "0.3.3",
        commit: "9999999",
        electron_version: "45.5.0",
        assets: {
          [APP_PAYLOAD_ASSET]: {
            sha256: versionedSha,
            size: versionedBytes.length,
            version: "0.3.3",
            commit: "9999999",
            electron_version: "45.5.0",
            url: `${origin}/23Step/23step/releases/download/v0.3.3/23step-overlay_0.3.3_app.tar.gz`,
          },
        },
      }),
      "utf8"
    );
    const sigHex = crypto.sign(null, manifestBody, privateKey).toString("hex") + "\n";

    if (req.url === "/23Step/23step/releases/latest/download/manifest.json") {
      res.statusCode = 302;
      res.setHeader("Location", "/23Step/23step/releases/download/v0.3.3/manifest.json");
      res.end();
      return;
    }
    if (req.url === "/23Step/23step/releases/download/v0.3.3/manifest.json") {
      res.statusCode = 302;
      res.setHeader("Location", "/cdn/objects/manifest-blob-123");
      res.end();
      return;
    }
    if (req.url === "/cdn/objects/manifest-blob-123") {
      res.setHeader("Content-Type", "application/json");
      res.end(manifestBody);
      return;
    }
    if (req.url === "/23Step/23step/releases/download/v0.3.3/manifest.json.sig") {
      res.statusCode = 302;
      res.setHeader("Location", "/cdn/objects/sig-blob-123");
      res.end();
      return;
    }
    if (req.url === "/cdn/objects/sig-blob-123") {
      res.setHeader("Content-Type", "text/plain");
      res.end(sigHex);
      return;
    }
    if (req.url === "/23Step/23step/releases/download/v0.3.3/23step-overlay_0.3.3_app.tar.gz") {
      res.statusCode = 302;
      res.setHeader("Location", "/cdn/objects/overlay-app-123");
      res.end();
      return;
    }
    if (req.url === "/cdn/objects/overlay-app-123") {
      res.end(versionedBytes);
      return;
    }
    res.statusCode = 404;
    res.end("not found");
  });

  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  t.after(() => server.close());
  serverPort = server.address().port;

  const prevTarget = process.env.STEP23_OVERLAY_APP_TARGET;
  process.env.STEP23_OVERLAY_APP_TARGET = installedAppDir;
  t.after(() => {
    if (prevTarget === undefined) delete process.env.STEP23_OVERLAY_APP_TARGET;
    else process.env.STEP23_OVERLAY_APP_TARGET = prevTarget;
  });

  let relaunched = false;
  const updater = createOverlayUpdater({
    appDir: installedAppDir,
    userDataDir: path.join(tmp, "userdata"),
    isPackaged: true,
    platform: "linux",
    arch: "x64",
    getUpdateUrl: () => `http://127.0.0.1:${serverPort}/23Step/23step/releases/latest/download`,
    isAutoUpdateEnabled: () => true,
    onRelaunch: () => {
      relaunched = true;
    },
  });

  const snap = await updater.checkForUpdates({ download: true, applyNow: true });
  assert.equal(snap.state, "up_to_date");
  assert.equal(relaunched, true);
  assert.match(fs.readFileSync(path.join(installedAppDir, "main.js"), "utf8"), /v0\.3\.3 from github/);
  assert.ok(
    requestedPaths.includes("/23Step/23step/releases/download/v0.3.3/manifest.json.sig"),
    `expected signature pinned to resolved v0.3.3 tag, saw: ${requestedPaths.join(", ")}`
  );
  assert.equal(
    requestedPaths.some((p) => p.endsWith(".sha256")),
    false,
    `GitHub Releases feed should not probe nonexistent .sha256 sidecars, saw: ${requestedPaths.join(", ")}`
  );
});

test("updater detects external Homebrew on-disk ASAR upgrade and stages Restart to Apply without mutating bundle", async (t) => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "overlay-external-disk-upgrade-"));
  t.after(() => fs.rmSync(tmp, { recursive: true, force: true }));

  const fakeAppsDir = path.join(tmp, "Applications");
  const caskroomDir = path.join(tmp, "Caskroom", "23step-overlay");
  const macApp = path.join(fakeAppsDir, "23step Overlay.app");
  const macExe = path.join(macApp, "Contents", "MacOS", "23step Overlay");
  const resDir = path.join(macApp, "Contents", "Resources");
  const bootMetaDir = path.join(tmp, "running-in-memory-meta");
  fs.mkdirSync(path.dirname(macExe), { recursive: true });
  fs.mkdirSync(resDir, { recursive: true });
  fs.mkdirSync(caskroomDir, { recursive: true });
  fs.mkdirSync(bootMetaDir, { recursive: true });
  fs.writeFileSync(macExe, "fake-bin");

  // Running process booted with 0.3.2 in memory (simulating cached ASAR FD).
  fs.writeFileSync(path.join(bootMetaDir, "package.json"), JSON.stringify({ version: "0.3.2" }));
  fs.writeFileSync(
    path.join(bootMetaDir, "build-info.json"),
    JSON.stringify({
      version: "0.3.2",
      commit: "cc8faaa",
      electron_version: "45.5.0",
      app_sha256: "a".repeat(64),
    })
  );
  fs.writeFileSync(path.join(bootMetaDir, "main.js"), "// 0.3.2\n");
  const asarPath = path.join(resDir, "app.asar");
  createAsarFromDir(bootMetaDir, asarPath);

  let networkCalls = 0;
  const server = http.createServer((_req, res) => {
    networkCalls += 1;
    res.statusCode = 500;
    res.end("unexpected network call");
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  t.after(() => server.close());

  const { diskFs } = makeElectronAsarGuardedFs();
  let relaunchPlan = null;
  const updater = createOverlayUpdater({
    appDir: bootMetaDir,
    resourcesPath: resDir,
    execPath: macExe,
    userDataDir: path.join(tmp, "userdata"),
    isPackaged: true,
    platform: "darwin",
    arch: "arm64",
    diskFs,
    homebrewAppsDir: fakeAppsDir,
    homebrewCaskroomDirs: [caskroomDir],
    getUpdateUrl: () => `http://127.0.0.1:${server.address().port}/releases/latest/download`,
    isAutoUpdateEnabled: () => true,
    onRelaunch: (plan) => {
      relaunchPlan = plan;
    },
  });

  // Before brew upgrade: on-disk ASAR matches running 0.3.2 -> no external restart yet.
  assert.equal(updater.checkExternalDiskUpdate(), false);
  assert.equal(updater.hasStagedUpdate(), false);

  // Simulate `brew update && brew upgrade --cask 23step-overlay` replacing app.asar on disk with 0.3.3
  // while the running process still holds bootMetaDir (0.3.2) in memory.
  const upgradedStage = path.join(tmp, "upgraded-0.3.3");
  fs.mkdirSync(upgradedStage, { recursive: true });
  fs.writeFileSync(path.join(upgradedStage, "package.json"), JSON.stringify({ version: "0.3.3" }));
  fs.writeFileSync(
    path.join(upgradedStage, "build-info.json"),
    JSON.stringify({
      version: "0.3.3",
      commit: "ed72e0e",
      electron_version: "45.5.0",
      app_sha256: "b".repeat(64),
    })
  );
  fs.writeFileSync(path.join(upgradedStage, "main.js"), "// 0.3.3\n");
  createAsarFromDir(upgradedStage, asarPath);

  const onDisk = readOnDiskBuildInfo({ usesAsar: true, appAsarPath: asarPath, macAppBundle: macApp }, diskFs);
  assert.equal(onDisk.version, "0.3.3");
  assert.equal(onDisk.commit, "ed72e0e");
  assert.equal(isNewerOnDiskInstall({ version: "0.3.2", commit: "cc8faaa", hasBuildInfo: true }, onDisk), true);
  assert.equal(isNewerOnDiskInstall({ version: "0.3.3", commit: "ed72e0e", hasBuildInfo: true }, onDisk), false);

  // Clicking "Check for Updates" detects the on-disk upgrade without network calls
  // and surfaces state="ready" for the Restart to Apply button.
  const snap = await updater.checkForUpdates({ download: true, applyNow: true });
  assert.equal(networkCalls, 0);
  assert.equal(snap.state, "ready");
  assert.equal(snap.currentVersion, "0.3.2");
  assert.equal(snap.availableVersion, "0.3.3");
  assert.equal(snap.availableCommit, "ed72e0e");
  assert.match(snap.detail, /installed on disk.*restart to apply/i);
  assert.equal(updater.hasStagedUpdate(), true);
  assert.equal(relaunchPlan, null, "external disk upgrade should wait for user click on Restart to Apply");

  // Clicking "Restart to Apply" invokes onRelaunch with external_restart and preserves disk bundle.
  const applied = updater.applyStagedUpdate({ relaunch: true });
  assert.equal(applied, true);
  assert.deepEqual(relaunchPlan, {
    kind: "external_restart",
    bundleTargetDir: macApp,
  });
  assert.equal(readAsarFile(asarPath, "main.js").toString("utf8"), "// 0.3.3\n");
});

test("normalizeReleaseKey, buildReleaseNotesUrl, and shouldPromptForUpdate gate popups by skip and session dismissal", () => {
  assert.equal(normalizeReleaseKey("v0.3.8", "abc1234"), "0.3.8");
  assert.equal(normalizeReleaseKey("0.3.8+abc1234", "abc1234"), "0.3.8");
  assert.equal(normalizeReleaseKey("", "abc1234"), "abc1234");
  assert.equal(normalizeReleaseKey("0.0.0", "abc1234"), "abc1234");

  assert.equal(
    buildReleaseNotesUrl("0.3.8"),
    "https://github.com/23Step/23step/releases/tag/v0.3.8"
  );
  assert.equal(
    buildReleaseNotesUrl("dev"),
    "https://github.com/23Step/23step/releases/latest"
  );

  const readySnap = {
    state: "ready",
    availableVersion: "0.3.8",
    availableCommit: "abc1234",
    releaseKey: "0.3.8",
  };
  assert.equal(shouldPromptForUpdate(readySnap, "", ""), true);
  assert.equal(shouldPromptForUpdate(readySnap, "0.3.8", ""), false, "skipped version must not prompt");
  assert.equal(shouldPromptForUpdate(readySnap, "v0.3.8", ""), false, "v-prefixed skip must match");
  assert.equal(shouldPromptForUpdate(readySnap, "", "0.3.8"), false, "session-dismissed version must not re-prompt");
  assert.equal(shouldPromptForUpdate(readySnap, "0.3.7", ""), true, "skipping an older version still prompts for a newer release");
  assert.equal(
    shouldPromptForUpdate({ ...readySnap, state: "available" }, "", ""),
    true
  );
  assert.equal(
    shouldPromptForUpdate({ ...readySnap, state: "skipped" }, "", ""),
    false
  );
  assert.equal(
    shouldPromptForUpdate({ ...readySnap, state: "up_to_date" }, "", ""),
    false
  );
  assert.equal(
    shouldPromptForUpdate({ ...readySnap, state: "dev_mode" }, "", ""),
    false
  );
});

test("updater waits for prompt confirmation, skips skipped releases on background polls, and prompts again on newer releases", async (t) => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "overlay-skip-prompt-test-"));
  t.after(() => fs.rmSync(tmp, { recursive: true, force: true }));

  const installedAppDir = path.join(tmp, "Resources", "app");
  fs.mkdirSync(installedAppDir, { recursive: true });
  fs.writeFileSync(
    path.join(installedAppDir, "package.json"),
    JSON.stringify({ name: "23step-desktop-overlay", version: "0.3.7" })
  );
  fs.writeFileSync(
    path.join(installedAppDir, "build-info.json"),
    JSON.stringify({ version: "0.3.7", commit: "7777777", electron_version: "35.7.5" })
  );
  fs.writeFileSync(path.join(installedAppDir, "main.js"), "// v0.3.7\n");

  const tgz38 = makeAppTarGz(tmp, "0.3.8", "8888888");
  const sha38 = sha256Hex(tgz38);
  const tgz39 = makeAppTarGz(tmp, "0.3.9", "9999999");
  const sha39 = sha256Hex(tgz39);

  let currentRelease = { version: "0.3.8", commit: "8888888", bytes: tgz38, sha: sha38 };
  let downloadCount = 0;

  const server = http.createServer((req, res) => {
    if (req.url === "/dist/manifest.json") {
      res.setHeader("Content-Type", "application/json");
      res.end(
        JSON.stringify({
          version: currentRelease.version,
          commit: currentRelease.commit,
          electron_version: "35.7.5",
          assets: {
            [APP_PAYLOAD_ASSET]: {
              sha256: currentRelease.sha,
              size: currentRelease.bytes.length,
              version: currentRelease.version,
              commit: currentRelease.commit,
              electron_version: "35.7.5",
              url: `/dist/${APP_PAYLOAD_ASSET}`,
            },
          },
        })
      );
      return;
    }
    if (req.url === `/dist/${APP_PAYLOAD_ASSET}.sha256`) {
      res.end(`${currentRelease.sha}  ${APP_PAYLOAD_ASSET}\n`);
      return;
    }
    if (req.url === `/dist/${APP_PAYLOAD_ASSET}`) {
      downloadCount += 1;
      res.end(currentRelease.bytes);
      return;
    }
    res.statusCode = 404;
    res.end("not found");
  });

  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  t.after(() => server.close());
  const apiUrl = `http://127.0.0.1:${server.address().port}`;

  const prevTarget = process.env.STEP23_OVERLAY_APP_TARGET;
  process.env.STEP23_OVERLAY_APP_TARGET = installedAppDir;
  t.after(() => {
    if (prevTarget === undefined) delete process.env.STEP23_OVERLAY_APP_TARGET;
    else process.env.STEP23_OVERLAY_APP_TARGET = prevTarget;
  });

  let skippedVersion = "";
  let relaunched = false;
  const updater = createOverlayUpdater({
    appDir: installedAppDir,
    userDataDir: path.join(tmp, "userdata"),
    isPackaged: true,
    platform: "linux",
    arch: "x64",
    getApiUrl: () => apiUrl,
    isAutoUpdateEnabled: () => true,
    getSkippedVersion: () => skippedVersion,
    promptBeforeRestart: true,
    canAutoRestartNow: () => true,
    onRelaunch: () => {
      relaunched = true;
    },
  });

  // 1. New release 0.3.8 stages cleanly and waits for prompt (does not silently relaunch).
  const snap38 = await updater.checkForUpdates({ download: true });
  assert.equal(snap38.state, "ready");
  assert.equal(snap38.releaseKey, "0.3.8");
  assert.equal(snap38.releaseNotesUrl, "https://github.com/23Step/23step/releases/tag/v0.3.8");
  assert.equal(updater.hasStagedUpdate(), true);
  assert.equal(downloadCount, 1);
  assert.equal(relaunched, false);
  assert.equal(shouldPromptForUpdate(snap38, skippedVersion, ""), true);

  // 2. User clicks "Skip This Version": staged update is discarded and skipped state emitted.
  skippedVersion = "0.3.8";
  updater.discardStagedUpdate({ reason: "skipped", skippedVersion: "0.3.8" });
  assert.equal(updater.hasStagedUpdate(), false);
  assert.equal(updater.getSnapshot().state, "skipped");
  assert.equal(updater.getSnapshot().skippedVersion, "0.3.8");

  // 3. Subsequent background poll sees 0.3.8 is skipped and performs zero downloads.
  const pollSkipped = await updater.checkForUpdates({ download: true });
  assert.equal(pollSkipped.state, "skipped");
  assert.equal(downloadCount, 1);
  assert.equal(shouldPromptForUpdate(pollSkipped, skippedVersion, ""), false);

  // 4. Manual interactive check bypasses skip so the user can always install a skipped release later.
  const manual38 = await updater.checkForUpdates({ download: true, interactive: true });
  assert.equal(manual38.state, "ready");
  assert.equal(manual38.releaseKey, "0.3.8");
  assert.equal(downloadCount, 2);

  // Discard again and simulate shipping a brand-new release 0.3.9.
  updater.discardStagedUpdate({ reason: "skipped", skippedVersion: "0.3.8" });
  currentRelease = { version: "0.3.9", commit: "9999999", bytes: tgz39, sha: sha39 };

  // 5. Background poll for 0.3.9 ignores the skip of 0.3.8, downloads 0.3.9, and triggers prompt.
  const snap39 = await updater.checkForUpdates({ download: true });
  assert.equal(snap39.state, "ready");
  assert.equal(snap39.releaseKey, "0.3.9");
  assert.equal(downloadCount, 3);
  assert.equal(shouldPromptForUpdate(snap39, skippedVersion, ""), true);
});

test("updateInstalledCliBinary invokes <cli> update --json, forwards custom feeds, and honors STEP23_NO_AUTO_UPDATE", async (t) => {
  if (process.platform === "win32") return;
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "overlay-cli-upd-test-"));
  t.after(() => fs.rmSync(tmp, { recursive: true, force: true }));

  const argsLog = path.join(tmp, "args.log");
  const fakeCli = path.join(tmp, "23step");
  fs.writeFileSync(
    fakeCli,
    `#!/bin/sh
echo "$@" > "${argsLog}"
echo '{"updated":true,"current_version":"0.3.7","remote_version":"0.3.8","services":[{"kind":"serve","action":"restarted"}]}'
`,
    { mode: 0o755 }
  );

  // 1. Default update URL invokes `23step update --json` without redundant --url flag.
  const resDefault = await updateInstalledCliBinary({
    cliBin: fakeCli,
    updateUrl: DEFAULT_UPDATE_URL,
    env: { PATH: process.env.PATH || "/usr/bin:/bin" },
  });
  assert.equal(resDefault.ok, true);
  assert.equal(resDefault.updated, true);
  assert.equal(resDefault.remoteVersion, "0.3.8");
  assert.equal(resDefault.services.length, 1);
  assert.equal(fs.readFileSync(argsLog, "utf8").trim(), "update --json");

  // 2. Custom update URL is forwarded via --url.
  const resCustom = await updateInstalledCliBinary({
    cliBin: fakeCli,
    updateUrl: "https://dev.23step.com/dist",
    env: { PATH: process.env.PATH || "/usr/bin:/bin" },
  });
  assert.equal(resCustom.ok, true);
  assert.equal(
    fs.readFileSync(argsLog, "utf8").trim(),
    "update --json --url https://dev.23step.com/dist"
  );

  // 3. STEP23_NO_AUTO_UPDATE=1 skips cleanly without running the CLI.
  fs.unlinkSync(argsLog);
  const resDisabled = await updateInstalledCliBinary({
    cliBin: fakeCli,
    env: { PATH: process.env.PATH || "/usr/bin:/bin", STEP23_NO_AUTO_UPDATE: "1" },
  });
  assert.equal(resDisabled.skipped, true);
  assert.equal(fs.existsSync(argsLog), false);

  // 4. Missing CLI binary fails soft without throwing.
  const resMissing = await updateInstalledCliBinary({
    cliBin: path.join(tmp, "does-not-exist"),
  });
  assert.equal(resMissing.skipped, true);
  assert.equal(resMissing.reason, "cli_not_found");
});

test("updater auto-applies staged updates when idle via async onAutoApply without prompting", async (t) => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "overlay-auto-apply-test-"));
  t.after(() => fs.rmSync(tmp, { recursive: true, force: true }));

  const installedAppDir = path.join(tmp, "Resources", "app");
  fs.mkdirSync(installedAppDir, { recursive: true });
  fs.writeFileSync(
    path.join(installedAppDir, "package.json"),
    JSON.stringify({ name: "23step-desktop-overlay", version: "0.4.2" })
  );
  fs.writeFileSync(
    path.join(installedAppDir, "build-info.json"),
    JSON.stringify({ version: "0.4.2", commit: "4242424", electron_version: "35.7.5" })
  );
  fs.writeFileSync(path.join(installedAppDir, "main.js"), "// v0.4.2\n");

  const tgz43 = makeAppTarGz(tmp, "0.4.3", "4343434");
  const sha43 = sha256Hex(tgz43);

  const server = http.createServer((req, res) => {
    if (req.url === "/dist/manifest.json") {
      res.setHeader("Content-Type", "application/json");
      res.end(
        JSON.stringify({
          version: "0.4.3",
          commit: "4343434",
          electron_version: "35.7.5",
          assets: {
            [APP_PAYLOAD_ASSET]: {
              sha256: sha43,
              size: tgz43.length,
              version: "0.4.3",
              commit: "4343434",
              electron_version: "35.7.5",
              url: `/dist/${APP_PAYLOAD_ASSET}`,
            },
          },
        })
      );
      return;
    }
    if (req.url === `/dist/${APP_PAYLOAD_ASSET}.sha256`) {
      res.end(`${sha43}  ${APP_PAYLOAD_ASSET}\n`);
      return;
    }
    if (req.url === `/dist/${APP_PAYLOAD_ASSET}`) {
      res.end(tgz43);
      return;
    }
    res.statusCode = 404;
    res.end("not found");
  });

  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  t.after(() => server.close());
  const apiUrl = `http://127.0.0.1:${server.address().port}`;

  const prevTarget = process.env.STEP23_OVERLAY_APP_TARGET;
  process.env.STEP23_OVERLAY_APP_TARGET = installedAppDir;
  t.after(() => {
    if (prevTarget === undefined) delete process.env.STEP23_OVERLAY_APP_TARGET;
    else process.env.STEP23_OVERLAY_APP_TARGET = prevTarget;
  });

  let idle = false;
  let autoApplyCalls = 0;
  let relaunchedPlan = null;
  let updater = null;
  updater = createOverlayUpdater({
    appDir: installedAppDir,
    userDataDir: path.join(tmp, "userdata"),
    isPackaged: true,
    platform: "linux",
    arch: "x64",
    getApiUrl: () => apiUrl,
    isAutoUpdateEnabled: () => true,
    promptBeforeRestart: false,
    idleApplyDelayMs: 60,
    canAutoRestartNow: () => idle,
    onAutoApply: async () => {
      autoApplyCalls += 1;
      await new Promise((r) => setTimeout(r, 15));
      return updater.applyStagedUpdate({ relaunch: true });
    },
    onRelaunch: (plan) => {
      relaunchedPlan = plan;
    },
  });

  // 1. Update stages while user is interacting (idle=false) and does not restart yet.
  const snap = await updater.checkForUpdates({ download: true });
  assert.equal(snap.state, "ready");
  assert.equal(updater.hasStagedUpdate(), true);
  await new Promise((r) => setTimeout(r, 110));
  assert.equal(autoApplyCalls, 0);
  assert.equal(relaunchedPlan, null);

  // 2. Becoming non-idle before the delay expires cancels the pending restart.
  idle = true;
  updater.notifyIdleStateChanged();
  await new Promise((r) => setTimeout(r, 20));
  idle = false;
  updater.notifyIdleStateChanged();
  await new Promise((r) => setTimeout(r, 90));
  assert.equal(autoApplyCalls, 0);
  assert.equal(relaunchedPlan, null);

  // 3. Repeated idle notifications while already idle do not starve/reset the timer.
  idle = true;
  updater.notifyIdleStateChanged();
  const heartbeat = setInterval(() => {
    updater.notifyIdleStateChanged();
  }, 15);
  t.after(() => clearInterval(heartbeat));

  await new Promise((r) => setTimeout(r, 140));
  clearInterval(heartbeat);

  assert.equal(autoApplyCalls, 1);
  assert.ok(relaunchedPlan, "expected automatic relaunch once idle");
  assert.equal(relaunchedPlan.kind, "app_payload");
  assert.equal(updater.hasStagedUpdate(), false);
  assert.equal(updater.getSnapshot().state, "up_to_date");
  assert.match(fs.readFileSync(path.join(installedAppDir, "main.js"), "utf8"), /0\.4\.3/);
});

test("updater surfaces async onAutoApply rejections as error state", async (t) => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "overlay-auto-apply-err-test-"));
  t.after(() => fs.rmSync(tmp, { recursive: true, force: true }));

  const bootMetaDir = path.join(tmp, "boot-meta");
  const installedAppDir = path.join(tmp, "Resources", "app");
  fs.mkdirSync(bootMetaDir, { recursive: true });
  fs.mkdirSync(installedAppDir, { recursive: true });
  fs.writeFileSync(path.join(bootMetaDir, "package.json"), JSON.stringify({ version: "0.4.2" }));
  fs.writeFileSync(
    path.join(bootMetaDir, "build-info.json"),
    JSON.stringify({ version: "0.4.2", commit: "4242424", electron_version: "35.7.5" })
  );
  fs.writeFileSync(path.join(installedAppDir, "package.json"), JSON.stringify({ version: "0.4.3" }));
  fs.writeFileSync(
    path.join(installedAppDir, "build-info.json"),
    JSON.stringify({ version: "0.4.3", commit: "4343434", electron_version: "35.7.5" })
  );

  const prevTarget = process.env.STEP23_OVERLAY_APP_TARGET;
  process.env.STEP23_OVERLAY_APP_TARGET = installedAppDir;
  t.after(() => {
    if (prevTarget === undefined) delete process.env.STEP23_OVERLAY_APP_TARGET;
    else process.env.STEP23_OVERLAY_APP_TARGET = prevTarget;
  });

  const updater = createOverlayUpdater({
    appDir: bootMetaDir,
    userDataDir: path.join(tmp, "userdata"),
    isPackaged: true,
    platform: "linux",
    arch: "x64",
    isAutoUpdateEnabled: () => true,
    promptBeforeRestart: false,
    idleApplyDelayMs: 25,
    canAutoRestartNow: () => true,
    onAutoApply: async () => {
      throw new Error("simulated apply failure");
    },
  });

  assert.equal(updater.checkExternalDiskUpdate(), true);
  assert.equal(updater.getSnapshot().state, "ready");
  await new Promise((r) => setTimeout(r, 80));
  assert.equal(updater.getSnapshot().state, "error");
  assert.match(updater.getSnapshot().detail, /simulated apply failure/);
});

test("checkExternalDiskUpdate auto-restarts silently when idle and autoUpdate is enabled", async (t) => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "overlay-ext-auto-restart-test-"));
  t.after(() => fs.rmSync(tmp, { recursive: true, force: true }));

  const bootMetaDir = path.join(tmp, "boot-meta");
  const installedAppDir = path.join(tmp, "Resources", "app");
  fs.mkdirSync(bootMetaDir, { recursive: true });
  fs.mkdirSync(installedAppDir, { recursive: true });
  fs.writeFileSync(path.join(bootMetaDir, "package.json"), JSON.stringify({ version: "0.4.2" }));
  fs.writeFileSync(
    path.join(bootMetaDir, "build-info.json"),
    JSON.stringify({ version: "0.4.2", commit: "4242424", electron_version: "35.7.5" })
  );
  fs.writeFileSync(path.join(installedAppDir, "package.json"), JSON.stringify({ version: "0.4.3" }));
  fs.writeFileSync(
    path.join(installedAppDir, "build-info.json"),
    JSON.stringify({ version: "0.4.3", commit: "4343434", electron_version: "35.7.5" })
  );

  const prevTarget = process.env.STEP23_OVERLAY_APP_TARGET;
  process.env.STEP23_OVERLAY_APP_TARGET = installedAppDir;
  t.after(() => {
    if (prevTarget === undefined) delete process.env.STEP23_OVERLAY_APP_TARGET;
    else process.env.STEP23_OVERLAY_APP_TARGET = prevTarget;
  });

  // Auto-update disabled: stages external restart but does not relaunch automatically.
  let disabledRelaunched = false;
  const updaterDisabled = createOverlayUpdater({
    appDir: bootMetaDir,
    userDataDir: path.join(tmp, "userdata-off"),
    isPackaged: true,
    platform: "linux",
    arch: "x64",
    isAutoUpdateEnabled: () => false,
    promptBeforeRestart: false,
    idleApplyDelayMs: 25,
    canAutoRestartNow: () => true,
    onRelaunch: () => {
      disabledRelaunched = true;
    },
  });
  assert.equal(updaterDisabled.checkExternalDiskUpdate(), true);
  await new Promise((r) => setTimeout(r, 70));
  assert.equal(disabledRelaunched, false);
  assert.equal(updaterDisabled.hasStagedUpdate(), true);

  // Auto-update enabled: relaunches silently into the upgraded on-disk build.
  let relaunchPlan = null;
  const updaterEnabled = createOverlayUpdater({
    appDir: bootMetaDir,
    userDataDir: path.join(tmp, "userdata-on"),
    isPackaged: true,
    platform: "linux",
    arch: "x64",
    isAutoUpdateEnabled: () => true,
    promptBeforeRestart: false,
    idleApplyDelayMs: 25,
    canAutoRestartNow: () => true,
    onRelaunch: (plan) => {
      relaunchPlan = plan;
    },
  });
  assert.equal(updaterEnabled.checkExternalDiskUpdate(), true);
  await new Promise((r) => setTimeout(r, 80));
  assert.ok(relaunchPlan);
  assert.equal(relaunchPlan.kind, "external_restart");
  assert.equal(updaterEnabled.getSnapshot().state, "up_to_date");
});

test("auto-update relaunch never forwards --open-settings or opens settings window", () => {
  assert.deepEqual(
    buildRelaunchArgs([
      "/Applications/23step Overlay.app/Contents/MacOS/23step Overlay",
      "--open-settings",
      "--opened-at-login",
      "--api=https://api.23step.com",
      "-psn_0_12345",
      "--relaunching",
    ]),
    ["--api=https://api.23step.com", "--relaunching"]
  );
  assert.deepEqual(buildRelaunchArgs(["electron"]), ["--relaunching"]);

  // Auto-update relaunch and OS login relaunch suppress Settings in all cases, including
  // unauthenticated sessions, local loopback mode, and upgrades passing --open-settings.
  assert.equal(
    shouldOpenSettingsOnLaunch({ token: "", allowLocalNoAuth: false, openSettings: false, relaunching: true }),
    false
  );
  assert.equal(
    shouldOpenSettingsOnLaunch({ token: "", allowLocalNoAuth: false, openSettings: false, relaunching: false, openedAtLogin: true }),
    false
  );
  assert.equal(
    shouldOpenSettingsOnLaunch({ token: "", allowLocalNoAuth: false, openSettings: true, relaunching: false, openedAtLogin: true }),
    false
  );
  assert.equal(
    shouldOpenSettingsOnLaunch({ token: "", allowLocalNoAuth: true, openSettings: false, relaunching: true }),
    false
  );
  assert.equal(
    shouldOpenSettingsOnLaunch({ token: "st_abc", allowLocalNoAuth: false, openSettings: true, relaunching: true }),
    false
  );

  // Normal launches keep first-run onboarding and explicit --open-settings intact,
  // while skipping Settings when connected to a loopback local server without a token.
  assert.equal(
    shouldOpenSettingsOnLaunch({ token: "", allowLocalNoAuth: false, openSettings: false, relaunching: false }),
    true
  );
  assert.equal(
    shouldOpenSettingsOnLaunch({ token: "", allowLocalNoAuth: true, openSettings: false, relaunching: false }),
    false
  );
  assert.equal(
    shouldOpenSettingsOnLaunch({ token: "st_abc", allowLocalNoAuth: false, openSettings: false, relaunching: false }),
    false
  );
  assert.equal(
    shouldOpenSettingsOnLaunch({ token: "st_abc", allowLocalNoAuth: false, openSettings: true, relaunching: false }),
    true
  );
  assert.equal(
    shouldOpenSettingsOnLaunch({ token: "", allowLocalNoAuth: true, openSettings: true, relaunching: false }),
    true
  );

  const mainSrc = fs.readFileSync(path.join(__dirname, "..", "main.js"), "utf8");
  assert.match(mainSrc, /buildRelaunchArgs\(process\.argv\)/);
  assert.match(mainSrc, /shouldOpenSettingsOnLaunch\(/);
  assert.doesNotMatch(mainSrc, /hadSettingsOpen/);
});
