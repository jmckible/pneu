// node --test web/compose.test.js — the pure parts of compose (web/static/compose.js).
'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const C = require('./static/compose.js');

// A hand-built node tree with the interface htmlToText walks.
function h(name, attrs, ...kids) {
  if (typeof attrs === 'string' || Array.isArray(attrs) || (attrs && attrs.nodeType)) { kids.unshift(attrs); attrs = {}; }
  attrs = attrs || {};
  const childNodes = kids.flat().map((k) => (typeof k === 'string' ? t(k) : k));
  return {
    nodeType: 1, nodeName: name.toUpperCase(), childNodes,
    getAttribute: (a) => (Object.prototype.hasOwnProperty.call(attrs, a) ? attrs[a] : null),
    get textContent() { return childNodes.map((c) => c.textContent).join(''); },
  };
}
function t(s) { return { nodeType: 3, nodeName: '#text', childNodes: [], textContent: s }; }

test('htmlToText: paragraphs, divs, br, whitespace collapse', () => {
  const doc = h('body',
    h('p', '  Hello\n   there,  '),
    h('div', 'line one', h('br'), '  line two'),
    h('div', h('div', 'nested')),
    h('p', 'a', h('br'), h('br'), h('br'), h('br'), 'b'));
  assert.equal(C.htmlToText(doc), 'Hello there,\n\nline one\nline two\nnested\n\na\n\nb');
});

test('htmlToText: head, style, script, hidden skipped; invisible padding dropped', () => {
  const doc = h('html', h('head', h('title', 'T'), h('style', 'p{}')),
    h('body', h('div', { style: 'color:red; DISPLAY: none' }, 'preheader'),
      h('div', 'vis\u200c\u034f\u00a0ible'), h('p', 'body'), h('script', 'x()')));
  assert.equal(C.htmlToText(doc), 'vis ible\n\nbody');
});

test('htmlToText: lists get "- ", nested lists indent', () => {
  const doc = h('body', h('p', 'Items:'),
    h('ul', h('li', 'one'), h('li', h('p', 'two'), h('ul', h('li', 'two-a'))), h('li', 'three')),
    'after');
  assert.equal(C.htmlToText(doc), 'Items:\n\n- one\n- two\n\n  - two-a\n- three\n\nafter');
});

test('htmlToText: links show href only when it differs from the text', () => {
  const doc = h('body',
    h('p', 'See ', h('a', { href: 'https://example.com/x' }, 'the docs'), '.'),
    h('p', h('a', { href: 'https://example.com/y' }, 'https://example.com/y')),
    h('p', h('a', { href: 'mailto:a@example.com' }, 'a@example.com')),
    h('p', h('a', { href: '#top' }, 'top')),
    h('p', 'Direct: ', h('a', { href: 'tel:(651)%20379-2240' }, '651-379-2240')),
    h('p', h('a', { href: 'https://track.example/z' }, h('img', { src: 'x' }))));
  assert.equal(C.htmlToText(doc),
    'See the docs <https://example.com/x>.\n\nhttps://example.com/y\n\na@example.com\n\ntop\n\nDirect: 651-379-2240');
});

test('htmlToText: blockquote lines get "> ", nested twice', () => {
  const doc = h('body', h('p', 'Reply'),
    h('blockquote', h('p', 'quoted'), h('p', 'more'), h('blockquote', 'deeper')), 'end');
  assert.equal(C.htmlToText(doc), 'Reply\n\n> quoted\n>\n> more\n>\n> > deeper\n\nend');
});

test('htmlToText: pre keeps its whitespace; tables are space-separated cells', () => {
  const doc = h('body', h('pre', '  a\n    b'),
    h('table', h('tbody', h('tr', h('td', 'Total'), h('td', '$5')), h('tr', h('td', 'Tax'), h('td', '$1')))));
  assert.equal(C.htmlToText(doc), '  a\n    b\n\nTotal $5\nTax $1');
});

test('htmlToText: img alt text, empty input', () => {
  assert.equal(C.htmlToText(h('body', h('img', { alt: 'Logo' }), ' Hi')), 'Logo Hi');
  assert.equal(C.htmlToText(h('body')), '');
  assert.equal(C.htmlToText(null), '');
});

test('quote: "> " per line, ">" on blank, newline-terminated like the server', () => {
  assert.equal(C.quote('a\n\nb'), '> a\n>\n> b\n');
  assert.equal(C.quote('> x'), '> > x\n');
  assert.equal(C.quote('\n\n  \n'), '');
  assert.equal(C.quote('a\r\n\r\n\r\nb\n\n'), '> a\n>\n> b\n');
});

