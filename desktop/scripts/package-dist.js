#!/usr/bin/env node
"use strict";

const crypto = require("crypto");
const fs = require("fs");
const os = require("os");
const path = require("path");
const { execFileSync } = require("child_process");
const { createAsarFromDir } = require("./asar-pack");

const DESKTOP_ROOT = path.resolve(__dirname, "..");
const REPO_ROOT = path.resolve(DESKTOP_ROOT, "..");
const MAC_ENTITLEMENTS_PATH = path.join(__dirname, "entitlements.mac.plist");

const APP_FILES = [
  "main.js",
  "preload.js",
  "renderer.js",
  "settings.js",
  "update-prompt.js",
  "updater.js",
  "token-store.js",
  "oauth-store.js",
  "login-item.js",
  "index.html",
  "settings.html",
  "update-prompt.html",
  "styles.css",
  "settings.css",
  "update-prompt.css",
];

const ASSET_FILES = ["assets/icon.png", "assets/icon.icns"];

function parseArgs(argv) {
  const out = {};
  for (let i = 2; i < argv.length; i++) {
    const a = argv[i];
    if (a === "--out" && argv[i + 1]) out.outDir = argv[++i];
    else if (a.startsWith("--out=")) out.outDir = a.slice("--out=".length);
    else if (a === "--version" && argv[i + 1]) out.version = argv[++i];
    else if (a.startsWith("--version=")) out.version = a.slice("--version=".length);
    else if (a === "--commit" && argv[i + 1]) out.commit = argv[++i];
    else if (a.startsWith("--commit=")) out.commit = a.slice("--commit=".length);
    else if (a === "--built-at" && argv[i + 1]) out.builtAt = argv[++i];
    else if (a.startsWith("--built-at=")) out.builtAt = a.slice("--built-at=".length);
    else if (a === "--manifest-pubkey" && argv[i + 1]) out.manifestPubKey = argv[++i];
    else if (a.startsWith("--manifest-pubkey="))
      out.manifestPubKey = a.slice("--manifest-pubkey=".length);
    else if (a === "--sign-identity" && argv[i + 1]) out.signIdentity = argv[++i];
    else if (a.startsWith("--sign-identity="))
      out.signIdentity = a.slice("--sign-identity=".length);
    else if (a === "--notary-profile" && argv[i + 1]) out.notaryProfile = argv[++i];
    else if (a.startsWith("--notary-profile="))
      out.notaryProfile = a.slice("--notary-profile=".length);
    else if (a === "--keychain" && argv[i + 1]) out.keychainPath = argv[++i];
    else if (a.startsWith("--keychain="))
      out.keychainPath = a.slice("--keychain=".length);
  }
  return out;
}

function gitShortSha() {
  try {
    return execFileSync("git", ["-C", REPO_ROOT, "rev-parse", "--short", "HEAD"], {
      encoding: "utf8",
    }).trim();
  } catch (_e) {
    return "unknown";
  }
}

function sha256File(filePath) {
  const h = crypto.createHash("sha256");
  const fd = fs.openSync(filePath, "r");
  const buf = Buffer.alloc(64 * 1024);
  try {
    let n = 0;
    while ((n = fs.readSync(fd, buf, 0, buf.length, null)) > 0) {
      h.update(buf.subarray(0, n));
    }
  } finally {
    fs.closeSync(fd);
  }
  return h.digest("hex");
}

function writeSha256Sidecar(filePath) {
  const name = path.basename(filePath);
  const sum = sha256File(filePath);
  fs.writeFileSync(`${filePath}.sha256`, `${sum}  ${name}\n`, "utf8");
  return sum;
}

