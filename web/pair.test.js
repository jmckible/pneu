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

test('a code in the fragment is read in its own alphabet, and nothing else', () => {
  assert.equal(P.fromHash('#ABCD-EFGH'), 'ABCD-EFGH');
  assert.equal(P.fromHash('#abcdefgh'), 'ABCD-EFGH');
  assert.equal(P.fromHash('#23456789'), '2345-6789');
  for (const h of ['', '#', 'ABCD-EFGH', '#ABCD-EFG', '#ABCD-EFGHJ', '#ABCD--EFGH', '#ABC0-EFGH', '#ABCD-EFG1', '#ABCI-EFGH',
    '#ABCO-EFGH', '#ABCD EFGH', '#ABCD-EFGH?x', '#<b>ABCD', '#%41BCD-EFGH', null, undefined, 42]) {
    assert.equal(P.fromHash(h), '', String(h));
  }
});

// run loads pair.js as the page does, against fakes: the fields it finds,
// the address it reads, what it replaces, what it submits.
const vm = require('node:vm');
const fs = require('node:fs');
const SRC = fs.readFileSync(require.resolve('../internal/web/templates/pair.js'), 'utf8');
function run({ hash = '', standalone, code = true, handoff = false }) {
  const page = { replaced: [], submitted: 0, rootAttrs: [] };
  const field = { value: '', on: {}, addEventListener(t, f) { this.on[t] = f; } };
  const form = { submit() { page.submitted++; } };
  const els = { code: code ? field : null, handoff: handoff ? form : null };
  const win = {
    document: {
      getElementById: (id) => els[id] || null,
      documentElement: { setAttribute: (n, v) => page.rootAttrs.push([n, v]) },
    },
    location: { hash, pathname: '/', search: '' },
    history: { state: null, replaceState: (s, t, url) => page.replaced.push(url) },
    navigator: standalone === undefined ? {} : { standalone },
  };
  vm.runInNewContext(SRC, win);
  page.field = field;
  return page;
}

test('the QR code\'s fragment fills the field and leaves the address; nothing is submitted', () => {
  const p = run({ hash: '#ABCD-EFGH' });
  assert.equal(p.field.value, 'ABCD-EFGH');
  assert.deepEqual(p.replaced, ['/']);
  assert.equal(p.submitted, 0);
  // A fragment that isn't a code leaves the field empty, and the address too.
  const q = run({ hash: '#login=1' });
  assert.equal(q.field.value, '');
  assert.deepEqual(q.replaced, ['/']);
  // No fragment: the address is left alone.
  assert.deepEqual(run({}).replaced, []);
});

test('the handoff page sends its form only in the Home Screen app, once', () => {
  for (const standalone of [undefined, false, 'true', 1]) {
    const p = run({ code: false, handoff: true, standalone });
    assert.equal(p.submitted, 0, String(standalone));
    assert.deepEqual(p.rootAttrs, []);
  }
  const p = run({ code: false, handoff: true, standalone: true });
  assert.equal(p.submitted, 1);
  assert.deepEqual(p.rootAttrs, [['data-app', '']]);
  // The pairing form in the app is never submitted by the script.
  assert.equal(run({ hash: '#ABCD-EFGH', standalone: true }).submitted, 0);
});
