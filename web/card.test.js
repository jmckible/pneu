// node --test web/card.test.js — the phone's compose card and its settling
// as compose.js wires them (docs/phone-compose.md, sections 4 and 8), the
// whole script run in a vm against fakes: a DOM shaped as compose.html's
// card, one localStorage shared by every page of a world (each write a
// storage event on the others, as a browser's), fetches answered by hand,
// timers on a clock the test moves, the page's visibility, pagehide and
// pageshow, and navigator.locks, one queue for the world, granted in
// order a task later as a browser's. Every write or deletion of a draft a
// phone page makes is checked to be inside its hold of the drafts lock
// (afterEach). A list page is the same script with no form on it.
'use strict';

const test = require('node:test');
const { afterEach } = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const tri = require('./static/triage.js');
const touchJS = require('./static/touch.js');
const C = require('./static/compose.js');

const SRC = fs.readFileSync(path.join(__dirname, 'static', 'compose.js'), 'utf8');
const ORIGIN = 'https://phone.example:8443';
const PID = '<' + 'a'.repeat(32) + '@pneu.example>';
const PID2 = '<' + 'b'.repeat(32) + '@pneu.example>';
const FILE = 'f'.repeat(64);
const KEY = 'pneu:draft:compose:personal';
const RKEY = 'pneu:draft:reply:personal:m@x';
const flush = () => new Promise((r) => setImmediate(r));
async function settled() { for (let i = 0; i < 6; i++) await flush(); }

// ---- the fake DOM -----------------------------------------------------------

class Ev {
  constructor(type, o) {
    Object.assign(this, { bubbles: false, defaultPrevented: false, target: null, isComposing: false, key: '', ctrlKey: false, metaKey: false, altKey: false, shiftKey: false, detail: 0 }, o || {});
    this.type = type;
  }
  preventDefault() { this.defaultPrevented = true; }
  stopPropagation() {}
}

function attrOf(el, a) {
  if (a.startsWith('data-')) {
    const k = a.slice(5).replace(/-([a-z])/g, (m, x) => x.toUpperCase());
    return Object.prototype.hasOwnProperty.call(el.dataset, k) ? String(el.dataset[k]) : null;
  }
  if (a === 'disabled' || a === 'hidden' || a === 'open') return el[a] ? '' : null;
  if (a === 'type' || a === 'name' || a === 'id') return el[a] ? String(el[a]) : null;
  return el.attrs.has(a) ? el.attrs.get(a) : null;
}
// A compound selector: a tag, then .class, [attr], [attr=value], :not(…).
function compound(el, s) {
  if (el.nodeType !== 1) return false;
  const m = /^([a-z0-9]+|\*)?/i.exec(s);
  if (m[1] && m[1] !== '*' && el.tagName !== m[1].toUpperCase()) return false;
  let rest = s.slice(m[0].length);
  while (rest) {
    let x;
    if ((x = /^\.([\w-]+)/.exec(rest))) { if (!el.classes.has(x[1])) return false; }
    else if ((x = /^\[([\w-]+)(?:=([^\]]*))?\]/.exec(rest))) {
      const v = attrOf(el, x[1]);
      if (v === null || x[2] !== undefined && v !== x[2].replace(/^"|"$/g, '')) return false;
    } else if ((x = /^:not\(([^)]*\)?)\)/.exec(rest))) { if (compound(el, x[1])) return false; }
    else throw new Error('the harness has no selector for ' + JSON.stringify(s));
    rest = rest.slice(x[0].length);
  }
  return true;
}
function matches(el, sel) {
  return sel.split(',').some((one) => {
    const parts = one.trim().split(/\s+/);
    if (!compound(el, parts[parts.length - 1])) return false;
    let i = parts.length - 2;
    for (let n = el.parentNode; i >= 0 && n; n = n.parentNode) if (n.nodeType === 1 && compound(n, parts[i])) i--;
    return i < 0;
  });
}

class Node {
  constructor(doc, tag, o) {
    this.ownerDocument = doc;
    this.tagName = String(tag).toUpperCase();
    this.nodeName = this.tagName;
    this.nodeType = 1;
    this.children = [];
    this.parentNode = null;
    this.listeners = {};
    this.attrs = new Map();
    this.dataset = {};
    this.classes = new Set();
    this.hidden = false;
    this.inert = false;
    this.disabled = false;
    this.style = { height: '', setProperty() {} };
    this._text = '';
    this.value = '';
    this.defaultValue = '';
    this.selectionStart = 0;
    this.selectionEnd = 0;
    this.scrollTop = 0;
    this.scrollHeight = 0;
    this.clientHeight = 0;
    this.id = '';
    this.type = '';
    this.name = '';
    this.title = '';
    Object.assign(this, o || {});
  }
  get className() { return [...this.classes].join(' '); }
  set className(v) { this.classes = new Set(String(v).split(/\s+/).filter(Boolean)); }
  get classList() {
    const c = this.classes;
    return { add: (x) => c.add(x), remove: (x) => c.delete(x), contains: (x) => c.has(x), toggle: (x, on) => { if (on === undefined) on = !c.has(x); if (on) c.add(x); else c.delete(x); return on; } };
  }
  get textContent() { return this.children.length ? this.children.map((c) => c.textContent).join('') : this._text; }
  set textContent(v) { this.children.forEach((c) => { c.parentNode = null; }); this.children = []; this._text = String(v); }
  get firstChild() { return this.children[0] || null; }
  get src() { return this.attrs.get('src') || ''; }
  set src(v) { this.attrs.set('src', String(v)); }
  get isConnected() { let n = this; while (n.parentNode) n = n.parentNode; return n === this.ownerDocument; }
  appendChild(c) { if (c.parentNode) c.remove(); c.parentNode = this; this.children.push(c); return c; }
  insertBefore(c, ref) {
    if (c.parentNode) c.remove();
    c.parentNode = this;
    const i = ref ? this.children.indexOf(ref) : -1;
    if (i < 0) this.children.push(c); else this.children.splice(i, 0, c);
    return c;
  }
  remove() { const p = this.parentNode; if (p) { p.children.splice(p.children.indexOf(this), 1); this.parentNode = null; } }
  setAttribute(k, v) { this.attrs.set(k, String(v)); }
  getAttribute(k) { return this.attrs.has(k) ? this.attrs.get(k) : null; }
  removeAttribute(k) { this.attrs.delete(k); }
  hasAttribute(k) { return this.attrs.has(k); }
  addEventListener(type, f, o) { (this.listeners[type] = this.listeners[type] || []).push({ f, once: !!(o && o.once) }); }
  removeEventListener(type, f) { this.listeners[type] = (this.listeners[type] || []).filter((l) => l.f !== f); }
  fire(ev) {
    for (const l of (this.listeners[ev.type] || []).slice()) {
      if (l.once) this.removeEventListener(ev.type, l.f);
      ev.currentTarget = this;
      l.f.call(this, ev);
    }
  }
  dispatchEvent(ev) {
    if (!ev.target) ev.target = this;
    for (let n = this; n; n = n.parentNode) { n.fire(ev); if (!ev.bubbles) break; }
    return !ev.defaultPrevented;
  }
  dispatch(type, o) { const e = new Ev(type, Object.assign({ bubbles: true }, o)); this.dispatchEvent(e); return e; }
  click() { if (!this.disabled) this.dispatch('click', { detail: 1 }); }
  focus() { this.ownerDocument.activeElement = this; }
  blur() { if (this.ownerDocument.activeElement === this) this.ownerDocument.activeElement = this.ownerDocument.body; }
  setSelectionRange(a, b) { this.selectionStart = a; this.selectionEnd = b; }
  scrollIntoView() {}
  matches(sel) { return matches(this, sel); }
  closest(sel) { for (let n = this; n && n.nodeType === 1; n = n.parentNode) if (matches(n, sel)) return n; return null; }
  querySelectorAll(sel) {
    const out = [];
    const walk = (n) => n.children.forEach((c) => { if (matches(c, sel)) out.push(c); walk(c); });
    walk(this);
    return out;
  }
  querySelector(sel) { return this.querySelectorAll(sel)[0] || null; }
}

// h builds an element: h(doc, 'div.field.to', {props}, ...children).
function h(doc, spec, props, ...kids) {
  const [tag, ...cls] = spec.split('.');
  const el = new Node(doc, tag, props);
  cls.forEach((c) => el.classes.add(c));
  kids.flat().filter(Boolean).forEach((k) => el.appendChild(typeof k === 'string' ? Object.assign(new Node(doc, '#text'), { nodeType: 3, _text: k }) : k));
  return el;
}

function selectEl(doc, accounts, selected, locked) {
  const opts = accounts.map((a) => ({ value: a.name, textContent: a.addr, disabled: false }));
  const s = h(doc, 'select', { id: 'compose-account', name: 'account', disabled: !!locked });
  s.options = opts;
  s.selectedIndex = Math.max(0, accounts.findIndex((a) => a.name === selected));
  Object.defineProperty(s, 'value', {
    get() { return opts[this.selectedIndex] ? opts[this.selectedIndex].value : ''; },
    set(v) { const i = opts.findIndex((o) => o.value === v); if (i >= 0) this.selectedIndex = i; },
  });
  return s;
}

const ACCOUNTS = [{ name: 'personal', addr: 'robin@hale.example' }, { name: 'work', addr: 'robin@northwind.example' }];

