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
        attn: 'now', by: 'model', msg: 'a2@x.example', why: { kind: 'person', by: 'model', mine: false }, sec: 'now', snip: 'Are we still on?' },
      { account: 'work', thread: '00000000000000ff', url: '/t/work/00000000000000ff', ids: ['w1@y.example'], rest: [], heavy: false,
        authors: 'GitHub', subject: '[pneu] build passed', total: 1, unread: false, flagged: false, attach: true, ts: 1796900000,
        attn: 'today', by: 'auto', msg: 'w1@y.example', why: { kind: 'notification', by: 'rule', mine: false }, sec: 'today', snip: '' },
      { account: 'work', thread: '0000000000000100', url: '/t/work/0000000000000100', ids: [], rest: [], heavy: true,
        authors: 'A long thread', subject: 'Many', total: 600, unread: false, flagged: false, attach: false, ts: 1796800000,
        attn: 'today', by: 'none', msg: '', why: null, sec: 'today', snip: 'the newest' },
      { account: 'personal', thread: '0000000000000101', url: '/t/personal/0000000000000101', ids: ['u1@z.example'], rest: [], heavy: false,
        authors: 'Unsorted', subject: 'Before sorting', total: 1, unread: false, flagged: false, attach: false, ts: 1796700000,
        attn: '', by: '', msg: '', why: null, sec: 'today', snip: '' },
    ],
    fold: [{ view: 'later', name: 'Later', authors: 'Dentist', count: '1,234', more: true, href: '/later' },
      { view: 'noise', name: 'Noise', authors: '', count: '2', more: false, href: '/noise' }],
    more: false, unsorted: 0,
  };
}
const goodText = (f) => {
  const d = goodDoc();
  if (f) f(d);
  return JSON.stringify(d);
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
    '50 rows': (d) => { while (d.rows.length < 50) d.rows.push({ ...d.rows[1] }); },
    'not sectioned': (d) => { d.sections = false; d.rows.forEach((r) => { r.sec = ''; }); d.fold = []; },
    'a failed account, its rows gone': (d) => { d.failed = ['work']; d.rows = d.rows.filter((r) => r.account !== 'work'); },
    'no rows': (d) => { d.rows = []; },
    'an account escaped in its url': (d) => { d.accounts.push('a.b_c-d'); d.rows[1].account = 'a.b_c-d'; d.rows[1].url = '/t/a.b_c-d/00000000000000ff'; },
    'a why with no kind': (d) => { d.rows[0].why.kind = ''; },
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
    '51 rows': (d) => { while (d.rows.length < 51) d.rows.push({ ...d.rows[1] }); },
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

test('the line under the title says the copy\'s state in a few words', () => {
  const now = new Date(2026, 11, 14, 15, 0).getTime();
  const line = (s) => P.syncLine({ copy: 'stored', at: now, status: 'ok', unsaved: false, erased: false, ...s }, now);
  const rows = [
    [{ copy: 'none', status: 'checking' }, 'Nothing is saved on this phone yet. It needs a connection.'],
    [{ copy: 'none', status: 'offline' }, 'Nothing is saved on this phone, and there is no connection.'],
    [{ copy: 'none', status: 'failed' }, "Nothing is saved on this phone yet · couldn't check"],
    [{ copy: 'none', status: 'ok' }, 'Nothing is saved on this phone yet.'],
    [{ copy: 'none', erased: true }, 'Nothing is saved on this phone.'],
    [{ copy: 'proved' }, 'Updated just now'],
    [{ copy: 'proved', at: now - 60000 }, 'Updated 1 minute ago'],
    [{ copy: 'proved', at: now - 59 * 60000 }, 'Updated 59 minutes ago'],
    [{ copy: 'proved', at: now - 3600000 }, 'Updated 1 hour ago'],
    [{ copy: 'proved', at: now - 5 * 3600000 }, 'Updated 5 hours ago'],
    [{ copy: 'proved', at: now - 2 * DAY }, 'Updated Dec 12'],
    [{ copy: 'proved', unsaved: true }, 'Updated just now · not saved on this phone'],
    [{ copy: 'memory' }, 'Not saved on this phone'],
    [{ copy: 'stored', status: 'checking', at: new Date(2026, 11, 14, 9, 5).getTime() }, 'Checking · saved copy from 9:05 AM'],
    [{ copy: 'stored', status: 'offline', at: new Date(2026, 11, 12, 9, 5).getTime() }, 'Saved copy from Dec 12 · no connection'],
    [{ copy: 'stored', status: 'failed' }, "Saved copy from 3:00 PM · couldn't check"],
    [{ copy: 'stored', status: 'ok' }, 'Saved copy from 3:00 PM'],
  ];
  for (const [s, want] of rows) assert.equal(line(s), want, JSON.stringify(s));
});

// ---- the whole script, in a page of fakes ----------------------------------

const ORIGIN = 'https://host.tailnet-example.ts.net:7321';
const SHELL_SCOPE = ORIGIN + '/phone/app/';
const PUSH_SCOPE = ORIGIN + '/phone/push/';
const CHECKIN_INIT = { cache: 'no-store', credentials: 'same-origin', redirect: 'manual', headers: {} };
const PROBE_INIT = { cache: 'no-store', credentials: 'same-origin', redirect: 'manual', headers: { 'Service-Worker': 'script' } };
const SNAPSHOT_INIT = CHECKIN_INIT;
// The phone's clock in the tests that set one: 3 PM on 2026-12-14, here.
const NOW = new Date(2026, 11, 14, 15, 0).getTime();

function deferred() {
  let resolve, reject;
  const promise = new Promise((a, b) => { resolve = a; reject = b; });
  return { promise, resolve, reject };
}

// once is a hook that acts on its first call alone.
function once(f) {
  let used = false;
  return (...a) => (used ? undefined : (used = true, f(...a)));
}

async function flush() {
  for (let i = 0; i < 300; i++) await new Promise((r) => setImmediate(r));
}

// An answer as the fake server gives one: from pneu (Pneu-Instance) unless
// instance is null.
const answer = (status, ctype, text, over = {}) => ({ status, ctype, body: text, instance: 'i1', ...over });
const sessionAnswer = (mark, oldest = 1, snapshot = '') =>
  answer(200, 'application/json', `{"version":1,"session":true,"reset":"${mark}","oldest":${oldest},"snapshot":"${snapshot}"}`);
const snapshotAnswer = (text) => answer(200, 'application/json', text);

// defaultServer answers as pneu does: the check-in with st.snap's hash
// ("" with none), and the snapshot with st.snap.
function defaultServer(st, url) {
  if (url === '/phone/checkin') return sessionAnswer(st.mark, 1, st.snap ? sha(st.snap) : '');
  if (url === '/phone/snapshot' && st.snap) return snapshotAnswer(st.snap);
  if (url === '/phone/app/worker.js') return answer(200, 'text/javascript', '//');
  return answer(404, 'text/plain', 'not found');
}

// phone is what outlives one launch: the registrations, Cache Storage, the
// copy's database, the server, the clock, and a log of every effect in
// order (st.log). Hooks (st.hooks) hold or change one kind of call: each
// is called with the call and returns undefined for the default.
// registerSlot is the slot a registration register() makes holds its
// worker in. snap is the snapshot the server would send (none: null),
// clock the phone's time in ms (undefined: the real one).
function phone(over = {}) {
  const st = {
    mark: M, standalone: true, referrer: '', controller: true, registerSlot: 'active',
    caches: new Set(['pneu-shell-v1']), regs: [], idb: new Map([['reset', M]]), dbExists: true,
    log: [], hooks: {}, server: defaultServer, snap: null, clock: undefined, ...over,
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
// template holds.
const ELEMENT_IDS = { list: 'main', launch: 'span', note: 'p', rows: 'ol', fold: 'nav', erase: 'button', ask: 'div', 'erase-yes': 'button', 'erase-no': 'button' };
const HIDDEN_IDS = ['list', 'note', 'erase', 'ask'];
const ICONS = ['now', 'inbox', 'later', 'noise', 'starred', 'attach'];

// launch runs the whole script (shell-list.js, then shell.js, as the
// document loads them) as an admitted Home Screen launch (unless st says
// otherwise) over st, and returns the page.
function launch(st, opts = {}) {
  const attrs = new Map();
  const docOn = {};
  const winOn = {};
  const L = { fetches: [], frames: [], sw: [], swOn: {}, moves: [], idbOpens: 0, errors: [], created: [], attrs, docOn, winOn, errorsExpected: false };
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
  const win = {
    scrollY: 0,
    addEventListener(t, f) { (winOn[t] ||= []).push(f); },
    scrollTo(x, y) { this.scrollY = y; },
  };
  // An element as far as the scripts may use one: attributes, children,
  // text, clones and click listeners. Markup never goes in: every way of
  // parsing a string as HTML is a misuse.
  class El {
    constructor(tag) {
      this.tagName = tag.toUpperCase();
      this.attrs = new Map();
      this.children = [];
      this.text = '';
      this.on = {};
    }
    setAttribute(k, v) {
      misuse(typeof k === 'string' && !/^on/i.test(k) && !['style', 'srcdoc', 'src'].includes(k.toLowerCase()), 'setAttribute ' + k);
      this.attrs.set(k, String(v));
    }
    getAttribute(k) { return this.attrs.has(k) ? this.attrs.get(k) : null; }
    removeAttribute(k) { this.attrs.delete(k); }
    hasAttribute(k) { return this.attrs.has(k); }
    appendChild(c) {
      misuse(c instanceof El, 'appendChild of something not an element');
      this.children.push(c);
      return c;
    }
    replaceChildren(...a) {
      misuse(a.length === 0, 'replaceChildren with nodes');
      this.children = [];
      this.text = '';
      // A list emptied is a page that shrinks: the browser's scroll goes.
      if (this === byId.rows) win.scrollY = 0;
    }
    get textContent() { return this.text + this.children.map((c) => c.textContent).join(''); }
    set textContent(v) { this.children = []; this.text = String(v); }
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
      c.children = this.children.map((k) => k.cloneNode(true));
      return c;
    }
    addEventListener(t, f) { (this.on[t] ||= []).push(f); }
    click() { for (const f of this.on.click || []) guarded(f)({}); }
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
  const byId = {};
  for (const [id, tag] of Object.entries(ELEMENT_IDS)) {
    byId[id] = new El(tag);
    if (HIDDEN_IDS.includes(id)) byId[id].attrs.set('hidden', '');
  }
  byId.icons = new El('template');
  byId.icons.content = new El('fragment');
  for (const name of ICONS) {
    const svg = new El('svg');
    svg.attrs.set('class', 'ico');
    svg.attrs.set('data-ico', name);
    byId.icons.content.children.push(svg);
  }
  const line = byId.launch;
  L.line = line;
  L.byId = byId;
  L.win = win;
  const doc = {
    readyState: opts.readyState || 'interactive',
    visibilityState: opts.hidden ? 'hidden' : 'visible',
    referrer: st.referrer,
    documentElement: {
      setAttribute(k, v) { attrs.set(k, String(v)); },
      getAttribute(k) { return attrs.has(k) ? attrs.get(k) : null; },
      removeAttribute(k) { attrs.delete(k); },
      hasAttribute(k) { return attrs.has(k); },
    },
    addEventListener(t, f) { (docOn[t] ||= []).push(f); },
    getElementById(id) { return byId[id] || null; },
    createElement(tag) {
      L.created.push(tag);
      return new El(tag);
    },
    write() { misuse(false, 'document.write'); },
    writeln() { misuse(false, 'document.writeln'); },
  };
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
  // The copy's database as IndexedDB runs one: a write in a readonly
  // transaction throws; a transaction's requests succeed first, each
  // request's result set then, and the transaction completes after, the
  // hook st.hooks.tx(mode, ops) able to hold it between or end it in
  // 'fail' (a request's error: the transaction's error, then its abort)
  // or 'abort' (aborted after its requests succeeded: abort alone, no
  // error); its writes reach st.idb only on completion.
  function database() {
    return {
      close() {},
      createObjectStore(name) { misuse(name === 'meta', 'store ' + name); st.log.push('create meta'); },
      transaction(name, mode) {
        misuse(name === 'meta', 'store ' + name, Error);
        misuse(mode === 'readonly' || mode === 'readwrite', 'mode ' + mode);
        const tx = { mode, error: null };
        const ops = [];
        tx.objectStore = (n) => {
          misuse(n === 'meta', 'store ' + n, Error);
          const request = (op, k, v) => {
            if (op !== 'get' && mode !== 'readwrite') {
              const e = new Error('a ' + op + ' in a readonly transaction');
              e.name = 'ReadOnlyError';
              throw e;
            }
            const req = { result: undefined, error: null, op, key: k };
            ops.push([op, k, v, req]);
            return req;
          };
          return {
            get(k) { return request('get', k); },
            put(v, k) { return request('put', k, v); },
            delete(k) { return request('delete', k); },
          };
        };
        // One transaction at a time, in the order they were made, as
        // IndexedDB runs transactions whose scopes overlap.
        const body = async () => {
          const view = new Map(st.idb);
          for (const [op, k, v, req] of ops) {
            if (op === 'get') req.result = view.get(k);
            if (op === 'put') { view.set(k, v); req.result = k; }
            if (op === 'delete') view.delete(k);
            if (req.onsuccess) guarded(req.onsuccess)();
          }
          // Requests made from a request's success are the transaction's
          // too: the loop above has taken them in.
          const outcome = st.hooks.tx && await st.hooks.tx(mode, ops);
          if (outcome === 'fail') {
            tx.error = new Error('the transaction failed');
            if (tx.onerror) guarded(tx.onerror)();
            if (tx.onabort) guarded(tx.onabort)();
            return;
          }
          if (outcome === 'abort') {
            if (tx.onabort) guarded(tx.onabort)();
            return;
          }
          for (const [op, k, v] of ops) {
            if (op === 'put') st.idb.set(k, v);
            if (op === 'delete') st.idb.delete(k);
            if (op !== 'get') st.log.push(op + ' ' + k);
          }
          if (tx.oncomplete) guarded(tx.oncomplete)();
        };
        st.txq = (st.txq || Promise.resolve()).then(() => new Promise((done) => setImmediate(() => body().then(done, done))));
        return tx;
      },
    };
  }
  const indexedDB = {
    open(name, version) {
      misuse(name === 'pneu-local' && version === 1, 'open ' + name + ' ' + version);
      L.idbOpens++;
      const req = { result: undefined, error: null };
      setImmediate(() => {
        if (st.hooks.open && st.hooks.open() === 'fail') {
          req.error = new Error('the database could not be opened');
          if (req.onerror) guarded(req.onerror)();
          return;
        }
        req.result = database();
        if (!st.dbExists) {
          st.dbExists = true;
          guarded(req.onupgradeneeded)();
        }
        guarded(req.onsuccess)();
      });
      return req;
    },
  };
  function fetch(url, init) {
    if (st.hooks.fetchThrow && st.hooks.fetchThrow(url)) throw new TypeError('refused at once');
    L.fetches.push({ url, init });
    return Promise.resolve(st.server(st, url, init)).then((a) => {
      if (a === 'throw') throw new TypeError('Load failed');
      const h = { 'content-type': a.ctype ?? null, 'pneu-instance': a.instance ?? null };
      return {
        type: a.type ?? 'basic', redirected: !!a.redirected, status: a.status ?? 200,
        headers: { get(k) { return h[k.toLowerCase()] ?? null; } },
        async arrayBuffer() { return a.bytes ? new Uint8Array(a.bytes).buffer : new TextEncoder().encode(a.body ?? '').buffer; },
      };
    });
  }
  const location = {
    origin: ORIGIN,
    reload() { L.moves.push('reload'); st.log.push('reload'); },
    replace(u) { L.moves.push('replace ' + u); st.log.push('replace ' + u); },
  };
  const navigator = { standalone: st.standalone, serviceWorker: sw };
  // The phone's clock, and SHA-256 that answers within a flush.
  class PhoneDate extends Date {
    static now() { return st.clock !== undefined ? st.clock : Date.now(); }
  }
  const crypto = {
    subtle: {
      digest(alg, data) {
        misuse(alg === 'SHA-256' && data instanceof Uint8Array, 'digest ' + alg);
        return Promise.resolve(new Uint8Array(createHash('sha256').update(data).digest()).buffer);
      },
    },
  };
  const run = vm.runInThisContext('(function (window, document, navigator, location, caches, indexedDB, fetch, requestAnimationFrame, setTimeout, TextDecoder, URL, Date, crypto) {\n' +
    (opts.listSrc ?? LIST_SRC) + '\n' + (opts.src || SRC) + '\n})');
  run(win, doc, navigator, location, caches, indexedDB, fetch, (f) => { L.frames.push(f); }, (f) => setImmediate(guarded(f)), TextDecoder, URL, PhoneDate, crypto);

  const fire = (list, ev) => {
    for (const f of list || []) guarded(f)(ev);
  };
  L.frame = () => { for (const f of L.frames.splice(0)) guarded(f)(); };
  L.show = () => { doc.visibilityState = 'visible'; fire(docOn.visibilitychange, {}); };
  L.hide = () => { doc.visibilityState = 'hidden'; fire(docOn.visibilitychange, {}); };
  L.pageshow = (persisted) => fire(winOn.pageshow, { persisted });
  L.touch = (type, n) => fire(winOn[type], { touches: { length: n } });
  L.controllerchange = () => fire([L.swOn.controllerchange], {});
  L.checkin = () => attrs.get('data-checkin') ?? null;
  L.checkins = () => L.fetches.filter((f) => f.url === '/phone/checkin').length;
  L.snapshots = () => L.fetches.filter((f) => f.url === '/phone/snapshot').length;
  L.copy = () => attrs.get('data-copy') ?? null;
  L.text = (id) => byId[id].textContent;
  L.shown = (id) => !byId[id].hasAttribute('hidden');
  L.click = (id) => byId[id].click();
  // rows is the list as drawn, a row a line of what it says.
  L.rows = () => byId.rows.children.map((li) => {
    const cls = li.getAttribute('class');
    if (cls === 'sec') return 'sec ' + li.getAttribute('data-sec') + ' ' + li.textContent + ' ' + li.all((e) => e.tagName === 'SVG').map((e) => e.getAttribute('data-ico'));
    const a = li.children[0];
    const part = (c) => a.all((e) => e.getAttribute('class') === c).map((e) => e.textContent).join('');
    const icons = a.all((e) => e.tagName === 'SVG').map((e) => e.getAttribute('data-ico')).join(',');
    return [cls, li.getAttribute('data-attn'), a.getAttribute('href'), part('authors'), part('count'), part('date'), part('subject'), part('snip'),
      part('why') || part('why mine'), icons].join(' | ');
  });
  L.subjects = () => byId.rows.children.filter((li) => li.getAttribute('class') !== 'sec')
    .map((li) => li.children[0].all((e) => e.getAttribute('class') === 'subject')[0].textContent);
  L.folds = () => byId.fold.children.map((a) => [a.getAttribute('href'), a.getAttribute('data-fold'), a.textContent].join(' | '));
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
    assert.deepEqual([L.fetches, L.frames, L.sw, L.moves, L.idbOpens, [...L.attrs.keys()], L.line.textContent, Object.keys(L.docOn), Object.keys(L.winOn), st.log,
      L.created, L.shown('list')],
      [[], [], [], [], 0, [], '', [], [], [], [], false], name);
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
  assert.equal(L.text('launch'), 'Updated just now');
  assert.equal(L.shown('erase'), true);
  const d = (ts) => P.shortDate(ts, NOW);
  assert.deepEqual(L.rows(), [
    'sec now Now now',
    `row unread flagged | now | /t/personal/0000000000000a1b | Maya, me | 3 | ${d(1797000000)} | Dinner Friday? | Are we still on? | person · model | starred`,
    'sec today Today inbox',
    `row attach | today | /t/work/00000000000000ff | GitHub |  | ${d(1796900000)} | [pneu] build passed |  |  | attach`,
    `row | today | /t/work/0000000000000100 | A long thread | 600 | ${d(1796800000)} | Many | the newest |  | `,
    `row |  | /t/personal/0000000000000101 | Unsorted |  | ${d(1796700000)} | Before sorting |  |  | `,
  ]);
  assert.deepEqual(L.folds(), ['/later | later | LaterDentist, threads 1,234+', '/noise | noise | Noise, threads 2']);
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
  assert.equal(L.text('launch'), 'Updated just now');
  // Renewed: the same bytes, proved now.
  assert.deepEqual(st.idb.get('copy'), rec(SNAP, NOW));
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
  assert.equal(L.folds()[0], `/later | later | Later${evil}, threads 1,234+`);
  // Only elements the list is made of were created.
  assert.deepEqual([...new Set(L.created)].sort(), ['a', 'li', 'span', 'time']);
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
  // A read that fails erases nothing, and draws nothing as current.
  const st = withCopy(SNAP, NOW - DAY, { snap: SNAP });
  st.hooks.tx = (mode) => (mode === 'readonly' ? 'fail' : undefined);
  const L = await launched(st);
  assert.equal(st.log.includes('delete copy'), false);
  assert.deepEqual(st.idb.get('copy'), rec(SNAP, NOW - DAY));
  assert.notEqual(L.copy(), 'stored');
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
  assert.deepEqual(L.rows(), []);
  await flush();
  held.resolve();
  await flush();
  assert.equal(st.idb.has('copy'), false);
  assert.equal(puts(st), 0);
  assert.deepEqual(L.rows(), []);
  assert.equal(L.text('launch'), 'Nothing is saved on this phone.');
  assert.equal(L.shown('erase'), false);
  L.show();
  L.pageshow(true);
  await flush();
  assert.equal(L.checkins(), 1);
});

test('a copy another window proved after this refresh began is not overwritten by this one\'s older fetch', async () => {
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
  assert.equal(L.text('launch'), 'Updated just now · not saved on this phone');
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
  assert.equal(L.subjects()[0], 'Dinner Saturday?');
  assert.equal(L.copy(), 'proved');
  assert.equal(L.win.scrollY, 300);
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