function stageAppDirectory(destAppDir, meta) {
  fs.mkdirSync(destAppDir, { recursive: true });
  for (const rel of APP_FILES) {
    const src = path.join(DESKTOP_ROOT, rel);
    const dst = path.join(destAppDir, rel);
    fs.mkdirSync(path.dirname(dst), { recursive: true });
    fs.copyFileSync(src, dst);
  }
  for (const rel of ASSET_FILES) {
    const src = path.join(DESKTOP_ROOT, rel);
    if (!fs.existsSync(src)) continue;
    const dst = path.join(destAppDir, rel);
    fs.mkdirSync(path.dirname(dst), { recursive: true });
    fs.copyFileSync(src, dst);
  }
  const srcPkg = JSON.parse(
    fs.readFileSync(path.join(DESKTOP_ROOT, "package.json"), "utf8")
  );
  const runtimePkg = {
    name: srcPkg.name,
    productName: "23step Overlay",
    version: meta.version,
    description: srcPkg.description,
    main: "main.js",
    private: true,
  };
  fs.writeFileSync(
    path.join(destAppDir, "package.json"),
    JSON.stringify(runtimePkg, null, 2) + "\n",
    "utf8"
  );
  fs.writeFileSync(
    path.join(destAppDir, "build-info.json"),
    JSON.stringify(meta, null, 2) + "\n",
    "utf8"
  );
}

const FUSE_SENTINEL = Buffer.from("dL7pKGdnNz796PbbjQWNKmHXBZaB9tsX", "utf8");

/**
 * Flips Electron FuseV1Options bits in the packaged Electron binary/framework:
 *   0 RunAsNode -> '0'
 *   1 EnableCookieEncryption -> '1'
 *   2 EnableNodeOptionsEnvironmentVariable -> '0'
 *   3 EnableNodeCliInspectArguments -> '0'
 *   4 EnableEmbeddedAsarIntegrityValidation -> '1' (macOS) / '0' (Linux)
 *   5 OnlyLoadAppFromAsar -> '1'
 */
function flipElectronFuses(
  binaryPath,
  { enableAsarIntegrity = false, onlyLoadAppFromAsar = true } = {}
) {
  if (!fs.existsSync(binaryPath)) return false;
  const buf = fs.readFileSync(binaryPath);
  const idx = buf.indexOf(FUSE_SENTINEL);
  if (idx < 0) return false;
  const ver = buf[idx + FUSE_SENTINEL.length];
  const len = buf[idx + FUSE_SENTINEL.length + 1];
  if (ver !== 1 || len < 4) return false;
  const fuseOffset = idx + FUSE_SENTINEL.length + 2;
  const patch = Buffer.from(buf.subarray(fuseOffset, fuseOffset + len));

  // 0: RunAsNode = disabled
  patch[0] = 0x30;
  // 1: EnableCookieEncryption = enabled
  patch[1] = 0x31;
  // 2: EnableNodeOptionsEnvironmentVariable = disabled
  patch[2] = 0x30;
  // 3: EnableNodeCliInspectArguments = disabled
  patch[3] = 0x30;
  // 4: EnableEmbeddedAsarIntegrityValidation (macOS Info.plist validation)
  if (len > 4) {
    patch[4] = enableAsarIntegrity ? 0x31 : 0x30;
  }
  // 5: OnlyLoadAppFromAsar
  if (len > 5) {
    patch[5] = onlyLoadAppFromAsar ? 0x31 : 0x30;
  }

  fs.chmodSync(binaryPath, 0o755);
  const fd = fs.openSync(binaryPath, "r+");
  try {
    fs.writeSync(fd, patch, 0, patch.length, fuseOffset);
  } finally {
    fs.closeSync(fd);
  }
  return true;
}

