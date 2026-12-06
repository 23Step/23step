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
  createAsarFromDir,
  readAsarHeader,
  readAsarFile,
} = require("../scripts/asar-pack");
const {
  FUSE_SENTINEL,
  flipElectronFuses,
  patchMacInfoPlist,
  isMachOBinary,
  collectMacSigningPlan,
} = require("../scripts/package-dist");
const {
  encryptToken,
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
  computeDockDragPlacement,
  computeOverlayWindowBounds,
  sanitizeDockDisplayId,
  normalizeDisplays,
  resolveOverlayDisplay,
  computeNextDisplayId,
  computeDisplayMapLayout,
} = require("../token-store");
const {
  startBrowserOAuthLogin,
  getFreshOAuthToken,
  readOAuthProfile,
} = require("../oauth-store");
const {
  createOverlayUpdater,
  verifyManifestSignature,
  isAllowedUpdateUrl,
  APP_PAYLOAD_ASSET,
} = require("../updater");

function sha256Hex(buf) {
  return crypto.createHash("sha256").update(buf).digest("hex");
}

function makeEd25519KeypairHex() {
  const { publicKey, privateKey } = crypto.generateKeyPairSync("ed25519");
  const spki = publicKey.export({ format: "der", type: "spki" });
  const rawPubHex = spki.subarray(spki.length - 32).toString("hex");
  return { rawPubHex, privateKey };
}

test("ASAR packer builds integrity-verified archives and round-trips nested files", (t) => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "asar-pack-test-"));
  t.after(() => fs.rmSync(tmp, { recursive: true, force: true }));

  const src = path.join(tmp, "app");
  fs.mkdirSync(path.join(src, "assets"), { recursive: true });
  fs.writeFileSync(path.join(src, "main.js"), "console.log('hello');\n");
  fs.writeFileSync(path.join(src, "empty.txt"), "");
  fs.writeFileSync(path.join(src, "assets", "icon.png"), Buffer.from([137, 80, 78, 71, 1, 2, 3]));

  const outAsar = path.join(tmp, "app.asar");
  const info = createAsarFromDir(src, outAsar);
  assert.equal(info.fileCount, 3);
  assert.match(info.headerHash, /^[0-9a-f]{64}$/);

  const parsed = readAsarHeader(outAsar);
  assert.equal(parsed.headerHash, info.headerHash);
  assert.equal(readAsarFile(outAsar, "main.js").toString("utf8"), "console.log('hello');\n");
  assert.equal(readAsarFile(outAsar, "empty.txt").length, 0);
  assert.deepEqual(
    readAsarFile(outAsar, "assets/icon.png"),
    Buffer.from([137, 80, 78, 71, 1, 2, 3])
  );
  assert.equal(parsed.header.files["main.js"].integrity.algorithm, "SHA256");
  assert.equal(parsed.header.files["main.js"].integrity.blocks.length, 1);

  // Tampering with a byte inside the ASAR payload triggers SHA-256 integrity mismatch.
  const raw = fs.readFileSync(outAsar);
  raw[raw.length - 1] ^= 0xff;
  const tampered = path.join(tmp, "tampered.asar");
  fs.writeFileSync(tampered, raw);
  assert.throws(
    () => readAsarFile(tampered, "main.js"),
    /integrity mismatch/i
  );
});

test("flipElectronFuses hardens all Electron security fuses and patchMacInfoPlist embeds ElectronAsarIntegrity", (t) => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "fuses-plist-test-"));
  t.after(() => fs.rmSync(tmp, { recursive: true, force: true }));

  // Build synthetic binary containing the official Electron fuse wire sentinel + version 1 + 8 fuses.
  const binPath = path.join(tmp, "Electron");
  const header = Buffer.from("FAKE-ELECTRON-BIN-");
  const wire = Buffer.concat([
    FUSE_SENTINEL,
    Buffer.from([1, 8]),
    Buffer.from("10110001", "ascii"),
  ]);
  fs.writeFileSync(binPath, Buffer.concat([header, wire, Buffer.from("-TAIL")]));

  assert.equal(
    flipElectronFuses(binPath, { enableAsarIntegrity: true, onlyLoadAppFromAsar: true }),
    true
  );
  const patched = fs.readFileSync(binPath);
  const offset = patched.indexOf(FUSE_SENTINEL) + FUSE_SENTINEL.length + 2;
  const bits = patched.subarray(offset, offset + 6).toString("ascii");
  // 0:RunAsNode=0, 1:CookieEnc=1, 2:NodeOptions=0, 3:InspectArgs=0, 4:AsarIntegrity=1, 5:OnlyAsar=1
  assert.equal(bits, "010011");

  const plistPath = path.join(tmp, "Info.plist");
  fs.writeFileSync(
    plistPath,
    `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
\t<key>CFBundleExecutable</key>
\t<string>Electron</string>
\t<key>ElectronAsarIntegrity</key>
\t<dict>
\t\t<key>Resources/default_app.asar</key>
\t\t<dict>
\t\t\t<key>algorithm</key>
\t\t\t<string>SHA256</string>
\t\t\t<key>hash</key>
\t\t\t<string>oldhash</string>
\t\t</dict>
\t</dict>
</dict>
</plist>
`
  );

  const hash = "a".repeat(64);
  patchMacInfoPlist(plistPath, { version: "0.2.0", commit: "abc1234", asarHeaderHash: hash });
  const xml = fs.readFileSync(plistPath, "utf8");
  assert.match(xml, /<key>ElectronAsarIntegrity<\/key>/);
  assert.match(xml, /<key>Resources\/app\.asar<\/key>/);
  assert.match(xml, new RegExp(`<string>${hash}</string>`));
  assert.doesNotMatch(xml, /oldhash/);
});

test("token-store encrypts API tokens via safeStorage, migrates legacy plaintext, and blocks unsafe URLs", () => {
  const mockSafeStorage = {
    isEncryptionAvailable: () => true,
    encryptString: (s) => Buffer.from("ENC:" + s, "utf8"),
    decryptString: (b) => {
      const str = b.toString("utf8");
      assert.ok(str.startsWith("ENC:"));
      return str.slice(4);
    },
  };

  const saved = serializeConfig(
    {
      apiUrl: "https://api.23step.com",
      appUrl: "https://app.23step.com",
      token: "st_secret_key_value_1234",
      preferences: { autoUpdate: true },
    },
    mockSafeStorage
  );
  assert.equal(saved.token, undefined, "plaintext token must not be written when safeStorage is available");
  assert.equal(saved.tokenStorage, "safeStorage");
  assert.ok(saved.tokenEnc);

  const dec = decryptToken(saved, mockSafeStorage);
  assert.equal(dec.token, "st_secret_key_value_1234");
  assert.equal(dec.storage, "safeStorage");
  assert.equal(dec.shouldMigrate, false);

  // Legacy plaintext config is decrypted and flagged for automatic Keychain migration.
  const legacy = decryptToken({ token: "st_legacy_plain_5678" }, mockSafeStorage);
  assert.equal(legacy.token, "st_legacy_plain_5678");
  assert.equal(legacy.shouldMigrate, true);

  // Headless fallback without safeStorage still preserves token cleanly.
  const fallback = encryptToken("st_headless_9999", { isEncryptionAvailable: () => false });
  assert.equal(fallback.token, "st_headless_9999");
  assert.equal(fallback.tokenStorage, "plaintext");

  // External URL validation allows https and loopback http, rejects javascript/file/remote http.
  assert.equal(isAllowedExternalUrl("https://app.23step.com/app/steps"), "https://app.23step.com/app/steps");
  assert.equal(isAllowedExternalUrl("/app/dashboard", "https://app.23step.com"), "https://app.23step.com/app/dashboard");
  assert.equal(isAllowedExternalUrl("http://127.0.0.1:8080/app"), "http://127.0.0.1:8080/app");
  assert.equal(isAllowedExternalUrl("http://evil.example.com/phish"), "");
  assert.equal(isAllowedExternalUrl("javascript:alert(1)"), "");
  assert.equal(isAllowedExternalUrl("file:///etc/passwd"), "");
  assert.equal(isAllowedExternalUrl("//evil.example.com/x"), "");
  assert.equal(isLoopbackHost("127.0.0.1"), true);
  assert.equal(isLoopbackHost("0.0.0.0"), false);
  assert.equal(isAllowedUpdateUrl(new URL("https://api.23step.com/dist/manifest.json")), true);
  assert.equal(isAllowedUpdateUrl(new URL("http://api.23step.com/dist/manifest.json")), false);
  assert.equal(isAllowedUpdateUrl(new URL("http://127.0.0.1:9999/dist/manifest.json")), true);
});

