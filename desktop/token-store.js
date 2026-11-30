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

module.exports = {
  isLoopbackHost,
  isSafeStorageAvailable,
  encryptToken,
  decryptToken,
  serializeConfig,
  isAllowedExternalUrl,
};
