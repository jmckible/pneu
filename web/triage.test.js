// node --test web/triage.test.js — the pure parts of triage (web/static/triage.js).
// Lives outside web/static so the embed doesn't serve it.
'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const T = require('./static/triage.js');

// Go's url.QueryEscape, as data-msgids and /tag responses carry ids.
const qesc = (s) => encodeURIComponent(s)
  .replace(/[!'()*~]/g, (c) => '%' + c.charCodeAt(0).toString(16).toUpperCase())
  .replace(/%20/g, '+');

test('body: form fields as tag.go reads them', () => {
  const ids = qesc('northwind/app/pull/4821@codehost.example') + ' ' + qesc('a+b@x.example');
  const f = new URLSearchParams(T.body('archive', { account: 'work', ids }));
  assert.equal(f.get('action'), 'archive');
  assert.equal(f.get('account'), 'work');
  // The form layer hands the server the escaped tokens unchanged; PathUnescape then decodes them.
  assert.equal(f.get('ids'), ids);
  assert.deepEqual(f.get('ids').split(' ').map(decodeURIComponent),
    ['northwind/app/pull/4821@codehost.example', 'a+b@x.example']);
});

test('body: ids as array or messy string, never a thread', () => {
  const f = new URLSearchParams(T.body('read', { account: 'p', ids: '  a%40x  b%40x ' }));
  assert.equal(f.get('ids'), 'a%40x b%40x');
  assert.equal(new URLSearchParams(T.body('star', { account: 'p', ids: ['a', 'b'] })).get('ids'), 'a b');
  // A thread in the opts never reaches the form: the server would take
  // the thread as it is now, not as the page rendered it.
  assert.equal(T.body('archive', { account: 'p', ids: 'a', thread: 'ab' }), 'action=archive&account=p&ids=a');
  assert.equal(T.body('archive', { account: 'p', thread: 'ab' }), 'action=archive&account=p');
});

test('body: undo carries only action and id', () => {
  assert.equal(T.body('undo', { id: 'deadbeef', account: 'p', ids: 'x' }), 'action=undo&id=deadbeef');
  assert.equal(T.body('undo', {}), 'action=undo');
});

test('decodeId equates QueryEscape and PathEscape forms', () => {
  const id = 'northwind/app/pull/4821@codehost.example';
  assert.equal(T.decodeId(qesc(id)), id);
  assert.equal(T.decodeId('northwind%2Fapp%2Fpull%2F4821@codehost.example'), id); // url.PathEscape
  assert.equal(T.decodeId(qesc('a+b@x')), 'a+b@x');
  assert.equal(T.decodeId('%zz'), '%zz');
});

test('splitIds', () => {
  assert.deepEqual(T.splitIds(' a  b '), ['a', 'b']);
  assert.deepEqual(T.splitIds(''), []);
  assert.deepEqual(T.splitIds(undefined), []);
});

test('nextIndex', () => {
  assert.equal(T.nextIndex(0, 3), 0);
  assert.equal(T.nextIndex(2, 3), 2);
  assert.equal(T.nextIndex(3, 3), 2); // removed the last: previous row
  assert.equal(T.nextIndex(0, 0), -1);
});

test('undo stack push/pop with cap', () => {
  let st = [];
  for (let i = 0; i < 25; i++) st = T.push(st, { id: i.toString(16).padStart(4, '0'), action: 'archive' });
  assert.equal(st.length, T.UNDO_CAP);
  assert.equal(st[0].id, '0005');
  const before = st.slice();
  const p = T.pop(st);
  assert.equal(p.entry.id, '0018');
  assert.equal(p.stack.length, 19);
  assert.deepEqual(st, before, 'pop is pure');
  assert.deepEqual(T.pop([]), { entry: null, stack: [] });
  assert.equal(T.push(null, { id: 'a', action: 'x' }).length, 1);
});

test('take: the entry a toast names, never another', () => {
  const st = [{ id: 'a1', action: 'archive' }, { id: 'b2', action: 'archive' }, { id: 'c3', action: 'star' }];
  const p = T.take(st, 'a1');
  assert.equal(p.entry.id, 'a1');
  assert.deepEqual(p.stack.map((e) => e.id), ['b2', 'c3'], 'the rest, in order');
  assert.equal(st.length, 3, 'take is pure');
  const gone = T.take(p.stack, 'a1');
  assert.equal(gone.entry, null, 'already taken: nothing, not the newest');
  assert.deepEqual(gone.stack.map((e) => e.id), ['b2', 'c3']);
  assert.equal(T.take(null, 'a1').entry, null);
  assert.equal(T.take(st, 'b2').stack.length, 2);
});

test('parse drops junk', () => {
  assert.deepEqual(T.parse(null), []);
  assert.deepEqual(T.parse('{'), []);
  assert.deepEqual(T.parse('{"id":"a"}'), []);
  assert.deepEqual(T.parse('[{"id":"ab12","action":"trash"},{"id":"<x>","action":"trash"},null]'),
    [{ id: 'ab12', action: 'trash' }]);
});

test('removes: which views lose the row', () => {
  assert.equal(T.removes('archive', 'inbox'), true);
  assert.equal(T.removes('archive', 'starred'), false); // still flagged
  assert.equal(T.removes('archive', 'search'), false);
  for (const v of ['inbox', 'starred', 'search', 'spam', 'all']) assert.equal(T.removes('trash', v), true); // exclude_tags=trash
  assert.equal(T.removes('trash', 'trash'), false);
  for (const v of ['inbox', 'starred', 'search', 'trash', 'all']) assert.equal(T.removes('spam', v), true); // exclude_tags=spam
  assert.equal(T.removes('spam', 'spam'), false);
  for (const v of ['spam', 'trash', 'all']) assert.equal(T.removes('archive', v), false); // -inbox: still matches
  assert.equal(T.removes('star', 'inbox'), false);
  // Later and Noise are the inbox cut by attention: they lose the row as it does.
  for (const v of ['later', 'noise']) {
    for (const a of ['archive', 'trash', 'spam']) assert.equal(T.removes(a, v), true, a + ' in ' + v);
    for (const a of ['star', 'unstar', 'unread', 'read']) assert.equal(T.removes(a, v), false, a + ' in ' + v);
  }
  for (const v of ['__proto__', 'constructor', 'toString', undefined]) assert.equal(T.removes('archive', v), false);
});

test('retryAfter', () => {
  assert.equal(T.retryAfter('2'), 2000);
  assert.equal(T.retryAfter(null), 2000);
  assert.equal(T.retryAfter('600'), 10000);
});

test('skip: a no-op in its own view; a move between Spam and Trash on the desk, refused on the phone', () => {
  for (const phone of [false, true]) {
    assert.equal(T.skip('trash', 'trash', phone), 'Already in trash');
    assert.equal(T.skip('spam', 'spam', phone), 'Already in spam');
    for (const v of ['inbox', 'starred', 'all', 'search', '', undefined]) {
      assert.equal(T.skip('trash', v, phone), '');
      assert.equal(T.skip('spam', v, phone), '');
    }
    for (const v of ['spam', 'trash']) assert.equal(T.skip('archive', v, phone), '');
  }
  assert.equal(T.skip('trash', 'spam', false), '');
  assert.equal(T.skip('spam', 'trash', false), '');
  assert.ok(T.skip('trash', 'spam', true));
  assert.ok(T.skip('spam', 'trash', true));
});

test('sameIds: the same messages, in any order or form', () => {
  assert.ok(T.sameIds('a%40x b%40x', ['b%40x', 'a%40x']));
  assert.ok(T.sameIds('a%40x', 'a@x'));
  assert.ok(!T.sameIds('a%40x b%40x', 'a%40x'));
  assert.ok(!T.sameIds('a%40x', 'a%40x c%40x'));
  assert.ok(!T.sameIds('a%40x', 'b%40x'));
  assert.ok(T.sameIds('', []));
  // An id can be any name, an inherited one included.
  assert.ok(!T.sameIds('a%40example.org', 'a%40example.org __proto__'));
  assert.ok(!T.sameIds('a%40example.org __proto__', 'a%40example.org'));
  assert.ok(!T.sameIds('constructor', 'toString'));
  assert.ok(T.sameIds('__proto__ constructor', ['constructor', '__proto__']));
});

test('uncertainLine and NOTHING_LEFT are plain sentences', () => {
  assert.equal(T.uncertainLine('Archive'), 'Archive may have partly applied; the list is refreshed.');
  assert.match(T.NOTHING_LEFT, /^Nothing left to undo there/);
});

test('pathKind: threads, index views, everything else', () => {
  assert.equal(T.pathKind('/t/personal/0000000000000abc'), 'thread');
  assert.equal(T.pathKind('/t/work%20mail/ab'), 'thread');
  for (const p of ['/', '/starred', '/sent', '/spam', '/trash', '/all', '/later', '/noise?page=2', '/search?q=from%3Ax', '/?page=2']) assert.equal(T.pathKind(p), 'list', p);
  for (const p of ['/compose', '/reply/p/x', '/t/p', '/t/p/x/y', '', undefined, '/starred/x']) assert.equal(T.pathKind(p), null, String(p));
});

test('listURL: only a same-origin index view, else the inbox', () => {
  assert.equal(T.listURL('/starred'), '/starred');
  assert.equal(T.listURL('/search?q=a%20b'), '/search?q=a%20b');
  assert.equal(T.listURL('/?page=3'), '/?page=3');
  for (const v of [null, undefined, '', 'starred', '//evil.example/', '/\\evil.example', '/t/p/ab', '/compose', 42]) {
    assert.equal(T.listURL(v), '/', String(v));
  }
});

test('listURL: nothing a URL parser reads as another origin', () => {
  // Each resolves elsewhere, or isn't a list, once a parser has dropped
  // a tab or newline, read \ as /, or taken a scheme.
  for (const v of ['/\\evil.example', '//evil.example', '/\t/evil.example', '/\n/evil.example', '/\r/evil', '/%09/evil', 'javascript:alert(1)',
    'https://evil.example/', '/later\u0000', '/later\u007f', ' /later', '/later/../t/p/x', '/./later/..//evil', '/\\evil.example?q=x',
    '/search\\?q=x', '/\t/later?q=x', '/search\u0000?q=a']) {
    assert.equal(T.listURL(v), '/', JSON.stringify(v));
  }
  assert.equal(T.listURL('/search?q=from%3Akai%20b&page=2'), '/search?q=from%3Akai%20b&page=2');
  assert.equal(T.listURL('/later'), '/later');
});

test('fromURL: a list listURL passes as it came, or exactly the local inbox; listURL doesn\'t take that', () => {
  for (const v of ['/', '/later', '/?page=3', '/search?q=a%20b', '/phone/app/']) assert.equal(T.fromURL(v), v);
  for (const v of [null, undefined, 1, '', '/t/a/1f', '/compose', '//evil.example', '/\\evil.example/later', '/\t/x', 'https://evil.example/', 'later',
    '/phone/app', '/phone/app/x', '/phone/app/?x=1', '/phone/app/#x', '//phone/app/', '/phone/app/../../later', '/phone/', '/%70hone/app/', ['/phone/app/']]) {
    assert.equal(T.fromURL(v), null, JSON.stringify(v));
  }
  assert.equal(T.listURL('/phone/app/'), '/');
  assert.equal(T.paneView({ view: '/phone/app/' }, '/phone/app/'), '/');
});

test('listURL: a search keeps its own text, whatever it is', () => {
  // The query is the search's: a pasted URL keeps a literal backslash in
  // location.search, and a search may be for anything.
  for (const v of ['/search?q=a\\b', '/search?q=a%5Cb', '/search?q=a%09b', '/search?q=a%0Ab', '/search?q=caf\u00e9%20%E2%9C%93',
    '/search?q=account%3Awork%20invoice', '/search?q=invoice&account=work', '/search?q=to%3Ame&page=2', '/search?q=\\\\server\\share', '/later?page=3#x\\y']) {
    assert.equal(T.listURL(v), v, JSON.stringify(v));
  }
});

test('historyOp: opens push, the pane moving on by itself replaces', () => {
  assert.equal(T.historyOp('/', '/t/p/a', true), 'push'); // Enter from the list: Back returns to it
  assert.equal(T.historyOp('/t/p/a', '/t/p/b', true), 'push');
  assert.equal(T.historyOp('/t/p/a', '/t/p/b', false), 'replace'); // auto-advance after e
  assert.equal(T.historyOp('/t/p/a', '/', false), 'replace'); // Esc or an emptied list
  assert.equal(T.historyOp('/t/p/a', '/t/p/a', true), 'none'); // l on the thread already open
  assert.equal(T.historyOp('/', '/', false), 'none');
  assert.equal(T.historyOp('/t/p/a', '', true), 'none');
});

test('savedCursor: a saved thread only with its account, else the slot', () => {
  const rows = [{ thread: 'a', account: 'p' }, { thread: 'b', account: 'p' }, { thread: 'b', account: 'w' }];
  // The same thread id in two accounts' databases: the saved account's row.
  assert.equal(T.restoreIndex(rows, T.savedCursor('b', 'w', '0')), 2);
  assert.equal(T.restoreIndex(rows, T.savedCursor('b', 'p', '2')), 1);
  // Saved without an account (an older tab's): the slot, never a guess.
  assert.deepEqual(T.savedCursor('b', null, '0'), { index: 0 });
  assert.equal(T.restoreIndex(rows, T.savedCursor('b', '', '0')), 0);
  // Paging cleared the thread and its account: the slot it set.
  assert.equal(T.restoreIndex(rows, T.savedCursor(null, null, '1000000')), 2);
  assert.deepEqual(T.savedCursor(null, null, null), { index: 0 });
  assert.deepEqual(T.savedCursor('a', 'p', 'x'), { thread: 'a', account: 'p', index: 0 });
});

test('restoreIndex: same thread if still listed, else same slot', () => {
  const rows = [{ thread: 'a', account: 'p' }, { thread: 'b', account: 'p' }, { thread: 'b', account: 'w' }];
  assert.equal(T.restoreIndex(rows, { thread: 'b', account: 'w', index: 0 }), 2);
  assert.equal(T.restoreIndex(rows, { thread: 'b', index: 2 }), 1); // no account: first match
  assert.equal(T.restoreIndex(rows, { thread: 'gone', account: 'p', index: 1 }), 1);
  assert.equal(T.restoreIndex(rows, { thread: 'gone', index: 9 }), 2); // past the end: last row
  assert.equal(T.restoreIndex(rows, { index: -1 }), 0);
  assert.equal(T.restoreIndex(rows, null), 0);
  assert.equal(T.restoreIndex([], { thread: 'a', index: 0 }), -1);
  assert.equal(T.SPLIT_CH, 140);
});

test('layout: the split folds the tube before giving up; one pane folds it under 100ch of list', () => {
  assert.deepEqual(T.layout(200), { split: true, stack: false, fold: false });
  assert.deepEqual(T.layout(158), { split: true, stack: false, fold: false }, '140 of panes beside the open tube');
  assert.deepEqual(T.layout(157.9), { split: true, stack: false, fold: true });
  assert.deepEqual(T.layout(147), { split: true, stack: false, fold: true }, '140 of panes beside the folded tube');
  assert.deepEqual(T.layout(146.9), { split: false, stack: false, fold: false });
  assert.deepEqual(T.layout(118), { split: false, stack: false, fold: false }, 'a 100ch list beside the open tube');
  assert.deepEqual(T.layout(117.9), { split: false, stack: false, fold: true });
  assert.deepEqual(T.layout(40), { split: false, stack: false, fold: true });
});

test('layout: a portrait window stacks the split from a list\'s width, else one pane folded', () => {
  assert.deepEqual(T.layout(200, true), { split: true, stack: true, fold: false });
  assert.deepEqual(T.layout(150, true), { split: true, stack: true, fold: false }, 'the folded split in landscape');
  assert.deepEqual(T.layout(118, true), { split: true, stack: true, fold: false }, 'a 100ch list beside the open tube');
  assert.deepEqual(T.layout(117.9, true), { split: false, stack: false, fold: true });
  assert.deepEqual(T.layout(200, false), { split: true, stack: false, fold: false });
});

test('paneView: the entry\'s own list first, then the tab\'s last list, vetted', () => {
  assert.equal(T.paneView({ view: '/starred' }, '/'), '/starred');
  assert.equal(T.paneView({ view: '/' }, '/trash'), '/'); // the entry says inbox: inbox
  assert.equal(T.paneView({}, '/trash'), '/trash');
  assert.equal(T.paneView(null, '/search?q=x'), '/search?q=x');
  assert.equal(T.paneView({ view: '//evil.example/' }, '/all'), '/all');
  assert.equal(T.paneView({ view: '/t/p/a' }, null), '/');
  assert.equal(T.paneView(undefined, undefined), '/');
});

test('refreshStale: any key, write, or write in flight since the request', () => {
  const sent = { lastKey: 100, lastTag: 50, inflight: 0 };
  assert.equal(T.refreshStale(sent, { lastKey: 100, lastTag: 50, inflight: 0 }), false);
  assert.equal(T.refreshStale(sent, { lastKey: 180, lastTag: 50, inflight: 0 }), true); // j during the fetch
  assert.equal(T.refreshStale(sent, { lastKey: 100, lastTag: 90, inflight: 0 }), true); // a write landed
  assert.equal(T.refreshStale(sent, { lastKey: 100, lastTag: 50, inflight: 1 }), true);
});

test('rgbHex: channels to #rrggbb, clamped', () => {
  assert.equal(T.rgbHex(45, 53, 59), '#2d353b');
  assert.equal(T.rgbHex(0, 15, 255), '#000fff');
  assert.equal(T.rgbHex(-4, 300, 7.6), '#00ff08');
  assert.match(T.rgbHex(1, 2, 3), /^#[0-9a-f]{6}$/);
});

test('cycle: Tab and Shift+Tab toggle between the two panes', () => {
  assert.equal(T.cycle('list', 1), 'thread');
  assert.equal(T.cycle('thread', 1), 'list');
  assert.equal(T.cycle('list', -1), 'thread');
  assert.equal(T.cycle('thread', -1), 'list');
  assert.equal(T.cycle(null, 1), 'list');
  assert.equal(T.cycle('compose', -1), 'list');
});

const me = '0123456789abcdef0123456789abcdef';
const other = 'fedcba9876543210fedcba9876543210';
const ev = (gen, from, threads) => ({ epoch: 'e1', gen, from, threads });
const kitchen = { account: 'personal', thread: '00000000000000a1' };

test('viewDecision: only this window\'s own applied write is skipped', () => {
  const applied = { [T.appliedKey('e1', 7)]: true };
  const w = { id: me, applied, pending: 0, open: kitchen };
  assert.deepEqual(T.viewDecision(ev(7, me, [kitchen]), w), { act: 'skip', thread: false });
  // Another window's write, a sync, a send from a form: reconcile, and the
  // open thread only when named (a sync names nothing: anything).
  assert.deepEqual(T.viewDecision(ev(8, other, [kitchen]), w), { act: 'reload', thread: true });
  assert.deepEqual(T.viewDecision(ev(8, other, [{ account: 'work', thread: kitchen.thread }]), w), { act: 'reload', thread: false });
  assert.deepEqual(T.viewDecision(ev(8, '', undefined), w), { act: 'reload', thread: true });
  assert.deepEqual(T.viewDecision(ev(8, '', []), { ...w, open: null }), { act: 'reload', thread: false });
  // Our own id on a write we never applied: in flight, held; settled (failed,
  // or its answer lost), reconciled. The same gen of another epoch is not ours.
  assert.deepEqual(T.viewDecision(ev(9, me, [kitchen]), { ...w, pending: 1 }), { act: 'hold', thread: false });
  assert.deepEqual(T.viewDecision(ev(9, me, [kitchen]), w), { act: 'reload', thread: true });
  assert.deepEqual(T.viewDecision({ ...ev(7, me, [kitchen]), epoch: 'e2' }, w), { act: 'reload', thread: true });
  // An empty from never matches, even a window with no id.
  assert.equal(T.viewDecision(ev(7, '', [kitchen]), { ...w, id: '' }).act, 'reload');
});

test('behind and advance: labels against what a pane must show', () => {
  const l = T.viewLabel('e1', '5');
  assert.deepEqual(l, { epoch: 'e1', gen: 5 });
  assert.equal(T.viewLabel('', '5'), null);
  assert.equal(T.viewLabel('e1', 'x'), null);
  assert.equal(T.behind(l, null), false);
  assert.equal(T.behind(l, { epoch: 'e1', gen: 5 }), false);
  assert.equal(T.behind(l, { epoch: 'e1', gen: 6 }), true);
  assert.equal(T.behind(l, { epoch: 'e2', gen: 0 }), true); // the server restarted
  assert.equal(T.behind(null, { epoch: 'e1', gen: 0 }), true);
  assert.deepEqual(T.advance(l, ev(6, me)), { epoch: 'e1', gen: 6 });
  assert.equal(T.advance(l, ev(7, me)), l); // missed 6: stays behind
  assert.equal(T.advance(l, { ...ev(6, me), epoch: 'e2' }), l);
});

test('predates: a thread refetched before this page\'s write on it succeeded is refused', () => {
  const wrote = { epoch: 'e1', gen: 3 }; // the correction's answer
  // Sent at 2 on another window's event, answered after the correction.
  assert.equal(T.predates({ epoch: 'e1', gen: 2 }, wrote), true);
  // Sent after it, or rendered once it had landed: taken.
  assert.equal(T.predates({ epoch: 'e1', gen: 3 }, wrote), false);
  assert.equal(T.predates({ epoch: 'e1', gen: 4 }, wrote), false);
  // No write on the thread yet, or a page without a label: taken.
  assert.equal(T.predates({ epoch: 'e1', gen: 2 }, null), false);
  assert.equal(T.predates(null, wrote), false);
  // The server restarted since the write: what it answers is what it holds.
  assert.equal(T.predates({ epoch: 'e2', gen: 1 }, wrote), false);
});

test('undoConflicts: another window writing the thread after the entry', () => {
  const stack = [
    { id: 'a1', action: 'archive', account: 'personal', thread: kitchen.thread, epoch: 'e1', gen: 4 },
    { id: 'b2', action: 'star', account: 'work', thread: 'b2', epoch: 'e1', gen: 5 },
  ];
  const got = T.undoConflicts(stack, ev(6, other, [kitchen]), me);
  assert.equal(got[0].conflict, true);
  assert.equal(got[1].conflict, undefined);
  assert.equal(stack[0].conflict, undefined); // pure
  // Our own write, an older write, a sync (no threads), another epoch: no conflict.
  assert.equal(T.undoConflicts(stack, ev(6, me, [kitchen]), me), stack);
  assert.equal(T.undoConflicts(stack, ev(3, other, [kitchen]), me)[0].conflict, undefined);
  assert.equal(T.undoConflicts(stack, ev(6, other, []), me), stack);
  assert.equal(T.undoConflicts(stack, { ...ev(6, other, [kitchen]), epoch: 'e2' }, me)[0].conflict, undefined);
  // An entry parse kept from storage survives the round trip with its mark.
  assert.equal(T.parse(JSON.stringify(got))[0].conflict, true);
});

test('threadPatch: unchanged messages keep their nodes', () => {
  const olds = [{ id: 'a', sig: '1' }, { id: 'b', sig: '2' }];
  assert.deepEqual(T.threadPatch(olds, olds), [{ old: 0, keep: true }, { old: 1, keep: true }]);
});

test('threadPatch: a changed message is replaced, a new one inserted, a gone one dropped', () => {
  const olds = [{ id: 'a', sig: '1' }, { id: 'b', sig: '2' }, { id: 'c', sig: '3' }];
  const news = [{ id: 'a', sig: '1' }, { id: 'n', sig: '9' }, { id: 'c', sig: '3x' }];
  assert.deepEqual(T.threadPatch(olds, news), [{ old: 0, keep: true }, { old: -1, keep: false }, { old: 2, keep: false }]);
});

test('threadPatch: kept messages out of order, or an id twice, refuse', () => {
  const olds = [{ id: 'a', sig: '1' }, { id: 'b', sig: '2' }];
  assert.equal(T.threadPatch(olds, [olds[1], olds[0]]), null);
  assert.equal(T.threadPatch(olds, [olds[0], olds[0]]), null);
  // Out of order but replaced anyway: nothing kept has to move.
  assert.deepEqual(T.threadPatch(olds, [{ id: 'b', sig: '2x' }, olds[0]]), [{ old: 1, keep: false }, { old: 0, keep: true }]);
});

test('threadPatch: ids are data, not prototype keys', () => {
  assert.deepEqual(T.threadPatch([], [{ id: 'constructor', sig: '1' }]), [{ old: -1, keep: false }]);
});

test('putBack: an undone row goes back only on the page it left', () => {
  const h = { el: {}, index: 3, url: '/later', render: 2 };
  assert.equal(T.putBack(h, { url: '/later', render: 2 }), true);
  assert.equal(T.putBack(h, { url: '/later', render: 5 }), true, 'a plain list keeps its patch across a refresh');
  assert.equal(T.putBack(h, { url: '/later?page=1', render: 2 }), false, 'the split paged on: refetch');
  assert.equal(T.putBack(h, { url: '/', render: 2 }), false);
  assert.equal(T.putBack({ el: {}, index: 3 }, { url: '/' }), false);
  assert.equal(T.putBack(null, { url: '/' }), false);
  assert.equal(T.putBack(h, null), false);
});

test('putBack: a sectioned Inbox only into the render it left, and never a second copy', () => {
  const h = { el: {}, index: 0, url: '/', render: 4 };
  assert.equal(T.putBack(h, { url: '/', render: 4, sectioned: true }), true);
  assert.equal(T.putBack(h, { url: '/', render: 5, sectioned: true }), false, 'fetched since: its header may be gone');
  assert.equal(T.putBack(h, { url: '/', render: 4, sectioned: true, listed: true }), false, 'a reply brought it back first');
  assert.equal(T.putBack(h, { url: '/', render: 4, listed: true }), false);
});

test('stationsMoved: a tube the hello disagrees with reloads, once per epoch', () => {
  assert.equal(T.stationsMoved({ epoch: 'e2', stations: false }, true, null), true, 'restarted with attention off');
  assert.equal(T.stationsMoved({ epoch: 'e2', stations: true }, false, 'e1'), true, 'restarted with attention on');
  assert.equal(T.stationsMoved({ epoch: 'e2', stations: false }, true, 'e2'), false, 'already reloaded for it');
  assert.equal(T.stationsMoved({ epoch: 'e2', stations: true }, true, null), false);
  assert.equal(T.stationsMoved({ epoch: 'e2', stations: false }, false, null), false);
  // A client daemon before the server's hello says nothing; anything but a boolean is nothing.
  for (const h of [{ epoch: 'e2' }, { epoch: 'e2', stations: 'false' }, { epoch: 'e2', stations: 0 }, { stations: false }, null]) {
    assert.equal(T.stationsMoved(h, true, null), false, JSON.stringify(h));
  }
});

test('undoOutcome: what a failed undo did to its entry', () => {
  assert.equal(T.undoOutcome(409, 'gone'), 'gone');
  assert.equal(T.undoOutcome(409, 'later'), 'later');
  assert.equal(T.undoOutcome(503, 'dropped'), 'dropped');
  // Without one: a 409 is gone, anything else blocked for now.
  assert.equal(T.undoOutcome(409, ''), 'gone');
  assert.equal(T.undoOutcome(503, undefined), 'later');
  assert.equal(T.undoOutcome(500, 'constructor'), 'later');
  assert.equal(T.undoOutcome(409, 'toString'), 'gone');
});

// A list row's and a thread page's dataset, as list.html and thread.html
// render them, with n messages in the thread (all matched).
function entries(n) {
  const ids = Array.from({ length: n }, (_, i) => 'm' + i + '%40example.com').join(' ');
  return {
    'list row': { account: 'personal', thread: '0000000000000abc', msgids: ids, threadIds: ids },
    'thread page': { account: 'personal', thread: '0000000000000abc', msgids: ids, unreadIds: ids },
  };
}
const ACTIONS = ['archive', 'trash', 'spam', 'star', 'unstar', 'unread', 'read'];
const KIND = { 'list row': 'row', 'thread page': 'thread' };

test('the phone: one request with the rendered ids, never a thread, from either entry point', () => {
  for (const [where, src] of Object.entries(entries(500))) {
    for (const action of ACTIONS) {
      const opts = T.phoneTag(T.writeArgs(action, src, KIND[where]));
      assert.ok(opts, `${where} ${action} at 500`);
      const p = new URLSearchParams(T.body(action, opts));
      assert.equal(p.get('thread'), null, `${where} ${action}`);
      assert.equal(p.get('account'), 'personal');
      assert.equal(p.get('ids').split(' ').length, 500, `${where} ${action}`);
    }
  }
});

test('the phone: past the cap it sends nothing, from either entry point', () => {
  for (const [where, src] of Object.entries(entries(501))) {
    for (const action of ACTIONS) {
      assert.equal(T.phoneTag(T.writeArgs(action, src, KIND[where])), null, `${where} ${action} at 501`);
    }
  }
  assert.match(T.TOO_MANY, /desk/);
  assert.equal(T.MAX_IDS, 500);
});

test('the desk: the rendered ids in one request up to its cap, never a thread', () => {
  assert.equal(T.DESK_MAX_IDS, 5000);
  for (const n of [500, 501, T.DESK_MAX_IDS]) {
    for (const [where, src] of Object.entries(entries(n))) {
      for (const action of ACTIONS) {
        const opts = T.deskTag(T.writeArgs(action, src, KIND[where]));
        assert.ok(opts, `${where} ${action} at ${n}`);
        const p = new URLSearchParams(T.body(action, opts));
        assert.deepEqual([...p.keys()], ['action', 'account', 'ids'], `${where} ${action} ${n}`);
        assert.equal(p.get('ids'), src.msgids, `${where} ${action} ${n}`);
      }
    }
  }
});

test('the desk: past its cap it sends nothing, from either entry point', () => {
  for (const [where, src] of Object.entries(entries(T.DESK_MAX_IDS + 1))) {
    for (const action of ACTIONS) {
      assert.equal(T.deskTag(T.writeArgs(action, src, KIND[where])), null, `${where} ${action} past the cap`);
    }
  }
  assert.match(T.TOO_MANY_DESK, /^Too many messages for one action: 5,000 is the most\.$/);
});

test('a list row unstars every message it rendered, star and unread what matched', () => {
  // A search that matched one of the thread's two flagged messages.
  const row = { account: 'personal', thread: 't', msgids: 'b', threadIds: 'a b' };
  for (const cap of [T.phoneTag, T.deskTag]) {
    assert.deepEqual(cap(T.writeArgs('unstar', row, 'row')), { account: 'personal', ids: ['a', 'b'] });
    assert.deepEqual(cap(T.writeArgs('archive', row, 'row')), { account: 'personal', ids: ['a', 'b'] });
    assert.deepEqual(cap(T.writeArgs('star', row, 'row')), { account: 'personal', ids: ['b'] });
    assert.deepEqual(cap(T.writeArgs('unread', row, 'row')), { account: 'personal', ids: ['b'] });
  }
  // The thread page's msgids are its whole thread as shown.
  const page = { account: 'personal', thread: 't', msgids: 'a b c' };
  assert.deepEqual(T.deskTag(T.writeArgs('unstar', page, 'thread')), { account: 'personal', ids: ['a', 'b', 'c'] });
});

test('a row without its whole thread sends nothing for a whole-thread action, never its matched ids', () => {
  for (const threadIds of [undefined, '', '  ']) {
    const row = { account: 'personal', thread: 't', msgids: 'b', threadIds };
    for (const action of ['archive', 'trash', 'spam', 'unstar']) {
      assert.equal(T.writeArgs(action, row, 'row'), null, `${action} ${JSON.stringify(threadIds)}`);
      for (const phone of [false, true]) {
        assert.deepEqual(T.tagArgs(action, row, 'row', phone), { refuse: T.NO_THREAD_IDS });
      }
    }
    // What a row's matched ids are for still goes.
    assert.deepEqual(T.tagArgs('star', row, 'row', false), { account: 'personal', ids: ['b'] });
  }
  // A thread page names its messages in msgids.
  assert.deepEqual(T.tagArgs('archive', { account: 'p', msgids: 'a b' }, 'thread', false), { account: 'p', ids: ['a', 'b'] });
  assert.match(T.NO_THREAD_IDS, /reload/);
});

test('tagArgs: past the cap, the sentence instead of a request, desk and phone', () => {
  for (const n of [T.DESK_MAX_IDS + 1, 20000]) {
    for (const [where, src] of Object.entries(entries(n))) {
      for (const action of ACTIONS) {
        assert.deepEqual(T.tagArgs(action, src, KIND[where], false), { refuse: T.TOO_MANY_DESK }, `${where} ${action} ${n}`);
        assert.deepEqual(T.tagArgs(action, src, KIND[where], true), { refuse: T.TOO_MANY }, `${where} ${action} ${n}`);
      }
    }
  }
  const src = entries(T.DESK_MAX_IDS)['list row'];
  assert.equal(T.tagArgs('archive', src, 'row', false).ids.length, T.DESK_MAX_IDS);
  assert.deepEqual(T.tagArgs('archive', src, 'row', true), { refuse: T.TOO_MANY });
});

test('pullRefresh: the first hello never refreshes; later events and hellos do, spaced', () => {
  const pulling = { name: 'p', state: 'pulling', progress: { phase: 'content' } };
  const P = T.PULL_REFRESH;
  // A document's first hello during a download: no refresh, the clock
  // set (every page starts at 0: no reload loop on load).
  assert.deepEqual(T.pullRefresh(pulling, true, 1e6, 0), { refresh: false, last: 1e6 });
  // Events after it: one a period, not before.
  assert.deepEqual(T.pullRefresh(pulling, false, 1e6 + 1000, 1e6), { refresh: false, last: 1e6 });
  assert.deepEqual(T.pullRefresh(pulling, false, 1e6 + P + 1, 1e6), { refresh: true, last: 1e6 + P + 1 });
  // A stream reconnecting every 15s: its hellos keep the deadline, and
  // the list still refreshes once a period.
  let last = T.pullRefresh(pulling, true, 0, 0).last;
  const refreshed = [];
  for (let t = 15000; t <= 90000; t += 15000) {
    const d = T.pullRefresh(pulling, false, t, last);
    last = d.last;
    if (d.refresh) refreshed.push(t);
  }
  assert.deepEqual(refreshed, [30000, 60000, 90000]);
  // Nothing outside a download's content phase.
  for (const a of [null, { name: 'p', state: 'ready' }, { name: 'p', state: 'pulling', progress: { phase: 'ids' } }]) {
    assert.deepEqual(T.pullRefresh(a, false, 1e6, 0), { refresh: false, last: 0 });
  }
  // A clock that went back refreshes rather than waiting it out.
  assert.equal(T.pullRefresh(pulling, false, 1000, 1e6).refresh, true);
});

test('spacedLine: a plain line for a sync the server held off', () => {
  assert.equal(T.spacedLine(40), 'Synced a moment ago. Again in 40 seconds.');
  assert.equal(T.spacedLine(1), 'Synced a moment ago. Again in 1 second.');
  assert.equal(T.spacedLine(undefined), 'Synced a moment ago. Again in 1 second.');
});

test('section: now, and today for every other row', () => {
  assert.equal(T.section('now'), 'now');
  for (const a of ['today', 'later', 'never', '', undefined]) assert.equal(T.section(a), 'today');
});

// A list's <ol> as homeBefore reads it: specs are 'now' or 'today' for a
// header, 'now:' or 'today:' (or ':' for an unsorted account's) for a row.
function ol(...specs) {
  const els = specs.map((sp) => {
    const sec = !sp.includes(':');
    return { classList: { contains: (c) => c === (sec ? 'sec' : 'row') }, dataset: sec ? { sec: sp } : { attn: sp.split(':')[0] || undefined } };
  });
  els.forEach((e, i) => { e.previousElementSibling = els[i - 1] || null; e.nextElementSibling = els[i + 1] || null; });
  return els;
}

test('homeBefore: a row goes back under its own header', () => {
  const [, n1, todayHead, t1, t2] = ol('now', 'now:', 'today', 'today:', ':');
  // The last Now row's slot is the first Today row: it goes before Today's header.
  assert.equal(T.homeBefore(t1, 'now'), todayHead);
  // A Today row there stays under it; an unsorted account's row is Today's.
  assert.equal(T.homeBefore(t1, 'today'), t1);
  assert.equal(T.homeBefore(t1, ''), t1);
  assert.equal(T.homeBefore(t2, undefined), t2);
  // The first Now row's slot: under the Now header already.
  assert.equal(T.homeBefore(n1, 'now'), n1);
  // A Now row whose slot is deep in Today (rows taken out of order): still
  // above Today's header, never between two Today rows.
  assert.equal(T.homeBefore(t2, 'now'), todayHead);
  // A Today row whose slot is in Now: right under Today's header.
  assert.equal(T.homeBefore(n1, 'today'), t1);
  assert.equal(T.homeBefore(null, 'now'), null);
  // Today's header last: the row goes at the end, after it.
  const [, n2] = ol('now', 'now:', 'today');
  assert.equal(T.homeBefore(n2, 'today'), null);
});

test('spanEnds: by date, wherever the rows are', () => {
  // Now's rows first, older than Today's.
  const isos = ['2026-07-08T09:00:00-07:00', '2026-10-12T10:00:00-07:00', '2026-04-22T08:00:00-07:00', '2026-09-21T12:00:00-07:00'];
  assert.deepEqual(T.spanEnds(isos), { newest: isos[1], oldest: isos[2] });
  // Zones differ: compared as instants.
  assert.deepEqual(T.spanEnds(['2026-11-01T01:30:00-08:00', '2026-11-01T01:45:00-07:00']),
    { newest: '2026-11-01T01:30:00-08:00', oldest: '2026-11-01T01:45:00-07:00' });
  assert.deepEqual(T.spanEnds([null, 'nope']), { newest: null, oldest: null });
  assert.deepEqual(T.spanEnds([]), { newest: null, oldest: null });
});

test('sweeps: the sweep is on Later and Noise alone', () => {
  for (const v of ['later', 'noise']) assert.equal(T.sweeps(v), true);
  for (const v of ['inbox', 'all', 'starred', 'sent', 'spam', 'trash', 'search', '', undefined, 'toString', '__proto__']) assert.equal(T.sweeps(v), false, String(v));
});

test('sweepPlan: one archive an account, its rows\' ids, in the page\'s order', () => {
  const p = T.sweepPlan([
    { account: 'work', threadIds: 'a%40x b%40x' },
    { account: 'personal', threadIds: 'c%40x' },
    { account: 'work', threadIds: 'd%40x a@x' }, // a@x again, in the other encoding: once
  ], false);
  assert.deepEqual(p.groups, [
    { account: 'work', action: 'archive', ids: ['a%40x', 'b%40x', 'd%40x'], threads: 2, rows: [0, 2] },
    { account: 'personal', action: 'archive', ids: ['c%40x'], threads: 1, rows: [1] },
  ]);
  assert.equal(p.words.label, 'Archive all');
  assert.deepEqual(T.sweepPlan([], true).groups, []);
  // An account named like Object's own is one like any other.
  assert.deepEqual(T.sweepPlan([{ account: '__proto__', threadIds: 'a%40x' }], true).groups, [{ account: '__proto__', action: 'archive', ids: ['a%40x'], threads: 1, rows: [0] }]);
});

test('sweepAction: Noise trashes; Later files each row its usual way, a starred one kept', () => {
  for (const u of ['trash', 'archive', '', undefined, 'spam']) {
    assert.equal(T.sweepAction('noise', u, false), 'trash');
    assert.equal(T.sweepAction('noise', u, true), 'trash');
  }
  assert.equal(T.sweepAction('later', 'trash', false), 'trash');
  assert.equal(T.sweepAction('later', 'trash', true), 'archive'); // starred: he keeps it
  for (const u of ['archive', '', undefined, 'Trash', 'spam', 'toString']) assert.equal(T.sweepAction('later', u, false), 'archive', String(u));
});

test('sweepPlan: one write an account and action, in the order they first appear', () => {
  const p = T.sweepPlan([
    { account: 'work', threadIds: 'a%40x', action: 'trash' },
    { account: 'work', threadIds: 'b%40x', action: 'archive' },
    { account: 'personal', threadIds: 'c%40x', action: 'trash' },
    { account: 'work', threadIds: 'd%40x', action: 'trash' },
    { account: 'work', threadIds: 'e%40x', action: 'spam' }, // anything but trash is archive
  ], true);
  assert.deepEqual(p.groups, [
    { account: 'work', action: 'trash', ids: ['a%40x', 'd%40x'], threads: 2, rows: [0, 3] },
    { account: 'work', action: 'archive', ids: ['b%40x', 'e%40x'], threads: 2, rows: [1, 4] },
    { account: 'personal', action: 'trash', ids: ['c%40x'], threads: 1, rows: [2] },
  ]);
  assert.equal(p.words.label, 'Clear');
  assert.equal(p.words.busy, 'Clearing\u2026');
  const t = T.sweepPlan([{ account: 'work', threadIds: 'a%40x', action: 'trash' }], false);
  assert.equal(t.words.label, 'Trash all');
  assert.equal(t.words.busy, 'Trashing all\u2026');
  // The cap is each write's, checked for every one before anything goes.
  const many = (n, x) => Array.from({ length: n }, (_, i) => x + i + '%40x').join(' ');
  const over = T.sweepPlan([{ account: 'work', threadIds: many(400, 't'), action: 'trash' }, { account: 'work', threadIds: many(400, 'a'), action: 'archive' }], true);
  assert.equal(over.refuse, undefined, 'two writes of 400 each');
  const big = T.sweepPlan([{ account: 'work', threadIds: many(501, 't'), action: 'trash' }, { account: 'work', threadIds: many(3, 'a'), action: 'archive' }], true);
  assert.equal(big.refuse, 'Too many messages to clear at once: 501 to trash in work, and 500 is the most for one account\u2019s trash or archive. Clear in smaller pieces.');
  const bigT = T.sweepPlan([{ account: 'work', threadIds: many(501, 't'), action: 'trash' }], true);
  assert.equal(bigT.refuse, 'Too many messages to trash at once: 501 in work, and 500 an account is the most. Trash in smaller pieces.');
  // The ring counts writes, not accounts.
  const rows = Array.from({ length: 11 }, (_, i) => [{ account: 'a' + i, threadIds: 't' + i + '%40x', action: 'trash' }, { account: 'a' + i, threadIds: 'r' + i + '%40x' }]).flat();
  assert.equal(T.sweepPlan(rows, false).refuse, 'Too many writes to clear at once: 22, and 20 is the most one undo can take back. Clear in smaller pieces.');
});

test('sweepButton: one way says it; two say Clear and the split', () => {
  const r = (a) => ({ action: a });
  assert.deepEqual(T.sweepButton([r('trash'), r('trash')]), { label: 'Trash all', split: '', icon: 'trash' });
  assert.deepEqual(T.sweepButton([r('archive')]), { label: 'Archive all', split: '', icon: 'archive' });
  assert.deepEqual(T.sweepButton([]), { label: 'Archive all', split: '', icon: 'archive' });
  const many = Array.from({ length: 18 }, () => r('trash')).concat(Array.from({ length: 5 }, () => r('archive')));
  assert.deepEqual(T.sweepButton(many), { label: 'Clear', split: '18 to Trash \u00b7 5 to Archive', icon: 'trash' });
  assert.equal(T.sweepButton([r('trash'), r('archive'), r('archive')]).icon, 'archive');
});

test('sweepLine and sweepUndoLine: Trash and Archive each named', () => {
  const done = (account, action, threads) => ({ account, action, outcome: 'done', threads });
  assert.equal(T.sweepLine([done('personal', 'trash', 18)]), 'Trashed 18 threads');
  assert.equal(T.sweepLine([done('personal', 'trash', 18), done('personal', 'archive', 5)]), 'Trashed 18 \u00b7 archived 5');
  assert.equal(T.sweepLine([done('personal', 'trash', 3), done('work', 'trash', 1), done('work', 'archive', 2)]), 'Trashed 4 \u00b7 archived 2');
  assert.equal(T.sweepLine([done('personal', 'trash', 3), { account: 'personal', action: 'archive', outcome: 'failed', why: 'locked' }]),
    'Trashed 3 threads in personal \u00b7 not archived in personal: locked');
  assert.equal(T.sweepLine([{ account: 'work', action: 'trash', outcome: 'unknown' }, { account: 'work', action: 'archive', outcome: 'unchanged' }]),
    'Nothing to archive in work \u00b7 may have been trashed in work');
  assert.equal(T.sweepLine([{ account: 'work', action: 'trash', outcome: 'unchanged' }]), 'Nothing to trash in work');
  const back = (account, action) => ({ account, action, outcome: 'done' });
  assert.equal(T.sweepUndoLine([back('work', 'trash')]), 'Undid trash all');
  assert.equal(T.sweepUndoLine([back('work', 'archive'), back('work', 'trash')]), 'Undid trash and archive');
  assert.equal(T.sweepUndoLine([back('work', 'archive'), { account: 'work', action: 'trash', outcome: 'failed', why: 'locked', again: true }]),
    'Undid trash and archive in work \u00b7 still trashed in work: locked \u00b7 undo again to retry');
});

test('sweepPlan: past the cap for any account, or a row without its ids, nothing is sent', () => {
  const many = (n, p) => Array.from({ length: n }, (_, i) => p + i + '%40x').join(' ');
  const rows = [{ account: 'personal', threadIds: many(10, 'p') }, { account: 'work', threadIds: many(300, 'w') }, { account: 'work', threadIds: many(201, 'v') }];
  const phone = T.sweepPlan(rows, true);
  assert.equal(phone.groups, undefined);
  assert.match(phone.refuse, /501 in work/);
  assert.match(phone.refuse, /500 an account is the most/);
  assert.match(phone.refuse, /smaller pieces/);
  assert.doesNotMatch(phone.refuse, /personal/);
  assert.equal(T.sweepPlan(rows, false).groups.length, 2); // the desk's cap is 5,000
  const desk = T.sweepPlan([{ account: 'personal', threadIds: many(5001, 'p') }, { account: 'work', threadIds: many(5002, 'w') }], false);
  assert.match(desk.refuse, /5,001 in personal, 5,002 in work, and 5,000 an account/);
  // Exactly the cap goes.
  assert.equal(T.sweepPlan([{ account: 'work', threadIds: many(500, 'w') }], true).groups[0].ids.length, 500);
  assert.deepEqual(T.sweepPlan([{ account: 'personal', threadIds: 'a%40x' }, { account: 'work', threadIds: ' ' }], false), { refuse: T.NO_THREAD_IDS });
  assert.deepEqual(T.sweepPlan([{ account: '', threadIds: 'a%40x' }], false), { refuse: T.NO_THREAD_IDS });
});

test('sweepLine: each account by what is known of it, and no more', () => {
  const done = (account, threads) => ({ account, outcome: 'done', threads });
  assert.equal(T.sweepLine([done('personal', 1)]), 'Archived 1 thread');
  assert.equal(T.sweepLine([done('personal', 2), done('work', 1)]), 'Archived 3 threads');
  assert.equal(T.sweepLine([done('personal', 2), { account: 'work', outcome: 'failed', why: 'notmuch failed' }]),
    'Archived 2 threads in personal · not archived in work: notmuch failed');
  assert.equal(T.sweepLine([{ account: 'personal', outcome: 'failed', why: 'locked' }, { account: 'work', outcome: 'failed', why: 'notmuch failed' }]),
    'Not archived in personal: locked; work: notmuch failed');
  // No answer, or the server couldn't say: never "not archived".
  assert.equal(T.sweepLine([done('personal', 2), { account: 'work', outcome: 'unknown' }]),
    'Archived 2 threads in personal · may have been archived in work');
  assert.equal(T.sweepLine([{ account: 'work', outcome: 'unknown' }]), 'May have been archived in work');
  // Succeeded with nothing to archive (no undo id): never counted as archived.
  assert.equal(T.sweepLine([done('personal', 2), { account: 'work', outcome: 'unchanged', threads: 3 }]),
    'Archived 2 threads in personal · nothing to archive in work');
  assert.equal(T.sweepLine([{ account: 'work', outcome: 'unchanged', threads: 3 }]), 'Nothing to archive in work');
  assert.equal(T.sweepLine([done('a', 1), { account: 'b', outcome: 'unchanged' }, { account: 'c', outcome: 'failed', why: 'locked' }, { account: 'd', outcome: 'unknown' }]),
    'Archived 1 thread in a · nothing to archive in b · not archived in c: locked · may have been archived in d');
  assert.equal(T.sweepLine([]), 'Nothing to archive');
});

test('sweepUndoLine: what came back, what stays, what may have, and what is out of reach', () => {
  const done = (account) => ({ account, outcome: 'done' });
  assert.equal(T.sweepUndoLine([done('work'), done('personal')]), 'Undid archive all');
  assert.equal(T.sweepUndoLine([done('personal'), { account: 'work', outcome: 'failed', why: 'locked', again: true }]),
    'Undid archive all in personal · still archived in work: locked · undo again to retry');
  assert.equal(T.sweepUndoLine([{ account: 'work', outcome: 'failed', why: 'nothing to undo' }, { account: 'personal', outcome: 'spent' }]),
    'Still archived in work: nothing to undo · personal changed since, left as it is');
  // A lost answer is never "stays archived".
  assert.equal(T.sweepUndoLine([{ account: 'work', outcome: 'unknown' }, done('personal')]),
    'Undid archive all in personal · may have been restored in work');
  // Parts the ring forgot are named, whatever came of the rest.
  assert.equal(T.sweepUndoLine([done('work')], ['personal', 'home']), 'Undid archive all in work · too long ago to undo in personal, home');
  assert.equal(T.sweepUndoLine([], ['personal']), 'Too long ago to undo in personal');
});

test('writeOutcome: refused is failed, no answer or uncertain is unknown', () => {
  assert.equal(T.writeOutcome({ status: 500, message: 'notmuch failed' }), 'failed');
  assert.equal(T.writeOutcome({ status: 503, message: 'locked' }), 'failed'); // after its one retry: nothing written
  assert.equal(T.writeOutcome({ status: 409, undo: 'gone' }), 'failed');
  assert.equal(T.writeOutcome({ status: 500, uncertain: true }), 'unknown');
  assert.equal(T.writeOutcome({ status: 502, link: 'unknown' }), 'unknown');
  assert.equal(T.writeOutcome({ status: 502, link: 'not-sent' }), 'failed');
  assert.equal(T.writeOutcome({ plain: true }), 'failed');
  assert.equal(T.writeOutcome(new TypeError('Failed to fetch')), 'unknown'); // no answer at all
  assert.equal(T.writeOutcome({ status: 200 }), 'unknown'); // an answer that didn't parse
  assert.equal(T.writeOutcome(null), 'unknown');
});

test('sweepPlan: more accounts than the ring holds is refused before anything is sent', () => {
  const rows = (n) => Array.from({ length: n }, (_, i) => ({ account: 'acct' + i, threadIds: 'm' + i + '%40x' }));
  assert.equal(T.sweepPlan(rows(T.UNDO_CAP), false).groups.length, T.UNDO_CAP);
  const p = T.sweepPlan(rows(T.UNDO_CAP + 1), false);
  assert.equal(p.groups, undefined);
  assert.equal(p.refuse, 'Too many accounts to archive at once: 21, and 20 is the most one undo can take back. Archive in smaller pieces.');
  assert.equal(T.sweepPlan(rows(T.UNDO_CAP + 1), true).refuse, p.refuse);
});

test('undo stack: a sweep entry counts as its parts', () => {
  const one = (id) => ({ id, action: 'archive' });
  const sweep = { id: 'b2', action: 'archive', sweep: [{ id: 'b1', account: 'work' }, { id: 'b2', account: 'personal' }] };
  let st = [];
  for (let i = 0; i < 19; i++) st = T.push(st, one('a' + i.toString(16)));
  st = T.push(st, sweep);
  // 19 + 2 > 20: the oldest single entry goes.
  assert.equal(st.length, 19);
  assert.equal(st[0].id, 'a1');
  assert.equal(st[st.length - 1], sweep);
  // A stored one reads back, its parts checked; a malformed one is dropped.
  const back = T.parse(JSON.stringify([one('c1'), sweep, { id: 'd1', action: 'archive', sweep: [] }, { id: 'd2', action: 'archive', sweep: [{ id: 'zz', account: 'work' }] },
    { id: 'd3', action: 'archive', sweep: [{ id: 'd3', account: '' }] }, { id: 'd4', action: 'archive', sweep: 'b1' },
    { id: 'd5', action: 'trash', sweep: [{ id: 'd5', account: 'work', action: 'spam' }] }]));
  assert.deepEqual(back, [one('c1'), sweep]);
  // A part says whether it was a trash or an archive; one stored before
  // there was a choice has no action.
  const mixed = { id: 'c2', action: 'archive', sweep: [{ id: 'c1', account: 'work', action: 'trash' }, { id: 'c2', account: 'work', action: 'archive' }] };
  assert.deepEqual(T.parse(JSON.stringify([mixed])), [mixed]);
  // Read back, the weight holds too: twenty parts and one more single.
  const big = { id: 'e1', action: 'archive', sweep: Array.from({ length: 20 }, (_, i) => ({ id: 'f' + i.toString(16), account: 'a' + i })) };
  assert.deepEqual(T.parse(JSON.stringify([one('c1'), big])), [big]);
});

test('undo stack: a group pushed past the ring keeps its newest parts and names the rest', () => {
  const one = (id) => ({ id, action: 'archive' });
  const parts = (n) => Array.from({ length: n }, (_, i) => ({ id: 'b' + i.toString(16), account: 'acct' + i }));
  const g = { id: 'b0', action: 'archive', sweep: parts(5) };
  let st = T.push([], g);
  for (let i = 0; i < 17; i++) st = T.push(st, one('a' + i.toString(16)));
  // 5 + 17 > 20: the group's two oldest parts go, not the whole group.
  assert.equal(st.length, 18);
  assert.equal(st[0].id, 'b0', 'the group keeps its id');
  assert.deepEqual(st[0].sweep.map((p) => p.account), ['acct2', 'acct3', 'acct4']);
  assert.deepEqual(st[0].lost, ['acct0', 'acct1']);
  assert.deepEqual(g.sweep.length, 5, 'pure');
  st = T.push(st, one('c1'));
  assert.deepEqual(st[0].lost, ['acct0', 'acct1', 'acct2']);
  // Its last part gone, so is the group.
  st = T.push(st, one('c2'));
  assert.deepEqual(st[0].sweep.map((p) => p.account), ['acct4']);
  st = T.push(st, one('c3'));
  assert.equal(st.length, 20);
  assert.ok(st.every((e) => !e.sweep));
  // Read back, a trimmed group keeps what it lost; a malformed lost is dropped whole.
  const trimmed = { id: 'b0', action: 'archive', sweep: parts(2), lost: ['acct9'] };
  assert.deepEqual(T.parse(JSON.stringify([trimmed, { id: 'd1', action: 'archive', sweep: parts(1), lost: [''] }, { id: 'd2', action: 'archive', sweep: parts(1), lost: 'acct9' }])), [trimmed]);
});

test('sweepDrop: a group loses a part as its outcome is known, and goes with its last', () => {
  const g = { id: 'b0', action: 'archive', sweep: [{ id: 'b0', account: 'work' }, { id: 'b1', account: 'personal' }] };
  const st = [{ id: 'a1', action: 'trash' }, g, { id: 'a2', action: 'archive' }];
  const once = T.sweepDrop(st, 'b0', 'b1');
  assert.deepEqual(once.map((e) => e.id), ['a1', 'b0', 'a2'], 'in place');
  assert.deepEqual(once[1].sweep, [{ id: 'b0', account: 'work' }]);
  assert.equal(st[1].sweep.length, 2, 'pure');
  assert.deepEqual(T.sweepDrop(once, 'b0', 'b0').map((e) => e.id), ['a1', 'a2']);
  // Nothing to drop: the stack as it was.
  assert.equal(T.sweepDrop(st, 'b0', 'ff'), st);
  assert.equal(T.sweepDrop(st, 'ff', 'b0'), st);
  assert.equal(T.sweepDrop(st, 'a1', 'a1'), st);
});

test('threadPath: exactly a thread path as the server makes one, else null', () => {
  for (const v of ['/t/personal/0a1b', '/t/w/f', '/t/Work.2_x-y/' + 'a'.repeat(64), '/t/' + 'n'.repeat(32) + '/1']) {
    assert.equal(T.threadPath(v), v, v);
  }
  for (const v of [
    '/t/personal/0a1b?x=1', '/t/personal/0a1b#m', '/t/personal/0a1b/', '/t/personal/0a1b?', '/t/personal/0a1b#',
    'https://evil.example/t/personal/0a1b', '//evil.example/t/personal/0a1b', '/\\evil.example/t/personal/0a1b',
    '/t/../0a1b', '/t/personal/..', '/t/./0a1b', '/t/personal%2F0a1b/0a1b', '/t/personal/0a%2F1b', '/t/%70ersonal/0a1b',
    '/', '/later', '/search?q=x', '/t/personal', '/t//0a1b', '/t/personal/0A1B', '/t/personal/xyz', '/t/-x/0a1b',
    '/t/personal/' + 'a'.repeat(65), '/t/' + 'n'.repeat(33) + '/1', '/t/personal/0a1b\n', ' /t/personal/0a1b', '/t/personal/0a1b ',
    '/T/personal/0a1b', 't/personal/0a1b', '', null, undefined, 7, ['/t/personal/0a1b'], { toString: () => '/t/personal/0a1b' },
  ]) {
    assert.equal(T.threadPath(v), null, JSON.stringify(v));
  }
});

test('nextPaths: an array\'s thread paths in order, NEXT_MAX at most; anything else none', () => {
  assert.deepEqual(T.nextPaths(['/t/a/1', 'https://x/t/a/2', '/t/a/3', null, '/t/a/4?x']), ['/t/a/1', '/t/a/3']);
  const many = Array.from({ length: 80 }, (_, i) => '/t/a/' + i.toString(16));
  assert.equal(T.NEXT_MAX, 50);
  assert.deepEqual(T.nextPaths(many), many.slice(0, 50));
  // Past bad entries, still 50 good ones.
  assert.deepEqual(T.nextPaths(['//evil', ...many]), many.slice(0, 50));
  for (const v of [null, undefined, '/t/a/1', { 0: '/t/a/1', length: 1 }, 3]) assert.deepEqual(T.nextPaths(v), [], JSON.stringify(v));
});

test('nextCandidates: the first three thread paths of next, never one that fails threadPath', () => {
  assert.deepEqual(T.nextCandidates(['/t/a/1', '/t/a/2', '/t/a/3', '/t/a/4']), ['/t/a/1', '/t/a/2', '/t/a/3']);
  assert.deepEqual(T.nextCandidates(['/t/a/1?q', '/t/../2', '/t/a/3']), ['/t/a/3']);
  assert.deepEqual(T.nextCandidates([]), []);
  assert.deepEqual(T.nextCandidates('/t/a/1'), []);
});

test('handoff: the same list, the thread opened, now, and the rest of next after it', () => {
  const next = ['/t/a/1', '/t/a/2', '/t/a/3', '/t/a/4'];
  assert.deepEqual(T.handoff('/later', next, '/t/a/2', 99), { list: '/later', thread: '/t/a/2', at: 99, next: ['/t/a/3', '/t/a/4'] });
  assert.deepEqual(T.handoff('/', next, '/t/a/4', 1), { list: '/', thread: '/t/a/4', at: 1, next: [] });
  // The rest is checked again: a bad entry after it is dropped.
  assert.deepEqual(T.handoff('/', ['/t/a/1', '//evil', '/t/a/2'], '/t/a/1', 1).next, ['/t/a/2']);
  // No list, a hostile one, or a path that isn't one: nothing to hand off.
  assert.deepEqual(T.handoff('/phone/app/', next, '/t/a/2', 9), { list: '/phone/app/', thread: '/t/a/2', at: 9, next: ['/t/a/3', '/t/a/4'] });
  assert.equal(T.handoff('/phone/app/x', next, '/t/a/2', 1), null);
  assert.equal(T.handoff(null, next, '/t/a/2', 1), null);
  assert.equal(T.handoff('/\\evil.example/later', next, '/t/a/2', 1), null);
  assert.equal(T.handoff('/later', next, '//evil.example/t/a/2', 1), null);
  assert.equal(T.handoff('/later', next, '/t/a/2', '1'), null);
});

test('advanceStep: undone or moved stops, a hold stays, hidden goes back to the list, else go; in that order', () => {
  const s = (o) => Object.assign({ undone: false, moved: false, held: false, hidden: false }, o);
  assert.equal(T.advanceStep(s({})), 'go');
  assert.equal(T.advanceStep(s({ hidden: true })), 'list');
  assert.equal(T.advanceStep(s({ held: true })), 'stay');
  assert.equal(T.advanceStep(s({ held: true, hidden: true })), 'stay');
  assert.equal(T.advanceStep(s({ moved: true, held: true, hidden: true })), 'stop');
  assert.equal(T.advanceStep(s({ undone: true })), 'stop');
  assert.equal(T.advanceStep(s({ undone: true, hidden: true })), 'stop');
  // Anything not false holds: a missing answer is never a go.
  for (const k of ['undone', 'moved']) assert.equal(T.advanceStep(s({ [k]: undefined })), 'stop', k);
  assert.equal(T.advanceStep(s({ held: undefined })), 'stay');
  assert.equal(T.advanceStep(s({ hidden: 0 })), 'list');
  for (const v of [null, undefined, {}, 'go']) assert.equal(T.advanceStep(v), 'stop', JSON.stringify(v));
});

test('new mail is unread rows with a message the list didn\'t have; one that may only have moved up a full page isn\'t', () => {
  const row = (key, ids, unread = true) => ({ key, ids, unread });
  const was = [row('a', ['1', '2'], false), row('b', ['3'])];
  assert.equal(T.newMail(was, was, false), 0);
  assert.equal(T.newMail(was, [row('n', ['9']), ...was], false), 1);
  assert.equal(T.newMail(was, [row('n', ['9'], false), ...was], false), 0, 'read elsewhere');
  assert.equal(T.newMail(was, [row('a', ['1', '2', '4']), was[1]], false), 1, 'a reply');
  assert.equal(T.newMail(was, [row('a', ['1', '2', '4'], false), was[1]], false), 0, 'your own reply');
  assert.equal(T.newMail(was, [...was, row('z', ['0'])], false), 1, 'under the rest of a short list');
  assert.equal(T.newMail(was, [...was, row('z', ['0'])], true), 0, 'up from the next page');
  assert.equal(T.newMail([], [row('n', ['9'])], false), 1);
  assert.equal(T.newMail([row('constructor', ['1'])], [row('toString', ['1'])], false), 1);
});

test('a sync\'s answer claims no more than it knows', () => {
  assert.deepEqual(T.syncWords({ changed: true, fresh: 2 }), { text: '2 new', kind: '' });
  assert.deepEqual(T.syncWords({ changed: true, fresh: 0 }), { text: 'Updated', kind: '' });
  assert.deepEqual(T.syncWords({ changed: false, fresh: 0 }), { text: 'No new mail', kind: '' });
  assert.deepEqual(T.syncWords({ sick: ['personal', 'work'], changed: true, fresh: 2 }), { text: 'personal: sync failing +1', kind: 'error' });
});
