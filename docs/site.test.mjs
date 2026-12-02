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
