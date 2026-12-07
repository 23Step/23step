#!/usr/bin/env node
/**
 * Optional VNC live-view & post-test hold helper for GUI E2E drivers
 * (`playwright_live_widget.mjs` and `playwright_antigravity_app.mjs`).
 *
 * Environment variables:
 *   STEP23_E2E_VNC=1              Start x11vnc on container port 5900 during the run.
 *   STEP23_E2E_VNC_HOLD=1         Implies VNC=1 and holds the GUI open after the test
 *                                 finishes (on pass or fail) until Ctrl-C or release file.
 *   STEP23_E2E_VNC_HOLD=<secs>    When numeric > 1 (e.g. 120), auto-releases after <secs>.
 *   STEP23_E2E_VNC_HOLD_SEC=<N>   Optional explicit hold timeout in seconds (overrides above).
 *   STEP23_E2E_VNC_PORT=5900      Host loopback port printed in `open vnc://...` banner.
 *   STEP23_E2E_VNC_PASSWORD       VNC password for macOS Screen Sharing compatibility (default: "23step";
 *                                 set to "none" to disable auth and use -nopw).
 *   STEP23_E2E_CONTAINER_NAME     Container name printed in release instructions.
 */
import { execFileSync, spawn } from "node:child_process";
import fs from "node:fs";
import net from "node:net";

const FALSEY = new Set(["", "0", "false", "no", "off"]);

export function parseVncOptions(env = process.env) {
  const holdRaw = String(env.STEP23_E2E_VNC_HOLD || "").trim().toLowerCase();
  const vncRaw = String(env.STEP23_E2E_VNC || "").trim().toLowerCase();
  const holdSecRaw = String(env.STEP23_E2E_VNC_HOLD_SEC || "").trim();

  const holdEnabled = !FALSEY.has(holdRaw);
  const enabled = holdEnabled || !FALSEY.has(vncRaw);

  let holdSeconds = 0;
  if (holdSecRaw !== "") {
    const parsed = Number(holdSecRaw);
    if (Number.isFinite(parsed) && parsed > 0) {
      holdSeconds = parsed;
    }
  } else if (holdEnabled) {
    const parsed = Number(holdRaw);
    // Treat `1` as boolean "hold indefinitely until Ctrl-C"; numeric values > 1 as seconds.
    if (Number.isFinite(parsed) && parsed > 1) {
      holdSeconds = parsed;
    }
  }

  const hostPortRaw = Number(env.STEP23_E2E_VNC_PORT || 5900);
  const hostPort = Number.isInteger(hostPortRaw) && hostPortRaw > 0 && hostPortRaw <= 65535 ? hostPortRaw : 5900;

  const containerPortRaw = Number(env.STEP23_E2E_VNC_CONTAINER_PORT || 5900);
  const containerPort =
    Number.isInteger(containerPortRaw) && containerPortRaw > 0 && containerPortRaw <= 65535
      ? containerPortRaw
      : 5900;

  // Classic VNC authentication (RFB SecurityType 2) uses up to 8 characters and is
  // required by modern macOS Screen Sharing (which often rejects unauthenticated -nopw).
  const rawPass = env.STEP23_E2E_VNC_PASSWORD !== undefined ? String(env.STEP23_E2E_VNC_PASSWORD).trim() : "23step";
  const password = rawPass.toLowerCase() === "none" ? "" : (rawPass || "23step").slice(0, 8);

  return {
    enabled,
    holdEnabled,
    holdSeconds,
    hostPort,
    containerPort,
    password,
    passwdFile: env.STEP23_E2E_VNC_PASSWD_FILE || "/tmp/step23-vnc-passwd",
    releaseFile: env.STEP23_E2E_VNC_RELEASE_FILE || "/tmp/step23-vnc-release",
    holdingFile: env.STEP23_E2E_VNC_HOLDING_FILE || "/tmp/step23-vnc-holding",
    containerName: String(env.STEP23_E2E_CONTAINER_NAME || "").trim(),
  };
}

