// The online pages' way back (app.js), run from its own source: the
// functions below are cut out of the script as they are written and given
// fakes for what they stand on. On the phone the local inbox is a place
// to go back to (docs/phone-local.md "As built: 3b"); on the desk nothing
// is different.
'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const tri = require('./static/triage.js');
const touchJS = require('./static/touch.js');

const SRC = fs.readFileSync(path.join(__dirname, 'static', 'app.js'), 'utf8');
const NAMES = ['storage', 'homeURL', 'storedView', 'from', 'backToList', 'leave', 'claimOpened', 'openedFrom', 'withSearchFrom', 'keepFrom', 'setURL', 'phoneLeft', 'toList', 'leftSlow'];
const cut = NAMES.map((n) => {
  const m = [...SRC.matchAll(new RegExp('^  function ' + n + '\\(.*\\{\\n[^]*?^  \\}$', 'gm'))];
  assert.equal(m.length, 1, n);
  return m[0][0];
}).join('\n');

const THREAD = '/t/personal/1f';
const NOW = 1_000_000;

// page is a thread's page: kept the tab's storage, state its history
// entry's, phone whether touch.js is on it. Time stands at P.now, and a
// timer runs when P.later is called. P.held is touchHolds, P.hidden the
// page put away, P.released the advances that ended here.
function page(kept = {}, { state = null, phone = true, at = THREAD, app = false } = {}) {
  const tab = new Map(Object.entries(kept));
  const P = { went: [], tab, now: NOW, timers: [], later: () => P.timers.splice(0).forEach((f) => f()), held: false, hidden: false, released: 0 };
  const history = { state, length: 2, back() { P.went.push('back'); }, replaceState(s, t, url) { this.state = s; if (url) location.pathname = url; }, pushState(s, t, url) { this.replaceState(s, t, url); } };
  const location = { pathname: at, search: '', set href(v) { P.went.push(v); }, replace(v) { P.went.push('replace ' + v); } };
  const h1 = {}, root = { dataset: { account: 'personal', thread: '1f' }, querySelector: () => h1 };
  P.root = root;
  P.head = () => Promise.resolve(true);
  // What phoneLeft stands on besides: the write's entry is u1.
  const rest = { GONE_MS: 1000, NEXT_MS: 2000, T: { root }, slow: null, advancing: false, leaving: true, searchFrom: null, pageUndos: { u1: {} }, statusUndo: { id: 'u1', until: NOW + 10000 },
    document: { get visibilityState() { return P.hidden ? 'hidden' : 'visible'; } }, setTimeout: (f) => { P.timers.push(f); }, setPrimary() {}, subjectOf: () => '', done() {}, undoAction: () => ({}), doneMore: () => ({}), touchHolds: () => P.held, touchReleased() { P.released++; },
    keptUndo: () => true, flashLater: () => true, headOK: (u, ms) => P.head(u, ms) };
  const window = { sessionStorage: { getItem: (k) => tab.get(k) ?? null, setItem: (k, v) => tab.set(k, v), removeItem: (k) => tab.delete(k) } };
  const f = vm.runInThisContext('(function (window, navigator, history, location, tri, touch, Date, split, L, FROM_KEY, VIEW_KEY, ' + Object.keys(rest).join(', ') + ') {\n' + cut +
    '\nreturn { ' + NAMES.join(', ') + ' }; })')(window, app ? { standalone: true } : {}, history, location, tri, phone ? touchJS : null, { now: () => P.now }, false, {}, 'pneu:from', 'pneu.view', ...Object.values(rest));
  return Object.assign(P, f, { history });
}
const handoff = (o) => JSON.stringify({ list: '/phone/app/', thread: THREAD, at: NOW - 100, next: ['/t/personal/2f'], ...o });
// What none of the callers takes as a list to go back to.
const REFUSED = ['/phone/app', '/phone/app/x', '/phone/app/?q=1', '//phone/app/', '/\\evil.example/later', 'https://evil.example/', '/compose', THREAD, '', null, 7, ['/later']];

test('a thread claims the local inbox as the list it was opened from, and Back is history\'s', () => {
  const P = page({ 'pneu:from': handoff() });
  P.claimOpened();
  assert.deepEqual(P.history.state, { fromList: '/phone/app/', next: ['/t/personal/2f'] });
  assert.equal(P.tab.has('pneu:from'), false);
  assert.equal(P.openedFrom(), '/phone/app/');
  P.leave();
  assert.deepEqual(P.went, ['back']);
  const Q = page({ 'pneu:from': handoff({ list: '/later' }) });
  Q.claimOpened();
  assert.equal(Q.openedFrom(), '/later');
});