// cardDOM is compose.html's card for o: {key, to, cc, bcc, subject, body,
// id, inReplyTo, references, quoteFrom, account, error}.
function cardDOM(doc, o) {
  const input = (name, value, extra) => {
    const i = h(doc, 'input', Object.assign({ id: 'compose-' + name, name, type: 'text', value: value || '', defaultValue: value || '' }, extra));
    i.dataset.addresses = '/addresses';
    return i;
  };
  const hidden = (name, value) => h(doc, 'input', { type: 'hidden', name, value: value || '', defaultValue: value || '' });
  const body = h(doc, 'textarea', { name: 'body', value: o.body || '', defaultValue: o.body || '' });
  if (o.quoteFrom) body.dataset.quoteFrom = o.quoteFrom;
  if (o.forward) body.dataset.forward = JSON.stringify(o.forward);
  const reply = !!o.inReplyTo;
  const sel = selectEl(doc, ACCOUNTS, o.account || 'personal', reply);
  const fromRow = h(doc, 'div.field.from', { hidden: !(o.cc || o.bcc) }, h(doc, 'label'), sel, reply ? hidden('account', o.account || 'personal') : null);
  const form = h(doc, 'form', {},
    h(doc, 'header.top', {},
      h(doc, 'button.cancel', { type: 'button' }, 'Cancel'),
      h(doc, 'h1.title', {}, reply ? o.subject : 'New Message'),
      h(doc, 'span.acts', {}, h(doc, 'button.attach', { type: 'button' }), h(doc, 'button.send', { type: 'button', disabled: true }))),
    o.error ? h(doc, 'p.error', {}, o.error) : null,
    h(doc, 'p.note', { hidden: true }),
    h(doc, 'div.fields', {},
      h(doc, 'div.field.to', {}, h(doc, 'label'), input('to', o.to)),
      h(doc, 'button.ccbcc-toggle', { type: 'button', hidden: !!(o.cc || o.bcc) }, 'Cc/Bcc, From: ', h(doc, 'span.from-addr', {}, (ACCOUNTS.find((a) => a.name === (o.account || 'personal')) || ACCOUNTS[0]).addr)),
      h(doc, 'div.field.cc', { hidden: !o.cc }, h(doc, 'label'), input('cc', o.cc)),
      h(doc, 'div.field.bcc', { hidden: !o.bcc }, h(doc, 'label'), input('bcc', o.bcc)),
      fromRow,
      h(doc, 'div.field.subject', {}, h(doc, 'label'), input('subject', o.subject)),
      body,
      h(doc, 'ul.files', { hidden: true })),
    h(doc, 'input.picker', { type: 'file', hidden: true, files: [] }),
    hidden('files', o.files || ''), hidden('in_reply_to', o.inReplyTo), hidden('references', o.references), hidden('message_id', o.id || PID), hidden('draft_key', o.key));
  form.dataset.draftKey = o.key;
  form.elements = { namedItem: (n) => form.querySelectorAll('*').find((e) => e.name === n && (n !== 'account' || e.tagName === 'SELECT' || e.type === 'hidden')) || null };
  form.requestSubmit = () => { doc.submits = (doc.submits || 0) + 1; form.dispatch('submit'); };
  form.submit = () => {};
  return h(doc, 'main.compose.card', {}, form);
}

// ---- a world: one origin's storage, clock, network and locks ------------

// Every world a test made is checked when it ends: no phone page wrote a
// draft outside its hold of the drafts lock.
const WORLDS = [];
afterEach(() => {
  for (const W of WORLDS.splice(0)) assert.deepEqual(W.unlocked, [], 'a draft written outside the drafts lock');
});

// grant gives the drafts lock to the next request in the queue, a task
// later, and takes it back once its callback (and what that returns) is
// done.
function grant(W) {
  if (W.busy || !W.lockQ.length) return;
  const q = W.lockQ.shift();
  W.busy = true;
  Promise.resolve().then(async () => {
    let v, err = null;
    W.holder = q.P;
    try { v = q.cb({ name: 'pneu:drafts', mode: 'exclusive' }); } catch (e) { err = e; }
    W.holder = null;
    if (!err) { try { v = await v; } catch (e) { err = e; } }
    W.busy = false;
    W.grants.push(q.P);
    if (err) q.reject(err); else q.resolve(v);
    grant(W);
  });
}

function world() {
  const W = { now: 1_000_000, store: new Map(), pages: [], timers: [], seq: 0, reqs: [], log: [], lockQ: [], busy: false, holder: null, grants: [], unlocked: [] };
  WORLDS.push(W);
  // hold takes the drafts lock as another page would, until release().
  W.hold = async () => {
    let release = null;
    W.lockQ.push({ P: 'another', cb: () => new Promise((r) => { release = r; }), resolve() {}, reject() {} });
    grant(W);
    await settled();
    assert.ok(release, 'the lock was not granted');
    return async () => { release(); await settled(); };
  };
  // advance moves the clock, running each timer due on the way, in order.
  W.advance = async (ms) => {
    const end = W.now + ms;
    for (;;) {
      W.timers.sort((a, b) => a.at - b.at || a.id - b.id);
      const t = W.timers[0];
      if (!t || t.at > end) break;
      W.timers.shift();
      W.now = Math.max(W.now, t.at);
      t.f();
      await settled();
    }
    W.now = end;
    await settled();
  };
  // req is the first request still open to url (a string or a test).
  W.req = (url, method) => W.reqs.find((r) => !r.done && (typeof url === 'string' ? r.url === url : url.test(r.url)) && (!method || r.method === method));
  W.answer = async (url, status, body) => {
    const r = W.req(url);
    assert.ok(r, 'no request open to ' + url);
    r.answer(status, typeof body === 'string' ? body : JSON.stringify(body));
    await settled();
    return r;
  };
  W.fail = async (url) => { const r = W.req(url); assert.ok(r, 'no request open to ' + url); r.fail(); await settled(); return r; };
  W.posted = (url) => W.reqs.filter((r) => r.url === url && r.method === 'POST');
  W.draft = (key) => C.parseDraft(W.store.has(key) ? W.store.get(key) : null);
  W.put = (key, d) => W.store.set(key, JSON.stringify(d));
  return W;
}

// storage is one page's view of the world's localStorage: each write is
// a storage event on every other page, a task later.
function storage(W, P) {
  const s = W.store;
  const tell = (key, oldValue, newValue) => {
    if (P.failing) return;
    W.pages.filter((o) => o !== P && !o.gone).forEach((o) => setImmediate(() => o.window.fire(new Ev('storage', { key, oldValue, newValue }))));
  };
  // A phone page with Web Locks writes a draft only holding the lock.
  const held = (k, how) => {
    if (String(k).startsWith('pneu:draft:') && P.locked && W.holder !== P) W.unlocked.push(how + ' ' + k);
  };
  return {
    get length() { return s.size; },
    key: (i) => [...s.keys()][i] ?? null,
    getItem: (k) => (s.has(k) ? s.get(k) : null),
    setItem(k, v) {
      held(k, 'setItem');
      if (P.quota) throw new Error('QuotaExceededError');
      const old = s.has(k) ? s.get(k) : null;
      s.set(k, String(v));
      tell(k, old, String(v));
    },
    removeItem(k) { held(k, 'removeItem'); const old = s.has(k) ? s.get(k) : null; s.delete(k); if (old !== null) tell(k, old, null); },
    clear() { s.clear(); tell(null, null, null); },
  };
}
function session() {
  const m = new Map();
  return { m, get length() { return m.size; }, key: (i) => [...m.keys()][i] ?? null, getItem: (k) => (m.has(k) ? m.get(k) : null), setItem: (k, v) => m.set(k, String(v)), removeItem: (k) => m.delete(k) };
}

// page loads compose.js as a phone page of W: o.card (cardDOM's options)
// for the card, else a list. o.desk: no data-phone. o.noLocks: a browser
// without Web Locks. o.path, o.search, o.state.
function page(W, o) {
  o = o || {};
  const P = { W, went: [], toasts: [], sheets: [], flashes: [], busy: null, xhrs: [], quota: false, gone: false, locked: !o.desk && !o.noLocks };
  const doc = new Node(null, '#document');
  doc.ownerDocument = doc;
  doc.nodeType = 9;
  doc.readyState = 'complete';
  doc.visibilityState = o.hidden ? 'hidden' : 'visible';
  const html = h(doc, 'html', {});
  if (!o.desk) html.setAttribute('data-phone', '');
  const body = h(doc, 'body', {});
  html.appendChild(body);
  doc.appendChild(html);
  doc.documentElement = html;
  doc.body = body;
  doc.activeElement = body;
  doc.createElement = (t) => new Node(doc, t);
  doc.execCommand = () => false;
  if (o.card) body.appendChild(cardDOM(doc, o.card));
  P.doc = doc;

  const card = o.card || {};
  const at = o.path || (card.key ? (card.key.startsWith('reply:') ? '/reply/personal/m%40x' : '/compose') : '/');
  const location = {
    origin: ORIGIN, protocol: 'https:', host: 'phone.example:8443', pathname: at, search: o.search != null ? o.search : (card.key && !card.key.startsWith('reply:') ? '?account=personal' : ''), hash: o.hash || '',
    get href() { return ORIGIN + this.pathname + this.search; },
    set href(v) { P.went.push(String(v)); },
    replace(v) { P.went.push('replace ' + v); },
  };
  const history = { state: o.state || null, length: o.historyLength || 2, back() { P.went.push('back'); }, replaceState(s, t, url) { this.state = s; if (url !== undefined) P.went.push('url ' + url); } };
  function fetch(url, init) {
    init = init || {};
    return new Promise((resolve, reject) => {
      const r = { url: String(url), method: init.method || 'GET', init, page: P, done: false, aborted: false };
      r.answer = (status, text) => {
        if (r.done) return;
        r.done = true;
        resolve({ status, ok: status >= 200 && status < 300, text: () => Promise.resolve(text), json: () => Promise.resolve(JSON.parse(text)) });
      };
      r.fail = () => { if (!r.done) { r.done = true; reject(new TypeError('Failed to fetch')); } };
      if (init.signal) {
        init.signal.addEventListener('abort', () => {
          r.aborted = true;
          if (!r.done) { r.done = true; const e = new Error('aborted'); e.name = 'AbortError'; reject(e); }
        });
      }
      W.reqs.push(r);
    });
  }
  function XMLHttpRequest() {
    const x = { upload: { addEventListener() {} }, listeners: {}, status: 0, responseText: '' };
    x.addEventListener = (t, f) => { x.listeners[t] = f; };
    x.open = (m, u) => { x.method = m; x.url = u; };
    x.send = (b) => { x.body = b; P.xhrs.push(x); };
    x.abort = () => { x.aborted = true; };
    x.answer = (status, text) => { x.status = status; x.responseText = text; x.listeners.load(); };
    return x;
  }
  const win = {
    listeners: {},
    addEventListener(t, f) { (this.listeners[t] = this.listeners[t] || []).push(f); },
    removeEventListener() {},
    fire(ev) { (this.listeners[ev.type] || []).slice().forEach((f) => f(ev)); },
  };
  const touch = Object.assign({}, touchJS, {
    setIcon() {},
    sheet(s) { P.sheets.push(s); return { close() {} }; },
  });
  const Pneu = {
    triage: tri,
    touch: o.desk ? null : touch,
    flash: (text, kind, action, ms, more) => { if (more && more.busy) P.busy = text; else P.flashes.push({ text, kind }); },
    hideFlash: () => { P.busy = null; },
    storedView: () => '/later',
    writeHeaders: (hd) => Object.assign({}, hd, { 'X-Pneu-Window': 'w1' }),
    assembleMailDocument: (html) => ({ srcdoc: html }),
  };
  const navigator = o.noLocks ? {} : {
    locks: {
      request(name, opts, cb) {
        if (typeof opts === 'function') { cb = opts; opts = {}; }
        assert.deepEqual([name, opts && opts.mode], ['pneu:drafts', 'exclusive']);
        return new Promise((resolve, reject) => { W.lockQ.push({ P, cb, resolve, reject }); grant(W); });
      },
    },
  };
  const sandbox = {
    document: doc, location, history, fetch, XMLHttpRequest, Event: Ev, URL, URLSearchParams, AbortController, console, navigator, crypto: globalThis.crypto, Uint8Array,
    DOMParser: function () { this.parseFromString = (s) => ({ body: { nodeType: 1, nodeName: 'BODY', childNodes: [{ nodeType: 3, nodeName: '#text', textContent: s }] } }); },
    Date: { now: () => W.now },
    setTimeout: (f, ms) => { const id = ++W.seq; W.timers.push({ id, at: W.now + (ms || 0), f, page: P }); return id; },
    clearTimeout: (id) => { W.timers = W.timers.filter((t) => t.id !== id); },
    Pneu,
  };
  win.localStorage = storage(W, P);
  win.sessionStorage = session();
  for (const [k, v] of Object.entries(o.session || {})) win.sessionStorage.setItem(k, v);
  sandbox.window = Object.assign(win, sandbox);
  Object.assign(win, { document: doc, location, history, Pneu });
  P.window = win;
  P.location = location;
  P.history = history;
  P.session = win.sessionStorage;
  W.pages.push(P);
  // The page's global is its window: compose.js reads root.Pneu and
  // window.localStorage alike.
  const ctx = vm.createContext(sandbox);
  vm.runInContext(SRC, ctx, { filename: 'compose.js' });
  P.C = win.Pneu.compose = ctx.Pneu.compose;
  P.ctx = ctx;

  const q = (s) => doc.querySelector(s);
  P.q = q;
  P.field = (n) => doc.querySelector('form').elements.namedItem(n);
  P.type = (n, v) => { const f = P.field(n); f.value = v; f.dispatch('input'); };
  P.tap = (s) => { const b = q(s); assert.ok(b, 'no ' + s); b.click(); };
  P.send = async () => { P.tap('button.send'); await settled(); };
  P.note = () => (q('p.note').hidden ? '' : q('p.note').textContent);
  P.hello = (toast) => P.C.settleAll({ toast: toast === false ? null : (text, kind, action) => P.toasts.push({ text, kind, action }) });
  P.hide = () => { doc.visibilityState = 'hidden'; doc.dispatch('visibilitychange', { bubbles: false }); };
  P.show = () => { doc.visibilityState = 'visible'; doc.dispatch('visibilitychange', { bubbles: false }); };
  P.pagehide = (persisted) => win.fire(new Ev('pagehide', { persisted: !!persisted }));
  P.pageshow = (persisted) => win.fire(new Ev('pageshow', { persisted: !!persisted }));
  P.leave = () => { P.gone = true; };
  P.inert = () => q('.fields').inert;
  P.sendOff = () => q('button.send').disabled;
  return P;
}

