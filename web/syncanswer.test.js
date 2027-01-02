// What came of a sync that was asked for (app.js "answer"), run from its own
// source over fakes for the accounts, the list and the toast.
'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const tri = require('./static/triage.js');

const SRC = fs.readFileSync(path.join(__dirname, 'static', 'app.js'), 'utf8');
const from = SRC.indexOf('  var ANSWER_KEY = '), to = SRC.indexOf('\n  function clock(t) {', from);
assert.ok(from > 0 && to > from);
const PART = SRC.slice(from, to);
const NAMES = ['answerAsk', 'answerDrop', 'answerHeard', 'answerNews', 'answerLost', 'answerTend', 'answerStash', 'answerUnstash'];

const row = (thread, ids, unread = true) => ({ dataset: { account: 'personal', thread, msgids: ids, threadIds: '' }, classList: { contains: (c) => c === 'unread' && unread } });

function page({ phone = false, names = ['personal', 'work'], tab = new Map() } = {}) {
  const P = { said: [], tab, timers: new Map(), at: 1000, asked: {}, accounts: {}, full: false };
  for (const n of names) P.accounts[n] = { name: n, state: 'ready', failures: 0 };
  P.status = { cls: '', classList: { contains: (c) => P.status.cls.split(' ').includes(c) } };
  const L = P.L = { root: { querySelector: () => (P.full ? {} : null) }, url: '/', label: { epoch: 'e', gen: 1 }, need: null, items: [row('a', '1')] };
  let n = 0;
  const env = {
    L, tri, phone, asked: P.asked, accounts: P.accounts, statusEl: P.status, SICK_FAILURES: 1, ready: { then: (f) => f() },
    readyAccounts: () => Object.values(P.accounts), busy: (a) => !!(a.queued || a.running), rowId: (a, t) => a + ' ' + t,
    storage: (f) => f({ getItem: (k) => tab.get(k) ?? null, setItem: (k, v) => tab.set(k, v), removeItem: (k) => tab.delete(k) }),
    setTimeout: (f, ms) => { P.timers.set(++n, [f, ms]); return n; }, clearTimeout: (id) => { P.timers.delete(id); },
    Date: { now: () => P.at },
  };
  const code = '(function (P, ' + Object.keys(env).join(', ') + ') {\n  var sweeping = false, statusUndo = null, statusKind = "", statusMore = null;\n' +
    '  function flash(text, kind, action, ms, more) { statusKind = kind; statusMore = more; statusUndo = null; statusEl.cls = "show"; P.said.push(more && more.bare ? "(ring)" : (kind ? "! " : "") + text); }\n' +
    '  function hideFlash() { statusEl.cls = ""; P.said.push("(gone)"); }\n' + PART +
    '\n  return { ' + NAMES.join(', ') + ', undo: function () { statusUndo = { id: "ab" }; statusEl.cls = "show"; statusMore = null; }, sweep: function (on) { sweeping = on; } };\n})';
  Object.assign(P, vm.runInThisContext(code)(P, ...Object.values(env)));
  // ends: an account's sync ends as the server says it.
  P.ends = (name, changed, failures = 0) => {
    P.answerHeard({ account: name, changed });
    if (changed) L.need = { epoch: 'e', gen: ++P.gen };
    P.accounts[name] = { name, state: 'ready', failures };
    P.answerNews(P.accounts[name]);
  };
  P.gen = 1;
  // drawn: the list as it is fetched again.
  P.drawn = (items) => { L.items = items; L.label = { ...L.need }; P.answerTend(); };
  P.fire = () => { const all = [...P.timers.values()]; P.timers.clear(); all.forEach(([f]) => f()); };
  return P;
}

test('nothing pulled on any account is no new mail, and not before the last of them ends', () => {
  const P = page();
  P.answerAsk();
  P.ends('personal', false);
  assert.deepEqual(P.said, ['(ring)']);
  P.ends('work', false);
  assert.deepEqual(P.said, ['(ring)', 'No new mail']);
  assert.equal(P.timers.size, 0);
});

