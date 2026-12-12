// A small stand-in for the browser's DOM, enough for the desktop's scripts: elements with
// attributes, classes and children, events with capture and bubbling, focus, a simple
// selector engine, windows with history, and iframes with their own windows. Layout is what a
// test sets: an element's _rect (its client rect) and style.display, style.visibility and
// style.pointerEvents. Tests only.
//
// Compare these objects by identity in a predicate (assert.ok(a === b, "…")), never with
// assert.equal or deepEqual: on failure Node inspects both values 1000 levels deep, and the links
// between elements, documents, windows and frames make that walk grow until memory runs out.
"use strict";

const REFLECT = ["id", "href", "src", "title", "target", "rel", "type", "name", "allow"];

function makeEvent(type, init) {
  const e = Object.assign({ bubbles: true, cancelable: true, button: 0, metaKey: false, ctrlKey: false, shiftKey: false, altKey: false }, init || {});
  e.type = type;
  e.defaultPrevented = false;
  e.propagationStopped = false;
  e.immediateStopped = false;
  e.preventDefault = function () { if (this.cancelable) this.defaultPrevented = true; };
  e.stopPropagation = function () { this.propagationStopped = true; };
  e.stopImmediatePropagation = function () { this.propagationStopped = true; this.immediateStopped = true; };
  return e;
}

class Target {
  constructor() { this._listeners = []; }
  addEventListener(type, fn, opt) {
    const capture = opt === true || !!(opt && opt.capture);
    if (!this._listeners.some((l) => l.type === type && l.fn === fn && l.capture === capture)) this._listeners.push({ type, fn, capture });
  }
  removeEventListener(type, fn, opt) {
    const capture = opt === true || !!(opt && opt.capture);
    this._listeners = this._listeners.filter((l) => !(l.type === type && l.fn === fn && l.capture === capture));
  }
  _fire(e, phase) {
    for (const l of this._listeners.slice()) {
      if (l.type !== e.type) continue;
      if (phase === "capture" && !l.capture) continue;
      if (phase === "bubble" && l.capture) continue;
      e.currentTarget = this;
      l.fn.call(this, e);
      if (e.immediateStopped) break;
    }
  }
  // The path is the target's ancestors, its document and the document's window.
  _path() { return [this]; }
  dispatchEvent(e) {
    if (!e.preventDefault) e = makeEvent(e.type, e);
    e.target = this;
    const path = this._path();
    for (let i = path.length - 1; i > 0 && !e.propagationStopped; i--) path[i]._fire(e, "capture");
    if (!e.propagationStopped) this._fire(e, "target");
    if (e.bubbles) for (let i = 1; i < path.length && !e.propagationStopped; i++) path[i]._fire(e, "bubble");
    return !e.defaultPrevented;
  }
}

class Text {
  constructor(doc, text) { this.nodeType = 3; this.ownerDocument = doc; this.parentNode = null; this.data = String(text); }
  get textContent() { return this.data; }
  set textContent(v) { this.data = String(v); }
  remove() { if (this.parentNode) this.parentNode.removeChild(this); }
}

// An element's inline style: properties, and custom properties through setProperty.
class Style {
  setProperty(k, v) { this[k] = String(v); }
  removeProperty(k) { const v = this[k]; delete this[k]; return v == null ? "" : v; }
  getPropertyValue(k) { return this[k] == null ? "" : this[k]; }
}

class ClassList {
  constructor(el) { this.el = el; }
  _get() { return this.el.className.split(/\s+/).filter(Boolean); }
  _set(list) { this.el.className = list.join(" "); }
  contains(c) { return this._get().includes(c); }
  add(...cs) { const l = this._get(); cs.forEach((c) => { if (!l.includes(c)) l.push(c); }); this._set(l); }
  remove(...cs) { this._set(this._get().filter((c) => !cs.includes(c))); }
  toggle(c, force) {
    const on = force === undefined ? !this.contains(c) : !!force;
    if (on) this.add(c); else this.remove(c);
    return on;
  }
}

