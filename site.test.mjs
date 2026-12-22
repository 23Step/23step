import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import fs from "node:fs";
import http from "node:http";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";

const root = path.dirname(fileURLToPath(import.meta.url));
const html = fs.readFileSync(path.join(root, "index.html"), "utf8");

test("open-site has CNAME for open.23step.com and valid SEO metadata", () => {
  const cname = fs.readFileSync(path.join(root, "CNAME"), "utf8").trim();
  assert.equal(cname, "open.23step.com");
  assert.match(html, /rel="canonical" href="https:\/\/open\.23step\.com\/"/);
  assert.match(html, /23step serve/);
  assert.match(html, /127\.0\.0\.1:8787/);
  assert.match(html, /--local-server/);
  assert.match(html, /Vertex AI/);
});

test("open-site referenced local assets all exist", () => {
  const refs = [...html.matchAll(/(?:src|href)="\.\/([^"]+)"/g)].map((m) => m[1]);
  assert.ok(refs.length >= 5, "expected local stylesheet, script, and image references");
  for (const rel of refs) {
    assert.ok(fs.existsSync(path.join(root, rel)), `missing asset: ${rel}`);
  }
});

test("open-site keeps Cloud upsells minimal and links cleanly to 23step.com", () => {
  const cloudMentions = (html.match(/https:\/\/23step\.com/g) || []).length;
  assert.ok(cloudMentions >= 2 && cloudMentions <= 6, `expected restrained Cloud links, got ${cloudMentions}`);
  assert.doesNotMatch(html, /upgrade now|credit card|free trial|limited time/i);
});

test("open-site configures separate Smartlook EU tracking and links to privacy policy", () => {
  assert.match(html, /https:\/\/web-sdk\.smartlook\.com\/recorder\.js/);
  assert.match(
    html,
    /smartlook\('init',\s*'1a6d6e9dc93e9f042857e3f38d333ef210bbd49a',\s*\{\s*region:\s*'eu'\s*\}\)/,
  );
  // Must stay separate from the 23step.com / app.23step.com Smartlook project.
  assert.doesNotMatch(html, /85e640d51e65bfa257ac06ca8556708456a9d8f4/);
  assert.match(html, /href="https:\/\/23step\.com\/privacy#session-recording"/);
});

