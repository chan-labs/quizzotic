// Runs static/image-upload.js against the fake DOM of dom.js. No dependencies.
// Usage: node image-upload.js path/to/image-upload.js
"use strict";
const fs = require("fs");
const vm = require("vm");
const assert = require("assert");
const dom = require("./dom.js");

const src = fs.readFileSync(process.argv[2], "utf8");

const box = (name) => `<div class="image-upload" data-for="${name}" hidden="">` +
  `<input type="file"><ul class="image-queue"></ul></div>`;

function run() {
  const document = dom.page(
    `<header><a id="nav">Today</a></header><form id="problem-form" data-image-max="1000">` +
    `<input type="hidden" name="csrf_token" value="t">` +
    `<textarea name="prompt" id="prompt"></textarea>${box("prompt")}` +
    `<textarea name="reference_answer" id="reference"></textarea>${box("reference_answer")}` +
    `<input type="text" name="source" id="source"><button id="save">Save</button></form>` +
    `<aside id="preview"><p id="shown">preview</p></aside>`);
  const form = document.getElementById("problem-form");
  form.elements = { namedItem: (n) => form.querySelectorAll(`textarea, input`).find((e) => e.attrs.name === n) };
  const prompt = document.getElementById("prompt");
  prompt.value = "typed text";

  const requests = [];
  class XMLHttpRequest {
    constructor() {
      this.status = 0;
      this.responseText = "";
      this.listeners = {};
      const upload = this.uploadListeners = {};
      this.upload = { addEventListener: (n, f) => { upload[n] = f; } };
    }
    open() {}
    setRequestHeader() {}
    addEventListener(n, f) { this.listeners[n] = f; }
    send(file) { this.file = file; requests.push(this); }
    abort() { this.aborted = true; this.listeners.loadend(); }
    progress(loaded, total) { this.uploadListeners.progress({ lengthComputable: true, loaded, total }); }
    sent() { this.uploadListeners.load({}); }
    reply(status, body) {
      this.status = status;
      this.responseText = JSON.stringify(body || {});
      this.listeners.loadend();
    }
  }
  const clock = dom.clock();
  const window = { FormData: true, XMLHttpRequest };
  vm.runInNewContext(src, { document, window, XMLHttpRequest, Event: function (type) { return { type, bubbles: true }; },
    setTimeout: clock.setTimeout, clearTimeout: clock.clearTimeout });

  const t = {
    document, form, prompt, requests, clock,
    items: () => document.body.querySelectorAll(".image-item"),
    buttons: (item) => (item || t.items()[0]).querySelectorAll("button").map((b) => b.textContent),
    click: (label, item) => (item || t.items()[0]).querySelectorAll("button").find((b) => b.textContent === label).click(),
    status: () => t.items()[0].querySelector(".image-status").textContent,
    heard: (role) => document.body.querySelector(`div[role="${role}"]`).children.map((c) => c.textContent),
    pick(n, size) {
      const input = document.body.querySelector('input[type="file"]');
      input.files = Array.from({ length: n || 1 }, () => ({ size: size || 10, name: "a.png" }));
      input.dispatchEvent({ type: "change" });
    },
    save: () => !form.dispatchEvent({ type: "submit" }).defaultPrevented,
    drag(type, target, types, files) {
      const e = { type, bubbles: true, dataTransfer: { types, files: files || [], dropEffect: "unset" } };
      document.getElementById(target).dispatchEvent(e);
      return e;
    },
  };
  return t;
}

// A waiting and a running upload can each be cancelled. The text stays, Save
// works at once and the next upload starts.
{
  const t = run();
  t.pick(3);
  const [running, second, waiting] = t.items();
  assert.deepStrictEqual(t.buttons(running), ["Cancel"]);
  assert.deepStrictEqual(t.buttons(waiting), ["Cancel"]);
  assert.strictEqual(t.save(), false, "not while images are on their way");
  t.click("Cancel", waiting);
  assert.strictEqual(t.requests.length, 1);
  t.click("Cancel", running);
  assert.ok(t.requests[0].aborted);
  assert.strictEqual(t.requests.length, 2, "the next one starts");
  assert.deepStrictEqual(t.items(), [second], "nothing is said of the cancelled ones");
  t.click("Cancel", second);
  t.clock.tick(1e7);
  assert.strictEqual(t.items().length, 0);
  assert.strictEqual(t.requests.length, 2, "cancelled ones are never sent");
  assert.strictEqual(t.prompt.value, "typed text");
  assert.strictEqual(t.save(), true);
}

