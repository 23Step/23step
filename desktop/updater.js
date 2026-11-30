"use strict";

const crypto = require("crypto");
const fs = require("fs");
const http = require("http");
const https = require("https");
const os = require("os");
const path = require("path");
const { execFileSync, spawnSync } = require("child_process");

const APP_PAYLOAD_ASSET = "23step-overlay-app.tar.gz";
const DEFAULT_CHECK_INTERVAL_MS = 2 * 60 * 1000;
const ED25519_SPKI_PREFIX = Buffer.from("302a300506032b6570032100", "hex");

function isLoopbackHost(rawHost) {
  const host = String(rawHost || "")
    .trim()
    .toLowerCase()
    .replace(/^\[|\]$/g, "");
  return host === "localhost" || host === "127.0.0.1" || host === "::1";
}

function isAllowedUpdateUrl(parsed) {
  if (!parsed) return false;
  if (parsed.protocol === "https:") return true;
  if (parsed.protocol === "http:") return isLoopbackHost(parsed.hostname);
  return false;
}

function parseEd25519PublicKeys(raw) {
  const text = String(raw || "").trim();
  if (!text) return [];
  if (text.includes("BEGIN PUBLIC KEY")) {
    const blocks = text.match(/-----BEGIN PUBLIC KEY-----[\s\S]+?-----END PUBLIC KEY-----/g);
    if (!blocks || blocks.length === 0) {
      throw new Error("Invalid PEM Ed25519 manifest public key");
    }
    return blocks.map((blk) => crypto.createPublicKey(blk));
  }
  const tokens = text.split(/[\s,;]+/).filter(Boolean);
  if (tokens.length === 0) return [];
  return tokens.map((tok) => {
    let rawBytes = null;
    if (/^[0-9a-f]{64}$/i.test(tok)) {
      rawBytes = Buffer.from(tok, "hex");
    } else {
      const b64 = Buffer.from(tok, "base64");
      if (b64.length === 32) {
        rawBytes = b64;
      }
    }
    if (!rawBytes || rawBytes.length !== 32) {
      throw new Error("Invalid Ed25519 manifest public key");
    }
    return crypto.createPublicKey({
      key: Buffer.concat([ED25519_SPKI_PREFIX, rawBytes]),
      format: "der",
      type: "spki",
    });
  });
}

function parseEd25519PublicKey(raw) {
  const keys = parseEd25519PublicKeys(raw);
  return keys.length > 0 ? keys[0] : null;
}

function parseEd25519Signatures(sigText) {
  const tokens = String(sigText || "")
    .trim()
    .split(/\s+/)
    .filter(Boolean);
  if (tokens.length === 0) {
    throw new Error("Empty manifest signature");
  }
  return tokens.map((token) => {
    if (/^[0-9a-f]{128}$/i.test(token)) {
      return Buffer.from(token, "hex");
    }
    const b64 = Buffer.from(token, "base64");
    if (b64.length === 64) {
      return b64;
    }
    throw new Error("Invalid Ed25519 manifest signature encoding");
  });
}

function verifyManifestSignature(manifestBytes, sigText, pubKeyRaw) {
  const keyObjs = parseEd25519PublicKeys(pubKeyRaw);
  if (keyObjs.length === 0) {
    throw new Error("Empty Ed25519 manifest public key");
  }
  const sigBufs = parseEd25519Signatures(sigText);
  const payload = Buffer.from(manifestBytes);
  for (const keyObj of keyObjs) {
    for (const sigBuf of sigBufs) {
      if (crypto.verify(null, payload, keyObj, sigBuf)) {
        return true;
      }
    }
  }
  return false;
}

function detectMacBundleCodeSignStatus(macAppBundle) {
  if (!macAppBundle || !fs.existsSync(macAppBundle)) return "unsigned";
  try {
    const res = spawnSync("/usr/bin/codesign", ["-dvv", macAppBundle], {
      encoding: "utf8",
      timeout: 10000,
    });
    if (res.status !== 0) return "unsigned";
    const output = `${res.stdout || ""}\n${res.stderr || ""}`;
    if (/Signature=adhoc/i.test(output)) return "adhoc";
    if (/^Authority=.+/m.test(output)) return "developer_id";
    return "unsigned";
  } catch (_e) {
    return "unsigned";
  }
}

function verifyMacBundleCodeSign(macAppBundle) {
  execFileSync(
    "/usr/bin/codesign",
    ["--verify", "--deep", "--strict", macAppBundle],
    { stdio: "ignore", timeout: 20000 }
  );
}

function normalizeArch(nodeArch) {
  if (nodeArch === "x64" || nodeArch === "amd64") return "amd64";
  if (nodeArch === "arm64" || nodeArch === "aarch64") return "arm64";
  return nodeArch;
}

function fullBundleAssetName(platform, nodeArch) {
  const arch = normalizeArch(nodeArch);
  if (platform === "darwin" && (arch === "arm64" || arch === "amd64")) {
    return `23step-overlay-darwin-${arch}.zip`;
  }
  if (platform === "linux" && (arch === "amd64" || arch === "arm64")) {
    return `23step-overlay-linux-${arch}.tar.gz`;
  }
  return "";
}