export function formatVncConnectUrl(vncOpts) {
  if (vncOpts.password) {
    return `vnc://:${encodeURIComponent(vncOpts.password)}@127.0.0.1:${vncOpts.hostPort}`;
  }
  return `vnc://127.0.0.1:${vncOpts.hostPort}`;
}

function sleep(ms) {
  return new Promise((r) => setTimeout(r, ms));
}

function canConnectTcp(host, port, timeoutMs = 400) {
  return new Promise((resolve) => {
    const sock = net.createConnection({ host, port });
    let done = false;
    const finish = (ok) => {
      if (done) return;
      done = true;
      sock.destroy();
      resolve(ok);
    };
    sock.setTimeout(timeoutMs);
    sock.once("connect", () => finish(true));
    sock.once("error", () => finish(false));
    sock.once("timeout", () => finish(false));
  });
}

export async function startVncServer(display, vncOpts) {
  if (!vncOpts || !vncOpts.enabled) return null;

  let errTail = "";
  let exited = false;
  let exitCode = null;

  const authArgs = [];
  if (vncOpts.password) {
    fs.writeFileSync(vncOpts.passwdFile, `${vncOpts.password}\n`, { mode: 0o600 });
    authArgs.push("-passwdfile", vncOpts.passwdFile);
  } else {
    authArgs.push("-nopw");
  }

  const proc = spawn(
    "x11vnc",
    [
      "-display",
      display,
      "-forever",
      "-shared",
      ...authArgs,
      "-noxdamage",
      "-quiet",
      "-rfbport",
      String(vncOpts.containerPort),
    ],
    {
      detached: true,
      env: { ...process.env, DISPLAY: display },
      stdio: ["ignore", "ignore", "pipe"],
    },
  );

  if (proc.stderr) {
    proc.stderr.on("data", (chunk) => {
      errTail = (errTail + chunk.toString("utf8")).slice(-1000);
    });
  }
  proc.once("exit", (code) => {
    exited = true;
    exitCode = code;
  });

  const deadline = Date.now() + 8000;
  let ready = false;
  while (Date.now() < deadline && !exited) {
    if (await canConnectTcp("127.0.0.1", vncOpts.containerPort)) {
      ready = true;
      break;
    }
    await sleep(150);
  }

  const vncUrl = formatVncConnectUrl(vncOpts);
  const pwHint = vncOpts.password ? ` (password: ${vncOpts.password})` : "";
  if (ready) {
    process.stderr.write(
      `[vnc] Live VNC ready (display ${display}, container :${vncOpts.containerPort}) -> open "${vncUrl}"${pwHint}\n`,
    );
  } else {
    process.stderr.write(
      `[vnc] Warning: x11vnc did not become ready on :${vncOpts.containerPort} (exited=${exited}, code=${exitCode})${errTail ? `\n${errTail.trim()}` : ""}\n`,
    );
  }

  return proc;
}

function getProcessGroupPids(pgid) {
  if (!pgid) return [];
  const pids = new Set([pgid]);
  try {
    const out = execFileSync("pgrep", ["-g", String(pgid)], {
      encoding: "utf8",
      stdio: ["ignore", "pipe", "ignore"],
    });
    for (const line of out.split("\n")) {
      const n = Number(line.trim());
      if (Number.isInteger(n) && n > 0) pids.add(n);
    }
  } catch {}
  return Array.from(pids);
}

/**
 * Best-effort horizontal tiling of multiple Electron overlay instances on a shared Xvfb
 * screen during VNC hold so all member docks are visible side-by-side instead of stacked
 * on the right edge. Never throws.
 */
