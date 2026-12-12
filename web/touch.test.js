// node --test web/touch.test.js — the phone's touch decisions
// (web/static/touch.js, docs/phone.md "As built: step 3c"): what a press
// is, what a row's sheet and the thread's More offer, what the toast says.
'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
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
  assert.equal(ids({ flagged: true, unread: true, attn: true }, 'inbox'), 'archive,trash,unstar,read,spam,attention');
  assert.equal(ids({}, 'trash'), 'star,unread', 'trash in Trash is nothing, spam from it refused');
  assert.equal(ids({}, 'spam'), 'star,unread', 'spam in Spam is nothing, trash from it refused');
  assert.equal(ids({}, 'search'), 'archive,trash,star,unread,spam');
  assert.equal(ids(undefined, 'starred'), 'archive,trash,star,unread,spam');
  for (const it of T.rowActions({ attn: true }, 'inbox')) assert.equal(typeof it.label, 'string');
});

test('the thread\'s More: spam where it may go, attention where sorted', () => {
  const ids = (v, a) => T.threadMore(v, a).map((x) => x.id).join();
  assert.equal(ids('', false), 'spam');
  assert.equal(ids('', true), 'spam,attention');
  assert.equal(ids('trash', true), 'attention');
  assert.equal(ids('spam', false), '');
});

test('the toast says what was done, and to what', () => {
  assert.equal(T.doneText('Archived', 'Lunch Friday'), 'Archived: Lunch Friday');
  assert.equal(T.doneText('Archived', '  Lunch  '), 'Archived: Lunch');
  assert.equal(T.doneText('Archived', ''), 'Archived');
  assert.equal(T.doneText('Archived', undefined), 'Archived');
});