test('no other path is claimed, taken from the entry\'s state, or gone back to', () => {
  for (const list of REFUSED) {
    const P = page({ 'pneu:from': handoff({ list }) });
    P.claimOpened();
    assert.equal(P.history.state, null, JSON.stringify(list));
    assert.equal(page({}, { state: { fromList: list } }).openedFrom(), null, JSON.stringify(list));
    const Q = page({ 'pneu:from': handoff({ list }) }, { phone: false });
    assert.equal(Q.from(), null, JSON.stringify(list));
    Q.backToList();
    assert.deepEqual(Q.went, ['/'], JSON.stringify(list));
  }
});

test('on the desk nothing passes the local inbox, and a list is gone back to as before', () => {
  const P = page({ 'pneu:from': handoff() }, { phone: false });
  assert.equal(P.from(), null);
  P.backToList();
  P.leave();
  assert.deepEqual(P.went, ['/', '/']);
  const Q = page({ 'pneu:from': handoff({ list: '/later' }), 'pneu.view': '/starred' }, { phone: false });
  Q.backToList();
  Q.leave();
  assert.deepEqual(Q.went, ['/later', 'back']);
  // The split's entries gain nothing.
  Q.setURL('/t/personal/2f', false);
  assert.deepEqual(Q.history.state, { view: undefined });
});

test('a keyboard\'s Back on the narrow phone is the bar\'s: the list the thread was opened from, claimed', () => {
  const P = page({ 'pneu:from': handoff(), 'pneu.view': '/starred' });
  P.claimOpened();
  P.backToList();
  assert.deepEqual(P.went, ['back']);
});

test('a thread that takes another\'s place in the split keeps the list it was opened from; a new entry, or a list, doesn\'t', () => {
  for (const [url, push, want] of [['/t/personal/2f', false, '/phone/app/'], ['/t/personal/2f', true, null], ['/later', false, null]]) {
    const P = page({ 'pneu:from': handoff() });
    P.claimOpened();
    P.setURL(url, push);
    assert.equal(P.openedFrom(), want, url + push);
    assert.equal(P.history.state.next, undefined);
  }
  // The list paged beside the same thread.
  const P = page({ 'pneu:from': handoff() });
  P.claimOpened();
  assert.deepEqual(P.keepFrom({ view: '/' }, THREAD), { view: '/', fromList: '/phone/app/', next: ['/t/personal/2f'] });
  assert.ok(SRC.includes('history.replaceState(keepFrom(withSearchFrom({ view: url }), location.pathname), \'\');'));
});

test('an advance whose page was only slow leaves its handoff again as it hides', async () => {
  const P = page({ 'pneu:from': handoff() });
  P.claimOpened();
  P.phoneLeft('archive', P.root, 'u1');
  await new Promise(setImmediate);
  assert.deepEqual(P.went, ['replace /t/personal/2f']);
  P.later();
  assert.equal(P.tab.has('pneu:from'), false);
  P.now += 40000;
  P.leftSlow();
  assert.deepEqual(JSON.parse(P.tab.get('pneu:from')), { list: '/phone/app/', thread: '/t/personal/2f', at: P.now, next: [] });
  // Once.
  P.tab.delete('pneu:from');
  P.leftSlow();
  assert.equal(P.tab.has('pneu:from'), false);
  assert.ok(SRC.includes("window.addEventListener('pagehide', function () {\n      leftSlow();\n"));
});

test('an advance\'s two seconds are the clock\'s', async () => {
  const P = page({ 'pneu:from': handoff() });
  P.claimOpened();
  P.head = () => { P.now += 2000; return Promise.resolve(true); };
  P.phoneLeft('archive', P.root, 'u1');
  await new Promise(setImmediate);
  assert.deepEqual(P.went, ['back']);
});

