#!/usr/bin/env node
"use strict";

const crypto = require("crypto");
const fs = require("fs");
const path = require("path");
const { execFileSync } = require("child_process");

const ED25519_PKCS8_PREFIX = Buffer.from("302e020100300506032b657004220420", "hex");
const ED25519_SPKI_PREFIX = Buffer.from("302a300506032b6570032100", "hex");

function parseArgs(argv) {
  const out = {
    repo: "23Step/23step",
    requireSignature: false,
  };
  for (let i = 2; i < argv.length; i++) {
    const a = argv[i];
    if (a === "--assets-dir" && argv[i + 1]) out.assetsDir = argv[++i];
    else if (a.startsWith("--assets-dir=")) out.assetsDir = a.slice("--assets-dir=".length);
    else if (a === "--bins-dir" && argv[i + 1]) out.binsDir = argv[++i];
    else if (a.startsWith("--bins-dir=")) out.binsDir = a.slice("--bins-dir=".length);
    else if (a === "--out-dir" && argv[i + 1]) out.outDir = argv[++i];
    else if (a.startsWith("--out-dir=")) out.outDir = a.slice("--out-dir=".length);
    else if (a === "--version" && argv[i + 1]) out.version = argv[++i];
    else if (a.startsWith("--version=")) out.version = a.slice("--version=".length);
    else if (a === "--tag" && argv[i + 1]) out.tag = argv[++i];
    else if (a.startsWith("--tag=")) out.tag = a.slice("--tag=".length);
    else if (a === "--commit" && argv[i + 1]) out.commit = argv[++i];
    else if (a.startsWith("--commit=")) out.commit = a.slice("--commit=".length);
    else if (a === "--published-at" && argv[i + 1]) out.publishedAt = argv[++i];
    else if (a.startsWith("--published-at=")) out.publishedAt = a.slice("--published-at=".length);
    else if (a === "--repo" && argv[i + 1]) out.repo = argv[++i];
    else if (a.startsWith("--repo=")) out.repo = a.slice("--repo=".length);
    else if (a === "--electron-version" && argv[i + 1]) out.electronVersion = argv[++i];
    else if (a.startsWith("--electron-version="))
      out.electronVersion = a.slice("--electron-version=".length);
    else if (a === "--macos-cli-signed" && argv[i + 1]) out.macosCliSigned = argv[++i];
    else if (a.startsWith("--macos-cli-signed="))
      out.macosCliSigned = a.slice("--macos-cli-signed=".length);
    else if (a === "--macos-overlay-signed" && argv[i + 1]) out.macosOverlaySigned = argv[++i];
    else if (a.startsWith("--macos-overlay-signed="))
      out.macosOverlaySigned = a.slice("--macos-overlay-signed=".length);
    else if (a === "--gpg-fingerprint" && argv[i + 1]) out.gpgFingerprint = argv[++i];
    else if (a.startsWith("--gpg-fingerprint="))
      out.gpgFingerprint = a.slice("--gpg-fingerprint=".length);
    else if (a === "--signing-key" && argv[i + 1]) out.signingKey = argv[++i];
    else if (a.startsWith("--signing-key=")) out.signingKey = a.slice("--signing-key=".length);
    else if (a === "--verify-pubkey" && argv[i + 1]) out.verifyPubKey = argv[++i];
    else if (a.startsWith("--verify-pubkey="))
      out.verifyPubKey = a.slice("--verify-pubkey=".length);
    else if (a === "--require-signature") out.requireSignature = true;
    else {
      throw new Error(`Unknown argument: ${a}`);
    }
  }
  return out;
}

function parseBool(val) {
  return ["1", "true", "yes", "on"].includes(String(val || "").trim().toLowerCase());
}

function sha256Buffer(buf) {
  return crypto.createHash("sha256").update(buf).digest("hex").toLowerCase();
}

function sha256File(filePath) {
  const hash = crypto.createHash("sha256");
  const fd = fs.openSync(filePath, "r");
  const buf = Buffer.alloc(64 * 1024);
  try {
    let n = 0;
    while ((n = fs.readSync(fd, buf, 0, buf.length, null)) > 0) {
      hash.update(buf.subarray(0, n));
    }
  } finally {
    fs.closeSync(fd);
  }
  return hash.digest("hex").toLowerCase();
}

function sortKeysDeep(value) {
  if (Array.isArray(value)) {
    return value.map(sortKeysDeep);
  }
  if (value && typeof value === "object") {
    const sorted = {};
    for (const key of Object.keys(value).sort()) {
      sorted[key] = sortKeysDeep(value[key]);
    }
    return sorted;
  }
  return value;
}