test('tokenAt: the recipient around the caret', () => {
  assert.deepEqual(C.tokenAt('jo', 2), { start: 0, end: 2, query: 'jo' });
  const v = 'a@x.example, bo, c@y';
  assert.deepEqual(C.tokenAt(v, 15), { start: 13, end: 15, query: 'bo' });
  assert.deepEqual(C.tokenAt(v, 14), { start: 13, end: 15, query: 'b' });
  assert.deepEqual(C.tokenAt(v, v.length), { start: 17, end: v.length, query: 'c@y' });
  assert.equal(C.tokenAt('a@x, ', 5).query, '');
  assert.equal(C.tokenAt('a@x; da', 7).query, 'da');
});

test('tokenAt: commas inside a quoted name do not split', () => {
  const v = '"Doe, Jane" <j@x>, mi';
  assert.deepEqual(C.tokenAt(v, v.length), { start: 19, end: v.length, query: 'mi' });
  assert.deepEqual(C.tokenAt(v, 4), { start: 0, end: 17, query: '"Doe' });
  assert.equal(C.tokenAt('"a\\"b, c" <z>, q', 16).query, 'q');
});

test('replaceToken: swaps the token and appends ", "', () => {
  let v = 'a@x.example, bo';
  let r = C.replaceToken(v, C.tokenAt(v, v.length), 'Bob <bob@example.com>');
  assert.deepEqual(r, { value: 'a@x.example, Bob <bob@example.com>, ', caret: 36 });

  r = C.replaceToken('jo', C.tokenAt('jo', 2), 'Jo <jo@x>');
  assert.deepEqual(r, { value: 'Jo <jo@x>, ', caret: 11 });

  // In the middle: the old separator isn't doubled, the rest is kept.
  v = 'bo, c@y';
  r = C.replaceToken(v, C.tokenAt(v, 2), 'Bob <b@x>');
  assert.equal(r.value, 'Bob <b@x>, c@y');
  assert.equal(r.caret, 11);

  // No space after the comma before the token: one is added.
  v = 'a@x,bo';
  r = C.replaceToken(v, C.tokenAt(v, 6), 'Bob <b@x>');
  assert.equal(r.value, 'a@x, Bob <b@x>, ');
});

test('drafts: parse, compare, prune to the newest', () => {
  const d = { to: 'a', cc: '', bcc: '', subject: 's', body: 'b', at: 5 };
  assert.deepEqual(C.parseDraft(JSON.stringify(d)), { ...d, sent: false, files: [] });
  assert.equal(C.parseDraft('{"to":"a"}'), null);
  assert.equal(C.parseDraft('nope'), null);
  assert.equal(C.parseDraft('null'), null);
  assert.equal(C.parseDraft(JSON.stringify({ ...d, at: 'x' })).at, 0);

  assert.equal(C.sameFields(d, { ...d, at: 9 }), true);
  assert.equal(C.sameFields(d, { ...d, body: 'c' }), false);

  const entries = Array.from({ length: 25 }, (_, i) => ({ key: 'k' + i, at: (i * 7) % 25 }));
  const gone = C.prune(entries, 20);
  assert.equal(gone.length, 5);
  const keptAts = entries.filter((e) => !gone.includes(e.key)).map((e) => e.at);
  assert.ok(Math.min(...keptAts) > Math.max(...entries.filter((e) => gone.includes(e.key)).map((e) => e.at)));
  assert.deepEqual(C.prune(entries.slice(0, 3)), []);
  assert.equal(C.DRAFT_CAP, 20);
});

test('settle: only the send\'s own redirect drops the draft', () => {
  const id = '<0123456789abcdef0123456789abcdef@pneu.server>';
  const m = C.parseMarker(JSON.stringify({ key: 'pneu:draft:reply:personal:a@b', id, at: 1 }));
  assert.ok(m);
  const keep = { drop: null, clear: false, id: null };

  assert.deepEqual(C.settle(null, { sent: true }), keep);
  // Redirected by the send (#sent): the message went out.
  assert.deepEqual(C.settle(m, { sent: true }), { drop: m.key, clear: true, id: null });
  // Anywhere else (Back, u, a list): the POST may still be in flight or dead.
  assert.deepEqual(C.settle(m, { compose: false }), keep);
  assert.deepEqual(C.settle(m, { compose: true, key: 'pneu:draft:compose:personal' }), keep);
  // The failed send's own re-render (error banner): keep the draft, drop the marker.
  assert.deepEqual(C.settle(m, { compose: true, key: m.key, error: true }), { drop: null, clear: true, id: null });
  // Back on the same draft with no answer: keep both, and the marker's id
  // for a draft that lost its own.
  assert.deepEqual(C.settle(m, { compose: true, key: m.key, error: false }), { drop: null, clear: false, id });
  // A marker id that isn't a pneu id is none.
  assert.equal(C.parseMarker(JSON.stringify({ key: m.key, id: '<x@evil>' })).id, '');
});