test('a pull that brought something waits for the list, and counts what is new in it', () => {
  for (const [items, want] of [[[row('n', '9'), row('a', '1')], '1 new'], [[row('a', '1')], 'Updated']]) {
    const P = page();
    P.answerAsk();
    P.ends('personal', true);
    P.ends('work', false);
    assert.deepEqual(P.said, ['(ring)']);
    P.drawn(items);
    assert.deepEqual(P.said, ['(ring)', want]);
  }
});

test('a list that never comes is not waited for past its time, and another list is not counted', () => {
  let P = page();
  P.answerAsk();
  P.ends('personal', true);
  P.ends('work', false);
  P.fire();
  assert.deepEqual(P.said, ['(ring)', 'Updated']);
  P = page();
  P.answerAsk();
  P.L.url = '/starred';
  P.ends('personal', true);
  P.ends('work', false);
  P.drawn([row('n', '9')]);
  assert.deepEqual(P.said, ['(ring)', 'Updated']);
});

test('a failing account is the answer, at once', () => {
  const P = page();
  P.answerAsk();
  P.ends('personal', true);
  P.ends('work', false, 2);
  assert.deepEqual(P.said, ['(ring)', '! work: sync failing']);
});

test('an account whose sync end was missed may have pulled anything', () => {
  const P = page({ names: ['personal'] });
  P.answerAsk();
  P.answerNews(P.accounts.personal);
  assert.deepEqual(P.said, ['(ring)', 'Updated']);
});

test('an account still asked for, or busy, has not ended', () => {
  const P = page({ names: ['personal'] });
  P.answerAsk();
  P.asked.personal = 'sent';
  P.answerNews(P.accounts.personal);
  delete P.asked.personal;
  P.answerNews({ name: 'personal', running: true });
  assert.deepEqual(P.said, ['(ring)']);
});

test('accounts held off are let go; with none left, or the time out, the ring goes and nothing is said', () => {
  let P = page();
  P.answerAsk();
  P.asked.work = 'busy';
  P.answerLost();
  delete P.asked.work;
  P.ends('work', false);
  assert.deepEqual(P.said, ['(ring)', 'No new mail']);
  P = page();
  P.answerAsk();
  P.answerLost();
  assert.deepEqual(P.said, ['(ring)', '(gone)']);
  P = page();
  P.answerAsk();
  P.fire();
  assert.deepEqual(P.said, ['(ring)', '(gone)']);
});

test('a standing Undo and a sweep are never said over', () => {
  let P = page({ names: ['personal'] });
  P.undo();
  P.answerAsk();
  P.ends('personal', false);
  assert.deepEqual(P.said, []);
  P = page({ names: ['personal'] });
  P.answerAsk();
  P.sweep(true);
  P.ends('personal', false);
  assert.deepEqual(P.said, ['(ring)']);
});

test('the phone has no ring, its pull\'s mark is one, and the same answer', () => {
  const P = page({ phone: true });
  P.answerAsk();
  P.ends('personal', false);
  P.ends('work', false);
  assert.deepEqual(P.said, ['No new mail']);
});

test('a page that loads again for what came gives the answer, once, and none that is old', () => {
  const tab = new Map();
  const P = page({ tab });
  P.answerAsk();
  P.ends('personal', true);
  P.ends('work', false);
  P.answerStash();
  const load = (ms) => {
    const Q = page({ tab });
    Q.at += ms;
    Q.L.items = [row('n', '9'), row('a', '1')];
    Q.answerUnstash();
    return Q.said;
  };
  const kept = tab.get('pneu:sync-answer');
  assert.deepEqual(load(900), ['1 new']);
  assert.deepEqual(load(900), []);
  tab.set('pneu:sync-answer', kept);
  assert.deepEqual(load(15000), []);
});
