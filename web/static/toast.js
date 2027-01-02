// toast.js — how a toast (#status) is drawn and how it folds (SPEC.md,
// "Undo"): on the desk, on the phone's pages and in the local inbox's
// shell alike, so it exists once. A toast is its words and, for an action,
// the action's icon in a ring. With an Undo the ring is the time left to
// take it back; after a moment the words fold away and the ring, with an
// arrowhead, is the undo button. While something runs, the ring fills.
//
// Everything is worked out from when the Undo ends (until), so a toast
// handed to another page is drawn there as it would be by now. Whoever
// shows one keeps its time and its class: nothing here hides a toast, and
// nothing here knows what an Undo does. Words reach the document only
// through textContent. foldIn and left are pure; web/toast.test.js runs
// them under node --test.
(function (root) {
  'use strict';

  // How long the words stand before they fold: a word, and a line that
  // names counts or a rule.
  var HOLD_MS = 1500, READ_MS = 4000;
  var FOLD_MS = 260;
  var EASE = 'cubic-bezier(.3,.7,.2,1)';

  // ICONS: each action's icon in the set (base.html phone-icon-set);
  // LEVELS a level's. touch.js has the same words for the phone's sheets.
  var ICONS = { archive: 'archive', trash: 'trash', spam: 'spam', star: 'starred', unstar: 'starred', unread: 'unread', read: 'read' };
  var LEVELS = { now: 'now', today: 'inbox', later: 'later', never: 'noise' };
  var own = Object.prototype.hasOwnProperty;
  function iconOf(action) { return typeof action === 'string' && own.call(ICONS, action) ? ICONS[action] : ''; }
  function levelIcon(level) { return typeof level === 'string' && own.call(LEVELS, level) ? LEVELS[level] : ''; }

  // foldIn is how long from now until the words fold: 0 once they should
  // have, Infinity for a toast that never does (no hold).
  function foldIn(until, total, hold, now) {
    if (!(hold > 0)) return Infinity;
    return Math.max(0, until - total + hold - now);
  }

  // left is the share of the Undo's time still to run, 0 to 1.
  function left(until, total, now) {
    return Math.min(1, Math.max(0, (until - now) / total));
  }

  // split is text as its short words and the rest, which only a screen
  // reader is told: short only where text begins with it.
  function split(text, short) {
    return short && text.indexOf(short) === 0 ? [short, text.slice(short.length)] : [text, ''];
  }

  var T = { HOLD_MS: HOLD_MS, READ_MS: READ_MS, ICONS: ICONS, LEVELS: LEVELS, iconOf: iconOf, levelIcon: levelIcon, foldIn: foldIn, left: left, split: split };
  if (typeof module === 'object' && module.exports) { module.exports = T; return; }

  var Pneu = (root.Pneu = root.Pneu || {});

  function still() { return !!(root.matchMedia && root.matchMedia('(prefers-reduced-motion: reduce)').matches); }
  // move runs e's animation, unless motion is reduced; answers it or null.
  function move(e, frames, o) { return e && e.animate && !still() ? e.animate(frames, o) || null : null; }

  // part is a copy of the set's svg of that name, or null.
  function part(name) {
    var set = document.getElementById('icons'), found = null;
    if (!name || !set || !set.content) return null;
    Array.prototype.some.call(set.content.children, function (s) {
      if (s.getAttribute('data-ico') === name) found = s;
      return !!found;
    });
    return found ? found.cloneNode(true) : null;
  }

  function el(tag, cls, text) {
    var e = document.createElement(tag);
    if (cls) e.className = cls;
    if (text) e.textContent = text;
    return e;
  }

  // cur is the toast drawn: {box, text, msg, btn, tail, until, total, hold,
  // timer, drain, filled, folded}.
  var cur = null;

  // drain runs the ring down with the Undo's time: the dash's offset from
  // 2 (the whole ring) to 1 (none), never under 0, which WebKit has drawn
  // wrong. Reduced motion keeps it: it is a clock, and nothing moves.
  function drain(c) {
    if (!c.tail || !c.tail.animate) return;
    c.drain = c.tail.animate([{ strokeDashoffset: 2 }, { strokeDashoffset: 1 }], { duration: c.total, fill: 'both' }) || null;
    if (c.drain) c.drain.currentTime = c.total * (1 - left(c.until, c.total, Date.now()));
  }

  function clear() {
    if (!cur) return;
    clearTimeout(cur.timer);
    cur = null;
  }

  // show draws a toast in box. o: text, short (what of it is drawn, the
  // rest being said only to a screen reader), ico (the set's name), undo
  // {label, key, run, until, total, hold}, which with until has the ring
  // and with hold folds; or busy, the share of the work done, 0 to 1, or
  // -1 when there is nothing to count; bare, the ring alone, no words. With
  // the ico tick or alert the work is over and the ring is whole; from is
  // the icon that leaves as the tick comes. up: a toast is showing already, so
  // this one takes its place without coming in again.
  function show(box, o, up) {
    var was = up && cur && cur.box === box ? cur : null;
    hear();
    clear();
    var c = cur = { box: box, text: o.text, until: 0, total: 0, hold: 0, timer: 0, folded: false };
    var words = split(o.text, o.short);
    var kids = [];
    var timed = !!(o.undo && o.undo.until);
    var shut = !timed && (o.ico === 'tick' || o.ico === 'alert'); // the work is over: the ring whole
    var ring = timed || shut || o.busy !== undefined ? part('undo') : null, ico = part(o.ico), from = shut ? part(o.from) : null;
    if (ring || ico) {
      var tic = el('span', 'tic');
      tic.setAttribute('aria-hidden', 'true');
      if (ring) { tic.appendChild(ring); c.tail = ring.children[1]; c.ring = ring; }
      if (ico) tic.appendChild(ico);
      if (from) { from.setAttribute('class', 'ico from'); tic.appendChild(from); }
      kids.push(tic);
    }
    c.msg = el('span', 'msg', words[0]);
    if (words[1]) c.msg.appendChild(el('span', 'sr-only', words[1]));
    kids.push(c.msg);
    if (o.undo) {
      c.btn = el('button', 'undo', o.undo.label);
      c.btn.type = 'button';
      if (o.undo.key) c.btn.appendChild(el('kbd', '', o.undo.key));
      c.btn.addEventListener('click', o.undo.run);
      kids.push(c.btn);
    }
    box.removeAttribute('data-folded');
    if (o.bare) box.setAttribute('data-bare', '');
    else box.removeAttribute('data-bare');
    c.bare = !!o.bare;
    box.replaceChildren.apply(box, kids);
    if (timed) {
      c.until = o.undo.until;
      c.total = o.undo.total;
      c.hold = o.undo.hold;
      drain(c);
      var ms = foldIn(c.until, c.total, c.hold, Date.now());
      if (ms === 0) fold(c, true);
      else if (ms < Infinity) c.timer = setTimeout(function () { fold(c, false); }, ms);
    } else if (o.busy !== undefined) fill(o.busy, true);
    else if (shut) move(c.tail, [{ strokeDashoffset: 0.67 }, { strokeDashoffset: 0 }], { duration: 280, easing: 'ease-out' });
    if (c.folded) return;
    if (was && was.bare && !c.bare) open(c);
    else if (was) {
      move(box, [{ transform: 'none' }, { transform: 'scale(.975)', offset: 0.35 }, { transform: 'none' }], { duration: 150 });
      if (was.text !== o.text) move(c.msg, [{ transform: 'translateY(9px)', opacity: 0 }, { transform: 'none', opacity: 1 }], { duration: 160, easing: 'ease-out' });
    }
    if (from) move(from, [{ transform: 'none', opacity: 1 }, { transform: 'translateY(-13px)', opacity: 0 }], { duration: 240, easing: 'cubic-bezier(.5,0,.8,.4)' });
    if (ico) act(ico, o.ico, from ? 170 : was ? 0 : 70);
  }

  // open widens a bare ring to the toast that answers it.
  function open(c) {
    var w = c.box.getBoundingClientRect().width, o = { duration: 280, easing: EASE };
    move(c.box, [{ width: '36px', borderRadius: '18px' }, { width: w + 'px' }], o);
    move(c.msg, [{ whiteSpace: 'nowrap', overflow: 'hidden', opacity: 0 }, { opacity: 0, offset: 0.4 }, { whiteSpace: 'nowrap', overflow: 'hidden', opacity: 1 }], o);
  }

  // act plays what the icon is of: the box's lid shuts, the bin's falls,
  // the clock's hands go round; any other comes up to its size.
  function act(ico, name, delay) {
    var g = ico.children[0], p = (g && g.children) || [];
    var o = { duration: 300, delay: delay, fill: 'backwards', easing: 'ease-out' };
    if (name === 'archive') move(p[0], [{ transform: 'translateY(-3px) rotate(-8deg)' }, { transform: 'translateY(.5px)', offset: 0.7 }, { transform: 'none' }], o);
    else if (name === 'trash') [p[0], p[1]].forEach(function (x) { move(x, [{ transform: 'rotate(34deg)' }, { transform: 'rotate(-5deg)', offset: 0.7 }, { transform: 'none' }], o); });
    else if (name === 'later') { o.duration = 460; move(p[1], [{ transform: 'rotate(-360deg)' }, { transform: 'none' }], o); }
    else if (name === 'tick') { o.duration = 240; move(p[0], [{ strokeDasharray: '1 1', strokeDashoffset: 1 }, { strokeDasharray: '1 1', strokeDashoffset: 0 }], o); }
    else move(ico, [{ transform: 'scale(.5)', opacity: 0 }, { transform: 'scale(1.1)', opacity: 1, offset: 0.7 }, { transform: 'none' }], o);
  }

  // fold takes the words away: what is left is the ring, its arrowhead
  // drawn, and the button over all of it, where a tap or the keyboard
  // finds it as before. at: it is so already, and nothing moves.
  function fold(c, at) {
    if (c !== cur || c.folded || !c.btn) return;
    c.folded = true;
    var css = root.getComputedStyle, from = null;
    if (!at && !still() && c.box.animate && css) {
      from = [c.box, c.msg, c.btn].map(function (e) {
        var s = css(e);
        return { width: e.getBoundingClientRect().width + 'px', paddingLeft: s.paddingLeft, paddingRight: s.paddingRight, columnGap: s.columnGap, borderRadius: s.borderRadius, color: s.color };
      });
    }
    c.box.setAttribute('data-folded', '');
    if (!from) return;
    var o = { duration: FOLD_MS, easing: EASE };
    move(c.box, [{ paddingLeft: from[0].paddingLeft, paddingRight: from[0].paddingRight, columnGap: from[0].columnGap, borderRadius: from[0].borderRadius }, {}], o);
    move(c.msg, [{ width: from[1].width, opacity: 1 }, { opacity: 0, offset: 0.5 }, {}], o);
    move(c.btn, [{ width: from[2].width, paddingLeft: from[2].paddingLeft, paddingRight: from[2].paddingRight, color: from[2].color }, { color: 'transparent', offset: 0.5 }, {}], o);
    move(c.ring && c.ring.children[2], [{ opacity: 0, transform: 'rotate(50deg)' }, {}], { duration: 240, delay: 60, fill: 'backwards', easing: EASE });
  }

  // fill says how much of the work is done. A part's share comes only as
  // the part ends, so the ring goes there in a short step; with nothing to
  // count it turns, a third of it drawn.
  function fill(share, first) {
    var c = cur;
    if (!c || !c.tail || !c.tail.animate) return;
    if (share < 0) {
      c.tail.animate([{ strokeDashoffset: 0.67 }, { strokeDashoffset: 0.67 }], { duration: 1, fill: 'both' });
      move(c.ring, [{ transform: 'none' }, { transform: 'rotate(-360deg)' }], { duration: 1100, iterations: Infinity });
      return;
    }
    var to = 1 - Math.min(1, share);
    c.tail.animate([{ strokeDashoffset: first ? to : c.filled }, { strokeDashoffset: to }], { duration: still() || first ? 1 : 240, fill: 'both', easing: 'ease-out' });
    c.filled = to;
  }

  // woke puts a toast right after the page slept, when neither its timer
  // nor its ring ran.
  function woke() {
    var c = cur;
    if (!c || !c.until || document.hidden) return;
    if (c.drain) c.drain.currentTime = c.total * (1 - left(c.until, c.total, Date.now()));
    if (!c.folded && foldIn(c.until, c.total, c.hold, Date.now()) === 0) {
      clearTimeout(c.timer);
      fold(c, true);
    }
  }
  // Listened for from the first toast on: loading this file does nothing
  // to a page (the shell's, when it isn't admitted).
  var heard = false;
  function hear() {
    if (heard) return;
    heard = true;
    window.addEventListener('pageshow', woke);
    document.addEventListener('visibilitychange', woke);
  }

  T.show = show;
  T.fill = function (share) { fill(share, false); };
  T.clear = clear;
  Pneu.toast = T;
})(typeof window !== 'undefined' ? window : this);