test('persistForSend: no send unless the id is in local storage', () => {
  const id = '<0123456789abcdef0123456789abcdef@pneu.server>';
  const key = 'pneu:draft:compose:personal';
  const draft = { to: 'a', cc: '', bcc: '', subject: 's', body: 'b', at: 5, id, idAt: 5, sent: true };
  const mem = () => {
    const m = new Map();
    return { setItem: (k, v) => m.set(k, String(v)), getItem: (k) => (m.has(k) ? m.get(k) : null), m };
  };
  const throwing = { setItem() { throw new Error('QuotaExceededError'); }, getItem() { throw new Error('SecurityError'); } };
  const dropping = { setItem() {}, getItem() { return null; } }; // accepts, keeps nothing

  let l = mem(), s = mem();
  assert.equal(C.persistForSend(l, s, key, draft), true);
  assert.equal(C.parseDraft(l.getItem(key)).id, id);
  assert.equal(C.parseMarker(s.getItem(C.SENDING_KEY)).id, id);
  assert.equal(C.parseMarker(s.getItem(C.SENDING_KEY)).at, draft.idAt);

  s = mem();
  assert.equal(C.persistForSend(throwing, s, key, draft), false);
  assert.equal(s.getItem(C.SENDING_KEY), null); // no marker for a send that won't go
  assert.equal(C.persistForSend(dropping, mem(), key, draft), false);
  // Session storage failing only loses the second copy.
  l = mem();
  assert.equal(C.persistForSend(l, throwing, key, draft), true);
});

test('submitDraft: pruning never costs the submitted draft', () => {
  const mem = () => {
    const m = new Map();
    return {
      setItem: (k, v) => m.set(k, String(v)), getItem: (k) => (m.has(k) ? m.get(k) : null),
      removeItem: (k) => m.delete(k), key: (i) => [...m.keys()][i] ?? null, get length() { return m.size; }, m,
    };
  };
  const id = '<0123456789abcdef0123456789abcdef@pneu.server>';
  const base = { to: 'a', cc: '', bcc: '', subject: 's', body: 'b' };
  const key = 'pneu:draft:compose:personal';
  const now = 1000;
  // Twenty drafts stamped ahead of a clock that was since corrected, and
  // one older submitted draft with an unresolved send.
  const l = mem(), s = mem();
  for (let i = 0; i < 20; i++) l.setItem('pneu:draft:reply:p:' + i, JSON.stringify({ ...base, at: now + 1e9 + i }));
  const sentKey = 'pneu:draft:reply:p:sent';
  l.setItem(sentKey, JSON.stringify({ ...base, at: 1, id, idAt: 1, sent: true }));
  const draft = { ...base, at: now, id, idAt: now, sent: true };
  assert.equal(C.submitDraft(l, s, key, draft), true);
  assert.equal(C.parseDraft(l.getItem(key)).id, id);
  assert.ok(l.getItem(sentKey), 'a submitted draft was evicted');
  assert.equal([...l.m.keys()].filter((k) => k.startsWith(C.DRAFT_PREFIX) && !C.parseDraft(l.getItem(k)).sent).length, C.DRAFT_CAP - 1);
  // Later saves trim the same way: the active and submitted drafts stay.
  C.capDrafts(l, key);
  assert.ok(l.getItem(key) && l.getItem(sentKey));
});

test('draft ids: kept with the draft, dropped past the server\'s record', () => {
  const id = '<0123456789abcdef0123456789abcdef@pneu.server>';
  const base = { to: 'a', cc: '', bcc: '', subject: 's', body: 'b', at: 5 };
  const d = C.parseDraft(JSON.stringify({ ...base, id, idAt: 1000, sent: true }));
  assert.equal(d.id, id);
  assert.equal(d.sent, true);
  assert.equal(C.draftID(d, 1000), id);
  assert.equal(C.draftID(d, 1000 + C.ID_KEEP - 1), id);
  // Submitted: the id stays whatever the clock does; only a discard drops it.
  assert.equal(C.draftID(d, 1000 + 10 * C.ID_KEEP), id);
  assert.equal(C.draftID(d, 0), id);
  // Never submitted: an id older than the server's record is dropped, and
  // one from the future (a clock gone backwards) too.
  const unsent = { ...d, sent: false };
  assert.equal(C.draftID(unsent, 1000 + C.ID_KEEP - 1), id);
  assert.equal(C.draftID(unsent, 1000 + C.ID_KEEP), null);
  assert.equal(C.draftID(unsent, 999), null);
  assert.equal(C.ID_KEEP, 30 * 24 * 60 * 60 * 1000);
  // Anything that isn't a pneu id is no id.
  for (const bad of ['<x@pneu.h>', '<0123456789ABCDEF0123456789ABCDEF@pneu.server>', id + ' ', '<0123456789abcdef0123456789abcdef@evil>', 7]) {
    const p = C.parseDraft(JSON.stringify({ ...base, id: bad, idAt: 1000 }));
    assert.equal(p.id, undefined, String(bad));
    assert.equal(C.draftID(p, 1000), null);
  }
  const noAt = C.parseDraft(JSON.stringify({ ...base, id, sent: false }));
  assert.equal(C.draftID(noAt, 1000), null);
  // A draft saved before ids were kept.
  const old = C.parseDraft(JSON.stringify(base));
  assert.equal(old.sent, false);
  assert.equal(C.draftID(old, 1000), null);
  assert.equal(C.draftID(null, 1000), null);
});