const SOURCE_WATCH_FILES = [
  "main.js",
  "preload.js",
  "renderer.js",
  "settings.js",
  "updater.js",
  "token-store.js",
  "index.html",
  "settings.html",
  "styles.css",
  "settings.css",
  "package.json",
];

function computeSourceFingerprint(appDir) {
  if (!appDir) return "";
  const hash = crypto.createHash("sha256");
  let count = 0;
  for (const rel of SOURCE_WATCH_FILES) {
    const p = path.join(appDir, rel);
    try {
      const data = fs.readFileSync(p);
      hash.update(rel + "\0");
      hash.update(data);
      hash.update("\0");
      count++;
    } catch (_e) {}
  }
  return count > 0 ? hash.digest("hex") : "";
}

function detectGitShortCommit(appDir) {
  if (!appDir) return "";
  try {
    return execFileSync("git", ["-C", appDir, "rev-parse", "--short", "HEAD"], {
      encoding: "utf8",
      stdio: ["ignore", "pipe", "ignore"],
      timeout: 2500,
    }).trim();
  } catch (_e) {
    return "";
  }
}

function detectPackagedBundle({ isPackaged, appDir, execPath, platform }) {
  if (process.env.STEP23_OVERLAY_FORCE_UPDATER === "1") return true;
  if (isPackaged) return true;
  try {
    if (appDir && fs.existsSync(path.join(appDir, "build-info.json"))) {
      return true;
    }
  } catch (_e) {}
  if (platform === "darwin" && execPath) {
    const macBundle = path.resolve(execPath, "../../..");
    const normExec = execPath.replace(/\\/g, "/");
    if (
      macBundle.endsWith(".app") &&
      !normExec.includes("/node_modules/electron/") &&
      fs.existsSync(macBundle)
    ) {
      return true;
    }
  }
  return false;
}

function loadLocalBuildInfo(appDir) {
  let pkgVer = "0.0.0";
  try {
    const pkg = JSON.parse(fs.readFileSync(path.join(appDir, "package.json"), "utf8"));
    if (pkg && pkg.version) pkgVer = String(pkg.version);
  } catch (_e) {}

  let info = {};
  let hasBuildInfo = false;
  try {
    const raw = fs.readFileSync(path.join(appDir, "build-info.json"), "utf8");
    info = JSON.parse(raw) || {};
    hasBuildInfo = true;
  } catch (_e) {}

  const version = String(info.version || pkgVer).trim();
  let commit = String(info.commit || "").trim();
  if (!commit) {
    commit = hasBuildInfo ? "unknown" : detectGitShortCommit(appDir) || "dev";
  }
  const builtAt = String(info.built_at || info.builtAt || "").trim();
  const electronVersion = String(
    info.electron_version || process.versions.electron || ""
  ).trim();
  const appSha256 = String(info.app_sha256 || "").trim().toLowerCase();
  const manifestPublicKey = String(info.manifest_public_key || "").trim();

  return {
    version,
    commit,
    hasBuildInfo,
    builtAt,
    electronVersion,
    appSha256,
    manifestPublicKey,
    buildId: commit && commit !== "dev" ? `${version}+${commit}` : version,
  };
}

function isHexSha256(str) {
  return typeof str === "string" && /^[0-9a-f]{64}$/i.test(str.trim());
}

function requestBuffer(targetUrl, timeoutMs = 20000) {
  return new Promise((resolve, reject) => {
    let parsed;
    try {
      parsed = new URL(targetUrl);
    } catch (err) {
      reject(err);
      return;
    }
    if (!isAllowedUpdateUrl(parsed)) {
      reject(new Error(`Refusing insecure update URL: ${parsed.protocol}//${parsed.host}`));
      return;
    }
    const mod = parsed.protocol === "https:" ? https : http;
    const req = mod.request(
      parsed,
      {
        method: "GET",
        headers: {
          Accept: "*/*",
          "Cache-Control": "no-cache",
          "User-Agent": "23step-overlay-updater",
        },
        timeout: timeoutMs,
      },
      (res) => {
        if (
          res.statusCode &&
          res.statusCode >= 300 &&
          res.statusCode < 400 &&
          res.headers.location
        ) {
          res.resume();
          const next = new URL(res.headers.location, parsed).toString();
          resolve(requestBuffer(next, timeoutMs));
          return;
        }
        const chunks = [];
        res.on("data", (c) => chunks.push(c));
        res.on("end", () => {
          resolve({
            status: res.statusCode || 500,
            body: Buffer.concat(chunks),
          });
        });
      }
    );
    req.on("timeout", () => req.destroy(new Error("request timeout")));
    req.on("error", reject);
    req.end();
  });
}

