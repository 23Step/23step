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

function serializeConfig(
  {
    apiUrl,
    appUrl,
    token,
    preferences,
    showProgressBarExplicit,
    askIn23stepExplicit,
    commitReadyExplicit,
    autoLaunchCommitActionsExplicit,
    loginItemAppliedPath,
  },
  safeStorage
) {
  const out = {
    apiUrl,
    appUrl,
    preferences,
  };
  if (typeof showProgressBarExplicit === "boolean") {
    out.showProgressBarExplicit = showProgressBarExplicit;
  }
  if (typeof askIn23stepExplicit === "boolean") {
    out.askIn23stepExplicit = askIn23stepExplicit;
  }
  if (typeof commitReadyExplicit === "boolean") {
    out.commitReadyExplicit = commitReadyExplicit;
  }
  if (typeof autoLaunchCommitActionsExplicit === "boolean") {
    out.autoLaunchCommitActionsExplicit = autoLaunchCommitActionsExplicit;
  }
  if (typeof loginItemAppliedPath === "string" && loginItemAppliedPath.trim()) {
    out.loginItemAppliedPath = loginItemAppliedPath.trim();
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
  const harnessRaw = String(src.harness || "").trim().toLowerCase();
  const explicitCli = harnessRaw.includes("antigravity-cli") || harnessRaw === "agy-cli" || harnessRaw === "agy";
  const explicitAppOrIde = harnessRaw.includes("antigravity-app") || harnessRaw.includes("antigravity-ide");
  const inAppWs = wsNorm.includes("/.gemini/antigravity/");
  const inIdeWs = wsNorm.includes("/.gemini/antigravity-ide/");
  const inCliWs = wsNorm.includes("/.gemini/antigravity-cli/");
  const inAppStore = checkLocalStores && hasAntigravityStoreConv(home, "antigravity", safeConv, existsSync);
  const inIdeStore = checkLocalStores && hasAntigravityStoreConv(home, "antigravity-ide", safeConv, existsSync);
  const inCliStore = checkLocalStores && hasAntigravityStoreConv(home, "antigravity-cli", safeConv, existsSync);
  if (inCliStore) return cli;
  if (inAppStore || inIdeStore) return "";
  if (explicitCli) return cli;
  if (explicitAppOrIde) return "";
  if (inCliWs) return cli;
  if (inAppWs || inIdeWs) return "";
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
      harness: agent.harness,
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

function sanitizeDockDisplayId(raw) {
  if (raw === null || raw === undefined) return "";
  if (typeof raw === "number") {
    if (!Number.isFinite(raw)) return "";
    const s = String(Math.trunc(raw));
    return /^-?\d{1,24}$/.test(s) ? s : "";
  }
  const s = String(raw).trim();
  if (!s) return "";
  const low = s.toLowerCase();
  if (low === "primary" || low === "auto") return "";
  return /^-?\d{1,24}$/.test(s) ? s : "";
}

function sanitizeDisplayRect(rect, fallback) {
  const fb = fallback || { x: 0, y: 0, width: 1280, height: 800 };
  if (!rect || typeof rect !== "object") {
    return { x: fb.x, y: fb.y, width: fb.width, height: fb.height };
  }
  const x = Number.isFinite(Number(rect.x)) ? Math.round(Number(rect.x)) : fb.x;
  const y = Number.isFinite(Number(rect.y)) ? Math.round(Number(rect.y)) : fb.y;
  const wNum = Number(rect.width);
  const hNum = Number(rect.height);
  const width = Number.isFinite(wNum) && wNum > 0 ? Math.round(wNum) : fb.width;
  const height = Number.isFinite(hNum) && hNum > 0 ? Math.round(hNum) : fb.height;
  return { x, y, width, height };
}

function normalizeDisplays(rawDisplays, primaryDisplay) {
  const input = Array.isArray(rawDisplays) && rawDisplays.length > 0
    ? rawDisplays.filter((d) => d && typeof d === "object")
    : primaryDisplay && typeof primaryDisplay === "object"
      ? [primaryDisplay]
      : [];

  if (input.length === 0) {
    const fallbackRect = { x: 0, y: 0, width: 1280, height: 800 };
    return [
      {
        id: "0",
        index: 1,
        name: "Display 1",
        shortLabel: "Display 1",
        label: "Display 1 (1280×800 · Primary)",
        resolution: "1280×800",
        positionHint: "",
        isPrimary: true,
        bounds: { ...fallbackRect },
        workArea: { ...fallbackRect },
        scaleFactor: 1,
      },
    ];
  }

  let primaryId =
    primaryDisplay && typeof primaryDisplay === "object"
      ? sanitizeDockDisplayId(primaryDisplay.id)
      : "";
  if (!primaryId) {
    const marked = input.find((d) => d.isPrimary === true || d.primary === true);
    if (marked) primaryId = sanitizeDockDisplayId(marked.id);
  }

  const seen = new Set();
  const entries = [];
  for (let i = 0; i < input.length; i++) {
    const d = input[i];
    const id = sanitizeDockDisplayId(d.id) || String(i + 1);
    if (seen.has(id)) continue;
    seen.add(id);

    const bounds = sanitizeDisplayRect(d.bounds, sanitizeDisplayRect(d.workArea));
    const workArea = sanitizeDisplayRect(d.workArea, bounds);
    const sfNum = Number(d.scaleFactor);
    const scaleFactor = Number.isFinite(sfNum) && sfNum > 0 ? sfNum : 1;
    const rawName = String(d.label || d.name || "")
      .replace(/[\u0000-\u001f\u007f]+/g, " ")
      .replace(/\s+/g, " ")
      .trim()
      .slice(0, 64);

    entries.push({
      id,
      rawName,
      isPrimary: primaryId ? id === primaryId : false,
      bounds,
      workArea,
      scaleFactor,
    });
  }

  if (entries.length > 0 && !entries.some((e) => e.isPrimary)) {
    entries[0].isPrimary = true;
  }

  // Sort spatially left-to-right, then top-to-bottom so Display 1..N match physical layout.
  entries.sort((a, b) => {
    if (a.bounds.x !== b.bounds.x) return a.bounds.x - b.bounds.x;
    if (a.bounds.y !== b.bounds.y) return a.bounds.y - b.bounds.y;
    if (a.isPrimary !== b.isPrimary) return a.isPrimary ? -1 : 1;
    return a.id.localeCompare(b.id, "en", { numeric: true });
  });

  // Compute spatial hints ("Left"/"Right" or "Top"/"Bottom") for multi-monitor setups.
  const hints = entries.map(() => "");
  if (entries.length === 2) {
    const c0x = entries[0].bounds.x + entries[0].bounds.width / 2;
    const c0y = entries[0].bounds.y + entries[0].bounds.height / 2;
    const c1x = entries[1].bounds.x + entries[1].bounds.width / 2;
    const c1y = entries[1].bounds.y + entries[1].bounds.height / 2;
    const dx = c1x - c0x;
    const dy = c1y - c0y;
    if (Math.abs(dx) >= Math.abs(dy)) {
      hints[0] = "Left";
      hints[1] = "Right";
    } else if (dy >= 0) {
      hints[0] = "Top";
      hints[1] = "Bottom";
    } else {
      hints[0] = "Bottom";
      hints[1] = "Top";
    }
  } else if (entries.length >= 3) {
    const xs = entries.map((e) => e.bounds.x + e.bounds.width / 2);
    const ys = entries.map((e) => e.bounds.y + e.bounds.height / 2);
    const spanX = Math.max(...xs) - Math.min(...xs);
    const spanY = Math.max(...ys) - Math.min(...ys);
    if (spanX >= spanY) {
      hints[0] = "Left";
      hints[entries.length - 1] = "Right";
      if (entries.length === 3) hints[1] = "Center";
    } else {
      let topIdx = 0;
      let botIdx = 0;
      for (let i = 1; i < ys.length; i++) {
        if (ys[i] < ys[topIdx]) topIdx = i;
        if (ys[i] > ys[botIdx]) botIdx = i;
      }
      hints[topIdx] = "Top";
      hints[botIdx] = "Bottom";
    }
  }

  return entries.map((e, idx) => {
    const index = idx + 1;
    const resolution = `${e.bounds.width}×${e.bounds.height}`;
    const positionHint = hints[idx] || "";
    const hasCustomName =
      !!e.rawName && e.rawName.toLowerCase() !== `display ${index}`;
    const name = hasCustomName ? e.rawName : `Display ${index}`;
    const shortLabel = hasCustomName ? `Display ${index} · ${e.rawName}` : `Display ${index}`;
    const meta = [];
    if (positionHint) meta.push(positionHint);
    meta.push(resolution);
    if (e.isPrimary) meta.push("Primary");
    const label = `${shortLabel} (${meta.join(" · ")})`;

    return {
      id: e.id,
      index,
      name,
      shortLabel,
      label,
      resolution,
      positionHint,
      isPrimary: e.isPrimary,
      bounds: e.bounds,
      workArea: e.workArea,
      scaleFactor: e.scaleFactor,
    };
  });
}

function resolveOverlayDisplay(rawDisplays, primaryDisplay, dockDisplayId) {
  const displays = normalizeDisplays(rawDisplays, primaryDisplay);
  const primary = displays.find((d) => d.isPrimary) || displays[0];
  const selectedDisplayId = sanitizeDockDisplayId(dockDisplayId);

  if (!selectedDisplayId) {
    return {
      displays,
      primaryDisplayId: primary ? primary.id : "",
      selectedDisplayId: "",
      activeDisplayId: primary ? primary.id : "",
      activeDisplay: primary,
      isSelectedDisconnected: false,
    };
  }

  const matched = displays.find((d) => d.id === selectedDisplayId);
  if (matched) {
    return {
      displays,
      primaryDisplayId: primary ? primary.id : "",
      selectedDisplayId,
      activeDisplayId: matched.id,
      activeDisplay: matched,
      isSelectedDisconnected: false,
    };
  }

  return {
    displays,
    primaryDisplayId: primary ? primary.id : "",
    selectedDisplayId,
    activeDisplayId: primary ? primary.id : "",
    activeDisplay: primary,
    isSelectedDisconnected: true,
  };
}

function computeNextDisplayId(displays, activeDisplayId) {
  if (!Array.isArray(displays) || displays.length <= 1) return "";
  const curId = sanitizeDockDisplayId(activeDisplayId);
  const idx = displays.findIndex((d) => d && String(d.id) === curId);
  const nextIdx = idx >= 0 ? (idx + 1) % displays.length : 0;
  return String(displays[nextIdx].id);
}

function computeDisplayMapLayout(displays, opts = {}) {
  if (!Array.isArray(displays) || displays.length === 0) return [];
  const canvasW = Number.isFinite(Number(opts.width)) && Number(opts.width) > 0 ? Number(opts.width) : 440;
  const canvasH = Number.isFinite(Number(opts.height)) && Number(opts.height) > 0 ? Number(opts.height) : 108;
  const pad = Number.isFinite(Number(opts.pad)) && Number(opts.pad) >= 0 ? Number(opts.pad) : 10;

  let minX = Infinity;
  let minY = Infinity;
  let maxX = -Infinity;
  let maxY = -Infinity;
  for (const d of displays) {
    const b = (d && d.bounds) || (d && d.workArea) || { x: 0, y: 0, width: 1280, height: 800 };
    if (b.x < minX) minX = b.x;
    if (b.y < minY) minY = b.y;
    if (b.x + b.width > maxX) maxX = b.x + b.width;
    if (b.y + b.height > maxY) maxY = b.y + b.height;
  }

  const totalW = Math.max(1, maxX - minX);
  const totalH = Math.max(1, maxY - minY);
  const availW = Math.max(20, canvasW - pad * 2);
  const availH = Math.max(20, canvasH - pad * 2);
  const scale = Math.min(availW / totalW, availH / totalH);
  const groupW = totalW * scale;
  const groupH = totalH * scale;
  const offX = (canvasW - groupW) / 2;
  const offY = (canvasH - groupH) / 2;

  return displays.map((d) => {
    const b = (d && d.bounds) || (d && d.workArea) || { x: 0, y: 0, width: 1280, height: 800 };
    const xPx = offX + (b.x - minX) * scale;
    const yPx = offY + (b.y - minY) * scale;
    const wPx = Math.max(24, b.width * scale);
    const hPx = Math.max(24, b.height * scale);
    return {
      ...d,
      leftPct: Math.round((xPx / canvasW) * 10000) / 100,
      topPct: Math.round((yPx / canvasH) * 10000) / 100,
      widthPct: Math.round((wPx / canvasW) * 10000) / 100,
      heightPct: Math.round((hPx / canvasH) * 10000) / 100,
    };
  });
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
  sanitizeDockDisplayId,
  normalizeDisplays,
  resolveOverlayDisplay,
  computeNextDisplayId,
  computeDisplayMapLayout,
};
