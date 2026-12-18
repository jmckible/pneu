// node --test web/card.test.js — the phone's compose card and its settling
// as compose.js wires them (docs/phone-compose.md, sections 4 and 8), the
// whole script run in a vm against fakes: a DOM shaped as compose.html's
// card, one localStorage shared by every page of a world (each write a
// storage event on the others, as a browser's), fetches answered by hand,
// timers on a clock the test moves, and the page's visibility, pagehide
// and pageshow. A list page is the same script with no form on it.
'use strict';

const test = require('node:test');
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

// ---- a world: one origin's storage, clock and network ---------------------

function world() {
  const W = { now: 1_000_000, store: new Map(), pages: [], timers: [], seq: 0, reqs: [], log: [] };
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
  return {
    get length() { return s.size; },
    key: (i) => [...s.keys()][i] ?? null,
    getItem: (k) => (s.has(k) ? s.get(k) : null),
    setItem(k, v) {
      if (P.quota) throw new Error('QuotaExceededError');
      const old = s.has(k) ? s.get(k) : null;
      s.set(k, String(v));
      tell(k, old, String(v));
    },
    removeItem(k) { const old = s.has(k) ? s.get(k) : null; s.delete(k); if (old !== null) tell(k, old, null); },
    clear() { s.clear(); tell(null, null, null); },
  };
}
function session() {
  const m = new Map();
  return { m, get length() { return m.size; }, key: (i) => [...m.keys()][i] ?? null, getItem: (k) => (m.has(k) ? m.get(k) : null), setItem: (k, v) => m.set(k, String(v)), removeItem: (k) => m.delete(k) };
}

// page loads compose.js as a phone page of W: o.card (cardDOM's options)
// for the card, else a list. o.desk: no data-phone. o.path, o.search, o.state.
function page(W, o) {
  o = o || {};
  const P = { W, went: [], toasts: [], sheets: [], flashes: [], xhrs: [], quota: false, gone: false };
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
    flash: (text, kind) => P.flashes.push({ text, kind }),
    storedView: () => '/later',
    writeHeaders: (hd) => Object.assign({}, hd, { 'X-Pneu-Window': 'w1' }),
    assembleMailDocument: (html) => ({ srcdoc: html }),
  };
  const sandbox = {
    document: doc, location, history, fetch, XMLHttpRequest, Event: Ev, URL, URLSearchParams, AbortController, console,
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
  P.send = () => P.tap('button.send');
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
  P.send();
  assert.equal(W.posted('/send').length, 1);
});

test('the send\'s fetch: URL-encoded, same-origin, no redirect, JSON asked for once, no deadline of its own; the draft pending first', async () => {
  const W = world();
  const P = await typed(W);
  P.send();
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
  P.send();
  assert.equal(W.posted('/send').length, 0);
  assert.match(P.note(), /couldn’t save the draft first/);
  assert.equal(W.draft(KEY).pending, undefined);
  // Another page wrote it since this one last did: nothing sent, and the
  // card takes the stored draft.
  P.quota = false;
  W.put(KEY, pendingDraft({ rev: 9 }));
  P.send();
  assert.equal(W.posted('/send').length, 0);
  assert.equal(P.inert(), true);
  assert.equal(P.note(), C.CHECKING);
});

test('while the send is out the card is Sending…, inert, Send and the paperclip off, and no settle asks; hidden, a settle may', async () => {
  const W = world();
  const P = await typed(W);
  P.send();
  assert.equal(P.q('.top .title').textContent, 'Sending…');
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
    P.send();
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
  P.send();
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
  A.send();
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
  A.send();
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
  A.send();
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
  A.send();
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
  P.send();
  assert.equal(new URLSearchParams(W.posted('/send')[0].init.body).get('account'), 'work');
});

