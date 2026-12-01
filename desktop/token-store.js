"use strict";

/**
 * OS-backed API token protection and external URL validation for 23step Overlay.
 *
 * Uses Electron's safeStorage (macOS Keychain / Linux Secret Service) whenever
 * available so bearer tokens are never left in plaintext inside config.json.
 * Falls back gracefully to mode-0600 storage in headless environments without
 * an active OS keyring.
 */

function isLoopbackHost(rawHost) {
  const host = String(rawHost || "")
    .trim()
    .toLowerCase()
    .replace(/^\[|\]$/g, "");
  return host === "localhost" || host === "127.0.0.1" || host === "::1";
}

function isSafeStorageAvailable(safeStorage) {
  if (!safeStorage || typeof safeStorage.isEncryptionAvailable !== "function") {
    return false;
  }
  try {
    return !!safeStorage.isEncryptionAvailable();
  } catch (_e) {
    return false;
  }
}

function encryptToken(token, safeStorage) {
  const clean = String(token || "").trim();
  if (!clean) {
    return { tokenStorage: "none" };
  }
  if (
    isSafeStorageAvailable(safeStorage) &&
    typeof safeStorage.encryptString === "function"
  ) {
    try {
      const encBuf = safeStorage.encryptString(clean);
      if (Buffer.isBuffer(encBuf) && encBuf.length > 0) {
        return {
          tokenEnc: encBuf.toString("base64"),
          tokenStorage: "safeStorage",
        };
      }
    } catch (_e) {}
  }
  return {
    token: clean,
    tokenStorage: "plaintext",
  };
}

function decryptToken(stored, safeStorage) {
  const src = stored && typeof stored === "object" ? stored : {};
  const encRaw = typeof src.tokenEnc === "string" ? src.tokenEnc.trim() : "";
  if (
    encRaw &&
    isSafeStorageAvailable(safeStorage) &&
    typeof safeStorage.decryptString === "function"
  ) {
    try {
      const dec = safeStorage.decryptString(Buffer.from(encRaw, "base64"));
      const clean = String(dec || "").trim();
      if (clean) {
        // Also migrate if a legacy plaintext `token` key was left alongside `tokenEnc`.
        const hasLegacyPlain =
          typeof src.token === "string" && src.token.trim() !== "";
        return {
          token: clean,
          storage: "safeStorage",
          shouldMigrate: hasLegacyPlain,
        };
      }
    } catch (_e) {}
  }

  const plain = typeof src.token === "string" ? src.token.trim() : "";
  if (plain) {
    return {
      token: plain,
      storage: "plaintext",
      shouldMigrate: isSafeStorageAvailable(safeStorage),
    };
  }

  return { token: "", storage: "none", shouldMigrate: false };
}

function serializeConfig({ apiUrl, appUrl, token, preferences }, safeStorage) {
  const out = {
    apiUrl,
    appUrl,
    preferences,
  };
  const protectedToken = encryptToken(token, safeStorage);
  if (protectedToken.tokenEnc) {
    out.tokenEnc = protectedToken.tokenEnc;
    out.tokenStorage = protectedToken.tokenStorage;
  } else if (protectedToken.token) {
    out.token = protectedToken.token;
    out.tokenStorage = protectedToken.tokenStorage;
  }
  return out;
}

const fs = require("fs");
const os = require("os");
const path = require("path");

const ALLOWED_HARNESS_SCHEMES = new Set([
  "cursor:",
  "codex:",
  "claude:",
  "claude-cli:",
  "antigravity:",
  "antigravity-ide:",
  "vscode:",
  "vscode-insiders:",
  "vscodium:",
  "windsurf:",
  "zed:",
  "grokbot:",
]);

function isAllowedExternalUrl(rawUrl, fallbackBase = "https://app.23step.com") {
  const str = String(rawUrl || "").trim();
  if (!str) return "";
  let candidate = str;
  if (str.startsWith("/") && !str.startsWith("//")) {
    const base = String(fallbackBase || "https://app.23step.com").replace(/\/+$/, "");
    candidate = base + str;
  }
  let parsed;
  try {
    parsed = new URL(candidate);
  } catch (_e) {
    return "";
  }
  if (parsed.protocol === "https:") {
    return parsed.toString();
  }
  if (parsed.protocol === "http:" && isLoopbackHost(parsed.hostname)) {
    return parsed.toString();
  }
  return "";
}

