// node --test web/shell.test.js — the local inbox's shell (web/static/shell.js
// and web/static/shell-list.js, docs/phone-local.md "As built: 1c" and "As
// built: 2b"): which answers are read and what the shell does with each,
// the snapshot's validator, the copy's 7 days and the dates, as pure
// functions (exported under node), and the two scripts run whole in a
// page made of fakes: admission, worker registration, the check-in's
// timing and flight, the copy's store with its erase generation, the
// list drawn, and retiring.
'use strict';
process.env.TZ = 'America/New_York';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const { createHash } = require('node:crypto');
const S = require('./static/shell.js');
const P = require('./static/shell-list.js');

const SRC = fs.readFileSync(path.join(__dirname, 'static/shell.js'), 'utf8');
const LIST_SRC = fs.readFileSync(path.join(__dirname, 'static/shell-list.js'), 'utf8');
const ACT_SRC = fs.readFileSync(path.join(__dirname, 'static/shell-act.js'), 'utf8');
// The online pages' files the shell links too, in shell.html's order.
const SHARED = ['triage.js', 'dialog.js', 'attn.js', 'resume.js', 'toast.js', 'touch.js'];
const SHARED_SRC = Object.fromEntries(SHARED.map((n) => [n, fs.readFileSync(path.join(__dirname, 'static', n), 'utf8')]));
const N = S.SHELL_NUMBER;
const M = 'a1b2c3d4e5f60718.3';
const OTHER = 'a1b2c3d4e5f60718.2';
const sha = (t) => createHash('sha256').update(Buffer.from(t, 'utf8')).digest('hex');
const DAY = 24 * 3600 * 1000;

// seen is an answer as the shell reads one: a 200 of the server's JSON
// unless told otherwise.
function seen(over = {}) {
  const text = 'text' in over ? over.text : `{"version":1,"session":true,"reset":"${M}","oldest":1}`;
  return {
    type: 'basic', redirected: false, status: 200, instance: 'abc123', ctype: 'application/json',
    bytes: typeof text === 'string' ? Buffer.byteLength(text) : 0, text, ...over,
  };
}
const body = (text) => seen({ text });
const withReset = (r) => body(`{"version":1,"session":true,"reset":${JSON.stringify(r)},"oldest":1}`);
const sess = (reset, oldest = 1, snapshot = '') => ({ session: true, reset, oldest, snapshot });

test('the scripts export their pure parts and nothing runs under node', () => {
  assert.equal(N, 1);
  assert.deepEqual(Object.keys(S).sort(), ['GONE', 'SHELL_NUMBER', 'UNREAD', 'decide', 'proof', 'readAnswer', 'snapshotText', 'workerGone']);
  assert.equal(Object.isFrozen(P), true);
  assert.equal(P.STORE_MS, 5000);
});

test('the two shapes are read, and a session\'s carries the snapshot\'s hash', () => {
  // Without the key, a session's answer has no hash.
  assert.deepEqual(S.readAnswer(seen()), sess(M));
  assert.deepEqual(S.readAnswer(body('{"version":1,"session":false}')), { session: false });
  // Key order and the media type's parameters don't matter; the bound does.
  assert.deepEqual(S.readAnswer(body('{"oldest":2,"reset":"0000000000000000.0","session":true,"version":1}')), sess('0000000000000000.0', 2));
  assert.deepEqual(S.readAnswer(seen({ ctype: 'Application/JSON; charset=utf-8' })), sess(M));
  for (const mark of ['ffffffffffffffff.9999999', '0000000000000000.0', '0123456789abcdef.1']) {
    assert.deepEqual(S.readAnswer(withReset(mark)), sess(mark), mark);
  }
  for (const sum of ['', 'a'.repeat(64), '0123456789abcdef'.repeat(4)]) {
    assert.deepEqual(S.readAnswer(body(`{"version":1,"session":true,"reset":"${M}","oldest":1,"snapshot":"${sum}"}`)), sess(M, 1, sum), sum);
  }
  for (const sum of ['"' + 'A'.repeat(64) + '"', '"' + 'a'.repeat(63) + '"', '"' + 'a'.repeat(65) + '"', 'null', '0', '"g' + 'a'.repeat(63) + '"']) {
    assert.equal(S.readAnswer(body(`{"version":1,"session":true,"reset":"${M}","oldest":1,"snapshot":${sum}}`)), null, sum);
  }
  const pad = '{"version":1,"session":false}' + ' '.repeat(512 - 29);
  assert.deepEqual(S.readAnswer(body(pad)), { session: false });
  // A 404 from pneu is GONE, whatever its body.
  assert.equal(S.readAnswer(seen({ status: 404, ctype: 'text/plain', text: null, bytes: 0 })), S.GONE);
  // The largest oldest is read, and retires this shell.
  const big = S.readAnswer(body(`{"version":1,"session":true,"reset":"${M}","oldest":${Number.MAX_SAFE_INTEGER}}`));
  assert.deepEqual(big, sess(M, Number.MAX_SAFE_INTEGER));
  assert.equal(S.decide(big, false, M, N), 'retire');
});

test('numbers and keys are judged as JSON.parse reads them', () => {
  assert.deepEqual(S.readAnswer(body(`{"version":1,"session":true,"reset":"${M}","oldest":1.0}`)), sess(M));
  assert.deepEqual(S.readAnswer(body(`{"version":1,"session":true,"reset":"${M}","oldest":1e0}`)), sess(M));
  assert.deepEqual(S.readAnswer(body('{"version":1.0,"session":false}')), { session: false });
  assert.deepEqual(S.readAnswer(body('{"version":1,"session":true,"session":false}')), { session: false });
  assert.deepEqual(S.readAnswer(body(`{"version":1,"session":false,"session":true,"reset":"${OTHER}","reset":"${M}","oldest":1}`)), sess(M));
});

test('anything else is not an answer', () => {
  const bad = {
    'not basic': seen({ type: 'opaqueredirect', status: 0 }),
    'cors': seen({ type: 'cors' }),
    'redirected': seen({ redirected: true }),
    'no instance': seen({ instance: null }),
    'an empty instance': seen({ instance: '' }),
    'a 404 without instance': seen({ status: 404, instance: null }),
    'a 404 not basic': seen({ status: 404, type: 'cors' }),
    'a 500': seen({ status: 500 }),
    'a 403': seen({ status: 403 }),
    'a 204': seen({ status: 204 }),
    'a 302': seen({ status: 302 }),
    'text/plain': seen({ ctype: 'text/plain' }),
    'no type': seen({ ctype: null }),
    'json-ish type': seen({ ctype: 'application/jsonx' }),
    'unread body': seen({ text: null }),
    'over 512 bytes': body('{"version":1,"session":false}' + ' '.repeat(512 - 28)),
    'not JSON': body('{"version":1,'),
    'empty': body(''),
    'null': body('null'),
    'an array': body('[1]'),
    'a string': body('"x"'),
    'a number': body('1'),
    'version 2': body('{"version":2,"session":false}'),
    'version "1"': body('{"version":"1","session":false}'),
    'version 1.5': body('{"version":1.5,"session":false}'),
    'no version': body('{"session":false}'),
    'session "false"': body('{"version":1,"session":"false"}'),
    'session 0': body('{"version":1,"session":0}'),
    'session 1': body(`{"version":1,"session":1,"reset":"${M}","oldest":1}`),
    'session "true"': body(`{"version":1,"session":"true","reset":"${M}","oldest":1}`),
    'session {}': body(`{"version":1,"session":{},"reset":"${M}","oldest":1}`),
    'session false with reset': body(`{"version":1,"session":false,"reset":"${M}"}`),
    'session false with oldest': body(`{"version":1,"session":false,"reset":"${M}","oldest":1}`),
    'session false with snapshot': body('{"version":1,"session":false,"snapshot":""}'),
    'session true alone': body('{"version":1,"session":true}'),
    'session true without oldest': body(`{"version":1,"session":true,"reset":"${M}"}`),
    'session true without reset': body('{"version":1,"session":true,"oldest":1}'),
    'a wrong key for reset': body(`{"version":1,"session":true,"rest":"${M}","oldest":1}`),
    'a wrong key for oldest': body(`{"version":1,"session":true,"reset":"${M}","olde":1}`),
    'a wrong key for session': body('{"version":1,"sesion":false}'),
    'a wrong key for snapshot': body(`{"version":1,"session":true,"reset":"${M}","oldest":1,"snapshots":""}`),
    'an extra key': body(`{"version":1,"session":true,"reset":"${M}","oldest":1,"x":1}`),
    'an extra key beside snapshot': body(`{"version":1,"session":true,"reset":"${M}","oldest":1,"snapshot":"","x":1}`),
    'an extra key, no session': body('{"version":1,"session":false,"x":1}'),
    'oldest 0': body(`{"version":1,"session":true,"reset":"${M}","oldest":0}`),
    'oldest -1': body(`{"version":1,"session":true,"reset":"${M}","oldest":-1}`),
    'oldest 1.5': body(`{"version":1,"session":true,"reset":"${M}","oldest":1.5}`),
    'oldest "1"': body(`{"version":1,"session":true,"reset":"${M}","oldest":"1"}`),
    'oldest past safe': body(`{"version":1,"session":true,"reset":"${M}","oldest":9007199254740992}`),
    '__proto__': body('{"version":1,"session":false,"__proto__":{}}'),
  };
  const h = 'a1b2c3d4e5f60718';
  const marks = [3, '3', h, h + '.', '.3', h + '.2.3', h + '.-2', ' ' + h + '.2', h + '.2 ', h + '.12345678', h.slice(1) + '.2', h + '0.2',
    h.toUpperCase() + '.2', h.slice(1) + 'g.2', h.slice(1) + '１.2', '1797300000.3', '0.0', h + '.1e3', null, [1], { a: 1 }, '', h + '.2\n',
    true, 1.5];
  for (const mark of marks) bad['reset ' + JSON.stringify(mark)] = withReset(mark);
  bad['reset missing its quotes'] = body(`{"version":1,"session":true,"reset":${M},"oldest":1}`);
  for (const [name, s] of Object.entries(bad)) {
    assert.equal(S.readAnswer(s), null, name);
    assert.equal(S.decide(S.readAnswer(s), true, undefined, N), 'nothing', name);
  }
  assert.equal(S.readAnswer(null), null);
  assert.equal(S.readAnswer(undefined), null);
});

test('what the shell does with each answer', () => {
  const ok = (reset, oldest = 1) => sess(reset, oldest);
  const rows = [
    ['session, the shell older than the oldest', ok(M, N + 1), M, 'retire'],
    ['session, the shell older, none recorded', ok(M, N + 1), undefined, 'retire'],
    ['session, the shell older, unreadable', ok(M, N + 1), S.UNREAD, 'retire'],
    ['session, none recorded', ok(M), undefined, 'record'],
    ['session, the same mark', ok(M), M, 'current'],
    ['session, the same mark, all zeros', ok('0000000000000000.0'), '0000000000000000.0', 'current'],
    ['session, another count recorded', ok(M), 'a1b2c3d4e5f60718.4', 'retire'],
    ['session, another pairing recorded', ok(M), 'b1b2c3d4e5f60718.3', 'retire'],
    ['session, a number recorded', ok('0000000000000003.0'), 3, 'retire'],
    ['session, null recorded', ok(M), null, 'retire'],
    ['session, unreadable', ok(M), S.UNREAD, 'nothing'],
    ['session, the shell exactly the oldest', ok(M, N), M, 'current'],
    ['no session', { session: false }, M, 'retire'],
    ['no session, none recorded', { session: false }, undefined, 'retire'],
    ['no session, unreadable', { session: false }, S.UNREAD, 'retire'],
    ['nothing read', null, M, 'nothing'],
  ];
  for (const [name, a, recorded, want] of rows) {
    assert.equal(S.decide(a, false, recorded, N), want, name);
  }
  // The rollback takes two 404s from pneu: the check-in's and the
  // worker script's.
  const gone = (over) => seen({ status: 404, ctype: 'text/plain', text: null, bytes: 0, ...over });
  assert.equal(S.workerGone(gone()), true);
  for (const [name, w] of Object.entries({
    'the script answers': seen({ ctype: 'text/javascript' }),
    'a 404 without instance': gone({ instance: null }),
    'a 404 not basic': gone({ type: 'cors' }),
    'a redirect': seen({ type: 'opaqueredirect', status: 0 }),
    'redirected': gone({ redirected: true }),
    'a 500': gone({ status: 500 }),
    'none': null,
  })) {
    assert.equal(S.workerGone(w), false, name);
    assert.equal(S.decide(S.GONE, S.workerGone(w), M, N), 'nothing', name);
  }
  assert.equal(S.decide(S.GONE, true, M, N), 'retire');
  assert.equal(S.decide(S.GONE, true, undefined, N), 'retire');
  assert.equal(S.decide(S.readAnswer(gone()), S.workerGone(gone()), M, N), 'retire');
});

test('a current answer\'s hash proves the stored copy, keeps what memory holds, or sends for the snapshot', () => {
  const h = 'a'.repeat(64), g = 'b'.repeat(64);
  const rows = [
    ['no hash, a copy', '', { sum: h }, null, 'none'],
    ['no hash, none', '', null, null, 'none'],
    ['the copy hashes to it', h, { sum: h }, null, 'proved'],
    ['the copy doesn\'t', g, { sum: h }, null, 'fetch'],
    ['no copy', h, null, null, 'fetch'],
    ['no copy, memory hashes to it', h, null, { sum: h, complete: true }, 'keep'],
    ['no copy, memory partial', h, null, { sum: h, complete: false }, 'fetch'],
    ['no copy, memory doesn\'t', g, null, { sum: h, complete: true }, 'fetch'],
    ['a copy and memory: the copy decides', g, { sum: h }, { sum: g, complete: true }, 'fetch'],
  ];
  for (const [name, hash, copy, mem, want] of rows) assert.equal(S.proof(hash, copy, mem), want, name);
});

test('a snapshot answer is taken only as pneu\'s 200 of JSON within its bound', () => {
  const t = '{"version":1}';
  assert.equal(S.snapshotText(body(t)), t);
  const big = 'x'.repeat(1 << 20);
  assert.equal(S.snapshotText(body(big)), big);
  for (const [name, s] of Object.entries({
    'over the bound': body(big + 'x'),
    'not basic': seen({ type: 'opaqueredirect', status: 0, text: t }),
    'redirected': seen({ redirected: true, text: t }),
    'no instance': seen({ instance: null, text: t }),
    'a 500': seen({ status: 500, text: t }),
    'a 404': seen({ status: 404, text: t }),
    'text/plain': seen({ ctype: 'text/plain', text: t }),
    'unread': seen({ text: null }),
  })) {
    assert.equal(S.snapshotText(s), null, name);
  }
});

// ---- the snapshot, the copy and the dates (shell-list.js) ------------------------

// goodDoc is a snapshot as the server writes one: a sectioned Inbox with
// a Now row, a Today row, a heavy row and an unsorted account's row, and
// both folds.
function goodDoc() {
  return {
    version: 1, accounts: ['personal', 'work'], failed: [], sections: true,
    rows: [
      { account: 'personal', thread: '0000000000000a1b', url: '/t/personal/0000000000000a1b', ids: ['a1@x.example', 'a2@x.example'], rest: ['a0@x.example'],
        heavy: false, authors: 'Maya, me', subject: 'Dinner Friday?', total: 3, unread: true, flagged: true, attach: false, ts: 1797000000,
        attn: 'now', by: 'model', msg: 'a2@x.example', why: { kind: 'person', by: 'model', mine: false }, sec: 'now', snip: 'Are we still on?', usual: 'archive' },
      { account: 'work', thread: '00000000000000ff', url: '/t/work/00000000000000ff', ids: ['w1@y.example'], rest: [], heavy: false,
        authors: 'GitHub', subject: '[pneu] build passed', total: 1, unread: false, flagged: false, attach: true, ts: 1796900000,
        attn: 'today', by: 'auto', msg: 'w1@y.example', why: { kind: 'notification', by: 'rule', mine: false }, sec: 'today', snip: '', usual: 'trash' },
      { account: 'work', thread: '0000000000000100', url: '/t/work/0000000000000100', ids: [], rest: [], heavy: true,
        authors: 'A long thread', subject: 'Many', total: 600, unread: false, flagged: false, attach: false, ts: 1796800000,
        attn: 'today', by: 'none', msg: '', why: null, sec: 'today', snip: 'the newest', usual: 'archive' },
      { account: 'personal', thread: '0000000000000101', url: '/t/personal/0000000000000101', ids: ['u1@z.example'], rest: [], heavy: false,
        authors: 'Unsorted', subject: 'Before sorting', total: 1, unread: false, flagged: false, attach: false, ts: 1796700000,
        attn: '', by: '', msg: '', why: null, sec: 'today', snip: '', usual: '' },
    ],
    fold: [{ view: 'later', name: 'Later', authors: 'Dentist', count: '1,234', more: true, unread: false, href: '/later' },
      { view: 'noise', name: 'Noise', authors: '', count: '2', more: false, unread: true, href: '/noise' }],
    more: false, unsorted: 0,
  };
}
const goodText = (f) => {
  const d = goodDoc();
  if (f) f(d);
  return JSON.stringify(d);
};
// rowFor is row as another thread's, the nth.
const rowFor = (row, n) => {
  const thread = (0x1000 + n).toString(16).padStart(16, '0');
  const id = 'n' + n + '@y.example';
  return { ...row, thread, url: '/t/' + row.account + '/' + thread, ids: [id], rest: [], msg: row.attn ? id : '' };
};

test('a snapshot as the server writes it validates, Go\'s escapes and the bounds\' edges included', () => {
  assert.deepEqual(P.snapshot(goodText()), goodDoc());
  // Go escapes <, >, & and the two line separators.
  const esc = goodText().replace('Dinner Friday?', 'a \\u003cb\\u003e \\u0026 \\u2028');
  assert.equal(P.snapshot(esc).rows[0].subject, 'a <b> &  ');
  for (const [name, f] of Object.entries({
    'subject 300 code points, astral': (d) => { d.rows[0].subject = '😀'.repeat(300); },
    'authors 300': (d) => { d.rows[0].authors = 'a'.repeat(300); },
    'snip 240': (d) => { d.rows[0].snip = 'é'.repeat(240); },
    'a fold\'s authors 300': (d) => { d.fold[0].authors = 'b'.repeat(300); },
    '500 ids': (d) => { d.rows[0].ids = Array.from({ length: 499 }, (_, i) => 'i' + i); d.rows[0].ids.push(d.rows[0].msg); d.rows[0].rest = []; },
    '16 KiB of ids': (d) => { d.rows[0].ids = ['x'.repeat(16 * 1024 - 12), d.rows[0].msg]; d.rows[0].rest = []; },
    'msg of 1 KiB on a heavy row': (d) => { d.rows[2].msg = 'm'.repeat(1024); },
    '50 rows': (d) => { while (d.rows.length < 50) d.rows.push(rowFor(d.rows[1], d.rows.length)); },
    'not sectioned': (d) => {
      d.sections = false;
      d.rows.forEach((r) => { Object.assign(r, { attn: '', by: '', msg: '', why: null, sec: '', usual: '' }); });
      d.fold = [];
    },
    'the widest dates a Date holds': (d) => { d.rows[0].ts = 8640000000000; d.rows[1].ts = -8640000000000; },
    'a rule\'s verdict, mine': (d) => { d.rows[0].by = 'rule'; d.rows[0].why = { kind: 'bulk', by: 'your rule', mine: true }; },
    'the user\'s verdict': (d) => { d.rows[0].by = 'user'; d.rows[0].why = { kind: '', by: 'you', mine: false }; },
    'one fold': (d) => { d.fold = [d.fold[1]]; },
    'a count in the thousands and millions': (d) => { d.fold[0].count = '1,000,000'; },
    'astral text whole': (d) => { d.rows[0].subject = 'a 😀 b'; d.rows[0].ids = ['😀@x', d.rows[0].msg]; },
    'a failed account, its rows gone': (d) => { d.failed = ['work']; d.rows = d.rows.filter((r) => r.account !== 'work'); },
    'no rows': (d) => { d.rows = []; },
    'an account escaped in its url': (d) => { d.accounts.push('a.b_c-d'); d.rows[1].account = 'a.b_c-d'; d.rows[1].url = '/t/a.b_c-d/00000000000000ff'; },
    'a why with no kind': (d) => { d.rows[0].why.kind = ''; },
    'a heavy sorted row with nothing to file': (d) => { d.rows[2].usual = ''; },
    'a sorted row that usually gets Trash, starred': (d) => { d.rows[0].usual = 'trash'; },
    'a negative ts': (d) => { d.rows[0].ts = -1; },
    'unsorted set': (d) => { d.unsorted = 1796000000; },
  })) {
    assert.notEqual(P.snapshot(goodText(f)), null, name);
  }
});

test('one bad field rejects the whole snapshot', () => {
  const row = (f) => (d) => f(d.rows[0], d);
  const fold = (f) => (d) => f(d.fold[0], d);
  const cases = {
    'version 2': (d) => { d.version = 2; },
    'version "1"': (d) => { d.version = '1'; },
    'an extra key': (d) => { d.extra = 1; },
    'a missing key': (d) => { delete d.more; },
    'accounts not an array': (d) => { d.accounts = 'personal'; },
    'an account name the config refuses': (d) => { d.accounts[0] = '-x'; },
    'an account twice': (d) => { d.accounts.push('work'); },
    'failed not an account': (d) => { d.failed = ['other']; },
    'sections a string': (d) => { d.sections = 'true'; },
    'rows not an array': (d) => { d.rows = {}; },
    '51 rows': (d) => { while (d.rows.length < 51) d.rows.push(rowFor(d.rows[1], d.rows.length)); },
    'more a number': (d) => { d.more = 1; },
    'unsorted negative': (d) => { d.unsorted = -1; },
    'unsorted fractional': (d) => { d.unsorted = 1.5; },
    'unsorted past safe': (d) => { d.unsorted = 2 ** 53; },
    'fold not an array': (d) => { d.fold = null; },
    'a fold twice': (d) => { d.fold.push({ ...d.fold[0] }); },
    'a row: an extra key': row((r) => { r.x = 1; }),
    'a row: a missing key': row((r) => { delete r.snip; }),
    'a row: an account not listed': row((r) => { r.account = 'other'; r.url = '/t/other/' + r.thread; }),
    'a row: an account that failed': row((r, d) => { d.failed = ['personal']; }),
    'a row: a thread not hex': row((r) => { r.thread = 'XYZ'; r.url = '/t/personal/XYZ'; }),
    'a row: an empty thread': row((r) => { r.thread = ''; r.url = '/t/personal/'; }),
    'a row: a url for another thread': row((r) => { r.url = '/t/personal/00000000000000ff'; }),
    'a row: a javascript: url': row((r) => { r.url = 'javascript:alert(1)'; }),
    'a row: another origin\'s url': row((r) => { r.url = 'https://elsewhere.example/t/personal/' + r.thread; }),
    'a row: a url with a query': row((r) => { r.url += '?x=1'; }),
    'a row: ids not an array': row((r) => { r.ids = 'a1@x.example'; }),
    'a row: an id a number': row((r) => { r.ids.push(3); }),
    'a row: heavy with ids': row((r) => { r.heavy = true; }),
    'a row: heavy a string': row((r) => { r.heavy = 'false'; }),
    'a row: 501 ids': row((r) => { r.ids = Array.from({ length: 500 }, (_, i) => 'i' + i).concat([r.msg]); r.rest = []; }),
    'a row: ids past 16 KiB': row((r) => { r.ids = ['x'.repeat(16 * 1024), r.msg]; r.rest = []; }),
    'a row: authors 301': row((r) => { r.authors = 'a'.repeat(301); }),
    'a row: subject 301, astral': row((r) => { r.subject = '😀'.repeat(301); }),
    'a row: snip 241': row((r) => { r.snip = 's'.repeat(241); }),
    'a row: subject a number': row((r) => { r.subject = 7; }),
    'a row: total negative': row((r) => { r.total = -1; }),
    'a row: total a string': row((r) => { r.total = '3'; }),
    'a row: unread a string': row((r) => { r.unread = 'yes'; }),
    'a row: flagged null': row((r) => { r.flagged = null; }),
    'a row: attach 1': row((r) => { r.attach = 1; }),
    'a row: ts fractional': row((r) => { r.ts = 1.5; }),
    'a row: ts a string': row((r) => { r.ts = '1797000000'; }),
    'a row: ts past what a Date holds': row((r) => { r.ts = 8640000000001; }),
    'a row: ts before what a Date holds': row((r) => { r.ts = -8640000000001; }),
    'a row: total 0': row((r) => { r.total = 0; }),
    'a row: Now in Today': (d) => { d.rows[1].attn = 'now'; },
    'a row: Today in Now': row((r) => { r.attn = 'today'; }),
    'a row: an unsorted row in Now': (d) => { d.rows[3].sec = 'now'; },
    'a row: Later in Inbox': (d) => { d.rows[1].attn = 'later'; },
    'a row: Never in Inbox': (d) => { d.rows[1].attn = 'never'; },
    'a row: sorted, not in sections': (d) => { d.sections = false; d.fold = []; d.rows.forEach((r) => { r.sec = ''; }); },
    'a row: by none with a why': (d) => { d.rows[2].why = { kind: '', by: 'model', mine: false }; },
    'a row: no usual': row((r) => { delete r.usual; }),
    'a row: a usual that is no word of the server\'s': row((r) => { r.usual = 'spam'; }),
    'a row: usual null': row((r) => { r.usual = null; }),
    'a row: an unsorted row with a usual': (d) => { d.rows[3].usual = 'archive'; },
    'a row: sorted, with ids, and no usual': row((r) => { r.usual = ''; }),
    'a row: a decider without its why': row((r) => { r.why = null; }),
    'a row: a model\'s verdict said as your rule\'s': row((r) => { r.why.by = 'your rule'; }),
    'a row: a rule\'s verdict not mine': row((r) => { r.by = 'rule'; r.why = { kind: 'bulk', by: 'your rule', mine: false }; }),
    'a row: the user\'s verdict mine': row((r) => { r.by = 'user'; r.why = { kind: '', by: 'you', mine: true }; }),
    'a row: pneu\'s rule said as the model': (d) => { d.rows[1].why.by = 'model'; },
    'a row: the same thread twice': (d) => { d.rows.push({ ...d.rows[1], ids: ['w9@y.example'], msg: 'w9@y.example' }); },
    'a row: no ids, not heavy': (d) => { d.rows[3].ids = []; },
    'a row: an id in ids and rest': row((r) => { r.rest = ['a1@x.example']; }),
    'a row: an id twice in ids': row((r) => { r.ids = ['a2@x.example', 'a2@x.example']; }),
    'a row: an empty id': row((r) => { r.rest = ['']; }),
    'a row: an id with a control character': row((r) => { r.rest = ['a\u0007@x']; }),
    'a row: an id with a C1 control': row((r) => { r.rest = ['a\u0085@x']; }),
    'a row: an id a lone surrogate': row((r) => { r.rest = ['a\ud800@x']; }),
    'a row: two ids whose halves pair across them': row((r) => {
      r.ids = ['x'.repeat(16 * 1024 - 20) + '\ud83d', '\ude00' + 'y', r.msg]; r.rest = [];
    }),
    'a row: a subject with a lone surrogate': row((r) => { r.subject = 'a\udc00b'; }),
    'a row: authors with a lone surrogate': row((r) => { r.authors = '\ud800'; }),
    'a row: a snippet with a lone surrogate': row((r) => { r.snip = 'x\udbff'; }),
    'a fold: authors with a lone surrogate': fold((f) => { f.authors = '\udc00'; }),
    'a row: rest over 500 with ids': row((r) => { r.rest = Array.from({ length: 500 }, (_, i) => 'r' + i); }),
    'a row: rest past 16 KiB with ids': row((r) => { r.rest = ['r'.repeat(16 * 1024)]; }),
    'a fold: a count of 0': fold((f) => { f.count = '0'; }),
    'a fold: a count 01': fold((f) => { f.count = '01'; }),
    'a fold: a count 000': fold((f) => { f.count = '000'; }),
    'a fold: a count 0,123': fold((f) => { f.count = '0,123'; }),
    'a fold: noise before later': (d) => { d.fold.reverse(); },
    'a fold: without sections': (d) => {
      d.sections = false;
      d.rows.forEach((r) => { Object.assign(r, { attn: '', by: '', msg: '', why: null, sec: '', usual: '' }); });
    },
    'a row: a level the server lacks': row((r) => { r.attn = 'urgent'; }),
    'a row: no level, a decider': row((r) => { r.attn = ''; r.msg = ''; r.why = null; }),
    'a row: no level, a msg': row((r) => { r.attn = ''; r.by = ''; r.why = null; }),
    'a row: no level, a why': row((r) => { r.attn = ''; r.by = ''; r.msg = ''; }),
    'a row: a decider the server lacks': row((r) => { r.by = 'robot'; }),
    'a row: a why-line word as the decider': row((r) => { r.by = 'you'; }),
    'a row: msg not one of its ids': row((r) => { r.msg = 'a0@x.example'; }),
    'a row: msg past 1 KiB, heavy': (d) => { d.rows[2].msg = 'm'.repeat(1025); },
    'a row: a why kind the server lacks': row((r) => { r.why.kind = 'spam'; }),
    'a row: a decider as the why\'s by': row((r) => { r.why.by = 'user'; }),
    'a row: why mine 1': row((r) => { r.why.mine = 1; }),
    'a row: why an extra key': row((r) => { r.why.x = 1; }),
    'a row: why an array': row((r) => { r.why = []; }),
    'a row: a section the server lacks': row((r) => { r.sec = 'later'; }),
    'a row: no section in sections': row((r) => { r.sec = ''; }),
    'a row: a section with none': (d) => { d.sections = false; d.fold = []; d.rows.slice(1).forEach((r) => { r.sec = ''; }); },
    'a fold: another view': fold((f) => { f.view = 'starred'; }),
    'a fold: another name': fold((f) => { f.name = 'Noise'; }),
    'a fold: another href': fold((f) => { f.href = '/noise'; }),
    'a fold: a javascript: href': fold((f) => { f.href = 'javascript:alert(1)'; }),
    'a fold: a count with no commas': fold((f) => { f.count = '1234'; }),
    'a fold: a count cut wrong': fold((f) => { f.count = '12,34'; }),
    'a fold: a count a number': fold((f) => { f.count = 2; }),
    'a fold: more a string': fold((f) => { f.more = 'no'; }),
    'a fold: no unread': fold((f) => { delete f.unread; }),
    'a fold: unread a string': fold((f) => { f.unread = 'no'; }),
    'a fold: authors 301': fold((f) => { f.authors = 'a'.repeat(301); }),
    'a fold: an extra key': fold((f) => { f.key = '7'; }),
  };
  for (const [name, f] of Object.entries(cases)) {
    assert.equal(P.snapshot(goodText(f)), null, name);
  }
  for (const [name, t] of Object.entries({
    'not JSON': '{"version":1,', 'empty': '', 'trailing': goodText() + 'x', 'an array': '[]', 'null': 'null',
    'past 1 MiB': goodText() + ' '.repeat(1 << 20), 'a number': 3,
  })) {
    assert.equal(P.snapshot(t), null, name);
  }
});

test('a copy lives 7 days from its proof, and one dated more than 5 minutes ahead is gone', async () => {
  const now = Date.UTC(2026, 11, 14, 20);
  assert.equal(P.fresh(now, now), true);
  assert.equal(P.fresh(now - 7 * DAY, now), true);
  assert.equal(P.fresh(now - 7 * DAY - 1, now), false);
  assert.equal(P.fresh(now + 5 * 60000, now), true);
  assert.equal(P.fresh(now + 5 * 60000 + 1, now), false);

  const t = goodText();
  const rec = (over = {}) => ({ text: t, proved: now - DAY, sum: sha(t), ...over });
  const good = await P.judge(rec(), now);
  assert.deepEqual(good, { copy: { text: t, doc: goodDoc(), sum: sha(t), proved: now - DAY } });
  assert.deepEqual(await P.judge(undefined, now), {});
  const partial = goodText((d) => { d.failed = ['work']; d.rows = d.rows.filter((r) => r.account !== 'work'); });
  for (const [name, v] of Object.entries({
    'past 7 days': rec({ proved: now - 7 * DAY - 1 }),
    'in the future': rec({ proved: now + 6 * 60000 }),
    'a sum not its text\'s': rec({ sum: sha(t + ' ') }),
    'its text tampered, its sum kept': rec({ text: t.replace('Dinner', 'Lunch') }),
    'partial': { text: partial, proved: now, sum: sha(partial) },
    'not a snapshot': { text: '{}', proved: now, sum: sha('{}') },
    'an extra key': rec({ x: 1 }),
    'proved a string': rec({ proved: String(now) }),
    'a sum in capitals': rec({ sum: sha(t).toUpperCase() }),
    'null': null,
    'a string': t,
  })) {
    assert.deepEqual(await P.judge(v, now), { bad: true }, name);
  }
});

test('dates are shortDate\'s: the time today, the month and day this year, the numeric date before', () => {
  const at = (...a) => new Date(...a).getTime() / 1000;
  const now = new Date(2026, 11, 14, 15, 0).getTime();
  const rows = [
    [at(2026, 11, 14, 9, 5), '9:05 AM'],
    [at(2026, 11, 14, 0, 0), '12:00 AM'],
    [at(2026, 11, 14, 12, 30), '12:30 PM'],
    [at(2026, 11, 14, 23, 59), '11:59 PM'],
    [at(2026, 11, 13, 23, 59), 'Dec 13'],
    [at(2026, 0, 1, 0, 0), 'Jan 1'],
    [at(2026, 11, 20, 8, 0), 'Dec 20'],
    [at(2025, 11, 31, 23, 59), '12/31/25'],
    [at(2009, 2, 4, 10, 0), '3/4/09'],
    [at(2027, 0, 2, 10, 0), '1/2/27'],
    [at(2000, 0, 2, 10, 0), '1/2/00'],
  ];
  for (const [ts, want] of rows) assert.equal(P.shortDate(ts, now), want, new Date(ts * 1000).toString());
  // Across the change to summer time, in the phone's zone.
  const dst = new Date(2026, 2, 8, 12, 0).getTime();
  assert.equal(P.shortDate(Date.UTC(2026, 2, 8, 6, 30) / 1000, dst), '1:30 AM');
  assert.equal(P.shortDate(Date.UTC(2026, 2, 8, 7, 30) / 1000, dst), '3:30 AM');
  // Midnight UTC is still yesterday here.
  assert.equal(P.shortDate(Date.UTC(2026, 11, 14, 3, 0) / 1000, now), 'Dec 13');
});

test('the line under the title says what the latest check-in found and when the rows were last proved', () => {
  const now = new Date(2026, 11, 14, 15, 0).getTime();
  const line = (s) => P.syncLine({ copy: 'stored', at: now, status: 'ok', stored: true, saved: true, erase: null, ...s }, now);
  const rows = [
    [{ copy: 'none', status: 'checking' }, 'Nothing is saved on this phone yet. It needs a connection.'],
    [{ copy: 'none', status: 'offline' }, 'Nothing is saved on this phone, and there is no connection.'],
    [{ copy: 'none', status: 'failed' }, "Nothing is saved on this phone yet · couldn't check"],
    [{ copy: 'none', status: 'ok' }, 'Nothing is saved on this phone yet.'],
    [{ copy: 'none', erase: 'erased' }, 'Nothing is saved on this phone.'],
    [{ copy: 'none', erase: 'erased', status: 'offline' }, 'Nothing is saved on this phone.'],
    [{ copy: 'stored', erase: 'erasing' }, "Erasing this phone's copy…"],
    [{ copy: 'stored', erase: 'failed' }, 'Saved copy from 3:00 PM'],
    [{ copy: 'proved' }, ''],
    [{ copy: 'proved', status: 'checking' }, ''],
    [{ copy: 'proved', mail: null }, ''],
    [{ copy: 'proved', at: now - 5 * 60000 + 1 }, ''],
    [{ copy: 'proved', at: now + 60000 }, ''],
    [{ copy: 'proved', at: now - 5 * 60000 }, 'Loaded 5 minutes ago'],
    [{ copy: 'proved', at: now - 5 * 60000, status: 'checking' }, 'Loaded 5 minutes ago'],
    [{ copy: 'proved', mail: [] }, 'Checking for mail…'],
    [{ copy: 'proved', mail: ['personal'] }, 'Checking personal for mail…'],
    [{ copy: 'stored', mail: ['personal', 'work'] }, 'Checking personal, work for mail…'],
    [{ copy: 'proved', status: 'offline', mail: ['personal'] }, 'Loaded just now · no connection'],
    [{ copy: 'none', erase: 'erasing', mail: ['personal'] }, "Erasing this phone's copy…"],
    [{ copy: 'proved', at: now - 60000 }, ''],
    [{ copy: 'proved', at: now - 59 * 60000 }, 'Loaded 59 minutes ago'],
    [{ copy: 'proved', at: now - 3600000 }, 'Loaded 1 hour ago'],
    [{ copy: 'proved', at: now - 5 * 3600000 }, 'Loaded 5 hours ago'],
    [{ copy: 'proved', at: now - 2 * DAY }, 'Loaded 2 days ago'],
    [{ copy: 'proved', at: now - 60000, status: 'offline' }, 'Loaded 1 minute ago · no connection'],
    [{ copy: 'proved', status: 'failed' }, "Loaded just now · couldn't check"],
    [{ copy: 'proved', stored: false, saved: false }, 'Loaded just now · not saved on this phone'],
    [{ copy: 'proved', stored: true, saved: false }, "Loaded just now · couldn't save"],
    [{ copy: 'memory', stored: false, saved: false }, 'Not saved on this phone'],
    [{ copy: 'memory', stored: false, saved: false, status: 'offline' }, 'Not saved on this phone · no connection'],
    [{ copy: 'stored', status: 'checking', at: new Date(2026, 11, 14, 9, 5).getTime() }, 'Checking · saved copy from 9:05 AM'],
    // A check out over rows proved in the last five minutes says nothing
    // it would take back as it answers.
    [{ copy: 'stored', status: 'checking' }, ''],
    [{ copy: 'stored', status: 'checking', at: now - 5 * 60000 + 1 }, ''],
    [{ copy: 'stored', status: 'checking', saved: false }, ''],
    [{ copy: 'stored', status: 'checking', behind: false }, ''],
    // Once the check has named other rows, these are said to be saved.
    [{ copy: 'stored', status: 'checking', behind: true }, 'Checking · saved copy from 3:00 PM'],
    [{ copy: 'stored', status: 'checking', at: now - 5 * 60000 }, 'Checking · saved copy from 2:55 PM'],
    [{ copy: 'stored', status: 'offline', at: new Date(2026, 11, 12, 9, 5).getTime() }, 'Saved copy from Dec 12 · no connection'],
    [{ copy: 'stored', status: 'failed' }, "Saved copy from 3:00 PM · couldn't check"],
    [{ copy: 'stored', status: 'ok' }, 'Saved copy from 3:00 PM'],
    [{ copy: 'proved', none: false }, ''],
  ];
  for (const [s, want] of rows) assert.equal(line(s), want, JSON.stringify(s));
});

test('sameRecord: the same bytes, proof and sum, or none for none, or no record for none', () => {
  const t = goodText();
  const r = { text: t, proved: 5, sum: sha(t) };
  assert.equal(P.sameRecord({ ...r }, r), true);
  assert.equal(P.sameRecord(undefined, undefined), true);
  assert.equal(P.sameRecord({ ...r, proved: 6 }, r), false);
  assert.equal(P.sameRecord({ ...r, text: t + ' ' }, r), false);
  assert.equal(P.sameRecord({ ...r, sum: 'b'.repeat(64) }, r), false);
  assert.equal(P.sameRecord(undefined, r), false);
  assert.equal(P.sameRecord(r, undefined), false);
  assert.equal(P.sameRecord('junk', undefined), false);
  assert.equal(P.sameRecord('junk', { x: 1 }), true);
  assert.equal(P.sameRecord(r, { x: 1 }), false);
});

// ---- the whole script, in a page of fakes ----------------------------------

const ORIGIN = 'https://host.tailnet-example.ts.net:7321';
const SHELL_SCOPE = ORIGIN + '/phone/app/';
const PUSH_SCOPE = ORIGIN + '/phone/push/';
const CHECKIN_INIT = { cache: 'no-store', credentials: 'same-origin', redirect: 'manual', headers: {} };
const PROBE_INIT = { cache: 'no-store', credentials: 'same-origin', redirect: 'manual', headers: { 'Service-Worker': 'script' } };
const SNAPSHOT_INIT = CHECKIN_INIT;
// The phone's clock: 3 PM on 2026-12-14, here, unless a test moves it.
const NOW = new Date(2026, 11, 14, 15, 0).getTime();
const STORE_MS = 5000;
const FETCH_MS = 20000;
const SESSION_KEYS = ['pneu:undo', 'pneu:flash', 'pneu:phone-sync', 'pneu:from', 'pneu:pop', 'pneu:shell'];

function deferred() {
  let resolve, reject;
  const promise = new Promise((a, b) => { resolve = a; reject = b; });
  return { promise, resolve, reject };
}

// never is a hold nothing releases.
const never = () => new Promise(() => {});

// once is a hook that acts on its first call alone.
function once(f) {
  let used = false;
  return (...a) => (used ? undefined : (used = true, f(...a)));
}

async function flush() {
  for (let i = 0; i < 1500; i++) await new Promise((r) => setImmediate(r));
}

// advance moves the phone's clock on by ms, firing each timer that falls
// due in the order of its time, and settling after each.
async function advance(st, ms) {
  const end = st.clock + ms;
  for (;;) {
    await flush();
    st.timers.sort((a, b) => a.due - b.due || a.id - b.id);
    const t = st.timers[0];
    if (!t || t.due > end) break;
    st.timers.shift();
    st.clock = t.due;
    t.f();
  }
  st.clock = end;
  await flush();
}

// An answer as the fake server gives one: from pneu (Pneu-Instance) unless
// instance is null. length overrides Content-Length (null: none sent).
const answer = (status, ctype, text, over = {}) => ({ status, ctype, body: text, instance: 'i1', ...over });
const sessionAnswer = (mark, oldest = 1, snapshot = '') =>
  answer(200, 'application/json', `{"version":1,"session":true,"reset":"${mark}","oldest":${oldest},"snapshot":"${snapshot}"}`);
const snapshotAnswer = (text) => answer(200, 'application/json', text);

// defaultServer answers as pneu does: the check-in with st.snap's hash
// ("" with none), and the snapshot with st.snap.
function defaultServer(st, url, init) {
  if (init && init.method === 'HEAD') return st.head ? st.head(url) : answer(200, 'text/html', '');
  if (init && init.method === 'POST' && st.post) return st.post(url, new URLSearchParams(init.body), init);
  if (url === '/phone/checkin') return sessionAnswer(st.mark, 1, st.snap ? sha(st.snap) : '');
  if (url === '/phone/snapshot' && st.snap) return snapshotAnswer(st.snap);
  if (url === '/phone/app/worker.js') return answer(200, 'text/javascript', '//');
  return answer(404, 'text/plain', 'not found');
}

// phone is what outlives one launch, shared by every document launched on
// it: the registrations, Cache Storage, the copy's database (st.idb, as
// committed, and the transactions live on it), the server, the clock and
// its timers, and a log of every effect in order (st.log). Hooks
// (st.hooks) hold or change one kind of call: each is called with the
// call and returns undefined for the default. registerSlot is the slot a
// registration register() makes holds its worker in. snap is the
// snapshot the server would send (none: null), clock the phone's time in
// ms. traversed is whether the launch is a page gone back to, entry its
// history entry's state, onLine the phone's word on its connection.
function phone(over = {}) {
  const st = {
    mark: M, standalone: true, referrer: '', controller: true, registerSlot: 'active',
    caches: new Set(['pneu-shell-v1']), regs: [], idb: new Map([['reset', M]]), dbExists: true,
    log: [], hooks: {}, session: new Map(), server: defaultServer, snap: null, clock: NOW, timers: [], txs: [], read: {},
    traversed: false, entry: null, onLine: true, ...over,
  };
  if (!over.regs) st.regs = [registration(st, '/phone/app/', '/phone/app/worker.js'), registration(st, '/phone/push/', '/phone/push/worker.js')];
  return st;
}

// registration is one with its worker in slot alone.
function registration(st, scope, script, slot = 'active') {
  const r = {
    scope: ORIGIN + scope, active: null, waiting: null, installing: null,
    unregister() {
      st.log.push('unregister ' + this.scope);
      if (st.hooks.unregister) {
        const r = st.hooks.unregister(this);
        if (r !== undefined) return r;
      }
      drop(st, this);
      return Promise.resolve(true);
    },
    update() {
      st.log.push('update');
      return (st.hooks.update && st.hooks.update()) || Promise.resolve();
    },
  };
  r[slot] = { scriptURL: ORIGIN + script };
  return r;
}

function drop(st, r) {
  st.regs = st.regs.filter((x) => x !== r);
}

const shellRegs = (st) => st.regs.filter((r) => r.scope === SHELL_SCOPE);
const effects = (st) => st.log.filter((e) => /^(unregister|delete cache|delete reset|put reset|delete copy|put copy|put erase|replace|reload)/.test(e));
// The erase, as its one transaction logs it.
const ERASE = ['delete copy', 'put erase'];

// Every page launched in a test, so that each test ends by finding none
// collected an exception: from a handler the page added, a frame or timer
// callback, or a fake the page misused. A test whose subject is one says
// so with L.expectErrors().
let pages = [];
test.afterEach(() => {
  const all = pages;
  pages = [];
  for (const L of all) {
    if (!L.errorsExpected) assert.deepEqual(L.errors, [], 'an exception the harness collected');
  }
});

// The elements shell.html gives the scripts, by id, and the icons its
// template holds. More in the inbox is the link under the rows; Erase and
// its question are the views sheet's last row (ERASE_IDS), made with it.
const ELEMENT_IDS = { list: 'main', launch: 'span', note: 'p', rows: 'ol', more: 'a', status: 'div',
  'to-views': 'button', 'to-find': 'button', 'to-compose': 'button', 'nav-mark': 'div', ink: 'g' };
const ERASE_IDS = { erase: 'button', ask: 'div', 'erase-no': 'button', 'erase-yes': 'button' };
const MORE = '/?page=1';
// The views sheet's links in the tube's order, the first the one the page
// is on.
const STATIONS = ['/', '/later', '/noise', '/starred', '/sent', '/all', '/spam', '/trash'];
const HIDDEN_IDS = ['list', 'note', 'more', 'erase', 'ask'];
const ICONS = ['archive', 'trash', 'starred', 'unread', 'read', 'spam', 'more', 'now', 'inbox', 'later', 'noise', 'attach', 'compose', 'reply', 'reply-all', 'forward', 'send'];
// The attributes the scripts may set, each with the values it may take:
// on an element (shell-list.js's rows and folds, shell.js's own
// elements) and on the root. A class is made of the list's names alone.
const CLASSES = ['row', 'unread', 'flagged', 'attach', 'sec', 'nm', 'authors', 'count', 'date', 'subject', 'snip', 'who', 'n', 'sr-only',
  'acts', 'pressing', 'ground', 'face'];
const ATTRS = {
  class: (v) => v.split(' ').every((c) => CLASSES.includes(c)) || ['', 'show', 'show error', 'msg', 'undo'].includes(v),
  'data-sec': (v) => ['now', 'today'].includes(v),
  'data-attn': (v) => ['now', 'today'].includes(v),
  'data-fold': (v) => ['later', 'noise'].includes(v),
  href: (v) => /^\/t\/[A-Za-z0-9._-]+\/[0-9a-f]+$/.test(v) || v === '/later' || v === '/noise',
  datetime: (v) => /^[-+]?\d{4,6}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z$/.test(v),
  hidden: (v) => v === '',
  'data-sections': (v) => v === '',
  'data-empty': (v) => v === '',
  'data-unread': (v) => v === '',
  'data-leaving': (v) => v === '',
  'data-folded': (v) => v === '',
  'data-swipe': (v) => ['on', 'past', 'back', 'gone'].includes(v),
  'data-act': (v) => ['archive', 'trash', 'later'].includes(v),
  'data-way': (v) => v === 'right',
  type: (v) => v === 'button',
  'aria-label': (v) => v === 'Actions',
  'aria-hidden': (v) => v === 'true', // attn.js's, on an icon it cloned
};
// The style properties the scripts may set, and the values each may take:
// a swiped row's place, and how much of the mark a pull has drawn, in
// hundredths of its stroke.
const STYLES = {
  // An empty mark turned, and the names around it, are touch.js's (dialing).
  transform: (v) => v === '' || /^rotate\(-?[0-9]+\.[0-9]{2}deg\)$/.test(v) || /^translate\(-50%, -50%\) translate\(-?[0-9]+px, -?[0-9]+px\)$/.test(v) || /^translateX\((0|-?100%|-?[0-9]+(\.[0-9]+)?px)\)$/.test(v) || /^translateY\([0-9]+px\)$/.test(v),
  strokeDashoffset: (v) => v === '' || /^(0|1|0\.[0-9]{1,2})$/.test(v),
};
const ROOT_ATTRS = {
  'data-admitted': (v) => v === '',
  'data-checkin': (v) => v === 'current',
  'data-copy': (v) => v === 'proved' || v === 'stored',
  'data-sync': (v) => ['checking', 'ok', 'offline', 'failed'].includes(v),
  'data-loading': (v) => v === '',
  'data-scrolled': (v) => v === '',
  'data-mark': (v) => ['loop', 'big', 'fade', 'new', 'done', 'draw'].includes(v),
  'data-pull': (v) => v === '',
  'data-browser': (v) => v === '',
  'data-edge': (v) => v === '', // touch.js nudging, on a return
};

// The copy's database as IndexedDB runs one, shared by the documents of
// one phone. Transactions run as their scopes allow: a readwrite one only
// once every transaction made before it has finished, a readonly one
// beside others. A transaction is active while the task that made it
// runs and while a request's success is dispatched, and a request made
// outside that throws. Requests run one at a time, each in a step of its
// own, against the transaction's own view: st.hooks.request(op, key,
// mode, req) can hold one (a promise) or fail it alone ('fail': its
// error, then the transaction's, then the abort). Then the commit:
// st.hooks.tx(mode, ops) can hold it, or end it in 'fail' (an error, then
// the abort) or 'abort' (the abort alone, no error); an abort() before
// then ends it, and one during or after it throws. Values are structured
// clones, in and out. Writes reach st.idb only on completion.
function database(st, L, misuse, guarded) {
  const later = () => new Promise((r) => setImmediate(r));
  const named = (name, what) => Object.assign(new Error(what), { name });
  function schedule() {
    st.txs.forEach((tx, i) => {
      if (tx.started) return;
      if (st.txs.slice(0, i).some((e) => e.mode === 'readwrite' || tx.mode === 'readwrite')) return;
      tx.started = true;
      tx.go();
    });
  }
  function finish(tx) {
    tx.state = 'finished';
    st.txs = st.txs.filter((t) => t !== tx);
    schedule();
  }
  return {
    close() {},
    createObjectStore(name) { misuse(name === 'meta', 'store ' + name); st.log.push('create meta'); },
    transaction(name, mode) {
      misuse(name === 'meta', 'store ' + name, Error);
      misuse(mode === 'readonly' || mode === 'readwrite', 'mode ' + mode);
      const tx = { mode, error: null, state: 'active', started: false, aborted: false, requests: [] };
      const request = (op, key, value) => {
        misuse(tx.state === 'active', 'a ' + op + ' outside its transaction\'s active time', Error);
        if (op !== 'get' && mode !== 'readwrite') throw named('ReadOnlyError', 'a ' + op + ' in a readonly transaction');
        const req = { result: undefined, error: null, op, key, value: value === undefined ? undefined : structuredClone(value) };
        tx.requests.push(req);
        return req;
      };
      const store = {
        get(k) { return request('get', k); },
        put(v, k) { return request('put', k, v); },
        delete(k) { return request('delete', k); },
      };
      tx.objectStore = (n) => {
        misuse(n === 'meta', 'store ' + n, Error);
        return store;
      };
      const end = (error) => {
        finish(tx);
        tx.error = error || null;
        if (error && tx.onerror) guarded(tx.onerror)();
        if (tx.onabort) guarded(tx.onabort)();
      };
      tx.abort = () => {
        if (tx.state === 'committing' || tx.state === 'finished') throw named('InvalidStateError', 'the transaction has ended');
        tx.aborted = true;
        st.log.push('abort ' + mode);
        finish(tx);
        setImmediate(() => { if (tx.onabort) guarded(tx.onabort)(); });
      };
      tx.go = async () => {
        await later();
        const view = new Map(st.idb);
        for (let i = 0; i < tx.requests.length; i++) {
          if (tx.aborted) return;
          const req = tx.requests[i];
          const outcome = st.hooks.request ? await st.hooks.request(req.op, req.key, mode, req) : undefined;
          if (tx.aborted) return;
          if (outcome === 'fail') {
            req.error = named('UnknownError', 'the request failed');
            if (req.onerror) guarded(req.onerror)();
            end(req.error);
            return;
          }
          if (req.op === 'get') req.result = structuredClone(view.get(req.key));
          if (req.op === 'put') { view.set(req.key, structuredClone(req.value)); req.result = req.key; }
          if (req.op === 'delete') view.delete(req.key);
          tx.state = 'active';
          if (req.onsuccess) guarded(req.onsuccess)();
          tx.state = 'inactive';
          await later();
        }
        if (tx.aborted) return;
        tx.state = 'committing';
        const outcome = st.hooks.tx ? await st.hooks.tx(mode, tx.requests.map((r) => [r.op, r.key, r.value, r])) : undefined;
        if (outcome === 'fail') return end(named('UnknownError', 'the transaction failed'));
        if (outcome === 'abort') return end(null);
        for (const r of tx.requests) {
          if (r.op === 'put') st.idb.set(r.key, structuredClone(r.value));
          if (r.op === 'delete') st.idb.delete(r.key);
          if (r.op !== 'get') st.log.push(r.op + ' ' + r.key);
        }
        finish(tx);
        if (tx.oncomplete) guarded(tx.oncomplete)();
      };
      st.txs.push(tx);
      setImmediate(() => { if (tx.state === 'active') tx.state = 'inactive'; });
      schedule();
      return tx;
    },
  };
}

// launch runs the whole script (the shared files, then shell-list.js,
// shell-act.js and shell.js, as the document loads them) as an admitted Home Screen launch (unless st says
// otherwise) over st, and returns the page. opts.omit is a shared file
// that didn't load.
function launch(st, opts = {}) {
  const attrs = new Map();
  const docOn = {};
  const winOn = {};
  const L = { badges: 0, fetches: [], signals: [], frames: [], sw: [], swOn: {}, moves: [], idbOpens: 0, errors: [], created: [], streams: [], attrs, docOn, winOn, errorsExpected: false };
  L.expectErrors = () => { L.errorsExpected = true; };
  pages.push(L);
  // misuse records a call no browser would accept, or one the scripts
  // must never make, and throws as a browser would.
  const misuse = (ok, what, E = TypeError) => {
    if (ok) return;
    const e = new E(what);
    L.errors.push(e);
    throw e;
  };
  const guarded = (f) => (...a) => {
    try { return f(...a); } catch (e) { L.errors.push(e); return undefined; }
  };
  const fire = (list, ev) => {
    for (const f of (list || []).slice()) if (!ev.now) guarded(f)(ev);
  };
  const win = {
    scrollY: 0,
    innerWidth: 390,
    innerHeight: 844,
    addEventListener(t, f) { (winOn[t] ||= []).push(f); },
    removeEventListener(t, f) { winOn[t] = (winOn[t] || []).filter((x) => x !== f); },
    // With no rows the page is no longer than the window.
    scrollTo(x, y) { this.scrollY = byId.rows.children.length > 0 ? y : 0; },
    matchMedia(q) {
      misuse(q === '(prefers-reduced-motion: reduce)', 'matchMedia ' + q);
      return { matches: !!st.reduce };
    },
    performance: { getEntriesByType: (t) => (t === 'navigation' ? [{ type: st.traversed ? 'back_forward' : 'navigate' }] : []) },
    // The tab's storage, which outlives a document: the keys the shell
    // shares with the online pages, and no other.
    get sessionStorage() {
      if (st.hooks.session && st.hooks.session() === 'fail') throw new Error('storage refused');
      const key = (k) => { misuse(SESSION_KEYS.includes(k), 'sessionStorage ' + k); return k; };
      return {
        getItem(k) { return st.session.get(key(k)) ?? null; },
        setItem(k, v) { st.session.set(key(k), String(v)); },
        removeItem(k) { st.session.delete(key(k)); },
      };
    },
  };
  // An element as far as the scripts may use one: the attributes in
  // ATTRS with their values, children, text, clones and click listeners.
  // Markup never goes in: every way of parsing a string as HTML, a URL
  // set as a property and an attribute not in ATTRS are each a misuse.
  class El {
    constructor(tag) {
      this.tagName = tag.toUpperCase();
      this.attrs = new Map();
      this.children = [];
      this.text = '';
      this.on = {};
      this.parent = null;
      this.top = false;
      this.animations = [];
      this.offsetHeight = 80;
      this.offsetWidth = 390;
      this.styles = {};
    }
    get style() {
      return new Proxy(this.styles, {
        get(o, k) { misuse(Object.hasOwn(STYLES, k), 'style.' + String(k) + ' read'); return o[k] ?? ''; },
        set(o, k, v) { misuse(Object.hasOwn(STYLES, k) && STYLES[k](v), 'style.' + String(k) + ' set to ' + v); o[k] = v; return true; },
      });
    }
    set style(v) { misuse(false, 'style set'); }
    setAttribute(k, v) {
      misuse(typeof k === 'string' && Object.hasOwn(ATTRS, k), 'setAttribute ' + k);
      misuse(ATTRS[k](String(v)), 'setAttribute ' + k + ' to ' + JSON.stringify(String(v)));
      this.attrs.set(k, String(v));
    }
    getAttribute(k) { return this.attrs.has(k) ? this.attrs.get(k) : null; }
    removeAttribute(k) { this.attrs.delete(k); }
    hasAttribute(k) { return this.attrs.has(k); }
    appendChild(c) {
      misuse(c instanceof El, 'appendChild of something not an element');
      c.remove();
      c.parent = this;
      this.children.push(c);
      return c;
    }
    remove() {
      if (this.parent) this.parent.children = this.parent.children.filter((c) => c !== this);
      this.parent = null;
    }
    get isConnected() { return this.top || !!this.parent && this.parent.isConnected; }
    contains(e) {
      for (; e; e = e.parent) if (e === this) return true;
      return false;
    }
    // is: the selectors touch.js and attn.js ask by: a tag, a class and
    // one attribute.
    is(sel) {
      const m = /^([a-z]*)((?:\.[a-z-]+)*)(?:\[([a-z-]+)(?:="([^"]*)")?\])?$/.exec(sel);
      misuse(!!m, 'the selector ' + sel);
      const cls = (this.getAttribute('class') || '').split(' ');
      return (!m[1] || this.tagName === m[1].toUpperCase()) && m[2].split('.').filter(Boolean).every((c) => cls.includes(c)) &&
        (!m[3] || (m[4] === undefined ? this.hasAttribute(m[3]) : this.getAttribute(m[3]) === m[4]));
    }
    matches(sel) { return this.is(sel); }
    closest(sel) {
      for (let e = this; e; e = e.parent) if (e.is(sel)) return e;
      return null;
    }
    get classList() {
      const all = () => (this.getAttribute('class') || '').split(' ').filter(Boolean);
      return {
        add: (c) => this.setAttribute('class', all().filter((x) => x !== c).concat(c).join(' ')),
        remove: (c) => this.setAttribute('class', all().filter((x) => x !== c).join(' ')),
        contains: (c) => all().includes(c),
      };
    }
    animate(frames, o) { this.animations.push({ frames, o }); }
    replaceChildren(...a) {
      misuse(a.every((c) => c instanceof El), 'replaceChildren with something not an element');
      this.children.forEach((c) => { c.parent = null; });
      a.forEach((c) => { c.parent = this; });
      this.children = a;
      this.text = '';
      // A list emptied is a page that shrinks: the browser's scroll goes.
      if (this === byId.rows && a.length === 0) win.scrollY = 0;
    }
    get textContent() { return this.text + this.children.map((c) => c.textContent).join(''); }
    set textContent(v) { this.children.forEach((c) => { c.parent = null; }); this.children = []; this.text = String(v); }
    get innerHTML() { return misuse(false, 'innerHTML read'); }
    set innerHTML(v) { misuse(false, 'innerHTML'); }
    get outerHTML() { return misuse(false, 'outerHTML read'); }
    set outerHTML(v) { misuse(false, 'outerHTML'); }
    insertAdjacentHTML() { misuse(false, 'insertAdjacentHTML'); }
    setHTMLUnsafe() { misuse(false, 'setHTMLUnsafe'); }
    cloneNode(deep) {
      misuse(deep === true, 'a shallow clone');
      const c = new El(this.tagName);
      for (const [k, v] of this.attrs) c.attrs.set(k, v);
      c.text = this.text;
      this.children.forEach((k) => c.appendChild(k.cloneNode(true)));
      return c;
    }
    addEventListener(t, f, capture) { (this.on[t] ||= []).push({ f, capture: capture === true }); }
    removeEventListener(t, f) { this.on[t] = (this.on[t] || []).filter((x) => x.f !== f); }
    // dispatch runs ev's listeners from the top down to this element,
    // then back up, until one stops it; a click's from the window's
    // (capturing, as the one there is) to the document's, a pointerdown's
    // from the document's (capturing too).
    dispatch(type, over = {}) {
      const ev = {
        type, target: this, detail: 0, stopped: false, defaultPrevented: false,
        preventDefault() { this.defaultPrevented = true; }, stopPropagation() { this.stopped = true; },
        stopImmediatePropagation() { this.stopped = this.now = true; }, ...over,
      };
      const up = [];
      for (let e = this; e; e = e.parent) up.push(e);
      if (type === 'click') fire(winOn.click, ev);
      if (type === 'pointerdown') fire(docOn.pointerdown, ev);
      for (const [capture, path] of [[true, up.slice().reverse()], [false, up]]) {
        for (const e of path) {
          if (ev.stopped) return ev;
          for (const l of (e.on[type] || []).slice()) if (l.capture === capture && !ev.now) guarded(l.f)(ev);
        }
      }
      if (type === 'click' && !ev.stopped) fire(docOn.click, ev);
      return ev;
    }
    click() { return this.dispatch('click'); }
    focus(o) { misuse(!!o && o.preventScroll === true, 'a focus that scrolls'); L.active = this; }
    // all is every element under this one that ok holds of, in order.
    all(ok) {
      const out = [];
      for (const c of this.children) {
        if (ok(c)) out.push(c);
        out.push(...c.all(ok));
      }
      return out;
    }
  }
  for (const p of ['href', 'src', 'action', 'formAction', 'srcdoc', 'ping', 'target', 'title', 'id', 'dataset', 'className']) {
    Object.defineProperty(El.prototype, p, {
      get() { return misuse(false, p + ' read'); },
      set(v) { misuse(false, p + ' set'); },
    });
  }
  // A LooseEl is one the shared files make (touch.js, attn.js, dialog.js,
  // whose own rules their own tests hold): a class and data attributes
  // set as properties, and a dialog. Still no markup.
  class LooseEl extends El {
    setAttribute(k, v) { this.attrs.set(k, String(v)); }
    get className() { return this.getAttribute('class') || ''; }
    set className(v) { this.attrs.set('class', v); }
    get id() { return this.getAttribute('id') || ''; }
    set id(v) { this.attrs.set('id', v); }
    get dataset() {
      const e = this;
      return new Proxy({}, {
        get(_, k) { return e.attrs.get('data-' + k); },
        set(_, k, v) { e.attrs.set('data-' + k, String(v)); return true; },
      });
    }
    get firstChild() { return this.children[0] || null; }
    get firstElementChild() { return this.children[0] || null; }
    // touch.js's sheet measures itself to slide off.
    getBoundingClientRect() { return { top: 500, height: this.offsetHeight }; }
    insertBefore(c, at) {
      this.appendChild(c);
      if (at) {
        this.children.pop();
        this.children.splice(this.children.indexOf(at), 0, c);
      }
      return c;
    }
    querySelector(sel) { return this.all((e) => e.is(sel))[0] || null; }
    focus() { L.active = this; }
    showModal() { misuse(this.tagName === 'DIALOG' && this.isConnected && !this.open, 'showModal'); this.open = true; }
    close() {
      if (!this.open) return;
      this.open = false;
      setImmediate(() => this.dispatch('close'));
    }
  }
  const body = new LooseEl('body');
  body.top = true;
  body.attrs.set('data-phone', '');
  L.active = body;
  const byId = {};
  for (const [id, tag] of Object.entries(ELEMENT_IDS)) {
    byId[id] = new El(tag);
    byId[id].top = true;
    if (HIDDEN_IDS.includes(id)) byId[id].attrs.set('hidden', '');
  }
  byId.more.attrs.set('href', MORE);
  byId['nav-mark'].appendChild(new El('svg'));
  const emptyMark = L.emptyMark = new El('svg');
  emptyMark.appendChild(byId.ink);
  byId.icons = new El('template');
  byId.icons.content = new El('fragment');
  for (const name of ICONS) {
    const svg = new El('svg');
    svg.attrs.set('class', 'ico');
    svg.attrs.set('data-ico', name);
    byId.icons.content.appendChild(svg);
  }
  // The document's own two sheets, as shell.html has them.
  for (const [id, parts] of [['views', STATIONS.map((h) => ['a', { href: h, ...(h === '/' ? { 'aria-current': 'page' } : {}) }])], ['find', [['form', {}]]]]) {
    const d = byId[id] = new LooseEl('dialog');
    d.attrs.set('class', id === 'find' ? 'sheet top' : 'sheet');
    for (const [tag, set] of parts) {
      const e = d.appendChild(new LooseEl(tag));
      for (const [k, v] of Object.entries(set)) e.attrs.set(k, v);
    }
    if (id === 'views') {
      for (const [eid, tag] of Object.entries(ERASE_IDS)) {
        const e = byId[eid] = new El(tag);
        e.text = { erase: 'Erase this phone\'s copy', 'erase-no': 'Cancel', 'erase-yes': 'Erase' }[eid] || '';
        if (HIDDEN_IDS.includes(eid)) e.attrs.set('hidden', '');
        (eid === 'erase' || eid === 'ask' ? d : byId.ask).appendChild(e);
      }
      byId.erase.attrs.set('class', 'item');
    }
    const c = new LooseEl('button');
    c.attrs.set('class', 'item cancel');
    (id === 'find' ? d.children[0] : d).appendChild(c);
    body.appendChild(d);
  }
  // The capsule's Later (base.html phone-piles), its empty count and
  // name, and the views sheet's empty count on Later's row.
  const toLater = byId['to-later'] = new El('a');
  toLater.top = true;
  toLater.attrs.set('href', '/later');
  for (const [id, cls] of [['later-n', null], ['later-say', 'sr-only']]) {
    byId[id] = toLater.appendChild(new El('span'));
    if (cls) byId[id].attrs.set('class', cls);
  }
  byId['later-say'].text = 'Later';
  byId['later-ct'] = byId.views.children.find((e) => e.getAttribute('href') === '/later').appendChild(new El('span'));
  byId['later-ct'].attrs.set('class', 'ct');
  const input = byId.find.children[0].appendChild(new LooseEl('input'));
  input.value = '';
  input.select = () => { L.selected = input; };
  const line = byId.launch;
  L.line = line;
  L.byId = byId;
  L.win = win;
  const doc = {
    readyState: opts.readyState || 'interactive',
    visibilityState: opts.hidden ? 'hidden' : 'visible',
    referrer: st.referrer,
    documentElement: {
      setAttribute(k, v) {
        misuse(typeof k === 'string' && Object.hasOwn(ROOT_ATTRS, k) && ROOT_ATTRS[k](String(v)), 'the root\'s ' + k);
        attrs.set(k, String(v));
      },
      getAttribute(k) { return attrs.has(k) ? attrs.get(k) : null; },
      removeAttribute(k) { attrs.delete(k); },
      hasAttribute(k) { return k === 'data-shell' || attrs.has(k); },
      // With no rows the page is no longer than the window.
      get scrollHeight() { return byId.rows.children.length > 0 ? 3000 : win.innerHeight; },
    },
    addEventListener(t, f) { (docOn[t] ||= []).push(f); },
    removeEventListener(t, f) { docOn[t] = (docOn[t] || []).filter((x) => x !== f); },
    getElementById(id) { return byId[id] || null; },
    querySelector(sel) { misuse(sel === '.empty-mark:not(#moving)', 'document.querySelector ' + sel); return emptyMark; },
    createElement(tag) {
      L.created.push(tag);
      if (st.hooks.create) st.hooks.create(tag);
      return new El(tag);
    },
    write() { misuse(false, 'document.write'); },
    writeln() { misuse(false, 'document.writeln'); },
  };
  // The same document as the shared files have it.
  const looseDoc = Object.create(doc, {
    createElement: { value(tag) { return new LooseEl(tag); } },
    createTextNode: { value(t) { const e = new LooseEl('#text'); e.text = String(t); return e; } },
    body: { value: body },
    activeElement: { get() { return L.active; } },
  });
  // An EventSource says nothing until a test has it.
  class EventSource {
    constructor(url) {
      misuse(url === '/events', 'EventSource ' + url);
      this.closed = false;
      this.on = {};
      L.streams.push(this);
    }
    addEventListener(t, f) { (this.on[t] ||= []).push(f); }
    close() { this.closed = true; }
    say(type, data) { for (const f of this.on[type] || []) guarded(f)({ data: typeof data === 'string' ? data : JSON.stringify(data) }); }
  }
  const sw = {
    controller: st.controller ? { scriptURL: ORIGIN + '/phone/app/worker.js' } : null,
    getRegistrations() {
      L.sw.push('getRegistrations');
      const h = st.hooks.getRegistrations && st.hooks.getRegistrations();
      return (h || Promise.resolve()).then(() => st.regs.slice());
    },
    register(script, o) {
      L.sw.push('register');
      st.log.push('register');
      const make = () => {
        let r = st.regs.find((x) => x.scope === ORIGIN + o.scope);
        if (!r) st.regs.push(r = registration(st, o.scope, script, st.registerSlot));
        return r;
      };
      const h = st.hooks.register && st.hooks.register();
      return (h || Promise.resolve()).then(make);
    },
    addEventListener(t, f) { L.sw.push('addEventListener'); L.swOn[t] = f; },
  };
  let listings = 0;
  const caches = {
    keys() {
      listings++;
      const h = st.hooks.cacheKeys && st.hooks.cacheKeys(listings);
      return (h || Promise.resolve()).then(() => [...st.caches]);
    },
    delete(name) {
      st.log.push('delete cache ' + name);
      const h = st.hooks.cacheDelete && st.hooks.cacheDelete(name);
      return Promise.resolve(h !== undefined ? h : st.caches.delete(name));
    },
  };
  const indexedDB = {
    open(name, version) {
      misuse(name === 'pneu-local' && version === 1, 'open ' + name + ' ' + version);
      L.idbOpens++;
      const req = { result: undefined, error: null };
      setImmediate(async () => {
        const outcome = st.hooks.open ? await st.hooks.open() : undefined;
        if (outcome === 'fail') {
          req.error = new Error('the database could not be opened');
          if (req.onerror) guarded(req.onerror)();
          return;
        }
        req.result = database(st, L, misuse, guarded);
        if (!st.dbExists) {
          st.dbExists = true;
          guarded(req.onupgradeneeded)();
        }
        guarded(req.onsuccess)();
      });
      return req;
    },
  };
  // fetch answers from st.server, honouring the request's AbortSignal at
  // every step. A body is read through its stream in 64 KiB chunks (each
  // counted in st.read by URL), st.hooks.body(url) able to hold or fail
  // it after its headers have come.
  const aborted = () => Object.assign(new Error('the fetch was aborted'), { name: 'AbortError' });
  function fetch(url, init) {
    if (st.hooks.fetchThrow && st.hooks.fetchThrow(url)) throw new TypeError('refused at once');
    const { signal, ...rest } = init || {};
    misuse(signal instanceof AbortSignal, 'a fetch without a signal');
    L.fetches.push({ url, init: rest });
    L.signals.push(signal);
    const watch = (p) => new Promise((resolve, reject) => {
      if (signal.aborted) return reject(aborted());
      signal.addEventListener('abort', () => reject(aborted()), { once: true });
      p.then(resolve, reject);
    });
    return watch(Promise.resolve(st.server(st, url, init)).then((a) => {
      if (a === 'throw') throw new TypeError('Load failed');
      const bytes = a.bytes ? new Uint8Array(a.bytes) : new TextEncoder().encode(a.body ?? '');
      const length = a.length !== undefined ? a.length : String(bytes.length);
      const h = { 'retry-after': a.retry ?? null, 'content-type': a.ctype ?? null, 'pneu-instance': a.instance ?? null, 'content-length': length };
      let off = 0, held = false;
      const reader = {
        read() {
          return watch((async () => {
            if (!held) {
              held = true;
              const o = st.hooks.body ? await st.hooks.body(url) : undefined;
              if (o === 'fail') throw new TypeError('the body failed');
            }
            if (off >= bytes.length) return { done: true, value: undefined };
            const value = bytes.slice(off, off + 65536);
            off += value.byteLength;
            st.read[url] = (st.read[url] || 0) + value.byteLength;
            return { done: false, value };
          })());
        },
        cancel() { return Promise.resolve(); },
      };
      return {
        type: a.type ?? 'basic', redirected: !!a.redirected, status: a.status ?? 200,
        headers: { get(k) { return h[k.toLowerCase()] ?? null; } },
        body: { getReader() { return reader; } },
        arrayBuffer() { return misuse(false, 'a body read whole'); },
        text() {
          misuse(rest.method === 'POST', 'a body read whole');
          return watch(Promise.resolve(st.hooks.body ? st.hooks.body(url) : undefined).then(() => new TextDecoder().decode(bytes)));
        },
        json() {
          misuse(url.startsWith('/attention/'), 'a body read whole');
          return Promise.resolve(JSON.parse(new TextDecoder().decode(bytes)));
        },
        ok: (a.status ?? 200) < 400,
      };
    }));
  }
  const location = {
    origin: ORIGIN,
    reload() { L.moves.push('reload'); st.log.push('reload'); },
    replace(u) { L.moves.push('replace ' + u); st.log.push('replace ' + u); },
    assign(u) { L.moves.push('assign ' + u); st.log.push('assign ' + u); },
  };
  const history = { state: st.entry, replaceState(s, t) { misuse(t === '' && arguments.length === 2, 'replaceState'); this.state = st.entry = structuredClone(s); } };
  const navigator = { standalone: st.standalone, serviceWorker: sw, get onLine() { return st.onLine; },
    clearAppBadge() { L.badges++; return st.badgeRefused ? Promise.reject(new Error('no')) : Promise.resolve(); } };
  // The phone's clock, which every Date follows, and its timers: one of
  // no delay runs as the next task, a longer one when advance() brings
  // the clock to it.
  class PhoneDate extends Date {
    constructor(...a) {
      if (a.length === 0) super(st.clock);
      else super(...a);
    }
    static now() { return st.clock; }
  }
  st.timerID ||= 0;
  const setTimeoutFake = (f, ms) => {
    const id = ++st.timerID;
    const g = guarded(f);
    if (!(ms > 0)) setImmediate(() => { if (!st.cleared?.has(id)) g(); });
    else st.timers.push({ id, due: st.clock + ms, f: g });
    return id;
  };
  const clearTimeoutFake = (id) => {
    (st.cleared ||= new Set()).add(id);
    st.timers = st.timers.filter((t) => t.id !== id);
  };
  // SHA-256 that answers at once, unless st.hooks.digest holds or fails it.
  const crypto = {
    subtle: {
      digest(alg, data) {
        misuse(alg === 'SHA-256' && data instanceof Uint8Array, 'digest ' + alg);
        const sum = new Uint8Array(createHash('sha256').update(data).digest()).buffer;
        const h = st.hooks.digest && st.hooks.digest(data);
        return Promise.resolve(h).then((o) => {
          if (o === 'fail') throw new Error('the digest failed');
          return sum;
        });
      },
    },
  };
  const shared = vm.runInThisContext('(function (window, document, location, fetch, requestAnimationFrame, setTimeout, clearTimeout, Date) {\n' + SHARED.filter((n) => n !== opts.omit).map((n) => SHARED_SRC[n]).join('\n') + '\n})');
  const run = vm.runInThisContext('(function (window, document, navigator, location, history, caches, indexedDB, fetch, requestAnimationFrame, setTimeout, clearTimeout, TextDecoder, URL, Date, crypto, EventSource) {\n' +
    (opts.listSrc ?? LIST_SRC) + '\n' + (opts.actSrc ?? ACT_SRC) + '\n' + (opts.src || SRC) + '\n})');
  L.setTimeout = setTimeoutFake;
  L.clearTimeout = clearTimeoutFake;
  L.Date = PhoneDate;
  shared.call(win, win, looseDoc, { pathname: '/phone/app/', search: '' }, fetch, (f) => { L.frames.push(f); }, setTimeoutFake, clearTimeoutFake, PhoneDate);
  run(win, doc, navigator, location, history, caches, indexedDB, fetch, (f) => { L.frames.push(f); }, setTimeoutFake, clearTimeoutFake, TextDecoder, URL, PhoneDate, crypto, EventSource);

  L.frame = () => { for (const f of L.frames.splice(0)) guarded(f)(); };
  L.show = () => { doc.visibilityState = 'visible'; fire(docOn.visibilitychange, {}); };
  L.hide = () => { doc.visibilityState = 'hidden'; fire(docOn.visibilitychange, {}); };
  L.pageshow = (persisted) => fire(winOn.pageshow, { persisted });
  L.touch = (type, n) => fire(winOn[type], { touches: { length: n } });
  L.pagehide = () => fire(winOn.pagehide, {});
  L.scroll = (y) => { win.scrollY = y; L.scrolled = st.clock; fire(winOn.scroll, {}); };
  // reveal is the page's first frame after a navigation that has a view
  // transition: the type it was given, '' for none (skipped).
  L.reveal = () => {
    let type = '';
    fire(winOn.pagereveal, { viewTransition: { types: { add(t) { type = t; } }, ready: never(), skipTransition() { type = ''; } } });
    return type;
  };
  // tapRow is a tap on the row's link; link one on a link of the page's
  // foot or fold.
  L.tapRow = (subject) => {
    const a = L.row(subject).children[0];
    L.touch('touchstart', 1);
    L.touch('touchend', 0);
    return a.dispatch('click', { detail: 1 });
  };
  L.link = (href) => {
    const a = new El('a');
    a.attrs.set('href', href);
    return a.dispatch('click', { detail: 1 });
  };
  // controls: a tap on one of the floating controls, on a view of the
  // views sheet, and a search typed and sent.
  L.control = (id) => { L.touch('touchstart', 1); L.touch('touchend', 0); return byId[id].dispatch('click', { detail: 1 }); };
  // resync is a Sync, the shell's one way to ask for one: a pull past the
  // mark's whole, from the page at its top and at rest, and back, taking
  // no time but what the page needs to be at rest.
  L.resync = () => {
    if (st.clock - L.scrolled < 100) st.clock = L.scrolled + 100;
    L.down(null);
    L.page(-80, 0);
    L.up();
    L.page(0, 0);
  };
  L.view = (href, pressed = true) => {
    const a = byId.views.children.find((e) => e.getAttribute('href') === href);
    if (pressed) a.dispatch('pointerdown', { pointerId: 3 });
    return a.dispatch('click', { detail: 1 });
  };
  L.search = (q) => {
    input.value = q;
    return byId.find.children[0].dispatch('submit');
  };
  L.input = input;
  L.heads = () => L.fetches.filter((f) => f.init.method === 'HEAD').map((f) => f.url);
  L.controllerchange = () => fire([L.swOn.controllerchange], {});
  L.loaded = () => { doc.readyState = 'interactive'; fire(docOn.DOMContentLoaded, {}); };
  L.checkin = () => attrs.get('data-checkin') ?? null;
  L.checkins = () => L.fetches.filter((f) => f.url === '/phone/checkin').length;
  L.snapshots = () => L.fetches.filter((f) => f.url === '/phone/snapshot').length;
  L.copy = () => attrs.get('data-copy') ?? null;
  L.sync = () => attrs.get('data-sync') ?? null;
  // motion is what moves (data-mark), popped whether a pull has popped
  // its mark (data-pull).
  L.motion = () => attrs.get('data-mark') ?? null;
  L.popped = () => attrs.has('data-pull');
  L.text = (id) => byId[id].textContent;
  L.shown = (id) => !byId[id].hasAttribute('hidden');
  L.click = (id) => byId[id].click();
  // rows is the list as drawn, a row a line of what it says.
  L.rows = () => byId.rows.children.map((li) => {
    const cls = li.getAttribute('class');
    if (cls === 'sec') return 'sec ' + li.getAttribute('data-sec') + ' ' + li.textContent + ' ' + li.all((e) => e.tagName === 'SVG').map((e) => e.getAttribute('data-ico'));
    const a = li.children[0];
    assert.equal(li.children.length, 2);
    const part = (c) => a.all((e) => e.getAttribute('class') === c).map((e) => e.textContent).join('');
    const icons = a.all((e) => e.tagName === 'SVG').map((e) => e.getAttribute('data-ico')).join(',');
    return [cls, li.getAttribute('data-attn'), a.getAttribute('href'), part('authors'), part('count'), part('date'), part('subject'), part('snip'),
      icons].join(' | ');
  });
  L.subjects = () => byId.rows.children.filter((li) => li.getAttribute('class') !== 'sec')
    .map((li) => li.children[0].all((e) => e.getAttribute('class') === 'subject')[0].textContent);
  // A row's li by its subject; a hold of it, as a finger gives one: down,
  // held past touch.js's HOLD_MS, and up, with the click that follows.
  L.row = (subject) => byId.rows.children.find((li) => li.getAttribute('class') !== 'sec' &&
    li.children[0].all((e) => e.getAttribute('class') === 'subject')[0].textContent === subject);
  L.press = (e) => {
    L.touch('touchstart', 1);
    const at = { pointerId: 1, clientX: 50, clientY: 50, button: 0 };
    e.dispatch('pointerdown', at);
  };
  L.lift = (e) => {
    e.dispatch('pointerup', { pointerId: 1, clientX: 50, clientY: 50 });
    L.touch('touchend', 0);
    return e.isConnected ? e.dispatch('click', { detail: 1 }) : null;
  };
  // A finger on the row of that subject (or on an li, or with none on the
  // page), as the engine gives its events: down at (x, y), to each point,
  // and up, with the click a browser may still send.
  L.down = (on, x = 300, y = 100, id = 1) => {
    const li = L.finger = typeof on === 'string' ? L.row(on) : on;
    L.fingers = (id === 1 ? 0 : L.fingers) + 1;
    L.at = { pointerId: id, clientX: x, clientY: y, button: 0 };
    const ev = { ...L.at, timeStamp: st.clock };
    if (li) li.children[0].dispatch('pointerdown', ev);
    else fire(docOn.pointerdown, ev);
    L.touch('touchstart', L.fingers);
  };
  L.to = (x, y = L.at.clientY, ms = 16) => {
    st.clock += ms;
    Object.assign(L.at, { clientX: x, clientY: y });
    if (L.finger) L.finger.children[0].dispatch('pointermove', { ...L.at, timeStamp: st.clock });
  };
  L.up = (click = false) => {
    const a = L.finger && L.finger.children[0];
    if (a) a.dispatch('pointerup', { ...L.at, timeStamp: st.clock });
    L.fingers = 0;
    L.touch('touchend', 0);
    return click && a ? a.dispatch('click', { detail: 1 }) : null;
  };
  // page is the page scrolled to y with no finger's word on it: what a
  // finger drags, or a bounce; pulled how much of the mark is drawn, in
  // hundredths: the navigation row's while there are rows, the empty
  // mark's ink without, the other at rest.
  L.page = (y, ms = 16) => { st.clock += ms; L.scroll(y); };
  L.drew = (e) => {
    const v = e.styles.strokeDashoffset || '';
    return v === '' ? 0 : Math.round((1 - Number(v)) * 100);
  };
  L.pulled = () => {
    const empty = byId.list.hasAttribute('data-empty'), at = empty ? byId.ink : byId['nav-mark'].children[0];
    assert.equal(L.drew(empty ? byId['nav-mark'].children[0] : byId.ink), 0, 'the other mark is at rest');
    return L.drew(at);
  };
  // swiped is how the row of an li stands: its state, where its link is,
  // and whether the ground is under it; null for one at rest.
  L.swiped = (li) => {
    const how = li.getAttribute('data-swipe'), t = li.children[0].styles.transform || '', g = li.children.filter((e) => e.getAttribute('class') === 'ground').length;
    return how === null && t === '' && g === 0 ? null : [how, t, g];
  };
  L.hold = async (subject) => {
    const li = L.row(subject);
    L.press(li);
    await advance(st, 500);
    L.lift(li);
    await flush();
  };
  // The open sheet, or the chooser: its words, and a tap on a button of
  // it by its label.
  L.dialog = () => body.children.find((d) => d.tagName === 'DIALOG' && d.open) || null;
  L.sheet = () => {
    const d = L.dialog();
    return d && { title: d.all((e) => e.getAttribute('class') === 'title').map((e) => e.textContent).join(''), note: d.all((e) => e.getAttribute('class') === 'ntext').map((e) => e.textContent).join(''),
      items: d.all((e) => e.tagName === 'BUTTON' && e.getAttribute('class') === 'item').map((e) => e.textContent) };
  };
  L.tap = (label) => {
    const b = L.dialog().all((e) => e.tagName === 'BUTTON' && (e.textContent === label || e.all((x) => x.getAttribute('class') === 'name' && x.textContent === label).length > 0))[0];
    b.dispatch('pointerdown', { pointerId: 2 });
    b.dispatch('click', { detail: 1 });
  };
  // act holds the row and taps the sheet's item.
  L.act = async (subject, label) => {
    await L.hold(subject);
    L.tap(label);
  };
  // The toast as it shows: its words, then Undo if it has one; null when
  // it doesn't.
  L.toast = () => {
    const s = byId.status;
    if (!(s.getAttribute('class') || '').startsWith('show')) return null;
    return (s.getAttribute('class') === 'show error' ? '! ' : '') + s.children.map((c) => c.textContent).filter(Boolean).join(' | ');
  };
  L.undo = () => byId.status.children.find((c) => c.is('button.undo')).click();
  L.stream = () => L.streams[L.streams.length - 1];
  L.hello = () => L.stream().say('hello', { epoch: 'e1', gen: 1, accounts: [] });
  L.posts = () => L.fetches.filter((f) => f.init.method === 'POST').map((f) => f.url + ' ' + decodeURIComponent(f.init.body));
  // later is Later's count as the capsule and the views sheet show it:
  // the capsule's number, its name, the sheet's count (its words and its
  // number), each as text.
  L.later = () => [byId['later-n'].textContent, byId['later-say'].textContent, byId['later-ct'].textContent].join(' | ');
  return L;
}

// launched is a launch past its first frame, with everything it started
// settled.
async function launched(st, opts) {
  const L = launch(st, opts);
  await flush();
  L.frame();
  await flush();
  return L;
}
// retired: the copy, the shell's registration, its caches and the recorded
// mark gone, the push registration and any other cache kept, the rows
// gone, and one move, to /.
function assertRetired(st, L, otherCaches = []) {
  assert.equal(st.idb.has('copy'), false);
  assert.equal(typeof st.idb.get('erase'), 'number');
  assert.deepEqual(L.byId.rows.children, []);
  assert.deepEqual(st.regs.map((r) => r.scope), [PUSH_SCOPE]);
  assert.deepEqual([...st.caches], otherCaches);
  assert.equal(st.idb.has('reset'), false);
  assert.deepEqual(L.moves, ['replace /']);
  assert.equal(L.checkin(), null);
}

// untouched: everything as phone() made it, and no move.
function assertUntouched(st, L) {
  assert.deepEqual(st.regs.map((r) => r.scope), [SHELL_SCOPE, PUSH_SCOPE]);
  assert.deepEqual([...st.caches], ['pneu-shell-v1']);
  assert.equal(st.idb.get('reset'), M);
  assert.deepEqual(L.moves, []);
  assert.deepEqual(effects(st), []);
}

test('an admitted launch registers, checks in once after its first frame, and is current with the mark it recorded', async () => {
  const st = phone({ idb: new Map(), dbExists: false });
  const L = launch(st);
  assert.equal(L.attrs.has('data-admitted'), true);
  await flush();
  assert.equal(L.checkins(), 0);
  assert.deepEqual(L.sw, ['addEventListener', 'getRegistrations', 'register']);
  assert.deepEqual(st.log, ['register', 'update', 'create meta']);
  L.frame();
  await flush();
  assert.deepEqual(L.fetches, [{ url: '/phone/checkin', init: CHECKIN_INIT }]);
  assert.equal(st.idb.get('reset'), M);
  assert.equal(L.checkin(), 'current');
  // The server sent no hash, so nothing was asked for and nothing is saved.
  assert.equal(L.line.textContent, "Nothing is saved on this phone yet · couldn't check");
  assert.equal(L.snapshots(), 0);

  const again = await launched(st);
  assert.equal(again.checkin(), 'current');
  assert.deepEqual(effects(st), ['put reset']);
  assert.deepEqual(again.moves, []);
});

test('another mark retires in order: the registration, then the shell caches, then the mark, then one move to /', async () => {
  const st = phone({ idb: new Map([['reset', OTHER]]) });
  st.caches.add('another-origin-thing');
  const L = await launched(st);
  assertRetired(st, L, ['another-origin-thing']);
  assert.deepEqual(effects(st), [...ERASE, 'unregister ' + SHELL_SCOPE, 'delete cache pneu-shell-v1', 'delete reset', 'replace /']);
  // Returns after it check in no more.
  L.show();
  L.pageshow(true);
  await flush();
  assert.equal(L.checkins(), 1);
});

test('no session, and a shell older than the oldest, retire', async () => {
  for (const a of [answer(200, 'application/json', '{"version":1,"session":false}'), sessionAnswer(M, N + 1)]) {
    const st = phone({ server: (s, url) => (url === '/phone/checkin' ? a : defaultServer(s, url)) });
    assertRetired(st, await launched(st));
  }
});

test('retiring waits for the register and update chain in flight, and then registers and updates nothing', async () => {
  // Held at the worker check: register is never called.
  let st = phone({ idb: new Map([['reset', OTHER]]) });
  const listed = deferred();
  st.hooks.getRegistrations = once(() => listed.promise);
  let L = await launched(st);
  assert.deepEqual(effects(st), ERASE);
  listed.resolve();
  await flush();
  assert.equal(L.sw.includes('register'), false);
  assertRetired(st, L);

  // Held at register: update is never called, and nothing is unregistered
  // before it settles.
  st = phone({ idb: new Map([['reset', OTHER]]) });
  const registered = deferred();
  st.hooks.register = once(() => registered.promise);
  L = await launched(st);
  assert.deepEqual(effects(st), ERASE);
  registered.resolve();
  await flush();
  assert.equal(st.log.includes('update'), false);
  assertRetired(st, L);
  assert.deepEqual(st.log.slice(0, 4), ['register', ...ERASE, 'unregister ' + SHELL_SCOPE]);
});

test('a reload waiting on a finger is dropped when retiring begins, a new controller then moves nothing, and the one move to / waits for the finger', async () => {
  const st = phone({ idb: new Map([['reset', OTHER]]) });
  const unregistered = deferred();
  st.hooks.unregister = (r) => unregistered.promise.then((v) => { drop(st, r); return v; });
  const L = launch(st);
  await flush();
  L.touch('touchstart', 1);
  L.controllerchange();
  assert.deepEqual(L.moves, []);
  L.frame();
  await flush();
  assert.deepEqual(effects(st), [...ERASE, 'unregister ' + SHELL_SCOPE]);
  L.touch('touchend', 0);
  L.controllerchange();
  assert.deepEqual(L.moves, []);
  L.touch('touchstart', 1);
  unregistered.resolve(true);
  await flush();
  assert.equal(st.idb.has('reset'), false);
  assert.deepEqual(L.moves, []);
  L.touch('touchend', 0);
  assert.deepEqual(L.moves, ['replace /']);
  L.touch('touchstart', 1);
  L.touch('touchend', 0);
  L.controllerchange();
  assert.deepEqual(L.moves, ['replace /']);
});

test('a new controller reloads once, never under a finger, and not for the first worker of a page the server answered', async () => {
  let st = phone();
  let L = await launched(st);
  L.touch('touchstart', 1);
  L.controllerchange();
  assert.deepEqual(L.moves, []);
  L.touch('touchend', 0);
  L.controllerchange();
  L.touch('touchend', 0);
  await advance(st, 100);
  assert.deepEqual(L.moves, ['reload']);

  st = phone({ controller: false });
  L = await launched(st);
  assert.equal(L.checkin(), 'current');
  L.controllerchange();
  assert.deepEqual(L.moves, []);
  L.controllerchange();
  assert.deepEqual(L.moves, ['reload']);
});

test('a retire that stops part way leaves the rest for the next launch, which finishes it', async () => {
  const other = () => new Map([['reset', OTHER]]);
  const stops = {
    'unregister rejects': (st) => { st.hooks.unregister = () => Promise.reject(new Error('no')); },
    'unregister answers false and the registration is still listed': (st) => { st.hooks.unregister = () => Promise.resolve(false); },
    'a cache delete leaves the cache': (st) => { st.hooks.cacheDelete = () => false; },
    'an install in flight makes a cache late': (st) => {
      st.hooks.cacheDelete = once((name) => { st.caches.delete(name); st.caches.add('pneu-shell-v2'); return true; });
    },
    'forgetting the mark fails': (st) => { st.hooks.tx = (mode, ops) => (ops.some((o) => o[0] === 'delete' && o[1] === 'reset') ? 'fail' : undefined); },
    'forgetting the mark aborts': (st) => { st.hooks.tx = (mode, ops) => (ops.some((o) => o[0] === 'delete' && o[1] === 'reset') ? 'abort' : undefined); },
    'the erase fails': (st) => { st.hooks.tx = (mode, ops) => (ops.some((o) => o[0] === 'delete' && o[1] === 'copy') ? 'fail' : undefined); },
    'a cache delete rejects': (st) => { st.hooks.cacheDelete = () => Promise.reject(new Error('no')); },
    'the first listing of the caches fails': (st) => { st.hooks.cacheKeys = (n) => (n === 1 ? Promise.reject(new Error('no')) : undefined); },
    'the listing after the deletes fails': (st) => { st.hooks.cacheKeys = (n) => (n === 2 ? Promise.reject(new Error('no')) : undefined); },
  };
  for (const [name, setup] of Object.entries(stops)) {
    const st = phone({ idb: other() });
    setup(st);
    const L = await launched(st);
    assert.deepEqual(L.moves, [], name);
    assert.equal(st.idb.get('reset'), OTHER, name);
    const fx = effects(st);
    if (name === 'the erase fails') {
      assert.deepEqual(fx, [], name);
      assert.deepEqual(st.regs.map((r) => r.scope), [SHELL_SCOPE, PUSH_SCOPE], name);
    }
    if (name.startsWith('unregister')) {
      assert.deepEqual(fx, [...ERASE, 'unregister ' + SHELL_SCOPE], name);
      assert.deepEqual([...st.caches], ['pneu-shell-v1'], name);
    }
    if (name === 'the first listing of the caches fails') {
      assert.deepEqual(fx, [...ERASE, 'unregister ' + SHELL_SCOPE], name);
      assert.deepEqual([...st.caches], ['pneu-shell-v1'], name);
    }
    if (name === 'the listing after the deletes fails') {
      assert.deepEqual(fx, [...ERASE, 'unregister ' + SHELL_SCOPE, 'delete cache pneu-shell-v1'], name);
    }
    // Stopped: a return doesn't check in again in this document.
    L.show();
    await flush();
    assert.equal(L.checkins(), 1, name);

    st.hooks = {};
    const next = await launched(st);
    assertRetired(st, next);
  }
});

test('a check-in asked for while a retire runs never runs, and the retire is not begun twice', async () => {
  const st = phone({ idb: new Map([['reset', OTHER]]) });
  const unregistered = deferred();
  st.hooks.unregister = (r) => unregistered.promise.then((v) => { drop(st, r); return v; });
  const L = await launched(st);
  L.show();
  L.pageshow(true);
  await flush();
  unregistered.resolve(true);
  await flush();
  assert.equal(L.checkins(), 1);
  assertRetired(st, L);
  assert.deepEqual(effects(st), [...ERASE, 'unregister ' + SHELL_SCOPE, 'delete cache pneu-shell-v1', 'delete reset', 'replace /']);
});

test('unregister answering false with the registration gone goes on', async () => {
  const st = phone({ idb: new Map([['reset', OTHER]]) });
  st.hooks.unregister = (r) => { drop(st, r); return Promise.resolve(false); };
  assertRetired(st, await launched(st));
});

test('data-checkin says what the latest check-in found: a success, then a 500 in the same document', async () => {
  const st = phone();
  const L = await launched(st);
  assert.equal(L.checkin(), 'current');
  const held = deferred();
  st.server = (s, url) => (url === '/phone/checkin' ? held.promise : defaultServer(s, url));
  L.show();
  await flush();
  assert.equal(L.checkin(), null);
  held.resolve(answer(500, 'text/plain', 'no'));
  await flush();
  assert.equal(L.checkin(), null);
  assertUntouched(st, L);
});

test('a failed write of the mark leaves the page not current, and the next check-in records it', async () => {
  const st = phone({ idb: new Map(), dbExists: false });
  st.hooks.tx = (mode, ops) => (ops.some((o) => o[0] === 'put') ? 'fail' : undefined);
  const L = await launched(st);
  assert.equal(L.checkin(), null);
  assert.equal(st.idb.has('reset'), false);
  st.hooks = {};
  L.show();
  await flush();
  assert.equal(L.checkin(), 'current');
  assert.equal(st.idb.get('reset'), M);
});

test('an unreadable database records nothing, retires nothing on a mark, and leaves the page not current', async () => {
  const st = phone({ idb: new Map([['reset', OTHER]]) });
  st.hooks.tx = (mode) => (mode === 'readonly' ? 'fail' : undefined);
  const L = await launched(st);
  assert.equal(L.checkin(), null);
  assert.equal(st.idb.get('reset'), OTHER);
  assert.deepEqual(effects(st), []);
});

test('one check-in at a time: those asked for meanwhile run after it, once', async () => {
  const st = phone();
  const held = deferred();
  st.server = once(() => held.promise);
  const L = launch(st);
  await flush();
  L.frame();
  await flush();
  assert.equal(L.checkins(), 1);
  L.show();
  L.pageshow(true);
  L.show();
  await flush();
  assert.equal(L.checkins(), 1);
  st.server = defaultServer;
  held.resolve(sessionAnswer(M));
  await flush();
  assert.equal(L.checkins(), 2);
  await flush();
  assert.equal(L.checkins(), 2);
  assert.equal(L.checkin(), 'current');
});

test('returns check in: shown again, and a pageshow restoring the page, not a pageshow that loads it', async () => {
  const st = phone();
  const L = await launched(st);
  assert.equal(L.checkins(), 1);
  L.pageshow(false);
  L.hide();
  await flush();
  assert.equal(L.checkins(), 1);
  L.pageshow(true);
  await flush();
  assert.equal(L.checkins(), 2);
  L.show();
  await flush();
  assert.equal(L.checkins(), 3);
});

test('the first check-in is after the first frame, and a page loaded hidden checks in once, after a frame once first shown', async () => {
  let st = phone();
  let L = launch(st);
  await flush();
  assert.equal(L.checkins(), 0);
  // A return before the first frame is no check-in of its own.
  L.show();
  L.pageshow(true);
  await flush();
  assert.equal(L.checkins(), 0);
  L.frame();
  await flush();
  assert.equal(L.checkins(), 1);
  L.frame();
  await flush();
  assert.equal(L.checkins(), 1);

  // Loaded hidden: shown, it waits for a frame, and checks in once.
  st = phone();
  L = launch(st, { hidden: true });
  await flush();
  assert.equal(L.checkins(), 0);
  L.show();
  await flush();
  assert.equal(L.checkins(), 0);
  L.frame();
  await flush();
  assert.equal(L.checkins(), 1);
  L.frame();
  await flush();
  assert.equal(L.checkins(), 1);
  // Returns after the first check in at once.
  L.hide();
  L.show();
  await flush();
  assert.equal(L.checkins(), 2);

  // A document still loading draws its line, and asks for its frame, at
  // DOMContentLoaded.
  st = phone();
  L = launch(st, { readyState: 'loading' });
  assert.equal(L.frames.length, 0);
  L.docOn.DOMContentLoaded[0]();
  L.frame();
  await flush();
  assert.equal(L.checkins(), 1);
});

test('a check-in that throws at once leaves no flight behind', async () => {
  const st = phone();
  const L = await launched(st);
  st.hooks.fetchThrow = once(() => true);
  L.show();
  await flush();
  assert.equal(L.checkins(), 1);
  L.show();
  await flush();
  assert.equal(L.checkins(), 2);
  assert.equal(L.checkin(), 'current');
});

test('a launch not admitted touches nothing', async () => {
  for (const [name, over] of Object.entries({
    'not the Home Screen app': { standalone: false },
    'standalone undefined': { standalone: undefined },
    'a link from another origin': { referrer: 'https://elsewhere.example/' },
    'another port': { referrer: 'https://host.tailnet-example.ts.net:7322/' },
    'a referrer that is no URL': { referrer: 'not a url' },
  })) {
    const st = phone(over);
    const L = launch(st);
    await flush();
    L.frame();
    await flush();
    // attn.js's own blur listener is there on any document that loads it.
    // Not the app: the one mark that picks the fallback's words for a tab.
    const tab = over.standalone !== true && !('referrer' in over);
    assert.deepEqual([L.fetches, L.frames, L.sw, L.moves, L.idbOpens, [...L.attrs.keys()], L.line.textContent, Object.keys(L.docOn), Object.keys(L.winOn), st.log,
      L.created, L.shown('list'), L.streams, L.byId.rows.on],
      [[], [], [], [], 0, tab ? ['data-browser'] : [], '', [], ['blur'], [], [], false, [], {}], name);
  }
  // Its own origin's referrer is admitted.
  const st = phone({ referrer: ORIGIN + '/' });
  assert.equal((await launched(st)).checkin(), 'current');
});

test('a rollback is a 404 from pneu for the check-in and then for the worker script, asked apart from registering', async () => {
  const gone = answer(404, 'text/plain', 'not found');
  const st = phone({ server: () => gone });
  const L = await launched(st);
  assert.deepEqual(L.fetches, [{ url: '/phone/checkin', init: CHECKIN_INIT }, { url: '/phone/app/worker.js', init: PROBE_INIT }]);
  assert.equal(L.sw.filter((c) => c === 'register').length, 1);
  assertRetired(st, L);
});

test('an answer that is not the server\'s well-formed word removes nothing', async () => {
  const notPneu = (a) => ({ ...a, instance: null });
  const gone = answer(404, 'text/plain', 'not found');
  const cases = {
    'a 404 of the check-in alone, the worker script served': { checkin: gone },
    'a 404 of the check-in, the worker script a 404 not from pneu': { checkin: gone, worker: notPneu(gone) },
    'a 404 of the check-in, the worker script a 404 not basic': { checkin: gone, worker: { ...gone, type: 'cors' } },
    'a 404 of the check-in, the worker script redirected': { checkin: gone, worker: { ...gone, redirected: true } },
    'a 404 of the check-in, the worker script thrown': { checkin: gone, worker: 'throw' },
    'both 404s not from pneu': { checkin: notPneu(gone), worker: notPneu(gone), probe: false },
    'no session, not from pneu': { checkin: notPneu(answer(200, 'application/json', '{"version":1,"session":false}')) },
    'a 500': { checkin: answer(500, 'text/plain', 'no') },
    'a redirect': { checkin: answer(0, null, '', { type: 'opaqueredirect' }) },
    'no session as text': { checkin: answer(200, 'text/plain', '{"version":1,"session":false}') },
    'another mark spelled as a number': { checkin: answer(200, 'application/json', '{"version":1,"session":true,"reset":3,"oldest":1}') },
    'thrown': { checkin: 'throw' },
  };
  for (const [name, c] of Object.entries(cases)) {
    const st = phone({
      server: (s, url) => (url === '/phone/checkin' ? c.checkin : url === '/phone/app/worker.js' && c.worker ? c.worker : defaultServer(s, url)),
    });
    const L = await launched(st);
    assertUntouched(st, L);
    assert.equal(L.checkin(), null, name);
    const probed = L.fetches.some((f) => f.url === '/phone/app/worker.js');
    assert.equal(probed, c.checkin !== 'throw' && c.checkin.status === 404 && c.probe !== false, name);
  }
});

test('the page is not current while the mark\'s write is uncommitted, nor if the write aborts', async () => {
  // Held between its request's success and its transaction's completion.
  let st = phone({ idb: new Map(), dbExists: false });
  const committed = deferred();
  let put = null;
  st.hooks.tx = (mode, ops) => {
    const p = ops.find((o) => o[0] === 'put');
    if (!p) return undefined;
    put = p[3];
    return committed.promise;
  };
  let L = await launched(st);
  assert.equal(put && put.result, 'reset');
  assert.equal(L.checkin(), null);
  assert.equal(st.idb.has('reset'), false);
  committed.resolve();
  await flush();
  assert.equal(L.checkin(), 'current');
  assert.equal(st.idb.get('reset'), M);

  // Aborted after its request succeeded: abort alone, no error. The
  // flight ends, and a return records it.
  st = phone({ idb: new Map(), dbExists: false });
  let aborted = false;
  st.hooks.tx = (mode, ops) => (!aborted && ops.some((o) => o[0] === 'put') ? (aborted = true, 'abort') : undefined);
  L = await launched(st);
  assert.equal(L.checkin(), null);
  assert.equal(st.idb.has('reset'), false);
  L.show();
  await flush();
  assert.equal(L.checkins(), 2);
  assert.equal(L.checkin(), 'current');
  assert.equal(st.idb.get('reset'), M);
});

test('a database that fails to open records and retires nothing, and the flight ends for the next check-in', async () => {
  const st = phone({ idb: new Map([['reset', OTHER]]) });
  st.hooks.open = () => 'fail';
  const L = await launched(st);
  // The copy's read at show, again at the check-in, then the mark's.
  assert.equal(L.idbOpens, 3);
  assert.equal(L.checkin(), null);
  assert.deepEqual(effects(st), []);
  // The next check-in reads the other mark, and retires.
  st.hooks = {};
  L.show();
  await flush();
  assert.equal(L.checkins(), 2);
  assertRetired(st, L);
});

test('retiring waits for an update() still held, then unregisters', async () => {
  const st = phone({ idb: new Map([['reset', OTHER]]) });
  const updated = deferred();
  st.hooks.update = once(() => updated.promise);
  const L = await launched(st);
  assert.equal(L.checkins(), 1);
  assert.deepEqual(st.log, ['register', 'update', ...ERASE]);
  assert.deepEqual(effects(st), ERASE);
  updated.resolve();
  await flush();
  assertRetired(st, L);
});

test('a registration whose only worker is installing or waiting is policed, and retired, as an active one is', async () => {
  for (const slot of ['installing', 'waiting']) {
    // Another script at the shell's scope: unregistered before the shell
    // registers; the push worker in the same slot is kept.
    let st = phone({ regs: [] });
    st.regs = [registration(st, '/phone/app/', '/phone/app/old.js', slot), registration(st, '/phone/push/', '/phone/push/worker.js', slot)];
    st.registerSlot = slot;
    let L = await launched(st);
    assert.deepEqual(st.log.slice(0, 3), ['unregister ' + SHELL_SCOPE, 'register', 'update'], slot);
    assert.deepEqual(st.regs.map((r) => [r.scope, r[slot] && r[slot].scriptURL]),
      [[PUSH_SCOPE, ORIGIN + '/phone/push/worker.js'], [SHELL_SCOPE, ORIGIN + '/phone/app/worker.js']], slot);
    assert.equal(L.checkin(), 'current', slot);

    // The shell's own, in that slot alone: retiring unregisters it.
    st = phone({ regs: [], idb: new Map([['reset', OTHER]]) });
    st.regs = [registration(st, '/phone/app/', '/phone/app/worker.js', slot), registration(st, '/phone/push/', '/phone/push/worker.js')];
    L = await launched(st);
    assertRetired(st, L);

    // Registered by this launch into that slot alone: the same.
    st = phone({ regs: [], idb: new Map([['reset', OTHER]]), registerSlot: slot });
    st.regs = [registration(st, '/phone/push/', '/phone/push/worker.js')];
    L = await launched(st);
    assert.equal(st.log[0], 'register', slot);
    assertRetired(st, L);
  }
});

test('retiring deletes every shell cache and no other', async () => {
  const st = phone({ idb: new Map([['reset', OTHER]]), caches: new Set(['pneu-shell-v1', 'unrelated', 'pneu-shell-v2']) });
  const L = await launched(st);
  assertRetired(st, L, ['unrelated']);
  assert.deepEqual(effects(st), [...ERASE, 'unregister ' + SHELL_SCOPE, 'delete cache pneu-shell-v1', 'delete cache pneu-shell-v2', 'delete reset', 'replace /']);
});

// ---- the copy, in the whole script --------------------------------------------------

const SNAP = goodText();
const SNAP2 = goodText((d) => { d.rows[0].subject = 'Dinner Saturday?'; d.rows[0].unread = false; });
const rec = (text, proved) => ({ text, proved, sum: sha(text) });
// withCopy is a phone holding text as its copy, proved at proved, with
// the mark recorded and the server holding snap.
const withCopy = (text, proved, over = {}) => phone({ idb: new Map([['reset', M], ['copy', rec(text, proved)]]), clock: NOW, ...over });
const puts = (st) => st.log.filter((e) => e === 'put copy').length;

test('a first launch fetches the snapshot the check-in names, stores it under its hash, and draws it as text', async () => {
  const st = phone({ snap: SNAP, clock: NOW });
  const L = await launched(st);
  assert.deepEqual(L.fetches.map((f) => f.url), ['/phone/checkin', '/phone/snapshot']);
  assert.deepEqual(L.fetches[1].init, SNAPSHOT_INIT);
  assert.deepEqual(st.idb.get('copy'), rec(SNAP, NOW));
  assert.equal(L.copy(), 'proved');
  assert.equal(L.attrs.get('data-sync'), 'ok');
  assert.equal(L.text('launch'), '');
  assert.equal(L.shown('erase'), true);
  const d = (ts) => P.shortDate(ts, NOW);
  assert.deepEqual(L.rows(), [
    'sec now Now now',
    `row unread flagged | now | /t/personal/0000000000000a1b | Maya, me | 3 | ${d(1797000000)} | Dinner Friday? | Are we still on? | starred`,
    'sec today Today inbox',
    `row attach | today | /t/work/00000000000000ff | GitHub |  | ${d(1796900000)} | [pneu] build passed |  | attach`,
    `row | today | /t/work/0000000000000100 | A long thread | 600 | ${d(1796800000)} | Many | the newest | `,
    `row |  | /t/personal/0000000000000101 | Unsorted |  | ${d(1796700000)} | Before sorting |  | `,
  ]);
  // Later's count, every thread it holds, capped in the capsule; nothing
  // of the fold's authors (docs/inbox.md, 6).
  assert.equal(L.later(), '999+ | Later, 1,234+ threads | , threads 1,234+');
  assert.equal(L.byId.list.hasAttribute('data-sections'), true);
  assert.equal(L.byId.list.hasAttribute('data-empty'), false);
});

test('a stored copy is drawn before the first frame, unproved, and proved by a check-in whose hash is its own, with no fetch', async () => {
  const st = withCopy(SNAP, NOW - DAY, { snap: SNAP });
  const L = launch(st);
  // Unpainted until the store has answered: never the empty state first.
  assert.equal(L.attrs.has('data-loading'), true);
  await flush();
  assert.equal(L.attrs.has('data-loading'), false);
  assert.equal(L.checkins(), 0);
  assert.equal(L.copy(), 'stored');
  assert.equal(L.attrs.get('data-sync'), 'checking');
  assert.equal(L.text('launch'), 'Checking · saved copy from Dec 13');
  assert.equal(L.subjects().length, 4);
  L.frame();
  await flush();
  assert.equal(L.snapshots(), 0);
  assert.equal(L.copy(), 'proved');
  assert.equal(L.text('launch'), '');
  // Renewed: the same bytes, proved now.
  assert.deepEqual(st.idb.get('copy'), rec(SNAP, NOW));
});

test('a copy proved in the last five minutes says nothing while its check is out: the line a moment would take back is never said', async () => {
  const st = withCopy(SNAP, NOW - 60000, { snap: SNAP });
  const L = launch(st);
  await flush();
  assert.deepEqual([L.copy(), L.attrs.get('data-sync'), L.text('launch'), L.subjects().length], ['stored', 'checking', '', 4]);
  L.frame();
  await flush();
  assert.deepEqual([L.copy(), L.attrs.get('data-sync'), L.text('launch')], ['proved', 'ok', '']);
  // A check that names other rows has answered: these are said to be
  // saved at once, for as long as the server's take to come.
  const st2 = withCopy(SNAP, NOW - 60000, { snap: SNAP2 });
  const snap = holdFetch(st2, '/phone/snapshot');
  const L2 = launch(st2);
  await flush();
  assert.equal(L2.text('launch'), '');
  L2.frame();
  await flush();
  assert.deepEqual([L2.copy(), L2.attrs.get('data-sync'), L2.text('launch')], ['stored', 'checking', 'Checking · saved copy from 2:59 PM']);
  await snap.go();
  assert.deepEqual([L2.copy(), L2.attrs.get('data-sync'), L2.text('launch')], ['proved', 'ok', '']);
});

test('a copy is never shown as current without the check-in\'s hash: another hash fetches, and a fetch that fails leaves it saved, not current', async () => {
  // The hash moved (a tag changed): the new snapshot replaces the copy.
  let st = withCopy(SNAP, NOW - 3600000, { snap: SNAP2 });
  let L = await launched(st);
  assert.equal(L.snapshots(), 1);
  assert.equal(L.subjects()[0], 'Dinner Saturday?');
  assert.deepEqual(st.idb.get('copy'), rec(SNAP2, NOW));
  assert.equal(L.copy(), 'proved');

  // The fetch fails: the copy stays drawn, as saved, never proved.
  for (const [name, a] of Object.entries({
    'a 500': answer(500, 'text/plain', 'no'),
    'not pneu\'s': answer(200, 'application/json', SNAP2, { instance: null }),
    'a redirect': answer(0, null, '', { type: 'opaqueredirect' }),
    'refused': 'throw',
  })) {
    st = withCopy(SNAP, NOW - 3600000, { snap: SNAP2 });
    st.server = (s, url) => (url === '/phone/snapshot' ? a : defaultServer(s, url));
    L = await launched(st);
    assert.equal(L.copy(), 'stored', name);
    assert.equal(L.subjects()[0], 'Dinner Friday?', name);
    assert.deepEqual(st.idb.get('copy'), rec(SNAP, NOW - 3600000), name);
    assert.match(L.text('launch'), /^Saved copy from 2:00 PM · (couldn't check|no connection)$/, name);
  }

  // No hash at all (the server couldn't build it): the copy isn't proved.
  st = withCopy(SNAP, NOW - 3600000);
  L = await launched(st);
  assert.equal(L.snapshots(), 0);
  assert.equal(L.copy(), 'stored');
  assert.equal(L.text('launch'), "Saved copy from 2:00 PM · couldn't check");

  // No connection: the copy is drawn, saved, and says so.
  st = withCopy(SNAP, NOW - 3600000, { server: () => 'throw' });
  L = await launched(st);
  assert.equal(L.copy(), 'stored');
  assert.equal(L.attrs.get('data-sync'), 'offline');
  assert.equal(L.text('launch'), 'Saved copy from 2:00 PM · no connection');
});

test('a snapshot is validated whole before it is stored or drawn: one bad field and nothing of it is kept', async () => {
  const bad = {
    'a javascript: url': goodText((d) => { d.rows[1].url = 'javascript:alert(1)'; }),
    'an extra key': goodText((d) => { d.rows[3].x = 1; }),
    'a fold elsewhere': goodText((d) => { d.fold[0].href = 'https://elsewhere.example/'; }),
    'cut short': SNAP.slice(0, -1),
  };
  for (const [name, text] of Object.entries(bad)) {
    // Its hash is the check-in's: the bytes are what's wrong.
    let st = phone({ snap: text, clock: NOW });
    let L = await launched(st);
    assert.equal(L.snapshots(), 1, name);
    assert.equal(st.idb.has('copy'), false, name);
    assert.equal(puts(st), 0, name);
    assert.deepEqual(L.rows(), [], name);
    assert.equal(L.created.length, 0, name);
    assert.equal(L.copy(), null, name);
    // Over a copy: it stays as it was, saved, not current.
    st = withCopy(SNAP, NOW - 3600000, { snap: text });
    L = await launched(st);
    assert.deepEqual(st.idb.get('copy'), rec(SNAP, NOW - 3600000), name);
    assert.equal(L.copy(), 'stored', name);
    assert.equal(L.subjects()[0], 'Dinner Friday?', name);
  }
  // Bytes that aren't UTF-8 are no snapshot.
  const st = phone({ clock: NOW });
  const latin1 = Buffer.from(goodText((d) => { d.rows[0].subject = 'caf\u00e9'; }), 'latin1');
  st.server = (s, url) => (url === '/phone/snapshot' ? { ...snapshotAnswer(''), bytes: latin1 } : sessionAnswer(M, 1, createHash('sha256').update(latin1).digest('hex')));
  const L = await launched(st);
  assert.equal(L.snapshots(), 1);
  assert.equal(st.idb.has('copy'), false);
  assert.deepEqual(L.rows(), []);
});

test('hostile strings are drawn as text, and nothing is written as markup', async () => {
  const evil = '<img src=x onerror=alert(1)><script>alert(2)</script>&amp;';
  const text = goodText((d) => {
    for (const r of d.rows) { r.subject = evil; r.authors = evil; r.snip = evil; }
    d.fold[0].authors = evil;
  });
  const st = phone({ snap: text, clock: NOW });
  const L = await launched(st);
  assert.deepEqual(L.subjects(), [evil, evil, evil, evil]);
  // The fold's authors are validated and never drawn.
  assert.equal(L.later(), '999+ | Later, 1,234+ threads | , threads 1,234+');
  // Only elements the list is made of were created, and each row's
  // Actions button.
  assert.deepEqual([...new Set(L.created)].sort(), ['a', 'button', 'li', 'span', 'time']);
  // The fake records any use of innerHTML, outerHTML,
  // insertAdjacentHTML or document.write as an error, which afterEach
  // fails on: there were none.
  assert.deepEqual(L.errors, []);
});

test('the scripts never write markup: a page that sets innerHTML on a field fails the harness', async () => {
  const src = LIST_SRC.replace("add(a, el('span', 'authors', r.authors));", "var au = add(a, el('span', 'authors')); au.innerHTML = r.authors;");
  assert.notEqual(src, LIST_SRC);
  const st = phone({ snap: SNAP, clock: NOW });
  const L = await launched(st, { listSrc: src });
  L.expectErrors();
  assert.equal(L.errors.some((e) => /innerHTML/.test(e.message)), true);
});

test('a copy past its 7 days, dated ahead, or not its own sum is erased before it is drawn, and a storage failure is never an erase', async () => {
  for (const [name, r] of Object.entries({
    'past 7 days': rec(SNAP, NOW - 7 * DAY - 1),
    'ahead': rec(SNAP, NOW + 6 * 60000),
    'tampered, its sum kept': { ...rec(SNAP, NOW - 60000), text: SNAP.replace('Dinner', 'Lunch') },
    'tampered, its sum recomputed into another snapshot': rec(goodText((d) => { d.rows[0].url = 'javascript:x'; }), NOW - 60000),
    'not a record': { text: SNAP },
  })) {
    const st = phone({ idb: new Map([['reset', M], ['copy', r]]), clock: NOW });
    const L = launch(st);
    await flush();
    assert.deepEqual(effects(st), ERASE, name);
    assert.equal(st.idb.get('erase'), 1, name);
    assert.equal(L.created.length, 0, name);
    assert.equal(L.copy(), null, name);
  }
  // A read that fails erases nothing and draws nothing of the store: the
  // mark unread too, the page isn't current, and the server's snapshot is
  // drawn from memory, proved by its own answer and saved nowhere.
  const st = withCopy(SNAP, NOW - DAY, { snap: SNAP });
  st.hooks.tx = (mode) => (mode === 'readonly' ? 'fail' : undefined);
  const L = await launched(st);
  assert.equal(st.log.includes('delete copy'), false);
  assert.deepEqual(st.idb.get('copy'), rec(SNAP, NOW - DAY));
  assert.equal(L.copy(), 'proved');
  assert.equal(L.checkin(), null);
  assert.equal(L.snapshots(), 1);
  assert.equal(L.text('launch'), 'Loaded just now · not saved on this phone');
  assert.equal(L.shown('erase'), false);
});

test('an expired copy another window replaced before the erase is not erased', async () => {
  const st = phone({ idb: new Map([['reset', M], ['copy', rec(SNAP, NOW - 8 * DAY)]]), clock: NOW });
  st.hooks.tx = once((mode) => {
    if (mode === 'readonly') st.idb.set('copy', rec(SNAP2, NOW - 60000));
  });
  const L = launch(st);
  await flush();
  assert.equal(st.log.includes('delete copy'), false);
  assert.deepEqual(st.idb.get('copy'), rec(SNAP2, NOW - 60000));
  assert.equal(L.subjects()[0], 'Dinner Saturday?');
});

test('a mark is recorded only under the erase generation the refresh read, and a snapshot never stored across an erase', async () => {
  // Another window erases while the check-in is out.
  let st = phone({ idb: new Map(), dbExists: false, snap: SNAP, clock: NOW });
  let held = deferred();
  let first = true;
  st.server = (s, url) => {
    if (!first) return defaultServer(s, url);
    first = false;
    return held.promise.then(() => defaultServer(s, url));
  };
  let L = await launched(st);
  st.idb.set('erase', 7);
  held.resolve();
  await flush();
  assert.equal(st.idb.has('reset'), false);
  assert.equal(puts(st), 0);
  assert.equal(L.checkin(), null);
  assert.equal(L.snapshots(), 0);
  assert.equal(L.text('launch'), 'Nothing is saved on this phone yet.');
  // The next return records it, under the generation it reads.
  L.show();
  await flush();
  assert.equal(st.idb.get('reset'), M);
  assert.deepEqual(st.idb.get('copy'), rec(SNAP, NOW));

  // Erase on this page while the snapshot is out: the late snapshot is
  // neither stored nor drawn, and nothing checks in again.
  st = withCopy(SNAP, NOW - 3600000, { snap: SNAP2 });
  held = deferred();
  st.server = (s, url) => (url === '/phone/snapshot' ? held.promise.then(() => defaultServer(s, url)) : defaultServer(s, url));
  L = await launched(st);
  assert.equal(L.shown('erase'), true);
  L.click('erase');
  assert.equal(L.shown('ask'), true);
  assert.equal(L.shown('erase'), false);
  L.click('erase-no');
  assert.equal(L.shown('ask'), false);
  assert.equal(L.shown('erase'), true);
  await flush();
  assert.equal(st.idb.has('copy'), true);
  L.click('erase');
  L.click('erase-yes');
  // The rows stay until the erase is done, and the line says it is under way.
  assert.equal(L.text('launch'), "Erasing this phone's copy…");
  assert.equal(L.shown('erase'), false);
  await flush();
  assert.deepEqual(L.rows(), []);
  held.resolve();
  await flush();
  assert.equal(st.idb.has('copy'), false);
  assert.equal(puts(st), 0);
  assert.deepEqual(L.rows(), []);
  assert.equal(L.text('launch'), 'Nothing is saved on this phone.');
  assert.equal(L.shown('erase'), false);
  // It still checks in on a return, so a reset reaches it; it fetches and
  // stores nothing, and says what the check-in found.
  L.show();
  await flush();
  assert.equal(L.checkins(), 2);
  assert.equal(L.snapshots(), 1);
  assert.equal(puts(st), 0);
  assert.equal(L.checkin(), 'current');
  assert.equal(L.sync(), 'ok');
  assert.equal(L.text('launch'), 'Nothing is saved on this phone.');
});

test('a copy another window stored after this refresh read the store is not overwritten by this one\'s fetch', async () => {
  const st = withCopy(SNAP, NOW - 3600000, { snap: SNAP2 });
  const held = deferred();
  st.server = (s, url) => (url === '/phone/snapshot' ? held.promise.then(() => defaultServer(s, url)) : defaultServer(s, url));
  const L = await launched(st);
  const third = goodText((d) => { d.rows[0].subject = 'Dinner Sunday?'; });
  st.idb.set('copy', rec(third, NOW + 1000));
  held.resolve();
  await flush();
  assert.equal(puts(st), 0);
  assert.deepEqual(st.idb.get('copy'), rec(third, NOW + 1000));
  assert.equal(L.subjects()[0], 'Dinner Sunday?');
  assert.equal(L.copy(), 'stored');
});

test('a partial snapshot is drawn for this load only, never stored, and names the accounts it lacks', async () => {
  const partial = goodText((d) => { d.failed = ['work']; d.rows = d.rows.filter((r) => r.account !== 'work'); });
  let st = phone({ snap: partial, clock: NOW });
  let L = await launched(st);
  assert.equal(st.idb.has('copy'), false);
  assert.equal(puts(st), 0);
  assert.equal(L.subjects().length, 2);
  assert.equal(L.copy(), null);
  assert.equal(L.text('launch'), 'Not saved on this phone');
  assert.equal(L.text('note'), "Couldn't read work.");
  assert.equal(L.shown('note'), true);
  assert.equal(L.shown('erase'), false);
  // Over a stored copy: the copy stays drawn, as saved.
  st = withCopy(SNAP, NOW - 3600000, { snap: partial });
  L = await launched(st);
  assert.deepEqual(st.idb.get('copy'), rec(SNAP, NOW - 3600000));
  assert.equal(L.subjects().length, 4);
  assert.equal(L.copy(), 'stored');
  assert.equal(L.text('note'), "Couldn't read work.");
});

test('a store that refuses the write draws the fetched snapshot from memory, current and not saved', async () => {
  const st = phone({ snap: SNAP, clock: NOW });
  st.hooks.tx = (mode, ops) => (ops.some((o) => o[0] === 'put' && o[1] === 'copy') ? 'fail' : undefined);
  const L = await launched(st);
  assert.equal(st.idb.has('copy'), false);
  assert.equal(L.subjects().length, 4);
  assert.equal(L.copy(), 'proved');
  assert.equal(L.text('launch'), 'Loaded just now · not saved on this phone');
  assert.equal(L.shown('erase'), false);
  // The next return, with the same hash, keeps what memory holds without
  // a second fetch.
  st.hooks = {};
  L.show();
  await flush();
  assert.equal(L.snapshots(), 1);
  assert.deepEqual(st.idb.get('copy'), rec(SNAP, NOW));
  assert.equal(L.copy(), 'proved');
});

test('new rows wait for a finger to lift, and keep the scroll position', async () => {
  const st = withCopy(SNAP, NOW - 3600000, { snap: SNAP2 });
  const L = launch(st);
  await flush();
  L.win.scrollY = 300;
  L.touch('touchstart', 1);
  L.frame();
  await flush();
  assert.equal(L.snapshots(), 1);
  assert.equal(L.subjects()[0], 'Dinner Friday?');
  assert.deepEqual(st.idb.get('copy'), rec(SNAP2, NOW));
  L.touch('touchend', 0);
  await advance(st, 100);
  assert.equal(L.subjects()[0], 'Dinner Saturday?');
  assert.equal(L.copy(), 'proved');
  assert.equal(L.win.scrollY, 300);
});

test('the small title shows only for what the page can scroll, never for a bounce past its end', async () => {
  const st = withCopy(SNAP, NOW - 3600000, { snap: SNAP });
  const L = await launched(st);
  const scrolled = () => L.attrs.has('data-scrolled');
  L.scroll(30);
  assert.equal(scrolled(), false);
  L.scroll(60);
  assert.equal(scrolled(), true);
  L.scroll(3000 - 844 + 80); // a bounce past the end of a long list
  assert.equal(scrolled(), true);
  L.scroll(0);
  L.click('erase');
  L.click('erase-yes');
  await flush();
  assert.deepEqual(L.rows(), []);
  L.scroll(90); // the bounce of a list no longer than the screen
  assert.equal(scrolled(), false);
  L.scroll(-90);
  assert.equal(scrolled(), false);
});

test('the dates follow the phone\'s clock on each return', async () => {
  const st = withCopy(SNAP, NOW - 3600000, { snap: SNAP });
  const L = await launched(st);
  const first = L.byId.rows.all((e) => e.tagName === 'TIME').map((e) => e.textContent);
  st.clock = NOW + 400 * DAY;
  st.idb.set('copy', rec(SNAP, st.clock));
  L.show();
  await flush();
  const later = L.byId.rows.all((e) => e.tagName === 'TIME').map((e) => e.textContent);
  assert.notDeepEqual(first, later);
  assert.deepEqual(later, [1797000000, 1796900000, 1796800000, 1796700000].map((ts) => P.shortDate(ts, st.clock)));
});

// ---- the harness's own rules ------------------------------------------------------

test('the fake store keeps IndexedDB\'s rules: clones, overlapping reads, the active time, one request failing alone', async () => {
  const st = phone();
  const errors = [];
  const misuse = (ok, what, E = TypeError) => { if (!ok) { const e = new E(what); errors.push(e); throw e; } };
  const db = database(st, { errors }, misuse, (f) => f);
  // Two readonly transactions run side by side: the second's request
  // succeeds while the first's commit is held.
  const held = deferred();
  st.hooks.tx = once(() => held.promise);
  const a = db.transaction('meta', 'readonly');
  const ga = a.objectStore('meta').get('reset');
  const b = db.transaction('meta', 'readonly');
  const gb = b.objectStore('meta').get('reset');
  let bDone = false;
  b.oncomplete = () => { bDone = true; };
  await flush();
  assert.equal(bDone, true);
  assert.equal(gb.result, M);
  // A readwrite one waits for the held reader.
  const w = db.transaction('meta', 'readwrite');
  const obj = { n: 1 };
  w.objectStore('meta').put(obj, 'copy');
  obj.n = 2;
  let wDone = false;
  w.oncomplete = () => { wDone = true; };
  await flush();
  assert.equal(wDone, false);
  held.resolve();
  await flush();
  assert.equal(wDone, true);
  assert.equal(ga.result, M);
  // What was put is a clone taken at the put, and what is read another.
  assert.deepEqual(st.idb.get('copy'), { n: 1 });
  const r = db.transaction('meta', 'readonly');
  const g = r.objectStore('meta').get('copy');
  await flush();
  assert.deepEqual(g.result, { n: 1 });
  assert.notEqual(g.result, st.idb.get('copy'));
  // A request after the active time throws.
  assert.throws(() => r.objectStore('meta').get('copy'));
  assert.equal(errors.length, 1);
  // One request fails alone: the transaction aborts with its error, and
  // nothing of it lands.
  st.hooks.request = (op, key) => (key === 'erase' ? 'fail' : undefined);
  const f = db.transaction('meta', 'readwrite');
  const s = f.objectStore('meta');
  s.put('x', 'reset');
  const e = s.get('erase');
  let failed = null;
  f.onabort = () => { failed = f.error; };
  await flush();
  assert.equal(failed && failed.name, 'UnknownError');
  assert.equal(e.error && e.error.name, 'UnknownError');
  assert.equal(st.idb.get('reset'), M);
  // abort() ends a transaction before its commit, and throws after.
  st.hooks = {};
  const x = db.transaction('meta', 'readwrite');
  x.objectStore('meta').put('y', 'reset');
  x.abort();
  await flush();
  assert.equal(st.idb.get('reset'), M);
  assert.throws(() => x.abort(), /ended/);
});

test('timers fire in the order of their delay on the phone\'s clock, and a Date made bare reads it', async () => {
  const st = phone({ standalone: false });
  const L = launch(st);
  assert.deepEqual(L.fetches, []);
  const seen = [];
  L.setTimeout(() => seen.push(['b', L.Date.now(), new L.Date().getTime()]), 2000);
  L.setTimeout(() => seen.push(['a', L.Date.now(), new L.Date().getTime()]), 1000);
  const gone = L.setTimeout(() => seen.push(['c']), 1500);
  L.clearTimeout(gone);
  await advance(st, 1999);
  assert.deepEqual(seen, [['a', NOW + 1000, NOW + 1000]]);
  await advance(st, 1);
  assert.deepEqual(seen, [['a', NOW + 1000, NOW + 1000], ['b', NOW + 2000, NOW + 2000]]);
  assert.equal(new L.Date(5).getTime(), 5);
});

// ---- the 7 days, without the store -----------------------------------------------

test('rows past their 7 days leave the screen on a return whatever the store does, and the erase is tried again', async () => {
  for (const [name, move] of Object.entries({
    'eight days on': (st) => { st.clock = NOW + 8 * DAY; },
    'the clock a year back': (st) => { st.clock = NOW - 365 * DAY; },
  })) {
    for (const [how, fail] of Object.entries({
      'the read fails': (mode) => (mode === 'readonly' ? 'fail' : undefined),
      'the erase aborts': (mode, ops) => (ops.some((o) => o[0] === 'delete' && o[1] === 'copy') ? 'abort' : undefined),
    })) {
      const what = name + ', ' + how;
      const st = withCopy(SNAP, NOW, { snap: SNAP });
      const L = await launched(st);
      assert.equal(L.copy(), 'proved', what);
      move(st);
      st.server = () => 'throw';
      st.hooks.tx = fail;
      L.show();
      await flush();
      assert.deepEqual(L.rows(), [], what);
      assert.equal(L.copy(), null, what);
      assert.equal(L.shown('erase'), false, what);
      assert.equal(L.text('launch'), 'Nothing is saved on this phone, and there is no connection.', what);
      assert.equal(st.idb.has('copy'), true, what);
      // The store answers again: the next return erases it.
      st.hooks = {};
      L.show();
      await flush();
      assert.equal(st.idb.has('copy'), false, what);
      assert.deepEqual(effects(st).filter((e) => ERASE.includes(e)), ERASE, what);
    }
  }
});

test('rows held only in memory leave after their 7 days too', async () => {
  const st = phone({ snap: SNAP });
  st.hooks.tx = (mode, ops) => (ops.some((o) => o[0] === 'put' && o[1] === 'copy') ? 'fail' : undefined);
  const L = await launched(st);
  assert.equal(L.copy(), 'proved');
  assert.equal(L.subjects().length, 4);
  st.clock = NOW + 7 * DAY + 1;
  st.server = () => 'throw';
  L.show();
  await flush();
  assert.deepEqual(L.rows(), []);
  assert.equal(L.copy(), null);
});

test('a replacement past its 7 days when the finger lifts is dropped, and so are the rows under it', async () => {
  const st = withCopy(SNAP, NOW - 3600000, { snap: SNAP2 });
  const L = launch(st);
  await flush();
  L.touch('touchstart', 1);
  L.frame();
  await flush();
  assert.deepEqual(st.idb.get('copy'), rec(SNAP2, NOW));
  assert.equal(L.subjects()[0], 'Dinner Friday?');
  st.clock = NOW + 8 * DAY;
  L.touch('touchend', 0);
  await advance(st, 100);
  assert.deepEqual(L.rows(), []);
  assert.equal(L.copy(), null);
});

// ---- everything drawn under its generation ------------------------------------

const PARTIAL = goodText((d) => { d.failed = ['work']; d.rows = d.rows.filter((r) => r.account !== 'work'); });

// another launches a second document on st, which stores and draws snap
// and then erases it: the generation moves.
async function eraseElsewhere(st, snap) {
  const keep = st.server;
  st.server = (s, url) => (url === '/phone/checkin' ? sessionAnswer(s.mark, 1, sha(snap)) : url === '/phone/snapshot' ? snapshotAnswer(snap) : defaultServer(s, url));
  const B = await launched(st);
  assert.equal(B.copy(), 'proved');
  B.click('erase');
  B.click('erase-yes');
  await flush();
  assert.equal(B.text('launch'), 'Nothing is saved on this phone.');
  st.server = keep;
  return B;
}

test('a partial snapshot that lands after another document\'s erase is not drawn', async () => {
  const st = phone({ snap: PARTIAL });
  const held = deferred();
  let n = 0;
  st.server = (s, url) => (url === '/phone/snapshot' && n++ === 0 ? held.promise.then(() => snapshotAnswer(PARTIAL)) : defaultServer(s, url));
  const A = await launched(st);
  assert.equal(A.snapshots(), 1);
  await eraseElsewhere(st, SNAP);
  assert.equal(st.idb.get('erase'), 1);
  held.resolve();
  await flush();
  assert.deepEqual(A.rows(), []);
  assert.equal(A.copy(), null);
  assert.equal(A.text('note'), '');
});

test('a snapshot whose write aborts after another document\'s erase is not drawn from memory', async () => {
  const st = phone({ snap: SNAP2 });
  const held = deferred();
  let n = 0;
  st.server = (s, url) => (url === '/phone/snapshot' && n++ === 0 ? held.promise.then(() => snapshotAnswer(SNAP2)) : defaultServer(s, url));
  const A = await launched(st);
  await eraseElsewhere(st, SNAP);
  st.hooks.tx = (mode, ops) => (mode === 'readwrite' && ops.some((o) => o[0] === 'get' && o[1] === 'copy') ? 'abort' : undefined);
  held.resolve();
  await flush();
  assert.deepEqual(A.rows(), []);
  assert.equal(A.copy(), null);
  assert.equal(st.idb.has('copy'), false);
  // With the store answering nothing at all, a fetched snapshot is drawn
  // from memory: the store can't say the generation moved.
  const st2 = phone({ snap: SNAP2 });
  st2.hooks.open = () => 'fail';
  const C = await launched(st2);
  assert.equal(C.copy(), 'proved');
  assert.equal(C.subjects()[0], 'Dinner Saturday?');
  assert.equal(C.text('launch'), 'Loaded just now · not saved on this phone');
});

test('a replacement waiting under a finger is dropped when another document erased before it lifts', async () => {
  const st = withCopy(SNAP, NOW - 3600000, { snap: SNAP2 });
  const A = launch(st);
  await flush();
  A.touch('touchstart', 1);
  A.frame();
  await flush();
  assert.deepEqual(st.idb.get('copy'), rec(SNAP2, NOW));
  assert.equal(A.subjects()[0], 'Dinner Friday?');
  await eraseElsewhere(st, SNAP2);
  A.touch('touchend', 0);
  await advance(st, 100);
  assert.deepEqual(A.rows(), []);
  assert.equal(A.copy(), null);
});

test('a return that finds the generation moved drops what waits under the finger', async () => {
  const st = withCopy(SNAP, NOW - 3600000, { snap: SNAP2 });
  const A = launch(st);
  await flush();
  A.touch('touchstart', 1);
  A.frame();
  await flush();
  await eraseElsewhere(st, SNAP2);
  st.server = () => 'throw';
  A.show();
  await flush();
  assert.deepEqual(A.rows(), []);
  A.touch('touchend', 0);
  await advance(st, 100);
  assert.deepEqual(A.rows(), []);
  assert.equal(A.copy(), null);
});

test('rows held in memory leave when a return finds another document erased', async () => {
  const st = phone({ snap: SNAP2 });
  st.hooks.tx = (mode, ops) => (ops.some((o) => o[0] === 'put' && o[1] === 'copy') ? 'fail' : undefined);
  const A = await launched(st);
  assert.equal(A.text('launch'), 'Loaded just now · not saved on this phone');
  st.hooks = {};
  await eraseElsewhere(st, SNAP);
  st.server = () => 'throw';
  A.show();
  await flush();
  assert.deepEqual(A.rows(), []);
  assert.equal(A.copy(), null);
});

// ---- nothing waits for ever ---------------------------------------------------

test('a store that never answers is given up after its bound, and the first check-in goes out then', async () => {
  const st = withCopy(SNAP, NOW - DAY, { snap: SNAP });
  st.hooks.request = once(() => never());
  const L = launch(st);
  await flush();
  assert.equal(L.attrs.has('data-loading'), true);
  L.frame();
  await flush();
  assert.equal(L.checkins(), 0);
  // The second's reveal shows the list, and recovers nothing.
  await advance(st, 1000);
  assert.equal(L.attrs.has('data-loading'), false);
  assert.equal(L.checkins(), 0);
  await advance(st, STORE_MS - 1000);
  assert.equal(st.log.includes('abort readonly'), true);
  assert.equal(L.checkins(), 1);
  assert.equal(L.copy(), 'proved');
});

test('a check-in that never answers is aborted after its bound, and the next return checks in', async () => {
  const st = withCopy(SNAP, NOW - DAY, { snap: SNAP });
  let n = 0;
  st.server = (s, url) => (url === '/phone/checkin' && n++ === 0 ? never() : defaultServer(s, url));
  const L = await launched(st);
  assert.equal(L.sync(), 'checking');
  L.show();
  await flush();
  assert.equal(L.checkins(), 1);
  await advance(st, FETCH_MS);
  assert.equal(L.signals[0].aborted, true);
  assert.equal(L.checkins(), 2);
  assert.equal(L.copy(), 'proved');
});

test('a snapshot whose body stops after its headers is aborted after its bound, and says no connection', async () => {
  const st = withCopy(SNAP, NOW - 3600000, { snap: SNAP2 });
  st.hooks.body = (url) => (url === '/phone/snapshot' ? never() : undefined);
  const L = await launched(st);
  assert.equal(L.sync(), 'checking');
  await advance(st, FETCH_MS);
  assert.equal(L.sync(), 'offline');
  assert.equal(L.copy(), 'stored');
  assert.equal(L.text('launch'), 'Saved copy from 2:00 PM · no connection');
  st.hooks = {};
  L.show();
  await flush();
  assert.equal(L.checkins(), 2);
  assert.equal(L.copy(), 'proved');
});

test('a digest that never ends is given up after its bound', async () => {
  const st = phone({ snap: SNAP });
  st.hooks.digest = () => never();
  const L = await launched(st);
  assert.equal(L.sync(), 'checking');
  await advance(st, STORE_MS);
  assert.equal(L.sync(), 'failed');
  assert.equal(st.idb.has('copy'), false);
  assert.equal(L.text('launch'), "Nothing is saved on this phone yet · couldn't check");
  st.hooks = {};
  L.show();
  await flush();
  assert.equal(L.copy(), 'proved');
});

test('a write held past its bound is aborted, and its late end changes nothing', async () => {
  const st = phone({ idb: new Map(), dbExists: false, snap: SNAP });
  const held = deferred();
  st.hooks.request = (op, key) => (op === 'put' && key === 'reset' ? held.promise : undefined);
  const L = await launched(st);
  await advance(st, STORE_MS);
  assert.equal(st.log.includes('abort readwrite'), true);
  assert.equal(L.checkin(), null);
  assert.equal(L.sync(), 'ok');
  assert.equal(L.copy(), 'proved');
  assert.equal(L.text('launch'), 'Loaded just now · not saved on this phone');
  held.resolve();
  await flush();
  assert.equal(st.idb.has('reset'), false);
  assert.equal(L.checkin(), null);
});

// ---- Erase against a refresh in flight -------------------------------------------

test('Erase aborts the refresh\'s write still open before its own transaction, and runs once', async () => {
  const st = withCopy(SNAP, NOW - 3600000, { snap: SNAP2 });
  const held = deferred();
  st.hooks.request = (op, key, mode) => (mode === 'readwrite' && op === 'put' && key === 'copy' ? held.promise : undefined);
  const L = await launched(st);
  assert.equal(L.snapshots(), 1);
  L.click('erase');
  L.click('erase-yes');
  L.click('erase-yes');
  await flush();
  held.resolve();
  await flush();
  assert.deepEqual(effects(st), ERASE);
  assert.ok(st.log.indexOf('abort readwrite') < st.log.indexOf('delete copy'));
  assert.equal(st.idb.has('copy'), false);
  assert.equal(st.idb.get('erase'), 1);
  assert.deepEqual(L.rows(), []);
  assert.equal(L.text('launch'), 'Nothing is saved on this phone.');
});

test('a write already committing when Erase comes lands first, and the erase takes it away', async () => {
  const st = withCopy(SNAP, NOW - 3600000, { snap: SNAP2 });
  const held = deferred();
  st.hooks.tx = (mode, ops) => (ops.some((o) => o[0] === 'put' && o[1] === 'copy') ? held.promise : undefined);
  const L = await launched(st);
  L.click('erase');
  L.click('erase-yes');
  await flush();
  held.resolve();
  await flush();
  assert.deepEqual(effects(st), ['put copy', ...ERASE]);
  assert.equal(st.idb.has('copy'), false);
  assert.deepEqual(L.rows(), []);
});

test('a check-in answered after Erase still retires, or says what it found, and fetches no snapshot', async () => {
  for (const [name, a] of Object.entries({
    'another mark': sessionAnswer('a1b2c3d4e5f60718.4', 1, sha(SNAP2)),
    'no session': answer(200, 'application/json', '{"version":1,"session":false}'),
    'current': sessionAnswer(M, 1, sha(SNAP2)),
  })) {
    const st = withCopy(SNAP, NOW - 3600000, { snap: SNAP2 });
    const held = deferred();
    let n = 0;
    st.server = (s, url) => (url === '/phone/checkin' && n++ === 0 ? held.promise.then(() => a) : defaultServer(s, url));
    const L = await launched(st);
    L.click('erase');
    L.click('erase-yes');
    await flush();
    assert.equal(st.idb.get('erase'), 1, name);
    held.resolve();
    await flush();
    assert.equal(L.snapshots(), 0, name);
    assert.equal(puts(st), 0, name);
    if (name === 'current') {
      assert.equal(L.checkin(), 'current', name);
      assert.equal(L.sync(), 'ok', name);
      assert.equal(st.idb.get('reset'), M, name);
      assert.deepEqual(L.moves, [], name);
    } else {
      assertRetired(st, L);
    }
  }
});

test('a rollback found after Erase retires: the worker script is asked, nothing else', async () => {
  const st = withCopy(SNAP, NOW - 3600000);
  const held = deferred();
  st.server = (s, url) => (url === '/phone/checkin' ? held.promise.then(() => answer(404, 'text/plain', 'no')) : answer(404, 'text/plain', 'no'));
  const L = await launched(st);
  L.click('erase');
  L.click('erase-yes');
  await flush();
  held.resolve();
  await flush();
  assert.deepEqual(L.fetches.map((f) => f.url), ['/phone/checkin', '/phone/app/worker.js']);
  assertRetired(st, L);
});

// ---- one storage-failure path ------------------------------------------------------

test('whichever of the copy read, the mark read and the mark write fails, the page isn\'t current and draws the snapshot from memory', async () => {
  const cases = {
    'the mark\'s write aborts after its request succeeded': (st) => {
      st.idb = new Map();
      st.hooks.tx = (mode, ops) => (ops.some((o) => o[0] === 'put' && o[1] === 'reset') ? 'abort' : undefined);
    },
    'the mark\'s read fails, the copy\'s read doesn\'t': (st) => {
      st.hooks.request = (op, key, mode) => (op === 'get' && key === 'reset' && mode === 'readonly' ? 'fail' : undefined);
    },
    'the copy\'s read fails, the mark is absent': (st) => {
      st.idb = new Map();
      st.hooks.request = (op, key, mode) => (op === 'get' && key === 'copy' && mode === 'readonly' ? 'fail' : undefined);
    },
    'the database never opens': (st) => { st.hooks.open = () => 'fail'; },
  };
  for (const [name, setup] of Object.entries(cases)) {
    const st = phone({ snap: SNAP });
    setup(st);
    const L = await launched(st);
    assert.equal(L.checkin(), null, name);
    assert.equal(L.snapshots(), 1, name);
    assert.equal(L.subjects().length, 4, name);
    assert.equal(L.copy(), 'proved', name);
    assert.equal(L.sync(), 'ok', name);
    assert.equal(L.text('launch'), 'Loaded just now · not saved on this phone', name);
    assert.equal(st.idb.has('copy'), false, name);
  }
});

// ---- drawn whole or not at all -------------------------------------------------------

test('rows that won\'t build are their own failure: nothing stored, nothing changed on the screen, nothing proved', async () => {
  let st = phone({ snap: SNAP });
  st.hooks.create = (tag) => { if (tag === 'time') throw new Error('no'); };
  let L = await launched(st);
  assert.equal(st.idb.has('copy'), false);
  assert.deepEqual(L.rows(), []);
  assert.equal(L.copy(), null);
  assert.equal(L.sync(), 'failed');
  assert.equal(L.text('launch'), "Nothing is saved on this phone yet · couldn't check");

  st = withCopy(SNAP, NOW - 3600000, { snap: SNAP2 });
  L = launch(st);
  await flush();
  st.hooks.create = (tag) => { if (tag === 'time') throw new Error('no'); };
  L.frame();
  await flush();
  assert.equal(L.subjects()[0], 'Dinner Friday?');
  assert.equal(L.copy(), 'stored');
  assert.equal(L.sync(), 'failed');
  assert.deepEqual(st.idb.get('copy'), rec(SNAP, NOW - 3600000));
});

test('a ts a Date can\'t hold refuses the snapshot whole', async () => {
  const bad = goodText((d) => { d.rows[1].ts = 8640000000001; });
  const st = phone({ snap: bad });
  const L = await launched(st);
  assert.equal(L.snapshots(), 1);
  assert.equal(st.idb.has('copy'), false);
  assert.deepEqual(L.rows(), []);
  assert.equal(L.sync(), 'failed');
});

// ---- what another document wrote ---------------------------------------------

test('expiry never erases a copy another document renewed meanwhile, the same bytes included', async () => {
  const st = phone({ idb: new Map([['reset', M], ['copy', rec(SNAP, NOW - 7 * DAY + 1000)]]), snap: SNAP });
  const checkin = deferred();
  let n = 0;
  st.server = (s, url) => (url === '/phone/checkin' && n++ === 0 ? checkin.promise.then(() => defaultServer(s, url)) : defaultServer(s, url));
  // B shows the copy, its check-in out.
  const B = await launched(st);
  assert.equal(B.copy(), 'stored');
  // A reads the copy, and its read is held until the copy is past its days.
  const read = deferred();
  st.hooks.tx = once((mode) => (mode === 'readonly' ? read.promise : undefined));
  const A = launch(st);
  await flush();
  st.clock += 2000;
  checkin.resolve();
  await flush();
  read.resolve();
  await flush();
  // B renewed it first: A finds it fresh, and erases nothing.
  assert.equal(B.copy(), 'proved');
  assert.deepEqual(st.idb.get('copy'), rec(SNAP, NOW + 2000));
  assert.equal(st.log.includes('delete copy'), false);
  assert.equal(A.subjects().length, 4);
  assert.equal(A.copy(), 'stored');
});

test('which write landed last decides, never the phone\'s clock: a copy proved a minute ahead is replaced', async () => {
  const st = withCopy(SNAP, NOW + 60000, { snap: SNAP2 });
  const L = await launched(st);
  assert.deepEqual(st.idb.get('copy'), rec(SNAP2, NOW));
  assert.equal(L.subjects()[0], 'Dinner Saturday?');
  assert.equal(L.copy(), 'proved');
});

test('a copy another document stored in the same millisecond is not overwritten by an older fetch', async () => {
  const SNAP3 = goodText((d) => { d.rows[0].subject = 'Dinner Sunday?'; });
  const st = withCopy(SNAP, NOW - 3600000, { snap: SNAP2 });
  const held = deferred();
  let n = 0;
  st.server = (s, url) => (url === '/phone/snapshot' && n++ === 0 ? held.promise.then(() => snapshotAnswer(SNAP2)) : defaultServer(s, url));
  const A = await launched(st);
  st.snap = SNAP3;
  const B = await launched(st);
  assert.deepEqual(st.idb.get('copy'), rec(SNAP3, NOW));
  held.resolve();
  await flush();
  assert.equal(puts(st), 1);
  assert.deepEqual(st.idb.get('copy'), rec(SNAP3, NOW));
  assert.equal(A.subjects()[0], 'Dinner Sunday?');
  assert.equal(A.copy(), 'stored');
  assert.equal(B.copy(), 'proved');
});

test('a copy another document stored that is the one just fetched is drawn proved', async () => {
  const st = withCopy(SNAP, NOW - 3600000, { snap: SNAP2 });
  const held = deferred();
  let n = 0;
  st.server = (s, url) => (url === '/phone/snapshot' && n++ === 0 ? held.promise.then(() => snapshotAnswer(SNAP2)) : defaultServer(s, url));
  const A = await launched(st);
  await launched(st);
  held.resolve();
  await flush();
  assert.equal(puts(st), 1);
  assert.equal(A.subjects()[0], 'Dinner Saturday?');
  assert.equal(A.copy(), 'proved');
});

// ---- writes against another document -------------------------------------------------------------

test('a renewal never writes over a copy another document stored after this one read it', async () => {
  const st = withCopy(SNAP, NOW - 3600000, { snap: SNAP });
  const held = deferred();
  let n = 0;
  st.server = (s, url) => (url === '/phone/checkin' && n++ === 0 ? held.promise.then(() => sessionAnswer(M, 1, sha(SNAP))) : defaultServer(s, url));
  const A = await launched(st);
  st.snap = SNAP2;
  await launched(st);
  assert.deepEqual(st.idb.get('copy'), rec(SNAP2, NOW));
  held.resolve();
  await flush();
  assert.deepEqual(st.idb.get('copy'), rec(SNAP2, NOW));
  assert.equal(A.subjects()[0], 'Dinner Saturday?');
  assert.equal(A.copy(), 'stored');
});

test('neither a renewal nor a copy is written after another document\'s erase', async () => {
  // The renewal: the check-in answers after the erase.
  let st = withCopy(SNAP, NOW - 3600000, { snap: SNAP });
  let held = deferred();
  let n = 0;
  st.server = (s, url) => (url === '/phone/checkin' && n++ === 0 ? held.promise.then(() => defaultServer(s, url)) : defaultServer(s, url));
  let A = await launched(st);
  await eraseElsewhere(st, SNAP);
  held.resolve();
  await flush();
  assert.equal(st.idb.has('copy'), false);
  assert.deepEqual(A.rows(), []);
  assert.equal(A.copy(), null);
  // The copy: the snapshot answers after it.
  st = withCopy(SNAP, NOW - 3600000, { snap: SNAP2 });
  held = deferred();
  n = 0;
  st.server = (s, url) => (url === '/phone/snapshot' && n++ === 0 ? held.promise.then(() => snapshotAnswer(SNAP2)) : defaultServer(s, url));
  A = await launched(st);
  await eraseElsewhere(st, SNAP);
  const before = puts(st);
  held.resolve();
  await flush();
  assert.equal(puts(st), before);
  assert.equal(st.idb.has('copy'), false);
  assert.deepEqual(A.rows(), []);
});

// ---- refreshes, returns and fingers -------------------------------------------------------------------

test('no second refresh starts while the snapshot is out', async () => {
  const st = withCopy(SNAP, NOW - 3600000, { snap: SNAP2 });
  const held = deferred();
  let n = 0;
  st.server = (s, url) => (url === '/phone/snapshot' && n++ === 0 ? held.promise.then(() => snapshotAnswer(SNAP2)) : defaultServer(s, url));
  const L = await launched(st);
  L.show();
  L.pageshow(true);
  await flush();
  assert.equal(L.checkins(), 1);
  held.resolve();
  await flush();
  assert.equal(L.checkins(), 2);
  assert.equal(L.snapshots(), 1);
});

test('a return that finds the store empty takes the stored rows away', async () => {
  const st = withCopy(SNAP, NOW - 3600000, { snap: SNAP });
  const L = await launched(st);
  assert.equal(L.subjects().length, 4);
  st.idb.delete('copy');
  st.server = () => 'throw';
  L.show();
  await flush();
  assert.deepEqual(L.rows(), []);
  assert.equal(L.copy(), null);
});

test('old rows are not proved while their replacement waits under a finger, nor after the hash moved', async () => {
  const st = withCopy(SNAP, NOW - 3600000, { snap: SNAP });
  const L = await launched(st);
  assert.equal(L.copy(), 'proved');
  st.snap = SNAP2;
  L.touch('touchstart', 1);
  L.show();
  await flush();
  assert.deepEqual(st.idb.get('copy'), rec(SNAP2, NOW));
  assert.equal(L.subjects()[0], 'Dinner Friday?');
  assert.equal(L.copy(), 'stored');
  assert.equal(L.text('launch'), 'Saved copy from 3:00 PM');
  L.touch('touchend', 0);
  await advance(st, 100);
  assert.equal(L.subjects()[0], 'Dinner Saturday?');
  assert.equal(L.copy(), 'proved');
});

test('a hash that moves unproves the rows shown, whatever the fetch then does', async () => {
  for (const [name, a, line] of [
    ['a 500', answer(500, 'text/plain', 'no'), "Saved copy from 3:00 PM · couldn't check"],
    ['refused', 'throw', 'Saved copy from 3:00 PM · no connection'],
    ['a body that won\'t validate', snapshotAnswer('{}'), "Saved copy from 3:00 PM · couldn't check"],
  ]) {
    const st = withCopy(SNAP, NOW - 3600000, { snap: SNAP });
    const L = await launched(st);
    assert.equal(L.copy(), 'proved', name);
    st.snap = SNAP2;
    st.server = (s, url) => (url === '/phone/snapshot' ? a : defaultServer(s, url));
    L.show();
    await flush();
    assert.equal(L.copy(), 'stored', name);
    assert.equal(L.text('launch'), line, name);
  }
  // No hash at all is no proof either.
  const st = withCopy(SNAP, NOW - 3600000, { snap: SNAP });
  const L = await launched(st);
  st.snap = null;
  L.show();
  await flush();
  assert.equal(L.copy(), 'stored');
  assert.equal(L.text('launch'), "Saved copy from 3:00 PM · couldn't check");
  // No answer leaves the proof, and says so.
  st.snap = SNAP;
  L.show();
  await flush();
  assert.equal(L.copy(), 'proved');
  st.server = () => 'throw';
  L.show();
  await flush();
  assert.equal(L.copy(), 'proved');
  assert.equal(L.text('launch'), 'Loaded just now · no connection');
});

test('a renewal clears the accounts a partial snapshot couldn\'t read', async () => {
  const st = withCopy(SNAP, NOW - 3600000, { snap: PARTIAL });
  const L = await launched(st);
  assert.equal(L.text('note'), "Couldn't read work.");
  assert.equal(L.shown('note'), true);
  st.snap = SNAP;
  L.show();
  await flush();
  assert.equal(L.copy(), 'proved');
  assert.equal(L.text('note'), '');
  assert.equal(L.shown('note'), false);
});

test('a valid snapshot is taken though mail changed between the check-in and the fetch', async () => {
  const st = phone({ snap: SNAP });
  st.server = (s, url) => (url === '/phone/snapshot' ? snapshotAnswer(SNAP2) : defaultServer(s, url));
  const L = await launched(st);
  assert.deepEqual(st.idb.get('copy'), rec(SNAP2, NOW));
  assert.equal(L.subjects()[0], 'Dinner Saturday?');
  assert.equal(L.copy(), 'proved');
});

// ---- the line ----------------------------------------------------------------

test('a renewal the store refuses keeps the rows proved and says it couldn\'t save', async () => {
  const st = withCopy(SNAP, NOW - 3600000, { snap: SNAP });
  st.hooks.tx = (mode, ops) => (ops.some((o) => o[0] === 'put' && o[1] === 'copy') ? 'fail' : undefined);
  const L = await launched(st);
  assert.equal(L.copy(), 'proved');
  assert.equal(L.text('launch'), "Loaded just now · couldn't save");
  assert.equal(L.shown('erase'), true);
  assert.deepEqual(st.idb.get('copy'), rec(SNAP, NOW - 3600000));
});

test('"Updated" is said once five minutes pass, and again each minute while the page is visible', async () => {
  const st = withCopy(SNAP, NOW - 3600000, { snap: SNAP });
  const L = await launched(st);
  assert.equal(L.text('launch'), '');
  await advance(st, 4 * 60000);
  assert.equal(L.text('launch'), '');
  await advance(st, 60000);
  assert.equal(L.text('launch'), 'Loaded 5 minutes ago');
  await advance(st, 60000);
  assert.equal(L.text('launch'), 'Loaded 6 minutes ago');
  await advance(st, 54 * 60000);
  assert.equal(L.text('launch'), 'Loaded 1 hour ago');
  L.hide();
  await advance(st, 3 * 3600000);
  assert.equal(L.text('launch'), 'Loaded 1 hour ago');
  st.server = () => 'throw';
  L.show();
  await flush();
  assert.equal(L.text('launch'), 'Loaded 4 hours ago · no connection');
  await advance(st, 3600000);
  assert.equal(L.text('launch'), 'Loaded 5 hours ago · no connection');
});

// ---- a failed Erase --------------------------------------------------------------

test('a failed Erase says so, leaves the rows and the button, and can be tried again', async () => {
  const st = withCopy(SNAP, NOW - 3600000, { snap: SNAP });
  const L = await launched(st);
  st.hooks.tx = (mode, ops) => (ops.some((o) => o[0] === 'delete' && o[1] === 'copy') ? 'fail' : undefined);
  L.click('erase');
  L.click('erase-yes');
  await flush();
  assert.equal(L.subjects().length, 4);
  assert.equal(L.shown('erase'), true);
  assert.equal(L.text('note'), "The saved copy couldn't be erased.");
  assert.doesNotMatch(L.text('launch'), /Nothing/);
  assert.equal(st.idb.has('copy'), true);
  // Nothing is fetched, stored or renewed while it stands.
  L.show();
  await flush();
  assert.equal(L.checkins(), 2);
  assert.deepEqual(st.idb.get('copy'), rec(SNAP, NOW));
  st.hooks = {};
  L.click('erase');
  L.click('erase-yes');
  await flush();
  assert.equal(st.idb.has('copy'), false);
  assert.deepEqual(L.rows(), []);
  assert.equal(L.text('note'), '');
  assert.equal(L.text('launch'), 'Nothing is saved on this phone.');
});

// ---- what waits under a finger -------------------------------------------------------

test('a partial snapshot never replaces a complete copy waiting under a finger', async () => {
  const st = withCopy(SNAP, NOW - 3600000, { snap: PARTIAL });
  const L = launch(st);
  L.touch('touchstart', 1);
  await flush();
  assert.deepEqual(L.rows(), []);
  L.frame();
  await flush();
  assert.equal(L.snapshots(), 1);
  L.touch('touchend', 0);
  await advance(st, 100);
  assert.equal(L.subjects().length, 4);
  assert.equal(L.copy(), 'stored');
  assert.equal(L.text('note'), "Couldn't read work.");
  assert.equal(L.shown('erase'), true);
});

test('a second refresh doesn\'t unprove a waiting replacement whose bytes still match', async () => {
  const st = withCopy(SNAP, NOW - 3600000, { snap: SNAP2 });
  const L = launch(st);
  await flush();
  L.touch('touchstart', 1);
  L.frame();
  await flush();
  st.server = () => 'throw';
  L.show();
  await flush();
  assert.equal(L.subjects()[0], 'Dinner Friday?');
  L.touch('touchend', 0);
  await advance(st, 100);
  assert.equal(L.subjects()[0], 'Dinner Saturday?');
  assert.equal(L.copy(), 'proved');
});

test('a replacement is dropped when the store goes back to the rows shown', async () => {
  const st = withCopy(SNAP, NOW - 3600000, { snap: SNAP2 });
  const A = launch(st);
  await flush();
  A.touch('touchstart', 1);
  A.frame();
  await flush();
  assert.deepEqual(st.idb.get('copy'), rec(SNAP2, NOW));
  st.snap = SNAP;
  const B = await launched(st);
  assert.deepEqual(st.idb.get('copy'), rec(SNAP, NOW));
  assert.equal(B.copy(), 'proved');
  st.server = () => 'throw';
  A.show();
  await flush();
  A.touch('touchend', 0);
  await advance(st, 100);
  assert.equal(A.subjects()[0], 'Dinner Friday?');
  assert.equal(A.copy(), 'stored');
});

// ---- a return before show ----------------------------------------------------------

test('a return before the page\'s elements exist is no check-in: the first goes out after show and a frame', async () => {
  const st = withCopy(SNAP, NOW - DAY, { snap: SNAP });
  const L = launch(st, { readyState: 'loading', hidden: true });
  L.show();
  L.pageshow(true);
  L.frame();
  await flush();
  assert.equal(L.checkins(), 0);
  L.loaded();
  await flush();
  assert.equal(L.copy(), 'stored');
  L.frame();
  await flush();
  assert.equal(L.checkins(), 1);
  assert.equal(L.copy(), 'proved');
});

// ---- a body read to its bound and no further ------------------------------------------

test('a body past its bound is read no further than the bound, and one whose length says so not at all', async () => {
  const big = SNAP + ' '.repeat((1 << 20) * 2);
  let st = phone({ snap: SNAP });
  st.server = (s, url) => (url === '/phone/snapshot' ? { ...snapshotAnswer(big), length: null } : defaultServer(s, url));
  let L = await launched(st);
  assert.equal(L.snapshots(), 1);
  assert.ok(st.read['/phone/snapshot'] <= (1 << 20) + 65536, String(st.read['/phone/snapshot']));
  assert.equal(L.signals[1].aborted, true);
  assert.equal(st.idb.has('copy'), false);
  assert.equal(L.sync(), 'failed');

  st = phone({ snap: SNAP });
  st.server = (s, url) => (url === '/phone/snapshot' ? snapshotAnswer(big) : defaultServer(s, url));
  L = await launched(st);
  assert.equal(st.read['/phone/snapshot'], undefined);
  assert.equal(L.signals[1].aborted, true);
  assert.equal(L.sync(), 'failed');
  // A check-in's body is bounded the same way, at its own 512 bytes.
  st = phone();
  st.server = (s, url) => (url === '/phone/checkin' ? { ...sessionAnswer(M), body: '{' + ' '.repeat(1 << 16) + '}', length: null } : defaultServer(s, url));
  L = await launched(st);
  assert.ok(st.read['/phone/checkin'] <= 65536);
  assert.equal(L.checkin(), null);
});

// ---- the text-only rule, as an allowlist ------------------------------------------------

test('a URL set as a property, or an attribute the list doesn\'t name, fails the page', async () => {
  const mutations = {
    'a.href = r.subject': ["a.setAttribute('href', r.url);", "a.href = r.subject;"],
    'li id from the subject': ["if (r.attn !== '') li.setAttribute('data-attn', r.attn);", "li.setAttribute('id', r.subject);"],
    'a ping from the subject': ["a.setAttribute('href', r.url);", "a.setAttribute('href', r.url); a.setAttribute('ping', r.subject);"],
    'a target from the snippet': ["a.setAttribute('href', r.url);", "a.setAttribute('href', r.url); a.setAttribute('target', r.snip);"],
    'a title from the authors': ["a.setAttribute('href', r.url);", "a.setAttribute('href', r.url); a.setAttribute('title', r.authors);"],
    'an aria-label from the subject': ["a.setAttribute('href', r.url);", "a.setAttribute('href', r.url); a.setAttribute('aria-label', r.subject);"],
    'a class from the subject': ["var li = el('li', 'row'", "var li = el('li', r.subject + ' row'"],
    'an href from the subject': ["a.setAttribute('href', r.url);", "a.setAttribute('href', r.subject);"],
  };
  for (const [name, [from, to]] of Object.entries(mutations)) {
    const src = LIST_SRC.replace(from, to);
    assert.notEqual(src, LIST_SRC, name);
    const st = phone({ snap: SNAP });
    const L = await launched(st, { listSrc: src });
    L.expectErrors();
    assert.notDeepEqual(L.errors, [], name);
  }
});

// ---- the row's actions (shell-act.js, docs/phone-local.md "As built: 3a") ---------

const A = require('./static/shell-act.js');
const touchJS = require('./static/touch.js');
const T_DINNER = '/t/personal/0000000000000a1b';
const tagBody = (o) => answer(o.status || (o.ok ? 200 : 500), 'application/json', JSON.stringify(Object.assign({}, o, { status: undefined })));

// acting is a phone whose server writes: st.doc is its Inbox, and st.snap
// follows it. Each POST is answered as tag.go and correct.go answer one,
// unless st.hooks.post(url, form) gives another answer, or holds it.
// st.apply is the server's own write, for a hook that holds one.
function acting(over = {}) {
  const st = phone({ clock: NOW, ...over });
  st.doc = goodDoc();
  st.gen = 1;
  st.entries = {};
  const saved = () => { st.snap = JSON.stringify(st.doc); };
  if (!('snap' in over)) saved();
  st.change = (f) => { f(st.doc); saved(); };
  const at = () => ({ epoch: 'e1', gen: ++st.gen });
  st.apply = (url, form) => {
    if (url === '/sync') return tagBody({ ok: true, queued: ['personal', 'work'] });
    if (url === '/attention/rule') {
      const id = 'ab' + st.gen;
      st.entries[id] = () => ({ undid: 'rule' });
      return tagBody({ ok: true, action: 'rule', id, account: 'personal', level: form.get('level'), ...at() });
    }
    const was = JSON.stringify(st.doc.rows);
    if (form.get('action') === 'undo') {
      const back = st.entries[form.get('id')];
      if (!back) return tagBody({ ok: false, status: 409, error: 'nothing to undo', undo: 'gone' });
      delete st.entries[form.get('id')];
      const r = back();
      saved();
      return tagBody({ ok: true, action: 'undo', id: form.get('id'), ids: r.ids, changes: [], ...r, ...at() });
    }
    const ids = form.get('ids').split(' ').map(decodeURIComponent);
    const of = (r) => r.account === form.get('account') && r.ids.some((i) => ids.includes(i));
    const act = url === '/attention' ? 'attention' : form.get('action');
    const flag = { star: ['flagged', true], unstar: ['flagged', false], read: ['unread', false], unread: ['unread', true] }[act];
    const stays = act === 'attention' && ['now', 'today'].includes(form.get('level'));
    st.doc.rows = st.doc.rows.filter((r) => !of(r) || flag || stays);
    if (flag) st.doc.rows.filter(of).forEach((r) => { r[flag[0]] = flag[1]; });
    saved();
    const id = 'ab' + st.gen;
    st.entries[id] = () => {
      st.doc.rows = JSON.parse(was);
      return { undid: act, ids: form.get('ids').split(' ') };
    };
    return tagBody({ ok: true, action: act, id, account: form.get('account'), ids: form.get('ids').split(' '), changes: [], level: form.get('level') || undefined, ...at() });
  };
  st.post = (url, form) => {
    const h = st.hooks.post && st.hooks.post(url, form);
    return h !== undefined ? h : st.apply(url, form);
  };
  return st;
}
const DINNER = 'Dinner Friday?', BUILD = '[pneu] build passed', OLD = 'Before sorting', MANY = 'Many';
const ALL = [DINNER, BUILD, MANY, OLD];
const ARCHIVE_DINNER = 'action=archive&account=personal&ids=a1%40x.example a2%40x.example a0%40x.example';
// posts as sent, their one encoding undone.
const sent = (L) => L.fetches.filter((f) => f.init.method === 'POST').map((f) => f.url + ' ' + [...new URLSearchParams(f.init.body)].map((p) => p.join('=')).join('&'));
// holdPost holds the next POST, before or after the server has written
// it: {go()}.
function holdPost(st, after) {
  const d = deferred();
  st.hooks.post = once((url, form) => {
    if (after) {
      const a = st.apply(url, form);
      return d.promise.then(() => a);
    }
    return d.promise.then(() => st.apply(url, form));
  });
  return { go: () => { d.resolve(); return flush(); } };
}
// holdFetch holds the next answer to url: {go()}, its body what the
// server had when it was asked.
function holdFetch(st, url) {
  const d = deferred(), server = st.server;
  let done = false;
  st.server = (s, u, init) => {
    const a = server(s, u, init);
    if (done || u !== url) return a;
    done = true;
    return d.promise.then(() => a);
  };
  return { go: () => { d.resolve(); return flush(); } };
}

test('marks are laid over a snapshot in order, and never change it', () => {
  const d = goodDoc();
  const [a, b] = d.rows;
  const gone = { account: a.account, thread: a.thread, gone: true };
  const star = { account: b.account, thread: b.thread, flag: 'flagged', on: true };
  assert.equal(P.marked(d, []), d);
  assert.equal(P.marked(null, [gone]), null);
  const m = P.marked(d, [star, gone]);
  assert.deepEqual(m.rows.map((r) => r.subject), [BUILD, MANY, OLD]);
  assert.equal(m.rows[0].flagged, true);
  assert.deepEqual(P.marked(d, [star, { ...star, on: false }]).rows[1].flagged, false);
  assert.deepEqual(P.marked(d, [gone, { ...gone, gone: undefined, flag: 'unread', on: true }]).rows.length, 3);
  // The same thread id in another account is another row.
  assert.equal(P.marked(d, [{ ...gone, account: 'work' }]).rows.length, 4);
  assert.deepEqual(d, goodDoc());
});

test('an answer\'s body says the outcome, not its status', () => {
  const j = (status, data) => ({ status, retry: null, data });
  for (const [want, a] of [
    ['done', j(200, { ok: true, id: 'a1' })], ['done', j(200, { ok: true, ids: [] })],
    ['refused', j(500, { ok: false, error: 'notmuch failed' })], ['refused', j(503, { ok: false, error: 'locked' })],
    ['refused', j(409, { ok: false, error: 'expired' })], ['refused', j(400, { ok: false, error: 'bad ids' })],
    ['unknown', j(500, { ok: false, error: 'uncertain' })], ['unknown', null], ['unknown', j(502, null)], ['unknown', j(200, {})], ['unknown', j(500, { ok: false })],
    ['unknown', j(500, 'uncertain')],
  ]) assert.equal(A.outcome(a), want, JSON.stringify(a));
});

test('why a row can\'t act: an erase before the server\'s word before its size', () => {
  const s = (erased, vouched, checking) => ({ erased, vouched, checking });
  assert.equal(A.cannot(s(true, false, true), true, 'big'), "This phone's copy was erased: reopen pneu to act on mail.");
  assert.equal(A.cannot(s(false, false, true), true, 'big'), 'Checking with the server…');
  assert.equal(A.cannot(s(false, false, false), true, 'big'), 'Not checked with the server: it needs a connection.');
  assert.equal(A.cannot(s(false, true, true), true, 'big'), 'big');
  assert.equal(A.cannot(s(false, true, true), false, 'big'), '');
});

test('a toast in hand is taken only while it has time left', () => {
  const u = { text: 'Archived', at: NOW - 3000, kind: '', undo: { id: 'ab1', until: NOW + 7000 } };
  assert.deepEqual(A.handed(JSON.stringify(u), NOW), { text: 'Archived', kind: '', undo: { id: 'ab1', until: NOW + 7000 }, ms: 7000 });
  assert.equal(A.handed(JSON.stringify(u), NOW + 7000), null);
  assert.equal(A.handed(JSON.stringify({ ...u, undo: { id: 'ab1', until: NOW + 1e9 } }), NOW).ms, 10000);
  for (const bad of [{ id: 'zz', until: NOW + 1 }, { id: 'ab1' }, { id: 'ab1', until: 'x' }]) assert.equal(A.handed(JSON.stringify({ ...u, undo: bad }), NOW), null);
  assert.deepEqual(A.handed(JSON.stringify({ text: 'x', at: NOW - 3999, kind: 'error' }), NOW), { text: 'x', kind: 'error', undo: null, ms: 0, ico: '', from: '' });
  const sent = { text: 'Sent', at: NOW, ico: 'tick', from: 'send' };
  assert.deepEqual(A.handed(JSON.stringify(sent), NOW), { text: 'Sent', kind: '', undo: null, ms: 2500, ico: 'tick', from: 'send' });
  assert.deepEqual(A.handed(JSON.stringify({ ...sent, ico: 'x', from: 'x' }), NOW), { text: 'Sent', kind: '', undo: null, ms: 0, ico: '', from: '' });
  assert.equal(A.handed(JSON.stringify({ text: 'x', at: NOW - 4000 }), NOW), null);
  for (const t of [null, '', '{', 'null', '3', '{"text":3}']) assert.equal(A.handed(t, NOW), null, String(t));
});

test('Archive from a held row\'s sheet: exactly the online list\'s request, the row gone at once, the toast, and its Undo', async () => {
  const st = acting();
  const L = await launched(st);
  assert.deepEqual(L.subjects(), ALL);
  const held = holdPost(st);
  await L.hold(DINNER);
  assert.deepEqual(L.sheet(), { title: DINNER, note: '', items: ['Archive', 'Trash', 'Unstar', 'Mark read', 'Spam', 'Attention…'] });
  L.tap('Archive');
  await flush();
  assert.equal(L.dialog(), null);
  // The row closes its gap, over 200ms, while the request is out.
  const li = L.row(DINNER);
  assert.equal(li.hasAttribute('data-leaving'), true);
  assert.equal(li.animations.length, 1);
  assert.deepEqual(L.fetches[L.fetches.length - 1], { url: '/tag', init: { method: 'POST', cache: 'no-store', credentials: 'same-origin', redirect: 'manual',
    headers: { 'Content-Type': 'application/x-www-form-urlencoded', Accept: 'application/json' },
    body: 'action=archive&account=personal&ids=a1%2540x.example+a2%2540x.example+a0%2540x.example' } });
  await advance(st, 199);
  assert.deepEqual(L.subjects(), ALL);
  await advance(st, 1);
  // Its section's header goes with it.
  assert.deepEqual(L.rows().map((r) => r.slice(0, 9)), ['sec today', 'row attac', 'row | tod', 'row |  | ']);
  assert.equal(L.toast(), null);
  await held.go();
  assert.equal(L.toast(), 'Archived: Dinner Friday? | Undo');
  assert.deepEqual(JSON.parse(st.session.get('pneu:undo')), [{ id: 'ab1', action: 'archive', account: 'personal', thread: '0000000000000a1b', prev: { unread: true, flagged: true },
    at: st.clock, epoch: 'e1', gen: 2 }]);
  // The copy's bytes stay the server's.
  assert.equal(st.idb.get('copy').text, goodText());
  L.undo();
  await flush();
  assert.equal(L.toast(), 'Undid archive');
  assert.deepEqual(L.subjects(), ALL);
  assert.deepEqual(sent(L), ['/tag ' + ARCHIVE_DINNER, '/tag action=undo&id=ab1']);
  assert.deepEqual(JSON.parse(st.session.get('pneu:undo')), []);
});

test('each flag an action sets shows at once, and the next snapshot ends the marks', async () => {
  const st = acting();
  const L = await launched(st);
  for (const [subject, item, body, cls] of [
    [DINNER, 'Unstar', 'action=unstar&account=personal&ids=a1%40x.example a2%40x.example a0%40x.example', 'row unread'],
    [DINNER, 'Mark read', 'action=read&account=personal&ids=a1%40x.example a2%40x.example', 'row'],
    [BUILD, 'Star', 'action=star&account=work&ids=w1%40y.example', 'row flagged attach'],
    [BUILD, 'Mark unread', 'action=unread&account=work&ids=w1%40y.example', 'row unread flagged attach'],
  ]) {
    const held = holdPost(st);
    await L.act(subject, item);
    await flush();
    assert.equal(L.row(subject).getAttribute('class'), cls, item);
    assert.equal(sent(L).pop(), '/tag ' + body);
    await held.go();
  }
  // A run of them acted though the server's hash had moved since the
  // first; one quiet second after the last, one check-in.
  const n = L.checkins();
  await advance(st, 999);
  assert.equal(L.checkins(), n);
  await advance(st, 1);
  assert.equal(L.checkins(), n + 1);
  assert.equal(st.idb.get('copy').text, st.snap);
  assert.equal(L.copy(), 'proved');
  assert.equal(L.row(BUILD).getAttribute('class'), 'row unread flagged attach');
  // Nothing is left over them: another window's word shows.
  st.change((d) => { d.rows[1].flagged = false; });
  L.show();
  await flush();
  assert.equal(L.row(BUILD).getAttribute('class'), 'row unread attach');
});

test('a row acts only once the server has spoken since the page came to the front: its sheet says why, and changes when it has', async () => {
  const st = acting({ idb: new Map([['reset', M], ['copy', rec(goodText(), NOW - 60000)]]) });
  const held = holdFetch(st, '/phone/checkin');
  const L = await launched(st);
  await L.hold(DINNER);
  assert.deepEqual(L.sheet(), { title: DINNER, note: 'Checking with the server…', items: [] });
  // A finger down on it as the answer lands picks nothing of the new one.
  const first = L.dialog();
  first.dispatch('pointerdown', { pointerId: 3 });
  await held.go();
  assert.notEqual(L.dialog(), first);
  assert.equal(L.sheet().note, '');
  assert.equal(L.sheet().items.length, 6);
  L.dialog().all((e) => e.textContent === 'Archive')[0].dispatch('click', { detail: 1 });
  await flush();
  assert.deepEqual(sent(L), []);
  L.tap('Archive');
  await flush();
  assert.equal(sent(L).length, 1);
});

test('with no answer a row doesn\'t act, whatever the copy; hidden and back, it must be checked again', async () => {
  const st = acting({ idb: new Map([['reset', M], ['copy', rec(goodText(), NOW - 60000)]]) });
  const server = st.server;
  st.server = () => 'throw';
  const L = await launched(st);
  await L.hold(DINNER);
  assert.equal(L.sheet().note, 'Not checked with the server: it needs a connection.');
  L.tap('Cancel');
  st.server = server;
  L.hide();
  L.show();
  await flush();
  await L.hold(DINNER);
  assert.equal(L.sheet().note, '');
  // Going hidden closes nothing, and takes the items away.
  st.server = () => 'throw';
  L.hide();
  await flush();
  assert.deepEqual(L.sheet().items, []);
  L.show();
  await flush();
  assert.equal(L.sheet().note, 'Not checked with the server: it needs a connection.');
  assert.equal(L.copy(), 'proved');
});

test('a refresh begun before the page went hidden, or while it is, vouches for nothing', async () => {
  let st = acting({ idb: new Map([['reset', M], ['copy', rec(goodText(), NOW - 60000)]]) });
  let held = holdFetch(st, '/phone/checkin');
  let L = await launched(st);
  L.hide();
  const second = holdFetch(st, '/phone/checkin');
  L.show();
  await held.go();
  // The first's answer proved the copy; the return's own is still out.
  assert.equal(L.copy(), 'proved');
  await L.hold(DINNER);
  assert.equal(L.sheet().note, 'Checking with the server…');
  await second.go();
  assert.equal(L.sheet().note, '');

  st = acting();
  L = await launched(st);
  L.hello();
  await flush();
  L.hide();
  held = holdFetch(st, '/phone/checkin');
  L.hello();
  await flush();
  st.server = () => 'throw';
  L.show();
  await held.go();
  await L.hold(DINNER);
  assert.equal(L.sheet().note, 'Not checked with the server: it needs a connection.');
});

test('a partial snapshot the server just sent is vouched for; a record read from the store is not', async () => {
  let st = acting({ snap: null });
  st.change((d) => { d.failed = ['work']; d.rows = d.rows.filter((r) => r.account !== 'work'); });
  let L = await launched(st);
  assert.equal(L.copy(), null);
  await L.hold(DINNER);
  assert.equal(L.sheet().note, '');

  // Another window stored its own; this one's server can't be reached.
  st = acting();
  L = await launched(st);
  const other = goodText((d) => { d.rows[1].subject = 'Elsewhere'; });
  st.idb.set('copy', rec(other, NOW));
  st.server = () => 'throw';
  L.show();
  await flush();
  assert.equal(L.subjects()[1], 'Elsewhere');
  await L.hold('Elsewhere');
  assert.equal(L.sheet().note, 'Not checked with the server: it needs a connection.');
});

test('a heavy row says what the online list says, and an erase ends acting for the load, and closes the chooser', async () => {
  const st = acting();
  let L = await launched(st);
  await L.hold(MANY);
  assert.deepEqual(L.sheet(), { title: MANY, note: 'Too many messages for the phone: do this at the desk.', items: [] });
  L.tap('Cancel');
  const erased = "This phone's copy was erased: reopen pneu to act on mail.";
  // An erase that fails leaves its rows, which act no more.
  st.hooks.tx = (mode, ops) => (ops.some((o) => o[0] === 'delete') ? 'fail' : undefined);
  await L.act(DINNER, 'Attention…');
  await flush();
  L.click('erase');
  L.click('erase-yes');
  await flush();
  assert.equal(L.dialog(), null);
  await L.hold(DINNER);
  assert.deepEqual(L.sheet(), { title: DINNER, note: erased, items: [] });
  L.tap('Cancel');
  await L.hold(MANY);
  assert.equal(L.sheet().note, erased);
  assert.deepEqual(sent(L), []);
});

test('the writes go one at a time, in the order asked, an undo in its turn', async () => {
  const st = acting();
  const L = await launched(st);
  await L.act(DINNER, 'Archive');
  await advance(st, 200);
  const held = holdPost(st);
  await L.act(BUILD, 'Star');
  await flush();
  L.undo();
  await L.act(OLD, 'Trash');
  await advance(st, 200);
  assert.equal(sent(L).length, 2);
  // Both marks show; the undo's row waits for its answer.
  assert.deepEqual(L.subjects(), [BUILD, MANY]);
  await held.go();
  await advance(st, 10);
  assert.deepEqual(sent(L).slice(1), ['/tag action=star&account=work&ids=w1%40y.example', '/tag action=undo&id=ab1', '/tag action=trash&account=personal&ids=u1%40z.example']);
  assert.deepEqual(L.subjects(), [DINNER, BUILD, MANY]);
});

// Every body is one tag.go or correct.go writes, or none of pneu's.
const REFUSED = {
  'a clean failure': [tagBody({ ok: false, error: 'notmuch failed' }), 'notmuch failed'],
  'a first pull': [tagBody({ ok: false, status: 409, error: "personal is still downloading" }), 'personal is still downloading'],
  'bad ids': [tagBody({ ok: false, status: 400, error: 'bad ids' }), 'bad ids'],
};
const UNKNOWN = {
  'uncertain': tagBody({ ok: false, error: 'uncertain', epoch: 'e1', gen: 9 }),
  'no answer': 'throw',
  'a proxy\'s page': answer(502, 'text/html', '<p>', { instance: null }),
  'pneu\'s, not JSON': answer(403, 'text/plain', 'forbidden'),
  'JSON, not pneu\'s': answer(200, 'application/json', '{"ok":true,"id":"ab1"}', { instance: null }),
  'JSON cut short': answer(200, 'application/json', '{"ok":tr'),
  'redirected': answer(200, 'application/json', '{"ok":true}', { redirected: true }),
};

test('a refused write ends its mark in the server\'s words; an unknown one says it may have applied; either ends in a check-in, and neither is sent again', async () => {
  for (const [name, [a, words]] of Object.entries(REFUSED).concat(Object.entries(UNKNOWN).map(([n, x]) => [n, [x, null]]))) {
    const st = acting();
    const L = await launched(st);
    st.hooks.post = () => a;
    await L.act(DINNER, 'Archive');
    await advance(st, 200);
    assert.deepEqual(L.subjects(), ALL, name);
    assert.equal(L.toast(), words ? '! Archive failed: ' + words : '! Archive may have partly applied; the list is refreshed.', name);
    assert.equal(st.session.get('pneu:undo'), undefined, name);
    const n = L.checkins();
    await advance(st, 60000);
    assert.equal(L.checkins(), n + 1, name);
    assert.equal(sent(L).length, 1, name);
  }
});

test('a locked database is tried once more after its Retry-After, and no write outlasts 40 seconds', async () => {
  const locked = { ...tagBody({ ok: false, status: 503, error: 'locked' }), retry: '3' };
  let st = acting();
  let L = await launched(st);
  st.hooks.post = once(() => locked);
  await L.act(DINNER, 'Archive');
  await flush();
  assert.equal(L.toast(), 'Mail database busy, retrying…');
  await advance(st, 2999);
  assert.equal(sent(L).length, 1);
  await advance(st, 1);
  assert.equal(sent(L).length, 2);
  assert.equal(L.toast(), 'Archived: Dinner Friday? | Undo');

  st = acting();
  L = await launched(st);
  st.hooks.post = () => locked;
  await L.act(DINNER, 'Archive');
  await advance(st, 60000);
  assert.equal(sent(L).length, 2);
  assert.deepEqual(L.subjects(), ALL);

  // Attention's 503 isn't the lock: not sent again.
  st = acting();
  L = await launched(st);
  st.hooks.post = () => ({ ...tagBody({ ok: false, status: 503, error: 'attention is unavailable' }), retry: '1' });
  await L.act(DINNER, 'Archive');
  await advance(st, 5000);
  assert.equal(sent(L).length, 1);

  st = acting();
  L = await launched(st);
  st.hooks.post = never;
  await L.act(DINNER, 'Archive');
  await advance(st, 39999);
  assert.equal(L.toast(), null);
  await advance(st, 1);
  assert.equal(L.toast(), '! Archive may have partly applied; the list is refreshed.');
});

test('a write that changed nothing has no Undo', async () => {
  const st = acting();
  const L = await launched(st);
  st.hooks.post = () => tagBody({ ok: true, action: 'star', account: 'work', ids: [], changes: ['+flagged'] });
  await L.act(BUILD, 'Star');
  await flush();
  assert.equal(L.toast(), 'Starred: [pneu] build passed');
  assert.equal(st.session.get('pneu:undo'), undefined);
});

test('a refresh that overlapped a write adopts nothing, wherever the write fell, and another check-in is owed', async () => {
  // Out as the check-in goes out, and answered before its snapshot.
  let st = acting();
  let L = await launched(st);
  let write = holdPost(st);
  await L.act(DINNER, 'Archive');
  await advance(st, 200);
  st.change((d) => { d.rows[1].subject = 'Moved on'; });
  let snap = holdFetch(st, '/phone/snapshot');
  L.hello();
  await flush();
  await write.go();
  const stored = st.idb.get('copy').text;
  await snap.go();
  assert.deepEqual(L.subjects(), [BUILD, MANY, OLD], 'a late snapshot from before the write');
  assert.equal(st.idb.get('copy').text, stored);
  let n = L.checkins();
  await advance(st, 1000);
  assert.equal(L.checkins(), n + 1);
  assert.deepEqual(L.subjects(), ['Moved on', MANY, OLD]);

  // Asked for after the check-in went out, and still out at its end.
  st = acting();
  L = await launched(st);
  st.change((d) => { d.rows[1].subject = 'Moved on'; });
  snap = holdFetch(st, '/phone/snapshot');
  L.hello();
  await flush();
  write = holdPost(st);
  await L.act(DINNER, 'Archive');
  await advance(st, 200);
  await snap.go();
  assert.deepEqual(L.subjects(), [BUILD, MANY, OLD]);
  await write.go();
  assert.deepEqual(L.subjects(), [BUILD, MANY, OLD]);
  await advance(st, 1000);
  assert.deepEqual(L.subjects(), ['Moved on', MANY, OLD]);

  // Asked for and ended both while the refresh was out, the hash the
  // drawn bytes' own: matched, and still not adopted.
  st = acting();
  L = await launched(st);
  const check = holdFetch(st, '/phone/checkin');
  L.hello();
  await flush();
  await L.act(DINNER, 'Archive');
  await advance(st, 200);
  await check.go();
  assert.deepEqual(L.subjects(), [BUILD, MANY, OLD]);
  n = L.checkins();
  await advance(st, 1000);
  assert.equal(L.checkins(), n + 1);
  assert.deepEqual(L.subjects(), [BUILD, MANY, OLD]);
  assert.equal(st.idb.get('copy').text, st.snap);
});

test('an undo that overlaps a refresh: the row it brought back is not taken away by the bytes from before it', async () => {
  const st = acting();
  const L = await launched(st);
  await L.act(DINNER, 'Archive');
  await advance(st, 200);
  const snap = holdFetch(st, '/phone/snapshot');
  L.hello();
  await flush();
  L.undo();
  await flush();
  assert.deepEqual(L.subjects(), ALL);
  await snap.go();
  assert.deepEqual(L.subjects(), ALL);
  await advance(st, 1000);
  assert.deepEqual(L.subjects(), ALL);
  assert.equal(L.copy(), 'proved');
});

test('an overlapped refresh\'s retire is still obeyed', async () => {
  const st = acting();
  const L = await launched(st);
  const write = holdPost(st);
  await L.act(DINNER, 'Archive');
  await L.act(BUILD, 'Archive');
  st.mark = OTHER;
  L.hello();
  await advance(st, 200);
  assertRetired(st, L);
  assert.equal(L.stream().closed, true);
  assert.equal(L.toast(), null);
  // The first's answer comes to nothing, and the second is never sent.
  await write.go();
  await advance(st, 60000);
  assert.equal(sent(L).filter((p) => p.startsWith('/tag')).length, 1);
  assert.equal(L.toast(), null);
  assert.equal(L.fetches.filter((f) => f.url === '/phone/checkin').length, 2);
  assert.deepEqual([...st.session], []);
  assert.deepEqual(L.byId.rows.children, []);
});

test('bytes waiting under a hold are dropped when a write is asked for', async () => {
  const st = acting();
  const L = await launched(st);
  await L.hold(DINNER);
  st.change((d) => { d.rows[1].subject = 'Moved on'; });
  L.hello();
  await flush();
  assert.deepEqual(L.subjects(), ALL);
  L.tap('Cancel');
  await flush();
  assert.equal(L.subjects()[1], 'Moved on');

  await L.hold(DINNER);
  st.change((d) => { d.rows[1].subject = 'And again'; });
  L.hello();
  await flush();
  const write = holdPost(st);
  L.tap('Archive');
  await advance(st, 200);
  assert.deepEqual(L.subjects(), ['Moved on', MANY, OLD]);
  await write.go();
  await advance(st, 1000);
  assert.deepEqual(L.subjects(), ['And again', MANY, OLD]);
});

test('a reply in the server\'s next bytes shows, though its thread was archived here', async () => {
  const st = acting();
  const L = await launched(st);
  await L.act(DINNER, 'Archive');
  await advance(st, 200);
  st.change((d) => { d.rows.unshift({ ...goodDoc().rows[0], ids: ['a3@x.example'], rest: ['a0@x.example', 'a1@x.example', 'a2@x.example'], msg: 'a3@x.example', snip: 'A reply' }); });
  await advance(st, 1000);
  assert.deepEqual(L.subjects(), ALL);
  // And for good: the next mark's redraw doesn't bring the old one back.
  await L.act(BUILD, 'Star');
  await flush();
  assert.deepEqual(L.subjects(), ALL);
});

test('a record another window stored ends no mark, and isn\'t drawn over one', async () => {
  const st = acting();
  const L = await launched(st);
  const write = holdPost(st);
  await L.act(DINNER, 'Archive');
  await advance(st, 200);
  st.idb.set('copy', rec(goodText((d) => { d.rows[1].subject = 'Elsewhere'; }), NOW));
  L.hello();
  await flush();
  assert.deepEqual(L.subjects(), [BUILD, MANY, OLD]);
  await write.go();
  await advance(st, 1000);
  assert.deepEqual(L.subjects(), [BUILD, MANY, OLD]);
  assert.equal(st.idb.get('copy').text, st.snap);

  // The same record again, as this page drew it, ends none either.
  await L.act(BUILD, 'Archive');
  await advance(st, 200);
  st.server = () => 'throw';
  L.hello();
  await flush();
  assert.deepEqual(L.subjects(), [MANY, OLD]);
});

test('the server\'s word that is the bytes already drawn ends the marks over them, when the hold ends', async () => {
  const st = acting();
  const L = await launched(st);
  await L.act(DINNER, 'Archive');
  await advance(st, 200);
  // Taken back elsewhere, before this page checks in again.
  st.change((d) => { d.rows = goodDoc().rows; });
  await L.hold(BUILD);
  await advance(st, 800);
  assert.equal(L.copy(), 'proved');
  assert.deepEqual(L.subjects(), [BUILD, MANY, OLD]);
  L.tap('Cancel');
  await flush();
  assert.deepEqual(L.subjects(), ALL);
});

test('rows another window\'s erase takes away take their marks and their open sheet\'s items with them', async () => {
  const st = acting();
  const L = await launched(st);
  await L.act(DINNER, 'Archive');
  await advance(st, 2000);
  await L.act(BUILD, 'Archive');
  await advance(st, 200);
  await L.hold(OLD);
  assert.equal(L.sheet().note, '');
  // It erased, and stored a snapshot of its own since.
  st.idb.set('erase', 7);
  st.idb.set('copy', rec(goodText(), NOW));
  st.server = () => 'throw';
  L.hello();
  await flush();
  assert.equal(L.sheet().note, 'Not checked with the server: it needs a connection.');
  L.tap('Cancel');
  await flush();
  assert.deepEqual(L.subjects(), ALL);
});

test('a partial that isn\'t drawn ends no mark', async () => {
  const st = acting();
  const L = await launched(st);
  await L.act(BUILD, 'Archive');
  await advance(st, 200);
  st.change((d) => { d.failed = ['work']; d.rows = d.rows.filter((r) => r.account !== 'work'); });
  await advance(st, 1000);
  assert.equal(L.text('note'), "Couldn't read work.");
  assert.deepEqual(L.subjects(), [DINNER, MANY, OLD]);
});

test('nothing is redrawn while a sheet, the chooser, the erase question or a leaving row holds the page', async () => {
  const st = acting();
  const L = await launched(st);
  const moves = async (name) => {
    st.change((d) => { d.rows[1].subject = name; });
    L.hello();
    await flush();
    return L.subjects()[1];
  };
  await L.hold(MANY);
  assert.equal(await moves('one'), BUILD);
  L.tap('Cancel');
  await flush();
  assert.equal(L.subjects()[1], 'one');

  await L.act(DINNER, 'Attention…');
  await flush();
  assert.equal(await moves('two'), 'one');
  L.frame();
  L.frame();
  L.tap('Close');
  await flush();
  assert.equal(L.subjects()[1], 'two');

  L.click('erase');
  assert.equal(await moves('three'), 'two');
  L.click('erase-no');
  await flush();
  assert.equal(L.subjects()[1], 'three');

  // A write's answer under a hold: the mark it ends is drawn off when the
  // hold ends, with no new bytes.
  const d = deferred();
  st.hooks.post = () => d.promise.then(() => tagBody({ ok: false, error: 'notmuch failed' }));
  await L.act('three', 'Star');
  await flush();
  L.touch('touchstart', 1);
  d.resolve();
  await flush();
  assert.equal(L.row('three').getAttribute('class'), 'row flagged attach');
  L.touch('touchend', 0);
  await advance(st, 100);
  assert.equal(L.row('three').getAttribute('class'), 'row attach');
  assert.equal(L.toast(), '! Star failed: notmuch failed');
});

test('a row leaving holds until its time, or the page goes hidden, and is at once gone under Reduce Motion', async () => {
  let st = acting();
  let L = await launched(st);
  await L.act(DINNER, 'Archive');
  await flush();
  assert.deepEqual(L.subjects(), ALL);
  L.hide();
  await flush();
  assert.deepEqual(L.subjects(), [BUILD, MANY, OLD]);

  st = acting({ reduce: true });
  L = await launched(st);
  await L.act(DINNER, 'Archive');
  await flush();
  assert.deepEqual(L.subjects(), [BUILD, MANY, OLD]);
});

test('the last row gone shows the empty state, and the minute\'s dates are the rows\' left', async () => {
  const st = acting({ snap: null });
  st.change((d) => { d.rows = d.rows.slice(0, 2); });
  const L = await launched(st);
  await L.act(DINNER, 'Archive');
  await advance(st, 200);
  st.server = () => 'throw';
  await advance(st, 60000);
  assert.deepEqual(L.subjects(), [BUILD]);
  assert.equal(L.rows()[1].split(' | ')[5], P.shortDate(1796900000, st.clock));
  assert.equal(L.byId.list.hasAttribute('data-empty'), false);
  st.server = defaultServer;
  L.show();
  await flush();
  await L.act(BUILD, 'Archive');
  await advance(st, 200);
  assert.equal(L.byId.list.hasAttribute('data-empty'), true);
  assert.deepEqual(L.rows(), []);
});

test('a chosen row that is no longer drawn as it was sends nothing', async () => {
  const st = acting();
  const L = await launched(st);
  await L.act(DINNER, 'Attention…');
  await flush();
  L.frame();
  L.frame();
  // Another window erased the copy, and this page learns it.
  st.idb.delete('copy');
  st.idb.set('erase', 7);
  st.change((d) => { d.rows[0].ids = ['a9@x.example']; d.rows[0].msg = 'a9@x.example'; });
  L.hello();
  await flush();
  L.tap('Later');
  await flush();
  assert.equal(L.toast(), '! The list changed: nothing done');
  assert.deepEqual(sent(L), ['/sync ']);
});

const PREVIEW = { current: { attention: 'now', by: 'model' }, from: 'maya@x.example', domain: '', verified: true, token: 'ab'.repeat(16), recent: [] };
// withPreview answers the chooser's GET as correct.go does.
function withPreview(st) {
  const server = st.server;
  st.server = (s, url, init) => (url.startsWith('/attention/') && !(init && init.method) ? answer(200, 'application/json', JSON.stringify(PREVIEW)) : server(s, url, init));
}

test('Attention is the online chooser on the row: a level that leaves the Inbox takes it away, one that stays doesn\'t', async () => {
  const st = acting();
  withPreview(st);
  const L = await launched(st);
  await L.act(DINNER, 'Attention…');
  await flush();
  assert.equal(L.fetches[L.fetches.length - 1].url, '/attention/personal/a2%40x.example');
  L.frame();
  L.frame();
  L.tap('Just this thread');
  L.frame();
  L.frame();
  L.tap('Later');
  await advance(st, 200);
  assert.deepEqual(L.subjects(), [BUILD, MANY, OLD]);
  assert.equal(L.toast(), 'This thread goes to the Later list | Undo');
  assert.deepEqual(sent(L), ['/attention account=personal&ids=a1%40x.example a2%40x.example&level=later']);
  assert.deepEqual(JSON.parse(st.session.get('pneu:undo'))[0].prev, { attn: 'now', by: 'model' });
  L.undo();
  await flush();
  assert.equal(L.toast(), 'Undid the attention change');
  assert.deepEqual(L.subjects(), ALL);

  await L.act(BUILD, 'Attention…');
  await flush();
  L.frame();
  L.frame();
  L.tap('Just this thread');
  L.frame();
  L.frame();
  L.tap('Now');
  await advance(st, 200);
  assert.equal(L.toast(), 'This thread goes to the top of Inbox | Undo');
  assert.deepEqual(L.subjects(), ALL);

  // Not offered on a row no one has sorted.
  await L.hold(OLD);
  assert.equal(L.sheet().items.includes('Attention…'), false);
});

test('a rule posts the preview\'s token; one expired is refused in the server\'s words', async () => {
  const st = acting();
  withPreview(st);
  const L = await launched(st);
  const rule = async () => {
    await L.act(DINNER, 'Attention…');
    await flush();
    L.frame();
    L.frame();
    L.tap('Noise');
    await flush();
  };
  await rule();
  assert.deepEqual(sent(L), ['/attention/rule token=' + PREVIEW.token + '&level=never']);
  assert.equal(L.toast(), 'Mail from this sender goes to the Noise list | Undo');
  assert.deepEqual(L.subjects(), ALL);
  st.hooks.post = () => tagBody({ ok: false, status: 409, error: 'expired' });
  await rule();
  assert.equal(L.toast(), '! Making the rule failed: expired');
});

test('an undo that restored nothing says so and leaves the mark for the check-in; each outcome keeps or drops its entry', async () => {
  const stack = (st) => JSON.parse(st.session.get('pneu:undo') || '[]').length;
  for (const [name, a, words, left, back] of [
    ['spent', tagBody({ ok: false, status: 409, error: 'Nothing left to undo there: that mail has changed since', undo: 'gone', spent: true }),
      'Nothing left to undo there: that mail has changed since.', 0, false],
    ['gone', tagBody({ ok: false, status: 409, error: 'nothing to undo', undo: 'gone' }), '! Nothing to undo (the server no longer has it)', 0, false],
    ['later', tagBody({ ok: false, status: 409, error: 'personal is still downloading', undo: 'later' }), '! Undo failed: personal is still downloading', 1, false],
    ['dropped', tagBody({ ok: false, error: 'uncertain', undo: 'dropped', epoch: 'e1', gen: 9 }), '! Undo may have partly applied; the list is refreshed.', 0, false],
    ['no answer', 'throw', '! Undo may have partly applied; the list is refreshed.', 1, false],
    ['kept', tagBody({ ok: true, action: 'undo', id: 'ab1', undid: 'attention', ids: [], kept: 2, epoch: 'e1', gen: 9 }), 'Changed since; left as it is', 0, false],
    ['restored', tagBody({ ok: true, action: 'undo', id: 'ab1', undid: 'archive', ids: ['a1%40x.example'], epoch: 'e1', gen: 9 }), 'Undid archive', 0, true],
  ]) {
    const st = acting();
    const L = await launched(st);
    await L.act(DINNER, 'Archive');
    await advance(st, 200);
    st.hooks.post = () => a;
    L.undo();
    await flush();
    assert.equal(L.toast(), words, name);
    assert.equal(stack(st), left, name);
    assert.deepEqual(L.subjects(), back ? ALL : [BUILD, MANY, OLD], name);
    const n = L.checkins();
    await advance(st, 1000);
    assert.equal(L.checkins(), n + 1, name);
  }
});

test('the toast\'s Undo is its own entry\'s, stays ten seconds, and works with the tab\'s storage refused', async () => {
  let st = acting();
  let L = await launched(st);
  await L.act(DINNER, 'Archive');
  await flush();
  // Another page's entry goes on top of the stack.
  st.session.set('pneu:undo', JSON.stringify(JSON.parse(st.session.get('pneu:undo')).concat({ id: 'ff9', action: 'trash', account: 'work', thread: '0000000000000001', at: NOW })));
  await advance(st, 9999);
  assert.equal(L.toast(), 'Archived: Dinner Friday? | Undo');
  L.undo();
  await flush();
  assert.equal(sent(L).pop(), '/tag action=undo&id=ab1');
  assert.deepEqual(JSON.parse(st.session.get('pneu:undo')).map((e) => e.id), ['ff9']);
  assert.equal(L.toast(), 'Undid archive');
  await advance(st, 4000);
  assert.equal(L.toast(), null);

  // A page iOS froze with its toast up: the clock moved, no timer ran.
  await L.act(BUILD, 'Star');
  await flush();
  const n = sent(L).length;
  st.clock += 10000;
  L.undo();
  await flush();
  assert.equal(L.toast(), 'Too late to undo');
  assert.equal(sent(L).length, n);

  st = acting();
  st.hooks.session = () => 'fail';
  L = await launched(st);
  await L.act(DINNER, 'Archive');
  await advance(st, 200);
  L.undo();
  await flush();
  assert.equal(L.toast(), 'Undid archive');
  assert.deepEqual(L.subjects(), ALL);
});

test('a toast folds into its Undo once read, and nothing else folds', async () => {
  const folded = (L) => L.byId.status.hasAttribute('data-folded');
  let st = acting();
  let L = await launched(st);
  await L.act(DINNER, 'Archive');
  await flush();
  // What is drawn is the action's word; the subject is a screen reader's.
  const msg = L.byId.status.children.find((c) => c.is('.msg'));
  assert.deepEqual([msg.text, msg.children.map((c) => [c.className, c.textContent])], ['Archived', [['sr-only', ': ' + DINNER]]]);
  await advance(st, 1499);
  assert.equal(folded(L), false);
  await advance(st, 1);
  assert.equal(folded(L), true);
  // Folded it is still the whole ten seconds' Undo.
  await advance(st, 8499);
  assert.equal(L.toast(), 'Archived: Dinner Friday? | Undo');
  L.undo();
  await flush();
  assert.deepEqual([L.toast(), folded(L)], ['Undid archive', false]);
  await advance(st, 3999);
  assert.deepEqual([L.toast(), folded(L)], ['Undid archive', false]);

  // A refusal keeps its words.
  st = acting();
  L = await launched(st);
  st.hooks.post = () => answer(500, 'application/json', JSON.stringify({ error: 'notmuch failed' }));
  await L.act(DINNER, 'Archive');
  await flush();
  await advance(st, 5000);
  assert.deepEqual([L.toast(), folded(L)], ['! Archive failed: notmuch failed', false]);

  // One another page showed for a while comes as it would be by now.
  for (const [left, want] of [[9000, false], [8500, true], [3000, true]]) {
    st = acting();
    st.session.set('pneu:undo', JSON.stringify([{ id: 'ab9', account: 'personal', thread: '0000000000000a1b', at: NOW, action: 'archive' }]));
    st.session.set('pneu:flash', JSON.stringify({ text: 'Archived: ' + DINNER, at: NOW, kind: '', undo: { id: 'ab9', until: NOW + left } }));
    L = await launched(st);
    assert.deepEqual([L.toast(), folded(L)], ['Archived: Dinner Friday? | Undo', want], String(left));
  }
});

test('a toast in hand is shown on load and on a return with the time it has left, and its Undo works', async () => {
  const st = acting();
  const id = (() => { const a = JSON.parse(st.apply('/tag', new URLSearchParams({ action: 'archive', account: 'personal', ids: 'a1%40x.example' })).body); return a.id; })();
  const hand = (over) => {
    st.session.set('pneu:undo', JSON.stringify([{ id, action: 'archive', account: 'personal', thread: '0000000000000a1b', at: NOW, epoch: 'e1', gen: 2, ...over }]));
    st.session.set('pneu:flash', JSON.stringify({ text: 'Archived', at: st.clock - 4000, kind: '', undo: { id, until: st.clock + 6000 } }));
  };
  hand();
  const L = await launched(st);
  assert.equal(L.toast(), 'Archived | Undo');
  assert.equal(st.session.has('pneu:flash'), false);
  await advance(st, 5999);
  assert.equal(L.toast(), 'Archived | Undo');
  await advance(st, 1);
  assert.equal(L.toast(), null);
  hand();
  L.hide();
  L.show();
  await flush();
  assert.equal(L.toast(), 'Archived | Undo');
  L.undo();
  await flush();
  assert.equal(L.toast(), 'Undid archive');
  await advance(st, 1000);
  assert.deepEqual(L.subjects(), ALL);
  // An Archive all's undo is several requests: shown without one.
  hand({ sweep: [{ id, account: 'personal' }] });
  L.hide();
  L.show();
  await flush();
  assert.equal(L.toast(), 'Archived');
});

test('a page loaded hidden opens no stream, asks for no sync and takes no toast until it is shown', async () => {
  const st = acting();
  const flash = JSON.stringify({ text: 'Archived', at: NOW, kind: '' });
  st.session.set('pneu:flash', flash);
  const L = launch(st, { hidden: true });
  await flush();
  assert.equal(L.streams.length, 0);
  assert.equal(st.session.get('pneu:flash'), flash);
  assert.deepEqual(L.fetches, []);
  L.show();
  await flush();
  assert.equal(L.streams.length, 0);
  L.frame();
  await flush();
  assert.equal(L.streams.length, 1);
  assert.equal(L.toast(), 'Archived');
  assert.deepEqual(sent(L), []);
});

test('one stream at a time: each hello is a check-in, and the sync a launch or a return owes follows it, twenty seconds apart', async () => {
  const st = acting();
  const L = await launched(st);
  assert.equal(L.streams.length, 1);
  assert.deepEqual([L.checkins(), sent(L)], [1, []]);
  L.hello();
  await flush();
  assert.deepEqual([L.checkins(), sent(L)], [2, ['/sync ']]);
  assert.equal(st.session.get('pneu:phone-sync'), String(NOW));
  // A stream that reconnects by itself owes no sync.
  L.hello();
  await flush();
  assert.deepEqual([L.checkins(), sent(L).length], [3, 1]);
  // Both events of one return open one stream, and the old one's closed.
  L.hide();
  L.show();
  L.pageshow(true);
  await flush();
  assert.deepEqual(L.streams.map((s) => s.closed), [true, false]);
  const n = L.checkins();
  L.streams[0].say('hello', {});
  await flush();
  assert.equal(L.checkins(), n);
  L.hello();
  await flush();
  assert.equal(sent(L).length, 1);
  await advance(st, 20000);
  L.hide();
  L.show();
  L.hello();
  await flush();
  assert.equal(sent(L).length, 2);
});

test('a hello while the first check-in is out asks again after it, once', async () => {
  const st = acting();
  const held = holdFetch(st, '/phone/checkin');
  const L = await launched(st);
  L.hello();
  L.hello();
  await flush();
  assert.equal(L.checkins(), 1);
  await held.go();
  assert.equal(L.checkins(), 2);
});

test('a run of view events is one check-in, half a second after the last and three after the first', async () => {
  const st = acting();
  const L = await launched(st);
  const view = (gen) => L.stream().say('view', { epoch: 'e1', gen, from: '', threads: [] });
  let n = L.checkins();
  view(5);
  await advance(st, 499);
  view(6);
  await advance(st, 499);
  assert.equal(L.checkins(), n);
  await advance(st, 1);
  assert.equal(L.checkins(), n + 1);
  n = L.checkins();
  for (let i = 0; i < 10; i++) {
    view(7 + i);
    await advance(st, 299);
  }
  assert.equal(L.checkins(), n);
  await advance(st, 10);
  assert.equal(L.checkins(), n + 1);
  // What isn't one is nothing.
  await advance(st, 5000);
  n = L.checkins();
  for (const bad of ['{', 'null', '{"epoch":1,"gen":2}', '{"epoch":"e1"}']) L.stream().say('view', bad);
  await advance(st, 5000);
  assert.equal(L.checkins(), n);
});

test('a write elsewhere on the toast\'s thread is said, with the time left; this page\'s own isn\'t', async () => {
  const st = acting();
  const L = await launched(st);
  const ref = [{ account: 'personal', thread: '0000000000000a1b' }];
  const write = holdPost(st, true);
  await L.act(DINNER, 'Archive');
  // Its own event comes before its answer.
  L.stream().say('view', { epoch: 'e1', gen: 2, from: '', threads: ref });
  await write.go();
  assert.equal(L.toast(), 'Archived: Dinner Friday? | Undo');
  L.stream().say('view', { epoch: 'e1', gen: 3, threads: [{ account: 'work', thread: '0000000000000a1b' }] });
  assert.equal(L.toast(), 'Archived: Dinner Friday? | Undo');
  await advance(st, 4000);
  L.stream().say('view', { epoch: 'e1', gen: 4, threads: ref });
  assert.equal(L.toast(), 'Changed elsewhere · Undo takes yours back anyway | Undo');
  await advance(st, 5999);
  assert.notEqual(L.toast(), null);
  await advance(st, 1);
  assert.equal(L.toast(), null);
});

test('a view event is weighed once this page\'s own writes have ended: its own mark nothing, another\'s is kept', async () => {
  const st = acting();
  const L = await launched(st);
  const ref = [{ account: 'personal', thread: '0000000000000a1b' }];
  const conflicts = () => JSON.parse(st.session.get('pneu:undo')).map((e) => !!e.conflict);
  await L.act(DINNER, 'Unstar');
  await flush();
  // Its own second write's event, before that write's answer and after.
  let write = holdPost(st, true);
  await L.act(DINNER, 'Mark read');
  await flush();
  L.stream().say('view', { epoch: 'e1', gen: 3, threads: ref });
  assert.equal(L.toast(), 'Unstarred: Dinner Friday? | Undo');
  await write.go();
  L.stream().say('view', { epoch: 'e1', gen: 3, threads: ref });
  assert.deepEqual(conflicts(), [false, false]);
  // Another window's, while a write is out.
  write = holdPost(st, true);
  await L.act(BUILD, 'Star');
  await flush();
  L.stream().say('view', { epoch: 'e1', gen: 9, threads: ref });
  await write.go();
  assert.deepEqual(conflicts(), [true, true, false]);
});

test('a reload for a new worker waits for the write out and the sheet open; retiring waits for neither', async () => {
  const st = acting();
  const L = await launched(st);
  const write = holdPost(st);
  await L.act(DINNER, 'Archive');
  await advance(st, 200);
  L.controllerchange();
  assert.deepEqual(L.moves, []);
  await L.hold(BUILD);
  await write.go();
  assert.deepEqual(L.moves, []);
  L.tap('Cancel');
  await flush();
  assert.deepEqual(L.moves, ['reload']);

  const b = acting();
  const K = await launched(b);
  await K.hold(DINNER);
  b.mark = OTHER;
  K.hello();
  await flush();
  assertRetired(b, K);
  assert.equal(K.dialog(), null);
});

test('each row has an Actions button, unseen, for whoever can only click', async () => {
  const L = await launched(acting());
  const b = L.row(DINNER).children[1];
  assert.deepEqual([b.tagName, b.getAttribute('aria-label'), b.textContent], ['BUTTON', 'Actions', '']);
  b.click();
  assert.equal(L.sheet().title, DINNER);
});

// ---- what the reviews of 3a found -------------------------------------------------

// holdRequest holds the next request of the copy's database that is(op,
// key): {go()}.
function holdRequest(st, is) {
  const d = deferred();
  let held = false;
  st.hooks.request = (op, key) => {
    if (held || !is(op, key)) return undefined;
    held = true;
    return d.promise;
  };
  return { held: () => held, go: () => { d.resolve(); return flush(); } };
}
const offline = (st) => { st.server = () => 'throw'; };
const A1B = [{ account: 'personal', thread: '0000000000000a1b' }];

test('a write asked for while a refresh\'s copy is going into the store aborts it, opened or not', async () => {
  for (const where of ['the put', 'the open']) {
    const st = acting();
    const L = await launched(st);
    await L.act(DINNER, 'Archive');
    await advance(st, 200);
    const before = st.idb.get('copy').text;
    let held;
    if (where === 'the put') held = holdRequest(st, (op, key) => op === 'put' && key === 'copy');
    else {
      // The open that follows the snapshot's digest is the copy's write.
      const d = deferred();
      let digested = false;
      st.hooks.digest = (data) => { digested ||= new TextDecoder().decode(data) === st.snap; };
      held = { held: () => digested, go: () => { d.resolve(); return flush(); } };
      st.hooks.open = () => (digested ? d.promise : undefined);
    }
    await advance(st, 800);
    assert.equal(held.held(), true, where);
    const undo = holdPost(st);
    L.undo();
    await held.go();
    assert.equal(st.idb.get('copy').text, before, where);
    await undo.go();
    assert.deepEqual(L.subjects(), ALL, where);
    offline(st);
    L.hello();
    await flush();
    assert.deepEqual(L.subjects(), ALL, where);
  }
});

test('from a write until bytes are adopted no other stored copy is drawn, though no mark is left', async () => {
  const st = acting();
  const L = await launched(st);
  await L.act(DINNER, 'Archive');
  await advance(st, 200);
  L.click('erase');
  await advance(st, 800);
  // The archived snapshot is stored, and waits under the question.
  assert.equal(st.idb.get('copy').text, st.snap);
  assert.equal(JSON.parse(st.snap).rows.length, 3);
  const server = st.server;
  L.undo();
  await flush();
  L.click('erase-no');
  await flush();
  assert.deepEqual(L.subjects(), ALL);
  offline(st);
  await advance(st, 1000);
  assert.deepEqual(L.subjects(), ALL);
  L.hide();
  L.show();
  await flush();
  assert.deepEqual(L.subjects(), ALL);
  // Once the server's bytes are adopted, a later record is drawn again.
  st.server = server;
  const elsewhere = async (name) => {
    L.hello();
    await flush();
    offline(st);
    st.idb.set('copy', rec(goodText((d) => { d.rows[1].subject = name; }), NOW));
    L.hello();
    await flush();
    st.server = server;
    return L.subjects()[1];
  };
  assert.equal(await elsewhere('Elsewhere'), 'Elsewhere');
  // The same with bytes that are new, not those already drawn.
  L.hello();
  await flush();
  await L.act(DINNER, 'Archive');
  await advance(st, 200);
  st.change((d) => { d.rows[0].subject = 'Moved on'; });
  assert.equal(await elsewhere('Elsewhere too'), 'Elsewhere too');
});

test('an Erase keeps what was asked for before it, and its Undo, and from its tap no toast says mail\'s words', async () => {
  // The toast on the screen, and its Undo.
  let st = acting();
  let L = await launched(st);
  await L.act(DINNER, 'Archive');
  await advance(st, 4000);
  assert.equal(L.toast(), 'Archived: Dinner Friday? | Undo');
  L.click('erase');
  assert.equal(L.toast(), 'Archived: Dinner Friday? | Undo');
  L.click('erase-yes');
  assert.equal(L.toast(), 'Archived | Undo');
  await advance(st, 5999);
  assert.equal(L.toast(), 'Archived | Undo');
  L.undo();
  await flush();
  assert.equal(L.toast(), 'Undid archive');
  assert.equal(sent(L).pop(), '/tag action=undo&id=ab1');
  assert.deepEqual(L.subjects(), []);

  // It stays no longer for that.
  st = acting();
  L = await launched(st);
  await L.act(DINNER, 'Archive');
  await advance(st, 4000);
  L.click('erase');
  L.click('erase-yes');
  await advance(st, 6000);
  assert.equal(L.toast(), null);

  // Writes out and waiting: both sent, each said without its subject.
  st = acting();
  L = await launched(st);
  const write = holdPost(st);
  await L.act(DINNER, 'Archive');
  await L.act(BUILD, 'Star');
  await advance(st, 200);
  L.click('erase');
  L.click('erase-yes');
  await flush();
  assert.equal(sent(L).length, 1);
  const said = [];
  const set = L.byId.status.replaceChildren;
  L.byId.status.replaceChildren = function (...a) { set.apply(this, a); said.push(a.map((c) => c.textContent).find(Boolean)); };
  await write.go();
  assert.deepEqual(said, ['Archived', 'Starred']);
  assert.equal(L.toast(), 'Starred | Undo');
  assert.equal(sent(L).length, 2);

  // One another page leaves meanwhile: its action's words, or nothing.
  const hand = async (text, entry) => {
    st.session.set('pneu:undo', JSON.stringify(entry ? [{ id: 'ab9', account: 'personal', thread: '0000000000000a1b', at: NOW, ...entry }] : []));
    st.session.set('pneu:flash', JSON.stringify({ text, at: st.clock, kind: '', undo: entry ? { id: 'ab9', until: st.clock + 6000 } : undefined }));
    L.hide();
    L.show();
    await flush();
    return L.toast();
  };
  assert.equal(await hand('Moved to trash: Dinner Friday?', { action: 'trash' }), 'Moved to trash | Undo');
  assert.equal(await hand('This thread goes to the Later list', { action: 'attention' }), 'This thread goes to the Later list | Undo');
  await advance(st, 6000);
  assert.equal(await hand('Opened dinner.example', null), null);

  // A handed toast already up, its entry gone: no words are left to it.
  st = acting();
  st.session.set('pneu:flash', JSON.stringify({ text: 'Archived: Dinner Friday?', at: NOW, kind: '' }));
  L = await launched(st);
  assert.equal(L.toast(), 'Archived: Dinner Friday?');
  L.click('erase');
  L.click('erase-yes');
  assert.equal(L.toast(), null);
});

test('an Erase closes a row\'s sheet at its tap', async () => {
  const st = acting();
  const L = await launched(st);
  await L.hold(DINNER);
  L.click('erase');
  L.click('erase-yes');
  assert.equal(L.dialog(), null);
  await flush();
  assert.equal(L.dialog(), null);
  assert.deepEqual(sent(L), []);
});

test('an Undo goes across a new worker\'s reload, without the subject, and only with its entry kept', async () => {
  const st = acting();
  const L = await launched(st);
  const write = holdPost(st);
  await L.act(DINNER, 'Archive');
  await advance(st, 200);
  L.controllerchange();
  const before = st.clock;
  await write.go();
  assert.deepEqual(L.moves, ['reload']);
  assert.deepEqual(JSON.parse(st.session.get('pneu:flash')), { text: 'Archived', at: before, kind: '', undo: { id: 'ab1', until: before + 10000 } });
  // The document that takes its place.
  st.timers = [];
  st.clock += 3000;
  const K = await launched(st);
  assert.equal(K.toast(), 'Archived | Undo');
  assert.deepEqual(K.subjects(), [BUILD, MANY, OLD]);
  await advance(st, 6999);
  assert.equal(K.toast(), 'Archived | Undo');
  K.undo();
  await flush();
  assert.equal(K.toast(), 'Undid archive');
  assert.equal(sent(K).pop(), '/tag action=undo&id=ab1');
  await advance(st, 1000);
  assert.deepEqual(K.subjects(), ALL);

  // No entry in the tab, or no Undo showing: nothing is handed on.
  for (const how of ['entry gone', 'time up']) {
    const b = acting();
    const M1 = await launched(b);
    await M1.act(DINNER, 'Archive');
    await advance(b, 200);
    if (how === 'entry gone') b.session.delete('pneu:undo');
    else b.clock += 10000;
    M1.controllerchange();
    assert.deepEqual(M1.moves, ['reload'], how);
    assert.equal(b.session.has('pneu:flash'), false, how);
  }
});

test('an undo entry says how the row was, as the online list\'s does', async () => {
  const st = acting();
  const L = await launched(st);
  const prevs = () => JSON.parse(st.session.get('pneu:undo')).map((e) => e.prev);
  await L.act(DINNER, 'Mark read');
  await flush();
  await L.act(DINNER, 'Unstar');
  await L.act(BUILD, 'Star');
  await flush();
  assert.deepEqual(prevs(), [{ unread: true, flagged: true }, { unread: false, flagged: true }, { unread: false, flagged: false }]);
});

test('a locked write\'s retry, its wait and its first answer are within the one 40 seconds', async () => {
  const locked = { ...tagBody({ ok: false, status: 503, error: 'locked' }), retry: '3' };
  let st = acting();
  let L = await launched(st);
  let n = 0;
  st.hooks.post = () => (n++ ? never() : locked);
  await L.act(DINNER, 'Archive');
  await advance(st, 39999);
  assert.equal(sent(L).length, 2);
  assert.deepEqual(L.subjects(), [BUILD, MANY, OLD]);
  await advance(st, 1);
  assert.equal(L.toast(), '! Archive may have partly applied; the list is refreshed.');
  assert.deepEqual(L.subjects(), ALL);

  // Locked with a second to go: the wait ends with the time, nothing more
  // is sent, and nothing was written.
  st = acting();
  L = await launched(st);
  const d = deferred();
  st.hooks.post = () => d.promise.then(() => locked);
  await L.act(DINNER, 'Archive');
  await advance(st, 39000);
  d.resolve();
  await advance(st, 1000);
  assert.equal(L.toast(), '! Archive failed: locked');
  await advance(st, 60000);
  assert.equal(sent(L).length, 1);
});

test('an Erase that fails draws what was owed under its question', async () => {
  const st = acting();
  const L = await launched(st);
  const write = holdPost(st, true);
  st.hooks.post = once(() => new Promise((r) => { write.refuse = () => { r(tagBody({ ok: false, error: 'notmuch failed' })); return flush(); }; }));
  await L.act(DINNER, 'Archive');
  await advance(st, 200);
  L.click('erase');
  await write.refuse();
  assert.deepEqual(L.subjects(), [BUILD, MANY, OLD]);
  st.hooks.tx = (mode, ops) => (ops.some((o) => o[0] === 'delete') ? 'fail' : undefined);
  L.click('erase-yes');
  await flush();
  assert.equal(L.text('note'), "The saved copy couldn't be erased.");
  assert.deepEqual(L.subjects(), ALL);
});

test('the check-in\'s hash vouches for the bytes drawn, whatever their fetch or the store does', async () => {
  // A partial, whose snapshot isn't sent again.
  let st = acting({ snap: null });
  st.change((d) => { d.failed = ['work']; d.rows = d.rows.filter((r) => r.account !== 'work'); });
  let L = await launched(st);
  const noSnapshot = () => {
    const server = st.server;
    st.server = (s, url, init) => (url === '/phone/snapshot' ? 'throw' : server(s, url, init));
  };
  noSnapshot();
  L.hide();
  L.show();
  await flush();
  assert.equal(L.snapshots(), 2);
  await L.hold(DINNER);
  assert.equal(L.sheet().note, '');
  assert.equal(L.copy(), null);
  assert.equal(st.idb.has('copy'), false);

  // Rows the store wouldn't take, over an older copy it holds.
  const old = rec(goodText((d) => { d.rows[1].subject = 'Older'; }), NOW - 60000);
  st = acting({ idb: new Map([['reset', M], ['copy', old]]) });
  st.hooks.tx = (mode, ops) => (ops.some((o) => o[0] === 'put' && o[1] === 'copy') ? 'fail' : undefined);
  L = await launched(st);
  assert.deepEqual(L.subjects(), ALL);
  noSnapshot();
  L.hide();
  L.show();
  await flush();
  assert.deepEqual(L.subjects(), ALL);
  await L.hold(DINNER);
  assert.equal(L.sheet().note, '');
  assert.equal(L.copy(), 'proved');
  assert.deepEqual(st.idb.get('copy'), old);
  L.tap('Cancel');
  // Another window's later record is another matter: it landed last.
  st.hooks.tx = undefined;
  st.idb.set('copy', rec(goodText((d) => { d.rows[1].subject = 'Elsewhere'; }), NOW));
  offline(st);
  L.hello();
  await flush();
  assert.equal(L.subjects()[1], 'Elsewhere');

  // Bytes waiting under a hold: theirs too.
  st = acting({ snap: null });
  const partial = (subject) => st.change((d) => { Object.assign(d, goodDoc()); d.failed = ['work']; d.rows = d.rows.filter((r) => r.account !== 'work'); d.rows[0].subject = subject; });
  partial(DINNER);
  L = await launched(st);
  await L.hold(OLD);
  partial('Moved on');
  L.hello();
  await flush();
  noSnapshot();
  L.hide();
  L.show();
  await flush();
  L.tap('Cancel');
  await flush();
  assert.equal(L.subjects()[0], 'Moved on');
  await L.hold('Moved on');
  assert.equal(L.sheet().note, '');
});

test('another window\'s event is weighed at once though a write is out; one that may be this page\'s own waits for that write alone', async () => {
  for (const refused of [false, true]) {
    const st = acting();
    if (refused) st.hooks.session = () => 'fail';
    const L = await launched(st);
    await L.act(DINNER, 'Archive');
    await advance(st, 200);
    const write = holdPost(st, true);
    await L.act(BUILD, 'Star');
    await flush();
    L.stream().say('view', { epoch: 'e1', gen: 9, from: '', threads: A1B });
    assert.equal(L.toast(), 'Changed elsewhere · Undo takes yours back anyway | Undo', String(refused));
    L.undo();
    await write.go();
    assert.equal(sent(L).pop(), '/tag action=undo&id=ab1', String(refused));
  }
  // On the very thread the write is on: the desk's names its window.
  for (const [from, at] of [['w2', 'at once'], ['', 'at the write\'s end']]) {
    const st = acting();
    const L = await launched(st);
    await L.act(DINNER, 'Unstar');
    await flush();
    const write = holdPost(st, true);
    await L.act(DINNER, 'Mark read');
    const last = holdRest(st);
    await L.act(BUILD, 'Star');
    await flush();
    L.stream().say('view', { epoch: 'e1', gen: 9, from, threads: A1B });
    const changed = 'Changed elsewhere · Undo takes yours back anyway | Undo';
    assert.equal(L.toast(), from ? changed : 'Unstarred: Dinner Friday? | Undo', at);
    await write.go();
    // Its end weighs it against its own entry too, the third write still out.
    assert.deepEqual(JSON.parse(st.session.get('pneu:undo')).map((e) => !!e.conflict), [true, true], at);
    assert.equal(L.toast(), changed, at);
    await last.go();
  }
  // A rule may reach any thread of its account, and none of another's.
  const st = acting();
  withPreview(st);
  const L = await launched(st);
  await L.act(BUILD, 'Star');
  await flush();
  const write = holdPost(st, true);
  await L.act(DINNER, 'Attention…');
  await flush();
  L.frame();
  L.frame();
  L.tap('Noise');
  await flush();
  const e = st.gen;
  L.stream().say('view', { epoch: 'e1', gen: e, from: '', threads: [{ account: 'personal', thread: '00000000000000ff' }, { account: 'work', thread: goodDoc().rows[1].thread }] });
  assert.equal(L.toast(), 'Starred: [pneu] build passed | Undo');
  await write.go();
  assert.equal(JSON.parse(st.session.get('pneu:undo'))[0].conflict, undefined);
});

// holdRest holds every POST after the one already held: {go()}.
function holdRest(st) {
  const first = st.hooks.post, d = deferred();
  st.hooks.post = (url, form) => {
    const h = first(url, form);
    return h !== undefined ? h : d.promise.then(() => st.apply(url, form));
  };
  return { go: () => { d.resolve(); return flush(); } };
}

test('a retire that waits for a finger moves when the page hides, or comes back, and the minute says nothing more', async () => {
  let st = acting();
  let L = await launched(st);
  L.touch('touchstart', 1);
  st.mark = OTHER;
  L.hello();
  await flush();
  assert.deepEqual(L.moves, []);
  L.hide();
  await flush();
  assertRetired(st, L);

  // A browser drops a move made as the page hides; one brought back whole
  // makes it again, once it is in sight.
  L.pageshow(true);
  assert.deepEqual(L.moves, ['replace /']);
  L.show();
  assert.deepEqual(L.moves, ['replace /', 'replace /']);

  // The minute's timer, started while the page showed, or by its return.
  const minute = () => st.timers.filter((t) => t.due - st.clock > 40000);
  st = acting();
  L = await launched(st);
  assert.equal(minute().length, 1);
  L.touch('touchstart', 1);
  st.mark = OTHER;
  L.hello();
  await flush();
  assert.deepEqual(minute(), []);
  st = acting();
  L = await launched(st);
  L.hide();
  await advance(st, 60000);
  L.touch('touchstart', 1);
  st.mark = OTHER;
  L.hello();
  await flush();
  L.show();
  assert.deepEqual(minute(), []);
});

test('a shared file that didn\'t load leaves the launch to the static fallback', async () => {
  for (const omit of SHARED) {
    const st = acting();
    const L = launch(st, { omit });
    await flush();
    L.frame();
    await flush();
    assert.equal(L.attrs.has('data-admitted'), false, omit);
    assert.deepEqual([L.fetches, L.idbOpens, L.sw], [[], 0, []], omit);
  }
});

test('a check-in asked for before the first has gone out is that one; after, another follows', async () => {
  // The store's digest holds the launch's, its stream open.
  let st = acting({ idb: new Map([['reset', M], ['copy', rec(goodText(), NOW - 60000)]]) });
  let d = deferred();
  let L = await launched(st);
  assert.equal(L.checkins(), 1);
  st.hooks.digest = once(() => d.promise);
  L.hide();
  L.show();
  L.pageshow(true);
  L.hello();
  await flush();
  assert.equal(L.checkins(), 1);
  const check = holdFetch(st, '/phone/checkin');
  d.resolve();
  await flush();
  assert.equal(L.checkins(), 2);
  L.hello();
  L.hello();
  await check.go();
  assert.equal(L.checkins(), 3);

  // One begun before the page went hidden, and gone out since it came
  // back, speaks to the return.
  st = acting({ idb: new Map([['reset', M], ['copy', rec(goodText(), NOW - 60000)]]) });
  L = await launched(st);
  d = deferred();
  st.hooks.digest = once(() => d.promise);
  L.hello();
  await flush();
  L.hide();
  L.show();
  d.resolve();
  await flush();
  assert.equal(L.checkins(), 2);
  await L.hold(DINNER);
  assert.equal(L.sheet().note, '');
});

test('a row refuses for the accounts the server couldn\'t read while the complete copy stays drawn, and only then', async () => {
  const s = (over) => ({ erased: false, vouched: false, checking: true, lacks: ['work', 'home'], ...over });
  const lacks = "The server couldn't read work, home, so this list isn't checked.";
  assert.equal(A.cannot(s({ erased: true }), true, 'big'), "This phone's copy was erased: reopen pneu to act on mail.");
  assert.equal(A.cannot(s({}), true, 'big'), lacks);
  assert.equal(A.cannot(s({ checking: false }), true, 'big'), lacks);
  assert.equal(A.cannot(s({ vouched: true }), true, 'big'), 'big');

  const st = acting({ idb: new Map([['reset', M], ['copy', rec(goodText(), NOW - 60000)]]) });
  st.change((d) => { d.failed = ['work']; d.rows = d.rows.filter((r) => r.account !== 'work'); });
  const L = await launched(st);
  assert.deepEqual(L.subjects(), ALL);
  await L.hold(DINNER);
  assert.deepEqual(L.sheet(), { title: DINNER, note: "The server couldn't read work, so this list isn't checked.", items: [] });
  L.tap('Cancel');
  // A return that reaches no server has its own reason.
  offline(st);
  L.hide();
  L.show();
  await flush();
  await L.hold(DINNER);
  assert.equal(L.sheet().note, 'Not checked with the server: it needs a connection.');

  // A partial drawn, and another waiting under the sheet: what is drawn
  // is no complete copy, and the accounts aren't why.
  const b = acting({ snap: null });
  const partial = (subject) => b.change((d) => { Object.assign(d, goodDoc()); d.failed = ['work']; d.rows = d.rows.filter((r) => r.account !== 'work'); d.rows[0].subject = subject; });
  partial(DINNER);
  const K = await launched(b);
  await K.hold(OLD);
  partial('Moved on');
  K.hide();
  K.show();
  await flush();
  assert.equal(K.text('note'), "Couldn't read work.");
  assert.equal(K.sheet().note, 'Not checked with the server: it needs a connection.');
});

// ---- what the second review of 3a found ---------------------------------------------

// suspended is ms with no timer run, as iOS leaves a page: then every one
// overdue, in the order of its time, the clock already past them all.
async function suspended(st, ms) {
  st.clock += ms;
  for (;;) {
    await flush();
    st.timers.sort((a, b) => a.due - b.due || a.id - b.id);
    if (!st.timers[0] || st.timers[0].due > st.clock) return;
    st.timers.shift().f();
  }
}
const without = (st, url) => {
  const server = st.server;
  st.server = (s, u, init) => (u === url ? 'throw' : server(s, u, init));
  return () => { st.server = server; };
};
const elsewhereText = (name) => goodText((d) => { d.rows[1].subject = name; });

test('a record older than what was shown stays so, whatever vouched for the rows, until the store holds other bytes', async () => {
  const st = acting();
  const L = await launched(st);
  await L.act(DINNER, 'Archive');
  await advance(st, 200);
  L.click('erase');
  await advance(st, 800);
  const old = st.idb.get('copy');
  assert.equal(JSON.parse(old.text).rows.length, 3);
  L.undo();
  await flush();
  L.click('erase-no');
  await flush();
  // The check-in answers the drawn bytes' own sum; nothing more comes.
  const back = without(st, '/phone/snapshot');
  await advance(st, 1000);
  assert.equal(L.copy(), 'proved');
  assert.deepEqual(st.idb.get('copy'), old);
  offline(st);
  for (const again of ['', 'renewed elsewhere']) {
    if (again) st.idb.set('copy', { ...old, proved: st.clock });
    L.hide();
    L.show();
    await flush();
    assert.deepEqual(L.subjects(), ALL, again);
  }
  // A read that fails forgets nothing, though the server speaks again.
  back();
  without(st, '/phone/snapshot');
  st.hooks.open = () => 'fail';
  L.hello();
  await flush();
  assert.equal(L.copy(), 'proved');
  st.hooks.open = undefined;
  offline(st);
  L.hello();
  await flush();
  assert.deepEqual(L.subjects(), ALL);
  // Other bytes are drawn, and then those once older too: they came last.
  st.idb.set('copy', rec(elsewhereText('Elsewhere'), st.clock));
  L.hello();
  await flush();
  assert.equal(L.subjects()[1], 'Elsewhere');
  st.idb.set('copy', { ...old, proved: st.clock });
  L.hello();
  await flush();
  assert.deepEqual(L.subjects(), [BUILD, MANY, OLD]);
});

test('a record passed over for bytes that wait is older than they are once the server says theirs', async () => {
  const st = acting();
  const L = await launched(st);
  await L.act(DINNER, 'Archive');
  await advance(st, 200);
  await L.hold(OLD);
  st.change((d) => { d.rows[0].subject = 'Moved on'; });
  await advance(st, 1000);
  st.idb.set('copy', rec(elsewhereText('Elsewhere'), st.clock));
  without(st, '/phone/snapshot');
  L.hello();
  await flush();
  L.tap('Cancel');
  await flush();
  assert.deepEqual(L.subjects(), ['Moved on', MANY, OLD]);
  offline(st);
  L.hide();
  L.show();
  await flush();
  assert.deepEqual(L.subjects(), ['Moved on', MANY, OLD]);
});

test('rows the store refused: the record under them stays older until another window\'s erase', async () => {
  const old = rec(elsewhereText('Older'), NOW - 60000);
  const st = acting({ idb: new Map([['reset', M], ['copy', old]]) });
  st.hooks.tx = (mode, ops) => (ops.some((o) => o[0] === 'put' && o[1] === 'copy') ? 'fail' : undefined);
  const L = await launched(st);
  assert.deepEqual(L.subjects(), ALL);
  offline(st);
  L.hello();
  await flush();
  assert.deepEqual(L.subjects(), ALL);
  st.idb.set('erase', 7);
  L.hello();
  await flush();
  assert.equal(L.subjects()[1], 'Older');
  // Newer rows that wait, refused by the store as well, aren't dropped for
  // the record of those drawn.
  const b = acting();
  const K = await launched(b);
  b.hooks.tx = st.hooks.tx;
  K.touch('touchstart', 1);
  b.change((d) => { d.rows[1].subject = 'Moved on'; });
  K.hello();
  await flush();
  offline(b);
  K.hello();
  await flush();
  K.touch('touchend', 0);
  await advance(b, 100);
  assert.equal(K.subjects()[1], 'Moved on');
});

test('a retry overdue when a suspended page wakes past the 40 seconds isn\'t sent', async () => {
  for (const [away, want] of [[39999, 2], [40000, 1]]) {
    const st = acting();
    const L = await launched(st);
    st.hooks.post = () => ({ ...tagBody({ ok: false, status: 503, error: 'locked' }), retry: '3' });
    await L.act(DINNER, 'Archive');
    await flush();
    await suspended(st, away);
    assert.equal(sent(L).length, want, String(away));
    assert.equal(L.toast(), '! Archive failed: locked');
  }
});

test('a return that finds a refresh reading the store reads it again before the one check-in goes out', async () => {
  const st = acting();
  const L = await launched(st);
  const n = L.checkins();
  const d = deferred();
  st.hooks.digest = once(() => d.promise);
  L.hello();
  await flush();
  L.hide();
  st.idb.delete('copy');
  st.idb.set('erase', 7);
  offline(st);
  L.show();
  L.pageshow(true);
  const made = L.created.length;
  d.resolve();
  await flush();
  assert.deepEqual(L.rows(), []);
  assert.equal(L.copy(), null);
  assert.equal(L.created.slice(made).includes('li'), false, 'the erased rows were built again');
  assert.equal(L.checkins(), n + 1);

  // A read begun since the page hid is no return's own either.
  const b = acting();
  const K = await launched(b);
  const held = deferred();
  K.hide();
  b.hooks.digest = once(() => held.promise);
  K.hello();
  await flush();
  b.idb.delete('copy');
  b.idb.set('erase', 7);
  offline(b);
  K.show();
  held.resolve();
  await flush();
  assert.deepEqual(K.rows(), []);
});

// partialOf is the server's Inbox with work unreadable.
const partialOf = (st, subject = DINNER) => st.change((d) => {
  Object.assign(d, goodDoc());
  d.failed = ['work'];
  d.rows = d.rows.filter((r) => r.account !== 'work');
  d.rows[0].subject = subject;
});

test('a complete copy that waits outlives the server\'s word for the partial drawn', async () => {
  for (const end of ['online', 'offline']) {
    const st = acting({ snap: null });
    partialOf(st);
    const L = await launched(st);
    const some = L.subjects();
    assert.ok(some.length < ALL.length);
    L.touch('touchstart', 1);
    st.change((d) => { Object.assign(d, goodDoc()); });
    L.hello();
    await flush();
    assert.equal(st.idb.get('copy').text, st.snap);
    partialOf(st);
    L.hello();
    await flush();
    assert.deepEqual(L.subjects(), some);
    if (end === 'online') {
      L.touch('touchend', 0);
      await advance(st, 100);
    } else {
      offline(st);
      L.hide();
      L.show();
    }
    await flush();
    assert.deepEqual(L.subjects(), ALL, end);
    assert.equal(L.shown('erase'), true, end);
    // Drawn, it isn't the server's last word: a check-in is owed.
    const n = L.checkins();
    await advance(st, 1000);
    assert.equal(L.checkins(), n + (end === 'online' ? 1 : 0), end);
    offline(st);
    L.hide();
    L.show();
    await flush();
    assert.deepEqual(L.subjects(), ALL, end);
  }
  // A partial that waits is what the server has gone back on.
  const st = acting({ snap: null });
  partialOf(st);
  const L = await launched(st);
  L.touch('touchstart', 1);
  partialOf(st, 'Moved on');
  L.hello();
  await flush();
  partialOf(st);
  L.hello();
  await flush();
  L.touch('touchend', 0);
  await advance(st, 100);
  assert.equal(L.subjects()[0], DINNER);
});

test('what is drawn is never left unreconciled with nothing owed: another window\'s store, with a write or none', async () => {
  for (const wrote of [true, false]) {
    const st = acting();
    const L = await launched(st);
    if (wrote) {
      await L.act(DINNER, 'Archive');
      await advance(st, 200);
      L.undo();
      await flush();
    }
    st.change((d) => { d.rows[1].subject = 'Moved on'; });
    const snap = holdFetch(st, '/phone/snapshot');
    if (wrote) await advance(st, 1000);
    else L.hello();
    await flush();
    st.idb.set('copy', rec(elsewhereText('Elsewhere'), st.clock));
    await snap.go();
    assert.equal(L.subjects()[1], wrote ? BUILD : 'Elsewhere');
    const n = L.checkins();
    await advance(st, 1000);
    assert.equal(L.checkins(), n + 1);
    assert.equal(L.subjects()[1], 'Moved on');
    assert.deepEqual([L.copy(), L.sync()], ['proved', 'ok']);
    await advance(st, 300000);
    assert.equal(L.checkins(), n + 1);
  }
});

test('a check-in owed comes again, further apart up to a minute, while the page shows and the server answers', async () => {
  const st = acting();
  const L = await launched(st);
  await L.act(DINNER, 'Archive');
  await advance(st, 200);
  const whole = JSON.parse(st.snap);
  partialOf(st);
  const from = st.clock, at = [];
  let n = L.checkins();
  for (let i = 0; i < 250; i++) {
    await advance(st, 800);
    if (L.checkins() > n) at.push(Math.round((st.clock - from) / 1000));
    n = L.checkins();
  }
  assert.deepEqual(at.slice(1).map((t, i) => t - at[i]).filter((g) => g > 61), []);
  assert.ok(at.length >= 7 && at.length <= 10, at.join(' '));
  assert.deepEqual(L.subjects(), [BUILD, MANY, OLD]);
  // Hidden, none; and none once the server can't be reached, until a return.
  L.hide();
  await advance(st, 60000);
  n = L.checkins();
  await advance(st, 300000);
  assert.equal(L.checkins(), n);
  const server = st.server;
  offline(st);
  L.show();
  await flush();
  await advance(st, 300000);
  assert.equal(L.checkins(), n + 1);
  st.server = server;
  st.change((d) => { Object.assign(d, whole); });
  L.hello();
  await flush();
  assert.deepEqual([L.copy(), L.sync()], ['proved', 'ok']);
  n = L.checkins();
  await advance(st, 300000);
  assert.equal(L.checkins(), n);

  // The next one owed is a second away again: here the write's own check-in
  // is answered by nothing of pneu's, the rows proved before it.
  st.server = (s, url, init) => (url === '/phone/checkin' ? answer(502, 'text/plain', '', { instance: null }) : server(s, url, init));
  await L.act(BUILD, 'Archive');
  await advance(st, 1200);
  assert.equal(L.checkins(), n + 1);
  assert.deepEqual([L.copy(), L.sync()], ['proved', 'failed']);
  st.server = server;
  await advance(st, 1000);
  assert.equal(L.checkins(), n + 2);
  assert.deepEqual([L.copy(), L.sync()], ['proved', 'ok']);
});

test('nothing more is owed once the server\'s bytes wait under a hold, nor after an Erase', async () => {
  let st = acting();
  let L = await launched(st);
  await L.hold(OLD);
  st.change((d) => { d.rows[1].subject = 'Moved on'; });
  L.hello();
  await flush();
  let n = L.checkins();
  await advance(st, 300000);
  assert.deepEqual([L.checkins(), L.subjects()], [n, ALL]);
  L.tap('Cancel');
  await flush();
  assert.equal(L.subjects()[1], 'Moved on');

  for (const how of ['done', 'fail']) {
    st = acting();
    L = await launched(st);
    await L.act(DINNER, 'Archive');
    await advance(st, 200);
    L.click('erase');
    if (how === 'fail') st.hooks.tx = (mode, ops) => (ops.some((o) => o[0] === 'delete') ? 'fail' : undefined);
    L.click('erase-yes');
    await advance(st, 1000);
    n = L.checkins();
    await advance(st, 300000);
    assert.equal(L.checkins(), n, how);
  }
});

test('a page brought back on its way out leaves the toast in hand for the document that follows', async () => {
  const st = acting();
  const L = await launched(st);
  await L.act(DINNER, 'Archive');
  await advance(st, 200);
  L.touch('touchstart', 1);
  L.controllerchange();
  L.touch('touchcancel', 0);
  assert.deepEqual(L.moves, ['reload']);
  L.hide();
  L.pageshow(true);
  L.show();
  await flush();
  assert.deepEqual(L.moves, ['reload', 'reload']);
  assert.equal(L.toast(), null);
  st.timers = [];
  const K = await launched(st);
  assert.equal(K.toast(), 'Archived | Undo');

  // A launch that is to reload before its first frame takes none either.
  const b = acting();
  const F = launch(b);
  await flush();
  b.session.set('pneu:flash', JSON.stringify({ text: 'Archived', at: NOW, kind: '', undo: { id: 'ab9', until: NOW + 6000 } }));
  F.controllerchange();
  F.frame();
  await flush();
  assert.deepEqual(F.moves, ['reload']);
  assert.equal(b.session.has('pneu:flash'), true);
});

test('an undo entry\'s row is the one its write was sent on: a write refused before it changed nothing', async () => {
  for (const refused of [true, false]) {
    const st = acting();
    const L = await launched(st);
    const d = deferred();
    st.hooks.post = once((url, form) => d.promise.then(() => (refused ? tagBody({ ok: false, error: 'notmuch failed' }) : st.apply(url, form))));
    for (const act of ['Mark read', 'Unstar', 'Mark unread']) {
      await L.act(DINNER, act);
      await flush();
    }
    d.resolve();
    await flush();
    const prevs = JSON.parse(st.session.get('pneu:undo')).map((e) => [e.action, e.prev]);
    assert.deepEqual(prevs.slice(-2), [['unstar', { unread: refused, flagged: true }], ['unread', { unread: refused, flagged: false }]]);
  }
});

// ---- rules no test held ------------------------------------------------------------

test('after a retire nothing of the actions goes on: no retry, stream, sync, stored entry, toast or chooser', async () => {
  const locked = { ...tagBody({ ok: false, status: 503, error: 'locked' }), retry: '3' };
  // A finger holds the page there, as the move to / would end it.
  const retired = async (st, L) => {
    L.touch('touchstart', 1);
    st.mark = OTHER;
    L.hello();
    await flush();
    assert.deepEqual(L.byId.rows.children, []);
    assert.equal(st.idb.has('reset'), false);
  };
  // A locked write waiting out its Retry-After.
  let st = acting();
  let L = await launched(st);
  st.hooks.post = (url) => (url === '/tag' ? locked : undefined);
  await L.act(DINNER, 'Archive');
  await flush();
  assert.equal(L.toast(), 'Mail database busy, retrying…');
  await retired(st, L);
  assert.equal(L.toast(), null);
  await advance(st, 10000);
  assert.equal(sent(L).filter((p) => p.startsWith('/tag')).length, 1);
  assert.equal(L.toast(), null);

  // A return, its hello and a view event.
  const n = L.fetches.length;
  L.hide();
  L.touch('touchstart', 1);
  L.show();
  L.pageshow(true);
  assert.equal(L.streams.length, 1);
  assert.equal(L.stream().closed, true);
  L.hello();
  L.stream().say('view', { epoch: 'e1', gen: 9, from: '', threads: A1B });
  await advance(st, 30000);
  assert.equal(L.fetches.length, n);
  assert.deepEqual([...st.session], []);

  // A write answered since, an undo entry in the tab (another page's) and
  // a sync's answer still on its way: nothing is stored or said.
  st = acting();
  L = await launched(st);
  const sync = deferred(), write = deferred();
  st.hooks.post = (url, form) => {
    const a = st.apply(url, form);
    return (url === '/sync' ? sync : write).promise.then(() => a);
  };
  L.hello();
  await flush();
  assert.deepEqual(sent(L), ['/sync ']);
  await L.act(DINNER, 'Archive');
  await advance(st, 200);
  await retired(st, L);
  const theirs = JSON.stringify([{ id: 'ff9', action: 'trash', account: 'personal', thread: '0000000000000a1b', at: NOW, epoch: 'e1', gen: 1 }]);
  st.session.set('pneu:undo', theirs);
  sync.resolve();
  write.resolve();
  L.stream().say('view', { epoch: 'e1', gen: 9, from: 'w2', threads: A1B });
  await advance(st, 30000);
  assert.deepEqual([...st.session], [['pneu:undo', theirs]]);
  assert.equal(L.toast(), null);

  // The chooser.
  st = acting();
  withPreview(st);
  L = await launched(st);
  await L.act(DINNER, 'Attention…');
  await flush();
  assert.notEqual(L.dialog(), null);
  await retired(st, L);
  assert.equal(L.dialog(), null);
});

test('a sync owed for later isn\'t asked for once retired', async () => {
  const st = acting();
  const L = await launched(st);
  st.hooks.post = (url) => (url === '/sync' ? tagBody({ ok: true, queued: [], wait: 5 }) : undefined);
  L.hello();
  await flush();
  assert.deepEqual(sent(L), ['/sync ']);
  L.touch('touchstart', 1);
  st.mark = OTHER;
  L.hello();
  await advance(st, 20000);
  assert.deepEqual(sent(L), ['/sync ']);

  // Nor the launch's own, its stream's first hello coming after.
  const b = acting({ mark: OTHER });
  const K = launch(b);
  await flush();
  K.touch('touchstart', 1);
  K.frame();
  await flush();
  assert.equal(K.streams.length, 1);
  K.hello();
  await flush();
  assert.deepEqual(sent(K), []);
  assert.deepEqual([...b.session], []);
});

test('a chooser\'s rule refuses as its level does when the row isn\'t what it was opened on', async () => {
  const st = acting();
  withPreview(st);
  const L = await launched(st);
  await L.act(DINNER, 'Attention…');
  await flush();
  L.frame();
  L.frame();
  st.idb.delete('copy');
  st.idb.set('erase', 7);
  st.change((d) => { d.rows[0].ids = ['a9@x.example']; d.rows[0].msg = 'a9@x.example'; });
  L.hello();
  await flush();
  L.tap('Noise');
  await flush();
  assert.equal(L.toast(), '! The list changed: nothing done');
  assert.deepEqual(sent(L), ['/sync ']);
});

test('the Undo of a toast since replaced does nothing, nor one with no entry, nor a sweep\'s', async () => {
  let st = acting();
  let L = await launched(st);
  await L.act(DINNER, 'Archive');
  await advance(st, 200);
  const old = L.byId.status.children.find((c) => c.is('button.undo'));
  await L.act(BUILD, 'Star');
  await flush();
  const n = sent(L).length;
  old.click();
  await flush();
  assert.equal(sent(L).length, n);
  assert.equal(L.toast(), 'Starred: [pneu] build passed | Undo');

  for (const entries of [[], [{ id: 'ab9', action: 'archive', account: 'personal', thread: '0000000000000a1b', at: NOW, sweep: [{ id: 'ab9', account: 'personal' }] }]]) {
    st = acting();
    L = launch(st);
    await flush();
    st.session.set('pneu:flash', JSON.stringify({ text: 'Archived', at: NOW, kind: '', undo: { id: 'ab9', until: NOW + 6000 } }));
    L.frame();
    await flush();
    assert.equal(L.toast(), 'Archived | Undo');
    // Another page's stack, since the toast was taken.
    st.session.set('pneu:undo', JSON.stringify(entries));
    L.undo();
    await flush();
    assert.equal(L.toast(), 'Nothing to undo');
    assert.deepEqual(sent(L), []);
  }
});

test('an answer that isn\'t basic, or isn\'t JSON by its type, is unknown; locked is tried again only under 503', async () => {
  const ok = '{"ok":true,"id":"ab1"}';
  for (const [name, a] of [
    ['opaque', answer(200, 'application/json', ok, { type: 'opaqueredirect' })], ['cors', answer(200, 'application/json', ok, { type: 'cors' })],
    ['text', answer(200, 'text/plain', ok)], ['no type', answer(200, null, ok)],
  ]) {
    const st = acting();
    const L = await launched(st);
    st.hooks.post = () => a;
    await L.act(DINNER, 'Archive');
    await advance(st, 200);
    assert.equal(L.toast(), '! Archive may have partly applied; the list is refreshed.', name);
    assert.deepEqual(L.subjects(), ALL, name);
  }
  for (const status of [500, 409]) {
    const st = acting();
    const L = await launched(st);
    st.hooks.post = () => ({ ...tagBody({ ok: false, status, error: 'locked' }), retry: '1' });
    await L.act(DINNER, 'Archive');
    await advance(st, 5000);
    assert.equal(sent(L).length, 1, String(status));
    assert.equal(L.toast(), '! Archive failed: locked', String(status));
  }
});

test('hiding lets every finger go: what it held is drawn', async () => {
  const st = acting();
  const L = await launched(st);
  L.touch('touchstart', 2);
  st.change((d) => { d.rows[1].subject = 'Moved on'; });
  L.hello();
  await flush();
  assert.deepEqual(L.subjects(), ALL);
  L.hide();
  await flush();
  assert.equal(L.subjects()[1], 'Moved on');
});

// The two looks nothing the page does can reach, since the sheet closes or
// is replaced first, asked of what the scripts hand each other.
test('a row still stands only with the ids it had', async () => {
  let page = null;
  globalThis.pneuTakesPage = (p) => { page = p; };
  const actSrc = ACT_SRC + '\nvar pneuAct = (function (real) { return { start: function (p) { pneuTakesPage(p); return real.start(p); } }; })(pneuAct);';
  const L = await launched(acting(), { actSrc });
  delete globalThis.pneuTakesPage;
  const row = page.rows()[0].row;
  assert.equal(L.subjects().includes(row.subject), true);
  assert.equal(page.stands(row), true);
  assert.equal(page.stands({ ...row, ids: row.ids.slice(1) }), false);
  assert.equal(page.stands({ ...row, rest: [] }), false);
  assert.equal(page.stands({ ...row, account: 'work' }), false);
});

test('the pick looks again at whether the row may act', () => {
  const T = require('./static/triage.js'), R = require('./static/resume.js');
  const row = goodDoc().rows[0], li = { getAttribute: () => null };
  let state, stands, open, asked, hold, words;
  const status = { setAttribute() {} };
  const was = { window: globalThis.window, document: globalThis.document };
  globalThis.document = { createElement: () => ({ setAttribute() {}, addEventListener() {} }) };
  globalThis.window = { addEventListener() {}, Pneu: { triage: T, resume: R, attn: {}, toast: { iconOf: () => '', show(box, o) { words = o.text; } }, touch: { ...touchJS, pulling: () => ({ end() {}, far: () => 0, popped: () => false }),
    swiping(_, sel, f) { hold = f; return { on: () => false, cancel() {}, away() {} }; }, dialing: () => ({ on: () => false, cancel() {} }), armed() {}, rowActions: () => [], sheet(o) { open = o; return { close() {} }; }, active: () => false,
  } } };
  try {
    const dialog = () => ({ open: false, querySelector: () => dialog(), addEventListener() {} });
    A.start({ els: { rows: {}, status, views: dialog(), find: dialog(), toViews: dialog(), toFind: dialog(), toCompose: dialog(), navMark: { children: [{}] }, ink: {} }, rows: () => [{ li, row }], stands: () => stands, state: () => state, mark() {}, unmark() {}, asked() { asked++; },
      ended() {}, ease() {}, checkIn() {} });
    for (const [s, there, want] of [
      [{ erased: true, vouched: true }, true, "This phone's copy was erased: reopen pneu to act on mail."],
      [{ vouched: false, checking: true }, true, 'Checking with the server…'],
      [{ vouched: true }, false, 'The list changed: nothing done'],
    ]) {
      [state, stands, asked, words] = [{ vouched: true }, true, 0, ''];
      hold(li);
      [state, stands] = [s, there];
      open.pick('archive');
      assert.deepEqual([asked, words], [0, want]);
    }
  } finally {
    for (const k of Object.keys(was)) {
      if (was[k] === undefined) delete globalThis[k];
      else globalThis[k] = was[k];
    }
  }
});

// ---- to a thread and Back (docs/phone-local.md "As built: 3b") ------------------

const urls = (st) => st.doc.rows.map((r) => r.url);
// stored puts the Inbox in the phone's store, proved a minute ago.
const stored = (st) => st.idb.set('copy', rec(goodText(), NOW - 60000));
const handoff = (st) => JSON.parse(st.session.get('pneu:from') ?? 'null');
const SAVING = 'Still saving. Try again in a moment.';
const NO_THREAD = '! This thread needs a connection.', GONE_THREAD = "! That thread isn't there any more.";

test('a tap on a row goes to its thread, with the handoff: the list, and the threads under it as drawn, marks applied', async () => {
  let st = acting();
  let L = await launched(st);
  const [dinner, build, many, old] = urls(st);
  assert.equal(L.tapRow(DINNER).defaultPrevented, true);
  assert.deepEqual(L.moves, ['assign ' + dinner]);
  assert.deepEqual(handoff(st), { list: '/phone/app/', thread: dinner, at: NOW, next: [build, many, old] });
  assert.deepEqual(L.heads(), []);
  // Once: a page slow to go isn't asked for again.
  await advance(st, 60000);
  assert.deepEqual(L.moves, ['assign ' + dinner]);

  // A row archived here is under no other, though its gap still closes.
  st = acting();
  L = await launched(st);
  await L.act(BUILD, 'Archive');
  await flush();
  assert.notEqual(L.row(BUILD), undefined);
  L.tapRow(DINNER);
  assert.deepEqual(handoff(st).next, [many, old]);

  // A heavy row, and rows nothing vouches for.
  st = acting();
  L = await launched(st);
  L.tapRow(MANY);
  assert.deepEqual([L.moves, handoff(st).next], [['assign ' + many], [old]]);
  st = acting({ snap: null });
  stored(st);
  L = await launched(st);
  L.tapRow(DINNER);
  assert.deepEqual(L.moves, ['assign ' + dinner]);
});

test('a tap waits for the write out, two seconds at most, then the page stays and says so', async () => {
  for (const ms of [1999, 2000]) {
    const st = acting();
    const L = await launched(st);
    const write = holdPost(st);
    await L.act(BUILD, 'Archive');
    await advance(st, 200);
    L.tapRow(DINNER);
    await advance(st, ms);
    assert.deepEqual(L.moves, []);
    assert.equal(st.session.has('pneu:from'), false);
    assert.equal(L.toast(), ms < 2000 ? null : SAVING);
    const at = st.clock;
    await write.go();
    assert.deepEqual(L.moves, ms < 2000 ? ['assign ' + T_DINNER] : [], String(ms));
    if (ms < 2000) {
      // Its Undo goes along, in the action's words alone.
      assert.deepEqual(JSON.parse(st.session.get('pneu:flash')), { text: 'Archived', at, kind: '', undo: { id: 'ab1', until: at + 10000 } });
      assert.equal(handoff(st).at, at);
      assert.equal(L.toast(), null);
    }
  }
});

test('the Undo goes along only with its entry in the tab', async () => {
  const st = acting();
  const L = await launched(st);
  await L.act(BUILD, 'Archive');
  await flush();
  st.session.delete('pneu:undo');
  L.tapRow(DINNER);
  assert.deepEqual(L.moves, ['assign ' + T_DINNER]);
  assert.equal(st.session.has('pneu:flash'), false);
});

// doubtful is each way the phone may have no connection: what it says
// itself, an unanswered check-in, and none answered yet.
const doubtful = {
  'the phone says so': async () => {
    const st = acting(), L = await launched(st);
    st.onLine = false;
    return [st, L];
  },
  'no answer': async () => {
    const st = acting(), L = await launched(st), server = st.server;
    st.server = (s, url, init) => (url === '/phone/checkin' ? 'throw' : server(s, url, init));
    L.hide();
    L.show();
    await flush();
    assert.equal(L.sync(), 'offline');
    return [st, L];
  },
  'an answer not pneu\'s': async () => {
    const st = acting(), L = await launched(st), server = st.server;
    st.server = (s, url, init) => (url === '/phone/checkin' ? answer(502, 'text/html', '', { instance: null }) : server(s, url, init));
    L.hide();
    L.show();
    await flush();
    return [st, L];
  },
  'none yet': async () => {
    const st = acting(), L = await launched(st);
    holdFetch(st, '/phone/checkin');
    L.hide();
    L.show();
    await flush();
    assert.equal(L.sync(), 'checking');
    return [st, L];
  },
  'the snapshot unanswered': async () => {
    const st = acting(), L = await launched(st), server = st.server;
    st.server = (s, url, init) => (url === '/phone/snapshot' ? 'throw' : server(s, url, init));
    st.change((d) => { d.rows[0].subject = 'Dinner'; });
    L.hide();
    L.show();
    await flush();
    assert.equal(L.sync(), 'offline');
    return [st, L];
  },
};

test('with the connection in doubt a tap asks for the thread first, and goes only on its 200', async () => {
  for (const [why, set] of Object.entries(doubtful)) {
    const [st, L] = await set();
    const d = deferred();
    st.head = () => d.promise.then(() => answer(200, 'text/html', ''));
    L.tapRow(DINNER);
    await flush();
    assert.deepEqual(L.heads(), [T_DINNER], why);
    assert.deepEqual(L.fetches[L.fetches.length - 1].init, { method: 'HEAD', cache: 'no-store', credentials: 'same-origin', redirect: 'manual' });
    assert.deepEqual([L.moves, st.session.has('pneu:from')], [[], false], why);
    await advance(st, 1500);
    d.resolve();
    await flush();
    assert.deepEqual(L.moves, ['assign ' + T_DINNER], why);
    assert.equal(handoff(st).at, NOW + 1500);
  }
});

test('its other answers: gone says so and checks in, none within two seconds needs a connection; either stays', async () => {
  const noInstance = { instance: null };
  for (const [a, toast, checks] of [
    [answer(404, 'text/plain', ''), GONE_THREAD, 1],
    [{ type: 'opaqueredirect', status: 0, instance: null }, GONE_THREAD, 1],
    ['throw', NO_THREAD, 0],
    [answer(200, 'text/html', '', noInstance), NO_THREAD, 0],
    [answer(502, 'text/html', '', noInstance), NO_THREAD, 0],
  ]) {
    const [st, L] = await doubtful['the phone says so']();
    const n = L.checkins();
    st.head = () => a;
    L.tapRow(DINNER);
    await flush();
    assert.equal(L.toast(), toast);
    assert.equal(L.checkins(), n + checks);
    await advance(st, 900);
    assert.deepEqual([L.moves, st.session.has('pneu:from')], [[], false]);
  }
  const [st, L] = await doubtful['the phone says so']();
  st.head = never;
  L.tapRow(DINNER);
  await advance(st, 1999);
  assert.equal(L.toast(), null);
  await advance(st, 1);
  assert.equal(L.toast(), NO_THREAD);
  assert.equal(L.signals[L.signals.length - 1].aborted, true);
  assert.deepEqual(L.moves, []);
});

test('a tap that waited goes nowhere once a later one came, a sheet opened, or the page was hidden', async () => {
  const later = {
    'another row': (L) => { L.tapRow(BUILD); },
    'anywhere else': (L) => { L.touch('touchstart', 1); L.touch('touchend', 0); L.click('note'); },
    hidden: (L) => { L.hide(); L.show(); },
    'a row held': (L) => L.hold(BUILD),
    'the sheet closed again': async (L) => { await L.hold(BUILD); L.tap('Cancel'); },
  };
  for (const [how, f] of Object.entries(later)) {
    const [st, L] = await doubtful['the phone says so']();
    const d = deferred();
    st.head = (url) => (url === T_DINNER ? d.promise.then(() => answer(200, 'text/html', '')) : answer(200, 'text/html', ''));
    L.tapRow(DINNER);
    await flush();
    await f(L);
    await flush();
    d.resolve();
    await advance(st, 5000);
    assert.deepEqual(L.moves, how === 'another row' ? ['assign ' + urls(st)[1]] : [], how);
  }
  // A finger still down when the answer comes: its lift may be a tap.
  for (const tapped of [true, false]) {
    const [st, L] = await doubtful['the phone says so']();
    const d = deferred();
    st.head = () => d.promise.then(() => answer(200, 'text/html', ''));
    L.tapRow(DINNER);
    L.touch('touchstart', 1);
    d.resolve();
    await flush();
    L.touch('touchend', 0);
    await flush();
    assert.deepEqual(L.moves, []);
    if (tapped) L.click('note');
    await advance(st, 100);
    assert.deepEqual(L.moves, tapped ? [] : ['assign ' + T_DINNER]);
  }
});

test("a list's note nobody claimed is taken back ten seconds after, as a thread's handoff is", async () => {
  const st = acting();
  const L = await launched(st);
  L.link('/later');
  const left = st.session.get('pneu:from');
  assert.deepEqual(JSON.parse(left), { at: st.clock, view: '/later' });
  L.show();
  await advance(st, 9999);
  assert.equal(st.session.get('pneu:from'), left);
  await advance(st, 1);
  assert.equal(st.session.has('pneu:from'), false);
  // The card is no list, and is left none.
  L.control('to-compose');
  await flush();
  assert.equal(L.moves[1], 'assign /compose');
  assert.equal(st.session.has('pneu:from'), false);
});

test('a handoff nobody claimed is taken back ten seconds after, with the Undo, and left again if the page hides after all', async () => {
  const st = acting();
  const L = await launched(st);
  await L.act(BUILD, 'Archive');
  await flush();
  L.tapRow(DINNER);
  const left = st.session.get('pneu:from'), flash = st.session.get('pneu:flash');
  // While it goes, nothing left for the next document is taken.
  L.show();
  await advance(st, 9999);
  assert.deepEqual([st.session.get('pneu:from'), st.session.get('pneu:flash')], [left, flash]);
  await advance(st, 1);
  assert.deepEqual([st.session.has('pneu:from'), st.session.has('pneu:flash')], [false, false]);
  // Its Undo's ten seconds are over too. Back at the front sooner, the
  // page has stayed, and shows it.
  assert.equal(L.toast(), null);
  await L.act(OLD, 'Star');
  await flush();
  L.tapRow(DINNER);
  await advance(st, 500);
  assert.equal(JSON.parse(st.session.get('pneu:flash')).undo.id, 'ab2');
  L.hide();
  L.show();
  await flush();
  assert.deepEqual([st.session.has('pneu:from'), st.session.has('pneu:flash')], [false, false]);
  assert.equal(L.toast(), 'Starred | Undo');
  // The page was only slow.
  L.pagehide();
  assert.deepEqual(handoff(st), { ...JSON.parse(left), at: st.clock });
  assert.equal(JSON.parse(st.session.get('pneu:flash')).undo.id, 'ab2');
  // Brought back whole: what the thread didn't claim is gone, and the
  // page can be left again.
  L.pageshow(true);
  await flush();
  assert.equal(st.session.has('pneu:from'), false);
  assert.equal(L.toast(), 'Starred | Undo');
  L.tapRow(DINNER);
  assert.deepEqual(L.moves, Array(3).fill('assign ' + T_DINNER));
  // Claimed, it isn't left a second time.
  st.session.delete('pneu:from');
  L.pagehide();
  assert.equal(st.session.has('pneu:from'), false);
  // Another's handoff isn't this page's to take.
  st.session.set('pneu:from', '{}');
  await advance(st, 10000);
  assert.equal(st.session.get('pneu:from'), '{}');
  // Brought back, and then hidden by something else: none.
  st.session.delete('pneu:from');
  L.pageshow(true);
  L.pagehide();
  assert.equal(st.session.has('pneu:from'), false);
  // A page hidden by anything else leaves none.
  const b = acting();
  const K = await launched(b);
  K.pagehide();
  assert.equal(b.session.has('pneu:from'), false);
});

test('every link of the page leaves the same way: a fold, the foot, and no other URL', async () => {
  const st = acting();
  let L = await launched(st);
  const write = holdPost(st);
  await L.act(BUILD, 'Archive');
  await advance(st, 200);
  assert.equal(L.link('/').defaultPrevented, true);
  await advance(st, 1000);
  assert.deepEqual(L.moves, []);
  await write.go();
  assert.deepEqual(L.moves, ['assign /']);
  // A list is left the note it fades in by (touch.js viewNote).
  assert.deepEqual(handoff(st), { at: st.clock, view: '/' });
  for (const href of ['//evil.example/', 'https://evil.example/', '/\\evil.example', '/phone/app/', '/compose', 'javascript:0', '/t/personal/1f']) {
    L = await launched(acting());
    assert.equal(L.link(href).defaultPrevented, true);
    assert.deepEqual(L.moves, [], href);
  }
  // A list is asked for too when there may be no connection; any answer
  // of pneu's is a page to go to.
  for (const [a, moves, toast] of [['throw', [], '! This list needs a connection.'], [answer(500, 'text/html', ''), ['assign /later'], null]]) {
    const [b, K] = await doubtful['the phone says so']();
    b.head = () => a;
    K.link('/later');
    await flush();
    assert.deepEqual([K.heads(), K.moves, K.toast()], [['/later'], moves, toast]);
  }
});

test('a tap waiting goes before a new worker\'s reload does', async () => {
  const st = acting();
  const L = await launched(st);
  const write = holdPost(st);
  await L.act(BUILD, 'Archive');
  await advance(st, 200);
  L.controllerchange();
  L.tapRow(DINNER);
  await write.go();
  assert.deepEqual(L.moves, ['assign ' + T_DINNER]);
});

test('an Erase under way ends before the page leaves', async () => {
  const st = acting();
  const L = await launched(st);
  const d = deferred();
  st.hooks.tx = (mode, ops) => (ops.some((o) => o[0] === 'delete') ? d.promise : undefined);
  L.click('erase');
  L.click('erase-yes');
  await flush();
  L.tapRow(DINNER);
  await advance(st, 1000);
  assert.deepEqual(L.moves, []);
  d.resolve();
  await flush();
  assert.equal(st.idb.has('copy'), false);
  assert.deepEqual(L.moves, ['assign ' + T_DINNER]);
});

test('retiring drops a tap waiting, and takes every key this tab held for it', async () => {
  const st = acting();
  const L = await launched(st);
  await L.act(DINNER, 'Archive');
  await advance(st, 200);
  const write = holdPost(st);
  await L.act(BUILD, 'Archive');
  L.tapRow(MANY);
  for (const k of ['pneu:from', 'pneu:pop', 'pneu:flash']) st.session.set(k, '{}');
  assert.deepEqual([...st.session.keys()].sort(), SESSION_KEYS.filter((k) => k !== 'pneu:phone-sync').sort());
  st.session.set('pneu:phone-sync', '1');
  st.mark = OTHER;
  L.hello();
  await flush();
  assertRetired(st, L);
  assert.deepEqual([...st.session], []);
  await write.go();
  await advance(st, 5000);
  L.pagehide();
  assert.deepEqual([...st.session], []);
  assert.deepEqual(L.moves, ['replace /']);

  // Retired as it leaves: nothing is left, and / is where it goes.
  const b = acting();
  const K = await launched(b);
  K.tapRow(DINNER);
  K.touch('touchstart', 1);
  b.mark = OTHER;
  K.hello();
  await advance(b, 10000);
  K.pagehide();
  assert.deepEqual([...b.session], []);
  assert.deepEqual(K.moves, ['assign ' + T_DINNER, 'replace /']);
  K.pageshow(true);
  K.pagehide();
  assert.deepEqual([...b.session], []);
});

test('the tab is marked as the shell\'s once the page is shown, and not before', async () => {
  const st = acting();
  const L = launch(st, { hidden: true });
  await flush();
  assert.equal(st.session.has('pneu:shell'), false);
  L.show();
  L.frame();
  await flush();
  assert.equal(st.session.get('pneu:shell'), '1');
});

test('Back puts the list where it was, once, when its rows are drawn', async () => {
  let st = acting();
  let L = await launched(st);
  L.scroll(640.4);
  L.pagehide();
  assert.deepEqual(st.entry, { scroll: 640 });

  // Gone back to: not over the empty first paint, then with the copy's
  // rows, and not again with the next.
  st.traversed = true;
  let d = deferred();
  st.hooks.open = once(() => d.promise);
  L = launch(st);
  // As far down as the page is long: with its foot whole.
  L.win.scrollTo = function (x, y) { this.scrollY = L.shown('erase') ? y : 0; };
  await flush();
  assert.equal(L.win.scrollY, 0);
  // Left again before it was put back, it is where it was.
  L.pagehide();
  assert.deepEqual(st.entry, { scroll: 640 });
  d.resolve();
  await flush();
  assert.equal(L.win.scrollY, 640);
  L.scroll(100);
  st.change((x) => { x.rows[0].subject = 'Dinner'; });
  L.frame();
  await flush();
  assert.equal(L.subjects()[0], 'Dinner');
  assert.equal(L.win.scrollY, 100);

  // Opened anew, reloaded, or with nothing kept: at its top.
  for (const over of [{ traversed: false, entry: { scroll: 640 } }, { traversed: true, entry: null }, { traversed: true, entry: { scroll: '640' } },
    { traversed: true, entry: { scroll: -1 } }, { traversed: true, entry: 'x' }]) {
    assert.equal((await launched(acting(over))).win.scrollY, 0, JSON.stringify(over));
  }

  // Not while the page is hidden; then as it is shown.
  st = acting({ traversed: true, entry: { scroll: 640 } });
  stored(st);
  L = launch(st, { hidden: true });
  await flush();
  assert.equal(L.win.scrollY, 0);
  L.show();
  assert.equal(L.win.scrollY, 640);

  // Shown before its rows are: with them.
  st = acting({ traversed: true, entry: { scroll: 640 } });
  stored(st);
  d = deferred();
  st.hooks.open = once(() => d.promise);
  L = launch(st, { hidden: true });
  L.show();
  await flush();
  d.resolve();
  await flush();
  assert.equal(L.win.scrollY, 640);
});

test('a scroll of the user\'s own wins over the one kept; the browser\'s doesn\'t', async () => {
  for (const [by, want] of [['touchstart', 30], ['wheel', 30], ['keydown', 30], [null, 640]]) {
    const st = acting({ traversed: true, entry: { scroll: 640 } });
    const d = deferred();
    st.hooks.open = once(() => d.promise);
    stored(st);
    const L = launch(st);
    await flush();
    if (by === 'touchstart') { L.touch('touchstart', 1); L.touch('touchend', 0); }
    else if (by) for (const f of L.winOn[by]) f({});
    L.scroll(30);
    d.resolve();
    await advance(st, 100);
    assert.deepEqual(L.subjects(), ALL);
    assert.equal(L.win.scrollY, want, String(by));
  }
});

test('the list slides back in only with its rows already painted, and takes the thread\'s word as it does', async () => {
  const pop = JSON.stringify({ at: NOW, list: '/phone/app/' });
  const st = acting({ traversed: true });
  stored(st);
  const d = deferred();
  st.hooks.open = once(() => d.promise);
  st.session.set('pneu:pop', pop);
  const L = launch(st);
  await flush();
  assert.equal(L.reveal(), '');
  assert.equal(st.session.has('pneu:pop'), false);
  d.resolve();
  await flush();
  // Brought back whole, with its rows.
  st.session.set('pneu:pop', pop);
  assert.equal(L.reveal(), 'pop');
  // Another list's record, or none.
  st.session.set('pneu:pop', JSON.stringify({ at: NOW, list: '/' }));
  assert.equal(L.reveal(), '');
  assert.equal(L.reveal(), '');
});

// ---- the floating controls (docs/phone-local.md "As built: 3b") -----------------

const CHECKING_MAIL = 'Checking personal, work for mail…';
const said = (L) => L.text('launch');
const open = (L) => ['views', 'find'].filter((id) => L.byId[id].open);

test('the views button opens the sheet on the Inbox, and a view leaves once it has closed', async () => {
  const st = acting();
  const L = await launched(st);
  L.control('to-views');
  assert.deepEqual(open(L), ['views']);
  assert.equal(L.active.getAttribute('href'), '/');
  // Again, and it stays the one.
  L.control('to-views');
  const e = L.view('/later');
  assert.equal(e.defaultPrevented, true);
  await flush();
  assert.deepEqual([open(L), L.moves], [[], ['assign /later']]);
  assert.deepEqual(handoff(st), { at: st.clock, view: '/later' });
});

// ---- the capsule's Later (docs/inbox.md, 6 "The phone") ----------------------

const EMPTY_LATER = ' | Later | ';
const laterOf = (f) => goodText((d) => { f(d.fold[0], d); });

test('the capsule says Later\'s count from the snapshot the rows came from: capped, with more, empty, and none without sections', async () => {
  for (const [name, text, want, sections] of [
    ['a count', laterOf((f) => { f.count = '34'; f.more = false; }), '34 | Later, 34 threads | , threads 34', true],
    ['one', laterOf((f) => { f.count = '1'; f.more = false; }), '1 | Later, 1 thread | , threads 1', true],
    ['more', laterOf((f) => { f.count = '12'; }), '12+ | Later, 12+ threads | , threads 12+', true],
    ['999 and more', laterOf((f) => { f.count = '999'; }), '999+ | Later, 999+ threads | , threads 999+', true],
    ['999', laterOf((f) => { f.count = '999'; f.more = false; }), '999 | Later, 999 threads | , threads 999', true],
    ['past 999', laterOf((f) => { f.count = '1,000'; f.more = false; }), '999+ | Later, 1,000 threads | , threads 1,000', true],
    ['empty: Noise alone', laterOf((f, d) => { d.fold = [d.fold[1]]; }), EMPTY_LATER, true],
    // An entry's more is the inbox's: Noise's past the bound says Later
    // may hold some, as the online pages' 0+ does.
    ['0+: Noise alone, past the bound', laterOf((f, d) => { d.fold = [{ ...d.fold[1], more: true }]; }), '0+ | Later, 0+ threads | , threads 0+', true],
    // With neither entry the snapshot can't say whether it was past the
    // bound: no count.
    ['empty: no fold', laterOf((f, d) => { d.fold = []; }), EMPTY_LATER, true],
    ['no sections', goodText((d) => { d.sections = false; d.fold = []; d.rows.forEach((r) => { r.sec = ''; r.attn = ''; r.by = ''; r.msg = ''; r.why = null; r.usual = ''; }); }), EMPTY_LATER, false],
  ]) {
    const st = phone({ snap: text, clock: NOW });
    const L = launch(st);
    // Before any snapshot there is no Later: the views alone.
    assert.deepEqual([L.later(), L.byId.list.hasAttribute('data-sections')], [EMPTY_LATER, false], name);
    await flush();
    L.frame();
    await flush();
    assert.equal(L.subjects().length, 4, name);
    assert.deepEqual([L.later(), L.byId.list.hasAttribute('data-sections')], [want, sections], name);
  }
});

test('Later\'s count comes and goes with the rows: Erase, a retire, a failed refresh, rows in memory alone, and a newer snapshot under a finger', async () => {
  const COUNT = '999+ | Later, 1,234+ threads | , threads 1,234+';
  const SNAP34 = laterOf((f) => { f.count = '34'; f.more = false; });
  // Erase takes it with the rows.
  let st = withCopy(SNAP, NOW - 3600000, { snap: SNAP });
  let L = await launched(st);
  assert.equal(L.later(), COUNT);
  L.click('erase');
  L.click('erase-yes');
  await flush();
  assert.deepEqual([L.rows(), L.later(), L.byId.list.hasAttribute('data-sections')], [[], EMPTY_LATER, false]);
  // A retire, over a stored copy drawn before its first frame.
  st = phone({ idb: new Map([['reset', OTHER], ['copy', rec(SNAP, NOW - 3600000)]]), clock: NOW });
  L = launch(st);
  await flush();
  assert.equal(L.later(), COUNT);
  L.frame();
  await flush();
  assertRetired(st, L);
  assert.equal(L.later(), EMPTY_LATER);
  // A refresh that fails keeps the copy's rows, and their count.
  st = withCopy(SNAP, NOW - 3600000, { snap: SNAP34 });
  st.server = (s, url) => (url === '/phone/snapshot' ? answer(500, 'text/plain', 'no') : defaultServer(s, url));
  L = await launched(st);
  assert.deepEqual([L.copy(), L.later()], ['stored', COUNT]);
  // Rows the store wouldn't take are drawn from memory, with their count.
  st = phone({ snap: SNAP34, clock: NOW });
  st.hooks.tx = (mode, ops) => (ops.some((o) => o[0] === 'put' && o[1] === 'copy') ? 'fail' : undefined);
  L = await launched(st);
  assert.deepEqual([st.idb.has('copy'), L.later()], [false, '34 | Later, 34 threads | , threads 34']);
  // A newer snapshot waits under a finger, its count with it.
  st = withCopy(SNAP, NOW - 3600000, { snap: SNAP34 });
  L = launch(st);
  await flush();
  L.touch('touchstart', 1);
  L.frame();
  await flush();
  assert.deepEqual(st.idb.get('copy'), rec(SNAP34, NOW));
  assert.equal(L.later(), COUNT);
  L.touch('touchend', 0);
  await advance(st, 100);
  assert.equal(L.later(), '34 | Later, 34 threads | , threads 34');
});

test('Later is in the accent, and named so, only while the snapshot says it holds something unread', async () => {
  const lit = (L) => {
    const [cap, ct] = ['to-later', 'later-ct'].map((id) => L.byId[id].hasAttribute('data-unread'));
    assert.equal(ct, cap, 'the sheet says as the capsule does');
    assert.equal(L.byId['later-ct'].textContent.endsWith(', some unread'), cap);
    return [cap, L.byId['later-n'].textContent, L.byId['later-say'].textContent];
  };
  const some = laterOf((f) => { f.count = '34'; f.more = false; f.unread = true; });
  const none = laterOf((f) => { f.count = '34'; f.more = false; });
  // A stored copy with something unread, and a newer snapshot with none.
  let st = withCopy(some, NOW - 3600000, { snap: none });
  let L = launch(st);
  assert.deepEqual(lit(L), [false, '', 'Later']);
  await flush();
  assert.deepEqual(lit(L), [true, '34', 'Later, 34 threads, some unread']);
  L.frame();
  await flush();
  assert.deepEqual(lit(L), [false, '34', 'Later, 34 threads']);
  // Erase takes it with the count.
  L = await launched(withCopy(some, NOW - 3600000, { snap: some }));
  assert.equal(lit(L)[0], true);
  L.click('erase');
  L.click('erase-yes');
  await flush();
  assert.deepEqual(lit(L), [false, '', 'Later']);
  // Noise's unread is never Later's.
  L = await launched(phone({ snap: laterOf((f, d) => { d.fold = [{ ...d.fold[1], more: true }]; }), clock: NOW }));
  assert.deepEqual(lit(L), [false, '0+', 'Later, 0+ threads']);
});

test('the icon\'s badge goes whenever the shell is in sight: a launch, each return, and never while hidden', async () => {
  let L = await launched(phone({ snap: SNAP, clock: NOW }));
  assert.equal(L.badges, 1, 'the launch');
  L.hide();
  assert.equal(L.badges, 1, 'hidden');
  L.show();
  assert.equal(L.badges, 2, 'the return');
  L = launch(phone({ snap: SNAP, clock: NOW }), { hidden: true });
  await flush();
  assert.equal(L.badges, 0, 'loaded hidden');
  // A refusal is nothing: the harness fails on an unhandled one.
  const st = phone({ snap: SNAP, clock: NOW });
  st.badgeRefused = true;
  L = await launched(st);
  assert.deepEqual([L.badges, L.subjects().length], [1, 4]);
});

test('a mark made here leaves Later\'s count as the snapshot said it until the next one is adopted', async () => {
  const st = acting();
  const L = await launched(st);
  const was = L.later();
  assert.equal(was, '999+ | Later, 1,234+ threads | , threads 1,234+');
  // The server's Later moves with the write, and its snapshot is held,
  // so the mark lies over the rows the whole time.
  st.change((d) => { d.fold[0].count = '34'; d.fold[0].more = false; });
  const snap = holdFetch(st, '/phone/snapshot');
  const asked = () => L.fetches.filter((f) => f.url === '/phone/snapshot').length;
  const before = asked();
  await L.act(BUILD, 'Archive');
  let at = 0;
  for (const ms of [200, 300, 500, 1000]) {
    await advance(st, ms);
    at += ms;
    assert.deepEqual([L.subjects().includes(BUILD), L.later()], [false, was], 'marked, at ' + at);
  }
  assert.equal(asked(), before + 1, 'the check-in after the write asked for the snapshot');
  // Adopted: the mark ends and the count is the new snapshot's.
  await snap.go();
  await advance(st, 100);
  assert.deepEqual([L.subjects().includes(BUILD), L.later()], [false, '34 | Later, 34 threads | , threads 34']);
});

test('the capsule\'s Later leaves as a view of the sheet does: through move, after the write out, and says so with no connection', async () => {
  let st = acting();
  let L = await launched(st);
  L.touch('touchstart', 1);
  L.touch('touchend', 0);
  const e = L.byId['to-later'].dispatch('click', { detail: 1 });
  assert.equal(e.defaultPrevented, true);
  await flush();
  assert.deepEqual(L.moves, ['assign /later']);
  assert.deepEqual(handoff(st), { at: st.clock, view: '/later' });
  // A write out holds it, as it holds a row.
  st = acting();
  L = await launched(st);
  const write = holdPost(st);
  await L.act(BUILD, 'Archive');
  await advance(st, 200);
  L.control('to-later');
  await advance(st, 1500);
  assert.deepEqual(L.moves, []);
  await write.go();
  assert.deepEqual(L.moves, ['assign /later']);
  // No connection: it asks first, and stays.
  [st, L] = await doubtful['the phone says so']();
  st.head = () => 'throw';
  L.control('to-later');
  await flush();
  assert.deepEqual([L.moves, L.toast()], [[], '! This list needs a connection.']);
});

test('the Inbox, where the page is, Close and the backdrop only close the views', async () => {
  const st = acting();
  const L = await launched(st);
  const d = L.byId.views;
  for (const f of [() => assert.equal(L.view('/').defaultPrevented, true), () => L.tap(''), () => { d.dispatch('pointerdown', { pointerId: 3 }); d.dispatch('click', { detail: 1 }); }]) {
    L.control('to-views');
    f();
    await flush();
    await advance(st, 400); // the backdrop's: the sheet slides off first
    assert.deepEqual([open(L), L.moves, L.heads()], [[], [], []]);
    assert.deepEqual([d.getAttribute('data-drag'), d.styles.transform || ''], [null, ''], 'put back for the next opening');
  }
  // The press that opened the sheet is not a tap on it.
  L.control('to-views');
  assert.equal(L.view('/later', false).defaultPrevented, true);
  await flush();
  assert.deepEqual([open(L), L.moves], [['views'], []]);
});

// ---- the list's last row and the views sheet's (docs/phone-native.md "Ruled", 2026-12-21) ----

// tapIn is a finger's tap on an element of an open sheet: down on it
// after the sheet opened, then its click.
const tapIn = (L, id) => {
  L.byId[id].dispatch('pointerdown', { pointerId: 2 });
  return L.byId[id].dispatch('click', { detail: 1 });
};
const withMore = (over) => {
  const st = acting(over);
  st.change((d) => { d.more = true; });
  return st;
};

test('More in the inbox is the rows\' last only while the snapshot says Inbox holds more, and goes with the rows', async () => {
  // The snapshot holds the whole Inbox: nothing.
  let st = acting();
  let L = await launched(st);
  assert.deepEqual([L.subjects().length, L.shown('more')], [4, false]);
  // It holds more: the link to the online Inbox's second page.
  st = withMore();
  L = await launched(st);
  assert.deepEqual([L.subjects().length, L.shown('more'), L.byId.more.getAttribute('href')], [4, true, MORE]);
  // Before the store is read there are no rows, and so no link.
  st = withMore();
  L = launch(st);
  assert.equal(L.shown('more'), false);
  await flush();
  L.frame();
  await flush();
  assert.equal(L.shown('more'), true);
  // The server's word that Inbox holds no more takes it away; more with
  // no rows draws nothing.
  st.change((d) => { d.more = false; });
  L.hello();
  await flush();
  assert.deepEqual([L.subjects().length, L.shown('more')], [4, false]);
  st.change((d) => { d.more = true; d.rows = []; d.sections = false; d.fold = []; });
  L.hello();
  await flush();
  assert.deepEqual([L.subjects().length, L.shown('more')], [0, false]);
  // A write here that clears the last row takes it with it.
  st = withMore();
  st.change((d) => { d.rows = [d.rows[1]]; });
  L = await launched(st);
  assert.deepEqual([L.subjects(), L.shown('more')], [[BUILD], true]);
  await L.act(BUILD, 'Archive');
  await advance(st, 300);
  assert.deepEqual([L.subjects(), L.shown('more')], [[], false]);
  // An Erase takes it with the rows.
  st = withCopy(goodText((d) => { d.more = true; }), NOW - 3600000, { snap: goodText((d) => { d.more = true; }) });
  L = await launched(st);
  assert.equal(L.shown('more'), true);
  L.click('erase');
  L.click('erase-yes');
  await flush();
  assert.deepEqual([L.rows(), L.shown('more')], [[], false]);
});

test('More in the inbox leaves as a view does: through move, after the write out, and asks first with no connection', async () => {
  let st = withMore();
  let L = await launched(st);
  const e = L.control('more');
  assert.equal(e.defaultPrevented, true);
  await flush();
  assert.deepEqual(L.moves, ['assign ' + MORE]);
  assert.deepEqual(handoff(st), { at: st.clock, view: MORE });
  // A write out holds it, as it holds a row.
  st = withMore();
  L = await launched(st);
  const write = holdPost(st);
  await L.act(BUILD, 'Archive');
  await advance(st, 200);
  L.control('more');
  await advance(st, 1500);
  assert.deepEqual(L.moves, []);
  await write.go();
  assert.deepEqual(L.moves, ['assign ' + MORE]);
  // No connection: it asks for the page first, and stays.
  st = withMore();
  L = await launched(st);
  st.onLine = false;
  st.head = () => 'throw';
  L.control('more');
  await flush();
  assert.deepEqual([L.heads(), L.moves, L.toast()], [[MORE], [], '! This list needs a connection.']);
});

test('Erase is the views sheet\'s last row while a copy is stored: its question takes its place, Cancel gives the row back, and Erase closes the sheet and erases', async () => {
  const st = withCopy(SNAP, NOW - 3600000, { snap: SNAP });
  const L = await launched(st);
  const d = L.byId.views;
  L.control('to-views');
  assert.deepEqual([open(L), L.shown('erase'), L.shown('ask')], [['views'], true, false]);
  // The press that opened the sheet is no tap on it.
  L.byId.erase.dispatch('click', { detail: 1 });
  await flush();
  assert.deepEqual([open(L), L.shown('erase'), L.shown('ask')], [['views'], true, false]);
  // Tapped, it closes nothing: the question in its place, Cancel focused,
  // and nothing erased.
  tapIn(L, 'erase');
  await flush();
  assert.deepEqual([open(L), L.shown('erase'), L.shown('ask'), L.active === L.byId['erase-no']], [['views'], false, true, true]);
  // Cancel gives the sheet back as it was.
  tapIn(L, 'erase-no');
  await flush();
  assert.deepEqual([open(L), L.shown('erase'), L.shown('ask'), L.active === L.byId.erase], [['views'], true, false, true]);
  // The backdrop closes the sheet and drops the question: the next
  // opening shows the row.
  tapIn(L, 'erase');
  d.dispatch('pointerdown', { pointerId: 3 });
  d.dispatch('click', { detail: 1 });
  await advance(st, 400);
  assert.deepEqual([open(L), L.shown('erase'), L.shown('ask')], [[], true, false]);
  L.control('to-views');
  assert.deepEqual([open(L), L.shown('erase'), L.shown('ask')], [['views'], true, false]);
  assert.deepEqual([L.subjects(), st.idb.has('copy'), L.moves], [ALL, true, []]);
  // Erase closes the sheet; the rows stay until the erase is done.
  tapIn(L, 'erase');
  tapIn(L, 'erase-yes');
  assert.deepEqual([open(L), L.text('launch'), L.subjects()], [[], "Erasing this phone's copy…", ALL]);
  await flush();
  assert.deepEqual([L.rows(), st.idb.has('copy'), L.shown('erase'), L.shown('ask'), L.moves], [[], false, false, false, []]);
  assert.equal(L.text('launch'), 'Nothing is saved on this phone.');
  // Nothing stored, nothing to erase: the sheet has no such row.
  L.control('to-views');
  assert.deepEqual([open(L), L.shown('erase'), L.shown('ask')], [['views'], false, false]);
});

test('a failed Erase in the sheet says so, and the sheet\'s next opening has the row again', async () => {
  const st = withCopy(SNAP, NOW - 3600000, { snap: SNAP });
  st.hooks.tx = (mode, ops) => (ops.some((o) => o[0] === 'delete' && o[1] === 'copy') ? 'fail' : undefined);
  const L = await launched(st);
  L.control('to-views');
  tapIn(L, 'erase');
  tapIn(L, 'erase-yes');
  await flush();
  assert.deepEqual([open(L), L.subjects(), st.idb.has('copy'), L.text('note')], [[], ALL, true, "The saved copy couldn't be erased."]);
  L.control('to-views');
  assert.deepEqual([open(L), L.shown('erase'), L.shown('ask')], [['views'], true, false]);
});

test('a view and a search wait for the write out, as a row does', async () => {
  for (const [go, to] of [[(L) => { L.control('to-views'); L.view('/all'); }, '/all'], [(L) => { L.control('to-find'); L.search('tuesday'); }, '/search?q=tuesday']]) {
    const st = acting();
    const L = await launched(st);
    const write = holdPost(st);
    await L.act(BUILD, 'Archive');
    await advance(st, 200);
    go(L);
    await advance(st, 1500);
    assert.deepEqual(L.moves, []);
    await write.go();
    assert.deepEqual(L.moves, ['assign ' + to]);
    // Its Undo goes along.
    assert.equal(JSON.parse(st.session.get('pneu:flash')).undo.id, 'ab1');
  }
});

test('search leaves for its words, encoded, and for none of them when there are none', async () => {
  for (const [q, to] of [['  dinner on tuesday ', '/search?q=dinner%20on%20tuesday'], ['a&b=c#d?e+f%', '/search?q=a%26b%3Dc%23d%3Fe%2Bf%25'], ['//evil.example', '/search?q=%2F%2Fevil.example'], ['', null], ['   ', null]]) {
    const st = acting();
    const L = await launched(st);
    L.control('to-find');
    assert.deepEqual([open(L), L.active, L.selected], [['find'], L.input, L.input]);
    assert.equal(L.search(q).defaultPrevented, true);
    await flush();
    assert.deepEqual([open(L), L.moves], [[], to ? ['assign ' + to] : []], q);
  }
  // With no connection it says so and stays.
  const [st, L] = await doubtful['the phone says so']();
  st.head = () => 'throw';
  L.control('to-find');
  L.search('dinner');
  await flush();
  assert.deepEqual([L.moves, L.toast()], [[], '! Search needs a connection.']);
});

test('an open sheet holds a redraw and a reload, and its close lets them go', async () => {
  for (const id of ['views', 'find']) {
    const st = acting();
    const L = await launched(st);
    L.control('to-' + id);
    const rows = L.subjects();
    st.change((d) => { d.rows.shift(); });
    L.hello();
    await flush();
    assert.deepEqual(L.subjects(), rows, id);
    L.controllerchange();
    await flush();
    assert.deepEqual(L.moves, [], id);
    L.byId[id].close();
    await flush();
    assert.equal(L.moves.length, 1, id);

    const b = acting();
    const K = await launched(b);
    K.control('to-' + id);
    b.change((d) => { d.rows.shift(); });
    K.hello();
    await flush();
    K.byId[id].close();
    await flush();
    assert.equal(K.subjects().length, rows.length - 1, id);
  }
});

test('Sync says it checks for mail until each account it queued has ended', async () => {
  const st = acting();
  const L = await launched(st);
  const d = deferred();
  st.hooks.post = (url) => (url === '/sync' ? d.promise.then(() => tagBody({ ok: true, queued: ['personal', 'work'] })) : undefined);
  L.hello();
  await flush();
  d.resolve();
  await flush();
  // The launch's own sync is quiet.
  assert.equal(said(L), '');
  const before = sent(L).length;
  const held = deferred();
  st.hooks.post = (url) => (url === '/sync' ? held.promise.then(() => tagBody({ ok: true, queued: ['personal', 'work'] })) : undefined);
  L.resync();
  L.resync();
  await flush();
  assert.equal(said(L), 'Checking for mail…');
  assert.deepEqual(sent(L).slice(before), ['/sync ']);
  held.resolve();
  await flush();
  assert.equal(said(L), CHECKING_MAIL);
  // A push is not a sync's end, nor another account's one of these.
  L.stream().say('sync', { account: 'personal', op: 'push' });
  L.stream().say('sync', { account: 'other', op: 'pull' });
  for (const bad of ['{', 'null', '{}']) L.stream().say('sync', bad);
  assert.equal(said(L), CHECKING_MAIL);
  L.stream().say('sync', { account: 'personal', op: 'pull' });
  assert.equal(said(L), 'Checking work for mail…');
  const n = L.checkins();
  L.stream().say('sync', { account: 'work', op: 'pull' });
  assert.equal(said(L), '');
  // The rows are asked after then, whether or not it brought anything.
  await advance(st, 500);
  assert.equal(L.checkins(), n + 1);
  assert.equal(L.toast(), null);
});

test('a sync that ends before its answer arrives isn\'t waited for', async () => {
  for (const ends of [['personal'], ['personal', 'work']]) {
    const st = acting();
    const L = await launched(st);
    L.hello();
    await flush();
    const held = deferred();
    st.hooks.post = (url) => (url === '/sync' ? held.promise.then(() => tagBody({ ok: true, queued: ['personal', 'work'] })) : undefined);
    L.resync();
    await flush();
    const n = L.checkins();
    for (const account of ends) L.stream().say('sync', { account, op: 'pull' });
    assert.equal(said(L), 'Checking for mail…');
    held.resolve();
    await flush();
    assert.equal(said(L), ends.length === 2 ? '' : 'Checking work for mail…');
    await advance(st, 500);
    assert.equal(L.checkins(), ends.length === 2 ? n + 1 : n);
    // The next Sync waits for its own.
    L.stream().say('sync', { account: 'work', op: 'pull' });
    L.resync();
    await flush();
    assert.equal(said(L), CHECKING_MAIL);
  }
});

test('with no word of their end it says so for 60 seconds, by the clock too', async () => {
  let st = acting();
  let L = await launched(st);
  // Off the line's own minute.
  await advance(st, 1234);
  L.resync();
  await flush();
  await advance(st, 59999);
  assert.equal(said(L), CHECKING_MAIL);
  await advance(st, 1);
  assert.equal(said(L), '');
  // A page frozen past it, whose timer hasn't run.
  st = acting();
  L = await launched(st);
  L.resync();
  await flush();
  st.clock += 60000;
  L.hello();
  await flush();
  assert.equal(said(L), '');
});

test('Sync says when it was held off, refused, or got no answer', async () => {
  for (const [a, toast] of [
    [() => tagBody({ ok: true, queued: [], wait: 12 }), 'Synced a moment ago. Again in 12 seconds.'],
    [() => tagBody({ ok: false, status: 503, error: 'sync unavailable' }), '! Sync failed: sync unavailable'],
    [() => 'throw', '! Sync needs a connection.'],
  ]) {
    const st = acting();
    const L = await launched(st);
    st.hooks.post = (url) => (url === '/sync' ? a() : undefined);
    L.resync();
    await flush();
    assert.deepEqual([L.toast(), said(L)], [toast, '']);
    // And it can be asked again.
    const n = sent(L).length;
    L.resync();
    await flush();
    assert.equal(sent(L).length, n + 1);
  }
});

test('retiring closes the sheets, forgets the words, and leaves the controls dead', async () => {
  for (const id of ['views', 'find']) {
    const st = acting();
    const L = await launched(st);
    L.resync();
    await flush();
    L.control('to-' + id);
    L.input.value = 'dinner';
    // A finger down, so the page stays to be looked at.
    L.touch('touchstart', 1);
    st.mark = OTHER;
    L.hello();
    await flush();
    assert.deepEqual([open(L), L.input.value], [[], '']);
    const n = sent(L).length;
    for (const c of ['to-views', 'to-find']) L.byId[c].dispatch('click', { detail: 1 });
    L.page(-80); // the finger down pulls
    L.page(0);
    await flush();
    assert.deepEqual([open(L), sent(L).length], [[], n]);
  }
});

// ---- what the review of 3b found -----------------------------------------------------

const OPENING = 'Opening the thread…';
const NOT_ERASED = 'Still erasing. Try again in a moment.';
const posted = (L, path) => sent(L).filter((s) => s.startsWith(path)).length;
const bad = (st, url, a) => {
  const server = st.server;
  st.server = (s, u, init) => (u === url ? a : server(s, u, init));
  return () => { st.server = server; };
};

test('while the page is leaving no write and no Erase starts, and a row says the thread is opening, until it has stayed', async () => {
  let st = acting();
  let L = await launched(st);
  L.click('erase');
  L.tapRow(DINNER);
  await L.hold(BUILD);
  assert.deepEqual([L.sheet().note, L.sheet().items], [OPENING, []]);
  L.click('erase-yes');
  await flush();
  assert.equal(st.idb.has('copy'), true);
  assert.equal(L.toast(), OPENING);
  assert.equal(posted(L, '/tag'), 0);
  // It has stayed: the sheet open gains its items, and both can be done.
  await advance(st, 9400);
  assert.equal(L.sheet().note, OPENING);
  await advance(st, 200);
  assert.equal(L.sheet().note, '');
  L.tap('Archive');
  await flush();
  assert.equal(posted(L, '/tag'), 1);
  L.click('erase-yes');
  await flush();
  assert.equal(st.idb.has('copy'), false);

  // A list, and a reload.
  for (const [f, line] of [[(K) => K.link('/later'), 'Opening the list…'], [(K) => K.controllerchange(), 'Reloading…']]) {
    st = acting();
    L = await launched(st);
    f(L);
    assert.equal(L.moves.length, 1);
    await L.hold(BUILD);
    assert.equal(L.sheet().note, line);
  }
});

test('the check-ins and the stream go on while the page is leaving', async () => {
  const st = acting();
  const L = await launched(st);
  L.tapRow(DINNER);
  const n = L.checkins();
  st.change((d) => { d.rows.shift(); });
  L.stream().say('view', { epoch: 'e1', gen: 9, threads: [] });
  await advance(st, 500);
  assert.equal(L.checkins(), n + 1);
  assert.equal(L.stream().closed, false);
  assert.deepEqual(L.subjects(), [BUILD, MANY, OLD]);
});

test('a newer tap takes the place of the one the page is leaving for, its handoff with it', async () => {
  const st = acting();
  const L = await launched(st);
  const [dinner, build, many, old] = urls(st);
  L.tapRow(DINNER);
  await advance(st, 4000);
  L.tapRow(BUILD);
  assert.deepEqual(L.moves, ['assign ' + dinner, 'assign ' + build]);
  assert.deepEqual(handoff(st), { list: '/phone/app/', thread: build, at: NOW + 4000, next: [many, old] });
  // Its own ten seconds, not the first's.
  await advance(st, 9999);
  assert.equal(st.session.has('pneu:from'), true);
  // A list's note takes the thread's place.
  L.link('/later');
  assert.equal(L.moves[2], 'assign /later');
  assert.deepEqual(handoff(st), { at: st.clock, view: '/later' });
});

test('a chosen thread outranks a reload, which waits for the page to have stayed', async () => {
  for (const when of ['before', 'after']) {
    const st = acting();
    const L = await launched(st);
    const write = holdPost(st);
    await L.act(BUILD, 'Archive');
    await advance(st, 200);
    if (when === 'before') L.controllerchange();
    L.tapRow(DINNER);
    await write.go();
    if (when === 'after') L.controllerchange();
    await advance(st, 9999);
    assert.deepEqual(L.moves, ['assign ' + T_DINNER], when);
    await advance(st, 1);
    assert.deepEqual(L.moves, ['assign ' + T_DINNER, 'reload'], when);
    // The reload leaves no handoff, though the thread's was taken back.
    L.pagehide();
    assert.equal(st.session.has('pneu:from'), false);
    assert.equal(JSON.parse(st.session.get('pneu:flash')).undo.id, 'ab1');
  }
});

test('a tap that takes a reload\'s place leaves it waiting', async () => {
  const st = acting();
  const L = await launched(st);
  L.controllerchange();
  L.tapRow(DINNER);
  await advance(st, 10000);
  assert.deepEqual(L.moves, ['reload', 'assign ' + T_DINNER, 'reload']);
});

test('a page back at the front has stayed: it checks in, its stream goes on, its rows act', async () => {
  const st = acting();
  const L = await launched(st);
  L.tapRow(DINNER);
  await advance(st, 300);
  L.hide();
  const n = L.checkins(), s = L.streams.length;
  L.show();
  await flush();
  assert.equal(st.session.has('pneu:from'), false);
  assert.equal(L.checkins(), n + 1);
  assert.equal(L.streams.length, s + 1);
  await L.hold(BUILD);
  assert.equal(L.sheet().note, '');
  // The old ten seconds end nothing of a tap made since.
  L.tap('Cancel');
  await flush();
  await advance(st, 5000);
  L.tapRow(BUILD);
  await advance(st, 6000);
  assert.equal(handoff(st).thread, urls(st)[1]);
});

test('a first check-in that a reload got ahead of is made once the page has stayed', async () => {
  const st = acting();
  const L = launch(st);
  await flush();
  L.controllerchange();
  L.frame();
  await flush();
  assert.equal(L.checkins(), 0);
  await advance(st, 10000);
  L.frame();
  await flush();
  assert.deepEqual([L.moves, L.checkins(), L.streams.length], [['reload'], 1, 1]);
});

test('whether there is a connection is looked at as the page leaves', async () => {
  for (const head of ['throw', answer(200, 'text/html', '')]) {
    const st = acting();
    const L = await launched(st);
    const write = holdPost(st);
    await L.act(BUILD, 'Archive');
    await advance(st, 200);
    L.tapRow(DINNER);
    assert.deepEqual(L.heads(), []);
    st.head = () => head;
    without(st, '/phone/checkin');
    L.hello();
    await advance(st, 1900);
    await write.go();
    assert.deepEqual(L.heads(), [T_DINNER]);
    assert.deepEqual([L.moves, L.toast()], head === 'throw' ? [[], NO_THREAD] : [['assign ' + T_DINNER], null]);
  }
  // The tap's own 200 stands, whatever a check-in says after.
  const [st, L] = await doubtful['no answer']();
  const write = holdPost(st);
  L.link('/starred');
  await flush();
  assert.deepEqual(L.moves, ['assign /starred']);
  await write.go();
});

test('a connection heard of before the page left the front says nothing on its return', async () => {
  const st = acting();
  const L = await launched(st);
  const open1 = deferred();
  L.hide();
  st.hooks.open = () => open1.promise;
  st.head = () => 'throw';
  L.show();
  L.tapRow(DINNER);
  await flush();
  assert.deepEqual([L.heads(), L.moves, L.toast()], [[T_DINNER], [], NO_THREAD]);
  open1.resolve();
  await flush();

  // Nor does an answer to the check-in sent before it.
  const b = acting();
  const K = await launched(b);
  b.change((d) => { d.rows.pop(); });
  const first = holdFetch(b, '/phone/checkin'), snap = holdFetch(b, '/phone/snapshot');
  K.hello();
  await flush();
  K.hide();
  K.show();
  b.head = never;
  await first.go();
  assert.equal(K.snapshots(), 2);
  K.tapRow(DINNER);
  assert.deepEqual([K.heads(), K.moves], [[T_DINNER], []]);
  await snap.go();
});

test('a tap\'s two seconds are the clock\'s, whichever timer has run', async () => {
  // Its HEAD's answer after them.
  let [st, L] = await doubtful['the phone says so']();
  const d = deferred();
  st.head = () => d.promise.then(() => answer(200, 'text/html', ''));
  L.tapRow(DINNER);
  await flush();
  st.clock += 2000;
  d.resolve();
  await flush();
  assert.deepEqual([L.moves, L.toast()], [[], NO_THREAD]);
  // A write's end after them, whose outcome is what is said.
  st = acting();
  L = await launched(st);
  const write = holdPost(st);
  await L.act(BUILD, 'Archive');
  await advance(st, 200);
  L.tapRow(DINNER);
  await flush();
  st.clock += 2000;
  await write.go();
  assert.deepEqual([L.moves, L.toast()], [[], 'Archived: ' + BUILD + ' | Undo']);
});

test('a tap an Erase outlasts says so', async () => {
  const st = acting();
  const L = await launched(st);
  const d = deferred();
  st.hooks.tx = (mode, ops) => (ops.some((o) => o[0] === 'delete') ? d.promise : undefined);
  L.click('erase');
  L.click('erase-yes');
  await flush();
  L.tapRow(DINNER);
  await advance(st, 2000);
  assert.deepEqual([L.moves, L.toast()], [[], NOT_ERASED]);
  d.resolve();
  await flush();
  assert.deepEqual(L.moves, []);
});

test('an answer that comes after its fetch\'s bound by the clock is none', async () => {
  const st = acting();
  const L = await launched(st);
  const check = holdFetch(st, '/phone/checkin');
  L.hello();
  await flush();
  st.clock += FETCH_MS;
  await check.go();
  assert.equal(L.sync(), 'offline');
});

test('the handoff names the threads under the row in the list tapped, whatever came since', async () => {
  for (const how of ['a refresh', 'an Erase']) {
    const [st, L] = await doubtful['the phone says so']();
    const next = urls(st).slice(1);
    const d = deferred();
    st.head = () => d.promise.then(() => answer(200, 'text/html', ''));
    L.tapRow(DINNER);
    await flush();
    if (how === 'a refresh') {
      st.change((x) => { x.rows.splice(1, 1); });
      L.hello();
    } else {
      // Asked for before the tap was: its question's Erase is a click,
      // which the views sheet takes.
      const ev = { type: 'click', target: L.byId['erase-yes'], detail: 0, preventDefault() {}, stopImmediatePropagation() {} };
      for (const f of L.byId.views.on.click) f.f(ev);
    }
    await flush();
    assert.equal(L.subjects().length, how === 'a refresh' ? 3 : 0);
    d.resolve();
    await flush();
    assert.deepEqual(handoff(st), { list: '/phone/app/', thread: T_DINNER, at: NOW, next }, how);
  }
});

test('a handoff taken back is left again, stamped as the page hides', async () => {
  const st = acting();
  const L = await launched(st);
  L.tapRow(DINNER);
  await advance(st, 45000);
  assert.equal(st.session.has('pneu:from'), false);
  L.pagehide();
  assert.deepEqual([handoff(st).at, handoff(st).next], [NOW + 45000, urls(st).slice(1)]);
  L.pageshow(true);
  assert.equal(st.session.has('pneu:from'), false);
});

test('between a finger\'s lift and its click nothing is redrawn and nothing reloads', async () => {
  // Another row's gap closes under the finger.
  let st = acting();
  let L = await launched(st);
  await L.act(BUILD, 'Archive');
  const li = L.row(DINNER), a = li.children[0];
  L.touch('touchstart', 1);
  await advance(st, 300);
  L.touch('touchend', 0);
  await flush();
  assert.equal(L.row(DINNER), li);
  a.dispatch('click', { detail: 1 });
  assert.deepEqual(L.moves, ['assign ' + T_DINNER]);
  await flush();
  assert.deepEqual(L.subjects(), [DINNER, MANY, OLD]);
  // A new worker came under it.
  st = acting();
  L = await launched(st);
  const b = L.row(DINNER).children[0];
  L.touch('touchstart', 1);
  L.controllerchange();
  L.touch('touchend', 0);
  await flush();
  assert.deepEqual(L.moves, []);
  b.dispatch('click', { detail: 1 });
  await flush();
  assert.deepEqual(L.moves, ['assign ' + T_DINNER]);
  // Either may come in between as well.
  st = acting();
  L = await launched(st);
  const c = L.row(DINNER);
  L.touch('touchstart', 1);
  L.touch('touchend', 0);
  L.controllerchange();
  st.change((d) => { d.rows[0].snip = 'Changed'; });
  L.hello();
  await flush();
  assert.deepEqual([L.moves, L.row(DINNER) === c], [[], true]);
  c.children[0].dispatch('click', { detail: 1 });
  assert.deepEqual(L.moves, ['assign ' + T_DINNER]);
  // With no click, both follow a moment later; with one that goes nowhere,
  // once it has run; a touch taken away has none to wait for.
  for (const how of ['none', 'nowhere', 'cancelled']) {
    st = acting();
    L = await launched(st);
    L.touch('touchstart', 1);
    st.change((d) => { d.rows.shift(); });
    L.hello();
    await flush();
    L.touch(how === 'cancelled' ? 'touchcancel' : 'touchend', 0);
    if (how === 'nowhere') L.click('note');
    await flush();
    assert.equal(L.subjects().length, how === 'none' ? 4 : 3, how);
    await advance(st, 100);
    assert.equal(L.subjects().length, 3, how);
  }
});

test('a record older than what was shown stays so though the store couldn\'t be read when the server spoke', async () => {
  const st = acting();
  const L = await launched(st);
  await L.act(DINNER, 'Archive');
  await advance(st, 200);
  let shut = true;
  st.hooks.open = () => (shut ? 'fail' : undefined);
  await advance(st, 1000);
  assert.deepEqual([L.subjects(), L.copy()], [[BUILD, MANY, OLD], 'proved']);
  assert.match(said(L), /not saved on this phone/);
  shut = false;
  offline(st);
  L.hide();
  L.show();
  await flush();
  assert.deepEqual(L.subjects(), [BUILD, MANY, OLD]);
});

test('a check-in asked for is owed until one adopts: after a 502, and with no rows after a 503', async () => {
  let st = acting();
  let L = await launched(st);
  st.change((d) => { d.rows.shift(); });
  let heal = bad(st, '/phone/checkin', answer(502, 'text/plain', ''));
  L.stream().say('view', { epoch: 'e1', gen: 9, threads: [] });
  await advance(st, 500);
  assert.deepEqual([L.subjects(), L.sync()], [ALL, 'failed']);
  heal();
  await advance(st, 1000);
  assert.deepEqual([L.subjects(), L.copy()], [[BUILD, MANY, OLD], 'proved']);
  let n = L.checkins();
  await advance(st, 300000);
  assert.equal(L.checkins(), n);

  st = acting();
  heal = bad(st, '/phone/snapshot', answer(503, 'text/plain', ''));
  L = await launched(st);
  assert.deepEqual([L.subjects(), L.sync()], [[], 'failed']);
  heal();
  await advance(st, 1000);
  assert.deepEqual([L.subjects(), L.copy()], [ALL, 'proved']);
  n = L.checkins();
  await advance(st, 300000);
  assert.equal(L.checkins(), n);
});

test('bytes dropped as they are let go of are owed again', async () => {
  const st = acting();
  const L = await launched(st);
  L.touch('touchstart', 1);
  st.change((d) => { d.rows.shift(); });
  L.hello();
  await flush();
  const n = L.checkins();
  // Another window erased: what waited goes, and nothing is stored.
  st.idb.delete('copy');
  st.idb.set('erase', 7);
  L.touch('touchend', 0);
  await advance(st, 1100);
  assert.equal(L.checkins(), n + 1);
  assert.deepEqual(L.subjects(), [BUILD, MANY, OLD]);
});

test('a check-in whose rows won\'t build has adopted nothing, and another is owed', async () => {
  const st = acting();
  stored(st);
  let broken = true;
  st.hooks.create = () => { if (broken) throw new Error('no element'); };
  const L = await launched(st);
  assert.deepEqual(L.subjects(), []);
  broken = false;
  await advance(st, 1000);
  assert.deepEqual([L.subjects(), L.copy()], [ALL, 'proved']);
});

test('once a snapshot has come only its own sum vouches, not the check-in\'s before it', async () => {
  const st = acting();
  const L = await launched(st);
  st.change((d) => { d.rows[1].subject = 'B'; });
  const named = st.snap;
  const snap = holdFetch(st, '/phone/checkin');
  L.hello();
  await flush();
  st.change((d) => { d.rows[1].subject = 'C'; });
  const body = holdFetch(st, '/phone/snapshot');
  await snap.go();
  st.idb.set('copy', rec(named, st.clock));
  await body.go();
  assert.deepEqual([L.subjects()[1], L.copy()], ['B', 'stored']);
  await advance(st, 1000);
  assert.deepEqual([L.subjects()[1], L.copy()], ['C', 'proved']);
});

test('each account a Sync queued has its own sixty seconds', async () => {
  const st = acting();
  const L = await launched(st);
  L.hello();
  await flush();
  let queued = ['work'];
  st.hooks.post = (url) => (url === '/sync' ? tagBody({ ok: true, queued }) : undefined);
  L.resync();
  await advance(st, 45000);
  queued = ['personal'];
  L.resync();
  await flush();
  assert.equal(said(L), 'Checking work, personal for mail…');
  L.stream().say('sync', { account: 'personal', op: 'pull' });
  assert.equal(said(L), 'Checking work for mail…');
  await advance(st, 14999);
  assert.equal(said(L), 'Checking work for mail…');
  await advance(st, 1);
  assert.equal(said(L), '');
  // The other way about: the later one goes on past the first's end.
  queued = ['work'];
  L.resync();
  await advance(st, 45000);
  queued = ['personal'];
  L.resync();
  await advance(st, 15000);
  assert.equal(said(L), 'Checking personal for mail…');
  await advance(st, 45000);
  assert.equal(said(L), '');
});

test('a Sync the server took says what it checks, and checks in, though the last check-in found no connection', async () => {
  const st = acting();
  const L = await launched(st);
  const heal = without(st, '/phone/checkin');
  L.hello();
  await flush();
  assert.match(said(L), /no connection/);
  heal();
  const check = holdFetch(st, '/phone/checkin');
  L.resync();
  await flush();
  assert.equal(said(L), CHECKING_MAIL);
  await check.go();
  assert.deepEqual([said(L), L.sync()], [CHECKING_MAIL, 'ok']);
});

test('a retired page names no account a Sync was checking', async () => {
  const st = acting();
  const L = await launched(st);
  L.resync();
  await flush();
  // A finger down, so the page stays to be looked at.
  L.touch('touchstart', 1);
  st.mark = OTHER;
  L.hello();
  await flush();
  assert.doesNotMatch(said(L), /personal|work|for mail/);
  await advance(st, 120000);
  assert.doesNotMatch(said(L), /personal|work|for mail/);
});

test('new bytes from a refresh whose check-in went out before the page hid don\'t vouch', async () => {
  const st = acting();
  const L = await launched(st);
  st.change((d) => { d.rows[1].subject = 'Changed'; });
  const snap = holdFetch(st, '/phone/snapshot');
  L.hello();
  await flush();
  L.hide();
  const second = holdFetch(st, '/phone/checkin');
  L.show();
  await snap.go();
  assert.equal(L.subjects()[1], 'Changed');
  await L.hold(DINNER);
  assert.equal(L.sheet().note, 'Checking with the server…');
  await second.go();
  assert.equal(L.sheet().note, '');
});

test('a stored record that waited under a finger is neither vouched for nor proved once it is let go', async () => {
  const st = acting();
  const L = await launched(st);
  st.idb.set('copy', rec(elsewhereText('Elsewhere'), NOW));
  offline(st);
  L.touch('touchstart', 1);
  L.hello();
  await flush();
  assert.equal(L.subjects()[1], BUILD);
  L.touch('touchend', 0);
  await advance(st, 100);
  assert.deepEqual([L.subjects()[1], L.copy()], ['Elsewhere', 'stored']);
  await L.hold('Elsewhere');
  assert.equal(L.sheet().note, 'Not checked with the server: it needs a connection.');
});

// ---- what the second review of 3b found ------------------------------------------------

test('a write\'s outcome is the last word: a tap whose time is up is dropped before it is said', async () => {
  // waited is a tap whose two seconds ran out on a suspended page, its
  // timer not yet run, as the write it waited for is answered by a (the
  // server's own with none): {st, L, go()}.
  const waited = async (a, before = () => {}) => {
    const st = acting(), L = await launched(st), d = deferred();
    st.hooks.post = once((url, form) => d.promise.then(() => a || st.apply(url, form)));
    await L.act(BUILD, 'Archive');
    await advance(st, 200);
    await before(st, L);
    L.tapRow(DINNER);
    await flush();
    st.clock += 2000;
    return { st, L, go: () => { d.resolve(); return flush(); } };
  };
  const UNDO = 'Archived: ' + BUILD + ' | Undo';
  for (const [a, said] of [[undefined, UNDO], [tagBody({ ok: false, error: 'notmuch failed' }), '! Archive failed: notmuch failed'],
    ['throw', '! Archive may have partly applied; the list is refreshed.']]) {
    const { st, L, go } = await waited(a);
    await go();
    assert.deepEqual([L.moves, L.toast()], [[], said]);
    // Nor does its timer say anything after.
    await advance(st, 1);
    assert.equal(L.toast(), said);
  }

  // A reload that waited as well takes the Undo along.
  const r = await waited(undefined, (st, L) => L.controllerchange());
  await r.go();
  assert.deepEqual(r.L.moves, ['reload']);
  assert.equal(JSON.parse(r.st.session.get('pneu:flash')).undo.id, 'ab1');

  // Another write still out says nothing over the first's Undo.
  let second;
  const { st, L, go } = await waited(undefined, async (s, K) => {
    await K.act(OLD, 'Star');
    second = holdPost(s);
  });
  await go();
  assert.deepEqual([L.moves, L.toast(), posted(L, '/tag')], [[], UNDO, 2]);
  await advance(st, 1);
  assert.equal(L.toast(), UNDO);
  await second.go();
  assert.equal(L.toast(), 'Starred: ' + OLD + ' | Undo');
});

test('a tap whose time ran out says nothing of an Erase that has ended', async () => {
  const st = acting();
  const L = await launched(st);
  const d = deferred();
  st.hooks.tx = (mode, ops) => (ops.some((o) => o[0] === 'delete') ? d.promise : undefined);
  L.click('erase');
  L.click('erase-yes');
  await flush();
  L.tapRow(DINNER);
  await flush();
  st.clock += 2000;
  d.resolve();
  await flush();
  await advance(st, 1);
  assert.deepEqual([L.moves, L.toast()], [[], null]);
});

test('a snapshot fetched after a hash that matched is the server\'s latest word: one not adopted leaves nothing proved, and a check-in due', async () => {
  const told = (name) => goodText((d) => { d.rows[1].subject = name; });
  // A partial drawn, whose hash the check-in answers; the server has a
  // newer list by the time its snapshot is asked for.
  let st = acting({ snap: PARTIAL });
  let L = await launched(st);
  assert.deepEqual([L.copy(), L.sync()], [null, 'ok']);
  let check = holdFetch(st, '/phone/checkin');
  L.hello();
  await flush();
  st.change((d) => { d.rows[1].subject = 'Newer'; });
  let body = holdFetch(st, '/phone/snapshot');
  await check.go();
  st.idb.set('copy', rec(told('Elsewhere'), st.clock));
  await body.go();
  assert.deepEqual([L.subjects()[1], L.copy()], ['Elsewhere', 'stored']);
  let n = L.checkins();
  await advance(st, 1000);
  assert.deepEqual([L.checkins(), L.subjects()[1], L.copy()], [n + 1, 'Newer', 'proved']);

  // The same, but its rows won't build: the partial stays, its proof gone
  // with the hash's word.
  st = acting({ snap: PARTIAL });
  L = await launched(st);
  check = holdFetch(st, '/phone/checkin');
  L.hello();
  await flush();
  st.change((d) => { d.rows[1].subject = 'Newer'; });
  body = holdFetch(st, '/phone/snapshot');
  await check.go();
  st.hooks.create = () => { throw new Error('no element'); };
  await body.go();
  st.hooks.create = undefined;
  assert.equal(L.sync(), 'failed');
  n = L.checkins();
  await advance(st, 1000);
  assert.deepEqual([L.checkins(), L.subjects()[1], L.copy()], [n + 1, 'Newer', 'proved']);

  // inMemory is B drawn from memory, the store holding A.
  const inMemory = async () => {
    const s = acting({ idb: new Map([['reset', M], ['copy', rec(told('A'), NOW - 60000)]]) });
    s.change((d) => { d.rows[1].subject = 'B'; });
    s.hooks.tx = (mode, ops) => (ops.some((o) => o[0] === 'put' && o[1] === 'copy') ? 'fail' : undefined);
    const K = await launched(s);
    assert.deepEqual([K.subjects()[1], K.copy()], ['B', 'proved']);
    s.hooks.tx = undefined;
    return [s, K];
  };
  // Another window stores B as C comes: B is drawn, and isn't the word.
  [st, L] = await inMemory();
  const B = st.snap;
  check = holdFetch(st, '/phone/checkin');
  L.hello();
  await flush();
  st.change((d) => { d.rows[1].subject = 'C'; });
  body = holdFetch(st, '/phone/snapshot');
  await check.go();
  assert.equal(L.copy(), 'proved');
  st.idb.set('copy', rec(B, st.clock));
  await body.go();
  assert.deepEqual([L.subjects()[1], L.copy()], ['B', 'stored']);
  n = L.checkins();
  await advance(st, 1000);
  assert.deepEqual([L.checkins(), L.subjects()[1], L.copy()], [n + 1, 'C', 'proved']);

  // The same bytes as the hash's, and another window's drawn over them, or
  // its Erase.
  for (const how of ['stored', 'erased']) {
    [st, L] = await inMemory();
    body = holdFetch(st, '/phone/snapshot');
    L.hello();
    await flush();
    if (how === 'stored') st.idb.set('copy', rec(told('Elsewhere'), st.clock));
    else {
      st.idb.delete('copy');
      st.idb.set('erase', 7);
    }
    await body.go();
    assert.deepEqual([L.subjects()[1], L.copy()], how === 'stored' ? ['Elsewhere', 'stored'] : [undefined, null]);
    n = L.checkins();
    await advance(st, 1000);
    assert.deepEqual([L.checkins(), L.subjects()[1], L.copy()], [n + 1, 'B', 'proved'], how);
    await advance(st, 300000);
    assert.equal(L.checkins(), n + 1);
  }
});

test('the page\'s own reload doesn\'t begin while it is hidden; a retire\'s move may, and is asked for again on the return', async () => {
  let st = acting();
  let L = await launched(st);
  const write = holdPost(st);
  await L.act(BUILD, 'Archive');
  await advance(st, 200);
  L.controllerchange();
  L.hide();
  await write.go();
  await advance(st, 10000);
  assert.deepEqual(L.moves, []);
  L.show();
  assert.deepEqual(L.moves, ['reload']);
  // One that goes nowhere leaves a page that works.
  await advance(st, 10000);
  await L.hold(DINNER);
  assert.deepEqual([L.sheet().note, L.streams.length], ['', 2]);

  // One asked for while hidden waits as well.
  st = acting();
  L = await launched(st);
  L.hide();
  L.controllerchange();
  await advance(st, 20000);
  assert.deepEqual(L.moves, []);
  L.show();
  assert.deepEqual(L.moves, ['reload']);

  // A retire done with the page hidden.
  st = acting();
  L = await launched(st);
  const d = deferred();
  st.hooks.unregister = (r) => d.promise.then(() => { drop(st, r); return true; });
  st.mark = OTHER;
  L.hello();
  await flush();
  L.hide();
  d.resolve();
  await flush();
  assertRetired(st, L);
  L.show();
  assert.deepEqual(L.moves, ['replace /', 'replace /']);
});

test('a retire drops a move already asked for: it isn\'t made again, and / doesn\'t wait for it', async () => {
  for (const [f, move] of [[(K) => K.controllerchange(), 'reload'], [(K) => K.tapRow(DINNER), 'assign ' + T_DINNER]]) {
    const st = acting();
    const L = await launched(st);
    const d = deferred();
    st.hooks.unregister = (r) => d.promise.then(() => { drop(st, r); return true; });
    f(L);
    assert.deepEqual(L.moves, [move]);
    st.mark = OTHER;
    L.hello();
    await advance(st, 200);
    L.hide();
    L.show();
    await flush();
    assert.deepEqual(L.moves, [move]);
    d.resolve();
    await flush();
    assert.deepEqual(L.moves, [move, 'replace /']);
  }
});

test('a record is known older only while what it is older than is drawn or waits', async () => {
  const week = 7 * DAY;
  // B from memory over A, which another window then proves again.
  const A0 = rec(elsewhereText('A'), NOW - 60000);
  let st = acting({ idb: new Map([['reset', M], ['copy', A0]]) });
  st.hooks.tx = (mode, ops) => (ops.some((o) => o[0] === 'put' && o[1] === 'copy') ? 'fail' : undefined);
  let L = await launched(st);
  assert.deepEqual(L.subjects(), ALL);
  offline(st);
  L.hide();
  st.clock += week - 1000;
  st.idb.set('copy', { ...A0, proved: st.clock });
  L.show();
  await flush();
  assert.deepEqual(L.subjects(), ALL);
  L.hide();
  st.clock += 2000;
  L.show();
  await flush();
  assert.equal(L.subjects()[1], 'A');
  assert.equal(L.copy(), 'stored');

  // T drawn, A stored elsewhere since and waiting, then B, which never is
  // drawn: A is older than B, and not known to be older than T.
  st = acting();
  L = await launched(st);
  L.touch('touchstart', 1);
  st.idb.set('copy', A0);
  st.change((d) => { d.rows[1].subject = 'B'; });
  st.hooks.tx = (mode, ops) => (ops.some((o) => o[0] === 'put' && o[1] === 'copy') ? 'fail' : undefined);
  L.hello();
  await flush();
  assert.deepEqual(L.subjects(), ALL);
  offline(st);
  st.hooks.create = () => { throw new Error('no element'); };
  L.touch('touchend', 0);
  await advance(st, 100);
  assert.deepEqual(L.subjects(), ALL);
  st.hooks.create = undefined;
  L.hello();
  await flush();
  assert.equal(L.subjects()[1], 'A');

  // B drawn and C waiting are both newer than A: C gone, B still is.
  st = acting({ idb: new Map([['reset', M], ['copy', A0]]) });
  st.hooks.tx = (mode, ops) => (ops.some((o) => o[0] === 'put' && o[1] === 'copy') ? 'fail' : undefined);
  L = await launched(st);
  L.touch('touchstart', 1);
  st.change((d) => { d.rows[1].subject = 'C'; });
  L.hello();
  await flush();
  offline(st);
  st.hooks.create = () => { throw new Error('no element'); };
  L.touch('touchend', 0);
  await advance(st, 100);
  st.hooks.create = undefined;
  L.hello();
  await flush();
  assert.deepEqual(L.subjects(), ALL);
});

// ---- the swipe (docs/phone-local.md "As built: 3c") ------------------------------

// swipe is a finger that takes the row of subject (or an li) left by px in
// steps, slowly; its lift is the test's.
const swipe = (L, on, px) => {
  L.down(on);
  L.to(300 - px / 2);
  L.to(300 - px, 100, 400);
};
const L_TOO_MANY = require('./static/triage.js').TOO_MANY;
const tags = (L) => sent(L).filter((s) => !s.startsWith('/sync'));
const rest = (L, li) => assert.equal(L.swiped(li), null);

test('a row follows a finger that swipes it, fills at the limit, and let go past it is the sheet\'s Archive', async () => {
  const st = acting();
  const L = await launched(st);
  const li = L.row(DINNER);
  L.down(DINNER);
  assert.equal(li.getAttribute('class').includes('pressing'), true);
  L.to(292);
  rest(L, li);
  L.to(250);
  assert.deepEqual(L.swiped(li), ['on', 'translateX(-50px)', 1]);
  assert.equal(li.getAttribute('class').includes('pressing'), false);
  assert.deepEqual(li.children[2].children.map((e) => e.getAttribute('data-ico')), ['archive']);
  L.to(145, 100, 400);
  assert.deepEqual(L.swiped(li), ['on', 'translateX(-155px)', 1]);
  L.to(144);
  assert.deepEqual(L.swiped(li), ['past', 'translateX(-156px)', 1]);
  L.to(200);
  assert.deepEqual(L.swiped(li), ['on', 'translateX(-100px)', 1]);
  L.to(120, 100, 400);
  assert.deepEqual(tags(L), [], 'nothing is sent before the lift');
  const held = holdPost(st);
  L.up();
  assert.deepEqual(L.swiped(li), ['gone', 'translateX(-100%)', 1]);
  assert.equal(li.hasAttribute('data-leaving'), true);
  await flush();
  assert.deepEqual(tags(L), ['/tag ' + ARCHIVE_DINNER]);
  await advance(st, 200);
  assert.deepEqual(L.subjects(), [BUILD, MANY, OLD]);
  await held.go();
  assert.equal(L.toast(), 'Archived: Dinner Friday? | Undo');
  assert.deepEqual(JSON.parse(st.session.get('pneu:undo')), [{ id: 'ab1', action: 'archive', account: 'personal', thread: '0000000000000a1b', prev: { unread: true, flagged: true },
    at: st.clock, epoch: 'e1', gen: 2 }]);
  L.undo();
  await flush();
  assert.deepEqual([L.toast(), L.subjects()], ['Undid archive', ALL]);
  rest(L, L.row(DINNER));
  assert.deepEqual(tags(L), ['/tag ' + ARCHIVE_DINNER, '/tag action=undo&id=ab1']);
});

// What a swipe does is the row's usual (docs/phone-native.md "The swipe, by
// the mail"): the ground says which before the lift.
const TRASH_BUILD = 'action=trash&account=work&ids=w1%40y.example';
const ground = (li) => li.children.filter((e) => e.getAttribute('class') === 'ground').map((g) => [g.getAttribute('data-act'), g.children.map((e) => e.getAttribute('data-ico')).join()]);

test('a row whose mail usually gets Trash says so under the finger, and let go past the limit is the sheet\'s Trash', async () => {
  const st = acting();
  const L = await launched(st);
  const li = L.row(BUILD);
  swipe(L, BUILD, 100);
  assert.deepEqual(ground(li), [['trash', 'trash']]);
  assert.deepEqual(tags(L), [], 'nothing is sent before the lift');
  L.to(100, 100, 400);
  const held = holdPost(st);
  L.up();
  assert.deepEqual(L.swiped(li), ['gone', 'translateX(-100%)', 1]);
  await flush();
  assert.deepEqual(tags(L), ['/tag ' + TRASH_BUILD]);
  await advance(st, 200);
  assert.deepEqual(L.subjects(), [DINNER, MANY, OLD]);
  await held.go();
  assert.equal(L.toast(), 'Moved to trash: [pneu] build passed | Undo');
  L.undo();
  await flush();
  assert.deepEqual([L.toast(), L.subjects()], ['Undid trash', ALL]);
  assert.deepEqual(tags(L), ['/tag ' + TRASH_BUILD, '/tag action=undo&id=ab1']);
  // Short of the limit it goes back and nothing is trashed.
  const again = L.row(BUILD);
  swipe(L, BUILD, 150);
  L.up();
  await advance(st, 200);
  rest(L, again);
  assert.equal(tags(L).length, 2);
});

// Right is one step out (docs/phone-native.md): Later, for this thread.
test('a row swiped right past the limit goes to Later, this thread alone, with its Undo; short of it, by a flick, or unsorted, nowhere', async () => {
  const st = acting();
  const L = await launched(st);
  const li = L.row(DINNER);
  const right = (on, px) => { L.down(on, 60); L.to(60 + px / 2); L.to(60 + px, 100, 400); };
  right(DINNER, 100);
  assert.deepEqual([L.swiped(li), ground(li)], [['on', 'translateX(100px)', 1], [['later', 'later']]]);
  L.up();
  await advance(st, 200);
  rest(L, li);
  L.down(DINNER, 60);
  L.to(100);
  L.to(200);
  L.up();
  await advance(st, 200);
  assert.deepEqual(sent(L), [], 'a flick');
  right(DINNER, 160);
  assert.equal(L.swiped(li)[0], 'past');
  L.up();
  assert.deepEqual(L.swiped(li), ['gone', 'translateX(100%)', 1]);
  await advance(st, 200);
  assert.deepEqual(L.subjects(), [BUILD, MANY, OLD]);
  assert.deepEqual(sent(L), ['/attention account=personal&ids=a1%40x.example a2%40x.example&level=later']);
  assert.equal(L.toast(), 'This thread goes to the Later list | Undo');
  L.undo();
  await flush();
  assert.deepEqual(L.subjects(), ALL);

  const plain = acting({ snap: goodText((d) => { d.sections = false; d.fold = []; d.rows.forEach((r) => { r.sec = ''; r.attn = ''; r.by = ''; r.msg = ''; r.why = null; r.usual = ''; }); }) });
  const K = await launched(plain);
  K.down(DINNER, 60);
  K.to(140);
  K.to(260, 100, 400);
  rest(K, K.row(DINNER));
  K.up();
  await flush();
  assert.deepEqual(sent(K), []);
});

test('a swipe archives a row with no usual, one whose usual is Archive, and a starred one whatever the snapshot said', async () => {
  // Dinner is starred in the snapshot, and the server's word is Trash all
  // the same: a star is one he keeps.
  let st = acting();
  st.change((d) => { d.rows[0].usual = 'trash'; });
  let L = await launched(st);
  swipe(L, DINNER, 200);
  assert.deepEqual(ground(L.row(DINNER)), [['archive', 'archive']]);
  L.up();
  await flush();
  assert.deepEqual(tags(L), ['/tag ' + ARCHIVE_DINNER]);
  // A star made on this page, not yet in the server's bytes, counts too.
  st = acting();
  L = await launched(st);
  await L.act(BUILD, 'Star');
  await advance(st, 200);
  swipe(L, BUILD, 200);
  assert.deepEqual(ground(L.row(BUILD)), [['archive', 'archive']]);
  L.up();
  await flush();
  assert.deepEqual(tags(L), ['/tag action=star&account=work&ids=w1%40y.example', '/tag action=archive&account=work&ids=w1%40y.example']);
  // An account attention doesn't sort has no word: Archive.
  st = acting();
  L = await launched(st);
  swipe(L, OLD, 200);
  assert.deepEqual(ground(L.row(OLD)), [['archive', 'archive']]);
  L.up();
  await flush();
  assert.deepEqual(tags(L), ['/tag action=archive&account=personal&ids=u1%40z.example']);
  // And a row with no star whose word is Archive.
  st = acting();
  st.change((d) => { d.rows[1].usual = 'archive'; });
  L = await launched(st);
  swipe(L, BUILD, 200);
  assert.deepEqual(ground(L.row(BUILD)), [['archive', 'archive']]);
  L.up();
  await flush();
  assert.deepEqual(tags(L), ['/tag action=archive&account=work&ids=w1%40y.example']);
});

// What is drawn of a row this page wrote to may not be the server's until
// its bytes come again: its swipe is Archive until then, whatever is drawn.
test('a row a write or an Undo was asked of since its bytes came is archived by a swipe, and its neighbours are as they were', async () => {
  const UNSTAR = '/tag action=unstar&account=personal&ids=a1%40x.example a2%40x.example a0%40x.example';
  const st = acting();
  st.change((d) => { d.rows[0].usual = 'trash'; });
  const L = await launched(st);
  // Unstarred here: the star is gone from the row, and the bytes that say
  // so haven't come.
  await L.act(DINNER, 'Unstar');
  swipe(L, DINNER, 100);
  assert.deepEqual(ground(L.row(DINNER)), [['archive', 'archive']], 'unstarred, its bytes not yet adopted');
  L.to(300);
  L.up();
  await advance(st, 200);
  // The bytes come, and hold the unstar: now it is as any row that says Trash.
  await advance(st, 1000);
  await flush();
  swipe(L, DINNER, 100);
  assert.deepEqual(ground(L.row(DINNER)), [['trash', 'trash']], 'its bytes adopted');
  L.to(300);
  L.up();
  await advance(st, 200);
  // Undo gives the star back at the server; the row drawn has none until
  // the next bytes, and no mark says otherwise.
  L.undo();
  await flush();
  assert.equal(L.toast(), 'Undid unstar');
  swipe(L, DINNER, 200);
  assert.deepEqual(ground(L.row(DINNER)), [['archive', 'archive']], 'an Undo since its bytes came');
  // Another row is its own.
  L.to(300);
  L.up();
  await advance(st, 200);
  swipe(L, BUILD, 200);
  assert.deepEqual(ground(L.row(BUILD)), [['trash', 'trash']]);
  L.to(300);
  L.up();
  await advance(st, 200);
  assert.deepEqual(tags(L), [UNSTAR, '/tag action=undo&id=ab1'], 'nothing was trashed or archived');
  // The next bytes say starred, and it stays Archive for that.
  await advance(st, 1000);
  await flush();
  swipe(L, DINNER, 200);
  assert.deepEqual(ground(L.row(DINNER)), [['archive', 'archive']]);
  L.up();
  await flush();
  assert.deepEqual(tags(L).slice(2), ['/tag ' + ARCHIVE_DINNER]);
});

test('let go short of the limit the row goes back, and holds the page until it is', async () => {
  const st = acting();
  const L = await launched(st);
  const li = L.row(DINNER);
  swipe(L, DINNER, 150);
  st.change((d) => { d.rows[1].subject = 'one'; });
  L.hello();
  await flush();
  L.up();
  assert.deepEqual(L.swiped(li), ['back', 'translateX(0)', 1]);
  await advance(st, 199);
  assert.deepEqual([L.row(DINNER) === li, L.subjects()[1]], [true, BUILD], 'redrawn under a row going back');
  await advance(st, 1);
  rest(L, li);
  assert.equal(L.subjects()[1], 'one');
  assert.deepEqual([tags(L), L.toast(), L.moves], [[], null, []]);
  // At once under Reduce Motion, but for the lift's own moment.
  st.reduce = true;
  const now = L.row(DINNER);
  swipe(L, DINNER, 150);
  L.up();
  rest(L, now);
  // And a flick is a swipe, though short.
  L.down(DINNER);
  L.to(285);
  L.to(230);
  L.up();
  await flush();
  assert.deepEqual(tags(L), ['/tag ' + ARCHIVE_DINNER]);
});

test('the limit is of the row\'s own width, and another row swiped has the one before it back at once', async () => {
  const st = acting();
  const L = await launched(st);
  const first = L.row(DINNER), li = L.row(BUILD);
  li.offsetWidth = 362;
  swipe(L, DINNER, 100);
  L.up();
  assert.equal(L.swiped(first)[0], 'back');
  await advance(st, 120);
  swipe(L, BUILD, 144);
  rest(L, first);
  assert.equal(L.swiped(li)[0], 'on');
  L.to(155);
  assert.equal(L.swiped(li)[0], 'past');
  await advance(st, 300);
  assert.deepEqual(L.swiped(li), ['past', 'translateX(-145px)', 1], 'the first one\'s end ended it');
});

test('a swiped row that can\'t act goes back, and the toast says why in the sheet\'s words', async () => {
  const swiped = async (st, L, subject) => {
    const li = L.row(subject);
    swipe(L, subject, 200);
    L.up();
    assert.deepEqual(L.swiped(li), ['back', 'translateX(0)', 1]);
    const said = L.toast();
    await advance(st, 200);
    rest(L, li);
    assert.deepEqual([tags(L), L.subjects()], [[], ALL]);
    return said;
  };
  let st = acting();
  let L = await launched(st);
  assert.equal(await swiped(st, L, MANY), '! ' + L_TOO_MANY);
  st = acting({ idb: new Map([['reset', M], ['copy', rec(goodText(), NOW - 60000)]]) });
  const d = deferred(), server = st.server;
  st.server = (s, url, init) => (url === '/phone/checkin' ? d.promise.then(() => 'throw') : server(s, url, init));
  L = await launched(st);
  assert.equal(await swiped(st, L, DINNER), '! Checking with the server…');
  d.resolve();
  await flush();
  assert.equal(await swiped(st, L, DINNER), '! Not checked with the server: it needs a connection.');
  // While the page is leaving.
  st = acting();
  L = await launched(st);
  L.tapRow(BUILD);
  await flush();
  assert.equal(await swiped(st, L, DINNER), '! ' + OPENING);
});

test('a swipe goes behind the write that is out, and one that a check-in answered under still archives', async () => {
  const st = acting();
  const L = await launched(st);
  const held = holdPost(st);
  await L.act(BUILD, 'Star');
  await advance(st, 300);
  swipe(L, DINNER, 200);
  L.up();
  await advance(st, 300);
  assert.deepEqual(tags(L).length, 1);
  assert.deepEqual(L.subjects(), [BUILD, MANY, OLD]);
  await held.go();
  assert.deepEqual(tags(L)[1], '/tag ' + ARCHIVE_DINNER);

  const st2 = acting();
  const K = await launched(st2);
  const li = K.row(DINNER);
  K.down(DINNER);
  K.to(250);
  st2.change((d) => { d.rows[1].subject = 'one'; });
  K.hello();
  await flush();
  assert.deepEqual([K.row(DINNER) === li, K.swiped(li)[1]], [true, 'translateX(-50px)'], 'redrawn under a swipe');
  K.to(100, 100, 400);
  K.up();
  await flush();
  assert.deepEqual(tags(K), ['/tag ' + ARCHIVE_DINNER]);
  await advance(st2, 5000);
  assert.deepEqual(K.subjects(), ['one', MANY, OLD], 'the server\'s rows after it');
});

test('a write the server refuses brings a swiped row back where it was', async () => {
  const st = acting();
  st.hooks.post = (url) => (url === '/tag' ? tagBody({ ok: false, error: 'notmuch failed' }) : undefined);
  const L = await launched(st);
  swipe(L, DINNER, 200);
  L.up();
  await advance(st, 300);
  assert.deepEqual([L.toast(), L.subjects()], ['! Archive failed: notmuch failed', ALL]);
  rest(L, L.row(DINNER));
});

test('a row archives once: one on its way out takes no gesture', async () => {
  for (const reduce of [false, true]) {
    const st = acting({ reduce });
    const L = await launched(st);
    const li = L.row(DINNER);
    swipe(L, DINNER, 200);
    L.up();
    assert.equal(L.row(DINNER), li, 'still there, for the moment');
    const was = L.swiped(li);
    swipe(L, li, 200);
    assert.deepEqual(L.swiped(li), was);
    L.up();
    await advance(st, 300);
    assert.deepEqual(tags(L), ['/tag ' + ARCHIVE_DINNER]);
    assert.deepEqual(L.toast(), 'Archived: Dinner Friday? | Undo');
  }
});

test('whatever ends a swipe puts the row back with nothing done, and its lift and click do nothing', async () => {
  const ends = {
    touchcancel: (L) => L.touch('touchcancel', 0),
    pointercancel: (L) => L.finger.children[0].dispatch('pointercancel', { ...L.at }),
    'a scroll': (L) => L.scroll(5),
    'a second finger on the page': (L) => { const f = L.finger; L.down(null, 50, 600, 2); L.finger = f; L.at.pointerId = 1; },
    'a second finger on a row': (L) => { const f = L.finger; L.down(MANY, 200, 600, 2); L.finger = f; L.at.pointerId = 1; },
    'the page hidden': (L) => L.hide(),
  };
  for (const [name, end] of Object.entries(ends)) {
    const st = acting();
    const L = await launched(st);
    const li = L.row(DINNER);
    swipe(L, DINNER, 200);
    assert.equal(L.swiped(li)[0], 'past', name);
    end(L);
    if (name === 'the page hidden') rest(L, li);
    else assert.deepEqual(L.swiped(li), ['back', 'translateX(0)', 1], name);
    L.to(90);
    assert.notEqual((L.swiped(li) || [])[0], 'past', name + ': taken up again');
    L.up(true);
    if (name === 'the page hidden') L.show();
    await advance(st, 300);
    rest(L, li);
    assert.deepEqual([tags(L), L.moves, L.dialog(), L.toast(), L.subjects()], [[], [], null, null, ALL], name);
    // And the next finger is free.
    swipe(L, DINNER, 200);
    L.up();
    await flush();
    assert.deepEqual(tags(L), ['/tag ' + ARCHIVE_DINNER], name);
  }
});

test('a retire, an Erase and the rows going away end a swipe with nothing done', async () => {
  // A retire: its one move waits for the finger.
  let st = acting();
  let L = await launched(st);
  let li = L.row(DINNER);
  swipe(L, DINNER, 200);
  st.mark = OTHER;
  L.hello();
  await flush();
  rest(L, li);
  assert.deepEqual(L.moves, []);
  L.up(true);
  await flush();
  assert.deepEqual([tags(L), L.moves], [[], ['replace /']]);
  // An Erase that fails, whose rows stay.
  st = acting();
  L = await launched(st);
  li = L.row(DINNER);
  st.hooks.tx = (mode) => (mode === 'readwrite' ? 'abort' : undefined);
  swipe(L, DINNER, 200);
  L.click('erase');
  L.click('erase-yes');
  rest(L, li);
  L.up();
  await advance(st, 300);
  assert.deepEqual([tags(L), L.subjects()], [[], ALL]);
  // The rows gone under it: another window's erase.
  st = acting();
  L = await launched(st);
  li = L.row(DINNER);
  swipe(L, DINNER, 200);
  await eraseElsewhere(st, st.snap);
  st.server = () => 'throw';
  L.hello();
  await flush();
  assert.deepEqual(L.subjects(), []);
  rest(L, li);
  L.up(true);
  await advance(st, 300);
  assert.deepEqual(tags(L), []);
});

test('a tap after a swipe is a tap: only the swipe\'s own click is swallowed', async () => {
  const st = acting();
  const L = await launched(st);
  swipe(L, DINNER, 100);
  L.up(true);
  await advance(st, 300);
  assert.deepEqual(L.moves, []);
  L.down(DINNER);
  L.up(true);
  await flush();
  assert.deepEqual(L.moves, ['assign ' + T_DINNER]);
});

test('a hold that opened its sheet doesn\'t swipe, and a swipe held still opens none', async () => {
  const st = acting();
  const L = await launched(st);
  const li = L.row(DINNER);
  L.down(DINNER);
  await advance(st, 500);
  assert.equal(L.sheet().title, DINNER);
  L.to(100);
  rest(L, li);
  L.up(true);
  L.tap('Cancel');
  await flush();
  L.down(DINNER);
  L.to(280);
  await advance(st, 2000);
  assert.equal(L.dialog(), null);
  L.up();
  await advance(st, 300);
  assert.deepEqual([tags(L), L.moves], [[], []]);
});

test('a new worker\'s reload waits for a swiped row to be back', async () => {
  const st = acting();
  const L = await launched(st);
  swipe(L, DINNER, 100);
  L.controllerchange();
  L.up();
  await advance(st, 199);
  assert.deepEqual(L.moves, []);
  await advance(st, 1);
  assert.deepEqual(L.moves, ['reload']);
});

// key is a button worked by a keyboard: a click of no pointer's.
const key = (e) => e.dispatch('click', { detail: 0 });
const button = (L, label) => L.dialog().all((e) => e.tagName === 'BUTTON' && e.textContent === label)[0];

test('a gesture has one finger, alone on the page: one already down elsewhere, or come since, and no row is swiped or held', async () => {
  const st = acting();
  const L = await launched(st);
  const li = L.row(DINNER);
  L.down(null, 50, 600);
  L.down(DINNER, 300, 100, 2);
  L.to(200);
  L.to(50, 100, 400);
  rest(L, li);
  await advance(st, 1000);
  assert.equal(L.dialog(), null, 'nor held');
  L.up();
  await advance(st, 300);
  assert.deepEqual([tags(L), L.moves], [[], []]);
  // A hold that has opened its sheet is done: its click is still its own.
  L.down(BUILD);
  await advance(st, 500);
  L.touch('touchstart', 2);
  assert.equal(L.up(true).stopped, true);
  L.tap('Cancel');
  await advance(st, 300);
  // The next finger is free.
  swipe(L, DINNER, 200);
  L.up();
  await flush();
  assert.deepEqual(tags(L), ['/tag ' + ARCHIVE_DINNER]);
});

test('a row let go past the limit is out of sight and takes nothing until it is drawn again, though the write is refused', async () => {
  for (const reduce of [true, false]) {
    const st = acting({ reduce });
    const L = await launched(st);
    const li = L.row(DINNER);
    st.hooks.post = (url) => (url === '/tag' ? tagBody({ ok: false, error: 'notmuch failed' }) : undefined);
    L.click('erase'); // whose question holds the redraw
    swipe(L, DINNER, 200);
    L.up();
    assert.deepEqual([li.hasAttribute('hidden'), li.hasAttribute('data-leaving')], [reduce, !reduce]);
    await advance(st, 5000);
    assert.equal(L.row(DINNER), li);
    assert.deepEqual([li.hasAttribute('hidden'), li.hasAttribute('data-leaving')], [reduce, !reduce]);
    const was = L.swiped(li);
    swipe(L, li, 200);
    L.up();
    key(li.children[1]);
    await flush();
    assert.deepEqual([L.swiped(li), L.dialog(), tags(L).length], [was, null, 1]);
    L.click('erase-no');
    await advance(st, 300);
    assert.deepEqual(L.subjects(), ALL);
    assert.deepEqual([L.swiped(L.row(DINNER)), L.row(DINNER).hasAttribute('hidden')], [null, false]);
  }
});

test('only the click of the pointer that swiped is swallowed, come when it may: not another finger\'s, nor a keyboard\'s', async () => {
  // Its own, after another finger has gone down; said of its pointer or not.
  for (const own of [{ pointerId: 1 }, { pointerId: 77 }, {}]) {
    const st = acting();
    const L = await launched(st);
    const a = L.row(DINNER).children[0];
    swipe(L, DINNER, 30);
    L.to(300);
    L.up();
    L.down(BUILD, 300, 200, 2);
    assert.equal(a.dispatch('click', { detail: 1, ...own }).defaultPrevented, true);
    L.scroll(5);
    L.up();
    await advance(st, 3000);
    assert.deepEqual(L.moves, []);
  }
  for (const theirs of [{ pointerId: 2 }, { pointerId: 77 }, {}]) {
    const st = acting();
    const L = await launched(st);
    swipe(L, DINNER, 30);
    L.up();
    L.down(BUILD, 300, 200, 2);
    L.up();
    L.row(BUILD).children[0].dispatch('click', { detail: 1, ...theirs });
    await advance(st, 300);
    assert.deepEqual(L.moves, ['assign /t/work/00000000000000ff']);
  }
  const st = acting();
  const L = await launched(st);
  swipe(L, DINNER, 30);
  L.up();
  key(L.row(BUILD).children[1]);
  assert.equal(L.sheet().title, BUILD);
});

test('a swipe whose lift is never heard of ends with the last finger, and holds nothing after', async () => {
  const st = acting();
  const L = await launched(st);
  const li = L.row(DINNER);
  swipe(L, DINNER, 200);
  st.change((d) => { d.rows[1].subject = 'one'; });
  L.hello();
  await flush();
  L.controllerchange();
  L.touch('touchend', 0);
  await advance(st, 99);
  assert.equal(L.swiped(li)[0], 'past', 'its own end may still come');
  await advance(st, 1);
  assert.deepEqual(L.swiped(li), ['back', 'translateX(0)', 1]);
  await advance(st, 200);
  assert.deepEqual([L.subjects()[1], L.moves, tags(L)], ['one', ['reload'], []]);

  // Its lift, if it comes just after the touch's, is its lift.
  const st2 = acting();
  const K = await launched(st2);
  swipe(K, DINNER, 200);
  K.touch('touchend', 0);
  await advance(st2, 99);
  K.finger.children[0].dispatch('pointerup', { ...K.at, timeStamp: st2.clock });
  await flush();
  assert.deepEqual(tags(K), ['/tag ' + ARCHIVE_DINNER]);

  // A hold's as well: the next press is a press.
  const st3 = acting();
  const J = await launched(st3);
  J.down(BUILD);
  await advance(st3, 500);
  J.touch('touchend', 0);
  await advance(st3, 100);
  J.tap('Cancel');
  await flush();
  swipe(J, DINNER, 200);
  J.up();
  await flush();
  assert.deepEqual(tags(J), ['/tag ' + ARCHIVE_DINNER]);
});

test('no hold fires once the last finger is off, though the pointer\'s own lift is still to come', async () => {
  const st = acting();
  const L = await launched(st);
  L.down(DINNER);
  await advance(st, 450);
  L.touch('touchend', 0);
  await advance(st, 60);
  assert.equal(L.dialog(), null);
  L.up(true);
  await flush();
  assert.deepEqual([L.dialog(), L.moves], [null, ['assign ' + T_DINNER]]);
});

test('a click that comes with the pointer\'s lift not heard of is still the swipe\'s', async () => {
  const st = acting();
  const L = await launched(st);
  const li = L.row(DINNER);
  swipe(L, DINNER, 200);
  L.touch('touchend', 0);
  await advance(st, 10);
  assert.equal(clickOn(L, DINNER).defaultPrevented, true);
  assert.equal(L.swiped(li)[0], 'back');
  await advance(st, 1000);
  assert.deepEqual([L.moves, tags(L)], [[], []]);
});

// clickOn is the click alone, late or not, on the link of subject's row, or
// on an li's: no pointer named, as some engines give it, unless over does.
const clickOn = (L, on, over = {}) => (typeof on === 'string' ? L.row(on) : on).children[0].dispatch('click', { detail: 1, ...over });
const T_BUILD = '/t/work/00000000000000ff';

test('each lift is answered by the click on its own row, once, whichever comes first', async () => {
  for (const id of [{}, { pointerId: 77 }]) {
    for (const first of [BUILD, DINNER]) {
      const st = acting();
      const L = await launched(st);
      swipe(L, DINNER, 30);
      L.up();
      L.down(BUILD, 300, 200, 2);
      L.up();
      const did = [first, first === BUILD ? DINNER : BUILD].map((s) => [s, clickOn(L, s, id).stopped]);
      assert.deepEqual(Object.fromEntries(did), { [DINNER]: true, [BUILD]: false });
      await advance(st, 3000);
      assert.deepEqual(L.moves, ['assign ' + T_BUILD]);
    }
  }
});

test('a tap that its click has answered is no other click\'s: the swipe after it is swallowed by whatever pointer', async () => {
  const st = acting();
  const L = await launched(st);
  L.down(BUILD, 300, 200, 1);
  L.up();
  clickOn(L, BUILD, { pointerId: 1 });
  await flush();
  L.down(DINNER, 300, 100, 8);
  L.to(200);
  L.to(290, 100, 400);
  L.up();
  clickOn(L, DINNER, { pointerId: 1 });
  await advance(st, 1000);
  assert.deepEqual(L.moves, ['assign ' + T_BUILD]);
});

test('a swallowed click doesn\'t drop a tap that waits', async () => {
  const st = acting();
  const L = await launched(st);
  const d = deferred(), server = st.server;
  st.server = (s, url, init) => (init.method === 'HEAD' ? d.promise.then(() => server(s, url, init)) : server(s, url, init));
  swipe(L, DINNER, 30);
  L.up();
  st.onLine = false;
  L.down(BUILD, 300, 200, 2);
  L.up();
  clickOn(L, BUILD, { pointerId: 2 });
  assert.equal(clickOn(L, DINNER, { pointerId: 1 }).defaultPrevented, true);
  await advance(st, 300);
  assert.deepEqual([L.heads(), L.moves], [[T_BUILD], []]);
  d.resolve();
  await flush();
  assert.deepEqual(L.moves, ['assign ' + T_BUILD]);
});

test('a touch cancelled, or the page hidden, has no click to come: the next tap on that row is a tap', async () => {
  const ends = {
    cancelled: (L) => { L.finger.children[0].dispatch('pointercancel', { ...L.at }); L.touch('touchcancel', 0); },
    hidden: (L) => { L.hide(); L.show(); },
    'lifted, then hidden': (L) => { L.up(); L.hide(); L.show(); },
    'lifted, then another cancelled': (L) => { L.up(); L.touch('touchstart', 1); L.touch('touchcancel', 0); },
  };
  for (const [name, end] of Object.entries(ends)) {
    for (const [subject, to] of [[BUILD, T_BUILD], [DINNER, T_DINNER]]) {
      const st = acting();
      const L = await launched(st);
      swipe(L, DINNER, 30);
      end(L);
      await advance(st, name.startsWith('lifted') ? 300 : 1200);
      // A tap whose own pointer says nothing: all there is is its click.
      L.touch('touchstart', 1);
      L.touch('touchend', 0);
      clickOn(L, subject, { pointerId: 77 });
      await advance(st, 300);
      assert.deepEqual(L.moves, ['assign ' + to], name + ': ' + subject);
    }
  }
});

test('a row let go past the limit, or leaving, is opened by no click, on its link or beside it', async () => {
  for (const reduce of [true, false]) {
    for (const refused of [true, false]) {
      for (const beside of [true, false]) {
        const st = acting({ reduce });
        const L = await launched(st);
        const li = L.row(DINNER);
        if (refused) st.hooks.post = (url) => (url === '/tag' ? tagBody({ ok: false, error: 'notmuch failed' }) : undefined);
        L.click('erase'); // whose question holds the redraw
        L.down(DINNER, 300, 100, 2);
        L.up();
        swipe(L, DINNER, 200);
        L.up();
        await advance(st, 100);
        const toast = L.toast();
        const e = beside ? li.dispatch('click', { detail: 1, pointerId: 2 }) : clickOn(L, li, { pointerId: 2 });
        assert.deepEqual([e.stopped, e.defaultPrevented], [false, true]);
        await advance(st, 3000);
        assert.deepEqual([L.moves, L.toast()], [[], toast], JSON.stringify({ reduce, refused, beside }));
      }
    }
  }
  // Archived from its sheet, it is leaving too.
  const st = acting();
  const L = await launched(st);
  const li = L.row(DINNER);
  await L.hold(DINNER);
  L.tap('Archive');
  await advance(st, 50);
  assert.equal(li.hasAttribute('data-leaving'), true);
  clickOn(L, li);
  await advance(st, 1000);
  assert.deepEqual(L.moves, []);
});

test('a tap on a row on its way back is a tap on that row', async () => {
  const st = acting();
  const L = await launched(st);
  const li = L.row(DINNER);
  swipe(L, DINNER, 100);
  L.up();
  await advance(st, 80);
  // The finger is on what the link has left bare, which takes no pointer:
  // the row itself.
  L.down(null);
  li.dispatch('pointerdown', { pointerId: 2, clientX: 350, clientY: 100, button: 0 });
  li.dispatch('pointerup', { pointerId: 2, clientX: 350, clientY: 100, timeStamp: st.clock });
  L.touch('touchend', 0);
  assert.equal(li.dispatch('click', { detail: 1, pointerId: 2 }).defaultPrevented, true);
  await advance(st, 300);
  assert.deepEqual(L.moves, ['assign ' + T_DINNER]);
});

test('the end of a swipe or a pull asks for the way out too, though something else holds the redraw', async () => {
  const st = acting();
  const L = await launched(st);
  L.click('erase');
  swipe(L, DINNER, 100);
  L.up();
  await advance(st, 80);
  L.down(BUILD, 300, 200, 2);
  L.up(true);
  await advance(st, 119);
  assert.deepEqual(L.moves, []);
  await advance(st, 1);
  assert.deepEqual(L.moves, ['assign /t/work/00000000000000ff']);

  const st2 = acting();
  const K = await launched(st2);
  await advance(st2, 1000);
  K.click('erase');
  K.down(null);
  K.page(-60);
  K.controllerchange();
  K.up();
  await advance(st2, 200);
  assert.deepEqual(K.moves, []);
  K.page(0);
  await flush();
  assert.deepEqual(K.moves, ['reload']);
});

test('a swipe begins only on a row that still stands: one archived by a key under the finger is left alone', async () => {
  const st = acting();
  const L = await launched(st);
  const li = L.row(DINNER);
  L.down(DINNER);
  key(li.children[1]);
  key(button(L, 'Archive'));
  await flush();
  L.to(250);
  rest(L, li);
  L.to(50, 100, 400);
  L.up(true);
  await advance(st, 300);
  assert.deepEqual([tags(L), L.moves, L.subjects()], [['/tag ' + ARCHIVE_DINNER], [], [BUILD, MANY, OLD]]);
  assert.equal(L.toast(), 'Archived: Dinner Friday? | Undo');
});

test('no gesture is taken on an erased shell, nor on a page not in sight', async () => {
  for (const name of ['erasing', 'a failed erase', 'hidden']) {
    const { st, L, n } = await pulling();
    if (name === 'hidden') L.hide();
    else {
      const d = deferred();
      st.hooks.tx = (mode) => (mode !== 'readwrite' ? undefined : name === 'erasing' ? d.promise : 'abort');
      L.click('erase');
      L.click('erase-yes');
      await flush();
    }
    const li = L.row(DINNER), was = L.toast();
    swipe(L, DINNER, 200);
    rest(L, li);
    L.up(true);
    await advance(st, 1000);
    assert.deepEqual([tags(L), L.toast()], [[], was], name);
    L.down(null);
    L.page(-90);
    assert.deepEqual([n(), L.pulled()], [0, 0], name);
    L.up();
    L.page(0);
    await flush();
    assert.equal(n(), 0, name);
  }
});

// ---- the pull (docs/phone-local.md "As built: 3c") -------------------------------

test('a pull is one finger that came down with the page at its top and at rest, and crosses once', () => {
  const T0 = 1e6;
  const down = (n, y, rest, free = true) => {
    const p = new touchJS.Pull();
    p.scroll(0, T0 - rest);
    p.down(n, y, T0, free);
    return p;
  };
  for (const [name, p, crosses] of [
    ['at the top, at rest', down(1, 0, 100), true],
    ['never scrolled', (() => { const q = new touchJS.Pull(); q.down(1, 0, T0, true); return q; })(), true],
    ['a moment after a scroll', down(1, 0, 99), false],
    ['below the top', down(1, 1, 5000), false],
    ['on a bounce', down(1, -20, 5000), false],
    ['two fingers', down(2, 0, 5000), false],
    ['something else has the page', down(1, 0, 5000, false), false],
  ]) {
    assert.deepEqual([p.scroll(-71, T0 + 50), p.scroll(-72, T0 + 60)], [false, crosses], name);
    assert.equal(p.far, crosses ? 72 : 0, name);
    // Back above the limit and over it again is the same gesture.
    assert.deepEqual([p.scroll(-40, T0 + 70), p.scroll(-90, T0 + 80)], [false, false], name);
  }
  // Up, it has the page until the page is back; another finger, or an end, hasn't.
  const p = down(1, 0, 100);
  p.scroll(-50, T0);
  p.up();
  assert.deepEqual([p.back, p.far, p.scroll(-80, T0 + 10), p.far], [true, 50, false, 80]);
  p.scroll(5, T0 + 20);
  assert.deepEqual([p.back, p.far], [false, 0]);
  p.scroll(-80, T0 + 30);
  assert.equal(p.far, 0);
  const q = down(1, 0, 100);
  q.scroll(-50, T0);
  q.end();
  assert.deepEqual([q.far, q.scroll(-90, T0 + 10), q.far], [0, false, 0]);
  const r = down(1, 0, 100);
  r.up();
  assert.equal(r.back, false);
});

const syncs = (L) => sent(L).filter((s) => s.startsWith('/sync')).length;
// pulling is a list at rest whose launch's own sync has gone; n counts
// the syncs since.
const pulling = async (over) => {
  const st = acting(over);
  const L = await launched(st);
  L.hello();
  await advance(st, 1000);
  const was = syncs(L);
  return { st, L, n: () => syncs(L) - was };
};

test('a pull draws the mark with its distance, and is a Sync where the mark is whole, once a gesture', async () => {
  const { st, L, n } = await pulling();
  st.hooks.post = (url) => (url === '/sync' ? tagBody({ ok: true, queued: ['personal', 'work'] }) : undefined);
  assert.equal(L.pulled(), 0);
  L.down(DINNER);
  for (const [y, drawn] of [[-18, 25], [-36, 50], [-71, 99]]) {
    L.page(y);
    assert.deepEqual([L.pulled(), n(), L.popped()], [drawn, 0, false]);
  }
  // Drawn along its stroke: the offset is what isn't drawn yet.
  assert.equal(L.byId['nav-mark'].children[0].styles.strokeDashoffset, '0.01');
  L.page(-72);
  assert.deepEqual([L.pulled(), n(), L.popped()], [100, 1, true]);
  await flush();
  assert.equal(said(L), CHECKING_MAIL);
  L.page(-120);
  assert.deepEqual([L.pulled(), L.popped()], [100, true]);
  L.page(-30);
  L.page(-100);
  L.up();
  L.page(-80);
  L.page(-10);
  assert.deepEqual([L.pulled(), L.popped()], [14, true]);
  L.page(0);
  assert.deepEqual([L.pulled(), n(), L.popped()], [0, 1, false]);
  assert.equal(L.byId['nav-mark'].children[0].styles.strokeDashoffset, '');
  // The next one is another, and the line lasts the button's 60 seconds.
  await advance(st, 1000);
  L.down(DINNER);
  L.page(-72);
  L.page(0);
  L.up();
  await flush();
  assert.equal(n(), 2);
  await advance(st, 59900);
  assert.equal(said(L), CHECKING_MAIL);
  await advance(st, 200);
  assert.notEqual(said(L), CHECKING_MAIL);
  assert.deepEqual([tags(L), L.moves, L.dialog()], [[], [], null]);
});

test('a pull short of 72px, from below the top, on a bounce or with two fingers syncs nothing', async () => {
  const { st, L, n } = await pulling();
  const none = (name) => { assert.deepEqual([n(), L.pulled()], [0, 0], name); };
  L.down(null);
  L.page(-71);
  L.up();
  L.page(0);
  none('short');
  await advance(st, 1000);
  L.page(300);
  await advance(st, 1000);
  L.down(null);
  L.page(0);
  L.page(-90);
  none('from below');
  L.up();
  L.page(-60);
  // Laid on that bounce, and on the page just back from it.
  L.down(null);
  L.page(-90);
  none('on a bounce');
  L.up();
  L.page(0);
  L.down(null);
  L.page(-90);
  none('as it came to rest');
  L.up();
  L.page(0);
  await advance(st, 1000);
  L.down(null);
  L.down(null, 50, 600, 2);
  L.page(-90);
  none('two fingers');
  // No finger at all: the page thrown at its top.
  L.up();
  L.page(0);
  await advance(st, 1000);
  L.page(-90);
  none('thrown');
});

test('a pull during a sync, or with no connection, says what the button does', async () => {
  const { st, L, n } = await pulling();
  const pull = async () => {
    await advance(st, 1000);
    L.down(null);
    L.page(-80);
    L.up();
    L.page(0);
    await flush();
  };
  const held = deferred();
  st.hooks.post = (url) => (url === '/sync' ? held.promise.then(() => 'throw') : undefined);
  L.resync();
  await pull();
  assert.deepEqual([n(), said(L)], [1, 'Checking for mail…']);
  held.resolve();
  await flush();
  assert.equal(L.toast(), '! Sync needs a connection.');
  st.hooks.post = (url) => (url === '/sync' ? 'throw' : undefined);
  await pull();
  assert.deepEqual([n(), L.toast()], [2, '! Sync needs a connection.']);
});

test('whatever ends a pull takes its mark back and syncs nothing', async () => {
  const ends = {
    touchcancel: (L) => L.touch('touchcancel', 0),
    'a second finger': (L) => L.down(null, 50, 600, 2),
    'the page hidden': (L) => L.hide(),
    'a sheet': (L) => L.row(DINNER).children[1].dispatch('click', { detail: 0 }),
  };
  for (const [name, end] of Object.entries(ends)) {
    const { st, L, n } = await pulling();
    L.down(null);
    L.page(-60);
    assert.equal(L.pulled(), 83, name);
    end(L);
    assert.equal(L.pulled(), 0, name);
    L.page(-90);
    L.up();
    L.page(0);
    if (name === 'the page hidden') L.show();
    assert.deepEqual([n(), L.pulled()], [0, 0], name);
    if (name === 'a sheet') L.tap('Cancel');
    await advance(st, 1000);
    const before = n();
    L.down(null);
    L.page(-90);
    assert.equal(n(), before + 1, name + ': the next is free');
  }
});

test('a sheet open, a row swiped or a hold has the page: no pull begins, and a swipe ends one', async () => {
  const { st, L, n } = await pulling();
  await L.hold(DINNER);
  assert.equal(L.sheet().title, DINNER);
  await advance(st, 1000);
  L.down(null);
  L.page(-90);
  assert.deepEqual([n(), L.pulled()], [0, 0]);
  L.up();
  L.page(0);
  L.tap('Cancel');
  await advance(st, 1000);
  // A row on its way back.
  swipe(L, DINNER, 100);
  L.up();
  L.down(null);
  L.page(-90);
  assert.deepEqual([n(), L.pulled()], [0, 0]);
  L.up();
  L.page(0);
  await advance(st, 1000);
  // A swipe, on an engine that let the page go with it.
  L.down(DINNER);
  L.to(250);
  L.page(-90);
  assert.deepEqual([n(), L.pulled()], [0, 0]);
});

test('a retire and an Erase end a pull', async () => {
  let { st, L, n } = await pulling();
  L.down(null);
  L.page(-60);
  st.mark = OTHER;
  L.hello();
  await flush();
  assert.equal(L.pulled(), 0);
  L.page(-90);
  assert.deepEqual([n(), L.moves], [0, []]);
  L.up();
  await flush();
  assert.deepEqual(L.moves, ['replace /']);
  await advance(st, 1000);
  L.page(0);
  await advance(st, 1000);
  L.down(null);
  L.page(-90);
  assert.deepEqual([n(), L.pulled()], [0, 0]);
  ({ st, L, n } = await pulling());
  L.down(null);
  L.page(-60);
  L.click('erase');
  L.click('erase-yes');
  assert.equal(L.pulled(), 0);
  L.page(-90);
  assert.equal(n(), 0);
});

test('a pull holds the page until it is back, or a second has passed', async () => {
  for (const back of [true, false]) {
    const { st, L } = await pulling();
    L.down(null);
    L.page(-60);
    L.controllerchange();
    st.change((d) => { d.rows[1].subject = 'one'; });
    L.hello();
    await flush();
    L.up();
    await advance(st, 500);
    assert.deepEqual([L.moves, L.subjects()[0]], [[], DINNER], 'redrawn or left on the bounce');
    if (back) L.page(0);
    else {
      await advance(st, 499);
      assert.deepEqual([L.moves, L.pulled()], [[], 83]);
      await advance(st, 1);
    }
    await flush();
    assert.deepEqual([L.moves, L.pulled()], [['reload'], 0]);
  }
  // The lift's own 100ms for its click are kept.
  const { st, L } = await pulling();
  L.down(null);
  L.page(-60);
  L.controllerchange();
  L.up();
  L.page(0, 0);
  await advance(st, 99);
  assert.deepEqual(L.moves, []);
  await advance(st, 1);
  assert.deepEqual(L.moves, ['reload']);
});

test('a finger laid on a pull\'s bounce takes it, and its time with it', async () => {
  const { st, L, n } = await pulling();
  L.down(null);
  L.page(-60);
  L.up();
  L.page(-50);
  L.down(null);
  assert.equal(L.pulled(), 0);
  L.page(-90);
  L.up();
  L.page(0);
  await advance(st, 900);
  // The second the first had doesn't end this one.
  L.down(null);
  L.page(-60);
  await advance(st, 500);
  assert.equal(L.pulled(), 83);
  assert.equal(n(), 0);
});

test('a pull begins only while a Sync tap would be taken: not while the page is leaving, nor with one out', async () => {
  let { st, L, n } = await pulling();
  L.tapRow(BUILD);
  await flush();
  assert.equal(L.moves.length, 1);
  await advance(st, 1000);
  L.down(null);
  L.page(-80);
  assert.deepEqual([n(), L.pulled()], [0, 0]);
  L.up();
  L.page(0);
  // It stayed: a pull is one again.
  await advance(st, 10000);
  L.down(null);
  L.page(-80);
  assert.deepEqual([n(), L.pulled()], [1, 100]);

  ({ st, L, n } = await pulling());
  const held = deferred();
  st.hooks.post = (url) => (url === '/sync' ? held.promise.then(() => undefined) : undefined);
  L.resync();
  await advance(st, 1000);
  L.down(null);
  L.page(-80);
  assert.deepEqual([n(), L.pulled()], [1, 0]);
});

test('whatever covers the list ends a pull at once, and none begins under it', async () => {
  const covers = {
    views: (L) => { key(L.byId['to-views']); return () => L.byId.views.close(); },
    find: (L) => { key(L.byId['to-find']); return () => L.byId.find.close(); },
    'a row\'s sheet': (L) => { key(L.row(DINNER).children[1]); return () => key(button(L, 'Cancel')); },
    'the chooser': (L) => { key(L.row(DINNER).children[1]); key(button(L, 'Attention…')); return () => L.dialog().close(); },
  };
  for (const [name, cover] of Object.entries(covers)) {
    const { st, L, n } = await pulling();
    withPreview(st);
    L.down(null);
    L.page(-40);
    assert.equal(L.pulled(), 56, name);
    const close = cover(L);
    assert.ok(L.dialog(), name);
    assert.equal(L.pulled(), 0, name);
    L.page(-80);
    L.up();
    L.page(0);
    await advance(st, 1000);
    L.down(null);
    L.page(-80);
    assert.deepEqual([n(), L.pulled()], [0, 0], name);
    L.up();
    L.page(0);
    close();
    await advance(st, 1000);
    L.down(null);
    L.page(-80);
    assert.deepEqual([n(), L.pulled()], [1, 100], name);
  }
});

test('the lift looks at the distance once more: a pull past the limit is a Sync, though its scroll comes after', async () => {
  const { st, L, n } = await pulling();
  L.down(null);
  L.page(-65);
  L.win.scrollY = -75;
  L.up();
  assert.deepEqual([n(), L.pulled()], [1, 100]);
  L.page(-75);
  L.page(-90);
  L.page(0);
  await flush();
  assert.deepEqual([n(), L.pulled()], [1, 0]);
  // Once a gesture still, and a lift is no scroll: the page is at rest.
  await advance(st, 1000);
  L.down(null);
  L.page(-80);
  L.page(-20);
  L.win.scrollY = -80;
  L.up();
  assert.equal(n(), 2);
  L.page(0);
  await advance(st, 1000);
  L.down(null);
  L.up();
  L.down(null);
  L.page(-80);
  assert.equal(n(), 3);
});

// ---- the mark's motion (docs/phone-local.md "As built: 3c") ---------------------------

// emptied is a pulling list with no rows: the empty mark is what a pull draws.
const emptied = async (over) => {
  const st = acting(over);
  st.change((d) => { d.rows = []; });
  const L = await launched(st);
  L.hello();
  await advance(st, 1000);
  assert.equal(L.byId.list.hasAttribute('data-empty'), true);
  return { st, L };
};
// pullAt is a pull past the limit and back, at once; it gives when it crossed.
const pullAt = (st, L) => {
  L.resync();
  return st.clock;
};
// lines records every word the line says from now on.
const lines = (L) => {
  const got = [];
  const line = L.byId.launch, desc = Object.getOwnPropertyDescriptor(Object.getPrototypeOf(line), 'textContent');
  Object.defineProperty(line, 'textContent', { get() { return desc.get.call(this); }, set(v) { got.push(v); desc.set.call(this, v); }, configurable: true });
  return got;
};
// toasts: every toast drawn from now on, by its words.
const toasts = (L) => {
  const got = [], s = L.byId.status, set = s.replaceChildren;
  s.replaceChildren = function (...a) { set.apply(this, a); got.push(a.map((c) => c.textContent).find(Boolean)); };
  return got;
};

test('with no rows a pull draws the empty mark\'s ink, not the one over the title, and pops it', async () => {
  const { st, L } = await emptied();
  L.down(null);
  L.page(-36);
  assert.deepEqual([L.pulled(), L.drew(L.byId.ink), L.drew(L.byId['nav-mark'].children[0]), L.popped()], [50, 50, 0, false]);
  L.page(-72);
  assert.deepEqual([L.pulled(), L.popped(), L.motion()], [100, true, 'big']);
  L.up();
  L.page(-40);
  L.page(0);
  assert.deepEqual([L.pulled(), L.popped(), L.motion()], [0, false, 'big']);
  assert.equal(L.byId.ink.styles.strokeDashoffset, '');
  await advance(st, 0);
});

test('while a Sync is out the row\'s mark retraces; once the list is checked it ends whole and fades, and the toast says nothing new once', async () => {
  const { st, L } = await pulling();
  const t0 = pullAt(st, L);
  const got = toasts(L);
  assert.equal(L.motion(), 'loop');
  await advance(st, 2200);
  assert.deepEqual([L.motion(), said(L)], ['loop', CHECKING_MAIL]);
  L.stream().say('sync', { account: 'personal', op: 'pull' });
  L.stream().say('sync', { account: 'work', op: 'pull' });
  // The words go with the sync; the mark goes on retracing.
  assert.deepEqual([L.motion(), said(L)], ['loop', '']);
  const n = L.checkins();
  await advance(st, 500);
  assert.equal(L.checkins(), n + 1);
  // Checked, nothing new: it ends where the mark is whole, the second
  // cycle's end, and not before.
  await advance(st, t0 + 2999 - st.clock);
  assert.equal(L.motion(), 'loop');
  await advance(st, 1);
  assert.deepEqual([L.motion(), said(L), L.toast()], ['fade', '', 'No new mail']);
  // Whole, it fades, and then nothing of it is drawn.
  await advance(st, 799);
  assert.equal(L.motion(), 'fade');
  await advance(st, 1);
  assert.deepEqual([L.motion(), L.toast()], [null, 'No new mail']);
  await advance(st, 1699);
  assert.equal(L.toast(), 'No new mail');
  await advance(st, 1);
  assert.deepEqual(got, ['No new mail']);
  assert.deepEqual([L.motion(), L.toast()], [null, null]);
});

test('a pull as the row\'s mark fades ends the fade and draws it; a touch that pulls nothing leaves the fade', async () => {
  const { st, L } = await pulling();
  const t0 = pullAt(st, L);
  await flush();
  L.stream().say('sync', { account: 'personal', op: 'pull' });
  L.stream().say('sync', { account: 'work', op: 'pull' });
  await advance(st, t0 + 1500 - st.clock);
  assert.equal(L.motion(), 'fade');
  L.down(DINNER);
  assert.equal(L.motion(), 'fade');
  L.page(-36);
  assert.deepEqual([L.motion(), L.pulled(), L.popped()], [null, 50, false]);
  // And its timer is gone with it: nothing ends what a new Sync begins.
  L.page(-72);
  assert.deepEqual([L.motion(), L.popped()], ['loop', true]);
  L.up();
  L.page(0);
  await advance(st, 800);
  assert.equal(L.motion(), 'loop');
});

test('new mail on an empty inbox: the empty mark ends its cycle, pops and fades as the rows arrive, and the toast counts it', async () => {
  const { st, L } = await emptied();
  const t0 = pullAt(st, L);
  const got = toasts(L);
  await advance(st, 800);
  st.change((d) => { d.rows = goodDoc().rows.slice(0, 1); });
  L.stream().say('sync', { account: 'personal', op: 'pull' });
  L.stream().say('sync', { account: 'work', op: 'pull' });
  await advance(st, 500);
  // The row is drawn; the mark finishes its cycle first.
  assert.deepEqual([L.subjects(), L.byId.list.hasAttribute('data-empty'), L.motion()], [[DINNER], false, 'big']);
  await advance(st, t0 + 1500 - st.clock);
  assert.equal(L.motion(), 'new');
  await advance(st, 799);
  assert.equal(L.motion(), 'new');
  await advance(st, 1);
  assert.equal(L.motion(), null);
  assert.deepEqual(got, ['1 new']);
});

test('a row new among others, or a message new in one, is counted; a list that only changed is not new mail', async () => {
  const NEW = { ...goodDoc().rows[0], thread: '0000000000000fff', url: '/t/personal/0000000000000fff', subject: 'New', unread: true, ids: ['n@x.example'], msg: 'n@x.example', rest: [] };
  for (const [name, change, pulled, want] of [
    ['a new thread', (d) => { d.rows.unshift(NEW); }, true, '1 new'],
    ['a new thread, read', (d) => { d.rows.unshift({ ...NEW, unread: false }); }, true, 'Updated'],
    ['a message in a thread there', (d) => { d.rows[0].unread = true; d.rows[0].ids = d.rows[0].ids.concat('n@x.example'); }, true, '1 new'],
    ['a thread read', (d) => { d.rows[0].unread = false; }, false, 'No new mail'],
    ['mail the list doesn\'t show', () => {}, true, 'Updated'],
  ]) {
    const { st, L } = await pulling();
    pullAt(st, L);
    const got = toasts(L);
    st.change(change);
    L.stream().say('sync', { account: 'personal', op: 'pull', changed: pulled });
    L.stream().say('sync', { account: 'work', op: 'pull' });
    await advance(st, 1500);
    // The row's mark fades, new mail or not: the empty mark is nobody's
    // answer while there are rows.
    assert.deepEqual([L.motion(), got], ['fade', [want]], name);
    await advance(st, 800);
    assert.equal(L.motion(), null, name);
  }
});

test('a Sync\'s answer never covers a standing Undo', async () => {
  const { st, L } = await pulling();
  await L.hold(DINNER);
  L.tap('Archive');
  await flush();
  assert.match(L.toast(), /Undo/);
  const undo = L.toast();
  pullAt(st, L);
  const got = toasts(L);
  L.stream().say('sync', { account: 'personal', op: 'pull', changed: false });
  L.stream().say('sync', { account: 'work', op: 'pull' });
  await advance(st, 1500);
  assert.deepEqual([L.motion(), got, L.toast()], ['fade', [], undo]);
});

test('a Sync refused, with no connection, held off or timed out ends the mark at its cycle\'s end, never saying nothing new', async () => {
  for (const [name, a] of [
    ['refused', () => tagBody({ ok: false, status: 503, error: 'sync unavailable' })],
    ['no connection', () => 'throw'],
    ['held off', () => tagBody({ ok: true, queued: [], wait: 12 })],
  ]) {
    const { st, L } = await emptied();
    st.hooks.post = (url) => (url === '/sync' ? a() : undefined);
    const t0 = pullAt(st, L);
    const got = toasts(L);
    await flush();
    assert.equal(L.motion(), 'big', name);
    await advance(st, t0 + 1499 - st.clock);
    assert.equal(L.motion(), 'big', name);
    await advance(st, 1);
    assert.equal(L.motion(), 'done', name);
    await advance(st, 800);
    assert.deepEqual([L.motion(), got.some((w) => /new|Updated/.test(w))], [null, false], name);
  }
  // No word of the sync's end in its 60 seconds.
  let { st, L } = await emptied();
  let t0 = pullAt(st, L), got = toasts(L);
  await advance(st, 59999);
  assert.equal(L.motion(), 'big');
  await advance(st, t0 + 60000 - st.clock);
  assert.equal(L.motion(), 'done');
  assert.equal(got.some((w) => /new|Updated/.test(w)), false);
  // The sync ended, and the check-in after it had no connection.
  ({ st, L } = await emptied());
  t0 = pullAt(st, L);
  got = toasts(L);
  await flush();
  st.server = () => 'throw';
  L.stream().say('sync', { account: 'personal', op: 'pull' });
  L.stream().say('sync', { account: 'work', op: 'pull' });
  await advance(st, t0 + 1500 - st.clock);
  assert.equal(L.motion(), 'done');
  await advance(st, 3000);
  assert.deepEqual([L.motion(), got.some((w) => /new|Updated/.test(w))], [null, false]);
});

test('with no check-in after the sync, the mark waits four seconds for one, then ends with no word', async () => {
  const { st, L } = await pulling();
  const t0 = pullAt(st, L);
  const got = toasts(L);
  await flush();
  const held = deferred();
  st.server = (s, url) => (url === '/phone/checkin' ? held.promise : defaultServer(s, url));
  L.stream().say('sync', { account: 'personal', op: 'pull' });
  L.stream().say('sync', { account: 'work', op: 'pull' });
  const quiet = st.clock;
  await advance(st, 3999);
  assert.equal(L.motion(), 'loop');
  // Known at four seconds; whole at the end of the cycle it is in.
  const end = t0 + Math.ceil((quiet + 4000 - t0) / 1500) * 1500;
  await advance(st, end - 1 - st.clock);
  assert.equal(L.motion(), 'loop');
  await advance(st, 1);
  assert.deepEqual([L.motion(), got.some((w) => /new|Updated/.test(w))], ['fade', false]);
});

test('under Reduce Motion the mark ends as soon as the answer is known, with no cycle to finish', async () => {
  const { st, L } = await pulling({ reduce: true });
  const t0 = pullAt(st, L);
  await advance(st, 200);
  L.stream().say('sync', { account: 'personal', op: 'pull' });
  L.stream().say('sync', { account: 'work', op: 'pull' });
  await advance(st, 500);
  assert.ok(st.clock < t0 + 1500);
  assert.deepEqual([L.motion(), said(L), L.toast()], ['fade', '', 'No new mail']);
});

test('the page leaving the front ends the mark\'s motion with no word, and a pull begins another', async () => {
  const { st, L } = await emptied();
  pullAt(st, L);
  await flush();
  assert.equal(L.motion(), 'big');
  L.hide();
  assert.equal(L.motion(), null);
  L.show();
  await flush();
  L.stream().say('sync', { account: 'personal', op: 'pull' });
  L.stream().say('sync', { account: 'work', op: 'pull' });
  await advance(st, 6000);
  assert.deepEqual([L.motion(), said(L)], [null, '']);
});

test('the last row cleared by a write here draws the empty mark; a load or a refresh into an empty list doesn\'t, and rows end it', async () => {
  let st = acting();
  st.change((d) => { d.rows = d.rows.slice(0, 1); });
  let L = await launched(st);
  assert.equal(L.motion(), null);
  await L.act(DINNER, 'Archive');
  assert.equal(L.motion(), 'draw');
  await advance(st, 200);
  assert.deepEqual([L.byId.list.hasAttribute('data-empty'), L.motion()], [true, 'draw']);
  // Undone, the row is back and the mark is the faint one again.
  key(L.byId.status.children.find((c) => c.is('button.undo')));
  await advance(st, 1000);
  assert.deepEqual([L.subjects(), L.motion()], [[DINNER], null]);
  // A write that leaves the row draws nothing.
  await L.act(DINNER, 'Unstar');
  await flush();
  assert.equal(L.motion(), null);
  // A load into an empty list, and a refresh that empties it.
  st = acting();
  st.change((d) => { d.rows = []; });
  L = await launched(st);
  assert.deepEqual([L.byId.list.hasAttribute('data-empty'), L.motion()], [true, null]);
  st = acting();
  L = await launched(st);
  st.change((d) => { d.rows = []; });
  L.hello();
  await advance(st, 1000);
  assert.deepEqual([L.byId.list.hasAttribute('data-empty'), L.motion()], [true, null]);
  // A pull on the emptied list takes the empty mark over from its draw.
  st = acting();
  st.change((d) => { d.rows = d.rows.slice(0, 1); });
  L = await launched(st);
  L.hello();
  await advance(st, 1000);
  await L.act(DINNER, 'Archive');
  await advance(st, 1000);
  assert.equal(L.motion(), 'draw');
  pullAt(st, L);
  assert.equal(L.motion(), 'big');
  await flush();
  L.stream().say('sync', { account: 'personal', op: 'pull' });
  L.stream().say('sync', { account: 'work', op: 'pull' });
  await advance(st, 1500);
  assert.equal(L.motion(), 'done');
  await advance(st, 800);
  assert.equal(L.motion(), null);
});

// ---- what the third review of 3b found ----------------------------------------------

test('a write\'s outcome is the last word over a tap whose HEAD is out past its time', async () => {
  for (const reload of [false, true]) {
    const st = acting();
    const L = await launched(st);
    const write = holdPost(st);
    await L.act(BUILD, 'Archive');
    await advance(st, 200);
    if (reload) L.controllerchange();
    st.onLine = false;
    const d = deferred(), server = st.server;
    st.server = (s, url, init) => (init.method === 'HEAD' ? d.promise.then(() => 'throw') : server(s, url, init));
    L.tapRow(DINNER);
    await flush();
    assert.deepEqual(L.heads(), [T_DINNER]);
    st.clock += 2100;
    await write.go();
    d.resolve();
    await flush();
    if (reload) {
      assert.deepEqual(L.moves, ['reload']);
      assert.equal(JSON.parse(st.session.get('pneu:flash')).undo.id, 'ab1');
    } else assert.deepEqual([L.moves, L.toast()], [[], 'Archived: ' + BUILD + ' | Undo']);
  }
});

test('rows whose 7 days end while fresh ones wait give way to those, not to the older record', async () => {
  const A0 = rec(elsewhereText('A'), NOW - 60000);
  const st = acting({ idb: new Map([['reset', M], ['copy', A0]]) });
  st.hooks.tx = (mode, ops) => (ops.some((o) => o[0] === 'put' && o[1] === 'copy') ? 'fail' : undefined);
  const L = await launched(st);
  assert.deepEqual(L.subjects(), ALL);
  L.hide();
  await suspended(st, 7 * DAY - 1000);
  st.idb.set('copy', { ...A0, proved: st.clock });
  st.change((d) => { d.rows[1].subject = 'C'; });
  L.show();
  L.touch('touchstart', 1);
  await flush();
  assert.deepEqual(L.subjects(), ALL);
  offline(st);
  await suspended(st, 2000);
  L.touch('touchend', 0);
  await suspended(st, 100);
  assert.equal(L.subjects()[1], 'C');
});

test('a reload asked for before the page\'s elements exist is made once they do', async () => {
  const st = acting();
  const L = launch(st, { readyState: 'loading', hidden: true });
  await flush();
  L.controllerchange();
  L.show();
  await flush();
  assert.deepEqual(L.moves, []);
  L.loaded();
  await flush();
  assert.deepEqual(L.moves, ['reload']);
});

test('rows proved by the server\'s latest word are owed no check-in though another window renews the older record each time', async () => {
  const A0 = rec(elsewhereText('A'), NOW - 60000);
  const st = acting({ idb: new Map([['reset', M], ['copy', A0]]) });
  st.hooks.tx = (mode, ops) => (ops.some((o) => o[0] === 'put' && o[1] === 'copy') ? 'fail' : undefined);
  const L = await launched(st);
  st.hooks.tx = undefined;
  const server = st.server;
  st.server = (s, url, init) => {
    if (url === '/phone/snapshot') st.idb.set('copy', { ...A0, proved: ++st.clock });
    return server(s, url, init);
  };
  const n = [L.checkins(), L.snapshots()];
  L.hello();
  await advance(st, 183000);
  assert.deepEqual([L.checkins(), L.snapshots()], [n[0] + 1, n[1] + 1]);
  assert.deepEqual([L.copy(), L.subjects()], ['proved', ALL]);
});

test('rows in memory that the server vouches for are as fresh as its answer, though another window renews the older record', async () => {
  const A0 = rec(elsewhereText('A'), NOW - 60000);
  const st = acting({ idb: new Map([['reset', M], ['copy', A0]]) });
  st.hooks.tx = (mode, ops) => (ops.some((o) => o[0] === 'put' && o[1] === 'copy') ? 'fail' : undefined);
  const L = await launched(st);
  st.hooks.tx = undefined;
  const server = st.server;
  st.server = (s, url, init) => {
    if (url === '/phone/snapshot') st.idb.set('copy', { ...A0, proved: ++st.clock });
    return server(s, url, init);
  };
  await suspended(st, 7 * DAY - 5000);
  st.idb.set('copy', { ...A0, proved: st.clock });
  const n = [L.checkins(), L.snapshots()];
  L.hello();
  await flush();
  assert.deepEqual([L.checkins(), L.snapshots()], [n[0] + 1, n[1] + 1]);
  await advance(st, 183000);
  assert.deepEqual([L.copy(), L.subjects()], ['proved', ALL]);
  assert.equal(L.text('launch'), 'Loaded 3 minutes ago · not saved on this phone');
});

test('rows vouched for again aren\'t said to be saved while the store holds others', async () => {
  const st = acting();
  const L = await launched(st);
  assert.equal(L.text('launch'), '');
  L.touch('touchstart', 1);
  st.idb.set('copy', rec(elsewhereText('A'), st.clock));
  const d = deferred(), server = st.server;
  st.server = (s, url, init) => (url === '/phone/snapshot' ? d.promise.then(() => server(s, url, init)) : server(s, url, init));
  L.hello();
  await flush();
  assert.equal(L.text('launch'), "Loaded just now · couldn't save");
  d.resolve();
  await flush();
  assert.equal(L.text('launch'), '');
});

test('a retire\'s move begun as the page hides is asked for once more on its return', async () => {
  const st = acting();
  const L = await launched(st);
  L.tapRow(DINNER);
  L.touch('touchstart', 1);
  st.mark = OTHER;
  L.hello();
  await flush();
  assert.deepEqual(L.moves, ['assign ' + T_DINNER]);
  L.pagehide();
  L.hide();
  assert.deepEqual(L.moves, ['assign ' + T_DINNER, 'replace /']);
  L.pageshow(true);
  L.show();
  await flush();
  assert.deepEqual(L.moves, ['assign ' + T_DINNER, 'replace /', 'replace /']);
});

test('compose goes online to /compose, writing no handoff, and says so with no connection; dead once retired', async () => {
  let st = acting();
  let L = await launched(st);
  const before = new Map(st.session);
  L.control('to-compose');
  await flush();
  assert.deepEqual(L.moves, ['assign /compose']);
  // The card's way back is the shell's own (section 9): no pneu:from from here.
  assert.equal(st.session.has('pneu:from'), before.has('pneu:from'));
  assert.equal(st.session.get('pneu:from'), before.get('pneu:from'));
  const [st2, L2] = await doubtful['the phone says so']();
  st2.head = () => 'throw';
  L2.control('to-compose');
  await flush();
  assert.deepEqual([L2.moves, L2.toast()], [[], '! A new message needs a connection.']);
  st = acting();
  L = await launched(st);
  st.mark = OTHER;
  L.hello();
  await flush();
  L.byId['to-compose'].dispatch('click', { detail: 1 });
  await flush();
  assert.deepEqual(L.moves.filter((m) => m.includes('/compose')), []);
});

test('compose\'s tap ends a pull', async () => {
  const { L, n } = await pulling();
  L.down(null);
  L.page(-40);
  assert.equal(L.pulled(), 56);
  L.byId['to-compose'].dispatch('click', { detail: 1 });
  assert.equal(L.pulled(), 0);
  L.page(-90);
  L.up();
  assert.equal(n(), 0);
});
