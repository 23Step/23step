#!/usr/bin/env node
/**
 * Playwright + Xvfb + CDP driver for the native Linux Antigravity App (Electron GUI).
 *
 * Launches the real `/usr/local/bin/antigravity-app` binary inside a fresh virtual X11
 * session (`Xvfb` + `openbox` + `dbus-run-session`), attaches Playwright over a dedicated
 * ephemeral loopback CDP port (never 9222, so 23step's own Chrome CDP capture is never
 * interfered with), drives the actual desktop UI (project selector, Turbo permissions,
 * model selector, chat composer, send button, or resuming an existing conversation), and
 * waits deterministically for turn completion via the local Hub `ConversationService` API.
 *
 * Outputs a single JSON result object on the last stdout line:
 *   {"conversation_id":"...","response_text":"...","url":"...","run_state":"RUN_STATE_IDLE"}
 */
import { execFileSync, spawn } from "node:child_process";
import fs from "node:fs";
import { createRequire } from "node:module";
import net from "node:net";
import os from "node:os";
import path from "node:path";
import { parseVncOptions, startVncServer, waitForVncHold } from "./vnc_helper.mjs";

const requireFromOpt = createRequire(
  process.env.STEP23_PLAYWRIGHT_PKG || "/opt/e2e-playwright/package.json",
);
const { chromium } = requireFromOpt("playwright");

function parseArgs(argv) {
  const out = {
    appBin: process.env.STEP23_AGY_APP_BIN || "/usr/local/bin/antigravity-app",
    repo: "",
    projectId: "",
    projectName: "",
    resume: "",
    prompt: "",
    model: process.env.STEP23_E2E_MODEL_AGY_APP || "Gemini 3.8 Flash",
    timeoutMs: 180000,
    screenshotPath: "",
    promptSubmittedFile: "",
  };
  for (let i = 2; i < argv.length; i++) {
    const k = argv[i];
    const v = argv[i + 1];
    switch (k) {
      case "--app-bin":
        out.appBin = v;
        i++;
        break;
      case "--repo":
        out.repo = v;
        i++;
        break;
      case "--project-id":
        out.projectId = v;
        i++;
        break;
      case "--project-name":
        out.projectName = v;
        i++;
        break;
      case "--resume":
        out.resume = v;
        i++;
        break;
      case "--prompt":
        out.prompt = v;
        i++;
        break;
      case "--prompt-file":
        out.prompt = fs.readFileSync(v, "utf8");
        i++;
        break;
      case "--model":
        out.model = v;
        i++;
        break;
      case "--timeout-ms":
        out.timeoutMs = Number(v) || out.timeoutMs;
        i++;
        break;
      case "--screenshot":
        out.screenshotPath = v;
        i++;
        break;
      case "--prompt-submitted-file":
        out.promptSubmittedFile = v;
        i++;
        break;
      default:
        throw new Error(`Unknown argument: ${k}`);
    }
  }
  if (!out.prompt) {
    throw new Error("--prompt or --prompt-file is required");
  }
  return out;
}

function getFreePort() {
  return new Promise((resolve, reject) => {
    const srv = net.createServer();
    srv.unref();
    srv.on("error", reject);
    srv.listen(0, "127.0.0.1", () => {
      const addr = srv.address();
      const port = typeof addr === "object" && addr ? addr.port : 0;
      srv.close(() => {
        if (port === 9222) {
          resolve(getFreePort());
        } else {
          resolve(port);
        }
      });
    });
  });
}

function pickFreeDisplay() {
  for (let attempt = 0; attempt < 50; attempt++) {
    const num = 50 + Math.floor(Math.random() * 140);
    if (!fs.existsSync(`/tmp/.X${num}-lock`) && !fs.existsSync(`/tmp/.X11-unix/X${num}`)) {
      return `:${num}`;
    }
  }
  return ":99";
}

function sleep(ms) {
  return new Promise((r) => setTimeout(r, ms));
}

