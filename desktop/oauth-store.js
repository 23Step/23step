"use strict";

const crypto = require("crypto");
const fs = require("fs");
const http = require("http");
const https = require("https");
const os = require("os");
const path = require("path");
const { execFile } = require("child_process");

const DEFAULT_PROD_API = "https://api.23step.com";
const DEFAULT_PROD_AUTH = "https://app.23step.com";
const REFRESH_LEEWAY_MS = 120 * 1000;

function normalizeApiBase(raw) {
  const s = String(raw || "").trim();
  if (!s) return DEFAULT_PROD_API;
  try {
    const u = new URL(s);
    let p = (u.pathname || "").replace(/\/+$/, "");
    if (p === "/v1/traces" || p === "/v1/logs") p = "";
    return `${u.protocol.toLowerCase()}//${u.host.toLowerCase()}${p}`.replace(/\/+$/, "");
  } catch (_e) {
    return s.replace(/\/+$/, "").toLowerCase();
  }
}

function defaultAuthBaseForApi(apiBase) {
  const norm = normalizeApiBase(apiBase);
  if (norm === DEFAULT_PROD_API || norm === DEFAULT_PROD_AUTH) {
    return DEFAULT_PROD_AUTH;
  }
  return norm;
}

function credentialsFilePath() {
  const envPath = String(process.env.STEP23_CREDENTIALS_FILE || "").trim();
  if (envPath) {
    if (envPath === "~" || envPath.startsWith("~/")) {
      return path.join(os.homedir(), envPath.slice(1));
    }
    return envPath;
  }
  return path.join(os.homedir(), ".config", "23step", "credentials.json");
}

function readCredentialsDoc(filePath = credentialsFilePath()) {
  try {
    if (!fs.existsSync(filePath)) return { version: 1, profiles: {} };
    const parsed = JSON.parse(fs.readFileSync(filePath, "utf8"));
    if (parsed && typeof parsed === "object") {
      if (!parsed.profiles || typeof parsed.profiles !== "object") {
        parsed.profiles = {};
      }
      if (!parsed.version) parsed.version = 1;
      return parsed;
    }
  } catch (_e) {}
  return { version: 1, profiles: {} };
}

function writeCredentialsDocAtomic(doc, filePath = credentialsFilePath()) {
  const dir = path.dirname(filePath);
  fs.mkdirSync(dir, { recursive: true, mode: 0o700 });
  const tmp = path.join(
    dir,
    `.credentials-${process.pid}-${crypto.randomBytes(6).toString("hex")}.tmp`
  );
  const payload = JSON.stringify(doc, null, 2) + "\n";
  fs.writeFileSync(tmp, payload, { mode: 0o600 });
  fs.chmodSync(tmp, 0o600);
  fs.renameSync(tmp, filePath);
  try {
    fs.chmodSync(filePath, 0o600);
  } catch (_e) {}
}

function readOAuthProfile(apiUrl, filePath = credentialsFilePath()) {
  const norm = normalizeApiBase(apiUrl);
  const doc = readCredentialsDoc(filePath);
  const prof = doc.profiles && doc.profiles[norm];
  if (!prof || typeof prof !== "object" || !prof.access_token) return null;
  return {
    ...prof,
    api_base: norm,
    auth_base: String(prof.auth_base || "").trim().replace(/\/+$/, "") || defaultAuthBaseForApi(norm),
  };
}

function saveOAuthProfile(profile, filePath = credentialsFilePath()) {
  const norm = normalizeApiBase(profile.api_base);
  const doc = readCredentialsDoc(filePath);
  doc.version = doc.version || 1;
  doc.profiles = doc.profiles || {};
  doc.profiles[norm] = {
    ...profile,
    api_base: norm,
    auth_base: String(profile.auth_base || "").trim().replace(/\/+$/, "") || defaultAuthBaseForApi(norm),
    updated_at: new Date().toISOString().replace(/\.\d{3}Z$/, "Z"),
  };
  writeCredentialsDocAtomic(doc, filePath);
  return doc.profiles[norm];
}

function isProfileFresh(prof, leewayMs = REFRESH_LEEWAY_MS) {
  if (!prof || !prof.access_token) return false;
  const expMs = Date.parse(String(prof.expires_at || ""));
  if (!Number.isFinite(expMs)) return false;
  return expMs > Date.now() + leewayMs;
}