class Element extends Target {
  constructor(doc, tag) {
    super();
    this.nodeType = 1;
    this.ownerDocument = doc;
    this.localName = tag.toLowerCase();
    this.tagName = tag.toUpperCase();
    this.childNodes = [];
    this.parentNode = null;
    this.attributes = new Map();
    this.style = new Style();
    this.scrollTop = 0;
    this.classList = new ClassList(this);
    this.open = false; // <details>
    this._window = null;
  }
  get className() { return this.getAttribute("class") || ""; }
  set className(v) { this.setAttribute("class", v); }
  get hidden() { return this.hasAttribute("hidden"); }
  set hidden(v) { if (v) this.setAttribute("hidden", ""); else this.removeAttribute("hidden"); }
  get inert() { return this.hasAttribute("inert"); }
  get disabled() { return this.hasAttribute("disabled"); }
  set disabled(v) { if (v) this.setAttribute("disabled", ""); else this.removeAttribute("disabled"); }
  setAttribute(k, v) { this.attributes.set(k, String(v)); }
  getAttribute(k) { return this.attributes.has(k) ? this.attributes.get(k) : null; }
  hasAttribute(k) { return this.attributes.has(k); }
  removeAttribute(k) { this.attributes.delete(k); }
  get children() { return this.childNodes.filter((n) => n.nodeType === 1); }
  get firstChild() { return this.childNodes[0] || null; }
  get textContent() { return this.childNodes.map((n) => n.textContent).join(""); }
  set textContent(v) {
    this.childNodes.forEach((n) => { n.parentNode = null; });
    this.childNodes = v === "" || v == null ? [] : [new Text(this.ownerDocument, v)];
    this.childNodes.forEach((n) => { n.parentNode = this; });
  }
  appendChild(n) {
    if (n.parentNode) n.parentNode.removeChild(n);
    n.parentNode = this;
    this.childNodes.push(n);
    if (n.localName === "iframe") n.contentWindow; // a frame gets its window when it is inserted
    return n;
  }
  insertBefore(n, ref) {
    if (!ref) return this.appendChild(n);
    if (n.parentNode) n.parentNode.removeChild(n);
    n.parentNode = this;
    this.childNodes.splice(this.childNodes.indexOf(ref), 0, n);
    return n;
  }
  removeChild(n) {
    const i = this.childNodes.indexOf(n);
    if (i >= 0) this.childNodes.splice(i, 1);
    n.parentNode = null;
    const doc = this.ownerDocument;
    if (doc.activeElement && (doc.activeElement === n || (n.contains && n.contains(doc.activeElement)))) doc.activeElement = doc.body;
    return n;
  }
  remove() { if (this.parentNode) this.parentNode.removeChild(this); }
  replaceChildren(...nodes) {
    this.childNodes.slice().forEach((n) => this.removeChild(n));
    nodes.forEach((n) => this.appendChild(typeof n === "string" ? new Text(this.ownerDocument, n) : n));
  }
  contains(n) {
    for (let x = n; x; x = x.parentNode) if (x === this) return true;
    return false;
  }
  get isConnected() {
    let x = this;
    while (x.parentNode) x = x.parentNode;
    return x === this.ownerDocument;
  }
  _path() {
    const path = [];
    for (let x = this; x; x = x.parentNode) path.push(x);
    const doc = this.ownerDocument;
    if (path[path.length - 1] === doc && doc.defaultView) path.push(doc.defaultView);
    return path;
  }
  focus() { this.ownerDocument.activeElement = this; }
  blur() { if (this.ownerDocument.activeElement === this) this.ownerDocument.activeElement = this.ownerDocument.body; }
  click(init) { return this.dispatchEvent(makeEvent("click", init)); }
  getClientRects() {
    for (let x = this; x && x.nodeType === 1; x = x.parentNode) if (x.hidden || x.style.display === "none") return [];
    return [{}];
  }
  // The rect a test gave the element (_rect: left, top, width, height), none when it is not laid out.
  getBoundingClientRect() {
    const r = this.getClientRects().length && this._rect ? this._rect : { left: 0, top: 0, width: 0, height: 0 };
    return { left: r.left, top: r.top, width: r.width, height: r.height, right: r.left + r.width, bottom: r.top + r.height, x: r.left, y: r.top };
  }
  scrollIntoView() {}
  matches(sel) { return sel === "*" || parseSelector(sel).some((chain) => matchChain(this, chain)); }
  closest(sel) {
    for (let x = this; x && x.nodeType === 1; x = x.parentNode) if (x.matches(sel)) return x;
    return null;
  }
  querySelectorAll(sel) {
    const out = [];
    const walk = (n) => n.children.forEach((c) => { if (c.matches(sel)) out.push(c); walk(c); });
    walk(this);
    return out;
  }
  querySelector(sel) { return this.querySelectorAll(sel)[0] || null; }
  // An iframe's window and document, made on first use.
  get contentWindow() {
    if (this.localName !== "iframe") return undefined;
    if (!this._window) this._window = new Window({ origin: this.ownerDocument.defaultView.location.origin, path: "about:blank", parent: this.ownerDocument.defaultView, frameElement: this });
    return this._window;
  }
  get contentDocument() { return this.localName === "iframe" ? this.contentWindow.document : undefined; }
}
REFLECT.forEach((k) => {
  Object.defineProperty(Element.prototype, k, {
    get() { const v = this.getAttribute(k); return v == null ? "" : v; },
    set(v) { this.setAttribute(k, v); },
  });
});