test('an advance takes a held page nowhere: a 200 in time, a late one and none alike leave the thread with its Undo', async () => {
  const answers = { 'in time': () => true, late: (P) => { P.now += 2000; return true; }, 'none': (P) => { P.now += 2000; return false; }, gone: () => false };
  for (const [name, head] of Object.entries(answers)) {
    for (const [held, hidden, want] of [[true, false, []], [true, true, []], [false, false, name === 'in time' ? ['replace /t/personal/2f'] : ['back']], [false, true, ['back']]]) {
      const P = page({ 'pneu:from': handoff() });
      P.claimOpened();
      P.head = () => { const ok = head(P); Object.assign(P, { held, hidden }); return Promise.resolve(ok); };
      P.phoneLeft('archive', P.root, 'u1');
      await new Promise(setImmediate);
      const how = name + (held ? ', held' : '') + (hidden ? ', hidden' : '');
      assert.deepEqual(P.went, want, how);
      assert.equal(P.released, want.length ? 0 : 1, how);
      if (held) assert.equal(P.tab.has('pneu:from'), false, how);
    }
  }
});

test('only the newest departure\'s handoff is left: not a slow advance\'s over a later one\'s, nor as the page goes to its list', async () => {
  const next = ['/t/personal/2f', '/t/personal/3f', '/t/personal/4f'];
  for (const then of ['advance', 'Back']) {
    const P = page({ 'pneu:from': handoff({ next }) });
    P.claimOpened();
    P.phoneLeft('archive', P.root, 'u1');
    await new Promise(setImmediate);
    P.later();
    if (then === 'Back') {
      P.leave();
      P.leftSlow();
      assert.deepEqual([P.went, P.tab.has('pneu:from')], [['replace ' + next[0], 'back'], false]);
      continue;
    }
    P.head = (u) => Promise.resolve(u !== next[0]);
    P.now += 5000;
    P.phoneLeft('archive', P.root, 'u1');
    await new Promise(setImmediate);
    assert.deepEqual(P.went, ['replace ' + next[0], 'replace ' + next[1]]);
    P.leftSlow();
    assert.deepEqual(JSON.parse(P.tab.get('pneu:from')), { list: '/phone/app/', thread: next[1], at: P.now, next: [next[2]] });
  }
});

test('with no list to name, the Home Screen app and a tab that has shown the local inbox go back to it; another list, another tab and the desk don\'t change', () => {
  const flag = { 'pneu:shell': '1' };
  for (const [kept, opts, want] of [
    [flag, {}, '/phone/app/'],
    [{ ...flag, 'pneu.view': '/' }, {}, '/phone/app/'],
    [{ ...flag, 'pneu.view': '/\\evil.example' }, {}, '/phone/app/'],
    [{ ...flag, 'pneu.view': '/starred' }, {}, '/starred'],
    [{ 'pneu.view': '/phone/app/' }, {}, '/'],
    [{}, {}, '/'],
    [{}, { app: true }, '/phone/app/'], // a notification's thread
    [{ 'pneu.view': '/' }, { app: true }, '/phone/app/'],
    [{ 'pneu.view': '/later' }, { app: true }, '/later'],
    [{}, { app: true, phone: false }, '/'],
    [flag, { phone: false }, '/'],
    [{ ...flag, 'pneu.view': '/later' }, { phone: false }, '/later'],
  ]) {
    const P = page(kept, opts);
    P.leave();
    assert.deepEqual([P.storedView(), P.went], [want, [want]], JSON.stringify([kept, opts]));
  }
});

test('the Views sheet\'s Inbox, the capsule\'s on Later and Noise and the bar\'s Back are that way back, and the split\'s pane isn\'t', () => {
  assert.ok(SRC.includes("  var homeEl = viewsEl && viewsEl.querySelector('a[href=\"/\"]');\n  if (homeEl) homeEl.href = homeURL();\n"));
  assert.ok(SRC.includes("  var toHome = touch ? document.getElementById('to-home') : null;\n  if (toHome) toHome.href = homeURL();\n"));
  assert.ok(SRC.includes("  var viewsEl = touch ? document.getElementById('views') : null;\n"));
  assert.ok(SRC.includes('    backEl.href = openedFrom() || storedView();\n'));
  assert.ok(SRC.includes("        var to = view === 'inbox' ? homeURL() : '/' + view;\n"));
  assert.equal(SRC.split('homeURL()').length, 6, 'a place that goes to the local inbox, or not, untested here');
  assert.equal(SRC.split('SHELL_KEY').length, 2);
  assert.ok(SRC.includes('var url = L.root ? L.url : tri.paneView(history.state, storage(function (s) { return s.getItem(VIEW_KEY); }));\n'));
});