const draft = (o) => Object.assign({ to: 'priya@x.example', cc: '', bcc: '', subject: 'Saturday', body: 'See you at nine.', account: 'personal', files: [], at: 900_000, id: PID, idAt: 900_000, sent: false }, o);
const pendingDraft = (o) => draft(Object.assign({ sent: true, pending: { id: PID, at: 950_000 } }, o));
const newCard = (o) => Object.assign({ key: 'compose:personal', id: PID }, o);
// typed is a card with someone to send to, saved.
async function typed(W, o) {
  const P = page(W, { card: newCard(o) });
  P.type('to', 'priya@x.example');
  P.type('body', 'See you at nine.');
  await W.advance(300);
  return P;
}
const SENT = { state: 'sent', dest: '/t/personal/1f' };

// ---- the card's own send -------------------------------------------------------

test('only Send\'s tap sends: the native submit, Ctrl/Cmd+Enter and Enter in a field don\'t; Escape doesn\'t discard', async () => {
  const W = world();
  const P = await typed(W);
  const form = P.q('form');
  const e = form.dispatch('submit');
  assert.equal(e.defaultPrevented, true);
  for (const mod of [{ ctrlKey: true }, { metaKey: true }, {}]) {
    const k = P.field('to').dispatch('keydown', Object.assign({ key: 'Enter' }, mod));
    assert.equal(k.defaultPrevented, true, JSON.stringify(mod));
  }
  assert.equal(P.doc.submits, undefined); // not even a submit the card then stops
  const esc = P.doc.body.dispatch('keydown', { key: 'Escape' });
  assert.equal(esc.defaultPrevented, false);
  await W.advance(1000);
  assert.deepEqual([W.posted('/send').length, P.went, P.sheets.length], [0, [], 0]);
  assert.equal(W.draft(KEY).body, 'See you at nine.');
  // The tap: one POST /send.
  await P.send();
  assert.equal(W.posted('/send').length, 1);
});

test('the send\'s fetch: URL-encoded, same-origin, no redirect, JSON asked for once, no deadline of its own; the draft pending first', async () => {
  const W = world();
  const P = await typed(W);
  await P.send();
  const [r] = W.posted('/send');
  assert.equal(r.init.credentials, 'same-origin');
  assert.equal(r.init.redirect, 'error');
  assert.deepEqual(r.init.headers, { Accept: 'application/json', 'X-Pneu-Window': 'w1' });
  assert.ok(r.init.body instanceof URLSearchParams);
  const d = W.draft(KEY);
  assert.deepEqual(d.pending, { id: PID, at: W.now });
  assert.deepEqual([...r.init.body], C.cardFields(KEY, d).map(([k, v]) => [k, v]));
  // Hours: never aborted.
  await W.advance(3 * 3600_000);
  assert.equal(r.aborted, false);
});

test('no send unless the draft with pending is stored first: a full store or another page\'s version', async () => {
  const W = world();
  const P = await typed(W);
  P.quota = true;
  await P.send();
  assert.equal(W.posted('/send').length, 0);
  assert.match(P.note(), /couldn’t save the draft first/);
  assert.equal(W.draft(KEY).pending, undefined);
  // Another page wrote it since this one last did: nothing sent, and the
  // card takes the stored draft.
  P.quota = false;
  W.put(KEY, pendingDraft({ rev: 9 }));
  await P.send();
  assert.equal(W.posted('/send').length, 0);
  assert.equal(P.inert(), true);
  assert.equal(P.note(), C.CHECKING);
});

test('while the send is out the toast is Sending…, the card inert, Send and the paperclip off, and no settle asks; hidden, a settle may', async () => {
  const W = world();
  const P = await typed(W);
  await P.send();
  assert.deepEqual([P.busy, P.q('.top .title').textContent], ['Sending…', 'New Message']);
  assert.deepEqual([P.inert(), P.sendOff(), P.q('button.attach').disabled, P.q('form').getAttribute('aria-busy')], [true, true, true, 'true']);
  P.hello(false);
  assert.equal(W.posted('/send/settle').length, 0);
  // Edits while out are none: the stored draft stays as sent.
  const stored = W.store.get(KEY);
  P.type('body', 'changed');
  await W.advance(1000);
  assert.equal(W.store.get(KEY), stored);
  P.hide();
  P.show();
  P.hello(false);
  assert.equal(W.posted('/send/settle').length, 1);
});

test('sent: the thread the answer names, or the last list for one that isn\'t a thread path, with "Sent" kept for it', async () => {
  for (const [dest, to] of [['/t/personal/1f', 'replace /t/personal/1f'], ['https://evil.example/t/personal/1f', 'replace /later'], ['/t/../x', 'replace /later']]) {
    const W = world();
    const P = await typed(W);
    await P.send();
    await W.answer('/send', 200, { state: 'sent', dest });
    assert.equal(W.store.has(KEY), false);
    assert.deepEqual(P.went, [to], dest);
    assert.equal(JSON.parse(P.session.getItem('pneu:flash')).text, 'Sent');
    assert.equal(JSON.parse(P.session.getItem('pneu:pop')).fall, to.slice('replace '.length));
  }
});

test('Cancel goes back by history only to the page the tap that opened it named; anything else is the last list', async () => {
  const handoff = (back) => ({ 'pneu:from': JSON.stringify({ at: 999_990, card: '/compose?account=personal', back }) });
  for (const [o, want] of [
    [{ session: handoff('/later') }, 'back'],
    [{ session: handoff('/t/personal/1f') }, 'back'],
    [{ session: handoff('https://evil.example/') }, 'replace /later'],
    [{ state: { cardFrom: 'https://evil.example/' } }, 'replace /later'],
    [{ state: { cardFrom: '/t/../../x' } }, 'replace /later'],
    [{ state: { cardFrom: '/later' }, historyLength: 1 }, 'replace /later'],
    [{}, 'replace /later'],
  ]) {
    const W = world();
    const P = page(W, Object.assign({ card: newCard() }, o));
    P.tap('button.cancel');
    assert.deepEqual(P.went, [want], JSON.stringify(o));
    assert.equal(JSON.parse(P.session.getItem('pneu:pop')).fall, want === 'back' ? JSON.parse(o.session['pneu:from']).back : '/later');
  }
});

test('a card whose draft is pending opens inert and checking, never saves over it, and settles at its hello', async () => {
  const W = world();
  W.put(KEY, pendingDraft());
  const stored = W.store.get(KEY);
  const P = page(W, { card: newCard() });
  assert.deepEqual([P.inert(), P.sendOff(), P.note(), P.q('main.card').classList.contains('checking')], [true, true, C.CHECKING, true]);
  P.type('body', 'edited under the check');
  P.pagehide();
  await W.advance(1000);
  assert.equal(W.store.get(KEY), stored);
  await P.send();
  assert.equal(W.posted('/send').length, 0);
  P.hello(false);
  const [r] = W.posted('/send/settle');
  assert.equal(new URLSearchParams(r.init.body).get('message_id'), PID);
  await W.answer('/send/settle', 200, { state: 'not-sent', id: PID2 });
  const d = W.draft(KEY);
  assert.deepEqual([d.id, d.sent, d.pending, d.told], [PID2, false, undefined, 'not-sent']);
  assert.deepEqual([P.inert(), P.field('message_id').value, P.note()], [false, PID2, C.TOLD['not-sent']]);
});