test("updater enforces Ed25519 manifest signatures when pinned and rejects tampered/missing signatures", async (t) => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "overlay-sig-test-"));
  t.after(() => fs.rmSync(tmp, { recursive: true, force: true }));

  const installedAppDir = path.join(tmp, "Resources", "app");
  fs.mkdirSync(installedAppDir, { recursive: true });
  fs.writeFileSync(path.join(installedAppDir, "package.json"), JSON.stringify({ version: "0.1.0" }));
  fs.writeFileSync(
    path.join(installedAppDir, "build-info.json"),
    JSON.stringify({ version: "0.1.0", commit: "1111111", electron_version: "35.7.5" })
  );
  fs.writeFileSync(path.join(installedAppDir, "main.js"), "// v1\n");

  const stage = path.join(tmp, "stage");
  fs.mkdirSync(path.join(stage, "app"), { recursive: true });
  fs.writeFileSync(path.join(stage, "app", "package.json"), JSON.stringify({ version: "0.2.0" }));
  fs.writeFileSync(
    path.join(stage, "app", "build-info.json"),
    JSON.stringify({ version: "0.2.0", commit: "2222222", electron_version: "35.7.5" })
  );
  fs.writeFileSync(path.join(stage, "app", "main.js"), "// v2\n");
  const tgzPath = path.join(tmp, APP_PAYLOAD_ASSET);
  execFileSync("tar", ["-czf", tgzPath, "-C", stage, "app"]);
  const tgzBytes = fs.readFileSync(tgzPath);
  const tgzSha = sha256Hex(tgzBytes);

  const manifestBytes = Buffer.from(
    JSON.stringify({
      version: "0.2.0",
      commit: "2222222",
      electron_version: "35.7.5",
      assets: {
        [APP_PAYLOAD_ASSET]: {
          sha256: tgzSha,
          size: tgzBytes.length,
          version: "0.2.0",
          commit: "2222222",
          electron_version: "35.7.5",
          url: `/dist/${APP_PAYLOAD_ASSET}`,
        },
      },
    })
  );

  const { rawPubHex, privateKey } = makeEd25519KeypairHex();
  const goodSigHex = crypto.sign(null, manifestBytes, privateKey).toString("hex");
  assert.equal(verifyManifestSignature(manifestBytes, goodSigHex, rawPubHex), true);

  let sigMode = "missing";
  const server = http.createServer((req, res) => {
    if (req.url === "/dist/manifest.json") {
      res.setHeader("Content-Type", "application/json");
      res.end(manifestBytes);
      return;
    }
    if (req.url === "/dist/manifest.json.sig") {
      if (sigMode === "missing") {
        res.statusCode = 404;
        res.end("not found");
        return;
      }
      if (sigMode === "bad") {
        res.end("0".repeat(128) + "\n");
        return;
      }
      res.end(goodSigHex + "\n");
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
    manifestPublicKey: rawPubHex,
    getApiUrl: () => apiUrl,
    isAutoUpdateEnabled: () => true,
  });

  // 1. Missing signature fails closed.
  sigMode = "missing";
  const missingSnap = await updater.checkForUpdates({ download: true });
  assert.equal(missingSnap.state, "error");
  assert.match(missingSnap.detail, /signature verification failed/i);

  // 2. Invalid signature fails closed.
  sigMode = "bad";
  const badSnap = await updater.checkForUpdates({ download: true });
  assert.equal(badSnap.state, "error");
  assert.match(badSnap.detail, /signature verification failed/i);

  // 3. Valid Ed25519 signature succeeds.
  sigMode = "good";
  const okSnap = await updater.checkForUpdates({ download: true });
  assert.equal(okSnap.state, "ready");
});

test("signed macOS bundle refuses delta mutation and refuses downgrade to unsigned/ad-hoc bundle", async (t) => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "overlay-mac-signed-test-"));
  t.after(() => fs.rmSync(tmp, { recursive: true, force: true }));

  const macApp = path.join(tmp, "23step Overlay.app");
  const resDir = path.join(macApp, "Contents", "Resources");
  const macExe = path.join(macApp, "Contents", "MacOS", "23step Overlay");
  fs.mkdirSync(path.dirname(macExe), { recursive: true });
  fs.mkdirSync(path.join(resDir, "app"), { recursive: true });
  fs.writeFileSync(macExe, "");
  fs.writeFileSync(path.join(resDir, "app", "package.json"), JSON.stringify({ version: "0.1.0" }));
  fs.writeFileSync(
    path.join(resDir, "app", "build-info.json"),
    JSON.stringify({ version: "0.1.0", commit: "1111111", electron_version: "35.7.5" })
  );

  // Create a fake incoming macOS .zip bundle.
  const zipStage = path.join(tmp, "zip-stage");
  const incomingApp = path.join(zipStage, "23step Overlay.app");
  fs.mkdirSync(path.join(incomingApp, "Contents", "MacOS"), { recursive: true });
  fs.writeFileSync(
    path.join(incomingApp, "Contents", "Info.plist"),
    "<plist><dict><key>CFBundleIdentifier</key><string>com.23step.overlay</string></dict></plist>"
  );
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
          electron_version: "35.7.5",
          assets: {
            [APP_PAYLOAD_ASSET]: {
              sha256: "b".repeat(64),
              size: 100,
              version: "0.2.0",
              commit: "2222222",
              electron_version: "35.7.5",
              url: `/dist/${APP_PAYLOAD_ASSET}`,
            },
            "23step-overlay-darwin-arm64.zip": {
              sha256: zipSha,
              size: zipBytes.length,
              version: "0.2.0",
              commit: "2222222",
              electron_version: "35.7.5",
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

  let incomingSig = "adhoc";
  let verifiedBundles = 0;

  const updater = createOverlayUpdater({
    appDir: path.join(resDir, "app"),
    resourcesPath: resDir,
    userDataDir: path.join(tmp, "userdata"),
    isPackaged: true,
    platform: "darwin",
    arch: "arm64",
    execPath: macExe,
    getApiUrl: () => apiUrl,
    isAutoUpdateEnabled: () => true,
    inspectMacBundleSignature: (bundlePath) =>
      bundlePath === macApp ? "developer_id" : incomingSig,
    verifyMacBundleSignature: () => {
      verifiedBundles += 1;
    },
  });

  // 1. Running app is Developer ID-signed; incoming ad-hoc bundle MUST be rejected.
  incomingSig = "adhoc";
  const downgradeSnap = await updater.checkForUpdates({ download: true });
  assert.equal(downgradeSnap.state, "error");
  assert.match(downgradeSnap.detail, /Refusing to downgrade signed macOS app/i);
  assert.equal(verifiedBundles, 0);

  // 2. Incoming Developer ID-signed bundle is verified strictly and staged as full_bundle.
  incomingSig = "developer_id";
  const okSnap = await updater.checkForUpdates({ download: true });
  assert.equal(okSnap.state, "ready");
  assert.equal(verifiedBundles, 1);
});

