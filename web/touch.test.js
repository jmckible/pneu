// node --test web/touch.test.js — the phone's touch decisions
// (web/static/touch.js, docs/phone.md "As built: step 3c"): what a press
// is, what a row's sheet and the thread's More offer and with which icons,
// what the toast says.
'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const T = require('./static/touch.js');

test('a still finger held past the timer is a hold, once; its click is swallowed', () => {
  const p = new T.Press();
  assert.equal(p.down(1, 100, 200), true);
  assert.equal(p.move(1, 104, 206), false); // inside the slop
  assert.equal(p.due(), true);
  assert.equal(p.due(), false, 'a hold fires once');
  assert.equal(p.up(1, 1000), 'hold');
  assert.equal(p.swallow(1100), true, 'the lift\'s click');
  assert.equal(p.swallow(1150), false, 'only that one');
});

test('a press lifted before the timer is a tap: its click goes on', () => {
  const p = new T.Press();
  p.down(1, 0, 0);
  assert.equal(p.up(1, 100), 'tap');
  assert.equal(p.due(), false, 'a timer after the lift is nothing');
  assert.equal(p.swallow(120), false);
});

test('a finger that moves past the slop is a scroll, never a hold', () => {
  const p = new T.Press();
  p.down(1, 100, 100);
  assert.equal(p.move(1, 100, 100 + T.SLOP_PX), false, 'at the slop');
  assert.equal(p.move(1, 100, 101 + T.SLOP_PX), true, 'past it');
  assert.equal(p.due(), false);
  assert.equal(p.up(1, 900), '', 'its lift is not followed');
  const q = new T.Press();
  q.down(1, 100, 100);
  assert.equal(q.move(1, 108, 108), true, 'diagonally, by distance');
});

test('a cancel, a second finger or another pointer: no hold', () => {
  const p = new T.Press();
  p.down(1, 0, 0);
  p.end(); // pointercancel, a scroll
  assert.equal(p.due(), false);
  const q = new T.Press();
  q.down(1, 0, 0);
  assert.equal(q.down(2, 50, 50), false, 'a second finger ends the press');
  assert.equal(q.due(), false);
  const r = new T.Press();
  r.down(1, 0, 0);
  assert.equal(r.move(2, 500, 500), false, 'another pointer\'s move is not followed');
  assert.equal(r.up(2, 10), '');
  assert.equal(r.due(), true);
});

test('a second finger anywhere on the page ends a pending press', () => {
  const p = new T.Press();
  p.down(1, 0, 0);
  assert.equal(p.other(1), false, 'the press\'s own finger');
  assert.equal(p.other(2), true, 'another finger, on the bar');
  assert.equal(p.due(), false);
  assert.equal(p.up(1, 10), '');
  const q = new T.Press();
  q.down(1, 0, 0);
  q.due();
  assert.equal(q.other(2), false, 'after the hold fired the sheet is up');
  assert.equal(q.up(1, 10), 'hold');
  assert.equal(new T.Press().other(3), false, 'no press');
});

test('a hold\'s click is swallowed only within the guard', () => {
  const p = new T.Press();
  p.down(1, 0, 0);
  p.due();
  p.up(1, 1000);
  assert.equal(p.swallow(1000 + T.CLICK_GUARD_MS + 1), false);
  assert.equal(p.swallow(1000 + T.CLICK_GUARD_MS + 500), false);
});

test('a row\'s sheet offers what the phone may send from the view', () => {
  const ids = (st, v) => T.rowActions(st, v).map((x) => x.id).join();
  assert.equal(ids({}, 'inbox'), 'archive,trash,star,unread,spam');
  assert.equal(ids({ flagged: true, unread: true, attn: 'today' }, 'inbox'), 'archive,trash,unstar,read,spam,attention');
  assert.equal(ids({}, 'trash'), 'star,unread', 'trash in Trash is nothing, spam from it refused');
  assert.equal(ids({}, 'spam'), 'star,unread', 'spam in Spam is nothing, trash from it refused');
  assert.equal(ids({}, 'search'), 'archive,trash,star,unread,spam');
  assert.equal(ids(undefined, 'starred'), 'archive,trash,star,unread,spam');
  for (const it of T.rowActions({ attn: 'later' }, 'inbox')) assert.equal(typeof it.label, 'string');
});

test('each item has its icon beside its word, attention its row\'s level', () => {
  const icos = (st) => T.rowActions(st, 'inbox').map((x) => x.id + ':' + x.ico).join();
  assert.equal(icos({ attn: 'now' }), 'archive:archive,trash:trash,star:starred,unread:unread,spam:spam,attention:now');
  assert.equal(icos({ flagged: true, unread: true, attn: 'today' }), 'archive:archive,trash:trash,unstar:starred,read:read,spam:spam,attention:inbox');
  assert.equal(T.rowActions({ attn: 'later' }, 'inbox').pop().ico, 'later');
  assert.equal(T.rowActions({ attn: 'never' }, 'inbox').pop().ico, 'noise');
  assert.equal(T.rowActions({ attn: 'bogus' }, 'inbox').pop().ico, '', 'no level it knows: the word alone');
  assert.equal(T.threadMore('', {}).find((x) => x.id === 'spam').ico, 'spam');
});

test('a level\'s icon is its list\'s', () => {
  assert.deepEqual(['now', 'today', 'later', 'never'].map(T.levelIcon), ['now', 'inbox', 'later', 'noise']);
  for (const l of [undefined, '', 'inbox', 'toString', '__proto__']) assert.equal(T.levelIcon(l), '');
  for (const id of ['archive', 'trash', 'star', 'unread', 'more']) assert.equal(typeof T.ICONS[id], 'string');
});