async function waitForFile(checkFn, timeoutMs, label) {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    const val = await checkFn();
    if (val) return val;
    await sleep(300);
  }
  throw new Error(`Timed out waiting for ${label} (${timeoutMs}ms)`);
}

async function getConversation(hub, conversationId) {
  const res = await fetch(
    `http://127.0.0.1:${hub.httpPort}/product.v1.ConversationService/GetConversation`,
    {
      method: "POST",
      headers: {
        "Content-Type": "application/json",
        "Connect-Protocol-Version": "1",
        "x-antigravity-csrf-token": hub.csrfToken,
      },
      body: JSON.stringify({ conversationId }),
    },
  );
  if (!res.ok) {
    const txt = await res.text().catch(() => "");
    throw new Error(`GetConversation HTTP ${res.status}: ${txt}`);
  }
  return res.json();
}

async function listConversations(hub) {
  const res = await fetch(
    `http://127.0.0.1:${hub.httpPort}/product.v1.ConversationService/ListConversations`,
    {
      method: "POST",
      headers: {
        "Content-Type": "application/json",
        "Connect-Protocol-Version": "1",
        "x-antigravity-csrf-token": hub.csrfToken,
      },
      body: JSON.stringify({ pageSize: 20, includeArchived: false }),
    },
  );
  if (!res.ok) return [];
  const j = await res.json();
  return Array.isArray(j.conversations) ? j.conversations : [];
}

function hasRunningStep23Hook() {
  try {
    const out = execFileSync("pgrep", ["-f", "step23_otel\\.py"], {
      encoding: "utf8",
      stdio: ["ignore", "pipe", "ignore"],
    });
    return out.trim().length > 0;
  } catch {
    return false;
  }
}

function killTree(proc) {
  if (!proc || proc.killed || !proc.pid) return;
  try {
    process.kill(-proc.pid, "SIGTERM");
  } catch {
    try {
      proc.kill("SIGTERM");
    } catch {}
  }
}