test('sentBlock: a submitted draft past the server\'s record doesn\'t go', () => {
  const day = 24 * 60 * 60 * 1000, at = 1000;
  for (const [age, goes] of [[0, true], [C.ID_KEEP - day - 1, true], [C.ID_KEEP - day, false], [C.ID_KEEP, false], [10 * C.ID_KEEP, false], [-1, false], [NaN, false]]) {
    assert.equal(C.sentBlock(true, at, at + age) === '', goes, String(age));
    assert.equal(C.sentBlock(false, at, at + age), ''); // never submitted: draftID's to decide
  }
  assert.match(C.sentBlock(true, at, 0), /may have been, .* Look in Sent .*, copy the text, discard the draft and start again\.$/);
});

test('parseMarker rejects junk and foreign keys', () => {
  assert.equal(C.parseMarker(null), null);
  assert.equal(C.parseMarker('{'), null);
  assert.equal(C.parseMarker(JSON.stringify({ key: 'pneu:undo' })), null);
  assert.equal(C.parseMarker(JSON.stringify({ key: 'pneu:draft:compose:p' })).id, '');
  assert.equal(C.parseMarker(JSON.stringify({ key: 'pneu:draft:compose:p', at: 'x' })).at, 0); // too old to send
  assert.equal(C.SENDING_KEY, 'pneu:sending');
});

const sha = (c) => c.repeat(64);
const file = (over) => ({ id: sha('a'), name: 'report.pdf', type: 'application/pdf', size: 1200, inline: false, ...over });

test('files: a manifest round-trips, and an entry that isn\'t whole blocks rather than goes', () => {
  const f = file();
  assert.deepEqual(C.parseFiles(JSON.stringify([f])), [f]);
  assert.deepEqual(C.parseFiles([f]), [f]);
  assert.equal(C.filesJSON(C.parseFiles(C.filesJSON([f]))), C.filesJSON([f]));
  assert.deepEqual(JSON.parse(C.filesJSON([f])), [f]);
  for (const none of ['', '[]', null, undefined, []]) {
    assert.deepEqual(C.parseFiles(none), [], String(none));
    assert.equal(C.filesJSON(none), '');
  }
  for (const bad of ['nope', '[', '{}', 'null', '7', {}, 7]) {
    const got = C.parseFiles(bad);
    assert.equal(got.length, 1, String(bad));
    assert.equal(got[0].id, undefined);
    assert.notEqual(C.sendBlock(got), '', String(bad));
  }
  for (const bad of [null, 7, {}, file({ id: undefined }), file({ id: sha('A') }), file({ id: 'a' }), file({ id: sha('a') + 'a' }),
    file({ name: 7 }), file({ type: null }), file({ size: -1 }), file({ size: '9' }),
    file({ inline: undefined }), file({ inline: 'false' }), file({ inline: 0 }),
    // An inline one no marker could name shows whatever the text has.
    file({ inline: true }), file({ inline: true, type: 'image/png', name: 7 }), file({ inline: true, type: 'image/png', size: -1 })]) {
    const got = C.liveFiles('no marker', C.parseFiles([bad]));
    assert.equal(got.length, 1, JSON.stringify(bad));
    assert.equal(got[0].id, undefined, JSON.stringify(bad));
    assert.notEqual(C.sendBlock(got), '', JSON.stringify(bad));
  }
  // The page's own state never leaves it.
  assert.equal(C.filesJSON([{ ...f, state: 'gone', chip: {}, file: {} }]), C.filesJSON([f]));
});

test('drafts: the files are the draft\'s, and one holding only a file is a draft', () => {
  const empty = { to: '', cc: '', bcc: '', subject: '', body: '' };
  assert.equal(C.sameFields({ ...empty, files: [file()] }, { ...empty, files: [] }), false);
  assert.equal(C.sameFields({ ...empty, files: [file()] }, { ...empty, files: [file()] }), true);
  assert.equal(C.sameFields({ ...empty, files: [file()] }, { ...empty, files: [file({ name: 'b.pdf' })] }), false);
  assert.equal(C.sameFields(empty, { ...empty, files: [] }), true); // a draft from before files
  const d = C.parseDraft(JSON.stringify({ ...empty, at: 1, files: [file(), file({ id: undefined, name: 'half.zip' })] }));
  assert.deepEqual(d.files.map((f) => [f.name, f.id]), [['report.pdf', sha('a')], ['half.zip', undefined]]);
});