// Selectors: compound selectors of a tag, #id, .class and [attr] or [attr="value"], joined by
// spaces (descendants) and commas.
function parseSelector(sel) {
  return sel.split(",").map((part) => part.trim().split(/\s+/).map((compound) => {
    const c = { tag: null, id: null, classes: [], attrs: [] };
    const re = /^([a-zA-Z][\w-]*)|#([\w-]+)|\.([\w-]+)|\[([\w:-]+)(?:=(?:"((?:[^"\\]|\\.)*)"|([^\]]*)))?\]/g;
    let m, seen = 0;
    while ((m = re.exec(compound))) {
      if (m.index !== seen) throw new Error("selector not supported: " + sel);
      seen = re.lastIndex;
      if (m[1]) c.tag = m[1].toLowerCase();
      else if (m[2]) c.id = m[2];
      else if (m[3]) c.classes.push(m[3]);
      else c.attrs.push({ name: m[4], value: m[5] != null ? m[5].replace(/\\(.)/g, "$1") : m[6] != null ? m[6] : null });
    }
    if (seen !== compound.length) throw new Error("selector not supported: " + sel);
    return c;
  }));
}
function matchCompound(el, c) {
  if (c.tag && el.localName !== c.tag) return false;
  if (c.id && el.id !== c.id) return false;
  if (!c.classes.every((k) => el.classList.contains(k))) return false;
  return c.attrs.every((a) => el.hasAttribute(a.name) && (a.value == null || el.getAttribute(a.name) === a.value));
}
function matchChain(el, chain) {
  if (!matchCompound(el, chain[chain.length - 1])) return false;
  let i = chain.length - 2;
  for (let x = el.parentNode; x && x.nodeType === 1 && i >= 0; x = x.parentNode) if (matchCompound(x, chain[i])) i--;
  return i < 0;
}

class Document extends Target {
  constructor(win) {
    super();
    this.nodeType = 9;
    this.defaultView = win;
    this.title = "";
    this.parentNode = null;
    this.documentElement = new Element(this, "html");
    this.documentElement.parentNode = this;
    this.body = new Element(this, "body");
    this.documentElement.appendChild(this.body);
    this.activeElement = this.body;
  }
  createElement(tag) { return new Element(this, tag); }
  createElementNS(_ns, tag) { return new Element(this, tag); }
  createTextNode(text) { return new Text(this, text); }
  getElementById(id) { return this.documentElement.querySelectorAll("*").find((e) => e.id === id) || null; }
  querySelector(sel) { return this.documentElement.matches(sel) ? this.documentElement : this.documentElement.querySelector(sel); }
  querySelectorAll(sel) { return this.documentElement.querySelectorAll(sel); }
  contains(n) { return this.documentElement.contains(n); }
  // The last element in document order, laid out, whose rect holds the point: later elements
  // paint over earlier ones. As in a browser, inert elements and those with visibility: hidden
  // or pointer-events: none are passed over (AoE's background session views are all three).
  elementFromPoint(x, y) {
    const view = this.defaultView;
    let hit = null;
    for (const e of this.documentElement.querySelectorAll("*")) {
      if (!e._rect || !e.getClientRects().length || e.closest("[inert]")) continue;
      const st = view ? view.getComputedStyle(e) : null;
      if (st && (st.visibility === "hidden" || st.pointerEvents === "none")) continue;
      const r = e._rect;
      if (x >= r.left && x < r.left + r.width && y >= r.top && y < r.top + r.height) hit = e;
    }
    return hit;
  }
  _path() { return this.defaultView ? [this, this.defaultView] : [this]; }
}