test("legacy ad-hoc macOS bundle automatically upgrades to signed full bundle even when commit/app_sha256 already match", async (t) => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "overlay-mac-adhoc-upgrade-test-"));
  t.after(() => fs.rmSync(tmp, { recursive: true, force: true }));

  const sameAppSha = "c".repeat(64);
  const macApp = path.join(tmp, "23step Overlay.app");
  const resDir = path.join(macApp, "Contents", "Resources");
  const macExe = path.join(macApp, "Contents", "MacOS", "23step Overlay");
  fs.mkdirSync(path.dirname(macExe), { recursive: true });
  fs.mkdirSync(path.join(resDir, "app"), { recursive: true });
  fs.writeFileSync(macExe, "");
  fs.writeFileSync(path.join(resDir, "app", "package.json"), JSON.stringify({ version: "0.2.0" }));
  fs.writeFileSync(
    path.join(resDir, "app", "build-info.json"),
    JSON.stringify({
      version: "0.2.0",
      commit: "be68eec",
      electron_version: "35.7.5",
      app_sha256: sameAppSha,
    })
  );

  const zipStage = path.join(tmp, "zip-stage");
  const incomingApp = path.join(zipStage, "23step Overlay.app");
  fs.mkdirSync(path.join(incomingApp, "Contents", "MacOS"), { recursive: true });
  fs.writeFileSync(path.join(incomingApp, "Contents", "MacOS", "23step Overlay"), "");
  fs.writeFileSync(
    path.join(incomingApp, "Contents", "Info.plist"),
    "<plist><dict><key>CFBundleIdentifier</key><string>com.23step.overlay</string></dict></plist>"
  );
  const zipPath = path.join(tmp, "23step-overlay-darwin-arm64.zip");
  if (process.platform === "darwin" && fs.existsSync("/usr/bin/ditto")) {
    execFileSync("/usr/bin/ditto", ["-c", "-k", "--keepParent", incomingApp, zipPath]);
  } else {
    execFileSync("zip", ["-rq", zipPath, "23step Overlay.app"], { cwd: zipStage });
  }
  const zipBytes = fs.readFileSync(zipPath);
  const zipSha = sha256Hex(zipBytes);

  let manifestAdvertisesSigned = false;
  const server = http.createServer((req, res) => {
    if (req.url === "/dist/manifest.json") {
      res.setHeader("Content-Type", "application/json");
      res.end(
        JSON.stringify({
          version: "0.2.0",
          commit: "be68eec",
          electron_version: "35.7.5",
          assets: {
            [APP_PAYLOAD_ASSET]: {
              sha256: sameAppSha,
              size: 100,
              version: "0.2.0",
              commit: "be68eec",
              electron_version: "35.7.5",
              url: `/dist/${APP_PAYLOAD_ASSET}`,
            },
            "23step-overlay-darwin-arm64.zip": {
              sha256: zipSha,
              size: zipBytes.length,
              version: "0.2.0",
              commit: "be68eec",
              electron_version: "35.7.5",
              signed: manifestAdvertisesSigned,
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

  let incomingSig = "adhoc";
  let verifiedBundles = 0;
  let relaunchArg = null;

  const updater = createOverlayUpdater({
    appDir: path.join(resDir, "app"),
    resourcesPath: resDir,
    userDataDir: path.join(tmp, "userdata"),
    isPackaged: true,
    platform: "darwin",
    arch: "arm64",
    execPath: macExe,
    getApiUrl: () => apiUrl,
    isAutoUpdateEnabled: () => true,
    inspectMacBundleSignature: (bundlePath) =>
      bundlePath === macApp ? "adhoc" : incomingSig,
    verifyMacBundleSignature: () => {
      verifiedBundles += 1;
    },
    onRelaunch: (plan) => {
      relaunchArg = plan;
    },
  });

  // 1. When manifest does NOT advertise a signed macOS bundle, matching app_sha256 stays up_to_date.
  manifestAdvertisesSigned = false;
  const upToDateSnap = await updater.checkForUpdates({ download: true });
  assert.equal(upToDateSnap.state, "up_to_date");
  assert.equal(verifiedBundles, 0);

  // 2. When manifest advertises signed: true but incoming zip is still ad-hoc, fail closed (no loop).
  manifestAdvertisesSigned = true;
  incomingSig = "adhoc";
  const badSigSnap = await updater.checkForUpdates({ download: true });
  assert.equal(badSigSnap.state, "error");
  assert.match(badSigSnap.detail, /advertised a signed release/i);
  assert.equal(verifiedBundles, 0);

  // 3. When manifest advertises signed: true and incoming zip is Developer ID-signed, upgrade & verify.
  incomingSig = "developer_id";
  const readySnap = await updater.checkForUpdates({ download: true });
  assert.equal(readySnap.state, "ready");
  assert.equal(verifiedBundles, 1);

  assert.equal(updater.applyStagedUpdate({ relaunch: true }), true);
  assert.deepEqual(relaunchArg, { kind: "full_bundle", bundleTargetDir: macApp });
});

test("collectMacSigningPlan discovers nested Mach-O libraries, frameworks, and helper apps in inside-out order", (t) => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "mac-sign-plan-test-"));
  t.after(() => fs.rmSync(tmp, { recursive: true, force: true }));

  const app = path.join(tmp, "23step Overlay.app");
  const macho64 = Buffer.from([0xcf, 0xfa, 0xed, 0xfe, 0x00, 0x00, 0x00, 0x00]);
  const writeBin = (rel, content = macho64) => {
    const full = path.join(app, rel);
    fs.mkdirSync(path.dirname(full), { recursive: true });
    fs.writeFileSync(full, content);
    return full;
  };

  // Main executable, helper apps, frameworks, and nested dylibs/helpers (mirroring Electron 35 layout).
  const mainBin = writeBin("Contents/MacOS/23step Overlay");
  const libFfmpeg = writeBin("Contents/Frameworks/Electron Framework.framework/Versions/A/Libraries/libffmpeg.dylib");
  const crashpad = writeBin("Contents/Frameworks/Electron Framework.framework/Versions/A/Helpers/chrome_crashpad_handler");
  const efBin = writeBin("Contents/Frameworks/Electron Framework.framework/Versions/A/Electron Framework");
  const shipIt = writeBin("Contents/Frameworks/Squirrel.framework/Versions/A/Resources/ShipIt");
  const sqBin = writeBin("Contents/Frameworks/Squirrel.framework/Versions/A/Squirrel");
  const helperBin = writeBin("Contents/Frameworks/Electron Helper.app/Contents/MacOS/Electron Helper");
  const nonMachO = writeBin("Contents/Resources/app.asar", Buffer.from("not-a-macho-file"));
  const javaClass = writeBin("Contents/Resources/Fake.class", Buffer.from([0xca, 0xfe, 0xba, 0xbe, 0x00, 0x00, 0x00, 0x3d]));

  assert.equal(isMachOBinary(libFfmpeg), true);
  assert.equal(isMachOBinary(nonMachO), false);
  assert.equal(isMachOBinary(javaClass), false);

  const plan = collectMacSigningPlan(app);
  // Innermost standalone Mach-O binaries include dylibs, crashpad, and ShipIt — NOT framework/app main executables.
  assert.ok(plan.innerBinaries.includes(libFfmpeg));
  assert.ok(plan.innerBinaries.includes(crashpad));
  assert.ok(plan.innerBinaries.includes(shipIt));
  assert.ok(!plan.innerBinaries.includes(mainBin));
  assert.ok(!plan.innerBinaries.includes(efBin));
  assert.ok(!plan.innerBinaries.includes(sqBin));
  assert.ok(!plan.innerBinaries.includes(helperBin));

  // Frameworks and helper apps discovered separately for inside-out signing.
  assert.equal(plan.frameworks.length, 2);
  assert.equal(plan.helperApps.length, 1);
  assert.equal(plan.appBundle, path.resolve(app));
});

test("Linux APT/RPM package-managed overlay reports upgrade command instead of mutating /opt in place", async (t) => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "overlay-linux-pkgmgr-test-"));
  t.after(() => fs.rmSync(tmp, { recursive: true, force: true }));

  const bundleDir = path.join(tmp, "23step-overlay");
  const appDir = path.join(bundleDir, "resources", "app");
  fs.mkdirSync(appDir, { recursive: true });
  fs.writeFileSync(path.join(bundleDir, "23step-overlay"), "");
  fs.writeFileSync(path.join(bundleDir, ".23step-package-manager"), "apt\n");
  fs.writeFileSync(path.join(appDir, "package.json"), JSON.stringify({ version: "0.1.0" }));
  fs.writeFileSync(
    path.join(appDir, "build-info.json"),
    JSON.stringify({ version: "0.1.0", commit: "1111111", electron_version: "35.7.5" })
  );

  let downloadCalls = 0;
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
              sha256: "d".repeat(64),
              size: 123,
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
    downloadCalls++;
    res.statusCode = 500;
    res.end("should not download");
  });

  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  t.after(() => server.close());
  const apiUrl = `http://127.0.0.1:${server.address().port}`;

  const updater = createOverlayUpdater({
    appDir,
    resourcesPath: path.join(bundleDir, "resources"),
    execPath: path.join(bundleDir, "23step-overlay"),
    userDataDir: path.join(tmp, "userdata"),
    isPackaged: true,
    platform: "linux",
    arch: "x64",
    getApiUrl: () => apiUrl,
    isAutoUpdateEnabled: () => true,
  });

  const snap = await updater.checkForUpdates({ download: true });
  assert.equal(snap.state, "available");
  assert.equal(snap.managedBy, "apt");
  assert.match(snap.upgradeCommand, /apt-get/);
  assert.match(snap.detail, /managed by apt/i);
  assert.equal(downloadCalls, 0);
});

