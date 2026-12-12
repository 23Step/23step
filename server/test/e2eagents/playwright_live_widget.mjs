#!/usr/bin/env node
/**
 * Playwright + Xvfb + Openbox + D-Bus + CDP E2E driver for the real Electron
 * 23step Live Widget (`desktop/`).
 *
 * Launches multiple isolated `23step Overlay` Electron GUI instances concurrently
 * inside a fresh virtual X11 desktop (one per member of the "23step E2E Live Widget"
 * organization on dev.23step.com), connects to every Electron window (both the
 * floating right-edge dock `index.html` and the real Settings window `settings.html`)
 * over loopback CDP, drives live runs/traces/screenshots/visibility/settings against
 * https://dev.23step.com, and asserts full team & squad notification semantics.
 *
 * Outputs a single JSON summary line on stdout on success.
 */
import { spawn } from "node:child_process";
import fs from "node:fs";
import { createRequire } from "node:module";
import net from "node:net";
import os from "node:os";
import path from "node:path";
import zlib from "node:zlib";
import {
  arrangeLiveWidgetWindowsForVnc,
  parseVncOptions,
  startVncServer,
  waitForVncHold,
} from "./vnc_helper.mjs";

const requireFromOpt = createRequire(
  process.env.STEP23_PLAYWRIGHT_PKG || "/opt/e2e-playwright/package.json",
);
const { chromium } = requireFromOpt("playwright");

function parseArgs(argv) {
  const out = {
    apiUrl: (process.env.STEP23_E2E_API || "https://dev.23step.com").replace(/\/+$/, ""),
    provisionFile: process.env.STEP23_E2E_PROVISION_FILE || "",
    desktopDir: "",
    electronBin:
      process.env.STEP23_ELECTRON_BIN ||
      "/opt/step23-overlay-electron/node_modules/electron/dist/electron",
    deleteAfter: process.env.STEP23_E2E_DELETE_AFTER === "1",
    screenshotDir: process.env.STEP23_E2E_SCREENSHOT_DIR || "",
  };
  for (let i = 2; i < argv.length; i++) {
    const k = argv[i];
    const v = argv[i + 1];
    switch (k) {
      case "--api":
        out.apiUrl = String(v || "").replace(/\/+$/, "");
        i++;
        break;
      case "--provision-file":
        out.provisionFile = v;
        i++;
        break;
      case "--desktop-dir":
        out.desktopDir = v;
        i++;
        break;
      case "--electron-bin":
        out.electronBin = v;
        i++;
        break;
      case "--screenshot-dir":
        out.screenshotDir = v;
        i++;
        break;
      default:
        throw new Error(`Unknown argument: ${k}`);
    }
  }
  if (!out.provisionFile || !fs.existsSync(out.provisionFile)) {
    throw new Error("--provision-file (or STEP23_E2E_PROVISION_FILE) must point to a valid JSON file");
  }
  if (!out.desktopDir) {
    out.desktopDir = path.resolve(path.dirname(new URL(import.meta.url).pathname), "../../../desktop");
  }
  if (!fs.existsSync(out.electronBin)) {
    const fallbacks = [
      "/usr/local/bin/step23-electron",
      path.join(out.desktopDir, "node_modules", ".bin", "electron"),
    ];
    for (const fb of fallbacks) {
      if (fs.existsSync(fb)) {
        out.electronBin = fb;
        break;
      }
    }
  }
  if (!fs.existsSync(out.electronBin)) {
    throw new Error(`Electron binary not found at ${out.electronBin}`);
  }
  return out;
}

function assert(cond, msg) {
  if (!cond) throw new Error(`Assertion failed: ${msg}`);
}

function sleep(ms) {
  return new Promise((r) => setTimeout(r, ms));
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
        if (port === 9222) resolve(getFreePort());
        else resolve(port);
      });
    });
  });
}

function pickFreeDisplay() {
  for (let attempt = 0; attempt < 60; attempt++) {
    const num = 60 + Math.floor(Math.random() * 130);
    if (!fs.existsSync(`/tmp/.X${num}-lock`) && !fs.existsSync(`/tmp/.X11-unix/X${num}`)) {
      return `:${num}`;
    }
  }
  return ":98";
}

function killTree(proc, sig = "SIGTERM") {
  if (!proc || !proc.pid) return;
  try {
    process.kill(-proc.pid, sig);
  } catch {
    try {
      proc.kill(sig);
    } catch {}
  }
}

function runHookScript(scriptPath, args, { cwd, env, stdinText, timeoutMs = 15000 } = {}) {
  return new Promise((resolve, reject) => {
    const child = spawn("python3", [scriptPath, ...(args || [])], {
      cwd,
      env,
      stdio: ["pipe", "pipe", "pipe"],
    });
    let stdout = "";
    let stderr = "";
    let done = false;
    const timer = setTimeout(() => {
      if (done) return;
      done = true;
      try {
        child.kill("SIGKILL");
      } catch {}
      reject(new Error(`Hook ${path.basename(scriptPath)} ${(args || []).join(" ")} timed out after ${timeoutMs}ms`));
    }, timeoutMs);
    child.stdout.on("data", (d) => {
      stdout += d.toString("utf8");
    });
    child.stderr.on("data", (d) => {
      stderr += d.toString("utf8");
    });
    child.on("error", (err) => {
      if (done) return;
      done = true;
      clearTimeout(timer);
      reject(err);
    });
    child.on("close", (code) => {
      if (done) return;
      done = true;
      clearTimeout(timer);
      if (code !== 0) {
        reject(new Error(`Hook ${path.basename(scriptPath)} exited ${code}: stdout=${stdout} stderr=${stderr}`));
        return;
      }
      resolve({ stdout, stderr });
    });
    if (stdinText) {
      child.stdin.write(stdinText);
    }
    child.stdin.end();
  });
}

async function waitFor(label, checkFn, timeoutMs = 20000, intervalMs = 200) {
  const deadline = Date.now() + timeoutMs;
  let lastErr = null;
  let lastVal = null;
  while (Date.now() < deadline) {
    try {
      const val = await checkFn();
      if (val) return val;
      lastVal = val;
    } catch (err) {
      lastErr = err;
    }
    await sleep(intervalMs);
  }
  const extra = lastErr ? ` (last error: ${lastErr.message})` : ` (last value: ${JSON.stringify(lastVal)})`;
  throw new Error(`Timed out waiting for ${label} after ${timeoutMs}ms${extra}`);
}

// Pure-JS solid-color RGBA PNG generator (zero native deps).
function makeTestPNG(width, height, r, g, b) {
  const raw = Buffer.alloc(height * (1 + width * 4));
  for (let y = 0; y < height; y++) {
    const row = y * (1 + width * 4);
    raw[row] = 0;
    for (let x = 0; x < width; x++) {
      const p = row + 1 + x * 4;
      const stripe = ((x >> 4) + (y >> 4)) % 2 === 0;
      raw[p] = stripe ? r : Math.min(255, r + 35);
      raw[p + 1] = stripe ? g : Math.min(255, g + 35);
      raw[p + 2] = stripe ? b : Math.min(255, b + 35);
      raw[p + 3] = 255;
    }
  }
  function crc32(buf) {
    let c = 0xffffffff;
    for (let i = 0; i < buf.length; i++) {
      c ^= buf[i];
      for (let k = 0; k < 8; k++) c = c & 1 ? 0xedb88320 ^ (c >>> 1) : c >>> 1;
    }
    return (c ^ 0xffffffff) >>> 0;
  }
  function chunk(type, data) {
    const t = Buffer.from(type, "ascii");
    const len = Buffer.alloc(4);
    len.writeUInt32BE(data.length, 0);
    const crc = Buffer.alloc(4);
    crc.writeUInt32BE(crc32(Buffer.concat([t, data])), 0);
    return Buffer.concat([len, t, data, crc]);
  }
  const sig = Buffer.from([137, 80, 78, 71, 13, 10, 26, 10]);
  const ihdr = Buffer.alloc(13);
  ihdr.writeUInt32BE(width, 0);
  ihdr.writeUInt32BE(height, 4);
  ihdr[8] = 8;
  ihdr[9] = 6;
  return Buffer.concat([sig, chunk("IHDR", ihdr), chunk("IDAT", zlib.deflateSync(raw)), chunk("IEND", Buffer.alloc(0))]);
}

async function apiReq(apiUrl, method, urlPath, { bearer, cookie, contentType, body } = {}) {
  const headers = {};
  if (bearer) headers.Authorization = `Bearer ${bearer}`;
  if (cookie) headers.Cookie = cookie;
  if (contentType) headers["Content-Type"] = contentType;
  const res = await fetch(`${apiUrl}${urlPath}`, {
    method,
    headers,
    body: body !== undefined ? (typeof body === "string" ? body : JSON.stringify(body)) : undefined,
    redirect: "manual",
  });
  const text = await res.text();
  return { status: res.status, text, json: () => JSON.parse(text) };
}

