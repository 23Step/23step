"use strict";

const crypto = require("crypto");
const fs = require("fs");
const http = require("http");
const https = require("https");
const os = require("os");
const path = require("path");
const { execFile, execFileSync, spawnSync } = require("child_process");

// Electron patches Node's `fs` module to treat `.asar` files as virtual
// read-only directories, causing `fs.rmSync` / `fs.renameSync` on staged or
// installed app bundles containing `app.asar` to fail with
// `ENOTDIR: not a directory, rmdir '.../app.asar'`.
// Use `original-fs` (when running in Electron) + synchronous `process.noAsar`
// for all real-disk staging, cleanup, and atomic swap operations, while
// keeping `fs` for reading metadata from inside the running `app.asar`.
function loadOriginalFs() {
  try {
    return require("original-fs");
  } catch (_e) {
    return fs;
  }
}

const defaultDiskFs = loadOriginalFs();

function withNoAsar(fn) {
  const prev = process.noAsar;
  process.noAsar = true;
  try {
    return fn();
  } finally {
    if (prev === undefined) {
      delete process.noAsar;
    } else {
      process.noAsar = prev;
    }
  }
}

function removePathSync(targetPath, options = {}, diskFs = defaultDiskFs) {
  const { recursive = true, force = true } = options;
  return withNoAsar(() =>
    diskFs.rmSync(targetPath, {
      recursive,
      force,
      maxRetries: 3,
      retryDelay: 100,
    })
  );
}

function rawExistsSync(targetPath, diskFs = defaultDiskFs) {
  return withNoAsar(() => diskFs.existsSync(targetPath));
}

function rawRenameSync(oldPath, newPath, diskFs = defaultDiskFs) {
  return withNoAsar(() => diskFs.renameSync(oldPath, newPath));
}

function rawUnlinkSync(targetPath, diskFs = defaultDiskFs) {
  return withNoAsar(() => diskFs.unlinkSync(targetPath));
}

function rawMkdirSync(targetPath, options, diskFs = defaultDiskFs) {
  return withNoAsar(() => diskFs.mkdirSync(targetPath, options));
}

const APP_PAYLOAD_ASSET = "23step-overlay-app.tar.gz";
const DEFAULT_UPDATE_URL = "https://github.com/23Step/23step/releases/latest/download";
const DEFAULT_CHECK_INTERVAL_MS = 30 * 60 * 1000;
const MAX_REDIRECTS = 8;
const DEFAULT_APPLE_TEAM_ID = "2879R39WBH";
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

function resolveUpdateFeedUrls(rawBase) {
  const cleaned = String(rawBase || DEFAULT_UPDATE_URL)
    .trim()
    .replace(/\/+$/, "");
  const base = cleaned || DEFAULT_UPDATE_URL;
  let feedBase = "";
  let isLegacyDist = false;

  if (/\/manifest\.json$/i.test(base)) {
    feedBase = base.replace(/\/manifest\.json$/i, "");
    isLegacyDist = /\/dist$/i.test(feedBase);
  } else if (/\/dist$/i.test(base)) {
    feedBase = base;
    isLegacyDist = true;
  } else if (/\/releases\/(?:latest\/download|download\/[^/]+)$/i.test(base)) {
    feedBase = base;
    isLegacyDist = false;
  } else {
    feedBase = `${base}/dist`;
    isLegacyDist = true;
  }

  return {
    feedBase,
    manifestUrl: `${feedBase}/manifest.json`,
    signatureUrl: `${feedBase}/manifest.json.sig`,
    isLegacyDist,
  };
}