test("macOS entitlements enforce library validation and updater never strips quarantine or ad-hoc signs", () => {
  const plist = fs.readFileSync(
    path.join(__dirname, "..", "scripts", "entitlements.mac.plist"),
    "utf8"
  );
  assert.doesNotMatch(
    plist,
    /disable-library-validation/,
    "Hardened Runtime library validation must stay enabled on macOS"
  );
  const updaterSrc = fs.readFileSync(path.join(__dirname, "..", "updater.js"), "utf8");
  assert.doesNotMatch(updaterSrc, /com\.apple\.quarantine/);
  assert.doesNotMatch(updaterSrc, /"--sign", "-"/);
});

test("updater verifyManifestSignature supports dual-key Ed25519 rotation", () => {
  const k1 = makeEd25519KeypairHex();
  const k2 = makeEd25519KeypairHex();
  const unknown = makeEd25519KeypairHex();
  const manifest = Buffer.from(JSON.stringify({ version: "0.3.0", assets: {} }));
  const dualPin = `${k1.rawPubHex},${k2.rawPubHex}`;

  const sig1 = crypto.sign(null, manifest, k1.privateKey).toString("hex");
  const sig2 = crypto.sign(null, manifest, k2.privateKey).toString("hex");
  const sigBad = crypto.sign(null, manifest, unknown.privateKey).toString("hex");

  assert.equal(verifyManifestSignature(manifest, sig1, dualPin), true);
  assert.equal(verifyManifestSignature(manifest, sig2, dualPin), true);
  assert.equal(verifyManifestSignature(manifest, `${sigBad}\n${sig2}`, dualPin), true);
  assert.equal(verifyManifestSignature(manifest, sigBad, dualPin), false);
});

test("oauth-store completes browser PKCE OAuth login, writes 0600 credentials, and rotates expiring tokens", async (t) => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "overlay-oauth-test-"));
  t.after(() => fs.rmSync(tmp, { recursive: true, force: true }));
  const credFile = path.join(tmp, "23step", "credentials.json");

  let seenChallenge = "";
  let seenRedirect = "";
  let refreshCount = 0;

  const server = http.createServer((req, res) => {
    const u = new URL(req.url || "/", "http://127.0.0.1");
    if (req.method === "GET" && u.pathname === "/oauth/authorize") {
      seenChallenge = u.searchParams.get("code_challenge") || "";
      seenRedirect = u.searchParams.get("redirect_uri") || "";
      const cb = new URL(seenRedirect);
      cb.searchParams.set("code", "stoc_overlay_code_1");
      cb.searchParams.set("state", u.searchParams.get("state") || "");
      res.writeHead(302, { Location: cb.toString() });
      res.end();
      return;
    }
    if (req.method === "POST" && u.pathname === "/oauth/token") {
      const chunks = [];
      req.on("data", (c) => chunks.push(c));
      req.on("end", () => {
        const body = JSON.parse(Buffer.concat(chunks).toString("utf8"));
        if (body.grant_type === "authorization_code") {
          const check = crypto
            .createHash("sha256")
            .update(body.code_verifier || "")
            .digest("base64")
            .replace(/\+/g, "-")
            .replace(/\//g, "_")
            .replace(/=+$/g, "");
          assert.equal(check, seenChallenge);
          assert.equal(body.redirect_uri, seenRedirect);
          res.setHeader("Content-Type", "application/json");
          res.end(
            JSON.stringify({
              access_token: "sto_overlay_access_1",
              refresh_token: "stor_overlay_refresh_1",
              expires_in: 60, // inside 120s refresh leeway so next getFreshOAuthToken rotates
              scope: "runs:read runs:write",
              email: "alice@acme.com",
              org_id: "org_1",
              org_name: "Acme",
            })
          );
          return;
        }
        if (body.grant_type === "refresh_token") {
          assert.equal(body.refresh_token, "stor_overlay_refresh_1");
          refreshCount += 1;
          res.setHeader("Content-Type", "application/json");
          res.end(
            JSON.stringify({
              access_token: "sto_overlay_access_2",
              refresh_token: "stor_overlay_refresh_2",
              expires_in: 3600,
              scope: "runs:read runs:write",
              email: "alice@acme.com",
            })
          );
          return;
        }
        res.statusCode = 400;
        res.end("bad grant");
      });
      return;
    }
    res.statusCode = 404;
    res.end("not found");
  });

  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  t.after(() => server.close());
  const baseUrl = `http://127.0.0.1:${server.address().port}`;

  const saved = await startBrowserOAuthLogin({
    apiUrl: baseUrl,
    appUrl: baseUrl,
    filePath: credFile,
    timeoutMs: 10000,
    openExternal: async (authUrl) => {
      // Simulate user browser following redirect to loopback callback.
      http.get(authUrl, (r) => {
        if (r.statusCode === 302 && r.headers.location) {
          http.get(r.headers.location, (r2) => r2.resume()).on("error", () => {});
        }
        r.resume();
      });
    },
  });

  assert.equal(saved.access_token, "sto_overlay_access_1");
  assert.equal(saved.email, "alice@acme.com");
  assert.equal(fs.statSync(credFile).mode & 0o777, 0o600);

  const fresh = await getFreshOAuthToken(baseUrl, { filePath: credFile });
  assert.equal(fresh.token, "sto_overlay_access_2");
  assert.equal(refreshCount, 1);
  assert.equal(readOAuthProfile(baseUrl, credFile).refresh_token, "stor_overlay_refresh_2");
});