class DevAPI {
  constructor(apiUrl, members, deleteAfter) {
    this.apiUrl = apiUrl;
    this.members = members;
    this.deleteAfter = deleteAfter;
    this.createdRuns = [];
    this.modifiedServerPrefs = new Set();
    this.runTag = `lw-e2e-${Date.now().toString(36)}`;
  }

  async createSharedRun(role, { name, prompt, visibility, discoverability, isBackground = false, backgroundKind = "", previousStep = "" }) {
    const m = this.members[role];
    assert(m, `unknown member role ${role}`);
    const sessionID = `${this.runTag}-${role}-${visibility}-${Math.random().toString(36).slice(2, 7)}`;
    const host = `${this.runTag}-${role}`;
    const body = {
      screen_w: 1280,
      screen_h: 720,
      scale: 1,
      run_name: name,
      prompt: prompt || `Live widget E2E prompt: ${name}`,
      session_id: sessionID,
      hostname: host,
    };
    if (isBackground) {
      body.is_background = true;
      if (backgroundKind) body.background_kind = backgroundKind;
    }
    if (previousStep) {
      body.previous_step = previousStep;
    }
    const cRes = await apiReq(this.apiUrl, "POST", "/runs", {
      bearer: m.write_key,
      contentType: "application/json",
      body,
    });
    assert(cRes.status === 200 || cRes.status === 201, `POST /runs (${role}/${name}) = ${cRes.status}: ${cRes.text}`);
    const { run_id: runID } = cRes.json();
    assert(runID, `missing run_id in POST /runs response: ${cRes.text}`);
    this.createdRuns.push({ runID, role, finalized: false });

    const sRes = await apiReq(this.apiUrl, "POST", `/runs/${runID}/share`, {
      bearer: m.write_key,
      contentType: "application/json",
      body: {},
    });
    assert(sRes.status === 200 || sRes.status === 201, `POST /runs/${runID}/share = ${sRes.status}: ${sRes.text}`);
    const { share_id: shareID } = sRes.json();
    assert(shareID, `missing share_id in share response: ${sRes.text}`);

    if (visibility && visibility !== "private") {
      const disc = discoverability || (visibility === "public" ? "org" : visibility);
      const pRes = await apiReq(this.apiUrl, "PATCH", `/s/${shareID}`, {
        bearer: m.rw_key || m.rw_ui_key,
        contentType: "application/json",
        body: { visibility, discoverability: disc },
      });
      assert(pRes.status === 200, `PATCH /s/${shareID} (${visibility}/${disc}) = ${pRes.status}: ${pRes.text}`);
      const patched = pRes.json();
      assert(
        patched.visibility === visibility,
        `PATCH /s/${shareID} returned visibility=${patched.visibility}, want ${visibility}`,
      );
    }
    return { runID, shareID, sessionID, role, visibility: visibility || "private" };
  }

  async pushThoughtOTLP(
    role,
    runID,
    {
      thought,
      inputTokens = 11200,
      outputTokens = 1300,
      thinkingLevel = "high",
      model = "gemini-4-pro-high",
    },
  ) {
    const m = this.members[role];
    const nowNs = BigInt(Date.now()) * 1000000n;
    const spanId = Buffer.from(
      Array.from({ length: 8 }, () => Math.floor(Math.random() * 255)),
    ).toString("base64");
    const traceId = Buffer.from(
      Array.from({ length: 16 }, () => Math.floor(Math.random() * 255)),
    ).toString("base64");
    const payload = {
      resourceSpans: [
        {
          resource: {
            attributes: [
              { key: "step23.run_id", value: { stringValue: runID } },
            ],
          },
          scopeSpans: [
            {
              spans: [
                {
                  traceId,
                  spanId,
                  name: "gen_ai.client.hook.afterAgentThought",
                  startTimeUnixNano: nowNs.toString(),
                  endTimeUnixNano: (nowNs + 1500000000n).toString(),
                  attributes: [
                    { key: "gen_ai.client.hook.event", value: { stringValue: "afterAgentThought" } },
                    { key: "gen_ai.output.messages", value: { stringValue: thought } },
                    { key: "gen_ai.request.model", value: { stringValue: model } },
                    { key: "gen_ai.request.thinking_level", value: { stringValue: thinkingLevel } },
                    { key: "gen_ai.usage.input_tokens", value: { intValue: String(inputTokens) } },
                    { key: "gen_ai.usage.output_tokens", value: { intValue: String(outputTokens) } },
                  ],
                },
              ],
            },
          ],
        },
      ],
    };
    const res = await apiReq(this.apiUrl, "POST", "/v1/traces", {
      bearer: m.write_key,
      contentType: "application/json",
      body: payload,
    });
    assert(res.status === 200, `POST /v1/traces (${runID}) = ${res.status}: ${res.text}`);
  }

  async pushAskUserQuestionOTLP(role, runID, questionText) {
    const m = this.members[role];
    const nowNs = BigInt(Date.now()) * 1000000n;
    const spanId = Buffer.from(Array.from({ length: 8 }, () => Math.floor(Math.random() * 255))).toString("base64");
    const traceId = Buffer.from(Array.from({ length: 16 }, () => Math.floor(Math.random() * 255))).toString("base64");
    const argsJSON = JSON.stringify({
      questions: [
        {
          header: "Deployment",
          multiSelect: false,
          options: [
            { label: "Canary (Recommended)", description: "Roll out gradually" },
            { label: "Immediate", description: "Promote 100%" },
          ],
          question: questionText,
        },
      ],
    });
    const payload = {
      resourceSpans: [
        {
          resource: { attributes: [{ key: "step23.run_id", value: { stringValue: runID } }] },
          scopeSpans: [
            {
              spans: [
                {
                  traceId,
                  spanId,
                  name: "gen_ai.client.hook.PreToolUse",
                  startTimeUnixNano: nowNs.toString(),
                  endTimeUnixNano: (nowNs + 50000000n).toString(),
                  attributes: [
                    { key: "gen_ai.client.hook.event", value: { stringValue: "PreToolUse" } },
                    { key: "gen_ai.client.name", value: { stringValue: "claude-code" } },
                    { key: "gen_ai.tool.name", value: { stringValue: "AskUserQuestion" } },
                    { key: "gen_ai.tool.call.arguments", value: { stringValue: argsJSON } },
                  ],
                },
              ],
            },
          ],
        },
      ],
    };
    const res = await apiReq(this.apiUrl, "POST", "/v1/traces", {
      bearer: m.write_key,
      contentType: "application/json",
      body: payload,
    });
    assert(res.status === 200, `POST /v1/traces AskUserQuestion (${runID}) = ${res.status}: ${res.text}`);
  }

  async pushAskUserAnswerOTLP(role, runID, answerText) {
    const m = this.members[role];
    const nowNs = BigInt(Date.now()) * 1000000n;
    const spanId = Buffer.from(Array.from({ length: 8 }, () => Math.floor(Math.random() * 255))).toString("base64");
    const traceId = Buffer.from(Array.from({ length: 16 }, () => Math.floor(Math.random() * 255))).toString("base64");
    const payload = {
      resourceSpans: [
        {
          resource: { attributes: [{ key: "step23.run_id", value: { stringValue: runID } }] },
          scopeSpans: [
            {
              spans: [
                {
                  traceId,
                  spanId,
                  name: "gen_ai.client.hook.PostToolUse",
                  startTimeUnixNano: nowNs.toString(),
                  endTimeUnixNano: (nowNs + 50000000n).toString(),
                  attributes: [
                    { key: "gen_ai.client.hook.event", value: { stringValue: "PostToolUse" } },
                    { key: "gen_ai.client.name", value: { stringValue: "claude-code" } },
                    { key: "gen_ai.tool.name", value: { stringValue: "AskUserQuestion" } },
                    { key: "gen_ai.tool.call.result", value: { stringValue: answerText } },
                  ],
                },
              ],
            },
          ],
        },
      ],
    };
    const res = await apiReq(this.apiUrl, "POST", "/v1/traces", {
      bearer: m.write_key,
      contentType: "application/json",
      body: payload,
    });
    assert(res.status === 200, `POST /v1/traces AskUserQuestion answer (${runID}) = ${res.status}: ${res.text}`);
  }

  async uploadImageArtifact(role, runID, { name, rgb = [28, 86, 178] }) {
    const m = this.members[role];
    const png = makeTestPNG(240, 140, rgb[0], rgb[1], rgb[2]);
    const res = await apiReq(this.apiUrl, "POST", `/runs/${runID}/artifacts`, {
      bearer: m.write_key,
      contentType: "application/json",
      body: {
        name,
        kind: "image",
        ts: new Date().toISOString(),
        png: png.toString("base64"),
      },
    });
    assert(res.status === 200, `POST /runs/${runID}/artifacts (${name}) = ${res.status}: ${res.text}`);
    return res.json();
  }

  async finalizeRun(role, runID) {
    const m = this.members[role];
    const res = await apiReq(this.apiUrl, "POST", `/runs/${runID}/finalize`, {
      bearer: m.write_key,
      contentType: "application/json",
      body: { outcome: "completed" },
    });
    assert(res.status === 200, `POST /runs/${runID}/finalize = ${res.status}: ${res.text}`);
    for (const rec of this.createdRuns) {
      if (rec.runID === runID) rec.finalized = true;
    }
  }

