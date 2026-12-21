// node --test web/pair.test.js — the pairing form's code field
// (internal/web/templates/pair.js): what is typed shows as ABCD-EFGH.
'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const P = require('../internal/web/templates/pair.js');

test('typing adds the dash once there is a fifth character', () => {
  assert.deepEqual(P.format('abcd', 4), { value: 'ABCD', caret: 4 });
  assert.deepEqual(P.format('ABCDE', 5), { value: 'ABCD-E', caret: 6 });
  assert.deepEqual(P.format('ABCD-EFGH', 9), { value: 'ABCD-EFGH', caret: 9 });
});

test('a typed dash, spaces and anything else are dropped; eight at most', () => {
  assert.deepEqual(P.format('ABCD--', 6), { value: 'ABCD', caret: 4 });
  assert.deepEqual(P.format(' abcd efgh ', 11), { value: 'ABCD-EFGH', caret: 9 });
  assert.equal(P.format('ABCD-EFGHJ', 10).value, 'ABCD-EFGH');
});

test('an edit in the middle keeps the caret by its characters', () => {
  // X typed after B in ABCD-EFG: the caret after X, past the moved dash.
  assert.deepEqual(P.format('ABXCD-EFG', 3), { value: 'ABXC-DEFG', caret: 3 });
  // Backspace over the dash: it comes back, the caret just before it.
  assert.deepEqual(P.format('ABCDE', 4), { value: 'ABCD-E', caret: 4 });
});