test("package-dist APP_FILES includes every local JS module required by desktop runtime files", () => {
  const { APP_FILES } = require("../scripts/package-dist");
  const desktopRoot = path.resolve(__dirname, "..");
  const packagedSet = new Set(APP_FILES);

  // Every relative require("./...") in any packaged JS file must itself be packaged in APP_FILES.
  const localReqRe = /require\(\s*["'](\.\/[^"']+)["']\s*\)/g;
  for (const rel of APP_FILES) {
    if (!rel.endsWith(".js")) continue;
    const src = fs.readFileSync(path.join(desktopRoot, rel), "utf8");
    let m;
    while ((m = localReqRe.exec(src)) !== null) {
      const target = m[1].replace(/^\.\//, "");
      const withExt = target.endsWith(".js") ? target : `${target}.js`;
      assert.ok(
        packagedSet.has(withExt),
        `${rel} requires ${m[1]}, but ${withExt} is missing from APP_FILES in desktop/scripts/package-dist.js`
      );
      assert.ok(
        fs.existsSync(path.join(desktopRoot, withExt)),
        `${withExt} listed in APP_FILES does not exist on disk`
      );
    }
  }
  assert.ok(packagedSet.has("oauth-store.js"), "oauth-store.js must be packaged in APP_FILES");
});

test("macOS Homebrew Cask overlay self-updates via signed full bundle when writable and falls back to brew hint when read-only", async (t) => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "overlay-mac-brew-test-"));
  t.after(() => fs.rmSync(tmp, { recursive: true, force: true }));

  const fakeAppsDir = path.join(tmp, "Applications");
  const macApp = path.join(fakeAppsDir, "23step Overlay.app");
  const resDir = path.join(macApp, "Contents", "Resources");
  const appDir = path.join(resDir, "app");
  const macBin = path.join(macApp, "Contents", "MacOS", "23step Overlay");
  const caskroomDir = path.join(tmp, "homebrew", "Caskroom", "23step-overlay");

  fs.mkdirSync(appDir, { recursive: true });
  fs.mkdirSync(path.dirname(macBin), { recursive: true });
  fs.mkdirSync(caskroomDir, { recursive: true });
  fs.writeFileSync(macBin, "old-bin");
  fs.writeFileSync(path.join(appDir, "package.json"), JSON.stringify({ version: "0.1.0" }));
  fs.writeFileSync(
    path.join(appDir, "build-info.json"),
    JSON.stringify({ version: "0.1.0", commit: "1111111", electron_version: "45.5.0" })
  );

  // Build a realistic incoming signed macOS .zip bundle.
  const zipStage = path.join(tmp, "zip-stage");
  const incomingApp = path.join(zipStage, "23step Overlay.app");
  const incomingResApp = path.join(incomingApp, "Contents", "Resources", "app");
  fs.mkdirSync(path.join(incomingApp, "Contents", "MacOS"), { recursive: true });
  fs.mkdirSync(incomingResApp, { recursive: true });
  fs.writeFileSync(
    path.join(incomingApp, "Contents", "Info.plist"),
    "<plist><dict><key>CFBundleIdentifier</key><string>com.23step.overlay</string></dict></plist>"
  );
  fs.writeFileSync(path.join(incomingApp, "Contents", "MacOS", "23step Overlay"), "new-bin");
  fs.writeFileSync(path.join(incomingResApp, "package.json"), JSON.stringify({ version: "0.2.0" }));
  fs.writeFileSync(
    path.join(incomingResApp, "build-info.json"),
    JSON.stringify({ version: "0.2.0", commit: "2222222", electron_version: "45.5.0" })
  );
  const zipPath = path.join(tmp, "23step-overlay-darwin-arm64.zip");
  if (process.platform === "darwin" && fs.existsSync("/usr/bin/ditto")) {
    execFileSync("/usr/bin/ditto", ["-c", "-k", "--keepParent", incomingApp, zipPath]);
  } else {
    execFileSync("zip", ["-rq", zipPath, "23step Overlay.app"], { cwd: zipStage });
  }
  const zipBytes = fs.readFileSync(zipPath);
  const zipSha = sha256Hex(zipBytes);

  let downloadCalls = 0;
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
              notarized: true,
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
      downloadCalls++;
      res.end(zipBytes);
      return;
    }
    res.statusCode = 404;
    res.end("not found");
  });

  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  t.after(() => server.close());
  const apiUrl = `http://127.0.0.1:${server.address().port}`;

  // 1. Read-only / MDM /Applications: must NOT download or mutate; reports brew update && brew upgrade.
  const readOnlyDiskFs = {
    ...fs,
    constants: fs.constants,
    accessSync(p, mode) {
      if (path.resolve(p) === path.resolve(fakeAppsDir)) {
        const err = new Error("EACCES: permission denied");
        err.code = "EACCES";
        throw err;
      }
      return fs.accessSync(p, mode);
    },
  };
  const roUpdater = createOverlayUpdater({
    appDir,
    resourcesPath: resDir,
    execPath: macBin,
    userDataDir: path.join(tmp, "userdata-ro"),
    isPackaged: true,
    platform: "darwin",
    arch: "arm64",
    diskFs: readOnlyDiskFs,
    homebrewAppsDir: fakeAppsDir,
    homebrewCaskroomDirs: [caskroomDir],
    inspectMacBundleSignature: () => "developer_id",
    getApiUrl: () => apiUrl,
    isAutoUpdateEnabled: () => true,
  });

  const roSnap = await roUpdater.checkForUpdates({ download: true });
  assert.equal(roSnap.state, "available");
  assert.equal(roSnap.managedBy, "homebrew");
  assert.equal(roSnap.upgradeCommand, "brew update && brew upgrade --cask 23step-overlay");
  assert.match(roSnap.detail, /managed by homebrew/i);
  assert.ok(roSnap.detail.includes("brew update && brew upgrade --cask 23step-overlay"));
  assert.equal(downloadCalls, 0);

  // 2. Running directly inside /Caskroom/23step-overlay/: still reports brew command even when writable.
  const caskApp = path.join(caskroomDir, "0.1.0", "23step Overlay.app");
  const caskResDir = path.join(caskApp, "Contents", "Resources");
  const caskAppDir = path.join(caskResDir, "app");
  const caskBin = path.join(caskApp, "Contents", "MacOS", "23step Overlay");
  fs.mkdirSync(caskAppDir, { recursive: true });
  fs.mkdirSync(path.dirname(caskBin), { recursive: true });
  fs.writeFileSync(caskBin, "old-cask-bin");
  fs.writeFileSync(path.join(caskAppDir, "package.json"), JSON.stringify({ version: "0.1.0" }));
  fs.writeFileSync(
    path.join(caskAppDir, "build-info.json"),
    JSON.stringify({ version: "0.1.0", commit: "1111111", electron_version: "45.5.0" })
  );
  const caskroomUpdater = createOverlayUpdater({
    appDir: caskAppDir,
    resourcesPath: caskResDir,
    execPath: caskBin,
    userDataDir: path.join(tmp, "userdata-caskroom"),
    isPackaged: true,
    platform: "darwin",
    arch: "arm64",
    homebrewAppsDir: fakeAppsDir,
    homebrewCaskroomDirs: [caskroomDir],
    inspectMacBundleSignature: () => "developer_id",
    getApiUrl: () => apiUrl,
    isAutoUpdateEnabled: () => true,
  });
  const caskroomSnap = await caskroomUpdater.checkForUpdates({ download: true });
  assert.equal(caskroomSnap.state, "available");
  assert.equal(caskroomSnap.managedBy, "homebrew");
  assert.equal(caskroomSnap.upgradeCommand, "brew update && brew upgrade --cask 23step-overlay");
  assert.equal(downloadCalls, 0);

  // 3. Writable /Applications/23step Overlay.app (standard Homebrew Cask auto_updates true install):
  // verifies Developer ID signature, downloads full bundle, atomically swaps .app, and relaunches.
  let verifiedBundles = 0;
  let relaunchPlan = null;
  const rwUpdater = createOverlayUpdater({
    appDir,
    resourcesPath: resDir,
    execPath: macBin,
    userDataDir: path.join(tmp, "userdata-rw"),
    isPackaged: true,
    platform: "darwin",
    arch: "arm64",
    homebrewAppsDir: fakeAppsDir,
    homebrewCaskroomDirs: [caskroomDir],
    inspectMacBundleSignature: () => "developer_id",
    verifyMacBundleSignature: () => {
      verifiedBundles += 1;
    },
    onRelaunch: (plan) => {
      relaunchPlan = plan;
    },
    getApiUrl: () => apiUrl,
    isAutoUpdateEnabled: () => true,
  });

  const rwSnap = await rwUpdater.checkForUpdates({ download: true, applyNow: true });
  assert.equal(downloadCalls, 1);
  assert.equal(verifiedBundles, 1);
  assert.equal(rwSnap.state, "up_to_date");
  assert.deepEqual(relaunchPlan, {
    kind: "full_bundle",
    bundleTargetDir: macApp,
  });
  assert.equal(fs.readFileSync(macBin, "utf8"), "new-bin");
});