  async setServerNotifications(role, { notifySquads, notifyTeams }) {
    const m = this.members[role];
    assert(m && m.session_cookie, `session_cookie missing for ${role}`);
    const cookie = `step23_session=${m.session_cookie}`;
    const pageRes = await apiReq(this.apiUrl, "GET", "/app/settings", { cookie });
    assert(pageRes.status === 200, `GET /app/settings (${role}) = ${pageRes.status}`);
    const csrfMatch =
      pageRes.text.match(/id="live-notif-csrf"[^>]*value="([^"]+)"/) ||
      pageRes.text.match(/value="([^"]+)"[^>]*id="live-notif-csrf"/) ||
      pageRes.text.match(/name="csrf"\s+value="([^"]+)"/);
    assert(csrfMatch && csrfMatch[1], `could not extract CSRF token from /app/settings for ${role}`);
    const csrf = csrfMatch[1];

    const saveRes = await apiReq(this.apiUrl, "POST", "/app/settings", {
      cookie,
      contentType: "application/json",
      body: {
        action: "notifications",
        csrf,
        notify_squads: !!notifySquads,
        notify_teams: !!notifyTeams,
      },
    });
    assert(saveRes.status === 200, `POST /app/settings notifications (${role}) = ${saveRes.status}: ${saveRes.text}`);
    this.modifiedServerPrefs.add(role);
    return saveRes.json();
  }

  async cleanup() {
    await Promise.all(
      Array.from(this.modifiedServerPrefs).map((role) =>
        this.setServerNotifications(role, { notifySquads: true, notifyTeams: true }).catch(() => {}),
      ),
    );
    await Promise.all(
      this.createdRuns.map(async (rec) => {
        const m = this.members[rec.role];
        if (!rec.finalized) {
          await apiReq(this.apiUrl, "POST", `/runs/${rec.runID}/finalize`, {
            bearer: m.write_key,
            contentType: "application/json",
            body: { outcome: "completed" },
          }).catch(() => {});
        }
        if (this.deleteAfter) {
          await apiReq(this.apiUrl, "DELETE", `/runs/${rec.runID}`, {
            bearer: m.rw_key || m.rw_ui_key,
          }).catch(() => {});
        }
      }),
    );
  }
}

class OverlayInstance {
  constructor(role, member, { apiUrl, electronBin, desktopDir, display, workBase }) {
    this.role = role;
    this.member = member;
    this.apiUrl = apiUrl;
    this.electronBin = electronBin;
    this.desktopDir = desktopDir;
    this.display = display;
    this.dir = path.join(workBase, `inst-${role}`);
    this.userDataDir = path.join(this.dir, "userData");
    this.homeDir = path.join(this.dir, "home");
    this.tokenFile = path.join(this.dir, "token");
    this.logPath = path.join(this.dir, "electron.log");
    this.proc = null;
    this.logFd = null;
    this.cdpPort = 0;
    this.browser = null;
    this.page = null;
    this.settingsPage = null;
  }

  async start() {
    fs.mkdirSync(this.userDataDir, { recursive: true, mode: 0o700 });
    fs.mkdirSync(this.homeDir, { recursive: true, mode: 0o700 });
    fs.writeFileSync(this.tokenFile, `${this.member.read_key}\n`, { mode: 0o600 });
    this.logFd = fs.openSync(this.logPath, "w");
    this.cdpPort = await getFreePort();

    const env = {
      ...process.env,
      DISPLAY: this.display,
      HOME: this.homeDir,
      NO_AT_BRIDGE: "1",
      STEP23_DISABLE_RECONCILER: "1",
    };
    delete env.ELECTRON_RUN_AS_NODE;

    this.proc = spawn(
      "dbus-run-session",
      [
        "--",
        this.electronBin,
        this.desktopDir,
        "--no-sandbox",
        "--disable-gpu",
        "--disable-dev-shm-usage",
        `--user-data-dir=${this.userDataDir}`,
        `--api=${this.apiUrl}`,
        `--app-url=${this.apiUrl}`,
        `--token-file=${this.tokenFile}`,
        "--remote-debugging-address=127.0.0.1",
        `--remote-debugging-port=${this.cdpPort}`,
      ],
      {
        cwd: this.desktopDir,
        detached: true,
        env,
        stdio: ["ignore", this.logFd, this.logFd],
      },
    );

    await waitFor(
      `[${this.role}] Electron index.html on CDP :${this.cdpPort}`,
      async () => {
        try {
          const r = await fetch(`http://127.0.0.1:${this.cdpPort}/json/list`);
          if (!r.ok) return false;
          const list = await r.json();
          return list.some((t) => typeof t.url === "string" && t.url.endsWith("/index.html"));
        } catch {
          return false;
        }
      },
      25000,
    );

    this.browser = await chromium.connectOverCDP(`http://127.0.0.1:${this.cdpPort}`);
    this.page = await waitFor(
      `[${this.role}] Playwright index.html page`,
      () =>
        this.browser
          .contexts()
          .flatMap((c) => c.pages())
          .find((p) => p.url().endsWith("/index.html")),
      15000,
    );

    // Wait for bridge + renderer + live SSE connection to dev.23step.com.
    await waitFor(
      `[${this.role}] Electron overlay live SSE connection`,
      async () => {
        const snap = await this.page.evaluate(async () => {
          if (!window.__desktopOverlay || !window.step23Desktop) return null;
          const s = await window.step23Desktop.getSettings();
          const banner = document.querySelector("[data-status-banner]");
          return {
            state: s?.state || "",
            detail: s?.detail || "",
            bannerHidden: banner ? banner.hidden : false,
          };
        });
        return snap && snap.state === "live" && snap.bannerHidden ? snap : false;
      },
      25000,
    );
  }

  async state() {
    return this.page.evaluate(() => {
      const railIDs = Array.from(document.querySelectorAll("[data-rail-dots] [data-run-id]")).map((el) => ({
        runID: el.getAttribute("data-run-id"),
        classes: el.querySelector(".agent-dot")?.className || "",
        color: el.querySelector(".agent-dot")?.style.getPropertyValue("--dot-color") || "",
      }));
      const runningRows = Array.from(document.querySelectorAll("[data-running-list] [data-agent-row]")).map((el) => ({
        runID: el.getAttribute("data-agent-row"),
        scope: el.querySelector(".agent-scope-pill")?.getAttribute("data-scope") || "",
        text: el.textContent || "",
      }));
      const doneCards = Array.from(document.querySelectorAll("[data-done-list] [data-session-card]")).map((el) => ({
        sessionKey: el.getAttribute("data-session-card"),
        classes: el.className || "",
        text: el.textContent || "",
      }));
      const doneRows = Array.from(document.querySelectorAll("[data-done-list] [data-agent-row]")).map((el) => ({
        runID: el.getAttribute("data-agent-row"),
        scope: el.querySelector(".agent-scope-pill")?.getAttribute("data-scope") || "",
        text: el.textContent || "",
      }));
      const shotPop = document.querySelector("[data-shot-pop]");
      const shotImg = document.querySelector("[data-shot-img]");
      const shotThumbWrap = document.querySelector("[data-shot-thumb-wrap]");
      const dotPop = document.querySelector("[data-dot-popover]");
      const mutedTab = document.querySelector('[data-dock-tab="muted"]');
      return {
        innerWidth: window.innerWidth,
        expanded: document.querySelector("[data-agent-dock]")?.getAttribute("data-expanded") === "true",
        activeTab: window.__desktopOverlay?.getTab() || "",
        notifPreset: window.__desktopOverlay?.getNotifPreset?.() || "",
        prefs: window.__desktopOverlay?.getPrefs() || {},
        liveCount: Number(document.querySelector("[data-tab-live-count]")?.textContent || 0),
        bgCount: Number(document.querySelector("[data-tab-bg-count]")?.textContent || 0),
        mutedCount: Number(document.querySelector("[data-tab-muted-count]")?.textContent || 0),
        mutedTabHidden: mutedTab ? mutedTab.hidden : true,
        railIDs,
        runningRows,
        doneCards,
        doneRows,
        shotPop: {
          hidden: shotPop ? shotPop.hidden : true,
          kind: shotPop?.getAttribute("data-flash-kind") || "",
          title: document.querySelector("[data-shot-title]")?.textContent || "",
          caption: document.querySelector("[data-shot-caption]")?.textContent || "",
          linkText: document.querySelector("[data-shot-link]")?.textContent || "",
          tokens: document.querySelector("[data-shot-tokens]")?.textContent || "",
          thumbHidden: shotThumbWrap ? shotThumbWrap.hidden : true,
          imgSrc: shotImg?.getAttribute("src") || "",
          imgComplete: !!shotImg?.complete,
          imgNaturalWidth: shotImg?.naturalWidth || 0,
        },
        dotPop: {
          hidden: dotPop ? dotPop.hidden : true,
          title: document.querySelector("[data-pop-title]")?.textContent || "",
          stage: document.querySelector("[data-pop-stage]")?.textContent || "",
          thinking: document.querySelector("[data-pop-thinking]")?.textContent || "",
          tokens: document.querySelector("[data-pop-tokens]")?.textContent || "",
        },
      };
    });
  }