export function arrangeLiveWidgetWindowsForVnc(display, entries) {
  const arranged = [];
  const env = { ...process.env, DISPLAY: display };
  const colWidth = 416;
  const startX = 16;

  for (let i = 0; i < entries.length; i++) {
    const { role, email, pid, cdpPort } = entries[i];
    const colX = startX + i * colWidth;
    const pids = getProcessGroupPids(pid);
    const seenWids = new Set();
    let movedOverlay = 0;
    let movedSettings = 0;

    for (const p of pids) {
      let out = "";
      try {
        out = execFileSync("xdotool", ["search", "--onlyvisible", "--pid", String(p)], {
          encoding: "utf8",
          env,
          stdio: ["ignore", "pipe", "ignore"],
        });
      } catch {
        continue;
      }
      for (const line of out.split("\n")) {
        const wid = line.trim();
        if (!wid || seenWids.has(wid)) continue;
        seenWids.add(wid);

        let title = "";
        try {
          title = execFileSync("xdotool", ["getwindowname", wid], {
            encoding: "utf8",
            env,
            stdio: ["ignore", "pipe", "ignore"],
          }).trim();
        } catch {}

        const isSettings = /settings/i.test(title);
        const targetY = isSettings ? 260 : 0;
        try {
          execFileSync("xdotool", ["windowmove", wid, String(colX), String(targetY)], {
            env,
            stdio: "ignore",
          });
          if (isSettings) movedSettings++;
          else movedOverlay++;
        } catch {}
      }
    }

    arranged.push({
      column: i + 1,
      role,
      email: email || "",
      x: colX,
      cdpPort: cdpPort || 0,
      movedOverlay,
      movedSettings,
    });
  }
  return arranged;
}

export async function waitForVncHold(vncOpts, { label = "GUI E2E", failed = false, extraLines = [] } = {}) {
  if (!vncOpts || !vncOpts.holdEnabled) return null;

  try {
    fs.rmSync(vncOpts.releaseFile, { force: true });
  } catch {}
  try {
    fs.writeFileSync(vncOpts.holdingFile, `${process.pid}\n`, { mode: 0o644 });
  } catch {}

  const statusTag = failed ? "FAILED" : "PASSED";
  const releaseCmd = vncOpts.containerName
    ? `docker exec ${vncOpts.containerName} touch ${vncOpts.releaseFile}`
    : `touch ${vncOpts.releaseFile}`;
  const vncUrl = formatVncConnectUrl(vncOpts);
  const pwHint = vncOpts.password ? ` (password: ${vncOpts.password})` : "";

  const lines = [
    "",
    "========================================================================",
    `[vnc-hold] ${label} (${statusTag}) — GUI kept open for inspection.`,
    `[vnc-hold] Connect on macOS (run in another terminal): open "${vncUrl}"${pwHint}`,
    ...extraLines.map((l) => `[vnc-hold] ${l}`),
    "[vnc-hold] To finish & run cleanup:",
    "[vnc-hold]   - Press Ctrl-C in this terminal, OR",
    `[vnc-hold]   - Run: ${releaseCmd}`,
  ];
  if (vncOpts.holdSeconds > 0) {
    lines.push(`[vnc-hold]   - Or wait ${vncOpts.holdSeconds}s for automatic release.`);
  }
  lines.push("========================================================================", "");
  process.stderr.write(lines.join("\n"));

  const reason = await new Promise((resolve) => {
    let settled = false;
    let pollTimer = null;
    let timeoutTimer = null;

    const done = (why) => {
      if (settled) return;
      settled = true;
      if (pollTimer) clearInterval(pollTimer);
      if (timeoutTimer) clearTimeout(timeoutTimer);
      process.off("SIGINT", onSigInt);
      process.off("SIGTERM", onSigTerm);
      resolve(why);
    };

    const onSigInt = () => done("SIGINT");
    const onSigTerm = () => done("SIGTERM");
    process.on("SIGINT", onSigInt);
    process.on("SIGTERM", onSigTerm);

    pollTimer = setInterval(() => {
      if (fs.existsSync(vncOpts.releaseFile)) {
        done("release file");
      }
    }, 250);

    if (vncOpts.holdSeconds > 0) {
      timeoutTimer = setTimeout(() => done(`timeout (${vncOpts.holdSeconds}s)`), vncOpts.holdSeconds * 1000);
    }
  });

  try {
    fs.rmSync(vncOpts.holdingFile, { force: true });
  } catch {}
  try {
    fs.rmSync(vncOpts.releaseFile, { force: true });
  } catch {}

  process.stderr.write(`[vnc-hold] Released (${reason}) — cleaning up GUI processes and test runs...\n`);
  return { reason };
}