function postJson(rawUrl, payload, timeoutMs = 15000) {
  return new Promise((resolve, reject) => {
    let target;
    try {
      target = new URL(rawUrl);
    } catch (err) {
      reject(err);
      return;
    }
    const bodyBuf = Buffer.from(JSON.stringify(payload), "utf8");
    const mod = target.protocol === "https:" ? https : http;
    const req = mod.request(
      target,
      {
        method: "POST",
        headers: {
          "Content-Type": "application/json",
          Accept: "application/json",
          "Content-Length": bodyBuf.length,
        },
        timeout: timeoutMs,
      },
      (res) => {
        const chunks = [];
        res.on("data", (c) => chunks.push(c));
        res.on("end", () => {
          const text = Buffer.concat(chunks).toString("utf8");
          let json = null;
          try {
            json = JSON.parse(text);
          } catch (_e) {}
          resolve({ status: res.statusCode || 500, text, json });
        });
      }
    );
    req.on("timeout", () => req.destroy(new Error("request timed out")));
    req.on("error", reject);
    req.write(bodyBuf);
    req.end();
  });
}

function execCliAuthToken(cliBin, apiUrl, filePath) {
  return new Promise((resolve) => {
    if (!cliBin) {
      resolve("");
      return;
    }
    const env = { ...process.env };
    delete env.STEP23_TOKEN;
    delete env.STEP23_OTEL_KEY;
    delete env.ELECTRON_RUN_AS_NODE;
    if (filePath) env.STEP23_CREDENTIALS_FILE = filePath;
    execFile(
      cliBin,
      ["auth", "token", "--api", normalizeApiBase(apiUrl)],
      { env, timeout: 10000, windowsHide: true },
      (err, stdout) => {
        if (err) {
          resolve("");
          return;
        }
        resolve(String(stdout || "").trim());
      }
    );
  });
}

async function getFreshOAuthToken(
  apiUrl,
  { cliBin = "", forceRefresh = false, filePath = credentialsFilePath() } = {}
) {
  const norm = normalizeApiBase(apiUrl);
  const prof = readOAuthProfile(norm, filePath);
  if (!prof) return null;
  if (!forceRefresh && isProfileFresh(prof)) {
    return { token: prof.access_token, profile: prof };
  }

  // Prefer delegating refresh to the 23step CLI so cross-process flock serialization is shared
  // with running capture daemons, reconcilers, and Python hooks.
  if (cliBin && !forceRefresh) {
    const cliTok = await execCliAuthToken(cliBin, norm, filePath);
    if (cliTok) {
      const updated = readOAuthProfile(norm, filePath) || { ...prof, access_token: cliTok };
      return { token: cliTok, profile: updated };
    }
  }

  if (!prof.refresh_token) {
    return isProfileFresh(prof, 0) ? { token: prof.access_token, profile: prof } : null;
  }

  const authBase = String(prof.auth_base || "").trim().replace(/\/+$/, "") || defaultAuthBaseForApi(norm);
  const resp = await postJson(`${authBase}/oauth/token`, {
    grant_type: "refresh_token",
    refresh_token: prof.refresh_token,
    client_id: prof.client_id || "23step-overlay",
    resource: norm,
  });
  if (resp.status !== 200 || !resp.json || !resp.json.access_token) {
    return null;
  }
  const ttlSec = Number(resp.json.expires_in) > 0 ? Number(resp.json.expires_in) : 3600;
  const saved = saveOAuthProfile(
    {
      ...prof,
      api_base: norm,
      auth_base: authBase,
      access_token: String(resp.json.access_token).trim(),
      refresh_token: String(resp.json.refresh_token || prof.refresh_token).trim(),
      expires_at: new Date(Date.now() + ttlSec * 1000).toISOString().replace(/\.\d{3}Z$/, "Z"),
      scopes: resp.json.scope ? String(resp.json.scope).split(/\s+/).filter(Boolean) : prof.scopes,
      email: resp.json.email || prof.email || "",
      org_id: resp.json.org_id || prof.org_id || "",
      org_name: resp.json.org_name || prof.org_name || "",
      session_id: resp.json.session_id || prof.session_id || "",
    },
    filePath
  );
  return { token: saved.access_token, profile: saved };
}

function base64url(buf) {
  return buf.toString("base64").replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/g, "");
}

