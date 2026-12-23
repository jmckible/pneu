// The online lists' swipe: app.js's startSwipe, heldRow and rowAct, cut
// from its own source as phoneback.test.js does, over touch.js whole, on a
// stand-in page of three rows, with a clock and timers of its own.
'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const read = (n) => fs.readFileSync(path.join(__dirname, 'static', n), 'utf8');
const cut = ['startSwipe', 'heldRow', 'rowAct'].map((n) => {
  const m = [...read('app.js').matchAll(new RegExp('^  function ' + n + '\\(.*\\{\\n[^]*?^  \\}$', 'gm'))];
  assert.equal(m.length, 1, n);
  return m[0][0];
}).join('\n');
const tri = require('./static/triage.js');

function element(cls) {
  const attrs = new Map(cls ? [['class', cls]] : []);
  const e = {
    style: { transform: '' }, children: [], parent: null, dataset: {}, offsetWidth: 375, attrs,
    classList: { add() {}, remove() {}, contains: (c) => (attrs.get('class') || '').split(' ').includes(c) },
    setAttribute: (k, v) => attrs.set(k, v), removeAttribute: (k) => attrs.delete(k), getAttribute: (k) => attrs.get(k) ?? null, hasAttribute: (k) => attrs.has(k),
    appendChild(c) { c.parent = e; e.children.push(c); },
    remove() { if (e.parent) e.parent.children = e.parent.children.filter((c) => c !== e); e.parent = null; },
    cloneNode: () => { const c = element(cls); attrs.forEach((v, k) => c.setAttribute(k, v)); return c; },
    closest: () => e,
  };
  return e;
}

// page is a list of view with three rows. P.swipe takes row n left by px
// and lets it go; P.row says how it stands. removed: whether Archive takes
// the row out of the list, as listRemove does where tri.removes says so.
function page({ view = 'inbox', still = false, refuse = false } = {}) {
  let id = 0, at = 1000;
  const timers = new Map(), on = {}, docOn = {}, boxOn = {};
  const listen = (to) => (t, f) => { (to[t] ||= []).push(f); };
  const drop = (to) => (t, f) => { to[t] = (to[t] || []).filter((x) => x !== f); };
  const P = { now: 1e6, acted: [], released: [], dialog: false, pulled: false, opened: [], held: [], said: [],
    vars: { split: false, maxed: false, sweeping: false } };
  const icons = ['archive', 'trash'].map((n) => { const i = element('ico'); i.setAttribute('data-ico', n); return i; });
  const document = { hidden: false, documentElement: { hasAttribute: (n) => n === 'data-shell' }, addEventListener: listen(docOn), removeEventListener: drop(docOn),
    getElementById: (n) => (n === 'icons' ? { content: { children: icons } } : null), createElement: () => element(), querySelector: (q) => (q === 'dialog[open]' && P.dialog ? {} : null) };
  const clock = { Date: { now: () => P.now }, setTimeout: (f, ms) => { timers.set(++id, { f, at: P.now + ms }); return id; }, clearTimeout: (t) => timers.delete(t) };
  const window = { innerWidth: 375, addEventListener: listen(on), removeEventListener: drop(on), matchMedia: () => ({ matches: still }), Pneu: { triage: tri }, document };
  vm.runInNewContext('(function () {\n' + read('touch.js') + '\n}).call(window)', { window, document, WeakMap, ...clock });
  const rows = [1, 2, 3].map((n) => {
    const li = element('row');
    li.dataset = { account: 'personal', thread: 'a' + n, threadIds: `m${n} r${n}`, msgids: 'm' + n };
    li.appendChild(element('face'));
    return li;
  });
  const L = { root: { dataset: { view } }, items: rows.slice() };
  const panes = { addEventListener: listen(boxOn), removeEventListener: drop(boxOn), contains: (e) => rows.includes(e) };
  P.stirring = Object.create(null);
  const rest = { document, window, touch: window.Pneu.touch, tri, L, panes, stirring: P.stirring, rowId: (a, t) => a + ' ' + t, pulls: { pulled: () => P.pulled }, phone: true, select: (l, i) => { l.sel = i; }, flash: (t) => P.said.push(t),
    rowSheet: (li) => P.held.push(li), attnChoose() {}, listToggle() { assert.fail('a swipe toggled'); }, touchReleased: (own) => { P.released.push(own === true); }, setTimeout: clock.setTimeout,
    listRemove(act, args) {
      P.acted.push([act, args]);
      if (!refuse && tri.removes(act, view)) L.items.splice(L.sel, 1);
    } };
  P.swipes = vm.runInThisContext('(function (v, ' + Object.keys(rest).join(', ') + ') { with (v) {\n' + cut + '\nreturn startSwipe(); } })')(P.vars, ...Object.values(rest));
  const fire = (to, t, e) => (to[t] || []).slice().forEach((f) => f(e));
  const ptr = (t, li, x) => {
    at += 16;
    const e = { pointerId: 1, clientX: x, clientY: 100, button: 0, timeStamp: at, target: li };
    if (t === 'pointerdown') fire(docOn, t, e);
    fire(boxOn, t, e);
  };
  P.L = L;
  P.rows = rows;
  P.down = (n) => ptr('pointerdown', rows[n], 330);
  P.move = (n, px) => { ptr('pointermove', rows[n], 330 - px); at += 200; }; // it rests there: no flick
  P.lift = (n, px) => ptr('pointerup', rows[n], 330 - px);
  P.swipe = (n, px) => { P.down(n); P.move(n, px); P.lift(n, px); };
  P.scroll = () => fire(on, 'scroll', {});
  P.hide = () => { document.hidden = true; fire(docOn, 'visibilitychange', {}); };
  // click is whether a click on row n would reach the page's own handlers.
  P.click = (n) => {
    let through = true;
    fire(on, 'click', { target: rows[n], pointerId: 1, detail: 1, preventDefault() {}, stopImmediatePropagation() { through = false; } });
    return through;
  };
  P.row = (n) => {
    const li = rows[n], how = li.getAttribute('data-swipe'), t = li.children[0].style.transform, g = li.children.filter((c) => c.getAttribute('class') === 'ground').length;
    return how === null && !t && !g ? null : [how, t, g];
  };
  // ground is what is under row n's face: [what it says a lift does, its icon].
  P.ground = (n) => rows[n].children.filter((c) => c.getAttribute('class') === 'ground').map((g) => [g.getAttribute('data-act'), g.children.map((i) => i.getAttribute('data-ico')).join()]);
  P.pass = (ms) => {
    P.now += ms;
    for (const [k, t] of [...timers].filter(([, x]) => x.at <= P.now)) { timers.delete(k); t.f(); }
  };
  return P;
}

