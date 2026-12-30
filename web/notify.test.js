// node --test web/notify.test.js — the phone's notifications
// (web/static/notify.js, docs/phone.md "As built: step 5a"): which
// registrations the scoped tripwire removes, and what the sheet says.
'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const N = require('./static/notify.js');

const origin = 'https://host.tailnet-example.ts.net:7321';
const allowed = { script: origin + '/phone/push/worker.js', scope: origin + '/phone/push/' };
const reg = (scope, script, slot = 'active') => ({ scope, [slot]: { scriptURL: script } });

const shell = { script: origin + '/phone/app/worker.js', scope: origin + '/phone/app/' };
const pairs = [allowed, shell];

test('stray: everything but the two pairs, each script at its own scope', () => {
  const ours = reg(allowed.scope, allowed.script);
  const installing = reg(allowed.scope, allowed.script, 'installing');
  const shellReg = reg(shell.scope, shell.script);
  const others = [
    reg(origin + '/', allowed.script),                          // a wider scope
    reg(origin + '/phone/push/x/', allowed.script),             // a narrower one
    reg(allowed.scope, origin + '/static/app.js'),              // another script
    reg(allowed.scope, allowed.script + '?v=2'),                // the same path, a query
    reg(allowed.scope, 'https://evil.example/phone/push/worker.js'),
    { scope: allowed.scope },                                   // no worker at all
    reg(shell.scope, allowed.script),                           // the pairs crossed
    reg(allowed.scope, shell.script),
    reg(origin + '/phone/app/x/', shell.script),                // the shell's, narrower
    reg(origin + '/', shell.script),
    { scope: shell.scope },
  ];
  assert.deepEqual(N.stray([ours, installing, shellReg, ...others], pairs), others);
  // A page that carries no allowed pair (the desk): every one.
  assert.deepEqual(N.stray([ours, shellReg, ...others], null), [ours, shellReg, ...others]);
  assert.deepEqual(N.stray([ours, shellReg], []), [ours, shellReg]);
  assert.deepEqual(N.stray([ours], [{ script: allowed.script }]), [ours]);
  assert.deepEqual(N.stray(null, pairs), []);
  // The pairs, as paths, are the push worker's and the shell's.
  assert.deepEqual(N.pairs, [['/phone/push/worker.js', '/phone/push/'], ['/phone/app/worker.js', '/phone/app/']]);
});

test('stray: every populated slot is checked, not the first', () => {
  const w = (script) => ({ scriptURL: script });
  const other = origin + '/static/app.js';
  const all = { scope: allowed.scope, active: w(allowed.script), waiting: w(allowed.script), installing: w(allowed.script) };
  const shellAll = { scope: shell.scope, active: w(shell.script), waiting: w(shell.script), installing: w(shell.script) };
  const mixed = [
    { scope: allowed.scope, active: w(allowed.script), waiting: w(other) },
    { scope: allowed.scope, active: w(allowed.script), installing: w(other) },
    { scope: allowed.scope, waiting: w(allowed.script), installing: w(other) },
    { scope: allowed.scope, active: w(other), waiting: w(allowed.script) },
    { scope: allowed.scope, active: w(allowed.script), waiting: {} },
    { scope: shell.scope, active: w(shell.script), waiting: w(allowed.script) },
    { scope: shell.scope, active: w(shell.script), installing: w(other) },
  ];
  assert.deepEqual(N.stray([all, shellAll, ...mixed], pairs), mixed);
  assert.deepEqual(N.scriptsOf(mixed[0]), [allowed.script, other]);
});

test('waitText: the gap in seconds, the day\'s cap in hours', () => {
  assert.equal(N.waitText(7), 'Too soon after the last one: try again in 7 s.');
  assert.equal(N.waitText(30), 'Too soon after the last one: try again in 30 s.');
  assert.equal(N.waitText(5 * 3600 + 1), 'Too many new subscriptions today: try again in about 6 h.');
  assert.equal(N.waitText(86400 * 3), 'Too many new subscriptions today: try again in about 24 h.');
  assert.equal(N.waitText(0), '');
});

test('b64 and unb64 round-trip, and unb64 refuses anything else', () => {
  const bytes = new Uint8Array([0, 1, 250, 251, 252, 253, 254, 255, 62, 63]);
  const s = N.b64(bytes.buffer);
  assert.match(s, /^[A-Za-z0-9_-]+$/);
  assert.deepEqual(Array.from(N.unb64(s)), Array.from(bytes));
  for (const bad of ['a+b', 'a/b', 'a=b', '<x>', null, 3]) assert.equal(N.unb64(bad), null, String(bad));
});