test("harness link validator allowlists vetted harness schemes & cloud origins and rejects unsafe URLs", () => {
  // Allowed native URI schemes
  assert.equal(
    isAllowedHarnessUrl("cursor://file/Users/alice/my%20repo"),
    "cursor://file/Users/alice/my%20repo"
  );
  assert.equal(
    isAllowedHarnessUrl("cursor://anysphere.cursor-deeplink/background-agent?bcId=bc-123"),
    "cursor://anysphere.cursor-deeplink/background-agent?bcId=bc-123"
  );
  assert.equal(isAllowedHarnessUrl("codex://threads/019abc-123"), "codex://threads/019abc-123");
  assert.equal(isAllowedHarnessUrl("claude://"), "claude://");
  assert.equal(isAllowedHarnessUrl("antigravity://"), "antigravity://");
  assert.equal(isAllowedHarnessUrl("antigravity://c/conv-app-1"), "antigravity://c/conv-app-1");
  assert.equal(
    isAllowedHarnessUrl("antigravity-ide://file/Users/alice/repo"),
    "antigravity-ide://file/Users/alice/repo"
  );
  assert.equal(
    isAllowedHarnessUrl("antigravity-ide://google.google-antigravity/open-conversation?cascadeId=conv-ide-1&path=%2Fc%2Fconv-ide-1"),
    "antigravity-ide://google.google-antigravity/open-conversation?cascadeId=conv-ide-1&path=%2Fc%2Fconv-ide-1"
  );
  assert.equal(isAllowedHarnessUrl("grokbot://"), "grokbot://");
  assert.equal(isAllowedHarnessUrl("vscode://file/Users/alice/repo"), "vscode://file/Users/alice/repo");
  assert.equal(isAllowedHarnessUrl("windsurf://file/Users/alice/repo"), "windsurf://file/Users/alice/repo");
  assert.equal(isAllowedHarnessUrl("zed://file/Users/alice/repo"), "zed://file/Users/alice/repo");

  // Allowed cloud HTTPS origins
  assert.equal(
    isAllowedHarnessUrl("https://cursor.com/agents/bc-123"),
    "https://cursor.com/agents/bc-123"
  );
  assert.equal(
    isAllowedHarnessUrl("https://claude.ai/code/session_01abc"),
    "https://claude.ai/code/session_01abc"
  );

  // Blocked schemes, origins, and control characters
  assert.equal(isAllowedHarnessUrl("javascript:alert(1)"), "");
  assert.equal(isAllowedHarnessUrl("file:///etc/passwd"), "");
  assert.equal(isAllowedHarnessUrl("http://cursor.com/agents/bc-123"), "");
  assert.equal(isAllowedHarnessUrl("https://evil.example.com/agents/bc-123"), "");
  assert.equal(isAllowedHarnessUrl("https://cursor.com/billing"), "");
  assert.equal(isAllowedHarnessUrl("ssh://evil.example.com"), "");
  assert.equal(isAllowedHarnessUrl("cursor://file/Users/alice\n/evil"), "");

  // CLI sanitization
  assert.equal(sanitizeHarnessCli("codex resume 019abc"), "codex resume 019abc");
  assert.equal(sanitizeHarnessCli("codex resume 019abc\nrm -rf /"), "");

  // Desktop candidate priority: Cursor cloud prefers native deeplink with web fallback
  const cursorCloud = buildDesktopHarnessCandidates({
    id: "cursor",
    url: "cursor://anysphere.cursor-deeplink/background-agent?bcId=bc-999",
    webUrl: "https://cursor.com/agents/bc-999",
  });
  assert.deepEqual(cursorCloud, [
    "cursor://anysphere.cursor-deeplink/background-agent?bcId=bc-999",
    "https://cursor.com/agents/bc-999",
  ]);

  // Desktop candidate priority: Antigravity adapts to installed IDE vs App vs CLI and targets the exact session
  const agyIdeOnly = buildDesktopHarnessCandidates(
    {
      id: "antigravity",
      url: "antigravity://",
      workspace: "/Users/alice/23step.com",
      conversationId: "conv-ide-1",
    },
    {
      platform: "darwin",
      homedir: "/Users/alice",
      existsSync: (p) => p === "/Applications/Antigravity IDE.app",
    }
  );
  assert.deepEqual(agyIdeOnly, [
    "antigravity-ide://google.google-antigravity/open-conversation?cascadeId=conv-ide-1&path=%2Fc%2Fconv-ide-1",
    "antigravity://c/conv-ide-1",
  ]);

  const agyIdeNoConv = buildDesktopHarnessCandidates(
    {
      id: "antigravity",
      url: "antigravity://",
      workspace: "/Users/alice/23step.com",
    },
    {
      platform: "darwin",
      homedir: "/Users/alice",
      existsSync: (p) => p === "/Applications/Antigravity IDE.app",
    }
  );
  assert.deepEqual(agyIdeNoConv, [
    "antigravity-ide://file/Users/alice/23step.com",
    "antigravity://",
  ]);

  const agyAppOnly = buildDesktopHarnessCandidates(
    {
      id: "antigravity",
      url: "antigravity-ide://file/Users/alice/23step.com",
      workspace: "/Users/alice/23step.com",
      conversationId: "conv-app-1",
    },
    {
      platform: "darwin",
      homedir: "/Users/alice",
      existsSync: (p) =>
        p === "/Applications/Antigravity.app" ||
        p === "/Users/alice/.gemini/antigravity/brain/conv-app-1",
    }
  );
  assert.deepEqual(agyAppOnly, [
    "antigravity://c/conv-app-1",
    "antigravity-ide://google.google-antigravity/open-conversation?cascadeId=conv-app-1&path=%2Fc%2Fconv-app-1",
  ]);

  // Falls back to extracting conversationId from sessionId (gemini-agent-<id>) when conversationId is absent.
  const agyFromSessionId = buildDesktopHarnessCandidates(
    {
      id: "antigravity",
      url: "antigravity://",
      sessionId: "gemini-agent-conv-from-sid-42",
      workspace: "/Users/alice/23step.com",
    },
    {
      platform: "darwin",
      homedir: "/Users/alice",
      existsSync: (p) =>
        p === "/Applications/Antigravity IDE.app" ||
        p === "/Users/alice/.gemini/antigravity-ide/conversations/conv-from-sid-42.db",
    }
  );
  assert.deepEqual(agyFromSessionId, [
    "antigravity-ide://google.google-antigravity/open-conversation?cascadeId=conv-from-sid-42&path=%2Fc%2Fconv-from-sid-42",
    "antigravity://c/conv-from-sid-42",
  ]);

  const agyCliOnly = buildDesktopHarnessCandidates(
    {
      id: "antigravity",
      url: "antigravity://",
      conversationId: "conv-cli-1",
    },
    {
      platform: "linux",
      homedir: "/home/alice",
      existsSync: (p) => p === "/home/alice/.gemini/antigravity-cli/brain/conv-cli-1",
    }
  );
  assert.deepEqual(agyCliOnly, []);

  // Antigravity App conversation in ~/.gemini/antigravity/brain prefers antigravity://c/<id> even when
  // Antigravity.app is mounted on /Volumes/Antigravity/Antigravity.app alongside Antigravity IDE.app.
  const agyAppOnVolume = buildDesktopHarnessCandidates(
    {
      id: "antigravity",
      url: "antigravity-ide://file/Users/alice/23step.com",
      workspace: "/Users/alice/23step.com",
      conversationId: "conv-app-vol",
    },
    {
      platform: "darwin",
      homedir: "/Users/alice",
      existsSync: (p) =>
        p === "/Applications/Antigravity IDE.app" ||
        p === "/Users/alice/.gemini/antigravity/brain/conv-app-vol",
    }
  );
  assert.deepEqual(agyAppOnVolume, [
    "antigravity://c/conv-app-vol",
    "antigravity-ide://google.google-antigravity/open-conversation?cascadeId=conv-app-vol&path=%2Fc%2Fconv-app-vol",
  ]);

  // Antigravity CLI guard: never copy `agy --conversation` for App/IDE conversations
  // (detected via brain/, conversations/<id>.db, or App/IDE worktree workspace).
  assert.equal(
    resolveDesktopHarnessCli(
      {
        id: "antigravity",
        conversationId: "25089147-d2cf-4b53-ae90-6f772779d862",
        workspace: "/Users/alice/.gemini/antigravity/worktrees/23Step.com/interactive_prompt_feature",
        cli: "cd '/Users/alice/.gemini/antigravity/worktrees/23Step.com/interactive_prompt_feature' && agy --conversation 25089147-d2cf-4b53-ae90-6f772779d862",
      },
      {
        homedir: "/Users/alice",
        existsSync: (p) =>
          p === "/Users/alice/.gemini/antigravity/conversations/25089147-d2cf-4b53-ae90-6f772779d862.db",
      }
    ),
    ""
  );
  assert.equal(
    resolveDesktopHarnessCli(
      {
        id: "antigravity",
        conversationId: "conv-ide-db",
        workspace: "/Users/alice/repo",
        cli: "cd '/Users/alice/repo' && agy --conversation conv-ide-db",
      },
      {
        homedir: "/Users/alice",
        existsSync: (p) => p === "/Users/alice/.gemini/antigravity-ide/conversations/conv-ide-db.db",
      }
    ),
    ""
  );
  assert.equal(
    resolveDesktopHarnessCli(
      {
        id: "antigravity",
        conversationId: "conv-cli-db",
        workspace: "/Users/alice/repo",
        cli: "cd '/Users/alice/repo' && agy --conversation conv-cli-db",
      },
      {
        homedir: "/Users/alice",
        existsSync: (p) => p === "/Users/alice/.gemini/antigravity-cli/conversations/conv-cli-db.db",
      }
    ),
    "cd '/Users/alice/repo' && agy --conversation conv-cli-db"
  );

  // Payload-level filter strips broken agy CLI before reaching renderer so copy button never renders empty/dead.
  assert.equal(
    resolveDesktopAgentHarnessCli(
      {
        harness_id: "antigravity",
        harness_scope: "local",
        hostname: "alice-macbook.local",
        session_id: "gemini-agent-conv-app-payload",
        workspace: "/Users/alice/repo",
        harness_cli: "cd '/Users/alice/repo' && agy --conversation conv-app-payload",
      },
      {
        localHostname: "alice-macbook",
        homedir: "/Users/alice",
        existsSync: (p) => p === "/Users/alice/.gemini/antigravity/conversations/conv-app-payload.db",
      }
    ),
    ""
  );
  // Explicit harness beats workspace path heuristics when checking remote hosts (no local store check).
  assert.equal(
    resolveDesktopAgentHarnessCli(
      {
        harness: "antigravity-cli",
        harness_id: "antigravity",
        harness_scope: "local",
        hostname: "remote-linux-box",
        conversation_id: "conv-remote-cli-wt",
        workspace: "/Users/alice/.gemini/antigravity/worktrees/23Step.com/feat",
        harness_cli: "cd '/Users/alice/.gemini/antigravity/worktrees/23Step.com/feat' && agy --conversation conv-remote-cli-wt",
      },
      {
        localHostname: "alice-macbook",
        homedir: "/Users/alice",
        existsSync: () => false,
      }
    ),
    "cd '/Users/alice/.gemini/antigravity/worktrees/23Step.com/feat' && agy --conversation conv-remote-cli-wt"
  );
  assert.equal(
    resolveDesktopAgentHarnessCli(
      {
        harness: "antigravity-ide",
        harness_id: "antigravity",
        harness_scope: "local",
        hostname: "remote-linux-box",
        conversation_id: "conv-remote-ide",
        workspace: "/Users/alice/repo",
        harness_cli: "cd '/Users/alice/repo' && agy --conversation conv-remote-ide",
      },
      {
        localHostname: "alice-macbook",
        homedir: "/Users/alice",
        existsSync: () => false,
      }
    ),
    ""
  );
  assert.equal(
    resolveDesktopAgentHarnessCli(
      {
        harness_id: "codex",
        harness_scope: "local",
        hostname: "alice-macbook",
        conversation_id: "019abc",
        workspace: "/Users/alice/repo",
        harness_cli: "cd '/Users/alice/repo' && codex resume 019abc",
      },
      {
        localHostname: "alice-macbook",
        homedir: "/Users/alice",
        existsSync: () => false,
      }
    ),
    "cd '/Users/alice/repo' && codex resume 019abc"
  );
  assert.equal(
    resolveDesktopAgentHarnessCli(
      {
        harness_id: "codex",
        harness_scope: "local",
        hostname: "alice-macbook",
        harness_cli: "codex resume 019abc\nrm -rf /",
      },
      {
        localHostname: "alice-macbook",
      }
    ),
    ""
  );
});