test('a row swiped past the limit is the sheet\'s Archive, by the ids it was drawn with, and never opens', () => {
  const P = page();
  P.down(1);
  P.move(1, 100);
  assert.deepEqual(P.row(1), ['on', 'translateX(-100px)', 1]);
  assert.equal(P.swipes.on(), true);
  // Whatever the row says by the lift, what goes is what the finger took.
  P.rows[1].dataset.threadIds = 'other';
  P.move(1, 160);
  assert.deepEqual(P.row(1), ['past', 'translateX(-160px)', 1]);
  P.lift(1, 160);
  assert.deepEqual(P.row(1), ['gone', 'translateX(-100%)', 1]);
  assert.equal(P.acted.length, 1);
  assert.equal(P.acted[0][0], 'archive');
  assert.deepEqual({ ...P.acted[0][1] }, { ...tri.tagArgs('archive', { account: 'personal', threadIds: 'm2 r2', msgids: 'm2' }, 'row', true) });
  assert.equal(P.click(1), false, 'its own click opens nothing');
  assert.equal(P.swipes.on(), false);
  P.pass(1);
  assert.deepEqual(P.released, [false], 'a refresh it held off is asked for');
  // A write that failed, or its Undo, puts the row back as it was.
  P.swipes.restore(P.rows[1]);
  assert.equal(P.row(1), null);
  P.swipes.restore(P.rows[1]);
});

// docs/phone-native.md "The swipe, by the mail".
test('a row whose mail usually gets Trash is the sheet\'s Trash, said under the finger, on the lists that carry the word', () => {
  for (const view of ['inbox', 'later', 'noise']) {
    const P = page({ view });
    P.rows[1].dataset.usual = 'trash';
    P.down(1);
    P.move(1, 100);
    assert.deepEqual(P.ground(1), [['trash', 'trash']], view);
    // What the ground said as the swipe began is what the lift does.
    P.rows[1].dataset.usual = 'archive';
    P.move(1, 160);
    P.lift(1, 160);
    assert.deepEqual(P.row(1), ['gone', 'translateX(-100%)', 1], view);
    assert.equal(P.acted.length, 1);
    assert.equal(P.acted[0][0], 'trash');
    assert.deepEqual({ ...P.acted[0][1] }, { ...tri.tagArgs('trash', { account: 'personal', threadIds: 'm2 r2', msgids: 'm2' }, 'row', true) });
    // Its neighbours' swipes are their own.
    P.swipe(0, 200);
    assert.equal(P.acted[1][0], 'archive', view);
  }
});