test('view: the words and the one button for each state', () => {
  const ok = { supported: true, hasSub: true };
  let v = N.view({ state: 'off', name: 'iphone' }, { supported: true, hasSub: false });
  assert.equal(v.act, 'on');
  assert.equal(v.label, 'Turn on notifications');
  assert.equal(v.cmd, '');
  assert.equal(v.short, 'Off');

  v = N.view({ state: 'waiting', name: 'iphone', sent: 'sending' }, ok);
  assert.match(v.text, /on its way/);
  assert.equal(v.cmd, 'pneu phone confirm iphone');
  assert.equal(v.act, 'off');
  v = N.view({ state: 'waiting', name: 'iphone', sent: 'sent' }, ok);
  assert.match(v.text, /six-digit number/);
  assert.equal(v.short, 'Waiting');

  v = N.view({ state: 'on', name: 'iphone' }, ok);
  assert.equal(v.cmd, 'pneu phone test iphone');
  assert.equal(v.act, 'off');
  assert.equal(v.label, 'Turn notifications off');
  assert.equal(v.short, 'On');

  v = N.view({ state: 'broken', name: 'iphone' }, ok);
  assert.equal(v.act, 'again');
  assert.equal(v.short, 'Broken');

  v = N.view({ state: 'unavailable', name: 'iphone' }, ok);
  assert.equal(v.act, '');

  // The server holds one the browser no longer has.
  for (const state of ['on', 'waiting']) {
    v = N.view({ state, name: 'iphone' }, { supported: true, hasSub: false });
    assert.equal(v.act, 'on', state);
    assert.match(v.text, /no longer holds/);
  }
  // Not in a Home Screen app, or not allowed in Settings.
  assert.equal(N.view({ state: 'off', name: 'iphone' }, { supported: false }).act, '');
  assert.match(N.view({ state: 'off', name: 'iphone' }, { supported: false }).text, /Home Screen/);
  assert.match(N.view({ state: 'off', name: 'iphone' }, { supported: true, denied: true }).text, /Settings/);
  // A step under way, the second tap, a problem.
  assert.equal(N.view({ state: 'off' }, { supported: true, busy: 'Turning on…' }).text, 'Turning on…');
  assert.equal(N.view({ state: 'off' }, { supported: true, finish: true }).act, 'finish');
  assert.match(N.view({ state: 'off', name: 'iphone' }, { supported: true, problem: 'Too soon.' }).text, /^Too soon\. Off/);
});

test('view: a name that is not a phone name is never put in a command', () => {
  for (const name of ['$(id)', 'a b', 'IPHONE', '', null, '-x', 'x'.repeat(33)]) {
    const v = N.view({ state: 'on', name }, { supported: true, hasSub: true });
    assert.equal(v.cmd, 'pneu phone test <name>', String(name));
  }
});

