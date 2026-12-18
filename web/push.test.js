// node --test web/push.test.js — the sync details' instant mail lines,
// contacts lines and polling note (web/static/push.js; docs/push.md D7,
// docs/contacts.md C9).
'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const P = require('./static/push.js');
const L = require('./static/link.js');

const now = Date.parse('2026-10-03T12:00:00Z');
const ago = (ms) => (ms < 60000 ? 'just now' : Math.floor(ms / 60000) + 'm ago');
const server = { word: 'personal', server: null, now, ago };
const client = { ...server, server: 'dell' };
// poll's per has no prototype; compare it as a plain object.
const poll = (a, f) => { const r = P.poll(a, f); return { foot: r.foot, per: { ...r.per } }; };

test('line: each state in words; absent or anything unknown is off', () => {
  assert.deepEqual(P.line({ state: 'delivering', lastDelivery: '2026-10-03T11:58:00Z' }, server), { text: 'Instant: delivering · last message 2m ago', fix: null });
  assert.equal(P.line({ state: 'delivering', lastDelivery: '2026-10-03T12:00:30Z' }, server).text, 'Instant: delivering · last message just now');
  assert.equal(P.line({ state: 'delivering' }, server).text, 'Instant: delivering');
  assert.equal(P.line({ state: 'delivering', lastDelivery: 'yesterday' }, server).text, 'Instant: delivering');
  assert.deepEqual(P.line({ state: 'quiet' }, server), { text: 'Instant: quiet · nothing in 24h', fix: null });
  assert.deepEqual(P.line({ state: 'listening' }, server), { text: 'Instant: listening · no message since pneu started', fix: null });
  assert.deepEqual(P.line({ state: 'starting' }, server), { text: 'Instant: starting', fix: null });
  for (const p of [undefined, null, {}, 'delivering', { state: 'off' }, { state: 'constructor' }, { state: 'toString' },
    { state: '__proto__' }, { state: '<b>x</b>' }, { state: ['quiet'] }]) {
    assert.deepEqual(P.line(p, server), { text: 'Instant: off', fix: null }, JSON.stringify(p));
  }
});

test('line: failing and reauth name the reason in words and the fix', () => {
  assert.deepEqual(P.line({ state: 'reauth', reason: 'mailbox-reauth' }, server), {
    text: "Instant: failing — this mailbox's grant for instant mail expired or was revoked",
    fix: { lead: 'Run ', command: 'pneu account push personal', tail: '.' },
  });
  assert.deepEqual(P.line({ state: 'reauth', reason: 'owner-reauth' }, server).fix, { lead: 'Run ', command: 'pneu push init --reconsent', tail: '.' });
  for (const r of ['api-disabled', 'permission', 'org-policy']) {
    assert.deepEqual(P.line({ state: 'failing', reason: r }, server).fix, { lead: '', command: 'pneu account push personal', tail: ' prints the fix.' }, r);
  }
  for (const r of ['watch-expired', 'unknown']) {
    assert.deepEqual(P.line({ state: 'failing', reason: r }, server).fix, { lead: 'Run ', command: 'pneu account push personal', tail: '.' }, r);
  }
  assert.deepEqual(P.line({ state: 'failing', reason: 'network' }, server), { text: "Instant: failing — can't reach Google; it keeps trying", fix: null });
  // A reason outside the state's list (or none): unknown's words, never the value.
  for (const p of [{ state: 'failing' }, { state: 'failing', reason: 'owner-reauth' }, { state: 'reauth', reason: 'network' },
    { state: 'failing', reason: '<img src=x>' }, { state: 'failing', reason: 'hasOwnProperty' }]) {
    const l = P.line(p, server);
    assert.equal(l.text, 'Instant: failing — something went wrong', JSON.stringify(p));
    assert.equal(l.fix.command, 'pneu account push personal');
  }
  // The account as a command shows it (app.js passes link.js accountWord).
  assert.equal(P.line({ state: 'reauth', reason: 'mailbox-reauth' }, { ...server, word: L.accountWord('a b') }).fix.command, 'pneu account push <account>');
});

test('line: on a client the command runs in a terminal here, on the server over SSH', () => {
  assert.deepEqual(P.line({ state: 'reauth', reason: 'owner-reauth' }, client).fix, {
    lead: 'Run ', command: 'pneu push init --reconsent',
    tail: ' in a terminal on this machine (it runs on dell over SSH and opens Google here if it needs to).',
  });
  assert.equal(P.line({ state: 'failing', reason: 'permission' }, client).fix.tail,
    ' prints the fix; run it in a terminal on this machine (it runs on dell over SSH and opens Google here if it needs to).');
  assert.equal(L.remoteName({ state: 'up', server: 'dell' }), 'dell');
  assert.equal(L.remoteName({ state: 'down', server: '' }), 'the server');
  assert.equal(L.remoteName(null), null);
  assert.equal(L.remoteName({ state: 'weird', server: 'dell' }), null);
});

