#!/usr/bin/env node
/**
 * Browser E2E onboarding test against /app/account?create=1 on dev.23step.com.
 * Uses Playwright Chromium (exposing a loopback DevTools port per AGENTS.md)
 * with a short-lived signed session cookie for the dedicated "23step E2E" account
 * (e2e-bot@23step.com) to verify:
 *   1. Pre-filled key name, pre-selected scopes, and progress-bar opt-in render accurately.
 *   2. Submitting the form mints a real `st_` key shown once in `#api-key-token`.
 *   3. The newly minted `st_` key authenticates against `/runs/reconcile/open`.
 *   4. Revoking the temporary key on `/app/account` immediately invalidates it (401).
 */
import assert from "node:assert/strict";
import { createRequire } from "node:module";

const requireFromOpt = createRequire(
  process.env.STEP23_PLAYWRIGHT_PKG || "/opt/e2e-playwright/package.json",
);
const { chromium } = requireFromOpt("playwright");

const baseUrl = (process.env.STEP23_E2E_API || "https://dev.23step.com").replace(/\/+$/, "");
const sessionCookie = (process.env.STEP23_DEV_E2E_SESSION_COOKIE || "").trim();
if (!sessionCookie) {
  console.error("STEP23_DEV_E2E_SESSION_COOKIE is required for browser onboarding test");
  process.exit(2);
}

const keyName = `e2e-pw-${Date.now()}`;
const parsedBase = new URL(baseUrl);

const browser = await chromium.launch({
  headless: true,
  args: [
    "--no-sandbox",
    "--disable-dev-shm-usage",
    "--remote-debugging-address=127.0.0.1",
    "--remote-debugging-port=0",
  ],
});