function resolveAssetDownloadUrl(manifestUrl, assetMeta, assetKey, feedBase) {
  const rawUrl =
    assetMeta && typeof assetMeta.url === "string" ? assetMeta.url.trim() : "";
  const resolved = rawUrl
    ? new URL(rawUrl, manifestUrl)
    : new URL(assetKey, `${String(feedBase || "").replace(/\/+$/, "")}/`);
  if (!isAllowedUpdateUrl(resolved)) {
    throw new Error(`Refusing insecure update URL: ${resolved.protocol}//${resolved.host}`);
  }
  return resolved.toString();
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

function detectMacBundleCodeSignStatus(macAppBundle, expectedTeamId = process.env.STEP23_APPLE_TEAM_ID || DEFAULT_APPLE_TEAM_ID) {
  if (!macAppBundle || !rawExistsSync(macAppBundle)) return "unsigned";
  try {
    const res = spawnSync("/usr/bin/codesign", ["-dvv", macAppBundle], {
      encoding: "utf8",
      timeout: 10000,
    });
    if (res.status !== 0) return "unsigned";
    const output = `${res.stdout || ""}\n${res.stderr || ""}`;
    if (/Signature=adhoc/i.test(output)) return "adhoc";
    if (!/^Authority=Developer ID Application:/m.test(output)) return "unsigned";
    const team = String(expectedTeamId || "").trim();
    if (team && !new RegExp(`^TeamIdentifier=${team.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}\\s*$`, "m").test(output)) {
      return "unsigned";
    }
    return "developer_id";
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
  if (rawExistsSync("/usr/sbin/spctl")) {
    execFileSync(
      "/usr/sbin/spctl",
      ["--assess", "--type", "execute", macAppBundle],
      { stdio: "ignore", timeout: 20000 }
    );
  }
}

function normalizeArch(nodeArch) {
  if (nodeArch === "x64" || nodeArch === "amd64") return "amd64";
  if (nodeArch === "arm64" || nodeArch === "aarch64") return "arm64";
  return nodeArch;
}

function parseSemver(raw) {
  const s = String(raw || "").trim().replace(/^v/i, "").split("+")[0];
  const m = /^(\d+)\.(\d+)\.(\d+)(?:-([0-9A-Za-z.-]+))?$/.exec(s);
  if (!m) return null;
  return {
    major: Number(m[1]),
    minor: Number(m[2]),
    patch: Number(m[3]),
    pre: m[4] ? m[4].split(".") : [],
  };
}

function compareSemver(a, b) {
  const pa = parseSemver(a);
  const pb = parseSemver(b);
  if (!pa || !pb) return null;
  for (const key of ["major", "minor", "patch"]) {
    if (pa[key] !== pb[key]) return pa[key] > pb[key] ? 1 : -1;
  }
  if (pa.pre.length === 0 && pb.pre.length === 0) return 0;
  if (pa.pre.length === 0) return 1;
  if (pb.pre.length === 0) return -1;
  const len = Math.max(pa.pre.length, pb.pre.length);
  for (let i = 0; i < len; i++) {
    if (i >= pa.pre.length) return -1;
    if (i >= pb.pre.length) return 1;
    const ia = pa.pre[i];
    const ib = pb.pre[i];
    if (ia === ib) continue;
    const na = /^\d+$/.test(ia);
    const nb = /^\d+$/.test(ib);
    if (na && nb) return Number(ia) > Number(ib) ? 1 : -1;
    if (na !== nb) return na ? -1 : 1;
    return ia > ib ? 1 : -1;
  }
  return 0;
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
  "update-prompt.js",
  "updater.js",
  "token-store.js",
  "oauth-store.js",
  "index.html",
  "settings.html",
  "update-prompt.html",
  "styles.css",
  "settings.css",
  "update-prompt.css",
  "package.json",
];

function normalizeReleaseKey(version, commit = "") {
  const rawVer = String(version || "").trim().replace(/^v/i, "").split("+")[0].trim();
  if (rawVer && rawVer !== "0.0.0") {
    return rawVer.slice(0, 64);
  }
  const rawCommit = String(commit || "").trim();
  if (rawCommit && rawCommit !== "dev" && rawCommit !== "unknown") {
    return rawCommit.slice(0, 64);
  }
  return "";
}

function buildReleaseNotesUrl(version) {
  const clean = String(version || "").trim().replace(/^v/i, "").split("+")[0].trim();
  if (/^\d+\.\d+\.\d+/.test(clean)) {
    return `https://github.com/23Step/23step/releases/tag/v${clean}`;
  }
  return "https://github.com/23Step/23step/releases/latest";
}

function shouldPromptForUpdate(snap, skippedVersion = "", dismissedKey = "") {
  if (!snap || typeof snap !== "object") return false;
  if (snap.state !== "ready" && snap.state !== "available") return false;
  const key =
    String(snap.releaseKey || "").trim() ||
    normalizeReleaseKey(snap.availableVersion, snap.availableCommit);
  if (!key) return false;
  const skipped = normalizeReleaseKey(skippedVersion);
  if (skipped && skipped === key) return false;
  const dismissed = normalizeReleaseKey(dismissedKey);
  if (dismissed && dismissed === key) return false;
  return true;
}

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
      rawExistsSync(macBundle)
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

function readJsonFromAsarBuffer(buf, relPath) {
  if (!Buffer.isBuffer(buf) || buf.length < 16) return null;
  try {
    const headerSize = buf.readUInt32LE(4);
    const strLen = buf.readUInt32LE(12);
    if (headerSize <= 0 || strLen <= 0 || 16 + strLen > buf.length) return null;
    const dataOffset = 8 + headerSize;
    if (dataOffset > buf.length) return null;
    const header = JSON.parse(buf.subarray(16, 16 + strLen).toString("utf8"));
    const parts = String(relPath || "").replace(/\\/g, "/").split("/").filter(Boolean);
    let node = header;
    for (const part of parts) {
      if (!node || !node.files || !node.files[part]) return null;
      node = node.files[part];
    }
    const size = Number(node.size);
    const offset = Number(node.offset);
    if (!Number.isFinite(size) || !Number.isFinite(offset) || size < 0 || offset < 0) {
      return null;
    }
    const start = dataOffset + offset;
    if (start + size > buf.length) return null;
    return JSON.parse(buf.subarray(start, start + size).toString("utf8"));
  } catch (_e) {
    return null;
  }
}

function parseMacInfoPlistBuildInfo(xml) {
  const text = String(xml || "");
  const readKey = (k) => {
    const m = new RegExp(`<key>${k}<\\/key>\\s*<string>([^<]+)<\\/string>`).exec(text);
    return m ? m[1].trim() : "";
  };
  const version = readKey("CFBundleShortVersionString");
  const bundleVer = readKey("CFBundleVersion");
  let commit = "";
  if (version && bundleVer && bundleVer.startsWith(`${version}.`)) {
    commit = bundleVer.slice(version.length + 1).trim();
  }
  return { version, commit };
}

function readOnDiskBuildInfo(paths, diskFs = defaultDiskFs) {
  if (!paths) return null;
  let pkg = null;
  let info = null;
  let hasBuildInfo = false;

  if (paths.usesAsar && paths.appAsarPath && rawExistsSync(paths.appAsarPath, diskFs)) {
    try {
      const buf = withNoAsar(() => diskFs.readFileSync(paths.appAsarPath));
      if (Buffer.isBuffer(buf)) {
        pkg = readJsonFromAsarBuffer(buf, "package.json");
        info = readJsonFromAsarBuffer(buf, "build-info.json");
        if (info && typeof info === "object") hasBuildInfo = true;
      }
    } catch (_e) {}
  }

  if (!hasBuildInfo && !pkg && paths.appPayloadDir && rawExistsSync(paths.appPayloadDir, diskFs)) {
    try {
      const pkgPath = path.join(paths.appPayloadDir, "package.json");
      if (rawExistsSync(pkgPath, diskFs)) {
        pkg = JSON.parse(withNoAsar(() => diskFs.readFileSync(pkgPath, "utf8")));
      }
    } catch (_e) {}
    try {
      const biPath = path.join(paths.appPayloadDir, "build-info.json");
      if (rawExistsSync(biPath, diskFs)) {
        info = JSON.parse(withNoAsar(() => diskFs.readFileSync(biPath, "utf8")));
        if (info && typeof info === "object") hasBuildInfo = true;
      }
    } catch (_e) {}
  }

  let plistVer = "";
  let plistCommit = "";
  if (paths.macAppBundle) {
    const plistPath = path.join(paths.macAppBundle, "Contents", "Info.plist");
    if (rawExistsSync(plistPath, diskFs)) {
      try {
        const xml = withNoAsar(() => diskFs.readFileSync(plistPath, "utf8"));
        const parsed = parseMacInfoPlistBuildInfo(xml);
        plistVer = parsed.version;
        plistCommit = parsed.commit;
      } catch (_e) {}
    }
  }

  const version = String(
    (info && info.version) || (pkg && pkg.version) || plistVer || ""
  ).trim();
  const commit = String((info && info.commit) || plistCommit || "").trim();
  const appSha256 = String((info && info.app_sha256) || "").trim().toLowerCase();
  const electronVersion = String((info && info.electron_version) || "").trim();

  if (!version && !commit && !appSha256) {
    return null;
  }
  return {
    version,
    commit,
    hasBuildInfo: hasBuildInfo || !!plistVer,
    appSha256,
    electronVersion,
  };
}

function isNewerOnDiskInstall(runningInfo, diskInfo) {
  if (!runningInfo || !diskInfo) return false;
  if (!diskInfo.hasBuildInfo && (!diskInfo.version || diskInfo.version === "0.0.0")) {
    return false;
  }
  const verCmp = compareSemver(diskInfo.version, runningInfo.version);
  if (verCmp !== null) {
    if (verCmp > 0) return true;
    if (verCmp < 0) return false;
  }
  if (diskInfo.appSha256 && runningInfo.appSha256 && diskInfo.appSha256 !== runningInfo.appSha256) {
    return true;
  }
  if (
    diskInfo.commit &&
    diskInfo.commit !== "dev" &&
    diskInfo.commit !== "unknown" &&
    runningInfo.commit &&
    runningInfo.commit !== "dev" &&
    runningInfo.commit !== "unknown" &&
    diskInfo.commit !== runningInfo.commit
  ) {
    return true;
  }
  return false;
}

function isHexSha256(str) {
  return typeof str === "string" && /^[0-9a-f]{64}$/i.test(str.trim());
}

function requestBuffer(targetUrl, timeoutMs = 20000, redirectCount = 0, manifestUrl = "") {
  return new Promise((resolve, reject) => {
    if (redirectCount > MAX_REDIRECTS) {
      reject(new Error("Too many HTTP redirects while fetching update metadata"));
      return;
    }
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
    const nextManifestUrl = parsed.pathname.endsWith("/manifest.json")
      ? parsed.toString()
      : manifestUrl;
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
          resolve(requestBuffer(next, timeoutMs, redirectCount + 1, nextManifestUrl));
          return;
        }
        const chunks = [];
        res.on("data", (c) => chunks.push(c));
        res.on("end", () => {
          resolve({
            status: res.statusCode || 500,
            body: Buffer.concat(chunks),
            finalUrl: parsed.toString(),
            manifestUrl: nextManifestUrl || parsed.toString(),
          });
        });
      }
    );
    req.on("timeout", () => req.destroy(new Error("request timeout")));
    req.on("error", reject);
    req.end();
  });
}