async function startBrowserOAuthLogin({
  apiUrl = DEFAULT_PROD_API,
  appUrl = "",
  clientId = "23step-overlay",
  scopes = "runs:read runs:write",
  label = "",
  openExternal,
  timeoutMs = 180000,
  filePath = credentialsFilePath(),
}) {
  const normApi = normalizeApiBase(apiUrl);
  const authBase = String(appUrl || "").trim().replace(/\/+$/, "") || defaultAuthBaseForApi(normApi);
  const verifier = base64url(crypto.randomBytes(48));
  const challenge = base64url(crypto.createHash("sha256").update(verifier).digest());
  const state = base64url(crypto.randomBytes(24));
  const host = String(os.hostname() || "").trim();
  const cleanLabel = label || (host ? `${clientId} (${host})` : clientId);

  let resolveCb;
  let rejectCb;
  const cbPromise = new Promise((res, rej) => {
    resolveCb = res;
    rejectCb = rej;
  });

  const server = http.createServer((req, res) => {
    try {
      const u = new URL(req.url || "/", "http://127.0.0.1");
      if (u.pathname !== "/callback") {
        res.statusCode = 404;
        res.end("not found");
        return;
      }
      const errCode = (u.searchParams.get("error") || "").trim();
      if (errCode) {
        const desc = (u.searchParams.get("error_description") || "").trim();
        res.writeHead(400, { "Content-Type": "text/html; charset=utf-8" });
        res.end("<!DOCTYPE html><html><body style=\"font-family:system-ui;max-width:480px;margin:48px auto\"><h2>23step login cancelled</h2><p>You can close this tab.</p></body></html>");
        rejectCb(new Error(desc ? `${errCode}: ${desc}` : errCode));
        return;
      }
      const gotState = (u.searchParams.get("state") || "").trim();
      const gotCode = (u.searchParams.get("code") || "").trim();
      if (gotState !== state || !gotCode) {
        res.writeHead(400, { "Content-Type": "text/html; charset=utf-8" });
        res.end("<!DOCTYPE html><html><body style=\"font-family:system-ui;max-width:480px;margin:48px auto\"><h2>Invalid login callback</h2><p>State mismatch or missing authorization code.</p></body></html>");
        rejectCb(new Error("OAuth state mismatch or missing code"));
        return;
      }
      res.writeHead(200, { "Content-Type": "text/html; charset=utf-8" });
      res.end("<!DOCTYPE html><html><body style=\"font-family:system-ui;max-width:480px;margin:48px auto\"><h2>Signed in to 23step Overlay</h2><p>Your OAuth 2.1 session has been saved. You can close this tab.</p></body></html>");
      resolveCb(gotCode);
    } catch (err) {
      rejectCb(err);
    }
  });

  await new Promise((resolve, reject) => {
    server.once("error", reject);
    server.listen(0, "127.0.0.1", resolve);
  });

  const port = server.address().port;
  const redirectUri = `http://127.0.0.1:${port}/callback`;
  const params = new URLSearchParams({
    response_type: "code",
    client_id: clientId,
    redirect_uri: redirectUri,
    scope: scopes,
    resource: normApi,
    state,
    code_challenge: challenge,
    code_challenge_method: "S256",
    label: cleanLabel.slice(0, 64),
  });
  const authUrl = `${authBase}/oauth/authorize?${params.toString()}`;

  let timer;
  try {
    if (typeof openExternal === "function") {
      await openExternal(authUrl);
    }
    const code = await Promise.race([
      cbPromise,
      new Promise((_, rej) => {
        timer = setTimeout(() => rej(new Error("Timed out waiting for browser login")), timeoutMs);
      }),
    ]);

    const exch = await postJson(`${authBase}/oauth/token`, {
      grant_type: "authorization_code",
      code,
      redirect_uri: redirectUri,
      client_id: clientId,
      code_verifier: verifier,
      resource: normApi,
      label: cleanLabel.slice(0, 64),
    });
    if (exch.status !== 200 || !exch.json || !exch.json.access_token) {
      const msg =
        (exch.json && (exch.json.error_description || exch.json.error)) ||
        exch.text ||
        `HTTP ${exch.status}`;
      throw new Error(`OAuth token exchange failed: ${msg}`);
    }
    const ttlSec = Number(exch.json.expires_in) > 0 ? Number(exch.json.expires_in) : 3600;
    const saved = saveOAuthProfile(
      {
        api_base: normApi,
        auth_base: authBase,
        client_id: clientId,
        access_token: String(exch.json.access_token).trim(),
        refresh_token: String(exch.json.refresh_token || "").trim(),
        expires_at: new Date(Date.now() + ttlSec * 1000).toISOString().replace(/\.\d{3}Z$/, "Z"),
        scopes: exch.json.scope
          ? String(exch.json.scope).split(/\s+/).filter(Boolean)
          : scopes.split(/\s+/).filter(Boolean),
        email: String(exch.json.email || "").trim(),
        org_id: String(exch.json.org_id || "").trim(),
        org_name: String(exch.json.org_name || "").trim(),
        session_id: String(exch.json.session_id || "").trim(),
        label: cleanLabel.slice(0, 64),
      },
      filePath
    );
    return saved;
  } finally {
    if (timer) clearTimeout(timer);
    try {
      server.close();
    } catch (_e) {}
  }
}

module.exports = {
  normalizeApiBase,
  credentialsFilePath,
  readOAuthProfile,
  saveOAuthProfile,
  isProfileFresh,
  getFreshOAuthToken,
  startBrowserOAuthLogin,
};