test('sendBlock: nothing goes while a file is uploading, unfinished, failed or gone', () => {
  assert.equal(C.sendBlock([]), '');
  assert.equal(C.sendBlock([file(), file({ state: '' })]), '');
  assert.match(C.sendBlock([file(), file({ id: undefined, state: 'up', name: 'x.zip' })]), /“x\.zip” is still uploading/);
  assert.match(C.sendBlock([file({ id: undefined, state: 'failed' })]), /didn’t upload/);
  assert.match(C.sendBlock([file({ id: undefined })]), /didn’t finish/);
  assert.match(C.sendBlock([file({ state: 'gone' })]), /no longer has “report\.pdf”/);
});

test('a submitted draft with a file gone goes to the server, and its chip says only that', () => {
  const gone = file({ state: 'gone' });
  assert.equal(C.sendBlock([gone], true), '');
  assert.match(C.sendBlock([gone, file({ id: undefined })], true), /didn’t finish/);
  assert.match(C.sendBlock([file({ id: undefined, state: 'failed' })], true), /didn’t upload/);
  assert.equal(C.fileNote(gone, true), 'no longer here');
  assert.equal(C.fileNote(gone, false), 'no longer here: attach it again');
  assert.equal(C.fileNote(file(), false), '');
  assert.equal(C.fileNote(file({ state: 'up', part: 0.499 }), false), '49%');
  assert.equal(C.fileNote(file({ state: 'failed', why: 'too big' }), false), 'too big');
  assert.match(C.fileNote(file({ id: undefined }), true), /didn’t finish/);
});

test('takeDraft: the stored draft at load, and on a return from the cache', () => {
  const id = (c) => '<' + c.repeat(32) + '@pneu.server>';
  const d = C.parseDraft(JSON.stringify({ to: 'a', cc: '', bcc: '', subject: '', body: '', at: 9, id: id('a'), idAt: 5, sent: false }));
  const page = { now: 10, id: id('b'), idAt: 7, marker: null, error: false, had: false };
  const own = { leave: false, draft: null, id: id('b'), idAt: 7, sent: false };
  assert.deepEqual(C.takeDraft(null, page), own);
  assert.deepEqual(C.takeDraft(d, page), { leave: false, draft: d, id: id('a'), idAt: 5, sent: false });
  const sent = { ...d, sent: true };
  assert.deepEqual(C.takeDraft(sent, page), { leave: false, draft: sent, id: id('a'), idAt: 5, sent: true });
  // Past the server's record: the page's own id.
  assert.deepEqual(C.takeDraft(d, { ...page, now: 5 + C.ID_KEEP }), { ...own, draft: d });
  // The draft lost its id and the marker kept it: submitted.
  assert.deepEqual(C.takeDraft(null, { ...page, marker: id('c'), markerAt: 3 }), { ...own, id: id('c'), idAt: 3, sent: true });
  // A failed send's re-render is the draft, under the id it was sent with.
  assert.deepEqual(C.takeDraft({ ...sent, id: id('b') }, { ...page, error: true }), { ...own, idAt: 5, sent: true });
  assert.deepEqual(C.takeDraft(sent, { ...page, error: true }), { ...own, sent: true });
  // Back, with the draft gone: sent or discarded elsewhere, unless the
  // marker says its send is still unanswered.
  assert.equal(C.takeDraft(null, { ...page, had: true }).leave, true);
  assert.equal(C.takeDraft(null, { ...page, had: true, marker: id('b') }).leave, false);
  assert.equal(C.takeDraft(d, { ...page, had: true }).leave, false);
});

test('takeFiles: back from the cache, the page\'s images out of the text only for its own text', () => {
  const id = (c) => '<' + c.repeat(32) + '@pneu.server>';
  const img = (name) => file({ name, type: 'image/png', inline: true });
  const page = { id: id('a'), body: '[image: in.png]\n', files: [file(), img('in.png'), img('out.png')] };
  const names = (d, p = page) => C.takeFiles(d, p).map((f) => f.name);
  const d = { id: id('a'), body: page.body, files: [img('in.png')] }; // another page removed the file
  assert.deepEqual(names(d), ['in.png', 'out.png']);
  assert.deepEqual(names({ ...d, body: page.body + '[image: out.png]' }), ['in.png']); // typed there, as text
  assert.deepEqual(names({ ...d, id: id('b') }), ['in.png']);
  assert.deepEqual(names({ ...d, id: undefined }), ['in.png']);
  assert.deepEqual(names({ ...d, body: '', files: [] }), []);
  assert.deepEqual(names({ ...d, files: [img('in.png'), img('stray.png')] }, { ...page, files: [] }), ['in.png']);
});