  async setExpanded(on) {
    const cur = await this.state();
    if (cur.expanded !== !!on) {
      if (on) {
        await this.page.locator("[data-dock-toggle]").click();
      } else {
        await this.page.locator("[data-dock-collapse]").click();
      }
    }
    await waitFor(`[${this.role}] expanded=${!!on}`, async () => (await this.state()).expanded === !!on, 8000);
  }

  async clickTab(tab) {
    await this.setExpanded(true);
    await this.page.locator(`[data-dock-tab="${tab}"]`).click();
    await waitFor(`[${this.role}] activeTab=${tab}`, async () => (await this.state()).activeTab === tab, 8000);
  }

  async dismissShotPop() {
    const st = await this.state();
    if (!st.shotPop.hidden) {
      await this.page.locator("[data-shot-close]").click({ timeout: 2000 }).catch(() => {});
      await waitFor(`[${this.role}] shotPop hidden`, async () => (await this.state()).shotPop.hidden, 6000);
    }
  }

  async openSettingsWindow() {
    if (!this.settingsPage || this.settingsPage.isClosed()) {
      await this.setExpanded(true);
      await this.page.locator("[data-open-settings]").click();
      this.settingsPage = await waitFor(
        `[${this.role}] Electron settings.html window`,
        () =>
          this.browser
            .contexts()
            .flatMap((c) => c.pages())
            .find((p) => p.url().endsWith("/settings.html")),
        15000,
      );
      await waitFor(
        `[${this.role}] settings.html connected live`,
        async () => {
          const info = await this.settingsPage.evaluate(() => {
            const pill = document.getElementById("conn-pill");
            const sq = document.getElementById("pref-notify-squads");
            const tm = document.getElementById("pref-notify-teams");
            return {
              state: pill?.getAttribute("data-state") || "",
              hasSq: !!sq,
              hasTm: !!tm,
            };
          });
          return info.state === "live" && info.hasSq && info.hasTm;
        },
        15000,
      );
    }
    return this.settingsPage;
  }

  async setSettingsToggle(inputId, wantChecked) {
    const sp = await this.openSettingsWindow();
    const panelName = await sp.evaluate((id) => {
      const el = document.getElementById(id);
      const panel = el?.closest?.("[data-settings-panel]");
      return panel && panel.hidden ? panel.getAttribute("data-settings-panel") : "";
    }, inputId);
    if (panelName) {
      await sp.locator(`[data-settings-tab="${panelName}"]`).click();
    }
    const cur = await sp.locator(`#${inputId}`).isChecked();
    if (cur !== wantChecked) {
      await sp.locator(`label.switch:has(#${inputId})`).click();
    }
    await waitFor(
      `[${this.role}] settings #${inputId}=${wantChecked}`,
      async () => (await sp.locator(`#${inputId}`).isChecked()) === wantChecked,
      8000,
    );
  }

  readDiskConfig() {
    const cfgPath = path.join(this.userDataDir, "config.json");
    if (!fs.existsSync(cfgPath)) return null;
    return JSON.parse(fs.readFileSync(cfgPath, "utf8"));
  }

  readLogTail(lines = 40) {
    try {
      return fs.readFileSync(this.logPath, "utf8").split("\n").slice(-lines).join("\n");
    } catch {
      return "";
    }
  }

  async stop() {
    if (this.browser) {
      await this.browser.close().catch(() => {});
      this.browser = null;
    }
    killTree(this.proc, "SIGTERM");
    await sleep(400);
    killTree(this.proc, "SIGKILL");
    if (this.logFd !== null) {
      try {
        fs.closeSync(this.logFd);
      } catch {}
      this.logFd = null;
    }
  }
}

