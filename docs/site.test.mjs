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