test('noteSave: a change to the files the browser didn\'t keep is said once', () => {
  const note = { stored: 'a', seen: 'a' };
  for (const [files, kept, warn, why] of [
    ['a', false, false, 'typing'],
    ['b', false, true, 'a change'],
    ['b', false, false, 'typing after it'],
    ['c', false, true, 'another change'],
    ['a', false, false, 'back as it was stored'],
    ['c', false, true, 'changed again'],
    ['c', true, false, 'kept at last'],
    ['c', false, false, 'typing'],
    ['a', false, true, 'no longer what is stored'],
  ]) assert.equal(C.noteSave(note, files, kept), warn, why);
});

test('account: kept with the draft, restored only where From offers it, and no draft alone', () => {
  const d = { to: 'a', cc: '', bcc: '', subject: '', body: '', account: 'work' };
  assert.equal(C.parseDraft(JSON.stringify(d)).account, 'work');
  assert.equal('account' in C.parseDraft(JSON.stringify({ ...d, account: 7 })), false);
  assert.equal(C.sameFields(d, { ...d, account: 'personal' }), true);
  const options = [{ value: 'personal', disabled: false }, { value: 'work', disabled: false }, { value: 'new', disabled: true }];
  assert.equal(C.pickAccount('work', options), 'work');
  assert.equal(C.pickAccount('new', options), '');
  assert.equal(C.pickAccount('gone', options), '');
  assert.equal(C.pickAccount(undefined, options), '');
  assert.equal(C.pickAccount('work', null), '');
});

test('saveDraft: false when the browser didn\'t keep it', () => {
  const m = new Map();
  const mem = { setItem: (k, v) => m.set(k, v), getItem: (k) => m.get(k) ?? null, removeItem: (k) => m.delete(k), key: (i) => [...m.keys()][i] ?? null, get length() { return m.size; } };
  const draft = { to: 'a', files: [file()] };
  assert.equal(C.saveDraft(mem, 'pneu:draft:compose:p', draft), true);
  assert.deepEqual(JSON.parse(m.get('pneu:draft:compose:p')), draft);
  assert.equal(C.saveDraft({ ...mem, setItem() { throw new Error('QuotaExceededError'); } }, 'pneu:draft:compose:p', { to: 'b' }), false);
  assert.equal(C.saveDraft({ ...mem, setItem() {} }, 'pneu:draft:compose:p', { to: 'b' }), false); // takes it, keeps nothing
});

test('markGone: the ids the server doesn\'t hold', () => {
  const files = [file(), file({ id: sha('b') }), file({ id: undefined })];
  C.markGone(files, [sha('a')]);
  assert.deepEqual(files.map((f) => f.state), [undefined, 'gone', undefined]);
  C.markGone(files, [sha('a'), sha('b')]); // attached again, from another page
  assert.deepEqual(files.map((f) => f.state), [undefined, '', undefined]);
});

test('refuseFile: the draft\'s files together, and how many', () => {
  const half = file({ size: C.MAX_FILES_BYTES / 2 });
  assert.equal(C.filesSize([half, half]), C.MAX_FILES_BYTES);
  assert.equal(C.refuseFile([half], { name: 'b', size: half.size }), '');
  assert.match(C.refuseFile([half], { name: 'b', size: half.size + 1 }), /“b” \(9\.0 MB\).* past 18\.0 MB/);
  assert.equal(C.refuseFile(Array(C.MAX_FILES - 1).fill(file({ size: 1 })), { name: 'b', size: 1 }), '');
  assert.match(C.refuseFile(Array(C.MAX_FILES).fill(file({ size: 1 })), { name: 'b', size: 1 }), /100 files/);
  assert.deepEqual([0, 999, 1000, 12345, 999499, 999500, 18e6].map(C.sizeText),
    ['0 B', '999 B', '1.0 KB', '12 KB', '999 KB', '1.0 MB', '18.0 MB']);
});

test('uploadError: an old client, too big, and a link that dropped', () => {
  assert.match(C.uploadError(404, '404 page not found'), /pneu update/);
  assert.match(C.uploadError(413, 'too large'), /too big/);
  assert.match(C.uploadError(0, ''), /dropped/);
  assert.match(C.uploadError(502, '{"ok":false,"error":"x","link":"not-sent"}'), /can’t reach/);
  assert.match(C.uploadError(504, '{"ok":false,"error":"x","link":"unknown"}'), /didn’t answer/);
  assert.match(C.uploadError(500, '<b>no</b>'), /HTTP 500/);
  assert.match(C.uploadError(200, 'null'), /HTTP 200/); // an answer that isn't an entry
});

