// Runs static/images.js with static/problem-editor.js against the fake DOM of
// dom.js: a new preview keeps the images already shown. No dependencies.
// Usage: node preview.js path/to/images.js path/to/problem-editor.js
"use strict";
const fs = require("fs");
const vm = require("vm");
const assert = require("assert");
const dom = require("./dom.js");

const file = (n) => `/api/v1/images/${n}/content`;
const gif = (n, alt) => `<picture><source media="(prefers-reduced-motion: reduce)" srcset="${file(n)}?still=true">` +
  `<img class="qz-image" src="${file(n)}" alt="${alt}" data-still="${file(n)}?still=true"></picture>`;
const png = (n, alt) => `<img class="qz-image" src="${file(n)}" alt="${alt}">`;

(async function () {
  const first = gif("gif", "a dot") + `<a href="/x">${gif("linked", "linked")}</a>` + png("gone", "lost") + png("ok", "fine");
  const document = dom.page(
    `<main><form id="problem-form"><input type="hidden" name="csrf_token" value="t"></form>` +
    `<div id="preview">${first}</div></main>`);
  const form = document.getElementById("problem-form");
  form.elements = { csrf_token: { value: "t" } };
  const preview = document.getElementById("preview");
  const probes = [];
  function Image() {
    const probe = {};
    Object.defineProperty(probe, "src", { set: (u) => { probe.url = u; probes.push(probe); } });
    return probe;
  }
  const clock = dom.clock();
  let html = "";
  let changed = () => {};
  function MutationObserver(f) { return { observe: () => { changed = f; } }; }
  const window = { matchMedia: () => ({ matches: false }), fetch: true, MutationObserver };
  const context = vm.createContext({ document, window, Image, MutationObserver, Map, FormData: function () { return []; }, URLSearchParams,
    setTimeout: clock.setTimeout, clearTimeout: clock.clearTimeout,
    fetch: async () => ({ ok: true, text: async () => html }) });
  for (const path of process.argv.slice(2)) vm.runInContext(fs.readFileSync(path, "utf8"), context);
  async function type(next) {
    html = next;
    form.dispatchEvent({ type: "input" });
    clock.tick(300);
    await new Promise((r) => setImmediate(r));
    changed();
  }

  const imgs = () => preview.querySelectorAll("img");
  const [dot, linked, gone, ok] = imgs();
  // The reader pauses the first GIF, and one image fails to load.
  const toggle = preview.querySelector("button");
  toggle.click();
  probes[0].onload();
  assert.strictEqual(dot.getAttribute("src"), file("gif") + "?still=true");
  // images.js listens on main on the way down, so call it there.
  document.querySelector("main").listeners.error.forEach((f) => f({ target: gone }));
  assert.strictEqual(preview.querySelector("span.image-missing").textContent, "lost");

  for (let i = 0; i < 3; i++) {
    await type(`<p>more ${i}</p>` + gif("gif", "a red dot") + `<a href="/x">${gif("linked", "linked")}</a>` +
      png("gone", "lost") + png("ok", "fine"));
    const now = imgs();
    assert.strictEqual(now.length, 3, "the missing image is not asked for again");
    assert.strictEqual(now[0], dot, "the same element");
    assert.strictEqual(now[1], linked);
    assert.strictEqual(now[2], ok);
    assert.strictEqual(dot.getAttribute("src"), file("gif") + "?still=true", "still paused");
    assert.strictEqual(dot.alt, "a red dot");
    assert.deepStrictEqual(preview.querySelectorAll("button").map((b) => b.textContent), ["Play", "Pause"]);
    assert.strictEqual(toggle.getAttribute("aria-label"), "Play animation: a red dot");
    assert.strictEqual(preview.querySelector("span.image-missing").textContent, "lost");
  }
  // A button stays outside a link.
  assert.ok(!preview.querySelector("a button"));
  assert.strictEqual(probes.length, 1, "nothing more was loaded");

  // An image taken out goes; a new one is set up.
  await type(gif("new", "new") + png("ok", "fine"));
  assert.strictEqual(imgs()[1], ok);
  assert.ok(!dot.isConnected);
  assert.deepStrictEqual(preview.querySelectorAll("button").map((b) => b.textContent), ["Pause"]);
})().catch((e) => {
  console.error(e);
  process.exit(1);
});
