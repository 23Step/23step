import assert from "node:assert/strict";
import fs from "node:fs";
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

test("open-site documents local MCP context sharing with valid interactive tabs", () => {
  assert.match(html, /id="mcp"/);
  assert.match(html, /http:\/\/127\.0\.0\.1:8787\/mcp/);
  assert.match(html, /23step mcp install --global --local all/);
  assert.match(html, /23step mcp-proxy --local/);
  assert.match(html, /get_run_summary/);
  assert.match(html, /inspect_step/);
  assert.match(html, /search_run_logs/);
  assert.match(html, /get_step_image/);

  const controls = [...html.matchAll(/aria-controls="([^"]+)"/g)].map((m) => m[1]);
  assert.ok(controls.length >= 10, `expected tab controls, got ${controls.length}`);
  for (const id of controls) {
    assert.ok(html.includes(`id="${id}"`), `missing tabpanel id="${id}"`);
  }
});

test("open-site hero exposes AI setup prompt picker with valid local Markdown guides", () => {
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
    ["any", "getting-started.md", "claude cursor codex gemini antigravity"],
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

test("open-site documents AGPLv3 Docker self-hosted server, auth modes, BYOK Catch, and Cloud Badge Relay without RoboCop", () => {
  assert.match(html, /href="#self-host"/);
  assert.match(html, /id="self-host"/);
  assert.match(html, /https:\/\/github\.com\/23Step\/23step-server/);
  assert.match(html, /ghcr\.io\/23step\/23step-server:latest/);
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
