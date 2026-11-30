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
  isLoopbackHost,
} = require("../token-store");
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