class History {
  constructor(win) {
    this.win = win;
    this.entries = [{ state: null, url: win.location.href }];
    this.index = 0;
    this.calls = [];
  }
  get length() { return this.entries.length; }
  get state() { return this.entries[this.index].state; }
  _url(url) { return url == null ? this.win.location.href : new URL(url, this.win.location.href).href; }
  pushState(state, _title, url) {
    this.calls.push(["push", url]);
    this.entries.splice(this.index + 1);
    this.entries.push({ state: clone(state), url: this._url(url) });
    this.index++;
    this.win._setURL(this.entries[this.index].url);
  }
  replaceState(state, _title, url) {
    this.calls.push(["replace", url]);
    this.entries[this.index] = { state: clone(state), url: this._url(url) };
    this.win._setURL(this.entries[this.index].url);
  }
  back() { this.go(-1); }
  go(n) {
    this.calls.push(["go", n]);
    setTimeout(() => {
      const to = this.index + n;
      if (to < 0 || to >= this.entries.length) return;
      this.index = to;
      this.win._setURL(this.entries[to].url);
      this.win.dispatchEvent(makeEvent("popstate", { bubbles: false, cancelable: false, state: clone(this.entries[to].state) }));
    }, 0);
  }
}
function clone(v) { return v === undefined ? null : JSON.parse(JSON.stringify(v)); }

class Window extends Target {
  constructor(opt) {
    super();
    opt = opt || {};
    this.location = {};
    this._origin = opt.origin || "https://desk.example";
    this._setURL(opt.path === "about:blank" ? "about:blank" : new URL(opt.path || "/", this._origin).href);
    this.document = new Document(this);
    this.history = new History(this);
    this.parent = opt.parent || this;
    this.top = opt.parent ? opt.parent.top : this;
    this.frameElement = opt.frameElement || null;
    this.posted = [];
    this.window = this;
    this.self = this;
  }
  _setURL(href) {
    if (href === "about:blank") {
      Object.assign(this.location, { href, origin: "null", pathname: "blank", search: "", hash: "" });
      return;
    }
    const u = new URL(href);
    Object.assign(this.location, { href: u.href, origin: u.origin, pathname: u.pathname, search: u.search, hash: u.hash });
  }
  // A message to this window from source, as postMessage delivers it: later, and only to the
  // origin it was meant for.
  receive(data, targetOrigin, source) {
    this.posted.push({ data, targetOrigin });
    if (targetOrigin !== "*" && targetOrigin !== this.location.origin) return;
    setTimeout(() => this.dispatchEvent(makeEvent("message", { bubbles: false, cancelable: false, data: clone(data), origin: source.location.origin, source })), 0);
  }
  postMessage(data, targetOrigin) { this.receive(data, targetOrigin, this); }
  setTimeout(fn, ms) { return setTimeout(fn, ms); }
  clearTimeout(id) { clearTimeout(id); }
  // display, visibility and pointer-events as set on the element, the last two inherited.
  getComputedStyle(el) {
    const inherited = (k, initial) => {
      for (let x = el; x && x.nodeType === 1; x = x.parentNode) if (x.style[k]) return x.style[k];
      return initial;
    };
    return { display: el.style.display || "block", visibility: inherited("visibility", "visible"), pointerEvents: inherited("pointerEvents", "auto") };
  }
}

// Waits for the timers the fakes and the scripts set (history traversal, message delivery,
// promise chains).
function tick(n) {
  let p = Promise.resolve();
  for (let i = 0; i < (n || 3); i++) p = p.then(() => new Promise((r) => setTimeout(r, 0)));
  return p;
}

module.exports = { Window, Element, Document, makeEvent, tick };
