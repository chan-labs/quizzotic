// Runs static/images.js against a minimal fake DOM. No dependencies: only
// Node's built-in vm and assert. Usage: node images.js path/to/images.js
"use strict";
const fs = require("fs");
const vm = require("vm");
const assert = require("assert");

const src = fs.readFileSync(process.argv[2], "utf8");

function element(tag) {
  const el = {
    tagName: tag.toUpperCase(), attrs: {}, listeners: {}, isConnected: true, parentNode: null,
    setAttribute: (n, v) => { el.attrs[n] = String(v); },
    getAttribute: (n) => (n in el.attrs ? el.attrs[n] : null),
    addEventListener: (n, f) => { el.listeners[n] = f; },
    remove: () => { el.isConnected = false; },
    after: (x) => { el.next = x; },
    replaceWith: (x) => { el.isConnected = false; el.replaced = x; },
    closest: () => null,
    querySelector: () => null,
    classList: { contains: (c) => c === el.className },
  };
  return el;
}

const file = (n) => "/api/v1/images/g" + n + "/content";

// gif is an animated image whose file or still has already failed to load when
// broken is set.
function gif(n, broken) {
  const img = element("img");
  img.className = "qz-image";
  img.alt = "gif " + n;
  img.attrs = { src: file(n), "data-still": file(n) + "?still=true" };
  img.complete = true;
  img.naturalWidth = broken ? 0 : 10;
  return img;
}

// run loads the script over imgs. probes are the loads it has asked for and
// timers the waits it has started.
function run(imgs, reduced) {
  const probes = [], timers = [];
  const main = element("main");
  main.querySelectorAll = () => imgs.filter((i) => i.isConnected);
  const document = { querySelector: () => main, createElement: element };
  function Image() {
    const probe = {};
    Object.defineProperty(probe, "src", { set: (u) => { probe.url = u; probes.push(probe); } });
    return probe;
  }
  const window = { matchMedia: () => ({ matches: reduced, addEventListener() {} }) };
  vm.runInNewContext(src, { document, window, Image, setTimeout: (f, ms) => timers.push({ f, ms }) });
  return { probes, timers, main };
}

// Stills the server had no room for are loaded one at a time, and one that
// failed holds up no other.
{
  const imgs = [gif(1, true), gif(2, true), gif(3, true)];
  const { probes, timers } = run(imgs, true);
  assert.deepStrictEqual(probes.map((p) => p.url), [file(1) + "?still=true"], "one load at a time");
  probes[0].onerror();
  assert.strictEqual(timers.length, 1, "a failed still waits");
  assert.strictEqual(probes[1].url, file(2) + "?still=true", "and the next one loads meanwhile");
  probes[1].onload();
  assert.strictEqual(imgs[1].attrs.src, file(2) + "?still=true");
  probes[2].onload();
  timers[0].f();
  assert.strictEqual(probes[3].url, file(1) + "?still=true", "then it is tried again");
  probes[3].onload();
  assert.strictEqual(imgs[0].attrs.src, file(1) + "?still=true");
  assert.ok(imgs.every((i) => i.isConnected));
}

// A still that keeps failing becomes its alt text, with no button.
{
  const img = gif(1, true);
  const { probes, timers } = run([img], true);
  for (let i = 0; i < probes.length && i < 20; i++) {
    probes[i].onerror();
    if (timers[i]) timers[i].f();
  }
  assert.ok(probes.length > 1 && probes.length < 10, "a few tries: " + probes.length);
  assert.strictEqual(img.replaced.textContent, "gif 1");
  assert.strictEqual(img.next.isConnected, false, "the button goes");
}

// Pause and Play switch between the file and its first frame.
{
  const img = gif(1, false);
  const { probes } = run([img], false);
  const button = img.next;
  assert.strictEqual(button.textContent, "Pause");
  assert.strictEqual(button.attrs["aria-label"], "Pause animation: gif 1");
  const click = () => button.listeners.click({ preventDefault() {} });
  click();
  assert.strictEqual(button.textContent, "Play");
  probes[0].onload();
  assert.strictEqual(img.attrs.src, file(1) + "?still=true");
  click();
  probes[1].onload();
  assert.strictEqual(img.attrs.src, file(1));
  // Changing one's mind before the still has loaded leaves it playing.
  click();
  click();
  probes[2].onload();
  probes[3].onload();
  assert.strictEqual(img.attrs.src, file(1));
}

// Under reduced motion the button offers Play, and nothing is loaded.
{
  const img = gif(1, false);
  const { probes } = run([img], true);
  assert.strictEqual(img.next.textContent, "Play");
  assert.strictEqual(probes.length, 0);
}

// An image that is not animated and cannot be loaded shows its alt text.
{
  const img = gif(1, true);
  delete img.attrs["data-still"];
  run([img], false);
  assert.strictEqual(img.replaced.textContent, "gif 1");
}