test('the settle\'s fetch: URL-encoded, no redirect, JSON asked for, ended at 20 s; the next hello asks again', async () => {
  const W = world();
  W.put(KEY, pendingDraft());
  const L = page(W, {});
  L.hello();
  const [r] = W.posted('/send/settle');
  assert.deepEqual([r.init.credentials, r.init.redirect, r.init.headers], ['same-origin', 'error', { Accept: 'application/json', 'X-Pneu-Window': 'w1' }]);
  assert.ok(r.init.body instanceof URLSearchParams);
  assert.deepEqual([...r.init.body], C.cardFields(KEY, W.draft(KEY)));
  await W.advance(19_999);
  assert.equal(r.aborted, false);
  L.hello(); // one at a time
  assert.equal(W.posted('/send/settle').length, 1);
  await W.advance(1);
  assert.equal(r.aborted, true);
  assert.deepEqual(W.draft(KEY).pending, { id: PID, at: 950_000 });
  L.hide();
  L.show();
  L.hello();
  assert.equal(W.posted('/send/settle').length, 2);
});

test('sending is asked again every 2 s with hellos between, 150 posts, then maybe once; a return asks afresh', async () => {
  const W = world();
  W.put(KEY, pendingDraft());
  const L = page(W, {});
  L.hello();
  for (let i = 0; i < 200; i++) {
    const r = W.req('/send/settle');
    if (!r) break;
    r.answer(200, '{"state":"sending"}');
    await settled();
    const n = W.posted('/send/settle').length;
    L.hello();
    await W.advance(1999);
    L.hello();
    assert.equal(W.posted('/send/settle').length, n); // the ask again waits: a hello adds none
    await W.advance(1);
  }
  assert.equal(W.posted('/send/settle').length, 150);
  assert.deepEqual(L.toasts.map((t) => t.text), ['May have been sent: Saturday']);
  assert.deepEqual(W.draft(KEY).pending, { id: PID, at: 950_000 });
  L.hello();
  await W.advance(10_000);
  assert.equal(W.posted('/send/settle').length, 150);
  L.hide();
  L.show();
  L.hello();
  assert.equal(W.posted('/send/settle').length, 151);
});

test('a list\'s toast for each answer, in its words, with Open to the draft but for Sent', async () => {
  for (const [a, text, kind, open] of [
    [SENT, 'Sent: Saturday', '', false],
    [{ state: 'sent-no-copy' }, 'Sent, but no local copy: Saturday', 'error', true],
    [{ state: 'maybe' }, 'May have been sent: Saturday', 'error', true],
    [{ state: 'changed' }, 'Not sent again: Saturday', 'error', true],
    [{ state: 'not-sent', id: PID2 }, 'Not sent: Saturday', 'error', true],
  ]) {
    const W = world();
    W.put(KEY, pendingDraft());
    const L = page(W, { path: '/later' });
    L.hello();
    await W.answer('/send/settle', 200, a);
    assert.deepEqual(L.toasts.map((t) => [t.text, t.kind, !!t.action]), [[text, kind, open]], a.state);
    if (!open) continue;
    assert.equal(L.toasts[0].action.label, 'Open');
    L.toasts[0].action.run();
    assert.deepEqual(L.went, ['/compose?account=personal']);
    assert.deepEqual(JSON.parse(L.session.getItem('pneu:from')), { at: W.now, card: '/compose?account=personal', back: '/later' });
  }
});

test('openCard goes only to a card\'s path on this origin, as it resolves', () => {
  const W = world();
  const L = page(W, {});
  for (const bad of ['/reply/../..', '/reply/./x', '/reply/personal/../../later', 'https://evil.example/compose', '//evil.example/compose', '/later', '/compose/x', 'javascript:alert(1)']) {
    L.C.openCard(bad);
    assert.deepEqual([L.went, L.session.getItem('pneu:from')], [[], null], bad);
  }
  L.C.openCard('/reply/personal/m%40x');
  assert.deepEqual(L.went, ['/reply/personal/m%40x']);
  // A key whose parts are dot segments opens nothing.
  W.put('pneu:draft:reply:..:..', pendingDraft());
  L.hello();
  return W.answer('/send/settle', 200, { state: 'maybe' }).then(() => {
    assert.deepEqual([L.toasts[0].text, L.toasts[0].action], ['May have been sent: Saturday', null]);
  });
});

test('settling is the phone\'s: a desk page asks nothing', async () => {
  const W = world();
  W.put(KEY, pendingDraft());
  const D = page(W, { desk: true });
  D.C.settleAll({ toast: () => {} });
  await W.advance(5000);
  assert.equal(W.posted('/send/settle').length, 0);
});

// ---- two pages, one draft (the review's 1 to 3) -------------------------------

test('a stale card never writes over a draft another card has sent: it takes the stored one and says so, and can\'t delete it', async () => {
  const W = world();
  W.put(KEY, draft());
  const A = page(W, { card: newCard() });
  const B = page(W, { card: newCard() });
  B.leave(); // B's storage events are held back: as stale as it gets
  await A.send();
  const sentDraft = W.store.get(KEY);
  // B edits and saves: refused, and B shows the sent draft, inert.
  B.type('body', 'B was here');
  await W.advance(300);
  assert.equal(W.store.get(KEY), sentDraft);
  assert.deepEqual([B.inert(), B.field('body').value, B.note()], [true, 'See you at nine.', C.CHECKING]);
  assert.deepEqual(B.flashes, [{ text: 'This draft changed in another window: this is what was saved there.', kind: 'error' }]);
  // A Cancel, a Delete Draft from a stale version: nothing goes.
  const C2 = page(W, { card: newCard() });
  W.put(KEY, Object.assign(JSON.parse(W.store.get(KEY)), { rev: 77 }));
  const moved = W.store.get(KEY);
  C2.leave();
  C2.type('subject', 'x');
  C2.tap('button.cancel');
  C2.sheets[0].pick('delete-draft');
  await settled();
  assert.equal(W.store.get(KEY), moved);
  assert.deepEqual(C2.went, []);
  // A's answer still lands: the stored draft is the version A wrote.
  W.store.set(KEY, sentDraft);
  await W.answer('/send', 200, SENT);
  assert.equal(W.store.has(KEY), false);
  assert.deepEqual(A.went, ['replace /t/personal/1f']);
});

test('a stale page\'s edits are kept over a draft never submitted, under its id and version', async () => {
  const W = world();
  W.put(KEY, draft());
  const A = page(W, { card: newCard() });
  const B = page(W, { card: newCard() });
  B.leave();
  A.type('subject', 'from A');
  await W.advance(300);
  B.type('body', 'from B');
  await W.advance(300);
  const d = W.draft(KEY);
  assert.deepEqual([d.subject, d.body, d.id, d.sent, d.rev], ['Saturday', 'from B', PID, false, 2]);
  assert.equal(B.note(), '');
});

test('a list that settles first: the card hidden with its send out takes the answer from storage, its fetch retired', async () => {
  const W = world();
  const A = await typed(W);
  await A.send();
  A.hide();
  const L = page(W, {});
  L.hello();
  await W.answer('/send/settle', 200, { state: 'not-sent', id: PID2 });
  assert.deepEqual(L.toasts.map((t) => t.text), ['Not sent']);
  // The card, back: editable, the new id, the words.
  A.show();
  await settled();
  assert.deepEqual([A.inert(), A.sendOff(), A.field('message_id').value, A.note(), A.q('.top .title').textContent], [false, false, PID2, C.TOLD['not-sent'], 'New Message']);
  // Its own fetch answering late changes nothing.
  const before = W.store.get(KEY);
  await W.answer('/send', 200, SENT);
  assert.deepEqual([W.store.get(KEY), A.went], [before, []]);
  // And a hello on it asks nothing.
  A.hello(false);
  assert.equal(W.posted('/send/settle').length, 1);
});

test('a hidden send settled by the card\'s own hello: the card leaves Sending… at once, and the late answer is nobody\'s', async () => {
  const W = world();
  const A = await typed(W);
  await A.send();
  A.hide();
  A.show();
  A.hello(false);
  await W.answer('/send/settle', 200, { state: 'maybe' });
  assert.deepEqual([A.inert(), A.q('.top .title').textContent, A.note()], [false, 'New Message', C.TOLD.maybe]);
  const before = W.store.get(KEY);
  await W.answer('/send', 200, SENT);
  assert.deepEqual([W.store.get(KEY), A.went], [before, []]);
});

test('an answer to the card\'s send is taken only while the stored draft is the version it sent', async () => {
  const W = world();
  const A = await typed(W);
  await A.send();
  A.leave();
  // Another page sent it again since (a new pending.at): A's answer is dropped.
  const again = Object.assign(W.draft(KEY), { pending: { id: PID, at: W.now + 5 }, rev: 5 });
  W.put(KEY, again);
  await W.answer('/send', 200, SENT);
  assert.deepEqual(W.draft(KEY).pending, again.pending);
  assert.deepEqual(A.went, []);
  assert.equal(A.inert(), true); // it shows the stored, pending draft
});

// ---- the review's 4 to 12 ---------------------------------------------------

test('a restored From is what the folded row says, and what goes', async () => {
  const W = world();
  W.put(KEY, draft({ account: 'work' }));
  const P = page(W, { card: newCard() });
  assert.deepEqual([P.q('select').value, P.q('.from-addr').textContent], ['work', 'robin@northwind.example']);
  await P.send();
  assert.equal(new URLSearchParams(W.posted('/send')[0].init.body).get('account'), 'work');
});

test('a not-sent\'s new id: the files stay in the draft\'s box, which the thumbnails, the held list, uploads, the send and Delete Draft all name', async () => {
  const W = world();
  // Settled once already: its id is the second, its box the first's.
  const BOX = 'a'.repeat(32), PID3 = '<' + 'd'.repeat(32) + '@pneu.example>';
  W.put(KEY, pendingDraft({ id: PID2, pending: { id: PID2, at: 950_000 }, box: BOX, files: [{ id: FILE, name: 'porch.png', type: 'image/png', size: 3, inline: false }] }));
  const P = page(W, { card: newCard({ id: '<' + 'c'.repeat(32) + '@pneu.example>' }) });
  const img = P.q('ul.files img');
  assert.equal(img.getAttribute('src'), '/outbox/' + BOX + '/' + FILE);
  assert.ok(W.req('/outbox/' + BOX, 'GET'));
  P.hello(false);
  assert.equal(new URLSearchParams(W.posted('/send/settle')[0].init.body).get('outbox'), BOX);
  await W.answer('/send/settle', 200, { state: 'not-sent', id: PID3 });
  assert.deepEqual([P.field('message_id').value, img.getAttribute('src'), img.hidden], [PID3, '/outbox/' + BOX + '/' + FILE, false]);
  assert.equal(W.reqs.filter((r) => r.url.startsWith('/outbox/') && r.url !== '/outbox/' + BOX).length, 0);
  assert.equal(W.draft(KEY).box, BOX);
  // An upload, the send under the new id, and a discard: the box.
  P.q('input.picker').files = [{ name: 'b.pdf', type: 'application/pdf', size: 10 }];
  P.q('input.picker').dispatch('change');
  assert.equal(P.xhrs[0].url, '/outbox/' + BOX + '?name=b.pdf');
  P.q('ul.files button.remove').click(); // porch.png's
  P.q('ul.files button.remove').click(); // b.pdf's, still going up
  await W.advance(300);
  await P.send();
  const sent = new URLSearchParams(W.posted('/send')[0].init.body);
  assert.deepEqual([sent.get('message_id'), sent.get('outbox')], [PID3, BOX]);
  await W.answer('/send', 409, { state: 'duplicate', error: 'x', at: 1 });
  P.tap('button.cancel');
  P.sheets[0].pick('delete-draft');
  await settled();
  assert.equal(W.posted('/outbox/' + BOX + '/discard').length, 1);
});