async function main() {
  const opts = parseArgs(process.argv);
  const vncOpts = parseVncOptions();
  const home = process.env.HOME || os.homedir();
  const cdpPort = await getFreePort();
  const display = pickFreeDisplay();
  let testFailed = false;
  let lastConvId = "";
  let lastCleanUrl = "";

  // Clear stale daemon discovery files in this isolated HOME before launch.
  const daemonDir = path.join(home, ".gemini", "antigravity", "daemon");
  try {
    for (const f of fs.readdirSync(daemonDir)) {
      if (f.startsWith("hub_") && f.endsWith(".json")) {
        fs.rmSync(path.join(daemonDir, f), { force: true });
      }
    }
  } catch {}

  const logDir = fs.mkdtempSync(path.join(os.tmpdir(), "agy-app-e2e-"));
  const appLogPath = path.join(logDir, "app.log");
  const appLogFd = fs.openSync(appLogPath, "w");

  const children = [];
  const cleanup = async () => {
    for (const c of children.reverse()) {
      killTree(c);
    }
    await sleep(1000);
    for (const c of children) {
      if (c && c.pid) {
        try {
          process.kill(-c.pid, "SIGKILL");
        } catch {
          try {
            c.kill("SIGKILL");
          } catch {}
        }
      }
    }
    try {
      fs.closeSync(appLogFd);
    } catch {}
  };

  let browser = null;
  try {
    const xvfb = spawn("Xvfb", [display, "-screen", "0", "1440x900x24", "-ac"], {
      detached: true,
      stdio: "ignore",
    });
    children.push(xvfb);

    const xNum = display.slice(1);
    await waitForFile(
      () => fs.existsSync(`/tmp/.X11-unix/X${xNum}`),
      10000,
      `Xvfb socket ${display}`,
    );

    const guiEnv = {
      ...process.env,
      DISPLAY: display,
      AGY_ADC_AUTH: "true",
      NO_AT_BRIDGE: "1",
    };

    const openbox = spawn("openbox", [], {
      detached: true,
      env: guiEnv,
      stdio: "ignore",
    });
    children.push(openbox);
    await sleep(300);

    const x11vnc = await startVncServer(display, vncOpts);
    if (x11vnc) children.push(x11vnc);

    const appProc = spawn(
      "dbus-run-session",
      [
        "--",
        opts.appBin,
        "--no-sandbox",
        "--disable-gpu",
        "--disable-dev-shm-usage",
        "--password-store=basic",
        "--remote-debugging-address=127.0.0.1",
        `--remote-debugging-port=${cdpPort}`,
      ],
      {
        cwd: opts.repo || home,
        detached: true,
        env: guiEnv,
        stdio: ["ignore", appLogFd, appLogFd],
      },
    );
    children.push(appProc);

    // 1. Wait for hub discovery file (provides local Connect HTTP port + CSRF token).
    const hub = await waitForFile(
      () => {
        try {
          const files = fs
            .readdirSync(daemonDir)
            .filter((f) => f.startsWith("hub_") && f.endsWith(".json"));
          if (!files.length) return null;
          const raw = fs.readFileSync(path.join(daemonDir, files[0]), "utf8");
          const parsed = JSON.parse(raw);
          return parsed.httpPort && parsed.csrfToken ? parsed : null;
        } catch {
          return null;
        }
      },
      30000,
      "Antigravity Hub discovery file",
    );

    // 2. Wait for Electron main window to load the Hub UI (`https://127.0.0.1:<port>/`).
    await waitForFile(
      async () => {
        try {
          const r = await fetch(`http://127.0.0.1:${cdpPort}/json/list`);
          if (!r.ok) return null;
          const list = await r.json();
          return list.some(
            (t) =>
              typeof t.url === "string" &&
              (t.url.startsWith("https://127.0.0.1:") || t.url.startsWith("http://127.0.0.1:")),
          );
        } catch {
          return null;
        }
      },
      30000,
      "Antigravity Electron renderer page on CDP",
    );

    browser = await chromium.connectOverCDP(`http://127.0.0.1:${cdpPort}`);
    const page = browser
      .contexts()
      .flatMap((c) => c.pages())
      .find(
        (p) =>
          p.url().startsWith("https://127.0.0.1:") || p.url().startsWith("http://127.0.0.1:"),
      );
    if (!page) {
      throw new Error("Could not find Antigravity renderer page in CDP contexts");
    }

    // Verify we landed in the authenticated app UI (not the sign-in screen).
    // Fail fast if the sign-in gate persists beyond ~6s instead of burning 25s per turn.
    const composer = page.locator('[role="combobox"][aria-label="Message input"]');
    const authDeadline = Date.now() + 25000;
    let signInSeenAt = 0;
    let reachedComposer = false;
    while (Date.now() < authDeadline) {
      if (await composer.isVisible().catch(() => false)) {
        reachedComposer = true;
        break;
      }
      const bodyText = await page
        .evaluate(() => (document.body ? document.body.innerText.slice(0, 1200) : ""))
        .catch(() => "");
      if (bodyText.includes("Continue with Google") || bodyText.includes("Welcome to Antigravity!")) {
        if (!signInSeenAt) signInSeenAt = Date.now();
        if (Date.now() - signInSeenAt >= 6000) {
          throw new Error(
            `Antigravity App stayed on sign-in screen (GCP ADC credentials may be expired/invalid — run 'gcloud auth application-default login --project <your-gcp-project-id>'). Visible UI:\n${bodyText}`,
          );
        }
      }
      await sleep(300);
    }
    if (!reachedComposer) {
      const bodyText = await page
        .evaluate(() => (document.body ? document.body.innerText.slice(0, 1200) : ""))
        .catch(() => "");
      throw new Error(`Antigravity App did not reach authenticated composer within 25000ms. Visible UI:\n${bodyText}`);
    }
    await page.waitForTimeout(600);

    let convId = "";
    let prevUpdateTime = "";

    if (opts.resume) {
      // Navigate into the existing conversation within the authenticated window.
      let targetConvId = opts.resume;
      if (targetConvId === "continue") {
        const convs = await listConversations(hub);
        if (convs.length === 0) {
          throw new Error("Requested --resume continue, but no existing conversations found");
        }
        targetConvId = convs[0].id;
      }
      convId = targetConvId;
      const before = await getConversation(hub, convId).catch(() => null);
      prevUpdateTime = before?.state?.updateTime || "";

      const origin = new URL(page.url()).origin;
      const qs = opts.projectId ? `?project=${encodeURIComponent(opts.projectId)}` : "";
      await page.goto(`${origin}/c/${encodeURIComponent(convId)}${qs}`, {
        waitUntil: "domcontentloaded",
        timeout: 20000,
      });
      await composer.waitFor({ state: "visible", timeout: 20000 });
      await page.waitForTimeout(800);
    } else {
      // Fresh conversation: select project if configured.
      if (opts.projectName) {
        const projTrigger = page.locator('[data-testid="project-selector-trigger"]');
        if (await projTrigger.isVisible().catch(() => false)) {
          const curProj = (await projTrigger.innerText().catch(() => "")).trim();
          if (curProj !== opts.projectName) {
            await projTrigger.click();
            await page.waitForTimeout(400);
            const menuOpt = page
              .locator('[role="menuitem"], [role="option"], [role="menuitemradio"]')
              .filter({ hasText: opts.projectName })
              .first();
            if (await menuOpt.isVisible().catch(() => false)) {
              await menuOpt.click();
            } else {
              await page.getByText(opts.projectName, { exact: true }).last().click();
            }
            await page.waitForTimeout(600);
          }
        }
        // Ensure Local mode (not New worktree) if a mode toggle appears.
        const localBtn = page.locator("button").filter({ hasText: /^Local$/i }).first();
        if (await localBtn.isVisible().catch(() => false)) {
          await localBtn.click();
          await page.waitForTimeout(300);
        }
      }

      // Ensure Turbo permission preset is active so tools run unattended.
      const permTrigger = page.locator('[data-testid="permissions-selector-trigger"]');
      if (await permTrigger.isVisible().catch(() => false)) {
        const curPerm = (await permTrigger.innerText().catch(() => "")).trim();
        if (!/turbo/i.test(curPerm)) {
          await permTrigger.click();
          await page.waitForTimeout(350);
          const turboOpt = page.getByText("Turbo", { exact: false }).first();
          if (await turboOpt.isVisible().catch(() => false)) {
            await turboOpt.click();
            await page.waitForTimeout(350);
          } else {
            await page.keyboard.press("Escape");
          }
        }
      }

      // Select requested model if available.
      if (opts.model) {
        const modelTrigger = page.locator('[data-testid="model-selector-trigger"]');
        if (await modelTrigger.isVisible().catch(() => false)) {
          const curModel = (await modelTrigger.innerText().catch(() => "")).trim();
          if (!curModel.toLowerCase().includes(opts.model.toLowerCase())) {
            await modelTrigger.click();
            await page.waitForTimeout(350);
            const opt = page
              .locator('[role="menuitem"], [role="option"], [role="menuitemradio"]')
              .filter({ hasText: opts.model })
              .first();
            if (await opt.isVisible().catch(() => false)) {
              await opt.click();
              await page.waitForTimeout(300);
            } else {
              await page.keyboard.press("Escape");
            }
          }
        }
      }
    }

    // Type prompt into the composer and submit via Send button.
    await composer.click();
    await composer.fill(opts.prompt);
    await page.waitForTimeout(250);
    await page.locator('[data-testid="send-button"]').click();
    if (opts.promptSubmittedFile) {
      try {
        fs.writeFileSync(opts.promptSubmittedFile, String(Date.now()), "utf8");
      } catch {}
    }

    // Wait for URL to reflect `/c/<conversationId>` if this was a new conversation.
    if (!convId) {
      convId = await waitForFile(
        () => {
          const m = page.url().match(/\/c\/([a-f0-9-]{8,64})/i);
          return m ? m[1] : null;
        },
        20000,
        "new conversation URL",
      );
    }

    // Poll Hub ConversationService until the turn transitions through RUNNING back to IDLE.
    const deadline = Date.now() + opts.timeoutMs;
    let sawRunning = false;
    let finalState = "UNKNOWN";
    const startMs = Date.now();
    while (Date.now() < deadline) {
      await sleep(1000);
      const conv = await getConversation(hub, convId).catch(() => null);
      const rs = conv?.state?.runState || "UNKNOWN";
      const upd = conv?.state?.updateTime || "";
      finalState = rs;
      if (rs === "RUN_STATE_RUNNING") {
        sawRunning = true;
      }
      const changedSinceResume = !opts.resume || (upd && upd !== prevUpdateTime);
      if (
        rs === "RUN_STATE_IDLE" &&
        (sawRunning || (changedSinceResume && Date.now() - startMs >= 4000))
      ) {
        break;
      }
      // Auto-accept any unexpected modal approval button if permissions ever prompt.
      const acceptBtn = page
        .locator('button:has-text("Allow"), button:has-text("Accept"), button:has-text("Proceed")')
        .first();
      if (await acceptBtn.isVisible().catch(() => false)) {
        await acceptBtn.click().catch(() => {});
      }
    }

    if (finalState !== "RUN_STATE_IDLE") {
      throw new Error(
        `Antigravity App conversation ${convId} did not finish within ${opts.timeoutMs}ms (last runState=${finalState})`,
      );
    }

    // Allow Stop hook (e.g. step23_otel.py flushing headless CDP frames and finalizing
    // the run), SQLite WAL, and transcript writes to settle before exiting the app.
    await page.waitForTimeout(2500);
    const hookDeadline = Date.now() + 20000;
    while (Date.now() < hookDeadline && hasRunningStep23Hook()) {
      await sleep(500);
    }

    if (opts.screenshotPath) {
      await page.screenshot({ path: opts.screenshotPath }).catch(() => {});
    }

    const responseText = await page
      .evaluate(() => (document.body ? document.body.innerText : ""))
      .catch(() => "");

    // Surface any terminal agent error banner clearly so tests fail fast with context.
    if (responseText.includes("Agent terminated due to error")) {
      throw new Error(`Antigravity App reported agent error:\n${responseText.slice(0, 2000)}`);
    }

    const cleanUrl = page.url().replace(/#t=[^&]*/, "");
    lastConvId = convId;
    lastCleanUrl = cleanUrl;
    console.log(
      JSON.stringify({
        conversation_id: convId,
        run_state: finalState,
        url: cleanUrl,
        response_text: responseText,
      }),
    );
  } catch (err) {
    testFailed = true;
    const lsLogPath = path.join(home, ".config", "Antigravity", "logs", "language_server.log");
    let lsTail = "";
    try {
      const lines = fs.readFileSync(lsLogPath, "utf8").split("\n");
      lsTail = lines.slice(-40).join("\n");
    } catch {}
    let appTail = "";
    try {
      const lines = fs.readFileSync(appLogPath, "utf8").split("\n");
      appTail = lines.slice(-30).join("\n");
    } catch {}
    console.error(`playwright_antigravity_app.mjs error: ${err.message}`);
    if (appTail) console.error(`--- app.log tail ---\n${appTail}`);
    if (lsTail) console.error(`--- language_server.log tail ---\n${lsTail}`);
    process.exitCode = 1;
  } finally {
    if (vncOpts.holdEnabled) {
      const extraLines = [
        `App CDP: http://127.0.0.1:${cdpPort}`,
        ...(lastConvId ? [`Conversation: ${lastConvId}`] : []),
        ...(lastCleanUrl ? [`Page URL: ${lastCleanUrl}`] : []),
        ...(opts.repo ? [`Repo: ${opts.repo}`] : []),
      ];
      await waitForVncHold(vncOpts, {
        label: "antigravity-app Desktop GUI turn",
        failed: testFailed,
        extraLines,
      });
    }
    if (browser) {
      await browser.close().catch(() => {});
    }
    await cleanup();
    try {
      fs.rmSync(logDir, { recursive: true, force: true });
    } catch {}
  }
}

await main();
