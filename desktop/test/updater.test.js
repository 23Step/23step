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
  cleanHostname,
  resolveLocalHostname,
} = require("../updater");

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