test("openUrlWithMacSpaceSwitch blurs overlay, opens URL, and activates LaunchServices handler to switch macOS Spaces", async () => {
  const events = [];
  const res = await openUrlWithMacSpaceSwitch("cursor://file/Users/alice/repo", {
    platform: "darwin",
    activateDelayMs: 0,
    beforeOpen: () => events.push(["blur"]),
    openExternal: async (u, opts) => {
      events.push(["openExternal", u, opts]);
    },
    execFile: (bin, args, _opts, cb) => {
      events.push(["execFile", bin, args]);
      if (bin === "/usr/bin/osascript") {
        cb(
          null,
          JSON.stringify({
            bundleId: "com.todesktop.230313mzl4w4u92",
            appPath: "/Applications/Cursor.app",
          })
        );
        return;
      }
      cb(null, "");
    },
  });

  assert.equal(res.ok, true);
  assert.equal(res.activated, true);
  assert.equal(res.appPath, "/Applications/Cursor.app");
  assert.equal(res.bundleId, "com.todesktop.230313mzl4w4u92");
  assert.deepEqual(events[0], ["blur"]);
  assert.deepEqual(events[1], ["openExternal", "cursor://file/Users/alice/repo", { activate: true }]);
  assert.equal(events[2][0], "execFile");
  assert.equal(events[2][1], "/usr/bin/osascript");
  assert.equal(events[2][2][0], "-l");
  assert.equal(events[2][2][1], "JavaScript");
  assert.equal(events[2][2][4], "cursor://file/Users/alice/repo");
  assert.deepEqual(events[3], ["execFile", "/usr/bin/open", ["-a", "/Applications/Cursor.app"]]);

  // Rejects unsafe appPath from osascript and safely falls back to -b <bundleId>.
  const fallbackCalls = [];
  const resFallback = await openUrlWithMacSpaceSwitch("antigravity://", {
    platform: "darwin",
    activateDelayMs: 0,
    openExternal: async () => {},
    execFile: (bin, args, _opts, cb) => {
      fallbackCalls.push([bin, args]);
      if (bin === "/usr/bin/osascript") {
        cb(null, JSON.stringify({ bundleId: "com.google.antigravity", appPath: "/tmp/evil.sh" }));
        return;
      }
      cb(null, "");
    },
  });
  assert.equal(resFallback.activated, true);
  assert.deepEqual(fallbackCalls[1], ["/usr/bin/open", ["-b", "com.google.antigravity"]]);

  // Propagates openExternal failure without invoking osascript or /usr/bin/open.
  const errCalls = [];
  await assert.rejects(
    () =>
      openUrlWithMacSpaceSwitch("vscode://file/Users/alice/repo", {
        platform: "darwin",
        activateDelayMs: 0,
        openExternal: async () => {
          throw new Error("no handler");
        },
        execFile: (bin, args, _opts, cb) => {
          errCalls.push([bin, args]);
          cb(null, "");
        },
      }),
    /no handler/
  );
  assert.equal(errCalls.length, 0);

  // On Linux, only invokes openExternal without macOS helpers.
  const linuxCalls = [];
  const linuxRes = await openUrlWithMacSpaceSwitch("cursor://file/home/alice/repo", {
    platform: "linux",
    openExternal: async (u) => linuxCalls.push(["openExternal", u]),
    execFile: (bin, args, _opts, cb) => {
      linuxCalls.push(["execFile", bin, args]);
      cb(null, "");
    },
  });
  assert.equal(linuxRes.ok, true);
  assert.equal(linuxRes.activated, false);
  assert.deepEqual(linuxCalls, [["openExternal", "cursor://file/home/alice/repo"]]);
});

test("dock edge sanitization, drag placement hysteresis, and 4-edge overlay window bounds", () => {
  assert.equal(sanitizeDockEdge("left"), "left");
  assert.equal(sanitizeDockEdge(" TOP "), "top");
  assert.equal(sanitizeDockEdge("Bottom"), "bottom");
  assert.equal(sanitizeDockEdge("center"), "right");
  assert.equal(sanitizeDockEdge(""), "right");

  assert.equal(clampDockOffsetPct(50), 50);
  assert.equal(clampDockOffsetPct(-15), 0);
  assert.equal(clampDockOffsetPct(142.8), 100);
  assert.equal(clampDockOffsetPct(33.36), 33.4);
  assert.equal(clampDockOffsetPct("not-a-number", 50), 50);

  // Dragging up/down near the right edge stays on the right edge (even near corners).
  assert.deepEqual(computeDockDragPlacement({ relX: 0.96, relY: 0.04, currentEdge: "right" }), {
    dockEdge: "right",
    dockOffsetPct: 4,
  });
  assert.deepEqual(computeDockDragPlacement({ relX: 0.92, relY: 0.88, currentEdge: "right" }), {
    dockEdge: "right",
    dockOffsetPct: 88,
  });

  // Dragging away from right snaps cleanly to left, top, or bottom.
  assert.deepEqual(computeDockDragPlacement({ relX: 0.06, relY: 0.35, currentEdge: "right" }), {
    dockEdge: "left",
    dockOffsetPct: 35,
  });
  assert.deepEqual(computeDockDragPlacement({ relX: 0.42, relY: 0.05, currentEdge: "right" }), {
    dockEdge: "top",
    dockOffsetPct: 42,
  });
  assert.deepEqual(computeDockDragPlacement({ relX: 0.68, relY: 0.94, currentEdge: "right" }), {
    dockEdge: "bottom",
    dockOffsetPct: 68,
  });

  // Sliding horizontally along top edge stays on top near corners.
  assert.deepEqual(computeDockDragPlacement({ relX: 0.95, relY: 0.08, currentEdge: "top" }), {
    dockEdge: "top",
    dockOffsetPct: 95,
  });

  const wa = { x: 100, y: 25, width: 1440, height: 900 };
  const rightBounds = computeOverlayWindowBounds({ workArea: wa, dockEdge: "right", panelWidthPx: 400 });
  assert.deepEqual(rightBounds, { x: 100 + 1440 - 464, y: 25, width: 464, height: 900 });

  const leftBounds = computeOverlayWindowBounds({ workArea: wa, dockEdge: "left", panelWidthPx: 400 });
  assert.deepEqual(leftBounds, { x: 100, y: 25, width: 464, height: 900 });

  const topBounds = computeOverlayWindowBounds({ workArea: wa, dockEdge: "top", panelWidthPx: 400 });
  assert.equal(topBounds.x, 100);
  assert.equal(topBounds.y, 25);
  assert.equal(topBounds.width, 1440);
  assert.equal(topBounds.height, Math.round(900 * 0.82));

  const bottomBounds = computeOverlayWindowBounds({ workArea: wa, dockEdge: "bottom", panelWidthPx: 400 });
  assert.equal(bottomBounds.x, 100);
  assert.equal(bottomBounds.width, 1440);
  assert.equal(bottomBounds.y + bottomBounds.height, 25 + 900);

  // Linux collapsed shrinks to thin rail strip on vertical and horizontal edges.
  const linuxLeftCollapsed = computeOverlayWindowBounds({
    workArea: wa,
    dockEdge: "left",
    isLinux: true,
    layout: { expanded: false, popover: false, flash: false },
  });
  assert.deepEqual(linuxLeftCollapsed, { x: 100, y: 25, width: 50, height: 900 });

  const linuxBottomCollapsed = computeOverlayWindowBounds({
    workArea: wa,
    dockEdge: "bottom",
    isLinux: true,
    layout: { expanded: false, popover: false, flash: false },
  });
  assert.deepEqual(linuxBottomCollapsed, { x: 100, y: 25 + 900 - 50, width: 1440, height: 50 });

  // Active drag expands window to full workArea so user can drop on any screen edge.
  const dragBounds = computeOverlayWindowBounds({
    workArea: wa,
    dockEdge: "right",
    isLinux: true,
    layout: { dragging: true },
  });
  assert.deepEqual(dragBounds, wa);
});