test('discardDraft: the marker goes with its own draft, and only with it', () => {
  const mem = (o) => {
    const m = new Map(Object.entries(o));
    return { getItem: (k) => (m.has(k) ? m.get(k) : null), removeItem: (k) => m.delete(k) };
  };
  const key = 'pneu:draft:compose:personal';
  const id = '<0123456789abcdef0123456789abcdef@pneu.server>';
  let l = mem({ [key]: '{}' }), s = mem({ [C.SENDING_KEY]: JSON.stringify({ key, id, at: 1 }) });
  C.discardDraft(l, s, key);
  assert.equal(l.getItem(key), null);
  // Left behind, this is how the next draft under key got the old id back.
  assert.deepEqual(C.settle(C.parseMarker(s.getItem(C.SENDING_KEY)), { compose: true, key }), { drop: null, clear: false, id: null });

  l = mem({ [key]: '{}' });
  s = mem({ [C.SENDING_KEY]: JSON.stringify({ key: key + '2', id, at: 1 }) });
  C.discardDraft(l, s, key);
  assert.ok(s.getItem(C.SENDING_KEY), 'another draft\'s marker');
  // Storage the browser refuses.
  l = mem({ [key]: '{}' });
  C.discardDraft(l, null, key);
  assert.equal(l.getItem(key), null);
  C.discardDraft(null, null, key);
});

// The server's half reads the same cases: TestInlineCases (internal/web).
const INLINE = JSON.parse(require('node:fs').readFileSync(require('node:path').join(__dirname, '../testdata/compose/inline.json'), 'utf8'));

test('liveFiles: the attached, and the images the text has a marker for', () => {
  assert.ok(INLINE.placed.length > 20);
  for (const c of INLINE.placed) {
    const files = c.files.map((f) => file({ ...f, type: 'image/png' }));
    assert.deepEqual(C.liveFiles(c.body, files).map((f) => files.indexOf(f)), c.live, c.name);
  }
});

test('imageName: one the server leaves as it is, unique, with nothing that ends a marker', () => {
  for (const c of INLINE.names) {
    const got = C.imageName(c.name, c.type, c.taken);
    assert.equal(got, c.want, JSON.stringify(c.name));
    assert.deepEqual(C.liveFiles('[image: ' + got + ']', [file({ name: got, inline: true })]).length, 1);
  }
});

test('imageType: the four, from their first bytes', () => {
  const type = (s) => C.imageType(Uint8Array.from(s, (c) => c.charCodeAt(0)));
  assert.equal(type('\x89PNG\r\n\x1a\n\0\0\0\rIHDR'), 'image/png');
  assert.equal(type('\xff\xd8\xff\xe0\0\x10JFIF'), 'image/jpeg');
  assert.equal(type('GIF87a'), 'image/gif');
  assert.equal(type('GIF89a....'), 'image/gif');
  assert.equal(type('RIFF\n\0\r\xffWEBPVP8 '), 'image/webp');
  for (const no of ['', '\x89PNG', 'GIF88a', 'RIFF1234WAVEfmt ', ' \xff\xd8\xff', '<svg xmlns=', '\0\0\0\x18ftypheic', 'BM']) assert.equal(type(no), '', no);
});

// put runs an edit placeMarkers gives on a body with its caret at the "|",
// and shows where the caret ends.
const put = (s, ...names) => {
  const at = s.indexOf('|'), v = s.replace('|', '');
  const m = C.placeMarkers(v, at, names);
  const to = v.slice(0, m.at) + m.text + v.slice(m.at);
  return to.slice(0, m.caret) + '|' + to.slice(m.caret);
};

test('placeMarkers: on a line of its own, breaking only what needs it', () => {
  const A = '[image: a.png]';
  for (const [from, want] of [
    ['|', A + '\n|'],
    ['hi|', 'hi\n' + A + '\n|'],
    ['hi\n|', 'hi\n' + A + '\n|'],
    ['|hi', A + '\n|hi'],
    ['one tw|o', 'one tw\n' + A + '\n|o'],
    ['one|\ntwo', 'one\n' + A + '\n|two'],
    ['\n|\ntwo', '\n' + A + '\n|two'],
    ['|\n\nOn x wrote:\n> q\n', A + '\n|\nOn x wrote:\n> q\n'], // a reply
    ['hi  |  \ntwo', 'hi  \n' + A + '  \n|two'],
    [' |\n', ' ' + A + '\n|'],
    // Typing at the head of a quote, or of its attribution, would unmake it.
    ['|\nOn x wrote:\n> q', A + '\n|\nOn x wrote:\n> q'],
    ['hi|\n> q', 'hi\n' + A + '\n|\n> q'],
    // A quoted line stays whole, and so does another marker's.
    ['> one tw|o\n> three', '> one two\n' + A + '\n|\n> three'],
    ['|> one\ntwo', '> one\n' + A + '\n|two'],
    ['> one|', '> one\n' + A + '\n|'],
    ['[image: |b.png]\n', '[image: b.png]\n' + A + '\n|'],
    // Nor is the caret left at the head of one.
    ['hi|\n[image: b.png]', 'hi\n' + A + '\n|\n[image: b.png]'],
    ['|\n [image: b.png]\ntwo', A + '\n|\n [image: b.png]\ntwo'],
    ['[image: b.png]|\n[image: c.png]\n', '[image: b.png]\n' + A + '\n|\n[image: c.png]\n'],
  ]) {
    const got = put(from, 'a.png');
    assert.equal(got, want, JSON.stringify(from));
    assert.equal(C.liveFiles(got.replace('|', ''), [file({ name: 'a.png', inline: true })]).length, 1, JSON.stringify(from));
  }
  assert.equal(put('hi|', 'a.png', 'b.png'), 'hi\n[image: a.png]\n[image: b.png]\n|');
});

