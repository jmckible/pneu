// node --test web/shell.test.js — the shell's check-in (web/static/shell.js,
// docs/phone-local.md "As built: 1c"): which answers are read, and what
// the shell does with each. Pure functions: the script exports them under
// node and returns before anything a page would do.
'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const S = require('./static/shell.js');

const N = S.SHELL_NUMBER;

// seen is an answer as the shell reads one: a 200 of the server's JSON
// unless told otherwise.
function seen(over = {}) {
  const text = 'text' in over ? over.text : '{"version":1,"session":true,"reset":3,"oldest":1}';
  return {
    type: 'basic', redirected: false, status: 200, instance: 'abc123', ctype: 'application/json',
    bytes: typeof text === 'string' ? Buffer.byteLength(text) : 0, text, ...over,
  };
}
const body = (text) => seen({ text });

test('the server exports its number and nothing runs under node', () => {
  assert.equal(N, 1);
  assert.deepEqual(Object.keys(S).sort(), ['GONE', 'SHELL_NUMBER', 'UNREAD', 'decide', 'readAnswer', 'workerGone']);
});

test('the two shapes are read', () => {
  assert.deepEqual(S.readAnswer(seen()), { session: true, reset: 3, oldest: 1 });
  assert.deepEqual(S.readAnswer(body('{"version":1,"session":false}')), { session: false });
  // Key order and the media type's parameters don't matter; the bound does.
  assert.deepEqual(S.readAnswer(body('{"oldest":2,"reset":0,"session":true,"version":1}')), { session: true, reset: 0, oldest: 2 });
  assert.deepEqual(S.readAnswer(seen({ ctype: 'Application/JSON; charset=utf-8' })), { session: true, reset: 3, oldest: 1 });
  assert.deepEqual(S.readAnswer(body('{"version":1,"session":true,"reset":9007199254740991,"oldest":1}')).reset, 9007199254740991);
  const pad = '{"version":1,"session":false}' + ' '.repeat(512 - 29);
  assert.deepEqual(S.readAnswer(body(pad)), { session: false });
  // A 404 from pneu is GONE, whatever its body.
  assert.equal(S.readAnswer(seen({ status: 404, ctype: 'text/plain', text: null, bytes: 0 })), S.GONE);
});

test('anything else is not an answer', () => {
  const bad = {
    'not basic': seen({ type: 'opaqueredirect', status: 0 }),
    'cors': seen({ type: 'cors' }),
    'redirected': seen({ redirected: true }),
    'no instance': seen({ instance: null }),
    'an empty instance': seen({ instance: '' }),
    'a 404 without instance': seen({ status: 404, instance: null }),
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
    'session false with reset': body('{"version":1,"session":false,"reset":3}'),
    'session false with oldest': body('{"version":1,"session":false,"reset":3,"oldest":1}'),
    'session true alone': body('{"version":1,"session":true}'),
    'session true without oldest': body('{"version":1,"session":true,"reset":3}'),
    'session true without reset': body('{"version":1,"session":true,"oldest":1}'),
    'an extra key': body('{"version":1,"session":true,"reset":3,"oldest":1,"x":1}'),
    'an extra key, no session': body('{"version":1,"session":false,"x":1}'),
    'reset -1': body('{"version":1,"session":true,"reset":-1,"oldest":1}'),
    'reset 1.5': body('{"version":1,"session":true,"reset":1.5,"oldest":1}'),
    'reset "3"': body('{"version":1,"session":true,"reset":"3","oldest":1}'),
    'reset null': body('{"version":1,"session":true,"reset":null,"oldest":1}'),
    'reset past safe': body('{"version":1,"session":true,"reset":9007199254740992,"oldest":1}'),
    'oldest 0': body('{"version":1,"session":true,"reset":3,"oldest":0}'),
    'oldest 1.5': body('{"version":1,"session":true,"reset":3,"oldest":1.5}'),
    'oldest "1"': body('{"version":1,"session":true,"reset":3,"oldest":"1"}'),
    '__proto__': body('{"version":1,"session":false,"__proto__":{}}'),
  };
  for (const [name, s] of Object.entries(bad)) {
    assert.equal(S.readAnswer(s), null, name);
    assert.equal(S.decide(S.readAnswer(s), true, undefined, N), 'nothing', name);
  }
  // A duplicate key is JSON.parse's last; the shape still holds or fails
  // as a whole.
  assert.deepEqual(S.readAnswer(body('{"version":1,"session":true,"session":false}')), { session: false });
  assert.equal(S.readAnswer(null), null);
  assert.equal(S.readAnswer(undefined), null);
});

test('what the shell does with each answer', () => {
  const ok = (reset, oldest = 1) => ({ session: true, reset, oldest });
  const rows = [
    ['session, the shell older than the oldest', ok(3, N + 1), 3, 'retire'],
    ['session, the shell older, none recorded', ok(3, N + 1), undefined, 'retire'],
    ['session, the shell older, unreadable', ok(3, N + 1), S.UNREAD, 'retire'],
    ['session, none recorded', ok(3), undefined, 'record'],
    ['session, the same number', ok(3), 3, 'current'],
    ['session, the same number, 0', ok(0), 0, 'current'],
    ['session, a greater number recorded', ok(3), 4, 'retire'],
    ['session, a lesser number recorded', ok(3), 2, 'retire'],
    ['session, a string recorded', ok(3), '3', 'retire'],
    ['session, null recorded', ok(3), null, 'retire'],
    ['session, unreadable', ok(3), S.UNREAD, 'nothing'],
    ['session, the shell exactly the oldest', ok(3, N), 3, 'current'],
    ['no session', { session: false }, 3, 'retire'],
    ['no session, none recorded', { session: false }, undefined, 'retire'],
    ['no session, unreadable', { session: false }, S.UNREAD, 'retire'],
    ['nothing read', null, 3, 'nothing'],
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
    'a redirect': seen({ type: 'opaqueredirect', status: 0 }),
    'redirected': gone({ redirected: true }),
    'a 500': gone({ status: 500 }),
    'none': null,
  })) {
    assert.equal(S.workerGone(w), false, name);
    assert.equal(S.decide(S.GONE, S.workerGone(w), 3, N), 'nothing', name);
  }
  assert.equal(S.decide(S.GONE, true, 3, N), 'retire');
  assert.equal(S.decide(S.GONE, true, undefined, N), 'retire');
  assert.equal(S.decide(S.readAnswer(gone()), S.workerGone(gone()), 3, N), 'retire');
});