// An upload is given up when it stops moving, not when it is slow.
{
  const t = run();
  t.pick(1);
  const xhr = t.requests[0];
  for (let i = 1; i <= 100; i++) {
    t.clock.tick(60000);
    xhr.progress(i, 100);
  }
  assert.ok(!xhr.aborted, "slow but moving");
  xhr.sent();
  t.clock.tick(170000);
  assert.ok(!xhr.aborted, "the server has time after the last byte");
  xhr.reply(201, { id: "g1" });
  t.clock.tick(1e7);
  assert.ok(!xhr.aborted);
  assert.ok(t.items()[0].querySelector(".image-alt"));
}
for (const stall of ["never starts", "stops moving", "never answers"]) {
  const t = run();
  t.pick(2);
  const xhr = t.requests[0];
  if (stall !== "never starts") xhr.progress(5, 10);
  if (stall === "never answers") xhr.sent();
  t.clock.tick(stall === "never answers" ? 179000 : 89000);
  // Events that report no movement do not keep it alive.
  if (stall !== "never starts") xhr.progress(5, 10);
  assert.ok(!xhr.aborted, stall);
  t.clock.tick(2000);
  assert.ok(xhr.aborted, stall);
  assert.match(t.status(), /stopped responding/);
  assert.doesNotMatch(t.status(), /delet|removed/);
  assert.deepStrictEqual(t.buttons(), ["Try again", "Dismiss"]);
  assert.strictEqual(t.requests.length, 2, "the next one starts");
  t.click("Cancel", t.items()[1]);
  assert.strictEqual(t.prompt.value, "typed text");
  assert.strictEqual(t.save(), true, stall + ": a failed upload does not stop Save");
}

// The alt text prompt and errors are announced; progress is not.
{
  const t = run();
  t.pick(1);
  t.requests[0].progress(1, 10);
  t.requests[0].progress(2, 10);
  assert.match(t.status(), /20%/);
  assert.strictEqual(t.items()[0].querySelector(".image-status").getAttribute("role"), null);
  assert.deepStrictEqual(t.heard("status"), []);
  assert.deepStrictEqual(t.heard("alert"), []);
  t.requests[0].reply(201, { id: "g1" });
  assert.strictEqual(t.heard("status").length, 1);
  assert.match(t.heard("status")[0], /prompt.*alt text/);
  assert.strictEqual(t.save(), false);
  assert.match(t.heard("alert")[0], /before saving/);
  assert.strictEqual(t.document.activeElement.className, "image-alt");
  t.clock.tick(20000);
  assert.deepStrictEqual(t.heard("alert"), [], "old messages are cleared");
  t.click("Insert image");
  assert.match(t.heard("alert")[0], /alt text/);
  t.clock.tick(20000);
  t.pick(1, 2000);
  assert.match(t.heard("alert")[0], /too large/);
}

// Focus stays with the image after "Try again".
{
  const t = run();
  t.pick(1);
  t.requests[0].reply(503);
  t.items()[0].querySelector("button").focus();
  t.click("Try again");
  assert.strictEqual(t.document.activeElement, t.items()[0]);
  t.requests[1].reply(503);
  assert.strictEqual(t.document.activeElement, t.items()[0], "and when it fails again");
  t.click("Try again");
  t.requests[2].reply(201, { id: "g1" });
  assert.strictEqual(t.document.activeElement.className, "image-alt");
}

// Cancelling does not move where the next image goes in a box nobody has used.
{
  const t = run();
  t.pick(1);
  t.click("Cancel");
  t.pick(1);
  t.requests[1].reply(201, { id: "g2" });
  t.items()[0].querySelector(".image-alt").value = "a chart";
  t.click("Insert image");
  assert.strictEqual(t.prompt.value, "typed text\n\n![a chart](image:g2)");
}

// No drop anywhere on the page lets the browser leave the editor; text and
// links still drop into text boxes.
{
  const t = run();
  const file = [{ size: 10, name: "a.png" }];
  for (const target of ["shown", "nav", "preview", "save", "source"]) {
    const over = t.drag("dragover", target, ["Files"]);
    assert.ok(over.defaultPrevented, target);
    assert.strictEqual(over.dataTransfer.dropEffect, "none", target);
    assert.ok(t.drag("drop", target, ["Files"], file).defaultPrevented, target);
  }
  assert.strictEqual(t.requests.length, 0);
  for (const target of ["shown", "nav", "save"]) {
    assert.ok(t.drag("dragover", target, ["text/plain", "text/uri-list"]).defaultPrevented, target);
    assert.ok(t.drag("drop", target, ["text/uri-list"]).defaultPrevented, target);
  }
  for (const target of ["prompt", "source"]) {
    assert.ok(!t.drag("dragover", target, ["text/plain"]).defaultPrevented, target);
    assert.ok(!t.drag("drop", target, ["text/plain"]).defaultPrevented, target);
  }
  assert.strictEqual(t.drag("dragover", "prompt", ["Files"]).dataTransfer.dropEffect, "copy");
  assert.ok(t.drag("drop", "prompt", ["Files"], file).defaultPrevented);
  assert.strictEqual(t.requests.length, 1);
  assert.strictEqual(t.prompt.value, "typed text");
}