test('a swipe archives a row with no word, one that says Archive, one with a word of no meaning, and a starred one whatever it says', () => {
  for (const [name, set] of [
    ['no word', () => {}],
    ['archive', (li) => { li.dataset.usual = 'archive'; }],
    ['another word', (li) => { li.dataset.usual = 'spam'; }],
    ['starred', (li) => { li.dataset.usual = 'trash'; li.setAttribute('class', 'row flagged'); }],
  ]) {
    const P = page();
    set(P.rows[0]);
    P.down(0);
    P.move(0, 200);
    assert.deepEqual(P.ground(0), [['archive', 'archive']], name);
    P.lift(0, 200);
    assert.deepEqual(P.acted.map((a) => a[0]), ['archive'], name);
  }
});

test('a row with a star, a read or an undo asked for and not yet answered is archived, and trashed again once it is', () => {
  const P = page();
  P.rows[0].dataset.usual = 'trash';
  P.rows[1].dataset.usual = 'trash';
  P.stirring['personal a1'] = 1;
  P.down(0);
  P.move(0, 100);
  assert.deepEqual(P.ground(0), [['archive', 'archive']]);
  P.lift(0, 100);
  P.pass(200);
  // Its neighbour has nothing out.
  P.down(1);
  P.move(1, 100);
  assert.deepEqual(P.ground(1), [['trash', 'trash']]);
  P.lift(1, 100);
  P.pass(200);
  delete P.stirring['personal a1'];
  P.down(0);
  P.move(0, 100);
  assert.deepEqual(P.ground(0), [['trash', 'trash']]);
  P.lift(0, 100);
  assert.deepEqual(P.acted, []);
});

test('one let go short goes back with nothing done, and holds the list until it is there', () => {
  const P = page();
  P.swipe(0, 120);
  assert.deepEqual(P.row(0), ['back', 'translateX(0)', 1]);
  assert.equal(P.click(0), false);
  assert.equal(P.swipes.on(), true);
  P.pass(199);
  assert.deepEqual(P.released, []);
  P.pass(1);
  assert.equal(P.row(0), null);
  assert.equal(P.swipes.on(), false);
  assert.deepEqual([P.acted, P.released], [[], [true]]);
});

test('where Archive takes no row from the list, or is refused, the row goes back', () => {
  for (const o of [{ view: 'all' }, { view: 'starred' }, { view: 'sent' }, { view: 'search' }, { refuse: true }]) {
    const P = page(o);
    P.swipe(0, 200);
    assert.equal(P.acted.length, 1);
    assert.deepEqual(P.row(0), ['back', 'translateX(0)', 1], JSON.stringify(o));
    P.pass(200);
    assert.equal(P.row(0), null);
  }
});

test('no row is swiped where its sheet has no Archive, nor while something else has the page', () => {
  for (const [name, o, set] of [
    ['Trash', { view: 'trash' }],
    ['Spam', { view: 'spam' }],
    ['the split', {}, (P) => { P.vars.split = true; }],
    ['a maximized pane', {}, (P) => { P.vars.maxed = true; }],
    ['a sweep', {}, (P) => { P.vars.sweeping = true; }],
    ['a dialog', {}, (P) => { P.dialog = true; }],
    ['a pull', {}, (P) => { P.pulled = true; }],
    ['a row that left', {}, (P) => { P.L.items.splice(0, 1); }],
  ]) {
    const P = page(o);
    if (set) set(P);
    P.down(0);
    P.move(0, 200);
    assert.equal(P.row(0), null, name);
    assert.equal(P.swipes.on(), false, name);
    P.lift(0, 200);
    assert.deepEqual(P.acted, [], name);
  }
  // Every other list has it, and a hold there still opens the sheet.
  for (const view of ['inbox', 'later', 'noise', 'starred', 'sent', 'all', 'search']) {
    const P = page({ view });
    P.down(2);
    P.move(2, 60);
    assert.deepEqual(P.row(2), ['on', 'translateX(-60px)', 1], view);
  }
  const P = page({ view: 'trash' });
  P.down(0);
  P.pass(500);
  assert.deepEqual(P.held, [P.rows[0]]);
});

test('a scroll, a hidden page and the list drawn again archive nothing', () => {
  for (const [name, end] of [['a scroll', (P) => P.scroll()], ['hidden', (P) => P.hide()], ['drawn again', (P) => P.swipes.cancel()]]) {
    const P = page();
    P.down(0);
    P.move(0, 200);
    end(P);
    P.lift(0, 200);
    P.pass(200);
    assert.deepEqual([P.acted, P.row(0), P.swipes.on()], [[], null, false], name);
  }
});

test('under Reduce Motion the row is back, or gone, at once', () => {
  const P = page({ still: true });
  P.swipe(0, 100);
  assert.equal(P.row(0), null);
  P.swipe(1, 200);
  assert.equal(P.rows[1].hasAttribute('hidden'), true);
  P.swipes.restore(P.rows[1]);
  assert.equal(P.rows[1].hasAttribute('hidden'), false);
});