test('poll: the footer from the ready accounts, a slower one noted', () => {
  assert.deepEqual(poll([{ name: 'a', state: 'ready', pollEvery: 30 }, { name: 'b', state: 'ready', pollEvery: 30 }], 120),
    { foot: 'Checks every 30s', per: {} });
  assert.deepEqual(poll([{ name: 'a', state: 'ready', pollEvery: 30 }, { name: 'b', state: 'ready', pollEvery: 240 }], 30),
    { foot: 'Checks every 30s', per: { b: 'checks every 4m while failing' } });
  // One waiting on setup looks again sooner; it doesn't set the footer.
  assert.deepEqual(poll([{ name: 'a', state: 'unconfigured', pollEvery: 5 }, { name: 'b', state: 'ready', pollEvery: 30 }], 30),
    { foot: 'Checks every 30s', per: {} });
  // No pollEvery (an older server), or one out of shape: the page's period.
  assert.deepEqual(poll([{ name: 'a', state: 'ready' }], 30), { foot: 'Checks every 30s', per: {} });
  for (const bad of [0, -1, 1.5, '30', 86401, NaN, Infinity, null]) {
    assert.deepEqual(poll([{ name: 'a', state: 'ready', pollEvery: bad }], 60), { foot: 'Checks every 1m', per: {} }, String(bad));
  }
  assert.deepEqual(poll([], 120), { foot: 'Checks every 2m', per: {} });
  // Valid account names that are Object.prototype's: nothing inherited.
  const names = P.poll(['constructor', 'toString', '__proto__', 'hasOwnProperty'].map((name) => ({ name, state: 'ready', pollEvery: 30 })), 30);
  for (const n of ['constructor', 'toString', '__proto__', 'hasOwnProperty']) assert.equal(names.per[n], undefined, n);
  const slow = P.poll([{ name: 'a', state: 'ready', pollEvery: 30 }, { name: 'constructor', state: 'ready', pollEvery: 120 }], 30);
  assert.equal(slow.per.constructor, 'checks every 2m while failing');
  assert.equal(P.every(900), '15m');
  assert.equal(P.every(7200), '2h');
});