// The worker itself (internal/web/templates/phone-worker.js), run against
// a stand-in for its global: what a push shows and what a click opens.
test('the worker: a push shows one bounded notification; a click opens only its own pages', async () => {
  const fs = require('node:fs');
  const vm = require('node:vm');
  const src = fs.readFileSync(require('node:path').join(__dirname, '../internal/web/templates/phone-worker.js'), 'utf8');
  const on = {}, shown = [], opened = [], badges = [];
  const self = {
    addEventListener: (k, f) => { on[k] = f; },
    skipWaiting: () => {},
    location: { origin: 'https://host.tailnet-example.ts.net:7321' },
    registration: { showNotification: (t, o) => { shown.push([t, o]); return Promise.resolve(); } },
    clients: { openWindow: (u) => { opened.push(u); return Promise.resolve(); } },
    navigator: { setAppBadge: (n) => { badges.push(n); return Promise.resolve(); } },
  };
  vm.runInNewContext(src, { self, URL, Promise, Array, Math, JSON });
  assert.deepEqual(Object.keys(on).sort(), ['install', 'message', 'notificationclick', 'push', 'pushsubscriptionchange']);
  const push = (data) => on.push({ data: data === undefined ? null : { json: () => JSON.parse(data) }, waitUntil: () => {} });

  push(JSON.stringify({ v: 1, title: 'pneu', body: 'Your number for pneu phone confirm: 123456', tag: 'pneu-confirm', path: '/' }));
  assert.deepEqual(JSON.parse(JSON.stringify(shown.pop())), ['pneu', { body: 'Your number for pneu phone confirm: 123456', data: { path: '/' }, tag: 'pneu-confirm' }]);
  // Every push shows one, whatever it carries.
  for (const bad of [undefined, 'not json', '[]', '{"v":2,"title":"x"}', 'null']) {
    push(bad);
    assert.deepEqual(JSON.parse(JSON.stringify(shown.pop())), ['pneu', { body: 'Something new in pneu.', data: { path: '/' } }], String(bad));
  }
  // Text is plain and bounded; a tag only as the pattern allows; a badge
  // only as a small whole number.
  push(JSON.stringify({ v: 1, title: 'a\u0000b c' + 'x'.repeat(100), body: 'y'.repeat(1000), tag: 'Bad Tag', path: '/', badge: 1.5 }));
  let [title, o] = shown.pop();
  assert.equal(Array.from(title).length, 64);
  assert.match(title, /^a b c/);
  assert.equal(Array.from(o.body).length, 400);
  assert.equal(o.tag, undefined);
  assert.deepEqual(badges, []);
  push(JSON.stringify({ v: 1, title: 't', body: 'b', tag: 'pneu-test', path: '/', badge: 1 }));
  assert.deepEqual(badges, [1]);
  // A mail notification as the server builds it (internal/phone
  // mailPayload): its tag and thread path pass as they are, and the
  // badge is the unread threads at now.
  push(JSON.stringify({ v: 1, title: 'Ada Lovelace', body: 'Lunch on Friday?', tag: 'm-0123456789abcdef0123456789abcdef', path: '/t/work/00000000000000a1', badge: 3 }));
  assert.deepEqual(JSON.parse(JSON.stringify(shown.pop())), ['Ada Lovelace', { body: 'Lunch on Friday?', data: { path: '/t/work/00000000000000a1' }, tag: 'm-0123456789abcdef0123456789abcdef' }]);
  assert.deepEqual(badges, [1, 3]);
  // An account's sickness: its tag, the inbox.
  push(JSON.stringify({ v: 1, title: 'pneu', body: 'Mail for work has stopped.', tag: 's-0123456789abcdef0123456789abcdef', path: '/' }));
  assert.equal(shown.pop()[1].tag, 's-0123456789abcdef0123456789abcdef');

  const click = (path) => {
    let closed = false;
    on.notificationclick({ notification: { data: { path }, close: () => { closed = true; } }, waitUntil: () => {} });
    assert.ok(closed);
    return opened.pop();
  };
  const o0 = 'https://host.tailnet-example.ts.net:7321';
  assert.equal(click('/t/work/00000000000000ab'), o0 + '/t/work/00000000000000ab');
  for (const bad of ['https://evil.example/', '//evil.example/x', '/t/work/XYZ', '/t/$(id)/0a', '/t/work/0a?x=1', '/search?q=x',
    '/t/work/0a/extra', 'javascript:alert(1)', '/\\evil.example', null, 7]) {
    assert.equal(click(bad), o0 + '/', String(bad));
  }
});

test('returned: the state is asked for again each time the page comes back', async () => {
  const fs = require('node:fs');
  const vm = require('node:vm');
  const src = fs.readFileSync(require('node:path').join(__dirname, 'static/notify.js'), 'utf8');
  let cleared = 0, asked = [], next = null;
  const window = {
    Pneu: { touch: require('./static/touch.js') },
    navigator: { serviceWorker: { register() {} }, clearAppBadge: () => { cleared++; return Promise.resolve(); } },
    PushManager: function () {},
    Notification: { permission: 'granted' },
  };
  const fetch = (url, o) => { asked.push([url, o && o.method || 'GET']); return next(); };
  vm.runInNewContext(src, { window, fetch, Object, Promise, URL, URLSearchParams });
  const N = window.Pneu.notify;
  let drawn = 0;
  N.listen(() => { drawn++; });
  const settle = () => new Promise((r) => setTimeout(r, 0));
  const says = (v) => () => Promise.resolve({ ok: true, status: 200, json: () => Promise.resolve(v) });

  // The page loaded while the number was waiting.
  next = says({ state: 'waiting', name: 'iphone', sent: 'sent' });
  N.returned();
  await settle();
  assert.equal(N.current().short, 'Waiting');
  // The number was confirmed at the terminal while the app sat behind;
  // coming back (or opening the sheet) says so without a reload.
  next = says({ state: 'on', name: 'iphone' });
  N.returned();
  await settle();
  assert.equal(N.current().short, 'On');
  assert.equal(N.current().cmd, 'pneu phone test iphone');
  assert.equal(drawn, 2);
  assert.equal(cleared, 2);
  assert.deepEqual(asked, [['/phone/notify/state', 'GET'], ['/phone/notify/state', 'GET']]);

  // A refusal, an answer that isn't a state and a failed fetch change
  // nothing and say nothing: the stream's own line speaks for the link.
  for (const bad of [
    () => Promise.resolve({ ok: false, status: 403, json: () => Promise.resolve({ state: 'off' }) }),
    says({ nope: true }),
    says(null),
    () => Promise.reject(new Error('offline')),
  ]) {
    next = bad;
    N.returned();
    await settle();
    assert.equal(N.current().short, 'On');
    assert.doesNotMatch(N.current().text, /reach|couldn't/i);
  }
  assert.equal(drawn, 2);
});