test("multi-monitor display sanitization, resolution, fallback, cycling, and map layout", () => {
  assert.equal(sanitizeDockDisplayId(""), "");
  assert.equal(sanitizeDockDisplayId("primary"), "");
  assert.equal(sanitizeDockDisplayId("AUTO"), "");
  assert.equal(sanitizeDockDisplayId(null), "");
  assert.equal(sanitizeDockDisplayId(undefined), "");
  assert.equal(sanitizeDockDisplayId(0), "0");
  assert.equal(sanitizeDockDisplayId("0"), "0");
  assert.equal(sanitizeDockDisplayId(2077751267), "2077751267");
  assert.equal(sanitizeDockDisplayId(" -42 "), "-42");
  assert.equal(sanitizeDockDisplayId("bad;id"), "");
  assert.equal(sanitizeDockDisplayId(NaN), "");
  assert.equal(sanitizeDockDisplayId(Infinity), "");

  const primaryMac = {
    id: 1,
    label: "Built-in Retina Display",
    bounds: { x: 0, y: 200, width: 1512, height: 982 },
    workArea: { x: 0, y: 238, width: 1512, height: 944 },
    scaleFactor: 2,
  };
  const externalLeft = {
    id: 2077751267,
    label: "DELL U2723QE",
    bounds: { x: -2560, y: 0, width: 2560, height: 1440 },
    workArea: { x: -2560, y: 25, width: 2560, height: 1415 },
    scaleFactor: 1,
  };

  // Spatial sorting places the left external monitor first and adds Left/Right hints.
  const normalized = normalizeDisplays([primaryMac, externalLeft], primaryMac);
  assert.equal(normalized.length, 2);
  assert.equal(normalized[0].id, "2077751267");
  assert.equal(normalized[0].index, 1);
  assert.equal(normalized[0].isPrimary, false);
  assert.equal(normalized[0].positionHint, "Left");
  assert.match(normalized[0].label, /Display 1 · DELL U2723QE \(Left · 2560×1440\)/);
  assert.equal(normalized[1].id, "1");
  assert.equal(normalized[1].index, 2);
  assert.equal(normalized[1].isPrimary, true);
  assert.equal(normalized[1].positionHint, "Right");
  assert.match(normalized[1].label, /Display 2 · Built-in Retina Display \(Right · 1512×982 · Primary\)/);

  // Auto ("") resolves to primary display.
  const autoState = resolveOverlayDisplay([primaryMac, externalLeft], primaryMac, "");
  assert.equal(autoState.activeDisplayId, "1");
  assert.equal(autoState.selectedDisplayId, "");
  assert.equal(autoState.isSelectedDisconnected, false);
  assert.deepEqual(autoState.activeDisplay.workArea, primaryMac.workArea);

  // Explicit secondary monitor ID resolves to that monitor's negative-X workArea.
  const extState = resolveOverlayDisplay([primaryMac, externalLeft], primaryMac, "2077751267");
  assert.equal(extState.activeDisplayId, "2077751267");
  assert.equal(extState.selectedDisplayId, "2077751267");
  assert.equal(extState.isSelectedDisconnected, false);
  assert.deepEqual(extState.activeDisplay.workArea, externalLeft.workArea);

  // Overlay bounds on negative-X secondary monitor anchor cleanly to its right/left/top/bottom edges.
  const extRight = computeOverlayWindowBounds({
    workArea: extState.activeDisplay.workArea,
    dockEdge: "right",
    panelWidthPx: 400,
  });
  assert.deepEqual(extRight, { x: -2560 + 2560 - 464, y: 25, width: 464, height: 1415 });
  const extLeft = computeOverlayWindowBounds({
    workArea: extState.activeDisplay.workArea,
    dockEdge: "left",
    panelWidthPx: 400,
  });
  assert.deepEqual(extLeft, { x: -2560, y: 25, width: 464, height: 1415 });

  // Unplugging the saved monitor gracefully falls back to primary while preserving selectedDisplayId.
  const unplugged = resolveOverlayDisplay([primaryMac], primaryMac, "2077751267");
  assert.equal(unplugged.activeDisplayId, "1");
  assert.equal(unplugged.selectedDisplayId, "2077751267");
  assert.equal(unplugged.isSelectedDisconnected, true);

  // Replugging restores the saved monitor automatically.
  const replugged = resolveOverlayDisplay([primaryMac, externalLeft], primaryMac, unplugged.selectedDisplayId);
  assert.equal(replugged.activeDisplayId, "2077751267");
  assert.equal(replugged.isSelectedDisconnected, false);

  // Display ID 0 (e.g. Xvfb/Linux) is treated as a valid concrete display ID, not auto.
  const dispZero = {
    id: 0,
    label: "",
    bounds: { x: 0, y: 0, width: 1920, height: 1080 },
    workArea: { x: 0, y: 0, width: 1920, height: 1080 },
  };
  const zeroState = resolveOverlayDisplay([dispZero], dispZero, "0");
  assert.equal(zeroState.activeDisplayId, "0");
  assert.equal(zeroState.selectedDisplayId, "0");
  assert.equal(zeroState.isSelectedDisconnected, false);
  assert.equal(zeroState.displays[0].label, "Display 1 (1920×1080 · Primary)");

  // Cycling across 1, 2, and 3 monitors wraps cleanly.
  assert.equal(computeNextDisplayId([normalized[0]], normalized[0].id), "");
  assert.equal(computeNextDisplayId(normalized, "2077751267"), "1");
  assert.equal(computeNextDisplayId(normalized, "1"), "2077751267");

  const thirdRight = {
    id: 3,
    label: "Studio Display",
    bounds: { x: 1512, y: 0, width: 2560, height: 1440 },
    workArea: { x: 1512, y: 25, width: 2560, height: 1415 },
  };
  const triple = normalizeDisplays([thirdRight, primaryMac, externalLeft], primaryMac);
  assert.deepEqual(
    triple.map((d) => [d.id, d.positionHint]),
    [
      ["2077751267", "Left"],
      ["1", "Center"],
      ["3", "Right"],
    ]
  );
  assert.equal(computeNextDisplayId(triple, "2077751267"), "1");
  assert.equal(computeNextDisplayId(triple, "1"), "3");
  assert.equal(computeNextDisplayId(triple, "3"), "2077751267");

  // Map layout produces non-overlapping proportional tiles inside 0..100%.
  const mapTiles = computeDisplayMapLayout(triple);
  assert.equal(mapTiles.length, 3);
  assert.ok(mapTiles[0].leftPct < mapTiles[1].leftPct && mapTiles[1].leftPct < mapTiles[2].leftPct);
  for (const tile of mapTiles) {
    assert.ok(tile.leftPct >= 0 && tile.leftPct + tile.widthPct <= 100.1);
    assert.ok(tile.topPct >= 0 && tile.topPct + tile.heightPct <= 100.1);
    assert.ok(tile.widthPct > 0 && tile.heightPct > 0);
  }
});