function loadEd25519PrivateKey(rawKey) {
  let raw = String(rawKey || "").trim();
  if (!raw) {
    raw = String(process.env.STEP23_MANIFEST_SIGNING_KEY || "").trim();
  }
  if (!raw && process.env.STEP23_MANIFEST_SIGNING_KEY_FILE) {
    raw = fs.readFileSync(String(process.env.STEP23_MANIFEST_SIGNING_KEY_FILE).trim(), "utf8").trim();
  }
  if (!raw) {
    return null;
  }
  if (raw.includes("BEGIN PRIVATE KEY")) {
    return crypto.createPrivateKey(raw);
  }

  let keyBytes = null;
  if (/^[0-9a-f]+$/i.test(raw) && (raw.length === 64 || raw.length === 128)) {
    keyBytes = Buffer.from(raw, "hex");
  } else {
    const b64 = Buffer.from(raw, "base64");
    if (b64.length === 32 || b64.length === 64) {
      keyBytes = b64;
    }
  }
  if (!keyBytes || (keyBytes.length !== 32 && keyBytes.length !== 64)) {
    throw new Error(
      "Invalid Ed25519 private key: expected 32-byte seed or 64-byte private key (hex, base64, or PEM)"
    );
  }
  const seed = keyBytes.subarray(0, 32);
  return crypto.createPrivateKey({
    key: Buffer.concat([ED25519_PKCS8_PREFIX, seed]),
    format: "der",
    type: "pkcs8",
  });
}

function parseEd25519PublicKeys(raw) {
  const text = String(raw || "").trim();
  if (!text) return [];
  if (text.includes("BEGIN PUBLIC KEY")) {
    const blocks = text.match(/-----BEGIN PUBLIC KEY-----[\s\S]+?-----END PUBLIC KEY-----/g);
    if (!blocks || blocks.length === 0) {
      throw new Error("Invalid PEM Ed25519 public key");
    }
    return blocks.map((blk) => crypto.createPublicKey(blk));
  }
  const tokens = text.split(/[\s,;]+/).filter(Boolean);
  return tokens.map((tok) => {
    let rawBytes = null;
    if (/^[0-9a-f]{64}$/i.test(tok)) {
      rawBytes = Buffer.from(tok, "hex");
    } else {
      const b64 = Buffer.from(tok, "base64");
      if (b64.length === 32) rawBytes = b64;
    }
    if (!rawBytes || rawBytes.length !== 32) {
      throw new Error("Invalid Ed25519 public key: expected 32-byte hex/base64 or PEM");
    }
    return crypto.createPublicKey({
      key: Buffer.concat([ED25519_SPKI_PREFIX, rawBytes]),
      format: "der",
      type: "spki",
    });
  });
}

function signManifestBytes(manifestBytes, privateKeyObj) {
  const sig = crypto.sign(null, Buffer.from(manifestBytes), privateKeyObj);
  return sig.toString("hex") + "\n";
}

function verifyManifestBytes(manifestBytes, sigText, pubKeyRaw) {
  const keys = parseEd25519PublicKeys(pubKeyRaw);
  if (keys.length === 0) {
    throw new Error("Empty Ed25519 public key");
  }
  const tokens = String(sigText || "")
    .trim()
    .split(/\s+/)
    .filter(Boolean);
  if (tokens.length === 0) {
    return false;
  }
  const payload = Buffer.from(manifestBytes);
  for (const tok of tokens) {
    let sigBuf = null;
    if (/^[0-9a-f]{128}$/i.test(tok)) {
      sigBuf = Buffer.from(tok, "hex");
    } else {
      const b64 = Buffer.from(tok, "base64");
      if (b64.length === 64) sigBuf = b64;
    }
    if (!sigBuf) continue;
    for (const keyObj of keys) {
      if (crypto.verify(null, payload, keyObj, sigBuf)) {
        return true;
      }
    }
  }
  return false;
}

function extractArchiveMemberBuffer(archivePath, memberName) {
  if (archivePath.endsWith(".tar.gz")) {
    return execFileSync("tar", ["-xOzf", archivePath, memberName], {
      maxBuffer: 128 * 1024 * 1024,
    });
  }
  if (archivePath.endsWith(".zip")) {
    return execFileSync("unzip", ["-p", archivePath, memberName], {
      maxBuffer: 128 * 1024 * 1024,
    });
  }
  throw new Error(`Unsupported archive format for ${archivePath}`);
}

function resolveCliBinarySha256({ archivePath, binPath, memberName }) {
  if (binPath && fs.existsSync(binPath)) {
    return sha256File(binPath);
  }
  const extracted = extractArchiveMemberBuffer(archivePath, memberName);
  return sha256Buffer(extracted);
}