test('attention: the mode in words, a health that isn\'t ok, anything else off', () => {
  assert.equal(P.attention({ mode: 'rules' }), 'Attention: on · rules only, no model');
  assert.equal(P.attention({ mode: 'claude' }), 'Attention: on · rules, then Claude (Anthropic, through the claude CLI)');
  assert.equal(P.attention({ mode: 'exec' }), 'Attention: on · rules, then your own program (a program on this machine)');
  assert.equal(P.attention({ mode: 'rules', health: 'store-full' }),
    'Attention: on · rules only, no model — your own verdicts fill its file, so new mail goes unjudged; everything shows in Inbox');
  assert.equal(P.attention({ mode: 'rules', health: 'store-locked' }),
    'Attention: on · rules only, no model — another pneu holds the verdicts; everything shows in Inbox');
  assert.equal(P.attention({ mode: 'rules', health: '__proto__' }),
    'Attention: on · rules only, no model — something went wrong; everything shows in Inbox');
  const claude = 'Attention: on · rules, then Claude (Anthropic, through the claude CLI)';
  assert.equal(P.attention({ mode: 'claude', model: { state: 'waiting', reason: 'timeout' } }),
    claude + ' · the model is paused: a call timed out; it tries again within the hour');
  assert.equal(P.attention({ mode: 'claude', model: { state: 'waiting', reason: 'mail' } }),
    claude + " · some mail didn't read from the database; the model tries it again within the hour and goes on with the rest");
  assert.equal(P.attention({ mode: 'claude', model: { state: 'capped' } }),
    claude + " · the model reached today's limit of calls; it goes on after midnight UTC");
  assert.equal(P.attention({ mode: 'claude', model: { state: 'disabled', reason: 'api-key' } }),
    claude + ' · the model is off until pneu restarts: a run used an API key, not your login');
  assert.equal(P.attention({ mode: 'claude', model: { state: 'disabled', reason: 'untrusted' } }),
    claude + " · the model is off until pneu restarts: its program isn't one pneu runs: a script outside a root-owned directory, or a file or directory others can write");
  assert.equal(P.attention({ mode: 'exec', model: { state: 'disabled', reason: 'env' } }),
    "Attention: on · rules, then your own program (a program on this machine) · the model is off until pneu restarts: its environment couldn't be made: no user database entry, or core dumps couldn't be turned off");
  assert.equal(P.attention({ mode: 'claude', health: 'store-full', model: { state: 'disabled', reason: '__proto__' } }),
    claude + ' — your own verdicts fill its file, so new mail goes unjudged; everything shows in Inbox' +
    ' · the model is off until pneu restarts: something went wrong');
  for (const m of [undefined, null, 'waiting', { state: 'ok' }, { state: 'toString' }, { state: ['waiting'] }]) {
    assert.equal(P.attention({ mode: 'claude', model: m }), claude, JSON.stringify(m));
  }
  assert.equal(P.attention({ mode: 'rules', model: { state: 'capped' } }), 'Attention: on · rules only, no model');
  // The owner's notes: in use, refused for a reason, or nothing said.
  assert.equal(P.attention({ mode: 'claude', notes: { used: true } }), claude + ' · your notes in use');
  assert.equal(P.attention({ mode: 'claude', notes: { used: false } }), claude);
  assert.equal(P.attention({ mode: 'exec', notes: { used: false, reason: 'writable' }, model: { state: 'capped' } }),
    "Attention: on · rules, then your own program (a program on this machine) · your notes weren't read: others can write it" +
    " · the model reached today's limit of calls; it goes on after midnight UTC");
  for (const r of ['__proto__', 'Schools are today', 7]) {
    assert.equal(P.attention({ mode: 'claude', notes: { used: false, reason: r } }), claude + " · your notes weren't read: something went wrong");
  }
  for (const n of [null, 'used', { used: 'true' }, []]) {
    assert.equal(P.attention({ mode: 'claude', notes: n }), claude, JSON.stringify(n));
  }
  assert.equal(P.attention({ mode: 'rules', notes: { used: true } }), 'Attention: on · rules only, no model');
  for (const v of [undefined, null, {}, 'rules', { mode: 'off' }, { mode: '__proto__' }, { mode: 'toString' },
    { mode: '<b>x</b>' }, { mode: ['rules'] }]) {
    assert.equal(P.attention(v), 'Attention: off', JSON.stringify(v));
  }
});

test('contacts: each state in its own words, consent and identity with --reconsent, failing with a rerun; off, absent or unknown shows nothing', () => {
  const reconsent = { lead: 'Run ', command: 'pneu account contacts personal --reconsent', tail: '.' };
  const again = { lead: 'Run ', command: 'pneu account contacts personal', tail: ' again, or restart pneu.' };
  const want = {
    starting: { text: 'Contacts: starting · photos come after the first pass', fix: null },
    ok: { text: 'Contacts: on · the address book is up to date', fix: null },
    consent: { text: 'Contacts: consent needed: the contacts grant expired or was revoked', fix: reconsent },
    identity: { text: "Contacts: consent needed: the grant doesn't prove it's this account's address", fix: reconsent },
    'api-disabled': { text: "Contacts: the People API isn't enabled in the push project (INSTALL.md, Sender photos)", fix: null },
    'too-many': { text: 'Contacts: over 20,000 people; the last list that fit is kept', fix: null },
    full: { text: 'Contacts: the photo cache is full (64 MiB); new photos wait', fix: null },
    failing: { text: "Contacts: something went wrong; the server's log names the step", fix: again },
  };
  for (const [st, w] of Object.entries(want)) assert.deepEqual(P.contacts(st, server), w, st);
  // Every state's words are its own.
  assert.equal(new Set(Object.values(want).map((w) => w.text)).size, Object.keys(want).length);
  assert.deepEqual(P.contacts('consent', client).fix, { lead: 'Run ', command: 'pneu account contacts personal --reconsent',
    tail: ' in a terminal on this machine (it runs on dell over SSH and opens Google here).' });
  assert.deepEqual(P.contacts('failing', client).fix, { lead: 'Run ', command: 'pneu account contacts personal',
    tail: ' again in a terminal on this machine (it runs on dell over SSH and opens Google here if it needs to), or restart pneu on dell.' });
  for (const c of [undefined, null, 'off', '', 'OK', '__proto__', 'constructor', 'hasOwnProperty', '<b>x</b>', 7, {}, ['ok']]) {
    assert.equal(P.contacts(c, server), null, String(c));
  }
});
