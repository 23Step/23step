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

function serializeConfig({ apiUrl, appUrl, token, preferences, showProgressBarExplicit }, safeStorage) {
  const out = {
    apiUrl,
    appUrl,
    preferences,
  };
  if (typeof showProgressBarExplicit === "boolean") {
    out.showProgressBarExplicit = showProgressBarExplicit;
  }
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

const { execFile } = require("child_process");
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

function extractHarnessConversationId(conversationId, sessionId) {
  const cid = String(conversationId || "").trim();
  if (cid) return cid;
  const sid = String(sessionId || "").trim();
  const low = sid.toLowerCase();
  for (const pfx of [
    "cursor-agent-",
    "codex-agent-",
    "claude-agent-",
    "gemini-agent-",
    "openrouter-agent-",
    "grok-agent-",
    "grok-cloud-",
  ]) {
    if (low.startsWith(pfx) && sid.length > pfx.length) {
      return sid.slice(pfx.length).trim();
    }
  }
  return "";
}

function normalizeHostName(raw) {
  const s = String(raw || "").trim().toLowerCase().replace(/\.+$/, "");
  if (!s) return "";
  return s.endsWith(".local") ? s.slice(0, -6) : s;
}

function hasAntigravityStoreConv(home, root, safeConv, existsSync) {
  if (!home || !safeConv) return false;
  const base = path.join(home, ".gemini", root);
  return !!(
    existsSync(path.join(base, "brain", safeConv)) ||
    existsSync(path.join(base, "conversations", safeConv + ".db"))
  );
}

function resolveDesktopHarnessCli(target, opts = {}) {
  const src = target && typeof target === "object" ? target : {};
  const cli = sanitizeHarnessCli(src.cli);
  if (!cli) return "";
  const id = String(src.id || "").trim().toLowerCase();
  if (id !== "antigravity") return cli;
  if (!/(?:^|[\s&;])agy(?:\s|$)/.test(cli)) return cli;
  const existsSync = typeof opts.existsSync === "function" ? opts.existsSync : fs.existsSync;
  const home = typeof opts.homedir === "string" ? opts.homedir : os.homedir();
  const checkLocalStores = opts.checkLocalStores !== false;
  const convId = extractHarnessConversationId(src.conversationId, src.sessionId);
  const safeConv = /^[A-Za-z0-9._-]{3,128}$/.test(convId) ? convId : "";
  const wsNorm = String(src.workspace || "").replace(/\\/g, "/").toLowerCase();
  const inAppWs = wsNorm.includes("/.gemini/antigravity/");
  const inIdeWs = wsNorm.includes("/.gemini/antigravity-ide/");
  const inCliWs = wsNorm.includes("/.gemini/antigravity-cli/");
  const inAppStore = checkLocalStores && hasAntigravityStoreConv(home, "antigravity", safeConv, existsSync);
  const inIdeStore = checkLocalStores && hasAntigravityStoreConv(home, "antigravity-ide", safeConv, existsSync);
  const inCliStore = checkLocalStores && hasAntigravityStoreConv(home, "antigravity-cli", safeConv, existsSync);
  if (inCliStore || inCliWs) return cli;
  if (inAppStore || inIdeStore || inAppWs || inIdeWs) return "";
  return cli;
}

function resolveDesktopAgentHarnessCli(agent, opts = {}) {
  if (!agent || typeof agent !== "object") return "";
  const cli = sanitizeHarnessCli(agent.harness_cli);
  if (!cli) return "";
  const scope = String(agent.harness_scope || "local").trim().toLowerCase();
  const agentHost = normalizeHostName(agent.hostname);
  const myHost = normalizeHostName(opts.localHostname);
  const remoteHost = scope === "local" && !!agentHost && !!myHost && agentHost !== myHost;
  return resolveDesktopHarnessCli(
    {
      id: agent.harness_id,
      cli,
      workspace: agent.workspace,
      conversationId: agent.conversation_id,
      sessionId: agent.session_id,
    },
    {
      ...opts,
      checkLocalStores: !remoteHost,
    }
  );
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
  const convId = extractHarnessConversationId(src.conversationId, src.sessionId);
  const wsEnc = encodeLocalFileUriPath(src.workspace || "");
  const safeConv = /^[A-Za-z0-9._-]{3,128}$/.test(convId) ? convId : "";

  if (id === "antigravity") {
    const hasAgyApp =
      platform === "darwin" &&
      (existsSync("/Applications/Antigravity.app") ||
        existsSync("/Volumes/Antigravity/Antigravity.app") ||
        (home && existsSync(path.join(home, "Applications", "Antigravity.app"))));
    const hasAgyIdeApp =
      platform === "darwin" &&
      (existsSync("/Applications/Antigravity IDE.app") ||
        (home && existsSync(path.join(home, "Applications", "Antigravity IDE.app"))));
    const inIdeBrain = hasAntigravityStoreConv(home, "antigravity-ide", safeConv, existsSync);
    const inAppBrain = hasAntigravityStoreConv(home, "antigravity", safeConv, existsSync);
    const inCliBrain = hasAntigravityStoreConv(home, "antigravity-cli", safeConv, existsSync);

    const ideUri = safeConv
      ? "antigravity-ide://google.google-antigravity/open-conversation?cascadeId=" +
        encodeURIComponent(safeConv) +
        "&path=" +
        encodeURIComponent("/c/" + safeConv)
      : wsEnc
        ? "antigravity-ide://file" + wsEnc
        : "antigravity-ide://";
    const appUri = safeConv
      ? "antigravity://c/" + encodeURIComponent(safeConv)
      : "antigravity://";

    if (inCliBrain && !inIdeBrain && !inAppBrain && !hasAgyApp && !hasAgyIdeApp) {
      return [];
    }
    if (inIdeBrain && !inAppBrain) {
      push(ideUri);
      push(appUri);
    } else if (inAppBrain && !inIdeBrain) {
      push(appUri);
      push(ideUri);
    } else if (hasAgyIdeApp && !hasAgyApp) {
      push(ideUri);
      push(appUri);
    } else if (hasAgyApp) {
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

const MAC_ACTIVATE_HANDLER_JXA = [
  'ObjC.import("AppKit");',
  "function run(argv) {",
  '  var raw = argv && argv[0] ? String(argv[0]) : "";',
  '  if (!raw) return "";',
  "  var ws = $.NSWorkspace.sharedWorkspace;",
  "  var nsUrl = $.NSURL.URLWithString(raw);",
  '  if (!nsUrl || nsUrl.isNil()) return "";',
  "  var appUrl = ws.URLForApplicationToOpenURL(nsUrl);",
  '  if (!appUrl || appUrl.isNil()) return "";',
  "  var bundle = $.NSBundle.bundleWithURL(appUrl);",
  '  var bid = bundle && !bundle.isNil() ? ObjC.unwrap(bundle.bundleIdentifier) : "";',
  '  var appPath = ObjC.unwrap(appUrl.path) || "";',
  "  if (bid) {",
  "    var running = $.NSRunningApplication.runningApplicationsWithBundleIdentifier(bid);",
  "    var count = running ? Number(running.count) : 0;",
  "    for (var i = 0; i < count; i++) {",
  "      var ra = running.objectAtIndex(i);",
  "      if (ra && !ra.isNil()) {",
  "        ra.unhide;",
  "        ra.activateWithOptions($.NSApplicationActivateIgnoringOtherApps);",
  "      }",
  "    }",
  "  }",
  '  return JSON.stringify({ bundleId: bid || "", appPath: appPath || "" });',
  "}",
].join("\n");

function isSafeMacAppPath(raw) {
  const s = String(raw || "").trim();
  if (!s || s.length > 512 || /[\u0000-\u001f\u007f]/.test(s)) return "";
  if (!s.startsWith("/") || s.startsWith("//") || !s.toLowerCase().endsWith(".app")) {
    return "";
  }
  return s;
}

function isSafeMacBundleId(raw) {
  const s = String(raw || "").trim();
  return /^[A-Za-z0-9._-]{2,200}$/.test(s) ? s : "";
}

function execFileAsync(bin, args, timeoutMs, execFileFn) {
  const runner = typeof execFileFn === "function" ? execFileFn : execFile;
  return new Promise((resolve, reject) => {
    runner(
      bin,
      args,
      { timeout: timeoutMs, windowsHide: true, maxBuffer: 64 * 1024 },
      (err, stdout) => {
        if (err) reject(err);
        else resolve(String(stdout || ""));
      }
    );
  });
}

/**
 * Opens an already-validated URL via Electron's openExternal and, on macOS,
 * follows up by explicitly activating the LaunchServices handler app so macOS
 * Mission Control switches Desktops / Full-Screen Spaces to the target window
 * (matching native notification clicks without requiring Automation/Accessibility TCC).
 */
async function openUrlWithMacSpaceSwitch(safeUrl, opts = {}) {
  const target = String(safeUrl || "").trim();
  if (!target || /[\u0000-\u001f\u007f]/.test(target)) {
    throw new Error("invalid external URL");
  }
  const openExternal = opts.openExternal;
  if (typeof openExternal !== "function") {
    throw new Error("openExternal callback is required");
  }
  const platform = typeof opts.platform === "string" ? opts.platform : process.platform;
  if (platform !== "darwin") {
    await openExternal(target);
    return { ok: true, activated: false };
  }

  if (typeof opts.beforeOpen === "function") {
    try {
      opts.beforeOpen();
    } catch (_e) {}
  }

  await openExternal(target, { activate: true });

  const delayMs =
    typeof opts.activateDelayMs === "number" && opts.activateDelayMs >= 0
      ? opts.activateDelayMs
      : 120;
  if (delayMs > 0) {
    const sleepFn =
      typeof opts.sleep === "function"
        ? opts.sleep
        : (ms) => new Promise((r) => setTimeout(r, ms));
    await sleepFn(delayMs);
  }

  let appPath = "";
  let bundleId = "";
  try {
    const out = await execFileAsync(
      "/usr/bin/osascript",
      ["-l", "JavaScript", "-e", MAC_ACTIVATE_HANDLER_JXA, target],
      3000,
      opts.execFile
    );
    const parsed = JSON.parse(String(out || "").trim() || "{}");
    appPath = isSafeMacAppPath(parsed.appPath);
    bundleId = isSafeMacBundleId(parsed.bundleId);
  } catch (_e) {}

  if (appPath || bundleId) {
    const openArgs = appPath ? ["-a", appPath] : ["-b", bundleId];
    try {
      await execFileAsync("/usr/bin/open", openArgs, 3000, opts.execFile);
      return { ok: true, activated: true, appPath, bundleId };
    } catch (_e) {
      if (appPath && bundleId) {
        try {
          await execFileAsync("/usr/bin/open", ["-b", bundleId], 3000, opts.execFile);
          return { ok: true, activated: true, appPath: "", bundleId };
        } catch (_e2) {}
      }
    }
  }
  return { ok: true, activated: false, appPath, bundleId };
}

const VALID_DOCK_EDGES = new Set(["right", "left", "top", "bottom"]);

function sanitizeDockEdge(raw) {
  const s = String(raw || "").trim().toLowerCase();
  return VALID_DOCK_EDGES.has(s) ? s : "right";
}

function clampDockOffsetPct(raw, fallback = 50) {
  const n = Number(raw);
  if (!Number.isFinite(n)) return fallback;
  return Math.round(Math.min(100, Math.max(0, n)) * 10) / 10;
}

/**
 * Resolves the target dock edge and percentage offset along that edge from a
 * normalized pointer position (relX, relY in 0..1) inside the display workArea
 * or browser viewport. Uses hysteresis along the current edge so dragging up
 * and down near corners never accidentally flips orientations.
 */
function computeDockDragPlacement({ relX, relY, currentEdge = "right" } = {}) {
  const edgeNow = sanitizeDockEdge(currentEdge);
  const x = Math.min(1, Math.max(0, Number.isFinite(Number(relX)) ? Number(relX) : 1));
  const y = Math.min(1, Math.max(0, Number.isFinite(Number(relY)) ? Number(relY) : 0.5));

  const dLeft = x;
  const dRight = 1 - x;
  const dTop = y;
  const dBottom = 1 - y;

  const distByEdge = {
    left: dLeft,
    right: dRight,
    top: dTop,
    bottom: dBottom,
  };

  let dockEdge = edgeNow;
  if (distByEdge[edgeNow] > 0.14) {
    let bestEdge = edgeNow;
    let bestDist = Infinity;
    for (const cand of ["right", "left", "top", "bottom"]) {
      if (distByEdge[cand] < bestDist) {
        bestDist = distByEdge[cand];
        bestEdge = cand;
      }
    }
    dockEdge = bestEdge;
  }

  const rawPct = dockEdge === "top" || dockEdge === "bottom" ? x * 100 : y * 100;
  return {
    dockEdge,
    dockOffsetPct: clampDockOffsetPct(rawPct, 50),
  };
}

function computeOverlayWindowBounds({
  workArea,
  dockEdge = "right",
  panelWidthPx = 400,
  minPanelWidth = 320,
  maxPanelWidth = 640,
  panelChromeExtra = 64,
  railWinSize = 50,
  layout = {},
  isLinux = false,
} = {}) {
  const wa = workArea && typeof workArea === "object"
    ? {
        x: Math.round(Number(workArea.x) || 0),
        y: Math.round(Number(workArea.y) || 0),
        width: Math.max(360, Math.round(Number(workArea.width) || 1280)),
        height: Math.max(360, Math.round(Number(workArea.height) || 800)),
      }
    : { x: 0, y: 0, width: 1280, height: 800 };

  if (layout && layout.dragging) {
    return { x: wa.x, y: wa.y, width: wa.width, height: wa.height };
  }

  const edge = sanitizeDockEdge(dockEdge);
  const clampedW = Math.round(
    Math.min(maxPanelWidth, Math.max(minPanelWidth, Number(panelWidthPx) || 400))
  );

  if (edge === "top" || edge === "bottom") {
    const maxExpandedH = Math.max(420, Math.min(wa.height, Math.round(wa.height * 0.82)));
    let height = maxExpandedH;
    if (isLinux) {
      if (layout.resizing || layout.expanded || layout.popover || layout.flash) {
        height = maxExpandedH;
      } else {
        height = railWinSize;
      }
    }
    const width = wa.width;
    const x = wa.x;
    const y = edge === "top" ? wa.y : wa.y + wa.height - height;
    return { x, y, width, height };
  }

  const maxAllowedW = Math.max(360, wa.width - 16);
  const curExpandedW = Math.min(maxAllowedW, clampedW + panelChromeExtra);
  const maxExpandedW = Math.min(maxAllowedW, maxPanelWidth + panelChromeExtra);
  let width = layout.resizing ? maxExpandedW : curExpandedW;
  if (isLinux) {
    if (layout.resizing) {
      width = maxExpandedW;
    } else if (layout.expanded || layout.popover || layout.flash) {
      width = curExpandedW;
    } else {
      width = railWinSize;
    }
  }
  const height = Math.max(420, wa.height);
  const x = edge === "left" ? wa.x : wa.x + wa.width - width;
  const y = wa.y;
  return { x, y, width, height };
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
  extractHarnessConversationId,
  resolveDesktopHarnessCli,
  resolveDesktopAgentHarnessCli,
  buildDesktopHarnessCandidates,
  openUrlWithMacSpaceSwitch,
  sanitizeDockEdge,
  clampDockOffsetPct,
  computeDockDragPlacement,
  computeOverlayWindowBounds,
};