test('a new card\'s box is its first id\'s, kept by the draft for good', async () => {
  const W = world();
  await typed(W);
  assert.equal(W.draft(KEY).box, 'a'.repeat(32));
  // A draft from before boxes takes its id's at its next write.
  const W2 = world();
  W2.put(KEY, draft({ id: PID2 }));
  const Q = page(W2, { card: newCard() });
  Q.type('subject', 'x');
  await W2.advance(300);
  assert.deepEqual([W2.draft(KEY).id, W2.draft(KEY).box], [PID2, 'b'.repeat(32)]);
});

test('Delete Draft while the send is out: the draft goes for good, whatever the send answers, and nothing saves it back', async () => {
  for (const a of [[400, { state: 'refused', error: 'No recipients.' }], [200, { state: 'maybe' }], [200, SENT]]) {
    const W = world();
    const A = await typed(W);
    A.type('subject', 'x'); // a save armed
    await A.send();
    A.tap('button.cancel');
    A.sheets[0].pick('delete-draft');
  await settled();
    assert.equal(W.store.has(KEY), false);
    assert.ok(W.posted('/outbox/' + 'a'.repeat(32) + '/discard').length === 1);
    await W.answer('/send', a[0], a[1]);
    A.pagehide();
    await W.advance(1000);
    assert.equal(W.store.has(KEY), false, JSON.stringify(a));
  }
});

test('the card\'s own send refused: a 4xx puts the draft back as it was; a 503 keeps it pending and settles it', async () => {
  let W = world();
  let A = await typed(W);
  await A.send();
  await W.answer('/send', 400, { state: 'refused', error: 'Bad address.' });
  let d = W.draft(KEY);
  assert.deepEqual([d.sent, d.pending, A.inert(), A.note()], [false, undefined, false, 'Bad address.']);
  W = world();
  A = await typed(W);
  await A.send();
  await W.answer('/send', 409, { state: 'duplicate', error: 'Not sent: you sent this message at 14:02.', at: 1 });
  assert.equal(W.draft(KEY).pending, undefined);
  W = world();
  A = await typed(W);
  await A.send();
  await W.answer('/send', 503, { state: 'refused', error: 'pneu couldn\'t record this send\'s outcome.' });
  d = W.draft(KEY);
  assert.deepEqual([d.sent, d.pending && d.pending.id, A.inert(), A.note()], [true, PID, true, C.CHECKING]);
  assert.equal(W.posted('/send/settle').length, 1);
});

test('the card\'s own send answered closed is settled, never sent again', async () => {
  const W = world();
  const A = await typed(W);
  await A.send();
  await W.answer('/send', 409, { state: 'closed' });
  assert.deepEqual(W.draft(KEY).pending, { id: PID, at: W.posted('/send')[0] ? W.draft(KEY).pending.at : 0 });
  assert.equal(W.posted('/send/settle').length, 1);
  await W.answer('/send/settle', 200, { state: 'not-sent', id: PID2 });
  assert.deepEqual([W.draft(KEY).id, W.posted('/send').length], [PID2, 1]);
});

test('Cancel, then back from the cache: the card works again, and a send it had out is settled', async () => {
  const W = world();
  const A = await typed(W);
  A.tap('button.cancel');
  A.sheets[0].pick('save-draft');
  await settled();
  assert.equal(A.went.length, 1);
  A.pageshow(true);
  await A.send();
  assert.equal(W.posted('/send').length, 1);
  // Put away with the send out, and back: settled, not waited on.
  A.pagehide(true);
  A.pageshow(true);
  assert.deepEqual([A.inert(), A.note()], [true, C.CHECKING]);
  A.hello(false);
  assert.equal(W.posted('/send/settle').length, 1);
  await W.answer('/send/settle', 200, SENT);
  assert.deepEqual(A.went.slice(1), ['replace /t/personal/1f']);
});

test('removing the file still uploading lets Send go again', async () => {
  const W = world();
  const A = await typed(W);
  A.q('input.picker').files = [{ name: 'a.pdf', type: 'application/pdf', size: 10 }];
  A.q('input.picker').dispatch('change');
  assert.equal(A.sendOff(), true);
  assert.equal(A.xhrs.length, 1);
  A.q('ul.files button.remove').click();
  assert.deepEqual([A.sendOff(), A.xhrs[0].aborted], [false, true]);
});

test('a slow quote never lands once a send has been tried, whatever it answered', async () => {
  for (const a of [[200, { state: 'maybe' }], [400, { state: 'refused', error: 'x' }]]) {
    const W = world();
    const A = page(W, { card: newCard({ key: 'reply:personal:m@x', inReplyTo: '<m@x>', references: '<m@x>', subject: 'Re: Saturday', to: 'priya@x.example', body: '\nOn Fri, Priya wrote:\n', quoteFrom: '/quote/personal/m%40x' }) });
    await A.send();
    await W.answer('/send', a[0], a[1]);
    const body = A.field('body').value;
    await W.answer('/quote/personal/m%40x', 200, { html: '<p>the original</p>', cids: {} });
    assert.equal(A.field('body').value, body, JSON.stringify(a));
  }
  // Untried, it lands.
  const W = world();
  const A = page(W, { card: newCard({ key: 'reply:personal:m@x', inReplyTo: '<m@x>', subject: 'Re: Saturday', to: 'priya@x.example', body: '\nOn Fri, Priya wrote:\n', quoteFrom: '/quote/personal/m%40x' }) });
  await W.answer('/quote/personal/m%40x', 200, { html: 'the original', cids: {} });
  assert.match(A.field('body').value, /> the original/);
});

test('the quote of what was shown takes the place of the text part\'s, which stays if it can\'t or was edited', async () => {
  const text = 'On Fri, Priya wrote:\n> **Lamp 5** is 2\\-year\n';
  const reply = { key: 'reply:personal:m@x', inReplyTo: '<m@x>', subject: 'Re: Saturday', to: 'priya@x.example', body: '\n' + text, quoteFrom: '/quote/personal/m%40x' };
  const shown = [200, { html: 'Lamp 5 is 2-year', cids: {} }];
  for (const [type, answer, want] of [
    [null, shown, /^\n*On Fri, Priya wrote:\n> Lamp 5 is 2-year\n$/],
    [(v) => 'Yes!' + v, shown, /^Yes!\n*On Fri, Priya wrote:\n> Lamp 5 is 2-year\n$/],
    [(v) => v.replace('Lamp 5', 'Lamp'), shown, /\n> \*\*Lamp\*\* is 2\\-year\n$/],
    [null, [500, {}], /\n> \*\*Lamp 5\*\* is 2\\-year\n$/],
  ]) {
    const W = world();
    const A = page(W, { card: newCard(reply) });
    if (type) A.type('body', type(A.field('body').value));
    await W.answer('/quote/personal/m%40x', answer[0], answer[1]);
    assert.match(A.field('body').value, want);
  }
});

const FKEY = 'pneu:draft:forward:personal:m@x';
const HEAD = '---------- Forwarded message ----------\nFrom: Priya <priya@x.example>\nSubject: Saturday\n\n';
const forwarded = (o) => newCard(Object.assign({
  key: 'forward:personal:m@x', subject: 'Fwd: Saturday', body: '\n' + HEAD + 'the **original**\n', quoteFrom: '/body/personal/m%40x',
  forward: [{ from: '/part/personal/m%40x/3', name: 'a.pdf', type: 'application/pdf', size: 90 }, { from: '/part/personal/m%40x/4', name: 'b.png', type: 'image/png', size: 9 }],
}, o));
const copied = (n, name, type) => JSON.stringify({ id: n.repeat(64), name, type, size: 100, inline: false });

test('a forward carries what was shown, unquoted, and its files by the server\'s own copy; untouched it is no draft', async () => {
  const W = world();
  const A = page(W, { card: forwarded() });
  await W.answer('/body/personal/m%40x', 200, { html: 'the original', cids: {} });
  assert.match(A.field('body').value, /^\n+---------- Forwarded message ----------\nFrom: .*\nSubject: Saturday\n\nthe original\n$/);
  const box = '/outbox/' + PID.slice(1, 33);
  assert.deepEqual([A.xhrs.length, A.xhrs[0].url], [1, box + '/part/personal/m%40x/3'], 'one at a time');
  A.xhrs[0].answer(200, copied('a', 'a.pdf', 'application/pdf'));
  assert.equal(A.xhrs[1].url, box + '/part/personal/m%40x/4');
  A.xhrs[1].answer(200, copied('b', 'b.png', 'image/png'));
  await W.advance(1000);
  assert.equal(W.store.has(FKEY), false);
  A.tap('button.cancel');
  A.pagehide();
  await W.advance(1000);
  assert.deepEqual([A.went, A.sheets.length, W.store.has(FKEY)], [['replace /later'], 0, false]);
});

test('a forward\'s draft has its files, and opened again copies none of them anew', async () => {
  const W = world();
  const A = page(W, { card: forwarded() });
  A.xhrs[0].answer(200, copied('a', 'a.pdf', 'application/pdf'));
  A.type('to', 'sam@x.example');
  await W.advance(1000);
  assert.equal(A.sendOff(), true, 'not while a file is being copied');
  A.xhrs[1].answer(404, '');
  await W.advance(1000);
  assert.equal(A.sendOff(), false);
  assert.match(A.q('ul.files').textContent, /no longer in the mail/);
  const d = W.draft(FKEY);
  assert.deepEqual([d.to, d.files.map((f) => f.name + ' ' + (f.id || ''))], ['sam@x.example', ['a.pdf ' + 'a'.repeat(64), 'b.png ']]);
  const B = page(W, { card: forwarded({ id: PID2 }) });
  assert.deepEqual([B.xhrs.length, B.field('message_id').value, B.field('to').value], [0, PID, 'sam@x.example']);
});