test('every icon named is in the page\'s one set, and the set is drawn once', () => {
  const base = fs.readFileSync(path.join(__dirname, '..', 'internal', 'web', 'templates', 'base.html'), 'utf8');
  const set = base.slice(base.indexOf('{{define "phone-icon-set"}}'));
  assert.ok(base.includes('{{define "phone-icons"}}<template id="icons">{{template "phone-icon-set"}}</template>{{end}}'));
  const shell = fs.readFileSync(path.join(__dirname, '..', 'internal', 'web', 'templates', 'shell.html'), 'utf8');
  assert.equal((shell.match(/template "phone-icon-set"/g) || []).length, 1, 'the shell has the whole set too, once');
  const names = [...set.slice(0, set.indexOf('{{end}}')).matchAll(/\{\{-? ?template "phone-ico" "([a-z-]+)"/g)].map((m) => m[1]);
  assert.equal(new Set(names).size, names.length, 'an icon twice in the set');
  const want = new Set([...Object.values(T.ICONS), ...['now', 'today', 'later', 'never'].map(T.levelIcon)]);
  for (const n of want) assert.ok(names.includes(n), n + ' is not in phone-icons');
  for (const n of names) assert.ok(want.has(n), n + ' is in phone-icons and nothing shows it');
  assert.equal((base.match(/\{\{template "phone-icons"\}\}/g) || []).length, 2, 'the set is rendered once on the phone\'s pages, once on the desk\'s');
  // Each is drawn: its station-ico branch has a shape with geometry, not
  // an empty branch that still yields an svg with the right name.
  const ico = base.slice(base.indexOf('{{define "station-ico"}}'));
  const branches = ico.slice(0, ico.indexOf('{{- end}}')).split(/\{\{- (?:else )?if eq \. /).slice(1);
  const drawn = Object.fromEntries(branches.map((b) => [JSON.parse(b.slice(0, b.indexOf('}}'))), b.slice(b.indexOf('}}') + 2)]));
  for (const n of names) {
    assert.ok(Object.prototype.hasOwnProperty.call(drawn, n), n + ' has no station-ico branch');
    const shapes = [...drawn[n].matchAll(/<(path|circle)\b([^>]*)>/g)];
    assert.ok(shapes.some(([, tag, attrs]) => tag === 'path' ? /\bd="[^"\s]/.test(attrs) : parseFloat((/\br="([^"]*)"/.exec(attrs) || [])[1]) > 0),
      n + '\'s branch draws nothing');
  }
});

test('the thread\'s More: star or unstar, unread, spam where it may go, attention while sorted', () => {
  const ids = (v, st) => T.threadMore(v, st).map((x) => x.id).join();
  assert.equal(ids('', {}), 'star,unread,spam', 'unsorted: no attention');
  assert.equal(ids('', undefined), 'star,unread,spam');
  assert.equal(ids('', { flagged: true }), 'unstar,unread,spam');
  assert.equal(ids('', { attn: 'today' }), 'star,unread,spam,attention');
  assert.equal(ids('', { flagged: true, attn: 'never' }), 'unstar,unread,spam,attention');
  assert.equal(ids('trash', { attn: 'later' }), 'star,unread,attention', 'spam from Trash refused');
  assert.equal(ids('spam', {}), 'star,unread', 'spam in Spam is nothing');
  // The ways to answer the strip isn't showing come first.
  assert.equal(ids('', { reply: T.replyVerb(true) }), 'reply,forward,star,unread,spam');
  assert.equal(ids('', { reply: T.replyVerb(false) }), 'forward,star,unread,spam', 'Reply is the strip\'s own');
  assert.equal(ids('spam', { reply: 'reply' }), 'forward,star,unread');
  const icos = (st) => T.threadMore('', st).map((x) => x.id + ':' + x.ico).join();
  assert.equal(icos({ attn: 'later' }), 'star:starred,unread:unread,spam:spam,attention:later');
  assert.equal(icos({ flagged: true, attn: 'now' }), 'unstar:starred,unread:unread,spam:spam,attention:now');
  for (const it of T.threadMore('', { attn: 'today', reply: 'reply-all' })) assert.equal(it.label, T.VERBS[it.id]);
});

test('usual: the server\'s word, Archive on a starred thread, nothing else', () => {
  assert.equal(T.usual('archive', false), 'archive');
  assert.equal(T.usual('trash', false), 'trash');
  assert.equal(T.usual('trash', true), 'archive', 'a starred thread is one he keeps');
  assert.equal(T.usual('archive', true), 'archive');
  for (const w of [undefined, null, '', 'spam', 'Trash', 'trash ', 'toString', '__proto__', 1]) {
    assert.equal(T.usual(w, false), '', String(w));
    assert.equal(T.usual(w, true), '', String(w) + ', starred: still no word to mark');
  }
});

test('swipeAct: Trash only for the server\'s trash, unstarred, where the sheet offers Trash; Archive for everything else', () => {
  for (const view of ['inbox', 'later', 'noise', 'all', 'starred', 'sent', 'search']) {
    assert.equal(T.swipeAct('trash', false, view), 'trash', view);
    assert.equal(T.swipeAct('trash', true, view), 'archive', view + ', starred');
    assert.equal(T.swipeAct('archive', false, view), 'archive', view);
  }
  for (const w of ['', undefined, null, 'spam', 'Trash', 'trash ', 1, {}]) assert.equal(T.swipeAct(w, false, 'inbox'), 'archive', String(w));
  // Where the phone's page would refuse a Trash the swipe is never one.
  for (const view of ['trash', 'spam']) assert.equal(T.swipeAct('trash', false, view), 'archive', view);
});

test('the toast says what was done, and to what', () => {
  assert.equal(T.doneText('Archived', 'Lunch Friday'), 'Archived: Lunch Friday');
  assert.equal(T.doneText('Archived', '  Lunch  '), 'Archived: Lunch');
  assert.equal(T.doneText('Archived', ''), 'Archived');
  assert.equal(T.doneText('Archived', undefined), 'Archived');
});

test('revealType: push for the thread the handoff names, pop for the list the thread came from, else none', () => {
  const now = 1_000_000;
  const from = (o) => JSON.stringify(Object.assign({ list: '/later', thread: '/t/a/1f', at: now - 100 }, o));
  const pop = (o) => JSON.stringify(Object.assign({ list: '/later', at: now - 100 }, o));
  assert.equal(T.revealType('/t/a/1f', '', from(), null, now), 'push');
  assert.equal(T.revealType('/t/a/1f', '', from({ next: ['/t/a/2'] }), pop(), now), 'push');
  // Another thread's handoff, an old one, one from the future, one with
  // no list or a hostile one, malformed: none.
  for (const f of [from({ thread: '/t/a/2f' }), from({ at: now - 30000 }), from({ at: now + 1 }), from({ at: String(now) }),
    from({ list: null }), from({ list: '/\\evil.example/later' }), from({ list: '/t/a/1f' }), '[]', 'null', '{', '', null]) {
    assert.equal(T.revealType('/t/a/1f', '', f, null, now), '', f);
  }
  // A path that isn't exactly a thread's gets no push, even named.
  assert.equal(T.revealType('/t/a/1f/', '', from({ thread: '/t/a/1f/' }), null, now), '');
  assert.equal(T.revealType('srcdoc', '', from({ thread: 'srcdoc' }), null, now), '');
  assert.equal(T.revealType('/later', '', pop(), null, now, true), '');
  assert.equal(T.revealType('/later', '', null, pop(), now, true), 'pop');
  assert.equal(T.revealType('/search', '?q=from%3Akai', null, pop({ list: '/search?q=from%3Akai' }), now, true), 'pop');
  // The same list opened anew (a key, a link, the views), not gone back
  // to: no pop, however fresh the record.
  for (const t of [false, undefined, null, 'true', 1]) assert.equal(T.revealType('/later', '', null, pop(), now, t), '', String(t));
  // A push doesn't ask how the page came.
  assert.equal(T.revealType('/t/a/1f', '', from(), null, now, false), 'push');
  // Another list, a page of it, an old record, a hostile list: none.
  for (const [p, s, r] of [['/', '', pop()], ['/later', '?page=2', pop()], ['/later', '', pop({ at: now - 5000 })],
    ['/later', '', pop({ at: now + 1 })], ['/later', '', pop({ list: '/later', at: null })], ['/compose', '', pop({ list: '/compose' })],
    ['/t/a/1f', '', pop({ list: '/t/a/1f' })], ['/later', '', '{"list":"/later"}'], ['/later', '', 'x']]) {
    assert.equal(T.revealType(p, s, null, r, now, true), '', p + s + ' ' + r);
  }
  assert.equal(T.revealType(null, '', null, pop(), now, true), '');
  // The local inbox is a list to come from and go back to, at its own
  // path alone.
  const app = '/phone/app/';
  assert.equal(T.revealType('/t/a/1f', '', from({ list: app }), null, now), 'push');
  assert.equal(T.revealType(app, '', null, pop({ list: app }), now, true), 'pop');
  assert.equal(T.revealType(app, '', null, pop({ list: app }), now, false), '');
  assert.equal(T.revealType(app, '', null, pop({ list: '/' }), now, true), '');
  assert.equal(T.revealType('/', '', null, pop({ list: app }), now, true), '');
  assert.equal(T.revealType(app, '?x=1', null, pop({ list: app + '?x=1' }), now, true), '');
  assert.equal(T.revealType('/t/a/1f', '', from({ list: app + 'x' }), null, now), '');
});

test('viewNote and revealType: a list a tap on another list opened fades in, by that tap alone', () => {
  const now = 1_000_000, app = '/phone/app/';
  const note = (to, at) => T.viewNote(to, at === undefined ? now - 100 : at);
  assert.equal(note('/later'), JSON.stringify({ at: now - 100, view: '/later' }));
  assert.equal(note(app), JSON.stringify({ at: now - 100, view: app }));
  // A search is noted as the address bar will spell it.
  assert.equal(note("/search?q=it's%20a"), JSON.stringify({ at: now - 100, view: '/search?q=it%27s%20a' }));
  assert.equal(note('/search?q=a+b'), JSON.stringify({ at: now - 100, view: '/search?q=a+b' }));
  // No list, no note: a thread, the card, another host, the shell at
  // anything but its path, nothing.
  for (const to of ['/t/a/1f', '/compose', '/reply/a/m', '//evil.example/later', '/\\evil.example/later', 'https://evil.example/later', app + '?x=1', app + 'x', '', null, undefined, 7]) {
    assert.equal(note(to), '', String(to));
  }
  assert.equal(T.viewNote('/later', String(now)), '');
  for (const [path, search, to] of [['/later', '', '/later'], ['/', '', '/'], [app, '', app], ['/', '?page=1', '/?page=1'],
    ['/search', '?q=it%27s%20a', "/search?q=it's%20a"], ['/search', '?q=a+b', '/search?q=a+b']]) {
    for (const t of [false, undefined]) assert.equal(T.revealType(path, search, note(to), null, now, t), 'switch', to);
    assert.equal(T.viewOf(note(to)), path + search);
    // Gone back to, it only cuts, as before.
    assert.equal(T.revealType(path, search, note(to), null, now, true), '', to);
  }
  // Another list's note, an old one, one from the future, one a thread or
  // a card left, a hostile or malformed one: none.
  for (const f of [note('/noise'), note('/later', now - 30000), note('/later', now + 1), JSON.stringify({ at: String(now), view: '/later' }),
    JSON.stringify({ at: now - 100, list: '/later', thread: '/t/a/1f' }), JSON.stringify({ at: now - 100, card: '/later' }),
    JSON.stringify({ at: now - 100, view: '/\\evil.example/later' }), JSON.stringify({ at: now - 100, view: ['/later'] }), '[]', 'null', '{', '', null]) {
    assert.equal(T.revealType('/later', '', f, null, now, false), '', String(f));
  }
  // A thread or a card is never switched to, whatever names it.
  assert.equal(T.revealType('/t/a/1f', '', JSON.stringify({ at: now - 100, view: '/t/a/1f' }), null, now, false), '');
  assert.equal(T.revealType('/compose', '', JSON.stringify({ at: now - 100, view: '/compose' }), null, now, false), '');
  // A thread's pop and a card's fall come first.
  assert.equal(T.revealType('/later', '', note('/later'), JSON.stringify({ at: now - 100, list: '/later' }), now, true), 'pop');
  assert.equal(T.revealType('/later', '', note('/later'), JSON.stringify({ at: now - 100, fall: '/later' }), now, false), 'fall');
  for (const j of [note('/noise'), JSON.stringify({ at: now, list: '/later', thread: '/t/a/1f' }), '{', null]) assert.equal(T.viewOf(j) === '/noise', j === note('/noise'));
});

test('noteFrom and cameFrom: a view\'s note says the heading left and whether its list was empty, in fixed words alone', () => {
  const now = 1_000_000, note = T.viewNote('/later', now);
  const left = T.noteFrom(note, 'Inbox', true);
  assert.deepEqual(JSON.parse(left), { at: now, view: '/later', from: 'Inbox', bare: true });
  assert.deepEqual(T.cameFrom(left), { from: 'Inbox', bare: true });
  assert.deepEqual(T.cameFrom(T.noteFrom(note, 'Noise', undefined)), { from: 'Noise', bare: false });
  // It is a view's note still, for the same page.
  assert.equal(T.viewOf(left), '/later');
  assert.equal(T.revealType('/later', '', left, null, now + 1, false), 'switch');
  // No heading of a list's, or no note: nothing is said, and nothing read.
  for (const h of ['Dinner on Friday', '', 'inbox', 'constructor', '__proto__', null, undefined, 7]) {
    assert.equal(T.noteFrom(note, h, true), '', String(h));
    assert.equal(T.cameFrom(JSON.stringify({ at: now, view: '/later', from: h, bare: true })), null, String(h));
  }
  for (const j of [JSON.stringify({ at: now, list: '/later', thread: '/t/a/1f', from: 'Inbox' }), '{', '', null]) {
    assert.equal(T.noteFrom(j, 'Inbox', true), '');
    assert.equal(T.cameFrom(j), null);
  }
  assert.equal(T.cameFrom(note), null);
  assert.equal(T.cameFrom(JSON.stringify({ at: now, view: '/later', from: 'Inbox', bare: 'yes' })).bare, false);
  assert.deepEqual(T.HEADS, { Inbox: '', Later: 'later', Noise: 'noise', Starred: '', Sent: '', All: '', Spam: '', Trash: '', Search: '' });
});

test('revealType: the card rises from the tap that opened it, and falls onto where it left for, by Cancel or Send', () => {
  const now = 1_000_000;
  const card = (o) => JSON.stringify(Object.assign({ card: '/compose', back: '/later', at: now - 100 }, o));
  const fall = (o) => JSON.stringify(Object.assign({ fall: '/later', at: now - 100 }, o));
  assert.equal(T.revealType('/compose', '', card(), null, now), 'rise');
  assert.equal(T.revealType('/reply/personal/m%40x', '?all=1', card({ card: '/reply/personal/m%40x?all=1' }), null, now), 'rise');
  // Another card, an old handoff, one from the future, a list's or a
  // thread's handoff, a card path that isn't one: none.
  for (const [p, s, f] of [['/compose', '?account=work', card()], ['/compose', '', card({ at: now - 30000 })], ['/compose', '', card({ at: now + 1 })],
    ['/compose', '', JSON.stringify({ list: '/later', thread: '/compose', at: now - 100 })], ['/compose/', '', card({ card: '/compose/' })],
    ['/reply/personal', '', card({ card: '/reply/personal' })], ['/compose', '', 'x']]) {
    assert.equal(T.revealType(p, s, f, null, now), '', p + s + ' ' + f);
  }
  // The card is never pushed, popped or fallen onto.
  assert.equal(T.revealType('/compose', '', null, fall({ fall: '/compose' }), now, true), '');
  // Fall: onto a list, the shell or a thread the card named, gone back to
  // or replaced alike, within POP_MS.
  for (const t of [true, false]) {
    assert.equal(T.revealType('/later', '', null, fall(), now, t), 'fall');
    assert.equal(T.revealType('/t/a/1f', '', null, fall({ fall: '/t/a/1f' }), now, t), 'fall');
    assert.equal(T.revealType('/phone/app/', '', null, fall({ fall: '/phone/app/' }), now, t), 'fall');
  }
  // It beats a push the handoff names, since the card left for this
  // thread.
  assert.equal(T.revealType('/t/a/1f', '', JSON.stringify({ list: '/later', thread: '/t/a/1f', at: now - 100 }), fall({ fall: '/t/a/1f' }), now), 'fall');
  // Elsewhere, old, from the future, hostile: none.
  for (const [p, f] of [['/', fall()], ['/later', fall({ at: now - 5000 })], ['/later', fall({ at: now + 1 })], ['/t/a/1f/', fall({ fall: '/t/a/1f/' })],
    ['//evil.example/', fall({ fall: '//evil.example/' })], ['/later', fall({ fall: ['/later'] })]]) {
    assert.equal(T.revealType(p, '', null, f, now, true), '', p + ' ' + f);
  }
  assert.equal(T.cardPath('/compose'), true);
  assert.equal(T.cardPath('/reply/a/b'), true);
  assert.equal(T.cardPath('/forward/a/b'), true);
  for (const p of ['/compose?account=a', '/reply/a', '/reply/a/b/c', '/composer', '/t/a/1f', null]) assert.equal(T.cardPath(p), false, String(p));
});

test('the card\'s Cancel sheet: its words, and only its, are picked', () => {
  assert.deepEqual(T.draftItems().map((x) => [x.id, x.label, x.ico]), [['delete-draft', 'Delete Draft', ''], ['save-draft', 'Save Draft', '']]);
  for (const x of T.draftItems()) assert.equal(T.VERBS[x.id], x.label);
});

test('traversal: a first reveal by its navigation\'s type, a later one (a restore) always', () => {
  assert.equal(T.traversal(true, 'back_forward'), true);
  for (const t of ['navigate', 'reload', 'prerender', '', undefined, null]) assert.equal(T.traversal(true, t), false, String(t));
  for (const t of ['back_forward', 'navigate', '']) assert.equal(T.traversal(false, t), true, t);
});

test('pageDy: the old main\'s distance below the new one off the group\'s keyframes, NaN when they don\'t say', () => {
  // A stand-in for DOMMatrixReadOnly's m42: translate(0, Npx) or matrix(…, N).
  const ty = (t) => {
    if (t === 'none') return 0;
    const m = /^matrix\((?:[-\d.]+, ){5}([-\d.]+)\)$/.exec(t);
    return m ? Number(m[1]) : NaN;
  };
  const f = (...ts) => ts.map((t) => (t === undefined ? { offset: 0 } : { transform: t }));
  assert.equal(T.pageDy(f('matrix(1, 0, 0, 1, 0, -900)', 'matrix(1, 0, 0, 1, 0, 64)'), ty), -964);
  assert.equal(T.pageDy(f('matrix(1, 0, 0, 1, 0, 64)', 'none', 'matrix(1, 0, 0, 1, 0, 64)'), ty), 0);
  assert.equal(T.pageDy(f('none', 'none'), ty), 0);
  // No transform at an end, an empty one, one frame, none, garbage: can't tell.
  for (const k of [f(undefined, 'matrix(1, 0, 0, 1, 0, 64)'), f('matrix(1, 0, 0, 1, 0, 64)', undefined), f(undefined, undefined),
    f('', ''), f('matrix(1, 0, 0, 1, 0, 64)'), [], null, undefined, f('rotate(oops)', 'none'), [{ transform: 7 }, { transform: 'none' }]]) {
    assert.ok(Number.isNaN(T.pageDy(k, ty)), JSON.stringify(k));
  }
});

test('on the shell\'s document it waits to be started: no storage read, no pagereveal, until then, and once', () => {
  const load = (shell) => {
    const did = [];
    const win = { Pneu: { triage: require('./static/triage.js') }, sessionStorage: { getItem: (k) => { did.push('read ' + k); return null; } },
      addEventListener: (type) => did.push('on ' + type) };
    const document = { documentElement: { hasAttribute: (n) => shell && n === 'data-shell' }, addEventListener: (type) => did.push('document on ' + type) };
    vm.runInNewContext('(function () {\n' + fs.readFileSync(path.join(__dirname, 'static', 'touch.js'), 'utf8') + '\n}).call(win)', { win, document });
    return { T: win.Pneu.touch, did };
  };
  const want = ['read ' + T.FROM_KEY, 'on pageswap', 'on pagereveal', 'document on visibilitychange'];
  const page = load(false);
  assert.deepEqual(page.did, want, 'the online page, as it loads');
  const shell = load(true);
  assert.deepEqual(shell.did, []);
  shell.T.start();
  shell.T.start();
  assert.deepEqual(shell.did, want);
});

// ---- the swipe (docs/phone-local.md "Swipe (3c)") ------------------------------

// draw runs a press from (x, y) over the points [dx, dy, ms since the one
// before] and lifts it lift ms after the last, at the same place: what it
// ended as. room is the page's and the row's widths.
function draw(points, { x = 300, y = 100, room = { page: 390, row: 390 }, lift = 8, due = false } = {}) {
  const p = new T.Press();
  let at = 1000, cx = x;
  p.down(1, x, y, room);
  for (const [dx, dy, ms] of points) {
    at += ms;
    cx = x + dx;
    if (p.move(1, cx, y + dy, at)) return 'nothing';
  }
  if (due) return p.due() ? 'hold' : 'no hold';
  return p.up(1, 5000, cx, at + lift);
}
const SLOW = 400; // between two points: no flick

test('a finger that leaves the slop swipes when it goes left, half as far again across as down', () => {
  const way = (dx, dy) => draw([[dx, dy, 16]]);
  assert.equal(way(-30, 0), 'back');
  assert.equal(way(-30, 20), 'back', 'at the angle');
  assert.equal(way(-30, -20), 'back', 'up as down');
  assert.equal(way(-30, 21), 'nothing', 'past it');
  assert.equal(way(30, 0), 'nothing', 'right');
  assert.equal(way(0, 30), 'nothing', 'down');
  assert.equal(way(-T.SLOP_PX, 0), 'tap', 'inside the slop');
  assert.equal(way(-T.SLOP_PX - 1, 0), 'back', 'just out of it');
  // Decided once: a swipe that then goes down or right is still one, and a
  // finger that went down first is never one.
  assert.equal(draw([[-30, 0, 16], [-40, 200, 16], [20, 200, SLOW]]), 'back');
  assert.equal(draw([[0, 30, 16], [-200, 30, 16]]), 'nothing');
  // Without room, the online lists' press, it ends as it always has.
  assert.equal(draw([[-30, 0, 16]], { room: null }), 'nothing');
  assert.equal(draw([[-30, 0, 16]], { room: { page: 390, row: 0 } }), 'nothing', 'a row that takes none');
});

// The empty mark's dial (docs/phone-native.md "The empty mark turns"). turn
// is a finger through the angles, one a frame of 16ms, then still for rest
// frames, and let go; frames runs the dial to rest.
const turn = (d, angles, rest = 0) => {
  let at = d.clock || 1000;
  d.down(angles[0]);
  for (const a of [...angles.slice(1), ...Array(rest).fill(angles.at(-1))]) {
    d.move(a);
    d.step(at += 16);
  }
  d.clock = at;
};
const frames = (d) => {
  const seen = [d.angle];
  for (let i = 0; i < 200; i++) {
    const there = d.step(d.clock += 16);
    seen.push(d.angle);
    if (there) return seen;
  }
  return assert.fail('never at rest');
};
const arc = (from, to, n = 20) => Array.from({ length: n + 1 }, (_, i) => from + (to - from) * i / n);

test('a held dial is kept back by its groove, lets go half way, and is hurried into the next', () => {
  const held = (to) => { const d = new T.Dial(); turn(d, arc(120, 120 + to), 20); return d.angle; };
  assert.ok(held(20) > 0 && held(20) < 8, String(held(20)));
  assert.ok(Math.abs(held(60) - 60) < 0.5, String(held(60)));
  assert.ok(held(100) > 112 && held(100) < 120, String(held(100)));
  assert.ok(Math.abs(held(-100) + held(100)) < 0.01, 'the same the other way');
});

test('let go, the dial goes to the nearest groove, a little past it, and back to rest', () => {
  for (const [to, by, end] of [[50, 0, 0], [70, 1, 120], [-50, 0, 0], [-70, 2, -120], [190, 2, 240]]) {
    const d = new T.Dial();
    turn(d, arc(120, 120 + to), 20);
    const from = d.angle;
    d.up();
    const seen = frames(d), way = Math.sign(end - from), past = Math.max(...seen.map((a) => (a - end) * way));
    assert.deepEqual([d.by(), d.angle + 0, d.on()], [by, end, false], String(to));
    assert.ok(past > 1 && past < 20, to + ': past it by ' + past);
    assert.ok(seen.length < 32, to + ': ' + seen.length + ' frames');
    // Its pull is hardest at first: it is quickest before it is there.
    for (let i = 1; i < seen.length; i++) assert.ok(Math.abs(seen[i] - seen[i - 1]) < 16, to + ': a step of ' + (seen[i] - seen[i - 1]));
  }
});

test('the dial counts across the turn\'s seam, and nothing while the finger is over its middle', () => {
  const d = new T.Dial();
  d.down(170);
  d.move(-170);
  assert.ok(Math.abs(d.finger - 20) < 1e-6);
  d.move(170);
  assert.ok(Math.abs(d.finger) < 1e-6);
  d.move(null);
  d.move(-10);
  assert.ok(Math.abs(d.finger) < 1e-6, 'come out the other side');
  d.move(10);
  assert.ok(Math.abs(d.finger - 20) < 1e-6);
});

test('a flick runs over grooves, is caught where it is, and a cancel goes back to upright', () => {
  let d = new T.Dial();
  turn(d, arc(120, 320, 8));
  d.up();
  frames(d);
  assert.ok(d.angle >= 240 && d.angle % 120 === 0, String(d.angle));
  d = new T.Dial();
  turn(d, arc(120, 320, 8));
  d.up();
  for (let i = 0; i < 4; i++) d.step(d.clock += 16);
  const at = d.angle;
  d.down(0);
  for (let i = 0; i < 30; i++) d.step(d.clock += 16);
  assert.ok(Math.abs(d.angle - at) < 60, at + ' then ' + d.angle);
  d.cancel();
  frames(d);
  assert.equal(d.by(), 0);
  assert.equal(d.angle % 360 + 0, 0);
  assert.equal(d.step(d.clock + 16), false, 'at rest it stays');
});

test('a turned mark is a list\'s own at its groove and upright there, bends about half way, and never jumps', () => {
  const ring = (r, back) => Array.from({ length: 96 }, (_, i) => { const a = (back ? -1 : 1) * i / 95 * 2 * Math.PI; return [r * Math.cos(a), r * Math.sin(a) + 1]; });
  const bar = (x, y) => Array.from({ length: 96 }, (_, i) => [x + i / 95 * 3, y]);
  const marks = [[ring(6), ring(3)], [ring(5, true), bar(0, 0)], [ring(4), bar(-1, 5), bar(-4, -4)]];
  const rot = ([x, y], deg) => { const a = deg * Math.PI / 180; return [x * Math.cos(a) - y * Math.sin(a), x * Math.sin(a) + y * Math.cos(a)]; };
  // look is every point drawn, as touch.js dialing draws it.
  const look = (angle) => {
    const b = T.bent(angle), i = ((b.at % 3) + 3) % 3;
    return T.mates(marks, i, b.way).map(([a, z]) => a.map((p, k) => rot([p[0] + (z[k][0] - p[0]) * b.far, p[1] + (z[k][1] - p[1]) * b.far], angle - 120 * b.at)));
  };
  const same = (a, b) => a.every((p) => b.some((q) => Math.hypot(p[0] - q[0], p[1] - q[1]) < 0.25));
  for (const [angle, list] of [[0, 0], [120, 1], [240, 2], [-120, 2], [-240, 1], [360, 0]]) {
    const drawn = look(angle).flat(), own = marks[list].flat();
    // A line still to grow is a point on its own middle, on no line here.
    assert.ok(same(own, drawn), 'at ' + angle + ' it is ' + T.DIAL[list][1] + '\'s');
  }
  assert.equal(T.bent(20).far, 0);
  assert.ok(Math.abs(T.bent(59.999).far - 0.5) < 0.01);
  assert.deepEqual([T.bent(61).at, T.bent(61).way], [1, -1]);
  assert.deepEqual([T.bent(-61).at, T.bent(-61).way], [-1, 1]);
  // Across half way, where it goes from one mark's lines to the other's.
  for (const half of [60, 180, 300, -60, -180]) {
    const before = look(half - 0.01).flat(), after = look(half + 0.01).flat();
    assert.ok(same(before, after) && same(after, before), 'at ' + half);
  }
});

test('swipeRight: one step out where the row is sorted, Spam on Noise, and nothing on any other list', () => {
  assert.deepEqual(['inbox', 'later', 'noise', 'starred', 'sent', 'all', 'search', 'spam', 'trash'].map((v) => T.swipeRight(v, 'today')), ['later', 'noise', 'spam', '', '', '', '', '', '']);
  assert.deepEqual(['inbox', 'later', 'noise'].map((v) => T.swipeRight(v, undefined)), ['', '', 'spam']);
});

test('a press that starts within 24px of either edge is never a swipe', () => {
  for (const [x, how] of [[24, 'nothing'], [25, 'back'], [365, 'back'], [366, 'nothing'], [2, 'nothing'], [389, 'nothing']]) {
    assert.equal(draw([[-30, 0, 16]], { x }), how, String(x));
  }
  // It is still a tap or a hold.
  assert.equal(draw([], { x: 2 }), 'tap');
  assert.equal(draw([], { x: 2, due: true }), 'hold');
});

test('letting go takes the row past 40% of its width, or on a flick past 64px', () => {
  const to = (dx, row = 390) => draw([[-30, 0, 16], [dx, 0, SLOW]], { room: { page: 390, row }, lift: 200 });
  assert.equal(to(-155), 'back');
  assert.equal(to(-156), 'swipe');
  assert.equal(to(-144, 362), 'back', 'of the row, not the page');
  assert.equal(to(-145, 362), 'swipe');
  // It is where the finger lifts that counts, not how far it had been.
  assert.equal(draw([[-30, 0, 16], [-200, 0, SLOW], [-60, 0, SLOW]], { lift: 200 }), 'back');
  // A flick: over the last tenth of a second, to the left, past 64px.
  const flick = (dx, ms, lift = 0) => draw([[-20, 0, 16], [dx, 0, ms]], { lift });
  assert.equal(flick(-70, 100), 'swipe', '0.5px a ms');
  assert.equal(flick(-69, 100), 'back', 'slower');
  assert.equal(flick(-64, 30), 'back', 'not past 64px');
  assert.equal(flick(-65, 30), 'swipe');
  assert.equal(flick(-140, 30, 101), 'back', 'a finger that had stopped');
  assert.equal(draw([[-20, 0, 16], [-140, 0, SLOW], [-80, 0, 30]], { lift: 0 }), 'back', 'on its way right');
  // Its first point alone says no speed.
  assert.equal(draw([[-100, 0, 16]], { lift: 0 }), 'back');
  assert.equal(T.letsGo(-155, 390, 0), false);
  assert.equal(T.letsGo(-156, 390, 3), true, 'past it, whichever way it was going');
});

test('past says where letting go takes the row, as the finger goes and comes back', () => {
  const p = new T.Press();
  p.down(1, 300, 100, { page: 390, row: 390 });
  assert.equal(p.past(), false);
  for (const [x, far, past] of [[270, -30, false], [145, -155, false], [144, -156, true], [150, -150, false], [320, 0, false]]) {
    p.move(1, x, 100, 1000);
    assert.deepEqual([p.far, p.past()], [far, past]);
  }
});

test('a hold that fired can\'t swipe, and a swipe can\'t hold', () => {
  assert.equal(draw([[-30, 0, 16]], { due: true }), 'no hold');
  const p = new T.Press();
  p.down(1, 300, 100, { page: 390, row: 390 });
  assert.equal(p.due(), true);
  assert.equal(p.move(1, 100, 100, 1000), false);
  assert.equal(p.swiping, false);
  assert.equal(p.up(1, 1100, 100, 1100), 'hold');
});

test('a swipe\'s own click is swallowed, however it ended, and never the next tap\'s', () => {
  const room = { page: 390, row: 390 };
  const swiping = () => {
    const p = new T.Press();
    p.down(1, 300, 100, room);
    p.move(1, 100, 100, 1000);
    return p;
  };
  for (const end of [(p) => p.up(1, 1000, 100, 1500), (p) => p.up(1, 1000, 290, 1500), (p) => { p.other(2); p.up(1, 1000, 100, 1500); }, (p) => { p.end(); p.up(1, 1000, 100, 1500); }]) {
    const p = swiping();
    end(p);
    assert.equal(p.swallow(1001), true);
    assert.equal(p.swallow(1002), false);
    const q = swiping();
    end(q);
    q.down(1, 300, 100, room);
    assert.equal(q.up(1, 1100, 300, 1600), 'tap');
    assert.equal(q.swallow(1101), false, 'the next tap');
  }
  const p = swiping();
  p.other(2);
  assert.equal(p.up(2, 1000, 50, 1500), '');
  assert.equal(p.swallow(1001), false, 'another finger\'s');
});

test('a click is swallowed by its pointer: not another finger\'s, whichever came when', () => {
  const room = { page: 390, row: 390 };
  const swiped = () => {
    const p = new T.Press();
    p.down(1, 300, 100, room);
    p.move(1, 200, 100, 1000);
    p.up(1, 1000, 290, 1400);
    return p;
  };
  // Another finger's press, down or lifted, doesn't take the guard, and
  // its click isn't the swipe's.
  let p = swiped();
  p.down(2, 300, 200, room);
  assert.equal(p.swallow(1100, 1), true, 'late, with another finger down');
  assert.equal(p.swallow(1100, 1), false, 'once');
  p = swiped();
  p.down(2, 300, 200, room);
  assert.equal(p.up(2, 1100, 300, 1500), 'tap');
  assert.equal(p.swallow(1101, 2), false, 'the tap\'s own');
  assert.equal(p.swallow(1102, 1), true);
  // Two swipes, each its own.
  p = swiped();
  p.down(2, 300, 200, room);
  p.move(2, 200, 200, 1500);
  p.up(2, 1200, 290, 1900);
  assert.deepEqual([p.swallow(1201, 1), p.swallow(1202, 2), p.swallow(1203, 2)], [true, true, false]);
  // A tap's that comes late, after another finger has swiped.
  p = new T.Press();
  p.down(2, 300, 200, room);
  p.up(2, 900, 300, 900);
  p.lifted(900);
  p.down(1, 300, 100, room);
  p.move(1, 200, 100, 1000);
  p.up(1, 1000, 290, 1400);
  assert.deepEqual([p.swallow(1001, 2), p.swallow(1002, 1)], [false, true]);
  // A click that names no pointer, or none that lifted here (an engine that
  // gives them all the mouse's), is the last lifted's.
  for (const none of [undefined, 77]) {
    p = swiped();
    p.down(2, 300, 200, room);
    assert.equal(p.swallow(1100, none), true);
    p = swiped();
    p.down(2, 300, 200, room);
    p.up(2, 1100, 300, 1500);
    assert.equal(p.swallow(1101, none), false);
  }
  // The same pointer down again starts anew.
  p = swiped();
  p.down(1, 300, 100, room);
  p.end();
  p.up(1, 1100, 300, 1500);
  assert.equal(p.swallow(1101, 1), false);
  // Each for its time, from its own lift: a swipe ended before it, and one
  // whose lift was never heard of, from when the page had no finger.
  p = swiped();
  assert.equal(p.swallow(1001 + T.CLICK_GUARD_MS, 1), false);
  for (const lift of [(q) => q.up(1, 9000, 200, 9000), (q) => q.lifted(9000)]) {
    p = new T.Press();
    p.down(1, 300, 100, room);
    p.move(1, 200, 100, 1000);
    p.end();
    lift(p);
    p.lifted(9500);
    assert.equal(p.swallow(9001 + T.CLICK_GUARD_MS, 1), false);
    p.down(2, 300, 100, room);
    p.up(2, 8000, 300, 8000);
    p.down(1, 300, 100, room);
    p.move(1, 200, 100, 1000);
    p.end();
    lift(p);
    assert.equal(p.swallow(9000 + T.CLICK_GUARD_MS, 77), true);
  }
});

test('a click answers one lift, on its own row: its pointer\'s, or the last there', () => {
  const room = { page: 390, row: 390 };
  const p = new T.Press();
  const swipe = (id, t, row) => { p.down(id, 300, 100, room, row); p.move(id, 200, 100, 1000); p.up(id, t, 290, 1400, row); };
  const tap = (id, t, row) => { p.down(id, 300, 100, room, row); p.up(id, t, 300, t, row); };
  // In either order, and each once.
  for (const order of [['a', 'b'], ['b', 'a']]) {
    swipe(1, 1000, 'a');
    tap(2, 1100, 'b');
    assert.deepEqual(order.map((row) => p.swallow(1200, 77, row)), order.map((row) => row === 'a'));
    assert.deepEqual(p.lifts, []);
  }
  // A tap answered is forgotten, and a pointer's name on another row's
  // lift says nothing.
  tap(1, 1000, 'b');
  assert.equal(p.swallow(1001, 1, 'b'), false);
  swipe(8, 1100, 'a');
  assert.equal(p.swallow(1101, 1, 'a'), true);
  tap(1, 1000, 'b');
  swipe(8, 1100, 'a');
  assert.equal(p.swallow(1101, 1, 'a'), true);
  p.forget();
  // On one row, the pointer's, or the last's.
  swipe(1, 1000, 'a');
  tap(2, 1100, 'a');
  assert.deepEqual([p.swallow(1101, 1, 'a'), p.swallow(1102, 2, 'a')], [true, false]);
  swipe(1, 1000, 'a');
  tap(2, 1100, 'a');
  assert.deepEqual([p.swallow(1101, 77, 'a'), p.swallow(1102, 77, 'a')], [false, true]);
});

test('a lift forgotten has no click, but a finger that swiped is still that finger until it goes down again', () => {
  const p = new T.Press();
  const swiping = () => { p.down(1, 300, 100, { page: 390, row: 390 }, 'a'); p.move(1, 200, 100, 1000); };
  swiping();
  p.up(1, 1000, 200, 1400, 'a');
  p.forget();
  assert.equal(p.swallow(1001, 1, 'a'), false);
  swiping();
  p.end();
  p.forget();
  p.lifted(1000);
  assert.deepEqual(p.lifts, [], 'not timed by a later touch\'s end');
  p.up(1, 1100, 200, 1400, 'a');
  assert.equal(p.swallow(1101, 1, 'a'), true);
});

test('a mouse that swiped has lifted: its next lift, of a button no press follows, is not a swipe\'s', () => {
  const p = new T.Press();
  const room = { page: 390, row: 390 };
  p.down(1, 300, 100, room, 'a');
  p.move(1, 200, 100, 1000);
  p.up(1, 1000, 290, 1400, 'a');
  assert.equal(p.swallow(1001, 1, 'a'), true);
  p.up(1, 2200, 100, 2600, 'b'); // the right button, with no down here
  p.down(4, 100, 200, room, 'b');
  p.up(4, 2500, 100, 2900, 'b');
  assert.equal(p.swallow(2501, 1, 'b'), false, 'the tap opens its row');
  // One whose lift came late is done with it too.
  p.down(1, 300, 100, room, 'a');
  p.move(1, 200, 100, 3000);
  p.end();
  p.up(1, 3100, 200, 3500, 'a');
  assert.equal(p.swallow(3101, 1, 'a'), true);
  p.up(1, 4200, 100, 4600, 'b');
  assert.equal(p.swallow(4201, 1, 'b'), false);
});

test('the online lists\' hold swallows the next click within its guard, whatever came between', () => {
  const p = new T.Press();
  p.down(1, 0, 0);
  p.due();
  p.up(1, 1000);
  assert.equal(p.down(2, 0, 0), true);
  assert.equal(p.up(2, 1100), 'tap');
  assert.equal(p.swallow(1200, 2), true);
  assert.equal(p.swallow(1201, 1), false);
});

test('a flick\'s speed is over the whole last 100ms, the time at rest in it included', () => {
  // Out 100px, still for 450ms, then 10px back and out again as it lifts.
  assert.equal(draw([[-100, 0, 16], [-90, 0, 458], [-100, 0, 8]], { lift: 2 }), 'back');
  assert.equal(draw([[-20, 0, 16], [-100, 0, 16], [-40, 0, 458], [-105, 0, 16]], { lift: 0 }), 'back');
  // From a rest, a real one.
  assert.equal(draw([[-20, 0, 16], [-50, 0, 416], [-90, 0, 16], [-130, 0, 16]], { lift: 4 }), 'swipe');
  assert.equal(draw([[-20, 0, 16], [-45, 0, 416], [-69, 0, 16]], { lift: 4 }), 'back', '49px in the 100ms, however fast');
  assert.equal(draw([[-20, 0, 16], [-45, 0, 416], [-70, 0, 16]], { lift: 4 }), 'swipe', '50px');
});

// held is touch.js's hold on a stand-in page of two rows, with a swipe or
// without: the events it listens for on the window, and what it called.
function held(swipe) {
  const on = { window: {}, document: {}, box: {} }, did = [], all = new Set();
  const target = (name) => ({
    addEventListener(t, f) { (on[name][t] ||= []).push(f); all.add(name + ' ' + t); },
    removeEventListener(t, f) { on[name][t] = (on[name][t] || []).filter((x) => x !== f); },
  });
  const win = { ...target('window'), Pneu: { triage: require('./static/triage.js') } };
  const document = { ...target('document'), documentElement: { hasAttribute: (n) => n === 'data-shell' } };
  let timers = [], n = 0;
  const later = (f, ms) => { timers.push({ id: ++n, f, ms }); return n; };
  vm.runInNewContext('(function () {\n' + fs.readFileSync(path.join(__dirname, 'static', 'touch.js'), 'utf8') + '\n}).call(win)',
    { win, document, window: win, setTimeout: later, clearTimeout: (id) => { timers = timers.filter((t) => t.id !== id); }, Date });
  const row = { classList: { add() {}, remove() {} }, closest() { return row; } };
  const box = { ...target('box'), contains: (e) => e === row };
  win.Pneu.touch.hold(box, 'li.row', () => did.push('hold'), swipe && {
    room: () => ({ page: 390, row: 390 }), start: () => { did.push('start'); return true; }, move() {}, end: (go) => did.push('end ' + go),
  });
  const fire = (name, t, e) => (on[name][t] || []).slice().forEach((f) => f(e));
  return {
    did, all,
    pointer(t, x, at, id = 1) {
      const e = { pointerId: id, clientX: x, clientY: 100, button: 0, timeStamp: at, target: row };
      if (t === 'pointerdown') fire('document', t, e);
      fire('box', t, e);
    },
    touch: (t, k) => fire('window', t, { touches: { length: k } }),
    // soon is LIFT_MS gone by since whatever was asked for last.
    soon() { const ok = (t) => !(t.ms > win.Pneu.touch.LIFT_MS), due = timers.filter(ok); timers = timers.filter((t) => !ok(t)); due.forEach((t) => t.f()); },
  };
}

test('only a press that can be a swipe counts the page\'s fingers', () => {
  const plain = held(false), swiping = held(true);
  for (const h of [plain, swiping]) {
    h.pointer('pointerdown', 300, 1000);
    h.pointer('pointermove', 250, 1016);
    h.pointer('pointerup', 250, 1400);
  }
  const touches = (h) => [...h.all].filter((t) => t.includes(' touch')).sort();
  assert.deepEqual(touches(plain), []);
  assert.deepEqual(touches(swiping), ['window touchcancel', 'window touchend', 'window touchstart']);
  assert.deepEqual([plain.did, swiping.did], [[], ['start', 'end false']]);
});

test('the last finger off the page ends a press whose own end hasn\'t come, once that has had its turn', () => {
  const start = () => {
    const h = held(true);
    h.pointer('pointerdown', 300, 1000);
    h.touch('touchstart', 1);
    h.pointer('pointermove', 100, 1016);
    return h;
  };
  let h = start();
  h.touch('touchend', 1);
  h.soon();
  assert.deepEqual(h.did, ['start'], 'a finger is still down');
  h.touch('touchend', 0);
  assert.deepEqual(h.did, ['start']);
  h.soon();
  assert.deepEqual(h.did, ['start', 'end false']);
  h = start();
  h.touch('touchend', 0);
  h.pointer('pointerup', 100, 1500);
  h.soon();
  assert.deepEqual(h.did, ['start', 'end true']);
  // The next press, before that turn has passed, is its own.
  h = start();
  h.touch('touchend', 0);
  h.pointer('pointerdown', 300, 2000, 2);
  h.touch('touchstart', 1);
  h.pointer('pointermove', 100, 2016, 2);
  h.soon();
  assert.deepEqual(h.did, ['start', 'end false', 'start']);
  h.pointer('pointerup', 100, 2500, 2);
  assert.deepEqual(h.did, ['start', 'end false', 'start', 'end true']);
});

// drag runs a finger down a sheet 300px tall: moves are [dx, dy, ms since
// the last], then the lift, ms after the last move. It says what the lift
// was, and each move's word.
function drag(moves, { lift = 16, scrolls = false, top = 0, height = 300 } = {}) {
  const g = new T.Drag();
  assert.equal(g.down(1, 100, 100, height, scrolls, top), true);
  let at = 0, x = 100, y = 100;
  const said = moves.map(([dx, dy, ms]) => { at += ms; x = 100 + dx; y = 100 + dy; return g.move(1, x, y, at); });
  return { said, up: g.up(1, y, at + lift), far: g.far };
}

test('a finger down a sheet takes it along; past 40% of it, letting go closes it', () => {
  const slow = (dy) => drag([[0, 5, 16], [0, dy / 2, 300], [0, dy, 300]], { lift: 200 });
  let r = slow(119);
  assert.deepEqual(r.said, ['hold', 'drag', 'drag'], 'inside the slop the page keeps it, nothing moves');
  assert.equal(r.up, 'back');
  assert.equal(slow(121).up, 'close');
  // Down, then back up above where it began: the sheet stops at rest.
  r = drag([[0, 40, 16], [0, -30, 16]], { lift: 200 });
  assert.equal(r.far, 0);
  assert.equal(r.up, 'back');
});

test('a flick down closes it however far it went', () => {
  assert.equal(drag([[0, 20, 16], [0, 90, 100]], { lift: 0 }).up, 'close', '0.7px a ms, past 64px');
  assert.equal(drag([[0, 20, 16], [0, 60, 50]], { lift: 0 }).up, 'back', 'not past 64px');
  assert.equal(drag([[0, 20, 16], [0, 90, 100]], { lift: 150 }).up, 'back', 'a finger that had stopped');
});

test('a sheet\'s drag is only down: sideways or up is nothing, and its click is swallowed', () => {
  let r = drag([[30, 5, 16], [60, 40, 16]]);
  assert.deepEqual(r.said, ['hold', 'hold'], 'across first: never a drag');
  assert.equal(r.up, 'still');
  r = drag([[0, -30, 16], [0, 90, 100]], { lift: 0 });
  assert.deepEqual(r.said, ['hold', 'hold'], 'a sheet that doesn\'t scroll keeps an upward finger too');
  assert.equal(r.up, 'still');
  assert.equal(drag([[2, 3, 16]]).up, 'tap', 'inside the slop: the click goes on');
});

test('a sheet that scrolls gives the browser its scroll: off its top, or a finger that goes up first', () => {
  let r = drag([[0, 30, 16]], { scrolls: true, top: 40 });
  assert.deepEqual(r.said, ['']);
  assert.equal(r.up, '');
  r = drag([[0, -2, 16], [0, 60, 16]], { scrolls: true });
  assert.deepEqual(r.said, ['', '']);
  assert.equal(r.up, '');
  r = drag([[0, 2, 16], [0, 20, 16], [0, 90, 100]], { scrolls: true, lift: 0 });
  assert.deepEqual(r.said, ['hold', 'drag', 'drag'], 'at its top, down first: the sheet\'s');
  assert.equal(r.up, 'close');
});

test('a second finger ends a sheet\'s drag; only the first is followed', () => {
  const g = new T.Drag();
  g.down(1, 100, 100, 300, false, 0);
  assert.equal(g.move(2, 100, 200, 16), '', 'another touch');
  assert.equal(g.move(1, 100, 150, 16), 'drag');
  assert.equal(g.down(2, 50, 50, 300, false, 0), false);
  assert.equal(g.dragging, false);
  assert.equal(g.up(1, 150, 32), '');
  assert.equal(g.move(1, 100, 200, 48), '');
});

test('laterWords: the capsule caps at 999+, the sheet never does, more is a +, and nothing held is no number', () => {
  const w = (n, more) => { const x = T.laterWords(n === null ? null : { n, more }); return [x.cap, x.full, x.label]; };
  assert.deepEqual(w(null), ['', '', 'Later']);
  assert.deepEqual(w(0, false), ['', '', 'Later']);
  assert.deepEqual(w(0, true), ['0+', '0+', 'Later, 0+ threads']);
  assert.deepEqual(w(1, false), ['1', '1', 'Later, 1 thread']);
  assert.deepEqual(w(1, true), ['1+', '1+', 'Later, 1+ threads']);
  assert.deepEqual(w(34, false), ['34', '34', 'Later, 34 threads']);
  assert.deepEqual(w(999, false), ['999', '999', 'Later, 999 threads']);
  assert.deepEqual(w(999, true), ['999+', '999+', 'Later, 999+ threads']);
  assert.deepEqual(w(1000, false), ['999+', '1,000', 'Later, 1,000 threads']);
  assert.deepEqual(w(123456, true), ['999+', '123,456+', 'Later, 123,456+ threads']);
  // Something unread is the accent and the name's end; only over a count,
  // and only the server's true.
  const u = (n, more, unread) => { const x = T.laterWords({ n, more, unread }); return [x.cap, x.label, x.unread]; };
  assert.deepEqual(u(1, false, true), ['1', 'Later, 1 thread, unread', true]);
  assert.deepEqual(u(1, true, true), ['1+', 'Later, 1+ threads, some unread', true]);
  assert.deepEqual(u(34, false, true), ['34', 'Later, 34 threads, some unread', true]);
  assert.deepEqual(u(34, false, false), ['34', 'Later, 34 threads', false]);
  assert.deepEqual(u(34, false, 'yes'), ['34', 'Later, 34 threads', false]);
  assert.deepEqual(u(0, true, true), ['0+', 'Later, 0+ threads', false]);
  assert.deepEqual(u(0, false, true), ['', 'Later', false]);
  assert.equal(T.laterWords(null).unread, false);
});

test('a return puts the top edge in another ground at once and gives the page\'s back after NUDGE_MS, a whole one after the last return', () => {
  assert.equal(T.NUDGE_MS, 600);
  const said = [], timers = new Map();
  let next = 0;
  const nudge = T.nudging({
    set: (on) => said.push(on),
    later: (f, ms) => { timers.set(++next, [f, ms]); return next; },
    cancel: (h) => timers.delete(h),
  });
  const fire = () => { const [h, [f]] = [...timers][0]; timers.delete(h); f(); };
  assert.deepEqual([said, timers.size], [[], 0], 'nothing before a return');
  nudge();
  assert.deepEqual([said, [...timers.values()].map((t) => t[1])], [[true], [T.NUDGE_MS]]);
  fire();
  assert.deepEqual([said, timers.size], [[true, false], 0]);
  // A second return while the first is still out: one timer, the later one.
  nudge();
  nudge();
  assert.deepEqual([said, [...timers.keys()]], [[true, false, true, true], [3]]);
  fire();
  assert.deepEqual([said, timers.size], [[true, false, true, true, false], 0]);
  nudge();
  assert.deepEqual([said.length, timers.size], [6, 1], 'and the next return starts again');
});