async function main() {
  const opts = parseArgs(process.argv);
  const prov = JSON.parse(fs.readFileSync(opts.provisionFile, "utf8"));
  const members = prov.members || {};
  for (const role of ["owner", "squadmate", "teammate", "orgonly"]) {
    assert(
      members[role] && members[role].read_key && members[role].write_key && (members[role].rw_key || members[role].rw_ui_key),
      `provision file missing complete keys for role=${role}`,
    );
  }

  const vncOpts = parseVncOptions();
  const workBase = fs.mkdtempSync(path.join(os.tmpdir(), "step23-lw-e2e-"));
  const display = pickFreeDisplay();
  const infraProcs = [];
  const instances = {};
  const api = new DevAPI(opts.apiUrl, members, opts.deleteAfter);
  let testFailed = false;
  const report = {
    org_id: prov.org_id,
    org_name: prov.org_name,
    api_url: opts.apiUrl,
    electron_bin: opts.electronBin,
    members: Object.fromEntries(Object.entries(members).map(([k, v]) => [k, v.email])),
    phases: [],
  };

  try {
    // 1. Start Xvfb + Openbox virtual X11 GUI desktop (wider screen when VNC is enabled so all 4 overlays can tile side-by-side).
    const screenSpec = vncOpts.enabled ? "1680x900x24" : "1440x900x24";
    const xvfb = spawn("Xvfb", [display, "-screen", "0", screenSpec, "-ac"], {
      detached: true,
      stdio: "ignore",
    });
    infraProcs.push(xvfb);
    const xNum = display.slice(1);
    await waitFor(`Xvfb socket ${display}`, () => fs.existsSync(`/tmp/.X11-unix/X${xNum}`), 10000);

    const openbox = spawn("openbox", [], {
      detached: true,
      env: { ...process.env, DISPLAY: display, NO_AT_BRIDGE: "1" },
      stdio: "ignore",
    });
    infraProcs.push(openbox);
    await sleep(300);

    const x11vnc = await startVncServer(display, vncOpts);
    if (x11vnc) infraProcs.push(x11vnc);

    // 2. Launch 4 concurrent real Electron 23step Overlay GUI instances (one per org member).
    for (const role of ["owner", "squadmate", "teammate", "orgonly"]) {
      const inst = new OverlayInstance(role, members[role], {
        apiUrl: opts.apiUrl,
        electronBin: opts.electronBin,
        desktopDir: opts.desktopDir,
        display,
        workBase,
      });
      instances[role] = inst;
    }
    await Promise.all(Object.values(instances).map((inst) => inst.start()));

    // Verify Linux dynamic window geometry resizing on collapsed rail -> expanded drawer -> collapsed rail.
    const collapsedW = (await instances.squadmate.state()).innerWidth;
    assert(collapsedW > 0 && collapsedW <= 120, `expected collapsed Linux rail width <= 120px, got ${collapsedW}`);
    await instances.squadmate.setExpanded(true);
    await waitFor(
      "squadmate expanded Linux window width >= 350px",
      async () => (await instances.squadmate.state()).innerWidth >= 350,
      8000,
    );
    await instances.squadmate.setExpanded(false);
    report.phases.push("1_boot_4_electron_instances_and_linux_geometry");

    // 3. Phase 2: Owner starts private, squad, team, org, and public runs concurrently.
    const [ownerPrivate, ownerSquad, ownerTeam, ownerOrg, ownerPublic] = await Promise.all([
      api.createSharedRun("owner", {
        name: "Owner Private Run",
        prompt: "Private diagnostics visible only to owner",
        visibility: "private",
      }),
      api.createSharedRun("owner", {
        name: "Owner Checkout Squad Run",
        prompt: "Checkout cart latency audit for squad",
        visibility: "squad",
        discoverability: "squad",
      }),
      api.createSharedRun("owner", {
        name: "Owner Core Team Run",
        prompt: "Core API migration plan for team",
        visibility: "team",
        discoverability: "team",
      }),
      api.createSharedRun("owner", {
        name: "Owner Org Run",
        prompt: "Org-wide release checklist (excluded from others' live widget)",
        visibility: "org",
        discoverability: "org",
      }),
      api.createSharedRun("owner", {
        name: "Owner Public Run",
        prompt: "Public showcase step (excluded from others' live widget)",
        visibility: "public",
        discoverability: "org",
      }),
    ]);

    // Push OTLP thought + tokens on both runs, wait for all member rails to settle, then upload screenshots and assert immediate popups.
    await Promise.all([
      api.pushThoughtOTLP("owner", ownerSquad.runID, {
        thought: "Inspecting Checkout squad cart state and latency metrics",
        inputTokens: 11200,
        outputTokens: 1300,
        thinkingLevel: "high",
      }),
      api.pushThoughtOTLP("owner", ownerTeam.runID, {
        thought: "Reviewing Core Engineering team database schema diff",
        inputTokens: 7800,
        outputTokens: 600,
        thinkingLevel: "high",
      }),
    ]);

    // Verify visibility matrix across owner, squadmate, and teammate rails in parallel.
    await Promise.all([
      waitFor(
        "owner rail shows all 5 own runs",
        async () => {
          const ids = new Set((await instances.owner.state()).railIDs.map((d) => d.runID));
          return (
            ids.has(ownerPrivate.runID) &&
            ids.has(ownerSquad.runID) &&
            ids.has(ownerTeam.runID) &&
            ids.has(ownerOrg.runID) &&
            ids.has(ownerPublic.runID)
          );
        },
        20000,
      ),
      waitFor(
        "squadmate rail shows ownerSquad and ownerTeam only",
        async () => {
          const ids = new Set((await instances.squadmate.state()).railIDs.map((d) => d.runID));
          return (
            ids.has(ownerSquad.runID) &&
            ids.has(ownerTeam.runID) &&
            !ids.has(ownerPrivate.runID) &&
            !ids.has(ownerOrg.runID) &&
            !ids.has(ownerPublic.runID)
          );
        },
        20000,
      ),
      waitFor(
        "teammate rail shows ownerTeam only",
        async () => {
          const ids = new Set((await instances.teammate.state()).railIDs.map((d) => d.runID));
          return (
            ids.has(ownerTeam.runID) &&
            !ids.has(ownerSquad.runID) &&
            !ids.has(ownerPrivate.runID) &&
            !ids.has(ownerOrg.runID) &&
            !ids.has(ownerPublic.runID)
          );
        },
        20000,
      ),
    ]);

    // Dismiss any initial start-flash popups before testing real authenticated screenshot popups.
    await Promise.all([
      instances.squadmate.dismissShotPop(),
      instances.teammate.dismissShotPop(),
    ]);

    // Upload squad screenshot and immediately verify squadmate loads the authenticated step23-img:// card.
    await api.uploadImageArtifact("owner", ownerSquad.runID, {
      name: "checkout-squad-shot.png",
      rgb: [24, 118, 210],
    });
    await waitFor(
      "squadmate pops open authenticated step23-img:// screenshot for ownerSquad",
      async () => {
        const st = await instances.squadmate.state();
        return (
          !st.shotPop.hidden &&
          st.shotPop.kind === "shot" &&
          !st.shotPop.thumbHidden &&
          st.shotPop.title.includes("Owner Checkout Squad Run") &&
          st.shotPop.imgSrc.startsWith("step23-img://") &&
          st.shotPop.imgComplete &&
          st.shotPop.imgNaturalWidth > 0
        );
      },
      15000,
    );

    // Upload team screenshot and immediately verify teammate loads the authenticated step23-img:// card.
    await api.uploadImageArtifact("owner", ownerTeam.runID, {
      name: "core-team-shot.png",
      rgb: [16, 152, 110],
    });
    await waitFor(
      "teammate pops open authenticated step23-img:// screenshot for ownerTeam",
      async () => {
        const st = await instances.teammate.state();
        return (
          !st.shotPop.hidden &&
          st.shotPop.kind === "shot" &&
          !st.shotPop.thumbHidden &&
          st.shotPop.title.includes("Owner Core Team Run") &&
          st.shotPop.imgSrc.startsWith("step23-img://") &&
          st.shotPop.imgComplete &&
          st.shotPop.imgNaturalWidth > 0
        );
      },
      15000,
    );

    // Verify squadmate dot hover popover renders thinking level & tokens for ownerSquad.
    await instances.squadmate.page.evaluate((rid) => window.__desktopOverlay.hoverDot(rid), ownerSquad.runID);
    await waitFor(
      "squadmate dot popover renders High thinking & 12.5k tokens",
      async () => {
        const st = await instances.squadmate.state();
        return (
          !st.dotPop.hidden &&
          st.dotPop.thinking.includes("High") &&
          st.dotPop.tokens === "12.5k tokens"
        );
      },
      10000,
    );

    // Verify squadmate expanded Live tab shows exact scope pills (squad + team) and excludes private/org/public.
    await instances.squadmate.clickTab("live");
    const sqLive = await instances.squadmate.state();
    const sqRowMap = Object.fromEntries(sqLive.runningRows.map((r) => [r.runID, r.scope]));
    assert(sqRowMap[ownerSquad.runID] === "squad", `squadmate missing squad pill: ${JSON.stringify(sqRowMap)}`);
    assert(sqRowMap[ownerTeam.runID] === "team", `squadmate missing team pill: ${JSON.stringify(sqRowMap)}`);
    assert(!sqRowMap[ownerPrivate.runID], "squadmate leaked owner private run");
    assert(!sqRowMap[ownerOrg.runID], "squadmate leaked owner org run");
    assert(!sqRowMap[ownerPublic.runID], "squadmate leaked owner public run");

    await instances.teammate.clickTab("live");
    const tmLive = await instances.teammate.state();
    const tmRowMap = Object.fromEntries(tmLive.runningRows.map((r) => [r.runID, r.scope]));
    assert(tmRowMap[ownerTeam.runID] === "team", `teammate missing team run: ${JSON.stringify(tmRowMap)}`);
    assert(!tmRowMap[ownerSquad.runID], "non-squad teammate leaked Checkout squad run");
    assert(!tmRowMap[ownerPrivate.runID] && !tmRowMap[ownerOrg.runID] && !tmRowMap[ownerPublic.runID], "teammate leaked non-team run");

    report.phases.push("2_visibility_matrix_and_authenticated_shot_popups");

    // 4. Phase 3: Bidirectional multi-member runs (squadmate -> owner, teammate -> owner+squadmate, orgonly -> self only).
    const [squadmateSquad, teammateTeam, orgonlyPrivate] = await Promise.all([
      api.createSharedRun("squadmate", {
        name: "Squadmate Checkout Run",
        prompt: "Squadmate updating Checkout pricing rules",
        visibility: "squad",
        discoverability: "squad",
      }),
      api.createSharedRun("teammate", {
        name: "Teammate Core Engineering Run",
        prompt: "Teammate refactoring Core auth middleware",
        visibility: "team",
        discoverability: "team",
      }),
      api.createSharedRun("orgonly", {
        name: "Platform OrgOnly Private Run",
        prompt: "Platform engineer inspecting Infra alerts",
        visibility: "private",
      }),
    ]);

    await waitFor(
      "owner sees squadmateSquad and teammateTeam live",
      async () => {
        const ids = new Set((await instances.owner.state()).railIDs.map((d) => d.runID));
        return ids.has(squadmateSquad.runID) && ids.has(teammateTeam.runID) && !ids.has(orgonlyPrivate.runID);
      },
      20000,
    );
    await waitFor(
      "squadmate sees teammateTeam live",
      async () => {
        const ids = new Set((await instances.squadmate.state()).railIDs.map((d) => d.runID));
        return ids.has(teammateTeam.runID) && ids.has(squadmateSquad.runID) && !ids.has(orgonlyPrivate.runID);
      },
      20000,
    );
    await waitFor(
      "orgonly sees ONLY own orgonlyPrivate run (zero Core Engineering squad/team leakage)",
      async () => {
        const st = await instances.orgonly.state();
        const ids = new Set(st.railIDs.map((d) => d.runID));
        return (
          ids.has(orgonlyPrivate.runID) &&
          !ids.has(ownerPrivate.runID) &&
          !ids.has(ownerSquad.runID) &&
          !ids.has(ownerTeam.runID) &&
          !ids.has(ownerOrg.runID) &&
          !ids.has(ownerPublic.runID) &&
          !ids.has(squadmateSquad.runID) &&
          !ids.has(teammateTeam.runID)
        );
      },
      20000,
    );
    // Double-check teammate still does NOT see squadmateSquad (different squad within Core Engineering).
    const tmAfterBidirectional = await instances.teammate.state();
    assert(
      !tmAfterBidirectional.railIDs.some((d) => d.runID === squadmateSquad.runID),
      "teammate leaked squadmate's Checkout squad run",
    );

    report.phases.push("3_bidirectional_multi_member_isolation");

    // 5. Phase 4: Real Electron Settings Window -> Toggle Team Notifications OFF on squadmate.
    await instances.squadmate.dismissShotPop();
    const sqSettingsPage = await instances.squadmate.openSettingsWindow();
    const initialChecks = await sqSettingsPage.evaluate(() => ({
      squads: document.getElementById("pref-notify-squads")?.checked,
      teams: document.getElementById("pref-notify-teams")?.checked,
    }));
    assert(initialChecks.squads === true && initialChecks.teams === true, `expected default squad/team toggles checked, got ${JSON.stringify(initialChecks)}`);

    await instances.squadmate.setSettingsToggle("pref-notify-teams", false);

    // Verify config.json on disk persisted notifyTeams: false.
    await waitFor(
      "squadmate config.json persists notifyTeams=false",
      () => instances.squadmate.readDiskConfig()?.preferences?.notifyTeams === false,
      8000,
    );

    // Verify team runs (ownerTeam, teammateTeam) immediately leave rail & move to Muted tab,
    // while ownerSquad & own squadmateSquad STAY on rail & Live tab!
    await waitFor(
      "squadmate mutes team runs off rail into Muted tab while keeping squad runs live",
      async () => {
        const st = await instances.squadmate.state();
        const rail = new Set(st.railIDs.map((d) => d.runID));
        return (
          rail.has(ownerSquad.runID) &&
          rail.has(squadmateSquad.runID) &&
          !rail.has(ownerTeam.runID) &&
          !rail.has(teammateTeam.runID) &&
          !st.mutedTabHidden &&
          st.mutedCount >= 2
        );
      },
      12000,
    );
    await instances.squadmate.clickTab("muted");
    await waitFor(
      "squadmate Muted tab renders muted team runs",
      async () => {
        const rows = new Map((await instances.squadmate.state()).runningRows.map((r) => [r.runID, r.scope]));
        return rows.get(ownerTeam.runID) === "team" && rows.get(teammateTeam.runID) === "team" && !rows.has(ownerSquad.runID);
      },
      10000,
    );

    // Muted team run screenshot MUST NOT pop open [data-shot-pop], while unmuted squad screenshot DOES!
    await instances.squadmate.dismissShotPop();
    await api.pushThoughtOTLP("owner", ownerTeam.runID, {
      thought: "Muted team update token check",
      inputTokens: 15000,
      outputTokens: 1100,
      thinkingLevel: "high",
    });
    await api.uploadImageArtifact("owner", ownerTeam.runID, {
      name: "muted-team-shot-2.png",
      rgb: [200, 70, 50],
    });
    // Wait deterministically until the muted team row reflects the new 24.5k token total over SSE!
    await waitFor(
      "squadmate Muted tab receives muted team run SSE update (24.5k tokens)",
      async () => {
        const st = await instances.squadmate.state();
        const row = st.runningRows.find((r) => r.runID === ownerTeam.runID);
        return row && row.text.includes("24.5k tokens");
      },
      15000,
    );
    assert(
      (await instances.squadmate.state()).shotPop.hidden === true,
      "muted team run unexpectedly popped open [data-shot-pop]",
    );

    // Now upload a new screenshot on UNMUTED ownerSquad -> shotPop MUST open!
    await api.uploadImageArtifact("owner", ownerSquad.runID, {
      name: "unmuted-squad-shot-2.png",
      rgb: [40, 170, 220],
    });
    await waitFor(
      "unmuted squad screenshot pops open [data-shot-pop] on squadmate",
      async () => {
        const st = await instances.squadmate.state();
        return (
          !st.shotPop.hidden &&
          st.shotPop.kind === "shot" &&
          st.shotPop.title.includes("Owner Checkout Squad Run") &&
          st.shotPop.imgComplete &&
          st.shotPop.imgNaturalWidth > 0
        );
      },
      15000,
    );

    if (opts.screenshotDir) {
      fs.mkdirSync(opts.screenshotDir, { recursive: true });
      await instances.squadmate.page.screenshot({ path: path.join(opts.screenshotDir, "squadmate-muted-teams.png") }).catch(() => {});
      await sqSettingsPage.screenshot({ path: path.join(opts.screenshotDir, "squadmate-settings.png") }).catch(() => {});
    }

    report.phases.push("4_electron_settings_mute_teams_and_suppress_shot_popup");

    // 6. Phase 5: Toggle Squad Notifications OFF too -> ownerSquad moves to Muted, own squadmate runs STAY Live!
    await instances.squadmate.setSettingsToggle("pref-notify-squads", false);
    await waitFor(
      "squadmate mutes ownerSquad too while keeping own squadmateSquad live",
      async () => {
        const st = await instances.squadmate.state();
        const rail = new Set(st.railIDs.map((d) => d.runID));
        return (
          rail.has(squadmateSquad.runID) &&
          !rail.has(ownerSquad.runID) &&
          !rail.has(ownerTeam.runID) &&
          !rail.has(teammateTeam.runID) &&
          st.mutedCount >= 3
        );
      },
      12000,
    );
    await waitFor(
      "squadmate config.json persists notifySquads=false",
      () => instances.squadmate.readDiskConfig()?.preferences?.notifySquads === false,
      8000,
    );

    // Toggle BOTH back ON in real Settings window -> all squad + team runs return to rail & Live tab!
    await instances.squadmate.setSettingsToggle("pref-notify-teams", true);
    await instances.squadmate.setSettingsToggle("pref-notify-squads", true);
    await waitFor(
      "squadmate unmutes both squad and team runs back to rail and hides Muted tab",
      async () => {
        const st = await instances.squadmate.state();
        const rail = new Set(st.railIDs.map((d) => d.runID));
        return (
          rail.has(ownerSquad.runID) &&
          rail.has(ownerTeam.runID) &&
          rail.has(teammateTeam.runID) &&
          rail.has(squadmateSquad.runID) &&
          st.mutedCount === 0 &&
          st.mutedTabHidden
        );
      },
      12000,
    );

    report.phases.push("5_electron_settings_mute_squads_self_unmuted_and_restore");

    // 7. Phase 6: Server-side /app/settings notification toggle propagates live over SSE into Electron GUI!
    await api.setServerNotifications("squadmate", { notifySquads: false, notifyTeams: true });
    await waitFor(
      "server-side notify_squads=false mutes ownerSquad in squadmate Electron GUI via SSE",
      async () => {
        const st = await instances.squadmate.state();
        const rail = new Set(st.railIDs.map((d) => d.runID));
        return (
          !rail.has(ownerSquad.runID) &&
          rail.has(ownerTeam.runID) &&
          rail.has(teammateTeam.runID) &&
          rail.has(squadmateSquad.runID) &&
          !st.mutedTabHidden &&
          st.mutedCount >= 1
        );
      },
      20000,
    );

    await api.setServerNotifications("squadmate", { notifySquads: true, notifyTeams: true });
    await waitFor(
      "server-side notify_squads=true restores ownerSquad onto squadmate rail via SSE",
      async () => {
        const st = await instances.squadmate.state();
        const rail = new Set(st.railIDs.map((d) => d.runID));
        return rail.has(ownerSquad.runID) && rail.has(ownerTeam.runID) && st.mutedCount === 0 && st.mutedTabHidden;
      },
      20000,
    );

    report.phases.push("6_server_settings_sse_sync_to_electron_gui");

    // 8. Phase 7: Owner self-run unmuted invariant even when owner turns OFF both Squad & Team notifications.
    await instances.owner.setSettingsToggle("pref-notify-squads", false);
    await instances.owner.setSettingsToggle("pref-notify-teams", false);
    await waitFor(
      "owner keeps all 5 own runs unmuted while muting squadmateSquad and teammateTeam",
      async () => {
        const st = await instances.owner.state();
        const rail = new Set(st.railIDs.map((d) => d.runID));
        return (
          rail.has(ownerPrivate.runID) &&
          rail.has(ownerSquad.runID) &&
          rail.has(ownerTeam.runID) &&
          rail.has(ownerOrg.runID) &&
          rail.has(ownerPublic.runID) &&
          !rail.has(squadmateSquad.runID) &&
          !rail.has(teammateTeam.runID) &&
          st.mutedCount >= 2
        );
      },
      12000,
    );

    report.phases.push("7_owner_self_runs_always_unmuted");

    // 9. Phase 8: Finalize ownerSquad & ownerTeam -> real-time run_completed moves them to Completed without opening a done pop-up by default!
    await Promise.all([
      instances.squadmate.dismissShotPop(),
      instances.teammate.dismissShotPop(),
    ]);
    await instances.squadmate.clickTab("live");
    await instances.teammate.clickTab("live");
    await Promise.all([
      api.finalizeRun("owner", ownerSquad.runID),
      api.finalizeRun("owner", ownerTeam.runID),
    ]);

    await waitFor(
      "squadmate Live tab shows ownerSquad and ownerTeam in Completed section",
      async () => {
        const st = await instances.squadmate.state();
        const doneKeys = new Set(st.doneCards.map((c) => c.sessionKey));
        return doneKeys.has(ownerSquad.sessionID) && doneKeys.has(ownerTeam.sessionID);
      },
      20000,
    );
    await waitFor(
      "teammate Live tab shows ownerTeam in Completed section (and not ownerSquad)",
      async () => {
        const st = await instances.teammate.state();
        const doneKeys = new Set(st.doneCards.map((c) => c.sessionKey));
        return doneKeys.has(ownerTeam.sessionID) && !doneKeys.has(ownerSquad.sessionID);
      },
      20000,
    );
    assert(
      (await instances.squadmate.state()).shotPop.hidden === true &&
        (await instances.teammate.state()).shotPop.hidden === true,
      "completion pop-ups must stay off by default when runs finalize",
    );

    report.phases.push("8_live_completion_transition_across_members");

    // 10. Phase 9: Inline Notification Bell Drawer -> "Questions & Screenshots" preset + uncheck Screenshots + live AskUserQuestion popup & resume clear!
    await instances.squadmate.dismissShotPop();
    await instances.squadmate.setExpanded(true);
    await instances.squadmate.page.locator("[data-notif-toggle]").click();
    await waitFor(
      "squadmate inline notification drawer opens",
      async () =>
        instances.squadmate.page.evaluate(() => {
          const el = document.querySelector("[data-notif-drawer]");
          return !!el && !el.hidden;
        }),
      8000,
    );
    await instances.squadmate.page.locator('[data-notif-drawer] [data-notif-preset="question_shot"]').click();
    await waitFor(
      "squadmate selects Questions & Screenshots preset and persists to config.json",
      async () => {
        const st = await instances.squadmate.state();
        const disk = instances.squadmate.readDiskConfig()?.preferences || {};
        return (
          st.notifPreset === "question_shot" &&
          disk.questionPopupsEnabled === true &&
          disk.screenshotPopupsEnabled === true &&
          disk.startPopupsEnabled === false &&
          disk.donePopupsEnabled === false
        );
      },
      10000,
    );
    await instances.squadmate.page.locator('[data-notif-drawer] [data-notif-stage="shot"]').uncheck();
    await waitFor(
      "squadmate disables Screenshots stage to verify screenshot suppression",
      async () => {
        const st = await instances.squadmate.state();
        const disk = instances.squadmate.readDiskConfig()?.preferences || {};
        return (
          st.notifPreset === "custom" &&
          disk.questionPopupsEnabled === true &&
          disk.screenshotPopupsEnabled === false &&
          disk.startPopupsEnabled === false &&
          disk.donePopupsEnabled === false
        );
      },
      10000,
    );

    const ownerQuestionRun = await api.createSharedRun("owner", {
      name: "Owner Rollout Question Run",
      prompt: "Prepare production rollout and confirm strategy",
      visibility: "squad",
      discoverability: "squad",
    });
    await waitFor(
      "squadmate rail receives ownerQuestionRun without opening start popup",
      async () => {
        const st = await instances.squadmate.state();
        return st.railIDs.some((d) => d.runID === ownerQuestionRun.runID);
      },
      20000,
    );
    assert(
      (await instances.squadmate.state()).shotPop.hidden === true,
      "Questions-only preset must suppress run_started popup in Electron GUI",
    );

    // Push a screenshot while in Questions-only mode -> MUST arrive on squadmate row without opening [data-shot-pop].
    await api.uploadImageArtifact("owner", ownerQuestionRun.runID, {
      name: "suppressed-in-question-mode.png",
      rgb: [90, 60, 190],
    });
    await waitFor(
      "squadmate receives suppressed-in-question-mode.png artifact update on ownerQuestionRun",
      async () => {
        const st = await instances.squadmate.state();
        const row = st.runningRows.find((r) => r.runID === ownerQuestionRun.runID);
        return row && row.text.includes("suppressed-in-question-mode.png");
      },
      15000,
    );
    assert(
      (await instances.squadmate.state()).shotPop.hidden === true,
      "Questions-only preset must suppress screenshot popup in Electron GUI",
    );

    // Push thought + token usage after the screenshot SSE has settled -> verify live token update & popup stays hidden.
    await api.pushThoughtOTLP("owner", ownerQuestionRun.runID, {
      thought: "Preparing rollout question",
      inputTokens: 4100,
      outputTokens: 400,
    });
    await waitFor(
      "squadmate receives 4.5k token update on ownerQuestionRun",
      async () => {
        const st = await instances.squadmate.state();
        const row = st.runningRows.find((r) => r.runID === ownerQuestionRun.runID);
        return row && row.text.includes("4.5k tokens");
      },
      15000,
    );
    assert(
      (await instances.squadmate.state()).shotPop.hidden === true,
      "Questions-only preset must suppress thought/screenshot popups in Electron GUI",
    );

    // Emit AskUserQuestion PreToolUse -> MUST flash red is-flash-red + is-waiting and open question popup with Answer CTA!
    await api.pushAskUserQuestionOTLP("owner", ownerQuestionRun.runID, "Should we run a canary rollout or promote 100%?");
    await waitFor(
      "squadmate pops open red question alert for waiting_for_user run",
      async () => {
        const st = await instances.squadmate.state();
        const dot = st.railIDs.find((d) => d.runID === ownerQuestionRun.runID);
        return (
          !!dot &&
          dot.classes.includes("is-waiting") &&
          dot.classes.includes("is-flash-red") &&
          !st.shotPop.hidden &&
          st.shotPop.kind === "question" &&
          st.shotPop.linkText.startsWith("Answer") &&
          st.shotPop.thumbHidden === true
        );
      },
      20000,
    );

    // Answer AskUserQuestion via PostToolUse -> waiting_for_user + red flash clear and question popup closes immediately!
    await api.pushAskUserAnswerOTLP("owner", ownerQuestionRun.runID, "User selected Canary (Recommended)");
    await waitFor(
      "squadmate clears waiting_for_user dot, red flash, and hides question popup after answer",
      async () => {
        const st = await instances.squadmate.state();
        const dot = st.railIDs.find((d) => d.runID === ownerQuestionRun.runID);
        return !!dot && !dot.classes.includes("is-waiting") && !dot.classes.includes("is-flash-red") && st.shotPop.hidden === true;
      },
      20000,
    );

    // Restore preset to "all" via inline drawer.
    await instances.squadmate.page.locator('[data-notif-drawer] [data-notif-preset="all"]').click();
    await waitFor(
      "squadmate restores All events preset",
      async () => {
        const st = await instances.squadmate.state();
        return st.notifPreset === "all" && instances.squadmate.readDiskConfig()?.preferences?.startPopupsEnabled === true;
      },
      10000,
    );
    report.phases.push("9_waiting_for_user_question_and_inline_notif_presets");

    // 11. Phase 10: Background subagent run routes to Background tab (off foreground Live rail) with org isolation!
    const ownerBgSubagent = await api.createSharedRun("owner", {
      name: "Owner QA Browser Subagent",
      prompt: "Verify checkout edge cases in background subagent",
      visibility: "private",
      isBackground: true,
      backgroundKind: "subagent",
      previousStep: ownerQuestionRun.runID,
    });
    await waitFor(
      "owner Background tab count increments while foreground rail excludes background subagent",
      async () => {
        const st = await instances.owner.state();
        const rail = new Set(st.railIDs.map((d) => d.runID));
        return st.bgCount >= 1 && !rail.has(ownerBgSubagent.runID);
      },
      20000,
    );
    await instances.owner.clickTab("background");
    await waitFor(
      "owner Background tab renders ownerBgSubagent row",
      async () => {
        const st = await instances.owner.state();
        return st.runningRows.some((r) => r.runID === ownerBgSubagent.runID);
      },
      12000,
    );
    const orgOnlyBgState = await instances.orgonly.state();
    assert(
      orgOnlyBgState.bgCount === 0 && !orgOnlyBgState.railIDs.some((d) => d.runID === ownerBgSubagent.runID),
      "orgonly leaked owner's private background subagent run",
    );
    report.phases.push("10_background_subagent_tab_isolation");

    // 12. Phase 11: Real per-harness prompt hooks -> real Electron Live Widget GUI latency check.
    // Verifies that Claude Code, OpenAI Codex, Cursor (live async FIFO queue), Gemini CLI,
    // Antigravity (Turn 1 & Turn 2), and Cline each surface a live foreground run with the real
    // prompt title quickly after submitting a prompt (before any Stop hook fires), while keeping
    // run-started pop-ups suppressed under the default preferences.
    const repoRoot = path.resolve(opts.desktopDir, "..");
    const agentsHook = path.join(repoRoot, ".agents", "hooks", "step23_otel.py");
    const cursorHook = path.join(repoRoot, ".cursor", "hooks", "step23_otel.py");
    const grokbotHook = path.join(repoRoot, "integrations", "grokbot", "23step-grokbot-turn");
    assert(fs.existsSync(agentsHook), `missing repo hook script at ${agentsHook}`);
    assert(fs.existsSync(cursorHook), `missing cursor hook script at ${cursorHook}`);
    assert(fs.existsSync(grokbotHook), `missing grokbot adapter at ${grokbotHook}`);

    const hookHome = path.join(workBase, "hook-home");
    const hookStateRoot = path.join(workBase, "hook-state");
    const hookRepoDir = path.join(workBase, "hook-repo");
    fs.mkdirSync(path.join(hookHome, ".config"), { recursive: true, mode: 0o700 });
    fs.mkdirSync(hookStateRoot, { recursive: true, mode: 0o700 });
    fs.mkdirSync(hookRepoDir, { recursive: true, mode: 0o755 });
    fs.writeFileSync(path.join(hookHome, ".config", "23step-otel-key"), `${members.owner.write_key}\n`, { mode: 0o600 });

    const maxPromptLatencyMs = Number(process.env.STEP23_E2E_LIVE_WIDGET_HOOK_MAX_MS || 8000);
    const hookBaseEnv = {
      ...process.env,
      HOME: hookHome,
      STEP23_STATE_ROOT: hookStateRoot,
      STEP23_OTEL_KEY: members.owner.write_key,
      STEP23_OTEL_ENDPOINT: opts.apiUrl,
      STEP23_OTEL_TIMEOUT: "8",
      STEP23_DAEMON: "0",
      STEP23_DISABLE_RECONCILER: "1",
      STEP23_DISABLE_TURN_WATCHER: "1",
    };

    await instances.owner.clickTab("live");
    const agyLatencyConv = `lw-agy-${api.runTag}`;
    const harnessLatencyCases = [
      {
        id: "claude",
        label: "Claude",
        script: agentsHook,
        promptArgs: ["--claude"],
        stopArgs: ["--claude"],
        extraEnv: { CLAUDECODE: "1" },
        promptStdin: (p) => JSON.stringify({ hook_event_name: "UserPromptSubmit", session_id: `lw-claude-${api.runTag}`, cwd: hookRepoDir, prompt: p }),
        stopStdin: () => JSON.stringify({ hook_event_name: "Stop", session_id: `lw-claude-${api.runTag}`, cwd: hookRepoDir, last_assistant_message: "Done." }),
      },
      {
        id: "codex",
        label: "Codex",
        script: agentsHook,
        promptArgs: ["--codex"],
        stopArgs: ["--codex"],
        extraEnv: {},
        promptStdin: (p) => JSON.stringify({ hook_event_name: "UserPromptSubmit", session_id: `lw-codex-${api.runTag}`, cwd: hookRepoDir, prompt: p }),
        stopStdin: () => JSON.stringify({ hook_event_name: "Stop", session_id: `lw-codex-${api.runTag}`, cwd: hookRepoDir, last_assistant_message: "Done." }),
      },
      {
        id: "cursor",
        label: "Cursor",
        script: cursorHook,
        promptArgs: [],
        stopArgs: [],
        extraEnv: { CURSOR_VERSION: "0.48.0" },
        promptStdin: (p) => JSON.stringify({ hook_event_name: "beforeSubmitPrompt", conversation_id: `lw-cursor-${api.runTag}`, cursor_version: "0.48.0", workspace_roots: [hookRepoDir], prompt: p }),
        stopStdin: () => JSON.stringify({ hook_event_name: "stop", conversation_id: `lw-cursor-${api.runTag}`, cursor_version: "0.48.0", workspace_roots: [hookRepoDir], status: "completed" }),
      },
      {
        id: "gemini",
        label: "Gemini CLI",
        script: agentsHook,
        promptArgs: ["--gemini-cli"],
        stopArgs: ["--gemini-cli"],
        extraEnv: {},
        promptStdin: (p) => JSON.stringify({ hook_event_name: "BeforeAgent", session_id: `lw-gemini-${api.runTag}`, cwd: hookRepoDir, prompt: p }),
        stopStdin: () => JSON.stringify({ hook_event_name: "AfterAgent", session_id: `lw-gemini-${api.runTag}`, cwd: hookRepoDir, prompt_response: "Done." }),
      },
      {
        id: "antigravity",
        label: "Antigravity",
        script: agentsHook,
        promptArgs: [],
        stopArgs: [],
        extraEnv: {},
        promptStdin: (p) => JSON.stringify({ hookEventName: "PreInvocation", conversationId: agyLatencyConv, invocationNum: 0, cwd: hookRepoDir, lastUserInput: `<USER_REQUEST>\n${p}\n</USER_REQUEST>` }),
        stopStdin: () => JSON.stringify({ hookEventName: "Stop", conversationId: agyLatencyConv, cwd: hookRepoDir, terminationReason: "NO_TOOL_CALL" }),
      },
      {
        id: "antigravity_turn2",
        label: "Antigravity T2",
        script: agentsHook,
        promptArgs: [],
        stopArgs: [],
        extraEnv: {},
        promptStdin: (p) => JSON.stringify({ hookEventName: "PreInvocation", conversationId: agyLatencyConv, invocationNum: 0, cwd: hookRepoDir, lastUserInput: `<USER_REQUEST>\n${p}\n</USER_REQUEST>` }),
        stopStdin: () => JSON.stringify({ hookEventName: "Stop", conversationId: agyLatencyConv, cwd: hookRepoDir, terminationReason: "NO_TOOL_CALL" }),
      },
      {
        id: "cline",
        label: "Cline",
        script: agentsHook,
        promptArgs: ["--openrouter", "--cline", "TaskStart"],
        stopArgs: ["--openrouter", "--cline", "TaskComplete"],
        extraEnv: {},
        promptStdin: (p) => JSON.stringify({ event: "TaskStart", taskId: `lw-cline-${api.runTag}`, clineVersion: "3.8.0", cwd: hookRepoDir, prompt: p }),
        stopStdin: () => JSON.stringify({ event: "TaskComplete", taskId: `lw-cline-${api.runTag}`, clineVersion: "3.8.0", cwd: hookRepoDir }),
      },
      {
        id: "grokbot",
        label: "GrokBot",
        script: grokbotHook,
        promptArgs: ["--begin", "-"],
        stopArgs: ["--end", "-"],
        extraEnv: { STEP23_HELPER: agentsHook, STEP23_BOT: "grok" },
        promptStdin: (p) => JSON.stringify({ prompt: p, model: "grok-4" }),
        stopStdin: () => JSON.stringify({ status: "completed", events: [{ kind: "response", text: "Done." }] }),
      },
    ];

    report.harness_prompt_latency_ms = {};
    for (const hc of harnessLatencyCases) {
      await instances.owner.dismissShotPop();
      const promptTitle = `${hc.label} quick prompt ${api.runTag}`;
      const env = {
        ...hookBaseEnv,
        ...hc.extraEnv,
        STEP23_HOSTNAME: `${api.runTag}-owner-${hc.id}`,
      };
      const t0 = Date.now();
      await runHookScript(hc.script, hc.promptArgs, {
        cwd: hookRepoDir,
        env,
        stdinText: hc.promptStdin(promptTitle),
      });

      const foundRunID = await waitFor(
        `owner Electron live widget shows ${hc.id} prompt run quickly`,
        async () => {
          const st = await instances.owner.state();
          const row = st.runningRows.find((r) => r.text.includes(promptTitle));
          if (!row || !row.runID) return false;
          const onRail = st.railIDs.some((d) => d.runID === row.runID);
          return onRail ? row.runID : false;
        },
        maxPromptLatencyMs,
        100,
      );
      const elapsedMs = Date.now() - t0;
      assert(
        elapsedMs <= maxPromptLatencyMs,
        `[${hc.id}] Electron live widget took ${elapsedMs}ms (> ${maxPromptLatencyMs}ms) to show run after prompt`,
      );
      assert(
        (await instances.owner.state()).shotPop.hidden === true,
        `[${hc.id}] default settings must not open a run-started pop-up`,
      );
      report.harness_prompt_latency_ms[hc.id] = elapsedMs;
      const runRec = { runID: foundRunID, role: "owner", finalized: false };
      api.createdRuns.push(runRec);

      await runHookScript(hc.script, hc.stopArgs, {
        cwd: hookRepoDir,
        env,
        stdinText: hc.stopStdin(),
      });
      await waitFor(
        `owner Electron live widget finalizes ${hc.id} run ${foundRunID}`,
        async () => {
          const st = await instances.owner.state();
          return !st.runningRows.some((r) => r.runID === foundRunID);
        },
        15000,
        150,
      );
      runRec.finalized = true;
    }
    report.phases.push("11_all_harnesses_prompt_to_live_widget_latency");

    report.ok = true;
    console.log(JSON.stringify(report));
  } catch (err) {
    testFailed = true;
    console.error(`playwright_live_widget.mjs FAILED: ${err.stack || err.message}`);
    for (const [role, inst] of Object.entries(instances)) {
      const st = await inst.state().catch(() => null);
      if (st) {
        console.error(`--- [${role}] DOM state ---\n${JSON.stringify(st, null, 2)}`);
      }
      const logTail = inst.readLogTail(30);
      if (logTail) {
        console.error(`--- [${role}] electron.log tail ---\n${logTail}`);
      }
    }
    process.exitCode = 1;
  } finally {
    if (vncOpts.holdEnabled) {
      const entries = ["owner", "squadmate", "teammate", "orgonly"]
        .filter((role) => instances[role] && instances[role].proc)
        .map((role) => ({
          role,
          email: instances[role].member?.email || "",
          pid: instances[role].proc?.pid || 0,
          cdpPort: instances[role].cdpPort || 0,
        }));
      const arranged = arrangeLiveWidgetWindowsForVnc(display, entries);
      const extraLines = [
        `Org: ${prov.org_name} (${prov.org_id}) on ${opts.apiUrl}`,
        ...arranged.map(
          (a) =>
            `Column ${a.column} (x=${a.x}): ${a.role} <${a.email}> (cdp=127.0.0.1:${a.cdpPort}, overlays=${a.movedOverlay}, settings=${a.movedSettings})`,
        ),
      ];
      await waitForVncHold(vncOpts, {
        label: "live-widget Electron GUI E2E",
        failed: testFailed,
        extraLines,
      });
    }
    await api.cleanup().catch(() => {});
    await Promise.all(Object.values(instances).map((inst) => inst.stop().catch(() => {})));
    for (const p of infraProcs.reverse()) {
      killTree(p, "SIGTERM");
    }
    await sleep(400);
    for (const p of infraProcs) {
      killTree(p, "SIGKILL");
    }
    try {
      fs.rmSync(workBase, { recursive: true, force: true });
    } catch {}
  }
}

await main();