function xmlEscape(str) {
  return String(str)
    .replace(/&/g, "&amp;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;")
    .replace(/"/g, "&quot;");
}

function removePlistDictKey(xml, keyName) {
  const keyTag = `<key>${keyName}</key>`;
  const keyIdx = xml.indexOf(keyTag);
  if (keyIdx < 0) return xml;
  let lineStart = keyIdx;
  while (lineStart > 0 && (xml[lineStart - 1] === " " || xml[lineStart - 1] === "\t")) {
    lineStart--;
  }
  const openDictIdx = xml.indexOf("<dict>", keyIdx + keyTag.length);
  if (openDictIdx < 0) return xml;
  let depth = 1;
  let pos = openDictIdx + "<dict>".length;
  while (depth > 0 && pos < xml.length) {
    const nextOpen = xml.indexOf("<dict>", pos);
    const nextClose = xml.indexOf("</dict>", pos);
    if (nextClose < 0) return xml;
    if (nextOpen >= 0 && nextOpen < nextClose) {
      depth++;
      pos = nextOpen + "<dict>".length;
    } else {
      depth--;
      pos = nextClose + "</dict>".length;
    }
  }
  while (pos < xml.length && (xml[pos] === "\r" || xml[pos] === "\n")) {
    pos++;
  }
  return xml.slice(0, lineStart) + xml.slice(pos);
}

function renderAsarIntegrityPlist(asarHeaderHash) {
  const safeHash = xmlEscape(String(asarHeaderHash || "").toLowerCase());
  return [
    "\t<key>ElectronAsarIntegrity</key>",
    "\t<dict>",
    "\t\t<key>Resources/app.asar</key>",
    "\t\t<dict>",
    "\t\t\t<key>algorithm</key>",
    "\t\t\t<string>SHA256</string>",
    "\t\t\t<key>hash</key>",
    `\t\t\t<string>${safeHash}</string>`,
    "\t\t</dict>",
    "\t</dict>",
  ].join("\n");
}

function patchMacInfoPlist(plistPath, { version, commit, asarHeaderHash = "" }) {
  let xml = fs.readFileSync(plistPath, "utf8");
  xml = removePlistDictKey(xml, "ElectronAsarIntegrity");

  function upsertString(key, val) {
    const escaped = xmlEscape(val);
    const re = new RegExp(
      `(<key>${key}<\\/key>\\s*)<string>[\\s\\S]*?<\\/string>`
    );
    if (re.test(xml)) {
      xml = xml.replace(re, `$1<string>${escaped}</string>`);
    } else {
      xml = xml.replace(
        /<\/dict>\s*<\/plist>/,
        `\t<key>${key}</key>\n\t<string>${escaped}</string>\n</dict>\n</plist>`
      );
    }
  }

  function upsertTrueBool(key) {
    const re = new RegExp(
      `(<key>${key}<\\/key>\\s*)<(?:true|false)\\s*\\/>`
    );
    if (re.test(xml)) {
      xml = xml.replace(re, `$1<true/>`);
    } else {
      xml = xml.replace(
        /<\/dict>\s*<\/plist>/,
        `\t<key>${key}</key>\n\t<true/>\n</dict>\n</plist>`
      );
    }
  }

  upsertString("CFBundleExecutable", "23step Overlay");
  upsertString("CFBundleName", "23step Overlay");
  upsertString("CFBundleDisplayName", "23step Overlay");
  upsertString("CFBundleIdentifier", "com.23step.overlay");
  upsertString("CFBundleIconFile", "icon.icns");
  upsertString("CFBundleShortVersionString", version);
  upsertString("CFBundleVersion", `${version}.${commit}`);
  upsertTrueBool("LSUIElement");

  if (asarHeaderHash) {
    const block = renderAsarIntegrityPlist(asarHeaderHash);
    xml = xml.replace(/<\/dict>\s*<\/plist>/, `${block}\n</dict>\n</plist>`);
  }

  fs.writeFileSync(plistPath, xml, "utf8");
  if (process.platform === "darwin") {
    execFileSync("/usr/bin/plutil", ["-lint", "-s", plistPath]);
  }
}

function isMachOBinary(filePath) {
  let fd;
  try {
    fd = fs.openSync(filePath, "r");
    const buf = Buffer.alloc(8);
    const n = fs.readSync(fd, buf, 0, 8, 0);
    if (n < 4) return false;
    const magic = buf.readUInt32BE(0);
    if (
      magic === 0xfeedface || // MH_MAGIC
      magic === 0xcefaedfe || // MH_CIGAM
      magic === 0xfeedfacf || // MH_MAGIC_64
      magic === 0xcffaedfe || // MH_CIGAM_64
      magic === 0xbebafeca || // FAT_CIGAM
      magic === 0xcafebabf || // FAT_MAGIC_64
      magic === 0xbfbafeca // FAT_CIGAM_64
    ) {
      return true;
    }
    if (magic === 0xcafebabe && n >= 8) {
      // Distinguish Universal Mach-O fat binaries (nfat_arch <= 20) from Java .class files.
      const nfatArch = buf.readUInt32BE(4);
      return nfatArch > 0 && nfatArch <= 20;
    }
    return false;
  } catch (_e) {
    return false;
  } finally {
    if (fd !== undefined) {
      try {
        fs.closeSync(fd);
      } catch (_e) {}
    }
  }
}

function depthDescSort(a, b) {
  const depthDiff = b.split(path.sep).length - a.split(path.sep).length;
  if (depthDiff !== 0) return depthDiff;
  return a.localeCompare(b);
}

/**
 * Discovers all nested Mach-O binaries, frameworks, and helper apps inside a macOS .app
 * bundle and returns them in strict inside-out signing order (never relying on deprecated --deep).
 */
function collectMacSigningPlan(appBundlePath) {
  const rootAbs = path.resolve(appBundlePath);
  const contentsDir = path.join(rootAbs, "Contents");
  const innerBinaries = [];
  const frameworks = [];
  const helperApps = [];

  function isFrameworkMainBinary(filePath) {
    const parts = path.relative(rootAbs, filePath).split(path.sep);
    // Match .../<Name>.framework/Versions/<Ver>/<Name> or .../<Name>.framework/<Name>
    const fileName = parts[parts.length - 1];
    for (let i = parts.length - 2; i >= 0; i--) {
      if (parts[i].endsWith(".framework")) {
        const fwName = parts[i].slice(0, -".framework".length);
        if (fileName === fwName) {
          const rest = parts.slice(i + 1);
          if (rest.length === 1 || (rest.length === 3 && rest[0] === "Versions")) {
            return true;
          }
        }
        break;
      }
    }
    return false;
  }

  function isBundleMainExecutable(filePath) {
    const rel = path.relative(rootAbs, filePath).split(path.sep);
    // Match Contents/MacOS/<exe> at the root .app or inside any nested *.app/Contents/MacOS/<exe>
    return (
      rel.length >= 3 &&
      rel[rel.length - 2] === "MacOS" &&
      rel[rel.length - 3] === "Contents"
    );
  }

  function walk(dir) {
    let entries = [];
    try {
      entries = fs.readdirSync(dir, { withFileTypes: true });
    } catch (_e) {
      return;
    }
    for (const ent of entries) {
      if (ent.isSymbolicLink()) continue;
      const full = path.join(dir, ent.name);
      if (ent.isDirectory()) {
        if (ent.name === "_CodeSignature") continue;
        walk(full);
        if (ent.name.endsWith(".framework")) {
          frameworks.push(full);
        } else if (ent.name.endsWith(".app")) {
          helperApps.push(full);
        }
      } else if (ent.isFile()) {
        if (isBundleMainExecutable(full) || isFrameworkMainBinary(full)) {
          continue;
        }
        if (isMachOBinary(full)) {
          innerBinaries.push(full);
        }
      }
    }
  }

  walk(contentsDir);

  innerBinaries.sort(depthDescSort);
  frameworks.sort(depthDescSort);
  helperApps.sort(depthDescSort);

  return {
    innerBinaries,
    frameworks,
    helperApps,
    appBundle: rootAbs,
  };
}

function runCodesignTarget(targetPath, { signIdentity, keychainPath, entitlementsPath }) {
  const args = ["--force", "--options", "runtime", "--timestamp"];
  if (entitlementsPath) {
    args.push("--entitlements", entitlementsPath);
  }
  if (keychainPath) {
    args.push("--keychain", keychainPath);
  }
  args.push("--sign", signIdentity, targetPath);
  execFileSync("/usr/bin/codesign", args, { stdio: "inherit" });
}

function submitAndVerifyNotarization(zipPath, authArgs) {
  const out = execFileSync(
    "/usr/bin/xcrun",
    ["notarytool", "submit", zipPath, ...authArgs, "--wait", "--output-format", "json"],
    { encoding: "utf8", maxBuffer: 16 * 1024 * 1024 }
  );
  let parsed = null;
  try {
    parsed = JSON.parse(out.trim());
  } catch (_e) {
    const start = out.indexOf("{");
    const end = out.lastIndexOf("}");
    if (start >= 0 && end > start) {
      parsed = JSON.parse(out.slice(start, end + 1));
    }
  }
  const status = parsed && parsed.status ? String(parsed.status) : "Unknown";
  const jobId = parsed && parsed.id ? String(parsed.id) : "";
  console.log(`Apple notarization result for ${path.basename(zipPath)}: status=${status} id=${jobId}`);
  if (status !== "Accepted") {
    let logText = "";
    if (jobId) {
      try {
        logText = execFileSync(
          "/usr/bin/xcrun",
          ["notarytool", "log", jobId, ...authArgs],
          { encoding: "utf8", maxBuffer: 16 * 1024 * 1024 }
        );
      } catch (logErr) {
        logText = String(logErr && logErr.message ? logErr.message : logErr);
      }
    }
    throw new Error(
      `Apple notarization failed for ${path.basename(zipPath)} (status=${status}, id=${jobId}):\n${logText || out}`
    );
  }
  return parsed;
}

function signAndOptionallyNotarizeMacBundle({
  namedApp,
  outPath,
  signIdentity,
  notaryProfile,
  keychainPath = "",
}) {
  if (process.platform !== "darwin") return;

  if (signIdentity) {
    const entitlementsPath = fs.existsSync(MAC_ENTITLEMENTS_PATH)
      ? MAC_ENTITLEMENTS_PATH
      : "";
    const plan = collectMacSigningPlan(namedApp);

    // 1. Sign innermost standalone Mach-O binaries (dylibs, ShipIt, chrome_crashpad_handler).
    for (const binPath of plan.innerBinaries) {
      runCodesignTarget(binPath, { signIdentity, keychainPath, entitlementsPath: "" });
    }
    // 2. Sign nested frameworks inside-out.
    for (const fwPath of plan.frameworks) {
      runCodesignTarget(fwPath, { signIdentity, keychainPath, entitlementsPath: "" });
    }
    // 3. Sign nested helper .app bundles with Electron hardened-runtime entitlements.
    for (const helperApp of plan.helperApps) {
      runCodesignTarget(helperApp, { signIdentity, keychainPath, entitlementsPath });
    }
    // 4. Sign the top-level .app bundle last.
    runCodesignTarget(plan.appBundle, { signIdentity, keychainPath, entitlementsPath });

    execFileSync(
      "/usr/bin/codesign",
      ["--verify", "--deep", "--strict", "--verbose=2", namedApp],
      { stdio: "inherit" }
    );

    execFileSync("/usr/bin/ditto", [
      "-c",
      "-k",
      "--sequesterRsrc",
      "--keepParent",
      namedApp,
      outPath,
    ]);

    const apiKeyPath = process.env.STEP23_APPLE_API_KEY_PATH || process.env.APPLE_API_KEY_PATH || "";
    const apiKeyId = process.env.STEP23_APPLE_API_KEY_ID || process.env.APPLE_API_KEY_ID || "";
    const apiIssuer = process.env.STEP23_APPLE_API_ISSUER || process.env.APPLE_API_ISSUER || "";

    let authArgs = null;
    if (notaryProfile) {
      authArgs = ["--keychain-profile", notaryProfile];
    } else if (apiKeyPath && apiKeyId && apiIssuer) {
      authArgs = ["--key", apiKeyPath, "--key-id", apiKeyId, "--issuer", apiIssuer];
    }

    if (authArgs) {
      submitAndVerifyNotarization(outPath, authArgs);
      execFileSync("/usr/bin/xcrun", ["stapler", "staple", namedApp], {
        stdio: "inherit",
      });
      execFileSync("/usr/bin/xcrun", ["stapler", "validate", namedApp], {
        stdio: "inherit",
      });
      execFileSync(
        "/usr/sbin/spctl",
        ["--assess", "--type", "execute", "--verbose=4", namedApp],
        { stdio: "inherit" }
      );
      fs.rmSync(outPath, { force: true });
      execFileSync("/usr/bin/ditto", [
        "-c",
        "-k",
        "--sequesterRsrc",
        "--keepParent",
        namedApp,
        outPath,
      ]);
    }
    return;
  }

  // Ad-hoc fallback when Apple Developer ID signing identity is not configured.
  execFileSync("/usr/bin/codesign", ["--force", "--deep", "--sign", "-", namedApp], {
    stdio: "ignore",
  });
  execFileSync("/usr/bin/ditto", [
    "-c",
    "-k",
    "--sequesterRsrc",
    "--keepParent",
    namedApp,
    outPath,
  ]);
}

async function buildMacBundle({
  electronVersion,
  arch,
  distArch,
  stagedAppDir,
  version,
  commit,
  outDir,
  workBase,
  signIdentity,
  notaryProfile,
  keychainPath = "",
}) {
  const { downloadArtifact } = require("@electron/get");
  const zipArtifact = await downloadArtifact({
    version: electronVersion,
    artifactName: "electron",
    platform: "darwin",
    arch,
  });

  const stageDir = path.join(workBase, `mac-${distArch}`);
  fs.mkdirSync(stageDir, { recursive: true });

  if (process.platform === "darwin") {
    execFileSync("/usr/bin/ditto", ["-x", "-k", zipArtifact, stageDir]);
  } else {
    execFileSync("unzip", ["-q", zipArtifact, "-d", stageDir]);
  }

  const origApp = path.join(stageDir, "Electron.app");
  const namedApp = path.join(stageDir, "23step Overlay.app");
  fs.renameSync(origApp, namedApp);

  // Rename Contents/MacOS/Electron -> Contents/MacOS/23step Overlay so Electron sets app.isPackaged=true.
  const macOsDir = path.join(namedApp, "Contents", "MacOS");
  const origMacBin = path.join(macOsDir, "Electron");
  const namedMacBin = path.join(macOsDir, "23step Overlay");
  if (fs.existsSync(origMacBin)) {
    fs.renameSync(origMacBin, namedMacBin);
    fs.chmodSync(namedMacBin, 0o755);
  }

  const fwBin = path.join(
    namedApp,
    "Contents",
    "Frameworks",
    "Electron Framework.framework",
    "Versions",
    "A",
    "Electron Framework"
  );
  flipElectronFuses(fwBin, {
    enableAsarIntegrity: true,
    onlyLoadAppFromAsar: true,
  });

  const resourcesDir = path.join(namedApp, "Contents", "Resources");
  fs.rmSync(path.join(resourcesDir, "default_app.asar"), { force: true });
  fs.rmSync(path.join(resourcesDir, "electron.icns"), { force: true });

  const icnsSrc = path.join(DESKTOP_ROOT, "assets", "icon.icns");
  if (fs.existsSync(icnsSrc)) {
    fs.copyFileSync(icnsSrc, path.join(resourcesDir, "icon.icns"));
  }

  const asarPath = path.join(resourcesDir, "app.asar");
  const asarInfo = createAsarFromDir(stagedAppDir, asarPath);

  const plistPath = path.join(namedApp, "Contents", "Info.plist");
  patchMacInfoPlist(plistPath, {
    version,
    commit,
    asarHeaderHash: asarInfo.headerHash,
  });

  const outName = `23step-overlay-darwin-${distArch}.zip`;
  const outPath = path.join(outDir, outName);
  fs.rmSync(outPath, { force: true });

  if (process.platform === "darwin") {
    signAndOptionallyNotarizeMacBundle({
      namedApp,
      outPath,
      signIdentity,
      notaryProfile,
      keychainPath,
    });
  } else {
    execFileSync("zip", ["-ryq", outPath, "23step Overlay.app"], { cwd: stageDir });
  }
  const sha = writeSha256Sidecar(outPath);
  const sigNote = signIdentity ? "signed" : "ad-hoc";
  console.log(
    `Packaged ${outName} (${sigNote}, asar:${asarInfo.headerHash.slice(0, 12)}, sha256:${sha.slice(0, 12)})`
  );
}

async function buildLinuxBundle({
  electronVersion,
  arch,
  distArch,
  stagedAppDir,
  outDir,
  workBase,
}) {
  const { downloadArtifact } = require("@electron/get");
  const zipArtifact = await downloadArtifact({
    version: electronVersion,
    artifactName: "electron",
    platform: "linux",
    arch,
  });

  const stageDir = path.join(workBase, `linux-${distArch}`);
  const bundleDir = path.join(stageDir, "23step-overlay");
  fs.mkdirSync(bundleDir, { recursive: true });
  execFileSync("unzip", ["-q", zipArtifact, "-d", bundleDir]);

  fs.rmSync(path.join(bundleDir, "resources", "default_app.asar"), { force: true });
  const asarPath = path.join(bundleDir, "resources", "app.asar");
  const asarInfo = createAsarFromDir(stagedAppDir, asarPath);

  const origBin = path.join(bundleDir, "electron");
  const namedBin = path.join(bundleDir, "23step-overlay");
  fs.renameSync(origBin, namedBin);
  fs.chmodSync(namedBin, 0o755);
  flipElectronFuses(namedBin, {
    enableAsarIntegrity: false,
    onlyLoadAppFromAsar: true,
  });

  const pngSrc = path.join(DESKTOP_ROOT, "assets", "icon.png");
  if (fs.existsSync(pngSrc)) {
    fs.copyFileSync(pngSrc, path.join(bundleDir, "icon.png"));
  }

  const outName = `23step-overlay-linux-${distArch}.tar.gz`;
  const outPath = path.join(outDir, outName);
  fs.rmSync(outPath, { force: true });
  execFileSync("tar", ["-czf", outPath, "-C", stageDir, "23step-overlay"], {
    env: { ...process.env, COPYFILE_DISABLE: "1" },
  });
  const sha = writeSha256Sidecar(outPath);
  console.log(
    `Packaged ${outName} (asar:${asarInfo.headerHash.slice(0, 12)}, sha256:${sha.slice(0, 12)})`
  );
}

async function main() {
  const args = parseArgs(process.argv);
  const pkg = JSON.parse(
    fs.readFileSync(path.join(DESKTOP_ROOT, "package.json"), "utf8")
  );
  const electronPkg = JSON.parse(
    fs.readFileSync(
      path.join(DESKTOP_ROOT, "node_modules", "electron", "package.json"),
      "utf8"
    )
  );

  const outDir = path.resolve(
    args.outDir || path.join(REPO_ROOT, "web-app", "dist")
  );
  const version = args.version || pkg.version;
  const commit = args.commit || gitShortSha();
  const builtAt = args.builtAt || new Date().toISOString();
  const manifestPubKey = String(
    args.manifestPubKey || process.env.STEP23_MANIFEST_PUBKEY || ""
  ).trim();
  const signIdentity = String(
    args.signIdentity ||
      process.env.STEP23_APPLE_SIGNING_IDENTITY ||
      process.env.APPLE_SIGNING_IDENTITY ||
      ""
  ).trim();
  const notaryProfile = String(
    args.notaryProfile ||
      process.env.STEP23_APPLE_NOTARY_PROFILE ||
      process.env.APPLE_NOTARY_PROFILE ||
      ""
  ).trim();
  const keychainPath = String(
    args.keychainPath ||
      process.env.STEP23_APPLE_KEYCHAIN ||
      process.env.APPLE_KEYCHAIN ||
      ""
  ).trim();
  const electronVersion = electronPkg.version;

  fs.mkdirSync(outDir, { recursive: true });
  const workBase = fs.mkdtempSync(path.join(os.tmpdir(), "23step-overlay-pkg-"));

  try {
    // 1. Build 23step-overlay-app.tar.gz delta payload (includes both app/ and app.asar for Linux ASAR + legacy installs)
    const appPayloadStage = path.join(workBase, "payload");
    const stagedAppDir = path.join(appPayloadStage, "app");
    const baseMeta = {
      version,
      commit,
      built_at: builtAt,
      electron_version: electronVersion,
    };
    if (manifestPubKey) {
      baseMeta.manifest_public_key = manifestPubKey;
    }
    stageAppDirectory(stagedAppDir, baseMeta);
    createAsarFromDir(stagedAppDir, path.join(appPayloadStage, "app.asar"));

    const appTarPath = path.join(outDir, "23step-overlay-app.tar.gz");
    fs.rmSync(appTarPath, { force: true });
    execFileSync("tar", ["-czf", appTarPath, "-C", appPayloadStage, "app", "app.asar"], {
      env: { ...process.env, COPYFILE_DISABLE: "1" },
    });
    const appSha = writeSha256Sidecar(appTarPath);
    console.log(`Packaged 23step-overlay-app.tar.gz (sha256:${appSha.slice(0, 12)})`);

    // Record app_sha256 in the full-bundle app metadata so fresh installs know their payload hash.
    fs.writeFileSync(
      path.join(stagedAppDir, "build-info.json"),
      JSON.stringify({ ...baseMeta, app_sha256: appSha }, null, 2) + "\n",
      "utf8"
    );

    // 2. Build macOS and Linux standalone bundles
    await buildMacBundle({
      electronVersion,
      arch: "arm64",
      distArch: "arm64",
      stagedAppDir,
      version,
      commit,
      outDir,
      workBase,
      signIdentity,
      notaryProfile,
      keychainPath,
    });
    await buildMacBundle({
      electronVersion,
      arch: "x64",
      distArch: "amd64",
      stagedAppDir,
      version,
      commit,
      outDir,
      workBase,
      signIdentity,
      notaryProfile,
      keychainPath,
    });
    await buildLinuxBundle({
      electronVersion,
      arch: "x64",
      distArch: "amd64",
      stagedAppDir,
      outDir,
      workBase,
    });
    await buildLinuxBundle({
      electronVersion,
      arch: "arm64",
      distArch: "arm64",
      stagedAppDir,
      outDir,
      workBase,
    });
  } finally {
    fs.rmSync(workBase, { recursive: true, force: true });
  }
}

if (require.main === module) {
  main().catch((err) => {
    console.error(err);
    process.exit(1);
  });
}

module.exports = {
  APP_FILES,
  FUSE_SENTINEL,
  flipElectronFuses,
  patchMacInfoPlist,
  renderAsarIntegrityPlist,
  removePlistDictKey,
  isMachOBinary,
  collectMacSigningPlan,
};