test('a not-sent\'s new id: the chips\' thumbnails and the files held are asked of its outbox', async () => {
  const W = world();
  W.put(KEY, pendingDraft({ files: [{ id: FILE, name: 'porch.png', type: 'image/png', size: 3, inline: false }] }));
  const P = page(W, { card: newCard() });
  const img = P.q('ul.files img');
  assert.equal(img.getAttribute('src'), '/outbox/' + 'a'.repeat(32) + '/' + FILE);
  P.hello(false);
  await W.answer('/send/settle', 200, { state: 'not-sent', id: PID2 });
  assert.deepEqual([img.getAttribute('src'), img.hidden], ['/outbox/' + 'b'.repeat(32) + '/' + FILE, false]);
  assert.ok(W.req('/outbox/' + 'b'.repeat(32), 'GET'));
});

test('Delete Draft while the send is out: the draft goes for good, whatever the send answers, and nothing saves it back', async () => {
  for (const a of [[400, { state: 'refused', error: 'No recipients.' }], [200, { state: 'maybe' }], [200, SENT]]) {
    const W = world();
    const A = await typed(W);
    A.type('subject', 'x'); // a save armed
    A.send();
    A.tap('button.cancel');
    A.sheets[0].pick('delete-draft');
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
  A.send();
  await W.answer('/send', 400, { state: 'refused', error: 'Bad address.' });
  let d = W.draft(KEY);
  assert.deepEqual([d.sent, d.pending, A.inert(), A.note()], [false, undefined, false, 'Bad address.']);
  W = world();
  A = await typed(W);
  A.send();
  await W.answer('/send', 409, { state: 'duplicate', error: 'Not sent: you sent this message at 14:02.', at: 1 });
  assert.equal(W.draft(KEY).pending, undefined);
  W = world();
  A = await typed(W);
  A.send();
  await W.answer('/send', 503, { state: 'refused', error: 'pneu couldn\'t record this send\'s outcome.' });
  d = W.draft(KEY);
  assert.deepEqual([d.sent, d.pending && d.pending.id, A.inert(), A.note()], [true, PID, true, C.CHECKING]);
  assert.equal(W.posted('/send/settle').length, 1);
});

test('the card\'s own send answered closed is settled, never sent again', async () => {
  const W = world();
  const A = await typed(W);
  A.send();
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
  assert.equal(A.went.length, 1);
  A.pageshow(true);
  A.send();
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
    A.send();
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
  P.send();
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
    A.send();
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
  A.send();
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
  assert.equal(A.field('subject').value, 'moved on');
  // Its next edit writes over that version.
  A.type('body', 'mine');
  await W.advance(300);
  assert.deepEqual([W.draft(KEY).body, W.draft(KEY).rev], ['mine', 5]);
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

test('the strip\'s Reply sheet: Reply opens the message\'s reply card, Reply All its ?all=1, by openCard', () => {
  const opened = [], sheets = [];
  const art = { dataset: { msgid: 'm%40x', account: 'work' } };
  const ctx = vm.createContext({
    touch: Object.assign({}, touchJS, { sheet: (s) => sheets.push(s) }),
    T: { root: { dataset: { account: 'personal' }, querySelector: () => ({ textContent: 'Saturday' }) }, items: [art], sel: 0 },
    cur: (c) => c.items[c.sel] || null,
    paneBusy: () => false,
    subjectOf: (h) => h.textContent,
    touchReleased: () => {},
    Pneu: { compose: { openCard: (u) => opened.push(u) } },
    location: { set href(v) { opened.push('href ' + v); } },
  });
  vm.runInContext(cutApp(['reply', 'openCompose', 'replySheet']) + '\nreplySheet();', ctx);
  assert.equal(sheets.length, 1);
  assert.deepEqual(sheets[0].items.map((i) => i.id), ['reply', 'reply-all']);
  sheets[0].pick('reply');
  sheets[0].pick('reply-all');
  assert.deepEqual(opened, ['/reply/work/m%40x', '/reply/work/m%40x?all=1']);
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