function downloadToFileVerified(targetUrl, destFile, expectedSha256, timeoutMs = 120000) {
  return new Promise((resolve, reject) => {
    let parsed;
    try {
      parsed = new URL(targetUrl);
    } catch (err) {
      reject(err);
      return;
    }
    if (!isAllowedUpdateUrl(parsed)) {
      reject(new Error(`Refusing insecure update URL: ${parsed.protocol}//${parsed.host}`));
      return;
    }
    const mod = parsed.protocol === "https:" ? https : http;
    const req = mod.request(
      parsed,
      {
        method: "GET",
        headers: {
          Accept: "application/octet-stream",
          "Cache-Control": "no-cache",
          "User-Agent": "23step-overlay-updater",
        },
        timeout: timeoutMs,
      },
      (res) => {
        if (
          res.statusCode &&
          res.statusCode >= 300 &&
          res.statusCode < 400 &&
          res.headers.location
        ) {
          res.resume();
          const next = new URL(res.headers.location, parsed).toString();
          resolve(downloadToFileVerified(next, destFile, expectedSha256, timeoutMs));
          return;
        }
        if (res.statusCode !== 200) {
          res.resume();
          reject(new Error(`HTTP ${res.statusCode} downloading update`));
          return;
        }
        fs.mkdirSync(path.dirname(destFile), { recursive: true, mode: 0o700 });
        const hash = crypto.createHash("sha256");
        const out = fs.createWriteStream(destFile, { mode: 0o600 });
        let settled = false;
        const fail = (err) => {
          if (settled) return;
          settled = true;
          try {
            out.destroy();
          } catch (_e) {}
          try {
            fs.unlinkSync(destFile);
          } catch (_e) {}
          reject(err);
        };
        res.on("data", (chunk) => {
          hash.update(chunk);
        });
        res.on("error", fail);
        out.on("error", fail);
        out.on("finish", () => {
          if (settled) return;
          settled = true;
          const got = hash.digest("hex").toLowerCase();
          if (got !== expectedSha256.toLowerCase()) {
            try {
              fs.unlinkSync(destFile);
            } catch (_e) {}
            reject(
              new Error(`Checksum mismatch (expected ${expectedSha256.slice(0, 12)}, got ${got.slice(0, 12)})`)
            );
            return;
          }
          resolve(got);
        });
        res.pipe(out);
      }
    );
    req.on("timeout", () => req.destroy(new Error("download timeout")));
    req.on("error", reject);
    req.end();
  });
}

function swapDirectoriesAtomic(targetDir, replacementDir) {
  const backupDir = `${targetDir}.prev-${process.pid}`;
  fs.rmSync(backupDir, { recursive: true, force: true });
  const targetExisted = fs.existsSync(targetDir);
  if (targetExisted) {
    fs.renameSync(targetDir, backupDir);
  }
  try {
    fs.renameSync(replacementDir, targetDir);
  } catch (err) {
    if (targetExisted && fs.existsSync(backupDir) && !fs.existsSync(targetDir)) {
      try {
        fs.renameSync(backupDir, targetDir);
      } catch (_rollbackErr) {}
    }
    throw err;
  }
  if (targetExisted) {
    fs.rmSync(backupDir, { recursive: true, force: true });
  }
}

function swapFileAtomic(targetFile, replacementFile) {
  const backupFile = `${targetFile}.prev-${process.pid}`;
  fs.rmSync(backupFile, { force: true });
  const targetExisted = fs.existsSync(targetFile);
  if (targetExisted) {
    fs.renameSync(targetFile, backupFile);
  }
  try {
    fs.renameSync(replacementFile, targetFile);
  } catch (err) {
    if (targetExisted && fs.existsSync(backupFile) && !fs.existsSync(targetFile)) {
      try {
        fs.renameSync(backupFile, targetFile);
      } catch (_rollbackErr) {}
    }
    throw err;
  }
  if (targetExisted) {
    fs.rmSync(backupFile, { force: true });
  }
}

