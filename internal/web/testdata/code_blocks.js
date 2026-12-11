// Runs static/code-blocks.js against a minimal fake DOM. No dependencies: only
// Node's built-in vm and assert. Usage: node code_blocks.js path/to/code-blocks.js
"use strict";
const fs = require("fs");
const vm = require("vm");
const assert = require("assert");

const src = fs.readFileSync(process.argv[2], "utf8");

function pre(scrollWidth, clientWidth) {
  const attrs = { tabindex: "0" };
  return {
    scrollWidth, clientWidth, attrs,
    setAttribute: (n, v) => { attrs[n] = v; },
    removeAttribute: (n) => { delete attrs[n]; },
  };
}

const wide = pre(900, 300);
const short = pre(300, 300);
const focused = pre(300, 300);
let blocks = [wide, short, focused];
let resized, mutated;
const observed = new Set();

const document = {
  activeElement: focused,
  querySelector: (sel) => (sel === "main" ? { querySelectorAll: () => blocks } : null),
};
class ResizeObserver {
  constructor(f) { resized = (els) => f(els.map((target) => ({ target }))); }
  observe(el) { observed.add(el); }
  disconnect() { observed.clear(); }
}
class MutationObserver {
  constructor(f) { mutated = f; }
  observe() {}
}
vm.runInNewContext(src, { document, window: { ResizeObserver, MutationObserver }, ResizeObserver, MutationObserver });

assert.deepStrictEqual([...observed], blocks, "every block is watched");
resized(blocks);
assert.strictEqual(wide.attrs.tabindex, "0", "an overflowing block is a tab stop");
assert.ok(!("tabindex" in short.attrs), "a block with nothing to scroll is not");
assert.strictEqual(focused.attrs.tabindex, "0", "the focused block keeps focus");

// A resize swaps which block overflows.
wide.scrollWidth = 300;
short.scrollWidth = 900;
resized([wide, short]);
assert.ok(!("tabindex" in wide.attrs));
assert.strictEqual(short.attrs.tabindex, "0");

// A new preview replaces the blocks.
const fresh = pre(300, 300);
blocks = [fresh];
mutated();
assert.deepStrictEqual([...observed], [fresh], "old blocks are let go, new ones watched");

console.log("ok");
