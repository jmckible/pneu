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
  assert.equal(T.threadMore('')[0].ico, 'spam');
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
  const names = [...set.slice(0, set.indexOf('{{end}}')).matchAll(/\{\{-? ?template "phone-ico" "([a-z]+)"/g)].map((m) => m[1]);
  assert.equal(new Set(names).size, names.length, 'an icon twice in the set');
  const want = new Set([...Object.values(T.ICONS), ...['now', 'today', 'later', 'never'].map(T.levelIcon)]);
  for (const n of want) assert.ok(names.includes(n), n + ' is not in phone-icons');
  for (const n of names) assert.ok(want.has(n), n + ' is in phone-icons and nothing shows it');
  assert.equal((base.match(/\{\{template "phone-icons"\}\}/g) || []).length, 1, 'the set is rendered once');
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

test('the thread\'s More: spam where it may go; attention is the strip\'s', () => {
  const ids = (v) => T.threadMore(v).map((x) => x.id).join();
  assert.equal(ids(''), 'spam');
  assert.equal(ids('trash'), '');
  assert.equal(ids('spam'), '');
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
    const document = { documentElement: { hasAttribute: (n) => shell && n === 'data-shell' } };
    vm.runInNewContext('(function () {\n' + fs.readFileSync(path.join(__dirname, 'static', 'touch.js'), 'utf8') + '\n}).call(win)', { win, document });
    return { T: win.Pneu.touch, did };
  };
  const want = ['read ' + T.FROM_KEY, 'on pagereveal'];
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