try {
  const context = await browser.newContext();
  await context.addCookies([
    {
      name: "step23_session",
      value: sessionCookie,
      domain: parsedBase.hostname,
      path: "/",
      httpOnly: true,
      secure: parsedBase.protocol === "https:",
      sameSite: "Lax",
    },
  ]);

  const page = await context.newPage();
  const createUrl = `${baseUrl}/app/account?create=1&scopes=${encodeURIComponent("runs:read runs:write")}&name=${encodeURIComponent(keyName)}&progress=1`;
  const resp = await page.goto(createUrl, { waitUntil: "domcontentloaded", timeout: 30000 });
  assert.ok(resp && resp.status() === 200, `expected 200 on ${createUrl}, got ${resp?.status()}`);

  const prefilledName = await page.locator("#create-key-name").inputValue();
  assert.equal(prefilledName, keyName, "key name should be pre-filled from query param");

  const prefilledScope = await page.locator("#create-key-scopes").inputValue();
  assert.equal(prefilledScope, "runs:read runs:write", "scopes should be pre-selected from query param");

  const progressChecked = await page.locator("#create-key-progress").isChecked();
  assert.equal(progressChecked, true, "progress=1 should pre-check progress bar opt-in");

  await Promise.all([
    page.waitForSelector("#api-key-token", { timeout: 20000 }),
    page.locator("#create-key-submit").click(),
  ]);

  const mintedKey = (await page.locator("#api-key-token").inputValue()).trim();
  assert.match(mintedKey, /^st_[0-9a-f]{32,}$/, "minted token must match st_ format");

  // Verify the newly minted key works immediately against the live API.
  const checkRes = await fetch(`${baseUrl}/runs/reconcile/open`, {
    headers: { Authorization: `Bearer ${mintedKey}` },
  });
  assert.equal(checkRes.status, 200, `minted key failed GET /runs/reconcile/open (${checkRes.status})`);

  // Navigate to /app/account and revoke the temporary key so E2E runs stay tidy.
  await page.goto(`${baseUrl}/app/account`, { waitUntil: "domcontentloaded", timeout: 30000 });
  const keyItem = page.locator("li", { hasText: keyName }).first();
  await keyItem.waitFor({ timeout: 10000 });
  await Promise.all([
    page.waitForLoadState("domcontentloaded"),
    keyItem.locator('button:has-text("Revoke")').click(),
  ]);

  const revokedRes = await fetch(`${baseUrl}/runs/reconcile/open`, {
    headers: { Authorization: `Bearer ${mintedKey}` },
  });
  assert.equal(revokedRes.status, 401, `revoked key should return 401, got ${revokedRes.status}`);

  // 5. Authenticated multi-page browser smoke & layout audit across core app tabs.
  const pageErrors = [];
  const failedSameOrigin = [];
  let supportChatHits = 0;
  page.on("pageerror", (err) => pageErrors.push(`${page.url()}: ${err.message}`));
  page.on("request", (req) => {
    try {
      const u = new URL(req.url());
      if (u.pathname === "/api/support/chat") supportChatHits++;
    } catch {}
  });
  page.on("response", (res) => {
    try {
      const u = new URL(res.url());
      if (u.origin === parsedBase.origin && res.status() >= 400) {
        failedSameOrigin.push(`${res.status()} ${u.pathname}`);
      }
    } catch {}
  });

  await page.setViewportSize({ width: 1280, height: 900 });
  const appRoutes = [
    { path: "/app/dashboard", nav: "Dashboard" },
    { path: "/app/sessions", nav: "Sessions" },
    { path: "/app/runs", nav: "Runs" },
    { path: "/app/brain", nav: "Brain" },
    { path: "/app/plugins", nav: "Plugins" },
    { path: "/app/organization", menu: "Organization" },
    { path: "/app/marketplace", menu: "Marketplace" },
    { path: "/app/settings", menu: "Settings" },
    { path: "/app/billing", menu: "Billing" },
  ];

  for (const r of appRoutes) {
    const rResp = await page.goto(`${baseUrl}${r.path}`, { waitUntil: "domcontentloaded", timeout: 30000 });
    assert.ok(rResp && rResp.status() === 200, `expected 200 on ${r.path}, got ${rResp?.status()}`);
    await page.waitForSelector(".site-nav", { timeout: 10000 });
    const audit = await page.evaluate(
      ({ nav, menu }) => {
        const navCurrent = document.querySelector('.site-nav a[aria-current="page"]')?.textContent?.trim() || "";
        const menuCurrent = document.querySelector('[role=menuitem][aria-current="page"]')?.textContent?.trim() || "";
        const hasSupportChat = !!document.getElementById("step23-support-chat");
        const overflow = document.documentElement.scrollWidth > window.innerWidth + 1;
        const tiles = Array.from(document.querySelectorAll("[data-plugin-tile]")).map((el) =>
          el.getAttribute("data-plugin-tile"),
        );
        return { navCurrent, menuCurrent, hasSupportChat, overflow, scrollW: document.documentElement.scrollWidth, vw: window.innerWidth, tiles };
      },
      { nav: r.nav || "", menu: r.menu || "" },
    );
    if (r.nav) {
      assert.equal(audit.navCurrent, r.nav, `${r.path} active nav=${audit.navCurrent}, want ${r.nav}`);
    }
    if (r.menu) {
      assert.equal(audit.menuCurrent, r.menu, `${r.path} active menuitem=${audit.menuCurrent}, want ${r.menu}`);
    }
    assert.equal(audit.hasSupportChat, true, `${r.path} missing #step23-support-chat widget`);
    assert.equal(audit.overflow, false, `${r.path} desktop horizontal overflow: scrollW=${audit.scrollW} vw=${audit.vw}`);
    if (r.path === "/app/marketplace") {
      assert.ok(audit.tiles.length >= 2, `expected marketplace plugin tiles, got ${JSON.stringify(audit.tiles)}`);
      assert.equal(audit.tiles[0], "codestamp", `expected codestamp first on /app/marketplace, got ${JSON.stringify(audit.tiles)}`);
      assert.equal(audit.tiles[1], "lastlook", `expected lastlook second on /app/marketplace, got ${JSON.stringify(audit.tiles)}`);
    }
  }

  // Mobile viewport zero-overflow check on /app/dashboard and /app/marketplace.
  await page.setViewportSize({ width: 390, height: 844 });
  for (const mPath of ["/app/dashboard", "/app/marketplace"]) {
    await page.goto(`${baseUrl}${mPath}`, { waitUntil: "domcontentloaded", timeout: 30000 });
    await page.waitForSelector(".site-nav", { timeout: 10000 });
    const mob = await page.evaluate(() => ({
      scrollW: document.documentElement.scrollWidth,
      vw: window.innerWidth,
    }));
    assert.ok(mob.scrollW <= mob.vw + 1, `${mPath} mobile horizontal overflow: scrollW=${mob.scrollW} vw=${mob.vw}`);
  }

  assert.equal(supportChatHits, 0, `expected 0 idle /api/support/chat calls, got ${supportChatHits}`);
  assert.deepEqual(pageErrors, [], `uncaught browser pageerror(s): ${JSON.stringify(pageErrors)}`);
  assert.deepEqual(failedSameOrigin, [], `failed same-origin responses: ${JSON.stringify(failedSameOrigin)}`);

  // 6. Unauthenticated browser context visiting /app/dashboard must not expose authenticated org shell.
  const anonCtx = await browser.newContext();
  try {
    const anonPage = await anonCtx.newPage();
    await anonPage.goto(`${baseUrl}/app/dashboard`, { waitUntil: "domcontentloaded", timeout: 30000 });
    const hasAccountMenu = await anonPage.locator("#account-menu").count();
    assert.equal(hasAccountMenu, 0, `unauthenticated /app/dashboard unexpectedly rendered #account-menu at ${anonPage.url()}`);
  } finally {
    await anonCtx.close();
  }

  await page.waitForTimeout(1000); // allow CDP frame settle if daemon attached
  console.log(
    JSON.stringify({
      ok: true,
      key_name: keyName,
      verified_and_revoked: true,
      app_smoke_ok: true,
      routes_checked: appRoutes.length,
    }),
  );
} finally {
  await browser.close();
}