function createOverlayUpdater(opts) {
  const {
    appDir = __dirname,
    userDataDir = path.join(os.tmpdir(), "23step-overlay-userdata"),
    isPackaged = false,
    platform = process.platform,
    arch = process.arch,
    execPath = process.execPath,
    resourcesPath = process.resourcesPath || "",
    manifestPublicKey = "",
    inspectMacBundleSignature = detectMacBundleCodeSignStatus,
    verifyMacBundleSignature = verifyMacBundleCodeSign,
    getApiUrl = () => "https://api.23step.com",
    isAutoUpdateEnabled = () => true,
    canAutoRestartNow = () => false,
    onRelaunch = () => {},
    onStatusChange = () => {},
  } = opts || {};

  const forcePackaged = detectPackagedBundle({
    isPackaged,
    appDir,
    execPath,
    platform,
  });
  const noAutoEnv = ["1", "true", "yes", "on"].includes(
    String(process.env.STEP23_NO_AUTO_UPDATE || "").trim().toLowerCase()
  );

  let localInfo = loadLocalBuildInfo(appDir);
  const bootSourceFingerprint = !forcePackaged
    ? computeSourceFingerprint(appDir)
    : "";
  const bootVersion = localInfo.version;
  const bootCommit = localInfo.commit;
  let stagedPlan = null;
  let pollTimer = null;
  let idleApplyTimer = null;
  let busy = false;

  let status = {
    state: forcePackaged ? "idle" : "dev_mode",
    detail: forcePackaged ? "" : "Running from source checkout",
    currentVersion: bootVersion,
    currentCommit: bootCommit,
    electronVersion: localInfo.electronVersion,
    availableVersion: "",
    availableCommit: "",
    lastCheckedAt: "",
  };

  function emit(patch) {
    status = { ...status, ...patch };
    onStatusChange(getSnapshot());
  }

  function getSnapshot() {
    return { ...status };
  }

  function resolveInstallPaths() {
    const customAppTarget = process.env.STEP23_OVERLAY_APP_TARGET;
    const customBundleTarget = process.env.STEP23_OVERLAY_BUNDLE_TARGET;
    const normAppDir = String(appDir || "").replace(/\\/g, "/");
    const appDirIsAsar =
      normAppDir.endsWith(".asar") || normAppDir.includes(".asar/");

    if (customAppTarget || customBundleTarget) {
      const targetAsar =
        customAppTarget && customAppTarget.endsWith(".asar")
          ? customAppTarget
          : "";
      return {
        appPayloadDir: targetAsar ? "" : customAppTarget || path.join(appDir),
        appAsarPath: targetAsar,
        usesAsar: !!targetAsar || appDirIsAsar,
        bundleTargetDir: customBundleTarget || "",
        macAppBundle:
          platform === "darwin" && customBundleTarget && customBundleTarget.endsWith(".app")
            ? customBundleTarget
            : "",
      };
    }
    if (platform === "darwin") {
      // execPath inside packaged Electron on macOS: <App>.app/Contents/MacOS/<Executable>
      const macBundle = path.resolve(execPath, "../../..");
      const isValidApp = macBundle.endsWith(".app") && fs.existsSync(macBundle);
      const resDir = resourcesPath || (isValidApp ? path.join(macBundle, "Contents", "Resources") : "");
      const asarPath = resDir ? path.join(resDir, "app.asar") : "";
      const usesAsar = appDirIsAsar || (!!asarPath && fs.existsSync(asarPath));
      return {
        appPayloadDir: resDir ? path.join(resDir, "app") : appDir,
        appAsarPath: usesAsar ? asarPath : "",
        usesAsar,
        bundleTargetDir: isValidApp ? macBundle : "",
        macAppBundle: isValidApp ? macBundle : "",
      };
    }
    const resDir = resourcesPath || (execPath ? path.join(path.dirname(execPath), "resources") : "");
    const asarPath = resDir ? path.join(resDir, "app.asar") : "";
    const usesAsar = appDirIsAsar || (!!asarPath && fs.existsSync(asarPath));
    return {
      appPayloadDir: resDir ? path.join(resDir, "app") : appDir,
      appAsarPath: usesAsar ? asarPath : "",
      usesAsar,
      bundleTargetDir: path.dirname(execPath),
      macAppBundle: "",
    };
  }

  function dirWritable(dirPath) {
    if (!dirPath) return false;
    try {
      fs.accessSync(dirPath, fs.constants.W_OK);
      return true;
    } catch (_e) {
      return false;
    }
  }

  async function verifySidecarSha256(apiBase, assetName, manifestSha) {
    const sumRes = await requestBuffer(`${apiBase}/dist/${assetName}.sha256`, 15000);
    if (sumRes.status !== 200) {
      if (isHexSha256(manifestSha)) return manifestSha.toLowerCase();
      throw new Error(`HTTP ${sumRes.status} fetching ${assetName}.sha256`);
    }
    const firstToken = sumRes.body
      .toString("utf8")
      .trim()
      .split(/\s+/)[0];
    if (!isHexSha256(firstToken)) {
      throw new Error(`Invalid sha256 sidecar for ${assetName}`);
    }
    const sidecarSha = firstToken.toLowerCase();
    if (isHexSha256(manifestSha) && manifestSha.toLowerCase() !== sidecarSha) {
      throw new Error(`Manifest and sha256 sidecar mismatch for ${assetName}`);
    }
    return sidecarSha;
  }

  function checkDevSourceChanged() {
    if (forcePackaged || !bootSourceFingerprint) return false;
    const diskFingerprint = computeSourceFingerprint(appDir);
    if (!diskFingerprint || diskFingerprint === bootSourceFingerprint) {
      return false;
    }
    const diskInfo = loadLocalBuildInfo(appDir);
    stagedPlan = {
      kind: "dev_reload",
      readyDir: appDir,
      version: diskInfo.version || bootVersion,
      commit: diskInfo.commit || bootCommit,
    };
    emit({
      state: "ready",
      detail: `Local source updated (${diskInfo.commit || "disk"}) — restart to apply`,
      currentVersion: bootVersion,
      currentCommit: bootCommit,
      availableVersion: diskInfo.version || bootVersion,
      availableCommit: diskInfo.commit || "",
      lastCheckedAt: new Date().toISOString(),
    });
    maybeScheduleIdleRestart();
    return true;
  }

  function detectLinuxPackageManager(bundleDir) {
    if (platform !== "linux" || !bundleDir) return "";
    const markerFile = path.join(bundleDir, ".23step-package-manager");
    try {
      const raw = fs.readFileSync(markerFile, "utf8").trim().toLowerCase();
      if (["apt", "rpm", "pacman", "flatpak", "system"].includes(raw)) {
        return raw;
      }
    } catch (_e) {}
    const norm = String(bundleDir).replace(/\\/g, "/");
    if ((norm === "/opt/23step-overlay" || norm.startsWith("/opt/23step-overlay/")) && !dirWritable(bundleDir)) {
      if (fs.existsSync("/var/lib/dpkg/info/23step-overlay.list")) return "apt";
      if (fs.existsSync("/var/lib/rpm")) return "rpm";
      return "system";
    }
    return "";
  }

  function linuxPackageUpgradeHint(manager) {
    switch (manager) {
      case "apt":
        return "sudo apt-get update && sudo apt-get install --only-upgrade 23step-overlay";
      case "rpm":
        return "sudo dnf upgrade 23step-overlay";
      case "pacman":
        return "yay -Syu 23step-overlay-bin";
      case "flatpak":
        return "flatpak update com.23step.overlay";
      default:
        return "upgrade 23step-overlay with your Linux package manager";
    }
  }

  function formatBuildLabel(version, commit) {
    const v = String(version || "").trim();
    const c = String(commit || "").trim();
    if (v && c && c !== "dev" && !v.includes(c)) return `${v} (${c})`;
    return v || c || "latest";
  }

  async function checkForUpdates(options = {}) {
    const {
      download = isAutoUpdateEnabled() && !noAutoEnv,
      applyNow = false,
    } = options;
    if (busy) return getSnapshot();
    busy = true;

    try {
      if (checkDevSourceChanged()) {
        if (applyNow && stagedPlan && !noAutoEnv) {
          applyStagedUpdate({ relaunch: true });
        }
        return getSnapshot();
      }

      localInfo = loadLocalBuildInfo(appDir);
      const apiBase = String(getApiUrl() || "https://api.23step.com").replace(/\/+$/, "");
      emit({
        state: "checking",
        detail: "Checking for updates…",
        currentVersion: forcePackaged ? localInfo.version : bootVersion,
        currentCommit: forcePackaged ? localInfo.commit : bootCommit,
      });

      const manRes = await requestBuffer(`${apiBase}/dist/manifest.json`, 15000);
      if (manRes.status === 404) {
        emit({
          state: forcePackaged ? "up_to_date" : "dev_mode",
          detail: "No release manifest published yet",
          lastCheckedAt: new Date().toISOString(),
        });
        return getSnapshot();
      }
      if (manRes.status !== 200) {
        throw new Error(`Manifest returned HTTP ${manRes.status}`);
      }

      const pinnedPubKey = String(
        manifestPublicKey ||
          process.env.STEP23_MANIFEST_PUBKEY ||
          localInfo.manifestPublicKey ||
          ""
      ).trim();
      if (pinnedPubKey) {
        const sigRes = await requestBuffer(`${apiBase}/dist/manifest.json.sig`, 15000);
        if (sigRes.status !== 200) {
          throw new Error(
            `Manifest signature verification failed (HTTP ${sigRes.status} fetching manifest.json.sig)`
          );
        }
        let sigValid = false;
        try {
          sigValid = verifyManifestSignature(
            manRes.body,
            sigRes.body.toString("utf8"),
            pinnedPubKey
          );
        } catch (sigErr) {
          throw new Error(
            `Manifest signature verification failed: ${sigErr && sigErr.message ? sigErr.message : "invalid signature"}`
          );
        }
        if (!sigValid) {
          throw new Error("Manifest signature verification failed: invalid Ed25519 signature");
        }
      }

      const manifest = JSON.parse(manRes.body.toString("utf8")) || {};
      const assets = manifest.assets || {};
      const bundleName = fullBundleAssetName(platform, arch);
      const appAsset = assets[APP_PAYLOAD_ASSET];
      const bundleAsset = bundleName ? assets[bundleName] : null;

      if (!appAsset && !bundleAsset) {
        const manCommit = String(manifest.commit || "").trim();
        const missingOverlay =
          manCommit &&
          localInfo.commit &&
          localInfo.commit !== "dev" &&
          manCommit !== localInfo.commit;
        emit({
          state: forcePackaged ? "up_to_date" : "dev_mode",
          detail: missingOverlay
            ? `Desktop bundle not yet in manifest (${manCommit})`
            : "Up to date",
          lastCheckedAt: new Date().toISOString(),
        });
        return getSnapshot();
      }

      const remoteElectron = String(
        (bundleAsset && bundleAsset.electron_version) ||
          (appAsset && appAsset.electron_version) ||
          manifest.electron_version ||
          ""
      ).trim();
      const remoteVersion = String(
        (appAsset && appAsset.version) ||
          (bundleAsset && bundleAsset.version) ||
          manifest.version ||
          ""
      ).trim();
      const remoteCommit = String(
        (appAsset && appAsset.commit) ||
          (bundleAsset && bundleAsset.commit) ||
          manifest.commit ||
          ""
      ).trim();

      const paths = resolveInstallPaths();
      const runningMacSigStatus =
        platform === "darwin" && paths.macAppBundle
          ? inspectMacBundleSignature(paths.macAppBundle)
          : "unsigned";
      const macRequiresFullBundle =
        platform === "darwin" &&
        (runningMacSigStatus === "developer_id" || paths.usesAsar);
      const macCanUpgradeToSignedBundle =
        forcePackaged &&
        platform === "darwin" &&
        runningMacSigStatus !== "developer_id" &&
        !!(bundleAsset && bundleAsset.signed === true) &&
        !!(paths.bundleTargetDir && dirWritable(path.dirname(paths.bundleTargetDir)));
      const sameElectron =
        !remoteElectron ||
        !localInfo.electronVersion ||
        remoteElectron === localInfo.electronVersion;

      let chosenKind = "";
      let chosenAssetName = "";
      let chosenMeta = null;

      const appTargetPath = paths.usesAsar ? paths.appAsarPath : paths.appPayloadDir;
      if (macRequiresFullBundle || macCanUpgradeToSignedBundle) {
        if (!bundleAsset) {
          throw new Error(
            "Signed or ASAR macOS build requires a full macOS bundle update; refusing in-place mutation"
          );
        }
        chosenKind = "full_bundle";
        chosenAssetName = bundleName;
        chosenMeta = bundleAsset;
      } else if (
        sameElectron &&
        appAsset &&
        appTargetPath &&
        dirWritable(path.dirname(appTargetPath))
      ) {
        chosenKind = "app_payload";
        chosenAssetName = APP_PAYLOAD_ASSET;
        chosenMeta = appAsset;
      } else if (
        bundleAsset &&
        paths.bundleTargetDir &&
        dirWritable(path.dirname(paths.bundleTargetDir))
      ) {
        chosenKind = "full_bundle";
        chosenAssetName = bundleName;
        chosenMeta = bundleAsset;
      } else if (appAsset) {
        chosenKind = "app_payload";
        chosenAssetName = APP_PAYLOAD_ASSET;
        chosenMeta = appAsset;
      } else {
        chosenKind = "full_bundle";
        chosenAssetName = bundleName;
        chosenMeta = bundleAsset;
      }

      const remoteSha = String((chosenMeta && chosenMeta.sha256) || "").toLowerCase();
      const remoteAppSha = String((appAsset && appAsset.sha256) || "").toLowerCase();
      let isUpToDate = false;
      if (localInfo.appSha256 && remoteAppSha) {
        isUpToDate = localInfo.appSha256 === remoteAppSha && sameElectron;
      } else if (
        localInfo.commit &&
        localInfo.commit !== "dev" &&
        remoteCommit
      ) {
        isUpToDate =
          localInfo.commit === remoteCommit &&
          (!remoteVersion || localInfo.version === remoteVersion) &&
          sameElectron;
      }
      if (macCanUpgradeToSignedBundle) {
        // Force a one-time migration from legacy ad-hoc/unsigned macOS bundles
        // to the Developer ID-signed full bundle so macOS Keychain ACLs remain
        // bound to a stable Designated Requirement instead of re-prompting on
        // every ad-hoc re-sign.
        isUpToDate = false;
      }

      if (isUpToDate) {
        stagedPlan = null;
        emit({
          state: forcePackaged ? "up_to_date" : "dev_mode",
          detail: "Up to date",
          availableVersion: "",
          availableCommit: "",
          lastCheckedAt: new Date().toISOString(),
        });
        return getSnapshot();
      }

      if (!forcePackaged) {
        emit({
          state: "dev_mode",
          detail: remoteVersion
            ? `Release ${remoteVersion} (${remoteCommit || "latest"}) available (running from source)`
            : "Running from source checkout",
          availableVersion: remoteVersion,
          availableCommit: remoteCommit,
          lastCheckedAt: new Date().toISOString(),
        });
        return getSnapshot();
      }

      const buildLabel = formatBuildLabel(remoteVersion, remoteCommit);

      const linuxPkgMgr = detectLinuxPackageManager(paths.bundleTargetDir);
      if (linuxPkgMgr) {
        const upgradeCmd = linuxPackageUpgradeHint(linuxPkgMgr);
        emit({
          state: "available",
          detail: `Update ${buildLabel} available (managed by ${linuxPkgMgr}) — run: ${upgradeCmd}`,
          availableVersion: remoteVersion,
          availableCommit: remoteCommit,
          managedBy: linuxPkgMgr,
          upgradeCommand: upgradeCmd,
          lastCheckedAt: new Date().toISOString(),
        });
        return getSnapshot();
      }

      if (
        stagedPlan &&
        stagedPlan.expectedSha === remoteSha &&
        fs.existsSync(stagedPlan.readyDir)
      ) {
        emit({
          state: "ready",
          detail: `Update ${buildLabel} ready to install`,
          availableVersion: remoteVersion,
          availableCommit: remoteCommit,
          lastCheckedAt: new Date().toISOString(),
        });
        if (applyNow && !noAutoEnv) {
          applyStagedUpdate({ relaunch: true });
        } else {
          maybeScheduleIdleRestart();
        }
        return getSnapshot();
      }

      emit({
        state: download ? "downloading" : "available",
        detail: download
          ? `Downloading update ${buildLabel}…`
          : `Update ${buildLabel} available`,
        availableVersion: remoteVersion,
        availableCommit: remoteCommit,
        lastCheckedAt: new Date().toISOString(),
      });

      if (!download) {
        return getSnapshot();
      }

      const expectedSha = await verifySidecarSha256(apiBase, chosenAssetName, remoteSha);
      const stageBaseParent =
        chosenKind === "app_payload"
          ? path.dirname(appTargetPath || paths.appPayloadDir)
          : path.dirname(paths.bundleTargetDir || userDataDir);
      const workRoot = dirWritable(stageBaseParent)
        ? path.join(stageBaseParent, `.step23-update-${process.pid}`)
        : path.join(userDataDir, "updates", `stage-${process.pid}`);

      fs.rmSync(workRoot, { recursive: true, force: true });
      fs.mkdirSync(workRoot, { recursive: true, mode: 0o700 });

      const archiveFile = path.join(workRoot, chosenAssetName);
      await downloadToFileVerified(
        `${apiBase}/dist/${chosenAssetName}`,
        archiveFile,
        expectedSha
      );

      const extractDir = path.join(workRoot, "extracted");
      fs.mkdirSync(extractDir, { recursive: true, mode: 0o755 });

      let readyDir = "";
      let isAsarSwap = false;
      if (chosenKind === "app_payload") {
        execFileSync("tar", ["-xzf", archiveFile, "-C", extractDir]);
        const extractedAsar = path.join(extractDir, "app.asar");
        if (paths.usesAsar && paths.appAsarPath && fs.existsSync(extractedAsar)) {
          readyDir = extractedAsar;
          isAsarSwap = true;
        } else {
          const candidate = fs.existsSync(path.join(extractDir, "app", "main.js"))
            ? path.join(extractDir, "app")
            : extractDir;
          if (
            !fs.existsSync(path.join(candidate, "main.js")) ||
            !fs.existsSync(path.join(candidate, "package.json"))
          ) {
            throw new Error("Extracted app update is missing main.js or package.json");
          }
          // Stamp the verified archive digest so subsequent checks are content-addressed.
          try {
            const biPath = path.join(candidate, "build-info.json");
            const existingBi = fs.existsSync(biPath)
              ? JSON.parse(fs.readFileSync(biPath, "utf8"))
              : {};
            fs.writeFileSync(
              biPath,
              JSON.stringify({ ...existingBi, app_sha256: expectedSha }, null, 2) + "\n",
              "utf8"
            );
          } catch (_e) {}
          readyDir = candidate;
        }
      } else if (chosenAssetName.endsWith(".zip")) {
        if (platform === "darwin" && fs.existsSync("/usr/bin/ditto")) {
          execFileSync("/usr/bin/ditto", ["-x", "-k", archiveFile, extractDir]);
        } else {
          execFileSync("unzip", ["-q", archiveFile, "-d", extractDir]);
        }
        const appBundle = path.join(extractDir, "23step Overlay.app");
        if (!fs.existsSync(path.join(appBundle, "Contents", "Info.plist"))) {
          throw new Error("Extracted macOS archive does not contain a valid .app bundle");
        }
        if (platform === "darwin") {
          const incomingSigStatus = inspectMacBundleSignature(appBundle);
          const expectedSignedBundle = !!(chosenMeta && chosenMeta.signed === true);
          if (
            runningMacSigStatus === "developer_id" &&
            incomingSigStatus !== "developer_id"
          ) {
            throw new Error(
              "Refusing to downgrade signed macOS app to an unsigned or ad-hoc build"
            );
          }
          if (expectedSignedBundle && incomingSigStatus !== "developer_id") {
            throw new Error(
              "Refusing unsigned or ad-hoc macOS bundle when manifest advertised a signed release"
            );
          }
          if (incomingSigStatus === "developer_id") {
            verifyMacBundleSignature(appBundle);
          }
        }
        readyDir = appBundle;
      } else {
        execFileSync("tar", ["-xzf", archiveFile, "-C", extractDir]);
        const linuxBundle = path.join(extractDir, "23step-overlay");
        if (!fs.existsSync(path.join(linuxBundle, "23step-overlay"))) {
          throw new Error("Extracted Linux archive is missing 23step-overlay executable");
        }
        readyDir = linuxBundle;
      }

      try {
        fs.unlinkSync(archiveFile);
      } catch (_e) {}

      stagedPlan = {
        kind: chosenKind,
        isAsarSwap,
        assetName: chosenAssetName,
        expectedSha,
        workRoot,
        readyDir,
        version: remoteVersion,
        commit: remoteCommit,
        paths,
      };

      emit({
        state: "ready",
        detail: `Update ${buildLabel} ready`,
        availableVersion: remoteVersion,
        availableCommit: remoteCommit,
      });

      if (applyNow && !noAutoEnv) {
        applyStagedUpdate({ relaunch: true });
      } else {
        maybeScheduleIdleRestart();
      }
      return getSnapshot();
    } catch (err) {
      emit({
        state: "error",
        detail: err && err.message ? err.message : "Update check failed",
        lastCheckedAt: new Date().toISOString(),
      });
      return getSnapshot();
    } finally {
      busy = false;
    }
  }

  function applyStagedUpdate({ relaunch = true } = {}) {
    if (!stagedPlan || !fs.existsSync(stagedPlan.readyDir)) {
      return false;
    }
    const plan = stagedPlan;
    stagedPlan = null;

    if (plan.kind === "dev_reload") {
      if (relaunch) {
        onRelaunch();
      }
      return true;
    }

    if (plan.kind === "app_payload") {
      if (plan.isAsarSwap) {
        const targetAsar = plan.paths.appAsarPath;
        if (!targetAsar || !dirWritable(path.dirname(targetAsar))) {
          throw new Error("Application resources directory is not writable");
        }
        swapFileAtomic(targetAsar, plan.readyDir);
      } else {
        const targetAppDir = plan.paths.appPayloadDir;
        if (!targetAppDir || !dirWritable(path.dirname(targetAppDir))) {
          throw new Error("Application resources directory is not writable");
        }
        swapDirectoriesAtomic(targetAppDir, plan.readyDir);
      }
    } else {
      const targetBundle = plan.paths.bundleTargetDir;
      if (!targetBundle || !dirWritable(path.dirname(targetBundle))) {
        throw new Error("Application install directory is not writable");
      }
      swapDirectoriesAtomic(targetBundle, plan.readyDir);
    }

    try {
      if (plan.workRoot) {
        fs.rmSync(plan.workRoot, { recursive: true, force: true });
      }
    } catch (_e) {}

    localInfo = loadLocalBuildInfo(appDir);
    emit({
      state: "up_to_date",
      detail: `Updated to ${plan.version || plan.commit}`,
      currentVersion: plan.version || localInfo.version,
      currentCommit: plan.commit || localInfo.commit,
      availableVersion: "",
      availableCommit: "",
    });

    if (relaunch) {
      onRelaunch({
        kind: plan.kind,
        bundleTargetDir: plan.paths ? plan.paths.bundleTargetDir : "",
      });
    }
    return true;
  }

  function maybeScheduleIdleRestart() {
    if (idleApplyTimer) clearTimeout(idleApplyTimer);
    if (!stagedPlan || !isAutoUpdateEnabled() || noAutoEnv) return;
    idleApplyTimer = setTimeout(() => {
      idleApplyTimer = null;
      if (!stagedPlan || !isAutoUpdateEnabled() || noAutoEnv) return;
      if (canAutoRestartNow()) {
        try {
          applyStagedUpdate({ relaunch: true });
        } catch (err) {
          emit({
            state: "error",
            detail: err && err.message ? err.message : "Failed to apply update",
          });
        }
      }
    }, 2500);
  }

  function notifyIdleStateChanged() {
    if (stagedPlan && isAutoUpdateEnabled() && !noAutoEnv && canAutoRestartNow()) {
      maybeScheduleIdleRestart();
    }
  }

  function startBackgroundLoop() {
    stopBackgroundLoop();
    const intervalMs = Math.max(
      10000,
      Number(process.env.STEP23_OVERLAY_UPDATE_INTERVAL_MS) ||
        DEFAULT_CHECK_INTERVAL_MS
    );
    const startupTimer = setTimeout(() => {
      if (isAutoUpdateEnabled() && !noAutoEnv) {
        checkForUpdates({ download: true }).catch(() => {});
      }
    }, 6000);
    if (typeof startupTimer.unref === "function") startupTimer.unref();

    pollTimer = setInterval(() => {
      if (isAutoUpdateEnabled() && !noAutoEnv) {
        checkForUpdates({ download: true }).catch(() => {});
      }
    }, intervalMs);
    if (typeof pollTimer.unref === "function") pollTimer.unref();
  }

  function stopBackgroundLoop() {
    if (pollTimer) {
      clearInterval(pollTimer);
      pollTimer = null;
    }
    if (idleApplyTimer) {
      clearTimeout(idleApplyTimer);
      idleApplyTimer = null;
    }
  }

  return {
    getSnapshot,
    checkForUpdates,
    applyStagedUpdate,
    hasStagedUpdate: () => !!stagedPlan,
    notifyIdleStateChanged,
    startBackgroundLoop,
    stopBackgroundLoop,
  };
}

function cleanHostname(raw) {
  if (typeof raw !== "string") return "";
  const stripped = raw
    .replace(/[\u0000-\u001f\u007f]+/g, " ")
    .trim()
    .replace(/\.+$/, "");
  if (!stripped) return "";
  return Array.from(stripped).slice(0, 255).join("");
}

function resolveLocalHostname(env = process.env) {
  const fromEnv = cleanHostname(env && env.STEP23_HOSTNAME ? String(env.STEP23_HOSTNAME) : "");
  if (fromEnv) return fromEnv;
  try {
    return cleanHostname(os.hostname() || "");
  } catch (_e) {
    return "";
  }
}

module.exports = {
  APP_PAYLOAD_ASSET,
  fullBundleAssetName,
  loadLocalBuildInfo,
  detectPackagedBundle,
  computeSourceFingerprint,
  createOverlayUpdater,
  cleanHostname,
  resolveLocalHostname,
  isAllowedUpdateUrl,
  parseEd25519PublicKey,
  parseEd25519PublicKeys,
  verifyManifestSignature,
  detectMacBundleCodeSignStatus,
};