test('Cancel on an untouched reply whose quote came by fetch leaves and stores nothing', async () => {
  const W = world();
  const A = page(W, { card: newCard({ key: 'reply:personal:m@x', inReplyTo: '<m@x>', subject: 'Re: Saturday', to: 'priya@x.example', body: '\nOn Fri, Priya wrote:\n', quoteFrom: '/quote/personal/m%40x' }) });
  await W.answer('/quote/personal/m%40x', 200, { html: 'the original', cids: {} });
  A.tap('button.cancel');
  A.pagehide();
  await W.advance(1000);
  assert.deepEqual([A.went, A.sheets.length, W.store.has(RKEY)], [['replace /later'], 0, false]);
  // An edit not yet saved is: then it leaves.
  const B = page(W, { card: newCard({ key: 'reply:personal:m@x', inReplyTo: '<m@x>', subject: 'Re: Saturday', to: 'priya@x.example', body: '\nOn Fri, Priya wrote:\n' }) });
  B.type('body', 'Yes!' + B.field('body').value);
  B.tap('button.cancel');
  B.sheets[0].pick('save-draft');
  await settled();
  assert.match(W.draft(RKEY).body, /^Yes!/);
});

test('a pasted or dropped file on the card is attached, an image too, never an [image: …] line', async () => {
  const W = world();
  const A = await typed(W);
  const png = { name: 'shot.png', type: 'image/png', size: 40, slice: () => ({ arrayBuffer: () => Promise.resolve(new Uint8Array([0x89, 0x50, 0x4e, 0x47, 13, 10, 26, 10]).buffer) }) };
  const paste = A.field('body').dispatch('paste', { clipboardData: { files: [png], types: ['Files'] } });
  assert.equal(paste.defaultPrevented, true);
  await settled();
  const drop = A.field('body').dispatch('drop', { dataTransfer: { types: ['Files'], files: [Object.assign({}, png, { name: 'b.png' })], items: [{ kind: 'file', type: 'image/png' }] } });
  assert.equal(drop.defaultPrevented, true);
  await settled();
  assert.doesNotMatch(A.field('body').value, /\[image:/);
  const files = [...A.q('ul.files').children].map((li) => li.querySelector('.name').textContent);
  assert.deepEqual(files, ['shot.png', 'b.png']);
  assert.equal(A.xhrs[0].url, '/outbox/' + 'a'.repeat(32) + '?name=shot.png');
});

// ---- restoring ---------------------------------------------------------------------

test('a submitted draft reopens as sent under its id, a second restore changes nothing, and Send is the same send', async () => {
  const W = world();
  W.put(KEY, draft({ sent: true, told: 'maybe', files: [{ id: FILE, name: 'a.pdf', type: 'application/pdf', size: 3, inline: false }] }));
  const P = page(W, { card: newCard({ id: PID2 }) });
  assert.deepEqual([P.field('message_id').value, P.note(), P.inert()], [PID, C.TOLD.maybe, false]);
  P.pageshow(true);
  P.pageshow(true);
  assert.equal(P.q('ul.files').children.length, 1);
  await P.send();
  const sentWith = new URLSearchParams(W.posted('/send')[0].init.body);
  assert.equal(sentWith.get('message_id'), PID);
  assert.equal(W.draft(KEY).idAt, 900_000); // the first submit's
});

test('a pending draft, or the words of one, under another id than the page\'s are not this page\'s', () => {
  const W = world();
  W.put(KEY, pendingDraft({ told: undefined }));
  // The server re-rendered the form with its own id, an error above it.
  const P = page(W, { card: newCard({ id: PID2, error: 'Bad address.' }) });
  assert.deepEqual([P.inert(), P.field('message_id').value], [false, PID2]);
  const W2 = world();
  W2.put(KEY, draft({ sent: true, told: 'maybe' }));
  const Q = page(W2, { card: newCard({ id: PID2, error: 'Bad address.' }) });
  assert.deepEqual([Q.field('message_id').value, Q.note()], [PID2, '']);
});

test('a #sent on the phone is nobody\'s: no marker settled, no "Sent" kept, the URL left alone', () => {
  const W = world();
  const L = page(W, { path: '/later', hash: '#sent', session: { 'pneu:sending': JSON.stringify({ key: KEY, id: PID, at: 999_000 }) } });
  W.put(KEY, draft({ sent: true }));
  assert.deepEqual([L.went, L.session.getItem('pneu:flash'), L.session.getItem('pneu:sending') !== null], [[], null, true]);
  // The desk's: settled, and said.
  const D = page(world(), { desk: true, path: '/later', hash: '#sent', session: { 'pneu:sending': JSON.stringify({ key: KEY, id: PID, at: 999_000 }) } });
  assert.deepEqual(D.went, ['url /later']);
  assert.equal(JSON.parse(D.session.getItem('pneu:flash')).text, 'Sent');
});

test('a send that doesn\'t say, over a draft another page has settled since: the card shows the stored draft, editable', async () => {
  for (const fail of [(W) => W.fail('/send'), (W) => W.answer('/send', 200, { state: 'sending' }), (W) => W.answer('/send', 502, '<html>')]) {
    const W = world();
    const A = await typed(W);
    await A.send();
    A.leave(); // no storage event reaches it
    W.put(KEY, Object.assign(W.draft(KEY), { pending: undefined, id: PID2, sent: false, told: 'not-sent', rev: 5 }));
    await fail(W);
    assert.deepEqual([A.inert(), A.sendOff(), A.field('message_id').value, A.note()], [false, false, PID2, C.TOLD['not-sent']]);
    assert.equal(W.posted('/send/settle').length, 0);
  }
});

test('a card open beside another takes each of its writes as it lands: a save, then its send', async () => {
  const W = world();
  W.put(KEY, draft());
  const A = page(W, { card: newCard() });
  const B = page(W, { card: newCard() });
  A.type('subject', 'Saturday, at nine');
  await W.advance(300);
  assert.deepEqual([B.field('subject').value, B.note()], ['Saturday, at nine', '']);
  await A.send();
  await settled();
  assert.deepEqual([B.inert(), B.note()], [true, C.CHECKING]);
  await W.answer('/send', 200, SENT);
  await settled();
  assert.deepEqual(B.went, ['replace /later']); // sent from A: nothing left to show
});

test('a card that missed the writes while hidden takes the stored draft when it shows again', async () => {
  const W = world();
  W.put(KEY, draft());
  const A = page(W, { card: newCard() });
  A.hide();
  A.leave();
  W.put(KEY, draft({ subject: 'moved on', rev: 4 }));
  A.gone = false;
  A.show();
  await settled();
  assert.equal(A.field('subject').value, 'moved on');
  // Its next edit writes over that version.
  A.type('body', 'mine');
  await W.advance(300);
  assert.deepEqual([W.draft(KEY).body, W.draft(KEY).rev], ['mine', 5]);
});

// ---- the second review ------------------------------------------------------------

test('every draft write on the phone is under the drafts lock: a save waits out another page\'s hold and reads the draft again inside it', async () => {
  const W = world();
  const A = await typed(W);
  const release = await W.hold();
  A.type('body', 'mine');
  await W.advance(300);
  assert.equal(W.draft(KEY).body, 'See you at nine.'); // nothing while another page holds it
  // That page sends it meanwhile.
  const at = W.now;
  W.put(KEY, Object.assign(W.draft(KEY), { sent: true, pending: { id: PID, at }, rev: 2 }));
  await release();
  assert.deepEqual([W.draft(KEY).body, W.draft(KEY).pending], ['See you at nine.', { id: PID, at }]);
  assert.deepEqual([A.inert(), A.note()], [true, C.CHECKING]);
});

test('a card with an edit not yet saved keeps it over another card\'s save of the same draft, written under the lock', async () => {
  const W = world();
  W.put(KEY, draft());
  const A = page(W, { card: newCard() });
  const B = page(W, { card: newCard() });
  B.type('body', 'from B');
  A.type('subject', 'from A'); // its save not yet due
  await W.advance(300);        // B's save lands first; A hears it, edits in hand
  const d = W.draft(KEY);
  assert.deepEqual([d.subject, d.body, d.rev], ['from A', 'See you at nine.', 2]);
  assert.deepEqual([A.note(), A.flashes], ['', []]);
});

test('a send and another card\'s autosave of one draft, both asked for at once: one at a time, and the send\'s answer lands', async () => {
  const W = world();
  W.put(KEY, draft());
  const A = page(W, { card: newCard() });
  const B = page(W, { card: newCard() });
  B.leave(); // as stale as it gets
  B.type('body', 'B was here');
  await W.advance(299);
  A.tap('button.send'); // asks for the lock first
  await W.advance(1);   // B's save asks next
  assert.deepEqual(W.draft(KEY).body, 'See you at nine.');
  assert.deepEqual(W.draft(KEY).pending.id, PID);
  assert.deepEqual([B.inert(), B.field('body').value], [true, 'See you at nine.']);
  await W.answer('/send', 200, SENT);
  assert.deepEqual([W.store.has(KEY), A.went], [false, ['replace /t/personal/1f']]);
});

test('without Web Locks the card saves but never sends, and says why', async () => {
  const W = world();
  const P = page(W, { card: newCard(), noLocks: true });
  P.type('to', 'priya@x.example');
  P.type('body', 'See you at nine.');
  await W.advance(300);
  assert.equal(W.draft(KEY).body, 'See you at nine.');
  await P.send();
  assert.deepEqual([W.posted('/send').length, W.draft(KEY).pending, W.draft(KEY).sent], [0, undefined, false]);
  assert.equal(P.note(), 'Not sent: this browser can’t send safely from here (it has no Web Locks). Update it, or send from the desk.');
});

test('a card keeps its unsaved edits only over the same draft unsent: a draft deleted and made anew elsewhere is taken whole', async () => {
  const W = world();
  W.put(KEY, draft({ sent: true, told: 'sent-no-copy', nonce: 'ab'.repeat(16), box: 'a'.repeat(32) }));
  const B = page(W, { card: newCard() });
  B.leave();
  // Another card deletes it, and a third starts another under the key.
  const A = page(W, { card: newCard() });
  A.type('subject', 'x');
  A.tap('button.cancel');
  A.sheets[0].pick('delete-draft');
  await settled();
  assert.equal(W.store.has(KEY), false);
  const A2 = page(W, { card: newCard({ id: PID2 }) });
  A2.type('to', 'sam@x.example');
  A2.type('body', 'Another message.');
  await W.advance(300);
  const replacement = W.store.get(KEY);
  // B's edits to the old one: the replacement is another draft.
  B.type('body', 'B edits');
  await W.advance(300);
  assert.equal(W.store.get(KEY), replacement);
  assert.deepEqual([B.field('body').value, B.field('to').value, B.field('message_id').value, B.note()], ['Another message.', 'sam@x.example', PID2, 'This draft changed in another window: this is what was saved there.']);
  // The same draft, unsent: B's edits are kept over it.
  A2.type('subject', 'Hello');
  await W.advance(300);
  B.type('body', 'B again');
  await W.advance(300);
  assert.deepEqual([W.draft(KEY).body, W.draft(KEY).subject, W.draft(KEY).nonce], ['B again', '', JSON.parse(replacement).nonce]);
});

test('a settle that answers for a version the card wasn\'t showing: the card takes the stored draft whole, and sends what it shows', async () => {
  const W = world();
  W.put(KEY, draft({ to: 'old@x.example' }));
  const A = page(W, { card: newCard() });
  const B = page(W, { card: newCard() });
  B.leave(); // it hears nothing of A's edit or send
  A.type('to', 'new@x.example');
  await W.advance(300);
  await A.send();
  B.type('subject', 'B typing'); // not yet saved: lost, and said
  B.hello(false);
  await W.answer('/send/settle', 200, { state: 'not-sent', id: PID2 });
  assert.deepEqual([B.field('to').value, B.field('subject').value, B.field('message_id').value, B.inert(), B.note()], ['new@x.example', 'Saturday', PID2, false, 'This draft changed in another window: this is what was saved there.']);
  await W.advance(10);
  await B.send();
  const sent = new URLSearchParams(W.posted('/send')[1].init.body);
  assert.deepEqual([sent.get('to'), sent.get('message_id')], ['new@x.example', PID2]);
});

test('a draft deleted and made anew is another version: a stale card can neither delete nor send it', async () => {
  for (const act of ['delete', 'send']) {
    const W = world();
    const A = await typed(W);
    const B = page(W, { card: newCard() });
    B.leave();
    assert.equal(W.draft(KEY).rev, 1);
    // A clears it to the server's own fields: it goes. Then another.
    A.type('to', '');
    A.type('body', '');
    await W.advance(300);
    assert.equal(W.store.has(KEY), false);
    A.type('to', 'sam@x.example');
    A.type('body', 'Another message.');
    await W.advance(300);
    const replacement = W.store.get(KEY);
    assert.deepEqual([W.draft(KEY).rev, W.draft(KEY).id], [1, PID]); // the same id and idAt as the first
    if (act === 'delete') {
      B.type('subject', 'x');
      B.tap('button.cancel');
      B.sheets[0].pick('delete-draft');
      await settled();
    } else await B.send();
    assert.equal(W.store.get(KEY), replacement, act);
    assert.deepEqual([W.posted('/send').length, B.field('to').value], [0, 'sam@x.example'], act);
  }
});

test('only the latest ask of the files held counts: an older answer never marks a file gone', async () => {
  // The ask a card makes as it loads is the latest, and counts.
  const W0 = world();
  W0.put(KEY, draft({ files: [{ id: FILE, name: 'a.pdf', type: 'application/pdf', size: 3, inline: false }] }));
  const P0 = page(W0, { card: newCard() });
  await W0.answer('/outbox/' + 'a'.repeat(32), 200, { ids: [] });
  assert.match(P0.q('ul.files li .state').textContent, /no longer here/);
  const W = world();
  W.put(KEY, draft({ files: [{ id: FILE, name: 'a.pdf', type: 'application/pdf', size: 3, inline: false }] }));
  const P = page(W, { card: newCard() });
  P.pageshow(true);
  await settled(); // the card takes the stored draft under the drafts lock
  const gets = W.reqs.filter((r) => r.url === '/outbox/' + 'a'.repeat(32) && r.method === 'GET');
  assert.equal(gets.length, 2);
  gets[1].answer(200, JSON.stringify({ ids: [FILE] }));
  await settled();
  gets[0].answer(200, JSON.stringify({ ids: [] }));
  await settled();
  const li = P.q('ul.files li');
  assert.deepEqual([li.className, li.querySelector('.state').textContent], ['', '']);
});

test('a settle out for an attempt the draft has left: once its answer is in, the attempt it is on is asked about at once', async () => {
  const W = world();
  const A = await typed(W);
  await A.send();
  A.hide();
  A.show();
  await settled();
  A.hello(false); // its own send unseen while hidden: settled
  assert.equal(W.posted('/send/settle').length, 1);
  // The send itself refused for its form: the draft as it was, and sent again.
  await W.answer('/send', 400, { state: 'refused', error: 'Bad address.' });
  assert.equal(A.inert(), false);
  await W.advance(10);
  await A.send();
  await W.fail('/send'); // its answer lost: settled, but the first settle is out
  assert.equal(W.posted('/send/settle').length, 1);
  await W.answer('/send/settle', 200, { state: 'maybe' }); // for the attempt before: dropped
  assert.equal(W.posted('/send/settle').length, 2);
  await W.answer('/send/settle', 200, SENT);
  assert.deepEqual(A.went, ['replace /t/personal/1f']);
});

test('the retry cap\'s maybe shows on a card whose own send never answered', async () => {
  const W = world();
  const A = await typed(W);
  await A.send();
  A.hide();
  A.show();
  await settled();
  A.hello(false);
  for (let i = 0; i < 200; i++) {
    const r = W.req('/send/settle');
    if (!r) break;
    r.answer(200, '{"state":"sending"}');
    await settled();
    await W.advance(2000);
  }
  assert.equal(W.posted('/send/settle').length, 150);
  assert.deepEqual([A.busy, A.note()], ['Sending…', C.TOLD.maybe]);
});

test('a card whose draft was deleted, back from the cache, leaves at once', async () => {
  const W = world();
  const A = page(W, { card: newCard() });
  A.type('to', 'priya@x.example'); // its save not yet made
  A.tap('button.cancel');
  A.sheets[0].pick('delete-draft');
  await settled();
  assert.deepEqual(A.went, ['replace /later']);
  A.pageshow(true);
  assert.deepEqual(A.went, ['replace /later', 'replace /later']);
});

test('a form past what the server reads is never sent nor made pending, and the card says so', async () => {
  const W = world();
  const A = await typed(W);
  const rest = C.formSize(C.cardFields(KEY, Object.assign(W.draft(KEY), { body: '', pending: { id: PID, at: 1 } })));
  A.type('body', 'x'.repeat(C.MAX_FORM - rest + 1));
  await W.advance(300);
  await A.send();
  assert.deepEqual([W.posted('/send').length, W.draft(KEY).pending, W.draft(KEY).sent], [0, undefined, false]);
  assert.equal(A.note(), 'Not sent: this message is too long to send (over 4.2 MB as a form). Shorten it, or send it from the desk.');
  A.type('body', 'x'.repeat(C.MAX_FORM - rest));
  await W.advance(300);
  await A.send();
  assert.equal(W.posted('/send').length, 1);
  assert.equal(W.posted('/send')[0].init.body.toString().length, C.MAX_FORM);
});

test('a retired send\'s late answer is nobody\'s, with a second send out: that one stays live', async () => {
  const W = world();
  const A = await typed(W);
  await A.send();
  A.hide();
  const L = page(W, {});
  L.hello();
  await W.answer('/send/settle', 200, { state: 'not-sent', id: PID2 });
  A.show();
  await settled();
  await W.advance(10);
  await A.send();
  assert.equal(W.posted('/send').length, 2);
  W.posted('/send')[0].answer(200, JSON.stringify(SENT));
  await settled();
  assert.deepEqual([A.busy, A.inert(), A.went, W.draft(KEY).pending.id], ['Sending…', true, [], PID2]);
  await W.answer('/send', 200, SENT);
  assert.deepEqual(A.went, ['replace /t/personal/1f']);
});

test('nothing but Send\'s tap posts /send: every request pages settling drafts make, whatever they are answered', async () => {
  const W = world();
  W.put(KEY, pendingDraft());
  W.put(RKEY, pendingDraft({ subject: 'Re: Saturday', reply: { inReplyTo: '<m@x>', references: '<m@x>' } }));
  const L = page(W, {});
  const P = page(W, { card: newCard() });
  const answers = [[200, { state: 'sending' }], [409, { state: 'closed' }], [503, { state: 'refused', error: 'x' }], [400, { state: 'refused', error: 'x' }], [200, '<html>'], null, [200, { state: 'maybe' }], [200, { state: 'not-sent', id: PID2 }]];
  for (const a of answers) {
    L.hello();
    P.hello(false);
    for (let r; (r = W.req('/send/settle'));) {
      if (a) r.answer(a[0], typeof a[1] === 'string' ? a[1] : JSON.stringify(a[1])); else r.fail();
      await settled();
    }
    await W.advance(3000);
    L.hide(); L.show(); P.hide(); P.show();
    await settled();
  }
  assert.deepEqual([...new Set(W.reqs.map((r) => r.method + ' ' + r.url))], ['POST /send/settle']);
  assert.ok(W.posted('/send/settle').length >= answers.length * 2);
});

// ---- the third review ---------------------------------------------------------------

const CHANGED_WORDS = 'This draft changed in another window: this is what was saved there.';
const NOT_DELETED = 'Not deleted: this draft changed in another window. This is what was saved there.';
const storageEv = (P) => P.window.fire(new Ev('storage', { key: KEY }));

test('Send sends what the card showed at the tap: a draft another page changed before the lock came is shown, not sent', async () => {
  const W = world();
  const A = await typed(W);
  // Another page's write, heard while it holds the lock: the card's
  // reconcile asks for the lock ahead of the tap.
  let release = await W.hold();
  W.put(KEY, Object.assign(W.draft(KEY), { to: 'newperson@x.example', rev: 2 }));
  storageEv(A);
  A.tap('button.send');
  assert.equal(A.inert(), true); // from the tap nothing on the card changes what goes
  await release();
  assert.deepEqual([W.posted('/send').length, W.draft(KEY).pending, W.draft(KEY).sent], [0, undefined, false]);
  assert.deepEqual([A.field('to').value, A.inert(), A.note()], ['newperson@x.example', false, CHANGED_WORDS]);
  // Not heard at all (a card the event hasn't reached): the same.
  W.put(KEY, Object.assign(W.draft(KEY), { to: 'third@x.example', rev: 3 }));
  await A.send();
  assert.deepEqual([W.posted('/send').length, A.field('to').value, A.note()], [0, 'third@x.example', CHANGED_WORDS]);
  // The card's own save, waiting ahead of the tap, is no change.
  release = await W.hold();
  A.type('subject', 'Saturday at nine');
  await W.advance(300);
  A.tap('button.send');
  await release();
  assert.equal(W.posted('/send').length, 1);
  const sent = new URLSearchParams(W.posted('/send')[0].init.body);
  assert.deepEqual([sent.get('to'), sent.get('subject')], ['third@x.example', 'Saturday at nine']);
});

test('Delete Draft deletes the draft the sheet opened on: one replaced since is shown, not deleted, nor its files', async () => {
  const W = world();
  const A = await typed(W);
  A.type('subject', 'x');
  A.tap('button.cancel');
  assert.equal(A.sheets.length, 1);
  // Another page replaces the draft while the sheet is open.
  const replacement = JSON.stringify(draft({ to: 'sam@x.example', body: 'Another message.', id: PID2, nonce: 'cd'.repeat(16), box: 'b'.repeat(32), rev: 1 }));
  W.store.set(KEY, replacement);
  storageEv(A);
  await settled();
  A.sheets[0].pick('delete-draft');
  await settled();
  assert.equal(W.store.get(KEY), replacement);
  assert.equal(W.reqs.filter((r) => r.url.endsWith('/discard')).length, 0);
  assert.deepEqual([A.went, A.field('to').value, A.note()], [[], 'sam@x.example', NOT_DELETED]);
  // A sheet whose card's own save lands while it is open deletes what
  // that save wrote, and the box's files.
  A.type('subject', 'y');
  A.tap('button.cancel');
  await W.advance(300);
  assert.equal(W.draft(KEY).subject, 'y');
  A.sheets[1].pick('delete-draft');
  await settled();
  assert.equal(W.store.has(KEY), false);
  assert.equal(W.posted('/outbox/' + 'b'.repeat(32) + '/discard').length, 1);
  assert.deepEqual(A.went, ['replace /later']);
});

test('back from the cache with its save still waiting for the lock: the card keeps the edit, and it is what is stored', async () => {
  // The save asked for at hide, then back: the save first.
  let W = world();
  let A = await typed(W);
  let release = await W.hold();
  A.type('to', 'priya.k@x.example');
  A.hide();
  A.pagehide(true);
  A.pageshow(true);
  await release();
  assert.deepEqual([A.field('to').value, W.draft(KEY).to], ['priya.k@x.example', 'priya.k@x.example']);
  // Another card's save of the same draft, unsent, landed meanwhile: the
  // card's own form over it, as a reconcile keeps it.
  W = world();
  A = await typed(W);
  release = await W.hold();
  A.type('to', 'priya.k@x.example');
  A.hide();
  W.put(KEY, Object.assign(W.draft(KEY), { subject: 'from B', rev: 2 }));
  A.pagehide(true);
  A.pageshow(true);
  await release();
  assert.deepEqual([A.field('to').value, A.field('subject').value], ['priya.k@x.example', '']);
  assert.deepEqual([W.draft(KEY).to, W.draft(KEY).subject, W.draft(KEY).rev], ['priya.k@x.example', '', 3]);
  // An edit whose save hasn't asked yet: kept over the same draft, and stored.
  W = world();
  A = await typed(W);
  release = await W.hold();
  A.type('to', 'priya.k@x.example');
  A.pageshow(true);
  await release();
  assert.deepEqual([A.field('to').value, W.draft(KEY).to], ['priya.k@x.example', 'priya.k@x.example']);
});

test('a Send refused on the card keeps the autosave: the edit the tap took off the timer is stored, without pending', async () => {
  const W = world();
  const A = await typed(W);
  const rest = C.formSize(C.cardFields(KEY, Object.assign(W.draft(KEY), { body: '', pending: { id: PID, at: 1 } })));
  const big = 'x'.repeat(C.MAX_FORM - rest + 1);
  A.type('body', big);
  await A.send(); // within the 300 ms
  assert.match(A.note(), /too long to send/);
  A.hide();
  await W.advance(1000);
  const d = W.draft(KEY);
  assert.deepEqual([d.body.length, d.pending, d.sent, W.posted('/send').length], [big.length, undefined, false, 0]);
});

test('an ask again is its attempt\'s: a list\'s timer never settles a send tapped since', async () => {
  const W = world();
  W.put(KEY, pendingDraft());
  const L = page(W, {});
  L.hello();
  await W.answer('/send/settle', 200, { state: 'sending' }); // asked again 2 s on
  // Settled elsewhere meanwhile, and sent again from a card 1 ms before
  // that timer: the timer isn't the new send's.
  W.put(KEY, draft({ id: PID2, told: 'not-sent', rev: 5 }));
  await W.advance(1998);
  const A = page(W, { card: newCard() });
  await A.send();
  assert.deepEqual([W.posted('/send').length, W.draft(KEY).pending.id], [1, PID2]);
  await W.advance(2);
  assert.equal(W.posted('/send/settle').length, 1);
  // The send's own recovery is its own: its answer lost, its card settles it.
  await W.fail('/send');
  assert.equal(W.posted('/send/settle').length, 2);
  assert.equal(new URLSearchParams(W.posted('/send/settle')[1].init.body).get('message_id'), PID2);
});

test('the desk\'s drafts are the last writer\'s, as before the phone\'s card: two new messages typed at once each keep their own text', async () => {
  const W = world();
  const D1 = page(W, { desk: true, card: newCard() });
  const D2 = page(W, { desk: true, card: newCard() });
  D1.type('body', 'from one');
  D2.type('body', 'from two');
  await W.advance(300);
  assert.deepEqual([D1.field('body').value, D2.field('body').value, W.draft(KEY).body], ['from one', 'from two', 'from two']);
  assert.deepEqual([D1.flashes, D2.flashes], [[], []]);
  assert.deepEqual([W.draft(KEY).rev, W.draft(KEY).nonce], [undefined, undefined]);
});

test('a draft cleared away and made anew takes a box of its own: its first id\'s, not the cleared draft\'s', async () => {
  const W = world();
  // Settled once: its id the second, its box the first's.
  W.put(KEY, draft({ id: PID2, told: 'not-sent', box: 'a'.repeat(32), nonce: 'ab'.repeat(16) }));
  const A = page(W, { card: newCard() });
  assert.equal(A.field('message_id').value, PID2);
  for (const f of ['to', 'subject', 'body']) A.type(f, '');
  await W.advance(300);
  assert.equal(W.store.has(KEY), false);
  A.type('to', 'sam@x.example');
  A.type('body', 'Another message.');
  await W.advance(300);
  const d = W.draft(KEY);
  assert.deepEqual([d.id, d.box], [PID2, 'b'.repeat(32)]);
  assert.notEqual(d.nonce, 'ab'.repeat(16));
  A.q('input.picker').files = [{ name: 'b.pdf', type: 'application/pdf', size: 10 }];
  A.q('input.picker').dispatch('change');
  assert.equal(A.xhrs[0].url, '/outbox/' + 'b'.repeat(32) + '?name=b.pdf');
});

// ---- app.js's side: the Reply sheet and the hello -------------------------------
// Cut out of app.js as written (phoneback.test.js's way), given fakes.

const APP = fs.readFileSync(path.join(__dirname, 'static', 'app.js'), 'utf8');
function cutApp(names) {
  return names.map((n) => {
    const m = [...APP.matchAll(new RegExp('^  function ' + n + '\\(.*\\{\\n[^]*?^  \\}$', 'gm'))];
    assert.equal(m.length, 1, n);
    return m[0][0];
  }).join('\n');
}

test('the strip\'s Reply and the More sheet\'s Reply and Forward open the selected message\'s card, by openCard', () => {
  const opened = [], sheets = [];
  const button = { dataset: { act: 'reply' }, attrs: {}, setAttribute(k, v) { this.attrs[k] = v; } };
  const all = { dataset: { msgid: 'm%40x', account: 'work', replyAll: '' } }, one = { dataset: { msgid: 'n%40x' } }, none = { dataset: {} };
  const root = { dataset: { account: 'personal' }, querySelector: () => ({ textContent: 'Saturday' }) };
  const ctx = vm.createContext({
    touch: Object.assign({}, touchJS, { sheet: (s) => sheets.push(s), setIcon: (b, n) => { b.ico = n; } }),
    T: { root, items: [all, one, none], sel: 0 },
    stripEl: { querySelector: () => button },
    cur: (c) => c.items[c.sel] || null,
    paneBusy: () => false,
    threadState: () => ({ flagged: false }),
    whenReady: (f) => f,
    subjectOf: (h) => h.textContent,
    touchReleased: () => {},
    Pneu: { compose: { openCard: (u) => opened.push(u) } },
    location: { set href(v) { opened.push('href ' + v); } },
  });
  vm.runInContext(cutApp(['answer', 'answerURL', 'replyVerb', 'replySync', 'openCompose', 'moreSheet']), ctx);
  for (const [sel, want] of [
    [0, ['reply-all', 'Reply All', '/reply/work/m%40x?all=1', 'reply,forward,star,unread,spam']],
    [1, ['reply', 'Reply', '/reply/personal/n%40x', 'forward,star,unread,spam']],
  ]) {
    ctx.T.sel = sel;
    vm.runInContext('replySync(); answer(replyVerb())(); moreSheet();', ctx);
    const sheet = sheets.pop();
    assert.deepEqual([button.ico, button.attrs['aria-label'], opened.pop(), sheet.items.map((i) => i.id).join()], want);
    assert.equal(button.hidden, false);
    // The sheet is about the message it opened on, whatever is selected since.
    ctx.T.sel = 2;
    sheet.pick('forward');
    assert.equal(opened.pop(), want[2].replace('/reply/', '/forward/').replace('?all=1', ''));
    sheet.pick('reply');
    assert.equal(opened.pop(), want[2].replace('?all=1', ''));
  }
  vm.runInContext('replySync(); answer(replyVerb())();', ctx);
  assert.equal(button.hidden, true);
  assert.deepEqual(opened, []);
});

test('every hello of an online page\'s stream settles the phone\'s drafts, with a toast on a list or a thread', () => {
  const m = APP.match(/hello: function \(h\) \{\n\s+onHello\(h\);\n\s+settleDrafts\(\);\n\s+\},/);
  assert.ok(m, 'the resume hello calls settleDrafts');
  const calls = [];
  for (const [roots, toast] of [[{ L: { root: {} }, T: { root: null } }, true], [{ L: { root: null }, T: { root: {} } }, true], [{ L: { root: null }, T: { root: null } }, false]]) {
    const flashes = [];
    const ctx = vm.createContext(Object.assign({ Pneu: { compose: { settleAll: (o) => calls.push(o) } }, flash: (...a) => flashes.push(a) }, roots));
    vm.runInContext(cutApp(['settleDrafts']) + '\nsettleDrafts();', ctx);
    const o = calls.pop();
    assert.equal(typeof o.toast === 'function', toast);
    if (toast) { o.toast('Not sent: x', 'error', null); assert.deepEqual(flashes, [['Not sent: x', 'error', null]]); }
  }
});