function readMacosCliSignedMarker(binsDir) {
  if (!binsDir) return false;
  const marker = path.join(binsDir, ".macos-signed");
  if (!fs.existsSync(marker)) return false;
  return parseBool(fs.readFileSync(marker, "utf8"));
}

function buildReleaseManifest(opts) {
  const assetsDir = path.resolve(opts.assetsDir || "");
  if (!assetsDir || !fs.existsSync(assetsDir)) {
    throw new Error(`--assets-dir not found: ${assetsDir}`);
  }
  const binsDir = opts.binsDir ? path.resolve(opts.binsDir) : "";
  const outDir = path.resolve(opts.outDir || assetsDir);
  const version = String(opts.version || "").trim().replace(/^v/i, "");
  if (!version) {
    throw new Error("--version is required");
  }
  const tag = String(opts.tag || `v${version}`).trim();
  const commit = String(opts.commit || "unknown").trim();
  const publishedAt = String(opts.publishedAt || new Date().toISOString()).trim();
  const repo = String(opts.repo || "23Step/23step").trim();
  const electronVersion = String(opts.electronVersion || "").trim();
  const gpgFingerprint = String(opts.gpgFingerprint || "").trim();
  const macosCliSigned =
    opts.macosCliSigned !== undefined && String(opts.macosCliSigned).trim() !== ""
      ? parseBool(opts.macosCliSigned)
      : readMacosCliSignedMarker(binsDir);
  const macosOverlaySigned = parseBool(opts.macosOverlaySigned);

  const downloadBase = `https://github.com/${repo}/releases/download/${tag}`;
  const assets = {};

  // 1. CLI archives keyed by canonical executable asset name (23step-<os>-<arch>[.exe])
  const cliTargets = [
    { goos: "linux", goarch: "amd64", ext: "", archiveExt: "tar.gz", member: "23step" },
    { goos: "linux", goarch: "arm64", ext: "", archiveExt: "tar.gz", member: "23step" },
    { goos: "darwin", goarch: "arm64", ext: "", archiveExt: "tar.gz", member: "23step" },
    { goos: "darwin", goarch: "amd64", ext: "", archiveExt: "tar.gz", member: "23step" },
    { goos: "windows", goarch: "amd64", ext: ".exe", archiveExt: "zip", member: "23step.exe" },
    { goos: "windows", goarch: "arm64", ext: ".exe", archiveExt: "zip", member: "23step.exe" },
  ];

  for (const t of cliTargets) {
    const key = `23step-${t.goos}-${t.goarch}${t.ext}`;
    const archiveName = `23step_${version}_${t.goos}_${t.goarch}.${t.archiveExt}`;
    const archivePath = path.join(assetsDir, archiveName);
    if (!fs.existsSync(archivePath)) continue;

    const binPath = binsDir ? path.join(binsDir, key) : "";
    const binarySha = resolveCliBinarySha256({
      archivePath,
      binPath,
      memberName: t.member,
    });
    const archiveSha = sha256File(archivePath);
    const entry = {
      sha256: binarySha,
      archive_sha256: archiveSha,
      size: fs.statSync(archivePath).size,
      version,
      commit,
      url: `${downloadBase}/${archiveName}`,
    };
    if (t.goos === "darwin" && macosCliSigned) {
      entry.signed = true;
      entry.notarized = true;
    }
    assets[key] = entry;
  }

  // 2. Overlay delta payload (for Linux ASAR in-place delta updates)
  const overlayAppCandidates = [
    `23step-overlay_${version}_app.tar.gz`,
    "23step-overlay-app.tar.gz",
  ];
  for (const candidate of overlayAppCandidates) {
    const p = path.join(assetsDir, candidate);
    if (!fs.existsSync(p)) continue;
    const entry = {
      sha256: sha256File(p),
      size: fs.statSync(p).size,
      version,
      commit,
      url: `${downloadBase}/${candidate}`,
    };
    if (electronVersion) {
      entry.electron_version = electronVersion;
    }
    assets["23step-overlay-app.tar.gz"] = entry;
    break;
  }

  // 3. Overlay full bundles (macOS .zip, Linux .tar.gz)
  const overlayBundles = [
    {
      key: "23step-overlay-darwin-arm64.zip",
      file: `23step-overlay_${version}_darwin_arm64.zip`,
      isDarwin: true,
    },
    {
      key: "23step-overlay-darwin-amd64.zip",
      file: `23step-overlay_${version}_darwin_amd64.zip`,
      isDarwin: true,
    },
    {
      key: "23step-overlay-linux-amd64.tar.gz",
      file: `23step-overlay_${version}_linux_amd64.tar.gz`,
      isDarwin: false,
    },
    {
      key: "23step-overlay-linux-arm64.tar.gz",
      file: `23step-overlay_${version}_linux_arm64.tar.gz`,
      isDarwin: false,
    },
  ];

  for (const b of overlayBundles) {
    const p = path.join(assetsDir, b.file);
    if (!fs.existsSync(p)) continue;
    const entry = {
      sha256: sha256File(p),
      size: fs.statSync(p).size,
      version,
      commit,
      url: `${downloadBase}/${b.file}`,
    };
    if (electronVersion) {
      entry.electron_version = electronVersion;
    }
    if (b.isDarwin && macosOverlaySigned) {
      entry.signed = true;
      entry.notarized = true;
    }
    assets[b.key] = entry;
  }

  // 4. Linux distro packages (.deb / .rpm) for CLI and Overlay
  for (const arch of ["amd64", "arm64"]) {
    for (const fmt of ["deb", "rpm"]) {
      const cliFile = `23step_${version}_linux_${arch}.${fmt}`;
      const cliPath = path.join(assetsDir, cliFile);
      if (fs.existsSync(cliPath)) {
        const entry = {
          sha256: sha256File(cliPath),
          size: fs.statSync(cliPath).size,
          version,
          commit,
          url: `${downloadBase}/${cliFile}`,
        };
        if (fmt === "rpm" && gpgFingerprint) entry.signed = true;
        assets[`23step-linux-${arch}.${fmt}`] = entry;
      }

      const ovFile = `23step-overlay_${version}_linux_${arch}.${fmt}`;
      const ovPath = path.join(assetsDir, ovFile);
      if (fs.existsSync(ovPath)) {
        const entry = {
          sha256: sha256File(ovPath),
          size: fs.statSync(ovPath).size,
          version,
          commit,
          url: `${downloadBase}/${ovFile}`,
        };
        if (electronVersion) entry.electron_version = electronVersion;
        if (fmt === "rpm" && gpgFingerprint) entry.signed = true;
        assets[`23step-overlay-linux-${arch}.${fmt}`] = entry;
      }
    }
  }

  if (Object.keys(assets).length === 0) {
    throw new Error(`No release assets found in ${assetsDir} for version ${version}`);
  }

  const manifest = {
    version,
    commit,
    published_at: publishedAt,
    release_id: version,
    assets,
  };
  if (electronVersion) {
    manifest.electron_version = electronVersion;
  }
  if (gpgFingerprint) {
    manifest.gpg_fingerprint = gpgFingerprint;
  }

  const sortedManifest = sortKeysDeep(manifest);
  const manifestText = JSON.stringify(sortedManifest, null, 2) + "\n";
  const manifestBytes = Buffer.from(manifestText, "utf8");

  fs.mkdirSync(outDir, { recursive: true });
  const manifestPath = path.join(outDir, "manifest.json");
  fs.writeFileSync(manifestPath, manifestBytes);
  const manifestSha = sha256Buffer(manifestBytes);
  fs.writeFileSync(path.join(outDir, "manifest.json.sha256"), `${manifestSha}  manifest.json\n`, "utf8");

  const privKey = loadEd25519PrivateKey(opts.signingKey);
  const verifyPubKey = String(
    opts.verifyPubKey !== undefined ? opts.verifyPubKey : process.env.STEP23_MANIFEST_PUBKEY || ""
  ).trim();
  const sigPath = path.join(outDir, "manifest.json.sig");
  let signed = false;

  if (privKey) {
    const sigText = signManifestBytes(manifestBytes, privKey);
    if (verifyPubKey) {
      if (!verifyManifestBytes(manifestBytes, sigText, verifyPubKey)) {
        throw new Error(
          "Generated Ed25519 manifest.json.sig failed verification against STEP23_MANIFEST_PUBKEY"
        );
      }
    }
    fs.writeFileSync(sigPath, sigText, "utf8");
    signed = true;
  } else {
    fs.rmSync(sigPath, { force: true });
    if (opts.requireSignature) {
      throw new Error(
        "STEP23_MANIFEST_SIGNING_KEY is required to sign manifest.json when --require-signature is set"
      );
    }
  }

  return {
    manifest: sortedManifest,
    manifestPath,
    sigPath: signed ? sigPath : "",
    signed,
    assetCount: Object.keys(assets).length,
  };
}

if (require.main === module) {
  try {
    const args = parseArgs(process.argv);
    const result = buildReleaseManifest(args);
    console.log(
      `Generated ${result.manifestPath} (${result.assetCount} assets, signed=${result.signed})`
    );
  } catch (err) {
    console.error(`build-release-manifest: ${err && err.message ? err.message : err}`);
    process.exit(1);
  }
}

module.exports = {
  buildReleaseManifest,
  loadEd25519PrivateKey,
  parseEd25519PublicKeys,
  signManifestBytes,
  verifyManifestBytes,
};