function isAllowedHarnessUrl(rawUrl) {
  const str = String(rawUrl || "").trim();
  if (!str || str.length > 2048 || /[\u0000-\u001f\u007f]/.test(str)) {
    return "";
  }
  let parsed;
  try {
    parsed = new URL(str);
  } catch (_e) {
    return "";
  }
  const proto = parsed.protocol.toLowerCase();
  if (ALLOWED_HARNESS_SCHEMES.has(proto)) {
    return str;
  }
  if (proto === "https:") {
    const host = parsed.hostname.toLowerCase();
    if (host === "cursor.com" && parsed.pathname.startsWith("/agents/")) {
      return parsed.toString();
    }
    if (host === "claude.ai" && parsed.pathname.startsWith("/code/")) {
      return parsed.toString();
    }
  }
  return "";
}

function sanitizeHarnessCli(rawCli) {
  const str = String(rawCli || "").trim();
  if (!str || str.length > 512 || /[\u0000-\u001f\u007f]/.test(str)) {
    return "";
  }
  return str;
}

function encodeLocalFileUriPath(rawPath) {
  const s = String(rawPath || "").trim();
  if (!s || s.length > 400 || /[\u0000-\u001f\u007f]/.test(s)) return "";
  if (s.startsWith("/")) {
    if (s.startsWith("//")) return "";
    const trimmed = s.length > 1 ? s.replace(/\/+$/, "") : s;
    const parts = trimmed.slice(1).split("/").map((seg) => encodeURIComponent(seg));
    return "/" + parts.join("/");
  }
  if (/^[A-Za-z]:[\\/]/.test(s)) {
    const norm = s.replace(/\\/g, "/").replace(/\/+$/, "");
    const drive = norm.slice(0, 2);
    const rest = norm.slice(2).replace(/^\/+/, "");
    if (!rest) return "/" + drive + "/";
    const parts = rest.split("/").map((seg) => encodeURIComponent(seg));
    return "/" + drive + "/" + parts.join("/");
  }
  return "";
}

function buildDesktopHarnessCandidates(target, opts = {}) {
  const src = target && typeof target === "object" ? target : {};
  const existsSync = typeof opts.existsSync === "function" ? opts.existsSync : fs.existsSync;
  const home = typeof opts.homedir === "string" ? opts.homedir : os.homedir();
  const platform = typeof opts.platform === "string" ? opts.platform : process.platform;

  const out = [];
  const push = (u) => {
    const safe = isAllowedHarnessUrl(u);
    if (safe && !out.includes(safe)) {
      out.push(safe);
    }
  };

  const id = String(src.id || "").trim().toLowerCase();
  const convId = String(src.conversationId || "").trim();
  const wsEnc = encodeLocalFileUriPath(src.workspace || "");
  const safeConv = /^[A-Za-z0-9._-]{3,128}$/.test(convId) ? convId : "";

  if (id === "antigravity") {
    const hasAgyApp =
      platform === "darwin" &&
      (existsSync("/Applications/Antigravity.app") ||
        (home && existsSync(path.join(home, "Applications", "Antigravity.app"))));
    const hasAgyIdeApp =
      platform === "darwin" &&
      (existsSync("/Applications/Antigravity IDE.app") ||
        (home && existsSync(path.join(home, "Applications", "Antigravity IDE.app"))));
    const inIdeBrain =
      !!(home && safeConv && existsSync(path.join(home, ".gemini", "antigravity-ide", "brain", safeConv)));
    const inAppBrain =
      !!(home && safeConv && existsSync(path.join(home, ".gemini", "antigravity", "brain", safeConv)));
    const inCliBrain =
      !!(home && safeConv && existsSync(path.join(home, ".gemini", "antigravity-cli", "brain", safeConv)));

    const ideUri = wsEnc ? "antigravity-ide://file" + wsEnc : "antigravity-ide://";
    const appUri = "antigravity://";

    if (inCliBrain && !inIdeBrain && !inAppBrain && !hasAgyApp && !hasAgyIdeApp) {
      return [];
    }
    if (inIdeBrain || (hasAgyIdeApp && !hasAgyApp)) {
      push(ideUri);
      push(appUri);
    } else if (hasAgyApp && !inIdeBrain) {
      push(appUri);
      push(ideUri);
    } else {
      push(src.url);
      push(ideUri);
      push(appUri);
    }
    push(src.webUrl);
    return out;
  }

  push(src.url);
  push(src.webUrl);
  return out;
}

module.exports = {
  isLoopbackHost,
  isSafeStorageAvailable,
  encryptToken,
  decryptToken,
  serializeConfig,
  isAllowedExternalUrl,
  isAllowedHarnessUrl,
  sanitizeHarnessCli,
  buildDesktopHarnessCandidates,
};