function downloadToFileVerified(
  targetUrl,
  destFile,
  expectedSha256,
  timeoutMs = 120000,
  diskFs = defaultDiskFs,
  redirectCount = 0
) {
  return new Promise((resolve, reject) => {
    if (redirectCount > MAX_REDIRECTS) {
      reject(new Error("Too many HTTP redirects while downloading update"));
      return;
    }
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
          resolve(
            downloadToFileVerified(
              next,
              destFile,
              expectedSha256,
              timeoutMs,
              diskFs,
              redirectCount + 1
            )
          );
          return;
        }
        if (res.statusCode !== 200) {
          res.resume();
          reject(new Error(`HTTP ${res.statusCode} downloading update`));
          return;
        }
        rawMkdirSync(path.dirname(destFile), { recursive: true, mode: 0o700 }, diskFs);
        const hash = crypto.createHash("sha256");
        const out = withNoAsar(() => diskFs.createWriteStream(destFile, { mode: 0o600 }));
        let settled = false;
        const fail = (err) => {
          if (settled) return;
          settled = true;
          try {
            out.destroy();
          } catch (_e) {}
          try {
            rawUnlinkSync(destFile, diskFs);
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
              rawUnlinkSync(destFile, diskFs);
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

function swapDirectoriesAtomic(targetDir, replacementDir, diskFs = defaultDiskFs) {
  const backupDir = `${targetDir}.prev-${process.pid}`;
  removePathSync(backupDir, { recursive: true, force: true }, diskFs);
  const targetExisted = rawExistsSync(targetDir, diskFs);
  if (targetExisted) {
    rawRenameSync(targetDir, backupDir, diskFs);
  }
  try {
    rawRenameSync(replacementDir, targetDir, diskFs);
  } catch (err) {
    if (
      targetExisted &&
      rawExistsSync(backupDir, diskFs) &&
      !rawExistsSync(targetDir, diskFs)
    ) {
      try {
        rawRenameSync(backupDir, targetDir, diskFs);
      } catch (_rollbackErr) {}
    }
    throw err;
  }
  if (targetExisted) {
    try {
      removePathSync(backupDir, { recursive: true, force: true }, diskFs);
    } catch (_cleanupErr) {}
  }
}

function swapFileAtomic(targetFile, replacementFile, diskFs = defaultDiskFs) {
  const backupFile = `${targetFile}.prev-${process.pid}`;
  removePathSync(backupFile, { recursive: false, force: true }, diskFs);
  const targetExisted = rawExistsSync(targetFile, diskFs);
  if (targetExisted) {
    rawRenameSync(targetFile, backupFile, diskFs);
  }
  try {
    rawRenameSync(replacementFile, targetFile, diskFs);
  } catch (err) {
    if (
      targetExisted &&
      rawExistsSync(backupFile, diskFs) &&
      !rawExistsSync(targetFile, diskFs)
    ) {
      try {
        rawRenameSync(backupFile, targetFile, diskFs);
      } catch (_rollbackErr) {}
    }
    throw err;
  }
  if (targetExisted) {
    try {
      removePathSync(backupFile, { recursive: false, force: true }, diskFs);
    } catch (_cleanupErr) {}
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
    managedBy = "",
    homebrewCaskroomDirs = null,
    homebrewAppsDir = "/Applications",
    inspectMacBundleSignature = detectMacBundleCodeSignStatus,
    verifyMacBundleSignature = verifyMacBundleCodeSign,
    diskFs = defaultDiskFs,
    getUpdateUrl = null,
    getApiUrl = null,
    isAutoUpdateEnabled = () => true,
    getSkippedVersion = () => "",
    promptBeforeRestart = false,
    canAutoRestartNow = () => false,
    onAutoApply = null,
    idleApplyDelayMs = 2500,
    onRelaunch = () => {},
    onStatusChange = () => {},
  } = opts || {};

  const resolvedIdleApplyDelayMs =
    typeof idleApplyDelayMs === "number" && Number.isFinite(idleApplyDelayMs)
      ? Math.max(0, idleApplyDelayMs)
      : 2500;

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
  let runningInfo = { ...localInfo };
  const bootSourceFingerprint = !forcePackaged
    ? computeSourceFingerprint(appDir)
    : "";
  const bootVersion = localInfo.version;
  const bootCommit = localInfo.commit;
  let stagedPlan = null;
  let pollTimer = null;
  let diskWatchTimer = null;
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
    releaseKey: "",
    releaseNotesUrl: "",
    skippedVersion: "",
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
      const isValidApp = macBundle.endsWith(".app") && rawExistsSync(macBundle, diskFs);
      const resDir = resourcesPath || (isValidApp ? path.join(macBundle, "Contents", "Resources") : "");
      const asarPath = resDir ? path.join(resDir, "app.asar") : "";
      const usesAsar = appDirIsAsar || (!!asarPath && rawExistsSync(asarPath, diskFs));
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
    const usesAsar = appDirIsAsar || (!!asarPath && rawExistsSync(asarPath, diskFs));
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
      const wOk = diskFs.constants ? diskFs.constants.W_OK : fs.constants.W_OK;
      withNoAsar(() => diskFs.accessSync(dirPath, wOk));
      return true;
    } catch (_e) {
      return false;
    }
  }

  function resolveConfiguredUpdateUrl() {
    if (typeof getUpdateUrl === "function") {
      const explicit = String(getUpdateUrl() || "").trim();
      if (explicit) return explicit;
    }
    const envUrl = String(process.env.STEP23_UPDATE_URL || "").trim();
    if (envUrl) return envUrl;
    if (typeof getApiUrl === "function") {
      const legacy = String(getApiUrl() || "").trim();
      if (legacy) return legacy;
    }
    return DEFAULT_UPDATE_URL;
  }

  async function verifySidecarSha256(assetUrl, assetName, manifestSha, { checkSidecar = true } = {}) {
    if (!checkSidecar && isHexSha256(manifestSha)) {
      return manifestSha.toLowerCase();
    }
    const sumRes = await requestBuffer(`${assetUrl}.sha256`, 15000);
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

  function detectPackageManager(bundleDir) {
    const explicitMgr = String(managedBy || "").trim().toLowerCase();
    if (explicitMgr) return explicitMgr;
    if (!bundleDir) return "";
    const norm = String(bundleDir).replace(/\\/g, "/");
    if (platform === "darwin") {
      if (norm.includes("/Caskroom/23step-overlay/")) {
        return "homebrew";
      }
      const resolvedBundle = path.resolve(bundleDir);
      const expectedBrewApp = path.resolve(homebrewAppsDir || "/Applications", "23step Overlay.app");
      if (resolvedBundle === expectedBrewApp) {
        const caskDirs = Array.isArray(homebrewCaskroomDirs)
          ? homebrewCaskroomDirs
          : [
              process.env.HOMEBREW_PREFIX
                ? path.join(process.env.HOMEBREW_PREFIX, "Caskroom", "23step-overlay")
                : "",
              "/opt/homebrew/Caskroom/23step-overlay",
              "/usr/local/Caskroom/23step-overlay",
            ];
        for (const d of caskDirs) {
          if (d && rawExistsSync(d, diskFs)) {
            // Casks/23step-overlay.rb declares `auto_updates true`, so let the
            // signed full-bundle updater swap `/Applications/23step Overlay.app`
            // directly when writable (standard macOS installs). Fall back to
            // reporting the Homebrew upgrade command on read-only / MDM installs
            // where the current user cannot replace the bundle in place.
            if (dirWritable(path.dirname(resolvedBundle)) && dirWritable(resolvedBundle)) {
              return "";
            }
            return "homebrew";
          }
        }
      }
      return "";
    }
    if (platform !== "linux") return "";
    const markerFile = path.join(bundleDir, ".23step-package-manager");
    try {
      const raw = withNoAsar(() => diskFs.readFileSync(markerFile, "utf8"))
        .trim()
        .toLowerCase();
      if (["apt", "rpm", "pacman", "flatpak", "system"].includes(raw)) {
        return raw;
      }
    } catch (_e) {}
    if ((norm === "/opt/23step-overlay" || norm.startsWith("/opt/23step-overlay/")) && !dirWritable(bundleDir)) {
      if (rawExistsSync("/var/lib/dpkg/info/23step-overlay.list", diskFs)) return "apt";
      if (rawExistsSync("/var/lib/rpm", diskFs)) return "rpm";
      return "system";
    }
    return "";
  }

  function packageUpgradeHint(manager) {
    switch (manager) {
      case "homebrew":
        return "brew update && brew upgrade --cask 23step-overlay";
      case "apt":
        return "sudo apt-get update && sudo apt-get install --only-upgrade 23step-overlay";
      case "rpm":
        return "sudo dnf upgrade 23step-overlay";
      case "pacman":
        return "yay -Syu 23step-overlay-bin";
      case "flatpak":
        return "flatpak update com.23step.overlay";
      default:
        return "upgrade 23step-overlay with your system package manager";
    }
  }

  function formatBuildLabel(version, commit) {
    const v = String(version || "").trim();
    const c = String(commit || "").trim();
    if (v && c && c !== "dev" && !v.includes(c)) return `${v} (${c})`;
    return v || c || "latest";
  }

  function isVersionSkipped(version, commit) {
    const key = normalizeReleaseKey(version, commit);
    if (!key) return false;
    const skipped = normalizeReleaseKey(
      typeof getSkippedVersion === "function" ? getSkippedVersion() : ""
    );
    return !!(skipped && skipped === key);
  }

  function checkExternalDiskUpdate(options = {}) {
    const { interactive = false } = options || {};
    if (!forcePackaged) return false;
    if (stagedPlan && stagedPlan.kind !== "external_restart") {
      return false;
    }
    const paths = resolveInstallPaths();
    const diskInfo = readOnDiskBuildInfo(paths, diskFs);
    if (!isNewerOnDiskInstall(runningInfo, diskInfo)) {
      return false;
    }
    const releaseKey = normalizeReleaseKey(diskInfo.version, diskInfo.commit);
    if (!interactive && isVersionSkipped(diskInfo.version, diskInfo.commit)) {
      stagedPlan = null;
      emit({
        state: "skipped",
        detail: `Update ${formatBuildLabel(diskInfo.version, diskInfo.commit)} skipped`,
        currentVersion: runningInfo.version,
        currentCommit: runningInfo.commit,
        availableVersion: diskInfo.version || "",
        availableCommit: diskInfo.commit || "",
        releaseKey,
        releaseNotesUrl: buildReleaseNotesUrl(diskInfo.version),
        skippedVersion: releaseKey,
        managedBy: "",
        upgradeCommand: "",
        lastCheckedAt: new Date().toISOString(),
      });
      return true;
    }
    const readyDir =
      paths.bundleTargetDir || paths.appAsarPath || paths.appPayloadDir || appDir;
    if (
      stagedPlan &&
      stagedPlan.kind === "external_restart" &&
      stagedPlan.version === diskInfo.version &&
      stagedPlan.commit === diskInfo.commit
    ) {
      return true;
    }
    const pkgMgr = detectPackageManager(paths.bundleTargetDir);
    const label = formatBuildLabel(diskInfo.version, diskInfo.commit);
    stagedPlan = {
      kind: "external_restart",
      readyDir,
      version: diskInfo.version || runningInfo.version,
      commit: diskInfo.commit || "",
      paths,
    };
    emit({
      state: "ready",
      detail: `${label} installed on disk — restart to apply`,
      currentVersion: runningInfo.version,
      currentCommit: runningInfo.commit,
      availableVersion: diskInfo.version || "",
      availableCommit: diskInfo.commit || "",
      releaseKey,
      releaseNotesUrl: buildReleaseNotesUrl(diskInfo.version),
      skippedVersion: "",
      managedBy: pkgMgr || "",
      upgradeCommand: "",
      lastCheckedAt: new Date().toISOString(),
    });
    maybeScheduleIdleRestart();
    return true;
  }

  async function checkForUpdates(options = {}) {
    const {
      download = isAutoUpdateEnabled() && !noAutoEnv,
      applyNow = false,
      interactive = false,
    } = options;
    if (busy) return getSnapshot();
    busy = true;
    let createdWorkRoot = "";

    try {
      if (checkDevSourceChanged()) {
        if (applyNow && stagedPlan && !noAutoEnv) {
          applyStagedUpdate({ relaunch: true });
        }
        return getSnapshot();
      }

      if (checkExternalDiskUpdate({ interactive })) {
        return getSnapshot();
      }

      localInfo = loadLocalBuildInfo(appDir);
      const feed = resolveUpdateFeedUrls(resolveConfiguredUpdateUrl());
      emit({
        state: "checking",
        detail: "Checking for updates…",
        currentVersion: forcePackaged ? localInfo.version : bootVersion,
        currentCommit: forcePackaged ? localInfo.commit : bootCommit,
      });

      const manRes = await requestBuffer(feed.manifestUrl, 15000);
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

      const effectiveManifestUrl = manRes.manifestUrl || feed.manifestUrl;
      const effectiveSigUrl = effectiveManifestUrl.endsWith("/manifest.json")
        ? `${effectiveManifestUrl}.sig`
        : feed.signatureUrl;

      const pinnedPubKey = String(
        manifestPublicKey ||
          process.env.STEP23_MANIFEST_PUBKEY ||
          localInfo.manifestPublicKey ||
          ""
      ).trim();
      if (pinnedPubKey) {
        const sigRes = await requestBuffer(effectiveSigUrl, 15000);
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
      const versionCmp = compareSemver(localInfo.version, remoteVersion);
      let isUpToDate = false;
      if (versionCmp !== null && versionCmp > 0 && sameElectron) {
        // Never downgrade a newer tagged release (e.g. GitHub Release 0.3.x) to
        // an older manifest version (e.g. 0.2.0) when running the same Electron runtime.
        isUpToDate = true;
      } else if (versionCmp !== null && versionCmp < 0) {
        // Newer semver release always takes precedence.
        isUpToDate = false;
      } else if (localInfo.appSha256 && remoteAppSha) {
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
      if (macCanUpgradeToSignedBundle && (versionCmp === null || versionCmp <= 0)) {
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
          releaseKey: "",
          releaseNotesUrl: "",
          skippedVersion: "",
          managedBy: "",
          upgradeCommand: "",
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
      const releaseKey = normalizeReleaseKey(remoteVersion, remoteCommit);
      const releaseNotesUrl = buildReleaseNotesUrl(remoteVersion);

      const pkgMgr = detectPackageManager(paths.bundleTargetDir);
      if (!interactive && isVersionSkipped(remoteVersion, remoteCommit)) {
        if (stagedPlan && stagedPlan.workRoot) {
          try {
            removePathSync(stagedPlan.workRoot, { recursive: true, force: true }, diskFs);
          } catch (_e) {}
        }
        stagedPlan = null;
        emit({
          state: "skipped",
          detail: `Update ${buildLabel} skipped`,
          availableVersion: remoteVersion,
          availableCommit: remoteCommit,
          releaseKey,
          releaseNotesUrl,
          skippedVersion: releaseKey,
          managedBy: pkgMgr || "",
          upgradeCommand: pkgMgr ? packageUpgradeHint(pkgMgr) : "",
          lastCheckedAt: new Date().toISOString(),
        });
        return getSnapshot();
      }

      if (pkgMgr) {
        const upgradeCmd = packageUpgradeHint(pkgMgr);
        emit({
          state: "available",
          detail: `Update ${buildLabel} available (managed by ${pkgMgr}) — run: ${upgradeCmd}`,
          availableVersion: remoteVersion,
          availableCommit: remoteCommit,
          releaseKey,
          releaseNotesUrl,
          skippedVersion: "",
          managedBy: pkgMgr,
          upgradeCommand: upgradeCmd,
          lastCheckedAt: new Date().toISOString(),
        });
        return getSnapshot();
      }

      if (
        stagedPlan &&
        stagedPlan.expectedSha === remoteSha &&
        rawExistsSync(stagedPlan.readyDir, diskFs)
      ) {
        emit({
          state: "ready",
          detail: `Update ${buildLabel} ready to install`,
          availableVersion: remoteVersion,
          availableCommit: remoteCommit,
          releaseKey,
          releaseNotesUrl,
          skippedVersion: "",
          managedBy: "",
          upgradeCommand: "",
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
        releaseKey,
        releaseNotesUrl,
        skippedVersion: "",
        managedBy: "",
        upgradeCommand: "",
        lastCheckedAt: new Date().toISOString(),
      });

      if (!download) {
        return getSnapshot();
      }

      const assetDownloadUrl = resolveAssetDownloadUrl(
        effectiveManifestUrl,
        chosenMeta,
        chosenAssetName,
        feed.feedBase
      );
      const expectedSha = await verifySidecarSha256(
        assetDownloadUrl,
        chosenAssetName,
        remoteSha,
        { checkSidecar: feed.isLegacyDist }
      );
      const stageBaseParent =
        chosenKind === "app_payload"
          ? path.dirname(appTargetPath || paths.appPayloadDir)
          : path.dirname(paths.bundleTargetDir || userDataDir);
      const workRoot = dirWritable(stageBaseParent)
        ? path.join(stageBaseParent, `.step23-update-${process.pid}`)
        : path.join(userDataDir, "updates", `stage-${process.pid}`);

      if (stagedPlan && stagedPlan.workRoot === workRoot) {
        stagedPlan = null;
      }
      removePathSync(workRoot, { recursive: true, force: true }, diskFs);
      rawMkdirSync(workRoot, { recursive: true, mode: 0o700 }, diskFs);
      createdWorkRoot = workRoot;

      const archiveFile = path.join(workRoot, chosenAssetName);
      await downloadToFileVerified(
        assetDownloadUrl,
        archiveFile,
        expectedSha,
        120000,
        diskFs
      );

      const extractDir = path.join(workRoot, "extracted");
      rawMkdirSync(extractDir, { recursive: true, mode: 0o755 }, diskFs);

      let readyDir = "";
      let isAsarSwap = false;
      if (chosenKind === "app_payload") {
        execFileSync("tar", ["-xzf", archiveFile, "-C", extractDir]);
        const extractedAsar = path.join(extractDir, "app.asar");
        if (paths.usesAsar && paths.appAsarPath && rawExistsSync(extractedAsar, diskFs)) {
          readyDir = extractedAsar;
          isAsarSwap = true;
        } else {
          const candidate = rawExistsSync(path.join(extractDir, "app", "main.js"), diskFs)
            ? path.join(extractDir, "app")
            : extractDir;
          if (
            !rawExistsSync(path.join(candidate, "main.js"), diskFs) ||
            !rawExistsSync(path.join(candidate, "package.json"), diskFs)
          ) {
            throw new Error("Extracted app update is missing main.js or package.json");
          }
          // Stamp the verified archive digest so subsequent checks are content-addressed.
          try {
            const biPath = path.join(candidate, "build-info.json");
            const existingBi = rawExistsSync(biPath, diskFs)
              ? JSON.parse(withNoAsar(() => diskFs.readFileSync(biPath, "utf8")))
              : {};
            withNoAsar(() =>
              diskFs.writeFileSync(
                biPath,
                JSON.stringify({ ...existingBi, app_sha256: expectedSha }, null, 2) + "\n",
                "utf8"
              )
            );
          } catch (_e) {}
          readyDir = candidate;
        }
      } else if (chosenAssetName.endsWith(".zip")) {
        if (platform === "darwin" && rawExistsSync("/usr/bin/ditto", diskFs)) {
          execFileSync("/usr/bin/ditto", ["-x", "-k", archiveFile, extractDir]);
        } else {
          execFileSync("unzip", ["-q", archiveFile, "-d", extractDir]);
        }
        const appBundle = path.join(extractDir, "23step Overlay.app");
        if (!rawExistsSync(path.join(appBundle, "Contents", "Info.plist"), diskFs)) {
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
        if (!rawExistsSync(path.join(linuxBundle, "23step-overlay"), diskFs)) {
          throw new Error("Extracted Linux archive is missing 23step-overlay executable");
        }
        readyDir = linuxBundle;
      }

      try {
        rawUnlinkSync(archiveFile, diskFs);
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
        releaseKey,
        releaseNotesUrl,
        skippedVersion: "",
        managedBy: "",
        upgradeCommand: "",
      });

      if (applyNow && !noAutoEnv) {
        applyStagedUpdate({ relaunch: true });
      } else {
        maybeScheduleIdleRestart();
      }
      return getSnapshot();
    } catch (err) {
      if (createdWorkRoot && (!stagedPlan || stagedPlan.workRoot !== createdWorkRoot)) {
        try {
          removePathSync(createdWorkRoot, { recursive: true, force: true }, diskFs);
        } catch (_cleanupErr) {}
      }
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
    if (!stagedPlan || !rawExistsSync(stagedPlan.readyDir, diskFs)) {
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

    if (plan.kind === "external_restart") {
      runningInfo = {
        ...runningInfo,
        version: plan.version || runningInfo.version,
        commit: plan.commit || runningInfo.commit,
      };
      emit({
        state: "up_to_date",
        detail: `Restarting into ${formatBuildLabel(plan.version, plan.commit)}…`,
        currentVersion: plan.version || runningInfo.version,
        currentCommit: plan.commit || runningInfo.commit,
        availableVersion: "",
        availableCommit: "",
        releaseKey: "",
        releaseNotesUrl: "",
        skippedVersion: "",
      });
      if (relaunch) {
        onRelaunch({
          kind: plan.kind,
          bundleTargetDir: plan.paths ? plan.paths.bundleTargetDir : "",
        });
      }
      return true;
    }

    if (plan.kind === "app_payload") {
      if (plan.isAsarSwap) {
        const targetAsar = plan.paths.appAsarPath;
        if (!targetAsar || !dirWritable(path.dirname(targetAsar))) {
          throw new Error("Application resources directory is not writable");
        }
        swapFileAtomic(targetAsar, plan.readyDir, diskFs);
      } else {
        const targetAppDir = plan.paths.appPayloadDir;
        if (!targetAppDir || !dirWritable(path.dirname(targetAppDir))) {
          throw new Error("Application resources directory is not writable");
        }
        swapDirectoriesAtomic(targetAppDir, plan.readyDir, diskFs);
      }
    } else {
      const targetBundle = plan.paths.bundleTargetDir;
      if (!targetBundle || !dirWritable(path.dirname(targetBundle))) {
        throw new Error("Application install directory is not writable");
      }
      swapDirectoriesAtomic(targetBundle, plan.readyDir, diskFs);
    }

    try {
      if (plan.workRoot) {
        removePathSync(plan.workRoot, { recursive: true, force: true }, diskFs);
      }
    } catch (_e) {}

    localInfo = loadLocalBuildInfo(appDir);
    runningInfo = { ...localInfo };
    emit({
      state: "up_to_date",
      detail: `Updated to ${plan.version || plan.commit}`,
      currentVersion: plan.version || localInfo.version,
      currentCommit: plan.commit || localInfo.commit,
      availableVersion: "",
      availableCommit: "",
      releaseKey: "",
      releaseNotesUrl: "",
      skippedVersion: "",
    });

    if (relaunch) {
      onRelaunch({
        kind: plan.kind,
        bundleTargetDir: plan.paths ? plan.paths.bundleTargetDir : "",
      });
    }
    return true;
  }

  function discardStagedUpdate({ reason = "skipped", skippedVersion = "" } = {}) {
    if (idleApplyTimer) {
      clearTimeout(idleApplyTimer);
      idleApplyTimer = null;
    }
    const prevPlan = stagedPlan;
    stagedPlan = null;
    if (prevPlan && prevPlan.workRoot) {
      try {
        removePathSync(prevPlan.workRoot, { recursive: true, force: true }, diskFs);
      } catch (_e) {}
    }
    const skipKey =
      normalizeReleaseKey(skippedVersion) ||
      status.releaseKey ||
      normalizeReleaseKey(status.availableVersion, status.availableCommit);
    const label = formatBuildLabel(
      status.availableVersion || skipKey,
      status.availableCommit
    );
    emit({
      state: reason === "skipped" ? "skipped" : "idle",
      detail:
        reason === "skipped" && skipKey
          ? `Update ${label} skipped`
          : "Up to date",
      skippedVersion: reason === "skipped" ? skipKey : "",
    });
    return true;
  }

  function maybeScheduleIdleRestart() {
    if (idleApplyTimer) {
      clearTimeout(idleApplyTimer);
      idleApplyTimer = null;
    }
    if (promptBeforeRestart) return;
    if (!stagedPlan || !isAutoUpdateEnabled() || noAutoEnv) return;
    idleApplyTimer = setTimeout(() => {
      idleApplyTimer = null;
      if (promptBeforeRestart) return;
      if (!stagedPlan || !isAutoUpdateEnabled() || noAutoEnv) return;
      if (canAutoRestartNow()) {
        const handleErr = (err) => {
          emit({
            state: "error",
            detail: err && err.message ? err.message : "Failed to apply update",
          });
        };
        try {
          const result =
            typeof onAutoApply === "function"
              ? onAutoApply()
              : applyStagedUpdate({ relaunch: true });
          if (result && typeof result.then === "function") {
            result.catch(handleErr);
          }
        } catch (err) {
          handleErr(err);
        }
      }
    }, resolvedIdleApplyDelayMs);
    if (typeof idleApplyTimer.unref === "function") idleApplyTimer.unref();
  }

  function notifyIdleStateChanged() {
    if (promptBeforeRestart) return;
    if (!stagedPlan || !isAutoUpdateEnabled() || noAutoEnv || !canAutoRestartNow()) {
      if (idleApplyTimer) {
        clearTimeout(idleApplyTimer);
        idleApplyTimer = null;
      }
      return;
    }
    if (!idleApplyTimer) {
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

    // Lightweight local-only check so upgrades installed by Homebrew/APT/RPM
    // surface the "Restart to Apply" button promptly without network polling.
    if (forcePackaged) {
      diskWatchTimer = setInterval(() => {
        if (!busy) {
          try {
            checkExternalDiskUpdate();
          } catch (_e) {}
        }
      }, 30000);
      if (typeof diskWatchTimer.unref === "function") diskWatchTimer.unref();
    }
  }

  function stopBackgroundLoop() {
    if (pollTimer) {
      clearInterval(pollTimer);
      pollTimer = null;
    }
    if (diskWatchTimer) {
      clearInterval(diskWatchTimer);
      diskWatchTimer = null;
    }
    if (idleApplyTimer) {
      clearTimeout(idleApplyTimer);
      idleApplyTimer = null;
    }
  }

  return {
    getSnapshot,
    checkForUpdates,
    checkExternalDiskUpdate,
    applyStagedUpdate,
    discardStagedUpdate,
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

/**
 * Runs `<cliBin> update --json` so the installed `23step` CLI binary and any
 * detached `23step serve` / `23step reconcile --watch` services update in sync
 * with 23step Overlay. Never rejects so an offline or package-managed CLI
 * cannot block an Overlay restart.
 */
function updateInstalledCliBinary({
  cliBin = "",
  updateUrl = "",
  timeoutMs = 25000,
  env = process.env,
} = {}) {
  return new Promise((resolve) => {
    const bin = String(cliBin || "").trim();
    if (!bin || !rawExistsSync(bin)) {
      resolve({ ok: false, skipped: true, reason: "cli_not_found" });
      return;
    }
    const noAuto = ["1", "true", "yes", "on"].includes(
      String((env && env.STEP23_NO_AUTO_UPDATE) || "").trim().toLowerCase()
    );
    if (noAuto) {
      resolve({ ok: false, skipped: true, reason: "auto_update_disabled" });
      return;
    }
    const args = ["update", "--json"];
    const customUrl = String(updateUrl || "").trim();
    if (customUrl && customUrl !== DEFAULT_UPDATE_URL) {
      args.push("--url", customUrl);
    }
    const childEnv = { ...(env || process.env) };
    delete childEnv.ELECTRON_RUN_AS_NODE;

    try {
      execFile(
        bin,
        args,
        {
          env: childEnv,
          timeout: Math.max(2000, Number(timeoutMs) || 25000),
          maxBuffer: 1024 * 1024,
          windowsHide: true,
        },
        (err, stdout, stderr) => {
          const rawOut = String(stdout || "").trim();
          let parsed = null;
          if (rawOut) {
            try {
              parsed = JSON.parse(rawOut);
            } catch (_e) {}
          }
          if (err) {
            resolve({
              ok: false,
              updated: false,
              error: (stderr && String(stderr).trim()) || err.message || "cli update failed",
              result: parsed,
            });
            return;
          }
          resolve({
            ok: true,
            updated: !!(parsed && parsed.updated),
            managedBy: (parsed && parsed.managed_by) || "",
            upgradeCommand: (parsed && parsed.upgrade_command) || "",
            currentVersion: (parsed && parsed.current_version) || "",
            remoteVersion: (parsed && parsed.remote_version) || "",
            services: (parsed && Array.isArray(parsed.services) && parsed.services) || [],
            result: parsed,
          });
        }
      );
    } catch (err) {
      resolve({
        ok: false,
        updated: false,
        error: (err && err.message) || "failed to spawn cli update",
      });
    }
  });
}

/**
 * Compares a running loopback `23step serve` version against the Desktop Overlay
 * version and returns a stale-server descriptor when the local server is behind
 * the Overlay (which can cause newer features like Answer in harness to fail).
 */
function computeStaleLocalServerState({
  serverVersion = "",
  overlayVersion = "",
  isLoopback = false,
} = {}) {
  if (!isLoopback) return null;
  const clean = (raw) => {
    const s = String(raw || "")
      .trim()
      .replace(/^v/i, "")
      .split("+")[0]
      .trim();
    if (!s || s.toLowerCase() === "dev") return "";
    return /^\d+\.\d+\.\d+/.test(s) ? s : "";
  };
  const runningVersion = clean(serverVersion);
  const expectedVersion = clean(overlayVersion);
  if (!runningVersion || !expectedVersion) return null;
  if (compareSemver(runningVersion, expectedVersion) >= 0) return null;
  return {
    runningVersion,
    expectedVersion,
    detail: `Local 23step serve is v${runningVersion} (Overlay is v${expectedVersion}). Restart it so new features work.`,
  };
}

/**
 * Runs `<cliBin> update --restart --json` to restart stale local `23step serve`
 * and `23step reconcile --watch` services on demand. Never rejects.
 */
function restartLocalServicesViaCli({
  cliBin = "",
  timeoutMs = 15000,
  env = process.env,
} = {}) {
  return new Promise((resolve) => {
    const bin = String(cliBin || "").trim();
    if (!bin || !rawExistsSync(bin)) {
      resolve({ ok: false, error: "23step CLI not found in PATH or ~/.local/bin" });
      return;
    }
    const childEnv = { ...(env || process.env) };
    delete childEnv.ELECTRON_RUN_AS_NODE;
    try {
      execFile(
        bin,
        ["update", "--restart", "--json"],
        {
          env: childEnv,
          timeout: Math.max(2000, Number(timeoutMs) || 15000),
          maxBuffer: 1024 * 1024,
          windowsHide: true,
        },
        (err, stdout, stderr) => {
          const rawOut = String(stdout || "").trim();
          let parsed = null;
          if (rawOut) {
            try {
              parsed = JSON.parse(rawOut);
            } catch (_e) {}
          }
          if (err) {
            resolve({
              ok: false,
              error: (stderr && String(stderr).trim()) || err.message || "failed to restart local server",
              result: parsed,
            });
            return;
          }
          const services = (parsed && Array.isArray(parsed.services) && parsed.services) || [];
          const failed = services.find((s) => s && s.kind === "serve" && s.action === "failed");
          if (failed) {
            resolve({
              ok: false,
              error: failed.detail || "failed to restart 23step serve",
              services,
              result: parsed,
            });
            return;
          }
          resolve({
            ok: true,
            services,
            result: parsed,
          });
        }
      );
    } catch (err) {
      resolve({
        ok: false,
        error: (err && err.message) || "failed to spawn 23step update --restart",
      });
    }
  });
}

function buildRelaunchArgs(argv) {
  const list = Array.isArray(argv) ? argv.slice(1) : [];
  const out = list.filter((arg) => {
    const s = String(arg || "");
    return (
      s !== "--relaunching" &&
      s !== "--open-settings" &&
      s !== "--opened-at-login" &&
      !s.startsWith("-psn_")
    );
  });
  out.push("--relaunching");
  return out;
}

function shouldOpenSettingsOnLaunch({
  token = "",
  allowLocalNoAuth = false,
  openSettings = false,
  relaunching = false,
  openedAtLogin = false,
} = {}) {
  if (relaunching || openedAtLogin) return false;
  if (openSettings) return true;
  if (String(token || "").trim()) return false;
  if (allowLocalNoAuth) return false;
  return true;
}

module.exports = {
  APP_PAYLOAD_ASSET,
  DEFAULT_UPDATE_URL,
  compareSemver,
  normalizeReleaseKey,
  buildReleaseNotesUrl,
  buildRelaunchArgs,
  shouldOpenSettingsOnLaunch,
  shouldPromptForUpdate,
  updateInstalledCliBinary,
  computeStaleLocalServerState,
  restartLocalServicesViaCli,
  fullBundleAssetName,
  resolveUpdateFeedUrls,
  resolveAssetDownloadUrl,
  loadLocalBuildInfo,
  readOnDiskBuildInfo,
  isNewerOnDiskInstall,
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
  withNoAsar,
  removePathSync,
  swapDirectoriesAtomic,
  swapFileAtomic,
};