test('caretAfter: never at the head of a marker or a quote, nor on a marker or a quoted line', () => {
  const m = '[image: a.png]\n';
  for (const [value, at, want] of [
    ['', 0, 0],
    ['hi\n', 3, 3],
    ['hi\nthere', 3, 3],
    ['hi\n' + m, 3, 2],
    ['\n' + m, 1, 0],
    ['hi\n\n' + m, 4, 3],
    [m + m, m.length, -1],
    [m, 0, -1],
    ['hi\n> q\n', 3, 2],
    ['hi\nAnn wrote:\n> q\n', 3, 2],
    ['> q\n' + m, 4, -1],
    [m + 'text', m.length, m.length],
  ]) assert.equal(C.caretAfter(value, at), want, JSON.stringify([value, at]));
});

test('removeMarkers: every one, their lines with them, as one edit', () => {
  const cut = (s, name = 'a.png') => {
    const m = C.removeMarkers(s, name);
    return m && s.slice(0, m.start) + m.text + s.slice(m.end);
  };
  for (const [from, want] of [
    ['[image: a.png]', ''],
    ['hi\n[image: a.png]\n', 'hi\n'],
    ['hi\n [image: a.png] \nbye', 'hi\nbye'],
    ['[image: a.png]\none\n[image: b.png]\n\n[image: a.png]\ntwo', 'one\n[image: b.png]\n\ntwo'],
    ['[image: a.png]\n> [image: a.png]\n[image: a.png] x', '> [image: a.png]\n[image: a.png] x'],
    ['> [image: a.png]\n', null],
    ['', null],
  ]) assert.equal(cut(from), want, JSON.stringify(from));
  assert.equal(cut('[image: a+b.png]\n[image: aab.png]', 'a+b.png'), '[image: aab.png]');
});

test('trimEdit: the same edit, less a newline both ends have', () => {
  for (const [from, start, end, text, want] of [
    ['a\nb\n', 0, 4, 'b\n', { start: 0, end: 3, text: 'b' }],
    ['a\n\n', 0, 3, '\n', { start: 0, end: 2, text: '' }],
    ['a\nb', 0, 3, 'b\n', { start: 0, end: 3, text: 'b\n' }],
    ['a\nb\n', 0, 2, '', { start: 0, end: 2, text: '' }],
    ['a\n', 2, 2, 'b\n', { start: 2, end: 2, text: 'b\n' }], // nothing replaced: the newline before isn't its
  ]) {
    const got = C.trimEdit(from, start, end, text);
    assert.deepEqual(got, want, JSON.stringify(from));
    assert.equal(from.slice(0, got.start) + got.text + from.slice(got.end), from.slice(0, start) + text + from.slice(end));
  }
});

test('landAt: where it was dropped, unless the body has changed', () => {
  assert.equal(C.landAt({ body: 'hi', caret: 1 }, { body: 'hi', caret: 2 }), 1);
  assert.equal(C.landAt({ body: 'hi', caret: 1 }, { body: 'hi!', caret: 3 }), 3);
});

test('an image in the text: its chip says so, and only a raster type goes', () => {
  const f = file({ name: 'a.png', type: 'image/png', inline: true });
  assert.equal(C.fileNote(f, false), 'in the text');
  assert.equal(C.fileNote({ ...f, state: 'up', part: 0.5 }, false), 'in the text · 50%');
  assert.deepEqual(C.parseFiles([f]), [f]);
  assert.equal(C.parseFiles([{ ...f, type: 'image/svg+xml' }])[0].id, undefined);
  // An undo can have back more than a pick would be let add.
  assert.match(C.sendBlock(Array(C.MAX_FILES + 1).fill(f)), /100 files/);
  const half = { ...f, size: C.MAX_FILES_BYTES / 2 };
  assert.equal(C.sendBlock([half, half]), '');
  assert.match(C.sendBlock([half, { ...half, size: half.size + 1 }]), /more than 18\.0 MB/);
});
