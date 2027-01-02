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

test('htmlToText: a link\'s note follows its last word, before the break its block leaves', () => {
  const doc = h('body', h('a', { href: 'https://example.com/a b' }, h('div', 'View it')), h('p', 'after'));
  assert.equal(C.htmlToText(doc), 'View it <https://example.com/a%20b>\n\nafter');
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

// ---- the phone's send (docs/phone-compose.md, sections 2 to 4) ----------

const PID = '<' + 'a'.repeat(32) + '@pneu.example>';
const PID2 = '<' + 'b'.repeat(32) + '@pneu.example>';
function mem(init) {
  const m = new Map(Object.entries(init || {}));
  return {
    get length() { return m.size; }, key: (i) => [...m.keys()][i] ?? null,
    setItem: (k, v) => m.set(k, String(v)), getItem: (k) => (m.has(k) ? m.get(k) : null), removeItem: (k) => m.delete(k), m,
  };
}
function pendingDraft(o) {
  return Object.assign({ to: 'a@x', cc: '', bcc: '', subject: 'Hi', body: 'b', account: 'personal', files: [], at: 1, id: PID, idAt: 1000, sent: true, pending: { id: PID, at: 2000 } }, o);
}


test('parseDraft: pending only as the draft\'s own id and a time, on a draft marked sent; told only a terminal state; rev only a count', () => {
  const p = (o) => C.parseDraft(JSON.stringify(pendingDraft(o)));
  assert.deepEqual(p().pending, { id: PID, at: 2000 });
  assert.equal(p({ pending: { id: PID2, at: 2000 } }).pending, undefined); // another id
  assert.equal(p({ sent: false }).pending, undefined);
  for (const bad of [{ id: PID }, { id: PID, at: '2000' }, { id: 'x', at: 1 }, null, 'x', { id: PID, at: Infinity }]) {
    assert.equal(p({ pending: bad }).pending, undefined, JSON.stringify(bad));
  }
  for (const s of ['sent-no-copy', 'maybe', 'changed', 'not-sent']) assert.equal(p({ told: s }).told, s);
  for (const s of ['sent', 'closed', 'sending', 'refused', '__proto__', 1]) assert.equal(p({ told: s }).told, undefined, String(s));
  assert.deepEqual(p({ reply: { inReplyTo: '<m@x>', references: '<r@x> <m@x>', extra: 1 } }).reply, { inReplyTo: '<m@x>', references: '<r@x> <m@x>' });
  assert.equal(p({ reply: { inReplyTo: 1, references: '' } }).reply, undefined);
  assert.equal(p({ rev: 7 }).rev, 7);
  for (const bad of [0, -1, 1.5, '7', null, 2 ** 60]) assert.equal(p({ rev: bad }).rev, undefined, String(bad));
  // nonce and box: 32 lowercase hex digits, or nothing.
  const hex = '0123456789abcdef'.repeat(2);
  assert.deepEqual([p({ nonce: hex }).nonce, p({ box: hex }).box], [hex, hex]);
  for (const bad of [hex.toUpperCase(), hex.slice(1), hex + '0', 1, null, '../' + hex.slice(3)]) {
    assert.deepEqual([p({ nonce: bad }).nonce, p({ box: bad }).box], [undefined, undefined], String(bad));
  }
});

test('stamp: a draft\'s version, moved by its nonce, id, sent, idAt, pending or rev, each alone, and nothing else', () => {
  const N = 'ab'.repeat(16);
  const d = C.parseDraft(JSON.stringify(pendingDraft({ rev: 3, nonce: N, box: 'cd'.repeat(16) })));
  assert.equal(C.stamp(null), '');
  assert.notEqual(C.stamp(d), '');
  assert.equal(C.stamp(d), C.stamp({ ...d, to: 'b@x', body: 'other', files: [{}], at: 99, told: 'maybe', box: 'ef'.repeat(16), account: 'work' }));
  // Each field alone, on a draft that can carry the change (pending only
  // on a sent draft): the stamp moves.
  const free = C.parseDraft(JSON.stringify({ ...d, pending: undefined }));
  for (const [base, o] of [
    [free, { nonce: 'ba'.repeat(16) }], [free, { nonce: undefined }], [free, { id: PID2 }], [free, { sent: false }], [free, { idAt: 1001 }], [free, { rev: 4 }],
    [d, { pending: { id: PID, at: 2001 } }], [d, { pending: undefined }],
  ]) {
    const moved = { ...base, ...o };
    assert.notEqual(C.stamp(moved), C.stamp(base), JSON.stringify(o));
  }
});

test('putDraft and removeDraft: only over the version the page last had, each write the next rev', () => {
  const key = 'pneu:draft:compose:personal';
  const l = mem();
  let r = C.putDraft(l, key, '', pendingDraft({ pending: undefined, sent: false }));
  assert.deepEqual([r.ok, r.moved, r.draft.rev], [true, false, 1]);
  const v1 = C.stamp(r.draft);
  assert.equal(C.stamp(C.parseDraft(l.getItem(key))), v1);
  r = C.putDraft(l, key, v1, pendingDraft({ pending: undefined, sent: false, body: 'two' }));
  assert.deepEqual([r.ok, r.draft.rev, C.parseDraft(l.getItem(key)).body], [true, 2, 'two']);
  // A stale page: neither its write nor its deletion lands.
  const now = l.getItem(key);
  r = C.putDraft(l, key, v1, pendingDraft({ body: 'stale' }));
  assert.deepEqual([r.ok, r.moved, l.getItem(key), r.draft.body], [false, true, now, 'two']);
  r = C.removeDraft(l, key, v1);
  assert.deepEqual([r.ok, r.moved, l.getItem(key)], [false, true, now]);
  r = C.putDraft(l, key, '', pendingDraft());
  assert.deepEqual([r.ok, r.moved, l.getItem(key)], [false, true, now]); // gone, as far as that page knew
  // The current version deletes; a page that knew none writes anew.
  r = C.removeDraft(l, key, C.stamp(C.parseDraft(now)));
  assert.deepEqual([r.ok, l.getItem(key)], [true, null]);
  assert.equal(C.putDraft(l, key, '', pendingDraft()).ok, true);
  // A browser that keeps nothing: not kept, not moved.
  const dropping = { length: 0, key: () => null, setItem() {}, getItem() { return null; }, removeItem() {} };
  r = C.putDraft(dropping, key, '', pendingDraft());
  assert.deepEqual([r.ok, r.moved], [false, false]);
});

test('putDraft: a draft stored where none was gets a new nonce, kept by every write over it; its box is fixed from the first', () => {
  const key = 'pneu:draft:compose:personal';
  const l = mem();
  const box = 'cd'.repeat(16), other = 'ef'.repeat(16);
  let r = C.putDraft(l, key, '', pendingDraft({ pending: undefined, sent: false, box, nonce: 'ff'.repeat(16) }));
  const first = r.draft.nonce;
  assert.match(first, /^[0-9a-f]{32}$/);
  assert.notEqual(first, 'ff'.repeat(16)); // the page's own nonce is never taken
  assert.equal(r.draft.box, box);
  r = C.putDraft(l, key, C.stamp(r.draft), pendingDraft({ pending: undefined, sent: false, body: 'two', box: other, nonce: 'ff'.repeat(16), id: PID2 }));
  assert.deepEqual([r.ok, r.draft.nonce, r.draft.box, r.draft.id], [true, first, box, PID2]);
  // Deleted and made anew, the same id and idAt and all: another draft.
  assert.equal(C.removeDraft(l, key, C.stamp(r.draft)).ok, true);
  r = C.putDraft(l, key, '', pendingDraft({ pending: undefined, sent: false, body: 'two', id: PID2 }));
  assert.equal(r.draft.rev, 1);
  assert.notEqual(r.draft.nonce, first);
  // No box given, none stored: none (the desk's outbox is its id's).
  assert.equal(r.draft.box, undefined);
  r = C.putDraft(l, key, C.stamp(r.draft), pendingDraft({ pending: undefined, sent: false, box: 'XY' }));
  assert.equal(r.draft.box, undefined);
  // A stored draft with none takes the page's.
  r = C.putDraft(l, key, C.stamp(r.draft), pendingDraft({ pending: undefined, sent: false, box }));
  assert.equal(r.draft.box, box);
  // A draft from before nonces keeps none: the same draft to every page.
  const old = mem({ [key]: JSON.stringify(pendingDraft({ pending: undefined, sent: false })) });
  r = C.putDraft(old, key, C.stamp(C.parseDraft(old.getItem(key))), pendingDraft({ pending: undefined, sent: false }));
  assert.deepEqual([r.ok, r.draft.nonce], [true, undefined]);
  assert.match(C.mintNonce(), /^[0-9a-f]{32}$/);
  assert.notEqual(C.mintNonce(), C.mintNonce());
});

test('persistPending: the draft with pending stored over the page\'s version and read back, or no send; never the desk\'s session marker', () => {
  const key = 'pneu:draft:compose:personal';
  const l = mem();
  const r = C.persistPending(l, key, '', pendingDraft());
  assert.equal(r.ok, true);
  assert.deepEqual(C.parseDraft(l.getItem(key)).pending, { id: PID, at: 2000 });
  assert.equal(C.stamp(r.draft), C.stamp(C.parseDraft(l.getItem(key))));
  const dropping = { length: 0, key: () => null, setItem() {}, getItem() { return null; }, removeItem() {} };
  const throwing = { length: 0, key: () => null, setItem() { throw new Error('QuotaExceededError'); }, getItem() { return null; }, removeItem() {} };
  assert.equal(C.persistPending(dropping, key, '', pendingDraft()).ok, false);
  assert.equal(C.persistPending(throwing, key, '', pendingDraft()).ok, false);
  // A store that keeps something else: not this pending.
  let held = null;
  const stale = { length: 0, key: () => null, setItem(k, v) { held = v; }, getItem: () => (held === null ? null : JSON.stringify(pendingDraft({ pending: { id: PID, at: 1 } }))), removeItem() {} };
  assert.equal(C.persistPending(stale, key, '', pendingDraft()).ok, false);
  assert.equal(C.persistPending(mem(), key, '', pendingDraft({ pending: undefined })).ok, false);
  // A pending the stored draft can't carry (another id, a draft not sent) is no pending.
  assert.equal(C.persistPending(mem(), key, '', pendingDraft({ pending: { id: PID2, at: 2000 } })).ok, false);
  assert.equal(C.persistPending(mem(), key, '', pendingDraft({ sent: false })).ok, false);
  // Another page's version: nothing written.
  const other = mem({ [key]: JSON.stringify(pendingDraft({ pending: undefined, sent: false, rev: 2 })) });
  const was = other.getItem(key);
  assert.deepEqual([C.persistPending(other, key, '', pendingDraft()).moved, other.getItem(key)], [true, was]);
});

test('answer: only a state the routes name, its status, a thread path for dest, a pneu id for not-sent\'s id', () => {
  assert.deepEqual(C.answer(200, '{"state":"sent","dest":"/t/personal/1f"}'), { state: 'sent', status: 200, dest: '/t/personal/1f', error: '', at: 0, id: '' });
  assert.equal(C.answer(200, '{"state":"sent","dest":"https://evil.example/"}').dest, '');
  assert.equal(C.answer(200, '{"state":"sent","dest":"//evil.example/t/a/1f"}').dest, '');
  assert.equal(C.answer(200, '{"state":"not-sent","id":"' + PID2 + '"}').id, PID2);
  assert.equal(C.answer(200, '{"state":"not-sent","id":"<x@evil>"}').id, '');
  assert.equal(C.answer(409, '{"state":"changed","error":"words"}').error, 'words');
  assert.equal(C.answer(503, '{"state":"refused"}').status, 503);
  for (const [st, text] of [[200, ''], [200, 'not json'], [200, '{"state":"done"}'], [200, '[]'], [200, 'null'], [undefined, '{"state":"sent"}'], [503, '<html>']]) {
    assert.equal(C.answer(st, text).state, '', text);
  }
});

test('terminal: sent and the four a draft keeps; sending, closed, refused, duplicate and nothing don\'t clear pending', () => {
  for (const s of ['sent', 'sent-no-copy', 'maybe', 'changed', 'not-sent']) assert.equal(C.terminal(s), true, s);
  for (const s of ['sending', 'closed', 'refused', 'duplicate', '', '__proto__', 'toString']) assert.equal(C.terminal(s), false, s);
});

test('refusal: a 4xx refused or a duplicate; a refused 503 keeps pending', () => {
  for (const st of [400, 409, 413, 415, 499]) assert.equal(C.refusal(C.answer(st, '{"state":"refused"}')), true, String(st));
  assert.equal(C.refusal(C.answer(409, '{"state":"duplicate","at":1}')), true);
  for (const st of [500, 502, 503, 200, 399]) assert.equal(C.refusal(C.answer(st, '{"state":"refused"}')), false, String(st));
  for (const s of ['sent', 'maybe', 'not-sent', 'closed', 'sending']) assert.equal(C.refusal(C.answer(409, JSON.stringify({ state: s }))), false, s);
  assert.equal(C.refusal({ state: '' }), false);
});

test('matches: the stored draft is the one asked for only with the same id and pending.at', () => {
  const ref = { id: PID, at: 2000 };
  assert.equal(C.matches(pendingDraft(), ref), true);
  assert.equal(C.matches(pendingDraft({ pending: { id: PID, at: 2001 } }), ref), false); // sent again since
  assert.equal(C.matches(pendingDraft({ id: PID2, pending: { id: PID2, at: 2000 } }), ref), false);
  assert.equal(C.matches(pendingDraft({ id: PID2 }), ref), false); // the id alone
  assert.equal(C.matches(pendingDraft({ pending: undefined }), ref), false); // settled elsewhere
  assert.equal(C.matches(null, ref), false); // discarded, or sent
});

test('afterAnswer: sent deletes; maybe, changed, sent-no-copy keep the id; not-sent frees the draft under the id it names', () => {
  const c = { now: 9000, prev: null };
  assert.equal(C.afterAnswer(pendingDraft(), { state: 'sent' }, c).draft, null);
  for (const s of ['sent-no-copy', 'maybe', 'changed']) {
    const r = C.afterAnswer(pendingDraft(), { state: s }, c);
    assert.equal(r.draft.pending, undefined);
    assert.equal(r.draft.id, PID);
    assert.equal(r.draft.sent, true);
    assert.equal(r.draft.idAt, 1000);
    assert.equal(r.draft.told, s);
    assert.equal(r.words, C.TOLD[s]);
  }
  let r = C.afterAnswer(pendingDraft(), { state: 'not-sent', id: '', error: '' }, c);
  assert.deepEqual([r.draft.id, r.draft.sent, r.draft.idAt, r.draft.told, r.draft.pending, r.words], [PID, false, 9000, 'not-sent', undefined, C.TOLD['not-sent']]);
  r = C.afterAnswer(pendingDraft(), { state: 'not-sent', id: PID2, error: 'busy' }, c);
  assert.deepEqual([r.draft.id, r.words], [PID2, 'busy']);
  // The card's own send refused: nothing reserved, the draft as it was.
  r = C.afterAnswer(pendingDraft(), { state: 'refused', error: 'Not sent: no recipient.' }, { ...c, prev: { sent: false, idAt: 500 } });
  assert.deepEqual([r.draft.sent, r.draft.idAt, r.draft.pending, r.draft.told, r.words], [false, 500, undefined, undefined, 'Not sent: no recipient.']);
  r = C.afterAnswer(pendingDraft(), { state: 'duplicate', error: '' }, { ...c, prev: { sent: true, idAt: 700 } });
  assert.deepEqual([r.draft.sent, r.draft.idAt, r.words], [true, 700, 'Not sent.']);
  // The stored draft is never changed in place.
  const d = pendingDraft();
  C.afterAnswer(d, { state: 'not-sent', id: PID2 }, c);
  assert.deepEqual([d.pending, d.id], [{ id: PID, at: 2000 }, PID]);
});

test('parseKey and draftURL: a reply\'s card or a new message\'s, its parts escaped, no dot segment', () => {
  assert.deepEqual(C.parseKey('pneu:draft:compose:personal'), { kind: 'compose', account: 'personal', msgid: '' });
  assert.deepEqual(C.parseKey('pneu:draft:reply:personal:m@x:y'), { kind: 'reply', account: 'personal', msgid: 'm@x:y' });
  assert.deepEqual(C.parseKey('pneu:draft:forward:personal:m@x:y'), { kind: 'forward', account: 'personal', msgid: 'm@x:y' });
  assert.equal(C.draftURL('pneu:draft:forward:personal:a/b?c@x'), '/forward/personal/a%2Fb%3Fc%40x');
  assert.equal(C.draftURL('pneu:draft:forward:personal:..'), '');
  assert.equal(C.parseKey('pneu:draft:other'), null);
  assert.equal(C.parseKey('pneu:sending'), null);
  assert.equal(C.draftURL('pneu:draft:compose:personal'), '/compose?account=personal');
  assert.equal(C.draftURL('pneu:draft:reply:personal:a/b?c@x'), '/reply/personal/a%2Fb%3Fc%40x');
  assert.equal(C.draftURL('x'), '');
  for (const k of ['pneu:draft:reply:..:..', 'pneu:draft:reply:personal:..', 'pneu:draft:reply:.:m@x', 'pneu:draft:compose:..']) assert.equal(C.draftURL(k), '', k);
  assert.equal(C.draftURL('pneu:draft:reply:personal:...'), '/reply/personal/...');
});

test('cardFields: what /send and /send/settle both get, pending\'s id, the reply\'s headers, the key without its prefix', () => {
  const d = pendingDraft({ account: 'work', body: 'see\n[image: a.png]', files: [{ id: 'f'.repeat(64), name: 'a.png', size: 3, type: 'image/png', inline: true }], reply: { inReplyTo: '<m@x>', references: '<m@x>' } });
  const f = Object.fromEntries(C.cardFields('pneu:draft:reply:personal:m@x', d));
  assert.equal(f.account, 'personal'); // a reply's account is its key's
  assert.equal(f.message_id, PID);
  assert.equal(f.in_reply_to, '<m@x>');
  assert.equal(f.draft_key, 'reply:personal:m@x');
  assert.equal(JSON.parse(f.files).length, 1);
  const g = Object.fromEntries(C.cardFields('pneu:draft:compose:personal', pendingDraft({ account: 'work', pending: undefined })));
  assert.equal(g.account, 'work');
  assert.equal(g.in_reply_to, '');
  assert.equal(g.message_id, PID);
  assert.deepEqual(C.cardFields('pneu:draft:compose:personal', pendingDraft()).map((x) => x[0]),
    ['account', 'to', 'cc', 'bcc', 'subject', 'body', 'files', 'in_reply_to', 'references', 'message_id', 'outbox', 'draft_key']);
  // outbox is the draft's box, whatever id it goes under; else its id's.
  const box = 'cd'.repeat(16);
  assert.equal(Object.fromEntries(C.cardFields('pneu:draft:compose:personal', pendingDraft({ id: PID2, pending: { id: PID2, at: 3 }, box }))).outbox, box);
  assert.equal(Object.fromEntries(C.cardFields('pneu:draft:compose:personal', pendingDraft())).outbox, 'a'.repeat(32));
  assert.deepEqual([C.boxOf(PID2), C.boxOf('<x@y>'), C.boxOf(undefined)], ['b'.repeat(32), '', '']);
});

test('formSize: the form as the server reads it, URL-encoded; MAX_FORM is compose.go\'s maxSendBody', () => {
  assert.equal(C.formSize([['a', 'b c'], ['é', '&']]), 'a=b+c&%C3%A9=%26'.length);
  const go = require('node:fs').readFileSync(require('node:path').join(__dirname, '../internal/web/compose.go'), 'utf8');
  assert.match(go, /\n\tmaxSendBody += 4 << 20\n/);
  assert.equal(C.MAX_FORM, 4 << 20);
});

test('pendingKeys: every stored draft with a send to settle, and nothing else', () => {
  const l = mem({
    'pneu:draft:compose:personal': JSON.stringify(pendingDraft()),
    'pneu:draft:compose:work': JSON.stringify(pendingDraft({ pending: undefined })),
    'pneu:draft:reply:work:m': 'not json',
    'pneu:view': '/later',
  });
  assert.deepEqual(C.pendingKeys(l), ['pneu:draft:compose:personal']);
});

test('cardBack: the page whose tap opened this card, within the handoff\'s time', () => {
  const now = 100000, rec = (o) => JSON.stringify(Object.assign({ at: now - 50, card: '/compose?account=personal', back: '/later' }, o));
  assert.equal(C.cardBack(rec(), '/compose?account=personal', now), '/later');
  assert.equal(C.cardBack(rec({ back: '/t/personal/1f' }), '/compose?account=personal', now), '/t/personal/1f');
  for (const [r, here] of [[rec(), '/compose?account=work'], [rec({ at: now - 30000 }), '/compose?account=personal'], [rec({ at: now + 5 }), '/compose?account=personal'],
    [rec({ back: 'https://evil.example/' }), '/compose?account=personal'], [rec({ back: '//evil.example/later' }), '/compose?account=personal'], ['x', '/compose']]) {
    assert.equal(C.cardBack(r, here, now), null, r + ' ' + here);
  }
});

test('splitAddress: the name over the address, quotes undone', () => {
  assert.deepEqual(C.splitAddress('"Hale, Robin" <r@x>'), { name: 'Hale, Robin', addr: 'r@x' });
  assert.deepEqual(C.splitAddress('Robin Hale <r@x>'), { name: 'Robin Hale', addr: 'r@x' });
  assert.deepEqual(C.splitAddress('r@x'), { name: 'r@x', addr: '' });
  assert.deepEqual(C.splitAddress('<r@x>'), { name: 'r@x', addr: '' });
});

test('the timings, each the design\'s own number', () => {
  assert.equal(C.SETTLE_MS, 20000);
  assert.equal(C.AGAIN_MS, 2000);
  assert.equal(C.AGAIN_MAX, 150);
});

test('the words: a list\'s toast for each answer, and the desk\'s on the card', () => {
  assert.deepEqual(C.TOAST, { sent: 'Sent', 'sent-no-copy': 'Sent, but no local copy', maybe: 'May have been sent', changed: 'Not sent again', 'not-sent': 'Not sent' });
  assert.deepEqual(Object.keys(C.TOLD).sort(), ['changed', 'maybe', 'not-sent', 'sent-no-copy']);
  // The desk's own words (compose.go), as the card says them.
  const go = require('node:fs').readFileSync(require('node:path').join(__dirname, '../internal/web/compose.go'), 'utf8').replace(/'/g, '’');
  for (const s of ['sent-no-copy', 'maybe', 'changed']) assert.ok(go.includes('"' + C.TOLD[s] + '"'), s);
  assert.equal(C.CHECKING, 'Checking whether this was sent…');
});

test('the source: /send is posted in one place, the card\'s Send, and /send/settle in one, the Settler\'s adapter', () => {
  const src = require('node:fs').readFileSync(require.resolve('./static/compose.js'), 'utf8');
  // Every way a script could spell the path: any quote, a template, or
  // put together.
  assert.deepEqual(src.match(/['"`]\/send\b[^'"`]*['"`]/g), ["'/send/settle'", "'/send'"]);
  assert.doesNotMatch(src, /\/send\/?\$\{/);
  assert.match(src.match(/function phoneSend\(\) \{[^]*?\n    \}\n/)[0], /draftLock\(sendLocked\)/);
  assert.match(src.match(/function sendLocked\(\) \{[^]*?\n    \}\n/)[0], /postForm\('\/send', cardFields\(key, v\), 0\)/);
  assert.equal(src.match(/sendLocked\b/g).length, 2); // phoneSend's lock, and itself
  assert.match(src.match(/function theSettler\(\) \{[^]*?\n  \}\n/)[0], /postForm\('\/send\/settle', fields, SETTLE_MS\)/);
  assert.doesNotMatch(src.match(/function Settler\(io\) \{[^]*?\n  var C = \{/)[0], /\/send/);
});

// A Settler on a fake phone: posts answered from a script, a clock, timers
// run by hand, writes compare-and-write as the page's are.
function rig(store, answers, o) {
  o = o || {};
  const posts = [], timers = [], told = [];
  let now = o.now || 5000, held = false;
  // The drafts lock, a task later as a browser's: a write or deletion
  // outside it is refused, and counted.
  const R = { unlocked: 0 };
  const io = {
    keys: () => C.pendingKeys(store),
    read: (k) => C.parseDraft(store.getItem(k)),
    lock: (f) => { Promise.resolve().then(() => { held = true; try { f(); } finally { held = false; } }); },
    write: (k, d, base) => { if (!held) { R.unlocked++; return null; } if (o.noWrite) return null; const r = C.putDraft(store, k, base, d); return r.ok ? r.draft : null; },
    remove: (k, base) => { if (!held) { R.unlocked++; return false; } return C.removeDraft(store, k, base).ok; },
    post: (fields) => { posts.push(Object.fromEntries(fields)); const a = answers.shift(); return a instanceof Error ? Promise.reject(a) : Promise.resolve(typeof a === 'function' ? a() : a); },
    later: (f, ms) => timers.push({ f, ms }),
    visible: () => !o.hidden,
    now: () => now,
    busy: (k) => !!(o.busy && o.busy(k)),
    told: (k, a, res, d) => told.push({ k, state: a.state, res, d }),
  };
  return Object.assign(R, { S: new C.Settler(io), posts, timers, told, io, tick(ms) { now += ms; } });
}
const flush = () => new Promise((r) => setImmediate(r));
const KEY = 'pneu:draft:compose:personal';
const SENDING = { status: 200, text: '{"state":"sending"}' };

test('Settler: a terminal answer clears pending and is told once; a not-sent gives the id it names', async () => {
  const l = mem({ [KEY]: JSON.stringify(pendingDraft()) });
  const r = rig(l, [{ status: 200, text: '{"state":"not-sent","id":"' + PID2 + '"}' }]);
  r.S.run();
  await flush();
  assert.equal(r.posts.length, 1);
  assert.equal(r.posts[0].message_id, PID);
  const d = C.parseDraft(l.getItem(KEY));
  assert.deepEqual([d.pending, d.id, d.sent, d.told, d.rev], [undefined, PID2, false, 'not-sent', 1]);
  assert.deepEqual(r.told.map((x) => x.state), ['not-sent']);
  assert.equal(C.stamp(r.told[0].res.draft), C.stamp(d)); // the draft as stored, for the card's version
  r.S.run();
  await flush();
  assert.equal(r.posts.length, 1); // nothing pending: nothing asked
});

test('Settler: sent deletes the draft', async () => {
  const l = mem({ [KEY]: JSON.stringify(pendingDraft()) });
  const r = rig(l, [{ status: 200, text: '{"state":"sent","dest":"/t/personal/1f"}' }]);
  r.S.run();
  await flush();
  assert.equal(l.getItem(KEY), null);
  assert.equal(r.told[0].state, 'sent');
});

test('Settler: one settle at a time per draft, none while the card\'s own send is out', async () => {
  const l = mem({ [KEY]: JSON.stringify(pendingDraft()) });
  let release;
  const r = rig(l, [() => new Promise((res) => { release = res; })]);
  r.S.run();
  r.S.run();
  r.S.one(KEY);
  assert.equal(r.posts.length, 1);
  release(SENDING);
  await flush();
  const b = rig(l, [], { busy: () => true });
  b.S.run();
  assert.equal(b.posts.length, 0);
});

test('Settler: sending is asked again 2 s later while the page shows, 150 posts at most with hellos between, then maybe once with nothing cleared, and afresh after a return', async () => {
  const l = mem({ [KEY]: JSON.stringify(pendingDraft()) });
  const answers = [];
  for (let i = 0; i < 400; i++) answers.push(SENDING);
  const r = rig(l, answers);
  r.S.run();
  for (let i = 0; i < 300; i++) {
    await flush();
    // A hello while the ask again waits starts nothing.
    const before = r.posts.length;
    r.S.run();
    r.S.run();
    assert.equal(r.posts.length, before);
    const t = r.timers.shift();
    if (!t) break;
    assert.equal(t.ms, 2000);
    assert.equal(r.timers.length, 0);
    t.f();
  }
  await flush();
  assert.equal(r.posts.length, 150);
  assert.deepEqual(r.told.map((x) => [x.state, x.res]), [['maybe', null]]);
  assert.deepEqual(C.parseDraft(l.getItem(KEY)).pending, { id: PID, at: 2000 }); // still pending
  // More hellos: nothing posted, nothing told again.
  for (let i = 0; i < 5; i++) { r.S.run(); await flush(); }
  assert.deepEqual([r.posts.length, r.told.length, r.timers.length], [150, 1, 0]);
  // A return: asked afresh at the next hello.
  r.S.returned();
  r.S.run();
  await flush();
  assert.equal(r.posts.length, 151);
  // A new pending.at counts afresh too.
  l.setItem(KEY, JSON.stringify(pendingDraft({ pending: { id: PID, at: 2500 } })));
  const more = rig(l, [SENDING]);
  more.S.tries = r.S.tries;
  more.S.run();
  await flush();
  assert.deepEqual([more.posts.length, more.timers.length], [1, 1]);
});

test('Settler: the 150th sending is maybe at once, with no ask again scheduled', async () => {
  const l = mem({ [KEY]: JSON.stringify(pendingDraft()) });
  const r = rig(l, [SENDING]);
  r.S.tries[KEY] = { id: PID, at: 2000, n: 149, told: false };
  r.S.run();
  await flush();
  assert.deepEqual([r.posts.length, r.told.map((x) => x.state), r.timers.length], [1, ['maybe'], 0]);
});

test('Settler: the cap\'s maybe is told only while the stored draft is the one asked about', async () => {
  const l = mem({ [KEY]: JSON.stringify(pendingDraft()) });
  const r = rig(l, [() => new Promise(() => {})]);
  r.S.tries[KEY] = { id: PID, at: 2000, n: 149, told: false };
  let release;
  r.io.post = (fields) => { r.posts.push(fields); return new Promise((res) => { release = res; }); };
  r.S.run();
  // Discarded while the last ask was out.
  l.removeItem(KEY);
  release(SENDING);
  await flush();
  assert.deepEqual([r.posts.length, r.told.length], [1, 0]);
  // Settled elsewhere with a new id: nothing said about the old one.
  l.setItem(KEY, JSON.stringify(pendingDraft({ id: PID2, pending: { id: PID2, at: 3000 } })));
  r.S.tries[KEY] = { id: PID, at: 2000, n: 150, told: false };
  r.S.one(KEY);
  assert.equal(r.told.length, 0);
});

test('Settler: a hidden page asks sending again only on its next run', async () => {
  const l = mem({ [KEY]: JSON.stringify(pendingDraft()) });
  const r = rig(l, [SENDING, SENDING], { hidden: true });
  r.S.run();
  await flush();
  assert.equal(r.timers.length, 0);
  r.S.run();
  await flush();
  assert.equal(r.posts.length, 2);
  // A timer that finds the page hidden asks nothing, and frees the next run.
  const v = rig(l, [SENDING, SENDING]);
  v.S.run();
  await flush();
  let hidden = true;
  v.io.visible = () => !hidden;
  v.timers.shift().f();
  assert.equal(v.posts.length, 1);
  hidden = false;
  v.S.run();
  assert.equal(v.posts.length, 2);
});

test('Settler: a transport error, a timeout, a 503 with no state, refused, closed, and a page not pneu\'s change nothing', async () => {
  for (const a of [new Error('network'), new Error('AbortError'), { status: 503, text: '' }, { status: 503, text: '{"state":"refused","error":"log"}' }, { status: 400, text: '{"state":"refused","error":"Bad Message-ID."}' },
    { status: 200, text: '{"state":"closed"}' }, { status: 200, text: '<!doctype html>' }, { status: 403, text: 'Forbidden' }]) {
    const json = JSON.stringify(pendingDraft());
    const l = mem({ [KEY]: json });
    const r = rig(l, [a]);
    r.S.run();
    await flush();
    assert.equal(l.getItem(KEY), json, JSON.stringify(a));
    assert.equal(r.told.length, 0);
    assert.equal(r.timers.length, 0);
    assert.equal(r.S.out[KEY], null); // the next run may ask
  }
});

test('Settler: an answer is taken only while the stored draft is the version it asked about', async () => {
  for (const [name, change] of [
    ['discarded', (l) => l.removeItem(KEY)],
    ['sent again', (l) => l.setItem(KEY, JSON.stringify(pendingDraft({ pending: { id: PID, at: 3000 } })))],
    ['settled by another page', (l) => l.setItem(KEY, JSON.stringify(pendingDraft({ pending: undefined, told: 'maybe' })))],
    ['the id alone', (l) => l.setItem(KEY, JSON.stringify(pendingDraft({ id: PID2 })))],
    ['written again by another page', (l) => l.setItem(KEY, JSON.stringify(pendingDraft({ rev: 9 })))],
  ]) {
    const l = mem({ [KEY]: JSON.stringify(pendingDraft()) });
    let release;
    const r = rig(l, [() => new Promise((res) => { release = res; })]);
    r.S.run();
    change(l);
    const before = l.getItem(KEY);
    release({ status: 200, text: '{"state":"not-sent","id":"' + PID2 + '"}' });
    await flush();
    assert.equal(l.getItem(KEY), before, name);
    assert.equal(r.told.length, 0, name);
  }
});

test('Settler: a draft past sentBlock is maybe without asking; a write the browser doesn\'t keep tells nothing', async () => {
  const old = pendingDraft({ idAt: 1, pending: { id: PID, at: 2 } });
  const l = mem({ [KEY]: JSON.stringify(old) });
  const r = rig(l, [], { now: 1 + 40 * 86400000 });
  r.S.run();
  await flush();
  assert.equal(r.posts.length, 0);
  assert.equal(C.parseDraft(l.getItem(KEY)).told, 'maybe');
  assert.equal(C.parseDraft(l.getItem(KEY)).pending, undefined);
  const k = mem({ [KEY]: JSON.stringify(pendingDraft()) });
  const n = rig(k, [{ status: 200, text: '{"state":"changed"}' }], { noWrite: true });
  n.S.run();
  await flush();
  assert.equal(n.told.length, 0);
  assert.deepEqual(C.parseDraft(k.getItem(KEY)).pending, { id: PID, at: 2000 });
});

test('Settler: a count is one attempt\'s, its id and its pending.at each alone; a return counts every draft afresh', async () => {
  for (const t of [{ id: PID2, at: 2000 }, { id: PID, at: 1999 }]) {
    const l = mem({ [KEY]: JSON.stringify(pendingDraft()) });
    const r = rig(l, [SENDING]);
    r.S.tries[KEY] = Object.assign({ n: C.AGAIN_MAX, told: true }, t);
    r.S.run();
    await flush();
    assert.equal(r.posts.length, 1, JSON.stringify(t)); // another attempt's count isn't this one's
  }
  // Short of the cap too: a return starts the count from nothing.
  const l = mem({ [KEY]: JSON.stringify(pendingDraft()) });
  const r = rig(l, [SENDING]);
  r.S.tries[KEY] = { id: PID, at: 2000, n: 100, told: false };
  r.S.returned();
  r.S.run();
  await flush();
  assert.deepEqual([r.posts.length, r.S.tries[KEY].n], [1, 1]);
});

test('Settler: an answer for an attempt the draft has left asks about the one it is on, at once', async () => {
  for (const a of [SENDING, { status: 200, text: '{"state":"not-sent","id":"' + PID2 + '"}' }, { status: 400, text: '{"state":"refused"}' }, new Error('network')]) {
    const l = mem({ [KEY]: JSON.stringify(pendingDraft()) });
    let release;
    const r = rig(l, [() => new Promise((res, rej) => { release = () => (a instanceof Error ? rej(a) : res(a)); }), { status: 200, text: '{"state":"maybe"}' }]);
    r.S.run();
    // Sent again while that settle was out: one at a time still.
    l.setItem(KEY, JSON.stringify(pendingDraft({ pending: { id: PID, at: 3000 }, rev: 2 })));
    r.S.run();
    assert.equal(r.posts.length, 1);
    release();
    await flush();
    await flush();
    assert.equal(r.posts.length, 2, JSON.stringify(a.text || a.message));
    assert.deepEqual([C.parseDraft(l.getItem(KEY)).told, r.told.map((x) => x.state)], ['maybe', ['maybe']]);
  }
  // The same attempt's answer that changes nothing asks nothing more.
  const l = mem({ [KEY]: JSON.stringify(pendingDraft()) });
  const r = rig(l, [new Error('network')]);
  r.S.run();
  await flush();
  assert.equal(r.posts.length, 1);
});

test('Settler: an answer is written only under the drafts lock', async () => {
  for (const text of ['{"state":"maybe"}', '{"state":"sent","dest":"/t/personal/1f"}']) {
    const l = mem({ [KEY]: JSON.stringify(pendingDraft()) });
    const r = rig(l, [{ status: 200, text }]);
    r.S.run();
    await flush();
    assert.deepEqual([r.unlocked, r.told.length], [0, 1], text);
  }
});

test('Settler: an ask again is its attempt\'s: one the draft has left asks nothing when it fires, and holds back no ask about the attempt it is on', async () => {
  const l = mem({ [KEY]: JSON.stringify(pendingDraft()) });
  const r = rig(l, [SENDING, SENDING, SENDING]);
  r.S.run();
  await flush();
  assert.equal(r.timers.length, 1);
  // Sent again since: a hello asks about the new attempt at once.
  l.setItem(KEY, JSON.stringify(pendingDraft({ id: PID2, pending: { id: PID2, at: 3000 } })));
  r.S.run();
  await flush();
  assert.deepEqual(r.posts.map((p) => p.message_id), [PID, PID2]);
  // The first attempt's timer, firing, asks nothing; the new one's does.
  r.timers.shift().f();
  await flush();
  assert.deepEqual([r.posts.length, r.timers.length], [2, 1]);
  r.timers.shift().f();
  await flush();
  assert.deepEqual(r.posts.map((p) => p.message_id), [PID, PID2, PID2]);
  // A timer that fires on another attempt with none waiting asks nothing either.
  const o = rig(mem({ [KEY]: JSON.stringify(pendingDraft()) }), [SENDING]);
  o.S.run();
  await flush();
  o.io.read = () => C.parseDraft(JSON.stringify(pendingDraft({ id: PID2, pending: { id: PID2, at: 3000 } })));
  o.timers.shift().f();
  await flush();
  assert.equal(o.posts.length, 1);
});

test('namesOf: the recipients as one line says them', () => {
  const C = require('./static/compose.js');
  assert.equal(C.namesOf('Kai <kai@larchlodge.example>, "Pryce, Owen" <owen@northwind.example>, sam@ortega.example, '), 'Kai, Pryce, Owen, sam@ortega.example');
  assert.equal(C.namesOf(''), '');
});
