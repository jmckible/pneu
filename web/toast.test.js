// Node tests for toast.js's pure parts: node --test web/
'use strict';
const test = require('node:test');
const assert = require('node:assert');
const T = require('./static/toast.js');
const touch = require('./static/touch.js');

test('a toast folds once its words have stood their time, and one handed on folds when it would have', () => {
  const at = 1_000_000, total = 10000, until = at + total;
  assert.equal(T.foldIn(until, total, T.HOLD_MS, at), 1500);
  assert.equal(T.foldIn(until, total, T.HOLD_MS, at + 600), 900);
  assert.equal(T.foldIn(until, total, T.HOLD_MS, at + 1500), 0);
  assert.equal(T.foldIn(until, total, T.HOLD_MS, at + 9000), 0);
  assert.equal(T.foldIn(until, total, T.READ_MS, at), 4000);
  for (const none of [0, undefined, null, NaN]) assert.equal(T.foldIn(until, total, none, at + 9000), Infinity, String(none));
});

test('the ring is the share of the time still to run, and never more or less than it', () => {
  assert.equal(T.left(11000, 10000, 1000), 1);
  assert.equal(T.left(11000, 10000, 8500), 0.25);
  assert.equal(T.left(11000, 10000, 12000), 0);
  assert.equal(T.left(11000, 10000, 0), 1);
});

test('only the words a toast begins with are drawn without the rest, which is said', () => {
  assert.deepEqual(T.split('Archived: Dinner Friday?', 'Archived'), ['Archived', ': Dinner Friday?']);
  assert.deepEqual(T.split('Archived', 'Archived'), ['Archived', '']);
  assert.deepEqual(T.split('Archive failed: locked', 'Archived'), ['Archive failed: locked', '']);
  assert.deepEqual(T.split('No newer mail'), ['No newer mail', '']);
});

test('an action and a level have the icon the phone\'s sheets give them', () => {
  for (const a of Object.keys(T.ICONS)) assert.equal(T.iconOf(a), touch.ICONS[a], a);
  for (const l of Object.keys(T.LEVELS)) assert.equal(T.levelIcon(l), touch.levelIcon(l), l);
  for (const x of ['', 'undo', 'constructor', undefined, 3]) assert.deepEqual([T.iconOf(x), T.levelIcon(x)], ['', ''], String(x));
});