test("open-site configures separate GA4 stream G-D457M963EZ with production host gating", () => {
  assert.match(
    html,
    /<script\b[^>]*async[^>]*src="https:\/\/www\.googletagmanager\.com\/gtag\/js\?id=G-D457M963EZ"[^>]*><\/script>/,
  );
  assert.match(html, /data-step23-open-ga4="G-D457M963EZ"/);
  assert.match(html, /if\s*\(h !== 'open\.23step\.com'\)/);
  assert.match(html, /window\['ga-disable-G-D457M963EZ'\] = true/);
  assert.match(html, /gtag\('config',\s*'G-D457M963EZ'/);
  assert.match(html, /cookie_domain:\s*'auto'/);
  assert.match(html, /cookie_flags:\s*'SameSite=Lax;Secure'/);
  assert.match(html, /transport_type:\s*'beacon'/);
  // Must stay separate from the 23step.com GA4 web stream.
  assert.doesNotMatch(html, /G-Q87GJ5Y1BY/);
});

test("open-site documents local MCP context sharing with valid interactive tabs", () => {
  assert.match(html, /id="mcp"/);
  assert.match(html, /http:\/\/127\.0\.0\.1:8787\/mcp/);
  assert.match(html, /23step mcp install --global --local all/);
  assert.match(html, /23step mcp-proxy --local/);
  assert.match(html, /antigravity-cli\/settings\.json/);
  assert.match(html, /mcp\(23step-local\/\*\)/);
  assert.match(html, /get_run_summary/);
  assert.match(html, /inspect_step/);
  assert.match(html, /search_run_logs/);
  assert.match(html, /get_step_image/);
  assert.match(html, /mcp__23step-local__get_run_summary/);

  const controls = [...html.matchAll(/aria-controls="([^"]+)"/g)].map((m) => m[1]);
  assert.ok(controls.length >= 10, `expected tab controls, got ${controls.length}`);
  for (const id of controls) {
    assert.ok(html.includes(`id="${id}"`), `missing tabpanel id="${id}"`);
  }
});

test("open-site quickstart exposes AI setup prompt picker with valid local Markdown guides", () => {
  assert.match(html, /data-hero-prompt/);
  assert.match(html, /Let your AI set it up/);
  assert.match(html, /data-hero-copy/);
  assert.match(html, /Copy prompt/);

  const expectedAgents = [
    ["claude-code", "getting-started/claude-code.md", "claude"],
    ["cursor", "getting-started/cursor.md", "cursor"],
    ["codex", "getting-started/codex.md", "codex"],
    ["antigravity", "getting-started/antigravity.md", "antigravity"],
    ["gemini-cli", "getting-started/gemini-cli.md", "gemini"],
    ["copilot", "getting-started/copilot.md", "copilot"],
    ["any", "getting-started.md", "claude cursor codex gemini antigravity copilot"],
  ];

  const sitemap = fs.readFileSync(path.join(root, "sitemap.xml"), "utf8");
  const appJs = fs.readFileSync(path.join(root, "app.js"), "utf8");
  assert.match(appJs, /\[data-hero-prompt\]/);
  assert.match(appJs, /ArrowRight/);
  assert.match(appJs, /navigator\.clipboard\.writeText/);

  for (const [id, relPath, hookArg] of expectedAgents) {
    const fullUrl = `https://open.23step.com/${relPath}`;
    assert.match(html, new RegExp(`data-hero-agent="${id}"`), `missing agent tab: ${id}`);
    assert.match(
      html,
      new RegExp(`data-prompt-url="${fullUrl.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}"`),
      `missing prompt URL for ${id}`,
    );
    assert.match(sitemap, new RegExp(`<loc>${fullUrl.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}</loc>`));

    const guidePath = path.join(root, relPath);
    assert.ok(fs.existsSync(guidePath), `missing markdown guide: ${relPath}`);
    const md = fs.readFileSync(guidePath, "utf8");
    assert.match(md, /127\.0\.0\.1:8787/, `${relPath} should reference local 127.0.0.1:8787`);
    assert.match(md, /--local-server/, `${relPath} should pass --local-server to hooks install`);
    assert.match(md, new RegExp(`--local-server ${hookArg}`), `${relPath} should install hooks for ${hookArg}`);
    assert.match(md, /23step serve/, `${relPath} should explain starting 23step serve`);
    assert.match(md, /## Check that it worked/, `${relPath} should include a verification step`);
    assert.match(md, /Do \*\*not\*\* run `23step login`/i, `${relPath} should keep setup 100% local`);
  }

  // Default rendered prompt text matches the initially selected Claude Code tab.
  assert.match(
    html,
    /<span data-hero-prompt-prefix>Follow <\/span><span class="hero-prompt-url" data-hero-prompt-url>https:\/\/open\.23step\.com\/getting-started\/claude-code\.md<\/span><span data-hero-prompt-suffix> to set up 23step Open locally for Claude Code\.<\/span>/,
  );
});

test("open-site highlights semantic search over multiple harnesses with interactive harness filters", () => {
  assert.match(html, /href="#search"/);
  assert.match(html, /id="search"/);
  assert.match(html, /semantic search over multiple harnesses/i);
  assert.match(html, /data-search-demo/);
  assert.match(html, /data-search-filter="all"/);
  for (const harness of ["claude-code", "cursor", "codex", "antigravity"]) {
    assert.match(html, new RegExp(`data-search-filter="${harness}"`), `missing search filter for ${harness}`);
    assert.match(html, new RegExp(`data-harness="${harness}"`), `missing search hit card for ${harness}`);
  }
  assert.match(html, /harness:claude/);
  assert.match(html, /has:errors/);
  assert.match(html, /has:screenshots/);

  const appJs = fs.readFileSync(path.join(root, "app.js"), "utf8");
  assert.match(appJs, /\[data-search-demo\]/);
  assert.match(appJs, /data-search-filter/);
});

test("open-site highlights accurate opt-in prompt progress bars and calibration signals", () => {
  assert.match(html, /href="#progress"/);
  assert.match(html, /id="progress"/);
  assert.match(html, /accurate progress bars for your prompts/i);
  assert.match(html, /role="progressbar"/);
  assert.match(html, /--progress-bar/);
  assert.match(html, /STEP23_PROGRESS_BAR=1/);
  assert.match(html, /update_steps/);
  assert.match(html, /TodoWrite/);
  assert.match(html, /update_plan/);
  assert.match(html, /Waiting for you/i);
  assert.match(html, /\/app\/settings#live-overlay-settings/);
  assert.match(html, /id="prog-cli"/);
  assert.match(html, /id="prog-ui"/);
});

test("open-site documents AGPLv3 Docker self-hosted server, auth modes, BYOK LastLook, and Cloud Badge Relay without RoboCop", () => {
  assert.match(html, /href="#self-host"/);
  assert.match(html, /id="self-host"/);
  assert.match(html, /https:\/\/github\.com\/23Step\/23step/);
  assert.match(html, /ghcr\.io\/23step\/23step:latest/);
  assert.match(html, /AGPLv3/);
  assert.match(html, /docker-compose\.postgres\.yml/);
  assert.match(html, /STEP23_LOCAL_AUTH=1/);
  assert.match(html, /STEP23_OIDC_ISSUER=/);
  assert.match(html, /STEP23_AUTH_PROXY_HEADER=/);
  assert.match(html, /STEP23_AUTH_PROXY_TRUSTED_CIDRS=/);
  assert.match(html, /GEMINI_API_KEY=/);
  assert.match(html, /STEP23_BADGE_RELAY_KEY=sr_/);
  assert.match(html, /https:\/\/app\.23step\.com\/app\/account#badge-relay/);
  assert.match(html, /23step Self-Hosted/);
  assert.doesNotMatch(html, /robocop/i);
});

function readPngSize(filePath) {
  const buf = fs.readFileSync(filePath);
  assert.equal(buf.subarray(0, 8).toString("hex"), "89504e470d0a1a0a", `invalid PNG signature: ${filePath}`);
  return { width: buf.readUInt32BE(16), height: buf.readUInt32BE(20) };
}

test("open-site ships dedicated open.23step.com emerald brand logo, favicons, manifest, and OG card", () => {
  assert.match(html, /<img src="\.\/23step-open-mark-ui\.png" width="28" height="28"/);
  assert.match(html, /<link rel="icon" href="\.\/favicon\.ico" sizes="32x32"/);
  assert.match(html, /<link rel="icon" type="image\/svg\+xml" href="\.\/favicon\.svg"/);
  assert.match(html, /<link rel="icon" type="image\/png" sizes="32x32" href="\.\/favicon-32\.png"/);
  assert.match(html, /<link rel="icon" type="image\/png" sizes="16x16" href="\.\/favicon-16\.png"/);
  assert.match(html, /<link rel="apple-touch-icon" href="\.\/apple-touch-icon\.png"/);
  assert.match(html, /<link rel="manifest" href="\.\/site\.webmanifest"/);
  assert.match(html, /<meta property="og:image" content="https:\/\/open\.23step\.com\/og-image\.png"/);
  assert.match(html, /<meta property="og:image:width" content="1200"/);
  assert.match(html, /<meta property="og:image:height" content="630"/);
  assert.match(html, /<meta name="twitter:image" content="https:\/\/open\.23step\.com\/og-image\.png"/);

  const expectedPngs = [
    ["23step-open-logo.png", 1024, 1024],
    ["23step-open-mark.png", 1024, 1024],
    ["23step-open-mark-ui.png", 64, 64],
    ["23step-mark-ui.png", 64, 64],
    ["apple-touch-icon.png", 180, 180],
    ["icon-192.png", 192, 192],
    ["icon-512.png", 512, 512],
    ["favicon-32.png", 32, 32],
    ["favicon-16.png", 16, 16],
    ["og-image.png", 1200, 630],
  ];
  for (const [file, width, height] of expectedPngs) {
    const p = path.join(root, file);
    assert.ok(fs.existsSync(p), `missing PNG asset: ${file}`);
    assert.deepEqual(readPngSize(p), { width, height }, `unexpected PNG size for ${file}`);
  }

  // Ensure legacy path 23step-mark-ui.png matches the new emerald mark for cache/external compatibility.
  assert.equal(
    Buffer.compare(
      fs.readFileSync(path.join(root, "23step-open-mark-ui.png")),
      fs.readFileSync(path.join(root, "23step-mark-ui.png")),
    ),
    0,
    "23step-mark-ui.png should match 23step-open-mark-ui.png",
  );

  // Ensure local web UI & self-hosted shared viewer assets match the emerald open.23step.com brand.
  const viewerAssets = path.join(root, "..", "cli", "pkg", "viewer", "assets");
  assert.equal(
    Buffer.compare(
      fs.readFileSync(path.join(root, "23step-open-mark-ui.png")),
      fs.readFileSync(path.join(viewerAssets, "mark.png")),
    ),
    0,
    "cli/pkg/viewer/assets/mark.png should match docs/23step-open-mark-ui.png",
  );
  assert.equal(
    Buffer.compare(
      fs.readFileSync(path.join(root, "favicon-32.png")),
      fs.readFileSync(path.join(viewerAssets, "favicon.png")),
    ),
    0,
    "cli/pkg/viewer/assets/favicon.png should match docs/favicon-32.png",
  );

  const favSvg = fs.readFileSync(path.join(root, "favicon.svg"), "utf8");
  assert.match(favSvg, /#056D57/i);
  assert.match(favSvg, /#14B882/i);
  assert.doesNotMatch(favSvg, /#dff56a/i, "favicon.svg should use the emerald Open palette, not the legacy lime bars");

  const ico = fs.readFileSync(path.join(root, "favicon.ico"));
  assert.equal(ico.readUInt16LE(0), 0);
  assert.equal(ico.readUInt16LE(2), 1);
  assert.equal(ico.readUInt16LE(4), 2, "favicon.ico should bundle 16x16 and 32x32 icons");

  const manifest = JSON.parse(fs.readFileSync(path.join(root, "site.webmanifest"), "utf8"));
  assert.equal(manifest.name, "23step Open");
  assert.ok(Array.isArray(manifest.icons) && manifest.icons.length >= 2);
  for (const icon of manifest.icons) {
    const rel = icon.src.replace(/^\.\//, "");
    assert.ok(fs.existsSync(path.join(root, rel)), `manifest icon missing: ${icon.src}`);
  }
});

test("open-site hero leads with muted live demo video player and places AI prompt under #quickstart", () => {
  const heroMatch = html.match(/<section class="hero">([\s\S]*?)<\/section>/);
  assert.ok(heroMatch, "missing <section class=\"hero\">");
  const heroHtml = heroMatch[1];

  // Keep the manual 5-tab install block and AI setup prompt out of the hero in #quickstart.
  assert.doesNotMatch(heroHtml, /id="quickstart"/);
  assert.doesNotMatch(heroHtml, /class="install-card"/);
  assert.doesNotMatch(heroHtml, /data-hero-prompt/);
  assert.doesNotMatch(heroHtml, /hero-prompt-footnote/);

  const quickstartMatch = html.match(/<section class="section" id="quickstart">([\s\S]*?)<\/section>/);
  assert.ok(quickstartMatch, "missing <section class=\"section\" id=\"quickstart\">");
  const quickstartHtml = quickstartMatch[1];

  // Place the AI setup prompt and footnote under the "Install in 30 seconds" CLI install card.
  const headingIdx = quickstartHtml.indexOf("Install in 30 seconds");
  const installCardIdx = quickstartHtml.indexOf('class="install-card"');
  const promptIdx = quickstartHtml.indexOf("data-hero-prompt");
  const footnoteIdx = quickstartHtml.indexOf("hero-prompt-footnote");
  assert.ok(
    headingIdx > 0 && installCardIdx > headingIdx && promptIdx > installCardIdx && footnoteIdx > promptIdx,
    "expected AI setup prompt and footnote under the Install in 30 seconds CLI install card",
  );
  assert.doesNotMatch(
    quickstartHtml,
    /href="#quickstart"/,
    "quickstart prompt footnote should not self-link back to #quickstart",
  );

  assert.match(heroHtml, /data-hero-video-shell[\s\S]*?data-muted="true"/);
  assert.match(heroHtml, /<video[^>]*data-hero-video[^>]*\bmuted\b/);
  assert.match(heroHtml, /data-video-mute[^>]*aria-label="Unmute video"/);
  assert.match(
    heroHtml,
    /<input[^>]*type="range"[^>]*class="hero-video-volume-slider"[^>]*data-video-volume[^>]*min="0"[^>]*max="100"[^>]*value="0"[^>]*aria-label="Video volume"/,
  );
  assert.match(heroHtml, /src="\.\/23step-open-demo\.mp4"/);
  assert.match(heroHtml, /preload="none"/);
  assert.doesNotMatch(heroHtml, /preload="metadata"/, "hero video must use preload=\"none\" to avoid blocking load/LCP");
  assert.match(
    heroHtml,
    /<img[^>]*class="hero-video-poster"[^>]*data-video-poster[^>]*src="\.\/23step-open-demo-poster\.webp"[^>]*srcset="[^"]*23step-open-demo-poster-640\.webp 640w[^"]*"[^>]*fetchpriority="high"/,
  );
  assert.match(heroHtml, /src="\.\/23step-open-demo\.vtt"/);
  assert.ok(fs.existsSync(path.join(root, "23step-open-demo.mp4")), "missing 23step-open-demo.mp4");
  assert.ok(fs.existsSync(path.join(root, "23step-open-demo-poster.webp")), "missing 23step-open-demo-poster.webp");
  assert.ok(fs.existsSync(path.join(root, "23step-open-demo-poster-640.webp")), "missing 23step-open-demo-poster-640.webp");
  assert.ok(fs.existsSync(path.join(root, "23step-open-demo-poster-960.webp")), "missing 23step-open-demo-poster-960.webp");
  assert.ok(fs.existsSync(path.join(root, "23step-open-demo.vtt")), "missing 23step-open-demo.vtt");

  const appJs = fs.readFileSync(path.join(root, "app.js"), "utf8");
  assert.match(appJs, /\[data-hero-video-shell\]/);
  assert.match(appJs, /\[data-video-play-cover\]/);
  assert.match(appJs, /\[data-video-volume\]/);
  const coverClickMatch = appJs.match(/if\s*\(coverBtn\)\s*\{[\s\S]*?\n\s*\}/);
  assert.ok(coverClickMatch, "missing coverBtn click handler in app.js");
  assert.doesNotMatch(
    coverClickMatch[0],
    /video\.muted\s*=\s*false/,
    "clicking the hero video play cover must keep playback muted by default",
  );

  const css = fs.readFileSync(path.join(root, "styles.css"), "utf8");
  assert.match(css, /@media\s*\(max-width:\s*639px\)/);
  assert.match(css, /\.hero-video-slot\s*\{/);
  assert.match(css, /\.hero-video-controls\s*\{/);
  assert.match(css, /\.hero-video-volume\s*\{/);
  assert.match(css, /\.hero-video-volume-slider\s*\{/);
  assert.match(css, /\.hero-video-poster\s*\{/);
});

test("open-site defers Smartlook, preloads responsive LCP poster, and defers app.js", () => {
  const headMatch = html.match(/<head>([\s\S]*?)<\/head>/i);
  assert.ok(headMatch, "missing <head>");
  const head = headMatch[1];

  assert.match(
    head,
    /<link[^>]*rel="preload"[^>]*as="image"[^>]*href="\.\/23step-open-demo-poster\.webp"[^>]*imagesrcset="[^"]*23step-open-demo-poster-640\.webp 640w[^"]*"[^>]*fetchpriority="high"/,
  );
  assert.match(head, /requestIdleCallback/, "Smartlook should be deferred via requestIdleCallback");
  assert.match(head, /addEventListener\('load',\s*onLoad/, "Smartlook should wait for window load");
  assert.match(html, /<script src="\.\/app\.js" defer><\/script>/);
});

test("open-site navbar renders logo-only brand link while preserving 23step Cloud link", () => {
  const headerMatch = html.match(/<header class="site-header">([\s\S]*?)<\/header>/);
  assert.ok(headerMatch, "missing <header class=\"site-header\">");
  const headerHtml = headerMatch[1];

  const brandMatch = headerHtml.match(/<a class="brand"[^>]*>([\s\S]*?)<\/a>/);
  assert.ok(brandMatch, "missing <a class=\"brand\"> in navbar");
  const brandHtml = brandMatch[1];
  assert.match(brandHtml, /<img src="\.\/23step-open-mark-ui\.png" width="28" height="28" alt="" \/>/);
  assert.doesNotMatch(brandHtml, /<span>23step<\/span>/, "navbar brand should not show 23step wordmark text");
  assert.doesNotMatch(brandHtml, /brand-badge|>Open</, "navbar brand should not show Open badge text");
  assert.match(headerHtml, /href="https:\/\/23step\.com"[^>]*class="cloud-subtle"[^>]*>23step Cloud ↗<\/a>/);
});

test("open-site documents Watchtower security, presets, local proxy, and MIT 23step-scanner", () => {
  assert.match(html, /href="#watchtower"/);
  assert.match(html, /id="watchtower"/);
  assert.match(html, /https:\/\/github\.com\/23Step\/23step-scanner/);
  assert.match(html, /security_gate/);
  assert.match(html, /23step watchtower proxy/);
  assert.match(html, /23step watchtower mcp-wrap/);
  assert.match(html, /23step watchtower scan-local/);
  assert.match(html, /23step watchtower presets/);
  assert.match(html, /Approve once/);
  assert.match(html, /Downvote/);
  assert.match(html, /Upvote/);
  for (const id of ["wt-policy", "wt-proxy", "wt-inventory", "wt-scanner"]) {
    assert.match(html, new RegExp(`aria-controls="${id}"`), `missing Watchtower tab control: ${id}`);
    assert.match(html, new RegExp(`id="${id}"`), `missing Watchtower tabpanel: ${id}`);
  }

  // Hero includes Copy 1 headline + UI E interactive Watchtower preset sandbox + Live demo toggle.
  assert.match(html, /See what your AI agent did\./);
  assert.match(html, /Guard every command, MCP call, and run locally\./);
  assert.match(html, /data-hero-sandbox/);
  for (const preset of ["off", "relaxed", "balanced", "strict"]) {
    assert.match(html, new RegExp(`data-hero-preset="${preset}"`), `missing hero preset button: ${preset}`);
  }
  assert.match(html, /aria-controls="hero-panel-sandbox"/);
  assert.match(html, /aria-controls="hero-panel-video"/);
  const appJs = fs.readFileSync(path.join(root, "app.js"), "utf8");
  assert.match(appJs, /initHeroSandbox/);
});

test("open-site replaces above-the-fold trust strip with interactive Option C scenario switcher and preserves trust guarantees under #storage", () => {
  const heroEnd = html.indexOf("</section>", html.indexOf('<section class="hero">'));
  const quickstartStart = html.indexOf('<section class="section" id="quickstart">');
  assert.ok(heroEnd > 0 && quickstartStart > heroEnd, "expected hero before #quickstart");
  const betweenHeroAndQuickstart = html.slice(heroEnd, quickstartStart);

  assert.match(betweenHeroAndQuickstart, /data-scenario-strip/);
  assert.match(betweenHeroAndQuickstart, /Pick a daily annoyance/);
  assert.doesNotMatch(
    betweenHeroAndQuickstart,
    /Loopback by default|Private 0700 \/ 0600 storage|Signed &amp; verifiable/,
    "dry infrastructure trust strip should not occupy above-the-fold space between hero and quickstart",
  );

  for (const id of ["limit", "spinners", "steer", "search"]) {
    assert.match(
      betweenHeroAndQuickstart,
      new RegExp(`data-scenario-tab="${id}"`),
      `missing scenario tab: ${id}`,
    );
    assert.match(
      betweenHeroAndQuickstart,
      new RegExp(`aria-controls="scenario-${id}"`),
      `missing scenario aria-controls: scenario-${id}`,
    );
    assert.match(
      betweenHeroAndQuickstart,
      new RegExp(`id="scenario-${id}"[^>]*data-scenario-panel="${id}"`),
      `missing scenario tabpanel: scenario-${id}`,
    );
  }

  const storageMatch = html.match(/<section class="section" id="storage">([\s\S]*?)<\/section>/);
  assert.ok(storageMatch, "missing #storage section");
  const storageHtml = storageMatch[1];
  assert.match(storageHtml, /storage-trust-strip/);
  assert.match(storageHtml, /Loopback by default/);
  assert.match(storageHtml, /Private 0700 \/ 0600 storage/);
  assert.match(storageHtml, /Signed &amp; verifiable/);
  assert.match(storageHtml, /15 MB, zero dependencies/);

  const appJs = fs.readFileSync(path.join(root, "app.js"), "utf8");
  assert.match(appJs, /initScenarioStrip/);
  assert.match(appJs, /\[data-scenario-strip\]/);
});

function findOpenSiteChrome() {
  const isFile = (p) => {
    try {
      return Boolean(p) && fs.statSync(p).isFile();
    } catch {
      return false;
    }
  };
  if (isFile(process.env.CHROME_BIN)) return process.env.CHROME_BIN;
  if (process.platform === "darwin") {
    for (const cand of [
      "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
      "/Applications/Chromium.app/Contents/MacOS/Chromium",
    ]) {
      if (isFile(cand)) return cand;
    }
  }
  for (const dir of (process.env.PATH || "").split(path.delimiter).filter(Boolean)) {
    for (const bin of ["chrome-headless-shell", "google-chrome", "google-chrome-stable", "chromium", "chromium-browser"]) {
      const p = path.join(dir, bin);
      if (isFile(p)) return p;
    }
  }
  return "";
}

test("open-site Watchtower hero preset sandbox and feature tabs work interactively in headless Chrome", async (t) => {
  const chromeBin = findOpenSiteChrome();
  if (!chromeBin) {
    t.skip("headless Chrome not available");
    return;
  }

  const mime = {
    ".html": "text/html; charset=utf-8",
    ".css": "text/css; charset=utf-8",
    ".js": "application/javascript; charset=utf-8",
    ".svg": "image/svg+xml",
    ".png": "image/png",
    ".webp": "image/webp",
    ".ico": "image/x-icon",
    ".woff2": "font/woff2",
  };
  const server = http.createServer((req, res) => {
    const cleanPath = (req.url || "/").split("?")[0];
    const rel = cleanPath === "/" ? "index.html" : cleanPath.replace(/^\/+/, "");
    const abs = path.resolve(root, rel);
    if (!abs.startsWith(root) || !fs.existsSync(abs) || fs.statSync(abs).isDirectory()) {
      res.writeHead(404);
      res.end("not found");
      return;
    }
    res.writeHead(200, { "Content-Type": mime[path.extname(abs)] || "application/octet-stream" });
    fs.createReadStream(abs).pipe(res);
  });
  await new Promise((r) => server.listen(0, "127.0.0.1", r));
  const { port } = server.address();
  const baseUrl = `http://127.0.0.1:${port}/`;

  const userDataDir = fs.mkdtempSync(path.join(os.tmpdir(), "s23-open-site-"));
  const isShell = /headless[-_]shell/i.test(path.basename(chromeBin));
  const args = [
    ...(isShell ? [] : ["--headless=new"]),
    ...(process.platform === "darwin" && !isShell ? ["--window-position=-32000,-32000"] : []),
    "--no-sandbox",
    "--disable-gpu",
    "--disable-dev-shm-usage",
    "--remote-debugging-address=127.0.0.1",
    "--remote-debugging-port=0",
    `--user-data-dir=${userDataDir}`,
    baseUrl,
  ];
  const chrome = spawn(chromeBin, args, { stdio: ["ignore", "pipe", "pipe"] });
  let stderr = "";
  chrome.stderr.on("data", (d) => {
    stderr += d.toString();
  });

  let ws = null;
  let msgId = 0;
  try {
    let wsUrl = "";
    const deadline = Date.now() + 12000;
    while (Date.now() < deadline && !wsUrl) {
      const m = stderr.match(/DevTools listening on (ws:\/\/[^\s]+)/);
      if (m) {
        const dp = new URL(m[1]).port;
        try {
          const list = await (await fetch(`http://127.0.0.1:${dp}/json/list`)).json();
          const page = list.find((x) => x.type === "page" && x.webSocketDebuggerUrl);
          if (page) wsUrl = page.webSocketDebuggerUrl;
        } catch {}
      }
      if (!wsUrl) await new Promise((r) => setTimeout(r, 100));
    }
    assert.ok(wsUrl, `Chrome DevTools URL not found; stderr=${stderr}`);

    ws = new WebSocket(wsUrl);
    await new Promise((res, rej) => {
      ws.addEventListener("open", res, { once: true });
      ws.addEventListener("error", rej, { once: true });
    });

    const send = (method, params = {}) =>
      new Promise((resolve, reject) => {
        const id = ++msgId;
        const onMsg = (ev) => {
          const msg = JSON.parse(ev.data);
          if (msg.id !== id) return;
          ws.removeEventListener("message", onMsg);
          if (msg.error) reject(new Error(msg.error.message));
          else resolve(msg.result);
        };
        ws.addEventListener("message", onMsg);
        ws.send(JSON.stringify({ id, method, params }));
      });
    const evalJS = async (expression) => {
      const res = await send("Runtime.evaluate", { expression, returnByValue: true, awaitPromise: true });
      if (res.exceptionDetails) throw new Error(res.exceptionDetails.text || "JS exception");
      return res.result?.value;
    };

    // Wait for page load + app.js initialization.
    for (let i = 0; i < 40; i++) {
      const ready = await evalJS(`document.readyState === 'complete' && Boolean(document.querySelector('[data-hero-sandbox]'))`);
      if (ready) break;
      await new Promise((r) => setTimeout(r, 100));
    }

    const result = await evalJS(`(() => {
      const toGtagCalls = (dl) =>
        (dl || [])
          .filter((e) => e && typeof e.length === 'number')
          .map((e) => Array.from(e));
      const initialGa4Disabled = window['ga-disable-G-D457M963EZ'] === true;
      const initialGa4Enabled = window.__step23OpenGa4Enabled;
      const initialGtagCalls = toGtagCalls(window.dataLayer);
      const collectRequests = (performance.getEntriesByType('resource') || [])
        .map((r) => r.name || '')
        .filter((u) => u.includes('google-analytics.com'));
      const tracked = [];
      window.addEventListener('step23open:track', (ev) => tracked.push(ev.detail));

      const rows = ['shell', 'mcp-dlp', 'mcp-pin', 'domain'];
      const presets = ['off', 'relaxed', 'balanced', 'strict'];
      const verdicts = {};
      for (const p of presets) {
        const btn = document.querySelector('[data-hero-preset="' + p + '"]');
        btn && btn.click();
        verdicts[p] = {
          readout: document.querySelector('[data-hero-preset-readout]')?.textContent.trim(),
          pressed: btn?.getAttribute('aria-pressed'),
          rows: Object.fromEntries(rows.map((r) => [r, document.querySelector('[data-sandbox-row="' + r + '"] [data-sandbox-badge]')?.textContent.trim()]))
        };
      }
      const videoTab = document.querySelector('[data-hero-view="video"]');
      const sandboxTab = document.querySelector('[data-hero-view="sandbox"]');
      videoTab && videoTab.click();
      const videoVisible = !document.querySelector('[data-hero-video-panel]')?.hidden;
      sandboxTab && sandboxTab.click();
      const sandboxVisible = !document.querySelector('[data-hero-sandbox]')?.hidden;

      const wtTabs = ['wt-policy', 'wt-proxy', 'wt-inventory', 'wt-scanner'];
      const tabStates = {};
      for (const tid of wtTabs) {
        const tbtn = document.querySelector('[role="tab"][aria-controls="' + tid + '"]');
        tbtn && tbtn.click();
        tabStates[tid] = {
          selected: tbtn?.getAttribute('aria-selected'),
          visible: !document.getElementById(tid)?.hidden
        };
      }

      // Simulate production host flag to confirm gtag('event', ...) dispatch works cleanly.
      window.__step23OpenGa4Enabled = true;
      document.querySelector('[data-hero-preset="strict"]')?.click();
      const afterGtagCalls = toGtagCalls(window.dataLayer);

      return {
        verdicts,
        videoVisible,
        sandboxVisible,
        tabStates,
        initialGa4Disabled,
        initialGa4Enabled,
        initialGtagCalls,
        collectRequests,
        tracked,
        afterGtagCalls,
      };
    })()`);

    assert.equal(result.initialGa4Disabled, true, "GA4 must be disabled on 127.0.0.1");
    assert.equal(result.initialGa4Enabled, false, "__step23OpenGa4Enabled must be false on 127.0.0.1");
    assert.deepEqual(result.initialGtagCalls, [], "GA4 must not issue gtag() calls on 127.0.0.1");
    assert.deepEqual(result.collectRequests, [], "GA4 must not send collect requests on 127.0.0.1");
    assert.ok(result.tracked.some((e) => e.name === "hero_preset_select" && e.params?.preset === "strict"));
    assert.ok(result.tracked.some((e) => e.name === "hero_view_switch" && e.params?.view === "video"));
    assert.ok(result.tracked.some((e) => e.name === "install_tab_select" && e.params?.tab === "wt-policy"));
    const gaPresetEvent = result.afterGtagCalls.find((e) => e[0] === "event" && e[1] === "hero_preset_select");
    assert.ok(gaPresetEvent, `expected hero_preset_select pushed to dataLayer, got ${JSON.stringify(result.afterGtagCalls)}`);
    assert.equal(gaPresetEvent[2]?.preset, "strict");
    assert.equal(gaPresetEvent[2]?.transport_type, "beacon");

    assert.deepEqual(result.verdicts.off.rows, { shell: "PASSIVE", "mcp-dlp": "PASSIVE", "mcp-pin": "PASSIVE", domain: "PASSIVE" });
    assert.deepEqual(result.verdicts.relaxed.rows, { shell: "ASK", "mcp-dlp": "ASK", "mcp-pin": "ASK", domain: "ASK" });
    assert.deepEqual(result.verdicts.balanced.rows, { shell: "ASK", "mcp-dlp": "DENY", "mcp-pin": "ASK", domain: "DENY" });
    assert.deepEqual(result.verdicts.strict.rows, { shell: "DENY", "mcp-dlp": "DENY", "mcp-pin": "DENY", domain: "DENY" });
    for (const p of ["off", "relaxed", "balanced", "strict"]) {
      assert.equal(result.verdicts[p].readout, p);
      assert.equal(result.verdicts[p].pressed, "true");
    }
    assert.equal(result.videoVisible, true);
    assert.equal(result.sandboxVisible, true);
    for (const tid of ["wt-policy", "wt-proxy", "wt-inventory", "wt-scanner"]) {
      assert.deepEqual(result.tabStates[tid], { selected: "true", visible: true }, `Watchtower tab ${tid} failed`);
    }
  } finally {
    try {
      ws?.close();
    } catch {}
    chrome.kill("SIGKILL");
    await new Promise((r) => server.close(r));
    try {
      fs.rmSync(userDataDir, { recursive: true, force: true, maxRetries: 10, retryDelay: 100 });
    } catch {}
  }
});
