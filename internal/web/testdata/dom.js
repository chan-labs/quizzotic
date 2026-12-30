// A small fake DOM for the script tests: a tree, bubbling events, focus, the
// few selectors the scripts use and enough of an HTML parser for a preview. No
// dependencies.
"use strict";

const VOID = ["br", "img", "input", "source"];

class Node {
  constructor(doc, tag) {
    this.ownerDocument = doc;
    this.tagName = tag.toUpperCase();
    this.attrs = {};
    this.children = [];
    this.parentNode = null;
    this.listeners = {};
    this.text = "";
    this.value = "";
    this.selectionEnd = 0;
    if (tag === "template") this.content = new Node(doc, "fragment");
  }
  get isConnected() {
    for (let n = this; n; n = n.parentNode) if (n === this.ownerDocument.body) return true;
    return false;
  }
  get textContent() { return this.text + this.children.map((c) => c.textContent).join(""); }
  set textContent(v) { this.replaceChildren(); this.text = String(v); }
  set innerHTML(html) { parse(this.content || this, html); }
  get className() { return this.attrs.class || ""; }
  set className(v) { this.attrs.class = v; }
  get classList() { return { contains: (c) => this.className.split(" ").includes(c) }; }
  get id() { return this.attrs.id; }
  set id(v) { this.attrs.id = v; }
  get type() { return this.attrs.type || (this.tagName === "INPUT" ? "text" : ""); }
  set type(v) { this.attrs.type = v; }
  get title() { return this.attrs.title || ""; }
  set title(v) { this.attrs.title = v; }
  get alt() { return this.attrs.alt || ""; }
  set alt(v) { this.attrs.alt = v; }
  get src() { return this.attrs.src || ""; }
  set src(v) { this.attrs.src = v; }
  setAttribute(n, v) { this.attrs[n] = String(v); }
  getAttribute(n) { return n in this.attrs ? this.attrs[n] : null; }
  hasAttribute(n) { return n in this.attrs; }
  removeAttribute(n) { delete this.attrs[n]; }

  remove() {
    const p = this.parentNode;
    if (!p) return;
    // As in a browser, focus is lost with the element that held it.
    if (this.contains(this.ownerDocument.activeElement)) this.ownerDocument.activeElement = this.ownerDocument.body;
    p.children.splice(p.children.indexOf(this), 1);
    this.parentNode = null;
  }
  insert(nodes, at) {
    nodes.forEach((n) => {
      if (n.tagName === "FRAGMENT") return this.insert(n.children.slice(), at++);
      n.remove();
      this.children.splice(at++, 0, n);
      n.parentNode = this;
    });
  }
  appendChild(n) { this.insert([n], this.children.length); return n; }
  replaceChildren(...nodes) {
    this.children.slice().forEach((c) => c.remove());
    this.text = "";
    this.insert(nodes, 0);
  }
  replaceWith(n) {
    const p = this.parentNode, at = p.children.indexOf(this);
    this.remove();
    p.insert([n], at);
  }
  after(n) {
    n.remove();
    this.parentNode.insert([n], this.parentNode.children.indexOf(this) + 1);
  }
  contains(n) {
    for (; n; n = n.parentNode) if (n === this) return true;
    return false;
  }
  focus() {
    this.ownerDocument.activeElement = this;
    this.dispatchEvent({ type: "focus" });
  }
  setRangeText(t, from, to) {
    this.value = this.value.slice(0, from) + t + this.value.slice(to);
    this.selectionEnd = from + t.length;
  }
  scrollIntoView() {}
  click() { this.dispatchEvent({ type: "click", bubbles: true }); }

  addEventListener(type, f) { (this.listeners[type] = this.listeners[type] || []).push(f); }
  dispatchEvent(e) {
    if (!e.target) e.target = this;
    e.preventDefault = e.preventDefault || (() => { e.defaultPrevented = true; });
    for (let n = this; n; n = e.bubbles ? n.parentNode || (n === this.ownerDocument.body ? this.ownerDocument : null) : null) {
      (n.listeners[e.type] || []).forEach((f) => f(e));
    }
    return e;
  }

  matches(selector) {
    return selector.split(",").some((s) => {
      const parts = s.trim().split(/\s+/);
      if (!simple(this, parts.pop())) return false;
      let n = this.parentNode;
      while (parts.length && n) {
        if (simple(n, parts[parts.length - 1])) parts.pop();
        n = n.parentNode;
      }
      return !parts.length;
    });
  }
  querySelectorAll(selector) {
    const found = [];
    const walk = (n) => n.children.forEach((c) => { if (c.matches(selector)) found.push(c); walk(c); });
    walk(this);
    return found;
  }
  querySelector(selector) { return this.querySelectorAll(selector)[0] || null; }
  closest(selector) {
    for (let n = this; n; n = n.parentNode) if (n.matches(selector)) return n;
    return null;
  }
}

// simple matches one compound selector: tag, .class, [a="v"] and :not(.class).
function simple(node, s) {
  const m = /^([a-z]*)((?:\.[\w-]+)*)(?:\[(\w+)="([^"]*)"\])?(?::not\(\.([\w-]+)\))?$/.exec(s);
  if (!m) throw new Error("selector " + s);
  const [, tag, classes, attr, value, not] = m;
  return (!tag || node.tagName === tag.toUpperCase()) &&
    classes.split(".").filter(Boolean).every((c) => node.classList.contains(c)) &&
    (!attr || node.getAttribute(attr) === value) &&
    (!not || !node.classList.contains(not));
}

// parse fills root from html with quoted attributes and closed tags.
function parse(root, html) {
  root.replaceChildren();
  let open = root;
  const unescape = (v) => v.replace(/&quot;/g, '"').replace(/&lt;/g, "<").replace(/&amp;/g, "&");
  for (const [token, close, tag, attrs, text] of html.matchAll(/<(\/?)([a-z]+)([^>]*)>|([^<]+)/g)) {
    if (text) {
      open.text += unescape(text);
    } else if (close) {
      open = open.parentNode;
    } else {
      const el = new Node(root.ownerDocument, tag);
      for (const [, name, value] of attrs.matchAll(/([\w-]+)(?:="([^"]*)")?/g)) el.attrs[name] = unescape(value || "");
      open.appendChild(el);
      if (!VOID.includes(tag)) open = el;
    }
  }
}

// page is an empty document whose body holds html.
exports.page = function (html) {
  const doc = { listeners: {} };
  doc.body = new Node(doc, "body");
  doc.activeElement = doc.body;
  doc.createElement = (tag) => new Node(doc, tag);
  doc.addEventListener = (type, f) => { (doc.listeners[type] = doc.listeners[type] || []).push(f); };
  doc.getElementById = (id) => find(doc.body, id);
  doc.querySelector = (s) => doc.body.querySelector(s);
  parse(doc.body, html);
  return doc;
};

function find(node, id) {
  for (const c of node.children) {
    if (c.id === id) return c;
    const in_ = find(c, id);
    if (in_) return in_;
  }
  return null;
}

// clock is a fake setTimeout: tick(ms) runs what falls due.
exports.clock = function () {
  let now = 0, next = 0;
  const timers = new Map();
  return {
    setTimeout: (f, ms) => { timers.set(++next, { f, at: now + ms }); return next; },
    clearTimeout: (id) => { timers.delete(id); },
    tick(ms) {
      const end = now + ms;
      for (;;) {
        const due = [...timers].filter(([, t]) => t.at <= end).sort((a, b) => a[1].at - b[1].at)[0];
        if (!due) break;
        timers.delete(due[0]);
        now = due[1].at;
        due[1].f();
      }
      now = end;
    },
  };
};
